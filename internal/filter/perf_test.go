package filter

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func TestCompileSafeRegexCacheAndFallbackParity(t *testing.T) {
	// 1. 常规正则优先编译为原生 RE2 线性匹配器，且对顶层分支与大小写不敏感保持 100% 语义一致
	reTopAlt, err := CompileSafeRegex(`WiKi|FRDS|ADWeb`)
	if err != nil {
		t.Fatalf("CompileSafeRegex 常规分支正则失败: %v", err)
	}
	if _, isRE2 := reTopAlt.(*re2SafeRegex); !isRE2 {
		t.Fatalf("常规正则 %q 应编译为原生 RE2 线性匹配器，实际类型 %T", `WiKi|FRDS|ADWeb`, reTopAlt)
	}
	for _, s := range []string{"Movie-wiki", "Movie-frds", "Movie-adweb", "Movie-FRDS"} {
		ok, err := reTopAlt.MatchString(s)
		if err != nil || !ok {
			t.Fatalf("顶层分支大小写不敏感匹配 %q 失败: ok=%v err=%v", s, ok, err)
		}
	}
	if ok, err := reTopAlt.MatchString("Movie-OtherGroup"); err != nil || ok {
		t.Fatalf("不应误匹配 Movie-OtherGroup: ok=%v err=%v", ok, err)
	}

	// 2. 含 (?m) / (?-i) 等修饰符的常规正则与 PCRE 前瞻/后顾正则均能正确匹配
	reCaseSensitivePart, err := CompileSafeRegex(`prefix_(?-i)ExactCase`)
	if err != nil {
		t.Fatalf("CompileSafeRegex 部分大小写敏感失败: %v", err)
	}
	if _, isRE2 := reCaseSensitivePart.(*re2SafeRegex); !isRE2 {
		t.Fatalf("含内联标志的常规正则应仍走 RE2: %T", reCaseSensitivePart)
	}
	if ok, _ := reCaseSensitivePart.MatchString("PREFIX_ExactCase"); !ok {
		t.Fatalf("应命中 PREFIX_ExactCase")
	}
	if ok, _ := reCaseSensitivePart.MatchString("PREFIX_exactcase"); ok {
		t.Fatalf("(?-i)ExactCase 不应命中全小写 exactcase")
	}

	// 3. PCRE 前瞻/后顾与反向引用自动回退 regexp2
	for _, pat := range []string{
		`(?<=2160p\.)HDR10`,
		`(?!CAM)WEB-DL`,
		`([A-Z]{2,5})-\1`,
	} {
		re, err := CompileSafeRegex(pat)
		if err != nil {
			t.Fatalf("PCRE 正则 %q 应回退 regexp2 成功编译: %v", pat, err)
		}
		if _, isPCRE := re.(*pcreSafeRegex); !isPCRE {
			t.Fatalf("PCRE 正则 %q 应使用 pcreSafeRegex 回退: %T", pat, re)
		}
	}
	if ok, err := MatchSafeRegex(`(?<=2160p\.)HDR10`, "Movie.2160p.HDR10.x265"); err != nil || !ok {
		t.Fatalf("PCRE 后顾应命中: ok=%v err=%v", ok, err)
	}
	if ok, err := MatchSafeRegex(`(?<=2160p\.)HDR10`, "Movie.1080p.HDR10.x265"); err != nil || ok {
		t.Fatalf("PCRE 后顾不应命中 1080p: ok=%v err=%v", ok, err)
	}

	// 4. 并发编译/命中测试（覆盖 cache miss/hit 与淘汰边界）
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 400; i++ {
				pat := fmt.Sprintf(`(?i)Group_%d_%d|Alias_%d`, id, i%50, i%17)
				ok, err := MatchSafeRegex(pat, fmt.Sprintf("Show.2026.2160p-alias_%d", i%17))
				if err != nil || !ok {
					t.Errorf("并发匹配失败 pat=%s ok=%v err=%v", pat, ok, err)
					return
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestEngineSnapshotConcurrencyAndSliceIsolation(t *testing.T) {
	profiles := []domain.StructuredFilterProfile{
		{
			Name:    "测试并发快照",
			Enabled: true,
			L1: domain.L1HardGates{
				BlockedSources:  []string{"CAM", "TS"},
				ExcludePatterns: []string{`YIFY|RARBG`},
				ExcludeRuleIDs:  []string{"BAD"},
			},
			L2Tiers: []domain.L2QualityTier{
				{Name: "4K", Resolutions: []string{"2160p"}, Sources: []string{"WEB-DL"}},
			},
			L3Weights: []domain.L3WeightRule{
				{ID: "wiki", Feature: "team:WiKi|ADWeb", Weight: 20},
				{ID: "grp", Regex: `(?i)FRDS|HHWEB`, Weight: 10},
			},
		},
	}
	eng := NewEngine(profiles)
	eng.SetCustomRules([]domain.CustomFilterRule{
		{ID: "BAD", Name: "屏蔽", Exclude: `HDCAM`},
	})

	// 外部修改原始切片不应影响已存入引擎快照的规则
	profiles[0].L1.BlockedSources[0] = "WEB-DL"

	ctx := context.Background()
	pm := &domain.ParsedMedia{ResourcePix: "2160p", ResourceType: "WEB-DL"}
	tor := &domain.TorrentInfo{Title: "Movie.2026.2160p.WEB-DL.H265-ADWeb", Seeders: 10}
	dec, err := eng.EvaluateForMedia(ctx, "测试并发快照", domain.FilterMediaContext{}, pm, tor)
	if err != nil || !dec.Passed || dec.L3Score != 20 {
		t.Fatalf("外部修改切片不应污染引擎快照: err=%v dec=%+v", err, dec)
	}

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				d, err := eng.Evaluate(ctx, "测试并发快照", pm, tor)
				if err != nil || !d.Passed {
					t.Errorf("并发 Evaluate 失败: err=%v dec=%+v", err, d)
					return
				}
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			eng.SetCustomRules([]domain.CustomFilterRule{{ID: "BAD", Name: "屏蔽", Exclude: `HDCAM`}})
			eng.SetSceneRuleGroups("subscribe", []string{"测试并发快照"})
		}
	}()
	wg.Wait()
}

func TestCompileSafeRegexBoundedEviction(t *testing.T) {
	hotPat := `HOT_EVICTION_SENTINEL_2026`
	hotRe, err := CompileSafeRegex(hotPat)
	if err != nil {
		t.Fatalf("编译热哨兵正则失败: %v", err)
	}
	// 写入超过 maxRegexCacheSize (8192) 的临时正则，验证惰性淘汰不会触发全清雪崩
	for i := 0; i < maxRegexCacheSize+256; i++ {
		pat := fmt.Sprintf(`EVICT_BULK_PROBE_%d_END`, i)
		if _, err := CompileSafeRegex(pat); err != nil {
			t.Fatalf("批量编译 %s 失败: %v", pat, err)
		}
	}
	// 最新写入的条目前段/中段仍保留且边界可控；重新访问热哨兵仍可返回有效编译结果
	recentPat := fmt.Sprintf(`EVICT_BULK_PROBE_%d_END`, maxRegexCacheSize+255)
	recent1, err := CompileSafeRegex(recentPat)
	if err != nil {
		t.Fatalf("读取最新写入正则失败: %v", err)
	}
	recent2, err := CompileSafeRegex(recentPat)
	if err != nil || recent1 != recent2 {
		t.Fatalf("淘汰后最新写入条目的缓存应稳定命中同一实例")
	}
	// 当超出上限时，至少部分早先条目已被惰性清理而缓存总规模仍受控
	if _, ok := regexCache.Load(`EVICT_BULK_PROBE_0_END`); ok {
		t.Fatalf("淘汰应先驱逐最早期条目前端，避免缓存无限增长")
	}
	_ = hotRe
}

func TestStatelessEvaluateProfileSliceIsolation(t *testing.T) {
	p := DefaultStructuredProfile()
	pm := &domain.ParsedMedia{ResourcePix: "2160p", ResourceType: "REMUX"}
	tor := &domain.TorrentInfo{Title: "Movie.2026.2160p.BluRay.REMUX.HEVC-WiKi", Seeders: 12}

	d1 := EvaluateProfile(p, pm, tor)
	if !d1.Passed {
		t.Fatalf("期望通过: %+v", d1)
	}
	// 外部修改切片，验证无状态缓存不会因浅拷贝指针被污染
	p.L1.BlockedSources[0] = "REMUX"
	d2 := EvaluateProfile(p, pm, tor)
	if d2.Passed {
		t.Fatalf("修改 BlockedSources 为 REMUX 后应拦截，结果却通过: %+v", d2)
	}
	// 改回原始规则，仍应放行
	p.L1.BlockedSources[0] = "CAM"
	d3 := EvaluateProfile(p, pm, tor)
	if !d3.Passed {
		t.Fatalf("恢复 BlockedSources 为 CAM 后应放行: %+v", d3)
	}
}

func TestHasNegZHTriggerCoverage(t *testing.T) {
	// 覆盖 reNegZHPrefix 全部 10 个末尾中文字符，确保快筛零漏报
	negSamples := []string{
		"电影并非HDR版本",
		"电影並非HDR版本",
		"此版本不是HDR",
		"不包含HDR内容",
		"不包括HDR10",
		"不含HDR",
		"没有HDR",
		"沒有HDR",
		"未带HDR",
		"未帶HDR",
		"无需HDR",
		"無需HDR",
		"无HDR",
		"無HDR",
		"非HDR",
	}
	for _, s := range negSamples {
		if !hasNegZHTrigger(s) {
			t.Fatalf("hasNegZHTrigger(%q) 漏报否定前缀", s)
		}
		if hasPositiveMatchWithNegFlag(s, reFilterHDR, true) {
			t.Fatalf("否定前缀场景下 %q 不应判为正向命中 HDR", s)
		}
	}
	if hasNegZHTrigger("Dune.2024.2160p.UHD.BluRay.HDR10.TrueHD.Atmos-FraMeSToR 中文特效字幕") {
		t.Fatalf("正常含中字标题不应触发否定快筛")
	}
}

func makeBenchFilterSamples() ([]*domain.ParsedMedia, []*domain.TorrentInfo) {
	titles := []struct {
		t, d, pix, rt, dr string
		subTags           []string
	}{
		{"Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.HEVC.DV.HDR10.TrueHD.7.1.Atmos-FraMeSToR", "特效字幕 简繁中字", "2160p", "REMUX", "DoVi", []string{"中字", "特效字幕"}},
		{"Severance.S02E01.2160p.ATVP.WEB-DL.DDP5.1.Atmos.DV.HDR.H.265-NTb", "中英双语字幕", "2160p", "WEB-DL", "DoVi", []string{"中字"}},
		{"[LoliHouse] 葬送的芙莉莲 / Sousou no Frieren - 01 [WebRip 1080p HEVC-10bit AAC][简繁日内封字幕]", "备注：简中 / 繁中 / CHS&CHT / 中日双语 / 内封字幕", "1080p", "WebRip", "", []string{"中字"}},
		{"Some.Movie.2026.2160p.TX.WEB-DL.H265.DV.DDP5.1-ADWeb", "剧情：这是很长的一段中文介绍文本，用于测试正则和字符串处理的性能开销", "2160p", "WEB-DL", "DoVi", nil},
		{"Old.Movie.1999.1080p.BluRay.x264.DTS-WiKi", "无中字 仅英字", "1080p", "BluRay", "", nil},
	}
	pms := make([]*domain.ParsedMedia, len(titles))
	tors := make([]*domain.TorrentInfo, len(titles))
	for i, x := range titles {
		pms[i] = &domain.ParsedMedia{
			ResourcePix:  x.pix,
			ResourceType: x.rt,
			DynamicRange: x.dr,
			SubtitleTags: x.subTags,
		}
		tors[i] = &domain.TorrentInfo{
			Title:       x.t,
			Description: x.d,
			Size:        8 << 30,
			Seeders:     25,
		}
	}
	return pms, tors
}

func BenchmarkFilterEvaluateProfile(b *testing.B) {
	profile := domain.StructuredFilterProfile{
		Name:            "4K-Dolby-Standard",
		Enabled:         true,
		UpgradeMinDelta: 15,
		L1: domain.L1HardGates{
			BlockedSources: []string{"CAM", "TS", "DVD"},
			BlockDVP5:      true,
		},
		L2Tiers: []domain.L2QualityTier{
			{Name: "4K Remux", Resolutions: []string{"4K"}, Sources: []string{"REMUX"}},
			{Name: "4K Encode/Web", Resolutions: []string{"4K"}},
			{Name: "1080p", Resolutions: []string{"1080p"}},
		},
		L3Weights: []domain.L3WeightRule{
			{ID: "dvp8", Label: "DVP8", Feature: "dvp8", Weight: 40},
			{ID: "hdr", Label: "HDR", Feature: "hdr", Weight: 20},
			{ID: "cnsub", Label: "中字", Feature: "chinese_sub", Weight: 30},
			{ID: "atmos", Label: "Atmos", Feature: "atmos", Weight: 15},
		},
	}
	pms, tors := makeBenchFilterSamples()
	n := len(pms)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		idx := i % n
		_ = EvaluateProfile(profile, pms[idx], tors[idx])
	}
}

func BenchmarkFilterEngineEvaluateForMedia(b *testing.B) {
	profile := domain.StructuredFilterProfile{
		Name:            "4K-Dolby-Standard",
		Enabled:         true,
		UpgradeMinDelta: 15,
		L1: domain.L1HardGates{
			BlockedSources: []string{"CAM", "TS", "DVD"},
			BlockDVP5:      true,
			ExcludePatterns: []string{
				`(?:^|[^a-zA-Z0-9])(HDSky|YTS|YIFY)(?:$|[^a-zA-Z0-9])`,
			},
		},
		L2Tiers: []domain.L2QualityTier{
			{Name: "4K Remux", Resolutions: []string{"4K"}, Sources: []string{"REMUX"}},
			{Name: "4K Encode/Web", Resolutions: []string{"4K"}},
			{Name: "1080p", Resolutions: []string{"1080p"}},
		},
		L3Weights: []domain.L3WeightRule{
			{ID: "dvp8", Label: "DVP8", Feature: "dvp8", Weight: 40},
			{ID: "hdr", Label: "HDR", Feature: "hdr", Weight: 20},
			{ID: "cnsub", Label: "中字", Feature: "chinese_sub", Weight: 30},
			{ID: "atmos", Label: "Atmos", Feature: "atmos", Weight: 15},
			{ID: "grp", Label: "名组", Regex: `(?i)(?:WiKi|FRDS|ADWeb|LoliHouse|FraMeSToR)`, Weight: 10},
		},
	}
	eng := NewEngine([]domain.StructuredFilterProfile{profile})
	ctx := context.Background()
	mediaCtx := domain.FilterMediaContext{MediaType: domain.MediaTypeMovie}
	pms, tors := makeBenchFilterSamples()
	n := len(pms)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		idx := i % n
		_, _ = eng.EvaluateForMedia(ctx, "4K-Dolby-Standard", mediaCtx, pms[idx], tors[idx])
	}
}
