package main

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/chain"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func TestTransferNotifyAggregator_MergesFullSeasonAndWaitsForPendingUploads(t *testing.T) {
	var (
		mu      sync.Mutex
		emitted []*aggregatedTransferBatch
		pending atomic.Bool
	)
	pending.Store(true)

	agg := newTransferNotifyAggregator(
		40*time.Millisecond,
		30*time.Millisecond,
		2*time.Second,
		func(tmdbID int, title string, season int, downloadHash string) bool {
			return pending.Load()
		},
		func(_ context.Context, b *aggregatedTransferBatch) {
			mu.Lock()
			emitted = append(emitted, b)
			mu.Unlock()
		},
	)
	defer agg.CloseAndFlush()

	// 1. 模拟 115 慢速排队上传整季：E07 完成 -> 等待 120ms（远超 40ms debounce，但同季仍有在途上传）-> E08 完成 -> E09 完成
	base := chain.TransferCompleteEventPayload{
		TMDBID:        900101,
		Title:         "爱上草莓的季节",
		Year:          "2026",
		Category:      "日韩剧",
		MediaType:     domain.MediaTypeTV,
		Season:        1,
		ResourceTerm:  "1080p WEB-DL H264 AAC 2.0",
		DownloadHash:  "hash_strawberry_s01",
		CloudUploaded: true,
	}
	p7 := base
	p7.Episodes = []int{7}
	p7.FileSize = 1600 * 1024 * 1024
	agg.Add(p7)

	time.Sleep(110 * time.Millisecond)
	mu.Lock()
	midCount := len(emitted)
	mu.Unlock()
	if midCount != 0 {
		t.Fatalf("同季仍有在途 115 上传时不应提前发单集刷屏通知，实际已发 %d 条", midCount)
	}

	p8 := base
	p8.Episodes = []int{8}
	p8.FileSize = 1790 * 1024 * 1024
	agg.Add(p8)

	p9 := base
	p9.Episodes = []int{9}
	p9.FileSize = 1620 * 1024 * 1024
	agg.Add(p9)

	// 队列全部传完，pending 归零 -> 聚合器应在极短时间内合并发出唯一 1 条通知
	pending.Store(false)
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(emitted)
		mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	time.Sleep(80 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if len(emitted) != 1 {
		t.Fatalf("期望整季 3 集合并成 1 条通知，实际发出 %d 条", len(emitted))
	}
	b := emitted[0]
	if b.FileCount != 3 {
		t.Fatalf("期望 FileCount=3，实际 %d", b.FileCount)
	}
	wantEps := []int{7, 8, 9}
	if !reflect.DeepEqual(b.sortedEpisodes(), wantEps) {
		t.Fatalf("期望合并集数 %v，实际 %v", wantEps, b.sortedEpisodes())
	}
	if gotSE := formatCompactSeasonEpisode(b.Season, b.sortedEpisodes()); gotSE != "S01E07-E09" {
		t.Fatalf("期望 season_episode=S01E07-E09，实际 %q", gotSE)
	}
	wantSize := int64(1600+1790+1620) * 1024 * 1024
	if b.TotalSize != wantSize {
		t.Fatalf("期望累加大小 %d，实际 %d", wantSize, b.TotalSize)
	}
}

func TestTransferNotifyAggregator_SeparatesDifferentSeasonsAndFlushesOnClose(t *testing.T) {
	var (
		mu      sync.Mutex
		emitted []*aggregatedTransferBatch
	)
	agg := newTransferNotifyAggregator(
		5*time.Second, // 故意设置长防抖，验证 CloseAndFlush 停机不丢消息
		time.Second,
		time.Minute,
		nil,
		func(_ context.Context, b *aggregatedTransferBatch) {
			mu.Lock()
			emitted = append(emitted, b)
			mu.Unlock()
		},
	)

	agg.Add(chain.TransferCompleteEventPayload{TMDBID: 1001, Title: "药屋少女", MediaType: domain.MediaTypeTV, Season: 1, Episodes: []int{1}})
	agg.Add(chain.TransferCompleteEventPayload{TMDBID: 1001, Title: "药屋少女", MediaType: domain.MediaTypeTV, Season: 1, Episodes: []int{2}})
	agg.Add(chain.TransferCompleteEventPayload{TMDBID: 1001, Title: "药屋少女", MediaType: domain.MediaTypeTV, Season: 2, Episodes: []int{1}})

	agg.CloseAndFlush()

	mu.Lock()
	defer mu.Unlock()
	if len(emitted) != 2 {
		t.Fatalf("不同季（S01 与 S02）应各自合并，共发出 2 条通知，实际 %d 条", len(emitted))
	}
	gotBySeason := map[int]int{}
	for _, b := range emitted {
		gotBySeason[b.Season] = b.FileCount
	}
	if gotBySeason[1] != 2 || gotBySeason[2] != 1 {
		t.Fatalf("各季聚合数量不符: %+v", gotBySeason)
	}
}

func TestTransferFailNotifyAggregator_CoalescesAndUnfoldsReason(t *testing.T) {
	var (
		mu      sync.Mutex
		emitted []*aggregatedTransferFailBatch
	)
	agg := newTransferFailNotifyAggregator(
		40*time.Millisecond,
		2*time.Second,
		func(_ context.Context, b *aggregatedTransferFailBatch) {
			mu.Lock()
			emitted = append(emitted, b)
			mu.Unlock()
		},
	)
	defer agg.CloseAndFlush()

	// 模拟整季 13 集因 115 风控冷却连续失败
	for ep := 1; ep <= 13; ep++ {
		agg.Add(chain.TransferFailedEventPayload{
			TMDBID:    285574,
			Title:     "与你相恋到生命尽头",
			MediaType: domain.MediaTypeTV,
			Season:    1,
			Episodes:  []int{ep},
			SrcPath:   fmt.Sprintf("/media/Raw/Anime/Kimi.S01E%02d.mkv", ep),
			Reason:    "115 接口触发限流或风控冷却中 token=secret123",
		})
	}

	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(emitted)
		mu.Unlock()
		if n >= 1 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	time.Sleep(80 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if len(emitted) != 1 {
		t.Fatalf("期望 13 集连续失败合并为 1 条汇总通知，实际发出 %d 条", len(emitted))
	}

	msg := buildTransferFailedNotification(emitted[0], time.Date(2026, 12, 13, 15, 30, 0, 0, time.UTC))
	if !strings.Contains(msg.Title, "与你相恋到生命尽头") || !strings.Contains(msg.Title, "S01E01-E13") || !strings.Contains(msg.Title, "共 13 个文件") {
		t.Fatalf("汇总失败标题不符合预期: %s", msg.Title)
	}
	if strings.Contains(msg.RichHTML, "<details") || strings.Contains(msg.RichHTML, "<summary") {
		t.Fatalf("整理失败原因必须直接外显，严禁折叠进 <details>: %s", msg.RichHTML)
	}
	for _, forbidden := range []string{"<h1", "<h2", "<h3", "<blockquote"} {
		if strings.Contains(strings.ToLower(msg.RichHTML), forbidden) {
			t.Fatalf("RichHTML 包含禁止标签 %q: %s", forbidden, msg.RichHTML)
		}
	}
	if !strings.Contains(msg.RichHTML, "115 接口触发限流或风控冷却中") {
		t.Fatalf("RichHTML 缺少明文失败原因: %s", msg.RichHTML)
	}
	if strings.Contains(msg.RichHTML, "secret123") || strings.Contains(msg.Text, "secret123") {
		t.Fatalf("失败通知严禁泄漏凭据明文: text=%s html=%s", msg.Text, msg.RichHTML)
	}
}
