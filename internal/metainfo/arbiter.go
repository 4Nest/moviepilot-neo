package metainfo

import (
	"context"
	"hash/maphash"
	"path"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"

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

const (
	parseCacheBuckets   = 512
	parseCacheWays      = 4
	maxExtraBundleCache = 256
)

type compiledCustomMarker struct {
	raw    string
	lowRaw string
	re     *regexp.Regexp
}

type compiledParseOptions struct {
	mergedWords    []string
	wordBundle     *compiledOverlayBundle
	epRules        []compiledEpisodeFormatRule
	groupMatcher   *releaseGroupMatcher
	variantMatcher *ContentVariantMatcher
	markers        []compiledCustomMarker
	siteLabels     []string
}

type compiledOptsCacheSlot struct {
	fp       uint64
	opts     ParseOptions
	compiled *compiledParseOptions
}

type extraBundleEntry struct {
	fp     uint64
	extra  []string
	bundle *compiledOverlayBundle
}

type extraBundleCache struct {
	mu      sync.RWMutex
	entries map[uint64][]*extraBundleEntry
	ring    []*extraBundleEntry
	cursor  int
}

type engineOptionsSnapshot struct {
	version    uint64
	opts       ParseOptions
	compiled   *compiledParseOptions
	extraCache extraBundleCache
}

type parseCacheEntry struct {
	fp       uint64
	version  uint64
	isFile   bool
	title    string
	subtitle string
	dirChain []string
	labels   []string
	extra    []string
	pm       *domain.ParsedMedia
}

type parseCacheBucket struct {
	mu      sync.Mutex
	entries [parseCacheWays]*parseCacheEntry
}

var (
	defaultCompiledOptsOnce sync.Once
	defaultCompiledOptsVal  *compiledParseOptions
	parseOptsCacheSlots     [64]atomic.Pointer[compiledOptsCacheSlot]
	parseOptsHashSeed       = maphash.MakeSeed()
)

func getDefaultCompiledParseOptions() *compiledParseOptions {
	defaultCompiledOptsOnce.Do(func() {
		defaultCompiledOptsVal = &compiledParseOptions{
			wordBundle:     &compiledOverlayBundle{},
			groupMatcher:   getReleaseGroupMatcher(nil),
			variantMatcher: defaultVariantMatcher,
		}
	})
	return defaultCompiledOptsVal
}

func (o ParseOptions) hasCustomConfig() bool {
	return len(o.CustomIdentifiers) > 0 ||
		len(o.SyncedWords) > 0 ||
		len(o.WordsSyncSources) > 0 ||
		len(o.EpisodeFormatRules) > 0 ||
		len(o.CustomReleaseGroups) > 0 ||
		len(o.ContentVariantRules) > 0 ||
		len(o.CustomizationMarkers) > 0 ||
		len(o.SiteLabels) > 0
}

func cloneParseOptions(opts ParseOptions) ParseOptions {
	cp := ParseOptions{
		CustomIdentifiers:    append([]string(nil), opts.CustomIdentifiers...),
		SyncedWords:          append([]string(nil), opts.SyncedWords...),
		EpisodeFormatRules:   append([]EpisodeFormatRule(nil), opts.EpisodeFormatRules...),
		CustomReleaseGroups:  append([]string(nil), opts.CustomReleaseGroups...),
		ContentVariantRules:  append([]string(nil), opts.ContentVariantRules...),
		CustomizationMarkers: append([]string(nil), opts.CustomizationMarkers...),
		SiteLabels:           append([]string(nil), opts.SiteLabels...),
	}
	if len(opts.WordsSyncSources) > 0 {
		cp.WordsSyncSources = make([]WordsSyncSource, len(opts.WordsSyncSources))
		for i, src := range opts.WordsSyncSources {
			ns := src
			ns.Words = append([]string(nil), src.Words...)
			cp.WordsSyncSources[i] = ns
		}
	}
	return cp
}

func compileParseOptions(opts ParseOptions) *compiledParseOptions {
	if !opts.hasCustomConfig() {
		return getDefaultCompiledParseOptions()
	}
	var mergedWords []string
	if len(opts.CustomIdentifiers) > 0 || len(opts.SyncedWords) > 0 || len(opts.WordsSyncSources) > 0 {
		mergedWords = MergeCustomWords(OverlayConfig{
			CustomIdentifiers: opts.CustomIdentifiers,
			SyncedWords:       opts.SyncedWords,
			WordsSyncSources:  opts.WordsSyncSources,
		})
	}
	c := &compiledParseOptions{
		mergedWords:    mergedWords,
		wordBundle:     compileWordBundle(mergedWords),
		epRules:        compileEpisodeFormatRules(opts.EpisodeFormatRules),
		groupMatcher:   getReleaseGroupMatcher(opts.CustomReleaseGroups),
		variantMatcher: GetContentVariantMatcher(opts.ContentVariantRules),
		siteLabels:     append([]string(nil), opts.SiteLabels...),
	}
	if len(opts.CustomizationMarkers) > 0 {
		c.markers = compileCustomizationMarkers(opts.CustomizationMarkers)
	}
	return c
}

func compileCustomizationMarkers(markers []string) []compiledCustomMarker {
	out := make([]compiledCustomMarker, 0, len(markers))
	for _, raw := range markers {
		m := strings.TrimSpace(raw)
		if m == "" || strings.HasPrefix(m, "#") || hasOverlayReDoSRisk(m) {
			continue
		}
		re, err := regexp.Compile("(?i)" + m)
		cm := compiledCustomMarker{raw: m}
		if err != nil {
			cm.lowRaw = strings.ToLower(m)
		} else {
			cm.re = re
		}
		out = append(out, cm)
	}
	return out
}

func fnv64AddUint(h, v uint64) uint64 {
	for i := 0; i < 8; i++ {
		h ^= uint64(byte(v))
		h *= 1099511628211
		v >>= 8
	}
	return h
}

func fnv64AddStr(h uint64, s string) uint64 {
	return (h ^ maphash.String(parseOptsHashSeed, s)) * 1099511628211
}

func fnv64AddStrSlice(h uint64, xs []string) uint64 {
	h = fnv64AddUint(h, uint64(len(xs)))
	for _, s := range xs {
		h = fnv64AddStr(h, s)
	}
	return h
}

func maphashWriteLenString(mh *maphash.Hash, s string) {
	var lenBuf [8]byte
	n := len(s)
	lenBuf[0] = byte(n)
	lenBuf[1] = byte(n >> 8)
	lenBuf[2] = byte(n >> 16)
	lenBuf[3] = byte(n >> 24)
	lenBuf[4] = byte(n >> 32)
	lenBuf[5] = byte(n >> 40)
	lenBuf[6] = byte(n >> 48)
	lenBuf[7] = byte(n >> 56)
	_, _ = mh.Write(lenBuf[:])
	_, _ = mh.WriteString(s)
}

func maphashWriteUint64(mh *maphash.Hash, v uint64) {
	var buf [8]byte
	buf[0] = byte(v)
	buf[1] = byte(v >> 8)
	buf[2] = byte(v >> 16)
	buf[3] = byte(v >> 24)
	buf[4] = byte(v >> 32)
	buf[5] = byte(v >> 40)
	buf[6] = byte(v >> 48)
	buf[7] = byte(v >> 56)
	_, _ = mh.Write(buf[:])
}

func maphashWriteStrSlice(mh *maphash.Hash, xs []string) {
	maphashWriteUint64(mh, uint64(len(xs)))
	for _, s := range xs {
		maphashWriteLenString(mh, s)
	}
}

func fingerprintParseOptions(opts *ParseOptions) uint64 {
	var mh maphash.Hash
	mh.SetSeed(parseOptsHashSeed)
	maphashWriteStrSlice(&mh, opts.CustomIdentifiers)
	maphashWriteStrSlice(&mh, opts.SyncedWords)
	maphashWriteUint64(&mh, uint64(len(opts.WordsSyncSources)))
	for i := range opts.WordsSyncSources {
		src := &opts.WordsSyncSources[i]
		if src.Enabled {
			_ = mh.WriteByte(1)
		} else {
			_ = mh.WriteByte(0)
		}
		maphashWriteLenString(&mh, src.ID)
		maphashWriteStrSlice(&mh, src.Words)
	}
	maphashWriteUint64(&mh, uint64(len(opts.EpisodeFormatRules)))
	for i := range opts.EpisodeFormatRules {
		er := &opts.EpisodeFormatRules[i]
		maphashWriteLenString(&mh, er.Pattern)
		maphashWriteLenString(&mh, er.OffsetExpr)
		maphashWriteUint64(&mh, uint64(er.SeasonGrp))
		maphashWriteUint64(&mh, uint64(er.BeginGrp))
		maphashWriteUint64(&mh, uint64(er.EndGrp))
	}
	maphashWriteStrSlice(&mh, opts.CustomReleaseGroups)
	maphashWriteStrSlice(&mh, opts.ContentVariantRules)
	maphashWriteStrSlice(&mh, opts.CustomizationMarkers)
	maphashWriteStrSlice(&mh, opts.SiteLabels)
	return mh.Sum64()
}

func stringSlicesEqualMeta(a, b []string) bool {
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

func parseOptionsEqual(a, b *ParseOptions) bool {
	if !stringSlicesEqualMeta(a.CustomIdentifiers, b.CustomIdentifiers) ||
		!stringSlicesEqualMeta(a.SyncedWords, b.SyncedWords) ||
		!stringSlicesEqualMeta(a.CustomReleaseGroups, b.CustomReleaseGroups) ||
		!stringSlicesEqualMeta(a.ContentVariantRules, b.ContentVariantRules) ||
		!stringSlicesEqualMeta(a.CustomizationMarkers, b.CustomizationMarkers) ||
		!stringSlicesEqualMeta(a.SiteLabels, b.SiteLabels) {
		return false
	}
	if len(a.WordsSyncSources) != len(b.WordsSyncSources) {
		return false
	}
	for i := range a.WordsSyncSources {
		sa, sb := &a.WordsSyncSources[i], &b.WordsSyncSources[i]
		if sa.Enabled != sb.Enabled || sa.ID != sb.ID || sa.URL != sb.URL || !stringSlicesEqualMeta(sa.Words, sb.Words) {
			return false
		}
	}
	if len(a.EpisodeFormatRules) != len(b.EpisodeFormatRules) {
		return false
	}
	for i := range a.EpisodeFormatRules {
		if a.EpisodeFormatRules[i] != b.EpisodeFormatRules[i] {
			return false
		}
	}
	return true
}

func getCompiledParseOptionsCached(opts ParseOptions) *compiledParseOptions {
	if !opts.hasCustomConfig() {
		return getDefaultCompiledParseOptions()
	}
	fp := fingerprintParseOptions(&opts)
	slot := parseOptsCacheSlots[fp&63].Load()
	if slot != nil && slot.fp == fp && parseOptionsEqual(&slot.opts, &opts) {
		return slot.compiled
	}
	cloned := cloneParseOptions(opts)
	compiled := compileParseOptions(cloned)
	parseOptsCacheSlots[fp&63].Store(&compiledOptsCacheSlot{
		fp:       fp,
		opts:     cloned,
		compiled: compiled,
	})
	return compiled
}

// Engine 是 NeoLex v2 六阶段无损 AST 识别引擎的核心实现，并发安全，支持热更新词表配置，
// 并完整实现 L0 domain.MediaRecognizer 窄接口。
// 运行期读取完全无锁：UpdateOptions 一次性预编译全局词表/制作组/变体快照并递增版本号。
type Engine struct {
	mu         sync.Mutex
	snap       atomic.Pointer[engineOptionsSnapshot]
	versionSeq atomic.Uint64
	parseCache [parseCacheBuckets]parseCacheBucket
}

// NewEngine 创建 NeoLex v2 识别引擎实例，并预编译初始词表快照。
func NewEngine(opts ParseOptions) *Engine {
	e := &Engine{}
	e.UpdateOptions(opts)
	return e
}

// UpdateOptions 运行期热更新词表与识别规则配置（预编译全局词表快照并递增版本号，零重启无锁生效）。
func (e *Engine) UpdateOptions(opts ParseOptions) {
	if e == nil {
		return
	}
	cloned := cloneParseOptions(opts)
	compiled := compileParseOptions(cloned)
	e.mu.Lock()
	ver := e.versionSeq.Add(1)
	e.snap.Store(&engineOptionsSnapshot{
		version:  ver,
		opts:     cloned,
		compiled: compiled,
	})
	e.mu.Unlock()
}

func (e *Engine) loadSnapshot() *engineOptionsSnapshot {
	if e == nil {
		return &engineOptionsSnapshot{
			version:  0,
			compiled: getDefaultCompiledParseOptions(),
		}
	}
	if s := e.snap.Load(); s != nil {
		return s
	}
	e.UpdateOptions(ParseOptions{})
	return e.snap.Load()
}

func (snap *engineOptionsSnapshot) getExtraWordBundle(extra []string) *compiledOverlayBundle {
	if len(extra) == 0 {
		return snap.compiled.wordBundle
	}
	fp := fnv64AddStrSlice(14695981039346656037, extra)

	snap.extraCache.mu.RLock()
	for _, entry := range snap.extraCache.entries[fp] {
		if stringSlicesEqualMeta(entry.extra, extra) {
			snap.extraCache.mu.RUnlock()
			return entry.bundle
		}
	}
	snap.extraCache.mu.RUnlock()

	// 将订阅级 extraCustomWords 与当前 snapshot 的全局词表合并不污染全局 overlayCache
	extraClean := MergeCustomWords(OverlayConfig{CustomIdentifiers: extra})
	merged := make([]string, 0, len(extraClean)+len(snap.compiled.mergedWords))
	merged = append(merged, extraClean...)
	merged = append(merged, snap.compiled.mergedWords...)
	bundle := compileWordBundle(merged)

	entry := &extraBundleEntry{
		fp:     fp,
		extra:  append([]string(nil), extra...),
		bundle: bundle,
	}

	snap.extraCache.mu.Lock()
	for _, existing := range snap.extraCache.entries[fp] {
		if stringSlicesEqualMeta(existing.extra, extra) {
			snap.extraCache.mu.Unlock()
			return existing.bundle
		}
	}
	if snap.extraCache.entries == nil {
		snap.extraCache.entries = make(map[uint64][]*extraBundleEntry, 32)
		snap.extraCache.ring = make([]*extraBundleEntry, 0, maxExtraBundleCache)
	}
	if len(snap.extraCache.ring) >= maxExtraBundleCache {
		evict := snap.extraCache.ring[snap.extraCache.cursor]
		list := snap.extraCache.entries[evict.fp]
		for i, item := range list {
			if item == evict {
				list[i] = list[len(list)-1]
				list = list[:len(list)-1]
				break
			}
		}
		if len(list) == 0 {
			delete(snap.extraCache.entries, evict.fp)
		} else {
			snap.extraCache.entries[evict.fp] = list
		}
		snap.extraCache.ring[snap.extraCache.cursor] = entry
		snap.extraCache.cursor++
		if snap.extraCache.cursor >= maxExtraBundleCache {
			snap.extraCache.cursor = 0
		}
	} else {
		snap.extraCache.ring = append(snap.extraCache.ring, entry)
	}
	snap.extraCache.entries[fp] = append(snap.extraCache.entries[fp], entry)
	snap.extraCache.mu.Unlock()
	return bundle
}

func cloneIntPtr(p *int) *int {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// cloneParsedMedia 对缓存命中的 ParsedMedia 返回独立深拷贝，防止调用方修改指针或切片字段污染缓存。
func cloneParsedMedia(src *domain.ParsedMedia) *domain.ParsedMedia {
	if src == nil {
		return nil
	}
	dst := *src
	dst.BeginSeason = cloneIntPtr(src.BeginSeason)
	dst.EndSeason = cloneIntPtr(src.EndSeason)
	dst.BeginEpisode = cloneIntPtr(src.BeginEpisode)
	dst.EndEpisode = cloneIntPtr(src.EndEpisode)
	dst.FPS = cloneIntPtr(src.FPS)
	dst.ExplicitTMDBID = cloneIntPtr(src.ExplicitTMDBID)
	dst.ExplicitBangumiID = cloneIntPtr(src.ExplicitBangumiID)
	dst.ExplicitAnilistID = cloneIntPtr(src.ExplicitAnilistID)

	if len(src.DirChain) > 0 {
		dst.DirChain = append([]string(nil), src.DirChain...)
	}
	if len(src.EpisodeList) > 0 {
		dst.EpisodeList = append([]int(nil), src.EpisodeList...)
	}
	if len(src.SubtitleTags) > 0 {
		dst.SubtitleTags = append([]string(nil), src.SubtitleTags...)
	}
	if len(src.AudioTags) > 0 {
		dst.AudioTags = append([]string(nil), src.AudioTags...)
	}
	if len(src.CustomWords) > 0 {
		dst.CustomWords = append([]string(nil), src.CustomWords...)
	}
	if len(src.ApplyWords) > 0 {
		dst.ApplyWords = append([]string(nil), src.ApplyWords...)
	}
	if len(src.Tokens) > 0 {
		dst.Tokens = append([]domain.DialectToken(nil), src.Tokens...)
	}
	if len(src.SpanMaps) > 0 {
		dst.SpanMaps = append([]domain.RuneSpanMap(nil), src.SpanMaps...)
	}
	if len(src.Negated.RawTerms) > 0 {
		dst.Negated.RawTerms = append([]string(nil), src.Negated.RawTerms...)
	}
	if len(src.NegatedFeatures) > 0 {
		dst.NegatedFeatures = append([]string(nil), src.NegatedFeatures...)
	}
	if len(src.AmbiguityFlags) > 0 {
		dst.AmbiguityFlags = append([]domain.AmbiguityFlag(nil), src.AmbiguityFlags...)
	}
	return &dst
}

func computeParseCacheKeyFP(version uint64, isFile bool, title, subtitle string, dirChain, labels, extra []string) uint64 {
	h := uint64(14695981039346656037)
	h = fnv64AddUint(h, version)
	if isFile {
		h ^= 1
	}
	h *= 1099511628211
	h = fnv64AddStr(h, title)
	h = fnv64AddStr(h, subtitle)
	h = fnv64AddStrSlice(h, dirChain)
	h = fnv64AddStrSlice(h, labels)
	h = fnv64AddStrSlice(h, extra)
	return h
}

func (e *Engine) lookupParseCache(fp, version uint64, isFile bool, title, subtitle string, dirChain, labels, extra []string) (*domain.ParsedMedia, bool) {
	if e == nil || len(title)+len(subtitle) > 2048 {
		return nil, false
	}
	b := &e.parseCache[fp&(parseCacheBuckets-1)]
	b.mu.Lock()
	for i := 0; i < parseCacheWays; i++ {
		ent := b.entries[i]
		if ent == nil {
			break
		}
		if ent.fp == fp &&
			ent.version == version &&
			ent.isFile == isFile &&
			ent.title == title &&
			ent.subtitle == subtitle &&
			stringSlicesEqualMeta(ent.dirChain, dirChain) &&
			stringSlicesEqualMeta(ent.labels, labels) &&
			stringSlicesEqualMeta(ent.extra, extra) {
			// LRU 前移一位，保持高频条目前置
			if i > 0 {
				copy(b.entries[1:i+1], b.entries[0:i])
				b.entries[0] = ent
			}
			pm := cloneParsedMedia(ent.pm)
			b.mu.Unlock()
			return pm, true
		}
	}
	b.mu.Unlock()
	return nil, false
}

func (e *Engine) storeParseCache(fp, version uint64, isFile bool, title, subtitle string, dirChain, labels, extra []string, pm *domain.ParsedMedia) {
	if e == nil || pm == nil || len(title)+len(subtitle) > 2048 {
		return
	}
	ent := &parseCacheEntry{
		fp:       fp,
		version:  version,
		isFile:   isFile,
		title:    title,
		subtitle: subtitle,
		dirChain: append([]string(nil), dirChain...),
		labels:   append([]string(nil), labels...),
		extra:    append([]string(nil), extra...),
		pm:       cloneParsedMedia(pm),
	}
	b := &e.parseCache[fp&(parseCacheBuckets-1)]
	b.mu.Lock()
	// 避免并发 miss 重复写同 key
	for i := 0; i < parseCacheWays; i++ {
		if b.entries[i] == nil {
			copy(b.entries[1:i+1], b.entries[0:i])
			b.entries[0] = ent
			b.mu.Unlock()
			return
		}
		cur := b.entries[i]
		if cur.fp == fp && cur.version == version && cur.isFile == isFile &&
			cur.title == title && cur.subtitle == subtitle &&
			stringSlicesEqualMeta(cur.dirChain, dirChain) &&
			stringSlicesEqualMeta(cur.labels, labels) &&
			stringSlicesEqualMeta(cur.extra, extra) {
			b.entries[i] = ent
			b.mu.Unlock()
			return
		}
	}
	// 驱逐末尾最久未使用项
	copy(b.entries[1:], b.entries[:parseCacheWays-1])
	b.entries[0] = ent
	b.mu.Unlock()
}

func mergeEffectiveLabels(base, extra []string) []string {
	if len(extra) == 0 {
		return base
	}
	if len(base) == 0 {
		return extra
	}
	out := make([]string, len(base)+len(extra))
	copy(out, base)
	copy(out[len(base):], extra)
	return out
}

// Parse 实现 domain.MediaRecognizer 接口：执行完整 Stage 0 -> Stage 4 无损词法识别。
func (e *Engine) Parse(_ context.Context, title string, subtitle string, dirChain []string, isFile bool) (*domain.ParsedMedia, error) {
	snap := e.loadSnapshot()
	if len(title)+len(subtitle) <= 2048 {
		fp := computeParseCacheKeyFP(snap.version, isFile, title, subtitle, dirChain, nil, nil)
		if cached, ok := e.lookupParseCache(fp, snap.version, isFile, title, subtitle, dirChain, nil, nil); ok {
			return cached, nil
		}
		pm := parseWithCompiled(title, subtitle, dirChain, isFile, snap.compiled, snap.compiled.siteLabels, snap.compiled.wordBundle)
		e.storeParseCache(fp, snap.version, isFile, title, subtitle, dirChain, nil, nil, pm)
		return pm, nil
	}
	return parseWithCompiled(title, subtitle, dirChain, isFile, snap.compiled, snap.compiled.siteLabels, snap.compiled.wordBundle), nil
}

// ParseWithLabels 执行带站点标签融合的完整识别（供搜种引擎传入 torrent.Labels）。
func (e *Engine) ParseWithLabels(_ context.Context, title string, subtitle string, labels []string) (*domain.ParsedMedia, error) {
	snap := e.loadSnapshot()
	if len(title)+len(subtitle) <= 2048 {
		fp := computeParseCacheKeyFP(snap.version, false, title, subtitle, nil, labels, nil)
		if cached, ok := e.lookupParseCache(fp, snap.version, false, title, subtitle, nil, labels, nil); ok {
			return cached, nil
		}
		effLabels := mergeEffectiveLabels(snap.compiled.siteLabels, labels)
		pm := parseWithCompiled(title, subtitle, nil, false, snap.compiled, effLabels, snap.compiled.wordBundle)
		e.storeParseCache(fp, snap.version, false, title, subtitle, nil, labels, nil, pm)
		return pm, nil
	}
	effLabels := mergeEffectiveLabels(snap.compiled.siteLabels, labels)
	return parseWithCompiled(title, subtitle, nil, false, snap.compiled, effLabels, snap.compiled.wordBundle), nil
}

// ParseWithExtra 执行带站点标签与附加自定义识别词（如订阅级 CustomWords）叠加的完整识别。
// extraCustomWords 缓存在当前 optionsVersion 快照内，严禁污染全局词表缓存。
func (e *Engine) ParseWithExtra(_ context.Context, title string, subtitle string, labels []string, extraCustomWords []string) (*domain.ParsedMedia, error) {
	snap := e.loadSnapshot()
	if len(title)+len(subtitle) <= 2048 {
		fp := computeParseCacheKeyFP(snap.version, false, title, subtitle, nil, labels, extraCustomWords)
		if cached, ok := e.lookupParseCache(fp, snap.version, false, title, subtitle, nil, labels, extraCustomWords); ok {
			return cached, nil
		}
		wordBundle := snap.getExtraWordBundle(extraCustomWords)
		effLabels := mergeEffectiveLabels(snap.compiled.siteLabels, labels)
		pm := parseWithCompiled(title, subtitle, nil, false, snap.compiled, effLabels, wordBundle)
		e.storeParseCache(fp, snap.version, false, title, subtitle, nil, labels, extraCustomWords, pm)
		return pm, nil
	}
	wordBundle := snap.getExtraWordBundle(extraCustomWords)
	effLabels := mergeEffectiveLabels(snap.compiled.siteLabels, labels)
	return parseWithCompiled(title, subtitle, nil, false, snap.compiled, effLabels, wordBundle), nil
}

// ParseBatch 实现 domain.MediaRecognizer 接口：批量无锁识别（共享单次快照 + 命中缓存自动深拷贝隔离）。
func (e *Engine) ParseBatch(ctx context.Context, items []domain.RecognizeInput) ([]*domain.ParsedMedia, error) {
	snap := e.loadSnapshot()
	out := make([]*domain.ParsedMedia, len(items))
	for i, item := range items {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		if len(item.Title)+len(item.Subtitle) <= 2048 {
			fp := computeParseCacheKeyFP(snap.version, item.IsFile, item.Title, item.Subtitle, item.DirChain, nil, nil)
			if cached, ok := e.lookupParseCache(fp, snap.version, item.IsFile, item.Title, item.Subtitle, item.DirChain, nil, nil); ok {
				out[i] = cached
				continue
			}
			pm := parseWithCompiled(item.Title, item.Subtitle, item.DirChain, item.IsFile, snap.compiled, snap.compiled.siteLabels, snap.compiled.wordBundle)
			e.storeParseCache(fp, snap.version, item.IsFile, item.Title, item.Subtitle, item.DirChain, nil, nil, pm)
			out[i] = pm
			continue
		}
		out[i] = parseWithCompiled(item.Title, item.Subtitle, item.DirChain, item.IsFile, snap.compiled, snap.compiled.siteLabels, snap.compiled.wordBundle)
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
	compiled := getCompiledParseOptionsCached(opts)
	return parseWithCompiled(title, subtitle, dirChain, isFile, compiled, compiled.siteLabels, compiled.wordBundle)
}

func parseWithCompiled(
	title, subtitle string,
	dirChain []string,
	isFile bool,
	compiled *compiledParseOptions,
	siteLabels []string,
	wordBundle *compiledOverlayBundle,
) *domain.ParsedMedia {
	rawTitle := strings.TrimSpace(title)
	rawSub := strings.TrimSpace(subtitle)

	var dirCopy []string
	if len(dirChain) > 0 {
		dirCopy = append([]string(nil), dirChain...)
	}
	pm := &domain.ParsedMedia{
		IsFile:       isFile,
		OrgString:    rawTitle,
		Subtitle:     rawSub,
		DirChain:     dirCopy,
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

	// ---------------- Stage 0: 非破坏性词表 Overlay ----------------
	var overlayRes OverlayResult
	hasWords := wordBundle != nil && len(wordBundle.rules) > 0
	if hasWords || (hasExplicitAnchorDelimiter(rawTitle) && explicitAnchorHintAC.ContainsAny(rawTitle)) {
		overlayRes = applyOverlayWithBundle(rawTitle, wordBundle)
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
	cfg := dialectParseCfg{
		groupMatcher:   compiled.groupMatcher,
		variantMatcher: compiled.variantMatcher,
	}
	ev := parseTitleWithDialectCfg(tree, overlayRes.PreparedText, cfg)
	mergeAnchor(&overlayRes.Anchor, ev.ExplicitAnchor)

	// 仅当自定义词实际修改了标题时，运行轻量仅提取片名+季号的 Stage 1/2 复核（跳过 StaticTokens/TechSpecs/官组/变体重复扫描）
	seasonStrippedByWords := false
	if len(overlayRes.AppliedWords) > 0 {
		origTree := scanLexTree(rawTitle, dirChain, isFile, false)
		liteCfg := cfg
		liteCfg.skipHeavyMeta = true
		origEv := parseTitleWithDialectCfg(origTree, rawTitle, liteCfg)
		pm.OriginalName = preferredTitle(origEv.CNName, origEv.ENName)
		if origEv.BeginSeason != nil && ev.BeginSeason == nil {
			seasonStrippedByWords = true
		}
	}

	// EpisodeFormatRuleTable 自定义集数定位兜底（主标题无集号时生效）
	if ev.BeginEpisode == nil && len(compiled.epRules) > 0 {
		if s, b, e, ok := applyEpisodeFormatRulesWithBundle(overlayRes.PreparedText, compiled.epRules); ok {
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
	if rawSub != "" && (hasWords || (hasExplicitAnchorDelimiter(rawSub) && explicitAnchorHintAC.ContainsAny(rawSub))) {
		subOv := applyOverlayWithBundle(rawSub, wordBundle)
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
			ev.ContentVariant = compiled.variantMatcher.MatchSubtitleSafe(preparedSub)
		}
	}

	// 站点标签融合（受 NegatedFeatures 约束）
	if len(siteLabels) > 0 {
		mergeSiteLabelsIntoEvidence(&ev, siteLabels, negRes.Negated)
	}

	// 若主标题自身存在否定特征（如标题写 "无DV" / "不含杜比"），清理被否定的特效与标签
	if negRes.Negated.HasAny() {
		applyNegationFilter(&ev, negRes.Negated)
	}

	// ---------------- 显式锚点最高优先级覆盖 ----------------
	applyExplicitAnchor(&ev, pm, overlayRes.Anchor)

	// 自定义占位符提取（使用预编译正 则，严禁热路径现场 regexp.Compile）
	if len(compiled.markers) > 0 {
		custText := rawTitle
		if rawSub != "" {
			custText = rawTitle + " " + rawSub
		}
		pm.Customization = matchCompiledCustomization(custText, compiled.markers)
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

func hasDVUpperToken(s string) bool {
	for i := 0; i+1 < len(s); i++ {
		if (s[i] == 'd' || s[i] == 'D') && (s[i+1] == 'v' || s[i+1] == 'V') {
			return true
		}
	}
	return false
}

func hasHDRUpperToken(s string) bool {
	for i := 0; i+2 < len(s); i++ {
		c0, c1, c2 := s[i], s[i+1], s[i+2]
		if (c0 == 'h' || c0 == 'H') && (c2 == 'r' || c2 == 'R') {
			if c1 == 'd' || c1 == 'D' {
				return true // HDR
			}
		}
		if (c0 == 'h' || c0 == 'H') && (c1 == 'l' || c1 == 'L') && (c2 == 'g' || c2 == 'G') {
			return true // HLG
		}
	}
	return false
}

func hasExplicitDVWordHint(s string) (hasP7, hasP8, hasP5 bool) {
	if s == "" {
		return false, false, false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x80 {
			if i+5 < len(s) {
				// 双层(E58F8C E5B182) / 雙層(E99B99 E5B1A4) / 单层(E58D95 E5B182) / 單層(E596AE E5B1A4)
				if (c == 0xE5 && s[i+1] == 0x8F && s[i+2] == 0x8C && s[i+3] == 0xE5 && s[i+4] == 0xB1 && s[i+5] == 0x82) ||
					(c == 0xE9 && s[i+1] == 0x9B && s[i+2] == 0x99 && s[i+3] == 0xE5 && s[i+4] == 0xB1 && s[i+5] == 0xA4) {
					hasP7 = true
				} else if (c == 0xE5 && s[i+1] == 0x8D && s[i+2] == 0x95 && s[i+3] == 0xE5 && s[i+4] == 0xB1 && s[i+5] == 0x82) ||
					(c == 0xE5 && s[i+1] == 0x96 && s[i+2] == 0xAE && s[i+3] == 0xE5 && s[i+4] == 0xB1 && s[i+5] == 0xA4) {
					hasP8 = true
				}
			}
			continue
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		switch c {
		case 'p':
			if i+1 < len(s) {
				n := s[i+1]
				if n == '7' {
					hasP7 = true
				} else if n == '8' {
					hasP8 = true
				} else if n == '5' && (i == 0 || (s[i-1] != 'd' && s[i-1] != 'D')) {
					hasP5 = true
				} else if i+6 < len(s) && equalsFoldSuffix6(s[i+1:i+7], "rofile") {
					hasP7, hasP8, hasP5 = true, true, true
					return
				}
			}
		case 'd':
			if i+6 < len(s) && s[i+4] == '.' && s[i+5] == '0' &&
				(asciiEqualFold3(s[i+1:i+4], 'v', 'h', 'e') || asciiEqualFold3(s[i+1:i+4], 'v', 'h', '1')) {
				switch s[i+6] {
				case '7':
					hasP7 = true
				case '8':
					hasP8 = true
				case '5':
					hasP5 = true
				}
			}
		case 'f':
			if i+2 < len(s) && (s[i+1] == 'e' || s[i+1] == 'E') && (s[i+2] == 'l' || s[i+2] == 'L') {
				hasP7 = true
			}
		case 'm':
			if i+2 < len(s) && (s[i+1] == 'e' || s[i+1] == 'E') && (s[i+2] == 'l' || s[i+2] == 'L') {
				hasP7 = true
			}
		case 'b':
			if i+4 < len(s) && (s[i+1] == 'l' || s[i+1] == 'L') && s[i+2] == '+' && (s[i+3] == 'e' || s[i+3] == 'E') && (s[i+4] == 'l' || s[i+4] == 'L') {
				hasP7 = true
			}
		}
	}
	return hasP7, hasP8, hasP5
}

func equalsFoldSuffix6(s string, lower string) bool {
	if len(s) < 6 {
		return false
	}
	for i := 0; i < 6; i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lower[i] {
			return false
		}
	}
	return true
}

func hasArbiterBDEncodeIn(s string) bool {
	if s == "" {
		return false
	}
	if !containsFoldASCII(s, "265") && !containsFoldASCII(s, "bdrip") && !containsFoldASCII(s, "brrip") && !containsFoldASCII(s, "muhd") && !containsFoldASCII(s, "encode") {
		return false
	}
	return reArbiterBDEncode.MatchString(s)
}

// inferParsedDVProfile 轻量零回溯推导 ParsedMedia.DVProfile（与 L2 filter.ClassifyDVProfile 边界 100% 一致，遵守 DAG 不导包）。
func inferParsedDVProfile(pm *domain.ParsedMedia, subHasDV bool) string {
	if pm == nil {
		return ""
	}
	hasDV := subHasDV || hasDVUpperToken(pm.DynamicRange) || hasDVUpperToken(pm.ResourceEffect)
	if !hasDV {
		return ""
	}
	tP7, tP8, tP5 := hasExplicitDVWordHint(pm.OrgString)
	var sP7, sP8, sP5 bool
	if pm.Subtitle != "" {
		sP7, sP8, sP5 = hasExplicitDVWordHint(pm.Subtitle)
	}
	var p7, p8, p5 bool
	if tP7 || sP7 {
		p7 = (tP7 && reArbiterExpP7.MatchString(pm.OrgString)) || (sP7 && reArbiterExpP7.MatchString(pm.Subtitle))
	}
	if tP8 || sP8 {
		p8 = (tP8 && reArbiterExpP8.MatchString(pm.OrgString)) || (sP8 && reArbiterExpP8.MatchString(pm.Subtitle))
	}
	if tP5 || sP5 {
		p5 = (tP5 && reArbiterExpP5.MatchString(pm.OrgString)) || (sP5 && reArbiterExpP5.MatchString(pm.Subtitle))
	}
	if !p7 && !p8 && !p5 && pm.Subtitle != "" && (tP7 || sP7 || tP8 || sP8 || tP5 || sP5) {
		// 跨串边缘兜底（如主标题末尾写 DV，副标题开头写 P8）
		combined := pm.OrgString + " " + pm.Subtitle
		if tP7 || sP7 {
			p7 = reArbiterExpP7.MatchString(combined)
		}
		if tP8 || sP8 {
			p8 = reArbiterExpP8.MatchString(combined)
		}
		if tP5 || sP5 {
			p5 = reArbiterExpP5.MatchString(combined)
		}
	}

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
	hasRemux := containsFoldASCII(pm.ResourceType, "remux")
	hasWeb := containsFoldASCII(pm.ResourceType, "web")
	isHybrid := func() bool {
		return strings.Contains(pm.Edition, "HYBRID") || containsFoldASCII(pm.OrgString, "hybrid") || (pm.Subtitle != "" && containsFoldASCII(pm.Subtitle, "hybrid"))
	}

	if hasRemux && !hasWeb {
		if isHybrid() {
			return "GRAY"
		}
		return "DVP7"
	}
	if hasWeb && !hasRemux {
		hasHDR := !pm.Negated.NoHDR && (hasHDRUpperToken(pm.ResourceEffect) || hasHDRUpperToken(pm.DynamicRange))
		if hasHDR || isHybrid() {
			return "DVP8"
		}
		return "DVP5"
	}
	// 仅非 Remux / 非 WEB 路径才需检测蓝光重编码（含 "x265 10bit"、"x265"、"BDRIP"、"mUHD"、"Encode"），避免无谓扫描
	hasBDEncode := containsFoldASCII(pm.VideoEncode, "x265") ||
		containsFoldASCII(pm.ResourceType, "bdrip") ||
		hasArbiterBDEncodeIn(pm.OrgString) ||
		(pm.Subtitle != "" && hasArbiterBDEncodeIn(pm.Subtitle))
	if hasBDEncode && !hasWeb && !hasRemux {
		return "DVP8"
	}
	if !isHybrid() && !hasRemux && !hasBDEncode && !hasWeb && (containsFoldASCII(pm.ResourceType, "bluray") || containsFoldASCII(pm.ResourceType, "bd")) {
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

var (
	customMarkerRegexCache       sync.Map // pattern -> *regexp.Regexp (nil sentinel not stored; only valid)
	customMarkerRegexCacheMu     sync.Mutex
	customMarkerRegexCacheRing   []string
	customMarkerRegexCacheCursor int
)

const maxCustomMarkerRegexCache = 512

func matchCompiledCustomization(text string, markers []compiledCustomMarker) string {
	var hits []string
	var lowText string
	for _, cm := range markers {
		if cm.re == nil {
			if cm.lowRaw != "" {
				if lowText == "" {
					lowText = strings.ToLower(text)
				}
				if strings.Contains(lowText, cm.lowRaw) {
					hits = appendUnique(hits, cm.raw)
				}
			}
			continue
		}
		if loc := cm.re.FindString(text); loc != "" {
			hits = appendUnique(hits, loc)
		}
	}
	return strings.Join(hits, ".")
}

func matchCustomization(text string, markers []string) string {
	var hits []string
	var lowText string
	for _, raw := range markers {
		m := strings.TrimSpace(raw)
		if m == "" || strings.HasPrefix(m, "#") {
			continue
		}
		var re *regexp.Regexp
		if v, ok := customMarkerRegexCache.Load(m); ok {
			re = v.(*regexp.Regexp)
		} else {
			if hasOverlayReDoSRisk(m) {
				continue
			}
			compiled, err := regexp.Compile("(?i)" + m)
			if err == nil {
				customMarkerRegexCacheMu.Lock()
				if _, exists := customMarkerRegexCache.Load(m); !exists {
					if customMarkerRegexCacheRing == nil {
						customMarkerRegexCacheRing = make([]string, 0, maxCustomMarkerRegexCache)
					}
					if len(customMarkerRegexCacheRing) >= maxCustomMarkerRegexCache {
						customMarkerRegexCache.Delete(customMarkerRegexCacheRing[customMarkerRegexCacheCursor])
						customMarkerRegexCacheRing[customMarkerRegexCacheCursor] = m
						customMarkerRegexCacheCursor++
						if customMarkerRegexCacheCursor >= maxCustomMarkerRegexCache {
							customMarkerRegexCacheCursor = 0
						}
					} else {
						customMarkerRegexCacheRing = append(customMarkerRegexCacheRing, m)
					}
					customMarkerRegexCache.Store(m, compiled)
				}
				customMarkerRegexCacheMu.Unlock()
				re = compiled
			}
		}
		if re == nil {
			if lowText == "" {
				lowText = strings.ToLower(text)
			}
			if strings.Contains(lowText, strings.ToLower(m)) {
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
	if pm.BeginEpisode != nil && pm.EndEpisode == nil && (pm.EndSeason == nil || pm.BeginSeason == nil || *pm.EndSeason <= *pm.BeginSeason) {
		s := 1
		if pm.BeginSeason != nil {
			s = *pm.BeginSeason
		}
		e := *pm.BeginEpisode
		if s >= 0 && s < len(fmtSETable) && e >= 0 && e < len(fmtSETable[0]) {
			return fmtSETable[s][e]
		}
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

var (
	fmtSNumTable [100]string
	fmtENumTable [100]string
	fmtSETable   [10][32]string
)

func init() {
	for i := 0; i < 100; i++ {
		if i < 10 {
			fmtSNumTable[i] = "S0" + strconvItoa(i)
			fmtENumTable[i] = "E0" + strconvItoa(i)
		} else {
			fmtSNumTable[i] = "S" + strconvItoa(i)
			fmtENumTable[i] = "E" + strconvItoa(i)
		}
	}
	for s := 0; s < len(fmtSETable); s++ {
		for e := 0; e < len(fmtSETable[s]); e++ {
			fmtSETable[s][e] = fmtSNumTable[s] + fmtENumTable[e]
		}
	}
}

func formatSNum(n int) string {
	if n >= 0 && n < len(fmtSNumTable) {
		return fmtSNumTable[n]
	}
	return "S" + strconvItoa(n)
}

func formatENum(n int) string {
	if n >= 0 && n < len(fmtENumTable) {
		return fmtENumTable[n]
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
