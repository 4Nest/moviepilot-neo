package chain

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/downloader"
	"github.com/4Nest/moviepilot-neo-go/internal/indexer"
	"github.com/4Nest/moviepilot-neo-go/internal/keylock"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
)

const (
	SubscribeStateNew     = "N" // 新建
	SubscribeStateRunning = "R" // 订阅中
	SubscribeStatePending = "P" // 待定
	SubscribeStatePaused  = "S" // 暂停
	SubscribeStateHold    = "H" // 完结转洗版待机（Hold for Best Version）

	MaxDecisionRounds             = 20
	MaxDecisionCandidatesPerRound = 80
	DefaultStalledThreshold       = 6 * time.Hour
	DefaultLeaseTTL               = 48 * time.Hour
	DefaultFailureCooldown        = 7 * 24 * time.Hour

	DefaultBroadcastCalendarDays  = 7
	DefaultNewSubscribeCooldown   = 60 * time.Second // 新建订阅编辑冷静期（60s），避免刚点添加还未调整规则即被首搜
	DefaultScheduleSearchMinDelay = 15 * time.Second // 定时补搜多订阅间最小随机节流间隔
	DefaultScheduleSearchMaxDelay = 45 * time.Second // 定时补搜多订阅间最大随机节流间隔
	MaxAutoExpandEpisodes         = 50               // RSS 临时加更单次自动扩展集数安全上限
	DefaultRSSSeenTTL             = 6 * time.Hour    // 单订阅维度 RSS 已处理指纹 TTL
	MaxRSSSeenEntries             = 10000            // 全局 (subID, fp) RSS 已处理缓存上限
)

// NormalizeSubscribeState 将外部传入的全拼/别名订阅状态（如 running/paused/hold/new/pending）规范化为标准单字母枚举 N/R/H/P/S。
func NormalizeSubscribeState(raw string) string {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "", "N", "NEW":
		return SubscribeStateNew
	case "R", "RUN", "RUNNING", "ACTIVE":
		return SubscribeStateRunning
	case "H", "HOLD":
		return SubscribeStateHold
	case "P", "PENDING":
		return SubscribeStatePending
	case "S", "STOP", "STOPPED", "PAUSE", "PAUSED":
		return SubscribeStatePaused
	default:
		return SubscribeStateNew
	}
}

// VersionRuleSettings 兼容前端嵌套 settings 结构的版本覆盖参数。
type VersionRuleSettings struct {
	FilterGroups []string `json:"filter_groups,omitempty"`
	Sites        []int64  `json:"sites,omitempty"`
	BestVersion  *bool    `json:"best_version,omitempty"`
	SavePath     string   `json:"save_path,omitempty"`
}

// VersionRule 表示多版本订阅中的单条独立版本规则。
type VersionRule struct {
	ID              string               `json:"id,omitempty"`
	VersionID       string               `json:"version_id"`
	Name            string               `json:"name,omitempty"`
	Enabled         *bool                `json:"enabled,omitempty"`
	ReleaseGroup    string               `json:"release_group,omitempty"`
	FilterGroups    []string             `json:"filter_groups,omitempty"`
	Include         string               `json:"include,omitempty"`
	Exclude         string               `json:"exclude,omitempty"`
	Quality         string               `json:"quality,omitempty"`
	Resolution      string               `json:"resolution,omitempty"`
	Effect          string               `json:"effect,omitempty"`
	Sites           []int64              `json:"sites,omitempty"`
	Downloader      string               `json:"downloader,omitempty"`
	SavePath        string               `json:"save_path,omitempty"`
	BestVersion     bool                 `json:"best_version,omitempty"`
	BestVersionFull bool                 `json:"best_version_full,omitempty"`
	HoldForBest     bool                 `json:"hold_for_best_version,omitempty"`
	UpgradeMinDelta int                  `json:"upgrade_min_delta,omitempty"`
	Settings        *VersionRuleSettings `json:"settings,omitempty"`
}

// IsEnabled 返回该版本规则是否启用（未显式设置时默认启用）。
func (r VersionRule) IsEnabled() bool {
	return r.Enabled == nil || *r.Enabled
}

// ResolvedID 返回规范化的版本唯一标识。
func (r VersionRule) ResolvedID(idx int) string {
	if id := strings.TrimSpace(r.VersionID); id != "" {
		return id
	}
	if id := strings.TrimSpace(r.ID); id != "" {
		return id
	}
	return fmt.Sprintf("v-%d", idx+1)
}

func (r VersionRule) resolvedFilterGroups() []string {
	if len(r.FilterGroups) > 0 {
		return r.FilterGroups
	}
	if r.Settings != nil && len(r.Settings.FilterGroups) > 0 {
		return r.Settings.FilterGroups
	}
	return nil
}

func (r VersionRule) resolvedSites() []int64 {
	if len(r.Sites) > 0 {
		return r.Sites
	}
	if r.Settings != nil && len(r.Settings.Sites) > 0 {
		return r.Settings.Sites
	}
	return nil
}

func (r VersionRule) resolvedSavePath() string {
	if sp := strings.TrimSpace(r.SavePath); sp != "" {
		return sp
	}
	if r.Settings != nil {
		return strings.TrimSpace(r.Settings.SavePath)
	}
	return ""
}

func (r VersionRule) resolvedBestVersion() bool {
	if r.BestVersion {
		return true
	}
	if r.Settings != nil && r.Settings.BestVersion != nil {
		return *r.Settings.BestVersion
	}
	return false
}

// VersionProgress 记录多版本订阅下每个版本的独立完成与洗版优先级进度。
type VersionProgress struct {
	CompletedEpisodes []int          `json:"completed_episodes,omitempty"`
	EpisodePriority   map[string]int `json:"episode_priority,omitempty"`
	ExistingRelPaths  map[int]string `json:"existing_rel_paths,omitempty"`
	CurrentPriority   int            `json:"current_priority,omitempty"`
	LackEpisode       int            `json:"lack_episode,omitempty"`
	Completed         bool           `json:"completed,omitempty"`
	State             string         `json:"state,omitempty"`
}

// CandidateDecisionRecord 记录单轮搜索中某个候选种的决策结果（供决策追踪卡展示与一键强制放行）。
type CandidateDecisionRecord struct {
	CandidateID     string                   `json:"candidate_id"`
	VersionID       string                   `json:"version_id,omitempty"`
	Title           string                   `json:"title"`
	Description     string                   `json:"description,omitempty"`
	SiteName        string                   `json:"site_name,omitempty"`
	SiteDomain      string                   `json:"site_domain,omitempty"`
	Enclosure       string                   `json:"enclosure,omitempty"`
	PageURL         string                   `json:"page_url,omitempty"`
	InfoHash        string                   `json:"info_hash,omitempty"`
	Size            int64                    `json:"size,omitempty"`
	Seeders         int                      `json:"seeders,omitempty"`
	Episodes        []int                    `json:"episodes,omitempty"`
	IsSeasonPack    bool                     `json:"is_season_pack,omitempty"`
	Outcome         string                   `json:"outcome"` // selected | forced | rejected_l1 | rejected_blacklisted | rejected_inflight | rejected_existing | rejected_delta | folded_by_pack | rejected_variant
	Reason          string                   `json:"reason,omitempty"`
	TierName        string                   `json:"tier_name,omitempty"`
	L3Score         int                      `json:"l3_score,omitempty"`
	EncodedPriority int                      `json:"encoded_priority,omitempty"`
	ExistingScore   int                      `json:"existing_score,omitempty"`
	Traces          []domain.FilterTraceItem `json:"traces,omitempty"`
}

// DecisionRoundSummary 记录单轮订阅搜索/RSS 决策账单。
type DecisionRoundSummary struct {
	RoundID            string                    `json:"round_id"`
	Trigger            string                    `json:"trigger"` // immediate | new_sub | rss | schedule | manual | force_approve
	Timestamp          time.Time                 `json:"timestamp"`
	TotalFound         int                       `json:"total_found"`
	SelectedCount      int                       `json:"selected_count"`
	RejectedL1Count    int                       `json:"rejected_l1_count"`
	RejectedBlacklist  int                       `json:"rejected_blacklist_count"`
	CoveredInFlight    int                       `json:"covered_inflight_count"`
	CoveredExisting    int                       `json:"covered_existing_count"`
	DeltaInsufficient  int                       `json:"delta_insufficient_count"`
	FoldedBySeasonPack int                       `json:"folded_by_season_pack_count"`
	SeasonPackUsed     bool                      `json:"season_pack_used,omitempty"`
	SkipReason         string                    `json:"skip_reason,omitempty"`
	Candidates         []CandidateDecisionRecord `json:"candidates,omitempty"`

	// transientFailedFingerprints 记录本轮因下载器离线/超时/5xx 等临时推送失败的 RSS 指纹，供 ProcessRSSBatch 跳过 seen 写入。
	transientFailedFingerprints map[string]struct{} `json:"-"`
}

// SubscribeDecisionHistory 直接映射并持久化到存量 subscribe.decision_summary JSON 列（零改表，保留近 20 轮）。
type SubscribeDecisionHistory struct {
	Rounds   []DecisionRoundSummary `json:"rounds"`
	HoldMode bool                   `json:"hold_mode,omitempty"`
}

// SubscribeRecord 100% 兼容存量 subscribe 表字段（含多版本/变体/episode_group 三态/decision_summary）。
type SubscribeRecord struct {
	ID                  int64                     `json:"id"`
	Name                string                    `json:"name"`
	Year                string                    `json:"year,omitempty"`
	Type                domain.MediaType          `json:"type"` // "电影" | "电视剧"
	Keyword             string                    `json:"keyword,omitempty"`
	TMDBID              int                       `json:"tmdbid,omitempty"`
	IMDBID              string                    `json:"imdbid,omitempty"`
	DoubanID            string                    `json:"doubanid,omitempty"`
	BangumiID           int                       `json:"bangumiid,omitempty"`
	Season              int                       `json:"season,omitempty"`
	Poster              string                    `json:"poster,omitempty"`
	Backdrop            string                    `json:"backdrop,omitempty"`
	Description         string                    `json:"description,omitempty"`
	Vote                float64                   `json:"vote,omitempty"`
	CustomWords         string                    `json:"custom_words,omitempty"`
	TotalEpisode        int                       `json:"total_episode,omitempty"`
	StartEpisode        int                       `json:"start_episode,omitempty"`
	LackEpisode         int                       `json:"lack_episode"`
	State               string                    `json:"state"` // N | R | P | S | H
	Username            string                    `json:"username,omitempty"`
	Sites               []int64                   `json:"sites,omitempty"`
	Downloader          string                    `json:"downloader,omitempty"`
	SavePath            string                    `json:"save_path,omitempty"`
	FilterGroups        []string                  `json:"filter_groups,omitempty"`
	Include             string                    `json:"include,omitempty"`
	Exclude             string                    `json:"exclude,omitempty"`
	Quality             string                    `json:"quality,omitempty"`
	Resolution          string                    `json:"resolution,omitempty"`
	Effect              string                    `json:"effect,omitempty"`
	ReleaseGroup        string                    `json:"release_group,omitempty"`
	EpisodeOffset       string                    `json:"episode_offset,omitempty"`
	TargetStorage       string                    `json:"target_storage,omitempty"`
	BestVersion         bool                      `json:"best_version"`
	BestVersionFull     bool                      `json:"best_version_full"`
	HoldForBestVersion  bool                      `json:"hold_for_best_version"` // 完结转洗版待机开关（可同步存 note 兼容旧列）
	UpgradeMinDelta     int                       `json:"upgrade_min_delta,omitempty"`
	CurrentPriority     int                       `json:"current_priority,omitempty"`
	EpisodePriority     map[string]int            `json:"episode_priority,omitempty"`
	VersionMode         string                    `json:"version_mode,omitempty"` // any | all
	VersionRules        []VersionRule             `json:"version_rules,omitempty"`
	VersionProgress     map[string]VersionProgress `json:"version_progress,omitempty"`
	IncludeVariants     bool                      `json:"include_variants"`
	IncludeVariantTypes []string                  `json:"include_variant_types,omitempty"`
	EpisodeGroup        *string                   `json:"episode_group"` // 可空三态：nil 未设置 / "" 显式清空 / "id" 锁定
	SkipLibraryCheck    bool                      `json:"skip_library_check"`
	SearchIMDBID        bool                      `json:"search_imdbid"`
	MediaCategory       string                    `json:"media_category,omitempty"`
	BackfillOnFirstDL   bool                      `json:"backfill_on_first_download"`
	MissingEpisodes     map[string][]int          `json:"missing_episodes,omitempty"` // 季号字符串 -> 缺集列表（写前自动清理空键）
	CompletedEpisodes   []int                     `json:"completed_episodes,omitempty"`
	ExistingRelPaths    map[int]string            `json:"existing_rel_paths,omitempty"` // 集号 -> MediaRelPath（电影用 0）供真实 MediaInfo 洗版
	DecisionSummary     *SubscribeDecisionHistory `json:"decision_summary,omitempty"`
	Note                map[string]any            `json:"note,omitempty"`
	UserNote            string                    `json:"user_note,omitempty"`
	InFlightEpisodes    []int                     `json:"in_flight_episodes,omitempty"`
	Date                string                    `json:"date,omitempty"`
	LastUpdate          string                    `json:"last_update,omitempty"`
}

// EpisodeLeaseKey 唯一标识一条在途下载占坑锁。
type EpisodeLeaseKey struct {
	SubscribeID int64
	Season      int
	Episode     int // 电影为 0
	VersionID   string
}

// InFlightEpisodeLease 表示某集在下载器或 115 离线中的在途占坑租约。
type InFlightEpisodeLease struct {
	Key             EpisodeLeaseKey `json:"key"`
	TMDBID          int             `json:"tmdb_id,omitempty"`
	DownloadHash    string          `json:"download_hash"`
	Downloader      string          `json:"downloader,omitempty"`
	TorrentTitle    string          `json:"torrent_title"`
	Fingerprint     string          `json:"fingerprint"`
	EncodedPriority int             `json:"encoded_priority"`
	TierCount       int             `json:"tier_count"`
	CreatedAt       time.Time       `json:"created_at"`
	ExpiresAt       time.Time       `json:"expires_at"`
}

// StalledDownloadItem 表示下载器返回的一条在途任务状态（用于 6h 0 进度死种巡检）。
type StalledDownloadItem struct {
	Downloader   string
	DownloadHash string
	Title        string
	Progress     float64 // 0.0 ~ 1.0
	AddedAt      time.Time
	State        string
}

// DownloadFailureRecord 100% 复用存量 downloadfailure 表（零改表）。
type DownloadFailureRecord struct {
	Fingerprint string    `json:"fingerprint"`
	InfoHash    string    `json:"info_hash,omitempty"`
	Title       string    `json:"title,omitempty"`
	SubscribeID int64     `json:"subscribe_id,omitempty"`
	Reason      string    `json:"reason"`
	FailedAt    time.Time `json:"failed_at"`
	CooldownEnd time.Time `json:"cooldown_end"`
}

// SubscribeCategoryRule 表示二级分类自动填充的订阅默认规则（SubscribeCategoryRules）。
// 与原版 MoviePilot-Neo schema 100% 对齐，同时向下兼容旧 media_type / category 字段。
type SubscribeCategoryRule struct {
	ID           string   `json:"id,omitempty"`
	Enabled      *bool    `json:"enabled,omitempty"`
	Type         string   `json:"type,omitempty"`
	MediaType    string   `json:"media_type,omitempty"`
	Categories   []string `json:"categories,omitempty"`
	Category     string   `json:"category,omitempty"`
	Resolution   string   `json:"resolution,omitempty"`
	Quality      string   `json:"quality,omitempty"`
	Effect       string   `json:"effect,omitempty"`
	Include      string   `json:"include,omitempty"`
	Exclude      string   `json:"exclude,omitempty"`
	Sites        []int64  `json:"sites,omitempty"`
	FilterGroups []string `json:"filter_groups,omitempty"`
	Downloader   string   `json:"downloader,omitempty"`
	SavePath     string   `json:"save_path,omitempty"`
	BestVersion  bool     `json:"best_version,omitempty"`
	HoldForBest  bool     `json:"hold_for_best_version,omitempty"`
}

// SubscribeFormPreset 为前端「5 项极简首屏表单 + 番剧剧集组智能提示」提供预填数据。
type SubscribeFormPreset struct {
	Season             int              `json:"season"`
	Resolution         string           `json:"resolution,omitempty"`
	Quality            string           `json:"quality,omitempty"`
	Effect             string           `json:"effect,omitempty"`
	Include            string           `json:"include,omitempty"`
	Exclude            string           `json:"exclude,omitempty"`
	Sites              []int64          `json:"sites,omitempty"`
	FilterGroups       []string         `json:"filter_groups"`
	BestVersion        bool             `json:"best_version"`
	HoldForBestVersion bool             `json:"hold_for_best_version"`
	SavePath           string           `json:"save_path"`
	Downloader         string           `json:"downloader"`
	Note               string           `json:"note"`
	EpisodeGroupHint   EpisodeGroupHint `json:"episode_group_hint"`
}

// BroadcastScheduleEpisode 描述订阅剧集在未来播出日历中的单集排期信息。
type BroadcastScheduleEpisode struct {
	Date    string `json:"date"`           // YYYY-MM-DD（本地时区）
	Season  int    `json:"season"`
	Episode int    `json:"episode"`
	Name    string `json:"name,omitempty"` // 单集标题（TMDB/Bangumi）
}

// SubscribeRepository 抽象存量 subscribe 表与 downloadfailure 表的持久化读写。
type SubscribeRepository interface {
	GetSubscribe(ctx context.Context, id int64) (*SubscribeRecord, error)
	ListActiveSubscribes(ctx context.Context) ([]*SubscribeRecord, error)
	CreateSubscribe(ctx context.Context, sub *SubscribeRecord) (int64, error)
	SaveSubscribe(ctx context.Context, sub *SubscribeRecord) error
	ArchiveSubscribe(ctx context.Context, sub *SubscribeRecord) error

	// 复用存量 downloadfailure 表作为坏种/死种冷却黑名单
	RecordDownloadFailure(ctx context.Context, rec DownloadFailureRecord) error
	IsDownloadBlacklisted(ctx context.Context, fingerprint string, now time.Time) (bool, error)
}

// SubscribeDownloadDispatcher 抽象推送下载（qB/TR/rTorrent/115离线）与取消在途任务接口。
type SubscribeDownloadDispatcher interface {
	DispatchDownload(ctx context.Context, sub *SubscribeRecord, tor domain.TorrentInfo, versionID string) (downloadHash string, err error)
	CancelDownload(ctx context.Context, downloader, downloadHash string, deleteFiles bool) error
	ListActiveDownloads(ctx context.Context) ([]StalledDownloadItem, error)
}

// ExternalSubtitleChecker 检测同目录是否存在外挂 .ass/.srt 中字或特效字幕（增强真实 MediaInfo 洗版）。
type ExternalSubtitleChecker func(ctx context.Context, mediaRelPath string) (hasChineseSub bool, hasEffectSub bool)

// LibraryPresence 描述目标作品在媒体库（实时 Emby/Jellyfin + mediaserveritem + 近期整理记录）中的真实存在状态。
type LibraryPresence struct {
	MovieExists    bool          // 电影已存在
	SeasonEpisodes map[int][]int // 剧集各季已存在的集号列表（season -> sorted unique episodes）
}

// LibraryChecker 抽象媒体库存在性查询窄接口（由 L4 装配实时媒体服务器与 mediaserveritem 表实现）。
type LibraryChecker interface {
	CheckLibraryPresence(ctx context.Context, sub *SubscribeRecord) (LibraryPresence, error)
}

// SubscribeChainDeps 汇总订阅闭环全部注入依赖。
type SubscribeChainDeps struct {
	Repo                  SubscribeRepository
	Dispatcher            SubscribeDownloadDispatcher
	SearchChain           *SearchChain
	MediaChain            *MediaChain
	LibraryChecker        LibraryChecker
	Recognizer            domain.MediaRecognizer
	Filter                domain.TorrentFilter
	StrmStore             domain.StrmMetaStore
	PluginHooks           domain.PluginHookInvoker
	Events                domain.EventPublisher
	SubLock                *keylock.SubscribeLock
	SubChecker             ExternalSubtitleChecker
	DetailSubtitleFetcher  func(ctx context.Context, tor domain.TorrentInfo) (string, error)
	DefaultSiteIDs         func(ctx context.Context) []int64
	CategoryRules          []SubscribeCategoryRule
	CategoryRulesProvider  func(ctx context.Context) []SubscribeCategoryRule
	BackfillFieldsProvider func(ctx context.Context) []string
	StalledThreshold       time.Duration
	Location         *time.Location // 播出日历所用本地时区（默认 time.Local，消除 UTC 8 小时错位）
	NowFunc          func() time.Time
	Logger           *slog.Logger
}

type rawCandidateURL struct {
	Enclosure string
	PageURL   string
}

const maxRawCandidateURLs = 4000

type downloadHashConflictChecker interface {
	HasDownloadOrTransferHashForOtherTMDB(ctx context.Context, infoHash string, tmdbID int, mediaType domain.MediaType) (bool, int, error)
}

type labelRecognizer interface {
	ParseWithLabels(ctx context.Context, title, subtitle string, labels []string) (*domain.ParsedMedia, error)
}

type labelAndWordRecognizer interface {
	ParseWithExtra(ctx context.Context, title, subtitle string, labels []string, extraCustomWords []string) (*domain.ParsedMedia, error)
}

type cachedMediaAliases struct {
	aliases   []string
	expiresAt time.Time
}

type rssSeenKey struct {
	subID int64
	fp    string
}

// SubscribeChain 实现全面升级的订阅闭环与全部存量成熟状态机契约。
type SubscribeChain struct {
	deps SubscribeChainDeps

	leaseMu sync.Mutex
	leases  map[EpisodeLeaseKey]*InFlightEpisodeLease

	rssMu        sync.Mutex
	rssSeenOrder []rssSeenKey
	rssSeenMap   map[rssSeenKey]time.Time
	rssSubSig    map[int64]string

	rawURLMu    sync.Mutex
	rawURLs     map[string]rawCandidateURL
	rawURLOrder []string

	aliasMu    sync.RWMutex
	aliasCache map[string]cachedMediaAliases
}

// NewSubscribeChain 创建订阅闭环编排链。
func NewSubscribeChain(deps SubscribeChainDeps) *SubscribeChain {
	if deps.SubLock == nil {
		deps.SubLock = keylock.NewSubscribeLock()
	}
	if deps.StalledThreshold <= 0 {
		deps.StalledThreshold = DefaultStalledThreshold
	}
	if deps.NowFunc == nil {
		deps.NowFunc = time.Now
	}
	return &SubscribeChain{
		deps:       deps,
		leases:     make(map[EpisodeLeaseKey]*InFlightEpisodeLease),
		rssSeenMap: make(map[rssSeenKey]time.Time),
		rssSubSig:  make(map[int64]string),
		rawURLs:    make(map[string]rawCandidateURL),
		aliasCache: make(map[string]cachedMediaAliases),
	}
}

// AcquireSubscribeLock 对外暴露单订阅互斥锁（供 API PUT 更新与后台首搜/RSS 协同互斥，避免竞态丢更新）。
func (c *SubscribeChain) AcquireSubscribeLock(ctx context.Context, subID int64) (func(), error) {
	if c == nil || c.deps.SubLock == nil {
		return func() {}, nil
	}
	return c.deps.SubLock.Acquire(ctx, subID)
}

func (c *SubscribeChain) resolveLocation() *time.Location {
	if c != nil && c.deps.Location != nil {
		return c.deps.Location
	}
	return time.Local
}

// BindEvents 向全局 EventBus 注册全通道入库自动回消与 TransferFailed 自动撤回监听。
// 返回统一的取消订阅函数供优雅停机清理。
func (c *SubscribeChain) BindEvents(bus domain.EventBus) func() {
	if bus == nil {
		return func() {}
	}
	unsubs := make([]func(), 0, 5)
	handleIngest := func(ctx context.Context, ev domain.Event) {
		switch p := ev.Payload.(type) {
		case TransferCompleteEventPayload:
			_ = c.HandleIngestEvent(ctx, p)
		case *TransferCompleteEventPayload:
			if p != nil {
				_ = c.HandleIngestEvent(ctx, *p)
			}
		case map[string]any:
			_ = c.HandleIngestEvent(ctx, decodeIngestMapPayload(p))
		}
	}
	for _, evType := range []domain.EventType{
		domain.EventTransferComplete,
		domain.EventCloudUploaded,
		domain.EventCloudLifeEvent,
		domain.EventStrmUpdated,
	} {
		unsubs = append(unsubs, bus.Subscribe(evType, handleIngest))
	}
	unsubs = append(unsubs, bus.Subscribe(domain.EventTransferFailed, func(ctx context.Context, ev domain.Event) {
		switch p := ev.Payload.(type) {
		case TransferFailedEventPayload:
			_ = c.HandleTransferFailed(ctx, p)
		case *TransferFailedEventPayload:
			if p != nil {
				_ = c.HandleTransferFailed(ctx, *p)
			}
		}
	}))
	extractEventSubID := func(payload any) int64 {
		switch p := payload.(type) {
		case map[string]any:
			for _, key := range []string{"subscribe_id", "id"} {
				switch v := p[key].(type) {
				case int64:
					if v > 0 {
						return v
					}
				case int:
					if v > 0 {
						return int64(v)
					}
				case float64:
					if v > 0 {
						return int64(v)
					}
				case string:
					if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil && n > 0 {
						return n
					}
				}
			}
		case *SubscribeRecord:
			if p != nil && p.ID > 0 {
				return p.ID
			}
		case SubscribeRecord:
			if p.ID > 0 {
				return p.ID
			}
		case int64:
			return p
		}
		return 0
	}
	unsubs = append(unsubs, bus.Subscribe(domain.EventSubscribeDeleted, func(_ context.Context, ev domain.Event) {
		if subID := extractEventSubID(ev.Payload); subID > 0 {
			c.ReleaseLeasesBySubscribeID(subID)
			c.InvalidateRSSSeenForSubscribe(subID)
		}
	}))
	unsubs = append(unsubs, bus.Subscribe(domain.EventSubscribeModified, func(_ context.Context, ev domain.Event) {
		if subID := extractEventSubID(ev.Payload); subID > 0 {
			c.InvalidateRSSSeenForSubscribe(subID)
		}
	}))
	return func() {
		for _, fn := range unsubs {
			if fn != nil {
				fn()
			}
		}
	}
}

func decodeIngestMapPayload(m map[string]any) TransferCompleteEventPayload {
	var out TransferCompleteEventPayload
	if v, ok := m["subscribe_id"].(int64); ok {
		out.SubscribeID = v
	} else if v, ok := m["subscribe_id"].(float64); ok {
		out.SubscribeID = int64(v)
	}
	if v, ok := m["tmdb_id"].(int); ok {
		out.TMDBID = v
	} else if v, ok := m["tmdb_id"].(float64); ok {
		out.TMDBID = int(v)
	}
	if v, ok := m["title"].(string); ok {
		out.Title = v
	}
	if v, ok := m["year"].(string); ok {
		out.Year = v
	}
	if v, ok := m["vote_average"].(float64); ok {
		out.VoteAverage = v
	}
	if v, ok := m["category"].(string); ok {
		out.Category = v
	}
	if v, ok := m["media_type"].(string); ok {
		out.MediaType = domain.NormalizeMediaType(v)
	}
	if v, ok := m["season"].(int); ok {
		out.Season = v
	} else if v, ok := m["season"].(float64); ok {
		out.Season = int(v)
	}
	if v, ok := m["version_id"].(string); ok {
		out.VersionID = v
	}
	if v, ok := m["media_rel_path"].(string); ok {
		out.MediaRelPath = domain.MediaRelPath(v)
	}
	if v, ok := m["file_size"].(int64); ok {
		out.FileSize = v
	} else if v, ok := m["file_size"].(float64); ok {
		out.FileSize = int64(v)
	}
	if v, ok := m["total_size"].(int64); ok {
		out.TotalSize = v
	} else if v, ok := m["total_size"].(float64); ok {
		out.TotalSize = int64(v)
	}
	if v, ok := m["resource_term"].(string); ok {
		out.ResourceTerm = v
	}
	if v, ok := m["image"].(string); ok {
		out.Image = v
	}
	if eps, ok := m["episodes"].([]int); ok {
		out.Episodes = append([]int(nil), eps...)
	}
	return out
}

func (c *SubscribeChain) resolveCategoryRules(ctx context.Context) []SubscribeCategoryRule {
	if c.deps.CategoryRulesProvider != nil {
		if rules := c.deps.CategoryRulesProvider(ctx); len(rules) > 0 {
			return rules
		}
	}
	return c.deps.CategoryRules
}

// BuildSubscribeFormPreset 升级 7：生成极简 5 项首屏预填表单（含二级分类规则填充 + 番剧多剧集组提示）。
func (c *SubscribeChain) BuildSubscribeFormPreset(ctx context.Context, media *domain.MediaInfo, season int) SubscribeFormPreset {
	if season <= 0 {
		season = 1
	}
	preset := SubscribeFormPreset{Season: season}
	if media != nil {
		cat := strings.TrimSpace(media.Category)
		if cat == "" && media.TMDBID > 0 && c.deps.MediaChain != nil {
			detailCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
			if detail, derr := c.deps.MediaChain.GetDetail(detailCtx, "tmdb", strconv.Itoa(media.TMDBID), media.Type); derr == nil && detail != nil {
				cat = strings.TrimSpace(detail.Category)
			}
			cancel()
		}
		if rule := MatchSubscribeCategoryRule(media.Type, cat, c.resolveCategoryRules(ctx)); rule != nil {
			preset.Resolution = strings.TrimSpace(rule.Resolution)
			preset.Quality = strings.TrimSpace(rule.Quality)
			preset.Effect = strings.TrimSpace(rule.Effect)
			preset.Include = strings.TrimSpace(rule.Include)
			preset.Exclude = strings.TrimSpace(rule.Exclude)
			preset.Sites = append([]int64(nil), rule.Sites...)
			preset.FilterGroups = append([]string(nil), rule.FilterGroups...)
			preset.SavePath = ExpandSubscribeSavePath(rule.SavePath, media.Title, media.Year)
			preset.Downloader = strings.TrimSpace(rule.Downloader)
			preset.BestVersion = rule.BestVersion
			preset.HoldForBestVersion = rule.HoldForBest
		}
		if c.deps.MediaChain != nil {
			preset.EpisodeGroupHint = c.deps.MediaChain.BuildEpisodeGroupHint(ctx, media)
		}
	}
	return preset
}

// AddSubscribe 新建订阅：
// 1. 同步调用插件 subscribe.intercept Hook（超管豁免，800ms 熔断自动放行，支撑 EmbyUserManager 求片审批）；
// 2. 自动套用二级分类规则与默认缺失集；
// 3. 写入数据库并按 Trigger A 立刻触发首次精准搜索。
func (c *SubscribeChain) AddSubscribe(ctx context.Context, sub *SubscribeRecord, isSuperuser bool, triggerImmediate bool) (int64, error) {
	if sub == nil || c.deps.Repo == nil {
		return 0, errors.New("订阅参数或仓库未初始化")
	}
	if sub.Type == "" {
		sub.Type = domain.MediaTypeMovie
	} else {
		sub.Type = domain.NormalizeMediaType(string(sub.Type))
	}
	sub.State = NormalizeSubscribeState(sub.State)

	// 重复订阅防重校验：同 Type + 同媒体标识 + 同归一化季号（电影视为 0）+ 同归一化 EpisodeGroup（nil 与 "" 等价）的未归档订阅禁止重复创建
	if dup, derr := c.findDuplicateSubscribe(ctx, sub); derr == nil && dup != nil {
		return 0, fmt.Errorf("该媒体已存在订阅（#%d %s）", dup.ID, dup.Name)
	}

	// 插件同步拦截 Hook（普通用户求片审批；超管自动豁免）
	if c.deps.PluginHooks != nil && !isSuperuser {
		dec := c.deps.PluginHooks.InvokeSubscribeIntercept(ctx, sub.Username, isSuperuser, map[string]any{
			"name":     sub.Name,
			"year":     sub.Year,
			"type":     string(sub.Type),
			"tmdbid":   sub.TMDBID,
			"season":   sub.Season,
			"username": sub.Username,
		})
		if !dec.Allow && !dec.TimedOut {
			return 0, fmt.Errorf("订阅请求已被插件拦截审批：%s", dec.Reason)
		}
	}

	// 若提供 TMDBID 且缺少基础详情或二级分类（且存在分类自动填充规则），自动向 MediaChain 拉取详情补全（带短超时，失败不阻断新建）
	categoryRules := c.resolveCategoryRules(ctx)
	effectiveCategory := strings.TrimSpace(sub.MediaCategory)
	needDetail := sub.Poster == "" || sub.Year == "" || (sub.Type == domain.MediaTypeTV && sub.TotalEpisode <= 0) ||
		(effectiveCategory == "" && len(categoryRules) > 0)
	if sub.TMDBID > 0 && c.deps.MediaChain != nil && needDetail {
		detailCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		detail, derr := c.deps.MediaChain.GetDetail(detailCtx, "tmdb", strconv.Itoa(sub.TMDBID), sub.Type)
		cancel()
		if derr == nil && detail != nil {
			if sub.Name == "" && detail.Title != "" {
				sub.Name = detail.Title
			}
			if sub.Poster == "" && detail.PosterPath != "" {
				sub.Poster = detail.PosterPath
			}
			if sub.Backdrop == "" && detail.BackdropPath != "" {
				sub.Backdrop = detail.BackdropPath
			}
			if sub.Description == "" && detail.Overview != "" {
				sub.Description = detail.Overview
			}
			if sub.Year == "" && detail.Year != "" {
				sub.Year = detail.Year
			}
			if sub.Vote == 0 && detail.VoteAverage > 0 {
				sub.Vote = detail.VoteAverage
			}
			if sub.IMDBID == "" && detail.IMDBID != "" {
				sub.IMDBID = detail.IMDBID
			}
			if sub.DoubanID == "" && detail.DoubanID != "" {
				sub.DoubanID = detail.DoubanID
			}
			if effectiveCategory == "" && strings.TrimSpace(detail.Category) != "" {
				effectiveCategory = strings.TrimSpace(detail.Category)
			}
			if sub.Type == domain.MediaTypeTV && sub.TotalEpisode <= 0 {
				targetSeason := sub.Season
				if !isExplicitSpecialSeason(sub) && targetSeason <= 0 {
					targetSeason = 1
				}
				if eps, ok := detail.Seasons[targetSeason]; ok && len(eps) > 0 {
					sub.TotalEpisode = len(eps)
				} else if detail.NumberOfEpisodes > 0 {
					sub.TotalEpisode = detail.NumberOfEpisodes
				}
			}
		}
	}

	// 按二级分类自动填充（只填订阅中原本为空的字段，不覆盖用户显式配置）
	if matchedRule := MatchSubscribeCategoryRule(sub.Type, effectiveCategory, categoryRules); matchedRule != nil {
		if ApplySubscribeCategoryRule(sub, matchedRule) && c.deps.Logger != nil {
			c.deps.Logger.InfoContext(ctx, "新增订阅命中二级分类自动填充规则",
				"name", sub.Name,
				"type", string(sub.Type),
				"category", effectiveCategory,
				"rule_id", matchedRule.ID,
			)
		}
	}

	if sub.Type == domain.MediaTypeTV && sub.TotalEpisode > 0 && len(sub.MissingEpisodes) == 0 {
		season := sub.Season
		if season < 0 || (season == 0 && !isExplicitSpecialSeason(sub)) {
			season = 1
			sub.Season = 1
		}
		startEp := sub.StartEpisode
		if startEp <= 0 {
			startEp = 1
		}
		missing := make([]int, 0, sub.TotalEpisode)
		for ep := startEp; ep <= sub.TotalEpisode; ep++ {
			missing = append(missing, ep)
		}
		sub.MissingEpisodes = map[string][]int{strconv.Itoa(season): missing}
		sub.LackEpisode = len(missing)
	}
	// 新建订阅时立即对照媒体库（Emby/Plex/mediaserveritem）扣减已入库集数，避免对库里已有老集重复下单
	if !sub.SkipLibraryCheck && c.deps.LibraryChecker != nil {
		_, _ = c.applyLibraryPresenceToSub(ctx, sub)
	}
	if sub.UpgradeMinDelta <= 0 {
		sub.UpgradeMinDelta = 10
	}
	sub.DecisionSummary = SanitizeDecisionHistory(sub.DecisionSummary)

	id, err := c.deps.Repo.CreateSubscribe(ctx, sub)
	if err != nil {
		return 0, err
	}
	sub.ID = id
	if c.deps.Logger != nil {
		c.deps.Logger.InfoContext(ctx, "新增订阅成功",
			"sub_id", id,
			"name", sub.Name,
			"type", string(sub.Type),
			"season", sub.Season,
			"state", sub.State,
			"count", sub.TotalEpisode,
		)
	}

	if c.deps.Events != nil {
		c.deps.Events.Publish(ctx, domain.EventSubscribeAdded, sub)
	}
	// Trigger A：新建订阅即时首搜
	if triggerImmediate && c.deps.SearchChain != nil {
		_, _ = c.ExecuteSubscribeSearch(ctx, id, "immediate", nil)
	}
	return id, nil
}

// BuildBroadcastSchedule 获取单条剧集订阅未来 days 天（含今日，默认 7 天）的真实分集播出排期。
// 仅用于播出日历展示，完全解耦于订阅启停与搜索调度。
func (c *SubscribeChain) BuildBroadcastSchedule(ctx context.Context, sub *SubscribeRecord, days int) []BroadcastScheduleEpisode {
	if c == nil || sub == nil || sub.Type == domain.MediaTypeMovie {
		return []BroadcastScheduleEpisode{}
	}
	if c.deps.MediaChain == nil || (sub.TMDBID <= 0 && sub.BangumiID <= 0) {
		return []BroadcastScheduleEpisode{}
	}
	if days <= 0 {
		days = DefaultBroadcastCalendarDays
	}
	if days > 30 {
		days = 30
	}

	epGroup := ""
	if sub.EpisodeGroup != nil {
		epGroup = *sub.EpisodeGroup
	}
	airDates, err := c.deps.MediaChain.GetEpisodeAirDates(ctx, sub.TMDBID, sub.BangumiID, sub.Season, epGroup)
	if err != nil || len(airDates) == 0 {
		return []BroadcastScheduleEpisode{}
	}

	loc := c.resolveLocation()
	nowLocal := c.deps.NowFunc().In(loc)
	today := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc)
	endExclusive := today.AddDate(0, 0, days)
	hasSubSeason := sub.Season > 0 && airDatesHasSeason(airDates, sub.Season)

	type schedKey struct {
		date    string
		season  int
		episode int
	}
	byKey := make(map[schedKey]BroadcastScheduleEpisode)
	for _, ad := range airDates {
		if ad.EpisodeNumber <= 0 {
			continue
		}
		if sub.Season > 0 && ad.SeasonNumber >= 0 && ad.SeasonNumber != sub.Season && !(ad.SeasonNumber == 0 && !hasSubSeason) {
			continue
		}
		if sub.Season == 0 && isExplicitSpecialSeason(sub) && ad.SeasonNumber > 0 {
			continue
		}
		rawDate := strings.TrimSpace(ad.AirDate)
		if rawDate == "" {
			continue
		}
		airTime, perr := time.ParseInLocation("2006-01-02", rawDate, loc)
		if perr != nil {
			continue
		}
		if airTime.Before(today) || !airTime.Before(endExclusive) {
			continue
		}
		seasonNum := ad.SeasonNumber
		if seasonNum == 0 && sub.Season > 0 {
			seasonNum = sub.Season
		}
		dateStr := airTime.Format("2006-01-02")
		key := schedKey{date: dateStr, season: seasonNum, episode: ad.EpisodeNumber}
		epName := strings.TrimSpace(ad.Name)
		if cur, exists := byKey[key]; !exists || (cur.Name == "" && epName != "") {
			byKey[key] = BroadcastScheduleEpisode{
				Date:    dateStr,
				Season:  seasonNum,
				Episode: ad.EpisodeNumber,
				Name:    epName,
			}
		}
	}

	out := make([]BroadcastScheduleEpisode, 0, len(byKey))
	for _, item := range byKey {
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Date != out[j].Date {
			return out[i].Date < out[j].Date
		}
		if out[i].Season != out[j].Season {
			return out[i].Season < out[j].Season
		}
		return out[i].Episode < out[j].Episode
	})
	return out
}

// ResolveSeasonEpisodeCount 从元数据分集列表中估算本季最大集号（供缺集重算兜底）。
func (c *SubscribeChain) ResolveSeasonEpisodeCount(ctx context.Context, sub *SubscribeRecord) int {
	if c == nil || sub == nil || sub.Type == domain.MediaTypeMovie || c.deps.MediaChain == nil {
		return 0
	}
	if sub.TMDBID <= 0 && sub.BangumiID <= 0 {
		return 0
	}
	epGroup := ""
	if sub.EpisodeGroup != nil {
		epGroup = *sub.EpisodeGroup
	}
	airDates, err := c.deps.MediaChain.GetEpisodeAirDates(ctx, sub.TMDBID, sub.BangumiID, sub.Season, epGroup)
	if err != nil || len(airDates) == 0 {
		return 0
	}
	hasSubSeason := sub.Season > 0 && airDatesHasSeason(airDates, sub.Season)
	maxEp := 0
	for _, ad := range airDates {
		if sub.Season > 0 && ad.SeasonNumber >= 0 && ad.SeasonNumber != sub.Season && !(ad.SeasonNumber == 0 && !hasSubSeason) {
			continue
		}
		if sub.Season == 0 && isExplicitSpecialSeason(sub) && ad.SeasonNumber > 0 {
			continue
		}
		if ad.EpisodeNumber > maxEp {
			maxEp = ad.EpisodeNumber
		}
	}
	return maxEp
}

// CollectSubscribedRSSSiteIDs 对齐老 Neo 按需抓站：仅汇总当前活跃非暂停订阅实际涉及的站点并集。
// 规则：
//   - 无活跃订阅（排除暂停 S / 待定 P）：返回空切片与 hasActive=false，调用方跳过 RSS 抓取；
//   - 每个活跃订阅收集自身 Sites 与启用多版本规则 Sites：
//     * 若未限制站点：回退并入全部 globalRSSSiteIDs（若全局未配置则返回 nil 表示抓取全部启用 RSS 站点）；
//     * 若指定了站点：当全局 globalRSSSiteIDs 非空时取交集，交集为空则回退全局 globalRSSSiteIDs；全局为空则直接并入该订阅站点。
func CollectSubscribedRSSSiteIDs(subs []*SubscribeRecord, globalRSSSiteIDs []int64) (siteIDs []int64, hasActive bool) {
	globalSet := make(map[int64]struct{}, len(globalRSSSiteIDs))
	for _, id := range globalRSSSiteIDs {
		if id > 0 {
			globalSet[id] = struct{}{}
		}
	}
	selected := make(map[int64]struct{})
	needAllEnabled := false

	for _, sub := range subs {
		if sub == nil || sub.State == SubscribeStatePaused || sub.State == SubscribeStatePending {
			continue
		}
		hasActive = true

		subSites := make([]int64, 0, len(sub.Sites))
		unrestricted := false
		if len(sub.VersionRules) > 0 {
			enabledRules := 0
			for _, rule := range sub.VersionRules {
				if !rule.IsEnabled() {
					continue
				}
				enabledRules++
				rs := rule.resolvedSites()
				if len(rs) > 0 {
					subSites = append(subSites, rs...)
				} else if len(sub.Sites) > 0 {
					subSites = append(subSites, sub.Sites...)
				} else {
					unrestricted = true
				}
			}
			if enabledRules == 0 {
				if len(sub.Sites) > 0 {
					subSites = append(subSites, sub.Sites...)
				} else {
					unrestricted = true
				}
			}
		} else if len(sub.Sites) > 0 {
			subSites = append(subSites, sub.Sites...)
		} else {
			unrestricted = true
		}

		if unrestricted {
			if len(globalSet) == 0 {
				needAllEnabled = true
				continue
			}
			for _, id := range globalRSSSiteIDs {
				if id > 0 {
					selected[id] = struct{}{}
				}
			}
			continue
		}

		if len(globalSet) == 0 {
			for _, id := range subSites {
				if id > 0 {
					selected[id] = struct{}{}
				}
			}
			continue
		}

		matchedAny := false
		for _, id := range subSites {
			if id > 0 {
				if _, ok := globalSet[id]; ok {
					selected[id] = struct{}{}
					matchedAny = true
				}
			}
		}
		if !matchedAny {
			for _, id := range globalRSSSiteIDs {
				if id > 0 {
					selected[id] = struct{}{}
				}
			}
		}
	}

	if !hasActive {
		return nil, false
	}
	if needAllEnabled {
		return nil, true
	}

	out := make([]int64, 0, len(selected))
	added := make(map[int64]struct{}, len(selected))
	for _, id := range globalRSSSiteIDs {
		if _, ok := selected[id]; ok {
			if _, dup := added[id]; !dup {
				out = append(out, id)
				added[id] = struct{}{}
			}
		}
	}
	var extra []int64
	for id := range selected {
		if _, dup := added[id]; !dup {
			extra = append(extra, id)
		}
	}
	sort.Slice(extra, func(i, j int) bool { return extra[i] < extra[j] })
	out = append(out, extra...)
	return out, true
}

// ShouldDelayNewSubscribe 判断新建订阅是否仍处于编辑冷静期内（默认 60s），给用户留出编辑规则/站点/起播集的时间。
func ShouldDelayNewSubscribe(sub *SubscribeRecord, now time.Time, cooldown time.Duration) bool {
	if sub == nil || cooldown <= 0 {
		return false
	}
	raw := strings.TrimSpace(sub.Date)
	if raw == "" {
		return false
	}
	var createdAt time.Time
	var err error
	if createdAt, err = time.Parse(time.RFC3339, raw); err != nil {
		if createdAt, err = time.ParseInLocation("2006-01-02 15:04:05", raw, now.Location()); err != nil {
			return false
		}
	}
	age := now.Sub(createdAt)
	return age >= 0 && age < cooldown
}

// RandomScheduleSearchDelay 返回定时补搜在多订阅之间插入的随机节流等待时长（[minDelay, maxDelay]）。
func RandomScheduleSearchDelay(minDelay, maxDelay time.Duration) time.Duration {
	if maxDelay <= 0 {
		return 0
	}
	if minDelay < 0 {
		minDelay = 0
	}
	if maxDelay <= minDelay {
		return minDelay
	}
	span := maxDelay - minDelay
	return minDelay + time.Duration(rand.Int64N(int64(span)+1))
}

// EvaluateExistingMediaBaseline 升级 1：读取 strm_mediainfo_cache + 外挂字幕检测，
// 依据真实已入库文件流特征计算 ExistingRealEncodedPriority 与 ExistingRealScore，告别盲人洗版。
func (c *SubscribeChain) EvaluateExistingMediaBaseline(
	ctx context.Context,
	sub *SubscribeRecord,
	profileName string,
	episode int,
) (encodedPriority int, realScore int, usedRealMediaInfo bool) {
	return c.EvaluateExistingMediaBaselineForVersion(ctx, sub, "", profileName, episode)
}

// EvaluateExistingMediaBaselineForVersion 支持多版本独立路径与独立优先级基线的真实 MediaInfo 评估。
func (c *SubscribeChain) EvaluateExistingMediaBaselineForVersion(
	ctx context.Context,
	sub *SubscribeRecord,
	versionID string,
	profileName string,
	episode int,
) (encodedPriority int, realScore int, usedRealMediaInfo bool) {
	if sub == nil {
		return 0, 0, false
	}
	epKey := strconv.Itoa(episode)
	fallback := 0
	relPath := ""

	useVersionScoped := versionID != "" && len(sub.VersionRules) > 0
	if useVersionScoped && sub.VersionProgress != nil {
		if vp, ok := sub.VersionProgress[versionID]; ok {
			if vp.EpisodePriority != nil {
				if p, exists := vp.EpisodePriority[epKey]; exists && p > 0 {
					fallback = p
				}
			}
			if fallback == 0 && (episode == 0 || len(vp.EpisodePriority) == 0) {
				fallback = vp.CurrentPriority
			}
			if vp.ExistingRelPaths != nil {
				relPath = strings.TrimSpace(vp.ExistingRelPaths[episode])
			}
		}
	} else {
		if sub.EpisodePriority != nil {
			if p, ok := sub.EpisodePriority[epKey]; ok && p > 0 {
				fallback = p
			}
		}
		if fallback == 0 && (episode == 0 || len(sub.EpisodePriority) == 0) {
			fallback = sub.CurrentPriority
		}
		if sub.ExistingRelPaths != nil {
			relPath = strings.TrimSpace(sub.ExistingRelPaths[episode])
		}
	}

	if c.deps.StrmStore == nil || c.deps.Filter == nil || relPath == "" {
		return fallback, 0, false
	}

	mi, err := c.deps.StrmStore.GetStrmMediaInfoByRelPath(ctx, relPath)
	if err != nil || mi == nil || mi.ProbeStatus != "ready" {
		return fallback, 0, false
	}

	// 将真实 MediaInfo 流 + 外挂字幕状态转换为标准 ParsedMedia，直接交给同一套 L1-L3 引擎精准打分
	realParsed := synthesizeParsedFromRealMediaInfo(mi, relPath)
	if c.deps.SubChecker != nil {
		hasCN, hasEff := c.deps.SubChecker(ctx, relPath)
		if hasCN {
			realParsed.SubtitleTags = appendUniqueStr(realParsed.SubtitleTags, "中字")
			realParsed.Negated.NoChineseSub = false
		}
		if hasEff {
			realParsed.SubtitleTags = appendUniqueStr(realParsed.SubtitleTags, "特效字幕")
			realParsed.Negated.NoEffectSub = false
		}
	}

	syntheticTor := &domain.TorrentInfo{
		Title:                relPath,
		Description:          buildSyntheticMediaInfoDescription(realParsed),
		Size:                 mi.FileSize,
		Seeders:              9999,
		DownloadVolumeFactor: 0,
		HitAndRun:            false,
	}
	dec, err := c.evaluateSubFilter(ctx, sub, sub, profileName, sub.BestVersion, realParsed, syntheticTor)
	if err != nil || dec == nil || !dec.Passed {
		return fallback, 0, false
	}
	return dec.EncodedPriority, dec.L3Score, true
}

// evaluateSubFilter 统一订阅链路与基线评估的 L1-L3 过滤入口：
// 优先通过 MediaAwareTorrentFilter 携带媒体类型、二级分类与全局/版本规则组列表，实现前置门禁自动串联与多分类路由。
func (c *SubscribeChain) evaluateSubFilter(
	ctx context.Context,
	sub *SubscribeRecord,
	effSub *SubscribeRecord,
	profileName string,
	bestVersion bool,
	parsed *domain.ParsedMedia,
	tor *domain.TorrentInfo,
) (*domain.FilterDecision, error) {
	if c == nil || c.deps.Filter == nil {
		return nil, nil
	}
	if ma, ok := c.deps.Filter.(domain.MediaAwareTorrentFilter); ok && sub != nil {
		var ordered []string
		if effSub != nil && len(effSub.FilterGroups) > 0 {
			ordered = append([]string(nil), effSub.FilterGroups...)
		} else if len(sub.FilterGroups) > 0 {
			ordered = append([]string(nil), sub.FilterGroups...)
		}
		targetProfile := strings.TrimSpace(profileName)
		if len(ordered) > 1 {
			targetProfile = ""
		}
		scene := "subscribe"
		if bestVersion {
			scene = "best_version"
		}
		return ma.EvaluateForMedia(ctx, targetProfile, domain.FilterMediaContext{
			MediaType:        sub.Type,
			Category:         strings.TrimSpace(sub.MediaCategory),
			OrderedRuleNames: ordered,
			Scene:            scene,
		}, parsed, tor)
	}
	return c.deps.Filter.Evaluate(ctx, profileName, parsed, tor)
}

func synthesizeParsedFromRealMediaInfo(mi *domain.StrmMediaInfo, relPath string) *domain.ParsedMedia {
	pm := &domain.ParsedMedia{
		IsFile:       true,
		OrgString:    relPath,
		DynamicRange: mi.VideoRange,
		DVProfile:    mi.DVProfile,
		ResourceType: "WEB-DL",
	}
	if strings.Contains(strings.ToUpper(relPath), "REMUX") {
		pm.ResourceType = "REMUX"
	} else if strings.Contains(strings.ToUpper(relPath), "BLURAY") || strings.Contains(strings.ToUpper(relPath), "BDRIP") {
		pm.ResourceType = "BluRay"
	}

	hasChineseSub := false
	hasEffectSub := false
	for _, s := range mi.Streams {
		switch strings.ToLower(s.Type) {
		case "video":
			switch {
			case s.Height >= 2000 || s.Width >= 3800:
				pm.ResourcePix = "2160p"
			case s.Height >= 1000 || s.Width >= 1900:
				pm.ResourcePix = "1080p"
			case s.Height >= 700:
				pm.ResourcePix = "720p"
			}
			if pm.VideoEncode == "" && s.Codec != "" {
				pm.VideoEncode = strings.ToUpper(s.Codec)
			}
			if s.DVProfile > 0 && pm.DVProfile == "" {
				pm.DVProfile = fmt.Sprintf("DVP%d", s.DVProfile)
				pm.DynamicRange = "DoVi"
				pm.ResourceEffect = "DV"
			} else if s.VideoRange != "" && pm.DynamicRange == "" {
				pm.DynamicRange = s.VideoRange
				pm.ResourceEffect = s.VideoRange
			}
		case "audio":
			lang := strings.ToLower(s.Language + " " + s.Title + " " + s.DisplayTitle)
			if strings.Contains(lang, "chi") || strings.Contains(lang, "zho") || strings.Contains(lang, "cmn") || strings.Contains(lang, "国语") || strings.Contains(lang, "mandarin") {
				pm.AudioTags = appendUniqueStr(pm.AudioTags, "国语")
			}
			if strings.Contains(lang, "yue") || strings.Contains(lang, "cantonese") || strings.Contains(lang, "粤语") {
				pm.AudioTags = appendUniqueStr(pm.AudioTags, "粤语")
			}
			if strings.Contains(strings.ToLower(s.Codec+" "+s.Title+" "+s.Profile), "atmos") {
				pm.AudioTags = appendUniqueStr(pm.AudioTags, "Atmos")
			}
			if pm.AudioEncode == "" && s.Codec != "" {
				pm.AudioEncode = strings.ToUpper(s.Codec)
			}
		case "subtitle":
			lang := strings.ToLower(s.Language + " " + s.Title + " " + s.DisplayTitle)
			if strings.Contains(lang, "chi") || strings.Contains(lang, "zho") || strings.Contains(lang, "chs") || strings.Contains(lang, "cht") || strings.Contains(lang, "中") {
				hasChineseSub = true
				pm.SubtitleTags = appendUniqueStr(pm.SubtitleTags, "中字")
			}
			if strings.EqualFold(s.Codec, "ass") || strings.EqualFold(s.Codec, "ssa") || strings.Contains(lang, "特效") {
				hasEffectSub = true
				pm.SubtitleTags = appendUniqueStr(pm.SubtitleTags, "特效字幕")
			}
		}
	}
	if !hasChineseSub {
		pm.Negated.NoChineseSub = true
	}
	if !hasEffectSub {
		pm.Negated.NoEffectSub = true
	}
	return pm
}

// buildSyntheticMediaInfoDescription 将 ffprobe/外挂字幕合成的真实流特征拼接为标准描述，
// 确保 L2/L3 引擎与 ClassifyDVProfile 精准识别真实杜比视界 Profile、HDR、音轨与中字/特效字幕特征。
func buildSyntheticMediaInfoDescription(pm *domain.ParsedMedia) string {
	if pm == nil {
		return ""
	}
	var parts []string
	if pm.ResourcePix != "" {
		parts = append(parts, pm.ResourcePix)
	}
	if pm.ResourceType != "" {
		parts = append(parts, pm.ResourceType)
	}
	switch strings.ToUpper(strings.TrimSpace(pm.DVProfile)) {
	case "DVP8", "8":
		parts = append(parts, "DV P8 HDR10")
	case "DVP7", "7":
		parts = append(parts, "DV P7")
	case "DVP5", "5":
		parts = append(parts, "DV P5")
	default:
		if pm.DynamicRange != "" {
			parts = append(parts, pm.DynamicRange)
		}
	}
	parts = append(parts, pm.AudioTags...)
	parts = append(parts, pm.SubtitleTags...)
	return strings.Join(parts, " ")
}

// effectiveVersionPlan 描述单个版本（或单版本模式下的默认版本）在本轮搜索中的生效参数与运行态视图。
type effectiveVersionPlan struct {
	VersionID       string
	RuleName        string
	MultiVersion    bool
	EffectiveSub    *SubscribeRecord
	ProfileName     string
	Sites           []int64
	Downloader      string
	SavePath        string
	BestVersion     bool
	BestVersionFull bool
	HoldForBest     bool
	UpgradeMinDelta int
	MissingSet      map[int]bool
	CompletedSet    map[int]bool
}

// ExecuteSubscribeSearch 对指定订阅执行单轮核心匹配、多版本并行洗版比对、全季包折叠、在途占坑锁、首次下载回填与决策追踪卡持久化。
// 若 providedCandidates 不为空则直接对传入候选（例如 RSS 增量直推）执行匹配，否则调用 SearchChain 跨站搜索。
func (c *SubscribeChain) ExecuteSubscribeSearch(
	ctx context.Context,
	subID int64,
	trigger string,
	providedCandidates []indexer.SearchResultItem,
) (*DecisionRoundSummary, error) {
	if c.deps.Repo == nil {
		return nil, errors.New("SubscribeRepository 未装配")
	}

	startAt := time.Now()

	// 严格遵循「全局字典锁 -> 单订阅锁」并在写前 Rebase 最新行
	unlock, err := c.deps.SubLock.Acquire(ctx, subID)
	if err != nil {
		return nil, err
	}
	defer unlock()

	sub, err := c.deps.Repo.GetSubscribe(ctx, subID)
	if err != nil || sub == nil {
		return nil, fmt.Errorf("加载订阅 %d 失败: %w", subID, err)
	}

	// 保存初始用户配置快照，用于写前 Rebase 时防止陈旧快照覆写并发 PUT 更新
	initSnap := cloneSubscribeUserSnapshot(sub)
	initialState := sub.State

	// 幂等保护：避免异步 immediate 首搜与 5 分钟定时 new_sub 并发重复搜索；尊重用户暂停态
	if trigger == "new_sub" && sub.State != SubscribeStateNew {
		if c.deps.Logger != nil {
			c.deps.Logger.DebugContext(ctx, "跳过重复新建订阅搜索", "sub_id", sub.ID, "name", sub.Name, "state", sub.State, "trigger", trigger)
		}
		return &DecisionRoundSummary{
			Trigger:    trigger,
			Timestamp:  c.deps.NowFunc().UTC(),
			SkipReason: "订阅已完成首搜或非新建态，跳过重复新增搜索",
		}, nil
	}
	if trigger != "manual" && (sub.State == SubscribeStatePaused || sub.State == SubscribeStatePending) {
		if c.deps.Logger != nil {
			c.deps.Logger.DebugContext(ctx, "订阅处于暂停或待定态，跳过搜索", "sub_id", sub.ID, "name", sub.Name, "state", sub.State, "trigger", trigger)
		}
		return &DecisionRoundSummary{
			Trigger:    trigger,
			Timestamp:  c.deps.NowFunc().UTC(),
			SkipReason: "订阅处于暂停或待定态",
		}, nil
	}

	if c.deps.Logger != nil {
		c.deps.Logger.DebugContext(ctx, "开始订阅搜索匹配",
			"sub_id", sub.ID,
			"name", sub.Name,
			"season", sub.Season,
			"trigger", trigger,
			"lack_episode", sub.LackEpisode,
		)
	}

	now := c.deps.NowFunc().UTC()
	round := &DecisionRoundSummary{
		RoundID:   fmt.Sprintf("%s-%d", trigger, now.UnixNano()),
		Trigger:   trigger,
		Timestamp: now,
	}

	// 0. 媒体库实时查重与缺集对齐（严格遵守 SkipLibraryCheck 开关，彻底杜绝库里已有电影/集数被重复下载）
	if !sub.SkipLibraryCheck && c.deps.LibraryChecker != nil {
		changed, alreadyComplete := c.applyLibraryPresenceToSub(ctx, sub)
		if alreadyComplete {
			allCollected, wantHold, wantKeepBest, topTierReached := c.evaluateCollectionCompletion(ctx, sub)
			if allCollected && !wantHold && (!wantKeepBest || topTierReached) {
				_ = c.deps.Repo.ArchiveSubscribe(ctx, sub)
				if c.deps.Events != nil {
					c.deps.Events.Publish(ctx, domain.EventSubscribeComplete, sub)
				}
				if c.deps.Logger != nil {
					c.deps.Logger.InfoContext(ctx, "媒体库已存在完整资源，订阅自动归档并跳过重复下载",
						"sub_id", sub.ID,
						"name", sub.Name,
						"type", string(sub.Type),
						"season", sub.Season,
						"trigger", trigger,
					)
				}
				round.SkipReason = "媒体库中已存在完整电影或全季剧集，已自动完成归档"
				return round, nil
			}
			if changed {
				_ = c.rebaseAndSaveWithSnapshotLocked(ctx, sub, initSnap, nil)
			}
			// 非洗版且已无缺集（无版本规则或单条启用非洗版规则均已集齐），跳过本轮搜索与下载
			_, _, isSingleNonBest := singleEnabledNonBestVersionRule(sub)
			if !sub.BestVersion && sub.State != SubscribeStateHold && !hasEnabledBestVersionRule(sub) && (len(sub.VersionRules) == 0 || isSingleNonBest) {
				round.SkipReason = "媒体库已覆盖全部订阅集数，跳过重复搜索与下载"
				return round, nil
			}
		} else if changed {
			_ = c.rebaseAndSaveWithSnapshotLocked(ctx, sub, initSnap, nil)
			if c.deps.Logger != nil {
				c.deps.Logger.InfoContext(ctx, "已对照媒体库同步订阅缺集状态",
					"sub_id", sub.ID,
					"name", sub.Name,
					"season", sub.Season,
					"completed_count", len(sub.CompletedEpisodes),
					"lack_episode", sub.LackEpisode,
				)
			}
		}
	}

	targetEpisodes := getEffectiveMissingEpisodes(sub)
	versionPlans := buildEffectiveVersionPlans(sub, targetEpisodes)
	isMultiVersion := len(sub.VersionRules) > 0

	profileName := ""
	if len(sub.FilterGroups) == 1 {
		profileName = sub.FilterGroups[0]
	}

	// 拉取候选列表（若外部未提供则走 SearchChain）
	candidates := providedCandidates
	var extraTitleAliases []string
	if candidates == nil && c.deps.SearchChain != nil {
		seasonCopy := sub.Season
		var seasonPtr *int
		if sub.Type == domain.MediaTypeTV && (seasonCopy > 0 || isExplicitSpecialSeason(sub)) {
			seasonPtr = &seasonCopy
		}
		siteIDs := collectEffectiveSearchSiteIDs(ctx, sub, versionPlans, c.deps.DefaultSiteIDs)
		searchMedia := &domain.MediaInfo{
			Type:     sub.Type,
			Category: strings.TrimSpace(sub.MediaCategory),
			Title:    sub.Name,
			Year:     sub.Year,
			TMDBID:   sub.TMDBID,
			IMDBID:   sub.IMDBID,
		}
		// 补全英文名 / 原名 / IMDbID / 二级分类，确保 PT 站英文种子标题能准确检索并自动路由分类规则组
		if c.deps.MediaChain != nil && sub.TMDBID > 0 {
			dCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
			if detail, derr := c.deps.MediaChain.GetDetail(dCtx, "tmdb", strconv.Itoa(sub.TMDBID), sub.Type); derr == nil && detail != nil {
				if detail.EnTitle != "" {
					searchMedia.EnTitle = detail.EnTitle
					extraTitleAliases = append(extraTitleAliases, detail.EnTitle)
				}
				if detail.OriginalTitle != "" {
					searchMedia.OriginalTitle = detail.OriginalTitle
					extraTitleAliases = append(extraTitleAliases, detail.OriginalTitle)
				}
				if searchMedia.Category == "" && strings.TrimSpace(detail.Category) != "" {
					searchMedia.Category = strings.TrimSpace(detail.Category)
					if strings.TrimSpace(sub.MediaCategory) == "" {
						sub.MediaCategory = searchMedia.Category
					}
				}
				if searchMedia.IMDBID == "" && detail.IMDBID != "" {
					searchMedia.IMDBID = detail.IMDBID
					if sub.IMDBID == "" {
						sub.IMDBID = detail.IMDBID
					}
				}
				if detail.Extra != nil {
					searchMedia.Extra = detail.Extra
				}
			}
			cancel()
		}
		searchParams := SearchChainParams{
			Keywords:           buildSubscribeKeywords(sub),
			MediaType:          sub.Type,
			MediaCategory:      searchMedia.Category,
			Season:             seasonPtr,
			SiteIDs:            siteIDs,
			FilterProfileName:  profileName,
			FilterProfileNames: sub.FilterGroups,
			DisableFilter:      isMultiVersion, // 多版本订阅由各版本规则独立执行 L1-L3 过滤
			SearchIMDBID:       sub.SearchIMDBID,
			Media:              searchMedia,
		}
		candidates, err = c.deps.SearchChain.SearchStream(ctx, searchParams, nil)
		if err != nil {
			if c.deps.Logger != nil {
				c.deps.Logger.WarnContext(ctx, "订阅跨站搜索失败",
					"sub_id", sub.ID,
					"name", sub.Name,
					"season", sub.Season,
					"trigger", trigger,
					"reason", err.Error(),
					"span_ms", time.Since(startAt).Milliseconds(),
				)
			}
			return nil, err
		}
	}
	round.TotalFound = len(candidates)

	// 预先统一解析候选，避免多版本重复词法识别与重复黑名单查询
	type preEvaluatedCand struct {
		idx         int
		item        indexer.SearchResultItem
		fp          string
		blacklisted bool
		parsed      *domain.ParsedMedia
	}
	preCands := make([]preEvaluatedCand, len(candidates))
	hasSubCustomWords := strings.TrimSpace(sub.CustomWords) != ""
	for idx, cand := range candidates {
		fp := TorrentFingerprint(cand.Torrent)
		blacklisted, _ := c.deps.Repo.IsDownloadBlacklisted(ctx, fp, now)
		parsed := cand.Parsed
		if !blacklisted && c.deps.Recognizer != nil && (parsed == nil || hasSubCustomWords) {
			parsed = c.parseCandidate(ctx, cand.Torrent, sub)
		}
		preCands[idx] = preEvaluatedCand{
			idx:         idx,
			item:        cand,
			fp:          fp,
			blacklisted: blacklisted,
			parsed:      parsed,
		}
	}

	type evaluatedCand struct {
		candIdx         int
		item            indexer.SearchResultItem
		parsed          *domain.ParsedMedia
		decision        *domain.FilterDecision
		episodes        []int
		isSeasonPack    bool
		fingerprint     string
		candidateID     string
		existingEncoded int
		isUpgrade       bool
	}

	// 候选唯一维度统计口径：多版本循环下同一物理候选 pc.idx 仅按最高优先级归宿计数一次，
	// 严格保证 selected + rejected_l1 + rejected_blacklist + covered_* + delta_insufficient + folded <= total_found。
	bestOutcome := make([]string, len(preCands))
	outcomeRank := func(o string) int {
		switch o {
		case "selected":
			return 7
		case "folded_by_pack":
			return 6
		case "rejected_inflight":
			return 5
		case "rejected_delta":
			return 4
		case "rejected_existing":
			return 3
		case "rejected_blacklisted":
			return 2
		case "rejected_variant", "rejected_l1":
			return 1
		default:
			return 0
		}
	}
	recordCandOutcome := func(idx int, outcome string) {
		if idx < 0 || idx >= len(bestOutcome) {
			return
		}
		if outcomeRank(outcome) > outcomeRank(bestOutcome[idx]) {
			bestOutcome[idx] = outcome
		}
	}

	// 同轮跨版本物理同种防重：同一物理种子对同一 (downloader + save_path) 绝不重复推送给下载器
	dispatchedDest := make(map[string]bool)
	// 本轮二次同作品身份消歧缓存：按 (cn, en, year, type, season) 去重，避免同名多清晰度重复调用 TMDB
	disambigCache := make(map[string]*domain.MediaInfo)
	// 本轮截断副标题按需详情页回查配额与去重缓存（最多回查 8 个已过基础过滤的模糊候选，防止批量触发站点限流）
	detailSubRefetched := make(map[string]string)
	detailSubFetchCount := 0

	for _, vp := range versionPlans {
		effSub := vp.EffectiveSub
		var qualified []evaluatedCand

		for _, pc := range preCands {
			cand := pc.item
			candID := fmt.Sprintf("c%d-%s", pc.idx, shortHash(pc.fp))
			if vp.MultiVersion {
				candID = fmt.Sprintf("%s-c%d-%s", vp.VersionID, pc.idx, shortHash(pc.fp))
			}
			c.rememberRawCandidateURL(sub.ID, candID, cand.Torrent.Enclosure, cand.Torrent.PageURL)
			rec := CandidateDecisionRecord{
				CandidateID: candID,
				Title:       cand.Torrent.Title,
				Description: cand.Torrent.Description,
				SiteName:    cand.Torrent.SiteName,
				SiteDomain:  cand.Torrent.SiteDomain,
				Enclosure:   cand.Torrent.Enclosure,
				PageURL:     cand.Torrent.PageURL,
				InfoHash:    cand.Torrent.InfoHash,
				Size:        cand.Torrent.Size,
				Seeders:     cand.Torrent.Seeders,
			}
			if vp.MultiVersion {
				rec.VersionID = vp.VersionID
			}

			// 1. 升级 5：检查 downloadfailure 坏种/死种黑名单
			if pc.blacklisted {
				rec.Outcome = "rejected_blacklisted"
				rec.Reason = "命中 downloadfailure 坏种/死种冷却黑名单"
				recordCandOutcome(pc.idx, rec.Outcome)
				round.Candidates = append(round.Candidates, rec)
				continue
			}

			// 1.5 版本级站点白名单校验
			if len(vp.Sites) > 0 && cand.Torrent.SiteID > 0 && !containsInt64(vp.Sites, cand.Torrent.SiteID) {
				rec.Outcome = "rejected_l1"
				rec.Reason = fmt.Sprintf("站点 %d 不在版本 %s 允许白名单中", cand.Torrent.SiteID, vp.VersionID)
				recordCandOutcome(pc.idx, rec.Outcome)
				round.Candidates = append(round.Candidates, rec)
				continue
			}

			parsed := c.normalizeSelfTitleVariant(ctx, effSub, cand.Torrent, pc.parsed, extraTitleAliases)

			// 2. 正片 / 衍生变体双轨校验
			if parsed != nil && !isVariantAllowed(effSub, parsed.ContentVariant) {
				rec.Outcome = "rejected_variant"
				rec.Reason = fmt.Sprintf("衍生内容变体 %q 未在订阅允许白名单中", parsed.ContentVariant)
				recordCandOutcome(pc.idx, rec.Outcome)
				round.Candidates = append(round.Candidates, rec)
				continue
			}

			// 3. 订阅/版本级季号校验、非视频/跨类型/电影年份拦截与过滤正则（排除 / 制作组 / 包含 / 质量 / 分辨率 / 特效）
			if okSub, rejectMsg := matchSubscribeFilters(effSub, cand.Torrent, parsed); !okSub {
				rec.Outcome = "rejected_l1"
				rec.Reason = rejectMsg
				recordCandOutcome(pc.idx, rec.Outcome)
				round.Candidates = append(round.Candidates, rec)
				continue
			}

			// 3.5 原版 Neo 同款「二次识别同作品身份消歧」：当候选仅靠副标题/别名/英文短词命中或一侧缺年份时，
			//     调用 MediaChain 核对真实作品身份，明确识别为另一部作品（不同 TMDBID/类型/年份）立即拦截。
			if okSame, rejectMsg := c.verifyCandidateSameWork(ctx, effSub, cand.Torrent, parsed, extraTitleAliases, disambigCache); !okSame {
				rec.Outcome = "rejected_l1"
				rec.Reason = rejectMsg
				recordCandOutcome(pc.idx, rec.Outcome)
				round.Candidates = append(round.Candidates, rec)
				continue
			}

			// 4. L1 + L2 + L3 规则引擎评估（多版本下强制按各自版本 Profile 重新打分）
			// 若上游 SearchStream 已按衍生变体在 L1 拦截而订阅配置允许该变体（或剧名自含变体词修正为正片），强制重评
			var dec *domain.FilterDecision
			if !vp.MultiVersion {
				needReevalForVariant := cand.Decision != nil && !cand.Decision.Passed &&
					parsed != nil && (parsed.ContentVariant != domain.VariantMain ||
					(cand.Parsed != nil && cand.Parsed.ContentVariant != domain.VariantMain))
				if !needReevalForVariant {
					dec = cand.Decision
				}
			}
			if dec == nil && c.deps.Filter != nil {
				evalParsed := parsed
				// 若订阅级变体白名单已显式放行该衍生变体，评估规则组时视为正片以避免通用规则组二次误杀
				if parsed != nil && parsed.ContentVariant != domain.VariantMain {
					cp := *parsed
					cp.ContentVariant = domain.VariantMain
					evalParsed = &cp
				}
				dec, _ = c.evaluateSubFilter(ctx, sub, effSub, vp.ProfileName, vp.BestVersion, evalParsed, &cand.Torrent)
			}
			if dec != nil {
				rec.TierName = dec.TierName
				rec.L3Score = dec.L3Score
				rec.EncodedPriority = dec.EncodedPriority
				rec.Traces = dec.Traces
				if !dec.Passed {
					rec.Outcome = "rejected_l1"
					rec.Reason = firstNonEmptyStr(dec.RejectReason, "未通过 L1/L2 过滤门槛")
					recordCandOutcome(pc.idx, rec.Outcome)
					round.Candidates = append(round.Candidates, rec)
					continue
				}
			} else {
				dec = &domain.FilterDecision{Passed: true, TierCount: 1, TierIndex: 0, EncodedPriority: 2500}
				rec.EncodedPriority = dec.EncodedPriority
			}

			// 4.5 截断副标题按需详情回查（解决彩虹岛等站点 torrents.php 列表页服务端硬截断 `..` 丢失 `| 第18集 |`）：
			// 仅对已通过 L1-L3 过滤、未抽出明确集号且副标题末尾带截断省略号的剧集候选按需补抓详情页完整副标题并重新解析。
			if effSub.Type == domain.MediaTypeTV && c.deps.DetailSubtitleFetcher != nil &&
				parsed != nil && parsed.BeginEpisode == nil && len(parsed.EpisodeList) == 0 && parsed.TotalEpisode == 0 &&
				indexer.LooksTruncatedSubtitle(cand.Torrent.Description) && strings.TrimSpace(cand.Torrent.PageURL) != "" {
				pageKey := strings.TrimSpace(cand.Torrent.PageURL)
				fullSub, cached := detailSubRefetched[pageKey]
				if !cached && detailSubFetchCount < 8 {
					detailSubFetchCount++
					if fetched, ferr := c.deps.DetailSubtitleFetcher(ctx, cand.Torrent); ferr == nil {
						fullSub = strings.TrimSpace(fetched)
					}
					detailSubRefetched[pageKey] = fullSub
				}
				if fullSub != "" && fullSub != cand.Torrent.Description {
					cand.Torrent.Description = fullSub
					rec.Description = fullSub
					if c.deps.Recognizer != nil {
						if reparsed := c.parseCandidate(ctx, cand.Torrent, effSub); reparsed != nil {
							parsed = c.normalizeSelfTitleVariant(ctx, effSub, cand.Torrent, reparsed, extraTitleAliases)
							if okSub2, rejectMsg2 := matchSubscribeFilters(effSub, cand.Torrent, parsed); !okSub2 {
								rec.Outcome = "rejected_l1"
								rec.Reason = rejectMsg2
								recordCandOutcome(pc.idx, rec.Outcome)
								round.Candidates = append(round.Candidates, rec)
								continue
							}
						}
					}
				}
			}

			// 5. 提取覆盖集数（自动应用 EpisodeOffset 集数偏移）与是否全季包
			eps, isPack := extractCandidateEpisodesForTorrent(effSub, cand.Torrent, parsed)
			rec.Episodes = eps
			rec.IsSeasonPack = isPack
			if len(eps) == 0 {
				rec.Outcome = "rejected_existing"
				if isImplausibleSeasonPackCandidate(effSub, cand.Torrent, parsed) {
					rec.Reason = "无明确集号且均集体积与整季集数不符，拒绝盲目全季展开（防单集误判整季）"
				} else {
					rec.Reason = "偏移映射后无有效目标集号"
				}
				recordCandOutcome(pc.idx, rec.Outcome)
				round.Candidates = append(round.Candidates, rec)
				continue
			}

			// 只洗全集整包开关 (best_version_full)
			if effSub.Type == domain.MediaTypeTV && vp.BestVersion && vp.BestVersionFull && len(vp.MissingSet) == 0 && !isPack {
				rec.Outcome = "rejected_existing"
				rec.Reason = "仅洗全集整包模式，跳过零散单集"
				recordCandOutcome(pc.idx, rec.Outcome)
				round.Candidates = append(round.Candidates, rec)
				continue
			}

			// 6. 检查每集相对「起播集 / 未播护栏 / 在途占坑锁 / 真实 MediaInfo 基线」是否可下或可洗版
			upgradeDelta := vp.UpgradeMinDelta
			if upgradeDelta <= 0 {
				upgradeDelta = 10
			}
			startEp := effSub.StartEpisode
			if startEp <= 0 {
				startEp = 1
			}

			needDownload := false
			isUpgrade := false
			rejectOutcome := ""
			rejectReason := ""
			maxExisting := 0

			for _, ep := range eps {
				// 起播集护栏：低于 start_episode 的历史旧集不补下、不误触发洗版
				if effSub.Type == domain.MediaTypeTV && ep > 0 && ep < startEp && !vp.MissingSet[ep] && !vp.CompletedSet[ep] {
					if rejectOutcome == "" {
						rejectOutcome = "rejected_existing"
						rejectReason = fmt.Sprintf("第 %d 集低于订阅起播集（从第 %d 集起追）", ep, startEp)
					}
					continue
				}

				isMissing := vp.MissingSet[ep] || (effSub.Type == domain.MediaTypeMovie && len(vp.CompletedSet) == 0)
				isCompleted := vp.CompletedSet[ep] || (effSub.Type == domain.MediaTypeMovie && len(vp.CompletedSet) > 0)

				// 6a. 检查在途下载占坑锁（升级 4，按版本严格隔离）
				leaseKey := EpisodeLeaseKey{SubscribeID: sub.ID, Season: sub.Season, Episode: ep, VersionID: vp.VersionID}
				if lease, hasLease := c.getActiveLease(leaseKey, now); hasLease {
					if !domain.ShouldUpgrade(*dec, lease.EncodedPriority, upgradeDelta) {
						rejectOutcome = "rejected_inflight"
						rejectReason = fmt.Sprintf("第 %d 集已有更高或相近优先级在途下载 (%s)", ep, lease.TorrentTitle)
						continue
					}
					needDownload = true
					isUpgrade = true
					continue
				}

				if isMissing {
					needDownload = true
					continue
				}

				// 若既不在缺失集也不在已完成集（例如超出总集数或已跳过），且非全季包内已完成洗版，绝不误把 0 基线当洗版
				if !isCompleted && effSub.Type == domain.MediaTypeTV {
					if rejectOutcome == "" {
						rejectOutcome = "rejected_existing"
						rejectReason = fmt.Sprintf("第 %d 集不在当前订阅缺集或已入库集合内", ep)
					}
					continue
				}

				// 6b. 已入库集：未开洗版跳过；开启洗版则采用升级 1 真实 MediaInfo 基线比对
				if !vp.BestVersion && sub.State != SubscribeStateHold && !vp.HoldForBest {
					rejectOutcome = "rejected_existing"
					rejectReason = fmt.Sprintf("第 %d 集已入库且未开启洗版", ep)
					continue
				}
				existingEncoded, _, _ := c.EvaluateExistingMediaBaselineForVersion(ctx, sub, vp.VersionID, vp.ProfileName, ep)
				if existingEncoded > maxExisting {
					maxExisting = existingEncoded
				}
				if domain.ShouldUpgrade(*dec, existingEncoded, upgradeDelta) {
					needDownload = true
					isUpgrade = true
				} else {
					rejectOutcome = "rejected_delta"
					rejectReason = fmt.Sprintf("相对真实已入库基线 (%d) 档位不足或同档分差小于 %d", existingEncoded, upgradeDelta)
				}
			}

			rec.ExistingScore = maxExisting
			if !needDownload {
				rec.Outcome = firstNonEmptyStr(rejectOutcome, "rejected_existing")
				rec.Reason = firstNonEmptyStr(rejectReason, "已被已入库或在途任务覆盖")
				recordCandOutcome(pc.idx, rec.Outcome)
				round.Candidates = append(round.Candidates, rec)
				continue
			}

			qualified = append(qualified, evaluatedCand{
				candIdx:         pc.idx,
				item:            cand,
				parsed:          parsed,
				decision:        dec,
				episodes:        eps,
				isSeasonPack:    isPack,
				fingerprint:     pc.fp,
				candidateID:     candID,
				existingEncoded: maxExisting,
				isUpgrade:       isUpgrade,
			})
		}

		// 按 EncodedPriority 降序、全季包优先、做种数降序排序
		sort.SliceStable(qualified, func(i, j int) bool {
			if qualified[i].decision.EncodedPriority != qualified[j].decision.EncodedPriority {
				return qualified[i].decision.EncodedPriority > qualified[j].decision.EncodedPriority
			}
			if qualified[i].isSeasonPack != qualified[j].isSeasonPack {
				return qualified[i].isSeasonPack
			}
			return qualified[i].item.Torrent.Seeders > qualified[j].item.Torrent.Seeders
		})

		// 升级 3：全季包折叠——若同轮存在高分全季包，自动抑制同轮零散单集重复下载
		var selected []evaluatedCand
		var chosenPack *evaluatedCand
		for i := range qualified {
			if qualified[i].isSeasonPack {
				chosenPack = &qualified[i]
				break
			}
		}
		if chosenPack != nil {
			selected = append(selected, *chosenPack)
			round.SeasonPackUsed = true
			for _, q := range qualified {
				if q.candidateID == chosenPack.candidateID {
					continue
				}
				recordCandOutcome(q.candIdx, "folded_by_pack")
				reason := fmt.Sprintf("已由同轮高分全季完整包 (%s) 折叠覆盖", chosenPack.item.Torrent.Title)
				if q.isSeasonPack {
					reason = fmt.Sprintf("已由同轮更高分全季完整包 (%s) 替代", chosenPack.item.Torrent.Title)
				}
				foldedRec := buildCandidateDecisionRecord(
					q.candidateID, vp, q.item.Torrent, q.episodes, q.isSeasonPack,
					"folded_by_pack", reason, q.decision, 0,
				)
				round.Candidates = append(round.Candidates, foldedRec)
			}
		} else {
			// 单集按集号去重，每集仅选最高优先级的 1 个候选，杜绝同轮同集双下
			claimedEp := make(map[int]bool)
			for _, q := range qualified {
				coversNew := false
				for _, ep := range q.episodes {
					if !claimedEp[ep] {
						coversNew = true
						break
					}
				}
				if !coversNew {
					recordCandOutcome(q.candIdx, "rejected_inflight")
					dupRec := buildCandidateDecisionRecord(
						q.candidateID, vp, q.item.Torrent, q.episodes, q.isSeasonPack,
						"rejected_inflight", "同轮已被更高优先级候选覆盖", q.decision, 0,
					)
					round.Candidates = append(round.Candidates, dupRec)
					continue
				}
				for _, ep := range q.episodes {
					claimedEp[ep] = true
				}
				selected = append(selected, q)
			}

			// 推送下载器前先做同轮多集包覆盖折叠：若某多集范围包涵盖了已选小范围/单集（同档或更低档）的全部目标集数，
			// 则在定案阶段折叠淘汰冗余单集，杜绝先推送 qB 再取消抖动及 SelectedCount 虚高。
			if len(selected) > 1 {
				foldedIdx := make(map[int]string) // selected slice index -> covering pack title
				// 先按覆盖目标集数降序，优先让大合集包充当覆盖者
				order := make([]int, len(selected))
				for i := range selected {
					order[i] = i
				}
				sort.SliceStable(order, func(a, b int) bool {
					return len(selected[order[a]].episodes) > len(selected[order[b]].episodes)
				})
				for _, pIdx := range order {
					if _, alreadyFolded := foldedIdx[pIdx]; alreadyFolded {
						continue
					}
					pack := selected[pIdx]
					if len(pack.episodes) < 2 {
						continue
					}
					packEpSet := make(map[int]bool, len(pack.episodes))
					for _, ep := range pack.episodes {
						packEpSet[ep] = true
					}
					for sIdx, small := range selected {
						if sIdx == pIdx {
							continue
						}
						if _, already := foldedIdx[sIdx]; already {
							continue
						}
						if len(small.episodes) == 0 || len(small.episodes) >= len(pack.episodes) {
							continue
						}
						// 若单集/小包属于明显更高品质档位，不因同轮合集被折叠
						if small.decision != nil && pack.decision != nil && small.decision.TierIndex < pack.decision.TierIndex {
							continue
						}
						allCovered := true
						for _, ep := range small.episodes {
							if !packEpSet[ep] {
								allCovered = false
								break
							}
						}
						if allCovered {
							foldedIdx[sIdx] = pack.item.Torrent.Title
						}
					}
				}
				if len(foldedIdx) > 0 {
					filtered := make([]evaluatedCand, 0, len(selected)-len(foldedIdx))
					for i, s := range selected {
						if coverTitle, folded := foldedIdx[i]; folded {
							recordCandOutcome(s.candIdx, "folded_by_pack")
							foldedRec := buildCandidateDecisionRecord(
								s.candidateID, vp, s.item.Torrent, s.episodes, s.isSeasonPack,
								"folded_by_pack", fmt.Sprintf("已由同轮多集覆盖合集 (%s) 折叠，未推入下载器", coverTitle), s.decision, 0,
							)
							round.Candidates = append(round.Candidates, foldedRec)
							continue
						}
						filtered = append(filtered, s)
					}
					selected = filtered
				}
			}
		}

		roundDispatchedHashes := make(map[string]bool)
		// 推送下载 + 建立在途占坑锁 + 抢占取消旧在途 + 压制者@官组自动回填
		for _, sel := range selected {
			destKey := sel.fingerprint + "|" + strings.TrimSpace(vp.Downloader) + "|" + strings.TrimSpace(vp.SavePath)
			if dispatchedDest[destKey] {
				dupRec := buildCandidateDecisionRecord(
					sel.candidateID, vp, sel.item.Torrent, sel.episodes, sel.isSeasonPack,
					"rejected_inflight", "同轮相同种子已推送至同下载目标，避免重复添加", sel.decision, 0,
				)
				recordCandOutcome(sel.candIdx, dupRec.Outcome)
				round.Candidates = append(round.Candidates, dupRec)
				continue
			}

			// 若正在抢占跨轮旧在途租约，先取消旧下载任务防双下（跳过同轮刚选中任务，且仅在满足升级门槛时取消）
			c.cancelSupersededLeases(ctx, sub, vp.VersionID, sel.episodes, sel.item.Torrent.Title, sel.decision, vp.UpgradeMinDelta, roundDispatchedHashes)

			dispatchSub := sub
			if vp.Downloader != sub.Downloader || vp.SavePath != sub.SavePath {
				cp := *sub
				cp.Downloader = vp.Downloader
				cp.SavePath = vp.SavePath
				dispatchSub = &cp
			}

			dlHash := extractCandidateInfoHash(sel.item.Torrent)
			// 跨作品同 info_hash 互斥锁：防止跨年翻拍/同名作品共享同一 torrent hash 造成下载器合并与后订阅卡死
			if conflict, conflictTMDB, reason := c.checkHashCrossTMDBConflict(ctx, dlHash, sub); conflict {
				conflictRec := buildCandidateDecisionRecord(
					sel.candidateID, vp, sel.item.Torrent, sel.episodes, sel.isSeasonPack,
					"rejected_l1", reason, sel.decision, 0,
				)
				if c.deps.Logger != nil {
					c.deps.Logger.WarnContext(ctx, "拦截跨作品共享 info_hash 下载冲突",
						"sub_id", sub.ID,
						"tmdb_id", sub.TMDBID,
						"conflict_tmdb_id", conflictTMDB,
						"hash", dlHash,
						"title", sel.item.Torrent.Title,
					)
				}
				recordCandOutcome(sel.candIdx, conflictRec.Outcome)
				round.Candidates = append(round.Candidates, conflictRec)
				continue
			}

			if c.deps.Dispatcher != nil {
				dispatchCtx := WithSubscribeDispatchMeta(ctx, SubscribeDispatchMeta{
					Episodes:     sel.episodes,
					IsSeasonPack: sel.isSeasonPack,
					MissingSet:   vp.MissingSet,
					CompletedSet: vp.CompletedSet,
					BestVersion:  vp.BestVersion,
				})
				dispatchedHash, derr := c.deps.Dispatcher.DispatchDownload(dispatchCtx, dispatchSub, sel.item.Torrent, vp.VersionID)
				if derr != nil {
					if errors.Is(derr, ErrTorrentEpisodesAlreadyCovered) {
						existRec := buildCandidateDecisionRecord(
							sel.candidateID, vp, sel.item.Torrent, sel.episodes, sel.isSeasonPack,
							"rejected_existing", derr.Error(), sel.decision, sel.existingEncoded,
						)
						recordCandOutcome(sel.candIdx, existRec.Outcome)
						round.Candidates = append(round.Candidates, existRec)
						continue
					}
					if errors.Is(derr, ErrTorrentAlreadyInDownloader) {
						if dispatchedHash != "" {
							dlHash = strings.ToLower(strings.TrimSpace(dispatchedHash))
							roundDispatchedHashes[dlHash] = true
						}
						dispatchedDest[destKey] = true
						for _, ep := range sel.episodes {
							c.putLease(InFlightEpisodeLease{
								Key:             EpisodeLeaseKey{SubscribeID: sub.ID, Season: sub.Season, Episode: ep, VersionID: vp.VersionID},
								TMDBID:          sub.TMDBID,
								DownloadHash:    dlHash,
								Downloader:      vp.Downloader,
								TorrentTitle:    sel.item.Torrent.Title,
								Fingerprint:     sel.fingerprint,
								EncodedPriority: sel.decision.EncodedPriority,
								TierCount:       sel.decision.TierCount,
								CreatedAt:       now,
								ExpiresAt:       now.Add(DefaultLeaseTTL),
							})
						}
						if c.deps.Logger != nil {
							c.deps.Logger.InfoContext(ctx, "种子已存在于下载器，补建在途租约并跳过重复推送与通知",
								"sub_id", sub.ID,
								"name", sub.Name,
								"season", sub.Season,
								"version_id", vp.VersionID,
								"site", sel.item.Torrent.SiteName,
								"downloader", vp.Downloader,
								"title", sel.item.Torrent.Title,
								"hash", dlHash,
							)
						}
						existRec := buildCandidateDecisionRecord(
							sel.candidateID, vp, sel.item.Torrent, sel.episodes, sel.isSeasonPack,
							"rejected_inflight", "种子已存在于下载器，跳过重复推送与通知", sel.decision, sel.existingEncoded,
						)
						recordCandOutcome(sel.candIdx, existRec.Outcome)
						round.Candidates = append(round.Candidates, existRec)
						continue
					}
					if c.deps.Logger != nil {
						c.deps.Logger.WarnContext(ctx, "订阅推送下载器失败",
							"sub_id", sub.ID,
							"name", sub.Name,
							"season", sub.Season,
							"version_id", vp.VersionID,
							"site", sel.item.Torrent.SiteName,
							"downloader", vp.Downloader,
							"title", sel.item.Torrent.Title,
							"reason", derr.Error(),
						)
					}
					errRec := buildCandidateDecisionRecord(
						sel.candidateID, vp, sel.item.Torrent, sel.episodes, sel.isSeasonPack,
						"rejected_l1", fmt.Sprintf("推送下载器失败: %v", derr), sel.decision, 0,
					)
					if round.transientFailedFingerprints == nil {
						round.transientFailedFingerprints = make(map[string]struct{})
					}
					round.transientFailedFingerprints[indexer.RSSItemFingerprint(sel.item.Torrent)] = struct{}{}
					recordCandOutcome(sel.candIdx, errRec.Outcome)
					round.Candidates = append(round.Candidates, errRec)
					continue
				}
				if dispatchedHash != "" {
					dlHash = strings.ToLower(strings.TrimSpace(dispatchedHash))
				}
			}
			dispatchedDest[destKey] = true
			if dlHash != "" {
				roundDispatchedHashes[strings.ToLower(dlHash)] = true
			}

			// 建立在途占坑租约（按版本隔离）
			for _, ep := range sel.episodes {
				c.putLease(InFlightEpisodeLease{
					Key:             EpisodeLeaseKey{SubscribeID: sub.ID, Season: sub.Season, Episode: ep, VersionID: vp.VersionID},
					TMDBID:          sub.TMDBID,
					DownloadHash:    dlHash,
					Downloader:      vp.Downloader,
					TorrentTitle:    sel.item.Torrent.Title,
					Fingerprint:     sel.fingerprint,
					EncodedPriority: sel.decision.EncodedPriority,
					TierCount:       sel.decision.TierCount,
					CreatedAt:       now,
					ExpiresAt:       now.Add(DefaultLeaseTTL),
				})
			}

			// 下载后自动回填（对齐原版 SubscribeDownloadBackfill：仅对非洗版单版本剧集生效，只填原本为空的字段）
			if !vp.MultiVersion && sel.parsed != nil {
				if c.deps.BackfillFieldsProvider != nil {
					if fields := c.deps.BackfillFieldsProvider(ctx); len(fields) > 0 {
						var rssSites []int64
						if c.deps.DefaultSiteIDs != nil {
							rssSites = c.deps.DefaultSiteIDs(ctx)
						}
						if updatedFields := BackfillSubscribeFromDownload(sub, sel.item.Torrent, sel.parsed, fields, rssSites); len(updatedFields) > 0 && c.deps.Logger != nil {
							c.deps.Logger.InfoContext(ctx, "订阅已根据下载资源自动回填",
								"sub_id", sub.ID,
								"name", sub.Name,
								"fields", strings.Join(updatedFields, ","),
							)
						}
					}
				} else if sub.BackfillOnFirstDL {
					BackfillSubscribeFromParsed(sub, sel.parsed)
				}
			}

			// 记录下载优先级状态
			if sub.EpisodePriority == nil {
				sub.EpisodePriority = make(map[string]int)
			}
			for _, ep := range sel.episodes {
				if sel.decision.EncodedPriority > sub.EpisodePriority[strconv.Itoa(ep)] {
					sub.EpisodePriority[strconv.Itoa(ep)] = sel.decision.EncodedPriority
				}
			}
			if sel.decision.EncodedPriority > sub.CurrentPriority {
				sub.CurrentPriority = sel.decision.EncodedPriority
			}
			if vp.MultiVersion {
				if sub.VersionProgress == nil {
					sub.VersionProgress = make(map[string]VersionProgress)
				}
				prog := sub.VersionProgress[vp.VersionID]
				if prog.EpisodePriority == nil {
					prog.EpisodePriority = make(map[string]int)
				}
				for _, ep := range sel.episodes {
					if sel.decision.EncodedPriority > prog.EpisodePriority[strconv.Itoa(ep)] {
						prog.EpisodePriority[strconv.Itoa(ep)] = sel.decision.EncodedPriority
					}
				}
				if sel.decision.EncodedPriority > prog.CurrentPriority {
					prog.CurrentPriority = sel.decision.EncodedPriority
				}
				sub.VersionProgress[vp.VersionID] = prog
			}

			recordCandOutcome(sel.candIdx, "selected")
			selRec := CandidateDecisionRecord{
				CandidateID:     sel.candidateID,
				Title:           sel.item.Torrent.Title,
				Description:     sel.item.Torrent.Description,
				SiteName:        sel.item.Torrent.SiteName,
				SiteDomain:      sel.item.Torrent.SiteDomain,
				Enclosure:       sel.item.Torrent.Enclosure,
				PageURL:         sel.item.Torrent.PageURL,
				InfoHash:        dlHash,
				Size:            sel.item.Torrent.Size,
				Seeders:         sel.item.Torrent.Seeders,
				Episodes:        sel.episodes,
				IsSeasonPack:    sel.isSeasonPack,
				Outcome:         "selected",
				Reason:          "命中推送下载",
				TierName:        sel.decision.TierName,
				L3Score:         sel.decision.L3Score,
				EncodedPriority: sel.decision.EncodedPriority,
				ExistingScore:   sel.existingEncoded,
				Traces:          sel.decision.Traces,
			}
			if sel.isUpgrade {
				selRec.Reason = "洗版升级命中推送下载"
			}
			if vp.MultiVersion {
				selRec.VersionID = vp.VersionID
			}
			round.Candidates = append(round.Candidates, selRec)

			if c.deps.Events != nil {
				titleYear := strings.TrimSpace(sub.Name)
				if y := strings.TrimSpace(sub.Year); y != "" {
					titleYear = fmt.Sprintf("%s (%s)", titleYear, y)
				}
				seasonFmt := ""
				seasonEp := ""
				dlEps := ""
				if sub.Type == domain.MediaTypeTV {
					seasonFmt = fmt.Sprintf("S%02d", sub.Season)
					if len(sel.episodes) == 1 && sel.episodes[0] > 0 {
						seasonEp = fmt.Sprintf("S%02dE%02d", sub.Season, sel.episodes[0])
					} else if len(sel.episodes) > 1 {
						dlEps = FormatEpisodesRange(sel.episodes)
						if dlEps != "" {
							seasonEp = seasonFmt + dlEps
						} else {
							seasonEp = seasonFmt
						}
					} else {
						seasonEp = seasonFmt
					}
				}
				resTerm := ""
				variant := ""
				webSource := ""
				if sel.parsed != nil {
					var parts []string
					for _, p := range []string{sel.parsed.ResourcePix, sel.parsed.ResourceType, sel.parsed.VideoEncode, sel.parsed.AudioEncode} {
						if t := strings.TrimSpace(p); t != "" {
							parts = append(parts, t)
						}
					}
					resTerm = strings.Join(parts, " ")
					webSource = strings.TrimSpace(sel.parsed.WebSource)
					if sel.parsed.ContentVariant != "" && sel.parsed.ContentVariant != domain.VariantMain {
						variant = string(sel.parsed.ContentVariant)
					}
				}
				sizeText := indexer.FormatTorrentSizeForDisplay(sel.item.Torrent.Size)
				hrText := ""
				if sel.item.Torrent.HitAndRun {
					hrText = "是"
				}
				imgURL := strings.TrimSpace(sub.Backdrop)
				if imgURL == "" {
					imgURL = strings.TrimSpace(sub.Poster)
				}
				cleanTitle := strings.TrimSpace(sel.item.Torrent.Title)
				cleanDesc := indexer.CleanTorrentDescriptionForDisplay(sel.item.Torrent.Description, cleanTitle, sub.Name)
				categoryText := firstNonEmptyStr(strings.TrimSpace(sub.MediaCategory), strings.TrimSpace(sel.item.Torrent.Category))
				payload := map[string]any{
					"title_year":        titleYear,
					"type":              string(sub.Type),
					"category":          categoryText,
					"season_fmt":        seasonFmt,
					"season_episode":    seasonEp,
					"download_episodes": dlEps,
					"variant":           variant,
					"site_name":         strings.TrimSpace(sel.item.Torrent.SiteName),
					"webSource":         webSource,
					"resource_term":     resTerm,
					"size":              sizeText,
					"original_name":     cleanTitle,
					"torrent_title":     cleanTitle,
					"page_url":          strings.TrimSpace(sel.item.Torrent.PageURL),
					"description":       cleanDesc,
					"seeders":           sel.item.Torrent.Seeders,
					"volume_factor":     strings.TrimSpace(sel.item.Torrent.Freeleech),
					"hit_and_run":       hrText,
					"labels":            strings.Join(sel.item.Torrent.Labels, ", "),
					"pubdate":           indexer.NormalizeRSSPubDate(sel.item.Torrent.PubDate),
					"freedate":          indexer.NormalizeRSSPubDate(sel.item.Torrent.FreeDate),
					"image":             imgURL,
					"username":          strings.TrimSpace(sub.Username),
				}
				if sub.TMDBID > 0 {
					payload["tmdbid"] = sub.TMDBID
				}
				if d := strings.TrimSpace(sub.DoubanID); d != "" {
					payload["doubanid"] = d
				}
				if sub.BangumiID > 0 {
					payload["bangumiid"] = sub.BangumiID
				}
				c.deps.Events.Publish(ctx, domain.EventDownloadAdded, payload)
			}

			if c.deps.Logger != nil {
				msg := "订阅命中并推送下载"
				if sel.isUpgrade {
					msg = "订阅洗版升级并推送下载"
				}
				c.deps.Logger.InfoContext(ctx, msg,
					"sub_id", sub.ID,
					"name", sub.Name,
					"season", sub.Season,
					"version_id", vp.VersionID,
					"site", sel.item.Torrent.SiteName,
					"downloader", vp.Downloader,
					"title", sel.item.Torrent.Title,
					"episodes", sel.episodes,
					"tier", sel.decision.TierName,
					"score", sel.decision.L3Score,
					"existing_score", sel.existingEncoded,
					"hash", dlHash,
				)
			}
		}
	}

	// 按唯一候选最终归宿汇总本轮统计数字（杜绝多版本重复累加导致分项之和 > TotalFound）
	for _, outcome := range bestOutcome {
		switch outcome {
		case "selected":
			round.SelectedCount++
		case "folded_by_pack":
			round.FoldedBySeasonPack++
		case "rejected_inflight":
			round.CoveredInFlight++
		case "rejected_delta":
			round.DeltaInsufficient++
		case "rejected_existing":
			round.CoveredExisting++
		case "rejected_blacklisted":
			round.RejectedBlacklist++
		case "rejected_variant", "rejected_l1":
			round.RejectedL1Count++
		default:
			round.RejectedL1Count++
		}
	}

	// 新建态 'N' 完成首次实际检索后推进为运行态 'R'，避免 5 分钟新建订阅任务反复空刷
	stateTransitioned := false
	if sub.State == SubscribeStateNew {
		sub.State = SubscribeStateRunning
		stateTransitioned = true
	}

	if c.deps.Logger != nil {
		spanMs := time.Since(startAt).Milliseconds()
		summaryAttrs := []any{
			"sub_id", sub.ID,
			"name", sub.Name,
			"season", sub.Season,
			"trigger", trigger,
			"state", sub.State,
			"count", round.TotalFound,
			"selected", round.SelectedCount,
			"rejected_filter", round.RejectedL1Count,
			"rejected_blacklist", round.RejectedBlacklist,
			"covered_existing", round.CoveredExisting,
			"covered_inflight", round.CoveredInFlight,
			"delta_insufficient", round.DeltaInsufficient,
			"folded_by_pack", round.FoldedBySeasonPack,
			"span_ms", spanMs,
		}
		// 高信噪比降噪原则：仅实际推送、人工/首搜触发或状态变迁输出 INFO，其余定时空转降为 DEBUG
		shouldLogInfo := round.SelectedCount > 0 ||
			stateTransitioned ||
			initialState == SubscribeStateNew ||
			trigger == "manual" ||
			trigger == "immediate"
		if shouldLogInfo {
			c.deps.Logger.InfoContext(ctx, "订阅搜索匹配完成", summaryAttrs...)
		} else {
			c.deps.Logger.DebugContext(ctx, "订阅搜索匹配完成（无新增下载）", summaryAttrs...)
		}
		loggedRejects := 0
		for _, cand := range round.Candidates {
			if cand.Outcome != "selected" && loggedRejects < 5 {
				c.deps.Logger.DebugContext(ctx, "订阅候选未选用",
					"sub_id", sub.ID,
					"name", sub.Name,
					"site", cand.SiteName,
					"title", cand.Title,
					"outcome", cand.Outcome,
					"reason", cand.Reason,
				)
				loggedRejects++
			}
		}
	}

	// 持久化决策追踪卡（对敏感参数先脱敏后滚动保留近 20 轮至 subscribe.decision_summary）并写前 Rebase 合并防丢并发更新
	sanitizedRound := SanitizeDecisionRound(round)
	appendDecisionRound(sub, *sanitizedRound)
	if err := c.rebaseAndSaveWithSnapshotLocked(ctx, sub, initSnap, sanitizedRound); err != nil {
		return sanitizedRound, err
	}
	return sanitizedRound, nil
}

// ForceApproveCandidate 升级 6：针对决策追踪卡中的任意被拒候选执行一键「强制放行下载」。
func (c *SubscribeChain) ForceApproveCandidate(ctx context.Context, subID int64, candidateID string) (string, error) {
	if c.deps.Repo == nil {
		return "", errors.New("SubscribeRepository 未装配")
	}
	unlock, err := c.deps.SubLock.Acquire(ctx, subID)
	if err != nil {
		return "", err
	}
	defer unlock()

	sub, err := c.deps.Repo.GetSubscribe(ctx, subID)
	if err != nil || sub == nil {
		return "", fmt.Errorf("未找到订阅 %d", subID)
	}
	if sub.DecisionSummary == nil {
		return "", errors.New("订阅尚无决策追踪记录")
	}

	var found *CandidateDecisionRecord
	for rIdx := len(sub.DecisionSummary.Rounds) - 1; rIdx >= 0; rIdx-- {
		for cIdx := range sub.DecisionSummary.Rounds[rIdx].Candidates {
			if sub.DecisionSummary.Rounds[rIdx].Candidates[cIdx].CandidateID == candidateID {
				cp := sub.DecisionSummary.Rounds[rIdx].Candidates[cIdx]
				found = &cp
				break
			}
		}
		if found != nil {
			break
		}
	}
	if found == nil {
		return "", fmt.Errorf("未在近 20 轮决策追踪中找到候选 %s", candidateID)
	}

	tor := domain.TorrentInfo{
		SiteName:    found.SiteName,
		SiteDomain:  found.SiteDomain,
		Title:       found.Title,
		Description: found.Description,
		Enclosure:   found.Enclosure,
		PageURL:     found.PageURL,
		InfoHash:    found.InfoHash,
		Size:        found.Size,
		Seeders:     found.Seeders,
	}
	if raw, ok := c.lookupRawCandidateURL(sub.ID, found.CandidateID); ok {
		if raw.Enclosure != "" {
			tor.Enclosure = raw.Enclosure
		}
		if raw.PageURL != "" {
			tor.PageURL = raw.PageURL
		}
	}
	versionID := firstNonEmptyStr(found.VersionID, defaultVersionID(sub))
	dlHash := strings.ToLower(strings.TrimSpace(found.InfoHash))
	if c.deps.Dispatcher != nil {
		h, derr := c.deps.Dispatcher.DispatchDownload(ctx, sub, tor, versionID)
		if derr != nil && !errors.Is(derr, ErrTorrentAlreadyInDownloader) {
			if c.deps.Logger != nil {
				c.deps.Logger.WarnContext(ctx, "订阅强制放行推送下载失败",
					"sub_id", sub.ID,
					"name", sub.Name,
					"title", found.Title,
					"reason", derr.Error(),
				)
			}
			return "", derr
		}
		if h != "" {
			dlHash = strings.ToLower(strings.TrimSpace(h))
		}
		if dlHash == "" {
			return "", errors.New("推送下载器失败：未能获取到有效种子或任务 Hash")
		}
	}

	now := c.deps.NowFunc().UTC()
	eps := found.Episodes
	if len(eps) == 0 {
		eps = []int{0}
	}
	for _, ep := range eps {
		c.putLease(InFlightEpisodeLease{
			Key:             EpisodeLeaseKey{SubscribeID: sub.ID, Season: sub.Season, Episode: ep, VersionID: versionID},
			TMDBID:          sub.TMDBID,
			DownloadHash:    dlHash,
			Downloader:      sub.Downloader,
			TorrentTitle:    found.Title,
			Fingerprint:     TorrentFingerprint(tor),
			EncodedPriority: maxInt(found.EncodedPriority, 2500),
			TierCount:       1,
			CreatedAt:       now,
			ExpiresAt:       now.Add(DefaultLeaseTTL),
		})
	}

	forcedCand := *found
	forcedCand.Outcome = "forced"
	forcedCand.Reason = "用户手动一键强制放行下载"
	forceRound := DecisionRoundSummary{
		RoundID:       fmt.Sprintf("force-%d", now.UnixNano()),
		Trigger:       "force_approve",
		Timestamp:     now,
		TotalFound:    1,
		SelectedCount: 1,
		Candidates:    []CandidateDecisionRecord{forcedCand},
	}
	appendDecisionRound(sub, forceRound)
	_ = c.rebaseAndSaveWithSnapshotLocked(ctx, sub, cloneSubscribeUserSnapshot(sub), &forceRound)
	if c.deps.Logger != nil {
		c.deps.Logger.InfoContext(ctx, "订阅候选已一键强制放行下载",
			"sub_id", sub.ID,
			"name", sub.Name,
			"season", sub.Season,
			"site", found.SiteName,
			"title", found.Title,
			"hash", dlHash,
		)
	}
	return dlHash, nil
}

// InvalidateRSSSeenForSubscribe 清除指定订阅 ID 关联的全部 RSS 已处理指纹缓存，
// 确保订阅从暂停恢复或修改过滤规则后可立即重新评估 RSS 候选条目。
func (c *SubscribeChain) InvalidateRSSSeenForSubscribe(subID int64) int {
	if c == nil || subID <= 0 {
		return 0
	}
	c.rssMu.Lock()
	defer c.rssMu.Unlock()
	removed := 0
	for k := range c.rssSeenMap {
		if k.subID == subID {
			delete(c.rssSeenMap, k)
			removed++
		}
	}
	if removed > 0 && len(c.rssSeenOrder) > 0 {
		kept := c.rssSeenOrder[:0]
		for _, k := range c.rssSeenOrder {
			if k.subID != subID {
				kept = append(kept, k)
			}
		}
		c.rssSeenOrder = kept
	}
	delete(c.rssSubSig, subID)
	return removed
}

func subscribeRSSRuleSignature(sub *SubscribeRecord) string {
	if sub == nil {
		return ""
	}
	var b strings.Builder
	b.Grow(192)
	b.WriteString(strings.TrimSpace(sub.State))
	b.WriteByte('|')
	b.WriteString(strings.TrimSpace(sub.Quality))
	b.WriteByte('|')
	b.WriteString(strings.TrimSpace(sub.Resolution))
	b.WriteByte('|')
	b.WriteString(strings.TrimSpace(sub.Effect))
	b.WriteByte('|')
	b.WriteString(strings.TrimSpace(sub.Include))
	b.WriteByte('|')
	b.WriteString(strings.TrimSpace(sub.Exclude))
	b.WriteByte('|')
	b.WriteString(strings.TrimSpace(sub.ReleaseGroup))
	b.WriteByte('|')
	b.WriteString(strings.TrimSpace(sub.CustomWords))
	b.WriteByte('|')
	b.WriteString(strings.TrimSpace(sub.EpisodeOffset))
	b.WriteByte('|')
	b.WriteString(strings.Join(sub.FilterGroups, ","))
	b.WriteByte('|')
	for i, sid := range sub.Sites {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatInt(sid, 10))
	}
	b.WriteByte('|')
	if sub.BestVersion {
		b.WriteByte('1')
	} else {
		b.WriteByte('0')
	}
	if sub.BestVersionFull {
		b.WriteByte('1')
	} else {
		b.WriteByte('0')
	}
	if sub.IncludeVariants {
		b.WriteByte('1')
	} else {
		b.WriteByte('0')
	}
	if sub.SkipLibraryCheck {
		b.WriteByte('1')
	} else {
		b.WriteByte('0')
	}
	b.WriteByte('|')
	b.WriteString(strings.Join(sub.IncludeVariantTypes, ","))
	b.WriteByte('|')
	b.WriteString(strings.TrimSpace(sub.VersionMode))
	b.WriteByte('|')
	b.WriteString(strconv.Itoa(len(sub.VersionRules)))
	for _, vr := range sub.VersionRules {
		b.WriteByte(';')
		b.WriteString(strings.TrimSpace(vr.VersionID))
		b.WriteByte(':')
		if vr.IsEnabled() {
			b.WriteByte('1')
		} else {
			b.WriteByte('0')
		}
		b.WriteByte(':')
		b.WriteString(strings.Join(vr.resolvedFilterGroups(), ","))
		b.WriteByte(':')
		b.WriteString(strings.TrimSpace(vr.Include))
		b.WriteByte(':')
		b.WriteString(strings.TrimSpace(vr.Exclude))
	}
	return b.String()
}

func (c *SubscribeChain) syncSubscribeRSSSignature(subID int64, sig string) {
	if subID <= 0 {
		return
	}
	c.rssMu.Lock()
	defer c.rssMu.Unlock()
	if c.rssSubSig == nil {
		c.rssSubSig = make(map[int64]string)
	}
	prev, existed := c.rssSubSig[subID]
	if existed && prev != sig {
		for k := range c.rssSeenMap {
			if k.subID == subID {
				delete(c.rssSeenMap, k)
			}
		}
		if len(c.rssSeenOrder) > 0 {
			kept := c.rssSeenOrder[:0]
			for _, k := range c.rssSeenOrder {
				if k.subID != subID {
					kept = append(kept, k)
				}
			}
			c.rssSeenOrder = kept
		}
	}
	c.rssSubSig[subID] = sig
}

func (c *SubscribeChain) isRSSSeen(subID int64, fp string, now time.Time) bool {
	c.rssMu.Lock()
	defer c.rssMu.Unlock()
	key := rssSeenKey{subID: subID, fp: fp}
	exp, ok := c.rssSeenMap[key]
	if !ok {
		return false
	}
	if !now.Before(exp) {
		delete(c.rssSeenMap, key)
		return false
	}
	return true
}

func (c *SubscribeChain) markRSSSeen(subID int64, fps []string, now time.Time) {
	if subID <= 0 || len(fps) == 0 {
		return
	}
	exp := now.Add(DefaultRSSSeenTTL)
	c.rssMu.Lock()
	defer c.rssMu.Unlock()
	if c.rssSeenMap == nil {
		c.rssSeenMap = make(map[rssSeenKey]time.Time)
	}
	for _, fp := range fps {
		if fp == "" {
			continue
		}
		key := rssSeenKey{subID: subID, fp: fp}
		if _, exists := c.rssSeenMap[key]; !exists {
			c.rssSeenOrder = append(c.rssSeenOrder, key)
		}
		c.rssSeenMap[key] = exp
	}
	// 超出容量上限时优先清理过期项，再按 FIFO 驱逐最老项
	if len(c.rssSeenMap) > MaxRSSSeenEntries || len(c.rssSeenOrder) > MaxRSSSeenEntries*2 {
		kept := c.rssSeenOrder[:0]
		for _, k := range c.rssSeenOrder {
			if curExp, ok := c.rssSeenMap[k]; ok && now.Before(curExp) {
				kept = append(kept, k)
			} else {
				delete(c.rssSeenMap, k)
			}
		}
		c.rssSeenOrder = kept
		for len(c.rssSeenMap) > MaxRSSSeenEntries && len(c.rssSeenOrder) > 0 {
			evict := c.rssSeenOrder[0]
			c.rssSeenOrder = c.rssSeenOrder[1:]
			delete(c.rssSeenMap, evict)
		}
	}
}

// ProcessRSSBatch RSS 增量直推：批内去重 → 按订阅维度 TTL 缓存过滤 → 词法识别 → 匹配与下单闭环 → 仅对推送成功或确定性跳过条目写入 seen。
func (c *SubscribeChain) ProcessRSSBatch(ctx context.Context, torrents []domain.TorrentInfo) (int, error) {
	if c.deps.Repo == nil || len(torrents) == 0 {
		return 0, nil
	}
	startAt := time.Now()
	now := c.deps.NowFunc()

	type batchRSSEntry struct {
		fp      string
		torrent domain.TorrentInfo
		parsed  *domain.ParsedMedia
		hasBase bool
	}
	batchDedup := make(map[string]struct{}, len(torrents))
	entries := make([]batchRSSEntry, 0, len(torrents))
	for _, t := range torrents {
		fp := indexer.RSSItemFingerprint(t)
		if _, dup := batchDedup[fp]; dup {
			continue
		}
		batchDedup[fp] = struct{}{}
		entries = append(entries, batchRSSEntry{fp: fp, torrent: t})
	}
	if len(entries) == 0 {
		return 0, nil
	}

	subs, err := c.deps.Repo.ListActiveSubscribes(ctx)
	if err != nil {
		return 0, err
	}
	if c.deps.Logger != nil {
		c.deps.Logger.DebugContext(ctx, "开始匹配 RSS 增量种子",
			"count", len(torrents),
			"unique_items", len(entries),
			"active_subscribes", len(subs),
		)
	}

	matchedDownloads := 0
	matchedSubs := 0
	evaluatedCount := 0
	for _, sub := range subs {
		if sub == nil {
			continue
		}
		// 同步订阅状态与规则签名：若状态（如 S -> R）或过滤规则发生变化，自动失效该订阅的 seen 缓存
		c.syncSubscribeRSSSignature(sub.ID, subscribeRSSRuleSignature(sub))
		if sub.State == SubscribeStatePaused || sub.State == SubscribeStatePending {
			continue
		}
		subAliases := c.collectSubscribeRSSAliases(ctx, sub)
		hasSubWords := strings.TrimSpace(sub.CustomWords) != ""
		var (
			matching    []indexer.SearchResultItem
			matchingFPs []string
		)
		for i := range entries {
			ent := &entries[i]
			if c.isRSSSeen(sub.ID, ent.fp, now) {
				continue
			}
			evaluatedCount++
			if !hasSubWords && !ent.hasBase && c.deps.Recognizer != nil {
				ent.parsed = c.parseCandidate(ctx, ent.torrent, nil)
				ent.hasBase = true
			}
			candItem := indexer.SearchResultItem{Torrent: ent.torrent, Parsed: ent.parsed}
			if hasSubWords && c.deps.Recognizer != nil {
				if reParsed := c.parseCandidate(ctx, ent.torrent, sub); reParsed != nil {
					candItem.Parsed = reParsed
				}
			}
			if rssItemMatchesSubscribeWithAliases(sub, candItem, subAliases) {
				matching = append(matching, candItem)
				matchingFPs = append(matchingFPs, ent.fp)
			}
		}
		if len(matching) == 0 {
			continue
		}
		matchedSubs++
		c.expandTotalEpisodeForRSS(ctx, sub.ID, matching)
		round, serr := c.ExecuteSubscribeSearch(ctx, sub.ID, "rss", matching)
		if serr != nil || round == nil {
			continue
		}
		matchedDownloads += round.SelectedCount
		// 订阅并发切换至暂停/待定态跳过时不写入 seen，等待恢复后重评
		if round.SkipReason == "订阅处于暂停或待定态" {
			continue
		}
		// 仅将推送成功或确定性业务跳过的条目写入该订阅的 seen；临时下载器推送失败的条目绝不写入 seen
		settledFPs := make([]string, 0, len(matchingFPs))
		for _, fp := range matchingFPs {
			if _, transientFail := round.transientFailedFingerprints[fp]; transientFail {
				continue
			}
			settledFPs = append(settledFPs, fp)
		}
		c.markRSSSeen(sub.ID, settledFPs, now)
	}
	if c.deps.Logger != nil {
		if matchedDownloads > 0 {
			c.deps.Logger.InfoContext(ctx, "RSS 增量匹配完成",
				"count", len(entries),
				"evaluated", evaluatedCount,
				"matched", matchedSubs,
				"selected", matchedDownloads,
				"span_ms", time.Since(startAt).Milliseconds(),
			)
		} else {
			c.deps.Logger.DebugContext(ctx, "RSS 增量匹配完成（无新增下载）",
				"count", len(entries),
				"evaluated", evaluatedCount,
				"matched", matchedSubs,
				"selected", 0,
				"span_ms", time.Since(startAt).Milliseconds(),
			)
		}
	}
	return matchedDownloads, nil
}

// expandTotalEpisodeForRSS 纯 RSS 临时加更自动扩容：当本批匹配种子出现超出当前 total_episode 的本季新集（安全上限 +50 集）时，
// 自动扩展总集数与缺集（兼容多版本与完结待机态恢复），零日历耦合。
func (c *SubscribeChain) expandTotalEpisodeForRSS(ctx context.Context, subID int64, matching []indexer.SearchResultItem) {
	if c.deps.Repo == nil || len(matching) == 0 {
		return
	}
	unlock, err := c.deps.SubLock.Acquire(ctx, subID)
	if err != nil {
		return
	}
	defer unlock()

	sub, err := c.deps.Repo.GetSubscribe(ctx, subID)
	if err != nil || sub == nil || sub.Type != domain.MediaTypeTV || sub.TotalEpisode <= 0 {
		return
	}
	initSnap := cloneSubscribeUserSnapshot(sub)

	maxObservedEp := 0
	for _, item := range matching {
		if item.Parsed != nil && !isVariantAllowed(sub, item.Parsed.ContentVariant) {
			continue
		}
		if okSeason, _ := checkSeasonOnly(sub, item.Torrent, item.Parsed); !okSeason {
			continue
		}
		eps, _ := extractCandidateEpisodesForTorrent(sub, item.Torrent, item.Parsed)
		for _, ep := range eps {
			if ep > maxObservedEp {
				maxObservedEp = ep
			}
		}
	}

	origTotal := sub.TotalEpisode
	if maxObservedEp <= origTotal || maxObservedEp > origTotal+MaxAutoExpandEpisodes || maxObservedEp > 2000 {
		return
	}

	seasonKey := subscribeSeasonKey(sub)
	sub.TotalEpisode = maxObservedEp
	if sub.MissingEpisodes == nil {
		sub.MissingEpisodes = make(map[string][]int)
	}
	for ep := origTotal + 1; ep <= maxObservedEp; ep++ {
		sub.MissingEpisodes[seasonKey] = appendUniqueInt(sub.MissingEpisodes[seasonKey], ep)
	}
	sort.Ints(sub.MissingEpisodes[seasonKey])
	if len(sub.VersionRules) > 0 {
		reconcileMultiVersionAggregate(sub, seasonKey)
	}
	sub.LackEpisode = len(getEffectiveMissingEpisodes(sub))
	if sub.State == SubscribeStateHold {
		sub.State = SubscribeStateRunning
	}
	if c.deps.Logger != nil {
		c.deps.Logger.InfoContext(ctx, "RSS 检测到临时加更集，自动扩展订阅总集数",
			"sub_id", sub.ID,
			"name", sub.Name,
			"season", sub.Season,
			"original_total_episode", origTotal,
			"new_total_episode", sub.TotalEpisode,
		)
	}
	_ = c.rebaseAndSaveWithSnapshotLocked(ctx, sub, initSnap, nil)
}

// HandleIngestEvent 升级 4 + 升级 3：全通道入库自动回消（本地整理 / 115 离线秒移 / 115 分享转存 / LifeEvent）
// 支持多版本单版本隔离回消、真实 MediaInfo 重算优先级、完结转洗版待机 (State='H') 以及达到顶档自动归档。
func (c *SubscribeChain) HandleIngestEvent(ctx context.Context, payload TransferCompleteEventPayload) error {
	if c.deps.Repo == nil {
		return nil
	}
	var targetSubs []*SubscribeRecord
	if payload.SubscribeID > 0 {
		if sub, err := c.deps.Repo.GetSubscribe(ctx, payload.SubscribeID); err == nil && sub != nil {
			targetSubs = append(targetSubs, sub)
		}
	} else if payload.TMDBID > 0 {
		if all, err := c.deps.Repo.ListActiveSubscribes(ctx); err == nil {
			for _, s := range all {
				if s.TMDBID == payload.TMDBID && (s.Type == domain.MediaTypeMovie || s.Season == payload.Season) {
					targetSubs = append(targetSubs, s)
				}
			}
		}
	}

	for _, ref := range targetSubs {
		unlock, err := c.deps.SubLock.Acquire(ctx, ref.ID)
		if err != nil {
			continue
		}
		sub, gerr := c.deps.Repo.GetSubscribe(ctx, ref.ID)
		if gerr != nil || sub == nil {
			unlock()
			continue
		}
		initSnap := cloneSubscribeUserSnapshot(sub)

		eps := payload.Episodes
		if len(eps) == 0 && sub.Type == domain.MediaTypeMovie {
			eps = []int{0}
		}
		versionID := firstNonEmptyStr(payload.VersionID, defaultVersionID(sub))
		seasonKey := subscribeSeasonKey(sub)
		if payload.Season > 0 && sub.Season == 0 && !isExplicitSpecialSeason(sub) {
			seasonKey = strconv.Itoa(payload.Season)
		}

		isMultiVersion := len(sub.VersionRules) > 0
		if sub.ExistingRelPaths == nil {
			sub.ExistingRelPaths = make(map[int]string)
		}

		if isMultiVersion {
			c.applyMultiVersionIngestLocked(ctx, sub, versionID, seasonKey, eps, payload.MediaRelPath)
		} else {
			c.applySingleVersionIngestLocked(ctx, sub, versionID, seasonKey, eps, payload.MediaRelPath)
		}

		cleanEmptyMissingSeasonKeys(sub)
		sub.LackEpisode = len(getEffectiveMissingEpisodes(sub))

		// 判断是否全部集齐、是否需要转入洗版待机或达到顶档自动归档
		allCollected, wantHold, wantKeepBest, topTierReached := c.evaluateCollectionCompletion(ctx, sub)

		if allCollected {
			if wantHold && !topTierReached {
				// 升级 3：完结转洗版待机，不销毁归档，等待 BDRip / UHD REMUX / 特效全季包
				sub.State = SubscribeStateHold
				ensureDecisionHistory(sub)
				sub.DecisionSummary.HoldMode = true
				_ = c.rebaseAndSaveWithSnapshotLocked(ctx, sub, initSnap, nil)
				if c.deps.Logger != nil {
					c.deps.Logger.InfoContext(ctx, "订阅集齐转入洗版待机态",
						"sub_id", sub.ID,
						"name", sub.Name,
						"season", sub.Season,
						"state", sub.State,
						"episodes", eps,
					)
				}
			} else if !wantKeepBest || topTierReached {
				// 已封顶或无需洗版：正式归档完成
				_ = c.deps.Repo.ArchiveSubscribe(ctx, sub)
				if c.deps.Events != nil {
					c.deps.Events.Publish(ctx, domain.EventSubscribeComplete, sub)
				}
				if c.deps.Logger != nil {
					reason := "全部集齐完成归档"
					if topTierReached && (sub.BestVersion || sub.HoldForBestVersion || hasEnabledBestVersionRule(sub)) {
						reason = "已达规则顶档自动归档完成"
					}
					c.deps.Logger.InfoContext(ctx, "订阅已归档完成",
						"sub_id", sub.ID,
						"name", sub.Name,
						"season", sub.Season,
						"reason", reason,
						"episodes", eps,
					)
				}
			} else {
				_ = c.rebaseAndSaveWithSnapshotLocked(ctx, sub, initSnap, nil)
				if c.deps.Logger != nil {
					c.deps.Logger.InfoContext(ctx, "订阅入库回消完成（保持洗版监控）",
						"sub_id", sub.ID,
						"name", sub.Name,
						"season", sub.Season,
						"version_id", versionID,
						"episodes", eps,
					)
				}
			}
		} else {
			_ = c.rebaseAndSaveWithSnapshotLocked(ctx, sub, initSnap, nil)
			if c.deps.Logger != nil {
				c.deps.Logger.InfoContext(ctx, "订阅入库自动回消完成",
					"sub_id", sub.ID,
					"name", sub.Name,
					"season", sub.Season,
					"version_id", versionID,
					"episodes", eps,
					"lack_episode", sub.LackEpisode,
				)
			}
		}
		unlock()
	}
	return nil
}

func (c *SubscribeChain) applySingleVersionIngestLocked(
	ctx context.Context,
	sub *SubscribeRecord,
	versionID string,
	seasonKey string,
	eps []int,
	mediaRelPath domain.MediaRelPath,
) {
	profileName := ""
	if len(sub.FilterGroups) > 0 {
		profileName = sub.FilterGroups[0]
	}
	for _, ep := range eps {
		c.deleteLease(EpisodeLeaseKey{SubscribeID: sub.ID, Season: sub.Season, Episode: ep, VersionID: versionID})
		if sub.Type == domain.MediaTypeTV && sub.TotalEpisode > 0 && ep > sub.TotalEpisode {
			sub.TotalEpisode = ep
		}
		sub.CompletedEpisodes = appendUniqueInt(sub.CompletedEpisodes, ep)
		oldRelPath := ""
		if sub.ExistingRelPaths != nil {
			oldRelPath = strings.TrimSpace(sub.ExistingRelPaths[ep])
		}
		if mediaRelPath != "" {
			sub.ExistingRelPaths[ep] = mediaRelPath.String()
		}
		// 高画质洗版成功（同集已有旧 ExistingRelPaths）或带新入库路径时，依据最新真实 MediaInfo 重算优先级
		if mediaRelPath != "" && (oldRelPath != "" || sub.BestVersion || sub.State == SubscribeStateHold) {
			if realEnc, _, usedReal := c.EvaluateExistingMediaBaseline(ctx, sub, profileName, ep); usedReal && realEnc > 0 {
				if sub.EpisodePriority == nil {
					sub.EpisodePriority = make(map[string]int)
				}
				sub.EpisodePriority[strconv.Itoa(ep)] = realEnc
				maxPri := realEnc
				for _, p := range sub.EpisodePriority {
					if p > maxPri {
						maxPri = p
					}
				}
				if maxPri > sub.CurrentPriority || oldRelPath != "" {
					sub.CurrentPriority = maxPri
				}
			}
		}
		if sub.MissingEpisodes != nil && ep > 0 {
			sub.MissingEpisodes[seasonKey] = removeInt(sub.MissingEpisodes[seasonKey], ep)
		}
	}
	sort.Ints(sub.CompletedEpisodes)
}

func (c *SubscribeChain) applyMultiVersionIngestLocked(
	ctx context.Context,
	sub *SubscribeRecord,
	versionID string,
	seasonKey string,
	eps []int,
	mediaRelPath domain.MediaRelPath,
) {
	if sub.VersionProgress == nil {
		sub.VersionProgress = make(map[string]VersionProgress)
	}
	vp := sub.VersionProgress[versionID]
	if vp.ExistingRelPaths == nil {
		vp.ExistingRelPaths = make(map[int]string)
	}
	// 解析该版本使用的规则组与洗版开关
	rule := findVersionRuleByID(sub, versionID)
	profileName := ""
	if rule != nil && len(rule.resolvedFilterGroups()) > 0 {
		profileName = rule.resolvedFilterGroups()[0]
	} else if len(sub.FilterGroups) > 0 {
		profileName = sub.FilterGroups[0]
	}
	versionBest := sub.BestVersion || sub.State == SubscribeStateHold
	if rule != nil {
		versionBest = rule.resolvedBestVersion() || rule.HoldForBest || sub.State == SubscribeStateHold
	}

	for _, ep := range eps {
		c.deleteLease(EpisodeLeaseKey{SubscribeID: sub.ID, Season: sub.Season, Episode: ep, VersionID: versionID})
		if sub.Type == domain.MediaTypeTV && sub.TotalEpisode > 0 && ep > sub.TotalEpisode {
			sub.TotalEpisode = ep
		}
		vp.CompletedEpisodes = appendUniqueInt(vp.CompletedEpisodes, ep)
		oldRelPath := strings.TrimSpace(vp.ExistingRelPaths[ep])
		if mediaRelPath != "" {
			vp.ExistingRelPaths[ep] = mediaRelPath.String()
			sub.ExistingRelPaths[ep] = mediaRelPath.String()
		}
		sub.VersionProgress[versionID] = vp

		if mediaRelPath != "" && (oldRelPath != "" || versionBest) {
			if realEnc, _, usedReal := c.EvaluateExistingMediaBaselineForVersion(ctx, sub, versionID, profileName, ep); usedReal && realEnc > 0 {
				if vp.EpisodePriority == nil {
					vp.EpisodePriority = make(map[string]int)
				}
				vp.EpisodePriority[strconv.Itoa(ep)] = realEnc
				vpMax := realEnc
				for _, p := range vp.EpisodePriority {
					if p > vpMax {
						vpMax = p
					}
				}
				if vpMax > vp.CurrentPriority || oldRelPath != "" {
					vp.CurrentPriority = vpMax
				}
				if sub.EpisodePriority == nil {
					sub.EpisodePriority = make(map[string]int)
				}
				if realEnc > sub.EpisodePriority[strconv.Itoa(ep)] {
					sub.EpisodePriority[strconv.Itoa(ep)] = realEnc
				}
				if realEnc > sub.CurrentPriority {
					sub.CurrentPriority = realEnc
				}
			}
		}
	}
	sort.Ints(vp.CompletedEpisodes)
	sub.VersionProgress[versionID] = vp

	// 仅回消本版本，按 VersionMode 重新汇总主订阅完成集与缺集
	reconcileMultiVersionAggregate(sub, seasonKey)
}

// HandleTransferFailed 存量撤回契约 + 升级 5 坏种自动拉黑：
// 1. 撤回失败集数的完成态与优先级记录（支持多版本按 version_id 精确隔离撤回），重新放回缺失集；
// 2. 释放该集在途占坑租约；
// 3. 将坏种指纹写入存量 downloadfailure 冷却黑名单，确保下轮自动顺位换源。
func (c *SubscribeChain) HandleTransferFailed(ctx context.Context, payload TransferFailedEventPayload) error {
	if c.deps.Repo == nil {
		return nil
	}
	now := c.deps.NowFunc().UTC()
	dlHash := strings.ToLower(strings.TrimSpace(payload.DownloadHash))
	leaseFPs := c.collectLeaseFingerprints(payload.SubscribeID, payload.VersionID, dlHash, payload.Episodes)

	// 记录坏种黑名单（同时覆盖下载 hash 与搜索/RSS 阶段租约原始指纹，解决无 info_hash 列表站点漏拦截）
	fp := dlHash
	if fp == "" {
		fp = shortHash(payload.SrcPath)
	}
	reason := firstNonEmptyStr(payload.Reason, "整理失败")
	transientCancel := isTransientCancellationFailure(ctx, reason)
	recordFailureFP := func(targetFP string) {
		if targetFP == "" || transientCancel {
			return
		}
		_ = c.deps.Repo.RecordDownloadFailure(ctx, DownloadFailureRecord{
			Fingerprint: targetFP,
			InfoHash:    dlHash,
			Title:       payload.SrcPath,
			SubscribeID: payload.SubscribeID,
			Reason:      reason,
			FailedAt:    now,
			CooldownEnd: now.Add(DefaultFailureCooldown),
		})
	}
	seenFPs := map[string]bool{}
	if fp != "" {
		seenFPs[fp] = true
		recordFailureFP(fp)
	}
	for _, lfp := range leaseFPs {
		normFP := strings.ToLower(strings.TrimSpace(lfp))
		if normFP != "" && !seenFPs[normFP] {
			seenFPs[normFP] = true
			recordFailureFP(normFP)
		}
	}

	if payload.SubscribeID <= 0 {
		if c.deps.Logger != nil {
			if transientCancel {
				c.deps.Logger.InfoContext(ctx, "整理因环境或中断故障中止（不拉黑坏种）",
					"title", payload.SrcPath,
					"hash", fp,
					"reason", reason,
				)
			} else {
				c.deps.Logger.WarnContext(ctx, "整理失败已拉黑坏种",
					"title", payload.SrcPath,
					"hash", fp,
					"reason", reason,
				)
			}
		}
		return nil
	}
	// 当上下文因服务重启/任务中断而取消时，使用 WithoutCancel 确保已完成集数能撤回并释放占坑租约
	opCtx := ctx
	if ctx != nil && ctx.Err() != nil {
		opCtx = context.WithoutCancel(ctx)
	}
	unlock, err := c.deps.SubLock.Acquire(opCtx, payload.SubscribeID)
	if err != nil {
		return err
	}
	defer unlock()

	sub, err := c.deps.Repo.GetSubscribe(opCtx, payload.SubscribeID)
	if err != nil || sub == nil {
		return err
	}
	initSnap := cloneSubscribeUserSnapshot(sub)

	versionID := firstNonEmptyStr(payload.VersionID, defaultVersionID(sub))
	seasonKey := subscribeSeasonKey(sub)
	if payload.Season > 0 && sub.Season == 0 && !isExplicitSpecialSeason(sub) {
		seasonKey = strconv.Itoa(payload.Season)
	}
	if sub.MissingEpisodes == nil {
		sub.MissingEpisodes = make(map[string][]int)
	}
	eps := payload.Episodes
	if len(eps) == 0 && sub.Type == domain.MediaTypeMovie {
		eps = []int{0}
	}

	if len(sub.VersionRules) > 0 {
		if sub.VersionProgress == nil {
			sub.VersionProgress = make(map[string]VersionProgress)
		}
		vp := sub.VersionProgress[versionID]
		for _, ep := range eps {
			c.deleteLease(EpisodeLeaseKey{SubscribeID: sub.ID, Season: sub.Season, Episode: ep, VersionID: versionID})
			vp.CompletedEpisodes = removeInt(vp.CompletedEpisodes, ep)
			if vp.EpisodePriority != nil {
				delete(vp.EpisodePriority, strconv.Itoa(ep))
			}
			if vp.ExistingRelPaths != nil {
				delete(vp.ExistingRelPaths, ep)
			}
		}
		vp.Completed = false
		sub.VersionProgress[versionID] = vp
		reconcileMultiVersionAggregate(sub, seasonKey)
	} else {
		for _, ep := range eps {
			c.deleteLease(EpisodeLeaseKey{SubscribeID: sub.ID, Season: sub.Season, Episode: ep, VersionID: versionID})
			sub.CompletedEpisodes = removeInt(sub.CompletedEpisodes, ep)
			if sub.EpisodePriority != nil {
				delete(sub.EpisodePriority, strconv.Itoa(ep))
			}
			if sub.ExistingRelPaths != nil {
				delete(sub.ExistingRelPaths, ep)
			}
			if ep > 0 {
				sub.MissingEpisodes[seasonKey] = appendUniqueInt(sub.MissingEpisodes[seasonKey], ep)
			}
		}
		sort.Ints(sub.MissingEpisodes[seasonKey])
	}
	cleanEmptyMissingSeasonKeys(sub)
	sub.LackEpisode = len(getEffectiveMissingEpisodes(sub))
	if sub.State == SubscribeStateHold && (sub.LackEpisode > 0 || (sub.Type == domain.MediaTypeMovie && len(sub.CompletedEpisodes) == 0)) {
		sub.State = SubscribeStateRunning
	}
	if c.deps.Logger != nil {
		if transientCancel {
			c.deps.Logger.InfoContext(opCtx, "整理因环境或中断故障撤回完成集（不拉黑坏种）",
				"sub_id", sub.ID,
				"name", sub.Name,
				"season", sub.Season,
				"version_id", versionID,
				"episodes", eps,
				"hash", fp,
				"reason", reason,
			)
		} else {
			c.deps.Logger.WarnContext(opCtx, "整理失败撤回完成集并拉黑坏种",
				"sub_id", sub.ID,
				"name", sub.Name,
				"season", sub.Season,
				"version_id", versionID,
				"episodes", eps,
				"hash", fp,
				"reason", reason,
			)
		}
	}
	return c.rebaseAndSaveWithSnapshotLocked(opCtx, sub, initSnap, nil)
}

// isTransientCancellationFailure 判断整理失败是否属于任务取消或目标侧环境 IO 故障（磁盘满/权限不足/只读/锁冲突/网络超时）。
// 这类故障并非种子本身损坏，应撤回完成集与租约但绝不将正常种子拉黑进坏种黑名单。
func isTransientCancellationFailure(ctx context.Context, reason string) bool {
	if ctx != nil && ctx.Err() != nil {
		return true
	}
	low := strings.ToLower(strings.TrimSpace(reason))
	if low == "" {
		return false
	}
	for _, marker := range []string{
		"context canceled",
		"context deadline exceeded",
		"operation was canceled",
		"no space left on device",
		"permission denied",
		"read-only file system",
		"input/output error",
		"too many open files",
		"i/o timeout",
		"connection refused",
		"connection reset by peer",
		"broken pipe",
		"rate limit",
		"too many requests",
		"http 429",
		"cloudguard",
		"风控冷却",
		"触发限流",
		"访问上限",
		"获取路径锁失败",
	} {
		if strings.Contains(low, marker) {
			return true
		}
	}
	return false
}

// ReapStalledDownloads 升级 5：巡检下载器连续停滞超阈值（默认 6h 且 0 进度）的死种，
// 自动撤回下载任务、释放占坑租约并拉黑进 downloadfailure，让下一轮顺位换源。
func (c *SubscribeChain) ReapStalledDownloads(ctx context.Context) (reapedHashes []string, err error) {
	if c.deps.Dispatcher == nil || c.deps.Repo == nil {
		return nil, nil
	}
	active, err := c.deps.Dispatcher.ListActiveDownloads(ctx)
	if err != nil {
		return nil, err
	}
	now := c.deps.NowFunc().UTC()

	for _, item := range active {
		if item.Progress > 0.0001 {
			continue
		}
		if item.AddedAt.IsZero() || now.Sub(item.AddedAt) < c.deps.StalledThreshold {
			continue
		}
		hash := strings.ToLower(strings.TrimSpace(item.DownloadHash))
		if hash == "" {
			continue
		}
		// 取消死种下载
		_ = c.deps.Dispatcher.CancelDownload(ctx, item.Downloader, hash, true)
		// 释放关联在途租约并获取原始指纹与订阅 ID
		releasedLeases := c.releaseLeasesByHash(hash)
		var subID int64
		fp := hash
		if len(releasedLeases) > 0 {
			subID = releasedLeases[0].Key.SubscribeID
			if releasedLeases[0].Fingerprint != "" {
				fp = releasedLeases[0].Fingerprint
			}
		}
		reason := fmt.Sprintf("死种停滞超过 %v 且进度为 0，自动拉黑换源", c.deps.StalledThreshold)
		_ = c.deps.Repo.RecordDownloadFailure(ctx, DownloadFailureRecord{
			Fingerprint: fp,
			InfoHash:    hash,
			Title:       item.Title,
			SubscribeID: subID,
			Reason:      reason,
			FailedAt:    now,
			CooldownEnd: now.Add(DefaultFailureCooldown),
		})
		if fp != hash {
			_ = c.deps.Repo.RecordDownloadFailure(ctx, DownloadFailureRecord{
				Fingerprint: hash,
				InfoHash:    hash,
				Title:       item.Title,
				SubscribeID: subID,
				Reason:      reason,
				FailedAt:    now,
				CooldownEnd: now.Add(DefaultFailureCooldown),
			})
		}
		if c.deps.Logger != nil {
			c.deps.Logger.WarnContext(ctx, "清理停滞死种并拉黑换源",
				"sub_id", subID,
				"downloader", item.Downloader,
				"title", item.Title,
				"hash", hash,
				"reason", reason,
			)
		}
		if c.deps.Events != nil {
			c.deps.Events.Publish(ctx, domain.EventDownloadFailed, map[string]any{
				"download_hash": hash,
				"title":         item.Title,
				"subscribe_id":  subID,
				"reason":        "stalled_zero_progress",
			})
		}
		reapedHashes = append(reapedHashes, hash)
	}
	return reapedHashes, nil
}

// BackfillSubscribeFromParsed 存量核心特性：首次下载自动回填 压制者@官组 / 分辨率 / 来源 / 特效。
// 同步记录自动回填字段名至 Note["backfill_fields"]，防止开启洗版时被自身回填的低规格字段锁死高档洗版源。
func BackfillSubscribeFromParsed(sub *SubscribeRecord, parsed *domain.ParsedMedia) {
	if sub == nil || parsed == nil {
		return
	}
	markBackfilled := func(field string) {
		if sub.Note == nil {
			sub.Note = make(map[string]any)
		}
		var list []string
		switch raw := sub.Note["backfill_fields"].(type) {
		case []string:
			list = append(list, raw...)
		case []any:
			for _, it := range raw {
				if s, ok := it.(string); ok && s != "" {
					list = append(list, s)
				}
			}
		}
		list = appendUniqueStr(list, field)
		sub.Note["backfill_fields"] = list
	}
	if sub.Resolution == "" && parsed.ResourcePix != "" {
		sub.Resolution = parsed.ResourcePix
		markBackfilled("resolution")
	}
	if sub.Quality == "" && parsed.ResourceType != "" {
		sub.Quality = parsed.ResourceType
		markBackfilled("quality")
	}
	if sub.Effect == "" && parsed.ResourceEffect != "" {
		sub.Effect = parsed.ResourceEffect
		markBackfilled("effect")
	}
	// 优先保留完整 "压制者@官组" 或双轨官组标识
	if sub.Include == "" {
		group := firstNonEmptyStr(parsed.ReleaseGroupSource, parsed.ResourceTeam)
		if group != "" {
			sub.Include = group
			markBackfilled("include")
		}
	}
}

// ActiveLeasesSnapshot 返回当前所有有效在途租约（供前端「在途下载徽标」与诊断展示）。
func (c *SubscribeChain) ActiveLeasesSnapshot() []InFlightEpisodeLease {
	now := c.deps.NowFunc().UTC()
	c.leaseMu.Lock()
	defer c.leaseMu.Unlock()
	out := make([]InFlightEpisodeLease, 0, len(c.leases))
	for k, l := range c.leases {
		if now.After(l.ExpiresAt) {
			delete(c.leases, k)
			continue
		}
		out = append(out, *l)
	}
	return out
}

// ReleaseLeasesByHash 公开释放指定 download_hash 关联的全部剩余在途租约，返回释放条数。
// 用于半季包/分卷包整理完成后立即解锁未包含集数，避免剩余缺集卡死在途等待 6h 死种巡检。
func (c *SubscribeChain) ReleaseLeasesByHash(hash string) int {
	if c == nil || strings.TrimSpace(hash) == "" {
		return 0
	}
	return len(c.releaseLeasesByHash(hash))
}

// ReleaseLeasesBySubscribeID 释放指定订阅 ID 关联的全部在途占坑租约（供订阅删除或重建时防租约残留污染新订阅）。
func (c *SubscribeChain) ReleaseLeasesBySubscribeID(subID int64) int {
	if c == nil || subID <= 0 {
		return 0
	}
	c.leaseMu.Lock()
	defer c.leaseMu.Unlock()
	released := 0
	for k := range c.leases {
		if k.SubscribeID == subID {
			delete(c.leases, k)
			released++
		}
	}
	return released
}

func buildCandidateDecisionRecord(
	candID string,
	vp effectiveVersionPlan,
	t domain.TorrentInfo,
	episodes []int,
	isSeasonPack bool,
	outcome, reason string,
	dec *domain.FilterDecision,
	existingScore int,
) CandidateDecisionRecord {
	rec := CandidateDecisionRecord{
		CandidateID:   candID,
		Title:         t.Title,
		Description:   t.Description,
		SiteName:      t.SiteName,
		SiteDomain:    t.SiteDomain,
		Enclosure:     t.Enclosure,
		PageURL:       t.PageURL,
		InfoHash:      t.InfoHash,
		Size:          t.Size,
		Seeders:       t.Seeders,
		Episodes:      episodes,
		IsSeasonPack:  isSeasonPack,
		Outcome:       outcome,
		Reason:        reason,
		ExistingScore: existingScore,
	}
	if vp.MultiVersion {
		rec.VersionID = vp.VersionID
	}
	if dec != nil {
		rec.TierName = dec.TierName
		rec.L3Score = dec.L3Score
		rec.EncodedPriority = dec.EncodedPriority
		rec.Traces = dec.Traces
	}
	return rec
}

// ---------- 内部辅助函数 ----------

type allSubscribeLister interface {
	ListAllSubscribes(ctx context.Context) ([]*SubscribeRecord, error)
}

func normalizeSubscribeSeasonForDedup(s *SubscribeRecord) int {
	if s == nil || s.Type == domain.MediaTypeMovie {
		return 0
	}
	if isExplicitSpecialSeason(s) {
		return 0
	}
	if s.Season <= 0 {
		return 1
	}
	return s.Season
}

func sameInt64Set(a, b []int64) bool {
	if len(a) != len(b) {
		return false
	}
	if len(a) == 0 {
		return true
	}
	m := make(map[int64]int, len(a))
	for _, v := range a {
		m[v]++
	}
	for _, v := range b {
		if m[v] <= 0 {
			return false
		}
		m[v]--
	}
	return true
}

func int64SetsDisjoint(a, b []int64) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	setA := make(map[int64]struct{}, len(a))
	for _, v := range a {
		setA[v] = struct{}{}
	}
	for _, v := range b {
		if _, ok := setA[v]; ok {
			return false
		}
	}
	return true
}

func normalizeSubscribeEpisodeGroup(eg *string) string {
	if eg == nil {
		return ""
	}
	return strings.TrimSpace(*eg)
}

func (c *SubscribeChain) findDuplicateSubscribe(ctx context.Context, sub *SubscribeRecord) (*SubscribeRecord, error) {
	if sub == nil || c.deps.Repo == nil {
		return nil, nil
	}
	doubanID := strings.TrimSpace(sub.DoubanID)
	hasExternalID := sub.TMDBID > 0 || doubanID != "" || sub.BangumiID > 0
	wantName := strings.TrimSpace(sub.Name)
	wantYear := strings.TrimSpace(sub.Year)
	if !hasExternalID && wantName == "" {
		return nil, nil
	}
	var (
		list []*SubscribeRecord
		err  error
	)
	if lister, ok := any(c.deps.Repo).(allSubscribeLister); ok {
		list, err = lister.ListAllSubscribes(ctx)
	} else {
		list, err = c.deps.Repo.ListActiveSubscribes(ctx)
	}
	if err != nil {
		return nil, err
	}
	wantType := domain.NormalizeMediaType(string(sub.Type))
	wantSeason := normalizeSubscribeSeasonForDedup(sub)
	wantEG := normalizeSubscribeEpisodeGroup(sub.EpisodeGroup)
	for _, ex := range list {
		if ex == nil {
			continue
		}
		if domain.NormalizeMediaType(string(ex.Type)) != wantType {
			continue
		}
		if hasExternalID {
			sameID := (sub.TMDBID > 0 && ex.TMDBID == sub.TMDBID) ||
				(doubanID != "" && strings.EqualFold(strings.TrimSpace(ex.DoubanID), doubanID)) ||
				(sub.BangumiID > 0 && ex.BangumiID == sub.BangumiID)
			if !sameID {
				continue
			}
			// 新旧订阅均显式绑定非空站点且站点集合互不相交时，允许同片分站双订阅共存（与无外部 ID 分支策略一致）
			if int64SetsDisjoint(sub.Sites, ex.Sites) {
				continue
			}
		} else {
			// 手填新建（无外部媒体 ID）时回退按「规范化片名 + 年份」兜底防重；
			// 若两者均无外部 ID 且显式绑定了不同站点集合，则允许分站并行订阅。
			if !strings.EqualFold(strings.TrimSpace(ex.Name), wantName) {
				continue
			}
			exYear := strings.TrimSpace(ex.Year)
			if wantYear != "" && exYear != "" && wantYear != exYear {
				continue
			}
			exHasExternalID := ex.TMDBID > 0 || strings.TrimSpace(ex.DoubanID) != "" || ex.BangumiID > 0
			if !exHasExternalID && !sameInt64Set(sub.Sites, ex.Sites) {
				continue
			}
		}
		if normalizeSubscribeSeasonForDedup(ex) != wantSeason {
			continue
		}
		if normalizeSubscribeEpisodeGroup(ex.EpisodeGroup) != wantEG {
			continue
		}
		return ex, nil
	}
	return nil, nil
}

// filterProfileProvider 定义可选规则组读取窄接口（由 internal/filter.Engine 自动满足，零跨层依赖）。
type filterProfileProvider interface {
	GetProfile(name string) (domain.StructuredFilterProfile, bool)
}

type subscribeUserSnapshot struct {
	State            string
	Keyword          string
	UserNote         string
	Quality          string
	Resolution       string
	Effect           string
	Include          string
	Exclude          string
	ReleaseGroup  string
	EpisodeOffset string
	TargetStorage string
}

func cloneSubscribeUserSnapshot(sub *SubscribeRecord) subscribeUserSnapshot {
	if sub == nil {
		return subscribeUserSnapshot{}
	}
	return subscribeUserSnapshot{
		State:         sub.State,
		Keyword:       sub.Keyword,
		UserNote:      sub.UserNote,
		Quality:       sub.Quality,
		Resolution:    sub.Resolution,
		Effect:        sub.Effect,
		Include:       sub.Include,
		Exclude:       sub.Exclude,
		ReleaseGroup:  sub.ReleaseGroup,
		EpisodeOffset: sub.EpisodeOffset,
		TargetStorage: sub.TargetStorage,
	}
}

func (c *SubscribeChain) rebaseAndSaveLocked(ctx context.Context, sub *SubscribeRecord) error {
	return c.rebaseAndSaveWithSnapshotLocked(ctx, sub, subscribeUserSnapshot{}, nil)
}

// rebaseAndSaveWithSnapshotLocked 写前 Rebase：合并并发写入的 DecisionSummary 轮次与用户编辑字段，
// 防止异步首搜或后台巡检用陈旧快照覆盖用户刚刚通过 PUT / SaveSubscribe 写入的数据。
func (c *SubscribeChain) rebaseAndSaveWithSnapshotLocked(
	ctx context.Context,
	sub *SubscribeRecord,
	initSnap subscribeUserSnapshot,
	appendedRound *DecisionRoundSummary,
) error {
	if latest, err := c.deps.Repo.GetSubscribe(ctx, sub.ID); err == nil && latest != nil {
		if latest.State == SubscribeStatePaused || latest.State == SubscribeStatePending {
			sub.State = latest.State
		}
		if latest.Keyword != initSnap.Keyword && sub.Keyword == initSnap.Keyword {
			sub.Keyword = latest.Keyword
		}
		if latest.UserNote != initSnap.UserNote && sub.UserNote == initSnap.UserNote {
			sub.UserNote = latest.UserNote
			if sub.Note == nil {
				sub.Note = make(map[string]any)
			}
			if latest.UserNote != "" {
				sub.Note["user_note"] = latest.UserNote
			} else {
				delete(sub.Note, "user_note")
			}
		}
		if latest.Quality != initSnap.Quality && sub.Quality == initSnap.Quality {
			sub.Quality = latest.Quality
		}
		if latest.Resolution != initSnap.Resolution && sub.Resolution == initSnap.Resolution {
			sub.Resolution = latest.Resolution
		}
		if latest.Effect != initSnap.Effect && sub.Effect == initSnap.Effect {
			sub.Effect = latest.Effect
		}
		if latest.Include != initSnap.Include && sub.Include == initSnap.Include {
			sub.Include = latest.Include
		}
		if latest.Exclude != initSnap.Exclude && sub.Exclude == initSnap.Exclude {
			sub.Exclude = latest.Exclude
		}
		if latest.ReleaseGroup != initSnap.ReleaseGroup && sub.ReleaseGroup == initSnap.ReleaseGroup {
			sub.ReleaseGroup = latest.ReleaseGroup
		}
		if latest.EpisodeOffset != initSnap.EpisodeOffset && sub.EpisodeOffset == initSnap.EpisodeOffset {
			sub.EpisodeOffset = latest.EpisodeOffset
		}
		if latest.TargetStorage != initSnap.TargetStorage && sub.TargetStorage == initSnap.TargetStorage {
			sub.TargetStorage = latest.TargetStorage
		}

		// 关键并发保护：保留 latest.DecisionSummary 中由外部并发写入的轮次（如测试或强放写入），再合入本轮新增
		if latest.DecisionSummary != nil && len(latest.DecisionSummary.Rounds) > 0 {
			ensureDecisionHistory(sub)
			merged := make([]DecisionRoundSummary, 0, len(latest.DecisionSummary.Rounds)+1)
			seen := make(map[string]bool, len(latest.DecisionSummary.Rounds)+len(sub.DecisionSummary.Rounds))
			for _, r := range latest.DecisionSummary.Rounds {
				if r.RoundID != "" {
					seen[r.RoundID] = true
				}
				merged = append(merged, r)
			}
			for _, r := range sub.DecisionSummary.Rounds {
				if r.RoundID != "" && seen[r.RoundID] {
					continue
				}
				if r.RoundID != "" {
					seen[r.RoundID] = true
				}
				merged = append(merged, r)
			}
			if appendedRound != nil && appendedRound.RoundID != "" && !seen[appendedRound.RoundID] {
				cp := *appendedRound
				cp.Candidates = trimRoundCandidates(cp.Candidates, MaxDecisionCandidatesPerRound)
				merged = append(merged, cp)
			}
			if len(merged) > MaxDecisionRounds {
				merged = merged[len(merged)-MaxDecisionRounds:]
			}
			sub.DecisionSummary.Rounds = merged
			if latest.DecisionSummary.HoldMode && sub.State == SubscribeStateHold {
				sub.DecisionSummary.HoldMode = true
			}
		}
	}
	cleanEmptyMissingSeasonKeys(sub)
	sub.DecisionSummary = SanitizeDecisionHistory(sub.DecisionSummary)
	sub.LastUpdate = c.deps.NowFunc().Format("2006-01-02 15:04:05")
	return c.deps.Repo.SaveSubscribe(ctx, sub)
}

func cleanEmptyMissingSeasonKeys(sub *SubscribeRecord) {
	if sub.MissingEpisodes == nil {
		return
	}
	for k, eps := range sub.MissingEpisodes {
		if len(eps) == 0 {
			delete(sub.MissingEpisodes, k)
		}
	}
}

func (c *SubscribeChain) getActiveLease(key EpisodeLeaseKey, now time.Time) (*InFlightEpisodeLease, bool) {
	c.leaseMu.Lock()
	defer c.leaseMu.Unlock()
	l, ok := c.leases[key]
	if !ok {
		return nil, false
	}
	if now.After(l.ExpiresAt) {
		delete(c.leases, key)
		return nil, false
	}
	cp := *l
	return &cp, true
}

func (c *SubscribeChain) putLease(l InFlightEpisodeLease) {
	c.leaseMu.Lock()
	defer c.leaseMu.Unlock()
	cp := l
	c.leases[l.Key] = &cp
}

func (c *SubscribeChain) deleteLease(key EpisodeLeaseKey) {
	c.leaseMu.Lock()
	defer c.leaseMu.Unlock()
	delete(c.leases, key)
}

func (c *SubscribeChain) releaseLeasesByHash(hash string) []InFlightEpisodeLease {
	norm := strings.ToLower(strings.TrimSpace(hash))
	c.leaseMu.Lock()
	defer c.leaseMu.Unlock()
	var removed []InFlightEpisodeLease
	for k, l := range c.leases {
		if strings.EqualFold(l.DownloadHash, norm) {
			removed = append(removed, *l)
			delete(c.leases, k)
		}
	}
	return removed
}

func (c *SubscribeChain) cancelSupersededLeases(
	ctx context.Context,
	sub *SubscribeRecord,
	versionID string,
	eps []int,
	newTitle string,
	newDec *domain.FilterDecision,
	upgradeDelta int,
	protectedHashes map[string]bool,
) {
	if c.deps.Dispatcher == nil {
		return
	}
	if upgradeDelta <= 0 {
		upgradeDelta = 10
	}
	cancelled := make(map[string]struct{})
	for _, ep := range eps {
		key := EpisodeLeaseKey{SubscribeID: sub.ID, Season: sub.Season, Episode: ep, VersionID: versionID}
		if old, ok := c.getActiveLease(key, c.deps.NowFunc().UTC()); ok && old.DownloadHash != "" {
			lowHash := strings.ToLower(strings.TrimSpace(old.DownloadHash))
			if protectedHashes != nil && protectedHashes[lowHash] {
				continue
			}
			if newDec != nil && !domain.ShouldUpgrade(*newDec, old.EncodedPriority, upgradeDelta) {
				continue
			}
			if _, done := cancelled[lowHash]; !done {
				cancelled[lowHash] = struct{}{}
				_ = c.deps.Dispatcher.CancelDownload(ctx, old.Downloader, old.DownloadHash, true)
				if c.deps.Logger != nil {
					c.deps.Logger.InfoContext(ctx, "高优候选抢占取消低优在途下载",
						"sub_id", sub.ID,
						"name", sub.Name,
						"season", sub.Season,
						"version_id", versionID,
						"downloader", old.Downloader,
						"old_hash", old.DownloadHash,
						"old_title", old.TorrentTitle,
						"title", newTitle,
						"episodes", eps,
					)
				}
			}
			c.deleteLease(key)
		}
	}
}

func ensureDecisionHistory(sub *SubscribeRecord) {
	if sub.DecisionSummary == nil {
		sub.DecisionSummary = &SubscribeDecisionHistory{}
	}
}

func trimRoundCandidates(candidates []CandidateDecisionRecord, maxCount int) []CandidateDecisionRecord {
	if maxCount <= 0 || len(candidates) <= maxCount {
		return candidates
	}
	pinned := make([]CandidateDecisionRecord, 0, maxCount)
	rejected := make([]CandidateDecisionRecord, 0, len(candidates))
	skipped := make([]CandidateDecisionRecord, 0, len(candidates))
	for _, c := range candidates {
		switch c.Outcome {
		case "selected", "forced":
			pinned = append(pinned, c)
		case "rejected_l1", "rejected_variant", "rejected_blacklisted":
			rejected = append(rejected, c)
		default:
			skipped = append(skipped, c)
		}
	}
	if len(pinned) >= maxCount {
		return pinned[:maxCount]
	}
	sortByPriority := func(items []CandidateDecisionRecord) {
		sort.SliceStable(items, func(i, j int) bool {
			if items[i].EncodedPriority != items[j].EncodedPriority {
				return items[i].EncodedPriority > items[j].EncodedPriority
			}
			if items[i].L3Score != items[j].L3Score {
				return items[i].L3Score > items[j].L3Score
			}
			return items[i].Seeders > items[j].Seeders
		})
	}
	sortByPriority(rejected)
	sortByPriority(skipped)

	remaining := maxCount - len(pinned)
	// 为规则未通过/黑名单候选预留代表性名额，防止大量高分已覆盖候选将其全部挤出明细 Tab
	rejQuota := remaining / 3
	if rejQuota < 20 {
		rejQuota = 20
	}
	if rejQuota > remaining {
		rejQuota = remaining
	}
	takeRej := len(rejected)
	if takeRej > rejQuota {
		takeRej = rejQuota
	}
	takeSkip := len(skipped)
	if takeSkip > remaining-takeRej {
		takeSkip = remaining - takeRej
	}
	// 若 skipped 未用满剩余额度，把富余名额继续补给 rejected
	if extra := remaining - takeRej - takeSkip; extra > 0 && takeRej < len(rejected) {
		addRej := len(rejected) - takeRej
		if addRej > extra {
			addRej = extra
		}
		takeRej += addRej
	}

	out := make([]CandidateDecisionRecord, 0, len(pinned)+takeRej+takeSkip)
	out = append(out, pinned...)
	out = append(out, skipped[:takeSkip]...)
	out = append(out, rejected[:takeRej]...)
	return out
}

func appendDecisionRound(sub *SubscribeRecord, round DecisionRoundSummary) {
	ensureDecisionHistory(sub)
	round.Candidates = trimRoundCandidates(round.Candidates, MaxDecisionCandidatesPerRound)
	sub.DecisionSummary.Rounds = append(sub.DecisionSummary.Rounds, round)
	if len(sub.DecisionSummary.Rounds) > MaxDecisionRounds {
		sub.DecisionSummary.Rounds = sub.DecisionSummary.Rounds[len(sub.DecisionSummary.Rounds)-MaxDecisionRounds:]
	}
}

func TorrentFingerprint(t domain.TorrentInfo) string {
	if h := strings.ToLower(strings.TrimSpace(t.InfoHash)); h != "" {
		return h
	}
	raw := strings.TrimSpace(t.Enclosure)
	if raw == "" {
		raw = strings.ToLower(strings.TrimSpace(t.SiteDomain)) + "|" + strings.ToLower(strings.TrimSpace(t.Title))
	}
	return shortHash(raw)
}

func shortHash(s string) string {
	sum := sha1.Sum([]byte(s))
	return hex.EncodeToString(sum[:8])
}

func isExplicitSpecialSeason(sub *SubscribeRecord) bool {
	if sub == nil || sub.Type != domain.MediaTypeTV || sub.Season != 0 {
		return false
	}
	if sub.Note != nil {
		if b, ok := sub.Note["explicit_season_zero"].(bool); ok && b {
			return true
		}
		if b, ok := sub.Note["special_season"].(bool); ok && b {
			return true
		}
	}
	if sub.MissingEpisodes != nil {
		if _, ok := sub.MissingEpisodes["0"]; ok {
			return true
		}
	}
	return false
}

func subscribeSeasonKey(sub *SubscribeRecord) string {
	if sub == nil {
		return "1"
	}
	if isExplicitSpecialSeason(sub) {
		return "0"
	}
	return strconv.Itoa(maxInt(sub.Season, 1))
}

// deriveLegacySeasonMissingEpisodes 兼容旧版 Python 存量订阅：
// 存量单版本订阅仅在 note JSON 数组记录 CompletedEpisodes 及顶层 TotalEpisode/StartEpisode/LackEpisode，未落盘 MissingEpisodes。
// 当 MissingEpisodes 缺失但 LackEpisode > 0 且 TotalEpisode > 0 时，从 [start..TotalEpisode] 剔除已完成集；
// 若剩余集数多于 LackEpisode（说明前段集数早已存在于媒体库），仅截取尾部 LackEpisode 集，防止误将已入库老集标成缺集重下。
func deriveLegacySeasonMissingEpisodes(sub *SubscribeRecord) []int {
	if sub == nil || sub.Type != domain.MediaTypeTV || sub.LackEpisode <= 0 || sub.TotalEpisode <= 0 {
		return nil
	}
	start := sub.StartEpisode
	if start <= 0 {
		start = 1
	}
	if start > sub.TotalEpisode {
		return nil
	}
	done := make(map[int]bool, len(sub.CompletedEpisodes))
	for _, ep := range sub.CompletedEpisodes {
		if ep > 0 {
			done[ep] = true
		}
	}
	fullDiff := make([]int, 0, sub.TotalEpisode-start+1)
	for ep := start; ep <= sub.TotalEpisode; ep++ {
		if !done[ep] {
			fullDiff = append(fullDiff, ep)
		}
	}
	if len(fullDiff) == 0 {
		return nil
	}
	if len(fullDiff) > sub.LackEpisode {
		return fullDiff[len(fullDiff)-sub.LackEpisode:]
	}
	return fullDiff
}

func getSeasonMissingEpisodes(sub *SubscribeRecord) []int {
	if sub == nil {
		return nil
	}
	if sub.MissingEpisodes != nil {
		if sub.Season == 0 {
			if eps, ok := sub.MissingEpisodes["0"]; ok && len(eps) > 0 {
				out := make([]int, len(eps))
				copy(out, eps)
				sort.Ints(out)
				return out
			}
		}
		key := strconv.Itoa(maxInt(sub.Season, 1))
		if eps, ok := sub.MissingEpisodes[key]; ok {
			out := make([]int, len(eps))
			copy(out, eps)
			sort.Ints(out)
			return out
		}
	}
	return deriveLegacySeasonMissingEpisodes(sub)
}

func expectedEpisodeRange(sub *SubscribeRecord) []int {
	if sub == nil {
		return nil
	}
	if sub.Type == domain.MediaTypeMovie {
		return []int{0}
	}
	if sub.TotalEpisode > 0 {
		start := sub.StartEpisode
		if start <= 0 {
			start = 1
		}
		if start > sub.TotalEpisode {
			return nil
		}
		out := make([]int, 0, sub.TotalEpisode-start+1)
		for ep := start; ep <= sub.TotalEpisode; ep++ {
			out = append(out, ep)
		}
		return out
	}
	// 无 TotalEpisode 时退化为已有缺失集与已完成集的并集
	set := make(map[int]bool)
	for _, ep := range getSeasonMissingEpisodes(sub) {
		set[ep] = true
	}
	for _, ep := range sub.CompletedEpisodes {
		if ep > 0 {
			set[ep] = true
		}
	}
	out := make([]int, 0, len(set))
	for ep := range set {
		out = append(out, ep)
	}
	sort.Ints(out)
	return out
}

func getEffectiveMissingEpisodes(sub *SubscribeRecord) []int {
	if sub == nil {
		return nil
	}
	if len(sub.VersionRules) == 0 {
		return getSeasonMissingEpisodes(sub)
	}
	enabledRules := enabledVersionRules(sub)
	if len(enabledRules) == 0 {
		return getSeasonMissingEpisodes(sub)
	}
	allExpected := expectedEpisodeRange(sub)
	if len(allExpected) == 0 {
		return getSeasonMissingEpisodes(sub)
	}
	mode := strings.ToLower(strings.TrimSpace(sub.VersionMode))
	if mode == "any" {
		// any 模式：所有启用版本已完成集的并集覆盖了某集即不缺
		unionDone := make(map[int]bool)
		for idx, r := range enabledRules {
			vid := r.ResolvedID(idx)
			if sub.VersionProgress != nil {
				for _, ep := range sub.VersionProgress[vid].CompletedEpisodes {
					unionDone[ep] = true
				}
			}
		}
		var out []int
		for _, ep := range allExpected {
			if ep > 0 && !unionDone[ep] {
				out = append(out, ep)
			}
		}
		return out
	}
	// all 模式（默认多版本）：只要有任意启用版本尚未完成该集，则仍属待补搜缺集
	missingSet := make(map[int]bool)
	for idx, r := range enabledRules {
		vid := r.ResolvedID(idx)
		done := make(map[int]bool)
		if sub.VersionProgress != nil {
			for _, ep := range sub.VersionProgress[vid].CompletedEpisodes {
				done[ep] = true
			}
		}
		for _, ep := range allExpected {
			if ep > 0 && !done[ep] {
				missingSet[ep] = true
			}
		}
	}
	out := make([]int, 0, len(missingSet))
	for ep := range missingSet {
		out = append(out, ep)
	}
	sort.Ints(out)
	return out
}

func enabledVersionRules(sub *SubscribeRecord) []VersionRule {
	if sub == nil || len(sub.VersionRules) == 0 {
		return nil
	}
	out := make([]VersionRule, 0, len(sub.VersionRules))
	for _, r := range sub.VersionRules {
		if r.IsEnabled() {
			out = append(out, r)
		}
	}
	return out
}

func findVersionRuleByID(sub *SubscribeRecord, versionID string) *VersionRule {
	if sub == nil {
		return nil
	}
	for idx := range sub.VersionRules {
		if sub.VersionRules[idx].ResolvedID(idx) == versionID {
			return &sub.VersionRules[idx]
		}
	}
	return nil
}

func hasEnabledBestVersionRule(sub *SubscribeRecord) bool {
	if sub == nil {
		return false
	}
	for _, r := range sub.VersionRules {
		if r.IsEnabled() && (r.resolvedBestVersion() || r.HoldForBest) {
			return true
		}
	}
	return false
}

// singleEnabledNonBestVersionRule 判断订阅是否处于「仅 1 条启用中的非洗版版本规则」模式（允许带字幕组/站点等过滤条件）。
// 该模式下 Emby/本地媒体库已有集数应同步回写至该版本进度，避免已入库集数被反复重下。
func singleEnabledNonBestVersionRule(sub *SubscribeRecord) (int, *VersionRule, bool) {
	if sub == nil || sub.BestVersion || len(sub.VersionRules) == 0 {
		return -1, nil, false
	}
	foundIdx := -1
	for idx := range sub.VersionRules {
		if !sub.VersionRules[idx].IsEnabled() {
			continue
		}
		if foundIdx >= 0 {
			return -1, nil, false
		}
		foundIdx = idx
	}
	if foundIdx < 0 {
		return -1, nil, false
	}
	rule := &sub.VersionRules[foundIdx]
	if rule.resolvedBestVersion() {
		return -1, nil, false
	}
	return foundIdx, rule, true
}

func hasAnyCompletedEpisode(sub *SubscribeRecord) bool {
	if sub == nil {
		return false
	}
	if len(sub.CompletedEpisodes) > 0 {
		return true
	}
	for _, vp := range sub.VersionProgress {
		if len(vp.CompletedEpisodes) > 0 {
			return true
		}
	}
	return false
}

func buildEffectiveVersionPlans(sub *SubscribeRecord, targetEpisodes []int) []effectiveVersionPlan {
	if sub == nil {
		return nil
	}
	if len(sub.VersionRules) == 0 {
		profileName := ""
		if len(sub.FilterGroups) == 1 {
			profileName = sub.FilterGroups[0]
		}
		return []effectiveVersionPlan{
			{
				VersionID:       "default",
				RuleName:        "default",
				MultiVersion:    false,
				EffectiveSub:    sub,
				ProfileName:     profileName,
				Sites:           sub.Sites,
				Downloader:      sub.Downloader,
				SavePath:        sub.SavePath,
				BestVersion:     sub.BestVersion,
				BestVersionFull: sub.BestVersionFull,
				HoldForBest:     sub.HoldForBestVersion,
				UpgradeMinDelta: sub.UpgradeMinDelta,
				MissingSet:      intSliceToSet(targetEpisodes),
				CompletedSet:    intSliceToSet(sub.CompletedEpisodes),
			},
		}
	}

	targetSet := intSliceToSet(targetEpisodes)
	allExpected := expectedEpisodeRange(sub)
	enabledCount := len(enabledVersionRules(sub))
	plans := make([]effectiveVersionPlan, 0, len(sub.VersionRules))

	for idx, rule := range sub.VersionRules {
		if !rule.IsEnabled() {
			continue
		}
		vid := rule.ResolvedID(idx)
		eff := *sub
		if fgs := rule.resolvedFilterGroups(); len(fgs) > 0 {
			eff.FilterGroups = append([]string(nil), fgs...)
		}
		if strings.TrimSpace(rule.Include) != "" {
			eff.Include = rule.Include
		}
		if strings.TrimSpace(rule.Exclude) != "" {
			eff.Exclude = rule.Exclude
		}
		if strings.TrimSpace(rule.Quality) != "" {
			eff.Quality = rule.Quality
		}
		if strings.TrimSpace(rule.Resolution) != "" {
			eff.Resolution = rule.Resolution
		}
		if strings.TrimSpace(rule.Effect) != "" {
			eff.Effect = rule.Effect
		}
		if strings.TrimSpace(rule.ReleaseGroup) != "" {
			eff.ReleaseGroup = rule.ReleaseGroup
		}
		if sites := rule.resolvedSites(); len(sites) > 0 {
			eff.Sites = append([]int64(nil), sites...)
		}
		if strings.TrimSpace(rule.Downloader) != "" {
			eff.Downloader = strings.TrimSpace(rule.Downloader)
		}
		if sp := rule.resolvedSavePath(); sp != "" {
			eff.SavePath = sp
		}
		eff.BestVersion = rule.resolvedBestVersion() || sub.BestVersion
		eff.BestVersionFull = rule.BestVersionFull || sub.BestVersionFull
		eff.HoldForBestVersion = rule.HoldForBest || sub.HoldForBestVersion
		if rule.UpgradeMinDelta > 0 {
			eff.UpgradeMinDelta = rule.UpgradeMinDelta
		}

		profileName := ""
		if len(eff.FilterGroups) == 1 {
			profileName = eff.FilterGroups[0]
		}

		var vp VersionProgress
		if sub.VersionProgress != nil {
			vp = sub.VersionProgress[vid]
		}
		vCompletedSet := intSliceToSet(vp.CompletedEpisodes)
		// 兼容旧版/迁移数据与 skip_library_check=1 场景：
		// 非洗版模式下，若 version_progress.episode_priority（或单版本时的父行 episode_priority）
		// 已记录历史下过的集号，但 completed_episodes 未补齐，视作该版本已完成，彻底防止历史已下集反复重下；
		// 失败/死种场景会通过 HandleTransferFailed 主动清理对应 episode_priority，不影响换源重试。
		if !eff.BestVersion {
			for epStr, prio := range vp.EpisodePriority {
				if prio <= 0 {
					continue
				}
				if ep, err := strconv.Atoi(strings.TrimSpace(epStr)); err == nil && ep > 0 {
					vCompletedSet[ep] = true
				}
			}
			if enabledCount == 1 {
				for epStr, prio := range sub.EpisodePriority {
					if prio <= 0 {
						continue
					}
					if ep, err := strconv.Atoi(strings.TrimSpace(epStr)); err == nil && ep > 0 {
						vCompletedSet[ep] = true
					}
				}
			}
		} else if len(vCompletedSet) == 0 && len(vp.EpisodePriority) > 0 && len(sub.CompletedEpisodes) > 0 {
			parentDone := intSliceToSet(sub.CompletedEpisodes)
			for epStr, prio := range vp.EpisodePriority {
				if prio <= 0 {
					continue
				}
				if ep, err := strconv.Atoi(strings.TrimSpace(epStr)); err == nil && ep > 0 && parentDone[ep] {
					vCompletedSet[ep] = true
				}
			}
		}
		// 单条启用非洗版版本规则：兜底合并父行已完成集（覆盖指定字幕组的单版本订阅，防止已入库集被再次判为缺集）
		if enabledCount == 1 && !eff.BestVersion && len(sub.CompletedEpisodes) > 0 {
			for _, ep := range sub.CompletedEpisodes {
				if sub.Type == domain.MediaTypeMovie || ep > 0 {
					vCompletedSet[ep] = true
				}
			}
		}

		// 计算该版本本轮独立缺失集
		vMissingSet := make(map[int]bool)
		if sub.Type == domain.MediaTypeMovie {
			if len(vCompletedSet) == 0 {
				vMissingSet[0] = true
			}
		} else {
			for _, ep := range allExpected {
				if ep <= 0 || vCompletedSet[ep] {
					continue
				}
				if len(targetSet) == 0 || targetSet[ep] {
					vMissingSet[ep] = true
				}
			}
		}

		plans = append(plans, effectiveVersionPlan{
			VersionID:       vid,
			RuleName:        firstNonEmptyStr(rule.Name, vid),
			MultiVersion:    true,
			EffectiveSub:    &eff,
			ProfileName:     profileName,
			Sites:           eff.Sites,
			Downloader:      eff.Downloader,
			SavePath:        eff.SavePath,
			BestVersion:     eff.BestVersion,
			BestVersionFull: eff.BestVersionFull,
			HoldForBest:     eff.HoldForBestVersion,
			UpgradeMinDelta: eff.UpgradeMinDelta,
			MissingSet:      vMissingSet,
			CompletedSet:    vCompletedSet,
		})
	}
	return plans
}

func collectEffectiveSearchSiteIDs(
	ctx context.Context,
	sub *SubscribeRecord,
	plans []effectiveVersionPlan,
	defaultSitesFn func(context.Context) []int64,
) []int64 {
	if len(plans) <= 1 {
		siteIDs := sub.Sites
		if len(plans) == 1 && len(plans[0].Sites) > 0 {
			siteIDs = plans[0].Sites
		}
		if len(siteIDs) == 0 && defaultSitesFn != nil {
			siteIDs = defaultSitesFn(ctx)
		}
		return siteIDs
	}
	// 多版本场景：若任意启用版本未限定站点，则走全局默认站点；否则取所有版本站点并集
	seen := make(map[int64]bool)
	var merged []int64
	for _, vp := range plans {
		if len(vp.Sites) == 0 {
			if defaultSitesFn != nil {
				return defaultSitesFn(ctx)
			}
			return nil
		}
		for _, sid := range vp.Sites {
			if !seen[sid] {
				seen[sid] = true
				merged = append(merged, sid)
			}
		}
	}
	return merged
}

func reconcileMultiVersionAggregate(sub *SubscribeRecord, seasonKey string) {
	if sub == nil || len(sub.VersionRules) == 0 {
		return
	}
	enabled := enabledVersionRules(sub)
	if len(enabled) == 0 {
		return
	}
	allExpected := expectedEpisodeRange(sub)
	if sub.VersionProgress == nil {
		sub.VersionProgress = make(map[string]VersionProgress)
	}
	for idx, rule := range enabled {
		vid := rule.ResolvedID(idx)
		vp := sub.VersionProgress[vid]
		doneSet := intSliceToSet(vp.CompletedEpisodes)
		lack := 0
		if sub.Type == domain.MediaTypeMovie {
			if len(doneSet) == 0 {
				lack = 1
			}
		} else {
			for _, ep := range allExpected {
				if ep > 0 && !doneSet[ep] {
					lack++
				}
			}
		}
		vp.LackEpisode = lack
		vp.Completed = lack == 0 && len(vp.CompletedEpisodes) > 0
		if vp.Completed {
			if rule.HoldForBest || sub.HoldForBestVersion {
				vp.State = SubscribeStateHold
			} else if !rule.resolvedBestVersion() && !sub.BestVersion {
				vp.State = "C"
			} else {
				vp.State = SubscribeStateRunning
			}
		} else {
			vp.State = SubscribeStateRunning
		}
		sub.VersionProgress[vid] = vp
	}

	mode := strings.ToLower(strings.TrimSpace(sub.VersionMode))
	if sub.Type == domain.MediaTypeMovie {
		if mode == "any" {
			anyDone := false
			for idx, rule := range enabled {
				if len(sub.VersionProgress[rule.ResolvedID(idx)].CompletedEpisodes) > 0 {
					anyDone = true
					break
				}
			}
			if anyDone {
				sub.CompletedEpisodes = []int{0}
			} else {
				sub.CompletedEpisodes = nil
			}
		} else {
			allDone := true
			for idx, rule := range enabled {
				if len(sub.VersionProgress[rule.ResolvedID(idx)].CompletedEpisodes) == 0 {
					allDone = false
					break
				}
			}
			if allDone {
				sub.CompletedEpisodes = []int{0}
			} else {
				sub.CompletedEpisodes = nil
			}
		}
		return
	}

	// 剧集汇总：all 模式主完成集为各版本交集，主缺集为任一版本缺集并集；any 模式主完成集为并集
	var aggDone []int
	var aggMissing []int
	for _, ep := range allExpected {
		if ep <= 0 {
			continue
		}
		doneCount := 0
		for idx, rule := range enabled {
			vid := rule.ResolvedID(idx)
			if containsInt(sub.VersionProgress[vid].CompletedEpisodes, ep) {
				doneCount++
			}
		}
		if mode == "any" {
			if doneCount > 0 {
				aggDone = append(aggDone, ep)
			} else {
				aggMissing = append(aggMissing, ep)
			}
		} else {
			if doneCount == len(enabled) {
				aggDone = append(aggDone, ep)
			} else {
				aggMissing = append(aggMissing, ep)
			}
		}
	}
	sub.CompletedEpisodes = aggDone
	if sub.MissingEpisodes == nil {
		sub.MissingEpisodes = make(map[string][]int)
	}
	if len(aggMissing) > 0 {
		sub.MissingEpisodes[seasonKey] = aggMissing
	} else {
		delete(sub.MissingEpisodes, seasonKey)
	}
}

func (c *SubscribeChain) evaluateCollectionCompletion(ctx context.Context, sub *SubscribeRecord) (allCollected, wantHold, wantKeepBest, topTierReached bool) {
	if sub == nil {
		return false, false, false, false
	}
	if len(sub.VersionRules) == 0 {
		allCollected = (sub.Type == domain.MediaTypeMovie && len(sub.CompletedEpisodes) > 0) ||
			(sub.Type == domain.MediaTypeTV && sub.LackEpisode == 0 && len(sub.CompletedEpisodes) > 0)
		if !allCollected {
			return false, false, false, false
		}
		wantHold = sub.HoldForBestVersion
		wantKeepBest = sub.BestVersion
		profileName := ""
		if len(sub.FilterGroups) > 0 {
			profileName = sub.FilterGroups[0]
		}
		topTierReached = c.isTopTierReachedForScope(ctx, sub, "", profileName, sub.CompletedEpisodes, sub.UpgradeMinDelta)
		return allCollected, wantHold, wantKeepBest, topTierReached
	}

	enabled := enabledVersionRules(sub)
	if len(enabled) == 0 {
		return false, false, false, false
	}
	mode := strings.ToLower(strings.TrimSpace(sub.VersionMode))
	if mode == "any" {
		for idx, rule := range sub.VersionRules {
			if !rule.IsEnabled() {
				continue
			}
			vid := rule.ResolvedID(idx)
			vp := sub.VersionProgress[vid]
			if !vp.Completed {
				continue
			}
			vHold := rule.HoldForBest || sub.HoldForBestVersion
			vBest := rule.resolvedBestVersion() || sub.BestVersion
			prof := ""
			if fgs := rule.resolvedFilterGroups(); len(fgs) > 0 {
				prof = fgs[0]
			} else if len(sub.FilterGroups) > 0 {
				prof = sub.FilterGroups[0]
			}
			delta := rule.UpgradeMinDelta
			if delta <= 0 {
				delta = sub.UpgradeMinDelta
			}
			vTop := c.isTopTierReachedForScope(ctx, sub, vid, prof, vp.CompletedEpisodes, delta)
			return true, vHold, vBest, vTop
		}
		return false, false, false, false
	}

	// all 模式：必须全部启用版本均已集齐，且全部洗版版本均达顶档才归档
	allTop := true
	anyHold := false
	anyBest := false
	for idx, rule := range sub.VersionRules {
		if !rule.IsEnabled() {
			continue
		}
		vid := rule.ResolvedID(idx)
		vp := sub.VersionProgress[vid]
		if !vp.Completed {
			return false, false, false, false
		}
		vHold := rule.HoldForBest || sub.HoldForBestVersion
		vBest := rule.resolvedBestVersion() || sub.BestVersion
		if vHold {
			anyHold = true
		}
		if vBest {
			anyBest = true
		}
		if vHold || vBest {
			prof := ""
			if fgs := rule.resolvedFilterGroups(); len(fgs) > 0 {
				prof = fgs[0]
			} else if len(sub.FilterGroups) > 0 {
				prof = sub.FilterGroups[0]
			}
			delta := rule.UpgradeMinDelta
			if delta <= 0 {
				delta = sub.UpgradeMinDelta
			}
			if !c.isTopTierReachedForScope(ctx, sub, vid, prof, vp.CompletedEpisodes, delta) {
				allTop = false
			}
		}
	}
	return true, anyHold, anyBest, allTop
}

func (c *SubscribeChain) isTopTierReachedForScope(
	ctx context.Context,
	sub *SubscribeRecord,
	versionID string,
	profileName string,
	completedEps []int,
	upgradeDelta int,
) bool {
	if isTopTierReached(sub) {
		return true
	}
	if len(completedEps) == 0 || c.deps.Filter == nil {
		return false
	}
	provider, ok := c.deps.Filter.(filterProfileProvider)
	if !ok {
		return false
	}
	profile, found := resolveFilterProfileFromProvider(provider, profileName)
	if !found {
		return false
	}
	tierCount := len(profile.L2Tiers)
	if tierCount < 1 {
		tierCount = 1
	}
	maxPossibleL3 := 0
	for _, w := range profile.L3Weights {
		if w.Weight > 0 {
			maxPossibleL3 += w.Weight
		}
	}
	if upgradeDelta <= 0 {
		upgradeDelta = profile.UpgradeMinDelta
	}
	if upgradeDelta <= 0 {
		upgradeDelta = 10
	}

	for _, ep := range completedEps {
		enc, _, _ := c.EvaluateExistingMediaBaselineForVersion(ctx, sub, versionID, profileName, ep)
		if enc <= 0 {
			return false
		}
		tierIdx, curL3 := domain.DecodePriority(enc, tierCount)
		if tierIdx > 0 {
			return false
		}
		// 仅当数学上剩余正向 L3 权重总和已小于洗版门槛（绝无任何候选可再触发 ShouldUpgrade）时判定封顶！
		if (maxPossibleL3 - curL3) >= upgradeDelta {
			return false
		}
	}
	return true
}

func resolveFilterProfileFromProvider(p filterProfileProvider, name string) (domain.StructuredFilterProfile, bool) {
	trimmed := strings.TrimSpace(name)
	if trimmed != "" {
		if prof, ok := p.GetProfile(trimmed); ok {
			return prof, true
		}
	}
	for _, alias := range []string{"default", "Default", "DEFAULT", "默认"} {
		if prof, ok := p.GetProfile(alias); ok {
			return prof, true
		}
	}
	return domain.StructuredFilterProfile{}, false
}

// evalEpisodeOffsetFormula 解析常见集数偏移算术表达式（支持 EP-12 / EP+1 / 2*EP-1 / EP*2+1 / -12 / +12 / 12）。
func evalEpisodeOffsetFormula(expr string, ep int) (int, bool) {
	raw := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(expr), " ", ""))
	if raw == "" {
		return ep, true
	}
	// 纯整数偏移：如 "-12"、"+1"、"12"
	if n, err := strconv.Atoi(raw); err == nil {
		return ep + n, true
	}
	// 线性表达式：[a*]EP[*b][+c|-c]
	reLinear := regexp.MustCompile(`^(?:(\d+)\*)?EP(?:\*(\d+))?(?:([+-])(\d+))?$`)
	m := reLinear.FindStringSubmatch(raw)
	if m == nil {
		return ep, false
	}
	val := ep
	if m[1] != "" {
		if k, err := strconv.Atoi(m[1]); err == nil {
			val *= k
		}
	}
	if m[2] != "" {
		if k, err := strconv.Atoi(m[2]); err == nil {
			val *= k
		}
	}
	if m[3] != "" && m[4] != "" {
		if b, err := strconv.Atoi(m[4]); err == nil {
			if m[3] == "-" {
				val -= b
			} else {
				val += b
			}
		}
	}
	return val, true
}

// ApplyEpisodeOffset 对原始集号列表应用订阅集数偏移公式（如 EP-10 / EP+1 / 2*EP-1），过滤非正数并去重升序返回。
func ApplyEpisodeOffset(expr string, eps []int) []int {
	if strings.TrimSpace(expr) == "" || len(eps) == 0 {
		return eps
	}
	out := make([]int, 0, len(eps))
	for _, ep := range eps {
		mapped, ok := evalEpisodeOffsetFormula(expr, ep)
		if !ok {
			return eps
		}
		if mapped > 0 {
			out = appendUniqueInt(out, mapped)
		}
	}
	sort.Ints(out)
	return out
}

func applyEpisodeOffset(expr string, eps []int) []int {
	return ApplyEpisodeOffset(expr, eps)
}

var (
	reExplicitSingleEpInTitle = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:S\d{1,2}E\d{1,4}|EP\d{1,4}|E\d{2,4})(?:$|[^A-Za-z0-9-])|第\s*\d{1,4}\s*[集话話]`)
	reExplicitRangeEpInTitle  = regexp.MustCompile(`(?i)(?:S\d{1,2}E\d{1,4}\s*[-~]\s*E?\d{1,4}|EP?\d{1,4}\s*[-~]\s*(?:EP?)?\d{1,4}|第\s*\d{1,4}\s*[-~至到]\s*\d{1,4}\s*[集话話])`)
	reExplicitSeasonPackHint  = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:complete|full|season[\s._-]*\d{1,2}|S\d{1,2}(?:[-~]S\d{1,2})?)(?:$|[^A-Za-z0-9])|全\s*\d*\s*[集话話季]|全集|合集|整季|完结`)
	reCustomWordAnchorStrip   = regexp.MustCompile(`\{\[[^\]]*\]\}`)
	reSubDescTagPrefix        = regexp.MustCompile(`^(?:\[[^\]]{1,24}\]|【[^】]{1,24}】)\s*`)
	reSubDescSeasonEpTail     = regexp.MustCompile(`(?i)\s*(?:第\s*(?:\d+|[一二三四五六七八九十百]+)\s*[季部集话話期]|全\s*\d+\s*[集话話]|更新至.*|S\d{1,2}(?:E\d{1,4})?(?:[-~]E?\d{1,4})?|(?:19|20)\d{2}年?).*$`)
)

func parseSubscribeCustomWords(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	out := make([]string, 0, len(lines))
	for _, ln := range lines {
		noCR := strings.TrimRight(ln, "\r\n")
		trimmed := strings.TrimSpace(noCR)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if strings.Contains(noCR, "=>") {
			out = append(out, strings.TrimLeft(noCR, " \t"))
		} else {
			out = append(out, trimmed)
		}
	}
	return out
}

func (c *SubscribeChain) parseCandidate(ctx context.Context, tor domain.TorrentInfo, sub *SubscribeRecord) *domain.ParsedMedia {
	if c == nil || c.deps.Recognizer == nil {
		return nil
	}
	var extraWords []string
	if sub != nil {
		extraWords = parseSubscribeCustomWords(sub.CustomWords)
	}
	if len(extraWords) > 0 {
		if ext, ok := c.deps.Recognizer.(labelAndWordRecognizer); ok {
			if pm, err := ext.ParseWithExtra(ctx, tor.Title, tor.Description, tor.Labels, extraWords); err == nil && pm != nil {
				return pm
			}
		}
	}
	if len(tor.Labels) > 0 {
		if lr, ok := c.deps.Recognizer.(labelRecognizer); ok {
			if pm, err := lr.ParseWithLabels(ctx, tor.Title, tor.Description, tor.Labels); err == nil && pm != nil {
				return pm
			}
		}
	}
	pm, _ := c.deps.Recognizer.Parse(ctx, tor.Title, tor.Description, nil, false)
	return pm
}

func extractCustomWordTargetAliases(raw string) []string {
	words := parseSubscribeCustomWords(raw)
	if len(words) == 0 {
		return nil
	}
	var out []string
	seen := make(map[string]struct{})
	for _, w := range words {
		idx := strings.Index(w, "=>")
		if idx < 0 {
			continue
		}
		rhs := w[idx+2:]
		if andIdx := strings.Index(rhs, "&&"); andIdx >= 0 {
			rhs = rhs[:andIdx]
		}
		rhs = reCustomWordAnchorStrip.ReplaceAllString(rhs, " ")
		rhs = reSubDescSeasonEpTail.ReplaceAllString(rhs, "")
		rhs = strings.TrimSpace(rhs)
		if len([]rune(normalizeRSSMatchText(rhs))) < 3 {
			continue
		}
		low := strings.ToLower(rhs)
		if _, ok := seen[low]; !ok {
			seen[low] = struct{}{}
			out = append(out, rhs)
		}
	}
	return out
}

func (c *SubscribeChain) collectSubscribeRSSAliases(ctx context.Context, sub *SubscribeRecord) []string {
	if sub == nil {
		return nil
	}
	var out []string
	seen := make(map[string]struct{})
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v == "" || len([]rune(normalizeRSSMatchText(v))) < 2 {
			return
		}
		low := strings.ToLower(v)
		if _, ok := seen[low]; !ok {
			seen[low] = struct{}{}
			out = append(out, v)
		}
	}
	for _, a := range extractCustomWordTargetAliases(sub.CustomWords) {
		add(a)
	}
	if c != nil && c.deps.MediaChain != nil && sub.TMDBID > 0 {
		cacheKey := fmt.Sprintf("%s:%d", sub.Type, sub.TMDBID)
		now := c.deps.NowFunc()
		c.aliasMu.RLock()
		entry, hit := c.aliasCache[cacheKey]
		c.aliasMu.RUnlock()
		if hit && now.Before(entry.expiresAt) {
			for _, a := range entry.aliases {
				add(a)
			}
		} else {
			dCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
			var fetched []string
			if detail, err := c.deps.MediaChain.GetDetail(dCtx, "tmdb", strconv.Itoa(sub.TMDBID), sub.Type); err == nil && detail != nil {
				if t := strings.TrimSpace(detail.EnTitle); t != "" {
					fetched = append(fetched, t)
				}
				if t := strings.TrimSpace(detail.OriginalTitle); t != "" {
					fetched = append(fetched, t)
				}
			}
			cancel()
			c.aliasMu.Lock()
			if c.aliasCache == nil {
				c.aliasCache = make(map[string]cachedMediaAliases)
			}
			c.aliasCache[cacheKey] = cachedMediaAliases{
				aliases:   fetched,
				expiresAt: now.Add(6 * time.Hour),
			}
			c.aliasMu.Unlock()
			for _, a := range fetched {
				add(a)
			}
		}
	}
	return out
}

func extractCandidateEpisodes(sub *SubscribeRecord, parsed *domain.ParsedMedia) ([]int, bool) {
	return extractCandidateEpisodesForTorrent(sub, domain.TorrentInfo{}, parsed)
}

func extractCandidateEpisodesForTorrent(sub *SubscribeRecord, tor domain.TorrentInfo, parsed *domain.ParsedMedia) ([]int, bool) {
	if sub.Type == domain.MediaTypeMovie {
		return []int{0}, false
	}
	if parsed == nil {
		return getEffectiveMissingEpisodes(sub), false
	}
	if len(parsed.EpisodeList) > 0 {
		out := append([]int(nil), parsed.EpisodeList...)
		sort.Ints(out)
		if strings.TrimSpace(sub.EpisodeOffset) != "" {
			out = applyEpisodeOffset(sub.EpisodeOffset, out)
		}
		isPack := sub.TotalEpisode > 1 && len(out) >= sub.TotalEpisode
		return out, isPack
	}
	if parsed.BeginEpisode != nil {
		start := *parsed.BeginEpisode
		end := start
		if parsed.EndEpisode != nil && *parsed.EndEpisode >= start {
			end = *parsed.EndEpisode
		}
		out := make([]int, 0, end-start+1)
		for ep := start; ep <= end; ep++ {
			out = append(out, ep)
		}
		if strings.TrimSpace(sub.EpisodeOffset) != "" {
			out = applyEpisodeOffset(sub.EpisodeOffset, out)
		}
		isPack := sub.TotalEpisode > 1 && len(out) >= sub.TotalEpisode
		return out, isPack
	}

	// 防误判守卫：若原始标题明显包含单集编号（如 S02E183 / E183 / 第183集）却因污染或规则异常未抽出集号，
	// 严禁盲目冒充全季包展开为 E01-E202 污染订阅进度与在途租约！
	rawCheck := strings.TrimSpace(tor.Title)
	if rawCheck != "" && reExplicitSingleEpInTitle.MatchString(rawCheck) && !reExplicitRangeEpInTitle.MatchString(rawCheck) {
		return nil, false
	}

	// 仅当具备明确整季/合集证据（解析出季号，或标题/副标题含 Complete/全集/合集/S01 等整季标记）时才视为全季完整包
	fullHint := strings.TrimSpace(tor.Title + " " + tor.Description)
	if parsed.BeginSeason == nil && (fullHint != "" && !reExplicitSeasonPackHint.MatchString(fullHint)) {
		return nil, false
	}
	if parsed.BeginSeason == nil && fullHint == "" {
		// 兼容旧单测仅传入 parsed（无 tor 文本）且无季号时：若既无季号也无集号则拒绝盲目全季展开
		return nil, false
	}

	// 无明确单集编号但带有季号或明确整季合集标记：视为合集/整季候选。
	// 关键护栏 1：优先消费词法引擎已解析的 parsed.TotalEpisode（如副标题「全24集」「全二十四集」），
	// 其次回退从标题/副标题抽取显式总集数上限（兼容中文数字与阿拉伯数字）。
	// 若种子明确标注了真实集数上限且小于订阅总集数（如药屋少女 24 集 vs 订阅总集 72 集、长番 300 集），
	// 必须严格按种子实际覆盖范围 [1..packCount] 展开，绝不可用 sub.TotalEpisode 虚胖展开！
	packCount := parsed.TotalEpisode
	if packCount <= 0 {
		packCount = extractExplicitPackEpisodeCount(fullHint)
	}
	if packCount > 0 && (sub.TotalEpisode <= 0 || packCount < sub.TotalEpisode) {
		out := make([]int, 0, packCount)
		for ep := 1; ep <= packCount; ep++ {
			out = append(out, ep)
		}
		if strings.TrimSpace(sub.EpisodeOffset) != "" {
			out = applyEpisodeOffset(sub.EpisodeOffset, out)
		}
		isPack := sub.TotalEpisode > 1 && len(out) >= sub.TotalEpisode
		return out, isPack
	}

	total := sub.TotalEpisode
	if total <= 0 {
		missing := getEffectiveMissingEpisodes(sub)
		if len(missing) > 0 {
			if isImplausibleSeasonPackSize(tor, parsed, fullHint, packCount, len(missing)) {
				return nil, false
			}
			return missing, true
		}
		return []int{1}, true
	}
	start := sub.StartEpisode
	if start <= 0 {
		start = 1
	}
	plannedCount := maxInt(total-start+1, 1)
	// 关键护栏 2：整季均集体积物理合理性校验。
	// 当种子没有任何单集/总集数证据、仅凭裸季号（如 `S01`）拟按全季展开多集时，若均集体积远低于对应清晰度的物理下限
	// （例如 2.31 GB 的 2160p 单集被盲目展开成 211 集 -> 11 MiB/集），直接拒绝盲目展开，根治单集误当全季包复下！
	if isImplausibleSeasonPackSize(tor, parsed, fullHint, packCount, plannedCount) {
		return nil, false
	}
	out := make([]int, 0, plannedCount)
	for ep := start; ep <= total; ep++ {
		out = append(out, ep)
	}
	return out, true
}

var (
	rePackExplicitEpisodeCount = regexp.MustCompile(`(?:(?:全|共)\s*([0-9一二三四五六七八九十百零两兩〇]{1,6})\s*[集话話期幕]|([0-9一二三四五六七八九十百零两兩〇]{1,6})\s*[集话話]\s*全|更新至(?:第)?\s*([0-9一二三四五六七八九十百零两兩〇]{1,6})\s*[集话話期幕])`)
	reStrongSeasonPackEvidence = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:complete|full[\s._-]*season|batch|season[\s._-]*pack)(?:$|[^A-Za-z0-9])|全集|合集|整季|打包|完结|完結`)
)

func isImplausibleSeasonPackCandidate(sub *SubscribeRecord, tor domain.TorrentInfo, parsed *domain.ParsedMedia) bool {
	if sub == nil || sub.Type != domain.MediaTypeTV || parsed == nil {
		return false
	}
	if parsed.BeginEpisode != nil || len(parsed.EpisodeList) > 0 {
		return false
	}
	fullHint := strings.TrimSpace(tor.Title + " " + tor.Description)
	packCount := parsed.TotalEpisode
	if packCount <= 0 {
		packCount = extractExplicitPackEpisodeCount(fullHint)
	}
	total := sub.TotalEpisode
	start := sub.StartEpisode
	if start <= 0 {
		start = 1
	}
	planned := total - start + 1
	if total <= 0 {
		planned = len(getEffectiveMissingEpisodes(sub))
	}
	return isImplausibleSeasonPackSize(tor, parsed, fullHint, packCount, planned)
}

func isImplausibleSeasonPackSize(tor domain.TorrentInfo, parsed *domain.ParsedMedia, fullHint string, explicitPackCount, plannedCount int) bool {
	// 仅对计划展开 >= 4 集且具备真实体积（>= 10 MiB，排除单测极小 stub 字节）的裸季号候选执行均集物理校验
	if plannedCount < 4 || tor.Size < 10*1024*1024 {
		return false
	}
	if explicitPackCount > 0 {
		return false
	}
	// 带有强整季打包语义词（Complete / 全集 / 合集 / 完结）且未被截断副标题时，放宽放行；
	// 若连这些标记都没有（仅有裸 S01），严格按清晰度均集物理底线校验。
	if reStrongSeasonPackEvidence.MatchString(fullHint) && !indexer.LooksTruncatedSubtitle(tor.Description) {
		return false
	}
	res := ""
	if parsed != nil {
		res = strings.ToLower(strings.TrimSpace(parsed.ResourcePix))
	}
	if res == "" {
		res = strings.ToLower(tor.Title)
	}
	var minBytesPerEp int64 = 15 * 1024 * 1024 // 默认 720p/未知清晰度底线 15 MiB/集
	switch {
	case strings.Contains(res, "2160") || strings.Contains(res, "4k") || strings.Contains(res, "uhd"):
		minBytesPerEp = 120 * 1024 * 1024 // 2160p 物理底线 120 MiB/集
	case strings.Contains(res, "1080"):
		minBytesPerEp = 40 * 1024 * 1024 // 1080p 物理底线 40 MiB/集（兼容泡面番）
	}
	avgBytes := tor.Size / int64(plannedCount)
	return avgBytes < minBytesPerEp
}

// extractExplicitPackEpisodeCount 从种子主/副标题提取明确标注的合集总集数上限（兼容阿拉伯数字与中文数字，如 "全24集" / "全二十四集" -> 24）。
func extractExplicitPackEpisodeCount(text string) int {
	if strings.TrimSpace(text) == "" {
		return 0
	}
	m := rePackExplicitEpisodeCount.FindStringSubmatch(text)
	if len(m) == 0 {
		return 0
	}
	for i := 1; i < len(m); i++ {
		if m[i] != "" {
			if n, ok := parseArabicOrChineseIntForPack(m[i]); ok && n > 0 && n <= 3000 {
				return n
			}
		}
	}
	return 0
}

func parseArabicOrChineseIntForPack(raw string) (int, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, false
	}
	if n, err := strconv.Atoi(s); err == nil {
		return n, true
	}
	digits := map[rune]int{
		'零': 0, '〇': 0, '一': 1, '二': 2, '两': 2, '兩': 2, '三': 3,
		'四': 4, '五': 5, '六': 6, '七': 7, '八': 8, '九': 9,
	}
	total, cur := 0, 0
	for _, r := range s {
		if d, ok := digits[r]; ok {
			cur = d
			continue
		}
		switch r {
		case '十':
			if cur == 0 {
				cur = 1
			}
			total += cur * 10
			cur = 0
		case '百':
			if cur == 0 {
				cur = 1
			}
			total += cur * 100
			cur = 0
		default:
			return 0, false
		}
	}
	total += cur
	return total, total > 0
}

func isVariantAllowed(sub *SubscribeRecord, variant domain.ContentVariant) bool {
	if variant == domain.VariantMain {
		return true
	}
	if !sub.IncludeVariants {
		return false
	}
	if len(sub.IncludeVariantTypes) == 0 {
		return true
	}
	for _, allowed := range sub.IncludeVariantTypes {
		if strings.EqualFold(strings.TrimSpace(allowed), string(variant)) {
			return true
		}
	}
	return false
}

func isTopTierReached(sub *SubscribeRecord) bool {
	if sub != nil && sub.Note != nil {
		if b, ok := sub.Note["top_tier_reached"].(bool); ok && b {
			return true
		}
	}
	return false
}

func defaultVersionID(sub *SubscribeRecord) string {
	if sub != nil && len(sub.VersionRules) > 0 {
		for idx, r := range sub.VersionRules {
			if r.IsEnabled() {
				return r.ResolvedID(idx)
			}
		}
		return sub.VersionRules[0].ResolvedID(0)
	}
	return "default"
}

func buildSubscribeKeywords(sub *SubscribeRecord) []string {
	var out []string
	if strings.TrimSpace(sub.Keyword) != "" {
		out = append(out, strings.TrimSpace(sub.Keyword))
	}
	if strings.TrimSpace(sub.Name) != "" {
		out = append(out, strings.TrimSpace(sub.Name))
	}
	if sub.SearchIMDBID && strings.TrimSpace(sub.IMDBID) != "" {
		out = append([]string{strings.TrimSpace(sub.IMDBID)}, out...)
	}
	return out
}

func isFieldAutoBackfilled(sub *SubscribeRecord, field string) bool {
	if sub == nil || sub.Note == nil {
		return false
	}
	switch raw := sub.Note["backfill_fields"].(type) {
	case []string:
		for _, s := range raw {
			if strings.EqualFold(s, field) {
				return true
			}
		}
	case []any:
		for _, it := range raw {
			if s, ok := it.(string); ok && strings.EqualFold(s, field) {
				return true
			}
		}
	}
	return false
}

var (
	reExplicitSpecialSeason = regexp.MustCompile(`(?i)\b(?:S00|Season[\s._-]*0+|SP\d*|Specials?|OVA|OAD)\b|特别篇|番外篇`)
	subRegexCache           sync.Map // pat -> *regexp.Regexp
	subRegexCacheSize       atomic.Int64
)

// compileCachedSubscribeRegex 缓存热路径动态正则，消除每次 RSS/搜索匹配重复编译开销。
func compileCachedSubscribeRegex(pat string) (*regexp.Regexp, bool) {
	if cached, ok := subRegexCache.Load(pat); ok {
		if re, ok2 := cached.(*regexp.Regexp); ok2 && re != nil {
			return re, true
		}
		return nil, false
	}
	re, err := regexp.Compile(pat)
	if err != nil {
		return nil, false
	}
	// 上限保护防止恶意或极高基数别名无限增长
	if subRegexCacheSize.Load() < 4096 {
		if _, loaded := subRegexCache.LoadOrStore(pat, re); !loaded {
			subRegexCacheSize.Add(1)
		}
	}
	return re, true
}

func textExplicitlyMentionsSeason(text string, season int) bool {
	if season == 0 {
		return reExplicitSpecialSeason.MatchString(text)
	}
	if season < 0 {
		return true
	}
	cnNums := map[int]string{
		1: "一", 2: "二", 3: "三", 4: "四", 5: "五",
		6: "六", 7: "七", 8: "八", 9: "九", 10: "十",
	}
	patterns := []string{
		fmt.Sprintf(`(?i)(?:^|[^A-Za-z0-9])S0?%d(?:$|[^A-Za-z0-9]|E\d)`, season),
		fmt.Sprintf(`(?i)\bSeason[\s._-]*0?%d\b`, season),
		fmt.Sprintf(`第\s*0?%d\s*[季部]`, season),
	}
	if cn, ok := cnNums[season]; ok {
		patterns = append(patterns, fmt.Sprintf(`第\s*%s\s*[季部]`, cn))
	}
	for _, pat := range patterns {
		if re, ok := compileCachedSubscribeRegex(pat); ok && re.MatchString(text) {
			return true
		}
	}
	return false
}

func extractRawParsedEpisodes(parsed *domain.ParsedMedia) []int {
	if parsed == nil {
		return nil
	}
	if len(parsed.EpisodeList) > 0 {
		out := append([]int(nil), parsed.EpisodeList...)
		sort.Ints(out)
		return out
	}
	if parsed.BeginEpisode != nil && *parsed.BeginEpisode > 0 {
		start := *parsed.BeginEpisode
		end := start
		if parsed.EndEpisode != nil && *parsed.EndEpisode >= start {
			end = *parsed.EndEpisode
		}
		out := make([]int, 0, end-start+1)
		for ep := start; ep <= end; ep++ {
			out = append(out, ep)
		}
		return out
	}
	return nil
}

func checkSeasonOnly(sub *SubscribeRecord, tor domain.TorrentInfo, parsed *domain.ParsedMedia) (bool, string) {
	if sub == nil || sub.Type != domain.MediaTypeTV || parsed == nil {
		return true, ""
	}
	isS00Sub := sub.Season == 0 && isExplicitSpecialSeason(sub)
	if !isS00Sub && sub.Season <= 0 {
		return true, ""
	}
	full := tor.Title + " " + tor.Description
	hasEpisodeOffset := strings.TrimSpace(sub.EpisodeOffset) != ""
	// 当 S02+ 订阅配置了实质性的绝对集数归位偏移（典型如 EP-10 / -12 / -24，使原始绝对集数向下映射至本季有效正集号 1 <= mapped < rawEp）时，
	// 放行未标注季号的绝对集数候选；同时严格拦截恒等/零偏移（如 EP+0）、前季旧集（mapped <= 0）以及无集号合集。
	canMatchByAbsoluteEpisodeOffset := func() bool {
		if !hasEpisodeOffset || sub.Season <= 1 {
			return false
		}
		rawEps := extractRawParsedEpisodes(parsed)
		if len(rawEps) == 0 {
			return false
		}
		for _, rawEp := range rawEps {
			mapped, ok := evalEpisodeOffsetFormula(sub.EpisodeOffset, rawEp)
			if !ok {
				return false
			}
			if mapped >= 1 && mapped < rawEp {
				return true
			}
		}
		return false
	}
	if parsed.BeginSeason != nil && *parsed.BeginSeason >= 0 {
		startS := *parsed.BeginSeason
		endS := startS
		if parsed.EndSeason != nil && *parsed.EndSeason >= startS {
			endS = *parsed.EndSeason
		}
		if sub.Season < startS || sub.Season > endS {
			if startS == 1 && endS == 1 && !textExplicitlyMentionsSeason(full, 1) && canMatchByAbsoluteEpisodeOffset() {
				return true, ""
			}
			return false, fmt.Sprintf("季号不匹配（订阅 S%02d，候选 S%02d）", sub.Season, startS)
		}
		return true, ""
	}
	if isS00Sub {
		if !textExplicitlyMentionsSeason(full, 0) {
			return false, "候选未标注 S00/特别篇，与 S00 特别篇订阅不符"
		}
		return true, ""
	}
	if sub.Season > 1 && !textExplicitlyMentionsSeason(full, sub.Season) {
		if canMatchByAbsoluteEpisodeOffset() {
			return true, ""
		}
		return false, fmt.Sprintf("候选未标注季号（默认视为 S01，与订阅 S%02d 不符）", sub.Season)
	}
	return true, ""
}

func matchSubscribeRegex(pattern string, targets ...string) bool {
	p := strings.TrimSpace(pattern)
	if p == "" {
		return true
	}
	re, ok := compileCachedSubscribeRegex("(?i)" + p)
	if !ok {
		// 非法正则时降级为大小写不敏感子串匹配，避免崩溃或误杀
		lowP := strings.ToLower(p)
		for _, t := range targets {
			if strings.Contains(strings.ToLower(t), lowP) {
				return true
			}
		}
		return false
	}
	for _, t := range targets {
		if t != "" && re.MatchString(t) {
			return true
		}
	}
	return false
}

// matchSubscribeFilters 校验非视频拦截、电影跨类型与年份护栏、剧集季号（含 S00 特别篇正反向隔离）与订阅自身定制过滤正则。
func matchSubscribeFilters(sub *SubscribeRecord, tor domain.TorrentInfo, parsed *domain.ParsedMedia) (bool, string) {
	if sub == nil {
		return true, ""
	}
	// 0a. 纯音频/有声读物/原声大碟/电子书等非视频资源一票否决（含任意视频特征绝不误杀）
	if indexer.IsNonVideoTorrent(tor.Title, tor.Description, tor.SiteDomain, tor.Category) {
		return false, "非影视/纯音频资源（有声读物/原声大碟/音乐/电子书），已自动拦截"
	}
	// 0b. 电影订阅跨类型与年份硬护栏（对齐原版 Neo TorrentHelper.match_torrent）
	if okMovie, msg := checkMovieTypeAndYear(sub, tor, parsed); !okMovie {
		return false, msg
	}
	// 0c. 跨年同名翻拍与超纲全集老番防护（例如 2024 新番误下 1989 老版合集或 1999+2011 混合包）
	if okRemake, msg := checkRemakeYearAndMegaPack(sub, tor, parsed); !okRemake {
		return false, msg
	}
	// 1. 剧集季号强校验：防止 S00 特别篇串入正片季，也防止 S01 种子或无季号老种误入 S02+/S00 订阅
	if okSeason, msg := checkSeasonOnly(sub, tor, parsed); !okSeason {
		return false, msg
	}

	fullText := strings.TrimSpace(tor.Title + " " + tor.Description)

	// 2. 排除正则（任何模式均生效）
	if strings.TrimSpace(sub.Exclude) != "" && matchSubscribeRegex(sub.Exclude, fullText) {
		return false, fmt.Sprintf("命中订阅排除规则 (%s)", strings.TrimSpace(sub.Exclude))
	}

	// 3. 制作组 / 字幕组正则（用户显式配置时严格校验）
	if rg := strings.TrimSpace(sub.ReleaseGroup); rg != "" {
		targets := []string{fullText}
		if parsed != nil {
			targets = append(targets, parsed.ReleaseGroupSource, parsed.ResourceTeam)
		}
		if !matchSubscribeRegex(rg, targets...) {
			return false, fmt.Sprintf("未匹配订阅制作组规则 (%s)", rg)
		}
	}

	// 4. 包含 / 质量 / 分辨率 / 特效：洗版模式下放行由首次下载自动回填的字段，避免低规格回填锁死高档洗版源
	checkOpt := func(field, pattern, label string, extra ...string) (bool, string) {
		p := strings.TrimSpace(pattern)
		if p == "" {
			return true, ""
		}
		if sub.BestVersion && isFieldAutoBackfilled(sub, field) {
			return true, ""
		}
		targets := append([]string{fullText}, extra...)
		if !matchSubscribeRegex(p, targets...) {
			return false, fmt.Sprintf("不满足订阅%s条件 (%s)", label, p)
		}
		return true, ""
	}

	var pGroup, pTeam, pType, pPix, pEff string
	if parsed != nil {
		pGroup = parsed.ReleaseGroupSource
		pTeam = parsed.ResourceTeam
		pType = parsed.ResourceType
		pPix = parsed.ResourcePix
		pEff = parsed.ResourceEffect
	}
	if ok, msg := checkOpt("include", sub.Include, "包含规则", pGroup, pTeam); !ok {
		return false, msg
	}
	if ok, msg := checkOpt("quality", sub.Quality, "质量", pType); !ok {
		return false, msg
	}
	if ok, msg := checkOpt("resolution", sub.Resolution, "分辨率", pPix); !ok {
		return false, msg
	}
	if ok, msg := checkOpt("effect", sub.Effect, "特效", pEff); !ok {
		return false, msg
	}
	return true, ""
}

func normalizeRSSMatchText(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch r {
		case 'Ⅰ', 'ⅰ':
			b.WriteByte('i')
			continue
		case 'Ⅱ', 'ⅱ':
			b.WriteString("ii")
			continue
		case 'Ⅲ', 'ⅲ':
			b.WriteString("iii")
			continue
		case 'Ⅳ', 'ⅳ':
			b.WriteString("iv")
			continue
		case 'Ⅴ', 'ⅴ':
			b.WriteByte('v')
			continue
		case 'Ⅵ', 'ⅵ':
			b.WriteString("vi")
			continue
		case 'Ⅶ', 'ⅶ':
			b.WriteString("vii")
			continue
		case 'Ⅷ', 'ⅷ':
			b.WriteString("viii")
			continue
		case 'Ⅸ', 'ⅸ':
			b.WriteString("ix")
			continue
		case 'Ⅹ', 'ⅹ':
			b.WriteByte('x')
			continue
		case 'Ⅺ', 'ⅺ':
			b.WriteString("xi")
			continue
		case 'Ⅻ', 'ⅻ':
			b.WriteString("xii")
			continue
		}
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') ||
			(r >= 0x4E00 && r <= 0x9FFF) ||
			(r >= 0x3040 && r <= 0x30FF) ||
			(r >= 0xAC00 && r <= 0xD7AF) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

var (
	reMovieRejectSeriesTitle = regexp.MustCompile(`(?i)(?:\bS\d{1,2}E\d{1,4}\b|\bS\d{1,2}\b|\bSeason[\s._-]*\d{1,2}\b|\bEP\d{1,4}\b|全\s*\d+\s*[集话期]|第\s*(?:\d+|[一二三四五六七八九十百]+)\s*[季集话期]|更新至\s*(?:第\s*)?\d+\s*[集话期])`)
	reRSSShortCJKRightSuffix = regexp.MustCompile(`(?i)^(?:s\d{1,2}\b|e\d{1,4}\b|ep\d{1,4}\b|(?:19|20)\d{2}\b|第\s*\d)`)
)

func isRSSWordRune(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
		(r >= 0x4E00 && r <= 0x9FFF) ||
		(r >= 0x3040 && r <= 0x30FF) ||
		(r >= 0xAC00 && r <= 0xD7AF)
}

func isRSSASCIIOnly(s string) bool {
	for _, r := range s {
		if r > 0x7F {
			return false
		}
	}
	return true
}

func isShortRSSKeyword(normKW string) bool {
	if isRSSASCIIOnly(normKW) {
		return len(normKW) <= 4
	}
	return len([]rune(normKW)) <= 3
}

func matchRSSTitleWithBoundary(title, kw string) bool {
	lowTitle := strings.ToLower(strings.TrimSpace(title))
	lowKW := strings.ToLower(strings.TrimSpace(kw))
	if lowTitle == "" || lowKW == "" {
		return false
	}
	// 纯 ASCII 短片名（如 Her / Up / Dune）：按词边界严格匹配，支持空格/点/横线等常见分隔符
	if isRSSASCIIOnly(lowKW) {
		parts := strings.FieldsFunc(lowKW, func(r rune) bool {
			return !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'))
		})
		if len(parts) == 0 {
			return false
		}
		quoted := make([]string, len(parts))
		for i, p := range parts {
			quoted[i] = regexp.QuoteMeta(p)
		}
		pat := `(?i)(?:^|[^a-z0-9])` + strings.Join(quoted, `[\s._-]+`) + `(?:$|[^a-z0-9])`
		re, ok := compileCachedSubscribeRegex(pat)
		if !ok {
			return false
		}
		return re.MatchString(lowTitle)
	}
	// 含 CJK 字符的短片名（如 试探 / 信号 / 庆余年）：要求命中处左右均为分隔符（右侧放行紧邻季集或 4 位年份，如 信号S02E01 / 试探2025）
	offset := 0
	for offset <= len(lowTitle)-len(lowKW) {
		idx := strings.Index(lowTitle[offset:], lowKW)
		if idx < 0 {
			break
		}
		start := offset + idx
		end := start + len(lowKW)

		leftOK := start == 0
		if !leftOK {
			before := lowTitle[:start]
			var prevRune rune
			for _, r := range before {
				prevRune = r
			}
			leftOK = !isRSSWordRune(prevRune)
		}
		rightOK := end == len(lowTitle)
		if !rightOK {
			after := lowTitle[end:]
			var nextRune rune
			for _, r := range after {
				nextRune = r
				break
			}
			if !isRSSWordRune(nextRune) || reRSSShortCJKRightSuffix.MatchString(after) {
				rightOK = true
			}
		}
		if leftOK && rightOK {
			return true
		}
		offset = start + 1
	}
	return false
}

func rssItemIsSeriesForMovie(item indexer.SearchResultItem) bool {
	return indexer.IsSeriesTorrentForMovie(item.Torrent, item.Parsed)
}

// extractSubtitleTitleAliasSegments 从 PT 副标题（按 `|` / `/` 分隔）提取独立短片名段（严禁把长剧情简介纳入），
// 仅用于与订阅名做整段精确匹配，彻底解决英文主标题 PT 种子无法匹配中文订阅名的问题，同时杜绝短片名在剧情简介中撞词误下单。
func extractSubtitleTitleAliasSegments(desc string) []string {
	trimmed := strings.TrimSpace(desc)
	if trimmed == "" {
		return nil
	}
	if nl := strings.IndexByte(trimmed, '\n'); nl > 0 {
		trimmed = strings.TrimSpace(trimmed[:nl])
	}
	var out []string
	seen := make(map[string]struct{})
	rawParts := strings.FieldsFunc(trimmed, func(r rune) bool {
		return r == '|' || r == '｜' || r == '/'
	})
	limit := len(rawParts)
	if limit > 8 {
		limit = 8
	}
	for _, p := range rawParts[:limit] {
		seg := strings.TrimSpace(p)
		if seg == "" || len([]rune(seg)) > 48 {
			continue
		}
		if strings.Contains(seg, "类型") || strings.Contains(seg, "主演") || strings.Contains(seg, "导演") ||
			strings.Contains(seg, "編劇") || strings.Contains(seg, "编剧") || strings.Contains(seg, "简介") ||
			strings.Contains(seg, "剧情") || strings.Contains(seg, "故事") || strings.Contains(seg, "原名") ||
			strings.Contains(seg, "豆瓣") || strings.Contains(seg, "IMDb") || strings.Contains(seg, "：") || strings.Contains(seg, ":") {
			// 若是 `原名：xxx` 这类显式片名键，剥离前缀后保留值；其余说明键值直接跳过
			if strings.HasPrefix(seg, "原名：") || strings.HasPrefix(seg, "原名:") || strings.HasPrefix(seg, "译名：") || strings.HasPrefix(seg, "译名:") || strings.HasPrefix(seg, "又名：") || strings.HasPrefix(seg, "又名:") {
				idx := strings.IndexAny(seg, ":：")
				if idx >= 0 {
					seg = strings.TrimSpace(seg[idx+1:])
					if strings.HasPrefix(seg, "：") {
						seg = strings.TrimSpace(strings.TrimPrefix(seg, "："))
					}
				}
			} else {
				continue
			}
		}
		for {
			next := reSubDescTagPrefix.ReplaceAllString(seg, "")
			if next == seg {
				break
			}
			seg = strings.TrimSpace(next)
		}
		seg = strings.TrimSpace(reSubDescSeasonEpTail.ReplaceAllString(seg, ""))
		norm := normalizeRSSMatchText(seg)
		if len([]rune(norm)) < 2 || len([]rune(norm)) > 36 {
			continue
		}
		if _, ok := seen[norm]; !ok {
			seen[norm] = struct{}{}
			out = append(out, norm)
		}
	}
	return out
}

func rssItemMatchesSubscribe(sub *SubscribeRecord, item indexer.SearchResultItem) bool {
	return rssItemMatchesSubscribeWithAliases(sub, item, nil)
}

func rssItemMatchesSubscribeWithAliases(sub *SubscribeRecord, item indexer.SearchResultItem, extraAliases []string) bool {
	if sub == nil {
		return false
	}
	// 0. 非视频/纯音频/有声读物/原声大碟一票否决
	if indexer.IsNonVideoTorrent(item.Torrent.Title, item.Torrent.Description, item.Torrent.SiteDomain, item.Torrent.Category) {
		return false
	}
	// 1. 订阅若限定了站点列表（含多版本各自站点白名单），过滤掉非白名单站点的 RSS 条目
	if item.Torrent.SiteID > 0 {
		if len(sub.VersionRules) > 0 {
			allowed := false
			for _, r := range enabledVersionRules(sub) {
				sites := r.resolvedSites()
				if len(sites) == 0 {
					sites = sub.Sites
				}
				if len(sites) == 0 || containsInt64(sites, item.Torrent.SiteID) {
					allowed = true
					break
				}
			}
			if !allowed {
				return false
			}
		} else if len(sub.Sites) > 0 && !containsInt64(sub.Sites, item.Torrent.SiteID) {
			return false
		}
	}
	// 2. 强外部 ID 匹配优先（IMDb 精确匹配；TMDB 电影/剧集 ID 空间独立，不可跨类型命中）
	if sub.IMDBID != "" && item.Torrent.IMDBID != "" {
		return strings.EqualFold(strings.TrimSpace(sub.IMDBID), strings.TrimSpace(item.Torrent.IMDBID))
	}
	if item.Parsed != nil && sub.TMDBID > 0 && item.Parsed.ExplicitTMDBID != nil && *item.Parsed.ExplicitTMDBID > 0 {
		if *item.Parsed.ExplicitTMDBID != sub.TMDBID {
			return false
		}
		if (item.Parsed.Type == domain.MediaTypeMovie || item.Parsed.Type == domain.MediaTypeTV) &&
			(sub.Type == domain.MediaTypeMovie || sub.Type == domain.MediaTypeTV) &&
			item.Parsed.Type != sub.Type {
			return false
		}
		return true
	}
	// 3. 电影订阅强拦截剧集/短剧/异年及缺年份种子；剧集订阅强拦截电影及跨季/S00 串季
	if sub.Type == domain.MediaTypeMovie {
		if okMovie, _ := checkMovieTypeAndYear(sub, item.Torrent, item.Parsed); !okMovie {
			return false
		}
	}
	if item.Parsed != nil && sub.Type == domain.MediaTypeTV {
		if item.Parsed.Type == domain.MediaTypeMovie {
			return false
		}
		if okSeason, _ := checkSeasonOnly(sub, item.Torrent, item.Parsed); !okSeason {
			return false
		}
	}
	// 4. 基于解析片名、主标题词边界与副标题独立片名别名段匹配（严禁续集编号双向吞并，如 复仇者联盟5 <-> 复仇者联盟）
	var parsedNames []string
	if item.Parsed != nil {
		for _, cand := range []string{item.Parsed.Title, item.Parsed.CNName, item.Parsed.ENName, item.Parsed.JPName, item.Parsed.SubtitleCNName} {
			if n := normalizeRSSMatchText(cand); len([]rune(n)) >= 2 {
				parsedNames = append(parsedNames, n)
			}
		}
	}
	subAliasSegs := extractSubtitleTitleAliasSegments(item.Torrent.Description)

	matchKey := func(kw string) bool {
		kw = strings.TrimSpace(kw)
		if kw == "" {
			return false
		}
		nk := normalizeRSSMatchText(kw)
		if len([]rune(nk)) < 2 {
			return false
		}
		// 副标题中 `|` / `/` 切分出的独立短片名段，仅允许续集安全的精确匹配，且禁止短 ASCII 词（<=5字母如 Hope）靠副标题撞词
		if !(isRSSASCIIOnly(nk) && len(nk) <= 5) {
			for _, seg := range subAliasSegs {
				if indexer.IsMediaNameMatch(seg, nk, sub.Type) {
					return true
				}
			}
		}
		// 优先使用词法解析出的干净片名执行续集安全、类型感知的匹配（彻底杜绝 复仇者联盟5 误匹配 复仇者联盟）
		for _, pn := range parsedNames {
			if indexer.IsMediaNameMatch(pn, nk, sub.Type) {
				return true
			}
		}
		// 若词法未能解析出独立片名，或短关键词兜底：严格使用带续集数字护栏的词边界匹配
		if len(parsedNames) == 0 || isShortRSSKeyword(nk) {
			if matchRSSTitleWithBoundary(item.Torrent.Title, kw) {
				// 电影/带续集号检查：若命中了边界但解析出了不同主名且存在续集号冲突，禁止回退放行
				for _, pn := range parsedNames {
					if pn != nk && !indexer.IsMediaNameMatch(pn, nk, sub.Type) {
						// 只要主片名明显存在且完全不匹配（例如 牙狼~照耀黑暗之人 中单集名夹带 Hope），拒绝主标题词边界误放行
						return false
					}
				}
				return true
			}
		}
		// 仅当词法未解析出片名时，对长关键词允许严格词边界匹配（严禁裸 strings.Contains 撞续集）
		if len(parsedNames) == 0 && matchRSSTitleWithBoundary(item.Torrent.Title, kw) {
			return true
		}
		return false
	}
	if matchKey(sub.Keyword) {
		return true
	}
	if matchKey(sub.Name) {
		return true
	}
	for _, alias := range extraAliases {
		if matchKey(alias) {
			return true
		}
	}
	return false
}

func airDatesHasSeason(airDates []EpisodeAirDate, season int) bool {
	for _, ad := range airDates {
		if ad.SeasonNumber == season {
			return true
		}
	}
	return false
}

func containsInt(slice []int, v int) bool {
	for _, x := range slice {
		if x == v {
			return true
		}
	}
	return false
}

func containsInt64(slice []int64, v int64) bool {
	for _, x := range slice {
		if x == v {
			return true
		}
	}
	return false
}

func intSliceToSet(in []int) map[int]bool {
	out := make(map[int]bool, len(in))
	for _, v := range in {
		out[v] = true
	}
	return out
}

func appendUniqueInt(slice []int, v int) []int {
	for _, x := range slice {
		if x == v {
			return slice
		}
	}
	return append(slice, v)
}

func appendUniqueStr(slice []string, v string) []string {
	for _, x := range slice {
		if strings.EqualFold(x, v) {
			return slice
		}
	}
	return append(slice, v)
}

func removeInt(slice []int, v int) []int {
	out := make([]int, 0, len(slice))
	for _, x := range slice {
		if x != v {
			out = append(out, x)
		}
	}
	return out
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

var (
	reFallbackSensitiveCandidateParam = regexp.MustCompile(`(?i)([?&](?:passkey|sign|token|key|authkey|auth|uid|userid|user_id|secret|apikey|api_key|rsskey|torrent_pass|downhash|access_token|signature|sig))=[^&#]*`)
	reMixedEraPair                    = regexp.MustCompile(`(?:^|[^\d])(19\d{2}|20\d{2})\s*[+&/|]\s*(19\d{2}|20\d{2})(?:[^\d]|$)`)
	reMultiEpRangeSpan                = regexp.MustCompile(`(?:^|[^\d])0*(\d{1,4})\s*[-~～]\s*0*(\d{1,4})(?:[^\d]|$)`)
	reCandidateHTMLTag                = regexp.MustCompile(`<[^>]+>`)
	reCandidateURL                    = regexp.MustCompile(`(?i)(?:https?|magnet):[^\s<>"']+`)
	reCandidateHexHash                = regexp.MustCompile(`(?i)\b[0-9a-f]{32,64}\b`)
	reCandidateBracketCRC32           = regexp.MustCompile(`(?i)\[[0-9a-f]{8}\]`)
)

func isSensitiveCandidateURLParam(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	switch k {
	case "passkey", "sign", "token", "key", "authkey", "auth", "uid", "userid", "user_id",
		"secret", "apikey", "api_key", "rsskey", "torrent_pass", "downhash", "access_token", "signature", "sig":
		return true
	}
	for _, kw := range []string{"passkey", "authkey", "rsskey", "apikey", "secret", "token"} {
		if strings.Contains(k, kw) {
			return true
		}
	}
	return false
}

// SanitizeCandidateURL 脱敏下载链接/详情页 URL 中的 passkey/sign/token/authkey 等敏感凭据参数（含 magnet tr）。
func SanitizeCandidateURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil {
		return reFallbackSensitiveCandidateParam.ReplaceAllString(s, "")
	}
	if u.RawQuery == "" {
		return s
	}
	q := u.Query()
	changed := false
	for k := range q {
		if isSensitiveCandidateURLParam(k) {
			q.Del(k)
			changed = true
			continue
		}
		if strings.EqualFold(u.Scheme, "magnet") && strings.EqualFold(k, "tr") {
			vals := q[k]
			for i, v := range vals {
				nv := SanitizeCandidateURL(v)
				if nv != v {
					vals[i] = nv
					changed = true
				}
			}
		}
	}
	if !changed {
		return s
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// SanitizeDecisionRound 对单轮决策追踪中的候选链接与冗余空白进行脱敏清理。
func SanitizeDecisionRound(r *DecisionRoundSummary) *DecisionRoundSummary {
	if r == nil {
		return nil
	}
	cp := *r
	if len(r.Candidates) > 0 {
		cp.Candidates = make([]CandidateDecisionRecord, len(r.Candidates))
		for i, c := range r.Candidates {
			cc := c
			if cc.Description != "" {
				cc.Description = strings.Join(strings.Fields(cc.Description), " ")
			}
			cc.Enclosure = SanitizeCandidateURL(c.Enclosure)
			cc.PageURL = SanitizeCandidateURL(c.PageURL)
			if len(c.Episodes) > 0 {
				cc.Episodes = append([]int(nil), c.Episodes...)
			}
			if len(c.Traces) > 0 {
				cc.Traces = append([]domain.FilterTraceItem(nil), c.Traces...)
			}
			cp.Candidates[i] = cc
		}
	}
	return &cp
}

// SanitizeDecisionHistory 对持久化或输出前的决策追踪历史全量脱敏。
func SanitizeDecisionHistory(h *SubscribeDecisionHistory) *SubscribeDecisionHistory {
	if h == nil {
		return nil
	}
	cp := *h
	if len(h.Rounds) > 0 {
		cp.Rounds = make([]DecisionRoundSummary, len(h.Rounds))
		for i := range h.Rounds {
			cp.Rounds[i] = *SanitizeDecisionRound(&h.Rounds[i])
		}
	}
	return &cp
}

func (c *SubscribeChain) rememberRawCandidateURL(subID int64, candID, enclosure, pageURL string) {
	if c == nil || subID <= 0 || candID == "" {
		return
	}
	enc := strings.TrimSpace(enclosure)
	page := strings.TrimSpace(pageURL)
	if enc == "" && page == "" {
		return
	}
	key := fmt.Sprintf("%d|%s", subID, candID)
	c.rawURLMu.Lock()
	defer c.rawURLMu.Unlock()
	if c.rawURLs == nil {
		c.rawURLs = make(map[string]rawCandidateURL)
	}
	if _, exists := c.rawURLs[key]; !exists {
		c.rawURLOrder = append(c.rawURLOrder, key)
		for len(c.rawURLOrder) > maxRawCandidateURLs {
			evict := c.rawURLOrder[0]
			c.rawURLOrder = c.rawURLOrder[1:]
			delete(c.rawURLs, evict)
		}
	}
	c.rawURLs[key] = rawCandidateURL{Enclosure: enc, PageURL: page}
}

func (c *SubscribeChain) lookupRawCandidateURL(subID int64, candID string) (rawCandidateURL, bool) {
	if c == nil || subID <= 0 || candID == "" {
		return rawCandidateURL{}, false
	}
	key := fmt.Sprintf("%d|%s", subID, candID)
	c.rawURLMu.Lock()
	defer c.rawURLMu.Unlock()
	v, ok := c.rawURLs[key]
	return v, ok
}

func (c *SubscribeChain) collectLeaseFingerprints(subID int64, versionID, dlHash string, episodes []int) []string {
	if c == nil {
		return nil
	}
	now := c.deps.NowFunc().UTC()
	c.leaseMu.Lock()
	defer c.leaseMu.Unlock()
	var fps []string
	seen := make(map[string]bool)
	for k, l := range c.leases {
		if now.After(l.ExpiresAt) {
			continue
		}
		matchedHash := dlHash != "" && strings.EqualFold(strings.TrimSpace(l.DownloadHash), dlHash)
		matchedSub := subID > 0 && k.SubscribeID == subID &&
			(versionID == "" || k.VersionID == versionID) &&
			(len(episodes) == 0 || containsInt(episodes, k.Episode))
		if (matchedHash || matchedSub) && strings.TrimSpace(l.Fingerprint) != "" {
			fp := strings.TrimSpace(l.Fingerprint)
			if !seen[fp] {
				seen[fp] = true
				fps = append(fps, fp)
			}
		}
	}
	return fps
}

func (c *SubscribeChain) hasInFlightHashConflict(dlHash string, curSubID int64, curTMDBID int) (bool, int) {
	if c == nil || dlHash == "" || curTMDBID <= 0 {
		return false, 0
	}
	now := c.deps.NowFunc().UTC()
	c.leaseMu.Lock()
	defer c.leaseMu.Unlock()
	for k, l := range c.leases {
		if now.After(l.ExpiresAt) {
			continue
		}
		if k.SubscribeID != curSubID && strings.EqualFold(strings.TrimSpace(l.DownloadHash), dlHash) &&
			l.TMDBID > 0 && l.TMDBID != curTMDBID {
			return true, l.TMDBID
		}
	}
	return false, 0
}

func extractCandidateInfoHash(tor domain.TorrentInfo) string {
	if h := strings.ToLower(strings.TrimSpace(tor.InfoHash)); h != "" {
		return h
	}
	if enc := strings.TrimSpace(tor.Enclosure); strings.HasPrefix(strings.ToLower(enc), "magnet:") {
		if h, err := downloader.ExtractMagnetInfoHash(enc); err == nil {
			return strings.ToLower(strings.TrimSpace(h))
		}
	}
	return ""
}

func (c *SubscribeChain) checkHashCrossTMDBConflict(ctx context.Context, dlHash string, sub *SubscribeRecord) (bool, int, string) {
	if sub == nil || dlHash == "" || sub.TMDBID <= 0 {
		return false, 0, ""
	}
	if conflict, conflictTMDB := c.hasInFlightHashConflict(dlHash, sub.ID, sub.TMDBID); conflict {
		return true, conflictTMDB, fmt.Sprintf("info_hash %s 正被另一作品 (tmdb-%d) 在途占用，拒绝跨作品冲突下载", dlHash, conflictTMDB)
	}
	if checker, ok := c.deps.Repo.(downloadHashConflictChecker); ok {
		if conflict, conflictTMDB, err := checker.HasDownloadOrTransferHashForOtherTMDB(ctx, dlHash, sub.TMDBID, sub.Type); err == nil && conflict {
			return true, conflictTMDB, fmt.Sprintf("info_hash %s 已归属另一作品 (tmdb-%d)，拒绝跨作品复下", dlHash, conflictTMDB)
		}
	}
	return false, 0, ""
}

func (c *SubscribeChain) normalizeSelfTitleVariant(
	ctx context.Context,
	sub *SubscribeRecord,
	tor domain.TorrentInfo,
	parsed *domain.ParsedMedia,
	extraAliases []string,
) *domain.ParsedMedia {
	if sub == nil || parsed == nil || parsed.ContentVariant == "" || parsed.ContentVariant == domain.VariantMain {
		return parsed
	}
	aliases := make([]string, 0, 2+len(extraAliases))
	for _, raw := range append([]string{sub.Name, sub.Keyword}, extraAliases...) {
		s := strings.TrimSpace(raw)
		if len([]rune(s)) >= 2 {
			aliases = append(aliases, s)
		}
	}
	if len(aliases) == 0 {
		return parsed
	}
	// 先按长度降序掩码订阅自身名称，避免短串局部替换干扰
	sort.SliceStable(aliases, func(i, j int) bool {
		return len([]rune(aliases[i])) > len([]rune(aliases[j]))
	})
	maskedTitle := tor.Title
	maskedDesc := tor.Description
	replaced := false
	for _, alias := range aliases {
		if re, ok := compileCachedSubscribeRegex("(?i)" + regexp.QuoteMeta(alias)); ok {
			nt := re.ReplaceAllString(maskedTitle, " ")
			nd := re.ReplaceAllString(maskedDesc, " ")
			if nt != maskedTitle || nd != maskedDesc {
				replaced = true
				maskedTitle = nt
				maskedDesc = nd
			}
		}
	}
	if !replaced {
		return parsed
	}
	var recheckedVariant domain.ContentVariant
	if c != nil && c.deps.Recognizer != nil {
		if rp, rerr := c.deps.Recognizer.Parse(ctx, maskedTitle, maskedDesc, nil, false); rerr == nil && rp != nil {
			recheckedVariant = rp.ContentVariant
		}
	} else {
		m := metainfo.GetContentVariantMatcher(nil)
		recheckedVariant = m.Match(maskedTitle)
		if recheckedVariant == "" || recheckedVariant == domain.VariantMain {
			recheckedVariant = m.MatchSubtitleSafe(maskedDesc)
		}
	}
	if recheckedVariant == "" || recheckedVariant == domain.VariantMain {
		cp := *parsed
		cp.ContentVariant = domain.VariantMain
		return &cp
	}
	return parsed
}

func parseValidMediaYear(raw string) int {
	s := strings.TrimSpace(raw)
	if len(s) < 4 {
		return 0
	}
	y, err := strconv.Atoi(s[:4])
	if err != nil || y < 1920 || y > 2099 {
		return 0
	}
	return y
}

func sanitizeYearExtractionText(text string) string {
	s := reCandidateHTMLTag.ReplaceAllString(text, " ")
	s = reCandidateURL.ReplaceAllString(s, " ")
	s = reCandidateHexHash.ReplaceAllString(s, " ")
	s = reCandidateBracketCRC32.ReplaceAllString(s, " ")
	return s
}

func isASCIIAlphaNumByte(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func extractCandidateYears(text string, parsed *domain.ParsedMedia) []int {
	seen := make(map[int]bool)
	var out []int
	add := func(y int) {
		if y >= 1920 && y <= 2099 && !seen[y] {
			seen[y] = true
			out = append(out, y)
		}
	}
	if parsed != nil && strings.TrimSpace(parsed.Year) != "" {
		add(parseValidMediaYear(parsed.Year))
	}
	cleaned := sanitizeYearExtractionText(text)
	n := len(cleaned)
	for i := 0; i < n; {
		if cleaned[i] < '0' || cleaned[i] > '9' {
			i++
			continue
		}
		j := i
		for j < n && cleaned[j] >= '0' && cleaned[j] <= '9' {
			j++
		}
		if j-i == 4 {
			// 严格边界：前后不得紧邻 ASCII 字母/数字/分辨率乘号，排除 InfoHash 子串、CRC32、版本号及 1920x1080
			prevOK := i == 0 || !isASCIIAlphaNumByte(cleaned[i-1])
			nextOK := j == n || (!isASCIIAlphaNumByte(cleaned[j]) && cleaned[j] != '*')
			if prevOK && nextOK {
				if y, err := strconv.Atoi(cleaned[i:j]); err == nil {
					add(y)
				}
			}
		}
		i = j
	}
	return out
}

func estimateCandidateEpSpan(title string, parsed *domain.ParsedMedia) int {
	span := 0
	if parsed != nil {
		if parsed.BeginEpisode != nil && parsed.EndEpisode != nil && *parsed.EndEpisode >= *parsed.BeginEpisode {
			span = *parsed.EndEpisode - *parsed.BeginEpisode + 1
		}
		if len(parsed.EpisodeList) > span {
			span = len(parsed.EpisodeList)
		}
	}
	for _, m := range reMultiEpRangeSpan.FindAllStringSubmatch(title, -1) {
		a, err1 := strconv.Atoi(m[1])
		b, err2 := strconv.Atoi(m[2])
		if err1 != nil || err2 != nil || a <= 0 || b < a || b > 2000 {
			continue
		}
		// 排除跨年年份区间如 1999-2011
		if a >= 1920 && b >= 1920 && a <= 2099 && b <= 2099 {
			continue
		}
		if s := b - a + 1; s > span {
			span = s
		}
	}
	return span
}

func checkRemakeYearAndMegaPack(sub *SubscribeRecord, tor domain.TorrentInfo, parsed *domain.ParsedMedia) (bool, string) {
	if sub == nil || sub.TMDBID <= 0 || sub.Type != domain.MediaTypeTV {
		return true, ""
	}
	subYear := parseValidMediaYear(sub.Year)
	if subYear <= 0 {
		return true, ""
	}
	fullText := strings.TrimSpace(tor.Title + " " + tor.Description)
	years := extractCandidateYears(fullText, parsed)
	epSpan := estimateCandidateEpSpan(tor.Title, parsed)

	hasMatchedYear := false
	hasOldConflict := false
	hasRemakeNewConflict := false
	minDiffFromSub := 9999
	for _, y := range years {
		diff := y - subYear
		if diff < 0 {
			diff = -diff
		}
		if diff <= 2 {
			hasMatchedYear = true
		}
		if diff < minDiffFromSub {
			minDiffFromSub = diff
		}
		if y <= subYear-3 {
			hasOldConflict = true
		}
		if y >= subYear+6 {
			hasRemakeNewConflict = true
		}
	}

	// 1. 多代年代混合包（例如 (1999 + 2011 + Movies) 同时出现两个相隔 >= 5 年年代标记，或混合超大包）
	for _, m := range reMixedEraPair.FindAllStringSubmatch(fullText, -1) {
		y1, _ := strconv.Atoi(m[1])
		y2, _ := strconv.Atoi(m[2])
		if y1 >= 1920 && y2 >= 1920 && (y1-y2 >= 5 || y2-y1 >= 5) {
			return false, fmt.Sprintf("候选包含多代跨年混合年份 (%d/%d)，拒绝与订阅 (%d) 混入", y1, y2, subYear)
		}
	}
	if len(years) >= 2 && (hasOldConflict || hasRemakeNewConflict) && sub.TotalEpisode > 0 && epSpan > sub.TotalEpisode+12 {
		return false, fmt.Sprintf("候选混杂多代年份 (%v) 且集数跨度 (%d) 超出订阅 (%d)，疑似跨年合集", years, epSpan, sub.TotalEpisode)
	}

	// 2. 年份明显冲突（所有标注年份均远离订阅年份：老版翻拍差 >=3 年，或 S01 非超长番新版差 >=6 年）
	if len(years) > 0 && !hasMatchedYear {
		if hasOldConflict && !hasRemakeNewConflict {
			return false, fmt.Sprintf("候选年份 (%v) 明显早于订阅年份 (%d)，疑似旧版原作/翻拍", years, subYear)
		}
		if hasRemakeNewConflict && !hasOldConflict && sub.Season <= 1 && sub.TotalEpisode > 0 && sub.TotalEpisode < 200 {
			return false, fmt.Sprintf("候选年份 (%v) 显著晚于订阅年份 (%d)，疑似新版翻拍", years, subYear)
		}
	}

	// 3. 无匹配年份标注的跨代超纲老番全集（如 2024 乱马½ 36 集误撞无年份 001-161 全集）
	if !hasMatchedYear && sub.TotalEpisode > 0 && sub.TotalEpisode <= 100 && sub.StartEpisode <= 1 {
		if epSpan >= sub.TotalEpisode*2 && epSpan > sub.TotalEpisode+20 {
			return false, fmt.Sprintf("候选未标目标年份且集数跨度 (%d) 远超订阅总集数 (%d)，疑似旧版全集合集", epSpan, sub.TotalEpisode)
		}
	}
	_ = minDiffFromSub
	return true, ""
}

// checkMovieTypeAndYear 对电影订阅执行硬类型互斥与年份校验（对齐原版 Neo TorrentHelper.match_torrent）。
// 1) 命中强外部 ID（IMDb 一致，或显式 TMDBID 一致且类型不冲突）时直接放行；
// 2) 否则拦截任何剧集/番剧/连续剧特征（S01/E19/全18集/TVRip/剧集分类）；
// 3) 若订阅有 4 位年份，候选必须含年份且落在 [subYear-1, subYear+1] 内，杜绝无年份老片与未上映新片错配。
func checkMovieTypeAndYear(sub *SubscribeRecord, tor domain.TorrentInfo, parsed *domain.ParsedMedia) (bool, string) {
	if sub == nil || sub.Type != domain.MediaTypeMovie {
		return true, ""
	}
	if sub.IMDBID != "" && tor.IMDBID != "" {
		if strings.EqualFold(strings.TrimSpace(sub.IMDBID), strings.TrimSpace(tor.IMDBID)) {
			return true, ""
		}
		return false, fmt.Sprintf("候选 IMDb (%s) 与电影订阅 (%s) 不符", tor.IMDBID, sub.IMDBID)
	}
	if parsed != nil && sub.TMDBID > 0 && parsed.ExplicitTMDBID != nil && *parsed.ExplicitTMDBID > 0 {
		if *parsed.ExplicitTMDBID != sub.TMDBID {
			return false, fmt.Sprintf("候选显式 TMDB#%d 与订阅 TMDB#%d 不符", *parsed.ExplicitTMDBID, sub.TMDBID)
		}
		if parsed.Type == domain.MediaTypeTV {
			return false, "候选显式标注为电视剧，与电影订阅类型冲突"
		}
		return true, ""
	}
	if indexer.IsSeriesTorrentForMovie(tor, parsed) {
		return false, "候选属于剧集/番剧资源（含季集或 TVRip 特征），电影订阅已拦截"
	}
	subYear := parseValidMediaYear(sub.Year)
	if subYear > 0 {
		// 仅从 parsed.Year 与主标题提取电影年份，避免副标题演员/导演历史说明年份混入
		years := extractCandidateYears(tor.Title, parsed)
		if len(years) == 0 {
			return false, fmt.Sprintf("电影候选未标注年份，拒绝与订阅《%s》(%d) 模糊匹配", sub.Name, subYear)
		}
		matchedYear := false
		for _, y := range years {
			diff := y - subYear
			if diff < 0 {
				diff = -diff
			}
			if diff <= 1 {
				matchedYear = true
				break
			}
		}
		if !matchedYear {
			return false, fmt.Sprintf("电影候选年份 (%v) 与订阅《%s》(%d) 不符（仅允许 ±1 年容差）", years, sub.Name, subYear)
		}
	}
	return true, ""
}

// verifyCandidateSameWork 复刻原版 Neo SearchChain._same_work_matched + TorrentHelper.match_same_work_evidence：
// 当候选未通过强外部 ID 命中，且解析主片名未直接命中订阅主标题（例如靠英文短词/副标题别名命中，或一侧缺年份）时，
// 调用 MediaChain.Recognize 做二次同作品身份消歧，一旦明确识别为另一部作品（TMDBID/类型/年份不符）立即拦截。
func (c *SubscribeChain) verifyCandidateSameWork(
	ctx context.Context,
	sub *SubscribeRecord,
	tor domain.TorrentInfo,
	parsed *domain.ParsedMedia,
	extraAliases []string,
	cache map[string]*domain.MediaInfo,
) (bool, string) {
	if c == nil || c.deps.MediaChain == nil || sub == nil || sub.TMDBID <= 0 || parsed == nil {
		return true, ""
	}
	// 强外部 ID 命中免二次消歧
	if sub.IMDBID != "" && tor.IMDBID != "" && strings.EqualFold(strings.TrimSpace(sub.IMDBID), strings.TrimSpace(tor.IMDBID)) {
		return true, ""
	}
	if parsed.ExplicitTMDBID != nil && *parsed.ExplicitTMDBID == sub.TMDBID {
		return true, ""
	}

	// 判断解析出的主片名（CNName/ENName/Title）是否已经精确命中订阅主名（仅比较订阅名，不含模糊副标题别名）
	normSubName := normalizeRSSMatchText(sub.Name)
	primaryMatchedSubName := false
	for _, raw := range []string{parsed.CNName, parsed.Title, parsed.ENName} {
		pn := normalizeRSSMatchText(raw)
		if len([]rune(pn)) < 2 {
			continue
		}
		if normSubName != "" && indexer.IsMediaNameMatch(pn, normSubName, sub.Type) {
			primaryMatchedSubName = true
			break
		}
	}

	// 若主片名已直接命中订阅主名且两侧年份均存在且不冲突，无需额外网络调用
	subYear := parseValidMediaYear(sub.Year)
	candYear := parseValidMediaYear(parsed.Year)
	needDisambig := !primaryMatchedSubName
	if !needDisambig && ((subYear > 0) != (candYear > 0)) {
		// 仅一侧缺年份且订阅有明确英文别名差异时也允许触发消歧
		if len(extraAliases) > 0 && sub.Type == domain.MediaTypeTV {
			needDisambig = true
		}
	}
	if !needDisambig {
		return true, ""
	}

	seasonKey := 0
	if parsed.BeginSeason != nil {
		seasonKey = *parsed.BeginSeason
	}
	cacheKey := strings.Join([]string{
		strings.ToLower(strings.TrimSpace(parsed.CNName)),
		strings.ToLower(strings.TrimSpace(parsed.ENName)),
		strings.TrimSpace(parsed.Year),
		string(parsed.Type),
		strconv.Itoa(seasonKey),
	}, "|")
	if cacheKey == "||||0" {
		return true, ""
	}

	candMedia, cached := cache[cacheKey]
	if !cached {
		dCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, info, err := c.deps.MediaChain.Recognize(dCtx, tor.Title, tor.Description, nil, false)
		cancel()
		if err == nil {
			candMedia = info
		}
		cache[cacheKey] = candMedia
	}
	if candMedia == nil || candMedia.TMDBID <= 0 {
		// 识别无结果或超时时保守放行（对齐原版 Neo：未识别到明确异作品不误杀）
		return true, ""
	}

	// 1. 同一类型且同 TMDBID -> 确认同一作品
	if candMedia.Type == sub.Type && candMedia.TMDBID == sub.TMDBID {
		return true, ""
	}
	// 2. 同 IMDbID -> 确认同一作品
	if sub.IMDBID != "" && candMedia.IMDBID != "" && strings.EqualFold(strings.TrimSpace(sub.IMDBID), strings.TrimSpace(candMedia.IMDBID)) {
		return true, ""
	}
	// 3. 明确识别出另一部不同作品（类型不同或 TMDBID 不同）-> 拦截！
	return false, fmt.Sprintf(
		"二次识别为另一部作品《%s》(%s, %s, TMDB#%d)，与订阅《%s》(%s, %s, TMDB#%d) 不符",
		candMedia.Title, candMedia.Year, string(candMedia.Type), candMedia.TMDBID,
		sub.Name, sub.Year, string(sub.Type), sub.TMDBID,
	)
}

// applyLibraryPresenceToSub 查询媒体库存在状态并原地合并进 sub 的已完成集与缺集状态。
// 返回 (changed, alreadyComplete)：changed 表示订阅状态发生变化需落盘；alreadyComplete 表示非缺集已完整在库。
func (c *SubscribeChain) applyLibraryPresenceToSub(ctx context.Context, sub *SubscribeRecord) (changed bool, alreadyComplete bool) {
	if c == nil || c.deps.LibraryChecker == nil || sub == nil || sub.SkipLibraryCheck {
		return false, false
	}
	lctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	presence, err := c.deps.LibraryChecker.CheckLibraryPresence(lctx, sub)
	cancel()
	if err != nil {
		return false, false
	}

	if sub.Type == domain.MediaTypeMovie {
		if !presence.MovieExists {
			return false, false
		}
		if len(sub.CompletedEpisodes) == 0 {
			sub.CompletedEpisodes = []int{0}
			changed = true
		}
		if sub.LackEpisode != 0 {
			sub.LackEpisode = 0
			changed = true
		}
		// 单条启用非洗版规则（含指定字幕组/站点的单版本订阅）：同步回写完成态避免重复下载与阻止归档
		if idx, rule, ok := singleEnabledNonBestVersionRule(sub); ok {
			vid := rule.ResolvedID(idx)
			if sub.VersionProgress == nil {
				sub.VersionProgress = make(map[string]VersionProgress)
			}
			vp := sub.VersionProgress[vid]
			vChanged := false
			if len(vp.CompletedEpisodes) == 0 {
				vp.CompletedEpisodes = []int{0}
				vChanged = true
			}
			if vp.LackEpisode != 0 {
				vp.LackEpisode = 0
				vChanged = true
			}
			if !vp.Completed {
				vp.Completed = true
				vChanged = true
			}
			if vChanged {
				sub.VersionProgress[vid] = vp
				changed = true
			}
		}
		return changed, true
	}

	// 剧集：定位目标季
	targetSeason := sub.Season
	if targetSeason < 0 || (targetSeason == 0 && !isExplicitSpecialSeason(sub)) {
		targetSeason = 1
	}
	libEps := presence.SeasonEpisodes[targetSeason]
	if len(libEps) == 0 {
		return false, false
	}

	// 1. 合并已完成集（同时同步提升 TotalEpisode 以防长番最新集已入库但 TotalEpisode 偏旧）
	doneSet := make(map[int]bool, len(sub.CompletedEpisodes)+len(libEps))
	for _, ep := range sub.CompletedEpisodes {
		if ep > 0 {
			doneSet[ep] = true
		}
	}
	maxLibEp := 0
	for _, ep := range libEps {
		if ep <= 0 {
			continue
		}
		if ep > maxLibEp {
			maxLibEp = ep
		}
		if !doneSet[ep] {
			doneSet[ep] = true
			changed = true
		}
	}
	if changed {
		merged := make([]int, 0, len(doneSet))
		for ep := range doneSet {
			merged = append(merged, ep)
		}
		sort.Ints(merged)
		sub.CompletedEpisodes = merged
	}
	if sub.TotalEpisode > 0 && maxLibEp > sub.TotalEpisode {
		sub.TotalEpisode = maxLibEp
		changed = true
	}

	// 2. 重建并精准扣减当前季缺失集
	seasonKey := subscribeSeasonKey(sub)
	if sub.MissingEpisodes == nil {
		sub.MissingEpisodes = make(map[string][]int)
	}
	curMissing := getSeasonMissingEpisodes(sub)
	if len(curMissing) == 0 && sub.TotalEpisode > 0 {
		start := sub.StartEpisode
		if start <= 0 {
			start = 1
		}
		for ep := start; ep <= sub.TotalEpisode; ep++ {
			if !doneSet[ep] {
				curMissing = append(curMissing, ep)
			}
		}
	} else {
		filtered := make([]int, 0, len(curMissing))
		for _, ep := range curMissing {
			if ep > 0 && !doneSet[ep] {
				filtered = append(filtered, ep)
			} else if ep > 0 && doneSet[ep] {
				changed = true
			}
		}
		curMissing = filtered
	}
	if len(curMissing) == 0 {
		if _, had := sub.MissingEpisodes[seasonKey]; had {
			delete(sub.MissingEpisodes, seasonKey)
			changed = true
		}
	} else {
		if !intSliceEqual(sub.MissingEpisodes[seasonKey], curMissing) {
			sub.MissingEpisodes[seasonKey] = curMissing
			changed = true
		}
	}

	// 3. 同步推进版本进度：
	//   3a. 单条启用非洗版规则（包含指定了字幕组/站点过滤的单版本订阅）：直接合并媒体库与父行已完成集，并同步 LackEpisode/Completed；
	//   3b. 多版本规则的老库迁移兜底：若某版本缺失 completed_episodes 但已有 episode_priority，将其中已在库集号回填，避免反复重下。
	allExpected := expectedEpisodeRange(sub)
	syncVersionProgressWithSet := func(vid string, addSet map[int]bool) {
		if sub.VersionProgress == nil {
			sub.VersionProgress = make(map[string]VersionProgress)
		}
		vp := sub.VersionProgress[vid]
		vSet := make(map[int]bool, len(vp.CompletedEpisodes)+len(addSet))
		for _, ep := range vp.CompletedEpisodes {
			if ep > 0 {
				vSet[ep] = true
			}
		}
		vChanged := false
		for ep := range addSet {
			if ep > 0 && !vSet[ep] {
				vSet[ep] = true
				vChanged = true
			}
		}
		if vChanged {
			merged := make([]int, 0, len(vSet))
			for ep := range vSet {
				merged = append(merged, ep)
			}
			sort.Ints(merged)
			vp.CompletedEpisodes = merged
		}
		vLack := 0
		for _, ep := range allExpected {
			if ep > 0 && !vSet[ep] {
				vLack++
			}
		}
		if vp.LackEpisode != vLack {
			vp.LackEpisode = vLack
			vChanged = true
		}
		vCompleted := sub.TotalEpisode > 0 && vLack == 0 && len(vSet) > 0
		if vCompleted && !vp.Completed {
			vp.Completed = true
			vChanged = true
		}
		if vChanged {
			sub.VersionProgress[vid] = vp
			changed = true
		}
	}

	if idx, rule, ok := singleEnabledNonBestVersionRule(sub); ok {
		syncVersionProgressWithSet(rule.ResolvedID(idx), doneSet)
	} else if len(sub.VersionRules) > 0 && sub.VersionProgress != nil {
		for idx, rule := range sub.VersionRules {
			if !rule.IsEnabled() {
				continue
			}
			vid := rule.ResolvedID(idx)
			vp, exists := sub.VersionProgress[vid]
			if !exists || len(vp.CompletedEpisodes) > 0 || len(vp.EpisodePriority) == 0 {
				continue
			}
			inferred := make(map[int]bool)
			for epStr, prio := range vp.EpisodePriority {
				if prio <= 0 {
					continue
				}
				if ep, err := strconv.Atoi(strings.TrimSpace(epStr)); err == nil && ep > 0 && doneSet[ep] {
					inferred[ep] = true
				}
			}
			if len(inferred) > 0 {
				syncVersionProgressWithSet(vid, inferred)
			}
		}
	}

	newLack := len(getEffectiveMissingEpisodes(sub))
	if sub.LackEpisode != newLack {
		sub.LackEpisode = newLack
		changed = true
	}

	alreadyComplete = sub.TotalEpisode > 0 && sub.LackEpisode == 0 && len(sub.CompletedEpisodes) > 0
	return changed, alreadyComplete
}

// SyncActiveSubscribesWithLibrary 批量将全部活跃订阅与媒体库对齐（扣减已入库集数、自动归档已完整在库的非洗版订阅）。
func (c *SubscribeChain) SyncActiveSubscribesWithLibrary(ctx context.Context) (updated int, archived int) {
	if c == nil || c.deps.Repo == nil || c.deps.LibraryChecker == nil {
		return 0, 0
	}
	subs, err := c.deps.Repo.ListActiveSubscribes(ctx)
	if err != nil {
		return 0, 0
	}
	for _, ref := range subs {
		if ctx.Err() != nil {
			break
		}
		if ref == nil || ref.SkipLibraryCheck {
			continue
		}
		unlock, lerr := c.deps.SubLock.Acquire(ctx, ref.ID)
		if lerr != nil {
			continue
		}
		sub, gerr := c.deps.Repo.GetSubscribe(ctx, ref.ID)
		if gerr != nil || sub == nil || sub.SkipLibraryCheck {
			unlock()
			continue
		}
		initSnap := cloneSubscribeUserSnapshot(sub)
		changed, alreadyComplete := c.applyLibraryPresenceToSub(ctx, sub)
		if alreadyComplete {
			allCollected, wantHold, wantKeepBest, topTierReached := c.evaluateCollectionCompletion(ctx, sub)
			if allCollected && !wantHold && (!wantKeepBest || topTierReached) {
				if aerr := c.deps.Repo.ArchiveSubscribe(ctx, sub); aerr == nil {
					archived++
					if c.deps.Events != nil {
						c.deps.Events.Publish(ctx, domain.EventSubscribeComplete, sub)
					}
					if c.deps.Logger != nil {
						c.deps.Logger.InfoContext(ctx, "媒体库对齐发现已完整入库，订阅自动归档",
							"sub_id", sub.ID, "name", sub.Name, "type", string(sub.Type), "season", sub.Season)
					}
				}
				unlock()
				continue
			}
		}
		if changed {
			if serr := c.rebaseAndSaveWithSnapshotLocked(ctx, sub, initSnap, nil); serr == nil {
				updated++
			}
		}
		unlock()
	}
	return updated, archived
}

func intSliceEqual(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
