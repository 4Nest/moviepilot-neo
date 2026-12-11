package auth_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/auth"
	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

type blockingHook struct {
	called bool
}

func (h *blockingHook) InvokeAuthIntercept(_ context.Context, _ string, _ bool, _ string, _ map[string]any) domain.HookDecision {
	h.called = true
	return domain.HookDecision{Allow: false, Reason: "插件拒绝普通用户登录"}
}

func (h *blockingHook) InvokeSubscribeIntercept(_ context.Context, _ string, _ bool, _ map[string]any) domain.HookDecision {
	return domain.HookDecision{Allow: true}
}

func TestAuthBcryptJWTPwdVerSuperuserBypassTOTPAndRateLimit(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	d, err := db.Open(ctx, db.Config{Type: "sqlite", SQLitePath: filepath.Join(tmpDir, "user.db"), WALEnable: true})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	cfg := &config.BootstrapConfig{
		ProjectName:                      "MoviePilot",
		ConfigDir:                        tmpDir,
		SecretKey:                        "test_secret_key_for_hs256_compat",
		ResourceSecretKey:                "test_resource_secret_key_compat",
		APIToken:                         "global_api_token_123456",
		Superuser:                        "admin",
		SuperuserPassword:                "Admin@2026!",
		AccessTokenExpireMinutes:         60,
		ResourceAccessTokenExpireSeconds: 1800,
	}

	hook := &blockingHook{}
	svc := auth.NewService(cfg, d, nil, hook, nil)
	if err := svc.EnsureDefaultAdmin(ctx); err != nil {
		t.Fatal(err)
	}

	// 1. 验证 $2b$ bcrypt 前缀与校验
	adminUser, err := d.GetUserByName(ctx, "admin")
	if err != nil || adminUser == nil {
		t.Fatalf("未初始化默认管理员: %v", err)
	}
	if !strings.HasPrefix(adminUser.HashedPassword, "$2b$") {
		t.Fatalf("密码哈希应使用 $2b$ 前缀兼容存量，实际=%q", adminUser.HashedPassword)
	}
	if !auth.VerifyPassword("Admin@2026!", adminUser.HashedPassword) {
		t.Fatalf("bcrypt 密码校验失败")
	}

	// 2. 验证超管强制绕过 auth.intercept 防锁死
	authed, err := svc.Authenticate(ctx, "admin", "Admin@2026!", "", "127.0.0.1")
	if err != nil || authed == nil {
		t.Fatalf("超管不应被插件 Hook 拦截: %v", err)
	}
	if hook.called {
		t.Fatalf("超管登录应完全跳过 auth.intercept Hook")
	}

	// 3. 普通用户应受 auth.intercept Hook 拦截
	normalHash, _ := auth.HashPassword("User@2026!")
	_, err = d.CreateUser(ctx, &db.User{Name: "bob", HashedPassword: normalHash, IsActive: true, IsSuperuser: false})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate(ctx, "bob", "User@2026!", "", "127.0.0.1"); err == nil || !hook.called {
		t.Fatalf("普通用户应被插件 Hook 拦截: err=%v called=%v", err, hook.called)
	}

	// 4. 验证 HS256 JWT + pwd_ver 指纹改密即吊销 + Resource Cookie 签发
	pwdVer := auth.ComputePasswordFingerprint(cfg.SecretKey, adminUser.HashedPassword)
	if len(pwdVer) != 16 {
		t.Fatalf("pwd_ver 必须为 16 位十六进制指纹，实际=%q", pwdVer)
	}
	jwtTok, err := svc.CreateToken(adminUser.ID, adminUser.Name, true, 2, auth.PurposeAuthentication, pwdVer, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	payload, _, err := svc.ValidateToken(ctx, jwtTok, auth.PurposeAuthentication, true)
	if err != nil || payload.Username != "admin" || !payload.SuperUser {
		t.Fatalf("JWT 校验失败: payload=%+v err=%v", payload, err)
	}

	// 模拟签发 MoviePilot resource Cookie
	req := httptest.NewRequest(http.MethodGet, "https://mp.local/api/v1/user/current", nil)
	rec := httptest.NewRecorder()
	svc.SetOrRefreshResourceCookie(req, rec, payload, pwdVer)
	cookies := rec.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != "MoviePilot" || !cookies[0].HttpOnly || !cookies[0].Secure {
		t.Fatalf("Resource Cookie 签发不符合安全规范: %+v", cookies)
	}
	if _, _, err := svc.ValidateToken(ctx, cookies[0].Value, auth.PurposeResource, true); err != nil {
		t.Fatalf("Resource Cookie 校验失败: %v", err)
	}

	// 改密后旧 JWT 立即失效
	newHash, _ := auth.HashPassword("NewAdmin@2026!")
	_ = d.UpdateUserProfile(ctx, adminUser.ID, nil, &newHash, nil, nil)
	svc.RevokeUserTokens(ctx, adminUser.ID, adminUser.Name)
	if _, _, err := svc.ValidateToken(ctx, jwtTok, auth.PurposeAuthentication, true); err == nil {
		t.Fatalf("改密后旧 JWT 必须立即失效")
	}

	// 5. 验证 TOTP 生成与校验
	secret, uri, err := auth.GenerateOTPSecret("admin", "MoviePilot")
	if err != nil || !strings.HasPrefix(uri, "otpauth://totp/") {
		t.Fatalf("TOTP 生成异常: uri=%q err=%v", uri, err)
	}
	code, err := auth.ComputeTOTP(secret, time.Now().UTC())
	if err != nil || !auth.VerifyTOTP(secret, code, time.Now().UTC()) {
		t.Fatalf("TOTP 校验失败: code=%q err=%v", code, err)
	}

	// 6. 验证防爆破限流器与 mpm_ 拒绝
	if svc.VerifyAPIToken("mpm_personal_token_001") {
		t.Fatalf("VerifyAPIToken 严禁放行 mpm_ 个人 MCP 令牌")
	}
	for i := 0; i < 8; i++ {
		svc.RateLimiter.RecordFailure("login", "10.0.0.9", "victim")
	}
	if ok, wait := svc.RateLimiter.Check("login", "10.0.0.9", "victim"); ok || wait <= 0 {
		t.Fatalf("连续 8 次失败后账号应触发限流: ok=%v wait=%d", ok, wait)
	}
}
