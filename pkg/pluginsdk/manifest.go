package pluginsdk

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// Plugin API 版本与运行形态常量。
const (
	CurrentAPIVersion = 1
	RuntimeBinary     = "binary"

	DefaultProxyMaxBodyMB      = 64
	MaxProxyMaxBodyMB          = 256
	DefaultProxyMaxConcurrency = 8
	MaxProxyMaxConcurrency     = 64
	DefaultMaxMemoryMB         = 512
)

// 插件信任等级常量（贯穿源分发、安装审批与前端安全隔离）。
const (
	TrustLevelOfficial  = "official"
	TrustLevelVerified  = "verified"
	TrustLevelCommunity = "community"
)

// 前端挂载协议常量。
const (
	MountProtocolMount       = "mount"        // 标准 mount(container, ctx) 协议
	MountProtocolLegacyReact = "legacy_react" // 兼容旧 official React 直挂导出
	MountProtocolIframe      = "iframe"       // community 级 sandbox iframe + postMessage 桥
)

// 标准插件最小权限声明常量（manifest.yaml 中显式声明，宿主按「manifest ∩ 用户授权快照」双校验）。
const (
	PermKVRead           = "kv:read"
	PermKVWrite          = "kv:write"
	PermConfigRead       = "config:read"
	PermConfigWrite      = "config:write"
	PermDownloaderRead   = "downloader:read"
	PermDownloaderWrite  = "downloader:write"
	PermMediaServerRead  = "mediaserver:read"
	PermMediaServerWrite = "mediaserver:write"
	PermTransferRead     = "transfer:read"
	PermNotifySend       = "notify:send"
	PermSubscribeRead    = "subscribe:read"
	PermSubscribeWrite   = "subscribe:write"
	PermUserRead         = "user:read"
	PermUserWrite        = "user:write"
	PermEventEmit        = "event:emit"

	// Plugin API v1 新增海拉鲁级能力权限
	PermStorageRead    = "storage:read"
	PermStorageWrite   = "storage:write"
	PermMediaRecognize = "media:recognize"
	PermMetadataRead   = "metadata:read"
	PermSiteRead       = "site:read"
	PermUIESM          = "ui:esm"

	// 动态跨插件调用权限前缀：仅允许精确目标 ID（plugin:call:<TargetID>），严禁通配符！
	PermPluginCallPrefix = "plugin:call:"
)

// PluginCallPermission 构造精确目标的跨插件调用权限标识。
func PluginCallPermission(targetPluginID string) string {
	return PermPluginCallPrefix + strings.TrimSpace(targetPluginID)
}

// 标准 Hook 名称常量。
const (
	HookAuthIntercept      = "auth.intercept"
	HookSubscribeIntercept = "subscribe.intercept"
	HookMessageAction      = "message.action"
)

// 前端渲染模式常量。
const (
	RenderModeJSONSchema = "json_schema"
	RenderModeESM        = "esm"
	RenderModeHybrid     = "hybrid"
)

// 风险等级常量。
const (
	RiskLevelLow    = "low"
	RiskLevelMedium = "medium"
	RiskLevelHigh   = "high"
)

// PermissionRiskInfo 描述单项权限的中文名称、风险等级与审批提示，供安装/授权弹窗展示。
type PermissionRiskInfo struct {
	Permission  string `json:"permission"`
	Label       string `json:"label"`
	RiskLevel   string `json:"risk_level"` // low | medium | high
	Description string `json:"description"`
	HighRisk    bool   `json:"high_risk"`
}

var (
	validPluginIDRe       = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{1,63}$`)
	validIdentifierRe     = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	validExportActionRe   = regexp.MustCompile(`^[A-Za-z0-9_./-]{1,64}$`)
	validBinaryDepNameRe  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	validMCPToolNameRe    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,48}$`)
	nonMCPCharRe          = regexp.MustCompile(`[^A-Za-z0-9_-]`)
	knownStaticPermRisks  = []PermissionRiskInfo{
		{Permission: PermKVRead, Label: "读取插件私有键值", RiskLevel: RiskLevelLow, Description: "读取插件自身隔离命名空间内的键值数据。"},
		{Permission: PermKVWrite, Label: "写入插件私有键值", RiskLevel: RiskLevelLow, Description: "写入或删除插件自身隔离命名空间内的键值数据。"},
		{Permission: PermConfigRead, Label: "读取插件配置", RiskLevel: RiskLevelLow, Description: "读取当前插件自身的持久化配置项。"},
		{Permission: PermConfigWrite, Label: "修改插件配置", RiskLevel: RiskLevelLow, Description: "保存或更新当前插件自身的持久化配置项。"},
		{Permission: PermDownloaderRead, Label: "读取下载器状态", RiskLevel: RiskLevelLow, Description: "读取 qBittorrent / Transmission 的任务列表、做种与磁盘空间快照。"},
		{Permission: PermDownloaderWrite, Label: "操作下载器（含删种）", RiskLevel: RiskLevelHigh, HighRisk: true, Description: "高危：可向下载器发起删除种子甚至删除源文件的不可逆操作。"},
		{Permission: PermMediaServerRead, Label: "读取媒体服信息", RiskLevel: RiskLevelLow, Description: "读取 Emby / Jellyfin / Plex 媒体库及用户只读摘要（不暴露 API Key）。"},
		{Permission: PermMediaServerWrite, Label: "修改媒体服与触发刷新", RiskLevel: RiskLevelMedium, Description: "可触发媒体库局部/全局刷新或管理媒体服用户策略（API Key 留在宿主）。"},
		{Permission: PermTransferRead, Label: "读取整理历史与安全索引", RiskLevel: RiskLevelLow, Description: "按游标读取媒体整理历史记录及 115 上云安全锁状态。"},
		{Permission: PermNotifySend, Label: "发送与编辑系统通知", RiskLevel: RiskLevelMedium, Description: "通过宿主已配置的通知渠道发送或原地编辑消息卡片。"},
		{Permission: PermSubscribeRead, Label: "读取订阅列表", RiskLevel: RiskLevelLow, Description: "查询系统或用户的影视订阅列表。"},
		{Permission: PermSubscribeWrite, Label: "创建与删除订阅", RiskLevel: RiskLevelMedium, Description: "代表系统提交正式订阅、归档订阅历史或删除用户订阅。"},
		{Permission: PermUserRead, Label: "读取本地用户列表", RiskLevel: RiskLevelLow, Description: "读取 MoviePilot 本地用户摘要（不含密码哈希）。"},
		{Permission: PermUserWrite, Label: "修改本地用户", RiskLevel: RiskLevelHigh, HighRisk: true, Description: "高危：可启停、改名迁移或删除非超管本地用户。"},
		{Permission: PermEventEmit, Label: "发布系统事件", RiskLevel: RiskLevelMedium, Description: "向宿主内部事件总线广播标准业务事件。"},
		{Permission: PermStorageRead, Label: "读取媒体库与存储文件", RiskLevel: RiskLevelLow, Description: "列出已配置媒体库根目录下的文件，并支持流式 Range 读取或 115 短时流（不暴露凭据）。"},
		{Permission: PermStorageWrite, Label: "写入媒体库附属文件", RiskLevel: RiskLevelHigh, HighRisk: true, Description: "高危：可在已配置媒体库根目录内写入字幕、封面与 NFO（白名单扩展名且 ≤ 20MB）。"},
		{Permission: PermMediaRecognize, Label: "调用媒体名称识别", RiskLevel: RiskLevelLow, Description: "调用宿主 NeoLex v2 媒体解析引擎识别文件名与路径。"},
		{Permission: PermMetadataRead, Label: "查询元数据缓存", RiskLevel: RiskLevelLow, Description: "复用宿主 TMDB 缓存与代理查询影视元数据（不暴露 API Key）。"},
		{Permission: PermSiteRead, Label: "读取站点脱敏列表", RiskLevel: RiskLevelLow, Description: "读取站点 ID、名称、域名与启用态（严禁包含 Cookie、UA、Token 或代理凭据）。"},
		{Permission: PermUIESM, Label: "加载自定义前端界面", RiskLevel: RiskLevelHigh, HighRisk: true, Description: "高危：在插件页加载自定义前端代码（official/verified 走 Shadow DOM，community 走无同源权限 sandbox iframe）。"},
	}
	knownPerms      map[string]PermissionRiskInfo
	knownHooks      = map[string]struct{}{
		HookAuthIntercept:      {},
		HookSubscribeIntercept: {},
		HookMessageAction:      {},
	}
)

func init() {
	knownPerms = make(map[string]PermissionRiskInfo, len(knownStaticPermRisks))
	for _, info := range knownStaticPermRisks {
		knownPerms[info.Permission] = info
	}
}

// PermissionRiskCatalog 返回所有标准权限及动态 plugin:call:<ID> 的中文风险目录，供前端审批弹窗与 CLI 报告展示。
func PermissionRiskCatalog() []PermissionRiskInfo {
	out := make([]PermissionRiskInfo, 0, len(knownStaticPermRisks)+1)
	out = append(out, knownStaticPermRisks...)
	out = append(out, PermissionRiskInfo{
		Permission:  PermPluginCallPrefix + "<ID>",
		Label:       "跨插件 RPC 调用",
		RiskLevel:   RiskLevelHigh,
		HighRisk:    true,
		Description: "高危：允许向指定目标插件的已导出动作发起跨插件 RPC 调用（禁止通配符，须逐个指定目标 ID）。",
	})
	return out
}

// DescribePermission 返回单个权限（含动态 plugin:call:<TargetID>）的中文风险信息。
func DescribePermission(perm string) PermissionRiskInfo {
	p := strings.TrimSpace(perm)
	if info, ok := knownPerms[p]; ok {
		return info
	}
	if strings.HasPrefix(p, PermPluginCallPrefix) {
		target := strings.TrimPrefix(p, PermPluginCallPrefix)
		return PermissionRiskInfo{
			Permission:  p,
			Label:       fmt.Sprintf("调用插件 %s 的导出动作", target),
			RiskLevel:   RiskLevelHigh,
			HighRisk:    true,
			Description: fmt.Sprintf("高危：允许向目标插件 %s 的 exports 白名单动作发起跨插件 RPC 调用。", target),
		}
	}
	return PermissionRiskInfo{
		Permission:  p,
		Label:       "未知权限 (" + p + ")",
		RiskLevel:   RiskLevelHigh,
		HighRisk:    true,
		Description: "未登记的权限声明，默认按高危拦截。",
	}
}

// DescribePermissions 批量返回一组权限的中文风险信息列表。
func DescribePermissions(perms []string) []PermissionRiskInfo {
	if len(perms) == 0 {
		return nil
	}
	out := make([]PermissionRiskInfo, 0, len(perms))
	for _, p := range perms {
		out = append(out, DescribePermission(p))
	}
	return out
}

// IsValidPermission 校验单个权限字符串是否合法（禁止 plugin:call:* 通配符）。
func IsValidPermission(perm string) bool {
	p := strings.TrimSpace(perm)
	if _, ok := knownPerms[p]; ok {
		return true
	}
	if strings.HasPrefix(p, PermPluginCallPrefix) {
		target := strings.TrimPrefix(p, PermPluginCallPrefix)
		if strings.ContainsAny(target, "*?") {
			return false
		}
		return validPluginIDRe.MatchString(target)
	}
	return false
}

// FormatMCPToolName 将插件 ID 与工具名规范化为符合各 MCP 客户端要求的名称：plugin_<id>_<tool>（仅 [a-zA-Z0-9_-]，≤ 64 字符）。
func FormatMCPToolName(pluginID, toolName string) string {
	cleanID := nonMCPCharRe.ReplaceAllString(strings.TrimSpace(pluginID), "_")
	cleanTool := nonMCPCharRe.ReplaceAllString(strings.TrimSpace(toolName), "_")
	full := "plugin_" + cleanID + "_" + cleanTool
	if len(full) > 64 {
		full = full[:64]
	}
	return full
}

// CronJobSpec 描述插件声明的定时巡检任务。
type CronJobSpec struct {
	ID          string `yaml:"id" json:"id"`
	Name        string `yaml:"name" json:"name"`
	Expr        string `yaml:"expr" json:"expr"`
	Action      string `yaml:"action,omitempty" json:"action,omitempty"`
	Description string `yaml:"description,omitempty" json:"description,omitempty"`
}

// SidebarNavItem 描述插件向主站侧栏注册的导航入口。
type SidebarNavItem struct {
	NavKey     string `yaml:"nav_key" json:"nav_key"`
	Title      string `yaml:"title" json:"title"`
	Icon       string `yaml:"icon" json:"icon"`
	Section    string `yaml:"section" json:"section"`       // organize | system | automation | cloud
	Permission string `yaml:"permission" json:"permission"` // admin | manage | user
	Order      int    `yaml:"order" json:"order"`
}

// HTTPProxyRouteSpec 描述透明代理中某个子路径前缀的最低角色放宽策略。
type HTTPProxyRouteSpec struct {
	Prefix  string `yaml:"prefix" json:"prefix"`     // 必须以 "/" 开头，如 "/upload"、"/subtitle/"
	MinRole string `yaml:"min_role" json:"min_role"` // admin | user（默认 admin）
}

// HTTPProxySpec 描述插件是否开启 UDS HTTP 透明代理（支持 Multipart 流式上传与大响应转发）。
type HTTPProxySpec struct {
	Enabled        bool                 `yaml:"enabled" json:"enabled"`
	MaxBodyMB      int                  `yaml:"max_body_mb,omitempty" json:"max_body_mb,omitempty"`         // 默认 64，上限 256
	MaxConcurrency int                  `yaml:"max_concurrency,omitempty" json:"max_concurrency,omitempty"` // 默认 8，上限 64
	Routes         []HTTPProxyRouteSpec `yaml:"routes,omitempty" json:"routes,omitempty"`
}

// WorkflowActionSpec 描述插件向 L3 工作流引擎注册的自定义动作节点（类型名：plugin.<ID>.<ActionID>）。
type WorkflowActionSpec struct {
	ID          string         `yaml:"id" json:"id"`
	Name        string         `yaml:"name" json:"name"`
	Description string         `yaml:"description,omitempty" json:"description,omitempty"`
	Action      string         `yaml:"action,omitempty" json:"action,omitempty"` // 对应插件动作路径，默认 /workflow/<id>
	Params      []UIFormField  `yaml:"params,omitempty" json:"params,omitempty"`
	InputSchema map[string]any `yaml:"input_schema,omitempty" json:"input_schema,omitempty"`
}

// MCPToolSpec 描述插件向 L4 MCP Server 动态注册的工具（工具名：plugin_<id>_<name>）。
type MCPToolSpec struct {
	Name        string         `yaml:"name" json:"name"`
	Description string         `yaml:"description,omitempty" json:"description,omitempty"`
	ReadOnly    bool           `yaml:"read_only,omitempty" json:"read_only,omitempty"` // 默认 false（adminOnly）；声明 true 且授权后普通 MCP 用户可用
	Action      string         `yaml:"action,omitempty" json:"action,omitempty"`       // 对应插件动作路径，默认 /mcp/<name>
	InputSchema map[string]any `yaml:"input_schema,omitempty" json:"input_schema,omitempty"`
}

// RequiresSpec 描述插件运行所需的外部依赖（如 ffmpeg、7z 等）。
type RequiresSpec struct {
	Binaries []string `yaml:"binaries,omitempty" json:"binaries,omitempty"`
}

// ResourcesSpec 描述插件进程组的资源配额。
type ResourcesSpec struct {
	MaxMemoryMB int `yaml:"max_memory_mb,omitempty" json:"max_memory_mb,omitempty"` // 默认 512 MB
}

// UISpec 描述插件的前端渲染声明。
type UISpec struct {
	Mode          string `yaml:"mode" json:"mode"`                                         // json_schema | esm | hybrid
	ESMEntry      string `yaml:"esm_entry,omitempty" json:"esm_entry,omitempty"`           // 相对插件目录，如 ui/dist/index.mjs
	ESMCSS        string `yaml:"esm_css,omitempty" json:"esm_css,omitempty"`               // 相对插件目录，如 ui/dist/style.css
	MountProtocol string `yaml:"mount_protocol,omitempty" json:"mount_protocol,omitempty"` // mount | legacy_react | iframe
}

// Manifest 对应 <CONFIG_DIR>/plugins/<dir>/manifest.yaml 的 Plugin API v1 标准清单契约。
type Manifest struct {
	APIVersion       int                  `yaml:"api_version" json:"api_version"`
	Runtime          string               `yaml:"runtime,omitempty" json:"runtime"`
	ID               string               `yaml:"id" json:"id"`
	StorageNamespace string               `yaml:"storage_namespace,omitempty" json:"storage_namespace"`
	Name             string               `yaml:"name" json:"name"`
	Version          string               `yaml:"version" json:"version"`
	MinCoreVersion   string               `yaml:"min_core_version,omitempty" json:"min_core_version,omitempty"`
	MaxCoreVersion   string               `yaml:"max_core_version,omitempty" json:"max_core_version,omitempty"`
	Description      string               `yaml:"description,omitempty" json:"description,omitempty"`
	Author           string               `yaml:"author,omitempty" json:"author,omitempty"`
	AuthorURL        string               `yaml:"author_url,omitempty" json:"author_url,omitempty"`
	Icon             string               `yaml:"icon,omitempty" json:"icon,omitempty"`
	Label            string               `yaml:"label,omitempty" json:"label,omitempty"`
	Order            int                  `yaml:"order,omitempty" json:"order,omitempty"`
	AuthLevel        int                  `yaml:"auth_level,omitempty" json:"auth_level,omitempty"`
	Binary           string               `yaml:"binary" json:"binary"`
	Permissions      []string             `yaml:"permissions,omitempty" json:"permissions,omitempty"`
	Hooks            []string             `yaml:"hooks,omitempty" json:"hooks,omitempty"`
	Events           []string             `yaml:"events,omitempty" json:"events,omitempty"`
	HTTPProxy        HTTPProxySpec        `yaml:"http_proxy,omitempty" json:"http_proxy"`
	Exports          []string             `yaml:"exports,omitempty" json:"exports,omitempty"`
	WorkflowActions  []WorkflowActionSpec `yaml:"workflow_actions,omitempty" json:"workflow_actions,omitempty"`
	MCPTools         []MCPToolSpec        `yaml:"mcp_tools,omitempty" json:"mcp_tools,omitempty"`
	Requires         RequiresSpec         `yaml:"requires,omitempty" json:"requires"`
	Resources        ResourcesSpec        `yaml:"resources,omitempty" json:"resources"`
	CronJobs         []CronJobSpec        `yaml:"cron_jobs,omitempty" json:"cron_jobs,omitempty"`
	SidebarNav       []SidebarNavItem     `yaml:"sidebar_nav,omitempty" json:"sidebar_nav,omitempty"`
	UI               UISpec               `yaml:"ui,omitempty" json:"ui"`
}

// LoadManifestFile 从指定文件路径读取并验证 manifest.yaml。
func LoadManifestFile(path string) (*Manifest, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("读取 manifest 失败 (%s): %w", path, err)
	}
	return ParseManifest(raw)
}

// ParseManifest 解析 YAML 字节流并补全默认值与合法性校验。
func ParseManifest(raw []byte) (*Manifest, error) {
	var m Manifest
	if err := yaml.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("解析 manifest.yaml 失败: %w", err)
	}
	m.Normalize()
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// Normalize 填充默认运行形态、命名空间、代理限额、资源配额与渲染模式。
func (m *Manifest) Normalize() {
	m.ID = strings.TrimSpace(m.ID)
	m.Runtime = strings.ToLower(strings.TrimSpace(m.Runtime))
	if m.Runtime == "" {
		m.Runtime = RuntimeBinary
	}
	m.StorageNamespace = strings.TrimSpace(m.StorageNamespace)
	if m.StorageNamespace == "" {
		m.StorageNamespace = m.ID
	}
	m.Name = strings.TrimSpace(m.Name)
	if m.Name == "" {
		m.Name = m.ID
	}
	m.Version = strings.TrimSpace(m.Version)
	m.MinCoreVersion = strings.TrimSpace(m.MinCoreVersion)
	m.MaxCoreVersion = strings.TrimSpace(m.MaxCoreVersion)
	m.Binary = strings.TrimSpace(m.Binary)

	m.UI.Mode = strings.ToLower(strings.TrimSpace(m.UI.Mode))
	if m.UI.Mode == "" {
		if strings.TrimSpace(m.UI.ESMEntry) != "" {
			m.UI.Mode = RenderModeHybrid
		} else {
			m.UI.Mode = RenderModeJSONSchema
		}
	}
	m.UI.ESMEntry = strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(m.UI.ESMEntry)), "/")
	m.UI.ESMCSS = strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(m.UI.ESMCSS)), "/")
	m.UI.MountProtocol = strings.ToLower(strings.TrimSpace(m.UI.MountProtocol))

	// HTTP 代理默认值
	if m.HTTPProxy.Enabled {
		if m.HTTPProxy.MaxBodyMB == 0 {
			m.HTTPProxy.MaxBodyMB = DefaultProxyMaxBodyMB
		}
		if m.HTTPProxy.MaxConcurrency == 0 {
			m.HTTPProxy.MaxConcurrency = DefaultProxyMaxConcurrency
		}
	}
	for i := range m.HTTPProxy.Routes {
		m.HTTPProxy.Routes[i].Prefix = strings.TrimSpace(m.HTTPProxy.Routes[i].Prefix)
		role := strings.ToLower(strings.TrimSpace(m.HTTPProxy.Routes[i].MinRole))
		if role == "" {
			role = "admin"
		}
		m.HTTPProxy.Routes[i].MinRole = role
	}

	// 资源看门狗默认值
	if m.Resources.MaxMemoryMB == 0 {
		m.Resources.MaxMemoryMB = DefaultMaxMemoryMB
	}

	// 工作流与 MCP 动作默认路径规范化
	for i := range m.WorkflowActions {
		m.WorkflowActions[i].ID = strings.TrimSpace(m.WorkflowActions[i].ID)
		m.WorkflowActions[i].Name = strings.TrimSpace(m.WorkflowActions[i].Name)
		if m.WorkflowActions[i].Name == "" {
			m.WorkflowActions[i].Name = m.WorkflowActions[i].ID
		}
		act := strings.TrimSpace(m.WorkflowActions[i].Action)
		if act == "" && m.WorkflowActions[i].ID != "" {
			act = "/workflow/" + m.WorkflowActions[i].ID
		}
		if act != "" && !strings.HasPrefix(act, "/") {
			act = "/" + act
		}
		m.WorkflowActions[i].Action = act
	}
	for i := range m.MCPTools {
		m.MCPTools[i].Name = strings.TrimSpace(m.MCPTools[i].Name)
		act := strings.TrimSpace(m.MCPTools[i].Action)
		if act == "" && m.MCPTools[i].Name != "" {
			act = "/mcp/" + m.MCPTools[i].Name
		}
		if act != "" && !strings.HasPrefix(act, "/") {
			act = "/" + act
		}
		m.MCPTools[i].Action = act
	}

	// 去重并规范化列表字段
	m.Permissions = dedupStrings(m.Permissions)
	m.Hooks = dedupStrings(m.Hooks)
	m.Events = dedupStrings(m.Events)
	m.Requires.Binaries = dedupStrings(m.Requires.Binaries)

	if len(m.Exports) > 0 {
		cleaned := make([]string, 0, len(m.Exports))
		for _, exp := range m.Exports {
			v := strings.TrimPrefix(strings.TrimSpace(exp), "/")
			if v != "" {
				cleaned = append(cleaned, v)
			}
		}
		m.Exports = dedupStrings(cleaned)
	}
}

// Validate 校验 Plugin API v1 清单必填字段、版本兼容格式、路径安全性、权限与扩展声明范围。
func (m *Manifest) Validate() error {
	if m.APIVersion != CurrentAPIVersion {
		return fmt.Errorf("插件 %s 声明了不支持的 api_version: %d（当前宿主仅支持 %d）", m.ID, m.APIVersion, CurrentAPIVersion)
	}
	if m.Runtime != RuntimeBinary {
		return fmt.Errorf("插件 %s 声明了不支持的 runtime: %q（一期仅支持 %q）", m.ID, m.Runtime, RuntimeBinary)
	}
	if !validPluginIDRe.MatchString(m.ID) {
		return fmt.Errorf("非法插件 id %q（需以字母开头，2~64 位字母数字下划线或连字符）", m.ID)
	}
	if !validPluginIDRe.MatchString(m.StorageNamespace) {
		return fmt.Errorf("非法 storage_namespace %q", m.StorageNamespace)
	}
	if m.Version == "" {
		return fmt.Errorf("插件 %s 缺少 version 字段", m.ID)
	}
	if m.MinCoreVersion != "" {
		if _, err := ParseSemver(m.MinCoreVersion); err != nil {
			return fmt.Errorf("插件 %s 的 min_core_version 无效: %w", m.ID, err)
		}
	}
	if m.MaxCoreVersion != "" {
		if _, err := ParseSemver(m.MaxCoreVersion); err != nil {
			return fmt.Errorf("插件 %s 的 max_core_version 无效: %w", m.ID, err)
		}
	}
	if m.MinCoreVersion != "" && m.MaxCoreVersion != "" {
		if cmp, err := CompareSemver(m.MinCoreVersion, m.MaxCoreVersion); err == nil && cmp > 0 {
			return fmt.Errorf("插件 %s 的 min_core_version (%s) 大于 max_core_version (%s)", m.ID, m.MinCoreVersion, m.MaxCoreVersion)
		}
	}
	if m.Binary == "" {
		return fmt.Errorf("插件 %s 缺少 binary 字段", m.ID)
	}
	if strings.Contains(m.Binary, "..") || filepath.IsAbs(m.Binary) || strings.ContainsAny(m.Binary, "\x00\\") {
		return fmt.Errorf("插件 %s 的 binary 路径不安全: %q", m.ID, m.Binary)
	}

	for _, perm := range m.Permissions {
		if !IsValidPermission(perm) {
			return fmt.Errorf("插件 %s 声明了未授权或非法的权限: %q（动态调用必须使用 plugin:call:<TargetID> 且禁止通配符）", m.ID, perm)
		}
	}
	for _, h := range m.Hooks {
		if _, ok := knownHooks[h]; !ok {
			return fmt.Errorf("插件 %s 声明了未知 Hook: %q", m.ID, h)
		}
	}
	for _, ev := range m.Events {
		if !IsKnownPluginEvent(ev) {
			return fmt.Errorf("插件 %s 声明了未知订阅事件: %q", m.ID, ev)
		}
	}

	// HTTP 透明代理配置校验
	if m.HTTPProxy.MaxBodyMB < 0 || m.HTTPProxy.MaxBodyMB > MaxProxyMaxBodyMB {
		return fmt.Errorf("插件 %s 的 http_proxy.max_body_mb 超出范围 (1~%d): %d", m.ID, MaxProxyMaxBodyMB, m.HTTPProxy.MaxBodyMB)
	}
	if m.HTTPProxy.MaxConcurrency < 0 || m.HTTPProxy.MaxConcurrency > MaxProxyMaxConcurrency {
		return fmt.Errorf("插件 %s 的 http_proxy.max_concurrency 超出范围 (1~%d): %d", m.ID, MaxProxyMaxConcurrency, m.HTTPProxy.MaxConcurrency)
	}
	for _, rt := range m.HTTPProxy.Routes {
		if !strings.HasPrefix(rt.Prefix, "/") || strings.Contains(rt.Prefix, "..") {
			return fmt.Errorf("插件 %s 的 http_proxy.routes.prefix 不安全: %q", m.ID, rt.Prefix)
		}
		if rt.MinRole != "admin" && rt.MinRole != "user" {
			return fmt.Errorf("插件 %s 的 http_proxy.routes.min_role 无效: %q（仅允许 admin 或 user）", m.ID, rt.MinRole)
		}
	}

	// 跨插件导出动作校验
	for _, exp := range m.Exports {
		if strings.Contains(exp, "..") || !validExportActionRe.MatchString(exp) {
			return fmt.Errorf("插件 %s 声明了非法的导出动作: %q", m.ID, exp)
		}
	}

	// 工作流动作校验
	seenWF := make(map[string]struct{}, len(m.WorkflowActions))
	for _, wf := range m.WorkflowActions {
		if !validIdentifierRe.MatchString(wf.ID) {
			return fmt.Errorf("插件 %s 声明了非法 workflow_actions.id: %q", m.ID, wf.ID)
		}
		if _, dup := seenWF[wf.ID]; dup {
			return fmt.Errorf("插件 %s 存在重复的 workflow_actions.id: %q", m.ID, wf.ID)
		}
		seenWF[wf.ID] = struct{}{}
	}

	// MCP 工具校验
	seenMCP := make(map[string]struct{}, len(m.MCPTools))
	for _, tool := range m.MCPTools {
		if !validMCPToolNameRe.MatchString(tool.Name) {
			return fmt.Errorf("插件 %s 声明了非法 mcp_tools.name: %q（仅允许 [A-Za-z0-9_-]，≤48 字符）", m.ID, tool.Name)
		}
		if _, dup := seenMCP[tool.Name]; dup {
			return fmt.Errorf("插件 %s 存在重复的 mcp_tools.name: %q", m.ID, tool.Name)
		}
		if len("plugin_"+nonMCPCharRe.ReplaceAllString(m.ID, "_")+"_"+tool.Name) > 64 {
			return fmt.Errorf("插件 %s 的 MCP 工具完整名称超过 64 字符上限: %q", m.ID, tool.Name)
		}
		seenMCP[tool.Name] = struct{}{}
	}

	// 外部二进制依赖名校验
	for _, bin := range m.Requires.Binaries {
		if !validBinaryDepNameRe.MatchString(bin) || strings.Contains(bin, "..") {
			return fmt.Errorf("插件 %s 声明了非法的外部二进制依赖名: %q", m.ID, bin)
		}
	}

	// 资源配额校验
	if m.Resources.MaxMemoryMB < 0 {
		return fmt.Errorf("插件 %s 的 resources.max_memory_mb 不能为负数: %d", m.ID, m.Resources.MaxMemoryMB)
	}

	// UI 声明校验
	switch m.UI.Mode {
	case RenderModeJSONSchema, RenderModeESM, RenderModeHybrid:
	default:
		return fmt.Errorf("插件 %s 的 ui.mode 无效: %q", m.ID, m.UI.Mode)
	}
	if m.UI.ESMEntry != "" && (strings.Contains(m.UI.ESMEntry, "..") || strings.HasPrefix(m.UI.ESMEntry, "/") || strings.Contains(m.UI.ESMEntry, "://")) {
		return fmt.Errorf("插件 %s 的 ui.esm_entry 路径不安全: %q", m.ID, m.UI.ESMEntry)
	}
	if m.UI.ESMCSS != "" && (strings.Contains(m.UI.ESMCSS, "..") || strings.HasPrefix(m.UI.ESMCSS, "/") || strings.Contains(m.UI.ESMCSS, "://")) {
		return fmt.Errorf("插件 %s 的 ui.esm_css 路径不安全: %q", m.ID, m.UI.ESMCSS)
	}
	switch m.UI.MountProtocol {
	case "", MountProtocolMount, MountProtocolLegacyReact, MountProtocolIframe:
	default:
		return fmt.Errorf("插件 %s 的 ui.mount_protocol 无效: %q", m.ID, m.UI.MountProtocol)
	}
	return nil
}

// HasPermission 判断清单是否声明了指定权限。
func (m *Manifest) HasPermission(perm string) bool {
	for _, p := range m.Permissions {
		if p == perm {
			return true
		}
	}
	return false
}

// HasHook 判断清单是否声明了指定 Hook。
func (m *Manifest) HasHook(hook string) bool {
	for _, h := range m.Hooks {
		if h == hook {
			return true
		}
	}
	return false
}

// SubscribesEvent 判断清单是否在 events 或 hooks 中订阅了指定事件。
func (m *Manifest) SubscribesEvent(eventType string) bool {
	for _, ev := range m.Events {
		if ev == eventType {
			return true
		}
	}
	return m.HasHook(eventType)
}

// HasExport 判断清单的 exports 白名单是否导出了指定动作（自动忽略前导斜杠）。
func (m *Manifest) HasExport(action string) bool {
	target := strings.TrimPrefix(strings.TrimSpace(action), "/")
	if target == "" {
		return false
	}
	for _, exp := range m.Exports {
		if strings.TrimPrefix(strings.TrimSpace(exp), "/") == target {
			return true
		}
	}
	return false
}

// EffectiveMaxBodyBytes 返回透明代理单次请求体最大字节数（默认 64MB，上限 256MB）。
func (m *Manifest) EffectiveMaxBodyBytes() int64 {
	mb := m.HTTPProxy.MaxBodyMB
	if mb <= 0 {
		mb = DefaultProxyMaxBodyMB
	}
	if mb > MaxProxyMaxBodyMB {
		mb = MaxProxyMaxBodyMB
	}
	return int64(mb) * 1024 * 1024
}

// EffectiveMaxConcurrency 返回透明代理单插件最大并发请求数（默认 8，上限 64）。
func (m *Manifest) EffectiveMaxConcurrency() int {
	c := m.HTTPProxy.MaxConcurrency
	if c <= 0 {
		c = DefaultProxyMaxConcurrency
	}
	if c > MaxProxyMaxConcurrency {
		c = MaxProxyMaxConcurrency
	}
	return c
}

// EffectiveMaxMemoryMB 返回进程组内存看门狗上限（默认 512MB）。
func (m *Manifest) EffectiveMaxMemoryMB() int {
	if m.Resources.MaxMemoryMB <= 0 {
		return DefaultMaxMemoryMB
	}
	return m.Resources.MaxMemoryMB
}

func dedupStrings(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, item := range in {
		v := strings.TrimSpace(item)
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}
