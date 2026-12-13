package metadata

import (
	"context"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

const (
	recognizePosCacheTTL = 24 * time.Hour
	recognizeNegCacheTTL = 30 * time.Minute
	recognizeCacheMax    = 4096
)

var (
	reLeadingBracketTag  = regexp.MustCompile(`^(?:\[[^\]]{1,48}\]|【[^】]{1,48}】)\s*`)
	reTrailingBracketTag = regexp.MustCompile(`\s*(?:\[[^\]]{1,48}\]|【[^】]{1,48}】)$`)
	reEpisodeSuffixNoise = regexp.MustCompile(`(?i)(?:^|[\s._-])(?:S\d{1,2}E\d{1,4}(?:[-~]E?\d{1,4})?|(?:EP|E)\d{1,4}(?:[-~](?:EP|E)?\d{1,4})?|第\s*\d{1,4}\s*[集话話期回])$`)
)

type recognizeCacheEntry struct {
	res       *ScrapeResult
	negative  bool
	expiresAt time.Time
}

type recognizeCache struct {
	lru *ttlLRUCache[recognizeCacheEntry]
}

func newRecognizeCache() *recognizeCache {
	return newRecognizeCacheWithCap(recognizeCacheMax)
}

func newRecognizeCacheWithCap(capacity int) *recognizeCache {
	return &recognizeCache{lru: newTTLLRUCache[recognizeCacheEntry](capacity)}
}

func (c *recognizeCache) get(key string) (*ScrapeResult, bool) {
	if c == nil || c.lru == nil || key == "" {
		return nil, false
	}
	ent, ok := c.lru.get(key)
	if !ok {
		return nil, false
	}
	if ent.negative || ent.res == nil {
		return nil, true
	}
	return cloneScrapeResult(ent.res), true
}

func (c *recognizeCache) set(key string, res *ScrapeResult, ttl time.Duration) {
	if c == nil || c.lru == nil || key == "" || ttl <= 0 {
		return
	}
	if res == nil {
		c.lru.set(key, recognizeCacheEntry{negative: true, expiresAt: time.Now().Add(ttl)}, ttl)
		return
	}
	c.lru.set(key, recognizeCacheEntry{res: cloneScrapeResult(res), expiresAt: time.Now().Add(ttl)}, ttl)
}

func (c *recognizeCache) clear() {
	if c == nil || c.lru == nil {
		return
	}
	c.lru.clear()
}

// ClearRecognizeCache 清空识别缓存、详情缓存与 TMDB 底层缓存（供系统缓存清理面板调用）。
func (a *Aggregator) ClearRecognizeCache() {
	if a == nil {
		return
	}
	if a.recogCache != nil {
		a.recogCache.clear()
	}
	if a.detailCache != nil {
		a.detailCache.clear()
	}
	if a.tmdb != nil {
		a.tmdb.ClearCache()
	}
}

// normRecognizeTitle 归一化识别查询片名（剥离字幕组方括号与明确集号后缀后做繁简/大小写/标点归一），
// 仅在剥离后仍有实质片名时生效，防止误伤《【我推的孩子】》或《复仇者联盟5》等固有片名。
func normRecognizeTitle(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	for {
		next := strings.TrimSpace(reLeadingBracketTag.ReplaceAllString(s, ""))
		if next == s || len([]rune(normTitleKey(next))) < 2 {
			break
		}
		s = next
	}
	for {
		next := strings.TrimSpace(reTrailingBracketTag.ReplaceAllString(s, ""))
		if next == s || len([]rune(normTitleKey(next))) < 2 {
			break
		}
		s = next
	}
	if stripped := strings.TrimSpace(reEpisodeSuffixNoise.ReplaceAllString(s, "")); stripped != s && len([]rune(normTitleKey(stripped))) >= 2 {
		s = stripped
	}
	return normTitleKey(s)
}

// buildRecognizeCacheKey 生成剔除 Episode 与字幕组噪声的识别映射归一化缓存键。
func buildRecognizeCacheKey(q ScrapeQuery) string {
	season := max(0, q.Season)
	year := extractYearStr(q.Year)
	if year == "" {
		year = strings.TrimSpace(q.Year)
	}
	parts := []string{
		normRecognizeTitle(q.Title),
		normRecognizeTitle(q.CNName),
		normRecognizeTitle(q.ENName),
		normRecognizeTitle(q.SubtitleCNName),
		normRecognizeTitle(q.OriginalTitle),
		year,
		strings.ToLower(strings.TrimSpace(string(q.MediaType))),
		strconv.Itoa(season),
		strings.ToLower(strings.TrimSpace(q.Language)),
	}
	if q.TMDBID > 0 || q.IMDBID != "" || q.TVDBID != "" || q.DoubanID != "" || q.BangumiID > 0 || q.AniListID > 0 || q.EpisodeGroup != "" {
		parts = append(parts,
			strconv.Itoa(q.TMDBID),
			strings.ToLower(strings.TrimSpace(q.IMDBID)),
			strings.TrimSpace(q.TVDBID),
			strings.TrimSpace(q.DoubanID),
			strconv.Itoa(q.BangumiID),
			strconv.Itoa(q.AniListID),
			strings.TrimSpace(q.EpisodeGroup),
		)
	}
	return strings.Join(parts, "|")
}

func buildDetailScrapeCacheKey(q ScrapeQuery) string {
	return strings.Join([]string{
		buildRecognizeCacheKey(q),
		strconv.FormatBool(q.IncludeCalendar),
		strconv.FormatBool(q.RecognizeMode),
		strconv.FormatBool(q.Lightweight),
	}, "|")
}

// 影视常见繁→简高频映射表（零外部依赖，严格去重且仅收录繁简异形字，消除繁简差异导致的标题漏匹配）
var tradToSimpMap = map[rune]rune{
	'國': '国', '際': '际', '愛': '爱', '夢': '梦', '龍': '龙', '風': '风', '雲': '云', '語': '语',
	'劍': '剑', '滅': '灭', '進': '进', '擊': '击', '轉': '转', '無': '无', '職': '职', '偵': '侦',
	'傳': '传', '說': '说', '戰': '战', '爭': '争', '記': '记', '錄': '录', '東': '东', '電': '电',
	'視': '视', '劇': '剧', '畫': '画', '萬': '万', '歲': '岁', '與': '与', '為': '为', '這': '这',
	'個': '个', '會': '会', '來': '来', '時': '时', '間': '间', '開': '开', '關': '关', '門': '门',
	'裡': '里', '裏': '里', '邊': '边', '過': '过', '還': '还', '對': '对', '從': '从', '後': '后',
	'發': '发', '現': '现', '實': '实', '體': '体', '係': '系', '統': '统', '經': '经', '歷': '历',
	'點': '点', '線': '线', '號': '号', '碼': '码', '雙': '双', '單': '单', '層': '层', '質': '质',
	'級': '级', '別': '别', '類': '类', '組': '组', '織': '织', '製': '制', '譯': '译', '簡': '简',
	'蓮': '莲', '殼': '壳', '機': '机', '動': '动', '隊': '队', '俠': '侠', '盜': '盗', '賊': '贼',
	'復': '复', '聯': '联', '詭': '诡', '異': '异', '殺': '杀', '獵': '猎', '獸': '兽', '靈': '灵',
	'聖': '圣', '宮': '宫', '歸': '归', '離': '离', '絕': '绝', '終': '终', '結': '结', '續': '续',
	'話': '话', '場': '场', '紀': '纪', '銀': '银', '鐵': '铁', '鋼': '钢', '紅': '红', '藍': '蓝',
	'綠': '绿', '黃': '黄', '葉': '叶', '櫻': '樱', '鈴': '铃', '氣': '气', '聲': '声', '聽': '听',
	'見': '见', '覺': '觉', '鏡': '镜', '謎': '谜', '惡': '恶', '懲': '惩', '罰': '罚', '贖': '赎',
	'護': '护', '衛': '卫', '師': '师', '長': '长', '學': '学', '園': '园', '團': '团', '樂': '乐',
	'戲': '戏', '藝': '艺', '術': '术', '館': '馆', '樓': '楼', '閣': '阁', '島': '岛', '嶼': '屿',
	'灣': '湾', '鎮': '镇', '鄉': '乡', '莊': '庄', '亞': '亚', '歐': '欧', '華': '华', '漢': '汉',
	'軍': '军', '將': '将', '帥': '帅', '騎': '骑', '槍': '枪', '砲': '炮', '艦': '舰', '飛': '飞',
	'車': '车', '輪': '轮', '橋': '桥', '網': '网', '絡': '络', '數': '数', '據': '据', '寶': '宝',
	'貝': '贝', '庫': '库', '廳': '厅', '廚': '厨', '醫': '医', '藥': '药', '傷': '伤', '運': '运',
	'願': '愿', '計': '计', '劃': '划', '謀': '谋', '勝': '胜', '負': '负', '輸': '输', '贏': '赢',
	'驚': '惊', '懼': '惧', '懸': '悬', '獄': '狱', '脫': '脱', '蹤': '踪', '尋': '寻', '遺': '遗',
	'憶': '忆', '懷': '怀', '戀': '恋', '親': '亲', '屬': '属', '姊': '姐', '爺': '爷', '媽': '妈',
	'兒': '儿', '孫': '孙', '婦': '妇', '貓': '猫', '獅': '狮', '鳥': '鸟', '魚': '鱼', '蟲': '虫',
	'馬': '马', '驢': '驴', '豬': '猪', '雞': '鸡', '鴨': '鸭', '鵝': '鹅', '樹': '树', '種': '种',
	'陽': '阳', '陰': '阴', '霧': '雾', '閃': '闪', '燦': '灿', '爛': '烂', '輝': '辉', '響': '响',
	'應': '应', '該': '该', '當': '当', '雖': '虽', '卻': '却', '僅': '仅', '獨': '独', '靜': '静',
	'寧': '宁', '穩': '稳', '變': '变', '換': '换', '斷': '断', '壞': '坏', '毀': '毁', '創': '创',
	'設': '设', '構': '构', '築': '筑', '裝': '装', '備': '备', '飾': '饰', '標': '标', '準': '准',
	'規': '规', '則': '则', '條': '条', '約': '约', '權': '权', '義': '义', '務': '务', '責': '责',
	'選': '选', '擇': '择', '決': '决', '議': '议', '論': '论', '談': '谈', '詞': '词', '書': '书',
	'冊': '册', '頁': '页', '張': '张', '圖': '图', '證': '证', '驗': '验', '試': '试', '測': '测',
	'評': '评', '價': '价', '錢': '钱', '幣': '币', '財': '财', '窮': '穷', '貧': '贫', '貴': '贵',
	'賤': '贱', '買': '买', '賣': '卖', '貿': '贸', '業': '业', '產': '产', '廠': '厂', '農': '农',
	'漁': '渔', '礦': '矿', '熱': '热', '溫': '温', '凍': '冻', '煙': '烟', '塵': '尘', '巖': '岩',
	'嶽': '岳', '嶺': '岭', '峽': '峡', '淵': '渊', '濤': '涛', '湧': '涌', '粵': '粤', '閩': '闽',
	'滬': '沪', '臺': '台', '韓': '韩', '鮮': '鲜', '緬': '缅', '鐘': '钟', '錶': '表', '齡': '龄',
	'壽': '寿', '慶': '庆', '餘': '余', '遊': '游', '滸': '浒', '瘋': '疯', '飆': '飙', '讓': '让',
	'彈': '弹', '著': '着', '鍊': '炼', '迴': '回', '鏈': '链', '鋸': '锯', '諜': '谍', '飯': '饭',
	'膽': '胆', '黨': '党', '萊': '莱', '於': '于', '檔': '档', '寵': '宠', '頭': '头', '釐': '厘',
	'蒼': '苍', '鷺': '鹭', '爾': '尔', '螢': '萤', '魯': '鲁', '獻': '献', '滾': '滚', '敗': '败',
	'瑪': '玛', '奧': '奥', '滿': '满', '燙': '烫', '馳': '驰', '鬧': '闹', '節': '节', '隱': '隐',
	'騷': '骚', '輻': '辐', '紙': '纸', '魷': '鱿', '寫': '写', '讀': '读', '榮': '荣',
}

// simpToTradSafeMap 从 tradToSimpMap 自动派生的一对一确定简→繁映射（剔除一对多歧义字，供 TMDB 港台繁体条目回退搜索）。
var simpToTradSafeMap = func() map[rune]rune {
	counts := make(map[rune]int, len(tradToSimpMap))
	for _, s := range tradToSimpMap {
		counts[s]++
	}
	rev := make(map[rune]rune, len(tradToSimpMap))
	for t, s := range tradToSimpMap {
		if counts[s] == 1 && t != s {
			rev[s] = t
		}
	}
	return rev
}()

func toTraditionalZHSafe(s string) string {
	if s == "" {
		return ""
	}
	changed := false
	rs := []rune(s)
	for i, r := range rs {
		if trad, ok := simpToTradSafeMap[r]; ok && trad != r {
			rs[i] = trad
			changed = true
		}
	}
	if !changed {
		return s
	}
	return string(rs)
}

func toSimplifiedZH(s string) string {
	if s == "" {
		return ""
	}
	changed := false
	rs := []rune(s)
	for i, r := range rs {
		if simp, ok := tradToSimpMap[r]; ok && simp != r {
			rs[i] = simp
			changed = true
		}
	}
	if !changed {
		return s
	}
	return string(rs)
}

// normTitleKey 将任意中/英/日标题归一化为无标点、简中、小写紧凑串，供精准消歧比对。
func normTitleKey(s string) string {
	s = toSimplifiedZH(strings.TrimSpace(s))
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// extractSequelBaseAndNum 提取标题基础主干与末尾续集编号（如 "复仇者联盟5" -> ("复仇者联盟", 5)，"Dune: Part Two" / "Dune II" -> ("dune", 2)）。
// 严格排除 4 位年份、007/300/86 等固有数字片名及单词内字母，避免误切。
func extractSequelBaseAndNum(raw string) (baseKey string, seqNum int) {
	s := toSimplifiedZH(strings.TrimSpace(raw))
	if s == "" {
		return "", 0
	}
	s = strings.TrimRightFunc(s, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r)
	})
	if s == "" {
		return "", 0
	}
	rs := []rune(s)
	last := rs[len(rs)-1]
	romanUnicode := map[rune]int{
		'Ⅱ': 2, 'ⅱ': 2, 'Ⅲ': 3, 'ⅲ': 3, 'Ⅳ': 4, 'ⅳ': 4, 'Ⅴ': 5, 'ⅴ': 5,
		'Ⅵ': 6, 'ⅵ': 6, 'Ⅶ': 7, 'ⅶ': 7, 'Ⅷ': 8, 'ⅷ': 8, 'Ⅸ': 9, 'ⅸ': 9, 'Ⅹ': 10, 'ⅹ': 10,
	}
	if num, ok := romanUnicode[last]; ok && len(rs) >= 2 {
		if b := normTitleKey(string(rs[:len(rs)-1])); len([]rune(b)) >= 2 {
			return b, num
		}
	}
	cnOrd := map[string]int{
		"2": 2, "3": 3, "4": 4, "5": 5, "6": 6, "7": 7, "8": 8, "9": 9, "10": 10,
		"二": 2, "两": 2, "三": 3, "四": 4, "五": 5, "六": 6, "七": 7, "八": 8, "九": 9, "十": 10,
	}
	for tok, num := range cnOrd {
		suffix := "第" + tok + "部"
		if strings.HasSuffix(s, suffix) {
			if b := normTitleKey(strings.TrimSuffix(s, suffix)); len([]rune(b)) >= 2 {
				return b, num
			}
		}
	}
	low := strings.ToLower(s)
	fields := strings.FieldsFunc(low, func(r rune) bool {
		return unicode.IsSpace(r) || r == ':' || r == '：' || r == '-' || r == '_' || r == '.'
	})
	if len(fields) >= 2 {
		lastTok := fields[len(fields)-1]
		romanWord := map[string]int{
			"ii": 2, "iii": 3, "iv": 4, "v": 5, "vi": 6, "vii": 7, "viii": 8,
		}
		wordNum := map[string]int{
			"2": 2, "3": 3, "4": 4, "5": 5, "6": 6, "7": 7, "8": 8, "9": 9,
			"ii": 2, "iii": 3, "iv": 4, "v": 5, "vi": 6,
			"two": 2, "three": 3, "four": 4, "five": 5,
		}
		if len(fields) >= 3 && fields[len(fields)-2] == "part" {
			if num, ok := wordNum[lastTok]; ok {
				if b := normTitleKey(strings.Join(fields[:len(fields)-2], " ")); len([]rune(b)) >= 2 {
					return b, num
				}
			}
		}
		if num, ok := romanWord[lastTok]; ok {
			if b := normTitleKey(strings.Join(fields[:len(fields)-1], " ")); len([]rune(b)) >= 2 {
				return b, num
			}
		}
	}
	// 末尾阿拉伯数字 2..9（要求前面不是数字且剩余主干至少 2 字符，自然避开 2049/1984/007/86/300）
	if last >= '2' && last <= '9' && len(rs) >= 3 {
		prev := rs[len(rs)-2]
		if prev < '0' || prev > '9' {
			if b := normTitleKey(string(rs[:len(rs)-1])); len([]rune(b)) >= 2 {
				return b, int(last - '0')
			}
		}
	}
	return normTitleKey(s), 0
}

func buildRecognizeKeywords(q ScrapeQuery) []string {
	primary, _ := buildRecognizeKeywordPlan(q)
	return primary
}

// buildRecognizeKeywordPlan 生成主识别词表（参与查询与标题评分）与超长词/繁体兜底前缀（仅用于 TMDB 搜索扩展，绝不污染评分池）。
func buildRecognizeKeywordPlan(q ScrapeQuery) (primary []string, searchFallbacks []string) {
	raw := []string{
		q.CNName,
		toSimplifiedZH(q.CNName),
		q.SubtitleCNName,
		toSimplifiedZH(q.SubtitleCNName),
		q.Title,
		toSimplifiedZH(q.Title),
		q.ENName,
		q.OriginalTitle,
	}
	// 对带冒号/波浪号/横杠的复合片名（如 "无职转生：到了异世界就拿出真本事"）提取主标题前缀做二级回退
	var extra []string
	var prefixOnly []string
	for _, s := range raw {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if containsCJK(s) {
			if trad := toTraditionalZHSafe(s); trad != "" && trad != s {
				prefixOnly = append(prefixOnly, trad)
			}
		}
		for _, sep := range []string{"：", ":", "～", "~", " - ", " / "} {
			if idx := strings.Index(s, sep); idx > 0 {
				prefix := strings.TrimSpace(s[:idx])
				if len([]rune(prefix)) >= 2 {
					extra = append(extra, prefix)
				}
			}
		}
		// 英文/罗马音多词超长片名（如 "Mushoku Tensei Jobless Reincarnation"）仅提取前 2 词做搜索扩展，
		// 严禁切末尾词（如 "Seihantai Na Kimi To Boku" 切出 "To Boku" 会招来山寨片误配！）且不进入 normKws。
		if isASCII(s) {
			fields := strings.Fields(s)
			if len(fields) >= 4 {
				prefixOnly = append(prefixOnly, strings.Join(fields[:2], " "))
			}
		}
	}
	dedupeList := func(items []string, skip map[string]struct{}) []string {
		out := make([]string, 0, len(items))
		for _, s := range items {
			trimmed := strings.TrimSpace(s)
			if len([]rune(trimmed)) < 1 {
				continue
			}
			key := strings.ToLower(trimmed)
			if _, dup := skip[key]; dup {
				continue
			}
			skip[key] = struct{}{}
			out = append(out, trimmed)
		}
		return out
	}
	seen := make(map[string]struct{}, len(raw)+len(extra)+len(prefixOnly))
	primary = dedupeList(append(raw, extra...), seen)
	searchFallbacks = dedupeList(prefixOnly, seen)
	return primary, searchFallbacks
}

// scoreDiscoverCandidate 计算单条 TMDB 候选与查询的多维联合得分（标题匹配 + 续集编号一致性 + 年份/续季/长番容差 + 类型硬互斥 + 人气投票消歧）。
func scoreDiscoverCandidate(it DiscoverItem, normKeywords []string, extraAliases []string, wantYear int, wantType domain.MediaType, season int, episode int) (total float64, titleScore float64) {
	type titleEntry struct {
		raw  string
		norm string
		base string
		seq  int
	}
	candEntries := make([]titleEntry, 0, 4+len(extraAliases))
	candSeen := make(map[string]struct{}, 4+len(extraAliases))
	appendEntry := func(s string) {
		if k := normTitleKey(s); k != "" {
			if _, ok := candSeen[k]; ok {
				return
			}
			candSeen[k] = struct{}{}
			base, seq := extractSequelBaseAndNum(s)
			candEntries = append(candEntries, titleEntry{raw: s, norm: k, base: base, seq: seq})
		}
	}
	for _, s := range []string{it.Title, it.OriginalTitle, it.EnTitle} {
		appendEntry(s)
	}
	for _, alias := range it.AltTitles {
		appendEntry(alias)
	}
	for _, alias := range extraAliases {
		appendEntry(alias)
	}
	if len(candEntries) == 0 {
		return -100, 0
	}

	// 1. 标题匹配分（精确=20，前缀/强包含按覆盖比 8~16；严格阻断续集编号冲突如 "复仇者联盟5" vs "复仇者联盟"）
	sequelConflictOnly := false
	exactMatched := false
	for _, kw := range normKeywords {
		if len([]rune(kw)) == 0 {
			continue
		}
		kwRunes := len([]rune(kw))
		kwBase, kwSeq := extractSequelBaseAndNum(kw)
		for _, ce := range candEntries {
			ck := ce.norm
			ckRunes := len([]rune(ck))
			if kw == ck {
				if titleScore < 20 {
					titleScore = 20
				}
				exactMatched = true
				break
			}
			// 若查询与候选同主干但续集编号不同（如 复仇者联盟5 vs 复仇者联盟 / 沙丘2 vs 沙丘），禁止按前缀给高分
			if kwBase != "" && kwBase == ce.base && kwSeq != ce.seq {
				sequelConflictOnly = true
				continue
			}
			// 前缀匹配或包含匹配
			if strings.HasPrefix(ck, kw) || strings.HasPrefix(kw, ck) {
				minLen := min(kwRunes, ckRunes)
				maxLen := max(kwRunes, ckRunes)
				ratio := float64(minLen) / float64(maxLen)
				// 例："你的名字" vs "你的名字特摄" 覆盖比 4/6=0.67 得 13.3 分；"你的名字" vs "你的名字" 得 20 分
				sc := 8.0 + ratio*8.0
				if sc > titleScore {
					titleScore = sc
				}
			} else if kwRunes >= 3 && (strings.Contains(ck, kw) || strings.Contains(kw, ck)) {
				minLen := min(kwRunes, ckRunes)
				maxLen := max(kwRunes, ckRunes)
				ratio := float64(minLen) / float64(maxLen)
				sc := 5.0 + ratio*6.0
				if sc > titleScore {
					titleScore = sc
				}
			}
		}
	}
	// 无任何标题匹配分（纯靠外部搜出来但字段语言不同，如英文查中文接口返回日/中片名）：给极低基线，优先让双语/中文命中胜出
	total = titleScore
	if sequelConflictOnly && !exactMatched && titleScore < 16 {
		total -= 12.0
	}

	// 2. 年份匹配分（完整兼容续季 S02+ 播出年 >= 首播年，强化电影跨年惩罚；明确带年份时惩罚无年份空壳占位条目）
	candYear, _ := strconv.Atoi(extractYearStr(it.Year))
	if wantYear > 0 && candYear == 0 {
		total -= 4.0
	} else if wantYear > 0 && candYear > 0 {
		diff := candYear - wantYear
		absDiff := diff
		if absDiff < 0 {
			absDiff = -absDiff
		}
		if it.Type == domain.MediaTypeTV && (season >= 2 || episode >= 20) {
			// 续季或跨年长番剧集（如 无职转生 S03 2026 / 药屋少女 S01E59 2026 -> 首播 2023）：条目首播年理应 <= 当季年份
			if candYear <= wantYear && wantYear-candYear <= 15 {
				total += 4.5
			} else if candYear > wantYear+1 || wantYear-candYear > 15 {
				// 首播年晚于当季年份，或早于当季 15 年以上（如 2007 老日剧撞车 2026 翻拍动画 S02），明确扣分防翻拍误配
				total -= 8.0
			}
		} else {
			switch {
			case absDiff == 0:
				total += 8.0
			case absDiff == 1:
				total += 4.0
			case absDiff == 2:
				if it.Type == domain.MediaTypeMovie {
					total -= 2.0
				} else {
					total += 0.5
				}
			default:
				if it.Type == domain.MediaTypeMovie {
					total -= 14.0
				} else if candYear > wantYear+1 {
					total -= 10.0
				} else if absDiff >= 5 {
					// S01 明确携带年份时，距今 5 年以上的同名老剧/前作（如 2009 日剧 vs 2026 动画）强惩罚，防止靠罗马音字面命中反杀新番
					total -= 12.0
				} else {
					total -= 7.0
				}
			}
		}
	}

	// 3. 媒体类型强权重护栏（冲突扣 -14 分压制最大人气加分 10.5，杜绝同名热门电影反杀新剧集或反向错认）
	if wantType != "" && wantType != domain.MediaTypeUnknown {
		if it.Type == wantType {
			total += 4.0
		} else {
			total -= 14.0
		}
	}

	// 4. 人气 / 投票数联合消歧（解决同名神作 vs 冷门特摄/山寨重复条目！）
	if it.VoteCount > 0 {
		popBoost := math.Log10(float64(it.VoteCount+1)) * 2.5
		if popBoost > 10.5 {
			popBoost = 10.5
		}
		total += popBoost
	}
	if it.PosterPath != "" {
		total += 0.5
	} else if it.VoteCount == 0 {
		// 既无海报又零投票的典型 TMDB 未完善空壳/重复占位条目扣分，避免字面命中罗马音反杀正式主条目
		total -= 3.0
	}
	return total, titleScore
}

// resolveBestTMDBCandidate 执行多级回退、双语合并、官方别名核验与联合打分消歧，返回最高置信度的 TMDB 候选。
func (a *Aggregator) resolveBestTMDBCandidate(ctx context.Context, q ScrapeQuery) (*DiscoverItem, error) {
	best, _, err := a.resolveBestTMDBCandidateWithMeta(ctx, q)
	return best, err
}

func isFatalTMDBSearchErr(err error) bool {
	if err == nil {
		return false
	}
	low := strings.ToLower(err.Error())
	return strings.Contains(low, "429") || strings.Contains(low, "401") || strings.Contains(low, "403") || strings.Contains(low, "canceled") || strings.Contains(low, "deadline")
}

func (a *Aggregator) resolveBestTMDBCandidateWithMeta(ctx context.Context, q ScrapeQuery) (*DiscoverItem, string, error) {
	if a.tmdb == nil || !a.tmdb.IsConfigured() {
		return nil, "", nil
	}
	keywords, searchFallbacks := buildRecognizeKeywordPlan(q)
	if len(keywords) == 0 {
		return nil, "", nil
	}
	normKws := make([]string, 0, len(keywords))
	for _, kw := range keywords {
		if nk := normTitleKey(kw); nk != "" {
			normKws = append(normKws, nk)
		}
	}
	var bridgeNormKws []string
	wantYear, _ := strconv.Atoi(extractYearStr(q.Year))
	wantType := q.MediaType
	tmdbLang := a.tmdb.languageSnapshot()

	// 按 (type, tmdbID) 去重合并全部候选，把 en-US 英文标题合并到同一条目上解决非英语作品英文名丢失
	type candSlot struct {
		item  DiscoverItem
		order int
	}
	pool := make(map[string]*candSlot)
	altAliases := make(map[string][]string)
	altFetched := make(map[string]bool)
	seq := 0
	mergeItems := func(list []DiscoverItem) {
		for _, it := range list {
			if it.TMDBID <= 0 {
				continue
			}
			key := string(it.Type) + ":" + strconv.Itoa(it.TMDBID)
			if existing, ok := pool[key]; ok {
				if existing.item.EnTitle == "" && it.EnTitle != "" {
					existing.item.EnTitle = it.EnTitle
				}
				if existing.item.EnTitle == "" && isASCII(it.Title) {
					existing.item.EnTitle = it.Title
				}
				if !containsCJK(existing.item.Title) && containsCJK(it.Title) {
					existing.item.Title = it.Title
				}
				if existing.item.VoteCount < it.VoteCount {
					existing.item.VoteCount = it.VoteCount
				}
				if existing.item.PosterPath == "" && it.PosterPath != "" {
					existing.item.PosterPath = it.PosterPath
				}
			} else {
				cp := it
				seq++
				pool[key] = &candSlot{item: cp, order: seq}
			}
		}
	}

	pickFromPool := func() (*DiscoverItem, float64, float64) {
		scoreKws := normKws
		if len(bridgeNormKws) > 0 {
			scoreKws = make([]string, 0, len(normKws)+len(bridgeNormKws))
			scoreKws = append(scoreKws, normKws...)
			scoreKws = append(scoreKws, bridgeNormKws...)
		}
		var best *DiscoverItem
		bestScore := -1e9
		bestTitleScore := 0.0
		for key, slot := range pool {
			sc, ts := scoreDiscoverCandidate(slot.item, scoreKws, altAliases[key], wantYear, wantType, q.Season, q.Episode)
			if best == nil || sc > bestScore {
				cp := slot.item
				best = &cp
				bestScore = sc
				bestTitleScore = ts
			}
		}
		return best, bestScore, bestTitleScore
	}

	isWeakPlaceholder := func(it *DiscoverItem) bool {
		if it == nil {
			return false
		}
		if wantYear > 0 && extractYearStr(it.Year) == "" {
			return true
		}
		return it.PosterPath == "" && it.VoteCount == 0
	}

	hasRicherPeer := func(best *DiscoverItem) bool {
		if best == nil || len(pool) <= 1 {
			return false
		}
		for _, slot := range pool {
			if slot.item.TMDBID == best.TMDBID && slot.item.Type == best.Type {
				continue
			}
			if wantType != "" && wantType != domain.MediaTypeUnknown && slot.item.Type != wantType {
				continue
			}
			if !isWeakPlaceholder(&slot.item) {
				return true
			}
		}
		return false
	}

	isYearMismatchedCandidate := func(it *DiscoverItem) bool {
		if it == nil || wantYear <= 0 {
			return false
		}
		cy, _ := strconv.Atoi(extractYearStr(it.Year))
		if cy <= 0 {
			return true
		}
		if it.Type == domain.MediaTypeTV && (q.Season >= 2 || q.Episode >= 20) {
			return cy > wantYear+1 || wantYear-cy > 15
		}
		diff := cy - wantYear
		if diff < 0 {
			diff = -diff
		}
		return diff > 1
	}

	hasYearMatchedPeer := func(best *DiscoverItem) bool {
		if best == nil || wantYear <= 0 || len(pool) <= 1 {
			return false
		}
		for _, slot := range pool {
			if slot.item.TMDBID == best.TMDBID && slot.item.Type == best.Type {
				continue
			}
			if wantType != "" && wantType != domain.MediaTypeUnknown && slot.item.Type != wantType {
				continue
			}
			if !isYearMismatchedCandidate(&slot.item) && !isWeakPlaceholder(&slot.item) {
				return true
			}
		}
		return false
	}

	isConfidentEarlyStop := func(best *DiscoverItem, sc, ts float64) bool {
		if best == nil || ts < 18 || sc < 24 {
			return false
		}
		if wantType != "" && wantType != domain.MediaTypeUnknown && best.Type != wantType {
			return false
		}
		// 若当前领先者缺年份或属于无海报/零投票空壳占位，且池中仍有更完整候选，禁止早停截胡官方别名核验
		if isWeakPlaceholder(best) && (wantYear > 0 || hasRicherPeer(best)) {
			return false
		}
		// 明确带年份查询时（含 Movie 与 TV S01，以及超 15 年跨度的续季翻拍撞车），年份失配候选严禁早停，
		// 必须放行后续 official alternative_titles 与 AniList/Bangumi 桥接核验。
		if isYearMismatchedCandidate(best) {
			return false
		}
		return true
	}

	maxSearchCalls := 16
	if q.RecognizeMode {
		maxSearchCalls = 10
	}
	searchCalls := 0
	transportErrs := 0
	anySearchSuccess := false
	aborted := false
	searchedKeys := make(map[string]bool, 12)
	var lastErr error

	runSearch := func(kw string, mt domain.MediaType, year string, lang string) {
		if aborted || ctx.Err() != nil || searchCalls >= maxSearchCalls {
			return
		}
		sk := strings.ToLower(strings.TrimSpace(kw)) + "|" + string(mt) + "|" + strings.TrimSpace(year) + "|" + lang
		if searchedKeys[sk] {
			return
		}
		searchedKeys[sk] = true
		searchCalls++
		list, err := a.tmdb.SearchWithLang(ctx, kw, mt, year, 1, lang)
		if err == nil {
			anySearchSuccess = true
			mergeItems(list)
			return
		}
		if strings.Contains(err.Error(), "HTTP 404") {
			// 若前面已有搜索接口正常响应，兜底端点的 404（如未实现 /search/multi 的测试桩）不视为故障也不触发熔断
			if !anySearchSuccess {
				lastErr = err
			}
			return
		}
		lastErr = err
		if ctx.Err() != nil || isFatalTMDBSearchErr(err) {
			aborted = true
			return
		}
		transportErrs++
		if q.RecognizeMode && transportErrs >= 2 {
			aborted = true
		}
	}

	searchWord := func(kw string, useType domain.MediaType) {
		if aborted || ctx.Err() != nil || searchCalls >= maxSearchCalls {
			return
		}
		asciiKW := isASCII(kw)
		switch useType {
		case domain.MediaTypeTV:
			// TV 剧集绝不硬传 first_air_date_year（彻底修复续季 S02+ 年份 ≠ 首播年导致搜空！）
			runSearch(kw, domain.MediaTypeTV, "", tmdbLang)
			if best, sc, ts := pickFromPool(); isConfidentEarlyStop(best, sc, ts) {
				return
			}
			if asciiKW {
				runSearch(kw, domain.MediaTypeTV, "", "en-US")
			}
		case domain.MediaTypeMovie:
			runSearch(kw, domain.MediaTypeMovie, q.Year, tmdbLang)
			if best, sc, ts := pickFromPool(); isConfidentEarlyStop(best, sc, ts) {
				return
			}
			if asciiKW {
				runSearch(kw, domain.MediaTypeMovie, q.Year, "en-US")
				if best, sc, ts := pickFromPool(); isConfidentEarlyStop(best, sc, ts) {
					return
				}
			}
			// 若带年份无结果或得分低，去掉年份兜底（兼容 ±1 年发行误差）
			if _, sc, ts := pickFromPool(); ts < 16 || sc < 20 {
				runSearch(kw, domain.MediaTypeMovie, "", tmdbLang)
			}
		default:
			// Unknown 类型：有年份先查 movie(year) + multi，英文词补充 en-US 双语对齐
			if wantYear > 0 {
				runSearch(kw, domain.MediaTypeMovie, q.Year, tmdbLang)
				if best, sc, ts := pickFromPool(); isConfidentEarlyStop(best, sc, ts) {
					return
				}
				if asciiKW {
					runSearch(kw, domain.MediaTypeMovie, q.Year, "en-US")
					if best, sc, ts := pickFromPool(); isConfidentEarlyStop(best, sc, ts) {
						return
					}
				}
			}
			if _, sc, ts := pickFromPool(); ts < 18 || sc < 22 {
				runSearch(kw, domain.MediaTypeUnknown, "", tmdbLang)
				if best, sc, ts := pickFromPool(); isConfidentEarlyStop(best, sc, ts) {
					return
				}
				if asciiKW {
					runSearch(kw, domain.MediaTypeUnknown, "", "en-US")
				}
			}
		}
	}

	// 执行分级查询：按候选词优先级逐一试探，命中高置信度结果立即早停（平均仅 1~2 次 HTTP！）
	maxRounds := min(len(keywords), 5)
	if q.RecognizeMode {
		maxRounds = min(len(keywords), 4)
	}
	for idx := 0; idx < maxRounds && !aborted && searchCalls < maxSearchCalls; idx++ {
		searchWord(keywords[idx], wantType)
		if best, sc, ts := pickFromPool(); isConfidentEarlyStop(best, sc, ts) {
			return best, "", nil
		}
	}

	// 超长英文/罗马音前缀与繁体别名搜库兜底（仅检索扩展，绝不加入 normKws 评分）
	if !aborted && searchCalls < maxSearchCalls && len(searchFallbacks) > 0 {
		fbLimit := min(len(searchFallbacks), 3)
		if q.RecognizeMode {
			fbLimit = min(len(searchFallbacks), 2)
		}
		if _, _, ts := pickFromPool(); len(pool) == 0 || ts < 8 {
			for idx := 0; idx < fbLimit && !aborted && searchCalls < maxSearchCalls; idx++ {
				searchWord(searchFallbacks[idx], wantType)
				if best, sc, ts := pickFromPool(); isConfidentEarlyStop(best, sc, ts) {
					return best, "", nil
				}
			}
		}
	}

	// 拉取高潜候选的 TMDB alternative_titles 补全罗马音/多语言官方别名核验（解决 /search 接口不返回 Romaji 别名导致零分）
	enrichAltTitles := func() {
		if aborted || ctx.Err() != nil {
			return
		}
		type rankedKey struct {
			key   string
			slot  *candSlot
			score float64
		}
		candidates := make([]rankedKey, 0, len(pool))
		for key, slot := range pool {
			if altFetched[key] {
				continue
			}
			sc, _ := scoreDiscoverCandidate(slot.item, normKws, nil, wantYear, wantType, q.Season, q.Episode)
			candidates = append(candidates, rankedKey{key: key, slot: slot, score: sc})
		}
		if len(candidates) == 0 {
			return
		}
		sort.SliceStable(candidates, func(i, j int) bool {
			if candidates[i].score != candidates[j].score {
				return candidates[i].score > candidates[j].score
			}
			return candidates[i].slot.order < candidates[j].slot.order
		})
		limit := min(len(candidates), 4)
		if q.RecognizeMode {
			limit = min(len(candidates), 3)
		}
		var wg sync.WaitGroup
		var mu sync.Mutex
		for i := 0; i < limit; i++ {
			c := candidates[i]
			altFetched[c.key] = true
			wg.Add(1)
			go func(k string, it DiscoverItem) {
				defer wg.Done()
				aliases, err := a.tmdb.getAlternativeTitles(ctx, it.Type, it.TMDBID, q.ForceRefresh)
				if err != nil {
					if !strings.Contains(strings.ToLower(err.Error()), "404") {
						mu.Lock()
						if lastErr == nil {
							lastErr = err
						}
						mu.Unlock()
					}
					return
				}
				if len(aliases) == 0 {
					return
				}
				mu.Lock()
				altAliases[k] = aliases
				mu.Unlock()
			}(c.key, c.slot.item)
		}
		wg.Wait()
	}

	// 若已有候选但标题尚未命中官方别名，或当前领先者为缺年份/无海报零投票占位条目、或年份明显失配而池中存在年份匹配同伴，
	// 优先核验高潜候选的 alternative_titles（如日漫主条目的官方罗马音别名），防止空壳占位或同名老剧反杀正主
	if !aborted {
		if curBest, _, ts := pickFromPool(); len(pool) > 0 && (ts < 8 || (isWeakPlaceholder(curBest) && hasRicherPeer(curBest)) || (isYearMismatchedCandidate(curBest) && hasYearMatchedPeer(curBest))) {
			enrichAltTitles()
			if best, sc, bts := pickFromPool(); best != nil && bts >= 18 && sc >= 24 && !isWeakPlaceholder(best) && !isYearMismatchedCandidate(best) {
				return best, "", nil
			}
		}
	}

	// 兜底类型互纠：若最初限定了 TV 或 Movie 却未找到高置信候选，放开至 /search/multi 互纠一次（避免拆成 /search/movie）；
	// 但明确带有季/集号的 TV 查询且池中已有合理 TV 候选时，禁止引入电影污染结果。
	if !aborted && searchCalls < maxSearchCalls && (wantType == domain.MediaTypeTV || wantType == domain.MediaTypeMovie) {
		_, _, curTS := pickFromPool()
		allowMultiFallback := curTS < 12
		if wantType == domain.MediaTypeTV && (q.Season > 0 || q.Episode > 0) && curTS >= 8 {
			allowMultiFallback = false
		}
		if allowMultiFallback {
			runSearch(keywords[0], domain.MediaTypeUnknown, "", tmdbLang)
			if isASCII(keywords[0]) {
				runSearch(keywords[0], domain.MediaTypeUnknown, "", "en-US")
			}
			if _, _, ts := pickFromPool(); len(pool) > 0 && ts < 8 {
				enrichAltTitles()
				if best, sc, bts := pickFromPool(); best != nil && bts >= 18 && sc >= 24 && !isWeakPlaceholder(best) && !isYearMismatchedCandidate(best) {
					return best, "", nil
				}
			}
		}
	}

	// 若官方别名核验后仍未命中有效标题匹配（或仅命中空壳占位/年份失配的老剧），且查询含非 CJK 罗马音且非明确电影，通过 AniList / Bangumi 桥接原名与译名
	bangumiSearchedKW := ""
	if !aborted && searchCalls < maxSearchCalls {
		if curBest, _, ts := pickFromPool(); (ts < 8 || isWeakPlaceholder(curBest) || isYearMismatchedCandidate(curBest)) && wantType != domain.MediaTypeMovie && (a.anilist != nil || a.bangumi != nil) {
			asciiPrimary := ""
			for _, kw := range keywords {
				if isASCII(kw) {
					asciiPrimary = kw
					break
				}
			}
			if asciiPrimary != "" {
				var bridgeWG sync.WaitGroup
				var bridgeMu sync.Mutex
				bridgeQueries := make([]string, 0, 6)
				seenBridgeQ := make(map[string]struct{}, 6)
				addBridgeQuery := func(s string) {
					trimmed := strings.TrimSpace(s)
					if trimmed == "" {
						return
					}
					lk := strings.ToLower(trimmed)
					if _, ok := seenBridgeQ[lk]; ok {
						return
					}
					seenBridgeQ[lk] = struct{}{}
					bridgeQueries = append(bridgeQueries, trimmed)
				}

				if a.anilist != nil {
					bridgeWG.Add(1)
					go func() {
						defer bridgeWG.Done()
						items, err := a.anilist.SearchAnime(ctx, asciiPrimary, 1, 5)
						if err != nil {
							return
						}
						bridgeMu.Lock()
						defer bridgeMu.Unlock()
						// 若 AniList 返回多部同罗马音作品且当前查询明确带年份，优先保留年份一致的候选，避免老版译名污染 bridgeNormKws
						matchedItems := make([]DiscoverItem, 0, len(items))
						yearMatchedItems := make([]DiscoverItem, 0, len(items))
						for _, it := range items {
							// AniList 返回了明确可校验的 Romaji/English，先用原始 normKws 验证其确为目标作品
							_, its := scoreDiscoverCandidate(it, normKws, nil, wantYear, wantType, q.Season, q.Episode)
							if its < 8 {
								continue
							}
							matchedItems = append(matchedItems, it)
							if wantYear > 0 && !isYearMismatchedCandidate(&it) {
								yearMatchedItems = append(yearMatchedItems, it)
							}
						}
						selected := matchedItems
						if len(yearMatchedItems) > 0 {
							selected = yearMatchedItems
						}
						for _, it := range selected {
							addBridgeQuery(it.OriginalTitle)
							addBridgeQuery(it.Title)
							addBridgeQuery(it.EnTitle)
							for _, nkTarget := range []string{it.OriginalTitle, it.Title, it.EnTitle} {
								if nk := normTitleKey(nkTarget); nk != "" {
									bridgeNormKws = append(bridgeNormKws, nk)
								}
							}
						}
					}()
				}

				if a.bangumi != nil {
					bangumiSearchedKW = asciiPrimary
					bridgeWG.Add(1)
					go func() {
						defer bridgeWG.Done()
						items, err := a.bangumi.SearchSubjects(ctx, asciiPrimary, []int{2}, 5, 0)
						if err != nil {
							return
						}
						bridgeMu.Lock()
						defer bridgeMu.Unlock()
						count := 0
						for _, it := range items {
							if count >= 2 {
								break
							}
							if wantType != "" && wantType != domain.MediaTypeUnknown && it.Type != wantType {
								continue
							}
							// Bangumi 列表不直接附带 Romaji 字段，仅提取其原名/中文名去查询 TMDB，最终仍由 TMDB 官方别名与 normKws 交叉核验！
							addBridgeQuery(it.OriginalTitle)
							addBridgeQuery(it.Title)
							count++
						}
					}()
				}
				bridgeWG.Wait()

				if len(bridgeQueries) > 0 {
					bridgeLimit := min(len(bridgeQueries), 4)
					if q.RecognizeMode {
						bridgeLimit = min(len(bridgeQueries), 2)
					}
					for _, bkw := range bridgeQueries[:bridgeLimit] {
						if aborted || searchCalls >= maxSearchCalls {
							break
						}
						searchWord(bkw, wantType)
					}
					enrichAltTitles()
				}
			}
		}
	}

	best, _, ts := pickFromPool()
	if best == nil {
		return nil, bangumiSearchedKW, lastErr
	}
	// 严格及格门禁：严禁在零/极低标题匹配（ts < 5）时仅凭同年份/同类型盲选错片；同时不吞掉上游搜索故障错误！
	if ts < 5 {
		return nil, bangumiSearchedKW, lastErr
	}
	return best, bangumiSearchedKW, nil
}
