package api

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/chain"
	"github.com/4Nest/moviepilot-neo-go/internal/cloud115"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/downloader"
	"github.com/4Nest/moviepilot-neo-go/internal/indexer"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
	"github.com/4Nest/moviepilot-neo-go/internal/mediaserver"
	"github.com/4Nest/moviepilot-neo-go/internal/metadata"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
	"github.com/4Nest/moviepilot-neo-go/internal/scheduler"
)

func (s *Server) registerTransferAndDownloadRoutes() {
	// /api/v1/download/*
	s.mux.HandleFunc("GET /api/v1/download", s.RequireAdmin(s.handleListDownloads))
	s.mux.HandleFunc("GET /api/v1/download/{$}", s.RequireAdmin(s.handleListDownloads))
	s.mux.HandleFunc("POST /api/v1/download", s.RequireAdmin(s.handleAddDownload))
	s.mux.HandleFunc("POST /api/v1/download/{$}", s.RequireAdmin(s.handleAddDownload))
	s.mux.HandleFunc("POST /api/v1/download/add", s.RequireAdmin(s.handleAddDownload))
	s.mux.HandleFunc("GET /api/v1/download/clients", s.RequireAdmin(s.handleDownloadClients))
	s.mux.HandleFunc("GET /api/v1/download/paths", s.RequireAdmin(s.handleDownloadPaths))
	s.mux.HandleFunc("GET /api/v1/download/test", s.RequireAdmin(s.handleTestDownloadClient))
	s.mux.HandleFunc("GET /api/v1/download/start/{hash}", s.RequireAdmin(s.handleStartDownload))
	s.mux.HandleFunc("GET /api/v1/download/stop/{hash}", s.RequireAdmin(s.handleStopDownload))
	s.mux.HandleFunc("DELETE /api/v1/download/{hash}", s.RequireAdmin(s.handleDeleteDownload))

	// /api/v1/transfer/*
	s.mux.HandleFunc("POST /api/v1/transfer/manual", s.RequireAdmin(s.handleManualTransfer))
	s.mux.HandleFunc("GET /api/v1/transfer/queue", s.RequireAdmin(s.handleTransferQueue))
	s.mux.HandleFunc("POST /api/v1/transfer/queue/force-upload", s.RequireAdmin(s.handleTransferQueueForceUpload))
	s.mux.HandleFunc("POST /api/v1/transfer/queue/cancel", s.RequireAdmin(s.handleTransferQueueCancel))
	// 同时兼容老 MP 下载完成回调 GET /api/v1/transfer/now?token=<API_TOKEN> 与现代前端 POST 触发
	s.mux.HandleFunc("GET /api/v1/transfer/now", s.RequireAdmin(s.handleTransferNow))
	s.mux.HandleFunc("POST /api/v1/transfer/now", s.RequireAdmin(s.handleTransferNow))
	s.mux.HandleFunc("GET /api/v1/transfer/name", s.RequireUser(s.handleTransferNamePreview))

	// /api/v1/cloud115/upload-policy（115 秒传与上传策略配置）
	s.mux.HandleFunc("GET /api/v1/cloud115/upload-policy", s.RequireAdmin(s.handleGetCloud115UploadPolicy))
	s.mux.HandleFunc("PUT /api/v1/cloud115/upload-policy", s.RequireAdmin(s.handleSaveCloud115UploadPolicy))
	s.mux.HandleFunc("POST /api/v1/cloud115/upload-policy", s.RequireAdmin(s.handleSaveCloud115UploadPolicy))

	// /api/v1/history/*
	s.mux.HandleFunc("GET /api/v1/history/transfer", s.RequireAdmin(s.handleHistoryTransferList))
	s.mux.HandleFunc("DELETE /api/v1/history/transfer", s.RequireAdmin(s.handleHistoryTransferDelete))
	s.mux.HandleFunc("DELETE /api/v1/history/empty/transfer", s.RequireAdmin(s.handleHistoryTransferEmpty))
	s.mux.HandleFunc("GET /api/v1/history/download", s.RequireAdmin(s.handleHistoryDownloadList))
	s.mux.HandleFunc("DELETE /api/v1/history/download", s.RequireAdmin(s.handleHistoryDownloadDelete))

	// /api/v1/storage/*
	s.mux.HandleFunc("POST /api/v1/storage/list", s.RequireAdmin(s.handleStorageList))
	s.mux.HandleFunc("POST /api/v1/storage/mkdir", s.RequireAdmin(s.handleStorageMkdir))
	s.mux.HandleFunc("POST /api/v1/storage/delete", s.RequireAdmin(s.handleStorageDelete))
	s.mux.HandleFunc("POST /api/v1/storage/rename", s.RequireAdmin(s.handleStorageRename))
	s.mux.HandleFunc("GET /api/v1/storage/usage/{name}", s.RequireAdmin(s.handleStorageUsage))

	// /api/v1/mediaserver/*
	s.mux.HandleFunc("GET /api/v1/mediaserver/exists", s.RequireUser(s.handleMediaServerExists))
	s.mux.HandleFunc("GET /api/v1/mediaserver/play/{itemid}", s.RequireUser(s.handleMediaServerPlayURL))
	s.mux.HandleFunc("GET /api/v1/mediaserver/latest", s.RequireUser(s.handleMediaServerLatest))
	s.mux.HandleFunc("GET /api/v1/mediaserver/playing", s.RequireUser(s.handleMediaServerPlaying))
	s.mux.HandleFunc("GET /api/v1/mediaserver/library", s.RequireUser(s.handleMediaServerLibrary))
	s.mux.HandleFunc("GET /api/v1/mediaserver/image/{item_id}", s.RequireResourceUser(s.handleMediaServerImageProxy))
	s.mux.HandleFunc("POST /api/v1/mediaserver/refresh", s.RequireAdmin(s.handleMediaServerRefresh))
}

// ==================== /api/v1/download/* ====================

type downloadMediaOverlay struct {
	TMDBID        int
	Type          string
	Title         string
	Year          string
	Season        string
	Episode       string
	SeasonEpisode string
	Poster        string
	Backdrop      string
	SiteName      string
}

func (s *Server) resolveDownloadMediaOverlay(ctx context.Context, dlName, hash, torrentName string, histMap map[string]db.DownloadHistoryRow) *downloadMediaOverlay {
	normHash := strings.ToLower(strings.TrimSpace(hash))

	// 1. 优先复用 downloadhistory 真实记录（1:1 对齐老 Neo _attach_download_history）
	if h, ok := histMap[normHash]; ok {
		poster := strings.TrimSpace(h.Poster)
		backdrop := strings.TrimSpace(h.Image)
		if poster == "" && backdrop != "" {
			poster = backdrop
		}
		// 存量历史记录若缺海报且有 TMDBID，自动刮削补齐一次并回写数据库（加缓存防 5s 轮询刷接口）
		if poster == "" && h.TMDBID > 0 && s.deps.Metadata != nil {
			cacheKey := fmt.Sprintf("dl_poster:%s:%d", h.Type, h.TMDBID)
			if s.deps.Cache != nil {
				if cached, hit := s.deps.Cache.Get(cacheKey); hit {
					if pair, ok := cached.([2]string); ok {
						poster = pair[0]
						backdrop = pair[1]
					}
				}
			}
			if poster == "" {
				qCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
				res, err := s.deps.Metadata.Scrape(qCtx, metadata.ScrapeQuery{
					TMDBID:    h.TMDBID,
					MediaType: domain.NormalizeMediaType(h.Type),
				})
				cancel()
				if err == nil && res != nil && res.Media != nil {
					poster = strings.TrimSpace(res.Media.PosterPath)
					backdrop = strings.TrimSpace(res.Media.BackdropPath)
					if backdrop == "" {
						backdrop = poster
					}
					if s.deps.Cache != nil {
						s.deps.Cache.Set(cacheKey, [2]string{poster, backdrop}, 30*time.Minute)
					}
					if poster != "" && s.deps.DB != nil && h.ID > 0 {
						_ = s.deps.DB.UpdateDownloadHistoryImages(ctx, h.ID, backdrop, poster)
					}
				} else if s.deps.Cache != nil {
					s.deps.Cache.Set(cacheKey, [2]string{"", ""}, 5*time.Minute)
				}
			}
		}

		seasonStr := strings.TrimSpace(h.Seasons)
		epStr := strings.TrimSpace(h.Episodes)
		isTV := domain.NormalizeMediaType(h.Type) == domain.MediaTypeTV || seasonStr != ""
		if isTV && epStr == "" {
			// 回退 1：从存量历史的种子名+副标题重新词法解析集号（修复历史订阅漏落盘 episodes）
			candTitle := strings.TrimSpace(h.TorrentName)
			if candTitle == "" {
				candTitle = strings.TrimSpace(torrentName)
			}
			if candTitle != "" && s.deps.Recognizer != nil {
				if pm, perr := s.deps.Recognizer.Parse(ctx, candTitle, h.TorrentDescription, nil, false); perr == nil && pm != nil {
					pS, pE := formatParsedSeasonEpisodes(pm)
					if seasonStr == "" && pS != "" {
						seasonStr = pS
					}
					if pE != "" {
						epStr = pE
					}
				}
			}
			// 回退 2：对裸季号（如 `S01`）活跃下载任务，查询下载器内选中的视频文件清单实时推导精确集号（带 5 分钟缓存）
			if epStr == "" && dlName != "" && normHash != "" {
				fS, fE := s.inferSeasonEpisodesFromDownloaderFiles(ctx, dlName, normHash, seasonStr)
				if seasonStr == "" && fS != "" {
					seasonStr = fS
				}
				if fE != "" {
					epStr = fE
				}
			}
			// 补全成功后回写 downloadhistory，后续刷新零额外开销
			if epStr != "" && s.deps.DB != nil && h.ID > 0 {
				_ = s.deps.DB.UpdateDownloadHistorySeasonEpisodes(ctx, h.ID, seasonStr, epStr)
			}
		}

		se := strings.TrimSpace(seasonStr + " " + epStr)
		return &downloadMediaOverlay{
			TMDBID:        h.TMDBID,
			Type:          h.Type,
			Title:         h.Title,
			Year:          h.Year,
			Season:        seasonStr,
			Episode:       epStr,
			SeasonEpisode: se,
			Poster:        poster,
			Backdrop:      backdrop,
			SiteName:      h.TorrentSite,
		}
	}

	// 2. 不在 downloadhistory（如用户手动加入下载器的外部任务）：按 hash 缓存 30 分钟即时识别媒体与海报
	cacheKey := "dl_recog:" + normHash
	if normHash != "" && s.deps.Cache != nil {
		if cached, hit := s.deps.Cache.Get(cacheKey); hit {
			if ov, ok := cached.(*downloadMediaOverlay); ok {
				if ov != nil && domain.NormalizeMediaType(ov.Type) == domain.MediaTypeTV && ov.Episode == "" && dlName != "" && normHash != "" {
					if fS, fE := s.inferSeasonEpisodesFromDownloaderFiles(ctx, dlName, normHash, ov.Season); fE != "" {
						cp := *ov
						if cp.Season == "" && fS != "" {
							cp.Season = fS
						}
						cp.Episode = fE
						cp.SeasonEpisode = strings.TrimSpace(cp.Season + " " + cp.Episode)
						s.deps.Cache.Set(cacheKey, &cp, 30*time.Minute)
						return &cp
					}
				}
				return ov
			}
		}
	}
	if strings.TrimSpace(torrentName) == "" {
		return nil
	}
	var parsed *domain.ParsedMedia
	var media *domain.MediaInfo
	if s.deps.MediaChain != nil {
		qCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		parsed, media, _ = s.deps.MediaChain.Recognize(qCtx, torrentName, "", nil, false)
		cancel()
	} else if s.deps.Recognizer != nil {
		parsed, _ = s.deps.Recognizer.Parse(ctx, torrentName, "", nil, false)
	}
	seasonStr, epStr := formatParsedSeasonEpisodes(parsed)
	var ov *downloadMediaOverlay
	if media != nil && strings.TrimSpace(media.Title) != "" {
		if media.Type == domain.MediaTypeTV && epStr == "" && dlName != "" && normHash != "" {
			if fS, fE := s.inferSeasonEpisodesFromDownloaderFiles(ctx, dlName, normHash, seasonStr); fE != "" {
				if seasonStr == "" && fS != "" {
					seasonStr = fS
				}
				epStr = fE
			}
		}
		ov = &downloadMediaOverlay{
			TMDBID:        media.TMDBID,
			Type:          string(media.Type),
			Title:         media.Title,
			Year:          media.Year,
			Season:        seasonStr,
			Episode:       epStr,
			SeasonEpisode: strings.TrimSpace(seasonStr + " " + epStr),
			Poster:        strings.TrimSpace(media.PosterPath),
			Backdrop:      strings.TrimSpace(media.BackdropPath),
		}
	} else if parsed != nil && strings.TrimSpace(parsed.Title) != "" {
		if parsed.Type == domain.MediaTypeTV && epStr == "" && dlName != "" && normHash != "" {
			if fS, fE := s.inferSeasonEpisodesFromDownloaderFiles(ctx, dlName, normHash, seasonStr); fE != "" {
				if seasonStr == "" && fS != "" {
					seasonStr = fS
				}
				epStr = fE
			}
		}
		ov = &downloadMediaOverlay{
			Type:          string(parsed.Type),
			Title:         parsed.Title,
			Year:          parsed.Year,
			Season:        seasonStr,
			Episode:       epStr,
			SeasonEpisode: strings.TrimSpace(seasonStr + " " + epStr),
		}
	}
	if normHash != "" && s.deps.Cache != nil {
		ttl := 30 * time.Minute
		if ov == nil {
			ttl = 5 * time.Minute
		}
		s.deps.Cache.Set(cacheKey, ov, ttl)
	}
	return ov
}

var downloadOverlayVideoExts = map[string]bool{
	".mkv": true, ".mp4": true, ".ts": true, ".m2ts": true, ".avi": true,
	".mov": true, ".wmv": true, ".flv": true, ".webm": true, ".rmvb": true, ".m4v": true,
}

func formatParsedSeasonEpisodes(pm *domain.ParsedMedia) (string, string) {
	if pm == nil {
		return "", ""
	}
	seasonStr := ""
	if pm.BeginSeason != nil && *pm.BeginSeason > 0 {
		seasonStr = fmt.Sprintf("S%02d", *pm.BeginSeason)
	}
	var eps []int
	if len(pm.EpisodeList) > 0 {
		eps = pm.EpisodeList
	} else if pm.BeginEpisode != nil && *pm.BeginEpisode > 0 {
		b := *pm.BeginEpisode
		e := b
		if pm.EndEpisode != nil && *pm.EndEpisode >= b && *pm.EndEpisode-b <= 500 {
			e = *pm.EndEpisode
		}
		eps = make([]int, 0, e-b+1)
		for i := b; i <= e; i++ {
			eps = append(eps, i)
		}
	} else if pm.TotalEpisode > 0 && pm.TotalEpisode <= 500 {
		eps = make([]int, 0, pm.TotalEpisode)
		for i := 1; i <= pm.TotalEpisode; i++ {
			eps = append(eps, i)
		}
	}
	return seasonStr, chain.FormatEpisodesRange(eps)
}

func (s *Server) inferSeasonEpisodesFromDownloaderFiles(ctx context.Context, dlName, hash, knownSeason string) (string, string) {
	if s.deps.Downloader == nil || s.deps.Recognizer == nil || dlName == "" || hash == "" {
		return "", ""
	}
	cacheKey := "dl_files_se:" + dlName + ":" + strings.ToLower(strings.TrimSpace(hash))
	if s.deps.Cache != nil {
		if cached, hit := s.deps.Cache.Get(cacheKey); hit {
			if pair, ok := cached.([2]string); ok {
				return pair[0], pair[1]
			}
		}
	}
	drv, err := s.deps.Downloader.Get(dlName)
	if err != nil || drv == nil {
		return "", ""
	}
	qCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	files, ferr := drv.GetTorrentFiles(qCtx, hash)
	cancel()
	if ferr != nil || len(files) == 0 {
		if s.deps.Cache != nil {
			s.deps.Cache.Set(cacheKey, [2]string{"", ""}, 2*time.Minute)
		}
		return "", ""
	}

	var wantedVideos []downloader.TorrentFile
	var allVideos []downloader.TorrentFile
	for _, f := range files {
		ext := strings.ToLower(path.Ext(f.Name))
		if !downloadOverlayVideoExts[ext] {
			continue
		}
		low := strings.ToLower(f.Name)
		if strings.Contains(low, "/sample/") || strings.HasPrefix(strings.ToLower(path.Base(f.Name)), "sample") {
			continue
		}
		allVideos = append(allVideos, f)
		if f.Wanted {
			wantedVideos = append(wantedVideos, f)
		}
	}
	scanList := wantedVideos
	if len(scanList) == 0 {
		scanList = allVideos
	}
	if len(scanList) == 0 {
		if s.deps.Cache != nil {
			s.deps.Cache.Set(cacheKey, [2]string{"", ""}, 5*time.Minute)
		}
		return "", ""
	}

	wantSeasonNum := 0
	if ks := strings.TrimPrefix(strings.ToUpper(strings.TrimSpace(knownSeason)), "S"); ks != "" {
		wantSeasonNum, _ = strconv.Atoi(ks)
	}
	detectedSeasons := make(map[int]struct{})
	var eps []int
	for _, f := range scanList {
		pm, perr := s.deps.Recognizer.Parse(ctx, f.Name, "", nil, true)
		if perr != nil || pm == nil {
			continue
		}
		if pm.BeginSeason != nil && *pm.BeginSeason > 0 {
			if wantSeasonNum > 0 && *pm.BeginSeason != wantSeasonNum {
				continue
			}
			detectedSeasons[*pm.BeginSeason] = struct{}{}
		}
		if len(pm.EpisodeList) > 0 {
			eps = append(eps, pm.EpisodeList...)
		} else if pm.BeginEpisode != nil && *pm.BeginEpisode > 0 {
			b := *pm.BeginEpisode
			e := b
			if pm.EndEpisode != nil && *pm.EndEpisode >= b && *pm.EndEpisode-b <= 200 {
				e = *pm.EndEpisode
			}
			for i := b; i <= e; i++ {
				eps = append(eps, i)
			}
		}
	}
	outSeason := ""
	if len(detectedSeasons) == 1 {
		for sn := range detectedSeasons {
			outSeason = fmt.Sprintf("S%02d", sn)
		}
	}
	outEp := chain.FormatEpisodesRange(eps)
	if s.deps.Cache != nil {
		s.deps.Cache.Set(cacheKey, [2]string{outSeason, outEp}, 5*time.Minute)
	}
	return outSeason, outEp
}

func (s *Server) handleListDownloads(w http.ResponseWriter, r *http.Request) {
	if s.deps.Downloader == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	statusQuery := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("status")))
	includeAllTags := parseBoolParam(r.URL.Query().Get("include_all_tags"))
	excludeTransferred := parseBoolParam(r.URL.Query().Get("exclude_transferred")) || statusQuery == "active"
	names := s.deps.Downloader.ListNames()
	if name != "" {
		names = []string{name}
	}
	type dlEntry struct {
		dlName string
		item   downloader.TorrentItem
	}
	entries := make([]dlEntry, 0)
	hashes := make([]string, 0)
	completedCandidateHashes := make([]string, 0)
	for _, n := range names {
		// 对齐老 Neo GET /api/v1/download/（DownloadChain.downloading）：
		// 默认仅返回带 TORRENT_TAG 的未完成任务（不混入其他系统如 nesutomediasys 的外部任务）；
		// ?status=active（或 ?exclude_transferred=true）返回未完成任务 + 已下完但尚未整理完成的待整理任务；
		// 显式传 ?include_all_tags=true 可查看下载器全部任务，?status=all|seeding|completed|paused 可筛选状态。
		var listFilter downloader.ListFilter
		if !includeAllTags {
			listFilter.Tags = s.deps.Downloader.RequiredTags()
		}
		if statusQuery != "" && statusQuery != "all" && statusQuery != "active" {
			listFilter.Status = statusQuery
		}
		items, err := s.deps.Downloader.ListTorrents(r.Context(), n, listFilter)
		if err != nil {
			continue
		}
		for _, t := range items {
			stLower := strings.ToLower(strings.TrimSpace(t.State))
			isDone := t.IsCompleted || t.Progress >= 100 || stLower == "seeding" || stLower == "completed"
			if statusQuery == "" || statusQuery == "downloading" {
				if isDone {
					continue
				}
			}
			if excludeTransferred && isDone {
				// 已打上「已整理」标签的保种任务直接隐藏，不污染下载管理
				if downloader.HasTransferredTag(t.Tags) {
					continue
				}
				if normHash := downloader.NormalizeHash(t.Hash); normHash != "" {
					completedCandidateHashes = append(completedCandidateHashes, normHash)
				}
			}
			entries = append(entries, dlEntry{dlName: n, item: t})
			if strings.TrimSpace(t.Hash) != "" {
				hashes = append(hashes, t.Hash)
			}
		}
	}

	// 双重兜底：对已完成但未打「已整理」标签的任务，通过 transferhistory 索引批量核查，已成功整理入库的同样隐藏
	if excludeTransferred && s.deps.DB != nil && len(completedCandidateHashes) > 0 {
		if states, err := s.deps.DB.BatchGetTransferHashStates(r.Context(), completedCandidateHashes); err == nil && len(states) > 0 {
			filtered := make([]dlEntry, 0, len(entries))
			filteredHashes := make([]string, 0, len(hashes))
			for _, e := range entries {
				t := e.item
				stLower := strings.ToLower(strings.TrimSpace(t.State))
				isDone := t.IsCompleted || t.Progress >= 100 || stLower == "seeding" || stLower == "completed"
				if isDone {
					if st, ok := states[downloader.NormalizeHash(t.Hash)]; ok && st.Succeeded {
						continue
					}
				}
				filtered = append(filtered, e)
				if strings.TrimSpace(t.Hash) != "" {
					filteredHashes = append(filteredHashes, t.Hash)
				}
			}
			entries = filtered
			hashes = filteredHashes
		}
	}

	histMap := make(map[string]db.DownloadHistoryRow)
	if s.deps.DB != nil && len(hashes) > 0 {
		if m, err := s.deps.DB.GetDownloadHistoryByHashes(r.Context(), hashes); err == nil && m != nil {
			histMap = m
		}
	}

	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		t := e.item
		leftTime := ""
		if t.Progress < 100 && t.DownloadSpeed > 0 && t.Size > 0 {
			remBytes := float64(t.Size) * (100.0 - t.Progress) / 100.0
			if remBytes > 0 {
				etaSec := int64(remBytes / float64(t.DownloadSpeed))
				leftTime = formatETASeconds(etaSec)
			}
		}
		row := map[string]any{
			"downloader":   e.dlName,
			"hash":         t.Hash,
			"title":        t.Name,
			"name":         t.Name,
			"size":         t.Size,
			"progress":     t.Progress,
			"state":        t.State,
			"dlspeed":      t.DownloadSpeed,
			"upspeed":      t.UploadSpeed,
			"left_time":    leftTime,
			"tags":         t.Tags,
			"category":     t.Category,
			"save_path":    t.SavePath,
			"content_path": t.ContentPath,
			"ratio":        t.Ratio,
		}
		if ov := s.resolveDownloadMediaOverlay(r.Context(), e.dlName, t.Hash, t.Name, histMap); ov != nil {
			mediaMap := map[string]any{
				"tmdbid":    ov.TMDBID,
				"type":      ov.Type,
				"title":     ov.Title,
				"year":      ov.Year,
				"season":    ov.Season,
				"episode":   ov.Episode,
				"poster":    ov.Poster,
				"image":     ov.Poster,
				"backdrop":  ov.Backdrop,
				"site_name": ov.SiteName,
			}
			row["media"] = mediaMap
			if ov.Year != "" {
				row["year"] = ov.Year
			}
			if ov.SeasonEpisode != "" {
				row["season_episode"] = ov.SeasonEpisode
			}
			if ov.SiteName != "" {
				row["site_name"] = ov.SiteName
			}
			if ov.Poster != "" {
				row["poster"] = ov.Poster
				row["image"] = ov.Poster
			}
		}
		out = append(out, row)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleDownloadClients(w http.ResponseWriter, _ *http.Request) {
	if s.deps.Downloader == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	names := s.deps.Downloader.ListNames()
	out := make([]map[string]any, 0, len(names))
	for _, n := range names {
		if drv, err := s.deps.Downloader.Get(n); err == nil && drv != nil {
			out = append(out, map[string]any{"name": n, "type": drv.Type()})
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func stripLocalStoragePrefix(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) > 6 && strings.EqualFold(s[:6], "local:") {
		return strings.TrimSpace(s[6:])
	}
	return s
}

func (s *Server) handleDownloadPaths(w http.ResponseWriter, r *http.Request) {
	if s.deps.DB == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	raw, ok, err := s.deps.DB.GetConfig(r.Context(), "Directories")
	if err != nil || !ok || raw == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	arr, ok := raw.([]any)
	if !ok {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	type dirItem struct {
		Name          string `json:"name"`
		Storage       string `json:"storage"`
		DownloadPath  string `json:"download_path"`
		SavePath      string `json:"save_path"`
		Priority      int    `json:"priority"`
		MediaType     string `json:"media_type,omitempty"`
		MediaCategory string `json:"media_category,omitempty"`
	}
	out := make([]dirItem, 0, len(arr))
	for _, it := range arr {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		if en, exists := m["enabled"]; exists {
			if b, isB := en.(bool); isB && !b {
				continue
			}
		}
		strVal := func(k string) string {
			v, _ := m[k].(string)
			return strings.TrimSpace(v)
		}
		dlPath := strVal("download_path")
		if dlPath == "" {
			dlPath = strVal("dir_src_path")
		}
		if dlPath == "" {
			continue
		}
		storage := strVal("storage")
		if storage == "" {
			storage = "local"
		}
		prio := 0
		switch pv := m["priority"].(type) {
		case float64:
			prio = int(pv)
		case int:
			prio = pv
		}
		out = append(out, dirItem{
			Name:          strVal("name"),
			Storage:       storage,
			DownloadPath:  dlPath,
			SavePath:      dlPath,
			Priority:      prio,
			MediaType:     strVal("media_type"),
			MediaCategory: strVal("media_category"),
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].Priority < out[j].Priority
	})
	writeJSON(w, http.StatusOK, out)
}

type flexJSONBool bool

func (b *flexJSONBool) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*b = false
		return nil
	}
	var bv bool
	if err := json.Unmarshal(trimmed, &bv); err == nil {
		*b = flexJSONBool(bv)
		return nil
	}
	var nv float64
	if err := json.Unmarshal(trimmed, &nv); err == nil {
		*b = flexJSONBool(nv != 0)
		return nil
	}
	var sv string
	if err := json.Unmarshal(trimmed, &sv); err == nil {
		low := strings.ToLower(strings.TrimSpace(sv))
		*b = flexJSONBool(low == "1" || low == "true" || low == "yes" || low == "on")
		return nil
	}
	*b = false
	return nil
}

type flexJSONString string

func (s *flexJSONString) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*s = ""
		return nil
	}
	var sv string
	if err := json.Unmarshal(trimmed, &sv); err == nil {
		*s = flexJSONString(sv)
		return nil
	}
	var nv float64
	if err := json.Unmarshal(trimmed, &nv); err == nil {
		if nv == float64(int64(nv)) {
			*s = flexJSONString(strconv.FormatInt(int64(nv), 10))
		} else {
			*s = flexJSONString(strconv.FormatFloat(nv, 'f', -1, 64))
		}
		return nil
	}
	// 兼容 MoviePilot V2/V3 外部调用原样透传 MediaInfo（如 seasons 为 {"1":[1,2]} 对象或数组）
	*s = ""
	return nil
}

type flexJSONInt int

func (n *flexJSONInt) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*n = 0
		return nil
	}
	var iv int
	if err := json.Unmarshal(trimmed, &iv); err == nil {
		*n = flexJSONInt(iv)
		return nil
	}
	var fv float64
	if err := json.Unmarshal(trimmed, &fv); err == nil {
		*n = flexJSONInt(int(fv))
		return nil
	}
	var sv string
	if err := json.Unmarshal(trimmed, &sv); err == nil {
		sv = strings.TrimSpace(sv)
		if sv == "" {
			*n = 0
			return nil
		}
		if parsed, err := strconv.Atoi(sv); err == nil {
			*n = flexJSONInt(parsed)
			return nil
		}
		if fv2, err := strconv.ParseFloat(sv, 64); err == nil {
			*n = flexJSONInt(int(fv2))
			return nil
		}
	}
	*n = 0
	return nil
}

type flexJSONFloat64 float64

func (f *flexJSONFloat64) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*f = 0
		return nil
	}
	var fv float64
	if err := json.Unmarshal(trimmed, &fv); err == nil {
		*f = flexJSONFloat64(fv)
		return nil
	}
	var sv string
	if err := json.Unmarshal(trimmed, &sv); err == nil {
		sv = strings.TrimSpace(sv)
		if sv == "" {
			*f = 0
			return nil
		}
		if parsed, err := strconv.ParseFloat(sv, 64); err == nil {
			*f = flexJSONFloat64(parsed)
			return nil
		}
	}
	*f = 0
	return nil
}

type flexJSONStringSlice []string

func (ss *flexJSONStringSlice) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*ss = nil
		return nil
	}
	var arr []string
	if err := json.Unmarshal(trimmed, &arr); err == nil {
		*ss = arr
		return nil
	}
	var anyArr []any
	if err := json.Unmarshal(trimmed, &anyArr); err == nil {
		out := make([]string, 0, len(anyArr))
		for _, item := range anyArr {
			if item == nil {
				continue
			}
			if s := strings.TrimSpace(fmt.Sprint(item)); s != "" {
				out = append(out, s)
			}
		}
		*ss = out
		return nil
	}
	var sv string
	if err := json.Unmarshal(trimmed, &sv); err == nil {
		var out []string
		for _, part := range strings.FieldsFunc(sv, func(r rune) bool { return r == ',' || r == '，' }) {
			if p := strings.TrimSpace(part); p != "" {
				out = append(out, p)
			}
		}
		*ss = out
		return nil
	}
	*ss = nil
	return nil
}

func isMaskedSecretValue(raw string) bool {
	return strings.Contains(strings.TrimSpace(raw), "******")
}

func normalizeMediaTypeLabel(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "movie", "电影":
		return string(domain.MediaTypeMovie)
	case "tv", "series", "电视剧":
		return string(domain.MediaTypeTV)
	default:
		return strings.TrimSpace(raw)
	}
}

func resolveDownloadPathFromDirectories(ctx context.Context, database *db.DB, mediaType, mediaCategory string) string {
	if database == nil {
		return ""
	}
	raw, ok, err := database.GetConfig(ctx, "Directories")
	if err != nil || !ok || raw == nil {
		return ""
	}
	arr, ok := raw.([]any)
	if !ok {
		return ""
	}
	mt := strings.TrimSpace(mediaType)
	mc := strings.TrimSpace(mediaCategory)
	var (
		bestPath string
		bestSpec = -1
		bestPrio = 0
	)
	for _, it := range arr {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		if en, exists := m["enabled"]; exists {
			if b, isB := en.(bool); isB && !b {
				continue
			}
		}
		strFromMap := func(k string) string {
			v, _ := m[k].(string)
			return strings.TrimSpace(v)
		}
		monType := strings.ToLower(strFromMap("monitor_type"))
		if monType == "manual" {
			continue
		}
		dlPath := strFromMap("download_path")
		if dlPath == "" {
			dlPath = strFromMap("dir_src_path")
		}
		if dlPath == "" {
			continue
		}
		ruleType := strFromMap("media_type")
		ruleCat := strFromMap("media_category")
		spec := 0
		if ruleType != "" {
			if mt != "" && !strings.EqualFold(ruleType, mt) {
				continue
			}
			if mt != "" {
				spec += 2
			}
		}
		if ruleCat != "" {
			if mc != "" && !strings.EqualFold(ruleCat, mc) {
				continue
			}
			if mc != "" {
				spec += 4
			}
		}
		prio := 0
		switch pv := m["priority"].(type) {
		case float64:
			prio = int(pv)
		case int:
			prio = pv
		}
		if bestPath == "" || spec > bestSpec || (spec == bestSpec && prio < bestPrio) {
			bestPath = dlPath
			bestSpec = spec
			bestPrio = prio
		}
	}
	return bestPath
}

func formatETASeconds(sec int64) string {
	if sec <= 0 {
		return ""
	}
	if sec >= 86400*7 {
		return "∞"
	}
	d := sec / 86400
	h := (sec % 86400) / 3600
	m := (sec % 3600) / 60
	s := sec % 60
	if d > 0 {
		return fmt.Sprintf("%dd %dh", d, h)
	}
	if h > 0 {
		return fmt.Sprintf("%dh %dm", h, m)
	}
	if m > 0 {
		return fmt.Sprintf("%dm %ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

// handleTestDownloadClient 真实检测指定下载器实例连通性与认证状态（彻底替代假测活）。
func (s *Server) handleTestDownloadClient(w http.ResponseWriter, r *http.Request) {
	if s.deps.Downloader == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "下载器管理器未初始化"})
		return
	}
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		name = s.deps.Downloader.DefaultName()
	}
	if name == "" {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "未配置可用下载器"})
		return
	}
	drv, err := s.deps.Downloader.Get(name)
	if err != nil || drv == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "未找到下载器实例: " + name})
		return
	}
	testCtx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	ver, err := drv.Ping(testCtx)
	if err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "连接下载器失败: " + err.Error()})
		return
	}
	msg := name + " 连接与认证正常"
	if strings.TrimSpace(ver) != "" {
		msg += " (" + strings.TrimSpace(ver) + ")"
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: msg, Data: map[string]any{"version": ver}})
}

func decodeTorrentBase64Payload(raw string) ([]byte, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	if idx := strings.Index(s, ";base64,"); idx > 0 && strings.HasPrefix(strings.ToLower(s), "data:") {
		s = s[idx+8:]
	}
	s = strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, s)
	if b, err := base64.StdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	if b, err := base64.URLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return nil, errors.New("torrent_content Base64 解码失败")
}

func (s *Server) handleAddDownload(w http.ResponseWriter, r *http.Request) {
	if s.deps.Downloader == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "下载器未初始化"})
		return
	}
	type torrentInPayload struct {
		Title          flexJSONString      `json:"title"`
		Description    flexJSONString      `json:"description"`
		Enclosure      flexJSONString      `json:"enclosure"`
		PageURL        flexJSONString      `json:"page_url"`
		Site           any                 `json:"site"`
		SiteName       flexJSONString      `json:"site_name"`
		SiteCookie     flexJSONString      `json:"site_cookie"`
		SiteUA         flexJSONString      `json:"site_ua"`
		SiteProxy      flexJSONBool        `json:"site_proxy"`
		SitePublic     flexJSONBool        `json:"site_public"`
		SiteDownloader flexJSONString      `json:"site_downloader"`
		Size           flexJSONFloat64     `json:"size"`
		Seeders        flexJSONInt         `json:"seeders"`
		VolumeFactor   flexJSONString      `json:"volume_factor"`
		HitAndRun      flexJSONBool        `json:"hit_and_run"`
		Labels         flexJSONStringSlice `json:"labels"`
		PubDate        flexJSONString      `json:"pubdate"`
		FreeDate       flexJSONString      `json:"freedate"`
		Category       flexJSONString      `json:"category"`
		TorrentContent flexJSONString      `json:"torrent_content"`
	}
	type mediaInPayload struct {
		Title        flexJSONString `json:"title"`
		Year         flexJSONString `json:"year"`
		Type         flexJSONString `json:"type"`
		Category     flexJSONString `json:"category"`
		TMDBID       flexJSONInt    `json:"tmdbid"`
		TMDBIDAlt    flexJSONInt    `json:"tmdb_id"`
		Season       *flexJSONInt   `json:"season"`
		Seasons      flexJSONString `json:"seasons"`
		Episodes     flexJSONString `json:"episodes"`
		PosterPath   flexJSONString `json:"poster_path"`
		BackdropPath flexJSONString `json:"backdrop_path"`
		Poster       flexJSONString `json:"poster"`
		Image        flexJSONString `json:"image"`
	}
	var req struct {
		Downloader     flexJSONString      `json:"downloader"`
		Enclosure      flexJSONString      `json:"enclosure"`
		URL            flexJSONString      `json:"url"`
		Magnet         flexJSONString      `json:"magnet"`
		TorrentContent flexJSONString      `json:"torrent_content"`
		FileName       flexJSONString      `json:"filename"`
		SavePath       flexJSONString      `json:"save_path"`
		Category       flexJSONString      `json:"category"`
		Tags           flexJSONStringSlice `json:"tags"`
		Labels         flexJSONStringSlice `json:"labels"`
		TName          flexJSONString      `json:"tname"`
		Title          flexJSONString      `json:"title"`
		Username       flexJSONString      `json:"username"`
		TorrentIn      *torrentInPayload   `json:"torrent_in"`
		MediaIn        *mediaInPayload     `json:"media_in"`
	}

	var uploadedTorrentBytes []byte
	var uploadedFileName string

	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	if strings.HasPrefix(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			if s.deps.Logs != nil {
				s.deps.Logs.Logger(domain.ScopeDownload).WarnContext(r.Context(), "手动推送下载解析上传表单失败", "error", err.Error())
			}
			writeDetailError(w, http.StatusBadRequest, "解析上传表单失败: "+err.Error())
			return
		}
		req.Downloader = flexJSONString(strings.TrimSpace(r.FormValue("downloader")))
		req.Enclosure = flexJSONString(strings.TrimSpace(r.FormValue("enclosure")))
		req.URL = flexJSONString(strings.TrimSpace(r.FormValue("url")))
		req.Magnet = flexJSONString(strings.TrimSpace(r.FormValue("magnet")))
		req.TorrentContent = flexJSONString(strings.TrimSpace(r.FormValue("torrent_content")))
		req.FileName = flexJSONString(strings.TrimSpace(r.FormValue("filename")))
		req.SavePath = flexJSONString(strings.TrimSpace(r.FormValue("save_path")))
		req.Category = flexJSONString(strings.TrimSpace(r.FormValue("category")))
		if rawLabels := strings.TrimSpace(r.FormValue("labels")); rawLabels != "" {
			for _, p := range strings.FieldsFunc(rawLabels, func(r rune) bool { return r == ',' || r == '，' }) {
				if tp := strings.TrimSpace(p); tp != "" {
					req.Labels = append(req.Labels, tp)
				}
			}
		}
		req.TName = flexJSONString(strings.TrimSpace(r.FormValue("tname")))
		req.Title = flexJSONString(strings.TrimSpace(r.FormValue("title")))
		req.Username = flexJSONString(strings.TrimSpace(r.FormValue("username")))
		if rawTags := strings.TrimSpace(r.FormValue("tags")); rawTags != "" {
			if err := json.Unmarshal([]byte(rawTags), &req.Tags); err != nil {
				for _, p := range strings.Split(rawTags, ",") {
					if tp := strings.TrimSpace(p); tp != "" {
						req.Tags = append(req.Tags, tp)
					}
				}
			}
		}
		if rawTIn := strings.TrimSpace(r.FormValue("torrent_in")); rawTIn != "" {
			var tin torrentInPayload
			if json.Unmarshal([]byte(rawTIn), &tin) == nil {
				req.TorrentIn = &tin
			}
		}
		if rawMIn := strings.TrimSpace(r.FormValue("media_in")); rawMIn != "" {
			var min mediaInPayload
			if json.Unmarshal([]byte(rawMIn), &min) == nil {
				req.MediaIn = &min
			}
		}
		for _, field := range []string{"file", "torrent", "torrents"} {
			f, hdr, ferr := r.FormFile(field)
			if ferr == nil && f != nil {
				data, rerr := io.ReadAll(io.LimitReader(f, 16<<20))
				_ = f.Close()
				if rerr != nil {
					if s.deps.Logs != nil {
						s.deps.Logs.Logger(domain.ScopeDownload).WarnContext(r.Context(), "手动推送下载读取上传种子文件失败", "field", field, "error", rerr.Error())
					}
					writeDetailError(w, http.StatusBadRequest, "读取上传种子文件失败: "+rerr.Error())
					return
				}
				uploadedTorrentBytes = data
				if hdr != nil && strings.TrimSpace(hdr.Filename) != "" {
					uploadedFileName = strings.TrimSpace(hdr.Filename)
				}
				break
			}
		}
	} else {
		if err := decodeJSONBody(r, &req); err != nil {
			if s.deps.Logs != nil {
				s.deps.Logs.Logger(domain.ScopeDownload).WarnContext(r.Context(), "手动推送下载请求参数解析失败", "error", err.Error())
			}
			writeDetailError(w, http.StatusBadRequest, "下载参数无效: "+err.Error())
			return
		}
	}

	// 支持 JSON torrent_content（或 torrent_in.torrent_content）Base64 编码上传 .torrent
	if len(uploadedTorrentBytes) == 0 {
		rawB64 := strings.TrimSpace(string(req.TorrentContent))
		if rawB64 == "" && req.TorrentIn != nil {
			rawB64 = strings.TrimSpace(string(req.TorrentIn.TorrentContent))
		}
		if rawB64 != "" {
			decoded, derr := decodeTorrentBase64Payload(rawB64)
			if derr != nil || len(decoded) == 0 {
				if s.deps.Logs != nil {
					s.deps.Logs.Logger(domain.ScopeDownload).WarnContext(r.Context(), "手动推送下载 torrent_content 解码失败")
				}
				writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "torrent_content 解码失败，请提供有效的 Base64 .torrent 内容"})
				return
			}
			uploadedTorrentBytes = decoded
		}
	}

	if len(uploadedTorrentBytes) > 0 {
		trimmed := bytes.TrimSpace(uploadedTorrentBytes)
		if len(trimmed) == 0 || trimmed[0] != 'd' {
			if s.deps.Logs != nil {
				s.deps.Logs.Logger(domain.ScopeDownload).WarnContext(r.Context(), "手动推送下载上传内容非有效 Bencode 种子文件", "bytes", len(uploadedTorrentBytes))
			}
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "上传的内容不是有效的 .torrent 文件"})
			return
		}
	}

	// 1. 统一解包种子链接（兼容旧版嵌套 torrent_in、扁平字段与直接上传 .torrent 字节）
	uri := strings.TrimSpace(string(req.Enclosure))
	if uri == "" {
		uri = strings.TrimSpace(string(req.URL))
	}
	if uri == "" {
		uri = strings.TrimSpace(string(req.Magnet))
	}
	if uri == "" && req.TorrentIn != nil {
		uri = strings.TrimSpace(string(req.TorrentIn.Enclosure))
	}
	if uri == "" && len(uploadedTorrentBytes) == 0 {
		if s.deps.Logs != nil {
			s.deps.Logs.Logger(domain.ScopeDownload).WarnContext(r.Context(), "手动推送下载缺少种子链接或种子文件")
		}
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "缺少种子链接、磁力链接或 .torrent 文件"})
		return
	}

	// 2. 匹配站点信息（供站点专属下载器回退、PT Cookie/UA 预拉 .torrent 字节与下载历史记录）
	var siteIDRaw any
	var siteNameHint string
	var pageURLHint string
	if req.TorrentIn != nil {
		siteIDRaw = req.TorrentIn.Site
		siteNameHint = string(req.TorrentIn.SiteName)
		pageURLHint = string(req.TorrentIn.PageURL)
	}
	siteRow := s.matchSiteForDownload(r.Context(), uri, pageURLHint, siteIDRaw, siteNameHint)

	// 3. 解析目标下载器：显式指定 > 站点绑定下载器 > 公开 BT 站 bt_default (+bt_save_path) > 系统默认(default=true) > 首个可用
	siteDownloader := ""
	sitePublic := false
	if siteRow != nil {
		siteDownloader = strings.TrimSpace(siteRow.Downloader)
		sitePublic = siteRow.Public != 0
	}
	if req.TorrentIn != nil {
		if siteDownloader == "" {
			siteDownloader = strings.TrimSpace(string(req.TorrentIn.SiteDownloader))
		}
		if req.TorrentIn.SitePublic {
			sitePublic = true
		}
	}
	dlName, btSavePath := s.deps.Downloader.ResolveTarget(string(req.Downloader), siteDownloader, sitePublic)
	drv, err := s.deps.Downloader.Get(dlName)
	if err != nil || drv == nil {
		if s.deps.Logs != nil {
			s.deps.Logs.Logger(domain.ScopeDownload).WarnContext(r.Context(), "手动推送下载未找到可用下载器实例",
				"requested_downloader", strings.TrimSpace(string(req.Downloader)), "resolved_downloader", dlName)
		}
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "未找到可用下载器实例"})
		return
	}

	tags := append([]string(nil), req.Tags...)
	for _, part := range req.Labels {
		if p := strings.TrimSpace(part); p != "" {
			tags = append(tags, p)
		}
	}
	// 自动合并系统 TORRENT_TAG（默认 MOVIEPILOT），确保手动添加的任务也能被自动整理与下载管理正确识别
	tags = s.deps.Downloader.MergeTorrentTags(tags)
	savePath := stripLocalStoragePrefix(string(req.SavePath))
	if savePath == "" && btSavePath != "" {
		savePath = btSavePath
	}
	if savePath == "" && s.deps.DB != nil {
		mType := ""
		mCat := ""
		if req.MediaIn != nil {
			mType = normalizeMediaTypeLabel(string(req.MediaIn.Type))
			mCat = strings.TrimSpace(string(req.MediaIn.Category))
		}
		if mCat == "" && req.TorrentIn != nil && strings.TrimSpace(string(req.TorrentIn.Category)) != "" {
			mCat = strings.TrimSpace(string(req.TorrentIn.Category))
		}
		savePath = resolveDownloadPathFromDirectories(r.Context(), s.deps.DB, mType, mCat)
	}
	opts := downloader.AddOptions{
		SavePath: savePath,
		Category: strings.TrimSpace(string(req.Category)),
		Tags:     tags,
	}

	// 4. 优先使用直接上传/Base64 解码的 .torrent 字节，否则按 magnet / HTTP(S) 预拉处理
	if len(uploadedTorrentBytes) > 0 {
		opts.TorrentBytes = uploadedTorrentBytes
		fileName := strings.TrimSpace(uploadedFileName)
		if fileName == "" {
			fileName = strings.TrimSpace(string(req.FileName))
		}
		if fileName == "" {
			fileName = strings.TrimSpace(string(req.TName))
		}
		if fileName == "" {
			fileName = strings.TrimSpace(string(req.Title))
		}
		if fileName == "" && req.TorrentIn != nil {
			fileName = strings.TrimSpace(string(req.TorrentIn.Title))
		}
		if fileName == "" {
			fileName = "upload.torrent"
		}
		if !strings.HasSuffix(strings.ToLower(fileName), ".torrent") {
			fileName += ".torrent"
		}
		opts.FileName = fileName
		if strings.TrimSpace(string(req.TName)) == "" {
			req.TName = flexJSONString(strings.TrimSuffix(filepath.Base(fileName), filepath.Ext(fileName)))
		}
	} else if strings.HasPrefix(strings.ToLower(uri), "magnet:") {
		opts.Magnet = uri
	} else {
		cookie := ""
		ua := ""
		referer := ""
		useProxy := false
		siteName := ""
		if siteRow != nil {
			cookie = siteRow.Cookie
			ua = siteRow.UA
			referer = siteRow.URL
			useProxy = siteRow.Proxy > 0
			siteName = siteRow.Name
		}
		if req.TorrentIn != nil {
			if cookie == "" && strings.TrimSpace(string(req.TorrentIn.SiteCookie)) != "" && !isMaskedSecretValue(string(req.TorrentIn.SiteCookie)) {
				cookie = strings.TrimSpace(string(req.TorrentIn.SiteCookie))
			}
			if ua == "" && strings.TrimSpace(string(req.TorrentIn.SiteUA)) != "" {
				ua = strings.TrimSpace(string(req.TorrentIn.SiteUA))
			}
			if referer == "" && strings.TrimSpace(string(req.TorrentIn.PageURL)) != "" {
				referer = strings.TrimSpace(string(req.TorrentIn.PageURL))
			}
			if !useProxy && bool(req.TorrentIn.SiteProxy) {
				useProxy = true
			}
			if siteName == "" {
				siteName = strings.TrimSpace(string(req.TorrentIn.SiteName))
			}
		}
		torrentBytes, magnetRedirect, fetchErr := s.fetchTorrentBytes(r.Context(), uri, cookie, ua, referer, useProxy, siteName)
		if fetchErr != nil {
			// 无站点 Cookie 的公开直链若后端抓取受限，允许回退由下载器直拉；私有 PT 站必须返回真实错误
			if strings.TrimSpace(cookie) != "" || errors.Is(fetchErr, errTorrentNotBencodeHTML) {
				if s.deps.Logs != nil {
					logTitle := strings.TrimSpace(string(req.TName))
					if logTitle == "" && req.TorrentIn != nil {
						logTitle = strings.TrimSpace(string(req.TorrentIn.Title))
					}
					s.deps.Logs.Logger(domain.ScopeDownload).WarnContext(r.Context(), "手动推送下载前预拉取种子失败",
						"downloader", dlName, "site", siteName, "title", logTitle, "reason", "fetch_torrent_failed", "error", fetchErr.Error())
				}
				writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: fetchErr.Error()})
				return
			}
			opts.URL = uri
		} else if magnetRedirect != "" {
			opts.Magnet = magnetRedirect
		} else if len(torrentBytes) > 0 {
			opts.TorrentBytes = torrentBytes
			fileName := strings.TrimSpace(string(req.TName))
			if fileName == "" && req.TorrentIn != nil {
				fileName = strings.TrimSpace(string(req.TorrentIn.Title))
			}
			if fileName == "" {
				fileName = "moviepilot.torrent"
			}
			if !strings.HasSuffix(strings.ToLower(fileName), ".torrent") {
				fileName += ".torrent"
			}
			opts.FileName = fileName
		} else {
			opts.URL = uri
		}
	}

	startAt := time.Now()
	res, err := drv.AddTorrent(r.Context(), opts)
	if err != nil {
		if s.deps.Logs != nil {
			logTitle := strings.TrimSpace(string(req.TName))
			if logTitle == "" && req.TorrentIn != nil {
				logTitle = strings.TrimSpace(string(req.TorrentIn.Title))
			}
			s.deps.Logs.Logger(domain.ScopeDownload).WarnContext(r.Context(), "手动推送种子到下载器失败",
				"downloader", dlName, "title", logTitle, "save_path", savePath, "error", err.Error())
		}
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	if res != nil && res.AlreadyExists && strings.TrimSpace(res.Hash) != "" && len(opts.Tags) > 0 {
		_ = drv.SetTorrentTags(r.Context(), []string{strings.TrimSpace(res.Hash)}, opts.Tags, true)
	}

	// 5. 推送成功后写入存量 downloadhistory 表，确保「下载历史」与后续整理联动闭环
	if s.deps.DB != nil {
		torrentName := strings.TrimSpace(string(req.TName))
		torrentDesc := ""
		torrentSite := ""
		if req.TorrentIn != nil {
			if torrentName == "" {
				torrentName = strings.TrimSpace(string(req.TorrentIn.Title))
			}
			torrentDesc = strings.TrimSpace(string(req.TorrentIn.Description))
			torrentSite = strings.TrimSpace(string(req.TorrentIn.SiteName))
		}
		if torrentSite == "" && siteRow != nil {
			torrentSite = siteRow.Name
		}
		if torrentName == "" {
			torrentName = strings.TrimSpace(string(req.Title))
		}
		if torrentName == "" && res != nil {
			torrentName = strings.TrimSpace(res.Name)
		}
		mediaTitle := torrentName
		mediaYear := ""
		mediaType := "未知"
		tmdbID := 0
		seasons := ""
		episodes := ""
		posterURL := ""
		backdropURL := ""
		if req.MediaIn != nil {
			if strings.TrimSpace(string(req.MediaIn.Title)) != "" {
				mediaTitle = strings.TrimSpace(string(req.MediaIn.Title))
			}
			mediaYear = strings.TrimSpace(string(req.MediaIn.Year))
			if strings.TrimSpace(string(req.MediaIn.Type)) != "" {
				mediaType = string(domain.NormalizeMediaType(string(req.MediaIn.Type)))
			}
			tmdbID = int(req.MediaIn.TMDBID)
			if tmdbID <= 0 {
				tmdbID = int(req.MediaIn.TMDBIDAlt)
			}
			seasons = strings.TrimSpace(string(req.MediaIn.Seasons))
			if seasons == "" && req.MediaIn.Season != nil && int(*req.MediaIn.Season) > 0 {
				seasons = fmt.Sprintf("S%02d", int(*req.MediaIn.Season))
			}
			episodes = strings.TrimSpace(string(req.MediaIn.Episodes))
			posterURL = strings.TrimSpace(string(req.MediaIn.PosterPath))
			if posterURL == "" {
				posterURL = strings.TrimSpace(string(req.MediaIn.Poster))
			}
			backdropURL = strings.TrimSpace(string(req.MediaIn.BackdropPath))
			if backdropURL == "" {
				backdropURL = strings.TrimSpace(string(req.MediaIn.Image))
			}
			if backdropURL == "" {
				backdropURL = posterURL
			}
		}
		// 若手动下单未提供完整季/集号，自动基于种子标题+副标题词法补齐 seasons 与 episodes
		if (seasons == "" || episodes == "" || mediaType == "未知") && s.deps.Recognizer != nil && torrentName != "" {
			if pm, perr := s.deps.Recognizer.Parse(r.Context(), torrentName, torrentDesc, nil, false); perr == nil && pm != nil {
				if mediaType == "未知" && pm.Type != "" && pm.Type != domain.MediaTypeUnknown {
					mediaType = string(pm.Type)
				}
				if domain.NormalizeMediaType(mediaType) == domain.MediaTypeTV || seasons != "" {
					pS, pE := formatParsedSeasonEpisodes(pm)
					if seasons == "" && pS != "" {
						seasons = pS
					}
					if episodes == "" && pE != "" {
						episodes = pE
					}
				}
			}
		}
		if posterURL == "" && tmdbID > 0 && s.deps.Metadata != nil {
			qCtx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
			if mRes, merr := s.deps.Metadata.Scrape(qCtx, metadata.ScrapeQuery{
				TMDBID:    tmdbID,
				MediaType: domain.NormalizeMediaType(mediaType),
			}); merr == nil && mRes != nil && mRes.Media != nil {
				posterURL = strings.TrimSpace(mRes.Media.PosterPath)
				if backdropURL == "" {
					backdropURL = strings.TrimSpace(mRes.Media.BackdropPath)
				}
			}
			cancel()
		}
		if backdropURL == "" {
			backdropURL = posterURL
		}
		username := strings.TrimSpace(string(req.Username))
		if username == "" {
			if p, ok := PrincipalFromContext(r.Context()); ok && p != nil && p.User != nil {
				username = p.User.Name
			}
		}
		hash := ""
		if res != nil {
			hash = strings.TrimSpace(res.Hash)
		}
		savePath := stripLocalStoragePrefix(string(req.SavePath))
		if savePath == "" {
			savePath = "/"
		}
		skipHistInsert := false
		if res != nil && res.AlreadyExists && hash != "" {
			if existingHist, herr := s.deps.DB.GetDownloadHistoryByHashes(r.Context(), []string{hash}); herr == nil {
				if _, found := existingHist[strings.ToLower(hash)]; found {
					skipHistInsert = true
				}
			}
		}
		if !skipHistInsert {
			_, _ = s.deps.DB.InsertDownloadHistory(r.Context(), &db.DownloadHistoryRow{
				Path:               savePath,
				Type:               mediaType,
				Title:              mediaTitle,
				Year:               mediaYear,
				TMDBID:             tmdbID,
				Seasons:            seasons,
				Episodes:           episodes,
				Image:              backdropURL,
				Poster:             posterURL,
				Downloader:         dlName,
				DownloadHash:       hash,
				TorrentName:        torrentName,
				TorrentDescription: torrentDesc,
				TorrentSite:        torrentSite,
				Username:           username,
				Channel:            "Web",
			})
		}
		if s.deps.Bus != nil && (res == nil || !res.AlreadyExists) {
			titleYear := mediaTitle
			if mediaYear != "" && !strings.Contains(titleYear, mediaYear) {
				titleYear = fmt.Sprintf("%s (%s)", mediaTitle, mediaYear)
			}
			seasonEp := strings.TrimSpace(seasons + episodes)
			sizeText := ""
			pageURL := ""
			seeders := 0
			volFactor := ""
			hrText := ""
			labelsText := ""
			pubDate := ""
			freeDate := ""
			if req.TorrentIn != nil {
				pageURL = strings.TrimSpace(string(req.TorrentIn.PageURL))
				seeders = int(req.TorrentIn.Seeders)
				volFactor = strings.TrimSpace(string(req.TorrentIn.VolumeFactor))
				if req.TorrentIn.HitAndRun {
					hrText = "是"
				}
				labelsText = strings.Join(req.TorrentIn.Labels, ", ")
				pubDate = strings.TrimSpace(string(req.TorrentIn.PubDate))
				freeDate = strings.TrimSpace(string(req.TorrentIn.FreeDate))
				sizeText = indexer.FormatTorrentSizeForDisplay(int64(req.TorrentIn.Size))
			}
			resTerm := ""
			webSource := ""
			if s.deps.Recognizer != nil && torrentName != "" {
				if parsed, perr := s.deps.Recognizer.Parse(r.Context(), torrentName, "", nil, true); perr == nil && parsed != nil {
					var parts []string
					for _, p := range []string{parsed.ResourcePix, parsed.ResourceType, parsed.VideoEncode, parsed.AudioEncode} {
						if t := strings.TrimSpace(p); t != "" {
							parts = append(parts, t)
						}
					}
					resTerm = strings.Join(parts, " ")
					webSource = strings.TrimSpace(parsed.WebSource)
				}
			}
			dlCategory := ""
			if req.MediaIn != nil {
				dlCategory = strings.TrimSpace(string(req.MediaIn.Category))
			}
			if dlCategory == "" && req.TorrentIn != nil {
				dlCategory = strings.TrimSpace(string(req.TorrentIn.Category))
			}
			dlPayload := map[string]any{
				"title_year":        titleYear,
				"type":              mediaType,
				"category":          dlCategory,
				"season_fmt":        seasons,
				"season_episode":    seasonEp,
				"download_episodes": episodes,
				"site_name":         torrentSite,
				"webSource":         webSource,
				"resource_term":     resTerm,
				"size":              sizeText,
				"original_name":     torrentName,
				"torrent_title":     torrentName,
				"page_url":          pageURL,
				"description":       indexer.CleanTorrentDescriptionForDisplay(torrentDesc, torrentName, mediaTitle),
				"seeders":           seeders,
				"volume_factor":     volFactor,
				"hit_and_run":       hrText,
				"labels":            labelsText,
				"pubdate":           indexer.NormalizeRSSPubDate(pubDate),
				"freedate":          indexer.NormalizeRSSPubDate(freeDate),
				"image":             backdropURL,
				"username":          username,
			}
			if tmdbID > 0 {
				dlPayload["tmdbid"] = tmdbID
			}
			s.deps.Bus.Publish(r.Context(), domain.EventDownloadAdded, dlPayload)
		}
	}

	if s.deps.Logs != nil {
		logSite := ""
		if req.TorrentIn != nil && strings.TrimSpace(string(req.TorrentIn.SiteName)) != "" {
			logSite = strings.TrimSpace(string(req.TorrentIn.SiteName))
		} else if siteRow != nil {
			logSite = siteRow.Name
		}
		logTitle := strings.TrimSpace(string(req.TName))
		if logTitle == "" {
			logTitle = strings.TrimSpace(string(req.Title))
		}
		if logTitle == "" && req.TorrentIn != nil {
			logTitle = strings.TrimSpace(string(req.TorrentIn.Title))
		}
		if logTitle == "" && res != nil {
			logTitle = strings.TrimSpace(res.Name)
		}
		s.deps.Logs.Logger(domain.ScopeDownload).InfoContext(r.Context(), fmt.Sprintf("已推送下载任务至 %s", dlName),
			"downloader", dlName,
			"site", logSite,
			"title", logTitle,
			"hash", res.Hash,
			"save_path", string(req.SavePath),
			"category", opts.Category,
			"tags", strings.Join(opts.Tags, ","),
			"span_ms", time.Since(startAt).Milliseconds(),
		)
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Message: "已推送下载任务到 " + dlName,
		Data: map[string]any{
			"downloader": dlName,
			"hash":       res.Hash,
			"name":       res.Name,
		},
	})
}

var errTorrentNotBencodeHTML = errors.New("站点返回登录/拦截页而非种子文件，请检查站点 Cookie 或认证状态")

func hostMatchesSiteDomain(host, siteDom string) bool {
	if host == "" || siteDom == "" {
		return false
	}
	return host == siteDom || strings.HasSuffix(host, "."+siteDom) || strings.HasSuffix(siteDom, "."+host)
}

func (s *Server) matchSiteForDownload(ctx context.Context, uri, pageURL string, siteIDRaw any, siteNameHint string) *db.SiteRow {
	if s.deps.DB == nil {
		return nil
	}
	sites, err := s.deps.DB.ListSites(ctx)
	if err != nil || len(sites) == 0 {
		return nil
	}
	var wantID int64
	switch v := siteIDRaw.(type) {
	case float64:
		wantID = int64(v)
	case int:
		wantID = int64(v)
	case int64:
		wantID = v
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
			wantID = n
		}
	}
	wantName := strings.TrimSpace(siteNameHint)
	candidateHosts := make([]string, 0, 2)
	for _, rawURL := range []string{uri, pageURL} {
		if pu, perr := url.Parse(strings.TrimSpace(rawURL)); perr == nil && pu != nil && pu.Hostname() != "" {
			h := strings.ToLower(strings.TrimPrefix(pu.Hostname(), "www."))
			if h != "" {
				candidateHosts = append(candidateHosts, h)
			}
		}
	}
	for i := range sites {
		st := sites[i]
		if wantID > 0 && st.ID == wantID {
			cp := st
			return &cp
		}
		if wantName != "" && strings.EqualFold(st.Name, wantName) {
			cp := st
			return &cp
		}
		if len(candidateHosts) > 0 {
			dom := indexer.NormalizeDomain(st.Domain)
			urlDom := indexer.NormalizeDomain(st.URL)
			for _, host := range candidateHosts {
				if hostMatchesSiteDomain(host, dom) || hostMatchesSiteDomain(host, urlDom) {
					cp := st
					return &cp
				}
			}
		}
	}
	return nil
}

var errMagnetRedirect = errors.New("magnet redirect")

func (s *Server) fetchTorrentBytes(ctx context.Context, uri, cookie, ua, referer string, useProxy bool, siteName string) ([]byte, string, error) {
	var capturedMagnet string
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if useProxy && s.deps.DB != nil {
		for _, k := range []string{"Env:PROXY_HOST", "PROXY_HOST"} {
			if raw, ok, _ := s.deps.DB.GetConfig(ctx, k); ok {
				if ps, ok := raw.(string); ok && strings.TrimSpace(ps) != "" {
					if pu, perr := url.Parse(strings.TrimSpace(ps)); perr == nil {
						transport.Proxy = http.ProxyURL(pu)
					}
					break
				}
			}
		}
	}
	httpCli := &http.Client{
		Timeout:   25 * time.Second,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if strings.HasPrefix(strings.ToLower(req.URL.Scheme), "magnet") {
				capturedMagnet = req.URL.String()
				return errMagnetRedirect
			}
			if len(via) >= 6 {
				return errors.New("种子重定向次数过多")
			}
			// 跨跳保持同域 Cookie
			if cookie != "" && len(via) > 0 && strings.EqualFold(req.URL.Host, via[0].URL.Host) {
				req.Header.Set("Cookie", cookie)
			}
			return nil
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, uri, nil)
	if err != nil {
		return nil, "", fmt.Errorf("种子地址无效: %w", err)
	}
	if strings.TrimSpace(ua) == "" {
		ua = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	}
	req.Header.Set("User-Agent", ua)
	if strings.TrimSpace(cookie) != "" {
		req.Header.Set("Cookie", cookie)
	}
	if strings.TrimSpace(referer) != "" {
		req.Header.Set("Referer", referer)
	}
	resp, err := httpCli.Do(req)
	if err != nil {
		if capturedMagnet != "" {
			return nil, capturedMagnet, nil
		}
		return nil, "", fmt.Errorf("下载种子文件失败: %w", err)
	}
	defer resp.Body.Close()

	label := siteName
	if label == "" {
		label = "站点"
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("%s 返回 HTTP %d，无法获取种子文件", label, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, "", fmt.Errorf("读取种子内容失败: %w", err)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, "", fmt.Errorf("%s 返回空种子文件", label)
	}
	lowerPrefix := strings.ToLower(string(trimmed[:min(64, len(trimmed))]))
	if strings.HasPrefix(lowerPrefix, "magnet:") {
		return nil, string(trimmed), nil
	}
	if strings.HasPrefix(lowerPrefix, "<!doctype") || strings.HasPrefix(lowerPrefix, "<html") || strings.HasPrefix(lowerPrefix, "<?xml") {
		return nil, "", fmt.Errorf("%w (%s)", errTorrentNotBencodeHTML, label)
	}
	if trimmed[0] != 'd' {
		return nil, "", fmt.Errorf("%s 返回内容不是有效的 .torrent 文件", label)
	}
	return data, "", nil
}

func (s *Server) handleStartDownload(w http.ResponseWriter, r *http.Request) {
	s.controlDownload(w, r, "start")
}

func (s *Server) handleStopDownload(w http.ResponseWriter, r *http.Request) {
	s.controlDownload(w, r, "stop")
}

func (s *Server) handleDeleteDownload(w http.ResponseWriter, r *http.Request) {
	s.controlDownload(w, r, "delete")
}

func (s *Server) controlDownload(w http.ResponseWriter, r *http.Request, action string) {
	if s.deps.Downloader == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "下载器未初始化"})
		return
	}
	hash := strings.TrimSpace(r.PathValue("hash"))
	dlName := strings.TrimSpace(r.URL.Query().Get("name"))
	names := s.deps.Downloader.ListNames()
	if dlName != "" {
		names = []string{dlName}
	}
	deleteFiles := r.URL.Query().Get("delete_files") == "true" || r.URL.Query().Get("delete_files") == "1"
	for _, n := range names {
		drv, err := s.deps.Downloader.Get(n)
		if err != nil || drv == nil {
			continue
		}
		switch action {
		case "start":
			err = drv.StartTorrents(r.Context(), []string{hash})
		case "stop":
			err = drv.StopTorrents(r.Context(), []string{hash})
		case "delete":
			_, err = drv.RemoveTorrents(r.Context(), []string{hash}, deleteFiles)
			if err == nil && s.deps.SubscribeChain != nil && hash != "" {
				s.deps.SubscribeChain.ReleaseLeasesByHash(hash)
			}
		}
		if err == nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: true})
			return
		}
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "未找到或操作任务失败"})
}

// ==================== /api/v1/transfer/* ====================

func (s *Server) handleManualTransfer(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	type manualFileItem struct {
		Storage    string `json:"storage"`
		Path       string `json:"path"`
		FileID     string `json:"fileid"`
		Name       string `json:"name"`
		Size       int64  `json:"size"`
		SearchRoot string `json:"-"`
	}
	var req struct {
		Path                  string           `json:"path"`
		Src                   string           `json:"src"`
		SrcStorage            string           `json:"src_storage"`
		FileItems             []manualFileItem `json:"fileitems"`
		TargetPath            string           `json:"target_path"`
		TargetStorage         string           `json:"target_storage"`
		DestRoot              string           `json:"dest_root"`
		TransferType          string           `json:"transfer_type"`
		EpisodeOffset         string           `json:"episode_offset"`
		EpisodeGroup          string           `json:"episode_group"`
		EpisodePart           string           `json:"episode_part"`
		MediaType             string           `json:"type_name"`
		TMDBID                int              `json:"tmdbid"`
		DoubanID              string           `json:"doubanid"`
		BangumiID             int              `json:"bangumiid"`
		SubscribeID           int64            `json:"subscribe_id"`
		Season                *int             `json:"season"`
		Episodes              []int            `json:"episodes"`
		Part                  string           `json:"part"`
		DownloadHash          string           `json:"download_hash"`
		LibraryTypeFolder     *bool            `json:"library_type_folder"`
		LibraryCategoryFolder *bool            `json:"library_category_folder"`
		NonRapidStrategy      string           `json:"non_rapid_strategy"`
		OverwriteMode         string           `json:"overwrite_mode"`
		LogID                 int64            `json:"logid"`
		LogIDs                []int64          `json:"logids"`
		Reorganize            bool             `json:"reorganize"`
		CleanupOldDest        *bool            `json:"cleanup_old_dest"`
		Background            bool             `json:"background"`
		DryRun                bool             `json:"dry_run"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		if s.deps.Logs != nil {
			s.deps.Logs.Logger(domain.ScopeTransfer).WarnContext(r.Context(), "手动整理请求参数解析失败", "error", err.Error())
		}
		writeDetailError(w, http.StatusBadRequest, "手动整理参数无效: "+err.Error())
		return
	}

	// 兼容单文件 path/src 与多选批量 fileitems
	items := make([]manualFileItem, 0, max(1, len(req.FileItems)))
	if len(req.FileItems) > 0 {
		for _, it := range req.FileItems {
			if strings.TrimSpace(it.Path) != "" {
				if strings.TrimSpace(it.Storage) == "" {
					it.Storage = strings.TrimSpace(req.SrcStorage)
				}
				items = append(items, it)
			}
		}
	}
	if len(items) == 0 {
		srcPath := strings.TrimSpace(req.Path)
		if srcPath == "" {
			srcPath = strings.TrimSpace(req.Src)
		}
		if srcPath != "" {
			items = append(items, manualFileItem{Storage: strings.TrimSpace(req.SrcStorage), Path: srcPath})
		}
	}
	if len(items) == 0 {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "缺少源文件路径"})
		return
	}

	// 若用户选中本地 BDMV 原盘（根目录 / BDMV / STREAM / 00001.m2ts 任一层），统一归位为整盘根目录并去重；
	// 普通本地目录则复用共享的原盘/除杂护栏递归展开正片视频或子盘目录。
	hintType := domain.NormalizeMediaType(req.MediaType)
	expanded := make([]manualFileItem, 0, len(items))
	seenBlurayRoots := make(map[string]bool)
	dirExpanded := false
	for _, it := range items {
		stName := strings.ToLower(strings.TrimSpace(it.Storage))
		if stName == "" || stName == "local" {
			if bdRoot, ok := chain.ResolveBlurayRootDir(it.Path); ok {
				cleanRoot := filepath.Clean(bdRoot)
				if !seenBlurayRoots[cleanRoot] {
					seenBlurayRoots[cleanRoot] = true
					expanded = append(expanded, manualFileItem{
						Storage:    it.Storage,
						Path:       cleanRoot,
						Name:       filepath.Base(cleanRoot),
						SearchRoot: filepath.Dir(cleanRoot),
					})
				}
				continue
			}
			if info, statErr := os.Stat(it.Path); statErr == nil && info.IsDir() {
				dirExpanded = true
				foundPaths := chain.CollectLocalVideoFilesForMedia(it.Path, hintType)
				for _, p := range foundPaths {
					cleanP := filepath.Clean(p)
					if chain.IsLocalBlurayDir(cleanP) {
						if seenBlurayRoots[cleanP] {
							continue
						}
						seenBlurayRoots[cleanP] = true
					}
					expanded = append(expanded, manualFileItem{
						Storage:    it.Storage,
						Path:       cleanP,
						Name:       filepath.Base(cleanP),
						SearchRoot: it.Path,
					})
				}
				continue
			}
			it.SearchRoot = filepath.Dir(it.Path)
		}
		expanded = append(expanded, it)
	}
	items = expanded
	if len(items) == 0 && dirExpanded {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "目录内未发现可整理的正片视频文件"})
		return
	}

	blurayTotal := 0
	for _, it := range items {
		stName := strings.ToLower(strings.TrimSpace(it.Storage))
		if (stName == "" || stName == "local") && chain.IsLocalBlurayDir(it.Path) {
			blurayTotal++
		}
	}

	explicitTargetStorage := normalizeManualStorageSlug(req.TargetStorage)
	explicitDestRoot := strings.TrimSpace(req.DestRoot)
	explicitRelTarget := strings.TrimSpace(req.TargetPath)
	// 若前端把绝对目标根目录传在 target_path（例如 "/media" 或与 dest_root 相同），视为 destRoot 而非相对文件名，保留 RenderRenamePath 自动重命名
	if strings.HasPrefix(explicitRelTarget, "/") {
		if explicitDestRoot == "" {
			explicitDestRoot = explicitRelTarget
		}
		explicitRelTarget = ""
	} else if explicitRelTarget != "" && explicitRelTarget == explicitDestRoot {
		explicitRelTarget = ""
	}

	isReorgReq := req.Reorganize || req.LogID > 0 || len(req.LogIDs) > 0
	cleanupOldDest := isReorgReq
	if req.CleanupOldDest != nil {
		cleanupOldDest = *req.CleanupOldDest
	}

	// 汇总待替换的旧整理历史 ID（单条 logid 与批量 logids 均兼容）
	oldLogIDs := make([]int64, 0, len(req.LogIDs)+1)
	seenOldLog := make(map[int64]bool)
	if req.LogID > 0 {
		seenOldLog[req.LogID] = true
		oldLogIDs = append(oldLogIDs, req.LogID)
	}
	for _, lid := range req.LogIDs {
		if lid > 0 && !seenOldLog[lid] {
			seenOldLog[lid] = true
			oldLogIDs = append(oldLogIDs, lid)
		}
	}

	// 若未目录展开且前端按条传入等长 logids，按索引精准绑定旧历史 ID，避免单项被取消/失败时误删其他旧记录
	perItemOldLogID := !dirExpanded && len(req.LogIDs) == len(items) && len(items) > 1

	// 整理前先快照全部关联旧历史的目标信息（先新后旧防丢片，也供目标存储回退与 2A 源文件缺失接管使用）
	oldSnapByID := make(map[int64]*transferHistoryDestSnapshot, len(oldLogIDs))
	for _, lid := range oldLogIDs {
		if snap, err := s.loadTransferHistoryDestSnapshot(ctx, lid); err == nil && snap != nil {
			oldSnapByID[lid] = snap
		}
	}
	resolveItemOldLogIDsAndSnaps := func(idx int, srcPath string) ([]int64, []*transferHistoryDestSnapshot) {
		var ids []int64
		if perItemOldLogID && req.LogIDs[idx] > 0 {
			ids = []int64{req.LogIDs[idx]}
		} else if len(items) == 1 && len(oldLogIDs) > 0 {
			ids = oldLogIDs
		} else if len(oldLogIDs) > 0 {
			cleanSrc := filepath.Clean(strings.TrimSpace(srcPath))
			for _, lid := range oldLogIDs {
				if snap := oldSnapByID[lid]; snap != nil && strings.TrimSpace(snap.Src) != "" {
					if filepath.Clean(strings.TrimSpace(snap.Src)) == cleanSrc {
						ids = append(ids, lid)
					}
				}
			}
		}
		snaps := make([]*transferHistoryDestSnapshot, 0, len(ids))
		for _, lid := range ids {
			if snap := oldSnapByID[lid]; snap != nil {
				snaps = append(snaps, snap)
			}
		}
		return ids, snaps
	}

	explicitExternalID := req.TMDBID > 0 || strings.TrimSpace(req.DoubanID) != "" || req.BangumiID > 0
	episodeGroup := strings.TrimSpace(req.EpisodeGroup)
	partHintReq := strings.TrimSpace(req.Part)
	if partHintReq == "" {
		partHintReq = strings.TrimSpace(req.EpisodePart)
	}

	type manualResolveResult struct {
		rawTarget   string
		destStorage string
		destRoot    string
		parsed      *domain.ParsedMedia
		media       *domain.MediaInfo
		isBlurayDir bool
		recognized  bool
		metaErr     error
	}

	resolveRelPath := func(runCtx context.Context, srcPath string, primarySnap *transferHistoryDestSnapshot) manualResolveResult {
		isBlurayDir := chain.IsLocalBlurayDir(srcPath)
		dirChain := extractDirChain(srcPath)
		baseName := filepath.Base(srcPath)
		var parsed *domain.ParsedMedia
		var media *domain.MediaInfo
		var metaErr error

		// 1. 优先通过 MediaChain 完整识别（L1 词法 + L2 TMDB 中文元数据 + 二级分类）；
		//    若调用方显式指定了 tmdbid/doubanid/bangumiid，则精准刮削对应词条。
		if explicitExternalID {
			if s.deps.Recognizer != nil {
				parsed, _ = s.deps.Recognizer.Parse(runCtx, baseName, "", dirChain, !isBlurayDir)
			}
			if s.deps.Metadata != nil {
				hintType := domain.NormalizeMediaType(req.MediaType)
				if hintType == domain.MediaTypeUnknown && parsed != nil {
					hintType = parsed.Type
				}
				scrapeSeason := 0
				if req.Season != nil && *req.Season > 0 {
					scrapeSeason = *req.Season
				}
				qCtx, cancel := context.WithTimeout(runCtx, 20*time.Second)
				res, err := s.deps.Metadata.Scrape(qCtx, metadata.ScrapeQuery{
					TMDBID:        req.TMDBID,
					DoubanID:      strings.TrimSpace(req.DoubanID),
					BangumiID:     req.BangumiID,
					MediaType:     hintType,
					Season:        scrapeSeason,
					EpisodeGroup:  episodeGroup,
					RecognizeMode: true,
				})
				cancel()
				if err != nil {
					metaErr = err
				} else if res != nil && res.Media != nil {
					media = res.Media
					if media.Category == "" && s.deps.CategoryMatcher != nil {
						media.Category = s.deps.CategoryMatcher.MatchMediaInfo(media)
					}
				}
			}
		} else if s.deps.MediaChain != nil {
			qCtx, cancel := context.WithTimeout(runCtx, 20*time.Second)
			parsed, media, metaErr = s.deps.MediaChain.Recognize(qCtx, baseName, "", dirChain, !isBlurayDir)
			cancel()
		} else if s.deps.Recognizer != nil {
			parsed, _ = s.deps.Recognizer.Parse(runCtx, baseName, "", dirChain, !isBlurayDir)
		}

		// 在合成兜底 MediaInfo 前检查是否真正命中有效外部元数据 ID
		recognized := hasValidManualMetadata(media)

		// 强制覆写季号、集数、集数偏移、Part、剧集组并重算 SeasonEpisode，确保预览=实盘=DB
		parsed = applyManualOverridesToParsed(parsed, req.Season, req.Episodes, req.EpisodeOffset, partHintReq, episodeGroup)

		mType := domain.NormalizeMediaType(req.MediaType)
		if mType == domain.MediaTypeUnknown && media != nil && media.Type != domain.MediaTypeUnknown {
			mType = media.Type
		}
		if mType == domain.MediaTypeUnknown && parsed != nil {
			mType = parsed.Type
		}
		if mType == domain.MediaTypeUnknown {
			mType = domain.MediaTypeMovie
		}
		if media == nil {
			title := baseName
			year := ""
			tmdbID := req.TMDBID
			if parsed != nil {
				if strings.TrimSpace(parsed.Title) != "" {
					title = strings.TrimSpace(parsed.Title)
				}
				year = strings.TrimSpace(parsed.Year)
				if tmdbID <= 0 && parsed.ExplicitTMDBID != nil {
					tmdbID = *parsed.ExplicitTMDBID
				}
			}
			media = &domain.MediaInfo{
				Title:  title,
				Year:   year,
				Type:   mType,
				TMDBID: tmdbID,
			}
		} else {
			if media.Type == "" || media.Type == domain.MediaTypeUnknown {
				media.Type = mType
			}
			if strings.TrimSpace(media.Title) == "" && parsed != nil {
				media.Title = strings.TrimSpace(parsed.Title)
			}
			if strings.TrimSpace(media.Year) == "" && parsed != nil {
				media.Year = strings.TrimSpace(parsed.Year)
			}
		}
		if req.Season != nil && *req.Season >= 0 {
			sn := *req.Season
			media.Season = &sn
		}
		if media.Category == "" && s.deps.CategoryMatcher != nil {
			media.Category = strings.TrimSpace(s.deps.CategoryMatcher.MatchMediaInfo(media))
		}

		// 逐项解析目标存储与根目录：显式 target_storage → Directories 目录规则 → 旧历史 dest_storage → local
		itemDestStorage, itemDestRoot := s.resolveManualItemDestStorageAndRoot(
			runCtx, srcPath, mType, media.Category, explicitTargetStorage, explicitDestRoot, primarySnap,
		)

		rawTarget := ""
		if len(items) == 1 && explicitRelTarget != "" {
			rawTarget = explicitRelTarget
		}
		if rawTarget == "" && parsed != nil {
			ext := metainfo.ExtractSafeMediaExt(srcPath)
			if ext == "" {
				ext = ".mkv"
			}
			tpl := s.loadConfiguredRenameFormat(runCtx, mType)
			ctxMap := metainfo.BuildRenameContext(parsed, media, ext)
			rendered, rerr := metainfo.RenderRenamePath(tpl, ctxMap, "")
			if rerr != nil || strings.TrimSpace(rendered) == "" {
				fallbackTpl := metainfo.MovieLibraryFormat
				if mType == domain.MediaTypeTV {
					fallbackTpl = metainfo.TVLibraryFormat
				}
				if fallbackTpl != tpl {
					rendered, rerr = metainfo.RenderRenamePath(fallbackTpl, ctxMap, "")
				}
			}
			if rerr == nil && strings.TrimSpace(rendered) != "" {
				useTypeDir, useCatDir := s.resolveDirectoryFolderFlagsForItem(
					runCtx, srcPath, mType, media.Category, itemDestRoot, req.LibraryTypeFolder, req.LibraryCategoryFolder,
				)
				rawTarget = applyFolderPrefixes(rendered, mType, media.Category, useTypeDir, useCatDir)
			}
		}
		if rawTarget == "" {
			rawTarget = baseName
		}
		if isBlurayDir && !(len(items) == 1 && explicitRelTarget != "") {
			if renderedRel, rerr := domain.NewMediaRelPath(rawTarget); rerr == nil {
				partHint := partHintReq
				if partHint == "" && parsed != nil {
					partHint = strings.TrimSpace(parsed.Part)
				}
				if bdRel, berr := chain.BuildBlurayTargetRelPath(renderedRel, mType, partHint, blurayTotal, srcPath); berr == nil {
					rawTarget = bdRel.String()
				}
			}
		}
		return manualResolveResult{
			rawTarget:   rawTarget,
			destStorage: itemDestStorage,
			destRoot:    itemDestRoot,
			parsed:      parsed,
			media:       media,
			isBlurayDir: isBlurayDir,
			recognized:  recognized,
			metaErr:     metaErr,
		}
	}

	if req.DryRun {
		previewItems := make([]map[string]any, 0, len(items))
		usedPreviewTargets := make(map[string]int, len(items))
		for idx, it := range items {
			_, itemSnaps := resolveItemOldLogIDsAndSnaps(idx, it.Path)
			var primarySnap *transferHistoryDestSnapshot
			if len(itemSnaps) > 0 {
				primarySnap = itemSnaps[0]
			}
			resolved := resolveRelPath(ctx, it.Path, primarySnap)
			rawTarget := resolved.rawTarget
			if resolved.isBlurayDir {
				rawTarget = dedupManualBlurayRelPath(rawTarget, usedPreviewTargets)
			}
			fullTarget := rawTarget
			if resolved.destRoot != "" {
				fullTarget = strings.TrimRight(resolved.destRoot, "/") + "/" + strings.TrimLeft(rawTarget, "/")
			}
			previewItems = append(previewItems, map[string]any{
				"src":            it.Path,
				"source":         it.Path,
				"target_path":    rawTarget,
				"target":         fullTarget,
				"target_storage": resolved.destStorage,
				"dest_root":      resolved.destRoot,
				"is_bluray_dir":  resolved.isBlurayDir,
				"parsed":         resolved.parsed,
			})
		}
		writeJSON(w, http.StatusOK, APIResponse{
			Success: true,
			Data:    map[string]any{"items": previewItems},
		})
		return
	}

	if s.deps.TransferChain == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "整理链未初始化"})
		return
	}

	// 注入统一 trace_id，便于在「实时日志 -> 整理入库 / 链路」中串联整次手动整理流程
	ctx, traceID := logging.EnsureTraceID(ctx)
	manualStart := time.Now()
	var transferLog = s.transferLogger()
	if transferLog != nil {
		actionLabel := "手动整理"
		if isReorgReq {
			actionLabel = "重新整理"
		}
		logDestStorage := explicitTargetStorage
		if logDestStorage == "" {
			logDestStorage = "auto"
		}
		transferLog.InfoContext(ctx, fmt.Sprintf("收到%s任务（共 %d 项，目标存储 %s）", actionLabel, len(items), logDestStorage),
			"count", len(items),
			"target_storage", logDestStorage,
			"dest_root", explicitDestRoot,
			"transfer_type", req.TransferType,
			"reorganize", isReorgReq,
			"cleanup_old_dest", cleanupOldDest,
		)
	}

	baseOverwriteMode := strings.ToLower(strings.TrimSpace(req.OverwriteMode))
	if baseOverwriteMode == "" && req.Reorganize {
		baseOverwriteMode = "always"
	}

	type manualBatchSummary struct {
		outcomes           []*chain.TransferOutcome
		failedMsgs         []string
		rapidCount         int
		queuedWaitingCount int
		queuedUploadCount  int
		cancelledCount     int
	}

	executeBatch := func(runCtx context.Context, queueKeys []string, itemCtxs []context.Context, itemCancels []context.CancelFunc) manualBatchSummary {
		usedManualCompanions := make(map[string]bool, len(items)*2)
		usedManualBlurayTargets := make(map[string]int, len(items))
		cloudDirItemsCache := make(map[string][]cloud115.FileItem)
		loadCloudDirItems := func(cloudFilePath string) []cloud115.FileItem {
			if s.deps.Cloud115 == nil || strings.TrimSpace(cloudFilePath) == "" {
				return nil
			}
			normFile := path.Clean("/" + strings.TrimLeft(strings.TrimSpace(cloudFilePath), "/"))
			normDir := path.Dir(normFile)
			if normDir == "." || normDir == "" {
				normDir = "/"
			}
			if cached, ok := cloudDirItemsCache[normDir]; ok {
				return cached
			}
			var dirID string
			if normDir == "/" {
				dirID = "0"
			} else if dirItem, err := s.deps.Cloud115.GetItemStrict(runCtx, normDir); err == nil && dirItem != nil {
				dirID = strings.TrimSpace(dirItem.FileID)
			}
			if dirID == "" {
				cloudDirItemsCache[normDir] = nil
				return nil
			}
			list, err := s.deps.Cloud115.ListDir(runCtx, domain.QoSP1Transfer, dirID, normDir)
			if err != nil {
				cloudDirItemsCache[normDir] = nil
				return nil
			}
			cloudDirItemsCache[normDir] = list
			return list
		}
		outcomes := make([]*chain.TransferOutcome, 0, len(items))
		newTransferIDs := make(map[int64]bool, len(items))
		handledOldLogIDs := make([]int64, 0, len(oldLogIDs))
		var failedMsgs []string
		cancelledCount := 0
		if len(items) > 1 && s.deps.TransferChain != nil {
			endBatch := s.deps.TransferChain.BeginBatchScope()
			defer endBatch()
		}
		defer func() {
			for i, qk := range queueKeys {
				if qk != "" && s.deps.TransferChain != nil {
					s.deps.TransferChain.RemovePendingTask(qk)
				}
				if i < len(itemCancels) && itemCancels[i] != nil {
					itemCancels[i]()
				}
			}
		}()

		for idx, it := range items {
			var qKey string
			if idx < len(queueKeys) {
				qKey = queueKeys[idx]
			}
			itemCtx := runCtx
			if idx < len(itemCtxs) && itemCtxs[idx] != nil {
				itemCtx = itemCtxs[idx]
			}
			// 若该排队项在等待期间已被用户从队列取消，或服务停机，立即清理占位并跳过
			if itemCtx.Err() != nil {
				cancelledCount++
				if qKey != "" && s.deps.TransferChain != nil {
					s.deps.TransferChain.RemovePendingTask(qKey)
				}
				if transferLog != nil {
					transferLog.InfoContext(runCtx, fmt.Sprintf("已跳过已取消的整理队列项：%s", filepath.Base(it.Path)),
						"src", it.Path)
				}
				continue
			}
			if qKey != "" && s.deps.TransferChain != nil {
				s.deps.TransferChain.UpdatePendingTask(qKey, func(t *chain.ActiveTransferTask) {
					t.State = "running"
					t.StageLabel = "识别元数据"
				})
			}

			itemReplaceLogIDs, itemOldSnaps := resolveItemOldLogIDsAndSnaps(idx, it.Path)
			var primarySnap *transferHistoryDestSnapshot
			if len(itemOldSnaps) > 0 {
				primarySnap = itemOldSnaps[0]
			}

			srcStorage := normalizeManualStorageSlug(it.Storage)
			if srcStorage == "" {
				srcStorage = "local"
			}
			resolved := resolveRelPath(itemCtx, it.Path, primarySnap)
			if itemCtx.Err() != nil {
				cancelledCount++
				if qKey != "" && s.deps.TransferChain != nil {
					s.deps.TransferChain.RemovePendingTask(qKey)
				}
				continue
			}
			itemDestStorage := resolved.destStorage
			itemDestRoot := resolved.destRoot
			itemOverwriteMode := baseOverwriteMode
			if itemOverwriteMode == "" {
				itemOverwriteMode = s.resolveDirectoryOverwriteMode(itemCtx, itemDestRoot)
			}
			rawTarget := resolved.rawTarget
			parsed := resolved.parsed
			media := resolved.media
			isBlurayDir := resolved.isBlurayDir
			effectiveSrcPath := it.Path
			effectiveSearchRoot := it.SearchRoot
			rawMode := strings.ToLower(strings.TrimSpace(req.TransferType))
			mode := resolveManualTransferMode(srcStorage, itemDestStorage, rawMode)
			remoteFileID := strings.TrimSpace(it.FileID)
			fileSize := it.Size
			adoptedLocalOldDest := false

			// 2A 源文件缺失兜底接管（115 与本地对称支持）：
			// 当原本地下载文件已不存在但旧历史目标文件仍在时，自动接管旧目标完成改名/迁移，防止重新整理直接报文件不存在。
			if srcStorage == "local" && primarySnap != nil {
				if _, srcStatErr := os.Stat(effectiveSrcPath); os.IsNotExist(srcStatErr) {
					oldDestStor := normalizeManualStorageSlug(primarySnap.DestStorage)
					oldIsCloud := oldDestStor == "u115" || strings.TrimSpace(primarySnap.CloudPath) != ""
					if oldIsCloud && itemDestStorage == "u115" {
						oldCloud := strings.TrimSpace(primarySnap.CloudPath)
						if oldCloud == "" {
							oldCloud = strings.TrimSpace(primarySnap.Dest)
						}
						oldFID := strings.TrimSpace(primarySnap.RemoteFileID)
						cloudExists := false
						if s.deps.Cloud115 != nil && oldCloud != "" {
							if cItem, cerr := s.deps.Cloud115.GetItemStrict(itemCtx, oldCloud); cerr == nil && cItem != nil {
								cloudExists = true
								if oldFID == "" {
									oldFID = strings.TrimSpace(cItem.FileID)
								}
								if fileSize <= 0 && cItem.Size > 0 {
									fileSize = cItem.Size
								}
							}
						} else if oldFID != "" && oldCloud != "" {
							cloudExists = true
						}
						if cloudExists && oldCloud != "" {
							srcStorage = "u115"
							effectiveSrcPath = oldCloud
							remoteFileID = oldFID
							mode = chain.TransferModeCloud115Move
							isBlurayDir = false
							if transferLog != nil {
								transferLog.InfoContext(runCtx, fmt.Sprintf("重新整理源文件已不存在，自动降级为 115 云端改名移动：%s", oldCloud),
									"orig_src", it.Path, "old_cloud_path", oldCloud, "old_file_id", oldFID)
							}
						}
					} else if !oldIsCloud && strings.TrimSpace(primarySnap.Dest) != "" {
						oldLocalDest := strings.TrimSpace(primarySnap.Dest)
						if oldFi, oldStatErr := os.Stat(oldLocalDest); oldStatErr == nil {
							effectiveSrcPath = oldLocalDest
							effectiveSearchRoot = filepath.Dir(oldLocalDest)
							isBlurayDir = chain.IsLocalBlurayDir(oldLocalDest)
							if !oldFi.IsDir() && fileSize <= 0 {
								fileSize = oldFi.Size()
							}
							if itemDestStorage == "local" {
								mode = chain.TransferModeLocalMove
							} else if itemDestStorage == "u115" {
								adoptedLocalOldDest = true
								mode = resolveManualTransferMode("local", "u115", rawMode)
							}
							if transferLog != nil {
								transferLog.InfoContext(runCtx, fmt.Sprintf("重新整理源文件已不存在，自动接管旧本地目标：%s（模式 %s）", oldLocalDest, string(mode)),
									"orig_src", it.Path, "old_local_dest", oldLocalDest, "target_storage", itemDestStorage)
							}
						}
					}
				}
			}

			season := 0
			hasSeason := false
			if req.Season != nil && *req.Season >= 0 {
				season = *req.Season
				hasSeason = true
			} else if parsed != nil && parsed.BeginSeason != nil && *parsed.BeginSeason >= 0 {
				season = *parsed.BeginSeason
				hasSeason = true
			} else if media != nil && media.Type == domain.MediaTypeTV && !isBlurayDir {
				// 绝对集番剧等缺省季号的剧集在重命名模板中默认归入 Season 01，同步写入 S01
				season = 1
				hasSeason = true
			}
			var episodes []int
			if parsed != nil {
				if len(parsed.EpisodeList) > 0 {
					episodes = append([]int(nil), parsed.EpisodeList...)
				} else if parsed.BeginEpisode != nil {
					start := *parsed.BeginEpisode
					end := start
					if parsed.EndEpisode != nil && *parsed.EndEpisode >= start {
						end = *parsed.EndEpisode
					}
					for ep := start; ep <= end; ep++ {
						episodes = append(episodes, ep)
					}
				}
			} else if len(req.Episodes) > 0 {
				episodes = append([]int(nil), req.Episodes...)
			}
			var cloudDirItems []cloud115.FileItem
			if srcStorage == "local" {
				if isBlurayDir {
					fileSize = chain.CalcBlurayDirSize(effectiveSrcPath)
				} else if fi, serr := os.Stat(effectiveSrcPath); serr == nil && !fi.IsDir() {
					fileSize = fi.Size()
				}
			} else if srcStorage == "u115" && s.deps.Cloud115 != nil && strings.TrimSpace(effectiveSrcPath) != "" {
				cloudDirItems = loadCloudDirItems(effectiveSrcPath)
				if remoteFileID == "" || fileSize <= 0 {
					targetBase := path.Base(path.Clean("/" + strings.TrimLeft(strings.TrimSpace(effectiveSrcPath), "/")))
					for _, ci := range cloudDirItems {
						if ci.IsDir {
							continue
						}
						if strings.EqualFold(ci.Name, targetBase) || (remoteFileID != "" && ci.FileID == remoteFileID) {
							if remoteFileID == "" && strings.TrimSpace(ci.FileID) != "" {
								remoteFileID = strings.TrimSpace(ci.FileID)
							}
							if fileSize <= 0 && ci.Size > 0 {
								fileSize = ci.Size
							}
							break
						}
					}
				}
				if remoteFileID == "" || fileSize <= 0 {
					if item, ierr := s.deps.Cloud115.GetItemStrict(itemCtx, effectiveSrcPath); ierr == nil && item != nil {
						if fileSize <= 0 && item.Size > 0 {
							fileSize = item.Size
						}
						if remoteFileID == "" && strings.TrimSpace(item.FileID) != "" {
							remoteFileID = strings.TrimSpace(item.FileID)
						}
					}
				}
			}
			// 硬护栏：实际执行整理且未命中任何有效外部元数据 ID（且未由调用方显式指定外部 ID）时，
			// 严禁静默降级用裸文件名上传 115 或写入媒体库/STRM，拦截为整理失败并写入 status=0 历史。
			if !resolved.recognized && !explicitExternalID {
				reason := "元数据识别失败或超时，已阻止未识别文件名入库"
				if resolved.metaErr != nil {
					reason = fmt.Sprintf("元数据识别失败或超时，已阻止未识别文件名入库（%v）", resolved.metaErr)
				}
				blockedTask := chain.TransferTask{
					Mode:            mode,
					SrcStorage:      srcStorage,
					SrcPath:         effectiveSrcPath,
					SrcRemoteFileID: remoteFileID,
					DestStorage:     itemDestStorage,
					DestRoot:        itemDestRoot,
					StorageSlug:     "u115",
					Parsed:          parsed,
					Media:           media,
					SubscribeID:     req.SubscribeID,
					Season:          season,
					HasSeason:       hasSeason,
					Episodes:        episodes,
					EpisodeGroup:    episodeGroup,
					FileSize:        fileSize,
					DownloadHash:    strings.ToLower(strings.TrimSpace(req.DownloadHash)),
					// 拦截失败绝不替换/删除原成功历史记录，保留旧目标快照供后续重新整理
					ReplaceLogIDs: nil,
				}
				tid := s.deps.TransferChain.RecordBlockedFailure(itemCtx, blockedTask, reason)
				if tid == 0 && s.deps.DB != nil {
					if histID, herr := recordBlockedTransferHistoryFallback(itemCtx, s.deps.DB, blockedTask, reason); herr == nil {
						tid = histID
					}
				}
				if tid > 0 {
					newTransferIDs[tid] = true
				}
				if qKey != "" && s.deps.TransferChain != nil {
					s.deps.TransferChain.RemovePendingTask(qKey)
				}
				if transferLog != nil {
					transferLog.ErrorContext(runCtx, fmt.Sprintf("手动整理已拦截：%s（%s）", filepath.Base(effectiveSrcPath), reason),
						"src", effectiveSrcPath, "src_storage", srcStorage, "dest_storage", itemDestStorage, "transfer_id", tid, "error", reason)
				}
				failedMsgs = append(failedMsgs, filepath.Base(effectiveSrcPath)+": "+reason)
				continue
			}

			if isBlurayDir {
				rawTarget = dedupManualBlurayRelPath(rawTarget, usedManualBlurayTargets)
			}
			relPath, err := domain.NewMediaRelPath(rawTarget)
			if err != nil {
				if qKey != "" && s.deps.TransferChain != nil {
					s.deps.TransferChain.RemovePendingTask(qKey)
				}
				if s.deps.TransferChain != nil {
					s.deps.TransferChain.RecordBlockedFailure(itemCtx, chain.TransferTask{
						Mode:            mode,
						SrcStorage:      srcStorage,
						SrcPath:         effectiveSrcPath,
						SrcRemoteFileID: remoteFileID,
						DestStorage:     itemDestStorage,
						DestRoot:        itemDestRoot,
						StorageSlug:     "u115",
						Parsed:          parsed,
						Media:           media,
						SubscribeID:     req.SubscribeID,
						Season:          season,
						HasSeason:       hasSeason,
						Episodes:        episodes,
						EpisodeGroup:    episodeGroup,
						FileSize:        fileSize,
						DownloadHash:    strings.ToLower(strings.TrimSpace(req.DownloadHash)),
					}, "目标路径校验失败："+err.Error())
				}
				failedMsgs = append(failedMsgs, filepath.Base(effectiveSrcPath)+": "+err.Error())
				if transferLog != nil {
					transferLog.ErrorContext(runCtx, fmt.Sprintf("手动整理路径校验失败：%s（%s）", filepath.Base(effectiveSrcPath), err.Error()),
						"src", effectiveSrcPath, "raw_target", rawTarget, "error", err.Error())
				}
				continue
			}
			var strategyOverride domain.NonRapidStrategy
			if strings.TrimSpace(req.NonRapidStrategy) != "" {
				strategyOverride = domain.NormalizeNonRapidStrategy(req.NonRapidStrategy)
			}
			var companions []chain.CompanionFile
			if srcStorage == "local" && !isBlurayDir {
				companions = chain.CollectLocalCompanionFiles(effectiveSrcPath, effectiveSearchRoot, relPath.Base(), usedManualCompanions)
			} else if srcStorage == "u115" && !isBlurayDir && len(cloudDirItems) > 0 {
				cloudEntries := make([]chain.CloudCompanionEntry, 0, len(cloudDirItems))
				for _, ci := range cloudDirItems {
					cloudEntries = append(cloudEntries, chain.CloudCompanionEntry{
						Name:         ci.Name,
						Path:         ci.Path,
						RemoteFileID: ci.FileID,
						Size:         ci.Size,
						IsDir:        ci.IsDir,
					})
				}
				companions = chain.CollectCloudCompanionFiles(effectiveSrcPath, relPath.Base(), cloudEntries, usedManualCompanions)
			}

			var replaceOldTargets []chain.ReplacedTargetSnapshot
			if cleanupOldDest && len(itemOldSnaps) > 0 {
				replaceOldTargets = make([]chain.ReplacedTargetSnapshot, 0, len(itemOldSnaps))
				for sIdx, snap := range itemOldSnaps {
					replaceOldTargets = append(replaceOldTargets, chain.ReplacedTargetSnapshot{
						LogID:        snap.LogID,
						Dest:         snap.Dest,
						DestStorage:  snap.DestStorage,
						RemoteFileID: snap.RemoteFileID,
						CloudPath:    snap.CloudPath,
						StrmPath:     snap.StrmPath,
						AdoptedAsSrc: adoptedLocalOldDest && sIdx == 0,
					})
				}
			}

			// 交由 TransferChain.Execute 接管实时队列展示前先移除占位 key，避免整理列表出现重复两行
			if qKey != "" && s.deps.TransferChain != nil {
				s.deps.TransferChain.RemovePendingTask(qKey)
			}
			asyncUpload := !isBlurayDir && (mode == chain.TransferModeLocalUpload115 || mode == chain.TransferModeLocalRapid115)
			outcome, err := s.deps.TransferChain.Execute(itemCtx, chain.TransferTask{
				Mode:                     mode,
				OverwriteMode:            itemOverwriteMode,
				CompanionFiles:           companions,
				SrcStorage:               srcStorage,
				SrcPath:                  effectiveSrcPath,
				SrcRemoteFileID:          remoteFileID,
				DestStorage:              itemDestStorage,
				DestRoot:                 itemDestRoot,
				StorageSlug:              "u115",
				MediaRelPath:             relPath,
				Parsed:                   parsed,
				Media:                    media,
				SubscribeID:              req.SubscribeID,
				Season:                   season,
				HasSeason:                hasSeason,
				Episodes:                 episodes,
				EpisodeGroup:             episodeGroup,
				FileSize:                 fileSize,
				DownloadHash:             strings.ToLower(strings.TrimSpace(req.DownloadHash)),
				NonRapidStrategyOverride: strategyOverride,
				AsyncUpload:              asyncUpload,
				ReplaceLogIDs:            itemReplaceLogIDs,
				ReplaceOldTargets:        replaceOldTargets,
			})
			if err != nil {
				failedMsgs = append(failedMsgs, filepath.Base(it.Path)+": "+err.Error())
				continue
			}
			// 仅当本次整理真正成功（或进入异步上传队列）时，才记录并清理被替换的旧历史记录；失败绝不误删旧历史
			if outcome != nil && outcome.Status && outcome.TransferID > 0 {
				newTransferIDs[outcome.TransferID] = true
				handledOldLogIDs = append(handledOldLogIDs, itemReplaceLogIDs...)
			}
			outcomes = append(outcomes, outcome)
		}

		// 重新整理收尾：仅清理已真正成功替换的旧历史记录（与底层按 src 去重双保险），绝不删除失败项的原历史
		if len(handledOldLogIDs) > 0 && s.deps.DB != nil && len(newTransferIDs) > 0 {
			seenDel := make(map[int64]bool, len(handledOldLogIDs))
			for _, oldID := range handledOldLogIDs {
				if oldID > 0 && !seenDel[oldID] && !newTransferIDs[oldID] {
					seenDel[oldID] = true
					_ = s.deps.DB.DeleteTransferHistory(runCtx, oldID)
				}
			}
		}

		summary := manualBatchSummary{
			outcomes:       outcomes,
			failedMsgs:     failedMsgs,
			cancelledCount: cancelledCount,
		}
		for _, oc := range outcomes {
			if oc == nil {
				continue
			}
			if oc.Rapid {
				summary.rapidCount++
			}
			if oc.Queued {
				if oc.QueueState == "waiting_rapid" {
					summary.queuedWaitingCount++
				} else {
					summary.queuedUploadCount++
				}
			}
		}

		if transferLog != nil {
			if len(outcomes) == 0 && cancelledCount == len(items) {
				transferLog.InfoContext(runCtx, fmt.Sprintf("后台整理队列任务已全部取消（共 %d 项）", len(items)),
					"total", len(items), "cancelled", cancelledCount, "span_ms", time.Since(manualStart).Milliseconds())
			} else if len(outcomes) == 0 {
				transferLog.ErrorContext(runCtx, fmt.Sprintf("手动整理全部失败（共 %d 项）：%s", len(items), strings.Join(failedMsgs, "; ")),
					"total", len(items), "failed", len(failedMsgs), "span_ms", time.Since(manualStart).Milliseconds())
			} else if len(failedMsgs) > 0 {
				transferLog.WarnContext(runCtx, fmt.Sprintf("手动整理部分完成：成功 %d / 失败 %d", len(outcomes), len(failedMsgs)),
					"total", len(items), "succeeded", len(outcomes), "failed", len(failedMsgs), "span_ms", time.Since(manualStart).Milliseconds())
			} else if summary.queuedWaitingCount > 0 || summary.queuedUploadCount > 0 {
				transferLog.InfoContext(runCtx, fmt.Sprintf("手动整理已受理：秒传 %d，延迟等待秒传 %d，后台上传 %d", summary.rapidCount, summary.queuedWaitingCount, summary.queuedUploadCount),
					"total", len(items), "rapid", summary.rapidCount, "waiting_rapid", summary.queuedWaitingCount, "uploading", summary.queuedUploadCount, "span_ms", time.Since(manualStart).Milliseconds())
			} else {
				transferLog.InfoContext(runCtx, fmt.Sprintf("手动整理任务完成（共 %d 项全部成功，其中 115 秒传 %d 项）", len(outcomes), summary.rapidCount),
					"total", len(items), "succeeded", len(outcomes), "rapid", summary.rapidCount, "span_ms", time.Since(manualStart).Milliseconds())
			}
		}
		return summary
	}

	// 后台队列模式：立即将所有待整理项注册到活跃整理列表（支持整理页/顶栏实时进度与单项取消），随后异步顺序执行
	if req.Background {
		bgCtx := logging.WithTraceID(s.deps.TransferChain.BackgroundContext(), traceID)
		queueKeys := make([]string, len(items))
		itemCtxs := make([]context.Context, len(items))
		itemCancels := make([]context.CancelFunc, len(items))
		startedBase := time.Now()
		rawMode := strings.ToLower(strings.TrimSpace(req.TransferType))

		for i, it := range items {
			srcStorage := strings.ToLower(strings.TrimSpace(it.Storage))
			if srcStorage == "" {
				srcStorage = "local"
			}
			qKey := fmt.Sprintf("manual:%s:%04d", traceID, i)
			itemCtx, itemCancel := context.WithCancel(bgCtx)
			queueKeys[i] = qKey
			itemCtxs[i] = itemCtx
			itemCancels[i] = itemCancel

			title := strings.TrimSpace(it.Name)
			if title == "" {
				title = filepath.Base(it.Path)
			}
			totalBytes := it.Size
			if totalBytes <= 0 && srcStorage == "local" {
				if fi, serr := os.Stat(it.Path); serr == nil && !fi.IsDir() {
					totalBytes = fi.Size()
				}
			}
			_, itemSnaps := resolveItemOldLogIDsAndSnaps(i, it.Path)
			var primarySnap *transferHistoryDestSnapshot
			if len(itemSnaps) > 0 {
				primarySnap = itemSnaps[0]
			}
			hintDestStorage, _ := s.resolveManualItemDestStorageAndRoot(
				ctx, it.Path, domain.NormalizeMediaType(req.MediaType), "", explicitTargetStorage, explicitDestRoot, primarySnap,
			)
			mode := resolveManualTransferMode(srcStorage, hintDestStorage, rawMode)
			s.deps.TransferChain.EnqueuePendingTask(qKey, chain.ActiveTransferTask{
				Key:         qKey,
				Title:       title,
				Src:         it.Path,
				Mode:        string(mode),
				State:       "queued",
				StageLabel:  "等待整理",
				TotalBytes:  totalBytes,
				CanCancel:   true,
				StartedAt:   startedBase.Add(time.Duration(i) * time.Millisecond).Format("2006-01-02 15:04:05.000"),
				MediaType:   strings.TrimSpace(req.MediaType),
				SrcStorage:  srcStorage,
				DestStorage: hintDestStorage,
			}, itemCancel)
		}

		go func() {
			_ = executeBatch(bgCtx, queueKeys, itemCtxs, itemCancels)
		}()

		writeJSON(w, http.StatusOK, APIResponse{
			Success: true,
			Message: fmt.Sprintf("已添加 %d 项到整理列表，正在后台顺序整理", len(items)),
			Data: map[string]any{
				"background": true,
				"queued":     len(items),
				"trace_id":   traceID,
			},
		})
		return
	}

	summary := executeBatch(ctx, nil, nil, nil)
	outcomes := summary.outcomes
	failedMsgs := summary.failedMsgs
	rapidCount := summary.rapidCount
	queuedWaitingCount := summary.queuedWaitingCount
	queuedUploadCount := summary.queuedUploadCount

	if len(outcomes) == 0 {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: strings.Join(failedMsgs, "; "), Data: map[string]any{"trace_id": traceID}})
		return
	}
	msg := "整理执行完成"
	switch {
	case len(failedMsgs) > 0:
		msg = fmt.Sprintf("已完成 %d/%d 项（失败：%s）", len(outcomes), len(items), strings.Join(failedMsgs, "; "))
	case len(outcomes) == 1 && outcomes[0].Queued && outcomes[0].QueueState == "waiting_rapid":
		msg = "未命中 115 秒传，已进入延迟秒传等待队列"
	case len(outcomes) == 1 && outcomes[0].Queued:
		msg = "未命中 115 秒传，已转入后台分片上传（可在进度条查看实时速度）"
	case len(outcomes) == 1 && outcomes[0].Rapid:
		msg = "115 秒传完成"
	case queuedWaitingCount > 0 || queuedUploadCount > 0:
		msg = fmt.Sprintf("已受理 %d 项（115 秒传 %d，延迟秒传 %d，后台上传 %d）", len(outcomes), rapidCount, queuedWaitingCount, queuedUploadCount)
	case rapidCount == len(outcomes) && rapidCount > 0:
		msg = fmt.Sprintf("全部 %d 项 115 秒传完成", rapidCount)
	}
	var data any = outcomes
	if len(items) == 1 {
		data = outcomes[0]
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: msg, Data: data})
}

func (s *Server) handleTransferQueue(w http.ResponseWriter, _ *http.Request) {
	if s.deps.TransferChain == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	tasks := s.deps.TransferChain.ActiveTasks()
	if tasks == nil {
		tasks = []chain.ActiveTransferTask{}
	}
	writeJSON(w, http.StatusOK, tasks)
}

func (s *Server) handleTransferQueueForceUpload(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Key string `json:"key"`
	}
	if err := decodeJSONBody(r, &body); err != nil || strings.TrimSpace(body.Key) == "" {
		writeDetailError(w, http.StatusBadRequest, "缺少任务标识 key")
		return
	}
	if s.deps.TransferChain == nil || !s.deps.TransferChain.ForceUploadNow(strings.TrimSpace(body.Key)) {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "任务不存在或已进入上传阶段"})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "已触发立即上传至 115"})
}

func (s *Server) handleTransferQueueCancel(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Key string `json:"key"`
	}
	if err := decodeJSONBody(r, &body); err != nil || strings.TrimSpace(body.Key) == "" {
		writeDetailError(w, http.StatusBadRequest, "缺少任务标识 key")
		return
	}
	if s.deps.TransferChain == nil || !s.deps.TransferChain.CancelTask(strings.TrimSpace(body.Key)) {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "任务已结束或无法取消"})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "已发送取消指令（已传分片保留续传）"})
}

// Cloud115UploadPolicyConfigKey 是 systemconfig 中持久化 115 秒传与上传策略的键名。
const Cloud115UploadPolicyConfigKey = "Cloud115UploadPolicy"

// LoadCloud115UploadPolicy 从数据库加载 115 秒传与上传策略（未配置时返回安全默认值）。
func LoadCloud115UploadPolicy(ctx context.Context, database *db.DB) domain.Cloud115UploadPolicy {
	pol := domain.DefaultCloud115UploadPolicy()
	if database == nil {
		return pol
	}
	raw, ok, err := database.GetConfig(ctx, Cloud115UploadPolicyConfigKey)
	if err != nil || !ok || raw == nil {
		return pol
	}
	b, merr := json.Marshal(raw)
	if merr != nil {
		return pol
	}
	if err := json.Unmarshal(b, &pol); err != nil {
		return domain.DefaultCloud115UploadPolicy()
	}
	return pol.Normalized()
}

func (s *Server) handleGetCloud115UploadPolicy(w http.ResponseWriter, r *http.Request) {
	pol := LoadCloud115UploadPolicy(r.Context(), s.deps.DB)
	if s.deps.TransferChain != nil {
		pol = s.deps.TransferChain.UploadPolicy()
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Data:    pol,
	})
}

func (s *Server) handleSaveCloud115UploadPolicy(w http.ResponseWriter, r *http.Request) {
	pol := LoadCloud115UploadPolicy(r.Context(), s.deps.DB)
	if err := decodeJSONBody(r, &pol); err != nil {
		writeDetailError(w, http.StatusBadRequest, "115 上传策略参数格式无效")
		return
	}
	pol = pol.Normalized()
	if s.deps.DB != nil {
		if err := s.deps.DB.SetConfig(r.Context(), Cloud115UploadPolicyConfigKey, pol); err != nil {
			writeDetailError(w, http.StatusInternalServerError, "保存 115 上传策略失败")
			return
		}
	}
	if s.deps.TransferChain != nil {
		s.deps.TransferChain.SetUploadPolicy(pol)
	}
	if transferLog := s.transferLogger(); transferLog != nil {
		transferLog.InfoContext(r.Context(), fmt.Sprintf("已更新 115 秒传与上传策略（非秒传方案：%s，并发：%d）", pol.NonRapidStrategy, pol.MaxUploadTasks),
			"non_rapid_strategy", string(pol.NonRapidStrategy),
			"delay_upload_seconds", pol.DelayUploadSeconds,
			"instant_check_interval", pol.InstantCheckInterval,
			"instant_check_count", pol.InstantCheckCount,
			"small_file_threshold_mb", pol.SmallFileThresholdMB,
			"pre_upload_local_strm", pol.PreUploadLocalStrm,
			"max_upload_tasks", pol.MaxUploadTasks,
		)
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Message: "115 秒传与上传策略已保存并生效",
		Data:    pol,
	})
}

func (s *Server) handleTransferNow(w http.ResponseWriter, r *http.Request) {
	if s.deps.Logs != nil {
		s.deps.Logs.Logger(domain.ScopeTransfer).Info("收到立即整理触发请求", "method", r.Method)
	}
	if s.deps.Scheduler != nil {
		_ = s.deps.Scheduler.TriggerAsync(scheduler.JobTransfer)
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "已触发立即整理"})
}

func (s *Server) loadConfiguredRenameFormat(ctx context.Context, mType domain.MediaType) string {
	key := "MOVIE_RENAME_FORMAT"
	if mType == domain.MediaTypeTV {
		key = "TV_RENAME_FORMAT"
	}
	if s.deps.DB != nil {
		for _, dbKey := range []string{"Env:" + key, key} {
			if v, ok, _ := s.deps.DB.GetConfig(ctx, dbKey); ok {
				if str, isStr := v.(string); isStr && strings.TrimSpace(str) != "" {
					return strings.TrimSpace(str)
				}
			}
		}
	}
	if s.deps.Config != nil {
		if str := strings.TrimSpace(s.deps.Config.GetString(ctx, key, "")); str != "" {
			return str
		}
	}
	if mType == domain.MediaTypeTV {
		return metainfo.TVLibraryFormat
	}
	return metainfo.MovieLibraryFormat
}

func (s *Server) resolveDirectoryFolderFlags(ctx context.Context, destRoot string, reqType, reqCat *bool) (useTypeFolder bool, useCategoryFolder bool) {
	useTypeFolder = false
	useCategoryFolder = true
	if s.deps.DB != nil {
		if raw, ok, _ := s.deps.DB.GetConfig(ctx, "Directories"); ok {
			if arr, ok := raw.([]any); ok {
				normDest := strings.TrimRight(strings.TrimSpace(destRoot), "/")
				var matched map[string]any
				var firstFallback map[string]any
				for _, item := range arr {
					m, ok := item.(map[string]any)
					if !ok {
						continue
					}
					if firstFallback == nil {
						firstFallback = m
					}
					lp := strings.TrimRight(strings.TrimSpace(fmt.Sprint(m["library_path"])), "/")
					if lp == "<nil>" {
						lp = ""
					}
					if normDest != "" && lp == normDest {
						matched = m
						break
					}
				}
				if matched == nil {
					matched = firstFallback
				}
				if matched != nil {
					if v, exists := matched["library_type_folder"]; exists {
						if b, isB := v.(bool); isB {
							useTypeFolder = b
						}
					}
					if v, exists := matched["library_category_folder"]; exists {
						if b, isB := v.(bool); isB {
							useCategoryFolder = b
						}
					}
				}
			}
		}
	}
	if reqType != nil {
		useTypeFolder = *reqType
	}
	if reqCat != nil {
		useCategoryFolder = *reqCat
	}
	return useTypeFolder, useCategoryFolder
}

func (s *Server) resolveDirectoryOverwriteMode(ctx context.Context, destRoot string) string {
	if s.deps.DB == nil {
		return ""
	}
	raw, ok, err := s.deps.DB.GetConfig(ctx, "Directories")
	if err != nil || !ok || raw == nil {
		return ""
	}
	arr, ok := raw.([]any)
	if !ok {
		return ""
	}
	normDest := strings.TrimRight(strings.TrimSpace(destRoot), "/")
	firstMode := ""
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		ov := strings.ToLower(strings.TrimSpace(fmt.Sprint(m["overwrite_mode"])))
		if ov == "<nil>" {
			ov = ""
		}
		if firstMode == "" && ov != "" {
			firstMode = ov
		}
		lp := strings.TrimRight(strings.TrimSpace(fmt.Sprint(m["library_path"])), "/")
		if normDest != "" && lp != "" && lp == normDest && ov != "" {
			return ov
		}
	}
	return firstMode
}

func applyFolderPrefixes(rendered string, mType domain.MediaType, category string, useTypeFolder, useCategoryFolder bool) string {
	var prefixes []string
	if useTypeFolder {
		if mType == domain.MediaTypeTV {
			prefixes = append(prefixes, "电视剧")
		} else {
			prefixes = append(prefixes, "电影")
		}
	}
	if useCategoryFolder && strings.TrimSpace(category) != "" {
		prefixes = append(prefixes, strings.TrimSpace(category))
	}
	if len(prefixes) == 0 {
		return rendered
	}
	return strings.Join(prefixes, "/") + "/" + strings.TrimLeft(rendered, "/")
}

func (s *Server) handleTransferNamePreview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	filename := strings.TrimSpace(r.URL.Query().Get("filename"))
	subtitle := strings.TrimSpace(r.URL.Query().Get("subtitle"))
	customFmt := strings.TrimSpace(r.URL.Query().Get("format"))
	fileType := strings.TrimSpace(r.URL.Query().Get("filetype"))
	destRoot := strings.TrimSpace(r.URL.Query().Get("dest_root"))
	episodeOffset := strings.TrimSpace(r.URL.Query().Get("episode_offset"))
	episodeGroup := strings.TrimSpace(r.URL.Query().Get("episode_group"))
	partHint := strings.TrimSpace(r.URL.Query().Get("part"))
	if partHint == "" {
		partHint = strings.TrimSpace(r.URL.Query().Get("episode_part"))
	}
	tmdbID := parseIntQuery(r, "tmdbid", 0)
	var reqTypeDir, reqCatDir *bool
	if raw := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("library_type_folder"))); raw == "true" || raw == "1" {
		b := true
		reqTypeDir = &b
	} else if raw == "false" || raw == "0" {
		b := false
		reqTypeDir = &b
	}
	if raw := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("library_category_folder"))); raw == "true" || raw == "1" {
		b := true
		reqCatDir = &b
	} else if raw == "false" || raw == "0" {
		b := false
		reqCatDir = &b
	}

	var parsed *domain.ParsedMedia
	var media *domain.MediaInfo
	isBlurayPreview := false
	blurayRootForPreview := ""
	parseTarget := filename
	if filename != "" {
		if bdRoot, ok := chain.ResolveBlurayRootDir(filename); ok {
			isBlurayPreview = true
			blurayRootForPreview = bdRoot
			parseTarget = bdRoot
		} else {
			upperSlash := strings.ToUpper(strings.ReplaceAll(filename, `\`, "/"))
			if strings.Contains(upperSlash, "/BDMV/") || strings.HasSuffix(upperSlash, "/BDMV") {
				isBlurayPreview = true
				idx := strings.Index(upperSlash, "/BDMV")
				if idx > 0 {
					blurayRootForPreview = strings.TrimRight(filename[:idx], `/\`)
					if blurayRootForPreview != "" {
						parseTarget = blurayRootForPreview
					}
				}
			}
		}
		isFile := !isBlurayPreview && (metainfo.ExtractSafeMediaExt(parseTarget) != "" || strings.Contains(parseTarget, "/"))
		dirChain := extractDirChain(parseTarget)
		baseInput := parseTarget
		if strings.Contains(parseTarget, "/") {
			baseInput = filepath.Base(parseTarget)
		}
		if tmdbID > 0 {
			if s.deps.Recognizer != nil {
				parsed, _ = s.deps.Recognizer.Parse(ctx, baseInput, subtitle, dirChain, isFile)
			}
			if s.deps.Metadata != nil {
				hintType := domain.NormalizeMediaType(fileType)
				if hintType == domain.MediaTypeUnknown && parsed != nil {
					hintType = parsed.Type
				}
				qCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
				res, err := s.deps.Metadata.Scrape(qCtx, metadata.ScrapeQuery{
					TMDBID:        tmdbID,
					MediaType:     hintType,
					EpisodeGroup:  episodeGroup,
					RecognizeMode: true,
				})
				cancel()
				if err == nil && res != nil && res.Media != nil {
					media = res.Media
					if media.Category == "" && s.deps.CategoryMatcher != nil {
						media.Category = s.deps.CategoryMatcher.MatchMediaInfo(media)
					}
				}
			}
		} else if s.deps.MediaChain != nil {
			qCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
			parsed, media, _ = s.deps.MediaChain.Recognize(qCtx, baseInput, subtitle, dirChain, isFile)
			cancel()
		} else if s.deps.Recognizer != nil {
			parsed, _ = s.deps.Recognizer.Parse(ctx, baseInput, subtitle, dirChain, isFile)
		}
	}

	rendered := ""
	category := ""
	var renderErr string
	resolvedUseTypeDir := false
	resolvedUseCatDir := true
	resolvedDestRoot := destRoot
	resolvedDestStorage := ""
	if parsed != nil {
		// 支持前端手动整理实时预览覆写季号、指定集数、集数偏移、Part 与剧集组，与实际执行共用同一覆写逻辑
		var reqSeason *int
		if rawSeason := strings.TrimSpace(r.URL.Query().Get("season")); rawSeason != "" {
			if sn, err := strconv.Atoi(rawSeason); err == nil && sn >= 0 && sn <= 100 {
				reqSeason = &sn
			}
		}
		var reqEpisodes []int
		if rawEps := strings.TrimSpace(r.URL.Query().Get("episodes")); rawEps != "" {
			for _, seg := range strings.Split(rawEps, ",") {
				seg = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(seg), "E"), "e")
				if ep, err := strconv.Atoi(seg); err == nil && ep >= 0 {
					reqEpisodes = append(reqEpisodes, ep)
				}
			}
		} else if rawEp := strings.TrimSpace(r.URL.Query().Get("episode")); rawEp != "" {
			trimmedEp := strings.TrimPrefix(strings.TrimPrefix(rawEp, "E"), "e")
			if ep, err := strconv.Atoi(trimmedEp); err == nil && ep >= 0 {
				reqEpisodes = append(reqEpisodes, ep)
			}
		}
		parsed = applyManualOverridesToParsed(parsed, reqSeason, reqEpisodes, episodeOffset, partHint, episodeGroup)

		ext := metainfo.ExtractSafeMediaExt(filename)
		if ext == "" {
			ext = ".mkv"
		}
		mType := parsed.Type
		if media != nil && media.Type != "" && media.Type != domain.MediaTypeUnknown {
			mType = media.Type
		}
		if fileType != "" {
			mType = domain.NormalizeMediaType(fileType)
		}
		if mType == "" || mType == domain.MediaTypeUnknown {
			mType = domain.MediaTypeMovie
		}
		if media == nil {
			media = &domain.MediaInfo{
				Title: parsed.Title,
				Year:  parsed.Year,
				Type:  mType,
			}
		} else if media.Category == "" && s.deps.CategoryMatcher != nil {
			media.Category = strings.TrimSpace(s.deps.CategoryMatcher.MatchMediaInfo(media))
		}
		if reqSeason != nil && *reqSeason >= 0 {
			sn := *reqSeason
			media.Season = &sn
		}
		category = strings.TrimSpace(media.Category)

		if ruleSt, ruleRoot, ok := s.matchDirectoryRuleForManual(ctx, filename, mType, category); ok {
			resolvedDestStorage = ruleSt
			if resolvedDestRoot == "" {
				resolvedDestRoot = ruleRoot
			}
		}

		tpl := customFmt
		if tpl == "" {
			tpl = s.loadConfiguredRenameFormat(ctx, mType)
		}
		ctxMap := metainfo.BuildRenameContext(parsed, media, ext)
		if out, err := metainfo.RenderRenamePath(tpl, ctxMap, ""); err != nil {
			renderErr = err.Error()
		} else {
			useTypeDir, useCatDir := s.resolveDirectoryFolderFlagsForItem(ctx, filename, mType, category, resolvedDestRoot, reqTypeDir, reqCatDir)
			resolvedUseTypeDir = useTypeDir
			resolvedUseCatDir = useCatDir
			rendered = applyFolderPrefixes(out, mType, category, useTypeDir, useCatDir)
			if isBlurayPreview {
				if renderedRel, rerr := domain.NewMediaRelPath(rendered); rerr == nil {
					if bdRel, berr := chain.BuildBlurayTargetRelPath(renderedRel, mType, parsed.Part, 1, blurayRootForPreview); berr == nil {
						rendered = bdRel.String()
					}
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: renderErr == "",
		Message: renderErr,
		Data: map[string]any{
			"filename":                filename,
			"name":                    rendered,
			"category":                category,
			"dest_root":               resolvedDestRoot,
			"dest_storage":            resolvedDestStorage,
			"library_type_folder":     resolvedUseTypeDir,
			"library_category_folder": resolvedUseCatDir,
			"is_bluray_dir":           isBlurayPreview,
			"parsed":                  parsed,
			"media":                   media,
		},
	})
}

func dedupManualBlurayRelPath(rawTarget string, used map[string]int) string {
	key := strings.ToLower(strings.TrimSpace(rawTarget))
	if used[key] == 0 {
		used[key] = 1
		return rawTarget
	}
	for n := 2; n < 1000; n++ {
		cand := fmt.Sprintf("%s/Disc %d", strings.TrimRight(rawTarget, "/"), n)
		ck := strings.ToLower(cand)
		if used[ck] == 0 {
			used[ck] = 1
			return cand
		}
	}
	return rawTarget
}

func (s *Server) resolveDefaultLocalLibraryRoot(ctx context.Context) string {
	if s.deps.DB == nil {
		return ""
	}
	raw, ok, err := s.deps.DB.GetConfig(ctx, "Directories")
	if err != nil || !ok || raw == nil {
		return ""
	}
	arr, ok := raw.([]any)
	if !ok {
		return ""
	}
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		lp := strings.TrimSpace(fmt.Sprint(m["library_path"]))
		if lp == "" || lp == "<nil>" {
			continue
		}
		st := strings.ToLower(strings.TrimSpace(fmt.Sprint(m["library_storage"])))
		if st == "" || st == "<nil>" || st == "local" {
			return lp
		}
	}
	return ""
}

// ==================== /api/v1/history/* ====================

func (s *Server) handleHistoryTransferList(w http.ResponseWriter, r *http.Request) {
	title := strings.TrimSpace(r.URL.Query().Get("title"))
	page := parseIntQuery(r, "page", 1)
	count := parseIntQuery(r, "count", 30)
	var statusFilter *bool
	if raw := strings.TrimSpace(r.URL.Query().Get("status")); raw != "" {
		b := raw == "true" || raw == "1"
		statusFilter = &b
	}
	list, total, err := s.deps.DB.ListTransferHistory(r.Context(), title, statusFilter, page, count)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "查询整理历史失败")
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Data: map[string]any{
			"list":  list,
			"total": total,
		},
	})
}

func parseBoolParam(raw string) bool {
	low := strings.ToLower(strings.TrimSpace(raw))
	return low == "true" || low == "1" || low == "yes"
}

func (s *Server) safeDeleteLocalTransferPath(rawPath string) (deleted bool, warn string) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return false, ""
	}
	if hasDotDotSegment(trimmed) {
		return false, "拒绝删除含路径穿越的路径: " + trimmed
	}
	clean := filepath.Clean(trimmed)
	if !filepath.IsAbs(clean) || clean == "/" || clean == "." {
		return false, "拒绝删除非法或根目录路径: " + trimmed
	}
	if s.isBlockedSensitivePath(clean) {
		return false, "拒绝删除系统敏感路径: " + clean
	}
	// 防止误删一级顶层目录（例如 /tmp, /Users, /media, /downloads）
	slashParts := strings.Split(strings.Trim(filepath.ToSlash(clean), "/"), "/")
	if len(slashParts) < 2 {
		return false, "拒绝删除顶层目录: " + clean
	}
	// 防止误删已配置的下载/媒体库根目录本身（只允许删除根目录下的子文件或子原盘目录）
	if s.deps.DB != nil {
		if raw, ok, _ := s.deps.DB.GetConfig(context.Background(), "Directories"); ok {
			if arr, ok := raw.([]any); ok {
				for _, item := range arr {
					m, ok := item.(map[string]any)
					if !ok {
						continue
					}
					for _, k := range []string{"library_path", "download_path", "path"} {
						p := strings.TrimSpace(fmt.Sprint(m[k]))
						if p == "" || p == "<nil>" {
							continue
						}
						if filepath.Clean(p) == clean {
							return false, "拒绝删除已配置的存储根目录: " + clean
						}
					}
				}
			}
		}
	}
	info, err := os.Lstat(clean)
	if err != nil {
		if os.IsNotExist(err) {
			return false, ""
		}
		return false, "检查路径失败: " + err.Error()
	}
	if info.IsDir() {
		if err := os.RemoveAll(clean); err != nil {
			return false, "删除目录失败: " + err.Error()
		}
		return true, ""
	}
	if err := os.Remove(clean); err != nil {
		return false, "删除文件失败: " + err.Error()
	}
	return true, ""
}

func extractFileIDFromJSON(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	var m map[string]any
	if json.Unmarshal([]byte(trimmed), &m) != nil {
		return ""
	}
	for _, k := range []string{"fileid", "file_id", "remote_file_id"} {
		if v := strings.TrimSpace(flexAnyToStr(m[k])); v != "" {
			return v
		}
	}
	return ""
}

func (s *Server) handleHistoryTransferDelete(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := parseInt64Query(r, "id", 0)
	deleteSrc := parseBoolParam(r.URL.Query().Get("deletesrc")) || parseBoolParam(r.URL.Query().Get("delete_src"))
	deleteDest := parseBoolParam(r.URL.Query().Get("deletedest")) || parseBoolParam(r.URL.Query().Get("delete_dest"))

	if r.Body != nil {
		var body struct {
			ID         int64 `json:"id"`
			DeleteSrc  any   `json:"deletesrc"`
			DeleteDest any   `json:"deletedest"`
		}
		if decodeJSONBody(r, &body) == nil {
			if id <= 0 && body.ID > 0 {
				id = body.ID
			}
			if !deleteSrc && body.DeleteSrc != nil {
				if b, ok := coerceFlexBool(body.DeleteSrc); ok && b {
					deleteSrc = true
				}
			}
			if !deleteDest && body.DeleteDest != nil {
				if b, ok := coerceFlexBool(body.DeleteDest); ok && b {
					deleteDest = true
				}
			}
		}
	}
	if id <= 0 {
		writeDetailError(w, http.StatusBadRequest, "缺少整理历史 ID")
		return
	}

	var (
		srcDeleted  bool
		destDeleted bool
		warnings    []string
	)

	// 删除数据库记录前先查出源/目标路径及关联 115 云端 / STRM 信息，按需安全删除物理与云端文件
	if (deleteSrc || deleteDest) && s.deps.DB != nil {
		snap, rowErr := s.loadTransferHistoryDestSnapshot(ctx, id)
		if rowErr != nil && !errors.Is(rowErr, sql.ErrNoRows) {
			warnings = append(warnings, "查询整理记录路径失败: "+rowErr.Error())
		} else if rowErr == nil && snap != nil {
			src := snap.Src
			srcFileItem := snap.SrcFileItem
			dest := snap.Dest
			remoteFileID := snap.RemoteFileID
			cloudPath := snap.CloudPath
			strmPath := snap.StrmPath
			srcStor := normalizeManualStorageSlug(snap.SrcStorage)
			destStor := normalizeManualStorageSlug(snap.DestStorage)

			if deleteSrc && strings.TrimSpace(src) != "" {
				if srcStor == "u115" {
					if s.deps.Cloud115 != nil {
						fid := extractFileIDFromJSON(srcFileItem)
						if fid == "" {
							if cached, cerr := s.deps.DB.GetCloudFileCacheByPath(ctx, "u115", src); cerr == nil && cached != nil {
								fid = cached.RemoteFileID
							}
						}
						if err := s.deps.Cloud115.Delete(ctx, cloud115.FileItem{FileID: fid, Path: src}); err != nil {
							warnings = append(warnings, "删除 115 源文件失败: "+err.Error())
						} else {
							srcDeleted = true
							if fid != "" {
								_ = s.deps.DB.DeleteCloudFileCache(ctx, "u115", fid)
							}
						}
					} else {
						warnings = append(warnings, "115 客户端未初始化，未删除云端源文件")
					}
				} else {
					ok, warn := s.safeDeleteLocalTransferPath(src)
					srcDeleted = ok
					if warn != "" {
						warnings = append(warnings, warn)
					}
				}
			}

			if deleteDest {
				if destStor == "u115" || cloudPath != "" {
					targetCloudPath := strings.TrimSpace(cloudPath)
					if targetCloudPath == "" {
						targetCloudPath = strings.TrimSpace(dest)
					}
					fid := strings.TrimSpace(remoteFileID)

					if s.deps.Cloud115 != nil {
						if fid != "" || targetCloudPath != "" {
							if err := s.deps.Cloud115.Delete(ctx, cloud115.FileItem{FileID: fid, Path: targetCloudPath}); err != nil {
								warnings = append(warnings, "删除 115 目标文件失败: "+err.Error())
							} else {
								destDeleted = true
								if fid != "" {
									_ = s.deps.DB.DeleteCloudFileCache(ctx, "u115", fid)
								}
							}
						}
					} else {
						warnings = append(warnings, "115 客户端未初始化，未删除云端目标文件")
					}

					if strings.TrimSpace(strmPath) != "" {
						if s.deps.StrmWriter != nil {
							if serr := s.deps.StrmWriter.SafeDeleteStrm(ctx, strmPath); serr != nil {
								warnings = append(warnings, "清理本地 STRM 失败: "+serr.Error())
							} else {
								destDeleted = true
							}
						} else {
							if ok, warn := s.safeDeleteLocalTransferPath(strmPath); ok {
								destDeleted = true
							} else if warn != "" {
								warnings = append(warnings, warn)
							}
							_ = s.deps.DB.DeleteStrmByPath(ctx, strmPath)
						}
					}
				} else if strings.TrimSpace(dest) != "" {
					ok, warn := s.safeDeleteLocalTransferPath(dest)
					destDeleted = ok
					if warn != "" {
						warnings = append(warnings, warn)
					}
				}
			}
		}
	}

	if err := s.deps.DB.DeleteTransferHistory(ctx, id); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "删除整理历史失败")
		return
	}
	if transferLog := s.transferLogger(); transferLog != nil {
		transferLog.InfoContext(ctx, fmt.Sprintf("已删除整理历史记录 #%d", id),
			"transfer_id", id,
			"delete_src", deleteSrc,
			"delete_dest", deleteDest,
			"src_deleted", srcDeleted,
			"dest_deleted", destDeleted,
			"warnings", warnings,
		)
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Message: "整理历史已删除",
		Data: map[string]any{
			"id":           id,
			"src_deleted":  srcDeleted,
			"dest_deleted": destDeleted,
			"warnings":     warnings,
		},
	})
}

func (s *Server) handleHistoryTransferEmpty(w http.ResponseWriter, r *http.Request) {
	deleted, err := s.deps.DB.ClearTransferHistory(r.Context())
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "清空整理历史失败")
		return
	}
	if transferLog := s.transferLogger(); transferLog != nil {
		transferLog.InfoContext(r.Context(), fmt.Sprintf("已清空全部整理历史记录（共 %d 条）", deleted), "deleted", deleted)
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Message: "已清空全部整理历史记录",
		Data: map[string]any{
			"deleted": deleted,
		},
	})
}

func (s *Server) transferLogger() interface {
	InfoContext(ctx context.Context, msg string, args ...any)
	WarnContext(ctx context.Context, msg string, args ...any)
	ErrorContext(ctx context.Context, msg string, args ...any)
} {
	if s.deps.Logs == nil {
		return nil
	}
	return s.deps.Logs.Logger(domain.ScopeTransfer)
}

func (s *Server) handleHistoryDownloadList(w http.ResponseWriter, r *http.Request) {
	page := parseIntQuery(r, "page", 1)
	count := parseIntQuery(r, "count", 30)
	list, err := s.deps.DB.ListDownloadHistory(r.Context(), page, count)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "查询下载历史失败")
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleHistoryDownloadDelete(w http.ResponseWriter, r *http.Request) {
	id := parseInt64Query(r, "id", 0)
	if id <= 0 {
		writeDetailError(w, http.StatusBadRequest, "缺少下载历史 ID")
		return
	}
	if err := s.deps.DB.DeleteDownloadHistory(r.Context(), id); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "删除下载历史失败")
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true})
}

// ==================== /api/v1/storage/* ====================

func cleanCloudDisplayPath(p string) string {
	s := strings.TrimSpace(p)
	if s == "" || s == "/" || s == "0" {
		return "/"
	}
	if !strings.HasPrefix(s, "/") {
		s = "/" + s
	}
	s = strings.TrimRight(s, "/")
	if s == "" {
		return "/"
	}
	return s
}

func (s *Server) lookupCloud115CachedNode(ctx context.Context, rawPath string) *db.CloudFileCacheRecord {
	if s.deps.DB == nil {
		return nil
	}
	clean := cleanCloudDisplayPath(rawPath)
	for _, candidate := range []string{clean, clean + "/"} {
		if cached, err := s.deps.DB.GetCloudFileCacheByPath(ctx, "u115", candidate); err == nil && cached != nil && cached.RemoteFileID != "" {
			return cached
		}
	}
	return nil
}

func (s *Server) handleStorageList(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Storage string `json:"storage"`
		Path    string `json:"path"`
		FileID  string `json:"fileid"`
	}
	_ = decodeJSONBody(r, &req)
	storage := strings.ToLower(strings.TrimSpace(req.Storage))
	if storage == "" {
		storage = "local"
	}

	if storage == "u115" || storage == "115" {
		ctx := r.Context()
		displayPath := cleanCloudDisplayPath(req.Path)
		cid := strings.TrimSpace(req.FileID)
		if cid != "" {
			if _, err := strconv.ParseInt(cid, 10, 64); err != nil {
				cid = ""
			}
		}
		if cid == "" {
			rawTrim := strings.TrimSpace(req.Path)
			if rawTrim == "" || rawTrim == "/" || rawTrim == "0" {
				cid = "0"
			} else if _, err := strconv.ParseInt(rawTrim, 10, 64); err == nil {
				cid = rawTrim
			} else if cached := s.lookupCloud115CachedNode(ctx, displayPath); cached != nil {
				cid = cached.RemoteFileID
			} else if s.deps.Cloud115 != nil && s.deps.Cloud115.HasOpenAPIChannel() {
				pCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
				item, gErr := s.deps.Cloud115.GetItem(pCtx, displayPath)
				cancel()
				if gErr == nil && item != nil && strings.TrimSpace(item.FileID) != "" {
					cid = strings.TrimSpace(item.FileID)
				}
			}
		}

		// 115 OpenAPI 已授权时，直接实时拉取目录列表并回写本地 cloud_file_cache 缓存
		if s.deps.Cloud115 != nil && s.deps.Cloud115.HasOpenAPIChannel() && cid != "" {
			listCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
			remoteItems, err := s.deps.Cloud115.ListDirLimited(listCtx, domain.QoSP0Realtime, cid, displayPath, 2000)
			cancel()
			if err == nil {
				items := make([]map[string]any, 0, len(remoteItems))
				now := time.Now()
				for _, it := range remoteItems {
					kind := "file"
					if it.IsDir {
						kind = "dir"
					}
					itemPath := cleanCloudDisplayPath(it.Path)
					name := strings.TrimSpace(it.Name)
					if name == "" {
						name = filepath.Base(itemPath)
					}
					ext := strings.TrimPrefix(strings.TrimSpace(it.Extension), ".")
					if !it.IsDir && ext == "" {
						ext = strings.TrimPrefix(filepath.Ext(name), ".")
					}
					if s.deps.DB != nil && strings.TrimSpace(it.FileID) != "" {
						_ = s.deps.DB.UpsertCloudFileCache(ctx, db.CloudFileCacheRecord{
							StorageSlug:  "u115",
							RemoteFileID: strings.TrimSpace(it.FileID),
							ParentCID:    cid,
							PickCode:     strings.TrimSpace(it.PickCode),
							CloudPath:    itemPath,
							SHA1:         strings.TrimSpace(it.SHA1),
							FileSize:     it.Size,
							IsDir:        it.IsDir,
							UpdatedAt:    now,
						})
					}
					items = append(items, map[string]any{
						"storage":     "u115",
						"type":        kind,
						"path":        itemPath,
						"name":        name,
						"basename":    name,
						"extension":   ext,
						"fileid":      it.FileID,
						"pickcode":    it.PickCode,
						"size":        it.Size,
						"modify_time": it.ModifyTime,
					})
				}
				writeJSON(w, http.StatusOK, items)
				return
			}
			if s.deps.Logs != nil {
				s.deps.Logs.Logger(domain.ScopeCloud115).WarnContext(ctx, "实时读取 115 目录失败，尝试回退本地缓存",
					"path", displayPath, "cid", cid, "error", err.Error())
			}
			// 远端异常时，若本地缓存有数据则降级返回缓存，否则返回可读错误
			if s.deps.DB != nil {
				if nodes, cErr := s.deps.DB.ListCloudFileCacheChildren(ctx, "u115", cid); cErr == nil && len(nodes) > 0 {
					items := make([]map[string]any, 0, len(nodes))
					for _, n := range nodes {
						kind := "file"
						if n.IsDir {
							kind = "dir"
						}
						itemPath := cleanCloudDisplayPath(n.CloudPath)
						name := filepath.Base(itemPath)
						items = append(items, map[string]any{
							"storage":     "u115",
							"type":        kind,
							"path":        itemPath,
							"name":        name,
							"basename":    name,
							"extension":   strings.TrimPrefix(filepath.Ext(name), "."),
							"fileid":      n.RemoteFileID,
							"pickcode":    n.PickCode,
							"size":        n.FileSize,
							"modify_time": n.UpdatedAt.Unix(),
						})
					}
					writeJSON(w, http.StatusOK, items)
					return
				}
			}
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "读取 115 网盘目录失败: " + err.Error(), Data: []any{}})
			return
		}

		// 未配置 OpenAPI 或离线测试模式：回退读取本地 cloud_file_cache 缓存
		parent := cid
		if parent == "" {
			parent = displayPath
		}
		if s.deps.DB == nil {
			writeJSON(w, http.StatusOK, []any{})
			return
		}
		nodes, err := s.deps.DB.ListCloudFileCacheChildren(ctx, "u115", parent)
		if err != nil {
			writeJSON(w, http.StatusOK, []any{})
			return
		}
		items := make([]map[string]any, 0, len(nodes))
		for _, n := range nodes {
			kind := "file"
			if n.IsDir {
				kind = "dir"
			}
			itemPath := cleanCloudDisplayPath(n.CloudPath)
			name := filepath.Base(itemPath)
			items = append(items, map[string]any{
				"storage":     "u115",
				"type":        kind,
				"path":        itemPath,
				"name":        name,
				"basename":    name,
				"extension":   strings.TrimPrefix(filepath.Ext(name), "."),
				"fileid":      n.RemoteFileID,
				"pickcode":    n.PickCode,
				"size":        n.FileSize,
				"modify_time": n.UpdatedAt.Unix(),
			})
		}
		writeJSON(w, http.StatusOK, items)
		return
	}

	target, status, msg := s.validateSafeLocalStoragePath(req.Path, true, false)
	if status != 0 {
		writeDetailError(w, status, msg)
		return
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	out := make([]map[string]any, 0, len(entries))
	for _, e := range entries {
		info, _ := e.Info()
		kind := "file"
		if e.IsDir() {
			kind = "dir"
		}
		var sz int64
		var mtime int64
		if info != nil {
			sz = info.Size()
			mtime = info.ModTime().Unix()
		}
		out = append(out, map[string]any{
			"storage":     "local",
			"type":        kind,
			"name":        e.Name(),
			"path":        filepath.Join(target, e.Name()),
			"basename":    e.Name(),
			"extension":   strings.TrimPrefix(filepath.Ext(e.Name()), "."),
			"size":        sz,
			"modify_time": mtime,
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) validateSafeLocalStoragePath(rawPath string, allowRootList bool, mustExist bool) (string, int, string) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		if allowRootList {
			return "/", 0, ""
		}
		return "", http.StatusBadRequest, "缺少有效路径"
	}
	if strings.ContainsRune(trimmed, '\x00') {
		return "", http.StatusBadRequest, "非法路径"
	}
	// 必须在 filepath.Clean/Join 之前检测 .. 路径段，阻断任意路径穿越逃逸
	if hasDotDotSegment(trimmed) {
		return "", http.StatusForbidden, "非法路径：禁止路径穿越"
	}
	clean := filepath.Clean(trimmed)
	if !filepath.IsAbs(clean) {
		return "", http.StatusBadRequest, "仅支持绝对路径"
	}
	if clean == "/" {
		if allowRootList {
			return "/", 0, ""
		}
		return "", http.StatusBadRequest, "禁止对根目录执行写删改操作"
	}
	if s.isBlockedSensitivePath(clean) {
		return "", http.StatusForbidden, "禁止访问或操作敏感路径"
	}
	if mustExist {
		if _, lerr := os.Lstat(clean); lerr != nil {
			if os.IsNotExist(lerr) {
				return "", http.StatusNotFound, "路径不存在"
			}
			return "", http.StatusForbidden, "无法访问目标路径"
		}
	}
	if realTarget, err := evalNearestExistingSymlinks(clean); err == nil {
		if realTarget != "/" && s.isBlockedSensitivePath(realTarget) {
			return "", http.StatusForbidden, "禁止通过符号链接操作敏感路径"
		}
	}
	return clean, 0, ""
}

func evalNearestExistingSymlinks(clean string) (string, error) {
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return resolved, nil
	}
	cur := clean
	var suffix []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		suffix = append([]string{filepath.Base(cur)}, suffix...)
		if resolvedParent, err := filepath.EvalSymlinks(parent); err == nil {
			parts := append([]string{resolvedParent}, suffix...)
			return filepath.Join(parts...), nil
		}
		cur = parent
	}
	return clean, nil
}

func isValidSingleEntryName(name string) bool {
	if name == "" || name == "." || name == ".." || strings.ContainsRune(name, '\x00') {
		return false
	}
	if strings.ContainsAny(name, `/\`) {
		return false
	}
	return true
}

func (s *Server) handleStorageMkdir(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Storage string `json:"storage"`
		Path    string `json:"path"`
		Name    string `json:"name"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "参数无效")
		return
	}
	storage := strings.ToLower(strings.TrimSpace(req.Storage))
	rawPath := strings.TrimSpace(req.Path)
	rawName := strings.TrimSpace(req.Name)
	if hasDotDotSegment(rawPath) || hasDotDotSegment(rawName) {
		writeDetailError(w, http.StatusForbidden, "非法路径：禁止路径穿越")
		return
	}
	target := rawPath
	if rawName != "" {
		if !isValidSingleEntryName(rawName) {
			writeDetailError(w, http.StatusForbidden, "非法目录名")
			return
		}
		target = filepath.Join(rawPath, rawName)
	}
	if storage == "u115" || storage == "115" {
		if target == "" {
			writeDetailError(w, http.StatusBadRequest, "非法目录路径")
			return
		}
		if s.deps.Cloud115 == nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "115 客户端未初始化"})
			return
		}
		if _, err := s.deps.Cloud115.EnsureFolder(r.Context(), target); err != nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "115 目录创建成功"})
		return
	}
	safeTarget, status, msg := s.validateSafeLocalStoragePath(target, false, false)
	if status != 0 {
		writeDetailError(w, status, msg)
		return
	}
	if err := os.MkdirAll(safeTarget, 0o755); err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true})
}

func (s *Server) handleStorageDelete(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Storage string `json:"storage"`
		Path    string `json:"path"`
		FileID  string `json:"fileid"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "参数无效")
		return
	}
	storage := strings.ToLower(strings.TrimSpace(req.Storage))
	if storage == "u115" || storage == "115" {
		if s.deps.Cloud115 == nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "115 客户端未初始化"})
			return
		}
		if err := s.deps.Cloud115.Delete(r.Context(), cloud115.FileItem{FileID: strings.TrimSpace(req.FileID), Path: strings.TrimSpace(req.Path)}); err != nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "115 云端条目已删除"})
		return
	}
	safeTarget, status, msg := s.validateSafeLocalStoragePath(req.Path, false, false)
	if status != 0 {
		writeDetailError(w, status, msg)
		return
	}
	if err := os.RemoveAll(safeTarget); err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true})
}

func (s *Server) handleStorageRename(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Storage string `json:"storage"`
		Path    string `json:"path"`
		FileID  string `json:"fileid"`
		NewName string `json:"new_name"`
	}
	if err := decodeJSONBody(r, &req); err != nil || strings.TrimSpace(req.NewName) == "" || (strings.TrimSpace(req.Path) == "" && strings.TrimSpace(req.FileID) == "") {
		writeDetailError(w, http.StatusBadRequest, "重命名参数无效")
		return
	}
	newName := strings.TrimSpace(req.NewName)
	if !isValidSingleEntryName(newName) {
		writeDetailError(w, http.StatusForbidden, "非法目标名称")
		return
	}
	storage := strings.ToLower(strings.TrimSpace(req.Storage))
	if storage == "u115" || storage == "115" {
		if s.deps.Cloud115 == nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "115 客户端未初始化"})
			return
		}
		fid := strings.TrimSpace(req.FileID)
		if fid == "" {
			if cached := s.lookupCloud115CachedNode(r.Context(), req.Path); cached != nil {
				fid = cached.RemoteFileID
			}
		}
		if fid == "" && s.deps.Cloud115.HasOpenAPIChannel() && strings.TrimSpace(req.Path) != "" {
			if item, gErr := s.deps.Cloud115.GetItem(r.Context(), cleanCloudDisplayPath(req.Path)); gErr == nil && item != nil {
				fid = strings.TrimSpace(item.FileID)
			}
		}
		if fid == "" {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "缺少 115 云端文件 ID，请先刷新目录后重试"})
			return
		}
		if err := s.deps.Cloud115.Rename(r.Context(), fid, newName); err != nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "115 云端条目重命名成功"})
		return
	}
	safeSrc, status, msg := s.validateSafeLocalStoragePath(req.Path, false, true)
	if status != 0 {
		writeDetailError(w, status, msg)
		return
	}
	dst := filepath.Join(filepath.Dir(safeSrc), newName)
	if s.isBlockedSensitivePath(dst) {
		writeDetailError(w, http.StatusForbidden, "禁止重命名为敏感路径")
		return
	}
	if err := os.Rename(safeSrc, dst); err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true})
}

func (s *Server) handleStorageUsage(w http.ResponseWriter, r *http.Request) {
	name := strings.ToLower(strings.TrimSpace(r.PathValue("name")))
	if name == "u115" || name == "115" {
		if s.deps.Cloud115 != nil {
			hasOpenAPI := s.deps.Cloud115.HasOpenAPIChannel()
			hasCookie := s.deps.Cloud115.HasCookieChannel()
			activeCh := s.deps.Cloud115.ActiveChannelLabel()
			if hasOpenAPI {
				uCtx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
				info, err := s.deps.Cloud115.AccountInfo(uCtx)
				cancel()
				if err == nil && info != nil {
					writeJSON(w, http.StatusOK, map[string]any{
						"configured":     true,
						"total":          info.Total,
						"available":      info.Available,
						"used":           info.Used,
						"total_format":   info.TotalFormat,
						"used_format":    info.UsedFormat,
						"remain_format":  info.RemainFormat,
						"user_id":        info.UserID,
						"user_name":      info.UserName,
						"avatar":         info.Avatar,
						"vip_level":      info.VIPLevel,
						"vip_expire":     info.VIPExpire,
						"active_channel": activeCh,
						"has_openapi":    hasOpenAPI,
						"has_cookie":     hasCookie,
					})
					return
				}
			}
			if hasCookie {
				writeJSON(w, http.StatusOK, map[string]any{
					"configured":     true,
					"total":          0,
					"available":      0,
					"used":           0,
					"active_channel": activeCh,
					"has_openapi":    false,
					"has_cookie":     true,
				})
				return
			}
		}
		// 严禁把宿主机本地根磁盘容量伪装成 115 云盘容量
		writeJSON(w, http.StatusOK, map[string]any{"total": 0, "available": 0, "used": 0, "configured": false})
		return
	}
	total, used := diskUsageBytes(s.resolveLocalStorageUsagePath())
	avail := uint64(0)
	if total >= used {
		avail = total - used
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": total, "available": avail, "used": used, "configured": true})
}

func (s *Server) resolveMediaServerPlayURL(server, itemID string) (playURL string, serverType string) {
	if s.deps.MediaServer == nil || strings.TrimSpace(itemID) == "" {
		return "", ""
	}
	cli, cerr := s.deps.MediaServer.GetClient(server)
	if cerr != nil || cli == nil {
		for _, candidate := range s.deps.MediaServer.ListNames() {
			c, err2 := s.deps.MediaServer.GetClient(candidate)
			if err2 != nil || c == nil {
				continue
			}
			if server == "" || strings.EqualFold(c.Config().Type, server) {
				cli = c
				break
			}
			if cli == nil {
				cli = c
			}
		}
	}
	if cli != nil {
		serverType = cli.Config().Type
		if ej, ok := cli.(*mediaserver.EmbyJellyfinClient); ok {
			playURL = ej.BuildPlayURL(itemID)
		}
	}
	return playURL, serverType
}

func (s *Server) handleMediaServerPlayURL(w http.ResponseWriter, r *http.Request) {
	itemID := strings.TrimSpace(r.PathValue("itemid"))
	server := strings.TrimSpace(r.URL.Query().Get("server"))
	if itemID == "" {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "缺少媒体条目 ID"})
		return
	}
	playURL, serverType := s.resolveMediaServerPlayURL(server, itemID)
	if playURL == "" {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "未找到可用的媒体服务器播放地址"})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Data: map[string]any{
			"url":         playURL,
			"play_url":    playURL,
			"server_type": serverType,
		},
	})
}

// ==================== /api/v1/mediaserver/* ====================

func (s *Server) handleMediaServerExists(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tmdbID := parseIntQuery(r, "tmdbid", 0)
	title := strings.TrimSpace(r.URL.Query().Get("title"))
	year := strings.TrimSpace(r.URL.Query().Get("year"))
	mtype := domain.NormalizeMediaType(r.URL.Query().Get("mtype"))
	if mtype == domain.MediaTypeUnknown {
		mtype = domain.NormalizeMediaType(r.URL.Query().Get("type"))
	}
	var itemTypes []string
	switch mtype {
	case domain.MediaTypeMovie:
		itemTypes = []string{"Movie", "电影"}
	case domain.MediaTypeTV:
		itemTypes = []string{"Series", "电视剧"}
	}

	var server, itemID, itemPath string
	var err error
	if tmdbID > 0 {
		if len(itemTypes) == 2 {
			// 调用方显式指定媒体类型时严格隔离 item_type，禁止回退宽泛查询导致同 TMDB ID 电影/剧集串台
			err = s.deps.DB.QueryRow(ctx, `SELECT COALESCE(server,''), COALESCE(item_id,''), COALESCE(path,'') FROM mediaserveritem WHERE tmdbid = ? AND item_type IN (?, ?) LIMIT 1`, tmdbID, itemTypes[0], itemTypes[1]).Scan(&server, &itemID, &itemPath)
		} else {
			err = s.deps.DB.QueryRow(ctx, `SELECT COALESCE(server,''), COALESCE(item_id,''), COALESCE(path,'') FROM mediaserveritem WHERE tmdbid = ? LIMIT 1`, tmdbID).Scan(&server, &itemID, &itemPath)
		}
	} else if title != "" {
		if len(itemTypes) == 2 {
			if year != "" {
				err = s.deps.DB.QueryRow(ctx, `SELECT COALESCE(server,''), COALESCE(item_id,''), COALESCE(path,'') FROM mediaserveritem WHERE title = ? AND year = ? AND item_type IN (?, ?) LIMIT 1`, title, year, itemTypes[0], itemTypes[1]).Scan(&server, &itemID, &itemPath)
			}
			if itemID == "" {
				err = s.deps.DB.QueryRow(ctx, `SELECT COALESCE(server,''), COALESCE(item_id,''), COALESCE(path,'') FROM mediaserveritem WHERE title = ? AND item_type IN (?, ?) LIMIT 1`, title, itemTypes[0], itemTypes[1]).Scan(&server, &itemID, &itemPath)
			}
		} else {
			if year != "" {
				err = s.deps.DB.QueryRow(ctx, `SELECT COALESCE(server,''), COALESCE(item_id,''), COALESCE(path,'') FROM mediaserveritem WHERE title = ? AND year = ? LIMIT 1`, title, year).Scan(&server, &itemID, &itemPath)
			}
			if itemID == "" {
				err = s.deps.DB.QueryRow(ctx, `SELECT COALESCE(server,''), COALESCE(item_id,''), COALESCE(path,'') FROM mediaserveritem WHERE title = ? LIMIT 1`, title).Scan(&server, &itemID, &itemPath)
			}
		}
	}
	if err != nil || itemID == "" {
		writeJSON(w, http.StatusOK, map[string]any{"item": nil})
		return
	}
	playURL, serverType := s.resolveMediaServerPlayURL(server, itemID)
	writeJSON(w, http.StatusOK, map[string]any{
		"item": map[string]any{
			"id":          itemID,
			"server":      server,
			"server_type": serverType,
			"path":        itemPath,
			"play_url":    playURL,
			"link":        playURL,
		},
	})
}

func (s *Server) handleMediaServerLatest(w http.ResponseWriter, r *http.Request) {
	rows, err := s.deps.DB.Query(r.Context(),
		`SELECT COALESCE(server,''), COALESCE(item_id,''), COALESCE(item_type,''), COALESCE(title,''), COALESCE(year,''), COALESCE(tmdbid,0)
		 FROM mediaserveritem ORDER BY id DESC LIMIT 20`)
	if err != nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	defer rows.Close()
	out := make([]map[string]any, 0)
	for rows.Next() {
		var srv, id, tp, title, year string
		var tmdbid int
		if rows.Scan(&srv, &id, &tp, &title, &year, &tmdbid) == nil {
			item := map[string]any{
				"server": srv, "id": id, "type": tp, "title": title, "year": year, "tmdbid": tmdbid,
			}
			if id != "" {
				imgID := id
				if key := mediaserver.PlexRatingKey(id); key != "" {
					imgID = key
				}
				imgURL := "/api/v1/mediaserver/image/" + url.PathEscape(imgID) + "?type=Primary&maxWidth=360"
				if srv != "" {
					imgURL += "&server=" + url.QueryEscape(srv)
				}
				item["image"] = imgURL
				item["poster"] = imgURL
				if s.deps.MediaServer != nil && srv != "" {
					if cli, cerr := s.deps.MediaServer.GetClient(srv); cerr == nil && cli != nil {
						item["server_type"] = cli.Config().Type
						switch c := cli.(type) {
						case *mediaserver.EmbyJellyfinClient:
							if link := c.BuildPlayURL(id); link != "" {
								item["link"] = link
							}
						case *mediaserver.PlexClient:
							if link := c.BuildPlayURL(r.Context(), id); link != "" {
								item["link"] = link
							}
						}
					}
				}
			}
			out = append(out, item)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleMediaServerPlaying(w http.ResponseWriter, r *http.Request) {
	if s.deps.MediaServer == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	server := strings.TrimSpace(r.URL.Query().Get("server"))
	names := []string{}
	if server != "" {
		names = append(names, server)
	} else {
		names = s.deps.MediaServer.ListNames()
	}
	out := make([]map[string]any, 0)
	for _, n := range names {
		cli, err := s.deps.MediaServer.GetClient(n)
		if err != nil || cli == nil {
			continue
		}
		ej, ok := cli.(*mediaserver.EmbyJellyfinClient)
		if !ok {
			continue
		}
		items, err := ej.GetPlayingItems(r.Context(), 12)
		if err != nil {
			continue
		}
		for _, it := range items {
			imgID := it.ImageID
			if imgID == "" {
				imgID = it.ID
			}
			posterURL := "/api/v1/mediaserver/image/" + url.PathEscape(imgID) + "?type=Primary&maxWidth=360&server=" + url.QueryEscape(n)
			backdropURL := "/api/v1/mediaserver/image/" + url.PathEscape(imgID) + "?type=Backdrop&maxWidth=640&server=" + url.QueryEscape(n)
			out = append(out, map[string]any{
				"server":         n,
				"id":             it.ID,
				"type":           it.Type,
				"title":          it.Title,
				"name":           it.Title,
				"subtitle":       it.Subtitle,
				"year":           it.Year,
				"tmdbid":         it.TMDBID,
				"season":         it.Season,
				"episode":        it.Episode,
				"user_name":      it.UserName,
				"percent":        it.Percent,
				"progress":       it.Percent,
				"image":          posterURL,
				"poster":         posterURL,
				"backdrop_image": backdropURL,
				"link":           it.PlayURL,
				"is_live_play":   it.IsLivePlay,
			})
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleMediaServerLibrary(w http.ResponseWriter, r *http.Request) {
	if s.deps.MediaServer == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	server := strings.TrimSpace(r.URL.Query().Get("server"))
	names := []string{}
	if server != "" {
		names = append(names, server)
	} else if raw, ok, _ := s.deps.DB.GetConfig(r.Context(), "MediaServers"); ok {
		if arr, ok := raw.([]any); ok {
			for _, it := range arr {
				if m, ok := it.(map[string]any); ok {
					if n, ok := m["name"].(string); ok && n != "" {
						names = append(names, n)
					}
				}
			}
		}
	}
	// 从已同步的 mediaserveritem 聚合各媒体库条目数量，用于仪表盘媒体库右上角角标
	countsByServerLib := make(map[string]int)
	if s.deps.DB != nil {
		if cntRows, cerr := s.deps.DB.Query(r.Context(),
			`SELECT COALESCE(server,''), COALESCE(library,''), COUNT(*) FROM mediaserveritem GROUP BY server, library`); cerr == nil {
			defer cntRows.Close()
			for cntRows.Next() {
				var srvName, libKey string
				var cnt int
				if cntRows.Scan(&srvName, &libKey, &cnt) == nil && libKey != "" {
					countsByServerLib[srvName+"\x00"+libKey] = cnt
				}
			}
		}
	}

	out := make([]map[string]any, 0)
	for _, n := range names {
		cli, err := s.deps.MediaServer.GetClient(n)
		if err != nil || cli == nil {
			continue
		}
		libs, err := cli.GetLibraries(r.Context())
		if err != nil {
			continue
		}
		for _, lib := range libs {
			item := map[string]any{
				"server":      n,
				"server_type": lib.ServerType,
				"id":          lib.ID,
				"name":        lib.Name,
				"type":        lib.Type,
				"path":        lib.Paths,
			}
			if lib.ServerID != "" {
				item["server_id"] = lib.ServerID
			}
			if lib.Link != "" {
				item["link"] = lib.Link
			}
			itemCount := lib.ItemCount
			if itemCount <= 0 {
				if cnt, ok := countsByServerLib[n+"\x00"+lib.ID]; ok {
					itemCount = cnt
				} else if cnt, ok := countsByServerLib[n+"\x00"+lib.Name]; ok {
					itemCount = cnt
				}
			}
			if itemCount > 0 {
				item["item_count"] = itemCount
			}
			if lib.ID != "" {
				imgURL := "/api/v1/mediaserver/image/" + url.PathEscape(lib.ID) + "?type=Primary&maxWidth=480&server=" + url.QueryEscape(n)
				if strings.EqualFold(lib.ServerType, mediaserver.ServerTypePlex) {
					imgURL += "&library=1"
				}
				item["image"] = imgURL
			}
			out = append(out, item)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleMediaServerImageProxy(w http.ResponseWriter, r *http.Request) {
	if s.deps.MediaServer == nil {
		http.NotFound(w, r)
		return
	}
	itemID := strings.TrimSpace(r.PathValue("item_id"))
	if itemID == "" || len(itemID) > 128 {
		http.NotFound(w, r)
		return
	}
	imgType := strings.TrimSpace(r.URL.Query().Get("type"))
	switch imgType {
	case "Primary", "Backdrop", "Thumb", "Banner", "Logo":
	default:
		imgType = "Primary"
	}
	maxWidth := parseIntQuery(r, "maxWidth", 400)
	if maxWidth < 80 || maxWidth > 1920 {
		maxWidth = 400
	}

	serverName := strings.TrimSpace(r.URL.Query().Get("server"))
	cli, err := s.deps.MediaServer.GetClient(serverName)
	if err != nil || cli == nil {
		// 存量 mediaserveritem.server 常存 "emby"/"jellyfin" 类型名而非实例名，按类型或首个实例兜底
		for _, candidate := range s.deps.MediaServer.ListNames() {
			c, cerr := s.deps.MediaServer.GetClient(candidate)
			if cerr != nil || c == nil {
				continue
			}
			if serverName == "" || strings.EqualFold(c.Config().Type, serverName) {
				cli = c
				break
			}
			if cli == nil {
				cli = c
			}
		}
	}
	if cli == nil {
		http.NotFound(w, r)
		return
	}
	if plexCli, ok := cli.(*mediaserver.PlexClient); ok {
		body, ct, ferr := plexCli.FetchImage(r.Context(), itemID, imgType, maxWidth, r.URL.Query().Get("library") == "1")
		if ferr != nil {
			http.NotFound(w, r)
			return
		}
		defer body.Close()
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.WriteHeader(http.StatusOK)
		_, _ = io.Copy(w, io.LimitReader(body, 8<<20))
		return
	}
	if ejCli, ok := cli.(*mediaserver.EmbyJellyfinClient); ok {
		body, ct, statusCode, ferr := ejCli.FetchImage(r.Context(), itemID, imgType, maxWidth)
		if ferr != nil || statusCode != http.StatusOK {
			http.NotFound(w, r)
			return
		}
		if ct == "" {
			ct = "image/jpeg"
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Cache-Control", "public, max-age=86400")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
		return
	}
	if len(itemID) > 64 {
		http.NotFound(w, r)
		return
	}
	for _, ch := range itemID {
		if !((ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_') {
			http.NotFound(w, r)
			return
		}
	}
	cfg := cli.Config()
	baseURL := strings.TrimRight(strings.TrimSpace(cfg.Host), "/")
	if baseURL == "" {
		http.NotFound(w, r)
		return
	}
	apiPrefix := "/emby"
	if strings.EqualFold(cfg.Type, mediaserver.ServerTypeJellyfin) {
		apiPrefix = ""
	} else if len(baseURL) >= len(apiPrefix) && strings.EqualFold(baseURL[len(baseURL)-len(apiPrefix):], apiPrefix) {
		baseURL = strings.TrimRight(baseURL[:len(baseURL)-len(apiPrefix)], "/")
	}
	upstream := baseURL + apiPrefix + "/Items/" + itemID + "/Images/" + imgType + "?maxWidth=" + strconv.Itoa(maxWidth) + "&quality=88"
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, upstream, nil)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if cfg.APIKey != "" {
		req.Header.Set("X-Emby-Token", cfg.APIKey)
	}
	httpCli := &http.Client{Timeout: 8 * time.Second}
	resp, err := httpCli.Do(req)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		http.NotFound(w, r)
		return
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "image/jpeg"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "public, max-age=86400")
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, io.LimitReader(resp.Body, 8<<20))
}

func (s *Server) handleMediaServerRefresh(w http.ResponseWriter, r *http.Request) {
	if s.deps.MediaServer == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "媒体服管理器未初始化"})
		return
	}
	var req struct {
		Server string `json:"server"`
		Path   string `json:"path"`
		Type   string `json:"type"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "刷新参数无效")
		return
	}
	if err := s.deps.MediaServer.ScheduleRefresh(r.Context(), req.Server, req.Path, domain.NormalizeMediaType(req.Type)); err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "已加入媒体服防抖局部刷新队列"})
}

func hasValidManualMetadata(media *domain.MediaInfo) bool {
	if media == nil {
		return false
	}
	return media.TMDBID > 0 ||
		strings.TrimSpace(media.DoubanID) != "" ||
		media.BangumiID > 0 ||
		strings.TrimSpace(media.IMDBID) != ""
}

func applyManualOverridesToParsed(parsed *domain.ParsedMedia, reqSeason *int, reqEpisodes []int, episodeOffset, partHint, episodeGroup string) *domain.ParsedMedia {
	if parsed == nil {
		return nil
	}
	p := *parsed
	if reqSeason != nil && *reqSeason >= 0 {
		sn := *reqSeason
		p.BeginSeason = &sn
		p.EndSeason = nil
		p.TotalSeason = 1
	}
	if len(reqEpisodes) > 0 {
		eps := make([]int, 0, len(reqEpisodes))
		for _, e := range reqEpisodes {
			if e >= 0 {
				eps = append(eps, e)
			}
		}
		if len(eps) > 0 {
			p.EpisodeList = eps
			firstEp := eps[0]
			p.BeginEpisode = &firstEp
			if len(eps) > 1 {
				lastEp := eps[len(eps)-1]
				p.EndEpisode = &lastEp
			} else {
				p.EndEpisode = nil
			}
			p.TotalEpisode = len(eps)
		}
	}
	if offsetExpr := strings.TrimSpace(episodeOffset); offsetExpr != "" {
		if len(p.EpisodeList) > 0 {
			shifted := make([]int, 0, len(p.EpisodeList))
			allOK := true
			for _, ep := range p.EpisodeList {
				mapped, ok := chain.EvalManualEpisodeOffset(offsetExpr, ep)
				if !ok {
					allOK = false
					break
				}
				if mapped >= 0 {
					shifted = append(shifted, mapped)
				}
			}
			if allOK && len(shifted) > 0 {
				p.EpisodeList = shifted
				firstEp := shifted[0]
				p.BeginEpisode = &firstEp
				if len(shifted) > 1 {
					lastEp := shifted[len(shifted)-1]
					p.EndEpisode = &lastEp
				} else {
					p.EndEpisode = nil
				}
				p.TotalEpisode = len(shifted)
			}
		} else if p.BeginEpisode != nil {
			if mapped, ok := chain.EvalManualEpisodeOffset(offsetExpr, *p.BeginEpisode); ok && mapped >= 0 {
				p.BeginEpisode = &mapped
				if p.EndEpisode != nil {
					if mappedEnd, ok2 := chain.EvalManualEpisodeOffset(offsetExpr, *p.EndEpisode); ok2 && mappedEnd >= mapped {
						p.EndEpisode = &mappedEnd
						p.TotalEpisode = mappedEnd - mapped + 1
					}
				}
			}
		}
	}
	if pt := strings.TrimSpace(partHint); pt != "" {
		p.Part = pt
	}
	if eg := strings.TrimSpace(episodeGroup); eg != "" {
		p.EpisodeGroup = eg
	}
	if se := metainfo.FormatSeasonEpisode(&p); se != "" {
		p.SeasonEpisode = se
	}
	return &p
}

func resolveManualTransferMode(srcStorage, destStorage, rawMode string) chain.TransferMode {
	if destStorage == "u115" || destStorage == "115" {
		if srcStorage == "u115" || srcStorage == "115" {
			return chain.TransferModeCloud115Move
		}
		return chain.TransferModeLocalUpload115
	}
	switch rawMode {
	case "move":
		return chain.TransferModeLocalMove
	case "softlink", "symlink":
		return chain.TransferModeLocalSoftlink
	case "link", "hardlink":
		return chain.TransferModeLocalLink
	case "upload_115":
		return chain.TransferModeLocalUpload115
	case "cloud_rename_move":
		return chain.TransferModeCloud115Move
	default:
		return chain.TransferModeLocalCopy
	}
}

func recordBlockedTransferHistoryFallback(ctx context.Context, database *db.DB, task chain.TransferTask, reason string) (int64, error) {
	if database == nil {
		return 0, nil
	}
	destStorage := strings.TrimSpace(task.DestStorage)
	if destStorage == "" {
		destStorage = "local"
	}
	store := chain.NewDBTransferHistoryStore(database)
	rec := chain.BuildTransferHistoryRecord(task, "", destStorage, false, reason)
	return store.InsertTransferHistory(ctx, rec)
}

// transferHistoryDestSnapshot 统一承载单条整理历史及其关联 115 / STRM 的目标快照，供删除与重新整理先新后旧清理共用。
type transferHistoryDestSnapshot struct {
	LogID        int64
	Src          string
	SrcStorage   string
	SrcFileItem  string
	Dest         string
	DestStorage  string
	DestFileItem string
	RemoteFileID string
	CloudPath    string
	StrmPath     string
}

func normalizeManualStorageSlug(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "", "auto", "<nil>":
		return ""
	case "115", "u115":
		return "u115"
	default:
		return s
	}
}

// loadTransferHistoryDestSnapshot 联合 transferhistory、strm_record 与 cloud_file_cache 查出旧记录的完整目标快照。
func (s *Server) loadTransferHistoryDestSnapshot(ctx context.Context, logID int64) (*transferHistoryDestSnapshot, error) {
	if s.deps.DB == nil || logID <= 0 {
		return nil, sql.ErrNoRows
	}
	snap := &transferHistoryDestSnapshot{LogID: logID}
	// PostgreSQL 中 src_fileitem / dest_fileitem 为 json 类型，必须显式 CAST AS TEXT 后再 COALESCE，避免 SQLSTATE 22P02
	err := s.deps.DB.QueryRow(ctx, `
		SELECT COALESCE(t.src,''), COALESCE(t.src_storage,'local'), COALESCE(CAST(t.src_fileitem AS TEXT),''),
		       COALESCE(t.dest,''), COALESCE(t.dest_storage,'local'), COALESCE(CAST(t.dest_fileitem AS TEXT),''),
		       COALESCE(s.remote_file_id,''), COALESCE(s.cloud_path,''), COALESCE(s.strm_path,'')
		FROM transferhistory t
		LEFT JOIN strm_record s ON s.transfer_id = t.id
		WHERE t.id = ? LIMIT 1`, logID).Scan(
		&snap.Src, &snap.SrcStorage, &snap.SrcFileItem,
		&snap.Dest, &snap.DestStorage, &snap.DestFileItem,
		&snap.RemoteFileID, &snap.CloudPath, &snap.StrmPath,
	)
	if err != nil {
		return nil, err
	}
	destStor := normalizeManualStorageSlug(snap.DestStorage)
	if destStor == "u115" || strings.TrimSpace(snap.CloudPath) != "" {
		targetCloudPath := strings.TrimSpace(snap.CloudPath)
		if targetCloudPath == "" {
			targetCloudPath = strings.TrimSpace(snap.Dest)
		}
		fid := strings.TrimSpace(snap.RemoteFileID)
		if fid == "" {
			fid = extractFileIDFromJSON(snap.DestFileItem)
		}
		// 若 transfer_id 未直接关联到 strm_record（如历史迁移或 LifeEvent 建档），按 cloud_path 兜底反查 strm_record
		if (strings.TrimSpace(snap.StrmPath) == "" || fid == "") && targetCloudPath != "" {
			var fbFID, fbStrm string
			if fbErr := s.deps.DB.QueryRow(ctx, `
				SELECT COALESCE(remote_file_id,''), COALESCE(strm_path,'')
				FROM strm_record WHERE cloud_path = ? LIMIT 1`, targetCloudPath).Scan(&fbFID, &fbStrm); fbErr == nil {
				if fid == "" {
					fid = strings.TrimSpace(fbFID)
				}
				if strings.TrimSpace(snap.StrmPath) == "" {
					snap.StrmPath = strings.TrimSpace(fbStrm)
				}
			}
		}
		if fid == "" && targetCloudPath != "" {
			if cached, cerr := s.deps.DB.GetCloudFileCacheByPath(ctx, "u115", targetCloudPath); cerr == nil && cached != nil {
				fid = strings.TrimSpace(cached.RemoteFileID)
			}
		}
		snap.RemoteFileID = fid
		if strings.TrimSpace(snap.CloudPath) == "" && targetCloudPath != "" {
			snap.CloudPath = targetCloudPath
		}
	}
	return snap, nil
}

// resolveManualItemDestStorageAndRoot 按优先级解析单条手动/重新整理的目标存储与根目录：
// 1. 请求显式 target_storage；
// 2. Directories 目录规则匹配（按 download_path 最长前缀 + media_type + media_category）；
// 3. 重新整理旧历史记录的 dest_storage；
// 4. 兜底 local。
func (s *Server) resolveManualItemDestStorageAndRoot(
	ctx context.Context,
	srcPath string,
	mediaType domain.MediaType,
	mediaCategory string,
	explicitTargetStorage, explicitDestRoot string,
	oldSnap *transferHistoryDestSnapshot,
) (destStorage string, destRoot string) {
	destStorage = normalizeManualStorageSlug(explicitTargetStorage)
	destRoot = strings.TrimSpace(explicitDestRoot)

	if destStorage == "" || destRoot == "" {
		ruleStorage, ruleRoot, matched := s.matchDirectoryRuleForManual(ctx, srcPath, mediaType, mediaCategory)
		if matched {
			if destStorage == "" && ruleStorage != "" {
				destStorage = ruleStorage
			}
			if destRoot == "" && ruleRoot != "" && (destStorage == "" || destStorage == ruleStorage) {
				destRoot = ruleRoot
			}
		}
	}

	if destStorage == "" && oldSnap != nil {
		if oldStor := normalizeManualStorageSlug(oldSnap.DestStorage); oldStor != "" {
			destStorage = oldStor
		} else if strings.TrimSpace(oldSnap.CloudPath) != "" {
			destStorage = "u115"
		}
	}

	if destStorage == "" {
		destStorage = "local"
	}
	if destRoot == "" && destStorage == "local" {
		destRoot = s.resolveDefaultLocalLibraryRoot(ctx)
	}
	return destStorage, destRoot
}

// resolveDirectoryFolderFlagsForItem 结合具体源路径、媒体类型、二级分类与目标根目录，
// 精准解析该条目对应的「按类型目录 / 按二级分类目录」开关，避免空 destRoot 时误退回到第 0 条目录规则造成套娃路径。
func (s *Server) resolveDirectoryFolderFlagsForItem(
	ctx context.Context,
	srcPath string,
	mediaType domain.MediaType,
	mediaCategory string,
	destRoot string,
	reqType, reqCat *bool,
) (useTypeFolder bool, useCategoryFolder bool) {
	if reqType != nil && reqCat != nil {
		return *reqType, *reqCat
	}
	if chosen := s.matchDirectoryRuleEntryForManual(ctx, srcPath, mediaType, mediaCategory, destRoot); chosen != nil {
		useTypeFolder = false
		useCategoryFolder = true
		if v, exists := chosen["library_type_folder"]; exists {
			if b, isB := v.(bool); isB {
				useTypeFolder = b
			}
		}
		if v, exists := chosen["library_category_folder"]; exists {
			if b, isB := v.(bool); isB {
				useCategoryFolder = b
			}
		}
		if reqType != nil {
			useTypeFolder = *reqType
		}
		if reqCat != nil {
			useCategoryFolder = *reqCat
		}
		return useTypeFolder, useCategoryFolder
	}
	return s.resolveDirectoryFolderFlags(ctx, destRoot, reqType, reqCat)
}

func (s *Server) matchDirectoryRuleForManual(
	ctx context.Context,
	srcPath string,
	mediaType domain.MediaType,
	mediaCategory string,
) (storage string, root string, ok bool) {
	chosen := s.matchDirectoryRuleEntryForManual(ctx, srcPath, mediaType, mediaCategory, "")
	if chosen == nil {
		return "", "", false
	}
	strField := func(m map[string]any, keys ...string) string {
		for _, k := range keys {
			if v, has := m[k]; has && v != nil {
				sv := strings.TrimSpace(fmt.Sprint(v))
				if sv != "" && sv != "<nil>" {
					return sv
				}
			}
		}
		return ""
	}
	st := normalizeManualStorageSlug(strField(chosen, "library_storage", "dir_dest_storage"))
	lp := strField(chosen, "library_path", "dir_dest_path")
	return st, lp, st != "" || lp != ""
}

func (s *Server) matchDirectoryRuleEntryForManual(
	ctx context.Context,
	srcPath string,
	mediaType domain.MediaType,
	mediaCategory string,
	destRoot string,
) map[string]any {
	if s.deps.DB == nil {
		return nil
	}
	raw, exists, err := s.deps.DB.GetConfig(ctx, "Directories")
	if err != nil || !exists || raw == nil {
		return nil
	}
	arr, isArr := raw.([]any)
	if !isArr || len(arr) == 0 {
		return nil
	}
	cleanSrc := filepath.Clean(strings.TrimSpace(srcPath))
	mt := strings.TrimSpace(string(mediaType))
	mc := strings.TrimSpace(mediaCategory)
	normDest := strings.TrimRight(strings.TrimSpace(destRoot), "/")

	strField := func(m map[string]any, keys ...string) string {
		for _, k := range keys {
			if v, has := m[k]; has && v != nil {
				sv := strings.TrimSpace(fmt.Sprint(v))
				if sv != "" && sv != "<nil>" {
					return sv
				}
			}
		}
		return ""
	}
	intPriority := func(v any) int {
		switch x := v.(type) {
		case int:
			return x
		case int64:
			return int(x)
		case float64:
			return int(x)
		case string:
			n, _ := strconv.Atoi(strings.TrimSpace(x))
			return n
		}
		return 0
	}

	var (
		exactDestEntry map[string]any
		exactDestSpec  = -1
		exactDestPrio  = 0

		bestEntry map[string]any
		bestLen   = -1
		bestSpec  = -1
		bestPrio  = 0

		mediaFallback map[string]any
		fallbackSpec  = -1
		fallbackPrio  = 0
	)
	for _, item := range arr {
		m, isMap := item.(map[string]any)
		if !isMap {
			continue
		}
		if en, has := m["enabled"]; has {
			if b, isB := en.(bool); isB && !b {
				continue
			}
		}
		monType := strings.ToLower(strField(m, "monitor_type"))
		if monType == "disabled" || monType == "off" {
			continue
		}
		ruleType := strField(m, "media_type")
		ruleCat := strField(m, "media_category")
		specScore := 0
		if ruleType != "" {
			if mt != "" && !strings.EqualFold(ruleType, mt) {
				continue
			}
			if mt != "" {
				specScore += 2
			}
		}
		if ruleCat != "" {
			if mc != "" && !strings.EqualFold(ruleCat, mc) {
				continue
			}
			if mc != "" {
				specScore += 4
			}
		}
		prio := intPriority(m["priority"])

		if normDest != "" {
			lp := strings.TrimRight(strField(m, "library_path", "dir_dest_path"), "/")
			if lp != "" && lp == normDest {
				if specScore > exactDestSpec || (specScore == exactDestSpec && (exactDestEntry == nil || prio < exactDestPrio)) {
					exactDestSpec = specScore
					exactDestPrio = prio
					exactDestEntry = m
				}
			}
		}

		dlPath := strField(m, "download_path", "dir_src_path")
		if dlPath != "" && cleanSrc != "" && cleanSrc != "." {
			cleanDL := filepath.Clean(dlPath)
			if cleanSrc == cleanDL || strings.HasPrefix(cleanSrc, cleanDL+string(filepath.Separator)) {
				dlLen := len(cleanDL)
				if dlLen > bestLen ||
					(dlLen == bestLen && specScore > bestSpec) ||
					(dlLen == bestLen && specScore == bestSpec && (bestEntry == nil || prio < bestPrio)) {
					bestLen = dlLen
					bestSpec = specScore
					bestPrio = prio
					bestEntry = m
				}
				continue
			}
		}
		// 若未命中 download_path，则当规则明确匹配了媒体类型/二级分类时作为次优候选
		if specScore > 0 && (specScore > fallbackSpec || (specScore == fallbackSpec && (mediaFallback == nil || prio < fallbackPrio))) {
			fallbackSpec = specScore
			fallbackPrio = prio
			mediaFallback = m
		}
	}
	if exactDestEntry != nil {
		return exactDestEntry
	}
	if bestEntry != nil {
		return bestEntry
	}
	return mediaFallback
}

// unused strconv guard
var _ = strconv.Itoa
