package notify

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	TemplateTypeDownloadAdded     = "downloadAdded"
	TemplateTypeOrganizeSuccess   = "organizeSuccess"
	TemplateTypeSubscribeAdded    = "subscribeAdded"
	TemplateTypeSubscribeComplete = "subscribeComplete"
)

var (
	validTemplateTypes = map[string]bool{
		TemplateTypeDownloadAdded:     true,
		TemplateTypeOrganizeSuccess:   true,
		TemplateTypeSubscribeAdded:    true,
		TemplateTypeSubscribeComplete: true,
	}
	templateTypeToCategory = map[string]string{
		TemplateTypeDownloadAdded:     "资源下载",
		TemplateTypeOrganizeSuccess:   "整理入库",
		TemplateTypeSubscribeAdded:    "订阅",
		TemplateTypeSubscribeComplete: "订阅",
	}
	plainTemplateFields = map[string]bool{
		"title": true, "text": true, "image": true, "link": true, "parse_mode": true,
	}
	allTemplateFields = map[string]bool{
		"title": true, "text": true, "image": true, "link": true, "parse_mode": true,
		"telegram_rich_html": true, "telegram_rich_markdown": true,
	}
	legacyTitleOnlySubscribeAddedTemplates = map[string]bool{
		"{'title': '{{ title_year }}{% if season_fmt %} {{ season_fmt }}{% endif %} 已添加订阅'}": true,
		"{'title': '{{ title_year }}{% if season %} {{ season }}{% endif %} 已添加订阅'}":         true,
	}
)

// IsValidTemplateType 判断模板类型键是否属于 4 套标准业务通知模板。
func IsValidTemplateType(templateType string) bool {
	return validTemplateTypes[strings.TrimSpace(templateType)]
}

// NotificationCategoryForTemplate 返回模板类型对应的中文通知分类名（资源下载/整理入库/订阅）。
func NotificationCategoryForTemplate(templateType string) string {
	return templateTypeToCategory[strings.TrimSpace(templateType)]
}

// DefaultNotificationTemplate 返回与旧版 1:1 对齐的 4 套默认通知模板（Python 字典字面量格式）。
func DefaultNotificationTemplate(templateType string) string {
	switch strings.TrimSpace(templateType) {
	case TemplateTypeOrganizeSuccess:
		return "{\n" +
			"    'title': '{{ title_year }}'\n" +
			"            '{% if season_episode %} {{ season_episode }}{% endif %} 已入库',\n" +
			"    'text': '{% if vote_average %}评分：{{ vote_average }}，{% endif %}'\n" +
			"            '{% if type %}类型：{{ type }}，{% endif %}'\n" +
			"            '{% if category %}类别：{{ category }}，{% endif %}'\n" +
			"            '{% if resource_term %}质量：{{ resource_term }}，{% endif %}'\n" +
			"            '共{{ file_count }}个文件，大小：{{ total_size }}'\n" +
			"            '{% if err_msg %}，以下文件处理失败：{{ err_msg }}{% endif %}'\n" +
			"}"
	case TemplateTypeDownloadAdded:
		return "{\n" +
			"    'title': '{{ title_year }}'\n" +
			"            '{% if download_episodes %}{% if season_fmt %} {{ season_fmt }}{% endif %} {{ download_episodes }}{% elif season_episode %} {{ season_episode }}{% endif %} 开始下载',\n" +
			"    'text': '{% if site_name %}站点：{{ site_name }}{% endif %}'\n" +
			"            '{% if site_name and resource_term %}\\n{% endif %}'\n" +
			"            '{% if resource_term %}质量：{{ resource_term }}{% endif %}'\n" +
			"            '{% if (site_name or resource_term) and size %}\\n{% endif %}'\n" +
			"            '{% if size %}大小：{{ size }}{% endif %}'\n" +
			"            '{% if (site_name or resource_term or size) and torrent_title %}\\n{% endif %}'\n" +
			"            '{% if torrent_title %}种子：{{ torrent_title }}{% endif %}'\n" +
			"            '{% if (site_name or resource_term or size or torrent_title) and pubdate %}\\n{% endif %}'\n" +
			"            '{% if pubdate %}发布时间：{{ pubdate }}{% endif %}'\n" +
			"            '{% if (site_name or resource_term or size or torrent_title or pubdate) and freedate %}\\n{% endif %}'\n" +
			"            '{% if freedate %}免费时间：{{ freedate }}{% endif %}'\n" +
			"            '{% if (site_name or resource_term or size or torrent_title or pubdate or freedate) and seeders %}\\n{% endif %}'\n" +
			"            '{% if seeders %}做种数：{{ seeders }}{% endif %}'\n" +
			"            '{% if (site_name or resource_term or size or torrent_title or pubdate or freedate or seeders) and volume_factor %}\\n{% endif %}'\n" +
			"            '{% if volume_factor %}促销：{{ volume_factor }}{% endif %}'\n" +
			"            '{% if (site_name or resource_term or size or torrent_title or pubdate or freedate or seeders or volume_factor) and hit_and_run %}\\n{% endif %}'\n" +
			"            '{% if hit_and_run %}Hit&Run：{{ hit_and_run }}{% endif %}'\n" +
			"            '{% if (site_name or resource_term or size or torrent_title or pubdate or freedate or seeders or volume_factor or hit_and_run) and labels %}\\n{% endif %}'\n" +
			"            '{% if labels %}标签：{{ labels }}{% endif %}'\n" +
			"            '{% if (site_name or resource_term or size or torrent_title or pubdate or freedate or seeders or volume_factor or hit_and_run or labels) and description %}\\n{% endif %}'\n" +
			"            '{% if description %}描述：{{ description }}{% endif %}'\n" +
			"}"
	case TemplateTypeSubscribeAdded:
		return "{\n" +
			"    'title': '{{ title_year }}'\n" +
			"            '{% if season_fmt %} {{ season_fmt }}{% endif %} 已添加订阅',\n" +
			"    'text': '{% if type %}类型：{{ type }}{% endif %}'\n" +
			"            '{% if type and category %}\\n{% endif %}'\n" +
			"            '{% if category %}类别：{{ category }}{% endif %}'\n" +
			"            '{% if (type or category) and vote_average %}\\n{% endif %}'\n" +
			"            '{% if vote_average %}评分：{{ vote_average }}{% endif %}'\n" +
			"            '{% if (type or category or vote_average) and username %}\\n{% endif %}'\n" +
			"            '{% if username %}来自用户：{{ username }}{% endif %}'\n" +
			"            '{% if (type or category or vote_average or username) and actors %}\\n{% endif %}'\n" +
			"            '{% if actors %}演员：{{ actors }}{% endif %}'\n" +
			"            '{% if (type or category or vote_average or username or actors) and overview %}\\n{% endif %}'\n" +
			"            '{% if overview %}简介：{{ overview }}{% endif %}'\n" +
			"}"
	case TemplateTypeSubscribeComplete:
		return "{\n" +
			"    'title': '{{ title_year }}'\n" +
			"            '{% if season_fmt %} {{ season_fmt }}{% endif %} 已完成{{ msgstr }}',\n" +
			"    'text': '{% if vote_average %}评分：{{ vote_average }}{% endif %}'\n" +
			"            '{% if vote_average and username %}，{% endif %}'\n" +
			"            '{% if username %}来自用户：{{ username }}{% endif %}'\n" +
			"            '{% if (vote_average or username) and actors %}\\n{% endif %}'\n" +
			"            '{% if actors %}演员：{{ actors }}{% endif %}'\n" +
			"            '{% if (vote_average or username or actors) and overview %}\\n{% endif %}'\n" +
			"            '{% if overview %}简介：{{ overview }}{% endif %}'\n" +
			"}"
	default:
		return ""
	}
}

// RepairLegacyNotificationTemplates 仅当 subscribeAdded 命中历史无正文默认串时自动补全，绝不覆写用户自定义模板。
func RepairLegacyNotificationTemplates(raw map[string]any) (map[string]any, bool) {
	if raw == nil {
		return map[string]any{}, false
	}
	out := make(map[string]any, len(raw))
	for k, v := range raw {
		out[k] = v
	}
	if subVal, ok := out[TemplateTypeSubscribeAdded].(string); ok {
		if legacyTitleOnlySubscribeAddedTemplates[strings.TrimSpace(subVal)] {
			out[TemplateTypeSubscribeAdded] = DefaultNotificationTemplate(TemplateTypeSubscribeAdded)
			return out, true
		}
	}
	return out, false
}

// ==================== Python 字典字面量精确解析器（兼容 JSON 与多行隐式拼接） ====================

// DictKeySpan 记录字典字面量中某键与值在源码中的 1-based 行列范围。
type DictKeySpan struct {
	KeyLine    int
	KeyCol     int
	ValLine    int
	ValEndLine int
}

// DuplicateKeyHit 记录重复定义的键位置。
type DuplicateKeyHit struct {
	Key  string
	Line int
	Col  int
}

// NonStringKeyHit 记录非字符串键位置。
type NonStringKeyHit struct {
	Line int
	Col  int
}

// ParsedTemplateDict 承载从 Python 字典字面量或 JSON 解析出的键值与源码位置信息。
type ParsedTemplateDict struct {
	Values        map[string]any
	OrderedKeys   []string
	Spans         map[string]DictKeySpan
	DuplicateKeys []DuplicateKeyHit
	NonStringKeys []NonStringKeyHit
}

type pyDictErr struct {
	line int
	col  int
	msg  string
}

func (e *pyDictErr) Error() string {
	return e.msg
}

type pyParser struct {
	src  string
	pos  int
	line int
	col  int
}

func newPyParser(src string) *pyParser {
	return &pyParser{src: src, pos: 0, line: 1, col: 1}
}

func (p *pyParser) eof() bool {
	return p.pos >= len(p.src)
}

func (p *pyParser) peekByte() byte {
	if p.pos >= len(p.src) {
		return 0
	}
	return p.src[p.pos]
}

func (p *pyParser) advanceRune() rune {
	r, sz := utf8.DecodeRuneInString(p.src[p.pos:])
	p.pos += sz
	if r == '\n' {
		p.line++
		p.col = 1
	} else {
		p.col++
	}
	return r
}

func (p *pyParser) skipWSAndComments() {
	for !p.eof() {
		ch := p.peekByte()
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			p.advanceRune()
			continue
		}
		if ch == '#' {
			for !p.eof() && p.peekByte() != '\n' {
				p.advanceRune()
			}
			continue
		}
		// 支持行续行反斜杠
		if ch == '\\' && p.pos+1 < len(p.src) && (p.src[p.pos+1] == '\n' || (p.src[p.pos+1] == '\r' && p.pos+2 < len(p.src) && p.src[p.pos+2] == '\n')) {
			p.advanceRune()
			if p.peekByte() == '\r' {
				p.advanceRune()
			}
			if p.peekByte() == '\n' {
				p.advanceRune()
			}
			continue
		}
		break
	}
}

func (p *pyParser) isStringStart() bool {
	if p.eof() {
		return false
	}
	ch := p.peekByte()
	if ch == '\'' || ch == '"' {
		return true
	}
	if (ch == 'r' || ch == 'R' || ch == 'u' || ch == 'U') && p.pos+1 < len(p.src) && (p.src[p.pos+1] == '\'' || p.src[p.pos+1] == '"') {
		return true
	}
	return false
}

func (p *pyParser) parseSingleStringPart() (string, *pyDictErr) {
	startLine, startCol := p.line, p.col
	isRaw := false
	ch := p.peekByte()
	if ch == 'r' || ch == 'R' {
		isRaw = true
		p.advanceRune()
	} else if ch == 'u' || ch == 'U' {
		p.advanceRune()
	}
	quote := p.peekByte()
	if quote != '\'' && quote != '"' {
		return "", &pyDictErr{line: startLine, col: startCol, msg: "期望字符串引号"}
	}
	triple := false
	if p.pos+2 < len(p.src) && p.src[p.pos+1] == quote && p.src[p.pos+2] == quote {
		triple = true
		p.advanceRune()
		p.advanceRune()
		p.advanceRune()
	} else {
		p.advanceRune()
	}

	var sb strings.Builder
	for !p.eof() {
		if triple {
			if p.pos+2 < len(p.src) && p.src[p.pos] == quote && p.src[p.pos+1] == quote && p.src[p.pos+2] == quote {
				p.advanceRune()
				p.advanceRune()
				p.advanceRune()
				return sb.String(), nil
			}
		} else {
			if p.peekByte() == quote {
				p.advanceRune()
				return sb.String(), nil
			}
			if p.peekByte() == '\n' || p.peekByte() == '\r' {
				return "", &pyDictErr{line: startLine, col: startCol, msg: "单行字符串字面量未闭合"}
			}
		}
		if p.peekByte() == '\\' && !isRaw {
			p.advanceRune()
			if p.eof() {
				return "", &pyDictErr{line: startLine, col: startCol, msg: "字符串转义未完整结束"}
			}
			esc := p.advanceRune()
			switch esc {
			case 'n':
				sb.WriteByte('\n')
			case 'r':
				sb.WriteByte('\r')
			case 't':
				sb.WriteByte('\t')
			case 'b':
				sb.WriteByte('\b')
			case 'f':
				sb.WriteByte('\f')
			case '\\':
				sb.WriteByte('\\')
			case '\'':
				sb.WriteByte('\'')
			case '"':
				sb.WriteByte('"')
			case '\n':
				// 反斜杠续行
			case '\r':
				if !p.eof() && p.peekByte() == '\n' {
					p.advanceRune()
				}
			case 'x':
				if p.pos+2 <= len(p.src) {
					hexStr := p.src[p.pos : p.pos+2]
					if v, err := strconv.ParseUint(hexStr, 16, 8); err == nil {
						p.advanceRune()
						p.advanceRune()
						sb.WriteByte(byte(v))
						continue
					}
				}
				sb.WriteString(`\x`)
			case 'u':
				if p.pos+4 <= len(p.src) {
					hexStr := p.src[p.pos : p.pos+4]
					if v, err := strconv.ParseUint(hexStr, 16, 32); err == nil {
						for k := 0; k < 4; k++ {
							p.advanceRune()
						}
						sb.WriteRune(rune(v))
						continue
					}
				}
				sb.WriteString(`\u`)
			case 'U':
				if p.pos+8 <= len(p.src) {
					hexStr := p.src[p.pos : p.pos+8]
					if v, err := strconv.ParseUint(hexStr, 16, 32); err == nil {
						for k := 0; k < 8; k++ {
							p.advanceRune()
						}
						sb.WriteRune(rune(v))
						continue
					}
				}
				sb.WriteString(`\U`)
			default:
				sb.WriteByte('\\')
				sb.WriteRune(esc)
			}
			continue
		}
		if p.peekByte() == '\\' && isRaw && p.pos+1 < len(p.src) && p.src[p.pos+1] == quote {
			sb.WriteRune(p.advanceRune())
			sb.WriteRune(p.advanceRune())
			continue
		}
		sb.WriteRune(p.advanceRune())
	}
	return "", &pyDictErr{line: startLine, col: startCol, msg: "字符串字面量未闭合"}
}

func (p *pyParser) parseStringConcat() (val string, startLine, startCol, endLine int, err *pyDictErr) {
	p.skipWSAndComments()
	startLine, startCol = p.line, p.col
	var sb strings.Builder
	count := 0
	for p.isStringStart() {
		part, perr := p.parseSingleStringPart()
		if perr != nil {
			return "", startLine, startCol, p.line, perr
		}
		sb.WriteString(part)
		endLine = p.line
		count++
		p.skipWSAndComments()
	}
	if count == 0 {
		return "", startLine, startCol, p.line, &pyDictErr{line: startLine, col: startCol, msg: "期望字符串字面量"}
	}
	return sb.String(), startLine, startCol, endLine, nil
}

func (p *pyParser) parseLiteralValue() (val any, startLine, startCol, endLine int, err *pyDictErr) {
	p.skipWSAndComments()
	startLine, startCol = p.line, p.col
	if p.eof() {
		return nil, startLine, startCol, startLine, &pyDictErr{line: startLine, col: startCol, msg: "意外的文件结尾"}
	}
	if p.isStringStart() {
		return p.parseStringConcat()
	}
	ch := p.peekByte()
	// 兼容括号包裹的多行隐式字符串拼接: ('a'\n 'b')
	if ch == '(' {
		p.advanceRune()
		p.skipWSAndComments()
		if p.isStringStart() {
			s, _, _, el, serr := p.parseStringConcat()
			if serr != nil {
				return nil, startLine, startCol, el, serr
			}
			p.skipWSAndComments()
			if !p.eof() && p.peekByte() == ')' {
				p.advanceRune()
				return s, startLine, startCol, p.line, nil
			}
			return nil, p.line, p.col, p.line, &pyDictErr{line: p.line, col: p.col, msg: "括号字符串缺少闭合 ')'"}
		}
		return nil, startLine, startCol, p.line, &pyDictErr{line: startLine, col: startCol, msg: "不支持的非字符串元组/表达式值"}
	}
	if ch == '[' {
		p.advanceRune()
		var list []any
		for {
			p.skipWSAndComments()
			if !p.eof() && p.peekByte() == ']' {
				p.advanceRune()
				return list, startLine, startCol, p.line, nil
			}
			item, _, _, _, ierr := p.parseLiteralValue()
			if ierr != nil {
				return nil, startLine, startCol, p.line, ierr
			}
			list = append(list, item)
			p.skipWSAndComments()
			if !p.eof() && p.peekByte() == ',' {
				p.advanceRune()
				continue
			}
			if !p.eof() && p.peekByte() == ']' {
				p.advanceRune()
				return list, startLine, startCol, p.line, nil
			}
			return nil, p.line, p.col, p.line, &pyDictErr{line: p.line, col: p.col, msg: "列表缺少逗号或闭合 ']'"}
		}
	}
	if ch == '{' {
		sub, serr := p.parseDict()
		if serr != nil {
			return nil, startLine, startCol, p.line, serr
		}
		return sub.Values, startLine, startCol, p.line, nil
	}
	if ch == '-' || ch == '+' || (ch >= '0' && ch <= '9') {
		numStart := p.pos
		if ch == '-' || ch == '+' {
			p.advanceRune()
		}
		hasDigit := false
		for !p.eof() && p.peekByte() >= '0' && p.peekByte() <= '9' {
			hasDigit = true
			p.advanceRune()
		}
		isFloat := false
		if !p.eof() && p.peekByte() == '.' {
			isFloat = true
			p.advanceRune()
			for !p.eof() && p.peekByte() >= '0' && p.peekByte() <= '9' {
				hasDigit = true
				p.advanceRune()
			}
		}
		if !hasDigit {
			return nil, startLine, startCol, p.line, &pyDictErr{line: startLine, col: startCol, msg: "无效数字字面量"}
		}
		numText := p.src[numStart:p.pos]
		if isFloat {
			f, ferr := strconv.ParseFloat(numText, 64)
			if ferr != nil {
				return nil, startLine, startCol, p.line, &pyDictErr{line: startLine, col: startCol, msg: "无效浮点数字面量"}
			}
			return f, startLine, startCol, p.line, nil
		}
		n, nerr := strconv.ParseInt(numText, 10, 64)
		if nerr != nil {
			return nil, startLine, startCol, p.line, &pyDictErr{line: startLine, col: startCol, msg: "无效整数字面量"}
		}
		return n, startLine, startCol, p.line, nil
	}
	if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_' {
		idStart := p.pos
		for !p.eof() && ((p.peekByte() >= 'a' && p.peekByte() <= 'z') || (p.peekByte() >= 'A' && p.peekByte() <= 'Z') || (p.peekByte() >= '0' && p.peekByte() <= '9') || p.peekByte() == '_') {
			p.advanceRune()
		}
		word := p.src[idStart:p.pos]
		switch word {
		case "None", "null":
			return nil, startLine, startCol, p.line, nil
		case "True", "true":
			return true, startLine, startCol, p.line, nil
		case "False", "false":
			return false, startLine, startCol, p.line, nil
		default:
			return nil, startLine, startCol, p.line, &pyDictErr{
				line: startLine,
				col:  startCol,
				msg:  fmt.Sprintf("普通模板必须是合法的 Python 字面量字典（不允许标识符/表达式 %q）", word),
			}
		}
	}
	return nil, startLine, startCol, p.line, &pyDictErr{line: startLine, col: startCol, msg: fmt.Sprintf("Python 字典语法错误：意外字符 %q", string(ch))}
}

func (p *pyParser) parseDict() (*ParsedTemplateDict, *pyDictErr) {
	p.skipWSAndComments()
	startLine, startCol := p.line, p.col
	if p.eof() || p.peekByte() != '{' {
		return nil, &pyDictErr{
			line: startLine,
			col:  startCol,
			msg:  "普通模板必须是 Python 字典格式（例如 {'title': '...', 'text': '...'}）",
		}
	}
	p.advanceRune() // '{'

	out := &ParsedTemplateDict{
		Values: make(map[string]any),
		Spans:  make(map[string]DictKeySpan),
	}
	for {
		p.skipWSAndComments()
		if p.eof() {
			return nil, &pyDictErr{line: startLine, col: startCol, msg: "Python 字典未闭合，缺少 '}'"}
		}
		if p.peekByte() == '}' {
			p.advanceRune()
			return out, nil
		}

		keyVal, keyLine, keyCol, _, kerr := p.parseLiteralValue()
		if kerr != nil {
			return nil, kerr
		}
		p.skipWSAndComments()
		if p.eof() || p.peekByte() != ':' {
			return nil, &pyDictErr{line: p.line, col: p.col, msg: "Python 字典键值对缺少冒号 ':'"}
		}
		p.advanceRune() // ':'

		val, valLine, _, valEndLine, verr := p.parseLiteralValue()
		if verr != nil {
			return nil, verr
		}
		if ks, ok := keyVal.(string); ok {
			if _, exists := out.Values[ks]; exists {
				out.DuplicateKeys = append(out.DuplicateKeys, DuplicateKeyHit{Key: ks, Line: keyLine, Col: keyCol})
			} else {
				out.OrderedKeys = append(out.OrderedKeys, ks)
			}
			out.Values[ks] = val
			out.Spans[ks] = DictKeySpan{
				KeyLine:    keyLine,
				KeyCol:     keyCol,
				ValLine:    valLine,
				ValEndLine: max(valLine, valEndLine),
			}
		} else {
			out.NonStringKeys = append(out.NonStringKeys, NonStringKeyHit{Line: keyLine, Col: keyCol})
		}

		p.skipWSAndComments()
		if !p.eof() && p.peekByte() == ',' {
			p.advanceRune()
			continue
		}
		if !p.eof() && p.peekByte() == '}' {
			p.advanceRune()
			return out, nil
		}
		return nil, &pyDictErr{line: p.line, col: p.col, msg: "Python 字典条目之间缺少逗号 ',' 或闭合 '}'"}
	}
}

// ParseTemplateDictLiteral 解析 Python 字典字面量（兼容 JSON 对象、多行隐式字符串拼接与转义）。
func ParseTemplateDictLiteral(raw string) (*ParsedTemplateDict, *pyDictErr) {
	p := newPyParser(raw)
	p.skipWSAndComments()
	if p.eof() {
		return nil, &pyDictErr{line: 1, col: 1, msg: "普通模板不能为空"}
	}
	res, err := p.parseDict()
	if err != nil {
		return nil, err
	}
	p.skipWSAndComments()
	if !p.eof() {
		return nil, &pyDictErr{line: p.line, col: p.col, msg: "Python 字典末尾存在多余内容"}
	}
	return res, nil
}

func formatPythonStringLiteral(s string) string {
	var sb strings.Builder
	sb.WriteByte('\'')
	for _, r := range s {
		switch r {
		case '\\':
			sb.WriteString(`\\`)
		case '\'':
			sb.WriteString(`\'`)
		case '\n':
			sb.WriteString(`\n`)
		case '\r':
			sb.WriteString(`\r`)
		case '\t':
			sb.WriteString(`\t`)
		default:
			sb.WriteRune(r)
		}
	}
	sb.WriteByte('\'')
	return sb.String()
}

// FormatPythonTemplateDict 将模板字典格式化为易读、稳定且 100% 兼容 Python ast.literal_eval 的字典字面量。
func FormatPythonTemplateDict(orderedKeys []string, mapping map[string]any) string {
	if len(mapping) == 0 {
		return "{}"
	}
	keys := make([]string, 0, len(mapping))
	seen := make(map[string]bool, len(mapping))
	for _, k := range orderedKeys {
		if _, ok := mapping[k]; ok && !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	var extra []string
	for k := range mapping {
		if !seen[k] {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	keys = append(keys, extra...)

	var lines []string
	lines = append(lines, "{")
	for idx, k := range keys {
		v := mapping[k]
		var valLit string
		if v == nil {
			valLit = "None"
		} else {
			valLit = formatPythonStringLiteral(fmt.Sprint(v))
		}
		comma := ","
		if idx == len(keys)-1 {
			comma = ""
		}
		lines = append(lines, fmt.Sprintf("    %s: %s%s", formatPythonStringLiteral(k), valLit, comma))
	}
	lines = append(lines, "}")
	return strings.Join(lines, "\n")
}

// SplitNotificationTemplateParts 将任意存量模板值（Python 字典字面量、JSON 字符串或结构化对象）
// 无损拆分为 (plainTemplate, richHTML)。
func SplitNotificationTemplateParts(raw any) (string, string) {
	switch x := raw.(type) {
	case nil:
		return "{}", ""
	case map[string]any:
		plainMap := make(map[string]any)
		var ordered []string
		addField := func(k string, v any) {
			if v == nil {
				return
			}
			s := fmt.Sprint(v)
			plainMap[k] = s
			ordered = append(ordered, k)
		}
		if t, ok := x["title"]; ok && t != nil {
			addField("title", t)
		} else if t, ok := x["title_template"]; ok && t != nil {
			addField("title", t)
		}
		if tx, ok := x["text"]; ok && tx != nil {
			addField("text", tx)
		} else if tx, ok := x["text_template"]; ok && tx != nil {
			addField("text", tx)
		}
		for _, k := range []string{"image", "link", "parse_mode", "telegram_rich_markdown"} {
			if v, ok := x[k]; ok && v != nil {
				addField(k, v)
			}
		}
		richHTML := ""
		if rh, ok := x["telegram_rich_html"]; ok && rh != nil {
			richHTML = fmt.Sprint(rh)
		}
		return FormatPythonTemplateDict(ordered, plainMap), richHTML

	case string:
		trimmed := strings.TrimSpace(x)
		if trimmed == "" {
			return "{}", ""
		}
		parsed, err := ParseTemplateDictLiteral(trimmed)
		if err != nil {
			return trimmed, ""
		}
		// 兼容旧版前端存入的 JSON 对象带 title_template / text_template 键
		if _, hasTitleTpl := parsed.Values["title_template"]; hasTitleTpl {
			return SplitNotificationTemplateParts(parsed.Values)
		}
		if _, hasTextTpl := parsed.Values["text_template"]; hasTextTpl {
			return SplitNotificationTemplateParts(parsed.Values)
		}
		richVal, hasRich := parsed.Values["telegram_rich_html"]
		if !hasRich {
			return trimmed, ""
		}
		richHTML := ""
		if richVal != nil {
			richHTML = fmt.Sprint(richVal)
		}
		plainMap := make(map[string]any, len(parsed.Values))
		var ordered []string
		for _, k := range parsed.OrderedKeys {
			if k == "telegram_rich_html" {
				continue
			}
			plainMap[k] = parsed.Values[k]
			ordered = append(ordered, k)
		}
		return FormatPythonTemplateDict(ordered, plainMap), richHTML
	default:
		return "{}", ""
	}
}

// MergeNotificationTemplateParts 校验并合并 plainTemplate 与可选 richHTML 为向后兼容的 Python 字典字面量。
func MergeNotificationTemplateParts(plainTemplate, richHTML string, dropEmbeddedRichWhenEmpty bool) (string, error) {
	plainRaw := strings.TrimSpace(plainTemplate)
	if plainRaw == "" {
		return "", errors.New("普通模板不能为空")
	}
	if len(plainRaw) > TemplateMaxLength {
		return "", fmt.Errorf("普通模板长度超过上限（%d 字符）", TemplateMaxLength)
	}
	parsed, perr := ParseTemplateDictLiteral(plainRaw)
	if perr != nil {
		return "", fmt.Errorf("普通模板必须是合法的 Python 字典格式：%s", perr.msg)
	}
	if len(parsed.NonStringKeys) > 0 {
		return "", errors.New("模板字典的键必须为字符串")
	}
	var unknown []string
	for k := range parsed.Values {
		if !allTemplateFields[k] {
			unknown = append(unknown, k)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return "", fmt.Errorf("通知模板包含未知字段：%s", strings.Join(unknown, ", "))
	}
	for k, v := range parsed.Values {
		if v == nil {
			continue
		}
		sv, ok := v.(string)
		if !ok {
			return "", fmt.Errorf("通知模板.%s 必须为字符串", k)
		}
		if diags := AuditJinjaTemplate(sv); len(diags) > 0 {
			return "", fmt.Errorf("通知模板.%s：%s", k, diags[0].Message)
		}
	}

	cleanedRich := strings.TrimSpace(richHTML)
	if cleanedRich == "" {
		if dropEmbeddedRichWhenEmpty {
			if _, hasEmb := parsed.Values["telegram_rich_html"]; hasEmb {
				nextMap := make(map[string]any, len(parsed.Values))
				var ordered []string
				for _, k := range parsed.OrderedKeys {
					if k == "telegram_rich_html" {
						continue
					}
					nextMap[k] = parsed.Values[k]
					ordered = append(ordered, k)
				}
				return FormatPythonTemplateDict(ordered, nextMap), nil
			}
		}
		return plainRaw, nil
	}

	if diags := AuditJinjaTemplate(cleanedRich); len(diags) > 0 {
		return "", fmt.Errorf("通知模板.telegram_rich_html：%s", diags[0].Message)
	}
	merged := make(map[string]any, len(parsed.Values)+1)
	ordered := make([]string, 0, len(parsed.OrderedKeys)+1)
	for _, k := range parsed.OrderedKeys {
		merged[k] = parsed.Values[k]
		ordered = append(ordered, k)
	}
	if _, exists := merged["telegram_rich_html"]; !exists {
		ordered = append(ordered, "telegram_rich_html")
	}
	merged["telegram_rich_html"] = cleanedRich
	return FormatPythonTemplateDict(ordered, merged), nil
}

// ==================== 普通模板 -> Telegram Rich Message HTML 自动转译器 ====================

var (
	reSimpleIdent      = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.]*$`)
	rePlainKVLine      = regexp.MustCompile(`(?s)^([^\n:：]{1,24}?)\s*[:：]\s*(.+)$`)
	reTopIfBlock       = regexp.MustCompile(`(?s)\{%-?\s*if\s+(.+?)\s*-?%\}(.*?)\{%-?\s*endif\s*-?%\}`)
	reNestedIfOrBranch = regexp.MustCompile(`\{%-?\s*(?:elif|else|if)\b`)
	reHasEscapeFilter  = regexp.MustCompile(`\|\s*(?:e|escape)\b`)
	reExactJinjaExpr   = regexp.MustCompile(`(?s)^\{\{-?\s*(.*?)\s*-?\}\}$`)
	reWordOr           = regexp.MustCompile(`\bor\b`)
	reSplitByOr        = regexp.MustCompile(`\s+or\s+`)
	reFileCountExact   = regexp.MustCompile(`^共\s*\{\{[^}]+\}\}\s*个文件$`)
	reInvalidKeyChars  = regexp.MustCompile(`[\{\}。！？!?]`)
	reTrimEdgeBR       = regexp.MustCompile(`^(?:<br>|\s)+|(?:<br>|\s)+$`)
)

var (
	transpileWideKeyHints = []string{"质量", "标签", "发布时间", "演员", "路径", "目录", "规格"}
	transpileWideVarHints = []string{"resource_term", "labels", "pubdate", "actors"}
	transpileCodeKeyHints = []string{"质量", "集数", "季", "小组", "分辨率", "编码", "规格"}
	transpileBoldKeyHints = []string{
		"站点", "大小", "体积", "评分", "状态", "进度", "做种", "促销", "免费时间", "文件", "类型", "类别", "来自用户",
	}
	transpileTitleStatusRules = [][2]string{
		{"开始下载", "📥"},
		{"已入库", "🎬"},
		{"已添加订阅", "📌"},
		{"已完成", "✅"},
		{"失败", "⚠️"},
	}
)

func escapeNewlinesInJinjaStringLiterals(expr string) string {
	var out strings.Builder
	var quote byte
	escaped := false
	for i := 0; i < len(expr); i++ {
		ch := expr[i]
		if quote != 0 {
			if escaped {
				out.WriteByte(ch)
				escaped = false
				continue
			}
			if ch == '\\' {
				out.WriteByte(ch)
				escaped = true
				continue
			}
			if ch == quote {
				out.WriteByte(ch)
				quote = 0
				continue
			}
			if ch == '\r' {
				if i+1 < len(expr) && expr[i+1] == '\n' {
					out.WriteString(`\n`)
					i++
				} else {
					out.WriteString(`\r`)
				}
				continue
			}
			if ch == '\n' {
				out.WriteString(`\n`)
				continue
			}
			out.WriteByte(ch)
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			out.WriteByte(ch)
			continue
		}
		if ch == '\r' && i+1 < len(expr) && expr[i+1] == '\n' {
			out.WriteByte('\n')
			i++
			continue
		}
		out.WriteByte(ch)
	}
	return out.String()
}

func escapeJinjaTextForHTML(templateStr string) string {
	locs := reJinjaAllTokens.FindAllStringIndex(templateStr, -1)
	if len(locs) == 0 {
		return html.EscapeString(templateStr)
	}
	var sb strings.Builder
	last := 0
	for _, span := range locs {
		if span[0] > last {
			sb.WriteString(html.EscapeString(templateStr[last:span[0]]))
		}
		tok := templateStr[span[0]:span[1]]
		if strings.HasPrefix(tok, "{{") {
			trimL := strings.HasPrefix(tok, "{{-")
			trimR := strings.HasSuffix(tok, "-}}")
			openD := "{{"
			if trimL {
				openD = "{{-"
			}
			closeD := "}}"
			if trimR {
				closeD = "-}}"
			}
			lOff := 2
			if trimL {
				lOff = 3
			}
			rOff := 2
			if trimR {
				rOff = 3
			}
			expr := strings.TrimSpace(tok[lOff : len(tok)-rOff])
			safeExpr := escapeNewlinesInJinjaStringLiterals(expr)
			if reHasEscapeFilter.MatchString(safeExpr) {
				sb.WriteString(openD + " " + safeExpr + " " + closeD)
			} else if reSimpleIdent.MatchString(safeExpr) {
				sb.WriteString(openD + " " + safeExpr + " | e " + closeD)
			} else {
				sb.WriteString(openD + " (" + safeExpr + ") | e " + closeD)
			}
		} else {
			sb.WriteString(strings.ReplaceAll(tok, "\r\n", "\n"))
		}
		last = span[1]
	}
	if last < len(templateStr) {
		sb.WriteString(html.EscapeString(templateStr[last:]))
	}
	return sb.String()
}

func escapeJinjaMultilineForHTML(templateStr string) string {
	locs := reJinjaAllTokens.FindAllStringIndex(templateStr, -1)
	var sb strings.Builder
	last := 0
	for _, span := range locs {
		if span[0] > last {
			chunk := html.EscapeString(templateStr[last:span[0]])
			chunk = strings.ReplaceAll(strings.ReplaceAll(chunk, "\r\n", "\n"), "\n", "<br>")
			sb.WriteString(chunk)
		}
		tok := templateStr[span[0]:span[1]]
		if strings.HasPrefix(tok, "{{") {
			sb.WriteString(escapeJinjaTextForHTML(tok))
		} else {
			sb.WriteString(strings.ReplaceAll(tok, "\r\n", "\n"))
		}
		last = span[1]
	}
	if last < len(templateStr) {
		tail := html.EscapeString(templateStr[last:])
		tail = strings.ReplaceAll(strings.ReplaceAll(tail, "\r\n", "\n"), "\n", "<br>")
		sb.WriteString(tail)
	}
	return reTrimEdgeBR.ReplaceAllString(sb.String(), "")
}

func splitLinesPreservingJinja(templateStr string) []string {
	normalized := strings.ReplaceAll(strings.ReplaceAll(templateStr, "\r\n", "\n"), "\r", "\n")
	locs := reJinjaAllTokens.FindAllStringIndex(normalized, -1)
	var lines []string
	var cur strings.Builder
	pos := 0
	flush := func() {
		if t := strings.TrimSpace(cur.String()); t != "" {
			lines = append(lines, t)
		}
		cur.Reset()
	}
	appendPlain := func(seg string) {
		if !strings.Contains(seg, "\n") {
			cur.WriteString(seg)
			return
		}
		pieces := strings.Split(seg, "\n")
		cur.WriteString(pieces[0])
		flush()
		for _, mid := range pieces[1 : len(pieces)-1] {
			if t := strings.TrimSpace(mid); t != "" {
				lines = append(lines, t)
			}
		}
		cur.WriteString(pieces[len(pieces)-1])
	}
	for _, span := range locs {
		if span[0] > pos {
			appendPlain(normalized[pos:span[0]])
		}
		cur.WriteString(normalized[span[0]:span[1]])
		pos = span[1]
	}
	if pos < len(normalized) {
		appendPlain(normalized[pos:])
	}
	flush()
	return lines
}

func isTopLevelJinjaSplitPoint(templateStr string, splitIdx int) bool {
	if splitIdx <= 0 || splitIdx >= len(templateStr) {
		return false
	}
	for _, span := range reJinjaAllTokens.FindAllStringIndex(templateStr, -1) {
		if span[0] < splitIdx && splitIdx < span[1] {
			return false
		}
	}
	left := strings.TrimRightFunc(templateStr[:splitIdx], unicode.IsSpace)
	right := strings.TrimSpace(templateStr[splitIdx:])
	if left == "" || right == "" {
		return false
	}
	_, lErr := CheckJinjaTemplate(left)
	_, rErr := CheckJinjaTemplate(right)
	return !lErr && !rErr
}

func transpileTitleToRichHTML(titleTpl string) string {
	raw := strings.TrimSpace(titleTpl)
	if raw == "" {
		return ""
	}
	lines := splitLinesPreservingJinja(raw)
	if len(lines) == 0 {
		return ""
	}
	if len(lines) > 1 {
		var parts []string
		for i, line := range lines {
			if i < 2 {
				parts = append(parts, "<b>"+escapeJinjaTextForHTML(line)+"</b>")
			} else {
				parts = append(parts, escapeJinjaTextForHTML(line))
			}
		}
		return "<p>" + strings.Join(parts, "<br>") + "</p>"
	}
	single := lines[0]
	for _, rule := range transpileTitleStatusRules {
		kw, icon := rule[0], rule[1]
		searchEnd := len(single)
		for searchEnd > 0 {
			idx := strings.LastIndex(single[:searchEnd], kw)
			if idx <= 0 {
				break
			}
			prevRune, _ := utf8.DecodeLastRuneInString(single[:idx])
			if unicode.IsSpace(prevRune) && isTopLevelJinjaSplitPoint(single, idx) {
				mainPart := strings.TrimRightFunc(single[:idx], unicode.IsSpace)
				statusPart := strings.TrimSpace(single[idx:])
				if mainPart != "" {
					return fmt.Sprintf("<p><b>%s %s</b> · %s</p>", icon, escapeJinjaTextForHTML(mainPart), escapeJinjaTextForHTML(statusPart))
				}
			}
			searchEnd = idx
		}
	}
	return "<p><b>" + escapeJinjaTextForHTML(single) + "</b></p>"
}

type tplKVItem struct {
	cond string
	key  string
	val  string
}

func extractKVTemplateItems(textTpl string) []tplKVItem {
	raw := strings.TrimSpace(textTpl)
	if raw == "" {
		return nil
	}
	type condChunk struct {
		cond string
		body string
	}
	var chunks []condChunk
	pos := 0
	for _, match := range reTopIfBlock.FindAllStringSubmatchIndex(raw, -1) {
		if match[0] > pos {
			between := raw[pos:match[0]]
			if strings.TrimSpace(between) != "" {
				chunks = append(chunks, condChunk{body: between})
			}
		}
		cond := strings.TrimSpace(raw[match[2]:match[3]])
		body := raw[match[4]:match[5]]
		if reNestedIfOrBranch.MatchString(body) {
			chunks = append(chunks, condChunk{body: raw[match[0]:match[1]]})
		} else {
			chunks = append(chunks, condChunk{cond: cond, body: body})
		}
		pos = match[1]
	}
	if pos < len(raw) {
		tail := raw[pos:]
		if strings.TrimSpace(tail) != "" {
			chunks = append(chunks, condChunk{body: tail})
		}
	}

	isMultiline := strings.Contains(raw, "\n")
	var items []tplKVItem
	for _, ch := range chunks {
		var subLines []string
		if isMultiline {
			subLines = splitLinesPreservingJinja(ch.body)
		} else {
			for _, part := range strings.Split(ch.body, "，") {
				if trimmed := strings.Trim(part, "，, "); trimmed != "" {
					subLines = append(subLines, trimmed)
				}
			}
		}
		for _, seg := range subLines {
			cleaned := strings.Trim(seg, "，, ")
			if cleaned == "" {
				continue
			}
			if idx := strings.Index(cleaned, "以下文件处理失败："); idx >= 0 {
				errVal := strings.TrimSpace(cleaned[idx+len("以下文件处理失败："):])
				items = append(items, tplKVItem{cond: ch.cond, key: "⚠️ 处理失败", val: errVal})
				continue
			}
			if reFileCountExact.MatchString(cleaned) {
				items = append(items, tplKVItem{cond: ch.cond, key: "文件", val: cleaned})
				continue
			}
			if m := rePlainKVLine.FindStringSubmatch(cleaned); len(m) >= 3 {
				k := strings.TrimSpace(m[1])
				v := strings.TrimSpace(m[2])
				if k != "" && !reInvalidKeyChars.MatchString(k) {
					items = append(items, tplKVItem{cond: ch.cond, key: k, val: v})
					continue
				}
			}
			return nil
		}
	}
	return items
}

func wrapBoolAtom(expr string) string {
	cleaned := strings.TrimSpace(expr)
	if reWordOr.MatchString(cleaned) && !(strings.HasPrefix(cleaned, "(") && strings.HasSuffix(cleaned, ")")) {
		return "(" + cleaned + ")"
	}
	return cleaned
}

func joinJinjaOr(conds []string) string {
	seen := make(map[string]bool, len(conds))
	var uniq []string
	for _, c := range conds {
		t := strings.TrimSpace(c)
		if t != "" && !seen[t] {
			seen[t] = true
			uniq = append(uniq, t)
		}
	}
	return strings.Join(uniq, " or ")
}

func wrapExprWithFallback(valTpl, cond string) string {
	stripped := strings.TrimSpace(valTpl)
	if cond != "" {
		if m := reExactJinjaExpr.FindStringSubmatch(stripped); len(m) >= 2 {
			expr := strings.TrimSpace(m[1])
			if strings.TrimSpace(cond) == expr && reSimpleIdent.MatchString(expr) {
				if reHasEscapeFilter.MatchString(expr) {
					return "{{ " + expr + " or '-' }}"
				}
				return "{{ (" + expr + " or '-') | e }}"
			}
		}
		return "{%- if " + cond + " -%}" + escapeJinjaTextForHTML(stripped) + "{%- else -%}-{%- endif -%}"
	}
	return escapeJinjaTextForHTML(stripped)
}

func containsAnySub(s string, hints []string) bool {
	for _, h := range hints {
		if strings.Contains(s, h) {
			return true
		}
	}
	return false
}

func formatTableCellTpl(rawKey, valTpl, cond string, paired bool) string {
	norm := normalizeKeyHint(rawKey)
	effCond := ""
	if paired {
		effCond = cond
	}
	renderedVal := wrapExprWithFallback(valTpl, effCond)
	if containsAnySub(norm, transpileCodeKeyHints) {
		return "<code>" + renderedVal + "</code>"
	}
	if containsAnySub(norm, transpileBoldKeyHints) {
		return "<b>" + renderedVal + "</b>"
	}
	return renderedVal
}

// TranspilePlainTemplateToRichHTML 将普通通知模板（Python 字典字面量）转译为规范的 Telegram Rich HTML 模板。
func TranspilePlainTemplateToRichHTML(templateType, plainTemplate string) string {
	_ = templateType
	raw := strings.TrimSpace(plainTemplate)
	if raw == "" {
		return ""
	}
	parsed, err := ParseTemplateDictLiteral(raw)
	if err != nil {
		return ""
	}
	titleTpl := ""
	if v, ok := parsed.Values["title"].(string); ok {
		titleTpl = strings.TrimSpace(v)
	}
	textTpl := ""
	if v, ok := parsed.Values["text"].(string); ok {
		textTpl = strings.TrimSpace(v)
	}

	var blocks []string
	if titleHTML := transpileTitleToRichHTML(titleTpl); titleHTML != "" {
		blocks = append(blocks, titleHTML)
	}

	kvItems := extractKVTemplateItems(textTpl)
	if len(kvItems) == 0 {
		if textTpl != "" {
			if bodyHTML := escapeJinjaMultilineForHTML(textTpl); bodyHTML != "" {
				blocks = append(blocks, "<p>"+bodyHTML+"</p>")
			}
		}
		return strings.Join(blocks, "\n")
	}

	var tableShort, tableWide, seedItems, descItems, quoteItems, errorItems []tplKVItem
	for _, it := range kvItems {
		norm := normalizeKeyHint(it.key)
		switch {
		case containsAnySub(norm, []string{"种子", "文件名", "torrent", "filename"}) || norm == "名称" || norm == "name":
			seedItems = append(seedItems, it)
		case containsAnySub(norm, []string{"描述", "副标题", "description", "subtitle"}):
			descItems = append(descItems, it)
		case containsAnySub(norm, []string{"简介", "剧情", "overview"}):
			quoteItems = append(quoteItems, it)
		case containsAnySub(norm, []string{"错误", "失败", "异常", "error"}):
			errorItems = append(errorItems, it)
		default:
			if containsAnySub(norm, transpileWideKeyHints) || containsAnySub(it.val, transpileWideVarHints) {
				tableWide = append(tableWide, it)
			} else {
				tableShort = append(tableShort, it)
			}
		}
	}

	totalTable := len(tableShort) + len(tableWide)
	if totalTable > 0 {
		useGrid := totalTable >= 4 && len(tableShort) >= 2
		var rowConds []string
		allRowsCond := true
		var tLines []string

		if useGrid {
			tLines = append(tLines, "<table bordered striped compact>")
			pairEnd := (len(tableShort) / 2) * 2
			for i := 0; i < pairEnd; i += 2 {
				a, b := tableShort[i], tableShort[i+1]
				rowHTML := fmt.Sprintf("<tr><td>%s</td><td>%s</td><td>%s</td><td>%s</td></tr>",
					html.EscapeString(a.key), formatTableCellTpl(a.key, a.val, a.cond, true),
					html.EscapeString(b.key), formatTableCellTpl(b.key, b.val, b.cond, true),
				)
				if a.cond != "" && b.cond != "" {
					pc := joinJinjaOr([]string{a.cond, b.cond})
					rowConds = append(rowConds, pc)
					tLines = append(tLines, fmt.Sprintf("{%%- if %s -%%}\n  %s\n{%%- endif -%%}", pc, rowHTML))
				} else {
					allRowsCond = false
					tLines = append(tLines, "  "+rowHTML)
				}
			}
			for _, w := range tableWide {
				rowHTML := fmt.Sprintf(`<tr><td>%s</td><td colspan="3">%s</td></tr>`,
					html.EscapeString(w.key), formatTableCellTpl(w.key, w.val, "", false))
				if w.cond != "" {
					rowConds = append(rowConds, w.cond)
					tLines = append(tLines, fmt.Sprintf("{%%- if %s -%%}\n  %s\n{%%- endif -%%}", w.cond, rowHTML))
				} else {
					allRowsCond = false
					tLines = append(tLines, "  "+rowHTML)
				}
			}
			if pairEnd < len(tableShort) {
				rem := tableShort[len(tableShort)-1]
				rowHTML := fmt.Sprintf(`<tr><td>%s</td><td colspan="3">%s</td></tr>`,
					html.EscapeString(rem.key), formatTableCellTpl(rem.key, rem.val, "", false))
				if rem.cond != "" {
					rowConds = append(rowConds, rem.cond)
					tLines = append(tLines, fmt.Sprintf("{%%- if %s -%%}\n  %s\n{%%- endif -%%}", rem.cond, rowHTML))
				} else {
					allRowsCond = false
					tLines = append(tLines, "  "+rowHTML)
				}
			}
			tLines = append(tLines, "</table>")
		} else {
			tLines = append(tLines, "<table striped compact>")
			for _, it := range append(append([]tplKVItem(nil), tableShort...), tableWide...) {
				rowHTML := fmt.Sprintf("<tr><td>%s</td><td>%s</td></tr>",
					html.EscapeString(it.key), formatTableCellTpl(it.key, it.val, "", false))
				if it.cond != "" {
					rowConds = append(rowConds, it.cond)
					tLines = append(tLines, fmt.Sprintf("{%%- if %s -%%}\n  %s\n{%%- endif -%%}", it.cond, rowHTML))
				} else {
					allRowsCond = false
					tLines = append(tLines, "  "+rowHTML)
				}
			}
			tLines = append(tLines, "</table>")
		}

		tableBlock := strings.Join(tLines, "\n")
		if allRowsCond && len(rowConds) > 0 {
			var atoms []string
			for _, rc := range rowConds {
				for _, part := range reSplitByOr.Split(rc, -1) {
					if t := strings.TrimSpace(part); t != "" {
						atoms = append(atoms, t)
					}
				}
			}
			guard := joinJinjaOr(atoms)
			blocks = append(blocks, fmt.Sprintf("{%%- if %s -%%}\n%s\n{%%- endif -%%}", guard, tableBlock))
		} else {
			blocks = append(blocks, tableBlock)
		}
	}

	// 底部默认展开区：种子（带 page_url 超链接）+ 描述
	if len(seedItems) > 0 || len(descItems) > 0 {
		allSD := append(append([]tplKVItem(nil), seedItems...), descItems...)
		var conds []string
		for _, it := range allSD {
			if it.cond != "" {
				conds = append(conds, it.cond)
			}
		}
		allCond := len(conds) == len(allSD)
		var sec []string
		if allCond && len(conds) > 0 {
			sec = append(sec, fmt.Sprintf("{%%- if %s -%%}", joinJinjaOr(conds)))
		}
		sec = append(sec, "<hr/>", "<p>")

		type innerLine struct {
			cond string
			html string
		}
		var innerParts []innerLine
		for _, it := range seedItems {
			ek := html.EscapeString(it.key)
			ev := escapeJinjaTextForHTML(it.val)
			line := fmt.Sprintf(
				`<b>%s</b>：{%%- if page_url is string and page_url.startswith(("http://", "https://")) -%%}<a href="{{ page_url | e }}">%s</a>{%%- else -%%}<code>%s</code>{%%- endif -%%}`,
				ek, ev, ev,
			)
			innerParts = append(innerParts, innerLine{cond: it.cond, html: line})
		}
		for _, it := range descItems {
			ek := html.EscapeString(it.key)
			ev := escapeJinjaTextForHTML(it.val)
			innerParts = append(innerParts, innerLine{cond: it.cond, html: fmt.Sprintf("<b>%s</b>：%s", ek, ev)})
		}

		for idx, p := range innerParts {
			if idx == 0 {
				if p.cond != "" {
					sec = append(sec, fmt.Sprintf("  {%%- if %s -%%}%s{%%- endif -%%}", p.cond, p.html))
				} else {
					sec = append(sec, "  "+p.html)
				}
				continue
			}
			var prevConds []string
			allPrevCond := true
			for _, prev := range innerParts[:idx] {
				if prev.cond == "" {
					allPrevCond = false
				} else {
					prevConds = append(prevConds, prev.cond)
				}
			}
			if p.cond != "" {
				if allPrevCond && len(prevConds) > 0 {
					prevExpr := joinJinjaOr(prevConds)
					brCond := wrapBoolAtom(prevExpr) + " and " + wrapBoolAtom(p.cond)
					sec = append(sec, fmt.Sprintf("  {%%- if %s -%%}<br>{%%- endif -%%}", brCond))
				} else {
					sec = append(sec, fmt.Sprintf("  {%%- if %s -%%}<br>{%%- endif -%%}", p.cond))
				}
				sec = append(sec, fmt.Sprintf("  {%%- if %s -%%}%s{%%- endif -%%}", p.cond, p.html))
			} else {
				if allPrevCond && len(prevConds) > 0 {
					sec = append(sec, fmt.Sprintf("  {%%- if %s -%%}<br>{%%- endif -%%}", joinJinjaOr(prevConds)))
				} else {
					sec = append(sec, "  <br>")
				}
				sec = append(sec, "  "+p.html)
			}
		}
		sec = append(sec, "</p>")
		if allCond && len(conds) > 0 {
			sec = append(sec, "{%- endif -%}")
		}
		blocks = append(blocks, strings.Join(sec, "\n"))
	}

	for _, it := range quoteItems {
		ek := html.EscapeString(it.key)
		ev := escapeJinjaTextForHTML(it.val)
		qBlock := fmt.Sprintf("<hr/>\n<p><b>%s</b><br>%s</p>", ek, ev)
		if it.cond != "" {
			blocks = append(blocks, fmt.Sprintf("{%%- if %s -%%}\n%s\n{%%- endif -%%}", it.cond, qBlock))
		} else {
			blocks = append(blocks, qBlock)
		}
	}

	for _, it := range errorItems {
		ek := html.EscapeString(it.key)
		ev := escapeJinjaTextForHTML(it.val)
		eBlock := fmt.Sprintf("<details><summary>%s</summary><p>%s</p></details>", ek, ev)
		if it.cond != "" {
			blocks = append(blocks, fmt.Sprintf("{%%- if %s -%%}\n%s\n{%%- endif -%%}", it.cond, eBlock))
		} else {
			blocks = append(blocks, eBlock)
		}
	}

	return strings.Join(blocks, "\n")
}

// ==================== 脱敏电影/剧集测试样例与双样例校验引擎 ====================

// TemplateSampleImagePicker 由上层注入，按 mediaKind ("movie"|"tv") 从本地缓存返回 (backdropURL, posterURL)。
type TemplateSampleImagePicker func(mediaKind string) (backdropURL string, posterURL string)

// TemplateTestSample 描述一套完整脱敏后的测试渲染上下文。
type TemplateTestSample struct {
	MediaKind   string
	SampleLabel string
	ImageURL    string
	TorrentLink string
	Context     map[string]any
}

// BuildTemplateTestSample 构造严格全脱敏的电影或剧集业务上下文（绝不含任何真实站点或隐私信息）。
func BuildTemplateTestSample(templateType, mediaKind, backdropURL, posterURL string) TemplateTestSample {
	now := time.Now()
	nowStr := now.Format("2006-01-02 15:04:05")
	freeStr := "3天"
	imageURL := strings.TrimSpace(backdropURL)
	if imageURL == "" {
		imageURL = strings.TrimSpace(posterURL)
	}

	if strings.EqualFold(strings.TrimSpace(mediaKind), "tv") {
		ctx := map[string]any{
			"tmdbid":            200001,
			"title":             "示例剧集",
			"original_title":    "Sample Series",
			"en_title":          "Sample Series",
			"name":              "示例剧集",
			"en_name":           "Sample Series",
			"year":              "2024",
			"title_year":        "示例剧集 (2024)",
			"type":              "电视剧",
			"category":          "剧集",
			"vote_average":      8.8,
			"overview":          "这是一条用于模板预览与推送测试的脱敏剧集示例简介，不包含真实站点或个人隐私信息。",
			"actors":            "演员甲、演员乙、演员丙",
			"poster":            posterURL,
			"backdrop":          backdropURL,
			"season":            1,
			"season_fmt":        "S01",
			"episode":           "E01-E12",
			"season_episode":    "S01E01-E12",
			"total_episodes":    12,
			"site_name":         "示例站点",
			"page_url":          "https://example.com/sample/tv",
			"torrent_title":     "Sample.Series.S01.2024.1080p.BluRay.10bit.HEVC.FLAC.2.0-SampleGroup",
			"releaseGroup":      "SampleGroup",
			"description":       "示例剧集 / Sample Series【全12集 / 1080p双语字幕示例】",
			"size":              "36.80 GB",
			"total_size":        "36.80 GB",
			"seeders":           96,
			"volume_factor":     "FREE",
			"hit_and_run":       "否",
			"labels":            "示例 中字 完结",
			"pubdate":           nowStr,
			"freedate":          freeStr,
			"resource_term":     "BluRay 1080p",
			"resourceType":      "BluRay",
			"videoFormat":       "1080p",
			"videoCodec":        "HEVC",
			"videoBit":          "10bit",
			"audioCodec":        "FLAC 2.0",
			"file_count":        12,
			"err_msg":           "",
			"username":          "示例用户",
			"current_time":      nowStr,
			"download_episodes": "",
			"msgstr":            "",
		}
		if templateType == TemplateTypeSubscribeComplete {
			ctx["msgstr"] = "订阅"
		}
		if templateType == TemplateTypeDownloadAdded {
			ctx["download_episodes"] = "E01-E12"
		}
		return TemplateTestSample{
			MediaKind:   "tv",
			SampleLabel: "示例剧集 (2024)",
			ImageURL:    imageURL,
			TorrentLink: "https://example.com/sample/tv",
			Context:     ctx,
		}
	}

	ctx := map[string]any{
		"tmdbid":            100001,
		"title":             "示例电影",
		"original_title":    "Sample Movie",
		"en_title":          "Sample Movie",
		"name":              "示例电影",
		"en_name":           "Sample Movie",
		"year":              "2024",
		"title_year":        "示例电影 (2024)",
		"type":              "电影",
		"category":          "电影",
		"vote_average":      8.5,
		"overview":          "这是一条用于模板预览与推送测试的脱敏电影示例简介，不包含真实站点或个人隐私信息。",
		"actors":            "演员甲、演员乙、演员丙",
		"poster":            posterURL,
		"backdrop":          backdropURL,
		"season":            "",
		"season_fmt":        "",
		"episode":           "",
		"season_episode":    "",
		"total_episodes":    0,
		"site_name":         "示例站点",
		"page_url":          "https://example.com/sample/movie",
		"torrent_title":     "Sample.Movie.2024.2160p.UHD.BluRay.REMUX.HEVC.HDR.DTS-HD.MA.5.1-SampleGroup",
		"releaseGroup":      "SampleGroup",
		"description":       "示例电影 / Sample Movie【4K原盘REMUX / 双语字幕示例】",
		"size":              "42.50 GB",
		"total_size":        "42.50 GB",
		"seeders":           128,
		"volume_factor":     "50%",
		"hit_and_run":       "否",
		"labels":            "示例 中字 HDR10",
		"pubdate":           nowStr,
		"freedate":          freeStr,
		"resource_term":     "UHD BluRay REMUX 2160p HDR",
		"resourceType":      "BluRay REMUX",
		"videoFormat":       "2160p",
		"videoCodec":        "HEVC",
		"videoBit":          "10bit",
		"audioCodec":        "DTS-HD MA 5.1",
		"file_count":        1,
		"err_msg":           "",
		"username":          "示例用户",
		"current_time":      nowStr,
		"download_episodes": "",
		"msgstr":            "",
	}
	if templateType == TemplateTypeSubscribeComplete {
		ctx["msgstr"] = "订阅"
	}
	return TemplateTestSample{
		MediaKind:   "movie",
		SampleLabel: "示例电影 (2024)",
		ImageURL:    imageURL,
		TorrentLink: "https://example.com/sample/movie",
		Context:     ctx,
	}
}

// TemplateSamplePreview 对应 validate 响应中 previews.{movie,tv} 的单条预览。
type TemplateSamplePreview struct {
	SampleLabel string `json:"sample_label"`
	Image       string `json:"image"`
	PlainTitle  string `json:"plain_title"`
	PlainText   string `json:"plain_text"`
	RichHTML    string `json:"rich_html"`
}

// TemplateValidationResult 对应 POST /api/v1/system/notification/template/validate 的 data 载荷。
type TemplateValidationResult struct {
	Valid       bool                             `json:"valid"`
	PlainErrors []TemplateDiagnostic             `json:"plain_errors"`
	RichErrors  []TemplateDiagnostic             `json:"rich_errors"`
	Warnings    []TemplateDiagnostic             `json:"warnings"`
	Previews    map[string]TemplateSamplePreview `json:"previews"`
}

func validateRichHTMLBlock(
	richRaw string,
	target string,
	samples []TemplateTestSample,
	baseLine, maxLine int,
	renderedOut map[string]string,
) (errs []TemplateDiagnostic, warns []TemplateDiagnostic) {
	localLines := strings.Count(richRaw, "\n") + 1
	if maxLine <= 0 {
		maxLine = baseLine + localLines - 1
	}
	mapLine := func(inner int) int {
		if inner < 1 {
			inner = 1
		}
		mapped := baseLine + inner - 1
		if mapped < baseLine {
			mapped = baseLine
		}
		if mapped > maxLine {
			mapped = maxLine
		}
		return mapped
	}

	jinjaErrs, hasSyntaxErr := CheckJinjaTemplate(richRaw)
	seenErrKeys := make(map[string]bool)
	seenWarnKeys := make(map[string]bool)

	for _, je := range jinjaErrs {
		seenErrKeys[normalizeDiagKey(je.Message)] = true
		errs = append(errs, makeDiagnostic(mapLine(je.Line), je.Column, je.Message, "error", ""))
	}

	if !hasSyntaxErr {
		stripped := stripJinjaPreservingPositions(richRaw)
		sErrs, sWarns := ValidateTelegramRichHTML(stripped, true, false)
		for _, e := range sErrs {
			k := normalizeDiagKey(e.Message)
			if !seenErrKeys[k] {
				seenErrKeys[k] = true
				errs = append(errs, makeDiagnostic(mapLine(e.Line), e.Column, e.Message, "error", ""))
			}
		}
		for _, w := range sWarns {
			k := normalizeDiagKey(w.Message)
			if !seenWarnKeys[k] {
				seenWarnKeys[k] = true
				warns = append(warns, makeDiagnostic(mapLine(w.Line), w.Column, w.Message, "warning", target))
			}
		}
	}

	if len(jinjaErrs) == 0 {
		seenRuntime := make(map[string]bool)
		srcLines := strings.Split(richRaw, "\n")
		for _, sample := range samples {
			rendered, rerr := RenderJinjaTemplate(richRaw, sample.Context)
			if rerr != nil {
				rk := normalizeDiagKey(rerr.Error())
				if !seenRuntime[rk] {
					seenRuntime[rk] = true
					errs = append(errs, makeDiagnostic(
						mapLine(1), 1,
						fmt.Sprintf("Rich HTML 渲染异常（%s）：%s", sample.SampleLabel, rerr.Error()),
						"error", "",
					))
				}
				continue
			}
			if renderedOut != nil {
				renderedOut[sample.MediaKind] = rendered
			}
			rErrs, rWarns := ValidateTelegramRichHTML(rendered, false, true)
			for _, e := range rErrs {
				k := normalizeDiagKey(e.Message)
				if !seenErrKeys[k] {
					seenErrKeys[k] = true
					ml := mapLine(e.Line)
					srcIdx := ml - baseLine
					if srcIdx < 0 {
						srcIdx = 0
					}
					if srcIdx >= len(srcLines) {
						srcIdx = len(srcLines) - 1
					}
					maxCol := utf8.RuneCountInString(srcLines[srcIdx]) + 1
					col := e.Column
					if col > maxCol {
						col = maxCol
					}
					errs = append(errs, makeDiagnostic(
						ml, col,
						fmt.Sprintf("（%s 渲染结果）%s", sample.SampleLabel, e.Message),
						"error", "",
					))
				}
			}
			for _, w := range rWarns {
				k := normalizeDiagKey(w.Message)
				if !seenWarnKeys[k] {
					seenWarnKeys[k] = true
					warns = append(warns, makeDiagnostic(mapLine(w.Line), w.Column, w.Message, "warning", target))
				}
			}
		}
	}
	return errs, warns
}

// ValidateNotificationTemplateDraft 权威校验通知模板草稿（普通模板字典 + 可选 Rich HTML），并产出电影/剧集双样例实时预览。
func ValidateNotificationTemplateDraft(
	templateType, plainTemplate, richHTML string,
	imagePicker TemplateSampleImagePicker,
) TemplateValidationResult {
	effType := strings.TrimSpace(templateType)
	if !IsValidTemplateType(effType) {
		effType = TemplateTypeDownloadAdded
	}

	var samples []TemplateTestSample
	for _, kind := range []string{"movie", "tv"} {
		var bd, ps string
		if imagePicker != nil {
			bd, ps = imagePicker(kind)
		}
		samples = append(samples, BuildTemplateTestSample(effType, kind, bd, ps))
	}

	previews := make(map[string]TemplateSamplePreview, 2)
	for _, s := range samples {
		previews[s.MediaKind] = TemplateSamplePreview{
			SampleLabel: s.SampleLabel,
			Image:       s.ImageURL,
		}
	}

	plainErrors := make([]TemplateDiagnostic, 0)
	richErrors := make([]TemplateDiagnostic, 0)
	warnings := make([]TemplateDiagnostic, 0)
	plainRenderedByKind := make(map[string]map[string]string)
	richRenderedByKind := make(map[string]string)

	plainTrimmed := strings.TrimSpace(plainTemplate)
	plainLineCount := strings.Count(plainTemplate, "\n") + 1
	hasPlainSafetyOrSyntaxErr := false
	var parsed *ParsedTemplateDict

	if plainTrimmed == "" {
		plainErrors = append(plainErrors, makeDiagnostic(1, 1, "普通模板不能为空", "error", ""))
	} else if len(plainTemplate) > TemplateMaxLength {
		l, c := offsetToLineCol(plainTemplate, TemplateMaxLength)
		plainErrors = append(plainErrors, makeDiagnostic(l, c, fmt.Sprintf("普通模板长度超过上限（%d 字符）", TemplateMaxLength), "error", ""))
	} else {
		p, perr := ParseTemplateDictLiteral(plainTemplate)
		if perr != nil {
			l := min(max(1, perr.line), plainLineCount)
			plainErrors = append(plainErrors, makeDiagnostic(l, max(1, perr.col), perr.msg, "error", ""))
		} else {
			parsed = p
			for _, dup := range parsed.DuplicateKeys {
				warnings = append(warnings, makeDiagnostic(
					dup.Line, dup.Col,
					fmt.Sprintf("模板字段 '%s' 重复定义，后面的值将覆盖前面的值", dup.Key),
					"warning", "plain",
				))
			}
			for _, nsk := range parsed.NonStringKeys {
				plainErrors = append(plainErrors, makeDiagnostic(nsk.Line, nsk.Col, "模板字典的键必须为字符串", "error", ""))
			}

			allowedNames := make([]string, 0, len(allTemplateFields))
			for k := range allTemplateFields {
				allowedNames = append(allowedNames, k)
			}
			sort.Strings(allowedNames)
			allowedList := strings.Join(allowedNames, ", ")

			for _, k := range parsed.OrderedKeys {
				v := parsed.Values[k]
				span := parsed.Spans[k]
				if !allTemplateFields[k] {
					plainErrors = append(plainErrors, makeDiagnostic(
						span.KeyLine, span.KeyCol,
						fmt.Sprintf("包含未知模板字段 '%s'，仅支持：%s", k, allowedList),
						"error", "",
					))
					continue
				}
				if v != nil {
					if _, isStr := v.(string); !isStr {
						plainErrors = append(plainErrors, makeDiagnostic(
							span.ValLine, span.KeyCol,
							fmt.Sprintf("模板字段 '%s' 的值必须为字符串", k),
							"error", "",
						))
					}
				}
			}

			// 逐字段 Jinja2 安全与语法审计
			seenPlainKeys := make(map[string]bool)
			for _, e := range plainErrors {
				seenPlainKeys[normalizeDiagKey(e.Message)] = true
			}
			for _, k := range parsed.OrderedKeys {
				if !allTemplateFields[k] {
					continue
				}
				sv, ok := parsed.Values[k].(string)
				if !ok {
					continue
				}
				span := parsed.Spans[k]
				fieldDiags := AuditJinjaTemplate(sv)
				for _, fd := range fieldDiags {
					hasPlainSafetyOrSyntaxErr = true
					dk := normalizeDiagKey(fd.Message)
					if seenPlainKeys[dk] {
						continue
					}
					seenPlainKeys[dk] = true
					mappedLine := min(span.ValLine+max(0, fd.Line-1), max(span.ValLine, span.ValEndLine))
					plainErrors = append(plainErrors, makeDiagnostic(
						mappedLine, fd.Column,
						fmt.Sprintf("字段 '%s' %s", k, fd.Message),
						"error", "",
					))
				}
			}

			// 静态全过后再做电影/剧集双样例渲染
			if len(plainErrors) == 0 && !hasPlainSafetyOrSyntaxErr {
				seenRT := make(map[string]bool)
				allRenderedEmpty := true
				for _, sample := range samples {
					renderedSample := make(map[string]string)
					for _, k := range parsed.OrderedKeys {
						sv, ok := parsed.Values[k].(string)
						if !ok {
							continue
						}
						span := parsed.Spans[k]
						out, rerr := RenderJinjaTemplate(sv, sample.Context)
						if rerr != nil {
							sig := k + "|" + normalizeDiagKey(rerr.Error())
							if !seenRT[sig] {
								seenRT[sig] = true
								plainErrors = append(plainErrors, makeDiagnostic(
									span.ValLine, 1,
									fmt.Sprintf("字段 '%s' 渲染异常（%s）：%s", k, sample.SampleLabel, rerr.Error()),
									"error", "",
								))
							}
							continue
						}
						renderedSample[k] = out
					}
					plainRenderedByKind[sample.MediaKind] = renderedSample
					if strings.TrimSpace(renderedSample["title"]) != "" || strings.TrimSpace(renderedSample["text"]) != "" {
						allRenderedEmpty = false
					}
				}
				if len(plainErrors) == 0 && allRenderedEmpty {
					warnings = append(warnings, makeDiagnostic(
						1, 1,
						"模板渲染后 title 与 text 均为空，发送通知时可能无内容",
						"warning", "plain",
					))
				}
			}

			// 若未传独立 rich_html 但普通模板内嵌了 telegram_rich_html，一并校验
			if strings.TrimSpace(richHTML) == "" && !hasPlainSafetyOrSyntaxErr {
				if emb, ok := parsed.Values["telegram_rich_html"].(string); ok && strings.TrimSpace(emb) != "" {
					span := parsed.Spans["telegram_rich_html"]
					ee, ew := validateRichHTMLBlock(emb, "plain", samples, span.ValLine, span.ValEndLine, richRenderedByKind)
					plainErrors = append(plainErrors, ee...)
					warnings = append(warnings, ew...)
				}
			}
		}
	}

	// 校验独立传入的 Rich HTML 模板
	if strings.TrimSpace(richHTML) != "" {
		re, rw := validateRichHTMLBlock(richHTML, "rich", samples, 1, strings.Count(richHTML, "\n")+1, richRenderedByKind)
		richErrors = append(richErrors, re...)
		warnings = append(warnings, rw...)
	}

	// 组装双样例可视化预览
	for _, sample := range samples {
		plainMap := plainRenderedByKind[sample.MediaKind]
		plainTitle := strings.TrimSpace(plainMap["title"])
		plainText := strings.TrimSpace(plainMap["text"])
		plainRichMD := strings.TrimSpace(plainMap["telegram_rich_markdown"])
		sampleImg := strings.TrimSpace(plainMap["image"])
		if sampleImg == "" {
			sampleImg = sample.ImageURL
		}
		previewRich := strings.TrimSpace(richRenderedByKind[sample.MediaKind])
		if previewRich == "" && (plainTitle != "" || plainText != "" || plainRichMD != "") {
			if plainRichMD != "" {
				previewRich = RenderMarkdownToSafeRichHTML(plainRichMD)
			} else {
				previewRich = BuildRichHTMLCard(plainTitle, plainText, RichRenderOptions{
					TorrentLink:  sample.TorrentLink,
					ExplicitHTML: strings.EqualFold(strings.TrimSpace(plainMap["parse_mode"]), "html"),
				})
			}
		}
		previews[sample.MediaKind] = TemplateSamplePreview{
			SampleLabel: sample.SampleLabel,
			Image:       sampleImg,
			PlainTitle:  plainTitle,
			PlainText:   plainText,
			RichHTML:    previewRich,
		}
	}

	return TemplateValidationResult{
		Valid:       len(plainErrors) == 0 && len(richErrors) == 0,
		PlainErrors: plainErrors,
		RichErrors:  richErrors,
		Warnings:    warnings,
		Previews:    previews,
	}
}

// FormatValidationErrorSummary 将校验结果中的首条错误汇总为明确中文 422 提示。
func FormatValidationErrorSummary(res TemplateValidationResult, includeRich bool) string {
	var parts []string
	if len(res.PlainErrors) > 0 {
		first := res.PlainErrors[0]
		parts = append(parts, fmt.Sprintf("普通模板第 %d 行：%s", first.Line, first.Message))
	}
	richCount := 0
	if includeRich && len(res.RichErrors) > 0 {
		richCount = len(res.RichErrors)
		first := res.RichErrors[0]
		parts = append(parts, fmt.Sprintf("Rich Message 第 %d 行：%s", first.Line, first.Message))
	}
	if len(parts) == 0 {
		return ""
	}
	total := len(res.PlainErrors) + richCount
	suffix := ""
	if total > 1 {
		suffix = fmt.Sprintf("（共 %d 处错误）", total)
	}
	return strings.Join(parts, "；") + suffix
}

// RenderedNotificationFields 表示将单条模板（Python 字典/JSON/对象）结合业务上下文渲染后的通知字段。
type RenderedNotificationFields struct {
	Title        string
	Text         string
	Image        string
	Link         string
	ParseMode    string
	RichHTML     string
	RichMarkdown string
}

// RenderNotificationTemplate 将存量通知模板（Python 字典字面量、JSON 字符串或 map 对象）按上下文安全渲染。
func RenderNotificationTemplate(rawTemplate any, ctx map[string]any) (*RenderedNotificationFields, error) {
	var fieldMap map[string]any
	switch x := rawTemplate.(type) {
	case string:
		trimmed := strings.TrimSpace(x)
		if trimmed == "" {
			return nil, errors.New("通知模板为空")
		}
		parsed, err := ParseTemplateDictLiteral(trimmed)
		if err != nil {
			// 兜底 JSON
			var jm map[string]any
			if jerr := json.Unmarshal([]byte(trimmed), &jm); jerr != nil {
				return nil, fmt.Errorf("解析通知模板失败：%s", err.msg)
			}
			fieldMap = jm
		} else {
			fieldMap = parsed.Values
		}
	case map[string]any:
		fieldMap = x
	default:
		return nil, errors.New("不支持的通知模板格式")
	}

	// 兼容 title_template / text_template 键名
	norm := make(map[string]string, len(fieldMap))
	for k, v := range fieldMap {
		if v == nil {
			continue
		}
		sv, ok := v.(string)
		if !ok {
			continue
		}
		switch k {
		case "title_template":
			if _, has := fieldMap["title"]; !has {
				norm["title"] = sv
			}
		case "text_template":
			if _, has := fieldMap["text"]; !has {
				norm["text"] = sv
			}
		default:
			if allTemplateFields[k] {
				norm[k] = sv
			}
		}
	}

	out := &RenderedNotificationFields{}
	renderField := func(key string) (string, error) {
		tpl, ok := norm[key]
		if !ok || tpl == "" {
			return "", nil
		}
		s, err := RenderJinjaTemplate(tpl, ctx)
		if err != nil {
			return "", fmt.Errorf("渲染模板字段 %s 失败: %w", key, err)
		}
		return strings.TrimSpace(s), nil
	}

	var err error
	if out.Title, err = renderField("title"); err != nil {
		return nil, err
	}
	if out.Text, err = renderField("text"); err != nil {
		return nil, err
	}
	if out.Image, err = renderField("image"); err != nil {
		return nil, err
	}
	if out.Link, err = renderField("link"); err != nil {
		return nil, err
	}
	if out.ParseMode, err = renderField("parse_mode"); err != nil {
		return nil, err
	}
	if out.RichHTML, err = renderField("telegram_rich_html"); err != nil {
		return nil, err
	}
	if out.RichMarkdown, err = renderField("telegram_rich_markdown"); err != nil {
		return nil, err
	}
	return out, nil
}
