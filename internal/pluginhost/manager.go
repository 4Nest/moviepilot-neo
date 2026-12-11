package pluginhost

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// 编译期断言：Manager 完整实现 L0 domain.PluginHostGateway 窄接口。
var _ domain.PluginHostGateway = (*Manager)(nil)

// PluginDetail 是面向管理端与前端工作台的完整插件运行状态视图。
type PluginDetail struct {
	domain.PluginInfo
	Author             string                     `json:"author,omitempty"`
	AuthorURL          string                     `json:"author_url,omitempty"`
	Icon               string                     `json:"icon,omitempty"`
	Label              string                     `json:"label,omitempty"`
	Order              int                        `json:"order"`
	AuthLevel          int                        `json:"auth_level"`
	Enabled            bool                       `json:"enabled"`
	RenderMode         string                     `json:"render_mode"`
	Hooks              []string                   `json:"hooks,omitempty"`
	SidebarNav         []pluginsdk.SidebarNavItem `json:"sidebar_nav,omitempty"`
	CronJobs           []pluginsdk.CronJobSpec    `json:"cron_jobs,omitempty"`
	ConsecutiveCrashes int                        `json:"consecutive_crashes"`
	LastError          string                     `json:"last_error,omitempty"`
}

// SidebarNavEntry 是聚合后提供给前端主界面的侧栏插件入口。
type SidebarNavEntry struct {
	PluginID string `json:"plugin_id"`
	pluginsdk.SidebarNavItem
}

// ActionContext 携带发起插件动作的当前操作者与链路追踪信息。
type ActionContext struct {
	Actor       string
	IsSuperuser bool
	TraceID     string
}

type actionContextKey struct{}

// WithActionContext 在 ctx 中附带当前操作者身份（供 L4 API 路由调用 InvokeAction 时透传）。
func WithActionContext(ctx context.Context, ac ActionContext) context.Context {
	return context.WithValue(ctx, actionContextKey{}, ac)
}

func actionContextFrom(ctx context.Context) ActionContext {
	if ctx == nil {
		return ActionContext{}
	}
	if v, ok := ctx.Value(actionContextKey{}).(ActionContext); ok {
		return v
	}
	return ActionContext{}
}

// Manager 是 Go 外挂插件宿主内核，管理插件发现、子进程看门狗、受权宿主桥、800ms Hook 熔断与资产托管。
type Manager struct {
	cfg            Config
	caps           Capabilities
	memStore       *memoryKVConfigStore
	runDir         string
	hostSocketPath string
	hostListener   net.Listener
	hostServer     *http.Server

	mu         sync.RWMutex
	plugins    map[string]*managedPlugin // key: canonical Manifest.ID
	tokenIndex map[string]*managedPlugin // key: active scoped token
	closed     bool

	cronCancel context.CancelFunc
	cronDone   chan struct{}
}

// NewManager 创建插件宿主并启动宿主侧 Unix Domain Socket 能力桥。
func NewManager(cfg Config, caps Capabilities) (*Manager, error) {
	cfg.applyDefaults()
	runDir, err := prepareShortRunDir(cfg.RunDir)
	if err != nil {
		return nil, err
	}

	m := &Manager{
		cfg:        cfg,
		caps:       caps,
		memStore:   newMemoryKVConfigStore(),
		runDir:     runDir,
		plugins:    make(map[string]*managedPlugin),
		tokenIndex: make(map[string]*managedPlugin),
	}

	m.hostSocketPath = filepath.Join(runDir, "host.sock")
	_ = os.Remove(m.hostSocketPath)
	ln, err := net.Listen("unix", m.hostSocketPath)
	if err != nil {
		return nil, fmt.Errorf("监听宿主插件能力桥 Socket 失败 (%s): %w", m.hostSocketPath, err)
	}
	_ = os.Chmod(m.hostSocketPath, 0o600)
	m.hostListener = ln
	m.hostServer = &http.Server{
		Handler:           m.buildHostBridgeHandler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		_ = m.hostServer.Serve(ln)
	}()

	if cfg.EnableInternalCron {
		cronCtx, cancel := context.WithCancel(context.Background())
		m.cronCancel = cancel
		m.cronDone = make(chan struct{})
		go m.runCronLoop(cronCtx)
	}

	return m, nil
}

// prepareShortRunDir 确保 Unix Socket 目录长度安全（macOS sun_path 上限 104 字节）。
func prepareShortRunDir(preferred string) (string, error) {
	base := strings.TrimSpace(preferred)
	if base == "" || len(base) > 64 {
		h := sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%d", base, os.Getpid(), time.Now().UnixNano())))
		base = filepath.Join("/tmp", "mp-ph-"+hex.EncodeToString(h[:6]))
	}
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", fmt.Errorf("创建插件运行时 Socket 目录失败 (%s): %w", base, err)
	}
	return base, nil
}

// Discover 扫描 <CONFIG_DIR>/plugins/<dir>/manifest.yaml 并注册全部合法外挂插件。
func (m *Manager) Discover(_ context.Context) ([]pluginsdk.Manifest, error) {
	if strings.TrimSpace(m.cfg.PluginsDir) == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(m.cfg.PluginsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("扫描插件目录失败 (%s): %w", m.cfg.PluginsDir, err)
	}

	var discovered []pluginsdk.Manifest
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pluginDir := filepath.Join(m.cfg.PluginsDir, entry.Name())
		manifestPath := filepath.Join(pluginDir, "manifest.yaml")
		if _, err := os.Stat(manifestPath); err != nil {
			continue
		}
		manifest, err := pluginsdk.LoadManifestFile(manifestPath)
		if err != nil {
			m.logHost("ERROR", "plugin", "忽略非法插件清单", map[string]any{
				"dir":   entry.Name(),
				"error": err.Error(),
			})
			continue
		}

		m.mu.Lock()
		if existing, ok := m.plugins[manifest.ID]; ok {
			existing.mu.Lock()
			existing.dir = pluginDir
			existing.manifest = *manifest
			existing.mu.Unlock()
		} else {
			m.plugins[manifest.ID] = newManagedPlugin(pluginDir, *manifest)
		}
		m.mu.Unlock()
		discovered = append(discovered, *manifest)
	}
	sort.Slice(discovered, func(i, j int) bool {
		if discovered[i].Order != discovered[j].Order {
			return discovered[i].Order < discovered[j].Order
		}
		return discovered[i].ID < discovered[j].ID
	})
	return discovered, nil
}

// StartAll 启动所有已发现的插件（单插件启动失败仅标错不拖死其他插件）。
func (m *Manager) StartAll(ctx context.Context) error {
	if _, err := m.Discover(ctx); err != nil {
		return err
	}
	m.mu.RLock()
	ids := make([]string, 0, len(m.plugins))
	for id := range m.plugins {
		ids = append(ids, id)
	}
	m.mu.RUnlock()
	sort.Strings(ids)

	for _, id := range ids {
		if err := m.StartPlugin(ctx, id); err != nil {
			m.logHost("ERROR", "plugin:"+id, "自动启动插件失败", map[string]any{"error": err.Error()})
		}
	}
	return nil
}

// StartPlugin 启动单个插件（若先前触发连崩熔断，手动启动会复位熔断计数）。
func (m *Manager) StartPlugin(ctx context.Context, pluginID string) error {
	mp := m.findPlugin(pluginID)
	if mp == nil {
		return fmt.Errorf("未找到插件: %s", pluginID)
	}

	mp.mu.Lock()
	if mp.state == StateRunning && mp.cmd != nil {
		mp.mu.Unlock()
		return nil
	}
	// 停止可能残留的旧 watchdog
	oldCancel := mp.watchdogCancel
	oldDone := mp.watchdogDone
	mp.watchdogCancel = nil
	mp.watchdogDone = nil
	mp.consecutiveCrashes = 0
	mp.wantRunning = true
	mp.lastError = ""
	mp.mu.Unlock()

	if oldCancel != nil {
		oldCancel()
		if oldDone != nil {
			<-oldDone
		}
	}

	wdCtx, wdCancel := context.WithCancel(context.Background())
	wdDone := make(chan struct{})

	waitCh, err := m.launchOnce(ctx, mp)
	if err != nil {
		wdCancel()
		mp.mu.Lock()
		mp.state = StateCrashed
		mp.wantRunning = false
		mp.lastError = err.Error()
		mp.mu.Unlock()
		return err
	}

	mp.mu.Lock()
	mp.watchdogCancel = wdCancel
	mp.watchdogDone = wdDone
	mp.mu.Unlock()

	go m.runWatchdog(wdCtx, mp, waitCh, wdDone)
	return nil
}

// StopPlugin 优雅停止单个插件子进程（不触发 Watchdog 自动重启）。
func (m *Manager) StopPlugin(_ context.Context, pluginID string) error {
	mp := m.findPlugin(pluginID)
	if mp == nil {
		return fmt.Errorf("未找到插件: %s", pluginID)
	}

	mp.mu.Lock()
	mp.wantRunning = false
	cancel := mp.watchdogCancel
	done := mp.watchdogDone
	mp.watchdogCancel = nil
	mp.watchdogDone = nil
	mp.mu.Unlock()

	if cancel != nil {
		cancel()
		if done != nil {
			<-done
		}
	} else {
		m.stopChildProcess(mp, nil)
	}
	return nil
}

// ReloadPlugin 热重载单个插件（重新读取 manifest.yaml 并重启子进程以应用新配置或新二进制）。
func (m *Manager) ReloadPlugin(ctx context.Context, pluginID string) error {
	mp := m.findPlugin(pluginID)
	if mp == nil {
		// 尝试重新扫描目录（支持热放新插件）
		_, _ = m.Discover(ctx)
		mp = m.findPlugin(pluginID)
		if mp == nil {
			return fmt.Errorf("未找到插件: %s", pluginID)
		}
	}

	if err := m.StopPlugin(ctx, mp.manifest.ID); err != nil {
		return err
	}

	mp.mu.RLock()
	manifestPath := filepath.Join(mp.dir, "manifest.yaml")
	mp.mu.RUnlock()
	if updated, err := pluginsdk.LoadManifestFile(manifestPath); err == nil {
		mp.mu.Lock()
		mp.manifest = *updated
		mp.mu.Unlock()
	}

	if err := m.StartPlugin(ctx, mp.manifest.ID); err != nil {
		return err
	}
	if m.caps.Events != nil {
		m.caps.Events.Publish(ctx, domain.EventPluginReloaded, map[string]any{"plugin_id": mp.manifest.ID})
	}
	return nil
}

// ResetPlugin 清空单个插件配置与命名空间 KV 数据并重启。
func (m *Manager) ResetPlugin(ctx context.Context, pluginID string) error {
	mp := m.findPlugin(pluginID)
	if mp == nil {
		return fmt.Errorf("未找到插件: %s", pluginID)
	}
	ns := mp.manifest.StorageNamespace
	_ = m.StopPlugin(ctx, mp.manifest.ID)
	_ = m.deleteConfig(ctx, ns)
	_ = m.deleteAllKV(ctx, ns)
	return m.StartPlugin(ctx, mp.manifest.ID)
}

// Shutdown 执行 6 步停机流程中的第 4 步：优雅收割全部插件子进程并关闭宿主能力桥。
func (m *Manager) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	list := make([]*managedPlugin, 0, len(m.plugins))
	for _, mp := range m.plugins {
		list = append(list, mp)
	}
	m.mu.Unlock()

	if m.cronCancel != nil {
		m.cronCancel()
		if m.cronDone != nil {
			<-m.cronDone
		}
	}

	var wg sync.WaitGroup
	for _, mp := range list {
		wg.Add(1)
		go func(target *managedPlugin) {
			defer wg.Done()
			_ = m.StopPlugin(ctx, target.manifest.ID)
		}(mp)
	}
	wg.Wait()

	if m.hostServer != nil {
		shutCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		_ = m.hostServer.Shutdown(shutCtx)
		cancel()
	}
	if m.hostSocketPath != "" {
		_ = os.Remove(m.hostSocketPath)
	}
	return nil
}

// ListPlugins 实现 domain.PluginHostGateway，返回全部插件运行态摘要。
func (m *Manager) ListPlugins(_ context.Context) []domain.PluginInfo {
	details := m.ListPluginDetails()
	out := make([]domain.PluginInfo, 0, len(details))
	for _, d := range details {
		out = append(out, d.PluginInfo)
	}
	return out
}

// ListPluginDetails 返回包含侧栏、Cron、崩溃计数与错误信息在内的详细插件列表。
func (m *Manager) ListPluginDetails() []PluginDetail {
	m.mu.RLock()
	list := make([]*managedPlugin, 0, len(m.plugins))
	for _, mp := range m.plugins {
		list = append(list, mp)
	}
	m.mu.RUnlock()

	out := make([]PluginDetail, 0, len(list))
	for _, mp := range list {
		mp.mu.RLock()
		esmEntry := ""
		hasESM := false
		if mp.manifest.UI.ESMEntry != "" {
			if _, err := os.Stat(filepath.Join(mp.dir, filepath.FromSlash(mp.manifest.UI.ESMEntry))); err == nil {
				hasESM = true
				esmEntry = "/api/v1/plugin/assets/" + mp.manifest.ID + "/" + mp.manifest.UI.ESMEntry
			}
		}
		d := PluginDetail{
			PluginInfo: domain.PluginInfo{
				ID:               mp.manifest.ID,
				Name:             mp.manifest.Name,
				Version:          mp.manifest.Version,
				Description:      mp.manifest.Description,
				State:            mp.state,
				Permissions:      append([]string(nil), mp.manifest.Permissions...),
				HasESMUI:         hasESM,
				ESMEntry:         esmEntry,
				StorageNamespace: mp.manifest.StorageNamespace,
			},
			Author:             mp.manifest.Author,
			AuthorURL:          mp.manifest.AuthorURL,
			Icon:               mp.manifest.Icon,
			Label:              mp.manifest.Label,
			Order:              mp.manifest.Order,
			AuthLevel:          mp.manifest.AuthLevel,
			Enabled:            mp.enabled,
			RenderMode:         mp.manifest.UI.Mode,
			Hooks:              append([]string(nil), mp.manifest.Hooks...),
			SidebarNav:         append([]pluginsdk.SidebarNavItem(nil), mp.sidebarNav...),
			CronJobs:           append([]pluginsdk.CronJobSpec(nil), mp.cronJobs...),
			ConsecutiveCrashes: mp.consecutiveCrashes,
			LastError:          mp.lastError,
		}
		mp.mu.RUnlock()
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Order != out[j].Order {
			return out[i].Order < out[j].Order
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// GetSidebarNav 聚合已启用运行中插件声明的侧栏导航项（非超管自动过滤 admin/manage 与 system 分组）。
func (m *Manager) GetSidebarNav(isSuperuser bool) []SidebarNavEntry {
	details := m.ListPluginDetails()
	var items []SidebarNavEntry
	for _, d := range details {
		if d.State != StateRunning || !d.Enabled {
			continue
		}
		for _, nav := range d.SidebarNav {
			if !isSuperuser && (nav.Permission == "admin" || nav.Permission == "manage" || nav.Section == "system") {
				continue
			}
			items = append(items, SidebarNavEntry{
				PluginID:       d.ID,
				SidebarNavItem: nav,
			})
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Order != items[j].Order {
			return items[i].Order < items[j].Order
		}
		return items[i].PluginID < items[j].PluginID
	})
	return items
}

// InvokeAuthIntercept 实现 domain.PluginHookInvoker：
// - 本地超管（isSuperuser == true）无条件直接跳过；
// - 对声明了 auth.intercept 的运行中插件强制 800ms 硬超时熔断自动放行。
func (m *Manager) InvokeAuthIntercept(ctx context.Context, username string, isSuperuser bool, clientIP string, extra map[string]any) domain.HookDecision {
	if isSuperuser || strings.TrimSpace(username) == m.cfg.Superuser {
		return domain.HookDecision{Allow: true}
	}

	targets := m.runningHookPlugins(pluginsdk.HookAuthIntercept)
	channel := ""
	service := ""
	if extra != nil {
		if v, ok := extra["channel"].(string); ok {
			channel = v
		}
		if v, ok := extra["service"].(string); ok {
			service = v
		}
	}

	req := pluginsdk.AuthInterceptRequest{
		Username:    username,
		Channel:     channel,
		Service:     service,
		ClientIP:    clientIP,
		IsSuperuser: false,
		Extra:       extra,
	}

	for _, mp := range targets {
		mp.mu.RLock()
		client := mp.client
		tok := mp.token
		pid := mp.manifest.ID
		mp.mu.RUnlock()

		hCtx, cancel := context.WithTimeout(ctx, m.cfg.HookTimeout)
		var resp pluginsdk.HookResponse
		err := callPluginJSON(hCtx, client, tok, http.MethodPost, "/_internal/hook/auth", req, &resp)
		cancel()

		if err != nil {
			timedOut := errors.Is(err, context.DeadlineExceeded) || errors.Is(hCtx.Err(), context.DeadlineExceeded)
			m.logHost("WARN", "plugin:"+pid, "AuthIntercept Hook 超时或异常，熔断自动放行", map[string]any{
				"timed_out": timedOut,
				"error":     err.Error(),
			})
			if timedOut {
				return domain.HookDecision{Allow: true, TimedOut: true, PluginID: pid}
			}
			continue
		}
		if !resp.Allow {
			return domain.HookDecision{
				Allow:           false,
				Reason:          resp.Reason,
				ModifiedPayload: resp.ModifiedPayload,
				PluginID:        pid,
			}
		}
	}
	return domain.HookDecision{Allow: true}
}

// InvokeSubscribeIntercept 实现 domain.PluginHookInvoker：
// - 本地超管无条件跳过；
// - 强制 800ms 硬超时熔断自动放行，不拖死求片主流程。
func (m *Manager) InvokeSubscribeIntercept(ctx context.Context, username string, isSuperuser bool, payload map[string]any) domain.HookDecision {
	if isSuperuser || strings.TrimSpace(username) == m.cfg.Superuser {
		return domain.HookDecision{Allow: true}
	}

	targets := m.runningHookPlugins(pluginsdk.HookSubscribeIntercept)
	req := pluginsdk.SubscribeInterceptRequest{
		Username:    username,
		IsSuperuser: false,
		Payload:     payload,
	}
	if payload != nil {
		if mi, ok := payload["mediainfo"].(map[string]any); ok {
			req.MediaInfo = mi
		}
		if eg, ok := payload["episode_group"].(string); ok {
			req.EpisodeGrp = eg
		}
		switch sv := payload["season"].(type) {
		case int:
			s := sv
			req.Season = &s
		case float64:
			s := int(sv)
			req.Season = &s
		}
	}

	for _, mp := range targets {
		mp.mu.RLock()
		client := mp.client
		tok := mp.token
		pid := mp.manifest.ID
		mp.mu.RUnlock()

		hCtx, cancel := context.WithTimeout(ctx, m.cfg.HookTimeout)
		var resp pluginsdk.HookResponse
		err := callPluginJSON(hCtx, client, tok, http.MethodPost, "/_internal/hook/subscribe", req, &resp)
		cancel()

		if err != nil {
			timedOut := errors.Is(err, context.DeadlineExceeded) || errors.Is(hCtx.Err(), context.DeadlineExceeded)
			m.logHost("WARN", "plugin:"+pid, "SubscribeIntercept Hook 超时或异常，熔断自动放行", map[string]any{
				"timed_out": timedOut,
				"error":     err.Error(),
			})
			if timedOut {
				return domain.HookDecision{Allow: true, TimedOut: true, PluginID: pid}
			}
			continue
		}
		if !resp.Allow {
			return domain.HookDecision{
				Allow:           false,
				Reason:          resp.Reason,
				ModifiedPayload: resp.ModifiedPayload,
				PluginID:        pid,
			}
		}
	}
	return domain.HookDecision{Allow: true}
}

// DispatchEvent 向声明订阅了对应事件（如 message.action）的运行中插件派发异步事件。
func (m *Manager) DispatchEvent(ctx context.Context, ev pluginsdk.PluginEvent) {
	targets := m.runningHookPlugins(ev.Type)
	for _, mp := range targets {
		mp.mu.RLock()
		client := mp.client
		tok := mp.token
		pid := mp.manifest.ID
		mp.mu.RUnlock()

		evCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		err := callPluginJSON(evCtx, client, tok, http.MethodPost, "/_internal/event", ev, nil)
		cancel()
		if err != nil {
			m.logHost("WARN", "plugin:"+pid, "派发插件事件失败", map[string]any{
				"event_type": ev.Type,
				"error":      err.Error(),
			})
		}
	}
}

// GetPluginUISchema 实现 domain.PluginHostGateway，拉取插件最新声明式 JSON UI Schema。
func (m *Manager) GetPluginUISchema(ctx context.Context, pluginID string) (map[string]any, error) {
	mp := m.findPlugin(pluginID)
	if mp == nil {
		return nil, fmt.Errorf("未找到插件: %s", pluginID)
	}
	mp.mu.RLock()
	client := mp.client
	tok := mp.token
	state := mp.state
	manifest := mp.manifest
	mp.mu.RUnlock()

	if state != StateRunning || client == nil {
		return map[string]any{
			"schema_version": pluginsdk.UISchemaVersion,
			"plugin_id":      manifest.ID,
			"title":          manifest.Name,
			"subtitle":       manifest.Description,
			"render_mode":    manifest.UI.Mode,
			"state":          state,
		}, nil
	}

	var schema map[string]any
	if err := callPluginJSON(ctx, client, tok, http.MethodGet, "/_internal/ui-schema", nil, &schema); err != nil {
		return nil, err
	}
	return schema, nil
}

// InvokeAction 实现 domain.PluginHostGateway，将 /api/v1/plugin/{id}/action/* 透传至插件 UDS。
func (m *Manager) InvokeAction(ctx context.Context, pluginID, action string, method string, body []byte, query map[string]string) (int, []byte, string, error) {
	mp := m.findPlugin(pluginID)
	if mp == nil {
		return http.StatusNotFound, []byte(`{"success":false,"message":"插件不存在"}`), "application/json; charset=utf-8", fmt.Errorf("插件不存在: %s", pluginID)
	}
	mp.mu.RLock()
	client := mp.client
	tok := mp.token
	state := mp.state
	mp.mu.RUnlock()

	if state != StateRunning || client == nil {
		return http.StatusServiceUnavailable, []byte(`{"success":false,"message":"插件未运行"}`), "application/json; charset=utf-8", fmt.Errorf("插件 %s 当前未运行 (%s)", mp.manifest.ID, state)
	}

	cleanAction := "/" + strings.TrimPrefix(strings.TrimSpace(action), "/")
	targetURL := "http://plugin/action" + cleanAction
	if len(query) > 0 {
		qv := url.Values{}
		for k, v := range query {
			qv.Set(k, v)
		}
		targetURL += "?" + qv.Encode()
	}

	if method == "" {
		method = http.MethodGet
	}
	var bodyReader io.Reader
	if len(body) > 0 {
		bodyReader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, targetURL, bodyReader)
	if err != nil {
		return http.StatusInternalServerError, nil, "", err
	}
	req.Header.Set(pluginsdk.HeaderPluginToken, tok)
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	ac := actionContextFrom(ctx)
	if ac.Actor != "" {
		req.Header.Set(pluginsdk.HeaderActor, ac.Actor)
	}
	if ac.IsSuperuser {
		req.Header.Set(pluginsdk.HeaderIsSuperuser, "true")
	}
	if ac.TraceID != "" {
		req.Header.Set(pluginsdk.HeaderTraceID, ac.TraceID)
	}

	resp, err := client.Do(req)
	if err != nil {
		return http.StatusBadGateway, []byte(`{"success":false,"message":"插件进程通信失败"}`), "application/json; charset=utf-8", err
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return http.StatusBadGateway, nil, "", err
	}
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/json; charset=utf-8"
	}
	return resp.StatusCode, respBody, ct, nil
}

// ServeAsset 安全托管插件轻量 ESM 静态资产（/api/v1/plugin/assets/{id}/{relPath...}）。
func (m *Manager) ServeAsset(w http.ResponseWriter, r *http.Request, pluginID, relPath string) {
	mp := m.findPlugin(pluginID)
	if mp == nil {
		http.Error(w, "plugin not found", http.StatusNotFound)
		return
	}
	if strings.Contains(relPath, "..") || strings.Contains(pluginID, "..") {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	mp.mu.RLock()
	pluginDir := mp.dir
	version := mp.manifest.Version
	binaryName := mp.manifest.Binary
	mp.mu.RUnlock()

	cleanRel := filepath.Clean("/" + relPath)
	cleanRel = strings.TrimPrefix(cleanRel, "/")
	if cleanRel == "" || cleanRel == "." || strings.HasPrefix(cleanRel, "..") {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	// 严禁对外暴露插件二进制与 manifest 清单本身
	if cleanRel == "manifest.yaml" || cleanRel == binaryName {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}

	baseReal, err := filepath.EvalSymlinks(pluginDir)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	fullPath := filepath.Join(baseReal, filepath.FromSlash(cleanRel))
	realFile, err := filepath.EvalSymlinks(fullPath)
	if err != nil {
		http.Error(w, "asset not found", http.StatusNotFound)
		return
	}
	relCheck, err := filepath.Rel(baseReal, realFile)
	if err != nil || strings.HasPrefix(relCheck, "..") || filepath.IsAbs(relCheck) {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	info, err := os.Stat(realFile)
	if err != nil || info.IsDir() {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}

	ext := strings.ToLower(filepath.Ext(realFile))
	ct := mime.TypeByExtension(ext)
	switch ext {
	case ".js", ".mjs":
		ct = "application/javascript; charset=utf-8"
	case ".css":
		ct = "text/css; charset=utf-8"
	case ".json", ".map":
		ct = "application/json; charset=utf-8"
	case ".svg":
		ct = "image/svg+xml"
	default:
		if ct == "" {
			ct = "application/octet-stream"
		}
	}

	etag := fmt.Sprintf(`W/"%s-%d-%d"`, version, info.Size(), info.ModTime().Unix())
	w.Header().Set("Content-Type", ct)
	w.Header().Set("ETag", etag)
	if r.URL.Query().Get("v") == version && version != "" {
		w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "private, no-cache")
	}
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	http.ServeFile(w, r, realFile)
}

// TriggerCron 立即触发指定插件的某个定时任务。
func (m *Manager) TriggerCron(ctx context.Context, pluginID, jobID string) error {
	mp := m.findPlugin(pluginID)
	if mp == nil {
		return fmt.Errorf("未找到插件: %s", pluginID)
	}
	mp.mu.RLock()
	client := mp.client
	tok := mp.token
	state := mp.state
	mp.mu.RUnlock()
	if state != StateRunning || client == nil {
		return fmt.Errorf("插件 %s 未运行", pluginID)
	}
	return callPluginJSON(ctx, client, tok, http.MethodPost, "/_internal/cron/"+url.PathEscape(jobID), pluginsdk.CronTriggerRequest{
		JobID:     jobID,
		Triggered: time.Now().Format(time.RFC3339),
	}, nil)
}

func (m *Manager) runCronLoop(ctx context.Context) {
	defer close(m.cronDone)
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	lastFiredMinute := make(map[string]string)
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			minuteKey := now.Format("200601021504")
			details := m.ListPluginDetails()
			for _, d := range details {
				if d.State != StateRunning || !d.Enabled {
					continue
				}
				for _, job := range d.CronJobs {
					if strings.TrimSpace(job.Expr) == "" {
						continue
					}
					sched, err := parseCronExpr(job.Expr)
					if err != nil || !sched.Matches(now) {
						continue
					}
					fireKey := d.ID + ":" + job.ID
					if lastFiredMinute[fireKey] == minuteKey {
						continue
					}
					lastFiredMinute[fireKey] = minuteKey
					go func(pid, jid string) {
						cCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
						defer cancel()
						if err := m.TriggerCron(cCtx, pid, jid); err != nil {
							m.logHost("ERROR", "plugin:"+pid, "定时任务执行失败", map[string]any{
								"job_id": jid,
								"error":  err.Error(),
							})
						}
					}(d.ID, job.ID)
				}
			}
		}
	}
}

// GetPluginConfig 读取指定插件配置（供 L4 /api/v1/plugin/{id} GET 兼容使用）。
func (m *Manager) GetPluginConfig(ctx context.Context, pluginID string) (map[string]any, error) {
	ns := pluginID
	if mp := m.findPlugin(pluginID); mp != nil {
		ns = mp.manifest.StorageNamespace
	}
	return m.getConfig(ctx, ns)
}

// SavePluginConfig 保存配置并实时向运行中插件重发 Init 热生效。
func (m *Manager) SavePluginConfig(ctx context.Context, pluginID string, cfg map[string]any) error {
	mp := m.findPlugin(pluginID)
	ns := pluginID
	if mp != nil {
		ns = mp.manifest.StorageNamespace
	}
	if err := m.saveConfig(ctx, ns, cfg); err != nil {
		return err
	}
	if mp == nil {
		return nil
	}
	mp.mu.RLock()
	client := mp.client
	tok := mp.token
	state := mp.state
	mp.mu.RUnlock()
	if state == StateRunning && client != nil {
		var initResp pluginsdk.InitResponse
		if err := callPluginJSON(ctx, client, tok, http.MethodPost, "/_internal/init", pluginsdk.InitRequest{
			PluginID:         mp.manifest.ID,
			StorageNamespace: mp.manifest.StorageNamespace,
			Superuser:        m.cfg.Superuser,
			Config:           cfg,
		}, &initResp); err != nil {
			return err
		}
		mp.mu.Lock()
		mp.enabled = initResp.Enabled
		if initResp.SidebarNav != nil {
			mp.sidebarNav = initResp.SidebarNav
		}
		if initResp.CronJobs != nil {
			mp.cronJobs = initResp.CronJobs
		}
		mp.mu.Unlock()
	}
	return nil
}

// ---------------- 内部辅助方法 ----------------

func (m *Manager) findPlugin(id string) *managedPlugin {
	clean := strings.TrimSpace(id)
	if clean == "" {
		return nil
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if mp, ok := m.plugins[clean]; ok {
		return mp
	}
	// 大小写不敏感兜底（优先精确命中大驼峰 SeedCleaner / EmbyUserManager）
	for k, mp := range m.plugins {
		if strings.EqualFold(k, clean) {
			return mp
		}
	}
	return nil
}

func (m *Manager) runningHookPlugins(hook string) []*managedPlugin {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var targets []*managedPlugin
	for _, mp := range m.plugins {
		mp.mu.RLock()
		ok := mp.state == StateRunning && mp.client != nil && mp.manifest.HasHook(hook)
		mp.mu.RUnlock()
		if ok {
			targets = append(targets, mp)
		}
	}
	sort.Slice(targets, func(i, j int) bool {
		if targets[i].manifest.Order != targets[j].manifest.Order {
			return targets[i].manifest.Order < targets[j].manifest.Order
		}
		return targets[i].manifest.ID < targets[j].manifest.ID
	})
	return targets
}

func (m *Manager) registerPluginToken(mp *managedPlugin, token string) {
	m.mu.Lock()
	m.tokenIndex[token] = mp
	m.mu.Unlock()
}

func (m *Manager) unregisterPluginToken(token string) {
	m.mu.Lock()
	delete(m.tokenIndex, token)
	m.mu.Unlock()
}

func (m *Manager) logHost(level, scope, msg string, fields map[string]any) {
	if m.caps.LogSink != nil {
		m.caps.LogSink.WritePluginLog(scope, level, SanitizeLogText(msg), sanitizeFields(fields))
	}
}

func (m *Manager) getKV(ctx context.Context, ns, key string) (any, bool, error) {
	if m.caps.KV != nil {
		return m.caps.KV.GetPluginData(ctx, ns, key)
	}
	v, ok := m.memStore.GetPluginData(ns, key)
	return v, ok, nil
}

func (m *Manager) setKV(ctx context.Context, ns, key string, val any) error {
	if m.caps.KV != nil {
		return m.caps.KV.SetPluginData(ctx, ns, key, val)
	}
	m.memStore.SetPluginData(ns, key, val)
	return nil
}

func (m *Manager) deleteKV(ctx context.Context, ns, key string) error {
	if m.caps.KV != nil {
		return m.caps.KV.DeletePluginData(ctx, ns, key)
	}
	m.memStore.DeletePluginData(ns, key)
	return nil
}

func (m *Manager) deleteAllKV(ctx context.Context, ns string) error {
	if m.caps.KV != nil {
		return m.caps.KV.DeleteAllPluginData(ctx, ns)
	}
	m.memStore.DeleteAllPluginData(ns)
	return nil
}

func (m *Manager) getConfig(ctx context.Context, ns string) (map[string]any, error) {
	if m.caps.Config != nil {
		cfg, err := m.caps.Config.GetPluginConfig(ctx, ns)
		if err != nil {
			return nil, err
		}
		if cfg == nil {
			return map[string]any{}, nil
		}
		return cfg, nil
	}
	return m.memStore.GetPluginConfig(ns), nil
}

func (m *Manager) saveConfig(ctx context.Context, ns string, cfg map[string]any) error {
	if m.caps.Config != nil {
		return m.caps.Config.SavePluginConfig(ctx, ns, cfg)
	}
	m.memStore.SavePluginConfig(ns, cfg)
	return nil
}

func (m *Manager) deleteConfig(ctx context.Context, ns string) error {
	if m.caps.Config != nil {
		return m.caps.Config.DeletePluginConfig(ctx, ns)
	}
	m.memStore.DeletePluginConfig(ns)
	return nil
}
