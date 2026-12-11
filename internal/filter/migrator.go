package filter

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// LegacyCustomRule 对应存量 systemconfig.CustomFilterRules 的单条自定义规则结构。
type LegacyCustomRule struct {
	ID                   string `json:"id"`
	Name                 string `json:"name"`
	Include              string `json:"include,omitempty"`
	Exclude              string `json:"exclude,omitempty"`
	SizeRange            string `json:"size_range,omitempty"`
	Seeders              string `json:"seeders,omitempty"`
	PublishTime          string `json:"publish_time,omitempty"`
	DownloadVolumeFactor *float64 `json:"downloadvolumefactor,omitempty"`
}

// LegacyRuleGroup 对应存量 systemconfig.UserFilterRuleGroups 的单条旧规则组。
type LegacyRuleGroup struct {
	Name       string `json:"name"`
	RuleString string `json:"rule_string"`
	MediaType  string `json:"media_type,omitempty"`
	Category   string `json:"category,omitempty"`
}

// LegacyFilterBackup 对应自动备份写入 systemconfig.LegacyFilterBackup 的完整存量快照。
type LegacyFilterBackup struct {
	BackedUpAt  time.Time          `json:"backed_up_at"`
	CustomRules []LegacyCustomRule `json:"custom_rules,omitempty"`
	RuleGroups  []LegacyRuleGroup  `json:"rule_groups,omitempty"`
}

// MigrationReport 总结 FilterMigrator 转换结果。
type MigrationReport struct {
	AlreadyMigrated bool                              `json:"already_migrated"`
	BackupSaved     bool                              `json:"backup_saved"`
	MigratedCount   int                               `json:"migrated_count"`
	Profiles        []domain.StructuredFilterProfile  `json:"profiles"`
	Warnings        []string                          `json:"warnings,omitempty"`
}

const (
	ConfigKeyCustomFilterRules      = "CustomFilterRules"
	ConfigKeyUserFilterRuleGroups   = "UserFilterRuleGroups"
	ConfigKeyLegacyFilterBackup     = "LegacyFilterBackup"
	ConfigKeyStructuredFilterProfiles = "StructuredFilterProfiles"
)

// MigrateFromStore 从 L0 SystemConfigStore 读取存量 CustomFilterRules / UserFilterRuleGroups，
// 自动备份至 LegacyFilterBackup，并将全部规则组同名无损转换为 StructuredFilterProfiles 写回存储。
func MigrateFromStore(ctx context.Context, store domain.SystemConfigStore) (*MigrationReport, error) {
	if store == nil {
		return nil, fmt.Errorf("SystemConfigStore 不能为空")
	}

	// 若已存在 StructuredFilterProfiles 且非空，跳过重复迁移
	if existingRaw, ok, err := store.GetConfig(ctx, ConfigKeyStructuredFilterProfiles); err == nil && ok && existingRaw != nil {
		var existing []domain.StructuredFilterProfile
		if decodeAnyJSON(existingRaw, &existing) == nil && len(existing) > 0 {
			return &MigrationReport{
				AlreadyMigrated: true,
				MigratedCount:   len(existing),
				Profiles:        existing,
			}, nil
		}
	}

	var customRules []LegacyCustomRule
	if raw, ok, err := store.GetConfig(ctx, ConfigKeyCustomFilterRules); err == nil && ok && raw != nil {
		_ = decodeAnyJSON(raw, &customRules)
	}
	var legacyGroups []LegacyRuleGroup
	if raw, ok, err := store.GetConfig(ctx, ConfigKeyUserFilterRuleGroups); err == nil && ok && raw != nil {
		_ = decodeAnyJSON(raw, &legacyGroups)
	}

	report := &MigrationReport{}
	if len(legacyGroups) == 0 && len(customRules) == 0 {
		return report, nil
	}

	// 1. 写入原样快照备份至 LegacyFilterBackup
	backup := LegacyFilterBackup{
		BackedUpAt:  time.Now().UTC(),
		CustomRules: customRules,
		RuleGroups:  legacyGroups,
	}
	if err := store.SetConfig(ctx, ConfigKeyLegacyFilterBackup, backup); err != nil {
		return nil, fmt.Errorf("备份存量过滤规则失败: %w", err)
	}
	report.BackupSaved = true

	// 2. 同名无损转换每一条规则组
	profiles, warnings := MigrateLegacyGroups(legacyGroups, customRules)
	report.Profiles = profiles
	report.MigratedCount = len(profiles)
	report.Warnings = warnings

	if err := store.SetConfig(ctx, ConfigKeyStructuredFilterProfiles, profiles); err != nil {
		return nil, fmt.Errorf("保存迁移后 StructuredFilterProfiles 失败: %w", err)
	}
	return report, nil
}

// MigrateLegacyGroups 纯函数转换旧 UserFilterRuleGroups + CustomFilterRules 为同名 StructuredFilterProfiles。
func MigrateLegacyGroups(groups []LegacyRuleGroup, customRules []LegacyCustomRule) ([]domain.StructuredFilterProfile, []string) {
	customMap := make(map[string]LegacyCustomRule, len(customRules))
	for _, r := range customRules {
		if id := strings.TrimSpace(r.ID); id != "" {
			customMap[strings.ToUpper(id)] = r
		}
	}

	profiles := make([]domain.StructuredFilterProfile, 0, len(groups))
	var warnings []string

	for _, g := range groups {
		name := strings.TrimSpace(g.Name)
		if name == "" {
			continue
		}
		p, warns := ConvertSingleLegacyGroup(g, customMap)
		profiles = append(profiles, p)
		warnings = append(warnings, warns...)
	}
	return profiles, warnings
}

// ConvertSingleLegacyGroup 将单个旧规则组（形如 `4K & DVP8 & !BLU & CNSUB > 1080P & !DVP5 & CNSUB`）
// 通过 `! > & > |` 递归下降解析器拆解为 L1 硬门槛 + L2 品质分档 + L3 特征权重打分，严格沿用原组名。
func ConvertSingleLegacyGroup(group LegacyRuleGroup, customMap map[string]LegacyCustomRule) (domain.StructuredFilterProfile, []string) {
	profile := domain.StructuredFilterProfile{
		Name:            strings.TrimSpace(group.Name),
		Description:     fmt.Sprintf("自动无损迁移自旧规则组: %s", strings.TrimSpace(group.RuleString)),
		Enabled:         true,
		UpgradeMinDelta: 10,
	}
	var warnings []string

	rawLevels := strings.Split(group.RuleString, ">")
	type levelFacts struct {
		raw       string
		posIDs    map[string]struct{}
		negIDs    map[string]struct{}
		orGroups  [][]string
	}
	var levels []levelFacts

	for _, lv := range rawLevels {
		lv = strings.TrimSpace(lv)
		if lv == "" {
			continue
		}
		expr, err := parseBoolRuleExpr(lv)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("规则组 %q 层级 %q 解析警告: %v", group.Name, lv, err))
			continue
		}
		lf := levelFacts{
			raw:    lv,
			posIDs: make(map[string]struct{}),
			negIDs: make(map[string]struct{}),
		}
		collectExprFacts(expr, false, &lf.posIDs, &lf.negIDs, &lf.orGroups)
		levels = append(levels, lf)
	}

	if len(levels) == 0 {
		return profile, warnings
	}

	// 1. 提取所有层级共同的全局否定（!X）与全局必含特征作为 L1 硬门槛
	commonNeg := intersectSets(levels[0].negIDs, levels[1:], func(l levelFacts) map[string]struct{} { return l.negIDs })
	commonPos := intersectSets(levels[0].posIDs, levels[1:], func(l levelFacts) map[string]struct{} { return l.posIDs })

	for id := range commonNeg {
		applyNegIDToL1(id, customMap, &profile.L1)
	}
	for id := range commonPos {
		applyPosIDToL1IfHardGate(id, customMap, &profile.L1)
	}

	// 2. 为每个 `>` 顺位层级生成有序 L2 品质分档，并将层级内/跨层差异特征换算进 L3 权重表
	weightAdded := make(map[string]int) // feature/regex key -> max weight
	for idx, lf := range levels {
		tier := domain.L2QualityTier{
			Name: fmt.Sprintf("Tier %d (%s)", idx+1, summarizeLevelName(lf.raw)),
		}
		// 合并顶层正向 ID 与 OR 分支中的品质词（分辨率/片源/编码/动态范围）
		allPosForTier := make([]string, 0, len(lf.posIDs)+4)
		for id := range lf.posIDs {
			allPosForTier = append(allPosForTier, id)
		}
		for _, grp := range lf.orGroups {
			allPosForTier = append(allPosForTier, grp...)
		}

		for _, id := range allPosForTier {
			assignIDToL2Tier(id, customMap, &tier)
		}
		profile.L2Tiers = append(profile.L2Tiers, tier)

		// 层级顺位越高，其独有差异特征在 L3 获得更高加分（按顺位线性衰减）
		tierBonus := max(50-idx*10, 10)
		for id := range lf.posIDs {
			if _, isGlobalL1 := commonPos[id]; isGlobalL1 {
				continue
			}
			if rule, ok := buildL3WeightFromID(id, tierBonus, customMap); ok {
				key := rule.Feature + "|" + rule.Regex
				if prev, exists := weightAdded[key]; !exists || rule.Weight > prev {
					weightAdded[key] = rule.Weight
					upsertL3Weight(&profile.L3Weights, rule)
				}
			}
		}
		// 非全局的局部否定项转化为 L3 负向扣分
		for id := range lf.negIDs {
			if _, isGlobalL1 := commonNeg[id]; isGlobalL1 {
				continue
			}
			if rule, ok := buildL3WeightFromID(id, -tierBonus, customMap); ok {
				rule.Label = "避免 " + rule.Label
				upsertL3Weight(&profile.L3Weights, rule)
			}
		}
	}

	return profile, warnings
}

func intersectSets[T any](first map[string]struct{}, rest []T, getter func(T) map[string]struct{}) map[string]struct{} {
	out := make(map[string]struct{}, len(first))
	for k := range first {
		okAll := true
		for _, item := range rest {
			if _, ok := getter(item)[k]; !ok {
				okAll = false
				break
			}
		}
		if okAll {
			out[k] = struct{}{}
		}
	}
	return out
}

func summarizeLevelName(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) > 36 {
		return s[:36] + "..."
	}
	return s
}

func applyNegIDToL1(id string, customMap map[string]LegacyCustomRule, l1 *domain.L1HardGates) {
	switch strings.ToUpper(id) {
	case "DVP5":
		l1.BlockDVP5 = true
	case "BLU":
		l1.BlockedSources = appendUniqueStr(l1.BlockedSources, "BLU")
	case "BLURAY":
		l1.BlockedSources = appendUniqueStr(l1.BlockedSources, "BLURAY")
	case "REMUX":
		l1.BlockedSources = appendUniqueStr(l1.BlockedSources, "REMUX")
	case "WEBDL", "WEB-DL":
		l1.BlockedSources = appendUniqueStr(l1.BlockedSources, "WEBDL")
	case "4K", "2160P":
		l1.BlockedResolutions = appendUniqueStr(l1.BlockedResolutions, "4K")
	case "1080P":
		l1.BlockedResolutions = appendUniqueStr(l1.BlockedResolutions, "1080P")
	case "720P":
		l1.BlockedResolutions = appendUniqueStr(l1.BlockedResolutions, "720P")
	case "576P":
		l1.BlockedResolutions = appendUniqueStr(l1.BlockedResolutions, "576P")
	case "480P", "SD":
		l1.BlockedResolutions = appendUniqueStr(l1.BlockedResolutions, "480P")
	case "3D":
		l1.ExcludePatterns = appendUniqueStr(l1.ExcludePatterns, `(?i)(?:^|[^A-Za-z0-9])3D(?:$|[^A-Za-z0-9])`)
	default:
		if cr, ok := customMap[strings.ToUpper(id)]; ok && strings.TrimSpace(cr.Include) != "" {
			l1.ExcludePatterns = appendUniqueStr(l1.ExcludePatterns, strings.TrimSpace(cr.Include))
		}
	}
}

func applyPosIDToL1IfHardGate(id string, customMap map[string]LegacyCustomRule, l1 *domain.L1HardGates) {
	switch strings.ToUpper(id) {
	case "CNSUB":
		l1.RequireChineseSub = true
	case "CNVOI":
		l1.RequireMandarin = true
	case "FREE":
		l1.RequireFreeleech = true
	default:
		if cr, ok := customMap[strings.ToUpper(id)]; ok {
			if strings.TrimSpace(cr.Exclude) != "" {
				l1.ExcludePatterns = appendUniqueStr(l1.ExcludePatterns, strings.TrimSpace(cr.Exclude))
			}
			if cr.Seeders != "" {
				if n, err := strconv.Atoi(strings.TrimSpace(cr.Seeders)); err == nil && n > l1.MinSeeders {
					l1.MinSeeders = n
				}
			}
			if cr.DownloadVolumeFactor != nil && *cr.DownloadVolumeFactor == 0 {
				l1.RequireFreeleech = true
			}
			if cr.SizeRange != "" {
				minGB, maxGB := parseLegacySizeRangeToGB(cr.SizeRange)
				if minGB > 0 {
					l1.MinSizeGBPerEpisode = minGB
				}
				if maxGB > 0 {
					l1.MaxSizeGBPerEpisode = maxGB
				}
			}
		}
	}
}

func assignIDToL2Tier(id string, customMap map[string]LegacyCustomRule, tier *domain.L2QualityTier) {
	switch strings.ToUpper(id) {
	case "4K", "2160P":
		tier.Resolutions = appendUniqueStr(tier.Resolutions, "2160p")
	case "1080P":
		tier.Resolutions = appendUniqueStr(tier.Resolutions, "1080p")
	case "720P":
		tier.Resolutions = appendUniqueStr(tier.Resolutions, "720p")
	case "BLU":
		tier.Sources = appendUniqueStr(tier.Sources, "BLU")
	case "BLURAY":
		tier.Sources = appendUniqueStr(tier.Sources, "BLURAY")
	case "REMUX":
		tier.Sources = appendUniqueStr(tier.Sources, "REMUX")
	case "WEBDL":
		tier.Sources = appendUniqueStr(tier.Sources, "WEBDL")
	case "H265":
		tier.VideoCodecs = appendUniqueStr(tier.VideoCodecs, "H265")
	case "H264":
		tier.VideoCodecs = appendUniqueStr(tier.VideoCodecs, "H264")
	case "DVP8", "DVP7", "DVP5", "DOLBY", "HDR", "SDR":
		tier.Dynamic = appendUniqueStr(tier.Dynamic, strings.ToUpper(id))
	default:
		if cr, ok := customMap[strings.ToUpper(id)]; ok && strings.TrimSpace(cr.Include) != "" && tier.MatchRegex == "" {
			tier.MatchRegex = strings.TrimSpace(cr.Include)
		}
	}
}

func buildL3WeightFromID(id string, weight int, customMap map[string]LegacyCustomRule) (domain.L3WeightRule, bool) {
	up := strings.ToUpper(id)
	builtinMap := map[string][2]string{
		"DVP8":    {"dvp8", "杜比视界 P8"},
		"DVP7":    {"dvp7", "杜比视界 P7"},
		"DVP5":    {"dvp5", "杜比视界 P5"},
		"DOLBY":   {"dolby", "杜比视界"},
		"HDR":     {"hdr", "HDR"},
		"SPECSUB": {"effect_sub", "特效字幕"},
		"CNSUB":   {"chinese_sub", "中文字幕"},
		"CNVOI":   {"mandarin", "国语配音"},
		"HKVOI":   {"cantonese", "粤语配音"},
		"ATMOS":   {"atmos", "杜比全景声"},
		"GZ":      {"official", "官种"},
		"FREE":    {"freeleech", "免费"},
		"60FPS":   {"60fps", "60FPS 高帧率"},
		"3D":      {"3d", "3D"},
		"REMUX":   {"remux", "REMUX"},
	}
	if meta, ok := builtinMap[up]; ok {
		return domain.L3WeightRule{
			ID:      "mig_" + strings.ToLower(up),
			Label:   meta[1],
			Feature: meta[0],
			Weight:  weight,
		}, true
	}
	if cr, ok := customMap[up]; ok && strings.TrimSpace(cr.Include) != "" {
		lbl := cr.Name
		if lbl == "" {
			lbl = cr.ID
		}
		return domain.L3WeightRule{
			ID:     "mig_custom_" + strings.ToLower(cr.ID),
			Label:  lbl,
			Regex:  strings.TrimSpace(cr.Include),
			Weight: weight,
		}, true
	}
	return domain.L3WeightRule{}, false
}

func upsertL3Weight(list *[]domain.L3WeightRule, item domain.L3WeightRule) {
	for i := range *list {
		if (*list)[i].Feature == item.Feature && (*list)[i].Regex == item.Regex {
			(*list)[i].Weight = item.Weight
			return
		}
	}
	*list = append(*list, item)
}

func parseLegacySizeRangeToGB(expr string) (minGB, maxGB float64) {
	// 存量 size_range 默认单位 MB，支持 "100-400"、"2G-10G"、">500M"、"<5G"
	s := strings.TrimSpace(expr)
	if s == "" {
		return 0, 0
	}
	if strings.HasPrefix(s, ">=") || strings.HasPrefix(s, ">") {
		return parseSingleSizeGB(strings.TrimLeft(s, ">=")), 0
	}
	if strings.HasPrefix(s, "<=") || strings.HasPrefix(s, "<") {
		return 0, parseSingleSizeGB(strings.TrimLeft(s, "<="))
	}
	parts := strings.Split(s, "-")
	if len(parts) == 2 {
		return parseSingleSizeGB(parts[0]), parseSingleSizeGB(parts[1])
	}
	return parseSingleSizeGB(s), 0
}

func parseSingleSizeGB(tok string) float64 {
	t := strings.ToUpper(strings.TrimSpace(tok))
	if t == "" {
		return 0
	}
	mult := 1.0 / 1024.0 // 默认 MB -> GB
	switch {
	case strings.HasSuffix(t, "TB") || strings.HasSuffix(t, "T"):
		mult = 1024.0
		t = strings.TrimRight(t, "TB")
	case strings.HasSuffix(t, "GB") || strings.HasSuffix(t, "G"):
		mult = 1.0
		t = strings.TrimRight(t, "GB")
	case strings.HasSuffix(t, "MB") || strings.HasSuffix(t, "M"):
		mult = 1.0 / 1024.0
		t = strings.TrimRight(t, "MB")
	case strings.HasSuffix(t, "KB") || strings.HasSuffix(t, "K"):
		mult = 1.0 / (1024.0 * 1024.0)
		t = strings.TrimRight(t, "KB")
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
	if err != nil || v <= 0 {
		return 0
	}
	return v * mult
}

func appendUniqueStr(xs []string, item string) []string {
	for _, x := range xs {
		if strings.EqualFold(x, item) {
			return xs
		}
	}
	return append(xs, item)
}

func decodeAnyJSON(raw any, dst any) error {
	if raw == nil {
		return nil
	}
	if b, ok := raw.([]byte); ok {
		return json.Unmarshal(b, dst)
	}
	if s, ok := raw.(string); ok {
		return json.Unmarshal([]byte(s), dst)
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, dst)
}

// =========================================================================
// 存量规则布尔表达式递归下降解析器（严格遵循优先级：! > & > |，支持括号）
// =========================================================================

type boolExprKind int

const (
	exprIdent boolExprKind = iota
	exprNot
	exprAnd
	exprOr
)

type boolExpr struct {
	kind  boolExprKind
	ident string
	left  *boolExpr
	right *boolExpr
}

type ruleTokKind int

const (
	rtEOF ruleTokKind = iota
	rtIdent
	rtNot
	rtAnd
	rtOr
	rtLParen
	rtRParen
)

type ruleTok struct {
	kind ruleTokKind
	text string
}

func tokenizeBoolRule(s string) ([]ruleTok, error) {
	var toks []ruleTok
	i := 0
	for i < len(s) {
		c := s[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			i++
			continue
		}
		switch c {
		case '!':
			toks = append(toks, ruleTok{kind: rtNot, text: "!"})
			i++
		case '&':
			toks = append(toks, ruleTok{kind: rtAnd, text: "&"})
			i++
		case '|':
			toks = append(toks, ruleTok{kind: rtOr, text: "|"})
			i++
		case '(':
			toks = append(toks, ruleTok{kind: rtLParen, text: "("})
			i++
		case ')':
			toks = append(toks, ruleTok{kind: rtRParen, text: ")"})
			i++
		default:
			j := i
			for j < len(s) && !strings.ContainsRune(" \t\n\r!&|()", rune(s[j])) {
				j++
			}
			toks = append(toks, ruleTok{kind: rtIdent, text: s[i:j]})
			i = j
		}
	}
	toks = append(toks, ruleTok{kind: rtEOF})
	return toks, nil
}

type boolRuleParser struct {
	toks []ruleTok
	pos  int
}

func parseBoolRuleExpr(s string) (*boolExpr, error) {
	toks, err := tokenizeBoolRule(s)
	if err != nil {
		return nil, err
	}
	p := &boolRuleParser{toks: toks}
	node, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	if p.peek().kind != rtEOF {
		return nil, fmt.Errorf("未预期的多余标记: %s", p.peek().text)
	}
	return node, nil
}

func (p *boolRuleParser) peek() ruleTok { return p.toks[p.pos] }
func (p *boolRuleParser) next() ruleTok { t := p.toks[p.pos]; p.pos++; return t }

func (p *boolRuleParser) parseOr() (*boolExpr, error) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == rtOr {
		p.next()
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		left = &boolExpr{kind: exprOr, left: left, right: right}
	}
	return left, nil
}

func (p *boolRuleParser) parseAnd() (*boolExpr, error) {
	left, err := p.parseNot()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == rtAnd {
		p.next()
		right, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		left = &boolExpr{kind: exprAnd, left: left, right: right}
	}
	return left, nil
}

func (p *boolRuleParser) parseNot() (*boolExpr, error) {
	if p.peek().kind == rtNot {
		p.next()
		inner, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		return &boolExpr{kind: exprNot, left: inner}, nil
	}
	return p.parseAtom()
}

func (p *boolRuleParser) parseAtom() (*boolExpr, error) {
	t := p.next()
	switch t.kind {
	case rtIdent:
		return &boolExpr{kind: exprIdent, ident: t.text}, nil
	case rtLParen:
		inner, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		if p.next().kind != rtRParen {
			return nil, fmt.Errorf("缺少右括号")
		}
		return inner, nil
	default:
		return nil, fmt.Errorf("非法规则表达式标记: %q", t.text)
	}
}

func collectExprFacts(e *boolExpr, negated bool, posIDs, negIDs *map[string]struct{}, orGroups *[][]string) {
	if e == nil {
		return
	}
	switch e.kind {
	case exprIdent:
		id := strings.ToUpper(e.ident)
		if negated {
			(*negIDs)[id] = struct{}{}
		} else {
			(*posIDs)[id] = struct{}{}
		}
	case exprNot:
		collectExprFacts(e.left, !negated, posIDs, negIDs, orGroups)
	case exprAnd:
		if !negated {
			collectExprFacts(e.left, false, posIDs, negIDs, orGroups)
			collectExprFacts(e.right, false, posIDs, negIDs, orGroups)
		} else {
			// !(A & B) = !A | !B，降为 OR 组，不作为硬性必禁
		}
	case exprOr:
		if negated {
			// !(A | B) = !A & !B（德摩根律，两项都必须否定！）
			collectExprFacts(e.left, true, posIDs, negIDs, orGroups)
			collectExprFacts(e.right, true, posIDs, negIDs, orGroups)
		} else {
			var flat []string
			collectFlatOrIdents(e, &flat)
			if len(flat) > 0 {
				*orGroups = append(*orGroups, flat)
			}
		}
	}
}

func collectFlatOrIdents(e *boolExpr, out *[]string) {
	if e == nil {
		return
	}
	switch e.kind {
	case exprIdent:
		*out = append(*out, strings.ToUpper(e.ident))
	case exprOr:
		collectFlatOrIdents(e.left, out)
		collectFlatOrIdents(e.right, out)
	}
}
