package metadata

import (
	"context"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

const (
	recognizePosCacheTTL = 24 * time.Hour
	recognizeNegCacheTTL = 15 * time.Minute
	recognizeCacheMax    = 4096
)

type recognizeCacheEntry struct {
	res       *ScrapeResult
	expiresAt time.Time
}

type recognizeCache struct {
	mu      sync.RWMutex
	entries map[string]recognizeCacheEntry
}

func newRecognizeCache() *recognizeCache {
	return &recognizeCache{entries: make(map[string]recognizeCacheEntry, 256)}
}

func (c *recognizeCache) get(key string) (*ScrapeResult, bool) {
	if c == nil || key == "" {
		return nil, false
	}
	now := time.Now()
	c.mu.RLock()
	ent, ok := c.entries[key]
	c.mu.RUnlock()
	if !ok || now.After(ent.expiresAt) {
		return nil, false
	}
	return ent.res, true
}

func (c *recognizeCache) set(key string, res *ScrapeResult, ttl time.Duration) {
	if c == nil || key == "" {
		return
	}
	c.mu.Lock()
	if len(c.entries) >= recognizeCacheMax {
		// 简单半数淘汰防无界增长
		now := time.Now()
		for k, v := range c.entries {
			if now.After(v.expiresAt) || len(c.entries) > recognizeCacheMax/2 {
				delete(c.entries, k)
			}
		}
	}
	c.entries[key] = recognizeCacheEntry{
		res:       res,
		expiresAt: time.Now().Add(ttl),
	}
	c.mu.Unlock()
}

func (c *recognizeCache) clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.entries = make(map[string]recognizeCacheEntry, 256)
	c.mu.Unlock()
}

// ClearRecognizeCache 清空识别缓存（供系统缓存清理面板调用）。
func (a *Aggregator) ClearRecognizeCache() {
	if a != nil && a.recogCache != nil {
		a.recogCache.clear()
	}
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

func buildRecognizeKeywords(q ScrapeQuery) []string {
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
	// 对带冒号/波浪号/横杠的复合片名（如 "无职转生：到了异世界就拿出真本事" 或 "Mushoku Tensei Jobless Reincarnation"）提取主标题前缀做二级回退
	var extra []string
	for _, s := range raw {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		for _, sep := range []string{"：", ":", "～", "~", " - ", " / "} {
			if idx := strings.Index(s, sep); idx > 0 {
				prefix := strings.TrimSpace(s[:idx])
				if len([]rune(prefix)) >= 2 {
					extra = append(extra, prefix)
				}
			}
		}
		// 英文多词超长片名（如 "Mushoku Tensei Jobless Reincarnation"）提取前 2 词兜底（防缺冒号 TMDB 搜空）
		if isASCII(s) {
			fields := strings.Fields(s)
			if len(fields) >= 4 {
				extra = append(extra, strings.Join(fields[:2], " "))
				extra = append(extra, strings.Join(fields[len(fields)-2:], " "))
			}
		}
	}
	raw = append(raw, extra...)
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, s := range raw {
		trimmed := strings.TrimSpace(s)
		if len([]rune(trimmed)) < 1 {
			continue
		}
		key := strings.ToLower(trimmed)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

// scoreDiscoverCandidate 计算单条 TMDB 候选与查询的多维联合得分（标题匹配 + 年份/续季容差 + 类型匹配 + 人气投票消歧）。
func scoreDiscoverCandidate(it DiscoverItem, normKeywords []string, wantYear int, wantType domain.MediaType, season int) (total float64, titleScore float64) {
	candKeys := make([]string, 0, 4)
	for _, s := range []string{it.Title, it.OriginalTitle, it.EnTitle} {
		if k := normTitleKey(s); k != "" {
			candKeys = append(candKeys, k)
		}
	}
	if len(candKeys) == 0 {
		return -100, 0
	}

	// 1. 标题匹配分（精确=20，前缀/强包含按覆盖比 8~16）
	for _, kw := range normKeywords {
		if len([]rune(kw)) == 0 {
			continue
		}
		kwRunes := len([]rune(kw))
		for _, ck := range candKeys {
			ckRunes := len([]rune(ck))
			if kw == ck {
				if titleScore < 20 {
					titleScore = 20
				}
				break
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

	// 2. 年份匹配分（完整兼容续季 S02+ 播出年 >= 首播年！）
	candYear, _ := strconv.Atoi(extractYearStr(it.Year))
	if wantYear > 0 && candYear > 0 {
		diff := candYear - wantYear
		absDiff := diff
		if absDiff < 0 {
			absDiff = -absDiff
		}
		if it.Type == domain.MediaTypeTV && season >= 2 {
			// 续季剧集：条目首播年理应 <= 当季年份（如 无职转生 S03 2026 -> 首播 2021；现在就出发 S04 2026 -> 首播 2023）
			if candYear <= wantYear && wantYear-candYear <= 15 {
				total += 4.5
			} else if candYear > wantYear+1 {
				total -= 6.0
			}
		} else {
			switch {
			case absDiff == 0:
				total += 8.0
			case absDiff == 1:
				total += 4.0
			case absDiff == 2:
				total += 0.5
			default:
				if it.Type == domain.MediaTypeMovie {
					total -= 8.0
				} else if candYear > wantYear+1 {
					total -= 6.0
				} else {
					total -= 2.0
				}
			}
		}
	}

	// 3. 媒体类型匹配分
	if wantType != "" && wantType != domain.MediaTypeUnknown {
		if it.Type == wantType {
			total += 4.0
		} else {
			total -= 3.0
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
	}
	return total, titleScore
}

// resolveBestTMDBCandidate 执行多级回退、双语合并与联合打分消歧，返回最高置信度的 TMDB 候选。
func (a *Aggregator) resolveBestTMDBCandidate(ctx context.Context, q ScrapeQuery) (*DiscoverItem, error) {
	if a.tmdb == nil || !a.tmdb.IsConfigured() {
		return nil, nil
	}
	keywords := buildRecognizeKeywords(q)
	if len(keywords) == 0 {
		return nil, nil
	}
	normKws := make([]string, 0, len(keywords))
	for _, kw := range keywords {
		if nk := normTitleKey(kw); nk != "" {
			normKws = append(normKws, nk)
		}
	}
	wantYear, _ := strconv.Atoi(extractYearStr(q.Year))
	wantType := q.MediaType

	// 按 (type, tmdbID) 去重合并全部候选，把 en-US 英文标题合并到同一条目上解决非英语作品英文名丢失
	type candSlot struct {
		item DiscoverItem
	}
	pool := make(map[string]*candSlot)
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
				pool[key] = &candSlot{item: cp}
			}
		}
	}

	pickFromPool := func() (*DiscoverItem, float64, float64) {
		var best *DiscoverItem
		bestScore := -1e9
		bestTitleScore := 0.0
		for _, slot := range pool {
			sc, ts := scoreDiscoverCandidate(slot.item, normKws, wantYear, wantType, q.Season)
			if best == nil || sc > bestScore {
				cp := slot.item
				best = &cp
				bestScore = sc
				bestTitleScore = ts
			}
		}
		return best, bestScore, bestTitleScore
	}

	// 执行分级查询：按候选词优先级逐一试探，命中高置信度结果立即早停（平均仅 1~2 次 HTTP！）
	var lastErr error
	maxRounds := min(len(keywords), 5)
	for idx := 0; idx < maxRounds; idx++ {
		kw := keywords[idx]
		asciiKW := isASCII(kw)

		// 确定本轮查询的 TMDB 类型与年份策略
		switch wantType {
		case domain.MediaTypeTV:
			// TV 剧集绝不硬传 first_air_date_year（彻底修复续季 S02+ 年份 ≠ 首播年导致搜空！）
			if list, err := a.tmdb.SearchWithLang(ctx, kw, domain.MediaTypeTV, "", 1, a.tmdb.language); err == nil {
				mergeItems(list)
			} else {
				lastErr = err
			}
			if asciiKW {
				if enList, err := a.tmdb.SearchWithLang(ctx, kw, domain.MediaTypeTV, "", 1, "en-US"); err == nil {
					mergeItems(enList)
				}
			}
		case domain.MediaTypeMovie:
			if list, err := a.tmdb.SearchWithLang(ctx, kw, domain.MediaTypeMovie, q.Year, 1, a.tmdb.language); err == nil {
				mergeItems(list)
			} else {
				lastErr = err
			}
			if asciiKW {
				if enList, err := a.tmdb.SearchWithLang(ctx, kw, domain.MediaTypeMovie, q.Year, 1, "en-US"); err == nil {
					mergeItems(enList)
				}
			}
			// 若带年份无结果或得分低，去表年份兜底（兼容 ±1 年发行误差）
			if _, sc, ts := pickFromPool(); ts < 16 || sc < 20 {
				if list, err := a.tmdb.SearchWithLang(ctx, kw, domain.MediaTypeMovie, "", 1, a.tmdb.language); err == nil {
					mergeItems(list)
				}
			}
		default:
			// Unknown 类型：有年份先查 movie(year) + multi，英文词补充 en-US 双语对齐
			if wantYear > 0 {
				if list, err := a.tmdb.SearchWithLang(ctx, kw, domain.MediaTypeMovie, q.Year, 1, a.tmdb.language); err == nil {
					mergeItems(list)
				} else {
					lastErr = err
				}
				if asciiKW {
					if enList, err := a.tmdb.SearchWithLang(ctx, kw, domain.MediaTypeMovie, q.Year, 1, "en-US"); err == nil {
						mergeItems(enList)
					}
				}
			}
			if _, sc, ts := pickFromPool(); ts < 18 || sc < 22 {
				if list, err := a.tmdb.SearchWithLang(ctx, kw, domain.MediaTypeUnknown, "", 1, a.tmdb.language); err == nil {
					mergeItems(list)
				} else {
					lastErr = err
				}
				if asciiKW {
					if enList, err := a.tmdb.SearchWithLang(ctx, kw, domain.MediaTypeUnknown, "", 1, "en-US"); err == nil {
						mergeItems(enList)
					}
				}
			}
		}

		// 早停条件：标题精准命中（>=18）且总分高（>=24）直接返回，不浪费后续 HTTP
		if best, sc, ts := pickFromPool(); best != nil && ts >= 18 && sc >= 24 {
			return best, nil
		}
	}

	// 兜底类型互纠：若最初限定了 TV 或 Movie 却未找到高置信候选，放开至 /search/multi 互纠一次
	if wantType == domain.MediaTypeTV || wantType == domain.MediaTypeMovie {
		if _, _, ts := pickFromPool(); ts < 12 {
			if list, err := a.tmdb.SearchWithLang(ctx, keywords[0], domain.MediaTypeUnknown, "", 1, a.tmdb.language); err == nil {
				mergeItems(list)
			}
		}
	}

	best, sc, ts := pickFromPool()
	if best == nil {
		return nil, lastErr
	}
	// 及格分门槛：严禁在零标题匹配且总分极低时盲选 items[0] 乱配！
	if ts < 5 && sc < 12 {
		return nil, nil
	}
	return best, nil
}
