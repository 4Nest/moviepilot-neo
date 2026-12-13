package indexer

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// All24SiteSchemas 列出完整 24 套站点用户数据解析框架标识（严格对齐 moviepilot-neo SiteSchema）。
var All24SiteSchemas = []string{
	"DiscuzX",
	"Gazelle",
	"IPTorrents",
	"NexusPhp",
	"NexusProject",
	"NexusRabbit",
	"NexusHhanclub",
	"NexusAudiences",
	"Small Horse",
	"Unit3d",
	"TorrentLeech",
	"FileList",
	"TNode",
	"MTorrent",
	"Yema",
	"HDDolby",
	"Zhixing",
	"Bitpt",
	"RousiPro",
	"SunnyPT",
	"HDArea",
	"Piggo",
	"FluxTorrent",
	"ColaPT",
}

// SiteUserData 对应存量 siteuserdata 表与前端展示投影。
type SiteUserData struct {
	Domain         string      `json:"domain"`
	SiteName       string      `json:"name,omitempty"`
	Schema         string      `json:"schema,omitempty"`
	Username       string      `json:"username"`
	UserID         string      `json:"userid"`
	UserLevel      string      `json:"user_level"`
	JoinAt         string      `json:"join_at"`
	Bonus          float64     `json:"bonus"`
	Upload         int64       `json:"upload"`
	Download       int64       `json:"download"`
	Ratio          float64     `json:"ratio"`
	Seeding        int         `json:"seeding"`
	Leeching       int         `json:"leeching"`
	SeedingSize    int64       `json:"seeding_size"`
	LeechingSize   int64       `json:"leeching_size"`
	SeedingInfo    [][]float64 `json:"seeding_info"` // API 投影二维数组 [[seeders, size], ...]
	MessageUnread  int         `json:"message_unread"`
	ErrMsg         string      `json:"err_msg,omitempty"`
	UpdatedAt      time.Time   `json:"updated_at"`
}

// SeedingInfoDBMap 兼容存量数据库 siteuserdata.seeding_info JSON 对象 `{}` 存储约束。
func (u SiteUserData) SeedingInfoDBMap() map[string]any {
	out := make(map[string]any, len(u.SeedingInfo))
	for i, row := range u.SeedingInfo {
		out[strconv.Itoa(i)] = row
	}
	return out
}

// UserDataParser 定义单套站点用户数据解析器接口。
type UserDataParser interface {
	Schema() string
	ParseHTMLOrJSON(body []byte, site *ResolvedSite) (*SiteUserData, error)
}

// UserDataEngine 集成全部 24 套站点用户数据解析器。
type UserDataEngine struct {
	httpClient *http.Client
	parsers    map[string]UserDataParser
}

// NewUserDataEngine 初始化全部 24 套站点用户数据解析器。
func NewUserDataEngine(cli *http.Client) *UserDataEngine {
	if cli == nil {
		cli = &http.Client{Timeout: 15 * time.Second}
	}
	e := &UserDataEngine{
		httpClient: cli,
		parsers:    make(map[string]UserDataParser, 24),
	}

	// HTML/NexusPHP 家族解析器
	htmlSchemas := []struct {
		schema   string
		bonusKey string
	}{
		{"NexusPhp", "魔力值?|Bonus|Karma|积分|積分"},
		{"NexusProject", "魔力值?|Bonus|积分|積分"},
		{"NexusRabbit", "胡萝卜|胡蘿蔔|魔力值?|Bonus"},
		{"NexusHhanclub", "憨豆|魔力值?|Bonus"},
		{"NexusAudiences", "爆米花|魔力值?|Bonus"},
		{"Small Horse", "积分|積分|魔力值?|Bonus"},
		{"DiscuzX", "积分|積分|威望|金钱|金錢"},
		{"IPTorrents", "Bonus|Points"},
		{"FileList", "FLCoins|Bonus"},
		{"TorrentLeech", "TL Points|Bonus"},
		{"Zhixing", "积分|積分|魔力值?|Bonus"},
		{"Bitpt", "积分|積分|魔力值?|Bonus"},
	}
	for _, hs := range htmlSchemas {
		e.register(&htmlUserDataParser{schemaName: hs.schema, bonusRegex: hs.bonusKey})
	}

	// JSON / API 家族解析器
	jsonSchemas := []string{
		"Unit3d",
		"Gazelle",
		"TNode",
		"MTorrent",
		"Yema",
		"HDDolby",
		"RousiPro",
		"SunnyPT",
		"HDArea",
		"Piggo",
		"FluxTorrent",
		"ColaPT",
	}
	for _, js := range jsonSchemas {
		e.register(&jsonOrHTMLUserDataParser{
			schemaName: js,
			fallback:   &htmlUserDataParser{schemaName: js, bonusRegex: "魔力|Bonus|积分|象草|豆|金币"},
		})
	}
	return e
}

func (e *UserDataEngine) register(p UserDataParser) {
	e.parsers[strings.ToLower(p.Schema())] = p
}

// RegisteredSchemas 返回已注册的全部用户数据解析器标识列表（24 套）。
func (e *UserDataEngine) RegisteredSchemas() []string {
	out := make([]string, 0, len(e.parsers))
	for _, p := range e.parsers {
		out = append(out, p.Schema())
	}
	return out
}

// ParsePayload 直接对给定响应内容（HTML 或 JSON）执行指定 schema 的用户数据解析。
func (e *UserDataEngine) ParsePayload(schema string, body []byte, site *ResolvedSite) (*SiteUserData, error) {
	p, ok := e.parsers[strings.ToLower(strings.TrimSpace(schema))]
	if !ok {
		p = e.parsers["nexusphp"]
	}
	data, err := p.ParseHTMLOrJSON(body, site)
	if err != nil {
		// 允许失败时回退通用 NexusPhp HTML 解析
		if fallback, ok := e.parsers["nexusphp"]; ok && p != fallback {
			if fbData, fbErr := fallback.ParseHTMLOrJSON(body, site); fbErr == nil {
				fbData.Schema = p.Schema()
				return fbData, nil
			}
		}
		return nil, err
	}
	return data, nil
}

// FetchAndParse 请求站点用户页/API 并解析为 SiteUserData。
func (e *UserDataEngine) FetchAndParse(ctx context.Context, site *ResolvedSite) (*SiteUserData, error) {
	if site == nil {
		return nil, fmt.Errorf("站点配置为空")
	}
	schema := firstNonEmpty(site.Def.Schema, "NexusPhp")
	targetURL, method, headers := buildUserDataRequest(site, schema)
	req, err := http.NewRequestWithContext(ctx, method, targetURL, nil)
	if err != nil {
		return nil, err
	}
	for k, v := range headers {
		if strings.TrimSpace(v) != "" {
			req.Header.Set(k, v)
		}
	}
	resp, err := e.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, rerr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if rerr != nil {
		return nil, rerr
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return &SiteUserData{
			Domain:    site.Def.Domain,
			SiteName:  firstNonEmpty(site.Runtime.Name, site.Def.Name),
			Schema:    schema,
			ErrMsg:    fmt.Sprintf("站点鉴权失效（HTTP %d）", resp.StatusCode),
			UpdatedAt: time.Now(),
		}, fmt.Errorf("站点鉴权失效（HTTP %d）", resp.StatusCode)
	}
	if resp.StatusCode >= 400 {
		return &SiteUserData{
			Domain:    site.Def.Domain,
			SiteName:  firstNonEmpty(site.Runtime.Name, site.Def.Name),
			Schema:    schema,
			ErrMsg:    fmt.Sprintf("站点返回异常状态码（HTTP %d）", resp.StatusCode),
			UpdatedAt: time.Now(),
		}, fmt.Errorf("站点返回异常状态码（HTTP %d）", resp.StatusCode)
	}
	if looksLikeLoginRedirect(string(body)) {
		return &SiteUserData{
			Domain:    site.Def.Domain,
			SiteName:  firstNonEmpty(site.Runtime.Name, site.Def.Name),
			Schema:    schema,
			ErrMsg:    "站点返回登录页，Cookie 可能已失效",
			UpdatedAt: time.Now(),
		}, fmt.Errorf("站点返回登录页，Cookie 可能已失效")
	}
	return e.ParsePayload(schema, body, site)
}

func buildUserDataRequest(site *ResolvedSite, schema string) (targetURL, method string, headers map[string]string) {
	base := strings.TrimRight(firstNonEmpty(site.Runtime.URL, site.Def.URL), "/")
	apiBase := strings.TrimRight(firstNonEmpty(site.Def.APIURL, base), "/")
	headers = map[string]string{
		"User-Agent": firstNonEmpty(site.Runtime.UA, "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"),
		"Cookie":     site.Runtime.Cookie,
	}
	method = http.MethodGet
	switch strings.ToLower(schema) {
	case "mtorrent":
		targetURL = strings.TrimRight(firstNonEmpty(site.Def.APIURL, "https://api."+site.Def.Domain+"/api"), "/") + "/member/profile"
		method = http.MethodPost
		headers["x-api-key"] = firstNonEmpty(site.Runtime.APIKey, site.Runtime.Token)
		delete(headers, "Cookie")
	case "rousipro", "sunnypt", "hdarea", "piggo", "fluxtorrent", "colapt":
		targetURL = apiBase + "/api/v1/profile"
		if strings.HasSuffix(apiBase, "/api/v1") || strings.HasSuffix(apiBase, "/v1/api") {
			targetURL = apiBase + "/profile"
		}
		headers["Authorization"] = "Bearer " + firstNonEmpty(site.Runtime.Token, site.Runtime.APIKey)
		headers["X-API-Key"] = firstNonEmpty(site.Runtime.APIKey, site.Runtime.Token)
	case "hddolby":
		targetURL = base + "/index.php"
		if site.Runtime.APIKey != "" {
			headers["x-api-key"] = site.Runtime.APIKey
		}
	case "gazelle":
		targetURL = base + "/ajax.php?action=index"
		if site.Runtime.APIKey != "" {
			headers["Authorization"] = site.Runtime.APIKey
		}
	case "unit3d":
		targetURL = base + "/api/user"
		if tok := firstNonEmpty(site.Runtime.APIKey, site.Runtime.Token); tok != "" {
			headers["Authorization"] = "Bearer " + tok
		}
	default:
		targetURL = base + "/index.php"
	}
	return targetURL, method, headers
}

var (
	reUserIDHref   = regexp.MustCompile(`userdetails\.php\?id=(\d+)`)
	reUploadText   = regexp.MustCompile(`(?i)(?:上传量|上傳量|上传|上傳|Uploaded|UL)\]?\s*[:：]?\s*([\d,.]+\s*(?:TB|TiB|GB|GiB|MB|MiB|KB|KiB|B))`)
	reDownloadText = regexp.MustCompile(`(?i)(?:下载量|下載量|下载|下載|Downloaded|DL)\]?\s*[:：]?\s*([\d,.]+\s*(?:TB|TiB|GB|GiB|MB|MiB|KB|KiB|B))`)
	reRatioText    = regexp.MustCompile(`(?i)(?:分享率|比率|Ratio)\]?\s*[:：]?\s*(无限|無限|Inf|∞|[\d,.]+)`)
	reSeedingText  = regexp.MustCompile(`(?i)(?:当前做种数|當前做種數|当前做种|當前做種|做种数|做種數|做种|做種|Torrents\s*seeding|Seeding|Active\s*Seed)\]?\s*[:：]?\s*([\d,]+)`)
	reLeechingText = regexp.MustCompile(`(?i)(?:当前下载数|當前下載數|当前下载|當前下載|下载数|下載數|下载中|下載中|Torrents\s*leeching|Leeching)\]?\s*[:：]?\s*([\d,]+)`)
	reUnreadText   = regexp.MustCompile(`(?i)(?:未读消息|未讀消息|新短讯|新短訊|Unread)\]?\s*[:：]?\s*([\d,]+)`)
	reLevelText    = regexp.MustCompile(`(?i)(?:等级|等級|用户组|用戶組|Class|Level)\]?\s*[:：]?\s*([A-Za-z0-9_\-\s\p{Han}]{2,24})`)
	reUsernameHTML = regexp.MustCompile(`userdetails\.php\?id=\d+(?:["']|\s)[^>]*>(?:<[^>]+>)*([^<]{1,40})`)
	reScriptStyle  = regexp.MustCompile(`(?is)<(?:script|style)\b[^>]*>.*?</(?:script|style)>`)
	reImgAltTitle  = regexp.MustCompile(`(?i)<img\b[^>]*?\b(?:title|alt)="([^"]{1,32})"[^>]*>`)
	reHTMLTags     = regexp.MustCompile(`<[^>]+>`)
	// 适配新版 NexusPHP / Audiences 现代化顶部用户栏（指标封装在 data-uploader-* 属性与 mytorrent 链接中）
	reDataUploaderStats = regexp.MustCompile(`(?i)data-uploader-stats="([^"]+)"`)
	reDataUploaderLabel = regexp.MustCompile(`(?i)data-uploader-label="([^"]+)"`)
	reDataUploaderBadge = regexp.MustCompile(`(?i)data-uploader-badge="([^"]+)"`)
	reDataUploaderUID   = regexp.MustCompile(`(?i)data-uploader-meta-primary="[^"]*?UID\s*(\d+)[^"]*"`)
	reMyTorrentSeeding  = regexp.MustCompile(`(?i)mytorrent=seeding[^>]*>[^0-9<]*([\d,]+)`)
	reMyTorrentLeeching = regexp.MustCompile(`(?i)mytorrent=leeching[^>]*>[^0-9<]*([\d,]+)`)
	reActiveUpDown      = regexp.MustCompile(`↑\s*([\d,]+)\s*/\s*↓\s*([\d,]+)`)
)

// extractUserbarSection 优先截取 NexusPHP / 现代站点顶部用户栏 HTML 片段，避免页面正文公告与种子列表数字误污染指标。
func extractUserbarSection(cleanHTML string) string {
	for _, marker := range []string{`id="info_block"`, `id='info_block'`, `id="user-info-scroll"`, `class="site-userbar`} {
		if idx := strings.Index(cleanHTML, marker); idx >= 0 {
			start := max(0, idx-1200)
			end := min(len(cleanHTML), idx+8000)
			return cleanHTML[start:end]
		}
	}
	return ""
}

// htmlToReadablePlain 将 HTML 转为可读纯文本，保留 <img alt/title> 图标语义标签（适配 HHanclub / OpenCD / TJUPT 等图标指标栏）并解码 &nbsp; 等实体。
func htmlToReadablePlain(raw string) string {
	expanded := reImgAltTitle.ReplaceAllString(raw, " $1 ")
	stripped := reHTMLTags.ReplaceAllString(expanded, " ")
	unescaped := html.UnescapeString(stripped)
	unescaped = strings.ReplaceAll(unescaped, "\u00a0", " ")
	return strings.Join(strings.Fields(unescaped), " ")
}

func extractCleanUsernameFromHTML(cleanHTML string) string {
	matches := reUsernameHTML.FindAllStringSubmatch(cleanHTML, 12)
	for _, m := range matches {
		if len(m) < 2 {
			continue
		}
		name := strings.TrimSpace(html.UnescapeString(m[1]))
		if name == "" {
			continue
		}
		// 跳过明显为脚本碎片、标点或通用功能按钮文本的链接
		if strings.ContainsAny(name, "{};()<>=") {
			continue
		}
		switch name {
		case "个人中心", "個人中心", "我的", "详情", "詳情", "查看", "访问网络":
			continue
		}
		return name
	}
	return ""
}

type htmlUserDataParser struct {
	schemaName string
	bonusRegex string
}

func (p *htmlUserDataParser) Schema() string { return p.schemaName }

func (p *htmlUserDataParser) ParseHTMLOrJSON(body []byte, site *ResolvedSite) (*SiteUserData, error) {
	rawHTML := reScriptStyle.ReplaceAllString(string(body), " ")
	userbarHTML := extractUserbarSection(rawHTML)
	userbarPlain := ""
	if userbarHTML != "" {
		userbarPlain = htmlToReadablePlain(userbarHTML)
	}
	fullPlain := htmlToReadablePlain(rawHTML)
	// 指标优先在用户栏切片中匹配（防止正文公告/种子列表污染），未命中再回退整页
	findMetric := func(re *regexp.Regexp) []string {
		if userbarPlain != "" {
			if m := re.FindStringSubmatch(userbarPlain); len(m) > 1 {
				return m
			}
		}
		return re.FindStringSubmatch(fullPlain)
	}

	out := &SiteUserData{
		Schema:      p.schemaName,
		SeedingInfo: [][]float64{},
		UpdatedAt:   time.Now(),
	}
	if site != nil {
		out.Domain = site.Def.Domain
		out.SiteName = firstNonEmpty(site.Runtime.Name, site.Def.Name)
	}

	// 优先解析新版 NexusPHP / Audiences 顶部栏结构化属性（避免标签剥离导致上传/下载归零及页面正文数字误污染爆米花/做种数）
	var (
		gotUpload   bool
		gotDownload bool
		gotRatio    bool
		gotBonus    bool
		gotSeeding  bool
		gotLeeching bool
	)
	if m := reDataUploaderUID.FindStringSubmatch(rawHTML); len(m) > 1 {
		out.UserID = strings.TrimSpace(m[1])
	}
	if m := reDataUploaderLabel.FindStringSubmatch(rawHTML); len(m) > 1 {
		out.Username = strings.TrimSpace(html.UnescapeString(m[1]))
	}
	if m := reDataUploaderBadge.FindStringSubmatch(rawHTML); len(m) > 1 {
		out.UserLevel = strings.TrimSpace(html.UnescapeString(m[1]))
	}
	if m := reDataUploaderStats.FindStringSubmatch(rawHTML); len(m) > 1 {
		var stats []struct {
			Label string `json:"label"`
			Value string `json:"value"`
			Tone  string `json:"tone"`
		}
		if json.Unmarshal([]byte(html.UnescapeString(m[1])), &stats) == nil {
			for _, st := range stats {
				tone := strings.ToLower(strings.TrimSpace(st.Tone))
				label := strings.TrimSpace(st.Label)
				val := strings.TrimSpace(st.Value)
				switch {
				case tone == "uploaded" || strings.Contains(label, "上传"):
					out.Upload = ParseFileSizeBytes(val)
					gotUpload = true
				case tone == "downloaded" || strings.Contains(label, "下载"):
					out.Download = ParseFileSizeBytes(val)
					gotDownload = true
				case tone == "ratio" || strings.Contains(label, "分享率"):
					if val == "无限" || strings.EqualFold(val, "inf") || val == "∞" {
						out.Ratio = 999.0
					} else {
						out.Ratio, _ = strconv.ParseFloat(strings.ReplaceAll(val, ",", ""), 64)
					}
					gotRatio = true
				case tone == "bonus" || strings.Contains(label, "爆米花") || strings.Contains(label, "魔力"):
					if !strings.Contains(label, "做种积分") {
						out.Bonus, _ = strconv.ParseFloat(strings.ReplaceAll(val, ",", ""), 64)
						gotBonus = true
					}
				case tone == "active" || strings.Contains(label, "活跃"):
					if am := reActiveUpDown.FindStringSubmatch(val); len(am) > 2 {
						out.Seeding, _ = strconv.Atoi(strings.ReplaceAll(am[1], ",", ""))
						out.Leeching, _ = strconv.Atoi(strings.ReplaceAll(am[2], ",", ""))
						gotSeeding = true
						gotLeeching = true
					}
				}
			}
		}
	}
	if !gotSeeding {
		if m := reMyTorrentSeeding.FindStringSubmatch(rawHTML); len(m) > 1 {
			out.Seeding, _ = strconv.Atoi(strings.ReplaceAll(m[1], ",", ""))
			gotSeeding = true
		}
	}
	if !gotLeeching {
		if m := reMyTorrentLeeching.FindStringSubmatch(rawHTML); len(m) > 1 {
			out.Leeching, _ = strconv.Atoi(strings.ReplaceAll(m[1], ",", ""))
			gotLeeching = true
		}
	}

	if out.UserID == "" {
		if m := reUserIDHref.FindStringSubmatch(rawHTML); len(m) > 1 {
			out.UserID = m[1]
		}
	}
	if out.Username == "" {
		if userbarHTML != "" {
			out.Username = extractCleanUsernameFromHTML(userbarHTML)
		}
		if out.Username == "" {
			out.Username = extractCleanUsernameFromHTML(rawHTML)
		}
	}
	if !gotUpload {
		if m := findMetric(reUploadText); len(m) > 1 {
			out.Upload = ParseFileSizeBytes(m[1])
		}
	}
	if !gotDownload {
		if m := findMetric(reDownloadText); len(m) > 1 {
			out.Download = ParseFileSizeBytes(m[1])
		}
	}
	if !gotRatio {
		if m := findMetric(reRatioText); len(m) > 1 && !gotUpload && !gotDownload {
			r := strings.TrimSpace(m[1])
			if r == "无限" || r == "無限" || strings.EqualFold(r, "inf") || r == "∞" {
				out.Ratio = 999.0
			} else {
				out.Ratio, _ = strconv.ParseFloat(strings.ReplaceAll(r, ",", ""), 64)
			}
		} else if out.Download > 0 {
			out.Ratio = float64(out.Upload) / float64(out.Download)
		} else if m := findMetric(reRatioText); len(m) > 1 {
			r := strings.TrimSpace(m[1])
			if r == "无限" || r == "無限" || strings.EqualFold(r, "inf") || r == "∞" {
				out.Ratio = 999.0
			} else {
				out.Ratio, _ = strconv.ParseFloat(strings.ReplaceAll(r, ",", ""), 64)
			}
		}
	}
	if out.Ratio == 0 && out.Download > 0 && out.Upload > 0 {
		out.Ratio = float64(out.Upload) / float64(out.Download)
	}

	if !gotBonus {
		bonusRe := regexp.MustCompile(`(?i)(?:` + p.bonusRegex + `)\]?\s*(?:\[[^\]]*\])?\s*[:：]?\s*([\d,.]+)`)
		if m := findMetric(bonusRe); len(m) > 1 {
			out.Bonus, _ = strconv.ParseFloat(strings.ReplaceAll(m[1], ",", ""), 64)
		}
	}
	if !gotSeeding {
		if m := findMetric(reSeedingText); len(m) > 1 {
			out.Seeding, _ = strconv.Atoi(strings.ReplaceAll(m[1], ",", ""))
		}
	}
	if !gotLeeching {
		if m := findMetric(reLeechingText); len(m) > 1 {
			out.Leeching, _ = strconv.Atoi(strings.ReplaceAll(m[1], ",", ""))
		}
	}
	if m := findMetric(reUnreadText); len(m) > 1 {
		out.MessageUnread, _ = strconv.Atoi(strings.ReplaceAll(m[1], ",", ""))
	}
	if out.UserLevel == "" {
		if m := findMetric(reLevelText); len(m) > 1 {
			out.UserLevel = strings.TrimSpace(m[1])
		}
	}
	return out, nil
}

type jsonOrHTMLUserDataParser struct {
	schemaName string
	fallback   *htmlUserDataParser
}

func (p *jsonOrHTMLUserDataParser) Schema() string { return p.schemaName }

func (p *jsonOrHTMLUserDataParser) ParseHTMLOrJSON(body []byte, site *ResolvedSite) (*SiteUserData, error) {
	trimmed := strings.TrimSpace(string(body))
	if !strings.HasPrefix(trimmed, "{") {
		return p.fallback.ParseHTMLOrJSON(body, site)
	}
	var root map[string]any
	if err := json.Unmarshal(body, &root); err != nil {
		return p.fallback.ParseHTMLOrJSON(body, site)
	}

	// 定位有效用户信息节点（兼容 {data: {...}}, {response: {...}}, {user: {...}}, 顶层）
	node := root
	for _, k := range []string{"data", "response", "user", "profile"} {
		if sub, ok := node[k].(map[string]any); ok {
			node = sub
		}
	}
	// M-Team memberCount 嵌套
	countNode := node
	if mc, ok := node["memberCount"].(map[string]any); ok {
		countNode = mc
	} else if stats, ok := node["userstats"].(map[string]any); ok {
		countNode = stats
	}

	out := &SiteUserData{
		Schema:      p.schemaName,
		SeedingInfo: [][]float64{},
		UpdatedAt:   time.Now(),
	}
	if site != nil {
		out.Domain = site.Def.Domain
		out.SiteName = firstNonEmpty(site.Runtime.Name, site.Def.Name)
	}

	out.UserID = jsonStr(node, "id", "uid", "user_id")
	out.Username = jsonStr(node, "username", "name", "nick")
	out.UserLevel = jsonStr(node, "level", "role", "group", "class", "user_level")
	out.JoinAt = jsonStr(node, "createdDate", "created_at", "added", "join_at")
	out.Upload = parseBytesOrNum(firstAny(countNode["uploaded"], countNode["upload"], node["uploaded"], node["upload"]))
	out.Download = parseBytesOrNum(firstAny(countNode["downloaded"], countNode["download"], node["downloaded"], node["download"]))
	out.Bonus = toFloat64(firstAny(countNode["bonus"], node["bonus"], node["seedbonus"], node["karma"]), 0)
	out.Ratio = toFloat64(firstAny(countNode["shareRate"], countNode["ratio"], node["ratio"]), 0)
	if out.Ratio == 0 && out.Download > 0 {
		out.Ratio = float64(out.Upload) / float64(out.Download)
	}
	out.Seeding = jsonInt(firstAny(countNode["seeding"], node["seeding"], node["seeding_count"]))
	out.Leeching = jsonInt(firstAny(countNode["leeching"], node["leeching"], node["leeching_count"]))
	out.SeedingSize = parseBytesOrNum(firstAny(countNode["seedingSize"], countNode["seeding_size"], node["seeding_size"]))
	out.MessageUnread = jsonInt(firstAny(node["unread"], node["message_unread"], node["notifications"]))
	return out, nil
}

func parseBytesOrNum(v any) int64 {
	if v == nil {
		return 0
	}
	if n := jsonInt64(v); n > 0 {
		return n
	}
	return ParseFileSizeBytes(fmt.Sprintf("%v", v))
}
