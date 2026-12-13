package api

import (
	"bufio"
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/auth"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
)

type detailErrorRecorder interface {
	SetErrorDetail(detail string)
}

type apiStatusObserverWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
	errDetail   string
}

func (w *apiStatusObserverWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.status = code
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *apiStatusObserverWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.status = http.StatusOK
		w.wroteHeader = true
	}
	return w.ResponseWriter.Write(p)
}

func (w *apiStatusObserverWriter) SetErrorDetail(detail string) {
	w.errDetail = strings.TrimSpace(detail)
}

func (w *apiStatusObserverWriter) Flush() {
	if fl, ok := w.ResponseWriter.(http.Flusher); ok {
		fl.Flush()
	}
}

func (w *apiStatusObserverWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if hj, ok := w.ResponseWriter.(http.Hijacker); ok {
		return hj.Hijack()
	}
	return nil, nil, errors.New("http.Hijacker unsupported")
}

func (w *apiStatusObserverWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func recordResponseErrorDetail(w http.ResponseWriter, detail string) {
	cur := w
	for cur != nil {
		if rec, ok := cur.(detailErrorRecorder); ok {
			rec.SetErrorDetail(detail)
			return
		}
		u, ok := cur.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return
		}
		cur = u.Unwrap()
	}
}

type authCtxKey int

const (
	ctxKeyPrincipal authCtxKey = iota + 1
)

// Principal 描述已通过鉴权的请求上下文主体（JWT 交互会话、Resource Cookie 或全局 API_TOKEN）。
type Principal struct {
	Payload     *auth.TokenPayload
	User        *db.User
	AuthMethod  string // jwt | resource_cookie | api_token
	Interactive bool
}

// PrincipalFromContext 从请求上下文读取当前已认证主体。
func PrincipalFromContext(ctx context.Context) (*Principal, bool) {
	p, ok := ctx.Value(ctxKeyPrincipal).(*Principal)
	return p, ok && p != nil
}

func (s *Server) traceAndRecoverMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		startAt := time.Now()
		traceID := strings.TrimSpace(r.Header.Get("X-Trace-ID"))
		if traceID == "" || len(traceID) > 64 {
			traceID = logging.NewTraceID()
		}
		ctx := logging.WithTraceID(r.Context(), traceID)
		ctx = logging.WithSpanStart(ctx, startAt)
		w.Header().Set("X-Trace-ID", traceID)

		obs := &apiStatusObserverWriter{ResponseWriter: w, status: http.StatusOK}

		defer func() {
			if rec := recover(); rec != nil {
				if s.deps.Logs != nil {
					s.deps.Logs.Logger(domain.ScopeSystem).ErrorContext(ctx, "HTTP 请求触发未捕获 panic",
						"method", r.Method,
						"path", r.URL.Path,
						"panic", rec,
					)
				}
				writeDetailError(obs, http.StatusInternalServerError, "服务器内部错误")
				return
			}
			// 统一记录 /api/ 端点的 400/403/422 与 5xx 失败日志，杜绝“前端弹出报错但日志中心一片空白”
			if s.deps.Logs != nil && strings.HasPrefix(r.URL.Path, "/api/") {
				st := obs.status
				spanMs := time.Since(startAt).Milliseconds()
				switch {
				case st >= 500:
					s.deps.Logs.Logger(domain.ScopeSystem).ErrorContext(ctx, "API 请求异常",
						"method", r.Method,
						"path", r.URL.Path,
						"status", st,
						"detail", obs.errDetail,
						"span_ms", spanMs,
					)
				case st == http.StatusBadRequest || st == http.StatusUnprocessableEntity || st == http.StatusForbidden:
					s.deps.Logs.Logger(domain.ScopeSystem).WarnContext(ctx, "API 请求被拒",
						"method", r.Method,
						"path", r.URL.Path,
						"status", st,
						"detail", obs.errDetail,
						"span_ms", spanMs,
					)
				}
			}
		}()

		next.ServeHTTP(obs, r.WithContext(ctx))
	})
}

func (s *Server) corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-API-KEY, X-Trace-ID, Last-Event-ID")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// mcpRESTGuardMiddleware 硬性隔离规则：任何携 mpm_ 个人 MCP 令牌访问非 /api/v1/mcp 路径的普通 REST 请求一律 403！
func (s *Server) mcpRESTGuardMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if !strings.HasPrefix(path, "/api/v1/mcp") && strings.HasPrefix(path, "/api/") {
			candidates := []string{
				extractBearerToken(r),
				r.Header.Get("X-API-KEY"),
				r.URL.Query().Get("apikey"),
				r.URL.Query().Get("token"),
			}
			for _, c := range candidates {
				if auth.IsPersonalMCPToken(c) {
					writeDetailError(w, http.StatusForbidden, "个人 MCP 令牌（mpm_）严禁用于调用普通 REST API")
					return
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

func extractBearerToken(r *http.Request) string {
	raw := strings.TrimSpace(r.Header.Get("Authorization"))
	if len(raw) > 7 && strings.EqualFold(raw[:7], "Bearer ") {
		return strings.TrimSpace(raw[7:])
	}
	return ""
}

func (s *Server) authenticateRequest(w http.ResponseWriter, r *http.Request, requireAdmin bool, requireInteractive bool) (*Principal, int, string) {
	ctx := r.Context()
	bearer := extractBearerToken(r)
	apiKey := strings.TrimSpace(r.Header.Get("X-API-KEY"))
	if apiKey == "" {
		apiKey = strings.TrimSpace(r.URL.Query().Get("apikey"))
	}
	apiToken := strings.TrimSpace(r.URL.Query().Get("token"))

	if bearer != "" {
		payload, user, err := s.deps.Auth.ValidateToken(ctx, bearer, auth.PurposeAuthentication, requireAdmin)
		if err != nil {
			if errors.Is(err, auth.ErrForbiddenAdmin) {
				return nil, http.StatusForbidden, err.Error()
			}
			return nil, http.StatusUnauthorized, err.Error()
		}
		// 交互会话校验通过后自动维护 MoviePilot resource Cookie
		s.deps.Auth.SetOrRefreshResourceCookie(r, w, payload, payload.PwdVer)
		return &Principal{
			Payload:     payload,
			User:        user,
			AuthMethod:  "jwt",
			Interactive: true,
		}, 0, ""
	}

	if apiKey != "" || apiToken != "" {
		if requireInteractive {
			return nil, http.StatusForbidden, "API 令牌无权执行此敏感管理操作，请使用管理员登录会话"
		}
		cand := apiKey
		if cand == "" {
			cand = apiToken
		}
		if !s.deps.Auth.VerifyAPIToken(cand) {
			return nil, http.StatusUnauthorized, "API 令牌校验不通过"
		}
		payload, user, err := s.deps.Auth.SuperuserPayload(ctx)
		if err != nil {
			return nil, http.StatusUnauthorized, err.Error()
		}
		return &Principal{
			Payload:     payload,
			User:        user,
			AuthMethod:  "api_token",
			Interactive: false,
		}, 0, ""
	}

	return nil, http.StatusUnauthorized, "Not authenticated"
}

// RequireUser 要求已通过认证的活跃用户（JWT 或全局 API_TOKEN）。
func (s *Server) RequireUser(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, status, msg := s.authenticateRequest(w, r, false, false)
		if status != 0 {
			if status == http.StatusUnauthorized {
				w.Header().Set("WWW-Authenticate", "Bearer")
			}
			writeDetailError(w, status, msg)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), ctxKeyPrincipal, p)))
	}
}

// RequireInteractiveUser 要求交互式活跃用户 JWT 会话（允许非管理员普通活跃用户操作本人资产，但严禁全局 API_TOKEN 越权）。
func (s *Server) RequireInteractiveUser(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, status, msg := s.authenticateRequest(w, r, false, true)
		if status != 0 {
			if status == http.StatusUnauthorized {
				w.Header().Set("WWW-Authenticate", "Bearer")
			}
			writeDetailError(w, status, msg)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), ctxKeyPrincipal, p)))
	}
}

// RequireAdmin 要求管理员权限（JWT 或全局 API_TOKEN）。
func (s *Server) RequireAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, status, msg := s.authenticateRequest(w, r, true, false)
		if status != 0 {
			if status == http.StatusUnauthorized {
				w.Header().Set("WWW-Authenticate", "Bearer")
			}
			writeDetailError(w, status, msg)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), ctxKeyPrincipal, p)))
	}
}

// RequireInteractiveAdmin 要求交互式管理员 JWT 会话（严禁 API_TOKEN 越权修改密码/MFA/系统敏感配置）。
func (s *Server) RequireInteractiveAdmin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, status, msg := s.authenticateRequest(w, r, true, true)
		if status != 0 {
			if status == http.StatusUnauthorized {
				w.Header().Set("WWW-Authenticate", "Bearer")
			}
			writeDetailError(w, status, msg)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), ctxKeyPrincipal, p)))
	}
}

// RequireResourceUser 供登录用户浏览器直出资源（如媒体服海报代理）使用：支持 Bearer JWT 或 MoviePilot resource Cookie。
func (s *Server) RequireResourceUser(next http.HandlerFunc) http.HandlerFunc {
	return s.requireResource(next, false)
}

// RequireResourceAdmin 专供日志查询/Fetch-SSE/诊断下载/资源端点使用：
// 同时支持 Authorization: Bearer <jwt>（Fetch-SSE 推荐）与 MoviePilot resource Cookie（浏览器直下）。
func (s *Server) RequireResourceAdmin(next http.HandlerFunc) http.HandlerFunc {
	return s.requireResource(next, true)
}

func (s *Server) requireResource(next http.HandlerFunc, requireAdmin bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if bearer := extractBearerToken(r); bearer != "" {
			payload, user, err := s.deps.Auth.ValidateToken(ctx, bearer, auth.PurposeAuthentication, requireAdmin)
			if err != nil {
				status := http.StatusUnauthorized
				if errors.Is(err, auth.ErrForbiddenAdmin) {
					status = http.StatusForbidden
				}
				writeDetailError(w, status, err.Error())
				return
			}
			p := &Principal{Payload: payload, User: user, AuthMethod: "jwt", Interactive: true}
			next(w, r.WithContext(context.WithValue(ctx, ctxKeyPrincipal, p)))
			return
		}

		cookieName := "MoviePilot"
		if s.deps.Config != nil && s.deps.Config.Bootstrap != nil && s.deps.Config.Bootstrap.ProjectName != "" {
			cookieName = s.deps.Config.Bootstrap.ProjectName
		}
		if c, err := r.Cookie(cookieName); err == nil && c.Value != "" {
			payload, user, err := s.deps.Auth.ValidateToken(ctx, c.Value, auth.PurposeResource, requireAdmin)
			if err != nil {
				status := http.StatusUnauthorized
				if errors.Is(err, auth.ErrForbiddenAdmin) {
					status = http.StatusForbidden
				}
				writeDetailError(w, status, err.Error())
				return
			}
			p := &Principal{Payload: payload, User: user, AuthMethod: "resource_cookie", Interactive: true}
			next(w, r.WithContext(context.WithValue(ctx, ctxKeyPrincipal, p)))
			return
		}

		writeDetailError(w, http.StatusUnauthorized, "resource token not found")
	}
}

// RequireAPITokenQuery 专供 /dashboard/*2 端点使用（?token=xxx 校验全局 API_TOKEN）。
func (s *Server) RequireAPITokenQuery(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimSpace(r.URL.Query().Get("token"))
		if !s.deps.Auth.VerifyAPIToken(tok) {
			writeDetailError(w, http.StatusUnauthorized, "token 校验不通过")
			return
		}
		next(w, r)
	}
}
