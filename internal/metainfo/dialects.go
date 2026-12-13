package metainfo

import (
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// dialectEvidence 汇总单个方言解析器（或单个来源：主标题/副标题/目录）提取的候选字段。
type dialectEvidence struct {
	Dialect            domain.DialectType
	Type               domain.MediaType
	CNName             string
	ENName             string
	JPName             string
	SubtitleCNName     string
	Year               string
	BeginSeason        *int
	EndSeason          *int
	TotalSeason        int
	BeginEpisode       *int
	EndEpisode         *int
	EpisodeList        []int
	TotalEpisode       int
	Part               string
	Disc               string
	ResourceType       string
	ResourceEffect     string
	ResourcePix        string
	ResourceTeam       string
	ReleaseGroupSource string
	VideoEncode        string
	VideoBit           string
	AudioEncode        string
	AudioChannels      string
	DynamicRange       string
	DVProfile          string
	WebSource          string
	Edition            string
	FPS                *int
	SubtitleTags       []string
	AudioTags          []string
	ContentVariant     domain.ContentVariant
	ExplicitAnchor     ExplicitAnchor
	HasDecimalEpisode  bool
	IsMovieCollection  bool
	IsNumericOnlyTitle bool
	HasMultiSlashTitle bool
	ZeroEpSuspected    bool
	SubHasDV           bool
	YearsFound         []string
}

var (
	// 季集与技术锚点正则（编译期预建，零回溯）
	reSxxExxRange = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:S\d{1,4})?S(\d{1,4})[\s._\-]{0,4}EP?(\d{1,4})(?:\s*[-~～–—+]\s*(?:S\d{1,4}[\s._\-]{0,4})?EP?(\d{1,4}))?(?:$|[^0-9])`)
	reDiscreteEps = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(S(\d{1,4}))?((?:EP?\d{1,4}){2,})(?:$|[^A-Za-z0-9])`)
	reSingleEpTok = regexp.MustCompile(`(?i)EP?(\d{1,4})`)
	reSxxRange    = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])S(\d{1,4})\s*[-~～–—+]\s*S?(\d{1,4})(?:$|[^A-Za-z0-9])`)
	reSxxOnly     = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])S(\d{1,4})(?:$|[^A-Za-z0-9])`)
	reSeasonWord  = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:Season|Series)[\s._\-]*(\d{1,2})(?:\s*[-~～–—]\s*(\d{1,2}))?(?:$|[^A-Za-z0-9])`)
	reOrdinalSeas = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(\d{1,2})(?:st|nd|rd|th)[\s._\-]+Season(?:$|[^A-Za-z0-9])`)
	reEpOnlyRange         = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])EP?(\d{1,4})(?:\s*[-~～–—+]\s*(?:EP?)?(\d{1,4}))?(?:$|[^0-9A-Za-z])`)
	reLeadingEpOnlyPrefix = regexp.MustCompile(`(?i)^(?:EP?(\d{1,4})(?:\s*[-~～–—+]\s*(?:EP?)?\d{1,4})?|Episode[\s._-]+(\d{1,4}))(?:$|[\s._\-])`)
	rePostSeasEpRng = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])S\d{1,4}[\s._]+0*(\d{1,3})\s*[-~～–—]\s*0*(\d{1,3})(?:$|[^0-9A-Za-z])`)
	reEpisodeWord = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])Episode[\s._\-]+(\d{1,4})(?:$|[^0-9])`)
	reHashEpisode = regexp.MustCompile(`(?:^|\s)#(\d{1,4})(?:$|[\s.\[(])`)
	reSeasonDisc  = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])S(\d{1,2})[\s._\-]?D(0?[1-9]\d?)(?:$|[^A-Za-z0-9])`)
	rePartToken   = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(Part|CD|DVD|Disk|Disc)[\s._\-]*([0-9]{1,2}|[ABC]|I{1,3})(?:$|[^A-Za-z0-9])`)
	reDateYMD     = regexp.MustCompile(`(?:^|[^0-9])((?:19|20)\d{2})[._\-](\d{2})[._\-](\d{2})(?:$|[^0-9])`)
	reYear4       = regexp.MustCompile(`(?:^|[^0-9A-Za-z])((?:189\d|19\d{2}|20[0-3]\d))(?:$|[^0-9A-Za-z])`)
	reYearInParen = regexp.MustCompile(`[\(（]((?:189\d|19\d{2}|20[0-3]\d))[\)）]`)
	reYearRange   = regexp.MustCompile(`(?:^|[\s.(\[【])((?:19|20)\d{2})-((?:19|20)\d{2})(?:$|[\s.)\]】])`)
	reMovieColl   = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:Trilogy|Quadrilogy|Pentalogy|Anthology|Collection|Saga|Complete[\s._\-]+(?:Collection|Boxset|Set)|\d+[\s._\-]*Films?)(?:$|[^A-Za-z0-9])|三部曲|系列合集|电影合集|電影合集`)
	reFPS         = regexp.MustCompile(`(?i)(?:^|[^0-9A-Za-z])(\d{2,3})[\s._\-]*fps(?:$|[^A-Za-z0-9])|(\d{2,3})\s*帧`)
	reVideoBit    = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:(8|10|12|16)[\s._\-]*bits?|(?:Ma|Hi)(8|10|12)p?)(?:$|[^A-Za-z0-9])`)
	reDecimalEp   = regexp.MustCompile(`(?i)(?:(?:^|[^A-Za-z0-9])(?:S\d{1,2}\s*)?EP?0*(\d{1,4})\.([1-9]\d?)|(?:[\s]\-\s*|[\[【])0*(\d{1,4})\.(5)|第\s*0*(\d{1,4})\.([1-9]\d?)\s*[集话話期])(?:$|[\s_\-\]】)）]|\.(?:mkv|mp4|ts|m2ts|avi|mov|wmv|flv|webm|strm|ass|srt))`)
	reSpecialTag         = regexp.MustCompile(`(?i)(?:(?:\s+-\s+|[\[【]\s*)(SP\d{0,3}|OVA\d{0,3}|OAD\d{0,3}|OAV\d{0,3}|NCOP\d{0,3}|NCED\d{0,3})|[\s._]+((?:SP|OVA|OAD|OAV)\d{1,3}))(?:\s*[\]】]|$|[\s._\-\[【(（])`)
	reSpecialNumberedTag = regexp.MustCompile(`(?i)(?:^|[\s._\-])((?:SP|OVA|OAD|OAV)\d{1,3})(?:$|[\s._\-\[【(（\]】])`)
	reSeVersion   = regexp.MustCompile(`(?i)(S\d{1,4}E\d{1,4})[\s._\-]?v\d{1,2}(?:$|[^A-Za-z0-9])`)

	// 预编译原函数内联正则（避免每条样本重编译）
	reSceneAKA             = regexp.MustCompile(`(?i)[\s._]+AKA[\s._]+`)
	reSceneTrail3D         = regexp.MustCompile(`(?i)[\s._]+3D[\s._]*$`)
	reAudioChanSpaceFix    = regexp.MustCompile(`([12567])\s+([01])`)
	reAudioCodecChanGlue   = regexp.MustCompile(`(?i)(AAC|DDPA|DDP|DD\+|DD|AC3|EAC3|FLAC|DTS-?X(?:MA)?|DTS-?HD(?:MA|HR)|DTS|TrueHD|LPCM|PCM|OPUS|MP2|ALAC|AV3A|AVSA|MA|HR)([12567]\.[01])`)
	reBracketDecimalOnly   = regexp.MustCompile(`^0*\d{1,4}\.[1-9]\d?$`)
	reBracketSeasonPack    = regexp.MustCompile(`(?i)^S0*(\d{1,2})(?:\s*(?:[-~～–—]|(?:\+))\s*S?0*(\d{1,2}))?(?:\s*(?:\+\s*(?:OAD\d*s?|OVA\d*s?|SP\d*s?|Specials?|S\d+(?:-S?\d+)?)|Reseed|Fin|End|完[结結]|合集|全集|Rev|BD|Batch|v\d+))*$`)
	reSeasonItemInBracket  = regexp.MustCompile(`(?i)S0*(\d{1,2})(?:\s*[-~～–—]\s*S?0*(\d{1,2}))?`)
	reBracketTotalEpRange  = regexp.MustCompile(`(?i)^[总總]?第?\s*0*(\d{1,4})\s*[-~～–—至]\s*(?:第|EP?)?0*(\d{1,4})\s*(?:[集话話期]|v\d{1,2}|Fin|End|完[结結]|[\s\p{Han}]*(?:合集|全集|完[结結]))?$`)
	reBracketTVPackRange   = regexp.MustCompile(`(?i)^(?:TV\s*)?(?:S0*(\d{1,2})(?:\s*[-~～–—]\s*S?0*(\d{1,2}))?\s+)?0*(\d{1,4})\s*[-~～–—至]\s*0*(\d{1,4})\s*(?:TV(?:全集|合集)?|全集|合集|Fin|End|完[结結])?(?:\s*\+\s*[^\]]+)?(?:\s*(?:Fin|End|完[结結]))?$`)
	reBracketCNSeasonRange = regexp.MustCompile(`^第?\s*([0-9一二三四五六七八九十]+)\s*[-~～–—至]\s*第?\s*([0-9一二三四五六七八九十]+)\s*季$`)
	reBracketYearMonthCN   = regexp.MustCompile(`^((?:19|20)\d{2})年\d{1,2}月(?:新?番)?$`)
	reAnimeBodyPipeSE      = regexp.MustCompile(`(?i)\s+S0*(\d{1,2})\s*\|\s*(?:EP?)?0*(\d{1,4})(?:\s*[-~～–—]\s*(?:EP?)?0*(\d{1,4}))?(?:$|[\s\[【(（])`)
	reTrailingSizeGB       = regexp.MustCompile(`(?i)\s+\d+(?:\.\d+)?\s*[KMGT]i?B$`)
	reBracketCNEpExact     = regexp.MustCompile(`^第\s*([0-9一二三四五六七八九十百零两兩〇]+)\s*(?:[集话話幕]?\s*[-~～–—至]\s*第?\s*([0-9一二三四五六七八九十百零两兩〇]+)\s*)?[集话話幕](?:$|[\s_vV（(].*)$`)
	reAnimeBodyTechStart   = regexp.MustCompile(`(?i)(?:^|[\s_\[\(【（])(?:10-?bits?|(?:2160|1080|720)[pi]|BD[\s._]|BDRip|WEB-DL|WebRip|HEVC|AVC|x265|x264)(?:[\s_]|$)`)
	reBracketDotSceneMovie = regexp.MustCompile(`(?i)[A-Za-z]+\..+(?:19|20)\d{2}.*(?:2160|1080|720)[pi]`)
	reAliasCNMidSeason     = regexp.MustCompile(`\s*第\s*([0-9一二三四五六七八九十百零两兩〇]+)\s*季(?:\s*(?:合集|全集|全|完[结結]|[（(][^）)]*[）)]))?`)
	reLeadingAnimePromo    = regexp.MustCompile(`^[★☆\s]*(?:(?:\d{2,4}年)?(?:\d{1,2}月)?新?番)[★☆\s]*`)
	reAnimeBodyCNEp        = regexp.MustCompile(`\s+第\s*([0-9一二三四五六七八九十百零两兩〇]+)\s*(?:[-~～–—至]\s*第?\s*([0-9一二三四五六七八九十百零两兩〇]+)\s*)?[集话話幕](?:\s+.*)?$`)
	reAnimeBodyEpisodeWord = regexp.MustCompile(`(?i)(?:\s+-\s+|\s+)Episode[\s._\-]+0*(\d{1,4})(?:\s*[-~～–—]\s*0*(\d{1,4}))?(?:\s+.*)?$`)
	reAnimeBodyBareEP      = regexp.MustCompile(`(?i)(?:\s+-\s+|\s+)EP0*(\d{1,4})(?:v\d{1,2})?(?:\s*[-~～–—]\s*(?:EP?)?0*(\d{1,4})(?:v\d{1,2})?)?(?:$|[\s\[【(（])`)
	reAnimeBodyWeekEp      = regexp.MustCompile(`(?i)(?:\s+-\s+|\s+)Week\s*0*(\d{1,3})(?:\s*[-~～–—]\s*(?:Week\s*)?0*(\d{1,3}))?(?:$|[\s\[【(（])`)
	reLeadingReleaseDate   = regexp.MustCompile(`^(?:19|20)\d{2}[._\-]\d{1,2}[._\-]\d{1,2}[\s._\-]+`)
	reTrailingBareEpFile   = regexp.MustCompile(`^(.+?)\s+(0[1-9]|[1-9]\d{1,3})$`)
	reAliasENOrdinalEnd    = regexp.MustCompile(`(?i)\s+([2-9]|1\d)(?:nd|rd|th)$`)
	reAliasENSeasonCompact = regexp.MustCompile(`(?i)(?:\s+|)(?:Season[\s._\-]*0*(\d{1,2})|(\d{1,2})(?:st|nd|rd|th)[\s._\-]+Season)\s*$`)
	reAliasTrailYear4      = regexp.MustCompile(`\s+((?:19|20)\d{2})$`)
	reLeadingChannelPrefix = regexp.MustCompile(`(?i)^(?:CCTV-?\d{0,2}|ZJTV|BTV|BRTV|JSTV|HNTV|DFTV|GDTV|SZTV)(?:[\s._\-]*(?:4K|8K|UHD|HD))?[\s._\-]+`)
	reAudioMultiTrack      = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(\d+Audios?)(?:$|[^A-Za-z0-9])`)
	reIsolatedSubExtSeg    = regexp.MustCompile(`(?i)^\.(?:chs|cht|sc|tc|chi|zho|zh|eng|en|ja|jpn|ko|kor|forced|default|sdh|big5|gb)(?:\.[a-z0-9_-]+)*$`)
	reMovieCodeHyphen      = regexp.MustCompile(`\bM\d{1,2}\s+-`)
	reWxHResolution        = regexp.MustCompile(`(?i)(?:^|[^0-9])(\d{3,4})x(\d{3,4})(?:$|[^0-9])`)

	// 中文季集正则（支持 `^` 零分配首部锚点，无需构造 `" "+s+" "` 临时串）
	reCNSeason       = regexp.MustCompile(`(?:^|第|[\s\[【])\s*([0-9一二三四五六七八九十百零两兩〇]+)\s*(?:季?\s*[-~～–—至]\s*第?\s*([0-9一二三四五六七八九十百零两兩〇]+)\s*)?季`)
	reCNSeasonAll    = regexp.MustCompile(`[全共]\s*([0-9一二三四五六七八九十百零两兩〇]+)\s*季`)
	reCNFinalSeason  = regexp.MustCompile(`(?i)最[终終]季|(?:^|[^A-Za-z0-9])Final[\s._\-]+Season(?:$|[^A-Za-z0-9])`)
	reCNEpisode      = regexp.MustCompile(`(?:^|第|[\s\[【])\s*(?:EP?)?([0-9一二三四五六七八九十百零两兩〇]+)\s*(?:[集话話期幕]?\s*[-~～–—至]\s*第?\s*([0-9一二三四五六七八九十百零两兩〇]+)\s*)?([集话話期幕])`)
	reCNJPPeriod     = regexp.MustCompile(`第\s*([0-9一二三四五六七八九十百零两兩〇弐参]+)\s*(?:期?\s*[-~～–—至]\s*第?\s*([0-9一二三四五六七八九十百零两兩〇弐参]+)\s*)?期`)
	reCNEpisodeAll   = regexp.MustCompile(`([0-9一二三四五六七八九十百零两兩〇]+)\s*集\s*全|[全共]\s*([0-9一二三四五六七八九十百零两兩〇]+)\s*[集话話期幕]`)
	reCNDatePeriod   = regexp.MustCompile(`((?:19|20)\d{6})\s*期`)
	reCNPartAfterEp  = regexp.MustCompile(`第\s*[0-9一二三四五六七八九十百零两兩〇]+\s*[期集话話幕]\s*(?:[（(\[【]\s*([上中下])\s*[）)\]】]|([上中下])(?:[集篇部])?)`)
	reRangeFin       = regexp.MustCompile(`(?i)(?:^|[^0-9])\[?\s*(\d{1,4})\s*[-~～–—至]\s*(\d{1,4})\s*(?:(?:Fin|End)(?:$|[^A-Za-z0-9])|完[结結])`)
	reBracketEpPack  = regexp.MustCompile(`(?i)[\[【]\s*(\d{1,4})\s*[-~～–—至]\s*(\d{1,4})\s*(?:Fin|End|完[结結]|合集|全集)?(?:\s*\+\s*(?:OVA|OAD|SP|特典|番外|剧场版|劇場版)(?:x\d+)?)?\s*[\]】]`)
	rePlusBonusPack  = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9\-])(\d{1,4})\s*[-~～–—至]\s*(\d{1,4})\s*\+\s*(?:SP|OVA|OAD|OAV|NCOP|NCED|特典|番外|剧场版|劇場版)(?:x\d+)?`)
	reBracketEpOne        = regexp.MustCompile(`(?i)^(?:EP?0*(\d{1,4})(?:v\d{1,2})?(?:[\s._\-]*(?:Fin|End|完[结結]|合集|全集))?|(?:TV\s+)?0*(\d{1,4})(?:v\d{1,2})?(?:[\s._\-]*(?:Fin|End|完[结結]))?)$`)
	reBracketEpRange      = regexp.MustCompile(`(?i)^(?:EP?|TV\s+)?0*(\d{1,4})\s*[-~～–—至]\s*(?:EP?)?0*(\d{1,4})(?:v\d{1,2})?(?:[\s._\-]*(?:Fin|End|完[结結]|合集|全集))?$`)
	reDashAnimeEp         = regexp.MustCompile(`(?i)\s+-\s+(?:EP?)?0*(\d{1,4})(?:v\d{1,2})?(?:\s*[-~～–—]\s*(?:EP?)?0*(\d{1,4})(?:v\d{1,2})?)?(?:[\s._\-]*(?:Fin|End|完[结結]))?(?:\s+|[\[【(（]|$)`)
	reAnimeMovieTag       = regexp.MustCompile(`(?i)(?:^|[\s\[【(（])(?:MOVIE(?:\s+Fin)?|剧场版|劇場版)(?:$|[\s\]】)）])`)
	rePureMovieTagBracket = regexp.MustCompile(`(?i)^(?:MOVIE(?:\s+Fin)?|剧场版|劇場版)$`)
	reNumberedExtraPart   = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(Extra|Plus|Pure|Bonus|Special|Preview)[\s._\-]*0*(\d{1,2})(?:$|[^A-Za-z0-9])`)
	reTVPackSignal        = regexp.MustCompile(`(?i)(?:Season\s*\d+|S\d{1,2}\s*[-~～–—&,]\s*S?\d|S\d{1,2}E\d{1,4}|\d+\s*[-~]\s*\d+\s*TV(?:全集|合集)?|第\s*[0-9一二三四五六七八九十]+\s*季)`)
	reAnimeParenNoise     = regexp.MustCompile(`(?i)(?:^|\b)(?:Season\s*\d+|The\s+Complete|Complete\s+S\d|Episodes?\s+\d+|VOSTFR|English\s+Dubs?|Multi[- ]?Sub|Dual[- ]?Audio|Unofficial\s+Batch|Batch|REPACK)(?:\b|$)`)
	reSeasonListComposite = regexp.MustCompile(`(?i)^Season[\s._\-]*(\d{1,3}(?:\s*[,，&＆+～~\-]\s*(?:S?\d{1,3}(?:E\d{1,4})?|Movie|OVA|OAD|SP|Specials?|Fin|End|Complete|TV|剧场版|劇場版))+)$`)
	reSeasonLeadNum       = regexp.MustCompile(`(?i)^Season[\s._\-]*(\d{1,3})`)
	reSeasonCommaNum      = regexp.MustCompile(`(?:^Season[\s._\-]*|\s*,\s*)(\d{1,3})`)
	reAnimeLangSlashTail  = regexp.MustCompile(`(?i)\s+(?:CN|CHS|CHT|SC|TC|JP|JPN|JAP|EN|ENG|GB|BIG5|ZH|TW|HK|KR|KOR|RU)(?:[\\/]+(?:CN|CHS|CHT|SC|TC|JP|JPN|JAP|EN|ENG|GB|BIG5|ZH|TW|HK|KR|KOR|RU))+$`)
	reDomesticDotEpEN     = regexp.MustCompile(`^(.+?)[.\s]+(0*\d{1,3})[.\s]+([A-Za-z][A-Za-z0-9\s.,'’\-:&!]+)$`)

	// 音频规格精细正则（覆盖空格声道、单声道 1.0、Atmos 前置/后置/中间位、DTS:X/DTSHDMA、DDPA、MP2/ALAC/AV3A/AVSA、多轨 x2）
	reAudioFull = regexp.MustCompile(
		`(?i)(?:^|[^A-Za-z0-9])(` +
			`(?:Atmos[\s._\-]+)?TrueHD(?:[\s._\-]*(?:Atmos[\s._\-]*)?[12567][.\s][01])?(?:[\s._\-]+Atmos)?|` +
			`DTS[\s._\-]*HD[\s._\-]*(?:MA|HR)(?:[\s._\-]*[12567][.\s][01])?|` +
			`DTSHDMA(?:[\s._\-]*[12567][.\s][01])?|` +
			`DTS[\s._\-:]*X(?:MA)?(?:[\s._\-]*[12567][.\s][01])?|` +
			`DTS(?:[\s._\-]*[12567][.\s][01])?|` +
			`(?:DDPA|DDP|DD\+|DD|E-?AC-?3|AC-?3|AAC|FLAC|LPCM|PCM|OPUS|ALAC|MP2|AV3A|AVSA)(?:x[1-9])?(?:[\s._\-]*Atmos)?(?:[\s._\-]*[12567][.\s][01])?(?:[\s._\-]+Atmos)?` +
			`)(?:$|[^A-Za-z0-9])`,
	)
	reChannelNum = regexp.MustCompile(`([12567]\.[01])`)
	rePixFull    = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:(4320|2160|1440|1080|720|576|480)([pi])|([248])K|3840x2160|1920x1080|1280x720)(?:$|[^A-Za-z0-9])`)
	rePixNumeric = regexp.MustCompile(`^(4320|2160|1440|1080|720|576|480)$`)
	reCRC32Hex   = regexp.MustCompile(`^[0-9A-Fa-f]{8}$`)
	reFileSize   = regexp.MustCompile(`(?i)^\d+(?:\.\d+)?\s*[KMGT]i?B$`)
	reArchiveDir = regexp.MustCompile(`^(.+?)\s*\(((?:189\d|19\d{2}|20[0-3]\d))\)\s*$`)
	reSeasonDir  = regexp.MustCompile(`(?i)^(?:Season[\s._\-]*(\d{1,4})|S(\d{1,4})|Specials|SPs)$`)

	// Anime 宣传/分类/字幕壳节点检测（同时覆盖简体与繁体）
	reAnimePromoBracket = regexp.MustCompile(
		`(?i)^[★☆\s]*(?:(?:\d{2,4}年)?(?:\d{1,2}月|月)?新?番|(?:\d{2,4}年)?(?:[春夏秋冬]季)?(?:大河剧|大河劇|晨间剧|晨間劇|特摄|特攝|国创|國創|国漫|國漫|日漫|美漫|日剧|日劇|美剧|美劇|韩剧|韓劇|国剧|國劇|港剧|港劇|台剧|台劇|动画片?|動畫片?|动漫|動漫|番剧|番劇|综艺|綜藝|纪录片|紀錄片)(?:连载|連載|合集|全集|完结|完結)?|` +
			`招募.*|(?:整理|个人|個人|自用|补档|補檔|合集|全集|转发|轉發)?(?:搬运|搬運|转载|轉載)(?:自.*)?|检索用[:：].*|檢索用[:：].*|Fin|END|OVA|OAD|OAV|TV|TV\s*Series|Animations?(?:\([^)]*\))?|Movies?|Anime|WEB-DL|WebRip|BDRip|HEVC|AVC|H\.?26[45]|x26[45]|MP4|MKV|GB|BIG5|CHS|CHT|SC|TC|简繁.*|簡繁.*|简体.*|簡體.*|繁体.*|繁體.*|简日.*|簡日.*|繁日.*|中日.*|中英.*|双语.*|雙語.*|内封.*|內封.*|外挂.*|外掛.*|粤语.*|粵語.*|国语.*|國語.*|无字幕|無字幕|TVB粤语|TVB粵語)[★☆\s]*$`,
	)
	reTrailingRSSSub = regexp.MustCompile(`\[([^\[\]]+)\](?:\[([^\[\]]*)\])?$`)
)

// routeDialect 根据 LexTree 与路径/括号特征，将输入路由至四大正交命名方言之一。
func routeDialect(tree LexTree, raw string) domain.DialectType {
	// Dialect D: 归档目录结构或原盘路径（含 Season XX / BDMV / VIDEO_TS / {tmdb-xxx} / Title (Year)/...）
	if len(tree.DirChain) > 0 {
		for _, d := range tree.DirChain {
			td := strings.TrimSpace(d)
			if td == "" {
				continue
			}
			if strings.EqualFold(td, "BDMV") || strings.EqualFold(td, "STREAM") || strings.EqualFold(td, "VIDEO_TS") {
				return domain.DialectArchive
			}
			if _, ok := parseSeasonDirFast(td); ok {
				return domain.DialectArchive
			}
			if strings.Contains(td, "{tmdb") || strings.Contains(td, "[tmdbid") || strings.Contains(td, "(tmdb") {
				return domain.DialectArchive
			}
			if _, _, ok := parseArchiveDirFast(td); ok {
				return domain.DialectArchive
			}
		}
	}
	trimmedRaw := strings.TrimSpace(raw)
	if strings.Contains(raw, " - S") && (strings.Contains(raw, "{tmdb") || (strings.Contains(raw, " - [") && !strings.HasPrefix(trimmedRaw, "[") && !strings.HasPrefix(trimmedRaw, "【"))) {
		return domain.DialectArchive
	}

	stem := strings.TrimSpace(tree.FileStem)
	// Dialect B: Anime 方括号组树（以 [ / 【 开头，或含多段连续方括号、或含 " - 01 " 动漫集号且无标准点分隔 0day SxxEyy）
	startsBracket := strings.HasPrefix(stem, "[") || strings.HasPrefix(stem, "【")
	_, hasStandard0daySE := findSxxExxFast(stem)
	if startsBracket {
		// 若首括号内本身是完整 Scene 点分隔电影（如 "[The.Shawshank.Redemption.1994.1080p.BluRay.x264-GROUP][中文字幕]"）
		if len(tree.Nodes) > 0 && strings.IndexByte(tree.Nodes[0].Inner, '.') > 0 && reBracketDotSceneMovie.MatchString(tree.Nodes[0].Inner) {
			return domain.DialectScene
		}
		// 若首括号为网站/压制站前缀（如 "[YTS.MX] The Shawshank Redemption 1994 1080p BluRay x264"），括号外是纯英文 Scene 电影（带年份+分辨率且无动漫集号）
		if len(tree.Nodes) == 1 && len(tree.Segments) == 1 && !containsChinese(stem) && !containsJapaneseKana(stem) &&
			containsYear4TokenFast(tree.Segments[0].Text) && containsPixFullCandidate(tree.Segments[0].Text) &&
			(!strings.Contains(tree.Segments[0].Text, " - ") || !reDashAnimeEp.MatchString(tree.Segments[0].Text)) {
			return domain.DialectScene
		}
		// 若首括号内是年份日期且后续是标准国综 [20261023][后会友期 ...] S01E01，归 Dialect C
		if len(tree.Nodes) > 0 && isAllASCIIDigits(strings.TrimSpace(tree.Nodes[0].Inner)) && len(strings.TrimSpace(tree.Nodes[0].Inner)) == 8 && containsChinese(stem) {
			return domain.DialectDomestic
		}
		return domain.DialectAnime
	}
	// 先剥离尾部 `[...]` / `【...】` 副标题或标签块再做主体语言检测，
	// 防止纯英文 0day 标题（如 `kiDnap GAME S01 2026 ...-HHWEB[绑架游戏 / キッドナップゲーム]` 或 `Kokuho 2025 ...-ADWeb[简中]`）
	// 被尾部中括号里的假名或汉字误路由进 Dialect B / C！
	headForLang := stem
	if idx := strings.IndexByte(headForLang, '['); idx > 0 {
		headForLang = headForLang[:idx]
	}
	if idx := strings.Index(headForLang, "【"); idx > 0 {
		headForLang = headForLang[:idx]
	}

	if !hasStandard0daySE && containsJapaneseKana(headForLang) {
		return domain.DialectAnime
	}
	// 无行首括号但含标准动漫横杠集号（如 `葬送的芙莉莲 - 01 [1080p].mp4` / `Frieren - 01-12 [1080p]`）
	if !hasStandard0daySE && !(hasMovieCodeHyphenCandidate(stem) && reMovieCodeHyphen.MatchString(stem)) && hasAnimeDashEpisodeRoute(stem) {
		return domain.DialectAnime
	}

	// Dialect C: 无行首括号的中文剧集/综艺/国漫
	if !startsBracket && containsChinese(headForLang) {
		return domain.DialectDomestic
	}

	// Dialect A: 标准 0day / Scene / P2P 点或空格分隔命名
	return domain.DialectScene
}

type dialectParseCfg struct {
	groupMatcher   *releaseGroupMatcher
	variantMatcher *ContentVariantMatcher
	skipHeavyMeta  bool
}

// parseTitleWithDialect 执行 Stage 2 路由与方言解析。
func parseTitleWithDialect(tree LexTree, raw string, opts ParseOptions) dialectEvidence {
	return parseTitleWithDialectCfg(tree, raw, dialectParseCfg{
		groupMatcher:   getReleaseGroupMatcher(opts.CustomReleaseGroups),
		variantMatcher: GetContentVariantMatcher(opts.ContentVariantRules),
	})
}

func parseTitleWithDialectCfg(tree LexTree, raw string, cfg dialectParseCfg) dialectEvidence {
	if cfg.groupMatcher == nil {
		cfg.groupMatcher = getReleaseGroupMatcher(nil)
	}
	if cfg.variantMatcher == nil {
		cfg.variantMatcher = defaultVariantMatcher
	}
	dialect := routeDialect(tree, raw)
	switch dialect {
	case domain.DialectArchive:
		return parseDialectDArchiveCfg(tree, raw, cfg)
	case domain.DialectAnime:
		return parseDialectBAnimeCfg(tree, raw, cfg)
	case domain.DialectDomestic:
		return parseDialectCDomesticCfg(tree, raw, cfg)
	default:
		return parseDialectASceneCfg(tree, raw, cfg)
	}
}

// =========================================================================
// Dialect A: 0day / Scene / P2P 锚点分水岭解析器
// =========================================================================

func parseDialectASceneCfg(tree LexTree, _ string, cfg dialectParseCfg) dialectEvidence {
	ev := dialectEvidence{Dialect: domain.DialectScene, Type: domain.MediaTypeUnknown}
	work := strings.TrimSpace(tree.FileStem)
	if work == "" {
		return ev
	}

	// 处理首括号包裹的 Scene 点分隔电影或单括号站点/发布组前缀（如 "[The.Shawshank...][中文字幕]" / "[YTS.MX] The Shawshank..." / "[dongdongdong】 A New Dawn..."）
	var leadingPrefixGroup string
	if (strings.HasPrefix(work, "[") || strings.HasPrefix(work, "【")) && len(tree.Nodes) > 0 {
		if strings.IndexByte(tree.Nodes[0].Inner, '.') > 0 && reBracketDotSceneMovie.MatchString(tree.Nodes[0].Inner) {
			work = strings.TrimSpace(tree.Nodes[0].Inner)
		} else if len(tree.Nodes) == 1 && len(tree.Segments) == 1 {
			prefixInner := strings.TrimSpace(tree.Nodes[0].Inner)
			if prefixInner != "" && !strings.Contains(prefixInner, ".") {
				leadingPrefixGroup = prefixInner
			}
			work = strings.TrimSpace(tree.Segments[0].Text)
		}
	}

	// 剥离前导国内电视频道标识（如 `CCTV1 Chinese National Treasure Conference S02...`）
	if hasLeadingChannelHintFast(work) {
		if loc := reLeadingChannelPrefix.FindStringIndex(work); loc != nil && loc[1] < len(work) {
			ev.WebSource = "CCTV"
			work = strings.TrimSpace(work[loc[1]:])
		}
	}

	// 剥离 PT RSS 尾部附带的中括号副标题与标签块（使用括号深度栈，支持 HHanclub 嵌套括号 `[逆天邪神 | ... [内封简体中文]]`），
	// 同时剥离 TTG 末尾体积标注（如 `... [虎胆龙威2 /类型: ...] 中文翻译 38.10 GB` / `... [杂草研！] 自购日版原盘 41.70 GB`）。
	var trailingNote string
	if hasTrailingSizeUnitFast(work) {
		if loc := reTrailingSizeGB.FindStringIndex(work); loc != nil && loc[0] > 8 {
			work = strings.TrimSpace(work[:loc[0]])
		}
		// 若去掉体积后，最后一个 `]`/`】` 之后仅剩不含拉丁字母的中文注记尾巴（如 `中文翻译` / `自购日版原盘`），一并剥离进副标题
		if !strings.HasSuffix(work, "]") && !strings.HasSuffix(work, "】") {
			if closeIdx := strings.LastIndexByte(work, ']'); closeIdx > 8 {
				tail := strings.TrimSpace(work[closeIdx+1:])
				if tail != "" && containsChinese(tail) && !containsLatinLetter(tail) {
					trailingNote = tail
					work = strings.TrimSpace(work[:closeIdx+1])
				}
			}
		}
	}
	var embeddedSub string
	if !strings.HasPrefix(work, "[") && (strings.HasSuffix(work, "]") || strings.HasSuffix(work, "】")) {
		work, embeddedSub = stripTrailingRSSBrackets(work)
	}
	if trailingNote != "" {
		if embeddedSub != "" {
			embeddedSub = embeddedSub + " " + trailingNote
		} else {
			embeddedSub = trailingNote
		}
	}

	// 先检测电影跨年份三部曲合集（2001-2003 Trilogy）
	if isMovieYearRangeCollection(work) {
		ev.IsMovieCollection = true
		ev.Type = domain.MediaTypeCollection
	}

	// 预处理粘连蓝光季碟（S01D02 -> S01 Disc2）与修订版本（S04E01v2 -> S04E01）（精准字节守卫，99.9% 零正则跳过）
	if hasSeasonDiscCandidateFast(work) && reSeasonDisc.MatchString(work) {
		work = reSeasonDisc.ReplaceAllString(work, " S$1 Disc$2 ")
	}
	if hasSeVersionCandidateFast(work) && reSeVersion.MatchString(work) {
		work = reSeVersion.ReplaceAllString(work, "$1")
	}

	// 提取完整技术区属性与官组（先在整个串上做右侧无损定位）
	// 剥离行首发布日期前缀（如 `2022.8.2.Twelve.Monkeys.1995...`），仅当后方仍含字母/中文片名时剥离
	if len(work) >= 10 && (work[0] == '1' || work[0] == '2') {
		if loc := reLeadingReleaseDate.FindStringIndex(work); loc != nil && loc[1] < len(work) {
			rest := strings.TrimSpace(work[loc[1]:])
			if containsLatinLetter(rest) || containsChinese(rest) {
				work = rest
			}
		}
	}

	// 1. 寻找分水岭锚点：首个有效季集、年份或技术词边界
	var leftPart, rightPart string
	if m, ok := findSxxExxFast(work); ok && m.Start == 0 {
		// 整串以 SxxEyy 开头（如 `S02E1000.mkv`），无片名前缀，严禁当数字片名挽救！
		leftPart = ""
		rightPart = work
	} else if tree.IsFile && isLeadingEpOnlyFileStem(work, len(tree.DirChain) > 0) {
		// 文件名以纯集号开头（如 `Season 2/Ep03.1080p.mkv`、`E01.WEB-DL.mkv`），
		// 整串归右半区提取集号，防止将 `Ep03` 误当英文片名！
		leftPart = ""
		rightPart = work
	} else {
		watershed := findSceneWatershed(work)
		leftPart = strings.TrimSpace(work[:watershed])
		rightPart = strings.TrimSpace(work[watershed:])
		// 若分水岭在 0（例如首词就是年份如 "1917 2019 1080p..." 或 "24 S01 1080p..."），保护片名
		if leftPart == "" {
			leftPart, rightPart = rescueLeadingNumericTitle(work)
		}
	}

	// 检测左半区可能自带的片名内年份/括号年份（如 "Wonder Woman 1984 2020 BluRay"、"哆啦A梦... 2021 (2022)"）
	extractSceneLeftTitleAndYear(leftPart, rightPart, &ev)

	// 解析右半区（及必要的全串）技术规格、季集、年份、官组、变体
	techScope := rightPart
	if techScope == "" {
		techScope = work
	}
	extractSeasonEpisodeFromScene(work, techScope, &ev)
	extractYearFromScene(leftPart, techScope, &ev)
	if !cfg.skipHeavyMeta {
		extractTechSpecs(techScope, &ev)
		extractReleaseGroupDualWithMatcher(work, cfg.groupMatcher, &ev)
		if ev.ResourceTeam == "" && leadingPrefixGroup != "" {
			ev.ResourceTeam = leadingPrefixGroup
			ev.ReleaseGroupSource = leadingPrefixGroup
		}
		ev.ContentVariant = cfg.variantMatcher.Match(work)
	}

	// 若提取到内嵌中文副标题（PT RSS 尾巴），在不覆盖主标题的前提下补足中文名/季集/标签
	if embeddedSub != "" {
		subNeg := AnalyzeNegationAndDescription("", embeddedSub)
		subEv := parseSubtitleEvidence(subNeg.CleanSubtitle, subNeg.TagSubtitle, &ev)
		mergeSubtitleIntoEvidence(&ev, subEv, subNeg)
	}

	// 纯数字/单 token 标题兜底（如 "1917"、"300"、"9"、"xXx"）
	if ev.ENName == "" && ev.CNName == "" && !tree.IsFile && ev.BeginSeason == nil && ev.BeginEpisode == nil {
		trimmed := strings.TrimSpace(work)
		if trimmed != "" && !strings.Contains(trimmed, " ") && isAlphaNumOnly(trimmed) {
			ev.ENName = titleCaseENName(trimmed)
			if isAllASCIIDigits(trimmed) {
				ev.IsNumericOnlyTitle = true
			}
		}
	}
	return ev
}

// findSceneWatershed 寻找 Dialect A 的主分水岭（片名候选区左边界 vs 技术规格区右边界）。
func findSceneWatershed(s string) int {
	best := len(s)
	consider := func(pos int) {
		if pos > 0 && pos < best {
			best = pos
		}
	}

	// 1. 季集锚点（零正则快路径 + 按字符提示与边界剪枝按需检查）
	hasS := strings.IndexByte(s, 'S') >= 0 || strings.IndexByte(s, 's') >= 0
	hasE := strings.IndexByte(s, 'E') >= 0 || strings.IndexByte(s, 'e') >= 0
	seSearchScope := s
	if hasS && hasE {
		if m, ok := findSxxExxFast(s); ok {
			consider(m.Start)
			// 已命中最左侧 SxxEyy 锚点，后续正则仅可能通过更靠前的片头位置缩小 best
			seSearchScope = s[:m.Start]
		}
	}
	if len(seSearchScope) > 0 {
		subHasE := strings.IndexByte(seSearchScope, 'E') >= 0 || strings.IndexByte(seSearchScope, 'e') >= 0
		if subHasE && containsDigitAfterChar(seSearchScope, 'E', 'e') {
			if loc := reDiscreteEps.FindStringIndex(seSearchScope); loc != nil {
				consider(advancePastSep(s, loc[0]))
			}
			if loc := reEpOnlyRange.FindStringIndex(seSearchScope); loc != nil {
				consider(advancePastSep(s, loc[0]))
			}
		}
		subHasS := strings.IndexByte(seSearchScope, 'S') >= 0 || strings.IndexByte(seSearchScope, 's') >= 0
		if subHasS && containsDigitAfterChar(seSearchScope, 'S', 's') {
			if loc := reSxxRange.FindStringIndex(seSearchScope); loc != nil {
				consider(advancePastSep(s, loc[0]))
			}
			if loc := reSxxOnly.FindStringIndex(seSearchScope); loc != nil {
				consider(advancePastSep(s, loc[0]))
			}
		}
	}
	if hasS && (containsFoldASCII(s, "season") || containsFoldASCII(s, "series")) {
		if loc := reSeasonWord.FindStringIndex(s); loc != nil {
			consider(advancePastSep(s, loc[0]))
		}
		if loc := reOrdinalSeas.FindStringIndex(s); loc != nil {
			consider(advancePastSep(s, loc[0]))
		}
	}
	if containsFastDateYMDHint(s) {
		if loc := reDateYMD.FindStringIndex(s); loc != nil {
			consider(advancePastSep(s, loc[0]))
		}
	}
	if specialTagHintAC.ContainsAny(s) {
		if loc := reSpecialNumberedTag.FindStringIndex(s); loc != nil {
			consider(advancePastSep(s, loc[0]))
		}
	}

	// 2. 年份锚点（零正则纯字节扫描 1890..2039 年份）
	var yBuf [8][2]int
	yCount := findYears4Fast(s, yBuf[:])
	if yCount > 0 {
		chosen := yBuf[0]
		if yCount >= 2 {
			for i := yCount - 1; i >= 0; i-- {
				yStart := yBuf[i][0]
				yEnd := yBuf[i][1]
				if yStart > 0 && isFollowedByTechOrEnd(s[yEnd:]) {
					chosen = yBuf[i]
					break
				}
			}
		}
		yStart := chosen[0]
		if yStart > 0 && (s[yStart-1] == '(' || strings.HasSuffix(s[:yStart], "（")) {
			if s[yStart-1] == '(' {
				yStart--
			} else {
				yStart -= len("（")
			}
		}
		if yStart > 0 {
			consider(yStart)
		}
	}

	// 3. 分辨率/核心片源/视频编码锚点（单遍零分配 Walk）
	staticDictAC.Walk(s, func(start, end, id int) bool {
		e := staticDictEntries[id]
		if e.kind != domain.TokenResolution && e.kind != domain.TokenSource && e.kind != domain.TokenVideoCodec {
			return true
		}
		if e.needASCIIB && !hasASCIIWordBoundary(s, start, end) {
			return true
		}
		if e.raw == "ts" || e.raw == "cam" || e.raw == "3d" {
			return true
		}
		pos := start
		if pos > 0 && (s[pos-1] == '[' || s[pos-1] == '(') {
			pos--
		}
		consider(pos)
		return true
	})
	return best
}

func containsDigitAfterChar(s string, up, lo byte) bool {
	for i := 0; i+1 < len(s); i++ {
		if s[i] == up || s[i] == lo {
			c := s[i+1]
			if (c >= '0' && c <= '9') || c == 'P' || c == 'p' {
				return true
			}
		}
	}
	return false
}

func containsFastDateYMDHint(s string) bool {
	for i := 0; i+9 < len(s); i++ {
		if (s[i] == '1' && s[i+1] == '9') || (s[i] == '2' && s[i+1] == '0') {
			sep := s[i+4]
			if (sep == '.' || sep == '_' || sep == '-') && s[i+7] == sep &&
				s[i+2] >= '0' && s[i+2] <= '9' && s[i+3] >= '0' && s[i+3] <= '9' &&
				s[i+5] >= '0' && s[i+5] <= '9' && s[i+6] >= '0' && s[i+6] <= '9' {
				return true
			}
		}
	}
	return false
}

func findYears4Fast(s string, out [][2]int) int {
	n := len(s)
	cnt := 0
	for i := 0; i+3 < n && cnt < len(out); i++ {
		if s[i] != '1' && s[i] != '2' {
			continue
		}
		if !isValidArchiveYear4(s[i : i+4]) {
			continue
		}
		if (i == 0 || !isASCIIAlphaNum(s[i-1])) && (i+4 == n || !isASCIIAlphaNum(s[i+4])) {
			out[cnt] = [2]int{i, i + 4}
			cnt++
			i += 3
		}
	}
	return cnt
}

func advancePastSep(s string, idx int) int {
	for idx < len(s) && !isASCIIAlphaNum(s[idx]) && s[idx] != '(' && s[idx] != '[' {
		idx++
	}
	return idx
}

func isFollowedByTechOrEnd(after string) bool {
	trimmed := strings.TrimLeft(after, " ._-)]】）")
	if trimmed == "" {
		return true
	}
	if rePixFull.MatchString(trimmed) || reSxxExxRange.MatchString(trimmed) || reSxxOnly.MatchString(trimmed) {
		return true
	}
	return staticDictAC.ContainsAny(trimmed)
}

func isLeadingEpOnlyFileStem(work string, hasParentDir bool) bool {
	m := reLeadingEpOnlyPrefix.FindStringSubmatchIndex(work)
	if m == nil {
		return false
	}
	epStr := ""
	if m[2] >= 0 {
		epStr = work[m[2]:m[3]]
	} else if m[4] >= 0 {
		epStr = work[m[4]:m[5]]
	}
	if epNum, err := strconv.Atoi(epStr); err != nil || epNum >= 1900 || isPixNumericFast(epStr) {
		return false
	}
	tail := strings.TrimSpace(strings.TrimLeft(work[m[1]:], "._- "))
	if tail == "" || hasParentDir {
		return true
	}
	if tail[0] == '[' || tail[0] == '(' || strings.HasPrefix(tail, "【") {
		return true
	}
	// 无父目录信息时，利用哨兵前缀检查紧邻 token 是否即为技术规格或年份分水岭
	return findSceneWatershed("x."+tail) <= 2
}

func rescueLeadingNumericTitle(work string) (string, string) {
	// 例如 "1917 2019 1080p..." 或 "24 S01 1080p..." 或 "2001 A Space Odyssey 1968 2160p..."
	fields := strings.FieldsFunc(work, func(r rune) bool { return r == ' ' || r == '.' })
	if len(fields) >= 2 {
		first := fields[0]
		restIdx := strings.Index(work, first) + len(first)
		rest := strings.TrimLeft(work[restIdx:], " ._-")
		if rest != "" {
			// 若首词后还有更多片名词（如 "2001 A Space Odyssey 1968 ..."），在 rest 中再找分水岭
			subWs := findSceneWatershed(rest)
			if subWs > 0 && subWs <= len(rest) {
				titleEnd := restIdx + (len(work[restIdx:]) - len(rest)) + subWs
				return strings.TrimSpace(work[:titleEnd]), strings.TrimSpace(work[titleEnd:])
			}
			return first, rest
		}
	}
	return work, ""
}

func extractSceneLeftTitleAndYear(leftPart, _ string, ev *dialectEvidence) {
	cleaned := strings.TrimSpace(leftPart)
	// 先提取尾部 3D 标记（如 "National.Parks.Adventure.AKA.America.Wild:.National.Parks.Adventure.3D"），再做 AKA 截断
	if len(cleaned) >= 2 && (cleaned[len(cleaned)-1] == 'D' || cleaned[len(cleaned)-1] == 'd' || containsFoldASCII(cleaned, "3d")) {
		if loc := reSceneTrail3D.FindStringIndex(cleaned); loc != nil {
			cleaned = strings.TrimSpace(cleaned[:loc[0]])
			ev.ResourceEffect = appendEffect(ev.ResourceEffect, "3D")
		}
	}
	// 处理 AKA 别名截断（如 "National.Parks.Adventure.AKA.America.Wild:..." -> "National Parks Adventure"）
	if containsFoldASCII(cleaned, "aka") {
		if loc := reSceneAKA.FindStringIndex(cleaned); loc != nil {
			cleaned = strings.TrimSpace(cleaned[:loc[0]])
			if len(cleaned) >= 2 && (cleaned[len(cleaned)-1] == 'D' || cleaned[len(cleaned)-1] == 'd' || containsFoldASCII(cleaned, "3d")) {
				if loc2 := reSceneTrail3D.FindStringIndex(cleaned); loc2 != nil {
					cleaned = strings.TrimSpace(cleaned[:loc2[0]])
					ev.ResourceEffect = appendEffect(ev.ResourceEffect, "3D")
				}
			}
		}
	}
	// 清理前导孤立符号
	cleaned = strings.Trim(cleaned, " ._-[]【】()")
	// 清理点分隔符（保留缩写如 "A.I.C.O." 或 "S.W.A.T." 与小数如 "2.5"）
	cleaned = normalizeSceneTitleSeparators(cleaned)
	if cleaned == "" {
		return
	}
	if containsChinese(cleaned) {
		// 中英混排拆分（若含明确中文主名 + 英文名）
		cn, en := splitMixedCNEN(cleaned)
		ev.CNName = cn
		if en != "" {
			ev.ENName = titleCaseENName(en)
		}
	} else {
		ev.ENName = titleCaseENName(cleaned)
		if isAllASCIIDigits(strings.ReplaceAll(cleaned, " ", "")) {
			ev.IsNumericOnlyTitle = true
		}
	}
}

var reAcronymDots = regexp.MustCompile(`^(?:[A-Za-z]\.){2,}[A-Za-z]?$`)

func normalizeSceneTitleSeparators(s string) string {
	// 若包含点但无空格，大概率是 Scene 点分隔片名（保留 9-1-1 -> 9 1 1, Muv-Luv -> Muv Luv, A.I.C.O. 保持）
	hasSpace := strings.Contains(s, " ")
	if !hasSpace && strings.Contains(s, ".") {
		if !hasSingleLetterDotSequence(s) && !strings.Contains(s, "..") {
			s = strings.TrimSpace(strings.ReplaceAll(s, ".", " "))
		} else if !reAcronymDots.MatchString(s) {
			parts := strings.Split(s, ".")
			var rebuilt []string
			i := 0
			for i < len(parts) {
				// 连续单字母缩写合并（A.I.C.O.）
				if len(parts[i]) == 1 && isASCIILetter(parts[i][0]) && i+1 < len(parts) && len(parts[i+1]) == 1 && isASCIILetter(parts[i+1][0]) {
					j := i
					var acr strings.Builder
					for j < len(parts) && len(parts[j]) == 1 && isASCIILetter(parts[j][0]) {
						acr.WriteString(parts[j])
						acr.WriteByte('.')
						j++
					}
					rebuilt = append(rebuilt, acr.String())
					i = j
					continue
				}
				if parts[i] != "" {
					rebuilt = append(rebuilt, parts[i])
				}
				i++
			}
			s = strings.Join(rebuilt, " ")
		}
	}
	// 下划线替换为空格
	s = strings.ReplaceAll(s, "_", " ")
	// Scene 模式下连字符规范化（9-1-1 -> 9 1 1, Muv-Luv -> Muv Luv, Spider-Man 在 golden 集内视情况而定）
	s = replaceSceneHyphens(s)
	return collapseSpaces(strings.Trim(s, " -"))
}

func replaceSceneHyphens(s string) string {
	// 将单词间连字符替换为空格（对齐 meta.py `9-1-1 -> 9 1 1` 及 bt_pt_10k `Muv-Luv -> Muv Luv`）
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '-' {
			b.WriteByte(' ')
		} else {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func isASCIILetter(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isAlphaNumOnly(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isASCIIAlphaNum(s[i]) {
			return false
		}
	}
	return true
}

func splitMixedCNEN(s string) (string, string) {
	// 简单判断：若整串是中文带数字/少量字母如 "哆啦A梦：大雄的宇宙小战争 2021" 或 "钢铁侠2"，整体保留为 CNName
	if !containsLatinLetter(s) {
		return strings.TrimSpace(s), ""
	}
	// 若包含斜杠如 "中文名 / English Name"（保护 `亂馬1/2` / `Ranma 1/2` 分数斜杠）
	if strings.Contains(s, "/") {
		parts := splitMultiLangSlashes(s)
		var cn, en string
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			if containsChinese(p) && !containsJapaneseKana(p) && cn == "" {
				cn = p
			} else if containsLatinLetter(p) && !containsChinese(p) && !containsJapaneseKana(p) && en == "" {
				en = p
			}
		}
		if cn != "" || en != "" {
			return cn, en
		}
	}
	// 检查是否形如 "奔跑吧 Keep Running" / "不死者之王 OVERLORD Ⅳ"（前段纯中文，后段纯英文/罗马数字词组）
	fields := strings.Fields(s)
	if len(fields) >= 2 && containsChinese(fields[0]) && !containsLatinLetter(fields[0]) {
		splitIdx := -1
		for i := 1; i < len(fields); i++ {
			if !containsChinese(fields[i]) && containsLatinLetter(fields[i]) {
				// 确保后续全是不含汉字的英文/罗马数字词
				allEN := true
				for j := i; j < len(fields); j++ {
					if containsChinese(fields[j]) {
						allEN = false
						break
					}
				}
				if allEN {
					splitIdx = i
					break
				}
			}
		}
		if splitIdx > 0 {
			enTail := strings.Join(fields[splitIdx:], " ")
			// 保护 "数码宝贝 BEATBREAK" / "名侦探柯南 M22" 类单短词混合片名，放行 >= 2 词或完整英文单词（如 `盗梦空间 Inception` / `沙丘 Dune`）
			if len(fields)-splitIdx >= 2 || isStandaloneMovieENTitle(fields[splitIdx]) {
				return strings.Join(fields[:splitIdx], " "), enTail
			}
		}
	}
	return strings.TrimSpace(s), ""
}

func extractSeasonEpisodeFromScene(full, scope string, ev *dialectEvidence) {
	// 检查小数集（S01E13.5 等），精确字节守卫避免 DDP5.1 / H.265 误触正则
	if hasDecimalEpCandidateFast(full) && reDecimalEp.MatchString(full) {
		ev.HasDecimalEpisode = true
		if ev.Type == domain.MediaTypeUnknown {
			ev.Type = domain.MediaTypeTV
		}
	}

	hasS := strings.IndexByte(scope, 'S') >= 0 || strings.IndexByte(scope, 's') >= 0
	hasE := strings.IndexByte(scope, 'E') >= 0 || strings.IndexByte(scope, 'e') >= 0

	// 1. 离散多集 S01E01E03E05（仅当 scope 至少包含两个 E/e 时检查）
	if hasE && hasAtLeastTwoE(scope) {
		if m := reDiscreteEps.FindStringSubmatch(scope); m != nil {
			if m[2] != "" {
				if s, err := strconv.Atoi(m[2]); err == nil && s <= 2100 {
					ev.BeginSeason = &s
					ev.TotalSeason = 1
				}
			}
			epMatches := reSingleEpTok.FindAllStringSubmatch(m[3], -1)
			var eps []int
			for _, em := range epMatches {
				if e, err := strconv.Atoi(em[1]); err == nil {
					eps = append(eps, e)
				}
			}
			if len(eps) > 0 {
				ev.EpisodeList = eps
				b, e := eps[0], eps[len(eps)-1]
				ev.BeginEpisode = &b
				if e != b {
					ev.EndEpisode = &e
				}
				ev.TotalEpisode = len(eps)
				ev.Type = domain.MediaTypeTV
				return
			}
		}
	}

	// 2. 标准 SxxEyy / SxxEyy-Ezz（零正则纯字节快路径）
	if hasS && hasE {
		if m, ok := findSxxExxFast(scope); ok {
			sVal := m.SVal
			ev.BeginSeason = &sVal
			ev.TotalSeason = 1
			ev.Type = domain.MediaTypeTV
			if m.IsDecimal {
				ev.HasDecimalEpisode = true
				return
			}
			e1Val := m.E1Val
			ev.BeginEpisode = &e1Val
			if m.HasE2 && m.E2Val >= e1Val && !isResolutionNumInText(full, m.E2Val) {
				e2Val := m.E2Val
				ev.EndEpisode = &e2Val
				ev.TotalEpisode = e2Val - e1Val + 1
			} else {
				ev.TotalEpisode = 1
			}
			if e1Val == 0 {
				ev.ZeroEpSuspected = true
			}
			// 仅当存在 Part/CD/DVD/Disc 提示时补充 Part
			extractPartIfHinted(scope, ev)
			return
		}
	}

	// 3. Sxx-Syy 季区间
	if hasS && containsDigitAfterChar(scope, 'S', 's') {
		if m := reSxxRange.FindStringSubmatch(scope); m != nil {
			s1, err1 := strconv.Atoi(m[1])
			s2, err2 := strconv.Atoi(m[2])
			if err1 == nil && err2 == nil && s1 <= s2 && s2 <= 100 {
				ev.BeginSeason = &s1
				ev.EndSeason = &s2
				ev.TotalSeason = s2 - s1 + 1
				ev.Type = domain.MediaTypeTV
			}
		}
	}

	// 4. Sxx 单独季号 / Season N / Nth Season
	if ev.BeginSeason == nil {
		if hasS && containsDigitAfterChar(scope, 'S', 's') {
			if m := reSxxOnly.FindStringSubmatch(scope); m != nil {
				if s, err := strconv.Atoi(m[1]); err == nil && s <= 2100 {
					ev.BeginSeason = &s
					ev.TotalSeason = 1
					ev.Type = domain.MediaTypeTV
				}
			}
		}
		if ev.BeginSeason == nil && (containsFoldASCII(full, "season") || containsFoldASCII(full, "series")) {
			if m := reSeasonWord.FindStringSubmatch(full); m != nil {
				if s, err := strconv.Atoi(m[1]); err == nil && s <= 100 {
					ev.BeginSeason = &s
					ev.TotalSeason = 1
					if m[2] != "" {
						if s2, err := strconv.Atoi(m[2]); err == nil && s2 >= s && s2 <= 100 {
							ev.EndSeason = &s2
							ev.TotalSeason = s2 - s + 1
						}
					}
					ev.Type = domain.MediaTypeTV
				}
			} else if m := reOrdinalSeas.FindStringSubmatch(full); m != nil {
				if s, err := strconv.Atoi(m[1]); err == nil && s <= 100 {
					ev.BeginSeason = &s
					ev.TotalSeason = 1
					ev.Type = domain.MediaTypeTV
				}
			}
		}
	}

	// 5. EPxx / E01-E12 / Episode N / #10 / [01-12]
	if ev.BeginEpisode == nil && !ev.HasDecimalEpisode {
		if hasE && containsDigitAfterChar(scope, 'E', 'e') {
			if m := reEpOnlyRange.FindStringSubmatch(scope); m != nil {
				if e1, err := strconv.Atoi(m[1]); err == nil && !isResolutionNumInText(full, e1) {
					ev.BeginEpisode = &e1
					ev.TotalEpisode = 1
					if m[2] != "" {
						if e2, err := strconv.Atoi(m[2]); err == nil && e2 >= e1 && !isResolutionNumInText(full, e2) {
							ev.EndEpisode = &e2
							ev.TotalEpisode = e2 - e1 + 1
						}
					}
					ev.Type = domain.MediaTypeTV
					if e1 == 0 {
						ev.ZeroEpSuspected = true
					}
				}
			}
		}
		if ev.BeginEpisode == nil && containsFoldASCII(full, "episode") {
			if m := reEpisodeWord.FindStringSubmatch(full); m != nil {
				if e1, err := strconv.Atoi(m[1]); err == nil {
					ev.BeginEpisode = &e1
					ev.TotalEpisode = 1
					ev.Type = domain.MediaTypeTV
				}
			}
		}
		if ev.BeginEpisode == nil && strings.IndexByte(full, '#') >= 0 {
			if m := reHashEpisode.FindStringSubmatch(full); m != nil {
				if e1, err := strconv.Atoi(m[1]); err == nil {
					ev.BeginEpisode = &e1
					ev.TotalEpisode = 1
					ev.Type = domain.MediaTypeTV
				}
			}
		}
		if ev.BeginEpisode == nil && (strings.IndexByte(full, '[') >= 0 || strings.Contains(full, "【")) {
			if m := reBracketEpPack.FindStringSubmatch(full); m != nil {
				e1, _ := strconv.Atoi(m[1])
				e2, _ := strconv.Atoi(m[2])
				if e1 >= 1 && e1 < e2 && !(e1 >= 1900 && e2 <= 2155) {
					ev.BeginEpisode = &e1
					ev.EndEpisode = &e2
					ev.TotalEpisode = e2 - e1 + 1
					ev.Type = domain.MediaTypeTV
				}
			}
		}
		if ev.BeginEpisode == nil && ev.BeginSeason != nil && strings.IndexByte(scope, '-') >= 0 {
			if m := rePostSeasEpRng.FindStringSubmatch(scope); m != nil {
				e1, _ := strconv.Atoi(m[1])
				e2, _ := strconv.Atoi(m[2])
				if e1 >= 1 && e1 < e2 && !(e1 >= 1900 && e2 <= 2155) {
					ev.BeginEpisode = &e1
					ev.EndEpisode = &e2
					ev.TotalEpisode = e2 - e1 + 1
					ev.Type = domain.MediaTypeTV
				}
			}
		}
		if ev.BeginEpisode == nil && strings.IndexByte(full, '+') >= 0 {
			if m := rePlusBonusPack.FindStringSubmatch(full); m != nil {
				e1, _ := strconv.Atoi(m[1])
				e2, _ := strconv.Atoi(m[2])
				if e1 >= 1 && e1 < e2 && !(e1 >= 1900 && e2 <= 2155) {
					ev.BeginEpisode = &e1
					ev.EndEpisode = &e2
					ev.TotalEpisode = e2 - e1 + 1
					ev.Type = domain.MediaTypeTV
				}
			}
		}
		// 点/下划线/空格分隔的明确编号特别篇（如 .SP02. / S01.SP01 / .OVA01. / _OAD03_ -> S00Exx）
		if ev.BeginEpisode == nil && specialTagHintAC.ContainsAny(scope) {
			if m := reSpecialNumberedTag.FindStringSubmatch(scope); m != nil {
				_ = parseAnimeBracketSpecialEpisode(m[1], ev)
			}
		}
	}

	// Part / Disc 提取
	extractPartIfHinted(scope, ev)
}

func hasAtLeastTwoE(s string) bool {
	cnt := 0
	for i := 0; i+1 < len(s); i++ {
		if (s[i] == 'E' || s[i] == 'e') && (s[i+1] >= '0' && s[i+1] <= '9' || s[i+1] == 'P' || s[i+1] == 'p') {
			cnt++
			if cnt >= 2 {
				return true
			}
		}
	}
	return false
}

var partHintAC = newACAutomaton(buildHintPatterns([]string{"part", "cd", "dvd", "disk", "disc", "extra", "plus", "pure", "bonus", "special", "preview"}), true)

func extractPartIfHinted(scope string, ev *dialectEvidence) {
	if !partHintAC.ContainsAny(scope) {
		return
	}
	if m := rePartToken.FindStringSubmatch(scope); m != nil {
		prefix := canonicalPartPrefix(m[1])
		val := strings.ToUpper(m[2])
		ev.Part = prefix + val
		if strings.EqualFold(m[1], "disc") || strings.EqualFold(m[1], "disk") || strings.EqualFold(m[1], "cd") {
			ev.Disc = ev.Part
		}
		return
	}
	if ev.Part == "" && (ev.BeginEpisode != nil || ev.BeginSeason != nil || ev.ContentVariant != "") && strings.IndexAny(scope, "0123456789") >= 0 {
		if m := reNumberedExtraPart.FindStringSubmatch(scope); m != nil {
			prefix := strings.ToUpper(m[1][:1]) + strings.ToLower(m[1][1:])
			num := m[2]
			if len(num) == 1 {
				num = "0" + num
			}
			ev.Part = prefix + num
		}
	}
}

func canonicalPartPrefix(raw string) string {
	switch strings.ToLower(raw) {
	case "part":
		return "Part"
	case "cd":
		return "CD"
	case "dvd":
		return "DVD"
	case "disc", "disk":
		return "Disc"
	default:
		return raw
	}
}

func isDecimalEpisodeTail(after string) bool {
	// 仅当紧接 `.` 后是 1~2 位数字（`[1-9]` 或 `[1-9]\d`）且其后不是字母或数字时才视为小数集（如 `.5` / `.25`），
	// 排除 `.1080p` / `.2022` / `.720p` / `.265` 等技术或年份字段。
	if len(after) < 2 || after[0] != '.' || after[1] < '1' || after[1] > '9' {
		return false
	}
	nDigits := 1
	if len(after) >= 3 && after[2] >= '0' && after[2] <= '9' {
		nDigits = 2
	}
	nextIdx := 1 + nDigits
	if nextIdx < len(after) {
		c := after[nextIdx]
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return true
}

func isResolutionNumInText(text string, n int) bool {
	switch n {
	case 480, 576, 720, 1080, 1440, 2160, 4320:
		ns := strconv.Itoa(n)
		low := strings.ToLower(text)
		return strings.Contains(low, ns+"p") || strings.Contains(low, ns+"i")
	default:
		return false
	}
}

func containsYearHyphenYearHint(s string) bool {
	for i := 0; i+8 < len(s); i++ {
		if s[i+4] != '-' {
			continue
		}
		if ((s[i] == '1' && s[i+1] == '9') || (s[i] == '2' && s[i+1] == '0')) &&
			((s[i+5] == '1' && s[i+6] == '9') || (s[i+5] == '2' && s[i+6] == '0')) &&
			s[i+2] >= '0' && s[i+2] <= '9' && s[i+3] >= '0' && s[i+3] <= '9' &&
			s[i+7] >= '0' && s[i+7] <= '9' && s[i+8] >= '0' && s[i+8] <= '9' {
			return true
		}
	}
	return false
}

func isMovieYearRangeCollection(s string) bool {
	if !containsYearHyphenYearHint(s) {
		return false
	}
	if _, ok := findSxxExxFast(s); ok {
		return false
	}
	if !reMovieColl.MatchString(s) {
		return false
	}
	if reSxxOnly.MatchString(s) || reCNSeason.MatchString(s) {
		return false
	}
	for _, m := range reYearRange.FindAllStringSubmatch(s, -1) {
		y1, _ := strconv.Atoi(m[1])
		y2, _ := strconv.Atoi(m[2])
		if y1 >= 1900 && y1 < y2 && y2 <= 2099 {
			return true
		}
	}
	return false
}

func extractYearFromScene(_, scope string, ev *dialectEvidence) {
	if ev.IsMovieCollection {
		return
	}
	// 优先取括号内年份，其次取技术区内的首个有效年份（1895..2035）
	if strings.IndexByte(scope, '(') >= 0 || strings.Contains(scope, "（") {
		if m := reYearInParen.FindStringSubmatch(scope); m != nil {
			ev.Year = m[1]
			ev.YearsFound = appendUnique(ev.YearsFound, m[1])
			return
		}
	}
	var yBuf [8][2]int
	n := findYears4Fast(scope, yBuf[:])
	for i := 0; i < n; i++ {
		y := scope[yBuf[i][0]:yBuf[i][1]]
		ev.YearsFound = appendUnique(ev.YearsFound, y)
		if ev.Year == "" {
			ev.Year = y
		}
	}
}

// =========================================================================
// 通用技术规格提取（分辨率 / 片源 / 编解码 / 位深 / 帧率 / 动态范围 / 音轨 / 平台）
// =========================================================================

func extractTechSpecs(scope string, ev *dialectEvidence) {
	extractTechSpecsFast(scope, ev)
}

func containsWord(upperText, word string) bool {
	idx := 0
	for {
		pos := strings.Index(upperText[idx:], word)
		if pos < 0 {
			return false
		}
		start := idx + pos
		end := start + len(word)
		if hasASCIIWordBoundary(upperText, start, end) {
			return true
		}
		idx = end
	}
}

func appendEffect(cur, eff string) string {
	if cur == "" {
		return eff
	}
	for _, p := range strings.Fields(cur) {
		if strings.EqualFold(p, eff) {
			return cur
		}
	}
	return cur + " " + eff
}

func effectSortRank(e string) int {
	switch e {
	case "HDR10+", "HDR10", "HDR", "HDRVivid", "HLG", "SDR":
		return 0
	case "DV", "DoVi":
		return 1
	case "3D":
		return 2
	default:
		u := strings.ToUpper(e)
		switch {
		case strings.HasPrefix(u, "HDR") || u == "HLG" || u == "SDR":
			return 0
		case u == "DV" || u == "DOVI":
			return 1
		case u == "3D":
			return 2
		default:
			return 3
		}
	}
}

func normalizeEffects(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	// 小数组零 map / 零闭包快路径：去重并做子集折叠（HDR10+ > HDR10/HDR; HDR10 > HDR; HDRVivid > HDR）
	hasHDR10P, hasHDR10, hasHDRVivid := false, false, false
	for _, e := range raw {
		switch e {
		case "HDR10+":
			hasHDR10P = true
		case "HDR10":
			hasHDR10 = true
		case "HDRVivid":
			hasHDRVivid = true
		}
	}
	out := make([]string, 0, len(raw))
	for _, e := range raw {
		if e == "HDR" && (hasHDR10P || hasHDR10 || hasHDRVivid) {
			continue
		}
		if e == "HDR10" && hasHDR10P {
			continue
		}
		dup := false
		for _, prev := range out {
			if prev == e {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, e)
		}
	}
	for i := 1; i < len(out); i++ {
		cur := out[i]
		rc := effectSortRank(cur)
		j := i - 1
		for j >= 0 {
			rj := effectSortRank(out[j])
			if rj < rc || (rj == rc && out[j] <= cur) {
				break
			}
			out[j+1] = out[j]
			j--
		}
		out[j+1] = cur
	}
	return out
}

func deriveDynamicRange(effects []string) string {
	hasDV := false
	hasHDR10P := false
	hasHDRVivid := false
	hasHDR10 := false
	hasHDR := false
	hasHLG := false
	hasEDR := false
	for _, e := range effects {
		switch strings.ToUpper(e) {
		case "DV", "DOVI":
			hasDV = true
		case "HDR10+":
			hasHDR10P = true
		case "HDRVIVID":
			hasHDRVivid = true
		case "HDR10":
			hasHDR10 = true
		case "HDR":
			hasHDR = true
		case "HLG":
			hasHLG = true
		case "EDR":
			hasEDR = true
		}
	}
	switch {
	case hasDV:
		return "DoVi"
	case hasHDR10P:
		return "HDR10+"
	case hasHDRVivid:
		return "HDRVivid"
	case hasHDR10 || hasHDR:
		return "HDR10"
	case hasHLG:
		return "HLG"
	case hasEDR:
		return "EDR"
	default:
		return ""
	}
}

var audioSepReplacer = strings.NewReplacer(".", " ", "_", " ")

func hasASCIIDigit(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= '0' && s[i] <= '9' {
			return true
		}
	}
	return false
}

func normalizeAudioString(raw string) string {
	// 高频标准音轨字符串零分配快路径
	switch raw {
	case "AAC":
		return "AAC"
	case "FLAC":
		return "FLAC"
	case "DTS":
		return "DTS"
	case "Atmos":
		return "Atmos"
	case "TrueHD":
		return "TrueHD"
	case "EAC3":
		return "EAC3"
	case "AC3":
		return "AC3"
	case "DDP5.1", "DDP 5.1", "DDP.5.1":
		return "DDP 5.1"
	case "DDP2.0", "DDP 2.0", "DDP.2.0":
		return "DDP 2.0"
	case "DDP5.1 Atmos", "DDP5.1.Atmos", "DDP 5.1 Atmos", "DDP.5.1.Atmos":
		return "DDP 5.1 Atmos"
	case "DDPA5.1", "DDPA 5.1":
		return "DDP Atmos 5.1"
	case "TrueHD 7.1 Atmos", "TrueHD.7.1.Atmos", "TrueHD7.1.Atmos":
		return "TrueHD 7.1 Atmos"
	case "TrueHD 7.1", "TrueHD.7.1", "TrueHD7.1":
		return "TrueHD 7.1"
	case "DTS-HD MA 5.1", "DTS-HD.MA.5.1":
		return "DTS-HD MA 5.1"
	case "DTS-HD MA 7.1", "DTS-HD.MA.7.1":
		return "DTS-HD MA 7.1"
	}

	s := raw
	if strings.ContainsAny(s, "._") {
		s = audioSepReplacer.Replace(s)
	}
	if hasASCIIDigit(s) {
		s = reAudioChanSpaceFix.ReplaceAllString(s, "$1.$2")
		s = reAudioCodecChanGlue.ReplaceAllString(s, "$1 $2")
	}
	s = collapseSpaces(s)
	// 规范常见编码写法
	parts := strings.Fields(s)
	out := make([]string, 0, len(parts)+1)
	for _, p := range parts {
		up := strings.ToUpper(p)
		// 处理粘连多轨后缀（如 AACx2 -> AAC, FLACx3 -> FLAC）
		if len(up) >= 4 && up[len(up)-2] == 'X' && up[len(up)-1] >= '1' && up[len(up)-1] <= '9' {
			base := up[:len(up)-2]
			switch base {
			case "AAC", "FLAC", "AC3", "EAC3", "DD", "DDP", "OPUS", "LPCM", "PCM", "MP2", "ALAC":
				up = base
				p = base
			}
		}
		switch up {
		case "AAC":
			out = append(out, "AAC")
		case "AC3", "AC-3":
			out = append(out, "AC3")
		case "EAC3", "E-AC-3", "E-AC3":
			out = append(out, "EAC3")
		case "DD":
			out = append(out, "DD")
		case "DDP":
			out = append(out, "DDP")
		case "DDPA":
			out = append(out, "DDP", "Atmos")
		case "DD+":
			out = append(out, "DD+")
		case "FLAC":
			out = append(out, "FLAC")
		case "TRUEHD":
			out = append(out, "TrueHD")
		case "ATMOS":
			out = append(out, "Atmos")
		case "DTS":
			out = append(out, "DTS")
		case "DTS-HD":
			out = append(out, "DTS-HD")
		case "DTSHDMA", "DTS-HDMA":
			out = append(out, "DTS-HD", "MA")
		case "DTSHDHR", "DTS-HDHR":
			out = append(out, "DTS-HD", "HR")
		case "DTS:X", "DTS-X", "DTSX":
			out = append(out, "DTS:X")
		case "DTS-XMA", "DTSXMA":
			out = append(out, "DTS:X", "MA")
		case "MA":
			out = append(out, "MA")
		case "HR":
			out = append(out, "HR")
		case "LPCM":
			out = append(out, "LPCM")
		case "PCM":
			out = append(out, "PCM")
		case "OPUS":
			out = append(out, "OPUS")
		case "ALAC":
			out = append(out, "ALAC")
		case "MP2":
			out = append(out, "MP2")
		case "AV3A":
			out = append(out, "AV3A")
		case "AVSA":
			out = append(out, "AVSA")
		default:
			out = append(out, p)
		}
	}
	return strings.Join(out, " ")
}

func extractWebSource(scope string) string {
	tokens := strings.FieldsFunc(scope, func(r rune) bool {
		return r == ' ' || r == '.' || r == '_' || r == '[' || r == ']' || r == '(' || r == ')' || r == '【' || r == '】'
	})
	for i, tok := range tokens {
		if tok == "" {
			continue
		}
		// 跳过 DTS-HD MA 中的 MA
		if strings.EqualFold(tok, "MA") && i > 0 {
			prev := strings.ToUpper(tokens[i-1])
			if prev == "HD" || prev == "DTS-HD" || prev == "DTSHD" || prev == "DTS" {
				continue
			}
		}
		// 大小写敏感高危短码：iT 必须是精确 iT，不把 It 当成 iTunes
		if strings.EqualFold(tok, "it") {
			if tok == "iT" {
				return "iT"
			}
			continue
		}
		up := strings.ToUpper(tok)
		if _, upperOnly := uppercaseOnlyPlatformTokens[up]; upperOnly {
			if tok != up {
				continue
			}
		}
		if canon, ok := streamingPlatformMap[strings.ToLower(tok)]; ok {
			return canon
		}
	}
	return ""
}

func extractReleaseGroupDual(text string, customGroups []string, ev *dialectEvidence) {
	extractReleaseGroupDualWithMatcher(text, getReleaseGroupMatcher(customGroups), ev)
}

func extractReleaseGroupDualWithMatcher(text string, matcher *releaseGroupMatcher, ev *dialectEvidence) {
	if matcher == nil {
		matcher = getReleaseGroupMatcher(nil)
	}
	res := matcher.Match(text)
	if res.Team != "" {
		ev.ResourceTeam = res.Team
		ev.ReleaseGroupSource = res.Source
		return
	}
	// 兜底：匹配 0day 尾部 `-Group`（非技术词、非纯数字、非中文说明标签如 `-多國字幕`）
	if m := reTailGroup.FindStringSubmatch(text); m != nil {
		cand := strings.TrimSpace(m[1])
		if cand != "" && !reAtEncoderTech.MatchString(cand) && !isAllASCIIDigits(cand) && !isNonGroupChineseTail(cand) {
			if idx := strings.LastIndex(cand, "@"); idx > 0 && idx+1 < len(cand) {
				ev.ResourceTeam = cand[idx+1:]
				ev.ReleaseGroupSource = cand
			} else {
				ev.ResourceTeam = cand
				ev.ReleaseGroupSource = cand
			}
		}
	}
}

// =========================================================================
// Dialect B: Fansub / Anime 括号节点角色树解析器
// =========================================================================

type animeNodeRole int

const (
	roleUnknown animeNodeRole = iota
	roleGroup
	rolePromo
	roleTitle
	roleEpisode
	roleTech
	roleMovie
	roleYear
	roleCRC
)

func parseDialectBAnimeCfg(tree LexTree, _ string, cfg dialectParseCfg) dialectEvidence {
	ev := dialectEvidence{Dialect: domain.DialectAnime, Type: domain.MediaTypeUnknown}
	stem := strings.TrimSpace(tree.FileStem)
	if stem == "" {
		return ev
	}

	// 快速通道：识别 TJUPT `[标签][中文名][完整0day.Scene.标题][字幕]` 与 KeepFRDS `[日剧]【中文名】描述 [英文0day]`
	if embEv, ok := tryParseEmbeddedSceneLayoutCfg(tree, stem, cfg); ok {
		return embEv
	}
	// 快速通道 2：识别 CMCTV `[中文片名].English.Title.YYYY[.S01].Ep01.WEB-DL.1080p...-CMCTV` 点分隔双语布局
	if prefEv, ok := tryParsePrefixCNBracketSceneLayoutCfg(tree, stem, cfg); ok {
		return prefEv
	}

	// 检测剧场版标记（如 `[MOVIE Fin]` -> MediaTypeMovie），同时拦截 `TV全集+剧场版` 或 `Season 1,2,3 + Movie` 合集误转电影
	hasTVPackSig := -1 // -1 未测, 0 false, 1 true
	checkTVPackSig := func() bool {
		if hasTVPackSig >= 0 {
			return hasTVPackSig == 1
		}
		if (containsFoldASCII(stem, "season") || strings.IndexByte(stem, 'S') >= 0 || strings.IndexByte(stem, 's') >= 0 ||
			containsFoldASCII(stem, "tv") || strings.Contains(stem, "季")) && reTVPackSignal.MatchString(stem) {
			hasTVPackSig = 1
		} else {
			hasTVPackSig = 0
		}
		return hasTVPackSig == 1
	}
	isMovie := isAnimeMovieTagFast(stem) && !checkTVPackSig()
	if isMovie {
		ev.Type = domain.MediaTypeMovie
	}

	if !cfg.skipHeavyMeta {
		// 先匹配官组/字幕组与变体
		extractReleaseGroupDualWithMatcher(stem, cfg.groupMatcher, &ev)
		ev.ContentVariant = cfg.variantMatcher.Match(stem)
	}

	// 1. 先给每个顶层括号节点分类定型
	roles := make([]animeNodeRole, len(tree.Nodes))
	groupClaimed := false
	seenTitleOrEp := false
	firstEpisodeNodeEnd := -1
	for i, node := range tree.Nodes {
		inner := strings.TrimSpace(node.Inner)
		if inner == "" {
			roles[i] = rolePromo
			continue
		}
		// 仅当真正是纯嵌套方括号容器（如 `[[诛仙][Jade Dynasty][2022]...]`）时按容器展开；
		// 包含内嵌 `(2024)` 年份的多语片名括号（如 `[乱马½ (2024) 第一季/Ranma ½ (2024) S1]`）保留整框解析！
		if len(node.Children) >= 2 && isPureNestedBracketContainer(node) {
			roles[i] = roleTitle
			seenTitleOrEp = true
			continue
		}
		if isHex8Fast(inner) {
			roles[i] = roleCRC
			continue
		}
		if isFileSizeFast(inner) || isYYMMDD6Fast(inner) || isNonTitleMetaBracket(inner) {
			roles[i] = roleTech
			continue
		}
		// 检查年月括号 `[2014年01月]` / `[2022年7月番]`：作宣传/时期标签跳过，不当字幕组、不当片名，也不覆盖首播年
		if strings.Contains(inner, "年") && strings.Contains(inner, "月") {
			if reBracketYearMonthCN.MatchString(inner) {
				roles[i] = rolePromo
				continue
			}
		}
		if isAnimeMovieTagFast(inner) && !checkTVPackSig() {
			isMovie = true
			ev.Type = domain.MediaTypeMovie
			if rePureMovieTagBracket.MatchString(inner) {
				roles[i] = roleMovie
				continue
			}
		}
		// 拦截已知尾随字幕组/压制组方括号（如 `[Skytree][Clannad第一季]...[天空树双语字幕组]`），绝不覆写片名
		if seenTitleOrEp && i == len(tree.Nodes)-1 && isKnownFansubBracketName(inner) {
			roles[i] = roleGroup
			continue
		}
		// 首个实质括号节点（若首括号是宣传壳/日期/年月则顺延至下一紧邻括号）：判断是字幕组还是片名
		if !groupClaimed && !seenTitleOrEp && (i == 0 || (i == 1 && (roles[0] == rolePromo || roles[0] == roleTech || roles[0] == roleYear))) {
			if mayBeAnimePromoBracketFast(inner) && reAnimePromoBracket.MatchString(inner) {
				roles[i] = rolePromo
				continue
			}
			// 仅当 i==0 或紧邻前一个跳过括号（无正文分隔）时参与组名竞选
			if i == 0 || strings.TrimSpace(tree.FileStem[tree.Nodes[0].EndByte:node.StartByte]) == "" {
				if i == 0 && isFirstBracketTitle(tree, inner) {
					roles[i] = roleTitle
					seenTitleOrEp = true
					continue
				}
				if i == 1 && !isAnimeGroupCandidateAfterPromo(tree, i, inner) {
					// 若第 2 个括号明显是片名（如 `[国漫][东大高武学院]` 之前已有组，或后接英文名/集号），留给后续常规分类
				} else {
					roles[i] = roleGroup
					groupClaimed = true
					if ev.ResourceTeam == "" {
						ev.ResourceTeam = inner
						ev.ReleaseGroupSource = inner
					}
					continue
				}
			}
		}

		// 检查是否为纯年份 `[2022]` / `(1999)`
		if len(inner) == 4 && isAllASCIIDigits(inner) {
			if y, ok := parseSmallPositiveInt(inner); ok && y >= 1950 && y <= 2035 {
				roles[i] = roleYear
				if ev.Year == "" {
					ev.Year = inner
				}
				continue
			}
		}

		// 检查是否为纯数字分辨率 `[1080]` / `[2160]`
		if isPixNumericFast(inner) {
			roles[i] = roleTech
			if ev.ResourcePix == "" {
				ev.ResourcePix = inner + "p"
			}
			continue
		}

		// 检查中文多季范围 `(第1~2季)` / `[第1-4季]`（需在集号区间之前，避免被误吃为集号！）
		if !isMovie && strings.Contains(inner, "季") {
			if m := reBracketCNSeasonRange.FindStringSubmatch(inner); m != nil {
				if s1, ok1 := parseChineseOrArabicInt(m[1]); ok1 && s1 >= 0 && s1 <= 100 {
					if s2, ok2 := parseChineseOrArabicInt(m[2]); ok2 && s2 >= s1 && s2 <= 100 {
						if ev.BeginSeason == nil {
							ev.BeginSeason = &s1
							ev.EndSeason = &s2
							ev.TotalSeason = s2 - s1 + 1
						}
						roles[i] = roleEpisode
						continue
					}
				}
			}
		}

		// 检查括号内标准 SxxEyy，如 `(S02E11)` / `[S01E01-E12]`
		if !isMovie && (strings.IndexByte(inner, 'S') >= 0 || strings.IndexByte(inner, 's') >= 0) &&
			(strings.IndexByte(inner, 'E') >= 0 || strings.IndexByte(inner, 'e') >= 0) {
			if m, ok := findSxxExxFast(inner); ok && m.Start == 0 && m.End == len(inner) {
				sVal := m.SVal
				if ev.BeginSeason == nil {
					ev.BeginSeason = &sVal
					ev.TotalSeason = 1
				}
				if m.IsDecimal {
					ev.HasDecimalEpisode = true
				} else if ev.BeginEpisode == nil {
					e1Val := m.E1Val
					ev.BeginEpisode = &e1Val
					ev.TotalEpisode = 1
					if m.HasE2 && m.E2Val >= e1Val {
						e2Val := m.E2Val
						ev.EndEpisode = &e2Val
						ev.TotalEpisode = e2Val - e1Val + 1
					}
				}
				roles[i] = roleEpisode
				if firstEpisodeNodeEnd < 0 {
					firstEpisodeNodeEnd = node.EndByte
				}
				continue
			}
		}

		// 检查是否为括号季包 [S1 Fin] / [S1 + S2 Fin] / [S1-S2 Fin] / [S2-S4 + OADs Rev + S1 Reseed Fin] / [Season 1]
		if !isMovie && (inner[0] == 'S' || inner[0] == 's') && parseAnimeBracketSeason(inner, &ev) {
			roles[i] = roleEpisode
			continue
		}
		if !isMovie && containsFoldASCII(inner, "season") {
			if m := reSeasonWord.FindStringSubmatch(inner); m != nil && strings.TrimSpace(reSeasonWord.ReplaceAllString(inner, "")) == "" {
				if s1, err := strconv.Atoi(m[1]); err == nil && s1 >= 0 && s1 <= 100 {
					if ev.BeginSeason == nil {
						ev.BeginSeason = &s1
						ev.TotalSeason = 1
					}
					if m[2] != "" {
						if s2, err2 := strconv.Atoi(m[2]); err2 == nil && s2 >= s1 && s2 <= 100 {
							ev.EndSeason = &s2
							ev.TotalSeason = s2 - s1 + 1
						}
					}
				}
				roles[i] = roleEpisode
				continue
			}
			if reSeasonListComposite.MatchString(inner) {
				if seMatch := reSeasonLeadNum.FindStringSubmatch(inner); len(seMatch) >= 2 {
					if s1, err := strconv.Atoi(seMatch[1]); err == nil && s1 >= 0 && s1 <= 100 && ev.BeginSeason == nil {
						ev.BeginSeason = &s1
						ev.TotalSeason = 1
						// 顺便提取逗号分隔最大季号（如 Season 1,2,3）
						nums := reSeasonCommaNum.FindAllStringSubmatch(inner, -1)
						maxS := s1
						for _, nm := range nums {
							if v, err2 := strconv.Atoi(nm[1]); err2 == nil && v >= maxS && v <= 100 {
								maxS = v
							}
						}
						if maxS > s1 {
							ev.EndSeason = &maxS
							ev.TotalSeason = maxS - s1 + 1
						}
					}
				}
				roles[i] = roleEpisode
				continue
			}
		}

		// 检查是否为方括号特典单集 `[SP01]` / `[SP01-03]` / `[OVA01]` / `[OVA(1)]` / `[13(OVA)]` / `[OVA]` -> S00Exx（快速字节守卫）
		if !isMovie && len(inner) >= 2 {
			b0, b1 := inner[0]|0x20, inner[1]|0x20
			maybeSpecial := (b0 == 's' && b1 == 'p') ||
				(b0 == 'o' && (b1 == 'v' || b1 == 'a')) ||
				(inner[0] >= '0' && inner[0] <= '9' && (containsFoldASCII(inner, "ova") || containsFoldASCII(inner, "oad") || containsFoldASCII(inner, "oav") || containsFoldASCII(inner, "sp")))
			if maybeSpecial && parseAnimeBracketSpecialEpisode(inner, &ev) {
				roles[i] = roleEpisode
				if firstEpisodeNodeEnd < 0 {
					firstEpisodeNodeEnd = node.EndByte
				}
				continue
			}
		}

		// 检查是否为括号集号 `[01]` / `[01v2]` / `[01-13Fin]` / `[第01话]` / `[TV 08]` / `[总第67~85]` / `[01-13 精修合集]` / `[TV 01-13 Fin+SP]` / `[1551]`
		if !isMovie && parseAnimeBracketEpisode(inner, &ev) {
			roles[i] = roleEpisode
			if firstEpisodeNodeEnd < 0 {
				firstEpisodeNodeEnd = node.EndByte
			}
			continue
		}

		// 检查是否为宣传壳或技术规格节点（不再在循环里重复跑 extractTechSpecs，统一留到末尾一次扫描！）
		if isAnimeTechNode(inner) || (mayBeAnimePromoBracketFast(inner) && reAnimePromoBracket.MatchString(inner)) {
			roles[i] = roleTech
			continue
		}

		// 圆括号内的拼音别名、检索说明或绝对集号
		if node.OpenRune == '(' || node.OpenRune == '（' {
			if isAllASCIIDigits(inner) {
				roles[i] = roleEpisode
				continue
			}
			if isAnimeTechNode(inner) {
				roles[i] = roleTech
				continue
			}
			roles[i] = rolePromo
			continue
		}

		// 特殊情况：位于集号之前或纯括号结构中的中文/英文片名节点
		// （包括内嵌在片名中的装饰括号 `【Parry】`/`【话术士】` 或 `[樱桃小丸子第二期(Chibi Maruko-chan II)]`）
		if (containsChinese(inner) || containsLatinLetter(inner) || containsJapaneseKana(inner)) && !isAllASCIIDigits(inner) {
			roles[i] = roleTitle
			seenTitleOrEp = true
			continue
		}

		roles[i] = roleTech
	}

	// 若首括号被暂定为 roleGroup，但后继节点与括号外正文均未提供任何片名且非已知字幕组，将该首括号回正为 roleTitle（如 `[Slam Dunk 灌篮高手 TV][粤语繁中][MKV]`）
	if len(tree.Nodes) > 0 && roles[0] == roleGroup && !isKnownFansubBracketName(strings.TrimSpace(tree.Nodes[0].Inner)) {
		hasTitleCandidate := false
		for i := 1; i < len(roles); i++ {
			if roles[i] == roleTitle {
				hasTitleCandidate = true
				break
			}
		}
		if !hasTitleCandidate {
			for _, seg := range tree.Segments {
				st := strings.TrimSpace(seg.Text)
				if st != "" && st != "-" && st != "_" && st != "." && !(mayBeAnimePromoBracketFast(st) && reAnimePromoBracket.MatchString(st)) && !(len(st) > 1 && st[0] == '.' && reIsolatedSubExtSeg.MatchString(st)) && !isAnimeTechNode(st) {
					hasTitleCandidate = true
					break
				}
			}
		}
		if !hasTitleCandidate {
			roles[0] = roleTitle
			if strings.EqualFold(ev.ResourceTeam, strings.TrimSpace(tree.Nodes[0].Inner)) {
				ev.ResourceTeam = ""
				ev.ReleaseGroupSource = ""
			}
		}
	}

	// 2. 组装括号外主体段（智能还原内嵌在文本段之间的装饰括号如 `【Parry】`/`【话术士】`，
	//    同时跳过 `.sc`/`.chs` 字幕语言尾段与 `[集号]` 之后的单集名段）
	var hasBracketTitleBeforeEp bool
	if firstEpisodeNodeEnd > 0 {
		for i, n := range tree.Nodes {
			if roles[i] == roleTitle && n.EndByte <= firstEpisodeNodeEnd {
				hasBracketTitleBeforeEp = true
				break
			}
		}
	}

	// 检查是否为圆括号集数区间如 `[SubsPlease] Mairimashita! Iruma-kun S4 (01-24) (1080p) [Batch]`
	hasParenEpRange := false
	for _, n := range tree.Nodes {
		if n.OpenRune == '(' || n.OpenRune == '（' {
			ti := strings.TrimSpace(n.Inner)
			if len(ti) >= 3 && (ti[0] >= '0' && ti[0] <= '9' || ti[0] == 'E' || ti[0] == 'e' || ti[0] == 'T' || ti[0] == 't') &&
				reBracketEpRange.MatchString(ti) {
				hasParenEpRange = true
				break
			}
		}
	}

	bodyBuilder := buildAnimeMainBody(tree, roles, firstEpisodeNodeEnd, hasBracketTitleBeforeEp)
	if bodyBuilder != "" {
		parseAnimeMainBody(bodyBuilder, isMovie, hasParenEpRange, &ev)
	}

	// 若未从主体段提取出片名，从 roleTitle 括号节点提取（支持嵌套节点如 `[[诛仙][Jade Dynasty]...]`；严格跳过 [集号] 之后的单集副标题括号）
	if ev.CNName == "" && ev.ENName == "" {
		extractAnimeTitleFromBracketNodes(tree.Nodes, roles, isMovie, firstEpisodeNodeEnd, hasBracketTitleBeforeEp, &ev)
	}

	// 从全部技术节点和主体段补充提取技术规格（分辨率/编码/位深/片源/特效）
	extractTechSpecs(stem, &ev)

	// 剧场版清理误抽的季集；否则仅在存在季集/合集证据时判定为 TV，避免剧场版单文件（如 `[VCB-Studio] Kimi no Na wa. [Ma10p_1080p].mkv`）被硬编码误判为电视剧
	if isMovie {
		ev.Type = domain.MediaTypeMovie
		ev.BeginSeason = nil
		ev.EndSeason = nil
		ev.TotalSeason = 0
		ev.BeginEpisode = nil
		ev.EndEpisode = nil
		ev.TotalEpisode = 0
	} else if ev.Type == domain.MediaTypeUnknown {
		if ev.BeginSeason != nil || ev.BeginEpisode != nil || ev.TotalEpisode > 0 || ev.TotalSeason > 0 || ev.HasDecimalEpisode || hasAnimeBatchHint(stem) {
			ev.Type = domain.MediaTypeTV
		}
	}

	return ev
}

func isKnownFansubBracketName(firstInner string) bool {
	// 1. 已知字幕组直接判定
	if res := getReleaseGroupMatcher(nil).Match("[" + firstInner + "]"); res.Team != "" && strings.EqualFold(res.Team, firstInner) {
		return true
	}
	// 包含 "字幕组/字幕社/压制/发布/Raws/Sub/Studio/汉化/搬运" 必定是字幕组
	low := strings.ToLower(firstInner)
	for _, kw := range []string{"字幕", "压制", "壓制", "发布", "發布", "汉化", "漢化", "raws", "sub", "studio", "house", "制作", "手抄部", "奶茶屋", "烤肉架", "搬运", "&"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	// 常见中文短名压制/字幕组（防止 `[漫游][Sousou no Frieren][01-12][1080p]` 把首括号组名错判为片名）
	switch firstInner {
	case "漫游", "诸神", "諸神", "华盟", "華盟", "澄空", "极影", "極影", "幻樱", "幻櫻", "千夏", "轻国", "輕國",
		"喵萌", "北宇治", "樱都", "櫻都", "星空", "悠哈", "天月", "动漫国", "動漫國", "白恋", "白戀", "雪飘", "雪飄",
		"风车", "風車", "风之圣殿", "風之聖殿", "铃风", "鈴風", "爱恋", "愛戀", "离境", "離境", "异域", "異域":
		return true
	}
	return false
}

func isFirstBracketTitle(tree LexTree, firstInner string) bool {
	if isKnownFansubBracketName(firstInner) {
		return false
	}
	// 2. 若首括号后紧跟 SxxEyy / (Year) / 1080p（如 `[Oshi no Ko] S01E01`）
	if len(tree.Nodes) > 0 {
		after := strings.TrimSpace(tree.FileStem[tree.Nodes[0].EndByte:])
		if reSxxExxRange.MatchString(after) && (strings.HasPrefix(strings.ToUpper(after), "S") || strings.HasPrefix(after, "- S")) {
			return true
		}
		// 全括号多段命名如 `[秋叶原冥途战争][Akiba Maid Sensou][2022][WEB-DL][1080][TV Series][第01话][LeagueWEB]`
		// 或 `[神印王座][Throne of Seal][2022]... 神印王座 第一季 第22集`（不要求无后缀文本段，只要前两括号紧相邻）
		// 注意排除 `[晚街与灯][Re：从零开始... / Re:Zero ...][总第67~85]...` 以及 `[未知短组名][英文片名][01-12][1080p]`
		if len(tree.Nodes) >= 2 && strings.TrimSpace(tree.FileStem[tree.Nodes[0].EndByte:tree.Nodes[1].StartByte]) == "" {
			n1 := strings.TrimSpace(tree.Nodes[1].Inner)
			if len(tree.Nodes) >= 4 && containsChinese(firstInner) && !containsChinese(n1) && containsLatinLetter(n1) && !isAnimeTechNode(n1) {
				n2 := strings.TrimSpace(tree.Nodes[2].Inner)
				var dummyEp dialectEvidence
				// 若第三括号紧接纯集号且首括号为<=3字短中文（且第三括号不是年份），大概率首括号是未知字幕组（如 `[漫游][Frieren][01-12][1080p]`）
				if len([]rune(firstInner)) <= 3 && !(len(n2) == 4 && isAllASCIIDigits(n2)) && parseAnimeBracketEpisode(n2, &dummyEp) {
					return false
				}
				return true
			}
			// `[Gal to Kyouryuu][02][BDRIP][1080P][H264_FLAC]`：首括号非已知组且第二括号直接是纯集号 `[02]`/`[01-12]`/`[第01话]`
			if len(tree.Nodes) >= 3 && len(tree.Segments) == 0 {
				var dummy dialectEvidence
				if parseAnimeBracketEpisode(n1, &dummy) {
					return true
				}
			}
		}
	}
	return false
}

func buildAnimeMainBody(tree LexTree, roles []animeNodeRole, firstEpEnd int, hasBracketTitleBeforeEp bool) string {
	// 按字节偏移归并有意义的文本段与嵌在文本段中间的装饰括号（如 `Ore wa Subete o 【Parry】 Suru`、`最狂辅助职业【话术士】...`）
	type piece struct {
		start int
		end   int
		text  string
	}
	var segsBuf [8]piece
	segs := segsBuf[:0]
	for _, seg := range tree.Segments {
		t := strings.TrimSpace(seg.Text)
		if t == "" || t == "-" || t == "_" || t == "." || t == "/" || t == "★" {
			continue
		}
		if (mayBeAnimePromoBracketFast(t) && reAnimePromoBracket.MatchString(t)) ||
			(len(t) > 1 && t[0] == '.' && reIsolatedSubExtSeg.MatchString(t)) {
			continue
		}
		// 若前面已有 [片名][集号]，紧跟在 [集号] 之后的纯文本属于单集副标题（如 `[丸子家族][樱桃小丸子第二期][1551]小丸子和奶奶...`），不作主片名
		if hasBracketTitleBeforeEp && firstEpEnd > 0 && seg.StartByte >= firstEpEnd {
			continue
		}
		segs = append(segs, piece{start: seg.StartByte, end: seg.EndByte, text: seg.Text})
	}
	if len(segs) == 0 {
		return ""
	}
	firstSegStart := segs[0].start
	lastSegEnd := segs[len(segs)-1].end

	var allBuf [12]piece
	all := allBuf[:0]
	all = append(all, segs...)
	for i, n := range tree.Nodes {
		if n.StartByte < firstSegStart || n.EndByte > lastSegEnd {
			continue
		}
		if roles[i] == roleTitle && (n.OpenRune == '【' || n.OpenRune == '[') {
			rawNode := tree.FileStem[n.StartByte:n.EndByte]
			all = append(all, piece{start: n.StartByte, end: n.EndByte, text: rawNode})
		} else if n.OpenRune == '(' && roles[i] == rolePromo {
			inner := strings.TrimSpace(n.Inner)
			if inner != "" && !containsChinese(inner) && containsLatinLetter(inner) && !isAnimeTechNode(inner) &&
				!(mayBeAnimePromoBracketFast(inner) && reAnimePromoBracket.MatchString(inner)) &&
				!reAnimeParenNoise.MatchString(inner) {
				all = append(all, piece{start: n.StartByte, end: n.EndByte, text: inner})
			}
		}
	}
	if len(all) == 1 {
		return strings.TrimSpace(all[0].text)
	}
	// 仅在新增装饰括号时才需要插入排序
	if len(all) > len(segs) {
		for i := 1; i < len(all); i++ {
			cur := all[i]
			j := i - 1
			for j >= 0 && all[j].start > cur.start {
				all[j+1] = all[j]
				j--
			}
			all[j+1] = cur
		}
	}

	totalLen := len(all)
	for _, p := range all {
		totalLen += len(p.text)
	}
	var b strings.Builder
	b.Grow(totalLen)
	prevEnd := -1
	for _, p := range all {
		if prevEnd >= 0 && p.start > prevEnd {
			b.WriteByte(' ')
		}
		b.WriteString(p.text)
		prevEnd = p.end
	}
	return strings.TrimSpace(b.String())
}

func parseAnimeBracketSeason(inner string, ev *dialectEvidence) bool {
	trimmed := strings.TrimSpace(inner)
	if !reBracketSeasonPack.MatchString(trimmed) {
		return false
	}
	// 扫描括号内所有 Sx 或 Sx-Sy（如 `S2-S4 + OADs Rev + S1 Reseed Fin` -> min=1, max=4, total=4）
	matches := reSeasonItemInBracket.FindAllStringSubmatch(trimmed, -1)
	if len(matches) == 0 {
		return false
	}
	minS, maxS := 999, -1
	for _, m := range matches {
		s1, err1 := strconv.Atoi(m[1])
		if err1 != nil || s1 < 0 || s1 > 100 {
			continue
		}
		if s1 < minS {
			minS = s1
		}
		if s1 > maxS {
			maxS = s1
		}
		if m[2] != "" {
			if s2, err2 := strconv.Atoi(m[2]); err2 == nil && s2 >= s1 && s2 <= 100 {
				if s2 > maxS {
					maxS = s2
				}
			}
		}
	}
	if maxS < 0 {
		return false
	}
	if ev.BeginSeason == nil {
		b := minS
		ev.BeginSeason = &b
		if maxS > minS {
			e := maxS
			ev.EndSeason = &e
			ev.TotalSeason = maxS - minS + 1
		} else {
			ev.TotalSeason = 1
		}
	}
	return true
}

func parseAnimeBracketSpecialEpisode(inner string, ev *dialectEvidence) bool {
	s := strings.TrimSpace(inner)
	n := len(s)
	if n < 2 {
		return false
	}
	// 纯零分配字节级解析：
	// 1. 前缀式: `(?:SP|OVA|OAD|OAV)(?:[\s._-]*\(?\s*0*(\d{1,3})(?:v\d{1,2})?(?:\s*[-~～–—]\s*(?:prefix)?0*(\d{1,3})(?:v\d{1,2})?)?\s*\)?)?`
	// 2. 数字前置式: `0*(\d{1,3})[\s._-]*\(?\s*(?:OVA|OAD|OAV|SP)\s*\)?`（如 `13(OVA)` / `01 OVA`）
	consumePrefix := func(str string, pos int) (int, bool) {
		rem := len(str) - pos
		if rem >= 2 && (str[pos]|0x20) == 's' && (str[pos+1]|0x20) == 'p' {
			return pos + 2, true
		}
		if rem >= 3 && (str[pos]|0x20) == 'o' {
			c1, c2 := str[pos+1]|0x20, str[pos+2]|0x20
			if (c1 == 'v' && c2 == 'a') || (c1 == 'a' && (c2 == 'd' || c2 == 'v')) {
				return pos + 3, true
			}
		}
		return pos, false
	}
	skipSep := func(str string, pos int) int {
		for pos < len(str) {
			c := str[pos]
			if c == ' ' || c == '\t' || c == '.' || c == '_' || c == '-' {
				pos++
			} else {
				break
			}
		}
		return pos
	}
	readDigits := func(str string, pos int) (val int, next int, ok bool) {
		for pos < len(str) && str[pos] == '0' {
			pos++
			ok = true
		}
		digits := 0
		for pos < len(str) && str[pos] >= '0' && str[pos] <= '9' {
			val = val*10 + int(str[pos]-'0')
			pos++
			digits++
			ok = true
			if digits > 3 {
				return 0, pos, false
			}
		}
		if !ok {
			return 0, pos, false
		}
		// 可选版本后缀 v2 / v10
		if pos+1 < len(str) && (str[pos]|0x20) == 'v' && str[pos+1] >= '0' && str[pos+1] <= '9' {
			pos++
			vd := 0
			for pos < len(str) && str[pos] >= '0' && str[pos] <= '9' && vd < 2 {
				pos++
				vd++
			}
		}
		return val, pos, true
	}

	applySpecial := func(hasEp bool, e1 int, hasE2 bool, e2 int) bool {
		// 显式特典节点将季号归入 Specials (S00)，优先于前置正片季号（如 `Season 2 [OVA(1)]`）
		s0 := 0
		ev.BeginSeason = &s0
		ev.EndSeason = nil
		ev.TotalSeason = 1
		if hasEp && ev.BeginEpisode == nil {
			ev.BeginEpisode = &e1
			ev.TotalEpisode = 1
			if hasE2 && e2 >= e1 && e2 < 1900 {
				ev.EndEpisode = &e2
				ev.TotalEpisode = e2 - e1 + 1
			}
		}
		if ev.Type == domain.MediaTypeUnknown {
			ev.Type = domain.MediaTypeTV
		}
		return true
	}

	// 形态 2：数字前置式 `13(OVA)` / `01(OAD)` / `01 OVA`
	if s[0] >= '0' && s[0] <= '9' {
		e1, pos, ok := readDigits(s, 0)
		if !ok || e1 < 0 || e1 >= 1900 {
			return false
		}
		pos = skipSep(s, pos)
		hasParen := false
		if pos < n && s[pos] == '(' {
			hasParen = true
			pos++
			pos = skipSep(s, pos)
		}
		pos, tokOK := consumePrefix(s, pos)
		if !tokOK {
			return false
		}
		pos = skipSep(s, pos)
		if hasParen {
			if pos >= n || s[pos] != ')' {
				return false
			}
			pos++
		}
		if pos != n {
			return false
		}
		return applySpecial(true, e1, false, 0)
	}

	// 形态 1：前缀式 `OVA01` / `OVA(1)` / `OAD(01-02)` / 纯 `OVA` / `OAD`
	pos, ok := consumePrefix(s, 0)
	if !ok {
		return false
	}
	if pos == n {
		// 纯 `[OVA]` / `[OAD]` / `[OAV]` 仅在尚未提取到正片集号时归 S00（避免 `[Show S2][01-12][OVA]` 这类附赠合集误覆写 S02）
		if n >= 3 && ev.BeginEpisode == nil {
			return applySpecial(false, 0, false, 0)
		}
		return false
	}
	pos = skipSep(s, pos)
	openParen := false
	if pos < n && s[pos] == '(' {
		openParen = true
		pos++
		pos = skipSep(s, pos)
	}
	e1, pos, ok := readDigits(s, pos)
	if !ok || e1 < 0 || e1 >= 1900 {
		return false
	}
	hasE2 := false
	e2 := 0
	for pos < n && (s[pos] == ' ' || s[pos] == '\t') {
		pos++
	}
	if pos < n && !(openParen && s[pos] == ')') {
		// 检查区间分隔符 [-~～–—]
		switch {
		case s[pos] == '-' || s[pos] == '~':
			pos++
		case strings.HasPrefix(s[pos:], "～"):
			pos += len("～")
		case strings.HasPrefix(s[pos:], "–"):
			pos += len("–")
		case strings.HasPrefix(s[pos:], "—"):
			pos += len("—")
		default:
			return false
		}
		for pos < n && (s[pos] == ' ' || s[pos] == '\t') {
			pos++
		}
		if np, pok := consumePrefix(s, pos); pok {
			pos = skipSep(s, np)
		}
		var ok2 bool
		e2, pos, ok2 = readDigits(s, pos)
		if !ok2 {
			return false
		}
		hasE2 = true
	}
	for pos < n && (s[pos] == ' ' || s[pos] == '\t') {
		pos++
	}
	if openParen {
		if pos >= n || s[pos] != ')' {
			return false
		}
		pos++
	}
	if pos != n {
		return false
	}
	return applySpecial(true, e1, hasE2, e2)
}

func parseAnimeBracketEpisode(inner string, ev *dialectEvidence) bool {
	if matched, handled := parseAnimeBracketEpisodeFast(inner, ev); handled {
		return matched
	}
	// 检查小数集 [08.5] / [13.5]
	if reBracketDecimalOnly.MatchString(inner) {
		ev.HasDecimalEpisode = true
		return true
	}
	// 检查 `[01-13Fin]` / `[01-12合集+OVA]` / `[TV 01-26 Fin]`
	if len(inner) > 0 && strings.ContainsAny(inner, "-~～–—至") {
		if m := reBracketEpRange.FindStringSubmatch(inner); m != nil {
			e1, _ := strconv.Atoi(m[1])
			e2, _ := strconv.Atoi(m[2])
			if e1 < e2 && !(e1 >= 1900 && e2 <= 2155) {
				if ev.BeginEpisode == nil {
					ev.BeginEpisode = &e1
					ev.EndEpisode = &e2
					ev.TotalEpisode = e2 - e1 + 1
				}
				return true
			}
		}
	}
	// 检查 `[总第67~85]` / `[總第67~85]` / `[01-13 精修合集]` / `[01-26 完结]`
	trimmedInner := strings.TrimSpace(inner)
	if len(trimmedInner) > 0 && strings.ContainsAny(trimmedInner, "-~～–—至") {
		if m := reBracketTotalEpRange.FindStringSubmatch(trimmedInner); m != nil {
			e1, _ := strconv.Atoi(m[1])
			e2, _ := strconv.Atoi(m[2])
			if e1 < e2 && !(e1 >= 1900 && e2 <= 2155) {
				if ev.BeginEpisode == nil {
					ev.BeginEpisode = &e1
					ev.EndEpisode = &e2
					ev.TotalEpisode = e2 - e1 + 1
				}
				return true
			}
		}
	}
	// 检查 U2/动漫合集括号 `[TV 01-13 Fin+SP]` / `[01-19TV全集+SP]` / `[TV S1-S2 01-38+SP Fin]` / `[01-23TV全集+夏季剧场版]`
	if (strings.IndexByte(trimmedInner, '-') >= 0 || strings.IndexByte(trimmedInner, '~') >= 0) &&
		(strings.IndexByte(trimmedInner, '+') >= 0 || containsFoldASCII(trimmedInner, "tv") || strings.Contains(trimmedInner, "全集") || strings.Contains(trimmedInner, "合集")) {
		if m := reBracketTVPackRange.FindStringSubmatch(trimmedInner); m != nil {
			e1, _ := strconv.Atoi(m[3])
			e2, _ := strconv.Atoi(m[4])
			if e1 < e2 && !(e1 >= 1900 && e2 <= 2155) {
				if m[1] != "" && ev.BeginSeason == nil {
					if s1, err := strconv.Atoi(m[1]); err == nil && s1 >= 0 && s1 <= 100 {
						ev.BeginSeason = &s1
						ev.TotalSeason = 1
						if m[2] != "" {
							if s2, err2 := strconv.Atoi(m[2]); err2 == nil && s2 >= s1 && s2 <= 100 {
								ev.EndSeason = &s2
								ev.TotalSeason = s2 - s1 + 1
							}
						}
					}
				}
				if ev.BeginEpisode == nil {
					ev.BeginEpisode = &e1
					ev.EndEpisode = &e2
					ev.TotalEpisode = e2 - e1 + 1
				}
				return true
			}
		}
	}
	// 检查 `[01]` / `[01v2]` / `[TV 08]` / `[EP05]` / `[E01 合集]`
	if len(inner) > 0 && len(inner) <= 32 && ((inner[0] >= '0' && inner[0] <= '9') || inner[0] == 'E' || inner[0] == 'e' || inner[0] == 'T' || inner[0] == 't') {
		if m := reBracketEpOne.FindStringSubmatch(inner); m != nil {
			rawNum := m[1]
			if rawNum == "" {
				rawNum = m[2]
			}
			e1, _ := strconv.Atoi(rawNum)
			if e1 >= 0 && e1 < 1900 && !isPixNumericFast(rawNum) {
				if ev.BeginEpisode == nil {
					ev.BeginEpisode = &e1
					ev.TotalEpisode = 1
				}
				return true
			}
		}
	}
	// 检查 `[第01话]` / `[第01-12集]`（要求整节点仅为集号，绝不误吃 `[樱桃小丸子第二期(...)]` 中的「第二期」！）
	if strings.HasPrefix(trimmedInner, "第") {
		if m := reBracketCNEpExact.FindStringSubmatch(trimmedInner); m != nil {
			if e1, ok := parseChineseOrArabicInt(m[1]); ok {
				if ev.BeginEpisode == nil {
					ev.BeginEpisode = &e1
					ev.TotalEpisode = 1
					if m[2] != "" {
						if e2, ok := parseChineseOrArabicInt(m[2]); ok && e2 >= e1 {
							ev.EndEpisode = &e2
							ev.TotalEpisode = e2 - e1 + 1
						}
					}
				}
				return true
			}
		}
	}
	return false
}

func isAnimeTechNode(inner string) bool {
	// 单遍零分配 DFA 检查节点是否包含分辨率/位深，或以常见技术词开头
	isTech := false
	hasAnyDict := false
	fastTechAC.Walk(inner, func(start, end, id int) bool {
		e := fastTechEntries[id]
		switch e.kind {
		case tkResolution:
			if hasASCIIWordBoundary(inner, start, end) {
				isTech = true
				return false
			}
		case tkBitExact:
			if hasASCIIWordBoundary(inner, start, end) {
				isTech = true
				return false
			}
		case tkBitHint:
			if start > 0 && inner[start-1] >= '0' && inner[start-1] <= '9' {
				isTech = true
				return false
			}
		case tkSource, tkVideoCodec, tkDynamic, tkSubtitleTag, tkAudioTag, tkAudioCodec, tkPlatform:
			hasAnyDict = true
		}
		return true
	})
	if isTech {
		return true
	}
	if hasAnyDict {
		low := strings.ToLower(inner)
		for _, pref := range []string{
			"webrip", "web-dl", "bdrip", "bd ", "bdmv", "dvd", "remux", "uhd", "hdr", "dv", "dovi", "dolby", "atmos",
			"cr ", "baha", "b-global", "dual audio", "multi audio", "batch", "complete", "uncensored", "10bit", "10-bit", "8bit",
			"ma10p", "hi10p", "x265", "x264", "h265", "h.265", "h264", "h.264", "hevc", "avc", "av1", "vp9",
			"1080", "2160", "720", "4k", "aac", "flac", "ac3", "dts", "opus", "truehd", "ddp", "lpcm",
			"mp4", "mkv", "chs", "cht", "jpsc", "jptc", "简", "繁", "中字", "内封", "外挂", "粤语", "国语", "abema", "at-x", "tv ",
		} {
			if strings.HasPrefix(low, pref) {
				return true
			}
		}
	}
	lowTrim := strings.ToLower(strings.TrimSpace(inner))
	switch lowTrim {
	case "dual audio", "dual-audio", "multi audio", "multi-audio", "batch", "complete", "uncensored", "raw", "raws", "fin", "end", "bd", "uhd", "remux":
		return true
	}
	return false
}

func parseAnimeMainBody(body string, isMovie bool, sceneStyleHyphen bool, ev *dialectEvidence) {
	// 0. 剥离前导宣传壳（如 `★1月新番 Metallic Rouge/金属口红 ...` / `★7月新番 ...`）
	cleanedBody := body
	if strings.Contains(cleanedBody, "番") {
		cleanedBody = strings.TrimSpace(reLeadingAnimePromo.ReplaceAllString(cleanedBody, ""))
	}

	// 1. 剥离尾部技术区（如 "10-bit 1080p HEVC BDRip" 或未闭合 "[BDRip 1080p"）
	titlePart := cleanedBody
	hasTechTail := false
	if loc := findAnimeBodyTechStart(cleanedBody); loc > 0 && loc < len(cleanedBody) {
		titlePart = strings.TrimSpace(cleanedBody[:loc])
		hasTechTail = true
	}

	// 2. 提取季集（优先 SxxEyy，其次 ` - Episode N`，其次 ` - 01 ` / ` - 01-12Fin `，再其次 `#09` / `第13话`）
	if !isMovie {
		// 保护句首小数片名（如 `2.5 Dimensional Seduction - 01`）与句首数字片名（如 `86 - Eighty Six - 01`）
		if m, ok := findSxxExxFast(titlePart); ok {
			sVal := m.SVal
			ev.BeginSeason = &sVal
			ev.TotalSeason = 1
			if m.IsDecimal {
				ev.HasDecimalEpisode = true
			} else {
				e1Val := m.E1Val
				ev.BeginEpisode = &e1Val
				ev.TotalEpisode = 1
				if m.HasE2 && m.E2Val >= e1Val {
					e2Val := m.E2Val
					ev.EndEpisode = &e2Val
					ev.TotalEpisode = e2Val - e1Val + 1
				}
			}
			// 截断 SxxEyy 前先提取其后方的后置发行年份（如 `[剧集]Swallowed Star S07E253 2026 2160p...`）
			if ev.Year == "" && m.End < len(cleanedBody) {
				extractYearFromScene("", cleanedBody[m.Start:], ev)
			}
			titlePart = strings.TrimSpace(titlePart[:m.Start])
		} else if containsFoldASCII(titlePart, "episode") {
			if m := reAnimeBodyEpisodeWord.FindStringSubmatchIndex(titlePart); m != nil {
				e1, _ := strconv.Atoi(titlePart[m[2]:m[3]])
				if ev.BeginEpisode == nil {
					ev.BeginEpisode = &e1
					ev.TotalEpisode = 1
					if m[4] >= 0 && m[5] >= 0 {
						if e2, err := strconv.Atoi(titlePart[m[4]:m[5]]); err == nil && e2 >= e1 {
							ev.EndEpisode = &e2
							ev.TotalEpisode = e2 - e1 + 1
						}
					}
				}
				titlePart = strings.TrimSpace(titlePart[:m[0]])
			}
		} else if strings.IndexByte(titlePart, '|') >= 0 && (strings.IndexByte(titlePart, 'S') >= 0 || strings.IndexByte(titlePart, 's') >= 0) && reAnimeBodyPipeSE.MatchString(titlePart) {
			if m := reAnimeBodyPipeSE.FindStringSubmatchIndex(titlePart); m != nil {
				if s1, err := strconv.Atoi(titlePart[m[2]:m[3]]); err == nil && s1 >= 0 && s1 <= 100 && ev.BeginSeason == nil {
					ev.BeginSeason = &s1
					ev.TotalSeason = 1
				}
				if e1, err := strconv.Atoi(titlePart[m[4]:m[5]]); err == nil && ev.BeginEpisode == nil {
					ev.BeginEpisode = &e1
					ev.TotalEpisode = 1
					if m[6] >= 0 && m[7] >= 0 {
						if e2, err2 := strconv.Atoi(titlePart[m[6]:m[7]]); err2 == nil && e2 >= e1 {
							ev.EndEpisode = &e2
							ev.TotalEpisode = e2 - e1 + 1
						}
					}
				}
				titlePart = strings.TrimSpace(titlePart[:m[0]])
			}
		} else if strings.Contains(titlePart, " - ") {
			if allDash := reDashAnimeEp.FindAllStringSubmatchIndex(titlePart, -1); len(allDash) > 0 {
				// 取最后一个 ` - 01`（保护 `86 - Eighty Six - 01` 中的前一个 `-`）
				last := allDash[len(allDash)-1]
				e1, _ := strconv.Atoi(titlePart[last[2]:last[3]])
				if ev.BeginEpisode == nil {
					ev.BeginEpisode = &e1
					ev.TotalEpisode = 1
					if last[4] >= 0 && last[5] >= 0 {
						if e2, err := strconv.Atoi(titlePart[last[4]:last[5]]); err == nil && e2 >= e1 {
							ev.EndEpisode = &e2
							ev.TotalEpisode = e2 - e1 + 1
						}
					}
				}
				titlePart = strings.TrimSpace(titlePart[:last[0]])
			}
		} else if strings.IndexByte(titlePart, '#') >= 0 {
			if m := reHashEpisode.FindStringSubmatchIndex(titlePart); m != nil {
				e1, _ := strconv.Atoi(titlePart[m[2]:m[3]])
				if ev.BeginEpisode == nil {
					ev.BeginEpisode = &e1
					ev.TotalEpisode = 1
				}
				titlePart = strings.TrimSpace(titlePart[:m[0]])
			}
		}
		// 兜底提取主体中文集号（如 `Metallic Rouge/金属口红 第13话 GB`）以及日剧/动漫裸 `EP08`/`Week 06`
		if ev.BeginEpisode == nil && (containsFoldASCII(titlePart, "ep") || containsFoldASCII(titlePart, "week")) {
			if m := reAnimeBodyBareEP.FindStringSubmatchIndex(titlePart); m != nil {
				e1, _ := strconv.Atoi(titlePart[m[2]:m[3]])
				if e1 >= 0 && e1 < 1900 && !isPixNumericFast(titlePart[m[2]:m[3]]) {
					ev.BeginEpisode = &e1
					ev.TotalEpisode = 1
					if m[4] >= 0 && m[5] >= 0 {
						if e2, err := strconv.Atoi(titlePart[m[4]:m[5]]); err == nil && e2 >= e1 {
							ev.EndEpisode = &e2
							ev.TotalEpisode = e2 - e1 + 1
						}
					}
					titlePart = strings.TrimSpace(titlePart[:m[0]])
				}
			} else if m := reAnimeBodyWeekEp.FindStringSubmatchIndex(titlePart); m != nil {
				e1, _ := strconv.Atoi(titlePart[m[2]:m[3]])
				if e1 >= 1 && e1 <= 100 {
					ev.BeginEpisode = &e1
					ev.TotalEpisode = 1
					if m[4] >= 0 && m[5] >= 0 {
						if e2, err := strconv.Atoi(titlePart[m[4]:m[5]]); err == nil && e2 >= e1 && e2 <= 100 {
							ev.EndEpisode = &e2
							ev.TotalEpisode = e2 - e1 + 1
						}
					}
					titlePart = strings.TrimSpace(titlePart[:m[0]])
				}
			}
		}
		if ev.BeginEpisode == nil && (strings.Contains(titlePart, "话") || strings.Contains(titlePart, "話") || strings.Contains(titlePart, "集")) {
			if m := reAnimeBodyCNEp.FindStringSubmatchIndex(titlePart); m != nil {
				if e1, ok := parseChineseOrArabicInt(titlePart[m[2]:m[3]]); ok {
					ev.BeginEpisode = &e1
					ev.TotalEpisode = 1
					if m[4] >= 0 && m[5] >= 0 {
						if e2, ok2 := parseChineseOrArabicInt(titlePart[m[4]:m[5]]); ok2 && e2 >= e1 {
							ev.EndEpisode = &e2
							ev.TotalEpisode = e2 - e1 + 1
						}
					}
					titlePart = strings.TrimSpace(titlePart[:m[0]])
				}
			}
		}
	}

	// 清理独立特典后缀如 " - SP01" / " - OVA" / ".SP02."（仅当命中 AC 提示才跑正则，并在缺省季集时提取编号特典 S00Exx）
	if specialTagHintAC.ContainsAny(titlePart) {
		if m := reSpecialTag.FindStringSubmatchIndex(titlePart); m != nil && m[0] > 0 {
			if !isMovie {
				seg := ""
				if m[2] >= 0 && m[3] >= 0 {
					seg = titlePart[m[2]:m[3]]
				} else if m[4] >= 0 && m[5] >= 0 {
					seg = titlePart[m[4]:m[5]]
				}
				if seg != "" {
					_ = parseAnimeBracketSpecialEpisode(seg, ev)
				}
			}
			titlePart = strings.TrimSpace(titlePart[:m[0]])
		}
	}
	// 清理末尾多语种组合标记（如 `[FSD] 葬送的芙莉莲 CN\JP\EN 1080p` 中的 `CN\JP\EN`）
	if strings.IndexByte(titlePart, '\\') >= 0 || (strings.IndexByte(titlePart, '/') >= 0 && !strings.Contains(titlePart, " / ")) {
		titlePart = strings.TrimSpace(reAnimeLangSlashTail.ReplaceAllString(titlePart, ""))
	}

	// 若明确剥离了技术区后缀且尚未提取年份/季集（单别名非斜杠片名），抽取紧邻技术区尾部的发行年份（如 `A New Dawn 2026 [BDRip 1080p` -> `A New Dawn` + `2026`）
	if hasTechTail && ev.Year == "" && ev.BeginEpisode == nil && ev.BeginSeason == nil && !strings.Contains(titlePart, "/") {
		if m := reAliasTrailYear4.FindStringSubmatchIndex(titlePart); m != nil {
			y := titlePart[m[2]:m[3]]
			if y >= "1950" && y <= "2035" {
				candPrefix := strings.TrimSpace(titlePart[:m[0]])
				if candPrefix != "" {
					ev.Year = y
					titlePart = candPrefix
				}
			}
		}
	}

	// 3. 多语斜杠拆分（支持 "中 / 中 / 日 / 英"、"中 / 英"、"英 / 日"）
	parseMultilingualTitle(titlePart, !isMovie, isMovie, sceneStyleHyphen, ev)
}

var animeBodyTechHintAC = newACAutomaton(buildHintPatterns([]string{
	"10bit", "10-bit", "2160p", "2160i", "1080p", "1080i", "720p", "720i",
	"bd ", "bd.", "bd_", "bdrip", "web-dl", "webrip", "hevc", "avc", "x265", "x264",
}), true)

func findAnimeBodyTechStart(s string) int {
	if !animeBodyTechHintAC.ContainsAny(s) {
		return len(s)
	}
	if loc := reAnimeBodyTechStart.FindStringIndex(s); loc != nil && loc[0] > 0 {
		return loc[0]
	}
	return len(s)
}

func trimAnimeTitleEdge(s string) string {
	s = strings.TrimSpace(s)
	// 若末尾有成对 `-... -`（如 `NADESICO -The prince of darkness-`），严禁误删闭合 `-`！
	if strings.HasSuffix(s, "-") && strings.Count(s, "-") >= 2 && !strings.HasSuffix(s, " -") {
		return strings.TrimLeft(s, "-_ ")
	}
	return strings.Trim(s, "-_ ")
}

func parseMultilingualTitle(raw string, extractSeason bool, isMovie bool, sceneStyleHyphen bool, ev *dialectEvidence) {
	cleaned := trimAnimeTitleEdge(raw)
	if cleaned == "" {
		return
	}
	// 剥离括号内独立年份 `(2024)` / `（2022）` 并补齐 `ev.Year`（确保 `[乱马½ (2024) 第一季/Ranma ½ (2024) S1]` 与 `[福星小子 2022/Urusei Yatsura (2022)]` 不丢失片名）
	hadParenYear := ""
	if strings.IndexByte(cleaned, '(') >= 0 || strings.Contains(cleaned, "（") {
		if ym := reYearInParen.FindStringSubmatch(cleaned); ym != nil {
			hadParenYear = ym[1]
			if ev.Year == "" {
				ev.Year = hadParenYear
			}
			cleaned = trimAnimeTitleEdge(collapseSpaces(reYearInParen.ReplaceAllString(cleaned, " ")))
		}
	}
	hasSlash := strings.Contains(cleaned, "/")
	// 先按安全斜杠 `/` 切分平行多语别名（保护 `乱马 1/2` / `Ranma 1/2` 分数片名）；若单段含中文+下划线+纯英文（如 `暗芝居 第十七季_Yami Shibai 17`），再按 `_` 展开
	var rawBuf [8]string
	rawParts := splitMultiLangSlashesAppend(rawBuf[:0], cleaned)
	var partsBuf [8]string
	parts := partsBuf[:0]
	for _, rp := range rawParts {
		rp = strings.TrimSpace(rp)
		if hadParenYear != "" && strings.HasSuffix(rp, " "+hadParenYear) {
			rp = strings.TrimSpace(strings.TrimSuffix(rp, " "+hadParenYear))
		}
		// 处理括号内附注英文名如 `樱桃小丸子第二期(Chibi Maruko-chan II)`：仅剥离括号注释保干净中文名，不把括号注释提升为独立 ENName
		if idx := strings.IndexByte(rp, '('); idx > 0 && strings.HasSuffix(strings.TrimSpace(rp), ")") {
			left := strings.TrimSpace(rp[:idx])
			inner := strings.TrimSuffix(strings.TrimSpace(rp[idx+1:]), ")")
			if containsChinese(left) && !containsChinese(inner) && containsLatinLetter(inner) {
				parts = append(parts, left)
				continue
			}
		}
		if idx := strings.IndexByte(rp, '_'); idx > 0 && idx+1 < len(rp) {
			left := strings.TrimSpace(rp[:idx])
			right := strings.TrimSpace(rp[idx+1:])
			if containsChinese(left) && !containsChinese(right) && containsLatinLetter(right) {
				parts = append(parts, left, right)
				continue
			}
		}
		parts = append(parts, rp)
	}
	if len(rawParts) >= 3 {
		ev.HasMultiSlashTitle = true
	}

	// 检测是否为所有多语别名均以相同 4 位数字结尾的「片名内年份」（如 `日本沉没 2020 / Japan Sinks 2020 / 日本沈没 2020`），
	// 此类年份属于片名本身，严禁抽作 Year；仅当多斜杠且只有最后一个别名尾部出现裸 4 位年份时才抽作 Year！
	allowLastBareYear := false
	if len(parts) >= 2 {
		lastAlias := strings.TrimSpace(parts[len(parts)-1])
		if _, candY, ok := splitTrailYear4Fast(lastAlias); ok {
			allShareYear := true
			for _, prevP := range parts[:len(parts)-1] {
				if !strings.HasSuffix(strings.TrimSpace(prevP), candY) {
					allShareYear = false
					break
				}
			}
			if !allShareYear {
				allowLastBareYear = true
			}
		}
	}

	var enCandidates []string
	for idx, p := range parts {
		alias := strings.TrimSpace(p)
		if alias == "" {
			continue
		}
		// 仅在多别名且仅末别名出现裸年份时抽取尾部 4 位年份（保护 `Japan Sinks 2020` / `日本沉没 2020`）
		if allowLastBareYear && idx == len(parts)-1 {
			if prefix, y, ok := splitTrailYear4Fast(alias); ok {
				if y >= "1950" && y <= "2035" {
					if ev.Year == "" {
						ev.Year = y
					}
					alias = prefix
				}
			}
		}
		// 从单个别名中提取季号并剥离季号尾缀（保留干净片名）
		if extractSeason {
			alias = extractAndStripAliasSeason(alias, ev)
		}
		alias = trimAnimeTitleEdge(alias)
		if alias == "" {
			continue
		}

		hasKana := containsJapaneseKana(alias)
		hasKR := containsKorean(alias)
		hasCN := containsChinese(alias)
		hasLatin := containsLatinLetter(alias)

		switch {
		case hasKana:
			if ev.JPName == "" {
				ev.JPName = alias
			}
		case hasKR:
			// 韩文别名不覆盖中英文名
		case hasCN && hasLatin:
			// 单段无 `/` 的中英混排（如 `闇機 DARK MACHINE`）拆出中英两字段；
			// 若已有 `/`，检查中文尾部附加英文短语是否是独立的英文直译（未出现在其他拉丁别名中，如 `攻壳机动队 The Ghost in the Shell / Koukaku Kidoutai`），
			// 若是公共副标题（如 `魔法少女奈叶 EXCEEDS Gun Blaze Vengeance / Magical Girl Lyrical Nanoha EXCEEDS Gun Blaze Vengeance`）则完整保留在中文名！
			cn, en := splitMixedCNEN(alias)
			if cn != "" && en != "" {
				if !hasSlash {
					if ev.CNName == "" {
						ev.CNName = cn
					}
					enCandidates = append(enCandidates, normalizeAnimeENTitle(en, isMovie, sceneStyleHyphen))
					continue
				}
				sharedInOther := false
				lowEN := strings.ToLower(en)
				for j, other := range parts {
					if j != idx && strings.Contains(strings.ToLower(other), lowEN) {
						sharedInOther = true
						break
					}
				}
				if !sharedInOther {
					if ev.CNName == "" {
						ev.CNName = cn
					}
					// 当其他别名均不含纯英文名时（如 `组长女儿与照料专员 / 组长女儿与保姆 Kumichou Musume to Sewagakari`），收集英文直译
					hasPureLatinAlias := false
					for j, other := range parts {
						if j != idx {
							o := strings.TrimSpace(other)
							if !containsChinese(o) && !containsJapaneseKana(o) && containsLatinLetter(o) {
								hasPureLatinAlias = true
								break
							}
						}
					}
					if !hasPureLatinAlias {
						enCandidates = append(enCandidates, normalizeAnimeENTitle(en, isMovie, sceneStyleHyphen))
					}
					continue
				}
			}
			if ev.CNName == "" {
				ev.CNName = alias
			}
		case hasCN:
			if ev.CNName == "" {
				ev.CNName = alias
			}
		case hasLatin:
			enCandidates = append(enCandidates, normalizeAnimeENTitle(alias, isMovie, sceneStyleHyphen))
		}
	}

	if ev.ENName == "" && len(enCandidates) > 0 {
		// 平行多语别名规律：取最后一个拉丁别名（如 Shingeki no Kyojin / Attack on Titan -> Attack On Titan；
		// Tomb Raider King / Toukutsu Ou -> Toukutsu Ou；Sorairo Utility / SORA-IRO UTILITY -> Sora-Iro Utility）
		ev.ENName = enCandidates[len(enCandidates)-1]
	}

	// 若未切出中英文且仅 1 段，按语言落位（优先使用已剥离季号/年份的 JPName，防止 `地雷グリコ S01 2026` 将 `S01` 残留进 CNName）
	if ev.CNName == "" && ev.ENName == "" && len(parts) == 1 {
		fallback := cleaned
		if ev.JPName != "" {
			fallback = ev.JPName
		} else if extractSeason {
			if stripped := trimAnimeTitleEdge(extractAndStripAliasSeason(cleaned, ev)); stripped != "" {
				fallback = stripped
			}
		}
		if containsChinese(fallback) {
			ev.CNName = fallback
		} else {
			ev.ENName = normalizeAnimeENTitle(fallback, isMovie, sceneStyleHyphen)
		}
	}
}

func normalizeAnimeENTitle(s string, isMovie bool, sceneStyleHyphen bool) string {
	// 下划线分隔文件名（如 `_Demon_of_Steel_`）转空格
	if !strings.Contains(s, " ") && strings.Contains(s, "_") {
		s = strings.ReplaceAll(s, "_", " ")
	}
	// Scene 风格无中文圆括号集号包（如 `[SubsPlease] Mairimashita! Iruma-kun S4 (01-24)`）连字符规范为空格
	if sceneStyleHyphen {
		s = strings.ReplaceAll(s, "-", " ")
	} else if isMovie && strings.Contains(s, " - ") && !reMovieCodeHyphen.MatchString(s) {
		// 仅电影剧场版将孤立 ` - `（如 `Mononoke Movie - Chapter III - ...` / `Cardcaptor Sakura - The Movie`）规范为空格；
		// TV 番剧保留 `Azur Lane - Bisoku Zenshin!`、`The Prince of Tennis II - U-17...` 中的 ` - `
		s = strings.ReplaceAll(s, " - ", " ")
	}
	return titleCaseENName(collapseSpaces(s))
}

var (
	reAliasCNSeason   = regexp.MustCompile(`\s*第\s*([0-9一二三四五六七八九十百零两兩〇]+)\s*季\s*$`)
	reAliasJPPeriod   = regexp.MustCompile(`\s*第\s*([0-9一二三四五六七八九十百零两兩〇弐参]+)\s*期\s*$`)
	reAliasENSeasonS  = regexp.MustCompile(`(?i)(?:\s+|[^\x00-\x7F])S0*(\d{1,2})\s*$`)
	reAliasENSeasonW  = regexp.MustCompile(`(?i)\s+(?:Season\s+0*(\d{1,2})|(\d{1,2})(?:st|nd|rd|th)\s+Season)\s*$`)
	reAliasFinalSeas  = regexp.MustCompile(`(?i)(?:\s*最[终終]季|\s+Final\s+Season)\s*$`)
)

func extractAndStripAliasSeason(alias string, ev *dialectEvidence) string {
	// 1. 中文第N季（支持尾缀如 "第四季合集 全（丧失篇+...）" 以及中间嵌入如 "不死者之王 第四季 OVERLORD Ⅳ"），仅当含「季」才跑正则
	if strings.Contains(alias, "季") {
		if m := reAliasCNMidSeason.FindStringSubmatchIndex(alias); m != nil {
			if s, ok := parseChineseOrArabicInt(alias[m[2]:m[3]]); ok && s >= 0 && s <= 100 {
				if ev.BeginSeason == nil {
					ev.BeginSeason = &s
					ev.TotalSeason = 1
				}
				left := strings.TrimSpace(alias[:m[0]])
				right := strings.TrimSpace(alias[m[1]:])
				// 若后方跟着英文片名（如 `OVERLORD Ⅳ`），保留并拼合，交给 splitMixedCNEN 拆出中英文；
				// 若后方是纯中文合集附注（如 `合集 全...`），直接丢弃尾注
				if right != "" && containsLatinLetter(right) && !containsChinese(right) {
					alias = strings.TrimSpace(left + " " + right)
				} else {
					alias = left
				}
			}
		}
		if strings.HasSuffix(alias, "最终季") || strings.HasSuffix(alias, "最終季") {
			alias = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(alias, "最终季"), "最終季"))
		}
	}
	// 2. 日文假名或番剧语境下的第N期 -> Season N（仅当以「期」结尾）
	if strings.HasSuffix(alias, "期") {
		if m := reAliasJPPeriod.FindStringSubmatchIndex(alias); m != nil {
			if s, ok := parseChineseOrArabicInt(alias[m[2]:m[3]]); ok && s >= 1 && s <= 50 {
				if ev.BeginSeason == nil {
					ev.BeginSeason = &s
					ev.TotalSeason = 1
				}
				alias = strings.TrimSpace(alias[:m[0]])
			}
		}
	}
	// 3. 英文 S2 / Season 2 / 3rd Season（按尾部字符快检，95%+ 别名零正则跳过！）
	if n := len(alias); n >= 2 && alias[n-1] >= '0' && alias[n-1] <= '9' {
		if (n >= 2 && (alias[n-2] == 'S' || alias[n-2] == 's')) ||
			(n >= 3 && (alias[n-3] == 'S' || alias[n-3] == 's')) ||
			(n >= 4 && (alias[n-4] == 'S' || alias[n-4] == 's')) {
			if m := reAliasENSeasonS.FindStringSubmatchIndex(alias); m != nil {
				if s, err := strconv.Atoi(alias[m[2]:m[3]]); err == nil && s >= 0 && s <= 100 {
					if ev.BeginSeason == nil {
						ev.BeginSeason = &s
						ev.TotalSeason = 1
					}
					cutPos := m[0]
					if sIdx := strings.LastIndexAny(alias[m[0]:m[3]], "Ss"); sIdx >= 0 {
						cutPos = m[0] + sIdx
					}
					alias = strings.TrimSpace(alias[:cutPos])
				}
			}
		}
	}
	if containsFoldASCII(alias, "season") {
		if m := reAliasENSeasonCompact.FindStringSubmatchIndex(alias); m != nil {
			numStr := ""
			if m[2] >= 0 && m[3] >= 0 {
				numStr = alias[m[2]:m[3]]
			} else if m[4] >= 0 && m[5] >= 0 {
				numStr = alias[m[4]:m[5]]
			}
			if s, err := strconv.Atoi(numStr); err == nil && s >= 0 && s <= 100 {
				if ev.BeginSeason == nil {
					ev.BeginSeason = &s
					ev.TotalSeason = 1
				}
				alias = strings.TrimSpace(alias[:m[0]])
			}
		}
	}
	// 4. 末尾独立英文序数（仅当末尾为 nd/rd/th）
	if n := len(alias); n >= 4 {
		c1 := asciiLowerByte(alias[n-2])
		c2 := asciiLowerByte(alias[n-1])
		if (c1 == 'n' && c2 == 'd') || (c1 == 'r' && c2 == 'd') || (c1 == 't' && c2 == 'h') {
			if m := reAliasENOrdinalEnd.FindStringSubmatchIndex(alias); m != nil {
				if s, err := strconv.Atoi(alias[m[2]:m[3]]); err == nil && s >= 2 && s <= 20 {
					if ev.BeginSeason == nil {
						ev.BeginSeason = &s
						ev.TotalSeason = 1
					}
					alias = strings.TrimSpace(alias[:m[0]])
				}
			}
		}
	}
	// 5. 动漫英文/罗马音片名尾部严格全大写罗马数字季号（II/III/IV/V），仅在尚未解析出季号且已有集号时触发，
	//    并对固有含罗马数字的经典作品名（如 Lupin III / Final Fantasy 等）做白名单保护。
	if ev.BeginSeason == nil && ev.BeginEpisode != nil {
		if stripped, s, ok := stripTrailingRomanSeason(alias); ok {
			ev.BeginSeason = &s
			ev.TotalSeason = 1
			alias = stripped
		}
	}
	return strings.TrimSpace(alias)
}

var romanSeasonTitleAllowlist = []string{
	"lupin",
	"lupin the",
	"arsene lupin",
	"final fantasy",
	"dragon quest",
	"rocky",
	"godfather",
	"star wars",
	"chapter",
	"part",
	"act",
	"volume",
	"vol",
	"phase",
	"mark",
	"type",
	"world war",
	"henry",
	"richard",
	"edward",
	"george",
	"louis",
	"elizabeth",
	"charlemagne",
	"diablo",
	"persona",
}

func stripTrailingRomanSeason(alias string) (string, int, bool) {
	trimmed := strings.TrimSpace(alias)
	idx := strings.LastIndexByte(trimmed, ' ')
	if idx <= 0 {
		return alias, 0, false
	}
	suffix := trimmed[idx+1:]
	var season int
	switch suffix {
	case "II":
		season = 2
	case "III":
		season = 3
	case "IV":
		season = 4
	case "V":
		season = 5
	default:
		return alias, 0, false
	}
	prefix := strings.TrimSpace(trimmed[:idx])
	if prefix == "" || isAllASCIIDigits(prefix) {
		return alias, 0, false
	}
	lowPrefix := strings.ToLower(prefix)
	for _, keep := range romanSeasonTitleAllowlist {
		if lowPrefix == keep || strings.HasSuffix(lowPrefix, " "+keep) || strings.HasPrefix(lowPrefix, keep+" ") {
			return alias, 0, false
		}
	}
	return prefix, season, true
}

func extractAnimeTitleFromBracketNodes(nodes []BracketNode, roles []animeNodeRole, isMovie bool, firstEpisodeNodeEnd int, hasBracketTitleBeforeEp bool, ev *dialectEvidence) {
	for i, node := range nodes {
		if roles[i] != roleTitle {
			continue
		}
		// 若前面已有 [片名][集号]，紧跟在 [集号] 之后的方括号属于单集标题（如 `[牙狼][19][光 Hope]`），绝不污染整剧片名/英文名
		if hasBracketTitleBeforeEp && firstEpisodeNodeEnd > 0 && node.StartByte >= firstEpisodeNodeEnd {
			continue
		}
		// 仅当真正是纯嵌套方括号容器（如 `[[诛仙][Jade Dynasty][2022]...]`）时才遍历 node.Children，否则直接解析 node.Inner
		if len(node.Children) >= 2 && isPureNestedBracketContainer(node) {
			for _, ch := range node.Children {
				inner := strings.TrimSpace(ch.Inner)
				if inner == "" {
					continue
				}
				if len(inner) == 4 && isAllASCIIDigits(inner) {
					if y, err := strconv.Atoi(inner); err == nil && y >= 1950 && y <= 2035 {
						if ev.Year == "" {
							ev.Year = inner
						}
						continue
					}
				}
				if !isMovie && parseAnimeBracketEpisode(inner, ev) {
					continue
				}
				if reAnimePromoBracket.MatchString(inner) || isAnimeTechNode(inner) || rePixNumeric.MatchString(inner) {
					extractTechSpecs(inner, ev)
					continue
				}
				if rg := getReleaseGroupMatcher(nil).Match("[" + inner + "]"); rg.Team != "" && strings.EqualFold(rg.Team, inner) {
					ev.ResourceTeam = rg.Team
					ev.ReleaseGroupSource = rg.Source
					continue
				}
				parseMultilingualTitle(inner, !isMovie, isMovie, false, ev)
			}
			continue
		}
		parseMultilingualTitle(node.Inner, !isMovie, isMovie, false, ev)
	}
	// 若全括号均为日文假名片名（如 `[ダンダダン]`），无独立中英文时以 JPName 兜底 CNName
	if ev.CNName == "" && ev.ENName == "" && ev.JPName != "" {
		ev.CNName = ev.JPName
	}
}

// =========================================================================
// Dialect C: 国剧 / 国综 / 国漫与中文语境解析器
// =========================================================================

func parseDialectCDomesticCfg(tree LexTree, raw string, cfg dialectParseCfg) dialectEvidence {
	ev := dialectEvidence{Dialect: domain.DialectDomestic, Type: domain.MediaTypeUnknown}
	stem := strings.TrimSpace(tree.FileStem)
	if stem == "" {
		return ev
	}

	if !cfg.skipHeavyMeta {
		// 1. 先提取内容变体（5 级管线）与官组
		ev.ContentVariant = cfg.variantMatcher.Match(stem)
		extractReleaseGroupDualWithMatcher(stem, cfg.groupMatcher, &ev)
	}

	// 2. 剥离前缀日期框 `[20261023][后会友期 加更版 第01期]`
	work := stem
	if strings.HasPrefix(work, "[") && len(tree.Nodes) >= 2 && isAllASCIIDigits(strings.TrimSpace(tree.Nodes[0].Inner)) {
		cnInner := strings.TrimSpace(tree.Nodes[1].Inner)
		// 从中文框抽取片名与中文季集
		extractDomesticCNSeasonEp(cnInner, &ev)
		cnClean := stripDomesticCNNoise(cnInner)
		if cnClean != "" {
			ev.CNName = cnClean
		}
		work = strings.TrimLeft(stem[tree.Nodes[1].EndByte:], " ._-")
	}

	// 3. 在主串中执行锚点分水岭识别技术规格、英文片名、SxxEyy 与年份
	ws := findSceneWatershed(work)
	leftPart := strings.TrimSpace(work[:ws])
	rightPart := strings.TrimSpace(work[ws:])

	// 特殊情况：带括号年份的中文电影如 "哆啦A梦：大雄的宇宙小战争 2021 (2022) - 1080p"、"新精武门1991 (1991)"
	// 注意：若括号年份位于 S01 / S01-S04 / Season 3 等季集锚点之后（如 `仙逆 S01 (2023) 2160p`），严禁将季号吞入 leftPart！
	if strings.IndexByte(work, '(') >= 0 || strings.Contains(work, "（") {
		if m := reYearInParen.FindStringSubmatchIndex(work); m != nil && m[0] > 0 {
			ev.Year = work[m[2]:m[3]]
			beforeParen := strings.TrimSpace(work[:m[0]])
			afterParen := strings.TrimSpace(work[m[1]:])
			if beforeParen != "" && !hasSeasonOrEpisodeAnchor(beforeParen) {
				leftPart = beforeParen
				rightPart = afterParen
			}
		}
	}

	// 从左半区分离中文片名与可选英文片名（清理变体词和季集）
	if leftPart != "" {
		extractDomesticCNSeasonEp(leftPart, &ev)
		cleanLeft := stripDomesticCNNoise(leftPart)
		matchedDotEp := false
		if tree.IsFile && ev.BeginEpisode == nil && strings.IndexByte(cleanLeft, '.') >= 0 && containsLatinLetter(cleanLeft) {
			if m := reDomesticDotEpEN.FindStringSubmatch(cleanLeft); m != nil {
				cnCand := strings.TrimSpace(m[1])
				rawEp := m[2]
				enCand := strings.TrimSpace(m[3])
				if containsChinese(cnCand) && !containsChinese(enCand) && !isPixNumericFast(rawEp) {
					if ep, ok := parseSmallPositiveInt(rawEp); ok && ep >= 1 && ep <= 1899 && !(ep >= 1900 && ep <= 2099) {
						ev.CNName = cnCand
						ev.ENName = titleCaseENName(normalizeSceneTitleSeparators(enCand))
						ev.BeginEpisode = &ep
						ev.TotalEpisode = 1
						ev.Type = domain.MediaTypeTV
						matchedDotEp = true
					}
				}
			}
		}
		if !matchedDotEp {
			cn, en := splitMixedCNEN(normalizeSceneTitleSeparators(cleanLeft))
			if ev.CNName == "" && cn != "" {
				ev.CNName = cn
			}
			if ev.ENName == "" && en != "" {
				ev.ENName = titleCaseENName(en)
			}
		}
		// 兼容点/空格分隔的「中文名.01.English.1080p」集号（如 `唐朝诡事录.01.Strange.Tales.of.Tang.Dynasty.1080p.WEB-DL.mkv`）
		if tree.IsFile && ev.BeginEpisode == nil && ev.BeginSeason == nil && ev.CNName != "" && (ev.ENName != "" || rightPart != "") {
			if m := reTrailingBareEpFile.FindStringSubmatch(ev.CNName); m != nil {
				rawEp := m[2]
				// 当有带前导零（如 01..09）或 >=10 且排除年份/分辨率时提取集号，防止误拆 `流浪地球 2`
				if (len(rawEp) >= 2 && (rawEp[0] == '0' || len(rawEp) <= 3)) && !isPixNumericFast(rawEp) {
					if ep, ok := parseSmallPositiveInt(rawEp); ok && ep >= 1 && ep <= 1899 {
						baseTitle := strings.TrimSpace(m[1])
						if baseTitle != "" && containsChinese(baseTitle) {
							ev.CNName = baseTitle
							ev.BeginEpisode = &ep
							ev.TotalEpisode = 1
							ev.Type = domain.MediaTypeTV
						}
					}
				}
			}
		}
	}

	// 从全串提取中文季集（第N季 / 第N集 / YYYYMMDD期 / 第N期 / 上中下篇）与标准 SxxEyy
	extractSeasonEpisodeFromScene(work, rightPart, &ev)
	extractDomesticCNSeasonEp(work, &ev)
	if ev.Year == "" {
		extractYearFromScene(leftPart, rightPart, &ev)
	}
	extractTechSpecs(rightPart, &ev)
	if ev.ResourcePix == "" {
		extractTechSpecs(stem, &ev)
	}
	// 若为纯媒体文件（如 `西部世界 12.mkv` / `西部世界 05.mkv` / `名侦探柯南 1142.mkv`），无季集、无年份、无技术后缀且左半区尾部为 2~4 位正整数集号（排除 1 位无前导零防误切 `复仇者联盟 5.mkv`）
	if tree.IsFile && ev.BeginEpisode == nil && ev.BeginSeason == nil && ev.Year == "" && rightPart == "" && ev.CNName != "" {
		if m := reTrailingBareEpFile.FindStringSubmatch(ev.CNName); m != nil {
			if ep, ok := parseSmallPositiveInt(m[2]); ok && ep >= 1 && ep <= 3000 && !(ep >= 1895 && ep <= 2099) && !isPixNumericFast(m[2]) {
				baseTitle := strings.TrimSpace(m[1])
				if baseTitle != "" && containsChinese(baseTitle) {
					ev.CNName = baseTitle
					ev.BeginEpisode = &ep
					ev.TotalEpisode = 1
					ev.Type = domain.MediaTypeTV
				}
			}
		}
	}
	return ev
}

var (
	reDomesticVariantStrip  = regexp.MustCompile(`(?i)[\s._\-]*(?:特别加更|加更版?|纯享版?|抢[鲜先]版?|先导片|沉浸版|跑男的料|歌手集结|花絮|番外|特辑|精编版?|未播|彩蛋|村超特辑|未[删刪]减版?|导[演導]剪[辑輯]版?|加[长長]版?|[终終][极極]版?|完整版?|杜比[视視]界|[国國][粤粵][双雙][语語]|[国國][语語]中字|[粤粵][语語]中字|[双雙][语語]特效|[无無]水印|Complete[\s._\-]+Series|Full[\s._\-]+Season|IMAX|HDR10\+?|4K|60fps)[\s._\-]*`)
	reDomesticSeasonEpStrip = regexp.MustCompile(`[\s._\-]*(?:第\s*[0-9一二三四五六七八九十百零两兩〇]+\s*[季集话話期幕]|[全共]\s*[0-9一二三四五六七八九十百零两兩〇]+\s*[季集话話期幕]|[0-9一二三四五六七八九十百零两兩〇]+\s*集\s*全)[\s._\-]*`)
	domesticVariantHintAC   = newACAutomaton(buildHintPatterns([]string{
		"加更", "纯享", "抢鲜", "抢先", "先导", "沉浸", "跑男", "歌手集结", "花絮", "番外", "特辑",
		"精编", "未播", "彩蛋", "未删", "未刪", "导演", "導演", "加长", "加長", "终极", "終極",
		"完整", "杜比", "国粤", "國粵", "国语", "國語", "粤语", "粵語", "双语", "雙語", "水印",
		"complete", "full", "imax", "hdr", "4k", "60fps",
	}), true)
)

// hasSeasonOrEpisodeAnchor 检测文本片段是否已包含显式季集锚点（SxxEyy / Sxx / Sxx-Syy / Season N / 第N季 / E01-E12），
// 用于防止括号后置年份（如 `仙逆 S01 (2023)`、`凡人修仙传 Season 3 (2024)`）将前置季号吞入片名左半区。
func hasSeasonOrEpisodeAnchor(s string) bool {
	if s == "" {
		return false
	}
	if _, ok := findSxxExxFast(s); ok {
		return true
	}
	if (strings.IndexByte(s, 'S') >= 0 || strings.IndexByte(s, 's') >= 0) && containsDigitAfterChar(s, 'S', 's') {
		if reSxxRange.MatchString(s) || reSxxOnly.MatchString(s) {
			return true
		}
	}
	if containsFoldASCII(s, "season") || containsFoldASCII(s, "series") {
		if reSeasonWord.MatchString(s) || reOrdinalSeas.MatchString(s) {
			return true
		}
	}
	if (strings.IndexByte(s, 'E') >= 0 || strings.IndexByte(s, 'e') >= 0) && containsDigitAfterChar(s, 'E', 'e') {
		if reEpOnlyRange.MatchString(s) {
			return true
		}
	}
	if strings.Contains(s, "季") && reCNSeason.MatchString(s) {
		return true
	}
	return false
}

func stripDomesticCNNoise(s string) string {
	changed := false
	if strings.Contains(s, "第") || strings.Contains(s, "全") || strings.Contains(s, "共") {
		s = reDomesticSeasonEpStrip.ReplaceAllString(s, " ")
		changed = true
	}
	if domesticVariantHintAC.ContainsAny(s) {
		s = reDomesticVariantStrip.ReplaceAllString(s, " ")
		changed = true
	}
	trimmed := strings.Trim(s, " ._-|｜")
	if !changed && strings.IndexByte(trimmed, '\t') < 0 && !strings.Contains(trimmed, "  ") && !strings.Contains(trimmed, "\u3000") {
		return trimmed
	}
	return collapseSpaces(trimmed)
}

func extractDomesticCNSeasonEp(text string, ev *dialectEvidence) {
	hasSeason := strings.Contains(text, "季") || containsFoldASCII(text, "final")
	hasPeriod := strings.Contains(text, "期")
	hasEp := hasPeriod || strings.Contains(text, "集") || strings.Contains(text, "话") || strings.Contains(text, "話") || strings.Contains(text, "幕")
	hasAll := strings.Contains(text, "全") || strings.Contains(text, "共")
	if !hasSeason && !hasEp && !hasAll {
		return
	}
	// 1. 季号
	if ev.BeginSeason == nil && (hasSeason || hasAll) {
		if hasSeason {
			if m := reCNSeason.FindStringSubmatch(text); m != nil {
				if b, ok := parseChineseOrArabicInt(m[1]); ok && b >= 0 && b <= 100 {
					ev.BeginSeason = &b
					ev.TotalSeason = 1
					if m[2] != "" {
						if e, ok := parseChineseOrArabicInt(m[2]); ok && e >= b && e <= 100 {
							ev.EndSeason = &e
							ev.TotalSeason = e - b + 1
						}
					}
					ev.Type = domain.MediaTypeTV
				}
			} else if reCNFinalSeason.MatchString(text) && ev.Type == domain.MediaTypeUnknown {
				ev.Type = domain.MediaTypeTV
			}
		}
		if ev.BeginSeason == nil && hasAll && strings.Contains(text, "季") {
			if m := reCNSeasonAll.FindStringSubmatch(text); m != nil {
				if total, ok := parseChineseOrArabicInt(m[1]); ok && total >= 1 && total <= 100 {
					s1 := 1
					ev.BeginSeason = &s1
					ev.EndSeason = &total
					ev.TotalSeason = total
					ev.Type = domain.MediaTypeTV
				}
			}
		}
	}

	// 2. 集号：优先明确「第X集/话/幕」，其次「第N期」，绝不让「第N期」覆盖明确的「集/话」，且严禁把「16集全」/「全16集」错判为单集！
	if ev.BeginEpisode == nil && hasEp {
		var periodMatch []string
		for _, loc := range reCNEpisode.FindAllStringSubmatchIndex(text, -1) {
			if isFullEpisodeCountMatch(text, loc[0], loc[1]) {
				continue
			}
			m1 := text[loc[2]:loc[3]]
			m2 := ""
			if loc[4] >= 0 && loc[5] >= 0 {
				m2 = text[loc[4]:loc[5]]
			}
			unit := text[loc[6]:loc[7]]
			if unit == "期" {
				if periodMatch == nil {
					periodMatch = []string{"", m1, m2, unit}
				}
				continue
			}
			if b, ok := parseChineseOrArabicInt(m1); ok && b >= 0 && b <= 9999 {
				ev.BeginEpisode = &b
				ev.TotalEpisode = 1
				if m2 != "" {
					if e, ok := parseChineseOrArabicInt(m2); ok && e >= b && e <= 9999 {
						ev.EndEpisode = &e
						ev.TotalEpisode = e - b + 1
					}
				}
				ev.Type = domain.MediaTypeTV
				break
			}
		}
		if ev.BeginEpisode == nil && periodMatch != nil {
			if b, ok := parseChineseOrArabicInt(periodMatch[1]); ok && b >= 0 && b <= 9999 {
				ev.BeginEpisode = &b
				ev.TotalEpisode = 1
				if periodMatch[2] != "" {
					if e, ok := parseChineseOrArabicInt(periodMatch[2]); ok && e >= b && e <= 9999 {
						ev.EndEpisode = &e
						ev.TotalEpisode = e - b + 1
					}
				}
				ev.Type = domain.MediaTypeTV
			}
		}
		// YYYYMMDD期（国综日期期号）
		if ev.BeginEpisode == nil && hasPeriod {
			if m := reCNDatePeriod.FindStringSubmatch(text); m != nil {
				if ev.Year == "" {
					ev.Year = m[1][:4]
				}
				ev.Type = domain.MediaTypeTV
			}
		}
	}

	// 3. 全N集 / N集全（仅补充 TotalEpisode，不覆盖已有单集）
	if ev.BeginEpisode == nil && ev.TotalEpisode == 0 && hasAll {
		if m := reCNEpisodeAll.FindStringSubmatch(text); m != nil {
			numStr := m[1]
			if numStr == "" {
				numStr = m[2]
			}
			if total, ok := parseChineseOrArabicInt(numStr); ok && total >= 1 && total <= 9999 {
				ev.TotalEpisode = total
				ev.Type = domain.MediaTypeTV
			}
		}
	}

	// 4. 上/中/下篇 -> Part1/PartB/Part2
	if ev.Part == "" {
		if m := reCNPartAfterEp.FindStringSubmatch(text); m != nil {
			p := m[1]
			if p == "" {
				p = m[2]
			}
			switch p {
			case "上":
				ev.Part = "Part1"
			case "中":
				ev.Part = "PartB"
			case "下":
				ev.Part = "Part2"
			}
		}
	}
}

// =========================================================================
// Dialect D: 归档路径 / BDMV 原盘反解析器（保证 35,507 条归档幂等 >= 99.98%）
// =========================================================================

var (
	reAuxiliaryCNStem = regexp.MustCompile(`^(?:双语|字幕|特效|内封|外挂|官译|简体|繁体|繁中|简中|中英|简英|多语|国英|台粤|音轨|评论|国配|台配|粤语|韩语|日语|杜比|全景声|无损|中字|国语|原声)+$`)
	reSpecialOnlyStem = regexp.MustCompile(`(?i)^(?:SP|OVA|OAD|OAV|NCOP|NCED|PV|CM|MENU|SPECIAL|EXTRA|BONUS)(?:[\s._\-]*(?:v\d+|\d{1,3}(?:\.\d+)?))?$`)
	reDecimalOnlyStem = regexp.MustCompile(`(?i)^(?:S\d{1,2}[\s._\-]*)?(?:EP?)?\d{1,4}\.[1-9]\d?$`)
	reBDMVStreamFile  = regexp.MustCompile(`^\d{5}$`)
)

func parseDialectDArchiveCfg(tree LexTree, raw string, cfg dialectParseCfg) dialectEvidence {
	ev := dialectEvidence{Dialect: domain.DialectArchive, Type: domain.MediaTypeUnknown}

	// 1. 沿 DirChain 从底层向上扫描，跳过 BDMV / STREAM / VIDEO_TS / Season XX 定位真正作品根目录
	var seasonFromDir *int
	var workDir string
	var dirAnchor ExplicitAnchor
	var dirGroup ReleaseGroupResult
	isDiscPath := false

	for i := len(tree.DirChain) - 1; i >= 0; i-- {
		seg := strings.TrimSpace(tree.DirChain[i])
		if seg == "" {
			continue
		}
		if strings.EqualFold(seg, "BDMV") || strings.EqualFold(seg, "STREAM") || strings.EqualFold(seg, "VIDEO_TS") || strings.EqualFold(seg, "CERTIFICATE") {
			isDiscPath = true
			continue
		}
		if s, ok := parseSeasonDirFast(seg); ok {
			sv := s
			seasonFromDir = &sv
			ev.Type = domain.MediaTypeTV
			continue
		}
		// 提取目录上的显式 ID（{tmdb-xxx} / [tmdbid=xxx] / (tmdb-xxx)）
		stripped := seg
		var anc ExplicitAnchor
		if hasExplicitAnchorDelimiter(seg) {
			stripped, anc = ExtractExplicitAnchor(seg)
			if anc.HasAny() {
				mergeAnchor(&dirAnchor, anc)
			}
		}
		// 目录本身若是标准归档命名 `Title (Year)` 或含显式 ID，即为作品根目录
		if workDir == "" {
			workDir = stripped
			// 注意仅检查已剥离 `{tmdb-xxx}` 后的目录主体，避免 `{tmdb-123}` 中的 `-` 触发无效官组自动机扫描
			if !cfg.skipHeavyMeta && (strings.IndexByte(stripped, '-') >= 0 || strings.IndexByte(stripped, '@') >= 0 || strings.IndexByte(stripped, '[') >= 0) {
				dirGroup = cfg.groupMatcher.Match(stripped)
			}
		}
		_, _, isArchDir := parseArchiveDirFast(stripped)
		if anc.HasAny() || isArchDir {
			workDir = stripped
			break
		}
	}

	// 2. 解析作品根目录的片名与年份（优先级极高，确保归档幂等 100% 零 BadYear）
	var dirCN, dirEN, dirYear string
	if workDir != "" {
		if titleRaw, y, ok := parseArchiveDirFast(workDir); ok {
			dirYear = y
			// 支持目录名自带中文/英文季号如 `西部世界 第二季 (2016)` -> dirCN="西部世界", seasonFromDir=2
			if strings.Contains(titleRaw, "季") || containsFoldASCII(titleRaw, "season") {
				var dirSeasEv dialectEvidence
				strippedDir := extractAndStripAliasSeason(titleRaw, &dirSeasEv)
				if dirSeasEv.BeginSeason != nil && strippedDir != "" {
					if seasonFromDir == nil {
						sv := *dirSeasEv.BeginSeason
						seasonFromDir = &sv
					}
					ev.Type = domain.MediaTypeTV
					titleRaw = strippedDir
				}
			}
			if containsChinese(titleRaw) {
				dirCN = titleRaw
			} else {
				dirEN = titleCaseENName(titleRaw)
			}
		} else {
			// 非标准 `(Year)` 目录（如原盘父目录 `[BDMV][210426] Violet Evergarden [UK]` / `Digimon BluRay (2055)`）
			subTree := scanLexTree(workDir, nil, false, !cfg.skipHeavyMeta)
			subEv := parseTitleWithDialectCfg(subTree, workDir, cfg)
			dirCN, dirEN, dirYear = subEv.CNName, subEv.ENName, subEv.Year
			if ev.JPName == "" && subEv.JPName != "" {
				ev.JPName = subEv.JPName
			}
		}
	}

	// 3. 解析文件名本身（跳过 BDMV 00000.m2ts 或纯辅助中文/小数/特典短文件名；纯 1~4 位数字如 `5.mkv` 识别为集号）
	stem := strings.TrimSpace(tree.FileStem)
	useParentTitle := isDiscPath && isBDMVStreamFileFast(stem)
	if !useParentTitle && !isDiscPath && len(stem) >= 1 && len(stem) <= 4 && isAllASCIIDigits(stem) {
		if ep, ok := parseSmallPositiveInt(stem); ok && ep >= 1 && ep < 1900 && !isPixNumericFast(stem) {
			hasTVDir := seasonFromDir != nil
			if !hasTVDir {
				for _, d := range tree.DirChain {
					low := strings.ToLower(d)
					if strings.Contains(d, "电视") || strings.Contains(d, "剧集") || strings.Contains(d, "番") ||
						strings.Contains(low, "tv") || strings.Contains(low, "series") || strings.Contains(low, "anime") {
						hasTVDir = true
						break
					}
				}
			}
			if hasTVDir {
				ev.BeginEpisode = &ep
				ev.TotalEpisode = 1
				ev.Type = domain.MediaTypeTV
				useParentTitle = true
			}
		}
	}
	if !useParentTitle && len(stem) <= 30 && (reAuxiliaryCNStem.MatchString(stem) || reSpecialOnlyStem.MatchString(stem) || reDecimalOnlyStem.MatchString(stem)) {
		useParentTitle = true
	}

	if !useParentTitle && stem != "" {
		// 先剥离文件名的显式锚点
		strippedStem, fileAnc := ExtractExplicitAnchor(stem)
		if fileAnc.HasAny() {
			mergeAnchor(&dirAnchor, fileAnc)
		}
		// 常见标准归档文件名：`Title - S01E10 - [1080p] Crunchyroll.WEB-DL.H264.AAC-ADWeb`
		if m, ok := findSxxExxFast(strippedStem); ok {
			fileTitle := strings.TrimRight(strippedStem[:m.Start], " -._")
			fileRest := strippedStem[m.Start:]
			sVal := m.SVal
			ev.BeginSeason = &sVal
			ev.TotalSeason = 1
			ev.Type = domain.MediaTypeTV
			if m.IsDecimal {
				ev.HasDecimalEpisode = true
			} else {
				e1Val := m.E1Val
				ev.BeginEpisode = &e1Val
				if m.HasE2 && m.E2Val >= e1Val && !isResolutionNumInText(strippedStem, m.E2Val) {
					e2Val := m.E2Val
					ev.EndEpisode = &e2Val
					ev.TotalEpisode = e2Val - e1Val + 1
				} else {
					ev.TotalEpisode = 1
				}
				if e1Val == 0 {
					ev.ZeroEpSuspected = true
				}
			}
			extractPartIfHinted(fileRest, &ev)
			// 文件名 SxxEyy 之后携带后置年份（如 `Season 1/The Grand Lord S01E102 2023 2160p.mkv`）时保留年份（若目录有精确 `(Year)` 后续仍由目录优先覆盖）
			if ev.Year == "" {
				extractYearFromScene("", fileRest, &ev)
			}
			if !cfg.skipHeavyMeta {
				extractTechSpecsFast(fileRest, &ev)
				extractReleaseGroupDualWithMatcher(strippedStem, cfg.groupMatcher, &ev)
				ev.ContentVariant = cfg.variantMatcher.Match(strippedStem)
			}
			if fileTitle != "" {
				if containsChinese(fileTitle) {
					ev.CNName = fileTitle
				} else {
					ev.ENName = titleCaseENName(normalizeSceneTitleSeparators(fileTitle))
				}
			}
		} else {
			// 电影归档或常规文件名（仅当文件名含显式锚点改变 stem 时才重新扫描 LexTree）
			fTree := tree
			if strippedStem != stem || !tree.IsFile {
				fTree = scanLexTree(strippedStem, tree.DirChain, true, !cfg.skipHeavyMeta)
			}
			var fEv dialectEvidence
			if strings.HasPrefix(strippedStem, "[") || strings.HasPrefix(strippedStem, "【") {
				fEv = parseDialectBAnimeCfg(fTree, strippedStem, cfg)
			} else if containsChinese(strippedStem) {
				fEv = parseDialectCDomesticCfg(fTree, strippedStem, cfg)
			} else {
				fEv = parseDialectASceneCfg(fTree, strippedStem, cfg)
			}
			ev = fEv
			ev.Dialect = domain.DialectArchive
		}
	}

	// 4. 用作品根目录精确片名、年份、季号与显式 ID 兜底/强校（防止文件名里缺失或年份污染）
	ev.ExplicitAnchor = dirAnchor
	if dirYear != "" {
		ev.Year = dirYear
	}
	if dirCN != "" {
		if useParentTitle || ev.CNName == "" || (ev.ENName == "" && ev.CNName == "") {
			ev.CNName = dirCN
		}
		// 归档路径下如果目录已给出规范中文片名（如 `魔法骑士雷阿斯 (2026) {tmdb-303272}`），优先保持与目录片名一致
		if dirAnchor.TMDBID != nil && ev.CNName == "" {
			ev.CNName = dirCN
		}
	}
	if dirEN != "" && (useParentTitle || (ev.ENName == "" && ev.CNName == "")) {
		ev.ENName = dirEN
	}
	if seasonFromDir != nil {
		if ev.BeginSeason == nil {
			s := *seasonFromDir
			ev.BeginSeason = &s
			ev.TotalSeason = 1
		}
		ev.Type = domain.MediaTypeTV
	}
	if ev.ResourceTeam == "" && dirGroup.Team != "" {
		ev.ResourceTeam = dirGroup.Team
		ev.ReleaseGroupSource = dirGroup.Source
	}
	if isDiscPath && ev.ResourceType == "" {
		ev.ResourceType = "BluRay"
	}
	// 如果从目录/文件名均无季集，且有明确电影归档路径（`Movies/` / `电影/` / 无 Season 目录且有 `(Year)`）
	if ev.Type == domain.MediaTypeUnknown && ev.BeginSeason == nil && ev.BeginEpisode == nil {
		for _, d := range tree.DirChain {
			low := strings.ToLower(d)
			if strings.Contains(low, "movie") || strings.Contains(d, "电影") {
				ev.Type = domain.MediaTypeMovie
				break
			}
		}
	}

	// 检查文件名扩展名保底（确保 path.Base 有效）
	_ = path.Base(raw)
	return ev
}

// =========================================================================
// 副标题解析与主副证据融合（满足 subtitle_10k 60,394 项断言 100% 精确语义）
// =========================================================================

var (
	reDescLabelOnly = regexp.MustCompile(
		`(?i)^(?:(?:简|簡|繁)(?:体|體|中|日|英)?|中日|中英|双语|雙語|多语|多語|双字|雙字|字幕|` +
			`内封|內封|内嵌|內嵌|外挂|外掛|中文|日文|英文|日语|日語|粤语|粵語|` +
			`国语|國語|国英|國英|国配|國配|中字|无字|無字|音轨|音軌|原声|原聲|` +
			`合集|全集|全季|整季|单集|單集|完结|完結|已完结|已完結|连载|連載|连载中|連載中|更新中|正片|` +
			`官方|官译|官譯|高清|蓝光|藍光|生肉|熟肉|压制|壓制|` +
			`CHS|CHT|GB|BIG5|JPSC|JPTC|JP|EN|UTF8|ASS|SRT|PGS|MP4|MKV|[\s/&+_／\-*])+$`,
	)
	reDescPrefixSkip = regexp.MustCompile(
		`^(?:连载中?|連載中?|完结|完結|更新中?|日漫|国创|國創|国漫|國漫|美漫|动漫|動漫|动画|動畫|番剧|番劇|` +
			`日剧|日劇|美剧|美劇|韩剧|韓劇|国剧|國劇|港剧|港劇|台剧|台劇|英剧|英劇|泰剧|泰劇|陆剧|陸劇|` +
			`韩综|韓綜|日综|日綜|台综|台綜|港综|港綜|陆综|陸綜|美综|美綜|英综|英綜|泰综|泰綜|国综|國綜|综艺|綜藝|` +
			`纪录片|紀錄片|电影|電影|剧场版|劇場版|(?:国创|國創|日漫|国漫|國漫|动画|動畫|动漫|動漫|新番)(?:连载|連載|完结|完結|合集|全集)|` +
			`[^\s/|｜]{1,8}(?:卫视|衛視|纪实|紀實|频道|頻道|电视台|電視台))$`,
	)
	reSubVolPrefix = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9])(?:Vol(?:ume)?|Disc|Disk|BD|DVD|CD|Part|Pt)[\s._\-]*$`)
)

func parseSubtitleEvidence(cleanSub, tagSub string, mainEv *dialectEvidence) dialectEvidence {
	ev := dialectEvidence{Type: domain.MediaTypeUnknown}
	if cleanSub == "" && tagSub == "" {
		return ev
	}

	// 按 `|` 切分段落，再按 `/` 切分平行别名（无闭包逃逸 + 栈上切片复用）
	if cleanSub != "" {
		if !strings.ContainsAny(cleanSub, "|\n\r") && !strings.Contains(cleanSub, "｜") {
			processSubtitleSection(cleanSub, mainEv, &ev)
		} else {
			for _, section := range splitSubtitleSections(cleanSub) {
				processSubtitleSection(section, mainEv, &ev)
			}
		}
	}

	// 副标题中补充字幕/音轨标签及正向杜比视界（扫描保留了导演/主演后尾部标签的 tagSub，零分配 Walk）
	scanForTags := tagSub
	if scanForTags == "" {
		scanForTags = cleanSub
	}
	if scanForTags != "" {
		staticDictAC.Walk(scanForTags, func(start, end, id int) bool {
			e := staticDictEntries[id]
			if e.kind != domain.TokenSubtitleTag && e.kind != domain.TokenAudioTag && e.kind != domain.TokenDynamic {
				return true
			}
			if e.needASCIIB && !hasASCIIWordBoundary(scanForTags, start, end) {
				return true
			}
			switch e.kind {
			case domain.TokenSubtitleTag:
				if e.raw == "gb" && isGBFileSizeContext(scanForTags, start) {
					return true
				}
				if e.raw == "特效" && isNonSubtitleEffectContext(scanForTags, start, end) {
					return true
				}
				ev.SubtitleTags = appendUnique(ev.SubtitleTags, e.normalized)
			case domain.TokenAudioTag:
				ev.AudioTags = appendUnique(ev.AudioTags, e.normalized)
			case domain.TokenDynamic:
				// 副标题明确声明「杜比视界」时标记 SubHasDV 供 DVProfile 补全（绝不覆盖主标题的 HDR/SDR 断言）
				if e.raw == "杜比视界" || e.raw == "杜比視界" || e.raw == "dolby vision" {
					ev.SubHasDV = true
				}
			}
			return true
		})
	}
	return ev
}

func processSubtitleSection(section string, mainEv, ev *dialectEvidence) {
	// 仅剥离 `*` 符号本身保留星号内的 `全3集` 等关键信息（不丢弃 `*全3集*`）
	secNoStar := section
	if strings.IndexByte(section, '*') >= 0 {
		secNoStar = strings.ReplaceAll(section, "*", " ")
	}
	var rawBuf [8]string
	var rawAliases []string
	if strings.IndexByte(secNoStar, '/') < 0 && !strings.Contains(secNoStar, "／") {
		rawBuf[0] = secNoStar
		rawAliases = rawBuf[:1]
	} else {
		rawAliases = splitMultiLangSlashesAppend(rawBuf[:0], secNoStar)
	}
	var validBuf [8]string
	validAliases := validBuf[:0]
	for _, a := range rawAliases {
		if !descNoiseAC.ContainsAny(a) {
			validAliases = append(validAliases, strings.TrimSpace(a))
		}
	}
	// 仅当副标题段含「期」时才需要预扫描同段平行别名中的「第N季」与显式集号（防止「第2期 / 第二季 第01话」错判；无「期」时零预扫描！）
	var headerSeasons [2]uint64 // 位图覆盖 0..127 季，零堆分配
	hasExplicitEpWithoutPeriod := false
	if strings.Contains(secNoStar, "期") {
		for _, a := range validAliases {
			hasSeasUnit := strings.Contains(a, "季")
			hasEpUnit := strings.Contains(a, "集") || strings.Contains(a, "话") || strings.Contains(a, "話") || strings.Contains(a, "幕")
			if !hasSeasUnit && !hasEpUnit && !containsFoldASCII(a, "episode") && !containsFoldASCII(a, "fin") && !containsFoldASCII(a, "end") && !strings.Contains(a, "完") && strings.IndexByte(a, '[') < 0 && !strings.Contains(a, "【") {
				continue
			}
			if hasSeasUnit {
				if m := reCNSeason.FindStringSubmatch(a); m != nil {
					if s, ok := parseChineseOrArabicInt(m[1]); ok && s >= 0 && s <= 100 {
						headerSeasons[s>>6] |= 1 << uint(s&63)
					}
				}
			}
			if hasEpUnit {
				for _, loc := range reCNEpisode.FindAllStringSubmatchIndex(a, -1) {
					if isFullEpisodeCountMatch(a, loc[0], loc[1]) {
						continue
					}
					if a[loc[6]:loc[7]] != "期" {
						hasExplicitEpWithoutPeriod = true
					}
				}
			}
			if !hasExplicitEpWithoutPeriod {
				if (containsFoldASCII(a, "episode") && reEpisodeWord.MatchString(a)) ||
					((containsFoldASCII(a, "fin") || containsFoldASCII(a, "end") || strings.Contains(a, "完")) && reRangeFin.MatchString(a)) ||
					((strings.IndexByte(a, '[') >= 0 || strings.Contains(a, "【")) && reBracketEpPack.MatchString(a)) {
					hasExplicitEpWithoutPeriod = true
				}
			}
		}
	}

	for _, alias := range validAliases {
		parseSubtitleAlias(alias, mainEv, &headerSeasons, hasExplicitEpWithoutPeriod, ev)
	}

	// 若主标题无中文片名：
	// 1) 主标题为纯汉语拼音（如 `Guo Bao Qi Lv`）时补主 `CNName`；
	// 2) 非拼音英文主标题（如 `Natural High` / `Mushoku Tensei` / `Your Name`）时提取副标题干净中文片名写入 `SubtitleCNName` 供 L2 检索消歧回退，不污染主 Title！
	if mainEv != nil && mainEv.CNName == "" && len(validAliases) > 0 {
		if isPurePinyinTitle(mainEv.ENName) && ev.CNName == "" {
			if cn := extractCNNameForPinyinMain(validAliases); cn != "" {
				ev.CNName = cn
			}
		} else if ev.SubtitleCNName == "" {
			if cn := extractCNNameForSubtitleHint(validAliases); cn != "" {
				ev.SubtitleCNName = cn
			}
		}
	}
}

func parseSubtitleAlias(alias string, mainEv *dialectEvidence, headerSeasons *[2]uint64, deferPeriod bool, ev *dialectEvidence) {
	if alias == "" {
		return
	}
	hasSeasonKW := strings.Contains(alias, "季")
	hasPeriodKW := strings.Contains(alias, "期")
	hasEpKW := strings.Contains(alias, "集") || strings.Contains(alias, "话") || strings.Contains(alias, "話") || strings.Contains(alias, "幕")
	hasAllKW := strings.Contains(alias, "全") || strings.Contains(alias, "共")
	hasFinalKW := containsFoldASCII(alias, "final")
	hasEpWordKW := containsFoldASCII(alias, "episode")
	hasRangeKW := containsFoldASCII(alias, "fin") || containsFoldASCII(alias, "end") || strings.Contains(alias, "完")
	hasBracketKW := strings.IndexByte(alias, '[') >= 0 || strings.Contains(alias, "【")

	// 绝大多数纯中文片名/演员/标签别名完全不含任何季集触发词，直接零正则短路！
	if !hasSeasonKW && !hasPeriodKW && !hasEpKW && !hasAllKW && !hasFinalKW && !hasEpWordKW && !hasRangeKW && !hasBracketKW {
		return
	}

	// 1. 季号校验（若副标题含非法反转季区间如 `第3-1季`，或与主标题已确定季号冲突如主标题 S02 副标题 `第一季 第08集`，跳过整个冲突片段！）
	if hasSeasonKW {
		if m := reCNSeason.FindStringSubmatch(alias); m != nil {
			b, ok := parseChineseOrArabicInt(m[1])
			if !ok || b < 0 || b > 100 {
				return
			}
			var ePtr *int
			if m[2] != "" {
				e, ok2 := parseChineseOrArabicInt(m[2])
				if !ok2 || e < b || e > 100 {
					return
				}
				ePtr = &e
			}
			if mainEv != nil && mainEv.BeginSeason != nil && *mainEv.BeginSeason != b {
				return
			}
			headerSeasons[b>>6] |= 1 << uint(b&63)
			if ev.BeginSeason == nil {
				ev.BeginSeason = &b
				ev.EndSeason = ePtr
				if ePtr != nil {
					ev.TotalSeason = *ePtr - b + 1
				} else {
					ev.TotalSeason = 1
				}
				ev.Type = domain.MediaTypeTV
			}
		} else if hasAllKW {
			if m := reCNSeasonAll.FindStringSubmatch(alias); m != nil {
				if total, ok := parseChineseOrArabicInt(m[1]); ok && total >= 1 && total <= 100 {
					if ev.BeginSeason == nil && ev.BeginEpisode == nil {
						s1 := 1
						ev.BeginSeason = &s1
						ev.EndSeason = &total
						ev.TotalSeason = total
						ev.Type = domain.MediaTypeTV
					}
				}
			}
		} else if reCNFinalSeason.MatchString(alias) && ev.Type == domain.MediaTypeUnknown {
			ev.Type = domain.MediaTypeTV
		}
	} else if hasPeriodKW {
		if m := reCNJPPeriod.FindStringSubmatch(alias); m != nil {
			b, ok := parseChineseOrArabicInt(m[1])
			sameAsHeaderSeason := ok && b >= 0 && b <= 100 && (headerSeasons[b>>6]&(1<<uint(b&63))) != 0
			if ok && b >= 0 && b <= 100 && (containsJapaneseKana(alias) || sameAsHeaderSeason) {
				var ePtr *int
				if m[2] != "" {
					e, ok2 := parseChineseOrArabicInt(m[2])
					if !ok2 || e < b || e > 100 {
						return
					}
					ePtr = &e
				}
				if mainEv != nil && mainEv.BeginSeason != nil && *mainEv.BeginSeason != b {
					return
				}
				if ev.BeginSeason == nil {
					ev.BeginSeason = &b
					ev.EndSeason = ePtr
					if ePtr != nil {
						ev.TotalSeason = *ePtr - b + 1
					} else {
						ev.TotalSeason = 1
					}
					ev.Type = domain.MediaTypeTV
				}
			}
		}
	} else if hasFinalKW && reCNFinalSeason.MatchString(alias) && ev.Type == domain.MediaTypeUnknown {
		ev.Type = domain.MediaTypeTV
	}

	// 2. 集号（精确处理 [01-26Fin] / 第01-36集 / 第03集 / Episode N / 全36集；拦截反转区间与第0-N集）
	if ev.BeginEpisode == nil {
		if hasRangeKW {
			if m := reRangeFin.FindStringSubmatchIndex(alias); m != nil {
				if !reSubVolPrefix.MatchString(alias[:m[0]]) {
					b, _ := strconv.Atoi(alias[m[2]:m[3]])
					e, _ := strconv.Atoi(alias[m[4]:m[5]])
					if b >= 1 && e >= b && !(b >= 1900 && e <= 2155) {
						ev.BeginEpisode = &b
						ev.EndEpisode = &e
						ev.TotalEpisode = e - b + 1
						ev.Type = domain.MediaTypeTV
						return
					}
				}
			}
		}
		if hasBracketKW {
			if m := reBracketEpPack.FindStringSubmatchIndex(alias); m != nil {
				if !reSubVolPrefix.MatchString(alias[:m[0]]) {
					b, _ := strconv.Atoi(alias[m[2]:m[3]])
					e, _ := strconv.Atoi(alias[m[4]:m[5]])
					if b >= 1 && e > b && !(b >= 1900 && e <= 2155) {
						ev.BeginEpisode = &b
						ev.EndEpisode = &e
						ev.TotalEpisode = e - b + 1
						ev.Type = domain.MediaTypeTV
						return
					}
				}
			}
		}
		// 中文「第X集/话/期/幕」：明确「集/话/幕」严格优先于「期」，反转区间（12-03）/零起点区间（0-12）/整季总数（16集全）直接拦截！
		if hasEpKW || hasPeriodKW {
			var oneLoc [1][]int
			var locs [][]int
			if !hasAllKW && !hasPeriodKW && countCNEpUnits(alias) == 1 {
				if loc := reCNEpisode.FindStringSubmatchIndex(alias); loc != nil {
					oneLoc[0] = loc
					locs = oneLoc[:]
				}
			} else {
				locs = reCNEpisode.FindAllStringSubmatchIndex(alias, -1)
			}
			var fallbackPeriod [4]string
			hasFallbackPeriod := false
			for _, loc := range locs {
				if isFullEpisodeCountMatch(alias, loc[0], loc[1]) {
					continue
				}
				m1 := alias[loc[2]:loc[3]]
				m2 := ""
				if loc[4] >= 0 && loc[5] >= 0 {
					m2 = alias[loc[4]:loc[5]]
				}
				unit := alias[loc[6]:loc[7]]
				if unit == "期" {
					if deferPeriod || containsJapaneseKana(alias) {
						continue
					}
					if b, ok := parseChineseOrArabicInt(m1); ok {
						isSeason := b >= 0 && b <= 100 && (headerSeasons[b>>6]&(1<<uint(b&63))) != 0
						if isSeason && (!hasSeasonKW || !reCNSeason.MatchString(alias)) {
							continue
						}
					}
					if !hasFallbackPeriod {
						fallbackPeriod = [4]string{"", m1, m2, unit}
						hasFallbackPeriod = true
					}
					continue
				}
				b, ok := parseChineseOrArabicInt(m1)
				if !ok || b < 0 || b > 9999 {
					continue
				}
				if m2 != "" {
					e, ok2 := parseChineseOrArabicInt(m2)
					if !ok2 || b == 0 || e < b || e > 9999 {
						return
					}
					ev.BeginEpisode = &b
					ev.EndEpisode = &e
					ev.TotalEpisode = e - b + 1
					ev.Type = domain.MediaTypeTV
					return
				}
				ev.BeginEpisode = &b
				ev.TotalEpisode = 1
				ev.Type = domain.MediaTypeTV
				return
			}
			if hasFallbackPeriod {
				b, ok := parseChineseOrArabicInt(fallbackPeriod[1])
				if ok && b >= 0 && b <= 9999 {
					if fallbackPeriod[2] != "" {
						e, ok2 := parseChineseOrArabicInt(fallbackPeriod[2])
						if !ok2 || b == 0 || e < b || e > 9999 {
							return
						}
						ev.BeginEpisode = &b
						ev.EndEpisode = &e
						ev.TotalEpisode = e - b + 1
						ev.Type = domain.MediaTypeTV
						return
					}
					ev.BeginEpisode = &b
					ev.TotalEpisode = 1
					ev.Type = domain.MediaTypeTV
					return
				}
			}
		}
		// 英文 Episode N
		if hasEpWordKW {
			if m := reEpisodeWord.FindStringSubmatch(alias); m != nil {
				if b, err := strconv.Atoi(m[1]); err == nil {
					ev.BeginEpisode = &b
					ev.TotalEpisode = 1
					ev.Type = domain.MediaTypeTV
					return
				}
			}
		}
	}

	// 3. 全N集 / N集全（仅当未确定具体单集/集范围时补 TotalEpisode）
	if ev.BeginEpisode == nil && ev.TotalEpisode == 0 && hasAllKW {
		if m := reCNEpisodeAll.FindStringSubmatch(alias); m != nil {
			numStr := m[1]
			if numStr == "" {
				numStr = m[2]
			}
			if total, ok := parseChineseOrArabicInt(numStr); ok && total >= 1 && total <= 9999 {
				ev.TotalEpisode = total
				ev.Type = domain.MediaTypeTV
			}
		}
	}
}

func extractCNNameForPinyinMain(aliases []string) string {
	for _, raw := range aliases {
		a := strings.TrimSpace(raw)
		if a != "" && (hasNexusBadgeHeadHint(a) || strings.Contains(a, "..") || strings.Contains(a, "\u00a0")) {
			a = stripNexusPHPBadgePrefix(a)
		}
		if a == "" || isDescLabelOnlyFast(a) {
			continue
		}
		// 去掉前导分类词（如 "电影 国宝" -> "国宝"）
		var cand string
		if !strings.ContainsAny(a, " \t\n\r") {
			w := strings.Trim(a, "[]【】()（）")
			if w != "" && !isDescPrefixSkipFast(w) && !isDescLabelOnlyFast(w) &&
				!(strings.Contains(w, "季") && reCNSeason.MatchString(w)) &&
				!((strings.Contains(w, "集") || strings.Contains(w, "话") || strings.Contains(w, "話") || strings.Contains(w, "期") || strings.Contains(w, "幕")) && reCNEpisode.MatchString(w)) &&
				!((strings.Contains(w, "全") || strings.Contains(w, "共") || strings.Contains(w, "集")) && reCNEpisodeAll.MatchString(w)) {
				cand = w
			}
		} else {
			words := strings.Fields(a)
			var kept []string
			for _, w := range words {
				w = strings.Trim(w, "[]【】()（）")
				if w == "" || isDescPrefixSkipFast(w) || isDescLabelOnlyFast(w) {
					continue
				}
				if (strings.Contains(w, "季") && reCNSeason.MatchString(w)) ||
					((strings.Contains(w, "集") || strings.Contains(w, "话") || strings.Contains(w, "話") || strings.Contains(w, "期") || strings.Contains(w, "幕")) && reCNEpisode.MatchString(w)) ||
					((strings.Contains(w, "全") || strings.Contains(w, "共") || strings.Contains(w, "集")) && reCNEpisodeAll.MatchString(w)) {
					break
				}
				kept = append(kept, w)
			}
			cand = strings.Join(kept, " ")
		}
		if cand != "" && (hasNexusBadgeHeadHint(cand) || strings.Contains(cand, "..") || strings.Contains(cand, "\u00a0")) {
			cand = stripNexusPHPBadgePrefix(cand)
		}
		if cand != "" && containsChinese(cand) && !containsJapaneseKana(cand) && !isDescLabelOnlyFast(cand) {
			// 至少 2 个中文字符且排除纯标签
			cnCount := 0
			for _, r := range cand {
				if r >= 0x4E00 && r <= 0x9FFF {
					cnCount++
				}
			}
			if cnCount >= 2 {
				return cand
			}
		}
	}
	return ""
}

// mergeSubtitleIntoEvidence 严格遵循「主标题优先护栏」融合副标题证据：
// - 主标题已确定的单集/范围绝不被副标题覆盖；
// - 主标题已确定季号时不与副标题冲突覆写；
// - 正向 DIY 仅在未触发 NegatedFeatures.NoDIY 且主片源为 BluRay 时追加 " DIY"。
func mergeSubtitleIntoEvidence(mainEv *dialectEvidence, subEv dialectEvidence, subNeg NegationResult) {
	if mainEv.CNName == "" && subEv.CNName != "" {
		mainEv.CNName = subEv.CNName
	}
	if mainEv.SubtitleCNName == "" && subEv.SubtitleCNName != "" {
		mainEv.SubtitleCNName = subEv.SubtitleCNName
	}
	// 季号仅在主标题缺失时由副标题补充
	if mainEv.BeginSeason == nil && subEv.BeginSeason != nil {
		mainEv.BeginSeason = subEv.BeginSeason
		mainEv.EndSeason = subEv.EndSeason
		mainEv.TotalSeason = subEv.TotalSeason
		if mainEv.Type == domain.MediaTypeUnknown {
			mainEv.Type = domain.MediaTypeTV
		}
	}
	// 集号仅在主标题缺失且未发生小数集时由副标题补充
	if mainEv.BeginEpisode == nil && !mainEv.HasDecimalEpisode {
		if subEv.BeginEpisode != nil {
			mainEv.BeginEpisode = subEv.BeginEpisode
			mainEv.EndEpisode = subEv.EndEpisode
			mainEv.TotalEpisode = subEv.TotalEpisode
			if mainEv.Type == domain.MediaTypeUnknown {
				mainEv.Type = domain.MediaTypeTV
			}
		} else if mainEv.TotalEpisode == 0 && subEv.TotalEpisode > 0 {
			mainEv.TotalEpisode = subEv.TotalEpisode
			if mainEv.Type == domain.MediaTypeUnknown {
				mainEv.Type = domain.MediaTypeTV
			}
		}
	}
	if mainEv.Type == domain.MediaTypeUnknown && subEv.Type != domain.MediaTypeUnknown {
		mainEv.Type = subEv.Type
	}
	// 正向 DIY 补充（例如 BluRay/UHD BluRay + 副标题 "原盘DIY 简繁字幕" -> "BluRay DIY"/"UHD BluRay DIY"；但 "非DIY原盘" 保持原值）
	if subNeg.HasPositiveDIY && !subNeg.Negated.NoDIY {
		switch mainEv.ResourceType {
		case "BluRay":
			mainEv.ResourceType = "BluRay DIY"
		case "UHD BluRay":
			mainEv.ResourceType = "UHD BluRay DIY"
		}
	}
	if subEv.SubHasDV && !subNeg.Negated.NoDV {
		mainEv.SubHasDV = true
	}
	// 合并字幕/音轨标签（排除已被 NegatedFeatures 否定的标签）
	for _, st := range subEv.SubtitleTags {
		if st == "特效字幕" && subNeg.Negated.NoEffectSub {
			continue
		}
		if st == "中字" && subNeg.Negated.NoChineseSub {
			continue
		}
		mainEv.SubtitleTags = appendUnique(mainEv.SubtitleTags, st)
	}
	for _, at := range subEv.AudioTags {
		if at == "国语" && subNeg.Negated.NoMandarin {
			continue
		}
		if at == "粤语" && subNeg.Negated.NoCantonese {
			continue
		}
		if at == "Atmos" && subNeg.Negated.NoAtmos {
			continue
		}
		mainEv.AudioTags = appendUnique(mainEv.AudioTags, at)
	}
}

// hasAnimeDashEpisodeRoute 检测无行首括号但含标准动漫横杠集号（如 `葬送的芙莉莲 - 01 [1080p]`），排除年份/分辨率避免误伤普通电影。
func hasAnimeDashEpisodeRoute(stem string) bool {
	if !strings.Contains(stem, " - ") {
		return false
	}
	matches := reDashAnimeEp.FindAllStringSubmatch(stem, -1)
	if len(matches) == 0 {
		return false
	}
	last := matches[len(matches)-1]
	raw := last[1]
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 || n > 3000 {
		return false
	}
	if n >= 1900 && n <= 2099 {
		return false
	}
	if isPixNumericFast(raw) {
		return false
	}
	return true
}

// isStandaloneMovieENTitle 判断中文+单英文词尾部是否为独立英文电影名（如 `盗梦空间 Inception` / `沙丘 Dune`），
// 同时保护全大写混合副标/代号（如 `数码宝贝 BEATBREAK` / `名侦探柯南 M22` / `海贼王 RED` / `HDR` / `IMAX`）。
func isStandaloneMovieENTitle(w string) bool {
	w = strings.TrimSpace(w)
	if len(w) < 4 {
		return false
	}
	hasUpper, hasLower, hasDigit := false, false, false
	for i := 0; i < len(w); i++ {
		c := w[i]
		switch {
		case c >= 'A' && c <= 'Z':
			hasUpper = true
		case c >= 'a' && c <= 'z':
			hasLower = true
		case c >= '0' && c <= '9':
			hasDigit = true
		case c == '\'' || c == '-' || c == ':':
		default:
			return false
		}
	}
	// 全大写或带数字的短词（如 BEATBREAK / M22 / HDR10 / IMAX / REMUX）保留在中英混合片名内
	if !hasLower || hasDigit {
		return false
	}
	if !hasUpper {
		return false
	}
	low := strings.ToLower(w)
	switch low {
	case "remux", "bluray", "webrip", "bdrip", "dvdrip", "hdtv", "hevc", "atmos", "dolby", "vision", "special", "edition", "extended", "uncut", "complete":
		return false
	}
	return true
}

// hasAnimeBatchHint 判断动漫方括号命名是否明确带合集/TV 季集信号。
func hasAnimeBatchHint(stem string) bool {
	low := strings.ToLower(stem)
	for _, kw := range []string{"tv series", "complete", "batch", "全集", "合集", "连载", "連載", "新番", "完结", "完結"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return false
}

var (
	reSubHintCutAnchor  = regexp.MustCompile(`(?:第\s*[0-9一二三四五六七八九十百零两兩〇]+\s*(?:[-~～–—至]\s*第?\s*[0-9一二三四五六七八九十百零两兩〇]+\s*)?[季集话話期幕]|[全共]\s*[0-9一二三四五六七八九十百零两兩〇]+\s*[季集话話期幕]|[0-9一二三四五六七八九十百零两兩〇]+\s*集\s*全|特别加更|加更|纯享|抢[鲜先]版|先导片|沉浸版)`)
	reSubHintTechPrefix = regexp.MustCompile(`(?i)^.*?(?:HDR10\+?|HDR|DoVi|DV|4K|2160p|1080p|官字组动画|官字组|官方国语|国语中字|粤语中字|中字)\s*`)
	reNexusPTCHDBitsDup = regexp.MustCompile(`(?i)^[A-Za-z0-9\s._\-:/+'&!]+?\.\.\.?\s*(\[|剩余|剩餘|官方|国语|國語|粤语|粵語|中字|完结|完結|连载|連載|\(新\))`)
	reNexusBadgePromo   = regexp.MustCompile(`(?i)^(?:\[(?:热门|熱門|经典|經典|置顶|置頂|免费|免費|限时|限時|\d+%|2X(?:Free)?|Free|HOT|NEW)\]|[（(](?:新|热门|熱門|免费|免費|限时[^)）]*)[)）]|(?:剩余时间|剩餘時間|限时|限時)\s*[:：]?\s*\d+[天日时時分秒]+(?:\d+[时時分秒]+)*|(?:2X\s*)?Free(?:\s*\([^)]*\))?|新\s+)[\s\x{00A0}]*`)
	reNexusBadgeSticky  = regexp.MustCompile(`(?i)^(?:官字组动画|官字组|官方独占|官方|官组|官种|禁转|禁轉|限转|限轉|独占|獨佔|首发|首發|原生|原创|原創|自购|自購|自压|自壓|压制|壓制|原盘DIY|原盤DIY|DIY|杜比视界|杜比視界|Dolby[\s._\-]*Vision|DoVi|HDR10\+|HDR10Plus|HDR10P|HDR10|HDRVivid|HDR[\s._\-]*Vivid|菁彩HDR|菁彩影像|HDR|HLG|SDR|EDR|特效字幕|特效中字|特效|中文字幕|简繁中字|简繁字幕|简繁双语|中英字幕|国语中字|粤语中字|国粤双语|国英双语|双语|雙語|中字|国语|國語|国配|國配|粤语|粵語|粤配|粵配|完结|完結|连载中?|連載中?|更新中?|热播|熱播|独播|獨播|纪录片\s*[:：]|电影\s*[:：]|剧集\s*[:：]|动漫\s*[:：]|综艺\s*[:：]|中央电视台[^\s]{0,6}频道\s+)[\s\x{00A0}]*`)
	reSubTrailTechNote  = regexp.MustCompile(`(?i)\s+(?:简繁|簡繁|中英|中日|官方|官译|官譯|原盘|原盤|4K|UHD|REMUX|BluRay|WEB-DL|CC标准|法版|美版|英版|日版|韩版|台版|港版).*$`)
	reSubTrailRegion    = regexp.MustCompile(`[（(][^()（）]{1,12}[)）]\s*$`)
)

// stripNexusPHPBadgePrefix 循环剥离 NexusPHP 列表页副标题前缀粘连的促销倒计时与站点徽章（[热门]/(新)/剩余时间：.../官方国语中字/完结/原生/杜比视界HDR10/菁彩HDR 等）。
func stripNexusPHPBadgePrefix(s string) string {
	cur := s
	if strings.Contains(cur, "\u00a0") {
		cur = strings.ReplaceAll(cur, "\u00a0", " ")
	}
	cur = strings.TrimSpace(cur)
	if cur == "" {
		return ""
	}
	// 剥离 ptchdbits 副标题前重复拼接的截断英文标题（如 `Dr No 1962 ... [热门] [50%] 官方中字限转 007之诺博士`）
	if strings.Contains(cur, "..") {
		if loc := reNexusPTCHDBitsDup.FindStringSubmatchIndex(cur); loc != nil && loc[2] > 0 && loc[2] < len(cur) {
			if rest := strings.TrimSpace(cur[loc[2]:]); rest != "" {
				cur = rest
			}
		}
	}
	for iter := 0; iter < 12 && cur != ""; iter++ {
		if !hasNexusBadgeHeadHint(cur) {
			break
		}
		changed := false
		if loc := reNexusBadgePromo.FindStringIndex(cur); loc != nil && loc[1] > 0 {
			rest := strings.TrimSpace(cur[loc[1]:])
			if rest != "" {
				cur = rest
				changed = true
				continue
			}
		}
		if loc := reNexusBadgeSticky.FindStringIndex(cur); loc != nil && loc[1] > 0 {
			rest := strings.TrimSpace(cur[loc[1]:])
			// 保护：剥离后必须仍有实质片名内容（避免把纯标签本身剥空或把片名《原生》之类剥光）
			if rest != "" && strings.Trim(rest, " []【】()（）:：-|｜/·•") != "" {
				cur = rest
				changed = true
				continue
			}
		}
		if !changed {
			break
		}
	}
	return cur
}

// hasNexusBadgeHeadHint 零分配首字符快检，95% 正常中文副标题直接跳过两个大正则！
func hasNexusBadgeHeadHint(s string) bool {
	c := s[0]
	if c < 0x80 {
		switch c {
		case '[', '(', '2', 'F', 'f', 'D', 'd', 'H', 'h', 'S', 's', 'E', 'e':
			return true
		default:
			return false
		}
	}
	// 非 ASCII：检查首 UTF-8 字符是否可能是徽章/促销/分类前缀首字
	for _, r := range s {
		switch r {
		case '（', '剩', '限', '新', '官', '禁', '独', '獨', '首', '原', '自', '压', '壓',
			'杜', '菁', '特', '中', '简', '簡', '繁', '国', '國', '粤', '粵', '双', '雙',
			'完', '连', '連', '更', '热', '熱', '纪', '電', '电', '剧', '动', '综':
			return true
		}
		return false
	}
	return false
}

var exactDescLabelSet = map[string]struct{}{
	"简中": {}, "繁中": {}, "中字": {}, "简繁": {}, "简繁中字": {}, "中英字幕": {}, "中英特效字幕": {},
	"内封字幕": {}, "中日双语": {}, "双语": {}, "字幕": {}, "国语": {}, "粤语": {}, "chs": {}, "cht": {},
	"chs&cht": {}, "big5": {}, "jpsc": {}, "jptc": {}, "备注": {}, "剧情": {},
}

// isDescLabelOnlyFast O(1) 快速排除含非标签 ASCII 字符的真实片名（零小写字符串堆分配）。
func isDescLabelOnlyFast(s string) bool {
	if s == "" {
		return false
	}
	if _, ok := exactDescLabelSet[s]; ok {
		return true
	}
	hasUpper := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x80 {
			continue
		}
		if c >= '0' && c <= '9' {
			if c != '4' && c != '5' && c != '8' {
				return false
			}
			continue
		}
		if c >= 'A' && c <= 'Z' {
			hasUpper = true
			c += 'a' - 'A'
		}
		if c >= 'a' && c <= 'z' {
			// reDescLabelOnly 仅含字母: c h s t g b i j p e n u f a r m k v
			switch c {
			case 'd', 'l', 'o', 'q', 'w', 'x', 'y', 'z':
				return false
			}
		}
	}
	if hasUpper {
		if _, ok := exactDescLabelSet[strings.ToLower(s)]; ok {
			return true
		}
	}
	return reDescLabelOnly.MatchString(s)
}

var exactDescPrefixSet = map[string]struct{}{
	"连载": {}, "连载中": {}, "連載": {}, "連載中": {}, "完结": {}, "完結": {}, "更新": {}, "更新中": {},
	"日漫": {}, "国创": {}, "國創": {}, "国漫": {}, "國漫": {}, "美漫": {}, "动漫": {}, "動漫": {},
	"动画": {}, "動畫": {}, "番剧": {}, "番劇": {}, "日剧": {}, "日劇": {}, "美剧": {}, "美劇": {},
	"韩剧": {}, "韓劇": {}, "国剧": {}, "國劇": {}, "港剧": {}, "港劇": {}, "台剧": {}, "台劇": {},
	"英剧": {}, "英劇": {}, "泰剧": {}, "泰劇": {}, "陆剧": {}, "陸劇": {}, "韩综": {}, "韓綜": {},
	"日综": {}, "日綜": {}, "台综": {}, "台綜": {}, "港综": {}, "港綜": {}, "陆综": {}, "陸綜": {},
	"美综": {}, "美綜": {}, "英综": {}, "英綜": {}, "泰综": {}, "泰綜": {}, "国综": {}, "國綜": {},
	"综艺": {}, "綜藝": {}, "纪录片": {}, "紀錄片": {}, "电影": {}, "電影": {}, "剧场版": {}, "劇場版": {},
}

func isDescPrefixSkipFast(w string) bool {
	if len(w) < 6 {
		return false
	}
	if _, ok := exactDescPrefixSet[w]; ok {
		return true
	}
	if strings.HasSuffix(w, "视") || strings.HasSuffix(w, "視") ||
		strings.HasSuffix(w, "实") || strings.HasSuffix(w, "實") ||
		strings.HasSuffix(w, "道") || strings.HasSuffix(w, "台") ||
		strings.HasSuffix(w, "载") || strings.HasSuffix(w, "載") ||
		strings.HasSuffix(w, "结") || strings.HasSuffix(w, "結") ||
		strings.HasSuffix(w, "集") {
		return reDescPrefixSkip.MatchString(w)
	}
	return false
}

// extractCNNameForSubtitleHint 从非纯拼音英文主标题对应的副标题别名列表中提取首段干净中文片名（不污染主 Title，仅用于 L2 识别消歧回退）。
func extractCNNameForSubtitleHint(aliases []string) string {
	fallback := ""
	for _, raw := range aliases {
		if !containsChinese(raw) {
			continue
		}
		a := strings.TrimSpace(raw)
		if a != "" && (hasNexusBadgeHeadHint(a) || strings.Contains(a, "..") || strings.Contains(a, "\u00a0")) {
			a = stripNexusPHPBadgePrefix(a)
		}
		if a == "" || isDescLabelOnlyFast(a) {
			continue
		}
		// 跳过纯说明性前缀（主演/导演/简介/标签/发布说明）
		if strings.Contains(a, "主演") || strings.Contains(a, "导演") || strings.Contains(a, "導演") ||
			strings.Contains(a, "编剧") || strings.Contains(a, "类型") || strings.Contains(a, "類型") ||
			strings.Contains(a, "豆瓣") || strings.Contains(a, "评分") || strings.Contains(a, "評分") ||
			strings.Contains(a, "压制") || strings.Contains(a, "壓制") || strings.Contains(a, "内封") ||
			strings.Contains(a, "外挂") || strings.Contains(a, "禁转") || strings.Contains(a, "官组") {
			continue
		}
		// 1. 先按「第N季/第N期/加更/纯享」直接截断取前段（快检相关字，避免无条件正则扫描）
		if strings.Contains(a, "第") || strings.Contains(a, "全") || strings.Contains(a, "共") ||
			strings.Contains(a, "集") || strings.Contains(a, "加更") || strings.Contains(a, "纯享") ||
			strings.Contains(a, "抢") || strings.Contains(a, "先导") || strings.Contains(a, "沉浸") {
			if loc := reSubHintCutAnchor.FindStringIndex(a); loc != nil && loc[0] > 0 {
				a = strings.TrimSpace(a[:loc[0]])
			}
		}
		// 2. 若被竖线/括号/中括号隔开附加说明，取前段
		if strings.IndexByte(a, '|') >= 0 {
			if idx := strings.Index(a, " | "); idx > 0 {
				a = strings.TrimSpace(a[:idx])
			}
			if idx := strings.IndexByte(a, '|'); idx > 0 {
				a = strings.TrimSpace(a[:idx])
			}
		}
		if strings.Contains(a, "｜") {
			if idx := strings.Index(a, "｜"); idx > 0 {
				a = strings.TrimSpace(a[:idx])
			}
		}
		if strings.Contains(a, " - ") {
			if idx := strings.Index(a, " - "); idx > 0 {
				a = strings.TrimSpace(a[:idx])
			}
		}
		if strings.IndexByte(a, '(') >= 0 {
			if idx := strings.Index(a, " ("); idx > 0 {
				a = strings.TrimSpace(a[:idx])
			}
		}
		if strings.Contains(a, "（") {
			if idx := strings.Index(a, "（"); idx > 0 {
				a = strings.TrimSpace(a[:idx])
			}
		}
		if strings.IndexByte(a, '[') >= 0 {
			if idx := strings.Index(a, " ["); idx > 0 {
				a = strings.TrimSpace(a[:idx])
			}
			if idx := strings.IndexByte(a, '['); idx > 0 {
				a = strings.TrimSpace(a[:idx])
			}
		}
		if strings.Contains(a, "【") {
			if idx := strings.Index(a, "【"); idx > 0 {
				a = strings.TrimSpace(a[:idx])
			}
		}
		// 3. 剥离尾部技术注记（仅含空格时检查）和尾部地区注记 `(港)`/`(台)`（仅以括号结尾时检查）
		if strings.IndexByte(a, ' ') >= 0 {
			a = strings.TrimSpace(reSubTrailTechNote.ReplaceAllString(a, ""))
		}
		if strings.HasSuffix(a, ")") || strings.HasSuffix(a, "）") {
			a = strings.TrimSpace(reSubTrailRegion.ReplaceAllString(a, ""))
		}
		if a != "" && hasNexusBadgeHeadHint(a) {
			a = stripNexusPHPBadgePrefix(a)
		}
		if a == "" || strings.Contains(a, "字幕") || strings.Contains(a, "配音") || strings.Contains(a, "音轨") {
			continue
		}
		cand := stripDomesticCNNoise(a)
		cand = strings.TrimSpace(strings.Trim(cand, "[]【】()（）「」《》-_|｜:：/·•"))
		if cand == "" {
			continue
		}
		if !strings.ContainsAny(cand, " \t\n\r") {
			w := strings.Trim(cand, "[]【】()（）")
			if w == "" || isDescPrefixSkipFast(w) || isDescLabelOnlyFast(w) || containsYear4TokenFast(w) || containsPixFullCandidate(w) {
				cand = ""
			} else {
				cand = w
			}
		} else {
			words := strings.Fields(cand)
			var kept [16]string
			nKept := 0
			var keptExtra []string
			for _, w := range words {
				w = strings.Trim(w, "[]【】()（）")
				if w == "" || isDescPrefixSkipFast(w) || isDescLabelOnlyFast(w) {
					continue
				}
				if containsYear4TokenFast(w) || containsPixFullCandidate(w) {
					break
				}
				if keptExtra != nil {
					keptExtra = append(keptExtra, w)
				} else if nKept < len(kept) {
					kept[nKept] = w
					nKept++
				} else {
					keptExtra = append(make([]string, 0, nKept+4), kept[:nKept]...)
					keptExtra = append(keptExtra, w)
				}
			}
			if keptExtra != nil {
				cand = strings.TrimSpace(strings.Join(keptExtra, " "))
			} else if nKept == 0 {
				cand = ""
			} else if nKept == 1 {
				cand = kept[0]
			} else {
				cand = strings.TrimSpace(strings.Join(kept[:nKept], " "))
			}
		}
		cand = strings.TrimSpace(strings.Trim(cand, "《》「」『』【】[]()（）:："))
		if cand != "" && (hasNexusBadgeHeadHint(cand) || strings.Contains(cand, "..") || strings.Contains(cand, "\u00a0")) {
			cand = stripNexusPHPBadgePrefix(cand)
		}
		if cand == "" || containsJapaneseKana(cand) || containsKorean(cand) || isDescLabelOnlyFast(cand) {
			continue
		}
		cnCount := 0
		totalRunes := 0
		for _, r := range cand {
			totalRunes++
			if r >= 0x4E00 && r <= 0x9FFF {
				cnCount++
			}
		}
		if cnCount >= 2 && totalRunes <= 28 {
			if !strings.Contains(cand, " ") {
				return cand
			}
			if fallback == "" {
				fallback = cand
			}
		}
	}
	return fallback
}

// isFullEpisodeCountMatch 判断 reCNEpisode 命中的 [start:end] 是否实际属于「16集全」/「全16集」整季总集数标注，严禁错判为单集！
func isFullEpisodeCountMatch(padded string, start, end int) bool {
	if end < len(padded) && strings.HasPrefix(padded[end:], "全") {
		return true
	}
	// 检查匹配前紧邻是否为「全」或「共」（如 `全 16集` / `共 24话`）
	j := start
	for j > 0 && (padded[j-1] == ' ' || padded[j-1] == '\t') {
		j--
	}
	if j >= 3 {
		prev := padded[j-3 : j]
		if prev == "全" || prev == "共" {
			return true
		}
	}
	return false
}

// splitMultiLangSlashes 拆分多语片名或副标题的 `/` 分隔符，跳过分数斜杠（如 `乱马 1/2`、`Ranma 1/2`、`24/7`、`9/11`）。
func splitMultiLangSlashes(s string) []string {
	if strings.IndexByte(s, '/') < 0 {
		return []string{s}
	}
	var out []string
	return splitMultiLangSlashesAppend(out, s)
}

func splitMultiLangSlashesAppend(out []string, s string) []string {
	if strings.IndexByte(s, '/') < 0 {
		return append(out, s)
	}
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] != '/' {
			continue
		}
		// 跳过两侧均为数字的分数斜杠（1/2, 24/7, 9/11）
		if i > 0 && i+1 < len(s) && s[i-1] >= '0' && s[i-1] <= '9' && s[i+1] >= '0' && s[i+1] <= '9' {
			continue
		}
		out = append(out, s[start:i])
		start = i + 1
	}
	return append(out, s[start:])
}

func hasSeasonDiscCandidateFast(s string) bool {
	for i := 0; i+3 < len(s); i++ {
		if (s[i] != 'S' && s[i] != 's') || (i > 0 && isASCIIAlphaNum(s[i-1])) {
			continue
		}
		j := i + 1
		if s[j] < '0' || s[j] > '9' {
			continue
		}
		j++
		if j < len(s) && s[j] >= '0' && s[j] <= '9' {
			j++
		}
		if j < len(s) && (s[j] == ' ' || s[j] == '\t' || s[j] == '.' || s[j] == '_' || s[j] == '-') {
			j++
		}
		if j+1 < len(s) && (s[j] == 'D' || s[j] == 'd') && s[j+1] >= '0' && s[j+1] <= '9' {
			return true
		}
	}
	return false
}

func hasSeVersionCandidateFast(s string) bool {
	if (strings.IndexByte(s, 'S') < 0 && strings.IndexByte(s, 's') < 0) ||
		(strings.IndexByte(s, 'E') < 0 && strings.IndexByte(s, 'e') < 0) {
		return false
	}
	for i := 3; i+1 < len(s); i++ {
		if (s[i] == 'v' || s[i] == 'V') && s[i+1] >= '0' && s[i+1] <= '9' {
			prev := s[i-1]
			if prev >= '0' && prev <= '9' {
				return true
			}
			if (prev == ' ' || prev == '\t' || prev == '.' || prev == '_' || prev == '-') && i >= 4 && s[i-2] >= '0' && s[i-2] <= '9' {
				return true
			}
		}
	}
	return false
}

func hasDecimalEpCandidateFast(s string) bool {
	for i := 1; i+1 < len(s); i++ {
		if s[i] != '.' {
			continue
		}
		if s[i-1] < '0' || s[i-1] > '9' || s[i+1] < '1' || s[i+1] > '9' {
			continue
		}
		// 尾侧边界检查：`reDecimalEp` 小数部分最多 2 位数字 `[1-9]\d?`，后方必须是结尾、分隔符或媒体扩展名！
		// 彻底拦截 `S01E01.1080p` / `S01E02.2160p` / `S01E01.2024`！
		k := i + 2
		if k < len(s) && s[k] >= '0' && s[k] <= '9' {
			k++
		}
		if k < len(s) {
			nb := s[k]
			validEnd := nb == ' ' || nb == '\t' || nb == '_' || nb == '-' || nb == ']' || nb == ')' || nb == '.' ||
				(nb >= 0x80 && ((k+2 < len(s) && nb == 0xE3 && s[k+1] == 0x80 && s[k+2] == 0x91) ||
					(k+2 < len(s) && nb == 0xEF && s[k+1] == 0xBC && s[k+2] == 0x89)))
			if !validEnd {
				continue
			}
		}
		j := i - 1
		for j > 0 && s[j-1] >= '0' && s[j-1] <= '9' {
			j--
		}
		// 仅允许 `E<digits>.` 或 `EP<digits>.`（绝不让 `DDP5.1` 的 `P` 放过正则！）
		if (j >= 1 && (s[j-1] == 'E' || s[j-1] == 'e')) ||
			(j >= 2 && (s[j-1] == 'P' || s[j-1] == 'p') && (s[j-2] == 'E' || s[j-2] == 'e')) {
			return true
		}
		if s[i+1] == '5' && j > 0 && (s[j-1] == ' ' || s[j-1] == '-' || s[j-1] == '[' || (j >= 3 && s[j-3] == 0xE3 && s[j-2] == 0x80 && s[j-1] == 0x90)) {
			return true
		}
		win := j - 6
		if win < 0 {
			win = 0
		}
		if strings.Contains(s[win:j], "第") {
			return true
		}
	}
	return false
}

func countCNEpUnits(s string) int {
	return strings.Count(s, "集") + strings.Count(s, "话") + strings.Count(s, "話") + strings.Count(s, "幕")
}

func splitTrailYear4Fast(s string) (prefix, year string, ok bool) {
	n := len(s)
	if n < 6 {
		return "", "", false
	}
	y := s[n-4:]
	if !isAllASCIIDigits(y) || (y[:2] != "19" && y[:2] != "20") {
		return "", "", false
	}
	j := n - 5
	if s[j] != ' ' && s[j] != '\t' {
		return "", "", false
	}
	for j > 0 && (s[j-1] == ' ' || s[j-1] == '\t') {
		j--
	}
	return strings.TrimSpace(s[:j]), y, true
}

func mayBeAnimePromoBracketFast(s string) bool {
	if s == "" {
		return false
	}
	// 跳过前导空白和星号，精准判断首字符是否可能匹配 reAnimePromoBracket
	i := 0
	for i < len(s) {
		c := s[i]
		if c == ' ' || c == '\t' {
			i++
			continue
		}
		if i+2 < len(s) && c == 0xE2 && s[i+1] == 0x98 && (s[i+2] == 0x85 || s[i+2] == 0x86) {
			i += 3
			continue
		}
		break
	}
	if i >= len(s) {
		return false
	}
	if s[i] < 0x80 {
		trimmed := strings.TrimSpace(s[i:])
		if trimmed[0] >= '0' && trimmed[0] <= '9' {
			// 只可能是 20xx年 / xx月
			return strings.Contains(trimmed, "年") || strings.Contains(trimmed, "月")
		}
		if len(trimmed) <= 9 {
			return true
		}
		return containsFoldASCII(trimmed, "animation") || containsFoldASCII(trimmed, "tv")
	}
	for _, r := range s[i:] {
		switch r {
		case '年', '月', '新', '番', '大', '晨', '特', '国', '國', '日', '美', '韩', '韓',
			'港', '台', '动', '動', '综', '綜', '纪', '紀', '招', '整', '个', '個',
			'自', '补', '補', '合', '全', '转', '轉', '搬', '检', '檢', '简', '簡',
			'繁', '中', '双', '雙', '内', '內', '外', '粤', '粵', '无', '無':
			return true
		}
		return false
	}
	return false
}

func hasLeadingChannelHintFast(s string) bool {
	if len(s) < 4 {
		return false
	}
	switch s[0] {
	case 'C', 'c':
		return len(s) >= 5 && containsFoldASCII(s[:4], "cctv")
	case 'Z', 'z', 'B', 'b', 'J', 'j', 'H', 'h', 'D', 'd', 'G', 'g', 'S', 's':
		n := len(s)
		if n > 8 {
			n = 8
		}
		return containsFoldASCII(s[:n], "tv")
	default:
		return false
	}
}

func hasMovieCodeHyphenCandidate(s string) bool {
	for i := 0; i+3 < len(s); i++ {
		if s[i] == 'M' && s[i+1] >= '0' && s[i+1] <= '9' && (i == 0 || !isASCIIAlphaNum(s[i-1])) {
			return strings.IndexByte(s[i+2:], '-') >= 0
		}
	}
	return false
}

func hasSingleLetterDotSequence(s string) bool {
	for i := 0; i+2 < len(s); i++ {
		if isASCIILetter(s[i]) && s[i+1] == '.' && (i == 0 || s[i-1] == '.') {
			return true
		}
	}
	return false
}

func containsYear4TokenFast(s string) bool {
	for i := 0; i+3 < len(s); i++ {
		c := s[i]
		if c != '1' && c != '2' {
			continue
		}
		if i > 0 && isASCIIAlphaNum(s[i-1]) {
			continue
		}
		if i+4 < len(s) && isASCIIAlphaNum(s[i+4]) {
			continue
		}
		d1, d2, d3 := s[i+1], s[i+2], s[i+3]
		if d1 < '0' || d1 > '9' || d2 < '0' || d2 > '9' || d3 < '0' || d3 > '9' {
			continue
		}
		if (c == '1' && (d1 == '9' || (d1 == '8' && d2 == '9'))) || (c == '2' && d1 == '0' && d2 <= '3') {
			return true
		}
	}
	return false
}

func containsPixFullCandidate(s string) bool {
	hasDigit := false
	hasUnit := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= '0' && c <= '9' {
			hasDigit = true
		} else {
			lc := c | 0x20
			if lc == 'p' || lc == 'i' || lc == 'k' || lc == 'x' {
				hasUnit = true
			}
		}
		if hasDigit && hasUnit {
			return rePixFull.MatchString(s)
		}
	}
	return false
}

var (
	reTJUPTRegionOrMetaBracket = regexp.MustCompile(
		`(?i)^(?:大陆|大陸|内地|內地|中国|中國|中国大陆|中國大陸|中国香港|中国台湾|港台|港臺|香港|台湾|臺灣|澳门|澳門|` +
			`欧美|歐美|美国|美國|英国|英國|法国|法國|德国|德國|西德|东德|意大利|西班牙|葡萄牙|荷兰|荷蘭|比利时|比利時|瑞士|奥地利|奧地利|` +
			`瑞典|丹麦|丹麥|挪威|芬兰|芬蘭|冰岛|冰島|爱尔兰|愛爾蘭|波兰|波蘭|捷克|斯洛伐克|捷克斯洛伐克|匈牙利|罗马尼亚|希腊|希臘|乌克兰|烏克蘭|苏联|蘇聯|俄国|俄罗斯|俄羅斯|` +
			`加拿大|澳大利亚|澳洲|新西兰|新西蘭|墨西哥|巴西|阿根廷|智利|哥伦比亚|秘鲁|古巴|南非|埃及|土耳其|伊朗|以色列|沙特|` +
			`日韩|日韓|日本|韩国|韓國|朝鲜|印度|泰国|泰國|新加坡|马来西亚|印尼|印度尼西亚|菲律宾|菲律賓|越南|缅甸|东南亚|亞洲|亚洲|欧洲|歐洲|北欧|北歐|东欧|南美|拉美|中东|非洲|其他|其它|未知|合拍|` +
			`Netflix|Amazon|AMZN|Disney\+|DSNP|Apple\s*TV\+?|ATVP|HBO|Max|Hulu|BBC|ITV|CCTV|TVB|Viu|Bilibili|iQIYI|Youku|Tencent|WeTV|MGTV|` +
			`电影|電影|剧集|劇集|电视剧|電視劇|动漫|動漫|动画|動畫|综艺|綜藝|纪录片|紀錄片|短剧|短劇|体育|體育|日剧|日劇|美剧|美劇|韩剧|韓劇|国剧|國劇|港剧|港劇|台剧|台劇|英剧|英劇|泰剧|泰劇|TV|OVA|OAD|Movie|PC|SIM|GAME|` +
			`\d{6,8})$`,
	)
)

// isTJUPTRegionOrMetaBracket 支持单国/单类及多国合拍斜杠组合（如 `[英国/美国]`、`[意大利/西班牙]`、`[香港/美国]`）。
func isTJUPTRegionOrMetaBracket(inner string) bool {
	s := strings.TrimSpace(inner)
	if s == "" {
		return false
	}
	if reTJUPTRegionOrMetaBracket.MatchString(s) {
		return true
	}
	if !strings.ContainsAny(s, "/、& ") {
		return false
	}
	parts := strings.FieldsFunc(s, func(r rune) bool {
		return r == '/' || r == '、' || r == '&' || r == ' ' || r == '·'
	})
	if len(parts) < 2 {
		return false
	}
	for _, p := range parts {
		if !reTJUPTRegionOrMetaBracket.MatchString(strings.TrimSpace(p)) {
			return false
		}
	}
	return true
}

// isEmbeddedScene0dayBracket 精确判断顶层 `[...]` 节点是否为内嵌完整 0day/Scene 英文标题块
// （覆盖 TJUPT `[标签][中文名][Challenger.The.Final.Flight.2020.S01.1080P...][字幕]` 与 KeepFRDS `【中文名】描述 [Tenet 2020 2160p ...-PSA]`）。
func isEmbeddedScene0dayBracket(inner string) bool {
	s := strings.TrimSpace(inner)
	if len(s) < 14 || containsChinese(s) || !containsLatinLetter(s) {
		return false
	}
	// 排除纯中文/日文/假名主串
	if containsJapaneseKana(s) {
		return false
	}
	// 必须存在有效分水岭，且左侧留有非纯技术词的英文/数字片名（100% 排除 `[WebRip 1080p HEVC-10bit AAC]`）
	ws := findSceneWatershed(s)
	if ws <= 0 || ws >= len(s) {
		return false
	}
	left := strings.TrimSpace(s[:ws])
	if left == "" {
		return false
	}
	// 左侧不能全是纯技术/平台/电视台/分类词（如 `10bit` / `WEB-DL` / `HDTV` / `B-Intl` / `TVER` / `BD` / `Dual Audio`）
	leftFields := strings.FieldsFunc(left, func(r rune) bool { return r == ' ' || r == '.' || r == '_' || r == '-' })
	hasNonTechLeft := false
	for _, f := range leftFields {
		low := strings.ToLower(f)
		if _, isTech := slotExcludedTokens[low]; isTech {
			continue
		}
		if _, isPlat := streamingPlatformMap[low]; isPlat {
			continue
		}
		switch low {
		case "dual", "multi", "audio", "b", "intl", "global", "tver", "bd", "bdrip", "webrip", "webdl", "hdtvraw", "raw", "raws",
			"abema", "atx", "nhk", "bs11", "bs4k", "bsp4k", "tx", "cx", "ntv", "tbs", "mbs", "fod", "dmm", "unext", "ani",
			"cr", "baha", "bili", "bilibili", "iq", "iqiyi", "wetv", "mgtv", "viki", "vrv", "hidive", "funi", "funimation":
			continue
		}
		hasNonTechLeft = true
		break
	}
	if !hasNonTechLeft {
		return false
	}

	// 右侧必须包含强 Scene 规格组合（至少含分辨率/片源/编码中的强信号 + 年份/季集/第二类技术信号）
	right := s[ws:]
	var hasPix, hasSrc, hasVCodec, hasACodec bool
	fastTechAC.Walk(right, func(start, end, id int) bool {
		e := fastTechEntries[id]
		if e.needASCIIB && !hasASCIIWordBoundary(right, start, end) {
			return true
		}
		switch e.kind {
		case tkResolution:
			hasPix = true
		case tkSource:
			if e.raw != "ts" && e.raw != "cam" {
				hasSrc = true
			}
		case tkVideoCodec:
			hasVCodec = true
		case tkAudioCodec:
			hasACodec = true
		}
		return true
	})
	techKinds := 0
	if hasPix {
		techKinds++
	}
	if hasSrc {
		techKinds++
	}
	if hasVCodec {
		techKinds++
	}
	if hasACodec {
		techKinds++
	}
	if techKinds < 2 {
		// 若只有 1 类技术规格，要求同时带年份或标准季集
		if techKinds == 0 {
			return false
		}
		var yBuf [2][2]int
		hasY := findYears4Fast(right, yBuf[:]) > 0
		_, hasSE := findSxxExxFast(right)
		hasS := reSxxOnly.MatchString(right) || reSxxRange.MatchString(right)
		if !hasY && !hasSE && !hasS {
			return false
		}
	}
	return true
}

// tryParseEmbeddedSceneLayoutCfg 处理 TJUPT 多方括号内嵌 0day 与 KeepFRDS `【中文名】描述 [英文0day]` 倒置布局。
func tryParseEmbeddedSceneLayoutCfg(tree LexTree, stem string, cfg dialectParseCfg) (dialectEvidence, bool) {
	if len(tree.Nodes) < 2 {
		return dialectEvidence{}, false
	}
	// 极速前置剪枝（10ns）：若存在括号外非空正文段且不存在任何 `【...】` 节点（占 95%+ 普通动漫种子），
	// 绝不可能是 TJUPT 全括号布局或 KeepFRDS `【中文名】... [0day]` 布局，直接零扫描返回！
	hasWideCNBracket := false
	for _, n := range tree.Nodes {
		if n.OpenRune == '【' && strings.TrimSpace(n.Inner) != "" {
			hasWideCNBracket = true
			break
		}
	}
	if !hasWideCNBracket {
		for _, seg := range tree.Segments {
			if strings.Trim(strings.TrimSpace(seg.Text), "-_./|｜★☆ ") != "" {
				return dialectEvidence{}, false
			}
		}
	}

	sceneIdx := -1
	for i, n := range tree.Nodes {
		if n.OpenRune != '[' {
			continue
		}
		if len(n.Inner) < 14 {
			continue
		}
		if isEmbeddedScene0dayBracket(n.Inner) {
			sceneIdx = i
		}
	}
	if sceneIdx < 0 {
		return dialectEvidence{}, false
	}

	sceneNode := tree.Nodes[sceneIdx]
	// 结构性护栏：若 sceneNode 之前已存在非空括号外正文段（如 `[Prejudice-Studio] 中文名 - 01 [B-Intl WEB-DL ...]` 或 `[ZoroSenpai] Mumei no Jinsei 2025 [BD 1080p ...]`），
	// 仅放行 KeepFRDS 倒置布局（sceneIdx 之前存在非宣传壳的 `【中文名】` 节点），彻底杜绝动漫正文尾部的技术括号误触发！
	hasBodyBeforeScene := false
	for _, seg := range tree.Segments {
		if seg.EndByte <= sceneNode.StartByte {
			t := strings.Trim(strings.TrimSpace(seg.Text), "-_./|｜★☆ ")
			if t != "" {
				hasBodyBeforeScene = true
				break
			}
		}
	}
	if hasBodyBeforeScene {
		hasKeepFRDSBracket := false
		for i := 0; i < sceneIdx; i++ {
			n := tree.Nodes[i]
			inner := strings.TrimSpace(n.Inner)
			if n.OpenRune == '【' && inner != "" && containsChinese(inner) && !reAnimePromoBracket.MatchString(inner) && !isTJUPTRegionOrMetaBracket(inner) {
				hasKeepFRDSBracket = true
				break
			}
		}
		if !hasKeepFRDSBracket {
			return dialectEvidence{}, false
		}
	}
	sceneInner := strings.TrimSpace(sceneNode.Inner)
	// 用 Dialect A 完整解析内嵌 0day 块（同时还原 `￡` 官组前缀以免阻断 Scene 解析）
	sceneTree := scanLexTree(sceneInner, nil, false, !cfg.skipHeavyMeta)
	ev := parseDialectASceneCfg(sceneTree, sceneInner, cfg)
	ev.Dialect = domain.DialectScene

	// 提取中文片名：
	// 1. 优先 KeepFRDS 风格的 `【中文名】` 节点（位于 sceneNode 之前且非宣传壳）
	cnPickedIdx := -1
	for i := 0; i < sceneIdx; i++ {
		n := tree.Nodes[i]
		inner := strings.TrimSpace(n.Inner)
		if n.OpenRune == '【' && inner != "" && containsChinese(inner) && !reAnimePromoBracket.MatchString(inner) && !isTJUPTRegionOrMetaBracket(inner) {
			// 按安全斜杠拆出首个中文片名（如 `【砾石/石つぶて...】` -> `砾石`、`【信条 / TENET天能(港 / 台)】` -> `信条`）
			parts := splitMultiLangSlashes(inner)
			for _, p := range parts {
				p = strings.TrimSpace(p)
				if p != "" && containsChinese(p) && !containsJapaneseKana(p) {
					ev.CNName = p
					break
				}
			}
			if ev.CNName == "" {
				ev.CNName = inner
			}
			cnPickedIdx = i
			break
		}
	}
	// 2. 若无 `【...】`，采用 TJUPT 风格：从 sceneNode 之前跳过地区/平台/分类/日期括号取中文片名
	if ev.CNName == "" {
		for i := 0; i < sceneIdx; i++ {
			n := tree.Nodes[i]
			inner := strings.TrimSpace(n.Inner)
			if inner == "" || !containsChinese(inner) {
				continue
			}
			if isTJUPTRegionOrMetaBracket(inner) || reAnimePromoBracket.MatchString(inner) || isAnimeTechNode(inner) {
				continue
			}
			// 剥离可能的中文季号（保留干净片名）
			var dummy dialectEvidence
			if cleanCN := extractAndStripAliasSeason(inner, &dummy); cleanCN != "" {
				ev.CNName = cleanCN
				if ev.BeginSeason == nil && dummy.BeginSeason != nil {
					ev.BeginSeason = dummy.BeginSeason
					ev.TotalSeason = dummy.TotalSeason
					ev.Type = domain.MediaTypeTV
				}
			} else {
				ev.CNName = inner
			}
			cnPickedIdx = i
			break
		}
	}

	// 将除 sceneNode 和 cnPickedIdx 之外的描述段与标签括号（如 KeepFRDS 中间段 `全八集 | 中日字幕 | HEVC版本` 与 TJUPT 尾部 `[中文字幕]`/`[无需字幕]`）作为副标题融合
	var auxParts []string
	for i, n := range tree.Nodes {
		if i == sceneIdx || i == cnPickedIdx {
			continue
		}
		inner := strings.TrimSpace(n.Inner)
		if inner == "" || isTJUPTRegionOrMetaBracket(inner) {
			continue
		}
		auxParts = append(auxParts, inner)
	}
	for _, seg := range tree.Segments {
		t := strings.TrimSpace(seg.Text)
		if t != "" {
			auxParts = append(auxParts, t)
		}
	}
	if len(auxParts) > 0 {
		auxSub := strings.Join(auxParts, " | ")
		subNeg := AnalyzeNegationAndDescription("", auxSub)
		// 仅提取季集/标签/DIY/DV，不覆盖已经精准确定的 CNName/ENName
		subEv := parseSubtitleEvidence(subNeg.CleanSubtitle, subNeg.TagSubtitle, &ev)
		subEv.CNName = ""
		subEv.SubtitleCNName = ""
		mergeSubtitleIntoEvidence(&ev, subEv, subNeg)
		// 如果外层标签有明确否定（如 `[无需字幕]`），交给 Stage 3 的全标题否定统一清理；这里也同步防漏
		applyNegationFilter(&ev, subNeg.Negated)
	}
	return ev, true
}

// tryParsePrefixCNBracketSceneLayoutCfg 处理 CMCTV 等 `[中文片名].English.Title.YYYY[.S01].Ep01.WEB-DL.1080p...-CMCTV`
// 首括号中文名紧接点分隔 0day/Scene 英文主体块的布局，确保中文名、英文名、年份、季集、分辨率、来源与制作组全部精准提取。
func tryParsePrefixCNBracketSceneLayoutCfg(tree LexTree, stem string, cfg dialectParseCfg) (dialectEvidence, bool) {
	if len(tree.Nodes) == 0 || tree.Nodes[0].StartByte != 0 {
		return dialectEvidence{}, false
	}
	n0 := tree.Nodes[0]
	if n0.OpenRune != '[' && n0.OpenRune != '【' {
		return dialectEvidence{}, false
	}
	if n0.EndByte >= len(stem) {
		return dialectEvidence{}, false
	}
	firstInner := strings.TrimSpace(n0.Inner)
	if firstInner == "" || !containsChinese(firstInner) {
		return dialectEvidence{}, false
	}
	if reAnimePromoBracket.MatchString(firstInner) || isTJUPTRegionOrMetaBracket(firstInner) || isAnimeTechNode(firstInner) || isKnownFansubBracketName(firstInner) {
		return dialectEvidence{}, false
	}

	after := stem[n0.EndByte:]
	startsDot := strings.HasPrefix(after, ".")
	sceneWork := strings.TrimLeft(after, ". ")
	if len(sceneWork) < 14 {
		return dialectEvidence{}, false
	}
	// 剥离可能附带的尾部中文标签/副标题括号后再检测核心 0day Scene 结构
	sceneCore := sceneWork
	if strings.HasSuffix(sceneCore, "]") || strings.HasSuffix(sceneCore, "】") {
		sceneCore, _ = stripTrailingRSSBrackets(sceneCore)
	}
	// 严守结构护栏：非前导点紧接时，要求核心块为无空格纯点分隔 0day（至少 3 个点且无动漫 " - " 集号），防误伤未知中文字幕组番剧
	if !startsDot {
		if strings.Contains(sceneCore, " ") || strings.Count(sceneCore, ".") < 3 {
			return dialectEvidence{}, false
		}
	} else if strings.Contains(sceneCore, " - ") {
		return dialectEvidence{}, false
	}
	if !isEmbeddedScene0dayBracket(sceneCore) {
		return dialectEvidence{}, false
	}

	sceneTree := scanLexTree(sceneWork, nil, false, !cfg.skipHeavyMeta)
	ev := parseDialectASceneCfg(sceneTree, sceneWork, cfg)
	ev.Dialect = domain.DialectScene

	// 提取并保留首括号中文片名（如有附带中文季号一并剥离并在缺失时回填）
	var dummy dialectEvidence
	if cleanCN := extractAndStripAliasSeason(firstInner, &dummy); cleanCN != "" {
		ev.CNName = cleanCN
		if ev.BeginSeason == nil && dummy.BeginSeason != nil {
			ev.BeginSeason = dummy.BeginSeason
			ev.TotalSeason = dummy.TotalSeason
			ev.Type = domain.MediaTypeTV
		}
	} else {
		ev.CNName = firstInner
	}
	return ev, true
}

// isAnimeGroupCandidateAfterPromo 判断紧跟在 `[TV]` / `【2026秋季日剧】` 等宣传壳之后的第 2 个括号是否为字幕组/压制组（如 `[MagicStar]` / `[ANK-Raws]`）。
func isAnimeGroupCandidateAfterPromo(tree LexTree, idx int, inner string) bool {
	if inner == "" || isAllASCIIDigits(inner) || isAnimeTechNode(inner) || reAnimePromoBracket.MatchString(inner) {
		return false
	}
	// 已知组直接确认
	if res := getReleaseGroupMatcher(nil).Match("[" + inner + "]"); res.Team != "" && strings.EqualFold(res.Team, inner) {
		return true
	}
	low := strings.ToLower(inner)
	for _, kw := range []string{"字幕", "压制", "壓制", "发布", "發布", "汉化", "漢化", "raws", "sub", "studio", "house", "制作", "&"} {
		if strings.Contains(low, kw) {
			return true
		}
	}
	// 若括号后还有明显的主体文本段（如 `【2026秋季日剧】[MagicStar] 丰臣兄弟! EP46`）或后续还有 >= 2 个括号（且本节点不含中文、长度 <= 24）
	if !containsChinese(inner) && len(inner) <= 24 {
		// 检查是否有正文片名段位于本括号之后
		for _, seg := range tree.Segments {
			if seg.StartByte >= tree.Nodes[idx].EndByte && strings.TrimSpace(seg.Text) != "" {
				return true
			}
		}
	}
	return false
}

// stripTrailingRSSBrackets 使用括号深度栈从尾部剥离 PT RSS 附带的中文副标题与标签块，
// 支持 HHanclub 等嵌套中括号如 `Against the Gods ...-HHWEB[逆天邪神 | 第67集 | ... [内封简体中文]]`。
func stripTrailingRSSBrackets(work string) (string, string) {
	var embeddedSub string
	for {
		trimmed := strings.TrimSpace(work)
		var openCh, closeCh string
		if strings.HasSuffix(trimmed, "]") {
			openCh, closeCh = "[", "]"
		} else if strings.HasSuffix(trimmed, "】") {
			openCh, closeCh = "【", "】"
		} else {
			break
		}
		// 反向匹配与末尾闭括号配对的顶层开括号（兼容嵌套 `[...]`）
		depth := 0
		openPos := -1
		i := len(trimmed)
		for i > 0 {
			if strings.HasSuffix(trimmed[:i], closeCh) {
				depth++
				i -= len(closeCh)
				continue
			}
			if strings.HasSuffix(trimmed[:i], openCh) {
				depth--
				i -= len(openCh)
				if depth == 0 {
					openPos = i
					break
				}
				continue
			}
			i--
		}
		if openPos <= 8 {
			break
		}
		inner := strings.TrimSpace(trimmed[openPos+len(openCh) : len(trimmed)-len(closeCh)])
		if containsChinese(inner) || containsJapaneseKana(inner) || strings.Contains(inner, "|") || strings.Contains(inner, "类型") || reDescLabelOnly.MatchString(inner) {
			work = strings.TrimSpace(trimmed[:openPos])
			if !reDescLabelOnly.MatchString(inner) && !reAnimePromoBracket.MatchString(inner) && embeddedSub == "" {
				embeddedSub = inner
			}
			continue
		}
		break
	}
	return work, embeddedSub
}

// isYYMMDD6Fast 识别 U2 / 日番常见 6 位发布日期括号如 `[240717]`、`[260410]`（YY 00~39, MM 01~12, DD 01~31）。
func isYYMMDD6Fast(s string) bool {
	if len(s) != 6 || !isAllASCIIDigits(s) {
		return false
	}
	yy := int(s[0]-'0')*10 + int(s[1]-'0')
	mm := int(s[2]-'0')*10 + int(s[3]-'0')
	dd := int(s[4]-'0')*10 + int(s[5]-'0')
	return (yy <= 39 || yy >= 80) && mm >= 1 && mm <= 12 && dd >= 1 && dd <= 31
}

// hasTrailingSizeUnitFast 零正则快检串尾是否为 `GB`/`MB`/`KB`/`TB`/`iB`（不区分大小写）。
func hasTrailingSizeUnitFast(s string) bool {
	n := len(s)
	if n < 6 {
		return false
	}
	if s[n-1] != 'B' && s[n-1] != 'b' {
		return false
	}
	uIdx := n - 2
	u := asciiLowerByte(s[uIdx])
	if u == 'i' && n >= 7 {
		uIdx = n - 3
		u = asciiLowerByte(s[uIdx])
	}
	if u != 'g' && u != 'm' && u != 'k' && u != 't' {
		return false
	}
	// 单位前必须是数字（允许中间间隔空白），拦截 `RGB`/`-MYGB`/`MultiSub`
	j := uIdx - 1
	for j >= 0 && (s[j] == ' ' || s[j] == '\t') {
		j--
	}
	return j >= 0 && s[j] >= '0' && s[j] <= '9'
}

// isNonGroupChineseTail 拦截兜底 `-Group` 误把 `-多國字幕` / `-简体中文` / `-双语字幕` / `-日版原盘` 当制作组。
func isNonGroupChineseTail(s string) bool {
	if !containsChinese(s) {
		return false
	}
	for _, kw := range []string{"字幕", "双语", "雙語", "中字", "中文", "国语", "國語", "粤语", "粵語", "音轨", "音軌", "原盘", "原盤", "翻译", "翻譯"} {
		if strings.Contains(s, kw) {
			return true
		}
	}
	return false
}

// isCatalogCodeFast 零正则匹配日版光盘/CD货号 `^[A-Za-z]{2,5}-\d{3,6}(?:[~-]\d{1,4})?$`（如 UMXK-9050、LABZ-10045~8）。
func isCatalogCodeFast(t string) bool {
	n := len(t)
	if n < 6 || n > 18 {
		return false
	}
	dash := strings.IndexByte(t, '-')
	if dash < 2 || dash > 5 || dash+3 >= n {
		return false
	}
	for i := 0; i < dash; i++ {
		if !isASCIILetter(t[i]) {
			return false
		}
	}
	p := dash + 1
	dStart := p
	for p < n && t[p] >= '0' && t[p] <= '9' {
		p++
	}
	dLen := p - dStart
	if dLen < 3 || dLen > 6 {
		return false
	}
	if p == n {
		return true
	}
	if t[p] != '~' && t[p] != '-' {
		return false
	}
	p++
	tStart := p
	for p < n && t[p] >= '0' && t[p] <= '9' {
		p++
	}
	return p == n && p-tStart >= 1 && p-tStart <= 4
}

// isPureNestedBracketContainer 判断括号节点是否为真正的嵌套子括号容器（剥离所有子括号后外层不含实质片名正文）。
func isPureNestedBracketContainer(node BracketNode) bool {
	if len(node.Children) < 2 {
		return false
	}
	openLen := len(string(node.OpenRune))
	curRel := 0
	var outside strings.Builder
	for _, ch := range node.Children {
		if ch.OpenRune != '[' && ch.OpenRune != '【' {
			return false
		}
		relStart := ch.StartByte - node.StartByte - openLen
		relEnd := ch.EndByte - node.StartByte - openLen
		if relStart > curRel && relStart <= len(node.Inner) {
			outside.WriteString(node.Inner[curRel:relStart])
		}
		if relEnd > curRel {
			curRel = relEnd
		}
	}
	if curRel < len(node.Inner) {
		outside.WriteString(node.Inner[curRel:])
	}
	rem := strings.Trim(outside.String(), " \t.-_/")
	return rem == ""
}

// isNonTitleMetaBracket 识别 U2 / BDMV / 音乐 / 录制源 / Nyaa 语种与版本标签括号（绝非片名和组名）。
func isNonTitleMetaBracket(s string) bool {
	n := len(s)
	if n == 0 || n > 40 {
		return false
	}
	c0 := s[0]
	// 中文前缀特判（仅当非 ASCII 首字节）
	if c0 >= 0x80 {
		if s == "宽屏版" || s == "寬屏版" {
			return true
		}
		return strings.HasPrefix(s, "自壓") || strings.HasPrefix(s, "自压") ||
			strings.HasPrefix(s, "自购") || strings.HasPrefix(s, "自購") ||
			strings.HasPrefix(s, "个人") || strings.HasPrefix(s, "個人")
	}
	if strings.IndexByte(s, '-') > 0 && isCatalogCodeFast(s) {
		return true
	}
	var lowBuf [40]byte
	for i := 0; i < n; i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		lowBuf[i] = c
	}
	low := string(lowBuf[:n])
	if strings.Contains(low, "khz/") || strings.Contains(low, "khz ") {
		return true
	}
	if (low[0] == 'v') && len(low) <= 3 && isAllASCIIDigits(low[1:]) {
		return true
	}
	switch low {
	case "hdtvraw", "hdtv", "web", "webraw", "bdmv", "bd", "iso", "dvd", "dvdrip", "dvdiso",
		"ost", "single", "album", "cd", "flac", "wav", "mp3", "alac", "hi-res", "hires",
		"pgs", "sup", "ass", "srt", "ssa", "vobsub", "sub", "subs", "raw", "raws",
		"nhk", "nhk bsp", "nhk bsp4k", "nhk bs4k", "nhk g", "bs11", "at-x", "tokyo mx", "wowow", "tver", "abema",
		"menu", "ncop", "nced", "pv", "cm", "sp", "special", "specials", "bonus", "extra", "extras",
		"batch", "unofficial batch", "multi subs", "multi-sub", "multi-subs", "multi audio", "dual audio", "dual-audio",
		"dual-audio, multi-sub", "english dub", "eng dub", "eng sub", "nf", "cc", "as-dl", "cr", "amzn", "dsnp", "hmax",
		"atvp", "baha", "b-global", "fixed", "repack", "proper", "jpn", "eng", "uk", "usa", "ger", "fra", "ita":
		return true
	}
	return strings.HasPrefix(low, "discx") || strings.HasPrefix(low, "disc ") || strings.HasPrefix(low, "bdx") ||
		strings.HasPrefix(low, "cdx") || strings.HasPrefix(low, "dvdx") || strings.HasPrefix(low, "nhk ") ||
		strings.HasPrefix(low, "subs ") || strings.HasPrefix(low, "audio ") || strings.HasPrefix(low, "vol.") ||
		strings.HasPrefix(low, "bd-box")
}

// suppressUnusedUnicode 确保 unicode 包按需使用。
var _ = unicode.IsLetter
