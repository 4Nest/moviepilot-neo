package metainfo

import (
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/dlclark/regexp2"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// ContentVariantMatcher 实现完整的 5 级 ContentVariant 识别管线与 5 大防误伤守卫：
//   P1: 用户自定义规则 ContentVariantRules (pattern => Label 及右值反解析) + 已重命名路径末尾 [Variant] / 中文路径槽位反解析
//   P2: 英文高置信多词短语 & 季集后英文变体（含欧美剧 Pilot/Live/Special 防误杀护栏）
//   P3: 华语综艺结构化自由槽位（SxxExx <Slot> <Year> <Tech>）
//   P4: 高确定性中文变体映射（加更→Plus / 纯享→Pure / 抢先→Preview / 特辑→Special / 先导→Pilot / 花絮→Extra / 彩蛋→Egg / 番外→SideStory 等）
//   P5: 独立 SxxE00 / E00 / EP00 兜底 Pilot（排除 E001 与整季区间 E00-E12）
type ContentVariantMatcher struct {
	rules []compiledVariantRule
}

type compiledVariantRule struct {
	raw        string
	re         *regexp2.Regexp
	label      string
	labelLower string
}

var (
	variantCacheMu sync.RWMutex
	variantCache   = make(map[string]*ContentVariantMatcher)

	// 用于保护 @ 子制作组（Pure@UBWEB / Nest@ADWeb）不误触发变体
	reAtSubGroup = regexp.MustCompile(`[^\s.\-\[\]()【】（）/\\]+@[^\s.\-\[\]()【】（）/\\]+`)

	// 英文词根 AC 快速预检（95%+ 普通标题微秒级跳过英文正则）
	enVariantHintAC = newACAutomaton(buildHintPatterns([]string{
		"plus", "preview", "pure", "extra", "immersive", "gathering", "viewing",
		"warm", "vlog", "benefit", "bonus", "uncut", "vip", "member", "open",
		"peek", "first", "coming", "fancam", "side", "egg", "behind", "backstage",
		"making", "special", "planning", "program", "compilation", "highlight",
		"essence", "binge", "watch", "pilot", "prologue", "diary", "podcast",
		"documentary", "record", "moments", "handpick", "broadcast", "tape", "live",
	}), true)

	reVariantSEAnchor = regexp.MustCompile(
		`(?i)(?:^|[\s.\-_\[【(（])(S\d{1,4}(?:[\s._\-]?EP?\d{1,4}(?:[\s._\-]*E?\d{1,4})*)?|EP?\d{1,4})(?:$|[\s.\-_\]】)）A-Za-z])`,
	)

	enMultiWordPhrases = `Extra[\s._\-]+Version|Plus[\s._\-]+Version|Pure[\s._\-]+Version|` +
		`Advanced[\s._\-]+Bonus[\s._\-]+Scene|Viewing[\s._\-]+Room|Backstage[\s._\-]+Tour|` +
		`First[\s._\-]+Look|Side[\s._\-]+Story|Behind[\s._\-]+the[\s._\-]+Scenes|` +
		`Making[\s._\-]+Of|Bonus[\s._\-]+Disc`

	rePhraseENVariant = regexp.MustCompile(
		`(?i)(?:^|[\s.\-_\[【(（])(` + enMultiWordPhrases + `)(?:$|[\s.\-_\]】)）])`,
	)
	rePostSEENHighConf = regexp.MustCompile(
		`(?i)(?:^|[\s.\-_\[【(（])(` + enMultiWordPhrases + `|` +
			`Warm[\s._\-]?Up|Immersive|Gathering|Preview|Benefit|Bonus|Extra|Uncut|` +
			`Plus|Pure|Vlog|Backstage|Fancam)\d{0,2}(?:$|[\s.\-_\]】)）])`,
	)
	rePostSEENContextual = regexp.MustCompile(
		`(?i)^[\s.\-_\[【(（]*(Documentary|Compilation|Highlights|Highlight|Broadcast|Planning|` +
			`Prologue|Handpick|Special|Program|Essence|Opening|Moments|Podcast|` +
			`Coming|Member|Record|Watch|Binge|Pilot|Diary|SVIP|Open|Peek|Tape|Live|Eggs|Egg|VIP)` +
			`(?:(?:[\]】)）]*|\.(?:mkv|mp4|ts|m2ts|avi|mov|wmv|flv|webm|strm|iso|rmvb))$|` +
			`[\s.\-_\[【(（]+(?:(?:19|20)\d{2}|(?:480|576|720|1080|1440|2160|4320)[pi]|[248]K|` +
			`WEB[\s._\-]?(?:DL|Rip)?|HDTV|Blu[\s._\-]?Ray|BDRip|REMUX|` +
			`MGTV|iQIYI|IQ|TX|YK|Viu|MyTVSuper|H\.?26[45]|x26[45]|HEVC|AVC|HDR\d*|HDR10\+?|SDR|HLG|EDR|\d+fps)(?:$|[\s.\-_\]】)）]))`,
	)

	slotWesternCtxAC = newACAutomaton(buildHintPatterns([]string{
		"amzn", "nf", "dsnp", "atvp", "hulu", "pbs", "cbc", "itv", "itvx", "disc",
		"rawr", "ntb", "flux", "btn", "darkflix", "edith", "pcok", "hmax", "pmtp",
		"all4", "bbc", "saint", "zds", "tepes", "smurf", "varyg", "cmrg", "evo",
		"epsilon", "don", "ctrlhd", "framestor", "kitsune",
		"netflix", "amazon", "disney", "peacock", "paramount", "showtime", "hbomax",
		"apple tv", "apple.tv", "apple_tv", "apple-tv",
	}), true)
	slotWesternCaseAC = newACAutomaton(buildHintPatterns([]string{"TEN", "iP"}), false)
	zhPlatformCtxAC   = newACAutomaton(buildHintPatterns([]string{
		"mgtv", "iqiyi", "iq", "tx", "yk", "youku", "mytvsuper", "mytvs", "friday",
		"bilibili", "bili", "viu", "wetv", "migu", "letv", "sohu", "cctv",
	}), true)
	zhWebGroupCtxAC = newACAutomaton(buildHintPatterns([]string{
		"adweb", "ubweb", "ourtv", "qhstudio", "hdsweb", "hhweb", "ailmweb", "mweb",
		"chdweb", "pthweb", "cmctv", "pterweb", "frogweb", "zmweb", "agsvweb",
		"hdhweb", "hdptweb", "haresweb", "sharkweb",
	}), true)
	bluraySourceAC = newACAutomaton(buildHintPatterns([]string{
		"bluray", "blu-ray", "blu.ray", "blu_ray", "blu ray", "bdrip", "bdremux", "bdmv",
	}), true)

	reFollowedByYear = regexp.MustCompile(`^[\s.\-_\]】)）\[【(（]+(?:19|20)\d{2}(?:$|[\s.\-_\]】)）])`)
	reNextENWord     = regexp.MustCompile(`^[\s._]+([A-Za-z]+)(?:$|[\s.\-_\]】)）])`)
	reTechBeforeVar  = regexp.MustCompile(
		`(?i)(?:^|[^A-Za-z0-9])(?:(?:19|20)\d{2}|(?:480|576|720|1080|1440|2160|4320)[pi]|[248]K|` +
			`WEB[\s._\-]?(?:DL|Rip)?|HDTV|UHDTV|Blu[\s._\-]?Ray|BDRip|REMUX|` +
			`H\.?26[45]|x\.?26[45]|HEVC|AVC|AV1|VP9|HDR\d*|DV|DoVi|HLG|SDR|\d{1,2}bits?|\d{2,3}fps|` +
			`AAC|DDP|DTS|FLAC|AC3|TrueHD|PCM|MP2|OPUS)(?:$|[^A-Za-z0-9])`,
	)

	// 结构化自由槽位：SxxExx (<sep><slot> | <tightSlot>) <Year> <Tech>
	reStructuredSlot = regexp.MustCompile(
		`(?i)(?:^|[\s.\-_\[【(（])S\d{1,4}E\d{1,4}(?:[\s._\-]*E?\d{1,4})*` +
			`(?:[\s._\-]+([A-Za-z0-9][A-Za-z0-9\s._\-]{0,31}?)|([A-Za-z][A-Za-z0-9\s._\-]{0,31}?))` +
			`[\s._\-]+(?:19|20)\d{2}[\s._\-]+` +
			`(?:2160p|1080[pi]|720[pi]|4K|WEB[\s._\-]?(?:DL|Rip)|HDTV|Blu[\s._\-]?Ray|` +
			`MGTV|iQIYI|IQ|TX|YK|Viu|MyTVSuper|HDR\d*|HDR10\+?|H\.?26[45]|x26[45]|HEVC|AVC)(?:$|[\s.\-_\]】)）])`,
	)

	// 已重命名中文路径槽位反解析：片名 - S08E01 - Airport - 2160p.mkv
	reRenamedZHSlot = regexp.MustCompile(
		`(?:^|[\s.\-_\[【(（])S\d{1,4}E\d{1,4}(?:[\s._\-]*E?\d{1,4})*\s+-\s+\[?` +
			`([A-Z][a-z]+(?:[A-Z][a-z0-9]+|[0-9]+)*|[1-9]\d{0,2})\]?` +
			`(?:\s+-\s+|[\s._]+\[?(?:(?:19|20)\d{2}|(?:480|576|720|1080|1440|2160|4320)[pi]|[248]K|` +
			`WEB|HDTV|Blu|BDRip|REMUX|MGTV|iQIYI|IQ|TX|YK|YOUKU|Viu|MyTVSuper|Bilibili|` +
			`H\.?26[45]|x26[45]|HEVC|AVC|HDR|DV|DoVi|SDR|HLG|AAC|DDP|DTS|FLAC|AC3|\d+fps|\d+bit)|\.(?:mkv|mp4|ts|m2ts|avi|mov|wmv|flv|webm|strm|iso|rmvb)$|$)`,
	)

	// 已重命名模板末尾 [Variant] 反解析（含 collector 模板与中文/英文路径）
	reRenamedBracketTail = regexp.MustCompile(
		`(?i)(?:^|[\s.\-_\[【(（])S\d{1,4}E\d{1,4}(?:[\s._\-]*E?\d{1,4})*` +
			`(?:\s+-\s+\[?(?:(?:480|576|720|1080|1440|2160|4320)[pi]|[248]K)\]?\s+|\s+-\s+|\s+)` +
			`\[([^\[\]【】/\\:*?"<>|]{1,32})\]`,
	)

	reZHVariant = regexp.MustCompile(
		`(?i)(特别加更|会员\s*Plus\s*版?|加更版?|加时版?|加码|会员精选|会员版|VIP版|` +
			`抢先逛|抢[鲜先]版?|超前营业|超前营夜|超前彩蛋|超前探班|超前企划|超长营业|` +
			`舞台纯享版?|纯享版?|直拍|沉浸版|歌手集结|预热直播|观演区|陪看|福利篇|` +
			`特别企划|重制企划|精编版?|精剪版?|精华版?|特辑|一口气|先导片|花絮|番外|未播|彩蛋|全纪实|全纪录|长播客)`,
	)

	reEpisodeZero = regexp.MustCompile(`(?i)(?:^|[\s.\-_\[【(（])((?:S\d{1,4}[\s._\-]?)?EP?00)(?:$|[^0-9A-Za-z])`)
	reEpRangeTail = regexp.MustCompile(`(?i)^\s*[\-~～–—]\s*(?:EP?)?\d`)

	// 24 字符双侧 `+` 保护（防 HDR10+ / Disney+ / Apple TV+ / Dolby Digital Plus / WOW Presents Plus 误判为 Plus）
	rePlusFalsePrefix = regexp.MustCompile(
		`(?i)(?:HDR10|Digital|Disney|Apple[\s._\-]?TV|Paramount|Discovery|AMC|MGM|ESPN|MAX|` +
			`Presents|Peacock|Bet|Starz|Canal|Crunchyroll|YouTube|Google|Prime|Dolby)$`,
	)
	rePureFalsePrefix = regexp.MustCompile(`(?:广告|头尾|片尾|片头|无广)$`)
	reSlotTechToken   = regexp.MustCompile(
		`(?i)^(?:v\d{1,2}|\d{2,3}fps|\d{1,2}bits?|(?:480|576|720|1080|1440|2160|4320)[pi]|` +
			`h\.?26[45]|x26[45]|(?:19|20)\d{2}|(?:19|20)\d{6}|\d{6}|ep?\d{1,4}|s\d{1,4}(?:ep?\d{1,4})?|` +
			`(?:part|pt|cd|dvd|disc|disk|vol)\d+[a-z]?|(?:part|pt)[abc]|\d\.\d)$`,
	)
	reMultiWordCamel = regexp.MustCompile(`^[A-Z][a-z]+(?:[A-Z][a-z0-9]+)+$`)
	reTitleCaseWord  = regexp.MustCompile(`^[A-Z][a-z]{2,31}(?:-[A-Z][a-z]{1,31})*$`)
	reNonASCIIBracketNoise = regexp.MustCompile(
		`^(?:(?:简|簡|繁)(?:体|體|中|日|英|繁)?|中日|中英|简英|繁英|简日|繁日|双语|雙語|多语|多語|` +
			`字幕|中字|无字|無字|内封|內封|内嵌|內嵌|外挂|外掛|官译|官譯|特效|` +
			`中文|日文|英文|韩文|韓文|日语|日語|英语|英語|韩语|韓語|粤语|粵語|国语|國語|国粤|國粵|国英|國英|` +
			`国配|國配|台配|粤配|粵配|日配|音轨|音軌|原声|原聲|生肉|熟肉|` +
			`正片|完结|完結|全集|合集|连载|連載|连载中|更新中|高码|高碼|高码率|高碼率|无水印|無水印|` +
			`蓝光|藍光|原盘|原盤|杜比|全景声|全景聲|无损|無損|压制|壓制|重制|重製|修复|修復|` +
			`未删减|未刪減|删减|刪減|国版|國版|港版|台版|日版|美版|英版|欧版|歐版|韩版|韓版|[\s/&+_·\-])+$|` +
			`(?:字幕组|字幕組|字幕社|压制组|壓制組|汉化组|漢化組|制作组|製作組|手抄部|奶茶屋|烤肉架)$|` +
			`^[第全共]\s*[0-9一二三四五六七八九十百零两兩〇]+\s*[季集话話期幕]$`,
	)

	// 副标题安全兜底正则
	reSubFullSeasonPack   = regexp.MustCompile(`(?:全|共)\s*[0-9一二三四五六七八九十百零两兩〇]+\s*[期集话話]|第\s*[0-9一二三四五六七八九十]+\s*[-~～–—至]\s*[0-9一二三四五六七八九十]+\s*[期集话話]|全集|全季|合集|完整版`)
	reSubPackOrDisc       = regexp.MustCompile(`(?i)(?:全|共)\s*[0-9一二三四五六七八九十百零两兩〇]+\s*[期集话話]|第\s*[0-9一二三四五六七八九十]+\s*[-~～–—至]\s*[0-9一二三四五六七八九十]+\s*[期集话話]|全集|全季|合集|完整版|蓝光框架|藍光框架|原[盘盤]|打包|(?:^|[^A-Za-z0-9])(?:Complete|DIY)(?:$|[^A-Za-z0-9])`)
	reSubStandaloneBonusD = regexp.MustCompile(`(?i)(?:花絮[碟盘盤]|特典[碟盘盤]|Bonus[\s._\-]+Disc|\*花絮\*)`)
	reSubLeadingBonus     = regexp.MustCompile(
		`(?:(?:先导片|超前营业|超前营夜|超前企划|超前彩蛋|超前探班|加更版?|舞台纯享版?|纯享版?|花絮|番外|彩蛋|特辑|衍生|抢[鲜先]版?)\s*[+＋/／&＆及和]\s*)+`,
	)
	reSubBonusClause = regexp.MustCompile(
		`[\s\[【(（|｜/+＋,，、]*(?:(?:内含|另附|附赠|附贈|附带|附帶|赠送|贈送|追加|含|附|带|帶)\S|全花絮|导评|導評).*$`,
	)
	reSubParenBonus   = regexp.MustCompile(`[（(]\s*(?:内含|另附|附赠|附贈|附带|附帶|含|附|带|帶)[^）)]*(?:花絮|特辑|特典|彩蛋|制作|幕后|纪录片|导评|導評)[^）)]*[）)]`)
	reSubBracketBonus = regexp.MustCompile(`[【\[（(][^】\]）)]*(?:花絮(?:[双雙]语|[双雙]語|简|簡|繁|中英|中日|简英|繁英|外挂|外掛|内封|內封|官译|官譯|特效|中字|字幕|/|\s)*?(?:中字|字幕)|导评|導評|双碟[^】\]）)]*花絮[^】\]）)]*)[】\]）)]`)
	reSubPartialNote  = regexp.MustCompile(`\*?[^\s*|｜]*部分(?:加更|花絮|特辑)[^\s*|｜]*\*?`)
	reSubJoinedBonus  = regexp.MustCompile(
		`(?:\s*[+＋/／&＆及和]\s*(?:\d+\s*[集期个個]|\S{0,8}(?:版|幕后|制作|珍稀))?(?:(?:评论|評論|导评|導評|全?花絮(?:中字|字幕)?|特别加更|加更版?|加时版?|加码|` +
			`制作特辑|特辑|纪录片|紀錄片|记者见面会|記者見面會|番外|未播|彩蛋|舞台纯享版?|纯享版?|直拍|沉浸版|先导片|超前营业|超前营夜|超前企划|超前彩蛋|` +
			`超前探班|超长营业|抢[鲜先]版?|抢先逛|陪看|观演区|福利篇|精编版?|精剪版?|精华版?|会员精选|会员版|VIP版|衍生|一镜到底版?|特别版|重逢篇))+)+`,
	)
	reSubBonusSubTag = regexp.MustCompile(`花絮(?:[双雙]语|[双雙]語|简|簡|繁|中英|中日|简英|繁英|外挂|外掛|内封|內封|官译|官譯|特效|中字|字幕|/|\s)*?(?:中字|字幕)`)
	reSubAttachedBonusClause = regexp.MustCompile(
		`(?i)(?:^|[\s\[【(（|｜/+＋,，、]+)((?:包含|内含|內含|另附|附赠|附贈|附带|附帶|赠送|贈送|追加|含|附|带|帶)` +
			`[^\[【(（|｜,，、]*(?:花絮|访谈|訪談|制作特辑|製作特輯|特辑|特輯|特典|彩蛋|幕后|幕後|导评|導評|评论|評論|删减|刪減|纪录片|紀錄片|见面会|見面會|音轨|音軌|番外|Bonus|Extra|Making|Interview|Featurette)).*$`,
	)
	reCompactSep     = regexp.MustCompile(`[\s._\-]+`)
	reTrailingDigits = regexp.MustCompile(`\d+$`)
)

func buildHintPatterns(hints []string) []acPattern {
	out := make([]acPattern, len(hints))
	for i, h := range hints {
		out[i] = acPattern{Pattern: h, ID: i + 1, Tag: h}
	}
	return out
}

var enCanonicalVariantMap = map[string]string{
	"plus":               "Plus",
	"plusversion":        "Plus",
	"extraversion":       "Plus",
	"vip":                "VIP",
	"svip":               "VIP",
	"member":             "VIP",
	"preview":            "Preview",
	"advancedbonusscene": "Preview",
	"coming":             "Preview",
	"opening":            "Opening",
	"open":               "Opening",
	"peek":               "Peek",
	"firstlook":          "FirstLook",
	"pure":               "Pure",
	"pureversion":        "Pure",
	"fancam":             "Pure",
	"extra":              "Extra",
	"bonusdisc":          "Extra",
	"sidestory":          "SideStory",
	"bonus":              "Bonus",
	"egg":                "Egg",
	"eggs":               "Egg",
	"behindthescenes":    "Backstage",
	"backstagetour":      "Backstage",
	"backstage":          "Backstage",
	"makingof":           "Backstage",
	"special":            "Special",
	"planning":           "Planning",
	"program":            "Program",
	"binge":              "Binge",
	"compilation":        "Compilation",
	"highlights":         "Highlights",
	"highlight":          "Highlights",
	"essence":            "Essence",
	"immersive":          "Immersive",
	"viewingroom":        "ViewingRoom",
	"watch":              "ViewingRoom",
	"warmup":             "WarmUp",
	"gathering":          "Gathering",
	"benefit":            "Benefit",
	"uncut":              "Uncut",
	"pilot":              "Pilot",
	"prologue":           "Pilot",
	"vlog":               "Vlog",
	"diary":              "Diary",
	"podcast":            "Podcast",
	"documentary":        "Documentary",
	"record":             "Record",
	"moments":            "Moments",
	"handpick":           "Handpick",
	"broadcast":          "Broadcast",
	"tape":               "Tape",
	"live":               "Live",
}

type zhVariantEntry struct {
	key   string
	label string
}

var zhCanonicalVariantList = []zhVariantEntry{
	{"特别加更", "Plus"},
	{"加更", "Plus"},
	{"加时", "Plus"},
	{"加码", "Plus"},
	{"plus", "Plus"},
	{"会员精选", "Handpick"},
	{"会员版", "VIP"},
	{"vip版", "VIP"},
	{"抢先逛", "Peek"},
	{"抢鲜", "Preview"},
	{"抢先", "Preview"},
	{"超前营业", "Opening"},
	{"超前营夜", "Opening"},
	{"超长营业", "Opening"},
	{"超前彩蛋", "Egg"},
	{"超前探班", "Backstage"},
	{"超前企划", "Planning"},
	{"特别企划", "Planning"},
	{"重制企划", "Planning"},
	{"舞台纯享", "Pure"},
	{"纯享", "Pure"},
	{"直拍", "Pure"},
	{"沉浸版", "Immersive"},
	{"歌手集结", "Gathering"},
	{"预热直播", "WarmUp"},
	{"观演区", "ViewingRoom"},
	{"陪看", "ViewingRoom"},
	{"福利篇", "Benefit"},
	{"精编", "Compilation"},
	{"精剪", "Compilation"},
	{"精华", "Compilation"},
	{"特辑", "Special"},
	{"一口气", "Binge"},
	{"先导片", "Pilot"},
	{"番外", "SideStory"},
	{"花絮", "Extra"},
	{"未播", "Extra"},
	{"彩蛋", "Egg"},
	{"全纪实", "Documentary"},
	{"全纪录", "Record"},
	{"长播客", "Podcast"},
}

var westernRiskyVariants = map[string]struct{}{
	"Pilot": {}, "Live": {}, "Special": {},
}

var mediaOrSubExtSet = map[string]struct{}{
	"mkv": {}, "mp4": {}, "ts": {}, "m2ts": {}, "avi": {}, "mov": {}, "wmv": {},
	"flv": {}, "webm": {}, "strm": {}, "iso": {}, "rmvb": {},
	"ass": {}, "srt": {}, "ssa": {}, "sup": {}, "vtt": {}, "sub": {},
}

var renamedZHKnownSlots = map[string]struct{}{
	"airport": {}, "islander": {}, "loading": {}, "wish": {}, "party": {},
	"cooking": {}, "face": {}, "club": {}, "room": {}, "weekend": {},
	"sunset": {}, "travel": {}, "chat": {}, "meet": {}, "meetup": {},
	"galaxy": {}, "drama": {},
}

var renamedSlotExcludedGroups = map[string]struct{}{
	"ani": {}, "audies": {}, "adweb": {}, "ade": {}, "agsvweb": {}, "ailmweb": {},
	"beitai": {}, "btn": {}, "chdbits": {}, "chdweb": {}, "cmct": {}, "cmctv": {},
	"cmrg": {}, "ctrlhd": {}, "doa": {}, "don": {}, "dream": {}, "edith": {},
	"epsilon": {}, "evo": {}, "flux": {}, "framestor": {}, "frds": {}, "frogweb": {},
	"hares": {}, "haresweb": {}, "hdchina": {}, "hdhome": {}, "hdhweb": {},
	"hdptweb": {}, "hdsky": {}, "hdsweb": {}, "hhweb": {}, "hysub": {},
	"kitsune": {}, "ktxp": {}, "lilith-raws": {}, "lolihouse": {}, "mce": {},
	"mingy": {}, "mweb": {}, "nc-raws": {}, "nekomoe kissaten": {}, "ngb": {},
	"nogroup": {}, "ntb": {}, "ourbits": {}, "ourtv": {}, "panda": {},
	"pandamoon": {}, "playweb": {}, "pter": {}, "pterweb": {}, "pthome": {},
	"pthweb": {}, "putao": {}, "qhstudio": {}, "rawr": {}, "shark": {},
	"sharkweb": {}, "smurf": {}, "subsplease": {}, "sweetsub": {}, "taengoo": {},
	"tepes": {}, "tlf": {}, "toonshub": {}, "ttg": {}, "ubweb": {}, "varyg": {},
	"vcb": {}, "vcb-studio": {}, "wiki": {}, "zmweb": {}, "zone": {},
}

var renamedEpTitleExcluded = map[string]struct{}{
	"secrets": {}, "ozymandias": {}, "fly": {}, "blackwater": {},
	"kassa": {}, "system": {}, "untitled": {}, "unknown": {},
}

var slotExcludedTokens = map[string]struct{}{
	"complete": {}, "repack": {}, "proper": {}, "rerip": {}, "internal": {}, "hybrid": {},
	"multi": {}, "dual": {}, "end": {}, "fin": {}, "final": {}, "extended": {}, "remastered": {},
	"directors": {}, "director": {}, "cut": {}, "theatrical": {}, "unrated": {}, "imax": {},
	"criterion": {}, "hdr": {}, "hdr10": {}, "hdr10p": {}, "hdr10plus": {}, "hdrvivid": {},
	"vivid": {}, "dovi": {}, "dv": {}, "dolby": {}, "vision": {}, "hlg": {}, "sdr": {},
	"edr": {}, "hq": {}, "hevc": {}, "avc": {}, "av1": {}, "vp9": {}, "x264": {}, "x265": {},
	"h264": {}, "h265": {}, "10bit": {}, "8bit": {}, "12bit": {}, "60fps": {}, "50fps": {},
	"30fps": {}, "24fps": {}, "25fps": {}, "120fps": {}, "web": {}, "webdl": {}, "webrip": {},
	"hdtv": {}, "bluray": {}, "bdrip": {}, "remux": {}, "uhd": {}, "4k": {}, "2k": {}, "8k": {},
	"2160p": {}, "1080p": {}, "1080i": {}, "720p": {}, "576p": {}, "480p": {},
	"aac": {}, "ac3": {}, "eac3": {}, "ddp": {}, "dd": {}, "dts": {}, "dtshd": {}, "truehd": {},
	"atmos": {}, "flac": {}, "lpcm": {}, "opus": {}, "mp3": {},
	"mgtv": {}, "iqiyi": {}, "iq": {}, "tx": {}, "yk": {}, "youku": {}, "tencent": {},
	"bili": {}, "bilibili": {}, "bglobal": {}, "viu": {}, "mytvsuper": {}, "nf": {},
	"netflix": {}, "amzn": {}, "amazon": {}, "dsnp": {}, "disney": {}, "atvp": {}, "apple": {},
	"hmax": {}, "max": {}, "hbomax": {}, "hulu": {}, "pmtp": {}, "paramount": {}, "pcok": {},
	"peacock": {}, "stan": {}, "crav": {}, "kktv": {}, "friday": {}, "tving": {}, "wavve": {},
	"coupang": {}, "abema": {}, "cr": {}, "crunchyroll": {}, "adn": {}, "hidive": {},
	"tvb": {}, "cctv": {}, "btv": {}, "zjtv": {}, "hntv": {}, "jstv": {}, "dftv": {},
	"it": {}, "itunes": {}, "ma": {}, "v2": {}, "v3": {}, "v4": {}, "dub": {}, "sub": {},
	"subbed": {}, "chs": {}, "cht": {}, "eng": {}, "jpn": {}, "kor": {}, "raw": {}, "raws": {},
	"diy": {}, "sample": {}, "ova": {}, "oad": {}, "ncop": {}, "nced": {}, "part": {}, "pt": {},
	"cd": {}, "dvd": {}, "disc": {}, "disk": {}, "vol": {}, "season": {}, "episode": {},
	"fps": {}, "bit": {}, "bits": {}, "hi10": {}, "hi10p": {}, "ma10": {}, "ma10p": {},
	"fhd": {}, "qhd": {}, "hd": {}, "sd": {}, "3d": {}, "dl": {}, "blu": {}, "ray": {},
	"uhdtv": {}, "dvdrip": {}, "hdrip": {}, "tvrip": {}, "sdtv": {}, "real": {}, "batch": {},
	"limited": {}, "sync": {}, "fixed": {}, "fix": {},
	"monday": {}, "tuesday": {}, "wednesday": {}, "thursday": {}, "saturday": {}, "sunday": {},
	"mon": {}, "tue": {}, "tues": {}, "wed": {}, "thu": {}, "thur": {}, "thurs": {},
	"fri": {}, "sat": {}, "sun": {},
	"january": {}, "february": {}, "march": {}, "april": {}, "may": {}, "june": {},
	"july": {}, "august": {}, "september": {}, "october": {}, "november": {}, "december": {},
	"jan": {}, "feb": {}, "mar": {}, "apr": {}, "jun": {}, "jul": {}, "aug": {},
	"sep": {}, "sept": {}, "oct": {}, "nov": {}, "dec": {},
	"480": {}, "576": {}, "720": {}, "1080": {}, "1440": {}, "2160": {}, "4320": {},
}

var defaultVariantMatcher = &ContentVariantMatcher{}

var zhVariantHintAC = newACAutomaton(buildHintPatterns([]string{
	"加更", "加时", "加码", "会员", "vip版", "抢先", "抢鲜", "超前", "超长", "纯享", "直拍",
	"沉浸版", "歌手集结", "预热直播", "观演区", "陪看", "福利篇", "特别企划", "重制企划", "精编", "精剪", "精华",
	"特辑", "一口气", "先导片", "花絮", "番外", "未播", "彩蛋", "全纪实", "全纪录", "长播客",
}), true)

// GetContentVariantMatcher 获取（或编译缓存）ContentVariantMatcher 实例。
func GetContentVariantMatcher(rules []string) *ContentVariantMatcher {
	if len(rules) == 0 {
		return defaultVariantMatcher
	}
	key := strings.Join(rules, "\n")
	variantCacheMu.RLock()
	if m, ok := variantCache[key]; ok {
		variantCacheMu.RUnlock()
		return m
	}
	variantCacheMu.RUnlock()

	m := compileContentVariantMatcher(rules)
	variantCacheMu.Lock()
	if len(variantCache) > 64 {
		clear(variantCache)
	}
	variantCache[key] = m
	variantCacheMu.Unlock()
	return m
}

func compileContentVariantMatcher(rules []string) *ContentVariantMatcher {
	m := &ContentVariantMatcher{}
	for _, raw := range rules {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		pat := line
		label := ""
		if idx := strings.Index(line, "=>"); idx >= 0 {
			pat = strings.TrimSpace(line[:idx])
			label = strings.TrimSpace(line[idx+2:])
		}
		if pat == "" || hasOverlayReDoSRisk(pat) {
			continue
		}
		re, err := compileSafeRegexp2(pat, regexp2.IgnoreCase)
		if err != nil {
			continue
		}
		m.rules = append(m.rules, compiledVariantRule{
			raw:        line,
			re:         re,
			label:      label,
			labelLower: strings.ToLower(label),
		})
	}
	return m
}

// Match 对主标题或文件名执行 5 级 ContentVariant 管线识别（正片返回 ""）。
func (m *ContentVariantMatcher) Match(title string) domain.ContentVariant {
	cleaned := strings.TrimSpace(title)
	if cleaned == "" {
		return domain.VariantMain
	}
	hasRules := m != nil && len(m.rules) > 0
	hasZH := containsChinese(cleaned)
	hasENHint := enVariantHintAC.ContainsAny(cleaned)
	hasZHHint := hasZH && zhVariantHintAC.ContainsAny(cleaned)
	hasSEHint := containsFastSEHint(cleaned)
	hasE00Hint := containsFastE00(cleaned)

	// 极速零分配短路：90%+ 常规影视标题既无自定义变体词、无英文变体词根、无中文变体词根、无 SxxExx 槽位、无 E00
	if !hasRules && !hasENHint && !hasZHHint && !hasSEHint && !hasE00Hint {
		return domain.VariantMain
	}

	// 整季合集捆绑护栏（如 "奔跑吧.S14.全集+加更版.2160p" / "合集+花絮"）
	if hasZH && (strings.Contains(cleaned, "+") || strings.Contains(cleaned, "＋")) && isWholeSeasonBundledVariant(cleaned) {
		return domain.VariantMain
	}

	// 掩蔽 @ 子制作组（Pure@UBWEB / Nest@ADWeb）防误伤（仅当含 @ 时才执行正则）
	masked := cleaned
	if strings.ContainsRune(cleaned, '@') {
		masked = reAtSubGroup.ReplaceAllStringFunc(cleaned, func(s string) string {
			return strings.Repeat(" ", len(s))
		})
	}

	// P1a: 用户自定义 ContentVariantRules（含右值 Label 反解析）
	if hasRules {
		for _, r := range m.rules {
			match, err := r.re.FindStringMatch(masked)
			if err == nil && match != nil {
				if r.label != "" {
					return domain.ContentVariant(r.label)
				}
				return domain.ContentVariant(strings.TrimSpace(match.String()))
			}
			if r.label != "" && matchStandaloneLabel(masked, r.label) {
				return domain.ContentVariant(r.label)
			}
		}
	}

	// P1b: 已重命名模板末尾 [Variant] 反解析（仅含 SxxExx 且含 '[' 时触发）
	if hasSEHint && strings.ContainsRune(masked, '[') {
		if v := matchRenamedBracketTail(masked); v != "" {
			return domain.ContentVariant(v)
		}
	}
	// P1c: 已重命名中文路径槽位反解析
	if hasZH && hasSEHint && strings.Contains(masked, " - ") {
		if v := matchRenamedZHSlot(masked); v != "" {
			return domain.ContentVariant(v)
		}
	}

	// P2: 英文内容变体
	if hasENHint {
		if v := matchEnglishVariant(masked); v != "" {
			return domain.ContentVariant(v)
		}
	}

	// P3: 华语综艺结构化自由槽位
	if hasSEHint {
		if v := matchStructuredZHSlot(masked); v != "" {
			return domain.ContentVariant(v)
		}
	}

	// P4: 中文确定性映射
	if hasZHHint {
		if v := matchChineseVariant(masked); v != "" {
			return domain.ContentVariant(v)
		}
	}

	// P5: 独立 E00 / SxxE00 兜底 Pilot
	if hasE00Hint && matchEpisodeZeroPilot(masked) {
		return domain.VariantPilot
	}

	return domain.VariantMain
}

func containsFastSEHint(s string) bool {
	for i := 0; i+3 < len(s); i++ {
		if (s[i] == 'S' || s[i] == 's') && s[i+1] >= '0' && s[i+1] <= '9' {
			// 向后看最多 5 字节找 E/e + 数字
			for j := i + 2; j < len(s) && j <= i+6; j++ {
				if (s[j] == 'E' || s[j] == 'e') && j+1 < len(s) && s[j+1] >= '0' && s[j+1] <= '9' {
					return true
				}
			}
		}
	}
	return false
}

func containsFastE00(s string) bool {
	for i := 0; i+2 < len(s); i++ {
		if (s[i] == 'E' || s[i] == 'e' || s[i] == 'P' || s[i] == 'p') && s[i+1] == '0' && s[i+2] == '0' {
			return true
		}
	}
	return false
}

// MatchSubtitleSafe 对副标题执行三大安全护栏的变体兜底：
// 1. 头部显式「正片」声明短路（排除「非正片」）；
// 2. 整季包/原盘附赠声明剥离（保留独立花絮碟）；
// 3. 截断第一个中文冒号后的剧情简介。
func (m *ContentVariantMatcher) MatchSubtitleSafe(subtitle string) domain.ContentVariant {
	sub := strings.TrimSpace(subtitle)
	if sub == "" {
		return domain.VariantMain
	}
	// 截断第一个中文冒号后的剧情简介
	head := sub
	if idx := strings.Index(head, "："); idx >= 0 {
		head = strings.TrimSpace(head[:idx])
	}
	if head == "" {
		return domain.VariantMain
	}

	// 护栏 0：若无自定义规则且 head 完全不含任何中/英变体词根、特典、SxxExx 或 E00 触发线索，
	// 无论后续剥离护栏如何删减子串，最终 Match(head) 必然返回正片，直接 20ns 零正则短路！
	hasRules := m != nil && len(m.rules) > 0
	if !hasRules && !enVariantHintAC.ContainsAny(head) &&
		!(containsChinese(head) && zhVariantHintAC.ContainsAny(head)) &&
		!strings.Contains(head, "特典") &&
		!containsFastSEHint(head) && !containsFastE00(head) {
		return domain.VariantMain
	}

	// 护栏 1：显式「正片」声明（排除「非正片 / 不是正片 / 并非正片」）
	if hasPositiveMainProgram(head) {
		return domain.VariantMain
	}

	// 独立花絮碟直接判定 Extra
	if loc := reSubStandaloneBonusD.FindStringIndex(head); loc != nil {
		prefix := head[:loc[0]]
		if !strings.HasSuffix(prefix, "含") && !strings.HasSuffix(prefix, "附") &&
			!strings.HasSuffix(prefix, "带") && !strings.HasSuffix(prefix, "帶") && !strings.HasSuffix(prefix, "加") {
			return domain.VariantExtra
		}
	}

	// 剥离括号内的 `（含幕后花絮）` / `(含花絮)` 宣传语
	if strings.Contains(head, "含") || strings.Contains(head, "附") || strings.Contains(head, "带") {
		head = strings.TrimSpace(reSubParenBonus.ReplaceAllString(head, " "))
		if head == "" {
			return domain.VariantMain
		}
	}

	// 剥离正片原盘附带的花絮字幕说明括号（如 `【花絮双语字幕】`/`[花絮中字]`/`【...花絮简/繁/双语特效字幕 完整版】`）
	if strings.Contains(head, "花絮") && (strings.Contains(head, "字幕") || strings.Contains(head, "中字")) {
		head = strings.TrimSpace(reSubBracketBonus.ReplaceAllString(head, " "))
		head = strings.TrimSpace(reSubBonusSubTag.ReplaceAllString(head, " "))
		if head == "" {
			return domain.VariantMain
		}
	}

	// 护栏 1.5：以加号 `+`/`＋` 起始的附赠声明（如 `＋英版制作特辑 简繁中字` / `+幕后花絮`）必然是正片附加特典，而非独立衍生发行
	if strings.HasPrefix(head, "+") || strings.HasPrefix(head, "＋") {
		cleaned := strings.TrimSpace(reSubJoinedBonus.ReplaceAllString(head, " "))
		cleaned = strings.TrimSpace(reSubBonusSubTag.ReplaceAllString(cleaned, " "))
		cleaned = strings.TrimSpace(strings.TrimLeft(cleaned, "+＋ "))
		if cleaned == "" {
			return domain.VariantMain
		}
		head = cleaned
	}

	// 护栏 1.8：主版本说明后以 含/内含/包含/附/附赠/附带/另附/赠送/追加/带 引入的附赠声明
	// （如 `"导演剪辑版 含花絮与访谈"` / `"国粤双语 附制作特辑"`），要求前方存在有效主描述前缀。
	if loc := reSubAttachedBonusClause.FindStringSubmatchIndex(head); loc != nil && loc[2] > 0 {
		prefix := strings.TrimSpace(head[:loc[2]])
		if prefix != "" && !strings.HasSuffix(prefix, "非正片") && !strings.HasSuffix(prefix, "仅") && !strings.HasSuffix(prefix, "只") && !strings.HasSuffix(prefix, "纯") {
			head = prefix
		}
	}

	// 护栏 2：整季包/原盘附赠说明剥离
	if reSubPackOrDisc.MatchString(head) {
		cleaned := head
		cleaned = reSubParenBonus.ReplaceAllString(cleaned, " ")
		cleaned = reSubPartialNote.ReplaceAllString(cleaned, " ")
		cleaned = reSubBracketBonus.ReplaceAllString(cleaned, " ")
		cleaned = reSubBonusSubTag.ReplaceAllString(cleaned, " ")
		cleaned = reSubBonusClause.ReplaceAllString(cleaned, "")
		cleaned = reSubJoinedBonus.ReplaceAllString(cleaned, "")
		// 若全集标记前用 + 连接先导片/加更等附赠列表（如 "先导片+全12期+超前营业"），剥离前导附赠
		if loc := reSubFullSeasonPack.FindStringIndex(cleaned); loc != nil {
			beforePack := cleaned[:loc[0]]
			afterPack := cleaned[loc[0]:]
			beforePack = reSubLeadingBonus.ReplaceAllString(beforePack, "")
			cleaned = beforePack + afterPack
		}
		head = strings.TrimSpace(cleaned)
		if head == "" {
			return domain.VariantMain
		}
	}

	return m.Match(head)
}

func hasPositiveMainProgram(s string) bool {
	for _, kw := range []string{"正片", "主片", "正剧"} {
		idx := 0
		for {
			pos := strings.Index(s[idx:], kw)
			if pos < 0 {
				break
			}
			absPos := idx + pos
			prefix := s[:absPos]
			if !strings.HasSuffix(prefix, "非") && !strings.HasSuffix(prefix, "不是") && !strings.HasSuffix(prefix, "并非") {
				return true
			}
			idx = absPos + len(kw)
		}
	}
	return false
}

func isWholeSeasonBundledVariant(s string) bool {
	if !reSubFullSeasonPack.MatchString(s) {
		return false
	}
	// 如 "奔跑吧.S14.全集+加更版.2160p" 或 "合集+花絮" 属于正片打包带附赠，但 "现在就出发 S04 加更版 全16期" 是纯加更合集
	if strings.Contains(s, "+") || strings.Contains(s, "＋") {
		if reSubJoinedBonus.MatchString(s) {
			return true
		}
	}
	return false
}

func matchStandaloneLabel(text, label string) bool {
	lowText := strings.ToLower(text)
	lowLabel := strings.ToLower(label)
	idx := 0
	for {
		pos := strings.Index(lowText[idx:], lowLabel)
		if pos < 0 {
			return false
		}
		absStart := idx + pos
		absEnd := absStart + len(lowLabel)
		if hasASCIIWordBoundary(text, absStart, absEnd) {
			// 避免把片名首词误判，要求位于季集之后或方括号内
			if absStart > 0 && (text[absStart-1] == '[' || strings.HasSuffix(text[:absStart], " - ")) {
				return true
			}
			if seLoc := reVariantSEAnchor.FindStringIndex(text); seLoc != nil && absStart >= seLoc[1] {
				return true
			}
		}
		idx = absEnd
	}
}

func matchRenamedBracketTail(text string) string {
	m := reRenamedBracketTail.FindStringSubmatchIndex(text)
	if m == nil {
		return ""
	}
	token := strings.TrimSpace(text[m[2]:m[3]])
	if token == "" {
		return ""
	}
	low := strings.ToLower(token)
	if _, excluded := renamedSlotExcludedGroups[low]; excluded {
		return ""
	}
	if _, excluded := renamedEpTitleExcluded[low]; excluded {
		return ""
	}
	if _, excluded := slotExcludedTokens[low]; excluded {
		return ""
	}
	if reSlotTechToken.MatchString(token) {
		return ""
	}
	if reNonASCIIBracketNoise.MatchString(token) {
		return ""
	}
	// 若本身是词典已知英文或中文变体，归一化返回
	compact := strings.ToLower(reCompactSep.ReplaceAllString(token, ""))
	if canon, ok := enCanonicalVariantMap[compact]; ok {
		return canon
	}
	if !containsChinese(token) {
		// 非中文方括号变体需符合合理槽位形态（驼峰/首字母大写/短数字如 100）
		if reMultiWordCamel.MatchString(token) || reTitleCaseWord.MatchString(token) || isShortVariantNum(token) {
			return token
		}
		return ""
	}
	// 中文自定义变体标签（如 [未播]）：保留原标签或映射
	return token
}

func matchRenamedZHSlot(text string) string {
	m := reRenamedZHSlot.FindStringSubmatchIndex(text)
	if m == nil {
		return ""
	}
	token := strings.TrimSpace(text[m[2]:m[3]])
	if token == "" {
		return ""
	}
	low := strings.ToLower(token)
	if _, excluded := renamedSlotExcludedGroups[low]; excluded {
		return ""
	}
	if _, excluded := renamedEpTitleExcluded[low]; excluded {
		return ""
	}
	if _, excluded := slotExcludedTokens[low]; excluded {
		return ""
	}
	if canon, ok := enCanonicalVariantMap[low]; ok {
		return canon
	}
	if _, ok := renamedZHKnownSlots[low]; ok {
		return token
	}
	if reMultiWordCamel.MatchString(token) || isShortVariantNum(token) {
		return token
	}
	return ""
}

func isShortVariantNum(s string) bool {
	if len(s) == 0 || len(s) > 3 || !isAllASCIIDigits(s) || s[0] == '0' {
		return false
	}
	return true
}

func matchEnglishVariant(text string) string {
	// 1. 任意位置高确定性多词英文短语（如 Extra Version / Pure Version / First Look / Side Story / Bonus Disc / Backstage Tour）
	if m := rePhraseENVariant.FindStringSubmatchIndex(text); m != nil {
		tok := text[m[2]:m[3]]
		if !isFalsePlusMatch(text, m[2], tok) {
			return canonicalENVariant(tok)
		}
	}

	// 2. 定位季集锚点后的变体
	seLoc := reVariantSEAnchor.FindStringSubmatchIndex(text)
	if seLoc == nil {
		return ""
	}
	tailStart := seLoc[3] // 精确停在季集数字末尾，兼容 S01E04Preview
	tail := text[tailStart:]

	// 2a. 季集后高置信英文变体词
	for _, m := range rePostSEENHighConf.FindAllStringSubmatchIndex(tail, -1) {
		tok := tail[m[2]:m[3]]
		absStart := tailStart + m[2]
		absEnd := tailStart + m[3]
		if isFalsePlusMatch(text, absStart, tok) {
			continue
		}
		// 守卫：Plus/Pure/Extra 后紧跟普通英文词（如 Plus.One / Pure.Evil / Extra.Credit）属于单集名，非变体
		canon := canonicalENVariant(tok)
		if canon == "Plus" || canon == "Pure" || canon == "Extra" {
			if nextM := reNextENWord.FindStringSubmatch(text[absEnd:]); nextM != nil {
				nextWord := strings.ToLower(nextM[1])
				if _, isExt := mediaOrSubExtSet[nextWord]; !isExt && !isTechOrGroupToken(nextWord) {
					continue
				}
			}
		}
		return canon
	}

	// 2b. 季集后上下文受限英文变体词（需紧跟年份/分辨率/编码/平台/结尾）
	if m := rePostSEENContextual.FindStringSubmatchIndex(tail); m != nil {
		tok := tail[m[2]:m[3]]
		absEnd := tailStart + m[3]
		canon := canonicalENVariant(tok)
		// 欧美剧高危单集名护栏（Pilot / Live / Special）：
		// 非强华语语境（无中文且无华语流媒体平台，或含欧美平台/蓝光来源）必须紧跟 4 位年份，
		// 避免把 Breaking.Bad.S01E01.Pilot.1080p.BluRay / Lost.S01E01.Special.1080p.DSNP 误判为变体。
		if _, risky := westernRiskyVariants[canon]; risky {
			hasZH := containsChinese(text)
			hasZHPlat := zhPlatformCtxAC.ContainsWordBoundary(text)
			hasWestern := slotWesternCtxAC.ContainsWordBoundary(text) || slotWesternCaseAC.ContainsWordBoundary(text)
			hasBluray := bluraySourceAC.ContainsWordBoundary(text)
			if !hasZH && (!hasZHPlat || hasWestern || hasBluray) {
				if !reFollowedByYear.MatchString(text[absEnd:]) {
					return ""
				}
			}
		}
		return canon
	}
	return ""
}

func isFalsePlusMatch(text string, matchStart int, tok string) bool {
	if !strings.EqualFold(strings.TrimSpace(tok), "plus") {
		return false
	}
	// 24 字符双侧 `+` 保护：检查前方最多 24 字节是否以 HDR10 / Disney / Apple TV / Dolby / Digital / Presents 等结尾
	winStart := matchStart - 24
	if winStart < 0 {
		winStart = 0
	}
	prefix := strings.TrimRight(text[winStart:matchStart], " ._-")
	if rePlusFalsePrefix.MatchString(prefix) {
		return true
	}
	return false
}

func isTechOrGroupToken(lowWord string) bool {
	if _, ok := slotExcludedTokens[lowWord]; ok {
		return true
	}
	if _, ok := renamedSlotExcludedGroups[lowWord]; ok {
		return true
	}
	return reSlotTechToken.MatchString(lowWord)
}

func canonicalENVariant(tok string) string {
	compact := strings.ToLower(reCompactSep.ReplaceAllString(strings.TrimSpace(tok), ""))
	if canon, ok := enCanonicalVariantMap[compact]; ok {
		return canon
	}
	base := reTrailingDigits.ReplaceAllString(compact, "")
	if base != compact {
		if canon, ok := enCanonicalVariantMap[base]; ok {
			return canon
		}
	}
	return strings.TrimSpace(tok)
}

func containsFastYear4(s string) bool {
	for i := 0; i+3 < len(s); i++ {
		if (s[i] == '1' && s[i+1] == '9') || (s[i] == '2' && s[i+1] == '0') {
			if s[i+2] >= '0' && s[i+2] <= '9' && s[i+3] >= '0' && s[i+3] <= '9' {
				if (i == 0 || !isASCIIAlphaNum(s[i-1])) && (i+4 == len(s) || !isASCIIAlphaNum(s[i+4])) {
					return true
				}
			}
		}
	}
	return false
}

func matchStructuredZHSlot(text string) string {
	// 结构化自由槽位必须含 4 位年份 (19xx/20xx)，98%+ 普通归档/剧集零正则直接短路！
	if !containsFastYear4(text) {
		return ""
	}
	// 先检查华语综艺语境（中文 / 华语流媒体平台 / 华语 WEB 组），95%+ 纯欧美标题免扫西方黑名单 AC
	hasZH := containsChinese(text)
	hasZHPlat := zhPlatformCtxAC.ContainsWordBoundary(text)
	if !hasZH && !hasZHPlat && !zhWebGroupCtxAC.ContainsWordBoundary(text) {
		return ""
	}
	if bluraySourceAC.ContainsWordBoundary(text) && !hasZH && !hasZHPlat {
		return ""
	}
	// 排除欧美平台/欧美制作组语境（零分配 DFA 词边界快检）
	if slotWesternCtxAC.ContainsWordBoundary(text) || slotWesternCaseAC.ContainsWordBoundary(text) {
		return ""
	}

	m := reStructuredSlot.FindStringSubmatchIndex(text)
	if m == nil {
		return ""
	}
	slotRaw := ""
	if m[2] >= 0 && m[3] >= 0 {
		slotRaw = strings.TrimSpace(text[m[2]:m[3]])
	} else if m[4] >= 0 && m[5] >= 0 {
		slotRaw = strings.TrimSpace(text[m[4]:m[5]])
	}
	if slotRaw == "" {
		return ""
	}
	parts := reCompactSep.Split(slotRaw, -1)
	if len(parts) == 0 || len(parts) > 3 {
		return ""
	}
	var out strings.Builder
	for _, p := range parts {
		if p == "" {
			continue
		}
		low := strings.ToLower(p)
		if _, bad := slotExcludedTokens[low]; bad {
			return ""
		}
		if reSlotTechToken.MatchString(p) {
			return ""
		}
		if isAllASCIIDigits(p) {
			out.WriteString(p)
		} else {
			out.WriteString(strings.ToUpper(p[:1]) + strings.ToLower(p[1:]))
		}
	}
	return out.String()
}

var reUnreleasedVarSuffix = regexp.MustCompile(`^(?:花絮|片段|内容|加更|正片|物料|彩蛋|精选|合集|特辑|版|部分)`)

func isUnreleasedFalseHitInTitle(text string, start, end int) bool {
	if end >= len(text) && start == 0 {
		return false
	}
	after := text[end:]
	if after != "" && reUnreleasedVarSuffix.MatchString(after) {
		return false
	}
	// 前方或后方紧连普通中文剧名词（如 "未来未播剧00" / "未播剧"）且非显式分隔边界时，不误杀剧名本身
	prevSep := start == 0
	if !prevSep {
		prevR, _ := utf8.DecodeLastRuneInString(text[:start])
		prevSep = !containsChinese(string(prevR)) && !isASCIIAlphaNum(byte(prevR))
	}
	nextSep := end >= len(text)
	if !nextSep {
		nextR, _ := utf8.DecodeRuneInString(after)
		if !containsChinese(string(nextR)) && !isASCIIAlphaNum(byte(nextR)) {
			nextSep = true
		}
	}
	return !(prevSep && nextSep)
}

func lookupZHCanonicalLabel(tok string) string {
	lowTok := strings.ToLower(tok)
	for _, entry := range zhCanonicalVariantList {
		if strings.Contains(lowTok, entry.key) {
			return entry.label
		}
	}
	return ""
}

var zhVariantExactTerms, zhVariantExactAC = func() ([]struct {
	term  string
	label string
}, *acAutomaton) {
	rawTerms := []string{
		"特别加更",
		"会员精选",
		"会员版",
		"vip版",
		"加更版",
		"加更",
		"加时版",
		"加时",
		"加码",
		"抢先逛",
		"抢鲜版",
		"抢先版",
		"抢鲜",
		"抢先",
		"超前营业",
		"超前营夜",
		"超前彩蛋",
		"超前探班",
		"超前企划",
		"超长营业",
		"舞台纯享版",
		"舞台纯享",
		"纯享版",
		"纯享",
		"直拍",
		"沉浸版",
		"歌手集结",
		"预热直播",
		"观演区",
		"陪看",
		"福利篇",
		"特别企划",
		"重制企划",
		"精编版",
		"精编",
		"精剪版",
		"精剪",
		"精华版",
		"精华",
		"特辑",
		"一口气",
		"先导片",
		"花絮",
		"番外",
		"未播",
		"彩蛋",
		"全纪实",
		"全纪录",
		"长播客",
	}
	terms := make([]struct {
		term  string
		label string
	}, len(rawTerms))
	pats := make([]acPattern, len(rawTerms))
	for i, t := range rawTerms {
		terms[i].term = t
		terms[i].label = lookupZHCanonicalLabel(t)
		pats[i] = acPattern{Pattern: t, ID: i}
	}
	return terms, newACAutomaton(pats, true)
}()

func matchChineseVariant(text string) string {
	if strings.Contains(text, "会员") && containsFoldASCII(text, "plus") {
		for _, loc := range reZHVariant.FindAllStringIndex(text, -1) {
			tok := text[loc[0]:loc[1]]
			if strings.Contains(tok, "纯享") {
				winStart := loc[0] - 24
				if winStart < 0 {
					winStart = 0
				}
				if rePureFalsePrefix.MatchString(text[winStart:loc[0]]) {
					continue
				}
			}
			if tok == "未播" && isUnreleasedFalseHitInTitle(text, loc[0], loc[1]) {
				continue
			}
			if label := lookupZHCanonicalLabel(tok); label != "" {
				return label
			}
		}
		return ""
	}
	type zhHit struct {
		start int
		end   int
		id    int
	}
	var hitsBuf [8]zhHit
	hits := hitsBuf[:0]
	zhVariantExactAC.Walk(text, func(start, end, id int) bool {
		hits = append(hits, zhHit{start: start, end: end, id: id})
		return true
	})
	if len(hits) == 0 {
		return ""
	}
	// 按正则 leftmost-longest 消费，消除回溯并保持 100% 语义等价
	pos := 0
	for pos < len(text) {
		bestIdx := -1
		for i, h := range hits {
			if h.start < pos {
				continue
			}
			if bestIdx < 0 || h.start < hits[bestIdx].start || (h.start == hits[bestIdx].start && h.end > hits[bestIdx].end) {
				bestIdx = i
			}
		}
		if bestIdx < 0 {
			break
		}
		best := hits[bestIdx]
		item := zhVariantExactTerms[best.id]
		if strings.Contains(item.term, "纯享") {
			winStart := best.start - 24
			if winStart < 0 {
				winStart = 0
			}
			if rePureFalsePrefix.MatchString(text[winStart:best.start]) {
				pos = best.end
				continue
			}
		} else if item.term == "未播" {
			if isUnreleasedFalseHitInTitle(text, best.start, best.end) {
				pos = best.end
				continue
			}
		}
		return item.label
	}
	return ""
}

func matchEpisodeZeroPilot(text string) bool {
	for _, m := range reEpisodeZero.FindAllStringSubmatchIndex(text, -1) {
		end := m[3]
		// 排除整季区间 S01E00-E12 / E00-E12
		if reEpRangeTail.MatchString(text[end:]) {
			continue
		}
		return true
	}
	return false
}

func containsChinese(s string) bool {
	for i := 0; i < len(s); {
		b := s[i]
		if b < 0x80 {
			i++
			continue
		}
		if b >= 0xE4 && b <= 0xE9 {
			r, _ := utf8.DecodeRuneInString(s[i:])
			if r >= 0x4E00 && r <= 0x9FFF {
				return true
			}
		}
		_, sz := utf8.DecodeRuneInString(s[i:])
		if sz <= 0 {
			i++
		} else {
			i += sz
		}
	}
	return false
}
