package notify

import (
	"errors"
	"fmt"
	"html"
	"math"
	"reflect"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// TemplateMaxLength 单个通知模板源码最大字符长度（32KB，对齐旧版安全策略）。
	TemplateMaxLength = 32 * 1024
	// TemplateMaxOutputLength 单个模板单次渲染最大输出长度（64KB）。
	TemplateMaxOutputLength = 64 * 1024
	templateMaxMulFactor    = 4096
	templateMaxSeqMulResult = TemplateMaxLength * 2
	templateMaxPowExponent  = 16
	templateMaxLoopSteps    = 2048
	templateMaxExprDepth    = 64
)

// TemplateDiagnostic 对应前端通知模板编辑器的行内诊断条目契约。
type TemplateDiagnostic struct {
	Line     int    `json:"line"`
	Column   int    `json:"column"`
	Message  string `json:"message"`
	Severity string `json:"severity"`         // "error" | "warning"
	Target   string `json:"target,omitempty"` // "plain" | "rich"
}

func makeDiagnostic(line, col int, msg, severity, target string) TemplateDiagnostic {
	if line < 1 {
		line = 1
	}
	if col < 1 {
		col = 1
	}
	if severity == "" {
		severity = "error"
	}
	return TemplateDiagnostic{
		Line:     line,
		Column:   col,
		Message:  msg,
		Severity: severity,
		Target:   target,
	}
}

func offsetToLineCol(text string, byteOffset int) (int, int) {
	if byteOffset < 0 {
		byteOffset = 0
	}
	if byteOffset > len(text) {
		byteOffset = len(text)
	}
	prefix := text[:byteOffset]
	line := strings.Count(prefix, "\n") + 1
	lastNL := strings.LastIndexByte(prefix, '\n')
	var colBytes string
	if lastNL >= 0 {
		colBytes = prefix[lastNL+1:]
	} else {
		colBytes = prefix
	}
	return line, utf8.RuneCountInString(colBytes) + 1
}

var (
	forbiddenJinjaDirectives = map[string]bool{
		"include": true, "extends": true, "import": true, "from": true,
		"macro": true, "call": true, "do": true, "with": true, "autoescape": true,
		"ssi": true, "block": true,
	}
	forbiddenJinjaNames = map[string]bool{
		"__import__": true, "eval": true, "exec": true, "open": true, "compile": true,
		"globals": true, "locals": true, "vars": true, "getattr": true, "setattr": true,
		"delattr": true, "cycler": true, "joiner": true, "namespace": true, "lipsum": true,
		"range": true, "config": true, "request": true, "self": true,
	}
	forbiddenJinjaFilters = map[string]bool{
		"attr": true, "map": true, "selectattr": true, "rejectattr": true,
		"groupby": true, "sort": true, "unique": true, "min": true, "max": true,
	}
	allowedJinjaMethods = map[string]bool{
		"lower": true, "upper": true, "strip": true, "lstrip": true, "rstrip": true,
		"replace": true, "split": true, "rsplit": true, "join": true,
		"startswith": true, "endswith": true, "zfill": true, "title": true,
		"capitalize": true, "get": true, "keys": true, "values": true, "items": true,
		"isdigit": true, "isnumeric": true, "isalpha": true, "isalnum": true, "count": true,
	}
	allowedJinjaFunctions = map[string]bool{
		"str": true, "int": true, "float": true, "len": true,
		"min": true, "max": true, "abs": true, "round": true, "bool": true,
	}
)

// ==================== Jinja2 模板词法块扫描 ====================

type jinjaBlockKind int

const (
	jbText jinjaBlockKind = iota
	jbExpr
	jbStmt
	jbComment
)

type jinjaBlock struct {
	kind      jinjaBlockKind
	raw       string
	inner     string
	trimLeft  bool
	trimRight bool
	line      int
	col       int
}

type jinjaSyntaxErr struct {
	line int
	col  int
	msg  string
}

func (e *jinjaSyntaxErr) Error() string {
	return fmt.Sprintf("第 %d 行第 %d 列：%s", e.line, e.col, e.msg)
}

func scanJinjaBlocks(src string) ([]jinjaBlock, *jinjaSyntaxErr) {
	var blocks []jinjaBlock
	i := 0
	n := len(src)
	textStart := 0

	flushText := func(end int) {
		if end > textStart {
			line, col := offsetToLineCol(src, textStart)
			blocks = append(blocks, jinjaBlock{
				kind:  jbText,
				raw:   src[textStart:end],
				inner: src[textStart:end],
				line:  line,
				col:   col,
			})
		}
	}

	for i < n {
		if src[i] == '{' && i+1 < n && (src[i+1] == '{' || src[i+1] == '%' || src[i+1] == '#') {
			flushText(i)
			start := i
			line, col := offsetToLineCol(src, start)
			opener := src[i+1]
			var closer string
			var kind jinjaBlockKind
			switch opener {
			case '{':
				closer = "}}"
				kind = jbExpr
			case '%':
				closer = "%}"
				kind = jbStmt
			default:
				closer = "#}"
				kind = jbComment
			}
			// 扫描到对应结束定界符（对表达式/语句跳过引号内定界符）
			j := i + 2
			trimLeft := false
			if j < n && src[j] == '-' {
				trimLeft = true
				j++
			}
			inQuote := byte(0)
			escaped := false
			found := -1
			for j < n {
				ch := src[j]
				if kind != jbComment {
					if inQuote != 0 {
						if escaped {
							escaped = false
						} else if ch == '\\' {
							escaped = true
						} else if ch == inQuote {
							inQuote = 0
						}
						j++
						continue
					}
					if ch == '\'' || ch == '"' {
						inQuote = ch
						j++
						continue
					}
				}
				if j+1 < n && src[j] == closer[0] && src[j+1] == closer[1] {
					found = j
					break
				}
				j++
			}
			if found < 0 {
				return nil, &jinjaSyntaxErr{line: line, col: col, msg: fmt.Sprintf("未闭合的 Jinja2 标签（缺少 %s）", closer)}
			}
			innerStart := start + 2
			if trimLeft {
				innerStart++
			}
			innerEnd := found
			trimRight := false
			if innerEnd > innerStart && src[innerEnd-1] == '-' {
				trimRight = true
				innerEnd--
			}
			blocks = append(blocks, jinjaBlock{
				kind:      kind,
				raw:       src[start : found+2],
				inner:     strings.TrimSpace(src[innerStart:innerEnd]),
				trimLeft:  trimLeft,
				trimRight: trimRight,
				line:      line,
				col:       col,
			})
			i = found + 2
			textStart = i
			continue
		}
		i++
	}
	flushText(n)

	// 应用 {%- / -%} 空白裁剪控制
	for idx := range blocks {
		if blocks[idx].kind == jbText {
			continue
		}
		if blocks[idx].trimLeft && idx > 0 && blocks[idx-1].kind == jbText {
			blocks[idx-1].inner = strings.TrimRightFunc(blocks[idx-1].inner, unicode.IsSpace)
		}
		if blocks[idx].trimRight && idx+1 < len(blocks) && blocks[idx+1].kind == jbText {
			blocks[idx+1].inner = strings.TrimLeftFunc(blocks[idx+1].inner, unicode.IsSpace)
		}
	}
	return blocks, nil
}

// ==================== 表达式词法器与递归下降 AST ====================

type jTokKind int

const (
	jtEOF jTokKind = iota
	jtIdent
	jtString
	jtInt
	jtFloat
	jtLParen
	jtRParen
	jtLBracket
	jtRBracket
	jtLBrace
	jtRBrace
	jtComma
	jtDot
	jtColon
	jtPipe
	jtTilde
	jtPlus
	jtMinus
	jtStar
	jtStarStar
	jtSlash
	jtSlashSlash
	jtPercent
	jtEq
	jtNe
	jtLt
	jtLe
	jtGt
	jtGe
	jtAssign
)

type jTok struct {
	kind jTokKind
	val  string
	line int
	col  int
}

func lexJinjaExpr(src string, baseLine, baseCol int) ([]jTok, *jinjaSyntaxErr) {
	var toks []jTok
	i := 0
	n := len(src)
	line := baseLine
	col := baseCol

	advance := func() byte {
		ch := src[i]
		i++
		if ch == '\n' {
			line++
			col = 1
		} else {
			col++
		}
		return ch
	}

	for i < n {
		ch := src[i]
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			advance()
			continue
		}
		startLine, startCol := line, col

		if ch == '\'' || ch == '"' {
			quote := advance()
			var sb strings.Builder
			closed := false
			for i < n {
				c := advance()
				if c == '\\' {
					if i >= n {
						return nil, &jinjaSyntaxErr{line: startLine, col: startCol, msg: "字符串转义未完整结束"}
					}
					esc := advance()
					switch esc {
					case 'n':
						sb.WriteByte('\n')
					case 'r':
						sb.WriteByte('\r')
					case 't':
						sb.WriteByte('\t')
					case '\\':
						sb.WriteByte('\\')
					case '\'':
						sb.WriteByte('\'')
					case '"':
						sb.WriteByte('"')
					default:
						sb.WriteByte('\\')
						sb.WriteByte(esc)
					}
					continue
				}
				if c == quote {
					closed = true
					break
				}
				sb.WriteByte(c)
			}
			if !closed {
				return nil, &jinjaSyntaxErr{line: startLine, col: startCol, msg: "未闭合的字符串字面量"}
			}
			toks = append(toks, jTok{kind: jtString, val: sb.String(), line: startLine, col: startCol})
			continue
		}

		if ch >= '0' && ch <= '9' {
			start := i
			isFloat := false
			for i < n && src[i] >= '0' && src[i] <= '9' {
				advance()
			}
			if i+1 < n && src[i] == '.' && src[i+1] >= '0' && src[i+1] <= '9' {
				isFloat = true
				advance()
				for i < n && src[i] >= '0' && src[i] <= '9' {
					advance()
				}
			}
			kind := jtInt
			if isFloat {
				kind = jtFloat
			}
			toks = append(toks, jTok{kind: kind, val: src[start:i], line: startLine, col: startCol})
			continue
		}

		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_' {
			start := i
			for i < n && ((src[i] >= 'a' && src[i] <= 'z') || (src[i] >= 'A' && src[i] <= 'Z') || (src[i] >= '0' && src[i] <= '9') || src[i] == '_') {
				advance()
			}
			toks = append(toks, jTok{kind: jtIdent, val: src[start:i], line: startLine, col: startCol})
			continue
		}

		// 双字符运算符
		if i+1 < n {
			two := src[i : i+2]
			var k jTokKind
			switch two {
			case "==":
				k = jtEq
			case "!=":
				k = jtNe
			case "<=":
				k = jtLe
			case ">=":
				k = jtGe
			case "**":
				k = jtStarStar
			case "//":
				k = jtSlashSlash
			}
			if k != 0 {
				advance()
				advance()
				toks = append(toks, jTok{kind: k, val: two, line: startLine, col: startCol})
				continue
			}
		}

		advance()
		switch ch {
		case '(':
			toks = append(toks, jTok{kind: jtLParen, val: "(", line: startLine, col: startCol})
		case ')':
			toks = append(toks, jTok{kind: jtRParen, val: ")", line: startLine, col: startCol})
		case '[':
			toks = append(toks, jTok{kind: jtLBracket, val: "[", line: startLine, col: startCol})
		case ']':
			toks = append(toks, jTok{kind: jtRBracket, val: "]", line: startLine, col: startCol})
		case '{':
			toks = append(toks, jTok{kind: jtLBrace, val: "{", line: startLine, col: startCol})
		case '}':
			toks = append(toks, jTok{kind: jtRBrace, val: "}", line: startLine, col: startCol})
		case ',':
			toks = append(toks, jTok{kind: jtComma, val: ",", line: startLine, col: startCol})
		case '.':
			toks = append(toks, jTok{kind: jtDot, val: ".", line: startLine, col: startCol})
		case ':':
			toks = append(toks, jTok{kind: jtColon, val: ":", line: startLine, col: startCol})
		case '|':
			toks = append(toks, jTok{kind: jtPipe, val: "|", line: startLine, col: startCol})
		case '~':
			toks = append(toks, jTok{kind: jtTilde, val: "~", line: startLine, col: startCol})
		case '+':
			toks = append(toks, jTok{kind: jtPlus, val: "+", line: startLine, col: startCol})
		case '-':
			toks = append(toks, jTok{kind: jtMinus, val: "-", line: startLine, col: startCol})
		case '*':
			toks = append(toks, jTok{kind: jtStar, val: "*", line: startLine, col: startCol})
		case '/':
			toks = append(toks, jTok{kind: jtSlash, val: "/", line: startLine, col: startCol})
		case '%':
			toks = append(toks, jTok{kind: jtPercent, val: "%", line: startLine, col: startCol})
		case '<':
			toks = append(toks, jTok{kind: jtLt, val: "<", line: startLine, col: startCol})
		case '>':
			toks = append(toks, jTok{kind: jtGt, val: ">", line: startLine, col: startCol})
		case '=':
			toks = append(toks, jTok{kind: jtAssign, val: "=", line: startLine, col: startCol})
		default:
			return nil, &jinjaSyntaxErr{line: startLine, col: startCol, msg: fmt.Sprintf("不支持的字符 %q", string(ch))}
		}
	}

	toks = append(toks, jTok{kind: jtEOF, line: line, col: col})
	return toks, nil
}

// ==================== AST 节点定义 ====================

type jNode interface {
	jNodeMarker()
}

type jTextNode struct {
	text string
	line int
}

type jPrintNode struct {
	expr jExpr
	line int
}

type jIfBranch struct {
	cond jExpr
	body []jNode
	line int
}

type jIfNode struct {
	branches []jIfBranch
	elseBody []jNode
	line     int
}

type jForNode struct {
	varName  string
	iter     jExpr
	body     []jNode
	elseBody []jNode
	line     int
}

type jSetNode struct {
	varName string
	value   jExpr
	line    int
}

func (*jTextNode) jNodeMarker()  {}
func (*jPrintNode) jNodeMarker() {}
func (*jIfNode) jNodeMarker()    {}
func (*jForNode) jNodeMarker()   {}
func (*jSetNode) jNodeMarker()   {}

type jExpr interface {
	exprLine() int
}

type jConstExpr struct {
	val  any
	line int
}

type jNameExpr struct {
	name string
	line int
}

type jListExpr struct {
	items []jExpr
	line  int
}

type jDictExpr struct {
	keys []jExpr
	vals []jExpr
	line int
}

type jUnaryExpr struct {
	op   string
	x    jExpr
	line int
}

type jBinaryExpr struct {
	op          string
	left, right jExpr
	line        int
}

type jTernaryExpr struct {
	cond, thenExpr, elseExpr jExpr
	line                     int
}

type jTestExpr struct {
	x       jExpr
	name    string
	negated bool
	line    int
}

type jFilterExpr struct {
	x    jExpr
	name string
	args []jExpr
	line int
}

type jAttrExpr struct {
	x    jExpr
	attr string
	line int
}

type jIndexExpr struct {
	x       jExpr
	index   jExpr
	isSlice bool
	start   jExpr
	stop    jExpr
	line    int
}

type jCallExpr struct {
	callee jExpr
	args   []jExpr
	line   int
}

func (e *jConstExpr) exprLine() int   { return e.line }
func (e *jNameExpr) exprLine() int    { return e.line }
func (e *jListExpr) exprLine() int    { return e.line }
func (e *jDictExpr) exprLine() int    { return e.line }
func (e *jUnaryExpr) exprLine() int   { return e.line }
func (e *jBinaryExpr) exprLine() int  { return e.line }
func (e *jTernaryExpr) exprLine() int { return e.line }
func (e *jTestExpr) exprLine() int    { return e.line }
func (e *jFilterExpr) exprLine() int  { return e.line }
func (e *jAttrExpr) exprLine() int    { return e.line }
func (e *jIndexExpr) exprLine() int   { return e.line }
func (e *jCallExpr) exprLine() int    { return e.line }

type exprParser struct {
	toks  []jTok
	pos   int
	depth int
}

func (p *exprParser) peek() jTok {
	if p.pos >= len(p.toks) {
		return jTok{kind: jtEOF}
	}
	return p.toks[p.pos]
}

func (p *exprParser) next() jTok {
	t := p.peek()
	if p.pos < len(p.toks) {
		p.pos++
	}
	return t
}

func (p *exprParser) isKeyword(kw string) bool {
	t := p.peek()
	return t.kind == jtIdent && t.val == kw
}

func parseJinjaExpression(src string, line, col int) (jExpr, *jinjaSyntaxErr) {
	toks, err := lexJinjaExpr(src, line, col)
	if err != nil {
		return nil, err
	}
	p := &exprParser{toks: toks}
	expr, err := p.parseExpr()
	if err != nil {
		return nil, err
	}
	if p.peek().kind != jtEOF {
		t := p.peek()
		return nil, &jinjaSyntaxErr{line: t.line, col: t.col, msg: fmt.Sprintf("表达式尾部出现多余符号 %q", t.val)}
	}
	return expr, nil
}

func (p *exprParser) parseExpr() (jExpr, *jinjaSyntaxErr) {
	p.depth++
	if p.depth > templateMaxExprDepth {
		t := p.peek()
		return nil, &jinjaSyntaxErr{line: t.line, col: t.col, msg: "表达式嵌套层数超过安全上限"}
	}
	defer func() { p.depth-- }()

	x, err := p.parseOr()
	if err != nil {
		return nil, err
	}
	// 支持 Jinja2 三元表达式: expr1 if cond else expr2
	if p.isKeyword("if") {
		ifTok := p.next()
		cond, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		var elseExpr jExpr = &jConstExpr{val: "", line: ifTok.line}
		if p.isKeyword("else") {
			p.next()
			elseExpr, err = p.parseExpr()
			if err != nil {
				return nil, err
			}
		}
		return &jTernaryExpr{cond: cond, thenExpr: x, elseExpr: elseExpr, line: ifTok.line}, nil
	}
	return x, nil
}

func (p *exprParser) parseOr() (jExpr, *jinjaSyntaxErr) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.isKeyword("or") {
		tok := p.next()
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		left = &jBinaryExpr{op: "or", left: left, right: right, line: tok.line}
	}
	return left, nil
}

func (p *exprParser) parseAnd() (jExpr, *jinjaSyntaxErr) {
	left, err := p.parseNot()
	if err != nil {
		return nil, err
	}
	for p.isKeyword("and") {
		tok := p.next()
		right, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		left = &jBinaryExpr{op: "and", left: left, right: right, line: tok.line}
	}
	return left, nil
}

func (p *exprParser) parseNot() (jExpr, *jinjaSyntaxErr) {
	if p.isKeyword("not") {
		tok := p.next()
		x, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		return &jUnaryExpr{op: "not", x: x, line: tok.line}, nil
	}
	return p.parseCompare()
}

func (p *exprParser) parseCompare() (jExpr, *jinjaSyntaxErr) {
	left, err := p.parseConcat()
	if err != nil {
		return nil, err
	}
	for {
		t := p.peek()
		switch {
		case t.kind == jtEq || t.kind == jtNe || t.kind == jtLt || t.kind == jtLe || t.kind == jtGt || t.kind == jtGe:
			p.next()
			right, err := p.parseConcat()
			if err != nil {
				return nil, err
			}
			left = &jBinaryExpr{op: t.val, left: left, right: right, line: t.line}
		case p.isKeyword("in"):
			p.next()
			right, err := p.parseConcat()
			if err != nil {
				return nil, err
			}
			left = &jBinaryExpr{op: "in", left: left, right: right, line: t.line}
		case p.isKeyword("not") && p.pos+1 < len(p.toks) && p.toks[p.pos+1].kind == jtIdent && p.toks[p.pos+1].val == "in":
			p.next()
			p.next()
			right, err := p.parseConcat()
			if err != nil {
				return nil, err
			}
			left = &jBinaryExpr{op: "not in", left: left, right: right, line: t.line}
		case p.isKeyword("is"):
			p.next()
			negated := false
			if p.isKeyword("not") {
				negated = true
				p.next()
			}
			nt := p.next()
			if nt.kind != jtIdent {
				return nil, &jinjaSyntaxErr{line: nt.line, col: nt.col, msg: "is 测试后缺少测试名称"}
			}
			left = &jTestExpr{x: left, name: strings.ToLower(nt.val), negated: negated, line: t.line}
		default:
			return left, nil
		}
	}
}

func (p *exprParser) parseConcat() (jExpr, *jinjaSyntaxErr) {
	left, err := p.parseAddSub()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == jtTilde {
		tok := p.next()
		right, err := p.parseAddSub()
		if err != nil {
			return nil, err
		}
		left = &jBinaryExpr{op: "~", left: left, right: right, line: tok.line}
	}
	return left, nil
}

func (p *exprParser) parseAddSub() (jExpr, *jinjaSyntaxErr) {
	left, err := p.parseMulDiv()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == jtPlus || p.peek().kind == jtMinus {
		tok := p.next()
		right, err := p.parseMulDiv()
		if err != nil {
			return nil, err
		}
		left = &jBinaryExpr{op: tok.val, left: left, right: right, line: tok.line}
	}
	return left, nil
}

func (p *exprParser) parseMulDiv() (jExpr, *jinjaSyntaxErr) {
	left, err := p.parsePow()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == jtStar || p.peek().kind == jtSlash || p.peek().kind == jtSlashSlash || p.peek().kind == jtPercent {
		tok := p.next()
		right, err := p.parsePow()
		if err != nil {
			return nil, err
		}
		left = &jBinaryExpr{op: tok.val, left: left, right: right, line: tok.line}
	}
	return left, nil
}

func (p *exprParser) parsePow() (jExpr, *jinjaSyntaxErr) {
	left, err := p.parseUnary()
	if err != nil {
		return nil, err
	}
	if p.peek().kind == jtStarStar {
		tok := p.next()
		right, err := p.parsePow()
		if err != nil {
			return nil, err
		}
		return &jBinaryExpr{op: "**", left: left, right: right, line: tok.line}, nil
	}
	return left, nil
}

func (p *exprParser) parseUnary() (jExpr, *jinjaSyntaxErr) {
	if p.peek().kind == jtPlus || p.peek().kind == jtMinus {
		tok := p.next()
		x, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return &jUnaryExpr{op: tok.val, x: x, line: tok.line}, nil
	}
	return p.parseFilter()
}

func (p *exprParser) parseFilter() (jExpr, *jinjaSyntaxErr) {
	x, err := p.parsePostfix()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == jtPipe {
		pipeTok := p.next()
		nt := p.next()
		if nt.kind != jtIdent {
			return nil, &jinjaSyntaxErr{line: nt.line, col: nt.col, msg: "管道符 | 后缺少过滤器名称"}
		}
		var args []jExpr
		if p.peek().kind == jtLParen {
			p.next()
			if p.peek().kind != jtRParen {
				for {
					// 容忍 keyword=val 过滤器参数（如 default(value='-', boolean=true)）
					if p.peek().kind == jtIdent && p.pos+1 < len(p.toks) && p.toks[p.pos+1].kind == jtAssign {
						p.next()
						p.next()
					}
					arg, err := p.parseExpr()
					if err != nil {
						return nil, err
					}
					args = append(args, arg)
					if p.peek().kind == jtComma {
						p.next()
						if p.peek().kind == jtRParen {
							break
						}
						continue
					}
					break
				}
			}
			if p.peek().kind != jtRParen {
				t := p.peek()
				return nil, &jinjaSyntaxErr{line: t.line, col: t.col, msg: "过滤器参数列表缺少闭合括号 ')'"}
			}
			p.next()
		}
		x = &jFilterExpr{x: x, name: nt.val, args: args, line: pipeTok.line}
	}
	return x, nil
}

func (p *exprParser) parsePostfix() (jExpr, *jinjaSyntaxErr) {
	x, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}
	for {
		switch p.peek().kind {
		case jtDot:
			dotTok := p.next()
			nt := p.next()
			if nt.kind != jtIdent {
				return nil, &jinjaSyntaxErr{line: nt.line, col: nt.col, msg: "属性访问 '.' 后缺少标识符"}
			}
			x = &jAttrExpr{x: x, attr: nt.val, line: dotTok.line}
		case jtLBracket:
			brTok := p.next()
			var startExpr, stopExpr jExpr
			isSlice := false
			if p.peek().kind == jtColon {
				isSlice = true
				p.next()
				if p.peek().kind != jtRBracket {
					stopExpr, err = p.parseExpr()
					if err != nil {
						return nil, err
					}
				}
			} else {
				first, err := p.parseExpr()
				if err != nil {
					return nil, err
				}
				if p.peek().kind == jtColon {
					isSlice = true
					startExpr = first
					p.next()
					if p.peek().kind != jtRBracket {
						stopExpr, err = p.parseExpr()
						if err != nil {
							return nil, err
						}
					}
				} else {
					if p.peek().kind != jtRBracket {
						t := p.peek()
						return nil, &jinjaSyntaxErr{line: t.line, col: t.col, msg: "下标访问缺少闭合括号 ']'"}
					}
					p.next()
					x = &jIndexExpr{x: x, index: first, line: brTok.line}
					continue
				}
			}
			if p.peek().kind != jtRBracket {
				t := p.peek()
				return nil, &jinjaSyntaxErr{line: t.line, col: t.col, msg: "切片表达式缺少闭合括号 ']'"}
			}
			p.next()
			x = &jIndexExpr{x: x, isSlice: isSlice, start: startExpr, stop: stopExpr, line: brTok.line}
		case jtLParen:
			callTok := p.next()
			var args []jExpr
			if p.peek().kind != jtRParen {
				for {
					arg, err := p.parseExpr()
					if err != nil {
						return nil, err
					}
					args = append(args, arg)
					if p.peek().kind == jtComma {
						p.next()
						if p.peek().kind == jtRParen {
							break
						}
						continue
					}
					break
				}
			}
			if p.peek().kind != jtRParen {
				t := p.peek()
				return nil, &jinjaSyntaxErr{line: t.line, col: t.col, msg: "函数/方法调用缺少闭合括号 ')'"}
			}
			p.next()
			x = &jCallExpr{callee: x, args: args, line: callTok.line}
		default:
			return x, nil
		}
	}
}

func (p *exprParser) parsePrimary() (jExpr, *jinjaSyntaxErr) {
	t := p.next()
	switch t.kind {
	case jtString:
		return &jConstExpr{val: t.val, line: t.line}, nil
	case jtInt:
		v, err := strconv.ParseInt(t.val, 10, 64)
		if err != nil {
			return nil, &jinjaSyntaxErr{line: t.line, col: t.col, msg: "无效整数常量"}
		}
		return &jConstExpr{val: v, line: t.line}, nil
	case jtFloat:
		v, err := strconv.ParseFloat(t.val, 64)
		if err != nil {
			return nil, &jinjaSyntaxErr{line: t.line, col: t.col, msg: "无效浮点数常量"}
		}
		return &jConstExpr{val: v, line: t.line}, nil
	case jtIdent:
		switch t.val {
		case "true", "True":
			return &jConstExpr{val: true, line: t.line}, nil
		case "false", "False":
			return &jConstExpr{val: false, line: t.line}, nil
		case "none", "None":
			return &jConstExpr{val: nil, line: t.line}, nil
		default:
			return &jNameExpr{name: t.val, line: t.line}, nil
		}
	case jtLParen:
		if p.peek().kind == jtRParen {
			p.next()
			return &jListExpr{line: t.line}, nil
		}
		first, err := p.parseExpr()
		if err != nil {
			return nil, err
		}
		if p.peek().kind == jtComma {
			items := []jExpr{first}
			for p.peek().kind == jtComma {
				p.next()
				if p.peek().kind == jtRParen {
					break
				}
				it, err := p.parseExpr()
				if err != nil {
					return nil, err
				}
				items = append(items, it)
			}
			if p.peek().kind != jtRParen {
				nt := p.peek()
				return nil, &jinjaSyntaxErr{line: nt.line, col: nt.col, msg: "元组缺少闭合括号 ')'"}
			}
			p.next()
			return &jListExpr{items: items, line: t.line}, nil
		}
		if p.peek().kind != jtRParen {
			nt := p.peek()
			return nil, &jinjaSyntaxErr{line: nt.line, col: nt.col, msg: "括号表达式缺少闭合 ')'"}
		}
		p.next()
		return first, nil
	case jtLBracket:
		var items []jExpr
		if p.peek().kind != jtRBracket {
			for {
				it, err := p.parseExpr()
				if err != nil {
					return nil, err
				}
				items = append(items, it)
				if p.peek().kind == jtComma {
					p.next()
					if p.peek().kind == jtRBracket {
						break
					}
					continue
				}
				break
			}
		}
		if p.peek().kind != jtRBracket {
			nt := p.peek()
			return nil, &jinjaSyntaxErr{line: nt.line, col: nt.col, msg: "列表字面量缺少闭合 ']'"}
		}
		p.next()
		return &jListExpr{items: items, line: t.line}, nil
	case jtLBrace:
		var keys, vals []jExpr
		if p.peek().kind != jtRBrace {
			for {
				k, err := p.parseExpr()
				if err != nil {
					return nil, err
				}
				if p.peek().kind != jtColon {
					nt := p.peek()
					return nil, &jinjaSyntaxErr{line: nt.line, col: nt.col, msg: "字典字面量缺少冒号 ':'"}
				}
				p.next()
				v, err := p.parseExpr()
				if err != nil {
					return nil, err
				}
				keys = append(keys, k)
				vals = append(vals, v)
				if p.peek().kind == jtComma {
					p.next()
					if p.peek().kind == jtRBrace {
						break
					}
					continue
				}
				break
			}
		}
		if p.peek().kind != jtRBrace {
			nt := p.peek()
			return nil, &jinjaSyntaxErr{line: nt.line, col: nt.col, msg: "字典字面量缺少闭合 '}'"}
		}
		p.next()
		return &jDictExpr{keys: keys, vals: vals, line: t.line}, nil
	default:
		return nil, &jinjaSyntaxErr{line: t.line, col: t.col, msg: fmt.Sprintf("意外的表达式标记 %q", t.val)}
	}
}

// ==================== 模板块解析与安全审计 ====================

type parsedJinjaTemplate struct {
	nodes  []jNode
	diags  []TemplateDiagnostic
	hasErr bool
}

func parseAndAuditJinjaTemplate(src string) *parsedJinjaTemplate {
	res := &parsedJinjaTemplate{}
	if len(src) > TemplateMaxLength {
		l, c := offsetToLineCol(src, TemplateMaxLength)
		res.diags = append(res.diags, makeDiagnostic(l, c, fmt.Sprintf("模板长度超过上限（%d 字符）", TemplateMaxLength), "error", ""))
		res.hasErr = true
		return res
	}
	blocks, serr := scanJinjaBlocks(src)
	if serr != nil {
		res.diags = append(res.diags, makeDiagnostic(serr.line, serr.col, "Jinja2 语法错误："+serr.msg, "error", ""))
		res.hasErr = true
		return res
	}

	idx := 0
	var parseBlockList func(stopAt map[string]bool) ([]jNode, string, *jinjaBlock, *jinjaSyntaxErr)
	parseBlockList = func(stopAt map[string]bool) ([]jNode, string, *jinjaBlock, *jinjaSyntaxErr) {
		var nodes []jNode
		for idx < len(blocks) {
			blk := blocks[idx]
			idx++
			switch blk.kind {
			case jbComment:
				continue
			case jbText:
				if blk.inner != "" {
					nodes = append(nodes, &jTextNode{text: blk.inner, line: blk.line})
				}
			case jbExpr:
				if blk.inner == "" {
					return nil, "", nil, &jinjaSyntaxErr{line: blk.line, col: blk.col, msg: "空的模板表达式 {{ }}"}
				}
				expr, err := parseJinjaExpression(blk.inner, blk.line, blk.col+2)
				if err != nil {
					return nil, "", nil, err
				}
				nodes = append(nodes, &jPrintNode{expr: expr, line: blk.line})
			case jbStmt:
				kw, rest := splitFirstWord(blk.inner)
				if kw == "" {
					return nil, "", nil, &jinjaSyntaxErr{line: blk.line, col: blk.col, msg: "空的模板语句 {% %}"}
				}
				if stopAt != nil && stopAt[kw] {
					return nodes, kw, &blk, nil
				}
				if forbiddenJinjaDirectives[kw] {
					res.diags = append(res.diags, makeDiagnostic(blk.line, blk.col, fmt.Sprintf("包含不允许的模板指令：%s", kw), "error", ""))
					// 跳过配对的 endmacro 等（仅扫描继续）
					continue
				}
				switch kw {
				case "if":
					if rest == "" {
						return nil, "", nil, &jinjaSyntaxErr{line: blk.line, col: blk.col, msg: "if 语句缺少条件表达式"}
					}
					cond, err := parseJinjaExpression(rest, blk.line, blk.col+5)
					if err != nil {
						return nil, "", nil, err
					}
					ifNode := &jIfNode{line: blk.line}
					curCond := cond
					curLine := blk.line
					for {
						body, stopKW, stopBlk, err := parseBlockList(map[string]bool{"elif": true, "else": true, "endif": true})
						if err != nil {
							return nil, "", nil, err
						}
						if stopKW == "" {
							return nil, "", nil, &jinjaSyntaxErr{line: blk.line, col: blk.col, msg: "if 语句未闭合，缺少 {% endif %}"}
						}
						if curCond != nil {
							ifNode.branches = append(ifNode.branches, jIfBranch{cond: curCond, body: body, line: curLine})
						} else {
							ifNode.elseBody = body
						}
						if stopKW == "endif" {
							break
						}
						if stopKW == "elif" {
							if curCond == nil {
								return nil, "", nil, &jinjaSyntaxErr{line: stopBlk.line, col: stopBlk.col, msg: "else 后不能再出现 elif"}
							}
							_, elifRest := splitFirstWord(stopBlk.inner)
							if elifRest == "" {
								return nil, "", nil, &jinjaSyntaxErr{line: stopBlk.line, col: stopBlk.col, msg: "elif 语句缺少条件表达式"}
							}
							nextCond, err := parseJinjaExpression(elifRest, stopBlk.line, stopBlk.col+7)
							if err != nil {
								return nil, "", nil, err
							}
							curCond = nextCond
							curLine = stopBlk.line
						} else if stopKW == "else" {
							if curCond == nil {
								return nil, "", nil, &jinjaSyntaxErr{line: stopBlk.line, col: stopBlk.col, msg: "重复的 else 分支"}
							}
							curCond = nil
							curLine = stopBlk.line
						}
					}
					nodes = append(nodes, ifNode)

				case "for":
					varName, iterStr, ok := parseForHeader(rest)
					if !ok {
						return nil, "", nil, &jinjaSyntaxErr{line: blk.line, col: blk.col, msg: "for 语句格式无效（应为 {% for x in seq %}）"}
					}
					iterExpr, err := parseJinjaExpression(iterStr, blk.line, blk.col+6)
					if err != nil {
						return nil, "", nil, err
					}
					forNode := &jForNode{varName: varName, iter: iterExpr, line: blk.line}
					body, stopKW, _, err := parseBlockList(map[string]bool{"else": true, "endfor": true})
					if err != nil {
						return nil, "", nil, err
					}
					if stopKW == "" {
						return nil, "", nil, &jinjaSyntaxErr{line: blk.line, col: blk.col, msg: "for 语句未闭合，缺少 {% endfor %}"}
					}
					forNode.body = body
					if stopKW == "else" {
						eb, endKW, _, err := parseBlockList(map[string]bool{"endfor": true})
						if err != nil {
							return nil, "", nil, err
						}
						if endKW != "endfor" {
							return nil, "", nil, &jinjaSyntaxErr{line: blk.line, col: blk.col, msg: "for-else 语句未闭合，缺少 {% endfor %}"}
						}
						forNode.elseBody = eb
					}
					nodes = append(nodes, forNode)

				case "set":
					eqIdx := strings.IndexByte(rest, '=')
					if eqIdx <= 0 {
						return nil, "", nil, &jinjaSyntaxErr{line: blk.line, col: blk.col, msg: "set 语句缺少赋值 '='"}
					}
					varName := strings.TrimSpace(rest[:eqIdx])
					valStr := strings.TrimSpace(rest[eqIdx+1:])
					if !isValidIdent(varName) {
						return nil, "", nil, &jinjaSyntaxErr{line: blk.line, col: blk.col, msg: fmt.Sprintf("set 变量名无效：%s", varName)}
					}
					valExpr, err := parseJinjaExpression(valStr, blk.line, blk.col+6)
					if err != nil {
						return nil, "", nil, err
					}
					nodes = append(nodes, &jSetNode{varName: varName, value: valExpr, line: blk.line})

				case "endif", "elif", "else", "endfor":
					return nil, "", nil, &jinjaSyntaxErr{line: blk.line, col: blk.col, msg: fmt.Sprintf("多余的控制标签 {%% %s %%}", kw)}
				case "endmacro":
					continue
				default:
					res.diags = append(res.diags, makeDiagnostic(blk.line, blk.col, fmt.Sprintf("不支持的模板指令：%s", kw), "error", ""))
				}
			}
		}
		return nodes, "", nil, nil
	}

	nodes, _, _, perr := parseBlockList(nil)
	if perr != nil {
		res.diags = append(res.diags, makeDiagnostic(perr.line, perr.col, "Jinja2 语法错误："+perr.msg, "error", ""))
		res.hasErr = true
		return res
	}
	res.nodes = nodes

	// AST 安全审计
	auditNodes(nodes, &res.diags, false)
	if len(res.diags) > 0 {
		res.diags = dedupeDiagnostics(res.diags)
	}
	return res
}

func auditNodes(nodes []jNode, diags *[]TemplateDiagnostic, inLoop bool) {
	for _, n := range nodes {
		switch x := n.(type) {
		case *jPrintNode:
			auditExpr(x.expr, diags, inLoop)
		case *jIfNode:
			for _, br := range x.branches {
				auditExpr(br.cond, diags, inLoop)
				auditNodes(br.body, diags, inLoop)
			}
			auditNodes(x.elseBody, diags, inLoop)
		case *jForNode:
			if strings.HasPrefix(x.varName, "_") && x.varName != "_" {
				*diags = append(*diags, makeDiagnostic(x.line, 1, fmt.Sprintf("包含不允许的变量引用：%s", x.varName), "error", ""))
			}
			auditExpr(x.iter, diags, inLoop)
			auditNodes(x.body, diags, true)
			auditNodes(x.elseBody, diags, inLoop)
		case *jSetNode:
			if strings.HasPrefix(x.varName, "_") || forbiddenJinjaNames[x.varName] {
				*diags = append(*diags, makeDiagnostic(x.line, 1, fmt.Sprintf("包含不允许的变量引用：%s", x.varName), "error", ""))
			}
			auditExpr(x.value, diags, inLoop)
		}
	}
}

func auditExpr(expr jExpr, diags *[]TemplateDiagnostic, inLoop bool) {
	if expr == nil {
		return
	}
	switch e := expr.(type) {
	case *jNameExpr:
		if strings.HasPrefix(e.name, "_") || strings.Contains(e.name, "__") || forbiddenJinjaNames[e.name] {
			*diags = append(*diags, makeDiagnostic(e.line, 1, fmt.Sprintf("包含不允许的变量引用：%s", e.name), "error", ""))
		}
	case *jListExpr:
		for _, it := range e.items {
			auditExpr(it, diags, inLoop)
		}
	case *jDictExpr:
		for i := range e.keys {
			auditExpr(e.keys[i], diags, inLoop)
			auditExpr(e.vals[i], diags, inLoop)
		}
	case *jUnaryExpr:
		auditExpr(e.x, diags, inLoop)
	case *jBinaryExpr:
		auditExpr(e.left, diags, inLoop)
		auditExpr(e.right, diags, inLoop)
		if e.op == "**" {
			expVal, ok := evalStaticNumber(e.right)
			if !ok || math.Abs(expVal) > templateMaxPowExponent {
				*diags = append(*diags, makeDiagnostic(e.line, 1, "包含超过安全上限的乘法或幂运算表达式", "error", ""))
			}
		} else if e.op == "*" {
			lNum, lOK := evalStaticNumber(e.left)
			rNum, rOK := evalStaticNumber(e.right)
			if !(lOK && rOK) {
				factor := 0.0
				if lOK {
					factor = math.Abs(lNum)
				} else if rOK {
					factor = math.Abs(rNum)
				}
				if factor > templateMaxMulFactor || (inLoop && factor > 1) {
					*diags = append(*diags, makeDiagnostic(e.line, 1, "包含超过安全上限的乘法或幂运算表达式", "error", ""))
				}
				if seqLen, ok := staticSeqLen(e.left); ok && rOK && float64(max(1, seqLen))*math.Abs(rNum) > templateMaxSeqMulResult {
					*diags = append(*diags, makeDiagnostic(e.line, 1, "包含超过安全上限的乘法或幂运算表达式", "error", ""))
				}
				if seqLen, ok := staticSeqLen(e.right); ok && lOK && float64(max(1, seqLen))*math.Abs(lNum) > templateMaxSeqMulResult {
					*diags = append(*diags, makeDiagnostic(e.line, 1, "包含超过安全上限的乘法或幂运算表达式", "error", ""))
				}
			}
		}
	case *jTernaryExpr:
		auditExpr(e.cond, diags, inLoop)
		auditExpr(e.thenExpr, diags, inLoop)
		auditExpr(e.elseExpr, diags, inLoop)
	case *jTestExpr:
		auditExpr(e.x, diags, inLoop)
	case *jFilterExpr:
		auditExpr(e.x, diags, inLoop)
		if strings.HasPrefix(e.name, "_") || forbiddenJinjaFilters[e.name] {
			*diags = append(*diags, makeDiagnostic(e.line, 1, fmt.Sprintf("包含不允许的过滤器：%s", e.name), "error", ""))
		}
		for _, a := range e.args {
			auditExpr(a, diags, inLoop)
		}
	case *jAttrExpr:
		auditExpr(e.x, diags, inLoop)
		if strings.HasPrefix(e.attr, "_") || strings.Contains(e.attr, "__") {
			*diags = append(*diags, makeDiagnostic(e.line, 1, fmt.Sprintf("禁止访问内部或私有属性：%s", e.attr), "error", ""))
		}
	case *jIndexExpr:
		auditExpr(e.x, diags, inLoop)
		if e.isSlice {
			if e.start != nil && !isStaticIntExpr(e.start) {
				*diags = append(*diags, makeDiagnostic(e.line, 1, "禁止使用动态下标表达式访问属性", "error", ""))
			}
			if e.stop != nil && !isStaticIntExpr(e.stop) {
				*diags = append(*diags, makeDiagnostic(e.line, 1, "禁止使用动态下标表达式访问属性", "error", ""))
			}
		} else {
			if isStaticIntExpr(e.index) {
				// 放行静态整数下标
			} else if ce, ok := e.index.(*jConstExpr); ok {
				if s, isStr := ce.val.(string); isStr {
					if strings.HasPrefix(s, "_") || strings.Contains(s, "__") {
						*diags = append(*diags, makeDiagnostic(e.line, 1, fmt.Sprintf("禁止通过下标访问内部属性：%s", s), "error", ""))
					}
				} else {
					*diags = append(*diags, makeDiagnostic(e.line, 1, "禁止使用动态下标表达式访问属性", "error", ""))
				}
			} else {
				*diags = append(*diags, makeDiagnostic(e.line, 1, "禁止使用动态下标表达式访问属性", "error", ""))
			}
		}
	case *jCallExpr:
		switch cal := e.callee.(type) {
		case *jAttrExpr:
			auditExpr(cal.x, diags, inLoop)
			if strings.HasPrefix(cal.attr, "_") || !allowedJinjaMethods[cal.attr] {
				*diags = append(*diags, makeDiagnostic(e.line, 1, fmt.Sprintf("禁止调用方法：%s", cal.attr), "error", ""))
			}
		case *jNameExpr:
			if !allowedJinjaFunctions[cal.name] {
				if forbiddenJinjaNames[cal.name] || strings.HasPrefix(cal.name, "_") {
					*diags = append(*diags, makeDiagnostic(e.line, 1, fmt.Sprintf("包含不允许的变量引用：%s", cal.name), "error", ""))
				} else {
					*diags = append(*diags, makeDiagnostic(e.line, 1, fmt.Sprintf("禁止调用函数：%s", cal.name), "error", ""))
				}
			}
		default:
			*diags = append(*diags, makeDiagnostic(e.line, 1, "包含不允许的动态函数调用表达式", "error", ""))
		}
		for _, a := range e.args {
			auditExpr(a, diags, inLoop)
		}
	}
}

func isStaticIntExpr(expr jExpr) bool {
	if ce, ok := expr.(*jConstExpr); ok {
		_, isInt := ce.val.(int64)
		return isInt
	}
	if ue, ok := expr.(*jUnaryExpr); ok && (ue.op == "-" || ue.op == "+") {
		if ce, ok := ue.x.(*jConstExpr); ok {
			_, isInt := ce.val.(int64)
			return isInt
		}
	}
	return false
}

func evalStaticNumber(expr jExpr) (float64, bool) {
	switch e := expr.(type) {
	case *jConstExpr:
		return toFloat64(e.val)
	case *jUnaryExpr:
		v, ok := evalStaticNumber(e.x)
		if !ok {
			return 0, false
		}
		if e.op == "-" {
			return -v, true
		}
		if e.op == "+" {
			return v, true
		}
	case *jBinaryExpr:
		l, lok := evalStaticNumber(e.left)
		r, rok := evalStaticNumber(e.right)
		if !lok || !rok {
			return 0, false
		}
		switch e.op {
		case "+":
			return l + r, true
		case "-":
			return l - r, true
		case "*":
			return l * r, true
		case "**":
			if math.Abs(r) > templateMaxPowExponent {
				return templateMaxMulFactor + 1, true
			}
			return math.Pow(l, r), true
		}
	}
	return 0, false
}

func staticSeqLen(expr jExpr) (int, bool) {
	switch e := expr.(type) {
	case *jConstExpr:
		if s, ok := e.val.(string); ok {
			return len(s), true
		}
	case *jListExpr:
		return len(e.items), true
	}
	return 0, false
}

// ==================== 公开审计与渲染 API ====================

// AuditJinjaTemplate 对单个 Jinja2 模板字符串执行语法与安全审计，返回带精准行号的诊断列表。
func AuditJinjaTemplate(templateText string) []TemplateDiagnostic {
	parsed := parseAndAuditJinjaTemplate(templateText)
	return parsed.diags
}

// HasJinjaSyntaxError 返回模板是否存在词法/语法解析失败（用于决定是否继续执行静态 HTML 校验）。
func CheckJinjaTemplate(templateText string) ([]TemplateDiagnostic, bool) {
	parsed := parseAndAuditJinjaTemplate(templateText)
	return parsed.diags, parsed.hasErr
}

// RenderJinjaTemplate 在安全沙箱内解析、审计并渲染单个 Jinja2 模板字符串。
func RenderJinjaTemplate(templateText string, ctx map[string]any) (string, error) {
	parsed := parseAndAuditJinjaTemplate(templateText)
	if len(parsed.diags) > 0 {
		return "", errors.New(parsed.diags[0].Message)
	}
	safeVars := sanitizeContextMap(ctx, 0)
	ev := &jinjaEval{
		vars: safeVars,
	}
	if err := ev.execNodes(parsed.nodes); err != nil {
		return "", err
	}
	return ev.out.String(), nil
}

// ==================== 沙箱求值器 ====================

type jinjaEval struct {
	vars      map[string]any
	out       strings.Builder
	loopSteps int
}

func (ev *jinjaEval) execNodes(nodes []jNode) error {
	for _, n := range nodes {
		if ev.out.Len() > TemplateMaxOutputLength {
			return ErrTemplateOutputTooLarge
		}
		switch x := n.(type) {
		case *jTextNode:
			ev.out.WriteString(x.text)
		case *jPrintNode:
			val, err := ev.eval(x.expr)
			if err != nil {
				return err
			}
			ev.out.WriteString(jinjaValueToString(val))
		case *jIfNode:
			matched := false
			for _, br := range x.branches {
				v, err := ev.eval(br.cond)
				if err != nil {
					return err
				}
				if jinjaTruthy(v) {
					matched = true
					if err := ev.execNodes(br.body); err != nil {
						return err
					}
					break
				}
			}
			if !matched && len(x.elseBody) > 0 {
				if err := ev.execNodes(x.elseBody); err != nil {
					return err
				}
			}
		case *jForNode:
			seqVal, err := ev.eval(x.iter)
			if err != nil {
				return err
			}
			items := toSliceAny(seqVal)
			if len(items) == 0 {
				if len(x.elseBody) > 0 {
					if err := ev.execNodes(x.elseBody); err != nil {
						return err
					}
				}
				continue
			}
			prevVal, hadPrev := ev.vars[x.varName]
			prevLoop, hadLoop := ev.vars["loop"]
			for idx, item := range items {
				ev.loopSteps++
				if ev.loopSteps > templateMaxLoopSteps {
					return errors.New("模板循环次数超过安全上限")
				}
				ev.vars[x.varName] = item
				ev.vars["loop"] = map[string]any{
					"index":  idx + 1,
					"index0": idx,
					"first":  idx == 0,
					"last":   idx == len(items)-1,
					"length": len(items),
				}
				if err := ev.execNodes(x.body); err != nil {
					return err
				}
			}
			if hadPrev {
				ev.vars[x.varName] = prevVal
			} else {
				delete(ev.vars, x.varName)
			}
			if hadLoop {
				ev.vars["loop"] = prevLoop
			} else {
				delete(ev.vars, "loop")
			}
		case *jSetNode:
			v, err := ev.eval(x.value)
			if err != nil {
				return err
			}
			ev.vars[x.varName] = v
		}
	}
	return nil
}

func (ev *jinjaEval) eval(expr jExpr) (any, error) {
	if expr == nil {
		return nil, nil
	}
	switch e := expr.(type) {
	case *jConstExpr:
		return e.val, nil
	case *jNameExpr:
		v, ok := ev.vars[e.name]
		if !ok {
			return jinjaUndefined{}, nil
		}
		return v, nil
	case *jListExpr:
		out := make([]any, 0, len(e.items))
		for _, it := range e.items {
			v, err := ev.eval(it)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	case *jDictExpr:
		m := make(map[string]any, len(e.keys))
		for i := range e.keys {
			k, err := ev.eval(e.keys[i])
			if err != nil {
				return nil, err
			}
			v, err := ev.eval(e.vals[i])
			if err != nil {
				return nil, err
			}
			m[jinjaValueToString(k)] = v
		}
		return m, nil
	case *jUnaryExpr:
		v, err := ev.eval(e.x)
		if err != nil {
			return nil, err
		}
		switch e.op {
		case "not":
			return !jinjaTruthy(v), nil
		case "-":
			if f, ok := toFloat64(v); ok {
				if iv, isInt := v.(int64); isInt {
					return -iv, nil
				}
				return -f, nil
			}
			return 0, nil
		case "+":
			return v, nil
		}
	case *jTernaryExpr:
		c, err := ev.eval(e.cond)
		if err != nil {
			return nil, err
		}
		if jinjaTruthy(c) {
			return ev.eval(e.thenExpr)
		}
		return ev.eval(e.elseExpr)
	case *jBinaryExpr:
		if e.op == "or" {
			l, err := ev.eval(e.left)
			if err != nil {
				return nil, err
			}
			if jinjaTruthy(l) {
				return l, nil
			}
			return ev.eval(e.right)
		}
		if e.op == "and" {
			l, err := ev.eval(e.left)
			if err != nil {
				return nil, err
			}
			if !jinjaTruthy(l) {
				return l, nil
			}
			return ev.eval(e.right)
		}
		l, err := ev.eval(e.left)
		if err != nil {
			return nil, err
		}
		r, err := ev.eval(e.right)
		if err != nil {
			return nil, err
		}
		return evalBinaryOp(e.op, l, r)
	case *jTestExpr:
		v, err := ev.eval(e.x)
		if err != nil {
			return nil, err
		}
		res := evalJinjaTest(e.name, v)
		if e.negated {
			return !res, nil
		}
		return res, nil
	case *jFilterExpr:
		v, err := ev.eval(e.x)
		if err != nil {
			return nil, err
		}
		args := make([]any, 0, len(e.args))
		for _, a := range e.args {
			av, err := ev.eval(a)
			if err != nil {
				return nil, err
			}
			args = append(args, av)
		}
		return evalJinjaFilter(e.name, v, args)
	case *jAttrExpr:
		obj, err := ev.eval(e.x)
		if err != nil {
			return nil, err
		}
		if m, ok := obj.(map[string]any); ok {
			if val, exists := m[e.attr]; exists {
				return val, nil
			}
		}
		return jinjaUndefined{}, nil
	case *jIndexExpr:
		obj, err := ev.eval(e.x)
		if err != nil {
			return nil, err
		}
		if e.isSlice {
			var startV, stopV any
			if e.start != nil {
				startV, err = ev.eval(e.start)
				if err != nil {
					return nil, err
				}
			}
			if e.stop != nil {
				stopV, err = ev.eval(e.stop)
				if err != nil {
					return nil, err
				}
			}
			return evalSlice(obj, startV, stopV), nil
		}
		idxVal, err := ev.eval(e.index)
		if err != nil {
			return nil, err
		}
		return evalIndex(obj, idxVal), nil
	case *jCallExpr:
		args := make([]any, 0, len(e.args))
		for _, a := range e.args {
			av, err := ev.eval(a)
			if err != nil {
				return nil, err
			}
			args = append(args, av)
		}
		switch cal := e.callee.(type) {
		case *jAttrExpr:
			recv, err := ev.eval(cal.x)
			if err != nil {
				return nil, err
			}
			return evalJinjaMethod(recv, cal.attr, args)
		case *jNameExpr:
			return evalJinjaFunc(cal.name, args)
		default:
			return nil, errors.New("不支持的动态函数调用")
		}
	}
	return nil, nil
}

type jinjaUndefined struct{}

func isUndefined(v any) bool {
	_, ok := v.(jinjaUndefined)
	return ok
}

func jinjaTruthy(v any) bool {
	if v == nil || isUndefined(v) {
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
		rv := reflect.ValueOf(v)
		switch rv.Kind() {
		case reflect.Slice, reflect.Array, reflect.Map, reflect.String:
			return rv.Len() > 0
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			return rv.Int() != 0
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			return rv.Uint() != 0
		case reflect.Float32, reflect.Float64:
			return rv.Float() != 0
		case reflect.Bool:
			return rv.Bool()
		}
		return true
	}
}

func jinjaValueToString(v any) string {
	if v == nil || isUndefined(v) {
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
		return strconv.FormatFloat(x, 'f', -1, 64)
	case float32:
		return strconv.FormatFloat(float64(x), 'f', -1, 32)
	default:
		return fmt.Sprint(v)
	}
}

func toFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case int32:
		return float64(x), true
	case float64:
		return x, true
	case float32:
		return float64(x), true
	}
	return 0, false
}

func toInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		return int(x), true
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(x)); err == nil {
			return n, true
		}
	}
	return 0, false
}

func toSliceAny(v any) []any {
	if v == nil || isUndefined(v) {
		return nil
	}
	switch x := v.(type) {
	case []any:
		return x
	case []string:
		out := make([]any, len(x))
		for i, s := range x {
			out[i] = s
		}
		return out
	case map[string]any:
		out := make([]any, 0, len(x))
		for k := range x {
			out = append(out, k)
		}
		return out
	}
	return nil
}

func evalBinaryOp(op string, l, r any) (any, error) {
	switch op {
	case "~":
		return jinjaValueToString(l) + jinjaValueToString(r), nil
	case "+":
		if ls, lok := l.(string); lok {
			return ls + jinjaValueToString(r), nil
		}
		if lf, lok := toFloat64(l); lok {
			if rf, rok := toFloat64(r); rok {
				if li, a := l.(int64); a {
					if ri, b := r.(int64); b {
						return li + ri, nil
					}
				}
				return lf + rf, nil
			}
		}
		return jinjaValueToString(l) + jinjaValueToString(r), nil
	case "-":
		lf, lok := toFloat64(l)
		rf, rok := toFloat64(r)
		if lok && rok {
			return lf - rf, nil
		}
		return 0, nil
	case "*":
		if ls, lok := l.(string); lok {
			if n, ok := toInt(r); ok && n > 0 && n <= templateMaxMulFactor && len(ls)*n <= templateMaxSeqMulResult {
				return strings.Repeat(ls, n), nil
			}
			return "", nil
		}
		lf, lok := toFloat64(l)
		rf, rok := toFloat64(r)
		if lok && rok {
			return lf * rf, nil
		}
		return 0, nil
	case "/":
		lf, lok := toFloat64(l)
		rf, rok := toFloat64(r)
		if lok && rok && rf != 0 {
			return lf / rf, nil
		}
		return 0, nil
	case "//":
		lf, lok := toFloat64(l)
		rf, rok := toFloat64(r)
		if lok && rok && rf != 0 {
			return int64(math.Floor(lf / rf)), nil
		}
		return int64(0), nil
	case "%":
		lf, lok := toFloat64(l)
		rf, rok := toFloat64(r)
		if lok && rok && rf != 0 {
			return math.Mod(lf, rf), nil
		}
		return 0, nil
	case "**":
		lf, lok := toFloat64(l)
		rf, rok := toFloat64(r)
		if lok && rok && math.Abs(rf) <= templateMaxPowExponent {
			return math.Pow(lf, rf), nil
		}
		return 0, nil
	case "==":
		return jinjaEqual(l, r), nil
	case "!=":
		return !jinjaEqual(l, r), nil
	case "<", "<=", ">", ">=":
		cmp := jinjaCompare(l, r)
		switch op {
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
		found := jinjaContains(r, l)
		if op == "not in" {
			return !found, nil
		}
		return found, nil
	}
	return nil, nil
}

func jinjaEqual(l, r any) bool {
	if isUndefined(l) {
		l = nil
	}
	if isUndefined(r) {
		r = nil
	}
	if l == nil && r == nil {
		return true
	}
	if l == nil || r == nil {
		return false
	}
	if lf, lok := toFloat64(l); lok {
		if rf, rok := toFloat64(r); rok {
			return lf == rf
		}
	}
	return jinjaValueToString(l) == jinjaValueToString(r)
}

func jinjaCompare(l, r any) int {
	if lf, lok := toFloat64(l); lok {
		if rf, rok := toFloat64(r); rok {
			switch {
			case lf < rf:
				return -1
			case lf > rf:
				return 1
			default:
				return 0
			}
		}
	}
	return strings.Compare(jinjaValueToString(l), jinjaValueToString(r))
}

func jinjaContains(container, item any) bool {
	switch c := container.(type) {
	case string:
		return strings.Contains(c, jinjaValueToString(item))
	case []any:
		for _, el := range c {
			if jinjaEqual(el, item) {
				return true
			}
		}
	case []string:
		s := jinjaValueToString(item)
		for _, el := range c {
			if el == s {
				return true
			}
		}
	case map[string]any:
		_, ok := c[jinjaValueToString(item)]
		return ok
	}
	return false
}

func evalJinjaTest(name string, v any) bool {
	switch name {
	case "defined":
		return !isUndefined(v)
	case "undefined":
		return isUndefined(v)
	case "none":
		return v == nil
	case "string":
		_, ok := v.(string)
		return ok
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "integer":
		switch v.(type) {
		case int, int64, int32:
			return true
		}
		return false
	case "number":
		_, ok := toFloat64(v)
		return ok
	case "mapping":
		_, ok := v.(map[string]any)
		return ok
	case "sequence", "iterable":
		switch v.(type) {
		case string, []any, []string, map[string]any:
			return true
		}
		return false
	case "odd":
		if n, ok := toInt(v); ok {
			return n%2 != 0
		}
	case "even":
		if n, ok := toInt(v); ok {
			return n%2 == 0
		}
	}
	return false
}

func evalJinjaFilter(name string, v any, args []any) (any, error) {
	switch strings.ToLower(name) {
	case "e", "escape":
		return html.EscapeString(jinjaValueToString(v)), nil
	case "safe":
		return jinjaValueToString(v), nil
	case "default", "d":
		defVal := any("")
		if len(args) >= 1 {
			defVal = args[0]
		}
		boolMode := false
		if len(args) >= 2 {
			boolMode = jinjaTruthy(args[1])
		}
		if isUndefined(v) || v == nil || (boolMode && !jinjaTruthy(v)) || (len(args) == 1 && jinjaValueToString(v) == "") {
			return defVal, nil
		}
		return v, nil
	case "trim", "strip":
		return strings.TrimSpace(jinjaValueToString(v)), nil
	case "lower":
		return strings.ToLower(jinjaValueToString(v)), nil
	case "upper":
		return strings.ToUpper(jinjaValueToString(v)), nil
	case "capitalize":
		s := jinjaValueToString(v)
		if s == "" {
			return "", nil
		}
		r := []rune(s)
		r[0] = unicode.ToUpper(r[0])
		return string(r), nil
	case "title":
		words := strings.Fields(jinjaValueToString(v))
		for i, w := range words {
			r := []rune(strings.ToLower(w))
			if len(r) > 0 {
				r[0] = unicode.ToUpper(r[0])
			}
			words[i] = string(r)
		}
		return strings.Join(words, " "), nil
	case "string":
		return jinjaValueToString(v), nil
	case "int":
		if n, ok := toInt(v); ok {
			return int64(n), nil
		}
		return int64(0), nil
	case "float":
		if f, ok := toFloat64(v); ok {
			return f, nil
		}
		if f, err := strconv.ParseFloat(strings.TrimSpace(jinjaValueToString(v)), 64); err == nil {
			return f, nil
		}
		return 0.0, nil
	case "bool":
		return jinjaTruthy(v), nil
	case "length":
		switch x := v.(type) {
		case string:
			return int64(utf8.RuneCountInString(x)), nil
		case []any:
			return int64(len(x)), nil
		case []string:
			return int64(len(x)), nil
		case map[string]any:
			return int64(len(x)), nil
		}
		return int64(0), nil
	case "replace":
		s := jinjaValueToString(v)
		if len(args) >= 2 {
			return strings.ReplaceAll(s, jinjaValueToString(args[0]), jinjaValueToString(args[1])), nil
		}
		return s, nil
	case "join":
		sep := ""
		if len(args) >= 1 {
			sep = jinjaValueToString(args[0])
		}
		items := toSliceAny(v)
		parts := make([]string, 0, len(items))
		for _, it := range items {
			parts = append(parts, jinjaValueToString(it))
		}
		return strings.Join(parts, sep), nil
	case "truncate":
		s := jinjaValueToString(v)
		maxLen := 255
		if len(args) >= 1 {
			if n, ok := toInt(args[0]); ok && n > 0 {
				maxLen = n
			}
		}
		r := []rune(s)
		if len(r) <= maxLen {
			return s, nil
		}
		return string(r[:maxLen]) + "...", nil
	case "first":
		items := toSliceAny(v)
		if len(items) > 0 {
			return items[0], nil
		}
		return "", nil
	case "last":
		items := toSliceAny(v)
		if len(items) > 0 {
			return items[len(items)-1], nil
		}
		return "", nil
	case "abs":
		if f, ok := toFloat64(v); ok {
			return math.Abs(f), nil
		}
		return 0, nil
	case "round":
		if f, ok := toFloat64(v); ok {
			prec := 0
			if len(args) >= 1 {
				if p, ok := toInt(args[0]); ok && p >= 0 && p <= 6 {
					prec = p
				}
			}
			pow := math.Pow(10, float64(prec))
			return math.Round(f*pow) / pow, nil
		}
		return 0, nil
	default:
		return nil, fmt.Errorf("不支持的过滤器：%s", name)
	}
}

func evalJinjaMethod(recv any, method string, args []any) (any, error) {
	if isUndefined(recv) || recv == nil {
		if method == "startswith" || method == "endswith" {
			return false, nil
		}
		if method == "get" {
			if len(args) >= 2 {
				return args[1], nil
			}
			return nil, nil
		}
		return "", nil
	}
	if m, ok := recv.(map[string]any); ok {
		switch method {
		case "get":
			if len(args) >= 1 {
				if val, exists := m[jinjaValueToString(args[0])]; exists {
					return val, nil
				}
				if len(args) >= 2 {
					return args[1], nil
				}
			}
			return nil, nil
		case "keys":
			out := make([]any, 0, len(m))
			for k := range m {
				out = append(out, k)
			}
			return out, nil
		case "values":
			out := make([]any, 0, len(m))
			for _, v := range m {
				out = append(out, v)
			}
			return out, nil
		}
	}

	s := jinjaValueToString(recv)
	switch method {
	case "startswith":
		if len(args) == 0 {
			return false, nil
		}
		if list := toSliceAny(args[0]); list != nil {
			for _, prefix := range list {
				if strings.HasPrefix(s, jinjaValueToString(prefix)) {
					return true, nil
				}
			}
			return false, nil
		}
		return strings.HasPrefix(s, jinjaValueToString(args[0])), nil
	case "endswith":
		if len(args) == 0 {
			return false, nil
		}
		if list := toSliceAny(args[0]); list != nil {
			for _, suffix := range list {
				if strings.HasSuffix(s, jinjaValueToString(suffix)) {
					return true, nil
				}
			}
			return false, nil
		}
		return strings.HasSuffix(s, jinjaValueToString(args[0])), nil
	case "lower":
		return strings.ToLower(s), nil
	case "upper":
		return strings.ToUpper(s), nil
	case "strip":
		if len(args) >= 1 {
			return strings.Trim(s, jinjaValueToString(args[0])), nil
		}
		return strings.TrimSpace(s), nil
	case "lstrip":
		if len(args) >= 1 {
			return strings.TrimLeft(s, jinjaValueToString(args[0])), nil
		}
		return strings.TrimLeftFunc(s, unicode.IsSpace), nil
	case "rstrip":
		if len(args) >= 1 {
			return strings.TrimRight(s, jinjaValueToString(args[0])), nil
		}
		return strings.TrimRightFunc(s, unicode.IsSpace), nil
	case "replace":
		if len(args) >= 2 {
			return strings.ReplaceAll(s, jinjaValueToString(args[0]), jinjaValueToString(args[1])), nil
		}
		return s, nil
	case "split":
		if len(args) == 0 {
			fs := strings.Fields(s)
			out := make([]any, len(fs))
			for i, w := range fs {
				out[i] = w
			}
			return out, nil
		}
		parts := strings.Split(s, jinjaValueToString(args[0]))
		out := make([]any, len(parts))
		for i, w := range parts {
			out[i] = w
		}
		return out, nil
	case "join":
		if len(args) >= 1 {
			items := toSliceAny(args[0])
			parts := make([]string, 0, len(items))
			for _, it := range items {
				parts = append(parts, jinjaValueToString(it))
			}
			return strings.Join(parts, s), nil
		}
		return "", nil
	case "zfill":
		width := 0
		if len(args) >= 1 {
			width, _ = toInt(args[0])
		}
		if width > 0 && len(s) < width {
			return strings.Repeat("0", width-len(s)) + s, nil
		}
		return s, nil
	case "title":
		return evalJinjaFilter("title", s, nil)
	case "capitalize":
		return evalJinjaFilter("capitalize", s, nil)
	case "isdigit", "isnumeric":
		if s == "" {
			return false, nil
		}
		for _, r := range s {
			if !unicode.IsDigit(r) {
				return false, nil
			}
		}
		return true, nil
	case "isalpha":
		if s == "" {
			return false, nil
		}
		for _, r := range s {
			if !unicode.IsLetter(r) {
				return false, nil
			}
		}
		return true, nil
	case "isalnum":
		if s == "" {
			return false, nil
		}
		for _, r := range s {
			if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
				return false, nil
			}
		}
		return true, nil
	case "count":
		if len(args) >= 1 {
			return int64(strings.Count(s, jinjaValueToString(args[0]))), nil
		}
		return int64(0), nil
	default:
		return nil, fmt.Errorf("禁止调用方法：%s", method)
	}
}

func evalJinjaFunc(name string, args []any) (any, error) {
	switch name {
	case "str":
		if len(args) == 0 {
			return "", nil
		}
		return jinjaValueToString(args[0]), nil
	case "int":
		if len(args) == 0 {
			return int64(0), nil
		}
		if n, ok := toInt(args[0]); ok {
			return int64(n), nil
		}
		return int64(0), nil
	case "float":
		if len(args) == 0 {
			return 0.0, nil
		}
		if f, ok := toFloat64(args[0]); ok {
			return f, nil
		}
		return 0.0, nil
	case "bool":
		if len(args) == 0 {
			return false, nil
		}
		return jinjaTruthy(args[0]), nil
	case "len":
		if len(args) == 0 {
			return int64(0), nil
		}
		return evalJinjaFilter("length", args[0], nil)
	case "abs":
		if len(args) == 0 {
			return 0, nil
		}
		return evalJinjaFilter("abs", args[0], nil)
	case "round":
		if len(args) == 0 {
			return 0, nil
		}
		return evalJinjaFilter("round", args[0], args[1:])
	case "min", "max":
		if len(args) == 0 {
			return nil, nil
		}
		best := args[0]
		for _, a := range args[1:] {
			cmp := jinjaCompare(a, best)
			if (name == "min" && cmp < 0) || (name == "max" && cmp > 0) {
				best = a
			}
		}
		return best, nil
	default:
		return nil, fmt.Errorf("禁止调用函数：%s", name)
	}
}

func evalIndex(obj, idx any) any {
	switch c := obj.(type) {
	case map[string]any:
		if v, ok := c[jinjaValueToString(idx)]; ok {
			return v
		}
		return jinjaUndefined{}
	case []any:
		if n, ok := toInt(idx); ok {
			if n < 0 {
				n += len(c)
			}
			if n >= 0 && n < len(c) {
				return c[n]
			}
		}
		return jinjaUndefined{}
	case string:
		if n, ok := toInt(idx); ok {
			r := []rune(c)
			if n < 0 {
				n += len(r)
			}
			if n >= 0 && n < len(r) {
				return string(r[n])
			}
		}
		return ""
	}
	return jinjaUndefined{}
}

func evalSlice(obj, startVal, stopVal any) any {
	clamp := func(v, length int) int {
		if v < 0 {
			v += length
		}
		if v < 0 {
			return 0
		}
		if v > length {
			return length
		}
		return v
	}
	switch c := obj.(type) {
	case string:
		r := []rune(c)
		s, e := 0, len(r)
		if startVal != nil {
			if n, ok := toInt(startVal); ok {
				s = clamp(n, len(r))
			}
		}
		if stopVal != nil {
			if n, ok := toInt(stopVal); ok {
				e = clamp(n, len(r))
			}
		}
		if s >= e {
			return ""
		}
		return string(r[s:e])
	case []any:
		s, e := 0, len(c)
		if startVal != nil {
			if n, ok := toInt(startVal); ok {
				s = clamp(n, len(c))
			}
		}
		if stopVal != nil {
			if n, ok := toInt(stopVal); ok {
				e = clamp(n, len(c))
			}
		}
		if s >= e {
			return []any{}
		}
		return c[s:e]
	}
	return obj
}

func splitFirstWord(s string) (string, string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ""
	}
	for i, r := range s {
		if unicode.IsSpace(r) {
			return s[:i], strings.TrimSpace(s[i:])
		}
	}
	return s, ""
}

func parseForHeader(rest string) (string, string, bool) {
	// 解析 "x in expr"
	idx := strings.Index(rest, " in ")
	if idx <= 0 {
		return "", "", false
	}
	varName := strings.TrimSpace(rest[:idx])
	iterStr := strings.TrimSpace(rest[idx+4:])
	if !isValidIdent(varName) || iterStr == "" {
		return "", "", false
	}
	return varName, iterStr, true
}

func isValidIdent(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if i == 0 {
			if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || r == '_') {
				return false
			}
		} else {
			if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_') {
				return false
			}
		}
	}
	return true
}

func dedupeDiagnostics(in []TemplateDiagnostic) []TemplateDiagnostic {
	out := make([]TemplateDiagnostic, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, d := range in {
		key := fmt.Sprintf("%d|%s|%s", d.Line, d.Severity, d.Message)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, d)
	}
	return out
}
