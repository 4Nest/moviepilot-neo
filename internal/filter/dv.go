package filter

import (
	"regexp"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// DVProfile 表示两阶段零回溯杜比视界判别器输出的互斥档位。
type DVProfile string

const (
	DVNone  DVProfile = "NONE"  // 非杜比视界（或被 NegatedFeatures 明确否定）
	DVGray  DVProfile = "GRAY"  // 确认是杜比视界但属灰区（如无显式标记的 Hybrid REMUX），归入 DOLBY 总集合
	DVP8    DVProfile = "DVP8"  // 单层兼容 HDR10/HDR10+/HLG：显式 P8、流媒体+HDR/Hybrid、蓝光重编码
	DVP7    DVProfile = "DVP7"  // 双层蓝光 BL+EL+RPU：显式 P7/FEL/MEL/双层、非 Hybrid Remux、蓝光原盘
	DVP5    DVProfile = "DVP5"  // 纯流媒体无 HDR 回退：显式 P5、非 Hybrid 且无 HDR/HLG 兼容的 WEB-DL/Scene WEB
)

// IsDolby 返回该判别结果是否属于 DOLBY 总集合（DVP8 / DVP7 / DVP5 / GRAY 均属于 DOLBY）。
func (d DVProfile) IsDolby() bool {
	return d != DVNone && d != ""
}

// 全部原子局部正则（严禁跨串 `.*`，零回溯 O(N) 线性时间，5,000 字符副标题毫秒完成）
var (
	reNegZHPrefix = regexp.MustCompile(`(?:并非|並非|不是|不包含|不包括|不含|没有|沒有|未带|未帶|无需|無需|无|無|非)\s*$`)

	// 精确杜比视界原子正则（含紧贴写法 DVHDR10+、Dolby_Vision 及繁简体中文）
	reDolbyExact = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(Dolby[\s._\-]*Vision|DOVI|DV)(?:$|[^A-Za-z0-9])|(?:^|[^A-Za-z0-9])(DV)HDR|杜比[视視]界`)

	// 兼容 HDR/HLG 标记（含空格写法 HDR Vivid 与菁彩HDR）
	reDVHDRCompat = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(HDR10\+|HDR10P(?:lus)?|HDR10|HDR[\s._\-]*Vivid|HDR\+|HDR|HLG)(?:$|[^A-Za-z0-9])|菁彩HDR`)
	reDVHybrid    = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])HYBRID(?:$|[^A-Za-z0-9])`)
	reDVRemux     = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:BD|UHD)?REMUX(?:$|[^A-Za-z0-9])`)

	// 流媒体源：WEB-DL / WEBRip 及 Scene 规范的 WEB + 编码/音轨/动态范围词（防误伤电影名 Madame Web）
	reDVWebSource = regexp.MustCompile(
		`(?i)(?:^|[^A-Za-z0-9])WEB-?(?:DL|RIP)(?:$|[^A-Za-z0-9])|` +
			`(?:^|[^A-Za-z0-9])WEB[\s._\-]+(?:H\.?265|H265|HEVC|x\.?265|x\.?264|H\.?264|AVC|DDP|DD\+|AAC|AC3|DTS|FLAC|DV|DoVi|HDR)(?:$|[^A-Za-z0-9])`,
	)
	reDVBDEncode   = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:x\.?265|BDRip|BRRip|mUHD|Encode)(?:$|[^A-Za-z0-9])`)
	reDVBluRay     = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])Blu-?Ray(?:$|[^A-Za-z0-9])`)
	reDVHEVC       = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:HEVC|H\.?265)(?:$|[^A-Za-z0-9])`)
	reDVCompFull   = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:COMPLETE|FULL)(?:$|[^A-Za-z0-9])`)
	reDVBDDisc     = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:BD66|BD100|BD50|BD25|BDMV|MiniBD)(?:$|[^A-Za-z0-9])`)
	reDVBDGuard    = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:Blu-?Ray|BDMV|BD66|BD100)(?:$|[^A-Za-z0-9])`)

	// 显式 Profile / 层级标记（严格绑定 DV/杜比/Profile/dvhe/BL+ 上下文，防止 P5 / Mel Gibson / 双层巴士误伤）
	reDVExplicitP8 = regexp.MustCompile(
		`(?i)(?:^|[^A-Za-z0-9])(?:Profile[\s._\-]*8(?:\.[014])?|dv(?:he|h1)\.08(?:\.[0-9A-F]{2})?)(?:$|[^A-Za-z0-9])|` +
			`(?:(?:^|[^A-Za-z0-9])(?:DV|DoVi|Dolby[\s._\-]*Vision)|杜比(?:[视視]界)?)[\s._/\-]*P8(?:\.[014])?(?:$|[^A-Za-z0-9])|` +
			`(?:^|[^A-Za-z0-9])P8(?:\.[014])?[\s._/\-]*(?:DV|DoVi|杜比)|` +
			`(?:单层|單層)[\s._/\-]*(?:杜比|DV|DoVi)|` +
			`(?:杜比(?:[视視]界)?|(?:^|[^A-Za-z0-9])(?:DV|DoVi))[\s._/\-]*(?:单层|單層)`,
	)
	reDVExplicitP7 = regexp.MustCompile(
		`(?i)(?:^|[^A-Za-z0-9])(?:Profile[\s._\-]*7(?:\.6)?|dv(?:he|h1)\.07(?:\.[0-9A-F]{2})?|BL\+EL\+RPU)(?:$|[^A-Za-z0-9])|` +
			`(?:(?:^|[^A-Za-z0-9])(?:DV|DoVi|Dolby[\s._\-]*Vision)|杜比(?:[视視]界)?)[\s._/\-]*(?:P7(?:\.6)?|FEL|MEL)(?:$|[^A-Za-z0-9])|` +
			`(?:^|[^A-Za-z0-9])(?:P7(?:\.6)?|FEL|MEL)[\s._/\-]*(?:DV|DoVi|杜比|BL\+EL)|` +
			`(?:双层|雙層)[\s._/\-]*(?:杜比|DV|DoVi)|` +
			`(?:杜比(?:[视視]界)?|(?:^|[^A-Za-z0-9])(?:DV|DoVi))[\s._/\-]*(?:双层|雙層)`,
	)
	reDVExplicitP5 = regexp.MustCompile(
		`(?i)(?:^|[^A-Za-z0-9])(?:Profile[\s._\-]*5(?:\.0)?|dv(?:he|h1)\.05(?:\.[0-9A-F]{2})?)(?:$|[^A-Za-z0-9])|` +
			`(?:(?:^|[^A-Za-z0-9])(?:DV|DoVi|Dolby[\s._\-]*Vision)|杜比(?:[视視]界)?)[\s._/\-]*P5(?:\.0)?(?:$|[^A-Za-z0-9])|` +
			`(?:^|[^A-Za-z0-9])P5(?:\.0)?[\s._/\-]*(?:DV|DoVi|杜比)`,
	)
)

// ClassifyDVProfile 执行两阶段零回溯 DV Profile 判别：
//   - Stage 1：纯字面量粗筛（Dolby / DOVI / DV / 杜比），单步淘汰 94%+ 非 DV 种子；
//   - Stage 2：结合 domain.NegatedFeatures 与无回溯局部原子特征，严格互斥划分 DVP8 / DVP7 / DVP5 / GRAY / NONE。
func ClassifyDVProfile(title, description string, negated domain.NegatedFeatures) DVProfile {
	if negated.NoDV {
		return DVNone
	}
	// 先在独立字段上零分配预检，94%+ 非 DV 种子连 string 拼接都完全省掉
	if !dvPrefilterHit(title) && !dvPrefilterHit(description) {
		return DVNone
	}
	combined := title
	if description != "" {
		if title != "" {
			combined = title + " " + description
		} else {
			combined = description
		}
	}
	return classifyDVProfileWithBits(combined, scanCombinedTokens(combined), negated)
}

func classifyDVProfileCombined(combined string, negated domain.NegatedFeatures) DVProfile {
	// 否定作用域直接拦停（如 "不含杜比视界" / "无DV"）
	if negated.NoDV || !dvPrefilterHit(combined) {
		return DVNone
	}
	return classifyDVProfileWithBits(combined, scanCombinedTokens(combined), negated)
}

func classifyDVProfileWithBits(combined string, bits uint64, negated domain.NegatedFeatures) DVProfile {
	if negated.NoDV || (bits&(ftDV|ftDolbyWord|ftHasDolbyZH)) == 0 {
		return DVNone
	}

	// Stage 2: 精确非否定杜比视界确认（常见 DV/DoVi/DolbyVision 且无中文否定词时零正则短路）
	hasNegZH := (bits & ftHasNegZH) != 0
	dolbyConfirmed := false
	if !hasNegZH {
		if (bits & ftDV) != 0 {
			dolbyConfirmed = true
		} else if (bits & (ftDolbyWord | ftHasDolbyZH)) != 0 {
			dolbyConfirmed = reDolbyExact.MatchString(combined)
		}
	} else {
		dolbyConfirmed = hasPositiveMatchWithNegFlag(combined, reDolbyExact, true)
	}
	if !dolbyConfirmed {
		return DVNone
	}

	hasExpP8 := (bits&(ftP8Hint|ftSingleLayerZH)) != 0 && reDVExplicitP8.MatchString(combined)
	hasExpP7 := (bits&(ftP7Hint|ftDualLayerZH)) != 0 && reDVExplicitP7.MatchString(combined)
	hasExpP5 := (bits&ftP5Hint) != 0 && reDVExplicitP5.MatchString(combined)

	// 显式 Profile 最高优先级（且互相排斥保证两两互斥）
	if hasExpP7 && !hasExpP8 && !hasExpP5 {
		return DVP7
	}
	if hasExpP8 && !hasExpP7 && !hasExpP5 {
		return DVP8
	}
	if hasExpP5 && !hasExpP8 && !hasExpP7 {
		return DVP5
	}
	// 若同时出现冲突显式 Profile，退回灰区不做盲猜
	if hasExpP8 || hasExpP7 || hasExpP5 {
		return DVGray
	}

	// 隐式片源+动态范围推导（直接由单遍扫描位图 O(1) 位运算判别，绝大多数场景零正则调用）
	hasWeb := (bits&(ftPureWebDL|ftWebRip)) != 0 || ((bits&ftWebWord) != 0 && reDVWebSource.MatchString(combined))
	hasHDR := false
	if !negated.NoHDR {
		if !hasNegZH {
			if (bits & (ftHDR10Plus | ftHDR10 | ftHDR | ftHDRPlus | ftHDRVivid | ftHLG)) != 0 {
				hasHDR = true
			} else if (bits & ftVivid) != 0 {
				hasHDR = reDVHDRCompat.MatchString(combined)
			}
		} else if (bits & (ftHDR10Plus | ftHDR10 | ftHDR | ftHDRPlus | ftHDRVivid | ftHLG | ftVivid)) != 0 {
			hasHDR = hasPositiveMatchWithNegFlag(combined, reDVHDRCompat, true)
		}
	}
	hasHybrid := (bits & ftHybrid) != 0
	hasRemux := (bits & ftRemux) != 0
	hasBDEncode := (bits & ftBDEncode) != 0
	hasBluRay := (bits & ftBluRay) != 0
	hasHEVC := (bits & ftHEVCOnly) != 0
	hasCompFull := (bits & ftCompFull) != 0
	hasBDDisc := (bits & ftBDDisc) != 0
	hasBDGuard := (bits & ftBDGuard) != 0

	// DVP8 分支：
	//   - WEB + HDR 且非 REMUX
	//   - WEB + HYBRID 且非 REMUX
	//   - 蓝光重编码（x265/BDRip/BRRip/mUHD/Encode）且非 WEB、非 REMUX
	isP8 := (hasWeb && hasHDR && !hasRemux) ||
		(hasWeb && hasHybrid && !hasRemux) ||
		(hasBDEncode && !hasWeb && !hasRemux)

	// DVP7 分支：
	//   - 非 Hybrid 且非 WEB 的 REMUX
	//   - 非 Hybrid/非 REMUX/非重编码/非 WEB 的 UHD/BluRay + (HEVC/H265 | COMPLETE/FULL)
	//   - 非 Hybrid/非 REMUX/非重编码/非 WEB 的 BD66/BD100/BD50/BD25/BDMV/MiniBD 原盘
	isP7 := (hasRemux && !hasHybrid && !hasWeb) ||
		(!hasHybrid && !hasRemux && !hasBDEncode && !hasWeb && ((hasBluRay && (hasHEVC || hasCompFull)) || hasBDDisc))

	// DVP5 分支：
	//   - WEB 且无 HDR、非 Hybrid、非 REMUX、非 BD 原盘守卫
	isP5 := hasWeb && !hasHDR && !hasHybrid && !hasRemux && !hasBDGuard

	// 严格互斥断言
	hitCount := 0
	if isP8 {
		hitCount++
	}
	if isP7 {
		hitCount++
	}
	if isP5 {
		hitCount++
	}
	if hitCount != 1 {
		return DVGray
	}
	switch {
	case isP8:
		return DVP8
	case isP7:
		return DVP7
	default:
		return DVP5
	}
}

func dvPrefilterHit(s string) bool {
	if strings.Contains(s, "杜比") {
		return true
	}
	// 无分配快速大小写无关子串检查 "dv" / "dovi" / "dolby"
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == 'd' || c == 'D' {
			if i+1 < len(s) {
				n := s[i+1]
				if n == 'v' || n == 'V' {
					return true
				}
				if (n == 'o' || n == 'O') && i+3 < len(s) {
					n2, n3 := s[i+2], s[i+3]
					if (n2 == 'v' || n2 == 'V') && (n3 == 'i' || n3 == 'I') {
						return true
					}
					if i+4 < len(s) && (n2 == 'l' || n2 == 'L') && (n3 == 'b' || n3 == 'B') && (s[i+4] == 'y' || s[i+4] == 'Y') {
						return true
					}
				}
			}
		}
	}
	return false
}

func dvExplicitP8Hint(s string) bool {
	return containsFold(s, "p8") || containsFold(s, "profile") || containsFold(s, "dvhe.08") || containsFold(s, "dvh1.08") ||
		strings.Contains(s, "单层") || strings.Contains(s, "單層")
}

func dvExplicitP7Hint(s string) bool {
	return containsFold(s, "p7") || containsFold(s, "profile") || containsFold(s, "dvhe.07") || containsFold(s, "dvh1.07") ||
		containsFold(s, "fel") || containsFold(s, "mel") || containsFold(s, "bl+el") ||
		strings.Contains(s, "双层") || strings.Contains(s, "雙層")
}

func dvExplicitP5Hint(s string) bool {
	if containsFold(s, "profile") || containsFold(s, "dvhe.05") || containsFold(s, "dvh1.05") {
		return true
	}
	// 排除 DDP5.1 中的 "p5" 误触发，消除 90%+ 流媒体种子的无效正则回溯
	for i := 0; i+1 < len(s); i++ {
		if (s[i] == 'p' || s[i] == 'P') && s[i+1] == '5' {
			if i == 0 || (s[i-1] != 'd' && s[i-1] != 'D') {
				return true
			}
		}
	}
	return false
}

func isASCIIAlphaNumFilter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// hasBoundedTokenFold 零分配判断 s 中是否存在被非 ASCII 字母数字定界的大小写无关词元。
func hasBoundedTokenFold(s, needleLower string) bool {
	nLen := len(needleLower)
	sLen := len(s)
	if nLen == 0 || sLen < nLen {
		return false
	}
	first := needleLower[0]
	for i := 0; i <= sLen-nLen; i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != first {
			continue
		}
		if i > 0 && isASCIIAlphaNumFilter(s[i-1]) {
			continue
		}
		if i+nLen < sLen && isASCIIAlphaNumFilter(s[i+nLen]) {
			continue
		}
		ok := true
		for j := 1; j < nLen; j++ {
			b := s[i+j]
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			if b != needleLower[j] {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// hasNegZHTrigger 快速零分配检测文本是否包含 reNegZHPrefix 末尾任意中文否定字。
func hasNegZHTrigger(text string) bool {
	for i := 0; i < len(text); i++ {
		b := text[i]
		if b < 0xE5 || b > 0xE9 {
			continue
		}
		if i+2 >= len(text) {
			break
		}
		switch b {
		case 0xE5:
			b1, b2 := text[i+1], text[i+2]
			if (b1 == 0x90 && b2 == 0xAB) || (b1 == 0xB8 && (b2 == 0xA6 || b2 == 0xB6)) {
				return true
			}
		case 0xE6:
			b1, b2 := text[i+1], text[i+2]
			if (b1 == 0x98 && b2 == 0xAF) || (b1 == 0x8B && b2 == 0xAC) || (b1 == 0x9C && b2 == 0x89) || (b1 == 0x97 && b2 == 0xA0) {
				return true
			}
		case 0xE7:
			if text[i+1] == 0x84 && text[i+2] == 0xA1 {
				return true
			}
		case 0xE9:
			b1, b2 := text[i+1], text[i+2]
			if (b1 == 0x9D && b2 == 0x9E) || (b1 == 0x9C && b2 == 0x80) {
				return true
			}
		}
	}
	return false
}

func containsFold(s, needleLower string) bool {
	nLen := len(needleLower)
	if nLen == 0 || len(s) < nLen {
		return false
	}
	first := needleLower[0]
	for i := 0; i <= len(s)-nLen; i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != first {
			continue
		}
		ok := true
		for j := 1; j < nLen; j++ {
			b := s[i+j]
			if b >= 'A' && b <= 'Z' {
				b += 'a' - 'A'
			}
			if b != needleLower[j] {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// hasPositiveMatch 确认文本中存在至少一处不被中文否定前缀（无/非/不含/没有等）修饰的正则命中。
func hasPositiveMatch(text string, re *regexp.Regexp) bool {
	return hasPositiveMatchWithNegFlag(text, re, hasNegZHTrigger(text))
}

func hasPositiveMatchWithNegFlag(text string, re *regexp.Regexp, hasNegZH bool) bool {
	if !hasNegZH {
		return re.MatchString(text)
	}
	m := re.FindStringSubmatchIndex(text)
	if m == nil {
		return false
	}
	check := func(sub []int) bool {
		// 精准定位首个命中的核心捕获组起点（避免前导 `(?:^|[^A-Za-z0-9])` 吃掉中文否定字 "无"/"非"！）
		start := sub[0]
		for k := 2; k+1 < len(sub); k += 2 {
			if sub[k] >= 0 {
				start = sub[k]
				break
			}
		}
		if start == 0 {
			return true
		}
		winStart := start - 18
		if winStart < 0 {
			winStart = 0
		}
		// 对齐 UTF-8 字符边界，避免从汉字中间截断
		for winStart < start && (text[winStart]&0xC0) == 0x80 {
			winStart++
		}
		return !reNegZHPrefix.MatchString(text[winStart:start])
	}
	if check(m) {
		return true
	}
	// 仅在首处命中确实被否定时，才继续扫描后续是否还存在未被否定的正向命中
	for _, sub := range re.FindAllStringSubmatchIndex(text, -1) {
		if check(sub) {
			return true
		}
	}
	return false
}
