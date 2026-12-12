package domain

import "strings"

// FilterTraceItem 记录三层过滤引擎单条规则的透明命中/扣分明细。
type FilterTraceItem struct {
	Layer  string `json:"layer"`            // L1 | L2 | L3
	RuleID string `json:"rule_id,omitempty"`
	Label  string `json:"label"`
	Delta  int    `json:"delta,omitempty"`
	Passed bool   `json:"passed"`
	Reason string `json:"reason,omitempty"`
}

// FilterDecision 表示单个候选种子经过 L1+L2+L3 三层过滤与打分后的完整裁决结果。
type FilterDecision struct {
	Passed          bool              `json:"passed"`
	RejectReason    string            `json:"reject_reason,omitempty"`
	TierIndex       int               `json:"tier_index"`
	TierName        string            `json:"tier_name,omitempty"`
	TierCount       int               `json:"tier_count"`
	L3Score         int               `json:"l3_score"`
	TotalScore      int               `json:"total_score"`
	EncodedPriority int               `json:"encoded_priority"`
	Traces          []FilterTraceItem `json:"traces,omitempty"`
}

// CustomFilterRule 表示可复用的自定义原子筛选规则（存储于 systemconfig.CustomFilterRules），
// 可在 L1 硬门槛（必含/排除）、L2 品质分档与 L3 特征加权中被任意规则组引用联动。
type CustomFilterRule struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Include     string `json:"include,omitempty"`
	Exclude     string `json:"exclude,omitempty"`
	SizeRange   string `json:"size_range,omitempty"`
	Seeders     string `json:"seeders,omitempty"`
	PublishTime string `json:"publish_time,omitempty"`
	Description string `json:"description,omitempty"`
}

// L1HardGates 定义 L1 硬门槛配置（任一红线未满足即直接淘汰）。
type L1HardGates struct {
	BlockedResolutions  []string `json:"blocked_resolutions,omitempty"`
	BlockedSources      []string `json:"blocked_sources,omitempty"`
	BlockDVP5           bool     `json:"block_dvp5,omitempty"`
	RequireChineseSub   bool     `json:"require_chinese_sub,omitempty"`
	RequireMandarin     bool     `json:"require_mandarin,omitempty"`
	BlockHitAndRun      bool     `json:"block_hit_and_run,omitempty"`
	BlockNoRepost       bool     `json:"block_no_repost,omitempty"`
	RequireFreeleech    bool     `json:"require_freeleech,omitempty"`
	MaxDownloadFactor   float64  `json:"max_download_factor,omitempty"` // 0 表示不限
	AllowVariants       []string `json:"allow_variants,omitempty"`      // 显式放行的衍生内容变体
	MinSizeGBPerEpisode float64  `json:"min_size_gb_per_episode,omitempty"`
	MaxSizeGBPerEpisode float64  `json:"max_size_gb_per_episode,omitempty"`
	MinSeeders          int      `json:"min_seeders,omitempty"`
	ExcludePatterns     []string `json:"exclude_patterns,omitempty"`
	IncludePatterns     []string `json:"include_patterns,omitempty"`
	IncludeRuleIDs      []string `json:"include_rule_ids,omitempty"` // 必须命中的自定义规则 ID
	ExcludeRuleIDs      []string `json:"exclude_rule_ids,omitempty"` // 命中即淘汰的自定义规则 ID
}

// L2QualityTier 定义 L2 品质分档（按数组顺位 Tier 0 最高，跨高档必洗版）。
type L2QualityTier struct {
	Name          string   `json:"name"`
	Resolutions   []string `json:"resolutions,omitempty"`
	Sources       []string `json:"sources,omitempty"`
	VideoCodecs   []string `json:"video_codecs,omitempty"`
	Dynamic       []string `json:"dynamic_ranges,omitempty"`
	MatchRegex    string   `json:"match_regex,omitempty"`
	CustomRuleIDs []string `json:"custom_rule_ids,omitempty"` // 需同时命中的自定义规则 ID
}

// L3WeightRule 定义 L3 特征加扣分项（支持标准特征键、自定义规则引用或受 ReDoS 守卫的高级正则）。
type L3WeightRule struct {
	ID      string `json:"id,omitempty"`
	Label   string `json:"label"`
	Feature string `json:"feature,omitempty"` // 如 dvp8 / hdr10p / chinese_sub / effect_sub / mandarin / cantonese / atmos / freeleech / team:<name> / rule:<id>
	RuleID  string `json:"rule_id,omitempty"` // 显式关联的自定义规则 ID
	Regex   string `json:"regex,omitempty"`
	Weight  int    `json:"weight"`
}

// StructuredFilterProfile 表示统一的新一代三层过滤洗版规则组（存储于 systemconfig.StructuredFilterProfiles）。
type StructuredFilterProfile struct {
	Name            string          `json:"name"`
	Description     string          `json:"description,omitempty"`
	Enabled         bool            `json:"enabled"`
	IsPreFilter     bool            `json:"is_pre_filter,omitempty"` // 为 true 时仅作公共前置 L1 门禁，自动叠加于后续分类规则组之前
	MediaType       string          `json:"media_type,omitempty"`
	Category        string          `json:"category,omitempty"` // 支持单个或逗号分隔多个二级分类，如 "欧美剧,日韩剧,欧美漫,纪录片"
	L1              L1HardGates     `json:"l1"`
	L2Tiers         []L2QualityTier `json:"l2_tiers"`
	L3Weights       []L3WeightRule  `json:"l3_weights"`
	UpgradeMinDelta int             `json:"upgrade_min_delta"`
}

// SplitProfileCategories 将规则组中逗号/竖线/分号分隔的多二级分类解析为去重切片。
func SplitProfileCategories(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '，' || r == '|' || r == '｜' || r == ';' || r == '；' || r == '/'
	})
	out := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		key := strings.ToLower(p)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, p)
	}
	return out
}

// FilterMediaContext 描述待评估候选对应的媒体与业务场景上下文，用于自动叠加前置门禁与按二级分类路由规则组。
type FilterMediaContext struct {
	MediaType        MediaType
	Category         string
	OrderedRuleNames []string // 显式指定的有序规则组列表（如单订阅/搜索手动选择的多规则组）
	Scene            string   // search | subscribe | best_version（当 OrderedRuleNames 为空时使用对应全局列表）
}

const (
	priorityTierStride = 2000
	priorityScoreBias  = 500
	priorityScoreMax   = 1999
)

// EncodePriority 将 (tierCount, tierIdx, l3Score) 零改表编码为兼容存量 INTEGER 列的整数优先级。
// 公式：EncodedPriority = (TierCount - TierIdx) * 2000 + clamp(L3Score + 500, 0, 1999)
func EncodePriority(tierCount, tierIdx, l3Score int) int {
	if tierCount < 1 {
		tierCount = 1
	}
	if tierIdx < 0 {
		tierIdx = 0
	}
	if tierIdx >= tierCount {
		tierIdx = tierCount - 1
	}
	clamped := l3Score + priorityScoreBias
	if clamped < 0 {
		clamped = 0
	} else if clamped > priorityScoreMax {
		clamped = priorityScoreMax
	}
	return (tierCount-tierIdx)*priorityTierStride + clamped
}

// DecodePriority 将整数优先级还原为 (tierIdx, l3Score)。
func DecodePriority(encoded, tierCount int) (tierIdx int, l3Score int) {
	if tierCount < 1 {
		tierCount = 1
	}
	tierRank := encoded / priorityTierStride
	rem := encoded % priorityTierStride
	tierIdx = tierCount - tierRank
	if tierIdx < 0 {
		tierIdx = 0
	}
	if tierIdx >= tierCount {
		tierIdx = tierCount - 1
	}
	l3Score = rem - priorityScoreBias
	return tierIdx, l3Score
}

// ShouldUpgrade 对比候选决策与已入库编码优先级，依据「跨高档必洗版 / 同档分差 >= UpgradeMinDelta」裁决。
func ShouldUpgrade(candidate FilterDecision, existingEncoded int, upgradeMinDelta int) bool {
	if !candidate.Passed {
		return false
	}
	if existingEncoded <= 0 {
		return true
	}
	oldTier, oldScore := DecodePriority(existingEncoded, candidate.TierCount)
	if candidate.TierIndex < oldTier {
		// TierIndex 越小档位越高
		return true
	}
	if candidate.TierIndex > oldTier {
		return false
	}
	if upgradeMinDelta < 1 {
		upgradeMinDelta = 1
	}
	return (candidate.L3Score - oldScore) >= upgradeMinDelta
}
