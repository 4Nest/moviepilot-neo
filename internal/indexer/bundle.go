// Package indexer 实现 MoviePilot-Neo-Go 全量站点索引器、脱离闭源 .so 的站点认证体系、
// 通用 CSS+模板爬虫、14 专站 API 适配器、RSS/Atom 流式解析、24 套站点用户数据解析器、
// CookieCloud AES-CBC 同步、SiteHealthSentinel 熔断、外置 FlareSolverr 网关及 SSE 聚合搜索。
package indexer

import (
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

//go:embed assets/sites.bundle.enc
var embeddedSitesBundleEnc []byte

const (
	encMagic     = "MPNS"
	encVersion   = 1
	encDomainTag = "moviepilot-neo-go:sites-bundle:v1"
)

// AuthParamSpec 描述可认证站点的单个表单参数定义（完全兼容 GET /api/v1/site/auth）。
type AuthParamSpec struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Placeholder string `json:"placeholder,omitempty"`
	Convert     string `json:"convert,omitempty"`
	Tooltip     string `json:"tooltip,omitempty"`
}

// AuthSiteSpec 描述可认证站点的公开定义与纯 Go 校验协议规则。
type AuthSiteSpec struct {
	Name         string                   `json:"name"`
	Icon         string                   `json:"icon,omitempty"`
	Domain       string                   `json:"domain,omitempty"`
	BaseURL      string                   `json:"base_url,omitempty"`
	FallbackURLs []string                 `json:"fallback_urls,omitempty"`
	Protocol     string                   `json:"protocol,omitempty"`
	Endpoint     string                   `json:"endpoint,omitempty"`
	Params       map[string]AuthParamSpec `json:"params"`
}

// SiteDefinition 描述单个站点的完整声明式索引定义。
type SiteDefinition struct {
	ID           string                 `json:"id"`
	Name         string                 `json:"name"`
	Domain       string                 `json:"domain"`
	URL          string                 `json:"url"`
	Public       bool                   `json:"public"`
	Parser       string                 `json:"parser,omitempty"`
	Schema       string                 `json:"schema,omitempty"`
	Language     string                 `json:"language,omitempty"`
	Encoding     string                 `json:"encoding,omitempty"`
	Template     string                 `json:"template,omitempty"`
	APIURL       string                 `json:"api_url,omitempty"`
	RSSSearchURL string                 `json:"rss_search_url,omitempty"`
	AliasOf      string                 `json:"alias_of,omitempty"`
	ResultNum    int                    `json:"result_num,omitempty"`
	Search       *SearchConfig          `json:"search,omitempty"`
	Batch        *BatchConfig           `json:"batch,omitempty"`
	Browse       *BrowseConfig          `json:"browse,omitempty"`
	Category     *CategoryConfig        `json:"category,omitempty"`
	Torrents     *TorrentsConfig        `json:"torrents,omitempty"`
	Subtitles    any                    `json:"subtitles,omitempty"`
	Extra        map[string]any         `json:"extra,omitempty"`
}

// SearchPath 描述站点搜索路径与请求方法。
type SearchPath struct {
	Path   string `json:"path"`
	Method string `json:"method,omitempty"`
	Type   string `json:"type,omitempty"`
}

// BatchConfig 描述批量搜索关键字分隔符与空格替换策略。
type BatchConfig struct {
	Delimiter    string `json:"delimiter,omitempty"`
	SpaceReplace string `json:"space_replace,omitempty"`
}

// SearchConfig 描述声明式站点搜索 URL 与查询参数模板。
type SearchConfig struct {
	Paths       []SearchPath   `json:"paths,omitempty"`
	Params      map[string]any `json:"params,omitempty"`
	Batch       *BatchConfig   `json:"batch,omitempty"`
	IMDBFormat  string         `json:"imdbid_format,omitempty"`
}

// BrowseConfig 描述无关键字浏览模式配置。
type BrowseConfig struct {
	Path   string                  `json:"path,omitempty"`
	Start  int                     `json:"start,omitempty"`
	List   *ListSelectorConfig     `json:"list,omitempty"`
	Fields map[string]FieldConfig  `json:"fields,omitempty"`
}

// CategoryEntry 描述站点单个分类 ID 映射。
type CategoryEntry struct {
	ID   any    `json:"id"`
	Cat  string `json:"cat,omitempty"`
	Desc string `json:"desc,omitempty"`
}

// CategoryConfig 描述电影/剧集分类配置。
type CategoryConfig struct {
	Field     string          `json:"field,omitempty"`
	Delimiter string          `json:"delimiter,omitempty"`
	Movie     []CategoryEntry `json:"movie,omitempty"`
	TV        []CategoryEntry `json:"tv,omitempty"`
}

// ListSelectorConfig 描述种子列表行 CSS 选择器。
type ListSelectorConfig struct {
	Selector string `json:"selector,omitempty"`
}

// FieldFilterConfig 描述提取后的文本过滤器管道步骤。
type FieldFilterConfig struct {
	Name string `json:"name"`
	Args any    `json:"args,omitempty"`
}

// FieldConfig 描述单个种子字段的 CSS 选择器、属性、模板或促销 case 映射。
type FieldConfig struct {
	Selector  string              `json:"selector,omitempty"`
	Selectors string              `json:"selectors,omitempty"`
	Attribute string              `json:"attribute,omitempty"`
	Text      string              `json:"text,omitempty"`
	Optional  bool                `json:"optional,omitempty"`
	Default   any                 `json:"default,omitempty"`
	Remove    string              `json:"remove,omitempty"`
	Filters   []FieldFilterConfig `json:"filters,omitempty"`
	Case      map[string]any      `json:"case,omitempty"`
}

// TorrentsConfig 描述列表选择器与字段映射。
type TorrentsConfig struct {
	List   ListSelectorConfig     `json:"list"`
	Fields map[string]FieldConfig `json:"fields"`
}

// SiteTemplate 描述通用站点解析模板（NexusPhp / Unit3d / Gazelle / PublicRSS）。
type SiteTemplate struct {
	Encoding string          `json:"encoding,omitempty"`
	Language string          `json:"language,omitempty"`
	RSSMode  bool            `json:"rss_mode,omitempty"`
	Search   *SearchConfig   `json:"search,omitempty"`
	Category *CategoryConfig `json:"category,omitempty"`
	Torrents *TorrentsConfig `json:"torrents,omitempty"`
}

// SitesBundle 表示内嵌脱敏站点资产的顶层结构。
type SitesBundle struct {
	SchemaVersion          int                        `json:"schema_version"`
	BundleVersion          string                     `json:"bundle_version"`
	UpstreamAuthVersion    string                     `json:"upstream_auth_version"`
	UpstreamIndexerVersion string                     `json:"upstream_indexer_version"`
	GeneratedAt            string                     `json:"generated_at"`
	Templates              map[string]SiteTemplate    `json:"templates"`
	AuthSites              map[string]AuthSiteSpec    `json:"auth_sites"`
	Sites                  map[string]*SiteDefinition `json:"sites"`
	RSSLinkConf            map[string]map[string]any  `json:"rss_link_conf,omitempty"`
	APIKeyRSSTemplates     map[string]string          `json:"apikey_rss_templates,omitempty"`
	SpecialSiteTests       map[string]string          `json:"special_site_tests,omitempty"`
}

// HotOverlayConfig 对应 <CONFIG_DIR>/sites/neo.sites.json 热更文件格式。
type HotOverlayConfig struct {
	Version            string                     `json:"version"`
	Supplements        map[string]*SiteDefinition `json:"supplements,omitempty"`
	Overrides          map[string]*SiteDefinition `json:"overrides,omitempty"`
	RSSLinkConf        map[string]map[string]any  `json:"rss_link_conf,omitempty"`
	APIKeyRSSTemplates map[string]string          `json:"apikey_rss_templates,omitempty"`
	SpecialSiteTests   map[string]string          `json:"special_site_tests,omitempty"`
}

// HotManifest 对应 <CONFIG_DIR>/sites/manifest.json 校验清单。
type HotManifest struct {
	Version string            `json:"version"`
	Files   map[string]string `json:"files"`
}

// RuntimeSiteConfig 表示数据库中已激活站点的运行期配置（绝不写回共享模板）。
type RuntimeSiteConfig struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	Domain        string `json:"domain"`
	URL           string `json:"url"`
	Pri           int    `json:"pri"`
	RSS           string `json:"rss,omitempty"`
	Cookie        string `json:"-"` // 禁止日志/JSON 序列化泄漏
	UA            string `json:"ua,omitempty"`
	APIKey        string `json:"-"` // 禁止日志/JSON 序列化泄漏
	Token         string `json:"-"` // 禁止日志/JSON 序列化泄漏
	Passkey       string `json:"-"` // 禁止日志/JSON 序列化泄漏
	Proxy         bool   `json:"proxy"`
	ProxyURL      string `json:"-"`
	Filter        string `json:"filter,omitempty"`
	Render        bool   `json:"render"`
	Public        bool   `json:"public"`
	LimitInterval int    `json:"limit_interval,omitempty"`
	LimitCount    int    `json:"limit_count,omitempty"`
	LimitSeconds  int    `json:"limit_seconds,omitempty"`
	Timeout       int    `json:"timeout,omitempty"`
	IsActive      bool   `json:"is_active"`
	Downloader    string `json:"downloader,omitempty"`
}

// ResolvedSite 将站点声明式模板（深拷贝）与数据库运行期配置安全合并。
type ResolvedSite struct {
	Def     SiteDefinition
	Runtime RuntimeSiteConfig
}

// BundleRegistry 管理内嵌站点包与 <CONFIG_DIR>/sites/neo.sites.json 校验热更新。
type BundleRegistry struct {
	mu           sync.RWMutex
	base         *SitesBundle
	configDir    string
	hotMtime     int64
	manifestTime int64
	hot          *HotOverlayConfig
}

// DecodeEmbeddedBundle 解包并验证内置加密/混淆站点资产（MPNS 格式 + SHA-256 完整性校验）。
func DecodeEmbeddedBundle(raw []byte) (*SitesBundle, error) {
	// 最小头部: MAGIC(4) + VERSION(2) + FLAGS(2) + PLAIN_LEN(4) + SHA256(32) = 44 字节
	if len(raw) < 44 {
		return nil, errors.New("sites bundle 数据长度非法")
	}
	if string(raw[:4]) != encMagic {
		return nil, errors.New("sites bundle 魔数不匹配")
	}
	ver := binary.BigEndian.Uint16(raw[4:6])
	if ver != encVersion {
		return nil, fmt.Errorf("不支持的 sites bundle 版本: %d", ver)
	}
	plainLen := binary.BigEndian.Uint32(raw[8:12])
	expectedHash := raw[12:44]
	obfuscated := raw[44:]

	salt := expectedHash[:16]
	compressed := xorKeystream(obfuscated, salt)

	zr, err := zlib.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, fmt.Errorf("解压 sites bundle 失败: %w", err)
	}
	defer zr.Close()

	plainBytes, err := io.ReadAll(io.LimitReader(zr, int64(plainLen)+1024))
	if err != nil {
		return nil, fmt.Errorf("读取 sites bundle 内容失败: %w", err)
	}
	if uint32(len(plainBytes)) != plainLen {
		return nil, fmt.Errorf("sites bundle 长度校验失败: got=%d want=%d", len(plainBytes), plainLen)
	}
	actualHash := sha256.Sum256(plainBytes)
	if !bytes.Equal(actualHash[:], expectedHash) {
		return nil, errors.New("sites bundle SHA-256 完整性校验失败")
	}

	var bundle SitesBundle
	if err := json.Unmarshal(plainBytes, &bundle); err != nil {
		return nil, fmt.Errorf("解析 sites bundle JSON 失败: %w", err)
	}
	return &bundle, nil
}

func xorKeystream(data, salt []byte) []byte {
	out := make([]byte, len(data))
	var counter uint32
	pos := 0
	tagBytes := []byte(encDomainTag)
	buf := make([]byte, len(tagBytes)+len(salt)+4)
	copy(buf, tagBytes)
	copy(buf[len(tagBytes):], salt)

	for pos < len(data) {
		binary.BigEndian.PutUint32(buf[len(tagBytes)+len(salt):], counter)
		block := sha256.Sum256(buf)
		n := len(block)
		if rem := len(data) - pos; rem < n {
			n = rem
		}
		for i := 0; i < n; i++ {
			out[pos+i] = data[pos+i] ^ block[i]
		}
		pos += n
		counter++
	}
	return out
}

// NewBundleRegistry 使用内嵌站点资产初始化注册表，configDir 可选用于加载热更新 neo.sites.json。
func NewBundleRegistry(configDir string) (*BundleRegistry, error) {
	base, err := DecodeEmbeddedBundle(embeddedSitesBundleEnc)
	if err != nil {
		return nil, err
	}
	reg := &BundleRegistry{
		base:      base,
		configDir: strings.TrimSpace(configDir),
	}
	reg.ReloadHotOverlay()
	return reg, nil
}

// NormalizeDomain 归一化 URL 或主机名为小写注册域名（去除 www. 前缀）。
func NormalizeDomain(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" {
		s = strings.ToLower(strings.TrimSpace(raw))
		s = strings.TrimPrefix(s, "www.")
		return s
	}
	host := strings.ToLower(u.Hostname())
	host = strings.TrimPrefix(host, "www.")
	return host
}

// ReloadHotOverlay 检查并按 SHA-256 校验热加载 <CONFIG_DIR>/sites/neo.sites.json。
func (r *BundleRegistry) ReloadHotOverlay() {
	if r.configDir == "" {
		return
	}
	sitesDir := filepath.Join(r.configDir, "sites")
	jsonPath := filepath.Join(sitesDir, "neo.sites.json")
	manifestPath := filepath.Join(sitesDir, "manifest.json")

	// 安全路径校验，防符号链接/穿越越界
	absBase, err := filepath.Abs(sitesDir)
	if err != nil {
		return
	}
	absJSON, err := filepath.Abs(jsonPath)
	if err != nil || !strings.HasPrefix(absJSON, absBase+string(os.PathSeparator)) {
		return
	}

	fi, err := os.Stat(jsonPath)
	if err != nil || fi.IsDir() {
		r.mu.Lock()
		r.hot = nil
		r.hotMtime = 0
		r.mu.Unlock()
		return
	}
	var mTime int64
	if mfi, merr := os.Stat(manifestPath); merr == nil && !mfi.IsDir() {
		mTime = mfi.ModTime().UnixNano()
	}

	r.mu.RLock()
	unchanged := r.hotMtime == fi.ModTime().UnixNano() && r.manifestTime == mTime
	r.mu.RUnlock()
	if unchanged {
		return
	}

	rawJSON, err := os.ReadFile(jsonPath)
	if err != nil {
		return
	}
	// 若存在 manifest.json，则强制校验 SHA-256 一致性；不匹配直接拒载回退内置包
	if mTime > 0 {
		rawManifest, merr := os.ReadFile(manifestPath)
		if merr != nil {
			return
		}
		var mf HotManifest
		if uerr := json.Unmarshal(rawManifest, &mf); uerr != nil {
			return
		}
		expected := strings.TrimSpace(mf.Files["neo.sites.json"])
		actual := sha256Hex(rawJSON)
		if expected == "" || !strings.EqualFold(expected, actual) {
			return
		}
	}

	var overlay HotOverlayConfig
	if err := json.Unmarshal(rawJSON, &overlay); err != nil {
		return
	}

	r.mu.Lock()
	r.hot = &overlay
	r.hotMtime = fi.ModTime().UnixNano()
	r.manifestTime = mTime
	r.mu.Unlock()
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// GetAuthSites 返回全部可认证站点规格清单的深拷贝（兼容 GET /api/v1/site/auth）。
func (r *BundleRegistry) GetAuthSites() map[string]AuthSiteSpec {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string]AuthSiteSpec, len(r.base.AuthSites))
	for k, v := range r.base.AuthSites {
		cp := v
		cp.Params = make(map[string]AuthParamSpec, len(v.Params))
		for pk, pv := range v.Params {
			cp.Params[pk] = pv
		}
		if len(v.FallbackURLs) > 0 {
			cp.FallbackURLs = append([]string(nil), v.FallbackURLs...)
		}
		out[k] = cp
	}
	return out
}

// GetIndexSites 返回全部可添加站点目录（含热更增补与覆盖）。
func (r *BundleRegistry) GetIndexSites() map[string]SiteDefinition {
	r.ReloadHotOverlay()
	r.mu.RLock()
	defer r.mu.RUnlock()

	out := make(map[string]SiteDefinition, len(r.base.Sites))
	for domain, def := range r.base.Sites {
		if def != nil {
			out[domain] = cloneSiteDef(*def)
		}
	}
	if r.hot != nil {
		for domain, def := range r.hot.Supplements {
			if def == nil {
				continue
			}
			norm := NormalizeDomain(domain)
			if norm == "" {
				continue
			}
			merged := cloneSiteDef(*def)
			merged.Domain = norm
			out[norm] = merged
		}
		for domain, def := range r.hot.Overrides {
			if def == nil {
				continue
			}
			norm := NormalizeDomain(domain)
			if norm == "" {
				continue
			}
			existing, ok := out[norm]
			if ok {
				out[norm] = applyOverride(existing, *def)
			} else {
				merged := cloneSiteDef(*def)
				merged.Domain = norm
				out[norm] = merged
			}
		}
	}
	return out
}

// ResolveSite 根据域名查找并展开站点定义（应用热更覆盖 + 通用模板继承 + 独立深拷贝，严禁污染共享模板）。
// 未通过站点认证（authLevel < 2）时仅允许访问 public == true 的公开站。
func (r *BundleRegistry) ResolveSite(domain string, authLevel int, rt *RuntimeSiteConfig) (*ResolvedSite, bool) {
	r.ReloadHotOverlay()
	norm := NormalizeDomain(domain)
	if norm == "" {
		return nil, false
	}

	r.mu.RLock()
	var baseDef *SiteDefinition
	if d, ok := r.base.Sites[norm]; ok && d != nil {
		cp := cloneSiteDef(*d)
		baseDef = &cp
	}
	if r.hot != nil {
		if sup, ok := r.hot.Supplements[norm]; ok && sup != nil {
			if baseDef == nil {
				cp := cloneSiteDef(*sup)
				cp.Domain = norm
				baseDef = &cp
			} else {
				merged := applyOverride(*baseDef, *sup)
				baseDef = &merged
			}
		}
		if ov, ok := r.hot.Overrides[norm]; ok && ov != nil {
			if baseDef == nil {
				cp := cloneSiteDef(*ov)
				cp.Domain = norm
				baseDef = &cp
			} else {
				merged := applyOverride(*baseDef, *ov)
				baseDef = &merged
			}
		}
	}

	// 若尚未收录但用户手动配置了站点：私有站严格要求 authLevel >= 2，公开站允许按标准模板兜底
	if baseDef == nil {
		if rt == nil || (!rt.Public && authLevel < 2) {
			r.mu.RUnlock()
			return nil, false
		}
		urlStr := rt.URL
		if urlStr == "" {
			urlStr = "https://" + norm + "/"
		}
		baseDef = &SiteDefinition{
			ID:       norm,
			Name:     firstNonEmpty(rt.Name, norm),
			Domain:   norm,
			URL:      ensureTrailingSlash(urlStr),
			Public:   rt.Public,
			Parser:   "NexusPhp",
			Schema:   "NexusPhp",
			Language: "zh",
			Template: "NexusPhp",
		}
	}

	// 权限门禁：私有站点需通过认证 (authLevel >= 2)
	if !baseDef.Public && authLevel < 2 {
		r.mu.RUnlock()
		return nil, false
	}

	// 针对内置资产尚未覆盖搜索路径的特化站点注入声明式适配（热更覆盖优先级更高）
	applySpecialSiteDefaults(norm, baseDef)

	// 展开通用模板字段（仅补全缺失字段）
	tplName := baseDef.Template
	if tplName == "" {
		if _, ok := r.base.Templates[baseDef.Schema]; ok {
			tplName = baseDef.Schema
		} else if _, ok := r.base.Templates[baseDef.Parser]; ok {
			tplName = baseDef.Parser
		}
	}
	if tplName != "" {
		if tpl, ok := r.base.Templates[tplName]; ok {
			applyTemplate(baseDef, tpl)
		}
	}
	r.mu.RUnlock()

	var runtimeCfg RuntimeSiteConfig
	if rt != nil {
		runtimeCfg = *rt
		if runtimeCfg.URL != "" {
			baseDef.URL = ensureTrailingSlash(runtimeCfg.URL)
		}
		if runtimeCfg.Name != "" {
			baseDef.Name = runtimeCfg.Name
		}
	} else {
		runtimeCfg = RuntimeSiteConfig{
			Name:     baseDef.Name,
			Domain:   baseDef.Domain,
			URL:      baseDef.URL,
			Public:   baseDef.Public,
			IsActive: true,
			Timeout:  15,
		}
	}
	if runtimeCfg.Timeout <= 0 {
		runtimeCfg.Timeout = 15
	}
	return &ResolvedSite{
		Def:     *baseDef,
		Runtime: runtimeCfg,
	}, true
}

// BundleInfo 返回内嵌包与热更包的版本及站点数量摘要。
func (r *BundleRegistry) BundleInfo() map[string]any {
	r.ReloadHotOverlay()
	r.mu.RLock()
	defer r.mu.RUnlock()
	hotVer := ""
	if r.hot != nil {
		hotVer = r.hot.Version
	}
	pubCount := 0
	for _, s := range r.base.Sites {
		if s != nil && s.Public {
			pubCount++
		}
	}
	return map[string]any{
		"bundle_version":           r.base.BundleVersion,
		"hot_overlay_version":      hotVer,
		"upstream_auth_version":    r.base.UpstreamAuthVersion,
		"upstream_indexer_version": r.base.UpstreamIndexerVersion,
		"auth_sites_count":         len(r.base.AuthSites),
		"total_sites_count":        len(r.base.Sites),
		"public_sites_count":       pubCount,
	}
}

// SortedAuthSiteKeys 返回按字典序排列的可认证站点标识列表。
func (r *BundleRegistry) SortedAuthSiteKeys() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	keys := make([]string, 0, len(r.base.AuthSites))
	for k := range r.base.AuthSites {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func cloneSiteDef(in SiteDefinition) SiteDefinition {
	raw, _ := json.Marshal(in)
	var out SiteDefinition
	_ = json.Unmarshal(raw, &out)
	return out
}

func applyOverride(base SiteDefinition, ov SiteDefinition) SiteDefinition {
	out := cloneSiteDef(base)
	if ov.ID != "" {
		out.ID = ov.ID
	}
	if ov.Name != "" {
		out.Name = ov.Name
	}
	if ov.URL != "" {
		out.URL = ov.URL
	}
	if ov.Parser != "" {
		out.Parser = ov.Parser
	}
	if ov.Schema != "" {
		out.Schema = ov.Schema
	}
	if ov.Language != "" {
		out.Language = ov.Language
	}
	if ov.APIURL != "" {
		out.APIURL = ov.APIURL
	}
	if ov.RSSSearchURL != "" {
		out.RSSSearchURL = ov.RSSSearchURL
	}
	if ov.Encoding != "" {
		out.Encoding = ov.Encoding
	}
	if ov.Template != "" {
		out.Template = ov.Template
	}
	if ov.AliasOf != "" {
		out.AliasOf = ov.AliasOf
	}
	if ov.Search != nil {
		out.Search = ov.Search
	}
	if ov.Category != nil {
		out.Category = ov.Category
	}
	if ov.Torrents != nil {
		out.Torrents = ov.Torrents
	}
	if ov.ResultNum > 0 {
		out.ResultNum = ov.ResultNum
	}
	return out
}

func applyTemplate(def *SiteDefinition, tpl SiteTemplate) {
	if def.Encoding == "" && tpl.Encoding != "" {
		def.Encoding = tpl.Encoding
	}
	if def.Language == "" && tpl.Language != "" {
		def.Language = tpl.Language
	}
	if def.Search == nil && tpl.Search != nil {
		raw, _ := json.Marshal(tpl.Search)
		var sc SearchConfig
		if json.Unmarshal(raw, &sc) == nil {
			def.Search = &sc
		}
	}
	if def.Category == nil && tpl.Category != nil {
		raw, _ := json.Marshal(tpl.Category)
		var cc CategoryConfig
		if json.Unmarshal(raw, &cc) == nil {
			def.Category = &cc
		}
	}
	if def.Torrents == nil && tpl.Torrents != nil {
		raw, _ := json.Marshal(tpl.Torrents)
		var tc TorrentsConfig
		if json.Unmarshal(raw, &tc) == nil {
			def.Torrents = &tc
		}
	}
}

func ensureTrailingSlash(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.HasSuffix(s, "/") {
		return s + "/"
	}
	return s
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// applySpecialSiteDefaults 为内置站点包尚未覆盖专有搜索路径/列表结构的站点补全默认适配，
// 仅在缺失对应配置时注入，确保用户热更新 neo.sites.json 仍保持最高优先级。
func applySpecialSiteDefaults(domain string, def *SiteDefinition) {
	if def == nil {
		return
	}
	switch domain {
	case "kamept.com":
		// kamept 使用自定义 cat410..423，清空 NexusPhp 默认 401/404/405 避免多页探测丢种；保留 Template="NexusPhp" 以自动补全 Search/Torrents
		if def.Category == nil {
			def.Category = &CategoryConfig{}
		}
	case "totheglory.im":
		// TTG 使用 browse.php?search_field=...&c=M 且不使用 NexusPhp 默认 cat401 分类参数
		if def.Search == nil || len(def.Search.Paths) == 0 {
			def.Search = &SearchConfig{
				Paths: []SearchPath{
					{Path: "browse.php", Method: "get"},
				},
				Params: map[string]any{
					"search_field": "{keyword}",
					"c":            "M",
				},
				IMDBFormat: "imdb{imdbid}",
			}
		}
		if def.Torrents == nil {
			def.Torrents = &TorrentsConfig{
				List: ListSelectorConfig{
					Selector: `table#torrent_table > tbody > tr:has(a[href*="/t/"]), table#torrent_table > tr:has(a[href*="/t/"]), table#torrent_table tr:has(a[href*="/dl/"])`,
				},
				Fields: map[string]FieldConfig{
					"title": {
						Selector: `div.name_left a[href*="/t/"] b, div.name_left a[href*="/t/"]`,
					},
					"title_fallback": {
						Selector: `a[href*="/t/"]`,
					},
					"description": {
						Selector: `div.name_left a[href*="/t/"] b span, div.name_left span[style], div.name_left`,
						Optional: true,
					},
					"details": {
						Selector:  `a[href*="/t/"]`,
						Attribute: "href",
					},
					"download": {
						Selector:  `a[href*="/dl/"], a.dl_a`,
						Attribute: "href",
					},
					"imdbid": {
						Selector:  `a[href*="imdb.com/title/tt"]`,
						Attribute: "href",
						Filters: []FieldFilterConfig{
							{Name: "re_search", Args: []any{`(tt\d+)`, 1}},
						},
						Optional: true,
					},
					"size": {
						Selector: `td:nth-last-child(6), td:nth-child(7)`,
						Optional: true,
					},
					"seeders": {
						Selector: `td:nth-last-child(4), td:nth-child(9)`,
						Optional: true,
					},
					"grabs": {
						Selector: `td:nth-last-child(3), td:nth-child(10)`,
						Optional: true,
					},
				},
			}
		}
		// 显式注入空 CategoryConfig，阻断 applyTemplate 回退 Schema="NexusPhp" 时套入不兼容的 cat401/cat402 分类参数
		if def.Category == nil {
			def.Category = &CategoryConfig{}
		}
		if def.Template == "NexusPhp" {
			def.Template = ""
		}
	}
}
