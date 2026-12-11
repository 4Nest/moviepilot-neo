package notify

import (
	"fmt"
	"html"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// TelegramRichHTMLMaxChars Telegram Bot API 10.1+ 官方 Rich HTML 字符硬上限。
	TelegramRichHTMLMaxChars = 32768
	jinjaExprPlaceholderRune = '\ue000'
)

var (
	telegramRichInlineTags = map[string]bool{
		"a": true, "b": true, "strong": true, "i": true, "em": true,
		"u": true, "ins": true, "s": true, "strike": true, "del": true,
		"code": true, "mark": true, "sub": true, "sup": true,
		"tg-spoiler": true, "tg-reference": true, "tg-emoji": true,
		"tg-time": true, "tg-math": true, "tg-button": true, "br": true,
	}
	telegramRichBlockTags = map[string]bool{
		"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
		"p": true, "pre": true, "footer": true, "hr": true,
		"ul": true, "ol": true, "li": true, "input": true,
		"blockquote": true, "cite": true, "aside": true,
		"img": true, "video": true, "audio": true, "tg-document": true,
		"figure": true, "figcaption": true, "tg-map": true,
		"tg-collage": true, "tg-slideshow": true,
		"table": true, "caption": true, "tr": true, "th": true, "td": true,
		"details": true, "summary": true, "tg-math-block": true, "tg-button-row": true,
	}
	telegramRichVoidTags = map[string]bool{
		"br": true, "hr": true, "img": true, "input": true,
	}
	telegramRichHeadingTags = map[string]bool{
		"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	}
	telegramRichAllowedHrefPrefixes = []string{
		"http://", "https://", "mailto:", "tel:", "tg://", "#",
	}
	reJinjaAllTokens = regexp.MustCompile(`(?s)(\{#.*?#\}|\{%.*?%\}|\{\{.*?\}\})`)
	reCtrlCharsStrip = regexp.MustCompile(`[\x00-\x1f\x7f]+`)
	reDiagLineStrip  = regexp.MustCompile(`第\s*\d+\s*行`)
	reDiagPrefStrip  = regexp.MustCompile(`^（[^）]+渲染结果）`)
	reDiagLenStrip   = regexp.MustCompile(`（当前\s*\d+\s*字符）`)
	reSpacesCollapse = regexp.MustCompile(`\s+`)
)

func isTelegramRichAllowedTag(tag string) bool {
	return telegramRichInlineTags[tag] || telegramRichBlockTags[tag]
}

// stripJinjaPreservingPositions 剥离 Jinja2 注释/语句/表达式并严格保留原行列偏移：
// - {# ... #} 与 {% ... %} 的非换行字符替换为空格；
// - {{ ... }} 的非换行字符替换为私有区占位符，使静态 HTML 检查能识别动态属性值（如 href）。
func stripJinjaPreservingPositions(templateText string) string {
	return reJinjaAllTokens.ReplaceAllStringFunc(templateText, func(tok string) string {
		fill := ' '
		if strings.HasPrefix(tok, "{{") {
			fill = jinjaExprPlaceholderRune
		}
		var sb strings.Builder
		sb.Grow(len(tok))
		for _, r := range tok {
			if r == '\n' {
				sb.WriteByte('\n')
			} else {
				sb.WriteRune(fill)
			}
		}
		return sb.String()
	})
}

func normalizeDiagKey(message string) string {
	s := reDiagLineStrip.ReplaceAllString(message, "")
	s = reDiagPrefStrip.ReplaceAllString(s, "")
	s = reDiagLenStrip.ReplaceAllString(s, "")
	return strings.TrimSpace(reSpacesCollapse.ReplaceAllString(s, " "))
}

type htmlOpenEntry struct {
	tag       string
	line      int
	col       int
	isAllowed bool
}

type htmlAttrKV struct {
	name string
	val  string
}

// ValidateTelegramRichHTML 严格对照 Telegram Bot API 10.1+ 官方 Rich HTML 规范校验 HTML 文本，
// 返回 (errors, warnings)，每条均包含精确的 1-based line 与 column。
func ValidateTelegramRichHTML(htmlText string, allowTemplatePlaceholders bool, checkMaxLength bool) (errs []TemplateDiagnostic, warns []TemplateDiagnostic) {
	var stack []htmlOpenEntry
	n := len(htmlText)
	i := 0
	line := 1
	col := 1

	advanceRune := func() rune {
		r, size := utf8.DecodeRuneInString(htmlText[i:])
		i += size
		if r == '\n' {
			line++
			col = 1
		} else {
			col++
		}
		return r
	}

	findEnclosingTableCell := func() string {
		for k := len(stack) - 1; k >= 0; k-- {
			if stack[k].tag == "td" || stack[k].tag == "th" {
				return stack[k].tag
			}
		}
		return ""
	}

	validateAnchorHref := func(attrs []htmlAttrKV, openLine, openCol int) {
		hrefFound := false
		for _, attr := range attrs {
			if strings.ToLower(attr.name) != "href" {
				continue
			}
			hrefFound = true
			unescaped := html.UnescapeString(attr.val)
			cleaned := strings.TrimSpace(reCtrlCharsStrip.ReplaceAllString(unescaped, ""))
			if allowTemplatePlaceholders && strings.HasPrefix(cleaned, string(jinjaExprPlaceholderRune)) {
				continue
			}
			if cleaned == "" {
				errs = append(errs, makeDiagnostic(openLine, openCol, "<a> 标签的 href 属性不能为空", "error", ""))
				continue
			}
			low := strings.ToLower(cleaned)
			allowed := false
			for _, p := range telegramRichAllowedHrefPrefixes {
				if strings.HasPrefix(low, p) {
					allowed = true
					break
				}
			}
			if !allowed {
				preview := cleaned
				if rs := []rune(preview); len(rs) > 48 {
					preview = string(rs[:48]) + "…"
				}
				errs = append(errs, makeDiagnostic(
					openLine, openCol,
					fmt.Sprintf("<a> 标签 href 协议不受支持（仅允许 http://、https://、mailto:、tel:、tg://、#）：%s", preview),
					"error", "",
				))
			}
		}
		if !hrefFound {
			warns = append(warns, makeDiagnostic(openLine, openCol, "<a> 标签缺少 href 属性，链接将无法点击", "warning", ""))
		}
	}

	for i < n {
		if htmlText[i] != '<' {
			advanceRune()
			continue
		}
		startIdx := i
		startLine, startCol := line, col

		// HTML 注释 <!-- ... -->
		if strings.HasPrefix(htmlText[i:], "<!--") {
			endIdx := strings.Index(htmlText[i+4:], "-->")
			if endIdx < 0 {
				errs = append(errs, makeDiagnostic(startLine, startCol, "存在未闭合的 HTML 注释 <!--", "error", ""))
				break
			}
			target := i + 4 + endIdx + 3
			for i < target {
				advanceRune()
			}
			continue
		}

		// 检查是否像标签起始（<tag 或 </tag）
		if i+1 >= n {
			advanceRune()
			continue
		}
		nextCh := htmlText[i+1]
		isClosing := nextCh == '/'
		nameProbe := i + 1
		if isClosing {
			nameProbe++
		}
		if nameProbe >= n || !((htmlText[nameProbe] >= 'a' && htmlText[nameProbe] <= 'z') || (htmlText[nameProbe] >= 'A' && htmlText[nameProbe] <= 'Z')) {
			// 普通小于号文本（如 1 < 2），直接跳过
			advanceRune()
			continue
		}

		// 扫描完整标签直到 '>'（跳过属性引号内的 '>'）
		advanceRune() // '<'
		if isClosing {
			advanceRune() // '/'
		}
		tagStart := i
		for i < n {
			c := htmlText[i]
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' {
				advanceRune()
			} else {
				break
			}
		}
		tagLower := strings.ToLower(htmlText[tagStart:i])

		// 解析属性直到 '>' 或遇到下一个非法 '<' 或 EOF
		var attrs []htmlAttrKV
		selfClosing := false
		closedOK := false
		brokenTag := false

		for i < n {
			// 跳过空白
			for i < n && unicode.IsSpace(rune(htmlText[i])) {
				advanceRune()
			}
			if i >= n {
				brokenTag = true
				break
			}
			if htmlText[i] == '>' {
				advanceRune()
				closedOK = true
				break
			}
			if htmlText[i] == '/' && i+1 < n && htmlText[i+1] == '>' {
				advanceRune()
				advanceRune()
				selfClosing = true
				closedOK = true
				break
			}
			if htmlText[i] == '<' {
				// 遇到新标签起始，当前标签未完整闭合
				brokenTag = true
				break
			}
			// 读取属性名
			aStart := i
			for i < n && !unicode.IsSpace(rune(htmlText[i])) && htmlText[i] != '=' && htmlText[i] != '>' && htmlText[i] != '/' && htmlText[i] != '<' {
				advanceRune()
			}
			attrName := htmlText[aStart:i]
			if attrName == "" {
				advanceRune()
				continue
			}
			for i < n && unicode.IsSpace(rune(htmlText[i])) {
				advanceRune()
			}
			attrVal := ""
			if i < n && htmlText[i] == '=' {
				advanceRune()
				for i < n && unicode.IsSpace(rune(htmlText[i])) {
					advanceRune()
				}
				if i < n && (htmlText[i] == '"' || htmlText[i] == '\'') {
					q := htmlText[i]
					advanceRune()
					vStart := i
					for i < n && htmlText[i] != q {
						advanceRune()
					}
					attrVal = htmlText[vStart:i]
					if i < n && htmlText[i] == q {
						advanceRune()
					} else {
						brokenTag = true
						break
					}
				} else {
					vStart := i
					for i < n && !unicode.IsSpace(rune(htmlText[i])) && htmlText[i] != '>' && htmlText[i] != '<' {
						advanceRune()
					}
					attrVal = htmlText[vStart:i]
				}
			}
			attrs = append(attrs, htmlAttrKV{name: attrName, val: attrVal})
		}

		if brokenTag || !closedOK {
			snippet := strings.TrimSpace(htmlText[startIdx:i])
			if rs := []rune(snippet); len(rs) > 32 {
				snippet = string(rs[:32])
			}
			errs = append(errs, makeDiagnostic(startLine, startCol, "存在未完整闭合的 HTML 标签语法："+snippet, "error", ""))
			continue
		}

		if isClosing {
			if telegramRichVoidTags[tagLower] {
				errs = append(errs, makeDiagnostic(startLine, startCol, fmt.Sprintf("自闭合标签 <%s> 不需要闭合标签 </%s>", tagLower, tagLower), "error", ""))
				continue
			}
			if len(stack) == 0 {
				var msg string
				if !isTelegramRichAllowedTag(tagLower) {
					msg = fmt.Sprintf("不支持的 Telegram Rich HTML 标签 </%s>", tagLower)
				} else {
					msg = fmt.Sprintf("多余的闭合标签 </%s>，缺少对应的开始标签", tagLower)
				}
				errs = append(errs, makeDiagnostic(startLine, startCol, msg, "error", ""))
				continue
			}
			if stack[len(stack)-1].tag == tagLower {
				stack = stack[:len(stack)-1]
				continue
			}
			matchIdx := -1
			for k := len(stack) - 1; k >= 0; k-- {
				if stack[k].tag == tagLower {
					matchIdx = k
					break
				}
			}
			if matchIdx >= 0 {
				unclosedAbove := append([]htmlOpenEntry(nil), stack[matchIdx+1:]...)
				stack = stack[:matchIdx]
				for k := len(unclosedAbove) - 1; k >= 0; k-- {
					entry := unclosedAbove[k]
					if entry.isAllowed {
						errs = append(errs, makeDiagnostic(
							startLine, startCol,
							fmt.Sprintf("标签闭合错位：期望 </%s>（第 %d 行打开），但遇到 </%s>", entry.tag, entry.line, tagLower),
							"error", "",
						))
					}
				}
				continue
			}
			var msg string
			if !isTelegramRichAllowedTag(tagLower) {
				msg = fmt.Sprintf("不支持的 Telegram Rich HTML 标签 </%s>", tagLower)
			} else {
				top := stack[len(stack)-1]
				msg = fmt.Sprintf("错位的闭合标签 </%s>，当前待闭合标签为 <%s>（第 %d 行）", tagLower, top.tag, top.line)
			}
			errs = append(errs, makeDiagnostic(startLine, startCol, msg, "error", ""))
			continue
		}

		// 开始标签校验
		if !isTelegramRichAllowedTag(tagLower) {
			errs = append(errs, makeDiagnostic(startLine, startCol, fmt.Sprintf("不支持的 Telegram Rich HTML 标签 <%s>", tagLower), "error", ""))
			if !selfClosing && !telegramRichVoidTags[tagLower] {
				stack = append(stack, htmlOpenEntry{tag: tagLower, line: startLine, col: startCol, isAllowed: false})
			}
			continue
		}

		if telegramRichBlockTags[tagLower] {
			if cell := findEnclosingTableCell(); cell != "" {
				errs = append(errs, makeDiagnostic(
					startLine, startCol,
					fmt.Sprintf("表格单元格 <%s> 内不允许嵌套块级标签 <%s>（Telegram Rich HTML 规范限制）", cell, tagLower),
					"error", "",
				))
			}
		}

		if tagLower == "a" {
			validateAnchorHref(attrs, startLine, startCol)
		}

		if telegramRichHeadingTags[tagLower] {
			warns = append(warns, makeDiagnostic(
				startLine, startCol,
				fmt.Sprintf("<%s> 在 Telegram macOS 客户端易显示为大号衬线宋体，建议改用 <p><b>...</b></p>", tagLower),
				"warning", "",
			))
		}
		if tagLower == "blockquote" {
			warns = append(warns, makeDiagnostic(
				startLine, startCol,
				"<blockquote> 在部分客户端深浅主题下易引发视觉冲突，建议改用 <p><b>...</b><br>...</p>",
				"warning", "",
			))
		}

		if !selfClosing && !telegramRichVoidTags[tagLower] {
			stack = append(stack, htmlOpenEntry{tag: tagLower, line: startLine, col: startCol, isAllowed: true})
		}
	}

	// 未闭合标签收尾检查
	for _, entry := range stack {
		if entry.isAllowed {
			errs = append(errs, makeDiagnostic(
				entry.line, entry.col,
				fmt.Sprintf("标签 <%s> 未闭合，缺少 </%s>", entry.tag, entry.tag),
				"error", "",
			))
		}
	}

	if checkMaxLength && utf8.RuneCountInString(htmlText) > TelegramRichHTMLMaxChars {
		// 找到超过上限的字节偏移用于行列定位
		runeCount := 0
		byteOff := len(htmlText)
		for idx := range htmlText {
			if runeCount == TelegramRichHTMLMaxChars {
				byteOff = idx
				break
			}
			runeCount++
		}
		overLine, overCol := offsetToLineCol(htmlText, byteOff)
		errs = append(errs, makeDiagnostic(
			overLine, overCol,
			fmt.Sprintf("Telegram Rich HTML 长度超出 %d 字符上限（当前 %d 字符）", TelegramRichHTMLMaxChars, utf8.RuneCountInString(htmlText)),
			"error", "",
		))
	}

	return errs, warns
}
