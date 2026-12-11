package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
)

const passwordUpdatedAtConfigKey = "__password_updated_at__"

// MFARequiredError 表示密码验证已通过，但账号开启了二次验证需补充 OTP 或 Passkey。
type MFARequiredError struct {
	Methods []string
}

func (e *MFARequiredError) Error() string { return "需要二次验证" }

// Service 编排认证、会话校验、密码吊销、MFA、防爆破与超管免锁死保护。
type Service struct {
	cfg      *config.BootstrapConfig
	db       *db.DB
	logMgr   *logging.Manager
	hooks    domain.PluginHookInvoker
	siteAuth domain.SiteAuthProvider

	RateLimiter       *RateLimiter
	OTPChallenges     *OTPChallengeStore
	PasskeyChallenges *PasskeyChallengeStore

	revokedMu sync.RWMutex
	revokedAt map[int64]float64
}

// NewService 创建认证服务（hooks 与 siteAuth 允许为 nil，按需装配）。
func NewService(
	cfg *config.BootstrapConfig,
	database *db.DB,
	logMgr *logging.Manager,
	hooks domain.PluginHookInvoker,
	siteAuth domain.SiteAuthProvider,
) *Service {
	return &Service{
		cfg:               cfg,
		db:                database,
		logMgr:            logMgr,
		hooks:             hooks,
		siteAuth:          siteAuth,
		RateLimiter:       NewRateLimiter(5*time.Minute, 8, 25),
		OTPChallenges:     NewOTPChallengeStore(5 * time.Minute),
		PasskeyChallenges: NewPasskeyChallengeStore(5 * time.Minute),
		revokedAt:         make(map[int64]float64),
	}
}

// SetPluginHooks 允许主入口在插件宿主就绪后注入 auth.intercept 钩子。
func (s *Service) SetPluginHooks(hooks domain.PluginHookInvoker) {
	s.hooks = hooks
}

// SetSiteAuthProvider 允许主入口在索引器就绪后注入站点认证等级提供方。
func (s *Service) SetSiteAuthProvider(p domain.SiteAuthProvider) {
	s.siteAuth = p
}

// CurrentAuthLevel 返回当前站点认证等级（未挂载站点提供方时默认返回 1）。
func (s *Service) CurrentAuthLevel(ctx context.Context) int {
	if s.siteAuth != nil {
		return s.siteAuth.AuthLevel(ctx)
	}
	return 1
}

// EnsureDefaultAdmin 当数据库尚无任何用户时，初始化默认超级管理员账号。
// 严禁在日志中打印明文密码：若未显式设置 SUPERUSER_PASSWORD，生成的随机初始密码仅写入 0600 本地引导提示文件。
func (s *Service) EnsureDefaultAdmin(ctx context.Context) error {
	count, err := s.db.CountUsers(ctx)
	if err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	username := strings.TrimSpace(s.cfg.Superuser)
	if username == "" {
		username = "admin"
	}
	plain := strings.TrimSpace(s.cfg.SuperuserPassword)
	generated := false
	if plain == "" {
		buf := make([]byte, 12)
		_, _ = rand.Read(buf)
		plain = "Mp1!" + base64.RawURLEncoding.EncodeToString(buf)
		generated = true
	}
	hashed, err := HashPassword(plain)
	if err != nil {
		return err
	}
	_, err = s.db.CreateUser(ctx, &db.User{
		Name:           username,
		HashedPassword: hashed,
		IsActive:       true,
		IsSuperuser:    true,
		Settings:       map[string]any{},
	})
	if err != nil {
		return err
	}
	if generated && s.cfg.ConfigDir != "" {
		hintFile := filepath.Join(s.cfg.ConfigDir, ".initial_admin_password")
		_ = os.WriteFile(hintFile, []byte(plain+"\n"), 0o600)
		if s.logMgr != nil {
			s.logMgr.Logger(domain.ScopeSystem).InfoContext(ctx, "首次初始化默认超管账号完成，初始随机密码已写入 0600 本地引导文件（请登录后立即修改密码并删除该文件）",
				"superuser", username,
				"hint_file", hintFile,
			)
		}
	}
	return nil
}

// Authenticate 执行用户名/密码/MFA 全流程认证，并在非超管场景下触发外挂 auth.intercept Hook。
// 架构铁律第 10 条：is_superuser == true 自动绕过 auth.intercept，防止超管被外挂插件锁死。
func (s *Service) Authenticate(ctx context.Context, username, password, mfaCode, clientIP string) (*db.User, error) {
	user, err := s.db.GetUserByName(ctx, strings.TrimSpace(username))
	if err != nil {
		return nil, err
	}
	if user == nil || !user.IsActive {
		return nil, errors.New("用户名或密码错误")
	}
	if !VerifyPassword(password, user.HashedPassword) {
		return nil, errors.New("用户名或密码错误")
	}

	// 外挂插件 auth.intercept 拦截（本地超管强制免锁死豁免！）
	if !user.IsSuperuser && s.hooks != nil {
		dec := s.hooks.InvokeAuthIntercept(ctx, user.Name, user.IsSuperuser, clientIP, nil)
		if !dec.Allow && !dec.TimedOut {
			reason := strings.TrimSpace(dec.Reason)
			if reason == "" {
				reason = "登录被插件拦截"
			}
			return nil, errors.New(reason)
		}
	}

	// 只有密码校验通过后才返回 MFA 需求，防止枚举账号安全配置
	if user.IsOTP {
		methods := []string{"otp"}
		if pks, err := s.db.ListPassKeysByUserID(ctx, user.ID); err == nil && len(pks) > 0 {
			methods = append(methods, "passkey")
		}
		if strings.TrimSpace(mfaCode) == "" {
			return nil, &MFARequiredError{Methods: methods}
		}
		if !VerifyTOTP(user.OTPSecret, mfaCode, time.Now().UTC()) {
			return nil, &MFARequiredError{Methods: methods}
		}
	}

	return user, nil
}

// ValidateToken 解码 JWT 并回查数据库验证用户活跃态、改密指纹/时间戳吊销边界与 canonical admin 权限。
func (s *Service) ValidateToken(ctx context.Context, tokenStr string, purpose string, requireAdmin bool) (*TokenPayload, *db.User, error) {
	payload, err := s.DecodeToken(tokenStr, purpose)
	if err != nil {
		return nil, nil, err
	}
	user, err := s.db.GetUserByID(ctx, payload.Sub)
	if err != nil {
		return nil, nil, ErrInvalidToken
	}
	if user == nil || !user.IsActive {
		return nil, nil, ErrUserInactive
	}
	if payload.Username != "" && user.Name != payload.Username {
		return nil, nil, ErrInvalidToken
	}

	// 密码版本指纹校验（兼容新令牌 pwd_ver 与旧令牌 __password_updated_at__ 吊销）
	if payload.PwdVer != "" {
		currentFP := ComputePasswordFingerprint(s.cfg.SecretKey, user.HashedPassword)
		if currentFP == "" || subtle.ConstantTimeCompare([]byte(payload.PwdVer), []byte(currentFP)) != 1 {
			return nil, nil, ErrTokenRevoked
		}
	} else {
		if revokedBefore, ok := s.getUserRevokedBefore(ctx, user.ID, user.Name); ok {
			if float64(payload.IssuedAt) < revokedBefore {
				return nil, nil, ErrTokenRevoked
			}
		}
	}

	isCanonicalAdmin := user.IsSuperuser && user.Name == s.cfg.Superuser
	if requireAdmin && !isCanonicalAdmin {
		return nil, nil, ErrForbiddenAdmin
	}

	payload.Username = user.Name
	payload.SuperUser = isCanonicalAdmin
	return payload, user, nil
}

// RevokeUserTokens 记录用户改密吊销时间戳（内存缓存 + userconfig.__password_updated_at__ 持久化）。
func (s *Service) RevokeUserTokens(ctx context.Context, userID int64, username string) float64 {
	ts := float64(time.Now().UTC().UnixNano()) / 1e9
	s.revokedMu.Lock()
	s.revokedAt[userID] = ts
	s.revokedMu.Unlock()
	if username != "" {
		_ = s.db.SetUserConfig(ctx, username, passwordUpdatedAtConfigKey, ts)
	}
	return ts
}

func (s *Service) getUserRevokedBefore(ctx context.Context, userID int64, username string) (float64, bool) {
	s.revokedMu.RLock()
	ts, ok := s.revokedAt[userID]
	s.revokedMu.RUnlock()
	if ok {
		return ts, true
	}
	if username != "" {
		if raw, found, err := s.db.GetUserConfig(ctx, username, passwordUpdatedAtConfigKey); err == nil && found && raw != nil {
			if parsed, ok := toFloat64(raw); ok {
				s.revokedMu.Lock()
				s.revokedAt[userID] = parsed
				s.revokedMu.Unlock()
				return parsed, true
			}
		}
	}
	return 0, false
}

func toFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int64:
		return float64(x), true
	case int:
		return float64(x), true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	default:
		return 0, false
	}
}

// VerifyAPIToken 常时间比对系统全局 API_TOKEN（严格拒绝 mpm_ 个人 MCP 令牌）。
func (s *Service) VerifyAPIToken(raw string) bool {
	tok := strings.TrimSpace(raw)
	if tok == "" || strings.HasPrefix(tok, "mpm_") || s.cfg.APIToken == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(tok), []byte(s.cfg.APIToken)) == 1
}

// SuperuserPayload 构建供受信全局 API_TOKEN 使用的管理员载荷。
func (s *Service) SuperuserPayload(ctx context.Context) (*TokenPayload, *db.User, error) {
	user, err := s.db.GetUserByName(ctx, s.cfg.Superuser)
	if err != nil || user == nil || !user.IsSuperuser {
		return nil, nil, fmt.Errorf("%w: 未找到超级管理员", ErrForbiddenAdmin)
	}
	return &TokenPayload{
		Sub:       user.ID,
		Username:  user.Name,
		SuperUser: true,
		Level:     s.CurrentAuthLevel(ctx),
		Purpose:   PurposeAuthentication,
	}, user, nil
}

// IsPersonalMCPToken 判断令牌是否为个人 MCP 令牌（mpm_ 前缀，严禁用于普通 REST 接口）。
func IsPersonalMCPToken(raw string) bool {
	return strings.HasPrefix(strings.TrimSpace(raw), "mpm_")
}
