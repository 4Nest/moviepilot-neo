// Package filter 实现 MoviePilot-Neo-Go 单一现代「L1 硬门槛 + L2 品质分档 + L3 特征权重打分」
// 三层过滤洗版引擎、两阶段零回溯 DV Profile 判别器、静态 ReDoS 守卫与存量规则组无损迁移器。
// 遵循 L2 架构铁律：仅依赖 L0 domain 与标准库/regexp2，严禁跨导入其他 L2 包。
package filter

import (
	"fmt"
	"regexp"
	"regexp/syntax"
	"sync"
	"time"
	"unicode"

	"github.com/dlclark/regexp2"
)

const (
	MaxRegexPatternLength = 2000
	MaxExplicitRepeat     = 100
	MaxUnboundedWildcards = 4
	RegexEvalTimeout      = 50 * time.Millisecond
	maxRegexCacheSize     = 8192
)

// SafeRegex 表示经静态 ReDoS 守卫校验后的统一安全正则匹配接口。
// 不含 PCRE 回溯特性的常规正则优先使用 Go 原生线性时间 RE2；含前瞻/后顾/反向引用时回退带超时保护的 regexp2。
type SafeRegex interface {
	MatchString(content string) (bool, error)
}

type re2SafeRegex struct {
	re         *regexp.Regexp
	fastLits   *asciiFoldSet // 若非空，表示任意正则命中必然包含集合中至少一个 ASCII 词元
	fastExact  bool          // true 表示 fastLits 与正则语义 100% 等价（可跳过 RE2 状态机，除 K/ſ 特殊 Unicode 折叠回退）
	hasFoldKS  bool          // fastLits 中是否含 'k' 或 's'（可能与 K U+212A / ſ U+017F 折叠）
}

// MatchString 执行零回溯线性时间 RE2 正则匹配，并对纯字面量分支与固定词干自动启用单遍零分配快筛。
func (r *re2SafeRegex) MatchString(content string) (bool, error) {
	if r.fastLits != nil {
		if r.fastLits.matchFold(content) {
			if r.fastExact {
				return true, nil
			}
			return r.re.MatchString(content), nil
		}
		// 仅当关键词含 k/s 且原文含极罕见的 Unicode 折叠符 K/ſ 时，才交由原生 RE2 兜底判定
		if !r.hasFoldKS || !containsUnicodeKSFold(content) {
			return false, nil
		}
	}
	return r.re.MatchString(content), nil
}

type pcreSafeRegex struct {
	re *regexp2.Regexp
}

// MatchString 执行带超时保护的 PCRE 兼容正则匹配。
func (r *pcreSafeRegex) MatchString(content string) (bool, error) {
	return r.re.MatchString(content)
}

type regexCacheEntry struct {
	matcher SafeRegex
	err     error
}

var (
	reQuickNestedQuantifier = regexp.MustCompile(`\([^()]*(?:[+*]|\{\d*,\d*\})[^()]*\)\s*(?:[+*]|\{\d*,\d*\})`)
	reQuickWildcardRun      = regexp.MustCompile(`(?:\.|\\[wWsSdD]|\[[^\]]+\])(?:[+*]|\{\d*,\d*\})`)

	regexCache       sync.Map // string -> regexCacheEntry（只读热路径零锁访问）
	regexCompileMu   sync.Mutex
	regexCacheRing   []string
	regexCacheCursor int
)

// HasReDoSRisk 基于 Go regexp/syntax AST 静态分析正则是否存在灾难性回溯（ReDoS）风险：
// 1. 超长正则（>2000 字符）或超大显式重复计数（>100）；
// 2. 嵌套可变/歧义重复（如 (a+)+、([a-z]+)*、(a?)+）；
// 3. 大/无界重复包裹的重叠或非常量分支（如 (a|aa)+、(\w|\d)+）；
// 4. 连续 4 个及以上无界通配重复（如 .*.*.*.*a）。
func HasReDoSRisk(pattern string) bool {
	if len(pattern) > MaxRegexPatternLength {
		return true
	}
	parsed, err := syntax.Parse(pattern, syntax.Perl)
	if err != nil {
		// 含 PCRE 扩展（如 lookaround）时采用保守静态扫描
		return hasPCREQuickReDoSRisk(pattern)
	}
	return walkASTForReDoS(parsed, false)
}

func hasPCREQuickReDoSRisk(pattern string) bool {
	if reQuickNestedQuantifier.MatchString(pattern) {
		return true
	}
	if len(reQuickWildcardRun.FindAllStringIndex(pattern, MaxUnboundedWildcards)) >= MaxUnboundedWildcards {
		return true
	}
	return false
}

func walkASTForReDoS(re *syntax.Regexp, insideRepeat bool) bool {
	if re == nil {
		return false
	}
	switch re.Op {
	case syntax.OpConcat:
		wildcards := 0
		for _, sub := range re.Sub {
			if isUnboundedWildcardNode(sub) {
				wildcards++
				if wildcards >= MaxUnboundedWildcards {
					return true
				}
			} else {
				wildcards = 0
			}
			if walkASTForReDoS(sub, insideRepeat) {
				return true
			}
		}
		return false
	case syntax.OpStar, syntax.OpPlus, syntax.OpQuest, syntax.OpRepeat:
		minRep, maxRep := nodeRepeatBounds(re)
		if maxRep > 0 && maxRep > MaxExplicitRepeat {
			return true
		}
		ambiguous := maxRep < 0 || (maxRep > minRep && maxRep > 1) || maxRep >= 20
		variable := maxRep < 0 || maxRep != minRep
		if insideRepeat && (ambiguous || variable) {
			return true
		}
		for _, sub := range re.Sub {
			if walkASTForReDoS(sub, insideRepeat || ambiguous) {
				return true
			}
		}
		return false
	case syntax.OpAlternate:
		if insideRepeat && len(re.Sub) > 1 && branchesMayOverlap(re.Sub) {
			return true
		}
		for _, sub := range re.Sub {
			if walkASTForReDoS(sub, insideRepeat) {
				return true
			}
		}
		return false
	default:
		for _, sub := range re.Sub {
			if walkASTForReDoS(sub, insideRepeat) {
				return true
			}
		}
		return false
	}
}

func nodeRepeatBounds(re *syntax.Regexp) (int, int) {
	switch re.Op {
	case syntax.OpStar:
		return 0, -1
	case syntax.OpPlus:
		return 1, -1
	case syntax.OpQuest:
		return 0, 1
	case syntax.OpRepeat:
		return re.Min, re.Max
	default:
		return 1, 1
	}
}

func isUnboundedWildcardNode(re *syntax.Regexp) bool {
	if re == nil {
		return false
	}
	if re.Op != syntax.OpStar && re.Op != syntax.OpPlus && !(re.Op == syntax.OpRepeat && re.Max < 0) {
		return false
	}
	if len(re.Sub) != 1 {
		return false
	}
	sub := re.Sub[0]
	return sub.Op == syntax.OpAnyChar || sub.Op == syntax.OpAnyCharNotNL || sub.Op == syntax.OpCharClass
}

func branchesMayOverlap(subs []*syntax.Regexp) bool {
	seen := make(map[rune]struct{}, len(subs))
	for _, s := range subs {
		r, ok := firstLiteralRune(s)
		if !ok {
			return true
		}
		if _, dup := seen[r]; dup {
			return true
		}
		seen[r] = struct{}{}
	}
	return false
}

func firstLiteralRune(re *syntax.Regexp) (rune, bool) {
	if re == nil {
		return 0, false
	}
	switch re.Op {
	case syntax.OpLiteral:
		if len(re.Rune) > 0 {
			return unicode.ToLower(re.Rune[0]), true
		}
		return 0, false
	case syntax.OpConcat, syntax.OpCapture:
		for _, sub := range re.Sub {
			if sub.Op == syntax.OpEmptyMatch || sub.Op == syntax.OpBeginLine || sub.Op == syntax.OpBeginText || sub.Op == syntax.OpWordBoundary {
				continue
			}
			return firstLiteralRune(sub)
		}
	}
	return 0, false
}

// CompileSafeRegex 先查无锁缓存，仅在 Cache Miss 时执行 ReDoS 静态守卫与编译（优先原生 RE2，必要时回退带 50ms 超时的 regexp2）。
func CompileSafeRegex(pattern string) (SafeRegex, error) {
	if pattern == "" {
		return nil, fmt.Errorf("空正则")
	}
	if v, ok := regexCache.Load(pattern); ok {
		entry := v.(regexCacheEntry)
		return entry.matcher, entry.err
	}

	regexCompileMu.Lock()
	defer regexCompileMu.Unlock()
	if v, ok := regexCache.Load(pattern); ok {
		entry := v.(regexCacheEntry)
		return entry.matcher, entry.err
	}

	entry := compileSafeRegexUncached(pattern)
	storeRegexCacheLocked(pattern, entry)
	return entry.matcher, entry.err
}

func compileSafeRegexUncached(pattern string) regexCacheEntry {
	if len(pattern) > MaxRegexPatternLength {
		return regexCacheEntry{err: fmt.Errorf("正则触发静态 ReDoS 安全守卫: %s", pattern)}
	}
	parsed, err := syntax.Parse(pattern, syntax.Perl)
	if err == nil {
		if walkASTForReDoS(parsed, false) {
			return regexCacheEntry{err: fmt.Errorf("正则触发静态 ReDoS 安全守卫: %s", pattern)}
		}
		// 不含 PCRE 扩展特性时优先编译为 Go 原生线性时间 RE2，速度提升 5-10x 且天然免疫 ReDoS
		wrapped := "(?i:" + pattern + ")"
		if re2, rerr := regexp.Compile(wrapped); rerr == nil {
			m := &re2SafeRegex{re: re2}
			if wrappedAST, werr := syntax.Parse(wrapped, syntax.Perl); werr == nil {
				m.initFastLiterals(wrappedAST)
			}
			return regexCacheEntry{matcher: m}
		}
	} else if hasPCREQuickReDoSRisk(pattern) {
		return regexCacheEntry{err: fmt.Errorf("正则触发静态 ReDoS 安全守卫: %s", pattern)}
	}

	re, r2err := regexp2.Compile(pattern, regexp2.IgnoreCase)
	if r2err != nil {
		return regexCacheEntry{err: fmt.Errorf("正则语法错误: %w", r2err)}
	}
	re.MatchTimeout = RegexEvalTimeout
	return regexCacheEntry{matcher: &pcreSafeRegex{re: re}}
}

func storeRegexCacheLocked(pattern string, entry regexCacheEntry) {
	if regexCacheRing == nil {
		regexCacheRing = make([]string, 0, maxRegexCacheSize)
	}
	if len(regexCacheRing) < maxRegexCacheSize {
		regexCacheRing = append(regexCacheRing, pattern)
	} else {
		evictKey := regexCacheRing[regexCacheCursor]
		regexCache.Delete(evictKey)
		regexCacheRing[regexCacheCursor] = pattern
		regexCacheCursor++
		if regexCacheCursor >= maxRegexCacheSize {
			regexCacheCursor = 0
		}
	}
	regexCache.Store(pattern, entry)
}

// MatchSafeRegex 执行带 50ms 超时保护的安全正则匹配，高危或超时正则安全返回 false。
func MatchSafeRegex(pattern, content string) (bool, error) {
	re, err := CompileSafeRegex(pattern)
	if err != nil {
		return false, err
	}
	matched, err := re.MatchString(content)
	if err != nil {
		return false, err
	}
	return matched, nil
}

// =========================================================================
// RE2 AST 字面量提取与单遍零分配多分支匹配器（消除常规分支正则的 tryBacktrack 开销）
// =========================================================================

type asciiFoldSet struct {
	firstMask [256]uint8
	lits      []string // 全部为小写 ASCII
	minLen    int
}

func newASCIIFoldSet(lits []string) *asciiFoldSet {
	if len(lits) == 0 {
		return nil
	}
	s := &asciiFoldSet{lits: lits, minLen: len(lits[0])}
	for idx, lit := range lits {
		if len(lit) == 0 {
			return nil
		}
		if len(lit) < s.minLen {
			s.minLen = len(lit)
		}
		c := lit[0]
		bit := uint8(1 << (uint(idx) & 7))
		s.firstMask[c] |= bit
		if c >= 'a' && c <= 'z' {
			s.firstMask[c-'a'+'A'] |= bit
		}
	}
	return s
}

func (s *asciiFoldSet) matchFold(content string) bool {
	n := len(content)
	if n < s.minLen {
		return false
	}
	for i := 0; i <= n-s.minLen; i++ {
		mask := s.firstMask[content[i]]
		if mask == 0 {
			continue
		}
		rem := n - i
		for idx, lit := range s.lits {
			if (mask&uint8(1<<(uint(idx)&7))) == 0 || len(lit) > rem {
				continue
			}
			ok := true
			for j := 0; j < len(lit); j++ {
				b := content[i+j]
				if b >= 'A' && b <= 'Z' {
					b += 'a' - 'A'
				}
				if b != lit[j] {
					ok = false
					break
				}
			}
			if ok {
				return true
			}
		}
	}
	return false
}

func containsUnicodeKSFold(s string) bool {
	// 快速检测极罕见的 Unicode Fold 字符：K (U+212A) 或 ſ (U+017F)
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b == 0xC5 && i+1 < len(s) && s[i+1] == 0xBF {
			return true
		}
		if b == 0xE2 && i+2 < len(s) && s[i+1] == 0x84 && s[i+2] == 0xAA {
			return true
		}
	}
	return false
}

func (m *re2SafeRegex) initFastLiterals(ast *syntax.Regexp) {
	lits, exact := extractDisjunctiveASCIIFoldLits(ast)
	if len(lits) == 0 || len(lits) > 64 {
		return
	}
	if !exact {
		// 非精确预筛模式下，至少保证最长或最短分支长度 >= 2，避免单字符过早失效
		minL := len(lits[0])
		for _, l := range lits[1:] {
			if len(l) < minL {
				minL = len(l)
			}
		}
		if minL < 2 {
			return
		}
	}
	set := newASCIIFoldSet(lits)
	if set == nil {
		return
	}
	hasKS := false
	for _, l := range lits {
		for i := 0; i < len(l); i++ {
			if l[i] == 'k' || l[i] == 's' {
				hasKS = true
				break
			}
		}
		if hasKS {
			break
		}
	}
	m.fastLits = set
	m.fastExact = exact
	m.hasFoldKS = hasKS
}

// extractDisjunctiveASCIIFoldLits 从 RE2 AST 提取「任一命中必含」的 ASCII 词元列表；
// exact 为 true 表示该析取列表与原正则在 ASCII Fold 语义下完全等价。
func extractDisjunctiveASCIIFoldLits(re *syntax.Regexp) ([]string, bool) {
	if re == nil {
		return nil, false
	}
	switch re.Op {
	case syntax.OpLiteral:
		if len(re.Rune) == 0 {
			return nil, false
		}
		buf := make([]byte, len(re.Rune))
		for i, r := range re.Rune {
			if r < 0x20 || r > 0x7E {
				return nil, false
			}
			b := byte(r)
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			buf[i] = b
		}
		exact := (re.Flags & syntax.FoldCase) != 0
		return []string{string(buf)}, exact

	case syntax.OpCapture:
		if len(re.Sub) != 1 {
			return nil, false
		}
		return extractDisjunctiveASCIIFoldLits(re.Sub[0])

	case syntax.OpAlternate:
		if len(re.Sub) == 0 {
			return nil, false
		}
		var out []string
		allExact := true
		for _, sub := range re.Sub {
			subLits, subExact := extractDisjunctiveASCIIFoldLits(sub)
			if len(subLits) == 0 || len(out)+len(subLits) > 64 {
				return nil, false
			}
			out = append(out, subLits...)
			if !subExact {
				allExact = false
			}
		}
		return out, allExact

	case syntax.OpConcat:
		// 先尝试将相邻纯字面量串接为完整准确词（仅在全部子节点均 exact 时成立）
		allExact := len(re.Sub) > 0
		acc := []string{""}
		for _, sub := range re.Sub {
			subLits, subExact := extractDisjunctiveASCIIFoldLits(sub)
			if !subExact || len(subLits) == 0 || len(acc)*len(subLits) > 16 {
				allExact = false
				break
			}
			next := make([]string, 0, len(acc)*len(subLits))
			for _, a := range acc {
				for _, b := range subLits {
					next = append(next, a+b)
				}
			}
			acc = next
		}
		if allExact && len(acc) > 0 && acc[0] != "" {
			return acc, true
		}
		// 否则作为必要性预筛，选取必需字符数最长（最小分支长度最大）的子节点
		var best []string
		bestScore := 0
		for _, sub := range re.Sub {
			subLits, _ := extractDisjunctiveASCIIFoldLits(sub)
			if len(subLits) == 0 {
				continue
			}
			minLen := len(subLits[0])
			for _, l := range subLits[1:] {
				if len(l) < minLen {
					minLen = len(l)
				}
			}
			if minLen > bestScore {
				bestScore = minLen
				best = subLits
			}
		}
		return best, false

	case syntax.OpPlus:
		if len(re.Sub) != 1 {
			return nil, false
		}
		subLits, _ := extractDisjunctiveASCIIFoldLits(re.Sub[0])
		return subLits, false

	case syntax.OpRepeat:
		if re.Min >= 1 && len(re.Sub) == 1 {
			subLits, _ := extractDisjunctiveASCIIFoldLits(re.Sub[0])
			return subLits, false
		}
		return nil, false

	default:
		return nil, false
	}
}
