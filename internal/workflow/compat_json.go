package workflow

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// ==================== 存量 Python / VueFlow 异形 JSON 兼容解码辅助 ====================

func trimJSON(raw json.RawMessage) []byte {
	return bytes.TrimSpace(raw)
}

func isJSONNullOrEmpty(raw json.RawMessage) bool {
	b := trimJSON(raw)
	return len(b) == 0 || bytes.Equal(b, []byte("null"))
}

func isJSONObject(raw json.RawMessage) bool {
	b := trimJSON(raw)
	return len(b) > 0 && b[0] == '{'
}

func isJSONArray(raw json.RawMessage) bool {
	b := trimJSON(raw)
	return len(b) > 0 && b[0] == '['
}

func decodeFlexString(raw json.RawMessage) string {
	b := trimJSON(raw)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		return ""
	}
	var s string
	if json.Unmarshal(b, &s) == nil {
		return s
	}
	var n json.Number
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if dec.Decode(&n) == nil && n.String() != "" {
		return n.String()
	}
	var bl bool
	if json.Unmarshal(b, &bl) == nil {
		return strconv.FormatBool(bl)
	}
	// object / array 回退为紧凑 JSON 文本，确保不触发类型崩溃
	var compact bytes.Buffer
	if json.Compact(&compact, b) == nil {
		return compact.String()
	}
	return string(b)
}

func decodeFlexInt64(raw json.RawMessage) (int64, bool) {
	b := trimJSON(raw)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		return 0, false
	}
	var i int64
	if json.Unmarshal(b, &i) == nil {
		return i, true
	}
	var f float64
	if json.Unmarshal(b, &f) == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
		return int64(f), true
	}
	var s string
	if json.Unmarshal(b, &s) == nil {
		s = strings.TrimSpace(s)
		if s == "" {
			return 0, false
		}
		if iv, err := strconv.ParseInt(s, 10, 64); err == nil {
			return iv, true
		}
		if fv, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(fv) && !math.IsInf(fv, 0) {
			return int64(fv), true
		}
	}
	return 0, false
}

func decodeFlexInt(raw json.RawMessage) (int, bool) {
	v, ok := decodeFlexInt64(raw)
	return int(v), ok
}

func decodeFlexIntPtr(raw json.RawMessage) *int {
	if v, ok := decodeFlexInt(raw); ok {
		return &v
	}
	return nil
}

func decodeFlexFloat(raw json.RawMessage) (float64, bool) {
	b := trimJSON(raw)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		return 0, false
	}
	var f float64
	if json.Unmarshal(b, &f) == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
		return f, true
	}
	var s string
	if json.Unmarshal(b, &s) == nil {
		s = strings.TrimSpace(s)
		if s == "" {
			return 0, false
		}
		if fv, err := strconv.ParseFloat(s, 64); err == nil && !math.IsNaN(fv) && !math.IsInf(fv, 0) {
			return fv, true
		}
	}
	return 0, false
}

func decodeFlexBool(raw json.RawMessage) (bool, bool) {
	b := trimJSON(raw)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		return false, false
	}
	var bl bool
	if json.Unmarshal(b, &bl) == nil {
		return bl, true
	}
	if n, ok := decodeFlexInt64(b); ok {
		return n != 0, true
	}
	var s string
	if json.Unmarshal(b, &s) == nil {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "true", "1", "yes", "on":
			return true, true
		case "false", "0", "no", "off", "":
			return false, true
		}
	}
	return false, false
}

func decodeFlexBoolPtr(raw json.RawMessage) *bool {
	if v, ok := decodeFlexBool(raw); ok {
		return &v
	}
	return nil
}

func decodeFlexMap(raw json.RawMessage) map[string]any {
	if !isJSONObject(raw) {
		return nil
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil
	}
	return m
}

func decodeFlexStringMap(raw json.RawMessage) map[string]string {
	if !isJSONObject(raw) {
		return nil
	}
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rawMap); err != nil {
		return nil
	}
	out := make(map[string]string, len(rawMap))
	for k, v := range rawMap {
		out[k] = decodeFlexString(v)
	}
	return out
}

func decodeFlexNodeOutputs(raw json.RawMessage) map[string]map[string]any {
	if !isJSONObject(raw) {
		return nil
	}
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rawMap); err != nil {
		return nil
	}
	out := make(map[string]map[string]any, len(rawMap))
	for k, v := range rawMap {
		if isJSONNullOrEmpty(v) {
			continue
		}
		if isJSONObject(v) {
			var sub map[string]any
			if json.Unmarshal(v, &sub) == nil {
				out[k] = sub
				continue
			}
		}
		var anyVal any
		if json.Unmarshal(v, &anyVal) == nil {
			out[k] = map[string]any{"value": anyVal}
		}
	}
	return out
}

func decodeFlexActionCache(raw json.RawMessage) map[string][]string {
	if !isJSONObject(raw) {
		return nil
	}
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(raw, &rawMap); err != nil {
		return nil
	}
	out := make(map[string][]string, len(rawMap))
	for k, v := range rawMap {
		if isJSONNullOrEmpty(v) {
			continue
		}
		if isJSONArray(v) {
			var arr []json.RawMessage
			if json.Unmarshal(v, &arr) == nil {
				items := make([]string, 0, len(arr))
				for _, it := range arr {
					if s := decodeFlexString(it); s != "" {
						items = append(items, s)
					}
				}
				out[k] = items
				continue
			}
		}
		if s := decodeFlexString(v); s != "" {
			out[k] = []string{s}
		}
	}
	return out
}

func decodeFlexStringSlice(raw json.RawMessage, splitComma bool) []string {
	if isJSONNullOrEmpty(raw) {
		return nil
	}
	if isJSONArray(raw) {
		var arr []json.RawMessage
		if json.Unmarshal(raw, &arr) != nil {
			return nil
		}
		out := make([]string, 0, len(arr))
		for _, it := range arr {
			if isJSONNullOrEmpty(it) {
				continue
			}
			if isJSONObject(it) {
				var obj map[string]json.RawMessage
				if json.Unmarshal(it, &obj) == nil {
					for _, key := range []string{"name", "title", "label", "iso_3166_1", "value", "id"} {
						if val, ok := obj[key]; ok && !isJSONNullOrEmpty(val) {
							if s := strings.TrimSpace(decodeFlexString(val)); s != "" {
								out = append(out, s)
								goto nextElem
							}
						}
					}
				}
			}
			if s := strings.TrimSpace(decodeFlexString(it)); s != "" {
				out = append(out, s)
			}
		nextElem:
		}
		return out
	}
	if isJSONObject(raw) {
		return decodeFlexStringSlice(json.RawMessage("["+string(trimJSON(raw))+"]"), false)
	}
	s := strings.TrimSpace(decodeFlexString(raw))
	if s == "" {
		return nil
	}
	if splitComma {
		parts := strings.Split(s, ",")
		out := make([]string, 0, len(parts))
		for _, p := range parts {
			if trimmed := strings.TrimSpace(p); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out
	}
	return []string{s}
}

func decodeFlexIntSlice(raw json.RawMessage) []int {
	if isJSONNullOrEmpty(raw) {
		return nil
	}
	if !isJSONArray(raw) {
		if n, ok := decodeFlexInt(raw); ok {
			return []int{n}
		}
		return nil
	}
	var arr []json.RawMessage
	if json.Unmarshal(raw, &arr) != nil {
		return nil
	}
	out := make([]int, 0, len(arr))
	for _, it := range arr {
		if n, ok := decodeFlexInt(it); ok {
			out = append(out, n)
			continue
		}
		if isJSONObject(it) {
			var obj map[string]json.RawMessage
			if json.Unmarshal(it, &obj) == nil {
				for _, key := range []string{"episode_number", "episode", "id", "number"} {
					if val, ok := obj[key]; ok {
						if n, nok := decodeFlexInt(val); nok {
							out = append(out, n)
							break
						}
					}
				}
			}
		}
	}
	return out
}

func decodeFlexActions(raw json.RawMessage) ([]Action, error) {
	if isJSONNullOrEmpty(raw) {
		return nil, nil
	}
	if isJSONArray(raw) {
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, err
		}
		out := make([]Action, 0, len(items))
		for _, item := range items {
			if !isJSONObject(item) {
				continue
			}
			var act Action
			if err := json.Unmarshal(item, &act); err != nil {
				return nil, err
			}
			out = append(out, act)
		}
		return out, nil
	}
	if isJSONObject(raw) {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, err
		}
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make([]Action, 0, len(keys))
		for _, k := range keys {
			item := obj[k]
			if !isJSONObject(item) {
				continue
			}
			var act Action
			if err := json.Unmarshal(item, &act); err != nil {
				return nil, err
			}
			if act.ID == "" {
				act.ID = k
			}
			out = append(out, act)
		}
		return out, nil
	}
	return nil, nil
}

func decodeFlexFlows(raw json.RawMessage) ([]ActionFlow, error) {
	if isJSONNullOrEmpty(raw) {
		return nil, nil
	}
	if isJSONArray(raw) {
		var items []json.RawMessage
		if err := json.Unmarshal(raw, &items); err != nil {
			return nil, err
		}
		out := make([]ActionFlow, 0, len(items))
		for _, item := range items {
			if !isJSONObject(item) {
				continue
			}
			var fl ActionFlow
			if err := json.Unmarshal(item, &fl); err != nil {
				return nil, err
			}
			out = append(out, fl)
		}
		return out, nil
	}
	if isJSONObject(raw) {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			return nil, err
		}
		keys := make([]string, 0, len(obj))
		for k := range obj {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make([]ActionFlow, 0, len(keys))
		for _, k := range keys {
			item := obj[k]
			if !isJSONObject(item) {
				continue
			}
			var fl ActionFlow
			if err := json.Unmarshal(item, &fl); err != nil {
				return nil, err
			}
			if fl.ID == "" {
				fl.ID = k
			}
			out = append(out, fl)
		}
		return out, nil
	}
	return nil, nil
}

func decodeCompatMediaInfo(raw json.RawMessage) (*domain.MediaInfo, error) {
	if !isJSONObject(raw) {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	m := &domain.MediaInfo{}
	m.Source = decodeFlexString(obj["source"])
	m.Type = domain.MediaType(decodeFlexString(obj["type"]))
	m.Title = decodeFlexString(obj["title"])
	m.EnTitle = decodeFlexString(obj["en_title"])
	m.OriginalTitle = decodeFlexString(obj["original_title"])
	m.OriginalLanguage = decodeFlexString(obj["original_language"])
	m.Year = decodeFlexString(obj["year"])
	m.TMDBID, _ = decodeFlexInt(obj["tmdb_id"])
	if m.TMDBID == 0 {
		m.TMDBID, _ = decodeFlexInt(obj["tmdbid"])
	}
	m.IMDBID = decodeFlexString(obj["imdb_id"])
	if m.IMDBID == "" {
		m.IMDBID = decodeFlexString(obj["imdbid"])
	}
	m.TVDBID = decodeFlexString(obj["tvdb_id"])
	if m.TVDBID == "" {
		m.TVDBID = decodeFlexString(obj["tvdbid"])
	}
	m.DoubanID = decodeFlexString(obj["douban_id"])
	if m.DoubanID == "" {
		m.DoubanID = decodeFlexString(obj["doubanid"])
	}
	m.BangumiID, _ = decodeFlexInt(obj["bangumi_id"])
	if m.BangumiID == 0 {
		m.BangumiID, _ = decodeFlexInt(obj["bangumiid"])
	}
	m.Overview = decodeFlexString(obj["overview"])
	m.PosterPath = decodeFlexString(obj["poster_path"])
	m.BackdropPath = decodeFlexString(obj["backdrop_path"])
	m.VoteAverage, _ = decodeFlexFloat(obj["vote_average"])
	m.VoteCount, _ = decodeFlexInt(obj["vote_count"])
	m.Season = decodeFlexIntPtr(obj["season"])
	m.NumberOfSeasons, _ = decodeFlexInt(obj["number_of_seasons"])
	m.NumberOfEpisodes, _ = decodeFlexInt(obj["number_of_episodes"])
	m.EpisodeGroup = decodeFlexString(obj["episode_group"])
	m.Category = decodeFlexString(obj["category"])
	m.ReleaseDate = decodeFlexString(obj["release_date"])
	m.Runtime, _ = decodeFlexInt(obj["runtime"])
	m.Extra = decodeFlexMap(obj["extra"])
	m.OriginCountry = decodeFlexStringSlice(obj["origin_country"], false)
	m.GenreIDs = decodeFlexIntSlice(obj["genre_ids"])

	// Python MediaInfo.genres 为 List[{"id": 16, "name": "动画"}] 对象数组，此处自动提取名称并补齐 genre_ids
	if rawGenres, ok := obj["genres"]; ok && !isJSONNullOrEmpty(rawGenres) {
		m.Genres = decodeFlexStringSlice(rawGenres, false)
		if isJSONArray(rawGenres) {
			var arr []json.RawMessage
			if json.Unmarshal(rawGenres, &arr) == nil {
				seenID := make(map[int]struct{}, len(m.GenreIDs))
				for _, gid := range m.GenreIDs {
					seenID[gid] = struct{}{}
				}
				for _, item := range arr {
					if !isJSONObject(item) {
						continue
					}
					var gObj map[string]json.RawMessage
					if json.Unmarshal(item, &gObj) == nil {
						if gid, ok := decodeFlexInt(gObj["id"]); ok && gid > 0 {
							if _, dup := seenID[gid]; !dup {
								seenID[gid] = struct{}{}
								m.GenreIDs = append(m.GenreIDs, gid)
							}
						}
					}
				}
			}
		}
	}

	// Python MediaInfo.seasons 兼容 {"1": [1, 2, {"episode_number": 3}]} 或 []
	if rawSeasons, ok := obj["seasons"]; ok && isJSONObject(rawSeasons) {
		var sMap map[string]json.RawMessage
		if json.Unmarshal(rawSeasons, &sMap) == nil && len(sMap) > 0 {
			seasons := make(map[int][]int, len(sMap))
			for sk, sv := range sMap {
				sn, err := strconv.Atoi(strings.TrimSpace(sk))
				if err != nil {
					continue
				}
				seasons[sn] = decodeFlexIntSlice(sv)
			}
			if len(seasons) > 0 {
				m.Seasons = seasons
			}
		}
	}
	return m, nil
}

func decodeCompatMediaInfoList(raw json.RawMessage) []domain.MediaInfo {
	if !isJSONArray(raw) {
		return nil
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil
	}
	out := make([]domain.MediaInfo, 0, len(items))
	for _, it := range items {
		if m, err := decodeCompatMediaInfo(it); err == nil && m != nil {
			out = append(out, *m)
		}
	}
	return out
}

func decodeCompatParsedMedia(raw json.RawMessage) (*domain.ParsedMedia, error) {
	if !isJSONObject(raw) {
		return nil, nil
	}
	// 优先尝试标准快速路径
	var fast domain.ParsedMedia
	if err := json.Unmarshal(raw, &fast); err == nil {
		return &fast, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	p := &domain.ParsedMedia{}
	p.IsFile, _ = decodeFlexBool(obj["isfile"])
	p.OrgString = decodeFlexString(obj["org_string"])
	p.Subtitle = decodeFlexString(obj["subtitle"])
	p.DirChain = decodeFlexStringSlice(obj["dir_chain"], false)
	p.Type = domain.MediaType(decodeFlexString(obj["type"]))
	p.Title = decodeFlexString(obj["title"])
	if p.Title == "" {
		p.Title = decodeFlexString(obj["name"])
	}
	p.CNName = decodeFlexString(obj["cn_name"])
	p.ENName = decodeFlexString(obj["en_name"])
	p.JPName = decodeFlexString(obj["jp_name"])
	p.SubtitleCNName = decodeFlexString(obj["subtitle_cn_name"])
	p.Year = decodeFlexString(obj["year"])
	p.BeginSeason = decodeFlexIntPtr(obj["begin_season"])
	p.EndSeason = decodeFlexIntPtr(obj["end_season"])
	p.TotalSeason, _ = decodeFlexInt(obj["total_season"])
	p.BeginEpisode = decodeFlexIntPtr(obj["begin_episode"])
	p.EndEpisode = decodeFlexIntPtr(obj["end_episode"])
	p.EpisodeList = decodeFlexIntSlice(obj["episode_list"])
	p.TotalEpisode, _ = decodeFlexInt(obj["total_episode"])
	p.SeasonEpisode = decodeFlexString(obj["season_episode"])
	p.Part = decodeFlexString(obj["part"])
	p.Disc = decodeFlexString(obj["disc"])
	p.ResourceType = decodeFlexString(obj["resource_type"])
	p.ResourceEffect = decodeFlexString(obj["resource_effect"])
	p.ResourcePix = decodeFlexString(obj["resource_pix"])
	p.ResourceTeam = decodeFlexString(obj["resource_team"])
	p.ReleaseGroupSource = decodeFlexString(obj["release_group_source"])
	p.VideoEncode = decodeFlexString(obj["video_encode"])
	p.VideoBit = decodeFlexString(obj["video_bit"])
	p.FPS = decodeFlexIntPtr(obj["fps"])
	p.AudioEncode = decodeFlexString(obj["audio_encode"])
	p.AudioChannels = decodeFlexString(obj["audio_channels"])
	p.DynamicRange = decodeFlexString(obj["dynamic_range"])
	p.DVProfile = decodeFlexString(obj["dv_profile"])
	p.WebSource = decodeFlexString(obj["web_source"])
	p.Edition = decodeFlexString(obj["edition"])
	p.OriginalName = decodeFlexString(obj["original_name"])
	p.Customization = decodeFlexString(obj["customization"])
	p.EpisodeGroup = decodeFlexString(obj["episode_group"])
	p.SubtitleTags = decodeFlexStringSlice(obj["subtitle_tags"], false)
	p.AudioTags = decodeFlexStringSlice(obj["audio_tags"], false)
	p.ContentVariant = domain.ContentVariant(decodeFlexString(obj["content_variant"]))
	p.CustomWords = decodeFlexStringSlice(obj["custom_words"], false)
	p.ApplyWords = decodeFlexStringSlice(obj["apply_words"], false)
	p.ExplicitTMDBID = decodeFlexIntPtr(obj["explicit_tmdbid"])
	if p.ExplicitTMDBID == nil {
		p.ExplicitTMDBID = decodeFlexIntPtr(obj["tmdbid"])
	}
	p.ExplicitDoubanID = decodeFlexString(obj["explicit_doubanid"])
	if p.ExplicitDoubanID == "" {
		p.ExplicitDoubanID = decodeFlexString(obj["doubanid"])
	}
	p.ExplicitBangumiID = decodeFlexIntPtr(obj["explicit_bangumiid"])
	if p.ExplicitBangumiID == nil {
		p.ExplicitBangumiID = decodeFlexIntPtr(obj["bangumiid"])
	}
	p.ExplicitAnilistID = decodeFlexIntPtr(obj["explicit_anilistid"])
	if p.ExplicitAnilistID == nil {
		p.ExplicitAnilistID = decodeFlexIntPtr(obj["anilistid"])
	}
	p.ExplicitType = domain.MediaType(decodeFlexString(obj["explicit_type"]))
	p.TitleConfidence, _ = decodeFlexFloat(obj["title_confidence"])
	p.EpisodeConfidence, _ = decodeFlexFloat(obj["episode_confidence"])
	p.OverallConfidence, _ = decodeFlexFloat(obj["overall_confidence"])
	p.Confidence, _ = decodeFlexFloat(obj["confidence"])
	p.SourceEngine = decodeFlexString(obj["source_engine"])
	return p, nil
}

func decodeCompatTorrentInfo(raw json.RawMessage) (*domain.TorrentInfo, error) {
	if !isJSONObject(raw) {
		return nil, nil
	}
	// 优先快速路径（注意 Python size 常为 float 0.0 / 1234.0 会走回退路径）
	var fast domain.TorrentInfo
	if err := json.Unmarshal(raw, &fast); err == nil {
		return &fast, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	ti := &domain.TorrentInfo{}
	ti.SiteID, _ = decodeFlexInt64(obj["site"])
	ti.SiteName = decodeFlexString(obj["site_name"])
	ti.SiteDomain = decodeFlexString(obj["site_domain"])
	ti.SiteUA = decodeFlexString(obj["site_ua"])
	ti.SiteProxy, _ = decodeFlexBool(obj["site_proxy"])
	ti.SitePublic, _ = decodeFlexBool(obj["site_public"])
	ti.SiteDownloader = decodeFlexString(obj["site_downloader"])
	ti.SiteOrder, _ = decodeFlexInt(obj["site_order"])
	ti.Title = decodeFlexString(obj["title"])
	ti.Description = decodeFlexString(obj["description"])
	ti.Enclosure = decodeFlexString(obj["enclosure"])
	ti.PageURL = decodeFlexString(obj["page_url"])
	ti.Size, _ = decodeFlexInt64(obj["size"])
	ti.Seeders, _ = decodeFlexInt(obj["seeders"])
	ti.Peers, _ = decodeFlexInt(obj["peers"])
	ti.Grabs, _ = decodeFlexInt(obj["grabs"])
	ti.PubDate = decodeFlexString(obj["pubdate"])
	ti.DateElapsed = decodeFlexString(obj["date_elapsed"])
	ti.Freeleech = decodeFlexString(obj["volume_factor"])
	ti.FreeDate = decodeFlexString(obj["freedate"])
	ti.UploadVolumeFactor, _ = decodeFlexFloat(obj["uploadvolumefactor"])
	ti.DownloadVolumeFactor, _ = decodeFlexFloat(obj["downloadvolumefactor"])
	ti.HitAndRun, _ = decodeFlexBool(obj["hit_and_run"])
	ti.Labels = decodeFlexStringSlice(obj["labels"], true)
	ti.PriOrder, _ = decodeFlexInt(obj["pri_order"])
	ti.Category = decodeFlexString(obj["category"])
	ti.IMDBID = decodeFlexString(obj["imdbid"])
	ti.InfoHash = decodeFlexString(obj["info_hash"])
	return ti, nil
}

func decodeCompatTorrentContextList(raw json.RawMessage) []TorrentContext {
	if !isJSONArray(raw) {
		return nil
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil
	}
	out := make([]TorrentContext, 0, len(items))
	for _, it := range items {
		if !isJSONObject(it) {
			continue
		}
		var tc TorrentContext
		if err := json.Unmarshal(it, &tc); err == nil {
			out = append(out, tc)
		}
	}
	return out
}

func decodeCompatFileItems(raw json.RawMessage) []FileItem {
	if !isJSONArray(raw) {
		return nil
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil
	}
	out := make([]FileItem, 0, len(items))
	for _, it := range items {
		if !isJSONObject(it) {
			continue
		}
		var obj map[string]json.RawMessage
		if json.Unmarshal(it, &obj) != nil {
			continue
		}
		sz, _ := decodeFlexInt64(obj["size"])
		out = append(out, FileItem{
			Storage:   decodeFlexString(obj["storage"]),
			Type:      decodeFlexString(obj["type"]),
			Path:      decodeFlexString(obj["path"]),
			Name:      decodeFlexString(obj["name"]),
			Basename:  decodeFlexString(obj["basename"]),
			Extension: decodeFlexString(obj["extension"]),
			Size:      sz,
			FileID:    decodeFlexString(obj["fileid"]),
			PickCode:  decodeFlexString(obj["pickcode"]),
		})
	}
	return out
}

func decodeCompatDownloadTasks(raw json.RawMessage) []DownloadTask {
	if !isJSONArray(raw) {
		return nil
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil
	}
	out := make([]DownloadTask, 0, len(items))
	for _, it := range items {
		if !isJSONObject(it) {
			continue
		}
		var obj map[string]json.RawMessage
		if json.Unmarshal(it, &obj) != nil {
			continue
		}
		comp, _ := decodeFlexBool(obj["completed"])
		prog, _ := decodeFlexFloat(obj["progress"])
		out = append(out, DownloadTask{
			DownloadID: decodeFlexString(obj["download_id"]),
			Downloader: decodeFlexString(obj["downloader"]),
			Path:       decodeFlexString(obj["path"]),
			Title:      decodeFlexString(obj["title"]),
			Completed:  comp,
			Progress:   prog,
		})
	}
	return out
}

func decodeCompatSiteItems(raw json.RawMessage) []SiteItem {
	if !isJSONArray(raw) {
		return nil
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil
	}
	out := make([]SiteItem, 0, len(items))
	for _, it := range items {
		if !isJSONObject(it) {
			continue
		}
		var obj map[string]json.RawMessage
		if json.Unmarshal(it, &obj) != nil {
			continue
		}
		id, _ := decodeFlexInt64(obj["id"])
		active, _ := decodeFlexBool(obj["is_active"])
		out = append(out, SiteItem{
			ID:       id,
			Name:     decodeFlexString(obj["name"]),
			Domain:   decodeFlexString(obj["domain"]),
			IsActive: active,
		})
	}
	return out
}

func decodeCompatSubscribeItems(raw json.RawMessage) []SubscribeItem {
	if !isJSONArray(raw) {
		return nil
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil
	}
	out := make([]SubscribeItem, 0, len(items))
	for _, it := range items {
		if !isJSONObject(it) {
			continue
		}
		var obj map[string]json.RawMessage
		if json.Unmarshal(it, &obj) != nil {
			continue
		}
		id, _ := decodeFlexInt64(obj["id"])
		tmdbID, _ := decodeFlexInt(obj["tmdbid"])
		if tmdbID == 0 {
			tmdbID, _ = decodeFlexInt(obj["tmdb_id"])
		}
		out = append(out, SubscribeItem{
			ID:     id,
			Name:   decodeFlexString(obj["name"]),
			Year:   decodeFlexString(obj["year"]),
			Type:   domain.MediaType(decodeFlexString(obj["type"])),
			Season: decodeFlexIntPtr(obj["season"]),
			TMDBID: tmdbID,
			State:  decodeFlexString(obj["state"]),
		})
	}
	return out
}

func decodeCompatExecuteHistory(raw json.RawMessage) []ActionExecution {
	if !isJSONArray(raw) {
		return nil
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil
	}
	out := make([]ActionExecution, 0, len(items))
	for _, it := range items {
		if !isJSONObject(it) {
			continue
		}
		var obj map[string]json.RawMessage
		if json.Unmarshal(it, &obj) != nil {
			continue
		}
		res, _ := decodeFlexBool(obj["result"])
		out = append(out, ActionExecution{
			Action:  decodeFlexString(obj["action"]),
			Result:  res,
			Message: decodeFlexString(obj["message"]),
		})
	}
	return out
}

func decodeCompatAny(raw json.RawMessage) any {
	if isJSONNullOrEmpty(raw) {
		return nil
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return fmt.Sprint(string(raw))
	}
	return v
}

func convertMediaSliceCompat(val any) ([]domain.MediaInfo, bool) {
	if typed, ok := val.([]domain.MediaInfo); ok {
		return typed, true
	}
	b, err := json.Marshal(val)
	if err != nil {
		return nil, false
	}
	if list := decodeCompatMediaInfoList(b); list != nil {
		return list, true
	}
	return nil, false
}

func convertTorrentSliceCompat(val any) ([]TorrentContext, bool) {
	if typed, ok := val.([]TorrentContext); ok {
		return typed, true
	}
	b, err := json.Marshal(val)
	if err != nil {
		return nil, false
	}
	if list := decodeCompatTorrentContextList(b); list != nil {
		return list, true
	}
	return nil, false
}
