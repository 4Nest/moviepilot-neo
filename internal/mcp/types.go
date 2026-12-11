// Package mcp 实现 MoviePilot-Neo-Go L4 层的 MCP 2.0 Streamable HTTP 协议服务、
// 全部 22 个业务工具、4 个只读资源、3 个提示词模板，以及 mpm_ 个人令牌安全体系与 REST 403 硬隔离中间件。
package mcp

import (
	"context"
	"encoding/json"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// SupportedProtocolVersions 支持协商的 MCP 协议版本（默认首位最新）。
var SupportedProtocolVersions = []string{
	"2025-11-25",
	"2025-06-18",
	"2024-11-05",
}

// DefaultProtocolVersion 默认协商的 MCP 协议版本。
const DefaultProtocolVersion = "2025-11-25"

// JSON-RPC 2.0 标准错误码。
const (
	RPCErrParseError     = -32700
	RPCErrInvalidRequest = -32600
	RPCErrMethodNotFound = -32601
	RPCErrInvalidParams  = -32602
	RPCErrInternalError  = -32603
	RPCErrForbidden      = -32003
)

// Principal 表示已通过 MCP 鉴权的实时主体（区分全局 API_TOKEN 与个人 mpm_ 令牌）。
type Principal struct {
	AuthType string `json:"auth_type"` // global_api_token | personal_mcp_key
	IsAdmin  bool   `json:"is_admin"`
	Username string `json:"username"`
	UserID   int64  `json:"user_id,omitempty"`
	KeyID    string `json:"key_id,omitempty"`
}

// ToolAnnotations 对齐 MCP 2.0 工具行为注解规范。
type ToolAnnotations struct {
	Title           string `json:"title,omitempty"`
	ReadOnlyHint    bool   `json:"readOnlyHint"`
	DestructiveHint bool   `json:"destructiveHint"`
	IdempotentHint  bool   `json:"idempotentHint"`
	OpenWorldHint   bool   `json:"openWorldHint"`
}

// ToolInfo 表示对外返回的单个 MCP 工具摘要。
type ToolInfo struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema map[string]any  `json:"inputSchema"`
	Annotations ToolAnnotations `json:"annotations"`
}

// ResourceInfo 表示对外返回的单个 MCP 只读资源摘要。
type ResourceInfo struct {
	URI         string `json:"uri"`
	Name        string `json:"name"`
	Description string `json:"description"`
	MimeType    string `json:"mimeType"`
}

// PromptArgument 表示提示词模板参数定义。
type PromptArgument struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Required    bool   `json:"required"`
}

// PromptInfo 表示对外返回的提示词模板摘要。
type PromptInfo struct {
	Name        string           `json:"name"`
	Description string           `json:"description"`
	Arguments   []PromptArgument `json:"arguments"`
}

// JSONRPCRequest 表示 JSON-RPC 2.0 请求帧。
type JSONRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// JSONRPCErrorBody 表示 JSON-RPC 2.0 错误体。
type JSONRPCErrorBody struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

// JSONRPCResponse 表示 JSON-RPC 2.0 统一响应帧。
type JSONRPCResponse struct {
	JSONRPC string            `json:"jsonrpc"`
	ID      any               `json:"id"`
	Result  any               `json:"result,omitempty"`
	Error   *JSONRPCErrorBody `json:"error,omitempty"`
}

// ==================== 后端业务窄接口（供 L4 internal/api 与 cmd/mp-neo 装配） ====================

// MediaExistResult 描述媒体库库存查询结果。
type MediaExistResult struct {
	Exists     bool             `json:"exists"`
	Recognized bool             `json:"recognized"`
	Server     string           `json:"server,omitempty"`
	ServerType string           `json:"server_type,omitempty"`
	ItemID     string           `json:"item_id,omitempty"`
	Media      *domain.MediaInfo `json:"media,omitempty"`
	Seasons    map[int][]int    `json:"seasons,omitempty"`
}

// MediaBackend 抽象媒体搜索、识别与库存检查业务能力。
type MediaBackend interface {
	Search(ctx context.Context, title, source string) (*domain.ParsedMedia, []domain.MediaInfo, error)
	Recognize(ctx context.Context, title, subtitle, source string) (*domain.ParsedMedia, *domain.MediaInfo, error)
	Exists(ctx context.Context, title string, tmdbID int, mtype domain.MediaType, season *int, server string) (*MediaExistResult, error)
}

// TorrentSearchItem 表示种子搜索结果项。
type TorrentSearchItem struct {
	Torrent domain.TorrentInfo  `json:"torrent"`
	Meta    *domain.ParsedMedia `json:"meta,omitempty"`
}

// TorrentSearchRequest 表示种子搜索参数。
type TorrentSearchRequest struct {
	Title      string           `json:"title,omitempty"`
	TMDBID     int              `json:"tmdbid,omitempty"`
	DoubanID   string           `json:"doubanid,omitempty"`
	BangumiID  int              `json:"bangumiid,omitempty"`
	Type       domain.MediaType `json:"type,omitempty"`
	Season     *int             `json:"season,omitempty"`
	Sites      []int64          `json:"sites,omitempty"`
	RuleGroups []string         `json:"rule_groups,omitempty"`
}

// TorrentBackend 抽象站点种子检索业务能力。
type TorrentBackend interface {
	Search(ctx context.Context, req TorrentSearchRequest) ([]TorrentSearchItem, error)
}

// SubscribeRecord 表示订阅完整记录（用于列表、归属校验与局部更新）。
type SubscribeRecord struct {
	ID                  int64    `json:"id"`
	Name                string   `json:"name"`
	Year                string   `json:"year,omitempty"`
	Type                string   `json:"type,omitempty"`
	Season              *int     `json:"season,omitempty"`
	TMDBID              int      `json:"tmdbid,omitempty"`
	MediaSource         string   `json:"media_source,omitempty"`
	MediaID             string   `json:"media_id,omitempty"`
	Username            string   `json:"username,omitempty"`
	State               string   `json:"state,omitempty"`
	TotalEpisode        int      `json:"total_episode,omitempty"`
	StartEpisode        int      `json:"start_episode,omitempty"`
	LackEpisode         int      `json:"lack_episode,omitempty"`
	BestVersion         int      `json:"best_version,omitempty"`
	BestVersionFull     int      `json:"best_version_full,omitempty"`
	IncludeVariants     int      `json:"include_variants,omitempty"`
	IncludeVariantTypes []string `json:"include_variant_types,omitempty"`
	Quality             string   `json:"quality,omitempty"`
	Resolution          string   `json:"resolution,omitempty"`
	Effect              string   `json:"effect,omitempty"`
	Include             string   `json:"include,omitempty"`
	Exclude             string   `json:"exclude,omitempty"`
	FilterGroups        []string `json:"filter_groups,omitempty"`
	Sites               []int64  `json:"sites,omitempty"`
	SavePath            string   `json:"save_path,omitempty"`
	Downloader          string   `json:"downloader,omitempty"`
	CustomWords         string   `json:"custom_words,omitempty"`
	Keyword             string   `json:"keyword,omitempty"`
	EpisodeGroup        string   `json:"episode_group,omitempty"`
	MediaCategory       string   `json:"media_category,omitempty"`
	LastUpdate          string   `json:"last_update,omitempty"`
}

// SubscribeBackend 抽象订阅全生命周期读写与异步搜索触发能力。
type SubscribeBackend interface {
	List(ctx context.Context, state string) ([]SubscribeRecord, error)
	Get(ctx context.Context, id int64) (*SubscribeRecord, error)
	Add(ctx context.Context, username string, args map[string]any) (id int64, message string, err error)
	Update(ctx context.Context, id int64, safePatch map[string]any) (*SubscribeRecord, error)
	Delete(ctx context.Context, id int64) error
	TriggerSearch(ctx context.Context, id *int64, forceSearch bool) error
}

// DownloadItem 表示活跃下载任务。
type DownloadItem struct {
	Hash       string  `json:"hash"`
	Name       string  `json:"name"`
	Title      string  `json:"title,omitempty"`
	State      string  `json:"state,omitempty"`
	Progress   float64 `json:"progress"`
	Size       int64   `json:"size,omitempty"`
	Downloader string  `json:"downloader,omitempty"`
	SavePath   string  `json:"save_path,omitempty"`
}

// DownloadHistoryItem 表示下载历史记录。
type DownloadHistoryItem struct {
	ID           int64  `json:"id"`
	Title        string `json:"title"`
	Year         string `json:"year,omitempty"`
	Type         string `json:"type,omitempty"`
	Seasons      string `json:"seasons,omitempty"`
	Episodes     string `json:"episodes,omitempty"`
	TorrentName  string `json:"torrent_name,omitempty"`
	TorrentSite  string `json:"torrent_site,omitempty"`
	Downloader   string `json:"downloader,omitempty"`
	DownloadHash string `json:"download_hash,omitempty"`
	Date         string `json:"date,omitempty"`
}

// DownloadBackend 抽象下载列表、任务控制、添加与历史查询能力。
type DownloadBackend interface {
	List(ctx context.Context, downloader string) ([]DownloadItem, error)
	Control(ctx context.Context, hash, action, downloader string) (bool, error)
	Add(ctx context.Context, username string, args map[string]any) (success bool, message string, data any, err error)
	History(ctx context.Context, page, count int) ([]DownloadHistoryItem, error)
}

// TransferHistoryItem 表示文件整理历史记录。
type TransferHistoryItem struct {
	ID       int64  `json:"id"`
	Title    string `json:"title"`
	Year     string `json:"year,omitempty"`
	Type     string `json:"type,omitempty"`
	Seasons  string `json:"seasons,omitempty"`
	Episodes string `json:"episodes,omitempty"`
	Mode     string `json:"mode,omitempty"`
	Status   bool   `json:"status"`
	ErrMsg   string `json:"errmsg,omitempty"`
	Src      string `json:"src,omitempty"`
	Dest     string `json:"dest,omitempty"`
	Date     string `json:"date,omitempty"`
}

// TransferQueueTask 表示整理队列中的单个任务。
type TransferQueueTask struct {
	Name           string `json:"name,omitempty"`
	Path           string `json:"path,omitempty"`
	Size           int64  `json:"size,omitempty"`
	State          string `json:"state,omitempty"`
	ContentVariant string `json:"content_variant,omitempty"`
}

// TransferQueueJob 表示整理队列中按剧/季分组的任务组。
type TransferQueueJob struct {
	Title  string              `json:"title,omitempty"`
	Season *int                `json:"season,omitempty"`
	Tasks  []TransferQueueTask `json:"tasks,omitempty"`
}

// TransferBackend 抽象重命名预览、整理历史、队列查询与触发整理能力。
type TransferBackend interface {
	Preview(ctx context.Context, args map[string]any) (success bool, message string, data any, err error)
	History(ctx context.Context, title string, status *bool, page, count int) ([]TransferHistoryItem, error)
	Queue(ctx context.Context) ([]TransferQueueJob, error)
	RunAsync(ctx context.Context) error
}

// SiteSummary 表示严格脱敏后的站点摘要（严禁包含 Cookie/UA/APIKey/Token）。
type SiteSummary struct {
	ID               int64  `json:"id"`
	Name             string `json:"name"`
	Domain           string `json:"domain"`
	IsActive         bool   `json:"is_active"`
	Pri              int    `json:"pri"`
	Public           bool   `json:"public"`
	RSSConfigured    bool   `json:"rss_configured"`
	CookieConfigured bool   `json:"cookie_configured"`
	LimitInterval    int    `json:"limit_interval,omitempty"`
	LimitCount       int    `json:"limit_count,omitempty"`
	LimitSeconds     int    `json:"limit_seconds,omitempty"`
}

// SiteBackend 抽象脱敏站点列表查询能力。
type SiteBackend interface {
	List(ctx context.Context, activeOnly bool) ([]SiteSummary, error)
}

// WorkflowSummary 表示工作流状态摘要。
type WorkflowSummary struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	Description   string `json:"description,omitempty"`
	State         string `json:"state,omitempty"`
	TriggerType   string `json:"trigger_type,omitempty"`
	Timer         string `json:"timer,omitempty"`
	EventType     string `json:"event_type,omitempty"`
	RunCount      int    `json:"run_count"`
	Result        string `json:"result,omitempty"`
	CurrentAction string `json:"current_action,omitempty"`
}

// WorkflowBackend 抽象工作流列表查询与执行触发能力。
type WorkflowBackend interface {
	List(ctx context.Context) ([]WorkflowSummary, error)
	Get(ctx context.Context, id int64) (*WorkflowSummary, error)
	Run(ctx context.Context, id int64, fromBegin bool) (success bool, message string, err error)
}

// LogQueryResult 表示结构化日志查询结果。
type LogQueryResult struct {
	HasMore bool               `json:"has_more"`
	Items   []domain.LogRecord `json:"items"`
}

// LogBackend 抽象结构化日志查询能力（对接 NeoLog v2）。
type LogBackend interface {
	Query(ctx context.Context, params domain.LogQueryParams) (*LogQueryResult, error)
}

// PluginToolSpec 描述由已运行插件动态挂载的 MCP 工具。
type PluginToolSpec struct {
	FullName       string         `json:"full_name"` // plugin_<id>_<tool>（仅 [a-zA-Z0-9_-]，≤ 64 字符）
	PluginID       string         `json:"plugin_id"`
	ToolName       string         `json:"tool_name"`
	Description    string         `json:"description,omitempty"`
	InputSchema    map[string]any `json:"input_schema,omitempty"`
	ReadOnly       bool           `json:"read_only"`
	AllowedForUser bool           `json:"allowed_for_user"` // 仅声明 read_only 且获用户授权快照后对普通 MCP 用户开放
}

// PluginToolBackend 抽象插件动态 MCP 工具发现与调用能力（由 L4 装配 pluginhost.Manager 适配）。
type PluginToolBackend interface {
	ListTools() []PluginToolSpec
	InvokeTool(ctx context.Context, pluginID, toolName string, args map[string]any, principal *Principal) (any, error)
}

// Backend 汇总 MCP Server 所需的全部业务窄接口。
type Backend struct {
	Version                  string
	Superuser                string
	TVRenameFormatHasVariant func() bool

	Media     MediaBackend
	Torrent   TorrentBackend
	Subscribe SubscribeBackend
	Download  DownloadBackend
	Transfer  TransferBackend
	Site      SiteBackend
	Workflow  WorkflowBackend
	Logs      LogBackend
	Plugins   PluginToolBackend
	Events    domain.EventPublisher

	Clock func() time.Time
}

func (b *Backend) version() string {
	if b != nil && b.Version != "" {
		return b.Version
	}
	return "2.0.0-neo-go"
}

func (b *Backend) superuser() string {
	if b != nil && b.Superuser != "" {
		return b.Superuser
	}
	return "admin"
}
