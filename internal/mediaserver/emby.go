package mediaserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// EmbyJellyfinClient 统一实现 Emby 4.10 与 Jellyfin 媒体服务器客户端（自动适配 /emby 前缀与全鉴权头）。
type EmbyJellyfinClient struct {
	cfg        ServerConfig
	baseURL    string
	apiPrefix  string // Emby 使用 "/emby"，Jellyfin 使用 ""
	httpClient *http.Client

	mu     sync.RWMutex
	userID string
}

// NewEmbyClient 创建 Emby 4.10 客户端。
func NewEmbyClient(cfg ServerConfig) *EmbyJellyfinClient {
	cfg.Type = ServerTypeEmby
	return newEmbyJellyfinClient(cfg, "/emby")
}

// NewJellyfinClient 创建 Jellyfin 客户端。
func NewJellyfinClient(cfg ServerConfig) *EmbyJellyfinClient {
	cfg.Type = ServerTypeJellyfin
	return newEmbyJellyfinClient(cfg, "")
}

func newEmbyJellyfinClient(cfg ServerConfig, prefix string) *EmbyJellyfinClient {
	timeout := cfg.RequestTimeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	baseURL := standardizeBaseURL(cfg.Host)
	// 若用户在 Emby Host 末尾已填写 `/emby`（如 `http://192.168.1.10:8096/emby`），自动去重防止拼出 `/emby/emby/...` 返回 404
	if prefix != "" && len(baseURL) >= len(prefix) && strings.EqualFold(baseURL[len(baseURL)-len(prefix):], prefix) {
		baseURL = strings.TrimRight(baseURL[:len(baseURL)-len(prefix)], "/")
	}
	return &EmbyJellyfinClient{
		cfg:       cfg,
		baseURL:   baseURL,
		apiPrefix: prefix,
		httpClient: &http.Client{
			Timeout: timeout,
		},
	}
}

func (c *EmbyJellyfinClient) Config() ServerConfig { return c.cfg }

func (c *EmbyJellyfinClient) endpoint(path string, query url.Values) string {
	u := c.baseURL + c.apiPrefix + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	return u
}

func (c *EmbyJellyfinClient) applyAuthHeaders(req *http.Request) {
	if c.cfg.APIKey != "" {
		req.Header.Set("X-Emby-Token", c.cfg.APIKey)
	}
	if c.cfg.Type == ServerTypeJellyfin {
		authVal := `MediaBrowser Client="MoviePilot", Device="Server", DeviceId="mp-neo-go", Version="2.0"`
		if c.cfg.APIKey != "" {
			authVal += fmt.Sprintf(`, Token="%s"`, c.cfg.APIKey)
		}
		req.Header.Set("Authorization", authVal)
	}
}

func (c *EmbyJellyfinClient) doJSON(ctx context.Context, method, path string, query url.Values, body any, out any) (int, error) {
	var bodyReader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		bodyReader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.endpoint(path, query), bodyReader)
	if err != nil {
		return 0, err
	}
	c.applyAuthHeaders(req)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return resp.StatusCode, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.StatusCode, fmt.Errorf("%s %s HTTP %d", c.cfg.Type, path, resp.StatusCode)
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.StatusCode, err
		}
	}
	return resp.StatusCode, nil
}

// FetchImage 拉取 Emby / Jellyfin 条目图片（自动复用去重后的 apiPrefix 与认证头，
// 兼容 Jellyfin 无 /emby 前缀及 Emby Host 已含 /emby 后缀的场景）。
func (c *EmbyJellyfinClient) FetchImage(ctx context.Context, itemID, imgType string, maxWidth int) (body []byte, contentType string, statusCode int, err error) {
	safeID, err := SanitizeItemID(itemID)
	if err != nil {
		return nil, "", http.StatusBadRequest, err
	}
	switch strings.TrimSpace(imgType) {
	case "Primary", "Backdrop", "Thumb", "Banner", "Logo":
		imgType = strings.TrimSpace(imgType)
	default:
		imgType = "Primary"
	}
	if maxWidth <= 0 {
		maxWidth = 400
	}
	q := url.Values{}
	q.Set("maxWidth", strconv.Itoa(maxWidth))
	q.Set("quality", "88")

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint("/Items/"+safeID+"/Images/"+imgType, q), nil)
	if err != nil {
		return nil, "", 0, err
	}
	c.applyAuthHeaders(req)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, "", 0, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, "", resp.StatusCode, err
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "image/jpeg"
	}
	if resp.StatusCode != http.StatusOK {
		return data, ct, resp.StatusCode, fmt.Errorf("%s image HTTP %d", c.cfg.Type, resp.StatusCode)
	}
	return data, ct, resp.StatusCode, nil
}

func (c *EmbyJellyfinClient) ensureUserID(ctx context.Context) (string, error) {
	c.mu.RLock()
	uid := c.userID
	c.mu.RUnlock()
	if uid != "" {
		return uid, nil
	}
	users, err := c.ListUsers(ctx)
	if err != nil {
		return "", err
	}
	var chosen string
	if c.cfg.Username != "" {
		for _, u := range users {
			if strings.EqualFold(u.Name, c.cfg.Username) {
				chosen = u.UserID
				break
			}
		}
	}
	if chosen == "" {
		for _, u := range users {
			if u.IsAdmin {
				chosen = u.UserID
				break
			}
		}
	}
	if chosen == "" && len(users) > 0 {
		chosen = users[0].UserID
	}
	if chosen == "" {
		return "", fmt.Errorf("%s 未找到可用用户", c.cfg.Name)
	}
	c.mu.Lock()
	c.userID = chosen
	c.mu.Unlock()
	return chosen, nil
}

func (c *EmbyJellyfinClient) TestConnection(ctx context.Context) error {
	_, err := c.ensureUserID(ctx)
	return err
}

// ListUsers 获取媒体服全部用户列表（供 L0 MediaServerReader 与 EmbyUserManager 插件联动）。
func (c *EmbyJellyfinClient) ListUsers(ctx context.Context) ([]domain.MediaServerUser, error) {
	var rawUsers []struct {
		ID     string         `json:"Id"`
		Name   string         `json:"Name"`
		Policy map[string]any `json:"Policy"`
	}
	if _, err := c.doJSON(ctx, http.MethodGet, "/Users", nil, nil, &rawUsers); err != nil {
		return nil, err
	}
	out := make([]domain.MediaServerUser, 0, len(rawUsers))
	for _, u := range rawUsers {
		isAdmin, _ := u.Policy["IsAdministrator"].(bool)
		isDisabled, _ := u.Policy["IsDisabled"].(bool)
		out = append(out, domain.MediaServerUser{
			ServerName: c.cfg.Name,
			UserID:     u.ID,
			Name:       u.Name,
			IsAdmin:    isAdmin,
			IsDisabled: isDisabled,
			Policy:     u.Policy,
		})
	}
	return out, nil
}

// AuthenticateUser 使用 Emby/Jellyfin 账号密码做辅助认证。
func (c *EmbyJellyfinClient) AuthenticateUser(ctx context.Context, username, password string) (token, userID, canonicalName string, err error) {
	var res struct {
		AccessToken string `json:"AccessToken"`
		User        struct {
			ID   string `json:"Id"`
			Name string `json:"Name"`
		} `json:"User"`
	}
	reqBody := map[string]string{
		"Username": username,
		"Pw":       password,
	}
	raw, err := json.Marshal(reqBody)
	if err != nil {
		return "", "", "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint("/Users/AuthenticateByName", nil), bytes.NewReader(raw))
	if err != nil {
		return "", "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	const mbAuth = `MediaBrowser Client="MoviePilot", Device="Server", DeviceId="mp-neo-go", Version="2.0"`
	req.Header.Set("X-Emby-Authorization", mbAuth)
	req.Header.Set("Authorization", mbAuth)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", "", "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", "", fmt.Errorf("%s 用户认证失败 HTTP %d", c.cfg.Type, resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&res); err != nil {
		return "", "", "", err
	}
	return res.AccessToken, res.User.ID, res.User.Name, nil
}

// GetLibraries 获取媒体库列表（合并 VirtualFolders 物理路径，支撑路径级精准局部刷新）。
func (c *EmbyJellyfinClient) GetLibraries(ctx context.Context) ([]Library, error) {
	uid, err := c.ensureUserID(ctx)
	if err != nil {
		return nil, err
	}
	var views struct {
		Items []struct {
			ID             string `json:"Id"`
			ServerID       string `json:"ServerId"`
			Name           string `json:"Name"`
			Type           string `json:"Type"`
			CollectionType string `json:"CollectionType"`
		} `json:"Items"`
	}
	if _, err := c.doJSON(ctx, http.MethodGet, "/Users/"+uid+"/Views", nil, nil, &views); err != nil {
		return nil, err
	}

	// 读取虚拟目录物理路径映射：
	// - Jellyfin 直接查询 /Library/VirtualFolders（顶层 JSON 数组）；
	// - Emby 先查 /Library/VirtualFolders/Query，遇 404/405 或空/解码失败时自动降级查询 /Library/VirtualFolders。
	type virtualFolderEntry struct {
		ItemID         string   `json:"ItemId"`
		Name           string   `json:"Name"`
		Locations      []string `json:"Locations"`
		LibraryOptions struct {
			PathInfos []struct {
				Path        string `json:"Path"`
				NetworkPath string `json:"NetworkPath"`
			} `json:"PathInfos"`
		} `json:"LibraryOptions"`
	}
	var vfEntries []virtualFolderEntry
	if c.cfg.Type == ServerTypeJellyfin {
		_, _ = c.doJSON(ctx, http.MethodGet, "/Library/VirtualFolders", nil, nil, &vfEntries)
	} else {
		var vfResp struct {
			Items []virtualFolderEntry `json:"Items"`
		}
		if _, err := c.doJSON(ctx, http.MethodGet, "/Library/VirtualFolders/Query", nil, nil, &vfResp); err == nil && len(vfResp.Items) > 0 {
			vfEntries = vfResp.Items
		} else {
			_, _ = c.doJSON(ctx, http.MethodGet, "/Library/VirtualFolders", nil, nil, &vfEntries)
		}
	}

	pathsByID := make(map[string][]string)
	pathsByName := make(map[string][]string)
	appendUniquePath := func(dst []string, cand string) []string {
		cand = strings.TrimSpace(cand)
		if cand == "" {
			return dst
		}
		for _, exist := range dst {
			if exist == cand {
				return dst
			}
		}
		return append(dst, cand)
	}
	for _, vf := range vfEntries {
		var paths []string
		for _, loc := range vf.Locations {
			paths = appendUniquePath(paths, loc)
		}
		for _, pi := range vf.LibraryOptions.PathInfos {
			paths = appendUniquePath(paths, pi.Path)
			paths = appendUniquePath(paths, pi.NetworkPath)
		}
		if len(paths) == 0 {
			continue
		}
		if vf.ItemID != "" {
			for _, p := range paths {
				pathsByID[vf.ItemID] = appendUniquePath(pathsByID[vf.ItemID], p)
			}
		}
		if vf.Name != "" {
			for _, p := range paths {
				pathsByName[vf.Name] = appendUniquePath(pathsByName[vf.Name], p)
			}
		}
	}

	out := make([]Library, 0, len(views.Items))
	for _, it := range views.Items {
		mType := string(domain.MediaTypeUnknown)
		switch strings.ToLower(it.CollectionType) {
		case "movies":
			mType = string(domain.MediaTypeMovie)
		case "tvshows":
			mType = string(domain.MediaTypeTV)
		}
		libPaths := pathsByID[it.ID]
		if len(libPaths) == 0 {
			libPaths = pathsByName[it.Name]
		}
		out = append(out, Library{
			Server:     c.cfg.Name,
			ServerType: c.cfg.Type,
			ServerID:   strings.TrimSpace(it.ServerID),
			ID:         it.ID,
			Name:       it.Name,
			Type:       mType,
			Paths:      libPaths,
			Link:       c.BuildLibraryURL(it.ID, it.CollectionType, it.Type, it.ServerID),
		})
	}
	return out, nil
}

// GetItemMeta 获取单条目精简只读元数据（实现 L0 MediaServerReader 供 Neo-Warp 定位 .strm 路径）。
func (c *EmbyJellyfinClient) GetItemMeta(ctx context.Context, itemID string) (*domain.MediaServerItemMeta, error) {
	safeID, err := SanitizeItemID(itemID)
	if err != nil {
		return nil, err
	}
	uid, err := c.ensureUserID(ctx)
	if err != nil {
		return nil, err
	}
	var raw struct {
		ID                string `json:"Id"`
		Name              string `json:"Name"`
		Type              string `json:"Type"`
		Path              string `json:"Path"`
		SeriesID          string `json:"SeriesId"`
		SeasonID          string `json:"SeasonId"`
		ParentIndexNumber int    `json:"ParentIndexNumber"`
		IndexNumber       int    `json:"IndexNumber"`
		Container         string `json:"Container"`
		Size              int64  `json:"Size"`
		RunTimeTicks      int64  `json:"RunTimeTicks"`
		MediaSources      []struct {
			ID       string `json:"Id"`
			Path     string `json:"Path"`
			Size     int64  `json:"Size"`
			IsLiveTv bool   `json:"IsLiveTv"`
		} `json:"MediaSources"`
	}
	if _, err := c.doJSON(ctx, http.MethodGet, "/Users/"+uid+"/Items/"+safeID, nil, nil, &raw); err != nil {
		return nil, err
	}
	meta := &domain.MediaServerItemMeta{
		ServerName:    c.cfg.Name,
		ServerType:    c.cfg.Type,
		ItemID:        raw.ID,
		Name:          raw.Name,
		Path:          raw.Path,
		SeriesID:      raw.SeriesID,
		SeasonID:      raw.SeasonID,
		SeasonNumber:  raw.ParentIndexNumber,
		EpisodeNumber: raw.IndexNumber,
		Container:     raw.Container,
		Size:          raw.Size,
		RuntimeTicks:  raw.RunTimeTicks,
		IsLiveTV:      strings.EqualFold(raw.Type, "TvChannel") || strings.EqualFold(raw.Type, "LiveTv"),
	}
	if len(raw.MediaSources) > 0 {
		meta.MediaSourceID = raw.MediaSources[0].ID
		if meta.Path == "" {
			meta.Path = raw.MediaSources[0].Path
		}
		if meta.Size == 0 {
			meta.Size = raw.MediaSources[0].Size
		}
		if raw.MediaSources[0].IsLiveTv {
			meta.IsLiveTV = true
		}
	}
	return meta, nil
}

// GetNextEpisodes 查询当前剧集/单集的后续 count 集（支持同季向后顺延及季末跨下一季首集，供 Neo-Warp T-180s 预热）。
func (c *EmbyJellyfinClient) GetNextEpisodes(ctx context.Context, itemID string, count int) ([]domain.MediaServerItemMeta, error) {
	if count <= 0 {
		count = 1
	}
	cur, err := c.GetItemMeta(ctx, itemID)
	if err != nil || cur == nil {
		return nil, err
	}
	uid, err := c.ensureUserID(ctx)
	if err != nil {
		return nil, err
	}

	seriesID := cur.SeriesID
	if seriesID == "" {
		// 若调用方传入的是 Series ID，本身即查该剧全部集取前 count 集
		seriesID = cur.ItemID
	}
	safeSeries, err := SanitizeItemID(seriesID)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("UserId", uid)
	q.Set("Fields", "Path,MediaSources")
	var epResp struct {
		Items []struct {
			ID                string `json:"Id"`
			Name              string `json:"Name"`
			Path              string `json:"Path"`
			SeriesID          string `json:"SeriesId"`
			SeasonID          string `json:"SeasonId"`
			ParentIndexNumber int    `json:"ParentIndexNumber"`
			IndexNumber       int    `json:"IndexNumber"`
			Container         string `json:"Container"`
			Size              int64  `json:"Size"`
			RunTimeTicks      int64  `json:"RunTimeTicks"`
		} `json:"Items"`
	}
	if _, err := c.doJSON(ctx, http.MethodGet, "/Shows/"+safeSeries+"/Episodes", q, nil, &epResp); err != nil {
		return nil, err
	}

	var result []domain.MediaServerItemMeta
	startCollecting := cur.SeriesID == "" // 若传的是 Series 本身则从第 1 集开始收集
	for _, ep := range epResp.Items {
		if !startCollecting {
			if ep.ID == cur.ItemID || (ep.ParentIndexNumber == cur.SeasonNumber && ep.IndexNumber == cur.EpisodeNumber) {
				startCollecting = true
			}
			continue
		}
		result = append(result, domain.MediaServerItemMeta{
			ServerName:    c.cfg.Name,
			ServerType:    c.cfg.Type,
			ItemID:        ep.ID,
			Name:          ep.Name,
			Path:          ep.Path,
			SeriesID:      ep.SeriesID,
			SeasonID:      ep.SeasonID,
			SeasonNumber:  ep.ParentIndexNumber,
			EpisodeNumber: ep.IndexNumber,
			Container:     ep.Container,
			Size:          ep.Size,
			RuntimeTicks:  ep.RunTimeTicks,
		})
		if len(result) >= count {
			break
		}
	}
	return result, nil
}

// GetItemsPage 按固定分页读取指定媒体库条目（防止全量同步 OOM）。
func (c *EmbyJellyfinClient) GetItemsPage(ctx context.Context, parentID string, startIndex, limit int) ([]MediaItem, int, error) {
	uid, err := c.ensureUserID(ctx)
	if err != nil {
		return nil, 0, err
	}
	if limit <= 0 {
		limit = 200
	}
	q := url.Values{}
	q.Set("ParentId", parentID)
	q.Set("Recursive", "true")
	q.Set("IncludeItemTypes", "Movie,Series")
	q.Set("StartIndex", strconv.Itoa(startIndex))
	q.Set("Limit", strconv.Itoa(limit))
	q.Set("Fields", "ProviderIds,OriginalTitle,ProductionYear,Path,ParentId")

	var resp struct {
		TotalRecordCount int `json:"TotalRecordCount"`
		Items            []struct {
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
	if _, err := c.doJSON(ctx, http.MethodGet, "/Users/"+uid+"/Items", q, nil, &resp); err != nil {
		return nil, 0, err
	}
	items := make([]MediaItem, 0, len(resp.Items))
	for _, it := range resp.Items {
		tmdb, _ := strconv.Atoi(lookupProviderID(it.ProviderIds, "Tmdb"))
		yr := ""
		if it.ProductionYear > 0 {
			yr = strconv.Itoa(it.ProductionYear)
		}
		items = append(items, MediaItem{
			Server:        c.cfg.Name,
			LibraryID:     it.ParentID,
			ItemID:        it.ID,
			ItemType:      it.Type,
			Title:         it.Name,
			OriginalTitle: it.OriginalTitle,
			Year:          yr,
			TMDBID:        tmdb,
			IMDBID:        lookupProviderID(it.ProviderIds, "Imdb"),
			TVDBID:        lookupProviderID(it.ProviderIds, "Tvdb"),
			Path:          it.Path,
		})
	}
	return items, resp.TotalRecordCount, nil
}

// RefreshByPaths 向 Emby / Jellyfin 发送批量精准路径局部刷新（POST /Library/Media/Updated），
// 仅在接口不支持（404/405）时安全降级为按受影响库 ID 刷新。
func (c *EmbyJellyfinClient) RefreshByPaths(ctx context.Context, paths []string) error {
	if len(paths) == 0 {
		return nil
	}
	type mediaUpdate struct {
		Path       string `json:"Path"`
		UpdateType string `json:"UpdateType"`
	}
	updates := make([]mediaUpdate, 0, len(paths))
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p != "" {
			updates = append(updates, mediaUpdate{Path: p, UpdateType: "Created"})
		}
	}
	if len(updates) == 0 {
		return nil
	}
	status, err := c.doJSON(ctx, http.MethodPost, "/Library/Media/Updated", nil, map[string]any{"Updates": updates}, nil)
	if err == nil {
		return nil
	}
	if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
		return c.RefreshRoot(ctx)
	}
	return err
}

// RefreshItemByID 刷新指定媒体库或单条剧集/电影 ID。
func (c *EmbyJellyfinClient) RefreshItemByID(ctx context.Context, itemID string) error {
	safeID, err := SanitizeItemID(itemID)
	if err != nil {
		return err
	}
	q := url.Values{}
	q.Set("Recursive", "true")
	_, err = c.doJSON(ctx, http.MethodPost, "/Items/"+safeID+"/Refresh", q, nil, nil)
	return err
}

// RefreshRoot 触发全库刷新兜底。
func (c *EmbyJellyfinClient) RefreshRoot(ctx context.Context) error {
	_, err := c.doJSON(ctx, http.MethodPost, "/Library/Refresh", nil, nil, nil)
	return err
}

// PlayingItem 描述媒体服务器「正在播放 / 继续观看」条目。
type PlayingItem struct {
	Server     string  `json:"server"`
	ID         string  `json:"id"`
	ImageID    string  `json:"image_id"`
	Type       string  `json:"type"`
	Title      string  `json:"title"`
	Subtitle   string  `json:"subtitle,omitempty"`
	Year       string  `json:"year,omitempty"`
	TMDBID     int     `json:"tmdbid,omitempty"`
	Season     int     `json:"season,omitempty"`
	Episode    int     `json:"episode,omitempty"`
	UserName   string  `json:"user_name,omitempty"`
	Percent    float64 `json:"percent"`
	IsLivePlay bool    `json:"is_live_play,omitempty"`
	PlayURL    string  `json:"link,omitempty"`
}

// BuildLibraryURL 返回指向 Emby / Jellyfin 对应媒体库页面的安全 Web 链接（不暴露 API Key）。
func (c *EmbyJellyfinClient) BuildLibraryURL(libID, collectionType, itemType, serverID string) string {
	safeID, err := SanitizeItemID(libID)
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
	if c.cfg.Type == ServerTypeJellyfin {
		switch strings.ToLower(strings.TrimSpace(collectionType)) {
		case "movies":
			return base + "/web/index.html#!/movies.html?topParentId=" + url.QueryEscape(safeID)
		case "tvshows":
			return base + "/web/index.html#!/tv.html?topParentId=" + url.QueryEscape(safeID)
		default:
			if strings.TrimSpace(collectionType) == "" && strings.EqualFold(strings.TrimSpace(itemType), "CollectionFolder") {
				return base + "/web/index.html#!/mixed?topParentId=" + url.QueryEscape(safeID) + "&collectionType=mixed"
			}
			return base + "/web/index.html#!/library.html?topParentId=" + url.QueryEscape(safeID)
		}
	}
	serverQuery := ""
	if sid := strings.TrimSpace(serverID); sid != "" {
		serverQuery = "serverId=" + url.QueryEscape(sid) + "&"
	}
	return base + "/web/index.html#!/videos?" + serverQuery + "parentId=" + url.QueryEscape(safeID)
}

// BuildPlayURL 返回不暴露 API Key 的安全 Web 播放链接。
func (c *EmbyJellyfinClient) BuildPlayURL(itemID string) string {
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
	if c.cfg.Type == ServerTypeJellyfin {
		return base + "/web/index.html#!/details?id=" + safeID
	}
	return base + "/web/index.html#!/item?id=" + safeID
}

// GetPlayingItems 聚合 Emby/Jellyfin 实时播放会话 (/Sessions) 与未看完继续观看 (/Users/{uid}/Items/Resume)。
func (c *EmbyJellyfinClient) GetPlayingItems(ctx context.Context, limit int) ([]PlayingItem, error) {
	if limit <= 0 {
		limit = 12
	}
	out := make([]PlayingItem, 0, limit)
	seen := make(map[string]bool)

	// 1. 优先拉取实时正在播放会话
	var sessions []struct {
		UserName       string `json:"UserName"`
		NowPlayingItem *struct {
			ID                string            `json:"Id"`
			Name              string            `json:"Name"`
			Type              string            `json:"Type"`
			SeriesName        string            `json:"SeriesName"`
			SeriesID          string            `json:"SeriesId"`
			ProductionYear    int               `json:"ProductionYear"`
			ParentIndexNumber int               `json:"ParentIndexNumber"`
			IndexNumber       int               `json:"IndexNumber"`
			RunTimeTicks      int64             `json:"RunTimeTicks"`
			ProviderIds       map[string]string `json:"ProviderIds"`
		} `json:"NowPlayingItem"`
		PlayState *struct {
			PositionTicks int64 `json:"PositionTicks"`
		} `json:"PlayState"`
	}
	if _, err := c.doJSON(ctx, http.MethodGet, "/Sessions", nil, nil, &sessions); err == nil {
		for _, s := range sessions {
			it := s.NowPlayingItem
			if it == nil || it.ID == "" || seen[it.ID] {
				continue
			}
			seen[it.ID] = true
			pct := 0.0
			if it.RunTimeTicks > 0 && s.PlayState != nil && s.PlayState.PositionTicks > 0 {
				pct = float64(s.PlayState.PositionTicks) * 100.0 / float64(it.RunTimeTicks)
				if pct > 100 {
					pct = 100
				}
			}
			title := it.Name
			subtitle := ""
			imgID := it.ID
			if it.SeriesName != "" {
				title = it.SeriesName
				subtitle = fmt.Sprintf("S%02dE%02d · %s", it.ParentIndexNumber, it.IndexNumber, it.Name)
				if it.SeriesID != "" {
					imgID = it.SeriesID
				}
			}
			yr := ""
			if it.ProductionYear > 0 {
				yr = strconv.Itoa(it.ProductionYear)
			}
			tmdb, _ := strconv.Atoi(lookupProviderID(it.ProviderIds, "Tmdb"))
			out = append(out, PlayingItem{
				Server:     c.cfg.Name,
				ID:         it.ID,
				ImageID:    imgID,
				Type:       it.Type,
				Title:      title,
				Subtitle:   subtitle,
				Year:       yr,
				TMDBID:     tmdb,
				Season:     it.ParentIndexNumber,
				Episode:    it.IndexNumber,
				UserName:   s.UserName,
				Percent:    pct,
				IsLivePlay: true,
				PlayURL:    c.BuildPlayURL(it.ID),
			})
			if len(out) >= limit {
				return out, nil
			}
		}
	}

	// 2. 补充用户最近继续观看（Resume）
	uid, err := c.ensureUserID(ctx)
	if err != nil {
		return out, nil
	}
	q := url.Values{}
	q.Set("Limit", strconv.Itoa(limit))
	q.Set("Recursive", "true")
	q.Set("Fields", "ProviderIds,ProductionYear,Overview")
	q.Set("MediaTypes", "Video")
	var resumeResp struct {
		Items []struct {
			ID                string            `json:"Id"`
			Name              string            `json:"Name"`
			Type              string            `json:"Type"`
			SeriesName        string            `json:"SeriesName"`
			SeriesID          string            `json:"SeriesId"`
			ProductionYear    int               `json:"ProductionYear"`
			ParentIndexNumber int               `json:"ParentIndexNumber"`
			IndexNumber       int               `json:"IndexNumber"`
			ProviderIds       map[string]string `json:"ProviderIds"`
			UserData          struct {
				PlayedPercentage float64 `json:"PlayedPercentage"`
			} `json:"UserData"`
		} `json:"Items"`
	}
	if _, err := c.doJSON(ctx, http.MethodGet, "/Users/"+uid+"/Items/Resume", q, nil, &resumeResp); err == nil {
		for _, it := range resumeResp.Items {
			if it.ID == "" || seen[it.ID] {
				continue
			}
			seen[it.ID] = true
			title := it.Name
			subtitle := ""
			imgID := it.ID
			if it.SeriesName != "" {
				title = it.SeriesName
				subtitle = fmt.Sprintf("S%02dE%02d · %s", it.ParentIndexNumber, it.IndexNumber, it.Name)
				if it.SeriesID != "" {
					imgID = it.SeriesID
				}
			}
			yr := ""
			if it.ProductionYear > 0 {
				yr = strconv.Itoa(it.ProductionYear)
			}
			tmdb, _ := strconv.Atoi(lookupProviderID(it.ProviderIds, "Tmdb"))
			out = append(out, PlayingItem{
				Server:   c.cfg.Name,
				ID:       it.ID,
				ImageID:  imgID,
				Type:     it.Type,
				Title:    title,
				Subtitle: subtitle,
				Year:     yr,
				TMDBID:   tmdb,
				Season:   it.ParentIndexNumber,
				Episode:  it.IndexNumber,
				Percent:  it.UserData.PlayedPercentage,
				PlayURL:  c.BuildPlayURL(it.ID),
			})
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

// EmbyPluginInfo 描述 Emby 服务器已安装的插件元数据。
type EmbyPluginInfo struct {
	ID                    string `json:"Id"`
	Name                  string `json:"Name"`
	Version               string `json:"Version"`
	Description           string `json:"Description,omitempty"`
	ConfigurationFileName string `json:"ConfigurationFileName,omitempty"`
}

// ListPlugins 列出 Emby / Jellyfin 已安装的插件。
func (c *EmbyJellyfinClient) ListPlugins(ctx context.Context) ([]EmbyPluginInfo, error) {
	var out []EmbyPluginInfo
	if _, err := c.doJSON(ctx, http.MethodGet, "/Plugins", nil, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// GetPluginConfiguration 读取指定插件的 JSON 配置对象。
func (c *EmbyJellyfinClient) GetPluginConfiguration(ctx context.Context, pluginID string) (map[string]any, error) {
	id := strings.TrimSpace(pluginID)
	if id == "" {
		return nil, fmt.Errorf("pluginID 不能为空")
	}
	var out map[string]any
	if _, err := c.doJSON(ctx, http.MethodGet, "/Plugins/"+url.PathEscape(id)+"/Configuration", nil, nil, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = make(map[string]any)
	}
	return out, nil
}

// UpdatePluginConfiguration 将更新后的 JSON 配置对象写回指定插件。
func (c *EmbyJellyfinClient) UpdatePluginConfiguration(ctx context.Context, pluginID string, cfg map[string]any) error {
	id := strings.TrimSpace(pluginID)
	if id == "" {
		return fmt.Errorf("pluginID 不能为空")
	}
	_, err := c.doJSON(ctx, http.MethodPost, "/Plugins/"+url.PathEscape(id)+"/Configuration", nil, cfg, nil)
	return err
}
