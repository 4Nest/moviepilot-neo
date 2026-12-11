package mediaserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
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

	mu        sync.RWMutex
	sections  []PlexSection
	machineID string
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
