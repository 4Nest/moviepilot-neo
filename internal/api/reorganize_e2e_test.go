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
	"github.com/4Nest/moviepilot-neo-go/internal/strm"
)

type reorgAPILocalExec struct{}

func (e *reorgAPILocalExec) TransferLocal(_ context.Context, srcPath, destPath string, mode chain.TransferMode) error {
	if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
		return err
	}
	switch mode {
	case chain.TransferModeLocalMove:
		return os.Rename(srcPath, destPath)
	case chain.TransferModeLocalLink:
		_ = os.Remove(destPath)
		return os.Link(srcPath, destPath)
	default:
		b, err := os.ReadFile(srcPath)
		if err != nil {
			return err
		}
		return os.WriteFile(destPath, b, 0o644)
	}
}

type reorgAPICloudExec struct {
	mu          sync.Mutex
	uploadPaths []string
	renameCalls [][2]string
	moveCalls   [][2]string
	deletedIDs  []string
	uploadErr   error
}

func (c *reorgAPICloudExec) UploadToCloud(_ context.Context, _, _, targetCloudPath string) (*chain.CloudUploadResult, error) {
	c.mu.Lock()
	c.uploadPaths = append(c.uploadPaths, targetCloudPath)
	err := c.uploadErr
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return &chain.CloudUploadResult{
		RemoteFileID: "fid_uploaded_new",
		PickCode:     "pc_uploaded_new",
		CloudPath:    targetCloudPath,
		FileSize:     128,
		Rapid:        true,
	}, nil
}

func (c *reorgAPICloudExec) RenameCloudFile(_ context.Context, _, remoteFileID, newFileName string) error {
	c.mu.Lock()
	c.renameCalls = append(c.renameCalls, [2]string{remoteFileID, newFileName})
	c.mu.Unlock()
	return nil
}

func (c *reorgAPICloudExec) MoveCloudFile(_ context.Context, _, remoteFileID, targetCloudDir string) (*chain.CloudUploadResult, error) {
	c.mu.Lock()
	c.moveCalls = append(c.moveCalls, [2]string{remoteFileID, targetCloudDir})
	lastName := "moved.mkv"
	if len(c.renameCalls) > 0 {
		lastName = c.renameCalls[len(c.renameCalls)-1][1]
	}
	c.mu.Unlock()
	return &chain.CloudUploadResult{
		RemoteFileID: remoteFileID,
		PickCode:     "pc_moved_115",
		CloudPath:    strings.TrimRight(targetCloudDir, "/") + "/" + lastName,
		FileSize:     256,
	}, nil
}

func (c *reorgAPICloudExec) StatCloudPath(_ context.Context, _, _ string) (*chain.CloudFileStat, error) {
	return nil, os.ErrNotExist
}

func (c *reorgAPICloudExec) DeleteCloudFile(_ context.Context, _, remoteFileID, _ string, _ bool) error {
	c.mu.Lock()
	c.deletedIDs = append(c.deletedIDs, remoteFileID)
	c.mu.Unlock()
	return nil
}

type reorgAPIStrmAdapter struct {
	w *strm.Writer
}

func (a *reorgAPIStrmAdapter) WriteAtomicStrm(ctx context.Context, strmPath string, rec *domain.StrmRecord) error {
	return a.WriteAtomicStrmForce(ctx, strmPath, rec, false)
}

func (a *reorgAPIStrmAdapter) WriteAtomicStrmForce(ctx context.Context, strmPath string, rec *domain.StrmRecord, force bool) error {
	rel, err := domain.NewMediaRelPath(rec.MediaRelPath)
	if err != nil {
		return err
	}
	_, err = a.w.WriteAtomic(ctx, strm.WriteInput{
		MediaRelPath:   rel,
		TargetStrmPath: strmPath,
		StorageSlug:    rec.StorageSlug,
		RemoteFileID:   rec.RemoteFileID,
		PickCode:       rec.PickCode,
		CloudPath:      rec.CloudPath,
		FileSize:       rec.FileSize,
		TransferID:     rec.TransferID,
		CloudUploaded:  rec.CloudUploaded,
		ForceOverwrite: force,
	})
	return err
}

func (a *reorgAPIStrmAdapter) SafeDeleteStrm(ctx context.Context, strmPath string) error {
	return a.w.SafeDeleteStrm(ctx, strmPath)
}

func setupReorgE2EEnv(t *testing.T, media *domain.MediaInfo, c115 *cloud115.Client) (string, *db.DB, *reorgAPICloudExec, *httptest.Server, string) {
	t.Helper()
	ctx := context.Background()
	tmpDir := t.TempDir()
	boot := &config.BootstrapConfig{
		ProjectName:                      "MoviePilot",
		Host:                             "127.0.0.1",
		Port:                             3829,
		ConfigDir:                        tmpDir,
		LogDir:                           filepath.Join(tmpDir, "logs"),
		DBType:                           "sqlite",
		DBSQLitePath:                     filepath.Join(tmpDir, "reorg_e2e.db"),
		DBWALEnable:                      true,
		SecretKey:                        "reorg_e2e_secret_001",
		ResourceSecretKey:                "reorg_e2e_res_secret_001",
		APIToken:                         "reorg_e2e_api_token",
		Superuser:                        "admin",
		SuperuserPassword:                "Admin@2026!",
		AccessTokenExpireMinutes:         60,
		ResourceAccessTokenExpireSeconds: 1800,
	}
	database, err := db.Open(ctx, db.Config{Type: "sqlite", SQLitePath: boot.DBSQLitePath, WALEnable: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })

	cfgMgr := config.NewManager(boot, database)
	logMgr, err := logging.NewManager(logging.Config{LogDir: boot.LogDir, DefaultLevel: "INFO"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logMgr.Close(ctx) })

	bus := eventbus.New(32)
	t.Cleanup(func() { bus.Close() })

	authSvc := auth.NewService(boot, database, logMgr, nil, nil)
	if err := authSvc.EnsureDefaultAdmin(ctx); err != nil {
		t.Fatal(err)
	}

	proj := domain.PathProjector{
		LocalRoot: filepath.Join(tmpDir, "library"),
		CloudRoot: "/media",
		StrmRoot:  filepath.Join(tmpDir, "strm"),
	}
	strmWriter := strm.NewWriter(strm.WriterConfig{
		Projector:       proj,
		RedirectBaseURL: "http://127.0.0.1:8091/redirect",
		Store:           database,
	})
	cloudExec := &reorgAPICloudExec{}
	engine := metainfo.NewEngine(metainfo.ParseOptions{})
	gw := &guardStubMetaGateway{media: media}
	mediaChain := chain.NewMediaChain(engine, gw)
	tc := chain.NewTransferChain(chain.TransferChainDeps{
		Projector:    proj,
		LocalExec:    &reorgAPILocalExec{},
		CloudExec:    cloudExec,
		StrmWriter:   &reorgAPIStrmAdapter{w: strmWriter},
		StrmStore:    database,
		HistoryStore: chain.NewDBTransferHistoryStore(database),
		Events:       bus,
	})
	t.Cleanup(func() { tc.Close() })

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
		StrmWriter:    strmWriter,
	})
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	tok := loginTestToken(t, ts.URL, "admin", "Admin@2026!")
	return tmpDir, database, cloudExec, ts, tok
}

func TestManualTransferAutoTargetStorageResolution(t *testing.T) {
	ctx := context.Background()
	media := &domain.MediaInfo{
		Title:    "与你相恋到生命尽头",
		Year:     "2026",
		Type:     domain.MediaTypeTV,
		TMDBID:   285574,
		Category: "日番",
	}
	tmpDir, database, cloudExec, ts, tok := setupReorgE2EEnv(t, media, nil)

	dlDir := filepath.Join(tmpDir, "Raw", "Anime")
	if err := os.MkdirAll(dlDir, 0o755); err != nil {
		t.Fatal(err)
	}
	srcFile := filepath.Join(dlDir, "Kimi.ga.Shinu.S01E01.1080p.mkv")
	if err := os.WriteFile(srcFile, []byte("ep1"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Case 1: target_storage="" 时优先匹配 Directories 目录规则到 u115，不误降级 local
	if err := database.SetConfig(ctx, "Directories", []any{
		map[string]any{
			"name":            "日番上云",
			"download_path":   dlDir,
			"library_storage": "u115",
			"library_path":    "/media/Anime",
			"media_type":      "电视剧",
			"media_category":  "日番",
			"enabled":         true,
		},
	}); err != nil {
		t.Fatal(err)
	}
	_, body := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/transfer/manual", tok, map[string]any{
		"path":           srcFile,
		"src_storage":    "local",
		"target_storage": "",
		"dry_run":        true,
	})
	var dryResp struct {
		Success bool `json:"success"`
		Data    struct {
			Items []struct {
				TargetStorage string `json:"target_storage"`
				DestRoot      string `json:"dest_root"`
			} `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &dryResp); err != nil || !dryResp.Success || len(dryResp.Data.Items) != 1 {
		t.Fatalf("dry_run 失败: err=%v body=%s", err, string(body))
	}
	if dryResp.Data.Items[0].TargetStorage != "u115" || dryResp.Data.Items[0].DestRoot != "/media/Anime" {
		t.Fatalf("target_storage='' 应命中 Directories 规则解析为 u115 (/media/Anime)，实际=%+v", dryResp.Data.Items[0])
	}

	// Case 2: 清空 Directories 规则后，target_storage="" 应回退沿用旧历史记录的 dest_storage=u115
	if err := database.SetConfig(ctx, "Directories", []any{}); err != nil {
		t.Fatal(err)
	}
	oldHistID, err := chain.NewDBTransferHistoryStore(database).InsertTransferHistory(ctx, &chain.TransferHistoryRecord{
		Src:         srcFile,
		SrcStorage:  "local",
		Dest:        "/media/欧美剧/Wrong/S01E01.mkv",
		DestStorage: "u115",
		Mode:        "rapid_115",
		Type:        domain.MediaTypeTV,
		Title:       "Wrong",
		Status:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, execBody := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/transfer/manual", tok, map[string]any{
		"path":           srcFile,
		"src_storage":    "local",
		"target_storage": "",
		"logid":          oldHistID,
		"reorganize":     true,
	})
	var execResp api.APIResponse
	if err := json.Unmarshal(execBody, &execResp); err != nil || !execResp.Success {
		t.Fatalf("回退旧历史 dest_storage 执行失败: err=%v body=%s", err, string(execBody))
	}
	if len(cloudExec.uploadPaths) != 1 {
		t.Fatalf("target_storage='' 无规则时应沿用旧历史 dest_storage=u115 上传云端，实际 uploadPaths=%v", cloudExec.uploadPaths)
	}
}

func TestManualTransferReorganize2ACloudFallback(t *testing.T) {
	ctx := context.Background()
	media := &domain.MediaInfo{
		Title:    "与你相恋到生命尽头",
		Year:     "2026",
		Type:     domain.MediaTypeTV,
		TMDBID:   285574,
		Category: "日番",
	}
	oldCloudPath := "/media/欧美剧/Kimi ga Shinu (2026)/Season 01/Kimi ga Shinu - S01E01.mkv"

	mock115Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/open/folder/get_info" {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"state": true,
				"code":  0,
				"data": map[string]any{
					"file_id":   "fid_cloud_existing",
					"file_name": "Kimi ga Shinu - S01E01.mkv",
					"file_size": 256,
					"pick_code": "pc_existing_115",
					"is_dir":    false,
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"state": true, "code": 0, "data": []any{}})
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

	tmpDir, database, cloudExec, ts, tok := setupReorgE2EEnv(t, media, c115)

	// 源文件在本地已不存在，但旧历史记录与旧 115 文件、旧 STRM 仍在
	missingSrc := filepath.Join(tmpDir, "Raw", "Kimi.ga.Shinu.S01E01.1080p.mkv")
	oldStrm := filepath.Join(tmpDir, "strm", "欧美剧", "Kimi ga Shinu (2026)", "Season 01", "Kimi ga Shinu - S01E01.strm")
	if err := os.MkdirAll(filepath.Dir(oldStrm), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldStrm, []byte("http://old\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	oldHistID, err := chain.NewDBTransferHistoryStore(database).InsertTransferHistory(ctx, &chain.TransferHistoryRecord{
		Src:         missingSrc,
		SrcStorage:  "local",
		Dest:        oldCloudPath,
		DestStorage: "u115",
		Mode:        "rapid_115",
		Type:        domain.MediaTypeTV,
		Title:       "Kimi ga Shinu",
		Status:      true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.UpsertStrmRecord(ctx, &domain.StrmRecord{
		StrmPath:      oldStrm,
		MediaRelPath:  "欧美剧/Kimi ga Shinu (2026)/Season 01/Kimi ga Shinu - S01E01.mkv",
		StorageSlug:   "u115",
		RemoteFileID:  "fid_cloud_existing",
		PickCode:      "pc_existing_115",
		CloudPath:     oldCloudPath,
		TransferID:    &oldHistID,
		CloudUploaded: true,
	}); err != nil {
		t.Fatal(err)
	}

	_, body := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/transfer/manual", tok, map[string]any{
		"path":           missingSrc,
		"src_storage":    "local",
		"target_storage": "u115",
		"logid":          oldHistID,
		"reorganize":     true,
	})
	var resp api.APIResponse
	if err := json.Unmarshal(body, &resp); err != nil || !resp.Success {
		t.Fatalf("2A 云端降级改名秒移失败: err=%v body=%s", err, string(body))
	}
	if len(cloudExec.renameCalls) != 1 || len(cloudExec.moveCalls) != 1 {
		t.Fatalf("应自动切为 TransferModeCloud115Move 执行改名+移动，实际 rename=%v move=%v", cloudExec.renameCalls, cloudExec.moveCalls)
	}
	if len(cloudExec.deletedIDs) != 0 {
		t.Fatalf("同 fileid 云端移动后绝不应误删该云端文件，实际 deletedIDs=%v", cloudExec.deletedIDs)
	}
	if _, err := os.Stat(oldStrm); !os.IsNotExist(err) {
		t.Fatalf("旧 STRM 文件应被自动清理，实际 stat err=%v", err)
	}
}

func TestManualTransferReorganize2ALocalFallbackAndCleanupFlag(t *testing.T) {
	ctx := context.Background()
	media := &domain.MediaInfo{
		Title:    "葬送的芙莉莲",
		Year:     "2023",
		Type:     domain.MediaTypeTV,
		TMDBID:   209867,
		Category: "日番",
	}
	tmpDir, database, cloudExec, ts, tok := setupReorgE2EEnv(t, media, nil)

	// 场景 A：本地 move 整理后原 src 已不存在，旧本地 dest 仍在 -> 目标仍是 local 时直接 move 改名
	missingSrcA := filepath.Join(tmpDir, "downloads", "Frieren.S01E01.1080p.mkv")
	oldDestA := filepath.Join(tmpDir, "library", "欧美剧", "Wrong", "Season 01", "Wrong - S01E01.mkv")
	if err := os.MkdirAll(filepath.Dir(oldDestA), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldDestA, []byte("frieren-ep1"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldHistA, err := chain.NewDBTransferHistoryStore(database).InsertTransferHistory(ctx, &chain.TransferHistoryRecord{
		Src:         missingSrcA,
		SrcStorage:  "local",
		Dest:        oldDestA,
		DestStorage: "local",
		Mode:        "move",
		Type:        domain.MediaTypeTV,
		Title:       "Wrong",
		Status:      true,
	})
	if err != nil {
		t.Fatal(err)
	}

	_, bodyA := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/transfer/manual", tok, map[string]any{
		"path":           missingSrcA,
		"src_storage":    "local",
		"target_storage": "local",
		"dest_root":      filepath.Join(tmpDir, "library"),
		"logid":          oldHistA,
		"reorganize":     true,
	})
	var respA api.APIResponse
	if err := json.Unmarshal(bodyA, &respA); err != nil || !respA.Success {
		t.Fatalf("2A 本地 move 接管失败: err=%v body=%s", err, string(bodyA))
	}
	if _, err := os.Stat(oldDestA); !os.IsNotExist(err) {
		t.Fatalf("2A 本地 move 后旧路径应已移走，实际 stat err=%v", err)
	}
	rowsA, _, _ := database.ListTransferHistory(ctx, "葬送的芙莉莲", nil, 1, 10)
	if len(rowsA) != 1 || !rowsA[0].Status {
		t.Fatalf("应写入新历史记录: %+v", rowsA)
	}
	if _, err := os.Stat(rowsA[0].Dest); err != nil {
		t.Fatalf("新本地目标文件应存在(%s): %v", rowsA[0].Dest, err)
	}

	// 场景 B：源文件缺失、旧目标在本地，目标改为 u115，分别验证 cleanup_old_dest=false 保留与 cleanup_old_dest=true 删除
	missingSrcB := filepath.Join(tmpDir, "downloads", "Frieren.S01E02.1080p.mkv")
	oldDestB := filepath.Join(tmpDir, "library", "欧美剧", "Wrong", "Season 01", "Wrong - S01E02.mkv")
	if err := os.MkdirAll(filepath.Dir(oldDestB), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oldDestB, []byte("frieren-ep2"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldHistB, _ := chain.NewDBTransferHistoryStore(database).InsertTransferHistory(ctx, &chain.TransferHistoryRecord{
		Src:         missingSrcB,
		SrcStorage:  "local",
		Dest:        oldDestB,
		DestStorage: "local",
		Mode:        "move",
		Type:        domain.MediaTypeTV,
		Title:       "Wrong",
		Status:      true,
	})

	// cleanup_old_dest=false：上传 115 成功但保留本地旧目标
	_, bodyB1 := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/transfer/manual", tok, map[string]any{
		"path":             missingSrcB,
		"src_storage":      "local",
		"target_storage":   "u115",
		"logid":            oldHistB,
		"reorganize":       true,
		"cleanup_old_dest": false,
	})
	var respB1 api.APIResponse
	if err := json.Unmarshal(bodyB1, &respB1); err != nil || !respB1.Success {
		t.Fatalf("2A 本地转 115 (cleanup=false) 失败: err=%v body=%s", err, string(bodyB1))
	}
	if _, err := os.Stat(oldDestB); err != nil {
		t.Fatalf("cleanup_old_dest=false 时应保留旧本地目标文件: %v", err)
	}

	// cleanup_old_dest=true：上传 115 成功后清理本地旧目标
	oldHistB2, _ := chain.NewDBTransferHistoryStore(database).InsertTransferHistory(ctx, &chain.TransferHistoryRecord{
		Src:         missingSrcB,
		SrcStorage:  "local",
		Dest:        oldDestB,
		DestStorage: "local",
		Mode:        "move",
		Type:        domain.MediaTypeTV,
		Title:       "Wrong",
		Status:      true,
	})
	_, bodyB2 := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/transfer/manual", tok, map[string]any{
		"path":             missingSrcB,
		"src_storage":      "local",
		"target_storage":   "u115",
		"logid":            oldHistB2,
		"reorganize":       true,
		"cleanup_old_dest": true,
	})
	var respB2 api.APIResponse
	if err := json.Unmarshal(bodyB2, &respB2); err != nil || !respB2.Success {
		t.Fatalf("2A 本地转 115 (cleanup=true) 失败: err=%v body=%s", err, string(bodyB2))
	}
	if _, err := os.Stat(oldDestB); !os.IsNotExist(err) {
		t.Fatalf("cleanup_old_dest=true 时上传 115 成功后应清理旧本地目标，实际 stat err=%v", err)
	}
	if len(cloudExec.uploadPaths) < 2 {
		t.Fatalf("应触发 115 上传，实际 uploadPaths=%v", cloudExec.uploadPaths)
	}
}

func TestManualTransferAndNamePreviewRespectDirectoryFolderFlagsWithoutNesting(t *testing.T) {
	ctx := context.Background()
	media := &domain.MediaInfo{
		TMDBID:   285574,
		Title:    "与你相恋到生命尽头",
		Year:     "2026",
		Type:     domain.MediaTypeTV,
		Category: "日番",
	}
	tmpDir, database, _, ts, tok := setupReorgE2EEnv(t, media, nil)
	rawDir := filepath.Join(tmpDir, "downloads", "Anime", "2026年07月新番")
	if err := os.MkdirAll(rawDir, 0o755); err != nil {
		t.Fatal(err)
	}
	srcFile := filepath.Join(rawDir, "Kimi.ga.Shinu.made.Koi.wo.Shitai.S01E01.1080p.mkv")
	if err := os.WriteFile(srcFile, []byte("anime-ep1"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 第 0 条是开启类型/分类目录的电影规则，第 1 条是关闭类型/分类目录的日番规则
	if err := database.SetConfig(ctx, "Directories", []any{
		map[string]any{
			"name":                    "电影",
			"storage":                 "local",
			"download_path":           filepath.Join(tmpDir, "downloads", "Movie"),
			"library_storage":         "u115",
			"library_path":            "/media/Movie",
			"media_type":              "电影",
			"media_category":          "",
			"library_type_folder":     true,
			"library_category_folder": true,
			"priority":                0,
		},
		map[string]any{
			"name":                    "日番",
			"storage":                 "local",
			"download_path":           filepath.Join(tmpDir, "downloads", "Anime"),
			"library_storage":         "u115",
			"library_path":            "/media/Anime/日番",
			"media_type":              "电视剧",
			"media_category":          "日番",
			"library_type_folder":     false,
			"library_category_folder": false,
			"priority":                1,
		},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. GET /api/v1/transfer/name 未传 library_type_folder / library_category_folder 时，精准命中日番规则且不拼出 电视剧/日番 套娃
	previewURL := ts.URL + "/api/v1/transfer/name?filename=" + url.QueryEscape(srcFile)
	req, _ := http.NewRequest(http.MethodGet, previewURL, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var nameResp struct {
		Success bool `json:"success"`
		Data    struct {
			Name                  string `json:"name"`
			DestRoot              string `json:"dest_root"`
			DestStorage           string `json:"dest_storage"`
			LibraryTypeFolder     bool   `json:"library_type_folder"`
			LibraryCategoryFolder bool   `json:"library_category_folder"`
		} `json:"data"`
	}
	if err := json.NewDecoder(res.Body).Decode(&nameResp); err != nil || !nameResp.Success {
		t.Fatalf("transfer/name 预览失败: err=%v resp=%+v", err, nameResp)
	}
	if nameResp.Data.DestRoot != "/media/Anime/日番" || nameResp.Data.DestStorage != "u115" {
		t.Fatalf("应命中日番目录规则，实际 dest_root=%q dest_storage=%q", nameResp.Data.DestRoot, nameResp.Data.DestStorage)
	}
	if nameResp.Data.LibraryTypeFolder || nameResp.Data.LibraryCategoryFolder {
		t.Fatalf("日番规则应返回 type=false, cat=false，实际=%v/%v", nameResp.Data.LibraryTypeFolder, nameResp.Data.LibraryCategoryFolder)
	}
	if strings.Contains(nameResp.Data.Name, "电视剧/") || strings.Contains(nameResp.Data.Name, "日番/") {
		t.Fatalf("预览路径不应拼出套娃目录，实际=%q", nameResp.Data.Name)
	}

	// 2. POST /api/v1/transfer/manual (dry_run) 未传目录开关时同样不套娃
	_, body := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/transfer/manual", tok, map[string]any{
		"path":        srcFile,
		"src_storage": "local",
		"dry_run":     true,
	})
	var dryResp struct {
		Success bool `json:"success"`
		Data    struct {
			Items []struct {
				Target     string `json:"target"`
				TargetPath string `json:"target_path"`
				DestRoot   string `json:"dest_root"`
			} `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &dryResp); err != nil || !dryResp.Success || len(dryResp.Data.Items) != 1 {
		t.Fatalf("dry_run 失败: err=%v body=%s", err, string(body))
	}
	gotTarget := dryResp.Data.Items[0].Target
	if !strings.HasPrefix(gotTarget, "/media/Anime/日番/与你相恋到生命尽头") {
		t.Fatalf("手动整理目标路径不应套娃，期望 /media/Anime/日番/与你相恋到生命尽头/...，实际=%q", gotTarget)
	}
}

func TestManualReorganizeFailurePreservesOriginalSuccessHistory(t *testing.T) {
	ctx := context.Background()
	media := &domain.MediaInfo{
		TMDBID:   285574,
		Title:    "与你相恋到生命尽头",
		Year:     "2026",
		Type:     domain.MediaTypeTV,
		Category: "日番",
	}
	tmpDir, database, cloudExec, ts, tok := setupReorgE2EEnv(t, media, nil)
	srcFile := filepath.Join(tmpDir, "downloads", "Kimi.S01E01.mkv")
	if err := os.MkdirAll(filepath.Dir(srcFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srcFile, []byte("kimi-ep1"), 0o644); err != nil {
		t.Fatal(err)
	}

	oldHistID, err := chain.NewDBTransferHistoryStore(database).InsertTransferHistory(ctx, &chain.TransferHistoryRecord{
		Src:          srcFile,
		SrcStorage:   "local",
		Dest:         "/media/Series/欧美剧/Wrong (2026)/Season 01/Wrong - S01E01.mkv",
		DestStorage:  "u115",
		DestFileItem: map[string]any{"fileid": "old-fid-999", "path": "/media/Series/欧美剧/Wrong (2026)/Season 01/Wrong - S01E01.mkv"},
		Mode:         "u115_rapid",
		Type:         domain.MediaTypeTV,
		Title:        "Wrong",
		Status:       true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 模拟 115 CloudGuard 风控冷却导致重新整理失败
	cloudExec.uploadErr = errors.New("115 接口触发限流或风控冷却中")

	_, body := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/transfer/manual", tok, map[string]any{
		"path":           srcFile,
		"src_storage":    "local",
		"target_storage": "u115",
		"tmdbid":         285574,
		"logid":          oldHistID,
		"reorganize":     true,
	})
	var resp api.APIResponse
	if err := json.Unmarshal(body, &resp); err != nil || resp.Success {
		t.Fatalf("期望风控失败返回 success=false，实际 err=%v body=%s", err, string(body))
	}

	// 原成功历史记录必须安然保留，绝不被误删！
	rows, _, err := database.ListTransferHistory(ctx, "", nil, 1, 20)
	if err != nil {
		t.Fatal(err)
	}
	foundOrig := false
	for _, r := range rows {
		if r.ID == oldHistID && r.Status {
			foundOrig = true
			break
		}
	}
	if !foundOrig {
		t.Fatalf("重新整理失败绝不能删除原成功历史记录 #%d，当前历史=%+v", oldHistID, rows)
	}
}
