package filter

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// =========================================================================
// 1. 两阶段零回溯 DV Profile 判别器（完整移植 test_dolby_profile_rules.py 全部 40+ 真实与对抗用例）
// =========================================================================

func TestDVProfileClassificationFullParity(t *testing.T) {
	cases := []struct {
		want  DVProfile
		title string
		desc  string
	}{
		// === P8：流媒体 + HDR / HLG / Hybrid ===
		{DVP8, "The Kardashians S08E08 DV HDR 2160p DSNP WEB-DL DDP 5.1 H.265-NTb", ""},
		{DVP8, "Coyote vs. Acme 2026 2160p iT WEB-DL DDP 5.1 DV HDR10+ HEVC-BYNDR", ""},
		{DVP8, "Masters of the Universe 2026 2160p AMZN WEB-DL DV HDR H265 DDP5.1 Atmos-BiVerse@ADWeb", ""},
		{DVP8, "City of God S01 2024 2160p MAX WEB-DL x265 DV HDR DDP5.1 Atmos-ADWeb", ""},
		{DVP8, "The Matrix Resurrections 2021 Hybrid 2160p WEB-DL HEVC DD+ 5.1 Atmos DoVi-SumVision", ""},
		{DVP8, "Some Documentary 2026 2160p ATVP WEB-DL DV HLG H.265-NTb", "Profile 8.4"},
		{DVP8, "Percy Jackson S03E06 DV HDR 2160p WEB H265-CAKES", "Scene WEB HDR+DV"},
		{DVP8, "Some Movie 2026 2160p AMZN WEB-DL DV HDR+ H.265-FLUX", "简写 HDR+"},
		// === P8：蓝光重编码（有/无 HDR、2160p/1080p、显式 P8/单层杜比） ===
		{DVP8, "The Italian Job 2003 2160p UHD BluRay x265 10bit DV DTS-HD MA 5.1-ADE", "【单层杜比】"},
		{DVP8, "Coyote vs Acme 2026 2160p UHD BluRay DoVi x265 10bit DTS-WiKi", ""},
		{DVP8, "Killers of The Flower Moon 2023 UHD BluRay 2160p x265 10bit DoVi mUHD-FRDS", ""},
		{DVP8, "Les amants du Pont-Neuf 1991 1080p UHD BluRay FLAC2.0 DoVi HDR10 x265-PTer", ""},
		{DVP8, "Weathering With You 2019 2160p UHD BluRay 10bit DoVi x265-beAst", "天气之子 /杜比p8"},
		{DVP8, "The Shadow's Edge 2025 2160p GER UHD BluRay x265 10bit DV-beAst", "【杜比单层】"},
		{DVP8, "Custom Movie 2026 2160p DV Profile 8.1 HEVC-Group", ""},
		{DVP8, "Avatar 2009 Hybrid 2160p UHD BluRay REMUX DV HDR10 HEVC-FraMeSToR", "Dolby Vision Profile 8.1"},
		// === P7：显式 P7/FEL/MEL/双层、非 Hybrid Remux、蓝光原盘 ===
		{DVP7, "The Italian Job 2003 UHD BluRay 2160p 10bit DoVi x265-beAst", "偷天换日/杜比p7双层"},
		{DVP7, "Joker 2019 Repack UHD BluRay 2160p 10bit DoVi TrueHD Atmos 7.1 x265-beAst", "小丑/杜比p7单层"},
		{DVP7, "2001 A Space Odyssey 1968 2160p UHD BluRay Remux HEVC DV-ADE", "【双层杜比】"},
		{DVP7, "For a Few Dollars More 1965 UHD BluRay 2160p REMUX DoVi HDR10 HEVC-UBits", ""},
		{DVP7, "The Italian Job 2003 2160p UHD BluRay Remux HEVC DV DTS-HD MA 5.1-ADE", ""},
		{DVP7, "Test BDREMUX 2026 2160p UHD BDREMUX HEVC DV-Group", ""},
		{DVP7, "The Lovers on the Bridge 1991 2160p USA UHD Blu-ray DoVi HDR10 HEVC-TMT", ""},
		{DVP7, "2001 A Space Odyssey 1968 2160p UHD Blu-ray HEVC DTS-HD MA 5.1-PTer", "HDR10，杜比视界"},
		{DVP7, "2001 A Space Odyssey 1968 2160p CC UHD Blu-ray DVHDR10+ HEVC-DiY@HDHome", "紧贴 DVHDR10+"},
		{DVP7, "Avatar 2009 Hybrid 2160p UHD BluRay REMUX DV HDR10 HEVC-CiNEPHiLES", "DV FEL 双层杜比"},
		{DVP7, "Custom Movie 2026 2160p DV dvhe.07.06 BL+EL+RPU-Group", ""},
		// === P5：纯流媒体无 HDR ===
		{DVP5, "Still A Family S01E27 2026 2160p TX WEB-DL H265 DV DDP5.1-ADWeb", "腾讯极光"},
		{DVP5, "Clandestine Mission S01E05 2026 2160p YK HQ WEB-DL H265 DV AAC-ADWeb", "优酷"},
		{DVP5, "River of No Return S01E15 2026 2160p iQIYI WEB-DL H265 DV DDP5.1-ADWeb", "爱奇艺"},
		{DVP5, "Spider-Man Far From Home 2019 2160p DSNP WEB-DL x265 DV DDP5.1-ADWeb", "WEB-DL写x265无HDR"},
		{DVP5, "Yellowjackets S04E02 DV 2160p WEB h265-ETHEL", "Scene WEB 无HDR"},
		{DVP5, "Cyberpunk Edgerunners S02 2026 1080p NF WEB-DL DV H265 DDP5.1-ADWeb", ""},
		{DVP5, "Custom Movie 2026 2160p DV P5 HEVC-Group", ""},
		{DVP5, "Custom Movie 2026 2160p DV dvhe.05.06-Group", ""},
		// === 灰区（属于 DOLBY 总集合但不盲猜分档） ===
		{DVGray, "A Clockwork Orange 1971 UHD BluRay 2160p DTS-HD MA 5.1 DV HEVC HYBRID REMUX-FraMeSToR", ""},
		{DVGray, "Avatar The Way of Water 2022 Hybrid 2160p UHD Blu-ray Remux DV HDR10 HEVC-CiNEPHiLES", ""},
		{DVGray, "Mystery Movie 2026 2160p DV HEVC-Unknown", "无来源且无显式Profile"},
		// === 防误判对抗用例 ===
		{DVP7, "Madame Web 2024 2160p UHD BluRay REMUX HEVC DV TrueHD 7.1 Atmos-FraMeSToR", "蜘蛛夫人"},
		{DVP7, "Madame Web 2024 2160p USA UHD Blu-ray DV HDR10 HEVC TrueHD 7.1 Atmos-MTeam", "蜘蛛夫人 原盘"},
		{DVP8, "Madame Web 2024 2160p UHD BluRay x265 10bit DV HDR TrueHD 7.1 Atmos-WiKi", "蜘蛛夫人"},
		{DVP5, "Madame Web 2024 2160p MA WEB-DL DDP 5.1 Atmos DV H.265-FLUX", "蜘蛛夫人"},
		{DVP8, "Braveheart 1995 2160p UHD BluRay x265 10bit DV HDR-WiKi", "主演: Mel Gibson 梅尔·吉布森 / 原盘特效字幕"},
		{DVP8, "Speed 1994 2160p UHD BluRay x265 DV-Test", "生死时速 双层巴士惊魂"},
		{DVP5, "Some Movie 2026 2160p DSNP WEB-DL x265 DV DDP5.1-ADWeb", "流媒体写x265无HDR"},
		{DVNone, "Persona 5 The Animation S01 1080p BluRay x265-Test", "女神异闻录5 P5 动画"},
		{DVNone, "Regular Movie 2026 2160p UHD BluRay REMUX HDR10 HEVC-FraMeSToR", "纯HDR10无DV"},
		{DVNone, "Regular Movie 2026 2160p WEB-DL HDR10+ H.265-FLUX", "纯HDR10+不含杜比视界"},
		{DVNone, "Regular Movie 2026 1080p DVDRip x265-WiKi", "非DV"},
	}

	for _, tc := range cases {
		got := ClassifyDVProfile(tc.title, tc.desc, domain.NegatedFeatures{})
		if got != tc.want {
			t.Errorf("ClassifyDVProfile(%q, %q) = %s, want %s", tc.title, tc.desc, got, tc.want)
		}
	}

	// 5,000+ 字符超长副标题 O(N) 线性时间校验（放宽至 200ms 兼容 -race 插桩与共享 CI 抖动，仍可严防指数回溯）
	longDesc := strings.Repeat("超长副标题演员表与剧情简介说明测试文本", 300)
	start := time.Now()
	if got := ClassifyDVProfile("Spider-Man Far from Home 2019 2160p UHD BluRay x265 10bit DV-HiDt", longDesc, domain.NegatedFeatures{}); got != DVP8 {
		t.Fatalf("超长副标题 DVP8 误判: got %s", got)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("超长副标题耗时过长（疑似回溯）: %v", elapsed)
	}

	// NegatedFeatures.NoDV 联防拦截
	if got := ClassifyDVProfile("Movie 2026 2160p AMZN WEB-DL DV HDR H265-FLUX", "", domain.NegatedFeatures{NoDV: true}); got != DVNone {
		t.Fatalf("NegatedFeatures.NoDV 应强制返回 DVNone, got %s", got)
	}
}

// =========================================================================
// 2. ReDoS AST 静态守卫 + 50ms 超时保护
// =========================================================================

func TestReDoSGuardRejectsDangerousPatterns(t *testing.T) {
	badPatterns := []string{
		`(a+)+`,
		`([a-zA-Z]+)*`,
		`(a|aa)+`,
		`.*.*.*.*a`,
		strings.Repeat("a", MaxRegexPatternLength+10), // 超过长度上限
	}
	for _, pat := range badPatterns {
		if !HasReDoSRisk(pat) {
			t.Errorf("高危 ReDoS 正则 %q 未被静态拦截", pat)
		}
		if _, err := CompileSafeRegex(pat); err == nil {
			t.Errorf("CompileSafeRegex 应拒绝高危正则 %q", pat)
		}
	}

	safePatterns := []string{
		`(?i)(?:WiKi|FRDS|ADWeb)`,
		`2160p.*HDR10\+`,
		`^S\d{1,2}E\d{1,4}$`,
	}
	for _, pat := range safePatterns {
		if HasReDoSRisk(pat) {
			t.Errorf("合法正则 %q 被误判高危", pat)
		}
		ok, err := MatchSafeRegex(pat, "Movie.2160p.HDR10+.x265-WiKi")
		if err != nil {
			t.Errorf("MatchSafeRegex(%q) 报错: %v", pat, err)
		}
		if pat == `(?i)(?:WiKi|FRDS|ADWeb)` && !ok {
			t.Errorf("合法正则 %q 应命中", pat)
		}
	}
}

// =========================================================================
// 3. L1 硬门槛 + L2 分档 + L3 权重打分 + EncodedPriority + UpgradeMinDelta + SimulatePK
// =========================================================================

func TestThreeLayerFilterEngineL1L2L3AndUpgrade(t *testing.T) {
	profile := domain.StructuredFilterProfile{
		Name:    "4K主力洗版",
		Enabled: true,
		L1: domain.L1HardGates{
			BlockedResolutions:  []string{"720p", "480p"},
			BlockedSources:      []string{"CAM", "TS"},
			BlockDVP5:           true,
			RequireChineseSub:   true,
			BlockHitAndRun:      true,
			BlockNoRepost:       true,
			MinSizeGBPerEpisode: 1.0,
			MaxSizeGBPerEpisode: 15.0,
			MinSeeders:          2,
		},
		L2Tiers: []domain.L2QualityTier{
			{Name: "Tier 0: 4K REMUX", Resolutions: []string{"2160p"}, Sources: []string{"REMUX"}},
			{Name: "Tier 1: 4K WEB/Encode", Resolutions: []string{"2160p"}, Sources: []string{"WEB-DL", "BluRay"}},
			{Name: "Tier 2: 1080p", Resolutions: []string{"1080p"}},
		},
		L3Weights: []domain.L3WeightRule{
			{ID: "dvp8", Label: "杜比视界 P8", Feature: "dvp8", Weight: 20},
			{ID: "effect", Label: "特效字幕", Feature: "effect_sub", Weight: 15},
			{ID: "free", Label: "免费促销", Feature: "freeleech", Weight: 10},
			{ID: "wiki", Label: "官组 WiKi", Feature: "team:WiKi", Weight: 25},
		},
		UpgradeMinDelta: 20,
	}

	eng := NewEngine([]domain.StructuredFilterProfile{profile})
	ctx := context.Background()

	// L1 拦截 1: DVP5 纯流媒体无 HDR
	decP5, err := eng.Evaluate(ctx, "4K主力洗版",
		&domain.ParsedMedia{ResourcePix: "2160p", ResourceType: "WEB-DL", SubtitleTags: []string{"中字"}},
		&domain.TorrentInfo{Title: "Movie 2026 2160p TX WEB-DL H265 DV DDP5.1-ADWeb", Size: 4 * 1024 * 1024 * 1024, Seeders: 10},
	)
	if err != nil || decP5.Passed || !strings.Contains(decP5.RejectReason, "DVP5") {
		t.Fatalf("BlockDVP5 未拦截纯流媒体 P5: err=%v dec=%+v", err, decP5)
	}

	// L1 拦截 2: NegatedFeatures.NoChineseSub 联动拦截「不含中字」
	decNoSub, _ := eng.Evaluate(ctx, "4K主力洗版",
		&domain.ParsedMedia{ResourcePix: "2160p", ResourceType: "WEB-DL", Negated: domain.NegatedFeatures{NoChineseSub: true}},
		&domain.TorrentInfo{Title: "Movie 2026 2160p NF WEB-DL HDR10-FLUX", Description: "无中字", Size: 4 * 1024 * 1024 * 1024, Seeders: 10},
	)
	if decNoSub.Passed {
		t.Fatalf("NegatedFeatures.NoChineseSub 应被 RequireChineseSub 拦截")
	}

	// L1 拦截 3: 内容变体护栏（默认拦截 Plus 衍生版，配置 AllowVariants 后放行）
	decVar, _ := eng.Evaluate(ctx, "4K主力洗版",
		&domain.ParsedMedia{ResourcePix: "2160p", ResourceType: "WEB-DL", SubtitleTags: []string{"中字"}, ContentVariant: "Plus"},
		&domain.TorrentInfo{Title: "Show S01E01 Plus 2026 2160p WEB-DL-ADWeb", Size: 4 * 1024 * 1024 * 1024, Seeders: 10},
	)
	if decVar.Passed {
		t.Fatalf("默认 L1 应拦截衍生变体 Plus")
	}

	// L1 单集等效体积（GB/集）防误杀整季合集：10 集总计 60GB -> 6 GB/集（落在 1~15 GB/集内，应放行！）
	decPack, _ := eng.Evaluate(ctx, "4K主力洗版",
		&domain.ParsedMedia{ResourcePix: "2160p", ResourceType: "WEB-DL", SubtitleTags: []string{"中字"}, TotalEpisode: 10},
		&domain.TorrentInfo{Title: "Show S01E01-E10 2026 2160p NF WEB-DL DV HDR H265-FLUX", Size: 60 * 1024 * 1024 * 1024, Seeders: 20},
	)
	if !decPack.Passed {
		t.Fatalf("整季 10 集 60GB (6GB/集) 不应被单集上限 15GB 误杀: %+v", decPack)
	}

	// L2 + L3 + FilterTrace + SimulatePK + EncodedPriority + ShouldUpgrade 闭环
	cTier1High := RankedCandidate{
		Parsed: &domain.ParsedMedia{
			ResourcePix: "2160p", ResourceType: "BluRay", ResourceTeam: "WiKi",
			SubtitleTags: []string{"中字", "特效字幕"},
		},
		Torrent: &domain.TorrentInfo{
			Title: "Dune 2024 2160p UHD BluRay x265 10bit DV HDR-WiKi", Description: "特效字幕",
			Size: 12 * 1024 * 1024 * 1024, Seeders: 50, DownloadVolumeFactor: 0,
		},
	}
	cTier1Low := RankedCandidate{
		Parsed: &domain.ParsedMedia{
			ResourcePix: "2160p", ResourceType: "WEB-DL", SubtitleTags: []string{"中字"},
		},
		Torrent: &domain.TorrentInfo{
			Title: "Dune 2024 2160p AMZN WEB-DL HDR10 H265-NTb",
			Size: 8 * 1024 * 1024 * 1024, Seeders: 30, DownloadVolumeFactor: 1,
		},
	}
	cTier0Remux := RankedCandidate{
		Parsed: &domain.ParsedMedia{
			ResourcePix: "2160p", ResourceType: "BluRay REMUX", SubtitleTags: []string{"中字"},
		},
		Torrent: &domain.TorrentInfo{
			Title: "Dune 2024 2160p UHD BluRay REMUX HEVC HDR10-FraMeSToR",
			Size: 14 * 1024 * 1024 * 1024, Seeders: 15, DownloadVolumeFactor: 1,
		},
	}

	ranked := SimulatePK(profile, []RankedCandidate{cTier1Low, cTier1High, cTier0Remux})
	// 排序必须严格：Tier 0 REMUX > Tier 1 高分 WiKi > Tier 1 低分 NTb
	if ranked[0].Decision.TierIndex != 0 || ranked[1].Decision.TierIndex != 1 || ranked[2].Decision.TierIndex != 1 {
		t.Fatalf("SimulatePK 分档排序错误: %+v", []int{ranked[0].Decision.TierIndex, ranked[1].Decision.TierIndex, ranked[2].Decision.TierIndex})
	}
	if ranked[1].Decision.L3Score != 70 { // 20(dvp8) + 15(effect) + 10(free) + 25(wiki)
		t.Fatalf("L3 打分偏差: got %d want 70 traces=%+v", ranked[1].Decision.L3Score, ranked[1].Decision.Traces)
	}
	if len(ranked[1].Decision.Traces) < 4 {
		t.Fatalf("FilterTrace 透明账单缺失: %+v", ranked[1].Decision.Traces)
	}

	// 洗版裁决：跨高档必洗版（Tier 0 > Tier 1 高分），同档分差 >= UpgradeMinDelta (70 - 0 >= 20) 才洗版
	if !domain.ShouldUpgrade(ranked[0].Decision, ranked[1].Decision.EncodedPriority, profile.UpgradeMinDelta) {
		t.Fatalf("跨高档 Tier 0 应无条件洗版 Tier 1")
	}
	if domain.ShouldUpgrade(ranked[1].Decision, ranked[0].Decision.EncodedPriority, profile.UpgradeMinDelta) {
		t.Fatalf("低档 Tier 1 不应反向覆盖高档 Tier 0")
	}
	if !domain.ShouldUpgrade(ranked[1].Decision, ranked[2].Decision.EncodedPriority, profile.UpgradeMinDelta) {
		t.Fatalf("同档分差 70 >= 20 应触发洗版")
	}
	if domain.ShouldUpgrade(ranked[1].Decision, ranked[1].Decision.EncodedPriority, profile.UpgradeMinDelta) {
		t.Fatalf("同档同分不应重复洗版")
	}
}

// =========================================================================
// 4. FilterMigrator：布尔表达式 (! > & > |) + 德摩根律 + 自动备份 + 幂等跳过
// =========================================================================

type memConfigStore struct {
	data map[string]any
}

func (m *memConfigStore) GetConfig(_ context.Context, key string) (any, bool, error) {
	v, ok := m.data[key]
	return v, ok, nil
}
func (m *memConfigStore) SetConfig(_ context.Context, key string, val any) error {
	m.data[key] = val
	return nil
}
func (m *memConfigStore) ListConfigs(_ context.Context) (map[string]any, error) {
	return m.data, nil
}

func TestFilterMigratorLosslessConversionAndBackup(t *testing.T) {
	freeFactor := 0.0
	store := &memConfigStore{
		data: map[string]any{
			ConfigKeyCustomFilterRules: []LegacyCustomRule{
				{
					ID:                   "MYGROUP",
					Name:                 "官组偏好",
					Include:              `WiKi|ADWeb`,
					Exclude:              `CAM|TC`,
					SizeRange:            "2-20",
					Seeders:              "5",
					DownloadVolumeFactor: &freeFactor,
				},
			},
			ConfigKeyUserFilterRuleGroups: []LegacyRuleGroup{
				{
					Name:       "主力电影4K",
					RuleString: "!DVP5 & !BLU & 4K & REMUX & CNSUB & MYGROUP > !DVP5 & !BLU & 4K & WEB-DL & CNSUB & MYGROUP",
				},
				{
					Name:       "德摩根律测试",
					RuleString: "!(720P | 480P) & 1080P & FREE",
				},
			},
		},
	}

	ctx := context.Background()
	rep, err := MigrateFromStore(ctx, store)
	if err != nil {
		t.Fatalf("MigrateFromStore 失败: %v", err)
	}
	if !rep.BackupSaved || rep.AlreadyMigrated || rep.MigratedCount != 2 {
		t.Fatalf("迁移报告异常: %+v", rep)
	}
	if _, ok := store.data[ConfigKeyLegacyFilterBackup]; !ok {
		t.Fatalf("未写入 LegacyFilterBackup 备份")
	}

	// 校验同名无损转换结果
	p0 := rep.Profiles[0]
	if p0.Name != "主力电影4K" || !p0.L1.BlockDVP5 || !p0.L1.RequireChineseSub || !p0.L1.RequireFreeleech || p0.L1.MinSeeders != 5 {
		t.Fatalf("主力电影4K 转换丢特征: %+v", p0)
	}
	p1 := rep.Profiles[1]
	if p1.Name != "德摩根律测试" || !p1.L1.RequireFreeleech || len(p1.L1.BlockedResolutions) < 2 {
		t.Fatalf("!(720P | 480P) 德摩根律未展开为 BlockedResolutions: %+v", p1.L1)
	}

	// 二次调用必须幂等跳过
	rep2, err := MigrateFromStore(ctx, store)
	if err != nil || !rep2.AlreadyMigrated {
		t.Fatalf("二次迁移未幂等跳过: err=%v rep=%+v", err, rep2)
	}
}

func TestEngineDefaultProfileFallback(t *testing.T) {
	ctx := context.Background()

	// 1. 零配置空引擎："" 与 "default" 均回落至 DefaultStructuredProfile，产出完整 FilterDecision + Traces
	emptyEng := NewEngine(nil)
	sampleParsed := &domain.ParsedMedia{
		ResourcePix:  "1080p",
		ResourceType: "WEB-DL",
		ResourceTeam: "LoliHouse",
		SubtitleTags: []string{"中字", "特效字幕"},
	}
	sampleTorrent := &domain.TorrentInfo{
		Title:                "[LoliHouse] 葬送的芙莉莲 / Sousou no Frieren - 01 [WebRip 1080p HEVC-10bit AAC][简繁日内封特效字幕]",
		Seeders:              42,
		DownloadVolumeFactor: 0,
	}
	for _, pname := range []string{"", "default", "DEFAULT"} {
		dec, err := emptyEng.Evaluate(ctx, pname, sampleParsed, sampleTorrent)
		if err != nil {
			t.Fatalf("Evaluate(%q) 零配置回落报错: %v", pname, err)
		}
		if !dec.Passed || dec.TierName == "" || dec.L3Score <= 0 || len(dec.Traces) == 0 {
			t.Fatalf("Evaluate(%q) 未产出完整账单: %+v", pname, dec)
		}
	}

	// CAM 枪版应被默认 L1 硬门槛拦截
	camDec, err := emptyEng.Evaluate(ctx, "", &domain.ParsedMedia{ResourceType: "CAM"}, &domain.TorrentInfo{Title: "Movie 2026 1080p CAM-GRP"})
	if err != nil || camDec.Passed {
		t.Fatalf("默认规则组应拦截 CAM 枪版: err=%v dec=%+v", err, camDec)
	}

	// 显式指定不存在的非空规则组名仍必须返回错误
	if _, err := emptyEng.Evaluate(ctx, "nonexistent_group", sampleParsed, sampleTorrent); err == nil {
		t.Fatalf("显式传入不存在规则组名应返回 error")
	}

	// 2. 已注册自定义规则组时，"" 优先回落至首个已启用的自定义规则组
	customEng := NewEngine([]domain.StructuredFilterProfile{
		{
			Name:    "A_禁用组",
			Enabled: false,
			L2Tiers: []domain.L2QualityTier{{Name: "DisabledTier"}},
		},
		{
			Name:    "B_启用组",
			Enabled: true,
			L2Tiers: []domain.L2QualityTier{{Name: "CustomActiveTier"}},
		},
	})
	decCustom, err := customEng.Evaluate(ctx, "", sampleParsed, sampleTorrent)
	if err != nil || !decCustom.Passed || decCustom.TierName != "CustomActiveTier" {
		t.Fatalf("应优先回落首个启用规则组 CustomActiveTier: err=%v dec=%+v", err, decCustom)
	}
}

func TestLiveSitesFilterLinkageAndFalsePositiveGuards(t *testing.T) {
	ctx := context.Background()
	eng := NewEngine([]domain.StructuredFilterProfile{
		{
			Name:    "实盘综合防误杀",
			Enabled: true,
			L1: domain.L1HardGates{
				BlockedSources: []string{"CAM", "TS"},
			},
			L2Tiers: []domain.L2QualityTier{
				{Name: "HDRVivid_EDR", Resolutions: []string{"2160p"}, Dynamic: []string{"HDRVivid", "EDR"}},
				{Name: "DV_P8", Resolutions: []string{"2160p"}, Dynamic: []string{"DVP8"}},
				{Name: "兜底", Resolutions: []string{"2160p", "1080p"}},
			},
			L3Weights: []domain.L3WeightRule{
				{ID: "fx", Label: "特效字幕", Feature: "effect_sub", Weight: 20},
				{ID: "atmos", Label: "全景声", Feature: "atmos", Weight: 10},
				{ID: "thd", Label: "TrueHD", Feature: "truehd", Weight: 10},
				{ID: "dtsx", Label: "DTS-HD/DTS:X", Feature: "dtshd", Weight: 10},
				{ID: "flac", Label: "FLAC", Feature: "flac", Weight: 10},
				{ID: "vivid", Label: "HDRVivid", Feature: "hdrvivid", Weight: 15},
				{ID: "edr", Label: "EDR", Feature: "edr", Weight: 12},
			},
		},
	})

	// 1. 日番 BS 录播 .ts 文件扩展名与 MPEG2-TS 封装流绝不可被 BlockedSources:["CAM","TS"] 误杀为枪版
	decTSExt, err := eng.Evaluate(ctx, "实盘综合防误杀",
		&domain.ParsedMedia{ResourcePix: "1080p", ResourceType: "HDTV"},
		&domain.TorrentInfo{Title: "[NHK BS11] Anime Episode 01 (1440x1080 MPEG2 AAC).ts", Seeders: 10},
	)
	if err != nil || !decTSExt.Passed {
		t.Fatalf(".ts 扩展名高清录播不应被枪版 TS 拦截: err=%v dec=%+v", err, decTSExt)
	}
	decMPEGTS, err := eng.Evaluate(ctx, "实盘综合防误杀",
		&domain.ParsedMedia{ResourcePix: "1080p"},
		&domain.TorrentInfo{Title: "Documentary.2026.1080i.MPEG2-TS.AAC-CHDTV", Seeders: 10},
	)
	if err != nil || !decMPEGTS.Passed {
		t.Fatalf("MPEG2-TS 不应被枪版 TS 拦截: err=%v dec=%+v", err, decMPEGTS)
	}
	// 真枪版 HDTS / TS.720p 必须继续被 L1 拦截
	decRealTS, err := eng.Evaluate(ctx, "实盘综合防误杀",
		&domain.ParsedMedia{ResourcePix: "1080p"},
		&domain.TorrentInfo{Title: "New.Movie.2026.1080p.TS.x264-CAMGRP", Seeders: 10},
	)
	if err != nil || decRealTS.Passed {
		t.Fatalf("真 Telesync 枪版应被 L1 BlockedSources 拦截: err=%v dec=%+v", err, decRealTS)
	}

	// 2. 副标题“视觉特效大片/特效镜头”不可误触发 L3 effect_sub 加分
	decVisualFX, err := eng.Evaluate(ctx, "实盘综合防误杀",
		&domain.ParsedMedia{ResourcePix: "2160p", DynamicRange: "HDRVivid", ResourceEffect: "HDRVivid"},
		&domain.TorrentInfo{
			Title:       "SciFi.2026.2160p.WEB-DL.H265.HDR.Vivid.DDPA5.1-HHWEB",
			Description: "好莱坞顶级视觉特效大片，震撼特效镜头，普通中字",
			Seeders:     20,
		},
	)
	if err != nil || !decVisualFX.Passed {
		t.Fatalf("HDR Vivid 应放行并命中 HDRVivid_EDR 档: err=%v dec=%+v", err, decVisualFX)
	}
	if decVisualFX.TierName != "HDRVivid_EDR" {
		t.Fatalf("期望命中 HDRVivid_EDR 档位，got=%s", decVisualFX.TierName)
	}
	// 应仅加 atmos(10) + vivid(15) = 25，绝不加 fx(20)
	if decVisualFX.L3Score != 25 {
		t.Fatalf("视觉特效大片不应触发 effect_sub 加分，期望 L3=25，got=%d traces=%+v", decVisualFX.L3Score, decVisualFX.Traces)
	}

	// 3. Dolby_Vision 下划线 + x265 + TrueHD7.1 + DTSX + FLACx2 + EDR 全链路打通
	decDVUnderscore, err := eng.Evaluate(ctx, "实盘综合防误杀",
		&domain.ParsedMedia{ResourcePix: "2160p", VideoEncode: "x265 10bit"},
		&domain.TorrentInfo{
			Title:       "Movie.2025.2160p.UHD.BluRay.x265.10bit.Dolby_Vision.HDR10.TrueHD7.1.FLACx2-WiKi",
			Description: "简繁特效字幕",
			Seeders:     20,
		},
	)
	if err != nil || !decDVUnderscore.Passed || decDVUnderscore.TierName != "DV_P8" {
		t.Fatalf("Dolby_Vision+HDR10+x265 应识别为 DVP8 并命中 DV_P8 档: err=%v dec=%+v", err, decDVUnderscore)
	}
	// fx(20) + thd(10) + flac(10) = 40
	if decDVUnderscore.L3Score != 40 {
		t.Fatalf("TrueHD7.1 + FLACx2 + 特效字幕 期望 L3=40，got=%d traces=%+v", decDVUnderscore.L3Score, decDVUnderscore.Traces)
	}

	decEDR, err := eng.Evaluate(ctx, "实盘综合防误杀",
		&domain.ParsedMedia{ResourcePix: "2160p", DynamicRange: "EDR"},
		&domain.TorrentInfo{
			Title:   "Show.2026.2160p.WEB-DL.H265.EDR.DTSX.7.1-HHWEB",
			Seeders: 15,
		},
	)
	if err != nil || !decEDR.Passed || decEDR.TierName != "HDRVivid_EDR" || decEDR.L3Score != 22 { // dtsx(10) + edr(12)
		t.Fatalf("EDR + DTSX 7.1 期望命中 HDRVivid_EDR 且 L3=22，got=%+v", decEDR)
	}
}

func TestResolveProfilePreventsSpecializedHijackAndSupportsDefault4KAlias(t *testing.T) {
	ctx := context.Background()
	eng := NewEngine([]domain.StructuredFilterProfile{
		{
			Name:      "动画",
			Enabled:   true,
			MediaType: "电视剧",
			L2Tiers: []domain.L2QualityTier{
				{Name: "1080p", Resolutions: []string{"1080p"}},
			},
		},
	})

	// 1. 未指定规则组（"" / "default"）不得被唯一的专类规则组 "动画" 劫持，应使用内置通用 4K 洗版默认组放行 2160p
	decBlank, err := eng.Evaluate(ctx, "", &domain.ParsedMedia{ResourcePix: "2160p", ResourceType: "WEB-DL"}, &domain.TorrentInfo{
		Title:   "Joy.of.Life.S02.2024.2160p.WEB-DL.H265-ADWeb",
		Seeders: 30,
	})
	if err != nil || !decBlank.Passed || !strings.Contains(decBlank.TierName, "4K") {
		t.Fatalf("空规则组不应被专类 '动画' 劫持拦截 2160p: err=%v dec=%+v", err, decBlank)
	}

	// 2. 显式指定 "默认 4K 洗版" 即使未入库也应回落至内置 4K 规则组并正确分档
	dec4K, err := eng.Evaluate(ctx, "默认 4K 洗版", &domain.ParsedMedia{ResourcePix: "2160p", ResourceType: "UHD BluRay", ResourceEffect: "DV"}, &domain.TorrentInfo{
		Title:   "Dune.Part.Two.2024.2160p.UHD.BluRay.x265.DV-WiKi",
		Seeders: 50,
	})
	if err != nil || !dec4K.Passed || dec4K.TierCount < 2 {
		t.Fatalf("'默认 4K 洗版' 应命中内置 L2 多档规则组: err=%v dec=%+v", err, dec4K)
	}

	// 3. 显式指定 "动画" 仍严格走专类规则组拦截 2160p
	decAnime, err := eng.Evaluate(ctx, "动画", &domain.ParsedMedia{ResourcePix: "2160p"}, &domain.TorrentInfo{
		Title: "Anime.2024.2160p.WEB-DL",
	})
	if err != nil || decAnime.Passed {
		t.Fatalf("显式指定 '动画' 规则组应按 1080p 限制拦截 2160p: err=%v dec=%+v", err, decAnime)
	}
}
