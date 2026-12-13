package indexer

import (
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/flosch/pongo2/v6"
	"golang.org/x/net/html"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

var (
	reIMDBExact      = regexp.MustCompile(`^tt\d+$`)
	reFileSizeNum    = regexp.MustCompile(`(?i)([\d,.]+)\s*(tb|tib|gb|gib|mb|mib|kb|kib|b)?`)
	reStrictFileSize = regexp.MustCompile(`(?i)^\s*([\d,.]+)\s*(tb|tib|gb|gib|mb|mib|kb|kib)\s*$`)
	reFirstInt       = regexp.MustCompile(`\d+`)
	reStdDatePrefix  = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}(?:[ T]\d{2}:\d{2}(?::\d{2})?)?`)
	reInlineLimit    = regexp.MustCompile(`(?:限时|限時|剩余时间|剩餘時間)\s*[:：]?\s*([0-9]+\s*[天日时時分秒dhms]+(?:\s*[0-9]+\s*[天日时時分秒dhms]+)*)`)
)

// HTMLSpider 实现声明式 CSS 选择器 + 模板渲染的通用站点爬虫（兼容 NexusPHP / Unit3D / HDWinG 等）。
type HTMLSpider struct {
	site         *ResolvedSite
	httpClient   *http.Client
	flareSolverr *FlareSolverrClient
}

// NewHTMLSpider 创建通用声明式 HTML 爬虫实例。
func NewHTMLSpider(site *ResolvedSite, cli *http.Client, fs *FlareSolverrClient) *HTMLSpider {
	if cli == nil {
		timeout := 15
		if site != nil && site.Runtime.Timeout > 0 {
			timeout = site.Runtime.Timeout
		}
		cli = &http.Client{Timeout: time.Duration(timeout) * time.Second}
	}
	return &HTMLSpider{
		site:         site,
		httpClient:   cli,
		flareSolverr: fs,
	}
}

// PageSize 返回该站点单页容量（供早停翻页判断）。
func (s *HTMLSpider) PageSize() int {
	if s.site != nil && s.site.Def.ResultNum > 0 {
		return s.site.Def.ResultNum
	}
	return 100
}

// BuildSearchURL 根据站点声明式 SearchConfig 与分类配置构建搜索或浏览 URL。
func (s *HTMLSpider) BuildSearchURL(keyword string, mtype domain.MediaType, cat string, page int) (string, error) {
	if s.site == nil {
		return "", fmt.Errorf("站点定义为空")
	}
	def := s.site.Def
	baseURL := ensureTrailingSlash(firstNonEmpty(s.site.Runtime.URL, def.URL))
	if baseURL == "" {
		return "", fmt.Errorf("站点 %s 缺少有效 URL", def.Name)
	}
	if def.Search == nil || len(def.Search.Paths) == 0 {
		return baseURL + "torrents.php", nil
	}

	torrentPath := def.Search.Paths[0].Path
	if len(def.Search.Paths) > 1 {
		for _, p := range def.Search.Paths {
			switch p.Type {
			case "all":
				if mtype == "" || mtype == domain.MediaTypeUnknown {
					torrentPath = p.Path
				}
			case "movie":
				if mtype == domain.MediaTypeMovie {
					torrentPath = p.Path
				}
			case "tv":
				if mtype == domain.MediaTypeTV {
					torrentPath = p.Path
				}
			}
		}
	}

	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		if def.Browse != nil && def.Browse.Path != "" {
			browsePath := strings.ReplaceAll(def.Browse.Path, "{page}", strconv.Itoa(def.Browse.Start+page))
			browsePath = strings.ReplaceAll(browsePath, "{keyword}", "")
			return joinSiteURL(baseURL, browsePath), nil
		}
		full := joinSiteURL(baseURL, torrentPath)
		if page > 0 {
			sep := "?"
			if strings.Contains(full, "?") {
				sep = "&"
			}
			full += sep + "page=" + strconv.Itoa(page)
		}
		return full, nil
	}

	isIMDB := reIMDBExact.MatchString(keyword)
	formattedWord := keyword
	if isIMDB && def.Search.IMDBFormat != "" {
		formattedWord = strings.ReplaceAll(def.Search.IMDBFormat, "{keyword}", keyword)
		formattedWord = strings.ReplaceAll(formattedWord, "{imdbid}", keyword)
		formattedWord = strings.ReplaceAll(formattedWord, "{imdbid_num}", strings.TrimPrefix(keyword, "tt"))
	}

	if len(def.Search.Params) == 0 {
		p := strings.ReplaceAll(torrentPath, "{keyword}", url.QueryEscape(formattedWord))
		p = strings.ReplaceAll(p, "{page}", strconv.Itoa(page))
		return joinSiteURL(baseURL, p), nil
	}

	u, err := url.Parse(joinSiteURL(baseURL, torrentPath))
	if err != nil {
		return "", err
	}
	q := u.Query()
	if _, hasNexusSearch := def.Search.Params["search"]; hasNexusSearch {
		q.Set("search_mode", "0")
		q.Set("search_area", "0")
		q.Set("notnewword", "1")
	}
	q.Set("page", strconv.Itoa(page))

	for k, v := range def.Search.Params {
		if k == "search_area" && !isIMDB {
			continue
		}
		valStr := strings.ReplaceAll(fmt.Sprintf("%v", v), "{keyword}", formattedWord)
		valStr = strings.ReplaceAll(valStr, "{page}", strconv.Itoa(page))
		q.Set(k, valStr)
	}

	if def.Category != nil {
		var cats []CategoryEntry
		switch mtype {
		case domain.MediaTypeMovie:
			cats = def.Category.Movie
		case domain.MediaTypeTV:
			cats = def.Category.TV
		default:
			cats = append(append([]CategoryEntry(nil), def.Category.Movie...), def.Category.TV...)
		}
		allowed := parseAllowedCats(cat)
		for _, c := range cats {
			idStr := fmt.Sprintf("%v", c.ID)
			if len(allowed) > 0 {
				if _, ok := allowed[idStr]; !ok {
					continue
				}
			}
			if def.Category.Field != "" {
				delim := def.Category.Delimiter
				if delim == "" {
					delim = " "
				}
				prev := q.Get(def.Category.Field)
				if prev == "" {
					q.Set(def.Category.Field, idStr)
				} else {
					q.Set(def.Category.Field, prev+delim+idStr)
				}
			} else {
				q.Set("cat"+idStr, "1")
			}
		}
	}

	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Search 执行 HTTP 请求（遇 Cloudflare 质询时自动回退可选外置 FlareSolverr）并解析种子列表。
func (s *HTMLSpider) Search(ctx context.Context, keyword string, mtype domain.MediaType, cat string, page int) ([]domain.TorrentInfo, bool, error) {
	targetURL, err := s.BuildSearchURL(keyword, mtype, cat, page)
	if err != nil {
		return nil, false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, false, err
	}
	if s.site.Runtime.UA != "" {
		req.Header.Set("User-Agent", s.site.Runtime.UA)
	} else {
		req.Header.Set("User-Agent", "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/131.0.0.0 Safari/537.36")
	}
	if s.site.Runtime.Cookie != "" && !s.site.Def.Public {
		req.Header.Set("Cookie", s.site.Runtime.Cookie)
	}
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, false, err
	}
	bodyBytes, rerr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	_ = resp.Body.Close()
	if rerr != nil {
		return nil, false, rerr
	}
	htmlBody := string(bodyBytes)

	if IsCloudflareChallenge(resp.StatusCode, resp.Header, htmlBody) {
		if s.flareSolverr != nil && s.flareSolverr.Enabled() {
			fsRes, fsErr := s.flareSolverr.Fetch(ctx, targetURL, s.site.Runtime.Cookie)
			if fsErr != nil {
				return nil, false, fmt.Errorf("Cloudflare 拦截且 FlareSolverr 失败: %w", fsErr)
			}
			htmlBody = fsRes.HTML
		} else {
			return nil, false, fmt.Errorf("站点触发 Cloudflare 质询（HTTP %d）", resp.StatusCode)
		}
	} else if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, true, fmt.Errorf("站点鉴权失败（HTTP %d）", resp.StatusCode)
	} else if resp.StatusCode >= 400 {
		return nil, false, fmt.Errorf("站点返回异常状态码（HTTP %d）", resp.StatusCode)
	}

	if looksLikeLoginRedirect(htmlBody) && !s.site.Def.Public {
		return nil, true, fmt.Errorf("站点返回登录页，Cookie 可能已过期")
	}

	items, perr := s.ParseHTML(htmlBody, keyword == "")
	return items, false, perr
}

// ParseHTML 将抓取到的 HTML 文档按声明式 CSS 选择器与字段过滤器解析为标准 domain.TorrentInfo 列表。
func (s *HTMLSpider) ParseHTML(htmlBody string, browseMode bool) ([]domain.TorrentInfo, error) {
	if s.site == nil || s.site.Def.Torrents == nil {
		return nil, nil
	}
	doc, err := html.Parse(strings.NewReader(htmlBody))
	if err != nil {
		return nil, err
	}

	listSel := s.site.Def.Torrents.List.Selector
	fields := s.site.Def.Torrents.Fields
	if browseMode && s.site.Def.Browse != nil {
		if s.site.Def.Browse.List != nil && s.site.Def.Browse.List.Selector != "" {
			listSel = s.site.Def.Browse.List.Selector
		}
		if len(s.site.Def.Browse.Fields) > 0 {
			fields = s.site.Def.Browse.Fields
		}
	}
	if strings.TrimSpace(listSel) == "" {
		return nil, nil
	}

	rows := queryAllCSS(doc, listSel)
	baseURL := ensureTrailingSlash(firstNonEmpty(s.site.Runtime.URL, s.site.Def.URL))
	if len(rows) == 0 {
		if fb := parseModernNexusFallbackRows(doc, htmlBody, s.site, baseURL); len(fb) > 0 {
			return fb, nil
		}
		return nil, nil
	}

	out := make([]domain.TorrentInfo, 0, len(rows))
	for _, row := range rows {
		title := extractFieldValue(row, fields, "title")
		if title == "" {
			title = extractFieldValue(row, fields, "title_fallback")
		}
		title = strings.TrimSpace(title)
		if s.site.Def.Domain == "totheglory.im" && strings.Contains(title, "{@}") {
			title = strings.ReplaceAll(title, "{@}", "@")
		}
		if title == "" {
			continue
		}

		var labels []string
		if lblCfg, ok := fields["labels"]; ok && lblCfg.Selector != "" {
			for _, ln := range queryAllCSS(row, lblCfg.Selector) {
				if txt := strings.TrimSpace(nodeText(ln)); txt != "" {
					labels = append(labels, txt)
				}
			}
		}

		desc := strings.TrimSpace(extractFieldValue(row, fields, "description"))
		descCfg := fields["description"]
		descSel := strings.ToLower(firstNonEmpty(descCfg.Selector, descCfg.Selectors))
		// 判断提取到的副标题是否被单个站点标签污染（如春天旧规则把 `span` 抓成 `"中字"`）
		descIsOnlyLabel := false
		if desc != "" && len([]rune(desc)) <= 12 {
			for _, lb := range labels {
				if strings.EqualFold(strings.TrimSpace(lb), desc) {
					descIsOnlyLabel = true
					break
				}
			}
		}
		// 通用 NexusPHP 模板的 description 默认指向 `table.torrentname td.embedded`，
		// 当站点增加封面缩略图列、站点在可见 <a> 文本截断主标题、或配置规则把标签抓成副标题（如春天 `"中字"`）时，
		// 统一走语义 DOM 提取以获取真实副标题与干净标签。
		needSemanticDesc := desc == "" || desc == title || descIsOnlyLabel ||
			(strings.Contains(descSel, "td.embedded") &&
				!strings.Contains(descSel, "font.") &&
				!strings.Contains(descSel, "span.") &&
				!strings.Contains(descSel, "div."))
		var semanticLabels []string
		if needSemanticDesc {
			if semDesc, semLbls := extractNexusSemanticSubtitleAndLabels(row, title); semDesc != "" || len(semLbls) > 0 {
				if semDesc != "" {
					desc = semDesc
				} else if descIsOnlyLabel {
					desc = ""
				}
				semanticLabels = semLbls
			} else if descIsOnlyLabel {
				desc = ""
			}
		}
		if len(labels) == 0 && len(semanticLabels) > 0 {
			labels = semanticLabels
		}
		labels, desc = sanitizeLabelsAndDescPrefix(labels, desc)
		details := strings.TrimSpace(extractFieldValue(row, fields, "details"))
		download := strings.TrimSpace(extractFieldValue(row, fields, "download"))
		sizeStr := strings.TrimSpace(extractFieldValue(row, fields, "size"))
		seedersStr := strings.TrimSpace(extractFieldValue(row, fields, "seeders"))
		leechersStr := strings.TrimSpace(extractFieldValue(row, fields, "leechers"))
		grabsStr := strings.TrimSpace(extractFieldValue(row, fields, "grabs"))
		dateAdded := stripInvisibleChars(extractFieldValue(row, fields, "date_added"))
		dateElapsed := stripInvisibleChars(extractFieldValue(row, fields, "date_elapsed"))
		imdb := strings.TrimSpace(extractFieldValue(row, fields, "imdbid"))
		catVal := strings.TrimSpace(extractFieldValue(row, fields, "category"))
		if catVal == "" {
			catVal = extractSemanticCategory(row)
		}

		// 若 dateAdded 不是标准 YYYY-MM-DD（如 U2 抓成了带软连字符的相对时间），从行内 <time title="..."> 恢复标准时间
		if !reStdDatePrefix.MatchString(dateAdded) {
			if stdDate, relText := extractSemanticRowDate(row); stdDate != "" {
				if dateElapsed == "" {
					if dateAdded != "" {
						dateElapsed = dateAdded
					} else {
						dateElapsed = relText
					}
				}
				dateAdded = stdDate
			}
		}

		dlFactor := evalCaseFactor(row, fields["downloadvolumefactor"], 1.0)
		ulFactor := evalCaseFactor(row, fields["uploadvolumefactor"], 1.0)
		if dlFactor == 1.0 && ulFactor == 1.0 {
			if sDL, sUL, ok := detectSemanticVolumeFactor(row); ok {
				dlFactor = sDL
				ulFactor = sUL
			}
		}
		freeDateDiff := extractSemanticPromoRemaining(row)
		hr := false
		if hrCfg, ok := fields["hr"]; ok && hrCfg.Selector != "" {
			hr = len(queryAllCSS(row, hrCfg.Selector)) > 0
		}

		sizeBytes := ParseFileSizeBytes(sizeStr)
		seeders := parseFirstInt(seedersStr)
		peers := parseFirstInt(leechersStr)
		grabs := parseFirstInt(grabsStr)
		// 针对 10~11 列现代 NexusPHP 站点（如观众/春天等带进度列、管理列），若默认选择器错位导致 size 不含单位或 <1KB，
		// 自动以语义类或严格体积正则定位真实 size 列作为锚点，精确定位 pubdate / size / seeders / peers / grabs。
		if !reStrictFileSize.MatchString(sizeStr) || sizeBytes < 1024 {
			if mSize, mSeed, mPeer, mGrab, mDate, ok := resolveNexusRowMetrics(row); ok {
				sizeBytes = mSize
				seeders = mSeed
				peers = mPeer
				grabs = mGrab
				if mDate != "" {
					dateAdded = mDate
					dateElapsed = ""
				}
			}
		}

		info := domain.TorrentInfo{
			SiteID:               s.site.Runtime.ID,
			SiteName:             firstNonEmpty(s.site.Runtime.Name, s.site.Def.Name),
			SiteDomain:           s.site.Def.Domain,
			SiteCookie:           s.site.Runtime.Cookie,
			SiteUA:               s.site.Runtime.UA,
			SiteProxy:            s.site.Runtime.Proxy,
			SitePublic:           s.site.Runtime.Public || s.site.Def.Public,
			SiteDownloader:       s.site.Runtime.Downloader,
			SiteOrder:            s.site.Runtime.Pri,
			Title:                title,
			Description:          cleanDescription(desc, title),
			Enclosure:            resolveRelURL(baseURL, download),
			PageURL:              resolveRelURL(baseURL, details),
			Size:                 sizeBytes,
			Seeders:              seeders,
			Peers:                peers,
			Grabs:                grabs,
			PubDate:              dateAdded,
			DateElapsed:          dateElapsed,
			FreeDateDiff:         freeDateDiff,
			DownloadVolumeFactor: dlFactor,
			UploadVolumeFactor:   ulFactor,
			Freeleech:            formatVolumeFactorLabel(dlFactor, ulFactor),
			HitAndRun:            hr,
			Labels:               labels,
			Category:             catVal,
			IMDBID:               imdb,
		}
		out = append(out, info)
	}
	return out, nil
}

func extractFieldValue(root *html.Node, fields map[string]FieldConfig, key string) string {
	cfg, ok := fields[key]
	if !ok {
		return ""
	}
	var val string
	sel := firstNonEmpty(cfg.Selector, cfg.Selectors)
	if sel != "" {
		matched := queryAllCSS(root, sel)
		if len(matched) > 0 {
			n := matched[0]
			if cfg.Attribute != "" {
				val = getAttr(n, cfg.Attribute)
			} else {
				val = nodeText(n)
			}
		}
	} else if cfg.Text != "" {
		// 支持 pongo2 字段模板渲染（例如 "{{ fields.title_default }} {{ fields.title_optional }}"）
		ctxFields := pongo2.Context{}
		for fk := range fields {
			if fk == key {
				continue
			}
			if strings.Contains(cfg.Text, fk) {
				ctxFields[fk] = extractFieldValue(root, fields, fk)
			}
		}
		if tpl, err := pongo2.FromString(cfg.Text); err == nil {
			if rendered, rerr := tpl.Execute(pongo2.Context{"fields": ctxFields}); rerr == nil {
				val = rendered
			}
		}
	}

	if val == "" && cfg.Default != nil {
		val = fmt.Sprintf("%v", cfg.Default)
	}
	return applyFieldFilters(val, cfg.Filters)
}

var spiderFieldRegexCache sync.Map

func compileSpiderFieldRegex(pat string) (*regexp.Regexp, bool) {
	if cached, ok := spiderFieldRegexCache.Load(pat); ok {
		re, ok2 := cached.(*regexp.Regexp)
		return re, ok2 && re != nil
	}
	re, err := regexp.Compile(pat)
	if err != nil {
		return nil, false
	}
	spiderFieldRegexCache.Store(pat, re)
	return re, true
}

func applyFieldFilters(val string, filters []FieldFilterConfig) string {
	cur := strings.TrimSpace(val)
	for _, f := range filters {
		switch strings.ToLower(strings.TrimSpace(f.Name)) {
		case "re_search":
			args, ok := f.Args.([]any)
			if !ok || len(args) == 0 {
				continue
			}
			pat := fmt.Sprintf("%v", args[0])
			grp := 0
			if len(args) >= 2 {
				if g, err := strconv.Atoi(fmt.Sprintf("%v", args[1])); err == nil {
					grp = g
				}
			}
			if re, ok := compileSpiderFieldRegex(pat); ok {
				m := re.FindStringSubmatch(cur)
				if grp >= 0 && grp < len(m) {
					cur = m[grp]
				}
			}
		case "querystring":
			paramName := fmt.Sprintf("%v", f.Args)
			if u, err := url.Parse(cur); err == nil {
				cur = u.Query().Get(paramName)
			}
		case "replace":
			if args, ok := f.Args.([]any); ok && len(args) >= 2 {
				cur = strings.ReplaceAll(cur, fmt.Sprintf("%v", args[0]), fmt.Sprintf("%v", args[1]))
			}
		case "split":
			if args, ok := f.Args.([]any); ok && len(args) >= 2 {
				parts := strings.Split(cur, fmt.Sprintf("%v", args[0]))
				if idx, err := strconv.Atoi(fmt.Sprintf("%v", args[1])); err == nil && idx >= 0 && idx < len(parts) {
					cur = parts[idx]
				}
			}
		case "prepend":
			cur = fmt.Sprintf("%v", f.Args) + cur
		case "append":
			cur = cur + fmt.Sprintf("%v", f.Args)
		case "tolower":
			cur = strings.ToLower(cur)
		case "toupper":
			cur = strings.ToUpper(cur)
		}
	}
	return strings.TrimSpace(cur)
}

func evalCaseFactor(row *html.Node, cfg FieldConfig, defVal float64) float64 {
	if len(cfg.Case) == 0 {
		return defVal
	}
	fallback := defVal
	for sel, rawVal := range cfg.Case {
		fVal := toFloat64(rawVal, defVal)
		if sel == "*" {
			fallback = fVal
			continue
		}
		if len(queryAllCSS(row, sel)) > 0 {
			return fVal
		}
	}
	return fallback
}

func toFloat64(v any, def float64) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case int64:
		return float64(x)
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(x), 64); err == nil {
			return f
		}
	}
	return def
}

// ParseFileSizeBytes 将 "12.5 GB" / "4.2 GiB" / "800 MB" 转换为字节数。
func ParseFileSizeBytes(raw string) int64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0
	}
	m := reFileSizeNum.FindStringSubmatch(s)
	if len(m) < 2 {
		return 0
	}
	numStr := strings.ReplaceAll(m[1], ",", "")
	val, err := strconv.ParseFloat(numStr, 64)
	if err != nil || math.IsNaN(val) || val < 0 {
		return 0
	}
	unit := strings.ToLower(strings.TrimSpace(m[2]))
	switch unit {
	case "tb", "tib":
		return int64(val * 1024 * 1024 * 1024 * 1024)
	case "gb", "gib":
		return int64(val * 1024 * 1024 * 1024)
	case "mb", "mib":
		return int64(val * 1024 * 1024)
	case "kb", "kib":
		return int64(val * 1024)
	default:
		return int64(val)
	}
}

func parseFirstInt(raw string) int {
	s := strings.ReplaceAll(strings.TrimSpace(raw), ",", "")
	m := reFirstInt.FindString(s)
	if m == "" {
		return 0
	}
	v, _ := strconv.Atoi(m)
	return v
}

func formatVolumeFactorLabel(dl, ul float64) string {
	switch {
	case dl == 0 && ul >= 2:
		return "2X免费"
	case dl == 0:
		return "免费"
	case dl == 0.5 && ul >= 2:
		return "2X50%"
	case dl == 0.5:
		return "50%"
	case dl == 0.3:
		return "30%"
	case ul >= 2:
		return "2X"
	default:
		return "普通"
	}
}

func looksLikeLoginRedirect(htmlBody string) bool {
	lower := strings.ToLower(htmlBody)
	return (strings.Contains(lower, `action="takelogin.php"`) ||
		strings.Contains(lower, `name="username"`) && strings.Contains(lower, `name="password"`)) &&
		!strings.Contains(lower, "torrents.php")
}

var (
	reNexusPromoCountdown = regexp.MustCompile(`(?i)(?:(?:2x\s*)?(?:free|50%|30%)\s+)?(?:剩余时间|剩餘時間|限时|限時)\s*[:：]?\s*(?:\d+\s*[年月周週天日时時分秒dhms]+\s*)+`)
	reTrailingEllipsis    = regexp.MustCompile(`(?:\.{2,}|…+)\s*$`)
)

// LooksTruncatedSubtitle 判断站点列表页返回的副标题是否被服务端硬截断（末尾带 ".." / "..." / "…"）。
func LooksTruncatedSubtitle(desc string) bool {
	d := strings.TrimSpace(desc)
	if d == "" {
		return false
	}
	return reTrailingEllipsis.MatchString(d)
}

// ExtractDetailPageSubtitle 从 NexusPHP 详情页 (details.php) HTML 中提取未被列表页截断的完整副标题。
func ExtractDetailPageSubtitle(htmlBody string) string {
	if strings.TrimSpace(htmlBody) == "" {
		return ""
	}
	doc, err := html.Parse(strings.NewReader(htmlBody))
	if err != nil {
		return ""
	}
	// 1. 标准 NexusPHP 详情页表格：<tr><td class="rowhead">副标题</td><td class="rowfollow">...</td></tr>
	for _, tr := range queryAllCSS(doc, "tr") {
		var cells []*html.Node
		for c := tr.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.ElementNode && (strings.EqualFold(c.Data, "td") || strings.EqualFold(c.Data, "th")) {
				cells = append(cells, c)
			}
		}
		if len(cells) < 2 {
			continue
		}
		head := strings.TrimSpace(strings.TrimRight(nodeText(cells[0]), ":："))
		headLow := strings.ToLower(head)
		if head == "副标题" || head == "副標題" || headLow == "small description" || headLow == "subtitle" {
			val := normalizeInlineWhitespace(nodeText(cells[1]))
			if val != "" {
				return val
			}
		}
	}
	// 2. 现代卡片皮肤兜底（div/span/p class 含 subtitle）
	for _, sel := range []string{`div[class*="subtitle"]`, `span[class*="subtitle"]`, `p[class*="subtitle"]`, `h2[class*="subtitle"]`} {
		for _, el := range queryAllCSS(doc, sel) {
			if t := strings.TrimSpace(getAttr(el, "title")); len([]rune(t)) >= 4 {
				return normalizeInlineWhitespace(t)
			}
			if val := normalizeInlineWhitespace(nodeText(el)); len([]rune(val)) >= 4 {
				return val
			}
		}
	}
	return ""
}

// extractNexusSemanticSubtitleAndLabels 从 NexusPHP 种子行语义定位标题单元格（自动跳过封面缩略图 td.embedded），
// 精准剥离详情标题链接（无论可见文本是否被截断为 `...`）、促销倒计时与下载图标后提取干净副标题及标签列表。
func extractNexusSemanticSubtitleAndLabels(row *html.Node, title string) (string, []string) {
	if row == nil {
		return "", nil
	}
	// 1. 定位真正的标题 td.embedded：优先选择包含 details.php 详情链接的单元格，跳过前置缩略图/图标列
	var titleCell *html.Node
	embeddedCells := queryAllCSS(row, "table.torrentname td.embedded")
	if len(embeddedCells) == 0 {
		embeddedCells = queryAllCSS(row, "td.embedded")
	}
	for _, td := range embeddedCells {
		if len(queryAllCSS(td, `a[href*="details.php"]`)) > 0 || len(queryAllCSS(td, `a[href*="/t/"]`)) > 0 {
			titleCell = td
			break
		}
	}
	if titleCell == nil {
		for _, td := range embeddedCells {
			if strings.TrimSpace(nodeText(td)) != "" {
				titleCell = td
				break
			}
		}
	}
	if titleCell == nil {
		return "", nil
	}

	// 2. 自动采集单元格内的站点标签（如 官方 / 国语 / 中字 / 禁转 / DIY）
	var labels []string
	seenLabel := make(map[string]struct{})
	for _, lbl := range queryAllCSS(titleCell, `span[class*="tag"], span[class*="label"], a[class*="tag"], a[class*="label"]`) {
		txt := strings.TrimSpace(nodeText(lbl))
		if txt == "" || len([]rune(txt)) > 16 || txt == title {
			continue
		}
		if strings.Contains(txt, "剩余时间") || strings.Contains(txt, "剩餘時間") {
			continue
		}
		if _, dup := seenLabel[txt]; !dup {
			seenLabel[txt] = struct{}{}
			labels = append(labels, txt)
		}
	}

	// 3. 专门处理春天等现代 NexusPHP 的 `<div class="torrent-smalldescr">`：跳过标签与图标子元素，提取真正副标题文本
	if smallDescrs := queryAllCSS(titleCell, `div.torrent-smalldescr`); len(smallDescrs) > 0 {
		sd := smallDescrs[0]
		var sdBuf strings.Builder
		for c := sd.FirstChild; c != nil; c = c.NextSibling {
			if c.Type == html.TextNode {
				sdBuf.WriteString(c.Data)
				continue
			}
			if c.Type != html.ElementNode {
				continue
			}
			cTag := strings.ToLower(c.Data)
			cCls := strings.ToLower(getAttr(c, "class"))
			if cTag == "a" || strings.Contains(cCls, "tag") || strings.Contains(cCls, "label") || strings.Contains(cCls, "icon") {
				continue
			}
			attrTitle := strings.TrimSpace(getAttr(c, "title"))
			visText := strings.TrimSpace(nodeText(c))
			chosen := visText
			if attrTitle != "" && len([]rune(attrTitle)) > len([]rune(visText)) && attrTitle != title {
				chosen = attrTitle
			}
			if chosen != "" && chosen != title {
				sdBuf.WriteByte(' ')
				sdBuf.WriteString(chosen)
			}
		}
		if cleaned := normalizeInlineWhitespace(sdBuf.String()); cleaned != "" && cleaned != title {
			return cleaned, labels
		}
	}

	// 3b. 若存在显式副标题节点（font.subtitle / div.torrent-subtitle / span.subtitle 等），优先取完整 title 属性或文本
	for _, sel := range []string{`font.subtitle`, `div.torrent-subtitle`, `span.torrent-subtitle`, `div.subtitle`, `span.subtitle`, `p.subtitle`, `div[class*="subtitle"]`, `span[class*="subtitle"]`} {
		for _, el := range queryAllCSS(titleCell, sel) {
			attrTitle := strings.TrimSpace(getAttr(el, "title"))
			visText := strings.TrimSpace(nodeText(el))
			chosen := visText
			if attrTitle != "" && len([]rune(attrTitle)) > len([]rune(visText)) && attrTitle != title {
				chosen = attrTitle
			}
			if chosen != "" && chosen != title {
				return chosen, labels
			}
		}
	}

	// 4. DOM 精准剥离：跳过 details.php 主标题锚点、下载/收藏图标链接、促销倒计时节点与已采集的站点标签节点，保留干净副标题
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(cur *html.Node) {
		if cur == nil {
			return
		}
		if cur.Type == html.ElementNode {
			tag := strings.ToLower(cur.Data)
			if tag == "script" || tag == "style" || tag == "img" || tag == "svg" {
				return
			}
			if tag == "br" {
				b.WriteByte('\n')
				return
			}
			cls := strings.ToLower(getAttr(cur, "class"))
			if strings.Contains(cls, "pro_") ||
				strings.Contains(cls, "torrent-pro") ||
				strings.Contains(cls, "sticky") ||
				strings.Contains(cls, "countdown") ||
				strings.Contains(cls, "torrent-tag") ||
				strings.Contains(cls, "torrent-icon") {
				return
			}
			if (tag == "span" || tag == "a") && (strings.Contains(cls, "tag") || strings.Contains(cls, "label")) {
				txt := strings.TrimSpace(nodeText(cur))
				if txt == "" || len([]rune(txt)) <= 16 {
					return
				}
			}
			if tag == "a" {
				href := strings.ToLower(strings.TrimSpace(getAttr(cur, "href")))
				// 详情页主标题链接（含截断可见文本 `...S01E1..`）、下载链接、收藏/书签/评论图标链接全部跳过
				if strings.Contains(href, "details.php") ||
					strings.Contains(href, "download.php") ||
					strings.Contains(href, "bookmark") ||
					strings.Contains(href, "comment") ||
					strings.Contains(href, "/t/") {
					return
				}
			}
			if tag == "span" || tag == "font" || tag == "div" {
				txt := strings.TrimSpace(nodeText(cur))
				if txt != "" && (strings.Contains(txt, "剩余时间") || strings.Contains(txt, "剩餘時間") || strings.HasPrefix(txt, "(限时") || strings.HasPrefix(txt, "(限時")) && len([]rune(txt)) <= 36 {
					return
				}
			}
			if tag == "div" || tag == "p" {
				b.WriteByte('\n')
			} else if tag == "span" || tag == "font" || tag == "a" || tag == "b" || tag == "strong" || tag == "em" {
				b.WriteByte(' ')
			}
		} else if cur.Type == html.TextNode {
			b.WriteString(cur.Data)
		}
		for c := cur.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if cur.Type == html.ElementNode {
			tag := strings.ToLower(cur.Data)
			if tag == "div" || tag == "p" {
				b.WriteByte('\n')
			} else if tag == "span" || tag == "font" || tag == "a" || tag == "b" || tag == "strong" || tag == "em" {
				b.WriteByte(' ')
			}
		}
	}
	walk(titleCell)
	return strings.TrimSpace(b.String()), labels
}

// stripInvisibleChars 清除网页文本中的软连字符（&shy; / \u00ad）、零宽空格（\u200b）与首尾空白。
func stripInvisibleChars(s string) string {
	if s == "" {
		return ""
	}
	r := strings.NewReplacer("\u00ad", "", "\u200b", "", "\u200c", "", "\u200d", "", "\ufeff", "")
	return normalizeInlineWhitespace(r.Replace(s))
}

// sanitizeLabelsAndDescPrefix 去除被外层容器拼合出来的复合假标签（如观众站 "官方中字官字组DIY"），
// 并剥离粘连在副标题开头的重复标签前缀，使副标题与标签清晰分离。
func sanitizeLabelsAndDescPrefix(rawLabels []string, desc string) ([]string, string) {
	if len(rawLabels) == 0 {
		return rawLabels, desc
	}
	// 1. 清洗去重
	cleaned := make([]string, 0, len(rawLabels))
	seen := make(map[string]struct{}, len(rawLabels))
	for _, lb := range rawLabels {
		t := stripInvisibleChars(lb)
		if t == "" {
			continue
		}
		k := strings.ToLower(t)
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		cleaned = append(cleaned, t)
	}
	// 2. 剔除由其他原子标签无缝拼接而成的容器假标签（例如 "官方中字官字组DIY" 由 "官方"+"中字"+"官字组"+"DIY" 组成）
	atomic := make([]string, 0, len(cleaned))
	for _, cand := range cleaned {
		rem := cand
		matchedCount := 0
		for _, other := range cleaned {
			if other == cand || len(other) >= len(cand) {
				continue
			}
			if strings.Contains(rem, other) {
				rem = strings.ReplaceAll(rem, other, "")
				matchedCount++
			}
		}
		if matchedCount >= 2 && strings.TrimSpace(rem) == "" {
			continue
		}
		atomic = append(atomic, cand)
	}
	// 3. 剥离粘在 desc 开头的前置标签（如 "官方中字官字组DIY寄宿学校..." -> "寄宿学校..."）
	d := stripInvisibleChars(desc)
	if d != "" && len(cleaned) > 0 {
		// 先尝试剔除复合串联前缀，再循环剥离原子标签前缀
		for _, comp := range cleaned {
			if len(comp) > 0 && strings.HasPrefix(d, comp) && len(d) > len(comp) {
				d = strings.TrimSpace(strings.TrimPrefix(d, comp))
			}
		}
		for {
			stripped := false
			for _, lb := range atomic {
				if len(lb) > 0 && strings.HasPrefix(d, lb) && len(d) > len(lb) {
					d = strings.TrimSpace(strings.TrimPrefix(d, lb))
					stripped = true
				}
			}
			if !stripped {
				break
			}
		}
	}
	return atomic, d
}

// extractSemanticRowDate 从种子行内提取 <time title="YYYY-MM-DD ..."> 或标准日期属性，补全 U2 等仅输出相对时间的站点。
func extractSemanticRowDate(row *html.Node) (stdDate, relText string) {
	if row == nil {
		return "", ""
	}
	for _, el := range queryAllCSS(row, `time[title], span[title]`) {
		tv := stripInvisibleChars(getAttr(el, "title"))
		if reStdDatePrefix.MatchString(tv) {
			return tv, stripInvisibleChars(nodeText(el))
		}
	}
	return "", ""
}

// extractSemanticCategory 从种子行首分类列自动提取分类名（如 U2 的 BDRip/BDMV、春天的 Movies(电影)）。
func extractSemanticCategory(row *html.Node) string {
	if row == nil {
		return ""
	}
	for _, a := range queryAllCSS(row, `td a[href*="cat="]`) {
		if txt := stripInvisibleChars(nodeText(a)); txt != "" && len([]rune(txt)) <= 24 {
			return txt
		}
		for _, img := range queryAllCSS(a, `img[alt], img[title]`) {
			if alt := stripInvisibleChars(firstNonEmpty(getAttr(img, "alt"), getAttr(img, "title"))); alt != "" && len([]rune(alt)) <= 32 {
				return alt
			}
		}
	}
	return ""
}

// detectSemanticVolumeFactor 针对现代 NexusPHP（如春天 torrent-pro-*）与 U2（span.halfdown/free/twoupfree 等）提供精准促销因子兜底识别。
func detectSemanticVolumeFactor(row *html.Node) (dl, ul float64, ok bool) {
	if row == nil {
		return 1.0, 1.0, false
	}
	// 1. 现代 NexusPHP 促销徽章类（春天 springsunday 等）
	for _, el := range queryAllCSS(row, `[class*="torrent-pro-"], img[class*="pro_"], span[class*="pro_"]`) {
		cls := " " + strings.ToLower(getAttr(el, "class")) + " "
		switch {
		case strings.Contains(cls, "torrent-pro-twoupfree") || strings.Contains(cls, "pro_free2up"):
			return 0.0, 2.0, true
		case strings.Contains(cls, "torrent-pro-free") || strings.Contains(cls, "pro_free"):
			return 0.0, 1.0, true
		case strings.Contains(cls, "torrent-pro-twouphalfdown") || strings.Contains(cls, "pro_50pctdown2up"):
			return 0.5, 2.0, true
		case strings.Contains(cls, "torrent-pro-halfdown") || strings.Contains(cls, "pro_50pctdown"):
			return 0.5, 1.0, true
		case strings.Contains(cls, "torrent-pro-thirtypercent") || strings.Contains(cls, "pro_30pctdown"):
			return 0.3, 1.0, true
		case strings.Contains(cls, "torrent-pro-twoup") || strings.Contains(cls, "pro_2up"):
			return 1.0, 2.0, true
		}
	}
	// 2. U2 动漫花园等在 table.torrentname 内使用 <span class="free|twoupfree|halfdown|thirtypercent|twoup|twouphalfdown">
	for _, el := range queryAllCSS(row, `table.torrentname span`) {
		cls := strings.ToLower(strings.TrimSpace(getAttr(el, "class")))
		if cls == "" {
			continue
		}
		tokens := strings.Fields(cls)
		for _, tok := range tokens {
			switch tok {
			case "twoupfree", "free2up":
				return 0.0, 2.0, true
			case "free":
				return 0.0, 1.0, true
			case "twouphalfdown", "halfdown2up":
				return 0.5, 2.0, true
			case "halfdown":
				return 0.5, 1.0, true
			case "thirtypercent", "30pctdown":
				return 0.3, 1.0, true
			case "twoup":
				return 1.0, 2.0, true
			}
		}
	}
	return 1.0, 1.0, false
}

// extractSemanticPromoRemaining 提取种子行内的促销剩余限时文案（如春天 `(限时 19时17分)`）。
func extractSemanticPromoRemaining(row *html.Node) string {
	if row == nil {
		return ""
	}
	for _, el := range queryAllCSS(row, `div.torrent-title span, table.torrentname span`) {
		txt := stripInvisibleChars(nodeText(el))
		if txt == "" || len([]rune(txt)) > 48 {
			continue
		}
		if m := reInlineLimit.FindStringSubmatch(txt); len(m) >= 2 {
			return normalizeInlineWhitespace(m[1])
		}
	}
	return ""
}

func normalizeInlineWhitespace(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(strings.ReplaceAll(s, "\r", " "))), " ")
}

func stripTruncatedTitlePrefix(line, title string) string {
	l := strings.TrimSpace(line)
	t := strings.TrimSpace(title)
	if l == "" || t == "" {
		return l
	}
	if strings.HasPrefix(l, t) {
		return strings.TrimSpace(strings.TrimPrefix(l, t))
	}
	// 处理站端把可见标题截断为 `A Mortal's Journey ...S01E1..` 后拼在副标题行首的残留
	for _, sep := range []string{"...", "..", "…"} {
		idx := strings.Index(l, sep)
		if idx < 12 {
			continue
		}
		candPrefix := strings.TrimSpace(l[:idx])
		if len(candPrefix) < 12 || len(candPrefix) > len(t) {
			continue
		}
		if strings.EqualFold(t[:len(candPrefix)], candPrefix) {
			rest := strings.TrimSpace(l[idx+len(sep):])
			return rest
		}
	}
	return l
}

func cleanDescription(desc, title string) string {
	d := strings.TrimSpace(strings.ReplaceAll(desc, "\r", ""))
	if title != "" {
		d = stripTruncatedTitlePrefix(d, title)
	}
	lines := strings.Split(d, "\n")
	kept := make([]string, 0, len(lines))
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if title != "" {
			l = stripTruncatedTitlePrefix(l, title)
		}
		l = strings.TrimSpace(reNexusPromoCountdown.ReplaceAllString(l, " "))
		// 清理剥离倒计时后可能残留的空括号或纯符号
		l = strings.TrimSpace(strings.Trim(l, "()（）"))
		if l == "" || l == title {
			continue
		}
		// 跳过整行仅是主标题截断残片的情况（例如 `...S01E1..`）
		if title != "" && reTrailingEllipsis.MatchString(l) {
			bare := strings.TrimSpace(reTrailingEllipsis.ReplaceAllString(l, ""))
			if len(bare) >= 12 && len(bare) <= len(title) && strings.EqualFold(title[:len(bare)], bare) {
				continue
			}
		}
		kept = append(kept, l)
	}
	return normalizeInlineWhitespace(strings.Join(kept, " "))
}

func parseAllowedCats(cat string) map[string]struct{} {
	if strings.TrimSpace(cat) == "" {
		return nil
	}
	out := make(map[string]struct{})
	for _, part := range strings.Split(cat, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out[p] = struct{}{}
		}
	}
	return out
}

func joinSiteURL(base, rel string) string {
	if strings.HasPrefix(rel, "http://") || strings.HasPrefix(rel, "https://") {
		return rel
	}
	return strings.TrimRight(base, "/") + "/" + strings.TrimLeft(rel, "/")
}

func resolveRelURL(base, href string) string {
	h := strings.TrimSpace(href)
	if h == "" {
		return ""
	}
	if strings.HasPrefix(h, "http://") || strings.HasPrefix(h, "https://") || strings.HasPrefix(h, "magnet:") {
		return h
	}
	uBase, err := url.Parse(base)
	if err != nil {
		return joinSiteURL(base, h)
	}
	uRel, err := url.Parse(h)
	if err != nil {
		return joinSiteURL(base, h)
	}
	return uBase.ResolveReference(uRel).String()
}

// ---------- 纯 Go 轻量 CSS 选择器引擎（基于 golang.org/x/net/html，支持 :has/:contains/:nth-child） ----------

func queryAllCSS(root *html.Node, selectorGroup string) []*html.Node {
	if root == nil || strings.TrimSpace(selectorGroup) == "" {
		return nil
	}
	groups := splitTopLevel(selectorGroup, ',')
	var results []*html.Node
	seen := make(map[*html.Node]struct{})
	for _, grp := range groups {
		grp = strings.TrimSpace(grp)
		if grp == "" {
			continue
		}
		chain := parseSelectorChain(grp)
		if len(chain) == 0 {
			continue
		}
		walkElements(root, func(n *html.Node) {
			if n == root {
				return
			}
			if matchSelectorChain(n, root, chain) {
				if _, dup := seen[n]; !dup {
					seen[n] = struct{}{}
					results = append(results, n)
				}
			}
		})
	}
	return results
}

type selectorStep struct {
	combinator byte // ' ' (后代), '>' (子代), '+' (相邻兄弟)
	simple     simpleSelector
}

type attrCond struct {
	name string
	op   string // "", "=", "*=", "^=", "$="
	val  string
}

type simpleSelector struct {
	tag          string
	id           string
	classes      []string
	attrs        []attrCond
	nthChild     int
	nthLastChild int
	firstChild   bool
	lastChild    bool
	hasSub       []string
	containsText string
}

func parseSelectorChain(sel string) []selectorStep {
	tokens := tokenizeCombinators(sel)
	steps := make([]selectorStep, 0, len(tokens))
	comb := byte(' ')
	for _, tok := range tokens {
		if tok == ">" || tok == "+" {
			comb = tok[0]
			continue
		}
		steps = append(steps, selectorStep{
			combinator: comb,
			simple:     parseSimpleSelector(tok),
		})
		comb = ' '
	}
	return steps
}

func tokenizeCombinators(sel string) []string {
	var out []string
	var cur strings.Builder
	depthParen := 0
	depthBrack := 0
	var quote byte

	flush := func() {
		if s := strings.TrimSpace(cur.String()); s != "" {
			out = append(out, s)
		}
		cur.Reset()
	}

	for i := 0; i < len(sel); i++ {
		ch := sel[i]
		if quote != 0 {
			cur.WriteByte(ch)
			if ch == quote {
				quote = 0
			}
			continue
		}
		switch ch {
		case '"', '\'':
			quote = ch
			cur.WriteByte(ch)
		case '(':
			depthParen++
			cur.WriteByte(ch)
		case ')':
			if depthParen > 0 {
				depthParen--
			}
			cur.WriteByte(ch)
		case '[':
			depthBrack++
			cur.WriteByte(ch)
		case ']':
			if depthBrack > 0 {
				depthBrack--
			}
			cur.WriteByte(ch)
		case '>', '+':
			if depthParen == 0 && depthBrack == 0 {
				flush()
				out = append(out, string(ch))
			} else {
				cur.WriteByte(ch)
			}
		case ' ', '\t', '\n', '\r':
			if depthParen == 0 && depthBrack == 0 {
				flush()
			} else {
				cur.WriteByte(ch)
			}
		default:
			cur.WriteByte(ch)
		}
	}
	flush()
	return out
}

func parseSimpleSelector(raw string) simpleSelector {
	var s simpleSelector
	i := 0
	n := len(raw)
	for i < n {
		switch raw[i] {
		case '#':
			i++
			start := i
			for i < n && !isSimpleDelim(raw[i]) {
				i++
			}
			s.id = raw[start:i]
		case '.':
			i++
			start := i
			for i < n && !isSimpleDelim(raw[i]) {
				i++
			}
			if i > start {
				s.classes = append(s.classes, raw[start:i])
			}
		case '[':
			end := findClosing(raw, i, '[', ']')
			inner := strings.TrimSpace(raw[i+1 : end])
			s.attrs = append(s.attrs, parseAttrCond(inner))
			i = end + 1
		case ':':
			i++
			start := i
			for i < n && !isSimpleDelim(raw[i]) && raw[i] != '(' {
				i++
			}
			pseudo := strings.ToLower(raw[start:i])
			var arg string
			if i < n && raw[i] == '(' {
				end := findClosing(raw, i, '(', ')')
				arg = strings.TrimSpace(raw[i+1 : end])
				arg = strings.Trim(arg, `"'`)
				i = end + 1
			}
			switch pseudo {
			case "first-child":
				s.firstChild = true
			case "last-child":
				s.lastChild = true
			case "nth-child":
				s.nthChild, _ = strconv.Atoi(arg)
			case "nth-last-child":
				s.nthLastChild, _ = strconv.Atoi(arg)
			case "has":
				if arg != "" {
					s.hasSub = append(s.hasSub, arg)
				}
			case "contains":
				s.containsText = arg
			}
		default:
			start := i
			for i < n && !isSimpleDelim(raw[i]) {
				i++
			}
			tag := strings.ToLower(raw[start:i])
			if tag != "*" {
				s.tag = tag
			}
		}
	}
	return s
}

func isSimpleDelim(ch byte) bool {
	return ch == '#' || ch == '.' || ch == '[' || ch == ':'
}

func findClosing(s string, start int, openCh, closeCh byte) int {
	depth := 0
	var quote byte
	for i := start; i < len(s); i++ {
		ch := s[i]
		if quote != 0 {
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '"' || ch == '\'' {
			quote = ch
			continue
		}
		if ch == openCh {
			depth++
		} else if ch == closeCh {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return len(s) - 1
}

func parseAttrCond(inner string) attrCond {
	for _, op := range []string{"*=", "^=", "$=", "="} {
		if idx := strings.Index(inner, op); idx >= 0 {
			name := strings.ToLower(strings.TrimSpace(inner[:idx]))
			val := strings.TrimSpace(inner[idx+len(op):])
			val = strings.Trim(val, `"'`)
			return attrCond{name: name, op: op, val: val}
		}
	}
	return attrCond{name: strings.ToLower(strings.TrimSpace(inner))}
}

func splitTopLevel(s string, sep byte) []string {
	var out []string
	start := 0
	depthParen := 0
	depthBrack := 0
	var quote byte
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if quote != 0 {
			if ch == quote {
				quote = 0
			}
			continue
		}
		switch ch {
		case '"', '\'':
			quote = ch
		case '(':
			depthParen++
		case ')':
			if depthParen > 0 {
				depthParen--
			}
		case '[':
			depthBrack++
		case ']':
			if depthBrack > 0 {
				depthBrack--
			}
		default:
			if ch == sep && depthParen == 0 && depthBrack == 0 {
				out = append(out, s[start:i])
				start = i + 1
			}
		}
	}
	out = append(out, s[start:])
	return out
}

func matchSelectorChain(node, root *html.Node, chain []selectorStep) bool {
	return matchChainAt(node, root, chain, len(chain)-1)
}

func matchChainAt(node, root *html.Node, chain []selectorStep, idx int) bool {
	if node == nil || node.Type != html.ElementNode {
		return false
	}
	if !matchSimple(node, chain[idx].simple) {
		return false
	}
	if idx == 0 {
		return true
	}
	switch chain[idx].combinator {
	case '>':
		if node.Parent == nil || node.Parent == root {
			return false
		}
		return matchChainAt(node.Parent, root, chain, idx-1)
	case '+':
		prev := prevElementSibling(node)
		return matchChainAt(prev, root, chain, idx-1)
	default: // ' ' 后代匹配
		for p := node.Parent; p != nil && p != root; p = p.Parent {
			if matchChainAt(p, root, chain, idx-1) {
				return true
			}
		}
		return false
	}
}

func matchSimple(n *html.Node, s simpleSelector) bool {
	if s.tag != "" && !strings.EqualFold(n.Data, s.tag) {
		return false
	}
	if s.id != "" && getAttr(n, "id") != s.id {
		return false
	}
	if len(s.classes) > 0 {
		clsSet := strings.Fields(getAttr(n, "class"))
		for _, want := range s.classes {
			found := false
			for _, c := range clsSet {
				if c == want {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
	}
	for _, ac := range s.attrs {
		val, exists := lookupAttr(n, ac.name)
		if !exists {
			return false
		}
		switch ac.op {
		case "=":
			if val != ac.val {
				return false
			}
		case "*=":
			if !strings.Contains(val, ac.val) {
				return false
			}
		case "^=":
			if !strings.HasPrefix(val, ac.val) {
				return false
			}
		case "$=":
			if !strings.HasSuffix(val, ac.val) {
				return false
			}
		}
	}
	if s.firstChild || s.lastChild || s.nthChild > 0 || s.nthLastChild > 0 {
		pos, total := elementSiblingIndex(n)
		if s.firstChild && pos != 1 {
			return false
		}
		if s.lastChild && pos != total {
			return false
		}
		if s.nthChild > 0 && pos != s.nthChild {
			return false
		}
		if s.nthLastChild > 0 && (total-pos+1) != s.nthLastChild {
			return false
		}
	}
	if s.containsText != "" && !strings.Contains(nodeText(n), s.containsText) {
		return false
	}
	for _, sub := range s.hasSub {
		if len(queryAllCSS(n, sub)) == 0 {
			return false
		}
	}
	return true
}

func walkElements(n *html.Node, fn func(*html.Node)) {
	if n == nil {
		return
	}
	if n.Type == html.ElementNode {
		fn(n)
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		walkElements(c, fn)
	}
}

func prevElementSibling(n *html.Node) *html.Node {
	for s := n.PrevSibling; s != nil; s = s.PrevSibling {
		if s.Type == html.ElementNode {
			return s
		}
	}
	return nil
}

func elementSiblingIndex(n *html.Node) (pos, total int) {
	if n.Parent == nil {
		return 1, 1
	}
	for c := n.Parent.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode {
			total++
			if c == n {
				pos = total
			}
		}
	}
	return pos, total
}

func lookupAttr(n *html.Node, key string) (string, bool) {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val, true
		}
	}
	return "", false
}

func getAttr(n *html.Node, key string) string {
	v, _ := lookupAttr(n, key)
	return v
}

// resolveNexusRowMetrics 以直接子 <td> 中语义类或严格文件体积单元格为锚点，精确提取 size/seeders/peers/grabs/pubdate，
// 避免 8~11 列不同 NexusPHP 变体因 :nth-last-child 固定偏移导致体积、做种与发布时间错位。
func resolveNexusRowMetrics(row *html.Node) (sizeBytes int64, seeders, peers, grabs int, pubDate string, ok bool) {
	if row == nil {
		return 0, 0, 0, 0, "", false
	}
	var tds []*html.Node
	for c := row.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && strings.EqualFold(c.Data, "td") {
			tds = append(tds, c)
		}
	}
	if len(tds) < 6 {
		return 0, 0, 0, 0, "", false
	}

	sizeIdx := -1
	timeIdx := -1
	seedIdx := -1
	peerIdx := -1
	grabIdx := -1
	for i, td := range tds {
		cls := strings.ToLower(getAttr(td, "class"))
		if strings.Contains(cls, "torrent-size-cell") {
			sizeIdx = i
		} else if strings.Contains(cls, "torrent-time-cell") {
			timeIdx = i
		} else if strings.Contains(cls, "torrent-seeders-cell") {
			seedIdx = i
		} else if strings.Contains(cls, "torrent-leechers-cell") {
			peerIdx = i
		} else if strings.Contains(cls, "torrent-completed-cell") {
			grabIdx = i
		}
	}
	if sizeIdx < 0 {
		for i, td := range tds {
			if i < 2 {
				continue // 跳过图标列和标题列，防标题里带体积误匹配
			}
			txt := nodeText(td)
			if reStrictFileSize.MatchString(txt) {
				sizeIdx = i
				break
			}
		}
	}
	if sizeIdx < 0 {
		return 0, 0, 0, 0, "", false
	}
	sizeBytes = ParseFileSizeBytes(nodeText(tds[sizeIdx]))
	if timeIdx < 0 && sizeIdx-1 >= 2 {
		timeIdx = sizeIdx - 1
	}
	if seedIdx < 0 && sizeIdx+1 < len(tds) {
		seedIdx = sizeIdx + 1
	}
	if peerIdx < 0 && sizeIdx+2 < len(tds) {
		peerIdx = sizeIdx + 2
	}
	if grabIdx < 0 && sizeIdx+3 < len(tds) {
		grabIdx = sizeIdx + 3
	}
	if timeIdx >= 0 && timeIdx < len(tds) {
		// 优先读取 <time title="2026-12-13 12:01:30"> / <span title="2025-11-11 22:52:53"> 的完整时间戳，回退单元格文本
		for _, el := range queryAllCSS(tds[timeIdx], "time[title], span[title]") {
			if tv := stripInvisibleChars(getAttr(el, "title")); tv != "" {
				pubDate = tv
				break
			}
		}
		if pubDate == "" {
			pubDate = stripInvisibleChars(nodeText(tds[timeIdx]))
		}
	}
	if seedIdx >= 0 && seedIdx < len(tds) {
		seeders = parseFirstInt(nodeText(tds[seedIdx]))
	}
	if peerIdx >= 0 && peerIdx < len(tds) {
		peers = parseFirstInt(nodeText(tds[peerIdx]))
	}
	if grabIdx >= 0 && grabIdx < len(tds) {
		grabs = parseFirstInt(nodeText(tds[grabIdx]))
	}
	return sizeBytes, seeders, peers, grabs, pubDate, sizeBytes > 0
}

func nodeText(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(cur *html.Node) {
		if cur.Type == html.TextNode {
			b.WriteString(cur.Data)
		} else if cur.Type == html.ElementNode && strings.EqualFold(cur.Data, "br") {
			b.WriteByte(' ')
		}
		for c := cur.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return strings.TrimSpace(b.String())
}

// parseModernNexusFallbackRows 为现代重构皮肤站点（如 HHanclub Tailwind 卡片布局或异构 NexusPHP 表格）
// 提供无标准 table.torrentname 时的兜底结构化解析：以每条唯一种子详情链接为锚点向上寻找最小独立行容器。
func parseModernNexusFallbackRows(doc *html.Node, htmlBody string, site *ResolvedSite, baseURL string) []domain.TorrentInfo {
	if doc == nil || site == nil {
		return nil
	}
	hasModernDetails := strings.Contains(htmlBody, "details.php?id=")
	hasTTGRoutes := strings.Contains(htmlBody, "/t/") && strings.Contains(htmlBody, "/dl/")
	if !hasModernDetails && !hasTTGRoutes {
		return nil
	}

	var anchors []*html.Node
	if hasModernDetails {
		anchors = queryAllCSS(doc, `a[href*="details.php?id="]`)
	}
	if len(anchors) == 0 && hasTTGRoutes {
		anchors = queryAllCSS(doc, `a[href*="/t/"]`)
	}
	if len(anchors) == 0 {
		return nil
	}

	reDetailID := regexp.MustCompile(`(?:details\.php\?id=|/t/)(\d+)`)
	seenID := make(map[string]bool)
	seenContainer := make(map[*html.Node]bool)
	out := make([]domain.TorrentInfo, 0, len(anchors))

	for _, anchor := range anchors {
		href := strings.TrimSpace(getAttr(anchor, "href"))
		if href == "" {
			continue
		}
		m := reDetailID.FindStringSubmatch(href)
		if len(m) < 2 {
			continue
		}
		tid := m[1]
		if seenID[tid] {
			continue
		}

		row := findSmallestTorrentContainer(anchor, tid, reDetailID, hasModernDetails)
		if row == nil || seenContainer[row] {
			continue
		}
		dlHref := findFallbackDownloadHref(row, hasModernDetails)
		if dlHref == "" {
			continue
		}

		title := extractFallbackAnchorTitle(anchor, row)
		if site.Def.Domain == "totheglory.im" && strings.Contains(title, "{@}") {
			title = strings.ReplaceAll(title, "{@}", "@")
		}
		if title == "" {
			continue
		}

		seenID[tid] = true
		seenContainer[row] = true

		desc := extractFallbackDescription(row, anchor, title)
		var sizeBytes int64
		var seeders, peers, grabs int
		var pubDate string

		if strings.EqualFold(row.Data, "tr") {
			if sz, sd, pr, gr, pd, ok := resolveNexusRowMetrics(row); ok {
				sizeBytes, seeders, peers, grabs, pubDate = sz, sd, pr, gr, pd
			}
		}
		if sizeBytes <= 0 {
			sizeBytes, seeders, peers, grabs, pubDate = extractModernDivMetrics(row, anchor)
		}

		dlFactor, ulFactor := detectFallbackPromoFactors(row)
		var labels []string
		for _, lbl := range queryAllCSS(row, `span[class*="tag"], span[class*="label"], div[class*="tag"], a[class*="tag"]`) {
			if txt := strings.TrimSpace(nodeText(lbl)); txt != "" && len([]rune(txt)) <= 18 && txt != title {
				labels = append(labels, txt)
			}
		}

		var imdb string
		for _, ia := range queryAllCSS(row, `a[href*="imdb.com/title/tt"]`) {
			if im := regexp.MustCompile(`tt\d+`).FindString(getAttr(ia, "href")); im != "" {
				imdb = im
				break
			}
		}

		item := domain.TorrentInfo{
			SiteID:               site.Runtime.ID,
			SiteName:             firstNonEmpty(site.Runtime.Name, site.Def.Name),
			SiteDomain:           firstNonEmpty(site.Runtime.Domain, site.Def.Domain),
			SiteCookie:           site.Runtime.Cookie,
			SiteUA:               site.Runtime.UA,
			SiteProxy:            site.Runtime.Proxy,
			SitePublic:           site.Runtime.Public || site.Def.Public,
			SiteDownloader:       site.Runtime.Downloader,
			SiteOrder:            site.Runtime.Pri,
			Title:                title,
			Description:          cleanDescription(desc, title),
			IMDBID:               imdb,
			Enclosure:            resolveRelURL(baseURL, dlHref),
			PageURL:              resolveRelURL(baseURL, href),
			Size:                 sizeBytes,
			Seeders:              seeders,
			Peers:                peers,
			Grabs:                grabs,
			PubDate:              pubDate,
			DownloadVolumeFactor: dlFactor,
			UploadVolumeFactor:   ulFactor,
			Freeleech:            formatVolumeFactorLabel(dlFactor, ulFactor),
			Labels:               labels,
			Category:             catTextFromFallbackRow(row),
		}
		out = append(out, item)
	}
	return out
}

func findSmallestTorrentContainer(anchor *html.Node, tid string, reDetailID *regexp.Regexp, modernNexus bool) *html.Node {
	var best *html.Node
	cur := anchor.Parent
	for depth := 0; cur != nil && depth < 7; depth++ {
		if cur.Type == html.ElementNode && (strings.EqualFold(cur.Data, "tr") || strings.EqualFold(cur.Data, "div") || strings.EqualFold(cur.Data, "li")) {
			// 确保不会跨到包含其它不同种子详情页的外层列表容器中
			if countDistinctTorrentIDs(cur, reDetailID) > 1 {
				break
			}
			if findFallbackDownloadHref(cur, modernNexus) != "" {
				best = cur
				if strings.EqualFold(cur.Data, "tr") {
					return cur
				}
			}
		}
		cur = cur.Parent
	}
	return best
}

func countDistinctTorrentIDs(n *html.Node, reDetailID *regexp.Regexp) int {
	ids := make(map[string]bool)
	for _, a := range queryAllCSS(n, `a[href*="details.php?id="], a[href*="/t/"]`) {
		if m := reDetailID.FindStringSubmatch(getAttr(a, "href")); len(m) >= 2 {
			ids[m[1]] = true
			if len(ids) > 1 {
				return len(ids)
			}
		}
	}
	return len(ids)
}

func findFallbackDownloadHref(row *html.Node, modernNexus bool) string {
	sel := `a[href*="download.php?id="]`
	if !modernNexus {
		sel = `a[href*="/dl/"], a.dl_a, a[href*="download.php?id="]`
	}
	for _, a := range queryAllCSS(row, sel) {
		if href := strings.TrimSpace(getAttr(a, "href")); href != "" {
			return href
		}
	}
	return ""
}

func extractFallbackAnchorTitle(anchor, row *html.Node) string {
	if t := strings.TrimSpace(getAttr(anchor, "title")); t != "" {
		return t
	}
	if bNodes := queryAllCSS(anchor, "b"); len(bNodes) > 0 {
		if t := strings.TrimSpace(nodeText(bNodes[0])); t != "" {
			return t
		}
	}
	if t := strings.TrimSpace(nodeText(anchor)); t != "" {
		return t
	}
	for _, h := range queryAllCSS(row, `[title]`) {
		if t := strings.TrimSpace(getAttr(h, "title")); len([]rune(t)) >= 4 {
			return t
		}
	}
	return ""
}

func extractFallbackDescription(row, anchor *html.Node, title string) string {
	for _, sel := range []string{`div[class*="subtitle"]`, `span[class*="subtitle"]`, `p[class*="subtitle"]`, `div.name_left span`, `td.embedded`} {
		for _, el := range queryAllCSS(row, sel) {
			txt := strings.TrimSpace(nodeText(el))
			if txt != "" && txt != title {
				return txt
			}
		}
	}
	// 退回到与详情链接直接同父级的兄弟 span/div
	if anchor.Parent != nil {
		for c := anchor.Parent.FirstChild; c != nil; c = c.NextSibling {
			if c == anchor || c.Type != html.ElementNode {
				continue
			}
			txt := strings.TrimSpace(nodeText(c))
			if txt != "" && txt != title && !reStrictFileSize.MatchString(txt) && len([]rune(txt)) >= 2 {
				return txt
			}
		}
	}
	return ""
}

func extractModernDivMetrics(row, anchor *html.Node) (sizeBytes int64, seeders, peers, grabs int, pubDate string) {
	reDate := regexp.MustCompile(`^\d{4}-\d{2}-\d{2}`)
	var intCandidates []int
	var walk func(*html.Node)
	walk = func(cur *html.Node) {
		if cur == anchor {
			return
		}
		if cur.Type == html.ElementNode {
			if tv := strings.TrimSpace(getAttr(cur, "title")); tv != "" && reDate.MatchString(tv) && pubDate == "" {
				pubDate = tv
			}
			cls := strings.ToLower(getAttr(cur, "class"))
			txt := strings.TrimSpace(nodeText(cur))
			if cur.FirstChild != nil && cur.FirstChild == cur.LastChild && cur.FirstChild.Type == html.TextNode {
				if sizeBytes <= 0 && reStrictFileSize.MatchString(txt) {
					sizeBytes = ParseFileSizeBytes(txt)
				} else if v, err := strconv.Atoi(strings.ReplaceAll(txt, ",", "")); err == nil && v >= 0 {
					switch {
					case strings.Contains(cls, "seed"):
						seeders = v
					case strings.Contains(cls, "leech"), strings.Contains(cls, "peer"):
						peers = v
					case strings.Contains(cls, "snatch"), strings.Contains(cls, "grab"), strings.Contains(cls, "complet"):
						grabs = v
					default:
						intCandidates = append(intCandidates, v)
					}
				}
			}
		}
		for c := cur.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(row)
	if seeders == 0 && len(intCandidates) > 0 {
		// 常见顺序: 做种 / 下载 / 完成
		seeders = intCandidates[0]
		if len(intCandidates) > 1 && peers == 0 {
			peers = intCandidates[1]
		}
		if len(intCandidates) > 2 && grabs == 0 {
			grabs = intCandidates[2]
		}
	}
	return sizeBytes, seeders, peers, grabs, pubDate
}

func detectFallbackPromoFactors(row *html.Node) (dlFactor, ulFactor float64) {
	dlFactor, ulFactor = 1.0, 1.0
	htmlLow := strings.ToLower(renderNodeHTML(row))
	switch {
	case strings.Contains(htmlLow, "pro_free2up") || strings.Contains(htmlLow, "2xfree") || strings.Contains(htmlLow, "2x free"):
		dlFactor, ulFactor = 0.0, 2.0
	case strings.Contains(htmlLow, "pro_free") || strings.Contains(htmlLow, "freeleech") || strings.Contains(htmlLow, ">free<"):
		dlFactor = 0.0
	case strings.Contains(htmlLow, "pro_50pctdown") || strings.Contains(htmlLow, "50%"):
		dlFactor = 0.5
	case strings.Contains(htmlLow, "pro_30pctdown") || strings.Contains(htmlLow, "30%"):
		dlFactor = 0.3
	}
	if strings.Contains(htmlLow, "pro_2up") || strings.Contains(htmlLow, "2x") {
		ulFactor = 2.0
	}
	return dlFactor, ulFactor
}

func renderNodeHTML(n *html.Node) string {
	var b strings.Builder
	_ = html.Render(&b, n)
	return b.String()
}

func catTextFromFallbackRow(row *html.Node) string {
	for _, img := range queryAllCSS(row, `img[alt], img[title]`) {
		if alt := strings.TrimSpace(firstNonEmpty(getAttr(img, "alt"), getAttr(img, "title"))); alt != "" {
			return alt
		}
	}
	return ""
}
