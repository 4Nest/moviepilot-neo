package metadata

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// AggregatorConfig 配置多源元数据并发刮削与多榜单聚合器。
type AggregatorConfig struct {
	TMDB     *TMDBClient
	TVDB     *TVDBClient
	Douban   *DoubanClient
	Bangumi  *BangumiClient
	AniList  *AniListClient
	Priority []string     // 默认 ["tmdb", "douban", "tvdb", "bangumi", "anilist"]
	Logger   *slog.Logger `json:"-"`
}

// Aggregator 统一编排 TMDB / 豆瓣 / TVDB / Bangumi / AniList 多源并发刮削与发现/推荐榜单聚合。
type Aggregator struct {
	tmdb        *TMDBClient
	tvdb        *TVDBClient
	douban      *DoubanClient
	bangumi     *BangumiClient
	anilist     *AniListClient
	priority    []string
	recogCache  *recognizeCache
	detailCache *ttlLRUCache[*ScrapeResult]
	scrapeSF    *singleflightGroup[*ScrapeResult]
	logger      *slog.Logger
}

// NewAggregator 创建元数据多源聚合器。
func NewAggregator(cfg AggregatorConfig) *Aggregator {
	prio := cfg.Priority
	if len(prio) == 0 {
		prio = []string{SourceTMDB, SourceDouban, SourceTVDB, SourceBangumi, SourceAniList}
	}
	return &Aggregator{
		tmdb:        cfg.TMDB,
		tvdb:        cfg.TVDB,
		douban:      cfg.Douban,
		bangumi:     cfg.Bangumi,
		anilist:     cfg.AniList,
		priority:    prio,
		recogCache:  newRecognizeCache(),
		detailCache: newTTLLRUCache[*ScrapeResult](tmdbDetailCacheMax),
		scrapeSF:    newSingleflightGroup[*ScrapeResult](),
		logger:      cfg.Logger,
	}
}

// SetLogger 注入元数据板块结构化日志记录器（由 L4 装配 ScopeMetadata；INFO 仅留 metadata 板块，WARN/ERROR 镜像进 all）。
func (a *Aggregator) SetLogger(l *slog.Logger) {
	if a != nil {
		a.logger = l
	}
}

// Scrape 执行多源并发刮削：外部 ID 互查 -> 各源并发抓取 -> 按优先级合并 domain.MediaInfo 与单集播出日历。
func (a *Aggregator) Scrape(ctx context.Context, query ScrapeQuery) (*ScrapeResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	q := query
	isRecognizeCache := q.RecognizeMode && !q.IncludeCalendar
	recogKey := buildRecognizeCacheKey(q)
	detailKey := buildDetailScrapeCacheKey(q)

	// 1. 识别映射缓存（24h 正缓存 / 30m 负缓存）与详情/日历缓存（6h 详情 / 3h 季日历），支持 ForceRefresh 旁路
	if !q.ForceRefresh {
		if isRecognizeCache && a.recogCache != nil {
			if cached, hit := a.recogCache.get(recogKey); hit {
				if cached == nil {
					return nil, errors.New("缓存命中：未匹配到对应影视条目")
				}
				return cached, nil
			}
		} else if !isRecognizeCache && a.detailCache != nil {
			if cached, hit := a.detailCache.get(detailKey); hit && cached != nil {
				return cloneScrapeResult(cached), nil
			}
		}
	}

	execScrape := func(callCtx context.Context) (*ScrapeResult, error) {
		return a.scrapeUncached(callCtx, q, isRecognizeCache, recogKey, detailKey)
	}

	var (
		res *ScrapeResult
		err error
	)
	if !q.ForceRefresh && a.scrapeSF != nil {
		sfKey := "detail:" + detailKey
		if isRecognizeCache {
			sfKey = "recog:" + recogKey
		}
		res, err = a.scrapeSF.Do(ctx, sfKey, execScrape)
	} else {
		res, err = execScrape(ctx)
	}
	if err != nil {
		return nil, err
	}
	return cloneScrapeResult(res), nil
}

func shouldWriteRecognizeNegCache(hasTMDB bool, q ScrapeQuery, errs map[string]string, ctx context.Context) bool {
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	hasExplicitNonTMDBID := strings.TrimSpace(q.DoubanID) != "" || q.BangumiID > 0 || q.AniListID > 0 || strings.TrimSpace(q.TVDBID) != ""
	if hasExplicitNonTMDBID {
		for _, msg := range errs {
			if isTransientMetadataErrMsg(msg) {
				return false
			}
		}
		return len(errs) == 0
	}
	// 主源 TMDB 已配置时，只要 TMDB 本身未出现网络超时/429/5xx 等故障（正常返回空结果），
	// 即使辅助兜底源（如豆瓣风控 403/5xx/超时）失败，也应写入负缓存防止未收录标题被重复狂轰。
	if hasTMDB {
		for _, key := range []string{"tmdb_search", "tmdb_find_imdb", "tmdb_find_tvdb"} {
			if strings.TrimSpace(errs[key]) != "" {
				return false
			}
		}
		if tmdbErr := strings.TrimSpace(errs[SourceTMDB]); tmdbErr != "" && isTransientMetadataErrMsg(tmdbErr) {
			return false
		}
		return true
	}
	for _, msg := range errs {
		if isTransientMetadataErrMsg(msg) {
			return false
		}
	}
	return true
}

func (a *Aggregator) scrapeUncached(
	ctx context.Context,
	q ScrapeQuery,
	isRecognizeCache bool,
	recogKey string,
	detailKey string,
) (*ScrapeResult, error) {
	startAt := time.Now()
	isLite := q.RecognizeMode || q.Lightweight
	wantTMDBCalendar := q.IncludeCalendar || !q.RecognizeMode

	errs := make(map[string]string)
	var errMu sync.Mutex
	recordErr := func(src string, err error) {
		if err == nil {
			return
		}
		errMu.Lock()
		errs[src] = err.Error()
		errMu.Unlock()
	}

	// 阶段 1：若缺少 TMDBID 但提供了 IMDBID / TVDBID，先利用 TMDB /find 完成外部 ID 互查
	if a.tmdb != nil && a.tmdb.IsConfigured() && q.TMDBID <= 0 {
		if strings.TrimSpace(q.IMDBID) != "" {
			if found, err := a.tmdb.FindByExternalID(ctx, q.IMDBID, "imdb_id"); err == nil && found != nil && found.TMDBID > 0 {
				q.TMDBID = found.TMDBID
				if q.MediaType == "" || q.MediaType == domain.MediaTypeUnknown {
					q.MediaType = found.Type
				}
			} else if err != nil {
				recordErr("tmdb_find_imdb", err)
			}
		}
		if q.TMDBID <= 0 && strings.TrimSpace(q.TVDBID) != "" {
			if found, err := a.tmdb.FindByExternalID(ctx, q.TVDBID, "tvdb_id"); err == nil && found != nil && found.TMDBID > 0 {
				q.TMDBID = found.TMDBID
				if q.MediaType == "" || q.MediaType == domain.MediaTypeUnknown {
					q.MediaType = found.Type
				}
			} else if err != nil {
				recordErr("tmdb_find_tvdb", err)
			}
		}
	}

	// 若显式给了 TMDBID 但 MediaType 未知，并行试探 movie + tv 择优（采用轻量模式避免拉取全量演职员/推荐/日历）
	probedTMDB := false
	if a.tmdb != nil && a.tmdb.IsConfigured() && q.TMDBID > 0 && (q.MediaType == "" || q.MediaType == domain.MediaTypeUnknown) {
		var mvRes, tvRes *TMDBDetailResult
		var probeWG sync.WaitGroup
		probeWG.Add(2)
		go func() {
			defer probeWG.Done()
			if r, err := a.tmdb.getDetailWithOptions(ctx, domain.MediaTypeMovie, q.TMDBID, 0, "", true, false, q.ForceRefresh); err == nil {
				mvRes = r
			}
		}()
		go func() {
			defer probeWG.Done()
			if r, err := a.tmdb.getDetailWithOptions(ctx, domain.MediaTypeTV, q.TMDBID, q.Season, q.EpisodeGroup, true, false, q.ForceRefresh); err == nil {
				tvRes = r
			}
		}()
		probeWG.Wait()
		probedTMDB = mvRes != nil || tvRes != nil
		switch {
		case mvRes != nil && tvRes == nil:
			q.MediaType = domain.MediaTypeMovie
		case tvRes != nil && mvRes == nil:
			q.MediaType = domain.MediaTypeTV
		case mvRes != nil && tvRes != nil:
			// 均存在时用年份/季号消歧
			if q.Season > 0 || (q.Year != "" && tvRes.Media.Year == extractYearStr(q.Year) && mvRes.Media.Year != extractYearStr(q.Year)) {
				q.MediaType = domain.MediaTypeTV
			} else {
				q.MediaType = domain.MediaTypeMovie
			}
		}
	}

	// 若未指定 ID 但有片名，使用多级智能识别匹配引擎（优先主源 TMDB，避免盲目三源并发拼盘污染！）
	if q.TMDBID <= 0 && strings.TrimSpace(q.DoubanID) == "" && strings.TrimSpace(q.TVDBID) == "" && q.BangumiID <= 0 && q.AniListID <= 0 {
		kw := firstNonEmpty(q.CNName, q.SubtitleCNName, q.Title, q.ENName, q.OriginalTitle)
		if kw == "" {
			return nil, errors.New("刮削查询至少需要提供 ID 或片名")
		}
		bangumiBridgeKW := ""
		if a.tmdb != nil && a.tmdb.IsConfigured() {
			best, bgmKW, err := a.resolveBestTMDBCandidateWithMeta(ctx, q)
			bangumiBridgeKW = bgmKW
			if err != nil {
				recordErr("tmdb_search", err)
			}
			if best != nil && best.TMDBID > 0 {
				q.TMDBID = best.TMDBID
				if q.MediaType == "" || q.MediaType == domain.MediaTypeUnknown || best.Type != domain.MediaTypeUnknown {
					q.MediaType = best.Type
				}
			}
		}
		// 仅当 TMDB 未命中或未配置时，才降级尝试 Douban / Bangumi 兜底（彻底杜绝欧美片被塞入无关 BangumiID 及豆瓣 5 路风暴）
		if q.TMDBID <= 0 && ctx.Err() == nil {
			var fallbackWG sync.WaitGroup
			var idMu sync.Mutex
			if a.douban != nil {
				fallbackWG.Add(1)
				go func() {
					defer fallbackWG.Done()
					items, err := a.douban.Search(ctx, kw, 5)
					if err != nil {
						recordErr("douban_search", err)
						return
					}
					if best := pickBestMatch(items, kw, q.Year); best != nil {
						idMu.Lock()
						q.DoubanID = best.DoubanID
						idMu.Unlock()
					}
				}()
			}
			alreadySearchedBGM := bangumiBridgeKW != "" && strings.EqualFold(strings.TrimSpace(kw), strings.TrimSpace(bangumiBridgeKW))
			if a.bangumi != nil && !alreadySearchedBGM && (!q.RecognizeMode || containsCJK(kw) || q.MediaType != domain.MediaTypeMovie) {
				fallbackWG.Add(1)
				go func() {
					defer fallbackWG.Done()
					items, err := a.bangumi.SearchSubjects(ctx, kw, []int{2}, 5, 0)
					if err != nil {
						recordErr("bangumi_search", err)
						return
					}
					if best := pickBestMatch(items, kw, q.Year); best != nil {
						idMu.Lock()
						q.BangumiID = best.BangumiID
						idMu.Unlock()
					}
				}()
			}
			fallbackWG.Wait()
		}
	}

	// 阶段 2：各来源并发拉取详情与单集播出日历
	bySource := make(map[string]*domain.MediaInfo)
	calendars := make(map[string][]EpisodeAirInfo)
	var tmdbCalPartialErr bool
	var dataMu sync.Mutex
	var fetchWG sync.WaitGroup

	if a.tmdb != nil && a.tmdb.IsConfigured() && q.TMDBID > 0 {
		fetchWG.Add(1)
		go func() {
			defer fetchWG.Done()
			season := q.Season
			if season <= 0 && q.IncludeCalendar && q.MediaType == domain.MediaTypeTV {
				season = 1
			}
			phase2Force := q.ForceRefresh && (!probedTMDB || !isLite)
			res, err := a.tmdb.getDetailWithOptions(ctx, q.MediaType, q.TMDBID, season, q.EpisodeGroup, isLite, wantTMDBCalendar, phase2Force)
			if err != nil {
				recordErr(SourceTMDB, err)
				return
			}
			m := res.Media
			calFailed := res.PartialErrors["season_calendar"] != "" || res.PartialErrors["episode_group_detail"] != ""
			dataMu.Lock()
			bySource[SourceTMDB] = &m
			if len(res.Calendar) > 0 {
				calendars[SourceTMDB] = res.Calendar
			}
			if calFailed {
				tmdbCalPartialErr = true
			}
			dataMu.Unlock()
		}()
	}

	if a.douban != nil && strings.TrimSpace(q.DoubanID) != "" {
		fetchWG.Add(1)
		go func() {
			defer fetchWG.Done()
			info, err := a.douban.GetSubject(ctx, q.DoubanID)
			if err != nil {
				recordErr(SourceDouban, err)
				return
			}
			dataMu.Lock()
			bySource[SourceDouban] = info
			dataMu.Unlock()
		}()
	}

	if a.tvdb != nil && a.tvdb.IsConfigured() && strings.TrimSpace(q.TVDBID) != "" {
		fetchWG.Add(1)
		go func() {
			defer fetchWG.Done()
			info, err := a.tvdb.GetSeriesExtended(ctx, q.TVDBID)
			if err != nil {
				recordErr(SourceTVDB, err)
				return
			}
			var cal []EpisodeAirInfo
			if q.IncludeCalendar || q.Season > 0 {
				if c, cerr := a.tvdb.GetSeriesEpisodesCalendar(ctx, q.TVDBID, "default", 0); cerr == nil {
					cal = c
				} else {
					recordErr("tvdb_calendar", cerr)
				}
			}
			dataMu.Lock()
			bySource[SourceTVDB] = info
			if len(cal) > 0 {
				calendars[SourceTVDB] = cal
			}
			dataMu.Unlock()
		}()
	}

	if a.bangumi != nil && q.BangumiID > 0 {
		fetchWG.Add(1)
		go func() {
			defer fetchWG.Done()
			info, err := a.bangumi.GetSubject(ctx, q.BangumiID)
			if err != nil {
				recordErr(SourceBangumi, err)
				return
			}
			var cal []EpisodeAirInfo
			if q.IncludeCalendar || q.Season > 0 {
				if c, cerr := a.bangumi.GetEpisodesCalendar(ctx, q.BangumiID, 0, 100, 0); cerr == nil {
					cal = c
				} else {
					recordErr("bangumi_calendar", cerr)
				}
			}
			dataMu.Lock()
			bySource[SourceBangumi] = info
			if len(cal) > 0 {
				calendars[SourceBangumi] = cal
			}
			dataMu.Unlock()
		}()
	}

	if a.anilist != nil && q.AniListID > 0 {
		fetchWG.Add(1)
		go func() {
			defer fetchWG.Done()
			info, cal, err := a.anilist.GetMedia(ctx, q.AniListID)
			if err != nil {
				recordErr(SourceAniList, err)
				return
			}
			dataMu.Lock()
			bySource[SourceAniList] = info
			if len(cal) > 0 {
				calendars[SourceAniList] = cal
			}
			dataMu.Unlock()
		}()
	}
	fetchWG.Wait()

	// 若豆瓣/Bangumi/AniList 详情尚未命中 TMDB，触发反向互查补全海报/背景/译名与季集信息
	if bySource[SourceTMDB] == nil && a.tmdb != nil && a.tmdb.IsConfigured() {
		var discoveredIMDb, discoveredTVDB string
		var primary *domain.MediaInfo
		for _, srcName := range []string{SourceDouban, SourceBangumi, SourceAniList, SourceTVDB} {
			if info := bySource[srcName]; info != nil {
				if primary == nil {
					primary = info
				}
				if info.IMDBID != "" && discoveredIMDb == "" {
					discoveredIMDb = info.IMDBID
				}
				if info.TVDBID != "" && discoveredTVDB == "" {
					discoveredTVDB = info.TVDBID
				}
			}
		}
		var found *DiscoverItem
		if discoveredIMDb != "" {
			found, _ = a.tmdb.FindByExternalID(ctx, discoveredIMDb, "imdb_id")
		} else if discoveredTVDB != "" {
			found, _ = a.tmdb.FindByExternalID(ctx, discoveredTVDB, "tvdb_id")
		}
		// 豆瓣 Rexxar 常缺 imdb 字段：回退按中文片名 + 原名 + 年份 + 类型做高置信度 TMDB 消歧联动
		if found == nil && primary != nil && (primary.Title != "" || primary.OriginalTitle != "" || primary.EnTitle != "") {
			linkQ := ScrapeQuery{
				Title:         primary.Title,
				CNName:        primary.Title,
				ENName:        primary.EnTitle,
				OriginalTitle: primary.OriginalTitle,
				Year:          primary.Year,
				MediaType:     primary.Type,
				RecognizeMode: q.RecognizeMode,
				ForceRefresh:  q.ForceRefresh,
			}
			if linkQ.MediaType == "" || linkQ.MediaType == domain.MediaTypeUnknown {
				linkQ.MediaType = q.MediaType
			}
			if cand, cerr := a.resolveBestTMDBCandidate(ctx, linkQ); cerr == nil && cand != nil && cand.TMDBID > 0 {
				// 校验年份差防止同名不同年代老片误配
				wantY, _ := strconv.Atoi(extractYearStr(primary.Year))
				candY, _ := strconv.Atoi(extractYearStr(cand.Year))
				yearDiff := wantY - candY
				if yearDiff < 0 {
					yearDiff = -yearDiff
				}
				if wantY == 0 || candY == 0 || yearDiff <= 2 {
					found = cand
				}
			}
		}
		if found != nil && found.TMDBID > 0 {
			season := q.Season
			if season <= 0 && q.IncludeCalendar && found.Type == domain.MediaTypeTV {
				season = 1
			}
			if res, err := a.tmdb.getDetailWithOptions(ctx, found.Type, found.TMDBID, season, q.EpisodeGroup, isLite, wantTMDBCalendar, q.ForceRefresh); err == nil {
				m := res.Media
				bySource[SourceTMDB] = &m
				if len(res.Calendar) > 0 {
					calendars[SourceTMDB] = res.Calendar
				}
				if res.PartialErrors["season_calendar"] != "" || res.PartialErrors["episode_group_detail"] != "" {
					tmdbCalPartialErr = true
				}
			}
		}
	}

	if len(bySource) == 0 {
		// 仅当主源未遇瞬时故障且上下文未取消时写入 30m 负缓存（辅助源风控不影响主源空结果负缓存）
		if isRecognizeCache && a.recogCache != nil && shouldWriteRecognizeNegCache(a.tmdb != nil && a.tmdb.IsConfigured(), q, errs, ctx) {
			a.recogCache.set(recogKey, nil, recognizeNegCacheTTL)
		}
		if a.logger != nil {
			label := firstNonEmpty(q.CNName, q.Title, q.ENName, q.OriginalTitle, q.DoubanID, q.IMDBID)
			a.logger.WarnContext(ctx, fmt.Sprintf("元数据多源识别失败：%s", label),
				"title", label,
				"year", q.Year,
				"tmdb_id", q.TMDBID,
				"failed", len(errs),
				"reason", classifyMetadataErrors(errs),
				"span_ms", time.Since(startAt).Milliseconds(),
				"error", summarizeMetadataErrors(errs),
			)
		}
		return nil, fmt.Errorf("所有元数据来源均未返回结果: %v", errs)
	}

	// 阶段 3：按优先级合并 domain.MediaInfo 与集播出日历
	merged := &domain.MediaInfo{
		Extra: make(map[string]any),
	}
	var usedSources []string

	for _, src := range a.priority {
		info, ok := bySource[src]
		if !ok || info == nil {
			continue
		}
		usedSources = append(usedSources, src)
		mergeMediaInfo(merged, info)
	}
	// 兜底合并未在 priority 中的来源
	for src, info := range bySource {
		already := false
		for _, u := range usedSources {
			if u == src {
				already = true
				break
			}
		}
		if !already && info != nil {
			usedSources = append(usedSources, src)
			mergeMediaInfo(merged, info)
		}
	}
	if len(usedSources) > 0 {
		merged.Source = usedSources[0]
	}
	if isLite {
		pruneHeavyMediaExtra(merged.Extra)
	}

	mergedCalendar := mergeEpisodeCalendars(calendars, a.priority, q.Season)
	result := &ScrapeResult{
		Media:       merged,
		Calendar:    mergedCalendar,
		Seasons:     groupCalendarBySeason(mergedCalendar),
		SourcesUsed: usedSources,
	}
	if len(errs) > 0 {
		result.Errors = errs
	}
	if isRecognizeCache && a.recogCache != nil {
		a.recogCache.set(recogKey, result, recognizePosCacheTTL)
	} else if !isRecognizeCache && a.detailCache != nil && len(errs) == 0 && !tmdbCalPartialErr {
		ttl := tmdbDetailCacheTTL
		if q.IncludeCalendar {
			ttl = tmdbCalendarCacheTTL
		}
		a.detailCache.set(detailKey, cloneScrapeResult(result), ttl)
	}
	if a.logger != nil {
		elapsedMs := time.Since(startAt).Milliseconds()
		srcText := strings.Join(usedSources, ",")
		if len(errs) > 0 {
			a.logger.WarnContext(ctx, fmt.Sprintf("元数据刮削部分来源异常已降级合并：%s（采用 %s）", merged.Title, srcText),
				"title", merged.Title,
				"tmdb_id", merged.TMDBID,
				"sources", srcText,
				"failed", len(errs),
				"reason", classifyMetadataErrors(errs),
				"span_ms", elapsedMs,
				"error", summarizeMetadataErrors(errs),
			)
		} else {
			// INFO 仅留 metadata 板块，绝不刷屏全局摘要 all
			a.logger.InfoContext(ctx, fmt.Sprintf("元数据刮削完成：%s（%s）", merged.Title, srcText),
				"title", merged.Title,
				"tmdb_id", merged.TMDBID,
				"sources", srcText,
				"span_ms", elapsedMs,
			)
		}
	}
	return result, nil
}

func mergeMediaInfo(dst, src *domain.MediaInfo) {
	if dst.Type == "" || dst.Type == domain.MediaTypeUnknown {
		dst.Type = src.Type
	}
	// 优先保留包含中文的译名
	if dst.Title == "" || (!containsCJK(dst.Title) && containsCJK(src.Title)) {
		dst.Title = src.Title
	}
	if dst.EnTitle == "" {
		dst.EnTitle = src.EnTitle
	}
	if dst.OriginalTitle == "" {
		dst.OriginalTitle = src.OriginalTitle
	}
	if dst.OriginalLanguage == "" {
		dst.OriginalLanguage = src.OriginalLanguage
	}
	if dst.Year == "" {
		dst.Year = src.Year
	}
	if dst.TMDBID == 0 && src.TMDBID > 0 {
		dst.TMDBID = src.TMDBID
	}
	if dst.IMDBID == "" && src.IMDBID != "" {
		dst.IMDBID = src.IMDBID
	}
	if dst.TVDBID == "" && src.TVDBID != "" {
		dst.TVDBID = src.TVDBID
	}
	if dst.DoubanID == "" && src.DoubanID != "" {
		dst.DoubanID = src.DoubanID
	}
	if dst.BangumiID == 0 && src.BangumiID > 0 {
		dst.BangumiID = src.BangumiID
	}
	if dst.Overview == "" || (!containsCJK(dst.Overview) && containsCJK(src.Overview)) {
		dst.Overview = src.Overview
	}
	if dst.PosterPath == "" {
		dst.PosterPath = src.PosterPath
	}
	if dst.BackdropPath == "" {
		dst.BackdropPath = src.BackdropPath
	}
	if dst.VoteAverage == 0 && src.VoteAverage > 0 {
		dst.VoteAverage = src.VoteAverage
	}
	if dst.VoteCount == 0 && src.VoteCount > 0 {
		dst.VoteCount = src.VoteCount
	}
	if len(dst.GenreIDs) == 0 && len(src.GenreIDs) > 0 {
		dst.GenreIDs = append([]int(nil), src.GenreIDs...)
	}
	if len(dst.OriginCountry) == 0 && len(src.OriginCountry) > 0 {
		dst.OriginCountry = append([]string(nil), src.OriginCountry...)
	}
	if dst.Season == nil && src.Season != nil {
		s := *src.Season
		dst.Season = &s
	}
	if dst.NumberOfSeasons == 0 && src.NumberOfSeasons > 0 {
		dst.NumberOfSeasons = src.NumberOfSeasons
	}
	if dst.NumberOfEpisodes == 0 && src.NumberOfEpisodes > 0 {
		dst.NumberOfEpisodes = src.NumberOfEpisodes
	}
	if len(dst.Seasons) == 0 && len(src.Seasons) > 0 {
		dst.Seasons = src.Seasons
	}
	if dst.EpisodeGroup == "" && src.EpisodeGroup != "" {
		dst.EpisodeGroup = src.EpisodeGroup
	}
	if len(src.Genres) > 0 {
		dst.Genres = dedupeStrings(append(dst.Genres, src.Genres...))
	}
	if dst.ReleaseDate == "" {
		dst.ReleaseDate = src.ReleaseDate
	}
	if dst.Runtime == 0 && src.Runtime > 0 {
		dst.Runtime = src.Runtime
	}
	for k, v := range src.Extra {
		existing, exists := dst.Extra[k]
		if !exists || isEmptyExtraValue(existing) {
			dst.Extra[k] = v
		}
	}
}

func isEmptyExtraValue(v any) bool {
	if v == nil {
		return true
	}
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x) == ""
	case []string:
		return len(x) == 0
	case []any:
		return len(x) == 0
	case []map[string]any:
		return len(x) == 0
	case []TMDBActor:
		return len(x) == 0
	case []DiscoverItem:
		return len(x) == 0
	}
	return false
}

func mergeEpisodeCalendars(calendars map[string][]EpisodeAirInfo, priority []string, seasonFilter int) []EpisodeAirInfo {
	type epKey struct {
		season  int
		episode int
	}
	byKey := make(map[epKey]EpisodeAirInfo)
	order := append([]string{}, priority...)
	for k := range calendars {
		found := false
		for _, p := range order {
			if p == k {
				found = true
				break
			}
		}
		if !found {
			order = append(order, k)
		}
	}

	for _, src := range order {
		for _, ep := range calendars[src] {
			if seasonFilter > 0 && ep.Season != seasonFilter {
				continue
			}
			key := epKey{season: ep.Season, episode: ep.Episode}
			cur, exists := byKey[key]
			if !exists {
				byKey[key] = ep
				continue
			}
			if cur.AirDate == "" && ep.AirDate != "" {
				cur.AirDate = ep.AirDate
			}
			if cur.Name == "" || (!containsCJK(cur.Name) && containsCJK(ep.Name)) {
				cur.Name = ep.Name
			}
			if cur.Overview == "" && ep.Overview != "" {
				cur.Overview = ep.Overview
			}
			if cur.Runtime == 0 && ep.Runtime > 0 {
				cur.Runtime = ep.Runtime
			}
			if cur.StillPath == "" && ep.StillPath != "" {
				cur.StillPath = ep.StillPath
			}
			byKey[key] = cur
		}
	}

	out := make([]EpisodeAirInfo, 0, len(byKey))
	for _, ep := range byKey {
		out = append(out, ep)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Season != out[j].Season {
			return out[i].Season < out[j].Season
		}
		return out[i].Episode < out[j].Episode
	})
	return out
}

func groupCalendarBySeason(eps []EpisodeAirInfo) []SeasonAirCalendar {
	if len(eps) == 0 {
		return nil
	}
	bySeason := make(map[int][]EpisodeAirInfo)
	for _, ep := range eps {
		bySeason[ep.Season] = append(bySeason[ep.Season], ep)
	}
	seasons := make([]int, 0, len(bySeason))
	for s := range bySeason {
		seasons = append(seasons, s)
	}
	sort.Ints(seasons)
	out := make([]SeasonAirCalendar, 0, len(seasons))
	for _, s := range seasons {
		list := bySeason[s]
		airDate := ""
		if len(list) > 0 {
			airDate = list[0].AirDate
		}
		out = append(out, SeasonAirCalendar{
			Season:       s,
			AirDate:      airDate,
			EpisodeCount: len(list),
			Episodes:     list,
		})
	}
	return out
}

// Discover 面向 /discover 路由提供多源并发榜单发现聚合（任一来源失败自动降级不影响其他源）。
func (a *Aggregator) Discover(ctx context.Context, req DiscoverRequest) ([]DiscoverItem, error) {
	return a.aggregateLists(ctx, req, false)
}

// Recommend 面向 /recommend 路由提供多榜单推荐流聚合（融合 TMDB Trending、豆瓣热映/热门、Bangumi 每日放送、AniList 热门季番）。
func (a *Aggregator) Recommend(ctx context.Context, req DiscoverRequest) ([]DiscoverItem, error) {
	return a.aggregateLists(ctx, req, true)
}

func (a *Aggregator) aggregateLists(ctx context.Context, req DiscoverRequest, isRecommend bool) ([]DiscoverItem, error) {
	sources := req.Sources
	if len(sources) == 0 {
		sources = []string{SourceTMDB, SourceDouban, SourceBangumi, SourceAniList}
	}
	page := req.Page
	if page <= 0 {
		page = 1
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 20
	}
	mt := req.MediaType
	if mt == "" {
		mt = domain.MediaTypeUnknown
	}

	resultsBySource := make([][]DiscoverItem, len(sources))
	errCount := 0
	var mu sync.Mutex
	var lastErr error
	var wg sync.WaitGroup

	for idx, rawSrc := range sources {
		src := strings.ToLower(strings.TrimSpace(rawSrc))
		wg.Add(1)
		go func(i int, source string) {
			defer wg.Done()
			var items []DiscoverItem
			var err error

			switch source {
			case SourceTMDB:
				if a.tmdb == nil || !a.tmdb.IsConfigured() {
					return
				}
				switch strings.ToLower(strings.TrimSpace(req.Category)) {
				case "trending":
					items, err = a.tmdb.Trending(ctx, mt, "week", page)
				case "top_rated":
					target := mt
					if target == domain.MediaTypeUnknown {
						target = domain.MediaTypeMovie
					}
					items, err = a.tmdb.TopRated(ctx, target, page)
				case "popular":
					target := mt
					if target == domain.MediaTypeUnknown {
						target = domain.MediaTypeMovie
					}
					items, err = a.tmdb.Popular(ctx, target, page)
				default:
					if isRecommend {
						items, err = a.tmdb.Trending(ctx, mt, "week", page)
					} else {
						target := mt
						if target == domain.MediaTypeUnknown {
							target = domain.MediaTypeMovie
						}
						params := map[string]string{"page": strconv.Itoa(page)}
						if req.Year > 0 {
							if target == domain.MediaTypeMovie {
								params["primary_release_year"] = strconv.Itoa(req.Year)
							} else {
								params["first_air_date_year"] = strconv.Itoa(req.Year)
							}
						}
						if req.DateGte != "" {
							if target == domain.MediaTypeMovie {
								params["primary_release_date.gte"] = req.DateGte
							} else {
								params["first_air_date.gte"] = req.DateGte
							}
						}
						if req.DateLte != "" {
							if target == domain.MediaTypeMovie {
								params["primary_release_date.lte"] = req.DateLte
							} else {
								params["first_air_date.lte"] = req.DateLte
							}
						}
						if req.SortBy != "" {
							sortVal := req.SortBy
							// 剧集自动将电影专属排序字段 primary_release_date 映射为 first_air_date
							if target == domain.MediaTypeTV && strings.HasPrefix(sortVal, "primary_release_date.") {
								sortVal = strings.Replace(sortVal, "primary_release_date.", "first_air_date.", 1)
							}
							params["sort_by"] = sortVal
						}
						if req.Genre != "" {
							params["with_genres"] = req.Genre
						}
						if req.Networks != "" {
							params["with_networks"] = req.Networks
						}
						if req.Language != "" {
							params["with_original_language"] = req.Language
						}
						if req.VoteAvgGte != "" {
							params["vote_average.gte"] = req.VoteAvgGte
						}
						if req.VoteCountGte != "" {
							params["vote_count.gte"] = req.VoteCountGte
						}
						items, err = a.tmdb.Discover(ctx, target, params)
					}
				}

			case SourceDouban:
				if a.douban == nil {
					return
				}
				chart := strings.ToLower(strings.TrimSpace(req.Category))
				if chart == "latest" || chart == "discover" || (!isRecommend && (chart == "" || chart == "popular" || req.Tags != "" || req.SortBy != "")) {
					sortVal := strings.TrimSpace(req.SortBy)
					if sortVal == "" && chart == "latest" {
						// 对齐老版 RecommendChain.douban_movies / douban_tvs 默认按最新上映/首播时间排序
						sortVal = "R"
					}
					items, err = a.douban.Discover(ctx, mt, sortVal, req.Tags, (page-1)*limit, limit)
				} else {
					switch chart {
					case "":
						if mt == domain.MediaTypeTV {
							chart = "tv_hot"
						} else {
							chart = "movie_showing"
						}
					case "top_rated":
						chart = "movie_top250"
					case "popular":
						if mt == domain.MediaTypeTV {
							chart = "tv_hot"
						} else {
							chart = "movie_hot"
						}
					}
					items, err = a.douban.GetChart(ctx, chart, (page-1)*limit, limit)
				}

			case SourceBangumi:
				if a.bangumi == nil {
					return
				}
				days, derr := a.bangumi.GetDailyCalendar(ctx)
				err = derr
				if derr == nil {
					for _, d := range days {
						items = append(items, d.Items...)
					}
				}

			case SourceAniList:
				if a.anilist == nil {
					return
				}
				sortBy := req.SortBy
				if sortBy == "" && isRecommend {
					sortBy = "TRENDING_DESC"
				}
				items, err = a.anilist.GetSeasonChart(ctx, req.AnimeSeason, req.Year, sortBy, page, limit)
			}

			mu.Lock()
			if err != nil {
				errCount++
				lastErr = err
			} else {
				resultsBySource[i] = items
			}
			mu.Unlock()
			if err != nil && a.logger != nil {
				a.logger.WarnContext(ctx, fmt.Sprintf("元数据榜单源[%s]拉取失败，已降级跳过", source),
					"site", source,
					"category", req.Category,
					"reason", classifyMetadataError(err),
					"error", err.Error(),
				)
			}
		}(idx, src)
	}
	wg.Wait()

	// 交错合并多源结果并按 (ID / 标题+年份) 去重
	seen := make(map[string]struct{})
	var merged []DiscoverItem
	maxLen := 0
	for _, list := range resultsBySource {
		if len(list) > maxLen {
			maxLen = len(list)
		}
	}
	for pos := 0; pos < maxLen; pos++ {
		for _, list := range resultsBySource {
			if pos >= len(list) {
				continue
			}
			it := list[pos]
			if mt != domain.MediaTypeUnknown && it.Type != domain.MediaTypeUnknown && it.Type != mt {
				continue
			}
			dedupeKey := discoverDedupeKey(it)
			if _, dup := seen[dedupeKey]; dup {
				continue
			}
			seen[dedupeKey] = struct{}{}
			merged = append(merged, it)
			if len(merged) >= limit {
				return merged, nil
			}
		}
	}
	if len(merged) == 0 && lastErr != nil && errCount > 0 {
		return nil, lastErr
	}
	return merged, nil
}

func discoverDedupeKey(it DiscoverItem) string {
	if it.TMDBID > 0 {
		return fmt.Sprintf("tmdb:%s:%d", it.Type, it.TMDBID)
	}
	if it.DoubanID != "" {
		return "douban:" + it.DoubanID
	}
	if it.BangumiID > 0 {
		return fmt.Sprintf("bgm:%d", it.BangumiID)
	}
	if it.AniListID > 0 {
		return fmt.Sprintf("anilist:%d", it.AniListID)
	}
	return strings.ToLower(strings.TrimSpace(it.Title)) + "|" + it.Year
}

func classifyMetadataError(err error) string {
	if err == nil {
		return ""
	}
	low := strings.ToLower(err.Error())
	switch {
	case strings.Contains(low, "429") || strings.Contains(low, "rate") || strings.Contains(low, "too many"):
		return "rate_limited"
	case strings.Contains(low, "timeout") || strings.Contains(low, "deadline"):
		return "timeout"
	case strings.Contains(low, "401") || strings.Contains(low, "403"):
		return "auth_or_blocked"
	default:
		return "source_error"
	}
}

func classifyMetadataErrors(errs map[string]string) string {
	if len(errs) == 0 {
		return "not_found"
	}
	for _, msg := range errs {
		low := strings.ToLower(msg)
		if strings.Contains(low, "429") || strings.Contains(low, "rate") || strings.Contains(low, "too many") {
			return "rate_limited"
		}
		if strings.Contains(low, "timeout") || strings.Contains(low, "deadline") {
			return "timeout"
		}
	}
	return "degraded_or_failed"
}

func summarizeMetadataErrors(errs map[string]string) string {
	if len(errs) == 0 {
		return "no_match"
	}
	keys := make([]string, 0, len(errs))
	for k := range errs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+": "+errs[k])
	}
	return strings.Join(parts, "; ")
}

func pickBestMatch(items []DiscoverItem, keyword, year string) *DiscoverItem {
	if len(items) == 0 {
		return nil
	}
	wantKey := normTitleKey(keyword)
	if wantKey == "" {
		return nil
	}
	wantYear, _ := strconv.Atoi(extractYearStr(year))
	var best *DiscoverItem
	bestScore := -1e9
	bestTitleScore := 0.0
	for _, it := range items {
		sc, ts := scoreDiscoverCandidate(it, []string{wantKey}, nil, wantYear, domain.MediaTypeUnknown, 0, 0)
		if best == nil || sc > bestScore {
			cp := it
			best = &cp
			bestScore = sc
			bestTitleScore = ts
		}
	}
	if best == nil || bestTitleScore < 5 {
		return nil
	}
	return best
}

// SearchBySource 按指定元数据来源（themoviedb / douban / bangumi / anilist）执行影视词条搜索，
// 供旧版复刻的顶栏媒体搜索与 /browse/media/search 多源切页使用。
func (a *Aggregator) SearchBySource(ctx context.Context, source, keyword string, mtype domain.MediaType, page int) ([]domain.MediaInfo, error) {
	kw := strings.TrimSpace(keyword)
	if kw == "" {
		return []domain.MediaInfo{}, nil
	}
	if page <= 0 {
		page = 1
	}
	var (
		items []DiscoverItem
		err   error
	)
	switch strings.ToLower(strings.TrimSpace(source)) {
	case "douban":
		if a.douban != nil {
			items, err = a.douban.Search(ctx, kw, 20)
		}
	case "bangumi":
		if a.bangumi != nil {
			items, err = a.bangumi.SearchSubjects(ctx, kw, nil, 20, (page-1)*20)
		}
	case "anilist":
		if a.anilist != nil {
			items, err = a.anilist.SearchAnime(ctx, kw, page, 20)
		}
	default:
		if a.tmdb != nil && a.tmdb.IsConfigured() {
			items, err = a.tmdb.Search(ctx, kw, mtype, "", page)
		} else if a.douban != nil {
			items, err = a.douban.Search(ctx, kw, 20)
		}
	}
	if err != nil {
		return nil, err
	}
	out := make([]domain.MediaInfo, 0, len(items))
	for _, it := range items {
		mi := it.ToMediaInfo()
		if mtype != "" && mtype != domain.MediaTypeUnknown && mi.Type != "" && mi.Type != domain.MediaTypeUnknown && mi.Type != mtype {
			continue
		}
		out = append(out, mi)
	}
	return out, nil
}

// GetPersonDetail 获取指定人物的档案详情（优先 TMDB）。
func (a *Aggregator) GetPersonDetail(ctx context.Context, personID int) (*TMDBPersonDetail, error) {
	if a.tmdb == nil || !a.tmdb.IsConfigured() {
		return nil, errors.New("TMDB 未配置")
	}
	return a.tmdb.GetPersonDetail(ctx, personID)
}

// GetPersonCredits 获取指定人物的参演/执导作品列表（优先 TMDB）。
func (a *Aggregator) GetPersonCredits(ctx context.Context, personID int) ([]DiscoverItem, error) {
	if a.tmdb == nil || !a.tmdb.IsConfigured() {
		return nil, errors.New("TMDB 未配置")
	}
	return a.tmdb.GetPersonCredits(ctx, personID)
}

// GetMediaCredits 获取影视条目的结构化演职员列表。
func (a *Aggregator) GetMediaCredits(ctx context.Context, mediaType domain.MediaType, tmdbID int) ([]TMDBActor, error) {
	if a.tmdb == nil || !a.tmdb.IsConfigured() {
		return nil, errors.New("TMDB 未配置")
	}
	return a.tmdb.GetCredits(ctx, mediaType, tmdbID)
}

// GetMediaRecommend 获取影视条目的相关推荐列表。
func (a *Aggregator) GetMediaRecommend(ctx context.Context, mediaType domain.MediaType, tmdbID int, page int) ([]DiscoverItem, error) {
	if a.tmdb == nil || !a.tmdb.IsConfigured() {
		return nil, errors.New("TMDB 未配置")
	}
	return a.tmdb.GetRecommendations(ctx, mediaType, tmdbID, page)
}

// GetMediaSimilar 获取影视条目的相似作品列表。
func (a *Aggregator) GetMediaSimilar(ctx context.Context, mediaType domain.MediaType, tmdbID int, page int) ([]DiscoverItem, error) {
	if a.tmdb == nil || !a.tmdb.IsConfigured() {
		return nil, errors.New("TMDB 未配置")
	}
	return a.tmdb.GetSimilar(ctx, mediaType, tmdbID, page)
}

// SearchPersons 检索 TMDB 人物列表。
func (a *Aggregator) SearchPersons(ctx context.Context, keyword string, page int) ([]TMDBPersonDetail, error) {
	if a.tmdb == nil || !a.tmdb.IsConfigured() {
		return []TMDBPersonDetail{}, nil
	}
	return a.tmdb.SearchPersons(ctx, keyword, page)
}

// SearchCollections 检索 TMDB 电影合集列表。
func (a *Aggregator) SearchCollections(ctx context.Context, keyword string, page int) ([]DiscoverItem, error) {
	if a.tmdb == nil || !a.tmdb.IsConfigured() {
		return []DiscoverItem{}, nil
	}
	return a.tmdb.SearchCollections(ctx, keyword, page)
}

