package indexer

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// SSEEventType 定义聚合搜索 SSE 推流事件类型（100% 兼容既有前端契约）。
type SSEEventType string

const (
	SSEEventProgress SSEEventType = "progress"
	SSEEventAppend   SSEEventType = "append"
	SSEEventReplace  SSEEventType = "replace"
	SSEEventDone     SSEEventType = "done"
)

// SearchResultItem 将单个种子及其识别、目标媒体与 L1-L3 过滤决策整合为 SSE 返回条目。
type SearchResultItem struct {
	Torrent  domain.TorrentInfo     `json:"torrent_info"`
	Parsed   *domain.ParsedMedia    `json:"meta_info,omitempty"`
	Media    *domain.MediaInfo      `json:"media_info,omitempty"`
	Decision *domain.FilterDecision `json:"filter_decision,omitempty"`
}

// SearchSiteProgress 描述单站在多站聚合搜索中的实时进度快照。
type SearchSiteProgress struct {
	SiteName string `json:"site_name"`
	Domain   string `json:"domain,omitempty"`
	Status   string `json:"status"` // pending / done / error
	Count    int    `json:"count"`
}

// SearchSSEEvent 描述推送给前端的单帧 SSE 事件。
type SearchSSEEvent struct {
	Event      SSEEventType         `json:"event"`
	Progress   int                  `json:"progress,omitempty"`
	Text       string               `json:"text,omitempty"`
	Items      []SearchResultItem   `json:"items,omitempty"`
	Total      int                  `json:"total,omitempty"`
	Site       string               `json:"site,omitempty"`
	TotalSites int                  `json:"total_sites,omitempty"`
	Sites      []SearchSiteProgress `json:"sites,omitempty"`
}

// SearchRequest 定义跨站并发聚合搜索请求。
type SearchRequest struct {
	Keywords           []string
	MediaType          domain.MediaType
	Category           string
	Sites              []*ResolvedSite
	MaxPagesPerSite    int
	MaxConcurrency     int
	FlushInterval      time.Duration // 默认 1s
	FlushBatchSize     int           // 默认 48 条
	FilterProfileName  string
	FilterProfileNames []string
	MediaCategory      string
	DisableFilter      bool
	PreserveOrder      bool
	RequireEpisode     *int
	RequireSeason      *int
	ExpectedTMDBID     int
	ExpectedIMDBID     string
	ExpectedMedia      *domain.MediaInfo
	Recognizer         domain.MediaRecognizer
	Filter             domain.TorrentFilter
}

type siteSearchCacheEntry struct {
	res       SpiderResult
	expiresAt time.Time
}

type siteSearchFlight struct {
	done chan struct{}
	res  SpiderResult
	err  error
}

// SearchEngine 执行「跨站并发 × 单站限流信号量 × 短期结果缓存与 Singleflight 合并 × 429 外层即停 × 双键去重 × SSE 推流」。
type SearchEngine struct {
	spiders  *SpiderRegistry
	sentinel *SiteHealthSentinel
	logger   *slog.Logger

	siteSemMu   sync.Mutex
	siteSems    map[string]chan struct{}
	cacheMu     sync.RWMutex
	searchCache map[string]siteSearchCacheEntry
	flightMu    sync.Mutex
	flights     map[string]*siteSearchFlight
}

// NewSearchEngine 创建聚合搜索引擎。
func NewSearchEngine(spiders *SpiderRegistry, sentinel *SiteHealthSentinel) *SearchEngine {
	return &SearchEngine{
		spiders:     spiders,
		sentinel:    sentinel,
		siteSems:    make(map[string]chan struct{}),
		searchCache: make(map[string]siteSearchCacheEntry),
		flights:     make(map[string]*siteSearchFlight),
	}
}

func (e *SearchEngine) acquireSiteSlot(ctx context.Context, domainKey string) (func(), error) {
	key := strings.ToLower(strings.TrimSpace(domainKey))
	if key == "" {
		return func() {}, nil
	}
	e.siteSemMu.Lock()
	if e.siteSems == nil {
		e.siteSems = make(map[string]chan struct{})
	}
	sem, ok := e.siteSems[key]
	if !ok {
		// 每个站点域名独立限并发 2，彻底防止并发订阅/多工作流瞬间击穿站点风控
		sem = make(chan struct{}, 2)
		e.siteSems[key] = sem
	}
	e.siteSemMu.Unlock()

	select {
	case sem <- struct{}{}:
		return func() { <-sem }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// cachedSearchSite 对单站单关键词单页搜索提供 120s 短期内存缓存与并发 singleflight 合并（仅缓存成功结果，绝不缓存错误）。
func (e *SearchEngine) cachedSearchSite(ctx context.Context, site *ResolvedSite, kw string, mtype domain.MediaType, category string, page int) (SpiderResult, error) {
	if e == nil || e.spiders == nil || site == nil {
		return SpiderResult{}, fmt.Errorf("搜索蜘蛛未初始化")
	}
	cacheKey := fmt.Sprintf("%d|%s|%s|%s|%s|%d", site.Runtime.ID, strings.ToLower(site.Def.Domain), strings.ToLower(strings.TrimSpace(kw)), string(mtype), strings.TrimSpace(category), page)

	now := time.Now()
	e.cacheMu.RLock()
	if ent, ok := e.searchCache[cacheKey]; ok && now.Before(ent.expiresAt) {
		e.cacheMu.RUnlock()
		return ent.res, nil
	}
	e.cacheMu.RUnlock()

	e.flightMu.Lock()
	if e.flights == nil {
		e.flights = make(map[string]*siteSearchFlight)
	}
	if fl, ok := e.flights[cacheKey]; ok {
		e.flightMu.Unlock()
		select {
		case <-fl.done:
			return fl.res, fl.err
		case <-ctx.Done():
			return SpiderResult{}, ctx.Err()
		}
	}
	fl := &siteSearchFlight{done: make(chan struct{})}
	e.flights[cacheKey] = fl
	e.flightMu.Unlock()

	defer func() {
		e.flightMu.Lock()
		delete(e.flights, cacheKey)
		e.flightMu.Unlock()
		close(fl.done)
	}()

	release, err := e.acquireSiteSlot(ctx, site.Def.Domain)
	if err != nil {
		fl.err = err
		return SpiderResult{}, err
	}
	defer release()

	res, err := e.spiders.SearchSite(ctx, site, kw, mtype, category, page)
	fl.res = res
	fl.err = err
	if err == nil && !res.AuthFailed {
		e.cacheMu.Lock()
		if e.searchCache == nil {
			e.searchCache = make(map[string]siteSearchCacheEntry)
		}
		if len(e.searchCache) >= 512 {
			// 惰性清理过期项，防止无界增长
			cutoff := time.Now()
			for k, v := range e.searchCache {
				if cutoff.After(v.expiresAt) {
					delete(e.searchCache, k)
				}
			}
			if len(e.searchCache) >= 512 {
				for k := range e.searchCache {
					delete(e.searchCache, k)
					if len(e.searchCache) < 384 {
						break
					}
				}
			}
		}
		e.searchCache[cacheKey] = siteSearchCacheEntry{
			res:       res,
			expiresAt: time.Now().Add(120 * time.Second),
		}
		e.cacheMu.Unlock()
	}
	return res, err
}

// SetLogger 注入搜索板块结构化日志记录器（由 L4 装配 ScopeSearch）。
func (e *SearchEngine) SetLogger(l *slog.Logger) {
	if e != nil {
		e.logger = l
	}
}

// HasLogger 返回引擎是否已装配结构化日志记录器（供 L3 SearchChain 避免重复汇总打日志）。
func (e *SearchEngine) HasLogger() bool {
	return e != nil && e.logger != nil
}

type siteSearchOutcome struct {
	siteName       string
	domain         string
	items          []SearchResultItem
	rawCount       int
	mediaFiltered  int
	seasonFiltered int
	l1Rejected     int
	pagesFetched   int
	elapsedMs      int64
	skippedReason  string
	errMsg         string
	authFailed     bool
}

// Search 执行聚合搜索并通过 emit 回调推送标准 SSE 事件流（progress -> append -> replace -> done）。
func (e *SearchEngine) Search(ctx context.Context, req SearchRequest, emit func(SearchSSEEvent)) []SearchResultItem {
	if emit == nil {
		emit = func(SearchSSEEvent) {}
	}
	if req.MaxPagesPerSite <= 0 {
		req.MaxPagesPerSite = 5
	}
	if req.MaxConcurrency <= 0 {
		req.MaxConcurrency = 6
	}
	if req.FlushInterval <= 0 {
		req.FlushInterval = time.Second
	}
	if req.FlushBatchSize <= 0 {
		req.FlushBatchSize = 48
	}

	keywords := dedupeNonEmptyStrings(req.Keywords)
	if len(keywords) == 0 {
		keywords = []string{""}
	}
	if len(req.Sites) == 0 {
		emit(SearchSSEEvent{Event: SSEEventDone, Progress: 100, Total: 0, Text: "没有可用的搜索站点"})
		return nil
	}

	startAt := time.Now()
	var (
		mu             sync.Mutex
		dedupSeen      = make(map[string]struct{})
		allItems       []SearchResultItem
		pendingBuf     []SearchResultItem
		lastFlushAt    = time.Now()
		doneSites      int
		totalSites     = len(req.Sites)
		rawTotal       int
		dupSkipped     int
		l1Rejected     int
		relFiltered    int
		succeededSites int
		failedSites    int
		skippedSites   int
		siteSummaries  []string
	)

	flushLocked := func(force bool) {
		if len(pendingBuf) == 0 {
			return
		}
		if !force && len(pendingBuf) < req.FlushBatchSize && time.Since(lastFlushAt) < req.FlushInterval {
			return
		}
		batch := make([]SearchResultItem, len(pendingBuf))
		copy(batch, pendingBuf)
		pendingBuf = pendingBuf[:0]
		lastFlushAt = time.Now()
		emit(SearchSSEEvent{
			Event: SSEEventAppend,
			Items: batch,
			Total: len(allItems),
		})
	}

	// 初始化所有待搜站点进度快照，保证前端首帧即准确展示 N/M 站与单站命中数
	siteProgress := make([]SearchSiteProgress, 0, len(req.Sites))
	siteProgressIdx := make(map[string]int, len(req.Sites))
	for _, st := range req.Sites {
		if st == nil {
			continue
		}
		dom := strings.ToLower(strings.TrimSpace(st.Def.Domain))
		name := strings.TrimSpace(st.Def.Name)
		if name == "" {
			name = dom
		}
		siteProgressIdx[dom] = len(siteProgress)
		siteProgress = append(siteProgress, SearchSiteProgress{
			SiteName: name,
			Domain:   dom,
			Status:   "pending",
			Count:    0,
		})
	}
	snapshotSites := func() []SearchSiteProgress {
		out := make([]SearchSiteProgress, len(siteProgress))
		copy(out, siteProgress)
		return out
	}

	emit(SearchSSEEvent{
		Event:      SSEEventProgress,
		Progress:   0,
		Text:       "开始多站并发搜索...",
		TotalSites: len(siteProgress),
		Sites:      snapshotSites(),
	})

	// 定时 1s 刷盘协程，保证低速站点也有平滑 SSE 输出
	stopFlush := make(chan struct{})
	var flushWG sync.WaitGroup
	flushWG.Add(1)
	go func() {
		defer flushWG.Done()
		ticker := time.NewTicker(req.FlushInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stopFlush:
				return
			case <-ticker.C:
				mu.Lock()
				flushLocked(true)
				mu.Unlock()
			}
		}
	}()

	// 跨站并发控制信号量
	sem := make(chan struct{}, req.MaxConcurrency)
	var wg sync.WaitGroup

	for _, site := range req.Sites {
		if site == nil {
			continue
		}
		wg.Add(1)
		go func(st *ResolvedSite) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}

			outcome := e.searchSingleSite(ctx, st, keywords, req)

			mu.Lock()
			rawTotal += outcome.rawCount
			relFiltered += outcome.mediaFiltered + outcome.seasonFiltered
			switch {
			case outcome.skippedReason != "":
				skippedSites++
				siteSummaries = append(siteSummaries, fmt.Sprintf("%s(跳过:%s)", outcome.siteName, outcome.skippedReason))
			case outcome.errMsg != "" && outcome.rawCount == 0 && len(outcome.items) == 0:
				failedSites++
				siteSummaries = append(siteSummaries, fmt.Sprintf("%s(失败:%dms)", outcome.siteName, outcome.elapsedMs))
			default:
				succeededSites++
				if outcome.rawCount > 0 || len(outcome.items) > 0 {
					siteSummaries = append(siteSummaries, fmt.Sprintf("%s(%d/%d,%dms)", outcome.siteName, len(outcome.items), outcome.rawCount, outcome.elapsedMs))
				}
			}
			for _, it := range outcome.items {
				k1, k2 := torrentDedupKeys(it.Torrent)
				if k1 != "" {
					if _, dup := dedupSeen[k1]; dup {
						dupSkipped++
						continue
					}
				}
				if k2 != "" {
					if _, dup := dedupSeen[k2]; dup {
						dupSkipped++
						continue
					}
				}
				if k1 != "" {
					dedupSeen[k1] = struct{}{}
				}
				if k2 != "" {
					dedupSeen[k2] = struct{}{}
				}
				if it.Decision != nil && !it.Decision.Passed {
					l1Rejected++
				}
				allItems = append(allItems, it)
				pendingBuf = append(pendingBuf, it)
			}
			flushLocked(false)
			doneSites++
			if idx, ok := siteProgressIdx[strings.ToLower(strings.TrimSpace(st.Def.Domain))]; ok {
				stStatus := "done"
				if outcome.errMsg != "" && outcome.rawCount == 0 && len(outcome.items) == 0 {
					stStatus = "error"
				}
				siteProgress[idx].Status = stStatus
				siteProgress[idx].Count = len(outcome.items)
			}
			pct := int(float64(doneSites) / float64(totalSites) * 95.0)
			emit(SearchSSEEvent{
				Event:      SSEEventProgress,
				Progress:   pct,
				Site:       st.Def.Domain,
				Text:       st.Def.Name + " 搜索完成",
				Total:      len(allItems),
				TotalSites: len(siteProgress),
				Sites:      snapshotSites(),
			})
			mu.Unlock()
		}(site)
	}

	wg.Wait()
	close(stopFlush)
	flushWG.Wait()

	mu.Lock()
	flushLocked(true)
	finalItems := make([]SearchResultItem, len(allItems))
	copy(finalItems, allItems)
	mu.Unlock()

	// 单站无关键词浏览时保留站点首页原始最新顺序；常规搜索按 L1-L3 EncodedPriority 降序、做种数降序、站点优先级升序重排
	if !req.PreserveOrder {
		sort.SliceStable(finalItems, func(i, j int) bool {
			pi := priorityOfItem(finalItems[i])
			pj := priorityOfItem(finalItems[j])
			if pi != pj {
				return pi > pj
			}
			if finalItems[i].Torrent.Seeders != finalItems[j].Torrent.Seeders {
				return finalItems[i].Torrent.Seeders > finalItems[j].Torrent.Seeders
			}
			return finalItems[i].Torrent.SiteOrder < finalItems[j].Torrent.SiteOrder
		})
	}

	emit(SearchSSEEvent{
		Event:    SSEEventReplace,
		Progress: 99,
		Items:    finalItems,
		Total:    len(finalItems),
	})
	emit(SearchSSEEvent{
		Event:    SSEEventDone,
		Progress: 100,
		Total:    len(finalItems),
		Text:     "搜索完成",
	})

	if e.logger != nil {
		elapsedMs := time.Since(startAt).Milliseconds()
		passedCount := len(finalItems) - l1Rejected
		if passedCount < 0 {
			passedCount = 0
		}
		sort.Strings(siteSummaries)
		kwText := strings.Join(keywords, ", ")
		msg := fmt.Sprintf("多站聚合搜索完成：保留 %d 条（通过过滤 %d / 原始 %d / 规则淘汰 %d / 重复跳过 %d，成功 %d/%d 站）",
			len(finalItems), passedCount, rawTotal, l1Rejected+relFiltered, dupSkipped, succeededSites, totalSites)
		attrs := []any{
			"keywords", kwText,
			"count", len(finalItems),
			"passed", passedCount,
			"raw_count", rawTotal,
			"l1_filtered", l1Rejected,
			"rel_filtered", relFiltered,
			"dup_skipped", dupSkipped,
			"site_count", totalSites,
			"succeeded", succeededSites,
			"failed", failedSites,
			"skipped", skippedSites,
			"span_ms", elapsedMs,
		}
		if len(siteSummaries) > 0 {
			attrs = append(attrs, "site_details", siteSummaries)
		}
		if failedSites > 0 && len(finalItems) == 0 {
			e.logger.WarnContext(ctx, msg, attrs...)
		} else {
			e.logger.InfoContext(ctx, msg, attrs...)
		}
	}
	return finalItems
}

// searchSingleSite 对单个站点严格执行：熔断检查 → 流控检查 → 多关键词命中早停 → 单站顺序翻页早停。
func (e *SearchEngine) searchSingleSite(ctx context.Context, site *ResolvedSite, keywords []string, req SearchRequest) siteSearchOutcome {
	siteStart := time.Now()
	siteName := site.Def.Name
	if siteName == "" {
		siteName = site.Def.Domain
	}
	out := siteSearchOutcome{
		siteName: siteName,
		domain:   site.Def.Domain,
	}
	if e.sentinel != nil {
		if open, _ := e.sentinel.IsCircuitOpen(site.Def.Domain, true); open {
			out.skippedReason = "circuit_open"
			out.elapsedMs = time.Since(siteStart).Milliseconds()
			if e.logger != nil {
				e.logger.DebugContext(ctx, fmt.Sprintf("站点[%s]处于熔断冷却期，跳过搜索", siteName),
					"site", siteName, "domain", site.Def.Domain, "reason", "circuit_open")
			}
			return out
		}
		if limited, limReason := e.sentinel.CheckRateLimit(site.Def.Domain, site.Runtime.LimitInterval, site.Runtime.LimitCount, site.Runtime.LimitSeconds); limited {
			e.sentinel.ReleaseHalfOpen(site.Def.Domain)
			out.skippedReason = "rate_limited"
			out.elapsedMs = time.Since(siteStart).Milliseconds()
			if e.logger != nil {
				e.logger.DebugContext(ctx, fmt.Sprintf("站点[%s]触发流控跳过搜索", siteName),
					"site", siteName, "domain", site.Def.Domain, "reason", limReason)
			}
			return out
		}
	}

	var collected []SearchResultItem
	anySuccess := false

kwLoop:
	for _, kw := range keywords {
		if ctx.Err() != nil {
			break
		}
		// 英文站点跳过纯中文关键字，防止无意义请求
		if site.Def.Language == "en" && containsHan(kw) {
			continue
		}

		qualifiedHitsForKeyword := 0
		for page := 0; page < req.MaxPagesPerSite; page++ {
			if ctx.Err() != nil {
				break kwLoop
			}
			res, err := e.cachedSearchSite(ctx, site, kw, req.MediaType, req.Category, page)
			if err != nil {
				out.errMsg = err.Error()
				out.authFailed = res.AuthFailed
				reason := classifySiteSearchError(err, res.AuthFailed)
				if e.sentinel != nil {
					e.sentinel.RecordFailure(ctx, site.Def.Domain, err.Error(), res.AuthFailed)
				}
				if e.logger != nil {
					e.logger.WarnContext(ctx, fmt.Sprintf("站点[%s]搜索异常：%s", siteName, reason),
						"site", siteName,
						"domain", site.Def.Domain,
						"keyword", kw,
						"page", page,
						"reason", reason,
						"auth_failed", res.AuthFailed,
						"span_ms", time.Since(siteStart).Milliseconds(),
						"error", err.Error(),
					)
				}
				// 遇到限流(429)/认证失效/风控挑战/超时连接故障，立即中止当前站全部剩余关键词（彻底杜绝 429 续轰雪崩）
				if res.AuthFailed || reason == "rate_limited" || reason == "challenge_blocked" || reason == "auth_failed" || reason == "circuit_open" {
					break kwLoop
				}
				break // 其他单关键词错误停止翻页
			}
			anySuccess = true
			out.pagesFetched++
			out.rawCount += len(res.Torrents)

			for _, tor := range res.Torrents {
				// 影视搜索时先过滤纯音频/有声读物/原声大碟/电子书等非视频资源（含视频特征绝不误杀）
				if (req.ExpectedMedia != nil || req.MediaType == domain.MediaTypeMovie || req.MediaType == domain.MediaTypeTV) &&
					IsNonVideoTorrent(tor.Title, tor.Description, tor.SiteDomain, tor.Category) {
					out.mediaFiltered++
					continue
				}
				item := e.evaluateItem(ctx, tor, req)
				if req.ExpectedMedia != nil && !matchesExpectedMedia(item.Torrent, item.Parsed, req.ExpectedMedia) {
					out.mediaFiltered++
					continue
				}
				// 指定了剧集目标季时，直接过滤明确属于其他季的种子（如订 S02 时丢弃 S01 / S09）
				if req.RequireSeason != nil && *req.RequireSeason > 0 && item.Parsed != nil && item.Parsed.BeginSeason != nil && *item.Parsed.BeginSeason > 0 {
					startS := *item.Parsed.BeginSeason
					endS := startS
					if item.Parsed.EndSeason != nil && *item.Parsed.EndSeason >= startS {
						endS = *item.Parsed.EndSeason
					}
					if *req.RequireSeason < startS || *req.RequireSeason > endS {
						out.seasonFiltered++
						continue
					}
				}
				if item.Decision != nil && !item.Decision.Passed {
					out.l1Rejected++
				}
				collected = append(collected, item)
				if isQualifiedHit(item, req) {
					qualifiedHitsForKeyword++
				}
			}

			// 单站顺序翻页早停：当前页返回数低于页容量，说明已无下一页
			pageSize := res.PageSize
			if pageSize <= 0 {
				pageSize = 100
			}
			if len(res.Torrents) < pageSize {
				break
			}
		}

		// 多关键词早停：在确认有通过过滤 + 季集 + 身份消歧命中后即停止尝试后续别名关键词
		if qualifiedHitsForKeyword > 0 {
			break
		}
	}

	if anySuccess && e.sentinel != nil {
		e.sentinel.RecordSuccess(site.Def.Domain)
	}
	out.items = collected
	out.elapsedMs = time.Since(siteStart).Milliseconds()
	if e.logger != nil && anySuccess {
		e.logger.DebugContext(ctx, fmt.Sprintf("站点[%s]搜索明细：原始 %d / 保留 %d", siteName, out.rawCount, len(collected)),
			"site", siteName,
			"domain", site.Def.Domain,
			"raw_count", out.rawCount,
			"count", len(collected),
			"l1_filtered", out.l1Rejected,
			"rel_filtered", out.mediaFiltered+out.seasonFiltered,
			"pages", out.pagesFetched,
			"span_ms", out.elapsedMs,
		)
	}
	return out
}

func classifySiteSearchError(err error, authFailed bool) string {
	if authFailed {
		return "auth_failed"
	}
	if err == nil {
		return ""
	}
	low := strings.ToLower(err.Error())
	switch {
	case strings.Contains(low, "timeout") || strings.Contains(low, "deadline exceeded"):
		return "timeout"
	case strings.Contains(low, "cloudflare") || strings.Contains(low, "403") || strings.Contains(low, "challenge"):
		return "waf_or_cf"
	case strings.Contains(low, "429") || strings.Contains(low, "rate"):
		return "rate_limited"
	default:
		return "request_error"
	}
}

func (e *SearchEngine) evaluateItem(ctx context.Context, tor domain.TorrentInfo, req SearchRequest) SearchResultItem {
	item := SearchResultItem{
		Torrent: tor,
		Media:   req.ExpectedMedia,
	}
	if req.Recognizer != nil {
		if labelRec, ok := req.Recognizer.(interface {
			ParseWithLabels(context.Context, string, string, []string) (*domain.ParsedMedia, error)
		}); ok && len(tor.Labels) > 0 {
			if parsed, err := labelRec.ParseWithLabels(ctx, tor.Title, tor.Description, tor.Labels); err == nil {
				item.Parsed = parsed
			}
		} else if parsed, err := req.Recognizer.Parse(ctx, tor.Title, tor.Description, nil, false); err == nil {
			item.Parsed = parsed
		}
	}
	if req.Filter != nil && !req.DisableFilter {
		mediaCat := strings.TrimSpace(req.MediaCategory)
		if mediaCat == "" && req.ExpectedMedia != nil {
			mediaCat = strings.TrimSpace(req.ExpectedMedia.Category)
		}
		if mediaCat == "" {
			mediaCat = strings.TrimSpace(req.Category)
		}
		if ma, ok := req.Filter.(domain.MediaAwareTorrentFilter); ok {
			if dec, err := ma.EvaluateForMedia(ctx, req.FilterProfileName, domain.FilterMediaContext{
				MediaType:        req.MediaType,
				Category:         mediaCat,
				OrderedRuleNames: req.FilterProfileNames,
				Scene:            "search",
			}, item.Parsed, &tor); err == nil {
				item.Decision = dec
			}
		} else if dec, err := req.Filter.Evaluate(ctx, req.FilterProfileName, item.Parsed, &tor); err == nil {
			item.Decision = dec
		}
	}
	return item
}

// matchesExpectedMedia 在按媒体（mediaid）精准搜站点资源时执行相关性过滤（对齐原版 Neo TorrentHelper.match_torrent），
// 严格拦截非视频资源、电影/剧集跨类型混入、电影异年与缺年份误配、续集编号双向吞并及无关副标题撞词。
func matchesExpectedMedia(tor domain.TorrentInfo, parsed *domain.ParsedMedia, media *domain.MediaInfo) bool {
	if media == nil {
		return true
	}
	// 0. 保守拦截纯音频/有声读物/原声大碟/电子书等非影视资源（含任意视频特征绝不误杀）
	if IsNonVideoTorrent(tor.Title, tor.Description, tor.SiteDomain, tor.Category) {
		return false
	}
	// 1. 强外部 ID 匹配（IMDb 精确匹配；TMDB 电影/剧集 ID 空间相互独立，不可跨类型命中）
	if media.IMDBID != "" && tor.IMDBID != "" {
		if strings.EqualFold(strings.TrimSpace(media.IMDBID), strings.TrimSpace(tor.IMDBID)) {
			return true
		}
		return false
	}
	if media.TMDBID > 0 && parsed != nil && parsed.ExplicitTMDBID != nil && *parsed.ExplicitTMDBID > 0 {
		if *parsed.ExplicitTMDBID != media.TMDBID {
			return false
		}
		if (parsed.Type == domain.MediaTypeMovie || parsed.Type == domain.MediaTypeTV) &&
			(media.Type == domain.MediaTypeMovie || media.Type == domain.MediaTypeTV) &&
			parsed.Type != media.Type {
			return false
		}
		return true
	}

	// 2. 媒体类型硬互斥（完全对齐原版 Neo match_torrent）：
	//    电影搜索绝不允许 S01/E19/全18集/TVRip/剧集分类 混入；剧集搜索拦截明确标注为剧场版/电影的种子。
	if media.Type == domain.MediaTypeMovie {
		if IsSeriesTorrentForMovie(tor, parsed) {
			return false
		}
	} else if media.Type == domain.MediaTypeTV && parsed != nil && parsed.Type == domain.MediaTypeMovie {
		return false
	}

	// 3. 电影年份严格校验（对齐原版 Neo match_torrent: ±1 年容差，无年份不放行，彻底拦截 2012 老片/未上映新片误撞）
	if media.Type == domain.MediaTypeMovie {
		if wantYear, okW := parseYear4Int(media.Year); okW {
			gotYear, okG := extractMovieCandidateYear(tor, parsed)
			if !okG {
				return false
			}
			diff := wantYear - gotYear
			if diff < 0 {
				diff = -diff
			}
			if diff > 1 {
				return false
			}
		}
	}

	candidates := collectNormalizedMediaNames(media)
	if len(candidates) == 0 {
		return true
	}

	isNamePairMatch := func(got, want string) bool {
		return IsMediaNameMatch(got, want, media.Type)
	}

	// 4. 剧集按媒体搜索（未通过 IMDb/TMDB 显式命中）时的衍生剧 Spin-off 与年份护栏：
	//    1) 拦截衍生剧 Spin-off 混入正传（如 Solitary Gourmet Spin-off II 2023 混入 孤独的美食家 2012）；
	//    2) 首季（无明确 S02+ 续季号）年份差 >= 2 直接拦截（如 Shogun 2024 vs 1980）；
	//    3) 首季年份差 == 1 时，若种子有独立英文主标题且与目标所有英文/原名候选均不匹配、且主标题不含目标中文名，拦截异版撞车（如美版 3 Body Problem 2024 vs 国产 三体 2023），同时放行跨年完结同剧。
	if media.Type == domain.MediaTypeTV && parsed != nil {
		if isTorrentSpinoffMismatch(tor, parsed, media) {
			return false
		}
		wantYear, okW := parseYear4Int(media.Year)
		gotYear, okG := parseYear4Int(parsed.Year)
		isNotSequelSeason := parsed.BeginSeason == nil || *parsed.BeginSeason <= 1
		if okW && okG && isNotSequelSeason {
			diff := wantYear - gotYear
			if diff < 0 {
				diff = -diff
			}
			if diff >= 2 {
				return false
			}
			if diff == 1 {
				gotEN := normalizeMatchText(parsed.ENName)
				if len([]rune(gotEN)) >= 2 {
					enMatched := false
					for _, want := range candidates {
						if isNamePairMatch(gotEN, want) {
							enMatched = true
							break
						}
					}
					if !enMatched && !titleContainsTargetCNName(tor.Title, media) {
						return false
					}
				}
			}
		}
	}

	hasParsedTitle := false
	if parsed != nil {
		parsedNames := []string{
			normalizeMatchText(parsed.Title),
			normalizeMatchText(parsed.CNName),
			normalizeMatchText(parsed.ENName),
			normalizeMatchText(parsed.SubtitleCNName),
		}
		for _, pn := range parsedNames {
			if len([]rune(pn)) < 2 {
				continue
			}
			hasParsedTitle = true
			for _, want := range candidates {
				if isNamePairMatch(pn, want) {
					return true
				}
			}
		}
	}

	// 检查副标题头部片名别名段（按 `/` 拆分的别名，严格截断于 `|` / `：` / `第X期` 剧情简介之前；
	// 严格禁止纯 ASCII 短词 <=5 字母如 Hope / Up / Her 仅凭副标题单词撞中）
	for _, alias := range extractSubtitleTitleAliases(tor.Description) {
		for _, want := range candidates {
			if isShortASCIIOnly(want) {
				continue
			}
			if isNamePairMatch(alias, want) {
				return true
			}
		}
	}

	// 仅当词法引擎未能解析出任何独立片名时，才在主标题中回退精确/非续集冲突前缀匹配（绝不对整段副标题做宽泛 Contains）
	if !hasParsedTitle {
		titleNorm := normalizeMatchText(tor.Title)
		for _, want := range candidates {
			if len([]rune(want)) >= 2 && isNamePairMatch(titleNorm, want) {
				return true
			}
		}
	}
	return false
}

var reMovieTitleYear4 = regexp.MustCompile(`(?:^|[^0-9])(19\d{2}|20\d{2})(?:$|[^0-9])`)

// extractMovieCandidateYear 提取电影候选种子的 4 位年份（优先 parsed.Year，回退主标题合法 4 位年份，兼容手工构造或未填 Year 的解析结果）。
func extractMovieCandidateYear(tor domain.TorrentInfo, parsed *domain.ParsedMedia) (int, bool) {
	if parsed != nil {
		if y, ok := parseYear4Int(parsed.Year); ok {
			return y, true
		}
	}
	matches := reMovieTitleYear4.FindAllStringSubmatch(tor.Title, -1)
	for i := len(matches) - 1; i >= 0; i-- {
		raw := matches[i][1]
		// 排除 1080 / 2160 分辨率以及紧贴 p/i/x 的技术参数
		if raw == "1080" || raw == "2160" {
			continue
		}
		if y, ok := parseYear4Int(raw); ok && y >= 1900 && y <= 2099 {
			return y, true
		}
	}
	return 0, false
}

func isShortASCIIOnly(norm string) bool {
	if len(norm) == 0 || len(norm) > 5 {
		return false
	}
	for i := 0; i < len(norm); i++ {
		if norm[i] > 0x7F {
			return false
		}
	}
	return true
}

// extractNormSequelInfo 从已归一化的紧凑片名提取主干与末尾续集数字（如 "复仇者联盟5" -> ("复仇者联盟", 5)）。
func extractNormSequelInfo(norm string) (string, int) {
	rs := []rune(norm)
	if len(rs) < 3 {
		return norm, 0
	}
	last := rs[len(rs)-1]
	if last >= '2' && last <= '9' {
		prev := rs[len(rs)-2]
		if prev < '0' || prev > '9' {
			base := string(rs[:len(rs)-1])
			if len([]rune(base)) >= 2 {
				return base, int(last - '0')
			}
		}
	}
	return norm, 0
}

// IsMediaNameMatch 在归一化片名层执行续集安全、类型感知的标题匹配（导出供 SubscribeChain RSS/搜索共享同口径）。
// 核心铁律：
// 1. 绝不允许电影或带续集编号的作品通过 HasPrefix 双向吞并续集号（如 复仇者联盟5 <-> 复仇者联盟、沙丘2 <-> 沙丘）；
// 2. 电影要求完全精确相等（或仅差 "电影版"/"剧场版" 缀词且无续集号冲突）；
// 3. 剧集仅允许 got 在 want 后跟明确季号后缀（第X季 / S0X / Season X / Part X / 无续集冲突的单季数字）。
func IsMediaNameMatch(got, want string, mediaType domain.MediaType) bool {
	if got == "" || want == "" {
		return false
	}
	if got == want {
		return true
	}
	// 严格阻断同主干续集编号冲突（如 复仇者联盟5 vs 复仇者联盟、沙丘2 vs 沙丘、蜘蛛侠4 vs 蜘蛛侠）
	gotBase, gotSeq := extractNormSequelInfo(got)
	wantBase, wantSeq := extractNormSequelInfo(want)
	if gotBase == wantBase && gotSeq != wantSeq {
		// 仅当目标是电视剧且无续集号（如 "信号"），候选带单季号 "信号2" 时允许（剧集第2季常见写法）
		if mediaType == domain.MediaTypeTV && wantSeq == 0 && gotSeq >= 2 {
			return true
		}
		return false
	}
	if mediaType == domain.MediaTypeMovie {
		// 电影禁止模糊前缀截断或跨续集匹配；仅放行尾部 "电影版"/"剧场版" 修饰差异
		for _, suffix := range []string{"电影版", "剧场版", "themovie", "movie"} {
			if strings.TrimSuffix(got, suffix) == want || strings.TrimSuffix(want, suffix) == got {
				return true
			}
		}
		return false
	}
	// 电视剧：允许 got 在 want 后附带明确季集后缀（如 "信号第二季" / "信号s02" / "信号season2"）
	if strings.HasPrefix(got, want) {
		suffix := got[len(want):]
		if isReasonableTVTitleSuffix(suffix, wantSeq > 0) {
			return true
		}
	}
	// 电视剧反向前缀：仅当 want 是超长带副标题片名（如 "关于我转生变成史莱姆这档事红莲之绊"）且删去的尾部不是纯数字/续集号时才允许
	if strings.HasPrefix(want, got) {
		dropped := want[len(got):]
		if !isSequelOrDigitOnlySuffix(dropped) {
			gotLen := len([]rune(got))
			wantLen := len([]rune(want))
			if gotLen >= 5 && gotLen*10 >= wantLen*6 {
				return true
			}
		}
	}
	return false
}

func isSequelOrDigitOnlySuffix(s string) bool {
	if s == "" {
		return false
	}
	if s == "ii" || s == "iii" || s == "iv" || s == "v" || s == "vi" ||
		strings.HasPrefix(s, "part") || strings.HasPrefix(s, "第") {
		return true
	}
	for _, r := range s {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

func isReasonableTVTitleSuffix(suffix string, wantHasTrailingNum bool) bool {
	if suffix == "" {
		return true
	}
	if strings.HasPrefix(suffix, "第") || strings.HasPrefix(suffix, "season") || strings.HasPrefix(suffix, "part") {
		return true
	}
	if len(suffix) >= 2 && suffix[0] == 's' && suffix[1] >= '0' && suffix[1] <= '9' {
		return true
	}
	if wantHasTrailingNum {
		return false
	}
	allDigits := true
	for _, r := range suffix {
		if r < '0' || r > '9' {
			allDigits = false
			break
		}
	}
	return allDigits
}

func containsSpinoffTag(s string) bool {
	low := strings.ToLower(s)
	return strings.Contains(low, "spin-off") || strings.Contains(low, "spinoff")
}

func isTorrentSpinoffMismatch(tor domain.TorrentInfo, parsed *domain.ParsedMedia, media *domain.MediaInfo) bool {
	torHas := containsSpinoffTag(tor.Title)
	if !torHas && parsed != nil {
		torHas = containsSpinoffTag(parsed.Title) || containsSpinoffTag(parsed.ENName) || containsSpinoffTag(parsed.CNName)
	}
	if !torHas {
		return false
	}
	// 若目标剧名本身包含 spin-off / spinoff 则放行
	if containsSpinoffTag(media.Title) || containsSpinoffTag(media.EnTitle) || containsSpinoffTag(media.OriginalTitle) {
		return false
	}
	if media.Extra != nil {
		if list, ok := media.Extra["names"].([]string); ok {
			for _, n := range list {
				if containsSpinoffTag(n) {
					return false
				}
			}
		} else if listAny, ok := media.Extra["names"].([]any); ok {
			for _, v := range listAny {
				if s, ok := v.(string); ok && containsSpinoffTag(s) {
					return false
				}
			}
		}
	}
	return true
}

func parseYear4Int(raw string) (int, bool) {
	s := strings.TrimSpace(raw)
	if len(s) < 4 {
		return 0, false
	}
	y, err := strconv.Atoi(s[:4])
	if err != nil || y < 1890 || y > 2099 {
		return 0, false
	}
	return y, true
}

func titleContainsTargetCNName(title string, media *domain.MediaInfo) bool {
	titleNorm := normalizeMatchText(title)
	if titleNorm == "" || media == nil {
		return false
	}
	rawNames := []string{media.Title, media.OriginalTitle}
	if media.Extra != nil {
		if list, ok := media.Extra["names"].([]string); ok {
			rawNames = append(rawNames, list...)
		} else if listAny, ok := media.Extra["names"].([]any); ok {
			for _, v := range listAny {
				if s, ok := v.(string); ok {
					rawNames = append(rawNames, s)
				}
			}
		}
	}
	for _, raw := range rawNames {
		if !containsHan(raw) {
			continue
		}
		cn := normalizeMatchText(raw)
		if len([]rune(cn)) >= 2 && strings.Contains(titleNorm, cn) {
			return true
		}
	}
	return false
}

var subtitleLeadingTagPrefixes = []string{
	"官方", "国语", "粤语", "韩语", "日语", "英语", "原声",
	"中字", "简繁", "简中", "繁中", "双语", "内封", "内嵌", "特效",
	"完结", "连载", "全集", "高清", "蓝光", "杜比", "热门", "置顶", "推荐",
}

var subtitleTrailingTags = map[string]struct{}{
	"中字": {}, "简繁": {}, "简中": {}, "繁中": {}, "简日": {}, "繁日": {}, "中英": {}, "中日": {},
	"双语": {}, "双字": {}, "多语": {}, "内封": {}, "内嵌": {}, "外挂": {}, "特效": {}, "字幕": {},
	"国语": {}, "粤语": {}, "韩语": {}, "日语": {}, "英语": {}, "原声": {}, "国粤": {}, "双音轨": {},
	"完结": {}, "连载": {}, "全集": {}, "高清": {}, "蓝光": {}, "杜比": {}, "hdr": {}, "sdr": {},
	"1080p": {}, "2160p": {}, "720p": {}, "4k": {},
}

func stripTrailingSubtitleTags(s string) string {
	fields := strings.Fields(s)
	for len(fields) > 1 {
		last := strings.ToLower(strings.Trim(fields[len(fields)-1], "[]()【】（）.,，"))
		if _, ok := subtitleTrailingTags[last]; ok {
			fields = fields[:len(fields)-1]
			continue
		}
		break
	}
	return strings.Join(fields, " ")
}

// extractSubtitleTitleAliases 从 PT 站副标题头部提取干净的片名别名列表，避开剧情简介/演职员表噪声。
func extractSubtitleTitleAliases(desc string) []string {
	s := strings.TrimSpace(desc)
	if s == "" {
		return nil
	}
	// 去除前导方括号站内标签，例如 "[热门] [官组]"
	for strings.HasPrefix(s, "[") || strings.HasPrefix(s, "【") {
		endIdx := strings.IndexAny(s, "]】")
		if endIdx <= 0 || endIdx > 24 {
			break
		}
		s = strings.TrimSpace(s[endIdx+1:])
	}
	// 截断剧情简介 / 演职员 / 分集标题（|、｜、：、:、主演、导演、正片、第X季、第X期、全X集）
	cutMarkers := []string{"|", "｜", "：", ":", "主演", "导演", "正片", "第", "全"}
	cutPos := len(s)
	for _, mk := range cutMarkers {
		if idx := strings.Index(s, mk); idx > 0 && idx < cutPos {
			cutPos = idx
		}
	}
	head := strings.TrimSpace(s[:cutPos])
	if head == "" {
		return nil
	}
	parts := strings.Split(head, "/")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		p := strings.TrimSpace(part)
		// 去掉括注地区，例如 "解码追凶(港)" -> "解码追凶"
		if idx := strings.IndexAny(p, "(（"); idx > 0 {
			p = strings.TrimSpace(p[:idx])
		}
		n := normalizeMatchText(p)
		if len([]rune(n)) < 2 {
			continue
		}
		out = append(out, n)
		// 对空格分隔的后置语言/状态标签（如 "无日历源剧00 中字"）剥离尾部标签保留干净片名
		if trimmedTail := stripTrailingSubtitleTags(p); trimmedTail != "" && trimmedTail != p {
			if nt := normalizeMatchText(trimmedTail); len([]rune(nt)) >= 2 && nt != n {
				out = append(out, nt)
			}
		}
		// 对首段额外尝试剥离 PT 站紧贴片名的前缀标签（如 "中字完结信号" -> "信号"，"官方国语中字心动的信号" -> "心动的信号"）
		stripped := n
		for {
			changed := false
			for _, prefix := range subtitleLeadingTagPrefixes {
				if strings.HasPrefix(stripped, prefix) && len([]rune(stripped)) > len([]rune(prefix))+1 {
					stripped = strings.TrimPrefix(stripped, prefix)
					changed = true
				}
			}
			if !changed {
				break
			}
		}
		if stripped != n && len([]rune(stripped)) >= 2 {
			out = append(out, stripped)
		}
	}
	return out
}

func collectNormalizedMediaNames(m *domain.MediaInfo) []string {
	rawNames := []string{m.Title, m.EnTitle, m.OriginalTitle}
	if m.Extra != nil {
		if list, ok := m.Extra["names"].([]string); ok {
			rawNames = append(rawNames, list...)
		} else if listAny, ok := m.Extra["names"].([]any); ok {
			for _, v := range listAny {
				if s, ok := v.(string); ok {
					rawNames = append(rawNames, s)
				}
			}
		}
	}
	seen := make(map[string]struct{}, len(rawNames))
	out := make([]string, 0, len(rawNames))
	for _, r := range rawNames {
		n := normalizeMatchText(r)
		if len([]rune(n)) < 2 {
			continue
		}
		if _, dup := seen[n]; dup {
			continue
		}
		seen[n] = struct{}{}
		out = append(out, n)
	}
	return out
}

var searchTradToSimp = map[rune]rune{
	'國': '国', '際': '际', '愛': '爱', '夢': '梦', '龍': '龙', '風': '风', '雲': '云', '語': '语',
	'劍': '剑', '滅': '灭', '進': '进', '擊': '击', '轉': '转', '無': '无', '職': '职', '偵': '侦',
	'傳': '传', '說': '说', '戰': '战', '記': '记', '錄': '录', '東': '东', '電': '电', '視': '视',
	'劇': '剧', '畫': '画', '萬': '万', '與': '与', '為': '为', '這': '这', '個': '个', '會': '会',
	'來': '来', '時': '时', '間': '间', '開': '开', '關': '关', '門': '门', '裡': '里', '裏': '里',
	'過': '过', '還': '还', '對': '对', '從': '从', '後': '后', '發': '发', '現': '现', '實': '实',
	'體': '体', '經': '经', '歷': '历', '點': '点', '號': '号', '雙': '双', '單': '单', '別': '别',
	'蓮': '莲', '殼': '壳', '機': '机', '動': '动', '隊': '队', '俠': '侠', '盜': '盗', '賊': '贼',
	'復': '复', '聯': '联', '詭': '诡', '異': '异', '殺': '杀', '獵': '猎', '獸': '兽', '靈': '灵',
	'聖': '圣', '宮': '宫', '歸': '归', '離': '离', '絕': '绝', '終': '终', '結': '结', '續': '续',
	'話': '话', '場': '场', '紀': '纪', '銀': '银', '鐵': '铁', '鋼': '钢', '紅': '红', '藍': '蓝',
	'綠': '绿', '黃': '黄', '葉': '叶', '櫻': '樱', '鈴': '铃', '氣': '气', '聲': '声', '聽': '听',
	'見': '见', '覺': '觉', '鏡': '镜', '謎': '谜', '惡': '恶', '護': '护', '衛': '卫', '師': '师',
	'長': '长', '學': '学', '園': '园', '團': '团', '樂': '乐', '戲': '戏', '藝': '艺', '術': '术',
	'館': '馆', '樓': '楼', '島': '岛', '灣': '湾', '華': '华', '漢': '汉', '軍': '军', '將': '将',
	'騎': '骑', '槍': '枪', '艦': '舰', '飛': '飞', '車': '车', '網': '网', '數': '数', '寶': '宝',
	'醫': '医', '藥': '药', '運': '运', '願': '愿', '勝': '胜', '驚': '惊', '懸': '悬', '獄': '狱',
	'尋': '寻', '憶': '忆', '戀': '恋', '親': '亲', '兒': '儿', '貓': '猫', '獅': '狮', '鳥': '鸟',
	'魚': '鱼', '蟲': '虫', '馬': '马', '豬': '猪', '樹': '树', '陽': '阳', '霧': '雾', '閃': '闪',
	'獨': '独', '靜': '静', '變': '变', '斷': '断', '創': '创', '權': '权', '義': '义', '書': '书',
	'圖': '图', '遊': '游', '瘋': '疯', '讓': '让', '鍊': '炼', '迴': '回', '鏈': '链', '諜': '谍',
	'飯': '饭', '膽': '胆', '黨': '党', '頭': '头', '蒼': '苍', '爾': '尔', '魯': '鲁', '獻': '献',
	'滾': '滚', '敗': '败', '奧': '奥', '滿': '满', '鬧': '闹', '節': '节', '隱': '隐', '騷': '骚',
	'輻': '辐', '紙': '纸', '魷': '鱿',
}

func normalizeMatchText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if simp, ok := searchTradToSimp[r]; ok {
			r = simp
		}
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') ||
			(r >= 0x4E00 && r <= 0x9FFF) || // CJK
			(r >= 0x3040 && r <= 0x30FF) || // Hiragana/Katakana
			(r >= 0xAC00 && r <= 0xD7AF) { // Hangul
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isQualifiedHit(item SearchResultItem, req SearchRequest) bool {
	if item.Decision != nil && !item.Decision.Passed {
		return false
	}
	// 身份消歧校验（若指定了 IMDb/TMDB 且种子声明了不同 ID 则不算命中）
	if req.ExpectedIMDBID != "" && item.Torrent.IMDBID != "" && !strings.EqualFold(req.ExpectedIMDBID, item.Torrent.IMDBID) {
		return false
	}
	if item.Parsed != nil {
		if req.ExpectedTMDBID > 0 && item.Parsed.ExplicitTMDBID != nil && *item.Parsed.ExplicitTMDBID != req.ExpectedTMDBID {
			return false
		}
		if req.RequireSeason != nil && item.Parsed.BeginSeason != nil && *item.Parsed.BeginSeason != *req.RequireSeason {
			return false
		}
		if req.RequireEpisode != nil {
			if !parsedContainsEpisode(item.Parsed, *req.RequireEpisode) {
				return false
			}
		}
	}
	return true
}

func parsedContainsEpisode(p *domain.ParsedMedia, ep int) bool {
	if len(p.EpisodeList) > 0 {
		for _, e := range p.EpisodeList {
			if e == ep {
				return true
			}
		}
		return false
	}
	if p.BeginEpisode != nil {
		end := *p.BeginEpisode
		if p.EndEpisode != nil && *p.EndEpisode >= end {
			end = *p.EndEpisode
		}
		return ep >= *p.BeginEpisode && ep <= end
	}
	// 整季包（无明确单集范围）视为覆盖目标集
	return p.BeginSeason != nil
}

func torrentDedupKeys(t domain.TorrentInfo) (string, string) {
	var k1, k2 string
	if h := strings.ToLower(strings.TrimSpace(t.InfoHash)); h != "" {
		k1 = "hash:" + h
	}
	loc := firstNonEmpty(t.Enclosure, t.PageURL, strings.ToLower(strings.TrimSpace(t.Title)))
	if loc != "" {
		k2 = "site:" + strings.ToLower(t.SiteDomain) + "|" + loc
	}
	return k1, k2
}

func priorityOfItem(it SearchResultItem) int {
	if it.Decision == nil {
		return 0
	}
	if !it.Decision.Passed {
		return -1
	}
	return it.Decision.EncodedPriority
}

func dedupeNonEmptyStrings(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, s := range in {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			continue
		}
		low := strings.ToLower(trimmed)
		if _, dup := seen[low]; dup {
			continue
		}
		seen[low] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

func containsHan(s string) bool {
	for _, r := range s {
		if r >= 0x4E00 && r <= 0x9FFF {
			return true
		}
	}
	return false
}
