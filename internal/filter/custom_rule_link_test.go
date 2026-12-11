package filter

import (
	"context"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func TestCustomRulesLinkageAcrossL1L2L3AndDynamicNormalization(t *testing.T) {
	eng := NewEngine([]domain.StructuredFilterProfile{
		{
			Name:            "日韩剧联动",
			Enabled:         true,
			UpgradeMinDelta: 20,
			L1: domain.L1HardGates{
				ExcludeRuleIDs: []string{"NO_LOW_ENCODE"},
				IncludeRuleIDs: []string{"MIN_SIZE_OK"},
			},
			L2Tiers: []domain.L2QualityTier{
				{
					Name:          "4K 官组杜比",
					Resolutions:   []string{"2160p"},
					Dynamic:       []string{"DV P8", "HDR10+"}, // 验证带空格 DV P8 兼容归一化
					CustomRuleIDs: []string{"OFFICIAL_GROUPS"},
				},
				{
					Name:        "4K 通用",
					Resolutions: []string{"2160p"},
				},
			},
			L3Weights: []domain.L3WeightRule{
				{ID: "w1", Label: "高分官组", RuleID: "OFFICIAL_GROUPS", Weight: 30},
				{ID: "w2", Label: "多组偏好", Feature: "team:FRDS|ADWeb|HHWEB", Weight: 15},
				{ID: "w3", Label: "无损 FLAC", Feature: "flac", Weight: 10},
				{ID: "w4", Label: "排除低质字幕", Feature: "rule:PENALTY_MTL", Weight: -25},
			},
		},
	})

	eng.SetCustomRules([]domain.CustomFilterRule{
		{ID: "NO_LOW_ENCODE", Name: "排除低质压制", Include: `(?i)YIFY|RARBG_LOW`},
		{ID: "MIN_SIZE_OK", Name: "合理体积与活跃做种", SizeRange: "1-80", Seeders: "2"},
		{ID: "OFFICIAL_GROUPS", Name: "一线官组", Include: `(?i)(?:FRDS|ADWeb|HHWEB)`},
		{ID: "PENALTY_MTL", Name: "机翻字幕扣分", Include: `(?i)机翻|MTL`},
	})

	// 1. 命中 L1 ExcludeRuleIDs -> 直接淘汰
	decReject, err := eng.Evaluate(context.Background(), "日韩剧联动", &domain.ParsedMedia{
		ResourcePix: "2160p",
	}, &domain.TorrentInfo{
		Title:   "Show.S01E01.2160p.WEB-DL.YIFY",
		Size:    4 * 1024 * 1024 * 1024,
		Seeders: 10,
	})
	if err != nil {
		t.Fatalf("evaluate reject failed: %v", err)
	}
	if decReject.Passed {
		t.Fatalf("expected YIFY torrent rejected by L1 ExcludeRuleIDs")
	}

	// 2. 未命中 L1 IncludeRuleIDs（做种数不足）-> 直接淘汰
	decLowSeed, err := eng.Evaluate(context.Background(), "日韩剧联动", &domain.ParsedMedia{
		ResourcePix: "2160p",
	}, &domain.TorrentInfo{
		Title:   "Show.S01E01.2160p.WEB-DL.H265-ADWeb",
		Size:    4 * 1024 * 1024 * 1024,
		Seeders: 1,
	})
	if err != nil || decLowSeed.Passed {
		t.Fatalf("expected low seeders torrent rejected by MIN_SIZE_OK, got passed=%v err=%v", decLowSeed.Passed, err)
	}

	// 3. 命中 Tier 0（2160p + DV P8 + OFFICIAL_GROUPS）且叠加 L3 自定义规则 + 多组 team + FLAC
	decTop, err := eng.Evaluate(context.Background(), "日韩剧联动", &domain.ParsedMedia{
		ResourcePix: "2160p",
		VideoEncode: "HEVC",
	}, &domain.TorrentInfo{
		Title:   "Show.S01E01.2160p.WEB-DL.DV.HDR10.H265.FLAC-ADWeb",
		Size:    5 * 1024 * 1024 * 1024,
		Seeders: 12,
	})
	if err != nil {
		t.Fatalf("evaluate top failed: %v", err)
	}
	if !decTop.Passed {
		t.Fatalf("expected top candidate passed, reject=%s", decTop.RejectReason)
	}
	if decTop.TierIndex != 0 || decTop.TierName != "4K 官组杜比" {
		t.Fatalf("expected Tier 0 (4K 官组杜比), got idx=%d name=%q", decTop.TierIndex, decTop.TierName)
	}
	if decTop.L3Score != 55 {
		t.Fatalf("expected L3 score 30+15+10=55, got %d (traces=%+v)", decTop.L3Score, decTop.Traces)
	}

	// 4. 非官组 4K + 机翻扣分 -> 落入 Tier 1 且 L3 扣 25 分
	decSecond, err := eng.Evaluate(context.Background(), "日韩剧联动", &domain.ParsedMedia{
		ResourcePix: "2160p",
	}, &domain.TorrentInfo{
		Title:       "Show.S01E01.2160p.WEB-DL.H265-OtherGroup",
		Description: "机翻中字",
		Size:        4 * 1024 * 1024 * 1024,
		Seeders:     8,
	})
	if err != nil {
		t.Fatalf("evaluate second failed: %v", err)
	}
	if !decSecond.Passed || decSecond.TierIndex != 1 || decSecond.L3Score != -25 {
		t.Fatalf("expected passed=true tier=1 score=-25, got passed=%v tier=%d score=%d", decSecond.Passed, decSecond.TierIndex, decSecond.L3Score)
	}
}
