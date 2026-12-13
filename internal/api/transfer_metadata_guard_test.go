package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/api"
	"github.com/4Nest/moviepilot-neo-go/internal/auth"
	"github.com/4Nest/moviepilot-neo-go/internal/cache"
	"github.com/4Nest/moviepilot-neo-go/internal/chain"
	"github.com/4Nest/moviepilot-neo-go/internal/cloud115"
	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/eventbus"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
)

type guardStubMetaGateway struct {
	mu    sync.Mutex
	media *domain.MediaInfo
	err   error
}

func (g *guardStubMetaGateway) SearchMedia(_ context.Context, _ string, _ domain.MediaType, _ int) ([]domain.MediaInfo, error) {
	return nil, nil
}
func (g *guardStubMetaGateway) RecognizeMedia(_ context.Context, _ *domain.ParsedMedia) (*domain.MediaInfo, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.err != nil {
		return nil, g.err
	}
	if g.media == nil {
		return nil, nil
	}
	cp := *g.media
	return &cp, nil
}
func (g *guardStubMetaGateway) GetMediaDetail(_ context.Context, _ string, _ string, _ domain.MediaType) (*domain.MediaInfo, error) {
	return nil, nil
}
func (g *guardStubMetaGateway) GetEpisodeAirDates(_ context.Context, _, _, _ int, _ string) ([]chain.EpisodeAirDate, error) {
	return nil, nil
}
func (g *guardStubMetaGateway) GetEpisodeGroups(_ context.Context, _ int) ([]chain.EpisodeGroupSummary, error) {
	return nil, nil
}
func (g *guardStubMetaGateway) Discover(_ context.Context, _ string, _ string, _ map[string]string) ([]domain.MediaInfo, error) {
	return nil, nil
}

type guardMockCloudExec struct {
	mu          sync.Mutex
	uploadCalls int
	uploaded    []string
	renamed     map[string]string
	moved       map[string]string
}

func (m *guardMockCloudExec) UploadToCloud(_ context.Context, _ string, _ string, targetCloudPath string) (*chain.CloudUploadResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.uploadCalls++
	m.uploaded = append(m.uploaded, targetCloudPath)
	return &chain.CloudUploadResult{
		RemoteFileID: "fid-guard-1",
		PickCode:     "pc-guard-1",
		CloudPath:    targetCloudPath,
		Rapid:        true,
	}, nil
}
func (m *guardMockCloudExec) RenameCloudFile(_ context.Context, _, fid, newName string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.renamed == nil {
		m.renamed = make(map[string]string)
	}
	m.renamed[fid] = newName
	return nil
}
func (m *guardMockCloudExec) MoveCloudFile(_ context.Context, _, fid, targetDir string) (*chain.CloudUploadResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.moved == nil {
		m.moved = make(map[string]string)
	}
	m.moved[fid] = targetDir
	newName := m.renamed[fid]
	if newName == "" {
		newName = "moved.mkv"
	}
	return &chain.CloudUploadResult{
		RemoteFileID: fid,
		PickCode:     "pc-" + fid,
		CloudPath:    targetDir + "/" + newName,
	}, nil
}

type guardMockStrmWriter struct {
	mu    sync.Mutex
	calls int
}

func (w *guardMockStrmWriter) WriteAtomicStrm(_ context.Context, _ string, _ *domain.StrmRecord) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls++
	return nil
}

func TestManualTransferMetadataHardGuardBlocksUnrecognizedUploadAndWritesFailureHistory(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()

	boot := &config.BootstrapConfig{
		ProjectName:                      "MoviePilot",
		Host:                             "127.0.0.1",
		Port:                             3819,
		ConfigDir:                        tmpDir,
		LogDir:                           filepath.Join(tmpDir, "logs"),
		DBType:                           "sqlite",
		DBSQLitePath:                     filepath.Join(tmpDir, "guard.db"),
		DBWALEnable:                      true,
		SecretKey:                        "guard_test_secret_key_001",
		ResourceSecretKey:                "guard_test_res_secret_001",
		APIToken:                         "guard_test_api_token",
		Superuser:                        "admin",
		SuperuserPassword:                "Admin@2026!",
		AccessTokenExpireMinutes:         60,
		ResourceAccessTokenExpireSeconds: 1800,
	}
	database, err := db.Open(ctx, db.Config{Type: "sqlite", SQLitePath: boot.DBSQLitePath, WALEnable: true})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	cfgMgr := config.NewManager(boot, database)
	logMgr, err := logging.NewManager(logging.Config{LogDir: boot.LogDir, DefaultLevel: "INFO"})
	if err != nil {
		t.Fatal(err)
	}
	defer logMgr.Close(ctx)

	bus := eventbus.New(32)
	defer bus.Close()
	authSvc := auth.NewService(boot, database, logMgr, nil, nil)
	if err := authSvc.EnsureDefaultAdmin(ctx); err != nil {
		t.Fatal(err)
	}

	dlDir := filepath.Join(tmpDir, "downloads")
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}
	srcFile := filepath.Join(dlDir, "Interstellar.2014.1080p.BluRay.H264-Test.mkv")
	if err := os.WriteFile(srcFile, []byte("mock-interstellar"), 0o644); err != nil {
		t.Fatal(err)
	}

	gw := &guardStubMetaGateway{err: errors.New("TMDB 读取响应失败: /movie/157336: timeout")}
	engine := metainfo.NewEngine(metainfo.ParseOptions{})
	mediaChain := chain.NewMediaChain(engine, gw)

	cloudExec := &guardMockCloudExec{}
	strmWriter := &guardMockStrmWriter{}
	tc := chain.NewTransferChain(chain.TransferChainDeps{
		Projector: domain.PathProjector{
			LocalRoot: filepath.Join(tmpDir, "media"),
			CloudRoot: "/media",
			StrmRoot:  filepath.Join(tmpDir, "strm"),
		},
		CloudExec:    cloudExec,
		StrmWriter:   strmWriter,
		HistoryStore: chain.NewDBTransferHistoryStore(database),
		Events:       bus,
		Logger:       logMgr.Logger(domain.ScopeTransfer),
	})

	srv := api.NewServer(api.Dependencies{
		Config:        cfgMgr,
		DB:            database,
		Logs:          logMgr,
		Cache:         cache.NewShardedLRU(128, 4),
		Bus:           bus,
		Auth:          authSvc,
		Recognizer:    engine,
		MediaChain:    mediaChain,
		TransferChain: tc,
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	tok := loginTestToken(t, ts.URL, "admin", "Admin@2026!")

	// 1. 纯预览 dry_run=true 仍应允许返回预览结果，不写失败历史
	_, dryBody := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/transfer/manual", tok, map[string]any{
		"path":           srcFile,
		"target_storage": "u115",
		"dry_run":        true,
	})
	var dryResp struct {
		Success bool `json:"success"`
		Data    struct {
			Items []map[string]any `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(dryBody, &dryResp); err != nil || !dryResp.Success || len(dryResp.Data.Items) != 1 {
		t.Fatalf("dry_run 预览不应被硬护栏拦截: err=%v body=%s", err, string(dryBody))
	}

	// 2. 实际执行整理但识别失败/超时：必须拦截，禁止上传 115 或写 STRM，且记录 status=0 失败历史
	_, execBody := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/transfer/manual", tok, map[string]any{
		"path":           srcFile,
		"target_storage": "u115",
		"dry_run":        false,
	})
	var failResp api.APIResponse
	if err := json.Unmarshal(execBody, &failResp); err != nil || failResp.Success {
		t.Fatalf("未命中有效元数据时实际整理必须拦截失败: err=%v body=%s", err, string(execBody))
	}
	if !strings.Contains(failResp.Message, "元数据识别失败或超时，已阻止未识别文件名入库") {
		t.Fatalf("失败消息应包含明确中文拦截原因，实际=%q", failResp.Message)
	}
	if cloudExec.uploadCalls != 0 {
		t.Fatalf("未识别时严禁上传 115，实际上传次数=%d (%v)", cloudExec.uploadCalls, cloudExec.uploaded)
	}
	if strmWriter.calls != 0 {
		t.Fatalf("未识别时严禁生成 STRM，实际写入次数=%d", strmWriter.calls)
	}
	rows, total, err := database.ListTransferHistory(ctx, "", nil, 1, 10)
	if err != nil || total != 1 || len(rows) != 1 {
		t.Fatalf("拦截后应记录 1 条失败历史，实际 total=%d err=%v", total, err)
	}
	if rows[0].Status || rows[0].TMDBID != 0 || !strings.Contains(rows[0].ErrMsg, "元数据识别失败或超时，已阻止未识别文件名入库") {
		t.Fatalf("失败历史字段不符合预期: %+v", rows[0])
	}

	// 3. 即使 Recognize 返回了不带任何外部 ID 的裸 MediaInfo，也必须拦截
	gw.mu.Lock()
	gw.err = nil
	gw.media = &domain.MediaInfo{Title: "Interstellar", Year: "2014", Type: domain.MediaTypeMovie}
	gw.mu.Unlock()
	_, bareBody := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/transfer/manual", tok, map[string]any{
		"path":           srcFile,
		"target_storage": "u115",
	})
	var bareResp api.APIResponse
	_ = json.Unmarshal(bareBody, &bareResp)
	if bareResp.Success || cloudExec.uploadCalls != 0 {
		t.Fatalf("无有效外部 ID 的裸 MediaInfo 也应被拦截，resp=%+v uploads=%d", bareResp, cloudExec.uploadCalls)
	}

	// 4. 调用方显式指定 tmdbid 时允许放行上传 115，且写入 status=1 成功历史
	_, explicitBody := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/transfer/manual", tok, map[string]any{
		"path":           srcFile,
		"target_storage": "u115",
		"tmdbid":         157336,
		"type_name":      "电影",
	})
	var explicitResp api.APIResponse
	if err := json.Unmarshal(explicitBody, &explicitResp); err != nil || !explicitResp.Success {
		t.Fatalf("显式指定 tmdbid 时应允许放行，实际 err=%v body=%s", err, string(explicitBody))
	}
	if cloudExec.uploadCalls != 1 {
		t.Fatalf("显式指定 tmdbid 放行后应上传 115 1 次，实际=%d", cloudExec.uploadCalls)
	}

	// 5. 识别命中有效 TMDB 元数据后正常使用中文片名上传 115 并写入 STRM
	gw.mu.Lock()
	gw.err = nil
	gw.media = &domain.MediaInfo{Title: "星际穿越", Year: "2014", Type: domain.MediaTypeMovie, TMDBID: 157336}
	gw.mu.Unlock()
	_, okBody := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/transfer/manual", tok, map[string]any{
		"path":           srcFile,
		"target_storage": "u115",
	})
	var okResp api.APIResponse
	if err := json.Unmarshal(okBody, &okResp); err != nil || !okResp.Success {
		t.Fatalf("有效元数据识别后应整理成功，实际 err=%v body=%s", err, string(okBody))
	}
	if cloudExec.uploadCalls != 2 || !strings.Contains(cloudExec.uploaded[1], "星际穿越") {
		t.Fatalf("有效识别后应以中文名上传 115，实际 uploaded=%v", cloudExec.uploaded)
	}
	if strmWriter.calls == 0 {
		t.Fatalf("有效识别上传后应正常写 STRM")
	}
	rowsAfter, _, _ := database.ListTransferHistory(ctx, "", nil, 1, 10)
	if len(rowsAfter) != 1 || !rowsAfter[0].Status || rowsAfter[0].TMDBID != 157336 || rowsAfter[0].Title != "星际穿越" {
		t.Fatalf("成功整理后历史应更新为《星际穿越》tmdbid=157336，实际=%+v", rowsAfter)
	}
}

func TestManualTransferOverridesEpisodeGroupSeasonZeroAndFolderFlags(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()

	boot := &config.BootstrapConfig{
		ProjectName:                      "MoviePilot",
		Host:                             "127.0.0.1",
		Port:                             3820,
		ConfigDir:                        tmpDir,
		LogDir:                           filepath.Join(tmpDir, "logs"),
		DBType:                           "sqlite",
		DBSQLitePath:                     filepath.Join(tmpDir, "manual_overrides.db"),
		DBWALEnable:                      true,
		SecretKey:                        "override_test_secret_key_001",
		ResourceSecretKey:                "override_test_res_secret_001",
		APIToken:                         "override_test_api_token",
		Superuser:                        "admin",
		SuperuserPassword:                "Admin@2026!",
		AccessTokenExpireMinutes:         60,
		ResourceAccessTokenExpireSeconds: 1800,
	}
	database, err := db.Open(ctx, db.Config{Type: "sqlite", SQLitePath: boot.DBSQLitePath, WALEnable: true})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	// 配置默认目录规则开启 library_type_folder=true 与 library_category_folder=true
	defaultRoot := filepath.Join(tmpDir, "default_lib")
	_ = database.SetConfig(ctx, "Directories", []map[string]any{{
		"name":                    "默认",
		"library_path":            defaultRoot,
		"library_storage":         "local",
		"library_type_folder":     true,
		"library_category_folder": true,
	}})

	cfgMgr := config.NewManager(boot, database)
	logMgr, err := logging.NewManager(logging.Config{LogDir: boot.LogDir, DefaultLevel: "INFO"})
	if err != nil {
		t.Fatal(err)
	}
	defer logMgr.Close(ctx)

	bus := eventbus.New(32)
	defer bus.Close()
	authSvc := auth.NewService(boot, database, logMgr, nil, nil)
	if err := authSvc.EnsureDefaultAdmin(ctx); err != nil {
		t.Fatal(err)
	}

	engine := metainfo.NewEngine(metainfo.ParseOptions{})
	gw := &guardStubMetaGateway{
		media: &domain.MediaInfo{
			Title:    "胆大党",
			Year:     "2024",
			Type:     domain.MediaTypeTV,
			TMDBID:   240411,
			Category: "日番",
		},
	}
	mediaChain := chain.NewMediaChain(engine, gw)

	tc := chain.NewTransferChain(chain.TransferChainDeps{
		Projector: domain.PathProjector{
			LocalRoot: defaultRoot,
			CloudRoot: "/media",
			StrmRoot:  filepath.Join(tmpDir, "strm"),
		},
		LocalExec:    localCopyExecForTest{},
		HistoryStore: chain.NewDBTransferHistoryStore(database),
		Events:       bus,
		Logger:       logMgr.Logger(domain.ScopeTransfer),
	})

	srv := api.NewServer(api.Dependencies{
		Config:        cfgMgr,
		DB:            database,
		Logs:          logMgr,
		Cache:         cache.NewShardedLRU(128, 4),
		Bus:           bus,
		Auth:          authSvc,
		Recognizer:    engine,
		MediaChain:    mediaChain,
		TransferChain: tc,
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	tok := loginTestToken(t, ts.URL, "admin", "Admin@2026!")

	dlDir := filepath.Join(tmpDir, "downloads")
	_ = os.MkdirAll(dlDir, 0o755)
	customLib := filepath.Join(tmpDir, "custom_lib")

	// 1. season=2 + episode_offset=EP-12 + episode_part=Part1 + episode_group + 自定义 dest_root：
	//    校验预览 GET /api/v1/transfer/name 与实盘 POST /api/v1/transfer/manual 与 DB 三端一致！
	srcA := filepath.Join(dlDir, "[SubsPlease] Dandadan - S01E13 (1080p) [Test].mkv")
	_ = os.WriteFile(srcA, []byte("dandadan-ep13"), 0o644)

	_, prevBody := doAuthedJSON(t, http.MethodGet,
		ts.URL+"/api/v1/transfer/name?filename="+url.QueryEscape(srcA)+"&season=2&episode_offset=EP-12&episode_part=Part1&episode_group=eg-123&dest_root="+url.QueryEscape(customLib),
		tok, nil)
	var prevResp struct {
		Success bool `json:"success"`
		Data    struct {
			Name string `json:"name"`
		} `json:"data"`
	}
	if err := json.Unmarshal(prevBody, &prevResp); err != nil || !prevResp.Success {
		t.Fatalf("预览请求失败: err=%v body=%s", err, string(prevBody))
	}

	_, execBody := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/transfer/manual", tok, map[string]any{
		"path":           srcA,
		"dest_root":      customLib,
		"transfer_type":  "copy",
		"season":         2,
		"episode_offset": "EP-12",
		"episode_part":   "Part1",
		"episode_group":  "eg-123",
	})
	var execResp struct {
		Success bool                `json:"success"`
		Data    chain.TransferOutcome `json:"data"`
	}
	if err := json.Unmarshal(execBody, &execResp); err != nil || !execResp.Success {
		t.Fatalf("手动整理失败: err=%v body=%s", err, string(execBody))
	}

	if !strings.HasPrefix(prevResp.Data.Name, "电视剧/日番/胆大党 (2024)/Season 02/") ||
		!strings.Contains(prevResp.Data.Name, "S02E01") ||
		!strings.Contains(prevResp.Data.Name, "Part1") {
		t.Fatalf("预览相对路径未生效 season=2/EP-12/Part1/folderFlags: got=%q", prevResp.Data.Name)
	}
	if execResp.Data.MediaRelPath.String() != prevResp.Data.Name {
		t.Fatalf("实盘相对路径与预览不一致: prev=%q exec=%q", prevResp.Data.Name, execResp.Data.MediaRelPath.String())
	}
	rowsA, _, _ := database.ListTransferHistory(ctx, "胆大党", nil, 1, 10)
	if len(rowsA) != 1 || rowsA[0].Seasons != "S02" || rowsA[0].Episodes != "E01" || rowsA[0].EpisodeGroup != "eg-123" {
		t.Fatalf("DB 历史记录应为 S02 E01 eg-123，实际=%+v", rowsA)
	}

	// 2. 验证 S00E00（season=0, episodes=[0]）与绝对集番剧默认季 S01
	srcZero := filepath.Join(dlDir, "Sherlock.S00E00.Special.1080p.mkv")
	_ = os.WriteFile(srcZero, []byte("sherlock-s00e00"), 0o644)
	gw.mu.Lock()
	gw.media = &domain.MediaInfo{Title: "神探夏洛克", Year: "2010", Type: domain.MediaTypeTV, TMDBID: 19885, Category: "欧美剧"}
	gw.mu.Unlock()
	_, zeroBody := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/transfer/manual", tok, map[string]any{
		"path":          srcZero,
		"dest_root":     customLib,
		"transfer_type": "copy",
	})
	var zeroResp api.APIResponse
	if err := json.Unmarshal(zeroBody, &zeroResp); err != nil || !zeroResp.Success {
		t.Fatalf("S00E00 整理失败: err=%v body=%s", err, string(zeroBody))
	}
	rowsZ, _, _ := database.ListTransferHistory(ctx, "神探夏洛克", nil, 1, 10)
	if len(rowsZ) != 1 || rowsZ[0].Seasons != "S00" || rowsZ[0].Episodes != "E00" {
		t.Fatalf("S00E00 历史应精确记录 S00/E00，实际=%+v", rowsZ)
	}

	srcAbs := filepath.Join(dlDir, "[LoliHouse] Sousou no Frieren - 28 [1080p].mkv")
	_ = os.WriteFile(srcAbs, []byte("frieren-28"), 0o644)
	gw.mu.Lock()
	gw.media = &domain.MediaInfo{Title: "葬送的芙莉莲", Year: "2023", Type: domain.MediaTypeTV, TMDBID: 209867, Category: "日番"}
	gw.mu.Unlock()
	_, absBody := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/transfer/manual", tok, map[string]any{
		"path":          srcAbs,
		"dest_root":     customLib,
		"transfer_type": "copy",
	})
	var absResp api.APIResponse
	if err := json.Unmarshal(absBody, &absResp); err != nil || !absResp.Success {
		t.Fatalf("绝对集番剧整理失败: err=%v body=%s", err, string(absBody))
	}
	rowsAbs, _, _ := database.ListTransferHistory(ctx, "葬送的芙莉莲", nil, 1, 10)
	if len(rowsAbs) != 1 || rowsAbs[0].Seasons != "S01" || rowsAbs[0].Episodes != "E28" {
		t.Fatalf("绝对集番剧缺省季应写入 S01/E28，实际=%+v", rowsAbs)
	}
}

type localCopyExecForTest struct{}

func (localCopyExecForTest) TransferLocal(_ context.Context, srcPath, destPath string, _ chain.TransferMode) error {
	b, err := os.ReadFile(srcPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return err
	}
	return os.WriteFile(destPath, b, 0o644)
}

func TestManualTransferCloud115ToCloud115AutoFileIDSizeAndCompanionSubs(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()

	boot := &config.BootstrapConfig{
		ProjectName:                      "MoviePilot",
		Host:                             "127.0.0.1",
		Port:                             3821,
		ConfigDir:                        tmpDir,
		LogDir:                           filepath.Join(tmpDir, "logs"),
		DBType:                           "sqlite",
		DBSQLitePath:                     filepath.Join(tmpDir, "cloud_move_api.db"),
		DBWALEnable:                      true,
		SecretKey:                        "cloud_move_secret_key_001",
		ResourceSecretKey:                "cloud_move_res_secret_001",
		APIToken:                         "cloud_move_api_token",
		Superuser:                        "admin",
		SuperuserPassword:                "Admin@2026!",
		AccessTokenExpireMinutes:         60,
		ResourceAccessTokenExpireSeconds: 1800,
	}
	database, err := db.Open(ctx, db.Config{Type: "sqlite", SQLitePath: boot.DBSQLitePath, WALEnable: true})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	cfgMgr := config.NewManager(boot, database)
	logMgr, err := logging.NewManager(logging.Config{LogDir: boot.LogDir, DefaultLevel: "INFO"})
	if err != nil {
		t.Fatal(err)
	}
	defer logMgr.Close(ctx)

	bus := eventbus.New(32)
	defer bus.Close()
	authSvc := auth.NewService(boot, database, logMgr, nil, nil)
	if err := authSvc.EnsureDefaultAdmin(ctx); err != nil {
		t.Fatal(err)
	}

	const realSize = int64(1748504333)
	mock115Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open/folder/get_info":
			_ = r.ParseForm()
			p := r.FormValue("path")
			if p == "/media/Test/u115_e2e_v2/_inbox" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"state": true,
					"code":  0,
					"data":  map[string]any{"file_id": "dir-inbox", "file_name": "_inbox"},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "code": 0, "data": map[string]any{}})
		case "/open/ufile/files":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"code":  0,
				"count": 2,
				"data": []map[string]any{
					{
						"fid": "3581499453422438144",
						"pid": "dir-inbox",
						"fn":  "Dune.Part.Two.2024.1080p.WEB-DL.H264-Test.mkv",
						"fs":  realSize,
						"fc":  "1",
						"pc":  "pc-vid",
					},
					{
						"fid": "3581499470073824260",
						"pid": "dir-inbox",
						"fn":  "Dune.Part.Two.2024.1080p.WEB-DL.H264-Test.sc.ass",
						"fs":  81920,
						"fc":  "1",
						"pc":  "pc-sub",
					},
				},
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "code": 0})
		}
	}))
	defer mock115Srv.Close()

	c115 := cloud115.NewClient(cloud115.Config{
		StorageSlug:    "u115",
		OpenAPIBaseURL: mock115Srv.URL,
		OpenAPI:        cloud115.OpenAPICredential{AccessToken: "tok_ok"},
		APIQPS:         100,
		DownURLQPS:     100,
	})
	defer c115.Close()

	engine := metainfo.NewEngine(metainfo.ParseOptions{})
	gw := &guardStubMetaGateway{
		media: &domain.MediaInfo{
			Title:    "沙丘2",
			Year:     "2024",
			Type:     domain.MediaTypeMovie,
			TMDBID:   693134,
			Category: "外语电影",
		},
	}
	mediaChain := chain.NewMediaChain(engine, gw)
	cloudExec := &guardMockCloudExec{}
	tc := chain.NewTransferChain(chain.TransferChainDeps{
		Projector: domain.PathProjector{
			LocalRoot: filepath.Join(tmpDir, "media"),
			CloudRoot: "/media",
			StrmRoot:  filepath.Join(tmpDir, "strm"),
		},
		CloudExec:    cloudExec,
		StrmWriter:   &guardMockStrmWriter{},
		StrmStore:    database,
		HistoryStore: chain.NewDBTransferHistoryStore(database),
		Events:       bus,
	})

	srv := api.NewServer(api.Dependencies{
		Config:        cfgMgr,
		DB:            database,
		Logs:          logMgr,
		Cache:         cache.NewShardedLRU(128, 4),
		Bus:           bus,
		Auth:          authSvc,
		Recognizer:    engine,
		MediaChain:    mediaChain,
		TransferChain: tc,
		Cloud115:      c115,
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	tok := loginTestToken(t, ts.URL, "admin", "Admin@2026!")

	// 不传 fileid 与 size，验证自动解析 SrcRemoteFileID、FileSize 与同目录 .sc.ass 伴生字幕同步改名秒移
	_, respBody := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/transfer/manual", tok, map[string]any{
		"path":           "/media/Test/u115_e2e_v2/_inbox/Dune.Part.Two.2024.1080p.WEB-DL.H264-Test.mkv",
		"src_storage":    "u115",
		"target_storage": "u115",
		"dest_root":      "/media/Test/u115_e2e_v2/library",
	})
	var resp api.APIResponse
	if err := json.Unmarshal(respBody, &resp); err != nil || !resp.Success {
		t.Fatalf("u115 -> u115 无 fileid 自动整理失败: err=%v body=%s", err, string(respBody))
	}

	cloudExec.mu.Lock()
	vidMoved := cloudExec.moved["3581499453422438144"]
	subRenamed := cloudExec.renamed["3581499470073824260"]
	subMoved := cloudExec.moved["3581499470073824260"]
	cloudExec.mu.Unlock()

	if vidMoved == "" || subMoved != vidMoved {
		t.Fatalf("伴生字幕应随主视频秒移至同目录: vidMoved=%q subMoved=%q", vidMoved, subMoved)
	}
	if !strings.HasSuffix(subRenamed, ".sc.ass") || !strings.Contains(subRenamed, "沙丘2 (2024)") {
		t.Fatalf("云端伴生字幕应重命名为标准片名+.sc.ass，实际=%q", subRenamed)
	}

	rows, _, _ := database.ListTransferHistory(ctx, "沙丘2", nil, 1, 10)
	if len(rows) != 1 || !rows[0].Status || rows[0].Size != realSize {
		t.Fatalf("cloud_rename_move 历史应记录真实字节数 %d，实际=%+v", realSize, rows)
	}
}

func TestManualTransferBackgroundQueue(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	srcDir := filepath.Join(tmpDir, "downloads")
	destDir := filepath.Join(tmpDir, "library")
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		t.Fatal(err)
	}
	src1 := filepath.Join(srcDir, "Frieren.S01E01.1080p.WEB-DL.mkv")
	src2 := filepath.Join(srcDir, "Frieren.S01E02.1080p.WEB-DL.mkv")
	if err := os.WriteFile(src1, []byte("episode-1-payload"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src2, []byte("episode-2-payload"), 0o644); err != nil {
		t.Fatal(err)
	}

	boot := &config.BootstrapConfig{
		ProjectName:                      "MoviePilot",
		Host:                             "127.0.0.1",
		Port:                             3822,
		ConfigDir:                        tmpDir,
		LogDir:                           filepath.Join(tmpDir, "logs"),
		DBType:                           "sqlite",
		DBSQLitePath:                     filepath.Join(tmpDir, "bg.db"),
		DBWALEnable:                      true,
		SecretKey:                        "bg_queue_secret_key_001",
		ResourceSecretKey:                "bg_queue_res_secret_001",
		APIToken:                         "bg_queue_api_token",
		Superuser:                        "admin",
		SuperuserPassword:                "Admin@2026!",
		AccessTokenExpireMinutes:         60,
		ResourceAccessTokenExpireSeconds: 1800,
	}
	database, err := db.Open(ctx, db.Config{Type: "sqlite", SQLitePath: boot.DBSQLitePath, WALEnable: true})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	cfgMgr := config.NewManager(boot, database)
	logMgr, err := logging.NewManager(logging.Config{LogDir: boot.LogDir, DefaultLevel: "INFO"})
	if err != nil {
		t.Fatal(err)
	}
	defer logMgr.Close(ctx)
	bus := eventbus.New(32)
	defer bus.Close()
	authSvc := auth.NewService(boot, database, logMgr, nil, nil)
	if err := authSvc.EnsureDefaultAdmin(ctx); err != nil {
		t.Fatal(err)
	}

	engine := metainfo.NewEngine(metainfo.ParseOptions{})
	gw := &guardStubMetaGateway{
		media: &domain.MediaInfo{
			Title:    "葬送的芙莉莲",
			Year:     "2023",
			Type:     domain.MediaTypeTV,
			TMDBID:   209867,
			Category: "日番",
		},
	}
	mediaChain := chain.NewMediaChain(engine, gw)
	tc := chain.NewTransferChain(chain.TransferChainDeps{
		Projector: domain.PathProjector{
			LocalRoot: destDir,
			CloudRoot: "/media",
			StrmRoot:  filepath.Join(tmpDir, "strm"),
		},
		StrmWriter:   &guardMockStrmWriter{},
		StrmStore:    database,
		HistoryStore: chain.NewDBTransferHistoryStore(database),
		Events:       bus,
	})
	defer tc.Close()

	srv := api.NewServer(api.Dependencies{
		Config:        cfgMgr,
		DB:            database,
		Logs:          logMgr,
		Cache:         cache.NewShardedLRU(128, 4),
		Bus:           bus,
		Auth:          authSvc,
		Recognizer:    engine,
		MediaChain:    mediaChain,
		TransferChain: tc,
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	tok := loginTestToken(t, ts.URL, "admin", "Admin@2026!")

	// 提交 background=true 后台整理：HTTP 立即返回受理 2 项
	_, respBody := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/transfer/manual", tok, map[string]any{
		"fileitems": []map[string]any{
			{"storage": "local", "path": src1, "name": filepath.Base(src1)},
			{"storage": "local", "path": src2, "name": filepath.Base(src2)},
		},
		"src_storage":    "local",
		"target_storage": "local",
		"dest_root":      destDir,
		"transfer_type":  "copy",
		"background":     true,
	})
	var resp struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
		Data    struct {
			Background bool `json:"background"`
			Queued     int  `json:"queued"`
		} `json:"data"`
	}
	if err := json.Unmarshal(respBody, &resp); err != nil || !resp.Success || !resp.Data.Background || resp.Data.Queued != 2 {
		t.Fatalf("background 整理响应异常: err=%v body=%s", err, string(respBody))
	}

	// 轮询等待后台协程顺序完成 2 项整理并清空队列
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		rows, _, _ := database.ListTransferHistory(ctx, "葬送的芙莉莲", nil, 1, 10)
		if len(rows) == 2 && len(tc.ActiveTasks()) == 0 {
			if !rows[0].Status || !rows[1].Status {
				t.Fatalf("后台整理历史状态应全部成功: %+v", rows)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	rows, _, _ := database.ListTransferHistory(ctx, "葬送的芙莉莲", nil, 1, 10)
	t.Fatalf("等待后台整理完成超时: history=%d active=%d", len(rows), len(tc.ActiveTasks()))
}

