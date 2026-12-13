package metainfo

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// BracketNode 表示 Stage 1 扫描出的单个括号/定界符节点（无损，带精确字节与 rune 偏移）。
type BracketNode struct {
	OpenRune   rune
	CloseRune  rune
	StartByte  int
	EndByte    int
	StartRune  int
	EndRune    int
	Inner      string
	Depth      int
	IsTopLevel bool
	Children   []BracketNode
}

// LexSegment 表示顶层被括号切分出的纯文本片段。
type LexSegment struct {
	StartByte int
	EndByte   int
	StartRune int
	EndRune   int
	Text      string
}

// LexTree 是 Stage 1 零回溯词法扫描器的无损输出。
type LexTree struct {
	Raw          string
	DirChain     []string
	FileStem     string
	FileExt      string
	IsFile       bool
	Nodes        []BracketNode // 顶层括号节点（按出现顺序）
	Segments     []LexSegment  // 括号外顶层文本片段
	StaticTokens []domain.DialectToken
}

var mediaFileExtensions = map[string]struct{}{
	".mkv": {}, ".mp4": {}, ".ts": {}, ".m2ts": {}, ".avi": {}, ".mov": {},
	".wmv": {}, ".flv": {}, ".webm": {}, ".strm": {}, ".iso": {}, ".rmvb": {},
	".mpg": {}, ".mpeg": {}, ".vob": {}, ".ogm": {}, ".m4v": {}, ".3gp": {},
	".ass": {}, ".srt": {}, ".ssa": {}, ".sup": {}, ".vtt": {}, ".sub": {}, ".idx": {},
	".nfo": {}, ".flac": {}, ".mka": {},
}

var subtitleFileExtensions = map[string]struct{}{
	".ass": {}, ".srt": {}, ".ssa": {}, ".sup": {}, ".vtt": {}, ".sub": {}, ".idx": {},
}

var subtitleLangTailTokens = map[string]struct{}{
	"chs": {}, "cht": {}, "sc": {}, "tc": {}, "chi": {}, "zho": {}, "zh": {},
	"zh-hans": {}, "zh-hant": {}, "zh-cn": {}, "zh-tw": {}, "zh-hk": {}, "zh-sg": {},
	"zh_hans": {}, "zh_hant": {}, "zh_cn": {}, "zh_tw": {}, "zh_hk": {}, "zh_sg": {},
	"en": {}, "en-us": {}, "en-gb": {}, "en_us": {}, "en_gb": {}, "eng": {},
	"ja": {}, "jpn": {}, "ko": {}, "kor": {}, "forced": {}, "default": {}, "sdh": {},
	"chs&eng": {}, "cht&eng": {}, "chs-eng": {}, "cht-eng": {}, "jpsc": {}, "jptc": {},
}

// ScanLexTree 执行 Stage 1 零回溯状态机一遍扫描：
// 拆解路径 DirChain + 扩展名，构建括号 AST，并用静态 Aho-Corasick 词典一次标注已知技术/平台/标签 Token。
func ScanLexTree(raw string, dirChain []string, isFile bool) LexTree {
	return scanLexTree(raw, dirChain, isFile, true)
}

func scanLexTree(raw string, dirChain []string, isFile bool, withStaticTokens bool) LexTree {
	var dirsCopy []string
	if len(dirChain) > 0 {
		dirsCopy = append([]string(nil), dirChain...)
	}
	tree := LexTree{
		Raw:      raw,
		DirChain: dirsCopy,
		IsFile:   isFile,
	}

	work := strings.TrimSpace(stripZeroWidthChars(raw))
	// 若输入自带路径分隔符（且不是带斜杠的多语动漫片名如 "中 / 英"），提取 DirChain 与 FileName
	if looksLikeFilePath(work) {
		slash := work
		if strings.IndexByte(slash, '\\') >= 0 {
			slash = strings.ReplaceAll(slash, `\`, "/")
		}
		trailingSlash := strings.HasSuffix(slash, "/")
		slash = strings.TrimRight(slash, "/")
		// 统计 `/` 数量一次预分配 DirChain，避免 strings.Split + 二次 append 分配
		nSlash := strings.Count(slash, "/")
		needDirs := len(tree.DirChain) == 0
		var dirs []string
		if needDirs && (trailingSlash || nSlash > 0) {
			capDirs := nSlash
			if trailingSlash {
				capDirs = nSlash + 1
			}
			dirs = make([]string, 0, capDirs)
		}
		start := 0
		lastSeg := ""
		for i := 0; i <= len(slash); i++ {
			if i == len(slash) || slash[i] == '/' {
				seg := strings.TrimSpace(slash[start:i])
				if i == len(slash) && !trailingSlash {
					lastSeg = slash[start:i]
				} else if needDirs && seg != "" {
					dirs = append(dirs, seg)
				}
				start = i + 1
			}
		}
		if needDirs && len(dirs) > 0 {
			tree.DirChain = dirs
		}
		if trailingSlash {
			work = ""
		} else {
			work = lastSeg
			tree.IsFile = true
		}
	}

	// 零分配检测并剥离媒体/字幕扩展名（保留原始 stem）
	if stem, ext, isSub, ok := splitMediaExtFast(work); ok {
		tree.FileExt = ext
		if isSub {
			stem = stripSubtitleLangTail(stem)
		}
		tree.FileStem = stem
		tree.IsFile = true
		work = stem
	}
	if tree.FileStem == "" {
		tree.FileStem = work
	}

	// 括号层级一遍状态机扫描（无递归栈溢出风险，严格记录 byte + rune 偏移）
	parseBracketsLinear(work, &tree)

	if withStaticTokens {
		// 用静态 Aho-Corasick 自动机一次标注已知词元
		tree.StaticTokens = scanStaticTokens(work)
	}
	return tree
}

func looksLikeFilePath(s string) bool {
	if s == "" {
		return false
	}
	// 最常见快路径：99% 种子/字幕标题不含路径分隔符，O(1) 短路
	hasSlash := strings.IndexByte(s, '/') >= 0
	hasBackslash := strings.IndexByte(s, '\\') >= 0
	if !hasSlash && !hasBackslash {
		return false
	}
	// 以 `/` 开头的绝对路径直接判定为路径；反斜杠需区分真 Windows 路径（盘符/UNC/目录关键词/文件结尾）与 `[Group] CN\JP\EN` 多语分隔符
	if s[0] == '/' {
		return true
	}
	if hasBackslash {
		if (len(s) >= 3 && ((s[0] >= 'A' && s[0] <= 'Z') || (s[0] >= 'a' && s[0] <= 'z')) && s[1] == ':' && s[2] == '\\') ||
			strings.HasPrefix(s, `\\`) ||
			containsFoldASCII(s, `\season `) || containsFoldASCII(s, `\bdmv\`) || containsFoldASCII(s, `\video_ts\`) {
			return true
		}
		if s[0] != '[' && !strings.HasPrefix(s, "【") {
			return true
		}
	}
	// 区分 "中文名 / English" 或 "简/繁" 与真实路径 "Anime/日番/Title (2026)/Season 01/file.mkv"
	if strings.Contains(s, " / ") {
		// 若首段明显是媒体库目录或末尾含 Season xx / 扩展名，则仍是路径
		if strings.Contains(s, "/Season ") || strings.Contains(s, "/BDMV/") || strings.Contains(s, "/VIDEO_TS/") {
			return true
		}
		if _, _, _, ok := splitMediaExtFast(s); ok && strings.Count(s, "/") >= 2 {
			lastSlash := strings.LastIndexByte(s, '/')
			if lastSlash > 0 {
				parent := s[:lastSlash]
				firstSlash := strings.IndexByte(s, '/')
				if strings.Contains(parent, "{tmdb") || strings.Contains(parent, "Season") || (firstSlash > 0 && strings.IndexByte(s[:firstSlash], ' ') < 0) {
					return true
				}
			}
		}
		return false
	}
	// 无空格斜杠：零分配检查末尾扩展名或目录关键词
	lastSlash := strings.LastIndexByte(s, '/')
	if lastSlash > 0 {
		last := s[lastSlash+1:]
		if _, _, _, ok := splitMediaExtFast(last); ok {
			if s[0] != '[' && !strings.HasPrefix(s, "【") {
				return true
			}
		}
		parent := s[:lastSlash]
		if containsFoldASCII(parent, "season ") || containsFoldASCII(parent, "bdmv") ||
			containsFoldASCII(parent, "video_ts") || containsFoldASCII(parent, "stream") ||
			strings.Contains(parent, "{tmdb") || strings.Contains(parent, "[tmdbid") {
			return true
		}
	}
	return false
}

// splitMediaExtFast 零分配从文件名尾部识别媒体/字幕扩展名（替代 path.Ext + strings.ToLower + map）。
func splitMediaExtFast(work string) (stem, ext string, isSub, ok bool) {
	n := len(work)
	if n < 3 {
		return "", "", false, false
	}
	// 最长扩展名为 5 字节（.strm / .m2ts / .webm / .rmvb / .mpeg / .flac）
	minDot := n - 6
	if minDot < 0 {
		minDot = 0
	}
	dot := -1
	for i := n - 1; i >= minDot; i-- {
		if work[i] == '.' {
			dot = i
			break
		}
		if work[i] == '/' || work[i] == ' ' {
			return "", "", false, false
		}
	}
	if dot < 0 || dot == n-1 {
		return "", "", false, false
	}
	var buf [6]byte
	extLen := n - dot
	for i := 0; i < extLen; i++ {
		buf[i] = asciiLowerByte(work[dot+i])
	}
	switch string(buf[:extLen]) {
	case ".mkv", ".mp4", ".ts", ".m2ts", ".avi", ".mov", ".wmv", ".flv", ".webm",
		".strm", ".iso", ".rmvb", ".mpg", ".mpeg", ".vob", ".ogm", ".m4v", ".3gp",
		".nfo", ".flac", ".mka":
		return work[:dot], work[dot:], false, true
	case ".ass", ".srt", ".ssa", ".sup", ".vtt", ".sub", ".idx":
		return work[:dot], work[dot:], true, true
	default:
		return "", "", false, false
	}
}

func stripSubtitleLangTail(stem string) string {
	cur := stem
	for {
		dot := strings.LastIndexByte(cur, '.')
		if dot <= 0 {
			break
		}
		tok := strings.ToLower(cur[dot+1:])
		if _, ok := subtitleLangTailTokens[tok]; ok {
			cur = cur[:dot]
			continue
		}
		break
	}
	return cur
}

func matchingCloseBracket(open rune) (rune, bool) {
	switch open {
	case '[':
		return ']', true
	case '【':
		return '】', true
	case '(':
		return ')', true
	case '（':
		return '）', true
	case '{':
		return '}', true
	case '★':
		return '★', true
	default:
		return 0, false
	}
}

func altMatchingCloseBracket(open rune) (rune, bool) {
	switch open {
	case '[':
		return '】', true
	case '【':
		return ']', true
	case '(':
		return '）', true
	case '（':
		return ')', true
	default:
		return 0, false
	}
}

func parseBracketsLinear(text string, tree *LexTree) {
	if text == "" {
		return
	}
	// 绝大多数非动漫 0day 标题与纯中文标题都不含括号定界符，快速扫描并跳过完整括号状态机
	hasASCII := true
	hasBracket := false
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c < 0x80 {
			if c == '[' || c == '(' || c == '{' {
				hasBracket = true
				break
			}
			continue
		}
		hasASCII = false
		// 检测中文括号 `（` EFBCA8, `【` E38090, `★` E29885
		if i+2 < len(text) {
			b1, b2 := text[i+1], text[i+2]
			if (c == 0xEF && b1 == 0xBC && b2 == 0x88) ||
				(c == 0xE3 && b1 == 0x80 && b2 == 0x90) ||
				(c == 0xE2 && b1 == 0x98 && b2 == 0x85) {
				hasBracket = true
				break
			}
		}
	}
	if !hasBracket {
		if strings.TrimSpace(text) != "" {
			endRune := len(text)
			if !hasASCII {
				endRune = utf8.RuneCountInString(text)
			}
			tree.Segments = []LexSegment{{
				StartByte: 0,
				EndByte:   len(text),
				StartRune: 0,
				EndRune:   endRune,
				Text:      text,
			}}
		}
		return
	}

	type frame struct {
		open      rune
		wantClose rune
		startByte int
		startRune int
		innerByte int
		children  []BracketNode
	}

	var stackBuf [8]frame
	stack := stackBuf[:0]
	var localNodes [12]BracketNode
	nNodes := 0
	var extraNodes []BracketNode
	var localSegs [8]LexSegment
	nSegs := 0
	var extraSegs []LexSegment
	segStartByte := 0
	segStartRune := 0
	runeIdx := 0

	appendSeg := func(seg LexSegment) {
		if extraSegs != nil {
			extraSegs = append(extraSegs, seg)
			return
		}
		if nSegs < len(localSegs) {
			localSegs[nSegs] = seg
			nSegs++
			return
		}
		extraSegs = make([]LexSegment, nSegs+1, nSegs*2)
		copy(extraSegs, localSegs[:nSegs])
		extraSegs[nSegs] = seg
	}

	flushSeg := func(endByte, endRune int) {
		if endByte > segStartByte {
			segText := text[segStartByte:endByte]
			if strings.TrimSpace(segText) != "" {
				appendSeg(LexSegment{
					StartByte: segStartByte,
					EndByte:   endByte,
					StartRune: segStartRune,
					EndRune:   endRune,
					Text:      segText,
				})
			}
		}
	}

	for byteIdx := 0; byteIdx < len(text); {
		var r rune
		var rLen int
		b := text[byteIdx]
		if b < 0x80 {
			r = rune(b)
			rLen = 1
		} else {
			r, rLen = utf8.DecodeRuneInString(text[byteIdx:])
		}
		// 检查是否闭合栈顶
		if len(stack) > 0 && r == stack[len(stack)-1].wantClose {
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			node := BracketNode{
				OpenRune:   top.open,
				CloseRune:  r,
				StartByte:  top.startByte,
				EndByte:    byteIdx + rLen,
				StartRune:  top.startRune,
				EndRune:    runeIdx + 1,
				Inner:      text[top.innerByte:byteIdx],
				Depth:      len(stack),
				IsTopLevel: len(stack) == 0,
				Children:   top.children,
			}
			if len(stack) == 0 {
				if extraNodes != nil {
					extraNodes = append(extraNodes, node)
				} else if nNodes < len(localNodes) {
					localNodes[nNodes] = node
					nNodes++
				} else {
					extraNodes = make([]BracketNode, nNodes+1, nNodes*2)
					copy(extraNodes, localNodes[:nNodes])
					extraNodes[nNodes] = node
				}
				segStartByte = byteIdx + rLen
				segStartRune = runeIdx + 1
			} else {
				stack[len(stack)-1].children = append(stack[len(stack)-1].children, node)
			}
			byteIdx += rLen
			runeIdx++
			continue
		}

		// 检查是否打开新括号（ASCII 先短路常见非括号字符，对 ★ 仅当后续存在配对 ★ 才视为括号）
		if closeR, isOpen := matchingCloseBracket(r); isOpen {
			if r == '★' && !strings.ContainsRune(text[byteIdx+rLen:], '★') {
				byteIdx += rLen
				runeIdx++
				continue
			}
			// 检查闭合字符是否在后续存在，避免孤立的 `(` 吞掉整个标题；
			// 若精确闭合符不存在，兼容混打全半角同族闭合符（如 `[dongdongdong】` 或 `【xxx]`）。
			if !strings.ContainsRune(text[byteIdx+rLen:], closeR) {
				if altClose, okAlt := altMatchingCloseBracket(r); okAlt && strings.ContainsRune(text[byteIdx+rLen:], altClose) {
					closeR = altClose
				} else {
					byteIdx += rLen
					runeIdx++
					continue
				}
			}
			if len(stack) == 0 {
				flushSeg(byteIdx, runeIdx)
			}
			stack = append(stack, frame{
				open:      r,
				wantClose: closeR,
				startByte: byteIdx,
				startRune: runeIdx,
				innerByte: byteIdx + rLen,
			})
		}
		byteIdx += rLen
		runeIdx++
	}

	// 若栈中残留未闭合符号，退回作为顶层段
	if len(stack) > 0 {
		segStartByte = stack[0].startByte
		segStartRune = stack[0].startRune
	}
	flushSeg(len(text), runeIdx)

	if extraNodes != nil {
		tree.Nodes = extraNodes
	} else if nNodes > 0 {
		outNodes := make([]BracketNode, nNodes)
		copy(outNodes, localNodes[:nNodes])
		tree.Nodes = outNodes
	}
	if extraSegs != nil {
		tree.Segments = extraSegs
	} else if nSegs > 0 {
		outSegs := make([]LexSegment, nSegs)
		copy(outSegs, localSegs[:nSegs])
		tree.Segments = outSegs
	}
}

// =========================================================================
// 静态词典自动机（Aho-Corasick）：一次性 O(N) 标注静态已知词元
// =========================================================================

type staticDictEntry struct {
	raw        string
	kind       domain.TokenKind
	normalized string
	needASCIIB bool // 是否需要 ASCII 词边界
}

var (
	staticDictEntries []staticDictEntry
	staticDictAC      *acAutomaton
)

func init() {
	entries := []staticDictEntry{
		// 分辨率
		{"4320p", domain.TokenResolution, "4320p", true},
		{"2160p", domain.TokenResolution, "2160p", true},
		{"2160i", domain.TokenResolution, "2160p", true},
		{"1440p", domain.TokenResolution, "1440p", true},
		{"1080p", domain.TokenResolution, "1080p", true},
		{"1080i", domain.TokenResolution, "1080i", true},
		{"720p", domain.TokenResolution, "720p", true},
		{"720i", domain.TokenResolution, "720i", true},
		{"576p", domain.TokenResolution, "576p", true},
		{"576i", domain.TokenResolution, "576i", true},
		{"480p", domain.TokenResolution, "480p", true},
		{"480i", domain.TokenResolution, "480i", true},
		{"bd2160p", domain.TokenResolution, "2160p", true},
		{"bd1080p", domain.TokenResolution, "1080p", true},
		{"bd720p", domain.TokenResolution, "720p", true},
		{"3840x2160", domain.TokenResolution, "2160p", true},
		{"1920x1080", domain.TokenResolution, "1080p", true},
		{"1280x720", domain.TokenResolution, "720p", true},
		{"8k", domain.TokenResolution, "4320p", true},
		{"4k", domain.TokenResolution, "2160p", true},

		// 片源
		{"uhd bluray", domain.TokenSource, "UHD BluRay", true},
		{"uhd blu-ray", domain.TokenSource, "UHD BluRay", true},
		{"blu-ray", domain.TokenSource, "BluRay", true},
		{"bluray", domain.TokenSource, "BluRay", true},
		{"bdremux", domain.TokenSource, "REMUX", true},
		{"remux", domain.TokenSource, "REMUX", true},
		{"web-dl", domain.TokenSource, "WEB-DL", true},
		{"webdl", domain.TokenSource, "WEB-DL", true},
		{"web-rip", domain.TokenSource, "WebRip", true},
		{"webrip", domain.TokenSource, "WebRip", true},
		{"bd-rip", domain.TokenSource, "BDRIP", true},
		{"uhdbdrip", domain.TokenSource, "BDRIP", true},
		{"bdrip", domain.TokenSource, "BDRIP", true},
		{"brrip", domain.TokenSource, "BDRIP", true},
		{"uhdtv", domain.TokenSource, "UHDTV", true},
		{"hdtv", domain.TokenSource, "HDTV", true},
		{"tv-rip", domain.TokenSource, "TVRip", true},
		{"tvrip", domain.TokenSource, "TVRip", true},
		{"dvdrip", domain.TokenSource, "DVDRip", true},
		{"hdrip", domain.TokenSource, "HDRip", true},
		{"hddvd", domain.TokenSource, "HDDVD", true},
		{"bdmv", domain.TokenSource, "BluRay", true},
		{"cam", domain.TokenSource, "CAM", true},
		{"ts", domain.TokenSource, "TS", true},

		// 视频编码
		{"h.265", domain.TokenVideoCodec, "H265", true},
		{"h265", domain.TokenVideoCodec, "H265", true},
		{"h.264", domain.TokenVideoCodec, "H264", true},
		{"h264", domain.TokenVideoCodec, "H264", true},
		{"x.265", domain.TokenVideoCodec, "x265", true},
		{"x265", domain.TokenVideoCodec, "x265", true},
		{"x.264", domain.TokenVideoCodec, "x264", true},
		{"x264", domain.TokenVideoCodec, "x264", true},
		{"hevc", domain.TokenVideoCodec, "HEVC", true},
		{"avc", domain.TokenVideoCodec, "AVC", true},
		{"av1", domain.TokenVideoCodec, "AV1", true},
		{"vp9", domain.TokenVideoCodec, "VP9", true},
		{"vc-1", domain.TokenVideoCodec, "VC-1", true},
		{"vc1", domain.TokenVideoCodec, "VC-1", true},
		{"mpeg-2", domain.TokenVideoCodec, "MPEG-2", true},
		{"mpeg2", domain.TokenVideoCodec, "MPEG-2", true},
		{"xvid", domain.TokenVideoCodec, "Xvid", true},
		{"divx", domain.TokenVideoCodec, "DivX", true},
		{"avs+", domain.TokenVideoCodec, "AVS+", true},
		{"avs2", domain.TokenVideoCodec, "AVS2", true},
		{"avs3", domain.TokenVideoCodec, "AVS3", true},

		// 动态范围与特效
		{"dolby vision", domain.TokenDynamic, "DV", true},
		{"dolby.vision", domain.TokenDynamic, "DV", true},
		{"dolby-vision", domain.TokenDynamic, "DV", true},
		{"dolby_vision", domain.TokenDynamic, "DV", true},
		{"dovi", domain.TokenDynamic, "DV", true},
		{"dv", domain.TokenDynamic, "DV", true},
		{"hdr10+", domain.TokenDynamic, "HDR10+", true},
		{"hdr10plus", domain.TokenDynamic, "HDR10+", true},
		{"hdr10p", domain.TokenDynamic, "HDR10+", true},
		{"hdrvivid", domain.TokenDynamic, "HDRVivid", true},
		{"hdr vivid", domain.TokenDynamic, "HDRVivid", true},
		{"hdr-vivid", domain.TokenDynamic, "HDRVivid", true},
		{"hdr.vivid", domain.TokenDynamic, "HDRVivid", true},
		{"菁彩hdr", domain.TokenDynamic, "HDRVivid", false},
		{"hdr10", domain.TokenDynamic, "HDR10", true},
		{"hdr", domain.TokenDynamic, "HDR", true},
		{"hlg", domain.TokenDynamic, "HLG", true},
		{"sdr", domain.TokenDynamic, "SDR", true},
		{"edr", domain.TokenDynamic, "EDR", true},
		{"3d", domain.TokenDynamic, "3D", true},
		{"hq", domain.TokenDynamic, "HQ", true},
		{"杜比视界", domain.TokenDynamic, "DV", false},
		{"杜比視界", domain.TokenDynamic, "DV", false},

		// 音频编码
		{"dts-hd ma", domain.TokenAudioCodec, "DTS-HD MA", true},
		{"dtshdma", domain.TokenAudioCodec, "DTS-HD MA", true},
		{"dts-hd hr", domain.TokenAudioCodec, "DTS-HD HR", true},
		{"dts-hd", domain.TokenAudioCodec, "DTS-HD", true},
		{"dts:x", domain.TokenAudioCodec, "DTS:X", true},
		{"dts-x", domain.TokenAudioCodec, "DTS:X", true},
		{"dts", domain.TokenAudioCodec, "DTS", true},
		{"truehd", domain.TokenAudioCodec, "TrueHD", true},
		{"atmos", domain.TokenAudioCodec, "Atmos", true},
		{"eac3", domain.TokenAudioCodec, "EAC3", true},
		{"e-ac-3", domain.TokenAudioCodec, "EAC3", true},
		{"ddpa", domain.TokenAudioCodec, "DDP Atmos", true},
		{"ddp", domain.TokenAudioCodec, "DDP", true},
		{"dd+", domain.TokenAudioCodec, "DD+", true},
		{"ac3", domain.TokenAudioCodec, "AC3", true},
		{"ac-3", domain.TokenAudioCodec, "AC3", true},
		{"aac", domain.TokenAudioCodec, "AAC", true},
		{"flac", domain.TokenAudioCodec, "FLAC", true},
		{"alac", domain.TokenAudioCodec, "ALAC", true},
		{"lpcm", domain.TokenAudioCodec, "LPCM", true},
		{"pcm", domain.TokenAudioCodec, "PCM", true},
		{"opus", domain.TokenAudioCodec, "OPUS", true},
		{"mp2", domain.TokenAudioCodec, "MP2", true},
		{"mp3", domain.TokenAudioCodec, "MP3", true},
		{"av3a", domain.TokenAudioCodec, "AV3A", true},
		{"avsa", domain.TokenAudioCodec, "AVSA", true},
		{"杜比全景声", domain.TokenAudioTag, "Atmos", false},

		// 字幕/音轨中文标签
		{"特效字幕", domain.TokenSubtitleTag, "特效字幕", false},
		{"特效", domain.TokenSubtitleTag, "特效字幕", false},
		{"简繁内封", domain.TokenSubtitleTag, "中字", false},
		{"简繁字幕", domain.TokenSubtitleTag, "中字", false},
		{"简繁", domain.TokenSubtitleTag, "中字", false},
		{"簡繁", domain.TokenSubtitleTag, "中字", false},
		{"简/繁", domain.TokenSubtitleTag, "中字", false},
		{"簡/繁", domain.TokenSubtitleTag, "中字", false},
		{"繁/简", domain.TokenSubtitleTag, "中字", false},
		{"繁/簡", domain.TokenSubtitleTag, "中字", false},
		{"简/英", domain.TokenSubtitleTag, "中字", false},
		{"繁/英", domain.TokenSubtitleTag, "中字", false},
		{"中/英", domain.TokenSubtitleTag, "中字", false},
		{"中/日", domain.TokenSubtitleTag, "中字", false},
		{"繁简", domain.TokenSubtitleTag, "中字", false},
		{"繁簡", domain.TokenSubtitleTag, "中字", false},
		{"简日", domain.TokenSubtitleTag, "中字", false},
		{"簡日", domain.TokenSubtitleTag, "中字", false},
		{"繁日", domain.TokenSubtitleTag, "中字", false},
		{"简英", domain.TokenSubtitleTag, "中字", false},
		{"簡英", domain.TokenSubtitleTag, "中字", false},
		{"繁英", domain.TokenSubtitleTag, "中字", false},
		{"中英", domain.TokenSubtitleTag, "中字", false},
		{"中日", domain.TokenSubtitleTag, "中字", false},
		{"简中", domain.TokenSubtitleTag, "中字", false},
		{"簡中", domain.TokenSubtitleTag, "中字", false},
		{"繁中", domain.TokenSubtitleTag, "中字", false},
		{"简体", domain.TokenSubtitleTag, "中字", false},
		{"簡體", domain.TokenSubtitleTag, "中字", false},
		{"繁体", domain.TokenSubtitleTag, "中字", false},
		{"繁體", domain.TokenSubtitleTag, "中字", false},
		{"中字", domain.TokenSubtitleTag, "中字", false},
		{"中文", domain.TokenSubtitleTag, "中字", false},
		{"双语", domain.TokenSubtitleTag, "中字", false},
		{"雙語", domain.TokenSubtitleTag, "中字", false},
		{"官译", domain.TokenSubtitleTag, "中字", false},
		{"官譯", domain.TokenSubtitleTag, "中字", false},
		{"chs", domain.TokenSubtitleTag, "中字", true},
		{"cht", domain.TokenSubtitleTag, "中字", true},
		{"jpsc", domain.TokenSubtitleTag, "中字", true},
		{"jptc", domain.TokenSubtitleTag, "中字", true},
		{"big5", domain.TokenSubtitleTag, "中字", true},
		{"gb", domain.TokenSubtitleTag, "中字", true},
		{"国语", domain.TokenAudioTag, "国语", false},
		{"國語", domain.TokenAudioTag, "国语", false},
		{"国配", domain.TokenAudioTag, "国语", false},
		{"國配", domain.TokenAudioTag, "国语", false},
		{"粤语", domain.TokenAudioTag, "粤语", false},
		{"粵語", domain.TokenAudioTag, "粤语", false},
		{"粤配", domain.TokenAudioTag, "粤语", false},
		{"粵配", domain.TokenAudioTag, "粤语", false},
	}

	staticDictEntries = entries
	pats := make([]acPattern, len(entries))
	for i, e := range entries {
		pats[i] = acPattern{Pattern: e.raw, ID: i, Tag: e.normalized}
	}
	staticDictAC = newACAutomaton(pats, true)
}

func isPureASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 0x80 {
			return false
		}
	}
	return true
}

func scanStaticTokens(text string) []domain.DialectToken {
	if text == "" {
		return nil
	}
	ascii := isPureASCII(text)
	var stackTbl [256]int
	var byteToRune []int
	var local [12]domain.DialectToken
	n := 0
	var extra []domain.DialectToken
	staticDictAC.Walk(text, func(start, end, id int) bool {
		entry := staticDictEntries[id]
		if entry.needASCIIB && !hasASCIIWordBoundary(text, start, end) {
			// 特例：紧贴写法的 DVHDR10+ / HEVC-10bit 等允许 DV 后跟 HDR
			if !(entry.raw == "dv" && (start == 0 || !isASCIIAlphaNum(text[start-1])) &&
				end+3 <= len(text) && asciiEqualFold3(text[end:end+3], 'h', 'd', 'r')) {
				return true
			}
		}
		var sr, er int
		if ascii {
			sr, er = start, end
		} else {
			if byteToRune == nil {
				if len(text) < len(stackTbl) {
					byteToRune = stackTbl[:len(text)+1]
					fillByteToRuneTable(text, byteToRune)
				} else {
					byteToRune = buildByteToRuneTable(text)
				}
			}
			sr, er = byteToRune[start], byteToRune[end]
		}
		tok := domain.DialectToken{
			StartRune:  sr,
			EndRune:    er,
			Raw:        text[start:end],
			Normalized: entry.normalized,
			Kind:       entry.kind,
			Source:     "title",
		}
		if extra != nil {
			extra = append(extra, tok)
		} else if n < len(local) {
			local[n] = tok
			n++
		} else {
			extra = make([]domain.DialectToken, n+1, n*2)
			copy(extra, local[:n])
			extra[n] = tok
		}
		return true
	})
	if extra != nil {
		return extra
	}
	if n == 0 {
		return nil
	}
	out := make([]domain.DialectToken, n)
	copy(out, local[:n])
	return out
}

func fillByteToRuneTable(s string, tbl []int) {
	rIdx := 0
	for bIdx := range s {
		tbl[bIdx] = rIdx
		rIdx++
	}
	tbl[len(s)] = rIdx
}

func buildByteToRuneTable(s string) []int {
	tbl := make([]int, len(s)+1)
	fillByteToRuneTable(s, tbl)
	return tbl
}

// =========================================================================
// 通用字符与语言规范化辅助工具（无损对齐全量黄金数据集口径）
// =========================================================================

// stripZeroWidthChars 使用 SIMD 加速字节预检，仅在包含 UTF-8 0xE2/0xEF 字节且存在零宽字符/BOM 时才替换，99.9% 标题零分配跳过。
func stripZeroWidthChars(s string) string {
	if strings.IndexByte(s, 0xE2) < 0 && strings.IndexByte(s, 0xEF) < 0 {
		return s
	}
	if !strings.Contains(s, "\u200b") && !strings.Contains(s, "\u200c") && !strings.Contains(s, "\u200d") && !strings.Contains(s, "\ufeff") {
		return s
	}
	return strings.NewReplacer("\u200b", "", "\u200c", "", "\u200d", "", "\ufeff", "").Replace(s)
}

// titleCaseENName 英文片名首字母大写，仅在非字母数字边界大写首字符，
// 避免 Se7en 变成 Se7En，且保留原全大写罗马数字（II/III/IV 等）与标点如 `A.I.C.O. Incarnation`、`Tantei Wa Mou, Shindeiru.`。
func titleCaseENName(value string) string {
	if value == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(value))
	for i := 0; i < len(value); {
		r, size := utf8.DecodeRuneInString(value[i:])
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			b.WriteRune(r)
			i += size
			continue
		}
		// 扫描完整字母/数字词段
		start := i
		for i < len(value) {
			cr, csize := utf8.DecodeRuneInString(value[i:])
			if !unicode.IsLetter(cr) && !unicode.IsDigit(cr) {
				break
			}
			i += csize
		}
		word := value[start:i]
		if isUpperRomanNumeralToken(word) {
			b.WriteString(word)
			continue
		}
		first := true
		for _, wr := range word {
			if first {
				b.WriteRune(unicode.ToUpper(wr))
				first = false
			} else {
				b.WriteRune(unicode.ToLower(wr))
			}
		}
	}
	return b.String()
}

func isUpperRomanNumeralToken(word string) bool {
	switch word {
	case "II", "III", "IV", "VI", "VII", "VIII", "IX", "XI", "XII":
		return true
	}
	return false
}

func containsJapaneseKana(s string) bool {
	for _, r := range s {
		if (r >= 0x3040 && r <= 0x30FF) || (r >= 0x31F0 && r <= 0x31FF) {
			return true
		}
	}
	return false
}

func containsKorean(s string) bool {
	for _, r := range s {
		if (r >= 0xAC00 && r <= 0xD7AF) || (r >= 0x1100 && r <= 0x11FF) {
			return true
		}
	}
	return false
}

func containsLatinLetter(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			return true
		}
	}
	return false
}

func isAllChineseName(s string) bool {
	hasCN := false
	for _, r := range s {
		if r >= 0x4E00 && r <= 0x9FFF {
			hasCN = true
			continue
		}
		if unicode.IsSpace(r) || unicode.IsDigit(r) || strings.ContainsRune("：:·・《》「」『』！!？?，,。.-—~～'\"()（）&", r) {
			continue
		}
		return false
	}
	return hasCN
}

// standardPinyinSyllables 完整标准汉语拼音音节表（含 üe 韵母 yue/jue/que/xue/nue/lue 与 lv/nv）。
var standardPinyinSyllables = map[string]struct{}{
	"a": {}, "ai": {}, "an": {}, "ang": {}, "ao": {},
	"ba": {}, "bai": {}, "ban": {}, "bang": {}, "bao": {}, "bei": {}, "ben": {}, "beng": {}, "bi": {}, "bian": {}, "biao": {}, "bie": {}, "bin": {}, "bing": {}, "bo": {}, "bu": {},
	"ca": {}, "cai": {}, "can": {}, "cang": {}, "cao": {}, "ce": {}, "cen": {}, "ceng": {}, "cha": {}, "chai": {}, "chan": {}, "chang": {}, "chao": {}, "che": {}, "chen": {}, "cheng": {}, "chi": {}, "chong": {}, "chou": {}, "chu": {}, "chua": {}, "chuai": {}, "chuan": {}, "chuang": {}, "chui": {}, "chun": {}, "chuo": {}, "ci": {}, "cong": {}, "cou": {}, "cu": {}, "cuan": {}, "cui": {}, "cun": {}, "cuo": {},
	"da": {}, "dai": {}, "dan": {}, "dang": {}, "dao": {}, "de": {}, "dei": {}, "den": {}, "deng": {}, "di": {}, "dia": {}, "dian": {}, "diao": {}, "die": {}, "ding": {}, "diu": {}, "dong": {}, "dou": {}, "du": {}, "duan": {}, "dui": {}, "dun": {}, "duo": {},
	"e": {}, "ei": {}, "en": {}, "eng": {}, "er": {},
	"fa": {}, "fan": {}, "fang": {}, "fei": {}, "fen": {}, "feng": {}, "fo": {}, "fou": {}, "fu": {},
	"ga": {}, "gai": {}, "gan": {}, "gang": {}, "gao": {}, "ge": {}, "gei": {}, "gen": {}, "geng": {}, "gong": {}, "gou": {}, "gu": {}, "gua": {}, "guai": {}, "guan": {}, "guang": {}, "gui": {}, "gun": {}, "guo": {},
	"ha": {}, "hai": {}, "han": {}, "hang": {}, "hao": {}, "he": {}, "hei": {}, "hen": {}, "heng": {}, "hong": {}, "hou": {}, "hu": {}, "hua": {}, "huai": {}, "huan": {}, "huang": {}, "hui": {}, "hun": {}, "huo": {},
	"ji": {}, "jia": {}, "jian": {}, "jiang": {}, "jiao": {}, "jie": {}, "jin": {}, "jing": {}, "jiong": {}, "jiu": {}, "ju": {}, "juan": {}, "jue": {}, "jun": {},
	"ka": {}, "kai": {}, "kan": {}, "kang": {}, "kao": {}, "ke": {}, "kei": {}, "ken": {}, "keng": {}, "kong": {}, "kou": {}, "ku": {}, "kua": {}, "kuai": {}, "kuan": {}, "kuang": {}, "kui": {}, "kun": {}, "kuo": {},
	"la": {}, "lai": {}, "lan": {}, "lang": {}, "lao": {}, "le": {}, "lei": {}, "leng": {}, "li": {}, "lia": {}, "lian": {}, "liang": {}, "liao": {}, "lie": {}, "lin": {}, "ling": {}, "liu": {}, "lo": {}, "long": {}, "lou": {}, "lu": {}, "lv": {}, "luan": {}, "lue": {}, "lun": {}, "luo": {},
	"ma": {}, "mai": {}, "man": {}, "mang": {}, "mao": {}, "me": {}, "mei": {}, "men": {}, "meng": {}, "mi": {}, "mian": {}, "miao": {}, "mie": {}, "min": {}, "ming": {}, "miu": {}, "mo": {}, "mou": {}, "mu": {},
	"na": {}, "nai": {}, "nan": {}, "nang": {}, "nao": {}, "ne": {}, "nei": {}, "nen": {}, "neng": {}, "ni": {}, "nian": {}, "niang": {}, "niao": {}, "nie": {}, "nin": {}, "ning": {}, "niu": {}, "nong": {}, "nou": {}, "nu": {}, "nv": {}, "nuan": {}, "nue": {}, "nuo": {},
	"o": {}, "ou": {},
	"pa": {}, "pai": {}, "pan": {}, "pang": {}, "pao": {}, "pei": {}, "pen": {}, "peng": {}, "pi": {}, "pian": {}, "piao": {}, "pie": {}, "pin": {}, "ping": {}, "po": {}, "pou": {}, "pu": {},
	"qi": {}, "qia": {}, "qian": {}, "qiang": {}, "qiao": {}, "qie": {}, "qin": {}, "qing": {}, "qiong": {}, "qiu": {}, "qu": {}, "quan": {}, "que": {}, "qun": {},
	"ran": {}, "rang": {}, "rao": {}, "re": {}, "ren": {}, "reng": {}, "ri": {}, "rong": {}, "rou": {}, "ru": {}, "rua": {}, "ruan": {}, "rui": {}, "run": {}, "ruo": {},
	"sa": {}, "sai": {}, "san": {}, "sang": {}, "sao": {}, "se": {}, "sen": {}, "seng": {}, "sha": {}, "shai": {}, "shan": {}, "shang": {}, "shao": {}, "she": {}, "shei": {}, "shen": {}, "sheng": {}, "shi": {}, "shou": {}, "shu": {}, "shua": {}, "shuai": {}, "shuan": {}, "shuang": {}, "shui": {}, "shun": {}, "shuo": {}, "si": {}, "song": {}, "sou": {}, "su": {}, "suan": {}, "sui": {}, "sun": {}, "suo": {},
	"ta": {}, "tai": {}, "tan": {}, "tang": {}, "tao": {}, "te": {}, "tei": {}, "teng": {}, "ti": {}, "tian": {}, "tiao": {}, "tie": {}, "ting": {}, "tong": {}, "tou": {}, "tu": {}, "tuan": {}, "tui": {}, "tun": {}, "tuo": {},
	"wa": {}, "wai": {}, "wan": {}, "wang": {}, "wei": {}, "wen": {}, "weng": {}, "wo": {}, "wu": {},
	"xi": {}, "xia": {}, "xian": {}, "xiang": {}, "xiao": {}, "xie": {}, "xin": {}, "xing": {}, "xiong": {}, "xiu": {}, "xu": {}, "xuan": {}, "xue": {}, "xun": {},
	"ya": {}, "yan": {}, "yang": {}, "yao": {}, "ye": {}, "yi": {}, "yin": {}, "ying": {}, "yo": {}, "yong": {}, "you": {}, "yu": {}, "yuan": {}, "yue": {}, "yun": {},
	"za": {}, "zai": {}, "zan": {}, "zang": {}, "zao": {}, "ze": {}, "zei": {}, "zen": {}, "zeng": {}, "zha": {}, "zhai": {}, "zhan": {}, "zhang": {}, "zhao": {}, "zhe": {}, "zhei": {}, "zhen": {}, "zheng": {}, "zhi": {}, "zhong": {}, "zhou": {}, "zhu": {}, "zhua": {}, "zhuai": {}, "zhuan": {}, "zhuang": {}, "zhui": {}, "zhun": {}, "zhuo": {}, "zi": {}, "zong": {}, "zou": {}, "zu": {}, "zuan": {}, "zui": {}, "zun": {}, "zuo": {},
}

// isPurePinyinTitle 判断一个英文标题是否全部由标准汉语拼音音节组成（至少 2 个音节，如 "Guo Bao Qi Lv"）。
func isPurePinyinTitle(enName string) bool {
	fields := strings.Fields(enName)
	if len(fields) < 2 {
		return false
	}
	for _, f := range fields {
		low := strings.ToLower(strings.Trim(f, ".,:;!?-'\""))
		if low == "" {
			continue
		}
		if _, ok := standardPinyinSyllables[low]; !ok {
			return false
		}
	}
	return true
}

// streamingPlatformMap 将流媒体平台简写/全称归一化为标准平台名。
var streamingPlatformMap = map[string]string{
	"amzn": "AMZN", "amazon": "AMZN",
	"nf": "NF", "netflix": "NF",
	"atvp": "ATVP", "apple tv+": "Apple TV+", "apple tv": "Apple TV",
	"dsnp": "DSNP", "disney+": "Disney+", "disney": "DSNP",
	"pmtp": "PMTP", "paramount+": "Paramount+",
	"hmax": "HMAX", "hbomax": "HMAX", "max": "Max",
	"hulu": "HULU", "pcok": "PCOK", "peacock": "Peacock",
	"skst": "SKST", "sho": "SHO", "stan": "STAN", "stz": "STZ",
	"crav": "CRAV", "all4": "ALL4", "bbc": "BBC", "itv": "ITV", "itvx": "ITVX",
	"bcore": "BCORE", "mubi": "MUBI", "crit": "CRIT", "dscp": "DSCP",
	"ma": "MA", "it": "iT", "itunes": "iTunes", "fand": "FAND",
	"catchplay": "CATCHPLAY", "catchplay+": "CATCHPLAY+",
	"linetv": "LINETV", "viu": "Viu",
	"iqiyi": "iQIYI", "iq": "iQIYI",
	"tx": "TX", "wetv": "WeTV", "youku": "YOUKU", "yk": "YOUKU",
	"bilibili": "Bilibili", "bili": "Bilibili", "blbl": "Bilibili",
	"mgtv": "MGTV", "migu": "MIGU", "letv": "LETV", "sohu": "SOHU", "cctv": "CCTV",
	"mytvsuper": "MyTVSuper", "mytvs": "MyTVSuper",
	"friday": "friDay", "kktv": "KKTV", "hami": "Hami", "ofiii": "ofiii", "litv": "LiTV",
	"tving": "TVING", "wavve": "Wavve", "coupang": "Coupang",
	"abema": "Abema", "abematv": "Abema", "baha": "Baha",
	"b-global": "B-Global", "b-blobal": "B-Global", "bg": "B-Global",
	"cr": "CR", "crunchyroll": "Crunchyroll",
	"hidive": "HIDIVE", "hidi": "HIDIVE", "adn": "ADN", "at-x": "AT-X",
	"funi": "FUNi", "funimation": "Funimation", "unxt": "U-NEXT", "u-next": "U-NEXT",
	"dmm": "DMM", "fod": "FOD", "tver": "TVer", "lemino": "Lemino",
}

// uppercaseOnlyPlatformTokens 易与普通英文词冲突的平台短码，仅在全大写且位于技术区时识别。
var uppercaseOnlyPlatformTokens = map[string]struct{}{
	"AS": {}, "MA": {}, "CC": {}, "SE": {}, "AO": {}, "FREE": {}, "PLAY": {},
	"NOW": {}, "LIFE": {}, "FOOD": {}, "STAN": {}, "TEN": {}, "CR": {}, "BG": {},
}
