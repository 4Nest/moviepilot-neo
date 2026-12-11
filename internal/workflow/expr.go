package workflow

import (
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// EvaluateCondition 使用纯 Go 受限 AST 求值器计算工作流边条件表达式，严禁执行任意代码。
// 空表达式返回 true。
func EvaluateCondition(expression string, ctx *ActionContext) (bool, error) {
	trimmed := strings.TrimSpace(expression)
	if trimmed == "" {
		return true, nil
	}
	tokens, err := lexExpr(trimmed)
	if err != nil {
		return false, fmt.Errorf("%s 语法错误: %w", expression, err)
	}
	p := &exprParser{tokens: tokens}
	astNode, err := p.parseOr()
	if err != nil {
		return false, fmt.Errorf("%s 语法错误: %w", expression, err)
	}
	if p.peek().kind != tokEOF {
		return false, fmt.Errorf("%s 语法错误: 未预期的词元 %q", expression, p.peek().lit)
	}
	if ctx == nil {
		ctx = NewActionContext()
	}
	val, err := astNode.eval(ctx)
	if err != nil {
		return false, err
	}
	return isTruthy(val), nil
}

// ResolveContextPath 按点分路径读取工作流上下文中的值（例如 "outputs.node1.torrents" 或 "last.torrents.count"）。
func ResolveContextPath(path string, ctx *ActionContext) (any, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" {
		return nil, nil
	}
	if ctx == nil {
		ctx = NewActionContext()
	}
	parts := strings.Split(trimmed, ".")
	var cur any
	var err error
	for i, part := range parts {
		if i == 0 {
			cur, err = resolveRootName(part, ctx)
			if err != nil {
				return nil, err
			}
			continue
		}
		if idx, convErr := strconv.Atoi(part); convErr == nil {
			cur, err = readValue(cur, idx)
		} else {
			cur, err = readValue(cur, part)
		}
		if err != nil {
			return nil, err
		}
	}
	return cur, nil
}

// ==================== 词法分析器 ====================

type tokenKind int

const (
	tokEOF tokenKind = iota
	tokIdent
	tokInt
	tokFloat
	tokString
	tokAnd // && 或 and
	tokOr  // || 或 or
	tokNot // ! 或 not
	tokIn  // in
	tokIs  // is
	tokEq  // ==
	tokNe  // !=
	tokLt  // <
	tokLe  // <=
	tokGt  // >
	tokGe  // >=
	tokPlus
	tokMinus
	tokDot
	tokComma
	tokColon
	tokLParen
	tokRParen
	tokLBracket
	tokRBracket
	tokLBrace
	tokRBrace
)

type exprToken struct {
	kind tokenKind
	lit  string
	pos  int
}

func lexExpr(src string) ([]exprToken, error) {
	var out []exprToken
	i := 0
	n := len(src)
	for i < n {
		ch := src[i]
		// 跳过空白
		if ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n' {
			i++
			continue
		}
		// 字符串字面量（严格保护内部的 && / || 与关键字）
		if ch == '"' || ch == '\'' {
			start := i
			triple := i+2 < n && src[i+1] == ch && src[i+2] == ch
			quoteLen := 1
			if triple {
				quoteLen = 3
			}
			i += quoteLen
			var sb strings.Builder
			closed := false
			for i < n {
				if triple {
					if i+2 < n && src[i] == ch && src[i+1] == ch && src[i+2] == ch {
						i += 3
						closed = true
						break
					}
				} else if src[i] == ch {
					i++
					closed = true
					break
				}
				if src[i] == '\\' && i+1 < n {
					i++
					switch src[i] {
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
						sb.WriteByte(src[i])
					}
					i++
					continue
				}
				sb.WriteByte(src[i])
				i++
			}
			if !closed {
				return nil, fmt.Errorf("位置 %d 存在未闭合的字符串字面量", start)
			}
			out = append(out, exprToken{kind: tokString, lit: sb.String(), pos: start})
			continue
		}
		// 双字符运算符
		if i+1 < n {
			two := src[i : i+2]
			switch two {
			case "&&":
				out = append(out, exprToken{kind: tokAnd, lit: two, pos: i})
				i += 2
				continue
			case "||":
				out = append(out, exprToken{kind: tokOr, lit: two, pos: i})
				i += 2
				continue
			case "==":
				out = append(out, exprToken{kind: tokEq, lit: two, pos: i})
				i += 2
				continue
			case "!=":
				out = append(out, exprToken{kind: tokNe, lit: two, pos: i})
				i += 2
				continue
			case "<=":
				out = append(out, exprToken{kind: tokLe, lit: two, pos: i})
				i += 2
				continue
			case ">=":
				out = append(out, exprToken{kind: tokGe, lit: two, pos: i})
				i += 2
				continue
			}
		}
		// 单字符运算符与分隔符
		switch ch {
		case '!':
			out = append(out, exprToken{kind: tokNot, lit: "!", pos: i})
			i++
			continue
		case '<':
			out = append(out, exprToken{kind: tokLt, lit: "<", pos: i})
			i++
			continue
		case '>':
			out = append(out, exprToken{kind: tokGt, lit: ">", pos: i})
			i++
			continue
		case '+':
			out = append(out, exprToken{kind: tokPlus, lit: "+", pos: i})
			i++
			continue
		case '-':
			out = append(out, exprToken{kind: tokMinus, lit: "-", pos: i})
			i++
			continue
		case '.':
			out = append(out, exprToken{kind: tokDot, lit: ".", pos: i})
			i++
			continue
		case ',':
			out = append(out, exprToken{kind: tokComma, lit: ",", pos: i})
			i++
			continue
		case ':':
			out = append(out, exprToken{kind: tokColon, lit: ":", pos: i})
			i++
			continue
		case '(':
			out = append(out, exprToken{kind: tokLParen, lit: "(", pos: i})
			i++
			continue
		case ')':
			out = append(out, exprToken{kind: tokRParen, lit: ")", pos: i})
			i++
			continue
		case '[':
			out = append(out, exprToken{kind: tokLBracket, lit: "[", pos: i})
			i++
			continue
		case ']':
			out = append(out, exprToken{kind: tokRBracket, lit: "]", pos: i})
			i++
			continue
		case '{':
			out = append(out, exprToken{kind: tokLBrace, lit: "{", pos: i})
			i++
			continue
		case '}':
			out = append(out, exprToken{kind: tokRBrace, lit: "}", pos: i})
			i++
			continue
		}
		// 数字字面量
		if ch >= '0' && ch <= '9' {
			start := i
			hasDot := false
			for i < n {
				if src[i] >= '0' && src[i] <= '9' {
					i++
					continue
				}
				if src[i] == '.' && !hasDot && i+1 < n && src[i+1] >= '0' && src[i+1] <= '9' {
					hasDot = true
					i++
					continue
				}
				break
			}
			kind := tokInt
			if hasDot {
				kind = tokFloat
			}
			out = append(out, exprToken{kind: kind, lit: src[start:i], pos: start})
			continue
		}
		// 标识符与关键字（支持 UTF-8 字母与下划线，以及允许节点 ID 含连字符需由下标访问，标识符自身遵循标准命名）
		r, size := utf8.DecodeRuneInString(src[i:])
		if unicode.IsLetter(r) || r == '_' {
			start := i
			i += size
			for i < n {
				r2, sz := utf8.DecodeRuneInString(src[i:])
				if unicode.IsLetter(r2) || unicode.IsDigit(r2) || r2 == '_' {
					i += sz
				} else {
					break
				}
			}
			lit := src[start:i]
			switch lit {
			case "and":
				out = append(out, exprToken{kind: tokAnd, lit: lit, pos: start})
			case "or":
				out = append(out, exprToken{kind: tokOr, lit: lit, pos: start})
			case "not":
				out = append(out, exprToken{kind: tokNot, lit: lit, pos: start})
			case "in":
				out = append(out, exprToken{kind: tokIn, lit: lit, pos: start})
			case "is":
				out = append(out, exprToken{kind: tokIs, lit: lit, pos: start})
			default:
				out = append(out, exprToken{kind: tokIdent, lit: lit, pos: start})
			}
			continue
		}
		return nil, fmt.Errorf("位置 %d 出现不支持的字符 %q", i, r)
	}
	out = append(out, exprToken{kind: tokEOF, pos: n})
	return out, nil
}

// ==================== 受限 AST 节点 ====================

type exprNode interface {
	eval(ctx *ActionContext) (any, error)
}

type literalNode struct{ val any }

func (n *literalNode) eval(_ *ActionContext) (any, error) { return n.val, nil }

type identNode struct{ name string }

func (n *identNode) eval(ctx *ActionContext) (any, error) {
	return resolveRootName(n.name, ctx)
}

type attrNode struct {
	target exprNode
	attr   string
}

func (n *attrNode) eval(ctx *ActionContext) (any, error) {
	if strings.HasPrefix(n.attr, "_") {
		return nil, fmt.Errorf("禁止访问私有属性：%s", n.attr)
	}
	base, err := n.target.eval(ctx)
	if err != nil {
		return nil, err
	}
	return readValue(base, n.attr)
}

type subscriptNode struct {
	target exprNode
	index  exprNode
}

func (n *subscriptNode) eval(ctx *ActionContext) (any, error) {
	base, err := n.target.eval(ctx)
	if err != nil {
		return nil, err
	}
	key, err := n.index.eval(ctx)
	if err != nil {
		return nil, err
	}
	return readValue(base, key)
}

type listNode struct{ elts []exprNode }

func (n *listNode) eval(ctx *ActionContext) (any, error) {
	out := make([]any, len(n.elts))
	for i, e := range n.elts {
		v, err := e.eval(ctx)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

type dictNode struct {
	keys []exprNode
	vals []exprNode
}

func (n *dictNode) eval(ctx *ActionContext) (any, error) {
	out := make(map[string]any, len(n.keys))
	for i := range n.keys {
		kv, err := n.keys[i].eval(ctx)
		if err != nil {
			return nil, err
		}
		vv, err := n.vals[i].eval(ctx)
		if err != nil {
			return nil, err
		}
		out[fmt.Sprint(kv)] = vv
	}
	return out, nil
}

type unaryNode struct {
	op      tokenKind
	operand exprNode
}

func (n *unaryNode) eval(ctx *ActionContext) (any, error) {
	v, err := n.operand.eval(ctx)
	if err != nil {
		return nil, err
	}
	switch n.op {
	case tokNot:
		return !isTruthy(v), nil
	case tokMinus:
		num, ok := toFloat64(v)
		if !ok {
			return nil, fmt.Errorf("一元负号不支持类型 %T", v)
		}
		return -num, nil
	case tokPlus:
		num, ok := toFloat64(v)
		if !ok {
			return nil, fmt.Errorf("一元正号不支持类型 %T", v)
		}
		return num, nil
	default:
		return nil, fmt.Errorf("不支持的一元运算符")
	}
}

type boolOpNode struct {
	op    tokenKind // tokAnd | tokOr
	left  exprNode
	right exprNode
}

func (n *boolOpNode) eval(ctx *ActionContext) (any, error) {
	lv, err := n.left.eval(ctx)
	if err != nil {
		return nil, err
	}
	if n.op == tokAnd {
		if !isTruthy(lv) {
			return false, nil
		}
		rv, err := n.right.eval(ctx)
		if err != nil {
			return nil, err
		}
		return isTruthy(rv), nil
	}
	if isTruthy(lv) {
		return true, nil
	}
	rv, err := n.right.eval(ctx)
	if err != nil {
		return nil, err
	}
	return isTruthy(rv), nil
}

type cmpOp int

const (
	cmpEq cmpOp = iota
	cmpNe
	cmpLt
	cmpLe
	cmpGt
	cmpGe
	cmpIn
	cmpNotIn
	cmpIs
	cmpIsNot
)

type compareNode struct {
	left        exprNode
	ops         []cmpOp
	comparators []exprNode
}

func (n *compareNode) eval(ctx *ActionContext) (any, error) {
	lv, err := n.left.eval(ctx)
	if err != nil {
		return nil, err
	}
	for i, op := range n.ops {
		rv, err := n.comparators[i].eval(ctx)
		if err != nil {
			return nil, err
		}
		ok, err := compareValues(lv, op, rv)
		if err != nil {
			return nil, err
		}
		if !ok {
			return false, nil
		}
		lv = rv
	}
	return true, nil
}

// ==================== 递归下降解析器 ====================

type exprParser struct {
	tokens []exprToken
	pos    int
}

func (p *exprParser) peek() exprToken {
	if p.pos >= len(p.tokens) {
		return exprToken{kind: tokEOF}
	}
	return p.tokens[p.pos]
}

func (p *exprParser) peekNext() exprToken {
	if p.pos+1 >= len(p.tokens) {
		return exprToken{kind: tokEOF}
	}
	return p.tokens[p.pos+1]
}

func (p *exprParser) next() exprToken {
	tok := p.peek()
	if p.pos < len(p.tokens) {
		p.pos++
	}
	return tok
}

func (p *exprParser) parseOr() (exprNode, error) {
	left, err := p.parseAnd()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == tokOr {
		p.next()
		right, err := p.parseAnd()
		if err != nil {
			return nil, err
		}
		left = &boolOpNode{op: tokOr, left: left, right: right}
	}
	return left, nil
}

func (p *exprParser) parseAnd() (exprNode, error) {
	left, err := p.parseNot()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == tokAnd {
		p.next()
		right, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		left = &boolOpNode{op: tokAnd, left: left, right: right}
	}
	return left, nil
}

func (p *exprParser) parseNot() (exprNode, error) {
	if p.peek().kind == tokNot {
		p.next()
		operand, err := p.parseNot()
		if err != nil {
			return nil, err
		}
		return &unaryNode{op: tokNot, operand: operand}, nil
	}
	return p.parseCompare()
}

func (p *exprParser) parseCompare() (exprNode, error) {
	left, err := p.parseUnary()
	if err != nil {
		return nil, err
	}
	var ops []cmpOp
	var comps []exprNode
	for {
		op, ok := p.matchCompareOp()
		if !ok {
			break
		}
		right, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		ops = append(ops, op)
		comps = append(comps, right)
	}
	if len(ops) == 0 {
		return left, nil
	}
	return &compareNode{left: left, ops: ops, comparators: comps}, nil
}

func (p *exprParser) matchCompareOp() (cmpOp, bool) {
	tok := p.peek()
	switch tok.kind {
	case tokEq:
		p.next()
		return cmpEq, true
	case tokNe:
		p.next()
		return cmpNe, true
	case tokLt:
		p.next()
		return cmpLt, true
	case tokLe:
		p.next()
		return cmpLe, true
	case tokGt:
		p.next()
		return cmpGt, true
	case tokGe:
		p.next()
		return cmpGe, true
	case tokIn:
		p.next()
		return cmpIn, true
	case tokNot:
		if p.peekNext().kind == tokIn {
			p.next()
			p.next()
			return cmpNotIn, true
		}
		return 0, false
	case tokIs:
		p.next()
		if p.peek().kind == tokNot {
			p.next()
			return cmpIsNot, true
		}
		return cmpIs, true
	default:
		return 0, false
	}
}

func (p *exprParser) parseUnary() (exprNode, error) {
	tok := p.peek()
	if tok.kind == tokMinus || tok.kind == tokPlus {
		p.next()
		opnd, err := p.parseUnary()
		if err != nil {
			return nil, err
		}
		return &unaryNode{op: tok.kind, operand: opnd}, nil
	}
	return p.parsePostfix()
}

func (p *exprParser) parsePostfix() (exprNode, error) {
	node, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}
	for {
		switch p.peek().kind {
		case tokDot:
			p.next()
			attrTok := p.peek()
			if attrTok.kind != tokIdent && attrTok.kind != tokIn && attrTok.kind != tokIs &&
				attrTok.kind != tokAnd && attrTok.kind != tokOr && attrTok.kind != tokNot {
				return nil, fmt.Errorf("点号后缺少属性名，发现 %q", attrTok.lit)
			}
			p.next()
			node = &attrNode{target: node, attr: attrTok.lit}
		case tokLBracket:
			p.next()
			if p.peek().kind == tokColon {
				return nil, fmt.Errorf("条件表达式不支持切片访问")
			}
			idxExpr, err := p.parseOr()
			if err != nil {
				return nil, err
			}
			if p.peek().kind == tokColon {
				return nil, fmt.Errorf("条件表达式不支持切片访问")
			}
			if p.peek().kind != tokRBracket {
				return nil, fmt.Errorf("缺少右中括号 ']'")
			}
			p.next()
			node = &subscriptNode{target: node, index: idxExpr}
		case tokLParen:
			// 严禁函数调用，杜绝任意代码执行
			return nil, fmt.Errorf("受限条件表达式禁止函数调用")
		default:
			return node, nil
		}
	}
}

func (p *exprParser) parsePrimary() (exprNode, error) {
	tok := p.peek()
	switch tok.kind {
	case tokInt:
		p.next()
		v, err := strconv.ParseInt(tok.lit, 10, 64)
		if err != nil {
			return nil, err
		}
		return &literalNode{val: v}, nil
	case tokFloat:
		p.next()
		v, err := strconv.ParseFloat(tok.lit, 64)
		if err != nil {
			return nil, err
		}
		return &literalNode{val: v}, nil
	case tokString:
		p.next()
		return &literalNode{val: tok.lit}, nil
	case tokIdent:
		p.next()
		switch tok.lit {
		case "true", "True":
			return &literalNode{val: true}, nil
		case "false", "False":
			return &literalNode{val: false}, nil
		case "none", "None", "null":
			return &literalNode{val: nil}, nil
		default:
			return &identNode{name: tok.lit}, nil
		}
	case tokLParen:
		p.next()
		if p.peek().kind == tokRParen {
			p.next()
			return &listNode{}, nil
		}
		first, err := p.parseOr()
		if err != nil {
			return nil, err
		}
		if p.peek().kind == tokComma {
			elts := []exprNode{first}
			for p.peek().kind == tokComma {
				p.next()
				if p.peek().kind == tokRParen {
					break
				}
				e, err := p.parseOr()
				if err != nil {
					return nil, err
				}
				elts = append(elts, e)
			}
			if p.peek().kind != tokRParen {
				return nil, fmt.Errorf("缺少右括号 ')'")
			}
			p.next()
			return &listNode{elts: elts}, nil
		}
		if p.peek().kind != tokRParen {
			return nil, fmt.Errorf("缺少右括号 ')'")
		}
		p.next()
		return first, nil
	case tokLBracket:
		p.next()
		var elts []exprNode
		for p.peek().kind != tokRBracket && p.peek().kind != tokEOF {
			e, err := p.parseOr()
			if err != nil {
				return nil, err
			}
			elts = append(elts, e)
			if p.peek().kind == tokComma {
				p.next()
			} else {
				break
			}
		}
		if p.peek().kind != tokRBracket {
			return nil, fmt.Errorf("缺少右中括号 ']'")
		}
		p.next()
		return &listNode{elts: elts}, nil
	case tokLBrace:
		p.next()
		var keys, vals []exprNode
		for p.peek().kind != tokRBrace && p.peek().kind != tokEOF {
			k, err := p.parseOr()
			if err != nil {
				return nil, err
			}
			if p.peek().kind != tokColon {
				return nil, fmt.Errorf("字典字面量缺少冒号 ':'")
			}
			p.next()
			v, err := p.parseOr()
			if err != nil {
				return nil, err
			}
			keys = append(keys, k)
			vals = append(vals, v)
			if p.peek().kind == tokComma {
				p.next()
			} else {
				break
			}
		}
		if p.peek().kind != tokRBrace {
			return nil, fmt.Errorf("缺少右大括号 '}'")
		}
		p.next()
		return &dictNode{keys: keys, vals: vals}, nil
	default:
		return nil, fmt.Errorf("未预期的词元 %q", tok.lit)
	}
}

// ==================== 运行期上下文读取与比较 ====================

func resolveRootName(name string, ctx *ActionContext) (any, error) {
	switch name {
	case "true", "True":
		return true, nil
	case "false", "False":
		return false, nil
	case "none", "None", "null":
		return nil, nil
	case "context":
		return ctx, nil
	case "workflow_context":
		if ctx.WorkflowContext == nil {
			return map[string]any{}, nil
		}
		return ctx.WorkflowContext, nil
	case "runtime_state":
		if ctx.RuntimeState == nil {
			return map[string]any{}, nil
		}
		return ctx.RuntimeState, nil
	case "artifacts":
		if ctx.Artifacts == nil {
			return map[string]any{}, nil
		}
		return ctx.Artifacts, nil
	case "outputs", "node_outputs":
		if ctx.NodeOutputs == nil {
			return map[string]map[string]any{}, nil
		}
		return ctx.NodeOutputs, nil
	case "last":
		if ctx.RuntimeState != nil {
			if last, ok := ctx.RuntimeState["last_outputs"]; ok && last != nil {
				return last, nil
			}
		}
		return map[string]any{}, nil
	case "content":
		return ctx.Content, nil
	case "torrents":
		return ctx.Torrents, nil
	case "medias":
		return ctx.Medias, nil
	case "fileitems":
		return ctx.FileItems, nil
	case "downloads":
		return ctx.Downloads, nil
	case "sites":
		return ctx.Sites, nil
	case "subscribes":
		return ctx.Subscribes, nil
	case "execute_history":
		return ctx.ExecuteHistory, nil
	case "progress":
		return ctx.Progress, nil
	}
	if ctx.NodeOutputs != nil {
		if nodeOut, ok := ctx.NodeOutputs[name]; ok {
			return nodeOut, nil
		}
	}
	return nil, fmt.Errorf("未知上下文变量 %s", name)
}

func readValue(base any, key any) (any, error) {
	if base == nil {
		return nil, nil
	}
	if ks, ok := key.(string); ok && strings.HasPrefix(ks, "_") {
		return nil, fmt.Errorf("禁止访问私有属性：%s", ks)
	}

	// 快速处理常见 map 类型
	switch m := base.(type) {
	case map[string]any:
		ks := fmt.Sprint(key)
		if v, ok := m[ks]; ok {
			return v, nil
		}
		if ks == "count" || ks == "length" {
			return int64(len(m)), nil
		}
		return nil, nil
	case map[string]map[string]any:
		ks := fmt.Sprint(key)
		if v, ok := m[ks]; ok {
			return v, nil
		}
		if ks == "count" || ks == "length" {
			return int64(len(m)), nil
		}
		return nil, nil
	case map[string]string:
		ks := fmt.Sprint(key)
		if v, ok := m[ks]; ok {
			return v, nil
		}
		if ks == "count" || ks == "length" {
			return int64(len(m)), nil
		}
		return nil, nil
	case map[string]int:
		ks := fmt.Sprint(key)
		if v, ok := m[ks]; ok {
			return v, nil
		}
		if ks == "count" || ks == "length" {
			return int64(len(m)), nil
		}
		return nil, nil
	case string:
		if ks, ok := key.(string); ok && (ks == "count" || ks == "length") {
			return int64(utf8.RuneCountInString(m)), nil
		}
		if idx, ok := toInt(key); ok {
			runes := []rune(m)
			if idx >= 0 && idx < len(runes) {
				return string(runes[idx]), nil
			}
		}
		return nil, nil
	}

	rv := reflect.ValueOf(base)
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return nil, nil
		}
		rv = rv.Elem()
	}

	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		if ks, ok := key.(string); ok && (ks == "count" || ks == "length") {
			return int64(rv.Len()), nil
		}
		if idx, ok := toInt(key); ok {
			if idx >= 0 && idx < rv.Len() {
				return rv.Index(idx).Interface(), nil
			}
		}
		return nil, nil
	case reflect.Map:
		ks := fmt.Sprint(key)
		if rv.Type().Key().Kind() == reflect.String {
			mv := rv.MapIndex(reflect.ValueOf(ks))
			if mv.IsValid() {
				return mv.Interface(), nil
			}
		}
		if ks == "count" || ks == "length" {
			return int64(rv.Len()), nil
		}
		return nil, nil
	case reflect.Struct:
		ks, ok := key.(string)
		if !ok {
			return nil, nil
		}
		rt := rv.Type()
		for i := 0; i < rt.NumField(); i++ {
			sf := rt.Field(i)
			if !sf.IsExported() {
				continue
			}
			jsonTag := sf.Tag.Get("json")
			jsonName := strings.Split(jsonTag, ",")[0]
			if (jsonName != "" && jsonName != "-" && jsonName == ks) || strings.EqualFold(sf.Name, ks) {
				return rv.Field(i).Interface(), nil
			}
		}
		return nil, nil
	default:
		return nil, nil
	}
}

func isTruthy(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		return len(x) > 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case int32:
		return x != 0
	case uint:
		return x != 0
	case uint64:
		return x != 0
	case float64:
		return x != 0 && !math.IsNaN(x)
	case float32:
		return x != 0
	}
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return false
		}
		rv = rv.Elem()
	}
	switch rv.Kind() {
	case reflect.Slice, reflect.Array, reflect.Map, reflect.String:
		return rv.Len() > 0
	default:
		return true
	}
}

func toFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int8:
		return float64(x), true
	case int16:
		return float64(x), true
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint:
		return float64(x), true
	case uint8:
		return float64(x), true
	case uint16:
		return float64(x), true
	case uint32:
		return float64(x), true
	case uint64:
		return float64(x), true
	case float32:
		return float64(x), true
	case float64:
		return x, true
	default:
		return 0, false
	}
}

func toInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case int32:
		return int(x), true
	case float64:
		if x == math.Trunc(x) {
			return int(x), true
		}
		return 0, false
	default:
		return 0, false
	}
}

func valuesEqual(left, right any) bool {
	if left == nil && right == nil {
		return true
	}
	if left == nil || right == nil {
		return false
	}
	// bool 不与数字隐式相等
	lb, lIsBool := left.(bool)
	rb, rIsBool := right.(bool)
	if lIsBool || rIsBool {
		return lIsBool && rIsBool && lb == rb
	}
	if lf, lok := toFloat64(left); lok {
		if rf, rok := toFloat64(right); rok {
			return lf == rf
		}
		return false
	}
	if ls, lok := left.(string); lok {
		if rs, rok := right.(string); rok {
			return ls == rs
		}
		// 兼容基于 string 的自定义类型（如 domain.MediaType）
		rv := reflect.ValueOf(right)
		if rv.Kind() == reflect.String {
			return ls == rv.String()
		}
		return false
	}
	if rs, rok := right.(string); rok {
		lv := reflect.ValueOf(left)
		if lv.Kind() == reflect.String {
			return lv.String() == rs
		}
	}
	return reflect.DeepEqual(left, right)
}

func compareValues(left any, op cmpOp, right any) (bool, error) {
	switch op {
	case cmpEq:
		return valuesEqual(left, right), nil
	case cmpNe:
		return !valuesEqual(left, right), nil
	case cmpIs:
		if left == nil || right == nil {
			return left == nil && right == nil, nil
		}
		return valuesEqual(left, right), nil
	case cmpIsNot:
		if left == nil || right == nil {
			return !(left == nil && right == nil), nil
		}
		return !valuesEqual(left, right), nil
	case cmpLt, cmpLe, cmpGt, cmpGe:
		return compareOrder(left, op, right), nil
	case cmpIn:
		return valueIn(left, right), nil
	case cmpNotIn:
		return !valueIn(left, right), nil
	default:
		return false, fmt.Errorf("不支持的比较操作符")
	}
}

func compareOrder(left any, op cmpOp, right any) bool {
	if lf, lok := toFloat64(left); lok {
		if rf, rok := toFloat64(right); rok {
			switch op {
			case cmpLt:
				return lf < rf
			case cmpLe:
				return lf <= rf
			case cmpGt:
				return lf > rf
			case cmpGe:
				return lf >= rf
			}
		}
		return false
	}
	if ls, lok := asString(left); lok {
		if rs, rok := asString(right); rok {
			switch op {
			case cmpLt:
				return ls < rs
			case cmpLe:
				return ls <= rs
			case cmpGt:
				return ls > rs
			case cmpGe:
				return ls >= rs
			}
		}
	}
	return false
}

func asString(v any) (string, bool) {
	if v == nil {
		return "", false
	}
	if s, ok := v.(string); ok {
		return s, true
	}
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.String {
		return rv.String(), true
	}
	return "", false
}

func valueIn(item any, container any) bool {
	if container == nil {
		return false
	}
	if cs, ok := asString(container); ok {
		is, iok := asString(item)
		return iok && strings.Contains(cs, is)
	}
	rv := reflect.ValueOf(container)
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return false
		}
		rv = rv.Elem()
	}
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		for i := 0; i < rv.Len(); i++ {
			if valuesEqual(item, rv.Index(i).Interface()) {
				return true
			}
		}
		return false
	case reflect.Map:
		iter := rv.MapRange()
		for iter.Next() {
			if valuesEqual(item, iter.Key().Interface()) {
				return true
			}
		}
		return false
	default:
		return false
	}
}
