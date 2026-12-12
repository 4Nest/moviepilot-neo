// Package downloader 提供 MoviePilot-Neo-Go L2 统一下载器抽象、多实例管理、路径映射、
// Bencode InfoHash 解析以及 qBittorrent / Transmission / rTorrent 原生 Go 驱动。
package downloader

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// TypeQBittorrent 表示 qBittorrent 下载器驱动类型。
	TypeQBittorrent = "qbittorrent"
	// TypeTransmission 表示 Transmission 下载器驱动类型。
	TypeTransmission = "transmission"
	// TypeRTorrent 表示 rTorrent 下载器驱动类型。
	TypeRTorrent = "rtorrent"

	// DefaultTorrentTag 对齐老 Neo 默认种子管理标签（匹配时大小写不敏感，兼容 MOVIEPILOT / MoviePilot）。
	DefaultTorrentTag = "MOVIEPILOT"
	// TransferredTag 整理完成后写入下载器的标记标签；带此标签的种子不再进入自动整理队列。
	TransferredTag = "已整理"
)

var (
	// ErrDownloaderNotFound 表示指定下载器实例不存在。
	ErrDownloaderNotFound = errors.New("下载器实例不存在")
	// ErrUnsupportedType 表示不支持的下载器类型。
	ErrUnsupportedType = errors.New("不支持的下载器类型")
	// ErrInvalidConfig 表示下载器配置缺失或非法。
	ErrInvalidConfig = errors.New("下载器配置无效")
)

// DriverError 表示下载器调用过程中产生的结构化错误（附带可选 HTTP 状态码）。
type DriverError struct {
	Driver     string
	Message    string
	StatusCode int
}

func (e *DriverError) Error() string {
	if e.Driver != "" {
		return fmt.Sprintf("[%s] %s", e.Driver, e.Message)
	}
	return e.Message
}

// PathMapping 定义下载器内部路径与本机宿主路径的前缀映射规则。
type PathMapping struct {
	RemotePrefix string `json:"remote_prefix"`
	LocalPrefix  string `json:"local_prefix"`
}

// InstanceConfig 描述单个下载器实例的配置契约。
type InstanceConfig struct {
	Name                string        `json:"name"`
	Type                string        `json:"type"` // qbittorrent | transmission | rtorrent
	BaseURL             string        `json:"base_url,omitempty"`
	Host                string        `json:"host,omitempty"`
	Port                int           `json:"port,omitempty"`
	Path                string        `json:"path,omitempty"` // 如 /transmission/rpc 或 /RPC2
	Username            string        `json:"username,omitempty"`
	Password            string        `json:"-"` // 严禁序列化输出
	APIKey              string        `json:"-"` // qBittorrent 5.x 原生 API Key（Bearer 认证），严禁序列化输出
	Default             bool          `json:"default,omitempty"`
	BTDefault           bool          `json:"bt_default,omitempty"`
	BTSavePath          string        `json:"bt_save_path,omitempty"`
	Enabled             bool          `json:"enabled,omitempty"`
	Category            string        `json:"category,omitempty"`
	SavePath            string        `json:"save_path,omitempty"`
	DownloadRoot        string        `json:"download_root,omitempty"` // 空目录安全清理边界根目录
	PathMappings        []PathMapping `json:"path_mappings,omitempty"`
	TransferExcludeTags []string      `json:"transfer_exclude_tags,omitempty"`
	RenamePartialFiles  bool          `json:"rename_partial_files,omitempty"`
	Sequential          bool          `json:"sequential,omitempty"`
	Timeout             time.Duration `json:"timeout,omitempty"`
}

// TorrentItem 表示跨下载器统一的标准化种子状态模型（含死种停滞监测所需字段）。
type TorrentItem struct {
	Downloader        string   `json:"downloader,omitempty"`
	Hash              string   `json:"hash"` // 统一 40 位小写 hex
	Name              string   `json:"name"`
	Size              int64    `json:"size"`
	Completed         int64    `json:"completed,omitempty"`
	Progress          float64  `json:"progress"` // 0 ~ 100
	State             string   `json:"state"`
	RawState          string   `json:"raw_state,omitempty"`
	SavePath          string   `json:"save_path"`
	ContentPath       string   `json:"content_path"`
	MappedSavePath    string   `json:"mapped_save_path,omitempty"`
	MappedContentPath string   `json:"mapped_content_path,omitempty"`
	Category          string   `json:"category,omitempty"`
	Tags              []string `json:"tags,omitempty"`
	Ratio             float64  `json:"ratio"`
	DownloadSpeed     int64    `json:"download_speed"`
	UploadSpeed       int64    `json:"upload_speed"`
	AddedOn           int64    `json:"added_on"`      // Unix 秒
	CompletionOn      int64    `json:"completion_on"` // Unix 秒
	LastActivity      int64    `json:"last_activity"` // Unix 秒
	NumSeeds          int      `json:"num_seeds,omitempty"`
	NumComplete       int      `json:"num_complete,omitempty"`
	NumLeechs         int      `json:"num_leechs,omitempty"`
	NumIncomplete     int      `json:"num_incomplete,omitempty"`
	IsCompleted       bool     `json:"is_completed"`
	IsPaused          bool     `json:"is_paused"`
	IsStalled         bool     `json:"is_stalled"`
	ErrorString       string   `json:"error_string,omitempty"`
}

// TorrentFile 描述种子内的单个文件条目。
type TorrentFile struct {
	Index    int     `json:"index"`
	Name     string  `json:"name"`
	Size     int64   `json:"size"`
	Progress float64 `json:"progress"`
	Priority int     `json:"priority"`
	Wanted   bool    `json:"wanted"`
}

// AddOptions 描述添加下载任务的统一选项。
type AddOptions struct {
	TorrentBytes       []byte        `json:"-"`
	FileName           string        `json:"file_name,omitempty"`
	URL                string        `json:"url,omitempty"`
	Magnet             string        `json:"magnet,omitempty"`
	SavePath           string        `json:"save_path,omitempty"`
	Category           string        `json:"category,omitempty"`
	Tags               []string      `json:"tags,omitempty"`
	Paused             bool          `json:"paused,omitempty"`
	SkipChecking       bool          `json:"skip_checking,omitempty"`
	AutoTMM            *bool         `json:"auto_tmm,omitempty"`
	Sequential         bool          `json:"sequential,omitempty"`
	FirstLastPiecePrio bool          `json:"first_last_piece_prio,omitempty"`
	UploadLimitBytes   int64         `json:"upload_limit_bytes,omitempty"`   // bytes/s
	DownloadLimitBytes int64         `json:"download_limit_bytes,omitempty"` // bytes/s
	RatioLimit         float64       `json:"ratio_limit,omitempty"`
	SeedingTimeLimit   int           `json:"seeding_time_limit,omitempty"` // 分钟
	SuperSeeding       bool          `json:"super_seeding,omitempty"`
	ActionDelay        time.Duration `json:"action_delay,omitempty"`
	Cookie             string        `json:"-"` // 严禁序列化或日志输出
}

// AddResult 表示添加种子后的返回结果。
type AddResult struct {
	Hash          string `json:"hash"`
	AlreadyExists bool   `json:"already_exists,omitempty"`
	Name          string `json:"name,omitempty"`
}

// ListFilter 定义种子列表查询过滤条件。
type ListFilter struct {
	Hashes              []string `json:"hashes,omitempty"`
	Category            string   `json:"category,omitempty"`
	Tags                []string `json:"tags,omitempty"`
	Status              string   `json:"status,omitempty"` // downloading | completed | seeding | paused | stalled
	ExcludeTransferTags bool     `json:"exclude_transfer_tags,omitempty"`
}

// SpeedLimit 定义下载器全局限速参数（单位 KB/s；nil 表示不改动，0 表示解除限速）。
type SpeedLimit struct {
	DownloadKBps *int64 `json:"download_kbps,omitempty"`
	UploadKBps   *int64 `json:"upload_kbps,omitempty"`
}

// TransferStats 表示下载器全局速率与磁盘状态。
type TransferStats struct {
	DownloadSpeed    int64  `json:"download_speed"`
	UploadSpeed      int64  `json:"upload_speed"`
	DownloadData     int64  `json:"download_data"`
	UploadData       int64  `json:"upload_data"`
	FreeSpace        int64  `json:"free_space,omitempty"`
	HasFreeSpace     bool   `json:"has_free_space,omitempty"`
	ConnectionStatus string `json:"connection_status,omitempty"`
}

// DeleteResult 表示删种及空目录安全清理结果。
type DeleteResult struct {
	DeletedCount int `json:"deleted_count"`
	RemovedDirs  int `json:"removed_dirs"`
}

// Downloader 是所有下载器驱动实现的统一抽象接口。
type Downloader interface {
	Name() string
	Type() string
	Ping(ctx context.Context) (string, error)
	ListTorrents(ctx context.Context, filter ListFilter) ([]TorrentItem, error)
	AddTorrent(ctx context.Context, opts AddOptions) (*AddResult, error)
	StartTorrents(ctx context.Context, hashes []string) error
	StopTorrents(ctx context.Context, hashes []string) error
	RemoveTorrents(ctx context.Context, hashes []string, deleteFiles bool) (*DeleteResult, error)
	SetTorrentTags(ctx context.Context, hashes []string, tags []string, appendMode bool) error
	SetTorrentCategory(ctx context.Context, hashes []string, category string) error
	SetSpeedLimit(ctx context.Context, limit SpeedLimit) error
	GetTransferStats(ctx context.Context) (*TransferStats, error)
	GetTorrentFiles(ctx context.Context, hash string) ([]TorrentFile, error)
	SetWantedFiles(ctx context.Context, hash string, wantedIDs []int, unwantedIDs []int) error
	Reannounce(ctx context.Context, hashes []string) error
}

// NewDriver 根据实例配置构造对应的下载器驱动。
func NewDriver(cfg InstanceConfig, httpClient *http.Client) (Downloader, error) {
	switch strings.ToLower(strings.TrimSpace(cfg.Type)) {
	case TypeQBittorrent, "qb":
		return NewQBittorrentClient(cfg, httpClient)
	case TypeTransmission, "tr":
		return NewTransmissionClient(cfg, httpClient)
	case TypeRTorrent, "rt":
		return NewRTorrentClient(cfg, httpClient)
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedType, cfg.Type)
	}
}

type managedInstance struct {
	cfg    InstanceConfig
	driver Downloader
}

// MultiManager 统一管理多个下载器实例，提供路径映射、TORRENT_TAG 标签隔离、TransferExcludeTags 排除与死种检测能力。
type MultiManager struct {
	mu                sync.RWMutex
	instances         map[string]*managedInstance
	defaultName       string
	globalClient      *http.Client
	logger            *slog.Logger
	requiredTags      []string
	globalExcludeTags []string
}

// NewMultiManager 创建多下载器实例管理器。
func NewMultiManager(httpClient *http.Client) *MultiManager {
	return &MultiManager{
		instances:    make(map[string]*managedInstance),
		globalClient: httpClient,
	}
}

// SetRequiredTags 设置系统接管下载任务所需的必需标签（对应 TORRENT_TAG，支持逗号分隔；传空关闭标签过滤）。
func (m *MultiManager) SetRequiredTags(tags []string) {
	if m == nil {
		return
	}
	norm := NormalizeTags(tags)
	m.mu.Lock()
	m.requiredTags = norm
	m.mu.Unlock()
}

// RequiredTags 返回当前生效的系统接管必需标签副本。
func (m *MultiManager) RequiredTags() []string {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if len(m.requiredTags) == 0 {
		return nil
	}
	return append([]string(nil), m.requiredTags...)
}

// SetGlobalExcludeTags 设置全局排除整理标签（对应 systemconfig.TransferExcludeTags，与单实例排除标签取并集）。
func (m *MultiManager) SetGlobalExcludeTags(tags []string) {
	if m == nil {
		return
	}
	norm := NormalizeTags(tags)
	m.mu.Lock()
	m.globalExcludeTags = norm
	m.mu.Unlock()
}

// GlobalExcludeTags 返回当前生效的全局排除整理标签副本。
func (m *MultiManager) GlobalExcludeTags() []string {
	if m == nil {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if len(m.globalExcludeTags) == 0 {
		return nil
	}
	return append([]string(nil), m.globalExcludeTags...)
}

// MergeTorrentTags 将系统必需标签（TORRENT_TAG）与调用方自定义标签合并去重，确保下单后的种子可被自动整理识别。
func (m *MultiManager) MergeTorrentTags(customTags []string) []string {
	req := m.RequiredTags()
	if len(req) == 0 {
		return NormalizeTags(customTags)
	}
	merged := make([]string, 0, len(req)+len(customTags))
	merged = append(merged, req...)
	merged = append(merged, customTags...)
	return NormalizeTags(merged)
}

// SetLogger 注入下载器板块结构化日志记录器（由 L4 装配 ScopeDownload）。
func (m *MultiManager) SetLogger(l *slog.Logger) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.logger = l
	m.mu.Unlock()
}

// Register 根据配置创建并注册下载器实例。
func (m *MultiManager) Register(cfg InstanceConfig) (Downloader, error) {
	name := strings.TrimSpace(cfg.Name)
	if name == "" {
		return nil, fmt.Errorf("%w: 缺少下载器实例名称", ErrInvalidConfig)
	}
	cfg.Name = name
	driver, err := NewDriver(cfg, m.globalClient)
	if err != nil {
		return nil, err
	}
	m.RegisterDriver(cfg, driver)
	return driver, nil
}

// RegisterDriver 注册已构造好的下载器驱动（便于依赖注入与测试）。
func (m *MultiManager) RegisterDriver(cfg InstanceConfig, driver Downloader) {
	m.mu.Lock()
	defer m.mu.Unlock()

	name := strings.TrimSpace(cfg.Name)
	if name == "" && driver != nil {
		name = driver.Name()
	}
	cfg.Name = name
	m.instances[name] = &managedInstance{
		cfg:    cfg,
		driver: driver,
	}
	if cfg.Default {
		m.defaultName = name
	} else if m.defaultName == "" || m.defaultName == name {
		m.defaultName = m.pickDefaultNameLocked()
	}
}

func (m *MultiManager) pickDefaultNameLocked() string {
	names := make([]string, 0, len(m.instances))
	for k := range m.instances {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if m.instances[k].cfg.Default {
			return k
		}
	}
	if len(names) > 0 {
		return names[0]
	}
	return ""
}

// DefaultName 返回当前生效的默认下载器名称（优先 default=true 实例，否则字典序首个）。
func (m *MultiManager) DefaultName() string {
	if m == nil {
		return ""
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.defaultName != "" {
		if _, ok := m.instances[m.defaultName]; ok {
			return m.defaultName
		}
	}
	return m.pickDefaultNameLocked()
}

// BTDefaultConfig 返回已注册且标记 bt_default=true 的 BT 默认下载器配置副本。
func (m *MultiManager) BTDefaultConfig() (InstanceConfig, bool) {
	if m == nil {
		return InstanceConfig{}, false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	names := make([]string, 0, len(m.instances))
	for k := range m.instances {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if inst := m.instances[k]; inst != nil && inst.cfg.BTDefault {
			return inst.cfg, true
		}
	}
	return InstanceConfig{}, false
}

// ResolveTarget 按优先级解析目标下载器与 BT 默认保存路径：
// 显式指定 > 站点绑定下载器 > 公开(BT)站点回退 bt_default 实例（附带 bt_save_path） > 系统 default=true 默认实例 > 字典序首个实例。
func (m *MultiManager) ResolveTarget(explicitName, siteDownloader string, sitePublic bool) (dlName string, btSavePath string) {
	if m == nil {
		return "", ""
	}
	m.mu.RLock()
	defer m.mu.RUnlock()

	if n := strings.TrimSpace(explicitName); n != "" {
		if _, ok := m.instances[n]; ok {
			return n, ""
		}
	}
	if n := strings.TrimSpace(siteDownloader); n != "" {
		if _, ok := m.instances[n]; ok {
			return n, ""
		}
	}
	if sitePublic {
		names := make([]string, 0, len(m.instances))
		for k := range m.instances {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			if inst := m.instances[k]; inst != nil && inst.cfg.BTDefault {
				return inst.cfg.Name, strings.TrimSpace(inst.cfg.BTSavePath)
			}
		}
	}
	if m.defaultName != "" {
		if _, ok := m.instances[m.defaultName]; ok {
			return m.defaultName, ""
		}
	}
	return m.pickDefaultNameLocked(), ""
}

// Unregister 移除指定下载器实例。
func (m *MultiManager) Unregister(name string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	delete(m.instances, name)
	if m.defaultName == name {
		m.defaultName = ""
		for k, inst := range m.instances {
			if inst.cfg.Default {
				m.defaultName = k
				return
			}
		}
		names := make([]string, 0, len(m.instances))
		for k := range m.instances {
			names = append(names, k)
		}
		sort.Strings(names)
		if len(names) > 0 {
			m.defaultName = names[0]
		}
	}
}

// Get 获取指定名称的下载器驱动；若 name 为空则返回默认下载器。
func (m *MultiManager) Get(name string) (Downloader, error) {
	m.mu.RLock()
	target := strings.TrimSpace(name)
	if target == "" {
		target = m.defaultName
	}
	inst, ok := m.instances[target]
	logger := m.logger
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrDownloaderNotFound, target)
	}
	if logger != nil {
		return &loggedDownloader{inner: inst.driver, logger: logger}, nil
	}
	return inst.driver, nil
}

// GetConfig 返回指定下载器实例配置副本。
func (m *MultiManager) GetConfig(name string) (InstanceConfig, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	target := strings.TrimSpace(name)
	if target == "" {
		target = m.defaultName
	}
	inst, ok := m.instances[target]
	if !ok {
		return InstanceConfig{}, false
	}
	return inst.cfg, true
}

// ListNames 返回所有已注册下载器名称（按字典序升序）。
func (m *MultiManager) ListNames() []string {
	m.mu.RLock()
	defer m.mu.RUnlock()

	out := make([]string, 0, len(m.instances))
	for name := range m.instances {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// MapToLocal 使用指定实例的路径映射表将下载器路径转换为本地宿主路径。
func (m *MultiManager) MapToLocal(instanceName, remotePath string) string {
	cfg, ok := m.GetConfig(instanceName)
	if !ok {
		return remotePath
	}
	return ApplyPathMappingsToLocal(remotePath, cfg.PathMappings)
}

// MapToRemote 使用指定实例的路径映射表将本地宿主路径转换为下载器内部路径。
func (m *MultiManager) MapToRemote(instanceName, localPath string) string {
	cfg, ok := m.GetConfig(instanceName)
	if !ok {
		return localPath
	}
	return ApplyPathMappingsToRemote(localPath, cfg.PathMappings)
}

// ShouldExcludeTransfer 判断给定标签列表是否命中全局或实例配置的 TransferExcludeTags。
func (m *MultiManager) ShouldExcludeTransfer(instanceName string, tags []string) bool {
	if HasExcludedTag(tags, m.GlobalExcludeTags()) {
		return true
	}
	cfg, ok := m.GetConfig(instanceName)
	if !ok {
		return false
	}
	return HasExcludedTag(tags, cfg.TransferExcludeTags)
}

// ListTorrents 查询指定实例种子并自动填充路径映射字段，按需执行标签筛选与 TransferExcludeTags 过滤。
func (m *MultiManager) ListTorrents(ctx context.Context, instanceName string, filter ListFilter) ([]TorrentItem, error) {
	m.mu.RLock()
	target := strings.TrimSpace(instanceName)
	if target == "" {
		target = m.defaultName
	}
	inst, ok := m.instances[target]
	logger := m.logger
	globalExclude := append([]string(nil), m.globalExcludeTags...)
	m.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrDownloaderNotFound, target)
	}

	reqTags := NormalizeTags(filter.Tags)
	filter.Tags = reqTags

	startAt := time.Now()
	items, err := inst.driver.ListTorrents(ctx, filter)
	if err != nil {
		if logger != nil {
			reason, status := classifyDriverError(err)
			logger.WarnContext(ctx, fmt.Sprintf("查询下载器[%s]任务列表失败：%s", inst.cfg.Name, reason),
				"downloader", inst.cfg.Name,
				"type", inst.driver.Type(),
				"reason", reason,
				"status", status,
				"span_ms", time.Since(startAt).Milliseconds(),
				"error", err.Error(),
			)
		}
		return nil, err
	}

	out := make([]TorrentItem, 0, len(items))
	for _, item := range items {
		if len(reqTags) > 0 && !containsAllTags(item.Tags, reqTags) {
			continue
		}
		if filter.ExcludeTransferTags && (HasExcludedTag(item.Tags, inst.cfg.TransferExcludeTags) || HasExcludedTag(item.Tags, globalExclude)) {
			continue
		}
		item.Downloader = inst.cfg.Name
		item.MappedSavePath = ApplyPathMappingsToLocal(item.SavePath, inst.cfg.PathMappings)
		item.MappedContentPath = ApplyPathMappingsToLocal(item.ContentPath, inst.cfg.PathMappings)
		out = append(out, item)
	}
	return out, nil
}

// ListTransferableTorrents 列出满足 TORRENT_TAG 必需标签、已完成、未带「已整理」且未被全局/实例 TransferExcludeTags 排除的待整理种子。
func (m *MultiManager) ListTransferableTorrents(ctx context.Context, instanceName string) ([]TorrentItem, error) {
	items, err := m.ListTorrents(ctx, instanceName, ListFilter{
		Status:              "completed",
		Tags:                m.RequiredTags(),
		ExcludeTransferTags: true,
	})
	if err != nil {
		return nil, err
	}
	out := make([]TorrentItem, 0, len(items))
	for _, it := range items {
		if !it.IsCompleted {
			continue
		}
		if HasTransferredTag(it.Tags) {
			continue
		}
		out = append(out, it)
	}
	return out, nil
}

// FindStalledTorrents 检测超过 maxAge 仍未完成且处于停滞/无速度状态的死种（仅限满足 TORRENT_TAG 必需标签的任务）。
func (m *MultiManager) FindStalledTorrents(ctx context.Context, instanceName string, maxAge time.Duration, now time.Time) ([]TorrentItem, error) {
	if now.IsZero() {
		now = time.Now()
	}
	items, err := m.ListTorrents(ctx, instanceName, ListFilter{
		Tags: m.RequiredTags(),
	})
	if err != nil {
		return nil, err
	}
	cutoff := now.Add(-maxAge).Unix()
	var stalled []TorrentItem
	for _, it := range items {
		if it.IsCompleted || it.Progress >= 100 {
			continue
		}
		if it.AddedOn <= 0 || it.AddedOn > cutoff {
			continue
		}
		if it.IsStalled || (it.DownloadSpeed == 0 && !it.IsPaused) {
			stalled = append(stalled, it)
		}
	}
	return stalled, nil
}

// ApplyPathMappingsToLocal 按最长前缀优先将下载器路径映射为本地路径。
func ApplyPathMappingsToLocal(remotePath string, mappings []PathMapping) string {
	return applyPrefixMappings(remotePath, mappings, false)
}

// ApplyPathMappingsToRemote 按最长前缀优先将本地路径映射为下载器路径。
func ApplyPathMappingsToRemote(localPath string, mappings []PathMapping) string {
	return applyPrefixMappings(localPath, mappings, true)
}

func applyPrefixMappings(rawPath string, mappings []PathMapping, reverse bool) string {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" || len(mappings) == 0 {
		return trimmed
	}
	normInput := normalizeSlashPath(trimmed)

	type pair struct {
		from string
		to   string
	}
	sorted := make([]pair, 0, len(mappings))
	for _, mp := range mappings {
		from, to := mp.RemotePrefix, mp.LocalPrefix
		if reverse {
			from, to = mp.LocalPrefix, mp.RemotePrefix
		}
		from = strings.TrimRight(normalizeSlashPath(from), "/")
		to = strings.TrimRight(normalizeSlashPath(to), "/")
		if from == "" || to == "" {
			continue
		}
		sorted = append(sorted, pair{from: from, to: to})
	}
	sort.Slice(sorted, func(i, j int) bool {
		return len(sorted[i].from) > len(sorted[j].from)
	})

	for _, p := range sorted {
		if normInput == p.from {
			return p.to
		}
		if strings.HasPrefix(normInput, p.from+"/") {
			rest := strings.TrimPrefix(normInput, p.from)
			return path.Clean(p.to + rest)
		}
	}
	return trimmed
}

func normalizeSlashPath(p string) string {
	s := strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	if s == "" {
		return ""
	}
	return path.Clean(s)
}

// HasExcludedTag 检查标签集合与排除标签集合是否存在交集（大小写不敏感）。
func HasExcludedTag(tags []string, excludeTags []string) bool {
	if len(tags) == 0 || len(excludeTags) == 0 {
		return false
	}
	excluded := make(map[string]struct{}, len(excludeTags))
	for _, ex := range excludeTags {
		if norm := strings.ToLower(strings.TrimSpace(ex)); norm != "" {
			excluded[norm] = struct{}{}
		}
	}
	if len(excluded) == 0 {
		return false
	}
	for _, t := range tags {
		if norm := strings.ToLower(strings.TrimSpace(t)); norm != "" {
			if _, hit := excluded[norm]; hit {
				return true
			}
		}
	}
	return false
}

// NormalizeTags 拆分、去空、去重并保持原始顺序的标签列表。
func NormalizeTags(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		for _, part := range strings.Split(item, ",") {
			clean := strings.TrimSpace(part)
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
	}
	return out
}

// NormalizeHash 将种子 InfoHash 规范化为小写去空白字符串。
func NormalizeHash(h string) string {
	return strings.ToLower(strings.TrimSpace(h))
}

// HasTransferredTag 判断种子标签列表是否已包含「已整理」标签。
func HasTransferredTag(tags []string) bool {
	return HasExcludedTag(tags, []string{TransferredTag})
}

// HasAllTags 判断 actual 标签集合是否包含 required 中的全部必需标签（大小写不敏感）。
func HasAllTags(actual []string, required []string) bool {
	return containsAllTags(actual, required)
}

func containsAllTags(actual []string, required []string) bool {
	if len(required) == 0 {
		return true
	}
	set := make(map[string]struct{}, len(actual))
	for _, t := range actual {
		set[strings.ToLower(strings.TrimSpace(t))] = struct{}{}
	}
	for _, req := range required {
		if _, ok := set[strings.ToLower(strings.TrimSpace(req))]; !ok {
			return false
		}
	}
	return true
}

func resolveBaseURL(cfg InstanceConfig, defaultPath string) (string, error) {
	if raw := strings.TrimSpace(cfg.BaseURL); raw != "" {
		return strings.TrimRight(raw, "/"), nil
	}
	host := strings.TrimSpace(cfg.Host)
	if host == "" {
		return "", fmt.Errorf("%w: 缺少 base_url 或 host", ErrInvalidConfig)
	}
	if strings.Contains(host, "://") {
		base := strings.TrimRight(host, "/")
		if cfg.Port > 0 && !strings.Contains(strings.SplitN(base, "://", 2)[1], ":") {
			base = fmt.Sprintf("%s:%d", base, cfg.Port)
		}
		if p := strings.TrimSpace(cfg.Path); p != "" && !strings.HasSuffix(base, strings.TrimRight(p, "/")) {
			base += "/" + strings.TrimLeft(p, "/")
		}
		return strings.TrimRight(base, "/"), nil
	}
	scheme := "http"
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") && strings.Count(host, ":") > 1 {
		host = "[" + host + "]"
	}
	base := fmt.Sprintf("%s://%s", scheme, host)
	if cfg.Port > 0 {
		base = fmt.Sprintf("%s:%d", base, cfg.Port)
	}
	if p := strings.TrimSpace(cfg.Path); p != "" {
		base += "/" + strings.TrimLeft(p, "/")
	} else if defaultPath != "" {
		base += "/" + strings.TrimLeft(defaultPath, "/")
	}
	return strings.TrimRight(base, "/"), nil
}

// canonicalPath 解析路径上已存在祖先的符号链接，兼容 macOS /var -> /private/var 及已被删掉的子目录。
func canonicalPath(p string) string {
	cleaned := filepath.Clean(p)
	cur := cleaned
	var tail []string
	for {
		if eval, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				eval = filepath.Join(eval, tail[i])
			}
			return filepath.Clean(eval)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return cleaned
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// CleanupEmptyDirTree 在 rootDir 安全边界内向上回溯删除空目录树（严禁删除 rootDir 本身及外部路径）。
func CleanupEmptyDirTree(startDirs []string, rootDir string) int {
	if strings.TrimSpace(rootDir) == "" {
		return 0
	}
	root := canonicalPath(rootDir)
	removed := 0

	for _, start := range startDirs {
		if strings.TrimSpace(start) == "" {
			continue
		}
		current := canonicalPath(start)
		for {
			if current == root {
				break
			}
			parent := filepath.Dir(current)
			if parent == current {
				break
			}
			rel, err := filepath.Rel(root, current)
			if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				break
			}

			info, statErr := os.Stat(current)
			if statErr != nil || !info.IsDir() {
				current = parent
				continue
			}

			entries, readErr := os.ReadDir(current)
			if readErr != nil || len(entries) > 0 {
				break
			}
			if rmErr := os.Remove(current); rmErr != nil {
				break
			}
			removed++
			current = parent
		}
	}
	return removed
}

func collectCleanupCandidates(contentPath, savePath string, mappings []PathMapping) []string {
	seen := make(map[string]struct{})
	var out []string

	addCandidate := func(raw string, isContent bool) {
		mapped := ApplyPathMappingsToLocal(raw, mappings)
		trimmed := strings.TrimSpace(mapped)
		if trimmed == "" {
			return
		}
		resolved := filepath.Clean(trimmed)
		if isContent {
			if info, err := os.Stat(resolved); err == nil {
				if !info.IsDir() {
					resolved = filepath.Dir(resolved)
				}
			} else if filepath.Ext(resolved) != "" {
				resolved = filepath.Dir(resolved)
			}
		}
		canon := canonicalPath(resolved)
		if _, ok := seen[canon]; !ok {
			seen[canon] = struct{}{}
			out = append(out, canon)
		}
	}

	addCandidate(contentPath, true)
	addCandidate(savePath, false)
	return out
}

// ==================== 下载器结构化可观测包装器 ====================

type loggedDownloader struct {
	inner  Downloader
	logger *slog.Logger
}

func (l *loggedDownloader) Name() string { return l.inner.Name() }
func (l *loggedDownloader) Type() string { return l.inner.Type() }

func (l *loggedDownloader) Ping(ctx context.Context) (string, error) {
	startAt := time.Now()
	ver, err := l.inner.Ping(ctx)
	elapsedMs := time.Since(startAt).Milliseconds()
	if err != nil {
		reason, status := classifyDriverError(err)
		l.logger.WarnContext(ctx, fmt.Sprintf("下载器[%s]连接或认证探测失败：%s", l.inner.Name(), reason),
			"downloader", l.inner.Name(),
			"type", l.inner.Type(),
			"reason", reason,
			"status", status,
			"span_ms", elapsedMs,
			"error", err.Error(),
		)
		return "", err
	}
	l.logger.DebugContext(ctx, fmt.Sprintf("下载器[%s]连通性正常", l.inner.Name()),
		"downloader", l.inner.Name(),
		"type", l.inner.Type(),
		"version", ver,
		"span_ms", elapsedMs,
	)
	return ver, nil
}

func (l *loggedDownloader) ListTorrents(ctx context.Context, filter ListFilter) ([]TorrentItem, error) {
	startAt := time.Now()
	items, err := l.inner.ListTorrents(ctx, filter)
	if err != nil {
		reason, status := classifyDriverError(err)
		l.logger.WarnContext(ctx, fmt.Sprintf("下载器[%s]拉取种子列表失败：%s", l.inner.Name(), reason),
			"downloader", l.inner.Name(),
			"type", l.inner.Type(),
			"reason", reason,
			"status", status,
			"span_ms", time.Since(startAt).Milliseconds(),
			"error", err.Error(),
		)
		return nil, err
	}
	return items, nil
}

func (l *loggedDownloader) AddTorrent(ctx context.Context, opts AddOptions) (*AddResult, error) {
	startAt := time.Now()
	res, err := l.inner.AddTorrent(ctx, opts)
	elapsedMs := time.Since(startAt).Milliseconds()
	title := strings.TrimSuffix(strings.TrimSpace(opts.FileName), ".torrent")
	if err != nil {
		reason, status := classifyDriverError(err)
		l.logger.WarnContext(ctx, fmt.Sprintf("推送种子至下载器[%s]失败：%s", l.inner.Name(), reason),
			"downloader", l.inner.Name(),
			"type", l.inner.Type(),
			"title", title,
			"save_path", opts.SavePath,
			"category", opts.Category,
			"tags", strings.Join(opts.Tags, ","),
			"reason", reason,
			"status", status,
			"span_ms", elapsedMs,
			"error", err.Error(),
		)
		return nil, err
	}
	hash := ""
	name := title
	already := false
	if res != nil {
		hash = res.Hash
		if strings.TrimSpace(res.Name) != "" {
			name = strings.TrimSpace(res.Name)
		}
		already = res.AlreadyExists
	}
	// 成功明细记 DEBUG，由上层业务入口（手动推送/订阅自动推送）统一写入携带站点与订阅上下文的单条 INFO，避免重复刷屏
	l.logger.DebugContext(ctx, fmt.Sprintf("下载器[%s]接收种子完成", l.inner.Name()),
		"downloader", l.inner.Name(),
		"type", l.inner.Type(),
		"title", name,
		"hash", hash,
		"save_path", opts.SavePath,
		"category", opts.Category,
		"tags", strings.Join(opts.Tags, ","),
		"already_exists", already,
		"span_ms", elapsedMs,
	)
	return res, nil
}

func (l *loggedDownloader) StartTorrents(ctx context.Context, hashes []string) error {
	startAt := time.Now()
	err := l.inner.StartTorrents(ctx, hashes)
	elapsedMs := time.Since(startAt).Milliseconds()
	firstHash := firstHashSample(hashes)
	if err != nil {
		reason, status := classifyDriverError(err)
		l.logger.WarnContext(ctx, fmt.Sprintf("下载器[%s]启动种子失败：%s", l.inner.Name(), reason),
			"downloader", l.inner.Name(),
			"type", l.inner.Type(),
			"action", "start",
			"count", len(hashes),
			"hash", firstHash,
			"reason", reason,
			"status", status,
			"span_ms", elapsedMs,
			"error", err.Error(),
		)
		return err
	}
	l.logger.InfoContext(ctx, fmt.Sprintf("下载器[%s]已启动 %d 个种子任务", l.inner.Name(), len(hashes)),
		"downloader", l.inner.Name(),
		"type", l.inner.Type(),
		"action", "start",
		"count", len(hashes),
		"hash", firstHash,
		"span_ms", elapsedMs,
	)
	return nil
}

func (l *loggedDownloader) StopTorrents(ctx context.Context, hashes []string) error {
	startAt := time.Now()
	err := l.inner.StopTorrents(ctx, hashes)
	elapsedMs := time.Since(startAt).Milliseconds()
	firstHash := firstHashSample(hashes)
	if err != nil {
		reason, status := classifyDriverError(err)
		l.logger.WarnContext(ctx, fmt.Sprintf("下载器[%s]暂停种子失败：%s", l.inner.Name(), reason),
			"downloader", l.inner.Name(),
			"type", l.inner.Type(),
			"action", "stop",
			"count", len(hashes),
			"hash", firstHash,
			"reason", reason,
			"status", status,
			"span_ms", elapsedMs,
			"error", err.Error(),
		)
		return err
	}
	l.logger.InfoContext(ctx, fmt.Sprintf("下载器[%s]已暂停 %d 个种子任务", l.inner.Name(), len(hashes)),
		"downloader", l.inner.Name(),
		"type", l.inner.Type(),
		"action", "stop",
		"count", len(hashes),
		"hash", firstHash,
		"span_ms", elapsedMs,
	)
	return nil
}

func (l *loggedDownloader) RemoveTorrents(ctx context.Context, hashes []string, deleteFiles bool) (*DeleteResult, error) {
	startAt := time.Now()
	res, err := l.inner.RemoveTorrents(ctx, hashes, deleteFiles)
	elapsedMs := time.Since(startAt).Milliseconds()
	firstHash := firstHashSample(hashes)
	if err != nil {
		reason, status := classifyDriverError(err)
		l.logger.WarnContext(ctx, fmt.Sprintf("下载器[%s]删除种子失败：%s", l.inner.Name(), reason),
			"downloader", l.inner.Name(),
			"type", l.inner.Type(),
			"action", "delete",
			"count", len(hashes),
			"hash", firstHash,
			"delete_files", deleteFiles,
			"reason", reason,
			"status", status,
			"span_ms", elapsedMs,
			"error", err.Error(),
		)
		return nil, err
	}
	deleted := len(hashes)
	removedDirs := 0
	if res != nil {
		if res.DeletedCount > 0 {
			deleted = res.DeletedCount
		}
		removedDirs = res.RemovedDirs
	}
	l.logger.InfoContext(ctx, fmt.Sprintf("下载器[%s]已删除 %d 个种子（删文件=%v）", l.inner.Name(), deleted, deleteFiles),
		"downloader", l.inner.Name(),
		"type", l.inner.Type(),
		"action", "delete",
		"count", deleted,
		"hash", firstHash,
		"delete_files", deleteFiles,
		"removed_dirs", removedDirs,
		"span_ms", elapsedMs,
	)
	return res, nil
}

func (l *loggedDownloader) SetTorrentTags(ctx context.Context, hashes []string, tags []string, appendMode bool) error {
	return l.inner.SetTorrentTags(ctx, hashes, tags, appendMode)
}

func (l *loggedDownloader) SetTorrentCategory(ctx context.Context, hashes []string, category string) error {
	return l.inner.SetTorrentCategory(ctx, hashes, category)
}

func (l *loggedDownloader) SetSpeedLimit(ctx context.Context, limit SpeedLimit) error {
	startAt := time.Now()
	err := l.inner.SetSpeedLimit(ctx, limit)
	if err != nil {
		reason, status := classifyDriverError(err)
		l.logger.WarnContext(ctx, fmt.Sprintf("下载器[%s]调整限速失败：%s", l.inner.Name(), reason),
			"downloader", l.inner.Name(), "type", l.inner.Type(), "reason", reason, "status", status,
			"span_ms", time.Since(startAt).Milliseconds(), "error", err.Error())
		return err
	}
	l.logger.InfoContext(ctx, fmt.Sprintf("下载器[%s]已更新全局限速配置", l.inner.Name()),
		"downloader", l.inner.Name(), "type", l.inner.Type(), "action", "speed_limit",
		"span_ms", time.Since(startAt).Milliseconds())
	return nil
}

func (l *loggedDownloader) GetTransferStats(ctx context.Context) (*TransferStats, error) {
	return l.inner.GetTransferStats(ctx)
}

func (l *loggedDownloader) GetTorrentFiles(ctx context.Context, hash string) ([]TorrentFile, error) {
	return l.inner.GetTorrentFiles(ctx, hash)
}

func (l *loggedDownloader) SetWantedFiles(ctx context.Context, hash string, wantedIDs []int, unwantedIDs []int) error {
	return l.inner.SetWantedFiles(ctx, hash, wantedIDs, unwantedIDs)
}

func (l *loggedDownloader) Reannounce(ctx context.Context, hashes []string) error {
	return l.inner.Reannounce(ctx, hashes)
}

func firstHashSample(hashes []string) string {
	for _, h := range hashes {
		if s := NormalizeHash(h); s != "" {
			return s
		}
	}
	return ""
}

func classifyDriverError(err error) (string, int) {
	if err == nil {
		return "", 0
	}
	var de *DriverError
	if errors.As(err, &de) {
		low := strings.ToLower(de.Message)
		switch {
		case de.StatusCode == http.StatusUnauthorized || de.StatusCode == http.StatusForbidden || strings.Contains(low, "登录失败") || strings.Contains(low, "认证失败"):
			return "auth_failed", de.StatusCode
		case strings.Contains(low, "连接失败") || strings.Contains(low, "timeout"):
			return "connect_failed", de.StatusCode
		default:
			return "driver_error", de.StatusCode
		}
	}
	low := strings.ToLower(err.Error())
	if strings.Contains(low, "timeout") || strings.Contains(low, "deadline") {
		return "timeout", 0
	}
	if strings.Contains(low, "connection refused") || strings.Contains(low, "connect") {
		return "connect_failed", 0
	}
	return "request_error", 0
}
