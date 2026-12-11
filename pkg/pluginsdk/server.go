package pluginsdk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Plugin 是外挂 Go 插件必须实现的极简核心接口。
type Plugin interface {
	Manifest() Manifest
	Init(ctx context.Context, host *HostClient, req InitRequest) (*InitResponse, error)
	HandleAction(ctx context.Context, req *ActionRequest) *ActionResponse
	Stop(ctx context.Context) error
}

// UISchemaPlugin 可选实现：返回标准声明式 JSON UI Schema。
type UISchemaPlugin interface {
	UISchema(ctx context.Context) (*UISchema, error)
}

// AuthInterceptPlugin 可选实现：同步拦截 Emby/第三方登录（宿主强制 800ms 硬超时与超管豁免）。
type AuthInterceptPlugin interface {
	OnAuthIntercept(ctx context.Context, req AuthInterceptRequest) (HookResponse, error)
}

// SubscribeInterceptPlugin 可选实现：同步拦截普通用户订阅求片（宿主强制 800ms 硬超时）。
type SubscribeInterceptPlugin interface {
	OnSubscribeIntercept(ctx context.Context, req SubscribeInterceptRequest) (HookResponse, error)
}

// EventPlugin 可选实现：处理宿主派发的异步事件（如 message.action）。
type EventPlugin interface {
	OnEvent(ctx context.Context, ev PluginEvent) error
}

// CronPlugin 可选实现：执行宿主触发的定时巡检任务。
type CronPlugin interface {
	OnCron(ctx context.Context, jobID string) error
}

// RuntimeStatusPlugin 可选实现：向宿主心跳汇报最新启用态、侧栏与动态 Cron。
type RuntimeStatusPlugin interface {
	RuntimeStatus(ctx context.Context) (enabled bool, nav []SidebarNavItem, crons []CronJobSpec)
}

// ActionRequest 封装从宿主 /api/v1/plugin/{id}/action/{path} 透传过来的业务动作请求。
type ActionRequest struct {
	Method      string
	Action      string // 规范化后的子路径，始终以 "/" 开头，如 "/overview"、"/dry-run"
	Query       map[string]string
	Body        []byte
	Actor       string
	IsSuperuser bool
	TraceID     string
}

// DecodeJSON 将请求体解码为目标 Go 结构体或 map。
func (r *ActionRequest) DecodeJSON(dst any) error {
	if r == nil || len(r.Body) == 0 {
		return nil
	}
	return json.Unmarshal(r.Body, dst)
}

// ActionResponse 封装插件动作的 HTTP 响应。
type ActionResponse struct {
	StatusCode  int
	ContentType string
	Body        []byte
}

// OK 返回标准 {success: true, message, data} 200 JSON 响应。
func OK(data any, message ...string) *ActionResponse {
	msg := ""
	if len(message) > 0 {
		msg = message[0]
	}
	return JSON(http.StatusOK, APIResponse{
		Success: true,
		Message: msg,
		Data:    data,
	})
}

// Fail 返回标准 {success: false, message, data} 200 JSON 响应（兼容 MoviePilot 前端约定）。
func Fail(message string, data ...any) *ActionResponse {
	var d any
	if len(data) > 0 {
		d = data[0]
	}
	return JSON(http.StatusOK, APIResponse{
		Success: false,
		Message: message,
		Data:    d,
	})
}

// JSON 返回指定 HTTP 状态码的 JSON 响应。
func JSON(status int, payload any) *ActionResponse {
	raw, err := json.Marshal(payload)
	if err != nil {
		return &ActionResponse{
			StatusCode:  http.StatusInternalServerError,
			ContentType: "application/json; charset=utf-8",
			Body:        []byte(`{"success":false,"message":"序列化响应失败"}`),
		}
	}
	return &ActionResponse{
		StatusCode:  status,
		ContentType: "application/json; charset=utf-8",
		Body:        raw,
	}
}

// ServeOptions 允许在单元测试或自定义场景中显式指定运行参数。
type ServeOptions struct {
	PluginID     string
	PluginSocket string
	HostSocket   string
	HostToken    string
}

// Serve 是插件 main() 的一行启动入口：读取宿主注入的环境变量，在 Unix Socket 上提供双向服务。
func Serve(p Plugin) error {
	opts := ServeOptions{
		PluginID:     strings.TrimSpace(os.Getenv(EnvPluginID)),
		PluginSocket: strings.TrimSpace(os.Getenv(EnvPluginSocket)),
		HostSocket:   strings.TrimSpace(os.Getenv(EnvHostSocket)),
		HostToken:    strings.TrimSpace(os.Getenv(EnvHostToken)),
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	return ServeWithOptions(ctx, opts, p)
}

// ServeWithOptions 启动插件 Unix Socket 服务端，直到 ctx 被取消或收到 /_internal/stop。
func ServeWithOptions(parentCtx context.Context, opts ServeOptions, p Plugin) error {
	if p == nil {
		return errors.New("插件实例不能为空")
	}
	if opts.PluginSocket == "" {
		return fmt.Errorf("缺少插件监听 Socket（环境变量 %s）", EnvPluginSocket)
	}
	if err := os.MkdirAll(filepath.Dir(opts.PluginSocket), 0o700); err != nil {
		return fmt.Errorf("创建插件 Socket 目录失败: %w", err)
	}
	_ = os.Remove(opts.PluginSocket)

	listener, err := net.Listen("unix", opts.PluginSocket)
	if err != nil {
		return fmt.Errorf("监听插件 Unix Socket 失败 (%s): %w", opts.PluginSocket, err)
	}
	_ = os.Chmod(opts.PluginSocket, 0o600)
	defer func() {
		_ = listener.Close()
		_ = os.Remove(opts.PluginSocket)
	}()

	ctx, cancel := context.WithCancel(parentCtx)
	defer cancel()

	var stopOnce sync.Once
	callStopOnce := func(stopCtx context.Context) {
		stopOnce.Do(func() {
			_ = p.Stop(stopCtx)
		})
	}

	hostClient := NewHostClient(opts.HostSocket, opts.HostToken)
	startedAt := time.Now()
	manifest := p.Manifest()
	manifest.Normalize()

	mux := http.NewServeMux()

	// 宿主内部控制端点校验 Scoped Token（防本机其他进程误调用）
	requireToken := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if opts.HostToken != "" && r.Header.Get(HeaderPluginToken) != opts.HostToken {
				writeJSON(w, http.StatusUnauthorized, APIResponse{Success: false, Message: "无效的插件访问令牌"})
				return
			}
			next(w, r)
		}
	}

	mux.HandleFunc("/_internal/init", requireToken(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			writeJSON(w, http.StatusMethodNotAllowed, APIResponse{Success: false, Message: "method not allowed"})
			return
		}
		var req InitRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, APIResponse{Success: false, Message: err.Error()})
			return
		}
		resp, err := p.Init(r.Context(), hostClient, req)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, APIResponse{Success: false, Message: err.Error()})
			return
		}
		if resp == nil {
			resp = &InitResponse{OK: true, Enabled: true}
		}
		writeJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("/_internal/health", requireToken(func(w http.ResponseWriter, r *http.Request) {
		resp := HealthResponse{
			OK:         true,
			PluginID:   manifest.ID,
			Version:    manifest.Version,
			Enabled:    true,
			UptimeSec:  int64(time.Since(startedAt).Seconds()),
			SidebarNav: manifest.SidebarNav,
			CronJobs:   manifest.CronJobs,
		}
		if sp, ok := p.(RuntimeStatusPlugin); ok {
			enabled, nav, crons := sp.RuntimeStatus(r.Context())
			resp.Enabled = enabled
			resp.SidebarNav = nav
			resp.CronJobs = crons
		}
		writeJSON(w, http.StatusOK, resp)
	}))

	mux.HandleFunc("/_internal/stop", requireToken(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Connection", "close")
		callStopOnce(r.Context())
		writeJSON(w, http.StatusOK, APIResponse{Success: true, Message: "stopping"})
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		go cancel()
	}))

	mux.HandleFunc("/_internal/ui-schema", requireToken(func(w http.ResponseWriter, r *http.Request) {
		if up, ok := p.(UISchemaPlugin); ok {
			schema, err := up.UISchema(r.Context())
			if err != nil {
				writeJSON(w, http.StatusInternalServerError, APIResponse{Success: false, Message: err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, schema)
			return
		}
		writeJSON(w, http.StatusOK, &UISchema{
			SchemaVersion: UISchemaVersion,
			PluginID:      manifest.ID,
			Title:         manifest.Name,
			Subtitle:      manifest.Description,
			RenderMode:    manifest.UI.Mode,
			ESMEntry:      manifest.UI.ESMEntry,
		})
	}))

	mux.HandleFunc("/_internal/hook/auth", requireToken(func(w http.ResponseWriter, r *http.Request) {
		var req AuthInterceptRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 2<<20)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, APIResponse{Success: false, Message: err.Error()})
			return
		}
		// 纵深防御：即使宿主已豁免超管，插件 SDK 再次守卫超管放行。
		if req.IsSuperuser {
			writeJSON(w, http.StatusOK, HookResponse{Allow: true})
			return
		}
		if hp, ok := p.(AuthInterceptPlugin); ok {
			res, err := hp.OnAuthIntercept(r.Context(), req)
			if err != nil {
				writeJSON(w, http.StatusOK, HookResponse{Allow: true, Reason: err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, res)
			return
		}
		writeJSON(w, http.StatusOK, HookResponse{Allow: true})
	}))

	mux.HandleFunc("/_internal/hook/subscribe", requireToken(func(w http.ResponseWriter, r *http.Request) {
		var req SubscribeInterceptRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&req); err != nil {
			writeJSON(w, http.StatusBadRequest, APIResponse{Success: false, Message: err.Error()})
			return
		}
		if hp, ok := p.(SubscribeInterceptPlugin); ok {
			res, err := hp.OnSubscribeIntercept(r.Context(), req)
			if err != nil {
				writeJSON(w, http.StatusOK, HookResponse{Allow: true, Reason: err.Error()})
				return
			}
			writeJSON(w, http.StatusOK, res)
			return
		}
		writeJSON(w, http.StatusOK, HookResponse{Allow: true})
	}))

	mux.HandleFunc("/_internal/event", requireToken(func(w http.ResponseWriter, r *http.Request) {
		var ev PluginEvent
		if err := json.NewDecoder(io.LimitReader(r.Body, 4<<20)).Decode(&ev); err != nil {
			writeJSON(w, http.StatusBadRequest, APIResponse{Success: false, Message: err.Error()})
			return
		}
		if ep, ok := p.(EventPlugin); ok {
			if err := ep.OnEvent(r.Context(), ev); err != nil {
				writeJSON(w, http.StatusInternalServerError, APIResponse{Success: false, Message: err.Error()})
				return
			}
		}
		writeJSON(w, http.StatusOK, APIResponse{Success: true})
	}))

	mux.HandleFunc("/_internal/cron/", requireToken(func(w http.ResponseWriter, r *http.Request) {
		jobID := strings.TrimPrefix(r.URL.Path, "/_internal/cron/")
		if cp, ok := p.(CronPlugin); ok {
			if err := cp.OnCron(r.Context(), jobID); err != nil {
				writeJSON(w, http.StatusInternalServerError, APIResponse{Success: false, Message: err.Error()})
				return
			}
		}
		writeJSON(w, http.StatusOK, APIResponse{Success: true})
	}))

	mux.HandleFunc("/action/", requireToken(func(w http.ResponseWriter, r *http.Request) {
		actionPath := "/" + strings.TrimPrefix(strings.TrimPrefix(r.URL.Path, "/action"), "/")
		body, err := io.ReadAll(io.LimitReader(r.Body, 8<<20))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, APIResponse{Success: false, Message: err.Error()})
			return
		}
		q := make(map[string]string, len(r.URL.Query()))
		for k, vals := range r.URL.Query() {
			if len(vals) > 0 {
				q[k] = vals[0]
			}
		}
		areq := &ActionRequest{
			Method:      r.Method,
			Action:      actionPath,
			Query:       q,
			Body:        body,
			Actor:       r.Header.Get(HeaderActor),
			IsSuperuser: strings.EqualFold(r.Header.Get(HeaderIsSuperuser), "true"),
			TraceID:     r.Header.Get(HeaderTraceID),
		}
		aresp := p.HandleAction(r.Context(), areq)
		if aresp == nil {
			writeJSON(w, http.StatusNotFound, APIResponse{Success: false, Message: "未找到对应的插件动作: " + actionPath})
			return
		}
		ct := aresp.ContentType
		if ct == "" {
			ct = "application/json; charset=utf-8"
		}
		code := aresp.StatusCode
		if code == 0 {
			code = http.StatusOK
		}
		w.Header().Set("Content-Type", ct)
		w.WriteHeader(code)
		_, _ = w.Write(aresp.Body)
	}))

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		if serveErr := srv.Serve(listener); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
			return
		}
		errCh <- nil
	}()

	select {
	case <-ctx.Done():
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer shutCancel()
		srv.SetKeepAlivesEnabled(false)
		callStopOnce(shutCtx)
		if err := srv.Shutdown(shutCtx); err != nil {
			_ = srv.Close()
		}
		return <-errCh
	case err := <-errCh:
		return err
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
