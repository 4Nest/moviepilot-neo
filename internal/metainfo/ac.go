// Package metainfo 实现 MoviePilot-Neo-Go 全新重构的 NeoLex v2 六阶段无损 AST 识别引擎、
// Pongo2 208B 保尾截断重命名器、category.yaml 二级分类器与本地 MediaInfo 零拷贝探测。
package metainfo

import "strings"

// acMatch 描述 Aho-Corasick 自动机命中的单条模式及其在输入串中的字节偏移区间 [Start, End)。
type acMatch struct {
	Start int
	End   int
	ID    int
	Tag   string
}

type acOutput struct {
	id     int
	length int
	tag    string
}

// acAutomaton 是纯 Go 零回溯、扁平密集表（[256]int32 DFA）Aho-Corasick 多模式自动机。
// 构造阶段将全部 fail 指针预折叠进 DFA 转移表，运行期每字节仅 1 次 L1 数组索引、零 map 查找、零分支循环。
type acAutomaton struct {
	trans       [][256]int32
	outputs     [][]acOutput
	acceptLimit uint32
	ignoreCase  bool
}

type acPattern struct {
	Pattern string
	ID      int
	Tag     string
}

func asciiLowerByte(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func newACAutomaton(patterns []acPattern, ignoreCase bool) *acAutomaton {
	ac := &acAutomaton{
		trans:      make([][256]int32, 1, 64),
		outputs:    make([][]acOutput, 1, 64),
		ignoreCase: ignoreCase,
	}
	// 初始化根节点所有边为 -1（未定义）
	for c := 0; c < 256; c++ {
		ac.trans[0][c] = -1
	}

	for _, p := range patterns {
		if p.Pattern == "" {
			continue
		}
		cur := int32(0)
		for i := 0; i < len(p.Pattern); i++ {
			b := p.Pattern[i]
			if ignoreCase {
				b = asciiLowerByte(b)
			}
			next := ac.trans[cur][b]
			if next < 0 {
				next = int32(len(ac.trans))
				var row [256]int32
				for c := 0; c < 256; c++ {
					row[c] = -1
				}
				ac.trans = append(ac.trans, row)
				ac.outputs = append(ac.outputs, nil)
				ac.trans[cur][b] = next
			}
			cur = next
		}
		ac.outputs[cur] = append(ac.outputs[cur], acOutput{
			id:     p.ID,
			length: len(p.Pattern),
			tag:    p.Tag,
		})
	}

	// BFS 构建失败指针并直接折叠为完整 DFA 转移表（运行期无 fail while 循环！）
	fail := make([]int32, len(ac.trans))
	queue := make([]int32, 0, len(ac.trans))
	for c := 0; c < 256; c++ {
		if next := ac.trans[0][c]; next >= 0 {
			fail[next] = 0
			queue = append(queue, next)
		} else {
			ac.trans[0][c] = 0
		}
	}
	for head := 0; head < len(queue); head++ {
		u := queue[head]
		fu := fail[u]
		for c := 0; c < 256; c++ {
			v := ac.trans[u][c]
			if v >= 0 {
				fv := ac.trans[fu][c]
				fail[v] = fv
				if len(ac.outputs[fv]) > 0 {
					ac.outputs[v] = append(ac.outputs[v], ac.outputs[fv]...)
				}
				queue = append(queue, v)
			} else {
				ac.trans[u][c] = ac.trans[fu][c]
			}
		}
	}

	// 若忽略大小写，直接把大写 A-Z 的转移同步到小写 a-z，运行期免逐字节判断大小写！
	if ignoreCase {
		for s := range ac.trans {
			for c := 'A'; c <= 'Z'; c++ {
				ac.trans[s][c] = ac.trans[s][c+('a'-'A')]
			}
		}
	}

	// 状态分区重排：将所有非根 accepting 状态集中到 [1..nAccept]，使热循环仅用一条无符号比较指令
	// `uint32(cur-1) < acceptLimit` 即可跳过 ac.outputs 切片指针与长度读取。
	numStates := len(ac.trans)
	if numStates > 1 {
		remap := make([]int32, numStates)
		nAccept := 0
		for s := 1; s < numStates; s++ {
			if len(ac.outputs[s]) > 0 {
				nAccept++
				remap[s] = int32(nAccept)
			}
		}
		nextNonAccept := nAccept + 1
		for s := 1; s < numStates; s++ {
			if len(ac.outputs[s]) == 0 {
				remap[s] = int32(nextNonAccept)
				nextNonAccept++
			}
		}
		newTrans := make([][256]int32, numStates)
		newOutputs := make([][]acOutput, numStates)
		for s := 0; s < numStates; s++ {
			ns := remap[s]
			newOutputs[ns] = ac.outputs[s]
			for c := 0; c < 256; c++ {
				newTrans[ns][c] = remap[ac.trans[s][c]]
			}
		}
		ac.trans = newTrans
		ac.outputs = newOutputs
		ac.acceptLimit = uint32(nAccept)
	}
	return ac
}

// FindAll 极速 DFA 线性扫描 text 并返回所有命中项（字节偏移）。
func (ac *acAutomaton) FindAll(text string) []acMatch {
	if ac == nil || ac.acceptLimit == 0 || text == "" {
		return nil
	}
	var matches []acMatch
	trans := ac.trans
	outputs := ac.outputs
	limit := ac.acceptLimit
	cur := int32(0)
	for i := 0; i < len(text); i++ {
		cur = trans[cur][text[i]]
		if uint32(cur-1) < limit {
			end := i + 1
			for _, out := range outputs[cur] {
				matches = append(matches, acMatch{
					Start: end - out.length,
					End:   end,
					ID:    out.id,
					Tag:   out.tag,
				})
			}
		}
	}
	return matches
}

// ContainsAny 极速 DFA 判断 text 是否命中任意模式，命中首项即短路返回（热循环零 outputs 访问）。
func (ac *acAutomaton) ContainsAny(text string) bool {
	if ac == nil || ac.acceptLimit == 0 || text == "" {
		return false
	}
	trans := ac.trans
	limit := ac.acceptLimit
	cur := int32(0)
	for i := 0; i < len(text); i++ {
		cur = trans[cur][text[i]]
		if uint32(cur-1) < limit {
			return true
		}
	}
	return false
}

// Walk 零分配 DFA 线性扫描，对每个命中项回调 fn(start, end, id)；若 fn 返回 false 则立即提前终止。
func (ac *acAutomaton) Walk(text string, fn func(start, end, id int) bool) {
	if ac == nil || ac.acceptLimit == 0 || text == "" {
		return
	}
	trans := ac.trans
	outputs := ac.outputs
	limit := ac.acceptLimit
	cur := int32(0)
	for i := 0; i < len(text); i++ {
		cur = trans[cur][text[i]]
		if uint32(cur-1) < limit {
			end := i + 1
			for _, out := range outputs[cur] {
				if !fn(end-out.length, end, out.id) {
					return
				}
			}
		}
	}
}

// ContainsWordBoundary 零分配 DFA 判断 text 是否包含带 ASCII 词边界的任意模式。
func (ac *acAutomaton) ContainsWordBoundary(text string) bool {
	if ac == nil || ac.acceptLimit == 0 || text == "" {
		return false
	}
	trans := ac.trans
	outputs := ac.outputs
	limit := ac.acceptLimit
	cur := int32(0)
	for i := 0; i < len(text); i++ {
		cur = trans[cur][text[i]]
		if uint32(cur-1) < limit {
			end := i + 1
			for _, out := range outputs[cur] {
				if hasASCIIWordBoundary(text, end-out.length, end) {
					return true
				}
			}
		}
	}
	return false
}

// isASCIIAlphaNum 判断字节是否为 ASCII 字母或数字，用于 O(1) 单词边界校验。
func isASCIIAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// hasASCIIWordBoundary 检查 text[start:end] 两侧是否不紧邻 ASCII 字母数字。
func hasASCIIWordBoundary(text string, start, end int) bool {
	if start > 0 && isASCIIAlphaNum(text[start-1]) {
		return false
	}
	if end < len(text) && isASCIIAlphaNum(text[end]) {
		return false
	}
	return true
}

// toASCIIFold 快速将文本折叠为 ASCII 小写。
func toASCIIFold(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			b.WriteByte(c + ('a' - 'A'))
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}
