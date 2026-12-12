package indexer

import (
	"net/url"
	"regexp"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// 影视/视频/剧集特征正则：命中任意一项即禁止按纯音频短路，避免误杀含 FLAC 音轨的影视与动漫资源（对齐原版 Neo 铁律）。
var reVideoMediaHint = regexp.MustCompile(
	`(?i)(?:^|[^A-Za-z0-9])(?:` +
		`2160[pi]|1080[pi]|720[pi]|576[pi]|480[pi]|4K|8K|UHD|UltraHD|` +
		`x2160|x1080|x720|3840x2160|1920x1080|1280x720|` +
		`x264|x265|H\.?264|H\.?265|HEVC|AVC|AV1|VC-?1|VP9|XviD|DivX|MPEG-?2|` +
		`Ma10p|Hi10P|10bit|8bit|HDR10\+?|HDR|Dolby[\s.]*Vision|DoVi|HLG|` +
		`Blu-?Ray|WEB-?DL|WEB-?Rip|HDTV|REMUX|BDRip|DVDRip|TVRip|BDMV|BDISO|DVDISO|MiniBD|HDRip|` +
		`S\d{1,2}E\d{1,4}|S0\d|E0\d|EP\d{1,4}|` +
		`OVA|OAD|MKV|MP4|AVI|M2TS|WMV|MOV|` +
		`Movie|TV[\s._-]*Series|Anime` +
		`)(?:$|[^A-Za-z0-9])|` +
		`第\s*\d+\s*[集话話季期部]|全\s*\d+\s*[集话話]|` +
		`电影|電影|剧集|劇集|电视剧|電視劇|动漫|動漫|动画|動畫|番剧|番劇|` +
		`纪录片|紀錄片|综艺|綜藝|剧场版|劇場版|字幕组|字幕組|压制|壓制|` +
		`简繁|簡繁|内封|內封|中字|双语字幕|雙語字幕`,
)

// 明确的纯音频/无损音乐/原声带/有声读物/电子书/漫画/游戏特征正则（仅在完全不含视频特征时参与判定）。
var reNonVideoHint = regexp.MustCompile(
	`(?i)(?:^|[^A-Za-z0-9])(?:` +
		`FLAC|APE|WAV|WavPack|DSD(?:64|128|256|512)?|DFF|DSF|SACD|ALAC|TAK|TTA|MQA|` +
		`MP3|OGG|M4A|M4B|320Kbps|128Kbps|V0|CBR|VBR|` +
		`Hi-?Res|24bit[\s/_-]*\d{2,3}(?:\.\d)?kHz|16bit[\s/_-]*44\.1kHz|` +
		`(?:CD|WEB|Vinyl)[\s._-]*FLAC|LOG\+CUE|CUE|` +
		`Soundtrack|OST|Original[\s._-]*(?:Motion[\s._-]*Picture[\s._-]*)?Score|Audiobook|` +
		`EPUB|MOBI|AZW3|PDF|CBZ|CBR|Kindle` +
		`)(?:$|[^A-Za-z0-9])|` +
		`分轨|分軌|整轨|整軌|无损音乐|無損音樂|无损专辑|無損專輯|` +
		`原抓|抓轨|抓軌|黑胶|黑膠|母带|母帶|` +
		`有声读物|有聲讀物|有声书|有聲書|有声小说|有聲小說|广播剧|廣播劇|评书|評書|` +
		`原声大碟|原聲大碟|原声带|原聲帶|电影原声|電影原聲|电视原声|電視原聲|影视原声|影視原聲|配乐集|配樂集|` +
		`电子书|電子書|漫画单行本|漫畫單行本|单行本|單行本|设定集|設定集|画集|畫集|写真集|寫真集`,
)

// 明确非视频站点分类名匹配正则。
var reNonVideoCategory = regexp.MustCompile(
	`(?i)(?:^|[^A-Za-z0-9])(?:music|audio|lossless|flac|mp3|soundtrack|ost|audiobook|ebook|book|comic|manga|game|software|app|magazine|photo)(?:$|[^A-Za-z0-9])|` +
		`音乐|音樂|无损|無損|音频|音頻|有声|有聲|电子书|電子書|书籍|書籍|资料|資料|漫画|漫畫|游戏|遊戲|软件|軟件|写真|寫真|学习|學習`,
)

// 已知纯音乐站规范域名集合（仅作无视频特征时的保守兜底）。
var pureMusicSiteDomains = map[string]struct{}{
	"open.cd":         {},
	"dicmusic.com":    {},
	"redacted.sh":     {},
	"redacted.ch":     {},
	"orpheus.network": {},
}

// 明确剧集特征正则（用于阻止剧集/番剧/综艺种子混入电影搜索与电影订阅）。
var reMovieRejectSeriesHint = regexp.MustCompile(
	`(?i)(?:^|[^A-Za-z0-9])(?:` +
		`S\d{1,2}E\d{1,4}|S\d{1,2}|Season[\s._-]*\d{1,2}|EP\d{1,4}|TVRip|HDTVRip` +
		`)(?:$|[^A-Za-z0-9])|` +
		`全\s*\d+\s*[集话話期]|第\s*(?:\d+|[一二三四五六七八九十百]+)\s*[季集话話期]|` +
		`更新至\s*(?:第\s*)?\d+\s*[集话話期]|连载中|連載中`,
)

var reTVCategoryHint = regexp.MustCompile(
	`(?i)(?:^|[^A-Za-z0-9])(?:tv|tv[\s._-]*series|series|drama|episode|episodes|show|shows)(?:$|[^A-Za-z0-9])|` +
		`电视剧|電視劇|剧集|劇集|连续剧|連續劇|美剧|美劇|日剧|日劇|韩剧|韓劇|港剧|港劇|台剧|台劇|陆剧|陸劇|综艺|綜藝`,
)

var reMovieCategoryHint = regexp.MustCompile(
	`(?i)(?:^|[^A-Za-z0-9])(?:movie|movies|film|films|cinema)(?:$|[^A-Za-z0-9])|` +
		`电影|電影|剧场版|劇場版`,
)

// IsNonVideoTorrent 保守判定种子是否属于纯音频/有声读物/原声大碟/电子书/漫画/软件等非影视资源。
// 遵循原版 Neo「宁可放行、绝不误杀」原则：只要包含任意明确影视/视频/剧集特征，一律返回 false（保住含 FLAC 音轨的 BDRip/Remux）。
func IsNonVideoTorrent(title, subtitle, siteDomain, category string) bool {
	titleText := strings.TrimSpace(title)
	subtitleText := strings.TrimSpace(subtitle)
	rawCat := strings.TrimSpace(category)
	if titleText == "" && subtitleText == "" {
		return false
	}
	combined := strings.TrimSpace(titleText + " " + subtitleText)
	if reVideoMediaHint.MatchString(combined) {
		return false
	}
	// 无任何视频特征时，优先拦截主副标题明确的纯音频/有声读物/原声大碟/电子书特征（即使站点错归类或未归类也能拦截）
	if reNonVideoHint.MatchString(combined) {
		return true
	}
	if rawCat != "" && reNonVideoCategory.MatchString(rawCat) {
		return true
	}
	if d := normalizeSiteDomainForFilter(siteDomain); d != "" {
		if _, ok := pureMusicSiteDomains[d]; ok {
			return true
		}
	}
	return false
}

// IsSeriesTorrentForMovie 判定种子是否明显属于剧集/番剧/连续剧（严禁混入电影搜索与电影订阅）。
func IsSeriesTorrentForMovie(tor domain.TorrentInfo, parsed *domain.ParsedMedia) bool {
	if parsed != nil {
		if parsed.Type == domain.MediaTypeTV {
			return true
		}
		if (parsed.BeginSeason != nil && *parsed.BeginSeason > 0) ||
			(parsed.EndSeason != nil && *parsed.EndSeason > 0) ||
			parsed.TotalSeason > 0 {
			return true
		}
		if len(parsed.EpisodeList) > 0 ||
			parsed.BeginEpisode != nil ||
			parsed.EndEpisode != nil ||
			parsed.TotalEpisode > 0 ||
			strings.TrimSpace(parsed.SeasonEpisode) != "" {
			return true
		}
		if strings.EqualFold(strings.TrimSpace(parsed.ResourceType), "TVRip") {
			return true
		}
	}
	// 站点分类明确标注为剧集/电视剧且不含电影字样
	cat := strings.TrimSpace(tor.Category)
	if cat != "" && reTVCategoryHint.MatchString(cat) && !reMovieCategoryHint.MatchString(cat) {
		return true
	}
	if reMovieRejectSeriesHint.MatchString(tor.Title) {
		return true
	}
	// 副标题头部（截断在 `|` 之前，避开演员作品表简介）出现「全18集 / 第01集 / 更新至第5集 / 第一季」时同样认定为剧集
	if descHead := subtitleHeadForSeriesCheck(tor.Description); descHead != "" && reMovieRejectSeriesHint.MatchString(descHead) {
		return true
	}
	return false
}

func subtitleHeadForSeriesCheck(desc string) string {
	s := strings.TrimSpace(desc)
	if s == "" {
		return ""
	}
	if nl := strings.IndexByte(s, '\n'); nl > 0 {
		s = strings.TrimSpace(s[:nl])
	}
	for _, sep := range []string{"|", "｜", "主演", "导演", "導演", "简介", "簡介"} {
		if idx := strings.Index(s, sep); idx > 0 {
			s = strings.TrimSpace(s[:idx])
		}
	}
	if len([]rune(s)) > 120 {
		s = string([]rune(s)[:120])
	}
	return s
}

func normalizeSiteDomainForFilter(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil && u.Hostname() != "" {
			return strings.ToLower(strings.TrimPrefix(u.Hostname(), "www."))
		}
	}
	s = strings.ToLower(strings.TrimPrefix(s, "www."))
	if idx := strings.IndexAny(s, "/:"); idx > 0 {
		s = s[:idx]
	}
	return s
}
