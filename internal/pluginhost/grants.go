package pluginhost

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	// systemconfig 持久化键前缀
	sysCfgPrefixPluginGrants = "PluginGrants:"
	sysCfgPrefixPluginMeta   = "PluginMeta:"

	// 插件授权状态枚举（供前端展示「待授权」提示与门禁）
	GrantStatusGranted      = "granted"
	GrantStatusPendingGrant = "pending_grant"
)

// PluginGrantRecord 持久化在 systemconfig 键 PluginGrants:<id> 中的用户授权快照。
type PluginGrantRecord struct {
	PluginID  string   `json:"plugin_id"`
	Version   string   `json:"version"`
	Granted   []string `json:"granted"`
	GrantedAt string   `json:"granted_at"`
	GrantedBy string   `json:"granted_by"`
}

// InstalledPluginMeta 持久化在 systemconfig 键 PluginMeta:<id> 中的安装来源与信任等级元数据。
type InstalledPluginMeta struct {
	PluginID        string `json:"plugin_id"`
	TrustLevel      string `json:"trust_level"` // official | verified | community
	RegistryID      string `json:"registry_id,omitempty"`
	RegistryURL     string `json:"registry_url,omitempty"`
	Publisher       string `json:"publisher,omitempty"`
	FetchedViaProxy bool   `json:"fetched_via_proxy,omitempty"`
	InstalledAt     string `json:"installed_at,omitempty"`
	InstalledBy     string `json:"installed_by,omitempty"`
}

// isBuiltinOfficialPlugin 判断是否为仓内内置的两款官方插件（首次升级自动迁移一次授权）。
func isBuiltinOfficialPlugin(pluginID string) bool {
	return pluginID == "SeedCleaner" || pluginID == "EmbyUserManager"
}

// ensureInitialGrantsAndMeta 在 Discover 阶段加载每个插件的授权快照与信任元数据；
// 仅对首次升级且尚未落盘 PluginGrants:<id> 的两款内置官方插件执行一次性自动授权迁移。
func (m *Manager) ensureInitialGrantsAndMeta(ctx context.Context, mp *managedPlugin) {
	manifest := mp.getManifest()
	pluginID := manifest.ID

	grantRec, found, err := m.loadGrantRecord(ctx, pluginID)
	if err == nil && !found && isBuiltinOfficialPlugin(pluginID) {
		grantRec = &PluginGrantRecord{
			PluginID:  pluginID,
			Version:   manifest.Version,
			Granted:   append([]string(nil), manifest.Permissions...),
			GrantedAt: time.Now().UTC().Format(time.RFC3339),
			GrantedBy: "system:builtin-migration",
		}
		if saveErr := m.saveGrantRecord(ctx, grantRec); saveErr != nil {
			m.logHost("WARN", "plugin:"+pluginID, "内置官方插件首次权限迁移落盘失败", map[string]any{"error": saveErr.Error()})
		} else {
			m.logHost("INFO", "plugin:"+pluginID, "内置官方插件首次启动已自动迁移授予已声明权限", map[string]any{
				"version": manifest.Version,
				"count":   len(grantRec.Granted),
			})
		}
	}

	metaRec, metaFound, _ := m.loadPluginMeta(ctx, pluginID)
	if !metaFound {
		trust := pluginsdk.TrustLevelCommunity
		if isBuiltinOfficialPlugin(pluginID) {
			trust = pluginsdk.TrustLevelOfficial
		}
		metaRec = &InstalledPluginMeta{
			PluginID:   pluginID,
			TrustLevel: trust,
		}
		if isBuiltinOfficialPlugin(pluginID) {
			_ = m.savePluginMeta(ctx, metaRec)
		}
	}

	mp.mu.Lock()
	if grantRec != nil {
		cp := *grantRec
		cp.Granted = append([]string(nil), grantRec.Granted...)
		mp.grants = &cp
	} else {
		mp.grants = nil
	}
	if metaRec != nil {
		cpMeta := *metaRec
		mp.meta = cpMeta
	}
	mp.mu.Unlock()
}

// isPermissionGranted 校验指定插件的授权快照是否包含某项权限（用于 host_bridge 强校验 manifest ∩ granted）。
func (m *Manager) isPermissionGranted(mp *managedPlugin, perm string) bool {
	if perm == "" {
		return true
	}
	mp.mu.RLock()
	defer mp.mu.RUnlock()
	if mp.grants == nil {
		return false
	}
	for _, g := range mp.grants.Granted {
		if g == perm {
			return true
		}
	}
	return false
}

// computeGrantState 计算单个插件的授权状态（granted | pending_grant）、已授权列表与待授权差异列表。
func computeGrantState(manifest pluginsdk.Manifest, rec *PluginGrantRecord) (status string, granted []string, pending []string) {
	grantedSet := make(map[string]struct{})
	if rec != nil {
		for _, g := range rec.Granted {
			grantedSet[g] = struct{}{}
		}
	}
	for _, p := range manifest.Permissions {
		if _, ok := grantedSet[p]; ok {
			granted = append(granted, p)
		} else {
			pending = append(pending, p)
		}
	}
	if len(pending) > 0 {
		return GrantStatusPendingGrant, granted, pending
	}
	return GrantStatusGranted, granted, nil
}

// GetPluginGrants 返回指定插件当前的持久化授权快照。
func (m *Manager) GetPluginGrants(ctx context.Context, pluginID string) (*PluginGrantRecord, error) {
	mp := m.findPlugin(pluginID)
	canonicalID := strings.TrimSpace(pluginID)
	if mp != nil {
		canonicalID = mp.getManifest().ID
	}
	rec, found, err := m.loadGrantRecord(ctx, canonicalID)
	if err != nil {
		return nil, err
	}
	if !found || rec == nil {
		return &PluginGrantRecord{
			PluginID: canonicalID,
			Granted:  []string{},
		}, nil
	}
	return rec, nil
}

// UpdatePluginGrants 更新用户对指定插件的权限授权快照（仅允许授予 manifest 中合法声明的权限），实时生效无需重启。
func (m *Manager) UpdatePluginGrants(ctx context.Context, pluginID string, granted []string, grantedBy string) (*PluginGrantRecord, error) {
	mp := m.findPlugin(pluginID)
	if mp == nil {
		return nil, fmt.Errorf("未找到插件: %s", pluginID)
	}
	manifest := mp.getManifest()
	declared := make(map[string]struct{}, len(manifest.Permissions))
	for _, p := range manifest.Permissions {
		declared[p] = struct{}{}
	}

	seen := make(map[string]struct{}, len(granted))
	cleanGranted := make([]string, 0, len(granted))
	for _, raw := range granted {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		if !pluginsdk.IsValidPermission(p) {
			return nil, fmt.Errorf("包含非法权限标识: %q", p)
		}
		if _, ok := declared[p]; !ok {
			return nil, fmt.Errorf("权限 %q 未在插件 %s 的 manifest.yaml 中声明", p, manifest.ID)
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		cleanGranted = append(cleanGranted, p)
	}
	sort.Strings(cleanGranted)

	if strings.TrimSpace(grantedBy) == "" {
		grantedBy = m.cfg.Superuser
	}
	rec := &PluginGrantRecord{
		PluginID:  manifest.ID,
		Version:   manifest.Version,
		Granted:   cleanGranted,
		GrantedAt: time.Now().UTC().Format(time.RFC3339),
		GrantedBy: grantedBy,
	}
	if err := m.saveGrantRecord(ctx, rec); err != nil {
		return nil, fmt.Errorf("保存插件授权快照失败: %w", err)
	}

	mp.mu.Lock()
	cp := *rec
	cp.Granted = append([]string(nil), rec.Granted...)
	mp.grants = &cp
	mp.mu.Unlock()

	m.logHost("INFO", "plugin:"+manifest.ID, "更新插件权限授权快照", map[string]any{
		"version":    manifest.Version,
		"granted":    cleanGranted,
		"granted_by": grantedBy,
	})
	m.notifyLifecycle(manifest.ID, "grants_updated")
	return rec, nil
}

// ComputePermissionDiff 计算升级或重新安装时的新增与移除权限差异（基于当前已授权快照）。
func (m *Manager) ComputePermissionDiff(ctx context.Context, pluginID string, nextPerms []string) (added []string, removed []string, currentGranted []string) {
	rec, found, _ := m.loadGrantRecord(ctx, pluginID)
	curSet := make(map[string]struct{})
	if found && rec != nil {
		currentGranted = append([]string(nil), rec.Granted...)
		for _, p := range rec.Granted {
			curSet[p] = struct{}{}
		}
	}
	nextSet := make(map[string]struct{}, len(nextPerms))
	for _, p := range nextPerms {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		nextSet[p] = struct{}{}
		if _, ok := curSet[p]; !ok {
			added = append(added, p)
		}
	}
	for p := range curSet {
		if _, ok := nextSet[p]; !ok {
			removed = append(removed, p)
		}
	}
	sort.Strings(added)
	sort.Strings(removed)
	sort.Strings(currentGranted)
	return added, removed, currentGranted
}

// ---------------- systemconfig 序列化读写辅助 ----------------

func (m *Manager) loadGrantRecord(ctx context.Context, pluginID string) (*PluginGrantRecord, bool, error) {
	var rec PluginGrantRecord
	ok, err := m.getSystemConfigJSON(ctx, sysCfgPrefixPluginGrants+pluginID, &rec)
	if err != nil || !ok {
		return nil, ok, err
	}
	if rec.PluginID == "" {
		rec.PluginID = pluginID
	}
	if rec.Granted == nil {
		rec.Granted = []string{}
	}
	return &rec, true, nil
}

func (m *Manager) saveGrantRecord(ctx context.Context, rec *PluginGrantRecord) error {
	if rec == nil || rec.PluginID == "" {
		return nil
	}
	return m.setSystemConfigValue(ctx, sysCfgPrefixPluginGrants+rec.PluginID, rec)
}

func (m *Manager) deleteGrantRecord(ctx context.Context, pluginID string) error {
	return m.deleteSystemConfigValue(ctx, sysCfgPrefixPluginGrants+pluginID)
}

func (m *Manager) loadPluginMeta(ctx context.Context, pluginID string) (*InstalledPluginMeta, bool, error) {
	var meta InstalledPluginMeta
	ok, err := m.getSystemConfigJSON(ctx, sysCfgPrefixPluginMeta+pluginID, &meta)
	if err != nil || !ok {
		return nil, ok, err
	}
	if meta.PluginID == "" {
		meta.PluginID = pluginID
	}
	if meta.TrustLevel == "" {
		meta.TrustLevel = pluginsdk.TrustLevelCommunity
	}
	return &meta, true, nil
}

func (m *Manager) savePluginMeta(ctx context.Context, meta *InstalledPluginMeta) error {
	if meta == nil || meta.PluginID == "" {
		return nil
	}
	return m.setSystemConfigValue(ctx, sysCfgPrefixPluginMeta+meta.PluginID, meta)
}

func (m *Manager) deletePluginMeta(ctx context.Context, pluginID string) error {
	return m.deleteSystemConfigValue(ctx, sysCfgPrefixPluginMeta+pluginID)
}

type systemConfigDeleter interface {
	DeleteConfig(ctx context.Context, key string) error
}

func (m *Manager) getSystemConfigJSON(ctx context.Context, key string, dst any) (bool, error) {
	var raw any
	var ok bool
	var err error
	if m.caps.SystemConfig != nil {
		raw, ok, err = m.caps.SystemConfig.GetConfig(ctx, key)
	} else {
		raw, ok = m.memStore.GetSystemConfig(key)
	}
	if err != nil || !ok || raw == nil {
		return false, err
	}
	encoded, mErr := json.Marshal(raw)
	if mErr != nil {
		return false, mErr
	}
	if string(encoded) == "null" {
		return false, nil
	}
	if err := json.Unmarshal(encoded, dst); err != nil {
		return false, err
	}
	return true, nil
}

func (m *Manager) setSystemConfigValue(ctx context.Context, key string, val any) error {
	// 规范化为 JSON 兼容结构，确保 SQLite/PostgreSQL systemconfig JSON 列无类型丢失
	var normalized any
	if val != nil {
		raw, err := json.Marshal(val)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &normalized); err != nil {
			return err
		}
	}
	if m.caps.SystemConfig != nil {
		return m.caps.SystemConfig.SetConfig(ctx, key, normalized)
	}
	m.memStore.SetSystemConfig(key, normalized)
	return nil
}

func (m *Manager) deleteSystemConfigValue(ctx context.Context, key string) error {
	if m.caps.SystemConfig != nil {
		if del, ok := m.caps.SystemConfig.(systemConfigDeleter); ok {
			return del.DeleteConfig(ctx, key)
		}
		return m.caps.SystemConfig.SetConfig(ctx, key, nil)
	}
	m.memStore.DeleteSystemConfig(key)
	return nil
}
