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
	// 否定作用域直接拦停（如 "不含杜比视界" / "无DV"）
	if negated.NoDV {
		return DVNone
	}

	// Stage 1: 纯字面量快速预检
	combined := title
	if description != "" {
		combined = title + " " + description
	}
	if !dvPrefilterHit(combined) {
		return DVNone
	}

	// Stage 2: 精确非否定杜比视界确认
	if !hasPositiveMatch(combined, reDolbyExact) {
		return DVNone
	}

	hasExpP8 := dvExplicitP8Hint(combined) && reDVExplicitP8.MatchString(combined)
	hasExpP7 := dvExplicitP7Hint(combined) && reDVExplicitP7.MatchString(combined)
	hasExpP5 := dvExplicitP5Hint(combined) && reDVExplicitP5.MatchString(combined)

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

	// 隐式片源+动态范围推导（先用纯字节预检短路，防止 5,000+ 汉字超长副标题在 (?i) 正则下触发逐字 Unicode 折叠开销）
	hasWeb := containsFold(combined, "web") && reDVWebSource.MatchString(combined)
	hasHDR := !negated.NoHDR && (containsFold(combined, "hdr") || containsFold(combined, "hlg")) && hasPositiveMatch(combined, reDVHDRCompat)
	hasHybrid := containsFold(combined, "hybrid") && reDVHybrid.MatchString(combined)
	hasRemux := containsFold(combined, "remux") && reDVRemux.MatchString(combined)
	hasBDEncode := (containsFold(combined, "265") || containsFold(combined, "bdrip") || containsFold(combined, "brrip") || containsFold(combined, "muhd") || containsFold(combined, "encode")) && reDVBDEncode.MatchString(combined)
	hasBluRay := containsFold(combined, "blu") && reDVBluRay.MatchString(combined)
	hasHEVC := (containsFold(combined, "hevc") || containsFold(combined, "265")) && reDVHEVC.MatchString(combined)
	hasCompFull := (containsFold(combined, "complete") || containsFold(combined, "full")) && reDVCompFull.MatchString(combined)
	hasBDDisc := (containsFold(combined, "bd") || containsFold(combined, "minibd")) && reDVBDDisc.MatchString(combined)
	hasBDGuard := (containsFold(combined, "blu") || containsFold(combined, "bd")) && reDVBDGuard.MatchString(combined)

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
	return containsFold(s, "p5") || containsFold(s, "profile") || containsFold(s, "dvhe.05") || containsFold(s, "dvh1.05")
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
	for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
		// 精准定位首个命中的核心捕获组起点（避免前导 `(?:^|[^A-Za-z0-9])` 吃掉中文否定字 "无"/"非"！）
		start := m[0]
		for k := 2; k+1 < len(m); k += 2 {
			if m[k] >= 0 {
				start = m[k]
				break
			}
		}
		winStart := start - 18
		if winStart < 0 {
			winStart = 0
		}
		// 对齐 UTF-8 字符边界，避免从汉字中间截断
		for winStart < start && (text[winStart]&0xC0) == 0x80 {
			winStart++
		}
		if !reNegZHPrefix.MatchString(text[winStart:start]) {
			return true
		}
	}
	return false
}
