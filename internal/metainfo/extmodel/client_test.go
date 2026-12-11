package extmodel

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
)

func TestExtModelV2CapabilitiesBatchRuneAlignmentAndCache(t *testing.T) {
	var v2Calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/capabilities":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"version":        "2.1.0",
				"protocol":       "v2",
				"model_hash":     "hash-v2-abc",
				"supports_v2":    true,
				"max_batch_size": 32,
			})
		case "/api/v2/predict/batch":
			v2Calls.Add(1)
			var req struct {
				Items []struct {
					Title    string `json:"title"`
					Subtitle string `json:"subtitle"`
				} `json:"items"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			respItems := make([]map[string]any, len(req.Items))
			for i, it := range req.Items {
				// 测试含 Emoji + 中文的多字节字符的 []rune 码点偏移精确切片
				runes := []rune(it.Title)
				end := len(runes)
				if end > 5 {
					end = 5
				}
				respItems[i] = map[string]any{
					"confidence": 0.96,
					"entities": []map[string]any{
						{"label": "CN_TITLE", "start": 2, "end": end, "confidence": 0.97, "source": "title"},
						{"label": "SEASON", "start": 0, "end": 0, "text": "S02", "confidence": 0.95, "source": "title"},
						{"label": "EPISODE", "start": 0, "end": 0, "text": "E07", "confidence": 0.95, "source": "title"},
					},
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"model_hash": "hash-v2-abc",
				"items":      respItems,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClient(Config{
		Endpoint:    srv.URL,
		BearerToken: "test-secret",
		Mode:        ModePreferModel,
		Timeout:     2 * time.Second,
	})

	caps, err := client.ProbeCapabilities(context.Background())
	if err != nil || !caps.SupportsV2 || caps.ModelHash != "hash-v2-abc" {
		t.Fatalf("Capabilities 探测失败: err=%v caps=%+v", err, caps)
	}

	// 含 Emoji (🔥 = 4 字节 1 rune) + 空格 + 中文（葬送的 = 3 rune）-> runes[2:5] == "葬送的"
	titleWithEmoji := "🔥 葬送的芙莉莲 2023"
	pred, err := client.Predict(context.Background(), titleWithEmoji, "")
	if err != nil {
		t.Fatalf("Predict v2 失败: %v", err)
	}
	if pred.Protocol != "tslm_v2" || pred.Entities[0].Text != "葬送的" {
		t.Fatalf("[]rune 偏移切片错位: got %+v", pred.Entities)
	}

	// 二次相同输入必须命中 (sha1, model_hash) 缓存，不发 HTTP 请求
	pred2, err := client.Predict(context.Background(), titleWithEmoji, "")
	if err != nil || !pred2.FromCache {
		t.Fatalf("第二次请求未命中缓存: err=%v pred=%+v", err, pred2)
	}
	if v2Calls.Load() != 1 {
		t.Fatalf("缓存命中不应重复请求上游, calls=%d", v2Calls.Load())
	}

	// 验证 singleflight 并发去重（16 协程同时查询同一未缓存新标题 -> 仅 1 次上游 HTTP）
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = client.Predict(context.Background(), "🌟 进击的巨人 2013", "")
		}()
	}
	wg.Wait()
	if v2Calls.Load() != 2 {
		t.Fatalf("singleflight 未合并并发请求: want 2 total calls, got %d", v2Calls.Load())
	}
}

func TestExtModelV1FallbackAndFiveModes(t *testing.T) {
	var v1Calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/capabilities":
			w.WriteHeader(http.StatusNotFound) // 触发降级 v1
		case "/api/predict":
			v1Calls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"entities": []map[string]any{
					{"label": "CN_TITLE", "text": "模型覆盖标题", "confidence": 0.96, "source": "title"},
					{"label": "YEAR", "text": "2025", "confidence": 0.95, "source": "title"},
					{"label": "SEASON", "text": "S03", "confidence": 0.94, "source": "title"},
					{"label": "EPISODE", "text": "E11", "confidence": 0.94, "source": "title"},
				},
				"confidence": 0.95,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	neolex := metainfo.NewEngine(metainfo.ParseOptions{})

	// 1. ModeOff: 零 HTTP 请求
	cOff := NewClient(Config{Endpoint: srv.URL, Mode: ModeOff})
	hOff := NewHybridRecognizer(neolex, cOff)
	pmOff, err := hOff.Parse(context.Background(), "1917", "", nil, false)
	if err != nil || pmOff.SourceEngine != "neolex_v2" || v1Calls.Load() != 0 {
		t.Fatalf("ModeOff 不应请求模型: err=%v engine=%q calls=%d", err, pmOff.SourceEngine, v1Calls.Load())
	}

	// 2. ModeIngestAndFallback: 对高置信度标准标题不触发外置模型；对低置信歧义标题（纯数字 "1917"）触发 v1 兜底
	cFb := NewClient(Config{Endpoint: srv.URL, Mode: ModeIngestAndFallback, ConfidenceThreshold: 0.85})
	hFb := NewHybridRecognizer(neolex, cFb)
	pmHigh, _ := hFb.Parse(context.Background(), "Breaking.Bad.S01E01.1080p.BluRay.x264-GROUP", "", nil, false)
	if pmHigh.SourceEngine != "neolex_v2" || v1Calls.Load() != 0 {
		t.Fatalf("高置信标题不应触发 fallback: engine=%q calls=%d", pmHigh.SourceEngine, v1Calls.Load())
	}
	pmLow, _ := hFb.Parse(context.Background(), "1917", "", nil, false)
	if pmLow.CNName != "模型覆盖标题" || pmLow.SourceEngine != "hybrid" {
		t.Fatalf("低置信标题应触发 v1 兜底融合: %+v", pmLow)
	}

	// 3. ModeShadowCompare: 绝不改变线上返回结果，但后台记录 ShadowDiffs
	cShadow := NewClient(Config{Endpoint: srv.URL, Mode: ModeShadowCompare})
	hShadow := NewHybridRecognizer(neolex, cShadow)
	pmSh, err := hShadow.Parse(context.Background(), "Breaking.Bad.S01E01.1080p.BluRay.x264-GROUP", "", nil, false)
	if err != nil || pmSh.SourceEngine != "neolex_v2" || pmSh.CNName == "模型覆盖标题" {
		t.Fatalf("shadow_compare 严禁污染线上结果: %+v", pmSh)
	}
	// 等待异步 shadow 协程落盘
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cShadow.Metrics().ShadowCompared > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if cShadow.Metrics().ShadowDiffs == 0 || len(cShadow.ShadowDiffs()) == 0 {
		t.Fatalf("shadow_compare 应记录 Diff 指标: %+v", cShadow.Metrics())
	}

	// 4. ModeBatchAll: ParseBatch 走批量模型
	cBatch := NewClient(Config{Endpoint: srv.URL, Mode: ModeBatchAll})
	hBatch := NewHybridRecognizer(neolex, cBatch)
	batchRes, err := hBatch.ParseBatch(context.Background(), []domain.RecognizeInput{
		{Title: "Movie.A.2024.1080p"},
		{Title: "Movie.B.2024.1080p"},
	})
	if err != nil || len(batchRes) != 2 || batchRes[0].CNName != "模型覆盖标题" {
		t.Fatalf("batch_all 批量预测异常: err=%v res=%+v", err, batchRes)
	}
}

func TestExtModelCircuitBreakerTripsAndRecovers(t *testing.T) {
	var failMode atomic.Bool
	failMode.Store(true)
	var hits atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/capabilities" {
			_ = json.NewEncoder(w).Encode(map[string]any{"protocol": "v2", "supports_v2": true, "model_hash": "cb-v2"})
			return
		}
		hits.Add(1)
		if failMode.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model_hash": "cb-v2",
			"items": []map[string]any{{
				"confidence": 0.95,
				"entities":   []map[string]any{{"label": "CN_TITLE", "text": "熔断恢复成功", "confidence": 0.95, "source": "title"}},
			}},
		})
	}))
	defer srv.Close()

	client := NewClient(Config{
		Endpoint:         srv.URL,
		Mode:             ModePreferModel,
		CircuitThreshold: 3,
		CircuitCooldown:  120 * time.Millisecond,
	})
	neolex := metainfo.NewEngine(metainfo.ParseOptions{})
	hybrid := NewHybridRecognizer(neolex, client)

	// 连续 3 次 500 触发熔断，HybridRecognizer 全程无感退回 NeoLex v2 且不报错
	for i := 0; i < 3; i++ {
		pm, err := hybrid.Parse(context.Background(), "Dune.2021.2160p.WEB-DL.H265-GRP", "", nil, false)
		if err != nil || pm.SourceEngine != "neolex_v2" || pm.ENName != "Dune" {
			t.Fatalf("模型故障期间应无感退回 NeoLex v2: err=%v pm=%+v", err, pm)
		}
	}
	if !client.Metrics().CircuitOpen {
		t.Fatalf("连续 3 次失败后熔断器应开启")
	}

	// 熔断开启期内直接拒绝 HTTP 调用（hits 不增长）
	hitsBefore := hits.Load()
	_, err := client.Predict(context.Background(), "New.Title.2025", "")
	if err != ErrCircuitOpen || hits.Load() != hitsBefore {
		t.Fatalf("熔断开启期间不应放行上游 HTTP: err=%v before=%d after=%d", err, hitsBefore, hits.Load())
	}

	// 等待冷却后恢复服务，验证自动恢复
	failMode.Store(false)
	time.Sleep(150 * time.Millisecond)
	pmRec, err := hybrid.Parse(context.Background(), "Recovered.Title.2025.1080p", "", nil, false)
	if err != nil || pmRec.CNName != "熔断恢复成功" || client.Metrics().CircuitOpen {
		t.Fatalf("冷却后应自动恢复外置模型: err=%v pm=%+v metrics=%+v", err, pmRec, client.Metrics())
	}
}
