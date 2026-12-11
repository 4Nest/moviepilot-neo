package pluginsdk

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// 标准插件最小权限声明常量（manifest.yaml 中显式声明，宿主逐项强校验）。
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
)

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

var (
	validPluginIDRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{1,63}$`)
	knownPerms      = map[string]struct{}{
		PermKVRead:           {},
		PermKVWrite:          {},
		PermConfigRead:       {},
		PermConfigWrite:      {},
		PermDownloaderRead:   {},
		PermDownloaderWrite:  {},
		PermMediaServerRead:  {},
		PermMediaServerWrite: {},
		PermTransferRead:     {},
		PermNotifySend:       {},
		PermSubscribeRead:    {},
		PermSubscribeWrite:   {},
		PermUserRead:         {},
		PermUserWrite:        {},
		PermEventEmit:        {},
	}
	knownHooks = map[string]struct{}{
		HookAuthIntercept:      {},
		HookSubscribeIntercept: {},
		HookMessageAction:      {},
	}
)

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

// UISpec 描述插件的前端渲染声明。
type UISpec struct {
	Mode     string `yaml:"mode" json:"mode"`                             // json_schema | esm | hybrid
	ESMEntry string `yaml:"esm_entry,omitempty" json:"esm_entry,omitempty"` // 相对插件目录，如 ui/dist/index.mjs
}

// Manifest 对应 <CONFIG_DIR>/plugins/<dir>/manifest.yaml 的标准清单契约。
type Manifest struct {
	ID               string           `yaml:"id" json:"id"`
	StorageNamespace string           `yaml:"storage_namespace,omitempty" json:"storage_namespace"`
	Name             string           `yaml:"name" json:"name"`
	Version          string           `yaml:"version" json:"version"`
	Description      string           `yaml:"description,omitempty" json:"description,omitempty"`
	Author           string           `yaml:"author,omitempty" json:"author,omitempty"`
	AuthorURL        string           `yaml:"author_url,omitempty" json:"author_url,omitempty"`
	Icon             string           `yaml:"icon,omitempty" json:"icon,omitempty"`
	Label            string           `yaml:"label,omitempty" json:"label,omitempty"`
	Order            int              `yaml:"order,omitempty" json:"order,omitempty"`
	AuthLevel        int              `yaml:"auth_level,omitempty" json:"auth_level,omitempty"`
	Binary           string           `yaml:"binary" json:"binary"`
	Permissions      []string         `yaml:"permissions,omitempty" json:"permissions,omitempty"`
	Hooks            []string         `yaml:"hooks,omitempty" json:"hooks,omitempty"`
	CronJobs         []CronJobSpec    `yaml:"cron_jobs,omitempty" json:"cron_jobs,omitempty"`
	SidebarNav       []SidebarNavItem `yaml:"sidebar_nav,omitempty" json:"sidebar_nav,omitempty"`
	UI               UISpec           `yaml:"ui,omitempty" json:"ui"`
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

// Normalize 填充默认存储命名空间与默认渲染模式。
func (m *Manifest) Normalize() {
	m.ID = strings.TrimSpace(m.ID)
	m.StorageNamespace = strings.TrimSpace(m.StorageNamespace)
	if m.StorageNamespace == "" {
		m.StorageNamespace = m.ID
	}
	m.Name = strings.TrimSpace(m.Name)
	if m.Name == "" {
		m.Name = m.ID
	}
	m.Version = strings.TrimSpace(m.Version)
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

	// 去重并规范化权限和 Hook
	m.Permissions = dedupStrings(m.Permissions)
	m.Hooks = dedupStrings(m.Hooks)
}

// Validate 校验 Manifest 必填字段、路径安全性与声明范围。
func (m *Manifest) Validate() error {
	if !validPluginIDRe.MatchString(m.ID) {
		return fmt.Errorf("非法插件 id %q（需以字母开头，2~64 位字母数字下划线或连字符）", m.ID)
	}
	if !validPluginIDRe.MatchString(m.StorageNamespace) {
		return fmt.Errorf("非法 storage_namespace %q", m.StorageNamespace)
	}
	if m.Version == "" {
		return fmt.Errorf("插件 %s 缺少 version 字段", m.ID)
	}
	if m.Binary == "" {
		return fmt.Errorf("插件 %s 缺少 binary 字段", m.ID)
	}
	if strings.Contains(m.Binary, "..") || filepath.IsAbs(m.Binary) {
		return fmt.Errorf("插件 %s 的 binary 路径不安全: %q", m.ID, m.Binary)
	}
	for _, perm := range m.Permissions {
		if _, ok := knownPerms[perm]; !ok {
			return fmt.Errorf("插件 %s 声明了未授权的未知权限: %q", m.ID, perm)
		}
	}
	for _, h := range m.Hooks {
		if _, ok := knownHooks[h]; !ok {
			return fmt.Errorf("插件 %s 声明了未知 Hook: %q", m.ID, h)
		}
	}
	switch m.UI.Mode {
	case RenderModeJSONSchema, RenderModeESM, RenderModeHybrid:
	default:
		return fmt.Errorf("插件 %s 的 ui.mode 无效: %q", m.ID, m.UI.Mode)
	}
	if m.UI.ESMEntry != "" && (strings.Contains(m.UI.ESMEntry, "..") || strings.HasPrefix(m.UI.ESMEntry, "/")) {
		return fmt.Errorf("插件 %s 的 ui.esm_entry 路径不安全: %q", m.ID, m.UI.ESMEntry)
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
