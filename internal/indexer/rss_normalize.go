package indexer

import (
	"fmt"
	"html"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// rssURLFlags 描述从 RSS URL 查询参数解析出的 NexusPHP 标题拼接开关。
type rssURLFlags struct {
	hasIfree    bool
	hasCategory bool
	hasSubtitle bool
	hasSize     bool
	hasUploader bool
	hasTags     bool
	isTTG       bool
}

func (f rssURLFlags) hasAnyNexusFlag() bool {
	return f.hasIfree || f.hasCategory || f.hasSubtitle || f.hasSize || f.hasUploader || f.hasTags
}

var (
	reInvalidCtrlChars    = regexp.MustCompile(`[\x00-\x08\x0b\x0c\x0e-\x1f\x7f]+`)
	reTitleWhitespaceCtrl = regexp.MustCompile(`[\t\r\n]+`)
	reMultiSpaces         = regexp.MustCompile(`\s{2,}`)

	reTTGDotBetweenDigits = regexp.MustCompile(`(\d)\{@\}(\d)`)
	reTTGDotH26x          = regexp.MustCompile(`([Hh])\{@\}(26[45])([^A-Za-z0-9]|$)`)
	reTTGDotSpaced        = regexp.MustCompile(`\s+\{@\}\s*|\s*\{@\}\s+`)

	rePromoTitlePrefix = regexp.MustCompile(`(?i)^\s*\[(免费|2X\s*免费|2X\s*上传|2X|50%(?:下载)?|2X\s*50%(?:下载)?|30%(?:下载)?|Free|2X\s*Free|Half\s*Down)\]\s*`)
	reIfreeCatPrefix   = regexp.MustCompile(`(?i)^\s*\[(?:Movie|Movies|TV|Anime|Animations|Documentary|Documentaries|Music|Sports|Misc|HQ\s*Audio)[^\]]*\]\s*`)
	rePromoTitleSuffix = regexp.MustCompile(`(?i)\s+-(FREE|2X\s*FREE|2XFREE|2X\s*50%|2X50%|50%|30%|2X)-\s*$`)

	reRSSSizeBracket = regexp.MustCompile(`(?i)^\d+(?:\.\d+)?\s*(?:[KMGTPE]i?B|Bytes?|B)$`)
	reTrailingBareSz = regexp.MustCompile(`(?i)\s+(\d+(?:\.\d+)?\s*(?:[KMGTPE]i?B|GB|MB|TB|KB))\s*$`)
	reRSSTagSplit    = regexp.MustCompile(`\s*[|｜,，、;；]\s*`)
	reRSSSubEpisode  = regexp.MustCompile(`(?i)(?:第\s*\d+(?:\s*[-~至到]\s*\d+)?\s*[集期话話季部卷篇]|全\s*\d+\s*[集话話]|更新至|(?:^|[^A-Za-z0-9])S\d{1,2}E\d{1,3}(?:$|[^A-Za-z0-9]))`)

	reProtectedASCIIOnly = regexp.MustCompile(`^[A-Za-z0-9_&@.+-]+$`)
	reProtectedJointGrp  = regexp.MustCompile(`^[\p{L}\p{N}_.+-]+(?:\s+[\p{L}\p{N}_.+-]+){0,3}\s*[&@]\s*[\p{L}\p{N}_.+-]+(?:\s+[\p{L}\p{N}_.+-]+){0,2}$`)
	reProtectedTechSpec  = regexp.MustCompile(`(?i)^(?:(?:\d{3,4}[pi]|\d{3,4}x\d{3,4}|\d{1,2}bit|HEVC|AVC|AV1|VP9|[xh]\.?26[45]|MPEG2?(?:-TS)?|AAC|FLAC|AC3|DDP[\d.]*|DTS(?:-HD)?|MA|TrueHD|Atmos|LPCM|MKV|MP4|TS|M2TS|ISO|BDMV|BDRip|DVDRip|WEB-?DL|WEB-?Rip|HDTV(?:Raw)?|REMUX|CHS|CHT|ENG|JPN|BIG5|GB|SRT|ASS|SUP|TV|OVA|OAD|SP|Fin|END|Vol\.?\d+|\d{1,3}-\d{1,3}(?:\s*(?:Fin|END|\+SP|\+OVA))?|\d{6}|U2\s*Exclusive\.?)[\s._+/&-]*)+$`)
	reSingleTagASCII     = regexp.MustCompile(`^[A-Z0-9+]{2,8}$`)
	reSentencePunct      = regexp.MustCompile(`[。！？!?]`)

	reCJKChar        = regexp.MustCompile(`[\p{Han}]`)
	reTitleTechToken = regexp.MustCompile(`(?i)\b(?:2160[pi]|1080[pi]|720[pi]|576[pi]|480[pi]|4K|8K|UHD|UltraHD|HDR10Plus|HDR10|HDR|SDR|DV|DoVi|HLG|REMUX|Blu-?Ray|WEB-?DL|WEB-?Rip|HDTV|BDRip|DVDRip|BDMV|BDISO|MiniBD|DIY|ISO|HEVC|AVC|AV1|H\.?26[45]|x26[45]|10bit|8bit|AAC|FLAC|DTS(?:-HD)?|MA|TrueHD|Atmos|DDP|DD|AC3|LPCM|CHS|CHT|ENG|JPN|KOR|SUB|DUB|FRDS|mUHD|MNHD|HQ|IMAX|EXTENDED|PROPER|REPACK|BBC|AMC|Discovery|TNT|History|Arrow|Criterion|Eureka|BFI|Kino|Shout|StudioCanal|II|III|IV|VI|VII|VIII|IX|XI|XII)\b`)
	reAlpha3Plus     = regexp.MustCompile(`[A-Za-z]{3,}`)
	reAlpha2Plus     = regexp.MustCompile(`[A-Za-z]{2,}`)
	reAlphaNumWord   = regexp.MustCompile(`[A-Za-z0-9]+`)

	reDescReleasePrefix = regexp.MustCompile(`(?i)^(?:主标题|英文名|英文标题|原名|片名|名称|种子名|文件名|Release(?:\s*Name)?|Title)\s*[:：]\s*`)
	reDescMediaInfoKV   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9\s/_.-]{1,30}\s+:\s+`)
	reDescReleaseSpec   = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:2160[pi]|1080[pi]|720[pi]|4K|UHD|Blu-?Ray|WEB-?DL|WEB-?Rip|HDTV|REMUX|BDRip|DVDRip|x26[45]|H\.?26[45]|HEVC|AVC)(?:$|[^A-Za-z0-9])`)
	reDescReleaseAnchor = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:(?:19|20)\d{2}|S\d{1,2}(?:E\d{1,3})?)(?:$|[^A-Za-z0-9])`)

	reHTMLScriptStyle = regexp.MustCompile(`(?is)<(?:script|style)\b[^>]*>.*?</(?:script|style)>`)
	reHTMLBlockBreak  = regexp.MustCompile(`(?i)<\s*(?:br\s*/?|/\s*(?:p|div|li|tr|h[1-6]))\s*>`)
	reHTMLTag         = regexp.MustCompile(`<[^>]+>`)
	reDetailsURLOnly  = regexp.MustCompile(`(?i)^https?://[^\s]+$`)

	reDescDividerLine    = regexp.MustCompile(`[=\-_─━*★☆~]{6,}`)
	reDescURL            = regexp.MustCompile(`(?i)https?://[^\s<>"]+`)
	reDescEmail          = regexp.MustCompile(`(?i)[a-z0-9._%+\-]+@[a-z0-9.\-]+\.[a-z]{2,}`)
	reDescMediaInfoStart = regexp.MustCompile(`(?i)(?:视频流\s*\[\d+\]|音频流\s*\[\d+\]|字幕流\s*\[\d+\]|主要视频编码\s*[:：]|主要音频编码\s*[:：]|视频流数量\s*[:：]|音频流数量\s*[:：]|字幕流数量\s*[:：]|文件名\s*[:：]\s*\[|CRC32\s*[:：]\s*[0-9A-F]{8}|MD5\s*[:：]\s*[0-9A-F]{16,}|SHA-?1\s*[:：]\s*[0-9A-F]{16,}|Complete\s+name\s*[:：]|Overall\s+bit\s+rate\s*[:：]|File\s+size\s*:\s*\d|Duration\s*:\s*\d|Writing\s+application\s*:)`)
	reDescNoticeBoiler   = regexp.MustCompile(`(?i)(?:版权说明|免责声明|BT\s*做种|做种时间|持续保种|保种分流|吸血软件|标准\s*BT\s*软件|网盘.{0,6}离线|字幕组官网|数据站|官方发布页|反馈邮箱|发送邮件至|翻译错误|纠错反馈|招新|招募.{0,6}(?:翻译|校对|后期|时间轴|压制)|严禁商用|仅供学习交流|24\s*小时内删除|爱发电|QQ\s*群|交流群|Telegram\s*群|Discord|微信公众号|关注我们|微博.{0,12}(?:哔哩哔哩|B站|抖音)|注意事项\s*[:：]|下载说明\s*[:：]|论坛\s*[:：]|主页\s*[:：])`)
	reDescEmptyHeading   = regexp.MustCompile(`^(?:说明|备注|附注|公告|声明|简介|介绍|下载说明|注意事项|友情提示|压制信息|媒体信息|MediaInfo)\s*[:：]?\s*$`)
	reDescCNSpecKV       = regexp.MustCompile(`^(?:片名|译名|原名|编码|视频编码|音频编码|音频格式|音频语言|分辨率|字幕|字幕格式|压制|压制组|文件发布|发布组|制作组|来源|封装格式|文件大小|大小|格式)\s*[:：]\s*`)
	reDescStarPromoPref  = regexp.MustCompile(`^[★☆※▶►●◆■□▪▫•]+\s*`)

	reLeadingWeekday   = regexp.MustCompile(`(?i)^[A-Za-z]{3,9},\s*`)
	reStandardDateTime = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$`)
	reUnixTimestamp    = regexp.MustCompile(`^\d{10,13}$`)
)

var rssKnownPTTagsLower = map[string]struct{}{
	"官方": {}, "官种": {}, "官字组": {}, "原创": {}, "国语": {}, "粤语": {}, "中字": {}, "英字": {}, "双语": {},
	"中英": {}, "简繁": {}, "特效": {}, "diy": {}, "动画": {}, "动漫": {}, "完结": {}, "禁转": {}, "限转": {},
	"首发": {}, "应求": {}, "零魔": {}, "合集": {}, "分集": {}, "高码": {}, "驻站": {}, "国漫": {}, "无损": {},
	"杜比视界": {}, "dolby vision": {}, "dv": {}, "hdr": {}, "hdr10": {}, "hdr10+": {}, "hlg": {}, "sdr": {},
	"mv": {}, "卡拉ok": {}, "live现场": {}, "演唱会": {}, "音乐专辑": {}, "hr": {}, "vip": {}, "免费": {}, "free": {},
	"热门": {}, "国创": {}, "连载": {}, "蓝光": {}, "原盘": {}, "4k": {},
}

var rssKnownCategoriesLower = map[string]struct{}{
	"电影": {}, "剧集": {}, "电视剧": {}, "动漫": {}, "动画": {}, "纪录片": {}, "记录片": {},
	"综艺": {}, "音乐": {}, "体育": {}, "演唱会": {}, "mv": {}, "游戏": {}, "学习": {}, "其他": {}, "其它": {},
	"movie": {}, "movies": {}, "tv": {}, "tv series": {}, "tv show": {}, "tv shows": {},
	"anime": {}, "animations": {}, "documentary": {}, "documentaries": {}, "music": {}, "sports": {}, "misc": {},
}

var rssProtectedShortTags = map[string]struct{}{
	"自压": {}, "自壓": {}, "自录": {}, "自錄": {}, "原盘": {}, "原盤": {}, "扫图": {}, "掃圖": {},
	"bdrip": {}, "bdmv": {}, "bdiso": {}, "dvdrip": {}, "hdtvraw": {}, "remux": {},
}

// parseRSSURLFlags 解析 RSS URL 中的 NexusPHP 标题拼接开关与特殊站点标记。
func parseRSSURLFlags(rssURL string) rssURLFlags {
	var flags rssURLFlags
	trimmed := strings.TrimSpace(rssURL)
	if trimmed == "" {
		return flags
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return flags
	}
	hostLower := strings.ToLower(u.Hostname())
	if strings.Contains(hostLower, "totheglory") || strings.Contains(strings.ToLower(u.Path), "putrssde") {
		flags.isTTG = true
	}
	q := u.Query()
	norm := make(map[string][]string, len(q))
	for k, vals := range q {
		lk := strings.ToLower(strings.TrimSpace(k))
		norm[lk] = append(norm[lk], vals...)
	}
	hasFlag := func(keys ...string) bool {
		for _, k := range keys {
			for _, v := range norm[k] {
				lv := strings.ToLower(strings.TrimSpace(v))
				if lv != "" && lv != "0" && lv != "false" && lv != "no" && lv != "off" {
					return true
				}
			}
		}
		return false
	}
	flags.hasIfree = hasFlag("ifree", "itemfree", "ispstate")
	flags.hasCategory = hasFlag("icat", "itemcategory")
	flags.hasSubtitle = hasFlag("ismalldescr", "itemsmalldescr")
	flags.hasSize = hasFlag("isize", "itemsize")
	flags.hasUploader = hasFlag("iuplder", "iuploader", "itemuploader")
	flags.hasTags = hasFlag("itags", "itag", "itemtags", "itemtag")
	return flags
}

// NormalizeRSSPubDate 将 RSS/Atom/HTTP 各类原始发布时间字符串统一转换为本地时区标准格式 "2006-01-02 15:04:05"。
func NormalizeRSSPubDate(raw string) string {
	return NormalizeRSSPubDateInLocation(raw, time.Local)
}

// NormalizeRSSPubDateInLocation 将原始时间字符串转换为指定时区的 "2006-01-02 15:04:05" 格式。
func NormalizeRSSPubDateInLocation(raw string, loc *time.Location) string {
	s := sanitizeRSSTitle(raw)
	if s == "" || strings.HasPrefix(s, "0000-00-00") {
		return ""
	}
	if loc == nil {
		loc = time.Local
	}
	if reStandardDateTime.MatchString(s) {
		return s
	}
	if reUnixTimestamp.MatchString(s) {
		if n, err := strconv.ParseInt(s, 10, 64); err == nil && n > 0 {
			if len(s) >= 13 {
				return time.UnixMilli(n).In(loc).Format("2006-01-02 15:04:05")
			}
			return time.Unix(n, 0).In(loc).Format("2006-01-02 15:04:05")
		}
	}

	// 带明确时区的格式：解析后转换为目标本地时区
	tzLayouts := []string{
		time.RFC1123Z,
		time.RFC1123,
		"Mon, 2 Jan 2006 15:04:05 -0700",
		"Mon, 2 Jan 2006 15:04:05 MST",
		"Mon, 02 Jan 2006 15:04:05 -0700 (MST)",
		"Mon, 2 Jan 2006 15:04:05 -0700 (MST)",
		time.RFC822Z,
		time.RFC822,
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05 -0700",
		"2006-01-02 15:04:05 MST",
		"2006-01-02T15:04:05-0700",
		"2006-01-02 15:04:05Z07:00",
	}
	for _, layout := range tzLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.In(loc).Format("2006-01-02 15:04:05")
		}
	}

	// 兼容站点将 RFC 2822 星期几写错的情况：剥离前导星期几重试
	if noWday := reLeadingWeekday.ReplaceAllString(s, ""); noWday != s {
		noWdayLayouts := []string{
			"2 Jan 2006 15:04:05 -0700",
			"02 Jan 2006 15:04:05 -0700",
			"2 Jan 2006 15:04:05 MST",
			"02 Jan 2006 15:04:05 MST",
			"2 Jan 2006 15:04:05 -0700 (MST)",
			"2 Jan 2006 15:04:05",
		}
		for _, layout := range noWdayLayouts {
			if strings.HasSuffix(layout, "05") {
				if t, err := time.ParseInLocation(layout, noWday, loc); err == nil {
					return t.In(loc).Format("2006-01-02 15:04:05")
				}
			} else if t, err := time.Parse(layout, noWday); err == nil {
				return t.In(loc).Format("2006-01-02 15:04:05")
			}
		}
	}

	// 无时区格式：视为目标本地时区
	localLayouts := []string{
		"2006-01-02T15:04:05",
		"2006-01-02T15:04:05.999999999",
		"2006/01/02 15:04:05",
		"2006-01-02 15:04",
		"2006/01/02 15:04",
		"2006-01-02",
	}
	for _, layout := range localLayouts {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t.In(loc).Format("2006-01-02 15:04:05")
		}
	}
	return s
}

func sanitizeRSSTitle(s string) string {
	if s == "" {
		return ""
	}
	cleaned := reInvalidCtrlChars.ReplaceAllString(s, "")
	cleaned = reTitleWhitespaceCtrl.ReplaceAllString(cleaned, " ")
	return strings.TrimSpace(reMultiSpaces.ReplaceAllString(cleaned, " "))
}

func sanitizeRSSText(s string) string {
	if s == "" {
		return ""
	}
	return reInvalidCtrlChars.ReplaceAllString(s, "")
}

func normalizeRSSTitlePlaceholders(title string) string {
	if !strings.Contains(title, "{@}") {
		return title
	}
	cleaned := reTTGDotBetweenDigits.ReplaceAllString(title, "$1.$2")
	cleaned = reTTGDotH26x.ReplaceAllString(cleaned, "$1.$2$3")
	cleaned = reTTGDotSpaced.ReplaceAllString(cleaned, " ")
	cleaned = strings.ReplaceAll(cleaned, "{@}", ".")
	return strings.TrimSpace(reMultiSpaces.ReplaceAllString(cleaned, " "))
}

func stripRSSHTML(raw string) string {
	s := sanitizeRSSText(raw)
	s = strings.TrimSpace(s)
	if s == "" {
		return ""
	}
	if reDetailsURLOnly.MatchString(s) {
		return ""
	}
	if strings.Contains(s, "<") && strings.Contains(s, ">") {
		s = reHTMLScriptStyle.ReplaceAllString(s, " ")
		s = reHTMLBlockBreak.ReplaceAllString(s, "\n")
		s = reHTMLTag.ReplaceAllString(s, "")
	}
	s = html.UnescapeString(s)
	lines := strings.Split(s, "\n")
	kept := make([]string, 0, len(lines))
	for _, ln := range lines {
		ln = strings.TrimSpace(reMultiSpaces.ReplaceAllString(ln, " "))
		if ln != "" {
			kept = append(kept, ln)
		}
	}
	out := strings.TrimSpace(strings.Join(kept, "\n"))
	if reDetailsURLOnly.MatchString(out) {
		return ""
	}
	return out
}

// splitLeadingBracket 按括号深度平衡扫描提取行首完整 `[...]`，保留内部嵌套方括号。
func splitLeadingBracket(title string) (content, rest string, ok bool) {
	stripped := strings.TrimLeft(title, " \t")
	if !strings.HasPrefix(stripped, "[") {
		return "", "", false
	}
	depth := 0
	for i := 0; i < len(stripped); i++ {
		switch stripped[i] {
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				return strings.TrimSpace(stripped[1:i]), strings.TrimLeft(stripped[i+1:], " \t"), true
			}
		}
	}
	return "", "", false
}

// splitTrailingBracket 按括号深度平衡扫描提取行尾完整 `[...]`，完整保留副标题内部的嵌套方括号（如 `[[国创连载] ...]`）。
func splitTrailingBracket(title string) (rest, content string, ok bool) {
	trimmed := strings.TrimRight(title, " \t")
	if !strings.HasSuffix(trimmed, "]") {
		return "", "", false
	}
	depth := 0
	for i := len(trimmed) - 1; i >= 0; i-- {
		switch trimmed[i] {
		case ']':
			depth++
		case '[':
			depth--
			if depth == 0 {
				return trimmed[:i], strings.TrimSpace(trimmed[i+1 : len(trimmed)-1]), true
			}
		}
	}
	return "", "", false
}

func isCategoryPrefixBracket(text string) bool {
	if text == "" || len([]rune(text)) > 40 {
		return false
	}
	if strings.ContainsAny(text, "[]&@") {
		return false
	}
	if strings.HasSuffix(text, "字幕组") || strings.HasSuffix(text, "压制组") || strings.HasSuffix(text, "制作组") {
		return false
	}
	return true
}

func isProtectedTitleBracket(text, rest string) bool {
	if text == "" {
		return true
	}
	low := strings.ToLower(strings.TrimSpace(text))
	if _, ok := rssProtectedShortTags[low]; ok {
		return true
	}
	if reProtectedASCIIOnly.MatchString(text) ||
		reProtectedJointGrp.MatchString(text) ||
		reProtectedTechSpec.MatchString(text) {
		return true
	}
	if strings.HasSuffix(text, "字幕组") || strings.HasSuffix(text, "压制组") || strings.HasSuffix(text, "制作组") {
		return true
	}
	// 保护 U2 / 动漫方括号体末尾短标签（如 `[弱弱老师][...][U2 Exclusive. 自录 广告未切]` 或 `[Lupin the Nerd@Nyaa]`）
	trimmedRest := strings.TrimRight(rest, " \t")
	if strings.HasPrefix(strings.TrimSpace(trimmedRest), "[") && strings.HasSuffix(trimmedRest, "]") {
		if !strings.Contains(text, "|") && !strings.Contains(text, "类型") && !strings.Contains(text, "类别") && !strings.Contains(text, "主演") && !strings.Contains(text, "第") && len([]rune(text)) <= 32 {
			return true
		}
	}
	return false
}

func parseRSSTags(raw string) []string {
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return nil
	}
	var parts []string
	if reRSSTagSplit.MatchString(cleaned) {
		for _, p := range reRSSTagSplit.Split(cleaned, -1) {
			if tp := strings.TrimSpace(p); tp != "" {
				parts = append(parts, tp)
			}
		}
	} else if _, known := rssKnownPTTagsLower[strings.ToLower(cleaned)]; known {
		parts = []string{cleaned}
	} else {
		ws := strings.Fields(cleaned)
		allKnown := len(ws) >= 2
		if allKnown {
			for _, w := range ws {
				if _, ok := rssKnownPTTagsLower[strings.ToLower(w)]; !ok {
					allKnown = false
					break
				}
			}
		}
		if allKnown {
			parts = ws
		} else {
			parts = []string{cleaned}
		}
	}
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		out = appendUniqueLabel(out, p)
	}
	return out
}

func looksLikeRSSTagsBracket(content, rest string, explicit, hasSubtitle bool) bool {
	if strings.TrimSpace(rest) == "" {
		return false
	}
	hasPrevBracket := strings.HasSuffix(strings.TrimRight(rest, " \t"), "]")
	if content == "" {
		// 显式开启 itags 时消费空标签占位 `[]`；无显式参数时若紧跟 `[体积]` 后也安全消费空 `[]`
		if explicit {
			return true
		}
		if hasPrevBracket {
			if _, prevInner, ok := splitTrailingBracket(rest); ok && reRSSSizeBracket.MatchString(prevInner) {
				return true
			}
		}
		return false
	}
	if reRSSSizeBracket.MatchString(content) {
		return false
	}
	if strings.ContainsAny(content, "[]") {
		return false
	}
	if reRSSSubEpisode.MatchString(content) {
		return false
	}
	parts := parseRSSTags(content)
	if len(parts) == 0 || len([]rune(content)) > 160 {
		return false
	}
	for _, p := range parts {
		if len([]rune(p)) > 24 {
			return false
		}
	}

	if !explicit {
		if !hasPrevBracket || (!strings.Contains(content, "|") && !strings.Contains(content, "｜")) || len(parts) < 2 {
			return false
		}
		for _, p := range parts {
			if _, ok := rssKnownPTTagsLower[strings.ToLower(p)]; ok {
				return true
			}
		}
		return false
	}

	if (strings.Contains(content, "|") || strings.Contains(content, "｜")) && len(parts) >= 2 {
		return true
	}
	if len(parts) >= 2 {
		if hasPrevBracket || !hasSubtitle {
			return true
		}
		for _, p := range parts {
			if _, ok := rssKnownPTTagsLower[strings.ToLower(p)]; !ok {
				return false
			}
		}
		return true
	}

	// 单段标签校验
	if strings.ContainsAny(content, "&@") ||
		strings.Contains(content, " / ") ||
		strings.HasSuffix(content, "字幕组") ||
		strings.HasSuffix(content, "压制组") ||
		strings.HasSuffix(content, "制作组") ||
		reSentencePunct.MatchString(content) {
		return false
	}
	if len([]rune(content)) > 20 {
		return false
	}
	if hasPrevBracket || !hasSubtitle {
		return true
	}
	if _, ok := rssKnownPTTagsLower[strings.ToLower(content)]; ok {
		return true
	}
	return reSingleTagASCII.MatchString(content)
}

func looksLikeRSSUploaderBracket(content, rest string, hasSize, hasSubtitle bool) bool {
	if strings.TrimSpace(rest) == "" {
		return false
	}
	if content == "" {
		return true
	}
	if hasSize && reRSSSizeBracket.MatchString(content) {
		return false
	}
	if strings.ContainsAny(content, "[]") {
		return false
	}
	if reRSSSubEpisode.MatchString(content) {
		return false
	}
	if hasSubtitle && !strings.HasSuffix(strings.TrimRight(rest, " \t"), "]") {
		if len([]rune(content)) > 32 || strings.Contains(content, " / ") {
			return false
		}
		if reCJKChar.MatchString(content) && len(strings.Fields(content)) >= 2 {
			return false
		}
	}
	return true
}

func tryStripRSSTags(title string, explicit, hasSubtitle bool) (string, []string, bool) {
	rest, content, ok := splitTrailingBracket(title)
	if !ok {
		return title, nil, false
	}
	if !looksLikeRSSTagsBracket(content, rest, explicit, hasSubtitle) {
		return title, nil, false
	}
	return strings.TrimRight(rest, " \t"), parseRSSTags(content), true
}

func applyPromoToken(cur *domain.TorrentInfo, rawPromo string) {
	if cur == nil {
		return
	}
	// 若已由 Torznab 属性写定更精确促销，不覆写
	if cur.Freeleech != "" && cur.Freeleech != "普通" {
		return
	}
	p := strings.ToUpper(strings.TrimSpace(reMultiSpaces.ReplaceAllString(rawPromo, " ")))
	switch {
	case strings.Contains(p, "2X") && (strings.Contains(p, "免费") || strings.Contains(p, "FREE")):
		cur.Freeleech = "2X免费"
		cur.DownloadVolumeFactor = 0
		cur.UploadVolumeFactor = 2
	case strings.Contains(p, "2X") && strings.Contains(p, "50%"):
		cur.Freeleech = "2X 50%"
		cur.DownloadVolumeFactor = 0.5
		cur.UploadVolumeFactor = 2
	case strings.Contains(p, "免费") || strings.Contains(p, "FREE"):
		cur.Freeleech = "免费"
		cur.DownloadVolumeFactor = 0
	case strings.Contains(p, "50%") || strings.Contains(p, "HALF"):
		cur.Freeleech = "50%"
		cur.DownloadVolumeFactor = 0.5
	case strings.Contains(p, "30%"):
		cur.Freeleech = "30%"
		cur.DownloadVolumeFactor = 0.3
	case strings.Contains(p, "2X"):
		cur.Freeleech = "2X"
		cur.UploadVolumeFactor = 2
	}
}

func isCJKSubtitleStyleTitle(title string) bool {
	if title == "" || !reCJKChar.MatchString(title) {
		return false
	}
	if reRSSSubEpisode.MatchString(title) {
		return false
	}
	residual := reTitleTechToken.ReplaceAllString(title, " ")
	if reAlpha3Plus.MatchString(residual) {
		return false
	}
	return true
}

func looksLikeStandardReleaseTitle(candidate string) bool {
	c := strings.TrimSpace(candidate)
	if len(c) < 12 || len(c) > 260 {
		return false
	}
	if reCJKChar.MatchString(c) || strings.Contains(c, "://") {
		return false
	}
	first := c[0]
	if !((first >= 'A' && first <= 'Z') || (first >= 'a' && first <= 'z') || (first >= '0' && first <= '9')) {
		return false
	}
	if !reDescReleaseSpec.MatchString(c) {
		return false
	}
	loc := reDescReleaseAnchor.FindStringIndex(c)
	if loc == nil {
		return false
	}
	prefix := c[:loc[0]]
	if !reAlpha2Plus.MatchString(prefix) {
		return false
	}
	return len(reAlphaNumWord.FindAllString(c, -1)) >= 4
}

func extractReleaseTitleFromDescription(title, description string) string {
	if description == "" || !isCJKSubtitleStyleTitle(title) {
		return ""
	}
	lines := strings.Split(description, "\n")
	limit := len(lines)
	if limit > 20 {
		limit = 20
	}
	for _, rawLine := range lines[:limit] {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.Contains(line, "://") || reDescMediaInfoKV.MatchString(line) {
			continue
		}
		cand := strings.TrimSpace(reDescReleasePrefix.ReplaceAllString(line, ""))
		if looksLikeStandardReleaseTitle(cand) {
			return normalizeRSSTitlePlaceholders(cand)
		}
	}
	return ""
}

// normalizeRSSItem 统一规范化单条 RSS 种子：
// 1. 清理控制符与还原 `{@}` 占位符；
// 2. 剥离前端 `[促销]` / `[分类]` 与尾部 `-50%-` / `[标签]` / `[发布者]` / `[体积]` / `[副标题]`（完整保留嵌套方括号）；
// 3. 处理 keepfrds 中文主标题+英文发布名括号互换与 FRDS 描述中提取英文主标题；
// 4. 清洗 HTML 副标题并标准化 PubDate / FreeDate 为本地时区 `2006-01-02 15:04:05`。
func normalizeRSSItem(cur *domain.TorrentInfo, flags rssURLFlags) {
	if cur == nil {
		return
	}

	title := normalizeRSSTitlePlaceholders(sanitizeRSSTitle(cur.Title))
	rawDesc := sanitizeRSSText(cur.Description)
	cur.PubDate = NormalizeRSSPubDate(cur.PubDate)
	if cur.FreeDate != "" {
		cur.FreeDate = NormalizeRSSPubDate(cur.FreeDate)
	}

	// 1. 剥离行首促销前缀 `[免费]` / `[2X免费]` / `[50%]` 等
	if m := rePromoTitlePrefix.FindStringSubmatchIndex(title); m != nil {
		promoText := title[m[2]:m[3]]
		applyPromoToken(cur, promoText)
		title = strings.TrimSpace(title[m[1]:])
		if flags.hasIfree {
			title = strings.TrimSpace(reIfreeCatPrefix.ReplaceAllString(title, ""))
		}
	}

	// 2. 剥离行首分类前缀 `[剧集]` / `[电影]` 等
	if catText, rest, ok := splitLeadingBracket(title); ok && rest != "" && isCategoryPrefixBracket(catText) {
		shouldStripCat := flags.hasCategory
		if !shouldStripCat {
			lowCat := strings.ToLower(catText)
			_, knownCat := rssKnownCategoriesLower[lowCat]
			if (cur.Category != "" && strings.EqualFold(strings.TrimSpace(cur.Category), catText)) ||
				(knownCat && len([]rune(rest)) >= 6) {
				shouldStripCat = true
			}
		}
		if shouldStripCat {
			title = rest
			if strings.TrimSpace(cur.Category) == "" {
				cur.Category = catText
			}
		}
	}

	// 3. 剥离行尾促销尾缀（如 keepfrds `ispstate=1` 产生的 `-50%-` / `-FREE-`）
	if m := rePromoTitleSuffix.FindStringSubmatchIndex(title); m != nil {
		applyPromoToken(cur, title[m[2]:m[3]])
		title = strings.TrimRight(title[:m[0]], " \t")
	}

	var (
		extractedLabels    []string
		tagsStripped       bool
		metaSuffixStripped bool
	)

	// 4. TTG 风格尾部裸大小（无方括号，如 `... [副标题] 54.18 GB` 或截断后 `... | 58.37 GB`）
	if m := reTrailingBareSz.FindStringSubmatchIndex(title); m != nil {
		beforeSz := strings.TrimRight(title[:m[0]], " \t")
		sizeText := title[m[2]:m[3]]
		if flags.isTTG || strings.HasSuffix(beforeSz, "]") || (strings.Contains(beforeSz, " [") && reCJKChar.MatchString(beforeSz)) {
			title = beforeSz
			metaSuffixStripped = true
			if cur.Size == 0 {
				if sz := ParseFileSizeBytes(sizeText); sz > 0 {
					cur.Size = sz
				}
			}
		}
	}

	// 5. NexusPHP 尾部从右向左按类型校验剥离：`[标签]` -> `[发布者]` -> `[大小]` -> 反转补检 `[标签]` -> `[副标题]`
	// 5a. `[标签]`（显式 itags 或无 flag 时的保守识别）
	if t2, parsedTags, stripped := tryStripRSSTags(title, flags.hasTags, flags.hasSubtitle); stripped {
		title = t2
		tagsStripped = true
		extractedLabels = append(extractedLabels, parsedTags...)
	}

	// 5b. `[发布者]`（如 `[anonymous]`）
	if flags.hasUploader {
		if rest, upText, ok := splitTrailingBracket(title); ok {
			if looksLikeRSSUploaderBracket(upText, rest, flags.hasSize, flags.hasSubtitle) {
				title = strings.TrimRight(rest, " \t")
				metaSuffixStripped = true
			}
		}
	} else if rest, upText, ok := splitTrailingBracket(title); ok && strings.HasSuffix(strings.TrimRight(rest, " \t"), "]") {
		lowUp := strings.ToLower(strings.TrimSpace(upText))
		if lowUp == "anonymous" || lowUp == "匿名" {
			if _, prevInner, ok2 := splitTrailingBracket(rest); ok2 && reRSSSizeBracket.MatchString(prevInner) {
				title = strings.TrimRight(rest, " \t")
				metaSuffixStripped = true
			}
		}
	}

	// 5c. `[大小]`（如 `[1.58 GB]` / `[9.70 GiB]`）
	if rest, sizeText, ok := splitTrailingBracket(title); ok && strings.TrimSpace(rest) != "" && reRSSSizeBracket.MatchString(sizeText) {
		if flags.hasSize || tagsStripped || metaSuffixStripped || strings.HasSuffix(strings.TrimRight(rest, " \t"), "]") {
			title = strings.TrimRight(rest, " \t")
			metaSuffixStripped = true
			if cur.Size == 0 {
				if sz := ParseFileSizeBytes(sizeText); sz > 0 {
					cur.Size = sz
				}
			}
		}
	}

	// 5d. 兼容少数魔改站点将 `[标签]` 放在 `[大小]`/`[发布者]` 之前
	if !tagsStripped && metaSuffixStripped && (flags.hasTags || flags.hasAnyNexusFlag()) {
		if t2, parsedTags, stripped := tryStripRSSTags(title, flags.hasTags, flags.hasSubtitle); stripped {
			title = t2
			tagsStripped = true
			extractedLabels = append(extractedLabels, parsedTags...)
		}
	}

	// 5e. `[副标题]`（平衡括号，保留内部嵌套 `[国创连载]` / `[美版原盘]`）
	descTrimmed := strings.TrimSpace(rawDesc)
	subtitleExtracted := false
	if name, subText, ok := splitTrailingBracket(title); ok && strings.TrimSpace(name) != "" && subText != "" {
		cleanName := strings.TrimRight(name, " \t")
		// keepfrds 反转形态：`【寻找艾米丽】... [Finding Emily 2026 BluRay 1080p ...-FRDS]`
		// 注意排除北洋园 `[大陆][云初令][Yunchu's Vengeance ...]` 多重方括号拼接形态（不以 `[` 开头且 `]` 结尾）
		isBracketChainName := strings.HasPrefix(strings.TrimSpace(cleanName), "[") && strings.HasSuffix(cleanName, "]")
		if !isBracketChainName && looksLikeStandardReleaseTitle(subText) && (isCJKSubtitleStyleTitle(cleanName) || (strings.HasPrefix(strings.TrimSpace(cleanName), "【") && !looksLikeStandardReleaseTitle(cleanName))) {
			title = subText
			rawDesc = cleanName
			subtitleExtracted = true
		} else if !isProtectedTitleBracket(subText, cleanName) {
			shouldExtractSub := flags.hasSubtitle ||
				(descTrimmed != "" && subText == descTrimmed) ||
				((tagsStripped || metaSuffixStripped) && (reCJKChar.MatchString(subText) || strings.Contains(subText, "|") || strings.Contains(subText, " / "))) ||
				(reCJKChar.MatchString(subText) && looksLikeStandardReleaseTitle(cleanName))
			if shouldExtractSub {
				title = cleanName
				rawDesc = subText
				subtitleExtracted = true
			}
		}
	}

	// 5f. TTG 超长标题截断未闭合 `[中文副标题...` 或 `[中文简介] 出演:... | 內封中文字幕` 尾段拆分
	if !subtitleExtracted && flags.isTTG {
		if idx := strings.LastIndex(title, " ["); idx > 10 {
			left := strings.TrimRight(title[:idx], " \t")
			right := strings.TrimSpace(title[idx+1:])
			hasRightCJK := reCJKChar.MatchString(right)
			if hasRightCJK && (looksLikeStandardReleaseTitle(left) || (reDescReleaseSpec.MatchString(left) && reDescReleaseAnchor.MatchString(left))) {
				if strings.HasPrefix(right, "[") && !strings.Contains(right, "]") {
					right = strings.TrimSpace(strings.TrimPrefix(right, "["))
				}
				title = left
				rawDesc = strings.TrimRight(right, " |")
			}
		}
	}

	// 6. 写回主标题、标签与清洗后的描述
	cur.Title = strings.TrimSpace(title)
	for _, lbl := range extractedLabels {
		cur.Labels = appendUniqueLabel(cur.Labels, lbl)
	}
	cur.Description = stripRSSHTML(rawDesc)

	// 7. 若主标题仍为纯中文副标题形态且描述首段包含标准英文发布名，保守提权英文发布名作主标题
	if extTitle := extractReleaseTitleFromDescription(cur.Title, cur.Description); extTitle != "" {
		origTitle := cur.Title
		cur.Title = extTitle
		if origTitle != "" && !strings.Contains(cur.Description, origTitle) {
			if cur.Description != "" {
				cur.Description = origTitle + "\n" + cur.Description
			} else {
				cur.Description = origTitle
			}
		}
	}

	// 8. 清洗公开 BT 站冗长发帖公告 / MediaInfo 技术 dump，保留 PT 站正常简短副标题
	cur.Description = cleanBloatedRSSDescription(cur.Description)
}

// FormatTorrentSizeForDisplay 格式化种子体积用于通知/界面展示。
// 公开 BT 站 RSS 常以 length="1" 或极小占位值填充 enclosure（< 100 KB），直接返回空串以避免渲染出误导性的 "0.0 MB"。
func FormatTorrentSizeForDisplay(sizeBytes int64) string {
	const minValidTorrentBytes = 100 * 1024 // 100 KB
	if sizeBytes < minValidTorrentBytes {
		return ""
	}
	const gb = 1024.0 * 1024.0 * 1024.0
	const mb = 1024.0 * 1024.0
	if float64(sizeBytes) >= gb {
		return fmt.Sprintf("%.2f GB", float64(sizeBytes)/gb)
	}
	return fmt.Sprintf("%.1f MB", float64(sizeBytes)/mb)
}

// cleanBloatedRSSDescription 过滤公开 BT 站（动漫花园、蜜柑、Nyaa 等）RSS <description> 中塞入的
// 官网宣传、版权声明、BT 做种说明及完整 MediaInfo 参数 dump，同时完整保留 PT 站正常简短副标题。
func cleanBloatedRSSDescription(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	origRuneLen := len([]rune(s))
	hasMediaInfo := reDescMediaInfoStart.MatchString(s) || reDescMediaInfoKV.MatchString(s)
	urlMatches := reDescURL.FindAllString(s, -1)
	noticeMatches := reDescNoticeBoiler.FindAllString(s, -1)
	hasDivider := reDescDividerLine.MatchString(s)
	hasEmail := reDescEmail.MatchString(s)

	isBloatedPost := hasMediaInfo ||
		len(urlMatches) >= 2 ||
		len(noticeMatches) >= 2 ||
		(len(noticeMatches) >= 1 && (len(urlMatches) >= 1 || hasEmail || hasDivider || origRuneLen > 120)) ||
		(hasDivider && origRuneLen > 160) ||
		origRuneLen > 280

	// 正常 PT 站短副标题：未命中任何 BT 发帖公告/MediaInfo 信号，直接原样保留
	if !isBloatedPost {
		return s
	}

	// 1. 截断分隔线与 MediaInfo 参数表之后的全部内容
	cutIdx := len(s)
	if loc := reDescMediaInfoStart.FindStringIndex(s); loc != nil && loc[0] < cutIdx {
		cutIdx = loc[0]
	}
	if loc := reDescDividerLine.FindStringIndex(s); loc != nil && loc[0] < cutIdx {
		cutIdx = loc[0]
	}
	head := strings.TrimSpace(s[:cutIdx])
	if head == "" {
		return ""
	}

	// 2. 逐行过滤残留的 URL、邮箱、字幕组公告、★宣传条、MediaInfo 键值对
	lines := strings.Split(head, "\n")
	kept := make([]string, 0, len(lines))
	for _, ln := range lines {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		if reDescDividerLine.MatchString(ln) || reDescMediaInfoKV.MatchString(ln) || reDescMediaInfoStart.MatchString(ln) {
			continue
		}
		if reDescURL.MatchString(ln) || reDescEmail.MatchString(ln) || reDescNoticeBoiler.MatchString(ln) || reDescEmptyHeading.MatchString(ln) || reDescCNSpecKV.MatchString(ln) {
			continue
		}
		// 公开 BT 站单行连写「★官网 ... 说明: 1. ...」
		if reDescStarPromoPref.MatchString(ln) && (len([]rune(ln)) > 24 || strings.Contains(ln, "字幕组") || strings.Contains(ln, "官网") || strings.Contains(ln, "说明")) {
			continue
		}
		kept = append(kept, ln)
		if len(kept) >= 2 {
			break
		}
	}
	cleaned := strings.TrimSpace(strings.Join(kept, "\n"))
	if cleaned == "" {
		return ""
	}

	// 3. 若源文本是明确的 BT 公告/MediaInfo 帖子且残余仍过长或含碎片套话，直接清空避免污染卡片
	cleanedRunes := []rune(cleaned)
	if (hasMediaInfo || len(urlMatches) >= 2 || len(noticeMatches) >= 1) && len(cleanedRunes) > 140 {
		return ""
	}
	if len(cleanedRunes) > 180 {
		return strings.TrimSpace(string(cleanedRunes[:180])) + "..."
	}
	return cleaned
}

// CleanTorrentDescriptionForDisplay 专用于通知卡片与展示层的二次描述净化：
//  1. 先剔除公开 BT 站的冗长公告、做种说明与 MediaInfo dump；
//  2. 若净化后的描述仅是对 torrentTitle 或 mediaTitle 的纯复读（未提供任何新信息，如 Anibt 只填中文片名），返回空串隐藏冗余行；
//  3. 限制展示长度上限（160 字符），防止超长描述撑爆 Telegram 卡片。
func CleanTorrentDescriptionForDisplay(desc, torrentTitle, mediaTitle string) string {
	cleaned := cleanBloatedRSSDescription(stripRSSHTML(desc))
	if cleaned == "" {
		return ""
	}
	normDesc := normalizeDescCompareKey(cleaned)
	if normDesc == "" {
		return ""
	}
	if normTitle := normalizeDescCompareKey(torrentTitle); normTitle != "" {
		if normDesc == normTitle || strings.Contains(normTitle, normDesc) {
			return ""
		}
	}
	if normMedia := normalizeDescCompareKey(mediaTitle); normMedia != "" {
		if normDesc == normMedia || strings.Contains(normMedia, normDesc) {
			return ""
		}
	}
	runes := []rune(cleaned)
	if len(runes) > 160 {
		return strings.TrimSpace(string(runes[:160])) + "..."
	}
	return cleaned
}

// normalizeDescCompareKey 提取用于去重比较的字母/数字/汉字骨架，忽略空格与常见标点符号。
func normalizeDescCompareKey(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}
