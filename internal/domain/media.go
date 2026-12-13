// Package domain 定义 MoviePilot-Neo-Go L0 领域契约、核心数据结构与跨层窄接口。
// 本包严禁依赖任何数据库驱动、网络客户端或 L1~L4 包。
package domain

import "time"

// MediaType 定义与存量 user.db / PostgreSQL 100% 兼容的中文媒体类型枚举。
type MediaType string

const (
	MediaTypeMovie      MediaType = "电影"
	MediaTypeTV         MediaType = "电视剧"
	MediaTypeCollection MediaType = "系列"
	MediaTypeUnknown    MediaType = "未知"
)

// NormalizeMediaType 将各种英文/中文媒体类型别名归一化为标准存量中文枚举。
func NormalizeMediaType(raw string) MediaType {
	switch raw {
	case "电影", "movie", "Movie", "MOVIE", "films", "film":
		return MediaTypeMovie
	case "电视剧", "tv", "TV", "series", "Series", "anime", "动漫":
		return MediaTypeTV
	case "系列", "合集", "collection", "Collection", "COLLECTION":
		return MediaTypeCollection
	default:
		return MediaTypeUnknown
	}
}

// DialectType 标识 NeoLex v2 Stage 2 路由命中的命名方言类型。
type DialectType string

const (
	DialectUnknown  DialectType = "unknown"
	DialectScene    DialectType = "scene"    // Dialect A: 0day / Scene / P2P 点分隔
	DialectAnime    DialectType = "anime"    // Dialect B: Fansub / Anime 方括号树
	DialectDomestic DialectType = "domestic" // Dialect C: 国剧 / 国综 / 国漫
	DialectArchive  DialectType = "archive"  // Dialect D: 归档路径 / BDMV 原盘
)

// TokenKind 标识词法扫描器（Stage 1）识别出的无损 Token 类别。
type TokenKind string

const (
	TokenText        TokenKind = "text"
	TokenBracket     TokenKind = "bracket"
	TokenYear        TokenKind = "year"
	TokenSeason      TokenKind = "season"
	TokenEpisode     TokenKind = "episode"
	TokenResolution  TokenKind = "resolution"
	TokenSource      TokenKind = "source"
	TokenVideoCodec  TokenKind = "video_codec"
	TokenAudioCodec  TokenKind = "audio_codec"
	TokenDynamic     TokenKind = "dynamic_range"
	TokenWebSource   TokenKind = "web_source"
	TokenGroup       TokenKind = "release_group"
	TokenVariant     TokenKind = "content_variant"
	TokenSubtitleTag TokenKind = "subtitle_tag"
	TokenAudioTag    TokenKind = "audio_tag"
	TokenNegation    TokenKind = "negation"
	TokenDescription TokenKind = "description"
	TokenPart        TokenKind = "part"
	TokenAnchor      TokenKind = "explicit_anchor"
)

// DialectToken 表示 NeoLex v2 无损词法扫描输出的单个 Token（基于 rune 偏移，不破坏原串）。
type DialectToken struct {
	StartRune  int       `json:"start_rune"`
	EndRune    int       `json:"end_rune"`
	Raw        string    `json:"raw"`
	Normalized string    `json:"normalized,omitempty"`
	Kind       TokenKind `json:"kind"`
	Consumed   bool      `json:"consumed,omitempty"`
	Confidence float64   `json:"confidence,omitempty"`
	Source     string    `json:"source,omitempty"` // title | subtitle | dir | tag
}

// RuneSpanMap 记录 Stage 0 非破坏性词表 Overlay 的原串到改写串码点映射关系。
type RuneSpanMap struct {
	OrigStart int    `json:"orig_start"`
	OrigEnd   int    `json:"orig_end"`
	NewStart  int    `json:"new_start"`
	NewEnd    int    `json:"new_end"`
	RuleID    string `json:"rule_id,omitempty"`
}

// NegatedFeatures 表示 Stage 3 否定作用域隔离出的明确「不含/非/无」特征集合。
// 供 L1/L3 过滤引擎直接防误伤（例如副标题写“不含国语/非DIY/无杜比视界”）。
type NegatedFeatures struct {
	NoMandarin   bool     `json:"no_mandarin,omitempty"`
	NoCantonese  bool     `json:"no_cantonese,omitempty"`
	NoChineseSub bool     `json:"no_chinese_sub,omitempty"`
	NoEffectSub  bool     `json:"no_effect_sub,omitempty"`
	NoDIY        bool     `json:"no_diy,omitempty"`
	NoDV         bool     `json:"no_dv,omitempty"`
	NoHDR        bool     `json:"no_hdr,omitempty"`
	NoAtmos      bool     `json:"no_atmos,omitempty"`
	NoRemux      bool     `json:"no_remux,omitempty"`
	RawTerms     []string `json:"raw_terms,omitempty"`
}

// HasAny 返回是否存在任意否定特征。
func (n NegatedFeatures) HasAny() bool {
	return n.NoMandarin || n.NoCantonese || n.NoChineseSub || n.NoEffectSub ||
		n.NoDIY || n.NoDV || n.NoHDR || n.NoAtmos || n.NoRemux || len(n.RawTerms) > 0
}

// AmbiguityFlag 标识 Stage 4 证据仲裁器检出的低置信/歧义标记，用于决定是否触发外置 TSLM 兜底。
type AmbiguityFlag string

const (
	FlagTitleNumericOnly     AmbiguityFlag = "title_numeric_only"
	FlagYearConflict         AmbiguityFlag = "year_conflict"
	FlagMultiSlashTitle      AmbiguityFlag = "multi_slash_title"
	FlagZeroEpisodeSuspected AmbiguityFlag = "zero_episode_suspected"
	FlagLowConfidence        AmbiguityFlag = "low_confidence"
	FlagSeasonEpisodeUnclear AmbiguityFlag = "season_episode_unclear"
)

// ContentVariant 表示内容变体类型（区分正片与加更/纯享/先导/花絮/OVA 等衍生内容）。
type ContentVariant string

const (
	VariantMain      ContentVariant = ""          // 正片（默认）
	VariantPlus      ContentVariant = "Plus"      // 加更
	VariantPure      ContentVariant = "Pure"      // 纯享
	VariantPreview   ContentVariant = "Preview"   // 抢先/预告
	VariantSpecial   ContentVariant = "Special"   // 特辑/SP
	VariantPilot     ContentVariant = "Pilot"     // 先导/E00
	VariantExtra     ContentVariant = "Extra"     // 花絮
	VariantEgg       ContentVariant = "Egg"       // 彩蛋
	VariantSideStory ContentVariant = "SideStory" // 番外
	VariantOVA       ContentVariant = "OVA"
	VariantOAD       ContentVariant = "OAD"
	VariantSP        ContentVariant = "SP"
	VariantNCOP      ContentVariant = "NCOP"
	VariantNCED      ContentVariant = "NCED"
)

// ParsedMedia 是 NeoLex v2 / TSLM 统一输出的识别结果模型（100% 兼容既有 MetaInfo 语义）。
type ParsedMedia struct {
	IsFile    bool     `json:"isfile"`
	OrgString string   `json:"org_string"`
	Subtitle  string   `json:"subtitle,omitempty"`
	DirChain  []string `json:"dir_chain,omitempty"`

	Type           MediaType `json:"type"`
	Title          string    `json:"title"`
	CNName         string    `json:"cn_name,omitempty"`
	ENName         string    `json:"en_name,omitempty"`
	JPName         string    `json:"jp_name,omitempty"`
	SubtitleCNName string    `json:"subtitle_cn_name,omitempty"`
	Year           string    `json:"year,omitempty"`

	BeginSeason   *int   `json:"begin_season,omitempty"`
	EndSeason     *int   `json:"end_season,omitempty"`
	TotalSeason   int    `json:"total_season,omitempty"`
	BeginEpisode  *int   `json:"begin_episode,omitempty"`
	EndEpisode    *int   `json:"end_episode,omitempty"`
	EpisodeList   []int  `json:"episode_list,omitempty"`
	TotalEpisode  int    `json:"total_episode,omitempty"`
	SeasonEpisode string `json:"season_episode,omitempty"`
	Part          string `json:"part,omitempty"`
	Disc          string `json:"disc,omitempty"`

	ResourceType       string   `json:"resource_type,omitempty"`        // BluRay / WEB-DL / REMUX / HDTV 等
	ResourceEffect     string   `json:"resource_effect,omitempty"`      // DV / HDR10+ / HDR10 / HLG / 3D 等
	ResourcePix        string   `json:"resource_pix,omitempty"`         // 2160p / 1080p / 720p 等
	ResourceTeam       string   `json:"resource_team,omitempty"`        // 归并官组名
	ReleaseGroupSource string   `json:"release_group_source,omitempty"` // 完整保留 压制者@官组 或 A&B 原始串
	VideoEncode        string         `json:"video_encode,omitempty"`         // H.265 / H.264 / AV1 / VC-1
	VideoBit           string         `json:"video_bit,omitempty"`            // 10bit / 8bit 等色深
	FPS                *int           `json:"fps,omitempty"`                  // 帧率（如 60 / 120）
	AudioEncode        string         `json:"audio_encode,omitempty"`         // TrueHD / DTS-HD MA / EAC3 / AAC / FLAC
	AudioChannels      string         `json:"audio_channels,omitempty"`       // 7.1 / 5.1 / 2.0
	DynamicRange       string         `json:"dynamic_range,omitempty"`        // SDR / HDR10 / HDR10+ / HLG / DoVi
	DVProfile          string         `json:"dv_profile,omitempty"`           // DVP5 / DVP7 / DVP8 / DOLBY
	WebSource          string         `json:"web_source,omitempty"`           // NF / AMZN / DSNP / ATVP / Baha 等
	Edition            string         `json:"edition,omitempty"`              // HYBRID / REPACK / PROPER / DIY / Director's Cut
	OriginalName       string         `json:"original_name,omitempty"`        // 原始未清洗片名
	Customization      string         `json:"customization,omitempty"`        // 自定义占位符内容
	EpisodeGroup       string         `json:"episode_group,omitempty"`        // 显式或推导剧集组
	SubtitleTags       []string       `json:"subtitle_tags,omitempty"`        // 中字 / 特效字幕 / 简繁 等
	AudioTags          []string       `json:"audio_tags,omitempty"`           // 国语 / 粤语 / Atmos 等
	ContentVariant     ContentVariant `json:"content_variant,omitempty"`

	CustomWords       []string  `json:"custom_words,omitempty"`
	ApplyWords        []string  `json:"apply_words,omitempty"`
	ExplicitTMDBID    *int      `json:"explicit_tmdbid,omitempty"`
	ExplicitDoubanID  string    `json:"explicit_doubanid,omitempty"`
	ExplicitBangumiID *int      `json:"explicit_bangumiid,omitempty"`
	ExplicitAnilistID *int      `json:"explicit_anilistid,omitempty"`
	ExplicitType      MediaType `json:"explicit_type,omitempty"`

	// NeoLex v2 词法溯源与置信度元数据
	Dialect           DialectType     `json:"dialect,omitempty"`
	Tokens            []DialectToken  `json:"tokens,omitempty"`
	SpanMaps          []RuneSpanMap   `json:"span_maps,omitempty"`
	Negated           NegatedFeatures `json:"negated,omitempty"`
	NegatedFeatures   []string        `json:"negated_features,omitempty"`
	TitleConfidence   float64         `json:"title_confidence,omitempty"`
	EpisodeConfidence float64         `json:"episode_confidence,omitempty"`
	OverallConfidence float64         `json:"overall_confidence,omitempty"`
	Confidence        float64         `json:"confidence,omitempty"`
	AmbiguityFlags    []AmbiguityFlag `json:"ambiguity_flags,omitempty"`
	SourceEngine      string          `json:"source_engine,omitempty"` // neolex_v2 | tslm_v1 | tslm_v2 | hybrid
}

// EffectiveEpisodeCount 计算用于单集等效体积（GB/集）的有效集数（至少返回 1）。
func (p ParsedMedia) EffectiveEpisodeCount() int {
	if len(p.EpisodeList) > 0 {
		return len(p.EpisodeList)
	}
	if p.BeginEpisode != nil && p.EndEpisode != nil && *p.EndEpisode >= *p.BeginEpisode {
		return *p.EndEpisode - *p.BeginEpisode + 1
	}
	if p.TotalEpisode > 0 {
		return p.TotalEpisode
	}
	return 1
}

// MediaInfo 表示经 TMDB / 豆瓣 / Bangumi / TVDB 识别刮削后的标准影视条目。
type MediaInfo struct {
	Source           string         `json:"source,omitempty"`
	Type             MediaType      `json:"type"`
	Title            string         `json:"title"`
	EnTitle          string         `json:"en_title,omitempty"`
	OriginalTitle    string         `json:"original_title,omitempty"`
	OriginalLanguage string         `json:"original_language,omitempty"`
	Year             string         `json:"year,omitempty"`
	TMDBID           int            `json:"tmdb_id,omitempty"`
	IMDBID           string         `json:"imdb_id,omitempty"`
	TVDBID           string         `json:"tvdb_id,omitempty"` // 与存量 mediaserveritem.tvdbid VARCHAR 保持一致
	DoubanID         string         `json:"douban_id,omitempty"`
	BangumiID        int            `json:"bangumi_id,omitempty"`
	Overview         string         `json:"overview,omitempty"`
	PosterPath       string         `json:"poster_path,omitempty"`
	BackdropPath     string         `json:"backdrop_path,omitempty"`
	VoteAverage      float64        `json:"vote_average,omitempty"`
	VoteCount        int            `json:"vote_count,omitempty"`
	Season           *int           `json:"season,omitempty"`
	NumberOfSeasons  int            `json:"number_of_seasons,omitempty"`
	NumberOfEpisodes int            `json:"number_of_episodes,omitempty"`
	Seasons          map[int][]int  `json:"seasons,omitempty"`
	EpisodeGroup     string         `json:"episode_group,omitempty"`
	Category         string         `json:"category,omitempty"`
	Genres           []string       `json:"genres,omitempty"`
	GenreIDs         []int          `json:"genre_ids,omitempty"`
	OriginCountry    []string       `json:"origin_country,omitempty"`
	ReleaseDate      string         `json:"release_date,omitempty"`
	Runtime          int            `json:"runtime,omitempty"`
	Extra            map[string]any `json:"extra,omitempty"`
}

// TorrentInfo 表示来自 PT/BT 站点索引器或 RSS 的标准化种子记录。
type TorrentInfo struct {
	SiteID               int64    `json:"site,omitempty"`
	SiteName             string   `json:"site_name,omitempty"`
	SiteDomain           string   `json:"site_domain,omitempty"`
	SiteCookie           string   `json:"-"` // 严禁序列化输出
	SiteUA               string   `json:"site_ua,omitempty"`
	SiteProxy            bool     `json:"site_proxy,omitempty"`
	SitePublic           bool     `json:"site_public,omitempty"`
	SiteDownloader       string   `json:"site_downloader,omitempty"`
	SiteOrder            int      `json:"site_order,omitempty"`
	Title                string   `json:"title"`
	Description          string   `json:"description,omitempty"`
	Enclosure            string   `json:"enclosure,omitempty"`
	PageURL              string   `json:"page_url,omitempty"`
	Size                 int64    `json:"size,omitempty"`
	Seeders              int      `json:"seeders,omitempty"`
	Peers                int      `json:"peers,omitempty"`
	Grabs                int      `json:"grabs,omitempty"`
	PubDate              string   `json:"pubdate,omitempty"`
	DateElapsed          string   `json:"date_elapsed,omitempty"`
	Freeleech            string   `json:"volume_factor,omitempty"`
	FreeDate             string   `json:"freedate,omitempty"`
	FreeDateDiff         string   `json:"freedate_diff,omitempty"`
	UploadVolumeFactor   float64  `json:"uploadvolumefactor"`
	DownloadVolumeFactor float64  `json:"downloadvolumefactor"`
	HitAndRun            bool     `json:"hit_and_run,omitempty"`
	Labels               []string `json:"labels,omitempty"`
	PriOrder             int      `json:"pri_order,omitempty"`
	Category             string   `json:"category,omitempty"`
	IMDBID               string   `json:"imdbid,omitempty"`
	InfoHash             string   `json:"info_hash,omitempty"`
}

// MediaStream 表示精简后的单条音/视频/字幕流元数据（兼容 Emby MediaStreams 字段，压缩存于 strm_mediainfo_cache）。
type MediaStream struct {
	Index          int    `json:"Index"`
	Type           string `json:"Type"` // Video | Audio | Subtitle
	Codec          string `json:"Codec,omitempty"`
	CodecTag       string `json:"CodecTag,omitempty"`
	Language       string `json:"Language,omitempty"`
	Title          string `json:"Title,omitempty"`
	DisplayTitle   string `json:"DisplayTitle,omitempty"`
	Width          int    `json:"Width,omitempty"`
	Height         int    `json:"Height,omitempty"`
	BitRate        int64  `json:"BitRate,omitempty"`
	BitDepth       int    `json:"BitDepth,omitempty"`
	Profile        string `json:"Profile,omitempty"`
	Level          int    `json:"Level,omitempty"`
	VideoRange     string `json:"VideoRange,omitempty"`
	VideoRangeType string `json:"VideoRangeType,omitempty"`
	DVProfile      int    `json:"DvProfile,omitempty"`
	DVLevel        int    `json:"DvLevel,omitempty"`
	Channels       int    `json:"Channels,omitempty"`
	ChannelLayout  string `json:"ChannelLayout,omitempty"`
	SampleRate     int    `json:"SampleRate,omitempty"`
	IsDefault      bool   `json:"IsDefault,omitempty"`
	IsForced       bool   `json:"IsForced,omitempty"`
	IsExternal     bool   `json:"IsExternal,omitempty"`
	DeliveryMethod string `json:"DeliveryMethod,omitempty"`
	Path           string `json:"Path,omitempty"`
}

// StrmMediaInfo 表示 strm_mediainfo_cache 的完整解码视图。
type StrmMediaInfo struct {
	ID           int64         `json:"id,omitempty"`
	StorageSlug  string        `json:"storage_slug"`
	MediaKey     string        `json:"media_key"`
	MediaRelPath string        `json:"media_rel_path,omitempty"`
	PickCode     string        `json:"pick_code,omitempty"`
	FileSize     int64         `json:"file_size"`
	Container    string        `json:"container,omitempty"`
	RuntimeTicks int64         `json:"runtime_ticks,omitempty"`
	VideoRange   string        `json:"video_range,omitempty"` // SDR | HDR10 | HDR10+ | HLG | DoVi
	DVProfile    string        `json:"dv_profile,omitempty"`
	Streams      []MediaStream `json:"streams,omitempty"`
	ProbedSource string        `json:"probed_source,omitempty"` // local_ingest | cloud_head | emby_sync
	ProbeStatus  string        `json:"probe_status,omitempty"`  // ready | pending | failed
	LastError    string        `json:"last_error,omitempty"`
	UpdatedAt    time.Time     `json:"updated_at,omitempty"`
}
