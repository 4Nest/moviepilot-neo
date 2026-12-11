package main

import (
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func TestTransferSafetyIndexCloudLockAndCommonRootExclusion(t *testing.T) {
	items := []pluginsdk.TransferSafetyItem{
		// 1. 仅本地整理，未上 115 -> 严禁进入安全索引
		{
			TransferID:    1,
			DownloadHash:  "hash_local_only",
			SrcPath:       "/downloads/movies/LocalOnly/movie.mkv",
			DestStorage:   "local",
			CloudUploaded: false,
			Status:        true,
		},
		// 2. 整理失败，即使 dest_storage=u115 -> 严禁进入安全索引
		{
			TransferID:    2,
			DownloadHash:  "hash_failed",
			SrcPath:       "/downloads/movies/FailedMovie/movie.mkv",
			DestStorage:   "u115",
			CloudUploaded: true,
			Status:        false,
		},
		// 3. 成功整理且 dest_storage='u115' -> 合法安全项
		{
			TransferID:    3,
			DownloadHash:  "HASH_U115_UPPER",
			SrcPath:       "/downloads/movies/SafeMovieA/SafeMovieA.mkv",
			DestStorage:   "u115",
			CloudUploaded: false,
			Status:        true,
		},
		// 4. 成功整理且 strm_record.cloud_uploaded=true（即使 dest_storage 为别名）-> 合法安全项
		{
			TransferID:    4,
			DownloadHash:  "",
			SrcPath:       "/downloads/tv/ShowB/Season 1/S01E01.mkv",
			DestStorage:   "local",
			CloudUploaded: true,
			Status:        true,
		},
	}

	excludedSaveDirs := map[string]struct{}{
		"/downloads/movies": {},
		"/downloads/tv":     {},
	}

	idx := BuildTransferSafetyIndex(items, excludedSaveDirs)

	// 未上 115 与失败记录必须被拒
	if idx.IsSafeTransferred("hash_local_only", "/downloads/movies/LocalOnly/movie.mkv") {
		t.Fatalf("未上 115 的本地整理记录严禁通过安全锁")
	}
	if idx.IsSafeTransferred("hash_failed", "/downloads/movies/FailedMovie/movie.mkv") {
		t.Fatalf("整理失败的记录严禁通过安全锁")
	}

	// 公共根目录绝不能命中祖先目录安全盘！
	if idx.IsSafeTransferred("other_hash", "/downloads/movies") {
		t.Fatalf("公共根目录 /downloads/movies 不得计入安全盘")
	}
	if idx.IsSafeTransferred("other_hash", "/downloads/tv") {
		t.Fatalf("公共根目录 /downloads/tv 不得计入安全盘")
	}

	// 合法安全项通过 Hash / 单文件 / 精确子目录命中
	if !idx.IsSafeTransferred("hash_u115_upper", "") {
		t.Fatalf("u115 记录应通过大小写不敏感 Hash 命中安全锁")
	}
	if !idx.IsSafeTransferred("", "/downloads/movies/SafeMovieA") {
		t.Fatalf("u115 精确影片目录应命中安全锁")
	}
	if !idx.IsSafeTransferred("", "/downloads/tv/ShowB") {
		t.Fatalf("cloud_uploaded=true 剧集根目录应命中安全锁")
	}
}

func TestNormalizeTorrentDoesNotTrustTagWithoutCloudLock(t *testing.T) {
	cfg := DefaultConfig()
	engine := NewCleanEngine(cfg)
	safety := BuildTransferSafetyIndex([]pluginsdk.TransferSafetyItem{
		{
			TransferID:    10,
			DownloadHash:  "localonly",
			SrcPath:       "/downloads/movies/Untransferred/a.mkv",
			DestStorage:   "local",
			CloudUploaded: false,
			Status:        true,
		},
	}, map[string]struct{}{"/downloads/movies": {}})

	raw := map[string]any{
		"hash":         "localonly",
		"name":         "Untransferred",
		"save_path":    "/downloads/movies",
		"content_path": "/downloads/movies/Untransferred",
		"tags":         "已整理,movie",
		"progress":     1.0,
		"ratio":        5.0,
		"seeding_time": 999999,
		"state":        "uploading",
		"size":         int64(10 * GiB),
	}
	nt := engine.NormalizeTorrent(raw, "qB", safety, time.Now())
	if nt.IsTransferred || nt.CloudUploaded {
		t.Fatalf("即使带 '已整理' 标签，未上 115 严禁标记为已整理安全状态")
	}
	if nt.Progress != 100 || nt.State != "seeding" {
		t.Fatalf("归一化状态错误: progress=%v state=%s", nt.Progress, nt.State)
	}
}

func TestCleanEngineTenDimRegexMetricsAndDiskGuard(t *testing.T) {
	cfg := DefaultConfig()
	cfg.ProtectTags = []string{"保种", "keep"}
	cfg.GlobalExcludeRegex = `-FRDS$`
	cfg.Rules = []CleanRule{
		{
			ID:                   "r1",
			Name:                 "达标清理",
			Enabled:              true,
			MetricLogic:          "any",
			MinRatio:             floatPtr(2.0),
			MinSeedingHours:      floatPtr(72),
			NameRegex:            `2160p|1080p`,
			ExcludeNameRegex:     `-WiKi$`,
			SavePathRegex:        `/downloads`,
			ExcludeSavePathRegex: `/downloads/vip`,
			TrackerRegex:         `pt\.example\.com`,
			ExcludeTrackerRegex:  `forbidden\.org`,
			CategoryRegex:        `movie`,
			TagRegex:             `pt`,
			ExcludeTagRegex:      `do_not_touch`,
			States:               []string{"seeding", "stalled"},
			RequireTransferred:   true,
			DeleteFiles:          true,
		},
	}
	cfg.DiskGuard = DiskGuardConfig{
		Enabled:              true,
		FreeSpaceThresholdGB: 50,
		TargetFreeSpaceGB:    90,
		MinProtectHours:      24,
		SortBy:               "largest_size",
		DeleteFiles:          true,
	}

	engine := NewCleanEngine(cfg)
	free := 30 * GiB
	views := []DownloaderView{
		{
			Name:      "qB",
			Type:      "qbittorrent",
			FreeSpace: &free,
			Torrents: []NormalizedTorrent{
				{
					// 命中 r1 (ratio >= 2)
					Downloader: "qB", Hash: "h1", Name: "Movie.2024.2160p-GroupA",
					SavePath: "/downloads/movies", Size: int64(20 * GiB), Ratio: 2.5,
					SeedingSeconds: 10 * 3600, Progress: 100, State: "seeding",
					Category: "movie", Tags: []string{"pt"}, Tracker: "https://pt.example.com/announce",
					IsTransferred: true, CloudUploaded: true,
				},
				{
					// 命中全局排除正则 -FRDS$ -> 保护
					Downloader: "qB", Hash: "h2", Name: "Movie.2024.1080p-FRDS",
					SavePath: "/downloads/movies", Size: int64(50 * GiB), Ratio: 5.0,
					SeedingSeconds: 100 * 3600, Progress: 100, State: "seeding",
					Category: "movie", Tags: []string{"pt"}, Tracker: "https://pt.example.com/announce",
					IsTransferred: true, CloudUploaded: true,
				},
				{
					// 未命中 r1（ratio<2 且 seeding<72h），但常规清完后剩余 30+20=50GB 仍不触发 disk_guard? 等下：50 < 50 为 false！
					// 改为剩余 25GB 验证 disk_guard 触发：25+20=45 < 50，目标 90 -> 选最大体积且已上云的 h3(50GB)
					Downloader: "qB", Hash: "h3", Name: "Big.Movie.2024.2160p-Other",
					SavePath: "/downloads/movies", Size: int64(50 * GiB), Ratio: 0.8,
					SeedingSeconds: 48 * 3600, Progress: 100, State: "seeding",
					Category: "other", Tags: []string{"normal"}, Tracker: "https://other.org/announce",
					IsTransferred: true, CloudUploaded: true,
				},
				{
					// 未上 115，哪怕体积再大也不得被 disk_guard 选中
					Downloader: "qB", Hash: "h4", Name: "Huge.NotUploaded.2160p",
					SavePath: "/downloads/movies", Size: int64(100 * GiB), Ratio: 10.0,
					SeedingSeconds: 500 * 3600, Progress: 100, State: "seeding",
					IsTransferred: false, CloudUploaded: false,
				},
			},
		},
	}
	free = 25 * GiB

	plan := engine.Plan(views)
	if len(plan.Errors) != 0 {
		t.Fatalf("不应存在规划错误: %v", plan.Errors)
	}
	if len(plan.Candidates) != 2 {
		t.Fatalf("预期命中 2 个候选（r1: h1 + disk_guard: h3），实际 %d: %+v", len(plan.Candidates), plan.Candidates)
	}
	if plan.Candidates[0].Hash != "h1" || plan.Candidates[0].RuleID != "r1" {
		t.Fatalf("首个候选应为 r1 命中 h1，实际 %+v", plan.Candidates[0])
	}
	if plan.Candidates[1].Hash != "h3" || plan.Candidates[1].RuleID != DiskGuardRuleID {
		t.Fatalf("次个候选应为 disk_guard 命中 h3，实际 %+v", plan.Candidates[1])
	}
}

func TestInvalidRegexAbortsPlan(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Rules = []CleanRule{
		{ID: "bad", Name: "非法正则规则", Enabled: true, NameRegex: "[unclosed"},
	}
	plan := NewCleanEngine(cfg).Plan(nil)
	if len(plan.Errors) == 0 {
		t.Fatalf("非法正则必须被检出并阻断计划")
	}
}
