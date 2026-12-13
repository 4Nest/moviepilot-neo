package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// ==================== 外部业务依赖窄接口（由 L4 装配，严禁导入 chain / scheduler） ====================

// ExistMediaInfo 描述媒体库存在性查询结果。
type ExistMediaInfo struct {
	Exists      bool          `json:"exists"`
	QueryFailed bool          `json:"query_failed,omitempty"`
	Server      string        `json:"server,omitempty"`
	ServerType  string        `json:"server_type,omitempty"`
	ItemID      string        `json:"item_id,omitempty"`
	Seasons     map[int][]int `json:"seasons,omitempty"`
}

// RSSItem 表示单条 RSS 解析结果。
type RSSItem struct {
	Title       string     `json:"title"`
	Description string     `json:"description,omitempty"`
	Enclosure   string     `json:"enclosure,omitempty"`
	Link        string     `json:"link,omitempty"`
	Size        int64      `json:"size,omitempty"`
	Labels      []string   `json:"labels,omitempty"`
	PubDate     *time.Time `json:"pubdate,omitempty"`
}

// RSSRequest 表示获取 RSS 的请求参数。
type RSSRequest struct {
	URL     string            `json:"url"`
	Proxy   bool              `json:"proxy,omitempty"`
	Timeout int               `json:"timeout,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

// DownloadAddRequest 表示添加单条下载的请求参数。
type DownloadAddRequest struct {
	Torrent          TorrentContext `json:"torrent"`
	Downloader       string         `json:"downloader,omitempty"`
	SavePath         string         `json:"save_path,omitempty"`
	Labels           string         `json:"labels,omitempty"`
	OnlyLack         bool           `json:"only_lack,omitempty"`
	ExistingEpisodes []int          `json:"existing_episodes,omitempty"`
}

// SubscribeAddRequest 表示新增订阅请求参数。
type SubscribeAddRequest struct {
	Media    domain.MediaInfo `json:"media"`
	Username string           `json:"username,omitempty"`
}

// MediaGateway 抽象媒体识别、刮削、库存检查与榜单拉取能力。
type MediaGateway interface {
	RecognizeByMeta(ctx context.Context, meta *domain.ParsedMedia) (*domain.MediaInfo, error)
	RecognizeByPath(ctx context.Context, filePath string) (*domain.ParsedMedia, *domain.MediaInfo, error)
	ScrapeMetadata(ctx context.Context, file FileItem, meta *domain.ParsedMedia, media *domain.MediaInfo) error
	MediaExists(ctx context.Context, media *domain.MediaInfo) (*ExistMediaInfo, error)
	FetchRanking(ctx context.Context, apiPath string) ([]domain.MediaInfo, error)
	FetchCustomAPI(ctx context.Context, safeAPIPath string) ([]domain.MediaInfo, error)
}

// SearchGateway 抽象站点种子检索能力。
type SearchGateway interface {
	SearchByTitle(ctx context.Context, title string, sites []int64) ([]TorrentContext, error)
	SearchByMedia(ctx context.Context, media domain.MediaInfo, sites []int64) ([]TorrentContext, error)
}

// RSSGateway 抽象 RSS 拉取与解析能力。
type RSSGateway interface {
	FetchRSS(ctx context.Context, req RSSRequest) ([]RSSItem, error)
}

// DownloadGateway 抽象下载器添加与状态查询能力。
type DownloadGateway interface {
	DownloadSingle(ctx context.Context, req DownloadAddRequest) (downloadID string, err error)
	ListTorrents(ctx context.Context, hashes []string, downloader string) ([]DownloadTask, error)
}

// SubscribeGateway 抽象订阅查重与创建能力。
type SubscribeGateway interface {
	Exists(ctx context.Context, media domain.MediaInfo) (bool, error)
	Add(ctx context.Context, req SubscribeAddRequest) (*SubscribeItem, error)
}

// StorageGateway 抽象本地/云端存储目录扫描与文件存在检查能力。
type StorageGateway interface {
	GetFileItem(ctx context.Context, storage, dirPath string) (*FileItem, error)
	ListFiles(ctx context.Context, item FileItem, recursive bool) ([]FileItem, error)
	Exists(ctx context.Context, item FileItem) (bool, error)
}

// TransferGateway 抽象文件整理与防重检查能力。
type TransferGateway interface {
	IsTransferred(ctx context.Context, filePath, storage string) (bool, error)
	Transfer(ctx context.Context, item FileItem) error
}

// PluginActionSpec 描述由运行中或已安装插件声明的工作流自定义节点（类型名：plugin.<ID>.<ActionID>）。
type PluginActionSpec struct {
	Type        string         `json:"type"`
	PluginID    string         `json:"plugin_id"`
	ActionID    string         `json:"action_id"`
	PluginName  string         `json:"plugin_name,omitempty"`
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	Running     bool           `json:"running"`
	Enabled     bool           `json:"enabled"`
	DefaultData map[string]any `json:"default_data,omitempty"`
	InputSchema map[string]any `json:"input_schema,omitempty"`
}

// PluginActionGateway 是 L3 面向插件自定义工作流节点的窄接口（严禁直接导入 internal/pluginhost，由 L4 装配）。
type PluginActionGateway interface {
	ListPluginActions() []PluginActionSpec
	InvokePluginAction(ctx context.Context, pluginID, actionID string, params map[string]any, wfCtx map[string]any) (map[string]any, error)
}

// ParsePluginActionType 解析插件工作流节点类型（格式：plugin.<ID>.<ActionID>）。
func ParsePluginActionType(actionType string) (pluginID, actionID string, ok bool) {
	trimmed := strings.TrimSpace(actionType)
	if !strings.HasPrefix(trimmed, "plugin.") {
		return "", "", false
	}
	rest := strings.TrimPrefix(trimmed, "plugin.")
	parts := strings.SplitN(rest, ".", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	pid := strings.TrimSpace(parts[0])
	aid := strings.TrimSpace(parts[1])
	if pid == "" || aid == "" {
		return "", "", false
	}
	return pid, aid, true
}

// ActionDeps 集中注入工作流 15 个内置 Action 与插件自定义节点所需的全部外部窄接口（允许单测自由 mock 与 L4 统一装配）。
type ActionDeps struct {
	ConfigStore    domain.SystemConfigStore
	Recognizer     domain.MediaRecognizer
	TorrentFilter  domain.TorrentFilter
	PluginGateway  domain.PluginHostGateway
	PluginActions  PluginActionGateway
	EventPublisher domain.EventPublisher
	Notifier       domain.NotificationSender
	Logger         *slog.Logger

	Media     MediaGateway
	Search    SearchGateway
	RSS       RSSGateway
	Download  DownloadGateway
	Subscribe SubscribeGateway
	Storage   StorageGateway
	Transfer  TransferGateway

	Superuser     string
	MediaExts     []string
	WorkflowLink  string
	Clock         func() time.Time
	BetweenSearch time.Duration // FetchTorrentsAction media 模式站点间隔（测试可设 0）
}

func (d *ActionDeps) now() time.Time {
	if d != nil && d.Clock != nil {
		return d.Clock()
	}
	return time.Now()
}

func (d *ActionDeps) allowedMediaExts() map[string]struct{} {
	exts := []string{
		".mp4", ".mkv", ".ts", ".iso", ".rmvb", ".avi", ".mov", ".mpeg", ".mpg", ".wmv", ".3gp", ".asf", ".m4v", ".flv", ".m2ts", ".strm", ".tp", ".f4v",
		".srt", ".ass", ".ssa", ".sup", ".sub", ".vtt",
		".flac", ".mp3", ".aac", ".m4a", ".wav", ".ogg",
	}
	if d != nil && len(d.MediaExts) > 0 {
		exts = d.MediaExts
	}
	out := make(map[string]struct{}, len(exts))
	for _, e := range exts {
		low := strings.ToLower(strings.TrimSpace(e))
		if low != "" {
			if !strings.HasPrefix(low, ".") {
				low = "." + low
			}
			out[low] = struct{}{}
		}
	}
	return out
}

// ==================== 运行期状态持久化辅具（支持 execution_state 持久化） ====================

// StateAccess 为动作提供线程安全的增量基线与动作级去重缓存读写（落盘到 ExecutionState）。
type StateAccess struct {
	mu          sync.Mutex
	incremental map[string]*IncrementalState
	actionCache map[string][]string
}

// NewStateAccess 从已有的 ExecutionState 初始化运行期持久化状态访问器。
func NewStateAccess(state *ExecutionState) *StateAccess {
	sa := &StateAccess{
		incremental: make(map[string]*IncrementalState),
		actionCache: make(map[string][]string),
	}
	if state != nil {
		for k, v := range state.Incremental {
			if v != nil {
				sa.incremental[k] = cloneViaJSON(v)
			}
		}
		for k, v := range state.ActionCache {
			cp := make([]string, len(v))
			copy(cp, v)
			sa.actionCache[k] = cp
		}
	}
	return sa
}

// CheckCache 检查指定动作是否已处理过指定 key。
func (s *StateAccess) CheckCache(actionID, key string) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, existing := range s.actionCache[actionID] {
		if existing == key {
			return true
		}
	}
	return false
}

// SaveCache 记录已处理 key（按最大 3000 条滚动裁剪避免无限膨胀）。
func (s *StateAccess) SaveCache(actionID, key string) {
	if s == nil || key == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	list := s.actionCache[actionID]
	for _, existing := range list {
		if existing == key {
			return
		}
	}
	list = append(list, key)
	if len(list) > MaxSeenFingerprints {
		list = list[len(list)-MaxSeenFingerprints:]
	}
	s.actionCache[actionID] = list
}

// FilterIncremental 线程安全地对指定动作执行增量基线过滤。
func (s *StateAccess) FilterIncremental(actionID, scopeSig string, torrents []TorrentContext, now time.Time) ([]TorrentContext, bool, int) {
	if s == nil {
		tmp := make(map[string]*IncrementalState)
		return FilterIncremental(tmp, actionID, scopeSig, torrents, now, MaxSeenFingerprints)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return FilterIncremental(s.incremental, actionID, scopeSig, torrents, now, MaxSeenFingerprints)
}

// SnapshotIncremental 导出增量状态深拷贝供持久化写入 execution_state。
func (s *StateAccess) SnapshotIncremental() map[string]*IncrementalState {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.incremental) == 0 {
		return nil
	}
	out := make(map[string]*IncrementalState, len(s.incremental))
	for k, v := range s.incremental {
		out[k] = cloneViaJSON(v)
	}
	return out
}

// SnapshotActionCache 导出动作缓存深拷贝供持久化写入 execution_state。
func (s *StateAccess) SnapshotActionCache() map[string][]string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.actionCache) == 0 {
		return nil
	}
	out := make(map[string][]string, len(s.actionCache))
	for k, v := range s.actionCache {
		cp := make([]string, len(v))
		copy(cp, v)
		out[k] = cp
	}
	return out
}

// ==================== ActionHandler 与 15 内置节点注册表 ====================

// ActionRequest 封装单次动作执行入参。
type ActionRequest struct {
	WorkflowID int64
	Action     Action
	Context    *ActionContext
	Inputs     map[string]any
	Runtime    map[string]any
	Deps       *ActionDeps
	State      *StateAccess
}

// ActionHandler 定义所有工作流动作节点实现的统一接口。
type ActionHandler interface {
	Type() string
	Name() string
	Description() string
	Contract() ActionContract
	DefaultData() map[string]any
	Execute(ctx context.Context, req ActionRequest) ActionResult
}

// Registry 管理所有已注册工作流动作定义（默认包含全部 15 个内置 Action，并动态合并 plugin.<ID>.<ActionID>）。
type Registry struct {
	mu       sync.RWMutex
	handlers map[string]ActionHandler
	order    []string
	pluginGW PluginActionGateway
}

// SetPluginActionGateway 绑定 L3 插件动作窄接口，使 Registry 自动发现与分发 plugin.<ID>.<ActionID> 节点。
func (r *Registry) SetPluginActionGateway(gw PluginActionGateway) {
	if r == nil {
		return
	}
	r.mu.Lock()
	r.pluginGW = gw
	r.mu.Unlock()
}

// PluginActionGateway 返回当前绑定的插件动作窄接口。
func (r *Registry) PluginActionGateway() PluginActionGateway {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.pluginGW
}

// BuiltinActionTypes 全部 15 个内置 Action 类型名称（按字母顺序）。
var BuiltinActionTypes = []string{
	"AddDownloadAction",
	"AddSubscribeAction",
	"FetchDownloadsAction",
	"FetchMediasAction",
	"FetchRssAction",
	"FetchTorrentsAction",
	"FilterMediasAction",
	"FilterTorrentsAction",
	"InvokePluginAction",
	"NoteAction",
	"ScanFileAction",
	"ScrapeFileAction",
	"SendEventAction",
	"SendMessageAction",
	"TransferFileAction",
}

// NewRegistry 创建并预注册全部 15 个内置 Action 节点的注册表。
func NewRegistry() *Registry {
	r := &Registry{
		handlers: make(map[string]ActionHandler, len(BuiltinActionTypes)),
	}
	builtins := []ActionHandler{
		addDownloadAction{},
		addSubscribeAction{},
		fetchDownloadsAction{},
		fetchMediasAction{},
		fetchRssAction{},
		fetchTorrentsAction{},
		filterMediasAction{},
		filterTorrentsAction{},
		invokePluginAction{},
		noteAction{},
		scanFileAction{},
		scrapeFileAction{},
		sendEventAction{},
		sendMessageAction{},
		transferFileAction{},
	}
	for _, h := range builtins {
		r.Register(h)
	}
	return r
}

// Register 注册或覆盖一个动作处理器。
func (r *Registry) Register(h ActionHandler) {
	if h == nil || h.Type() == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.handlers[h.Type()]; !exists {
		r.order = append(r.order, h.Type())
	}
	r.handlers[h.Type()] = h
}

// Get 按动作类型查询处理器（优先匹配静态注册表，其次动态解析 plugin.<ID>.<ActionID>）。
func (r *Registry) Get(actionType string) (ActionHandler, bool) {
	r.mu.RLock()
	h, ok := r.handlers[actionType]
	gw := r.pluginGW
	r.mu.RUnlock()
	if ok {
		return h, true
	}
	if pid, aid, isPlugin := ParsePluginActionType(actionType); isPlugin {
		spec := PluginActionSpec{
			Type:     "plugin." + pid + "." + aid,
			PluginID: pid,
			ActionID: aid,
			Name:     pid + "." + aid,
		}
		if gw != nil {
			for _, item := range gw.ListPluginActions() {
				if item.PluginID == pid && item.ActionID == aid {
					spec = item
					break
				}
			}
		}
		return &pluginDynamicAction{spec: spec, gw: gw}, true
	}
	return nil, false
}

// Contract 返回指定动作类型的标准输入输出契约。
func (r *Registry) Contract(actionType string) ActionContract {
	h, ok := r.Get(actionType)
	if !ok {
		return ActionContract{}
	}
	return h.Contract()
}

// ListActions 返回所有已注册动作（内置 15 项 + 插件动态注册的 plugin.<ID>.<ActionID>）的元数据列表（供前端画布展示）。
func (r *Registry) ListActions() []ActionMeta {
	r.mu.RLock()
	out := make([]ActionMeta, 0, len(r.order))
	for _, typ := range r.order {
		h := r.handlers[typ]
		data := deepCloneMap(h.DefaultData())
		if data == nil {
			data = make(map[string]any)
		}
		data["label"] = h.Name()
		out = append(out, ActionMeta{
			Type:        h.Type(),
			Name:        h.Name(),
			Description: h.Description(),
			Contract:    h.Contract(),
			Data:        data,
		})
	}
	gw := r.pluginGW
	r.mu.RUnlock()

	if gw != nil {
		seen := make(map[string]struct{}, len(out))
		for _, m := range out {
			seen[m.Type] = struct{}{}
		}
		for _, spec := range gw.ListPluginActions() {
			typ := strings.TrimSpace(spec.Type)
			if typ == "" && spec.PluginID != "" && spec.ActionID != "" {
				typ = "plugin." + spec.PluginID + "." + spec.ActionID
			}
			if typ == "" {
				continue
			}
			if _, dup := seen[typ]; dup {
				continue
			}
			seen[typ] = struct{}{}
			name := strings.TrimSpace(spec.Name)
			if name == "" {
				name = spec.ActionID
			}
			data := deepCloneMap(spec.DefaultData)
			if data == nil {
				data = make(map[string]any)
			}
			data["label"] = name
			data["plugin_id"] = spec.PluginID
			data["action_id"] = spec.ActionID
			if spec.PluginName != "" {
				data["plugin_name"] = spec.PluginName
			}
			data["plugin_enabled"] = spec.Enabled && spec.Running
			if len(spec.InputSchema) > 0 {
				data["input_schema"] = deepCloneMap(spec.InputSchema)
			}
			out = append(out, ActionMeta{
				Type:        typ,
				Name:        name,
				Description: spec.Description,
				Contract:    ActionContract{},
				Data:        data,
			})
		}
	}
	return out
}

// pluginDynamicAction 将插件通过 manifest.workflow_actions 注册的 plugin.<ID>.<ActionID> 包装为标准 ActionHandler。
type pluginDynamicAction struct {
	spec PluginActionSpec
	gw   PluginActionGateway
}

func (a *pluginDynamicAction) Type() string {
	if a.spec.Type != "" {
		return a.spec.Type
	}
	return "plugin." + a.spec.PluginID + "." + a.spec.ActionID
}

func (a *pluginDynamicAction) Name() string {
	if strings.TrimSpace(a.spec.Name) != "" {
		return a.spec.Name
	}
	return a.Type()
}

func (a *pluginDynamicAction) Description() string {
	if strings.TrimSpace(a.spec.Description) != "" {
		return a.spec.Description
	}
	return fmt.Sprintf("执行插件 %s 提供的动作 %s", a.spec.PluginID, a.spec.ActionID)
}

func (a *pluginDynamicAction) Contract() ActionContract {
	return ActionContract{}
}

func (a *pluginDynamicAction) DefaultData() map[string]any {
	d := deepCloneMap(a.spec.DefaultData)
	if d == nil {
		d = make(map[string]any)
	}
	d["plugin_id"] = a.spec.PluginID
	d["action_id"] = a.spec.ActionID
	return d
}

func (a *pluginDynamicAction) Execute(ctx context.Context, req ActionRequest) ActionResult {
	ac := ensureActionCtx(req.Context)
	gw := a.gw
	if req.Deps != nil && req.Deps.PluginActions != nil {
		gw = req.Deps.PluginActions
	}
	if gw == nil {
		return ActionResult{
			Success: false,
			Done:    true,
			Message: fmt.Sprintf("插件 %s 未启用", a.spec.PluginID),
			Context: ac,
		}
	}

	// 检查插件当前安装与启用状态，未安装或未启用统一返回明确错误「插件 X 未启用」
	if ok, errMsg := checkPluginActionAvailable(gw, a.spec.PluginID, a.spec.ActionID); !ok {
		return ActionResult{
			Success: false,
			Done:    true,
			Message: errMsg,
			Context: ac,
		}
	}

	params := deepCloneMap(req.Action.Data)
	if params == nil {
		params = map[string]any{}
	}
	var wfCtxMap map[string]any
	if raw, err := json.Marshal(ac); err == nil {
		_ = json.Unmarshal(raw, &wfCtxMap)
	}
	if wfCtxMap == nil {
		wfCtxMap = map[string]any{}
	}
	wfCtxMap["workflow_id"] = req.WorkflowID

	respMap, err := gw.InvokePluginAction(ctx, a.spec.PluginID, a.spec.ActionID, params, wfCtxMap)
	if err != nil {
		return ActionResult{
			Success: false,
			Done:    true,
			Message: err.Error(),
			Context: ac,
		}
	}

	outputs := respMap
	if respMap != nil {
		if rawCtx, ok := respMap["context"]; ok && rawCtx != nil {
			if cb, mErr := json.Marshal(rawCtx); mErr == nil {
				var updated ActionContext
				if json.Unmarshal(cb, &updated) == nil {
					updated.EnsurePartitions()
					ac = &updated
				}
			}
		}
		if rawOut, ok := respMap["outputs"].(map[string]any); ok {
			outputs = rawOut
		}
	}
	msg := fmt.Sprintf("插件 %s 动作 %s 执行成功", a.spec.PluginID, a.spec.ActionID)
	if respMap != nil {
		if m, ok := respMap["message"].(string); ok && strings.TrimSpace(m) != "" {
			msg = m
		}
	}
	return ActionResult{
		Success: true,
		Done:    true,
		Message: msg,
		Context: ac,
		Outputs: outputs,
	}
}

func checkPluginActionAvailable(gw PluginActionGateway, pluginID, actionID string) (bool, string) {
	if gw == nil {
		return false, fmt.Sprintf("插件 %s 未启用", pluginID)
	}
	specs := gw.ListPluginActions()
	pluginFound := false
	pluginEnabled := false
	actionFound := false
	for _, sp := range specs {
		if strings.EqualFold(sp.PluginID, pluginID) {
			pluginFound = true
			if sp.Running && sp.Enabled {
				pluginEnabled = true
			}
			if sp.ActionID == actionID || sp.Type == "plugin."+sp.PluginID+"."+actionID {
				actionFound = true
			}
		}
	}
	if !pluginFound || !pluginEnabled {
		return false, fmt.Sprintf("插件 %s 未启用", pluginID)
	}
	if !actionFound {
		return false, fmt.Sprintf("插件 %s 未注册动作 %s", pluginID, actionID)
	}
	return true, ""
}

// ==================== 1. AddDownloadAction ====================

type addDownloadAction struct{}

func (addDownloadAction) Type() string        { return "AddDownloadAction" }
func (addDownloadAction) Name() string        { return "添加下载" }
func (addDownloadAction) Description() string { return "根据资源列表添加下载任务" }
func (addDownloadAction) Contract() ActionContract {
	out := []ContractField{{Name: "downloads", Label: "下载任务", Kind: "list"}}
	return ActionContract{
		Inputs:          []ContractField{{Name: "torrents", Label: "资源", Kind: "list"}},
		Outputs:         out,
		ConditionFields: out,
		ConcurrencyKey:  "download",
	}
}
func (addDownloadAction) DefaultData() map[string]any {
	return map[string]any{
		"downloader":    nil,
		"save_path":     nil,
		"labels":        nil,
		"only_lack":     false,
		"max_downloads": nil,
		"loop":          false,
		"loop_interval": 0,
	}
}

func (addDownloadAction) Execute(ctx context.Context, req ActionRequest) ActionResult {
	ac := ensureActionCtx(req.Context)
	data := req.Action.Data
	downloader := dataString(data, "downloader")
	savePath := strings.TrimSpace(dataString(data, "save_path"))
	labels := dataString(data, "labels")
	onlyLack := dataBool(data, "only_lack")
	maxDownloads := dataPositiveInt(data, "max_downloads")

	// 校验显式保存路径防止路径穿越
	if savePath != "" && strings.Contains(savePath, "..") {
		return ActionResult{
			Success: false,
			Done:    true,
			Message: fmt.Sprintf("保存路径配置非法：%s，包含路径穿越段", savePath),
			Context: ac,
		}
	}
	if len(ac.Torrents) == 0 {
		return ActionResult{
			Success: true,
			Done:    true,
			Message: "已添加 0 个下载任务",
			Context: ac,
			Outputs: map[string]any{"downloads": []DownloadTask{}},
		}
	}
	if req.Deps == nil || req.Deps.Download == nil {
		return ActionResult{
			Success: false,
			Done:    true,
			Message: "下载客户端未装配，无法添加下载任务",
			Context: ac,
		}
	}

	// 预查询目标下载器现存任务 Hash 集合，避免已存在种子反复拉取 .torrent 与触发 409 Conflict
	existingHashes := make(map[string]struct{})
	if existing, lerr := req.Deps.Download.ListTorrents(ctx, nil, downloader); lerr == nil {
		for _, t := range existing {
			if h := strings.ToLower(strings.TrimSpace(t.DownloadID)); h != "" {
				existingHashes[h] = struct{}{}
			}
		}
	}

	var added []DownloadTask
	dlAttemptErrors := 0
	var lastDownloadErr error
	queryErrors := 0
	skippedExisting := 0
	skippedInLibrary := 0
	cappedSkipped := 0

	// 本轮运行内按媒体身份缓存 MediaExists 查询结果，避免同部新番多集重复请求 Emby
	type mediaExistCacheEntry struct {
		exist *ExistMediaInfo
		err   error
	}
	mediaExistCache := make(map[string]mediaExistCacheEntry)
	checkMediaExists := func(m *domain.MediaInfo) (*ExistMediaInfo, error) {
		key := fmt.Sprintf("%s|%d|%s|%s", m.Type, m.TMDBID, strings.ToLower(strings.TrimSpace(m.Title)), strings.TrimSpace(m.Year))
		if cached, ok := mediaExistCache[key]; ok {
			return cached.exist, cached.err
		}
		ex, err := req.Deps.Media.MediaExists(ctx, m)
		mediaExistCache[key] = mediaExistCacheEntry{exist: ex, err: err}
		return ex, err
	}

	for idx, tc := range ac.Torrents {
		if ctx.Err() != nil {
			return ActionResult{Success: false, Done: true, Message: "工作流已取消", Context: ac}
		}
		if maxDownloads > 0 && len(added) >= maxDownloads {
			cappedSkipped = len(ac.Torrents) - idx
			break
		}
		if tc.TorrentInfo == nil {
			continue
		}
		cacheKey := fmt.Sprintf("%d-%s", tc.TorrentInfo.SiteID, tc.TorrentInfo.Title)
		if req.State != nil && req.State.CheckCache(req.Action.ID, cacheKey) {
			continue
		}
		if rawHash := strings.ToLower(strings.TrimSpace(tc.TorrentInfo.InfoHash)); rawHash != "" {
			if _, exists := existingHashes[rawHash]; exists {
				skippedExisting++
				if req.State != nil {
					req.State.SaveCache(req.Action.ID, cacheKey)
				}
				continue
			}
		}

		// 补全 MetaInfo 与 MediaInfo
		if tc.MetaInfo == nil && req.Deps.Recognizer != nil {
			if parsed, err := req.Deps.Recognizer.Parse(ctx, tc.TorrentInfo.Title, tc.TorrentInfo.Description, nil, false); err == nil {
				tc.MetaInfo = parsed
			}
		}
		if tc.MediaInfo == nil && tc.MetaInfo != nil && req.Deps.Media != nil {
			if media, err := req.Deps.Media.RecognizeByMeta(ctx, tc.MetaInfo); err == nil {
				tc.MediaInfo = media
			}
		}
		if tc.MediaInfo == nil {
			continue
		}

		var existingEpisodes []int
		if onlyLack && req.Deps.Media != nil {
			exist, err := checkMediaExists(tc.MediaInfo)
			if err != nil || (exist != nil && exist.QueryFailed) {
				queryErrors++
				continue
			}
			if exist != nil && exist.Exists {
				if tc.MediaInfo.Type == domain.MediaTypeMovie {
					skippedInLibrary++
					continue
				}
				if tc.MetaInfo != nil && shouldSkipExistingTV(tc.MetaInfo, tc.MediaInfo, exist) {
					skippedInLibrary++
					continue
				}
				// 对裸季号整季包（无明确 E01-E12 且轻量 MediaInfo 缺 Seasons）透传媒体库已有集数，
				// 交由下载器分发层在预拉取 .torrent 后解析真实视频集号做终极拦截。
				season := 1
				if tc.MetaInfo != nil && tc.MetaInfo.BeginSeason != nil && *tc.MetaInfo.BeginSeason > 0 {
					season = *tc.MetaInfo.BeginSeason
				} else if tc.MediaInfo.Season != nil && *tc.MediaInfo.Season > 0 {
					season = *tc.MediaInfo.Season
				}
				if eps := exist.Seasons[season]; len(eps) > 0 {
					existingEpisodes = append([]int(nil), eps...)
				}
			}
		}

		did, err := req.Deps.Download.DownloadSingle(ctx, DownloadAddRequest{
			Torrent:          tc,
			Downloader:       downloader,
			SavePath:         savePath,
			Labels:           labels,
			OnlyLack:         onlyLack,
			ExistingEpisodes: existingEpisodes,
		})
		if err != nil || did == "" {
			if err != nil && strings.Contains(err.Error(), "保存路径") {
				return ActionResult{
					Success: false,
					Done:    true,
					Message: fmt.Sprintf("保存路径配置非法：%v，已提前中止本轮添加下载", err),
					Context: ac,
				}
			}
			// 历史同 hash 跨作品冲突、媒体库真实集号全覆盖或下载器已存在属于防护性跳过，记入缓存避免每轮重复拉取/报错
			if err != nil && isDefensiveDownloadSkipErr(err) {
				if strings.Contains(err.Error(), "媒体库覆盖") {
					skippedInLibrary++
				} else {
					skippedExisting++
				}
				if req.State != nil {
					req.State.SaveCache(req.Action.ID, cacheKey)
				}
				continue
			}
			dlAttemptErrors++
			if err != nil {
				lastDownloadErr = err
			}
			continue
		}
		normHash := strings.ToLower(strings.TrimSpace(did))
		existingHashes[normHash] = struct{}{}
		task := DownloadTask{
			DownloadID: did,
			Downloader: downloader,
			Title:      tc.TorrentInfo.Title,
		}
		added = append(added, task)
		if req.State != nil {
			req.State.SaveCache(req.Action.ID, cacheKey)
		}
	}

	if len(added) > 0 {
		ac.Downloads = append(ac.Downloads, added...)
	}

	hasError := len(added) == 0 && (dlAttemptErrors > 0 || queryErrors > 0)
	msg := fmt.Sprintf("已添加 %d 个下载任务", len(added))
	var notes []string
	if skippedInLibrary > 0 {
		notes = append(notes, fmt.Sprintf("媒体库已有 %d", skippedInLibrary))
	}
	if skippedExisting > 0 {
		notes = append(notes, fmt.Sprintf("跳过已有/历史冲突 %d", skippedExisting))
	}
	if cappedSkipped > 0 {
		notes = append(notes, fmt.Sprintf("触发单次上限 %d 跳过剩余 %d", maxDownloads, cappedSkipped))
	}
	if len(notes) > 0 {
		msg = fmt.Sprintf("%s（%s）", msg, strings.Join(notes, "，"))
	}
	if hasError && lastDownloadErr != nil {
		msg = fmt.Sprintf("已添加 0 个下载任务：%v", lastDownloadErr)
	}
	return ActionResult{
		Success: !hasError,
		Done:    true,
		Message: msg,
		Context: ac,
		Outputs: map[string]any{"downloads": added},
	}
}

func isDefensiveDownloadSkipErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "拒绝跨作品复下") ||
		strings.Contains(msg, "已归属另一作品") ||
		strings.Contains(msg, "已存在于下载器") ||
		strings.Contains(msg, "媒体库覆盖") ||
		strings.Contains(msg, "已整理入库")
}

func shouldSkipExistingTV(meta *domain.ParsedMedia, media *domain.MediaInfo, exist *ExistMediaInfo) bool {
	if meta.BeginSeason != nil && meta.EndSeason != nil && *meta.EndSeason > *meta.BeginSeason {
		return true
	}
	season := 1
	if meta.BeginSeason != nil {
		season = *meta.BeginSeason
	}
	existEps := exist.Seasons[season]
	if len(existEps) == 0 {
		return false
	}
	existSet := make(map[int]struct{}, len(existEps))
	for _, ep := range existEps {
		existSet[ep] = struct{}{}
	}
	eps := meta.EpisodeList
	if len(eps) == 0 && meta.BeginEpisode != nil && *meta.BeginEpisode > 0 {
		start := *meta.BeginEpisode
		end := start
		if meta.EndEpisode != nil && *meta.EndEpisode >= start {
			end = *meta.EndEpisode
		}
		if end-start <= 2000 {
			eps = make([]int, 0, end-start+1)
			for e := start; e <= end; e++ {
				eps = append(eps, e)
			}
		}
	}
	if len(eps) > 0 {
		for _, ep := range eps {
			if _, ok := existSet[ep]; !ok {
				return false
			}
		}
		return true
	}
	if media != nil && len(media.Seasons[season]) > 0 {
		for _, ep := range media.Seasons[season] {
			if _, ok := existSet[ep]; !ok {
				return false
			}
		}
		return true
	}
	return false
}

// ==================== 2. AddSubscribeAction ====================

type addSubscribeAction struct{}

func (addSubscribeAction) Type() string        { return "AddSubscribeAction" }
func (addSubscribeAction) Name() string        { return "添加订阅" }
func (addSubscribeAction) Description() string { return "根据媒体列表添加订阅" }
func (addSubscribeAction) Contract() ActionContract {
	out := []ContractField{{Name: "subscribes", Label: "订阅", Kind: "list"}}
	return ActionContract{
		Inputs:          []ContractField{{Name: "medias", Label: "媒体", Kind: "list"}},
		Outputs:         out,
		ConditionFields: out,
	}
}
func (addSubscribeAction) DefaultData() map[string]any {
	return map[string]any{"loop": false, "loop_interval": 0}
}

func (addSubscribeAction) Execute(ctx context.Context, req ActionRequest) ActionResult {
	ac := ensureActionCtx(req.Context)
	if len(ac.Medias) == 0 {
		return ActionResult{
			Success: true,
			Done:    true,
			Message: "已添加 0 个订阅",
			Context: ac,
			Outputs: map[string]any{"subscribes": []SubscribeItem{}},
		}
	}
	if req.Deps == nil || req.Deps.Subscribe == nil {
		return ActionResult{Success: false, Done: true, Message: "订阅服务未装配", Context: ac}
	}

	var added []SubscribeItem
	started := false
	hasError := false
	username := req.Deps.Superuser
	if username == "" {
		username = "admin"
	}

	for _, media := range ac.Medias {
		if ctx.Err() != nil {
			return ActionResult{Success: false, Done: true, Message: "工作流已取消", Context: ac}
		}
		seasonStr := ""
		if media.Season != nil {
			seasonStr = strconv.Itoa(*media.Season)
		}
		cacheKey := fmt.Sprintf("%s-%s-%s-%s", media.Type, media.Title, media.Year, seasonStr)
		if req.State != nil && req.State.CheckCache(req.Action.ID, cacheKey) {
			continue
		}
		exists, err := req.Deps.Subscribe.Exists(ctx, media)
		if err != nil {
			hasError = true
			continue
		}
		if exists {
			continue
		}
		started = true
		sub, err := req.Deps.Subscribe.Add(ctx, SubscribeAddRequest{Media: media, Username: username})
		if err != nil || sub == nil {
			continue
		}
		added = append(added, *sub)
		if req.State != nil {
			req.State.SaveCache(req.Action.ID, cacheKey)
		}
	}

	if len(added) > 0 {
		ac.Subscribes = append(ac.Subscribes, added...)
	} else if started {
		hasError = true
	}

	return ActionResult{
		Success: !hasError,
		Done:    true,
		Message: fmt.Sprintf("已添加 %d 个订阅", len(added)),
		Context: ac,
		Outputs: map[string]any{"subscribes": added},
	}
}

// ==================== 3. FetchDownloadsAction ====================

type fetchDownloadsAction struct{}

func (fetchDownloadsAction) Type() string        { return "FetchDownloadsAction" }
func (fetchDownloadsAction) Name() string        { return "获取下载任务" }
func (fetchDownloadsAction) Description() string { return "获取下载队列中的任务状态" }
func (fetchDownloadsAction) Contract() ActionContract {
	out := []ContractField{{Name: "downloads", Label: "下载任务", Kind: "list", Merge: "replace"}}
	return ActionContract{
		Inputs:          []ContractField{{Name: "downloads", Label: "下载任务", Kind: "list"}},
		Outputs:         out,
		ConditionFields: out,
		ConcurrencyKey:  "download",
	}
}
func (fetchDownloadsAction) DefaultData() map[string]any {
	return map[string]any{"loop": false, "loop_interval": 0}
}

func (fetchDownloadsAction) Execute(ctx context.Context, req ActionRequest) ActionResult {
	ac := ensureActionCtx(req.Context)
	if len(ac.Downloads) == 0 {
		if req.Deps != nil && req.Deps.Download != nil {
			tasks, err := req.Deps.Download.ListTorrents(ctx, nil, "")
			if err != nil {
				return ActionResult{Success: false, Done: true, Message: fmt.Sprintf("查询下载任务失败: %v", err), Context: ac}
			}
			ac.Downloads = tasks
			return ActionResult{
				Success: true,
				Done:    true,
				Message: fmt.Sprintf("获取到 %d 个下载任务", len(tasks)),
				Context: ac,
				Outputs: map[string]any{"downloads": tasks},
			}
		}
		return ActionResult{
			Success: true,
			Done:    true,
			Message: "无下载任务",
			Context: ac,
			Outputs: map[string]any{"downloads": []DownloadTask{}},
		}
	}
	if req.Deps == nil || req.Deps.Download == nil {
		return ActionResult{Success: false, Done: true, Message: "下载客户端未装配", Context: ac}
	}

	allCompleted := true
	for i := range ac.Downloads {
		if ctx.Err() != nil {
			return ActionResult{Success: false, Done: true, Message: "工作流已取消", Context: ac}
		}
		dl := &ac.Downloads[i]
		torrents, err := req.Deps.Download.ListTorrents(ctx, []string{dl.DownloadID}, dl.Downloader)
		if err != nil {
			return ActionResult{Success: false, Done: true, Message: fmt.Sprintf("查询下载任务 %s 失败: %v", dl.DownloadID, err), Context: ac}
		}
		if len(torrents) == 0 {
			dl.Completed = true
			continue
		}
		for _, t := range torrents {
			if t.Path != "" {
				dl.Path = t.Path
			}
			dl.Progress = t.Progress
			dl.Completed = t.Completed || t.Progress >= 100
		}
		if !dl.Completed {
			allCompleted = false
		}
	}

	msg := "下载任务尚未全部完成"
	if allCompleted {
		msg = "下载任务已全部完成"
	}
	return ActionResult{
		Success: allCompleted,
		Done:    allCompleted,
		Message: msg,
		Context: ac,
		Outputs: map[string]any{"downloads": ac.Downloads},
	}
}

// ==================== 4. FetchMediasAction ====================

type fetchMediasAction struct{}

func (fetchMediasAction) Type() string        { return "FetchMediasAction" }
func (fetchMediasAction) Name() string        { return "获取媒体数据" }
func (fetchMediasAction) Description() string { return "获取榜单等媒体数据列表" }
func (fetchMediasAction) Contract() ActionContract {
	out := []ContractField{{Name: "medias", Label: "媒体", Kind: "list"}}
	return ActionContract{
		Outputs:         out,
		ConditionFields: out,
	}
}
func (fetchMediasAction) DefaultData() map[string]any {
	return map[string]any{
		"source_type":   "ranking",
		"sources":       []string{},
		"api_path":      nil,
		"loop":          false,
		"loop_interval": 0,
	}
}

// ValidateSafeInternalAPIPath 白名单校验内部推荐/发现 API 路径，阻断 SSRF / 主机重定向 / 路径穿越。
func ValidateSafeInternalAPIPath(raw string) (string, error) {
	candidate := strings.TrimSpace(raw)
	if candidate == "" || strings.ContainsAny(candidate, "@\\") || strings.HasPrefix(candidate, "//") {
		return "", fmt.Errorf("非法的媒体 API 路径：%q", raw)
	}
	for _, r := range candidate {
		if r <= 32 || r == 127 {
			return "", fmt.Errorf("非法的媒体 API 路径（含控制字符）：%q", raw)
		}
	}
	u, err := url.Parse(candidate)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Fragment != "" {
		return "", fmt.Errorf("非法的媒体 API 路径（不允许指定协议或主机）：%q", raw)
	}
	if strings.Contains(u.Path, "//") {
		return "", fmt.Errorf("非法的媒体 API 路径：%q", raw)
	}
	for _, seg := range strings.Split(u.Path, "/") {
		if seg == ".." {
			return "", fmt.Errorf("非法的媒体 API 路径（禁止路径穿越）：%q", raw)
		}
	}
	cleanPath := path.Clean(u.Path)
	if !strings.HasPrefix(cleanPath, "/api/v1/recommend/") && !strings.HasPrefix(cleanPath, "/api/v1/discover/") {
		return "", fmt.Errorf("媒体 API 路径仅允许 /api/v1/recommend/ 或 /api/v1/discover/：%q", raw)
	}
	if u.RawQuery != "" {
		return cleanPath + "?" + u.RawQuery, nil
	}
	return cleanPath, nil
}

func (fetchMediasAction) Execute(ctx context.Context, req ActionRequest) ActionResult {
	ac := ensureActionCtx(req.Context)
	if req.Deps == nil || req.Deps.Media == nil {
		return ActionResult{Success: false, Done: true, Message: "媒体数据源服务未装配", Context: ac}
	}
	data := req.Action.Data
	sourceType := dataString(data, "source_type")
	if sourceType == "" {
		sourceType = "ranking"
	}

	var fetched []domain.MediaInfo
	if sourceType == "ranking" {
		sources := dataStringSlice(data, "sources")
		for _, src := range sources {
			if ctx.Err() != nil {
				return ActionResult{Success: false, Done: true, Message: "工作流已取消", Context: ac}
			}
			items, err := req.Deps.Media.FetchRanking(ctx, src)
			if err != nil {
				return ActionResult{Success: false, Done: true, Message: fmt.Sprintf("获取榜单 %s 失败: %v", src, err), Context: ac}
			}
			fetched = append(fetched, items...)
		}
	} else {
		safePath, err := ValidateSafeInternalAPIPath(dataString(data, "api_path"))
		if err != nil {
			return ActionResult{Success: false, Done: true, Message: err.Error(), Context: ac}
		}
		items, err := req.Deps.Media.FetchCustomAPI(ctx, safePath)
		if err != nil {
			return ActionResult{Success: false, Done: true, Message: fmt.Sprintf("获取媒体数据失败: %v", err), Context: ac}
		}
		fetched = append(fetched, items...)
	}

	if len(fetched) > 0 {
		ac.Medias = append(ac.Medias, fetched...)
	}
	return ActionResult{
		Success: true,
		Done:    true,
		Message: fmt.Sprintf("获取到 %d 条媒体数据", len(fetched)),
		Context: ac,
		Outputs: map[string]any{"medias": fetched},
	}
}

// ==================== 5. FetchRssAction ====================

type fetchRssAction struct{}

func (fetchRssAction) Type() string        { return "FetchRssAction" }
func (fetchRssAction) Name() string        { return "获取RSS资源" }
func (fetchRssAction) Description() string { return "订阅RSS地址获取资源" }
func (fetchRssAction) Contract() ActionContract {
	out := []ContractField{{Name: "torrents", Label: "资源", Kind: "list"}}
	return ActionContract{
		Outputs:         out,
		ConditionFields: out,
	}
}
func (fetchRssAction) DefaultData() map[string]any {
	return map[string]any{
		"url":           nil,
		"proxy":         false,
		"timeout":       15,
		"content_type":  nil,
		"referer":       nil,
		"ua":            nil,
		"match_media":   false,
		"only_new":      false,
		"loop":          false,
		"loop_interval": 0,
	}
}

func (fetchRssAction) Execute(ctx context.Context, req ActionRequest) ActionResult {
	ac := ensureActionCtx(req.Context)
	data := req.Action.Data
	rssURL := strings.TrimSpace(dataString(data, "url"))
	if rssURL == "" {
		return ActionResult{Success: true, Done: true, Message: "未配置 RSS 地址", Context: ac, Outputs: map[string]any{"torrents": []TorrentContext{}}}
	}
	if req.Deps == nil || req.Deps.RSS == nil {
		return ActionResult{Success: false, Done: true, Message: "RSS 服务未装配", Context: ac}
	}

	headers := map[string]string{}
	if ct := dataString(data, "content_type"); ct != "" {
		headers["Content-Type"] = ct
	}
	if ref := dataString(data, "referer"); ref != "" {
		headers["Referer"] = ref
	}
	if ua := dataString(data, "ua"); ua != "" {
		headers["User-Agent"] = ua
	}
	timeout := dataPositiveInt(data, "timeout")
	if timeout == 0 {
		timeout = 15
	}
	rssItems, err := req.Deps.RSS.FetchRSS(ctx, RSSRequest{
		URL:     rssURL,
		Proxy:   dataBool(data, "proxy"),
		Timeout: timeout,
		Headers: headers,
	})
	if err != nil {
		return ActionResult{Success: false, Done: true, Message: fmt.Sprintf("RSS地址 %s 请求失败: %v", rssURL, err), Context: ac}
	}

	candidates := make([]TorrentContext, 0, len(rssItems))
	for _, item := range rssItems {
		if ctx.Err() != nil {
			return ActionResult{Success: false, Done: true, Message: "工作流已取消", Context: ac}
		}
		if strings.TrimSpace(item.Title) == "" {
			continue
		}
		pub := ""
		if item.PubDate != nil {
			pub = item.PubDate.Format("2006-01-02 15:04:05")
		}
		ti := &domain.TorrentInfo{
			Title:       item.Title,
			Description: item.Description,
			Labels:      append([]string(nil), item.Labels...),
			SiteProxy:   dataBool(data, "proxy"),
			Enclosure:   item.Enclosure,
			PageURL:     item.Link,
			Size:        item.Size,
			PubDate:     pub,
		}
		var meta *domain.ParsedMedia
		if req.Deps.Recognizer != nil {
			meta, _ = req.Deps.Recognizer.Parse(ctx, ti.Title, ti.Description, nil, false)
		}
		candidates = append(candidates, TorrentContext{MetaInfo: meta, TorrentInfo: ti})
	}

	onlyNew := dataBool(data, "only_new")
	baselineInit := false
	baselineCount := 0
	skippedOld := 0
	if onlyNew {
		scopeSig := BuildScopeSignature("rss", rssURL)
		var countMeta int
		candidates, baselineInit, countMeta = req.State.FilterIncremental(req.Action.ID, scopeSig, candidates, req.Deps.now())
		if baselineInit {
			baselineCount = countMeta
		} else {
			skippedOld = countMeta
		}
	}

	matchMedia := dataBool(data, "match_media")
	result := make([]TorrentContext, 0, len(candidates))
	for _, cand := range candidates {
		if ctx.Err() != nil {
			return ActionResult{Success: false, Done: true, Message: "工作流已取消", Context: ac}
		}
		if matchMedia && req.Deps.Media != nil {
			media, err := req.Deps.Media.RecognizeByMeta(ctx, cand.MetaInfo)
			if err != nil || media == nil {
				continue
			}
			cand.MediaInfo = media
		}
		result = append(result, cand)
	}

	if len(result) > 0 {
		ac.Torrents = append(ac.Torrents, result...)
	}

	var msg string
	switch {
	case baselineInit:
		msg = fmt.Sprintf("已建立追新基线（记录 %d 条存量资源），后续仅处理新资源", baselineCount)
	case onlyNew && skippedOld > 0:
		msg = fmt.Sprintf("获取到 %d 个新资源（跳过 %d 个已见/存量资源）", len(result), skippedOld)
	default:
		msg = fmt.Sprintf("获取到 %d 个资源", len(result))
	}
	return ActionResult{
		Success: true,
		Done:    true,
		Message: msg,
		Context: ac,
		Outputs: map[string]any{"torrents": result},
	}
}

// ==================== 6. FetchTorrentsAction ====================

type fetchTorrentsAction struct{}

func (fetchTorrentsAction) Type() string        { return "FetchTorrentsAction" }
func (fetchTorrentsAction) Name() string        { return "搜索站点资源" }
func (fetchTorrentsAction) Description() string { return "搜索站点种子资源列表" }
func (fetchTorrentsAction) Contract() ActionContract {
	out := []ContractField{{Name: "torrents", Label: "资源", Kind: "list"}}
	return ActionContract{
		Inputs:          []ContractField{{Name: "medias", Label: "媒体", Kind: "list"}},
		Outputs:         out,
		ConditionFields: out,
	}
}
func (fetchTorrentsAction) DefaultData() map[string]any {
	return map[string]any{
		"search_type":   "keyword",
		"name":          nil,
		"year":          nil,
		"type":          nil,
		"season":        nil,
		"sites":         []int64{},
		"match_media":   false,
		"only_new":      false,
		"loop":          false,
		"loop_interval": 0,
	}
}

func (fetchTorrentsAction) Execute(ctx context.Context, req ActionRequest) ActionResult {
	ac := ensureActionCtx(req.Context)
	if req.Deps == nil || req.Deps.Search == nil {
		return ActionResult{Success: false, Done: true, Message: "站源搜索服务未装配", Context: ac}
	}
	data := req.Action.Data
	searchType := dataString(data, "search_type")
	if searchType == "" {
		searchType = "keyword"
	}
	sites := dataInt64Slice(data, "sites")
	onlyNew := dataBool(data, "only_new")
	matchMedia := dataBool(data, "match_media")
	yearFilter := strings.TrimSpace(dataString(data, "year"))
	typeFilter := strings.TrimSpace(dataString(data, "type"))
	seasonFilter, hasSeason := dataOptionalInt(data, "season")

	sortedSites := append([]int64(nil), sites...)
	sort.Slice(sortedSites, func(i, j int) bool { return sortedSites[i] < sortedSites[j] })

	var result []TorrentContext
	baselineInit := false
	baselineCount := 0
	skippedOld := 0

	if searchType == "keyword" {
		name := strings.TrimSpace(dataString(data, "name"))
		found, err := req.Deps.Search.SearchByTitle(ctx, name, sites)
		if err != nil {
			return ActionResult{Success: false, Done: true, Message: fmt.Sprintf("搜索站点资源失败: %v", err), Context: ac}
		}
		var candidates []TorrentContext
		for _, tc := range found {
			if yearFilter != "" && (tc.MetaInfo == nil || tc.MetaInfo.Year != yearFilter) {
				continue
			}
			if hasSeason && (tc.MetaInfo == nil || tc.MetaInfo.BeginSeason == nil || *tc.MetaInfo.BeginSeason != seasonFilter) {
				continue
			}
			candidates = append(candidates, tc)
		}
		if onlyNew {
			scopeSig := BuildScopeSignature("keyword", name, yearFilter, typeFilter, seasonFilter, sortedSites)
			var countMeta int
			candidates, baselineInit, countMeta = req.State.FilterIncremental(req.Action.ID, scopeSig, candidates, req.Deps.now())
			if baselineInit {
				baselineCount = countMeta
			} else {
				skippedOld = countMeta
			}
		}
		targetType := domain.NormalizeMediaType(typeFilter)
		for _, tc := range candidates {
			if ctx.Err() != nil {
				return ActionResult{Success: false, Done: true, Message: "工作流已取消", Context: ac}
			}
			if matchMedia && tc.MediaInfo == nil && req.Deps.Media != nil {
				media, err := req.Deps.Media.RecognizeByMeta(ctx, tc.MetaInfo)
				if err != nil || media == nil {
					continue
				}
				tc.MediaInfo = media
			}
			if typeFilter != "" && tc.MediaInfo != nil && tc.MediaInfo.Type != targetType {
				continue
			}
			result = append(result, tc)
		}
	} else {
		var raw []TorrentContext
		for i, media := range ac.Medias {
			if ctx.Err() != nil {
				return ActionResult{Success: false, Done: true, Message: "工作流已取消", Context: ac}
			}
			found, err := req.Deps.Search.SearchByMedia(ctx, media, sites)
			if err != nil {
				return ActionResult{Success: false, Done: true, Message: fmt.Sprintf("按媒体搜索失败: %v", err), Context: ac}
			}
			raw = append(raw, found...)
			if i+1 < len(ac.Medias) && req.Deps.BetweenSearch > 0 {
				if !sleepContext(ctx, req.Deps.BetweenSearch) {
					return ActionResult{Success: false, Done: true, Message: "工作流已取消", Context: ac}
				}
			}
		}
		if onlyNew {
			scopeSig := BuildScopeSignature("media", sortedSites)
			var countMeta int
			raw, baselineInit, countMeta = req.State.FilterIncremental(req.Action.ID, scopeSig, raw, req.Deps.now())
			if baselineInit {
				baselineCount = countMeta
			} else {
				skippedOld = countMeta
			}
		}
		result = raw
	}

	if len(result) > 0 {
		ac.Torrents = append(ac.Torrents, result...)
	}
	var msg string
	switch {
	case baselineInit:
		msg = fmt.Sprintf("已建立追新基线（记录 %d 条存量资源），后续仅处理新资源", baselineCount)
	case onlyNew && skippedOld > 0:
		msg = fmt.Sprintf("搜索到 %d 个新资源（跳过 %d 个已见/存量资源）", len(result), skippedOld)
	default:
		msg = fmt.Sprintf("搜索到 %d 个资源", len(result))
	}
	return ActionResult{
		Success: true,
		Done:    true,
		Message: msg,
		Context: ac,
		Outputs: map[string]any{"torrents": result},
	}
}

// ==================== 7. FilterMediasAction ====================

type filterMediasAction struct{}

func (filterMediasAction) Type() string        { return "FilterMediasAction" }
func (filterMediasAction) Name() string        { return "过滤媒体数据" }
func (filterMediasAction) Description() string { return "对媒体数据列表进行过滤" }
func (filterMediasAction) Contract() ActionContract {
	out := []ContractField{{Name: "medias", Label: "媒体", Kind: "list", Merge: "replace"}}
	return ActionContract{
		Inputs:          []ContractField{{Name: "medias", Label: "媒体", Kind: "list"}},
		Outputs:         out,
		ConditionFields: out,
	}
}
func (filterMediasAction) DefaultData() map[string]any {
	return map[string]any{
		"type":          nil,
		"vote":          nil,
		"year":          nil,
		"loop":          false,
		"loop_interval": 0,
	}
}

func (filterMediasAction) Execute(ctx context.Context, req ActionRequest) ActionResult {
	ac := ensureActionCtx(req.Context)
	data := req.Action.Data
	typeFilter := strings.TrimSpace(dataString(data, "type"))
	yearFilter := strings.TrimSpace(dataString(data, "year"))
	voteMin, hasVote := dataOptionalFloat(data, "vote")

	kept := make([]domain.MediaInfo, 0, len(ac.Medias))
	for _, m := range ac.Medias {
		if ctx.Err() != nil {
			return ActionResult{Success: false, Done: true, Message: "工作流已取消", Context: ac}
		}
		if typeFilter != "" && string(m.Type) != typeFilter && m.Type != domain.NormalizeMediaType(typeFilter) {
			continue
		}
		if hasVote && m.VoteAverage < voteMin {
			continue
		}
		if yearFilter != "" && strings.TrimSpace(m.Year) != yearFilter {
			continue
		}
		kept = append(kept, m)
	}
	ac.Medias = kept
	return ActionResult{
		Success: true,
		Done:    true,
		Message: fmt.Sprintf("过滤后剩余 %d 条媒体数据", len(kept)),
		Context: ac,
		Outputs: map[string]any{"medias": kept},
	}
}

// ==================== 8. FilterTorrentsAction（直连 domain.TorrentFilter L1-L3 并保留 FilterTrace） ====================

type filterTorrentsAction struct{}

func (filterTorrentsAction) Type() string        { return "FilterTorrentsAction" }
func (filterTorrentsAction) Name() string        { return "过滤资源" }
func (filterTorrentsAction) Description() string { return "对资源列表数据进行过滤" }
func (filterTorrentsAction) Contract() ActionContract {
	out := []ContractField{{Name: "torrents", Label: "资源", Kind: "list", Merge: "replace"}}
	return ActionContract{
		Inputs:          []ContractField{{Name: "torrents", Label: "资源", Kind: "list"}},
		Outputs:         out,
		ConditionFields: out,
	}
}
func (filterTorrentsAction) DefaultData() map[string]any {
	return map[string]any{
		"rule_groups":   []string{},
		"quality":       nil,
		"resolution":    nil,
		"effect":        nil,
		"include":       nil,
		"exclude":       nil,
		"size":          nil,
		"max_age_hours": nil,
		"loop":          false,
		"loop_interval": 0,
	}
}

// TorrentFilterTraceRecord 记录单条种子在 FilterTorrentsAction 下的完整过滤轨迹（含淘汰与通过）。
type TorrentFilterTraceRecord struct {
	Title    string                 `json:"title"`
	Passed   bool                   `json:"passed"`
	Profile  string                 `json:"profile,omitempty"`
	Decision *domain.FilterDecision `json:"decision,omitempty"`
}

func (filterTorrentsAction) Execute(ctx context.Context, req ActionRequest) ActionResult {
	ac := ensureActionCtx(req.Context)
	data := req.Action.Data

	ruleGroups := dataStringSlice(data, "rule_groups")
	qualityRe, err := compileOptionalRegex(dataString(data, "quality"))
	if err != nil {
		return ActionResult{Success: false, Done: true, Message: fmt.Sprintf("质量规则正则非法: %v", err), Context: ac}
	}
	resolutionRe, err := compileOptionalRegex(dataString(data, "resolution"))
	if err != nil {
		return ActionResult{Success: false, Done: true, Message: fmt.Sprintf("分辨率规则正则非法: %v", err), Context: ac}
	}
	effectRe, err := compileOptionalRegex(dataString(data, "effect"))
	if err != nil {
		return ActionResult{Success: false, Done: true, Message: fmt.Sprintf("特效规则正则非法: %v", err), Context: ac}
	}
	includeRe, err := compileOptionalRegex(dataString(data, "include"))
	if err != nil {
		return ActionResult{Success: false, Done: true, Message: fmt.Sprintf("包含规则正则非法: %v", err), Context: ac}
	}
	excludeRe, err := compileOptionalRegex(dataString(data, "exclude"))
	if err != nil {
		return ActionResult{Success: false, Done: true, Message: fmt.Sprintf("排除规则正则非法: %v", err), Context: ac}
	}
	minBytes, maxBytes, hasSizeRange, err := parseSizeRangeMB(dataString(data, "size"))
	if err != nil {
		return ActionResult{Success: false, Done: true, Message: fmt.Sprintf("资源大小范围非法: %v", err), Context: ac}
	}

	var minPubTime *time.Time
	if maxAge, ok := dataOptionalFloat(data, "max_age_hours"); ok && maxAge > 0 {
		t := req.Deps.now().Add(-time.Duration(maxAge * float64(time.Hour)))
		minPubTime = &t
	}

	kept := make([]TorrentContext, 0, len(ac.Torrents))
	traces := make([]TorrentFilterTraceRecord, 0, len(ac.Torrents))

	for _, tc := range ac.Torrents {
		if ctx.Err() != nil {
			return ActionResult{Success: false, Done: true, Message: "工作流已取消", Context: ac}
		}
		if tc.TorrentInfo == nil {
			continue
		}
		title := tc.TorrentInfo.Title
		fullText := strings.TrimSpace(title + " " + tc.TorrentInfo.Description)

		// 1. 发布时效窗口过滤
		if minPubTime != nil {
			pubDT, ok := ParseTorrentPubDate(tc.TorrentInfo.PubDate)
			if !ok || pubDT.Before(*minPubTime) {
				traces = append(traces, TorrentFilterTraceRecord{
					Title:  title,
					Passed: false,
					Decision: &domain.FilterDecision{
						Passed:       false,
						RejectReason: "超出发布时效窗口",
						Traces:       []domain.FilterTraceItem{{Layer: "L1", RuleID: "max_age_hours", Label: "发布时效", Passed: false, Reason: "缺少有效发布时间或早于窗口"}},
					},
				})
				continue
			}
		}

		// 2. 基础字段正则与大小过滤
		if rejectReason := matchBasicTorrentParams(tc, fullText, qualityRe, resolutionRe, effectRe, includeRe, excludeRe, minBytes, maxBytes, hasSizeRange); rejectReason != "" {
			traces = append(traces, TorrentFilterTraceRecord{
				Title:  title,
				Passed: false,
				Decision: &domain.FilterDecision{
					Passed:       false,
					RejectReason: rejectReason,
					Traces:       []domain.FilterTraceItem{{Layer: "L1", RuleID: "workflow_param", Label: "节点过滤参数", Passed: false, Reason: rejectReason}},
				},
			})
			continue
		}

		// 3. 对接 L1-L3 domain.TorrentFilter 引擎并保留完整 FilterTrace
		if req.Deps != nil && req.Deps.TorrentFilter != nil {
			parsed := tc.MetaInfo
			if parsed == nil && req.Deps.Recognizer != nil {
				parsed, _ = req.Deps.Recognizer.Parse(ctx, tc.TorrentInfo.Title, tc.TorrentInfo.Description, nil, false)
				tc.MetaInfo = parsed
			}
			profiles := ruleGroups
			if len(profiles) == 0 {
				profiles = []string{""}
			}
			var bestDecision *domain.FilterDecision
			var matchedProfile string
			var lastDecision *domain.FilterDecision
			for _, profile := range profiles {
				dec, evalErr := req.Deps.TorrentFilter.Evaluate(ctx, profile, parsed, tc.TorrentInfo)
				if evalErr != nil {
					return ActionResult{
						Success: false,
						Done:    true,
						Message: fmt.Sprintf("规则组 %q 过滤评估失败: %v", profile, evalErr),
						Context: ac,
					}
				}
				if dec == nil {
					continue
				}
				lastDecision = dec
				if dec.Passed {
					if bestDecision == nil || dec.EncodedPriority > bestDecision.EncodedPriority {
						bestDecision = dec
						matchedProfile = profile
					}
				}
			}
			if bestDecision == nil {
				traces = append(traces, TorrentFilterTraceRecord{
					Title:    title,
					Passed:   false,
					Decision: lastDecision,
				})
				continue
			}
			tc.FilterDecision = bestDecision
			traces = append(traces, TorrentFilterTraceRecord{
				Title:    title,
				Passed:   true,
				Profile:  matchedProfile,
				Decision: bestDecision,
			})
		} else {
			traces = append(traces, TorrentFilterTraceRecord{
				Title:  title,
				Passed: true,
			})
		}

		kept = append(kept, tc)
	}

	ac.Torrents = kept
	ac.EnsurePartitions()
	ac.RuntimeState["last_filter_traces"] = traces
	return ActionResult{
		Success: true,
		Done:    true,
		Message: fmt.Sprintf("过滤后剩余 %d 个资源", len(kept)),
		Context: ac,
		Outputs: map[string]any{
			"torrents":      kept,
			"filter_traces": traces,
		},
	}
}

func matchBasicTorrentParams(
	tc TorrentContext,
	fullText string,
	qualityRe, resolutionRe, effectRe, includeRe, excludeRe *regexp.Regexp,
	minBytes, maxBytes int64,
	hasSizeRange bool,
) string {
	metaText := fullText
	if tc.MetaInfo != nil {
		metaText = strings.TrimSpace(strings.Join([]string{
			fullText,
			tc.MetaInfo.ResourceType,
			tc.MetaInfo.ResourcePix,
			tc.MetaInfo.ResourceEffect,
			tc.MetaInfo.DynamicRange,
			tc.MetaInfo.DVProfile,
		}, " "))
	}
	if qualityRe != nil && !qualityRe.MatchString(metaText) {
		return "不匹配质量规则"
	}
	if resolutionRe != nil && !resolutionRe.MatchString(metaText) {
		return "不匹配分辨率规则"
	}
	if effectRe != nil && !effectRe.MatchString(metaText) {
		return "不匹配特效规则"
	}
	if includeRe != nil && !includeRe.MatchString(fullText) {
		return "不匹配包含规则"
	}
	if excludeRe != nil && excludeRe.MatchString(fullText) {
		return "命中排除规则"
	}
	if hasSizeRange && tc.TorrentInfo != nil {
		sz := tc.TorrentInfo.Size
		if minBytes > 0 && sz < minBytes {
			return "体积低于下限"
		}
		if maxBytes > 0 && sz > maxBytes {
			return "体积超过上限"
		}
	}
	return ""
}

func compileOptionalRegex(raw string) (*regexp.Regexp, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil, nil
	}
	return regexp.Compile("(?i)" + s)
}

func parseSizeRangeMB(raw string) (minBytes, maxBytes int64, active bool, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, 0, false, nil
	}
	const mb = 1024 * 1024
	if strings.Contains(s, "-") {
		parts := strings.SplitN(s, "-", 2)
		if lo := strings.TrimSpace(parts[0]); lo != "" {
			v, e := strconv.ParseFloat(lo, 64)
			if e != nil || v < 0 {
				return 0, 0, false, fmt.Errorf("无效下限 %q", lo)
			}
			minBytes = int64(v * mb)
		}
		if hi := strings.TrimSpace(parts[1]); hi != "" {
			v, e := strconv.ParseFloat(hi, 64)
			if e != nil || v < 0 {
				return 0, 0, false, fmt.Errorf("无效上限 %q", hi)
			}
			maxBytes = int64(v * mb)
		}
		return minBytes, maxBytes, true, nil
	}
	v, e := strconv.ParseFloat(s, 64)
	if e != nil || v < 0 {
		return 0, 0, false, fmt.Errorf("无效大小 %q", s)
	}
	return int64(v * mb), 0, true, nil
}

// ==================== 9. InvokePluginAction（对接 domain.PluginHostGateway） ====================

type invokePluginAction struct{}

func (invokePluginAction) Type() string        { return "InvokePluginAction" }
func (invokePluginAction) Name() string        { return "调用插件" }
func (invokePluginAction) Description() string { return "调用插件提供的动作" }
func (invokePluginAction) Contract() ActionContract {
	return ActionContract{}
}
func (invokePluginAction) DefaultData() map[string]any {
	return map[string]any{
		"plugin_id":     nil,
		"action_id":     nil,
		"action_params": map[string]any{},
		"loop":          false,
		"loop_interval": 0,
	}
}

func (invokePluginAction) Execute(ctx context.Context, req ActionRequest) ActionResult {
	ac := ensureActionCtx(req.Context)
	data := req.Action.Data
	pluginID := strings.TrimSpace(dataString(data, "plugin_id"))
	actionID := strings.TrimSpace(dataString(data, "action_id"))
	if pluginID == "" || actionID == "" {
		return ActionResult{Success: false, Done: true, Message: "未选择要调用的插件或动作", Context: ac}
	}
	if req.Deps == nil || req.Deps.PluginGateway == nil {
		return ActionResult{Success: false, Done: true, Message: "插件宿主网关未装配", Context: ac}
	}
	actionParams, _ := data["action_params"].(map[string]any)
	payload := map[string]any{
		"workflow_id":   req.WorkflowID,
		"action_id":     actionID,
		"action_params": actionParams,
		"context":       ac,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return ActionResult{Success: false, Done: true, Message: fmt.Sprintf("序列化插件入参失败: %v", err), Context: ac}
	}
	status, respBody, _, err := req.Deps.PluginGateway.InvokeAction(ctx, pluginID, actionID, "POST", body, nil)
	if err != nil {
		return ActionResult{Success: false, Done: true, Message: fmt.Sprintf("调用插件动作失败: %v", err), Context: ac}
	}
	if status < 200 || status >= 300 {
		return ActionResult{Success: false, Done: true, Message: fmt.Sprintf("插件动作返回状态码 %d", status), Context: ac}
	}

	var outputs map[string]any
	if len(respBody) > 0 {
		var respObj map[string]any
		if json.Unmarshal(respBody, &respObj) == nil {
			if okVal, hasOK := respObj["success"].(bool); hasOK && !okVal {
				msg, _ := respObj["message"].(string)
				if msg == "" {
					msg = fmt.Sprintf("插件 %s 动作 %s 执行失败", pluginID, actionID)
				}
				return ActionResult{Success: false, Done: true, Message: msg, Context: ac}
			}
			if rawCtx, ok := respObj["context"]; ok && rawCtx != nil {
				if cb, mErr := json.Marshal(rawCtx); mErr == nil {
					var updated ActionContext
					if json.Unmarshal(cb, &updated) == nil {
						updated.EnsurePartitions()
						ac = &updated
					}
				}
			}
			if rawOut, ok := respObj["outputs"].(map[string]any); ok {
				outputs = rawOut
			} else {
				outputs = respObj
			}
		}
	}
	return ActionResult{
		Success: true,
		Done:    true,
		Message: fmt.Sprintf("插件 %s 动作 %s 执行成功", pluginID, actionID),
		Context: ac,
		Outputs: outputs,
	}
}

// ==================== 10. NoteAction ====================

type noteAction struct{}

func (noteAction) Type() string            { return "NoteAction" }
func (noteAction) Name() string            { return "备注" }
func (noteAction) Description() string     { return "给工作流添加备注" }
func (noteAction) Contract() ActionContract { return ActionContract{} }
func (noteAction) DefaultData() map[string]any {
	return map[string]any{}
}
func (noteAction) Execute(_ context.Context, req ActionRequest) ActionResult {
	return ActionResult{
		Success: true,
		Done:    true,
		Context: ensureActionCtx(req.Context),
	}
}

// ==================== 11. ScanFileAction ====================

type scanFileAction struct{}

func (scanFileAction) Type() string        { return "ScanFileAction" }
func (scanFileAction) Name() string        { return "扫描目录" }
func (scanFileAction) Description() string { return "扫描目录文件到队列" }
func (scanFileAction) Contract() ActionContract {
	out := []ContractField{{Name: "fileitems", Label: "文件", Kind: "list"}}
	return ActionContract{
		Outputs:         out,
		ConditionFields: out,
	}
}
func (scanFileAction) DefaultData() map[string]any {
	return map[string]any{
		"storage":       "local",
		"directory":     nil,
		"loop":          false,
		"loop_interval": 0,
	}
}

func (scanFileAction) Execute(ctx context.Context, req ActionRequest) ActionResult {
	ac := ensureActionCtx(req.Context)
	data := req.Action.Data
	storage := dataString(data, "storage")
	if storage == "" {
		storage = "local"
	}
	dir := strings.TrimSpace(dataString(data, "directory"))
	if dir == "" {
		return ActionResult{Success: true, Done: true, Message: "扫描到 0 个文件", Context: ac, Outputs: map[string]any{"fileitems": []FileItem{}}}
	}
	if req.Deps == nil || req.Deps.Storage == nil {
		return ActionResult{Success: false, Done: true, Message: "存储服务未装配", Context: ac}
	}
	rootItem, err := req.Deps.Storage.GetFileItem(ctx, storage, dir)
	if err != nil || rootItem == nil {
		return ActionResult{Success: false, Done: true, Message: fmt.Sprintf("目录不存在: 【%s】%s", storage, dir), Context: ac}
	}
	files, err := req.Deps.Storage.ListFiles(ctx, *rootItem, true)
	if err != nil {
		return ActionResult{Success: false, Done: true, Message: fmt.Sprintf("扫描目录失败: %v", err), Context: ac}
	}
	allowed := req.Deps.allowedMediaExts()
	matched := make([]FileItem, 0, len(files))
	for _, f := range files {
		if ctx.Err() != nil {
			return ActionResult{Success: false, Done: true, Message: "工作流已取消", Context: ac}
		}
		if f.Type == "dir" {
			continue
		}
		ext := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(f.Extension), "."))
		if ext == "" {
			ext = strings.ToLower(strings.TrimPrefix(path.Ext(f.Path), "."))
		}
		if ext == "" {
			continue
		}
		if _, ok := allowed["."+ext]; !ok {
			continue
		}
		matched = append(matched, f)
	}
	if len(matched) > 0 {
		ac.FileItems = append(ac.FileItems, matched...)
	}
	return ActionResult{
		Success: true,
		Done:    true,
		Message: fmt.Sprintf("扫描到 %d 个文件", len(matched)),
		Context: ac,
		Outputs: map[string]any{"fileitems": matched},
	}
}

// ==================== 12. ScrapeFileAction ====================

type scrapeFileAction struct{}

func (scrapeFileAction) Type() string        { return "ScrapeFileAction" }
func (scrapeFileAction) Name() string        { return "刮削文件" }
func (scrapeFileAction) Description() string { return "刮削媒体信息和图片" }
func (scrapeFileAction) Contract() ActionContract {
	out := []ContractField{{Name: "fileitems", Label: "文件", Kind: "list"}}
	return ActionContract{
		Inputs:          []ContractField{{Name: "fileitems", Label: "文件", Kind: "list"}},
		Outputs:         out,
		ConditionFields: out,
	}
}
func (scrapeFileAction) DefaultData() map[string]any {
	return map[string]any{"loop": false, "loop_interval": 0}
}

func (scrapeFileAction) Execute(ctx context.Context, req ActionRequest) ActionResult {
	ac := ensureActionCtx(req.Context)
	if len(ac.FileItems) == 0 {
		return ActionResult{Success: true, Done: true, Message: "成功刮削 0 个文件，失败 0 个", Context: ac, Outputs: map[string]any{"fileitems": []FileItem{}}}
	}
	if req.Deps == nil || req.Deps.Media == nil {
		return ActionResult{Success: false, Done: true, Message: "媒体刮削服务未装配", Context: ac}
	}

	var scraped []FileItem
	seen := make(map[string]struct{})
	failed := 0
	for _, f := range ac.FileItems {
		if ctx.Err() != nil {
			return ActionResult{Success: false, Done: true, Message: "工作流已取消", Context: ac}
		}
		if f.Path == "" {
			continue
		}
		if _, dup := seen[f.Path]; dup {
			continue
		}
		seen[f.Path] = struct{}{}
		if req.Deps.Storage != nil {
			exists, err := req.Deps.Storage.Exists(ctx, f)
			if err != nil || !exists {
				continue
			}
		}
		if req.State != nil && req.State.CheckCache(req.Action.ID, f.Path) {
			continue
		}
		meta, media, err := req.Deps.Media.RecognizeByPath(ctx, f.Path)
		if err != nil || media == nil {
			failed++
			continue
		}
		if err := req.Deps.Media.ScrapeMetadata(ctx, f, meta, media); err != nil {
			failed++
			continue
		}
		scraped = append(scraped, f)
		if req.State != nil {
			req.State.SaveCache(req.Action.ID, f.Path)
		}
	}
	hasErr := len(scraped) == 0 && failed > 0
	return ActionResult{
		Success: !hasErr,
		Done:    true,
		Message: fmt.Sprintf("成功刮削 %d 个文件，失败 %d 个", len(scraped), failed),
		Context: ac,
		Outputs: map[string]any{"fileitems": scraped},
	}
}

// ==================== 13. SendEventAction（对接 domain.EventPublisher） ====================

type sendEventAction struct{}

func (sendEventAction) Type() string            { return "SendEventAction" }
func (sendEventAction) Name() string            { return "发送事件" }
func (sendEventAction) Description() string     { return "发送任务执行事件" }
func (sendEventAction) Contract() ActionContract { return ActionContract{} }
func (sendEventAction) DefaultData() map[string]any {
	return map[string]any{"loop": false, "loop_interval": 0}
}

// EventWorkflowExecution 表示工作流 SendEventAction 派发的标准事件类型。
const EventWorkflowExecution domain.EventType = "workflow.execution"

func (sendEventAction) Execute(ctx context.Context, req ActionRequest) ActionResult {
	ac := ensureActionCtx(req.Context)
	if req.Deps != nil && req.Deps.EventPublisher != nil {
		ev, err := req.Deps.EventPublisher.DispatchChain(ctx, EventWorkflowExecution, ac)
		if err != nil {
			return ActionResult{Success: false, Done: true, Message: fmt.Sprintf("派发工作流事件失败: %v", err), Context: ac}
		}
		if ev != nil && ev.Blocked {
			reason := ev.Reason
			if reason == "" {
				reason = "工作流事件被拦截"
			}
			return ActionResult{Success: false, Done: true, Message: reason, Context: ac}
		}
		if ev != nil && ev.ModifiedPayload != nil {
			if updated, ok := ev.ModifiedPayload.(*ActionContext); ok && updated != nil {
				ac = updated
			}
		}
		req.Deps.EventPublisher.Publish(ctx, EventWorkflowExecution, map[string]any{
			"workflow_id": req.WorkflowID,
			"action_id":   req.Action.ID,
			"progress":    ac.Progress,
		})
	}
	return ActionResult{
		Success: true,
		Done:    true,
		Message: "工作流事件已发送",
		Context: ac,
	}
}

// ==================== 14. SendMessageAction（对接 domain.NotificationSender） ====================

type sendMessageAction struct{}

func (sendMessageAction) Type() string            { return "SendMessageAction" }
func (sendMessageAction) Name() string            { return "发送消息" }
func (sendMessageAction) Description() string     { return "发送任务执行消息" }
func (sendMessageAction) Contract() ActionContract { return ActionContract{} }
func (sendMessageAction) DefaultData() map[string]any {
	return map[string]any{
		"client":        []string{},
		"userid":        nil,
		"loop":          false,
		"loop_interval": 0,
	}
}

func (sendMessageAction) Execute(ctx context.Context, req ActionRequest) ActionResult {
	ac := ensureActionCtx(req.Context)
	data := req.Action.Data
	clients := dataStringSlice(data, "client")
	if len(clients) == 0 {
		clients = []string{""}
	}
	userID := dataString(data, "userid")

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("当前进度：%d%%", ac.Progress))
	idx := 1
	for _, h := range ac.ExecuteHistory {
		if strings.TrimSpace(h.Message) == "" {
			continue
		}
		sb.WriteString(fmt.Sprintf("\n%d. %s：%s", idx, h.Action, h.Message))
		idx++
	}
	msgText := sb.String()

	if req.Deps != nil && req.Deps.Notifier != nil {
		link := req.Deps.WorkflowLink
		if link == "" {
			link = "#/workflow"
		}
		for _, ch := range clients {
			if _, err := req.Deps.Notifier.Send(ctx, domain.NotificationMessage{
				Channel: ch,
				MType:   "工作流",
				Title:   "【工作流执行结果】",
				Text:    msgText,
				UserID:  userID,
				Link:    link,
			}); err != nil {
				return ActionResult{Success: false, Done: true, Message: fmt.Sprintf("发送通知失败: %v", err), Context: ac}
			}
		}
	}
	return ActionResult{
		Success: true,
		Done:    true,
		Message: "工作流消息已发送",
		Context: ac,
	}
}

// ==================== 15. TransferFileAction ====================

type transferFileAction struct{}

func (transferFileAction) Type() string        { return "TransferFileAction" }
func (transferFileAction) Name() string        { return "整理文件" }
func (transferFileAction) Description() string { return "整理队列中的文件" }
func (transferFileAction) Contract() ActionContract {
	out := []ContractField{{Name: "fileitems", Label: "文件", Kind: "list"}}
	return ActionContract{
		Inputs: []ContractField{
			{Name: "downloads", Label: "下载任务", Kind: "list"},
			{Name: "fileitems", Label: "文件", Kind: "list"},
		},
		Outputs:         out,
		ConditionFields: out,
		ConcurrencyKey:  "transfer",
	}
}
func (transferFileAction) DefaultData() map[string]any {
	return map[string]any{
		"source":        "downloads",
		"loop":          false,
		"loop_interval": 0,
	}
}

func (transferFileAction) Execute(ctx context.Context, req ActionRequest) ActionResult {
	ac := ensureActionCtx(req.Context)
	if req.Deps == nil || req.Deps.Transfer == nil {
		return ActionResult{Success: false, Done: true, Message: "整理服务未装配", Context: ac}
	}
	source := dataString(req.Action.Data, "source")
	if source == "" {
		source = "downloads"
	}

	var transferred []FileItem
	failed := 0

	if source == "downloads" {
		for _, dl := range ac.Downloads {
			if ctx.Err() != nil {
				return ActionResult{Success: false, Done: true, Message: "工作流已取消", Context: ac}
			}
			if !dl.Completed || strings.TrimSpace(dl.Path) == "" {
				continue
			}
			if req.State != nil && req.State.CheckCache(req.Action.ID, dl.DownloadID) {
				continue
			}
			var fi *FileItem
			if req.Deps.Storage != nil {
				var err error
				fi, err = req.Deps.Storage.GetFileItem(ctx, "local", dl.Path)
				if err != nil || fi == nil {
					continue
				}
			} else {
				fi = &FileItem{Storage: "local", Path: dl.Path, Name: path.Base(dl.Path)}
			}
			if done, _ := req.Deps.Transfer.IsTransferred(ctx, fi.Path, fi.Storage); done {
				continue
			}
			if err := req.Deps.Transfer.Transfer(ctx, *fi); err != nil {
				failed++
				continue
			}
			transferred = append(transferred, *fi)
			if req.State != nil {
				req.State.SaveCache(req.Action.ID, dl.DownloadID)
			}
		}
		if len(transferred) > 0 {
			ac.FileItems = append(ac.FileItems, transferred...)
		}
	} else {
		remaining := make([]FileItem, 0, len(ac.FileItems))
		for _, fi := range ac.FileItems {
			if ctx.Err() != nil {
				return ActionResult{Success: false, Done: true, Message: "工作流已取消", Context: ac}
			}
			if strings.TrimSpace(fi.Path) == "" {
				remaining = append(remaining, fi)
				continue
			}
			if req.State != nil && req.State.CheckCache(req.Action.ID, fi.Path) {
				remaining = append(remaining, fi)
				continue
			}
			if done, _ := req.Deps.Transfer.IsTransferred(ctx, fi.Path, fi.Storage); done {
				remaining = append(remaining, fi)
				continue
			}
			if err := req.Deps.Transfer.Transfer(ctx, fi); err != nil {
				failed++
				remaining = append(remaining, fi)
				continue
			}
			transferred = append(transferred, fi)
			if req.State != nil {
				req.State.SaveCache(req.Action.ID, fi.Path)
			}
		}
		ac.FileItems = remaining
	}

	hasErr := len(transferred) == 0 && failed > 0
	return ActionResult{
		Success: !hasErr,
		Done:    true,
		Message: fmt.Sprintf("整理成功 %d 个文件，失败 %d 个", len(transferred), failed),
		Context: ac,
		Outputs: map[string]any{"fileitems": transferred},
	}
}

// ==================== 辅助参数提取函数 ====================

func ensureActionCtx(c *ActionContext) *ActionContext {
	if c == nil {
		return NewActionContext()
	}
	c.EnsurePartitions()
	return c
}

func dataString(data map[string]any, key string) string {
	if data == nil {
		return ""
	}
	v, ok := data[key]
	if !ok || v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	default:
		return fmt.Sprint(x)
	}
}

func dataBool(data map[string]any, key string) bool {
	if data == nil {
		return false
	}
	v, ok := data[key]
	if !ok || v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return strings.EqualFold(strings.TrimSpace(x), "true") || strings.TrimSpace(x) == "1"
	case float64:
		return x != 0
	case int:
		return x != 0
	default:
		return false
	}
}

func dataPositiveInt(data map[string]any, key string) int {
	v, ok := dataOptionalInt(data, key)
	if !ok || v <= 0 {
		return 0
	}
	return v
}

func dataOptionalInt(data map[string]any, key string) (int, bool) {
	if data == nil {
		return 0, false
	}
	v, ok := data[key]
	if !ok || v == nil {
		return 0, false
	}
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		return int(x), true
	case json.Number:
		n, err := x.Int64()
		return int(n), err == nil
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, false
		}
		n, err := strconv.Atoi(s)
		return n, err == nil
	default:
		return 0, false
	}
}

func dataOptionalFloat(data map[string]any, key string) (float64, bool) {
	if data == nil {
		return 0, false
	}
	v, ok := data[key]
	if !ok || v == nil {
		return 0, false
	}
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		s := strings.TrimSpace(x)
		if s == "" {
			return 0, false
		}
		f, err := strconv.ParseFloat(s, 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func dataStringSlice(data map[string]any, key string) []string {
	if data == nil {
		return nil
	}
	v, ok := data[key]
	if !ok || v == nil {
		return nil
	}
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			if s := strings.TrimSpace(fmt.Sprint(item)); s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		if s := strings.TrimSpace(x); s != "" {
			return []string{s}
		}
		return nil
	default:
		return nil
	}
}

func dataInt64Slice(data map[string]any, key string) []int64 {
	if data == nil {
		return nil
	}
	v, ok := data[key]
	if !ok || v == nil {
		return nil
	}
	switch x := v.(type) {
	case []int64:
		return x
	case []int:
		out := make([]int64, len(x))
		for i, n := range x {
			out[i] = int64(n)
		}
		return out
	case []any:
		out := make([]int64, 0, len(x))
		for _, item := range x {
			if n, ok := toInt(item); ok {
				out = append(out, int64(n))
			} else if s, ok := item.(string); ok {
				if parsed, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil {
					out = append(out, parsed)
				}
			}
		}
		return out
	default:
		return nil
	}
}

func sleepContext(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
