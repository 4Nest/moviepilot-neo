// Package cloud115 实现 MoviePilot-Neo-Go 原生 115 双通道网关（OpenAPI PKCE + 多端 Cookie）、
// 三级 QoS 抢占队列、CloudGuard 风控护盾、三层目录树增量同步、工业级秒传/纯 Go OSS 分片续传、
// /BT 离线任务与分享树转存引擎。
// 本包位于 L2，严禁导入其他 L2 兄弟包，仅对外实现 L0 internal/domain 窄接口。
package cloud115

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

const (
	DefaultOpenAPIBaseURL  = "https://proapi.115.com"
	DefaultPassportBaseURL = "https://passportapi.115.com"
	DefaultQRCodeBaseURL   = "https://qrcodeapi.115.com"
	DefaultWebAPIBaseURL   = "https://webapi.115.com"
	DefaultOfflineBaseURL  = "https://115.com"
	DefaultOAuthServerURL  = "https://movie-pilot.org"
	DefaultOpenAPIAppID    = "100197847"

	DefaultOpenAPIUA        = "W115Storage/2.0"
	DefaultAPIQPS           = 2.5
	DefaultDownURLQPS       = 1.0
	DefaultGuardCooldown    = 30 * time.Minute
	DefaultShortBackoffWait = 35 * time.Second
	DefaultLinkRefreshAhead = 120 * time.Second
	DefaultLinkFallbackTTL  = 10 * time.Minute
	DefaultUsageCacheTTL    = 300 * time.Second
	DefaultUploadCacheTTL   = 7 * 24 * time.Hour
	DefaultHashCacheMax     = 256
	PreIDBytes              = 128 * 1024 * 1024
)

var (
	ErrNotAuthenticated   = errors.New("cloud115: 未登录或缺少有效凭证")
	ErrCloudGuardFrozen   = errors.New("cloud115: CloudGuard 风控冷却中，P1/P2 请求已冻结")
	ErrCloudGuardTripped  = errors.New("cloud115: CloudGuard 风控冷却中且无可用直链缓存")
	ErrInvalidPath        = errors.New("cloud115: 非法云端路径或禁止操作根目录")
	ErrNotFound           = errors.New("cloud115: 远端文件或目录不存在")
	ErrStorageQuery       = errors.New("cloud115: 无法确认远端文件状态")
	ErrDuplicateCleanup   = errors.New("cloud115: 秒传已完成但冗余副本清理结果不确定，禁止自动重传")
	ErrOfflineDuplicated  = errors.New("cloud115: 离线任务已存在或已完成转存")
	ErrInvalidShareLink   = errors.New("cloud115: 无法解析 115 分享链接")
	ErrChannelUnavailable = errors.New("cloud115: 当前无可用认证通道")
)

// ChannelPriority 控制直链解析在 OpenAPI 与 Cookie 通道之间的优先级策略。
type ChannelPriority string

const (
	PriorityCookieFirst  ChannelPriority = "cookie_first"
	PriorityOpenAPIFirst ChannelPriority = "openapi_first"
	PriorityCookieOnly   ChannelPriority = "cookie_only"
	PriorityOpenAPIOnly  ChannelPriority = "openapi_only"
)

// CookieChannelApp 表示多端扫码登录对应的客户端类型。
type CookieChannelApp string

const (
	AppWeb        CookieChannelApp = "web"
	AppAndroid    CookieChannelApp = "android"
	AppTV         CookieChannelApp = "tv"
	AppAlipayMini CookieChannelApp = "alipaymini"
)

// OpenAPICredential 保存 PKCE OAuth2 令牌（严禁日志明文打印）。
type OpenAPICredential struct {
	AppID        string `json:"app_id,omitempty"`
	AccessToken  string `json:"access_token,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
	ExpiresIn    int64  `json:"expires_in,omitempty"`
	RefreshTime  int64  `json:"refresh_time,omitempty"` // Unix 秒
}

// CookieCredential 表示一个 115 多端 Cookie 凭据槽位（严禁日志明文打印）。
type CookieCredential struct {
	ID         string           `json:"id"`
	App        CookieChannelApp `json:"app"` // web | android | tv | alipaymini
	Cookie     string           `json:"cookie"`
	UserAgent  string           `json:"user_agent,omitempty"`
	Disabled   bool             `json:"disabled,omitempty"`
	CooldownTo time.Time        `json:"cooldown_to,omitempty"`
}

// Config 定义 115 客户端全部运行期参数与可注入测试端点。
type Config struct {
	StorageSlug string `json:"storage_slug"`

	// BaseURLs 可在单元测试中替换为 httptest.Server URL
	OpenAPIBaseURL       string `json:"openapi_base_url,omitempty"`
	ChromeDownURLBaseURL string `json:"chrome_downurl_base_url,omitempty"`
	PassportBaseURL      string `json:"passport_base_url,omitempty"`
	QRCodeBaseURL        string `json:"qrcode_base_url,omitempty"`
	WebAPIBaseURL        string `json:"webapi_base_url,omitempty"`
	OfflineBaseURL  string `json:"offline_base_url,omitempty"`
	OAuthServerURL  string `json:"oauth_server_url,omitempty"`

	// 认证通道
	OpenAPI         OpenAPICredential  `json:"openapi"`
	Cookies         []CookieCredential `json:"cookies,omitempty"`
	ChannelPriority ChannelPriority    `json:"channel_priority,omitempty"`

	// 限流与风控
	APIQPS           float64       `json:"api_qps,omitempty"`
	DownURLQPS       float64       `json:"downurl_qps,omitempty"`
	GuardCooldown    time.Duration `json:"guard_cooldown,omitempty"`
	LinkRefreshAhead time.Duration `json:"link_refresh_ahead,omitempty"`
	RequestTimeout   time.Duration `json:"request_timeout,omitempty"`
	UploadTimeout    time.Duration `json:"upload_timeout,omitempty"`

	// 秒传确认退避序列（默认 0.25s, 0.5s, 1.0s；测试可缩短）
	RapidConfirmDelays []time.Duration `json:"-"`

	// 可选回调与依赖注入（全走 L0 窄接口）
	OnOpenAPITokenUpdate func(cred OpenAPICredential)
	OnCookieUpdate       func(app CookieChannelApp, cookie string)
	EventPublisher       domain.EventPublisher
	Notifier             domain.NotificationSender
	TreeStore            CloudTreeStore
	OfflineStore         OfflineTaskStore
	UploadCache          UploadCacheStore
	Logger               *slog.Logger `json:"-"`
}

func (c *Config) applyDefaults() {
	if c.StorageSlug == "" {
		c.StorageSlug = "u115"
	}
	if c.OpenAPIBaseURL == "" {
		c.OpenAPIBaseURL = DefaultOpenAPIBaseURL
	}
	if c.ChromeDownURLBaseURL == "" {
		c.ChromeDownURLBaseURL = c.OpenAPIBaseURL
	}
	if c.PassportBaseURL == "" {
		c.PassportBaseURL = DefaultPassportBaseURL
	}
	if c.QRCodeBaseURL == "" {
		c.QRCodeBaseURL = DefaultQRCodeBaseURL
	}
	if c.WebAPIBaseURL == "" {
		c.WebAPIBaseURL = DefaultWebAPIBaseURL
	}
	if c.OfflineBaseURL == "" {
		c.OfflineBaseURL = DefaultOfflineBaseURL
	}
	if strings.TrimSpace(c.OAuthServerURL) == "" {
		c.OAuthServerURL = DefaultOAuthServerURL
	}
	if strings.TrimSpace(c.OpenAPI.AppID) == "" {
		c.OpenAPI.AppID = DefaultOpenAPIAppID
	}
	if c.ChannelPriority == "" {
		c.ChannelPriority = PriorityCookieFirst
	}
	if c.APIQPS <= 0 {
		c.APIQPS = DefaultAPIQPS
	}
	if c.DownURLQPS <= 0 {
		c.DownURLQPS = DefaultDownURLQPS
	}
	if c.GuardCooldown <= 0 {
		c.GuardCooldown = DefaultGuardCooldown
	}
	if c.LinkRefreshAhead <= 0 {
		c.LinkRefreshAhead = DefaultLinkRefreshAhead
	}
	if c.RequestTimeout <= 0 {
		c.RequestTimeout = 20 * time.Second
	}
	if c.UploadTimeout <= 0 {
		c.UploadTimeout = 10 * time.Minute
	}
	if len(c.RapidConfirmDelays) == 0 {
		c.RapidConfirmDelays = []time.Duration{
			250 * time.Millisecond,
			500 * time.Millisecond,
			1000 * time.Millisecond,
		}
	}
}

// FileItem 表示 115 云端文件或目录条目。
type FileItem struct {
	Storage      string `json:"storage"`
	FileID       string `json:"file_id"`
	ParentCID    string `json:"parent_cid,omitempty"`
	PickCode     string `json:"pick_code,omitempty"`
	Name         string `json:"name"`
	Path         string `json:"path"`
	Size         int64  `json:"size"`
	SHA1         string `json:"sha1,omitempty"`
	IsDir        bool   `json:"is_dir"`
	Extension    string `json:"extension,omitempty"`
	ModifyTime   int64  `json:"modify_time,omitempty"`
	ShareCode    string `json:"share_code,omitempty"`
	ReceiveCode  string `json:"receive_code,omitempty"`
}

// ChannelGuardStatus 描述单个 115 通道的实时阶梯冷却状态（供 API 与前端展示）。
type ChannelGuardStatus struct {
	Channel     string     `json:"channel"`
	Cooling     bool       `json:"cooling"`
	Tier        int        `json:"tier"`
	CooldownEnd *time.Time `json:"cooldown_end,omitempty"`
	Reason      string     `json:"reason,omitempty"`
}

// PersistedChannelGuard 是单通道冷却态的持久化记录（严禁包含任何凭据）。
type PersistedChannelGuard struct {
	Until      time.Time `json:"until,omitempty"`
	Tier       int       `json:"tier,omitempty"`
	LastTripAt time.Time `json:"last_trip_at,omitempty"`
	Reason     string    `json:"reason,omitempty"`
}

// PersistedGuardSnapshot 是 CloudGuard 全局与分通道冷却状态的轻量持久化快照。
type PersistedGuardSnapshot struct {
	GlobalUntil  time.Time                        `json:"global_until,omitempty"`
	GlobalReason string                           `json:"global_reason,omitempty"`
	Channels     map[string]PersistedChannelGuard `json:"channels,omitempty"`
	UpdatedAt    time.Time                        `json:"updated_at,omitempty"`
}

// StorageUsage 表示 115 空间容量（字节）。
type StorageUsage struct {
	Total     int64 `json:"total"`
	Available int64 `json:"available"`
	Used      int64 `json:"used"`
}

// AccountInfo 表示 115 账号身份、VIP 等级与空间容量摘要。
type AccountInfo struct {
	UserID       string `json:"user_id,omitempty"`
	UserName     string `json:"user_name,omitempty"`
	Avatar       string `json:"avatar,omitempty"`
	VIPLevel     string `json:"vip_level,omitempty"`
	VIPExpire    int64  `json:"vip_expire,omitempty"`
	Total        int64  `json:"total"`
	Available    int64  `json:"available"`
	Used         int64  `json:"used"`
	TotalFormat  string `json:"total_format,omitempty"`
	UsedFormat   string `json:"used_format,omitempty"`
	RemainFormat string `json:"remain_format,omitempty"`
}

// CloudTreeNode 对应数据库 cloud_file_cache 节点模型。
type CloudTreeNode struct {
	StorageSlug  string    `json:"storage_slug"`
	RemoteFileID string    `json:"remote_file_id"`
	ParentCID    string    `json:"parent_cid"`
	PickCode     string    `json:"pick_code,omitempty"`
	CloudPath    string    `json:"cloud_path"`
	SHA1         string    `json:"sha1,omitempty"`
	FileSize     int64     `json:"file_size"`
	IsDir        bool      `json:"is_dir"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// CloudTreeStore 窄存储接口：由 L4 装配 internal/db 实现或默认走内存实现。
type CloudTreeStore interface {
	UpsertNode(ctx context.Context, node CloudTreeNode) error
	DeleteNode(ctx context.Context, storageSlug, remoteFileID string) error
	GetByFileID(ctx context.Context, storageSlug, remoteFileID string) (*CloudTreeNode, error)
	GetByPath(ctx context.Context, storageSlug, cloudPath string) (*CloudTreeNode, error)
	ListChildren(ctx context.Context, storageSlug, parentCID string) ([]CloudTreeNode, error)
	GetCursor(ctx context.Context, storageSlug string) (int64, error)
	SetCursor(ctx context.Context, storageSlug string, cursor int64) error
}

// OfflineTaskRecord 对应数据库 offline_task_track 表。
type OfflineTaskRecord struct {
	StorageSlug   string    `json:"storage_slug"`
	InfoHash      string    `json:"info_hash"`
	Name          string    `json:"name"`
	WPPathID      string    `json:"wp_path_id,omitempty"`
	TargetCID     string    `json:"target_cid,omitempty"`
	Status        int       `json:"status"` // 0=排队/下载中, 1=失败, 2=完成
	Percent       float64   `json:"percent"`
	TransferState string    `json:"transfer_state"` // pending | transferred | failed | manual
	Retries       int       `json:"retries"`
	LastError     string    `json:"last_error,omitempty"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// OfflineTaskStore 窄存储接口：防重跟踪离线任务。
type OfflineTaskStore interface {
	GetByInfoHash(ctx context.Context, storageSlug, infoHash string) (*OfflineTaskRecord, error)
	UpsertTask(ctx context.Context, rec OfflineTaskRecord) error
	ListTasks(ctx context.Context, storageSlug string) ([]OfflineTaskRecord, error)
}

// UploadCacheStore 窄缓存接口：保存 7 天强身份哈希缓存与 OSS 分片续传断点。
type UploadCacheStore interface {
	Get(key string) ([]byte, bool)
	Set(key string, val []byte, ttl time.Duration) error
	Delete(key string) error
	SnapshotKeys(prefix string) map[string][]byte
}

// MemoryUploadCache 是线程安全的内存 UploadCacheStore，支持 TTL 与快照持久化。
type MemoryUploadCache struct {
	mu      sync.RWMutex
	entries map[string]memCacheItem
}

type memCacheItem struct {
	data      []byte
	expiresAt time.Time
}

func NewMemoryUploadCache() *MemoryUploadCache {
	return &MemoryUploadCache{entries: make(map[string]memCacheItem)}
}

func (m *MemoryUploadCache) Get(key string) ([]byte, bool) {
	m.mu.RLock()
	item, ok := m.entries[key]
	m.mu.RUnlock()
	if !ok {
		return nil, false
	}
	if !item.expiresAt.IsZero() && time.Now().After(item.expiresAt) {
		m.mu.Lock()
		delete(m.entries, key)
		m.mu.Unlock()
		return nil, false
	}
	cp := make([]byte, len(item.data))
	copy(cp, item.data)
	return cp, true
}

func (m *MemoryUploadCache) Set(key string, val []byte, ttl time.Duration) error {
	cp := make([]byte, len(val))
	copy(cp, val)
	var exp time.Time
	if ttl > 0 {
		exp = time.Now().Add(ttl)
	}
	m.mu.Lock()
	m.entries[key] = memCacheItem{data: cp, expiresAt: exp}
	m.mu.Unlock()
	return nil
}

func (m *MemoryUploadCache) Delete(key string) error {
	m.mu.Lock()
	delete(m.entries, key)
	m.mu.Unlock()
	return nil
}

func (m *MemoryUploadCache) SnapshotKeys(prefix string) map[string][]byte {
	now := time.Now()
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string][]byte)
	for k, v := range m.entries {
		if !strings.HasPrefix(k, prefix) {
			continue
		}
		if !v.expiresAt.IsZero() && now.After(v.expiresAt) {
			continue
		}
		cp := make([]byte, len(v.data))
		copy(cp, v.data)
		out[k] = cp
	}
	return out
}

// MemoryTreeStore 是线程安全的内存 CloudTreeStore 实现。
type MemoryTreeStore struct {
	mu      sync.RWMutex
	byID    map[string]CloudTreeNode
	cursors map[string]int64
}

func NewMemoryTreeStore() *MemoryTreeStore {
	return &MemoryTreeStore{
		byID:    make(map[string]CloudTreeNode),
		cursors: make(map[string]int64),
	}
}

func treeNodeKey(slug, id string) string { return slug + ":" + id }

func (s *MemoryTreeStore) UpsertNode(_ context.Context, node CloudTreeNode) error {
	if node.UpdatedAt.IsZero() {
		node.UpdatedAt = time.Now()
	}
	s.mu.Lock()
	s.byID[treeNodeKey(node.StorageSlug, node.RemoteFileID)] = node
	s.mu.Unlock()
	return nil
}

func (s *MemoryTreeStore) DeleteNode(_ context.Context, storageSlug, remoteFileID string) error {
	s.mu.Lock()
	delete(s.byID, treeNodeKey(storageSlug, remoteFileID))
	s.mu.Unlock()
	return nil
}

func (s *MemoryTreeStore) GetByFileID(_ context.Context, storageSlug, remoteFileID string) (*CloudTreeNode, error) {
	s.mu.RLock()
	n, ok := s.byID[treeNodeKey(storageSlug, remoteFileID)]
	s.mu.RUnlock()
	if !ok {
		return nil, nil
	}
	cp := n
	return &cp, nil
}

func (s *MemoryTreeStore) GetByPath(_ context.Context, storageSlug, cloudPath string) (*CloudTreeNode, error) {
	norm := normalizeCloudPath(cloudPath, false)
	normDir := normalizeCloudPath(cloudPath, true)
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, n := range s.byID {
		if n.StorageSlug != storageSlug {
			continue
		}
		if n.CloudPath == norm || n.CloudPath == normDir || strings.TrimSuffix(n.CloudPath, "/") == strings.TrimSuffix(norm, "/") {
			cp := n
			return &cp, nil
		}
	}
	return nil, nil
}

func (s *MemoryTreeStore) ListChildren(_ context.Context, storageSlug, parentCID string) ([]CloudTreeNode, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []CloudTreeNode
	for _, n := range s.byID {
		if n.StorageSlug == storageSlug && n.ParentCID == parentCID {
			out = append(out, n)
		}
	}
	return out, nil
}

func (s *MemoryTreeStore) GetCursor(_ context.Context, storageSlug string) (int64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cursors[storageSlug], nil
}

func (s *MemoryTreeStore) SetCursor(_ context.Context, storageSlug string, cursor int64) error {
	s.mu.Lock()
	s.cursors[storageSlug] = cursor
	s.mu.Unlock()
	return nil
}

// MemoryOfflineStore 是线程安全的内存 OfflineTaskStore 实现。
type MemoryOfflineStore struct {
	mu    sync.RWMutex
	tasks map[string]OfflineTaskRecord
}

func NewMemoryOfflineStore() *MemoryOfflineStore {
	return &MemoryOfflineStore{tasks: make(map[string]OfflineTaskRecord)}
}

func offlineKey(slug, hash string) string { return slug + ":" + strings.ToLower(hash) }

func (s *MemoryOfflineStore) GetByInfoHash(_ context.Context, storageSlug, infoHash string) (*OfflineTaskRecord, error) {
	s.mu.RLock()
	rec, ok := s.tasks[offlineKey(storageSlug, infoHash)]
	s.mu.RUnlock()
	if !ok {
		return nil, nil
	}
	cp := rec
	return &cp, nil
}

func (s *MemoryOfflineStore) UpsertTask(_ context.Context, rec OfflineTaskRecord) error {
	rec.InfoHash = strings.ToLower(strings.TrimSpace(rec.InfoHash))
	if rec.UpdatedAt.IsZero() {
		rec.UpdatedAt = time.Now()
	}
	s.mu.Lock()
	s.tasks[offlineKey(rec.StorageSlug, rec.InfoHash)] = rec
	s.mu.Unlock()
	return nil
}

func (s *MemoryOfflineStore) ListTasks(_ context.Context, storageSlug string) ([]OfflineTaskRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []OfflineTaskRecord
	for _, r := range s.tasks {
		if storageSlug == "" || r.StorageSlug == storageSlug {
			out = append(out, r)
		}
	}
	return out, nil
}

var sensitiveParamRe = regexp.MustCompile(`(?i)([?&](?:k|sign|t|key|token|seid|uid|cid|access_token|refresh_token|security-token|x-oss-signature|x-oss-security-token)=)([^&\s]+)`)

// RedactURL 对 115 直链及接口 URL 中的敏感查询参数做强脱敏，严禁明文签名落盘。
func RedactURL(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err == nil && u.RawQuery != "" {
		q := u.Query()
		for k := range q {
			lk := strings.ToLower(k)
			if lk == "k" || lk == "sign" || lk == "key" || lk == "token" ||
				lk == "seid" || lk == "uid" || lk == "cid" ||
				lk == "access_token" || lk == "refresh_token" ||
				strings.Contains(lk, "signature") || strings.Contains(lk, "security-token") {
				q.Set(k, "***")
			}
		}
		u.RawQuery = q.Encode()
		return u.String()
	}
	return sensitiveParamRe.ReplaceAllString(raw, "${1}***")
}

// ExtractURLExpiry 从 115 CDN 直链的 t= / x-oss-expires= / Expires= 查询参数解析过期时间。
func ExtractURLExpiry(rawURL string, now time.Time, fallbackTTL time.Duration) time.Time {
	u, err := url.Parse(rawURL)
	if err == nil {
		q := u.Query()
		for _, key := range []string{"t", "x-oss-expires", "X-OSS-Expires", "Expires", "expires"} {
			val := strings.TrimSpace(q.Get(key))
			if val == "" {
				continue
			}
			var ts int64
			for i := 0; i < len(val); i++ {
				if val[i] < '0' || val[i] > '9' {
					ts = 0
					break
				}
				ts = ts*10 + int64(val[i]-'0')
			}
			// 合理的 Unix 秒时间戳范围（大于 2020-01-01）
			if ts > 1577836800 && ts < 4102444800 {
				return time.Unix(ts, 0)
			}
			// 若是相对秒数（如 3600）
			if ts > 60 && ts <= 86400*7 {
				return now.Add(time.Duration(ts) * time.Second)
			}
		}
	}
	if fallbackTTL <= 0 {
		fallbackTTL = DefaultLinkFallbackTTL
	}
	return now.Add(fallbackTTL)
}

func normalizeCloudPath(p string, isDir bool) string {
	s := strings.TrimSpace(strings.ReplaceAll(p, "\\", "/"))
	if s == "" || s == "/" {
		return "/"
	}
	for strings.Contains(s, "//") {
		s = strings.ReplaceAll(s, "//", "/")
	}
	if !strings.HasPrefix(s, "/") {
		s = "/" + s
	}
	s = strings.TrimSuffix(s, "/")
	if s == "" {
		return "/"
	}
	if isDir {
		return s + "/"
	}
	return s
}

func hasParentTraversal(raw string) bool {
	if raw == "" {
		return false
	}
	for _, seg := range strings.Split(strings.ReplaceAll(raw, "\\", "/"), "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func isSafeSingleName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	return !strings.ContainsAny(name, "/\\\x00")
}
