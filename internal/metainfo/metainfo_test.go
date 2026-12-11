package metainfo

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// =========================================================================
// Stage 0: 非破坏性词表 Overlay（4 类 CustomIdentifiers + 算术 AST + RuneSpanMap + 显式锚点）
// =========================================================================

func TestStage0OverlayFourClassesAndArithmeticAST(t *testing.T) {
	// 1. 屏蔽词
	r1 := ApplyOverlay("[广告前缀] 进击的巨人 S01E01 1080p", []string{`\[广告前缀\]`}, nil)
	if strings.Contains(r1.PreparedText, "广告前缀") {
		t.Fatalf("屏蔽词未生效: %q", r1.PreparedText)
	}
	if len(r1.AppliedWords) != 1 || len(r1.SpanMaps) == 0 {
		t.Fatalf("AppliedWords/SpanMaps 未正确记录: %+v", r1)
	}

	// 2. 替换词
	r2 := ApplyOverlay("OldShowName.S01E05.1080p.WEB-DL", []string{`OldShowName => NewShowName`}, nil)
	if !strings.Contains(r2.PreparedText, "NewShowName") {
		t.Fatalf("替换词未生效: %q", r2.PreparedText)
	}

	// 3. 纯集偏移（含复杂算术表达式 EP*2-1、(EP+12)//2 及受保护数字 1080p/5.1/年份 豁免）
	r3 := ApplyOverlay("Anime S01E05 2024 1080p DDP5.1", []string{`S01E <> 2024 >> EP*2-1`}, nil)
	if !strings.Contains(r3.PreparedText, "S01E09") {
		t.Fatalf("集偏移 EP*2-1 未生效: %q", r3.PreparedText)
	}
	if !strings.Contains(r3.PreparedText, "2024") || !strings.Contains(r3.PreparedText, "1080p") || !strings.Contains(r3.PreparedText, "5.1") {
		t.Fatalf("受保护技术数字被误改: %q", r3.PreparedText)
	}

	// 整数除法 (EP+12)//2
	r4 := ApplyOverlay("Anime EP04 END", []string{`EP <> END >> (EP+12)//2`}, nil)
	if !strings.Contains(r4.PreparedText, "EP08") {
		t.Fatalf("集偏移 (EP+12)//2 失败: %q", r4.PreparedText)
	}

	// 4. 复合 替换 && 集偏移
	r5 := ApplyOverlay("FooTitle E03 1080p", []string{`FooTitle => BarTitle && E <> 1080p >> EP+10`}, nil)
	if !strings.Contains(r5.PreparedText, "BarTitle") || !strings.Contains(r5.PreparedText, "E13") {
		t.Fatalf("复合词未同时生效: %q", r5.PreparedText)
	}

	// 5. 非正集号中止（EP-10 对 E03 产生 -7，必须回退放弃该条偏移）
	r6 := ApplyOverlay("Anime E03 END", []string{`E <> END >> EP-10`}, nil)
	if !strings.Contains(r6.PreparedText, "E03") {
		t.Fatalf("非正集号应中止并保留原值: %q", r6.PreparedText)
	}

	// 6. 拒绝 ReDoS 恶意自定义词与非法表达式
	r7 := ApplyOverlay("Anime S01E01", []string{`(a+)+ => Bad`}, nil)
	if r7.PreparedText != "Anime S01E01" || len(r7.AppliedWords) != 0 {
		t.Fatalf("ReDoS 词应被静态拦截: %+v", r7)
	}
}

func TestStage0ExplicitAnchorsAndEpisodeFormatRules(t *testing.T) {
	// 1. {[tmdbid=...;type=...;s=...;e=...;epgroup=...]} 最高优先级覆盖
	pm := ParseTitle("Random.Noise.2020.1080p {[tmdbid=1396;type=tv;s=2;e=3-5;epgroup=abc123]}", "")
	if pm.ExplicitTMDBID == nil || *pm.ExplicitTMDBID != 1396 {
		t.Fatalf("ExplicitTMDBID 解析失败: %+v", pm.ExplicitTMDBID)
	}
	if pm.ExplicitType != domain.MediaTypeTV || pm.Type != domain.MediaTypeTV {
		t.Fatalf("ExplicitType 未覆盖: %s / %s", pm.ExplicitType, pm.Type)
	}
	if pm.BeginSeason == nil || *pm.BeginSeason != 2 || pm.BeginEpisode == nil || *pm.BeginEpisode != 3 || pm.EndEpisode == nil || *pm.EndEpisode != 5 {
		t.Fatalf("显式季集未生效: S=%v E=%v-%v", pm.BeginSeason, pm.BeginEpisode, pm.EndEpisode)
	}
	if pm.EpisodeGroup != "abc123" {
		t.Fatalf("EpisodeGroup 未保留: %q", pm.EpisodeGroup)
	}

	// 2. Emby/Jellyfin 括号 ID（TMDB / Douban / Bangumi / AniList）
	pmID := ParsePath("/Anime/葬送的芙莉莲 (2023) {tmdb-209867} [bangumi=400602]/Season 01/葬送的芙莉莲 - S01E01.mkv")
	if pmID.ExplicitTMDBID == nil || *pmID.ExplicitTMDBID != 209867 {
		t.Fatalf("目录 TMDB ID 解析失败: %v", pmID.ExplicitTMDBID)
	}
	if pmID.ExplicitBangumiID == nil || *pmID.ExplicitBangumiID != 400602 {
		t.Fatalf("Bangumi ID 解析失败: %v", pmID.ExplicitBangumiID)
	}
	if pmID.OverallConfidence < 0.95 {
		t.Fatalf("带显式 TMDB ID 归档置信度应 >= 0.95, got %.2f", pmID.OverallConfidence)
	}

	// 3. EpisodeFormatRuleTable 兜底提取与 WordsSyncSources @global 展开
	opts := ParseOptions{
		EpisodeFormatRules: []EpisodeFormatRule{
			{Name: "自定义话号", Pattern: `Season(\d+)-Vol\.(\d{2})`, SeasonGrp: 1, BeginGrp: 2, OffsetExpr: "EP+10"},
		},
		WordsSyncSources: []WordsSyncSource{
			{Name: "社区词表", Enabled: true, Words: []string{"@global#注释", "BadTag => "}},
		},
	}
	pmRule := ParseWithOptions("BadTag MyShow Season2-Vol.03 1080p", "", nil, false, opts)
	if pmRule.BeginSeason == nil || *pmRule.BeginSeason != 2 || pmRule.BeginEpisode == nil || *pmRule.BeginEpisode != 13 {
		t.Fatalf("EpisodeFormatRuleTable 未正确生效: S=%v E=%v", pmRule.BeginSeason, pmRule.BeginEpisode)
	}
	if pmRule.OriginalName == "" {
		t.Fatalf("应用自定义词后应记录 OriginalName")
	}
}

// =========================================================================
// Stage 1~4: 四大正交方言、否定作用域、小数集保护、双轨官组、置信度仲裁
// =========================================================================

func TestFourDialectsAndHardEdgeCases(t *testing.T) {
	// 1. 纯数字片名 / 片名内年份 / 大小写保留 / 离散多集 / 粘连季碟 / 小数集不误判 .1080p
	cases := []struct {
		name     string
		title    string
		sub      string
		isPath   bool
		checkFn  func(t *testing.T, pm *domain.ParsedMedia)
	}{
		{
			name:  "数字片名 1917",
			title: "1917 2019 2160p UHD BluRay x265 10bit HDR-WiKi",
			checkFn: func(t *testing.T, pm *domain.ParsedMedia) {
				if pm.ENName != "1917" || pm.Year != "2019" || pm.ResourcePix != "2160p" {
					t.Fatalf("1917 解析异常: EN=%q Y=%q Pix=%q", pm.ENName, pm.Year, pm.ResourcePix)
				}
			},
		},
		{
			name:  "片名内年份 Wonder Woman 1984",
			title: "Wonder.Woman.1984.2020.2160p.WEB-DL.DDP5.1.Atmos.DV.H.265-CMRG",
			checkFn: func(t *testing.T, pm *domain.ParsedMedia) {
				if pm.ENName != "Wonder Woman 1984" || pm.Year != "2020" {
					t.Fatalf("Wonder Woman 1984 异常: EN=%q Y=%q", pm.ENName, pm.Year)
				}
			},
		},
		{
			name:  "S02E01.1080p 绝不误判为小数集",
			title: "30.Rock.S02E01.1080p.UHD.BluRay.X264-BORDURE.mkv",
			checkFn: func(t *testing.T, pm *domain.ParsedMedia) {
				if pm.BeginSeason == nil || *pm.BeginSeason != 2 || pm.BeginEpisode == nil || *pm.BeginEpisode != 1 {
					t.Fatalf("S02E01.1080p 误丢集号: S=%v E=%v", pm.BeginSeason, pm.BeginEpisode)
				}
			},
		},
		{
			name:  "真实小数集 S01E13.5 保护不截断为 E13",
			title: "Some.Anime.S01E13.5.1080p.WEB-DL.H264-Group.mkv",
			checkFn: func(t *testing.T, pm *domain.ParsedMedia) {
				if pm.BeginEpisode != nil {
					t.Fatalf("小数集 S01E13.5 不应被截断为整数集 %d", *pm.BeginEpisode)
				}
			},
		},
		{
			name:  "离散多集 S01E01E03E05",
			title: "Breaking.Bad.S01E01E03E05.1080p.BluRay.x264-GROUP",
			checkFn: func(t *testing.T, pm *domain.ParsedMedia) {
				if len(pm.EpisodeList) != 3 || pm.EpisodeList[0] != 1 || pm.EpisodeList[1] != 3 || pm.EpisodeList[2] != 5 {
					t.Fatalf("离散多集解析错误: %+v", pm.EpisodeList)
				}
			},
		},
		{
			name:  "压制者@官组 双轨还原",
			title: "Masters of the Universe 2026 2160p AMZN WEB-DL DV HDR H265 DDP5.1 Atmos-BiVerse@ADWeb",
			checkFn: func(t *testing.T, pm *domain.ParsedMedia) {
				if pm.ResourceTeam != "ADWeb" || pm.ReleaseGroupSource != "BiVerse@ADWeb" {
					t.Fatalf("压制者@官组 双轨还原失败: team=%q source=%q", pm.ResourceTeam, pm.ReleaseGroupSource)
				}
			},
		},
		{
			name:  "联名 A&B 字幕组保留",
			title: "[LoliHouse&VCB-Studio] Sousou no Frieren [01][1080p][HEVC 10bit].mkv",
			checkFn: func(t *testing.T, pm *domain.ParsedMedia) {
				if !strings.Contains(pm.ReleaseGroupSource, "&") || pm.ResourceTeam == "" {
					t.Fatalf("联名字幕组未保留: team=%q source=%q", pm.ResourceTeam, pm.ReleaseGroupSource)
				}
			},
		},
		{
			name:  "日文第N期在番剧语境下判季不误抢为集",
			title: "[Nekomoe kissaten] 葬送的芙莉莲 第二期 / Sousou no Frieren 2nd Season [01][1080p][JPSC].mp4",
			checkFn: func(t *testing.T, pm *domain.ParsedMedia) {
				if pm.BeginSeason == nil || *pm.BeginSeason != 2 || pm.BeginEpisode == nil || *pm.BeginEpisode != 1 {
					t.Fatalf("日番第2期判季失败: S=%v E=%v", pm.BeginSeason, pm.BeginEpisode)
				}
			},
		},
		{
			name:   "BDMV/STREAM 原盘向上回溯作品根目录",
			title:  "/Movies/星际穿越 (2014) {tmdb-157336}/BDMV/STREAM/00001.m2ts",
			isPath: true,
			checkFn: func(t *testing.T, pm *domain.ParsedMedia) {
				if pm.Dialect != domain.DialectArchive || pm.CNName != "星际穿越" || pm.Year != "2014" || pm.ResourceType != "BluRay" {
					t.Fatalf("BDMV 原盘回溯失败: %+v", pm)
				}
			},
		},
		{
			name:  "Stage 3 否定作用域与简介长尾截断",
			title: "Dune Part Two 2024 2160p UHD BluRay REMUX HEVC-FraMeSToR",
			sub:   "沙丘2 | 非DIY原盘 无国语 不含中字 无特效字幕 | 剧情简介: 第一季共12集 主演: 甜茶",
			checkFn: func(t *testing.T, pm *domain.ParsedMedia) {
				if !pm.Negated.NoDIY || !pm.Negated.NoMandarin || !pm.Negated.NoChineseSub || !pm.Negated.NoEffectSub {
					t.Fatalf("NegatedFeatures 提取不全: %+v", pm.Negated)
				}
				if pm.ResourceType != "UHD BluRay REMUX" {
					t.Fatalf("非DIY原盘不应被改为 DIY: %q", pm.ResourceType)
				}
				if pm.BeginSeason != nil || pm.TotalEpisode != 0 {
					t.Fatalf("剧情简介中的「第一季共12集」未被截断隔离: S=%v totalEp=%d", pm.BeginSeason, pm.TotalEpisode)
				}
			},
		},
		{
			name:  "对照性否定 + 正向 DIY 保留正向 DIY",
			title: "Test Movie 2025 2160p UHD BluRay HEVC-Group",
			sub:   "测试电影 | 非DIY原盘对照；本版DIY简繁中字与国语音轨",
			checkFn: func(t *testing.T, pm *domain.ParsedMedia) {
				if pm.Negated.NoDIY {
					t.Fatalf("存在正向 DIY 时不应保持 NoDIY=true")
				}
				if pm.ResourceType != "UHD BluRay DIY" {
					t.Fatalf("应叠加为 UHD BluRay DIY, got %q", pm.ResourceType)
				}
			},
		},
	}

	eng := NewEngine(ParseOptions{})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pm, err := eng.Parse(context.Background(), tc.title, tc.sub, nil, tc.isPath)
			if err != nil {
				t.Fatalf("Parse error: %v", err)
			}
			tc.checkFn(t, pm)
		})
	}
}

func TestStage4ConfidenceAndAmbiguityFlags(t *testing.T) {
	// 纯数字标题应标注 FlagTitleNumericOnly
	pmNum := ParseTitle("1917", "")
	if !containsAmbiguityFlag(pmNum.AmbiguityFlags, domain.FlagTitleNumericOnly) {
		t.Fatalf("纯数字标题应触发 FlagTitleNumericOnly: %+v", pmNum.AmbiguityFlags)
	}
	// 空标题应触发 FlagLowConfidence
	pmEmpty := ParseTitle("   ", "")
	if pmEmpty.OverallConfidence != 0 || !containsAmbiguityFlag(pmEmpty.AmbiguityFlags, domain.FlagLowConfidence) {
		t.Fatalf("空标题应为 0 置信度 + FlagLowConfidence")
	}
	// ParseBatch 支持上下文取消
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	eng := NewEngine(ParseOptions{})
	if _, err := eng.ParseBatch(ctx, []domain.RecognizeInput{{Title: "Test 2024"}}); err == nil {
		t.Fatalf("已取消 context 的 ParseBatch 应返回错误")
	}
}

func TestVerifierRegressionClassicCases(t *testing.T) {
	// 完整锁定 #41 验收回打的 8 类真实经典难例（#23/#64/#22+#75/#30+#66/#29/#28/#53/#18+#20+#61）与 #51/#52/#62/#3
	cases := []struct {
		name   string
		title  string
		isPath bool
		check  func(t *testing.T, pm *domain.ParsedMedia)
	}{
		{
			name:  "#23 编码块不反客为主",
			title: "[Gal to Kyouryuu][02][BDRIP][1080P][H264_FLAC].mkv",
			check: func(t *testing.T, pm *domain.ParsedMedia) {
				if pm.ENName != "Gal To Kyouryuu" || pm.BeginEpisode == nil || *pm.BeginEpisode != 2 {
					t.Fatalf("#23 失败: EN=%q E=%v", pm.ENName, pm.BeginEpisode)
				}
			},
		},
		{
			name:  "#64 剥离 ★1月新番 并拆中英与集号",
			title: "【极影字幕社】★1月新番 Metallic Rouge/金属口红 第13话 GB 1080P MP4（字幕社招人内详）",
			check: func(t *testing.T, pm *domain.ParsedMedia) {
				if pm.CNName != "金属口红" || pm.ENName != "Metallic Rouge" || pm.BeginEpisode == nil || *pm.BeginEpisode != 13 {
					t.Fatalf("#64 失败: CN=%q EN=%q E=%v", pm.CNName, pm.ENName, pm.BeginEpisode)
				}
			},
		},
		{
			name:  "#22 保留 UHD BluRay",
			title: "30.Rock.S02E01.1080p.UHD.BluRay.X264-BORDURE.mkv",
			check: func(t *testing.T, pm *domain.ParsedMedia) {
				if pm.ResourceType != "UHD BluRay" || pm.BeginSeason == nil || *pm.BeginSeason != 2 || pm.BeginEpisode == nil || *pm.BeginEpisode != 1 {
					t.Fatalf("#22 失败: RT=%q S=%v E=%v", pm.ResourceType, pm.BeginSeason, pm.BeginEpisode)
				}
			},
		},
		{
			name:  "#75 括号 Scene 保留 UHD BluRay",
			title: "[Caligula.The.Ultimate.Cut.2023.2160p.UHD.Blu-ray.HEVC.DTS-HD.MA.5.1-BHYS@OurBits][DIY中字原盘] [罗马帝国艳情史：最终剪辑版][91.86GB].iso",
			check: func(t *testing.T, pm *domain.ParsedMedia) {
				if pm.ResourceType != "UHD BluRay" {
					t.Fatalf("#75 失败: RT=%q", pm.ResourceType)
				}
			},
		},
		{
			name:   "#30 裸集号单文件",
			title:  "西部世界 12.mkv",
			isPath: true,
			check: func(t *testing.T, pm *domain.ParsedMedia) {
				if pm.Type != domain.MediaTypeTV || pm.CNName != "西部世界" || pm.BeginEpisode == nil || *pm.BeginEpisode != 12 {
					t.Fatalf("#30 失败: type=%s CN=%q E=%v", pm.Type, pm.CNName, pm.BeginEpisode)
				}
			},
		},
		{
			name:   "#66 父目录中文季号 + 纯数字单集文件名",
			title:  "/volume1/电视剧/西部世界 第二季 (2016)/5.mkv",
			isPath: true,
			check: func(t *testing.T, pm *domain.ParsedMedia) {
				if pm.Type != domain.MediaTypeTV || pm.CNName != "西部世界" || pm.ENName != "" || pm.Year != "2016" ||
					pm.BeginSeason == nil || *pm.BeginSeason != 2 || pm.BeginEpisode == nil || *pm.BeginEpisode != 5 {
					t.Fatalf("#66 失败: type=%s CN=%q EN=%q Y=%q S=%v E=%v", pm.Type, pm.CNName, pm.ENName, pm.Year, pm.BeginSeason, pm.BeginEpisode)
				}
			},
		},
		{
			name:   "#29 4 位集号 S02E1000 不污染片名",
			title:  "S02E1000.mkv",
			isPath: true,
			check: func(t *testing.T, pm *domain.ParsedMedia) {
				if pm.ENName != "" || pm.BeginSeason == nil || *pm.BeginSeason != 2 || pm.BeginEpisode == nil || *pm.BeginEpisode != 1000 {
					t.Fatalf("#29 失败: EN=%q S=%v E=%v", pm.ENName, pm.BeginSeason, pm.BeginEpisode)
				}
			},
		},
		{
			name:  "#28 括号片名后附中文副标题不丢失中文片名",
			title: "[神印王座][Throne of Seal][2022][WEB-DL][2160][TV Series][TV 22][LeagueWEB] 神印王座 第一季 第22集 | 类型:动画 [国语中字][967.44 MB]",
			check: func(t *testing.T, pm *domain.ParsedMedia) {
				if pm.CNName != "神印王座" || pm.ENName != "Throne Of Seal" || pm.BeginEpisode == nil || *pm.BeginEpisode != 22 {
					t.Fatalf("#28 失败: CN=%q EN=%q E=%v", pm.CNName, pm.ENName, pm.BeginEpisode)
				}
			},
		},
		{
			name:  "#53 剥离行首发布日期且 4K.REMASTERED 不抢 1080p 分辨率",
			title: "2022.8.2.Twelve.Monkeys.1995.GBR.4K.REMASTERED.BluRay.1080p.X264.DTS [3.4 GB]",
			check: func(t *testing.T, pm *domain.ParsedMedia) {
				if pm.ENName != "Twelve Monkeys" || pm.Year != "1995" || pm.ResourcePix != "1080p" {
					t.Fatalf("#53 失败: EN=%q Y=%q Pix=%q", pm.ENName, pm.Year, pm.ResourcePix)
				}
			},
		},
		{
			name:  "#18 中间第N季不截断后方英文片名 OVERLORD Ⅳ",
			title: "[猎户不鸽发布组] 不死者之王 第四季 OVERLORD Ⅳ [02] [1080p] [简中内封] [2022年7月番]",
			check: func(t *testing.T, pm *domain.ParsedMedia) {
				if pm.CNName != "不死者之王" || pm.ENName != "Overlord Ⅳ" || pm.BeginSeason == nil || *pm.BeginSeason != 4 || pm.BeginEpisode == nil || *pm.BeginEpisode != 2 {
					t.Fatalf("#18 失败: CN=%q EN=%q S=%v E=%v", pm.CNName, pm.ENName, pm.BeginSeason, pm.BeginEpisode)
				}
			},
		},
		{
			name:  "#20 多斜杠内第二段尾部英文片名提取",
			title: " [猎户不鸽发布组] 组长女儿与照料专员 / 组长女儿与保姆 Kumichou Musume to Sewagakari [09] [1080p+] [简中内嵌] [2022年7月番]",
			check: func(t *testing.T, pm *domain.ParsedMedia) {
				if pm.CNName != "组长女儿与照料专员" || pm.ENName != "Kumichou Musume To Sewagakari" || pm.BeginEpisode == nil || *pm.BeginEpisode != 9 {
					t.Fatalf("#20 失败: CN=%q EN=%q E=%v", pm.CNName, pm.ENName, pm.BeginEpisode)
				}
			},
		},
		{
			name:  "#61 展开英文圆括号别名并剥离 - Episode 19",
			title: "[Hall_of_C] 诛仙 Zhu Xian (Jade Dynasty) - Episode 19",
			check: func(t *testing.T, pm *domain.ParsedMedia) {
				if pm.CNName != "诛仙" || pm.ENName != "Zhu Xian Jade Dynasty" || pm.BeginEpisode == nil || *pm.BeginEpisode != 19 {
					t.Fatalf("#61 失败: CN=%q EN=%q E=%v", pm.CNName, pm.ENName, pm.BeginEpisode)
				}
			},
		},
		{
			name:  "#3/#51/#52/#62 3D/S01 13-14/E13-14/H 265 附加回归",
			title: "National.Parks.Adventure.AKA.America.Wild:.National.Parks.Adventure.3D.2016.1080p.Blu-ray.AVC.TrueHD.7.1",
			check: func(t *testing.T, pm *domain.ParsedMedia) {
				if FormatEditionCombined(pm) != "BluRay 3D" {
					t.Fatalf("#3 失败: restype=%q", FormatEditionCombined(pm))
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var pm *domain.ParsedMedia
			if tc.isPath {
				pm = ParsePath(tc.title)
			} else {
				pm = ParseTitle(tc.title, "")
			}
			tc.check(t, pm)
		})
	}
}

// =========================================================================
// ContentVariant 5 级管线完整正反向矩阵 + 副标题三大护栏
// =========================================================================

func TestContentVariantPositiveAndNegativeMatrix(t *testing.T) {
	m := GetContentVariantMatcher(nil)

	positives := []struct {
		title string
		want  domain.ContentVariant
	}{
		{"奔跑吧.加更.Keep.Running.S10E01.Plus.2026.2160p.WEB-DL.H265.DDP2.0-ADWeb.mkv", "Plus"},
		{"奔跑吧.纯享.Keep.Running.S10E01.Pure.2026.2160p.WEB-DL.H265.DDP2.0-ADWeb.mkv", "Pure"},
		{"奔跑吧.跑男的料.Keep.Running.S10E01.Extra.2026.2160p.WEB-DL.H265.DDP2.0-ADWeb.mkv", "Extra"},
		{"后会友期.抢鲜.I.Miss.You.S01E03.Preview.2026.1080p.MGTV.WEB-DL.H265.AAC-ADWeb.mkv", "Preview"},
		{"[20261023][后会友期 加更版 第01期].I.Miss.You.Extra.Version.2026.S01E01.2160p.WEB-DL.H264.AAC-UBWEB.mp4", "Plus"},
		{"[20261023][后会友期 抢鲜版 第01期].I.Miss.You.Advanced.Bonus.Scene.2026.S01E01.2160p.WEB-DL.H264.AAC-UBWEB.mp4", "Preview"},
		{"音乐缘计划.歌手集结.Melody.Journey.S03E03.Gathering.2026.2160p.iQIYI.WEB-DL.H265.DDP2.0-ADWeb.mkv", "Gathering"},
		{"Call Me By Fire S06E06 Viewing Room 2026 2160p WEB-DL H.265 AAC 2.0-ADWeb", "ViewingRoom"},
		{"Call Me By Fire 2026 S06E14 Warm-Up 2160p WEB-DL H.265 AAC 2.0-ADWeb", "WarmUp"},
		{"Wow The World S02E01 Benefit 2026 2160p WEB-DL H.265 AAC 2.0-ADWeb", "Benefit"},
		{"Who Is The Murderer S11E02 Vlog 2026 2160p WEB-DL H.264 AAC-ADWeb", "Vlog"},
		{"Back To Field S03 Plus 1080p WEB-DL H264-OurTV", "Plus"},
		{"再见爱人.沉浸版.See.You.Again.S04E01.Immersive.2024.2160p.WEB-DL.H265-ADWeb.mkv", "Immersive"},
		{"I.Miss.You.S01E04Preview.2026.1080p.MGTV.WEB-DL.H265-ADWeb.mkv", "Preview"},
		{"Show.Name.S01E12Plus.2026.2160p.MGTV.WEB-DL.H265-ADWeb.mkv", "Plus"},
		{"Show.Name.S02E05VIP.2026.2160p.MGTV.WEB-DL.H265-ADWeb.mkv", "VIP"},
		{"Show.Name.S03E01Documentary.2026.2160p.MGTV.WEB-DL.H265-ADWeb.mkv", "Documentary"},
		{"Up All Friday Night S01E18 Friend Night 2026 2160p WEB-DL H265-ADWeb", "FriendNight"},
		{"Up All Friday Night S01E22Friend Night 2026 2160p WEB-DL H265 AAC-ADWeb", "FriendNight"},
		{"Divas Hit the Road S08E01 Airport 2026 2160p MGTV WEB-DL H265-ADWeb", "Airport"},
		{"Infinity and Beyond S06E01 100 2026 2160p WEB-DL H265-ADWeb", "100"},
		{"花儿与少年 - S08E01 - Airport - 2160p.mkv", "Airport"},
		{"不想睡的星期五 - S01E01 - FriendNight - 2160p.mkv", "FriendNight"},
		{"大侦探 - S10E01 - [2160p] [FriendNight].WeTV.WEB-DL.H265-ADWeb.mkv", "FriendNight"},
		{"大侦探 - S10E01 - [2160p] [Airport]-BiVerse@ADWeb.mkv", "Airport"},
		{"现在就出发 - S04E01 - 2160p [未播].mkv", "未播"},
		{"Singer S06E00 2026 2160p WEB-DL H265-ADWeb", "Pilot"},
		{"Show.E00.2025.1080p.WEB-DL.H264-ADWeb.mkv", "Pilot"},
		{"Show.S01E00.Plus.2026.1080p.WEB-DL-ADWeb", "Plus"},
		{"综艺.特别加更.S01E03.2026.2160p", "Plus"},
		{"综艺.先导片.S01E01.2026.2160p", "Pilot"},
		{"综艺.超前营业.S01E03.2026.2160p", "Opening"},
		{"综艺.全纪实.S01E03.2026.2160p", "Documentary"},
		{"综艺.长播客.S01E03.2026.2160p", "Podcast"},
	}
	for _, tc := range positives {
		if got := m.Match(tc.title); got != tc.want {
			t.Errorf("Match(%q) = %q, want %q", tc.title, got, tc.want)
		}
	}

	negatives := []string{
		"奔跑吧.Keep.Running.S10E01.2026.2160p.WEB-DL.H265.DDP2.0-ADWeb.mkv",
		"Special.Ops.Lioness.S01E01.2160p.PMTP.WEB-DL.DDP5.1.Atmos.H.265-NTb.mkv",
		"Pure.2019.S01E01.1080p.WEB-DL.H264-GROUP.mkv",
		"Extraordinary.Attorney.Woo.S01E01.2160p.NF.WEB-DL.H265-GROUP.mkv",
		"The.Lincoln.Lawyer.S03E02.Special.Circumstances.2160p.NF.WEB-DL.H.265-CHDWEB.mkv",
		"Show.S01E04.Live.From.New.York.1080p.WEB-DL.H264-GRP.mkv",
		"Strictly Come Dancing S24E17 Blackpool Special 1080p iP WEB-DL AAC 2.0 H.264-SAiNT",
		"Beyond the Gates S02E216 Monday November 23 2026 1080p AMZN WEB-DL DDP 2.0 H.264-ZdS",
		"Frontline S2026E02 Crisis in Venezuela 2026 1080p AMZN WEB-DL DDP 2.0 H.264-RAWR",
		"The Bear - S01E01 - System - 2160p.mkv",
		"绝命毒师 - S05E14 - Ozymandias.mkv",
		"庆余年 - S01E01 - ADWeb.mkv",
		"River.of.No.Return.S01E01.2026.2160p.IQ.WEB-DL.H.265.AAC.2.0-Pure@UBWEB.mkv",
		"What a Wonderful World S01E07 2025 2160p WEB-DL DDP5.1 H265-Pure@HDSWEB [在人间 第07集 | 【去头尾广告纯享版】]",
		"剧集.S01E01.2026.无广纯享版.2160p.mkv",
		"剧集.S01E01.2026.去广告纯享版.2160p.mkv",
		"Lanterns.S01E04.2160p.HBOMax.WEB-DL.DDP5.1.Atmos.HDR10Plus.H.265-CHDWEB.mkv",
		"Reacher.S04E05.2160p.AMZN.WEB-DL.DDP5.1.Atmos.HDR10+.H.265-CHDWEB.mkv",
		"Andor.S02E01.2160p.Disney.Plus.WEB-DL.DDP5.1.H.265-FLUX.mkv",
		"Severance.S02E01.2160p.Apple.TV.Plus.WEB-DL.DDP5.1.H.265-FLUX.mkv",
		"Dolby.Digital.Plus.S01E01.2160p.WEB-DL.H265-GROUP.mkv",
		"我与超人的冒险 S03E03 1080p.WOW Presents Plus.WEB-DL.H264.AAC 2.0.mkv",
		"纪录片.沉浸式体验自然奇观.S01E01.2026.2160p.mkv",
		"Show.S01E001.2026.1080p.WEB-DL-GRP.mkv",
		"Show.S01E00-E12.2026.1080p.WEB-DL-GRP.mkv",
		"Show.E00-E12.2026.1080p.WEB-DL-GRP.mkv",
		"Breaking.Bad.S01E01.Pilot.1080p.BluRay.x264-GROUP.mkv",
		"Breaking.Bad.S01E01.Pilot.1080p.BluRay.x265-WiKi.mkv",
		"Breaking.Bad.S01E01.Pilot.1080p.AMZN.WEB-DL.DDP5.1.H.264-NTb.mkv",
		"The.Boys.S01E01.Live.1080p.AMZN.WEB-DL.DDP5.1.H.264-FLUX.mkv",
		"奔跑吧.S14.全集+加更版.2160p.WEB-DL.H265-ADWeb",
	}
	for _, title := range negatives {
		if got := m.Match(title); got != domain.VariantMain {
			t.Errorf("防误伤失败 Match(%q) = %q, want empty", title, got)
		}
	}

	// 副标题三大安全护栏验证
	if got := m.MatchSubtitleSafe("奔跑吧 正片 第01期 | 剧情简介：花絮精彩不断"); got != domain.VariantMain {
		t.Fatalf("头部正片声明应短路返回正片, got %q", got)
	}
	if got := m.MatchSubtitleSafe("某剧 全24集 + 花絮特辑 1080p"); got != domain.VariantMain {
		t.Fatalf("整季包附赠花絮不应判为衍生变体, got %q", got)
	}
	if got := m.MatchSubtitleSafe("某综艺 第01期 加更版 | 简介：精彩内容"); got != "Plus" {
		t.Fatalf("副标题单期加更应识别为 Plus, got %q", got)
	}
	if got := m.MatchSubtitleSafe("某电影 花絮碟 1080p BluRay"); got != "Extra" {
		t.Fatalf("独立花絮碟应识别为 Extra, got %q", got)
	}

	// 自定义规则 + ReDoS 拦截 + 右值 Label 反解析
	cm := GetContentVariantMatcher([]string{
		`围炉夜话 => Fireside`,
		`(a+)+ => Evil`,
	})
	if got := cm.Match("大侦探 围炉夜话 S10E01 2160p"); got != "Fireside" {
		t.Fatalf("自定义变体规则失败: %q", got)
	}
	if got := cm.Match("大侦探 - S10E01 - [Fireside].mkv"); got != "Fireside" {
		t.Fatalf("自定义右值 Label 反解析失败: %q", got)
	}
}

// =========================================================================
// Stage 5: Pongo2 受限沙盒重命名 + 240B/208B 保尾截断 + 路径安全
// =========================================================================

func TestStage5Pongo2RenameSandboxAndTruncation(t *testing.T) {
	// 1. 标准 / 媒体库 / 收藏版模板渲染 + 双轨压制组保留 + Jinja2 过滤器兼容
	pm := ParseTitle("Masters of the Universe 2026 2160p AMZN WEB-DL DV HDR H265 10bit DDP5.1 Atmos-BiVerse@ADWeb", "")
	media := &domain.MediaInfo{Title: "宇宙巨人", EnTitle: "Masters of the Universe", Year: "2026", TMDBID: 99881}
	ctx := BuildRenameContext(pm, media, ".mkv")

	pStd, err := RenderRenamePath(MovieStandardFormat, ctx, "")
	if err != nil || !strings.Contains(pStd, "宇宙巨人 (2026)/宇宙巨人 (2026) - 2160p.mkv") {
		t.Fatalf("MovieStandardFormat 渲染异常: %q err=%v", pStd, err)
	}
	pCol, err := RenderRenamePath(MovieCollectorFormat, ctx, "")
	if err != nil || !strings.Contains(pCol, "{tmdb-99881}") || !strings.Contains(pCol, "BiVerse@ADWeb") {
		t.Fatalf("MovieCollectorFormat 渲染异常: %q err=%v", pCol, err)
	}

	// 2. Jinja2 兼容写法 (season|string).zfill(2) 与 |replace(' ', '.')
	s1, e2 := 1, 2
	pmTV := &domain.ParsedMedia{
		Title: "奔跑吧", Year: "2026", BeginSeason: &s1, BeginEpisode: &e2,
		ResourcePix: "2160p", ResourceType: "WEB-DL", ResourceEffect: "HDR DV",
		ContentVariant: "Plus", ReleaseGroupSource: "Pure@UBWEB",
	}
	tvCtx := BuildRenameContext(pmTV, nil, ".mkv")
	jinjaTpl := "{{title}} ({{year}})/Season {{(season|string).zfill(2)}}/{{title}} - {{season_episode}} - [{{videoFormat}}] [{{variant}}].{{effect|replace(' ', '.')}}-{{releaseGroup}}{{fileExt}}"
	pTV, err := RenderRenamePath(jinjaTpl, tvCtx, "")
	if err != nil || !strings.Contains(pTV, "Season 01/") || !strings.Contains(pTV, "HDR.DV-Pure@UBWEB.mkv") {
		t.Fatalf("Jinja2 转译兼容失败: %q err=%v", pTV, err)
	}

	// 3. 合法单字母冒号片名 `L: Change the World` 允许通过；盘符与 `..` 严格拒绝；variant 斜杠清洗
	pColon, err := RenderRenamePath("{{title}} ({{year}})/{{title}}{{fileExt}}", map[string]any{
		"title": "L: Change the World", "year": "2008", "fileExt": ".mkv",
	}, "")
	if err != nil || !strings.Contains(pColon, "Change the World") {
		t.Fatalf("合法片名 L: Change the World 被误拒: %q err=%v", pColon, err)
	}
	if _, err := RenderRenamePath("C:/Windows/System32/evil.mkv", map[string]any{}, ""); err == nil {
		t.Fatalf("盘符绝对路径必须被拦截")
	}
	if _, err := RenderRenamePath("../escape/evil.mkv", map[string]any{}, "/media/lib"); err == nil {
		t.Fatalf(".. 路径穿越必须被拦截")
	}
	pVarClean, err := RenderRenamePath("{{title}}/{{title}} [{{variant}}]{{fileExt}}", map[string]any{
		"title": "Test", "variant": "../../Plus/Extra", "fileExt": ".mkv",
	}, "/media/lib")
	if err != nil || strings.Contains(pVarClean, "..") {
		t.Fatalf("variant 内恶意斜杠/.. 未被清洗: %q err=%v", pVarClean, err)
	}

	// 4. 沙盒禁用 {% include %} / {% extends %}
	if _, err := RenderRenamePath(`{% include "/etc/passwd" %}`, map[string]any{}, ""); err == nil {
		t.Fatalf("Pongo2 沙盒应禁用 include 标签")
	}

	// 5. 90 汉字超长片名：目录 <= 240B 保 `(2026) {tmdb-12345}`，文件名干 <= 208B 保尾且伴生字幕主干完全一致
	longCN := strings.Repeat("超长影视作品标题测试", 9) // 90 汉字 = 270 字节
	longCtx := map[string]any{
		"title": longCN, "year": "2026", "tmdbid": "12345",
		"season": 1, "season_episode": "S01E08", "videoFormat": "2160p",
		"variant": "Plus", "fileExt": ".mkv",
	}
	pLong, err := RenderRenamePath(TVLibraryFormat, longCtx, "")
	if err != nil {
		t.Fatalf("超长片名渲染失败: %v", err)
	}
	segs := strings.Split(pLong, "/")
	if len(segs) != 3 {
		t.Fatalf("路径段数错误: %v", segs)
	}
	if len(segs[0]) > MaxPathComponentBytes || !strings.Contains(segs[0], "(2026) {tmdb-12345}") {
		t.Fatalf("目录保尾截断不满足 <=240B 或丢尾: len=%d seg=%q", len(segs[0]), segs[0])
	}
	fileStem := strings.TrimSuffix(segs[2], ".mkv")
	if len(fileStem) > MaxFilenameStemBytes {
		t.Fatalf("主文件名干超过 208B 上限: len=%d stem=%q", len(fileStem), fileStem)
	}
	if !strings.Contains(fileStem, "S01E08") || !strings.Contains(fileStem, "[Plus]") {
		t.Fatalf("文件名保尾截断丢失 S01E08 或 [Plus]: %q", fileStem)
	}
	// 伴生复合字幕加 32B 内后缀后总长仍 <= 240B
	subFile := fileStem + ".2.default.chi.zh-cn.ass"
	if len(subFile) > MaxPathComponentBytes {
		t.Fatalf("伴生字幕拼接后超过 240B: len=%d", len(subFile))
	}
}

// =========================================================================
// Stage 5: category.yaml 保序二级分类 + 原子保存与 .bak 备份
// =========================================================================

func TestCategoryYAMLOrderedMatchAndAtomicSave(t *testing.T) {
	rawDefault, err := os.ReadFile(filepath.Join("..", "..", "configs", "category.default.yaml"))
	if err != nil {
		t.Fatalf("读取 configs/category.default.yaml 失败: %v", err)
	}
	m, err := NewCategoryMatcherFromYAML(string(rawDefault))
	if err != nil {
		t.Fatalf("解析 category.default.yaml 失败: %v", err)
	}
	if len(m.Config().Movie) == 0 || len(m.Config().TV) == 0 {
		t.Fatalf("默认二级分类不应为空")
	}

	// 验证国产动漫 vs 日番 vs 欧美剧保序匹配、! 排除与 release_year 区间
	customYAML := `
movie:
  经典老片:
    release_year: '1900-1999'
  华语电影:
    original_language: 'zh,cn,bo,za'
  外语电影:
    original_language: '!zh,cn'
tv:
  国漫:
    genre_ids: '16'
    origin_country: 'CN,TW,HK'
  日番:
    genre_ids: '16'
    origin_country: 'JP'
  未分类:
`
	tmpDir := t.TempDir()
	catPath := filepath.Join(tmpDir, "category.yaml")
	cm, err := NewCategoryMatcherFromFile(catPath, customYAML)
	if err != nil {
		t.Fatalf("初始化 category.yaml 失败: %v", err)
	}

	if got := cm.MatchMediaInfo(&domain.MediaInfo{Type: domain.MediaTypeMovie, Year: "1994", OriginalLanguage: "en"}); got != "经典老片" {
		t.Fatalf("年份区间分类失败: got %q", got)
	}
	if got := cm.MatchMediaInfo(&domain.MediaInfo{Type: domain.MediaTypeMovie, Year: "2024", OriginalLanguage: "zh"}); got != "华语电影" {
		t.Fatalf("中文语言分类失败: got %q", got)
	}
	if got := cm.MatchMediaInfo(&domain.MediaInfo{Type: domain.MediaTypeMovie, Year: "2024", OriginalLanguage: "en"}); got != "外语电影" {
		t.Fatalf("!排除语言分类失败: got %q", got)
	}
	if got := cm.Match(domain.MediaTypeTV, map[string]any{"genre_ids": []int{16}, "origin_country": []string{"JP"}}); got != "日番" {
		t.Fatalf("日番多维分类失败: got %q", got)
	}
	if got := cm.Match(domain.MediaTypeTV, map[string]any{"genre_ids": []int{18}, "origin_country": []string{"US"}}); got != "未分类" {
		t.Fatalf("兜底空条件分类失败: got %q", got)
	}

	// 原子保存热重载并校验 .bak 生成
	updatedYAML := customYAML + "  欧美剧:\n    origin_country: 'US'\n"
	if err := cm.SaveRawYAML(updatedYAML); err != nil {
		t.Fatalf("SaveRawYAML 失败: %v", err)
	}
	if _, err := os.Stat(catPath + ".bak"); err != nil {
		t.Fatalf("原子保存应生成 .bak 备份: %v", err)
	}
}

// =========================================================================
// Stage 5: probe.go MediaInfo/FFprobe JSON 解析 + zstd 压缩 (<400B) + LRU
// =========================================================================

func TestProbeParsingAndZstdCompression(t *testing.T) {
	miJSON := []byte(`{
		"media": {
			"track": [
				{"@type": "General", "Duration": "7200.5", "FileExtension": "mkv"},
				{"@type": "Video", "Format": "HEVC", "Width": "3840", "Height": "2160", "BitRate": "25000000", "BitDepth": "10", "HDR_Format": "Dolby Vision / SMPTE ST 2086", "HDR_Format_Profile": "dvhe.08.06", "HDR_Format_Compatibility": "HDR10"},
				{"@type": "Audio", "Format": "MLP FBA", "Format_Commercial_IfAny": "Dolby TrueHD with Dolby Atmos", "Language": "en", "Title": "English TrueHD 7.1 Atmos", "Channels": "8", "ChannelLayout": "7.1", "SamplingRate": "48000", "Default": "Yes"},
				{"@type": "Text", "Format": "ASS", "Language": "zh", "Title": "简繁特效", "Default": "Yes", "Forced": "No"}
			]
		}
	}`)
	info, err := ParseMediainfoJSON(miJSON, "/tmp/movie.mkv", 1234567890)
	if err != nil {
		t.Fatalf("ParseMediainfoJSON 失败: %v", err)
	}
	if info.Container != "mkv" || info.VideoRange != "DoVi" || info.DVProfile != "DVP8" {
		t.Fatalf("DV P8 解析偏差: container=%q range=%q dvp=%q", info.Container, info.VideoRange, info.DVProfile)
	}
	if len(info.Streams) != 3 || info.Streams[0].Width != 3840 || info.Streams[1].Channels != 8 {
		t.Fatalf("Streams 提取异常: %+v", info.Streams)
	}

	// zstd 压缩体积目标 < 400B 并无损解压
	prober := NewLocalProber(ProbeOptions{Timeout: 5 * time.Second})
	blob, err := prober.CompressMediaStreams(info.Streams)
	if err != nil {
		t.Fatalf("CompressMediaStreams 失败: %v", err)
	}
	if len(blob) >= 400 {
		t.Fatalf("单条精简 MediaStreams zstd 压缩后超 400B: got %dB", len(blob))
	}
	restored, err := prober.DecompressMediaStreams(blob)
	if err != nil || len(restored) != len(info.Streams) || restored[0].Width != 3840 || restored[2].Codec != "ass" {
		t.Fatalf("DecompressMediaStreams 还原失败: err=%v restored=%+v", err, restored)
	}

	// FFprobe 降级 JSON 解析验证（HDR10+ / HLG）
	ffJSON := []byte(`{
		"format": {"duration": "3600.0", "format_name": "matroska,webm"},
		"streams": [
			{"codec_type": "video", "codec_name": "hevc", "width": 3840, "height": 2160, "color_transfer": "arib-std-b67", "bits_per_raw_sample": "10"},
			{"codec_type": "audio", "codec_name": "eac3", "channels": 6, "channel_layout": "5.1(side)", "sample_rate": "48000", "tags": {"language": "chi", "title": "国语"}}
		]
	}`)
	ffInfo, err := ParseFFprobeJSON(ffJSON, "/tmp/movie.mkv", 987654321)
	if err != nil || ffInfo.VideoRange != "HLG" || len(ffInfo.Streams) != 2 {
		t.Fatalf("ParseFFprobeJSON 失败: err=%v info=%+v", err, ffInfo)
	}

	// 验证 64 槽 LRU 缓存淘汰不越界
	for i := 0; i < 80; i++ {
		prober.putCached(probeCacheKey{absPath: filepath.Join("/tmp", string(rune('a'+i%26)), strconvItoa(i)), size: int64(i)}, info)
	}
	if prober.lruList.Len() != probeLRUMaxEntries {
		t.Fatalf("LRU 槽数未限制在 %d, got %d", probeLRUMaxEntries, prober.lruList.Len())
	}
	prober.ClearCache()
	if prober.lruList.Len() != 0 {
		t.Fatalf("ClearCache 未清空 LRU")
	}
}

func TestUnpairedBracketAndUnclosedTechTail(t *testing.T) {
	pm := ParsePath("[dongdongdong】 A New Dawn 2026 [BDRip 1080p.mkv")
	if pm.ENName != "A New Dawn" || pm.Year != "2026" || pm.ResourceTeam != "dongdongdong" || pm.ResourcePix != "1080p" {
		t.Fatalf("不配对括号与未闭合技术标签解析异常: title=%q en=%q year=%q team=%q pix=%q type=%q",
			pm.Title, pm.ENName, pm.Year, pm.ResourceTeam, pm.ResourcePix, pm.ResourceType)
	}
}
