package filter

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

type resTokenKind uint8

const (
	resCustom resTokenKind = iota
	res4K
	res1080P
	res720P
	res480P
)

type sourceTokenKind uint8

const (
	srcCustom sourceTokenKind = iota
	srcBluDisc
	srcBluRay
	srcRemux
	srcPureWebDL
	srcWebDL
	srcBDRip
	srcHDTV
	srcCamTS
	srcDVD
	srcEncode
)

type codecTokenKind uint8

const (
	codecCustom codecTokenKind = iota
	codecH265
	codecH264
	codecAV1
)

type dynamicTokenKind uint8

const (
	dynUnknown dynamicTokenKind = iota
	dynDVP8
	dynDVP7
	dynDVP5
	dynDolby
	dynHDR10P
	dynHDRVivid
	dynEDR
	dynHDR
	dynHLG
	dynSDR
)

type l3FeatureKind uint8

const (
	l3FeatUnknown l3FeatureKind = iota
	l3FeatTeam
	l3FeatSeedersGE
	l3FeatDVP8
	l3FeatDVP7
	l3FeatDVP5
	l3FeatDolby
	l3FeatHDR10P
	l3FeatHDRVivid
	l3FeatEDR
	l3FeatHDR
	l3FeatHLG
	l3FeatSDR
	l3FeatChineseSub
	l3FeatEffectSub
	l3FeatMandarin
	l3FeatCantonese
	l3FeatAtmos
	l3FeatTrueHD
	l3FeatDTSHD
	l3FeatFLAC
	l3FeatAV1
	l3FeatFreeleech
	l3FeatOfficial
	l3FeatDIY
	l3FeatRemux
	l3FeatBluRay
	l3FeatBDRip
	l3FeatPureWebDL
	l3FeatWebDL
	l3FeatHQ
	l3FeatHighAudio
	l3FeatComplete
	l3Feat4K
	l3Feat1080P
	l3FeatH265
	l3FeatH264
	l3Feat60FPS
	l3Feat3D
)

type compiledPattern struct {
	raw     string
	matcher SafeRegex
	err     error
}

type compiledResToken struct {
	kind  resTokenKind
	lower string
	raw   string
}

type compiledSourceToken struct {
	kind  sourceTokenKind
	upper string
	raw   string
}

type compiledCodecToken struct {
	kind  codecTokenKind
	upper string
}

type compiledTeamTerm struct {
	raw      string
	lower    string
	dashPat  string
	atPat    string
	brkPat   string
	cnBrkPat string
}

type compiledL1Gates struct {
	blockedRes          []compiledResToken
	blockedSources      []compiledSourceToken
	blockDVP5           bool
	requireChineseSub   bool
	requireMandarin     bool
	blockHitAndRun      bool
	blockNoRepost       bool
	requireFreeleech    bool
	maxDownloadFactor   float64
	hasAllowVariants    bool
	allowAllVariants    bool
	allowVariants       []string
	minSizeGBPerEpisode float64
	maxSizeGBPerEpisode float64
	minSeeders          int
	excludePatterns     []compiledPattern
	includePatterns     []compiledPattern
	excludeRuleIDs      []string
	includeRuleIDs      []string
	l1PassedTrace       domain.FilterTraceItem
	l1PrePassedTrace    domain.FilterTraceItem
	preRejectPrefix     string
	preLabelPrefix      string
}

type compiledL2Tier struct {
	resolutions   []compiledResToken
	sources       []compiledSourceToken
	videoCodecs   []compiledCodecToken
	dynamic       []dynamicTokenKind
	customRuleIDs []string
	matchRegex    *compiledPattern
	tierName      string
	passTrace     domain.FilterTraceItem
}

type compiledL3Weight struct {
	ruleID            string
	label             string
	labelIsRulePrefix bool
	weight            int
	linkedRuleID      string
	featureKind       l3FeatureKind
	teamTerms         []compiledTeamTerm
	minSeeders        int
	regexPat          *compiledPattern
	passTrace         domain.FilterTraceItem
}

type compiledProfile struct {
	raw           domain.StructuredFilterProfile
	name          string
	isPreFilter   bool
	isSpecialized bool
	mediaType     domain.MediaType
	categories    []string
	tierCount     int
	l1            compiledL1Gates
	l2Tiers       []compiledL2Tier
	l3Weights     []compiledL3Weight
}

type compiledCustomRule struct {
	raw          domain.CustomFilterRule
	label        string
	includeRe    *compiledPattern
	excludeRe    *compiledPattern
	excludeOnly  bool
	hasSizeRange bool
	minGB        float64
	maxGB        float64
	minSeeders   int
}

type scenePrecomputedPool struct {
	pool          []*compiledProfile
	preFiltersAny []*compiledProfile
	preFiltersMov []*compiledProfile
	preFiltersTV  []*compiledProfile
}

type engineSnapshot struct {
	profiles               map[string]*compiledProfile
	orderedEnabled         []*compiledProfile
	scenePools             map[string]*scenePrecomputedPool
	defaultPool            *scenePrecomputedPool
	hasAnyExplicitPre      bool
	explicitAliasFallback  *compiledProfile
	genericDefaultFallback *compiledProfile
	customRules            map[string]*compiledCustomRule
	rawProfiles            map[string]domain.StructuredFilterProfile
	rawCustomRules         map[string]domain.CustomFilterRule
}

var (
	defaultCompiledProfile = compileProfile(cloneProfile(DefaultStructuredProfile()))
	emptyParsedMedia       domain.ParsedMedia
	emptyTorrentInfo       domain.TorrentInfo
	emptyEvalDecision      = domain.FilterDecision{}
)

type compiledProfileCacheSlot struct {
	fp uint64
	cp *compiledProfile
}

var profileCacheSlots [64]atomic.Pointer[compiledProfileCacheSlot]

func compileProfileCached(p domain.StructuredFilterProfile) *compiledProfile {
	fp := fingerprintProfile(&p)
	slot := profileCacheSlots[fp&63].Load()
	if slot != nil && slot.fp == fp && profileEqual(&slot.cp.raw, &p) {
		return slot.cp
	}
	cp := compileProfile(cloneProfile(p))
	profileCacheSlots[fp&63].Store(&compiledProfileCacheSlot{fp: fp, cp: cp})
	return cp
}

func compilePattern(raw string) *compiledPattern {
	pat := strings.TrimSpace(raw)
	if pat == "" {
		return nil
	}
	re, err := CompileSafeRegex(pat)
	return &compiledPattern{raw: pat, matcher: re, err: err}
}

func classifyResToken(raw string) compiledResToken {
	low := strings.ToLower(strings.TrimSpace(raw))
	var k resTokenKind
	switch low {
	case "4k", "2160p", "uhd":
		k = res4K
	case "1080p", "1080i", "fhd":
		k = res1080P
	case "720p", "hd":
		k = res720P
	case "480p", "576p", "sd":
		k = res480P
	default:
		k = resCustom
	}
	return compiledResToken{kind: k, lower: low, raw: raw}
}

func classifySourceToken(raw string) compiledSourceToken {
	up := strings.ToUpper(strings.TrimSpace(raw))
	var k sourceTokenKind
	switch up {
	case "BLU", "BLURAY_DISC", "原盘":
		k = srcBluDisc
	case "BLURAY", "BLU-RAY":
		k = srcBluRay
	case "REMUX":
		k = srcRemux
	case "PUREWEBDL", "PURE_WEBDL":
		k = srcPureWebDL
	case "WEBDL", "WEB-DL", "WEBRIP", "WEB":
		k = srcWebDL
	case "BDRIP", "BRRIP":
		k = srcBDRip
	case "HDTV":
		k = srcHDTV
	case "CAM", "TS", "TC", "SCR":
		k = srcCamTS
	case "DVD", "DVDRIP":
		k = srcDVD
	case "ENCODE", "BDRIP_ENCODE":
		k = srcEncode
	default:
		k = srcCustom
	}
	return compiledSourceToken{kind: k, upper: up, raw: raw}
}

func classifyCodecToken(raw string) compiledCodecToken {
	up := strings.ToUpper(strings.TrimSpace(raw))
	var k codecTokenKind
	switch up {
	case "H265", "H.265", "HEVC", "X265":
		k = codecH265
	case "H264", "H.264", "AVC", "X264":
		k = codecH264
	case "AV1":
		k = codecAV1
	default:
		k = codecCustom
	}
	return compiledCodecToken{kind: k, upper: up}
}

func classifyDynamicToken(raw string) dynamicTokenKind {
	norm := strings.ToUpper(strings.TrimSpace(raw))
	norm = strings.ReplaceAll(norm, " ", "")
	norm = strings.ReplaceAll(norm, "-", "")
	norm = strings.ReplaceAll(norm, "_", "")
	switch norm {
	case "DVP8", "DOLBYP8":
		return dynDVP8
	case "DVP7", "DOLBYP7":
		return dynDVP7
	case "DVP5", "DOLBYP5":
		return dynDVP5
	case "DOLBY", "DV", "DOVI", "DOLBYVISION":
		return dynDolby
	case "HDR10+", "HDR10P", "HDR10PLUS":
		return dynHDR10P
	case "HDRVIVID":
		return dynHDRVivid
	case "EDR":
		return dynEDR
	case "HDR", "HDR10":
		return dynHDR
	case "HLG":
		return dynHLG
	case "SDR":
		return dynSDR
	default:
		return dynUnknown
	}
}

func classifyL3Feature(raw string) (l3FeatureKind, []compiledTeamTerm, int) {
	f := strings.TrimSpace(raw)
	low := strings.ToLower(f)
	if strings.HasPrefix(low, "team:") {
		rawTeams := strings.TrimSpace(f[len("team:"):])
		if rawTeams == "" {
			return l3FeatTeam, nil, 0
		}
		parts := strings.FieldsFunc(rawTeams, func(r rune) bool {
			return r == '|' || r == ',' || r == '，'
		})
		terms := make([]compiledTeamTerm, 0, len(parts))
		for _, wantTeam := range parts {
			wantTeam = strings.TrimSpace(wantTeam)
			if wantTeam == "" {
				continue
			}
			lw := strings.ToLower(wantTeam)
			terms = append(terms, compiledTeamTerm{
				raw:      wantTeam,
				lower:    lw,
				dashPat:  "-" + lw,
				atPat:    "@" + lw,
				brkPat:   "[" + lw + "]",
				cnBrkPat: "【" + lw + "】",
			})
		}
		return l3FeatTeam, terms, 0
	}
	if strings.HasPrefix(low, "seeders>=") {
		if n, err := strconv.Atoi(strings.TrimSpace(low[len("seeders>="):])); err == nil {
			return l3FeatSeedersGE, nil, n
		}
		return l3FeatUnknown, nil, 0
	}
	switch low {
	case "dvp8":
		return l3FeatDVP8, nil, 0
	case "dvp7":
		return l3FeatDVP7, nil, 0
	case "dvp5":
		return l3FeatDVP5, nil, 0
	case "dolby", "dv":
		return l3FeatDolby, nil, 0
	case "hdr10p", "hdr10+", "hdr10plus":
		return l3FeatHDR10P, nil, 0
	case "hdrvivid", "hdr_vivid":
		return l3FeatHDRVivid, nil, 0
	case "edr":
		return l3FeatEDR, nil, 0
	case "hdr", "hdr10":
		return l3FeatHDR, nil, 0
	case "hlg":
		return l3FeatHLG, nil, 0
	case "sdr":
		return l3FeatSDR, nil, 0
	case "chinese_sub", "cnsub":
		return l3FeatChineseSub, nil, 0
	case "effect_sub", "specsub":
		return l3FeatEffectSub, nil, 0
	case "mandarin", "cnvoi":
		return l3FeatMandarin, nil, 0
	case "cantonese", "hkvoi":
		return l3FeatCantonese, nil, 0
	case "atmos":
		return l3FeatAtmos, nil, 0
	case "truehd":
		return l3FeatTrueHD, nil, 0
	case "dtshd", "dts-hd", "dts_hd":
		return l3FeatDTSHD, nil, 0
	case "flac":
		return l3FeatFLAC, nil, 0
	case "av1":
		return l3FeatAV1, nil, 0
	case "freeleech", "free":
		return l3FeatFreeleech, nil, 0
	case "official", "gz":
		return l3FeatOfficial, nil, 0
	case "diy":
		return l3FeatDIY, nil, 0
	case "remux":
		return l3FeatRemux, nil, 0
	case "bluray", "blu":
		return l3FeatBluRay, nil, 0
	case "bdrip":
		return l3FeatBDRip, nil, 0
	case "pure_webdl", "purewebdl":
		return l3FeatPureWebDL, nil, 0
	case "webdl", "web-dl":
		return l3FeatWebDL, nil, 0
	case "hq":
		return l3FeatHQ, nil, 0
	case "ddp", "high_audio":
		return l3FeatHighAudio, nil, 0
	case "complete":
		return l3FeatComplete, nil, 0
	case "4k", "2160p":
		return l3Feat4K, nil, 0
	case "1080p":
		return l3Feat1080P, nil, 0
	case "h265", "hevc":
		return l3FeatH265, nil, 0
	case "h264", "avc":
		return l3FeatH264, nil, 0
	case "60fps":
		return l3Feat60FPS, nil, 0
	case "3d":
		return l3Feat3D, nil, 0
	default:
		return l3FeatUnknown, nil, 0
	}
}

func compileProfile(p domain.StructuredFilterProfile) *compiledProfile {
	cp := &compiledProfile{
		raw:           p,
		name:          p.Name,
		isPreFilter:   isPreFilterProfile(p),
		isSpecialized: isSpecializedProfileName(p.Name),
		mediaType:     normalizeProfileMediaType(p.MediaType),
		categories:    domain.SplitProfileCategories(p.Category),
		tierCount:     max(len(p.L2Tiers), 1),
	}

	preLabelPrefix := "前置[" + p.Name + "] "
	cp.l1 = compiledL1Gates{
		blockDVP5:           p.L1.BlockDVP5,
		requireChineseSub:   p.L1.RequireChineseSub,
		requireMandarin:     p.L1.RequireMandarin,
		blockHitAndRun:      p.L1.BlockHitAndRun,
		blockNoRepost:       p.L1.BlockNoRepost,
		requireFreeleech:    p.L1.RequireFreeleech,
		maxDownloadFactor:   p.L1.MaxDownloadFactor,
		minSizeGBPerEpisode: p.L1.MinSizeGBPerEpisode,
		maxSizeGBPerEpisode: p.L1.MaxSizeGBPerEpisode,
		minSeeders:          p.L1.MinSeeders,
		preLabelPrefix:      preLabelPrefix,
		preRejectPrefix:     "[" + p.Name + "] ",
		l1PassedTrace: domain.FilterTraceItem{
			Layer: "L1", RuleID: "l1_all_passed", Label: "L1 硬门槛全部通过", Passed: true,
		},
		l1PrePassedTrace: domain.FilterTraceItem{
			Layer: "L1", RuleID: "l1_all_passed", Label: preLabelPrefix + "L1 硬门槛全部通过", Passed: true,
		},
	}

	if len(p.L1.BlockedResolutions) > 0 {
		seenRes := make(map[resTokenKind]bool, 4)
		for _, r := range p.L1.BlockedResolutions {
			ct := classifyResToken(r)
			if ct.kind != resCustom {
				if seenRes[ct.kind] {
					continue
				}
				seenRes[ct.kind] = true
			}
			cp.l1.blockedRes = append(cp.l1.blockedRes, ct)
		}
	}
	if len(p.L1.BlockedSources) > 0 {
		seenSrc := make(map[sourceTokenKind]bool, 8)
		for _, s := range p.L1.BlockedSources {
			cs := classifySourceToken(s)
			if cs.kind != srcCustom {
				if seenSrc[cs.kind] {
					continue
				}
				seenSrc[cs.kind] = true
			}
			cp.l1.blockedSources = append(cp.l1.blockedSources, cs)
		}
	}
	for _, a := range p.L1.AllowVariants {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		cp.l1.hasAllowVariants = true
		if a == "*" {
			cp.l1.allowAllVariants = true
		}
		cp.l1.allowVariants = append(cp.l1.allowVariants, a)
	}
	for _, pat := range p.L1.ExcludePatterns {
		if c := compilePattern(pat); c != nil {
			cp.l1.excludePatterns = append(cp.l1.excludePatterns, *c)
		}
	}
	for _, pat := range p.L1.IncludePatterns {
		if c := compilePattern(pat); c != nil {
			cp.l1.includePatterns = append(cp.l1.includePatterns, *c)
		}
	}
	for _, rid := range p.L1.ExcludeRuleIDs {
		if rid = strings.TrimSpace(rid); rid != "" {
			cp.l1.excludeRuleIDs = append(cp.l1.excludeRuleIDs, rid)
		}
	}
	for _, rid := range p.L1.IncludeRuleIDs {
		if rid = strings.TrimSpace(rid); rid != "" {
			cp.l1.includeRuleIDs = append(cp.l1.includeRuleIDs, rid)
		}
	}

	if len(p.L2Tiers) > 0 {
		cp.l2Tiers = make([]compiledL2Tier, len(p.L2Tiers))
		for idx, tier := range p.L2Tiers {
			tierName := tier.Name
			if tierName == "" {
				tierName = fmt.Sprintf("Tier %d", idx+1)
			}
			ct := compiledL2Tier{
				tierName: tierName,
				passTrace: domain.FilterTraceItem{
					Layer:  "L2",
					RuleID: fmt.Sprintf("l2_tier_%d", idx),
					Label:  "命中品质档位: " + tierName,
					Passed: true,
				},
			}
			for _, r := range tier.Resolutions {
				ct.resolutions = append(ct.resolutions, classifyResToken(r))
			}
			for _, s := range tier.Sources {
				ct.sources = append(ct.sources, classifySourceToken(s))
			}
			for _, c := range tier.VideoCodecs {
				ct.videoCodecs = append(ct.videoCodecs, classifyCodecToken(c))
			}
			for _, d := range tier.Dynamic {
				ct.dynamic = append(ct.dynamic, classifyDynamicToken(d))
			}
			for _, rid := range tier.CustomRuleIDs {
				if rid = strings.TrimSpace(rid); rid != "" {
					ct.customRuleIDs = append(ct.customRuleIDs, rid)
				}
			}
			ct.matchRegex = compilePattern(tier.MatchRegex)
			cp.l2Tiers[idx] = ct
		}
	}

	if len(p.L3Weights) > 0 {
		cp.l3Weights = make([]compiledL3Weight, len(p.L3Weights))
		for i, w := range p.L3Weights {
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
			linkedRuleID := strings.TrimSpace(w.RuleID)
			trimmedFeat := strings.TrimSpace(w.Feature)
			if linkedRuleID == "" && len(trimmedFeat) >= 5 && strings.EqualFold(trimmedFeat[:5], "rule:") {
				linkedRuleID = strings.TrimSpace(trimmedFeat[5:])
			}
			cw := compiledL3Weight{
				ruleID:            ruleID,
				label:             label,
				labelIsRulePrefix: label == "" || (len(label) >= 5 && strings.EqualFold(label[:5], "rule:")),
				weight:            w.Weight,
				linkedRuleID:      linkedRuleID,
				passTrace: domain.FilterTraceItem{
					Layer:  "L3",
					RuleID: ruleID,
					Label:  label,
					Delta:  w.Weight,
					Passed: true,
				},
			}
			if linkedRuleID == "" {
				if w.Feature != "" {
					cw.featureKind, cw.teamTerms, cw.minSeeders = classifyL3Feature(w.Feature)
				} else if w.Regex != "" {
					cw.regexPat = compilePattern(w.Regex)
				}
			}
			cp.l3Weights[i] = cw
		}
	}
	return cp
}

func compileCustomRule(r domain.CustomFilterRule) *compiledCustomRule {
	cr := &compiledCustomRule{
		raw:        r,
		label:      firstNonEmptyRuleLabel(r.Name, r.ID),
		includeRe:  compilePattern(r.Include),
		excludeRe:  compilePattern(r.Exclude),
		excludeOnly: strings.TrimSpace(r.Include) == "" &&
			strings.TrimSpace(r.SizeRange) == "" &&
			strings.TrimSpace(r.Seeders) == "" &&
			strings.TrimSpace(r.Exclude) != "",
	}
	if sr := strings.TrimSpace(r.SizeRange); sr != "" {
		minGB, maxGB, valid := parseCustomSizeRangeGB(sr)
		if valid {
			cr.hasSizeRange = true
			cr.minGB = minGB
			cr.maxGB = maxGB
		}
	}
	if seedRaw := strings.TrimSpace(r.Seeders); seedRaw != "" {
		seedRaw = strings.TrimLeft(seedRaw, ">=")
		if minSeed, err := strconv.Atoi(strings.TrimSpace(seedRaw)); err == nil && minSeed > 0 {
			cr.minSeeders = minSeed
		}
	}
	return cr
}

func cloneProfile(p domain.StructuredFilterProfile) domain.StructuredFilterProfile {
	cp := p
	cp.L1.BlockedResolutions = append([]string(nil), p.L1.BlockedResolutions...)
	cp.L1.BlockedSources = append([]string(nil), p.L1.BlockedSources...)
	cp.L1.AllowVariants = append([]string(nil), p.L1.AllowVariants...)
	cp.L1.ExcludePatterns = append([]string(nil), p.L1.ExcludePatterns...)
	cp.L1.IncludePatterns = append([]string(nil), p.L1.IncludePatterns...)
	cp.L1.IncludeRuleIDs = append([]string(nil), p.L1.IncludeRuleIDs...)
	cp.L1.ExcludeRuleIDs = append([]string(nil), p.L1.ExcludeRuleIDs...)
	if p.L2Tiers != nil {
		cp.L2Tiers = make([]domain.L2QualityTier, len(p.L2Tiers))
		for i, t := range p.L2Tiers {
			nt := t
			nt.Resolutions = append([]string(nil), t.Resolutions...)
			nt.Sources = append([]string(nil), t.Sources...)
			nt.VideoCodecs = append([]string(nil), t.VideoCodecs...)
			nt.Dynamic = append([]string(nil), t.Dynamic...)
			nt.CustomRuleIDs = append([]string(nil), t.CustomRuleIDs...)
			cp.L2Tiers[i] = nt
		}
	}
	if p.L3Weights != nil {
		cp.L3Weights = append([]domain.L3WeightRule(nil), p.L3Weights...)
	}
	return cp
}

func fnv64Uint(h uint64, v uint64) uint64 {
	for i := 0; i < 8; i++ {
		h ^= uint64(byte(v))
		h *= 1099511628211
		v >>= 8
	}
	return h
}

func fnv64Str(h uint64, s string) uint64 {
	h = fnv64Uint(h, uint64(len(s)))
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	return h
}

func fnv64Strs(h uint64, xs []string) uint64 {
	h = fnv64Uint(h, uint64(len(xs)))
	for _, s := range xs {
		h = fnv64Str(h, s)
	}
	return h
}

func fnv64Bool(h uint64, b bool) uint64 {
	if b {
		h ^= 1
	}
	return h * 1099511628211
}

func fingerprintProfile(p *domain.StructuredFilterProfile) uint64 {
	h := uint64(14695981039346656037)
	h = fnv64Str(h, p.Name)
	h = fnv64Str(h, p.Description)
	h = fnv64Bool(h, p.Enabled)
	h = fnv64Bool(h, p.IsPreFilter)
	h = fnv64Str(h, p.MediaType)
	h = fnv64Str(h, p.Category)
	h = fnv64Uint(h, uint64(p.UpgradeMinDelta))

	h = fnv64Strs(h, p.L1.BlockedResolutions)
	h = fnv64Strs(h, p.L1.BlockedSources)
	h = fnv64Bool(h, p.L1.BlockDVP5)
	h = fnv64Bool(h, p.L1.RequireChineseSub)
	h = fnv64Bool(h, p.L1.RequireMandarin)
	h = fnv64Bool(h, p.L1.BlockHitAndRun)
	h = fnv64Bool(h, p.L1.BlockNoRepost)
	h = fnv64Bool(h, p.L1.RequireFreeleech)
	h = fnv64Uint(h, math.Float64bits(p.L1.MaxDownloadFactor))
	h = fnv64Strs(h, p.L1.AllowVariants)
	h = fnv64Uint(h, math.Float64bits(p.L1.MinSizeGBPerEpisode))
	h = fnv64Uint(h, math.Float64bits(p.L1.MaxSizeGBPerEpisode))
	h = fnv64Uint(h, uint64(p.L1.MinSeeders))
	h = fnv64Strs(h, p.L1.ExcludePatterns)
	h = fnv64Strs(h, p.L1.IncludePatterns)
	h = fnv64Strs(h, p.L1.IncludeRuleIDs)
	h = fnv64Strs(h, p.L1.ExcludeRuleIDs)

	h = fnv64Uint(h, uint64(len(p.L2Tiers)))
	for i := range p.L2Tiers {
		t := &p.L2Tiers[i]
		h = fnv64Str(h, t.Name)
		h = fnv64Strs(h, t.Resolutions)
		h = fnv64Strs(h, t.Sources)
		h = fnv64Strs(h, t.VideoCodecs)
		h = fnv64Strs(h, t.Dynamic)
		h = fnv64Str(h, t.MatchRegex)
		h = fnv64Strs(h, t.CustomRuleIDs)
	}

	h = fnv64Uint(h, uint64(len(p.L3Weights)))
	for i := range p.L3Weights {
		w := &p.L3Weights[i]
		h = fnv64Str(h, w.ID)
		h = fnv64Str(h, w.Label)
		h = fnv64Str(h, w.Feature)
		h = fnv64Str(h, w.RuleID)
		h = fnv64Str(h, w.Regex)
		h = fnv64Uint(h, uint64(w.Weight))
	}
	return h
}

func stringSlicesEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func profileEqual(a, b *domain.StructuredFilterProfile) bool {
	if a.Name != b.Name || a.Description != b.Description || a.Enabled != b.Enabled ||
		a.IsPreFilter != b.IsPreFilter || a.MediaType != b.MediaType || a.Category != b.Category ||
		a.UpgradeMinDelta != b.UpgradeMinDelta {
		return false
	}
	if a.L1.BlockDVP5 != b.L1.BlockDVP5 || a.L1.RequireChineseSub != b.L1.RequireChineseSub ||
		a.L1.RequireMandarin != b.L1.RequireMandarin || a.L1.BlockHitAndRun != b.L1.BlockHitAndRun ||
		a.L1.BlockNoRepost != b.L1.BlockNoRepost || a.L1.RequireFreeleech != b.L1.RequireFreeleech ||
		a.L1.MaxDownloadFactor != b.L1.MaxDownloadFactor ||
		a.L1.MinSizeGBPerEpisode != b.L1.MinSizeGBPerEpisode ||
		a.L1.MaxSizeGBPerEpisode != b.L1.MaxSizeGBPerEpisode ||
		a.L1.MinSeeders != b.L1.MinSeeders {
		return false
	}
	if !stringSlicesEqual(a.L1.BlockedResolutions, b.L1.BlockedResolutions) ||
		!stringSlicesEqual(a.L1.BlockedSources, b.L1.BlockedSources) ||
		!stringSlicesEqual(a.L1.AllowVariants, b.L1.AllowVariants) ||
		!stringSlicesEqual(a.L1.ExcludePatterns, b.L1.ExcludePatterns) ||
		!stringSlicesEqual(a.L1.IncludePatterns, b.L1.IncludePatterns) ||
		!stringSlicesEqual(a.L1.IncludeRuleIDs, b.L1.IncludeRuleIDs) ||
		!stringSlicesEqual(a.L1.ExcludeRuleIDs, b.L1.ExcludeRuleIDs) {
		return false
	}
	if len(a.L2Tiers) != len(b.L2Tiers) {
		return false
	}
	for i := range a.L2Tiers {
		ta, tb := &a.L2Tiers[i], &b.L2Tiers[i]
		if ta.Name != tb.Name || ta.MatchRegex != tb.MatchRegex ||
			!stringSlicesEqual(ta.Resolutions, tb.Resolutions) ||
			!stringSlicesEqual(ta.Sources, tb.Sources) ||
			!stringSlicesEqual(ta.VideoCodecs, tb.VideoCodecs) ||
			!stringSlicesEqual(ta.Dynamic, tb.Dynamic) ||
			!stringSlicesEqual(ta.CustomRuleIDs, tb.CustomRuleIDs) {
			return false
		}
	}
	if len(a.L3Weights) != len(b.L3Weights) {
		return false
	}
	for i := range a.L3Weights {
		if a.L3Weights[i] != b.L3Weights[i] {
			return false
		}
	}
	return true
}

func (e *Engine) loadSnapshot() *engineSnapshot {
	if s := e.snap.Load(); s != nil {
		return s
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if s := e.snap.Load(); s != nil {
		return s
	}
	return e.rebuildSnapshotLocked()
}

func buildScenePrecomputedPool(pool []*compiledProfile) *scenePrecomputedPool {
	sp := &scenePrecomputedPool{pool: pool}
	for _, p := range pool {
		if !p.raw.Enabled || !p.isPreFilter {
			continue
		}
		if p.mediaType == "" {
			sp.preFiltersAny = append(sp.preFiltersAny, p)
			sp.preFiltersMov = append(sp.preFiltersMov, p)
			sp.preFiltersTV = append(sp.preFiltersTV, p)
		} else if p.mediaType == domain.MediaTypeMovie {
			sp.preFiltersMov = append(sp.preFiltersMov, p)
		} else if p.mediaType == domain.MediaTypeTV {
			sp.preFiltersTV = append(sp.preFiltersTV, p)
		}
	}
	return sp
}

func (sp *scenePrecomputedPool) preFiltersFor(mtype domain.MediaType) []*compiledProfile {
	switch domain.NormalizeMediaType(string(mtype)) {
	case domain.MediaTypeMovie:
		if mtype == "" {
			return sp.preFiltersAny
		}
		return sp.preFiltersMov
	case domain.MediaTypeTV:
		return sp.preFiltersTV
	default:
		if mtype == "" {
			return sp.preFiltersAny
		}
		return sp.preFiltersAny
	}
}

func (e *Engine) rebuildSnapshotLocked() *engineSnapshot {
	compiledMap := make(map[string]*compiledProfile, len(e.profiles))
	rawProfMap := make(map[string]domain.StructuredFilterProfile, len(e.profiles))
	hasExplicitPre := false

	for k, p := range e.profiles {
		cp := compileProfile(cloneProfile(p))
		compiledMap[k] = cp
		rawProfMap[k] = cp.raw
		if cp.raw.Enabled && cp.raw.IsPreFilter {
			hasExplicitPre = true
		}
	}

	buildOrderedPool := func(orderedNames []string) []*compiledProfile {
		out := make([]*compiledProfile, 0, len(compiledMap))
		seen := make(map[string]struct{}, len(compiledMap))
		if len(orderedNames) > 0 {
			for _, rawName := range orderedNames {
				name := strings.TrimSpace(rawName)
				if name == "" {
					continue
				}
				if _, dup := seen[name]; dup {
					continue
				}
				if cp, ok := compiledMap[name]; ok && cp.raw.Enabled {
					seen[name] = struct{}{}
					out = append(out, cp)
				}
			}
			return out
		}
		for _, name := range e.profileOrder {
			if _, dup := seen[name]; dup {
				continue
			}
			if cp, ok := compiledMap[name]; ok && cp.raw.Enabled {
				seen[name] = struct{}{}
				out = append(out, cp)
			}
		}
		if len(out) < len(compiledMap) {
			names := make([]string, 0, len(compiledMap))
			for k := range compiledMap {
				if _, ok := seen[k]; !ok {
					names = append(names, k)
				}
			}
			sort.Strings(names)
			for _, k := range names {
				if cp := compiledMap[k]; cp.raw.Enabled {
					out = append(out, cp)
				}
			}
		}
		return out
	}

	orderedEnabled := buildOrderedPool(nil)
	defaultPool := buildScenePrecomputedPool(orderedEnabled)

	scenePools := make(map[string]*scenePrecomputedPool, len(e.sceneRuleGroups))
	for sc, names := range e.sceneRuleGroups {
		if len(names) == 0 {
			continue
		}
		sp := buildOrderedPool(names)
		if len(sp) == 0 {
			scenePools[sc] = defaultPool
		} else {
			scenePools[sc] = buildScenePrecomputedPool(sp)
		}
	}

	var explicitAlias *compiledProfile
	for _, alias := range []string{"default", "Default", "DEFAULT", "默认", "默认 4K 洗版", "默认4K洗版"} {
		if cp, ok := compiledMap[alias]; ok && cp.raw.Enabled && !cp.isPreFilter {
			explicitAlias = cp
			break
		}
	}

	compiledCR := make(map[string]*compiledCustomRule, len(e.customRules))
	rawCR := make(map[string]domain.CustomFilterRule, len(e.customRules))
	for id, r := range e.customRules {
		compiledCR[id] = compileCustomRule(r)
		rawCR[id] = r
	}

	snap := &engineSnapshot{
		profiles:              compiledMap,
		orderedEnabled:        orderedEnabled,
		scenePools:            scenePools,
		defaultPool:           defaultPool,
		hasAnyExplicitPre:     hasExplicitPre,
		explicitAliasFallback: explicitAlias,
		customRules:           compiledCR,
		rawProfiles:           rawProfMap,
		rawCustomRules:        rawCR,
	}
	e.snap.Store(snap)
	return snap
}

func (snap *engineSnapshot) resolveProfilesForMedia(name string, mediaCtx domain.FilterMediaContext) ([]*compiledProfile, *compiledProfile, bool) {
	trimmed := strings.TrimSpace(name)
	var ordered []string
	if len(mediaCtx.OrderedRuleNames) > 0 {
		ordered = mediaCtx.OrderedRuleNames
	}
	if strings.Contains(trimmed, ",") {
		parts := strings.Split(trimmed, ",")
		cloned := make([]string, 0, len(ordered)+len(parts))
		cloned = append(cloned, ordered...)
		for _, part := range parts {
			if s := strings.TrimSpace(part); s != "" {
				cloned = append(cloned, s)
			}
		}
		ordered = cloned
		trimmed = ""
	}
	isBuiltin4KAlias := trimmed == "默认 4K 洗版" || trimmed == "默认4K洗版"
	isExplicitDefault := trimmed == "" || strings.EqualFold(trimmed, "default") || trimmed == "默认"

	var scenePool *scenePrecomputedPool
	if len(ordered) == 0 {
		if sc := strings.TrimSpace(mediaCtx.Scene); sc != "" {
			scenePool = snap.scenePools[strings.ToLower(sc)]
		}
		if scenePool == nil {
			scenePool = snap.defaultPool
		}
	}

	// 1. 显式指定单个规则组名
	if !isExplicitDefault {
		if cp, ok := snap.profiles[trimmed]; ok {
			if cp.isPreFilter {
				return nil, cp, true
			}
			if !snap.hasAnyExplicitPre {
				return nil, cp, true
			}
			targetType := mediaCtx.MediaType
			if targetType == "" {
				targetType = cp.mediaType
			}
			var pool []*compiledProfile
			if scenePool != nil {
				pool = scenePool.pool
			} else {
				pool = snap.orderedEnabledByNames(ordered)
			}
			var explicitPres []*compiledProfile
			for _, cand := range pool {
				if cand.name == cp.name || !cand.raw.IsPreFilter {
					continue
				}
				if targetType != "" && !matchCompiledMediaType(cand.mediaType, targetType) {
					continue
				}
				if targetType == "" && cand.mediaType != "" {
					continue
				}
				explicitPres = append(explicitPres, cand)
			}
			return explicitPres, cp, true
		}
		if isBuiltin4KAlias {
			return nil, defaultCompiledProfile, true
		}
		return nil, nil, false
	}

	// 2. 自动按媒体类型 + 二级分类路由
	var pool []*compiledProfile
	var preFilters []*compiledProfile
	mtype := mediaCtx.MediaType
	if scenePool != nil {
		pool = scenePool.pool
		if mtype == "" {
			preFilters = scenePool.preFiltersAny
		} else if domain.NormalizeMediaType(string(mtype)) == domain.MediaTypeMovie {
			preFilters = scenePool.preFiltersMov
		} else if domain.NormalizeMediaType(string(mtype)) == domain.MediaTypeTV {
			preFilters = scenePool.preFiltersTV
		} else {
			preFilters = scenePool.preFiltersAny
		}
	} else {
		pool = snap.orderedEnabledByNames(ordered)
		if len(pool) == 0 {
			pool = snap.orderedEnabled
		}
		preFilters = buildScenePrecomputedPool(pool).preFiltersFor(mtype)
	}

	cat := strings.TrimSpace(mediaCtx.Category)
	if cat != "" {
		for _, cp := range pool {
			if cp.isPreFilter {
				continue
			}
			if mtype != "" && cp.mediaType != "" && !matchCompiledMediaType(cp.mediaType, mtype) {
				continue
			}
			if matchCompiledCategory(cp.categories, cat) {
				return preFilters, cp, true
			}
		}
		for _, cp := range pool {
			if cp.isPreFilter {
				continue
			}
			if strings.EqualFold(cp.name, cat) {
				return preFilters, cp, true
			}
		}
	}

	if mtype != "" {
		normM := domain.NormalizeMediaType(string(mtype))
		for _, cp := range pool {
			if cp.isPreFilter {
				continue
			}
			if cp.mediaType == normM && len(cp.categories) == 0 {
				return preFilters, cp, true
			}
		}
	}

	if snap.explicitAliasFallback != nil {
		return preFilters, snap.explicitAliasFallback, true
	}

	for _, cp := range pool {
		if cp.isPreFilter {
			continue
		}
		if cp.mediaType != "" || len(cp.categories) > 0 || cp.isSpecialized {
			continue
		}
		return preFilters, cp, true
	}

	return preFilters, defaultCompiledProfile, true
}

func (snap *engineSnapshot) orderedEnabledByNames(orderedNames []string) []*compiledProfile {
	if len(orderedNames) == 0 {
		return snap.orderedEnabled
	}
	out := make([]*compiledProfile, 0, len(orderedNames))
	seen := make(map[string]struct{}, len(orderedNames))
	for _, rawName := range orderedNames {
		name := strings.TrimSpace(rawName)
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		if cp, ok := snap.profiles[name]; ok && cp.raw.Enabled {
			seen[name] = struct{}{}
			out = append(out, cp)
		}
	}
	return out
}

func matchCompiledMediaType(pType, target domain.MediaType) bool {
	if pType == "" {
		return true
	}
	if target == "" {
		return false
	}
	return pType == domain.NormalizeMediaType(string(target))
}

func matchCompiledCategory(categories []string, target string) bool {
	for _, cat := range categories {
		if strings.EqualFold(cat, target) {
			return true
		}
	}
	return false
}

// =========================================================================
// 热路径评估上下文（指针零拷贝 + 懒计算缓存，消除重复小写与正则扫描）
// =========================================================================

type filterEvalCtx struct {
	pm           *domain.ParsedMedia
	ti           *domain.TorrentInfo
	combined     string
	bits         uint64
	dv           DVProfile
	normRes      string
	normResDone  bool
	upRT         string
	upRTDone     bool
	upVC         string
	upVCDone     bool
	lowCombined  string
	lowCombDone  bool
	camTSChecked bool
	camTSResult  bool
}

func (c *filterEvalCtx) getHasNegZH() bool {
	return (c.bits & ftHasNegZH) != 0
}

func (c *filterEvalCtx) getUpRT() string {
	if !c.upRTDone {
		c.upRT = strings.ToUpper(c.pm.ResourceType)
		c.upRTDone = true
	}
	return c.upRT
}

func (c *filterEvalCtx) getUpVC() string {
	if !c.upVCDone {
		c.upVC = strings.ToUpper(c.pm.VideoEncode)
		c.upVCDone = true
	}
	return c.upVC
}

func (c *filterEvalCtx) getNormRes() string {
	if !c.normResDone {
		c.normRes = normalizeResolutionFast(c.pm.ResourcePix, c.bits)
		c.normResDone = true
	}
	return c.normRes
}

func (c *filterEvalCtx) getLowCombined() string {
	if !c.lowCombDone {
		c.lowCombined = strings.ToLower(c.combined)
		c.lowCombDone = true
	}
	return c.lowCombined
}

func (c *filterEvalCtx) checkCamOrTS() bool {
	if !c.camTSChecked {
		c.camTSResult = isCamOrTelesyncSourceFast(c.getUpRT(), c.combined, c.bits)
		c.camTSChecked = true
	}
	return c.camTSResult
}

func evaluateCompiledChain(
	preFilters []*compiledProfile,
	profile *compiledProfile,
	parsed *domain.ParsedMedia,
	torrent *domain.TorrentInfo,
	customRules map[string]*compiledCustomRule,
) domain.FilterDecision {
	pm := parsed
	if pm == nil {
		pm = &emptyParsedMedia
	}
	ti := torrent
	if ti == nil {
		ti = &emptyTorrentInfo
	}

	title := ti.Title
	if title == "" {
		title = pm.OrgString
	}
	desc := ti.Description
	if desc == "" {
		desc = pm.Subtitle
	}
	var combined string
	if desc == "" {
		combined = strings.TrimSpace(title)
	} else if title == "" {
		combined = strings.TrimSpace(desc)
	} else {
		combined = strings.TrimSpace(title + " " + desc)
	}

	bits := scanCombinedTokens(combined)
	ctx := filterEvalCtx{
		pm:       pm,
		ti:       ti,
		combined: combined,
		bits:     bits,
		dv:       classifyDVProfileWithBits(combined, bits, pm.Negated),
	}

	dec := domain.FilterDecision{
		TierCount: profile.tierCount,
		Traces:    make([]domain.FilterTraceItem, 0, len(preFilters)+2+len(profile.l3Weights)),
	}

	// 0. 公共前置门禁串联
	for _, pre := range preFilters {
		passed, rejectTrace, rejectReason := evaluateCompiledL1(&pre.l1, &ctx, customRules, true)
		if !passed {
			dec.Traces = append(dec.Traces, rejectTrace)
			dec.Passed = false
			dec.RejectReason = pre.l1.preRejectPrefix + rejectReason
			return dec
		}
		dec.Traces = append(dec.Traces, pre.l1.l1PrePassedTrace)
	}

	// L1 主规则组硬门槛
	l1Passed, l1RejectTrace, l1Reason := evaluateCompiledL1(&profile.l1, &ctx, customRules, false)
	if !l1Passed {
		dec.Traces = append(dec.Traces, l1RejectTrace)
		dec.Passed = false
		dec.RejectReason = l1Reason
		return dec
	}
	dec.Traces = append(dec.Traces, profile.l1.l1PassedTrace)

	// L2 品质分档
	tierIdx := -1
	tierName := "默认档"
	if len(profile.l2Tiers) == 0 {
		tierIdx = 0
		dec.TierCount = 1
		dec.Traces = append(dec.Traces, domain.FilterTraceItem{
			Layer:  "L2",
			RuleID: "l2_tier_0",
			Label:  "命中品质档位: 默认档",
			Passed: true,
		})
	} else {
		for idx := range profile.l2Tiers {
			tier := &profile.l2Tiers[idx]
			if matchCompiledL2Tier(tier, &ctx, customRules) {
				tierIdx = idx
				tierName = tier.tierName
				dec.Traces = append(dec.Traces, tier.passTrace)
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

	// L3 特征权重打分器
	l3Score := 0
	for i := range profile.l3Weights {
		w := &profile.l3Weights[i]
		matched := false
		var matchErr error
		customLabel := ""

		if w.linkedRuleID != "" {
			if rule, ok := customRules[w.linkedRuleID]; ok {
				matched, _ = matchCompiledCustomRule(rule, &ctx)
				if w.labelIsRulePrefix {
					customLabel = rule.label
				}
			}
		} else if w.featureKind != l3FeatUnknown {
			matched = matchCompiledL3Feature(w, &ctx)
		} else if w.regexPat != nil {
			if w.regexPat.err != nil {
				matchErr = w.regexPat.err
			} else {
				matched, matchErr = w.regexPat.matcher.MatchString(ctx.combined)
			}
		}

		if matchErr != nil {
			dec.Traces = append(dec.Traces, domain.FilterTraceItem{
				Layer:  "L3",
				RuleID: w.ruleID,
				Label:  w.label,
				Delta:  0,
				Passed: false,
				Reason: "正则被安全守卫跳过: " + matchErr.Error(),
			})
			continue
		}
		if matched {
			l3Score += w.weight
			tr := w.passTrace
			if customLabel != "" {
				tr.Label = customLabel
			}
			dec.Traces = append(dec.Traces, tr)
		}
	}

	dec.Passed = true
	dec.L3Score = l3Score
	dec.EncodedPriority = domain.EncodePriority(dec.TierCount, dec.TierIndex, dec.L3Score)
	dec.TotalScore = dec.EncodedPriority
	return dec
}

func evaluateCompiledL1(
	l1 *compiledL1Gates,
	ctx *filterEvalCtx,
	customRules map[string]*compiledCustomRule,
	isPre bool,
) (bool, domain.FilterTraceItem, string) {
	reject := func(ruleID, label, reason string) (bool, domain.FilterTraceItem, string) {
		lbl := label
		if isPre {
			lbl = l1.preLabelPrefix + label
		}
		return false, domain.FilterTraceItem{
			Layer:  "L1",
			RuleID: ruleID,
			Label:  lbl,
			Passed: false,
			Reason: reason,
		}, reason
	}

	if len(l1.blockedRes) > 0 {
		for i := range l1.blockedRes {
			tok := &l1.blockedRes[i]
			if matchCompiledResToken(ctx, tok) {
				return reject("l1_blocked_res", "分辨率黑名单", "命中禁用分辨率: "+tok.raw)
			}
		}
	}

	if len(l1.blockedSources) > 0 {
		for i := range l1.blockedSources {
			tok := &l1.blockedSources[i]
			if matchCompiledSourceToken(ctx, tok) {
				return reject("l1_blocked_source", "片源黑名单", "命中禁用片源: "+tok.raw)
			}
		}
	}

	if l1.blockDVP5 && ctx.dv == DVP5 {
		return reject("l1_block_dvp5", "排除杜比视界 P5", "识别为纯流媒体无 HDR 回退的 DVP5")
	}

	if l1.blockHitAndRun && ctx.ti.HitAndRun {
		return reject("l1_block_hr", "禁用 H&R", "种子标记为 H&R")
	}
	if l1.blockNoRepost && ((ctx.bits&ftHasNoRepost) != 0 || len(ctx.ti.Labels) > 0) && hasNoRepostMarker(ctx.ti.Labels, ctx.combined) {
		return reject("l1_block_norepost", "禁用禁转", "种子标记为禁转/限转")
	}
	if l1.requireFreeleech && !isFreeleechPtr(ctx.ti) {
		return reject("l1_require_free", "仅限免费种", fmt.Sprintf("当前下载系数 %.2f，未满足免费门槛", ctx.ti.DownloadVolumeFactor))
	}
	if l1.maxDownloadFactor > 0 && ctx.ti.DownloadVolumeFactor > l1.maxDownloadFactor {
		return reject("l1_max_dl_factor", "促销系数门槛", fmt.Sprintf("下载系数 %.2f 超出上限 %.2f", ctx.ti.DownloadVolumeFactor, l1.maxDownloadFactor))
	}
	if l1.minSeeders > 0 && ctx.ti.Seeders < l1.minSeeders {
		return reject("l1_min_seeders", "最低做种数", fmt.Sprintf("当前做种数 %d 低于门槛 %d", ctx.ti.Seeders, l1.minSeeders))
	}

	if l1.requireChineseSub {
		if ctx.pm.Negated.NoChineseSub {
			return reject("l1_negated_cnsub", "必含中字（否定拦截）", "标题或副标题明确声明不含中文字幕")
		}
		if !hasChineseSubFeaturePtr(ctx.pm, ctx.ti, ctx.combined, ctx.bits) {
			return reject("l1_require_cnsub", "必含中字", "未检测到中文字幕特征")
		}
	}
	if l1.requireMandarin {
		if ctx.pm.Negated.NoMandarin {
			return reject("l1_negated_mandarin", "必含国语（否定拦截）", "标题或副标题明确声明不含国语配音")
		}
		if !hasMandarinFeaturePtr(ctx.pm, ctx.ti, ctx.combined, ctx.bits) {
			return reject("l1_require_mandarin", "必含国语", "未检测到国语配音特征")
		}
	}

	if !isPre && ctx.pm.ContentVariant != domain.VariantMain {
		if !l1.allowAllVariants && !isVariantAllowedCompiled(string(ctx.pm.ContentVariant), l1.allowVariants) {
			return reject("l1_variant_guard", "内容变体护栏", "拦截衍生内容变体 ["+string(ctx.pm.ContentVariant)+"]（未在允许列表中）")
		}
	}

	if (l1.minSizeGBPerEpisode > 0 || l1.maxSizeGBPerEpisode > 0) && ctx.ti.Size > 0 {
		epCount := ctx.pm.EffectiveEpisodeCount()
		gbPerEp := float64(ctx.ti.Size) / bytesPerGiB / float64(epCount)
		if l1.minSizeGBPerEpisode > 0 && gbPerEp < l1.minSizeGBPerEpisode {
			return reject("l1_min_size", "单集体积下限", fmt.Sprintf("单集等效 %.2f GB/集（%d 集）低于下限 %.2f GB/集", gbPerEp, epCount, l1.minSizeGBPerEpisode))
		}
		if l1.maxSizeGBPerEpisode > 0 && gbPerEp > l1.maxSizeGBPerEpisode {
			return reject("l1_max_size", "单集体积上限", fmt.Sprintf("单集等效 %.2f GB/集（%d 集）超出上限 %.2f GB/集", gbPerEp, epCount, l1.maxSizeGBPerEpisode))
		}
	}

	for i := range l1.excludePatterns {
		pat := &l1.excludePatterns[i]
		if pat.err != nil {
			continue
		}
		if matched, err := pat.matcher.MatchString(ctx.combined); err == nil && matched {
			return reject("l1_exclude_regex", "排除正则命中", "命中 L1 排除正则: "+pat.raw)
		}
	}
	for i := range l1.includePatterns {
		pat := &l1.includePatterns[i]
		if pat.err != nil {
			return reject("l1_include_regex_invalid", "必含正则安全拦截", pat.err.Error())
		}
		matched, err := pat.matcher.MatchString(ctx.combined)
		if err != nil {
			return reject("l1_include_regex_invalid", "必含正则安全拦截", err.Error())
		}
		if !matched {
			return reject("l1_include_regex", "必含正则未命中", "未命中 L1 必含正则: "+pat.raw)
		}
	}

	for _, rid := range l1.excludeRuleIDs {
		rule, ok := customRules[rid]
		if !ok {
			continue
		}
		if matchesExcludeCompiledCustomRule(rule, ctx) {
			return reject("l1_exclude_rule_"+rid, "自定义规则排除", "命中排除规则 ["+rule.label+"]")
		}
	}
	for _, rid := range l1.includeRuleIDs {
		rule, ok := customRules[rid]
		if !ok {
			continue
		}
		if hit, why := matchCompiledCustomRule(rule, ctx); !hit {
			reason := "未命中必含自定义规则 [" + rule.label + "]"
			if why != "" {
				reason += "（" + why + "）"
			}
			return reject("l1_include_rule_"+rid, "自定义规则必含门槛", reason)
		}
	}

	return true, domain.FilterTraceItem{}, ""
}

func matchCompiledL2Tier(tier *compiledL2Tier, ctx *filterEvalCtx, customRules map[string]*compiledCustomRule) bool {
	if len(tier.resolutions) > 0 {
		hit := false
		for i := range tier.resolutions {
			if matchCompiledResToken(ctx, &tier.resolutions[i]) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	if len(tier.sources) > 0 {
		hit := false
		for i := range tier.sources {
			if matchCompiledSourceToken(ctx, &tier.sources[i]) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	if len(tier.videoCodecs) > 0 {
		hit := false
		for i := range tier.videoCodecs {
			if matchCompiledCodecToken(ctx, &tier.videoCodecs[i]) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	if len(tier.dynamic) > 0 {
		hit := false
		for _, d := range tier.dynamic {
			if matchCompiledDynamicToken(ctx, d) {
				hit = true
				break
			}
		}
		if !hit {
			return false
		}
	}
	for _, rid := range tier.customRuleIDs {
		rule, ok := customRules[rid]
		if !ok {
			continue
		}
		if hit, _ := matchCompiledCustomRule(rule, ctx); !hit {
			return false
		}
	}
	if tier.matchRegex != nil {
		if tier.matchRegex.err != nil {
			return false
		}
		ok, err := tier.matchRegex.matcher.MatchString(ctx.combined)
		if err != nil || !ok {
			return false
		}
	}
	return true
}

func matchCompiledResToken(ctx *filterEvalCtx, tok *compiledResToken) bool {
	norm := ctx.getNormRes()
	switch tok.kind {
	case res4K:
		return norm == "2160p" || (ctx.bits&ft4K) != 0
	case res1080P:
		return norm == "1080p" || (ctx.bits&ft1080P) != 0
	case res720P:
		return norm == "720p" || (ctx.bits&ft720P) != 0
	case res480P:
		return norm == "480p" || (ctx.bits&ft480P) != 0
	default:
		return strings.EqualFold(norm, tok.lower)
	}
}

func matchCompiledSourceToken(ctx *filterEvalCtx, tok *compiledSourceToken) bool {
	bits := ctx.bits
	switch tok.kind {
	case srcBluDisc:
		return isBlurayDiscFast(ctx.combined, bits)
	case srcBluRay:
		return (bits&ftBluRay) != 0 || strings.Contains(ctx.getUpRT(), "BLURAY")
	case srcRemux:
		return (bits&ftRemux) != 0 || strings.Contains(ctx.getUpRT(), "REMUX")
	case srcPureWebDL:
		if (bits & ftWebRip) != 0 {
			return false
		}
		if (bits & ftPureWebDL) != 0 {
			return true
		}
		upRT := ctx.getUpRT()
		if strings.Contains(upRT, "WEBRIP") {
			return false
		}
		return strings.Contains(upRT, "WEB-DL") || strings.Contains(upRT, "WEBDL")
	case srcWebDL:
		return (bits&(ftPureWebDL|ftWebRip)) != 0 || strings.Contains(ctx.getUpRT(), "WEB")
	case srcBDRip:
		if (bits&(ftRemux|ftPureWebDL|ftWebRip)) != 0 || isBlurayDiscFast(ctx.combined, bits) {
			return false
		}
		upRT := ctx.getUpRT()
		if strings.Contains(upRT, "REMUX") {
			return false
		}
		return (bits&(ftBDRipAll|ftBluRay|ftUHD)) != 0 ||
			((bits&ftMa10pHint) != 0 && reFilterUHDToken.MatchString(ctx.combined)) ||
			strings.Contains(upRT, "BDRIP") || strings.Contains(upRT, "BLURAY")
	case srcHDTV:
		return (bits&ftHDTV) != 0 || strings.Contains(ctx.getUpRT(), "HDTV")
	case srcCamTS:
		return ctx.checkCamOrTS()
	case srcDVD:
		return (bits&ftDVD) != 0 || strings.Contains(ctx.getUpRT(), "DVD")
	case srcEncode:
		return (bits&ftBDEncode) != 0 && (bits&(ftRemux|ftPureWebDL|ftWebRip)) == 0
	default:
		return strings.Contains(ctx.getUpRT(), tok.upper)
	}
}

func matchCompiledCodecToken(ctx *filterEvalCtx, tok *compiledCodecToken) bool {
	switch tok.kind {
	case codecH265:
		return (ctx.bits&ftH265) != 0 || strings.Contains(ctx.getUpVC(), "265") || strings.Contains(ctx.getUpVC(), "HEVC")
	case codecH264:
		return (ctx.bits&ftH264) != 0 || strings.Contains(ctx.getUpVC(), "264") || strings.Contains(ctx.getUpVC(), "AVC")
	case codecAV1:
		return (ctx.bits&ftAV1) != 0 || strings.Contains(ctx.getUpVC(), "AV1")
	default:
		return strings.Contains(ctx.getUpVC(), tok.upper)
	}
}

func matchHDR10PBit(ctx *filterEvalCtx) bool {
	if ctx.pm.Negated.NoHDR {
		return false
	}
	if (ctx.bits & ftHDR10Plus) == 0 {
		return false
	}
	if !ctx.getHasNegZH() {
		return true
	}
	return hasPositiveMatchWithNegFlag(ctx.combined, reFilterHDR10Plus, true)
}

func matchHDRVividBit(ctx *filterEvalCtx) bool {
	if ctx.pm.Negated.NoHDR {
		return false
	}
	if strings.EqualFold(ctx.pm.DynamicRange, "HDRVivid") {
		return true
	}
	if (ctx.bits & (ftHDRVivid | ftVivid)) == 0 {
		return false
	}
	if !ctx.getHasNegZH() && (ctx.bits&ftHDRVivid) != 0 {
		return true
	}
	return hasPositiveMatchWithNegFlag(ctx.combined, reFilterHDRVivid, ctx.getHasNegZH())
}

func matchHDRBit(ctx *filterEvalCtx) bool {
	if ctx.pm.Negated.NoHDR {
		return false
	}
	const hdrDirect = ftHDR10Plus | ftHDR10 | ftHDR | ftHDRVivid
	if !ctx.getHasNegZH() {
		if (ctx.bits & hdrDirect) != 0 {
			return true
		}
		if (ctx.bits & ftVivid) != 0 {
			return reFilterHDR.MatchString(ctx.combined)
		}
		return false
	}
	if (ctx.bits & (hdrDirect | ftVivid)) == 0 {
		return false
	}
	return hasPositiveMatchWithNegFlag(ctx.combined, reFilterHDR, true)
}

func matchHLGBit(ctx *filterEvalCtx) bool {
	if ctx.pm.Negated.NoHDR || (ctx.bits&ftHLG) == 0 {
		return false
	}
	if !ctx.getHasNegZH() {
		return true
	}
	return hasPositiveMatchWithNegFlag(ctx.combined, reFilterHLG, true)
}

func matchCompiledDynamicToken(ctx *filterEvalCtx, kind dynamicTokenKind) bool {
	switch kind {
	case dynDVP8:
		return ctx.dv == DVP8
	case dynDVP7:
		return ctx.dv == DVP7
	case dynDVP5:
		return ctx.dv == DVP5
	case dynDolby:
		return ctx.dv.IsDolby()
	case dynHDR10P:
		return matchHDR10PBit(ctx)
	case dynHDRVivid:
		return matchHDRVividBit(ctx)
	case dynEDR:
		return (ctx.bits&ftEDR) != 0 || strings.EqualFold(ctx.pm.DynamicRange, "EDR") || containsFold(ctx.pm.ResourceEffect, "edr")
	case dynHDR:
		return matchHDRBit(ctx)
	case dynHLG:
		return matchHLGBit(ctx)
	case dynSDR:
		if (ctx.bits & ftSDR) != 0 {
			return true
		}
		if ctx.dv.IsDolby() {
			return false
		}
		if (ctx.bits & (ftHDR10Plus | ftHDR10 | ftHDR | ftHDRVivid | ftVivid)) == 0 {
			return true
		}
		return !hasPositiveMatchWithNegFlag(ctx.combined, reFilterHDR, ctx.getHasNegZH())
	default:
		return false
	}
}

func matchCompiledL3Feature(w *compiledL3Weight, ctx *filterEvalCtx) bool {
	switch w.featureKind {
	case l3FeatTeam:
		for i := range w.teamTerms {
			t := &w.teamTerms[i]
			if strings.EqualFold(ctx.pm.ResourceTeam, t.raw) || containsFold(ctx.pm.ReleaseGroupSource, t.lower) {
				return true
			}
			if containsFold(ctx.combined, t.lower) {
				low := ctx.getLowCombined()
				if strings.Contains(low, t.dashPat) ||
					strings.Contains(low, t.atPat) ||
					strings.Contains(low, t.brkPat) ||
					strings.Contains(low, t.cnBrkPat) {
					return true
				}
			}
		}
		return false
	case l3FeatSeedersGE:
		return ctx.ti.Seeders >= w.minSeeders
	case l3FeatDVP8:
		return ctx.dv == DVP8
	case l3FeatDVP7:
		return ctx.dv == DVP7
	case l3FeatDVP5:
		return ctx.dv == DVP5
	case l3FeatDolby:
		return ctx.dv.IsDolby()
	case l3FeatHDR10P:
		return matchHDR10PBit(ctx)
	case l3FeatHDRVivid:
		return matchHDRVividBit(ctx)
	case l3FeatEDR:
		return (ctx.bits&ftEDR) != 0 || strings.EqualFold(ctx.pm.DynamicRange, "EDR") || containsFold(ctx.pm.ResourceEffect, "edr")
	case l3FeatHDR:
		return matchHDRBit(ctx)
	case l3FeatHLG:
		return matchHLGBit(ctx)
	case l3FeatSDR:
		return (ctx.bits & ftSDR) != 0
	case l3FeatChineseSub:
		return !ctx.pm.Negated.NoChineseSub && hasChineseSubFeaturePtr(ctx.pm, ctx.ti, ctx.combined, ctx.bits)
	case l3FeatEffectSub:
		return !ctx.pm.Negated.NoEffectSub && hasEffectSubFeaturePtr(ctx.pm, ctx.ti, ctx.combined, ctx.bits)
	case l3FeatMandarin:
		return !ctx.pm.Negated.NoMandarin && hasMandarinFeaturePtr(ctx.pm, ctx.ti, ctx.combined, ctx.bits)
	case l3FeatCantonese:
		return !ctx.pm.Negated.NoCantonese && hasCantoneseFeaturePtr(ctx.pm, ctx.ti, ctx.combined, ctx.bits)
	case l3FeatAtmos:
		if ctx.pm.Negated.NoAtmos {
			return false
		}
		if hasTag(ctx.pm.AudioTags, "Atmos") {
			return true
		}
		if !ctx.getHasNegZH() {
			if (ctx.bits & (ftAtmos | ftDDPA)) != 0 {
				return true
			}
			return (ctx.bits&ftHasDolbyZH) != 0 && reFilterAtmos.MatchString(ctx.combined)
		}
		return (ctx.bits&(ftAtmos|ftDDPA|ftHasDolbyZH)) != 0 && hasPositiveMatchWithNegFlag(ctx.combined, reFilterAtmos, true)
	case l3FeatTrueHD:
		if hasTag(ctx.pm.AudioTags, "TrueHD") {
			return true
		}
		if (ctx.bits & ftTrueHD) == 0 {
			return false
		}
		if !ctx.getHasNegZH() {
			return true
		}
		return hasPositiveMatchWithNegFlag(ctx.combined, reFilterTrueHD, true)
	case l3FeatDTSHD:
		if hasTag(ctx.pm.AudioTags, "DTS-HD") {
			return true
		}
		return (ctx.bits&ftDTSPrefix) != 0 && hasPositiveMatchWithNegFlag(ctx.combined, reFilterDTSHD, ctx.getHasNegZH())
	case l3FeatFLAC:
		if hasTag(ctx.pm.AudioTags, "FLAC") {
			return true
		}
		if (ctx.bits & ftFLAC) == 0 {
			return false
		}
		if !ctx.getHasNegZH() {
			return true
		}
		return hasPositiveMatchWithNegFlag(ctx.combined, reFilterFLAC, true)
	case l3FeatAV1:
		return (ctx.bits&ftAV1) != 0 || strings.Contains(ctx.getUpVC(), "AV1")
	case l3FeatFreeleech:
		return isFreeleechPtr(ctx.ti)
	case l3FeatOfficial:
		return hasOfficialLabel(ctx.ti.Labels)
	case l3FeatDIY:
		if ctx.pm.Negated.NoDIY {
			return false
		}
		if containsFold(ctx.pm.ResourceType, "diy") {
			return true
		}
		if (ctx.bits & ftDIY) == 0 {
			return false
		}
		if !ctx.getHasNegZH() {
			return true
		}
		return hasPositiveMatchWithNegFlag(ctx.combined, reFilterDIY, true)
	case l3FeatRemux:
		return !ctx.pm.Negated.NoRemux && ((ctx.bits&ftRemux) != 0 || strings.Contains(ctx.getUpRT(), "REMUX"))
	case l3FeatBluRay:
		return (ctx.bits&ftBluRay) != 0 || strings.Contains(ctx.getUpRT(), "BLURAY")
	case l3FeatBDRip:
		if (ctx.bits&(ftRemux|ftPureWebDL|ftWebRip)) != 0 || isBlurayDiscFast(ctx.combined, ctx.bits) {
			return false
		}
		upRT := ctx.getUpRT()
		if strings.Contains(upRT, "REMUX") {
			return false
		}
		return (ctx.bits&(ftBDRipAll|ftBluRay|ftUHD)) != 0 ||
			((ctx.bits&ftMa10pHint) != 0 && reFilterUHDToken.MatchString(ctx.combined)) ||
			strings.Contains(upRT, "BDRIP") || strings.Contains(upRT, "BLURAY")
	case l3FeatPureWebDL:
		if (ctx.bits & ftWebRip) != 0 {
			return false
		}
		if (ctx.bits & ftPureWebDL) != 0 {
			return true
		}
		upRT := ctx.getUpRT()
		if strings.Contains(upRT, "WEBRIP") {
			return false
		}
		return strings.Contains(upRT, "WEB-DL") || strings.Contains(upRT, "WEBDL")
	case l3FeatWebDL:
		return (ctx.bits&(ftPureWebDL|ftWebRip)) != 0 || strings.Contains(ctx.getUpRT(), "WEB")
	case l3FeatHQ:
		return (ctx.bits&(ftHQ|ftEDR|ftHasNonASCII)) != 0 && reFilterHQ.MatchString(ctx.combined)
	case l3FeatHighAudio:
		return (ctx.bits&ftHighAudioHint) != 0 && reFilterHighAudio.MatchString(ctx.combined)
	case l3FeatComplete:
		return (ctx.bits&(ftCompleteHint|ftHasNonASCII)) != 0 && reFilterComplete.MatchString(ctx.combined)
	case l3Feat4K:
		return ctx.getNormRes() == "2160p" || (ctx.bits&ft4K) != 0
	case l3Feat1080P:
		return ctx.getNormRes() == "1080p" || (ctx.bits&ft1080P) != 0
	case l3FeatH265:
		return (ctx.bits&ftH265) != 0 || strings.Contains(ctx.getUpVC(), "265") || strings.Contains(ctx.getUpVC(), "HEVC")
	case l3FeatH264:
		return (ctx.bits&ftH264) != 0 || strings.Contains(ctx.getUpVC(), "264") || strings.Contains(ctx.getUpVC(), "AVC")
	case l3Feat60FPS:
		return (ctx.pm.FPS != nil && *ctx.pm.FPS >= 60) || (ctx.bits&ft60FPS) != 0 || ((ctx.bits&ftHasNonASCII) != 0 && containsFold(ctx.combined, "60") && reFilter60FPS.MatchString(ctx.combined))
	case l3Feat3D:
		return (ctx.bits & ft3D) != 0
	default:
		return false
	}
}

func matchesExcludeCompiledCustomRule(rule *compiledCustomRule, ctx *filterEvalCtx) bool {
	if rule.excludeOnly && rule.excludeRe != nil {
		if rule.excludeRe.err != nil {
			return false
		}
		hit, err := rule.excludeRe.matcher.MatchString(ctx.combined)
		return err == nil && hit
	}
	hit, _ := matchCompiledCustomRule(rule, ctx)
	return hit
}

func matchCompiledCustomRule(rule *compiledCustomRule, ctx *filterEvalCtx) (bool, string) {
	if rule.includeRe != nil {
		if rule.includeRe.err != nil {
			return false, "包含正则无效"
		}
		ok, err := rule.includeRe.matcher.MatchString(ctx.combined)
		if err != nil {
			return false, "包含正则无效"
		}
		if !ok {
			return false, "未命中包含表达式"
		}
	}
	if rule.excludeRe != nil && rule.excludeRe.err == nil {
		if hit, err := rule.excludeRe.matcher.MatchString(ctx.combined); err == nil && hit {
			return false, "命中排除表达式"
		}
	}
	if rule.hasSizeRange && ctx.ti.Size > 0 {
		epCount := ctx.pm.EffectiveEpisodeCount()
		gb := float64(ctx.ti.Size) / bytesPerGiB / float64(epCount)
		if rule.minGB > 0 && gb < rule.minGB {
			return false, fmt.Sprintf("单集体积 %.2f GB 低于 %.2f GB", gb, rule.minGB)
		}
		if rule.maxGB > 0 && gb > rule.maxGB {
			return false, fmt.Sprintf("单集体积 %.2f GB 超出 %.2f GB", gb, rule.maxGB)
		}
	}
	if rule.minSeeders > 0 && ctx.ti.Seeders < rule.minSeeders {
		return false, fmt.Sprintf("做种数 %d 低于 %d", ctx.ti.Seeders, rule.minSeeders)
	}
	return true, ""
}

// =========================================================================
// 零分配 ASCII 词元与字面量快检辅助（100% 等价原 reFilter* 正则语义）
// =========================================================================

func normalizeResolutionFast(pix string, bits uint64) string {
	switch strings.TrimSpace(pix) {
	case "2160p", "2160P", "4k", "4K", "4320p", "4320P", "8k", "8K":
		return "2160p"
	case "1080p", "1080P", "1080i", "1080I":
		return "1080p"
	case "720p", "720P", "720i", "720I":
		return "720p"
	case "480p", "480P", "576p", "576P", "480i", "480I", "576i", "576I":
		return "480p"
	}
	switch {
	case (bits & ft4K) != 0:
		return "2160p"
	case (bits & ft1080P) != 0:
		return "1080p"
	case (bits & ft720P) != 0:
		return "720p"
	case (bits & ft480P) != 0:
		return "480p"
	default:
		return ""
	}
}

func isBlurayDiscFast(combined string, bits uint64) bool {
	if (bits & (ftBDEncode | ftPureWebDL | ftWebRip | ftRemux | ftHDTV)) != 0 {
		return false
	}
	if (bits & ftBDDisc) != 0 {
		return true
	}
	if (bits & ftBluRay) != 0 {
		if (bits&(ftHEVCOnly|ftCompFull|ftH264)) != 0 || containsFold(combined, "vc-1") || containsFold(combined, "mpeg-2") {
			return true
		}
	}
	return false
}

func isCamOrTelesyncSourceFast(upRT, combined string, bits uint64) bool {
	if upRT == "CAM" || upRT == "TS" || upRT == "TC" || upRT == "SCR" {
		return true
	}
	if (bits & ftCAMStrict) != 0 {
		return true
	}
	if (bits&ftTS) == 0 || (bits&ftHighSrc) != 0 {
		return false
	}
	for _, m := range reFilterBareTS.FindAllStringSubmatchIndex(combined, -1) {
		tsStart, tsEnd := m[2], m[3]
		if tsStart > 0 && combined[tsStart-1] == '.' {
			if tsEnd == len(combined) || combined[tsEnd] == ' ' || combined[tsEnd] == '\t' || combined[tsEnd] == ']' || combined[tsEnd] == ')' || combined[tsEnd] == '|' {
				continue
			}
		}
		if tsStart >= 2 {
			win := tsStart - 7
			if win < 0 {
				win = 0
			}
			pref := combined[win:tsStart]
			if containsFold(pref, "mpeg") || strings.HasSuffix(pref, "m2") || strings.HasSuffix(pref, "M2") ||
				strings.HasSuffix(pref, "m2-") || strings.HasSuffix(pref, "M2-") {
				continue
			}
		}
		return true
	}
	return false
}

func hasChineseSubFeaturePtr(pm *domain.ParsedMedia, ti *domain.TorrentInfo, combined string, bits uint64) bool {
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
	if (bits & (ftCNSubASCII | ftHasCNSubExactZH)) != 0 {
		return true
	}
	if (bits&ftHasCNSubZH) != 0 && reFilterCNSub.MatchString(combined) {
		return true
	}
	if (bits&ftGB) != 0 && !reFilterSizeGB.MatchString(combined) {
		return true
	}
	return false
}

func hasEffectSubFeaturePtr(pm *domain.ParsedMedia, ti *domain.TorrentInfo, combined string, bits uint64) bool {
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
	if (bits&ftHasFX) == 0 || !strings.Contains(combined, "特效") {
		return false
	}
	stripped := reFilterNonSubFX.ReplaceAllString(combined, " ")
	return strings.Contains(stripped, "特效")
}

func hasMandarinFeaturePtr(pm *domain.ParsedMedia, ti *domain.TorrentInfo, combined string, bits uint64) bool {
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
	return (bits&ftHasMandarin) != 0 && reFilterMandarin.MatchString(combined)
}

func hasCantoneseFeaturePtr(pm *domain.ParsedMedia, ti *domain.TorrentInfo, combined string, bits uint64) bool {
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
	return (bits&ftHasCantonese) != 0 && reFilterCantonese.MatchString(combined)
}

func isFreeleechPtr(ti *domain.TorrentInfo) bool {
	if ti.DownloadVolumeFactor == 0 && (ti.Freeleech != "" || ti.UploadVolumeFactor > 0 || ti.SiteName != "" || ti.Title != "") {
		if ti.Freeleech != "" {
			if containsFold(ti.Freeleech, "free") || strings.Contains(ti.Freeleech, "免") || containsFold(ti.Freeleech, "2x") {
				return true
			}
		}
		return true
	}
	return false
}

func isVariantAllowedCompiled(variant string, allowList []string) bool {
	for _, a := range allowList {
		if strings.EqualFold(a, variant) {
			return true
		}
	}
	return false
}
