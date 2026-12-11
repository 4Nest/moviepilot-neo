package metainfo

import (
	"context"
	"path"
	"regexp"
	"strings"
	"sync"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// ParseOptions 控制单次 NeoLex v2 解析的词表与规则覆写。
type ParseOptions struct {
	CustomIdentifiers    []string
	SyncedWords          []string
	WordsSyncSources     []WordsSyncSource
	EpisodeFormatRules   []EpisodeFormatRule
	CustomReleaseGroups  []string
	ContentVariantRules  []string
	CustomizationMarkers []string
	SiteLabels           []string
}

// Engine 是 NeoLex v2 六阶段无损 AST 识别引擎的核心实现，并发安全，支持热更新词表配置，
// 并完整实现 L0 domain.MediaRecognizer 窄接口。
type Engine struct {
	mu   sync.RWMutex
	opts ParseOptions
}

// NewEngine 创建 NeoLex v2 识别引擎实例。
func NewEngine(opts ParseOptions) *Engine {
	return &Engine{opts: opts}
}

// UpdateOptions 运行期热更新词表与识别规则配置（零重启生效）。
func (e *Engine) UpdateOptions(opts ParseOptions) {
	e.mu.Lock()
	e.opts = opts
	e.mu.Unlock()
}

func (e *Engine) snapshotOptions() ParseOptions {
	if e == nil {
		return ParseOptions{}
	}
	e.mu.RLock()
	opts := e.opts
	e.mu.RUnlock()
	return opts
}

// Parse 实现 domain.MediaRecognizer 接口：执行完整 Stage 0 -> Stage 4 无损词法识别。
func (e *Engine) Parse(_ context.Context, title string, subtitle string, dirChain []string, isFile bool) (*domain.ParsedMedia, error) {
	opts := e.snapshotOptions()
	return ParseWithOptions(title, subtitle, dirChain, isFile, opts), nil
}

// ParseWithLabels 执行带站点标签融合的完整识别（供搜种引擎传入 torrent.Labels）。
func (e *Engine) ParseWithLabels(_ context.Context, title string, subtitle string, labels []string) (*domain.ParsedMedia, error) {
	opts := e.snapshotOptions()
	if len(labels) > 0 {
		opts.SiteLabels = append(append([]string(nil), opts.SiteLabels...), labels...)
	}
	return ParseWithOptions(title, subtitle, nil, false, opts), nil
}

// ParseWithExtra 执行带站点标签与附加自定义识别词（如订阅级 CustomWords）叠加的完整识别。
func (e *Engine) ParseWithExtra(_ context.Context, title string, subtitle string, labels []string, extraCustomWords []string) (*domain.ParsedMedia, error) {
	opts := e.snapshotOptions()
	if len(labels) > 0 {
		opts.SiteLabels = append(append([]string(nil), opts.SiteLabels...), labels...)
	}
	if len(extraCustomWords) > 0 {
		merged := make([]string, 0, len(extraCustomWords)+len(opts.CustomIdentifiers))
		merged = append(merged, extraCustomWords...)
		merged = append(merged, opts.CustomIdentifiers...)
		opts.CustomIdentifiers = merged
	}
	return ParseWithOptions(title, subtitle, nil, false, opts), nil
}

// ParseBatch 实现 domain.MediaRecognizer 接口：批量无锁识别。
func (e *Engine) ParseBatch(ctx context.Context, items []domain.RecognizeInput) ([]*domain.ParsedMedia, error) {
	opts := e.snapshotOptions()
	out := make([]*domain.ParsedMedia, len(items))
	for i, item := range items {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		out[i] = ParseWithOptions(item.Title, item.Subtitle, item.DirChain, item.IsFile, opts)
	}
	return out, nil
}

// ParseTitle 快捷解析标题+副标题（无状态默认配置）。
func ParseTitle(title, subtitle string) *domain.ParsedMedia {
	return ParseWithOptions(title, subtitle, nil, false, ParseOptions{})
}

// ParsePath 快捷解析文件路径（自动拆解 DirChain 并启用 Dialect D 归档幂等反解析）。
func ParsePath(filePath string, opts ...ParseOptions) *domain.ParsedMedia {
	var o ParseOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	return ParseWithOptions(filePath, "", nil, true, o)
}

// ParseWithOptions 执行 NeoLex v2 完整流水线（Stage 0 Overlay -> Stage 1 Lexer -> Stage 2 Dialect -> Stage 3 Negation -> Stage 4 Arbiter）。
func ParseWithOptions(title, subtitle string, dirChain []string, isFile bool, opts ParseOptions) *domain.ParsedMedia {
	rawTitle := strings.TrimSpace(title)
	rawSub := strings.TrimSpace(subtitle)

	pm := &domain.ParsedMedia{
		IsFile:       isFile,
		OrgString:    rawTitle,
		Subtitle:     rawSub,
		DirChain:     append([]string(nil), dirChain...),
		Type:         domain.MediaTypeUnknown,
		SourceEngine: "neolex_v2",
	}
	if rawTitle == "" {
		pm.OverallConfidence = 0
		pm.AmbiguityFlags = []domain.AmbiguityFlag{domain.FlagLowConfidence}
		return pm
	}

	// 预处理 TTG RSS `{@}` 点号转义（如 `DDP5{@}1` / `H{@}265` / `TrueHD 7{@}1`），99.9% 标题零分配跳过
	if strings.Contains(rawTitle, "{@}") {
		rawTitle = unescapeTTGDotToken(rawTitle)
	}

	var mergedWords []string
	if len(opts.CustomIdentifiers) > 0 || len(opts.SyncedWords) > 0 || len(opts.WordsSyncSources) > 0 {
		mergedWords = MergeCustomWords(OverlayConfig{
			CustomIdentifiers: opts.CustomIdentifiers,
			SyncedWords:       opts.SyncedWords,
			WordsSyncSources:  opts.WordsSyncSources,
		})
	}

	// ---------------- Stage 0: 非破坏性词表 Overlay ----------------
	var overlayRes OverlayResult
	if len(mergedWords) > 0 || len(opts.EpisodeFormatRules) > 0 || explicitAnchorHintAC.ContainsAny(rawTitle) {
		overlayRes = ApplyOverlay(rawTitle, mergedWords, opts.EpisodeFormatRules)
	} else {
		overlayRes = OverlayResult{OriginalText: rawTitle, PreparedText: rawTitle}
	}
	pm.SpanMaps = overlayRes.SpanMaps
	pm.ApplyWords = overlayRes.AppliedWords
	if len(overlayRes.AppliedWords) > 0 {
		pm.CustomWords = append([]string(nil), overlayRes.AppliedWords...)
	}

	// ---------------- Stage 1: 零回溯 Lexer & 括号 AST ----------------
	tree := ScanLexTree(overlayRes.PreparedText, dirChain, isFile)
	pm.IsFile = tree.IsFile
	if len(tree.DirChain) > 0 {
		pm.DirChain = tree.DirChain
	}
	pm.Tokens = tree.StaticTokens

	// ---------------- Stage 2: 四大正交命名方言解析 ----------------
	ev := parseTitleWithDialect(tree, overlayRes.PreparedText, opts)
	mergeAnchor(&overlayRes.Anchor, ev.ExplicitAnchor)

	// 若未应用自定义词前需要记录 OriginalName，同时检测自定义识别词是否显式剥离了原主标题中的季号（如 `Soul Land S02 => Soul Land II `）
	seasonStrippedByWords := false
	if len(overlayRes.AppliedWords) > 0 {
		origTree := ScanLexTree(rawTitle, dirChain, isFile)
		origEv := parseTitleWithDialect(origTree, rawTitle, ParseOptions{
			CustomReleaseGroups: opts.CustomReleaseGroups,
			ContentVariantRules: opts.ContentVariantRules,
		})
		pm.OriginalName = preferredTitle(origEv.CNName, origEv.ENName)
		if origEv.BeginSeason != nil && ev.BeginSeason == nil {
			seasonStrippedByWords = true
		}
	}

	// EpisodeFormatRuleTable 自定义集数定位兜底（主标题无集号时生效）
	if ev.BeginEpisode == nil && len(opts.EpisodeFormatRules) > 0 {
		if s, b, e, ok := ApplyEpisodeFormatRules(overlayRes.PreparedText, opts.EpisodeFormatRules); ok {
			if ev.BeginSeason == nil && s != nil {
				ev.BeginSeason = s
				ev.TotalSeason = 1
			}
			if b != nil {
				ev.BeginEpisode = b
				ev.EndEpisode = e
				if e != nil && *e >= *b {
					ev.TotalEpisode = *e - *b + 1
				} else {
					ev.TotalEpisode = 1
				}
				ev.Type = domain.MediaTypeTV
			}
		}
	}

	// ---------------- Stage 3: 否定作用域与说明长尾隔离 ----------------
	// 若存在自定义识别词或显式锚点，同时对副标题安全执行 Stage 0 词表 Overlay
	preparedSub := rawSub
	if rawSub != "" && (len(mergedWords) > 0 || explicitAnchorHintAC.ContainsAny(rawSub)) {
		subOv := ApplyOverlay(rawSub, mergedWords, nil)
		preparedSub = subOv.PreparedText
		mergeAnchor(&overlayRes.Anchor, subOv.Anchor)
		for _, w := range subOv.AppliedWords {
			pm.ApplyWords = appendUnique(pm.ApplyWords, w)
			pm.CustomWords = appendUnique(pm.CustomWords, w)
		}
	}
	negRes := AnalyzeNegationAndDescription(overlayRes.PreparedText, preparedSub)
	pm.Negated = negRes.Negated

	// 解析副标题并遵循主标题优先原则融合（HTML 富文本副标题跳过季集/片名/变体提取，防止历史说明污染）
	if preparedSub != "" && !negRes.IsHTMLSubtitle {
		subEv := parseSubtitleEvidence(negRes.CleanSubtitle, negRes.TagSubtitle, &ev)
		if seasonStrippedByWords {
			// 自定义识别词已主动剥离原主标题季号（归入独立作品第 1 季），禁止被副标题残留的旧季号（如「第二季」）覆写回原季
			subEv.BeginSeason = nil
			subEv.EndSeason = nil
			subEv.TotalSeason = 0
		}
		mergeSubtitleIntoEvidence(&ev, subEv, negRes)
		// 副标题安全变体兜底（主标题无变体且为剧集/未知类型时触发）
		if ev.ContentVariant == domain.VariantMain {
			ev.ContentVariant = GetContentVariantMatcher(opts.ContentVariantRules).MatchSubtitleSafe(preparedSub)
		}
	}

	// 站点标签融合（受 NegatedFeatures 约束）
	mergeSiteLabelsIntoEvidence(&ev, opts.SiteLabels, negRes.Negated)

	// 若主标题自身存在否定特征（如标题写 "无DV" / "不含杜比"），清理被否定的特效与标签
	applyNegationFilter(&ev, negRes.Negated)

	// ---------------- 显式锚点最高优先级覆盖 ----------------
	applyExplicitAnchor(&ev, pm, overlayRes.Anchor)

	// 自定义占位符提取（CustomizationMarkers）
	if len(opts.CustomizationMarkers) > 0 {
		pm.Customization = matchCustomization(rawTitle+" "+rawSub, opts.CustomizationMarkers)
	}

	// ---------------- Stage 4: 多源证据置信度仲裁与落盘 ----------------
	populateParsedMedia(pm, ev)
	scoreConfidenceAndFlags(pm, ev, tree)
	return pm
}

func preferredTitle(cn, en string) string {
	if cn != "" && isAllChineseName(cn) {
		return cn
	}
	if en != "" {
		return en
	}
	return cn
}

func mergeSiteLabelsIntoEvidence(ev *dialectEvidence, labels []string, neg domain.NegatedFeatures) {
	for _, raw := range labels {
		l := strings.TrimSpace(raw)
		if l == "" {
			continue
		}
		switch {
		case strings.Contains(l, "特效"):
			if !neg.NoEffectSub {
				ev.SubtitleTags = appendUnique(ev.SubtitleTags, "特效字幕")
			}
		case strings.Contains(l, "中字") || strings.Contains(l, "中文"):
			if !neg.NoChineseSub {
				ev.SubtitleTags = appendUnique(ev.SubtitleTags, "中字")
			}
		case strings.Contains(l, "国语") || strings.Contains(l, "國語") || strings.Contains(l, "国配"):
			if !neg.NoMandarin {
				ev.AudioTags = appendUnique(ev.AudioTags, "国语")
			}
		case strings.Contains(l, "粤语") || strings.Contains(l, "粵語") || strings.Contains(l, "粤配"):
			if !neg.NoCantonese {
				ev.AudioTags = appendUnique(ev.AudioTags, "粤语")
			}
		case strings.EqualFold(l, "DIY") || strings.Contains(l, "DIY"):
			if !neg.NoDIY {
				switch ev.ResourceType {
				case "BluRay":
					ev.ResourceType = "BluRay DIY"
				case "UHD BluRay":
					ev.ResourceType = "UHD BluRay DIY"
				}
			}
		}
	}
}

func applyNegationFilter(ev *dialectEvidence, neg domain.NegatedFeatures) {
	if neg.NoDIY {
		switch ev.ResourceType {
		case "BluRay DIY":
			ev.ResourceType = "BluRay"
		case "UHD BluRay DIY":
			ev.ResourceType = "UHD BluRay"
		}
	}
	if neg.NoDV && ev.ResourceEffect != "" {
		var kept []string
		for _, p := range strings.Fields(ev.ResourceEffect) {
			if strings.EqualFold(p, "DV") || strings.EqualFold(p, "DoVi") {
				continue
			}
			kept = append(kept, p)
		}
		ev.ResourceEffect = strings.Join(kept, " ")
		ev.DynamicRange = deriveDynamicRange(kept)
		ev.DVProfile = ""
	}
	if neg.NoHDR && ev.ResourceEffect != "" {
		var kept []string
		for _, p := range strings.Fields(ev.ResourceEffect) {
			if strings.HasPrefix(strings.ToUpper(p), "HDR") {
				continue
			}
			kept = append(kept, p)
		}
		ev.ResourceEffect = strings.Join(kept, " ")
		ev.DynamicRange = deriveDynamicRange(kept)
	}
	if neg.NoChineseSub {
		ev.SubtitleTags = removeString(ev.SubtitleTags, "中字")
	}
	if neg.NoEffectSub {
		ev.SubtitleTags = removeString(ev.SubtitleTags, "特效字幕")
	}
	if neg.NoMandarin {
		ev.AudioTags = removeString(ev.AudioTags, "国语")
	}
	if neg.NoCantonese {
		ev.AudioTags = removeString(ev.AudioTags, "粤语")
	}
	if neg.NoAtmos {
		ev.AudioTags = removeString(ev.AudioTags, "Atmos")
	}
}

func removeString(xs []string, target string) []string {
	if len(xs) == 0 {
		return xs
	}
	out := xs[:0]
	for _, x := range xs {
		if x != target {
			out = append(out, x)
		}
	}
	return out
}

func applyExplicitAnchor(ev *dialectEvidence, pm *domain.ParsedMedia, anc ExplicitAnchor) {
	if anc.TMDBID != nil {
		v := *anc.TMDBID
		pm.ExplicitTMDBID = &v
	}
	if anc.DoubanID != "" {
		pm.ExplicitDoubanID = anc.DoubanID
	}
	if anc.BangumiID != nil {
		v := *anc.BangumiID
		pm.ExplicitBangumiID = &v
	}
	if anc.AnilistID != nil {
		v := *anc.AnilistID
		pm.ExplicitAnilistID = &v
	}
	if anc.EpisodeGroup != "" {
		pm.EpisodeGroup = anc.EpisodeGroup
	}
	if anc.MediaType != "" && anc.MediaType != domain.MediaTypeUnknown {
		pm.ExplicitType = anc.MediaType
		ev.Type = anc.MediaType
	}
	if anc.BeginSeason != nil {
		b := *anc.BeginSeason
		ev.BeginSeason = &b
		if anc.EndSeason != nil && *anc.EndSeason >= b {
			e := *anc.EndSeason
			ev.EndSeason = &e
			ev.TotalSeason = e - b + 1
		} else {
			ev.EndSeason = nil
			ev.TotalSeason = 1
		}
		if ev.Type == domain.MediaTypeUnknown {
			ev.Type = domain.MediaTypeTV
		}
	}
	if anc.BeginEpisode != nil {
		b := *anc.BeginEpisode
		ev.BeginEpisode = &b
		if anc.EndEpisode != nil && *anc.EndEpisode >= b {
			e := *anc.EndEpisode
			ev.EndEpisode = &e
			ev.TotalEpisode = e - b + 1
		} else {
			ev.EndEpisode = nil
			ev.TotalEpisode = 1
		}
		if ev.Type == domain.MediaTypeUnknown {
			ev.Type = domain.MediaTypeTV
		}
	}
}

func populateParsedMedia(pm *domain.ParsedMedia, ev dialectEvidence) {
	pm.Dialect = ev.Dialect
	pm.Type = ev.Type
	if pm.Type == "" {
		pm.Type = domain.MediaTypeUnknown
	}
	pm.CNName = ev.CNName
	pm.ENName = ev.ENName
	pm.JPName = ev.JPName
	pm.SubtitleCNName = ev.SubtitleCNName
	pm.Title = preferredTitle(ev.CNName, ev.ENName)
	pm.Year = ev.Year
	pm.BeginSeason = ev.BeginSeason
	pm.EndSeason = ev.EndSeason
	pm.TotalSeason = ev.TotalSeason
	pm.BeginEpisode = ev.BeginEpisode
	pm.EndEpisode = ev.EndEpisode
	pm.EpisodeList = ev.EpisodeList
	pm.TotalEpisode = ev.TotalEpisode
	pm.SeasonEpisode = FormatSeasonEpisode(pm)
	pm.Part = ev.Part
	pm.Disc = ev.Disc
	pm.ResourceType = ev.ResourceType
	pm.ResourceEffect = ev.ResourceEffect
	pm.ResourcePix = ev.ResourcePix
	pm.ResourceTeam = ev.ResourceTeam
	pm.ReleaseGroupSource = ev.ReleaseGroupSource
	pm.VideoEncode = ev.VideoEncode
	pm.VideoBit = ev.VideoBit
	pm.AudioEncode = ev.AudioEncode
	pm.AudioChannels = ev.AudioChannels
	pm.DynamicRange = ev.DynamicRange
	pm.DVProfile = ev.DVProfile
	if pm.DVProfile == "" && !pm.Negated.NoDV {
		pm.DVProfile = inferParsedDVProfile(pm, ev.SubHasDV)
	}
	if ev.SubHasDV && !pm.Negated.NoDV && pm.DVProfile != "" && pm.DynamicRange == "" {
		pm.DynamicRange = "DoVi"
	}
	pm.NegatedFeatures = flattenNegatedFeatures(pm.Negated)
	pm.WebSource = ev.WebSource
	pm.Edition = ev.Edition
	pm.FPS = ev.FPS
	pm.SubtitleTags = ev.SubtitleTags
	pm.AudioTags = ev.AudioTags
	pm.ContentVariant = ev.ContentVariant
}

// scoreConfidenceAndFlags 实现 Stage 4 字段级置信度仲裁与歧义标记（供 extmodel 决定是否调用 TSLM 兜底）。
func scoreConfidenceAndFlags(pm *domain.ParsedMedia, ev dialectEvidence, tree LexTree) {
	titleConf := 0.92
	epConf := 0.95
	var flags []domain.AmbiguityFlag

	if pm.Title == "" {
		titleConf = 0.15
		flags = append(flags, domain.FlagLowConfidence)
	}
	if ev.IsNumericOnlyTitle {
		titleConf = 0.65
		flags = append(flags, domain.FlagTitleNumericOnly)
	}
	if len(ev.YearsFound) >= 2 && ev.Dialect != domain.DialectArchive {
		// 主标题出现多个不相同年份候选（且无显式目录锁定）
		titleConf -= 0.12
		flags = append(flags, domain.FlagYearConflict)
	}
	if ev.HasMultiSlashTitle && (pm.CNName == "" || pm.ENName == "") {
		titleConf -= 0.10
		flags = append(flags, domain.FlagMultiSlashTitle)
	}
	if ev.ZeroEpSuspected {
		epConf -= 0.20
		flags = append(flags, domain.FlagZeroEpisodeSuspected)
	}
	if pm.Type == domain.MediaTypeTV && pm.BeginSeason == nil && pm.BeginEpisode == nil && pm.TotalEpisode == 0 {
		epConf = 0.55
		flags = append(flags, domain.FlagSeasonEpisodeUnclear)
	}
	// 归档路径带显式 TMDB ID 极高置信
	if pm.ExplicitTMDBID != nil && pm.Title != "" {
		titleConf = 0.99
		epConf = 0.99
	} else if ev.Dialect == domain.DialectArchive && pm.Title != "" && pm.Year != "" {
		titleConf = 0.97
	}
	// 避免未使用 tree
	if len(tree.StaticTokens) > 0 && pm.Title != "" && titleConf < 0.95 && len(flags) == 0 {
		titleConf += 0.03
	}

	if titleConf < 0 {
		titleConf = 0
	} else if titleConf > 1 {
		titleConf = 1
	}
	if epConf < 0 {
		epConf = 0
	} else if epConf > 1 {
		epConf = 1
	}

	overall := titleConf*0.65 + epConf*0.35
	if overall < 0.85 && !containsAmbiguityFlag(flags, domain.FlagLowConfidence) {
		flags = append(flags, domain.FlagLowConfidence)
	}

	pm.TitleConfidence = titleConf
	pm.EpisodeConfidence = epConf
	pm.OverallConfidence = overall
	pm.Confidence = overall
	pm.AmbiguityFlags = flags
}

func flattenNegatedFeatures(n domain.NegatedFeatures) []string {
	var out []string
	if n.NoDIY {
		out = append(out, "NO_DIY")
	}
	if n.NoDV {
		out = append(out, "NO_DV")
	}
	if n.NoHDR {
		out = append(out, "NO_HDR")
	}
	if n.NoChineseSub {
		out = append(out, "NO_ZH_SUB")
	}
	if n.NoEffectSub {
		out = append(out, "NO_EFFECT_SUB")
	}
	if n.NoMandarin {
		out = append(out, "NO_MANDARIN")
	}
	if n.NoCantonese {
		out = append(out, "NO_CANTONESE")
	}
	if n.NoAtmos {
		out = append(out, "NO_ATMOS")
	}
	return out
}

var (
	// 严格绑定 DV/杜比/Profile/dvhe/BL+ 上下文，与 filter.ClassifyDVProfile 100% 口径一致，防止 Mel Gibson / Persona 5 / 双层巴士误伤
	reArbiterExpP7 = regexp.MustCompile(
		`(?i)(?:^|[^A-Za-z0-9])(?:Profile[\s._\-]*7(?:\.6)?|dv(?:he|h1)\.07(?:\.[0-9A-F]{2})?|BL\+EL\+RPU)(?:$|[^A-Za-z0-9])|` +
			`(?:(?:^|[^A-Za-z0-9])(?:DV|DoVi|Dolby[\s._\-]*Vision)|杜比(?:[视視]界)?)[\s._/\-]*(?:P7(?:\.6)?|FEL|MEL)(?:$|[^A-Za-z0-9])|` +
			`(?:^|[^A-Za-z0-9])(?:P7(?:\.6)?|FEL|MEL)[\s._/\-]*(?:DV|DoVi|杜比|BL\+EL)|` +
			`(?:双层|雙層)[\s._/\-]*(?:杜比|DV|DoVi)|` +
			`(?:杜比(?:[视視]界)?|(?:^|[^A-Za-z0-9])(?:DV|DoVi))[\s._/\-]*(?:双层|雙層)`,
	)
	reArbiterExpP8 = regexp.MustCompile(
		`(?i)(?:^|[^A-Za-z0-9])(?:Profile[\s._\-]*8(?:\.[014])?|dv(?:he|h1)\.08(?:\.[0-9A-F]{2})?)(?:$|[^A-Za-z0-9])|` +
			`(?:(?:^|[^A-Za-z0-9])(?:DV|DoVi|Dolby[\s._\-]*Vision)|杜比(?:[视視]界)?)[\s._/\-]*P8(?:\.[014])?(?:$|[^A-Za-z0-9])|` +
			`(?:^|[^A-Za-z0-9])P8(?:\.[014])?[\s._/\-]*(?:DV|DoVi|杜比)|` +
			`(?:单层|單層)[\s._/\-]*(?:杜比|DV|DoVi)|` +
			`(?:杜比(?:[视視]界)?|(?:^|[^A-Za-z0-9])(?:DV|DoVi))[\s._/\-]*(?:单层|單層)`,
	)
	reArbiterExpP5 = regexp.MustCompile(
		`(?i)(?:^|[^A-Za-z0-9])(?:Profile[\s._\-]*5(?:\.0)?|dv(?:he|h1)\.05(?:\.[0-9A-F]{2})?)(?:$|[^A-Za-z0-9])|` +
			`(?:(?:^|[^A-Za-z0-9])(?:DV|DoVi|Dolby[\s._\-]*Vision)|杜比(?:[视視]界)?)[\s._/\-]*P5(?:\.0)?(?:$|[^A-Za-z0-9])|` +
			`(?:^|[^A-Za-z0-9])P5(?:\.0)?[\s._/\-]*(?:DV|DoVi|杜比)`,
	)
	reArbiterBDEncode = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:x\.?265|BDRip|BRRip|mUHD|Encode)(?:$|[^A-Za-z0-9])`)
	reTTGDotEscape    = regexp.MustCompile(`([A-Za-z0-9])\{@\}([0-9])`)
)

func unescapeTTGDotToken(s string) string {
	return reTTGDotEscape.ReplaceAllString(s, "$1.$2")
}

// inferParsedDVProfile 轻量零回溯推导 ParsedMedia.DVProfile（与 L2 filter.ClassifyDVProfile 边界 100% 一致，遵守 DAG 不导包）。
func inferParsedDVProfile(pm *domain.ParsedMedia, subHasDV bool) string {
	if pm == nil {
		return ""
	}
	hasDV := subHasDV || strings.Contains(strings.ToUpper(pm.DynamicRange), "DV") || strings.Contains(strings.ToUpper(pm.ResourceEffect), "DV")
	if !hasDV {
		return ""
	}
	combined := pm.OrgString
	if pm.Subtitle != "" {
		combined = pm.OrgString + " " + pm.Subtitle
	}
	p7 := (containsFoldASCII(combined, "p7") || containsFoldASCII(combined, "profile") || containsFoldASCII(combined, "dvhe.07") || containsFoldASCII(combined, "dvh1.07") || containsFoldASCII(combined, "fel") || containsFoldASCII(combined, "mel") || containsFoldASCII(combined, "bl+el") || strings.Contains(combined, "双层") || strings.Contains(combined, "雙層")) && reArbiterExpP7.MatchString(combined)
	p8 := (containsFoldASCII(combined, "p8") || containsFoldASCII(combined, "profile") || containsFoldASCII(combined, "dvhe.08") || containsFoldASCII(combined, "dvh1.08") || strings.Contains(combined, "单层") || strings.Contains(combined, "單層")) && reArbiterExpP8.MatchString(combined)
	p5 := (containsFoldASCII(combined, "p5") || containsFoldASCII(combined, "profile") || containsFoldASCII(combined, "dvhe.05") || containsFoldASCII(combined, "dvh1.05")) && reArbiterExpP5.MatchString(combined)
	if p7 && !p8 && !p5 {
		return "DVP7"
	}
	if p8 && !p7 && !p5 {
		return "DVP8"
	}
	if p5 && !p8 && !p7 {
		return "DVP5"
	}
	if p7 || p8 || p5 {
		return "GRAY"
	}
	upperType := strings.ToUpper(pm.ResourceType)
	upperVC := strings.ToUpper(pm.VideoEncode)
	upperEff := strings.ToUpper(pm.ResourceEffect + " " + pm.DynamicRange)
	hasHDR := !pm.Negated.NoHDR && (strings.Contains(upperEff, "HDR") || strings.Contains(upperEff, "HLG"))
	hasHybrid := containsFoldASCII(combined, "hybrid")
	hasRemux := strings.Contains(upperType, "REMUX")
	hasWeb := strings.Contains(upperType, "WEB")
	// 严格识别蓝光重编码（含 "x265 10bit"、"x265"、"BDRIP"、"mUHD"、"Encode"），禁止重编码落入 DVP7！
	hasBDEncode := strings.Contains(upperVC, "X265") ||
		strings.Contains(upperType, "BDRIP") ||
		((containsFoldASCII(combined, "265") || containsFoldASCII(combined, "bdrip") || containsFoldASCII(combined, "brrip") || containsFoldASCII(combined, "muhd") || containsFoldASCII(combined, "encode")) && reArbiterBDEncode.MatchString(combined))

	if hasRemux && !hasWeb {
		if hasHybrid {
			return "GRAY"
		}
		return "DVP7"
	}
	if hasWeb && !hasRemux {
		if hasHDR || hasHybrid {
			return "DVP8"
		}
		return "DVP5"
	}
	if hasBDEncode && !hasWeb && !hasRemux {
		return "DVP8"
	}
	if !hasHybrid && !hasRemux && !hasBDEncode && !hasWeb && (strings.Contains(upperType, "BLURAY") || strings.Contains(upperType, "BD")) {
		return "DVP7"
	}
	return "GRAY"
}

func containsAmbiguityFlag(flags []domain.AmbiguityFlag, target domain.AmbiguityFlag) bool {
	for _, f := range flags {
		if f == target {
			return true
		}
	}
	return false
}

func matchCustomization(text string, markers []string) string {
	var hits []string
	for _, raw := range markers {
		m := strings.TrimSpace(raw)
		if m == "" || strings.HasPrefix(m, "#") {
			continue
		}
		if hasOverlayReDoSRisk(m) {
			continue
		}
		re, err := regexp.Compile("(?i)" + m)
		if err != nil {
			if strings.Contains(strings.ToLower(text), strings.ToLower(m)) {
				hits = appendUnique(hits, m)
			}
			continue
		}
		if loc := re.FindString(text); loc != "" {
			hits = appendUnique(hits, loc)
		}
	}
	return strings.Join(hits, ".")
}

// FormatSeasonString 将 BeginSeason / EndSeason 格式化为标准 MoviePilot 季串（如 "S01" / "S01-S02" / ""）。
// 电视剧有明确集号但缺省季号时对齐老版默认补 "S01"。
func FormatSeasonString(pm *domain.ParsedMedia) string {
	if pm == nil {
		return ""
	}
	if pm.BeginSeason == nil {
		if pm.Type == domain.MediaTypeTV && pm.BeginEpisode != nil {
			return "S01"
		}
		return ""
	}
	b := *pm.BeginSeason
	if pm.EndSeason != nil && *pm.EndSeason > b {
		return formatSNum(b) + "-" + formatSNum(*pm.EndSeason)
	}
	return formatSNum(b)
}

// FormatEpisodeString 将 BeginEpisode / EndEpisode 格式化为标准 MoviePilot 集串（如 "E01" / "E01-E12" / ""）。
func FormatEpisodeString(pm *domain.ParsedMedia) string {
	if pm == nil || pm.BeginEpisode == nil {
		return ""
	}
	b := *pm.BeginEpisode
	if pm.EndEpisode != nil && *pm.EndEpisode > b {
		return formatENum(b) + "-" + formatENum(*pm.EndEpisode)
	}
	return formatENum(b)
}

// FormatSeasonEpisode 将季集拼为标准 "S01E01" / "S01E01-E02" 供模板渲染。
func FormatSeasonEpisode(pm *domain.ParsedMedia) string {
	if pm == nil {
		return ""
	}
	s := FormatSeasonString(pm)
	e := FormatEpisodeString(pm)
	if s == "" && e != "" {
		s = "S01"
	}
	return s + e
}

// FormatEditionCombined 返回兼容旧 meta.edition 的片源+特效组合串（如 "BluRay 3D" / "WEB-DL"）。
func FormatEditionCombined(pm *domain.ParsedMedia) string {
	if pm == nil {
		return ""
	}
	if pm.ResourceType != "" && pm.ResourceEffect != "" {
		return pm.ResourceType + " " + pm.ResourceEffect
	}
	if pm.ResourceType != "" {
		return pm.ResourceType
	}
	return pm.ResourceEffect
}

func formatSNum(n int) string {
	if n < 10 {
		return "S0" + strconvItoa(n)
	}
	return "S" + strconvItoa(n)
}

func formatENum(n int) string {
	if n < 10 {
		return "E0" + strconvItoa(n)
	}
	return "E" + strconvItoa(n)
}

func strconvItoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}

// suppressUnusedPath 确保 path 包保留。
var _ = path.Clean
