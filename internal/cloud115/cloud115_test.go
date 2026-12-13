package cloud115

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func TestQoSPreemptionAndCloudGuard(t *testing.T) {
	// API 桶限 5 QPS（首令牌即时，后续每 200ms 放行 1 个），验证 P0 严格抢占 P1/P2
	sched := NewQoSScheduler("u115", 5, 5, 2*time.Second, nil, nil)
	defer sched.Close()

	// 先消耗初始令牌桶余量
	for i := 0; i < 5; i++ {
		if err := sched.Acquire(context.Background(), domain.QoSP2Backfill, BucketAPI); err != nil {
			t.Fatalf("预热令牌失败: %v", err)
		}
	}

	var mu sync.Mutex
	var order []domain.QoSPriority
	var wg sync.WaitGroup

	// 按倒序入队 P2 -> P1 -> P0，确保进入等待队列后再按优先级抢占出队
	enqueue := func(p domain.QoSPriority) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := sched.Acquire(context.Background(), p, BucketAPI); err != nil {
				t.Errorf("Acquire(%d) 意外失败: %v", p, err)
				return
			}
			mu.Lock()
			order = append(order, p)
			mu.Unlock()
		}()
	}

	enqueue(domain.QoSP2Backfill)
	time.Sleep(15 * time.Millisecond)
	enqueue(domain.QoSP1Transfer)
	time.Sleep(15 * time.Millisecond)
	enqueue(domain.QoSP0Realtime)
	wg.Wait()

	if len(order) != 3 || order[0] != domain.QoSP0Realtime || order[1] != domain.QoSP1Transfer || order[2] != domain.QoSP2Backfill {
		t.Fatalf("QoS 抢占顺序错误，期望 [0 1 2]，实际 %v", order)
	}

	// 触发 CloudGuard 熔断，校验 P1/P2 立刻冻结返回 ErrCloudGuardFrozen
	sched.TripGuard(context.Background(), "HTTP 429", 5*time.Second)
	if !sched.GuardState().Tripped || !sched.GuardState().FrozenP1P2 {
		t.Fatalf("CloudGuard 状态应为已熔断并冻结 P1/P2")
	}
	if err := sched.Acquire(context.Background(), domain.QoSP1Transfer, BucketAPI); err != ErrCloudGuardFrozen {
		t.Fatalf("期望 ErrCloudGuardFrozen，实际 %v", err)
	}
	if err := sched.Acquire(context.Background(), domain.QoSP2Backfill, BucketAPI); err != ErrCloudGuardFrozen {
		t.Fatalf("期望 ErrCloudGuardFrozen，实际 %v", err)
	}
	sched.ResetGuard()
	if sched.GuardState().Tripped {
		t.Fatalf("ResetGuard 后应恢复正常")
	}
}

func TestDualChannelAuthHotSwitchAndDirectLinkCache(t *testing.T) {
	var cookieCalls atomic.Int32
	var openAPICalls atomic.Int32
	var lastCookieUA atomic.Value
	cookieReturn429 := atomic.Bool{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/authDeviceCode":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"uid": "u1", "time": 1000, "sign": "s1", "qrcode": "qr://pkce"},
			})
		case "/get/status/":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":  0,
				"state": 1,
				"data":  map[string]any{"status": 2, "msg": "ok"},
			})
		case "/open/deviceCodeToToken":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"access_token": "tok_init", "refresh_token": "ref_1", "expires_in": 7200},
			})
		case "/open/refreshToken":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{"access_token": "tok_refreshed", "refresh_token": "ref_2", "expires_in": 7200},
			})
		case "/api/1.0/tv/1.0/token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": 1,
				"data":  map[string]any{"uid": "tv_uid", "time": 2000, "sign": "tv_s", "qrcode": "qr://tv"},
			})
		case "/app/1.0/tv/1.0/login/qrcode":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": 1,
				"data":  map[string]any{"cookie": map[string]string{"UID": "123", "CID": "456", "SEID": "789"}},
			})
		case "/files/download":
			cookieCalls.Add(1)
			lastCookieUA.Store(r.Header.Get("User-Agent"))
			if cookieReturn429.Load() {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			exp := time.Now().Add(30 * time.Minute).Unix()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state":     true,
				"file_url":  fmt.Sprintf("https://cdn.115.test/video.mkv?t=%d&k=secret_sig", exp),
				"file_name": "video.mkv",
				"file_size": 1024000,
			})
		case "/open/ufile/downurl":
			// 首次检验 401 自动刷新令牌重试
			if r.Header.Get("Authorization") == "Bearer tok_init" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			openAPICalls.Add(1)
			exp := time.Now().Add(40 * time.Minute).Unix()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"f1": map[string]any{
						"file_name": "video.mkv",
						"file_size": 1024000,
						"pick_code": "pc_hot",
						"url":       map[string]any{"url": fmt.Sprintf("https://openapi-cdn.115.test/video.mkv?x-oss-expires=%d&sign=abc", exp)},
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli := NewClient(Config{
		StorageSlug:     "u115",
		OpenAPIBaseURL:  srv.URL,
		PassportBaseURL: srv.URL,
		QRCodeBaseURL:   srv.URL,
		WebAPIBaseURL:   srv.URL,
		ChannelPriority: PriorityCookieFirst,
		APIQPS:          100,
		DownURLQPS:      100,
		GuardCooldown:   30 * time.Second,
	})
	defer cli.Close()

	// 1. PKCE 扫码登录流程
	sess, err := cli.GeneratePKCEQRCode(context.Background())
	if err != nil || sess.QRCode != "qr://pkce" {
		t.Fatalf("PKCE 生成失败: %v", err)
	}
	poll, err := cli.PollPKCEStatus(context.Background())
	if err != nil || poll.Status != 2 {
		t.Fatalf("PKCE 轮询失败: %v", err)
	}

	// 2. 多端 TV Cookie 扫码登录流程
	ckSess, err := cli.GenerateCookieQRCode(context.Background(), AppTV)
	if err != nil || ckSess.UID != "tv_uid" {
		t.Fatalf("TV Cookie 扫码令牌失败: %v", err)
	}
	ckPoll, err := cli.PollCookieQRCode(context.Background(), "tv_uid")
	if err != nil || ckPoll.Status != 2 || !cli.HasCookieChannel() {
		t.Fatalf("TV Cookie 扫码登录失败: %v", err)
	}

	// 3. 并发请求同一 pick_code（Infuse UA 透传 + singleflight 折叠）
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			link, err := cli.ResolveDirectLink(context.Background(), domain.CloudLinkRequest{
				StorageSlug: "u115",
				PickCode:    "pc_1",
				UserAgent:   "Infuse/7.8",
				Priority:    domain.QoSP0Realtime,
			})
			if err != nil {
				t.Errorf("直链解析失败: %v", err)
				return
			}
			if !strings.Contains(link.URL, "cdn.115.test") {
				t.Errorf("意外直链: %s", link.URL)
			}
		}()
	}
	wg.Wait()
	if got := cookieCalls.Load(); got != 1 {
		t.Fatalf("singleflight 折叠失败，期望 1 次 Cookie 调用，实际 %d 次", got)
	}
	if ua, _ := lastCookieUA.Load().(string); ua != "Infuse/7.8" {
		t.Fatalf("未透传真实客户端 UA，实际=%q", ua)
	}

	// 4. 模拟 CloudGuard 触发后，P0 依然优先回退有效直链缓存
	cli.QoS().TripGuard(context.Background(), "test_guard", 10*time.Second)
	cachedLink, err := cli.ResolveDirectLink(context.Background(), domain.CloudLinkRequest{
		StorageSlug: "u115",
		PickCode:    "pc_1",
		UserAgent:   "Infuse/7.8",
		Priority:    domain.QoSP0Realtime,
	})
	if err != nil || !cachedLink.FromCache {
		t.Fatalf("CloudGuard 冷却期内 P0 应命中缓存，实际 err=%v cached=%+v", err, cachedLink)
	}
	cli.QoS().ResetGuard()

	// 5. Cookie 通道触发 429 单边冷却 -> 自动无感热切至 OpenAPI 通道（并触发 401 刷新重试）
	cookieReturn429.Store(true)
	hotLink, err := cli.ResolveDirectLink(context.Background(), domain.CloudLinkRequest{
		StorageSlug: "u115",
		PickCode:    "pc_hot",
		UserAgent:   "VidHub/1.7",
		Priority:    domain.QoSP0Realtime,
	})
	if err != nil {
		t.Fatalf("单边冷却热切 OpenAPI 失败: %v", err)
	}
	if hotLink.Channel != "openapi" || !strings.Contains(hotLink.URL, "openapi-cdn.115.test") {
		t.Fatalf("期望热切至 openapi 通道，实际 channel=%s url=%s", hotLink.Channel, RedactURL(hotLink.URL))
	}
	if openAPICalls.Load() != 1 {
		t.Fatalf("期望 1 次刷新后 OpenAPI downurl 调用，实际 %d", openAPICalls.Load())
	}

	// 验证 URL 脱敏绝不泄露 k= 或 sign=
	redacted := RedactURL("https://cdn.115.test/a.mkv?t=1700000000&k=SUPER_SECRET&sign=SIG123")
	if strings.Contains(redacted, "SUPER_SECRET") || strings.Contains(redacted, "SIG123") {
		t.Fatalf("URL 脱敏失效: %s", redacted)
	}
}

func TestUploadRapidChallengeReconcileAndOSSMultipartResume(t *testing.T) {
	tmpDir := t.TempDir()
	// 构造 12 MiB 本地文件用于测试单遍哈希、二次挑战、秒传冗余收敛与 OSS 断点续传
	fileA := filepath.Join(tmpDir, "movie_rapid.mkv")
	dataA := bytes.Repeat([]byte("ABCDEFGH01234567"), 4096) // 64 KiB
	if err := os.WriteFile(fileA, dataA, 0o644); err != nil {
		t.Fatal(err)
	}
	expectedRangeSHA1 := func(b []byte, start, end int) string {
		sum := sha1.Sum(b[start : end+1])
		return strings.ToUpper(hex.EncodeToString(sum[:]))
	}(dataA, 100, 1023)

	// 记录冗余副本是否被精准删除
	var deletedIDs []string
	var initCallCount atomic.Int32
	var challengeVerified atomic.Bool

	// 模拟 OSS 分片服务器（含中断续传验证）
	var ossMu sync.Mutex
	ossParts := make(map[int]OSSPart)
	var failSecondPartOnce atomic.Bool
	failSecondPartOnce.Store(true)
	var ossAuthChecked atomic.Bool

	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/open/upload/init":
			_ = r.ParseForm()
			fname := r.FormValue("file_name")
			if fname == "movie_rapid.mkv" {
				n := initCallCount.Add(1)
				if n == 1 {
					// Step 1 返回 700 二次认证挑战
					_ = json.NewEncoder(w).Encode(map[string]any{
						"code":  0,
						"state": true,
						"data": map[string]any{
							"code":       700,
							"sign_key":   "sk_1",
							"sign_check": "100-1023",
							"pick_code":  "pc_rapid",
						},
					})
					return
				}
				if r.FormValue("sign_val") == expectedRangeSHA1 && r.FormValue("sign_key") == "sk_1" {
					challengeVerified.Store(true)
				}
				// Step 2 返回秒传成功（file_id=9002 冗余副本）
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code":  0,
					"state": true,
					"data": map[string]any{
						"status":    2,
						"file_id":   "9002",
						"pick_code": "pc_rapid",
					},
				})
				return
			}
			// 非秒传，返回 OSS 参数
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":  0,
				"state": true,
				"data": map[string]any{
					"status":    1,
					"pick_code": "pc_oss",
					"bucket":    "bkt115",
					"object":    "obj/big.mkv",
					"callback": map[string]string{
						"callback":     `{"callbackUrl":"http://cb"}`,
						"callback_var": `{"x:uid":"1"}`,
					},
				},
			})
		case r.URL.Path == "/open/folder/get_info" && r.Method == http.MethodGet:
			fid := r.URL.Query().Get("file_id")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"file_id":       fid,
					"file_name":     "movie_rapid.mkv",
					"file_category": "1",
					"size_byte":     len(dataA),
					"pick_code":     "pc_rapid",
				},
			})
		case r.URL.Path == "/open/folder/get_info" && r.Method == http.MethodPost:
			_ = r.ParseForm()
			p := r.FormValue("path")
			if strings.HasSuffix(p, "movie_rapid.mkv") {
				// 路径查询返回已保留的既有同内容 ID=9001（触发冗余副本 9002 收敛）
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": map[string]any{
						"file_id":       "9001",
						"file_name":     "movie_rapid.mkv",
						"file_category": "1",
						"size_byte":     len(dataA),
						"pick_code":     "pc_9001",
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"file_id":       "9500",
					"file_name":     filepath.Base(p),
					"file_category": "1",
					"size_byte":     12 * 1024 * 1024,
					"pick_code":     "pc_oss_done",
				},
			})
		case r.URL.Path == "/open/ufile/files":
			fullSHA1 := sha1.Sum(dataA)
			shaHex := hex.EncodeToString(fullSHA1[:])
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": []map[string]any{
					{"fid": "9001", "fn": "movie_rapid.mkv", "fc": "1", "fs": len(dataA), "sha1": shaHex, "pc": "pc_9001"},
					{"fid": "9002", "fn": "movie_rapid.mkv", "fc": "1", "fs": len(dataA), "sha1": shaHex, "pc": "pc_rapid"},
				},
			})
		case r.URL.Path == "/open/ufile/delete":
			_ = r.ParseForm()
			deletedIDs = append(deletedIDs, r.FormValue("file_ids"))
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "state": true})
		case r.URL.Path == "/open/upload/get_token":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"endpoint":        srvURL,
					"AccessKeyId":     "ak_test",
					"AccessKeySecret": "sk_secret",
					"SecurityToken":   "sts_token",
				},
			})
		case r.URL.Path == "/open/upload/resume":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"bucket": "bkt115",
					"object": "obj/big.mkv",
					"callback": map[string]string{
						"callback":     `{"callbackUrl":"http://cb_fresh"}`,
						"callback_var": `{"x:uid":"1"}`,
					},
				},
			})
		case strings.HasPrefix(r.URL.Path, "/bkt115/"):
			if strings.HasPrefix(r.Header.Get("Authorization"), "OSS ak_test:") && r.Header.Get("x-oss-security-token") == "sts_token" {
				ossAuthChecked.Store(true)
			}
			q := r.URL.Query()
			switch {
			case r.Method == http.MethodPost && q.Has("uploads"):
				_, _ = w.Write([]byte(`<InitiateMultipartUploadResult><UploadId>up_001</UploadId></InitiateMultipartUploadResult>`))
			case r.Method == http.MethodPut && q.Has("partNumber"):
				pnum, _ := strconv.Atoi(q.Get("partNumber"))
				body, _ := io.ReadAll(r.Body)
				if pnum == 2 && failSecondPartOnce.Swap(false) {
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`<Error><Code>InternalError</Code><Message>injected network drop</Message></Error>`))
					return
				}
				etag := fmt.Sprintf(`"etag-%d"`, pnum)
				ossMu.Lock()
				ossParts[pnum] = OSSPart{PartNumber: pnum, ETag: etag, Size: int64(len(body))}
				ossMu.Unlock()
				w.Header().Set("ETag", etag)
				w.WriteHeader(http.StatusOK)
			case r.Method == http.MethodGet && q.Has("uploadId"):
				ossMu.Lock()
				var sb strings.Builder
				sb.WriteString(`<ListPartsResult><IsTruncated>false</IsTruncated>`)
				for _, p := range ossParts {
					sb.WriteString(fmt.Sprintf(`<Part><PartNumber>%d</PartNumber><ETag>%s</ETag><Size>%d</Size></Part>`, p.PartNumber, p.ETag, p.Size))
				}
				sb.WriteString(`</ListPartsResult>`)
				ossMu.Unlock()
				_, _ = w.Write([]byte(sb.String()))
			case r.Method == http.MethodPost && q.Has("uploadId"):
				if r.Header.Get("x-oss-callback") == "" {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"state": true})
			case r.Method == http.MethodDelete && q.Has("uploadId"):
				w.WriteHeader(http.StatusNoContent)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	cli := NewClient(Config{
		StorageSlug:        "u115",
		OpenAPIBaseURL:     srv.URL,
		OpenAPI:            OpenAPICredential{AccessToken: "tok_ok"},
		APIQPS:             100,
		DownURLQPS:         100,
		RapidConfirmDelays: []time.Duration{5 * time.Millisecond, 5 * time.Millisecond},
	})
	defer cli.Close()

	// 1. 测试 700 二次认证 + 秒传 + 同名同 SHA1 冗余副本收敛
	item, err := cli.Upload(context.Background(), FileItem{FileID: "100", Path: "/media/"}, fileA, "movie_rapid.mkv", nil)
	if err != nil {
		t.Fatalf("秒传上传失败: %v", err)
	}
	if !challengeVerified.Load() {
		t.Fatalf("700 sign_check 闭区间大写 SHA1 二次认证未正确校验")
	}
	if item.FileID != "9001" {
		t.Fatalf("冗余副本收敛应返回保留项 9001，实际 %s", item.FileID)
	}
	if len(deletedIDs) != 1 || deletedIDs[0] != "9002" {
		t.Fatalf("应仅删除本次冗余副本 9002，实际删除列表=%v", deletedIDs)
	}

	// 2. 测试 12 MiB 文件两分片（10 MiB + 2 MiB）OSS 上传中断 + ListParts 断点续传恢复
	fileB := filepath.Join(tmpDir, "big_resume.mkv")
	bigData := bytes.Repeat([]byte("Z"), 12*1024*1024)
	if err := os.WriteFile(fileB, bigData, 0o644); err != nil {
		t.Fatal(err)
	}
	// 首次上传第 2 片注入失败，但第 1 片已落盘续传状态
	if _, err := cli.Upload(context.Background(), FileItem{FileID: "100", Path: "/media/"}, fileB, "big_resume.mkv", nil); err == nil {
		t.Fatalf("期望首次上传在第 2 片注入失败")
	}
	resumes := cli.SnapshotPendingResumes()
	if len(resumes) != 1 {
		t.Fatalf("中断后应保留 1 条分片续传断点，实际 %d", len(resumes))
	}

	// 二次上传应命中 ListParts 校验并跳过第 1 片续传完成
	resItem, err := cli.Upload(context.Background(), FileItem{FileID: "100", Path: "/media/"}, fileB, "big_resume.mkv", nil)
	if err != nil {
		t.Fatalf("分片断点续传失败: %v", err)
	}
	if !ossAuthChecked.Load() {
		t.Fatalf("未发送 OSS V1 HMAC-SHA1 Authorization 与 STS Token 头")
	}
	if resItem.FileID != "9500" {
		t.Fatalf("续传完成应返回 9500，实际 %s", resItem.FileID)
	}
	if len(cli.SnapshotPendingResumes()) != 0 {
		t.Fatalf("上传完成后应自动清理续传断点")
	}
}

func TestTreeSyncLifeEventOpenAPIFallbackAndCIDHeal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/ufile/files":
			cid := r.URL.Query().Get("cid")
			if cid == "10" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": []map[string]any{
						{"fid": "11", "fn": "ep01.mkv", "fc": "1", "fs": 1000, "pc": "pc11"},
					},
				})
				return
			}
			if cid == "99" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 0,
					"data": []map[string]any{
						{"fid": "991", "fn": "healed.mkv", "fc": "1", "fs": 2000, "pc": "pc991"},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": []any{}})
		case "/open/folder/get_info":
			// 单 cid 局部自愈回查缺失的 parent_cid=99
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"file_id":       "99",
					"file_name":     "Season 01",
					"file_category": "0",
					"paths":         []map[string]any{{"file_id": "0", "file_name": "根目录"}, {"file_id": "10", "file_name": "media"}},
				},
			})
		case "/behavior/detail":
			nowTS := time.Now().Unix()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"code":  0,
				"data": map[string]any{
					"count":     3,
					"next_page": false,
					"list": []map[string]any{
						// 浏览视频事件（type=8）必须被忽略，不污染目录树
						{
							"id": "e-browse", "type": 8, "file_id": "11", "parent_id": "10",
							"file_name": "ep01.mkv", "pick_code": "pc11", "file_size": 1000, "file_category": 1, "update_time": nowTS,
						},
						// 上传新文件（type=2）到未缓存父目录 99 -> 触发单点自愈
						{
							"id": "e1", "type": 2, "file_id": "992", "parent_id": "99",
							"file_name": "ep02.mkv", "pick_code": "pc992", "file_size": 3000, "file_category": 1, "update_time": nowTS,
						},
						// 旧事件（update_time < cursor）用于验证截断
						{
							"id": "e-old", "type": 22, "file_id": "11", "parent_id": "10",
							"file_name": "ep01.mkv", "file_category": 1, "update_time": nowTS - 3600,
						},
					},
				},
			})
		}
	}))
	defer srv.Close()

	// 场景 A：Cookie + OpenAPI -> 走 /behavior/detail LifeEvent + 缺失 parent_cid=99 单点自愈 + 忽略 browse 事件 + 同秒幂等去重
	cli := NewClient(Config{
		StorageSlug:    "u115",
		OpenAPIBaseURL: srv.URL,
		WebAPIBaseURL:  srv.URL,
		OpenAPI:        OpenAPICredential{AccessToken: "tok"},
		Cookies:        []CookieCredential{{ID: "c1", App: AppWeb, Cookie: "UID=1;CID=2;SEID=3"}},
		APIQPS:         100,
	})
	defer cli.Close()

	syncer := NewTreeSynchronizer(cli, []WatchRoot{{CID: "10", CloudPath: "/media/"}})
	cold, err := syncer.ColdStartBuild(context.Background(), "10", "/media/")
	if err != nil || cold.Mode != "cold_start" || len(cold.Changes) != 1 {
		t.Fatalf("冷启动建树失败: err=%v res=%+v", err, cold)
	}
	inc, err := syncer.SyncIncremental(context.Background())
	if err != nil || inc.Mode != "life_event" {
		t.Fatalf("LifeEvent 增量同步失败: err=%v res=%+v", err, inc)
	}
	if len(inc.HealedCID) != 1 || inc.HealedCID[0] != "99" {
		t.Fatalf("期望对缺失父 cid=99 触发单点自愈，实际 healed=%v", inc.HealedCID)
	}
	if len(inc.Changes) != 1 || inc.Changes[0].RemoteFileID != "992" || inc.Changes[0].Kind != TreeChangeAdd {
		t.Fatalf("期望仅产生 1 条 992 add 变更（忽略 type=8 浏览与过期删除），实际=%+v", inc.Changes)
	}
	if node, _ := cli.TreeStore().GetByFileID(context.Background(), "u115", "992"); node == nil || !strings.HasSuffix(node.CloudPath, "/media/Season 01/ep02.mkv") {
		t.Fatalf("自愈后新节点路径错误: %+v", node)
	}
	// 同秒再次同步应被事件 ID 去重，不重复产生事件
	inc2, err := syncer.SyncIncremental(context.Background())
	if err != nil || inc2.Mode != "life_event" || len(inc2.Changes) != 0 {
		t.Fatalf("同秒重复拉取应幂等返回 0 变更: err=%v res=%+v", err, inc2)
	}

	// 场景 B：仅 OpenAPI（无 Cookie）-> 自动降级 P2 监控目录巡检
	cliOpenOnly := NewClient(Config{
		StorageSlug:    "u115",
		OpenAPIBaseURL: srv.URL,
		OpenAPI:        OpenAPICredential{AccessToken: "tok"},
		APIQPS:         100,
	})
	defer cliOpenOnly.Close()
	syncOpen := NewTreeSynchronizer(cliOpenOnly, []WatchRoot{{CID: "10", CloudPath: "/media/"}})
	pollRes, err := syncOpen.SyncIncremental(context.Background())
	if err != nil || pollRes.Mode != "openapi_poll" || len(pollRes.Changes) != 1 {
		t.Fatalf("纯 OpenAPI 降级巡检失败: err=%v res=%+v", err, pollRes)
	}
}

func TestTreeSyncLifeEventOrderTypesAndErrorDetail(t *testing.T) {
	nowTS := time.Now().Unix()
	var gotDateParam string
	returnErr := false

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/behavior/detail" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if returnErr {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": false,
				"errno": 99,
				"error": "请重新登录",
			})
			return
		}
		gotDateParam = r.URL.Query().Get("date")
		// 模拟 115 倒序返回：最新(delete 22) -> 改名(24) -> 上传(2) -> 建目录(17)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"state": true,
			"code":  0,
			"data": map[string]any{
				"count":     4,
				"next_page": false,
				"list": []map[string]any{
					{"id": "ev4", "type": 22, "file_id": "201", "parent_id": "200", "file_name": "temp.mkv", "file_category": 1, "update_time": nowTS + 3},
					{"id": "ev3", "type": 24, "file_id": "202", "parent_id": "200", "file_name": "final.mkv", "pick_code": "pc202", "file_size": 4096, "file_category": 1, "update_time": nowTS + 2},
					{"id": "ev2", "type": 2, "file_id": "201", "parent_id": "200", "file_name": "temp.mkv", "pick_code": "pc201", "file_size": 1024, "file_category": 1, "update_time": nowTS + 1},
					{"id": "ev1", "type": 17, "file_id": "200", "parent_id": "0", "file_name": "Anime", "pick_code": "pc200", "file_category": 0, "update_time": nowTS},
				},
			},
		})
	}))
	defer srv.Close()

	cli := NewClient(Config{
		StorageSlug:   "u115",
		WebAPIBaseURL: srv.URL,
		Cookies:       []CookieCredential{{ID: "c1", App: AppWeb, Cookie: "UID=1;CID=2;SEID=3"}},
		APIQPS:        100,
	})
	defer cli.Close()
	_ = cli.TreeStore().SetCursor(context.Background(), "u115", nowTS)

	syncer := NewTreeSynchronizer(cli, nil)
	res, err := syncer.SyncIncremental(context.Background())
	if err != nil || res.Mode != "life_event" {
		t.Fatalf("正序重放同步失败: err=%v res=%+v", err, res)
	}
	if gotDateParam == "" {
		t.Fatalf("当日增量应携带 date=YYYY-MM-DD 加速查询")
	}
	// 正序执行：ev1(17 new_folder add) -> ev2(2 upload add) -> ev3(24 rename) -> ev4(22 delete)
	if len(res.Changes) != 4 {
		t.Fatalf("期望 4 条事件，实际 %d: %+v", len(res.Changes), res.Changes)
	}
	if res.Changes[0].Kind != TreeChangeAdd || !res.Changes[0].IsDir || res.Changes[0].CloudPath != "/Anime/" {
		t.Fatalf("ev1 type=17 应为新增目录 /Anime/，实际=%+v", res.Changes[0])
	}
	if res.Changes[1].Kind != TreeChangeAdd || res.Changes[1].CloudPath != "/Anime/temp.mkv" {
		t.Fatalf("ev2 应在建目录之后直接命中缓存，实际=%+v", res.Changes[1])
	}
	if res.Changes[2].Kind != TreeChangeRename || res.Changes[2].CloudPath != "/Anime/final.mkv" {
		t.Fatalf("ev3 type=24 应为改名事件，实际=%+v", res.Changes[2])
	}
	if res.Changes[3].Kind != TreeChangeDelete || res.Changes[3].OldCloudPath != "/Anime/temp.mkv" {
		t.Fatalf("ev4 type=22 应为删除事件，实际=%+v", res.Changes[3])
	}
	// 201 应已从树缓存删除（未被倒序复活），200 与 202 保留
	if n, _ := cli.TreeStore().GetByFileID(context.Background(), "u115", "201"); n != nil {
		t.Fatalf("已删除节点 201 不应残留在缓存树中: %+v", n)
	}
	if n, _ := cli.TreeStore().GetByFileID(context.Background(), "u115", "200"); n == nil {
		t.Fatalf("新建目录 200 应保留在缓存树中")
	}

	// 验证失败响应透传 errno 与 error 文案
	returnErr = true
	_, err = syncer.SyncIncremental(context.Background())
	if err == nil || !strings.Contains(err.Error(), "errno=99") || !strings.Contains(err.Error(), "请重新登录") {
		t.Fatalf("错误信息应透传 errno 与文案，实际: %v", err)
	}
}

func TestOfflineBTAndShareTreeReceive(t *testing.T) {
	var receivedIDs string
	var renameCalls []string
	var moveCalls []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/offline/get_quota_info":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"count": 100, "surplus": 95}})
		case "/open/offline/add_task_urls":
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "state": true})
		case "/open/offline/get_task_list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 0,
				"data": map[string]any{
					"tasks": []map[string]any{
						{"info_hash": "0123456789abcdef0123456789abcdef01234567", "name": "Test.Show", "status": 2, "percentDone": 100.0},
					},
				},
			})
		case "/share/snap":
			if r.URL.Query().Get("cid") == "0" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true,
					"data": map[string]any{
						"count": 1,
						"list":  []map[string]any{{"cid": "dir1", "n": "Season 1", "s": 0}},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"data": map[string]any{
					"count": 1,
					"list":  []map[string]any{{"fid": "f101", "n": "S01E01.mkv", "s": 5000000}},
				},
			})
		case "/share/receive":
			_ = r.ParseForm()
			receivedIDs = r.FormValue("file_id")
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true})
		case "/open/ufile/update":
			_ = r.ParseForm()
			renameCalls = append(renameCalls, r.FormValue("file_id")+"->"+r.FormValue("file_name"))
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "state": true})
		case "/open/ufile/move":
			_ = r.ParseForm()
			moveCalls = append(moveCalls, r.FormValue("file_ids")+"@"+r.FormValue("to_cid"))
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "state": true})
		}
	}))
	defer srv.Close()

	cli := NewClient(Config{
		StorageSlug:    "u115",
		OpenAPIBaseURL: srv.URL,
		WebAPIBaseURL:  srv.URL,
		OpenAPI:        OpenAPICredential{AccessToken: "tok"},
		Cookies:        []CookieCredential{{ID: "c1", App: AppWeb, Cookie: "UID=1;CID=2;SEID=3"}},
		APIQPS:         100,
	})
	defer cli.Close()

	// 1. 磁力离线与防重
	mag := "magnet:?xt=urn:btih:0123456789ABCDEF0123456789ABCDEF01234567&dn=Test.Show"
	rec, err := cli.AddOfflineTask(context.Background(), mag, "500", "600")
	if err != nil || rec.TransferState != "pending" {
		t.Fatalf("离线提交失败: err=%v rec=%+v", err, rec)
	}
	if _, err := cli.AddOfflineTask(context.Background(), mag, "500", "600"); err != ErrOfflineDuplicated {
		t.Fatalf("重复磁力应被状态机拦截，实际 err=%v", err)
	}
	ready, err := cli.PollOfflineTasks(context.Background())
	if err != nil || len(ready) != 1 {
		t.Fatalf("轮询离线完成任务失败: err=%v ready=%+v", err, ready)
	}
	if err := cli.MarkOfflineTransferred(context.Background(), rec.InfoHash); err != nil {
		t.Fatalf("标记已秒移失败: %v", err)
	}
	ready2, _ := cli.PollOfflineTasks(context.Background())
	if len(ready2) != 0 {
		t.Fatalf("已秒移任务不应再被重复返回")
	}

	// 2. Bencode .torrent 精确 InfoHash 提取
	torrentBytes := []byte("d4:infod6:lengthi1234e4:name10:sample.mkv12:piece lengthi16384e6:pieces20:12345678901234567890ee")
	parsedTor, err := ParseTorrentBytes(torrentBytes)
	if err != nil || len(parsedTor.InfoHash) != 40 || parsedTor.Name != "sample.mkv" {
		t.Fatalf("解析 torrent 失败: err=%v parsed=%+v", err, parsedTor)
	}

	// 3. 分享链接解析 + 递归树 + 勾选转存
	sInfo, err := ParseShareLink("https://115cdn.com/s/sw3abc123?password=9x8y")
	if err != nil || sInfo.ShareCode != "sw3abc123" || sInfo.ReceiveCode != "9x8y" {
		t.Fatalf("分享链接解析失败: err=%v info=%+v", err, sInfo)
	}
	tree, err := cli.SnapShareTree(context.Background(), sInfo.ShareCode, sInfo.ReceiveCode, 3)
	if err != nil || len(tree) != 1 || len(tree[0].Children) != 1 || tree[0].Children[0].FileID != "f101" {
		t.Fatalf("分享树解析失败: err=%v tree=%+v", err, tree)
	}
	if err := cli.ReceiveShareFiles(context.Background(), sInfo.ShareCode, sInfo.ReceiveCode, []string{"f101"}, "600"); err != nil || receivedIDs != "f101" {
		t.Fatalf("分享勾选转存失败: err=%v received=%s", err, receivedIDs)
	}

	// 4. 云端先改名（含伴生字幕）后秒移
	err = cli.CloudRenameAndMove(
		context.Background(),
		FileItem{FileID: "m1", Name: "raw_ep1.mkv"},
		[]FileItem{{FileID: "s1", Name: "raw_ep1.zh-cn.ass"}},
		"Show - S01E01.mkv",
		"600",
	)
	if err != nil {
		t.Fatalf("先改名后秒移失败: %v", err)
	}
	if len(renameCalls) != 2 || renameCalls[1] != "s1->Show - S01E01.zh-cn.ass" {
		t.Fatalf("伴生字幕未同步改名: %v", renameCalls)
	}
	if len(moveCalls) != 1 || moveCalls[0] != "m1,s1@600" {
		t.Fatalf("秒移顺序或参数错误: %v", moveCalls)
	}

	// 5. ed2k 与 Base32 磁力解析验证
	ed2kParsed, err := ParseOfflineURL("ed2k://|file|Movie.2024.mkv|1048576|0123456789ABCDEF0123456789ABCDEF|/")
	if err != nil || ed2kParsed.Kind != "ed2k" || ed2kParsed.InfoHash != "ed2k:0123456789abcdef0123456789abcdef" {
		t.Fatalf("ed2k 解析失败: err=%v parsed=%+v", err, ed2kParsed)
	}
	b32Parsed, err := ParseOfflineURL("magnet:?xt=urn:btih:MFRGGZDFMZTWQ2LKNNWG23TPOBYXE43U&dn=Base32Test")
	if err != nil || len(b32Parsed.InfoHash) != 40 || b32Parsed.Name != "Base32Test" {
		t.Fatalf("Base32 磁力解析失败: err=%v parsed=%+v", err, b32Parsed)
	}
}

func TestTokenBucketSmoothSingleCapacityNoBurst(t *testing.T) {
	// 单令牌平滑桶：QPS=20（间隔 50ms），连续 4 次 Acquire 必须耗时 >= 120ms，杜绝冷启动瞬间并发突刺
	sched := NewQoSScheduler("u115", 20, 20, 5*time.Second, nil, nil)
	defer sched.Close()
	start := time.Now()
	for i := 0; i < 4; i++ {
		if err := sched.Acquire(context.Background(), domain.QoSP1Transfer, BucketAPI); err != nil {
			t.Fatalf("Acquire %d 失败: %v", i, err)
		}
	}
	if elapsed := time.Since(start); elapsed < 120*time.Millisecond {
		t.Fatalf("单令牌桶应平滑节拍防突刺，4 次 Acquire 期望 >=120ms，实际 %v", elapsed)
	}
}

func TestOpenAPISteppedCooldownIsolatesHealthyCookieAndAutoRecovers(t *testing.T) {
	var getInfoCalls atomic.Int32
	var cookieCalls atomic.Int32
	failFirstOnly := atomic.Bool{}
	failFirstOnly.Store(true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/folder/get_info":
			n := getInfoCalls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if failFirstOnly.Load() && n == 1 {
				_, _ = w.Write([]byte(`{"code":40500,"message":"已达到当前访问上限"}`))
				return
			}
			_, _ = w.Write([]byte(`{"code":0,"data":{"file_id":"fid_ok","file_name":"Anime","file_category":"0"}}`))
		case "/files/download":
			cookieCalls.Add(1)
			exp := time.Now().Add(30 * time.Minute).Unix()
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state":     true,
				"file_url":  fmt.Sprintf("https://cdn.115.test/play.mkv?t=%d", exp),
				"file_name": "play.mkv",
				"file_size": 1024,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// 配置最大冷却 150ms 便于单测快速验证 Tier 1 短退避自动等待与恢复
	cli := NewClient(Config{
		StorageSlug:     "u115",
		OpenAPIBaseURL:  srv.URL,
		WebAPIBaseURL:   srv.URL,
		ChannelPriority: PriorityCookieFirst,
		APIQPS:          100,
		DownURLQPS:      100,
		GuardCooldown:   150 * time.Millisecond,
		OpenAPI: OpenAPICredential{
			AccessToken: "tok_ok",
			ExpiresIn:   7200,
			RefreshTime: time.Now().Unix(),
		},
		Cookies: []CookieCredential{
			{ID: "ck-web", App: AppWeb, Cookie: "UID=1; CID=2; SEID=3"},
		},
	})
	defer cli.Close()

	// 1. P1 GetItemStrict 首次命中“已达到当前访问上限”：
	//    - 有健康 Cookie 通道，绝不触发全局 TripGuard；
	//    - Tier 1 短冷却自动等待 150ms 后平滑试探重试 1 次并成功，档位归零！
	item, err := cli.GetItemStrict(context.Background(), "/media/Anime")
	if err != nil || item == nil || item.FileID != "fid_ok" {
		t.Fatalf("期望 Tier 1 短退避自动等待并自愈成功，实际 item=%+v err=%v", item, err)
	}
	if getInfoCalls.Load() != 2 {
		t.Fatalf("期望 1 次触发 + 1 次退避重试共 2 次调用，实际 %d", getInfoCalls.Load())
	}
	if cli.QoS().IsGlobalGuardActive() {
		t.Fatalf("存在健康 Cookie 通道时，OpenAPI 限流严禁触发全局 TripGuard 连坐 P0 播放")
	}
	if cooling, _, tier, _, _ := cli.QoS().ChannelGuardInfo("openapi"); cooling || tier != 0 {
		t.Fatalf("恢复成功后 OpenAPI 冷却与档位应归零，实际 cooling=%v tier=%d", cooling, tier)
	}

	// 2. 手动模拟 OpenAPI 进入较长冷却（L2），验证 P0 播放直链依然无感走健康 Cookie 成功
	cli.QoS().CoolChannel("openapi", 10*time.Minute)
	if cli.QoS().IsGlobalGuardActive() {
		t.Fatalf("OpenAPI 单通道冷却不应触发全局熔断")
	}
	link, err := cli.ResolveDirectLink(context.Background(), domain.CloudLinkRequest{
		StorageSlug: "u115",
		PickCode:    "pc_play_1",
		Priority:    domain.QoSP0Realtime,
	})
	if err != nil || link == nil || !strings.HasPrefix(link.Channel, "cookie") {
		t.Fatalf("OpenAPI 冷却期间 P0 播放必须无感走健康 Cookie 成功，实际 link=%+v err=%v", link, err)
	}
	if cookieCalls.Load() != 1 {
		t.Fatalf("期望 Cookie 通道调用 1 次，实际 %d", cookieCalls.Load())
	}

	// 3. 验证快照导出/恢复与 ResetGuard 一键全清
	snap := cli.QoS().ExportGuardSnapshot()
	if _, has := snap.Channels["openapi"]; !has {
		t.Fatalf("导出快照应包含 openapi 冷却态: %+v", snap)
	}
	sched2 := NewQoSScheduler("u115", 10, 10, 10*time.Minute, nil, nil)
	defer sched2.Close()
	sched2.RestoreGuardSnapshot(snap)
	if !sched2.IsChannelCooling("openapi") {
		t.Fatalf("RestoreGuardSnapshot 应恢复未过期的 openapi 冷却态")
	}
	sched2.ResetGuard()
	if sched2.IsChannelCooling("openapi") || sched2.IsGlobalGuardActive() {
		t.Fatalf("ResetGuard 应一次性清空全局与所有单通道冷却")
	}
}

func TestGetItemStrictAndListDirSingleflightCoalesce(t *testing.T) {
	var getInfoCalls atomic.Int32
	var listDirCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(40 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/open/folder/get_info":
			getInfoCalls.Add(1)
			_, _ = w.Write([]byte(`{"code":0,"data":{"file_id":"fid_sf","file_name":"Anime","file_category":"0"}}`))
		case "/open/ufile/files":
			listDirCalls.Add(1)
			_, _ = w.Write([]byte(`{"code":0,"data":[{"fid":"f1","fn":"ep01.mkv","fc":"1","fs":1024,"pc":"pc1"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli := NewClient(Config{
		StorageSlug:    "u115",
		OpenAPIBaseURL: srv.URL,
		APIQPS:         100,
		DownURLQPS:     100,
		OpenAPI: OpenAPICredential{
			AccessToken: "tok_sf",
			ExpiresIn:   7200,
			RefreshTime: time.Now().Unix(),
		},
	})
	defer cli.Close()

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			it, err := cli.GetItemStrict(context.Background(), "/media/Anime/日番")
			if err != nil || it == nil || it.FileID != "fid_sf" {
				t.Errorf("并发 GetItemStrict 失败: it=%+v err=%v", it, err)
			}
		}()
		go func() {
			defer wg.Done()
			list, err := cli.ListDir(context.Background(), domain.QoSP1Transfer, "fid_sf", "/media/Anime/日番")
			if err != nil || len(list) != 1 || list[0].FileID != "f1" {
				t.Errorf("并发 ListDir 失败: list=%+v err=%v", list, err)
			}
		}()
	}
	wg.Wait()

	if getInfoCalls.Load() != 1 {
		t.Fatalf("8 并发 GetItemStrict 应单飞合并为 1 次调用，实际 %d 次", getInfoCalls.Load())
	}
	if listDirCalls.Load() != 1 {
		t.Fatalf("8 并发 ListDir 应单飞合并为 1 次调用，实际 %d 次", listDirCalls.Load())
	}
}
