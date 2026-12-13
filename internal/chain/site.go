package chain

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/indexer"
)

// SiteRepository 抽象站点配置与用户数据的持久化读写（由 L4 绑定 internal/db）。
type SiteRepository interface {
	ListActiveSites(ctx context.Context) ([]indexer.RuntimeSiteConfig, error)
	UpdateSiteCredentials(ctx context.Context, siteID int64, cookie, ua string) error
	SaveSiteUserData(ctx context.Context, data *indexer.SiteUserData) error
}

// SiteChain 编排站点认证、CookieCloud 安全增量同步、24 解析器数据刷新与健康熔断。
type SiteChain struct {
	registry   *indexer.BundleRegistry
	auth       *indexer.SiteAuthManager
	sentinel   *indexer.SiteHealthSentinel
	userdata   *indexer.UserDataEngine
	repo       SiteRepository
	httpClient *http.Client
	logger     *slog.Logger
}

// SetLogger 注入站点与 RSS 抓取日志记录器。
func (c *SiteChain) SetLogger(l *slog.Logger) {
	c.logger = l
}

// NewSiteChain 创建 SiteChain 实例。
func NewSiteChain(
	registry *indexer.BundleRegistry,
	auth *indexer.SiteAuthManager,
	sentinel *indexer.SiteHealthSentinel,
	userdata *indexer.UserDataEngine,
	repo SiteRepository,
) *SiteChain {
	return &SiteChain{
		registry:   registry,
		auth:       auth,
		sentinel:   sentinel,
		userdata:   userdata,
		repo:       repo,
		httpClient: &http.Client{Timeout: 12 * time.Second},
	}
}

// SetHTTPClient 自定义用于公开站探活的 HTTP 客户端（便于代理注入与单测）。
func (c *SiteChain) SetHTTPClient(cli *http.Client) {
	if cli != nil {
		c.httpClient = cli
	}
}

// GetAuthSites 对应 GET /api/v1/site/auth。
func (c *SiteChain) GetAuthSites() map[string]indexer.AuthSiteSpec {
	if c.auth != nil {
		return c.auth.GetAuthSites()
	}
	if c.registry != nil {
		return c.registry.GetAuthSites()
	}
	return map[string]indexer.AuthSiteSpec{}
}

// Authenticate 对应 POST /api/v1/site/auth。
func (c *SiteChain) Authenticate(ctx context.Context, params indexer.UserSiteAuthParams) indexer.AuthResult {
	if c.auth == nil {
		return indexer.AuthResult{Success: false, AuthLevel: 1, DiagCode: indexer.DiagInvalidCredentials, Message: "认证管理器未初始化"}
	}
	return c.auth.Authenticate(ctx, params)
}

// AuthStatus 返回认证状态卡快照（供设置中心 ④ 展示宽限状态、主备站与诊断码）。
func (c *SiteChain) AuthStatus() indexer.SiteAuthStatus {
	if c.auth == nil {
		return indexer.SiteAuthStatus{AuthLevel: 1}
	}
	return c.auth.Status()
}

// ReverifyAuth 立即触发后台/手动认证复验。
func (c *SiteChain) ReverifyAuth(ctx context.Context) (indexer.AuthResult, error) {
	if c.auth == nil {
		return indexer.AuthResult{Success: false, AuthLevel: 1}, fmt.Errorf("认证管理器未初始化")
	}
	return c.auth.Reverify(ctx)
}

// ResolveActiveSites 返回当前认证等级下全部可用的已激活站点（按优先级排序、深拷贝防污染）。
func (c *SiteChain) ResolveActiveSites(ctx context.Context, filterSiteIDs []int64) ([]*indexer.ResolvedSite, error) {
	if c.repo == nil || c.registry == nil {
		return nil, nil
	}
	authLevel := 1
	if c.auth != nil {
		authLevel = c.auth.AuthLevel(ctx)
	}
	sites, err := c.repo.ListActiveSites(ctx)
	if err != nil {
		return nil, err
	}
	allowSet := make(map[int64]struct{}, len(filterSiteIDs))
	for _, id := range filterSiteIDs {
		allowSet[id] = struct{}{}
	}
	out := make([]*indexer.ResolvedSite, 0, len(sites))
	for i := range sites {
		st := sites[i]
		if !st.IsActive {
			continue
		}
		if len(allowSet) > 0 {
			if _, ok := allowSet[st.ID]; !ok {
				continue
			}
		}
		if resolved, ok := c.registry.ResolveSite(firstNonEmptyStr(st.Domain, st.URL), authLevel, &st); ok {
			if resolved.Def.Public {
				resolved.Runtime.Public = true
			}
			out = append(out, resolved)
		}
	}
	return out, nil
}

// CookieCloudSyncOptions 控制 CookieCloud 同步的域名黑名单与仅失效覆盖策略。
type CookieCloudSyncOptions struct {
	// Blacklist 需要跳过同步的站点域名列表（支持大小写无关与子域名匹配）。
	Blacklist []string
	// OnlyOnInvalid 为 true 时仅在站点当前 Cookie 为空、存在熔断/错误记录或测活失效时覆盖更新；
	// 为 false 时对非黑名单站点直接用 CookieCloud 凭据覆盖更新。
	OnlyOnInvalid bool
}

// SyncCookieCloud 使用「仅测活失效才覆盖」策略同步 CookieCloud 并透传 UA 与 cf_clearance。
func (c *SiteChain) SyncCookieCloud(ctx context.Context, cfg indexer.CookieCloudConfig) (indexer.CookieCloudSyncReport, error) {
	return c.SyncCookieCloudWithOptions(ctx, cfg, CookieCloudSyncOptions{OnlyOnInvalid: true})
}

func buildCookieCloudBlacklistSet(raw []string) map[string]struct{} {
	if len(raw) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(raw))
	for _, entry := range raw {
		for _, tok := range strings.FieldsFunc(entry, func(r rune) bool {
			return r == ',' || r == ';' || r == '\n' || r == '\r' || r == ' ' || r == '\t'
		}) {
			if norm := indexer.NormalizeDomain(tok); norm != "" {
				set[norm] = struct{}{}
			}
		}
	}
	if len(set) == 0 {
		return nil
	}
	return set
}

func isDomainInCookieCloudBlacklist(domain string, bl map[string]struct{}) bool {
	if len(bl) == 0 || domain == "" {
		return false
	}
	if _, ok := bl[domain]; ok {
		return true
	}
	for b := range bl {
		if strings.HasSuffix(domain, "."+b) {
			return true
		}
	}
	return false
}

// SyncCookieCloudWithOptions 按黑名单过滤与仅失效覆盖开关同步 CookieCloud，并透传 UA 与 cf_clearance。
func (c *SiteChain) SyncCookieCloudWithOptions(ctx context.Context, cfg indexer.CookieCloudConfig, opts CookieCloudSyncOptions) (indexer.CookieCloudSyncReport, error) {
	startAt := time.Now()
	if c.repo == nil {
		return indexer.CookieCloudSyncReport{}, fmt.Errorf("SiteRepository 未装配")
	}
	sites, err := c.repo.ListActiveSites(ctx)
	if err != nil {
		return indexer.CookieCloudSyncReport{}, err
	}
	blacklistSet := buildCookieCloudBlacklistSet(opts.Blacklist)
	filteredSites := sites
	if len(blacklistSet) > 0 {
		filteredSites = make([]indexer.RuntimeSiteConfig, 0, len(sites))
		for _, s := range sites {
			dom := indexer.NormalizeDomain(firstNonEmptyStr(s.Domain, s.URL))
			if isDomainInCookieCloudBlacklist(dom, blacklistSet) {
				continue
			}
			filteredSites = append(filteredSites, s)
		}
	}

	var checker indexer.SiteLivenessChecker
	if opts.OnlyOnInvalid {
		checker = func(checkCtx context.Context, site indexer.RuntimeSiteConfig) bool {
			if c.sentinel != nil {
				st := c.sentinel.GetStatus(firstNonEmptyStr(site.Domain, site.URL))
				if st.CircuitOpen || st.AuthFailed || st.ConsecutiveFails > 0 {
					return false
				}
			}
			return c.TestSiteLiveness(checkCtx, site)
		}
	}

	client := indexer.NewCookieCloudClient(cfg, c.httpClient)
	report, syncErr := client.SyncOnlyWhenExpired(
		ctx,
		filteredSites,
		checker,
		func(updCtx context.Context, siteID int64, cookie, ua string) error {
			err := c.repo.UpdateSiteCredentials(updCtx, siteID, cookie, ua)
			if err == nil && c.sentinel != nil {
				for _, s := range filteredSites {
					if s.ID == siteID {
						c.sentinel.RecordSuccess(s.Domain)
						break
					}
				}
			}
			return err
		},
	)
	if c.logger != nil {
		elapsedMs := time.Since(startAt).Milliseconds()
		updatedCnt := len(report.UpdatedDomains)
		cfCnt := len(report.PatchedCFOnly)
		skippedCnt := len(report.SkippedHealthy)
		switch {
		case syncErr != nil:
			c.logger.WarnContext(ctx, "CookieCloud 站点同步失败", "span_ms", elapsedMs, "error", syncErr.Error())
		case updatedCnt > 0 || cfCnt > 0:
			c.logger.InfoContext(ctx, fmt.Sprintf("CookieCloud 同步完成：更新 %d 个站点，补齐 CF %d 个（跳过健康 %d 个）", updatedCnt, cfCnt, skippedCnt),
				"succeeded", updatedCnt, "cf_patched", cfCnt, "skipped", skippedCnt, "span_ms", elapsedMs)
		default:
			c.logger.DebugContext(ctx, "CookieCloud 检查完成：所有站点凭证有效无需覆盖",
				"checked", len(filteredSites), "skipped", skippedCnt, "span_ms", elapsedMs)
		}
	}
	return report, syncErr
}

// TestSiteLiveness 探测单个站点是否连通/存活：
// - 公开站（含存量 DB site.public=0/NULL 但内置 bundle 标记 public=true 的公开站如 dmhy/mikan/anibt）：
//   执行只读 HTTP 连通性探活（2xx/3xx），不误走私有站用户资料解析；
// - 私有站：通过对应 schema 用户数据解析器校验登录态/APIKey 有效性。
func (c *SiteChain) TestSiteLiveness(ctx context.Context, site indexer.RuntimeSiteConfig) bool {
	authLevel := 2
	if c.auth != nil {
		authLevel = c.auth.AuthLevel(ctx)
	}
	var resolved *indexer.ResolvedSite
	if c.registry != nil {
		if r, ok := c.registry.ResolveSite(firstNonEmptyStr(site.Domain, site.URL), authLevel, &site); ok {
			resolved = r
		}
	}

	isPublic := site.Public || (resolved != nil && resolved.Def.Public)
	if isPublic {
		return c.probePublicSite(ctx, site, resolved)
	}

	if c.registry == nil || c.userdata == nil {
		return site.Cookie != "" || site.APIKey != "" || site.Token != ""
	}
	if resolved == nil {
		return false
	}
	ud, err := c.userdata.FetchAndParse(ctx, resolved)
	if err != nil || ud == nil || ud.ErrMsg != "" {
		return false
	}
	return ud.Username != "" || ud.UserID != "" || ud.Upload > 0 || ud.Download > 0 || ud.Bonus > 0 || ud.Seeding > 0
}

func (c *SiteChain) probePublicSite(ctx context.Context, site indexer.RuntimeSiteConfig, resolved *indexer.ResolvedSite) bool {
	var targetURL string
	if strings.TrimSpace(site.URL) != "" {
		targetURL = strings.TrimSpace(site.URL)
	} else if resolved != nil && strings.TrimSpace(resolved.Def.URL) != "" {
		targetURL = strings.TrimSpace(resolved.Def.URL)
	} else if resolved != nil && strings.TrimSpace(resolved.Def.RSSSearchURL) != "" {
		targetURL = strings.ReplaceAll(resolved.Def.RSSSearchURL, "{keyword}", "")
	} else if strings.TrimSpace(site.Domain) != "" {
		targetURL = "https://" + strings.TrimLeft(strings.TrimSpace(site.Domain), "/") + "/"
	}
	if targetURL == "" {
		return false
	}
	if !strings.HasPrefix(targetURL, "http://") && !strings.HasPrefix(targetURL, "https://") {
		targetURL = "https://" + targetURL
	}

	cli := c.httpClient
	if cli == nil {
		cli = &http.Client{Timeout: 12 * time.Second}
	}
	ua := firstNonEmptyStr(site.UA, "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")

	// 优先执行轻量 HEAD 探活，若远端不支持 HEAD (405/403/501) 自动降级为只读 GET
	for _, method := range []string{http.MethodHead, http.MethodGet} {
		req, err := http.NewRequestWithContext(ctx, method, targetURL, nil)
		if err != nil {
			return false
		}
		req.Header.Set("User-Agent", ua)
		req.Header.Set("Accept", "text/html,application/xml,application/rss+xml,*/*")

		resp, err := cli.Do(req)
		if err != nil {
			if method == http.MethodHead {
				continue
			}
			return false
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()

		if resp.StatusCode >= 200 && resp.StatusCode < 400 {
			return true
		}
		if method == http.MethodHead && (resp.StatusCode == http.StatusMethodNotAllowed || resp.StatusCode == http.StatusNotImplemented || resp.StatusCode == http.StatusForbidden) {
			continue
		}
		return false
	}
	return false
}

// RefreshAllUserData 并发刷新所有已激活站点的用户数据并维护熔断哨兵状态。
func (c *SiteChain) RefreshAllUserData(ctx context.Context, maxConcurrency int) ([]*indexer.SiteUserData, error) {
	if maxConcurrency <= 0 {
		maxConcurrency = 4
	}
	sites, err := c.ResolveActiveSites(ctx, nil)
	if err != nil {
		return nil, err
	}
	if c.userdata == nil {
		return nil, fmt.Errorf("UserDataEngine 未装配")
	}

	startAt := time.Now()
	var (
		mu          sync.Mutex
		results     []*indexer.SiteUserData
		failedCount int
		sem         = make(chan struct{}, maxConcurrency)
		wg          sync.WaitGroup
	)
	for _, st := range sites {
		if st.Def.Public {
			continue
		}
		if c.sentinel != nil {
			if open, _ := c.sentinel.IsCircuitOpen(st.Def.Domain, true); open {
				continue
			}
		}
		wg.Add(1)
		go func(site *indexer.ResolvedSite) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			ud, uerr := c.userdata.FetchAndParse(ctx, site)
			if uerr != nil {
				if c.sentinel != nil {
					c.sentinel.RecordFailure(ctx, site.Def.Domain, uerr.Error(), ud != nil && ud.ErrMsg != "")
				}
				if c.logger != nil {
					c.logger.WarnContext(ctx, fmt.Sprintf("刷新站点[%s]用户数据失败", site.Runtime.Name),
						"site", site.Runtime.Name, "domain", site.Def.Domain, "error", uerr.Error())
				}
				mu.Lock()
				failedCount++
				mu.Unlock()
				return
			}
			if c.sentinel != nil {
				c.sentinel.RecordSuccess(site.Def.Domain)
			}
			if c.repo != nil && ud != nil {
				_ = c.repo.SaveSiteUserData(ctx, ud)
			}
			mu.Lock()
			results = append(results, ud)
			mu.Unlock()
		}(st)
	}
	wg.Wait()
	if c.logger != nil && (len(results) > 0 || failedCount > 0) {
		c.logger.InfoContext(ctx, fmt.Sprintf("批量刷新站点用户数据完成：成功 %d 个，失败 %d 个", len(results), failedCount),
			"succeeded", len(results), "failed", failedCount, "span_ms", time.Since(startAt).Milliseconds())
	}
	return results, nil
}

// RefreshSingleUserData 按站点域名或 ID 刷新单个站点的用户数据并持久化至 siteuserdata。
func (c *SiteChain) RefreshSingleUserData(ctx context.Context, domainOrID string) (*indexer.SiteUserData, error) {
	if c.userdata == nil {
		return nil, fmt.Errorf("UserDataEngine 未装配")
	}
	target := strings.TrimSpace(domainOrID)
	if target == "" {
		return nil, fmt.Errorf("缺少站点标识")
	}
	sites, err := c.ResolveActiveSites(ctx, nil)
	if err != nil {
		return nil, err
	}
	normTarget := indexer.NormalizeDomain(target)
	var matched *indexer.ResolvedSite
	for _, st := range sites {
		if fmt.Sprintf("%d", st.Runtime.ID) == target ||
			strings.EqualFold(st.Def.Domain, target) ||
			strings.EqualFold(st.Def.Domain, normTarget) ||
			strings.EqualFold(st.Runtime.Name, target) {
			matched = st
			break
		}
	}
	if matched == nil {
		return nil, fmt.Errorf("未找到匹配的已启用站点: %s", target)
	}
	if matched.Def.Public {
		return nil, fmt.Errorf("公开站点 %s 无个人做种数据", matched.Runtime.Name)
	}
	ud, uerr := c.userdata.FetchAndParse(ctx, matched)
	if uerr != nil {
		if c.sentinel != nil {
			c.sentinel.RecordFailure(ctx, matched.Def.Domain, uerr.Error(), ud != nil && ud.ErrMsg != "")
		}
		return nil, uerr
	}
	if c.sentinel != nil {
		c.sentinel.RecordSuccess(matched.Def.Domain)
	}
	if c.repo != nil && ud != nil {
		_ = c.repo.SaveSiteUserData(ctx, ud)
	}
	return ud, nil
}

// FetchRSSFeeds 并发拉取指定（或全部已配置 RSS 的启用）站点的 RSS 种子条目，供 SubscribeChain 增量匹配直推。
func (c *SiteChain) FetchRSSFeeds(ctx context.Context, siteIDs []int64, maxConcurrency int) ([]domain.TorrentInfo, error) {
	startAt := time.Now()
	sites, err := c.ResolveActiveSites(ctx, siteIDs)
	if err != nil {
		return nil, err
	}
	var targets []*indexer.ResolvedSite
	for _, st := range sites {
		if st == nil {
			continue
		}
		effectiveSite := st
		if strings.TrimSpace(st.Runtime.RSS) == "" {
			if defRSS := defaultPublicSiteRSS(st); defRSS != "" {
				cp := *st
				cp.Runtime.RSS = defRSS
				effectiveSite = &cp
			} else {
				continue
			}
		}
		if c.sentinel != nil {
			if open, _ := c.sentinel.IsCircuitOpen(effectiveSite.Def.Domain, false); open {
				continue
			}
		}
		targets = append(targets, effectiveSite)
	}
	if len(targets) == 0 {
		if c.logger != nil {
			skippedPrivate := c.countAuthSkippedRSSSites(ctx, siteIDs)
			if skippedPrivate > 0 {
				c.logger.WarnContext(ctx,
					fmt.Sprintf("已配置 %d 个 RSS 私有站点，因尚未完成站点认证被跳过（若为公开 BT/RSS 站点，请在站点编辑中开启「公开站点」）", skippedPrivate),
					"skipped_private_sites", skippedPrivate,
				)
			} else {
				c.logger.DebugContext(ctx, "无可用的 RSS 订阅站点，跳过抓取")
			}
		}
		return nil, nil
	}
	if c.logger != nil {
		names := make([]string, 0, len(targets))
		for _, st := range targets {
			names = append(names, st.Runtime.Name)
		}
		c.logger.DebugContext(ctx, "开始抓取站点 RSS", "site_count", len(targets), "sites", strings.Join(names, ", "))
	}
	if maxConcurrency <= 0 {
		maxConcurrency = 4
	}
	sem := make(chan struct{}, maxConcurrency)
	var (
		mu             sync.Mutex
		wg             sync.WaitGroup
		all            []domain.TorrentInfo
		succeededSites int
		failedSites    int
	)
	for _, st := range targets {
		wg.Add(1)
		go func(site *indexer.ResolvedSite) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
			siteStart := time.Now()
			items, ferr := indexer.FetchSiteRSS(ctx, c.httpClient, site)
			if ferr != nil {
				mu.Lock()
				failedSites++
				mu.Unlock()
				if c.logger != nil {
					c.logger.WarnContext(ctx, fmt.Sprintf("站点[%s] RSS 抓取失败", site.Runtime.Name),
						"site", site.Runtime.Name, "domain", site.Def.Domain,
						"span_ms", time.Since(siteStart).Milliseconds(), "error", ferr.Error())
				}
				return
			}
			if c.logger != nil {
				c.logger.DebugContext(ctx, fmt.Sprintf("站点[%s] RSS 抓取明细", site.Runtime.Name),
					"site", site.Runtime.Name, "count", len(items), "span_ms", time.Since(siteStart).Milliseconds())
			}
			if c.sentinel != nil {
				c.sentinel.RecordSuccess(site.Def.Domain)
			}
			mu.Lock()
			succeededSites++
			all = append(all, items...)
			mu.Unlock()
		}(st)
	}
	wg.Wait()
	if c.logger != nil {
		elapsedMs := time.Since(startAt).Milliseconds()
		switch {
		case len(all) > 0:
			c.logger.InfoContext(ctx, fmt.Sprintf("站点 RSS 抓取完成：共获取 %d 条种子（成功 %d/%d 站）", len(all), succeededSites, len(targets)),
				"count", len(all), "succeeded", succeededSites, "failed", failedSites, "site_count", len(targets), "span_ms", elapsedMs)
		case failedSites > 0:
			c.logger.WarnContext(ctx, fmt.Sprintf("站点 RSS 抓取未获取到种子（失败 %d/%d 站）", failedSites, len(targets)),
				"count", 0, "succeeded", succeededSites, "failed", failedSites, "site_count", len(targets), "span_ms", elapsedMs)
		default:
			c.logger.DebugContext(ctx, "站点 RSS 抓取无新条目", "site_count", len(targets), "span_ms", elapsedMs)
		}
	}
	return all, nil
}

// countAuthSkippedRSSSites 统计因 authLevel < 2 未通过认证而被跳过、但实际已启用且配置了 RSS 的私有站点数量。
func (c *SiteChain) countAuthSkippedRSSSites(ctx context.Context, filterSiteIDs []int64) int {
	if c.repo == nil {
		return 0
	}
	authLevel := 1
	if c.auth != nil {
		authLevel = c.auth.AuthLevel(ctx)
	}
	if authLevel >= 2 {
		return 0
	}
	sites, err := c.repo.ListActiveSites(ctx)
	if err != nil {
		return 0
	}
	allowSet := make(map[int64]struct{}, len(filterSiteIDs))
	for _, id := range filterSiteIDs {
		allowSet[id] = struct{}{}
	}
	skipped := 0
	for _, st := range sites {
		if !st.IsActive || st.Public || strings.TrimSpace(st.RSS) == "" {
			continue
		}
		if len(allowSet) > 0 {
			if _, ok := allowSet[st.ID]; !ok {
				continue
			}
		}
		skipped++
	}
	return skipped
}

// defaultPublicSiteRSS 为未手工填写 Runtime.RSS 的已知公开 BT 站返回默认公共 RSS 订阅源，
// 确保后台 RSS 刷新与新入库检测开箱可用。
func defaultPublicSiteRSS(st *indexer.ResolvedSite) string {
	if st == nil || !st.Def.Public {
		return ""
	}
	dom := strings.ToLower(strings.TrimSpace(firstNonEmptyStr(st.Runtime.Domain, st.Def.Domain)))
	base := strings.TrimRight(strings.TrimSpace(firstNonEmptyStr(st.Runtime.URL, st.Def.URL)), "/")
	switch dom {
	case "mikanani.me", "mikanime.tv":
		if base == "" {
			base = "https://" + dom
		}
		return base + "/RSS/Classic"
	case "anibt.net":
		if base == "" {
			base = "https://anibt.net"
		}
		return base + "/rss/magnets.xml"
	case "dmhy.org", "share.dmhy.org":
		return "https://share.dmhy.org/topics/rss/rss.xml"
	case "nyaa.si":
		return "https://nyaa.si/?page=rss"
	}
	raw := strings.TrimSpace(st.Def.RSSSearchURL)
	if raw == "" {
		return ""
	}
	if u, err := url.Parse(strings.ReplaceAll(raw, "{keyword}", "")); err == nil {
		q := u.Query()
		for k, vs := range q {
			allEmpty := true
			for _, v := range vs {
				if strings.TrimSpace(v) != "" {
					allEmpty = false
					break
				}
			}
			if allEmpty {
				q.Del(k)
			}
		}
		u.RawQuery = q.Encode()
		return u.String()
	}
	return ""
}
