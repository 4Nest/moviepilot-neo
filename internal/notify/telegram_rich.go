package notify

import (
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

const (
	// TelegramRichMaxChars Telegram 官方 Rich Message 单条硬上限。
	TelegramRichMaxChars = 32768
	// TelegramRichSafeChars Rich Message 预留边界安全分段上限。
	TelegramRichSafeChars = 30000
	// TelegramLegacyMaxChars 标准 sendMessage 4096 字符上限的安全分段值。
	TelegramLegacyMaxChars = 3900
	// TelegramLegacyCaptionMaxChars 标准 sendPhoto caption 1024 字符上限的安全分段值。
	TelegramLegacyCaptionMaxChars = 1000
)

var (
	reHeadingTag       = regexp.MustCompile(`(?is)<\s*h[1-6]\b[^>]*>(.*?)</\s*h[1-6]\s*>`)
	reBlockquotePair   = regexp.MustCompile(`(?is)<\s*blockquote\b[^>]*>(.*?)</\s*blockquote\s*>`)
	reBlockquoteAny    = regexp.MustCompile(`(?i)</?\s*blockquote\b[^>]*>`)
	reAsidePair        = regexp.MustCompile(`(?is)<\s*aside\b[^>]*>(.*?)</\s*aside\s*>`)
	reInlineMDToken    = regexp.MustCompile("(`[^`\\n]+`|\\*\\*[^*\\n]+\\*\\*|~~[^~\\n]+~~|\\[[^\\]\\n]+\\]\\(https?://[^)\\s]+\\))")
	reKVLine           = regexp.MustCompile(`^([^\n:：]{1,24}?)\s*[:：]\s*(.*)$`)
	reMDTableSep       = regexp.MustCompile(`^\s*\|?\s*:?-{3,}:?\s*(?:\|\s*:?-{3,}:?\s*)+\|?\s*$`)
	rePagerFooter      = regexp.MustCompile(`^第\s*\d+\s*/\s*\d+\s*页`)
	reHTMLToken        = regexp.MustCompile(`(<[^>]+>|&[a-zA-Z0-9#]+;|[^<&]+|[<&])`)
	reTagHeader        = regexp.MustCompile(`^<\s*(/?)\s*([a-zA-Z][a-zA-Z0-9-]*)`)
	reHTMLTagAll       = regexp.MustCompile(`<(/?)([a-zA-Z][a-zA-Z0-9-]*)\b[^>]*>`)
	reTGButtonRow      = regexp.MustCompile(`(?is)<tg-button-row\b[^>]*>.*?</tg-button-row>\s*`)
	reImgTag           = regexp.MustCompile(`(?i)<img\b[^>]*?/?>\s*`)
	reTGButton         = regexp.MustCompile(`(?is)<tg-button(?:\s[^>]*)?>(.*?)</tg-button>`)
	reDetailsWithSum   = regexp.MustCompile(`(?is)<details\b[^>]*>\s*<summary\b[^>]*>(.*?)</summary>\s*(.*?)</details>`)
	reDetailsPlain     = regexp.MustCompile(`(?is)<details\b[^>]*>(.*?)</details>`)
	reTableBlock       = regexp.MustCompile(`(?is)<table\b[^>]*>(.*?)</table>`)
	reTRBlock          = regexp.MustCompile(`(?is)<tr\b[^>]*>(.*?)</tr>`)
	reTHBlock          = regexp.MustCompile(`(?is)<th\b[^>]*>(.*?)</th>`)
	reTDBlock          = regexp.MustCompile(`(?is)<td\b[^>]*>(.*?)</td>`)
	reFooterBlock      = regexp.MustCompile(`(?is)<footer\b[^>]*>(.*?)</footer>`)
	reParagraphBlock   = regexp.MustCompile(`(?is)<p\b[^>]*>(.*?)</p>`)
	reBRTag            = regexp.MustCompile(`(?i)<br\s*/?>`)
	reHRTag            = regexp.MustCompile(`(?i)<hr\s*/?>`)
	reMultiNewline     = regexp.MustCompile(`\n{3,}`)
	reMultiInlineSpace = regexp.MustCompile(`[ \t]{2,}`)
	rePureNumericKey   = regexp.MustCompile(`^[\d\s.\-+]+$`)
	reKeyInvalidPunct  = regexp.MustCompile(`[。！？!?；;|` + "`" + `\[\]()（）]`)
	reKeyHasLetter     = regexp.MustCompile(`[A-Za-z\p{Han}]`)
	reKeyPrefixStrip   = regexp.MustCompile(`^[^\w\p{Han}]+`)
	reMDQuoteLine      = regexp.MustCompile(`^\s*>\s?(.*)$`)
	reMDHeadingLine    = regexp.MustCompile(`^\s*#{1,6}\s+(.*)$`)
	reImgTagDetect     = regexp.MustCompile(`(?i)<\s*img\b`)
	reMDImageLine      = regexp.MustCompile(`!\[[^\]]*\]\([^)]+\)\s*`)
	reTGButtonFull     = regexp.MustCompile(`(?is)<tg-button((?:\s[^>]*)?)>(.*?)</tg-button>`)
	reTGButtonAttrType = regexp.MustCompile(`(?i)\btype=(?:"([^"]*)"|'([^']*)')`)
	reTGButtonAttrText = regexp.MustCompile(`(?i)\btext=(?:"([^"]*)"|'([^']*)')`)
	reTGButtonExtAttr  = regexp.MustCompile(`(?i)\s+(?:style|icon_custom_emoji_id)=(?:"[^"]*"|'[^']*')`)
	reEmptyButtonRow   = regexp.MustCompile(`(?is)\n?<tg-button-row\b[^>]*>\s*</tg-button-row>\s*`)
	reMDFenceStart     = regexp.MustCompile("^(`{3,}|~{3,})")
	reMDHRRule         = regexp.MustCompile(`^[-*_]{3,}$`)
	reMDUnorderedItem  = regexp.MustCompile(`^\s*[-*+]\s+`)
	reMDOrderedItem    = regexp.MustCompile(`^\s*\d+\.\s+`)
)

var (
	voidHTMLTags = map[string]bool{
		"br": true, "hr": true, "img": true, "input": true, "meta": true, "link": true,
	}
	// 经典 Telegram parse_mode="HTML" 白名单（严格禁止 blockquote）。
	legacyAllowedHTMLTags = map[string]bool{
		"b": true, "strong": true, "i": true, "em": true, "u": true, "ins": true,
		"s": true, "strike": true, "del": true, "code": true, "pre": true, "a": true,
		"tg-spoiler": true, "tg-emoji": true,
	}
	validInlineButtonStyles = map[string]bool{
		"primary": true, "success": true, "danger": true,
	}
	validRichButtonStyles = map[string]bool{
		"primary": true, "success": true, "danger": true, "link": true,
	}
)

// RichButton 扩展按钮结构（支持 Telegram Bot API 9.4+/10.x style/copy_text/disabled 及其降级）。
type RichButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data,omitempty"`
	URL          string `json:"url,omitempty"`
	Style        string `json:"style,omitempty"` // primary | success | danger | link
	CopyText     string `json:"copy_text,omitempty"`
	Disabled     bool   `json:"disabled,omitempty"`
}

// RichRenderOptions 控制 Rich HTML 卡片渲染细节。
type RichRenderOptions struct {
	ImageURL      string
	TorrentLink   string
	ExplicitHTML  bool
	AllowExtended bool
	Buttons       [][]RichButton
}

// EscapeRichHTML 转义 HTML 特殊字符。
func EscapeRichHTML(s string) string {
	return html.EscapeString(s)
}

func isSafeHTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	return (scheme == "http" || scheme == "https") && u.Host != ""
}

func isSafeButtonURL(raw string) bool {
	if isSafeHTTPURL(raw) {
		return true
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	return strings.EqualFold(u.Scheme, "tg") && (u.Host != "" || u.Path != "")
}

// SanitizeForbiddenRichTags 强制消除任何 <h1>-<h6>（改写为无衬线 <p><b>...</b></p>）
// 以及严禁出现的 <blockquote>/<aside>（改写为安全卡片段落 <p>▎ ...</p>）。
func SanitizeForbiddenRichTags(rawHTML string) string {
	out := reHeadingTag.ReplaceAllString(rawHTML, "<p><b>$1</b></p>")
	out = reAsidePair.ReplaceAllStringFunc(out, func(m string) string {
		sub := reAsidePair.FindStringSubmatch(m)
		inner := ""
		if len(sub) >= 2 {
			inner = strings.TrimSpace(sub[1])
		}
		if inner == "" {
			return ""
		}
		return "<p>▎ " + inner + "</p>"
	})
	for i := 0; i < 6 && reBlockquotePair.MatchString(out); i++ {
		out = reBlockquotePair.ReplaceAllStringFunc(out, func(m string) string {
			sub := reBlockquotePair.FindStringSubmatch(m)
			inner := ""
			if len(sub) >= 2 {
				inner = strings.TrimSpace(sub[1])
			}
			if inner == "" {
				return ""
			}
			return "<p>▎ " + inner + "</p>"
		})
	}
	// 兜底清除任何孤立的 <blockquote...> 或 </blockquote>
	out = reBlockquoteAny.ReplaceAllString(out, "")
	return out
}

// RenderTitleHTML 严格渲染无衬线加粗标题 <p><b>...</b></p>（绝不使用 <h1>-<h6>）。
func RenderTitleHTML(title string) string {
	rawLines := strings.Split(strings.ReplaceAll(title, "\r\n", "\n"), "\n")
	var lines []string
	for _, l := range rawLines {
		if t := strings.TrimSpace(l); t != "" {
			lines = append(lines, t)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	if len(lines) == 1 {
		return "<p><b>" + EscapeRichHTML(lines[0]) + "</b></p>"
	}
	parts := []string{
		"<b>" + EscapeRichHTML(lines[0]) + "</b>",
		"<b>" + EscapeRichHTML(lines[1]) + "</b>",
	}
	for _, extra := range lines[2:] {
		parts = append(parts, inlineMarkdownToRichHTML(extra))
	}
	return "<p>" + strings.Join(parts, "<br>") + "</p>"
}

// BuildRichHTMLCard 将标题、正文、封面图与可选按钮渲染为符合规范的 Telegram Rich HTML 卡片。
// 铁律：无衬线标题 <p><b>...</b></p>（禁止 <h1>-<h6>），全链路绝对禁止输出 <blockquote>。
func BuildRichHTMLCard(title, text string, opts RichRenderOptions) string {
	var blocks []string
	if isSafeHTTPURL(opts.ImageURL) {
		blocks = append(blocks, fmt.Sprintf(`<img src="%s"/>`, EscapeRichHTML(strings.TrimSpace(opts.ImageURL))))
	}
	if titleHTML := RenderTitleHTML(title); titleHTML != "" {
		blocks = append(blocks, titleHTML)
	}

	rawText := strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	if rawText != "" {
		switch {
		case opts.ExplicitHTML:
			blocks = append(blocks, SanitizeForbiddenRichTags(rawText))
		default:
			if tableHTML, ok := tryRenderMarkdownTablesHTML(rawText); ok {
				blocks = append(blocks, tableHTML)
			} else if kvHTML, ok := tryRenderStructuredKVHTML(rawText, opts.TorrentLink); ok {
				blocks = append(blocks, kvHTML)
			} else {
				blocks = append(blocks, renderPlainParagraphsHTML(rawText))
			}
		}
	}

	out := strings.Join(blocks, "\n")
	if out == "" {
		out = "<p>-</p>"
	}
	if len(opts.Buttons) > 0 {
		if rowsHTML := RenderRichButtonRowsHTML(opts.Buttons, opts.AllowExtended); rowsHTML != "" {
			if loc := reFooterBlock.FindStringIndex(out); loc != nil && loc[1] == len(out) {
				out = strings.TrimRight(out[:loc[0]], "\n") + "\n" + rowsHTML + "\n" + out[loc[0]:]
			} else {
				out += "\n" + rowsHTML
			}
		}
	}
	return SanitizeForbiddenRichTags(out)
}

func inlineMarkdownToRichHTML(text string) string {
	if text == "" {
		return ""
	}
	indices := reInlineMDToken.FindAllStringIndex(text, -1)
	if len(indices) == 0 {
		return EscapeRichHTML(text)
	}
	var sb strings.Builder
	last := 0
	for _, span := range indices {
		if span[0] > last {
			sb.WriteString(EscapeRichHTML(text[last:span[0]]))
		}
		tok := text[span[0]:span[1]]
		switch {
		case strings.HasPrefix(tok, "`") && strings.HasSuffix(tok, "`"):
			sb.WriteString("<code>")
			sb.WriteString(EscapeRichHTML(tok[1 : len(tok)-1]))
			sb.WriteString("</code>")
		case strings.HasPrefix(tok, "**") && strings.HasSuffix(tok, "**"):
			sb.WriteString("<b>")
			sb.WriteString(EscapeRichHTML(tok[2 : len(tok)-2]))
			sb.WriteString("</b>")
		case strings.HasPrefix(tok, "~~") && strings.HasSuffix(tok, "~~"):
			sb.WriteString("<s>")
			sb.WriteString(EscapeRichHTML(tok[2 : len(tok)-2]))
			sb.WriteString("</s>")
		case strings.HasPrefix(tok, "["):
			mid := strings.Index(tok, "](")
			if mid > 1 && strings.HasSuffix(tok, ")") {
				label := tok[1:mid]
				href := tok[mid+2 : len(tok)-1]
				if isSafeHTTPURL(href) {
					sb.WriteString(`<a href="`)
					sb.WriteString(EscapeRichHTML(href))
					sb.WriteString(`">`)
					sb.WriteString(EscapeRichHTML(label))
					sb.WriteString(`</a>`)
				} else {
					sb.WriteString(EscapeRichHTML(tok))
				}
			} else {
				sb.WriteString(EscapeRichHTML(tok))
			}
		default:
			sb.WriteString(EscapeRichHTML(tok))
		}
		last = span[1]
	}
	if last < len(text) {
		sb.WriteString(EscapeRichHTML(text[last:]))
	}
	return sb.String()
}

func renderPlainParagraphsHTML(text string) string {
	paras := strings.Split(text, "\n\n")
	var blocks []string
	for _, p := range paras {
		var lines []string
		for _, rawLine := range strings.Split(p, "\n") {
			l := strings.TrimSpace(rawLine)
			if l == "" {
				continue
			}
			// Markdown 标题自动转无衬线加粗文本，引用行转为安全 ▎ 前缀文本，绝不生成 h1-h6 或 blockquote
			if m := reMDHeadingLine.FindStringSubmatch(l); len(m) >= 2 {
				lines = append(lines, "<b>"+EscapeRichHTML(strings.TrimSpace(m[1]))+"</b>")
				continue
			}
			if m := reMDQuoteLine.FindStringSubmatch(l); len(m) >= 2 {
				lines = append(lines, "▎ "+inlineMarkdownToRichHTML(strings.TrimSpace(m[1])))
				continue
			}
			lines = append(lines, inlineMarkdownToRichHTML(l))
		}
		if len(lines) == 0 {
			continue
		}
		if len(lines) == 1 && rePagerFooter.MatchString(strings.TrimSpace(p)) {
			blocks = append(blocks, "<footer>"+EscapeRichHTML(strings.TrimSpace(p))+"</footer>")
			continue
		}
		blocks = append(blocks, "<p>"+strings.Join(lines, "<br>")+"</p>")
	}
	return strings.Join(blocks, "\n")
}

func tryRenderMarkdownTablesHTML(text string) (string, bool) {
	lines := strings.Split(text, "\n")
	hasTable := false
	for i := 0; i < len(lines)-1; i++ {
		if strings.Contains(lines[i], "|") && reMDTableSep.MatchString(lines[i+1]) {
			hasTable = true
			break
		}
	}
	if !hasTable {
		return "", false
	}

	var blocks []string
	for i := 0; i < len(lines); {
		if i+1 < len(lines) && strings.Contains(lines[i], "|") && reMDTableSep.MatchString(lines[i+1]) {
			headers := splitMDTableRow(lines[i])
			i += 2
			var rows [][]string
			for i < len(lines) && strings.TrimSpace(lines[i]) != "" && strings.Contains(lines[i], "|") {
				rows = append(rows, splitMDTableRow(lines[i]))
				i++
			}
			var tbl strings.Builder
			tbl.WriteString(`<table bordered striped compact><tr>`)
			for _, h := range headers {
				tbl.WriteString("<th>")
				tbl.WriteString(inlineMarkdownToRichHTML(h))
				tbl.WriteString("</th>")
			}
			tbl.WriteString("</tr>")
			for _, row := range rows {
				tbl.WriteString("<tr>")
				for col := 0; col < len(headers); col++ {
					val := ""
					if col < len(row) {
						val = row[col]
					}
					tbl.WriteString("<td>")
					tbl.WriteString(inlineMarkdownToRichHTML(val))
					tbl.WriteString("</td>")
				}
				tbl.WriteString("</tr>")
			}
			tbl.WriteString("</table>")
			blocks = append(blocks, tbl.String())
			continue
		}
		cur := strings.TrimSpace(lines[i])
		i++
		if cur == "" {
			continue
		}
		if rePagerFooter.MatchString(cur) {
			blocks = append(blocks, "<footer>"+EscapeRichHTML(cur)+"</footer>")
		} else {
			blocks = append(blocks, "<p>"+inlineMarkdownToRichHTML(cur)+"</p>")
		}
	}
	return strings.Join(blocks, "\n"), true
}

func splitMDTableRow(line string) []string {
	s := strings.TrimSpace(line)
	s = strings.TrimPrefix(s, "|")
	s = strings.TrimSuffix(s, "|")
	parts := strings.Split(s, "|")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		out = append(out, strings.TrimSpace(p))
	}
	return out
}

type kvPair struct {
	key string
	val string
}

func isValidKVKey(rawKey string) bool {
	k := strings.TrimSpace(rawKey)
	if k == "" || len([]rune(k)) > 22 {
		return false
	}
	low := strings.ToLower(k)
	if low == "http" || low == "https" || low == "ftp" || low == "tg" || low == "mailto" || low == "magnet" || low == "ed2k" {
		return false
	}
	if rePureNumericKey.MatchString(k) || reKeyInvalidPunct.MatchString(k) {
		return false
	}
	return reKeyHasLetter.MatchString(k)
}

func normalizeKeyHint(rawKey string) string {
	return strings.ToLower(strings.TrimSpace(reKeyPrefixStrip.ReplaceAllString(strings.TrimSpace(rawKey), "")))
}

func displayWidth(s string) int {
	w := 0
	for _, r := range s {
		if r > 0x7f {
			w += 2
		} else {
			w++
		}
	}
	return w
}

func tryRenderStructuredKVHTML(text, torrentLink string) (string, bool) {
	lines := strings.Split(text, "\n")
	var nonEmpty []string
	for _, l := range lines {
		if t := strings.TrimSpace(l); t != "" {
			nonEmpty = append(nonEmpty, t)
		}
	}
	if len(nonEmpty) == 0 {
		return "", false
	}

	// 单行全角逗号键值对兼容（如 "评分：8.2，类型：电视剧，质量：WEB-DL 2160p，大小：2.57G"）
	if len(nonEmpty) == 1 && strings.Contains(nonEmpty[0], "，") {
		segs := strings.Split(nonEmpty[0], "，")
		if len(segs) >= 3 {
			var kvs []kvPair
			valid := true
			for _, seg := range segs {
				m := reKVLine.FindStringSubmatch(strings.TrimSpace(seg))
				if len(m) < 3 || !isValidKVKey(m[1]) {
					valid = false
					break
				}
				kvs = append(kvs, kvPair{key: strings.TrimSpace(m[1]), val: strings.TrimSpace(m[2])})
			}
			if valid && len(kvs) >= 2 {
				return renderKVTableHTML(kvs), true
			}
		}
	}

	var (
		kvRows      []kvPair
		summaryRows []kvPair
		detailRows  []kvPair
		footerLines []string
		otherLines  int
	)

	for _, l := range nonEmpty {
		if rePagerFooter.MatchString(l) {
			footerLines = append(footerLines, l)
			continue
		}
		m := reKVLine.FindStringSubmatch(l)
		if len(m) < 3 || !isValidKVKey(m[1]) {
			otherLines++
			continue
		}
		k := strings.TrimSpace(m[1])
		v := strings.TrimSpace(m[2])
		hint := normalizeKeyHint(k)

		switch {
		case (hint == "时间" || hint == "日期" || hint == "time" || hint == "date") && len([]rune(v)) <= 36:
			footerLines = append(footerLines, k+"："+v)
		case strings.Contains(hint, "错误") || strings.Contains(hint, "失败") || strings.Contains(hint, "异常") || strings.Contains(hint, "原因") || strings.Contains(hint, "error"):
			// 失败原因/错误信息默认直接外显，避免通知卡片需要手动点开折叠块才能看到原因；仅超长堆栈日志折进 details。
			if len([]rune(v)) > 360 {
				detailRows = append(detailRows, kvPair{key: k, val: v})
			} else {
				summaryRows = append(summaryRows, kvPair{key: k, val: v})
			}
		case (strings.Contains(hint, "路径") || strings.Contains(hint, "目录") || strings.Contains(hint, "path")) && len([]rune(v)) >= 36:
			detailRows = append(detailRows, kvPair{key: k, val: v})
		case strings.Contains(hint, "简介") || strings.Contains(hint, "剧情") || strings.Contains(hint, "描述") || strings.Contains(hint, "副标题") || strings.Contains(hint, "overview"):
			if len([]rune(v)) > 360 {
				detailRows = append(detailRows, kvPair{key: k, val: v})
			} else {
				summaryRows = append(summaryRows, kvPair{key: k, val: v})
			}
		default:
			kvRows = append(kvRows, kvPair{key: k, val: v})
		}
	}

	totalKV := len(kvRows) + len(summaryRows) + len(detailRows)
	if totalKV < 2 || otherLines > 2 {
		return "", false
	}

	var blocks []string
	if len(kvRows) > 0 {
		blocks = append(blocks, renderKVTableHTML(kvRows))
	}
	// 摘要/简介严禁使用 <blockquote>，使用安全卡片段落 <p><b>键</b><br>值</p>
	for _, row := range summaryRows {
		if len(blocks) > 0 {
			blocks = append(blocks, "<hr/>")
		}
		valHTML := inlineMarkdownToRichHTML(row.val)
		if isSafeHTTPURL(torrentLink) && (strings.Contains(normalizeKeyHint(row.key), "种子") || strings.Contains(normalizeKeyHint(row.key), "名称")) {
			valHTML = fmt.Sprintf(`<a href="%s">%s</a>`, EscapeRichHTML(torrentLink), EscapeRichHTML(row.val))
		}
		blocks = append(blocks, fmt.Sprintf("<p><b>%s</b><br>%s</p>", EscapeRichHTML(row.key), valHTML))
	}
	for _, row := range detailRows {
		blocks = append(blocks, fmt.Sprintf("<details><summary>%s</summary><p>%s</p></details>",
			EscapeRichHTML(row.key), EscapeRichHTML(row.val)))
	}
	if len(footerLines) > 0 {
		blocks = append(blocks, "<footer>"+EscapeRichHTML(strings.Join(footerLines, " · "))+"</footer>")
	}
	return strings.Join(blocks, "\n"), true
}

func formatKVValueHTML(key, val string) string {
	clean := reMultiInlineSpace.ReplaceAllString(strings.TrimSpace(val), " ")
	if clean == "" {
		return "-"
	}
	hint := normalizeKeyHint(key)
	if strings.Contains(hint, "标签") || hint == "tag" || hint == "tags" {
		tokens := strings.FieldsFunc(clean, func(r rune) bool {
			return r == ' ' || r == ',' || r == '，' || r == '、' || r == '|' || r == '/'
		})
		if len(tokens) >= 1 && len(tokens) <= 12 {
			pills := make([]string, 0, len(tokens))
			for _, tok := range tokens {
				pills = append(pills, "<code>"+EscapeRichHTML(tok)+"</code>")
			}
			return strings.Join(pills, " ")
		}
	}
	for _, h := range []string{"集数", "季集", "质量", "分辨率", "编码", "规格", "hash"} {
		if strings.Contains(hint, h) && len([]rune(clean)) <= 44 {
			return "<code>" + EscapeRichHTML(clean) + "</code>"
		}
	}
	for _, h := range []string{"站点", "大小", "评分", "状态", "进度", "做种"} {
		if strings.Contains(hint, h) && len([]rune(clean)) <= 32 {
			return "<b>" + EscapeRichHTML(clean) + "</b>"
		}
	}
	return inlineMarkdownToRichHTML(clean)
}

func renderKVTableHTML(rows []kvPair) string {
	var shortRows, wideRows []kvPair
	for _, r := range rows {
		hint := normalizeKeyHint(r.key)
		isTag := strings.Contains(hint, "标签") || hint == "tag" || hint == "tags"
		if !isTag && displayWidth(r.key) <= 10 && displayWidth(r.val) <= 14 {
			shortRows = append(shortRows, r)
		} else {
			wideRows = append(wideRows, r)
		}
	}

	var sb strings.Builder
	if len(rows) >= 4 && len(shortRows) >= 2 {
		sb.WriteString("<table bordered striped compact>")
		pairEnd := (len(shortRows) / 2) * 2
		for i := 0; i < pairEnd; i += 2 {
			r1, r2 := shortRows[i], shortRows[i+1]
			sb.WriteString("<tr><td>" + EscapeRichHTML(r1.key) + "</td><td>" + formatKVValueHTML(r1.key, r1.val) + "</td>")
			sb.WriteString("<td>" + EscapeRichHTML(r2.key) + "</td><td>" + formatKVValueHTML(r2.key, r2.val) + "</td></tr>")
		}
		for _, w := range wideRows {
			sb.WriteString(`<tr><td>` + EscapeRichHTML(w.key) + `</td><td colspan="3">` + formatKVValueHTML(w.key, w.val) + `</td></tr>`)
		}
		if pairEnd < len(shortRows) {
			rem := shortRows[len(shortRows)-1]
			sb.WriteString(`<tr><td>` + EscapeRichHTML(rem.key) + `</td><td colspan="3">` + formatKVValueHTML(rem.key, rem.val) + `</td></tr>`)
		}
		sb.WriteString("</table>")
		return sb.String()
	}

	sb.WriteString("<table striped compact>")
	for _, r := range rows {
		sb.WriteString("<tr><td>" + EscapeRichHTML(r.key) + "</td><td>" + formatKVValueHTML(r.key, r.val) + "</td></tr>")
	}
	sb.WriteString("</table>")
	return sb.String()
}

// RenderRichButtonRowsHTML 将按钮矩阵渲染为 Rich Message 内置 <tg-button-row> 胶囊行。
func RenderRichButtonRowsHTML(buttons [][]RichButton, allowExtended bool) string {
	var rows []string
	for _, row := range buttons {
		var tags []string
		for _, btn := range row {
			if len(tags) >= 8 || strings.TrimSpace(btn.Text) == "" {
				continue
			}
			label := EscapeRichHTML(btn.Text)
			style := strings.ToLower(strings.TrimSpace(btn.Style))
			styleAttr := ""
			if allowExtended && validRichButtonStyles[style] {
				styleAttr = fmt.Sprintf(` style="%s"`, style)
			}
			switch {
			case strings.TrimSpace(btn.URL) != "":
				if !isSafeButtonURL(btn.URL) {
					continue
				}
				if style == "link" {
					styleAttr = ""
				}
				tags = append(tags, fmt.Sprintf(`<tg-button type="url"%s url="%s">%s</tg-button>`, styleAttr, EscapeRichHTML(btn.URL), label))
			case strings.TrimSpace(btn.CopyText) != "":
				if !allowExtended {
					if strings.TrimSpace(btn.CallbackData) != "" {
						tags = append(tags, fmt.Sprintf(`<tg-button type="callback_data" data="%s">%s</tg-button>`, EscapeRichHTML(btn.CallbackData), label))
					}
					continue
				}
				if style == "link" {
					styleAttr = ""
				}
				tags = append(tags, fmt.Sprintf(`<tg-button type="copy_text"%s text="%s">%s</tg-button>`, styleAttr, EscapeRichHTML(btn.CopyText), label))
			case btn.Disabled && allowExtended:
				if style == "link" {
					styleAttr = ""
				}
				tags = append(tags, fmt.Sprintf(`<tg-button type="disabled"%s>%s</tg-button>`, styleAttr, label))
			case strings.TrimSpace(btn.CallbackData) != "":
				tags = append(tags, fmt.Sprintf(`<tg-button type="callback_data"%s data="%s">%s</tg-button>`, styleAttr, EscapeRichHTML(btn.CallbackData), label))
			}
		}
		if len(tags) > 0 {
			rows = append(rows, "<tg-button-row>"+strings.Join(tags, "")+"</tg-button-row>")
		}
	}
	return strings.Join(rows, "\n")
}

// BuildInlineKeyboard 将按钮矩阵序列化为 Telegram InlineKeyboardMarkup JSON 结构。
// allowExtended=false 时自动剥离 style / copy_text / disabled 扩展字段以兼容旧版 Bot API 网关。
func BuildInlineKeyboard(buttons [][]RichButton, allowExtended bool) map[string]any {
	if len(buttons) == 0 {
		return nil
	}
	var kb [][]map[string]any
	for _, row := range buttons {
		var outRow []map[string]any
		for _, btn := range row {
			if strings.TrimSpace(btn.Text) == "" {
				continue
			}
			item := map[string]any{"text": btn.Text}
			switch {
			case strings.TrimSpace(btn.URL) != "":
				if !isSafeButtonURL(btn.URL) {
					continue
				}
				item["url"] = strings.TrimSpace(btn.URL)
			case strings.TrimSpace(btn.CopyText) != "":
				if allowExtended {
					item["copy_text"] = map[string]string{"text": strings.TrimSpace(btn.CopyText)}
				} else if strings.TrimSpace(btn.CallbackData) != "" {
					item["callback_data"] = strings.TrimSpace(btn.CallbackData)
				} else {
					continue
				}
			case btn.Disabled:
				if allowExtended {
					item["disabled"] = map[string]any{}
				} else if strings.TrimSpace(btn.CallbackData) != "" {
					item["callback_data"] = strings.TrimSpace(btn.CallbackData)
				} else {
					continue
				}
			case strings.TrimSpace(btn.CallbackData) != "":
				item["callback_data"] = strings.TrimSpace(btn.CallbackData)
			default:
				continue
			}
			if allowExtended {
				if st := strings.ToLower(strings.TrimSpace(btn.Style)); validInlineButtonStyles[st] {
					item["style"] = st
				}
			}
			outRow = append(outRow, item)
		}
		if len(outRow) > 0 {
			kb = append(kb, outRow)
		}
	}
	if len(kb) == 0 {
		return nil
	}
	return map[string]any{"inline_keyboard": kb}
}

// ActionButtonsToRich 将 L0 domain.ActionButton 矩阵转换为 RichButton 矩阵。
func ActionButtonsToRich(buttons [][]domain.ActionButton) [][]RichButton {
	if len(buttons) == 0 {
		return nil
	}
	out := make([][]RichButton, 0, len(buttons))
	for _, row := range buttons {
		r := make([]RichButton, 0, len(row))
		for _, b := range row {
			r = append(r, RichButton{
				Text:         b.Text,
				CallbackData: b.CallbackData,
				URL:          b.URL,
			})
		}
		if len(r) > 0 {
			out = append(out, r)
		}
	}
	return out
}

// SplitRichHTMLBalanced 使用标签栈平衡算法安全切分超长 HTML，自动闭合当前段未闭合标签并在下一段续开。
// 绝不劈断 <tag> 或 &entity;，并在续开 <details> 时自动补合法 <summary>续</summary>。
func SplitRichHTMLBalanced(content string, maxChars int) []string {
	return SplitRichHTMLBalancedWithFirstLimit(content, 0, maxChars)
}

// SplitRichHTMLBalancedWithFirstLimit 支持首段独立长度上限（例如 sendPhoto caption 1024 与后续 sendMessage 3900）。
func SplitRichHTMLBalancedWithFirstLimit(content string, firstMaxChars, maxChars int) []string {
	if maxChars <= 0 {
		maxChars = TelegramRichSafeChars
	}
	firstLimit := maxChars
	if firstMaxChars > 0 {
		firstLimit = firstMaxChars
	}
	if len([]rune(content)) <= firstLimit {
		return []string{content}
	}

	type openTag struct {
		name string
		raw  string
	}
	tokens := reHTMLToken.FindAllString(content, -1)
	var (
		chunks     []string
		openStack  []openTag
		curParts   []string
		curRuneLen int
	)

	activeLimit := func() int {
		if len(chunks) == 0 && firstMaxChars > 0 {
			return firstMaxChars
		}
		return maxChars
	}

	closingSuffix := func() string {
		var sb strings.Builder
		for i := len(openStack) - 1; i >= 0; i-- {
			sb.WriteString("</")
			sb.WriteString(openStack[i].name)
			sb.WriteByte('>')
		}
		return sb.String()
	}

	openingPrefix := func() string {
		hasSummary := false
		for _, t := range openStack {
			if t.name == "summary" {
				hasSummary = true
				break
			}
		}
		var sb strings.Builder
		for _, t := range openStack {
			sb.WriteString(t.raw)
			if t.name == "details" && !hasSummary {
				sb.WriteString("<summary>续</summary>")
			}
		}
		return sb.String()
	}

	flush := func() {
		if len(curParts) == 0 {
			return
		}
		chunk := strings.Join(curParts, "") + closingSuffix()
		if strings.TrimSpace(chunk) != "" {
			chunks = append(chunks, chunk)
		}
		prefix := openingPrefix()
		if prefix != "" {
			curParts = []string{prefix}
			curRuneLen = len([]rune(prefix))
		} else {
			curParts = nil
			curRuneLen = 0
		}
	}

	for _, tok := range tokens {
		tokLen := len([]rune(tok))
		if strings.HasPrefix(tok, "<") && strings.HasSuffix(tok, ">") {
			m := reTagHeader.FindStringSubmatch(tok)
			isClosing := len(m) >= 3 && m[1] == "/"
			tagName := ""
			if len(m) >= 3 {
				tagName = strings.ToLower(m[2])
			}
			isSelfClosing := strings.HasSuffix(tok, "/>") || voidHTMLTags[tagName]

			switch {
			case isClosing && tagName != "":
				curParts = append(curParts, tok)
				curRuneLen += tokLen
				for i := len(openStack) - 1; i >= 0; i-- {
					if openStack[i].name == tagName {
						openStack = append(openStack[:i], openStack[i+1:]...)
						break
					}
				}
			case tagName != "" && !isSelfClosing:
				reserved := len([]rune(closingSuffix())) + len([]rune("</"+tagName+">"))
				if len(curParts) > 0 && curRuneLen+tokLen+reserved > activeLimit() {
					flush()
				}
				curParts = append(curParts, tok)
				curRuneLen += tokLen
				openStack = append(openStack, openTag{name: tagName, raw: tok})
			default:
				reserved := len([]rune(closingSuffix()))
				if len(curParts) > 0 && curRuneLen+tokLen+reserved > activeLimit() {
					flush()
				}
				curParts = append(curParts, tok)
				curRuneLen += tokLen
			}
			continue
		}

		if strings.HasPrefix(tok, "&") && strings.HasSuffix(tok, ";") {
			reserved := len([]rune(closingSuffix()))
			if len(curParts) > 0 && curRuneLen+tokLen+reserved > activeLimit() {
				flush()
			}
			curParts = append(curParts, tok)
			curRuneLen += tokLen
			continue
		}

		rem := []rune(tok)
		for len(rem) > 0 {
			reserved := len([]rune(closingSuffix()))
			avail := activeLimit() - curRuneLen - reserved
			if avail <= 0 {
				if len(curParts) > 0 && strings.Join(curParts, "") != openingPrefix() {
					flush()
					avail = activeLimit() - curRuneLen - len([]rune(closingSuffix()))
				}
				if avail <= 0 {
					avail = max(1, len(rem))
				}
			}
			if len(rem) <= avail {
				part := string(rem)
				curParts = append(curParts, part)
				curRuneLen += len(rem)
				break
			}
			splitAt := avail
			for i := avail - 1; i > 0; i-- {
				if rem[i] == '\n' {
					splitAt = i
					break
				}
			}
			piece := string(rem[:splitAt])
			if piece != "" {
				curParts = append(curParts, piece)
				curRuneLen += len([]rune(piece))
			}
			rem = rem[splitAt:]
			for len(rem) > 0 && rem[0] == '\n' {
				rem = rem[1:]
			}
			flush()
		}
	}

	if len(curParts) > 0 && (strings.Join(curParts, "") != openingPrefix() || len(chunks) == 0) {
		chunk := strings.Join(curParts, "") + closingSuffix()
		if strings.TrimSpace(chunk) != "" {
			chunks = append(chunks, chunk)
		}
	}
	if len(chunks) == 0 {
		return []string{content}
	}
	return chunks
}

// DowngradeRichHTMLToLegacyHTML 将 Rich HTML 降级为经典 Telegram parse_mode="HTML" 合法标签集。
// 严格遵守禁令：绝不输出任何 <blockquote> 标签（details / aside 一律转为安全文本段落结构）。
func DowngradeRichHTMLToLegacyHTML(richHTML string) string {
	if strings.TrimSpace(richHTML) == "" {
		return ""
	}
	text := SanitizeForbiddenRichTags(richHTML)
	text = reTGButtonRow.ReplaceAllString(text, "")
	text = reImgTag.ReplaceAllString(text, "")
	text = reTGButton.ReplaceAllString(text, "<b>$1</b>")

	// 表格降级为紧凑可读行
	text = reTableBlock.ReplaceAllStringFunc(text, func(m string) string {
		sub := reTableBlock.FindStringSubmatch(m)
		if len(sub) < 2 {
			return ""
		}
		rows := reTRBlock.FindAllStringSubmatch(sub[1], -1)
		var lines []string
		var headers []string
		for idx, r := range rows {
			ths := reTHBlock.FindAllStringSubmatch(r[1], -1)
			if len(ths) > 0 && idx == 0 {
				for _, th := range ths {
					headers = append(headers, strings.TrimSpace(th[1]))
				}
				continue
			}
			tds := reTDBlock.FindAllStringSubmatch(r[1], -1)
			if len(tds) == 0 {
				continue
			}
			vals := make([]string, 0, len(tds))
			for _, td := range tds {
				vals = append(vals, strings.TrimSpace(td[1]))
			}
			switch {
			case len(vals) == 2 && len(headers) == 0:
				lines = append(lines, vals[0]+"："+vals[1])
			case len(vals) == 4 && len(headers) == 0:
				lines = append(lines, vals[0]+"："+vals[1]+" · "+vals[2]+"："+vals[3])
			default:
				lines = append(lines, strings.Join(vals, " · "))
			}
		}
		return strings.Join(lines, "\n") + "\n"
	})

	// <details> 降级为安全粗体标题 + ▎ 引用前缀段落（严禁生成 <blockquote>）
	text = reDetailsWithSum.ReplaceAllStringFunc(text, func(m string) string {
		sub := reDetailsWithSum.FindStringSubmatch(m)
		if len(sub) < 3 {
			return ""
		}
		return "<b>" + strings.TrimSpace(sub[1]) + "</b>\n▎ " + strings.TrimSpace(sub[2]) + "\n"
	})
	text = reDetailsPlain.ReplaceAllStringFunc(text, func(m string) string {
		sub := reDetailsPlain.FindStringSubmatch(m)
		if len(sub) < 2 {
			return ""
		}
		return "▎ " + strings.TrimSpace(sub[1]) + "\n"
	})

	text = reFooterBlock.ReplaceAllString(text, "<i>$1</i>\n")
	text = reParagraphBlock.ReplaceAllString(text, "$1\n")
	text = reBRTag.ReplaceAllString(text, "\n")
	text = reHRTag.ReplaceAllString(text, "\n")

	// 剥离所有非经典白名单标签（白名单中已剔除 blockquote）
	text = reHTMLTagAll.ReplaceAllStringFunc(text, func(tag string) string {
		m := reHTMLTagAll.FindStringSubmatch(tag)
		if len(m) < 3 {
			return ""
		}
		name := strings.ToLower(m[2])
		if legacyAllowedHTMLTags[name] {
			return tag
		}
		return ""
	})
	text = reBlockquoteAny.ReplaceAllString(text, "")
	text = reMultiNewline.ReplaceAllString(text, "\n\n")
	return strings.TrimSpace(text)
}

// StripHTMLToPlainText 将任意 HTML 降级为干净纯文本（终极兜底）。
func StripHTMLToPlainText(rawHTML string) string {
	legacy := DowngradeRichHTMLToLegacyHTML(rawHTML)
	noTags := reHTMLTagAll.ReplaceAllString(legacy, "")
	return strings.TrimSpace(html.UnescapeString(noTags))
}

// DetectImageMeta 根据图片字节头魔数推断合法图片文件名与 MIME 类型（拦截 HTML 报错页等非图片字节）。
func DetectImageMeta(imageBytes []byte) (filename string, mimeType string, valid bool) {
	if len(imageBytes) < 4 {
		return "", "", false
	}
	if len(imageBytes) >= 8 &&
		imageBytes[0] == 0x89 && imageBytes[1] == 'P' && imageBytes[2] == 'N' && imageBytes[3] == 'G' &&
		imageBytes[4] == '\r' && imageBytes[5] == '\n' && imageBytes[6] == 0x1a && imageBytes[7] == '\n' {
		return "cover.png", "image/png", true
	}
	if len(imageBytes) >= 6 &&
		(string(imageBytes[:6]) == "GIF87a" || string(imageBytes[:6]) == "GIF89a") {
		return "cover.gif", "image/gif", true
	}
	if len(imageBytes) >= 12 &&
		string(imageBytes[:4]) == "RIFF" && string(imageBytes[8:12]) == "WEBP" {
		return "cover.webp", "image/webp", true
	}
	if imageBytes[0] == 0xff && imageBytes[1] == 0xd8 && imageBytes[2] == 0xff {
		return "cover.jpg", "image/jpeg", true
	}
	return "", "", false
}

// StripRichMediaHTML 移除 Rich HTML 中的 <img> 标签，用于图片被拒后的纯富文本降级重发。
func StripRichMediaHTML(richHTML string) string {
	return strings.TrimSpace(reImgTag.ReplaceAllString(richHTML, ""))
}

// StripRichMediaMarkdown 移除 Rich Markdown 中的图片语法与 <img> 标签。
func StripRichMediaMarkdown(richMD string) string {
	out := reMDImageLine.ReplaceAllString(richMD, "")
	out = reImgTag.ReplaceAllString(out, "")
	return strings.TrimSpace(out)
}

// HasRichMediaContent 判断 Rich 片段中是否包含图片引用或 cover 附件引用。
func HasRichMediaContent(content string, isMarkdown bool) bool {
	if strings.Contains(content, "tg://photo?id=cover") || reImgTagDetect.MatchString(content) {
		return true
	}
	if isMarkdown && reMDImageLine.MatchString(content) {
		return true
	}
	return false
}

// DowngradeRichButtonsInHTML 原地剥离单个分段中 <tg-button> 的扩展字段（style/copy_text/disabled/icon_custom_emoji_id）。
func DowngradeRichButtonsInHTML(richHTML string, buttons [][]RichButton) string {
	if !strings.Contains(strings.ToLower(richHTML), "<tg-button") {
		return richHTML
	}
	copyFallbackPair := make(map[[2]string]string)
	copyFallbackLabel := make(map[string]string)
	for _, row := range buttons {
		for _, btn := range row {
			if strings.TrimSpace(btn.CopyText) == "" || strings.TrimSpace(btn.CallbackData) == "" {
				continue
			}
			label := strings.TrimSpace(btn.Text)
			copyText := strings.TrimSpace(btn.CopyText)
			if label != "" && copyText != "" {
				copyFallbackPair[[2]string{label, copyText}] = btn.CallbackData
			}
			if label != "" {
				if _, exists := copyFallbackLabel[label]; !exists {
					copyFallbackLabel[label] = btn.CallbackData
				}
			}
		}
	}

	out := reTGButtonFull.ReplaceAllStringFunc(richHTML, func(m string) string {
		sub := reTGButtonFull.FindStringSubmatch(m)
		if len(sub) < 3 {
			return m
		}
		attrs := sub[1]
		inner := sub[2]
		btnType := ""
		if tm := reTGButtonAttrType.FindStringSubmatch(attrs); len(tm) >= 3 {
			btnType = strings.ToLower(strings.TrimSpace(firstNonEmpty(tm[1], tm[2])))
		}
		switch btnType {
		case "disabled":
			return ""
		case "copy_text":
			copyVal := ""
			if txm := reTGButtonAttrText.FindStringSubmatch(attrs); len(txm) >= 3 {
				copyVal = strings.TrimSpace(html.UnescapeString(firstNonEmpty(txm[1], txm[2])))
			}
			labelVal := strings.TrimSpace(html.UnescapeString(reHTMLTagAll.ReplaceAllString(inner, "")))
			cb := copyFallbackPair[[2]string{labelVal, copyVal}]
			if cb == "" {
				cb = copyFallbackLabel[labelVal]
			}
			if cb != "" {
				return fmt.Sprintf(`<tg-button type="callback_data" data="%s">%s</tg-button>`, EscapeRichHTML(cb), inner)
			}
			return ""
		default:
			cleanedAttrs := reTGButtonExtAttr.ReplaceAllString(attrs, "")
			return "<tg-button" + cleanedAttrs + ">" + inner + "</tg-button>"
		}
	})
	out = reEmptyButtonRow.ReplaceAllString(out, "\n")
	out = reMultiNewline.ReplaceAllString(out, "\n\n")
	return strings.TrimSpace(out)
}

// SplitRichMarkdownBalanced 按代码块围栏感知的方式安全切分超长 Rich Markdown。
func SplitRichMarkdownBalanced(content string, maxChars int) []string {
	if maxChars <= 0 {
		maxChars = TelegramRichSafeChars
	}
	if len([]rune(content)) <= maxChars {
		return []string{content}
	}
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.SplitAfter(normalized, "\n")
	var (
		chunks        []string
		curLines      []string
		curLen        int
		inFence       bool
		fenceChar     byte
		fenceLen      int
		fenceOpenLine string
	)
	flush := func(closeFence bool) {
		text := strings.TrimRight(strings.Join(curLines, ""), "\n")
		if closeFence && fenceChar != 0 && fenceLen > 0 {
			marker := strings.Repeat(string(fenceChar), fenceLen)
			if text != "" {
				text += "\n" + marker
			} else {
				text = marker
			}
		}
		if strings.TrimSpace(text) != "" {
			chunks = append(chunks, text)
		}
		curLines = nil
		curLen = 0
	}

	for _, line := range lines {
		trimmed := strings.TrimLeft(line, " \t")
		fm := reMDFenceStart.FindStringSubmatch(trimmed)
		isOpen, isClose := false, false
		var nextChar byte
		var nextLen int
		if len(fm) >= 2 {
			marker := fm[1]
			if !inFence {
				isOpen = true
				nextChar = marker[0]
				nextLen = len(marker)
			} else if marker[0] == fenceChar && len(marker) >= fenceLen && strings.TrimSpace(trimmed[len(marker):]) == "" {
				isClose = true
			}
		}
		reserve := 0
		if isOpen {
			reserve = 1 + nextLen
		} else if inFence && !isClose {
			reserve = 1 + fenceLen
		}

		lineRunes := len([]rune(line))
		if len(curLines) > 0 && curLen+lineRunes+reserve > maxChars {
			flush(inFence)
			if inFence {
				reopen := fenceOpenLine + "\n"
				curLines = []string{reopen}
				curLen = len([]rune(reopen))
			}
		}
		if isOpen {
			inFence = true
			fenceChar = nextChar
			fenceLen = nextLen
			fenceOpenLine = strings.TrimRight(line, "\r\n")
		}
		if lineRunes > maxChars-curLen-reserve && !isOpen && !isClose {
			rem := []rune(line)
			for len(rem) > 0 {
				avail := maxChars - curLen - reserve
				if avail <= 0 {
					flush(inFence)
					if inFence {
						reopen := fenceOpenLine + "\n"
						curLines = []string{reopen}
						curLen = len([]rune(reopen))
					}
					avail = max(1, maxChars-curLen-reserve)
				}
				if len(rem) <= avail {
					curLines = append(curLines, string(rem))
					curLen += len(rem)
					break
				}
				curLines = append(curLines, string(rem[:avail]))
				curLen += avail
				rem = rem[avail:]
				flush(inFence)
				if inFence {
					reopen := fenceOpenLine + "\n"
					curLines = []string{reopen}
					curLen = len([]rune(reopen))
				}
			}
			continue
		}
		curLines = append(curLines, line)
		curLen += lineRunes
		if isClose {
			inFence = false
			fenceChar = 0
			fenceLen = 0
			fenceOpenLine = ""
		}
	}
	if len(curLines) > 0 {
		flush(inFence)
	}
	if len(chunks) == 0 {
		return []string{content}
	}
	return chunks
}

// RenderMarkdownToSafeRichHTML 将自由 Markdown 转换为安全可预览/可降级的 Rich HTML（绝不输出 h1-h6 或 blockquote）。
func RenderMarkdownToSafeRichHTML(markdownText string) string {
	raw := strings.TrimSpace(strings.ReplaceAll(markdownText, "\r\n", "\n"))
	if raw == "" {
		return ""
	}
	lines := strings.Split(raw, "\n")
	var blocks []string
	for idx := 0; idx < len(lines); {
		stripped := strings.TrimSpace(lines[idx])
		if stripped == "" {
			idx++
			continue
		}
		if strings.HasPrefix(stripped, "```") {
			var codeLines []string
			idx++
			for idx < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[idx]), "```") {
				codeLines = append(codeLines, lines[idx])
				idx++
			}
			if idx < len(lines) {
				idx++
			}
			blocks = append(blocks, "<pre><code>"+EscapeRichHTML(strings.Join(codeLines, "\n"))+"</code></pre>")
			continue
		}
		if reMDHRRule.MatchString(stripped) {
			blocks = append(blocks, "<hr/>")
			idx++
			continue
		}
		if hm := reMDHeadingLine.FindStringSubmatch(stripped); len(hm) >= 2 {
			blocks = append(blocks, "<p><b>"+inlineMarkdownToRichHTML(strings.TrimSpace(hm[1]))+"</b></p>")
			idx++
			continue
		}
		if reMDUnorderedItem.MatchString(lines[idx]) {
			var items []string
			for idx < len(lines) && reMDUnorderedItem.MatchString(lines[idx]) {
				itemText := strings.TrimSpace(reMDUnorderedItem.ReplaceAllString(lines[idx], ""))
				items = append(items, "<li>"+inlineMarkdownToRichHTML(itemText)+"</li>")
				idx++
			}
			blocks = append(blocks, "<ul>"+strings.Join(items, "")+"</ul>")
			continue
		}
		if reMDOrderedItem.MatchString(lines[idx]) {
			var items []string
			for idx < len(lines) && reMDOrderedItem.MatchString(lines[idx]) {
				itemText := strings.TrimSpace(reMDOrderedItem.ReplaceAllString(lines[idx], ""))
				items = append(items, "<li>"+inlineMarkdownToRichHTML(itemText)+"</li>")
				idx++
			}
			blocks = append(blocks, "<ol>"+strings.Join(items, "")+"</ol>")
			continue
		}
		if strings.HasPrefix(stripped, ">") {
			var quoteLines []string
			for idx < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[idx]), ">") {
				q := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(lines[idx]), ">"))
				quoteLines = append(quoteLines, inlineMarkdownToRichHTML(q))
				idx++
			}
			blocks = append(blocks, "<p>"+strings.Join(quoteLines, "<br>")+"</p>")
			continue
		}
		var paraLines []string
		for idx < len(lines) {
			cur := strings.TrimSpace(lines[idx])
			if cur == "" || strings.HasPrefix(cur, "```") || strings.HasPrefix(cur, ">") ||
				reMDHeadingLine.MatchString(cur) || reMDUnorderedItem.MatchString(lines[idx]) ||
				reMDOrderedItem.MatchString(lines[idx]) || reMDHRRule.MatchString(cur) {
				break
			}
			paraLines = append(paraLines, inlineMarkdownToRichHTML(cur))
			idx++
		}
		if len(paraLines) > 0 {
			blocks = append(blocks, "<p>"+strings.Join(paraLines, "<br>")+"</p>")
		}
	}
	return strings.Join(blocks, "\n")
}

// RichPreparedContent 描述可直接交给 sendRichMessage 分段与降级链路的内容载荷。
type RichPreparedContent struct {
	Content      string
	IsMarkdown   bool
	FallbackHTML string
	UsesCover    bool
}

// BuildRichMessageContent 按优先级组装 Telegram Rich Message 载荷：
// 1. 自定义 msg.RichHTML（经 SanitizeForbiddenRichTags 净化，未自带 <img> 时自动前置封面图）
// 2. 自定义 msg.RichMarkdown（未自带图片时自动前置封面图）
// 3. 自动卡片 BuildRichHTMLCard（当存在封面字节时使用 tg://photo?id=cover 走 multipart 附件上传）
func BuildRichMessageContent(msg domain.NotificationMessage, hasCoverBytes bool, buttons [][]RichButton, allowExtended bool) RichPreparedContent {
	var coverHTML, coverMD string
	if hasCoverBytes {
		coverHTML = `<img src="tg://photo?id=cover"/>`
		coverMD = "![](tg://photo?id=cover)"
	} else if isSafeHTTPURL(msg.Image) {
		safeURL := strings.TrimSpace(msg.Image)
		coverHTML = fmt.Sprintf(`<img src="%s"/>`, EscapeRichHTML(safeURL))
		coverMD = fmt.Sprintf("![](%s)", safeURL)
	}

	// 1. 自定义 RichHTML 优先
	if customHTML := strings.TrimSpace(msg.RichHTML); customHTML != "" {
		sanitized := SanitizeForbiddenRichTags(customHTML)
		var parts []string
		if coverHTML != "" && !reImgTagDetect.MatchString(sanitized) {
			parts = append(parts, coverHTML)
		}
		parts = append(parts, sanitized)
		finalHTML := strings.Join(parts, "\n")
		if len(buttons) > 0 {
			if rowsHTML := RenderRichButtonRowsHTML(buttons, allowExtended); rowsHTML != "" {
				if loc := reFooterBlock.FindStringIndex(finalHTML); loc != nil && loc[1] == len(finalHTML) {
					finalHTML = strings.TrimRight(finalHTML[:loc[0]], "\n") + "\n" + rowsHTML + "\n" + finalHTML[loc[0]:]
				} else {
					finalHTML += "\n" + rowsHTML
				}
			}
		}
		return RichPreparedContent{
			Content:      finalHTML,
			IsMarkdown:   false,
			FallbackHTML: finalHTML,
			UsesCover:    hasCoverBytes && strings.Contains(finalHTML, "tg://photo?id=cover"),
		}
	}

	// 2. 自定义 RichMarkdown 次优
	if customMD := strings.TrimSpace(msg.RichMarkdown); customMD != "" {
		var parts []string
		if coverMD != "" && !strings.Contains(customMD, "![") && !reImgTagDetect.MatchString(customMD) {
			parts = append(parts, coverMD)
		}
		parts = append(parts, customMD)
		finalMD := strings.Join(parts, "\n\n")
		fallback := RenderMarkdownToSafeRichHTML(customMD)
		if fallback == "" {
			fallback = BuildRichHTMLCard(msg.Title, msg.Text, RichRenderOptions{TorrentLink: msg.Link})
		}
		return RichPreparedContent{
			Content:      finalMD,
			IsMarkdown:   true,
			FallbackHTML: fallback,
			UsesCover:    hasCoverBytes && strings.Contains(finalMD, "tg://photo?id=cover"),
		}
	}

	// 3. 通用卡片自动构造
	cardOpts := RichRenderOptions{
		TorrentLink:   msg.Link,
		ExplicitHTML:  strings.EqualFold(strings.TrimSpace(msg.ParseMode), "html"),
		AllowExtended: allowExtended,
		Buttons:       buttons,
	}
	if !hasCoverBytes {
		cardOpts.ImageURL = msg.Image
	}
	cardHTML := BuildRichHTMLCard(msg.Title, msg.Text, cardOpts)
	if hasCoverBytes && !reImgTagDetect.MatchString(cardHTML) {
		cardHTML = coverHTML + "\n" + cardHTML
	}
	return RichPreparedContent{
		Content:      cardHTML,
		IsMarkdown:   false,
		FallbackHTML: cardHTML,
		UsesCover:    hasCoverBytes && strings.Contains(cardHTML, "tg://photo?id=cover"),
	}
}

// BuildPlainLegacyHTML 为 ForcePlain 或传统模式构造安全经典 HTML 正文（保持普通模板标题+正文风格，无 blockquote）。
func BuildPlainLegacyHTML(msg domain.NotificationMessage) string {
	title := strings.TrimSpace(msg.Title)
	text := strings.TrimSpace(msg.Text)
	parseMode := strings.ToLower(strings.TrimSpace(msg.ParseMode))

	if title == "" && text == "" {
		if strings.TrimSpace(msg.RichHTML) != "" {
			return DowngradeRichHTMLToLegacyHTML(msg.RichHTML)
		}
		if strings.TrimSpace(msg.RichMarkdown) != "" {
			return DowngradeRichHTMLToLegacyHTML(RenderMarkdownToSafeRichHTML(msg.RichMarkdown))
		}
		return "-"
	}

	var parts []string
	if title != "" {
		parts = append(parts, "<b>"+EscapeRichHTML(title)+"</b>")
	}
	if text != "" {
		if parseMode == "html" {
			parts = append(parts, DowngradeRichHTMLToLegacyHTML(text))
		} else {
			parts = append(parts, EscapeRichHTML(text))
		}
	}
	res := strings.TrimSpace(strings.Join(parts, "\n"))
	if res == "" {
		return "-"
	}
	return res
}
