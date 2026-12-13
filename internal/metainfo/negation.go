package metainfo

import (
	"regexp"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// NegationResult 记录 Stage 3 否定作用域与说明长尾隔离的输出。
type NegationResult struct {
	Negated          domain.NegatedFeatures
	CleanSubtitle    string // 截断简介与演职员长尾且剥离否定短语后的安全副标题（用于片名/季集）
	TagSubtitle      string // 保留导演/主演/类型后方技术标签、仅截断剧情/简介/备注与否定短语的副标题（用于字幕/音轨/DV 标签）
	IsHTMLSubtitle   bool   // 副标题是否为 DMHY/Nyaa HTML 富文本详情正文（严禁回填季集与片名）
	HasPositiveDIY   bool   // 副标题中存在未被否定的明确 DIY
	BlockedSeasonEpi bool   // 副标题是否存在「不含第X季/集」等季集否定
}

var (
	// 截断剧情简介、演职员表、招人广告等长尾（用于片名与季集隔离）
	reDescInfoCutoff = regexp.MustCompile(
		`(?i)(?:剧情简介|劇情簡介|类型|類型|类别|類別|主演|演员|演員|导演|導演|编剧|編劇|简介|簡介|剧情|劇情|备注|備註|豆瓣|上映|首播|官组招人|官組招人|转发求种|轉發求種|招募)\s*[:：]?`,
	)
	// 仅截断纯剧情简介/备注/招人长尾（用于标签扫描，保留导演/主演/类型后的 [日语/简繁中字]、中字杜比视界、UBWEB官方中字合集；
	// 注意独立「剧情」必须后接冒号，避免把 `类别：剧情 喜剧 中字连载` 中的类型词“剧情”误截断！）
	reTagInfoCutoff = regexp.MustCompile(
		`(?i)(?:剧情简介|劇情簡介|简介|簡介|备注|備註|官组招人|官組招人|转发求种|轉發求種|招募)\s*[:：]?|(?:剧情|劇情)\s*[:：]`,
	)
	// 结构化元数据字段（类型/类别/主演/导演/编剧）：其后可能跟随 `/` 分隔的独立结构化季集声明（如 `类型: 动画 / 古装 / 第1季 完结 全24集`），
	// 可按斜杠安全抢救纯季集片段，绝不放行自由叙述的「剧情简介/简介/备注/豆瓣」内容，也绝不污染中文片名！
	reStructuredMetaCutoff = regexp.MustCompile(
		`^(?:类型|類型|类别|類別|主演|演员|演員|导演|導演|编剧|編劇)\s*[:：]?`,
	)
	reStructuredTailSeasonEp = regexp.MustCompile(
		`(?i)^(?:` +
			`(?:第\s*[0-9一二三四五六七八九十百零两兩〇]+(?:\s*[-~～–—至]\s*第?\s*[0-9一二三四五六七八九十百零两兩〇]+)?\s*[季期]\s*)?` +
			`(?:(?:完结|完結|全集|合集|已完结|已完結|更新完毕|更新完畢)\s*)*` +
			`(?:(?:全|共)\s*[0-9一二三四五六七八九十百零两兩〇]+\s*[集话話期幕]|[0-9一二三四五六七八九十百零两兩〇]+\s*[集话話]\s*全)` +
			`|` +
			`(?:第\s*[0-9一二三四五六七八九十百零两兩〇]+(?:\s*[-~～–—至]\s*第?\s*[0-9一二三四五六七八九十百零两兩〇]+)?\s*[季集话話期幕](?:\s*(?:完结|完結|全集|合集|更新完毕|更新完畢))?)+` +
			`|` +
			`(?:S\d{1,2}\s*)?(?:EP?\d{1,4}(?:\s*[-~～–—]\s*EP?\d{1,4})?)` +
			`)$`,
	)
	reDescNoiseSegment = regexp.MustCompile(
		`(?i)预计|預計|计划|計劃|每周|每週|将于|將於|下周|下週|预告|預告|另见|另見|另附|附赠|附贈|前情|回顾|回顧|播出进度|更新至|更新到|招人|招募`,
	)
	reDescStarNote = regexp.MustCompile(`\*[^*]+\*`)

	// 中文与英文否定窗口：匹配「非/无/無/不含/不包含/不包括/没有/沒有/未带/未含/缺/禁/禁止/无需/no/not/non + 目标特征词」
	reNegationClause = regexp.MustCompile(
		`(?i)(?:并非|並非|不是|不包含|不包括|不含|没有|沒有|未带|未帶|未含|无需|無需|禁止|无|無|非|缺|\bno\b|\bnot\b|\bnon[- ]?)` +
			`[\s:：/._\-]{0,3}` +
			`(DIY|原盘DIY|原盤DIY|国语|國語|国配|國配|粤语|粵語|粤配|粵配|特效字幕|特效|中字|中文|中文字幕|简繁字幕|简繁|字幕|` +
			`杜比视界|杜比視界|杜比全景声|杜比全景聲|杜比|Dolby[\s.\-]*Vision|Dolby[\s.\-]*Atmos|DoVi|DV|HDR10\+|HDR10|HDR|Atmos|REMUX)`,
	)

	// 否定季集保护（如 "不包含 第二季" / "不包括第二季" / "不含 第2集"）
	reNegatedSeasonEp = regexp.MustCompile(
		`(?:不包含|不包括|不含|非|无|無)\s*第?\s*[0-9一二三四五六七八九十百零两兩〇]+\s*(?:[-~～–—至]\s*第?\s*[0-9一二三四五六七八九十百零两兩〇]+\s*)?[季集话話期幕]`,
	)

	// 独立正向 DIY 检测（排除否定前缀）
	reDIYToken  = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])DIY(?:$|[^A-Za-z0-9])`)
	reDIYNegPre = regexp.MustCompile(`(?i)(?:并非|並非|不是|非|没有|沒有|无|無|未|无需|無需|不含|不包含|不包括|禁止|\bno|\bnot|\bnon[- ]?)\s*$`)
)

var negationFastCheckAC = newACAutomaton(buildHintPatterns([]string{
	"非", "无", "無", "不含", "不包", "没有", "沒有", "未带", "未帶", "未含", "无需", "無需", "禁止", "缺", "并非", "並非", "不是",
	"diy", "no", "not", "non",
}), true)

func isNegTargetLeadByte(b byte) bool {
	if b >= 0x80 {
		return true
	}
	if b >= 'A' && b <= 'Z' {
		b += 'a' - 'A'
	}
	return b == 'd' || b == 'h' || b == 'a' || b == 'r'
}

// hasAdjacentNegTrigger 极速 O(N) DFA 预检是否存在真实可否定搭配：
// 1) 任意中文否定词（如 无/非/不含/并非/没有），或
// 2) 英文词边界 \bno\b / \bnot\b / \bnon 且紧随 0~4 字节分隔符后即为英文目标首字母 (d/h/a/r) 或中文字符，
// 彻底排除日语助词 "Sousou no Frieren" + 后续 "[简繁字幕]" 跨句误触发正则！
func hasAdjacentNegTrigger(text string, allowDIY bool) bool {
	if text == "" {
		return false
	}
	found := false
	negationFastCheckAC.Walk(text, func(start, end, _ int) bool {
		b0 := text[start]
		if b0 >= 0x80 {
			found = true
			return false
		}
		if (b0 == 'd' || b0 == 'D') && end-start == 3 {
			if allowDIY && hasASCIIWordBoundary(text, start, end) {
				found = true
				return false
			}
			return true
		}
		// no / not / non：要求左词边界，且紧跟 <=4 个空白/标点后必须是目标首字母 (d/h/a/r) 或 UTF-8 中文
		if start > 0 && isASCIIAlphaNum(text[start-1]) {
			return true
		}
		if end-start == 4 || text[start+1] == 'o' || text[start+1] == 'O' {
			// "non" 允许无分隔连写（如 "nonDIY"），"no"/"not" 需非字母数字右边界
			isNon := end-start == 3 && (text[start+2] == 'n' || text[start+2] == 'N')
			if !isNon && end < len(text) && isASCIIAlphaNum(text[end]) {
				return true
			}
			lim := end + 4
			if lim > len(text) {
				lim = len(text)
			}
			j := end
			for j < lim {
				c := text[j]
				if c == ' ' || c == '\t' || c == ':' || c == '/' || c == '.' || c == '_' || c == '-' {
					j++
					continue
				}
				if c == 0xEF && j+2 < len(text) && text[j+1] == 0xBC && text[j+2] == 0x9A { // 中文冒号 '：'
					j += 3
					continue
				}
				break
			}
			if j < len(text) && isNegTargetLeadByte(text[j]) {
				found = true
				return false
			}
		}
		return true
	})
	return found
}

var negationTargetAC = newACAutomaton(buildHintPatterns([]string{
	"diy", "国语", "國語", "国配", "國配", "粤语", "粵語", "粤配", "粵配", "特效", "中字", "中文", "简繁", "字幕",
	"杜比", "dolby", "dovi", "dv", "hdr", "atmos", "remux",
	"季", "集", "话", "話", "期", "幕",
}), true)

// AnalyzeNegationAndDescription 执行 Stage 3 否定作用域与说明长尾隔离。
// 可同时传入主标题与副标题，将明确否定的特征收集进 NegatedFeatures，并输出安全隔离后的副标题文本。
func AnalyzeNegationAndDescription(title, subtitle string) NegationResult {
	var res NegationResult

	// 快速识别 DMHY/Nyaa RSS 的 HTML 详情页正文：严禁把 HTML 富文本正文送入片名/季集/变体提取！
	if subtitle != "" && looksLikeHTMLSubtitle(subtitle) {
		res.IsHTMLSubtitle = true
		if hasAdjacentNegTrigger(title, false) && negationTargetAC.ContainsAny(title) {
			scanNegationInto(title, &res.Negated)
		}
		return res
	}

	// 快速短路：绝大多数普通标题+空副标题不含否定触发词或不含可否定目标词，双 DFA 交集 O(N) 一次跳过全部正则
	cleanSub := ""
	tagSub := ""
	if subtitle != "" {
		cleanSub, tagSub = isolateSubtitleHeaderAndTags(subtitle)
	}
	titleHasNeg := hasAdjacentNegTrigger(title, false) && negationTargetAC.ContainsAny(title)
	subHasNeg := tagSub != "" && hasAdjacentNegTrigger(tagSub, true) && negationTargetAC.ContainsAny(tagSub)
	if !titleHasNeg && !subHasNeg {
		res.CleanSubtitle = cleanSub
		res.TagSubtitle = tagSub
		return res
	}

	// 1. 从主标题和副标题提取结构化否定特征
	if titleHasNeg {
		scanNegationInto(title, &res.Negated)
	}
	if subHasNeg {
		// 先检查正向 DIY（只要存在任意一处未被否定前缀修饰的 DIY，如 "非DIY原盘对照；本版DIY国语音轨"，就判定为正向 DIY）
		for _, loc := range reDIYToken.FindAllStringIndex(tagSub, -1) {
			diyStart := loc[0]
			for diyStart < loc[1] && !isASCIIAlphaNum(tagSub[diyStart]) {
				diyStart++
			}
			prefix := tagSub[:diyStart]
			if !reDIYNegPre.MatchString(prefix) {
				res.HasPositiveDIY = true
				break
			}
		}
		scanNegationInto(tagSub, &res.Negated)
		if res.HasPositiveDIY {
			// 正向声明覆盖对照性否定
			res.Negated.NoDIY = false
		}
		if cleanSub != "" && reNegatedSeasonEp.MatchString(cleanSub) {
			res.BlockedSeasonEpi = true
			cleanSub = reNegatedSeasonEp.ReplaceAllString(cleanSub, " ")
		}
		if cleanSub != "" {
			cleanSub = strings.TrimSpace(reNegationClause.ReplaceAllString(cleanSub, " "))
		}
		tagSub = strings.TrimSpace(reNegationClause.ReplaceAllString(tagSub, " "))
	}
	res.CleanSubtitle = cleanSub
	res.TagSubtitle = tagSub
	return res
}

func scanNegationInto(text string, neg *domain.NegatedFeatures) {
	if text == "" {
		return
	}
	if matches := reNegationClause.FindAllStringSubmatchIndex(text, -1); len(matches) > 0 {
		for _, m := range matches {
			if len(m) < 4 {
				continue
			}
			full := strings.TrimSpace(text[m[0]:m[1]])
			target := strings.ToLower(strings.TrimSpace(text[m[2]:m[3]]))
			neg.RawTerms = appendUnique(neg.RawTerms, full)
			switch {
			case strings.Contains(target, "diy"):
				neg.NoDIY = true
			case strings.Contains(target, "国语") || strings.Contains(target, "國語") || strings.Contains(target, "国配") || strings.Contains(target, "國配"):
				neg.NoMandarin = true
			case strings.Contains(target, "粤语") || strings.Contains(target, "粵語") || strings.Contains(target, "粤配") || strings.Contains(target, "粵配"):
				neg.NoCantonese = true
			case strings.Contains(target, "特效"):
				neg.NoEffectSub = true
			case strings.Contains(target, "中字") || strings.Contains(target, "中文") || strings.Contains(target, "简繁") || strings.Contains(target, "字幕"):
				neg.NoChineseSub = true
			case strings.Contains(target, "全景声") || strings.Contains(target, "全景聲") || target == "atmos" || strings.Contains(target, "atmos"):
				neg.NoAtmos = true
			case strings.Contains(target, "杜比") || target == "dv" || target == "dovi" || strings.Contains(target, "vision"):
				neg.NoDV = true
			case strings.HasPrefix(target, "hdr"):
				neg.NoHDR = true
			case target == "remux":
				neg.NoRemux = true
			}
		}
	}
	if strings.ContainsAny(text, "/,&") || strings.Contains(text, "、") || strings.Contains(text, "，") || strings.Contains(text, "与") || strings.Contains(text, "和") {
		scanChainedNegation(text, neg)
	}
}

// looksLikeHTMLSubtitle 极速零分配判断副标题是否为 RSS HTML 富文本正文（如 DMHY/Nyaa 详情 HTML）。
func looksLikeHTMLSubtitle(s string) bool {
	if strings.IndexByte(s, '<') < 0 {
		return false
	}
	// 仅扫前 512 字节即可 100% 识别 HTML 富文本，避免超长文本开销
	scan := s
	if len(scan) > 512 {
		scan = scan[:512]
	}
	return containsFoldASCII(scan, "<p") ||
		containsFoldASCII(scan, "<div") ||
		containsFoldASCII(scan, "<span") ||
		containsFoldASCII(scan, "<a ") ||
		containsFoldASCII(scan, "<img") ||
		containsFoldASCII(scan, "<br") ||
		containsFoldASCII(scan, "<hr") ||
		containsFoldASCII(scan, "<strong") ||
		containsFoldASCII(scan, "<table")
}

var reChainedNegSlash = regexp.MustCompile(
	`(?i)(?:不含|没有|沒有|无|無|非)\s*([国國粤粵][语語配]|中字|字幕|特效|DIY|杜比|DV|HDR)\s*[/、,，&与和]\s*([国國粤粵][语語配]|中字|字幕|特效|DIY|杜比|DV|HDR)`,
)

func scanChainedNegation(text string, neg *domain.NegatedFeatures) {
	for _, m := range reChainedNegSlash.FindAllStringSubmatch(text, -1) {
		if len(m) < 3 {
			continue
		}
		for _, tok := range m[1:3] {
			low := strings.ToLower(tok)
			switch {
			case strings.Contains(low, "diy"):
				neg.NoDIY = true
			case strings.Contains(low, "国") || strings.Contains(low, "國"):
				neg.NoMandarin = true
			case strings.Contains(low, "粤") || strings.Contains(low, "粵"):
				neg.NoCantonese = true
			case strings.Contains(low, "特效"):
				neg.NoEffectSub = true
			case strings.Contains(low, "中字") || strings.Contains(low, "字幕"):
				neg.NoChineseSub = true
			case strings.Contains(low, "杜比") || low == "dv":
				neg.NoDV = true
			case strings.HasPrefix(low, "hdr"):
				neg.NoHDR = true
			}
		}
	}
}

var (
	descInfoCutoffAC = newACAutomaton(buildHintPatterns([]string{
		"剧情", "劇情", "类型", "類型", "类别", "類別", "主演", "演员", "演員", "导演", "導演",
		"编剧", "編劇", "简介", "簡介", "备注", "備註", "豆瓣", "上映", "首播",
		"官组招人", "官組招人", "转发求种", "轉發求種", "招募",
	}), false)
	tagInfoCutoffAC = newACAutomaton(buildHintPatterns([]string{
		"剧情", "劇情", "简介", "簡介", "备注", "備註",
		"官组招人", "官組招人", "转发求种", "轉發求種", "招募",
	}), false)
	descNoiseAC = newACAutomaton(buildHintPatterns([]string{
		"预计", "預計", "计划", "計劃", "每周", "每週", "将于", "將於", "下周", "下週",
		"预告", "預告", "另见", "另見", "另附", "附赠", "附贈", "前情", "回顾", "回顧",
		"播出进度", "更新至", "更新到", "招人", "招募",
	}), false)
)

// isolateSubtitleHeaderAndTags 返回两份隔离文本：
// - cleanSub：严格截断 类型/导演/主演/简介/备注 与噪声段（保护片名/季集零污染）；
// - tagSub：保留 导演/主演/类型 段落中的尾部字幕/音轨/杜比标签，仅截断 剧情/简介/备注/招人 长尾。
func isolateSubtitleHeaderAndTags(subtitle string) (cleanSub string, tagSub string) {
	sub := strings.TrimSpace(subtitle)
	if sub == "" {
		return "", ""
	}
	hasCutoff := descInfoCutoffAC.ContainsAny(sub)
	hasNoise := descNoiseAC.ContainsAny(sub)
	// 快速短路：绝大多数短副标题既不含 `|`/`｜`/`\n` 也不含说明长尾/噪声，零切片分配直接返回
	if !hasCutoff && !hasNoise && !strings.ContainsAny(sub, "|\n\r") && !strings.Contains(sub, "｜") {
		return sub, sub
	}
	hasTagCutoff := hasCutoff && tagInfoCutoffAC.ContainsAny(sub)
	if !strings.ContainsAny(sub, "|\n\r") && !strings.Contains(sub, "｜") {
		// 单段含截断或噪声：零 sections/kept 切片分配直出
		cSec, tSec, rescued := isolateSubtitleSection(sub, hasCutoff, hasTagCutoff, hasNoise)
		if rescued != "" {
			if cSec != "" {
				cSec = cSec + " | " + rescued
			} else {
				cSec = rescued
			}
		}
		return cSec, tSec
	}
	sections := splitSubtitleSections(sub)
	var keptClean []string
	var keptTag []string
	for _, sec := range sections {
		sec = strings.TrimSpace(sec)
		if sec == "" {
			continue
		}
		cSec, tSec, rescued := isolateSubtitleSection(sec, hasCutoff, hasTagCutoff, hasNoise)
		if tSec != "" {
			keptTag = append(keptTag, tSec)
		}
		if cSec != "" {
			keptClean = append(keptClean, cSec)
		}
		if rescued != "" {
			keptClean = append(keptClean, rescued)
		}
	}
	return strings.Join(keptClean, " | "), strings.Join(keptTag, " | ")
}

func isolateSubtitleSection(sec string, hasCutoff, hasTagCutoff, hasNoise bool) (cSec, tSec, rescued string) {
	// tagSub 分支：仅在 剧情/简介/备注/招人 处截断，保留 导演/主演/类型 后附带的标签
	tSec = sec
	if hasTagCutoff {
		if loc := reTagInfoCutoff.FindStringIndex(tSec); loc != nil {
			tSec = strings.TrimSpace(tSec[:loc[0]])
		}
	}
	if tSec != "" && hasNoise && strings.IndexByte(tSec, '/') < 0 && !strings.Contains(tSec, "[") && !strings.Contains(tSec, "中字") && !strings.Contains(tSec, "字幕") && !strings.Contains(tSec, "简繁") && !strings.Contains(tSec, "杜比") && descNoiseAC.ContainsAny(tSec) {
		tSec = ""
	}

	// cleanSub 分支：遇到类型/类别/主演/导演/简介/豆瓣等说明前缀，先在前缀处截断保护片名零污染
	cSec = sec
	var rescuedTail []string
	if hasCutoff {
		if loc := reDescInfoCutoff.FindStringIndex(cSec); loc != nil {
			matchedHead := cSec[loc[0]:loc[1]]
			tail := cSec[loc[1]:]
			cSec = strings.TrimSpace(cSec[:loc[0]])
			if reStructuredMetaCutoff.MatchString(matchedHead) && tail != "" {
				if tloc := reTagInfoCutoff.FindStringIndex(tail); tloc != nil {
					tail = tail[:tloc[0]]
				}
				for _, seg := range strings.Split(tail, "/") {
					seg = strings.TrimSpace(strings.Trim(seg, "[]【】()（）* "))
					if seg == "" || len([]rune(seg)) > 40 {
						continue
					}
					if descNoiseAC.ContainsAny(seg) || reNegatedSeasonEp.MatchString(seg) {
						continue
					}
					if reStructuredTailSeasonEp.MatchString(seg) {
						rescuedTail = append(rescuedTail, seg)
					}
				}
			}
		}
	}
	if cSec != "" && hasNoise && strings.IndexByte(cSec, '/') < 0 && descNoiseAC.ContainsAny(cSec) {
		cSec = ""
	}
	if len(rescuedTail) > 0 {
		rescued = strings.Join(rescuedTail, " / ")
	}
	return cSec, tSec, rescued
}

func splitSubtitleSections(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return r == '|' || r == '｜' || r == '\n' || r == '\r'
	})
}

func appendUnique(slice []string, item string) []string {
	for _, x := range slice {
		if x == item {
			return slice
		}
	}
	return append(slice, item)
}
