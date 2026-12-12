package chain

import (
	"regexp"
	"sort"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// SubscribeBackfillFields 定义下载后自动回填支持的 6 个标准字段（与原版 SubscribeDownloadBackfill 100% 对齐）。
var SubscribeBackfillFields = []string{
	"resolution",
	"quality",
	"effect",
	"web_source",
	"include",
	"sites",
}

// IsValidSubscribeBackfillField 判断字段名是否属于合法的下载后回填字段。
func IsValidSubscribeBackfillField(field string) bool {
	f := strings.TrimSpace(field)
	for _, allowed := range SubscribeBackfillFields {
		if f == allowed {
			return true
		}
	}
	return false
}

// RuleEnabled 返回分类自动填充规则是否启用（未显式传 enabled 时默认为 true）。
func (r SubscribeCategoryRule) RuleEnabled() bool {
	if r.Enabled == nil {
		return true
	}
	return *r.Enabled
}

// EffectiveType 返回归一化后的媒体类型（优先读原版 type，向下兼容旧 media_type；空表示不限）。
func (r SubscribeCategoryRule) EffectiveType() domain.MediaType {
	raw := strings.TrimSpace(r.Type)
	if raw == "" {
		raw = strings.TrimSpace(r.MediaType)
	}
	if raw == "" {
		return ""
	}
	return domain.NormalizeMediaType(raw)
}

// EffectiveCategories 返回去重后的适用二级分类列表（优先读原版 categories 切片，向下兼容旧单字符串 category）。
func (r SubscribeCategoryRule) EffectiveCategories() []string {
	var out []string
	seen := make(map[string]struct{})
	add := func(raw string) {
		v := strings.TrimSpace(raw)
		if v == "" {
			return
		}
		key := strings.ToLower(v)
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		out = append(out, v)
	}
	for _, c := range r.Categories {
		add(c)
	}
	if len(out) == 0 && strings.TrimSpace(r.Category) != "" {
		for _, part := range strings.FieldsFunc(r.Category, func(ch rune) bool {
			return ch == ',' || ch == '，' || ch == '/' || ch == '、'
		}) {
			add(part)
		}
	}
	return out
}

// MatchSubscribeCategoryRule 按规则顺序查找首条匹配当前媒体类型与二级分类的启用规则。
func MatchSubscribeCategoryRule(mtype domain.MediaType, category string, rules []SubscribeCategoryRule) *SubscribeCategoryRule {
	cat := strings.TrimSpace(category)
	if cat == "" || len(rules) == 0 {
		return nil
	}
	normType := ""
	if mtype != "" {
		normType = string(domain.NormalizeMediaType(string(mtype)))
	}
	for i := range rules {
		rule := rules[i]
		if !rule.RuleEnabled() {
			continue
		}
		if rt := rule.EffectiveType(); rt != "" && normType != "" && string(rt) != normType {
			continue
		}
		for _, rc := range rule.EffectiveCategories() {
			if strings.EqualFold(rc, cat) {
				matched := rule
				return &matched
			}
		}
	}
	return nil
}

// ExpandSubscribeSavePath 将保存路径中的 {name} 占位符替换为「片名 (年份)」或「片名」。
func ExpandSubscribeSavePath(tpl, name, year string) string {
	path := strings.TrimSpace(tpl)
	if path == "" {
		return ""
	}
	title := strings.TrimSpace(name)
	if title == "" || !strings.Contains(path, "{name}") {
		return path
	}
	yr := strings.TrimSpace(year)
	displayName := title
	if yr != "" && !strings.Contains(title, "("+yr+")") {
		displayName = title + " (" + yr + ")"
	}
	// 防止路径穿越符污染替换结果
	displayName = strings.NewReplacer("/", "_", "\\", "_", ":", "：", "*", "", "?", "", "\"", "", "<", "", ">", "", "|", "").Replace(displayName)
	return strings.ReplaceAll(path, "{name}", strings.TrimSpace(displayName))
}

// ApplySubscribeCategoryRule 按“只填充空字段、不覆盖用户显式传入”的原则，把命中的分类规则写入订阅对象。
func ApplySubscribeCategoryRule(sub *SubscribeRecord, rule *SubscribeCategoryRule) bool {
	if sub == nil || rule == nil {
		return false
	}
	applied := false
	if strings.TrimSpace(sub.Resolution) == "" && strings.TrimSpace(rule.Resolution) != "" {
		sub.Resolution = strings.TrimSpace(rule.Resolution)
		applied = true
	}
	if strings.TrimSpace(sub.Quality) == "" && strings.TrimSpace(rule.Quality) != "" {
		sub.Quality = strings.TrimSpace(rule.Quality)
		applied = true
	}
	if strings.TrimSpace(sub.Effect) == "" && strings.TrimSpace(rule.Effect) != "" {
		sub.Effect = strings.TrimSpace(rule.Effect)
		applied = true
	}
	if strings.TrimSpace(sub.Include) == "" && strings.TrimSpace(rule.Include) != "" {
		sub.Include = strings.TrimSpace(rule.Include)
		applied = true
	}
	if strings.TrimSpace(sub.Exclude) == "" && strings.TrimSpace(rule.Exclude) != "" {
		sub.Exclude = strings.TrimSpace(rule.Exclude)
		applied = true
	}
	if len(sub.Sites) == 0 && len(rule.Sites) > 0 {
		sub.Sites = append([]int64(nil), rule.Sites...)
		applied = true
	}
	if len(sub.FilterGroups) == 0 && len(rule.FilterGroups) > 0 {
		sub.FilterGroups = append([]string(nil), rule.FilterGroups...)
		applied = true
	}
	if strings.TrimSpace(sub.Downloader) == "" && strings.TrimSpace(rule.Downloader) != "" {
		sub.Downloader = strings.TrimSpace(rule.Downloader)
		applied = true
	}
	if strings.TrimSpace(sub.SavePath) == "" && strings.TrimSpace(rule.SavePath) != "" {
		sub.SavePath = ExpandSubscribeSavePath(rule.SavePath, sub.Name, sub.Year)
		applied = true
	}
	if !sub.BestVersion && rule.BestVersion {
		sub.BestVersion = true
		applied = true
	}
	if !sub.HoldForBestVersion && rule.HoldForBest {
		sub.HoldForBestVersion = true
		applied = true
	}
	return applied
}

type backfillOptionRule struct {
	re    *regexp.Regexp
	value string
}

var (
	backfillResolutions = []backfillOptionRule{
		{re: regexp.MustCompile(`(?i)4K|2160p|x2160`), value: `4K|2160p|x2160`},
		{re: regexp.MustCompile(`(?i)1080[pi]|x1080`), value: `1080[pi]|x1080`},
		{re: regexp.MustCompile(`(?i)720[pi]|x720`), value: `720[pi]|x720`},
	}
	backfillQualities = []backfillOptionRule{
		{re: regexp.MustCompile(`(?i)Remux`), value: `Remux`},
		{re: regexp.MustCompile(`(?i)Blu-?Ray`), value: `Blu-?Ray`},
		{re: regexp.MustCompile(`(?i)UHD|UltraHD`), value: `UHD|UltraHD`},
		{re: regexp.MustCompile(`(?i)WEB-?DL|WEB-?RIP`), value: `WEB-?DL|WEB-?RIP`},
		{re: regexp.MustCompile(`(?i)HDTV`), value: `HDTV`},
	}
	backfillEffects = []backfillOptionRule{
		{re: regexp.MustCompile(`(?i)Dolby[\s.-]*Vision|DOVI|(?:^|[^A-Za-z0-9])DV(?:$|[^A-Za-z0-9])`), value: `Dolby[\s.]+Vision|DOVI|[\s.]+DV[\s.]+`},
		{re: regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])HDR(?:$|[^A-Za-z0-9])|HDR10\+?`), value: `[\s.]+HDR[\s.]+|HDR10|HDR10\+`},
		{re: regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])SDR(?:$|[^A-Za-z0-9])`), value: `[\s.]+SDR[\s.]+`},
	}
	reHDRVividTitle = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])HDR[\s._-]*Vivid(?:$|[^A-Za-z0-9])`)
	reBackfillWeb   = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(CR|Crunchyroll|NF|Netflix|AMZN|Amazon|DSNP|ATVP|HMAX|MAX|HULU|B-Global|Bilibili|Baha|Bahamut|KKTV|ABEMA|MyVideo|friDay|IQ|iQIYI|YOUKU|MGTV|WeTV|Viu|Disney\+|AppleTV\+)(?:$|[^A-Za-z0-9])`)
	reControlChars  = regexp.MustCompile(`[\x00-\x1f\x7f]+`)
	reRegexMeta     = regexp.MustCompile(`([.^$*+?{}\[\]\\|()])`)
)

func matchBackfillOption(raw string, rules []backfillOptionRule) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	for _, r := range rules {
		if r.re.MatchString(s) {
			return r.value
		}
	}
	return ""
}

func matchesBackfillSource(pattern, rawTitle, rawContent string) bool {
	re, err := regexp.Compile("(?i)" + pattern)
	if err != nil {
		return false
	}
	if rawTitle != "" && re.MatchString(rawTitle) {
		return true
	}
	return rawContent != "" && re.MatchString(rawContent)
}

func cleanBackfillToken(raw string) string {
	s := reControlChars.ReplaceAllString(strings.TrimSpace(raw), " ")
	return strings.TrimSpace(s)
}

func extractBackfillWebSource(rawTitle, rawContent string) string {
	if rawTitle != "" {
		if m := reBackfillWeb.FindStringSubmatch(rawTitle); len(m) > 1 {
			return cleanBackfillToken(m[1])
		}
	}
	if rawContent != "" {
		if m := reBackfillWeb.FindStringSubmatch(rawContent); len(m) > 1 {
			return cleanBackfillToken(m[1])
		}
	}
	return ""
}

// BackfillSubscribeFromDownload 按原版 SubscribeDownloadBackfill 契约，在非洗版剧集下载后将指定空字段回填至订阅：
// 1. 仅填充订阅中原本为空的字段，绝不覆盖用户手填规则；
// 2. 分辨率/质量/特效映射为与订阅编辑下拉完全一致的正则选项，并验证与源种子标题自洽；
// 3. web_source 与 include 同时启用时按源标题中出现的先后顺序以 `.+` 拼接写入 sub.Include；
// 4. sites 仅在全局 RssSites 为空或包含当前下载站点时回填；
// 5. 返回实际发生回填的字段名列表，同步记录至 sub.Note["backfill_fields"]。
func BackfillSubscribeFromDownload(
	sub *SubscribeRecord,
	tor domain.TorrentInfo,
	parsed *domain.ParsedMedia,
	fields []string,
	rssSites []int64,
) []string {
	if sub == nil || parsed == nil || len(fields) == 0 {
		return nil
	}
	// 洗版订阅或非剧集跳过下载后回填，避免锁死升级范围
	if sub.BestVersion || sub.Type != domain.MediaTypeTV {
		return nil
	}

	fieldSet := make(map[string]bool, len(fields))
	for _, f := range fields {
		if k := strings.TrimSpace(f); k != "" {
			fieldSet[k] = true
		}
	}
	if len(fieldSet) == 0 {
		return nil
	}

	rawTitle := strings.TrimSpace(tor.Title)
	if rawTitle == "" {
		rawTitle = strings.TrimSpace(parsed.Title)
	}
	rawDesc := strings.TrimSpace(tor.Description)
	rawContent := rawTitle
	if rawDesc != "" {
		rawContent = strings.TrimSpace(rawTitle + " " + rawDesc)
	}

	var updated []string
	markBackfilled := func(field string) {
		updated = append(updated, field)
		if sub.Note == nil {
			sub.Note = make(map[string]any)
		}
		var list []string
		switch raw := sub.Note["backfill_fields"].(type) {
		case []string:
			list = append(list, raw...)
		case []any:
			for _, it := range raw {
				if s, ok := it.(string); ok && s != "" {
					list = append(list, s)
				}
			}
		}
		list = appendUniqueStr(list, field)
		sub.Note["backfill_fields"] = list
	}

	if fieldSet["resolution"] && strings.TrimSpace(sub.Resolution) == "" {
		if val := matchBackfillOption(parsed.ResourcePix, backfillResolutions); val != "" && matchesBackfillSource(val, rawTitle, rawContent) {
			sub.Resolution = val
			markBackfilled("resolution")
		}
	}

	if fieldSet["quality"] && strings.TrimSpace(sub.Quality) == "" {
		if val := matchBackfillOption(parsed.ResourceType, backfillQualities); val != "" && matchesBackfillSource(val, rawTitle, rawContent) {
			sub.Quality = val
			markBackfilled("quality")
		}
	}

	if fieldSet["effect"] && strings.TrimSpace(sub.Effect) == "" {
		val := matchBackfillOption(parsed.ResourceEffect, backfillEffects)
		// 二次防线：若原标题仅包含 HDR Vivid 拆词而无独立普通 HDR，禁止误填普通 HDR
		if val == `[\s.]+HDR[\s.]+|HDR10|HDR10\+` && rawTitle != "" && reHDRVividTitle.MatchString(rawTitle) {
			stripped := reHDRVividTitle.ReplaceAllString(rawTitle, " ")
			if !matchesBackfillSource(val, stripped, stripped) {
				val = ""
			}
		}
		if val != "" && matchesBackfillSource(val, rawTitle, rawContent) {
			sub.Effect = val
			markBackfilled("effect")
		}
	}

	if (fieldSet["web_source"] || fieldSet["include"]) && strings.TrimSpace(sub.Include) == "" {
		type tokenItem struct {
			text string
			pos  int
		}
		contentFolded := strings.ToLower(rawContent)
		titleFolded := strings.ToLower(rawTitle)
		var candidates []string
		if fieldSet["web_source"] {
			if ws := extractBackfillWebSource(rawTitle, rawContent); ws != "" {
				candidates = append(candidates, ws)
			}
		}
		if fieldSet["include"] {
			group := cleanBackfillToken(firstNonEmptyStr(parsed.ReleaseGroupSource, parsed.ResourceTeam))
			if group != "" {
				if strings.Contains(group, "@") && contentFolded != "" && !strings.Contains(contentFolded, strings.ToLower(group)) {
					for _, seg := range strings.Split(group, "@") {
						if cs := cleanBackfillToken(seg); cs != "" {
							candidates = append(candidates, cs)
						}
					}
				} else {
					candidates = append(candidates, group)
				}
			}
		}

		// 去重 + 校验存在于源标题/描述中，并按在源标题中的先后顺序拼接
		var tokens []tokenItem
		seen := make(map[string]struct{})
		for _, tok := range candidates {
			low := strings.ToLower(tok)
			if _, ok := seen[low]; ok {
				continue
			}
			if contentFolded != "" && !strings.Contains(contentFolded, low) {
				continue
			}
			// 若已被另一个更长 token 包含则跳过，避免重复片段
			pos := strings.Index(titleFolded, low)
			if pos < 0 {
				pos = strings.Index(contentFolded, low)
			}
			if pos < 0 {
				pos = len(tokens)
			}
			seen[low] = struct{}{}
			tokens = append(tokens, tokenItem{text: tok, pos: pos})
		}
		if len(tokens) > 1 {
			sort.SliceStable(tokens, func(i, j int) bool { return tokens[i].pos < tokens[j].pos })
		}
		if len(tokens) > 0 {
			escaped := make([]string, 0, len(tokens))
			for _, tk := range tokens {
				escaped = append(escaped, reRegexMeta.ReplaceAllString(tk.text, `\$1`))
			}
			pattern := strings.Join(escaped, ".+")
			if matchesBackfillSource(pattern, rawTitle, rawContent) {
				sub.Include = pattern
				markBackfilled("include")
			}
		}
	}

	if fieldSet["sites"] && len(sub.Sites) == 0 && tor.SiteID > 0 {
		allowed := len(rssSites) == 0
		for _, sid := range rssSites {
			if sid == tor.SiteID {
				allowed = true
				break
			}
		}
		if allowed {
			sub.Sites = []int64{tor.SiteID}
			markBackfilled("sites")
		}
	}

	return updated
}
