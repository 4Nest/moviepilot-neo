package mcp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

const (
	// PersonalKeyPrefix 个人 MCP 令牌固定前缀。
	PersonalKeyPrefix = "mpm_"
	// LastUsedThrottle 更新 last_used_at 的节流间隔（避免高频调用造成数据库写锁争用）。
	LastUsedThrottle = 60 * time.Second
)

var (
	// ErrPersonalKeyInQuery 严禁通过 URL query 传递 mpm_ 个人 MCP 令牌。
	ErrPersonalKeyInQuery = errors.New("个人 MCP 密钥仅支持通过 X-API-KEY 或 Authorization 请求头传递，禁止放入 URL 参数")
	// ErrPersonalKeyInvalid 个人 MCP 密钥无效、已过期、账号停用或身份不匹配。
	ErrPersonalKeyInvalid = errors.New("个人 MCP 密钥无效、已过期或账号已停用")
	// ErrUnauthorized 未认证或全局 API_TOKEN 校验失败。
	ErrUnauthorized = errors.New("认证失败：请提供有效的 X-API-KEY 或 Bearer API_TOKEN")
)

// IsPersonalMCPKey 判断凭据字符串是否为个人 MCP 令牌格式（mpm_ 前缀）。
func IsPersonalMCPKey(raw string) bool {
	return strings.HasPrefix(strings.TrimSpace(raw), PersonalKeyPrefix)
}

// HashPersonalKey 计算个人 MCP 令牌的 SHA-256 十六进制摘要（绝不存储明文）。
func HashPersonalKey(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// GeneratePersonalKey 生成一把高熵个人 MCP 令牌（格式：mpm_<key_id>.<secret>），
// 返回 keyID、脱敏前缀、一次性明文以及用于入库的 SHA-256 哈希摘要。
func GeneratePersonalKey() (keyID, keyPrefix, plaintext, keyHash string, err error) {
	idBuf := make([]byte, 16)
	if _, err = rand.Read(idBuf); err != nil {
		return "", "", "", "", err
	}
	secBuf := make([]byte, 32)
	if _, err = rand.Read(secBuf); err != nil {
		return "", "", "", "", err
	}
	keyID = hex.EncodeToString(idBuf)
	secretPart := base64.RawURLEncoding.EncodeToString(secBuf)
	plaintext = fmt.Sprintf("%s%s.%s", PersonalKeyPrefix, keyID, secretPart)
	keyPrefix = fmt.Sprintf("%s%s...", PersonalKeyPrefix, keyID[:8])
	keyHash = HashPersonalKey(plaintext)
	return keyID, keyPrefix, plaintext, keyHash, nil
}

// PersonalKeyAuthRecord 包含从 KeyStore 实时查出的密钥记录与对应用户实时状态快照。
type PersonalKeyAuthRecord struct {
	KeyID             string
	KeyHash           string
	KeyPrefix         string
	Name              string
	OwnerIdentity     string
	CreatedAt         time.Time
	ExpiresAt         *time.Time
	LastUsedAt        *time.Time
	UserID            int64
	Username          string
	UserActive        bool
	UserSuperuser     bool
	UserOwnerIdentity string
}

// KeyStore 抽象个人 MCP 令牌的实时存储查询接口（由 L1/L4 数据库层实现注入）。
type KeyStore interface {
	LookupByHash(ctx context.Context, keyHash string) (*PersonalKeyAuthRecord, error)
	TouchLastUsed(ctx context.Context, keyID string, usedAt time.Time) error
}

// MemoryKeyStore 线程安全的内存个人令牌存储实现（便于单测与轻量部署）。
type MemoryKeyStore struct {
	mu     sync.RWMutex
	byHash map[string]*PersonalKeyAuthRecord
}

// NewMemoryKeyStore 创建内存 KeyStore。
func NewMemoryKeyStore() *MemoryKeyStore {
	return &MemoryKeyStore{byHash: make(map[string]*PersonalKeyAuthRecord)}
}

// Put 写入或更新一条个人密钥记录（按 KeyHash 索引）。
func (s *MemoryKeyStore) Put(rec *PersonalKeyAuthRecord) {
	if rec == nil || rec.KeyHash == "" {
		return
	}
	cp := *rec
	s.mu.Lock()
	s.byHash[rec.KeyHash] = &cp
	s.mu.Unlock()
}

// Revoke 按 KeyID 吊销内存中的个人密钥。
func (s *MemoryKeyStore) Revoke(keyID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for hash, rec := range s.byHash {
		if rec.KeyID == keyID {
			delete(s.byHash, hash)
			return true
		}
	}
	return false
}

// LookupByHash 按 SHA-256 摘要查询密钥与用户快照。
func (s *MemoryKeyStore) LookupByHash(_ context.Context, keyHash string) (*PersonalKeyAuthRecord, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, ok := s.byHash[keyHash]
	if !ok {
		return nil, nil
	}
	cp := *rec
	return &cp, nil
}

// TouchLastUsed 更新内存记录的最近使用时间。
func (s *MemoryKeyStore) TouchLastUsed(_ context.Context, keyID string, usedAt time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rec := range s.byHash {
		if rec.KeyID == keyID {
			t := usedAt
			rec.LastUsedAt = &t
			return nil
		}
	}
	return nil
}

// AuthConfig 配置 MCP 实时鉴权器。
type AuthConfig struct {
	APITokenProvider func() string
	Superuser        string
	KeyStore         KeyStore
	Clock            func() time.Time
}

// Authenticator 实现 MCP 2.0 实时鉴权：支持 mpm_ 个人令牌（仅 Header、SHA-256 常时间比较、实时权限）与向后兼容全局 API_TOKEN。
type Authenticator struct {
	apiTokenFn func() string
	superuser  string
	keyStore   KeyStore
	clock      func() time.Time
}

// NewAuthenticator 创建 MCP 实时鉴权器。
func NewAuthenticator(cfg AuthConfig) *Authenticator {
	su := strings.TrimSpace(cfg.Superuser)
	if su == "" {
		su = "admin"
	}
	clk := cfg.Clock
	if clk == nil {
		clk = time.Now
	}
	return &Authenticator{
		apiTokenFn: cfg.APITokenProvider,
		superuser:  su,
		keyStore:   cfg.KeyStore,
		clock:      clk,
	}
}

// Authenticate 校验单个 HTTP 请求并返回实时鉴权主体；认证失败返回明确错误（映射 HTTP 401）。
func (a *Authenticator) Authenticate(r *http.Request) (*Principal, error) {
	headerCandidate := strings.TrimSpace(r.Header.Get("X-API-KEY"))
	if headerCandidate == "" {
		authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
		if len(authHeader) >= 7 && strings.EqualFold(authHeader[:7], "bearer ") {
			headerCandidate = strings.TrimSpace(authHeader[7:])
		}
	}
	q := r.URL.Query()
	queryAPIKey := strings.TrimSpace(q.Get("apikey"))
	queryToken := strings.TrimSpace(q.Get("token"))

	// 安全铁律：严禁通过 URL 查询参数传递个人 mpm_ 令牌（防止泄露至代理/访问日志）
	if IsPersonalMCPKey(queryAPIKey) || IsPersonalMCPKey(queryToken) {
		return nil, ErrPersonalKeyInQuery
	}

	// 1. 个人 MCP 密钥分支（mpm_<key_id>.<secret>）
	if IsPersonalMCPKey(headerCandidate) {
		return a.authenticatePersonalKey(r.Context(), headerCandidate)
	}

	// 2. 向后兼容全局 API_TOKEN（管理员级权限，支持 X-API-KEY / Bearer / ?apikey=）
	candidate := headerCandidate
	if candidate == "" {
		candidate = queryAPIKey
	}
	expected := ""
	if a.apiTokenFn != nil {
		expected = strings.TrimSpace(a.apiTokenFn())
	}
	if expected == "" || candidate == "" {
		return nil, ErrUnauthorized
	}
	if subtle.ConstantTimeCompare([]byte(candidate), []byte(expected)) != 1 {
		return nil, ErrUnauthorized
	}
	return &Principal{
		AuthType: "global_api_token",
		IsAdmin:  true,
		Username: a.superuser,
	}, nil
}

func (a *Authenticator) authenticatePersonalKey(ctx context.Context, rawKey string) (*Principal, error) {
	if a.keyStore == nil {
		return nil, ErrPersonalKeyInvalid
	}
	body := strings.TrimPrefix(rawKey, PersonalKeyPrefix)
	keyIDPart, secretPart, hasDot := strings.Cut(body, ".")
	if !hasDot || keyIDPart == "" || secretPart == "" {
		return nil, ErrPersonalKeyInvalid
	}

	digest := HashPersonalKey(rawKey)
	rec, err := a.keyStore.LookupByHash(ctx, digest)
	if err != nil || rec == nil {
		return nil, ErrPersonalKeyInvalid
	}
	// 强制常时间比对哈希摘要与 key_id
	if subtle.ConstantTimeCompare([]byte(rec.KeyHash), []byte(digest)) != 1 {
		return nil, ErrPersonalKeyInvalid
	}
	if subtle.ConstantTimeCompare([]byte(rec.KeyID), []byte(keyIDPart)) != 1 {
		return nil, ErrPersonalKeyInvalid
	}

	now := a.clock().UTC()
	if rec.ExpiresAt != nil && !rec.ExpiresAt.UTC().After(now) {
		return nil, ErrPersonalKeyInvalid
	}
	if !rec.UserActive {
		return nil, ErrPersonalKeyInvalid
	}
	if rec.OwnerIdentity != "" && rec.UserOwnerIdentity != "" &&
		subtle.ConstantTimeCompare([]byte(rec.OwnerIdentity), []byte(rec.UserOwnerIdentity)) != 1 {
		return nil, ErrPersonalKeyInvalid
	}

	// 60 秒节流刷新最近使用时间
	if rec.LastUsedAt == nil || now.Sub(rec.LastUsedAt.UTC()) >= LastUsedThrottle {
		_ = a.keyStore.TouchLastUsed(ctx, rec.KeyID, now)
	}

	// 实时判定 canonical admin：必须同时满足活跃、超级管理员且用户名等于配置的 SUPERUSER
	isCanonicalAdmin := rec.UserActive && rec.UserSuperuser && rec.Username == a.superuser

	return &Principal{
		AuthType: "personal_mcp_key",
		IsAdmin:  isCanonicalAdmin,
		Username: rec.Username,
		UserID:   rec.UserID,
		KeyID:    rec.KeyID,
	}, nil
}

// ==================== 普通 REST 403 硬隔离中间件 ====================

// RejectPersonalMCPKeyOnREST 拦截任何携带 mpm_ 个人 MCP 令牌（Header 或 Query）访问普通 REST API 的请求，
// 除 /api/v1/mcp 及其子路径外一律硬拦截返回 HTTP 403 Forbidden！
func RejectPersonalMCPKeyOnREST(next http.Handler) http.Handler {
	return RejectPersonalMCPKeyOnRESTWithExemptPrefixes(next, "/api/v1/mcp")
}

// RestGuardMiddleware 是 RejectPersonalMCPKeyOnREST 的语义化别名，方便 L4 internal/api 挂载。
func RestGuardMiddleware(next http.Handler) http.Handler {
	return RejectPersonalMCPKeyOnREST(next)
}

// RejectPersonalMCPKeyOnRESTWithExemptPrefixes 允许自定义豁免的 MCP 挂载前缀（默认 /api/v1/mcp）。
func RejectPersonalMCPKeyOnRESTWithExemptPrefixes(next http.Handler, exemptPrefixes ...string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isMCPPath(r.URL.Path, exemptPrefixes) && requestCarriesPersonalMCPKey(r) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"detail":  "个人 MCP 密钥仅可用于 MCP 端点，禁止访问普通 REST API",
				"success": false,
				"message": "Forbidden: personal MCP key (mpm_) is not allowed on REST endpoints",
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

func isMCPPath(p string, prefixes []string) bool {
	for _, pref := range prefixes {
		clean := strings.TrimSuffix(pref, "/")
		if p == clean || strings.HasPrefix(p, clean+"/") {
			return true
		}
	}
	return false
}

func requestCarriesPersonalMCPKey(r *http.Request) bool {
	if IsPersonalMCPKey(r.Header.Get("X-API-KEY")) {
		return true
	}
	authHeader := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(authHeader) >= 7 && strings.EqualFold(authHeader[:7], "bearer ") {
		if IsPersonalMCPKey(strings.TrimSpace(authHeader[7:])) {
			return true
		}
	}
	q := r.URL.Query()
	if IsPersonalMCPKey(q.Get("apikey")) || IsPersonalMCPKey(q.Get("token")) {
		return true
	}
	return false
}
