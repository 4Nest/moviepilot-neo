package filter

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

const bytesPerGiB = 1024.0 * 1024.0 * 1024.0

// Engine 是 MoviePilot-Neo-Go 单一现代三层过滤洗版引擎（L1 硬门槛 + L2 品质分档 + L3 特征权重打分），
// 完整实现 L0 domain.TorrentFilter 接口，并支持与 CustomFilterRules 原子规则库实时热联动。
type Engine struct {
	mu              sync.Mutex
	profiles        map[string]domain.StructuredFilterProfile
	profileOrder    []string
	customRules     map[string]domain.CustomFilterRule
	sceneRuleGroups map[string][]string // search | subscribe | best_version
	snap            atomic.Pointer[engineSnapshot]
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
	e.rebuildSnapshotLocked()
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
	e.rebuildSnapshotLocked()
	e.mu.Unlock()
}

// ListCustomRules 返回所有已注册的自定义原子规则。
func (e *Engine) ListCustomRules() []domain.CustomFilterRule {
	snap := e.loadSnapshot()
	out := make([]domain.CustomFilterRule, 0, len(snap.rawCustomRules))
	for _, r := range snap.rawCustomRules {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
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
			m[name] = cloneProfile(p)
		}
	}
	e.mu.Lock()
	e.profiles = m
	e.profileOrder = order
	e.rebuildSnapshotLocked()
	e.mu.Unlock()
}

// UpsertProfile 新增或更新单条三层规则组。
func (e *Engine) UpsertProfile(p domain.StructuredFilterProfile) {
	name := strings.TrimSpace(p.Name)
	if name == "" {
		return
	}
	p.Name = name
	cp := cloneProfile(p)
	e.mu.Lock()
	if _, exists := e.profiles[name]; !exists {
		e.profileOrder = append(e.profileOrder, name)
	}
	e.profiles[name] = cp
	e.rebuildSnapshotLocked()
	e.mu.Unlock()
}

// GetProfile 按名称查询规则组。
func (e *Engine) GetProfile(name string) (domain.StructuredFilterProfile, bool) {
	snap := e.loadSnapshot()
	p, ok := snap.rawProfiles[name]
	return p, ok
}

// ListProfiles 返回所有已注册的规则组。
func (e *Engine) ListProfiles() []domain.StructuredFilterProfile {
	snap := e.loadSnapshot()
	out := make([]domain.StructuredFilterProfile, 0, len(snap.rawProfiles))
	for _, p := range snap.rawProfiles {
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

// Evaluate 实现 domain.TorrentFilter 接口：按指定规则组名评估单个候选种子（自动携带当前自定义规则库与前置门禁）。
func (e *Engine) Evaluate(ctx context.Context, profileName string, parsed *domain.ParsedMedia, torrent *domain.TorrentInfo) (*domain.FilterDecision, error) {
	return e.EvaluateForMedia(ctx, profileName, domain.FilterMediaContext{}, parsed, torrent)
}

// EvaluateForMedia 实现 domain.MediaAwareTorrentFilter：
// 自动串联适用前置门禁 L1（如「全局前置」）并按媒体类型/二级分类路由至对应大类规则组完成 L1-L3 评分。
// 热路径无锁读取预编译不可变快照，零 map/slice 深拷贝。
func (e *Engine) EvaluateForMedia(_ context.Context, profileName string, mediaCtx domain.FilterMediaContext, parsed *domain.ParsedMedia, torrent *domain.TorrentInfo) (*domain.FilterDecision, error) {
	snap := e.loadSnapshot()
	preFilters, primary, ok := snap.resolveProfilesForMedia(profileName, mediaCtx)
	if !ok {
		return nil, fmt.Errorf("未找到过滤规则组: %s", profileName)
	}
	dec := evaluateCompiledChain(preFilters, primary, parsed, torrent, snap.customRules)
	return &dec, nil
}

// SimulatePK 使用引擎内置的最新自定义规则库与适用前置门禁执行多候选对比评分。
func (e *Engine) SimulatePK(profile domain.StructuredFilterProfile, candidates []RankedCandidate) []RankedCandidate {
	snap := e.loadSnapshot()
	var preFilters []*compiledProfile
	if !isPreFilterProfile(profile) && snap.hasAnyExplicitPre {
		targetType := normalizeProfileMediaType(profile.MediaType)
		for _, p := range snap.orderedEnabled {
			if p.name == profile.Name || !p.raw.IsPreFilter {
				continue
			}
			if targetType != "" && !matchCompiledMediaType(p.mediaType, targetType) {
				continue
			}
			if targetType == "" && p.mediaType != "" {
				continue
			}
			preFilters = append(preFilters, p)
		}
	}
	cp := compileProfileCached(profile)
	return simulateCompiledPK(preFilters, cp, candidates, snap.customRules)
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
	var cPres []*compiledProfile
	if len(preFilters) > 0 {
		cPres = make([]*compiledProfile, len(preFilters))
		for i := range preFilters {
			cPres[i] = compileProfileCached(preFilters[i])
		}
	}
	cp := compileProfileCached(profile)
	var cRules map[string]*compiledCustomRule
	if len(customRules) > 0 {
		cRules = make(map[string]*compiledCustomRule, len(customRules))
		for id, r := range customRules {
			cRules[id] = compileCustomRule(r)
		}
	}
	return simulateCompiledPK(cPres, cp, candidates, cRules)
}

func simulateCompiledPK(preFilters []*compiledProfile, cp *compiledProfile, candidates []RankedCandidate, customRules map[string]*compiledCustomRule) []RankedCandidate {
	out := make([]RankedCandidate, len(candidates))
	for i, c := range candidates {
		c.Index = i
		c.Decision = evaluateCompiledChain(preFilters, cp, c.Parsed, c.Torrent, customRules)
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
	return evaluateCompiledChain(nil, compileProfileCached(profile), parsed, torrent, nil)
}

// EvaluateProfileWithRules 携带自定义规则库对单条候选执行完整 L1-L3 评估与自定义规则联动。
func EvaluateProfileWithRules(profile domain.StructuredFilterProfile, parsed *domain.ParsedMedia, torrent *domain.TorrentInfo, customRules map[string]domain.CustomFilterRule) domain.FilterDecision {
	return EvaluateProfileChainWithRules(nil, profile, parsed, torrent, customRules)
}

// EvaluateProfileChainWithRules 先依次执行全部前置门禁组（preFilters）的 L1 硬门槛，全部放行后再用主规则组（profile）执行完整 L1-L3 评估。
func EvaluateProfileChainWithRules(preFilters []domain.StructuredFilterProfile, profile domain.StructuredFilterProfile, parsed *domain.ParsedMedia, torrent *domain.TorrentInfo, customRules map[string]domain.CustomFilterRule) domain.FilterDecision {
	var cPres []*compiledProfile
	if len(preFilters) > 0 {
		cPres = make([]*compiledProfile, len(preFilters))
		for i := range preFilters {
			cPres[i] = compileProfileCached(preFilters[i])
		}
	}
	cp := compileProfileCached(profile)
	var cRules map[string]*compiledCustomRule
	if len(customRules) > 0 {
		cRules = make(map[string]*compiledCustomRule, len(customRules))
		for id, r := range customRules {
			cRules[id] = compileCustomRule(r)
		}
	}
	return evaluateCompiledChain(cPres, cp, parsed, torrent, cRules)
}

// =========================================================================
// L1 / L2 / L3 特征匹配辅助正则与共享工具（严格零回溯且联动 NegatedFeatures）
// =========================================================================

var (
	reFilterHDR       = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(HDR10\+|HDR10P(?:lus)?|HDR10|HDR[\s._\-]*Vivid|HDR)(?:$|[^A-Za-z0-9])|菁彩HDR`)
	reFilterHDR10Plus = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(HDR10\+|HDR10P(?:lus)?)(?:$|[^A-Za-z0-9])`)
	reFilterHDRVivid  = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(HDR[\s._\-]*Vivid)(?:$|[^A-Za-z0-9])|菁彩HDR`)
	reFilterHLG       = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(HLG)(?:$|[^A-Za-z0-9])`)
	reFilterAtmos     = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])((?:Dolby[\s.+]+Atmos|Atmos)(?:$|[^A-Za-z0-9])|DDPA(?:$|[^A-Za-z]))|杜比全景[声聲]`)
	reFilterTrueHD    = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(TrueHD)(?:$|[^A-Za-z])`)
	reFilterDTSHD     = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(DTS-?HD(?:\s*MA)?|DTSHDMA|DTS[:\-]?X(?:MA)?)(?:$|[^A-Za-z])`)
	reFilterFLAC      = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(FLAC)(?:$|[^A-Za-z]|x[1-9](?:$|[^A-Za-z0-9]))`)
	reFilterCNSub     = regexp.MustCompile(`(?i)[中国國繁简](?:/|\s|\\|\|)?[繁简英粤]|[英简繁](?:/|\s|\\|\|)?[中繁简]|繁體|简体|簡體|[中国國][字配]|国语|國語|中文|中字|简日|繁日|简繁|簡繁|繁体|(?:简|簡|繁|中|汉|漢|官译|官譯).{0,4}(?:内封|內封|内嵌|內嵌|双语|雙語)|(?:内封|內封|内嵌|內嵌).{0,4}(?:官译|官譯|中|简|簡|繁|双语|雙語)|(?:^|[^a-z0-9])(?:chs|cht|jpsc|jptc|big5|zh[-_]?(?:cn|tw|hans|hant))(?:$|[^a-z0-9])`)
	reFilterSizeGB    = regexp.MustCompile(`(?i)\d\s*gb(?:$|[^a-z0-9])`)
	reFilterMandarin  = regexp.MustCompile(`[国國][语語]配音|[国國]配|[国國][语語]`)
	reFilterCantonese = regexp.MustCompile(`粤语配音|粤语|粵語配音|粵語|粤配|粵配`)
	reFilter60FPS     = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])60fps(?:$|[^A-Za-z0-9])|(?:\D|^)60帧`)
	reFilterUHDToken  = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:UHD|UltraHD)(?:$|[^A-Za-z0-9])|\[Ma10p_(?:1080|2160)p\]`)
	reFilterHQ        = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:HQ|EDR)(?:$|[^A-Za-z0-9])|高码|高碼|臻彩|帧享|幀享|超清高码`)
	reFilterHighAudio = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:DDP\d*\.?\d*|DD\+(?:\s*\d\.\d)?|EAC3|E-AC-3|TrueHD|DTS-?HD|DTS[:\-]?X|DTS|FLAC|LPCM)(?:$|[^A-Za-z0-9])`)
	reFilterComplete  = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:Complete|FIN|FULL)(?:$|[^A-Za-z0-9])|全\d+集|全集|合集|完结|完結`)
	reFilterBareTS    = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(TS)(?:$|[^A-Za-z0-9])`)
	reFilterDIY       = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(DIY)(?:$|[^A-Za-z0-9])`)
	reFilterNonSubFX  = regexp.MustCompile(`(?:视觉|視覺|电脑|電腦|特技|顶级|頂級|影视|影視|动作|動作|光影|数字|數字|后期|後期)特效|特效(?:大片|镜头|鏡頭|制作|製作|团队|團隊|场景|場景|画面|畫面|师|師|奖|獎|爆棚|炸裂|拉满|震撼)`)
)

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

func hasTag(tags []string, target string) bool {
	for _, t := range tags {
		if t == target {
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
