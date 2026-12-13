package mediaserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// PlexSection 表示 Plex 媒体库分区及其全部物理根目录。
type PlexSection struct {
	Key       string   `json:"key"`
	Title     string   `json:"title"`
	Type      string   `json:"type"` // movie | show
	Locations []string `json:"locations"`
}

// PlexClient 是纯 Go Plex REST 客户端：仅提供媒体库查询与最长前缀匹配精准局部刷新，严禁提供任何反代能力！
type PlexClient struct {
	cfg        ServerConfig
	baseURL    string
	httpClient *http.Client

	mu            sync.RWMutex
	sections      []PlexSection
	machineID     string
	sectionCache  map[string]plexSectionCacheEntry
}

type plexSectionCacheEntry struct {
	items     []MediaItem
	expiresAt time.Time
}

func NewPlexClient(cfg ServerConfig) *PlexClient {
	cfg.Type = ServerTypePlex
	timeout := cfg.RequestTimeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return &PlexClient{
		cfg:     cfg,
		baseURL: standardizeBaseURL(cfg.Host),
		httpClient: &http.Client{
			Timeout: timeout,
		},
	}
}

func (c *PlexClient) Config() ServerConfig { return c.cfg }

func (c *PlexClient) doRequest(ctx context.Context, method, reqPath string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+reqPath, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-Plex-Token", c.cfg.APIKey)
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("plex %s HTTP %d", reqPath, resp.StatusCode)
	}
	if out != nil && len(body) > 0 {
		return json.Unmarshal(body, out)
	}
	return nil
}

func (c *PlexClient) TestConnection(ctx context.Context) error {
	_, err := c.FetchSections(ctx)
	return err
}

// FetchSections 从 GET /library/sections 刷新并缓存 Plex 分区及其全部 Location 物理路径。
func (c *PlexClient) FetchSections(ctx context.Context) ([]PlexSection, error) {
	var resp struct {
		MediaContainer struct {
			Directory []struct {
				Key      string `json:"key"`
				Title    string `json:"title"`
				Type     string `json:"type"`
				Location []struct {
					Path string `json:"path"`
				} `json:"Location"`
			} `json:"Directory"`
		} `json:"MediaContainer"`
	}
	if err := c.doRequest(ctx, http.MethodGet, "/library/sections", &resp); err != nil {
		return nil, err
	}
	secs := make([]PlexSection, 0, len(resp.MediaContainer.Directory))
	for _, d := range resp.MediaContainer.Directory {
		locs := make([]string, 0, len(d.Location))
		for _, loc := range d.Location {
			if strings.TrimSpace(loc.Path) != "" {
				locs = append(locs, loc.Path)
			}
		}
		secs = append(secs, PlexSection{
			Key:       d.Key,
			Title:     d.Title,
			Type:      d.Type,
			Locations: locs,
		})
	}
	c.mu.Lock()
	c.sections = secs
	c.mu.Unlock()
	return secs, nil
}

func (c *PlexClient) ensureMachineID(ctx context.Context) string {
	c.mu.RLock()
	cached := c.machineID
	c.mu.RUnlock()
	if cached != "" {
		return cached
	}
	var resp struct {
		MediaContainer struct {
			MachineIdentifier string `json:"machineIdentifier"`
		} `json:"MediaContainer"`
	}
	if err := c.doRequest(ctx, http.MethodGet, "/identity", &resp); err == nil {
		mid := strings.TrimSpace(resp.MediaContainer.MachineIdentifier)
		if mid != "" {
			c.mu.Lock()
			c.machineID = mid
			c.mu.Unlock()
			return mid
		}
	}
	return ""
}

// BuildLibraryURL 返回指向 Plex 媒体库页面的安全 Web 链接。
func (c *PlexClient) BuildLibraryURL(sectionKey, machineID string) string {
	safeKey, err := SanitizeItemID(sectionKey)
	if err != nil {
		return ""
	}
	base := standardizeBaseURL(c.cfg.PlayHost)
	if base == "" {
		base = standardizeBaseURL(c.cfg.Host)
	}
	if base == "" {
		return ""
	}
	base = StripURLCredentials(base)
	if mid := strings.TrimSpace(machineID); mid != "" {
		return base + "/web/index.html#!/media/" + url.PathEscape(mid) + "/com.plexapp.plugins.library?source=" + url.QueryEscape(safeKey)
	}
	return base + "/web/index.html"
}

// BuildPlayURL 返回指向 Plex 条目详情页的安全 Web 链接。
func (c *PlexClient) BuildPlayURL(ctx context.Context, itemID string) string {
	if key := PlexRatingKey(itemID); key != "" {
		itemID = key
	}
	safeID, err := SanitizeItemID(itemID)
	if err != nil {
		return ""
	}
	base := standardizeBaseURL(c.cfg.PlayHost)
	if base == "" {
		base = standardizeBaseURL(c.cfg.Host)
	}
	if base == "" {
		return ""
	}
	base = StripURLCredentials(base)
	if mid := c.ensureMachineID(ctx); mid != "" {
		key := url.QueryEscape("/library/metadata/" + safeID)
		return base + "/web/index.html#!/server/" + url.PathEscape(mid) + "/details?key=" + key
	}
	return base + "/web/index.html"
}

// PlexRatingKey 把存量 mediaserveritem.item_id 的 "/library/metadata/123" 形态或纯 "123" 归一化为纯数字 ratingKey，非法输入返回空串。
func PlexRatingKey(raw string) string {
	s := strings.Trim(strings.TrimPrefix(strings.TrimSpace(raw), "/library/metadata/"), "/")
	if s == "" || len(s) > 20 {
		return ""
	}
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return ""
		}
	}
	return s
}

// FetchImage 拉取 Plex 条目海报/背景图（librarySection=true 时取该媒体库最新入库条目的背景图），
// 经 Plex 自带 /photo/:/transcode 按 maxWidth 缩放后返回图片流与 Content-Type；调用方负责关闭 body。
// imgType 取值同 Emby（Backdrop/Banner 走 art，其余走 thumb）。
func (c *PlexClient) FetchImage(ctx context.Context, key, imgType string, maxWidth int, librarySection bool) (io.ReadCloser, string, error) {
	key = PlexRatingKey(key)
	if key == "" || c.baseURL == "" {
		return nil, "", ErrInvalidItemID
	}
	wide := imgType == "Backdrop" || imgType == "Banner"
	var imgPath string
	if librarySection {
		var resp struct {
			MediaContainer struct {
				Metadata []struct {
					Thumb string `json:"thumb"`
					Art   string `json:"art"`
				} `json:"Metadata"`
			} `json:"MediaContainer"`
		}
		q := "/library/sections/" + key + "/all?sort=addedAt:desc&X-Plex-Container-Start=0&X-Plex-Container-Size=1"
		if err := c.doRequest(ctx, http.MethodGet, q, &resp); err != nil {
			return nil, "", err
		}
		if len(resp.MediaContainer.Metadata) == 0 {
			return nil, "", fmt.Errorf("plex 媒体库 %s 暂无条目", key)
		}
		md := resp.MediaContainer.Metadata[0]
		// 媒体库卡片为横幅比例，优先背景图
		imgPath = md.Art
		if imgPath == "" {
			imgPath = md.Thumb
		}
		wide = true
	} else if wide {
		imgPath = "/library/metadata/" + key + "/art"
	} else {
		imgPath = "/library/metadata/" + key + "/thumb"
	}
	if !strings.HasPrefix(imgPath, "/") {
		return nil, "", fmt.Errorf("plex 条目 %s 无可用图片", key)
	}
	height := maxWidth * 3 / 2
	if wide {
		height = maxWidth * 9 / 16
	}
	transcode := c.baseURL + "/photo/:/transcode?" + url.Values{
		"width":   {fmt.Sprint(maxWidth)},
		"height":  {fmt.Sprint(height)},
		"minSize": {"1"},
		"upscale": {"1"},
		"url":     {imgPath},
	}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, transcode, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("X-Plex-Token", c.cfg.APIKey)
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, "", fmt.Errorf("plex 图片 HTTP %d", resp.StatusCode)
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "image/jpeg"
	}
	return resp.Body, ct, nil
}

func (c *PlexClient) GetLibraries(ctx context.Context) ([]Library, error) {
	secs, err := c.FetchSections(ctx)
	if err != nil {
		return nil, err
	}
	machineID := c.ensureMachineID(ctx)
	out := make([]Library, 0, len(secs))
	for _, s := range secs {
		mType := string(domain.MediaTypeUnknown)
		switch s.Type {
		case "movie":
			mType = string(domain.MediaTypeMovie)
		case "show":
			mType = string(domain.MediaTypeTV)
		}
		out = append(out, Library{
			Server:     c.cfg.Name,
			ServerType: ServerTypePlex,
			ServerID:   machineID,
			ID:         s.Key,
			Name:       s.Title,
			Type:       mType,
			Paths:      s.Locations,
			Link:       c.BuildLibraryURL(s.Key, machineID),
		})
	}
	return out, nil
}

func (c *PlexClient) GetItemMeta(ctx context.Context, itemID string) (*domain.MediaServerItemMeta, error) {
	safeID, err := SanitizeItemID(itemID)
	if err != nil {
		return nil, err
	}
	var resp struct {
		MediaContainer struct {
			Metadata []struct {
				RatingKey   string `json:"ratingKey"`
				Title       string `json:"title"`
				Type        string `json:"type"`
				ParentIndex int    `json:"parentIndex"`
				Index       int    `json:"index"`
				Duration    int64  `json:"duration"`
				Media       []struct {
					Container string `json:"container"`
					Part      []struct {
						File string `json:"file"`
						Size int64  `json:"size"`
					} `json:"Part"`
				} `json:"Media"`
			} `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	if err := c.doRequest(ctx, http.MethodGet, "/library/metadata/"+safeID, &resp); err != nil {
		return nil, err
	}
	if len(resp.MediaContainer.Metadata) == 0 {
		return nil, fmt.Errorf("plex 条目不存在: %s", itemID)
	}
	md := resp.MediaContainer.Metadata[0]
	meta := &domain.MediaServerItemMeta{
		ServerName:    c.cfg.Name,
		ServerType:    ServerTypePlex,
		ItemID:        md.RatingKey,
		Name:          md.Title,
		SeasonNumber:  md.ParentIndex,
		EpisodeNumber: md.Index,
		RuntimeTicks:  md.Duration * 10_000,
	}
	if len(md.Media) > 0 {
		meta.Container = md.Media[0].Container
		if len(md.Media[0].Part) > 0 {
			meta.Path = md.Media[0].Part[0].File
			meta.Size = md.Media[0].Part[0].Size
		}
	}
	return meta, nil
}

func (c *PlexClient) GetNextEpisodes(_ context.Context, _ string, _ int) ([]domain.MediaServerItemMeta, error) {
	// Plex 严禁反代，不参与 Neo-Warp 预热
	return nil, nil
}

func (c *PlexClient) ListUsers(_ context.Context) ([]domain.MediaServerUser, error) {
	return nil, nil
}

// MatchLongestPrefixSection 在全部 Plex Section Locations 中按完整路径段边界执行最长前缀匹配，
// 防止 /media/movies 误匹配 /media/movies_4k，同时精准落入最深子库分区。
func MatchLongestPrefixSection(targetPath string, sections []PlexSection) (sectionID string, refreshDir string, ok bool) {
	normTarget := normalizePosixPath(targetPath)
	if normTarget == "" {
		return "", "", false
	}

	bestLen := -1
	bestSec := ""
	bestLoc := ""

	for _, sec := range sections {
		for _, loc := range sec.Locations {
			normLoc := normalizePosixPath(loc)
			if normLoc == "" {
				continue
			}
			matched := false
			if normLoc == "/" {
				matched = strings.HasPrefix(normTarget, "/")
			} else if normTarget == normLoc || strings.HasPrefix(normTarget, normLoc+"/") {
				matched = true
			}
			if matched && len(normLoc) > bestLen {
				bestLen = len(normLoc)
				bestSec = sec.Key
				bestLoc = normLoc
			}
		}
	}
	if bestSec == "" {
		return "", "", false
	}

	// 若传入的是具体媒体文件（带扩展名），刷新其父目录；若本身就是目录或恰好等于库根，刷新该目录
	dir := normTarget
	if normTarget != bestLoc && path.Ext(path.Base(normTarget)) != "" {
		dir = path.Dir(normTarget)
	}
	return bestSec, dir, true
}

func normalizePosixPath(p string) string {
	s := strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	if s == "" {
		return ""
	}
	cleaned := path.Clean(s)
	if cleaned != "/" {
		cleaned = strings.TrimSuffix(cleaned, "/")
	}
	return cleaned
}

// RefreshByPaths 执行 Plex 最长前缀匹配 `/library/sections/{id}/refresh?path=...` 精准局部刷新，自动去重。
func (c *PlexClient) RefreshByPaths(ctx context.Context, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	c.mu.RLock()
	secs := c.sections
	c.mu.RUnlock()
	if len(secs) == 0 {
		var err error
		secs, err = c.FetchSections(ctx)
		if err != nil {
			return err
		}
	}

	type refreshKey struct {
		sectionID string
		dir       string
	}
	dedup := make(map[refreshKey]bool)
	needFullFallback := false

	for _, p := range paths {
		secID, dir, ok := MatchLongestPrefixSection(p, secs)
		if !ok {
			needFullFallback = true
			continue
		}
		dedup[refreshKey{sectionID: secID, dir: dir}] = true
	}

	var firstErr error
	for rk := range dedup {
		endpoint := fmt.Sprintf("/library/sections/%s/refresh?path=%s", url.PathEscape(rk.sectionID), url.QueryEscape(rk.dir))
		if err := c.doRequest(ctx, http.MethodGet, endpoint, nil); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	if needFullFallback && len(dedup) == 0 {
		return c.RefreshRoot(ctx)
	}
	return firstErr
}

// RefreshRoot 兜底刷新所有 Plex 媒体库。
func (c *PlexClient) RefreshRoot(ctx context.Context) error {
	return c.doRequest(ctx, http.MethodGet, "/library/sections/all/refresh", nil)
}

var (
	rePlexGUIDTMDB = regexp.MustCompile(`(?i)(?:tmdb|themoviedb)://(\d+)`)
	rePlexGUIDIMDB = regexp.MustCompile(`(?i)imdb://(tt\d+)`)
	rePlexGUIDTVDB = regexp.MustCompile(`(?i)(?:tvdb|thetvdb)://(\d+)`)
)

func parsePlexProviderIDs(primaryGUID string, guids []struct {
	ID string `json:"id"`
}) (tmdbID int, imdbID string, tvdbID string) {
	scan := func(raw string) {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			return
		}
		if tmdbID == 0 {
			if m := rePlexGUIDTMDB.FindStringSubmatch(raw); len(m) >= 2 {
				tmdbID, _ = strconv.Atoi(m[1])
			}
		}
		if imdbID == "" {
			if m := rePlexGUIDIMDB.FindStringSubmatch(raw); len(m) >= 2 {
				imdbID = m[1]
			}
		}
		if tvdbID == "" {
			if m := rePlexGUIDTVDB.FindStringSubmatch(raw); len(m) >= 2 {
				tvdbID = m[1]
			}
		}
	}
	for _, g := range guids {
		scan(g.ID)
	}
	scan(primaryGUID)
	return tmdbID, imdbID, tvdbID
}

// listSectionItems 拉取单个 Plex 分区的全部顶级条目（带 includeGuids=1 以识别 TMDB/IMDb/TVDB）。
func (c *PlexClient) listSectionItems(ctx context.Context, sec PlexSection, useCache bool) ([]MediaItem, error) {
	now := time.Now()
	if useCache {
		c.mu.RLock()
		if ent, ok := c.sectionCache[sec.Key]; ok && now.Before(ent.expiresAt) {
			cp := make([]MediaItem, len(ent.items))
			copy(cp, ent.items)
			c.mu.RUnlock()
			return cp, nil
		}
		c.mu.RUnlock()
	}

	const pageSize = 200
	var all []MediaItem
	for start := 0; ; start += pageSize {
		if ctx.Err() != nil {
			return all, ctx.Err()
		}
		var resp struct {
			MediaContainer struct {
				TotalSize int `json:"totalSize"`
				Size      int `json:"size"`
				Metadata  []struct {
					RatingKey     string `json:"ratingKey"`
					Type          string `json:"type"`
					Title         string `json:"title"`
					OriginalTitle string `json:"originalTitle"`
					Year          int    `json:"year"`
					GUID          string `json:"guid"`
					Guid          []struct {
						ID string `json:"id"`
					} `json:"Guid"`
					Media []struct {
						Part []struct {
							File string `json:"file"`
						} `json:"Part"`
					} `json:"Media"`
					Location []struct {
						Path string `json:"path"`
					} `json:"Location"`
				} `json:"Metadata"`
			} `json:"MediaContainer"`
		}
		q := fmt.Sprintf("/library/sections/%s/all?includeGuids=1&X-Plex-Container-Start=%d&X-Plex-Container-Size=%d",
			url.PathEscape(sec.Key), start, pageSize)
		if err := c.doRequest(ctx, http.MethodGet, q, &resp); err != nil {
			return nil, err
		}
		for _, md := range resp.MediaContainer.Metadata {
			if strings.TrimSpace(md.RatingKey) == "" {
				continue
			}
			tmdbID, imdbID, tvdbID := parsePlexProviderIDs(md.GUID, md.Guid)
			yr := ""
			if md.Year > 0 {
				yr = strconv.Itoa(md.Year)
			}
			itemPath := ""
			if len(md.Media) > 0 && len(md.Media[0].Part) > 0 {
				itemPath = md.Media[0].Part[0].File
			} else if len(md.Location) > 0 {
				itemPath = md.Location[0].Path
			}
			fallbackType := domain.MediaTypeMovie
			if sec.Type == "show" || strings.EqualFold(md.Type, "show") {
				fallbackType = domain.MediaTypeTV
			}
			libName := strings.TrimSpace(sec.Title)
			if libName == "" {
				libName = sec.Key
			}
			all = append(all, MediaItem{
				Server:        c.cfg.Name,
				LibraryID:     libName,
				ItemID:        md.RatingKey,
				ItemType:      normalizeCanonicalMediaItemType(md.Type, fallbackType),
				Title:         md.Title,
				OriginalTitle: md.OriginalTitle,
				Year:          yr,
				TMDBID:        tmdbID,
				IMDBID:        imdbID,
				TVDBID:        tvdbID,
				Path:          itemPath,
			})
		}
		got := len(resp.MediaContainer.Metadata)
		if got < pageSize || (resp.MediaContainer.TotalSize > 0 && start+got >= resp.MediaContainer.TotalSize) {
			break
		}
	}

	c.mu.Lock()
	if c.sectionCache == nil {
		c.sectionCache = make(map[string]plexSectionCacheEntry)
	}
	cp := make([]MediaItem, len(all))
	copy(cp, all)
	c.sectionCache[sec.Key] = plexSectionCacheEntry{
		items:     cp,
		expiresAt: now.Add(60 * time.Second),
	}
	c.mu.Unlock()
	return all, nil
}

// GetShowSeasonEpisodes 实时拉取 Plex 指定剧集的全部已入库单集，返回季号 -> 升序去重集号映射。
func (c *PlexClient) GetShowSeasonEpisodes(ctx context.Context, ratingKey string) (map[int][]int, error) {
	key := PlexRatingKey(ratingKey)
	if key == "" {
		safeID, err := SanitizeItemID(ratingKey)
		if err != nil {
			return nil, err
		}
		key = safeID
	}
	var resp struct {
		MediaContainer struct {
			Metadata []struct {
				Type        string `json:"type"`
				ParentIndex *int   `json:"parentIndex"`
				Index       *int   `json:"index"`
			} `json:"Metadata"`
		} `json:"MediaContainer"`
	}
	if err := c.doRequest(ctx, http.MethodGet, "/library/metadata/"+key+"/allLeaves", &resp); err != nil {
		return nil, err
	}
	seasonSets := make(map[int]map[int]struct{})
	for _, ep := range resp.MediaContainer.Metadata {
		if ep.Index == nil || *ep.Index <= 0 {
			continue
		}
		season := 1
		if ep.ParentIndex != nil && *ep.ParentIndex >= 0 {
			season = *ep.ParentIndex
		}
		set := seasonSets[season]
		if set == nil {
			set = make(map[int]struct{})
			seasonSets[season] = set
		}
		set[*ep.Index] = struct{}{}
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

func (c *PlexClient) allowedSyncSections(secs []PlexSection) []PlexSection {
	if isSyncAllLibraries(c.cfg.SyncLibraries) {
		return secs
	}
	allowed := make(map[string]struct{}, len(c.cfg.SyncLibraries))
	for _, id := range c.cfg.SyncLibraries {
		if t := strings.TrimSpace(id); t != "" {
			allowed[t] = struct{}{}
		}
	}
	if len(allowed) == 0 {
		return secs
	}
	out := make([]PlexSection, 0, len(secs))
	for _, sec := range secs {
		if _, okKey := allowed[sec.Key]; okKey {
			out = append(out, sec)
			continue
		}
		if _, okTitle := allowed[sec.Title]; okTitle {
			out = append(out, sec)
		}
	}
	return out
}

// FindMediaPresence 按 TMDBID / IMDbID（无外部 ID 时回退精确标题+年份）实时查询 Plex 媒体库存在状态。
func (c *PlexClient) FindMediaPresence(
	ctx context.Context,
	mtype domain.MediaType,
	tmdbID int,
	imdbID string,
	title string,
	year string,
) (MediaPresence, error) {
	secs, err := c.FetchSections(ctx)
	if err != nil {
		return MediaPresence{}, err
	}
	wantSecType := "movie"
	if mtype == domain.MediaTypeTV {
		wantSecType = "show"
	}
	wantIMDB := strings.TrimSpace(imdbID)
	wantTitle := strings.ToLower(strings.TrimSpace(title))
	wantYear := strings.TrimSpace(year)
	if len(wantYear) > 4 {
		wantYear = wantYear[:4]
	}

	res := MediaPresence{
		QueriedAny:     true,
		SeasonEpisodes: make(map[int][]int),
	}
	var matched []MediaItem
	seen := make(map[string]struct{})
	for _, sec := range c.allowedSyncSections(secs) {
		if sec.Type != wantSecType {
			continue
		}
		items, lerr := c.listSectionItems(ctx, sec, true)
		if lerr != nil {
			continue
		}
		for _, it := range items {
			hit := false
			if tmdbID > 0 && it.TMDBID == tmdbID {
				hit = true
			} else if wantIMDB != "" && strings.EqualFold(it.IMDBID, wantIMDB) {
				hit = true
			} else if tmdbID <= 0 && wantTitle != "" {
				if (strings.EqualFold(strings.TrimSpace(it.Title), wantTitle) ||
					strings.EqualFold(strings.TrimSpace(it.OriginalTitle), wantTitle)) &&
					(wantYear == "" || it.Year == "" || it.Year == wantYear) {
					hit = true
				}
			}
			if !hit {
				continue
			}
			if _, dup := seen[it.ItemID]; dup {
				continue
			}
			seen[it.ItemID] = struct{}{}
			matched = append(matched, it)
		}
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
		if eps, eerr := c.GetShowSeasonEpisodes(ctx, matched[i].ItemID); eerr == nil {
			matched[i].SeasonInfo = eps
			mergeSeasonEpisodesMap(res.SeasonEpisodes, eps)
		}
	}
	res.MatchedItems = matched
	return res, nil
}

// ListAllMediaItemsWithSeasons 拉取 Plex 全部启用同步库的电影与剧集季集快照，写入 mediaserveritem。
func (c *PlexClient) ListAllMediaItemsWithSeasons(ctx context.Context) ([]MediaItem, error) {
	secs, err := c.FetchSections(ctx)
	if err != nil {
		return nil, err
	}
	var all []MediaItem
	var showIndices []int
	seen := make(map[string]struct{})
	for _, sec := range c.allowedSyncSections(secs) {
		if sec.Type != "movie" && sec.Type != "show" {
			continue
		}
		items, lerr := c.listSectionItems(ctx, sec, false)
		if lerr != nil {
			return all, lerr
		}
		for _, it := range items {
			if _, dup := seen[it.ItemID]; dup {
				continue
			}
			seen[it.ItemID] = struct{}{}
			if sec.Type == "show" || it.ItemType == string(domain.MediaTypeTV) {
				it.ItemType = string(domain.MediaTypeTV)
				showIndices = append(showIndices, len(all))
			} else {
				it.ItemType = string(domain.MediaTypeMovie)
			}
			all = append(all, it)
		}
	}
	// 12 路有界并发拉取剧集季集信息（替代上千次串行 HTTP，将 Plex 全库同步从 172-718s 压降至数秒）
	if len(showIndices) > 0 {
		workers := 12
		if len(showIndices) < workers {
			workers = len(showIndices)
		}
		ch := make(chan int, len(showIndices))
		for _, idx := range showIndices {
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
					if eps, eerr := c.GetShowSeasonEpisodes(ctx, all[idx].ItemID); eerr == nil {
						all[idx].SeasonInfo = eps
					}
				}
			}()
		}
		wg.Wait()
	}
	return all, nil
}
