package metainfo

import (
	"slices"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// TestLiveSitesRegressionSuite 固化来自 24+ 实盘 PT/BT/动漫站点审计暴露出的 18 大类疑难样本
// （BC01~BC18）及 NeoLex v2 既有核心优势防回归断言，确保后续任何演进零回退。
func TestLiveSitesRegressionSuite(t *testing.T) {
	intPtr := func(v int) *int { return &v }

	type expect struct {
		CNName             string
		ENName             string
		SubtitleCNName     string
		Type               domain.MediaType
		Year               string
		BeginSeason        *int
		EndSeason          *int
		BeginEpisode       *int
		EndEpisode         *int
		CheckNoEpisode     bool
		ResourcePix        string
		ResourceType       string
		VideoEncode        string
		AudioEncode        string
		AudioChannels      string
		DynamicRange       string
		DVProfile          string
		ResourceTeam       string
		ReleaseGroupSource string
		WantSubTags        []string
		ForbidSubTags      []string
		WantVariant        domain.ContentVariant
		NoChineseSub       bool
		NoDIY              bool
		NoEffectSub        bool
	}

	cases := []struct {
		name     string
		title    string
		subtitle string
		want     expect
	}{
		// ---------------- BC01: TJUPT 全括号内嵌 0day 布局 ----------------
		{
			name:  "BC01_TJUPT_Bracketed_0day_TV_With_SubTag",
			title: "[欧美][Netflix][挑战者号：最后的飞行][Challenger.The.Final.Flight.2020.S01.1080P.NF.WEB-DL.DDP5.1.H264-GodDramas][中文字幕]",
			want: expect{
				CNName:        "挑战者号：最后的飞行",
				ENName:        "Challenger The Final Flight",
				Type:          domain.MediaTypeTV,
				Year:          "2020",
				BeginSeason:   intPtr(1),
				ResourcePix:   "1080p",
				ResourceType:  "WEB-DL",
				VideoEncode:   "H264",
				AudioEncode:   "DDP 5.1",
				AudioChannels: "5.1",
				ResourceTeam:  "GodDramas",
				WantSubTags:   []string{"中字"},
			},
		},
		{
			name:  "BC01_TJUPT_Bracketed_0day_Movie_With_NoSubNegation",
			title: "[加拿大][爱情的代价][The.Price.of.Love.1995.1080p.WEB-DL.AAC2.0.H.264-cinepth][无需字幕]",
			want: expect{
				CNName:        "爱情的代价",
				ENName:        "The Price Of Love",
				Year:          "1995",
				ResourcePix:   "1080p",
				ResourceType:  "WEB-DL",
				VideoEncode:   "H264",
				ResourceTeam:  "cinepth",
				ForbidSubTags: []string{"中字"},
				NoChineseSub:  true,
			},
		},
		{
			name:  "BC01_Guard_NormalAnimeTechBracketNotMisparsedAs0day",
			title: "[Prejudice-Studio] 葬送的芙莉莲 / Sousou no Frieren - 01 [B-Intl WEB-DL 1080p AVC AAC][CHS]",
			want: expect{
				CNName:       "葬送的芙莉莲",
				ENName:       "Sousou No Frieren",
				Type:         domain.MediaTypeTV,
				BeginEpisode: intPtr(1),
				ResourcePix:  "1080p",
				ResourceType: "WEB-DL",
				VideoEncode:  "AVC",
				ResourceTeam: "Prejudice-Studio",
				WantSubTags:  []string{"中字"},
			},
		},

		// ---------------- BC02: KeepFRDS 倒置布局 【中文名】描述 [英文0day] ----------------
		{
			name:  "BC02_KeepFRDS_Inverted_Movie_4K_AtGroup",
			title: "【信条 / TENET天能(港 / 台)】特效中英字幕 [Tenet 2020 2160p UHD BluRay x265 10bit HDR10+ TrueHD 7.1 Atmos-FRDS@OurBits]",
			want: expect{
				CNName:             "信条",
				ENName:             "Tenet",
				Year:               "2020",
				ResourcePix:        "2160p",
				ResourceType:       "UHD BluRay",
				VideoEncode:        "x265 10bit",
				AudioEncode:        "TrueHD 7.1 Atmos",
				AudioChannels:      "7.1",
				DynamicRange:       "HDR10+",
				ResourceTeam:       "FRDS@OurBits",
				ReleaseGroupSource: "FRDS@OurBits",
				WantSubTags:        []string{"中字", "特效字幕"},
			},
		},
		{
			name:  "BC02_KeepFRDS_Inverted_Series_MultiSeason",
			title: "[日剧]【砾石/石つぶて】全八集 | 中日字幕 | HEVC版本 [Ishitsubute 2017 S01 1080p BluRay x265 10bit FLAC-FRDS]",
			want: expect{
				CNName:       "砾石",
				ENName:       "Ishitsubute",
				Type:         domain.MediaTypeTV,
				Year:         "2017",
				BeginSeason:  intPtr(1),
				ResourcePix:  "1080p",
				ResourceType: "BluRay",
				VideoEncode:  "x265 10bit",
				AudioEncode:  "FLAC",
				ResourceTeam: "FRDS",
				WantSubTags:  []string{"中字"},
			},
		},

		// ---------------- BC03: 副标题长尾截断与中字/简繁/特效标签保留 ----------------
		{
			name:     "BC03_Subtitle_TagsAfterDirectorAndCast",
			title:    "The.Pitt.S01E15.2025.2160p.MAX.WEB-DL.DDP5.1.Atmos.DV.H.265-ADWeb",
			subtitle: "匹兹堡医护前线 第一季 | 导演: 约翰·韦尔斯 | 主演: 诺亚·怀尔 [中英双语/内封简繁特效字幕]",
			want: expect{
				ENName:         "The Pitt",
				SubtitleCNName: "匹兹堡医护前线",
				Type:           domain.MediaTypeTV,
				Year:           "2025",
				BeginSeason:    intPtr(1),
				BeginEpisode:   intPtr(15),
				DVProfile:      "DVP5",
				ResourceTeam:   "ADWeb",
				WantSubTags:    []string{"中字", "特效字幕"},
			},
		},
		{
			name:     "BC03_Subtitle_CategoryDramaNotCutBeforeSub",
			title:    "Drama.Show.2026.S01E08.1080p.WEB-DL.H264.AAC-HHWEB",
			subtitle: "风起长安 类别：剧情 悬疑 内封简/繁中字连载",
			want: expect{
				ENName:         "Drama Show",
				SubtitleCNName: "风起长安",
				WantSubTags:    []string{"中字"},
			},
		},
		{
			name:     "BC03_Subtitle_RetentionPlanNotDroppingCNSub",
			title:    "Classic.Film.1994.1080p.BluRay.x264.DTS-WiKi",
			subtitle: "经典电影 *内封中字* 站内长期保种计划",
			want: expect{
				ENName:       "Classic Film",
				ResourceTeam: "WiKi",
				WantSubTags:  []string{"中字"},
			},
		},

		// ---------------- BC04: NexusPHP 列表页徽章前缀净化 ----------------
		{
			name:     "BC04_PTCHDBits_TruncatedDupAndBadges",
			title:    "Dr.No.1962.2160p.UHD.BluRay.REMUX.HEVC.DTS-HD.MA.5.1-CHDBits",
			subtitle: "Dr No 1962 ... [热门] [50%] 剩余时间：23时15分 官方中字限转 007之诺博士 / 铁金刚勇破神秘岛(港)",
			want: expect{
				ENName:         "Dr No",
				SubtitleCNName: "007之诺博士",
				Year:           "1962",
				ResourcePix:    "2160p",
				ResourceType:   "UHD BluRay REMUX",
				ResourceTeam:   "CHDBits",
				WantSubTags:    []string{"中字"},
			},
		},
		{
			name:     "BC04_StickyOfficialHDRBadgesBeforeCNName",
			title:    "Dune.Part.Two.2024.2160p.UHD.BluRay.DV.HDR10.x265-OurBits",
			subtitle: "(新) 官字组杜比视界HDR10国语中字 沙丘2 / 沙丘：第二部(台)",
			want: expect{
				ENName:         "Dune Part Two",
				SubtitleCNName: "沙丘2",
				Year:           "2024",
				DVProfile:      "DVP8",
				ResourceTeam:   "OurBits",
				WantSubTags:    []string{"中字"},
			},
		},

		// ---------------- BC05: 标题多形态中字词条 + 零宽空格净化 ----------------
		{
			name:  "BC05_ZeroWidthPrefix_And_ExternalCHTSub",
			title: "\u200b\u200b[整理搬运] 逮捕令 / 辣妹逮捕令 (逮捕しちゃうぞ) (You're Under Arrest)：TV动画 (第1~3季)+OVA；日语音轨; 外挂繁中字幕",
			want: expect{
				CNName:      "逮捕令",
				Type:        domain.MediaTypeTV,
				BeginSeason: intPtr(1),
				EndSeason:   intPtr(3),
				WantSubTags: []string{"中字"},
			},
		},
		{
			name:  "BC05_SlashSubTag_SimpTrad",
			title: "[LoliHouse] Medalist - 05 [WebRip 1080p HEVC-10bit AAC][简/繁][内封]",
			want: expect{
				ENName:       "Medalist",
				BeginEpisode: intPtr(5),
				ResourceTeam: "LoliHouse",
				WantSubTags:  []string{"中字"},
			},
		},

		// ---------------- BC06: x265 重编码双层 DV 不误判为 DVP7 ----------------
		{
			name:  "BC06_x265_Encode_With_BluRay_DV_HDR10_MustBe_DVP8",
			title: "Oppenheimer.2023.2160p.UHD.BluRay.x265.10bit.HDR.DoVi.TrueHD.7.1.Atmos-WiKi",
			want: expect{
				ENName:       "Oppenheimer",
				Year:         "2023",
				ResourcePix:  "2160p",
				ResourceType: "UHD BluRay",
				VideoEncode:  "x265 10bit",
				DynamicRange: "DoVi",
				DVProfile:    "DVP8",
				ResourceTeam: "WiKi",
			},
		},
		{
			name:  "BC06_True_REMUX_DV_HDR_Remains_DVP7",
			title: "Oppenheimer.2023.2160p.UHD.BluRay.REMUX.HEVC.DV.HDR10.TrueHD.7.1.Atmos-FraMeSToR",
			want: expect{
				ENName:       "Oppenheimer",
				Year:         "2023",
				ResourceType: "UHD BluRay REMUX",
				DynamicRange: "DoVi",
				DVProfile:    "DVP7",
				ResourceTeam: "FraMeSToR",
			},
		},

		// ---------------- BC07: 空格 HDR Vivid / 菁彩HDR ----------------
		{
			name:  "BC07_HDR_Vivid_Spaced",
			title: "Joy.of.Life.S02E01.2024.2160p.WEB-DL.H265.HDR.Vivid.DDP5.1-HHWEB",
			want: expect{
				ENName:       "Joy Of Life",
				Year:         "2024",
				BeginSeason:  intPtr(2),
				BeginEpisode: intPtr(1),
				DynamicRange: "HDRVivid",
				ResourceTeam: "HHWEB",
			},
		},

		// ---------------- BC08: 全形态音频编码（DDPA / DTSX / DTSHDMA / TrueHD7.1 / 空格声道 / 1.0 / x2 / MP2 / ALAC / AV3A） ----------------
		{
			name:  "BC08_Audio_DTSX_71",
			title: "3.10.to.Yuma.2007.2160p.UHD.Blu-ray.HDR10.HEVC.DTSX.7.1-DIY@UBits",
			want: expect{
				Year:               "2007",
				AudioEncode:        "DTS:X 7.1",
				AudioChannels:      "7.1",
				ResourceTeam:       "UBits",
				ReleaseGroupSource: "UBits",
			},
		},
		{
			name:  "BC08_Audio_DDPA_Atmos_And_Mono_FLAC",
			title: "Classic.Drama.2025.S01E04.2160p.NF.WEB-DL.DDPA5.1.H265-ADWeb",
			want: expect{
				AudioEncode:   "DDP 5.1 Atmos",
				AudioChannels: "5.1",
				ResourceTeam:  "ADWeb",
			},
		},
		{
			name:  "BC08_Audio_FLAC_1_0_Mono_And_MultiTrack",
			title: "Seven.Samurai.1954.1080p.BluRay.x264.FLAC1.0-WiKi",
			want: expect{
				Year:          "1954",
				AudioEncode:   "FLAC 1.0",
				AudioChannels: "1.0",
				ResourceTeam:  "WiKi",
			},
		},
		{
			name:  "BC08_Audio_SpaceChannel_And_MP2",
			title: "Documentary.2026.1080i.HDTV.AVS+.MP2.2.0-CHDTV",
			want: expect{
				Year:          "2026",
				ResourcePix:   "1080i",
				VideoEncode:   "AVS+",
				AudioEncode:   "MP2 2.0",
				AudioChannels: "2.0",
			},
		},

		// ---------------- BC09: 日剧裸 EPxx / Week xx + DMHY HTML 副标题屏蔽 ----------------
		{
			name:     "BC09_JPDrama_BareEP_And_DMHY_HTML_Sub_Isolation",
			title:    "【2026秋季日剧】[MagicStar] 丰臣兄弟! EP46 [1080p][中日双语]",
			subtitle: "<p>本话为最新番外宣传，包含 <a href=\"https://example.com\">第99集预览</a> 与 2160p HDR10+</p>",
			want: expect{
				CNName:       "丰臣兄弟!",
				Type:         domain.MediaTypeTV,
				BeginEpisode: intPtr(46),
				ResourcePix:  "1080p",
				ResourceTeam: "MagicStar",
				WantSubTags:  []string{"中字"},
				WantVariant:  domain.VariantMain,
			},
		},

		// ---------------- BC10: U2 / 动漫括号多集区间 [TV 01-13 Fin+SP] / [TV S1-S2 01-38+SP Fin] ----------------
		{
			name:  "BC10_U2_TVPack_MultiSeason_And_Range",
			title: "[ANK-Raws] Code Geass [TV S1-S2 01-50+SP Fin][BD 1080p HEVC-10bit FLACx2]",
			want: expect{
				ENName:       "Code Geass",
				Type:         domain.MediaTypeTV,
				BeginSeason:  intPtr(1),
				EndSeason:    intPtr(2),
				BeginEpisode: intPtr(1),
				EndEpisode:   intPtr(50),
				ResourcePix:  "1080p",
				ResourceType: "BD",
				AudioEncode:  "FLACx2",
				ResourceTeam: "ANK-Raws",
			},
		},
		{
			name:  "BC10_U2_TVAllPack_With_Bonus",
			title: "[DBD-Raws] 命运石之门 / Steins;Gate [01-24TV全集+剧场版][1080P][BDRip][HEVC-10bit][FLAC]",
			want: expect{
				CNName:       "命运石之门",
				Type:         domain.MediaTypeTV,
				BeginEpisode: intPtr(1),
				EndEpisode:   intPtr(24),
				ResourcePix:  "1080p",
				ResourceType: "BDRIP",
				ResourceTeam: "DBD-Raws",
			},
		},

		// ---------------- BC11: TTG `{@}` 转义还原 + 尾部中文注记 + 体积剥离保真组名 ----------------
		{
			name:  "BC11_TTG_AtDotEscape_And_TrailingCNAndSize",
			title: "Die Hard 2 1990 2160p Bluray HDR x265 DTS-HD MA 5{@}1-alrmothi [虎胆龙威2 /类型: 动作 / 惊悚]  中文翻译  38.10 GB",
			want: expect{
				ENName:         "Die Hard 2",
				SubtitleCNName: "虎胆龙威2",
				Year:           "1990",
				ResourcePix:    "2160p",
				AudioEncode:    "DTS-HD MA 5.1",
				AudioChannels:  "5.1",
				ResourceTeam:   "alrmothi",
				WantSubTags:    []string{"中字"},
			},
		},
		{
			name:  "BC11_TTG_SpaceChannel_TrailingSelfRipAndSize",
			title: "Zakken! 2026 1080p JPN Blu-ray AVC DTS-HD MA 5 1-Nazuna [杂草研！ / ザッケン！] 自购日版原盘 41.70 GB",
			want: expect{
				ENName:        "Zakken!",
				Year:          "2026",
				ResourcePix:   "1080p",
				AudioEncode:   "DTS-HD MA 5.1",
				AudioChannels: "5.1",
				ResourceTeam:  "Nazuna",
				ForbidSubTags: []string{"中字"},
			},
		},

		// ---------------- BC12: 分数片名（乱马 1/2 / Ranma 1/2）不误切斜杠 ----------------
		{
			name:  "BC12_FractionTitle_Ranma_Anime",
			title: "[GM-Team][国漫/日番] 乱马 1/2 / Ranma 1/2 - 07 [1080p][HEVC][简繁内封]",
			want: expect{
				CNName:       "乱马 1/2",
				ENName:       "Ranma 1/2",
				BeginEpisode: intPtr(7),
				ResourceTeam: "GM-Team",
				WantSubTags:  []string{"中字"},
			},
		},
		{
			name:  "BC12_FractionTitle_DomesticRoute_NoBadTailGroup",
			title: "亂馬1/2「らんま1/2」Ranma1/2 2024年版 第3期 S03E10 1080p 日英雙語-多國字幕",
			want: expect{
				Type:         domain.MediaTypeTV,
				Year:         "2024",
				BeginSeason:  intPtr(3),
				BeginEpisode: intPtr(10),
				ResourcePix:  "1080p",
				ResourceTeam: "",
			},
		},

		// ---------------- BC13: 管道分隔季集 `S01 | 67-85` ----------------
		{
			name:  "BC13_PipeSeasonEpisode_7CubeACG",
			title: "[7³ACG] 仙逆 / Renegade Immortal S01 | 67-85 [1080p][HEVC][简繁字幕]",
			want: expect{
				CNName:       "仙逆",
				ENName:       "Renegade Immortal",
				Type:         domain.MediaTypeTV,
				BeginSeason:  intPtr(1),
				BeginEpisode: intPtr(67),
				EndEpisode:   intPtr(85),
				ResourceTeam: "7³ACG",
				WantSubTags:  []string{"中字"},
			},
		},

		// ---------------- BC14: 副标题 `16集全`/`全24集` 不误判为单集 ----------------
		{
			name:     "BC14_FullEpisodeCount_NotSingleEpisode",
			title:    "The.Long.Season.2023.S01.2160p.WEB-DL.H265.DDP5.1-HHWEB",
			subtitle: "漫长的季节 | 12集全 | 豆瓣9.4 | 国语中字",
			want: expect{
				ENName:         "The Long Season",
				SubtitleCNName: "漫长的季节",
				Type:           domain.MediaTypeTV,
				Year:           "2023",
				BeginSeason:    intPtr(1),
				CheckNoEpisode: true,
				ResourceTeam:   "HHWEB",
				WantSubTags:    []string{"中字"},
			},
		},

		// ---------------- BC15: 中文多季范围 `(第1~2季)` 映射季号而非集号 ----------------
		{
			name:  "BC15_CNSeasonRange_InParen",
			title: "[LoliHouse] 进击的巨人 (第1~4季) [BDRip 1080p HEVC-10bit FLAC][简繁内封]",
			want: expect{
				CNName:         "进击的巨人",
				Type:           domain.MediaTypeTV,
				BeginSeason:    intPtr(1),
				EndSeason:      intPtr(4),
				CheckNoEpisode: true,
				ResourceTeam:   "LoliHouse",
				WantSubTags:    []string{"中字"},
			},
		},

		// ---------------- BC16: U2 6位日期 / 货号 / 录制源元数据不劫持片名与组名 ----------------
		{
			name:  "BC16_U2_DateAndCatalogCodeNotHijack",
			title: "[260410][UMXK-9050][HDTVRaw][NHK BSP4K] 攻壳机动队 / Ghost in the Shell [2160p][MPEG2-TS]",
			want: expect{
				CNName:       "攻壳机动队",
				ENName:       "Ghost In The Shell",
				ResourcePix:  "2160p",
				ResourceTeam: "",
			},
		},

		// ---------------- BC17: HHanclub 嵌套括号尾挂集号 + `(S02E11)` + `EDR` + `BD1080p` ----------------
		{
			name:  "BC17_HHanclub_NestedTrailingBracket_And_KanaRouteGuard",
			title: "Against.the.Gods.2024.2160p.WEB-DL.H265.EDR.AAC-HHWEB[逆天邪神 | 第67集 | 国漫连载 [内封简体中文]]",
			want: expect{
				ENName:         "Against The Gods",
				SubtitleCNName: "逆天邪神",
				Type:           domain.MediaTypeTV,
				Year:           "2024",
				BeginEpisode:   intPtr(67),
				ResourcePix:    "2160p",
				DynamicRange:   "EDR",
				ResourceTeam:   "HHWEB",
				WantSubTags:    []string{"中字"},
			},
		},
		{
			name:  "BC17_HHanclub_TrailingKanaNotMisroutedToAnime",
			title: "kiDnap.GAME.S01E10.2026.1080p.WEB-DL.H264.AAC-HHWEB[绑架游戏 / キッドナップゲーム | 第10集]",
			want: expect{
				ENName:         "Kidnap Game",
				SubtitleCNName: "绑架游戏",
				Type:           domain.MediaTypeTV,
				Year:           "2026",
				BeginSeason:    intPtr(1),
				BeginEpisode:   intPtr(10),
				ResourceTeam:   "HHWEB",
			},
		},
		{
			name:  "BC17_Paren_SxxExx_And_Glued_BD1080p",
			title: "[AI-Raws] 咒术回战 / Jujutsu Kaisen (S02E11) [BD1080p HEVC FLAC]",
			want: expect{
				CNName:       "咒术回战",
				ENName:       "Jujutsu Kaisen",
				Type:         domain.MediaTypeTV,
				BeginSeason:  intPtr(2),
				BeginEpisode: intPtr(11),
				ResourcePix:  "1080p",
				ResourceType: "BD",
				ResourceTeam: "AI-Raws",
			},
		},

		// ---------------- BC18: 正片原盘【花絮双语字幕】不误判 Extra + 副标题杜比视界回填 DV ----------------
		{
			name:     "BC18_MainDisc_BonusSubTag_And_SubtitleDVBackfill",
			title:    "Interstellar.2014.2160p.UHD.BluRay.HEVC.TrueHD.7.1.Atmos-DIY@OurBits",
			subtitle: "星际穿越 IMAX 原盘DIY 保留杜比视界 【花絮双语字幕】 简繁特效字幕",
			want: expect{
				ENName:             "Interstellar",
				SubtitleCNName:     "星际穿越",
				Year:               "2014",
				ResourceType:       "UHD BluRay DIY",
				DynamicRange:       "DoVi",
				DVProfile:          "DVP7",
				ResourceTeam:       "OurBits",
				ReleaseGroupSource: "OurBits",
				WantSubTags:        []string{"中字", "特效字幕"},
				WantVariant:        domain.VariantMain,
			},
		},
		{
			name:  "Guard_EncoderAtOfficialGroup_DualTrack",
			title: "Dune.2021.2160p.UHD.BluRay.x265.10bit.HDR.TrueHD.7.1.Atmos-kimoji@OurBits",
			want: expect{
				ENName:             "Dune",
				Year:               "2021",
				ResourceTeam:       "OurBits",
				ReleaseGroupSource: "kimoji@OurBits",
			},
		},

		// ---------------- NeoLex v2 既有优势防回归护栏 ----------------
		{
			name:  "Guard_FileSizeGB_NotCNSub",
			title: "Blade.Runner.2049.2017.2160p.UHD.BluRay.x265.HDR-WiKi 20.68 GB",
			want: expect{
				ENName:        "Blade Runner 2049",
				Year:          "2017",
				ResourceTeam:  "WiKi",
				ForbidSubTags: []string{"中字"},
			},
		},
		{
			name:     "Guard_PureMandarinAudio_NotCNSub",
			title:    "The.Lord.of.the.Rings.2003.2160p.HMAX.WEB-DL.H265.DDP5.1-UBWEB",
			subtitle: "指环王3 | 导演: 彼得·杰克逊 [国粤英三语/多语字幕]",
			want: expect{
				Year:          "2003",
				ResourceTeam:  "UBWEB",
				ForbidSubTags: []string{"中字"},
			},
		},
		{
			name:  "Guard_ExplicitNoChineseSub_Negation",
			title: "[搬运][Erai-raws] 僵尸搜索中 09 (1080P 无中文 多国字幕)",
			want: expect{
				ResourceTeam:  "Erai-raws",
				ForbidSubTags: []string{"中字"},
				NoChineseSub:  true,
			},
		},
		{
			name:     "Guard_NegatedDIY_And_NonSubVisualFX",
			title:    "Avatar.2009.2160p.UHD.BluRay.HEVC.TrueHD.7.1-WiKi",
			subtitle: "阿凡达 顶级视觉特效大片 非DIY原盘 简繁中字",
			want: expect{
				ENName:        "Avatar",
				Year:          "2009",
				ResourceType:  "UHD BluRay",
				ResourceTeam:  "WiKi",
				WantSubTags:   []string{"中字"},
				ForbidSubTags: []string{"特效字幕"},
				NoDIY:         true,
			},
		},
		{
			name:  "BC01_TJUPT_MultiCountrySlash_NotHijackCNName",
			title: "[英国/美国][末世行者][The.Dog.Stars.2026.2160p.WEB-DL.H265.DDP5.1-HHWEB][中文字幕]",
			want: expect{
				CNName:       "末世行者",
				ENName:       "The Dog Stars",
				Year:         "2026",
				ResourcePix:  "2160p",
				ResourceType: "WEB-DL",
				ResourceTeam: "HHWEB",
				WantSubTags:  []string{"中字"},
			},
		},
		{
			name:  "Guard_TianyueUploaderGroup_NotFilteredAsPromo",
			title: "[天月搬運組] 藥師少女的獨語 / Kusuriya no Hitorigoto - 12 [1080p][繁日雙語]",
			want: expect{
				CNName:       "藥師少女的獨語",
				ENName:       "Kusuriya No Hitorigoto",
				BeginEpisode: intPtr(12),
				ResourceTeam: "天月搬運組",
				WantSubTags:  []string{"中字"},
			},
		},
		{
			name:  "Guard_DistantTitleWordNotMergedAsAtGroup",
			title: "Bruce-Lee.Legend.1973.1080p.BluRay.x264.FLAC-WiKi",
			want: expect{
				Year:               "1973",
				ResourceTeam:       "WiKi",
				ReleaseGroupSource: "WiKi",
			},
		},

		// ---------------- BC19: CMCTV [中文片名].English.Title.YYYY[.S01].Ep01... 实盘点分隔双语布局 ----------------
		{
			name:  "BC19_CMCTV_HanzawaNaoki_S01_Ep01",
			title: "[半泽直树].Hanzawa.Naoki.2013.S01.Ep01.friDay.WEB-DL.1080p.H264.AAC-CMCTV.mkv",
			want: expect{
				CNName:       "半泽直树",
				ENName:       "Hanzawa Naoki",
				Type:         domain.MediaTypeTV,
				Year:         "2013",
				BeginSeason:  intPtr(1),
				BeginEpisode: intPtr(1),
				ResourcePix:  "1080p",
				ResourceType: "WEB-DL",
				ResourceTeam: "CMCTV",
			},
		},
		{
			name:  "BC19_CMCTV_JoyOfLife_4K_DV",
			title: "[庆余年].Joy.of.Life.2019.S01.Ep01.WEB-DL.4K.Dolby.Vision.HEVC.10bit.AAC-CMCTV.mp4",
			want: expect{
				CNName:       "庆余年",
				ENName:       "Joy Of Life",
				Type:         domain.MediaTypeTV,
				Year:         "2019",
				BeginSeason:  intPtr(1),
				BeginEpisode: intPtr(1),
				ResourcePix:  "2160p",
				ResourceType: "WEB-DL",
				DynamicRange: "DoVi",
				ResourceTeam: "CMCTV",
			},
		},
		{
			name:  "BC19_CMCTV_Sherlock_S01_Ep01",
			title: "[神探夏洛克].Sherlock.2010.S01.Ep01.AMZN.WEB-DL.1080p.HEVC.DDP5.1-CMCTV.mkv",
			want: expect{
				CNName:       "神探夏洛克",
				ENName:       "Sherlock",
				Type:         domain.MediaTypeTV,
				Year:         "2010",
				BeginSeason:  intPtr(1),
				BeginEpisode: intPtr(1),
				ResourcePix:  "1080p",
				ResourceType: "WEB-DL",
				ResourceTeam: "CMCTV",
			},
		},
		{
			name:  "BC19_CMCTV_Unnatural_NoSeason_4K",
			title: "[非自然死亡].Unnatural.2018.Ep01.WEB-DL.4K.HEVC.AAC-CMCTV.mp4",
			want: expect{
				CNName:       "非自然死亡",
				ENName:       "Unnatural",
				Type:         domain.MediaTypeTV,
				Year:         "2018",
				BeginEpisode: intPtr(1),
				ResourcePix:  "2160p",
				ResourceType: "WEB-DL",
				ResourceTeam: "CMCTV",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ParseTitle(tc.title, tc.subtitle)
			w := tc.want

			if strings.HasPrefix(got.Title, ".") || strings.Contains(strings.ToLower(got.Title), ".ep01") || strings.Contains(strings.ToLower(got.Title), ".web-dl") {
				t.Errorf("Title = %q 残留非法前导点或技术词", got.Title)
			}

			if w.CNName != "" && got.CNName != w.CNName {
				t.Errorf("CNName = %q, want %q", got.CNName, w.CNName)
			}
			if w.ENName != "" && !strings.EqualFold(got.ENName, w.ENName) {
				t.Errorf("ENName = %q, want %q", got.ENName, w.ENName)
			}
			if w.SubtitleCNName != "" && got.SubtitleCNName != w.SubtitleCNName {
				t.Errorf("SubtitleCNName = %q, want %q", got.SubtitleCNName, w.SubtitleCNName)
			}
			if w.Type != "" && got.Type != w.Type {
				t.Errorf("Type = %q, want %q", got.Type, w.Type)
			}
			if w.Year != "" && got.Year != w.Year {
				t.Errorf("Year = %q, want %q", got.Year, w.Year)
			}
			if w.BeginSeason != nil {
				if got.BeginSeason == nil || *got.BeginSeason != *w.BeginSeason {
					t.Errorf("BeginSeason = %v, want %d", got.BeginSeason, *w.BeginSeason)
				}
			}
			if w.EndSeason != nil {
				if got.EndSeason == nil || *got.EndSeason != *w.EndSeason {
					t.Errorf("EndSeason = %v, want %d", got.EndSeason, *w.EndSeason)
				}
			}
			if w.CheckNoEpisode && got.BeginEpisode != nil {
				t.Errorf("BeginEpisode = %d, want nil", *got.BeginEpisode)
			}
			if w.BeginEpisode != nil {
				if got.BeginEpisode == nil || *got.BeginEpisode != *w.BeginEpisode {
					t.Errorf("BeginEpisode = %v, want %d", got.BeginEpisode, *w.BeginEpisode)
				}
			}
			if w.EndEpisode != nil {
				if got.EndEpisode == nil || *got.EndEpisode != *w.EndEpisode {
					t.Errorf("EndEpisode = %v, want %d", got.EndEpisode, *w.EndEpisode)
				}
			}
			if w.ResourcePix != "" && got.ResourcePix != w.ResourcePix {
				t.Errorf("ResourcePix = %q, want %q", got.ResourcePix, w.ResourcePix)
			}
			if w.ResourceType != "" && got.ResourceType != w.ResourceType {
				t.Errorf("ResourceType = %q, want %q", got.ResourceType, w.ResourceType)
			}
			if w.VideoEncode != "" && !strings.EqualFold(got.VideoEncode, w.VideoEncode) {
				t.Errorf("VideoEncode = %q, want %q", got.VideoEncode, w.VideoEncode)
			}
			if w.AudioEncode != "" && !strings.EqualFold(got.AudioEncode, w.AudioEncode) {
				t.Errorf("AudioEncode = %q, want %q", got.AudioEncode, w.AudioEncode)
			}
			if w.AudioChannels != "" && got.AudioChannels != w.AudioChannels {
				t.Errorf("AudioChannels = %q, want %q", got.AudioChannels, w.AudioChannels)
			}
			if w.DynamicRange != "" && !strings.EqualFold(got.DynamicRange, w.DynamicRange) {
				t.Errorf("DynamicRange = %q, want %q", got.DynamicRange, w.DynamicRange)
			}
			if w.DVProfile != "" && got.DVProfile != w.DVProfile {
				t.Errorf("DVProfile = %q, want %q", got.DVProfile, w.DVProfile)
			}
			if w.ResourceTeam != "" && got.ResourceTeam != w.ResourceTeam {
				t.Errorf("ResourceTeam = %q, want %q", got.ResourceTeam, w.ResourceTeam)
			}
			if w.ReleaseGroupSource != "" && got.ReleaseGroupSource != w.ReleaseGroupSource {
				t.Errorf("ReleaseGroupSource = %q, want %q", got.ReleaseGroupSource, w.ReleaseGroupSource)
			}
			if wantEmptyTeam := (tc.name == "BC12_FractionTitle_DomesticRoute_NoBadTailGroup" || tc.name == "BC16_U2_DateAndCatalogCodeNotHijack"); wantEmptyTeam && got.ResourceTeam != "" {
				t.Errorf("ResourceTeam = %q, want empty", got.ResourceTeam)
			}
			for _, st := range w.WantSubTags {
				if !slices.Contains(got.SubtitleTags, st) {
					t.Errorf("SubtitleTags = %v, want contains %q", got.SubtitleTags, st)
				}
			}
			for _, st := range w.ForbidSubTags {
				if slices.Contains(got.SubtitleTags, st) {
					t.Errorf("SubtitleTags = %v, must NOT contain %q", got.SubtitleTags, st)
				}
			}
			if w.WantVariant != "" && got.ContentVariant != w.WantVariant {
				t.Errorf("ContentVariant = %q, want %q", got.ContentVariant, w.WantVariant)
			}
			if w.NoChineseSub && !got.Negated.NoChineseSub {
				t.Errorf("Negated.NoChineseSub = false, want true")
			}
			if w.NoDIY && !got.Negated.NoDIY {
				t.Errorf("Negated.NoDIY = false, want true")
			}
			if w.NoEffectSub && !got.Negated.NoEffectSub {
				t.Errorf("Negated.NoEffectSub = false, want true")
			}
		})
	}
}

// TestAudit500BTPTRegressionSuite 固化 540+ BT/PT 实测与 12,169 条真实标题全量扫描暴露出的全部词法/变体/重命名缺陷。
func TestAudit500BTPTRegressionSuite(t *testing.T) {
	intPtr := func(v int) *int { return &v }
	vm := GetContentVariantMatcher(nil)

	// 1. 词法识别回归矩阵
	cases := []struct {
		name     string
		title    string
		subtitle string
		isFile   bool
		wantCN   string
		wantEN   string
		wantType domain.MediaType
		wantS    *int
		wantE    *int
		wantEndE *int
		wantVar  domain.ContentVariant
		wantPart string
	}{
		{
			name:     "BracketEpisodeWithHeJi",
			title:    "[ANi] 胆大党 [E01 合集] [1080P][Baha][WEB-DL][AAC AVC][CHT].mp4",
			isFile:   true,
			wantCN:   "胆大党",
			wantType: domain.MediaTypeTV,
			wantE:    intPtr(1),
		},
		{
			name:     "SxxDotExxWideSeparator",
			title:    "[VCB-Studio] Frieren S01 . E01 [Ma10p_1080p][x265_flac].mkv",
			isFile:   true,
			wantEN:   "Frieren",
			wantType: domain.MediaTypeTV,
			wantS:    intPtr(1),
			wantE:    intPtr(1),
		},
		{
			name:     "DomesticDotEpisodeAndEN",
			title:    "唐朝诡事录.01.Strange Tales of Tang Dynasty.2022.1080p.WEB-DL.H265.mp4",
			isFile:   true,
			wantCN:   "唐朝诡事录",
			wantEN:   "Strange Tales of Tang Dynasty",
			wantType: domain.MediaTypeTV,
			wantE:    intPtr(1),
		},
		{
			name:     "LongEpisodeNumberWithSubTitle",
			title:    "[银色子弹字幕组][名侦探柯南][第1221集 分集标题][GB][1080P][MP4]",
			wantCN:   "名侦探柯南",
			wantType: domain.MediaTypeTV,
			wantE:    intPtr(1221),
		},
		{
			name:     "BDMVArchiveCompactDateBracket",
			title:    "[BDMV][210426][剧场版 紫罗兰永恒花园][Violet Evergarden The Movie][BDMV][4K]",
			wantCN:   "剧场版 紫罗兰永恒花园",
			wantType: domain.MediaTypeMovie,
		},
		{
			name:     "MixedFractionAndPureBracketTitle",
			title:    "[LoliHouse] 乱马½ / Ranma 1/2 (2024) [WebRip 1080p HEVC-10bit AAC][简繁日内封字幕]",
			wantCN:   "乱马½",
		},
		{
			name:     "SingleBracketRescueMovieTag",
			title:    "[Slam Dunk][灌篮高手][The First Slam Dunk][2022][1080P]",
			wantCN:   "灌篮高手",
			wantEN:   "The First Slam Dunk",
		},
		{
			name:     "TVPlusMovieSeasonPackNotMovie",
			title:    "[DBD-Raws][某科学的超电磁炮/Toaru Kagaku no Railgun][Season 1,2,3 & S03E05 + Movie][1080P][BDRip][天空树双语字幕组]",
			wantType: domain.MediaTypeTV,
			wantS:    intPtr(1),
		},
		{
			name:     "UruseiYatsuraMovieTagBracket",
			title:    "[Urusei Yatsura Movie 4][福星小子剧场版4][1986][1080P][BDRip]",
			wantType: domain.MediaTypeMovie,
		},
		{
			name:     "FSDTripleLangBackslashNotPath",
			title:    `[FSD] 葬送的芙莉莲 CN\JP\EN 1080p WEB-DL`,
			wantCN:   "葬送的芙莉莲",
		},
		{
			name:     "CommaDecimalFileSizeFast",
			title:    "[Sakurato] My Hero [01-24][9,78GB][1080p]",
			wantEN:   "My Hero",
			wantE:    intPtr(1),
			wantEndE: intPtr(24),
		},
		{
			name:     "NumberedExtraPartNotMain",
			title:    "Become.a.Farmer.S03.2025.Extra01.2160p.WEB-DL.H265.AAC-HHWEB.mp4",
			isFile:   true,
			wantType: domain.MediaTypeTV,
			wantS:    intPtr(3),
			wantVar:  "Extra",
			wantPart: "Extra01",
		},
		{
			name:     "BracketCNEpWithV2AndComplete",
			title:    "[爱恋字幕社] 轻音少女 [第12集_完][1080p][简体]",
			wantCN:   "轻音少女",
			wantE:    intPtr(12),
		},
		{
			name:     "WidescreenMetaBracketStripped",
			title:    "[宽屏版] 新世纪福音战士 [01][1080p]",
			wantCN:   "新世纪福音战士",
			wantE:    intPtr(1),
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got *domain.ParsedMedia
			if tc.isFile {
				got = ParsePath(tc.title)
			} else {
				got = ParseTitle(tc.title, tc.subtitle)
			}
			if got == nil || strings.TrimSpace(got.Title) == "" {
				t.Fatalf("Parse 结果标题为空: %+v", got)
			}
			if tc.wantCN != "" && got.CNName != tc.wantCN {
				t.Errorf("CNName = %q, want %q (Title=%q)", got.CNName, tc.wantCN, got.Title)
			}
			if tc.wantEN != "" && !strings.EqualFold(got.ENName, tc.wantEN) {
				t.Errorf("ENName = %q, want %q (Title=%q)", got.ENName, tc.wantEN, got.Title)
			}
			if tc.wantType != "" && got.Type != tc.wantType {
				t.Errorf("Type = %q, want %q", got.Type, tc.wantType)
			}
			if tc.wantS != nil && (got.BeginSeason == nil || *got.BeginSeason != *tc.wantS) {
				t.Errorf("BeginSeason = %v, want %d", got.BeginSeason, *tc.wantS)
			}
			if tc.wantE != nil && (got.BeginEpisode == nil || *got.BeginEpisode != *tc.wantE) {
				t.Errorf("BeginEpisode = %v, want %d", got.BeginEpisode, *tc.wantE)
			}
			if tc.wantEndE != nil && (got.EndEpisode == nil || *got.EndEpisode != *tc.wantEndE) {
				t.Errorf("EndEpisode = %v, want %d", got.EndEpisode, *tc.wantEndE)
			}
			if tc.wantVar != "" && got.ContentVariant != tc.wantVar {
				t.Errorf("ContentVariant = %q, want %q", got.ContentVariant, tc.wantVar)
			}
			if tc.wantPart != "" && got.Part != tc.wantPart {
				t.Errorf("Part = %q, want %q", got.Part, tc.wantPart)
			}
		})
	}

	// 2. 7 例 PT 真实副标题防误杀 + 4 例真花絮保留校验
	subSafeMain := []string{
		"第1-24集 含幕后花絮 主片 1080p",
		"完整版（含幕后花絮）全26集",
		"第1-12集 +1集花絮 1080p",
		"正片 全集 含花絮简繁双语特效字幕",
		"全集 ＋英版制作特辑 简繁中字",
		"＋英版制作特辑 简繁中字",
		"+幕后花絮 简中",
		"第01-10集（含全部特典及幕后花絮）",
		"主片 第01-12集 附带花絮音轨",
	}
	for _, sub := range subSafeMain {
		if got := vm.MatchSubtitleSafe(sub); got != domain.VariantMain {
			t.Errorf("MatchSubtitleSafe 误伤正片 %q -> %q", sub, got)
		}
	}
	subSafeVariant := []struct {
		sub  string
		want domain.ContentVariant
	}{
		{"幕后花絮 01-05 1080p", "Extra"},
		{"全集花絮特辑 1080p BluRay", "Extra"},
		{"第01期 纯享版 无主持", "Pure"},
		{"加更版 第03期 1080p", "Plus"},
	}
	for _, tc := range subSafeVariant {
		if got := vm.MatchSubtitleSafe(tc.sub); got != tc.want {
			t.Errorf("MatchSubtitleSafe(%q) = %q, want %q", tc.sub, got, tc.want)
		}
	}

	// 3. 跨平台冒号与 DTS:X 清洗校验
	pmDTS := ParseTitle("Top.Gun.Maverick.2022.2160p.UHD.BluRay.DTS-X.H265-GROUP", "")
	ctx := BuildRenameContext(pmDTS, &domain.MediaInfo{
		Title:  "Top Gun: Maverick",
		Year:   "2022",
		TMDBID: 361743,
	}, ".mkv")
	ctx["audioCodec"] = "DTS:X"
	rendered, err := RenderRenamePath("{{title}} ({{year}})/{{title}} ({{year}}) - {{audioCodec}}{{fileExt}}", ctx, "")
	if err != nil {
		t.Fatalf("RenderRenamePath 失败: %v", err)
	}
	if strings.Contains(rendered, ":") {
		t.Fatalf("渲染路径跨平台不得残留半角冒号 `:`: %q", rendered)
	}
	if !strings.Contains(rendered, "Top Gun： Maverick") || !strings.Contains(rendered, "DTS-X") {
		t.Fatalf("预期片名冒号转全角且 DTS:X 规范为 DTS-X，实际: %q", rendered)
	}
}
