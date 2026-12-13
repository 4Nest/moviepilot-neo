package metainfo

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"unicode"
)

const maxJinjaASTCacheSize = 4096

type compiledJinjaAST struct {
	nodes      []jinjaNode
	outCapHint int
	err        error
}

var (
	jinjaASTCache       sync.Map // templateStr -> compiledJinjaAST
	jinjaASTCacheMu     sync.Mutex
	jinjaASTCacheRing   []string
	jinjaASTCacheCursor int
)

func getOrCompileJinjaAST(templateStr string) compiledJinjaAST {
	if v, ok := jinjaASTCache.Load(templateStr); ok {
		return v.(compiledJinjaAST)
	}
	jinjaASTCacheMu.Lock()
	defer jinjaASTCacheMu.Unlock()
	if v, ok := jinjaASTCache.Load(templateStr); ok {
		return v.(compiledJinjaAST)
	}

	cleaned := unescapeLegacyTemplateQuotes(templateStr)
	tokens, err := tokenizeJinjaTemplate(cleaned)
	var entry compiledJinjaAST
	if err != nil {
		entry = compiledJinjaAST{err: err}
	} else {
		p := &jinjaBlockParser{tokens: tokens}
		nodes, perr := p.parseBlock(nil)
		if perr != nil {
			entry = compiledJinjaAST{err: perr}
		} else {
			entry = compiledJinjaAST{nodes: nodes, outCapHint: len(cleaned)}
		}
	}

	if jinjaASTCacheRing == nil {
		jinjaASTCacheRing = make([]string, 0, maxJinjaASTCacheSize)
	}
	if len(jinjaASTCacheRing) < maxJinjaASTCacheSize {
		jinjaASTCacheRing = append(jinjaASTCacheRing, templateStr)
	} else {
		evictKey := jinjaASTCacheRing[jinjaASTCacheCursor]
		jinjaASTCache.Delete(evictKey)
		jinjaASTCacheRing[jinjaASTCacheCursor] = templateStr
		jinjaASTCacheCursor++
		if jinjaASTCacheCursor >= maxJinjaASTCacheSize {
			jinjaASTCacheCursor = 0
		}
	}
	jinjaASTCache.Store(templateStr, entry)
	return entry
}

// RenderJinjaTemplate 是面向 MoviePilot 影视重命名场景设计的纯 Go 安全沙盒 Jinja2 引擎：
// - 完整支持老版 MoviePilot 全部重命名语法：
//   - {% if ... %} / {% elif ... %} / {% else %} / {% endif %}
//   - {% set name = expr %}
//   - {% for item in expr %} ... {% endfor %}
//   - {{ expr }}
//   - 三元条件表达式: thenExpr if condExpr else elseExpr
//   - 逻辑/比较/拼接运算: or, and, not, ==, !=, <, <=, >, >=, in, not in, ~, +, -
//   - 列表字面量 [a, b, c]、安全方法调用 (.zfill, .isdigit, .lower, .upper, .strip, .replace, .startswith, .endswith)
//   - 管道过滤器（同时兼容 Jinja2 括号与 Pongo2 冒号写法）: replace, select, reject, join, string, int, lower, upper, title, trim, default, length, first, last, zfill
// - 严格沙盒安全：禁止 include/extends/import/macro/from/ssi 标签、禁止访问 "_" 开头内部属性、零反射执行任意函数。
// - 已编译 AST 缓存（sync.Map 零锁读取 + 环形有界淘汰），消除重命名批处理重复词法切分与语法解析开销。
func RenderJinjaTemplate(templateStr string, ctx map[string]any) (string, error) {
	compiled := getOrCompileJinjaAST(templateStr)
	if compiled.err != nil {
		return "", compiled.err
	}
	env := make(map[string]any, len(ctx)+4)
	for k, v := range ctx {
		if strings.HasPrefix(k, "_") {
			continue
		}
		env[k] = v
	}
	var out strings.Builder
	out.Grow(compiled.outCapHint)
	if err := evalJinjaNodes(compiled.nodes, env, &out); err != nil {
		return "", err
	}
	return out.String(), nil
}

// unescapeLegacyTemplateQuotes 兼容早期 app.env 单引号读取遗留的 `\'` 转义，避免破坏 Jinja2 字符串字面量。
func unescapeLegacyTemplateQuotes(tpl string) string {
	if !strings.Contains(tpl, `\'`) {
		return tpl
	}
	return strings.ReplaceAll(tpl, `\'`, `'`)
}

// ==================== 1. 模板级词法切分 ====================

type jtKind int

const (
	jtText jtKind = iota
	jtExpr
	jtStmt
)

type jtToken struct {
	kind jtKind
	text string
}

func tokenizeJinjaTemplate(src string) ([]jtToken, error) {
	var out []jtToken
	n := len(src)
	i := 0
	trimNextTextLeft := false
	for i < n {
		idx := strings.IndexByte(src[i:], '{')
		if idx < 0 {
			txt := src[i:]
			if trimNextTextLeft {
				txt = strings.TrimLeftFunc(txt, unicode.IsSpace)
				trimNextTextLeft = false
			}
			if txt != "" {
				out = append(out, jtToken{kind: jtText, text: txt})
			}
			break
		}
		pos := i + idx
		if pos+1 >= n {
			txt := src[i:]
			if trimNextTextLeft {
				txt = strings.TrimLeftFunc(txt, unicode.IsSpace)
			}
			out = append(out, jtToken{kind: jtText, text: txt})
			break
		}
		nxt := src[pos+1]
		if nxt != '{' && nxt != '%' && nxt != '#' {
			// 普通字面量花括号（如 `{tmdb-372058}`）
			txt := src[i : pos+1]
			if trimNextTextLeft {
				txt = strings.TrimLeftFunc(txt, unicode.IsSpace)
				trimNextTextLeft = false
			}
			if txt != "" {
				if len(out) > 0 && out[len(out)-1].kind == jtText {
					out[len(out)-1].text += txt
				} else {
					out = append(out, jtToken{kind: jtText, text: txt})
				}
			}
			i = pos + 1
			continue
		}

		// 输出标签之前的文本
		if pos > i {
			txt := src[i:pos]
			if trimNextTextLeft {
				txt = strings.TrimLeftFunc(txt, unicode.IsSpace)
				trimNextTextLeft = false
			}
			if txt != "" {
				if len(out) > 0 && out[len(out)-1].kind == jtText {
					out[len(out)-1].text += txt
				} else {
					out = append(out, jtToken{kind: jtText, text: txt})
				}
			}
		}

		closeSeq := "}}"
		kind := jtExpr
		switch nxt {
		case '%':
			closeSeq = "%}"
			kind = jtStmt
		case '#':
			closeSeq = "#}"
		}
		endIdx := findTagClose(src, pos+2, closeSeq)
		if endIdx < 0 {
			return nil, fmt.Errorf("未闭合的模板标签: 位置 %d", pos)
		}
		inner := src[pos+2 : endIdx]
		if strings.HasPrefix(inner, "-") {
			inner = inner[1:]
			if len(out) > 0 && out[len(out)-1].kind == jtText {
				out[len(out)-1].text = strings.TrimRightFunc(out[len(out)-1].text, unicode.IsSpace)
			}
		}
		if strings.HasSuffix(inner, "-") {
			inner = inner[:len(inner)-1]
			trimNextTextLeft = true
		} else {
			trimNextTextLeft = false
		}
		if nxt != '#' {
			out = append(out, jtToken{kind: kind, text: strings.TrimSpace(inner)})
		}
		i = endIdx + 2
	}
	return out, nil
}

// findTagClose 查找标签结束符（跳过单/双引号内的字符串字面量）。
func findTagClose(src string, start int, closeSeq string) int {
	inQuote := byte(0)
	escaped := false
	for i := start; i+1 < len(src); i++ {
		c := src[i]
		if inQuote != 0 {
			if escaped {
				escaped = false
				continue
			}
			if c == '\\' {
				escaped = true
				continue
			}
			if c == inQuote {
				inQuote = 0
			}
			continue
		}
		if c == '\'' || c == '"' {
			inQuote = c
			continue
		}
		if src[i] == closeSeq[0] && src[i+1] == closeSeq[1] {
			return i
		}
	}
	return -1
}

// ==================== 2. 块级 AST 解析 ====================

type jinjaNode interface{ isJinjaNode() }

type jinjaTextNode struct{ text string }
type jinjaExprNode struct{ expr jExpr }
type jinjaSetNode struct {
	name string
	expr jExpr
}
type jinjaIfBranch struct {
	cond jExpr // nil 表示 else 分支
	body []jinjaNode
}
type jinjaIfNode struct {
	branches []jinjaIfBranch
}
type jinjaForNode struct {
	varName string
	iter    jExpr
	body    []jinjaNode
}

func (jinjaTextNode) isJinjaNode() {}
func (jinjaExprNode) isJinjaNode() {}
func (jinjaSetNode) isJinjaNode()  {}
func (jinjaIfNode) isJinjaNode()   {}
func (jinjaForNode) isJinjaNode()  {}

type jinjaBlockParser struct {
	tokens []jtToken
	pos    int
}

var bannedJinjaTags = map[string]bool{
	"include": true, "extends": true, "import": true, "macro": true, "from": true, "ssi": true, "call": true,
}

func (p *jinjaBlockParser) parseBlock(stopWords map[string]bool) ([]jinjaNode, error) {
	var nodes []jinjaNode
	for p.pos < len(p.tokens) {
		tok := p.tokens[p.pos]
		switch tok.kind {
		case jtText:
			p.pos++
			if tok.text != "" {
				nodes = append(nodes, jinjaTextNode{text: tok.text})
			}
		case jtExpr:
			p.pos++
			ex, err := parseJinjaExpr(tok.text)
			if err != nil {
				return nil, err
			}
			nodes = append(nodes, jinjaExprNode{expr: ex})
		case jtStmt:
			kw, rest := splitStmtHead(tok.text)
			if stopWords != nil && stopWords[kw] {
				return nodes, nil
			}
			if bannedJinjaTags[kw] {
				return nil, fmt.Errorf("安全沙盒禁止使用模板标签: %s", kw)
			}
			p.pos++
			switch kw {
			case "if":
				ifNode, err := p.parseIf(rest)
				if err != nil {
					return nil, err
				}
				nodes = append(nodes, ifNode)
			case "set":
				setNode, err := parseSetStmt(rest)
				if err != nil {
					return nil, err
				}
				nodes = append(nodes, setNode)
			case "for":
				forNode, err := p.parseFor(rest)
				if err != nil {
					return nil, err
				}
				nodes = append(nodes, forNode)
			default:
				return nil, fmt.Errorf("不支持的模板语句: %s", kw)
			}
		}
	}
	if len(stopWords) > 0 {
		return nil, fmt.Errorf("缺少对应的块结束标签")
	}
	return nodes, nil
}

func (p *jinjaBlockParser) parseIf(condStr string) (jinjaIfNode, error) {
	cond, err := parseJinjaExpr(condStr)
	if err != nil {
		return jinjaIfNode{}, err
	}
	stops := map[string]bool{"elif": true, "else": true, "endif": true}
	body, err := p.parseBlock(stops)
	if err != nil {
		return jinjaIfNode{}, err
	}
	node := jinjaIfNode{branches: []jinjaIfBranch{{cond: cond, body: body}}}
	for p.pos < len(p.tokens) {
		kw, rest := splitStmtHead(p.tokens[p.pos].text)
		p.pos++
		switch kw {
		case "elif":
			c, err := parseJinjaExpr(rest)
			if err != nil {
				return jinjaIfNode{}, err
			}
			b, err := p.parseBlock(stops)
			if err != nil {
				return jinjaIfNode{}, err
			}
			node.branches = append(node.branches, jinjaIfBranch{cond: c, body: b})
		case "else":
			b, err := p.parseBlock(map[string]bool{"endif": true})
			if err != nil {
				return jinjaIfNode{}, err
			}
			node.branches = append(node.branches, jinjaIfBranch{cond: nil, body: b})
		case "endif":
			return node, nil
		default:
			return jinjaIfNode{}, fmt.Errorf("if 块遇到意外标签: %s", kw)
		}
	}
	return jinjaIfNode{}, fmt.Errorf("if 语句缺少 endif")
}

func (p *jinjaBlockParser) parseFor(rest string) (jinjaForNode, error) {
	idx := strings.Index(rest, " in ")
	if idx <= 0 {
		return jinjaForNode{}, fmt.Errorf("无效的 for 语句: %s", rest)
	}
	varName := strings.TrimSpace(rest[:idx])
	if !isValidIdent(varName) || strings.HasPrefix(varName, "_") {
		return jinjaForNode{}, fmt.Errorf("非法的循环变量名: %s", varName)
	}
	iterExpr, err := parseJinjaExpr(strings.TrimSpace(rest[idx+4:]))
	if err != nil {
		return jinjaForNode{}, err
	}
	body, err := p.parseBlock(map[string]bool{"endfor": true})
	if err != nil {
		return jinjaForNode{}, err
	}
	if p.pos >= len(p.tokens) {
		return jinjaForNode{}, fmt.Errorf("for 语句缺少 endfor")
	}
	p.pos++ // 消费 endfor
	return jinjaForNode{varName: varName, iter: iterExpr, body: body}, nil
}

func parseSetStmt(rest string) (jinjaSetNode, error) {
	eq := strings.IndexByte(rest, '=')
	if eq <= 0 {
		return jinjaSetNode{}, fmt.Errorf("无效的 set 语句: %s", rest)
	}
	name := strings.TrimSpace(rest[:eq])
	if !isValidIdent(name) || strings.HasPrefix(name, "_") {
		return jinjaSetNode{}, fmt.Errorf("非法的变量名: %s", name)
	}
	ex, err := parseJinjaExpr(strings.TrimSpace(rest[eq+1:]))
	if err != nil {
		return jinjaSetNode{}, err
	}
	return jinjaSetNode{name: name, expr: ex}, nil
}

func splitStmtHead(stmt string) (string, string) {
	s := strings.TrimSpace(stmt)
	for i := 0; i < len(s); i++ {
		if s[i] == ' ' || s[i] == '\t' || s[i] == '\n' || s[i] == '\r' {
			return strings.ToLower(s[:i]), strings.TrimSpace(s[i+1:])
		}
	}
	return strings.ToLower(s), ""
}

func isValidIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if i == 0 {
			if !unicode.IsLetter(r) && r != '_' {
				return false
			}
		} else if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' {
			return false
		}
	}
	return true
}

// ==================== 3. 表达式词法与递归下降解析 ====================

type exTokKind int

const (
	exEOF exTokKind = iota
	exIdent
	exString
	exNumber
	exPunct // ( ) [ ] , . : | ~ + - == != < <= > >=
)

type exTok struct {
	kind exTokKind
	text string
}

func tokenizeExpr(src string) ([]exTok, error) {
	var out []exTok
	n := len(src)
	i := 0
	for i < n {
		c := src[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			i++
			continue
		}
		if c == '\'' || c == '"' {
			quote := c
			i++
			var sb strings.Builder
			closed := false
			for i < n {
				ch := src[i]
				if ch == '\\' && i+1 < n {
					i++
					switch src[i] {
					case 'n':
						sb.WriteByte('\n')
					case 't':
						sb.WriteByte('\t')
					case 'r':
						sb.WriteByte('\r')
					default:
						sb.WriteByte(src[i])
					}
					i++
					continue
				}
				if ch == quote {
					closed = true
					i++
					break
				}
				sb.WriteByte(ch)
				i++
			}
			if !closed {
				return nil, fmt.Errorf("表达式中存在未闭合字符串")
			}
			out = append(out, exTok{kind: exString, text: sb.String()})
			continue
		}
		if c >= '0' && c <= '9' {
			start := i
			for i < n && (src[i] >= '0' && src[i] <= '9') {
				i++
			}
			if i+1 < n && src[i] == '.' && src[i+1] >= '0' && src[i+1] <= '9' {
				i++
				for i < n && (src[i] >= '0' && src[i] <= '9') {
					i++
				}
			}
			out = append(out, exTok{kind: exNumber, text: src[start:i]})
			continue
		}
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_' {
			start := i
			for i < n && ((src[i] >= 'A' && src[i] <= 'Z') || (src[i] >= 'a' && src[i] <= 'z') || (src[i] >= '0' && src[i] <= '9') || src[i] == '_') {
				i++
			}
			out = append(out, exTok{kind: exIdent, text: src[start:i]})
			continue
		}
		// 双字符操作符
		if i+1 < n {
			two := src[i : i+2]
			if two == "==" || two == "!=" || two == "<=" || two == ">=" {
				out = append(out, exTok{kind: exPunct, text: two})
				i += 2
				continue
			}
		}
		if strings.IndexByte("()[],.:|~+-<>", c) >= 0 {
			out = append(out, exTok{kind: exPunct, text: string(c)})
			i++
			continue
		}
		return nil, fmt.Errorf("表达式包含无法识别的字符: %q", c)
	}
	out = append(out, exTok{kind: exEOF})
	return out, nil
}

type jExpr interface {
	eval(env map[string]any) (any, error)
}

type jLiteralExpr struct{ val any }
type jIdentExpr struct{ name string }
type jListExpr struct{ items []jExpr }
type jUnaryNotExpr struct{ inner jExpr }
type jBinaryExpr struct {
	op    string
	left  jExpr
	right jExpr
}
type jTernaryExpr struct {
	cond     jExpr
	thenExpr jExpr
	elseExpr jExpr
}
type jFilterExpr struct {
	target jExpr
	name   string
	args   []jExpr
}
type jMethodExpr struct {
	target jExpr
	name   string
	args   []jExpr
}
type jAttrExpr struct {
	target jExpr
	attr   string
}
type jIndexExpr struct {
	target jExpr
	index  jExpr
}

type exprParser struct {
	toks []exTok
	pos  int
}

func parseJinjaExpr(src string) (jExpr, error) {
	toks, err := tokenizeExpr(src)
	if err != nil {
		return nil, err
	}
	ep := &exprParser{toks: toks}
	ex, err := ep.parseTernary()
	if err != nil {
		return nil, err
	}
	if ep.peek().kind != exEOF {
		return nil, fmt.Errorf("表达式尾部多余符号: %q", ep.peek().text)
	}
	return ex, nil
}

func (p *exprParser) peek() exTok {
	if p.pos >= len(p.toks) {
		return exTok{kind: exEOF}
	}
	return p.toks[p.pos]
}

func (p *exprParser) next() exTok {
	t := p.peek()
	if p.pos < len(p.toks) {
		p.pos++
	}
	return t
}

func (p *exprParser) matchIdent(kw string) bool {
	t := p.peek()
	if t.kind == exIdent && t.text == kw {
		p.pos++
		return true
	}
	return false
}

func (p *exprParser) matchPunct(sym string) bool {
	t := p.peek()
	if t.kind == exPunct && t.text == sym {
		p.pos++
		return true
	}
	return false
}

// parseTernary: or_expr [ 'if' or_expr [ 'else' ternary ] ]
func (p *exprParser) parseTernary() (jExpr, error) {
	expr, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	if p.matchIdent("if") {
		cond, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		var elseEx jExpr = jLiteralExpr{val: ""}
		if p.matchIdent("else") {
			elseEx, err = p.parseTernary()
			if err != nil {
				return nil, err
			}
		}
		return jTernaryExpr{cond: cond, thenExpr: expr, elseExpr: elseEx}, nil
	}
	return expr, nil
}

func (p *exprParser) parseOr() (jExpr, error) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.matchIdent("or") {
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		left = jBinaryExpr{op: "or", left: left, right: right}
	}
	return left, nil
}

func (p *exprParser) parseAnd() (jExpr, error) {
	left, err := p.parseNot()
	if err != nil {
		return nil, err
	}
	for p.matchIdent("and") {
		right, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		left = jBinaryExpr{op: "and", left: left, right: right}
	}
	return left, nil
}

func (p *exprParser) parseNot() (jExpr, error) {
	if p.matchIdent("not") {
		inner, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		return jUnaryNotExpr{inner: inner}, nil
	}
	return p.parseCompare()
}

func (p *exprParser) parseCompare() (jExpr, error) {
	left, err := p.parseAddConcat()
	if err != nil {
		return nil, err
	}
	for {
		t := p.peek()
		if t.kind == exPunct && (t.text == "==" || t.text == "!=" || t.text == "<" || t.text == "<=" || t.text == ">" || t.text == ">=") {
			p.pos++
			right, err := p.parseAddConcat()
			if err != nil {
				return nil, err
			}
			left = jBinaryExpr{op: t.text, left: left, right: right}
			continue
		}
		if t.kind == exIdent && t.text == "in" {
			p.pos++
			right, err := p.parseAddConcat()
			if err != nil {
				return nil, err
			}
			left = jBinaryExpr{op: "in", left: left, right: right}
			continue
		}
		if t.kind == exIdent && t.text == "not" && p.pos+1 < len(p.toks) && p.toks[p.pos+1].kind == exIdent && p.toks[p.pos+1].text == "in" {
			p.pos += 2
			right, err := p.parseAddConcat()
			if err != nil {
				return nil, err
			}
			left = jBinaryExpr{op: "not in", left: left, right: right}
			continue
		}
		break
	}
	return left, nil
}

func (p *exprParser) parseAddConcat() (jExpr, error) {
	left, err := p.parseFilter()
	if err != nil {
		return nil, err
	}
	for {
		t := p.peek()
		if t.kind == exPunct && (t.text == "~" || t.text == "+" || t.text == "-") {
			p.pos++
			right, err := p.parseFilter()
			if err != nil {
				return nil, err
			}
			left = jBinaryExpr{op: t.text, left: left, right: right}
			continue
		}
		break
	}
	return left, nil
}

func (p *exprParser) parseFilter() (jExpr, error) {
	expr, err := p.parsePostfix()
	if err != nil {
		return nil, err
	}
	for p.matchPunct("|") {
		nameTok := p.next()
		if nameTok.kind != exIdent {
			return nil, fmt.Errorf("管道过滤器缺少名称: %q", nameTok.text)
		}
		var args []jExpr
		if p.matchPunct("(") {
			if !p.matchPunct(")") {
				for {
					a, err := p.parseTernary()
					if err != nil {
						return nil, err
					}
					args = append(args, a)
					if p.matchPunct(")") {
						break
					}
					if !p.matchPunct(",") {
						return nil, fmt.Errorf("过滤器 %s 参数缺少逗号或右括号", nameTok.text)
					}
				}
			}
		} else if p.matchPunct(":") {
			// 兼容 Pongo2 冒号参数，例如 |zfill:2 或 |replace:' =>.' 或 |replace:'a','b'
			a, err := p.parsePrimary()
			if err != nil {
				return nil, err
			}
			args = append(args, a)
			for p.matchPunct(",") {
				a2, err := p.parsePrimary()
				if err != nil {
					return nil, err
				}
				args = append(args, a2)
			}
		}
		expr = jFilterExpr{target: expr, name: strings.ToLower(nameTok.text), args: args}
	}
	return expr, nil
}

func (p *exprParser) parsePostfix() (jExpr, error) {
	expr, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}
	for {
		if p.matchPunct(".") {
			attrTok := p.next()
			if attrTok.kind != exIdent {
				return nil, fmt.Errorf("属性访问缺少标识符")
			}
			if strings.HasPrefix(attrTok.text, "_") {
				return nil, fmt.Errorf("安全沙盒禁止访问内部属性: %s", attrTok.text)
			}
			if p.matchPunct("(") {
				var args []jExpr
				if !p.matchPunct(")") {
					for {
						a, err := p.parseTernary()
						if err != nil {
							return nil, err
						}
						args = append(args, a)
						if p.matchPunct(")") {
							break
						}
						if !p.matchPunct(",") {
							return nil, fmt.Errorf("方法 %s 参数缺少逗号或右括号", attrTok.text)
						}
					}
				}
				expr = jMethodExpr{target: expr, name: attrTok.text, args: args}
			} else {
				expr = jAttrExpr{target: expr, attr: attrTok.text}
			}
			continue
		}
		if p.matchPunct("[") {
			idxExpr, err := p.parseTernary()
			if err != nil {
				return nil, err
			}
			if !p.matchPunct("]") {
				return nil, fmt.Errorf("下标访问缺少右括号")
			}
			expr = jIndexExpr{target: expr, index: idxExpr}
			continue
		}
		break
	}
	return expr, nil
}

func (p *exprParser) parsePrimary() (jExpr, error) {
	t := p.next()
	switch t.kind {
	case exString:
		return jLiteralExpr{val: t.text}, nil
	case exNumber:
		if strings.Contains(t.text, ".") {
			f, err := strconv.ParseFloat(t.text, 64)
			if err != nil {
				return nil, err
			}
			return jLiteralExpr{val: f}, nil
		}
		n, err := strconv.Atoi(t.text)
		if err != nil {
			return nil, err
		}
		return jLiteralExpr{val: n}, nil
	case exIdent:
		switch t.text {
		case "true", "True":
			return jLiteralExpr{val: true}, nil
		case "false", "False":
			return jLiteralExpr{val: false}, nil
		case "none", "None", "nil":
			return jLiteralExpr{val: nil}, nil
		}
		if strings.HasPrefix(t.text, "_") {
			return nil, fmt.Errorf("安全沙盒禁止访问内部标识符: %s", t.text)
		}
		return jIdentExpr{name: t.text}, nil
	case exPunct:
		if t.text == "(" {
			inner, err := p.parseTernary()
			if err != nil {
				return nil, err
			}
			if !p.matchPunct(")") {
				return nil, fmt.Errorf("缺少右括号 ')'")
			}
			return inner, nil
		}
		if t.text == "[" {
			var items []jExpr
			if !p.matchPunct("]") {
				for {
					it, err := p.parseTernary()
					if err != nil {
						return nil, err
					}
					items = append(items, it)
					if p.matchPunct("]") {
						break
					}
					if !p.matchPunct(",") {
						return nil, fmt.Errorf("列表字面量缺少逗号或右括号")
					}
					if p.matchPunct("]") {
						break // 允许尾逗号
					}
				}
			}
			return jListExpr{items: items}, nil
		}
		if t.text == "-" {
			inner, err := p.parsePrimary()
			if err != nil {
				return nil, err
			}
			return jBinaryExpr{op: "-", left: jLiteralExpr{val: 0}, right: inner}, nil
		}
	}
	return nil, fmt.Errorf("意外的表达式符号: %q", t.text)
}

// ==================== 4. 节点与表达式求值 ====================

func evalJinjaNodes(nodes []jinjaNode, env map[string]any, out *strings.Builder) error {
	for _, n := range nodes {
		switch nd := n.(type) {
		case jinjaTextNode:
			out.WriteString(nd.text)
		case jinjaExprNode:
			v, err := nd.expr.eval(env)
			if err != nil {
				return err
			}
			out.WriteString(jinjaToString(v))
		case jinjaSetNode:
			v, err := nd.expr.eval(env)
			if err != nil {
				return err
			}
			env[nd.name] = v
		case jinjaIfNode:
			for _, br := range nd.branches {
				if br.cond == nil {
					if err := evalJinjaNodes(br.body, env, out); err != nil {
						return err
					}
					break
				}
				cv, err := br.cond.eval(env)
				if err != nil {
					return err
				}
				if jinjaTruthy(cv) {
					if err := evalJinjaNodes(br.body, env, out); err != nil {
						return err
					}
					break
				}
			}
		case jinjaForNode:
			iv, err := nd.iter.eval(env)
			if err != nil {
				return err
			}
			items := jinjaToSlice(iv)
			oldVal, hadOld := env[nd.varName]
			for _, item := range items {
				env[nd.varName] = item
				if err := evalJinjaNodes(nd.body, env, out); err != nil {
					return err
				}
			}
			if hadOld {
				env[nd.varName] = oldVal
			} else {
				delete(env, nd.varName)
			}
		}
	}
	return nil
}

func (e jLiteralExpr) eval(_ map[string]any) (any, error) { return e.val, nil }

func (e jIdentExpr) eval(env map[string]any) (any, error) {
	return env[e.name], nil
}

func (e jListExpr) eval(env map[string]any) (any, error) {
	out := make([]any, 0, len(e.items))
	for _, it := range e.items {
		v, err := it.eval(env)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func (e jUnaryNotExpr) eval(env map[string]any) (any, error) {
	v, err := e.inner.eval(env)
	if err != nil {
		return nil, err
	}
	return !jinjaTruthy(v), nil
}

func (e jTernaryExpr) eval(env map[string]any) (any, error) {
	cv, err := e.cond.eval(env)
	if err != nil {
		return nil, err
	}
	if jinjaTruthy(cv) {
		return e.thenExpr.eval(env)
	}
	return e.elseExpr.eval(env)
}

func (e jBinaryExpr) eval(env map[string]any) (any, error) {
	switch e.op {
	case "or":
		lv, err := e.left.eval(env)
		if err != nil {
			return nil, err
		}
		if jinjaTruthy(lv) {
			return lv, nil
		}
		return e.right.eval(env)
	case "and":
		lv, err := e.left.eval(env)
		if err != nil {
			return nil, err
		}
		if !jinjaTruthy(lv) {
			return lv, nil
		}
		return e.right.eval(env)
	}
	lv, err := e.left.eval(env)
	if err != nil {
		return nil, err
	}
	rv, err := e.right.eval(env)
	if err != nil {
		return nil, err
	}
	switch e.op {
	case "~":
		return jinjaToString(lv) + jinjaToString(rv), nil
	case "+":
		lf, lok := jinjaToFloat(lv)
		rf, rok := jinjaToFloat(rv)
		if lok && rok {
			return formatNumberIfInt(lf + rf), nil
		}
		return jinjaToString(lv) + jinjaToString(rv), nil
	case "-":
		lf, lok := jinjaToFloat(lv)
		rf, rok := jinjaToFloat(rv)
		if lok && rok {
			return formatNumberIfInt(lf - rf), nil
		}
		return 0, nil
	case "==":
		return jinjaEqual(lv, rv), nil
	case "!=":
		return !jinjaEqual(lv, rv), nil
	case "<", "<=", ">", ">=":
		cmp := jinjaCompare(lv, rv)
		switch e.op {
		case "<":
			return cmp < 0, nil
		case "<=":
			return cmp <= 0, nil
		case ">":
			return cmp > 0, nil
		case ">=":
			return cmp >= 0, nil
		}
	case "in", "not in":
		found := jinjaContains(rv, lv)
		if e.op == "not in" {
			return !found, nil
		}
		return found, nil
	}
	return nil, fmt.Errorf("未知运算符: %s", e.op)
}

func (e jFilterExpr) eval(env map[string]any) (any, error) {
	val, err := e.target.eval(env)
	if err != nil {
		return nil, err
	}
	args := make([]any, 0, len(e.args))
	for _, a := range e.args {
		av, err := a.eval(env)
		if err != nil {
			return nil, err
		}
		args = append(args, av)
	}
	switch e.name {
	case "string":
		return jinjaToString(val), nil
	case "lower":
		return strings.ToLower(jinjaToString(val)), nil
	case "upper":
		return strings.ToUpper(jinjaToString(val)), nil
	case "title":
		return strings.Title(strings.ToLower(jinjaToString(val))), nil //nolint:staticcheck
	case "trim", "strip":
		return strings.TrimSpace(jinjaToString(val)), nil
	case "int":
		if f, ok := jinjaToFloat(val); ok {
			return int(f), nil
		}
		return 0, nil
	case "length", "count":
		if sl, ok := tryAsSlice(val); ok {
			return len(sl), nil
		}
		return len([]rune(jinjaToString(val))), nil
	case "default", "d":
		if jinjaTruthy(val) {
			return val, nil
		}
		if len(args) > 0 {
			return args[0], nil
		}
		return "", nil
	case "zfill":
		width := 0
		if len(args) > 0 {
			if f, ok := jinjaToFloat(args[0]); ok {
				width = int(f)
			}
		}
		return applyZfill(jinjaToString(val), width), nil
	case "replace":
		s := jinjaToString(val)
		if len(args) >= 2 {
			return strings.ReplaceAll(s, jinjaToString(args[0]), jinjaToString(args[1])), nil
		}
		if len(args) == 1 {
			spec := jinjaToString(args[0])
			var parts []string
			if strings.Contains(spec, "=>") {
				parts = strings.SplitN(spec, "=>", 2)
			} else {
				parts = strings.SplitN(spec, ",", 2)
			}
			if len(parts) == 2 {
				return strings.ReplaceAll(s, parts[0], parts[1]), nil
			}
		}
		return s, nil
	case "select":
		items := jinjaToSlice(val)
		out := make([]any, 0, len(items))
		for _, it := range items {
			if jinjaTruthy(it) {
				out = append(out, it)
			}
		}
		return out, nil
	case "reject":
		items := jinjaToSlice(val)
		out := make([]any, 0, len(items))
		for _, it := range items {
			if !jinjaTruthy(it) {
				out = append(out, it)
			}
		}
		return out, nil
	case "join":
		sep := ""
		if len(args) > 0 {
			sep = jinjaToString(args[0])
		}
		items := jinjaToSlice(val)
		strs := make([]string, 0, len(items))
		for _, it := range items {
			strs = append(strs, jinjaToString(it))
		}
		return strings.Join(strs, sep), nil
	case "first":
		items := jinjaToSlice(val)
		if len(items) > 0 {
			return items[0], nil
		}
		return "", nil
	case "last":
		items := jinjaToSlice(val)
		if len(items) > 0 {
			return items[len(items)-1], nil
		}
		return "", nil
	default:
		return nil, fmt.Errorf("不支持的模板过滤器: %s", e.name)
	}
}

func (e jMethodExpr) eval(env map[string]any) (any, error) {
	val, err := e.target.eval(env)
	if err != nil {
		return nil, err
	}
	args := make([]any, 0, len(e.args))
	for _, a := range e.args {
		av, err := a.eval(env)
		if err != nil {
			return nil, err
		}
		args = append(args, av)
	}
	s := jinjaToString(val)
	switch e.name {
	case "zfill":
		width := 0
		if len(args) > 0 {
			if f, ok := jinjaToFloat(args[0]); ok {
				width = int(f)
			}
		}
		return applyZfill(s, width), nil
	case "isdigit":
		return isAllASCIIDigits(s), nil
	case "lower":
		return strings.ToLower(s), nil
	case "upper":
		return strings.ToUpper(s), nil
	case "strip":
		if len(args) > 0 {
			return strings.Trim(s, jinjaToString(args[0])), nil
		}
		return strings.TrimSpace(s), nil
	case "lstrip":
		if len(args) > 0 {
			return strings.TrimLeft(s, jinjaToString(args[0])), nil
		}
		return strings.TrimLeftFunc(s, unicode.IsSpace), nil
	case "rstrip":
		if len(args) > 0 {
			return strings.TrimRight(s, jinjaToString(args[0])), nil
		}
		return strings.TrimRightFunc(s, unicode.IsSpace), nil
	case "replace":
		if len(args) >= 2 {
			return strings.ReplaceAll(s, jinjaToString(args[0]), jinjaToString(args[1])), nil
		}
		return s, nil
	case "startswith":
		if len(args) > 0 {
			return strings.HasPrefix(s, jinjaToString(args[0])), nil
		}
		return false, nil
	case "endswith":
		if len(args) > 0 {
			return strings.HasSuffix(s, jinjaToString(args[0])), nil
		}
		return false, nil
	case "split":
		if len(args) > 0 {
			parts := strings.Split(s, jinjaToString(args[0]))
			res := make([]any, len(parts))
			for i, p := range parts {
				res[i] = p
			}
			return res, nil
		}
		parts := strings.Fields(s)
		res := make([]any, len(parts))
		for i, p := range parts {
			res[i] = p
		}
		return res, nil
	default:
		return nil, fmt.Errorf("安全沙盒不支持的方法调用: .%s()", e.name)
	}
}

func (e jAttrExpr) eval(env map[string]any) (any, error) {
	val, err := e.target.eval(env)
	if err != nil {
		return nil, err
	}
	if m, ok := val.(map[string]any); ok {
		return m[e.attr], nil
	}
	return nil, nil
}

func (e jIndexExpr) eval(env map[string]any) (any, error) {
	val, err := e.target.eval(env)
	if err != nil {
		return nil, err
	}
	iv, err := e.index.eval(env)
	if err != nil {
		return nil, err
	}
	if m, ok := val.(map[string]any); ok {
		return m[jinjaToString(iv)], nil
	}
	if sl, ok := tryAsSlice(val); ok {
		if f, fok := jinjaToFloat(iv); fok {
			idx := int(f)
			if idx < 0 {
				idx = len(sl) + idx
			}
			if idx >= 0 && idx < len(sl) {
				return sl[idx], nil
			}
		}
	}
	return nil, nil
}

func applyZfill(s string, width int) string {
	if width <= 0 || len(s) >= width {
		return s
	}
	return strings.Repeat("0", width-len(s)) + s
}

func jinjaToString(v any) string {
	if v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case float64:
		if math.Trunc(x) == x {
			return strconv.FormatInt(int64(x), 10)
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	default:
		return fmt.Sprint(x)
	}
}

func jinjaTruthy(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return x != ""
	case int:
		return x != 0
	case int64:
		return x != 0
	case float64:
		return x != 0
	case []any:
		return len(x) > 0
	case []string:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return jinjaToString(v) != ""
	}
}

func jinjaToFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case float64:
		return x, true
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(x), 64); err == nil {
			return f, true
		}
	}
	return 0, false
}

func formatNumberIfInt(f float64) any {
	if math.Trunc(f) == f {
		return int(f)
	}
	return f
}

func tryAsSlice(v any) ([]any, bool) {
	switch x := v.(type) {
	case []any:
		return x, true
	case []string:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = s
		}
		return out, true
	case []int:
		out := make([]any, len(x))
		for i, n := range x {
			out[i] = n
		}
		return out, true
	}
	return nil, false
}

func jinjaToSlice(v any) []any {
	if sl, ok := tryAsSlice(v); ok {
		return sl
	}
	if v == nil {
		return nil
	}
	return []any{v}
}

func jinjaEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	af, aok := jinjaToFloat(a)
	bf, bok := jinjaToFloat(b)
	if aok && bok {
		return af == bf
	}
	return jinjaToString(a) == jinjaToString(b)
}

func jinjaCompare(a, b any) int {
	af, aok := jinjaToFloat(a)
	bf, bok := jinjaToFloat(b)
	if aok && bok {
		if af < bf {
			return -1
		}
		if af > bf {
			return 1
		}
		return 0
	}
	return strings.Compare(jinjaToString(a), jinjaToString(b))
}

func jinjaContains(container, elem any) bool {
	if sl, ok := tryAsSlice(container); ok {
		for _, it := range sl {
			if jinjaEqual(it, elem) {
				return true
			}
		}
		return false
	}
	return strings.Contains(jinjaToString(container), jinjaToString(elem))
}
