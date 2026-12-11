package strm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

type mockCloudResolver struct {
	fn func(ctx context.Context, req domain.CloudLinkRequest) (*domain.CloudDirectLink, error)
}

func (m *mockCloudResolver) ResolveDirectLink(ctx context.Context, req domain.CloudLinkRequest) (*domain.CloudDirectLink, error) {
	return m.fn(ctx, req)
}
func (m *mockCloudResolver) PrewarmDirectLink(ctx context.Context, req domain.CloudLinkRequest) error {
	_, err := m.fn(ctx, req)
	return err
}
func (m *mockCloudResolver) GuardState(_ context.Context, _ string) domain.CloudGuardState {
	return domain.CloudGuardState{}
}

func TestAtomicWriterPreservesMtimeAndProtectsCompanions(t *testing.T) {
	tmpDir := t.TempDir()
	strmRoot := filepath.Join(tmpDir, "strm")
	proj := domain.PathProjector{
		LocalRoot: filepath.Join(tmpDir, "local"),
		CloudRoot: "/media",
		StrmRoot:  strmRoot,
	}
	store := NewMemoryStore()
	writer := NewWriter(WriterConfig{
		Projector:       proj,
		RedirectBaseURL: "http://127.0.0.1:3001/redirect",
		SigningSecret:   "test-secret",
		Store:           store,
	})

	rel, err := domain.NewMediaRelPath("电影/动画电影/Dune (2024)/Dune (2024) 2160p HDR10+.mkv")
	if err != nil {
		t.Fatal(err)
	}

	// 1. 强断言：cloud_path 严禁写入 HTTP URL
	if _, err := writer.WriteAtomic(context.Background(), WriteInput{
		MediaRelPath: rel,
		CloudPath:    "https://cdn.115.com/evil.mkv",
		PickCode:     "pc_bad",
	}); err == nil {
		t.Fatalf("cloud_path 写入 HTTP URL 应被强制拒绝")
	}

	// 2. 首次原子写入
	res1, err := writer.WriteAtomic(context.Background(), WriteInput{
		MediaRelPath:  rel,
		StorageSlug:   "u115",
		PickCode:      "pc_dune",
		FileSize:      20000000000,
		CloudUploaded: true,
	})
	if err != nil || res1.Unchanged {
		t.Fatalf("首次写入失败: err=%v res=%+v", err, res1)
	}

	// 将 mtime 设为 1 小时前，再重复写入相同内容应保持 mtime 不变
	past := time.Now().Add(-1 * time.Hour).Truncate(time.Second)
	if err := os.Chtimes(res1.StrmPath, past, past); err != nil {
		t.Fatal(err)
	}
	res2, err := writer.WriteAtomic(context.Background(), WriteInput{
		MediaRelPath:  rel,
		StorageSlug:   "u115",
		PickCode:      "pc_dune",
		FileSize:      20000000000,
		CloudUploaded: true,
	})
	if err != nil || !res2.Unchanged {
		t.Fatalf("相同内容再次写入应跳过改盘并标记 Unchanged，实际 err=%v res=%+v", err, res2)
	}
	fi, _ := os.Stat(res1.StrmPath)
	if !fi.ModTime().Equal(past) {
		t.Fatalf("内容未变但 mtime 被修改: got=%v want=%v", fi.ModTime(), past)
	}

	// 3. 保护同级伴生文件（.ass / .srt / .nfo / -mediainfo.json）
	dir := filepath.Dir(res1.StrmPath)
	for _, name := range []string{"Dune.zh.ass", "Dune.srt", "Dune.nfo", "Dune-mediainfo.json"} {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("keep"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := writer.SafeDeleteStrm(context.Background(), p); err == nil {
			t.Fatalf("SafeDeleteStrm 严禁删除伴生文件: %s", name)
		}
	}
	if err := writer.SafeDeleteStrm(context.Background(), res1.StrmPath); err != nil {
		t.Fatalf("删除 .strm 文件应成功: %v", err)
	}
}

func TestMediaInfoZstdUnder400BAndCloudBackfill(t *testing.T) {
	// 1. 验证典型电影多轨道（4K DoVi P8 + TrueHD Atmos + 国语 EAC3 + 简繁特效 ASS）经 zstd 压缩后 <400B
	streams := []domain.MediaStream{
		{Index: 0, Type: "Video", Codec: "hevc", Width: 3840, Height: 2160, BitDepth: 10, VideoRange: "DoVi", VideoRangeType: "DoVi", DVProfile: 8, IsDefault: true},
		{Index: 1, Type: "Audio", Codec: "truehd", Language: "eng", Channels: 8, ChannelLayout: "7.1", SampleRate: 48000, IsDefault: true},
		{Index: 2, Type: "Audio", Codec: "eac3", Language: "chi", Channels: 6, ChannelLayout: "5.1", SampleRate: 48000},
		{Index: 3, Type: "Subtitle", Codec: "ass", Language: "chi", Title: "简中特效", IsDefault: true},
		{Index: 4, Type: "Subtitle", Codec: "srt", Language: "eng", Title: "English"},
	}
	zst, err := CompressMediaStreams(streams)
	if err != nil {
		t.Fatal(err)
	}
	if len(zst) >= 400 {
		t.Fatalf("zstd 压缩体积应 <400B，实际 %dB", len(zst))
	}
	decoded, err := DecompressMediaStreams(zst)
	if err != nil || len(decoded) != len(streams) || decoded[0].DVProfile != 8 || decoded[3].Title != "简中特效" {
		t.Fatalf("zstd 解压还原不一致: err=%v decoded=%+v", err, decoded)
	}

	// 2. 验证本地中文非 ASCII 路径探测（MKV EBML 魔数）+ 持久化 + -mediainfo.json 导出
	tmpDir := t.TempDir()
	cnVideo := filepath.Join(tmpDir, "沙丘2 (2024).mkv")
	if err := os.WriteFile(cnVideo, append([]byte{0x1A, 0x45, 0xDF, 0xA3}, make([]byte, 128)...), 0o644); err != nil {
		t.Fatal(err)
	}
	store := NewMemoryStore()
	prober := NewMediaInfoProber(store, nil)
	prober.MediaInfoBin = "" // 验证毫秒级纯 Go 容器头降级
	prober.FFprobeBin = ""
	prober.ExportSidecarJSON = true

	rec := &domain.StrmRecord{
		StorageSlug:  "u115",
		PickCode:     "pc_cn",
		MediaRelPath: "电影/外语电影/沙丘2 (2024).mkv",
		CloudPath:    "/media/电影/外语电影/沙丘2 (2024).mkv",
		FileSize:     132,
	}
	start := time.Now()
	info, zstBytes, err := prober.ProbeLocalAndPersist(context.Background(), cnVideo, rec, filepath.Join(tmpDir, "沙丘2 (2024).strm"))
	elapsed := time.Since(start)
	if err != nil || info.Container != "mkv" || len(zstBytes) == 0 {
		t.Fatalf("本地探测失败: err=%v info=%+v", err, info)
	}
	if elapsed > 50*time.Millisecond {
		t.Fatalf("本地快速探测耗时过长: %v", elapsed)
	}
	if _, err := os.Stat(filepath.Join(tmpDir, "沙丘2 (2024)-mediainfo.json")); err != nil {
		t.Fatalf("未生成伴生 -mediainfo.json: %v", err)
	}

	// 3. 验证 P2 云端开头字节限速探测
	cdnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Range"), "bytes=0-") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte{0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p', 'm', 'p', '4', '2', 'a', 'v', 'c', '1'})
	}))
	defer cdnSrv.Close()

	prober.CloudResolver = &mockCloudResolver{
		fn: func(_ context.Context, req domain.CloudLinkRequest) (*domain.CloudDirectLink, error) {
			if req.Priority != domain.QoSP2Backfill {
				t.Errorf("云端补全必须使用 P2 优先级，实际 %d", req.Priority)
			}
			return &domain.CloudDirectLink{URL: cdnSrv.URL, FileSize: 9999}, nil
		},
	}
	cloudInfo, err := prober.BackfillCloudMediaInfo(context.Background(), &domain.StrmRecord{
		StorageSlug:  "u115",
		PickCode:     "pc_cloud",
		MediaRelPath: "电视剧/欧美剧/Show.mp4",
		CloudPath:    "/media/电视剧/欧美剧/Show.mp4",
		FileSize:     9999,
	})
	if err != nil || cloudInfo.Container != "mp4" || cloudInfo.ProbeStatus != "ready" {
		t.Fatalf("云端 P2 探测失败: err=%v info=%+v", err, cloudInfo)
	}
}

func TestTwelvePartitionAuditShareMountPlayHealthAndRedirectPlusAmp(t *testing.T) {
	tmpDir := t.TempDir()
	strmRoot := filepath.Join(tmpDir, "strm")
	proj := domain.PathProjector{CloudRoot: "/media", StrmRoot: strmRoot}
	store := NewMemoryStore()
	writer := NewWriter(WriterConfig{
		Projector:       proj,
		RedirectBaseURL: "http://127.0.0.1:3001/redirect",
		SigningSecret:   "sig_key",
		Store:           store,
	})

	// 1. ShareMount 直挂含 + 和 & 的特殊路径（Disney+ / HDR10+ / Fast & Furious）
	mounter := NewShareMounter(writer, store)
	mounted, err := mounter.MountFiles(context.Background(), "电影/外语电影", "u115", []ShareMountFile{
		{
			RemoteFileID:     "sf_1",
			RelPath:          "Disney+/Fast & Furious HDR10+ (2024).mkv",
			FileSize:         4096000,
			ShareCode:        "sw_share1",
			ShareReceiveCode: "a1b2",
		},
	})
	if err != nil || len(mounted) != 1 {
		t.Fatalf("ShareMount 直挂失败: err=%v mounted=%+v", err, mounted)
	}

	// 再写入一条自有 115 记录用于测试 12 子库审计和播放故障自愈
	relDead, _ := domain.NewMediaRelPath("电视剧/动漫番剧/DeadShow/S01E01.mkv")
	resDead, err := writer.WriteAtomic(context.Background(), WriteInput{
		MediaRelPath: relDead,
		StorageSlug:  "u115",
		PickCode:     "pc_old_dead",
		CloudUploaded: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// 在死链同目录放一条伴生 .ass 字幕，审计清理后必须完好保留
	companionASS := filepath.Join(filepath.Dir(resDead.StrmPath), "S01E01.zh.ass")
	if err := os.WriteFile(companionASS, []byte("[Script Info]"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 2. StrmPlayHealth 连续 2 次失败触发自愈重刷 pick_code
	relHeal, _ := domain.NewMediaRelPath("电视剧/欧美剧/HealShow/S01E01.mkv")
	resHeal, err := writer.WriteAtomic(context.Background(), WriteInput{
		MediaRelPath:  relHeal,
		StorageSlug:   "u115",
		PickCode:      "pc_stale",
		CloudUploaded: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	health := NewPlayHealthMonitor(writer, store, func(_ context.Context, rec *domain.StrmRecord) (bool, string, error) {
		if rec.PickCode == "pc_stale" {
			return true, "pc_fresh_healed", nil
		}
		return false, "", nil
	}, 2)
	r1, _ := health.ReportOutcome(context.Background(), resHeal.StrmPath, false)
	if r1.Action != "skipped" {
		t.Fatalf("第 1 次失败未达阈值应跳过，实际 %s", r1.Action)
	}
	r2, err := health.ReportOutcome(context.Background(), resHeal.StrmPath, false)
	if err != nil || r2.Action != "refreshed_pickcode" || r2.NewPickCode != "pc_fresh_healed" {
		t.Fatalf("第 2 次失败应自动重刷 pick_code，实际 err=%v res=%+v", err, r2)
	}
	updatedRec, _ := store.GetStrmByPath(context.Background(), resHeal.StrmPath)
	if updatedRec.PickCode != "pc_fresh_healed" {
		t.Fatalf("数据库记录未更新为新 pick_code: %+v", updatedRec)
	}

	// 3. 12 子库分区死链审计
	auditor := NewAuditor(writer, store, proj, nil, func(_ context.Context, rec *domain.StrmRecord) (bool, string, error) {
		return rec.PickCode != "pc_old_dead", rec.PickCode, nil
	})
	report, err := auditor.Run(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Partitions) != 12 {
		t.Fatalf("期望 12 个子库分区，实际 %d", len(report.Partitions))
	}
	if report.TotalDead != 1 || report.TotalClean != 1 {
		t.Fatalf("期望检出并清理 1 条死链，实际 dead=%d clean=%d", report.TotalDead, report.TotalClean)
	}
	if _, err := os.Stat(companionASS); err != nil {
		t.Fatalf("审计清理不得误删伴生 .ass 字幕: %v", err)
	}

	// 4. 通用 /redirect 302 测试未编码 '+' 与 '&'（Disney+ / HDR10+ / Fast & Furious）双候选无损解码
	var capturedReq domain.CloudLinkRequest
	redir := NewRedirectHandler(&mockCloudResolver{
		fn: func(_ context.Context, req domain.CloudLinkRequest) (*domain.CloudDirectLink, error) {
			capturedReq = req
			return &domain.CloudDirectLink{URL: "https://cdn.115.test/stream_ok"}, nil
		},
	}, store, health, "sig_key")

	relSpecial := "电影/外语电影/Disney+/Fast & Furious HDR10+ (2024).mkv"
	sig := SignRedirectParams("sig_key", "u115", "", "sw_share1", "sf_1", relSpecial)
	// 故意保留未编码 '+' 和路径中间的 '&'（空格按 HTTP 请求行编码为 %20），模拟各种播放器/Emby 原始请求
	rawReqURL := "/redirect?storage=u115&share_code=sw_share1&receive_code=a1b2&file_id=sf_1&path=" + strings.ReplaceAll(relSpecial, " ", "%20") + "&sig=" + sig
	req := httptest.NewRequest(http.MethodGet, rawReqURL, nil)
	req.Header.Set("User-Agent", "Infuse/7.8")
	recW := httptest.NewRecorder()
	redir.ServeHTTP(recW, req)

	if recW.Code != http.StatusFound {
		t.Fatalf("期望 302 Found，实际 %d body=%s", recW.Code, recW.Body.String())
	}
	if recW.Header().Get("Location") != "https://cdn.115.test/stream_ok" {
		t.Fatalf("302 Location 错误: %s", recW.Header().Get("Location"))
	}
	if capturedReq.ShareCode != "sw_share1" || capturedReq.RemoteFileID != "sf_1" || capturedReq.UserAgent != "Infuse/7.8" {
		t.Fatalf("转发给 CloudLinkResolver 参数不完整: %+v", capturedReq)
	}
	if !strings.Contains(capturedReq.CloudPath, "Fast & Furious HDR10+") {
		t.Fatalf("未无损保留 + 与 & 路径字符: %s", capturedReq.CloudPath)
	}

	// 5. 自有 115 网盘文件（ShareCode 为空，RemoteFileID 非空）BuildRedirectURL 与 RedirectHandler 签名对称性验证
	relOwn, _ := domain.NewMediaRelPath("电影/外语电影/Signal (2016)/Signal (2016) - [1080p].mkv")
	ownURL := writer.BuildRedirectURL(WriteInput{
		MediaRelPath:  relOwn,
		StorageSlug:   "u115",
		PickCode:      "evbc3q74lgoiqzsc9",
		RemoteFileID:  "3581436199107036570",
		CloudPath:     "/media/Test/strm_e2e/Signal (2016).mkv",
		CloudUploaded: true,
	})
	if strings.Contains(ownURL, "file_id=") {
		t.Fatalf("自有网盘 URL 不应冗余携带 file_id: %s", ownURL)
	}
	uOwn, err := url.Parse(ownURL)
	if err != nil {
		t.Fatalf("解析自有网盘 URL 失败: %v", err)
	}
	ownRec := httptest.NewRecorder()
	redir.ServeHTTP(ownRec, httptest.NewRequest(http.MethodGet, uOwn.RequestURI(), nil))
	if ownRec.Code != http.StatusFound {
		t.Fatalf("自有网盘 .strm URL 重定向签名校验必须返回 302，实际=%d body=%s url=%s", ownRec.Code, ownRec.Body.String(), ownURL)
	}
}
