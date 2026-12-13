package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/auth"
	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/downloader"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
	"github.com/4Nest/moviepilot-neo-go/internal/scheduler"
)

func TestDecodeSiteRowFlexibleAcceptsStringNoteAndPublicBool(t *testing.T) {
	body := `{"name":"MockPT","url":"http://127.0.0.1:18080","rss":"http://127.0.0.1:18080/rss.php","public":true,"proxy":false,"render":false,"is_active":true,"note":"{\"sentinel_alert\":true}"}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/site/", bytes.NewBufferString(body))
	row, err := decodeSiteRowFlexible(req)
	if err != nil {
		t.Fatalf("decodeSiteRowFlexible 应兼容字符串 note 与布尔 public，实际错误: %v", err)
	}
	if row.Name != "MockPT" || row.Public != 1 || !row.IsActive {
		t.Fatalf("解析字段不符合预期: %+v", row)
	}
	if row.Note == nil || row.Note["sentinel_alert"] != true {
		t.Fatalf("字符串 note 未正确解码为 map: %+v", row.Note)
	}

	emptyNoteReq := httptest.NewRequest(http.MethodPost, "/api/v1/site/", bytes.NewBufferString(`{"name":"EmptyNote","url":"http://example.com","note":"{}"}`))
	row2, err := decodeSiteRowFlexible(emptyNoteReq)
	if err != nil {
		t.Fatalf("空对象字符串 note='{}' 解析失败: %v", err)
	}
	if row2.Note == nil {
		t.Fatalf("期望非 nil map，实际 nil")
	}
}

func TestTorrentInfoSerializesZeroDownloadVolumeFactor(t *testing.T) {
	item := domain.TorrentInfo{
		Title:                "Free.Release.1080p",
		DownloadVolumeFactor: 0,
		UploadVolumeFactor:   1,
	}
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("json.Marshal 失败: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("json.Unmarshal 失败: %v", err)
	}
	v, exists := m["downloadvolumefactor"]
	if !exists {
		t.Fatalf("downloadvolumefactor=0 不应被 omitempty 丢弃: %s", string(raw))
	}
	if num, ok := v.(float64); !ok || num != 0 {
		t.Fatalf("downloadvolumefactor 期望 0，实际 %#v", v)
	}
}

func TestLogManagerRestartMonotonicSeqAndTimestampOrder(t *testing.T) {
	dir := t.TempDir()
	mgr1, err := logging.NewManager(logging.Config{LogDir: dir, DefaultLevel: "INFO"})
	if err != nil {
		t.Fatal(err)
	}
	mgr1.Logger(domain.ScopeSystem).Info("first-run-1")
	time.Sleep(5 * time.Millisecond)
	mgr1.Logger(domain.ScopeSystem).Info("first-run-2")
	_ = mgr1.Close(context.Background())

	time.Sleep(10 * time.Millisecond)
	mgr2, err := logging.NewManager(logging.Config{LogDir: dir, DefaultLevel: "INFO"})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr2.Close(context.Background())
	mgr2.Logger(domain.ScopeSystem).Info("second-run-1")

	res, err := mgr2.Query(domain.LogQueryParams{Scope: domain.ScopeSystem, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) < 3 {
		t.Fatalf("跨重启应保留全部 3 条历史日志且不撞 Seq，实际=%d", len(res.Items))
	}
	for i := 1; i < len(res.Items); i++ {
		prev, cur := res.Items[i-1], res.Items[i]
		if prev.TimestampMs < cur.TimestampMs {
			t.Fatalf("日志未按时间戳倒序排列: [%d]=%d < [%d]=%d", i-1, prev.TimestampMs, i, cur.TimestampMs)
		}
		if prev.Seq <= cur.Seq && prev.TimestampMs == cur.TimestampMs {
			t.Fatalf("同毫秒日志 Seq 未倒序: prev=%d cur=%d", prev.Seq, cur.Seq)
		}
	}
	if res.Items[0].Message != "second-run-1" {
		t.Fatalf("最新日志应排在首位，实际=%q", res.Items[0].Message)
	}
}

type staticCfgStore map[string]any

func (s staticCfgStore) GetConfig(_ context.Context, key string) (any, bool, error) {
	v, ok := s[key]
	return v, ok, nil
}
func (s staticCfgStore) SetConfig(_ context.Context, key string, value any) error {
	s[key] = value
	return nil
}
func (s staticCfgStore) ListConfigs(_ context.Context) (map[string]any, error) {
	return s, nil
}

func TestSecurityImageDomainsAndLogRotateHotUpdate(t *testing.T) {
	ctx := context.Background()
	store := staticCfgStore{
		"Env:SECURITY_IMAGE_DOMAINS": []any{"doubanio.com", "https://lain.bgm.tv/pic"},
		"Env:TMDB_IMAGE_DOMAIN":      "image.tmdb.org",
	}
	srv := &Server{
		deps: Dependencies{
			Config: config.NewManager(&config.BootstrapConfig{}, store),
		},
	}
	if !srv.isAllowedImageProxyDomain(ctx, "https://img1.doubanio.com/view/photo/a.jpg") {
		t.Fatalf("子域名 img1.doubanio.com 应命中 doubanio.com 白名单")
	}
	if !srv.isAllowedImageProxyDomain(ctx, "https://image.tmdb.org/t/p/w500/x.jpg") {
		t.Fatalf("TMDB_IMAGE_DOMAIN 应自动放行")
	}
	if !srv.isAllowedImageProxyDomain(ctx, "https://lain.bgm.tv/pic/cover/a.jpg") {
		t.Fatalf("带协议路径的白名单项应提取域名放行")
	}
	if srv.isAllowedImageProxyDomain(ctx, "https://evil-example.com/a.jpg") {
		t.Fatalf("未在白名单内的域名应被拦截")
	}

	// 清空白名单时默认放行（交给 SSRF 校验）
	store["Env:SECURITY_IMAGE_DOMAINS"] = []any{}
	if !srv.isAllowedImageProxyDomain(ctx, "https://any-cdn.example.com/a.jpg") {
		t.Fatalf("白名单为空时应默认放行")
	}

	// 验证 NeoLog SetRotateMaxBytes 热更新与边界钳位
	mgr, err := logging.NewManager(logging.Config{LogDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close(ctx)
	mgr.SetRotateMaxBytes(25 * 1024 * 1024)
	if got := mgr.RotateMaxBytes(); got != 25*1024*1024 {
		t.Fatalf("SetRotateMaxBytes 未生效: got=%d", got)
	}
	mgr.SetRotateMaxBytes(100)
	if got := mgr.RotateMaxBytes(); got != 1*1024*1024 {
		t.Fatalf("过小阈值应钳位为 1MB: got=%d", got)
	}
	mgr.SetRotateMaxBytes(999 * 1024 * 1024)
	if got := mgr.RotateMaxBytes(); got != 200*1024*1024 {
		t.Fatalf("过大阈值应钳位为 200MB: got=%d", got)
	}
}

func TestHandleAddDownload_FlexiblePayloadAndErrorLogging(t *testing.T) {
	ctx := context.Background()
	logMgr, err := logging.NewManager(logging.Config{LogDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer logMgr.Close(ctx)

	dlMgr := downloader.NewMultiManager(nil)
	dlMgr.RegisterDriver(downloader.InstanceConfig{
		Name:    "Main",
		Type:    downloader.TypeQBittorrent,
		Default: true,
		Enabled: true,
	}, &stubOverlayDownloadDriver{})

	srv := &Server{
		deps: Dependencies{
			Downloader: dlMgr,
			Logs:       logMgr,
		},
	}

	// 1. 传入常见异构字段（seasons 对象、字符串 tmdbid/season/size/seeders、逗号分隔 labels、数字 volume_factor）不得再报 400
	heteroPayload := map[string]any{
		"downloader": "Main",
		"enclosure":  "magnet:?xt=urn:btih:1234567890abcdef1234567890abcdef12345678",
		"labels":     []string{"新番", "测试"},
		"tags":       "TAG1,TAG2",
		"torrent_in": map[string]any{
			"title":         "Blue Box S02E26 2026 1080p NF WEB-DL x264 DDP5.1-ADWeb",
			"enclosure":     "magnet:?xt=urn:btih:1234567890abcdef1234567890abcdef12345678",
			"site":          "3",
			"site_name":     "观众",
			"site_proxy":    1,
			"size":          "1028978114",
			"seeders":       "14",
			"volume_factor": 0,
			"labels":        "官方,中字,动画",
			"pubdate":       1791488732,
		},
		"media_in": map[string]any{
			"title":   "青之箱",
			"year":    2024,
			"type":    "电视剧",
			"tmdbid":  "207347",
			"tmdb_id": "207347",
			"season":  "2",
			"seasons": map[string]any{"1": []int{1, 2, 3}},
		},
	}
	raw, _ := json.Marshal(heteroPayload)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/download/add", bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.traceAndRecoverMiddleware(http.HandlerFunc(srv.handleAddDownload)).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("异构下载参数应宽容解码成功，实际 status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 2. 传入真正畸形 JSON 时，响应 detail 应包含具体解析错误，且 ScopeDownload 与 ScopeSystem 均记录 WARN 日志
	badReq := httptest.NewRequest(http.MethodPost, "/api/v1/download/add", strings.NewReader(`{"enclosure":`))
	badReq.Header.Set("Content-Type", "application/json")
	badRec := httptest.NewRecorder()
	srv.traceAndRecoverMiddleware(http.HandlerFunc(srv.handleAddDownload)).ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("畸形 JSON 应返回 400，实际 status=%d body=%s", badRec.Code, badRec.Body.String())
	}
	if !strings.Contains(badRec.Body.String(), "下载参数无效:") {
		t.Fatalf("400 响应应附带具体解析失败原因，实际 body=%s", badRec.Body.String())
	}

	dlLogs, err := logMgr.Query(domain.LogQueryParams{Scope: domain.ScopeDownload, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	foundDL := false
	for _, it := range dlLogs.Items {
		if strings.Contains(it.Message, "手动推送下载请求参数解析失败") {
			foundDL = true
			break
		}
	}
	if !foundDL {
		t.Fatalf("download 日志应记录参数解析失败 WARN，实际 items=%+v", dlLogs.Items)
	}

	sysLogs, err := logMgr.Query(domain.LogQueryParams{Scope: domain.ScopeSystem, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	foundSys := false
	for _, it := range sysLogs.Items {
		if strings.Contains(it.Message, "API 请求被拒") && it.Fields["path"] == "/api/v1/download/add" {
			foundSys = true
			break
		}
	}
	if !foundSys {
		t.Fatalf("system 日志应由全局中间件捕获 400 API 请求被拒，实际 items=%+v", sysLogs.Items)
	}
}

func TestTransferNowAndRunScheduler2GETWithAPIToken(t *testing.T) {
	ctx := context.Background()
	logMgr, err := logging.NewManager(logging.Config{LogDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer logMgr.Close(ctx)

	triggered := make(chan struct{}, 2)
	sched := scheduler.New(scheduler.Options{})
	if err := sched.Register(scheduler.JobConfig{
		ID:       scheduler.JobTransfer,
		Name:     "下载文件整理",
		Provider: "[系统]",
		LogScope: domain.ScopeTransfer,
		Fn: func(_ context.Context, _ scheduler.ProgressReporter) error {
			select {
			case triggered <- struct{}{}:
			default:
			}
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	defer sched.Stop(ctx)

	const testToken = "test-api-token-transfer-now"
	tmpDir := t.TempDir()
	boot := &config.BootstrapConfig{
		ConfigDir:         tmpDir,
		LogDir:            filepath.Join(tmpDir, "logs"),
		DBType:            "sqlite",
		DBSQLitePath:      filepath.Join(tmpDir, "user.db"),
		DBWALEnable:       true,
		SecretKey:         "transfer_now_test_secret",
		ResourceSecretKey: "transfer_now_test_res_secret",
		APIToken:          testToken,
		Superuser:         "admin",
		SuperuserPassword: "Admin@2026!",
	}
	database, err := db.Open(ctx, db.Config{Type: "sqlite", SQLitePath: boot.DBSQLitePath, WALEnable: true})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	authSvc := auth.NewService(boot, database, logMgr, nil, nil)
	if err := authSvc.EnsureDefaultAdmin(ctx); err != nil {
		t.Fatal(err)
	}

	srv := NewServer(Dependencies{
		Config:    config.NewManager(boot, database),
		DB:        database,
		Auth:      authSvc,
		Logs:      logMgr,
		Scheduler: sched,
	})

	// 1. 错误 token 必须被鉴权拒绝
	badReq := httptest.NewRequest(http.MethodGet, "/api/v1/transfer/now?token=wrong-token", nil)
	badRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusUnauthorized && badRec.Code != http.StatusForbidden {
		t.Fatalf("错误 token 应返回 401/403，实际 status=%d body=%s", badRec.Code, badRec.Body.String())
	}

	// 2. 老 MP 经典 GET /api/v1/transfer/now?token=... 应返回 200 并触发 JobTransfer
	getReq := httptest.NewRequest(http.MethodGet, "/api/v1/transfer/now?token="+testToken, nil)
	getRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/transfer/now 应返回 200，实际 status=%d body=%s", getRec.Code, getRec.Body.String())
	}
	var resp APIResponse
	if err := json.Unmarshal(getRec.Body.Bytes(), &resp); err != nil || !resp.Success {
		t.Fatalf("GET /api/v1/transfer/now 响应不符合预期: %s", getRec.Body.String())
	}
	select {
	case <-triggered:
	case <-time.After(2 * time.Second):
		t.Fatalf("GET /api/v1/transfer/now 未在 2s 内触发 JobTransfer")
	}

	// 3. POST /api/v1/transfer/now 继续保持兼容
	postReq := httptest.NewRequest(http.MethodPost, "/api/v1/transfer/now?token="+testToken, nil)
	postRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/transfer/now 应返回 200，实际 status=%d body=%s", postRec.Code, postRec.Body.String())
	}

	// 4. 老 MP GET /api/v1/system/runscheduler2?jobid=transfer&token=... 应返回 200
	rsReq := httptest.NewRequest(http.MethodGet, "/api/v1/system/runscheduler2?jobid="+scheduler.JobTransfer+"&token="+testToken, nil)
	rsRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rsRec, rsReq)
	if rsRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/system/runscheduler2 应返回 200，实际 status=%d body=%s", rsRec.Code, rsRec.Body.String())
	}
	var rsResp APIResponse
	if err := json.Unmarshal(rsRec.Body.Bytes(), &rsResp); err != nil || !rsResp.Success {
		t.Fatalf("GET /api/v1/system/runscheduler2 响应不符合预期: %s", rsRec.Body.String())
	}
}
