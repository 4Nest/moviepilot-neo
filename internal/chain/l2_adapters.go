package chain

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/downloader"
	"github.com/4Nest/moviepilot-neo-go/internal/metadata"
)

// ErrTorrentAlreadyInDownloader 表示种子已存在于目标下载器中。
// 订阅链路应据此补建在途租约并跳过重复广播「开始下载」通知；工作流链路则据此记为防重跳过。
var ErrTorrentAlreadyInDownloader = errors.New("种子已存在于下载器")

// ErrTorrentEpisodesAlreadyCovered 表示预拉取的 .torrent 真实视频文件集号均已在媒体库中存在，拒绝盲目推入下载器。
var ErrTorrentEpisodesAlreadyCovered = errors.New("种子内实际视频集号均已在媒体库覆盖，拦截误下")

// SubscribeDispatchMeta 经由 context 在 SubscribeChain 与 DownloaderDispatcher 间透传本次下单的集号与查重上下文
// （保持 SubscribeDownloadDispatcher 方法签名 100% 向后兼容）。
type SubscribeDispatchMeta struct {
	Episodes     []int
	IsSeasonPack bool
	MissingSet   map[int]bool
	CompletedSet map[int]bool
	BestVersion  bool
}

type subscribeDispatchMetaCtxKey struct{}

// WithSubscribeDispatchMeta 将订阅下单的集数和媒体库覆盖上下文附加至 ctx。
func WithSubscribeDispatchMeta(ctx context.Context, meta SubscribeDispatchMeta) context.Context {
	return context.WithValue(ctx, subscribeDispatchMetaCtxKey{}, meta)
}

// SubscribeDispatchMetaFromContext 读取订阅下单上下文（无则返回 nil）。
func SubscribeDispatchMetaFromContext(ctx context.Context) *SubscribeDispatchMeta {
	if ctx == nil {
		return nil
	}
	if meta, ok := ctx.Value(subscribeDispatchMetaCtxKey{}).(SubscribeDispatchMeta); ok {
		return &meta
	}
	return nil
}

// FormatEpisodesRange 将有序/无序集号列表格式化为标准紧凑文本（如 E08、E01-E24、E01-E03,E05）。
func FormatEpisodesRange(eps []int) string {
	if len(eps) == 0 {
		return ""
	}
	set := make(map[int]struct{}, len(eps))
	uniq := make([]int, 0, len(eps))
	for _, e := range eps {
		if e <= 0 {
			continue
		}
		if _, dup := set[e]; !dup {
			set[e] = struct{}{}
			uniq = append(uniq, e)
		}
	}
	if len(uniq) == 0 {
		return ""
	}
	sort.Ints(uniq)
	var ranges []string
	start, prev := uniq[0], uniq[0]
	flush := func(s, e int) {
		if s == e {
			ranges = append(ranges, fmt.Sprintf("E%02d", s))
		} else {
			ranges = append(ranges, fmt.Sprintf("E%02d-E%02d", s, e))
		}
	}
	for i := 1; i < len(uniq); i++ {
		if uniq[i] == prev+1 {
			prev = uniq[i]
			continue
		}
		flush(start, prev)
		start, prev = uniq[i], uniq[i]
	}
	flush(start, prev)
	if len(ranges) <= 3 {
		return strings.Join(ranges, ",")
	}
	return fmt.Sprintf("E%02d-E%02d", uniq[0], uniq[len(uniq)-1])
}

// MetadataAggregatorAdapter 将 L2 metadata.Aggregator 适配为 L3 chain.MetadataGateway。
type MetadataAggregatorAdapter struct {
	agg  *metadata.Aggregator
	tmdb *metadata.TMDBClient
}

// NewMetadataAggregatorAdapter 创建元数据聚合器适配器。
func NewMetadataAggregatorAdapter(agg *metadata.Aggregator, tmdb *metadata.TMDBClient) *MetadataAggregatorAdapter {
	return &MetadataAggregatorAdapter{agg: agg, tmdb: tmdb}
}

func (a *MetadataAggregatorAdapter) SearchMedia(ctx context.Context, keyword string, mtype domain.MediaType, page int) ([]domain.MediaInfo, error) {
	if a.tmdb != nil && a.tmdb.IsConfigured() {
		items, err := a.tmdb.Search(ctx, keyword, mtype, "", page)
		if (err != nil || len(items) == 0) && page <= 1 {
			for _, alt := range buildMediaSearchFallbacks(keyword) {
				if altItems, altErr := a.tmdb.Search(ctx, alt, mtype, "", page); altErr == nil && len(altItems) > 0 {
					items, err = altItems, nil
					break
				}
			}
		}
		if err == nil && len(items) > 0 {
			out := make([]domain.MediaInfo, 0, len(items))
			for _, it := range items {
				out = append(out, it.ToMediaInfo())
			}
			if page <= 1 && len(out) > 1 {
				rankMediaSearchItems(keyword, out)
			}
			return out, nil
		}
	}
	if a.agg == nil {
		return nil, nil
	}
	res, err := a.agg.Scrape(ctx, metadata.ScrapeQuery{Title: keyword, MediaType: mtype})
	if err != nil || res == nil || res.Media == nil {
		return nil, err
	}
	return []domain.MediaInfo{*res.Media}, nil
}

func (a *MetadataAggregatorAdapter) RecognizeMedia(ctx context.Context, parsed *domain.ParsedMedia) (*domain.MediaInfo, error) {
	if a.agg == nil || parsed == nil {
		return nil, nil
	}
	q := metadata.ScrapeQuery{
		Title:          firstNonEmptyStr(parsed.Title, parsed.CNName, parsed.ENName),
		CNName:         parsed.CNName,
		ENName:         parsed.ENName,
		SubtitleCNName: parsed.SubtitleCNName,
		OriginalTitle:  parsed.OriginalName,
		Year:           parsed.Year,
		MediaType:      parsed.Type,
		EpisodeGroup:   parsed.EpisodeGroup,
		RecognizeMode:  true,
	}
	if parsed.BeginSeason != nil {
		q.Season = *parsed.BeginSeason
	}
	if parsed.BeginEpisode != nil && *parsed.BeginEpisode > 0 {
		q.Episode = *parsed.BeginEpisode
	}
	if parsed.ExplicitTMDBID != nil {
		q.TMDBID = *parsed.ExplicitTMDBID
	}
	if parsed.ExplicitDoubanID != "" {
		q.DoubanID = parsed.ExplicitDoubanID
	}
	if parsed.ExplicitBangumiID != nil {
		q.BangumiID = *parsed.ExplicitBangumiID
	}
	if parsed.ExplicitAnilistID != nil {
		q.AniListID = *parsed.ExplicitAnilistID
	}
	res, err := a.agg.Scrape(ctx, q)
	if err != nil || res == nil {
		return nil, err
	}
	return res.Media, nil
}

func (a *MetadataAggregatorAdapter) GetMediaDetail(ctx context.Context, source string, mediaID string, mtype domain.MediaType) (*domain.MediaInfo, error) {
	if a.agg == nil {
		return nil, nil
	}
	q := metadata.ScrapeQuery{MediaType: mtype, IncludeCalendar: true}
	switch strings.ToLower(strings.TrimSpace(source)) {
	case metadata.SourceTMDB, "themoviedb", "tmdb_id":
		q.TMDBID, _ = strconv.Atoi(mediaID)
	case metadata.SourceDouban:
		q.DoubanID = mediaID
	case metadata.SourceTVDB:
		q.TVDBID = mediaID
	case metadata.SourceBangumi:
		q.BangumiID, _ = strconv.Atoi(mediaID)
	case metadata.SourceAniList:
		q.AniListID, _ = strconv.Atoi(mediaID)
	}
	res, err := a.agg.Scrape(ctx, q)
	if err != nil || res == nil {
		return nil, err
	}
	return res.Media, nil
}

func (a *MetadataAggregatorAdapter) GetEpisodeAirDates(ctx context.Context, tmdbID int, bangumiID int, season int, episodeGroup string) ([]EpisodeAirDate, error) {
	if a.agg == nil {
		return nil, nil
	}
	res, err := a.agg.Scrape(ctx, metadata.ScrapeQuery{
		MediaType:       domain.MediaTypeTV,
		TMDBID:          tmdbID,
		BangumiID:       bangumiID,
		Season:          season,
		EpisodeGroup:    episodeGroup,
		IncludeCalendar: true,
	})
	if err != nil || res == nil {
		return nil, err
	}
	out := make([]EpisodeAirDate, 0, len(res.Calendar))
	for _, ep := range res.Calendar {
		out = append(out, EpisodeAirDate{
			SeasonNumber:  ep.Season,
			EpisodeNumber: ep.Episode,
			Name:          ep.Name,
			AirDate:       ep.AirDate,
		})
	}
	return out, nil
}

func (a *MetadataAggregatorAdapter) GetEpisodeGroups(ctx context.Context, tmdbID int) ([]EpisodeGroupSummary, error) {
	if a.tmdb == nil || tmdbID <= 0 {
		return nil, nil
	}
	detail, err := a.tmdb.GetDetail(ctx, domain.MediaTypeTV, tmdbID, 0, "")
	if err != nil || detail == nil {
		return nil, err
	}
	out := make([]EpisodeGroupSummary, 0, len(detail.EpisodeGroups))
	for _, g := range detail.EpisodeGroups {
		out = append(out, EpisodeGroupSummary{
			ID:           g.ID,
			Name:         g.Name,
			Type:         g.Type,
			EpisodeCount: g.EpisodeCount,
			GroupCount:   g.GroupCount,
		})
	}
	return out, nil
}

func (a *MetadataAggregatorAdapter) Discover(ctx context.Context, provider string, category string, params map[string]string) ([]domain.MediaInfo, error) {
	if a.agg == nil {
		return nil, nil
	}
	req := metadata.DiscoverRequest{
		Category: category,
	}
	if strings.TrimSpace(provider) != "" {
		req.Sources = []string{strings.ToLower(strings.TrimSpace(provider))}
	}
	if p := params["page"]; p != "" {
		req.Page, _ = strconv.Atoi(p)
	}
	if mt := params["media_type"]; mt != "" {
		req.MediaType = domain.NormalizeMediaType(mt)
	}
	items, err := a.agg.Discover(ctx, req)
	if err != nil {
		return nil, err
	}
	out := make([]domain.MediaInfo, 0, len(items))
	for _, it := range items {
		out = append(out, it.ToMediaInfo())
	}
	return out, nil
}

// DownloaderDispatcherAdapter 将 L2 downloader.MultiManager 适配为 L3 chain.SubscribeDownloadDispatcher，
// 支持带站点 Cookie/UA 预拉取私有 PT .torrent 字节并自动落盘 downloadhistory 供下载管理与整理回消。
type DownloaderDispatcherAdapter struct {
	mgr                 *downloader.MultiManager
	db                  *db.DB
	httpClient          *http.Client
	logger              *slog.Logger
	recognizer          domain.MediaRecognizer
	downloadDirResolver func(ctx context.Context, sub *SubscribeRecord, tor domain.TorrentInfo) string
}

// NewDownloaderDispatcherAdapter 创建下载器多实例分发适配器。
func NewDownloaderDispatcherAdapter(mgr *downloader.MultiManager) *DownloaderDispatcherAdapter {
	return &DownloaderDispatcherAdapter{mgr: mgr}
}

// WithLogger 注入下载推送日志记录器。
func (d *DownloaderDispatcherAdapter) WithLogger(l *slog.Logger) *DownloaderDispatcherAdapter {
	d.logger = l
	return d
}

// WithHistoryDB 绑定数据库实例，使订阅自动下单成功后自动写入 downloadhistory 表。
func (d *DownloaderDispatcherAdapter) WithHistoryDB(database *db.DB) *DownloaderDispatcherAdapter {
	d.db = database
	return d
}

// WithHTTPClient 自定义用于预拉取 .torrent 的 HTTP 客户端（便于代理注入或单测）。
func (d *DownloaderDispatcherAdapter) WithHTTPClient(cli *http.Client) *DownloaderDispatcherAdapter {
	d.httpClient = cli
	return d
}

// WithDownloadDirResolver 注入基于 Directories 规则的下载目录解析器（当订阅未显式配置 save_path 且未命中 BT 默认路径时自动匹配 download_path）。
func (d *DownloaderDispatcherAdapter) WithDownloadDirResolver(fn func(ctx context.Context, sub *SubscribeRecord, tor domain.TorrentInfo) string) *DownloaderDispatcherAdapter {
	d.downloadDirResolver = fn
	return d
}

// WithRecognizer 注入词法识别引擎，用于在推送下载前解析 .torrent 真实视频文件集号及补全 downloadhistory.episodes。
func (d *DownloaderDispatcherAdapter) WithRecognizer(r domain.MediaRecognizer) *DownloaderDispatcherAdapter {
	d.recognizer = r
	return d
}

func (d *DownloaderDispatcherAdapter) fetchTorrentForSubscribe(ctx context.Context, tor domain.TorrentInfo) ([]byte, string, error) {
	uri := strings.TrimSpace(tor.Enclosure)
	if uri == "" {
		return nil, "", errors.New("种子下载链接为空")
	}
	var magnetRedirect string
	cli := d.httpClient
	if cli == nil {
		cli = &http.Client{
			Timeout: 20 * time.Second,
			CheckRedirect: func(req *http.Request, via []*http.Request) error {
				if strings.HasPrefix(strings.ToLower(req.URL.String()), "magnet:") {
					magnetRedirect = req.URL.String()
					return http.ErrUseLastResponse
				}
				if len(via) >= 6 {
					return errors.New("下载种子重定向次数过多")
				}
				return nil
			},
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, uri, nil)
	if err != nil {
		return nil, "", err
	}
	ua := strings.TrimSpace(tor.SiteUA)
	if ua == "" {
		ua = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	}
	req.Header.Set("User-Agent", ua)
	if cookie := strings.TrimSpace(tor.SiteCookie); cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	if ref := strings.TrimSpace(tor.PageURL); ref != "" {
		req.Header.Set("Referer", ref)
	}
	resp, err := cli.Do(req)
	if err != nil {
		if magnetRedirect != "" {
			return nil, magnetRedirect, nil
		}
		return nil, "", err
	}
	defer resp.Body.Close()
	if loc := strings.TrimSpace(resp.Header.Get("Location")); strings.HasPrefix(strings.ToLower(loc), "magnet:") {
		return nil, loc, nil
	}
	if magnetRedirect != "" {
		return nil, magnetRedirect, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("抓取种子返回 HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024*1024))
	if err != nil {
		return nil, "", err
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != 'd' {
		return nil, "", errors.New("抓取结果非有效 .torrent（可能站点未登录或被风控拦截）")
	}
	return data, "", nil
}

func (d *DownloaderDispatcherAdapter) DispatchDownload(ctx context.Context, sub *SubscribeRecord, tor domain.TorrentInfo, versionID string) (string, error) {
	if d.mgr == nil {
		return "", fmt.Errorf("MultiManager 未初始化")
	}
	// 先从数据库回补站点 Cookie/UA、站点专属下载器及公开 BT 属性（支持 ForceApproveCandidate 等脱敏决策卡场景）
	if d.db != nil && (tor.SiteID > 0 || strings.TrimSpace(tor.SiteDomain) != "" || strings.TrimSpace(tor.SiteName) != "") {
		if sites, serr := d.db.ListSites(ctx); serr == nil {
			for _, st := range sites {
				if (tor.SiteID > 0 && st.ID == tor.SiteID) ||
					(tor.SiteDomain != "" && strings.EqualFold(strings.TrimSpace(st.Domain), strings.TrimSpace(tor.SiteDomain))) ||
					(tor.SiteName != "" && strings.EqualFold(strings.TrimSpace(st.Name), strings.TrimSpace(tor.SiteName))) {
					if strings.TrimSpace(tor.SiteCookie) == "" && strings.TrimSpace(st.Cookie) != "" {
						tor.SiteCookie = st.Cookie
					}
					if strings.TrimSpace(tor.SiteUA) == "" && strings.TrimSpace(st.UA) != "" {
						tor.SiteUA = st.UA
					}
					if strings.TrimSpace(tor.SiteDownloader) == "" && strings.TrimSpace(st.Downloader) != "" {
						tor.SiteDownloader = strings.TrimSpace(st.Downloader)
					}
					if st.Public != 0 {
						tor.SitePublic = true
					}
					break
				}
			}
		}
	}

	explicitDL := ""
	savePath := ""
	if sub != nil {
		explicitDL = strings.TrimSpace(sub.Downloader)
		savePath = strings.TrimSpace(sub.SavePath)
	}
	// 严格按优先级路由：显式指定 > 站点绑定下载器 > 公开 BT 站 bt_default (+bt_save_path) > 系统 default=true 默认下载器
	dlName, btSavePath := d.mgr.ResolveTarget(explicitDL, tor.SiteDownloader, tor.SitePublic)
	if savePath == "" && btSavePath != "" {
		savePath = btSavePath
	}
	if savePath == "" && d.downloadDirResolver != nil {
		savePath = strings.TrimSpace(d.downloadDirResolver(ctx, sub, tor))
	}
	drv, err := d.mgr.Get(dlName)
	if err != nil {
		return "", err
	}
	var extraTags []string
	if versionID != "" && versionID != "default" {
		extraTags = append(extraTags, "ver:"+versionID)
	}
	mergedTags := d.mgr.MergeTorrentTags(extraTags)
	if len(mergedTags) == 0 && len(d.mgr.RequiredTags()) == 0 {
		// 兼容未通过 app 装配 TORRENT_TAG 的独立单测上下文
		mergedTags = append([]string{downloader.DefaultTorrentTag}, extraTags...)
	}
	opts := downloader.AddOptions{
		SavePath: savePath,
		Cookie:   tor.SiteCookie,
		Tags:     mergedTags,
	}
	enc := strings.TrimSpace(tor.Enclosure)
	var prefetchErr error
	if strings.HasPrefix(strings.ToLower(enc), "magnet:") {
		opts.Magnet = enc
	} else if strings.HasPrefix(strings.ToLower(enc), "http://") || strings.HasPrefix(strings.ToLower(enc), "https://") {
		tBytes, magnetRedir, ferr := d.fetchTorrentForSubscribe(ctx, tor)
		if ferr != nil {
			prefetchErr = ferr
			if d.logger != nil {
				var subID int64
				if sub != nil {
					subID = sub.ID
				}
				d.logger.WarnContext(ctx, "预拉取种子文件失败", "sub_id", subID, "site", tor.SiteName, "title", tor.Title, "error", ferr.Error())
			}
			// 私有站（带 Cookie）拉取到 HTML/鉴权失败时直接报错，防止把假 HTML 推给下载器；无 Cookie 公开直链允许回退交由下载器直拉
			if strings.TrimSpace(tor.SiteCookie) != "" {
				return "", ferr
			}
			opts.URL = enc
		} else if magnetRedir != "" {
			opts.Magnet = magnetRedir
		} else if len(tBytes) > 0 {
			opts.TorrentBytes = tBytes
			fname := strings.TrimSpace(tor.Title)
			if fname == "" {
				fname = "subscribe.torrent"
			}
			if !strings.HasSuffix(strings.ToLower(fname), ".torrent") {
				fname += ".torrent"
			}
			opts.FileName = fname
		} else {
			opts.URL = enc
		}
	} else {
		opts.URL = enc
	}
	preHash, _ := downloader.ExtractInfoHash(opts.TorrentBytes, firstNonEmptyStr(opts.Magnet, opts.URL))
	preHash = strings.ToLower(strings.TrimSpace(firstNonEmptyStr(preHash, tor.InfoHash)))
	if d.db != nil && sub != nil && sub.TMDBID > 0 && preHash != "" {
		if conflict, conflictTMDB, cerr := hasDownloadHashConflictForOtherTMDB(ctx, d.db, preHash, sub.TMDBID); cerr == nil && conflict {
			if d.logger != nil {
				d.logger.WarnContext(ctx, "预拉取种子命中跨作品 info_hash 冲突，拒绝推入下载器",
					"sub_id", sub.ID,
					"tmdb_id", sub.TMDBID,
					"conflict_tmdb_id", conflictTMDB,
					"hash", preHash,
					"title", tor.Title,
				)
			}
			return "", fmt.Errorf("info_hash %s 已归属另一作品 (tmdb-%d)，拒绝跨作品复下", preHash, conflictTMDB)
		}
	}

	// 推送下载器前的历史成功整理查重 + .torrent 真实视频文件集数核验（终极防误下护栏）：
	// 1. 非洗版订阅若 info_hash 已存在成功整理记录（与 transfer_wiring.HasHandledTransferByHash 对齐），
	//    直接拦截重复推送与「开始下载」通知，杜绝“推完下完却被整理静默跳过”的死循环。
	// 2. 对剧集订阅解析 .torrent 内真实视频文件清单，防止裸季号种子（如 `S01` 实为单集 `S01E18.mkv`）绕过媒体库已入库查重。
	dispatchMeta := SubscribeDispatchMetaFromContext(ctx)
	if d.db != nil && preHash != "" && (dispatchMeta == nil || !dispatchMeta.BestVersion) {
		if done, herr := d.db.HasSuccessfulTransferByHash(ctx, preHash); herr == nil && done {
			if d.logger != nil {
				var subID int64
				var subName string
				if sub != nil {
					subID = sub.ID
					subName = sub.Name
				}
				d.logger.InfoContext(ctx, "预拉取种子 info_hash 已存在成功整理历史，拦截重复下载与通知",
					"sub_id", subID,
					"name", subName,
					"hash", preHash,
					"site", tor.SiteName,
					"title", tor.Title,
				)
			}
			return "", fmt.Errorf("%w: info_hash %s 已整理入库", ErrTorrentEpisodesAlreadyCovered, preHash)
		}
	}
	var torrentFileEpisodes []int
	if sub != nil && sub.Type == domain.MediaTypeTV && len(opts.TorrentBytes) > 0 {
		torrentFileEpisodes = extractTVEpisodesFromTorrentBytes(ctx, opts.TorrentBytes, sub, d.recognizer)
		if len(torrentFileEpisodes) > 0 && dispatchMeta != nil && !dispatchMeta.BestVersion && len(dispatchMeta.CompletedSet) > 0 {
			allCovered := true
			for _, ep := range torrentFileEpisodes {
				if dispatchMeta.MissingSet[ep] || !dispatchMeta.CompletedSet[ep] {
					allCovered = false
					break
				}
			}
			if allCovered {
				if d.logger != nil {
					d.logger.InfoContext(ctx, "预拉取 .torrent 真实视频集号已全部在媒体库中存在，拦截误下",
						"sub_id", sub.ID,
						"name", sub.Name,
						"season", sub.Season,
						"actual_episodes", FormatEpisodesRange(torrentFileEpisodes),
						"site", tor.SiteName,
						"title", tor.Title,
					)
				}
				return "", fmt.Errorf("%w: %s", ErrTorrentEpisodesAlreadyCovered, FormatEpisodesRange(torrentFileEpisodes))
			}
		}
	}

	res, err := drv.AddTorrent(ctx, opts)
	if err != nil {
		if d.logger != nil {
			var subID int64
			if sub != nil {
				subID = sub.ID
			}
			d.logger.WarnContext(ctx, "推送种子到下载器失败", "sub_id", subID, "downloader", dlName, "site", tor.SiteName, "title", tor.Title, "error", err.Error())
		}
		return "", err
	}
	dlHash := strings.ToLower(strings.TrimSpace(firstNonEmptyStr(res.Hash, preHash)))
	if dlHash == "" && prefetchErr != nil {
		return "", prefetchErr
	}
	if res != nil && res.AlreadyExists && dlHash != "" && len(opts.Tags) > 0 {
		_ = drv.SetTorrentTags(ctx, []string{dlHash}, opts.Tags, true)
	}
	if d.logger != nil {
		var subID int64
		if sub != nil {
			subID = sub.ID
		}
		if res != nil && res.AlreadyExists {
			d.logger.DebugContext(ctx, "种子已存在于下载器（跳过重复推送）",
				"sub_id", subID,
				"downloader", dlName,
				"site", tor.SiteName,
				"title", tor.Title,
				"hash", dlHash,
				"save_path", savePath,
			)
		} else {
			d.logger.InfoContext(ctx, "已推送订阅种子到下载器",
				"sub_id", subID,
				"downloader", dlName,
				"site", tor.SiteName,
				"title", tor.Title,
				"hash", dlHash,
				"save_path", savePath,
				"uploaded_torrent_bytes", len(opts.TorrentBytes),
			)
		}
	}

	// 写入存量 downloadhistory，确保下载管理海报、集数展示与下载完成整理精准关联 tmdbid；
	// 若种子已存在于下载器且 downloadhistory 已有该 hash 记录，跳过重复插入（若旧记录缺 episodes 则原地补填）。
	if d.db != nil && sub != nil {
		seasonsStr := ""
		episodesStr := ""
		if sub.Type == domain.MediaTypeTV {
			if sub.Season > 0 {
				seasonsStr = fmt.Sprintf("S%02d", sub.Season)
			}
			var finalEps []int
			switch {
			case len(torrentFileEpisodes) > 0:
				finalEps = torrentFileEpisodes
			case dispatchMeta != nil && len(dispatchMeta.Episodes) > 0:
				finalEps = dispatchMeta.Episodes
			default:
				finalEps = parseEpisodesFallbackForHistory(ctx, d.recognizer, tor.Title, tor.Description)
			}
			episodesStr = FormatEpisodesRange(finalEps)
		}
		skipHistInsert := false
		if res != nil && res.AlreadyExists && dlHash != "" {
			if existingHist, herr := d.db.GetDownloadHistoryByHashes(ctx, []string{dlHash}); herr == nil {
				if row, found := existingHist[strings.ToLower(dlHash)]; found {
					skipHistInsert = true
					if strings.TrimSpace(row.Episodes) == "" && episodesStr != "" && row.ID > 0 {
						useSeasons := strings.TrimSpace(row.Seasons)
						if useSeasons == "" {
							useSeasons = seasonsStr
						}
						_ = d.db.UpdateDownloadHistorySeasonEpisodes(ctx, row.ID, useSeasons, episodesStr)
					}
				}
			}
		}
		if !skipHistInsert {
			histPath := savePath
			if histPath == "" {
				histPath = "/"
			}
			img := strings.TrimSpace(sub.Backdrop)
			if img == "" {
				img = strings.TrimSpace(sub.Poster)
			}
			_, _ = d.db.InsertDownloadHistory(ctx, &db.DownloadHistoryRow{
				Path:               histPath,
				Type:               string(sub.Type),
				Title:              sub.Name,
				Year:               sub.Year,
				TMDBID:             sub.TMDBID,
				Seasons:            seasonsStr,
				Episodes:           episodesStr,
				Image:              img,
				Poster:             strings.TrimSpace(sub.Poster),
				Downloader:         dlName,
				DownloadHash:       dlHash,
				TorrentName:        firstNonEmptyStr(tor.Title, res.Name),
				TorrentDescription: tor.Description,
				TorrentSite:        tor.SiteName,
				Username:           sub.Username,
				Channel:            "Subscribe",
			})
		}
	}
	if res != nil && res.AlreadyExists {
		return dlHash, ErrTorrentAlreadyInDownloader
	}
	return dlHash, nil
}

var (
	torrentVideoExts = map[string]bool{
		".mkv": true, ".mp4": true, ".ts": true, ".m2ts": true, ".avi": true,
		".mov": true, ".wmv": true, ".flv": true, ".webm": true, ".rmvb": true, ".m4v": true,
	}
	reQuickFileSeasonEp = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])S(\d{1,2})E(\d{1,4})(?:[-~]E?(\d{1,4}))?(?:$|[^A-Za-z0-9])`)
	reQuickFileEpOnly   = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:EP|E)(\d{1,4})(?:[-~](?:EP|E)?(\d{1,4}))?(?:$|[^A-Za-z0-9])`)
)

func extractTVEpisodesFromTorrentBytes(ctx context.Context, torrentBytes []byte, sub *SubscribeRecord, rec domain.MediaRecognizer) []int {
	files, err := downloader.ExtractTorrentFiles(torrentBytes)
	if err != nil || len(files) == 0 {
		return nil
	}
	epSet := make(map[int]struct{})
	addEp := func(ep int) {
		if ep > 0 && ep <= 3000 {
			epSet[ep] = struct{}{}
		}
	}
	for _, f := range files {
		ext := strings.ToLower(path.Ext(f.Path))
		if !torrentVideoExts[ext] {
			continue
		}
		lowPath := strings.ToLower(f.Path)
		if strings.Contains(lowPath, "/sample/") || strings.HasPrefix(strings.ToLower(path.Base(f.Path)), "sample") {
			continue
		}
		// 跳过明显过小的预告/花絮片头（当种子内有多文件且总文件大于 20MB 时）
		if len(files) > 1 && f.Size > 0 && f.Size < 5*1024*1024 {
			continue
		}
		baseName := path.Base(f.Path)
		var parsed *domain.ParsedMedia
		if rec != nil {
			parsed, _ = rec.Parse(ctx, f.Path, "", nil, true)
		}
		if parsed != nil {
			if sub != nil && sub.Season > 0 && parsed.BeginSeason != nil && *parsed.BeginSeason != sub.Season {
				continue
			}
			if len(parsed.EpisodeList) > 0 {
				for _, e := range parsed.EpisodeList {
					addEp(e)
				}
				continue
			}
			if parsed.BeginEpisode != nil && *parsed.BeginEpisode > 0 {
				b := *parsed.BeginEpisode
				e := b
				if parsed.EndEpisode != nil && *parsed.EndEpisode >= b && *parsed.EndEpisode-b <= 200 {
					e = *parsed.EndEpisode
				}
				for i := b; i <= e; i++ {
					addEp(i)
				}
				continue
			}
		}
		if m := reQuickFileSeasonEp.FindStringSubmatch(baseName); len(m) >= 3 {
			sNum, _ := strconv.Atoi(m[1])
			if sub != nil && sub.Season > 0 && sNum != sub.Season {
				continue
			}
			b, _ := strconv.Atoi(m[2])
			e := b
			if m[3] != "" {
				if e2, err := strconv.Atoi(m[3]); err == nil && e2 >= b && e2-b <= 200 {
					e = e2
				}
			}
			for i := b; i <= e; i++ {
				addEp(i)
			}
			continue
		}
		if m := reQuickFileEpOnly.FindStringSubmatch(baseName); len(m) >= 2 {
			b, _ := strconv.Atoi(m[1])
			e := b
			if m[2] != "" {
				if e2, err := strconv.Atoi(m[2]); err == nil && e2 >= b && e2-b <= 200 {
					e = e2
				}
			}
			for i := b; i <= e; i++ {
				addEp(i)
			}
		}
	}
	if len(epSet) == 0 {
		return nil
	}
	out := make([]int, 0, len(epSet))
	for ep := range epSet {
		out = append(out, ep)
	}
	sort.Ints(out)
	if sub != nil && strings.TrimSpace(sub.EpisodeOffset) != "" {
		out = applyEpisodeOffset(sub.EpisodeOffset, out)
	}
	return out
}

func parseEpisodesFallbackForHistory(ctx context.Context, rec domain.MediaRecognizer, title, desc string) []int {
	if rec == nil || strings.TrimSpace(title) == "" {
		return nil
	}
	pm, err := rec.Parse(ctx, title, desc, nil, false)
	if err != nil || pm == nil {
		return nil
	}
	if len(pm.EpisodeList) > 0 {
		return pm.EpisodeList
	}
	if pm.BeginEpisode != nil && *pm.BeginEpisode > 0 {
		b := *pm.BeginEpisode
		e := b
		if pm.EndEpisode != nil && *pm.EndEpisode >= b && *pm.EndEpisode-b <= 500 {
			e = *pm.EndEpisode
		}
		out := make([]int, 0, e-b+1)
		for i := b; i <= e; i++ {
			out = append(out, i)
		}
		return out
	}
	if pm.TotalEpisode > 0 && pm.TotalEpisode <= 500 {
		out := make([]int, 0, pm.TotalEpisode)
		for i := 1; i <= pm.TotalEpisode; i++ {
			out = append(out, i)
		}
		return out
	}
	return nil
}

func (d *DownloaderDispatcherAdapter) CancelDownload(ctx context.Context, downloaderName, downloadHash string, deleteFiles bool) error {
	if d.mgr == nil || strings.TrimSpace(downloadHash) == "" {
		return nil
	}
	drv, err := d.mgr.Get(downloaderName)
	if err != nil {
		return err
	}
	_, err = drv.RemoveTorrents(ctx, []string{downloadHash}, deleteFiles)
	return err
}

func (d *DownloaderDispatcherAdapter) ListActiveDownloads(ctx context.Context) ([]StalledDownloadItem, error) {
	if d.mgr == nil {
		return nil, nil
	}
	var out []StalledDownloadItem
	for _, name := range d.mgr.ListNames() {
		items, err := d.mgr.ListTorrents(ctx, name, downloader.ListFilter{
			Tags: d.mgr.RequiredTags(),
		})
		if err != nil {
			continue
		}
		for _, it := range items {
			if it.IsCompleted {
				continue
			}
			var addedAt time.Time
			if it.AddedOn > 0 {
				addedAt = time.Unix(it.AddedOn, 0).UTC()
			}
			out = append(out, StalledDownloadItem{
				Downloader:   name,
				DownloadHash: strings.ToLower(strings.TrimSpace(it.Hash)),
				Title:        it.Name,
				Progress:     it.Progress / 100.0,
				AddedAt:      addedAt,
				State:        it.State,
			})
		}
	}
	return out, nil
}

func toIntAny(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case string:
		i, _ := strconv.Atoi(x)
		return i
	}
	return 0
}

func buildMediaSearchFallbacks(keyword string) []string {
	kw := strings.TrimSpace(keyword)
	if kw == "" {
		return nil
	}
	var out []string
	seen := map[string]bool{strings.ToLower(kw): true}
	add := func(cand string) {
		cand = strings.TrimSpace(cand)
		if len([]rune(cand)) < 2 {
			return
		}
		low := strings.ToLower(cand)
		if !seen[low] {
			seen[low] = true
			out = append(out, cand)
		}
	}

	// 1. 逗号/冒号/竖线/ampersand 等复合长副标题优先截断主标题重试
	for _, sep := range []string{"，", ",", "&", "＆", "：", ":", " / ", "/"} {
		if idx := strings.Index(kw, sep); idx > 0 {
			add(kw[:idx])
		}
	}

	// 2. 混合拉丁字母 + CJK（如 "Biong Biong 地球娱乐室"）拆出纯 CJK 主段与 ASCII 前缀
	var asciiBuf, cjkBuf strings.Builder
	for _, r := range kw {
		if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) || unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
			cjkBuf.WriteRune(r)
		} else if r <= unicode.MaxASCII {
			asciiBuf.WriteRune(r)
		}
	}
	cjkPart := strings.TrimSpace(cjkBuf.String())
	asciiPart := strings.TrimSpace(asciiBuf.String())
	if cjkPart != "" && asciiPart != "" {
		add(cjkPart)
		// 对 CJK 部分进一步按空格拆分首个高辨识词组（如 "物语系列"）
		if fields := strings.Fields(kw); len(fields) > 1 {
			for _, f := range fields {
				for _, r := range f {
					if unicode.Is(unicode.Han, r) {
						add(f)
						break
					}
				}
			}
		}
		add(asciiPart)
	}
	return out
}

func normalizeMediaTitleForRank(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func rankMediaSearchItems(keyword string, items []domain.MediaInfo) {
	normKW := normalizeMediaTitleForRank(keyword)
	if normKW == "" || len(items) < 2 {
		return
	}
	scoreItem := func(it domain.MediaInfo) float64 {
		bestTitleScore := 0.0
		for _, rawTitle := range []string{it.Title, it.OriginalTitle, it.EnTitle} {
			nt := normalizeMediaTitleForRank(rawTitle)
			if nt == "" {
				continue
			}
			switch {
			case nt == normKW:
				if bestTitleScore < 1000 {
					bestTitleScore = 1000
				}
			case strings.HasPrefix(nt, normKW):
				if bestTitleScore < 200 {
					bestTitleScore = 200
				}
			case strings.Contains(nt, normKW):
				if bestTitleScore < 80 {
					bestTitleScore = 80
				}
			}
		}
		vc := it.VoteCount
		if vc < 0 {
			vc = 0
		}
		pop := math.Log10(float64(vc)+1.0)*50.0 + it.VoteAverage*5.0
		return bestTitleScore + pop
	}
	sort.SliceStable(items, func(i, j int) bool {
		return scoreItem(items[i]) > scoreItem(items[j])
	})
}
