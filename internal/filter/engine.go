package filter

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

const bytesPerGiB = 1024.0 * 1024.0 * 1024.0

// Engine 是 MoviePilot-Neo-Go 单一现代三层过滤洗版引擎（L1 硬门槛 + L2 品质分档 + L3 特征权重打分），
// 完整实现 L0 domain.TorrentFilter 接口，并支持与 CustomFilterRules 原子规则库实时热联动。
type Engine struct {
	mu              sync.RWMutex
	profiles        map[string]domain.StructuredFilterProfile
	profileOrder    []string
	customRules     map[string]domain.CustomFilterRule
	sceneRuleGroups map[string][]string // search | subscribe | best_version
}

// NewEngine 创建三层过滤洗版引擎，并加载初始规则组集合。
func NewEngine(profiles []domain.StructuredFilterProfile) *Engine {
	e := &Engine{
		profiles:        make(map[string]domain.StructuredFilterProfile, len(profiles)),
		customRules:     make(map[string]domain.CustomFilterRule),
		sceneRuleGroups: make(map[string][]string),
	}
	e.SetProfiles(profiles)
	return e
}

// SetSceneRuleGroups 原子更新某个业务场景（search / subscribe / best_version）的全局有序规则组列表。
func (e *Engine) SetSceneRuleGroups(scene string, names []string) {
	key := strings.ToLower(strings.TrimSpace(scene))
	if key == "" {
		return
	}
	cleaned := make([]string, 0, len(names))
	seen := make(map[string]struct{}, len(names))
	for _, n := range names {
		n = strings.TrimSpace(n)
		if n == "" {
			continue
		}
		if _, dup := seen[n]; dup {
			continue
		}
		seen[n] = struct{}{}
		cleaned = append(cleaned, n)
	}
	e.mu.Lock()
	if e.sceneRuleGroups == nil {
		e.sceneRuleGroups = make(map[string][]string)
	}
	e.sceneRuleGroups[key] = cleaned
	e.mu.Unlock()
}

// SetCustomRules 原子替换全量自定义规则库（支持热更新免重启，供 L1/L2/L3 规则组联动引用）。
func (e *Engine) SetCustomRules(rules []domain.CustomFilterRule) {
	m := make(map[string]domain.CustomFilterRule, len(rules))
	for _, r := range rules {
		if id := strings.TrimSpace(r.ID); id != "" {
			r.ID = id
			m[id] = r
		}
	}
	e.mu.Lock()
	e.customRules = m
	e.mu.Unlock()
}

// ListCustomRules 返回所有已注册的自定义原子规则。
func (e *Engine) ListCustomRules() []domain.CustomFilterRule {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]domain.CustomFilterRule, 0, len(e.customRules))
	for _, r := range e.customRules {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func (e *Engine) snapshotCustomRules() map[string]domain.CustomFilterRule {
	e.mu.RLock()
	defer e.mu.RUnlock()
	if len(e.customRules) == 0 {
		return nil
	}
	cp := make(map[string]domain.CustomFilterRule, len(e.customRules))
	for k, v := range e.customRules {
		cp[k] = v
	}
	return cp
}

// SetProfiles 原子替换全量结构化规则组（保留用户排列顺序，支持热更新免重启）。
func (e *Engine) SetProfiles(profiles []domain.StructuredFilterProfile) {
	m := make(map[string]domain.StructuredFilterProfile, len(profiles))
	order := make([]string, 0, len(profiles))
	for _, p := range profiles {
		if name := strings.TrimSpace(p.Name); name != "" {
			if _, exists := m[name]; !exists {
				order = append(order, name)
			}
			p.Name = name
			m[name] = p
		}
	}
	e.mu.Lock()
	e.profiles = m
	e.profileOrder = order
	e.mu.Unlock()
}

// UpsertProfile 新增或更新单条三层规则组。
func (e *Engine) UpsertProfile(p domain.StructuredFilterProfile) {
	name := strings.TrimSpace(p.Name)
	if name == "" {
		return
	}
	p.Name = name
	e.mu.Lock()
	if _, exists := e.profiles[name]; !exists {
		e.profileOrder = append(e.profileOrder, name)
	}
	e.profiles[name] = p
	e.mu.Unlock()
}

// GetProfile 按名称查询规则组。
func (e *Engine) GetProfile(name string) (domain.StructuredFilterProfile, bool) {
	e.mu.RLock()
	p, ok := e.profiles[name]
	e.mu.RUnlock()
	return p, ok
}

// ListProfiles 返回所有已注册的规则组。
func (e *Engine) ListProfiles() []domain.StructuredFilterProfile {
	e.mu.RLock()
	defer e.mu.RUnlock()
	out := make([]domain.StructuredFilterProfile, 0, len(e.profiles))
	for _, p := range e.profiles {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// DefaultStructuredProfile 返回内置通用默认三层过滤规则组，确保零配置或未指定 rule_group 时
// 仍能对每条真实搜索种子产出完整的 L1/L2/L3 FilterDecision 与 FilterTrace 透明账单。
func DefaultStructuredProfile() domain.StructuredFilterProfile {
	return domain.StructuredFilterProfile{
		Name:        "default",
		Description: "内置通用三层过滤与洗版默认规则组",
		Enabled:     true,
		L1: domain.L1HardGates{
			BlockedSources: []string{"CAM", "TS"},
		},
		L2Tiers: []domain.L2QualityTier{
			{Name: "Tier 0: 4K REMUX", Resolutions: []string{"2160p"}, Sources: []string{"REMUX"}},
			{Name: "Tier 1: 4K BluRay/WEB", Resolutions: []string{"2160p"}, Sources: []string{"BluRay", "WEB-DL", "WebRip"}},
			{Name: "Tier 2: 1080p BluRay/REMUX", Resolutions: []string{"1080p"}, Sources: []string{"REMUX", "BluRay", "BDRIP"}},
			{Name: "Tier 3: 1080p WEB-DL", Resolutions: []string{"1080p"}, Sources: []string{"WEB-DL", "WebRip", "HDTV"}},
			{Name: "Tier 4: 通用标准档"},
		},
		L3Weights: []domain.L3WeightRule{
			{ID: "dvp8", Label: "杜比视界 P8", Feature: "dvp8", Weight: 20},
			{ID: "hdr10p", Label: "HDR10+", Feature: "hdr10p", Weight: 15},
			{ID: "hdr", Label: "HDR 高动态范围", Feature: "hdr", Weight: 10},
			{ID: "effect_sub", Label: "特效字幕", Feature: "effect_sub", Weight: 15},
			{ID: "chinese_sub", Label: "中文字幕", Feature: "chinese_sub", Weight: 10},
			{ID: "mandarin", Label: "国语音轨", Feature: "mandarin", Weight: 8},
			{ID: "cantonese", Label: "粤语音轨", Feature: "cantonese", Weight: 6},
			{ID: "atmos", Label: "杜比全景声", Feature: "atmos", Weight: 8},
			{ID: "official", Label: "官方压制组", Feature: "official", Weight: 12},
			{ID: "freeleech", Label: "免费促销", Feature: "freeleech", Weight: 10},
			{ID: "seeders_10", Label: "高活跃做种(>=10)", Feature: "seeders>=10", Weight: 6},
			{ID: "groups", Label: "知名制作组", Regex: `(?i)(?:WiKi|FRDS|ADWeb|UBWEB|HDSWEB|CHDWEB|LoliHouse|VCB-Studio|Nekomoe|ANi|SubsPlease)`, Weight: 12},
		},
		UpgradeMinDelta: 15,
	}
}

func isSpecializedProfileName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "动画", "动漫", "动画电影", "华语电影", "外语电影", "现场", "日番", "国漫", "欧美漫",
		"国产剧", "国产剧与综艺", "欧美剧", "日韩剧", "外语剧集", "电影", "电视剧", "剧集", "综艺", "纪录片", "记录片",
		"anime", "movie", "tv", "variety", "documentary":
		return true
	default:
		return false
	}
}

func isPreFilterProfile(p domain.StructuredFilterProfile) bool {
	if p.IsPreFilter {
		return true
	}
	if strings.TrimSpace(p.Category) != "" {
		return false
	}
	switch strings.TrimSpace(p.Name) {
	case "全局前置", "前置过滤", "剧集前置":
		return true
	default:
		return false
	}
}

func normalizeProfileMediaType(raw string) domain.MediaType {
	t := strings.TrimSpace(raw)
	if t == "" {
		return ""
	}
	return domain.NormalizeMediaType(t)
}

func matchProfileMediaType(p domain.StructuredFilterProfile, target domain.MediaType) bool {
	pType := normalizeProfileMediaType(p.MediaType)
	if pType == "" {
		return true
	}
	if target == "" {
		return false
	}
	return pType == domain.NormalizeMediaType(string(target))
}

func matchProfileCategory(p domain.StructuredFilterProfile, targetCategory string) bool {
	target := strings.TrimSpace(targetCategory)
	if target == "" {
		return false
	}
	for _, cat := range domain.SplitProfileCategories(p.Category) {
		if strings.EqualFold(cat, target) {
			return true
		}
	}
	return false
}

func (e *Engine) orderedEnabledProfilesLocked(orderedNames []string) []domain.StructuredFilterProfile {
	out := make([]domain.StructuredFilterProfile, 0, len(e.profiles))
	seen := make(map[string]struct{}, len(e.profiles))
	if len(orderedNames) > 0 {
		for _, rawName := range orderedNames {
			name := strings.TrimSpace(rawName)
			if name == "" {
				continue
			}
			if _, dup := seen[name]; dup {
				continue
			}
			if p, ok := e.profiles[name]; ok && p.Enabled {
				seen[name] = struct{}{}
				out = append(out, p)
			}
		}
		return out
	}
	for _, name := range e.profileOrder {
		if _, dup := seen[name]; dup {
			continue
		}
		if p, ok := e.profiles[name]; ok && p.Enabled {
			seen[name] = struct{}{}
			out = append(out, p)
		}
	}
	if len(out) < len(e.profiles) {
		names := make([]string, 0, len(e.profiles))
		for k := range e.profiles {
			if _, ok := seen[k]; !ok {
				names = append(names, k)
			}
		}
		sort.Strings(names)
		for _, k := range names {
			if p := e.profiles[k]; p.Enabled {
				out = append(out, p)
			}
		}
	}
	return out
}

func (e *Engine) collectPreFiltersLocked(pool []domain.StructuredFilterProfile, mediaType domain.MediaType, excludeName string) []domain.StructuredFilterProfile {
	var pres []domain.StructuredFilterProfile
	for _, p := range pool {
		if !p.Enabled || p.Name == excludeName {
			continue
		}
		if !isPreFilterProfile(p) {
			continue
		}
		if mediaType != "" && !matchProfileMediaType(p, mediaType) {
			continue
		}
		// 若无媒体上下文，仅叠加真正全媒体适用的前置组（不把「剧集前置」误叠到未指定类型的场景）
		if mediaType == "" && normalizeProfileMediaType(p.MediaType) != "" {
			continue
		}
		pres = append(pres, p)
	}
	return pres
}

func (e *Engine) resolveProfilesForMedia(name string, mediaCtx domain.FilterMediaContext) ([]domain.StructuredFilterProfile, domain.StructuredFilterProfile, bool) {
	trimmed := strings.TrimSpace(name)
	// 支持把逗号分隔多规则组串透传进 OrderedRuleNames
	ordered := append([]string(nil), mediaCtx.OrderedRuleNames...)
	if strings.Contains(trimmed, ",") {
		for _, part := range strings.Split(trimmed, ",") {
			if s := strings.TrimSpace(part); s != "" {
				ordered = append(ordered, s)
			}
		}
		trimmed = ""
	}
	isBuiltin4KAlias := trimmed == "默认 4K 洗版" || trimmed == "默认4K洗版"
	isExplicitDefault := trimmed == "" || strings.EqualFold(trimmed, "default") || trimmed == "默认"

	e.mu.RLock()
	defer e.mu.RUnlock()

	if len(ordered) == 0 && strings.TrimSpace(mediaCtx.Scene) != "" {
		if sceneNames := e.sceneRuleGroups[strings.ToLower(strings.TrimSpace(mediaCtx.Scene))]; len(sceneNames) > 0 {
			ordered = append([]string(nil), sceneNames...)
		}
	}

	// 1. 显式指定单个规则组名（如单订阅手选 "日番" 或 PK 模拟）
	if !isExplicitDefault {
		if p, ok := e.profiles[trimmed]; ok {
			if isPreFilterProfile(p) {
				return nil, p, true
			}
			// 若存在显式标记 IsPreFilter=true 的全局/同类型前置组，自动串联在其 L1 之前（不影响未设 IsPreFilter 的旧单测）
			targetType := mediaCtx.MediaType
			if targetType == "" {
				targetType = normalizeProfileMediaType(p.MediaType)
			}
			allEnabled := e.orderedEnabledProfilesLocked(ordered)
			var explicitPres []domain.StructuredFilterProfile
			for _, cand := range allEnabled {
				if cand.Name == p.Name || !cand.IsPreFilter {
					continue
				}
				if targetType != "" && !matchProfileMediaType(cand, targetType) {
					continue
				}
				if targetType == "" && normalizeProfileMediaType(cand.MediaType) != "" {
					continue
				}
				explicitPres = append(explicitPres, cand)
			}
			return explicitPres, p, true
		}
		if isBuiltin4KAlias {
			return nil, DefaultStructuredProfile(), true
		}
		return nil, domain.StructuredFilterProfile{}, false
	}

	// 2. 自动按媒体类型 + 二级分类路由（优先走 ordered 候选池，否则走引擎全部启用组）
	pool := e.orderedEnabledProfilesLocked(ordered)
	// 若全局列表配置了但全部无效，回落到引擎全部启用组
	if len(pool) == 0 && len(ordered) > 0 {
		pool = e.orderedEnabledProfilesLocked(nil)
	}

	mtype := mediaCtx.MediaType
	cat := strings.TrimSpace(mediaCtx.Category)
	preFilters := e.collectPreFiltersLocked(pool, mtype, "")

	// 2a. 媒体类型匹配 + 二级分类精确命中（支持逗号多分类，如 "欧美剧,日韩剧,欧美漫,纪录片"）
	if cat != "" {
		for _, p := range pool {
			if isPreFilterProfile(p) {
				continue
			}
			if mtype != "" && normalizeProfileMediaType(p.MediaType) != "" && !matchProfileMediaType(p, mtype) {
				continue
			}
			if matchProfileCategory(p, cat) {
				return preFilters, p, true
			}
		}
		// 2b. 兼容仅靠名称精确等于二级分类的组（如旧数据未填 category 字段但组名正好是 "日番"）
		for _, p := range pool {
			if isPreFilterProfile(p) {
				continue
			}
			if strings.EqualFold(p.Name, cat) {
				return preFilters, p, true
			}
		}
	}

	// 2c. 按媒体类型匹配未限定二级分类的通用大类组（或显式默认名）
	if mtype != "" {
		for _, p := range pool {
			if isPreFilterProfile(p) {
				continue
			}
			if normalizeProfileMediaType(p.MediaType) == domain.NormalizeMediaType(string(mtype)) && strings.TrimSpace(p.Category) == "" {
				return preFilters, p, true
			}
		}
	}

	// 2d. 显式默认别名
	for _, alias := range []string{"default", "Default", "DEFAULT", "默认", "默认 4K 洗版", "默认4K洗版"} {
		if p, ok := e.profiles[alias]; ok && p.Enabled && !isPreFilterProfile(p) {
			return preFilters, p, true
		}
	}

	// 2e. 首个未绑定特定媒体类型/分类且非专类、非前置的已启用通用规则组
	for _, p := range pool {
		if isPreFilterProfile(p) {
			continue
		}
		if strings.TrimSpace(p.MediaType) != "" || strings.TrimSpace(p.Category) != "" || isSpecializedProfileName(p.Name) {
			continue
		}
		return preFilters, p, true
	}

	// 2f. 若只有专类组（例如 7 大类 + 1 前置）且未提供分类信息，回落内置 DefaultStructuredProfile（仍叠加前置门禁！）
	return preFilters, DefaultStructuredProfile(), true
}

// Evaluate 实现 domain.TorrentFilter 接口：按指定规则组名评估单个候选种子（自动携带当前自定义规则库与前置门禁）。
func (e *Engine) Evaluate(ctx context.Context, profileName string, parsed *domain.ParsedMedia, torrent *domain.TorrentInfo) (*domain.FilterDecision, error) {
	return e.EvaluateForMedia(ctx, profileName, domain.FilterMediaContext{}, parsed, torrent)
}

// EvaluateForMedia 实现 domain.MediaAwareTorrentFilter：
// 自动串联适用前置门禁 L1（如「全局前置」）并按媒体类型/二级分类路由至对应大类规则组完成 L1-L3 评分。
func (e *Engine) EvaluateForMedia(_ context.Context, profileName string, mediaCtx domain.FilterMediaContext, parsed *domain.ParsedMedia, torrent *domain.TorrentInfo) (*domain.FilterDecision, error) {
	preFilters, primary, ok := e.resolveProfilesForMedia(profileName, mediaCtx)
	if !ok {
		return nil, fmt.Errorf("未找到过滤规则组: %s", profileName)
	}
	dec := EvaluateProfileChainWithRules(preFilters, primary, parsed, torrent, e.snapshotCustomRules())
	return &dec, nil
}

// SimulatePK 使用引擎内置的最新自定义规则库与适用前置门禁执行多候选对比评分。
func (e *Engine) SimulatePK(profile domain.StructuredFilterProfile, candidates []RankedCandidate) []RankedCandidate {
	var preFilters []domain.StructuredFilterProfile
	if !isPreFilterProfile(profile) {
		targetType := normalizeProfileMediaType(profile.MediaType)
		e.mu.RLock()
		pool := e.orderedEnabledProfilesLocked(nil)
		for _, p := range pool {
			if p.Name == profile.Name || !p.IsPreFilter {
				continue
			}
			if targetType != "" && !matchProfileMediaType(p, targetType) {
				continue
			}
			if targetType == "" && normalizeProfileMediaType(p.MediaType) != "" {
				continue
			}
			preFilters = append(preFilters, p)
		}
		e.mu.RUnlock()
	}
	return SimulatePKWithChainAndRules(preFilters, profile, candidates, e.snapshotCustomRules())
}

// RankedCandidate 用于规则 PK 模拟器与搜索排序结果展示。
type RankedCandidate struct {
	Index    int                   `json:"index"`
	Torrent  *domain.TorrentInfo   `json:"torrent"`
	Parsed   *domain.ParsedMedia   `json:"parsed,omitempty"`
	Decision domain.FilterDecision `json:"decision"`
}

// SimulatePK 对多个候选种子执行同一规则组的三层评分，并按 EncodedPriority 降序排列返回透明账单。
func SimulatePK(profile domain.StructuredFilterProfile, candidates []RankedCandidate) []RankedCandidate {
	return SimulatePKWithRules(profile, candidates, nil)
}

// SimulatePKWithRules 携带自定义规则库对多个候选种子执行三层评分与排序。
func SimulatePKWithRules(profile domain.StructuredFilterProfile, candidates []RankedCandidate, customRules map[string]domain.CustomFilterRule) []RankedCandidate {
	return SimulatePKWithChainAndRules(nil, profile, candidates, customRules)
}

// SimulatePKWithChainAndRules 携带前置门禁组与自定义规则库对多个候选种子执行三层评分与排序。
func SimulatePKWithChainAndRules(preFilters []domain.StructuredFilterProfile, profile domain.StructuredFilterProfile, candidates []RankedCandidate, customRules map[string]domain.CustomFilterRule) []RankedCandidate {
	out := make([]RankedCandidate, len(candidates))
	for i, c := range candidates {
		c.Index = i
		c.Decision = EvaluateProfileChainWithRules(preFilters, profile, c.Parsed, c.Torrent, customRules)
		out[i] = c
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Decision.Passed != out[j].Decision.Passed {
			return out[i].Decision.Passed
		}
		if out[i].Decision.EncodedPriority != out[j].Decision.EncodedPriority {
			return out[i].Decision.EncodedPriority > out[j].Decision.EncodedPriority
		}
		ti, tj := 0, 0
		if out[i].Torrent != nil {
			ti = out[i].Torrent.Seeders
		}
		if out[j].Torrent != nil {
			tj = out[j].Torrent.Seeders
		}
		return ti > tj
	})
	return out
}

// EvaluateProfile 对单条候选执行完整「L1 硬门槛 → L2 品质分档 → L3 特征权重打分」并生成 FilterTrace 透明账单。
func EvaluateProfile(profile domain.StructuredFilterProfile, parsed *domain.ParsedMedia, torrent *domain.TorrentInfo) domain.FilterDecision {
	return EvaluateProfileWithRules(profile, parsed, torrent, nil)
}

// EvaluateProfileWithRules 携带自定义规则库对单条候选执行完整 L1-L3 评估与自定义规则联动。
func EvaluateProfileWithRules(profile domain.StructuredFilterProfile, parsed *domain.ParsedMedia, torrent *domain.TorrentInfo, customRules map[string]domain.CustomFilterRule) domain.FilterDecision {
	return EvaluateProfileChainWithRules(nil, profile, parsed, torrent, customRules)
}

// EvaluateProfileChainWithRules 先依次执行全部前置门禁组（preFilters）的 L1 硬门槛，全部放行后再用主规则组（profile）执行完整 L1-L3 评估。
func EvaluateProfileChainWithRules(preFilters []domain.StructuredFilterProfile, profile domain.StructuredFilterProfile, parsed *domain.ParsedMedia, torrent *domain.TorrentInfo, customRules map[string]domain.CustomFilterRule) domain.FilterDecision {
	var pm domain.ParsedMedia
	if parsed != nil {
		pm = *parsed
	}
	var ti domain.TorrentInfo
	if torrent != nil {
		ti = *torrent
	}

	title := ti.Title
	if title == "" {
		title = pm.OrgString
	}
	desc := ti.Description
	if desc == "" {
		desc = pm.Subtitle
	}
	combined := strings.TrimSpace(title + " " + desc)

	// 预先计算两阶段零回溯 DV Profile 判别（严格联动 NegatedFeatures）
	dvProfile := ClassifyDVProfile(title, desc, pm.Negated)

	dec := domain.FilterDecision{
		TierCount: max(len(profile.L2Tiers), 1),
	}

	// =========================================================================
	// 0. 公共前置门禁串联叠加（仅执行各前置组的 L1 红线，任一未过即淘汰）
	// =========================================================================
	for _, pre := range preFilters {
		passed, preTraces, rejectReason := evaluateL1HardGates(pre.L1, pm, ti, dvProfile, combined, customRules, "前置["+pre.Name+"] ")
		dec.Traces = append(dec.Traces, preTraces...)
		if !passed {
			dec.Passed = false
			dec.RejectReason = fmt.Sprintf("[%s] %s", pre.Name, rejectReason)
			return dec
		}
	}

	// =========================================================================
	// L1 主规则组硬门槛（全部满足方可通过，命中任意红线立即淘汰）
	// =========================================================================
	l1Passed, l1Traces, l1Reason := evaluateL1HardGates(profile.L1, pm, ti, dvProfile, combined, customRules, "")
	dec.Traces = append(dec.Traces, l1Traces...)
	if !l1Passed {
		dec.Passed = false
		dec.RejectReason = l1Reason
		return dec
	}

	// =========================================================================
	// L2 品质分档（按数组顺位 Tier 0 > Tier 1 > ...，未入档即淘汰）
	// =========================================================================
	tierIdx := -1
	tierName := "默认档"
	if len(profile.L2Tiers) == 0 {
		tierIdx = 0
		dec.TierCount = 1
	} else {
		for idx, tier := range profile.L2Tiers {
			if matchL2Tier(tier, pm, ti, dvProfile, combined, customRules) {
				tierIdx = idx
				tierName = tier.Name
				if tierName == "" {
					tierName = fmt.Sprintf("Tier %d", idx+1)
				}
				break
			}
		}
		if tierIdx < 0 {
			dec.Passed = false
			dec.RejectReason = "未命中任何 L2 品质分档"
			dec.Traces = append(dec.Traces, domain.FilterTraceItem{
				Layer: "L2", RuleID: "l2_no_tier", Label: "L2 品质分档", Passed: false, Reason: dec.RejectReason,
			})
			return dec
		}
	}

	dec.TierIndex = tierIdx
	dec.TierName = tierName
	dec.Traces = append(dec.Traces, domain.FilterTraceItem{
		Layer:  "L2",
		RuleID: fmt.Sprintf("l2_tier_%d", tierIdx),
		Label:  "命中品质档位: " + tierName,
		Passed: true,
	})

	// =========================================================================
	// L3 特征权重打分器（内置标准特征 + 高级自定义正则加扣分）
	// =========================================================================
	l3Score := 0
	for i, w := range profile.L3Weights {
		ruleID := w.ID
		if ruleID == "" {
			ruleID = fmt.Sprintf("l3_%d", i)
		}
		label := w.Label
		if label == "" {
			label = w.Feature
			if label == "" {
				label = w.Regex
			}
		}

		matched := false
		var matchErr error
		linkedRuleID := strings.TrimSpace(w.RuleID)
		if linkedRuleID == "" && strings.HasPrefix(strings.ToLower(strings.TrimSpace(w.Feature)), "rule:") {
			linkedRuleID = strings.TrimSpace(strings.TrimSpace(w.Feature)[len("rule:"):])
		}
		if linkedRuleID != "" {
			if rule, ok := customRules[linkedRuleID]; ok {
				matched, _ = matchCustomRule(rule, pm, ti, combined)
				if label == "" || strings.HasPrefix(strings.ToLower(label), "rule:") {
					label = firstNonEmptyRuleLabel(rule.Name, rule.ID)
				}
			}
		} else if w.Feature != "" {
			matched = matchL3Feature(w.Feature, pm, ti, dvProfile, combined)
		} else if w.Regex != "" {
			matched, matchErr = MatchSafeRegex(w.Regex, combined)
		}

		if matchErr != nil {
			dec.Traces = append(dec.Traces, domain.FilterTraceItem{
				Layer:  "L3",
				RuleID: ruleID,
				Label:  label,
				Delta:  0,
				Passed: false,
				Reason: "正则被安全守卫跳过: " + matchErr.Error(),
			})
			continue
		}
		if matched {
			l3Score += w.Weight
			dec.Traces = append(dec.Traces, domain.FilterTraceItem{
				Layer:  "L3",
				RuleID: ruleID,
				Label:  label,
				Delta:  w.Weight,
				Passed: true,
			})
		}
	}

	dec.Passed = true
	dec.L3Score = l3Score
	dec.EncodedPriority = domain.EncodePriority(dec.TierCount, dec.TierIndex, dec.L3Score)
	dec.TotalScore = dec.EncodedPriority
	return dec
}

// evaluateL1HardGates 执行单组 L1 硬门槛校验，供前置门禁组与主规则组共享复用。
func evaluateL1HardGates(
	l1 domain.L1HardGates,
	pm domain.ParsedMedia,
	ti domain.TorrentInfo,
	dvProfile DVProfile,
	combined string,
	customRules map[string]domain.CustomFilterRule,
	labelPrefix string,
) (bool, []domain.FilterTraceItem, string) {
	var traces []domain.FilterTraceItem
	reject := func(ruleID, label, reason string) (bool, []domain.FilterTraceItem, string) {
		traces = append(traces, domain.FilterTraceItem{
			Layer:  "L1",
			RuleID: ruleID,
			Label:  labelPrefix + label,
			Passed: false,
			Reason: reason,
		})
		return false, traces, reason
	}

	// 1. 分辨率黑名单
	if len(l1.BlockedResolutions) > 0 {
		res := normalizeResolution(pm.ResourcePix, combined)
		for _, blocked := range l1.BlockedResolutions {
			if matchResolutionToken(res, combined, blocked) {
				return reject("l1_blocked_res", "分辨率黑名单", fmt.Sprintf("命中禁用分辨率: %s", blocked))
			}
		}
	}

	// 2. 片源黑名单（如 CAM / TS / DVD / BLU / REMUX）
	if len(l1.BlockedSources) > 0 {
		for _, blocked := range l1.BlockedSources {
			if matchSourceToken(pm.ResourceType, combined, blocked) {
				return reject("l1_blocked_source", "片源黑名单", fmt.Sprintf("命中禁用片源: %s", blocked))
			}
		}
	}

	// 3. 动态范围红线：一键排除 DVP5（精准放行 DVP8 / DVP7 / Hybrid REMUX 灰区）
	if l1.BlockDVP5 && dvProfile == DVP5 {
		return reject("l1_block_dvp5", "排除杜比视界 P5", "识别为纯流媒体无 HDR 回退的 DVP5")
	}

	// 4. 站点红线：禁 H&R / 禁禁转 / 促销门槛 / 最低做种数
	if l1.BlockHitAndRun && ti.HitAndRun {
		return reject("l1_block_hr", "禁用 H&R", "种子标记为 H&R")
	}
	if l1.BlockNoRepost && hasNoRepostMarker(ti.Labels, combined) {
		return reject("l1_block_norepost", "禁用禁转", "种子标记为禁转/限转")
	}
	if l1.RequireFreeleech && !isFreeleech(ti) {
		return reject("l1_require_free", "仅限免费种", fmt.Sprintf("当前下载系数 %.2f，未满足免费门槛", ti.DownloadVolumeFactor))
	}
	if l1.MaxDownloadFactor > 0 && ti.DownloadVolumeFactor > l1.MaxDownloadFactor {
		return reject("l1_max_dl_factor", "促销系数门槛", fmt.Sprintf("下载系数 %.2f 超出上限 %.2f", ti.DownloadVolumeFactor, l1.MaxDownloadFactor))
	}
	if l1.MinSeeders > 0 && ti.Seeders < l1.MinSeeders {
		return reject("l1_min_seeders", "最低做种数", fmt.Sprintf("当前做种数 %d 低于门槛 %d", ti.Seeders, l1.MinSeeders))
	}

	// 5. 否定作用域联动硬门槛（中字 / 国语）
	if l1.RequireChineseSub {
		if pm.Negated.NoChineseSub {
			return reject("l1_negated_cnsub", "必含中字（否定拦截）", "标题或副标题明确声明不含中文字幕")
		}
		if !hasChineseSubFeature(pm, ti, combined) {
			return reject("l1_require_cnsub", "必含中字", "未检测到中文字幕特征")
		}
	}
	if l1.RequireMandarin {
		if pm.Negated.NoMandarin {
			return reject("l1_negated_mandarin", "必含国语（否定拦截）", "标题或副标题明确声明不含国语配音")
		}
		if !hasMandarinFeature(pm, ti, combined) {
			return reject("l1_require_mandarin", "必含国语", "未检测到国语配音特征")
		}
	}

	// 6. 内容变体护栏（默认正片拦衍生；配置 AllowVariants 消融放行；前置门禁若未单独放行则由主规则组判断或在此拦截）
	if pm.ContentVariant != domain.VariantMain && labelPrefix == "" {
		if !isVariantAllowed(string(pm.ContentVariant), l1.AllowVariants) {
			return reject("l1_variant_guard", "内容变体护栏", fmt.Sprintf("拦截衍生内容变体 [%s]（未在允许列表中）", pm.ContentVariant))
		}
	}

	// 7. 单集等效体积 GB/集（总字节 / 有效集数，绝不误杀整季合集）
	if (l1.MinSizeGBPerEpisode > 0 || l1.MaxSizeGBPerEpisode > 0) && ti.Size > 0 {
		epCount := pm.EffectiveEpisodeCount()
		gbPerEp := float64(ti.Size) / bytesPerGiB / float64(epCount)
		if l1.MinSizeGBPerEpisode > 0 && gbPerEp < l1.MinSizeGBPerEpisode {
			return reject("l1_min_size", "单集体积下限", fmt.Sprintf("单集等效 %.2f GB/集（%d 集）低于下限 %.2f GB/集", gbPerEp, epCount, l1.MinSizeGBPerEpisode))
		}
		if l1.MaxSizeGBPerEpisode > 0 && gbPerEp > l1.MaxSizeGBPerEpisode {
			return reject("l1_max_size", "单集体积上限", fmt.Sprintf("单集等效 %.2f GB/集（%d 集）超出上限 %.2f GB/集", gbPerEp, epCount, l1.MaxSizeGBPerEpisode))
		}
	}

	// 8. L1 自定义正则黑名单与必含正则（经 ReDoS 静态 AST 守卫 + 50ms 超时）
	for _, pat := range l1.ExcludePatterns {
		pat = strings.TrimSpace(pat)
		if pat == "" {
			continue
		}
		matched, err := MatchSafeRegex(pat, combined)
		if err != nil {
			traces = append(traces, domain.FilterTraceItem{
				Layer: "L1", RuleID: "l1_exclude_regex_invalid", Label: labelPrefix + "排除正则安全拦截",
				Passed: true, Reason: err.Error(),
			})
			continue
		}
		if matched {
			return reject("l1_exclude_regex", "排除正则命中", fmt.Sprintf("命中 L1 排除正则: %s", pat))
		}
	}
	for _, pat := range l1.IncludePatterns {
		pat = strings.TrimSpace(pat)
		if pat == "" {
			continue
		}
		matched, err := MatchSafeRegex(pat, combined)
		if err != nil {
			return reject("l1_include_regex_invalid", "必含正则安全拦截", err.Error())
		}
		if !matched {
			return reject("l1_include_regex", "必含正则未命中", fmt.Sprintf("未命中 L1 必含正则: %s", pat))
		}
	}

	// 9. L1 联动自定义规则（命中排除 / 必须命中）
	for _, rid := range l1.ExcludeRuleIDs {
		rid = strings.TrimSpace(rid)
		if rid == "" {
			continue
		}
		rule, ok := customRules[rid]
		if !ok {
			continue
		}
		if matchesExcludeCustomRule(rule, pm, ti, combined) {
			rName := firstNonEmptyRuleLabel(rule.Name, rule.ID)
			return reject("l1_exclude_rule_"+rid, "自定义规则排除", fmt.Sprintf("命中排除规则 [%s]", rName))
		}
	}
	for _, rid := range l1.IncludeRuleIDs {
		rid = strings.TrimSpace(rid)
		if rid == "" {
			continue
		}
		rule, ok := customRules[rid]
		if !ok {
			continue
		}
		if hit, why := matchCustomRule(rule, pm, ti, combined); !hit {
			rName := firstNonEmptyRuleLabel(rule.Name, rule.ID)
			reason := fmt.Sprintf("未命中必含自定义规则 [%s]", rName)
			if why != "" {
				reason += "（" + why + "）"
			}
			return reject("l1_include_rule_"+rid, "自定义规则必含门槛", reason)
		}
	}

	traces = append(traces, domain.FilterTraceItem{
		Layer: "L1", RuleID: "l1_all_passed", Label: labelPrefix + "L1 硬门槛全部通过", Passed: true,
	})
	return true, traces, ""
}

// =========================================================================
// L1 / L2 / L3 特征匹配辅助（严格零回溯且联动 NegatedFeatures）
// =========================================================================

var (
	reFilter4K        = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:4k|2160[pi]|x2160)(?:$|[^A-Za-z0-9])`)
	reFilter1080P     = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:1080[pi]|x1080)(?:$|[^A-Za-z0-9])`)
	reFilter720P      = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:720[pi]|x720)(?:$|[^A-Za-z0-9])`)
	reFilter480P      = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:480[pi]|576[pi])(?:$|[^A-Za-z0-9])`)
	reFilterHDR       = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:HDR10\+|HDR10P(?:lus)?|HDR10|HDR[\s._\-]*Vivid|HDR)(?:$|[^A-Za-z0-9])|菁彩HDR`)
	reFilterHDR10Plus = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:HDR10\+|HDR10P(?:lus)?)(?:$|[^A-Za-z0-9])`)
	reFilterHDRVivid  = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])HDR[\s._\-]*Vivid(?:$|[^A-Za-z0-9])|菁彩HDR`)
	reFilterEDR       = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])EDR(?:$|[^A-Za-z0-9])`)
	reFilterHLG       = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])HLG(?:$|[^A-Za-z0-9])`)
	reFilterSDR       = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])SDR(?:$|[^A-Za-z0-9])`)
	reFilterAtmos     = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:(?:Dolby[\s.+]+Atmos|Atmos)(?:$|[^A-Za-z0-9])|DDPA(?:$|[^A-Za-z]))|杜比全景[声聲]`)
	reFilterTrueHD    = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])TrueHD(?:$|[^A-Za-z])`)
	reFilterDTSHD     = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:DTS-?HD(?:\s*MA)?|DTSHDMA|DTS[:\-]?X(?:MA)?)(?:$|[^A-Za-z])`)
	reFilterFLAC      = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])FLAC(?:$|[^A-Za-z]|x[1-9](?:$|[^A-Za-z0-9]))`)
	reFilterCNSub     = regexp.MustCompile(`(?i)[中国國繁简](?:/|\s|\\|\|)?[繁简英粤]|[英简繁](?:/|\s|\\|\|)?[中繁简]|繁體|简体|簡體|[中国國][字配]|国语|國語|中文|中字|简日|繁日|简繁|簡繁|繁体|(?:简|簡|繁|中|汉|漢|官译|官譯).{0,4}(?:内封|內封|内嵌|內嵌|双语|雙語)|(?:内封|內封|内嵌|內嵌).{0,4}(?:官译|官譯|中|简|簡|繁|双语|雙語)|(?:^|[^a-z0-9])(?:chs|cht|jpsc|jptc|big5|zh[-_]?(?:cn|tw|hans|hant))(?:$|[^a-z0-9])`)
	reFilterGBSub     = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])gb(?:$|[^a-z0-9])`)
	reFilterSizeGB    = regexp.MustCompile(`(?i)\d\s*gb(?:$|[^a-z0-9])`)
	reFilterMandarin  = regexp.MustCompile(`[国國][语語]配音|[国國]配|[国國][语語]`)
	reFilterCantonese = regexp.MustCompile(`粤语配音|粤语|粵語配音|粵語|粤配|粵配`)
	reFilter60FPS     = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])60fps(?:$|[^A-Za-z0-9])|(?:\D|^)60帧`)
	reFilter3D        = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])3D(?:$|[^A-Za-z0-9])`)
	reFilterH265      = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:[Hx]\.?265|HEVC)(?:$|[^A-Za-z0-9])`)
	reFilterH264      = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:[Hx]\.?264|AVC)(?:$|[^A-Za-z0-9])`)
	reFilterAV1       = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])AV1(?:$|[^A-Za-z0-9])`)
	reFilterWebDL     = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:WEB-?DL|WEB-?RIP)(?:$|[^A-Za-z0-9])`)
	reFilterPureWebDL = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])WEB-?DL(?:$|[^A-Za-z0-9])`)
	reFilterWebRip    = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])WEB-?Rip(?:$|[^A-Za-z0-9])`)
	reFilterRemux     = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:BD|UHD)?REMUX(?:$|[^A-Za-z0-9])`)
	reFilterBluRay    = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])Blu-?Ray(?:$|[^A-Za-z0-9])`)
	reFilterUHDToken  = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:UHD|UltraHD)(?:$|[^A-Za-z0-9])|\[Ma10p_(?:1080|2160)p\]`)
	reFilterHQ        = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:HQ|EDR)(?:$|[^A-Za-z0-9])|高码|高碼|臻彩|帧享|幀享|超清高码`)
	reFilterHighAudio = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:DDP\d*\.?\d*|DD\+(?:\s*\d\.\d)?|EAC3|E-AC-3|TrueHD|DTS-?HD|DTS[:\-]?X|DTS|FLAC|LPCM)(?:$|[^A-Za-z0-9])`)
	reFilterComplete  = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:Complete|FIN|FULL)(?:$|[^A-Za-z0-9])|全\d+集|全集|合集|完结|完結`)
	reFilterCAMStrict = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:CAM|HDCAM|HDTS|TC|HDTC|TELESYNC|TELECINE|SCR|DVDSCR)(?:$|[^A-Za-z0-9])`)
	reFilterBareTS    = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(TS)(?:$|[^A-Za-z0-9])`)
	reFilterHighSrc   = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:Blu-?Ray|REMUX|WEB-?DL|WEBRip|BDRip|HDTV|HDTVRaw|UHDTV|MPEG-?2|2160p|1440x1080)(?:$|[^A-Za-z0-9])`)
	reFilterDVD       = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:DVD|DVDRip|DVD5|DVD9)(?:$|[^A-Za-z0-9])`)
	reFilterHDTV      = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:HDTV|UHDTV)(?:$|[^A-Za-z0-9])`)
	reFilterBDRip     = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:UHD)?(?:BDRip|BRRip)(?:$|[^A-Za-z0-9])`)
	reFilterDIY       = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])DIY(?:$|[^A-Za-z0-9])`)
	reFilterNonSubFX  = regexp.MustCompile(`(?:视觉|視覺|电脑|電腦|特技|顶级|頂級|影视|影視|动作|動作|光影|数字|數字|后期|後期)特效|特效(?:大片|镜头|鏡頭|制作|製作|团队|團隊|场景|場景|画面|畫面|师|師|奖|獎|爆棚|炸裂|拉满|震撼)`)
)

func normalizeResolution(pix, combined string) string {
	low := strings.ToLower(strings.TrimSpace(pix))
	switch low {
	case "2160p", "4k", "4320p", "8k":
		return "2160p"
	case "1080p", "1080i":
		return "1080p"
	case "720p", "720i":
		return "720p"
	case "480p", "576p", "480i", "576i":
		return "480p"
	}
	switch {
	case reFilter4K.MatchString(combined):
		return "2160p"
	case reFilter1080P.MatchString(combined):
		return "1080p"
	case reFilter720P.MatchString(combined):
		return "720p"
	case reFilter480P.MatchString(combined):
		return "480p"
	default:
		return ""
	}
}

func matchResolutionToken(normRes, combined, want string) bool {
	w := strings.ToLower(strings.TrimSpace(want))
	switch w {
	case "4k", "2160p", "uhd":
		return normRes == "2160p" || reFilter4K.MatchString(combined)
	case "1080p", "1080i", "fhd":
		return normRes == "1080p" || reFilter1080P.MatchString(combined)
	case "720p", "hd":
		return normRes == "720p" || reFilter720P.MatchString(combined)
	case "480p", "576p", "sd":
		return normRes == "480p" || reFilter480P.MatchString(combined)
	default:
		return strings.EqualFold(normRes, w)
	}
}

func matchSourceToken(resType, combined, want string) bool {
	w := strings.ToUpper(strings.TrimSpace(want))
	upRT := strings.ToUpper(resType)
	switch w {
	case "BLU", "BLURAY_DISC", "原盘":
		// 蓝光原盘（排除重编码 / WEB-DL / REMUX / HDTV）
		return isBlurayDisc(combined)
	case "BLURAY", "BLU-RAY":
		return strings.Contains(upRT, "BLURAY") || reFilterBluRay.MatchString(combined)
	case "REMUX":
		return strings.Contains(upRT, "REMUX") || reFilterRemux.MatchString(combined)
	case "PUREWEBDL", "PURE_WEBDL":
		if reFilterWebRip.MatchString(combined) || strings.Contains(upRT, "WEBRIP") {
			return false
		}
		return strings.Contains(upRT, "WEB-DL") || strings.Contains(upRT, "WEBDL") || reFilterPureWebDL.MatchString(combined)
	case "WEBDL", "WEB-DL", "WEBRIP", "WEB":
		return strings.Contains(upRT, "WEB") || reFilterWebDL.MatchString(combined)
	case "BDRIP", "BRRIP":
		if strings.Contains(upRT, "REMUX") || reFilterRemux.MatchString(combined) || reFilterWebDL.MatchString(combined) || isBlurayDisc(combined) {
			return false
		}
		return strings.Contains(upRT, "BDRIP") || strings.Contains(upRT, "BLURAY") || reFilterBDRip.MatchString(combined) || reFilterBluRay.MatchString(combined) || reFilterUHDToken.MatchString(combined)
	case "HDTV":
		return strings.Contains(upRT, "HDTV") || reFilterHDTV.MatchString(combined)
	case "CAM", "TS", "TC", "SCR":
		return isCamOrTelesyncSource(upRT, combined)
	case "DVD", "DVDRIP":
		return strings.Contains(upRT, "DVD") || reFilterDVD.MatchString(combined)
	case "ENCODE", "BDRIP_ENCODE":
		return reDVBDEncode.MatchString(combined) && !reFilterRemux.MatchString(combined) && !reFilterWebDL.MatchString(combined)
	default:
		return strings.Contains(upRT, w)
	}
}

func isBlurayDisc(combined string) bool {
	if reDVBDEncode.MatchString(combined) || reFilterWebDL.MatchString(combined) || reFilterRemux.MatchString(combined) || reFilterHDTV.MatchString(combined) {
		return false
	}
	if reDVBDDisc.MatchString(combined) {
		return true
	}
	if reFilterBluRay.MatchString(combined) {
		if reDVHEVC.MatchString(combined) || reDVCompFull.MatchString(combined) || reFilterH264.MatchString(combined) || strings.Contains(strings.ToUpper(combined), "VC-1") || strings.Contains(strings.ToUpper(combined), "MPEG-2") {
			return true
		}
	}
	return false
}

func matchL2Tier(tier domain.L2QualityTier, pm domain.ParsedMedia, ti domain.TorrentInfo, dv DVProfile, combined string, customRules map[string]domain.CustomFilterRule) bool {
	// 分辨率（配置了则至少命中一个）
	if len(tier.Resolutions) > 0 {
		res := normalizeResolution(pm.ResourcePix, combined)
		hit := false
		for _, want := range tier.Resolutions {
			if matchResolutionToken(res, combined, want) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}

	// 片源（配置了则至少命中一个）
	if len(tier.Sources) > 0 {
		hit := false
		for _, want := range tier.Sources {
			if matchSourceToken(pm.ResourceType, combined, want) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}

	// 视频编码
	if len(tier.VideoCodecs) > 0 {
		hit := false
		for _, want := range tier.VideoCodecs {
			if matchVideoCodecToken(pm.VideoEncode, combined, want) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}

	// 动态范围（支持 DVP8 / DV P8 / DVP7 / DVP5 / DOLBY / HDR / HDR10+ / HLG / SDR）
	if len(tier.Dynamic) > 0 {
		hit := false
		for _, want := range tier.Dynamic {
			if matchDynamicToken(want, pm, dv, combined) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}

	// 联动自定义规则（配置了则需全部命中）
	for _, rid := range tier.CustomRuleIDs {
		rid = strings.TrimSpace(rid)
		if rid == "" {
			continue
		}
		rule, ok := customRules[rid]
		if !ok {
			continue
		}
		if hit, _ := matchCustomRule(rule, pm, ti, combined); !hit {
			return false
		}
	}

	// 可选档位正则（带 ReDoS 守卫）
	if strings.TrimSpace(tier.MatchRegex) != "" {
		ok, err := MatchSafeRegex(tier.MatchRegex, combined)
		if err != nil || !ok {
			return false
		}
	}
	return true
}

func matchVideoCodecToken(codec, combined, want string) bool {
	w := strings.ToUpper(strings.TrimSpace(want))
	upC := strings.ToUpper(codec)
	switch w {
	case "H265", "H.265", "HEVC", "X265":
		return strings.Contains(upC, "265") || strings.Contains(upC, "HEVC") || reFilterH265.MatchString(combined)
	case "H264", "H.264", "AVC", "X264":
		return strings.Contains(upC, "264") || strings.Contains(upC, "AVC") || reFilterH264.MatchString(combined)
	case "AV1":
		return strings.Contains(upC, "AV1") || reFilterAV1.MatchString(combined)
	default:
		return strings.Contains(upC, w)
	}
}

func matchDynamicToken(want string, pm domain.ParsedMedia, dv DVProfile, combined string) bool {
	norm := strings.ToUpper(strings.TrimSpace(want))
	norm = strings.ReplaceAll(norm, " ", "")
	norm = strings.ReplaceAll(norm, "-", "")
	norm = strings.ReplaceAll(norm, "_", "")
	switch norm {
	case "DVP8", "DOLBYP8":
		return dv == DVP8
	case "DVP7", "DOLBYP7":
		return dv == DVP7
	case "DVP5", "DOLBYP5":
		return dv == DVP5
	case "DOLBY", "DV", "DOVI", "DOLBYVISION":
		return dv.IsDolby()
	case "HDR10+", "HDR10P", "HDR10PLUS":
		return !pm.Negated.NoHDR && hasPositiveMatch(combined, reFilterHDR10Plus)
	case "HDRVIVID":
		return !pm.Negated.NoHDR && (strings.EqualFold(pm.DynamicRange, "HDRVivid") || hasPositiveMatch(combined, reFilterHDRVivid))
	case "EDR":
		return strings.EqualFold(pm.DynamicRange, "EDR") || strings.Contains(strings.ToUpper(pm.ResourceEffect), "EDR") || reFilterEDR.MatchString(combined)
	case "HDR", "HDR10":
		return !pm.Negated.NoHDR && hasPositiveMatch(combined, reFilterHDR)
	case "HLG":
		return !pm.Negated.NoHDR && hasPositiveMatch(combined, reFilterHLG)
	case "SDR":
		return reFilterSDR.MatchString(combined) || (!dv.IsDolby() && !hasPositiveMatch(combined, reFilterHDR))
	default:
		return false
	}
}

func matchL3Feature(feature string, pm domain.ParsedMedia, ti domain.TorrentInfo, dv DVProfile, combined string) bool {
	f := strings.TrimSpace(feature)
	low := strings.ToLower(f)

	// 团队加分：team:<group> 或 team:FRDS|ADWeb|HHWEB（支持压制者@官组、多组竖线分隔与普通字幕组）
	if strings.HasPrefix(low, "team:") {
		rawTeams := strings.TrimSpace(f[len("team:"):])
		if rawTeams == "" {
			return false
		}
		lowCombined := strings.ToLower(combined)
		lowGroupSrc := strings.ToLower(pm.ReleaseGroupSource)
		for _, wantTeam := range strings.FieldsFunc(rawTeams, func(r rune) bool {
			return r == '|' || r == ',' || r == '，'
		}) {
			wantTeam = strings.TrimSpace(wantTeam)
			if wantTeam == "" {
				continue
			}
			lw := strings.ToLower(wantTeam)
			if strings.EqualFold(pm.ResourceTeam, wantTeam) ||
				strings.Contains(lowGroupSrc, lw) ||
				strings.Contains(lowCombined, "-"+lw) ||
				strings.Contains(lowCombined, "@"+lw) ||
				strings.Contains(lowCombined, "["+lw+"]") ||
				strings.Contains(lowCombined, "【"+lw+"】") {
				return true
			}
		}
		return false
	}

	// 做种数阈值：seeders>=N
	if strings.HasPrefix(low, "seeders>=") {
		if n, err := strconv.Atoi(strings.TrimSpace(low[len("seeders>="):])); err == nil {
			return ti.Seeders >= n
		}
		return false
	}

	switch low {
	case "dvp8":
		return dv == DVP8
	case "dvp7":
		return dv == DVP7
	case "dvp5":
		return dv == DVP5
	case "dolby", "dv":
		return dv.IsDolby()
	case "hdr10p", "hdr10+", "hdr10plus":
		return !pm.Negated.NoHDR && hasPositiveMatch(combined, reFilterHDR10Plus)
	case "hdrvivid", "hdr_vivid":
		return !pm.Negated.NoHDR && (strings.EqualFold(pm.DynamicRange, "HDRVivid") || hasPositiveMatch(combined, reFilterHDRVivid))
	case "edr":
		return strings.EqualFold(pm.DynamicRange, "EDR") || strings.Contains(strings.ToUpper(pm.ResourceEffect), "EDR") || reFilterEDR.MatchString(combined)
	case "hdr", "hdr10":
		return !pm.Negated.NoHDR && hasPositiveMatch(combined, reFilterHDR)
	case "hlg":
		return !pm.Negated.NoHDR && hasPositiveMatch(combined, reFilterHLG)
	case "sdr":
		return reFilterSDR.MatchString(combined)
	case "chinese_sub", "cnsub":
		return !pm.Negated.NoChineseSub && hasChineseSubFeature(pm, ti, combined)
	case "effect_sub", "specsub":
		return !pm.Negated.NoEffectSub && hasEffectSubFeature(pm, ti, combined)
	case "mandarin", "cnvoi":
		return !pm.Negated.NoMandarin && hasMandarinFeature(pm, ti, combined)
	case "cantonese", "hkvoi":
		return !pm.Negated.NoCantonese && hasCantoneseFeature(pm, ti, combined)
	case "atmos":
		return !pm.Negated.NoAtmos && (hasTag(pm.AudioTags, "Atmos") || hasPositiveMatch(combined, reFilterAtmos))
	case "truehd":
		return hasTag(pm.AudioTags, "TrueHD") || hasPositiveMatch(combined, reFilterTrueHD)
	case "dtshd", "dts-hd", "dts_hd":
		return hasTag(pm.AudioTags, "DTS-HD") || hasPositiveMatch(combined, reFilterDTSHD)
	case "flac":
		return hasTag(pm.AudioTags, "FLAC") || hasPositiveMatch(combined, reFilterFLAC)
	case "av1":
		return matchVideoCodecToken(pm.VideoEncode, combined, "AV1")
	case "freeleech", "free":
		return isFreeleech(ti)
	case "official", "gz":
		return hasOfficialLabel(ti.Labels)
	case "diy":
		return !pm.Negated.NoDIY && (strings.Contains(strings.ToUpper(pm.ResourceType), "DIY") || hasPositiveMatch(combined, reFilterDIY))
	case "remux":
		return !pm.Negated.NoRemux && matchSourceToken(pm.ResourceType, combined, "REMUX")
	case "bluray", "blu":
		return matchSourceToken(pm.ResourceType, combined, "BLURAY")
	case "bdrip":
		return matchSourceToken(pm.ResourceType, combined, "BDRIP")
	case "pure_webdl", "purewebdl":
		return matchSourceToken(pm.ResourceType, combined, "PUREWEBDL")
	case "webdl", "web-dl":
		return matchSourceToken(pm.ResourceType, combined, "WEBDL")
	case "hq":
		return reFilterHQ.MatchString(combined)
	case "ddp", "high_audio":
		return reFilterHighAudio.MatchString(combined)
	case "complete":
		return reFilterComplete.MatchString(combined)
	case "4k", "2160p":
		return matchResolutionToken(normalizeResolution(pm.ResourcePix, combined), combined, "4K")
	case "1080p":
		return matchResolutionToken(normalizeResolution(pm.ResourcePix, combined), combined, "1080P")
	case "h265", "hevc":
		return matchVideoCodecToken(pm.VideoEncode, combined, "H265")
	case "h264", "avc":
		return matchVideoCodecToken(pm.VideoEncode, combined, "H264")
	case "60fps":
		return (pm.FPS != nil && *pm.FPS >= 60) || reFilter60FPS.MatchString(combined)
	case "3d":
		return reFilter3D.MatchString(combined)
	default:
		return false
	}
}

func hasChineseSubFeature(pm domain.ParsedMedia, ti domain.TorrentInfo, combined string) bool {
	if pm.Negated.NoChineseSub {
		return false
	}
	if hasTag(pm.SubtitleTags, "中字") || hasTag(pm.SubtitleTags, "特效字幕") {
		return true
	}
	for _, l := range ti.Labels {
		if strings.Contains(l, "中字") || strings.Contains(l, "字幕") {
			return true
		}
	}
	if reFilterCNSub.MatchString(combined) {
		return true
	}
	// GB 字幕标记（防止把 "39.23 GB" 文件体积误当 GB 简体字幕）
	if reFilterGBSub.MatchString(combined) && !reFilterSizeGB.MatchString(combined) {
		return true
	}
	return false
}

func hasEffectSubFeature(pm domain.ParsedMedia, ti domain.TorrentInfo, combined string) bool {
	if pm.Negated.NoEffectSub {
		return false
	}
	if hasTag(pm.SubtitleTags, "特效字幕") {
		return true
	}
	for _, l := range ti.Labels {
		if strings.Contains(l, "特效") {
			return true
		}
	}
	if !strings.Contains(combined, "特效") {
		return false
	}
	// 排除剧情/制作说明中的“视觉特效/特效大片/特效镜头/特效制作”等非字幕描述
	stripped := reFilterNonSubFX.ReplaceAllString(combined, " ")
	return strings.Contains(stripped, "特效")
}

// isCamOrTelesyncSource 识别 CAM/TS/TC/SCR 枪版，同时严防把 `.ts` 视频流扩展名（如日番 BS 录播 `.ts`）与 `MPEG2-TS` 封装流误杀为 Telesync 枪版。
func isCamOrTelesyncSource(upRT, combined string) bool {
	if upRT == "CAM" || upRT == "TS" || upRT == "TC" || upRT == "SCR" {
		return true
	}
	if reFilterCAMStrict.MatchString(combined) {
		return true
	}
	if !strings.Contains(strings.ToUpper(combined), "TS") {
		return false
	}
	// 若已明确属于高清非枪版来源（BluRay/REMUX/WEB-DL/HDTV/MPEG2/1440x1080/2160p），裸 TS 必然是 MPEG-TS 流或扩展名
	if reFilterHighSrc.MatchString(combined) {
		return false
	}
	for _, m := range reFilterBareTS.FindAllStringSubmatchIndex(combined, -1) {
		tsStart, tsEnd := m[2], m[3]
		// 1. 排除 `.ts` 文件扩展名（位于串尾或紧跟空格/括号/竖线）
		if tsStart > 0 && combined[tsStart-1] == '.' {
			if tsEnd == len(combined) || combined[tsEnd] == ' ' || combined[tsEnd] == '\t' || combined[tsEnd] == ']' || combined[tsEnd] == ')' || combined[tsEnd] == '|' {
				continue
			}
		}
		// 2. 排除 MPEG-TS / MPEG2-TS / M2-TS
		if tsStart >= 2 {
			win := tsStart - 7
			if win < 0 {
				win = 0
			}
			pref := strings.ToUpper(combined[win:tsStart])
			if strings.Contains(pref, "MPEG") || strings.HasSuffix(pref, "M2") || strings.HasSuffix(pref, "M2-") {
				continue
			}
		}
		return true
	}
	return false
}

func hasMandarinFeature(pm domain.ParsedMedia, ti domain.TorrentInfo, combined string) bool {
	if pm.Negated.NoMandarin {
		return false
	}
	if hasTag(pm.AudioTags, "国语") {
		return true
	}
	for _, l := range ti.Labels {
		if strings.Contains(l, "国语") || strings.Contains(l, "國語") || strings.Contains(l, "国配") {
			return true
		}
	}
	return reFilterMandarin.MatchString(combined)
}

func hasCantoneseFeature(pm domain.ParsedMedia, ti domain.TorrentInfo, combined string) bool {
	if pm.Negated.NoCantonese {
		return false
	}
	if hasTag(pm.AudioTags, "粤语") {
		return true
	}
	for _, l := range ti.Labels {
		if strings.Contains(l, "粤语") || strings.Contains(l, "粵語") || strings.Contains(l, "粤配") {
			return true
		}
	}
	return reFilterCantonese.MatchString(combined)
}

func hasOfficialLabel(labels []string) bool {
	for _, l := range labels {
		if strings.Contains(l, "官方") || strings.Contains(l, "官种") || strings.Contains(l, "官组") {
			return true
		}
	}
	return false
}

func hasNoRepostMarker(labels []string, combined string) bool {
	for _, l := range labels {
		if strings.Contains(l, "禁转") || strings.Contains(l, "禁轉") || strings.Contains(l, "限转") {
			return true
		}
	}
	return strings.Contains(combined, "禁转") || strings.Contains(combined, "禁轉")
}

func isFreeleech(ti domain.TorrentInfo) bool {
	if ti.DownloadVolumeFactor == 0 && (ti.Freeleech != "" || ti.UploadVolumeFactor > 0 || ti.SiteName != "" || ti.Title != "") {
		// 兼容旧 TorrentInfo 默认 downloadvolumefactor=0 或显式 Free
		if ti.Freeleech != "" {
			low := strings.ToLower(ti.Freeleech)
			if strings.Contains(low, "free") || strings.Contains(low, "免") || strings.Contains(low, "2x") {
				return true
			}
		}
		return true
	}
	return false
}

func hasTag(tags []string, target string) bool {
	for _, t := range tags {
		if t == target {
			return true
		}
	}
	return false
}

func isVariantAllowed(variant string, allowList []string) bool {
	for _, a := range allowList {
		a = strings.TrimSpace(a)
		if a == "*" || strings.EqualFold(a, variant) {
			return true
		}
	}
	return false
}

func firstNonEmptyRuleLabel(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// matchesExcludeCustomRule 评估在 L1 ExcludeRuleIDs（命中即淘汰）语义下是否应排除候选。
// 若规则仅配置了 Exclude 黑词（未设 Include/SizeRange/Seeders），命中 Exclude 即视为触发淘汰；
// 否则按正向特征匹配，满足整条规则特征时视为触发淘汰。
func matchesExcludeCustomRule(rule domain.CustomFilterRule, pm domain.ParsedMedia, ti domain.TorrentInfo, combined string) bool {
	if strings.TrimSpace(rule.Include) == "" &&
		strings.TrimSpace(rule.SizeRange) == "" &&
		strings.TrimSpace(rule.Seeders) == "" &&
		strings.TrimSpace(rule.Exclude) != "" {
		hit, err := MatchSafeRegex(strings.TrimSpace(rule.Exclude), combined)
		return err == nil && hit
	}
	hit, _ := matchCustomRule(rule, pm, ti, combined)
	return hit
}

// matchCustomRule 评估单条 CustomFilterRule（包含正则、排除正则、体积区间 GB、最小做种数）是否命中。
func matchCustomRule(rule domain.CustomFilterRule, pm domain.ParsedMedia, ti domain.TorrentInfo, combined string) (bool, string) {
	if inc := strings.TrimSpace(rule.Include); inc != "" {
		ok, err := MatchSafeRegex(inc, combined)
		if err != nil {
			return false, "包含正则无效"
		}
		if !ok {
			return false, "未命中包含表达式"
		}
	}
	if exc := strings.TrimSpace(rule.Exclude); exc != "" {
		hit, err := MatchSafeRegex(exc, combined)
		if err == nil && hit {
			return false, "命中排除表达式"
		}
	}
	if sr := strings.TrimSpace(rule.SizeRange); sr != "" && ti.Size > 0 {
		minGB, maxGB, valid := parseCustomSizeRangeGB(sr)
		if valid {
			epCount := pm.EffectiveEpisodeCount()
			gb := float64(ti.Size) / bytesPerGiB / float64(epCount)
			if minGB > 0 && gb < minGB {
				return false, fmt.Sprintf("单集体积 %.2f GB 低于 %.2f GB", gb, minGB)
			}
			if maxGB > 0 && gb > maxGB {
				return false, fmt.Sprintf("单集体积 %.2f GB 超出 %.2f GB", gb, maxGB)
			}
		}
	}
	if seedRaw := strings.TrimSpace(rule.Seeders); seedRaw != "" {
		seedRaw = strings.TrimLeft(seedRaw, ">=")
		if minSeed, err := strconv.Atoi(strings.TrimSpace(seedRaw)); err == nil && minSeed > 0 {
			if ti.Seeders < minSeed {
				return false, fmt.Sprintf("做种数 %d 低于 %d", ti.Seeders, minSeed)
			}
		}
	}
	return true, ""
}

func parseCustomSizeRangeGB(raw string) (minGB, maxGB float64, valid bool) {
	s := strings.TrimSpace(strings.ReplaceAll(raw, "GB", ""))
	s = strings.TrimSpace(strings.ReplaceAll(s, "gb", ""))
	if s == "" {
		return 0, 0, false
	}
	if strings.HasPrefix(s, ">=") || strings.HasPrefix(s, ">") {
		v, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimLeft(s, ">=")), 64)
		return v, 0, err == nil && v > 0
	}
	if strings.HasPrefix(s, "<=") || strings.HasPrefix(s, "<") {
		v, err := strconv.ParseFloat(strings.TrimSpace(strings.TrimLeft(s, "<=")), 64)
		return 0, v, err == nil && v > 0
	}
	if strings.Contains(s, "-") {
		parts := strings.SplitN(s, "-", 2)
		var ok1, ok2 bool
		if left := strings.TrimSpace(parts[0]); left != "" {
			if v, err := strconv.ParseFloat(left, 64); err == nil && v >= 0 {
				minGB = v
				ok1 = true
			}
		}
		if right := strings.TrimSpace(parts[1]); right != "" {
			if v, err := strconv.ParseFloat(right, 64); err == nil && v > 0 {
				maxGB = v
				ok2 = true
			}
		}
		return minGB, maxGB, ok1 || ok2
	}
	if v, err := strconv.ParseFloat(s, 64); err == nil && v > 0 {
		return v, 0, true
	}
	return 0, 0, false
}
