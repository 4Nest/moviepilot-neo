package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/api"
	"github.com/4Nest/moviepilot-neo-go/internal/chain"
	"github.com/4Nest/moviepilot-neo-go/internal/cloud115"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/strm"
)

type mockDirectResolver struct{}

func (m *mockDirectResolver) ResolveDirectLink(_ context.Context, req domain.CloudLinkRequest) (*domain.CloudDirectLink, error) {
	return &domain.CloudDirectLink{
		URL: "https://cdn.example.invalid/" + req.PickCode,
	}, nil
}

func (m *mockDirectResolver) PrewarmDirectLink(_ context.Context, _ domain.CloudLinkRequest) error {
	return nil
}

func (m *mockDirectResolver) GuardState(_ context.Context, _ string) domain.CloudGuardState {
	return domain.CloudGuardState{}
}

// TestStrmFullURLWithFilenameAndRedirectRoundTrip 验证：
// 1. 生成的 .strm 写入完整可达 HTTP URL 且路径尾部携带安全编码后的文件名与扩展名；
// 2. 该 URL 直接送入 RedirectHandler 能通过签名校验并返回 302 直链。
func TestStrmFullURLWithFilenameAndRedirectRoundTrip(t *testing.T) {
	ctx := context.Background()
	store := strm.NewMemoryStore()
	strmRoot := t.TempDir()
	secret := "test-strm-secret-key"

	writer := strm.NewWriter(strm.WriterConfig{
		Projector: domain.PathProjector{
			CloudRoot: "/media",
			StrmRoot:  strmRoot,
		},
		RedirectBaseURL: "http://192.168.2.110:3801/redirect",
		SigningSecret:   secret,
		Store:           store,
	})
	rel, err := domain.NewMediaRelPath("电影/外语电影/沙丘2 (2024)/沙丘2 (2024) - [2160p] WEB-DL.mkv")
	if err != nil {
		t.Fatal(err)
	}
	res, err := writer.WriteAtomic(ctx, strm.WriteInput{
		MediaRelPath:  rel,
		StorageSlug:   "u115",
		PickCode:      "pc_dune2_4k",
		CloudPath:     "/media/电影/外语电影/沙丘2 (2024)/沙丘2 (2024) - [2160p] WEB-DL.mkv",
		FileSize:      12345678,
		Source:        "organize",
		CloudUploaded: true,
	})
	if err != nil {
		t.Fatalf("WriteAtomic 失败: %v", err)
	}
	written := strings.TrimSpace(res.Content)
	if !strings.HasPrefix(written, "http://192.168.2.110:3801/redirect/") {
		t.Fatalf("STRM 内容应为完整可达 HTTP URL，实际=%s", written)
	}
	u, err := url.Parse(written)
	if err != nil {
		t.Fatalf("STRM URL 解析失败: %v", err)
	}
	if !strings.HasSuffix(u.Path, ".mkv") || !strings.Contains(u.Path, "沙丘2") {
		t.Fatalf("STRM URL 路径尾部必须包含文件名及扩展名，实际 path=%s", u.Path)
	}

	// 将该 URL 直接交给 RedirectHandler 验签并 302
	rh := strm.NewRedirectHandler(&mockDirectResolver{}, store, nil, secret)
	req := httptest.NewRequest(http.MethodGet, written, nil)
	rec := httptest.NewRecorder()
	rh.ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("RedirectHandler 应返回 302，实际=%d body=%s", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "https://cdn.example.invalid/pc_dune2_4k" {
		t.Fatalf("302 Location 不符: got=%s", loc)
	}
}

// TestStrmUpload115CompanionSubtitlesAndDirectoryMappingSync 验证：
// 1. 本地整理上传 115 时自动将同目录与 Subs/ 下的外挂字幕免费硬链/复制到 .strm 同级目录；
// 2. 自动同步「目录设置 Directories」中目标存储为 115 的目录映射，并拦截中转目录。
func TestStrmUpload115CompanionSubtitlesAndDirectoryMappingSync(t *testing.T) {
	ctx := context.Background()
	app, _, authReq, cleanup := newTestAppAndAuth(t)
	defer cleanup()

	strmBase := filepath.Join(t.TempDir(), "my_strm")
	if err := app.DB.SetConfig(ctx, api.U115StrmConfigKey, map[string]any{
		"strm_output_dir":       strmBase,
		"strm_follow_subtitles": true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := app.DB.SetConfig(ctx, "Directories", []map[string]any{
		{"name": "115电影库", "library_storage": "u115", "library_path": "/media/Movie", "enabled": true},
		{"name": "115测试库", "library_storage": "u115", "library_path": "/media/Test", "enabled": true},
		{"name": "本地剧集", "library_storage": "local", "library_path": "/local/tv", "enabled": true},
	}); err != nil {
		t.Fatal(err)
	}

	// 1. 验证 GET /api/v1/cloud/strm/overview 自动继承 Directories 中 2 个 115 目录，忽略 local 目录
	resp := authReq(http.MethodGet, "/api/v1/cloud/strm/overview", nil)
	var ov struct {
		Success bool `json:"success"`
		Data    struct {
			Mappings      []strm.SyncMapping `json:"mappings"`
			SampleStrmURL string             `json:"sample_strm_url"`
		} `json:"data"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&ov)
	_ = resp.Body.Close()
	if !ov.Success || len(ov.Data.Mappings) != 2 {
		t.Fatalf("应自动同步 Directories 中的 2 个 115 目录，实际=%+v", ov.Data.Mappings)
	}
	if !strings.HasPrefix(ov.Data.SampleStrmURL, "http://") || !strings.Contains(ov.Data.SampleStrmURL, ".mkv?") {
		t.Fatalf("示例 STRM URL 应为含文件名的完整 HTTP URL，实际=%s", ov.Data.SampleStrmURL)
	}

	// 2. 验证 POST /api/v1/cloud/strm/mappings 拒绝 /BT 中转目录，放行合法自定义目录 /media/4K
	badResp := authReq(http.MethodPost, "/api/v1/cloud/strm/mappings", map[string]any{
		"custom_mappings": []map[string]any{
			{"name": "中转", "cloud_dir": "/BT", "enabled": true, "auto_sync": true},
		},
	})
	var badOut map[string]any
	_ = json.NewDecoder(badResp.Body).Decode(&badOut)
	_ = badResp.Body.Close()
	if badOut["success"] != false {
		t.Fatalf("应拒绝将中转目录 /BT 添加为 STRM 映射: %+v", badOut)
	}

	// 3. 验证本地上传 115 时外挂字幕同步落盘到 .strm 同级目录
	srcDir := filepath.Join(t.TempDir(), "Signal.S02E03")
	_ = os.MkdirAll(filepath.Join(srcDir, "Subs"), 0o755)
	vidPath := filepath.Join(srcDir, "Signal.S02E03.1080p.mkv")
	assPath := filepath.Join(srcDir, "Signal.S02E03.1080p.chs.ass")
	srtPath := filepath.Join(srcDir, "Subs", "Signal.S02E03.1080p.eng.srt")
	_ = os.WriteFile(vidPath, []byte("video-content"), 0o644)
	_ = os.WriteFile(assPath, []byte("[Script Info]\nchs-sub"), 0o644)
	_ = os.WriteFile(srtPath, []byte("1\n00:00:01,000 --> 00:00:02,000\nhello"), 0o644)

	rtCfg := api.LoadStrmRuntimeConfig(ctx, app.DB, strmBase, "http://127.0.0.1:3801/redirect")
	writer := strm.NewWriter(strm.WriterConfig{
		Projector:       domain.PathProjector{CloudRoot: "/media", StrmRoot: strmBase},
		RedirectBaseURL: rtCfg.EffectiveRedirectURL,
		Store:           app.DB,
	})
	mockCloud := &mockCloudBlurayExec{}
	tc := chain.NewTransferChain(chain.TransferChainDeps{
		Projector:  domain.PathProjector{CloudRoot: "/media", StrmRoot: strmBase},
		LocalExec:  &localTransferExecutor{},
		CloudExec:  mockCloud,
		StrmWriter: &strmWriterAdapter{writer: writer},
		StrmPathResolver: func(cloudPath string, rel domain.MediaRelPath, proj domain.PathProjector) string {
			return api.ResolveStrmPathForCloud(cloudPath, rel, rtCfg, proj)
		},
		StrmFollowSubtitles: func() bool { return true },
		StrmStore:           app.DB,
	})
	rel, _ := domain.NewMediaRelPath("日韩剧/信号 (2016)/Season 02/信号 - S02E03.mkv")
	comps := chain.CollectLocalCompanionFiles(vidPath, srcDir, rel.Base(), map[string]bool{})
	if len(comps) != 2 {
		t.Fatalf("应收集到 2 个外挂字幕，实际=%+v", comps)
	}
	out, err := tc.Execute(ctx, chain.TransferTask{
		SrcStorage:     "local",
		SrcPath:        vidPath,
		DestStorage:    "u115",
		DestRoot:       "/media/Test",
		StorageSlug:    "u115",
		MediaRelPath:   rel,
		Mode:           chain.TransferModeLocalUpload115,
		CompanionFiles: comps,
		Media:          &domain.MediaInfo{Type: domain.MediaTypeTV, Title: "信号", Year: "2016", TMDBID: 64840},
	})
	if err != nil || out == nil || !out.Status {
		t.Fatalf("本地上传 115 + 同步外挂字幕失败: out=%+v err=%v", out, err)
	}
	wantStrm := filepath.Join(strmBase, "Test", "日韩剧", "信号 (2016)", "Season 02", "信号 - S02E03.strm")
	if filepath.Clean(out.StrmPath) != filepath.Clean(wantStrm) {
		t.Fatalf("多目录映射 STRM 路径不符: got=%s want=%s", out.StrmPath, wantStrm)
	}
	// 验证 .strm 内容含完整 HTTP URL 及文件名，且外挂字幕同级落盘
	strmRaw, err := os.ReadFile(wantStrm)
	if err != nil || !strings.HasPrefix(string(strmRaw), "http://127.0.0.1:3801/redirect/") || !strings.Contains(string(strmRaw), ".mkv?") {
		t.Fatalf("生成的 .strm 内容异常: raw=%q err=%v", string(strmRaw), err)
	}
	wantAss := filepath.Join(filepath.Dir(wantStrm), "信号 - S02E03.chs.ass")
	wantSrt := filepath.Join(filepath.Dir(wantStrm), "信号 - S02E03.eng.srt")
	if _, err := os.Stat(wantAss); err != nil {
		t.Fatalf("未将本地 .chs.ass 外挂字幕同步至 STRM 同目录: %s (%v)", wantAss, err)
	}
	if _, err := os.Stat(wantSrt); err != nil {
		t.Fatalf("未将 Subs/ 下 .eng.srt 外挂字幕同步至 STRM 同目录: %s (%v)", wantSrt, err)
	}

	// 4. 验证预览单条 STRM API 能看到内容与 2 个伴生字幕
	recs, err := app.DB.ListStrmRecords(ctx, "信号", 10, 0)
	if err != nil || len(recs) == 0 {
		t.Fatalf("未写入 strm_record: err=%v", err)
	}
	prevResp := authReq(http.MethodPost, "/api/v1/cloud/strm/records/action", map[string]any{
		"id":     recs[0].ID,
		"action": "preview",
	})
	var prevBody struct {
		Success bool `json:"success"`
		Data    struct {
			Exists     bool     `json:"exists"`
			Content    string   `json:"content"`
			Companions []string `json:"companions"`
		} `json:"data"`
	}
	_ = json.NewDecoder(prevResp.Body).Decode(&prevBody)
	_ = prevResp.Body.Close()
	if !prevBody.Success || !prevBody.Data.Exists || len(prevBody.Data.Companions) != 2 {
		t.Fatalf("STRM 预览接口未返回预期内容与伴生字幕: %+v", prevBody)
	}
}

// TestStrmGeneratorBDMVGuardSyncCleanAndLifeEvent 验证：
// 1. strm.Generator 扫云盘时默认跳过全部 BDMV（防止拆碎 00001.strm），开启 BDMVMainStreamStrm 仅对单段主正片生成 1 个 .strm；
// 2. sync_clean 模式清理孤儿 .strm 并严格保护同目录 .ass 伴生字幕；
// 3. EventCloudLifeEvent 驱动 add / rename（同步改名伴生字幕）/ delete（保护伴生字幕），跳过 /BT 中转目录。
func TestStrmGeneratorBDMVGuardSyncCleanAndLifeEvent(t *testing.T) {
	ctx := context.Background()
	app, _, _, cleanup := newTestAppAndAuth(t)
	defer cleanup()

	strmRoot := filepath.Join(t.TempDir(), "strm_out")
	if err := app.DB.SetConfig(ctx, api.U115StrmConfigKey, map[string]any{
		"strm_output_dir":       strmRoot,
		"strm_follow_subtitles": true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := app.DB.SetConfig(ctx, "Directories", []map[string]any{
		{"name": "115媒体库", "library_storage": "u115", "library_path": "/media", "enabled": true},
	}); err != nil {
		t.Fatal(err)
	}
	app.StrmWriter.UpdateConfig(
		domain.PathProjector{CloudRoot: "/media", StrmRoot: strmRoot},
		"http://192.168.2.110:3801/redirect",
		"",
	)

	// 虚拟云盘树：1 个普通电影 + 1 个单段主正片 BDMV + 1 个多段无缝分支 BDMV
	tree := map[string][]strm.CloudEntry{
		"/media": {
			{FileID: "d1", Name: "Movies", Path: "/media/Movies", IsDir: true},
		},
		"/media/Movies": {
			{FileID: "f1", Name: "Inception (2010).mkv", Path: "/media/Movies/Inception (2010).mkv", PickCode: "pc_inc", Size: 10 << 30, IsDir: false},
			{FileID: "d_single_bd", Name: "SingleBD (2025)", Path: "/media/Movies/SingleBD (2025)", IsDir: true},
			{FileID: "d_split_bd", Name: "SplitBD (2025)", Path: "/media/Movies/SplitBD (2025)", IsDir: true},
		},
		"/media/Movies/SingleBD (2025)": {
			{FileID: "d_sb_bdmv", Name: "BDMV", Path: "/media/Movies/SingleBD (2025)/BDMV", IsDir: true},
		},
		"/media/Movies/SingleBD (2025)/BDMV": {
			{FileID: "d_sb_stream", Name: "STREAM", Path: "/media/Movies/SingleBD (2025)/BDMV/STREAM", IsDir: true},
		},
		"/media/Movies/SingleBD (2025)/BDMV/STREAM": {
			{FileID: "f_sb_main", Name: "00001.m2ts", Path: "/media/Movies/SingleBD (2025)/BDMV/STREAM/00001.m2ts", PickCode: "pc_sb_main", Size: 40 << 30},
			{FileID: "f_sb_menu", Name: "00002.m2ts", Path: "/media/Movies/SingleBD (2025)/BDMV/STREAM/00002.m2ts", PickCode: "pc_sb_menu", Size: 500 << 20},
		},
		"/media/Movies/SplitBD (2025)": {
			{FileID: "d_sp_bdmv", Name: "BDMV", Path: "/media/Movies/SplitBD (2025)/BDMV", IsDir: true},
		},
		"/media/Movies/SplitBD (2025)/BDMV": {
			{FileID: "d_sp_stream", Name: "STREAM", Path: "/media/Movies/SplitBD (2025)/BDMV/STREAM", IsDir: true},
		},
		"/media/Movies/SplitBD (2025)/BDMV/STREAM": {
			{FileID: "f_sp_1", Name: "00001.m2ts", Path: "/media/Movies/SplitBD (2025)/BDMV/STREAM/00001.m2ts", PickCode: "pc_sp_1", Size: 10 << 30},
			{FileID: "f_sp_2", Name: "00002.m2ts", Path: "/media/Movies/SplitBD (2025)/BDMV/STREAM/00002.m2ts", PickCode: "pc_sp_2", Size: 10 << 30},
			{FileID: "f_sp_3", Name: "00003.m2ts", Path: "/media/Movies/SplitBD (2025)/BDMV/STREAM/00003.m2ts", PickCode: "pc_sp_3", Size: 10 << 30},
		},
	}
	lister := func(_ context.Context, _, _, cloudPath string) ([]strm.CloudEntry, error) {
		return tree[cloudPath], nil
	}
	gen := strm.NewGenerator(app.StrmWriter, app.DB, lister, nil, nil, nil)
	mapping := strm.SyncMapping{ID: "m1", StorageSlug: "u115", CloudDir: "/media", StrmDir: strmRoot, Enabled: true, AutoSync: true}

	// 预先放一个孤儿 .strm 和一个受保护伴生字幕 .ass
	orphanPath := filepath.Join(strmRoot, "Movies", "OldGhost.strm")
	keepSubPath := filepath.Join(strmRoot, "Movies", "Inception (2010).chs.ass")
	_ = os.MkdirAll(filepath.Dir(orphanPath), 0o755)
	_ = os.WriteFile(orphanPath, []byte("http://stale\n"), 0o644)
	_ = os.WriteFile(keepSubPath, []byte("keep-me"), 0o644)

	// 1. 默认跳过 BDMV + sync_clean 清理孤儿但保护伴生字幕
	st1, err := gen.RunSync(ctx, strm.GenerateRequest{
		Mappings:           []strm.SyncMapping{mapping},
		Mode:               strm.GenerateModeSyncClean,
		BDMVMainStreamStrm: false,
	})
	if err != nil {
		t.Fatalf("Generator RunSync 失败: %v", err)
	}
	if st1.Created != 1 || st1.SkippedBDMV != 2 || st1.CleanedOrphans != 1 {
		t.Fatalf("默认扫描应创建 1 条普通视频、跳过 2 个 BDMV、清理 1 条孤儿，实际=%+v", st1)
	}
	if _, err := os.Stat(orphanPath); !os.IsNotExist(err) {
		t.Fatalf("sync_clean 应清理孤儿 %s", orphanPath)
	}
	if _, err := os.Stat(keepSubPath); err != nil {
		t.Fatalf("sync_clean 严禁误删受保护伴生字幕 %s", keepSubPath)
	}

	// 2. 开启 BDMVMainStreamStrm=true -> 仅给单段主正片 SingleBD 生成 1 条 .strm，仍跳过多段切分 SplitBD
	st2, err := gen.RunSync(ctx, strm.GenerateRequest{
		Mappings:           []strm.SyncMapping{mapping},
		Mode:               strm.GenerateModeIncremental,
		BDMVMainStreamStrm: true,
	})
	if err != nil {
		t.Fatalf("开启 BDMVMainStreamStrm 扫描失败: %v", err)
	}
	if st2.Created != 1 || st2.Unchanged != 1 || st2.SkippedBDMV != 1 {
		t.Fatalf("开启单正片 BDMV 开关应新建 1 条 SingleBD、未变 1 条、跳过 1 条无缝分支 SplitBD，实际=%+v", st2)
	}
	singleBDStrm := filepath.Join(strmRoot, "Movies", "SingleBD (2025)", "SingleBD (2025).strm")
	if raw, err := os.ReadFile(singleBDStrm); err != nil || !strings.Contains(string(raw), "pc_sb_main") {
		t.Fatalf("单正片 BDMV STRM 未正确生成或未指向主正片: raw=%q err=%v", string(raw), err)
	}

	// 3. 验证 EventCloudLifeEvent 实时驱动 add -> rename(伴生字幕跟随) -> delete(保护伴生) & 拦截 /BT
	app.Bus.Publish(ctx, domain.EventCloudLifeEvent, cloud115.TreeChangeEvent{
		Kind:         cloud115.TreeChangeAdd,
		StorageSlug:  "u115",
		RemoteFileID: "bt1",
		PickCode:     "pc_bt1",
		CloudPath:    "/BT/unorganized.mkv",
	})
	app.Bus.Publish(ctx, domain.EventCloudLifeEvent, cloud115.TreeChangeEvent{
		Kind:         cloud115.TreeChangeAdd,
		StorageSlug:  "u115",
		RemoteFileID: "le1",
		PickCode:     "pc_le1",
		CloudPath:    "/media/Movies/NewArrival (2026).mkv",
		FileSize:     8 << 30,
	})
	waitCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	_ = app.Bus.WaitIdle(waitCtx)
	cancel()

	if _, err := os.Stat(filepath.Join(strmRoot, "BT", "unorganized.strm")); !os.IsNotExist(err) {
		t.Fatalf("严禁为 /BT 中转目录生成 STRM")
	}
	addedStrm := filepath.Join(strmRoot, "Movies", "NewArrival (2026).strm")
	if _, err := os.Stat(addedStrm); err != nil {
		t.Fatalf("LifeEvent Add 未生成 STRM: %s (%v)", addedStrm, err)
	}
	// 在同目录放伴生字幕后触发 Rename
	oldSub := filepath.Join(strmRoot, "Movies", "NewArrival (2026).chs.ass")
	_ = os.WriteFile(oldSub, []byte("life-sub"), 0o644)

	app.Bus.Publish(ctx, domain.EventCloudLifeEvent, cloud115.TreeChangeEvent{
		Kind:         cloud115.TreeChangeRename,
		StorageSlug:  "u115",
		RemoteFileID: "le1",
		PickCode:     "pc_le1",
		OldCloudPath: "/media/Movies/NewArrival (2026).mkv",
		CloudPath:    "/media/Movies/NewArrival Renamed (2026).mkv",
		FileSize:     8 << 30,
	})
	waitCtx2, cancel2 := context.WithTimeout(ctx, 3*time.Second)
	_ = app.Bus.WaitIdle(waitCtx2)
	cancel2()

	renamedStrm := filepath.Join(strmRoot, "Movies", "NewArrival Renamed (2026).strm")
	renamedSub := filepath.Join(strmRoot, "Movies", "NewArrival Renamed (2026).chs.ass")
	if _, err := os.Stat(renamedStrm); err != nil {
		t.Fatalf("LifeEvent Rename 未生成新 STRM: %v", err)
	}
	if _, err := os.Stat(addedStrm); !os.IsNotExist(err) {
		t.Fatalf("LifeEvent Rename 未清理旧 STRM")
	}
	if _, err := os.Stat(renamedSub); err != nil {
		t.Fatalf("LifeEvent Rename 未同步改名本地伴生字幕: %v", err)
	}

	// 触发 Delete -> 删新 STRM 但保留改名后的伴生字幕
	app.Bus.Publish(ctx, domain.EventCloudLifeEvent, cloud115.TreeChangeEvent{
		Kind:         cloud115.TreeChangeDelete,
		StorageSlug:  "u115",
		RemoteFileID: "le1",
		CloudPath:    "/media/Movies/NewArrival Renamed (2026).mkv",
	})
	waitCtx3, cancel3 := context.WithTimeout(ctx, 3*time.Second)
	_ = app.Bus.WaitIdle(waitCtx3)
	cancel3()

	if _, err := os.Stat(renamedStrm); !os.IsNotExist(err) {
		t.Fatalf("LifeEvent Delete 未删除 STRM")
	}
	if _, err := os.Stat(renamedSub); err != nil {
		t.Fatalf("LifeEvent Delete 严禁误删受保护伴生字幕: %v", err)
	}
}
