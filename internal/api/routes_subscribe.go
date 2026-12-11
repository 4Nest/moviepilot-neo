package api

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/chain"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/metadata"
)

func (s *Server) registerSubscribeRoutes() {
	s.mux.HandleFunc("GET /api/v1/subscribe", s.RequireUser(s.handleListSubscribes))
	s.mux.HandleFunc("GET /api/v1/subscribe/{$}", s.RequireUser(s.handleListSubscribes))
	s.mux.HandleFunc("POST /api/v1/subscribe", s.RequireUser(s.handleAddSubscribe))
	s.mux.HandleFunc("POST /api/v1/subscribe/{$}", s.RequireUser(s.handleAddSubscribe))
	s.mux.HandleFunc("PUT /api/v1/subscribe", s.RequireUser(s.handleUpdateSubscribe))
	s.mux.HandleFunc("PUT /api/v1/subscribe/{$}", s.RequireUser(s.handleUpdateSubscribe))
	s.mux.HandleFunc("GET /api/v1/subscribe/refresh", s.RequireUser(s.handleSubscribeRefresh))
	s.mux.HandleFunc("GET /api/v1/subscribe/calendar", s.RequireUser(s.handleSubscribeCalendar))
	s.mux.HandleFunc("GET /api/v1/subscribe/popular", s.RequireUser(s.handleSubscribePopular))
	s.mux.HandleFunc("GET /api/v1/subscribe/preset", s.RequireUser(s.handleSubscribePreset))
	s.mux.HandleFunc("PUT /api/v1/subscribe/status/{id}", s.RequireUser(s.handleUpdateSubscribeStatus))
	s.mux.HandleFunc("POST /api/v1/subscribe/{id}/force-search", s.RequireUser(s.handleSubscribeForceSearch))
	s.mux.HandleFunc("POST /api/v1/subscribe/{id}/clear-progress", s.RequireUser(s.handleSubscribeClearProgress))
	s.mux.HandleFunc("POST /api/v1/subscribe/{id}/recompute-progress", s.RequireUser(s.handleSubscribeRecomputeProgress))
	s.mux.HandleFunc("POST /api/v1/subscribe/{id}/force-release", s.RequireAdmin(s.handleSubscribeForceRelease))
	s.mux.HandleFunc("DELETE /api/v1/subscribe/history/{id}", s.RequireAdmin(s.handleDeleteSubscribeHistory))
	// 统一分发两段 GET：/subscribe/media/{mediaid} | /subscribe/history/{type} | /subscribe/search/{id} | /subscribe/{id}/decisions
	s.mux.HandleFunc("GET /api/v1/subscribe/{seg1}/{seg2}", s.RequireUser(s.handleSubscribeTwoSegmentGet))
	s.mux.HandleFunc("GET /api/v1/subscribe/{id}", s.RequireUser(s.handleGetSubscribe))
	s.mux.HandleFunc("DELETE /api/v1/subscribe/{id}", s.RequireUser(s.handleDeleteSubscribe))
}

func (s *Server) handleSubscribeTwoSegmentGet(w http.ResponseWriter, r *http.Request) {
	seg1 := r.PathValue("seg1")
	seg2 := r.PathValue("seg2")
	switch {
	case seg1 == "media":
		s.handleSubscribeByMediaValue(w, r, seg2)
	case seg1 == "history":
		s.handleListSubscribeHistoryType(w, r, seg2)
	case seg1 == "search":
		s.handleSubscribeSearchByID(w, r, seg2)
	case seg2 == "decisions":
		s.handleSubscribeDecisionsID(w, r, seg1)
	default:
		writeDetailError(w, http.StatusNotFound, "订阅子路径不存在")
	}
}

type allSubscribeLister interface {
	ListAllSubscribes(ctx context.Context) ([]*chain.SubscribeRecord, error)
}

func (s *Server) listAllUnarchivedSubscribes(ctx context.Context) ([]*chain.SubscribeRecord, error) {
	if s.deps.SubscribeRepo == nil {
		return nil, nil
	}
	if lister, ok := any(s.deps.SubscribeRepo).(allSubscribeLister); ok {
		return lister.ListAllSubscribes(ctx)
	}
	return s.deps.SubscribeRepo.ListActiveSubscribes(ctx)
}

func (s *Server) enrichSubscribeViews(subs []*chain.SubscribeRecord) {
	if len(subs) == 0 {
		return
	}
	var inFlightBySub map[int64]map[int]struct{}
	if s.deps.SubscribeChain != nil {
		leases := s.deps.SubscribeChain.ActiveLeasesSnapshot()
		if len(leases) > 0 {
			inFlightBySub = make(map[int64]map[int]struct{})
			for _, l := range leases {
				if inFlightBySub[l.Key.SubscribeID] == nil {
					inFlightBySub[l.Key.SubscribeID] = make(map[int]struct{})
				}
				inFlightBySub[l.Key.SubscribeID][l.Key.Episode] = struct{}{}
			}
		}
	}
	for _, sub := range subs {
		if sub == nil {
			continue
		}
		if sub.DecisionSummary != nil {
			if strings.TrimSpace(sub.DecisionSummary.NextAirDate) != "" {
				sub.NextAirDate = strings.TrimSpace(sub.DecisionSummary.NextAirDate)
			}
			// 返回给前端前深拷贝脱敏（不改动原记录，保证 ForceApproveCandidate 仍可使用完整下载链接）
			sub.DecisionSummary = sanitizeDecisionHistoryForAPI(sub.DecisionSummary)
		}
		if sub.Note != nil {
			if sub.ReleaseGroup == "" {
				if v, ok := sub.Note["release_group"].(string); ok {
					sub.ReleaseGroup = v
				}
			}
			if sub.EpisodeOffset == "" {
				if v, ok := sub.Note["episode_offset"].(string); ok {
					sub.EpisodeOffset = v
				}
			}
			if sub.TargetStorage == "" {
				if v, ok := sub.Note["target_storage"].(string); ok {
					sub.TargetStorage = v
				}
			}
			if !sub.EarlyRelease {
				if v, ok := sub.Note["early_release"].(bool); ok {
					sub.EarlyRelease = v
				}
			}
			if sub.EarlyReleaseDays <= 0 {
				switch v := sub.Note["early_release_days"].(type) {
				case float64:
					if int(v) > 0 {
						sub.EarlyReleaseDays = int(v)
						sub.EarlyRelease = true
					}
				case int:
					if v > 0 {
						sub.EarlyReleaseDays = v
						sub.EarlyRelease = true
					}
				}
			}
		}
		if epSet, ok := inFlightBySub[sub.ID]; ok && len(epSet) > 0 {
			eps := make([]int, 0, len(epSet))
			for ep := range epSet {
				eps = append(eps, ep)
			}
			sort.Ints(eps)
			sub.InFlightEpisodes = eps
		}
	}
}

func (s *Server) readRssSiteIDs(ctx context.Context) ([]int64, bool) {
	if s.deps.DB == nil {
		return nil, false
	}
	raw, ok, _ := s.deps.DB.GetConfig(ctx, "RssSites")
	if !ok || raw == nil {
		return nil, false
	}
	var ids []int64
	if arr, ok := raw.([]any); ok {
		for _, it := range arr {
			switch v := it.(type) {
			case float64:
				if v > 0 {
					ids = append(ids, int64(v))
				}
			case int:
				if v > 0 {
					ids = append(ids, int64(v))
				}
			case int64:
				if v > 0 {
					ids = append(ids, v)
				}
			case string:
				if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && n > 0 {
					ids = append(ids, n)
				}
			}
		}
	}
	if len(ids) == 0 {
		// 用户显式保存了空列表 []，应跳过 RSS 抓取而非回退全站
		return nil, true
	}
	if s.deps.SiteChain != nil {
		if resolved, rerr := s.deps.SiteChain.ResolveActiveSites(ctx, ids); rerr == nil && len(resolved) > 0 {
			return ids, true
		}
		return nil, true
	}
	return ids, true
}

func (s *Server) handleSubscribeRefresh(w http.ResponseWriter, r *http.Request) {
	reaped := []string{}
	rssFetched := 0
	rssMatched := 0
	if s.deps.SubscribeChain != nil {
		if rHashes, _ := s.deps.SubscribeChain.ReapStalledDownloads(r.Context()); len(rHashes) > 0 {
			reaped = rHashes
		}
	}
	if s.deps.SiteChain != nil && s.deps.SubscribeChain != nil && s.deps.SubscribeRepo != nil {
		if subs, err := s.deps.SubscribeRepo.ListActiveSubscribes(r.Context()); err == nil && len(subs) > 0 {
			rssSiteIDs, explicitEmpty := s.readRssSiteIDs(r.Context())
			if !explicitEmpty || len(rssSiteIDs) > 0 {
				if torrents, ferr := s.deps.SiteChain.FetchRSSFeeds(r.Context(), rssSiteIDs, 4); ferr == nil && len(torrents) > 0 {
					rssFetched = len(torrents)
					rssMatched, _ = s.deps.SubscribeChain.ProcessRSSBatch(r.Context(), torrents)
				}
			}
		}
	}
	s.invalidateSubscribeCalendarCache()
	if s.deps.Logs != nil {
		s.deps.Logs.Logger(domain.ScopeSubscribe).InfoContext(r.Context(), "手动触发订阅刷新完成",
			"reaped_count", len(reaped),
			"rss_fetched", rssFetched,
			"rss_matched", rssMatched,
		)
	}
	writeJSON(w, http.StatusOK, APIResponse{
		Success: true,
		Message: "订阅巡检刷新完成",
		Data: map[string]any{
			"reaped_count":  len(reaped),
			"reaped_hashes": reaped,
			"rss_fetched":   rssFetched,
			"rss_matched":   rssMatched,
		},
	})
}

func (s *Server) handleListSubscribes(w http.ResponseWriter, r *http.Request) {
	if s.deps.SubscribeRepo == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	list, err := s.listAllUnarchivedSubscribes(r.Context())
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "查询订阅列表失败")
		return
	}
	if list == nil {
		list = []*chain.SubscribeRecord{}
	}
	s.enrichSubscribeViews(list)
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleGetSubscribe(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 || s.deps.SubscribeRepo == nil {
		writeDetailError(w, http.StatusNotFound, "订阅不存在")
		return
	}
	sub, err := s.deps.SubscribeRepo.GetSubscribe(r.Context(), id)
	if err != nil || sub == nil {
		writeDetailError(w, http.StatusNotFound, "订阅不存在")
		return
	}
	s.enrichSubscribeViews([]*chain.SubscribeRecord{sub})
	writeJSON(w, http.StatusOK, sub)
}

// subscribeBoolFields 列出存量订阅载荷中可能以 0/1 整型或 true/false 布尔形式传入的全部字段。
var subscribeBoolFields = []string{
	"best_version",
	"best_version_full",
	"hold_for_best_version",
	"search_imdbid",
	"skip_library_check",
	"include_variants",
	"backfill_on_first_download",
	"manual_total_episode",
	"early_release",
}

func coerceFlexBool(v any) (bool, bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case float64:
		return x != 0, true
	case int:
		return x != 0, true
	case int64:
		return x != 0, true
	case string:
		switch strings.ToLower(strings.TrimSpace(x)) {
		case "1", "true", "yes", "on":
			return true, true
		case "0", "false", "no", "off", "":
			return false, true
		}
	case nil:
		return false, true
	}
	return false, false
}

// decodeSubscribeRecordWithMask 兼容存量 SQLite/旧前端传入 0/1 与 true/false 混合布尔、
// note 为纯文本或数组/对象载荷，同时返回请求体中实际出现的字段掩码供 PUT 增量合并。
func decodeSubscribeRecordWithMask(r *http.Request) (chain.SubscribeRecord, map[string]bool, error) {
	var raw map[string]any
	if err := decodeJSONBody(r, &raw); err != nil {
		return chain.SubscribeRecord{}, nil, err
	}
	present := make(map[string]bool, len(raw))
	for k := range raw {
		present[k] = true
	}

	var manualTotalEp *bool
	for _, field := range subscribeBoolFields {
		if val, exists := raw[field]; exists {
			if b, ok := coerceFlexBool(val); ok {
				if field == "manual_total_episode" {
					v := b
					manualTotalEp = &v
					delete(raw, field)
				} else {
					raw[field] = b
				}
			}
		}
	}

	// 兼容前端传 note: "纯文本" / note: [1,2,3] / user_note: "纯文本" / note: {"user_note": "..."}
	var userNoteFromPayload *string
	if rawUN, hasUN := raw["user_note"]; hasUN {
		if s, ok := rawUN.(string); ok {
			v := s
			userNoteFromPayload = &v
		} else if rawUN == nil {
			v := ""
			userNoteFromPayload = &v
		}
	}
	if rawNote, hasNote := raw["note"]; hasNote {
		switch nv := rawNote.(type) {
		case string:
			v := nv
			if userNoteFromPayload == nil {
				userNoteFromPayload = &v
			}
			noteObj := map[string]any{}
			if *userNoteFromPayload != "" {
				noteObj["user_note"] = *userNoteFromPayload
			}
			raw["note"] = noteObj
			present["note_is_string"] = true
		case []any:
			// 兼容存量 Python JSON 数组（已完成集数列表）
			if _, hasComp := raw["completed_episodes"]; !hasComp {
				eps := make([]int, 0, len(nv))
				for _, item := range nv {
					switch x := item.(type) {
					case float64:
						eps = append(eps, int(x))
					case int:
						eps = append(eps, x)
					}
				}
				raw["completed_episodes"] = eps
			}
			delete(raw, "note")
		case map[string]any:
			if userNoteFromPayload != nil {
				if *userNoteFromPayload != "" {
					nv["user_note"] = *userNoteFromPayload
				} else {
					delete(nv, "user_note")
				}
			} else if existingUN, ok := nv["user_note"].(string); ok {
				v := existingUN
				userNoteFromPayload = &v
			}
		case nil:
			delete(raw, "note")
		}
	}
	if userNoteFromPayload != nil {
		raw["user_note"] = *userNoteFromPayload
	}

	b, err := json.Marshal(raw)
	if err != nil {
		return chain.SubscribeRecord{}, nil, err
	}
	var rec chain.SubscribeRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return chain.SubscribeRecord{}, nil, err
	}
	if userNoteFromPayload != nil {
		rec.UserNote = *userNoteFromPayload
		if rec.Note == nil {
			rec.Note = map[string]any{}
		}
		if rec.UserNote != "" {
			rec.Note["user_note"] = rec.UserNote
		} else {
			delete(rec.Note, "user_note")
		}
	}
	if manualTotalEp != nil {
		if rec.Note == nil {
			rec.Note = map[string]any{}
		}
		rec.Note["manual_total_episode"] = *manualTotalEp
	}
	return rec, present, nil
}

// decodeSubscribeRecord 兼容存量 SQLite/旧前端传入 0/1 与 true/false 混合布尔及 note 纯文本载荷。
func decodeSubscribeRecord(r *http.Request) (chain.SubscribeRecord, error) {
	rec, _, err := decodeSubscribeRecordWithMask(r)
	return rec, err
}

func (s *Server) handleAddSubscribe(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := PrincipalFromContext(ctx)
	rec, present, err := decodeSubscribeRecordWithMask(r)
	if err != nil || strings.TrimSpace(rec.Name) == "" {
		writeDetailError(w, http.StatusBadRequest, "订阅参数无效")
		return
	}
	rec.Type = domain.NormalizeMediaType(string(rec.Type))
	rec.State = chain.NormalizeSubscribeState(rec.State)
	if rec.Username == "" && p != nil && p.User != nil {
		rec.Username = p.User.Name
	}
	if present["season"] && rec.Season == 0 && rec.Type == domain.MediaTypeTV {
		if rec.Note == nil {
			rec.Note = map[string]any{}
		}
		rec.Note["explicit_season_zero"] = true
	}
	if rec.EarlyReleaseDays > 0 {
		rec.EarlyRelease = true
	}
	if rec.ReleaseGroup != "" || rec.EpisodeOffset != "" || rec.TargetStorage != "" || rec.EarlyRelease || rec.EarlyReleaseDays > 0 {
		if rec.Note == nil {
			rec.Note = map[string]any{}
		}
		if rec.ReleaseGroup != "" {
			rec.Note["release_group"] = rec.ReleaseGroup
		}
		if rec.EpisodeOffset != "" {
			rec.Note["episode_offset"] = rec.EpisodeOffset
		}
		if rec.TargetStorage != "" {
			rec.Note["target_storage"] = rec.TargetStorage
		}
		if rec.EarlyRelease {
			rec.Note["early_release"] = true
		}
		if rec.EarlyReleaseDays > 0 {
			rec.Note["early_release_days"] = rec.EarlyReleaseDays
		}
	}
	if s.deps.SubscribeChain == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "订阅链未初始化"})
		return
	}
	isSuper := p != nil && p.User != nil && p.User.IsSuperuser
	id, err := s.deps.SubscribeChain.AddSubscribe(ctx, &rec, isSuper, false)
	if err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "添加订阅成功", Data: map[string]any{"id": id}})
	s.invalidateSubscribeCalendarCache()

	// 新建非暂停/非待定订阅后立即异步触发首搜（不阻塞 HTTP 返回；若进程重启未跑完，状态仍为 'N' 由 5 分钟新建任务自动兜底）
	if rec.State != chain.SubscribeStatePaused && rec.State != chain.SubscribeStatePending {
		subChain := s.deps.SubscribeChain
		subName := rec.Name
		subSeason := rec.Season
		subLogs := s.deps.Logs
		go func() {
			bgCtx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			startAt := time.Now()
			if subLogs != nil {
				subLogs.Logger(domain.ScopeSubscribe).DebugContext(bgCtx, "新建订阅触发自动首搜", "sub_id", id, "name", subName, "season", subSeason)
			}
			round, serr := subChain.ExecuteSubscribeSearch(bgCtx, id, "immediate", nil)
			s.invalidateSubscribeCalendarCache()
			if subLogs != nil {
				if serr != nil {
					subLogs.Logger(domain.ScopeSubscribe).WarnContext(bgCtx, "新建订阅自动首搜失败，将由定时任务重试",
						"sub_id", id,
						"name", subName,
						"season", subSeason,
						"reason", serr.Error(),
						"span_ms", time.Since(startAt).Milliseconds(),
					)
				} else if round != nil {
					subLogs.Logger(domain.ScopeSubscribe).InfoContext(bgCtx, "新建订阅自动首搜完成",
						"sub_id", id,
						"name", subName,
						"season", subSeason,
						"count", round.TotalFound,
						"selected", round.SelectedCount,
						"span_ms", time.Since(startAt).Milliseconds(),
					)
				}
			}
		}()
	}
}

func (s *Server) handleUpdateSubscribe(w http.ResponseWriter, r *http.Request) {
	if s.deps.SubscribeRepo == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "订阅仓储未初始化"})
		return
	}
	rec, present, err := decodeSubscribeRecordWithMask(r)
	if err != nil || rec.ID <= 0 {
		writeDetailError(w, http.StatusBadRequest, "订阅更新参数无效")
		return
	}
	if s.deps.SubscribeChain != nil {
		unlock, lerr := s.deps.SubscribeChain.AcquireSubscribeLock(r.Context(), rec.ID)
		if lerr != nil {
			writeDetailError(w, http.StatusInternalServerError, "获取订阅锁失败")
			return
		}
		defer unlock()
	}
	existing, err := s.deps.SubscribeRepo.GetSubscribe(r.Context(), rec.ID)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "查询存量订阅失败")
		return
	}
	if existing == nil {
		writeDetailError(w, http.StatusNotFound, "订阅不存在")
		return
	}

	// 增量合并用户可编辑字段，严禁覆盖清空运行态字段：
	// DecisionSummary / CompletedEpisodes / MissingEpisodes / ExistingRelPaths /
	// EpisodePriority / CurrentPriority / VersionProgress / LastUpdate
	merged := *existing
	if present["name"] && strings.TrimSpace(rec.Name) != "" {
		merged.Name = rec.Name
	}
	if present["year"] {
		merged.Year = rec.Year
	}
	if present["type"] && strings.TrimSpace(string(rec.Type)) != "" {
		merged.Type = domain.NormalizeMediaType(string(rec.Type))
	}
	if present["keyword"] {
		merged.Keyword = rec.Keyword
	}
	if present["tmdbid"] {
		merged.TMDBID = rec.TMDBID
	}
	if present["imdbid"] {
		merged.IMDBID = rec.IMDBID
	}
	if present["doubanid"] {
		merged.DoubanID = rec.DoubanID
	}
	if present["bangumiid"] {
		merged.BangumiID = rec.BangumiID
	}
	if present["season"] {
		merged.Season = rec.Season
		if merged.Type == domain.MediaTypeTV {
			if merged.Note == nil {
				merged.Note = map[string]any{}
			}
			if rec.Season == 0 {
				merged.Note["explicit_season_zero"] = true
			} else {
				delete(merged.Note, "explicit_season_zero")
			}
		}
	}
	if present["poster"] {
		merged.Poster = rec.Poster
	}
	if present["backdrop"] {
		merged.Backdrop = rec.Backdrop
	}
	if present["description"] {
		merged.Description = rec.Description
	}
	if present["vote"] {
		merged.Vote = rec.Vote
	}
	if present["custom_words"] {
		merged.CustomWords = rec.CustomWords
	}
	if present["total_episode"] {
		merged.TotalEpisode = rec.TotalEpisode
	}
	if present["start_episode"] {
		merged.StartEpisode = rec.StartEpisode
	}
	if present["lack_episode"] {
		merged.LackEpisode = rec.LackEpisode
	}
	if present["state"] && strings.TrimSpace(rec.State) != "" {
		merged.State = chain.NormalizeSubscribeState(rec.State)
	}
	if present["username"] {
		merged.Username = rec.Username
	}
	if present["sites"] {
		merged.Sites = rec.Sites
	}
	if present["downloader"] {
		merged.Downloader = rec.Downloader
	}
	if present["save_path"] {
		merged.SavePath = rec.SavePath
	}
	if present["filter_groups"] {
		merged.FilterGroups = rec.FilterGroups
	}
	if present["include"] {
		merged.Include = rec.Include
	}
	if present["exclude"] {
		merged.Exclude = rec.Exclude
	}
	if present["quality"] {
		merged.Quality = rec.Quality
	}
	if present["resolution"] {
		merged.Resolution = rec.Resolution
	}
	if present["effect"] {
		merged.Effect = rec.Effect
	}
	if present["release_group"] {
		merged.ReleaseGroup = rec.ReleaseGroup
		if merged.Note == nil {
			merged.Note = map[string]any{}
		}
		if strings.TrimSpace(rec.ReleaseGroup) != "" {
			merged.Note["release_group"] = strings.TrimSpace(rec.ReleaseGroup)
		} else {
			delete(merged.Note, "release_group")
		}
	}
	if present["episode_offset"] {
		merged.EpisodeOffset = rec.EpisodeOffset
		if merged.Note == nil {
			merged.Note = map[string]any{}
		}
		if strings.TrimSpace(rec.EpisodeOffset) != "" {
			merged.Note["episode_offset"] = strings.TrimSpace(rec.EpisodeOffset)
		} else {
			delete(merged.Note, "episode_offset")
		}
	}
	if present["target_storage"] {
		merged.TargetStorage = rec.TargetStorage
		if merged.Note == nil {
			merged.Note = map[string]any{}
		}
		if strings.TrimSpace(rec.TargetStorage) != "" {
			merged.Note["target_storage"] = strings.TrimSpace(rec.TargetStorage)
		} else {
			delete(merged.Note, "target_storage")
		}
	}
	if present["best_version"] {
		merged.BestVersion = rec.BestVersion
	}
	if present["best_version_full"] {
		merged.BestVersionFull = rec.BestVersionFull
	}
	if present["hold_for_best_version"] {
		merged.HoldForBestVersion = rec.HoldForBestVersion
	}
	if present["upgrade_min_delta"] {
		merged.UpgradeMinDelta = rec.UpgradeMinDelta
	}
	if present["version_mode"] {
		merged.VersionMode = rec.VersionMode
	}
	if present["version_rules"] {
		merged.VersionRules = rec.VersionRules
	}
	if present["include_variants"] {
		merged.IncludeVariants = rec.IncludeVariants
	}
	if present["include_variant_types"] {
		merged.IncludeVariantTypes = rec.IncludeVariantTypes
	}
	if present["episode_group"] {
		merged.EpisodeGroup = rec.EpisodeGroup
	}
	if present["skip_library_check"] {
		merged.SkipLibraryCheck = rec.SkipLibraryCheck
	}
	if present["search_imdbid"] {
		merged.SearchIMDBID = rec.SearchIMDBID
	}
	if present["media_category"] {
		merged.MediaCategory = rec.MediaCategory
	}
	if present["backfill_on_first_download"] {
		merged.BackfillOnFirstDL = rec.BackfillOnFirstDL
	}
	if present["early_release"] {
		merged.EarlyRelease = rec.EarlyRelease
		if !rec.EarlyRelease {
			merged.EarlyReleaseDays = 0
		}
		if merged.Note == nil {
			merged.Note = map[string]any{}
		}
		if merged.EarlyRelease {
			merged.Note["early_release"] = true
		} else {
			delete(merged.Note, "early_release")
			delete(merged.Note, "early_release_days")
		}
	}
	if present["early_release_days"] {
		days := rec.EarlyReleaseDays
		if days < 0 {
			days = 0
		}
		if days > chain.MaxCalendarEarlyDays {
			days = chain.MaxCalendarEarlyDays
		}
		merged.EarlyReleaseDays = days
		if days > 0 {
			merged.EarlyRelease = true
		}
		if merged.Note == nil {
			merged.Note = map[string]any{}
		}
		if days > 0 {
			merged.Note["early_release"] = true
			merged.Note["early_release_days"] = days
		} else {
			delete(merged.Note, "early_release_days")
		}
	}
	if present["user_note"] || present["note_is_string"] {
		merged.UserNote = rec.UserNote
		if merged.Note == nil {
			merged.Note = map[string]any{}
		}
		if merged.UserNote != "" {
			merged.Note["user_note"] = merged.UserNote
		} else {
			delete(merged.Note, "user_note")
		}
	} else if present["note"] && rec.Note != nil {
		if merged.Note == nil {
			merged.Note = map[string]any{}
		}
		// 仅合并用户非运行态键，绝不覆盖 missing_episodes / completed_episodes / existing_rel_paths / rss_unlocked_episodes
		for k, v := range rec.Note {
			switch k {
			case "missing_episodes", "completed_episodes", "existing_rel_paths", "rss_unlocked_episodes":
				continue
			case "user_note":
				if s, ok := v.(string); ok {
					merged.UserNote = s
				}
				merged.Note[k] = v
			default:
				merged.Note[k] = v
			}
		}
	}
	if present["manual_total_episode"] && rec.Note != nil {
		if merged.Note == nil {
			merged.Note = map[string]any{}
		}
		merged.Note["manual_total_episode"] = rec.Note["manual_total_episode"]
	}

	if err := s.deps.SubscribeRepo.SaveSubscribe(r.Context(), &merged); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "更新订阅失败")
		return
	}
	s.invalidateSubscribeCalendarCache()
	s.enrichSubscribeViews([]*chain.SubscribeRecord{&merged})
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: merged})
}

func (s *Server) handleDeleteSubscribe(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeDetailError(w, http.StatusBadRequest, "订阅 ID 无效")
		return
	}
	if err := s.deps.DB.DeleteSubscribeByID(r.Context(), id); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "删除订阅失败")
		return
	}
	if s.deps.SubscribeChain != nil {
		s.deps.SubscribeChain.ReleaseLeasesBySubscribeID(id)
	}
	s.invalidateSubscribeCalendarCache()
	if s.deps.Bus != nil {
		s.deps.Bus.Publish(r.Context(), domain.EventSubscribeDeleted, map[string]any{"subscribe_id": id})
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true})
}

func (s *Server) handleUpdateSubscribeStatus(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeDetailError(w, http.StatusBadRequest, "订阅 ID 无效")
		return
	}
	state := strings.TrimSpace(r.URL.Query().Get("state"))
	if state == "" {
		var body struct {
			State string `json:"state"`
		}
		_ = decodeJSONBody(r, &body)
		state = strings.TrimSpace(body.State)
	}
	if state == "" {
		writeDetailError(w, http.StatusBadRequest, "缺少 state 参数")
		return
	}
	state = chain.NormalizeSubscribeState(state)
	if err := s.deps.DB.UpdateSubscribeState(r.Context(), id, state); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "更新订阅状态失败")
		return
	}
	s.invalidateSubscribeCalendarCache()
	writeJSON(w, http.StatusOK, APIResponse{Success: true})
}

// handleSubscribeByMediaValue 支持 season 与 episode_group 三态精确匹配（空串/NULL 同默认分组）。
func (s *Server) handleSubscribeByMediaValue(w http.ResponseWriter, r *http.Request, rawMediaID string) {
	if s.deps.SubscribeRepo == nil {
		writeJSON(w, http.StatusOK, nil)
		return
	}
	mediaID := strings.TrimSpace(rawMediaID)
	season := parseIntQuery(r, "season", -1)
	epGroup := strings.TrimSpace(r.URL.Query().Get("episode_group"))

	list, err := s.listAllUnarchivedSubscribes(r.Context())
	if err != nil {
		writeJSON(w, http.StatusOK, nil)
		return
	}
	tmdbID := 0
	if strings.HasPrefix(mediaID, "tmdb:") {
		tmdbID, _ = strconv.Atoi(strings.TrimPrefix(mediaID, "tmdb:"))
	} else if n, err := strconv.Atoi(mediaID); err == nil {
		tmdbID = n
	}

	for _, sub := range list {
		matchedID := (tmdbID > 0 && sub.TMDBID == tmdbID) ||
			(sub.IMDBID != "" && sub.IMDBID == mediaID) ||
			(sub.BangumiID > 0 && ("bangumi:"+strconv.Itoa(sub.BangumiID) == mediaID))
		if !matchedID {
			continue
		}
		if season >= 0 && sub.Season != season {
			continue
		}
		subEG := ""
		if sub.EpisodeGroup != nil {
			subEG = strings.TrimSpace(*sub.EpisodeGroup)
		}
		if subEG != epGroup {
			continue
		}
		s.enrichSubscribeViews([]*chain.SubscribeRecord{sub})
		writeJSON(w, http.StatusOK, sub)
		return
	}
	writeJSON(w, http.StatusOK, nil)
}

const subscribeCalendarCacheTTL = 5 * time.Minute

func (s *Server) invalidateSubscribeCalendarCache() {
	s.subCalMu.Lock()
	s.subCalItems = nil
	s.subCalExpiresAt = time.Time{}
	s.subCalMu.Unlock()
}

func (s *Server) handleSubscribeCalendar(w http.ResponseWriter, r *http.Request) {
	if s.deps.SubscribeRepo == nil || s.deps.SubscribeChain == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	forceRefresh := strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("refresh")), "1") ||
		strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("refresh")), "true")
	now := time.Now()
	if !forceRefresh {
		s.subCalMu.RLock()
		if s.subCalItems != nil && now.Before(s.subCalExpiresAt) {
			cached := s.subCalItems
			s.subCalMu.RUnlock()
			writeJSON(w, http.StatusOK, cached)
			return
		}
		s.subCalMu.RUnlock()
	}
	list, err := s.listAllUnarchivedSubscribes(r.Context())
	if err != nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	out := make([]map[string]any, len(list))
	if len(list) > 0 {
		sem := make(chan struct{}, 16)
		var wg sync.WaitGroup
		for i, sub := range list {
			wg.Add(1)
			go func(idx int, rec *chain.SubscribeRecord) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				subCtx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
				plan := s.deps.SubscribeChain.PlanCalendarBackfill(subCtx, rec)
				cancel()
				out[idx] = map[string]any{
					"subscribe_id": rec.ID,
					"name":         rec.Name,
					"season":       rec.Season,
					"state":        rec.State,
					"plan":         plan,
				}
			}(i, sub)
		}
		wg.Wait()
	}
	s.subCalMu.Lock()
	s.subCalItems = out
	s.subCalExpiresAt = time.Now().Add(subscribeCalendarCacheTTL)
	s.subCalMu.Unlock()
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleSubscribePopular(w http.ResponseWriter, r *http.Request) {
	if s.deps.Metadata == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	stype := domain.NormalizeMediaType(r.URL.Query().Get("stype"))
	if stype == domain.MediaTypeUnknown {
		stype = domain.NormalizeMediaType(r.URL.Query().Get("type"))
	}
	page := parseIntQuery(r, "page", 1)
	items, err := s.deps.Metadata.Recommend(r.Context(), metadata.DiscoverRequest{
		Sources:   []string{metadata.SourceTMDB},
		Category:  "popular",
		MediaType: stype,
		Page:      page,
		Limit:     24,
	})
	if err != nil || items == nil {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	// 补齐 tmdbid 与当前已订阅映射，兼容老 Neo 热门订阅卡片字段
	subTMDB := make(map[int]bool)
	if list, lerr := s.listAllUnarchivedSubscribes(r.Context()); lerr == nil {
		for _, sub := range list {
			if sub != nil && sub.TMDBID > 0 {
				subTMDB[sub.TMDBID] = true
			}
		}
	}
	out := make([]map[string]any, 0, len(items))
	for _, it := range items {
		out = append(out, map[string]any{
			"source":        it.Source,
			"type":          it.Type,
			"title":         it.Title,
			"name":          it.Title,
			"original_title": it.OriginalTitle,
			"year":          it.Year,
			"tmdbid":        it.TMDBID,
			"tmdb_id":       it.TMDBID,
			"poster_path":   it.PosterPath,
			"poster":        it.PosterPath,
			"backdrop_path": it.BackdropPath,
			"overview":      it.Overview,
			"vote_average":  it.VoteAverage,
			"vote":          it.VoteAverage,
			"count":         it.VoteCount,
			"subscribed":    subTMDB[it.TMDBID],
		})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleSubscribePreset(w http.ResponseWriter, r *http.Request) {
	if s.deps.SubscribeChain == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: map[string]any{}})
		return
	}
	title := strings.TrimSpace(r.URL.Query().Get("title"))
	cat := strings.TrimSpace(r.URL.Query().Get("category"))
	tmdbID := parseIntQuery(r, "tmdbid", 0)
	season := parseIntQuery(r, "season", 1)
	preset := s.deps.SubscribeChain.BuildSubscribeFormPreset(r.Context(), &domain.MediaInfo{
		Title:    title,
		Category: cat,
		TMDBID:   tmdbID,
		Type:     domain.NormalizeMediaType(r.URL.Query().Get("type")),
	}, season)
	// 读取全局 RssSites 作为默认订阅站点提示
	if len(preset.Sites) == 0 && s.deps.DB != nil {
		if raw, ok, _ := s.deps.DB.GetConfig(r.Context(), "RssSites"); ok && raw != nil {
			if arr, ok := raw.([]any); ok {
				for _, it := range arr {
					switch v := it.(type) {
					case float64:
						if v > 0 {
							preset.Sites = append(preset.Sites, int64(v))
						}
					case int:
						if v > 0 {
							preset.Sites = append(preset.Sites, int64(v))
						}
					case string:
						if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && n > 0 {
							preset.Sites = append(preset.Sites, n)
						}
					}
				}
			}
		}
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: preset})
}

func (s *Server) canManageSubscribe(r *http.Request, sub *chain.SubscribeRecord) bool {
	p, ok := PrincipalFromContext(r.Context())
	if !ok || p == nil || p.User == nil {
		return false
	}
	if p.User.IsSuperuser {
		return true
	}
	return sub != nil && strings.EqualFold(strings.TrimSpace(sub.Username), strings.TrimSpace(p.User.Name))
}

func (s *Server) handleSubscribeSearchByID(w http.ResponseWriter, r *http.Request, idStr string) {
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || id <= 0 || s.deps.SubscribeChain == nil || s.deps.SubscribeRepo == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "订阅或订阅链不可用"})
		return
	}
	sub, err := s.deps.SubscribeRepo.GetSubscribe(r.Context(), id)
	if err != nil || sub == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "订阅不存在"})
		return
	}
	if !s.canManageSubscribe(r, sub) {
		writeDetailError(w, http.StatusForbidden, "无权搜索他人订阅")
		return
	}
	summary, err := s.deps.SubscribeChain.ExecuteSubscribeSearch(r.Context(), id, "manual", nil)
	if err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	s.invalidateSubscribeCalendarCache()
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "订阅搜索完成", Data: sanitizeDecisionRoundForAPI(summary)})
}

func (s *Server) handleSubscribeForceSearch(w http.ResponseWriter, r *http.Request) {
	s.handleSubscribeSearchByID(w, r, r.PathValue("id"))
}

// handleSubscribeClearProgress 真实清空订阅的已完成集与进度计数，并将订阅重置为正常监控态（对齐老 Neo clear-progress）。
func (s *Server) handleSubscribeClearProgress(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 || s.deps.SubscribeRepo == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "订阅不可用"})
		return
	}
	sub, err := s.deps.SubscribeRepo.GetSubscribe(r.Context(), id)
	if err != nil || sub == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "订阅不存在"})
		return
	}
	if !s.canManageSubscribe(r, sub) {
		writeDetailError(w, http.StatusForbidden, "无权重置他人订阅进度")
		return
	}
	sub.CompletedEpisodes = nil
	sub.ExistingRelPaths = nil
	sub.EpisodePriority = nil
	sub.VersionProgress = nil
	sub.CurrentPriority = 0
	if sub.Note != nil {
		delete(sub.Note, "completed_episodes")
		delete(sub.Note, "existing_rel_paths")
		delete(sub.Note, "missing_episodes")
		delete(sub.Note, "rss_unlocked_episodes")
	}
	sub.MissingEpisodes = rebuildSubscribeMissingMap(sub, nil)
	if sub.TotalEpisode > 0 {
		start := sub.StartEpisode
		if start <= 0 {
			start = 1
		}
		if sub.TotalEpisode >= start {
			sub.LackEpisode = sub.TotalEpisode - start + 1
		} else {
			sub.LackEpisode = sub.TotalEpisode
		}
	}
	if sub.State == "S" || sub.State == "H" {
		sub.State = "R"
	}
	if err := s.deps.SubscribeRepo.SaveSubscribe(r.Context(), sub); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "清空订阅进度失败")
		return
	}
	if s.deps.SubscribeChain != nil {
		s.deps.SubscribeChain.ReleaseLeasesBySubscribeID(id)
	}
	s.invalidateSubscribeCalendarCache()
	s.enrichSubscribeViews([]*chain.SubscribeRecord{sub})
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "已清空订阅进度", Data: sub})
}

// handleSubscribeRecomputeProgress 重新基于本地媒体库与播出日历重算订阅缺集进度（对齐老 Neo recompute-progress）。
func (s *Server) handleSubscribeRecomputeProgress(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 || s.deps.SubscribeRepo == nil || s.deps.SubscribeChain == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "订阅或订阅链不可用"})
		return
	}
	sub, err := s.deps.SubscribeRepo.GetSubscribe(r.Context(), id)
	if err != nil || sub == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "订阅不存在"})
		return
	}
	if !s.canManageSubscribe(r, sub) {
		writeDetailError(w, http.StatusForbidden, "无权重算他人订阅进度")
		return
	}
	plan := s.deps.SubscribeChain.PlanCalendarBackfill(r.Context(), sub)
	if sub.TotalEpisode <= 0 {
		maxEp := 0
		for _, ep := range plan.TargetEpisodes {
			if ep > maxEp {
				maxEp = ep
			}
		}
		for _, ep := range plan.UnairedEpisodes {
			if ep > maxEp {
				maxEp = ep
			}
		}
		if maxEp > 0 {
			sub.TotalEpisode = maxEp
		}
	}
	completedSet := make(map[int]bool, len(sub.CompletedEpisodes))
	for _, ep := range sub.CompletedEpisodes {
		completedSet[ep] = true
	}
	sub.MissingEpisodes = rebuildSubscribeMissingMap(sub, completedSet)
	if sub.TotalEpisode > 0 {
		start := sub.StartEpisode
		if start <= 0 {
			start = 1
		}
		lack := 0
		for ep := start; ep <= sub.TotalEpisode; ep++ {
			if !completedSet[ep] {
				lack++
			}
		}
		sub.LackEpisode = lack
	}
	if err := s.deps.SubscribeRepo.SaveSubscribe(r.Context(), sub); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "重算订阅进度失败")
		return
	}
	s.invalidateSubscribeCalendarCache()
	s.enrichSubscribeViews([]*chain.SubscribeRecord{sub})
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "订阅进度重算完成", Data: sub})
}

// handleSubscribeForceRelease 一键强制放行决策追踪卡中被拒的候选种。
// 同时兼容传 { candidate_id } 与仅传 { title, enclosure } 在近 20 轮候选中自动反查匹配 candidate_id。
func (s *Server) handleSubscribeForceRelease(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 || s.deps.SubscribeChain == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "订阅或订阅链不可用"})
		return
	}
	var req struct {
		CandidateID string `json:"candidate_id"`
		Title       string `json:"title"`
		Enclosure   string `json:"enclosure"`
	}
	if err := decodeJSONBody(r, &req); err != nil {
		writeDetailError(w, http.StatusBadRequest, "强制放行参数无效")
		return
	}
	candID := strings.TrimSpace(req.CandidateID)
	title := strings.TrimSpace(req.Title)
	enclosure := strings.TrimSpace(req.Enclosure)
	if candID == "" && title == "" && enclosure == "" {
		writeDetailError(w, http.StatusBadRequest, "缺少 candidate_id 或候选种子 title/enclosure")
		return
	}
	if candID == "" && s.deps.SubscribeRepo != nil {
		sub, gerr := s.deps.SubscribeRepo.GetSubscribe(r.Context(), id)
		if gerr != nil || sub == nil || sub.DecisionSummary == nil {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "订阅尚无决策追踪记录"})
			return
		}
		candID = lookupCandidateIDInHistory(sub.DecisionSummary, title, enclosure)
		if candID == "" {
			writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "未在近 20 轮决策追踪中找到匹配候选"})
			return
		}
	}
	hash, err := s.deps.SubscribeChain.ForceApproveCandidate(r.Context(), id, candID)
	if err != nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: err.Error()})
		return
	}
	s.invalidateSubscribeCalendarCache()
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "已强制放行下载", Data: map[string]any{"download_hash": hash, "candidate_id": candID}})
}

func lookupCandidateIDInHistory(hist *chain.SubscribeDecisionHistory, title, enclosure string) string {
	if hist == nil || len(hist.Rounds) == 0 {
		return ""
	}
	matchEnc := func(rawEnc string) bool {
		if enclosure == "" {
			return false
		}
		trimmed := strings.TrimSpace(rawEnc)
		return trimmed == enclosure || sanitizeEnclosureURL(trimmed) == enclosure
	}
	// 倒序搜索近 20 轮：优先精确匹配 title+enclosure（兼容原链接与脱敏后链接），其次匹配 enclosure，最后匹配 title
	for rIdx := len(hist.Rounds) - 1; rIdx >= 0; rIdx-- {
		for _, c := range hist.Rounds[rIdx].Candidates {
			if c.CandidateID == "" {
				continue
			}
			if title != "" && enclosure != "" &&
				strings.EqualFold(strings.TrimSpace(c.Title), title) &&
				matchEnc(c.Enclosure) {
				return c.CandidateID
			}
		}
	}
	if enclosure != "" {
		for rIdx := len(hist.Rounds) - 1; rIdx >= 0; rIdx-- {
			for _, c := range hist.Rounds[rIdx].Candidates {
				if c.CandidateID != "" && matchEnc(c.Enclosure) {
					return c.CandidateID
				}
			}
		}
	}
	if title != "" {
		for rIdx := len(hist.Rounds) - 1; rIdx >= 0; rIdx-- {
			for _, c := range hist.Rounds[rIdx].Candidates {
				if c.CandidateID != "" && strings.EqualFold(strings.TrimSpace(c.Title), title) {
					return c.CandidateID
				}
			}
		}
	}
	return ""
}

func rebuildSubscribeMissingMap(sub *chain.SubscribeRecord, completedSet map[int]bool) map[string][]int {
	if sub == nil || sub.Type == domain.MediaTypeMovie || sub.TotalEpisode <= 0 {
		return nil
	}
	start := sub.StartEpisode
	if start <= 0 {
		start = 1
	}
	var missing []int
	for ep := start; ep <= sub.TotalEpisode; ep++ {
		if completedSet == nil || !completedSet[ep] {
			missing = append(missing, ep)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	seasonKey := strconv.Itoa(max(sub.Season, 1))
	if sub.Season == 0 && sub.Note != nil {
		if b, _ := sub.Note["explicit_season_zero"].(bool); b {
			seasonKey = "0"
		}
	}
	return map[string][]int{seasonKey: missing}
}

func sanitizeEnclosureURL(raw string) string {
	return chain.SanitizeCandidateURL(raw)
}

func sanitizeDecisionRoundForAPI(r *chain.DecisionRoundSummary) *chain.DecisionRoundSummary {
	return chain.SanitizeDecisionRound(r)
}

func sanitizeDecisionHistoryForAPI(h *chain.SubscribeDecisionHistory) *chain.SubscribeDecisionHistory {
	return chain.SanitizeDecisionHistory(h)
}

func (s *Server) handleSubscribeDecisionsID(w http.ResponseWriter, r *http.Request, idStr string) {
	id, err := strconv.ParseInt(idStr, 10, 64)
	if err != nil || id <= 0 || s.deps.SubscribeRepo == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "订阅不存在"})
		return
	}
	sub, err := s.deps.SubscribeRepo.GetSubscribe(r.Context(), id)
	if err != nil || sub == nil {
		writeJSON(w, http.StatusOK, APIResponse{Success: false, Message: "订阅不存在"})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: sanitizeDecisionHistoryForAPI(sub.DecisionSummary)})
}

func (s *Server) handleListSubscribeHistoryType(w http.ResponseWriter, r *http.Request, mtype string) {
	page := parseIntQuery(r, "page", 1)
	count := parseIntQuery(r, "count", 100)
	list, err := s.deps.DB.ListSubscribeHistory(r.Context(), mtype, page, count)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "查询订阅历史失败")
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) handleDeleteSubscribeHistory(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeDetailError(w, http.StatusBadRequest, "订阅历史 ID 无效")
		return
	}
	if err := s.deps.DB.DeleteSubscribeHistory(r.Context(), id); err != nil {
		writeDetailError(w, http.StatusInternalServerError, "删除订阅历史失败")
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: true})
}
