package metainfo

import (
	"regexp"
	"sort"
	"strings"
	"sync"
)

// builtinReleaseGroups 完整内置 50+ PT 站群与动漫字幕组字典（源自定义事实表）。
var builtinReleaseGroups = []string{
	// 0ff
	"FFAB", "FFWEB", "FFCD", "FFEDU", "FFEB", "FFTV",
	// audiences
	"Audies", "ADAudio", "ADEbook", "ADE", "ADMusic", "ADWeb",
	// beitai
	"BeiTai",
	// btschool
	"BtsCHOOL", "BtsHD", "BtsPAD", "BtsTV", "Zone",
	// carpt
	"CarPT",
	// chdbits
	"CHDBits", "CHDPAD", "CHDHKTV", "CHDTV", "CHDWEB", "CHD", "StBOX", "OneHD", "Lee", "xiaopie",
	// eastgame
	"iNT-TLF", "HALFC-TLF", "MiniSD-TLF", "MiniHD-TLF", "MiniFHD-TLF", "TLF",
	// gainbound
	"DGB", "GBWEB",
	// hares
	"HaresMV", "HaresTV", "HaresWeb", "Hares",
	// hdarea
	"HDApad", "HDArea", "HDATV", "EPiC",
	// hdchina
	"HDChina", "HDCTV", "HDC", "k9611", "tudou", "iHD",
	// hddolby
	"Dream", "DBTV", "HDo", "QHstudIo",
	// hdfans
	"beAstTV", "beAst",
	// hdhome
	"HDHome", "HDHPad", "HDHTV", "HDHWEB", "HDH",
	// hdpt
	"HDPTWeb", "HDPT",
	// hdsky
	"HDSky", "HDSTV", "HDSPad", "HDSWEB", "HDS", "AQLJ",
	// hdzone
	"HDZone", "HDZ",
	// hhanclub
	"HHWEB",
	// htpt
	"HTPT",
	// keepfrds
	"FRDS", "Yumi", "cXcY",
	// lemonhd
	"LeagueCD", "LeagueHD", "LeagueMV", "LeagueTV", "LeagueNF", "LeagueWEB", "LHD", "i18n", "CiNT",
	// mteam
	"MTeamTV", "MTeam", "MPAD", "MWeb",
	// ourbits
	"OurBits", "OurTV", "FLTTH", "Ao", "PbK", "MGs", "iLoveHD", "iLoveTV",
	// panda
	"Panda", "AilMWeb",
	// piggo
	"PiGoNF", "PiGoHB", "PiGoWEB",
	// pterclub
	"PTerDIY", "PTerGame", "PTerMV", "PTerTV", "PTerWEB", "PTer",
	// pthome
	"PTHAudio", "PTHeBook", "PTHmusic", "PTHome", "PTHtv", "PTHWEB", "PTH",
	// ptsbao
	"PTsbao", "OPS", "FFansAIeNcE", "FFansBD", "FFansDVD", "FFansDIY", "FFansTV", "FFansWEB", "FHDMv", "SGXT",
	// putao
	"PuTao",
	// springsunday
	"CMCTV", "CMCT",
	// sharkpt
	"SharkWEB", "SharkDIY", "SharkTV", "SharkMV", "Shark",
	// tjupt
	"TJUPT",
	// totheglory
	"TTG", "WiKi", "NGB", "DoA", "ARiN", "ExREN",
	// U2
	"U2",
	// others
	"BMDru", "BeyondHD", "BTN", "Cfandora", "CtrlHD", "CMRG", "CHORTLE",
	"DON", "EDITH", "EPSiLON", "EVO", "FLUX", "FraMeSToR", "FULLBRUTALiTY",
	"HONEyG", "HONE", "Kitsune", "MMR", "NoGroup", "NTb", "NTG", "PandaMoon",
	"playWEB", "RAWR", "SMURF", "TEPES", "TMT", "Taengoo", "TrollHD", "VARYG", "ZmWeb",
	"CiNEPHiLES", "HiDt", "FULLSiZE", "CAKES", "BYNDR", "SumVision", "ETHEL", "SAiNT", "ZdS",
	"AGSVWEB", "FROGWeb", "FROGE", "FROG", "UBits", "UBWEB", "UBTV",
	"DepWeb", "OnlyWeb", "3MWEB", "NHDWEB", "LuckAni", "CSPT", "MainFrame", "BAKED", "GodDramas", "GrassTV", "TheFarm", "PSA",
	// anime
	"ANi", "HYSUB", "KTXP", "LoliHouse", "MCE", "Nekomoe kissaten", "SweetSub", "MingY",
	"Lilith-Raws", "NC-Raws", "VCB-Studio", "SubsPlease", "Erai-raws", "Nix-Raws",
	"DBD-Raws", "GM-Team", "AI-Raws", "7³ACG", "MagicStar", "ANK-Raws",
	"SBSUB", "smzase", "OPFansMaplesnow", "Sakurato", "Haruhana", "KitaujiSub", "Studio GreenTea",
	"织梦字幕组", "枫叶字幕组", "猎户手抄部", "喵萌奶茶屋", "漫猫字幕社",
	"霜庭云花Sub", "北宇治字幕组", "氢气烤肉架", "云歌字幕组", "萌樱字幕组", "极影字幕社",
	"悠哈璃羽字幕社", "❀拨雪寻春❀", "沸羊羊制作", "沸羊羊字幕组", "桜都字幕组", "樱都字幕组",
	"银色子弹字幕组", "三明治摆烂组", "OPFans枫雪动漫", "绿茶字幕组",
}

// ReleaseGroupResult 表达双轨官组还原结果：
// Team 为归并官组名（如 "ADWeb"），Source 为保留完整压制者@官组或联合组的原始串（如 "BiVerse@ADWeb" / "LoliHouse&VCB-Studio"）。
type ReleaseGroupResult struct {
	Team   string
	Source string
}

type releaseGroupMatcher struct {
	ac           *acAutomaton
	knownSet     map[string]string // lower -> canonical
	customRegex  []*regexp.Regexp
}

var (
	defaultGroupMatcherOnce sync.Once
	defaultGroupMatcher     *releaseGroupMatcher

	customGroupCacheMu sync.RWMutex
	customGroupCache   = make(map[string]*releaseGroupMatcher)

	reAtInvalidChar = regexp.MustCompile(`[/\\:*?"<>|\s@&]`)
	reAtEncoderTech = regexp.MustCompile(
		`(?i)^(?:DIY|\d+|\d{3,4}[pi]|[248]K|\d{3,4}x\d{3,4}|UHD|FHD|QHD|HD|SD|` +
			`H\.?26[45]|x\.?26[45]|HEVC|AVC|AV1|VP9|VC-?1|MPEG-?[24]?|Xvid|DivX|` +
			`\d{1,2}bits?|Hi10P?|Ma10p|\d{2,3}fps|` +
			`AAC\d*|FLAC|AC3|EAC3|DDP\d*|DD\+\d*|DD\d*|DTS|DTSHD|DTS-?HD|MA|HR|` +
			`TrueHD|Atmos|LPCM|OPUS|Vorbis|MP3|ALAC|AV[3S]A|\dAudios?|` +
			`HDR\d*|HDR10\+|HDR10P|HDR10Plus|HDRVivid|Dolby|DolbyVision|DoVi|DV|HLG|SDR|3D|HQ|EDR|VIVID|` +
			`WEB-?DL|WEB|DL|WEBRip|Blu-?Ray|Blu|Ray|BDRip|BDRemux|BD|DVD|DVDRip|HDTV|UHDTV|HDRip|REMUX|SDTV|` +
			`REPACK|PROPER|RERIP|UNCUT|UNRATED|EXTENDED|INTERNAL|COMPLETE|LIMITED|` +
			`MKV|MP4|AVI|TS|ISO|ASS|SRT|PGS|SUP|` +
			`CHS|CHT|SC|TC|GB|BIG5|JPSC|JPTC|JPN|ENG)$`,
	)
	reAtCompoundTechPrefix = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:WEB|Blu|DTS|H|x)[-._]$`)
	rePartAfterGroup       = regexp.MustCompile(`(?i)^-(?:Part|CD|Disc|DVD)(?:\d+|[ABC]|I{1,3})(?:[^A-Za-z0-9]|$)`)
	reVersionAfterGroup    = regexp.MustCompile(`(?i)^-(?:v\d+|fix|(?:Part|CD|Disc|DVD)(?:\d+|[ABC]|I{1,3}))(?:[^A-Za-z0-9]|$)`)
	reTailGroup            = regexp.MustCompile(`-([A-Za-z0-9_@#.\p{Han}&]+)(?:\.[A-Za-z0-9]{2,4})?$`)
)

func getReleaseGroupMatcher(customGroups []string) *releaseGroupMatcher {
	if len(customGroups) == 0 {
		defaultGroupMatcherOnce.Do(func() {
			defaultGroupMatcher = buildReleaseGroupMatcher(nil)
		})
		return defaultGroupMatcher
	}
	key := strings.Join(customGroups, "\x00")
	customGroupCacheMu.RLock()
	if m, ok := customGroupCache[key]; ok {
		customGroupCacheMu.RUnlock()
		return m
	}
	customGroupCacheMu.RUnlock()

	m := buildReleaseGroupMatcher(customGroups)
	customGroupCacheMu.Lock()
	if len(customGroupCache) > 64 {
		clear(customGroupCache)
	}
	customGroupCache[key] = m
	customGroupCacheMu.Unlock()
	return m
}

func buildReleaseGroupMatcher(customGroups []string) *releaseGroupMatcher {
	knownSet := make(map[string]string, len(builtinReleaseGroups)+len(customGroups))
	pats := make([]acPattern, 0, len(builtinReleaseGroups)+len(customGroups))
	var customRe []*regexp.Regexp

	addLiteral := func(g string) {
		g = strings.TrimSpace(g)
		if g == "" {
			return
		}
		low := strings.ToLower(g)
		if _, ok := knownSet[low]; ok {
			return
		}
		knownSet[low] = g
		pats = append(pats, acPattern{Pattern: g, ID: len(pats) + 1, Tag: g})
	}

	for _, g := range builtinReleaseGroups {
		addLiteral(g)
	}
	for _, cg := range customGroups {
		cg = strings.TrimSpace(cg)
		if cg == "" || strings.HasPrefix(cg, "#") {
			continue
		}
		if strings.ContainsAny(cg, `()[]{}*+?|^$\`) {
			if re, err := regexp.Compile("(?i)(?:" + cg + ")"); err == nil {
				customRe = append(customRe, re)
				continue
			}
		}
		addLiteral(cg)
	}

	return &releaseGroupMatcher{
		ac:          newACAutomaton(pats, true),
		knownSet:    knownSet,
		customRegex: customRe,
	}
}

func isGroupLeftDelim(s string, pos int) bool {
	if pos <= 0 {
		return false
	}
	prev := s[pos-1]
	if prev == '-' || prev == '@' || prev == '[' || prev == '&' {
		return true
	}
	// 处理多字节左定界符 ￡ / 【
	if pos >= 2 && strings.HasSuffix(s[:pos], "￡") {
		return true
	}
	if pos >= 3 && strings.HasSuffix(s[:pos], "【") {
		return true
	}
	return false
}

func isGroupRightDelim(s string, pos int) bool {
	if pos >= len(s) {
		return true
	}
	ch := s[pos]
	if ch == '@' || ch == '.' || ch == ' ' || ch == '\t' || ch == ']' || ch == '[' || ch == '&' || ch == ')' {
		return true
	}
	if strings.HasPrefix(s[pos:], "】") || strings.HasPrefix(s[pos:], "）") {
		return true
	}
	if ch == '-' && rePartAfterGroup.MatchString(s[pos:]) {
		return true
	}
	return false
}

// Match 在标题中精确匹配官组并完成 压制者@官组 与 A&B 联合组双轨还原。
func (m *releaseGroupMatcher) Match(title string) ReleaseGroupResult {
	if title == "" {
		return ReleaseGroupResult{}
	}
	// 零分配栈缓冲收集所有合法定界命中，95%+ 种子仅 0~1 个命中，直接免排序/免堆分配！
	type spanHit struct {
		start int
		end   int
		text  string
	}
	var validBuf [8]spanHit
	valid := validBuf[:0]
	// 内联 AC 遍历避免闭包捕获 validBuf 导致栈逃逸堆分配
	if ac := m.ac; ac != nil && len(ac.trans) > 1 {
		trans := ac.trans
		outputs := ac.outputs
		cur := int32(0)
		for i := 0; i < len(title); i++ {
			cur = trans[cur][title[i]]
			if outs := outputs[cur]; len(outs) > 0 {
				end := i + 1
				for _, out := range outs {
					start := end - out.length
					if isGroupLeftDelim(title, start) && isGroupRightDelim(title, end) {
						valid = append(valid, spanHit{
							start: start,
							end:   end,
							text:  title[start:end],
						})
					}
				}
			}
		}
	}
	for _, cre := range m.customRegex {
		for _, loc := range cre.FindAllStringIndex(title, -1) {
			if isGroupLeftDelim(title, loc[0]) && isGroupRightDelim(title, loc[1]) {
				valid = append(valid, spanHit{
					start: loc[0],
					end:   loc[1],
					text:  title[loc[0]:loc[1]],
				})
			}
		}
	}
	if len(valid) == 0 {
		return ReleaseGroupResult{}
	}

	var team string
	if len(valid) == 1 {
		team = valid[0].text
	} else {
		// 原地插入排序（len(valid) 通常 2~4），严禁 sort.Slice 闭包捕获 valid 导致 validBuf 栈逃逸堆分配！
		for i := 1; i < len(valid); i++ {
			cur := valid[i]
			curLen := cur.end - cur.start
			j := i - 1
			for j >= 0 {
				prev := valid[j]
				prevLen := prev.end - prev.start
				if prev.start < cur.start || (prev.start == cur.start && prevLen >= curLen) {
					break
				}
				valid[j+1] = valid[j]
				j--
			}
			valid[j+1] = cur
		}

		var filteredBuf [8]spanHit
		filtered := filteredBuf[:0]
		for _, h := range valid {
			overlapped := false
			for _, prev := range filtered {
				if h.start < prev.end && h.end > prev.start {
					overlapped = true
					break
				}
			}
			if !overlapped {
				filtered = append(filtered, h)
			}
		}

		if len(filtered) == 1 {
			team = filtered[0].text
		} else {
			// 仅在紧邻 `&` 或 `@` 时拼接联合/子组；若两个命中相隔较远（如片名 `Bruce-Lee` 与末尾 `-WiKi`），
			// 严禁误拼为 `Lee@WiKi`！此时保留最靠后的有效组（如 `-WiKi`）所在紧邻簇。
			type groupCluster struct {
				hits []spanHit
			}
			var clusters []groupCluster
			for _, h := range filtered {
				if len(clusters) > 0 {
					lastC := &clusters[len(clusters)-1]
					prev := lastC.hits[len(lastC.hits)-1]
					between := strings.TrimSpace(title[prev.end:h.start])
					if between == "&" || between == "@" {
						lastC.hits = append(lastC.hits, h)
						continue
					}
				}
				clusters = append(clusters, groupCluster{hits: []spanHit{h}})
			}
			chosen := clusters[len(clusters)-1].hits
			// 若以 `[组名]` 开头且末尾没有紧贴尾部 `-Group` 簇（例如 `[LoliHouse] ...` 中间片名偶含短词），优先取首簇
			if len(clusters) > 1 && (strings.HasPrefix(strings.TrimSpace(title), "[") || strings.HasPrefix(strings.TrimSpace(title), "【")) {
				firstEnd := clusters[0].hits[len(clusters[0].hits)-1].end
				lastStart := clusters[len(clusters)-1].hits[0].start
				if firstEnd <= 40 && lastStart < len(title)-24 {
					chosen = clusters[0].hits
				}
			}

			if len(chosen) == 1 {
				team = chosen[0].text
			} else {
				seen := make(map[string]struct{}, len(chosen))
				var teamBuf strings.Builder
				prevEnd := -1
				for _, h := range chosen {
					key := strings.ToLower(h.text)
					if _, dup := seen[key]; dup {
						continue
					}
					if teamBuf.Len() > 0 {
						between := strings.TrimSpace(title[prevEnd:h.start])
						if between == "&" || between == "@" {
							teamBuf.WriteString(between)
						} else {
							teamBuf.WriteByte('@')
						}
					}
					teamBuf.WriteString(h.text)
					prevEnd = h.end
					seen[key] = struct{}{}
				}
				team = teamBuf.String()
			}
		}
	}
	source := team

	// 优先检查联合组 A&B（仅当标题中确实含 `&` 时扫描，免无效调用）
	if strings.IndexByte(title, '&') >= 0 {
		if joint := extractOriginalJointGroup(title, team); joint != "" {
			team = joint
			source = joint
		}
	}
	// 检查 压制者@官组 双轨还原（仅当标题中确实含 `@` 时扫描）
	if strings.IndexByte(title, '@') >= 0 {
		if atGrp := extractOriginalAtGroup(title, team); atGrp != "" {
			source = atGrp
		}
	}
	return ReleaseGroupResult{
		Team:   team,
		Source: source,
	}
}

func isValidAtEncoder(encoder string, prefixCtx string) bool {
	cleaned := strings.TrimSpace(encoder)
	if cleaned == "" || reAtInvalidChar.MatchString(cleaned) {
		return false
	}
	if reAtEncoderTech.MatchString(cleaned) {
		return false
	}
	if prefixCtx != "" && reAtCompoundTechPrefix.MatchString(prefixCtx) {
		return false
	}
	return true
}

// extractOriginalAtGroup 从标题提取紧邻在已知官组左侧的 <encoder>@<group> 原始串。
func extractOriginalAtGroup(title, resourceTeam string) string {
	if title == "" || resourceTeam == "" || !strings.Contains(title, "@") {
		return ""
	}
	rawMembers := strings.FieldsFunc(resourceTeam, func(r rune) bool { return r == '@' || r == '&' })
	if len(rawMembers) == 0 {
		return ""
	}
	sort.Slice(rawMembers, func(i, j int) bool { return len(rawMembers[i]) > len(rawMembers[j]) })
	hyphenSuffixes := make(map[string]struct{})
	for _, mb := range rawMembers {
		if idx := strings.LastIndex(mb, "-"); idx >= 0 {
			hyphenSuffixes[strings.ToLower(mb[idx+1:])] = struct{}{}
		}
	}

	best := ""
	for i := 0; i < len(title); i++ {
		if title[i] != '@' {
			continue
		}
		// 匹配右侧已知官组
		rest := title[i+1:]
		matchedGroup := ""
		for _, mb := range rawMembers {
			if len(rest) >= len(mb) && strings.EqualFold(rest[:len(mb)], mb) {
				afterPos := i + 1 + len(mb)
				if afterPos == len(title) || isGroupRightDelim(title, afterPos) || (title[afterPos] == '-' && reVersionAfterGroup.MatchString(title[afterPos:])) {
					matchedGroup = title[i+1 : afterPos]
					break
				}
			}
		}
		if matchedGroup == "" {
			continue
		}

		// 向左扫描压制者名称
		j := i
		for j > 0 {
			b := title[j-1]
			if b == '-' || b == '.' || b == ' ' || b == '\t' || b == '[' || b == '(' || b == '&' {
				break
			}
			if j >= 2 && strings.HasSuffix(title[:j], "￡") {
				break
			}
			if j >= 3 && (strings.HasSuffix(title[:j], "【") || strings.HasSuffix(title[:j], "（")) {
				break
			}
			j--
		}
		encoder := title[j:i]
		prefixCtx := title[:j]
		if _, isHyphenTail := hyphenSuffixes[strings.ToLower(encoder)]; isHyphenTail {
			// 避免将 A&B-C@Group 截断为 C@Group
			lastSpace := strings.LastIndexAny(prefixCtx, " [【(")
			head := prefixCtx[lastSpace+1:]
			if strings.Contains(head, "&") {
				continue
			}
		}
		if !isValidAtEncoder(encoder, prefixCtx) {
			continue
		}
		if strings.EqualFold(encoder, matchedGroup) {
			continue
		}
		best = encoder + "@" + matchedGroup
	}
	return best
}

// extractOriginalJointGroup 验证标题中的联合组标签（如 [银色子弹字幕组&VCB-Studio] / [LoliHouse&VCB-Studio]），保留完整 & 原始名。
func extractOriginalJointGroup(title, resourceTeam string) string {
	if title == "" || resourceTeam == "" || !strings.Contains(title, "&") {
		return ""
	}
	knownMembers := make(map[string]struct{})
	for _, g := range strings.FieldsFunc(resourceTeam, func(r rune) bool { return r == '@' || r == '&' }) {
		g = strings.TrimSpace(g)
		if g != "" {
			knownMembers[strings.ToLower(g)] = struct{}{}
		}
	}
	// 查找包含 & 且被方括号包围或位于尾部 `-` 后的联合标签
	for i := 0; i < len(title); i++ {
		if title[i] == '[' || strings.HasPrefix(title[i:], "【") {
			openLen := 1
			closeSym := "]"
			if strings.HasPrefix(title[i:], "【") {
				openLen = len("【")
				closeSym = "】"
			}
			end := strings.Index(title[i+openLen:], closeSym)
			if end <= 0 {
				continue
			}
			inner := strings.TrimSpace(title[i+openLen : i+openLen+end])
			if !strings.Contains(inner, "&") {
				continue
			}
			parts := strings.Split(inner, "&")
			hasKnown := false
			for _, p := range parts {
				if _, ok := knownMembers[strings.ToLower(strings.TrimSpace(p))]; ok {
					hasKnown = true
					break
				}
			}
			if hasKnown && len(parts) <= 4 {
				return inner
			}
		}
	}
	return ""
}
