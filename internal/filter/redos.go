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
)

var (
	reQuickNestedQuantifier = regexp.MustCompile(`\([^()]*(?:[+*]|\{\d*,\d*\})[^()]*\)\s*(?:[+*]|\{\d*,\d*\})`)
	reQuickWildcardRun      = regexp.MustCompile(`(?:\.|\\[wWsSdD]|\[[^\]]+\])(?:[+*]|\{\d*,\d*\})`)

	regexCacheMu sync.RWMutex
	regexCache   = make(map[string]*regexp2.Regexp)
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

// CompileSafeRegex 对用户自定义正则执行 ReDoS 静态守卫后安全编译并缓存（默认忽略大小写，50ms 执行超时）。
func CompileSafeRegex(pattern string) (*regexp2.Regexp, error) {
	if pattern == "" {
		return nil, fmt.Errorf("空正则")
	}
	if HasReDoSRisk(pattern) {
		return nil, fmt.Errorf("正则触发静态 ReDoS 安全守卫: %s", pattern)
	}

	regexCacheMu.RLock()
	if re, ok := regexCache[pattern]; ok {
		regexCacheMu.RUnlock()
		return re, nil
	}
	regexCacheMu.RUnlock()

	re, err := regexp2.Compile(pattern, regexp2.IgnoreCase|regexp2.RE2)
	if err != nil {
		re, err = regexp2.Compile(pattern, regexp2.IgnoreCase)
		if err != nil {
			return nil, fmt.Errorf("正则语法错误: %w", err)
		}
	}
	re.MatchTimeout = RegexEvalTimeout

	regexCacheMu.Lock()
	if len(regexCache) > 2048 {
		clear(regexCache)
	}
	regexCache[pattern] = re
	regexCacheMu.Unlock()
	return re, nil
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
