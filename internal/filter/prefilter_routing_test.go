package filter

import (
	"context"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func buildTestEightGroupSuite() []domain.StructuredFilterProfile {
	return []domain.StructuredFilterProfile{
		{
			Name:        "全局前置",
			Description: "公共 L1 红线：禁原盘/枪版/DVD/低分/DVP5/黑名单组",
			Enabled:     true,
			IsPreFilter: true,
			L1: domain.L1HardGates{
				BlockedSources:     []string{"BLU", "CAM", "DVD"},
				BlockedResolutions: []string{"480p"},
				BlockDVP5:          true,
				ExcludePatterns: []string{
					`(?:^|[^a-zA-Z0-9])(HDSky|HDSWEB|FRDS|YTS|YIFY)(?:$|[^a-zA-Z0-9])`,
					`抢先版|枪版|AI[\s._-]*(?:UPSCALE|超分)|(?:^|[^a-zA-Z0-9])(?:BDMV|ISO|AV1)(?:$|[^a-zA-Z0-9])`,
				},
			},
		},
		{
			Name:      "华语电影",
			Enabled:   true,
			MediaType: "电影",
			Category:  "华语电影,现场",
			L2Tiers: []domain.L2QualityTier{
				{Name: "4K BDRip H265", Resolutions: []string{"2160p"}, Sources: []string{"BDRIP"}, VideoCodecs: []string{"HEVC"}},
				{Name: "4K REMUX", Resolutions: []string{"2160p"}, Sources: []string{"REMUX"}},
				{Name: "4K 纯正 WEB-DL", Resolutions: []string{"2160p"}, Sources: []string{"PUREWEBDL"}},
				{Name: "1080p BDRip", Resolutions: []string{"1080p"}, Sources: []string{"BDRIP"}},
			},
			L3Weights: []domain.L3WeightRule{
				{ID: "pref", Label: "优先组", Feature: "team:ADWeb|ADE|HHWEB|NEST|BiVerse", Weight: 45},
				{ID: "dv", Label: "杜比视界", Feature: "dolby", Weight: 35},
				{ID: "hq", Label: "HQ高码", Feature: "hq", Weight: 28},
			},
			UpgradeMinDelta: 20,
		},
		{
			Name:      "外语电影",
			Enabled:   true,
			MediaType: "电影",
			Category:  "外语电影",
			L1:        domain.L1HardGates{RequireChineseSub: true},
			L2Tiers: []domain.L2QualityTier{
				{Name: "4K BDRip H265", Resolutions: []string{"2160p"}, Sources: []string{"BDRIP"}, VideoCodecs: []string{"HEVC"}},
				{Name: "4K REMUX", Resolutions: []string{"2160p"}, Sources: []string{"REMUX"}},
				{Name: "4K 纯正 WEB-DL", Resolutions: []string{"2160p"}, Sources: []string{"PUREWEBDL"}},
			},
			L3Weights: []domain.L3WeightRule{
				{ID: "spec", Label: "特效字幕", Feature: "effect_sub", Weight: 60},
				{ID: "pref", Label: "优先组", Feature: "team:ADWeb|ADE|HHWEB|NEST|BiVerse", Weight: 40},
			},
			UpgradeMinDelta: 20,
		},
		{
			Name:      "日番",
			Enabled:   true,
			MediaType: "电视剧",
			Category:  "日番",
			L1: domain.L1HardGates{
				BlockedSources:    []string{"REMUX"},
				RequireChineseSub: true,
			},
			L2Tiers: []domain.L2QualityTier{
				{Name: "4K BDRip H265", Resolutions: []string{"2160p"}, Sources: []string{"BDRIP"}, VideoCodecs: []string{"HEVC"}},
				{Name: "1080p BDRip H265", Resolutions: []string{"1080p"}, Sources: []string{"BDRIP"}, VideoCodecs: []string{"HEVC"}},
				{Name: "4K WEB-DL", Resolutions: []string{"2160p"}, Sources: []string{"WEB-DL"}},
				{Name: "1080p WEB-DL", Resolutions: []string{"1080p"}, Sources: []string{"WEB-DL"}},
			},
			L3Weights: []domain.L3WeightRule{
				{ID: "pref", Label: "优先组", Feature: "team:ADWeb|ADE|HHWEB|NEST|BiVerse", Weight: 50},
				{ID: "anime", Label: "番剧组", Regex: `(?:VCB-Studio|LoliHouse|ANi|SweetSub)`, Weight: 30},
				{ID: "pure", Label: "纯正WEB-DL", Feature: "pure_webdl", Weight: 15},
				{ID: "cr", Label: "CR源", Regex: `(?i)(?:^|[^a-z0-9])(?:CR|Crunchyroll)(?:$|[^a-z0-9])`, Weight: 14},
				{ID: "intl", Label: "国际流媒体", Regex: `(?i)(?:^|[^a-z0-9])(?:AMZN|Amazon|DSNP|ATVP|HMAX|B-Global|ABEMA)(?:$|[^a-z0-9])|Disney\+|AppleTV\+`, Weight: 11},
				{ID: "nf", Label: "NF源", Regex: `(?i)(?:^|[^a-z0-9])(?:NF|Netflix)(?:$|[^a-z0-9])`, Weight: 8},
			},
			UpgradeMinDelta: 20,
		},
		{
			Name:      "外语剧集",
			Enabled:   true,
			MediaType: "电视剧",
			Category:  "欧美剧,日韩剧,欧美漫,纪录片",
			L1: domain.L1HardGates{
				BlockedSources:    []string{"REMUX"},
				RequireChineseSub: true,
			},
			L2Tiers: []domain.L2QualityTier{
				{Name: "4K BDRip H265", Resolutions: []string{"2160p"}, Sources: []string{"BDRIP"}, VideoCodecs: []string{"HEVC"}},
				{Name: "4K 纯正 WEB-DL", Resolutions: []string{"2160p"}, Sources: []string{"PUREWEBDL"}},
				{Name: "1080p 纯正 WEB-DL", Resolutions: []string{"1080p"}, Sources: []string{"PUREWEBDL"}},
			},
			L3Weights: []domain.L3WeightRule{
				{ID: "spec", Label: "特效字幕", Feature: "effect_sub", Weight: 50},
				{ID: "pref", Label: "优先组", Feature: "team:ADWeb|ADE|HHWEB|NEST|BiVerse", Weight: 38},
			},
			UpgradeMinDelta: 20,
		},
	}
}

func TestPreFilterChainAndMultiCategoryRouting(t *testing.T) {
	ctx := context.Background()
	eng := NewEngine(buildTestEightGroupSuite())
	eng.SetSceneRuleGroups("subscribe", []string{"全局前置", "华语电影", "外语电影", "日番", "外语剧集"})

	// 1. 全局前置自动串联：命中 FRDS 黑名单 / DVP5 / 蓝光原盘均在所有大类下被前置拦截
	decFRDS, err := eng.EvaluateForMedia(ctx, "", domain.FilterMediaContext{
		MediaType: domain.MediaTypeMovie,
		Category:  "华语电影",
		Scene:     "subscribe",
	}, &domain.ParsedMedia{ResourcePix: "2160p", ResourceType: "BluRay", VideoEncode: "H265"}, &domain.TorrentInfo{
		Title: "Hero.2002.2160p.BluRay.x265.10bit-FRDS",
	})
	if err != nil || decFRDS.Passed || !strings.Contains(decFRDS.RejectReason, "全局前置") {
		t.Fatalf("FRDS 黑名单必须被全局前置拦截，实际 dec=%+v err=%v", decFRDS, err)
	}

	decP5, err := eng.EvaluateForMedia(ctx, "", domain.FilterMediaContext{
		MediaType: domain.MediaTypeTV,
		Category:  "欧美剧",
		Scene:     "subscribe",
	}, &domain.ParsedMedia{ResourcePix: "2160p", ResourceType: "WEB-DL", VideoEncode: "H265"}, &domain.TorrentInfo{
		Title:       "Severance.S02E01.2160p.ATVP.WEB-DL.DDP5.1.DV.H.265-NTb",
		Description: "中英双语字幕",
	})
	if err != nil || decP5.Passed || !strings.Contains(decP5.RejectReason, "全局前置") {
		t.Fatalf("纯流媒体 DVP5 必须被全局前置拦截，实际 dec=%+v err=%v", decP5, err)
	}

	// 2. 华语电影与「现场」多分类路由放行无中字标签资源；外语电影/日番强制要求中字（且支持 jpsc/简繁日内封）
	decCN, err := eng.EvaluateForMedia(ctx, "", domain.FilterMediaContext{
		MediaType: domain.MediaTypeMovie,
		Category:  "现场",
		Scene:     "subscribe",
	}, &domain.ParsedMedia{ResourcePix: "2160p", ResourceType: "WEB-DL", VideoEncode: "H265"}, &domain.TorrentInfo{
		Title: "JayChou.Concert.2025.2160p.HQ.WEB-DL.H265.AAC-ADWeb",
	})
	if err != nil || !decCN.Passed || decCN.TierName != "4K 纯正 WEB-DL" {
		t.Fatalf("「现场」应路由至「华语电影」并放行无中字标注的高码 4K PureWebDL，实际 dec=%+v err=%v", decCN, err)
	}

	decRawForeign, _ := eng.EvaluateForMedia(ctx, "", domain.FilterMediaContext{
		MediaType: domain.MediaTypeMovie,
		Category:  "外语电影",
		Scene:     "subscribe",
	}, &domain.ParsedMedia{ResourcePix: "2160p", ResourceType: "BluRay", VideoEncode: "H265"}, &domain.TorrentInfo{
		Title: "Dune.2024.2160p.BluRay.x265-GROUP",
	})
	if decRawForeign.Passed {
		t.Fatalf("外语电影生肉无中字必须被淘汰，实际=%+v", decRawForeign)
	}

	decAnimeJPSC, _ := eng.EvaluateForMedia(ctx, "", domain.FilterMediaContext{
		MediaType: domain.MediaTypeTV,
		Category:  "日番",
		Scene:     "subscribe",
	}, &domain.ParsedMedia{ResourcePix: "1080p", ResourceType: "BDRip", VideoEncode: "H265"}, &domain.TorrentInfo{
		Title: "[LoliHouse] Frieren - 01 [BDRip 1080p HEVC-10bit FLAC][简繁日内封字幕]",
	})
	if !decAnimeJPSC.Passed || decAnimeJPSC.TierName != "1080p BDRip H265" {
		t.Fatalf("日番简繁日内封 BDRip 应通过中字检查并落入 1080p BDRip H265 档，实际=%+v", decAnimeJPSC)
	}

	// 3. 日番核心品味验证：1080p BDRip H265 > 4K WEB-DL > 1080p CR > 1080p NF，且禁 REMUX
	decAnimeRemux, _ := eng.EvaluateForMedia(ctx, "", domain.FilterMediaContext{
		MediaType: domain.MediaTypeTV,
		Category:  "日番",
		Scene:     "subscribe",
	}, &domain.ParsedMedia{ResourcePix: "1080p", ResourceType: "REMUX"}, &domain.TorrentInfo{
		Title: "Frieren.S01E01.1080p.BluRay.REMUX.AVC.FLAC-GROUP 中字",
	})
	if decAnimeRemux.Passed {
		t.Fatalf("剧集/日番 L1 必须拦截 REMUX，实际放行=%+v", decAnimeRemux)
	}

	decAnime4KWeb, _ := eng.EvaluateForMedia(ctx, "", domain.FilterMediaContext{
		MediaType: domain.MediaTypeTV,
		Category:  "日番",
		Scene:     "subscribe",
	}, &domain.ParsedMedia{ResourcePix: "2160p", ResourceType: "WEB-DL", VideoEncode: "H265"}, &domain.TorrentInfo{
		Title: "Frieren.S01E01.2160p.CR.WEB-DL.H265.AAC-ADWeb 简繁中字",
	})
	decAnimeCR, _ := eng.EvaluateForMedia(ctx, "", domain.FilterMediaContext{
		MediaType: domain.MediaTypeTV,
		Category:  "日番",
		Scene:     "subscribe",
	}, &domain.ParsedMedia{ResourcePix: "1080p", ResourceType: "WEB-DL", VideoEncode: "H264"}, &domain.TorrentInfo{
		Title: "Frieren.S01E01.1080p.CR.WEB-DL.H264.AAC-ADWeb 简繁中字",
	})
	decAnimeNF, _ := eng.EvaluateForMedia(ctx, "", domain.FilterMediaContext{
		MediaType: domain.MediaTypeTV,
		Category:  "日番",
		Scene:     "subscribe",
	}, &domain.ParsedMedia{ResourcePix: "1080p", ResourceType: "WEB-DL", VideoEncode: "H264"}, &domain.TorrentInfo{
		Title: "Frieren.S01E01.1080p.NF.WEB-DL.H264.AAC-ADWeb 简繁中字",
	})
	if !(decAnimeJPSC.EncodedPriority > decAnime4KWeb.EncodedPriority &&
		decAnime4KWeb.EncodedPriority > decAnimeCR.EncodedPriority &&
		decAnimeCR.EncodedPriority > decAnimeNF.EncodedPriority) {
		t.Fatalf("日番排序不符合预期: 1080pBDRip=%d > 4KWeb=%d > 1080pCR=%d > 1080pNF=%d",
			decAnimeJPSC.EncodedPriority, decAnime4KWeb.EncodedPriority, decAnimeCR.EncodedPriority, decAnimeNF.EncodedPriority)
	}

	// 4. 多分类路由（纪录片 -> 外语剧集）& PureWebDL 精确排除 WEBRip
	decDocWebRip, _ := eng.EvaluateForMedia(ctx, "", domain.FilterMediaContext{
		MediaType: domain.MediaTypeTV,
		Category:  "纪录片",
		Scene:     "subscribe",
	}, &domain.ParsedMedia{ResourcePix: "2160p", ResourceType: "WEBRip", VideoEncode: "H265"}, &domain.TorrentInfo{
		Title: "Planet.Earth.S03E01.2160p.WEBRip.H265-GRP 中字",
	})
	if decDocWebRip.Passed {
		t.Fatalf("PureWebDL 档位不应误命中 WEBRip，实际=%+v", decDocWebRip)
	}
}
