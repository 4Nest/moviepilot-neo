// Package metadata 提供 MoviePilot-Neo-Go L2 多源并发元数据刮削与多榜单发现聚合能力，
// 涵盖 TMDB (v3/v4)、TVDB v4、豆瓣双通道、Bangumi v0 与 AniList GraphQL。
package metadata

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

const (
	SourceTMDB    = "tmdb"
	SourceTVDB    = "tvdb"
	SourceDouban  = "douban"
	SourceBangumi = "bangumi"
	SourceAniList = "anilist"
)

var (
	reFourDigitYear = regexp.MustCompile(`\b(19\d{2}|20\d{2}|21\d{2})\b`)
	reDigitsOnly    = regexp.MustCompile(`^\d+$`)
)

// EpisodeAirInfo 表示单集播出日历元数据（供订阅追更与日历视图共用）。
type EpisodeAirInfo struct {
	Season        int     `json:"season"`
	Episode       int     `json:"episode"`
	AbsoluteIndex int     `json:"absolute_index,omitempty"`
	Name          string  `json:"name,omitempty"`
	OriginalName  string  `json:"original_name,omitempty"`
	Overview      string  `json:"overview,omitempty"`
	AirDate       string  `json:"air_date,omitempty"` // YYYY-MM-DD
	Runtime       int     `json:"runtime,omitempty"`
	StillPath     string  `json:"still_path,omitempty"`
	VoteAverage   float64 `json:"vote_average,omitempty"`
	Source        string  `json:"source,omitempty"`
}

// SeasonAirCalendar 表示单季完整的分集播出日历。
type SeasonAirCalendar struct {
	Season       int              `json:"season"`
	Name         string           `json:"name,omitempty"`
	Overview     string           `json:"overview,omitempty"`
	AirDate      string           `json:"air_date,omitempty"`
	PosterPath   string           `json:"poster_path,omitempty"`
	EpisodeCount int              `json:"episode_count"`
	Episodes     []EpisodeAirInfo `json:"episodes,omitempty"`
}

// DiscoverItem 表示多源榜单（/discover 与 /recommend）返回的统一发现条目。
type DiscoverItem struct {
	Source        string           `json:"source"`
	Category      string           `json:"-"` // 内部榜单标识（如 discover/movie_hot/trending），严禁作为中文影视分类直接透出到前端卡片
	Type          domain.MediaType `json:"type"`
	Title         string           `json:"title"`
	OriginalTitle string           `json:"original_title,omitempty"`
	EnTitle       string           `json:"en_title,omitempty"`
	AltTitles     []string         `json:"alt_titles,omitempty"`
	Year          string           `json:"year,omitempty"`
	TMDBID        int              `json:"tmdb_id,omitempty"`
	IMDBID        string           `json:"imdb_id,omitempty"`
	TVDBID        string           `json:"tvdb_id,omitempty"`
	DoubanID      string           `json:"douban_id,omitempty"`
	BangumiID     int              `json:"bangumi_id,omitempty"`
	AniListID     int              `json:"anilist_id,omitempty"`
	PosterPath    string           `json:"poster_path,omitempty"`
	BackdropPath  string           `json:"backdrop_path,omitempty"`
	Overview      string           `json:"overview,omitempty"`
	VoteAverage   float64          `json:"vote_average,omitempty"`
	VoteCount     int              `json:"vote_count,omitempty"`
	ReleaseDate   string           `json:"release_date,omitempty"`
	GenreIDs      []int            `json:"genre_ids,omitempty"`
	Genres        []string         `json:"genres,omitempty"`
	Rank          int              `json:"rank,omitempty"`
	Extra         map[string]any   `json:"extra,omitempty"`
}

// ToMediaInfo 将发现条目转换为标准 domain.MediaInfo。
func (d DiscoverItem) ToMediaInfo() domain.MediaInfo {
	extra := make(map[string]any, len(d.Extra)+2)
	for k, v := range d.Extra {
		extra[k] = v
	}
	if d.AniListID > 0 {
		extra["anilist_id"] = d.AniListID
	}
	if d.Category != "" {
		extra["discover_category"] = d.Category
	}
	return domain.MediaInfo{
		Source:        d.Source,
		Type:          d.Type,
		Title:         d.Title,
		EnTitle:       d.EnTitle,
		OriginalTitle: d.OriginalTitle,
		Year:          d.Year,
		TMDBID:        d.TMDBID,
		IMDBID:        d.IMDBID,
		TVDBID:        d.TVDBID,
		DoubanID:      d.DoubanID,
		BangumiID:     d.BangumiID,
		Overview:      d.Overview,
		PosterPath:    d.PosterPath,
		BackdropPath:  d.BackdropPath,
		VoteAverage:   d.VoteAverage,
		VoteCount:     d.VoteCount,
		Genres:        append([]string(nil), d.Genres...),
		GenreIDs:      append([]int(nil), d.GenreIDs...),
		ReleaseDate:   d.ReleaseDate,
		Extra:         extra,
	}
}

// DiscoverRequest 定义统一发现/推荐聚合接口的查询参数。
type DiscoverRequest struct {
	Sources      []string         `json:"sources,omitempty"`  // tmdb | douban | bangumi | anilist
	Category     string           `json:"category,omitempty"` // discover | popular | top_rated | trending | showing | latest | season | calendar
	MediaType    domain.MediaType `json:"media_type,omitempty"`
	Page         int              `json:"page,omitempty"`
	Limit        int              `json:"limit,omitempty"`
	Year         int              `json:"year,omitempty"`
	DateGte      string           `json:"date_gte,omitempty"`
	DateLte      string           `json:"date_lte,omitempty"`
	VoteAvgGte   string           `json:"vote_average_gte,omitempty"`
	VoteCountGte string           `json:"vote_count_gte,omitempty"`
	Genre        string           `json:"genre,omitempty"`
	Networks     string           `json:"networks,omitempty"`
	Tags         string           `json:"tags,omitempty"`
	SortBy       string           `json:"sort_by,omitempty"`
	Language     string           `json:"language,omitempty"`
	AnimeSeason  string           `json:"anime_season,omitempty"` // WINTER | SPRING | SUMMER | FALL
}

// ScrapeQuery 表示多源并发刮削聚合的查询输入。
type ScrapeQuery struct {
	Title           string           `json:"title,omitempty"`
	CNName          string           `json:"cn_name,omitempty"`
	ENName          string           `json:"en_name,omitempty"`
	SubtitleCNName  string           `json:"subtitle_cn_name,omitempty"`
	OriginalTitle   string           `json:"original_title,omitempty"`
	Year            string           `json:"year,omitempty"`
	MediaType       domain.MediaType `json:"media_type,omitempty"`
	Season          int              `json:"season,omitempty"`
	Episode         int              `json:"episode,omitempty"`
	TMDBID          int              `json:"tmdb_id,omitempty"`
	IMDBID          string           `json:"imdb_id,omitempty"`
	TVDBID          string           `json:"tvdb_id,omitempty"`
	DoubanID        string           `json:"douban_id,omitempty"`
	BangumiID       int              `json:"bangumi_id,omitempty"`
	AniListID       int              `json:"anilist_id,omitempty"`
	EpisodeGroup    string           `json:"episode_group,omitempty"`
	Language        string           `json:"language,omitempty"`
	IncludeCalendar bool             `json:"include_calendar,omitempty"`
	RecognizeMode   bool             `json:"recognize_mode,omitempty"` // 识别模式：优先主源 TMDB 精准消歧并开启缓存，避免盲目三源并发拼盘
	Lightweight     bool             `json:"lightweight,omitempty"`    // 轻量模式：剥离演职员/推荐/图集大对象，仅返回核心识别与分类字段
	ForceRefresh    bool             `json:"force_refresh,omitempty"`  // 强制刷新旁路：跳过本地识别/详情缓存并回写最新结果
}

// ScrapeResult 表示多源并发刮削与日历聚合的完整输出。
type ScrapeResult struct {
	Media       *domain.MediaInfo   `json:"media"`
	Calendar    []EpisodeAirInfo    `json:"calendar,omitempty"`
	Seasons     []SeasonAirCalendar `json:"seasons,omitempty"`
	SourcesUsed []string            `json:"sources_used,omitempty"`
	Errors      map[string]string   `json:"errors,omitempty"`
}

func extractYearStr(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) >= 4 {
		prefix := s[:4]
		if y, err := strconv.Atoi(prefix); err == nil && y >= 1900 && y <= 2199 {
			return prefix
		}
	}
	if m := reFourDigitYear.FindStringSubmatch(s); len(m) >= 2 {
		return m[1]
	}
	return ""
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func containsCJK(s string) bool {
	for _, r := range s {
		if r >= 0x4e00 && r <= 0x9fff {
			return true
		}
	}
	return false
}

func containsJapaneseKana(s string) bool {
	for _, r := range s {
		if (r >= 0x3040 && r <= 0x309f) || (r >= 0x30a0 && r <= 0x30ff) || (r >= 0x31f0 && r <= 0x31ff) {
			return true
		}
	}
	return false
}

func containsHangul(s string) bool {
	for _, r := range s {
		if (r >= 0xac00 && r <= 0xd7af) || (r >= 0x1100 && r <= 0x11ff) {
			return true
		}
	}
	return false
}

// isLatinTitle 判断片名是否为拉丁语系标题（含英语/罗马音/欧语重音字母及装饰标点如 `【OSHI NO KO】`、`Pokémon`、`Fiancée`、`KERORO☆`），
// 严格排除含汉字、假名或谚文的东亚标题，修复 isASCII 误丢非纯 ASCII 英文译名与跳过 en-US 检索的问题。
func isLatinTitle(s string) bool {
	if s == "" {
		return false
	}
	hasLatin := false
	for _, r := range s {
		if (r >= 0x4e00 && r <= 0x9fff) ||
			(r >= 0x3040 && r <= 0x30ff) ||
			(r >= 0xac00 && r <= 0xd7af) ||
			(r >= 0x0400 && r <= 0x04ff) {
			return false
		}
		if unicode.Is(unicode.Latin, r) {
			hasLatin = true
		}
	}
	return hasLatin
}

// foldLatinRune 将常见带重音/变音符号的拉丁字母折合为基本 ASCII 字母（用于片名归一化对齐，如 `Pokémon` == `Pokemon`、`Fiancée` == `Fiancee`）。
func foldLatinRune(r rune) rune {
	switch r {
	case 'á', 'à', 'â', 'ä', 'ã', 'å', 'ā', 'ă', 'ą':
		return 'a'
	case 'é', 'è', 'ê', 'ë', 'ē', 'ĕ', 'ė', 'ę', 'ě':
		return 'e'
	case 'í', 'ì', 'î', 'ï', 'ĩ', 'ī', 'ĭ', 'į':
		return 'i'
	case 'ó', 'ò', 'ô', 'ö', 'õ', 'ø', 'ō', 'ŏ', 'ő':
		return 'o'
	case 'ú', 'ù', 'û', 'ü', 'ũ', 'ū', 'ŭ', 'ů', 'ű', 'ų':
		return 'u'
	case 'ñ', 'ń', 'ņ', 'ň':
		return 'n'
	case 'ç', 'ć', 'ĉ', 'ċ', 'č':
		return 'c'
	case 'ý', 'ÿ', 'ŷ':
		return 'y'
	case 'ś', 'ŝ', 'ş', 'š':
		return 's'
	case 'ź', 'ż', 'ž':
		return 'z'
	case 'ř', 'ŕ', 'ŗ':
		return 'r'
	case 'ł', 'ĺ', 'ļ', 'ľ':
		return 'l'
	case 'đ', 'ď':
		return 'd'
	case 'ť', 'ţ':
		return 't'
	case 'ğ', 'ĝ', 'ġ', 'ģ':
		return 'g'
	default:
		return r
	}
}

func isASCII(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] > 127 {
			return false
		}
	}
	return true
}

func dedupeStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		clean := strings.TrimSpace(item)
		if clean == "" {
			continue
		}
		key := strings.ToLower(clean)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, clean)
	}
	return out
}

func anyToStr(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case json.Number:
		return x.String()
	case bool:
		return strconv.FormatBool(x)
	default:
		return fmt.Sprint(x)
	}
}

func anyToStrSlice(v any) []string {
	switch x := v.(type) {
	case []string:
		return dedupeStrings(x)
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			if s := strings.TrimSpace(anyToStr(item)); s != "" {
				out = append(out, s)
			}
		}
		return dedupeStrings(out)
	case string:
		if s := strings.TrimSpace(x); s != "" {
			return []string{s}
		}
	}
	return nil
}

func anyToInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case json.Number:
		n, _ := x.Int64()
		return int(n)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(x))
		return n
	default:
		return 0
	}
}
