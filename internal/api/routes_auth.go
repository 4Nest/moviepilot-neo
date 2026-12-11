package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/auth"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func (s *Server) registerAuthRoutes() {
	s.mux.HandleFunc("POST /api/v1/login/access-token", s.handleLoginAccessToken)
	s.mux.HandleFunc("GET /api/v1/login/wallpaper", s.handleLoginWallpaper)
	s.mux.HandleFunc("GET /api/v1/login/wallpapers", s.handleLoginWallpapers)
	s.mux.HandleFunc("GET /api/v1/auth/providers", s.handleAuthProviders)
}

func (s *Server) handleLoginAccessToken(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var username, password, otpPassword string

	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/json") {
		var body struct {
			Username    string `json:"username"`
			Password    string `json:"password"`
			OTPPassword string `json:"otp_password"`
		}
		if err := decodeJSONBody(r, &body); err != nil {
			writeDetailError(w, http.StatusBadRequest, "无效的登录请求体")
			return
		}
		username = body.Username
		password = body.Password
		otpPassword = body.OTPPassword
	} else {
		_ = r.ParseMultipartForm(1 << 20)
		_ = r.ParseForm()
		username = r.FormValue("username")
		password = r.FormValue("password")
		otpPassword = r.FormValue("otp_password")
	}

	clientIP := clientIPFromRequest(r)
	if allowed, retryAfter := s.deps.Auth.RateLimiter.Check("login", clientIP, username); !allowed {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		writeDetailError(w, http.StatusTooManyRequests, "尝试过于频繁，请稍后再试")
		return
	}

	user, err := s.deps.Auth.Authenticate(ctx, username, password, otpPassword, clientIP)
	if err != nil {
		var mfaErr *auth.MFARequiredError
		if errors.As(err, &mfaErr) {
			if strings.TrimSpace(otpPassword) != "" {
				s.deps.Auth.RateLimiter.RecordFailure("login", clientIP, username)
			}
			w.Header().Set("X-MFA-Required", "true")
			writeJSON(w, http.StatusUnauthorized, map[string]any{
				"success":     false,
				"detail":      "需要二次验证",
				"mfa_methods": mfaErr.Methods,
				"data":        map[string]any{"mfa_methods": mfaErr.Methods},
			})
			return
		}
		s.deps.Auth.RateLimiter.RecordFailure("login", clientIP, username)
		if s.deps.Logs != nil {
			s.deps.Logs.Logger(domain.ScopeSystem).WarnContext(ctx, "用户登录认证失败", "username", username, "client_ip", clientIP)
		}
		writeDetailError(w, http.StatusUnauthorized, "用户名或密码错误")
		return
	}

	s.deps.Auth.RateLimiter.RecordSuccess("login", username)
	level := s.deps.Auth.CurrentAuthLevel(ctx)

	showWizard := false
	if s.deps.DB != nil && s.deps.Config != nil {
		wizardDone, found, _ := s.deps.DB.GetConfig(ctx, "SetupWizardState")
		advMode := s.deps.Config.GetBool(ctx, "ADVANCED_MODE", false)
		showWizard = (!found || wizardDone == nil || wizardDone == false) && !advMode
	}

	pwdVer := auth.ComputePasswordFingerprint(s.deps.Config.Bootstrap.SecretKey, user.HashedPassword)
	ttl := time.Duration(s.deps.Config.Bootstrap.AccessTokenExpireMinutes) * time.Minute
	accessToken, err := s.deps.Auth.CreateToken(
		user.ID,
		user.Name,
		user.IsSuperuser,
		level,
		auth.PurposeAuthentication,
		pwdVer,
		ttl,
	)
	if err != nil {
		writeDetailError(w, http.StatusInternalServerError, "签发令牌失败")
		return
	}

	s.deps.Auth.SetOrRefreshResourceCookie(r, w, &auth.TokenPayload{
		Sub:       user.ID,
		Username:  user.Name,
		SuperUser: user.IsSuperuser,
		Level:     level,
		Purpose:   auth.PurposeAuthentication,
		PwdVer:    pwdVer,
	}, pwdVer)

	if s.deps.Logs != nil {
		s.deps.Logs.Logger(domain.ScopeSystem).InfoContext(ctx, "用户登录成功", "username", user.Name, "client_ip", clientIP)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": accessToken,
		"token_type":   "bearer",
		"user_id":      user.ID,
		"user_name":    user.Name,
		"super_user":   user.IsSuperuser,
		"avatar":       user.Avatar,
		"level":        level,
		"wizard":       showWizard,
	})
}

func (s *Server) handleLoginWallpaper(w http.ResponseWriter, r *http.Request) {
	urlStr := ""
	if s.deps.Config != nil {
		urlStr = sanitizePublicURL(s.deps.Config.GetString(r.Context(), "CUSTOMIZE_WALLPAPER_API_URL", ""))
	}
	if urlStr != "" {
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Data: urlStr})
		return
	}
	writeJSON(w, http.StatusOK, APIResponse{Success: false})
}

func (s *Server) handleLoginWallpapers(w http.ResponseWriter, r *http.Request) {
	list := []string{}
	if s.deps.Config != nil {
		if u := sanitizePublicURL(s.deps.Config.GetString(r.Context(), "CUSTOMIZE_WALLPAPER_API_URL", "")); u != "" {
			list = append(list, u)
		}
	}
	writeJSON(w, http.StatusOK, list)
}

func sanitizePublicURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	lower := strings.ToLower(trimmed)
	// 防止把含 api_key / token 的内部媒体服海报地址泄漏到匿名登录页
	for _, secretParam := range []string{"api_key=", "apikey=", "token=", "x-emby-token="} {
		if strings.Contains(lower, secretParam) {
			return ""
		}
	}
	return trimmed
}

func (s *Server) handleAuthProviders(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	hasPasskey := false
	if s.deps.DB != nil && s.deps.Config != nil && s.deps.Config.Bootstrap != nil {
		if admin, err := s.deps.DB.GetUserByName(ctx, s.deps.Config.Bootstrap.Superuser); err == nil && admin != nil {
			if list, err := s.deps.DB.ListPassKeysByUserID(ctx, admin.ID); err == nil && len(list) > 0 {
				hasPasskey = true
			}
		}
	}
	providers := make([]map[string]any, 0, 1)
	if hasPasskey {
		providers = append(providers, map[string]any{
			"id":      "system:passkey",
			"type":    "system",
			"method":  "passkey",
			"name":    "通行密钥",
			"icon":    "material-symbols:passkey",
			"enabled": true,
		})
	}
	writeJSON(w, http.StatusOK, providers)
}
