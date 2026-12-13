package cloud115

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// 编译期断言：Client 严格实现 L0 domain.CloudLinkResolver 窄接口。
var _ domain.CloudLinkResolver = (*Client)(nil)

// OAuthAuthSession 保存 115 OpenAPI OAuth2 官方网页授权会话状态。
type OAuthAuthSession struct {
	AuthURL string `json:"auth_url"`
	State   string `json:"state"`
}

// PKCEAuthSession 保存 PKCE 设备授权扫码的临时验证状态。
type PKCEAuthSession struct {
	CodeVerifier string `json:"-"` // 严禁序列化外发
	AppID        string `json:"app_id,omitempty"`
	UID          string `json:"uid"`
	Time         int64  `json:"time"`
	Sign         string `json:"sign"`
	QRCode       string `json:"qrcode"`
}

// CookieQRSession 保存多端（web/android/tv/alipaymini）Cookie 扫码会话。
type CookieQRSession struct {
	App    CookieChannelApp `json:"app"`
	UID    string           `json:"uid"`
	Time   int64            `json:"time"`
	Sign   string           `json:"sign"`
	QRCode string           `json:"qrcode"`
}

// QRPollResult 表示扫码轮询状态（0=等待, 1=已扫待确认, 2=成功, -1=过期/失败）。
type QRPollResult struct {
	Status        int    `json:"status"`
	Tip           string `json:"tip"`
	Authenticated bool   `json:"authenticated,omitempty"`
	App           string `json:"app,omitempty"`
}

type cachedDirectLink struct {
	link      domain.CloudDirectLink
	refreshAt time.Time
}

// Client 是 MoviePilot-Neo-Go 原生 115 引擎主客户端，统一封装双通道认证、
// 三级 QoS 抢占、CloudGuard 护盾、秒传/分片续传、目录树同步与离线分享能力。
type Client struct {
	cfg        Config
	httpClient *http.Client
	uploadHTTP *http.Client
	qos        *QoSScheduler
	logger     *slog.Logger

	credMu      sync.RWMutex
	openAPI     OpenAPICredential
	cookies     []CookieCredential
	cookieRR    atomic.Uint64
	oauthState  string
	pkceSession *PKCEAuthSession
	pkceQRs     map[string]*PKCEAuthSession
	cookieQRs   map[string]*CookieQRSession

	linkMu    sync.RWMutex
	linkCache map[string]cachedDirectLink
	linkSF    singleflight.Group
	readSF    singleflight.Group

	policyMu sync.RWMutex

	refreshSF         singleflight.Group
	refreshDeadToken  string
	refreshDeadErr    string
	refreshCooldownTo time.Time

	usageMu       sync.RWMutex
	usageCache    *StorageUsage
	accountCache  *AccountInfo
	usageCachedTo time.Time

	uploadCacheLock sync.Mutex
	uploadCache     UploadCacheStore
	treeStore       CloudTreeStore
	offlineStore    OfflineTaskStore
}

// NewClient 初始化 115 双通道客户端。
func NewClient(cfg Config) *Client {
	cfg.applyDefaults()
	transport := NewHTTP2Transport()

	if cfg.UploadCache == nil {
		cfg.UploadCache = NewMemoryUploadCache()
	}
	if cfg.TreeStore == nil {
		cfg.TreeStore = NewMemoryTreeStore()
	}
	if cfg.OfflineStore == nil {
		cfg.OfflineStore = NewMemoryOfflineStore()
	}

	cookiesCopy := make([]CookieCredential, len(cfg.Cookies))
	copy(cookiesCopy, cfg.Cookies)
	for i := range cookiesCopy {
		if cookiesCopy[i].ID == "" {
			cookiesCopy[i].ID = fmt.Sprintf("ck-%d", i+1)
		}
		if cookiesCopy[i].App == "" {
			cookiesCopy[i].App = AppWeb
		}
	}

	qos := NewQoSScheduler(cfg.StorageSlug, cfg.APIQPS, cfg.DownURLQPS, cfg.GuardCooldown, cfg.EventPublisher, cfg.Notifier)
	qos.SetLogger(cfg.Logger)
	return &Client{
		cfg: cfg,
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   cfg.RequestTimeout,
		},
		uploadHTTP: &http.Client{
			Transport: transport,
			Timeout:   cfg.UploadTimeout,
		},
		qos:          qos,
		logger:       cfg.Logger,
		openAPI:      cfg.OpenAPI,
		cookies:      cookiesCopy,
		pkceQRs:      make(map[string]*PKCEAuthSession),
		cookieQRs:    make(map[string]*CookieQRSession),
		linkCache:    make(map[string]cachedDirectLink),
		uploadCache:  cfg.UploadCache,
		treeStore:    cfg.TreeStore,
		offlineStore: cfg.OfflineStore,
	}
}

// SetLogger 注入 115 云盘板块结构化日志记录器（由 L4 装配 ScopeCloud115）。
func (c *Client) SetLogger(l *slog.Logger) {
	if c == nil {
		return
	}
	c.credMu.Lock()
	c.logger = l
	c.credMu.Unlock()
	if c.qos != nil {
		c.qos.SetLogger(l)
	}
}

// Logger 返回当前客户端绑定的结构化日志记录器。
func (c *Client) Logger() *slog.Logger {
	if c == nil {
		return nil
	}
	c.credMu.RLock()
	l := c.logger
	c.credMu.RUnlock()
	return l
}

// Close 释放调度器与 HTTP 连接池。
func (c *Client) Close() {
	c.qos.Close()
	c.httpClient.CloseIdleConnections()
	c.uploadHTTP.CloseIdleConnections()
}

// QoS 返回底层三级 QoS 调度器与 CloudGuard 护盾实例，供健康看板与测试观测。
func (c *Client) QoS() *QoSScheduler { return c.qos }

// TreeStore 返回目录树存储接口。
func (c *Client) TreeStore() CloudTreeStore { return c.treeStore }

// OfflineStore 返回离线任务防重存储接口。
func (c *Client) OfflineStore() OfflineTaskStore { return c.offlineStore }

// GuardState 实现 domain.CloudLinkResolver.GuardState。
func (c *Client) GuardState(_ context.Context, _ string) domain.CloudGuardState {
	return c.qos.GuardState()
}

// UpdateRuntimePolicy 热更新 115 直链通道优先级、目录/直链 QPS 令牌速率与风控最大冷却封顶时长。
func (c *Client) UpdateRuntimePolicy(priority ChannelPriority, apiQPS, downURLQPS float64, maxCooldown time.Duration) {
	if c == nil {
		return
	}
	c.policyMu.Lock()
	switch priority {
	case PriorityCookieFirst, PriorityOpenAPIFirst, PriorityCookieOnly, PriorityOpenAPIOnly:
		c.cfg.ChannelPriority = priority
	}
	if apiQPS > 0 {
		c.cfg.APIQPS = apiQPS
	}
	if downURLQPS > 0 {
		c.cfg.DownURLQPS = downURLQPS
	}
	if maxCooldown > 0 {
		c.cfg.GuardCooldown = maxCooldown
	}
	c.policyMu.Unlock()
	if c.qos != nil {
		c.qos.UpdatePolicy(apiQPS, downURLQPS, maxCooldown)
	}
}

// RuntimePolicy 返回当前生效的通道优先级、QPS 限流与风控最大冷却时长。
func (c *Client) RuntimePolicy() (priority ChannelPriority, apiQPS, downURLQPS float64, maxCooldown time.Duration) {
	if c == nil {
		return PriorityCookieFirst, DefaultAPIQPS, DefaultDownURLQPS, DefaultGuardCooldown
	}
	c.policyMu.RLock()
	priority = c.cfg.ChannelPriority
	c.policyMu.RUnlock()
	if c.qos != nil {
		apiQPS, downURLQPS, maxCooldown = c.qos.CurrentPolicy()
	} else {
		c.policyMu.RLock()
		apiQPS, downURLQPS, maxCooldown = c.cfg.APIQPS, c.cfg.DownURLQPS, c.cfg.GuardCooldown
		c.policyMu.RUnlock()
	}
	return priority, apiQPS, downURLQPS, maxCooldown
}

func (c *Client) channelPriority() ChannelPriority {
	c.policyMu.RLock()
	p := c.cfg.ChannelPriority
	c.policyMu.RUnlock()
	return p
}

func (c *Client) maxGuardCooldown() time.Duration {
	c.policyMu.RLock()
	cd := c.cfg.GuardCooldown
	c.policyMu.RUnlock()
	if cd <= 0 {
		return DefaultGuardCooldown
	}
	return cd
}

// HasHealthyCookieChannel 返回当前是否至少存在一个未进入冷却的 Cookie 通道。
func (c *Client) HasHealthyCookieChannel() bool {
	return c.hasAnyHealthyCookie()
}

// UpdateCookies 热更新多端 Cookie 池（免重启切换）。
func (c *Client) UpdateCookies(cookies []CookieCredential) {
	cp := make([]CookieCredential, len(cookies))
	copy(cp, cookies)
	for i := range cp {
		if cp[i].ID == "" {
			cp[i].ID = fmt.Sprintf("ck-%d", i+1)
		}
		if cp[i].App == "" {
			cp[i].App = AppWeb
		}
	}
	c.credMu.Lock()
	c.cookies = cp
	c.credMu.Unlock()
}

// invalidateAccountCache 在凭证热更新或重新授权后立即失效旧的账号与空间缓存。
func (c *Client) invalidateAccountCache() {
	c.usageMu.Lock()
	c.usageCache = nil
	c.accountCache = nil
	c.usageCachedTo = time.Time{}
	c.usageMu.Unlock()
}

// UpdateOpenAPI 热更新 OpenAPI 凭证（保留默认或已有 AppID，免重启切换）。
func (c *Client) UpdateOpenAPI(cred OpenAPICredential) {
	c.credMu.Lock()
	if strings.TrimSpace(cred.AppID) == "" {
		cred.AppID = strings.TrimSpace(c.openAPI.AppID)
	}
	if cred.AppID == "" {
		cred.AppID = DefaultOpenAPIAppID
	}
	c.openAPI = cred
	c.resetRefreshStateLocked(cred.RefreshToken)
	c.credMu.Unlock()
	c.invalidateAccountCache()
}

func (c *Client) resetRefreshStateLocked(nextRefresh string) {
	rt := strings.TrimSpace(nextRefresh)
	if rt != "" && rt != c.refreshDeadToken {
		c.refreshDeadToken = ""
		c.refreshDeadErr = ""
	}
	c.refreshCooldownTo = time.Time{}
}

// SyncCredentials 原子热同步多端 Cookie 池与 OpenAPI 凭证（用于启动加载与保存存储热重载）。
func (c *Client) SyncCredentials(cookies []CookieCredential, openAPI *OpenAPICredential) {
	cp := make([]CookieCredential, len(cookies))
	copy(cp, cookies)
	for i := range cp {
		if cp[i].ID == "" {
			cp[i].ID = fmt.Sprintf("ck-%d", i+1)
		}
		if cp[i].App == "" {
			cp[i].App = AppWeb
		}
	}
	c.credMu.Lock()
	c.cookies = cp
	if openAPI != nil {
		next := *openAPI
		if strings.TrimSpace(next.AppID) == "" {
			next.AppID = strings.TrimSpace(c.openAPI.AppID)
		}
		if next.AppID == "" {
			next.AppID = DefaultOpenAPIAppID
		}
		c.openAPI = next
		c.resetRefreshStateLocked(next.RefreshToken)
	}
	c.credMu.Unlock()
	c.invalidateAccountCache()
}

// ActiveChannelLabel 返回当前优先可用通道名称（cookie / openapi / none）。
func (c *Client) ActiveChannelLabel() string {
	hasCK := c.HasCookieChannel()
	hasOA := c.HasOpenAPIChannel()
	switch c.cfg.ChannelPriority {
	case PriorityOpenAPIFirst:
		if hasOA {
			return "openapi"
		}
		if hasCK {
			return "cookie"
		}
	case PriorityOpenAPIOnly:
		if hasOA {
			return "openapi"
		}
	case PriorityCookieOnly:
		if hasCK {
			return "cookie"
		}
	default:
		if hasCK {
			return "cookie"
		}
		if hasOA {
			return "openapi"
		}
	}
	return "none"
}

// HasCookieChannel 返回当前是否存在可用 Cookie 通道（用于 LifeEvent 同步策略自适应）。
func (c *Client) HasCookieChannel() bool {
	c.credMu.RLock()
	defer c.credMu.RUnlock()
	for _, ck := range c.cookies {
		if !ck.Disabled && strings.TrimSpace(ck.Cookie) != "" {
			return true
		}
	}
	return false
}

// HasOpenAPIChannel 返回当前是否配置了 OpenAPI 凭据。
func (c *Client) HasOpenAPIChannel() bool {
	c.credMu.RLock()
	defer c.credMu.RUnlock()
	return strings.TrimSpace(c.openAPI.AccessToken) != "" || strings.TrimSpace(c.openAPI.RefreshToken) != ""
}

// ============================
// 115 OpenAPI OAuth2 官方网页授权（对齐 MoviePilot 官方授权服务）
// ============================

// GenerateOAuthURL 从官方授权服务获取 115 OpenAPI OAuth2 授权跳转地址与状态码。
func (c *Client) GenerateOAuthURL(ctx context.Context) (*OAuthAuthSession, error) {
	base := strings.TrimRight(strings.TrimSpace(c.cfg.OAuthServerURL), "/")
	if base == "" {
		base = DefaultOAuthServerURL
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/u115/auth_url", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", DefaultOpenAPIUA)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("连接 115 Open 授权服务失败: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("115 Open 授权服务返回异常状态 (%d)", resp.StatusCode)
	}

	var parsed struct {
		Success bool            `json:"success"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("解析 115 Open 授权响应失败: %w", err)
	}
	var data struct {
		AuthURL string `json:"auth_url"`
		State   string `json:"state"`
	}
	if err := unmarshalObjectOrEmpty(parsed.Data, &data); err != nil {
		return nil, fmt.Errorf("解析 115 Open 授权数据失败: %w", err)
	}
	authURL := strings.TrimSpace(data.AuthURL)
	state := strings.TrimSpace(data.State)
	if !parsed.Success || authURL == "" || state == "" {
		return nil, fmt.Errorf("获取 115 Open 授权地址失败: %s", firstNonEmptyTip(parsed.Message, "授权服务未返回有效 auth_url"))
	}

	c.credMu.Lock()
	c.oauthState = state
	c.credMu.Unlock()
	return &OAuthAuthSession{
		AuthURL: authURL,
		State:   state,
	}, nil
}

// PollOAuthStatus 轮询 115 OpenAPI OAuth2 授权结果，授权完成后自动持久化并热生效。
func (c *Client) PollOAuthStatus(ctx context.Context, state string) (*QRPollResult, error) {
	state = strings.TrimSpace(state)
	if state == "" {
		c.credMu.RLock()
		state = c.oauthState
		c.credMu.RUnlock()
	}
	if state == "" {
		return nil, errors.New("请先获取 115 Open 授权链接")
	}

	base := strings.TrimRight(strings.TrimSpace(c.cfg.OAuthServerURL), "/")
	if base == "" {
		base = DefaultOAuthServerURL
	}
	u := fmt.Sprintf("%s/u115/token?state=%s", base, url.QueryEscape(state))
	pollCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(pollCtx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", DefaultOpenAPIUA)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if isPollWaitTimeout(ctx, err) {
			return &QRPollResult{Status: 0, Tip: "等待在 115 授权页完成登录确认", App: "oauth"}, nil
		}
		return nil, fmt.Errorf("查询 115 Open 授权状态失败: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("115 Open 授权查询返回异常状态 (%d)", resp.StatusCode)
	}

	var parsed struct {
		Success bool            `json:"success"`
		Status  string          `json:"status"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("解析 115 Open 授权状态失败: %w", err)
	}

	status := strings.ToLower(strings.TrimSpace(parsed.Status))
	switch status {
	case "completed", "success":
		var tok struct {
			AccessToken  string    `json:"access_token"`
			RefreshToken string    `json:"refresh_token"`
			ExpiresIn    flexInt64 `json:"expires_in"`
		}
		if err := unmarshalObjectOrEmpty(parsed.Data, &tok); err != nil {
			return nil, fmt.Errorf("解析 115 Open 授权令牌失败: %w", err)
		}
		if strings.TrimSpace(tok.AccessToken) == "" {
			return nil, fmt.Errorf("115 Open 授权未返回有效访问令牌: %s", firstNonEmptyTip(parsed.Message, "access_token 为空"))
		}
		c.credMu.Lock()
		if strings.TrimSpace(c.openAPI.AppID) == "" {
			c.openAPI.AppID = DefaultOpenAPIAppID
		}
		c.openAPI.AccessToken = strings.TrimSpace(tok.AccessToken)
		c.openAPI.RefreshToken = strings.TrimSpace(tok.RefreshToken)
		if tok.ExpiresIn > 0 {
			c.openAPI.ExpiresIn = int64(tok.ExpiresIn)
		} else {
			c.openAPI.ExpiresIn = 7200
		}
		c.openAPI.RefreshTime = time.Now().Unix()
		if c.oauthState == state {
			c.oauthState = ""
		}
		updated := c.openAPI
		onUpdate := c.cfg.OnOpenAPITokenUpdate
		c.credMu.Unlock()
		c.invalidateAccountCache()
		if onUpdate != nil {
			onUpdate(updated)
		}
		return &QRPollResult{
			Status:        2,
			Tip:           "115 Open 授权成功，令牌已自动保存并热生效",
			Authenticated: true,
			App:           "oauth",
		}, nil
	case "expired":
		c.credMu.Lock()
		if c.oauthState == state {
			c.oauthState = ""
		}
		c.credMu.Unlock()
		return &QRPollResult{
			Status: -1,
			Tip:    firstNonEmptyTip(parsed.Message, "授权会话已过期，请重新点击前往授权"),
			App:    "oauth",
		}, nil
	case "failed", "error", "cancelled", "canceled":
		c.credMu.Lock()
		if c.oauthState == state {
			c.oauthState = ""
		}
		c.credMu.Unlock()
		return &QRPollResult{
			Status: -1,
			Tip:    firstNonEmptyTip(parsed.Message, "115 Open 授权未通过或已取消，请重新发起"),
			App:    "oauth",
		}, nil
	default:
		// 兼容部分实现直接 success=true 且 data 含 access_token 而未设 status 字段的情况
		if parsed.Success {
			var tok struct {
				AccessToken  string    `json:"access_token"`
				RefreshToken string    `json:"refresh_token"`
				ExpiresIn    flexInt64 `json:"expires_in"`
			}
			if unmarshalObjectOrEmpty(parsed.Data, &tok) == nil && strings.TrimSpace(tok.AccessToken) != "" {
				c.credMu.Lock()
				if strings.TrimSpace(c.openAPI.AppID) == "" {
					c.openAPI.AppID = DefaultOpenAPIAppID
				}
				c.openAPI.AccessToken = strings.TrimSpace(tok.AccessToken)
				c.openAPI.RefreshToken = strings.TrimSpace(tok.RefreshToken)
				if tok.ExpiresIn > 0 {
					c.openAPI.ExpiresIn = int64(tok.ExpiresIn)
				} else {
					c.openAPI.ExpiresIn = 7200
				}
				c.openAPI.RefreshTime = time.Now().Unix()
				if c.oauthState == state {
					c.oauthState = ""
				}
				updated := c.openAPI
				onUpdate := c.cfg.OnOpenAPITokenUpdate
				c.credMu.Unlock()
				c.invalidateAccountCache()
				if onUpdate != nil {
					onUpdate(updated)
				}
				return &QRPollResult{
					Status:        2,
					Tip:           "115 Open 授权成功，令牌已自动保存并热生效",
					Authenticated: true,
					App:           "oauth",
				}, nil
			}
		}
		return &QRPollResult{
			Status: 0,
			Tip:    firstNonEmptyTip(parsed.Message, "请在弹出的 115 官方页面扫码或确认授权"),
			App:    "oauth",
		}, nil
	}
}

// ============================
// PKCE OAuth2 通道认证（支持自定义开放平台 AppID）
// ============================

// GeneratePKCEQRCode 按 PKCE S256 规范生成 115 OpenAPI 设备授权二维码。
func (c *Client) GeneratePKCEQRCode(ctx context.Context) (*PKCEAuthSession, error) {
	return c.GeneratePKCEQRCodeWithAppID(ctx, "")
}

// GeneratePKCEQRCodeWithAppID 使用指定或默认开放平台 AppID 生成 PKCE 设备授权二维码。
func (c *Client) GeneratePKCEQRCodeWithAppID(ctx context.Context, customAppID string) (*PKCEAuthSession, error) {
	rawBytes := make([]byte, 96)
	if _, err := rand.Read(rawBytes); err != nil {
		return nil, err
	}
	verifier := base64.RawURLEncoding.EncodeToString(rawBytes)
	if len(verifier) > 128 {
		verifier = verifier[:128]
	}
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.StdEncoding.EncodeToString(sum[:])

	appID := strings.TrimSpace(customAppID)
	if appID == "" {
		c.credMu.RLock()
		appID = strings.TrimSpace(c.openAPI.AppID)
		c.credMu.RUnlock()
	}
	if appID == "" {
		appID = DefaultOpenAPIAppID
	}

	form := url.Values{}
	form.Set("client_id", appID)
	form.Set("code_challenge", challenge)
	form.Set("code_challenge_method", "sha256")

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.cfg.PassportBaseURL, "/")+"/open/authDeviceCode", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", DefaultOpenAPIUA)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var parsed struct {
		State   flexInt64       `json:"state"`
		Code    flexInt64       `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&parsed); err != nil {
		return nil, err
	}
	if parsed.Code != 0 {
		return nil, fmt.Errorf("115 PKCE 设备码申请失败 (code=%d): %s", parsed.Code, firstNonEmptyTip(parsed.Message, "请检查开放平台 AppID"))
	}
	var data struct {
		UID    string    `json:"uid"`
		Time   flexInt64 `json:"time"`
		Sign   string    `json:"sign"`
		QRCode string    `json:"qrcode"`
	}
	if err := unmarshalObjectOrEmpty(parsed.Data, &data); err != nil {
		return nil, fmt.Errorf("115 PKCE 设备码数据解析失败: %w", err)
	}
	uid := strings.TrimSpace(data.UID)
	if uid == "" {
		return nil, fmt.Errorf("115 PKCE 设备码申请失败: %s", firstNonEmptyTip(parsed.Message, "未返回有效 uid"))
	}
	qrContent := strings.TrimSpace(data.QRCode)
	if qrContent == "" {
		qrContent = "https://115.com/scan/dg-" + uid
	}
	sess := &PKCEAuthSession{
		CodeVerifier: verifier,
		AppID:        appID,
		UID:          uid,
		Time:         int64(data.Time),
		Sign:         strings.TrimSpace(data.Sign),
		QRCode:       qrContent,
	}
	c.credMu.Lock()
	c.pkceSession = sess
	if c.pkceQRs == nil {
		c.pkceQRs = make(map[string]*PKCEAuthSession)
	}
	c.pkceQRs[sess.UID] = sess
	c.credMu.Unlock()
	return sess, nil
}

// PollPKCEStatus 轮询最近一次 PKCE 扫码授权状态。
func (c *Client) PollPKCEStatus(ctx context.Context) (*QRPollResult, error) {
	return c.PollPKCEStatusWithUID(ctx, "")
}

// PollPKCEStatusWithUID 按 uid 轮询 PKCE 扫码授权状态，确认登录（status==2）后自动换取 access/refresh token。
func (c *Client) PollPKCEStatusWithUID(ctx context.Context, uid string) (*QRPollResult, error) {
	uid = strings.TrimSpace(uid)
	c.credMu.RLock()
	var sess *PKCEAuthSession
	if uid != "" {
		sess = c.pkceQRs[uid]
	}
	if sess == nil && uid == "" {
		sess = c.pkceSession
	}
	c.credMu.RUnlock()
	if sess == nil {
		return nil, errors.New("未找到对应 PKCE 扫码会话，请刷新二维码重试")
	}

	u := fmt.Sprintf("%s/get/status/?uid=%s&time=%d&sign=%s",
		strings.TrimRight(c.cfg.QRCodeBaseURL, "/"),
		url.QueryEscape(sess.UID), sess.Time, url.QueryEscape(sess.Sign))
	pollCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(pollCtx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", DefaultOpenAPIUA)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		if isPollWaitTimeout(ctx, err) {
			return &QRPollResult{Status: 0, Tip: "等待手机 115 App 扫码", App: "pkce"}, nil
		}
		return nil, err
	}
	defer resp.Body.Close()

	var parsed struct {
		State   flexInt64       `json:"state"`
		Code    flexInt64       `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&parsed); err != nil {
		return nil, err
	}
	if parsed.Code == 40199002 || parsed.Code == 40100000 {
		return &QRPollResult{Status: -1, Tip: firstNonEmptyTip(parsed.Message, "二维码已过期，请重新生成"), App: "pkce"}, nil
	}
	var data struct {
		Status flexInt64 `json:"status"`
		Msg    string    `json:"msg"`
	}
	if err := unmarshalObjectOrEmpty(parsed.Data, &data); err != nil {
		return nil, fmt.Errorf("115 PKCE 状态解析失败: %w", err)
	}
	if parsed.Code != 0 {
		return nil, fmt.Errorf("115 PKCE 轮询失败 (code=%d): %s", parsed.Code, firstNonEmptyTip(parsed.Message, data.Msg, "远端返回错误"))
	}
	status := int(data.Status)
	if status == 2 {
		if err := c.exchangePKCEToken(ctx, sess); err != nil {
			return nil, err
		}
		return &QRPollResult{
			Status:        2,
			Tip:           firstNonEmptyTip(data.Msg, "PKCE 授权成功，令牌已保存并立即生效"),
			Authenticated: true,
			App:           "pkce",
		}, nil
	}
	if status == 1 {
		return &QRPollResult{
			Status: 1,
			Tip:    firstNonEmptyTip(data.Msg, "已扫码，请在手机 115 App 点击「确认登录」"),
			App:    "pkce",
		}, nil
	}
	if status == -1 || status == -2 {
		return &QRPollResult{
			Status: -1,
			Tip:    firstNonEmptyTip(data.Msg, parsed.Message, "二维码已取消或过期，请重新生成"),
			App:    "pkce",
		}, nil
	}
	return &QRPollResult{Status: 0, Tip: firstNonEmptyTip(data.Msg, "等待手机 115 App 扫码"), App: "pkce"}, nil
}

func (c *Client) exchangePKCEToken(ctx context.Context, sess *PKCEAuthSession) error {
	form := url.Values{}
	form.Set("uid", sess.UID)
	form.Set("code_verifier", sess.CodeVerifier)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.cfg.PassportBaseURL, "/")+"/open/deviceCodeToToken", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", DefaultOpenAPIUA)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	var parsed struct {
		State   flexInt64       `json:"state"`
		Code    flexInt64       `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&parsed); err != nil {
		return err
	}
	var tok struct {
		AccessToken  string    `json:"access_token"`
		RefreshToken string    `json:"refresh_token"`
		ExpiresIn    flexInt64 `json:"expires_in"`
	}
	if err := unmarshalObjectOrEmpty(parsed.Data, &tok); err != nil {
		return fmt.Errorf("115 PKCE 令牌数据解析失败: %w", err)
	}
	if parsed.Code != 0 || strings.TrimSpace(tok.AccessToken) == "" {
		return fmt.Errorf("115 PKCE 换取令牌失败 (code=%d): %s", parsed.Code, firstNonEmptyTip(parsed.Message, "请确认当前 AppID 支持设备码授权，或切换到「115 Open 授权」"))
	}
	c.credMu.Lock()
	if strings.TrimSpace(sess.AppID) != "" {
		c.openAPI.AppID = strings.TrimSpace(sess.AppID)
	}
	c.openAPI.AccessToken = strings.TrimSpace(tok.AccessToken)
	c.openAPI.RefreshToken = strings.TrimSpace(tok.RefreshToken)
	if tok.ExpiresIn > 0 {
		c.openAPI.ExpiresIn = int64(tok.ExpiresIn)
	} else {
		c.openAPI.ExpiresIn = 7200
	}
	c.openAPI.RefreshTime = time.Now().Unix()
	c.resetRefreshStateLocked(c.openAPI.RefreshToken)
	delete(c.pkceQRs, sess.UID)
	if c.pkceSession != nil && c.pkceSession.UID == sess.UID {
		c.pkceSession = nil
	}
	updated := c.openAPI
	onUpdate := c.cfg.OnOpenAPITokenUpdate
	c.credMu.Unlock()
	c.invalidateAccountCache()
	if onUpdate != nil {
		onUpdate(updated)
	}
	return nil
}

func (c *Client) ensureOpenAPIToken(ctx context.Context, forceRefresh bool) (string, error) {
	c.credMu.Lock()
	cred := c.openAPI
	now := time.Now()
	nowUnix := now.Unix()
	needRefresh := forceRefresh || (cred.ExpiresIn > 0 && cred.RefreshTime+cred.ExpiresIn <= nowUnix+30)
	if !needRefresh && cred.AccessToken != "" {
		tok := cred.AccessToken
		c.credMu.Unlock()
		return tok, nil
	}
	refreshToken := strings.TrimSpace(cred.RefreshToken)
	if refreshToken != "" && c.refreshDeadToken == refreshToken {
		msg := c.refreshDeadErr
		c.credMu.Unlock()
		if msg == "" {
			msg = "refresh_token 已失效，请停止重试并重新授权"
		}
		return "", errors.New(msg)
	}
	if !c.refreshCooldownTo.IsZero() && now.Before(c.refreshCooldownTo) {
		c.credMu.Unlock()
		return "", fmt.Errorf("115 OpenAPI 刷新退避冷却中（剩余 %ds），暂不重复请求", int(time.Until(c.refreshCooldownTo).Seconds())+1)
	}
	c.credMu.Unlock()

	if refreshToken == "" {
		if cred.AccessToken != "" && !forceRefresh {
			return cred.AccessToken, nil
		}
		return "", ErrNotAuthenticated
	}

	// 使用 singleflight 折叠高并发刷新请求，避免同秒多次请求触发 40140117「刷新过于频繁」
	val, err, _ := c.refreshSF.Do("refresh:"+refreshToken, func() (any, error) {
		c.credMu.Lock()
		curCred := c.openAPI
		curNow := time.Now()
		if !forceRefresh && curCred.AccessToken != "" && !(curCred.ExpiresIn > 0 && curCred.RefreshTime+curCred.ExpiresIn <= curNow.Unix()+30) {
			tok := curCred.AccessToken
			c.credMu.Unlock()
			return tok, nil
		}
		curRT := strings.TrimSpace(curCred.RefreshToken)
		if curRT != "" && c.refreshDeadToken == curRT {
			msg := c.refreshDeadErr
			c.credMu.Unlock()
			if msg == "" {
				msg = "refresh_token 已失效，请停止重试并重新授权"
			}
			return "", errors.New(msg)
		}
		c.credMu.Unlock()

		form := url.Values{}
		form.Set("refresh_token", refreshToken)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.cfg.PassportBaseURL, "/")+"/open/refreshToken", strings.NewReader(form.Encode()))
		if err != nil {
			return "", err
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("User-Agent", DefaultOpenAPIUA)

		resp, err := c.httpClient.Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()

		var parsed struct {
			Code    flexInt64       `json:"code"`
			Message string          `json:"message"`
			Data    json.RawMessage `json:"data"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&parsed); err != nil {
			return "", err
		}
		var tok struct {
			AccessToken  string    `json:"access_token"`
			RefreshToken string    `json:"refresh_token"`
			ExpiresIn    flexInt64 `json:"expires_in"`
		}
		if err := unmarshalObjectOrEmpty(parsed.Data, &tok); err != nil {
			return "", fmt.Errorf("115 刷新令牌数据解析失败: %w", err)
		}
		if parsed.Code != 0 || strings.TrimSpace(tok.AccessToken) == "" {
			errMsg := fmt.Sprintf("115 刷新令牌失败: code=%d msg=%s", parsed.Code, parsed.Message)
			c.credMu.Lock()
			switch parsed.Code {
			case 40140119, 40140120, 40140137:
				c.refreshDeadToken = refreshToken
				c.refreshDeadErr = errMsg + "，请重新扫码授权 115 Open"
				errMsg = c.refreshDeadErr
			case 40140117:
				c.refreshCooldownTo = time.Now().Add(30 * time.Second)
			}
			c.credMu.Unlock()
			return "", errors.New(errMsg)
		}

		c.credMu.Lock()
		c.openAPI.AccessToken = strings.TrimSpace(tok.AccessToken)
		if strings.TrimSpace(tok.RefreshToken) != "" {
			c.openAPI.RefreshToken = strings.TrimSpace(tok.RefreshToken)
		}
		if tok.ExpiresIn > 0 {
			c.openAPI.ExpiresIn = int64(tok.ExpiresIn)
		}
		c.openAPI.RefreshTime = time.Now().Unix()
		c.resetRefreshStateLocked(c.openAPI.RefreshToken)
		updated := c.openAPI
		onUpdate := c.cfg.OnOpenAPITokenUpdate
		c.credMu.Unlock()
		if onUpdate != nil {
			onUpdate(updated)
		}
		return updated.AccessToken, nil
	})
	if err != nil {
		return "", err
	}
	return val.(string), nil
}

// ============================
// 多端 Cookie 扫码登录（web/android/tv/alipaymini）
// ============================

// GenerateCookieQRCode 为指定客户端类型（web/android/tv/alipaymini）生成多端 Cookie 扫码令牌。
func (c *Client) GenerateCookieQRCode(ctx context.Context, app CookieChannelApp) (*CookieQRSession, error) {
	switch app {
	case AppWeb, AppAndroid, AppTV, AppAlipayMini:
	default:
		app = AppWeb
	}
	u := fmt.Sprintf("%s/api/1.0/%s/1.0/token", strings.TrimRight(c.cfg.QRCodeBaseURL, "/"), app)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var parsed struct {
		State   flexInt64       `json:"state"`
		Code    flexInt64       `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&parsed); err != nil {
		return nil, err
	}
	var data struct {
		UID    string    `json:"uid"`
		Time   flexInt64 `json:"time"`
		Sign   string    `json:"sign"`
		QRCode string    `json:"qrcode"`
	}
	if err := unmarshalObjectOrEmpty(parsed.Data, &data); err != nil {
		return nil, fmt.Errorf("115 多端(%s)扫码令牌解析失败: %w", app, err)
	}
	uid := strings.TrimSpace(data.UID)
	if parsed.State == 0 || uid == "" {
		return nil, fmt.Errorf("115 多端(%s)扫码令牌获取失败: %s", app, firstNonEmptyTip(parsed.Message, "未返回有效 uid"))
	}
	qrContent := strings.TrimSpace(data.QRCode)
	if qrContent == "" {
		qrContent = "https://115.com/scan/dg-" + uid
	}
	sess := &CookieQRSession{
		App:    app,
		UID:    uid,
		Time:   int64(data.Time),
		Sign:   strings.TrimSpace(data.Sign),
		QRCode: qrContent,
	}
	c.credMu.Lock()
	c.cookieQRs[sess.UID] = sess
	c.credMu.Unlock()
	return sess, nil
}

// PollCookieQRCode 轮询多端 Cookie 扫码并在确认后自动拉取 UID/CID/SEID/KID 写入 Cookie 池。
func (c *Client) PollCookieQRCode(ctx context.Context, uid string) (*QRPollResult, error) {
	c.credMu.RLock()
	sess := c.cookieQRs[strings.TrimSpace(uid)]
	c.credMu.RUnlock()
	if sess == nil {
		return nil, errors.New("未找到对应扫码会话，请刷新二维码重试")
	}

	u := fmt.Sprintf("%s/get/status/?uid=%s&time=%d&sign=%s",
		strings.TrimRight(c.cfg.QRCodeBaseURL, "/"),
		url.QueryEscape(sess.UID), sess.Time, url.QueryEscape(sess.Sign))
	pollCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(pollCtx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		if isPollWaitTimeout(ctx, err) {
			return &QRPollResult{Status: 0, Tip: "等待手机 115 App 扫码", App: string(sess.App)}, nil
		}
		return nil, err
	}
	defer resp.Body.Close()

	var parsed struct {
		State   flexInt64       `json:"state"`
		Code    flexInt64       `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&parsed); err != nil {
		return nil, err
	}
	var data struct {
		Status flexInt64 `json:"status"`
		Msg    string    `json:"msg"`
	}
	if err := unmarshalObjectOrEmpty(parsed.Data, &data); err != nil {
		return nil, fmt.Errorf("115 扫码状态解析失败: %w", err)
	}
	if parsed.State == 0 || parsed.Code == 40199002 || parsed.Code == 40100000 {
		return &QRPollResult{Status: -1, Tip: firstNonEmptyTip(parsed.Message, data.Msg, "二维码已过期，请重新生成"), App: string(sess.App)}, nil
	}
	status := int(data.Status)
	if status == 2 {
		if err := c.exchangeCookieFromQR(ctx, sess); err != nil {
			return nil, err
		}
		return &QRPollResult{
			Status:        2,
			Tip:           firstNonEmptyTip(data.Msg, fmt.Sprintf("115 (%s) 扫码授权成功，Cookie 已保存并立即生效", sess.App)),
			Authenticated: true,
			App:           string(sess.App),
		}, nil
	}
	if status == 1 {
		return &QRPollResult{
			Status: 1,
			Tip:    firstNonEmptyTip(data.Msg, "已扫码，请在手机 115 App 点击「确认登录」"),
			App:    string(sess.App),
		}, nil
	}
	if status == -1 || status == -2 {
		return &QRPollResult{
			Status: -1,
			Tip:    firstNonEmptyTip(data.Msg, parsed.Message, "二维码已取消或过期，请重新生成"),
			App:    string(sess.App),
		}, nil
	}
	return &QRPollResult{Status: 0, Tip: firstNonEmptyTip(data.Msg, "等待手机 115 App 扫码"), App: string(sess.App)}, nil
}

func (c *Client) exchangeCookieFromQR(ctx context.Context, sess *CookieQRSession) error {
	loginURL := fmt.Sprintf("%s/app/1.0/%s/1.0/login/qrcode", strings.TrimRight(c.cfg.PassportBaseURL, "/"), sess.App)
	form := url.Values{}
	form.Set("account", sess.UID)
	form.Set("app", string(sess.App))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, loginURL, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	var parsed struct {
		State   flexInt64       `json:"state"`
		Code    flexInt64       `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&parsed); err != nil {
		return err
	}
	var data struct {
		Cookie map[string]any `json:"cookie"`
	}
	if err := unmarshalObjectOrEmpty(parsed.Data, &data); err != nil {
		return fmt.Errorf("115 多端(%s)Cookie 数据解析失败: %w", sess.App, err)
	}
	if parsed.State == 0 || len(data.Cookie) == 0 {
		return fmt.Errorf("115 多端(%s)换取 Cookie 失败: %s", sess.App, firstNonEmptyTip(parsed.Message, "远端未返回 Cookie"))
	}
	var pairs []string
	for _, k := range []string{"UID", "CID", "SEID", "KID"} {
		if rawVal, ok := data.Cookie[k]; ok && rawVal != nil {
			v := strings.TrimSpace(fmt.Sprint(rawVal))
			if v != "" && v != "<nil>" {
				pairs = append(pairs, k+"="+v)
			}
		}
	}
	if len(pairs) == 0 {
		return fmt.Errorf("115 多端(%s)返回空 Cookie", sess.App)
	}
	cookieStr := strings.Join(pairs, "; ")

	c.credMu.Lock()
	replaced := false
	for i := range c.cookies {
		if c.cookies[i].App == sess.App {
			c.cookies[i].Cookie = cookieStr
			c.cookies[i].Disabled = false
			replaced = true
			break
		}
	}
	if !replaced {
		c.cookies = append(c.cookies, CookieCredential{
			ID:     fmt.Sprintf("ck-%s-%d", sess.App, len(c.cookies)+1),
			App:    sess.App,
			Cookie: cookieStr,
		})
	}
	delete(c.cookieQRs, sess.UID)
	onCookieUpdate := c.cfg.OnCookieUpdate
	c.credMu.Unlock()
	if onCookieUpdate != nil {
		onCookieUpdate(sess.App, cookieStr)
	}
	return nil
}

// flexInt64 兼容 115 PHP 接口返回整数、数字字符串、布尔或空字符串。
type flexInt64 int64

func (f *flexInt64) UnmarshalJSON(b []byte) error {
	trimmed := bytes.TrimSpace(b)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte(`""`)) {
		*f = 0
		return nil
	}
	if bytes.Equal(trimmed, []byte("true")) {
		*f = 1
		return nil
	}
	if bytes.Equal(trimmed, []byte("false")) {
		*f = 0
		return nil
	}
	if trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
		s, err := strconv.Unquote(string(trimmed))
		if err != nil {
			return err
		}
		s = strings.TrimSpace(s)
		if s == "" {
			*f = 0
			return nil
		}
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			if fl, fErr := strconv.ParseFloat(s, 64); fErr == nil {
				*f = flexInt64(fl)
				return nil
			}
			return err
		}
		*f = flexInt64(n)
		return nil
	}
	var n int64
	if err := json.Unmarshal(trimmed, &n); err == nil {
		*f = flexInt64(n)
		return nil
	}
	var fl float64
	if err := json.Unmarshal(trimmed, &fl); err == nil {
		*f = flexInt64(fl)
		return nil
	}
	return fmt.Errorf("无法解析整数值: %s", string(trimmed))
}

// unmarshalObjectOrEmpty 容错解析 115 接口常见空数组 data: [] / null / "" 为空结构体。
func unmarshalObjectOrEmpty(raw json.RawMessage, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 ||
		bytes.Equal(trimmed, []byte("null")) ||
		bytes.Equal(trimmed, []byte("[]")) ||
		bytes.Equal(trimmed, []byte(`""`)) ||
		bytes.Equal(trimmed, []byte("{}")) {
		return nil
	}
	if trimmed[0] != '{' {
		return nil
	}
	return json.Unmarshal(trimmed, dst)
}

func isPollWaitTimeout(parentCtx context.Context, err error) bool {
	if err == nil || parentCtx.Err() != nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func firstNonEmptyTip(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// ============================
// 双通道直链解析、UA 亲和缓存与无感热切
// ============================

func (c *Client) pickCookieHealthy() (*CookieCredential, bool) {
	c.credMu.RLock()
	defer c.credMu.RUnlock()
	n := len(c.cookies)
	if n == 0 {
		return nil, false
	}
	start := int(c.cookieRR.Add(1)-1) % n
	now := time.Now()
	for i := 0; i < n; i++ {
		ck := c.cookies[(start+i)%n]
		if ck.Disabled || strings.TrimSpace(ck.Cookie) == "" {
			continue
		}
		if now.Before(ck.CooldownTo) || c.qos.IsChannelCooling("cookie:"+ck.ID) {
			continue
		}
		cp := ck
		return &cp, true
	}
	return nil, false
}

func directLinkCacheKey(storageSlug string, req domain.CloudLinkRequest) string {
	target := req.PickCode
	if target == "" && req.ShareCode != "" {
		target = "share:" + req.ShareCode + ":" + req.RemoteFileID
	}
	if target == "" {
		target = "path:" + req.CloudPath
	}
	ua := strings.TrimSpace(req.UserAgent)
	if ua == "" {
		ua = DefaultOpenAPIUA
	}
	return storageSlug + "|" + target + "|" + ua
}

// ResolveDirectLink 实现 domain.CloudLinkResolver.ResolveDirectLink：
// 1. 优先命中 UA 亲和缓存（提前 120s 续期），CloudGuard 熔断时 P0 仍可命中未过期缓存保播放；
// 2. singleflight 折叠并发相同直链请求；
// 3. 按通道优先级在 Cookie（透传客户端真实 UA）与 OpenAPI 之间自动无感热切。
func (c *Client) ResolveDirectLink(ctx context.Context, req domain.CloudLinkRequest) (*domain.CloudDirectLink, error) {
	slug := req.StorageSlug
	if slug == "" {
		slug = c.cfg.StorageSlug
	}
	cacheKey := directLinkCacheKey(slug, req)
	now := time.Now()

	if !req.ForceRefresh {
		if hit, ok := c.getCachedLink(cacheKey, now, false); ok {
			return hit, nil
		}
	}

	// 全局风控熔断期间：允许 P0 使用尚未彻底过期的缓存（即使已进入 120s 预续期窗口）保播放
	if c.qos.IsGlobalGuardActive() {
		if req.Priority == domain.QoSP0Realtime {
			if hit, ok := c.getCachedLink(cacheKey, now, true); ok {
				return hit, nil
			}
			return nil, ErrCloudGuardTripped
		}
		return nil, ErrCloudGuardFrozen
	}

	v, err, _ := c.linkSF.Do(cacheKey, func() (any, error) {
		if !req.ForceRefresh {
			if hit, ok := c.getCachedLink(cacheKey, time.Now(), false); ok {
				return hit, nil
			}
		}
		return c.resolveDirectLinkUncached(ctx, req, cacheKey)
	})
	if err != nil {
		// 远端失败时若有未彻底过期的旧缓存则保底返回（仅 P0）
		if req.Priority == domain.QoSP0Realtime {
			if hit, ok := c.getCachedLink(cacheKey, time.Now(), true); ok {
				return hit, nil
			}
		}
		return nil, err
	}
	res := *(v.(*domain.CloudDirectLink))
	return &res, nil
}

// PrewarmDirectLink 实现 domain.CloudLinkResolver.PrewarmDirectLink：以 P0 最高优静默预热缓存。
func (c *Client) PrewarmDirectLink(ctx context.Context, req domain.CloudLinkRequest) error {
	req.Priority = domain.QoSP0Realtime
	_, err := c.ResolveDirectLink(ctx, req)
	return err
}

func (c *Client) getCachedLink(key string, now time.Time, allowNearExpiry bool) (*domain.CloudDirectLink, bool) {
	c.linkMu.RLock()
	entry, ok := c.linkCache[key]
	c.linkMu.RUnlock()
	if !ok {
		return nil, false
	}
	if !entry.link.ExpiresAt.IsZero() && now.After(entry.link.ExpiresAt) {
		return nil, false
	}
	if !allowNearExpiry && !entry.refreshAt.IsZero() && now.After(entry.refreshAt) {
		return nil, false
	}
	cp := entry.link
	cp.FromCache = true
	return &cp, true
}

func (c *Client) putCachedLink(key string, link domain.CloudDirectLink) {
	refreshAt := link.ExpiresAt.Add(-c.cfg.LinkRefreshAhead)
	if refreshAt.Before(time.Now()) {
		refreshAt = time.Now().Add(15 * time.Second)
	}
	c.linkMu.Lock()
	c.linkCache[key] = cachedDirectLink{
		link:      link,
		refreshAt: refreshAt,
	}
	c.linkMu.Unlock()
}

func (c *Client) resolveDirectLinkUncached(ctx context.Context, req domain.CloudLinkRequest, cacheKey string) (*domain.CloudDirectLink, error) {
	// 分享直挂优先通过分享直链接口解析
	if req.ShareCode != "" && req.RemoteFileID != "" {
		link, err := c.resolveShareDirectLink(ctx, req)
		if err != nil {
			return nil, err
		}
		c.putCachedLink(cacheKey, *link)
		return link, nil
	}

	pickCode := strings.TrimSpace(req.PickCode)
	if pickCode == "" && req.CloudPath != "" {
		// 先查本地目录树缓存，未命中再查远端
		if node, _ := c.treeStore.GetByPath(ctx, c.cfg.StorageSlug, req.CloudPath); node != nil && node.PickCode != "" {
			pickCode = node.PickCode
		} else if item, err := c.GetItem(ctx, req.CloudPath); err == nil && item != nil && item.PickCode != "" {
			pickCode = item.PickCode
		}
	}
	if pickCode == "" {
		return nil, ErrNotFound
	}
	req.PickCode = pickCode

	// 决定通道尝试顺序（支持单边冷却时无感热切）
	var channels []string
	switch c.channelPriority() {
	case PriorityCookieOnly:
		channels = []string{"cookie"}
	case PriorityOpenAPIOnly:
		channels = []string{"openapi"}
	case PriorityOpenAPIFirst:
		channels = []string{"openapi", "cookie"}
	default:
		channels = []string{"cookie", "openapi"}
	}

	var (
		lastErr       error
		channelErrs   []string
		failedChannel string
		skippedCoolCh string
	)
	logger := c.Logger()
	for idx, ch := range channels {
		switch ch {
		case "cookie":
			ck, ok := c.pickCookieHealthy()
			if !ok {
				if idx == 0 && c.HasCookieChannel() {
					skippedCoolCh = "cookie"
				}
				continue
			}
			link, err := c.resolveViaCookie(ctx, ck, req)
			if err == nil {
				c.qos.RecordChannelSuccess("cookie:" + ck.ID)
				c.putCachedLink(cacheKey, *link)
				if logger != nil {
					if failedChannel != "" {
						logger.WarnContext(ctx, fmt.Sprintf("115 直链主通道[%s]失败，已热切至[%s]成功", failedChannel, link.Channel),
							"storage", c.cfg.StorageSlug, "from_channel", failedChannel, "to_channel", link.Channel,
							"pick_code", req.PickCode, "reason", "channel_failover", "error", lastErr.Error())
					} else if skippedCoolCh != "" {
						logger.InfoContext(ctx, fmt.Sprintf("115 主通道[%s]冷却中，已自动切换至[%s]通道", skippedCoolCh, link.Channel),
							"storage", c.cfg.StorageSlug, "from_channel", skippedCoolCh, "to_channel", link.Channel,
							"pick_code", req.PickCode, "reason", "channel_cooling_switch")
					} else {
						logger.DebugContext(ctx, "115 直链解析成功",
							"storage", c.cfg.StorageSlug, "channel", link.Channel, "pick_code", req.PickCode)
					}
				}
				return link, nil
			}
			if failedChannel == "" {
				failedChannel = "cookie_" + string(ck.App)
			}
			lastErr = err
			channelErrs = append(channelErrs, err.Error())
		case "openapi":
			if !c.HasOpenAPIChannel() || c.qos.IsChannelCooling("openapi") {
				if idx == 0 && c.HasOpenAPIChannel() && c.qos.IsChannelCooling("openapi") {
					skippedCoolCh = "openapi"
				}
				continue
			}
			link, err := c.resolveViaOpenAPI(ctx, req)
			if err == nil {
				c.putCachedLink(cacheKey, *link)
				if logger != nil {
					if failedChannel != "" {
						logger.WarnContext(ctx, fmt.Sprintf("115 直链主通道[%s]失败，已热切至[openapi]成功", failedChannel),
							"storage", c.cfg.StorageSlug, "from_channel", failedChannel, "to_channel", "openapi",
							"pick_code", req.PickCode, "reason", "channel_failover", "error", lastErr.Error())
					} else if skippedCoolCh != "" {
						logger.InfoContext(ctx, fmt.Sprintf("115 主通道[%s]冷却中，已自动切换至[openapi]通道", skippedCoolCh),
							"storage", c.cfg.StorageSlug, "from_channel", skippedCoolCh, "to_channel", "openapi",
							"pick_code", req.PickCode, "reason", "channel_cooling_switch")
					} else {
						logger.DebugContext(ctx, "115 直链解析成功",
							"storage", c.cfg.StorageSlug, "channel", "openapi", "pick_code", req.PickCode)
					}
				}
				return link, nil
			}
			if failedChannel == "" {
				failedChannel = "openapi"
			}
			lastErr = err
			channelErrs = append(channelErrs, err.Error())
		}
	}
	if lastErr != nil {
		joined := strings.Join(channelErrs, " | ")
		if logger != nil {
			logger.WarnContext(ctx, "115 直链双通道解析失败",
				"storage", c.cfg.StorageSlug, "pick_code", req.PickCode, "reason", "resolve_failed", "error", joined)
		}
		return nil, errors.New(joined)
	}
	if logger != nil {
		logger.WarnContext(ctx, "115 直链解析无可用认证通道",
			"storage", c.cfg.StorageSlug, "pick_code", req.PickCode, "reason", "no_available_channel")
	}
	return nil, ErrChannelUnavailable
}

func (c *Client) tripCookieDownURLGuard(ctx context.Context, ck *CookieCredential, reason string) {
	_, cd := c.qos.RecordChannelRateLimit(ctx, "cookie:"+ck.ID, reason, c.maxGuardCooldown())
	if (!c.HasOpenAPIChannel() || c.qos.IsChannelCooling("openapi")) && !c.hasAnyHealthyCookie() {
		c.qos.TripGuard(ctx, reason, cd)
	}
}

func (c *Client) resolveViaCookieChrome(ctx context.Context, ck *CookieCredential, ua string, req domain.CloudLinkRequest) (*domain.CloudDirectLink, bool, error) {
	baseURL := strings.TrimRight(c.cfg.ChromeDownURLBaseURL, "/")
	if baseURL == "" {
		baseURL = strings.TrimRight(c.cfg.OpenAPIBaseURL, "/")
	}
	if baseURL == "" {
		return nil, false, errors.New("proapi base url 未配置")
	}

	plainReq, err := json.Marshal(struct {
		PickCode string `json:"pickcode"`
	}{PickCode: req.PickCode})
	if err != nil {
		return nil, false, err
	}
	form := url.Values{}
	form.Set("data", EncryptChromeDownURLPayload(plainReq))

	u := fmt.Sprintf("%s/app/chrome/downurl?t=%d", baseURL, time.Now().Unix())
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, u, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, false, err
	}
	httpReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	// 透传客户端真实 User-Agent，使 115 签发亲和该播放器的 CDN 直链
	httpReq.Header.Set("User-Agent", ua)
	httpReq.Header.Set("Cookie", ck.Cookie)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests {
		c.tripCookieDownURLGuard(ctx, ck, "Cookie 通道触发 429 限流")
		return nil, true, fmt.Errorf("cookie 通道(%s)触发 429 限流", ck.App)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, false, fmt.Errorf("cookie proapi(%s) HTTP %d", ck.App, resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return nil, false, err
	}
	var envelope struct {
		State   any    `json:"state"`
		Msg     string `json:"msg"`
		Message string `json:"message"`
		Errno   any    `json:"errno"`
		Data    string `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, false, err
	}
	errMsg := strings.TrimSpace(envelope.Msg)
	if errMsg == "" {
		errMsg = strings.TrimSpace(envelope.Message)
	}
	if strings.Contains(errMsg, "已达到当前访问上限") {
		c.tripCookieDownURLGuard(ctx, ck, "Cookie 通道访问上限风控")
		return nil, true, errors.New("cookie 通道触发访问上限")
	}
	stateOK := false
	switch sv := envelope.State.(type) {
	case bool:
		stateOK = sv
	case float64:
		stateOK = sv == 1
	}
	if !stateOK || strings.TrimSpace(envelope.Data) == "" {
		return nil, false, fmt.Errorf("cookie proapi(%s)未返回有效直链: %s", ck.App, errMsg)
	}
	decrypted, err := DecryptChromeDownURLPayload(envelope.Data)
	if err != nil {
		return nil, false, fmt.Errorf("cookie proapi(%s)解密直链失败: %w", ck.App, err)
	}
	var fileMap map[string]struct {
		FileName string `json:"file_name"`
		FileSize any    `json:"file_size"`
		PickCode string `json:"pick_code"`
		URL      struct {
			URL string `json:"url"`
		} `json:"url"`
	}
	if err := json.Unmarshal(decrypted, &fileMap); err != nil {
		return nil, false, err
	}
	for _, item := range fileMap {
		if strings.TrimSpace(item.URL.URL) == "" {
			continue
		}
		now := time.Now()
		return &domain.CloudDirectLink{
			URL:        item.URL.URL,
			Headers:    map[string]string{"User-Agent": ua},
			FileSize:   parseAnyInt64(item.FileSize),
			FileName:   item.FileName,
			ExpiresAt:  ExtractURLExpiry(item.URL.URL, now, DefaultLinkFallbackTTL),
			Channel:    "cookie_" + string(ck.App),
			PickCode:   req.PickCode,
			ResolvedAt: now,
		}, false, nil
	}
	return nil, false, fmt.Errorf("cookie proapi(%s)解密结果缺少可用 URL", ck.App)
}

func (c *Client) resolveViaCookie(ctx context.Context, ck *CookieCredential, req domain.CloudLinkRequest) (*domain.CloudDirectLink, error) {
	if err := c.qos.Acquire(ctx, req.Priority, BucketDownURL); err != nil {
		return nil, err
	}
	ua := strings.TrimSpace(req.UserAgent)
	if ua == "" {
		ua = strings.TrimSpace(ck.UserAgent)
	}
	if ua == "" {
		ua = DefaultOpenAPIUA
	}

	// 优先走 proapi /app/chrome/downurl（突破 webapi /files/download 50028 大文件大小限制）
	if link, guardTripped, chromeErr := c.resolveViaCookieChrome(ctx, ck, ua, req); chromeErr == nil && link != nil {
		return link, nil
	} else if guardTripped {
		return nil, chromeErr
	} else {
		// 若 proapi 返回非风控错误或未配置，则回退尝试 webapi /files/download（兼容 Mock 测试与特殊通道）
		u := fmt.Sprintf("%s/files/download?pickcode=%s", strings.TrimRight(c.cfg.WebAPIBaseURL, "/"), url.QueryEscape(req.PickCode))
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			if chromeErr != nil {
				return nil, chromeErr
			}
			return nil, err
		}
		// 透传客户端真实 User-Agent，使 115 签发亲和该播放器的 CDN 直链
		httpReq.Header.Set("User-Agent", ua)
		httpReq.Header.Set("Cookie", ck.Cookie)

		resp, err := c.httpClient.Do(httpReq)
		if err != nil {
			if chromeErr != nil {
				return nil, fmt.Errorf("%v; webapi: %w", chromeErr, err)
			}
			return nil, err
		}
		defer resp.Body.Close()

		if resp.StatusCode == http.StatusTooManyRequests {
			c.tripCookieDownURLGuard(ctx, ck, "Cookie 通道触发 429 限流")
			return nil, fmt.Errorf("cookie 通道(%s)触发 429 限流", ck.App)
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("cookie 通道(%s)获取直链 HTTP %d", ck.App, resp.StatusCode)
		}

		body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		if err != nil {
			return nil, err
		}
		var parsed struct {
			State    bool   `json:"state"`
			Msg      string `json:"msg"`
			Message  string `json:"message"`
			FileURL  string `json:"file_url"`
			FileName string `json:"file_name"`
			FileSize any    `json:"file_size"`
		}
		if err := json.Unmarshal(body, &parsed); err != nil {
			return nil, err
		}
		errMsg := parsed.Msg
		if errMsg == "" {
			errMsg = parsed.Message
		}
		if strings.Contains(errMsg, "已达到当前访问上限") {
			c.tripCookieDownURLGuard(ctx, ck, "Cookie 通道访问上限风控")
			return nil, errors.New("cookie 通道触发访问上限")
		}
		if !parsed.State || parsed.FileURL == "" {
			return nil, fmt.Errorf("cookie 通道(%s)未返回有效直链: %s", ck.App, errMsg)
		}

		now := time.Now()
		return &domain.CloudDirectLink{
			URL:        parsed.FileURL,
			Headers:    map[string]string{"User-Agent": ua},
			FileSize:   parseAnyInt64(parsed.FileSize),
			FileName:   parsed.FileName,
			ExpiresAt:  ExtractURLExpiry(parsed.FileURL, now, DefaultLinkFallbackTTL),
			Channel:    "cookie_" + string(ck.App),
			PickCode:   req.PickCode,
			ResolvedAt: now,
		}, nil
	}
}

func (c *Client) resolveViaOpenAPI(ctx context.Context, req domain.CloudLinkRequest) (*domain.CloudDirectLink, error) {
	ua := strings.TrimSpace(req.UserAgent)
	if ua == "" {
		ua = DefaultOpenAPIUA
	}
	form := url.Values{}
	form.Set("pick_code", req.PickCode)

	raw, err := c.doOpenAPIRequest(ctx, req.Priority, BucketDownURL, http.MethodPost, "/open/ufile/downurl", nil, form, ua, defaultAcceptedCodes)
	if err != nil {
		return nil, err
	}

	var envelope struct {
		Data map[string]struct {
			FileName string `json:"file_name"`
			FileSize any    `json:"file_size"`
			PickCode string `json:"pick_code"`
			URL      struct {
				URL string `json:"url"`
			} `json:"url"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, err
	}
	for _, entry := range envelope.Data {
		if entry.URL.URL != "" {
			now := time.Now()
			return &domain.CloudDirectLink{
				URL:        entry.URL.URL,
				Headers:    map[string]string{"User-Agent": ua},
				FileSize:   parseAnyInt64(entry.FileSize),
				FileName:   entry.FileName,
				ExpiresAt:  ExtractURLExpiry(entry.URL.URL, now, DefaultLinkFallbackTTL),
				Channel:    "openapi",
				PickCode:   req.PickCode,
				ResolvedAt: now,
			}, nil
		}
	}
	return nil, ErrNotFound
}

func (c *Client) resolveShareDirectLink(ctx context.Context, req domain.CloudLinkRequest) (*domain.CloudDirectLink, error) {
	ck, ok := c.pickCookieHealthy()
	if !ok {
		return nil, ErrChannelUnavailable
	}
	if err := c.qos.Acquire(ctx, req.Priority, BucketDownURL); err != nil {
		return nil, err
	}
	ua := strings.TrimSpace(req.UserAgent)
	if ua == "" {
		ua = DefaultOpenAPIUA
	}
	u := fmt.Sprintf("%s/share/downurl?share_code=%s&receive_code=%s&file_id=%s",
		strings.TrimRight(c.cfg.WebAPIBaseURL, "/"),
		url.QueryEscape(req.ShareCode),
		url.QueryEscape(req.ShareReceiveCode),
		url.QueryEscape(req.RemoteFileID))
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("User-Agent", ua)
	httpReq.Header.Set("Cookie", ck.Cookie)

	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	var parsed struct {
		State bool `json:"state"`
		Data  struct {
			FileName string `json:"file_name"`
			FileSize any    `json:"file_size"`
			URL      struct {
				URL string `json:"url"`
			} `json:"url"`
		} `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&parsed); err != nil {
		return nil, err
	}
	if !parsed.State || parsed.Data.URL.URL == "" {
		return nil, ErrNotFound
	}
	now := time.Now()
	return &domain.CloudDirectLink{
		URL:        parsed.Data.URL.URL,
		Headers:    map[string]string{"User-Agent": ua},
		FileSize:   parseAnyInt64(parsed.Data.FileSize),
		FileName:   parsed.Data.FileName,
		ExpiresAt:  ExtractURLExpiry(parsed.Data.URL.URL, now, DefaultLinkFallbackTTL),
		Channel:    "share_" + string(ck.App),
		ResolvedAt: now,
	}, nil
}

// ============================
// OpenAPI 统一请求封装（401 强制刷新重试一次 / 429 与访问上限触发 CloudGuard）
// ============================

var (
	defaultAcceptedCodes = map[int]bool{0: true, 20004: true}
	getInfoAcceptedCodes = map[int]bool{0: true, 20004: true, 430004: true}
)

func (c *Client) doOpenAPIRequest(
	ctx context.Context,
	priority domain.QoSPriority,
	bucket RateBucketKind,
	method string,
	endpoint string,
	query url.Values,
	form url.Values,
	userAgent string,
	acceptedCodes map[int]bool,
) ([]byte, error) {
	return c.doOpenAPIRequestInternal(ctx, priority, bucket, method, endpoint, query, form, userAgent, acceptedCodes, false, 3, false)
}

func (c *Client) waitForShortOpenAPIBackoff(ctx context.Context, wait time.Duration, endpoint string) error {
	if wait <= 0 {
		return nil
	}
	wait += 100 * time.Millisecond
	if logger := c.Logger(); logger != nil {
		logger.InfoContext(ctx, fmt.Sprintf("115 OpenAPI 短冷却中，任务将等待 %d 秒后自动继续（%s）", int(wait.Seconds()), endpoint),
			"storage", c.cfg.StorageSlug, "endpoint", endpoint, "wait_sec", int(wait.Seconds()), "reason", "short_backoff_wait")
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Client) handleOpenAPIRateLimited(
	ctx context.Context,
	priority domain.QoSPriority,
	bucket RateBucketKind,
	method string,
	endpoint string,
	query url.Values,
	form url.Values,
	userAgent string,
	acceptedCodes map[int]bool,
	tokenRefreshed bool,
	retriesLeft int,
	rateLimitWaited bool,
	reason string,
) ([]byte, error) {
	tier, cd := c.qos.RecordChannelRateLimit(ctx, "openapi", reason, c.maxGuardCooldown())
	// 通道解耦：仅在无健康 Cookie 通道可用时触发全局熔断；存在健康 Cookie 时不连坐 P0 播放直链。
	if !c.hasAnyHealthyCookie() {
		c.qos.TripGuard(ctx, reason, cd)
	}
	// Tier 1 短冷却（≤ 35s）且属于 P1 整理/用户操作时，允许透明等待冷却结束后平滑试探重试 1 次；
	// 若二次仍命中则自动升档 L2 并停止，绝不连续硬撞风控。
	if tier == 1 && cd <= DefaultShortBackoffWait && priority == domain.QoSP1Transfer && bucket != BucketDownURL && !rateLimitWaited {
		if werr := c.waitForShortOpenAPIBackoff(ctx, cd, endpoint); werr != nil {
			return nil, werr
		}
		return c.doOpenAPIRequestInternal(ctx, priority, bucket, method, endpoint, query, form, userAgent, acceptedCodes, tokenRefreshed, retriesLeft, true)
	}
	if priority >= domain.QoSP1Transfer {
		return nil, ErrCloudGuardFrozen
	}
	return nil, ErrCloudGuardTripped
}

func (c *Client) doOpenAPIRequestInternal(
	ctx context.Context,
	priority domain.QoSPriority,
	bucket RateBucketKind,
	method string,
	endpoint string,
	query url.Values,
	form url.Values,
	userAgent string,
	acceptedCodes map[int]bool,
	tokenRefreshed bool,
	retriesLeft int,
	rateLimitWaited bool,
) ([]byte, error) {
	// OpenAPI 独立冷却前置检查：
	// - L1 短冷却（≤ 35s）期间，P1 整理请求自动延后等待冷却结束再发包，避免整批整理瞬间连环失败；
	// - L2+ 长冷却或 P2 后台巡检直接快速失败保号，绝不堆积或撞接口。
	if cooling, remaining, _, _, _ := c.qos.ChannelGuardInfo("openapi"); cooling {
		if priority == domain.QoSP1Transfer && bucket != BucketDownURL && !rateLimitWaited && remaining <= DefaultShortBackoffWait {
			if werr := c.waitForShortOpenAPIBackoff(ctx, remaining, endpoint); werr != nil {
				return nil, werr
			}
			rateLimitWaited = true
		} else if priority >= domain.QoSP1Transfer {
			return nil, ErrCloudGuardFrozen
		} else {
			return nil, ErrCloudGuardTripped
		}
	}

	token, err := c.ensureOpenAPIToken(ctx, false)
	if err != nil {
		return nil, err
	}
	if err := c.qos.Acquire(ctx, priority, bucket); err != nil {
		return nil, err
	}

	reqURL := strings.TrimRight(c.cfg.OpenAPIBaseURL, "/") + endpoint
	if len(query) > 0 {
		reqURL += "?" + query.Encode()
	}

	var bodyReader io.Reader
	if form != nil {
		bodyReader = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, reqURL, bodyReader)
	if err != nil {
		return nil, err
	}
	if userAgent == "" {
		userAgent = DefaultOpenAPIUA
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", userAgent)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	// 401 强制刷新一次 token 立即重试一次
	if resp.StatusCode == http.StatusUnauthorized {
		if !tokenRefreshed {
			if _, rerr := c.ensureOpenAPIToken(ctx, true); rerr == nil {
				return c.doOpenAPIRequestInternal(ctx, priority, bucket, method, endpoint, query, form, userAgent, acceptedCodes, true, retriesLeft, rateLimitWaited)
			}
		}
		return nil, ErrNotAuthenticated
	}

	// 429 阶梯限流与通道解耦
	if resp.StatusCode == http.StatusTooManyRequests {
		return c.handleOpenAPIRateLimited(ctx, priority, bucket, method, endpoint, query, form, userAgent, acceptedCodes, tokenRefreshed, retriesLeft, rateLimitWaited, "OpenAPI 触发 HTTP 429 限流")
	}

	// 仅对 5xx / 408 做有限指数退避重试，其他 4xx 快速失败
	if resp.StatusCode >= 500 || resp.StatusCode == http.StatusRequestTimeout {
		if retriesLeft > 0 {
			wait := time.Duration(1<<(4-retriesLeft)) * 200 * time.Millisecond
			timer := time.NewTimer(wait)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return nil, ctx.Err()
			}
			return c.doOpenAPIRequestInternal(ctx, priority, bucket, method, endpoint, query, form, userAgent, acceptedCodes, tokenRefreshed, retriesLeft-1, rateLimitWaited)
		}
		return nil, fmt.Errorf("cloud115 %s HTTP %d", endpoint, resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("cloud115 %s HTTP %d", endpoint, resp.StatusCode)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	var head struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil, fmt.Errorf("cloud115 %s 响应非 JSON: %w", endpoint, err)
	}
	if !acceptedCodes[head.Code] {
		msg := head.Message
		if msg == "" {
			msg = head.Error
		}
		if strings.Contains(msg, "已达到当前访问上限") {
			return c.handleOpenAPIRateLimited(ctx, priority, bucket, method, endpoint, query, form, userAgent, acceptedCodes, tokenRefreshed, retriesLeft, rateLimitWaited, "OpenAPI 触发访问上限风控")
		}
		return nil, fmt.Errorf("cloud115 %s 业务错误 code=%d msg=%s", endpoint, head.Code, msg)
	}
	// 请求正常成功，重置 OpenAPI 阶梯冷却档位
	c.qos.RecordChannelSuccess("openapi")
	return raw, nil
}

func (c *Client) hasAnyHealthyCookie() bool {
	_, ok := c.pickCookieHealthy()
	return ok
}

func parseAnyInt64(v any) int64 {
	switch t := v.(type) {
	case float64:
		return int64(t)
	case int64:
		return t
	case int:
		return int64(t)
	case json.Number:
		n, _ := t.Int64()
		return n
	case string:
		var n int64
		for i := 0; i < len(t); i++ {
			if t[i] < '0' || t[i] > '9' {
				return 0
			}
			n = n*10 + int64(t[i]-'0')
		}
		return n
	default:
		return 0
	}
}
