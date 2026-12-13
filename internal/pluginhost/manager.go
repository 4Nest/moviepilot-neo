package pluginhost

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// 编译期断言：Manager 完整实现 L0 domain.PluginHostGateway 窄接口。
var _ domain.PluginHostGateway = (*Manager)(nil)

// PluginDetail 是面向管理端与前端工作台的完整插件运行状态视图（覆盖阶段 A/B/C/D 全量字段）。
type PluginDetail struct {
	domain.PluginInfo
	APIVersion         int                            `json:"api_version"`
	Runtime            string                         `json:"runtime"`
	Author             string                         `json:"author,omitempty"`
	AuthorURL          string                         `json:"author_url,omitempty"`
	Icon               string                         `json:"icon,omitempty"`
	Label              string                         `json:"label,omitempty"`
	Order              int                            `json:"order"`
	AuthLevel          int                            `json:"auth_level"`
	Enabled            bool                           `json:"enabled"`
	RenderMode         string                         `json:"render_mode"`
	ESMCSS             string                         `json:"esm_css,omitempty"`
	MountProtocol      string                         `json:"mount_protocol,omitempty"`
	AssetsVersion      string                         `json:"assets_version,omitempty"`
	TrustLevel         string                         `json:"trust_level"`                   // official | verified | community
	Publisher          string                         `json:"publisher,omitempty"`
	RegistryID         string                         `json:"registry_id,omitempty"`
	GrantStatus        string                         `json:"grant_status"`                  // granted | pending_grant
	GrantedPermissions []string                       `json:"granted_permissions,omitempty"`
	PendingPermissions []string                       `json:"pending_permissions,omitempty"`
	MissingBinaries    []string                       `json:"missing_binaries,omitempty"`
	BackupVersions     []string                       `json:"backup_versions,omitempty"`
	CanRollback        bool                           `json:"can_rollback"`
	Backups            []PluginBackupInfo             `json:"backups,omitempty"`
	WorkflowRefs       []WorkflowReference            `json:"workflow_refs,omitempty"`
	HTTPProxy          pluginsdk.HTTPProxySpec        `json:"http_proxy"`
	Hooks              []string                       `json:"hooks,omitempty"`
	Events             []string                       `json:"events,omitempty"`
	Exports            []string                       `json:"exports,omitempty"`
	WorkflowActions    []pluginsdk.WorkflowActionSpec `json:"workflow_actions,omitempty"`
	MCPTools           []pluginsdk.MCPToolSpec        `json:"mcp_tools,omitempty"`
	SidebarNav         []pluginsdk.SidebarNavItem     `json:"sidebar_nav,omitempty"`
	CronJobs           []pluginsdk.CronJobSpec        `json:"cron_jobs,omitempty"`
	ConsecutiveCrashes int                            `json:"consecutive_crashes"`
	LastError          string                         `json:"last_error,omitempty"`
}

// RegisteredWorkflowAction 描述插件注册给 L3 工作流引擎的自定义节点（类型名：plugin.<ID>.<ActionID>）。
type RegisteredWorkflowAction struct {
	Type        string                       `json:"type"` // plugin.<PluginID>.<ActionID>
	PluginID    string                       `json:"plugin_id"`
	PluginName  string                       `json:"plugin_name"`
	Running     bool                         `json:"running"`
	Enabled     bool                         `json:"enabled"`
	Spec        pluginsdk.WorkflowActionSpec `json:"spec"`
}

// RegisteredMCPTool 描述插件注册给 L4 MCP Server 的动态工具（名称：plugin_<id>_<tool>，≤64 字符）。
type RegisteredMCPTool struct {
	FullName       string                `json:"full_name"` // plugin_<id>_<tool>
	PluginID       string                `json:"plugin_id"`
	PluginName     string                `json:"plugin_name"`
	Running        bool                  `json:"running"`
	Enabled        bool                  `json:"enabled"`
	ReadOnly       bool                  `json:"read_only"`
	AllowedForUser bool                  `json:"allowed_for_user"` // 仅当 read_only=true 且插件权限已授权时为 true
	Spec           pluginsdk.MCPToolSpec `json:"spec"`
}

// SidebarNavEntry 是聚合后提供给前端主界面的侧栏插件入口。
type SidebarNavEntry struct {
	PluginID string `json:"plugin_id"`
	pluginsdk.SidebarNavItem
}

// ActionContext 携带发起插件动作的当前操作者、角色、跨插件调用方与链路追踪信息。
type ActionContext struct {
	Actor        string
	Role         string // admin | user | plugin
	IsSuperuser  bool
	TraceID      string
	CallerPlugin string
	CallDepth    int
}

type actionContextKey struct{}

// WithActionContext 在 ctx 中附带当前操作者身份（供 L4 API 路由与跨插件 RPC 调用 InvokeAction 时透传）。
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

// Manager 是 Go 外挂插件宿主内核，管理插件发现、授权快照、孤儿回收、子进程与内存看门狗、透明代理、
// /host/v1/* 海拉鲁级能力桥、L1 事件扇出与去中心化源分发引擎。
type Manager struct {
	cfg            Config
	caps           Capabilities
	memStore       *memoryKVConfigStore
	runDir         string
	pidDir         string
	hostSocketPath string
	hostListener   net.Listener
	hostServer     *http.Server
	proxySignKey   []byte

	mu                sync.RWMutex
	plugins           map[string]*managedPlugin // key: canonical Manifest.ID
	tokenIndex        map[string]*managedPlugin // key: active scoped token
	installLocks      map[string]*sync.Mutex    // key: canonical plugin ID（防并发安装）
	lifecycleListener func(pluginID, event string)
	closed            bool

	eventSeq      atomic.Uint64
	eventBusUnsub func()

	cronCancel context.CancelFunc
	cronDone   chan struct{}
}

// NewManager 创建插件宿主，启动宿主侧 /host/v1/* UDS 能力桥，回收上次残留孤儿进程组并清理过期临时文件。
func NewManager(cfg Config, caps Capabilities) (*Manager, error) {
	cfg.applyDefaults()
	runDir, pidDir, err := prepareRunAndPIDDirs(cfg.RunDir, cfg.PluginsDir)
	if err != nil {
		return nil, err
	}

	signKey := cfg.ProxySignSecret
	if len(signKey) == 0 {
		signKey = make([]byte, 32)
		if _, rErr := rand.Read(signKey); rErr != nil {
			return nil, fmt.Errorf("生成代理签名密钥失败: %w", rErr)
		}
	}

	m := &Manager{
		cfg:          cfg,
		caps:         caps,
		memStore:     newMemoryKVConfigStore(),
		runDir:       runDir,
		pidDir:       pidDir,
		proxySignKey: signKey,
		plugins:      make(map[string]*managedPlugin),
		tokenIndex:   make(map[string]*managedPlugin),
		installLocks: make(map[string]*sync.Mutex),
	}

	// A5 启动时安全回收前次崩溃残留的孤儿插件进程组
	ReapOrphanProcesses(m.pidDir, m.logHost)

	// B3 启动时清理 24 小时前的插件临时文件
	if cfgDir := m.configDir(); cfgDir != "" {
		cleanupStaleTempFiles(filepath.Join(cfgDir, "plugin_tmp"), 24*time.Hour)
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

	// B1 自动订阅 L1 EventBus 并按白名单有界队列扇出到插件
	bus := caps.EventBus
	if bus == nil && caps.Events != nil {
		if eb, ok := caps.Events.(domain.EventBus); ok {
			bus = eb
		}
	}
	if bus != nil {
		m.eventBusUnsub = m.BindEventBus(bus)
	}

	if cfg.EnableInternalCron {
		cronCtx, cancel := context.WithCancel(context.Background())
		m.cronCancel = cancel
		m.cronDone = make(chan struct{})
		go m.runCronLoop(cronCtx)
	}

	return m, nil
}

// SetLifecycleListener 注册插件生命周期事件回调（供 L4 MCP Server 在插件启停/安装/授权变更时推送 tools/list_changed）。
func (m *Manager) SetLifecycleListener(fn func(pluginID, event string)) {
	m.mu.Lock()
	m.lifecycleListener = fn
	m.mu.Unlock()
}

func (m *Manager) notifyLifecycle(pluginID, event string) {
	m.mu.RLock()
	fn := m.lifecycleListener
	m.mu.RUnlock()
	if fn != nil {
		fn(pluginID, event)
	}
}

// PIDDir 返回当前宿主存放孤儿回收 pidfile 的目录路径。
func (m *Manager) PIDDir() string {
	return m.pidDir
}

func (m *Manager) configDir() string {
	if strings.TrimSpace(m.cfg.ConfigDir) != "" {
		return m.cfg.ConfigDir
	}
	if strings.TrimSpace(m.cfg.PluginsDir) != "" {
		return filepath.Dir(m.cfg.PluginsDir)
	}
	return m.runDir
}

func (m *Manager) pluginInstallLock(pluginID string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	if lk, ok := m.installLocks[pluginID]; ok {
		return lk
	}
	lk := &sync.Mutex{}
	m.installLocks[pluginID] = lk
	return lk
}

// prepareRunAndPIDDirs 确保 UDS Socket 目录符合 macOS 104 字节上限，同时让 pids 目录保持跨重启确定性以便孤儿回收。
func prepareRunAndPIDDirs(preferredRunDir, pluginsDir string) (runDir, pidDir string, err error) {
	pref := strings.TrimSpace(preferredRunDir)
	if pref != "" {
		pidDir = filepath.Join(pref, "pids")
		if len(pref) <= 64 {
			runDir = pref
		} else {
			h := sha256.Sum256([]byte(pref))
			runDir = filepath.Join("/tmp", "mp-ph-"+hex.EncodeToString(h[:6]))
		}
	} else {
		h := sha256.Sum256([]byte(fmt.Sprintf("%s:%d:%d", pluginsDir, os.Getpid(), time.Now().UnixNano())))
		runDir = filepath.Join("/tmp", "mp-ph-"+hex.EncodeToString(h[:6]))
		if strings.TrimSpace(pluginsDir) != "" {
			pidDir = filepath.Join(filepath.Dir(pluginsDir), "run", "plugin_pids")
		} else {
			pidDir = filepath.Join(runDir, "pids")
		}
	}
	if err = os.MkdirAll(runDir, 0o700); err != nil {
		return "", "", fmt.Errorf("创建插件运行时 Socket 目录失败 (%s): %w", runDir, err)
	}
	if err = os.MkdirAll(pidDir, 0o700); err != nil {
		return "", "", fmt.Errorf("创建插件 PID 目录失败 (%s): %w", pidDir, err)
	}
	return runDir, pidDir, nil
}

// Discover 扫描 <CONFIG_DIR>/plugins/<dir>/manifest.yaml 并注册全部合法外挂插件（同时加载授权快照与探测外部依赖）。
func (m *Manager) Discover(ctx context.Context) ([]pluginsdk.Manifest, error) {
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
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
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

		var mp *managedPlugin
		m.mu.Lock()
		if existing, ok := m.plugins[manifest.ID]; ok {
			existing.mu.Lock()
			existing.dir = pluginDir
			existing.manifest = *manifest
			existing.mu.Unlock()
			mp = existing
		} else {
			mp = newManagedPlugin(pluginDir, *manifest)
			m.plugins[manifest.ID] = mp
		}
		m.mu.Unlock()

		// 加载或迁移授权快照与信任元数据
		m.ensureInitialGrantsAndMeta(ctx, mp)

		// 预探测外部二进制依赖，使未启动前列表即可感知依赖缺失
		resolvedBins, missingBins := probeRequiredBinaries(pluginDir, manifest.Requires.Binaries)
		mp.mu.Lock()
		mp.resolvedBins = resolvedBins
		mp.missingBinaries = missingBins
		if len(missingBins) > 0 && mp.state != StateRunning {
			mp.state = StateMissingDeps
			mp.lastError = "依赖缺失：" + strings.Join(missingBins, ", ")
		}
		mp.mu.Unlock()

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

func (m *Manager) registerOrUpdateManagedPlugin(dir string, manifest pluginsdk.Manifest, grantRec *PluginGrantRecord, meta InstalledPluginMeta) *managedPlugin {
	m.mu.Lock()
	mp, ok := m.plugins[manifest.ID]
	if !ok {
		mp = newManagedPlugin(dir, manifest)
		m.plugins[manifest.ID] = mp
	}
	m.mu.Unlock()

	resolvedBins, missingBins := probeRequiredBinaries(dir, manifest.Requires.Binaries)

	mp.mu.Lock()
	mp.dir = dir
	mp.manifest = manifest
	mp.sidebarNav = append([]pluginsdk.SidebarNavItem(nil), manifest.SidebarNav...)
	mp.cronJobs = append([]pluginsdk.CronJobSpec(nil), manifest.CronJobs...)
	mp.proxySem = make(chan struct{}, manifest.EffectiveMaxConcurrency())
	mp.meta = meta
	if grantRec != nil {
		cp := *grantRec
		cp.Granted = append([]string(nil), grantRec.Granted...)
		mp.grants = &cp
	} else {
		mp.grants = nil
	}
	mp.resolvedBins = resolvedBins
	mp.missingBinaries = missingBins
	mp.mu.Unlock()
	return mp
}

func (m *Manager) removePluginFromMemory(pluginID string) {
	m.mu.Lock()
	delete(m.plugins, pluginID)
	m.mu.Unlock()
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
	if mp.state == StateRunning && mp.runtime != nil {
		mp.mu.Unlock()
		return nil
	}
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
		if !errors.Is(err, ErrMissingDependencies) {
			mp.state = StateCrashed
		}
		mp.wantRunning = false
		mp.lastError = err.Error()
		mp.mu.Unlock()
		return err
	}

	mp.mu.Lock()
	mp.watchdogCancel = wdCancel
	mp.watchdogDone = wdDone
	pid := mp.manifest.ID
	mp.mu.Unlock()

	go m.runWatchdog(wdCtx, mp, waitCh, wdDone)
	m.notifyLifecycle(pid, "started")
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
	pid := mp.manifest.ID
	mp.mu.Unlock()

	if cancel != nil {
		cancel()
		if done != nil {
			<-done
		}
	} else {
		m.stopChildProcess(mp, nil)
	}
	m.notifyLifecycle(pid, "stopped")
	return nil
}

// ReloadPlugin 热重载单个插件（重新读取 manifest.yaml、刷新授权状态并重启子进程）。
func (m *Manager) ReloadPlugin(ctx context.Context, pluginID string) error {
	mp := m.findPlugin(pluginID)
	if mp == nil {
		_, _ = m.Discover(ctx)
		mp = m.findPlugin(pluginID)
		if mp == nil {
			return fmt.Errorf("未找到插件: %s", pluginID)
		}
	}

	canonicalID := mp.getManifest().ID
	if err := m.StopPlugin(ctx, canonicalID); err != nil {
		return err
	}

	mp.mu.RLock()
	manifestPath := filepath.Join(mp.dir, "manifest.yaml")
	mp.mu.RUnlock()
	if updated, err := pluginsdk.LoadManifestFile(manifestPath); err == nil {
		mp.mu.Lock()
		mp.manifest = *updated
		mp.mu.Unlock()
		m.ensureInitialGrantsAndMeta(ctx, mp)
	}

	if err := m.StartPlugin(ctx, canonicalID); err != nil {
		return err
	}
	if m.caps.Events != nil {
		m.caps.Events.Publish(ctx, domain.EventPluginReloaded, map[string]any{"plugin_id": canonicalID})
	}
	return nil
}

// ResetPlugin 清空单个插件配置与命名空间 KV 数据并重启。
func (m *Manager) ResetPlugin(ctx context.Context, pluginID string) error {
	mp := m.findPlugin(pluginID)
	if mp == nil {
		return fmt.Errorf("未找到插件: %s", pluginID)
	}
	manifest := mp.getManifest()
	_ = m.StopPlugin(ctx, manifest.ID)
	_ = m.deleteConfig(ctx, manifest.StorageNamespace)
	_ = m.deleteAllKV(ctx, manifest.StorageNamespace)
	return m.StartPlugin(ctx, manifest.ID)
}

// Shutdown 优雅收割全部插件子进程、解绑事件总线并关闭宿主能力桥。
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
	unsub := m.eventBusUnsub
	m.eventBusUnsub = nil
	m.mu.Unlock()

	if unsub != nil {
		unsub()
	}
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
			_ = m.StopPlugin(ctx, target.getManifest().ID)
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

// pluginRuntimeSnapshot 是纯内存轻快照，供 Cron 调度、侧栏导航、工作流动作与 MCP 工具发现使用，零 DB、零磁盘 I/O。
type pluginRuntimeSnapshot struct {
	id              string
	name            string
	version         string
	description     string
	order           int
	state           string
	enabled         bool
	storageNS       string
	permissions     []string
	hasESM          bool
	esmEntry        string
	grantStatus     string
	workflowActions []pluginsdk.WorkflowActionSpec
	mcpTools        []pluginsdk.MCPToolSpec
	sidebarNav      []pluginsdk.SidebarNavItem
	cronJobs        []pluginsdk.CronJobSpec
}

// resolvePluginAssetsCached 懒探测并缓存插件静态 UI 资源与版本哈希，避免高频读取重复 os.Stat 与 SHA-256。
func resolvePluginAssetsCached(mp *managedPlugin) (hasESM bool, esmEntry, esmCSS, assetsVer, icon string) {
	mp.mu.RLock()
	if mp.assetsCached {
		hasESM = mp.cachedHasESM
		esmEntry = mp.cachedESMEntry
		esmCSS = mp.cachedESMCSS
		assetsVer = mp.cachedAssetsV
		icon = mp.cachedIcon
		mp.mu.RUnlock()
		return
	}
	manifest := mp.manifest
	pluginDir := mp.dir
	mp.mu.RUnlock()

	if manifest.UI.ESMEntry != "" {
		if _, err := os.Stat(filepath.Join(pluginDir, filepath.FromSlash(manifest.UI.ESMEntry))); err == nil {
			hasESM = true
			esmEntry = "/api/v1/plugin/assets/" + manifest.ID + "/" + manifest.UI.ESMEntry
		}
	}
	if manifest.UI.ESMCSS != "" {
		if _, err := os.Stat(filepath.Join(pluginDir, filepath.FromSlash(manifest.UI.ESMCSS))); err == nil {
			esmCSS = "/api/v1/plugin/assets/" + manifest.ID + "/" + manifest.UI.ESMCSS
		}
	}
	assetsVer = ComputePluginAssetsVersion(pluginDir, manifest.Version, manifest.UI.ESMEntry, manifest.UI.ESMCSS)
	icon = resolvePluginIcon(pluginDir, manifest.Icon)

	mp.mu.Lock()
	mp.cachedHasESM = hasESM
	mp.cachedESMEntry = esmEntry
	mp.cachedESMCSS = esmCSS
	mp.cachedAssetsV = assetsVer
	mp.cachedIcon = icon
	mp.assetsCached = true
	mp.mu.Unlock()
	return
}

func (m *Manager) listPluginRuntimeSnapshots() []pluginRuntimeSnapshot {
	m.mu.RLock()
	list := make([]*managedPlugin, 0, len(m.plugins))
	for _, mp := range m.plugins {
		list = append(list, mp)
	}
	m.mu.RUnlock()

	out := make([]pluginRuntimeSnapshot, 0, len(list))
	for _, mp := range list {
		mp.mu.RLock()
		manifest := mp.manifest
		state := mp.state
		enabled := mp.enabled
		grants := mp.grants
		sidebarNav := append([]pluginsdk.SidebarNavItem(nil), mp.sidebarNav...)
		cronJobs := append([]pluginsdk.CronJobSpec(nil), mp.cronJobs...)
		cachedHasESM := mp.cachedHasESM
		cachedESMEntry := mp.cachedESMEntry
		assetsCached := mp.assetsCached
		mp.mu.RUnlock()

		hasESM, esmEntry := cachedHasESM, cachedESMEntry
		if !assetsCached {
			hasESM, esmEntry, _, _, _ = resolvePluginAssetsCached(mp)
		}
		grantStatus, _, _ := computeGrantState(manifest, grants)
		out = append(out, pluginRuntimeSnapshot{
			id:              manifest.ID,
			name:            manifest.Name,
			version:         manifest.Version,
			description:     manifest.Description,
			order:           manifest.Order,
			state:           state,
			enabled:         enabled,
			storageNS:       manifest.StorageNamespace,
			permissions:     append([]string(nil), manifest.Permissions...),
			hasESM:          hasESM,
			esmEntry:        esmEntry,
			grantStatus:     grantStatus,
			workflowActions: append([]pluginsdk.WorkflowActionSpec(nil), manifest.WorkflowActions...),
			mcpTools:        append([]pluginsdk.MCPToolSpec(nil), manifest.MCPTools...),
			sidebarNav:      sidebarNav,
			cronJobs:        cronJobs,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].order != out[j].order {
			return out[i].order < out[j].order
		}
		return out[i].id < out[j].id
	})
	return out
}

// ListPlugins 实现 domain.PluginHostGateway，返回全部插件运行态摘要（纯内存零 DB/磁盘开销）。
func (m *Manager) ListPlugins(_ context.Context) []domain.PluginInfo {
	snaps := m.listPluginRuntimeSnapshots()
	out := make([]domain.PluginInfo, 0, len(snaps))
	for _, s := range snaps {
		out = append(out, domain.PluginInfo{
			ID:               s.id,
			Name:             s.name,
			Version:          s.version,
			Description:      s.description,
			State:            s.state,
			Permissions:      s.permissions,
			HasESMUI:         s.hasESM,
			ESMEntry:         s.esmEntry,
			StorageNamespace: s.storageNS,
		})
	}
	return out
}

// GetPluginDetail 返回单个插件的完整运行态详情（大小写不敏感匹配 ID）。
func (m *Manager) GetPluginDetail(pluginID string) *PluginDetail {
	mp := m.findPlugin(pluginID)
	if mp == nil {
		return nil
	}
	d := m.buildPluginDetail(mp)
	return &d
}

// ListPluginDetails 返回包含信任等级、授权状态、依赖缺失、资产版本指纹、工作流/MCP 声明与备份在内的完整详情列表。
func (m *Manager) ListPluginDetails() []PluginDetail {
	m.mu.RLock()
	list := make([]*managedPlugin, 0, len(m.plugins))
	for _, mp := range m.plugins {
		list = append(list, mp)
	}
	m.mu.RUnlock()

	out := make([]PluginDetail, 0, len(list))
	for _, mp := range list {
		out = append(out, m.buildPluginDetail(mp))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Order != out[j].Order {
			return out[i].Order < out[j].Order
		}
		return out[i].ID < out[j].ID
	})
	return out
}

// resolvePluginIcon 只对外暴露真实可用的插件图标：远程/data URI 原样返回；本地相对路径仅在插件目录内确有该文件时返回，
// 否则回退到约定的 icon.png（存在时）或空串，避免前端为 manifest 声明但未随包分发的图标发起必然 404 的请求。
func resolvePluginIcon(pluginDir, icon string) string {
	icon = strings.TrimSpace(icon)
	lower := strings.ToLower(icon)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "data:image/") {
		return icon
	}
	localAssetExists := func(rel string) bool {
		clean := strings.TrimPrefix(filepath.ToSlash(filepath.Clean("/"+rel)), "/")
		if clean == "" || clean == "." || strings.HasPrefix(clean, "..") {
			return false
		}
		st, err := os.Stat(filepath.Join(pluginDir, filepath.FromSlash(clean)))
		return err == nil && !st.IsDir()
	}
	if icon != "" && localAssetExists(icon) {
		return icon
	}
	if localAssetExists("icon.png") {
		return "icon.png"
	}
	return ""
}

func (m *Manager) buildPluginDetail(mp *managedPlugin) PluginDetail {
	mp.mu.RLock()
	manifest := mp.manifest
	state := mp.state
	enabled := mp.enabled
	grants := mp.grants
	meta := mp.meta
	missingBins := append([]string(nil), mp.missingBinaries...)
	sidebarNav := append([]pluginsdk.SidebarNavItem(nil), mp.sidebarNav...)
	cronJobs := append([]pluginsdk.CronJobSpec(nil), mp.cronJobs...)
	crashes := mp.consecutiveCrashes
	lastErr := mp.lastError
	mp.mu.RUnlock()

	hasESM, esmEntry, esmCSS, assetsVer, icon := resolvePluginAssetsCached(mp)
	trustLevel := meta.TrustLevel
	if trustLevel == "" {
		if isBuiltinOfficialPlugin(manifest.ID) {
			trustLevel = pluginsdk.TrustLevelOfficial
		} else {
			trustLevel = pluginsdk.TrustLevelCommunity
		}
	}
	mountProtocol := manifest.UI.MountProtocol
	if mountProtocol == "" {
		if trustLevel == pluginsdk.TrustLevelCommunity {
			mountProtocol = pluginsdk.MountProtocolIframe
		} else if isBuiltinOfficialPlugin(manifest.ID) {
			mountProtocol = pluginsdk.MountProtocolLegacyReact
		} else {
			mountProtocol = pluginsdk.MountProtocolMount
		}
	}

	grantStatus, grantedPerms, pendingPerms := computeGrantState(manifest, grants)
	backups, _ := m.ListBackups(manifest.ID)
	backupVersions := make([]string, 0, len(backups))
	for _, b := range backups {
		backupVersions = append(backupVersions, b.Version)
	}
	var wfRefs []WorkflowReference
	if m.caps.WorkflowRefs != nil {
		wfRefs, _ = m.caps.WorkflowRefs.FindPluginWorkflowRefs(context.Background(), manifest.ID)
	}

	return PluginDetail{
		PluginInfo: domain.PluginInfo{
			ID:               manifest.ID,
			Name:             manifest.Name,
			Version:          manifest.Version,
			Description:      manifest.Description,
			State:            state,
			Permissions:      append([]string(nil), manifest.Permissions...),
			HasESMUI:         hasESM,
			ESMEntry:         esmEntry,
			StorageNamespace: manifest.StorageNamespace,
		},
		APIVersion:         manifest.APIVersion,
		Runtime:            manifest.Runtime,
		Author:             manifest.Author,
		AuthorURL:          manifest.AuthorURL,
		Icon:               icon,
		Label:              manifest.Label,
		Order:              manifest.Order,
		AuthLevel:          manifest.AuthLevel,
		Enabled:            enabled,
		RenderMode:         manifest.UI.Mode,
		ESMCSS:             esmCSS,
		MountProtocol:      mountProtocol,
		AssetsVersion:      assetsVer,
		TrustLevel:         trustLevel,
		Publisher:          meta.Publisher,
		RegistryID:         meta.RegistryID,
		GrantStatus:        grantStatus,
		GrantedPermissions: grantedPerms,
		PendingPermissions: pendingPerms,
		MissingBinaries:    missingBins,
		BackupVersions:     backupVersions,
		CanRollback:        len(backups) > 0,
		Backups:            backups,
		WorkflowRefs:       wfRefs,
		HTTPProxy:          manifest.HTTPProxy,
		Hooks:              append([]string(nil), manifest.Hooks...),
		Events:             append([]string(nil), manifest.Events...),
		Exports:            append([]string(nil), manifest.Exports...),
		WorkflowActions:    append([]pluginsdk.WorkflowActionSpec(nil), manifest.WorkflowActions...),
		MCPTools:           append([]pluginsdk.MCPToolSpec(nil), manifest.MCPTools...),
		SidebarNav:         sidebarNav,
		CronJobs:           cronJobs,
		ConsecutiveCrashes: crashes,
		LastError:          lastErr,
	}
}

// GetSidebarNav 聚合已启用运行中插件声明的侧栏导航项（纯内存读取，非超管自动过滤 admin/manage 与 system 分组）。
func (m *Manager) GetSidebarNav(isSuperuser bool) []SidebarNavEntry {
	snaps := m.listPluginRuntimeSnapshots()
	var items []SidebarNavEntry
	for _, s := range snaps {
		if s.state != StateRunning || !s.enabled {
			continue
		}
		for _, nav := range s.sidebarNav {
			if !isSuperuser && (nav.Permission == "admin" || nav.Permission == "manage" || nav.Section == "system") {
				continue
			}
			items = append(items, SidebarNavEntry{
				PluginID:       s.id,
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

// ---------------- L3 工作流与 L4 MCP 生态挂点 ----------------

// ListWorkflowActions 返回全部已安装插件声明的工作流自定义动作（纯内存读取，节点类型：plugin.<ID>.<ActionID>）。
func (m *Manager) ListWorkflowActions() []RegisteredWorkflowAction {
	snaps := m.listPluginRuntimeSnapshots()
	var out []RegisteredWorkflowAction
	for _, s := range snaps {
		for _, spec := range s.workflowActions {
			out = append(out, RegisteredWorkflowAction{
				Type:       "plugin." + s.id + "." + spec.ID,
				PluginID:   s.id,
				PluginName: s.name,
				Running:    s.state == StateRunning,
				Enabled:    s.state == StateRunning && s.enabled,
				Spec:       spec,
			})
		}
	}
	return out
}

// InvokeWorkflowAction 执行插件声明的工作流动作；若插件未安装或未启用，返回明确错误「插件 X 未启用」。
func (m *Manager) InvokeWorkflowAction(ctx context.Context, pluginID, actionID string, params map[string]any, wfCtx map[string]any) (map[string]any, error) {
	mp := m.findPlugin(pluginID)
	if mp == nil {
		return nil, fmt.Errorf("插件 %s 未启用", pluginID)
	}
	mp.mu.RLock()
	manifest := mp.manifest
	state := mp.state
	enabled := mp.enabled
	mp.mu.RUnlock()

	if state != StateRunning || !enabled {
		return nil, fmt.Errorf("插件 %s 未启用", manifest.ID)
	}
	var matched *pluginsdk.WorkflowActionSpec
	for i := range manifest.WorkflowActions {
		if manifest.WorkflowActions[i].ID == actionID {
			matched = &manifest.WorkflowActions[i]
			break
		}
	}
	if matched == nil {
		return nil, fmt.Errorf("插件 %s 未注册工作流动作 %s", manifest.ID, actionID)
	}
	body, err := json.Marshal(map[string]any{
		"action_id": actionID,
		"params":    params,
		"context":   wfCtx,
	})
	if err != nil {
		return nil, err
	}
	status, respRaw, _, err := m.InvokeAction(ctx, manifest.ID, matched.Action, http.MethodPost, body, nil)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, fmt.Errorf("插件工作流动作返回 HTTP %d: %s", status, strings.TrimSpace(string(respRaw)))
	}
	var out map[string]any
	if len(respRaw) > 0 && json.Unmarshal(respRaw, &out) == nil {
		if okVal, exists := out["success"]; exists {
			if okBool, isBool := okVal.(bool); isBool && !okBool {
				msg, _ := out["message"].(string)
				if msg == "" {
					msg = "插件工作流动作执行失败"
				}
				return out, errors.New(msg)
			}
		}
		return out, nil
	}
	return map[string]any{"raw": string(respRaw)}, nil
}

// ListMCPTools 返回全部已运行插件声明的 MCP 工具列表（纯内存读取，名称严格符合 [a-zA-Z0-9_-] 且 ≤ 64 字符）。
func (m *Manager) ListMCPTools() []RegisteredMCPTool {
	snaps := m.listPluginRuntimeSnapshots()
	var out []RegisteredMCPTool
	for _, s := range snaps {
		if s.state != StateRunning || !s.enabled {
			continue
		}
		fullyGranted := s.grantStatus == GrantStatusGranted
		for _, spec := range s.mcpTools {
			out = append(out, RegisteredMCPTool{
				FullName:       pluginsdk.FormatMCPToolName(s.id, spec.Name),
				PluginID:       s.id,
				PluginName:     s.name,
				Running:        true,
				Enabled:        true,
				ReadOnly:       spec.ReadOnly,
				AllowedForUser: spec.ReadOnly && fullyGranted,
				Spec:           spec,
			})
		}
	}
	return out
}

// InvokeMCPTool 执行插件声明的 MCP 工具。
func (m *Manager) InvokeMCPTool(ctx context.Context, pluginID, toolName string, args map[string]any, actor ProxyActor) (any, error) {
	mp := m.findPlugin(pluginID)
	if mp == nil {
		return nil, fmt.Errorf("插件 %s 未运行", pluginID)
	}
	mp.mu.RLock()
	manifest := mp.manifest
	state := mp.state
	enabled := mp.enabled
	mp.mu.RUnlock()

	if state != StateRunning || !enabled {
		return nil, fmt.Errorf("插件 %s 未启用", manifest.ID)
	}
	var matched *pluginsdk.MCPToolSpec
	for i := range manifest.MCPTools {
		if manifest.MCPTools[i].Name == toolName {
			matched = &manifest.MCPTools[i]
			break
		}
	}
	if matched == nil {
		return nil, fmt.Errorf("插件 %s 未声明 MCP 工具 %s", manifest.ID, toolName)
	}
	body, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	callCtx := WithActionContext(ctx, ActionContext{
		Actor:       actor.Username,
		Role:        actor.Role,
		IsSuperuser: actor.IsSuperuser,
		TraceID:     actor.TraceID,
	})
	status, respRaw, _, err := m.InvokeAction(callCtx, manifest.ID, matched.Action, http.MethodPost, body, nil)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, fmt.Errorf("插件 MCP 工具返回 HTTP %d: %s", status, strings.TrimSpace(string(respRaw)))
	}
	var parsed any
	if len(respRaw) > 0 && json.Unmarshal(respRaw, &parsed) == nil {
		return parsed, nil
	}
	return string(respRaw), nil
}

// ---------------- 同步拦截 Hook（800ms 硬超时熔断）与事件同步派发 ----------------

// InvokeAuthIntercept 实现 domain.PluginHookInvoker：超管无条件跳过，800ms 硬超时自动放行。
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
		rt := mp.runtime
		pid := mp.manifest.ID
		mp.mu.RUnlock()
		if rt == nil {
			continue
		}

		hCtx, cancel := context.WithTimeout(ctx, m.cfg.HookTimeout)
		var resp pluginsdk.HookResponse
		err := callPluginJSON(hCtx, rt.Client(), rt.Token(), http.MethodPost, "/_internal/hook/auth", req, &resp)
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

// InvokeSubscribeIntercept 实现 domain.PluginHookInvoker：超管无条件跳过，800ms 硬超时自动放行。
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
		rt := mp.runtime
		pid := mp.manifest.ID
		mp.mu.RUnlock()
		if rt == nil {
			continue
		}

		hCtx, cancel := context.WithTimeout(ctx, m.cfg.HookTimeout)
		var resp pluginsdk.HookResponse
		err := callPluginJSON(hCtx, rt.Client(), rt.Token(), http.MethodPost, "/_internal/hook/subscribe", req, &resp)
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

// DispatchEvent 向声明订阅了对应事件（hooks 或 events）的运行中插件同步投递事件（带单调 seq 与 2s 超时）。
func (m *Manager) DispatchEvent(ctx context.Context, ev pluginsdk.PluginEvent) {
	if ev.Seq == 0 {
		ev.Seq = m.eventSeq.Add(1)
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	targets := m.runningEventPlugins(ev.Type)
	for _, mp := range targets {
		mp.mu.RLock()
		rt := mp.runtime
		pid := mp.manifest.ID
		mp.mu.RUnlock()
		if rt == nil {
			continue
		}

		evCtx, cancel := context.WithTimeout(ctx, EventDeliveryTimeout)
		err := callPluginJSON(evCtx, rt.Client(), rt.Token(), http.MethodPost, "/_internal/event", ev, nil)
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
	rt := mp.runtime
	state := mp.state
	manifest := mp.manifest
	mp.mu.RUnlock()

	if state != StateRunning || rt == nil || rt.Client() == nil {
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
	if err := callPluginJSON(ctx, rt.Client(), rt.Token(), http.MethodGet, "/_internal/ui-schema", nil, &schema); err != nil {
		return nil, err
	}
	return schema, nil
}

// InvokeAction 实现 domain.PluginHostGateway，将 /api/v1/plugin/{id}/action/* 或跨插件 RPC 透传至插件 UDS。
func (m *Manager) InvokeAction(ctx context.Context, pluginID, action string, method string, body []byte, query map[string]string) (int, []byte, string, error) {
	mp := m.findPlugin(pluginID)
	if mp == nil {
		return http.StatusNotFound, []byte(`{"success":false,"message":"插件不存在"}`), "application/json; charset=utf-8", fmt.Errorf("插件不存在: %s", pluginID)
	}
	mp.mu.RLock()
	rt := mp.runtime
	state := mp.state
	pid := mp.manifest.ID
	mp.mu.RUnlock()

	if state != StateRunning || rt == nil || rt.Client() == nil {
		return http.StatusServiceUnavailable, []byte(`{"success":false,"message":"插件未运行"}`), "application/json; charset=utf-8", fmt.Errorf("插件 %s 当前未运行 (%s)", pid, state)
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
	req.Header.Set(pluginsdk.HeaderPluginToken, rt.Token())
	req.Header.Set(pluginsdk.HeaderMPPluginToken, rt.Token())
	if len(body) > 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	ac := actionContextFrom(ctx)
	if ac.Actor != "" {
		req.Header.Set(pluginsdk.HeaderActor, ac.Actor)
	}
	if ac.Role != "" {
		req.Header.Set(pluginsdk.HeaderRole, ac.Role)
	}
	if ac.IsSuperuser {
		req.Header.Set(pluginsdk.HeaderIsSuperuser, "true")
	}
	if ac.TraceID != "" {
		req.Header.Set(pluginsdk.HeaderTraceID, ac.TraceID)
	}
	if ac.CallerPlugin != "" {
		req.Header.Set(pluginsdk.HeaderCallerPlugin, ac.CallerPlugin)
	}
	if ac.CallDepth > 0 {
		req.Header.Set(pluginsdk.HeaderCallDepth, strconv.Itoa(ac.CallDepth))
	}

	resp, err := rt.Client().Do(req)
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

// ServeAsset 安全托管插件静态资产（/api/v1/plugin/assets/{id}/{relPath...}），支持 ?v=<version>-<sha8> 强缓存。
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
	manifest := mp.manifest
	mp.mu.RUnlock()

	cleanRel := filepath.Clean("/" + relPath)
	cleanRel = strings.TrimPrefix(cleanRel, "/")
	if cleanRel == "" || cleanRel == "." || strings.HasPrefix(cleanRel, "..") {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	// 严禁对外暴露插件二进制与 manifest 清单本身
	if cleanRel == "manifest.yaml" || cleanRel == filepath.ToSlash(manifest.Binary) {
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
	case ".html":
		ct = "text/html; charset=utf-8"
	case ".json", ".map":
		ct = "application/json; charset=utf-8"
	case ".svg":
		ct = "image/svg+xml"
	default:
		if ct == "" {
			ct = "application/octet-stream"
		}
	}

	assetsVer := ComputePluginAssetsVersion(pluginDir, manifest.Version, manifest.UI.ESMEntry, manifest.UI.ESMCSS)
	etag := fmt.Sprintf(`W/"%s-%d-%d"`, assetsVer, info.Size(), info.ModTime().Unix())
	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("ETag", etag)
	qv := r.URL.Query().Get("v")
	if qv != "" && (qv == assetsVer || qv == manifest.Version) {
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
	rt := mp.runtime
	state := mp.state
	mp.mu.RUnlock()
	if state != StateRunning || rt == nil || rt.Client() == nil {
		return fmt.Errorf("插件 %s 未运行", pluginID)
	}
	return callPluginJSON(ctx, rt.Client(), rt.Token(), http.MethodPost, "/_internal/cron/"+url.PathEscape(jobID), pluginsdk.CronTriggerRequest{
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
			snaps := m.listPluginRuntimeSnapshots()
			for _, s := range snaps {
				if s.state != StateRunning || !s.enabled {
					continue
				}
				for _, job := range s.cronJobs {
					if strings.TrimSpace(job.Expr) == "" {
						continue
					}
					sched, err := parseCronExpr(job.Expr)
					if err != nil || !sched.Matches(now) {
						continue
					}
					fireKey := s.id + ":" + job.ID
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
					}(s.id, job.ID)
				}
			}
		}
	}
}

// GetPluginConfig 读取指定插件配置（供 L4 /api/v1/plugin/{id} GET 兼容使用）。
func (m *Manager) GetPluginConfig(ctx context.Context, pluginID string) (map[string]any, error) {
	ns := pluginID
	if mp := m.findPlugin(pluginID); mp != nil {
		ns = mp.getManifest().StorageNamespace
	}
	return m.getConfig(ctx, ns)
}

// SavePluginConfig 保存配置并实时向运行中插件重发 Init 热生效。
func (m *Manager) SavePluginConfig(ctx context.Context, pluginID string, cfg map[string]any) error {
	mp := m.findPlugin(pluginID)
	ns := pluginID
	if mp != nil {
		ns = mp.getManifest().StorageNamespace
	}
	if err := m.saveConfig(ctx, ns, cfg); err != nil {
		return err
	}
	if mp == nil {
		return nil
	}
	mp.mu.RLock()
	rt := mp.runtime
	state := mp.state
	manifest := mp.manifest
	mp.mu.RUnlock()
	if state == StateRunning && rt != nil && rt.Client() != nil {
		dataDir, tempDir, _ := ensurePluginPrivateDirs(m.configDir(), manifest.ID)
		var initResp pluginsdk.InitResponse
		if err := callPluginJSON(ctx, rt.Client(), rt.Token(), http.MethodPost, "/_internal/init", pluginsdk.InitRequest{
			PluginID:         manifest.ID,
			StorageNamespace: manifest.StorageNamespace,
			Superuser:        m.cfg.Superuser,
			CoreVersion:      m.cfg.CoreVersion,
			DataDir:          dataDir,
			TempDir:          tempDir,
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
		m.notifyLifecycle(manifest.ID, "config_updated")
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
		ok := mp.state == StateRunning && mp.runtime != nil && mp.manifest.HasHook(hook)
		mp.mu.RUnlock()
		if ok {
			targets = append(targets, mp)
		}
	}
	sort.Slice(targets, func(i, j int) bool {
		mi := targets[i].getManifest()
		mj := targets[j].getManifest()
		if mi.Order != mj.Order {
			return mi.Order < mj.Order
		}
		return mi.ID < mj.ID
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
