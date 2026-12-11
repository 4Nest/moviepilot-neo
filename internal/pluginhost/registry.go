package pluginhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

const (
	sysCfgPluginRegistries    = "PluginRegistries"
	sysCfgPluginDownloadProxy = "PluginDownloadProxy"

	officialRegistryID = "official"
	maxBackupVersions  = 2
)

// RegistrySource 表示用户在 PluginRegistries 中配置的单个去中心化插件源。
type RegistrySource struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	URL       string `json:"url"`
	Builtin   bool   `json:"builtin,omitempty"`
	Enabled   bool   `json:"enabled"`
	PublicKey string `json:"public_key,omitempty"` // 仅内置 official 或由官方 verified_publishers 动态匹配
}

// CatalogPluginItem 是聚合后的插件目录项（带信任等级、经代理拉取标注、核心版本兼容性与可升级状态）。
type CatalogPluginItem struct {
	pluginsdk.RegistryPlugin
	RegistryID       string                         `json:"registry_id"`
	RegistryName     string                         `json:"registry_name"`
	TrustLevel       string                         `json:"trust_level"` // official | verified | community
	Publisher        string                         `json:"publisher,omitempty"`
	FetchedViaProxy  bool                           `json:"fetched_via_proxy"`
	Compatible       bool                           `json:"compatible"`
	CompatReason     string                         `json:"compat_reason,omitempty"`
	PlatformSupported bool                          `json:"platform_supported"`
	Installed        bool                           `json:"installed"`
	InstalledVersion string                         `json:"installed_version,omitempty"`
	Upgradable       bool                           `json:"upgradable"`
	PermissionRisks  []pluginsdk.PermissionRiskInfo `json:"permission_risks,omitempty"`
}

// RegistryFetchStatus 汇报每个源的拉取状态与是否降级走了加速代理。
type RegistryFetchStatus struct {
	RegistryID      string `json:"registry_id"`
	RegistryName    string `json:"registry_name"`
	URL             string `json:"url"`
	TrustLevel      string `json:"trust_level"`
	FetchedViaProxy bool   `json:"fetched_via_proxy"`
	Verified        bool   `json:"verified"`
	PluginCount     int    `json:"plugin_count"`
	Error           string `json:"error,omitempty"`
}

// CatalogResponse 是 GET /api/v1/plugin/registries/catalog 的完整响应。
type CatalogResponse struct {
	Platform      string                `json:"platform"`
	CoreVersion   string                `json:"core_version"`
	DownloadProxy string                `json:"download_proxy,omitempty"`
	Registries    []RegistryFetchStatus `json:"registries"`
	Plugins       []CatalogPluginItem   `json:"plugins"`
}

// InspectInstallRequest 是 POST /api/v1/plugin/install/inspect 的请求入参。
type InspectInstallRequest struct {
	RegistryID string `json:"registry_id"`
	PluginID   string `json:"plugin_id"`
}

// InstallInspection 是安装/升级/本地导入前的完整预检与权限差异报告（驱动前端权限审批弹窗）。
type InstallInspection struct {
	PluginID            string                         `json:"plugin_id"`
	Name                string                         `json:"name"`
	Version             string                         `json:"version"`
	APIVersion          int                            `json:"api_version"`
	Runtime             string                         `json:"runtime"`
	Description         string                         `json:"description,omitempty"`
	Author              string                         `json:"author,omitempty"`
	TrustLevel          string                         `json:"trust_level"` // official | verified | community
	Publisher           string                         `json:"publisher,omitempty"`
	RegistryID          string                         `json:"registry_id,omitempty"`
	FetchedViaProxy     bool                           `json:"fetched_via_proxy"`
	Compatible          bool                           `json:"compatible"`
	CompatReason        string                         `json:"compat_reason,omitempty"`
	IsUpgrade           bool                           `json:"is_upgrade"`
	InstalledVersion    string                         `json:"installed_version,omitempty"`
	Permissions         []string                       `json:"permissions"`
	PermissionRisks     []pluginsdk.PermissionRiskInfo `json:"permission_risks"`
	AddedPermissions    []string                       `json:"added_permissions,omitempty"`
	AddedRisks          []pluginsdk.PermissionRiskInfo `json:"added_risks,omitempty"`
	RemovedPermissions  []string                       `json:"removed_permissions,omitempty"`
	CurrentGranted      []string                       `json:"current_granted,omitempty"`
	RequiresBinaries    []string                       `json:"requires_binaries,omitempty"`
	MissingBinaries     []string                       `json:"missing_binaries,omitempty"`
	Platform            string                         `json:"platform"`
	PlatformSupported   bool                           `json:"platform_supported"`
	ArtifactSHA256      string                         `json:"artifact_sha256,omitempty"`
	ArtifactSize        int64                          `json:"artifact_size,omitempty"`
}

// InstallRequest 是 POST /api/v1/plugin/install 的请求入参。
type InstallRequest struct {
	RegistryID           string   `json:"registry_id"`
	PluginID             string   `json:"plugin_id"`
	ConfirmedPermissions []string `json:"confirmed_permissions"`
	Actor                string   `json:"actor,omitempty"`
}

// PluginBackupInfo 描述 <CONFIG_DIR>/plugin_backups/<id>/<ver>/ 中的单个历史版本备份。
type PluginBackupInfo struct {
	Version   string `json:"version"`
	CreatedAt string `json:"created_at,omitempty"`
}

// UninstallResult 描述卸载插件的结果及卸载前检出的引用工作流。
type UninstallResult struct {
	PluginID            string              `json:"plugin_id"`
	PurgedData          bool                `json:"purged_data"`
	ReferencedWorkflows []WorkflowReference `json:"referenced_workflows,omitempty"`
}

type fetchedRegistry struct {
	source          RegistrySource
	index           *pluginsdk.RegistryIndex
	trustLevel      string
	publisher       string
	verified        bool
	fetchedViaProxy bool
}

// ---------------- 源列表与下载加速代理配置 ----------------

func (m *Manager) defaultOfficialRegistry() RegistrySource {
	return RegistrySource{
		ID:        officialRegistryID,
		Name:      "MoviePilot 官方插件源",
		URL:       m.cfg.OfficialRegistryURL,
		Builtin:   true,
		Enabled:   true,
		PublicKey: m.cfg.OfficialPublicKey,
	}
}

// ListRegistries 返回全部插件源（内置官方源恒排首位）与当前 GitHub 下载加速前缀。
func (m *Manager) ListRegistries(ctx context.Context) ([]RegistrySource, string, error) {
	var saved []RegistrySource
	_, _ = m.getSystemConfigJSON(ctx, sysCfgPluginRegistries, &saved)

	proxy := m.GetDownloadProxy(ctx)
	official := m.defaultOfficialRegistry()
	out := []RegistrySource{official}
	seen := map[string]struct{}{official.ID: {}}
	for _, s := range saved {
		id := strings.TrimSpace(s.ID)
		if id == "" || id == officialRegistryID {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		s.Builtin = false
		out = append(out, s)
	}
	return out, proxy, nil
}

// AddRegistry 添加或更新一个自定义插件源。
func (m *Manager) AddRegistry(ctx context.Context, src RegistrySource) (*RegistrySource, error) {
	src.ID = strings.TrimSpace(src.ID)
	src.Name = strings.TrimSpace(src.Name)
	src.URL = strings.TrimSpace(src.URL)
	if src.URL == "" {
		return nil, errors.New("插件源 URL 不能为空")
	}
	parsed, err := url.Parse(src.URL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, fmt.Errorf("无效的插件源 URL: %q", src.URL)
	}
	if src.ID == "" {
		// 按 host + path 末段生成简洁 ID
		base := strings.TrimSuffix(filepath.Base(parsed.Path), ".json")
		if base == "" || base == "." || base == "/" || base == "registry" {
			base = parsed.Hostname()
		}
		src.ID = sanitizeRegistryID(base)
	}
	if src.ID == officialRegistryID {
		return nil, errors.New("不允许覆盖内置官方插件源 ID 'official'")
	}
	if src.Name == "" {
		src.Name = src.ID
	}
	src.Builtin = false
	src.Enabled = true

	var saved []RegistrySource
	_, _ = m.getSystemConfigJSON(ctx, sysCfgPluginRegistries, &saved)
	updated := false
	for i := range saved {
		if saved[i].ID == src.ID {
			saved[i] = src
			updated = true
			break
		}
	}
	if !updated {
		saved = append(saved, src)
	}
	if err := m.setSystemConfigValue(ctx, sysCfgPluginRegistries, saved); err != nil {
		return nil, err
	}
	return &src, nil
}

// RemoveRegistry 删除一个自定义插件源（内置官方源不可删除）。
func (m *Manager) RemoveRegistry(ctx context.Context, registryID string) error {
	id := strings.TrimSpace(registryID)
	if id == "" {
		return errors.New("插件源 ID 不能为空")
	}
	if id == officialRegistryID {
		return errors.New("内置官方插件源不可删除")
	}
	var saved []RegistrySource
	_, _ = m.getSystemConfigJSON(ctx, sysCfgPluginRegistries, &saved)
	kept := make([]RegistrySource, 0, len(saved))
	found := false
	for _, s := range saved {
		if s.ID == id {
			found = true
			continue
		}
		kept = append(kept, s)
	}
	if !found {
		return fmt.Errorf("插件源不存在: %s", id)
	}
	return m.setSystemConfigValue(ctx, sysCfgPluginRegistries, kept)
}

// GetDownloadProxy 读取当前配置的 GitHub 下载加速前缀（PluginDownloadProxy）。
func (m *Manager) GetDownloadProxy(ctx context.Context) string {
	var proxy string
	if ok, _ := m.getSystemConfigJSON(ctx, sysCfgPluginDownloadProxy, &proxy); ok {
		return strings.TrimSpace(proxy)
	}
	return ""
}

// SetDownloadProxy 设置或清空 GitHub 下载加速前缀。
func (m *Manager) SetDownloadProxy(ctx context.Context, proxyPrefix string) error {
	clean := strings.TrimSpace(proxyPrefix)
	if clean != "" {
		u, err := url.Parse(clean)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("无效的下载加速代理前缀: %q", clean)
		}
		if !strings.HasSuffix(clean, "/") {
			clean += "/"
		}
	}
	return m.setSystemConfigValue(ctx, sysCfgPluginDownloadProxy, clean)
}

func sanitizeRegistryID(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	s := strings.Trim(b.String(), "-")
	if s == "" || s == officialRegistryID {
		return "custom-registry"
	}
	return s
}

// ---------------- 索引拉取（直连优先，失败才回退代理并标注）与 ed25519 验签 ----------------

func (m *Manager) httpClient() *http.Client {
	if m.cfg.HTTPClient != nil {
		return m.cfg.HTTPClient
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func applyDownloadProxy(proxyPrefix, rawURL string) string {
	if proxyPrefix == "" {
		return rawURL
	}
	return strings.TrimRight(proxyPrefix, "/") + "/" + strings.TrimLeft(rawURL, "/")
}

func (m *Manager) fetchBytesDirect(ctx context.Context, targetURL string, maxSize int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "MoviePilot-Neo-Go/"+m.cfg.CoreVersion)
	resp, err := m.httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d (%s)", resp.StatusCode, targetURL)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSize+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxSize {
		return nil, fmt.Errorf("响应体超过上限 (%d bytes)", maxSize)
	}
	return raw, nil
}

// fetchRegistryBytes 实现 C1 核心安全原则：registry.json 默认只直连拉取；
// 仅在直连失败且配置了 PluginDownloadProxy 时才回退代理拉取，并返回 viaProxy=true 供 UI 明确标注。
func (m *Manager) fetchRegistryBytes(ctx context.Context, targetURL, proxyPrefix string) (data []byte, viaProxy bool, err error) {
	data, directErr := m.fetchBytesDirect(ctx, targetURL, 8<<20)
	if directErr == nil {
		return data, false, nil
	}
	if proxyPrefix == "" {
		return nil, false, directErr
	}
	proxiedURL := applyDownloadProxy(proxyPrefix, targetURL)
	data, proxyErr := m.fetchBytesDirect(ctx, proxiedURL, 8<<20)
	if proxyErr != nil {
		return nil, false, fmt.Errorf("直连失败 (%v)，回退代理亦失败 (%v)", directErr, proxyErr)
	}
	return data, true, nil
}

func (m *Manager) fetchVerifiedRegistry(ctx context.Context, src RegistrySource, proxyPrefix string, verifiedMap map[string]pluginsdk.VerifiedPublisher) (*fetchedRegistry, error) {
	rawIndex, viaProxy, err := m.fetchRegistryBytes(ctx, src.URL, proxyPrefix)
	if err != nil {
		return nil, fmt.Errorf("拉取插件源 %s 失败: %w", src.ID, err)
	}

	var idx pluginsdk.RegistryIndex
	if err := json.Unmarshal(rawIndex, &idx); err != nil {
		return nil, fmt.Errorf("解析插件源 %s registry.json 失败: %w", src.ID, err)
	}

	res := &fetchedRegistry{
		source:          src,
		index:           &idx,
		trustLevel:      pluginsdk.TrustLevelCommunity,
		fetchedViaProxy: viaProxy,
	}

	// 判断是否需要 ed25519 验签（official 强制使用内置公钥，命中 verified_publishers 强制使用对应作者公钥）
	if src.ID == officialRegistryID || src.Builtin {
		sigURL := src.URL + ".sig"
		sigRaw, sigViaProxy, sigErr := m.fetchRegistryBytes(ctx, sigURL, proxyPrefix)
		if sigErr != nil {
			return nil, fmt.Errorf("官方源缺少签名文件 registry.json.sig: %w", sigErr)
		}
		if sigViaProxy {
			res.fetchedViaProxy = true
		}
		pubKey := src.PublicKey
		if pubKey == "" {
			pubKey = m.cfg.OfficialPublicKey
		}
		if err := VerifyEd25519Signature(pubKey, rawIndex, sigRaw); err != nil {
			return nil, fmt.Errorf("官方源签名校验失败: %w", err)
		}
		res.trustLevel = pluginsdk.TrustLevelOfficial
		res.publisher = "MoviePilot Official"
		res.verified = true
		return res, nil
	}

	normURL := normalizeRegistryURL(src.URL)
	if pub, ok := verifiedMap[normURL]; ok {
		sigURL := src.URL + ".sig"
		sigRaw, sigViaProxy, sigErr := m.fetchRegistryBytes(ctx, sigURL, proxyPrefix)
		if sigErr != nil {
			return nil, fmt.Errorf("认证作者源 %s 缺少签名文件 registry.json.sig: %w", pub.Name, sigErr)
		}
		if sigViaProxy {
			res.fetchedViaProxy = true
		}
		if err := VerifyEd25519Signature(pub.PublicKey, rawIndex, sigRaw); err != nil {
			return nil, fmt.Errorf("认证作者源 %s 签名校验失败: %w", pub.Name, err)
		}
		res.trustLevel = pluginsdk.TrustLevelVerified
		res.publisher = pub.Name
		res.verified = true
		return res, nil
	}

	return res, nil
}

func normalizeRegistryURL(raw string) string {
	return strings.TrimRight(strings.TrimSpace(raw), "/")
}

func (m *Manager) loadAllRegistriesWithVerifiedMap(ctx context.Context) (sources []RegistrySource, proxyPrefix string, verifiedMap map[string]pluginsdk.VerifiedPublisher, officialFetched *fetchedRegistry, officialErr error) {
	sources, proxyPrefix, _ = m.ListRegistries(ctx)
	verifiedMap = make(map[string]pluginsdk.VerifiedPublisher)
	for _, src := range sources {
		if src.ID == officialRegistryID && src.Enabled {
			officialFetched, officialErr = m.fetchVerifiedRegistry(ctx, src, proxyPrefix, nil)
			if officialErr == nil && officialFetched != nil && officialFetched.index != nil {
				for _, vp := range officialFetched.index.VerifiedPublishers {
					if vp.RegistryURL != "" && vp.PublicKey != "" {
						verifiedMap[normalizeRegistryURL(vp.RegistryURL)] = vp
					}
				}
			}
			break
		}
	}
	return sources, proxyPrefix, verifiedMap, officialFetched, officialErr
}

// FetchCatalog 聚合拉取全部已启用插件源目录，判定信任等级、核心版本兼容性与可升级标记。
func (m *Manager) FetchCatalog(ctx context.Context) (*CatalogResponse, error) {
	platformKey, platErr := CurrentPlatformKey()
	if platErr != nil {
		platformKey = runtime.GOOS + "/" + runtime.GOARCH
	}

	sources, proxyPrefix, verifiedMap, officialFetched, officialErr := m.loadAllRegistriesWithVerifiedMap(ctx)

	installed := make(map[string]PluginDetail)
	for _, d := range m.ListPluginDetails() {
		installed[d.ID] = d
	}

	resp := &CatalogResponse{
		Platform:      platformKey,
		CoreVersion:   m.cfg.CoreVersion,
		DownloadProxy: proxyPrefix,
		Registries:    make([]RegistryFetchStatus, 0, len(sources)),
		Plugins:       make([]CatalogPluginItem, 0),
	}

	for _, src := range sources {
		if !src.Enabled {
			continue
		}
		var fetched *fetchedRegistry
		var err error
		if src.ID == officialRegistryID {
			fetched, err = officialFetched, officialErr
		} else {
			fetched, err = m.fetchVerifiedRegistry(ctx, src, proxyPrefix, verifiedMap)
		}
		if err != nil {
			trust := pluginsdk.TrustLevelCommunity
			if src.ID == officialRegistryID {
				trust = pluginsdk.TrustLevelOfficial
			}
			resp.Registries = append(resp.Registries, RegistryFetchStatus{
				RegistryID:   src.ID,
				RegistryName: src.Name,
				URL:          src.URL,
				TrustLevel:   trust,
				Error:        err.Error(),
			})
			continue
		}

		resp.Registries = append(resp.Registries, RegistryFetchStatus{
			RegistryID:      src.ID,
			RegistryName:    src.Name,
			URL:             src.URL,
			TrustLevel:      fetched.trustLevel,
			FetchedViaProxy: fetched.fetchedViaProxy,
			Verified:        fetched.verified,
			PluginCount:     len(fetched.index.Plugins),
		})

		for _, rp := range fetched.index.Plugins {
			compat, compatReason := checkRegistryPluginCompat(rp, m.cfg.CoreVersion)
			_, platOK := rp.Artifacts[platformKey]
			inst, hasInst := installed[rp.ID]
			upgradable := false
			instVer := ""
			if hasInst {
				instVer = inst.Version
				if cmp, cErr := pluginsdk.CompareSemver(rp.Version, inst.Version); cErr == nil && cmp > 0 {
					upgradable = true
				}
			}
			resp.Plugins = append(resp.Plugins, CatalogPluginItem{
				RegistryPlugin:    rp,
				RegistryID:        src.ID,
				RegistryName:      src.Name,
				TrustLevel:        fetched.trustLevel,
				Publisher:         fetched.publisher,
				FetchedViaProxy:   fetched.fetchedViaProxy,
				Compatible:        compat,
				CompatReason:      compatReason,
				PlatformSupported: platOK,
				Installed:         hasInst,
				InstalledVersion:  instVer,
				Upgradable:        upgradable,
				PermissionRisks:   pluginsdk.DescribePermissions(rp.Permissions),
			})
		}
	}

	return resp, nil
}

func checkRegistryPluginCompat(rp pluginsdk.RegistryPlugin, coreVersion string) (bool, string) {
	if rp.APIVersion != pluginsdk.CurrentAPIVersion {
		return false, fmt.Sprintf("不支持的 api_version: %d（仅支持 %d）", rp.APIVersion, pluginsdk.CurrentAPIVersion)
	}
	rt := strings.ToLower(strings.TrimSpace(rp.Runtime))
	if rt != "" && rt != pluginsdk.RuntimeBinary {
		return false, fmt.Sprintf("不支持的 runtime: %s", rp.Runtime)
	}
	return pluginsdk.IsCoreVersionCompatible(coreVersion, rp.MinCoreVersion, rp.MaxCoreVersion)
}

// ---------------- C2: 预检、安装、升级、本地导入、回滚、卸载 ----------------

// InspectInstall 在真正下载安装前检查源内目标插件的 API 版本、核心兼容性、平台产物、缺失依赖与权限新增差异。
func (m *Manager) InspectInstall(ctx context.Context, req InspectInstallRequest) (*InstallInspection, error) {
	platformKey, err := CurrentPlatformKey()
	if err != nil {
		return nil, err
	}
	fetched, rp, err := m.resolveRegistryPlugin(ctx, req.RegistryID, req.PluginID)
	if err != nil {
		return nil, err
	}
	return m.buildInspection(ctx, fetched.source.ID, fetched.trustLevel, fetched.publisher, fetched.fetchedViaProxy, rp, platformKey), nil
}

// InspectArchive 预检本地上传的 .tar.gz / .zip 插件包（安全解压至临时目录并做全部校验，信任等级固定为 community）。
func (m *Manager) InspectArchive(ctx context.Context, archivePath, origFilename string) (*InstallInspection, error) {
	platformKey, err := CurrentPlatformKey()
	if err != nil {
		return nil, err
	}
	stageDir, err := os.MkdirTemp("", "mp-plugin-inspect-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(stageDir)

	if err := SafeExtractArchive(archivePath, origFilename, stageDir, MaxArchiveExtractBytes, MaxArchiveExtractFiles); err != nil {
		return nil, err
	}
	manifest, err := pluginsdk.LoadManifestFile(filepath.Join(stageDir, "manifest.yaml"))
	if err != nil {
		return nil, err
	}
	binPath := filepath.Join(stageDir, filepath.FromSlash(manifest.Binary))
	if err := VerifyBinaryArchHeader(binPath, runtime.GOOS, runtime.GOARCH); err != nil {
		return nil, err
	}
	sha, _ := ComputeFileSHA256(archivePath)
	var size int64
	if st, sErr := os.Stat(archivePath); sErr == nil {
		size = st.Size()
	}

	rp := pluginsdk.RegistryPlugin{
		ID:             manifest.ID,
		Name:           manifest.Name,
		Version:        manifest.Version,
		APIVersion:     manifest.APIVersion,
		Runtime:        manifest.Runtime,
		Description:    manifest.Description,
		Author:         manifest.Author,
		MinCoreVersion: manifest.MinCoreVersion,
		MaxCoreVersion: manifest.MaxCoreVersion,
		Permissions:    manifest.Permissions,
		Requires:       manifest.Requires,
		Artifacts: map[string]pluginsdk.RegistryArtifact{
			platformKey: {SHA256: sha, Size: size},
		},
	}
	return m.buildInspection(ctx, "local-upload", pluginsdk.TrustLevelCommunity, manifest.Author, false, rp, platformKey), nil
}

func (m *Manager) buildInspection(
	ctx context.Context,
	registryID, trustLevel, publisher string,
	viaProxy bool,
	rp pluginsdk.RegistryPlugin,
	platformKey string,
) *InstallInspection {
	compat, compatReason := checkRegistryPluginCompat(rp, m.cfg.CoreVersion)
	art, platOK := rp.Artifacts[platformKey]
	if !platOK && compat {
		compat = false
		compatReason = fmt.Sprintf("该插件未提供当前平台 (%s) 的构建产物", platformKey)
	}

	existing := m.findPlugin(rp.ID)
	isUpgrade := existing != nil
	installedVer := ""
	if existing != nil {
		installedVer = existing.getManifest().Version
	}

	added, removed, currentGranted := m.ComputePermissionDiff(ctx, rp.ID, rp.Permissions)
	_, missingBins := probeRequiredBinaries("", rp.Requires.Binaries)

	rt := rp.Runtime
	if rt == "" {
		rt = pluginsdk.RuntimeBinary
	}

	return &InstallInspection{
		PluginID:           rp.ID,
		Name:               rp.Name,
		Version:            rp.Version,
		APIVersion:         rp.APIVersion,
		Runtime:            rt,
		Description:        rp.Description,
		Author:             rp.Author,
		TrustLevel:         trustLevel,
		Publisher:          publisher,
		RegistryID:         registryID,
		FetchedViaProxy:    viaProxy,
		Compatible:         compat,
		CompatReason:       compatReason,
		IsUpgrade:          isUpgrade,
		InstalledVersion:   installedVer,
		Permissions:        append([]string(nil), rp.Permissions...),
		PermissionRisks:    pluginsdk.DescribePermissions(rp.Permissions),
		AddedPermissions:   added,
		AddedRisks:         pluginsdk.DescribePermissions(added),
		RemovedPermissions: removed,
		CurrentGranted:     currentGranted,
		RequiresBinaries:   append([]string(nil), rp.Requires.Binaries...),
		MissingBinaries:    missingBins,
		Platform:           platformKey,
		PlatformSupported:  platOK,
		ArtifactSHA256:     art.SHA256,
		ArtifactSize:       art.Size,
	}
}

func (m *Manager) resolveRegistryPlugin(ctx context.Context, registryID, pluginID string) (*fetchedRegistry, pluginsdk.RegistryPlugin, error) {
	regID := strings.TrimSpace(registryID)
	if regID == "" {
		regID = officialRegistryID
	}
	pid := strings.TrimSpace(pluginID)
	if pid == "" {
		return nil, pluginsdk.RegistryPlugin{}, errors.New("plugin_id 不能为空")
	}
	sources, proxyPrefix, verifiedMap, officialFetched, officialErr := m.loadAllRegistriesWithVerifiedMap(ctx)
	var targetSrc *RegistrySource
	for i := range sources {
		if sources[i].ID == regID {
			targetSrc = &sources[i]
			break
		}
	}
	if targetSrc == nil {
		return nil, pluginsdk.RegistryPlugin{}, fmt.Errorf("未找到插件源: %s", regID)
	}
	var fetched *fetchedRegistry
	var err error
	if targetSrc.ID == officialRegistryID {
		fetched, err = officialFetched, officialErr
	} else {
		fetched, err = m.fetchVerifiedRegistry(ctx, *targetSrc, proxyPrefix, verifiedMap)
	}
	if err != nil {
		return nil, pluginsdk.RegistryPlugin{}, err
	}
	for _, rp := range fetched.index.Plugins {
		if rp.ID == pid {
			return fetched, rp, nil
		}
	}
	return nil, pluginsdk.RegistryPlugin{}, fmt.Errorf("插件源 %s 中未找到插件 %s", regID, pid)
}

// Install 从去中心化源下载、校验并原子安装或升级插件：
// 权限确认完整覆盖 -> 按 GOOS/GOARCH 下载 -> sha256 校验 -> 安全解压 -> manifest 一致性复核 ->
// ELF/Mach-O 架构头校验 -> 停旧版并备份最近 2 版 -> 原子替换 -> 握手启动（失败自动回滚）-> 写入授权快照。
func (m *Manager) Install(ctx context.Context, req InstallRequest) (*PluginDetail, error) {
	platformKey, err := CurrentPlatformKey()
	if err != nil {
		return nil, err
	}
	fetched, rp, err := m.resolveRegistryPlugin(ctx, req.RegistryID, req.PluginID)
	if err != nil {
		return nil, err
	}
	compat, reason := checkRegistryPluginCompat(rp, m.cfg.CoreVersion)
	if !compat {
		return nil, fmt.Errorf("插件不兼容: %s", reason)
	}
	art, ok := rp.Artifacts[platformKey]
	if !ok || strings.TrimSpace(art.URL) == "" {
		return nil, fmt.Errorf("插件 %s 未提供当前平台 %s 的安装包", rp.ID, platformKey)
	}
	if err := ensurePermissionsCovered(rp.Permissions, req.ConfirmedPermissions); err != nil {
		return nil, err
	}

	// 下载安装包（安装包允许走 PluginDownloadProxy，下载后严格按索引中的 sha256 验真）
	proxyPrefix := m.GetDownloadProxy(ctx)
	dlURL := art.URL
	if proxyPrefix != "" {
		dlURL = applyDownloadProxy(proxyPrefix, art.URL)
	}
	tmpArchive, err := m.downloadArtifactToTemp(ctx, dlURL, art.URL)
	if err != nil {
		return nil, fmt.Errorf("下载插件包失败: %w", err)
	}
	defer os.Remove(tmpArchive)

	if err := VerifyFileSHA256(tmpArchive, art.SHA256); err != nil {
		return nil, err
	}

	meta := InstalledPluginMeta{
		PluginID:        rp.ID,
		TrustLevel:      fetched.trustLevel,
		RegistryID:      fetched.source.ID,
		RegistryURL:     fetched.source.URL,
		Publisher:       fetched.publisher,
		FetchedViaProxy: fetched.fetchedViaProxy,
		InstalledAt:     time.Now().UTC().Format(time.RFC3339),
		InstalledBy:     nonEmptyStr(req.Actor, m.cfg.Superuser),
	}
	return m.installExtractedArchive(ctx, tmpArchive, art.URL, rp.ID, rp.Version, req.ConfirmedPermissions, meta)
}

// InstallFromArchive 从本地上传的 .tar.gz / .zip 归档安装插件（信任等级固定为 community）。
func (m *Manager) InstallFromArchive(ctx context.Context, archivePath, origFilename string, confirmedPerms []string, actor string) (*PluginDetail, error) {
	if _, err := CurrentPlatformKey(); err != nil {
		return nil, err
	}
	meta := InstalledPluginMeta{
		TrustLevel:  pluginsdk.TrustLevelCommunity,
		RegistryID:  "local-upload",
		InstalledAt: time.Now().UTC().Format(time.RFC3339),
		InstalledBy: nonEmptyStr(actor, m.cfg.Superuser),
	}
	return m.installExtractedArchive(ctx, archivePath, origFilename, "", "", confirmedPerms, meta)
}

func (m *Manager) downloadArtifactToTemp(ctx context.Context, primaryURL, fallbackURL string) (string, error) {
	tryDownload := func(u string) (string, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return "", err
		}
		req.Header.Set("User-Agent", "MoviePilot-Neo-Go/"+m.cfg.CoreVersion)
		resp, err := m.httpClient().Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return "", fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		tmpF, err := os.CreateTemp("", "mp-plugin-dl-*")
		if err != nil {
			return "", err
		}
		tmpPath := tmpF.Name()
		n, err := io.Copy(tmpF, io.LimitReader(resp.Body, MaxArchiveExtractBytes+1))
		closeErr := tmpF.Close()
		if err != nil || closeErr != nil {
			_ = os.Remove(tmpPath)
			if err != nil {
				return "", err
			}
			return "", closeErr
		}
		if n > MaxArchiveExtractBytes {
			_ = os.Remove(tmpPath)
			return "", fmt.Errorf("安装包大小超过上限 (%d MB)", MaxArchiveExtractBytes/(1024*1024))
		}
		return tmpPath, nil
	}

	p, err := tryDownload(primaryURL)
	if err == nil {
		return p, nil
	}
	if fallbackURL != "" && fallbackURL != primaryURL {
		if p2, err2 := tryDownload(fallbackURL); err2 == nil {
			return p2, nil
		}
	}
	return "", err
}

func (m *Manager) installExtractedArchive(
	ctx context.Context,
	archivePath, origName string,
	expectedID, expectedVersion string,
	confirmedPerms []string,
	meta InstalledPluginMeta,
) (*PluginDetail, error) {
	if strings.TrimSpace(m.cfg.PluginsDir) == "" {
		return nil, errors.New("未配置 PluginsDir，无法安装插件")
	}
	if err := os.MkdirAll(m.cfg.PluginsDir, 0o755); err != nil {
		return nil, err
	}

	// 1. 先在 PluginsDir 同分区创建 staging 目录，保证后续 os.Rename 原子替换
	stageDir, err := os.MkdirTemp(m.cfg.PluginsDir, ".staging-*")
	if err != nil {
		return nil, fmt.Errorf("创建插件安装临时目录失败: %w", err)
	}
	cleanupStage := true
	defer func() {
		if cleanupStage {
			_ = os.RemoveAll(stageDir)
		}
	}()

	if err := SafeExtractArchive(archivePath, origName, stageDir, MaxArchiveExtractBytes, MaxArchiveExtractFiles); err != nil {
		return nil, err
	}

	manifest, err := pluginsdk.LoadManifestFile(filepath.Join(stageDir, "manifest.yaml"))
	if err != nil {
		return nil, fmt.Errorf("安装包内 manifest.yaml 校验失败: %w", err)
	}
	if expectedID != "" && manifest.ID != expectedID {
		return nil, fmt.Errorf("安全拦截：包内 manifest.id (%s) 与源索引 (%s) 不一致", manifest.ID, expectedID)
	}
	if expectedVersion != "" && manifest.Version != expectedVersion {
		return nil, fmt.Errorf("安全拦截：包内 manifest.version (%s) 与源索引 (%s) 不一致", manifest.Version, expectedVersion)
	}
	if ok, reason := pluginsdk.IsCoreVersionCompatible(m.cfg.CoreVersion, manifest.MinCoreVersion, manifest.MaxCoreVersion); !ok {
		return nil, fmt.Errorf("插件核心版本不兼容: %s", reason)
	}
	// 用户确认的权限集合必须完整覆盖包内真实 manifest.yaml 声明的全部权限
	if err := ensurePermissionsCovered(manifest.Permissions, confirmedPerms); err != nil {
		return nil, err
	}

	binPath := filepath.Join(stageDir, filepath.FromSlash(manifest.Binary))
	if err := VerifyBinaryArchHeader(binPath, runtime.GOOS, runtime.GOARCH); err != nil {
		return nil, err
	}
	if err := os.Chmod(binPath, 0o755); err != nil {
		return nil, fmt.Errorf("设置插件二进制可执行权限失败: %w", err)
	}

	meta.PluginID = manifest.ID
	if meta.Publisher == "" {
		meta.Publisher = manifest.Author
	}

	// 2. 每插件互斥锁：防止两个管理员标签页并发安装/升级同一插件
	lock := m.pluginInstallLock(manifest.ID)
	lock.Lock()
	defer lock.Unlock()

	targetDir := filepath.Join(m.cfg.PluginsDir, manifest.ID)
	var oldDir string
	var oldVersion string
	var oldBackupPath string
	var oldGrantRec *PluginGrantRecord
	var oldMetaRec *InstalledPluginMeta
	hadExisting := false

	if existing := m.findPlugin(manifest.ID); existing != nil {
		hadExisting = true
		existing.mu.RLock()
		oldDir = existing.dir
		oldVersion = existing.manifest.Version
		existing.mu.RUnlock()
		oldGrantRec, _, _ = m.loadGrantRecord(ctx, manifest.ID)
		oldMetaRec, _, _ = m.loadPluginMeta(ctx, manifest.ID)
		_ = m.StopPlugin(ctx, manifest.ID)
	} else if st, sErr := os.Stat(targetDir); sErr == nil && st.IsDir() {
		hadExisting = true
		oldDir = targetDir
		if oldM, mErr := pluginsdk.LoadManifestFile(filepath.Join(targetDir, "manifest.yaml")); mErr == nil {
			oldVersion = oldM.Version
		}
	}

	// 3. 若存在旧版，移入 <CONFIG_DIR>/plugin_backups/<id>/<oldVer>/（保留最近 2 版）
	if hadExisting && oldDir != "" {
		if oldVersion == "" {
			oldVersion = "prev-" + time.Now().Format("20060102150405")
		}
		backupDir, bErr := m.backupPluginDir(manifest.ID, oldVersion, oldDir)
		if bErr != nil {
			return nil, fmt.Errorf("备份旧版插件失败: %w", bErr)
		}
		oldBackupPath = backupDir
	}

	// 若旧目录与标准目标目录不同名且 targetDir 仍存在，清理残留
	if targetDir != oldDir {
		_ = os.RemoveAll(targetDir)
	}

	// 4. 原子替换目标目录
	if err := os.Rename(stageDir, targetDir); err != nil {
		// 恢复旧版
		if oldBackupPath != "" {
			_ = copyOrMoveDir(oldBackupPath, targetDir)
		}
		return nil, fmt.Errorf("原子替换插件目录失败: %w", err)
	}
	cleanupStage = false

	// 写入新授权快照与信任元数据
	newGrant := &PluginGrantRecord{
		PluginID:  manifest.ID,
		Version:   manifest.Version,
		Granted:   append([]string(nil), manifest.Permissions...),
		GrantedAt: time.Now().UTC().Format(time.RFC3339),
		GrantedBy: meta.InstalledBy,
	}
	if err := m.saveGrantRecord(ctx, newGrant); err != nil {
		return nil, err
	}
	if err := m.savePluginMeta(ctx, &meta); err != nil {
		return nil, err
	}

	// 注册/更新内存对象并执行真实拉起握手验证
	m.registerOrUpdateManagedPlugin(targetDir, *manifest, newGrant, meta)

	startErr := m.StartPlugin(ctx, manifest.ID)
	if startErr != nil && !errors.Is(startErr, ErrMissingDependencies) {
		// 握手或初始化失败 -> 自动回滚！
		m.logHost("ERROR", "plugin:"+manifest.ID, "新版插件握手启动失败，触发自动回滚", map[string]any{
			"version": manifest.Version,
			"error":   startErr.Error(),
		})
		_ = m.StopPlugin(ctx, manifest.ID)
		_ = os.RemoveAll(targetDir)

		if hadExisting && oldBackupPath != "" {
			if restoreErr := copyOrMoveDir(oldBackupPath, targetDir); restoreErr == nil {
				if oldGrantRec != nil {
					_ = m.saveGrantRecord(ctx, oldGrantRec)
				}
				if oldMetaRec != nil {
					_ = m.savePluginMeta(ctx, oldMetaRec)
				}
				if restoredM, mErr := pluginsdk.LoadManifestFile(filepath.Join(targetDir, "manifest.yaml")); mErr == nil {
					var restoreMeta InstalledPluginMeta
					if oldMetaRec != nil {
						restoreMeta = *oldMetaRec
					}
					m.registerOrUpdateManagedPlugin(targetDir, *restoredM, oldGrantRec, restoreMeta)
					_ = m.StartPlugin(ctx, manifest.ID)
				}
			}
		} else {
			m.removePluginFromMemory(manifest.ID)
			_ = m.deleteGrantRecord(ctx, manifest.ID)
			_ = m.deletePluginMeta(ctx, manifest.ID)
		}
		return nil, fmt.Errorf("插件 %s v%s 启动握手失败，已自动回滚: %w", manifest.ID, manifest.Version, startErr)
	}

	m.pruneBackups(manifest.ID, maxBackupVersions)
	m.notifyLifecycle(manifest.ID, "installed")

	detail := m.GetPluginDetail(manifest.ID)
	if detail == nil {
		return nil, fmt.Errorf("插件 %s 安装后状态异常", manifest.ID)
	}
	return detail, nil
}

// Rollback 将指定插件回滚到 <CONFIG_DIR>/plugin_backups/<id>/ 中的指定版本或最近上一版本。
func (m *Manager) Rollback(ctx context.Context, pluginID, targetVersion string) (*PluginDetail, error) {
	mp := m.findPlugin(pluginID)
	canonicalID := strings.TrimSpace(pluginID)
	if mp != nil {
		canonicalID = mp.getManifest().ID
	}
	if canonicalID == "" {
		return nil, errors.New("plugin_id 不能为空")
	}

	lock := m.pluginInstallLock(canonicalID)
	lock.Lock()
	defer lock.Unlock()

	backups, err := m.ListBackups(canonicalID)
	if err != nil || len(backups) == 0 {
		return nil, fmt.Errorf("插件 %s 没有可回滚的历史备份版本", canonicalID)
	}
	chosen := backups[0].Version
	if tv := strings.TrimSpace(targetVersion); tv != "" {
		found := false
		for _, b := range backups {
			if b.Version == tv {
				chosen = b.Version
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("未找到插件 %s 的备份版本 %s", canonicalID, tv)
		}
	}

	backupPath := filepath.Join(m.backupsDir(canonicalID), chosen)
	backupManifest, err := pluginsdk.LoadManifestFile(filepath.Join(backupPath, "manifest.yaml"))
	if err != nil {
		return nil, fmt.Errorf("备份版本 %s 的 manifest 损坏: %w", chosen, err)
	}

	_ = m.StopPlugin(ctx, canonicalID)

	targetDir := filepath.Join(m.cfg.PluginsDir, canonicalID)
	if mp != nil {
		mp.mu.RLock()
		if mp.dir != "" {
			targetDir = mp.dir
		}
		mp.mu.RUnlock()
	}

	// 将当前版本移出至临时回退点以保证失败可恢复
	tmpCurrent, err := os.MkdirTemp(m.cfg.PluginsDir, ".rollback-prev-*")
	if err != nil {
		return nil, err
	}
	_ = os.RemoveAll(tmpCurrent)
	hadCurrent := false
	if _, sErr := os.Stat(targetDir); sErr == nil {
		if err := os.Rename(targetDir, tmpCurrent); err != nil {
			return nil, fmt.Errorf("切换当前版本目录失败: %w", err)
		}
		hadCurrent = true
	}

	if err := copyOrMoveDir(backupPath, targetDir); err != nil {
		if hadCurrent {
			_ = os.Rename(tmpCurrent, targetDir)
		}
		return nil, fmt.Errorf("恢复备份目录失败: %w", err)
	}
	if hadCurrent {
		_ = os.RemoveAll(tmpCurrent)
	}

	grantRec, _, _ := m.loadGrantRecord(ctx, canonicalID)
	metaRec, _, _ := m.loadPluginMeta(ctx, canonicalID)
	var meta InstalledPluginMeta
	if metaRec != nil {
		meta = *metaRec
	} else {
		meta = InstalledPluginMeta{PluginID: canonicalID, TrustLevel: pluginsdk.TrustLevelCommunity}
	}
	m.registerOrUpdateManagedPlugin(targetDir, *backupManifest, grantRec, meta)
	if err := m.StartPlugin(ctx, canonicalID); err != nil && !errors.Is(err, ErrMissingDependencies) {
		return nil, fmt.Errorf("回滚版本 %s 启动失败: %w", chosen, err)
	}

	m.logHost("INFO", "plugin:"+canonicalID, "已回滚插件到历史版本", map[string]any{"version": chosen})
	m.notifyLifecycle(canonicalID, "rolled_back")
	return m.GetPluginDetail(canonicalID), nil
}

// FindWorkflowRefs 查询引用指定插件的工作流节点列表（卸载前预警使用）。
func (m *Manager) FindWorkflowRefs(ctx context.Context, pluginID string) ([]WorkflowReference, error) {
	if m.caps.WorkflowRefs == nil {
		return nil, nil
	}
	canonicalID := strings.TrimSpace(pluginID)
	if mp := m.findPlugin(pluginID); mp != nil {
		canonicalID = mp.getManifest().ID
	}
	return m.caps.WorkflowRefs.FindPluginWorkflowRefs(ctx, canonicalID)
}

// Uninstall 卸载指定插件：先检查工作流引用、停止进程、删除插件目录与授权元数据；
// purgeData 默认 false 保留插件 KV/Config/私有目录数据，仅显式传 true 时彻底清除。
func (m *Manager) Uninstall(ctx context.Context, pluginID string, purgeData bool) (*UninstallResult, error) {
	mp := m.findPlugin(pluginID)
	if mp == nil {
		return nil, fmt.Errorf("未找到插件: %s", pluginID)
	}
	manifest := mp.getManifest()
	canonicalID := manifest.ID

	lock := m.pluginInstallLock(canonicalID)
	lock.Lock()
	defer lock.Unlock()

	refs, _ := m.FindWorkflowRefs(ctx, canonicalID)
	_ = m.StopPlugin(ctx, canonicalID)

	mp.mu.RLock()
	pluginDir := mp.dir
	mp.mu.RUnlock()

	m.removePluginFromMemory(canonicalID)
	if pluginDir != "" {
		_ = os.RemoveAll(pluginDir)
	}
	_ = m.deleteGrantRecord(ctx, canonicalID)
	_ = m.deletePluginMeta(ctx, canonicalID)

	if purgeData {
		ns := manifest.StorageNamespace
		_ = m.deleteAllKV(ctx, ns)
		_ = m.deleteConfig(ctx, ns)
		_ = os.RemoveAll(filepath.Join(m.configDir(), "plugin_data", canonicalID))
		_ = os.RemoveAll(filepath.Join(m.configDir(), "plugin_tmp", canonicalID))
		_ = os.RemoveAll(m.backupsDir(canonicalID))
	}

	m.logHost("INFO", "plugin:"+canonicalID, "插件已卸载", map[string]any{
		"purge_data":     purgeData,
		"workflow_refs":  len(refs),
	})
	m.notifyLifecycle(canonicalID, "uninstalled")
	return &UninstallResult{
		PluginID:            canonicalID,
		PurgedData:          purgeData,
		ReferencedWorkflows: refs,
	}, nil
}

// ListBackups 列出某个插件可回滚的备份版本列表（按时间倒序，最多 2 版）。
func (m *Manager) ListBackups(pluginID string) ([]PluginBackupInfo, error) {
	dir := m.backupsDir(pluginID)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	type item struct {
		info    PluginBackupInfo
		modTime time.Time
	}
	var list []item
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		list = append(list, item{
			info: PluginBackupInfo{
				Version:   e.Name(),
				CreatedAt: fi.ModTime().UTC().Format(time.RFC3339),
			},
			modTime: fi.ModTime(),
		})
	}
	sort.Slice(list, func(i, j int) bool {
		return list[i].modTime.After(list[j].modTime)
	})
	out := make([]PluginBackupInfo, 0, len(list))
	for _, it := range list {
		out = append(out, it.info)
	}
	return out, nil
}

func (m *Manager) backupsDir(pluginID string) string {
	return filepath.Join(m.configDir(), "plugin_backups", pluginID)
}

func (m *Manager) backupPluginDir(pluginID, version, srcDir string) (string, error) {
	base := m.backupsDir(pluginID)
	if err := os.MkdirAll(base, 0o755); err != nil {
		return "", err
	}
	safeVer := strings.ReplaceAll(strings.TrimSpace(version), "/", "_")
	if safeVer == "" || safeVer == "." || safeVer == ".." {
		safeVer = "backup-" + time.Now().Format("20060102150405")
	}
	dst := filepath.Join(base, safeVer)
	_ = os.RemoveAll(dst)
	if err := os.Rename(srcDir, dst); err != nil {
		// 跨设备时回退拷贝+删除
		if cErr := copyDirRecursive(srcDir, dst); cErr != nil {
			return "", cErr
		}
		_ = os.RemoveAll(srcDir)
	}
	now := time.Now()
	_ = os.Chtimes(dst, now, now)
	return dst, nil
}

func (m *Manager) pruneBackups(pluginID string, keep int) {
	backups, err := m.ListBackups(pluginID)
	if err != nil || len(backups) <= keep {
		return
	}
	base := m.backupsDir(pluginID)
	for _, b := range backups[keep:] {
		_ = os.RemoveAll(filepath.Join(base, b.Version))
	}
}

func copyOrMoveDir(src, dst string) error {
	_ = os.RemoveAll(dst)
	if err := copyDirRecursive(src, dst); err != nil {
		return err
	}
	return nil
}

func copyDirRecursive(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(target, info.Mode()&0o755|0o700)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		inF, err := os.Open(p)
		if err != nil {
			return err
		}
		defer inF.Close()
		outF, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode()&0o755)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(outF, inF)
		closeErr := outF.Close()
		if copyErr != nil {
			return copyErr
		}
		return closeErr
	})
}

func ensurePermissionsCovered(required, confirmed []string) error {
	if len(required) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(confirmed))
	for _, p := range confirmed {
		set[strings.TrimSpace(p)] = struct{}{}
	}
	var missing []string
	for _, req := range required {
		if _, ok := set[req]; !ok {
			missing = append(missing, req)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("用户未完整确认插件声明的全部权限，缺少: %s", strings.Join(missing, ", "))
	}
	return nil
}

func nonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
