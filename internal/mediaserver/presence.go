package mediaserver

import (
	"context"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// GetSeriesSeasonEpisodes 实时查询 Emby/Jellyfin 指定剧集已入库的全部季与集号（自动跳过 Virtual 缺失占位集）。
func (c *EmbyJellyfinClient) GetSeriesSeasonEpisodes(ctx context.Context, seriesID string) (map[int][]int, error) {
	safeID, err := SanitizeItemID(seriesID)
	if err != nil {
		return nil, err
	}
	uid, err := c.ensureUserID(ctx)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("UserId", uid)
	q.Set("IsMissing", "false")
	q.Set("IsVirtualUnaired", "false")
	q.Set("Fields", "Path")

	var resp struct {
		Items []struct {
			ParentIndexNumber *int   `json:"ParentIndexNumber"`
			IndexNumber       *int   `json:"IndexNumber"`
			IndexNumberEnd    *int   `json:"IndexNumberEnd"`
			LocationType      string `json:"LocationType"`
			Path              string `json:"Path"`
		} `json:"Items"`
	}
	if _, err := c.doJSON(ctx, http.MethodGet, "/Shows/"+safeID+"/Episodes", q, nil, &resp); err != nil {
		return nil, err
	}

	seasonSets := make(map[int]map[int]struct{})
	for _, ep := range resp.Items {
		if strings.EqualFold(strings.TrimSpace(ep.LocationType), "Virtual") {
			continue
		}
		if ep.IndexNumber == nil || *ep.IndexNumber <= 0 {
			continue
		}
		season := 1
		if ep.ParentIndexNumber != nil && *ep.ParentIndexNumber >= 0 {
			season = *ep.ParentIndexNumber
		}
		startEp := *ep.IndexNumber
		endEp := startEp
		if ep.IndexNumberEnd != nil && *ep.IndexNumberEnd >= startEp && *ep.IndexNumberEnd-startEp <= 50 {
			endEp = *ep.IndexNumberEnd
		}
		set := seasonSets[season]
		if set == nil {
			set = make(map[int]struct{})
			seasonSets[season] = set
		}
		for e := startEp; e <= endEp; e++ {
			set[e] = struct{}{}
		}
	}

	out := make(map[int][]int, len(seasonSets))
	for s, set := range seasonSets {
		list := make([]int, 0, len(set))
		for e := range set {
			list = append(list, e)
		}
		sort.Ints(list)
		out[s] = list
	}
	return out, nil
}

// FindMediaPresence 按 TMDBID / IMDbID（无外部 ID 时回退精确标题+年份）实时探测 Emby/Jellyfin 媒体库存在状态。
func (c *EmbyJellyfinClient) FindMediaPresence(
	ctx context.Context,
	mtype domain.MediaType,
	tmdbID int,
	imdbID string,
	title string,
	year string,
) (MediaPresence, error) {
	uid, err := c.ensureUserID(ctx)
	if err != nil {
		return MediaPresence{}, err
	}
	includeType := "Movie"
	if mtype == domain.MediaTypeTV {
		includeType = "Series"
	}

	queryItems := func(providerFilter, searchTerm string) ([]MediaItem, error) {
		q := url.Values{}
		q.Set("Recursive", "true")
		q.Set("IncludeItemTypes", includeType)
		q.Set("Fields", "ProviderIds,OriginalTitle,ProductionYear,Path,ParentId")
		q.Set("Limit", "20")
		if providerFilter != "" {
			q.Set("AnyProviderIdEquals", providerFilter)
		}
		if searchTerm != "" {
			q.Set("SearchTerm", searchTerm)
		}
		var resp struct {
			Items []struct {
				ID             string            `json:"Id"`
				ParentID       string            `json:"ParentId"`
				Type           string            `json:"Type"`
				Name           string            `json:"Name"`
				OriginalTitle  string            `json:"OriginalTitle"`
				ProductionYear int               `json:"ProductionYear"`
				Path           string            `json:"Path"`
				ProviderIds    map[string]string `json:"ProviderIds"`
			} `json:"Items"`
		}
		if _, derr := c.doJSON(ctx, http.MethodGet, "/Users/"+uid+"/Items", q, nil, &resp); derr != nil {
			return nil, derr
		}
		items := make([]MediaItem, 0, len(resp.Items))
		for _, it := range resp.Items {
			tid, _ := strconv.Atoi(strings.TrimSpace(it.ProviderIds["Tmdb"]))
			if tid == 0 {
				tid, _ = strconv.Atoi(strings.TrimSpace(it.ProviderIds["tmdb"]))
			}
			iid := strings.TrimSpace(it.ProviderIds["Imdb"])
			if iid == "" {
				iid = strings.TrimSpace(it.ProviderIds["imdb"])
			}
			tvid := strings.TrimSpace(it.ProviderIds["Tvdb"])
			if tvid == "" {
				tvid = strings.TrimSpace(it.ProviderIds["tvdb"])
			}
			yr := ""
			if it.ProductionYear > 0 {
				yr = strconv.Itoa(it.ProductionYear)
			}
			items = append(items, MediaItem{
				Server:        c.cfg.Name,
				LibraryID:     it.ParentID,
				ItemID:        it.ID,
				ItemType:      normalizeCanonicalMediaItemType(it.Type, mtype),
				Title:         it.Name,
				OriginalTitle: it.OriginalTitle,
				Year:          yr,
				TMDBID:        tid,
				IMDBID:        iid,
				TVDBID:        tvid,
				Path:          it.Path,
			})
		}
		return items, nil
	}

	var matched []MediaItem
	if tmdbID > 0 {
		items, qerr := queryItems("tmdb."+strconv.Itoa(tmdbID), "")
		if qerr != nil {
			return MediaPresence{}, qerr
		}
		for _, it := range items {
			if it.TMDBID == tmdbID {
				matched = append(matched, it)
			}
		}
	}
	if len(matched) == 0 && strings.TrimSpace(imdbID) != "" {
		iid := strings.TrimSpace(imdbID)
		items, qerr := queryItems("imdb."+iid, "")
		if qerr != nil && tmdbID <= 0 {
			return MediaPresence{}, qerr
		}
		for _, it := range items {
			if strings.EqualFold(it.IMDBID, iid) {
				matched = append(matched, it)
			}
		}
	}
	if len(matched) == 0 && tmdbID <= 0 && strings.TrimSpace(title) != "" {
		items, qerr := queryItems("", strings.TrimSpace(title))
		if qerr != nil {
			return MediaPresence{}, qerr
		}
		wantTitle := strings.ToLower(strings.TrimSpace(title))
		wantYear := strings.TrimSpace(year)
		if len(wantYear) > 4 {
			wantYear = wantYear[:4]
		}
		for _, it := range items {
			if strings.ToLower(strings.TrimSpace(it.Title)) != wantTitle &&
				strings.ToLower(strings.TrimSpace(it.OriginalTitle)) != wantTitle {
				continue
			}
			if wantYear != "" && it.Year != "" && it.Year != wantYear {
				continue
			}
			matched = append(matched, it)
		}
	}

	res := MediaPresence{
		QueriedAny:     true,
		SeasonEpisodes: make(map[int][]int),
	}
	if len(matched) == 0 {
		return res, nil
	}
	if mtype == domain.MediaTypeMovie {
		res.MovieExists = true
		res.MatchedItems = matched
		return res, nil
	}
	for i := range matched {
		eps, eerr := c.GetSeriesSeasonEpisodes(ctx, matched[i].ItemID)
		if eerr != nil {
			continue
		}
		matched[i].SeasonInfo = eps
		mergeSeasonEpisodesMap(res.SeasonEpisodes, eps)
	}
	res.MatchedItems = matched
	return res, nil
}

// ListAllMediaItemsWithSeasons 拉取 Emby/Jellyfin 全部启用的同步库条目与剧集季集映射（供定时同步写入 mediaserveritem）。
func (c *EmbyJellyfinClient) ListAllMediaItemsWithSeasons(ctx context.Context) ([]MediaItem, error) {
	libs, err := c.GetLibraries(ctx)
	if err != nil {
		return nil, err
	}
	allowed := make(map[string]struct{}, len(c.cfg.SyncLibraries))
	for _, id := range c.cfg.SyncLibraries {
		if trimmed := strings.TrimSpace(id); trimmed != "" {
			allowed[trimmed] = struct{}{}
		}
	}

	var all []MediaItem
	var seriesIndices []int
	seen := make(map[string]struct{})
	for _, lib := range libs {
		if len(allowed) > 0 {
			if _, ok := allowed[lib.ID]; !ok {
				if _, okName := allowed[lib.Name]; !okName {
					continue
				}
			}
		}
		const pageSize = 200
		for start := 0; ; start += pageSize {
			if ctx.Err() != nil {
				return all, ctx.Err()
			}
			items, total, perr := c.GetItemsPage(ctx, lib.ID, start, pageSize)
			if perr != nil {
				return all, perr
			}
			for _, it := range items {
				if _, dup := seen[it.ItemID]; dup {
					continue
				}
				seen[it.ItemID] = struct{}{}
				it.LibraryID = lib.Name
				if it.LibraryID == "" {
					it.LibraryID = lib.ID
				}
				if strings.EqualFold(it.ItemType, "Series") || it.ItemType == "电视剧" {
					it.ItemType = string(domain.MediaTypeTV)
					seriesIndices = append(seriesIndices, len(all))
				} else {
					it.ItemType = string(domain.MediaTypeMovie)
				}
				all = append(all, it)
			}
			if len(items) < pageSize || start+len(items) >= total {
				break
			}
		}
	}
	// 12 路有界并发拉取剧集季集信息（将 Emby/Jellyfin 全库同步从 62-178s 压降至数秒）
	if len(seriesIndices) > 0 {
		workers := 12
		if len(seriesIndices) < workers {
			workers = len(seriesIndices)
		}
		ch := make(chan int, len(seriesIndices))
		for _, idx := range seriesIndices {
			ch <- idx
		}
		close(ch)
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range ch {
					if ctx.Err() != nil {
						return
					}
					if eps, eerr := c.GetSeriesSeasonEpisodes(ctx, all[idx].ItemID); eerr == nil {
						all[idx].SeasonInfo = eps
					}
				}
			}()
		}
		wg.Wait()
	}
	return all, nil
}

// FindMediaPresence 并发查询所有已启用的媒体服务器实例并合并实时存在结果。
func (m *Manager) FindMediaPresence(
	ctx context.Context,
	mtype domain.MediaType,
	tmdbID int,
	imdbID string,
	title string,
	year string,
) MediaPresence {
	out := MediaPresence{
		SeasonEpisodes: make(map[int][]int),
	}
	if m == nil {
		return out
	}
	clients := m.ListClients()
	if len(clients) == 0 {
		return out
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, cli := range clients {
		finder, ok := cli.(MediaPresenceFinder)
		if !ok {
			continue
		}
		wg.Add(1)
		go func(f MediaPresenceFinder) {
			defer wg.Done()
			p, err := f.FindMediaPresence(ctx, mtype, tmdbID, imdbID, title, year)
			if err != nil {
				return
			}
			mu.Lock()
			if p.QueriedAny {
				out.QueriedAny = true
			}
			if p.MovieExists {
				out.MovieExists = true
			}
			mergeSeasonEpisodesMap(out.SeasonEpisodes, p.SeasonEpisodes)
			out.MatchedItems = append(out.MatchedItems, p.MatchedItems...)
			mu.Unlock()
		}(finder)
	}
	wg.Wait()
	return out
}

func normalizeCanonicalMediaItemType(raw string, fallback domain.MediaType) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "movie", "电影":
		return string(domain.MediaTypeMovie)
	case "series", "tv", "show", "电视剧":
		return string(domain.MediaTypeTV)
	default:
		if fallback == domain.MediaTypeTV {
			return string(domain.MediaTypeTV)
		}
		return string(domain.MediaTypeMovie)
	}
}

func mergeSeasonEpisodesMap(dst, src map[int][]int) {
	if dst == nil || len(src) == 0 {
		return
	}
	for s, eps := range src {
		if len(eps) == 0 {
			continue
		}
		set := make(map[int]struct{}, len(dst[s])+len(eps))
		for _, e := range dst[s] {
			if e > 0 {
				set[e] = struct{}{}
			}
		}
		for _, e := range eps {
			if e > 0 {
				set[e] = struct{}{}
			}
		}
		merged := make([]int, 0, len(set))
		for e := range set {
			merged = append(merged, e)
		}
		sort.Ints(merged)
		dst[s] = merged
	}
}
