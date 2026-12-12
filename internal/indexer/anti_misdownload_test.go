package indexer

import (
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
)

func TestAntiMisdownload_ProductionCasesAndNonVideoGuard(t *testing.T) {
	// 1. 纯音频/有声读物/原声大碟一票否决，且绝不误杀含 FLAC 音轨的视频种子
	if !IsNonVideoTorrent("[有声读物][悲惨世界][MP3]", "", "tjupt.org", "") {
		t.Fatal("[有声读物][悲惨世界][MP3] 应被判定为非视频资源")
	}
	if !IsNonVideoTorrent("[Les Misérables(Soundtrack) -《悲惨世界》原声大碟 ][悲惨世界][原声][FLAC]", "", "tjupt.org", "") {
		t.Fatal("原声大碟 FLAC 应被判定为非视频资源")
	}
	if IsNonVideoTorrent("[DBD-Raws][4K_HDR][你的名字][2016][2160P][BDRip][HEVC-10bit][FLAC][MKV]", "", "share.dmhy.org", "") {
		t.Fatal("含 FLAC 音轨的 2160P BDRip MKV 视频绝不可被误杀为纯音频")
	}

	// 2. 现场 1：电影《生日快乐》(2025) 绝不可匹配电视剧《人之初 / 生日快乐 全18集》
	happyBday := &domain.MediaInfo{
		Type:   domain.MediaTypeMovie,
		Title:  "生日快乐",
		Year:   "2025",
		TMDBID: 1303034,
		IMDBID: "tt36591512",
	}
	tor1 := domain.TorrentInfo{
		Title:       "Light of Dawn S01 2025 2160p WEB-DL H265 DDP2.0-OurTV",
		Description: "官方国语中字人之初 / 血缘相对论 / 生日快乐 全18集 | 类型: 剧情 / 悬疑 / 犯罪 | 主演: 张若昀",
		SiteName:    "我堡",
	}
	if matchesExpectedMedia(tor1, metainfo.ParseTitle(tor1.Title, tor1.Description), happyBday) {
		t.Fatal("电影《生日快乐》(2025) 不应匹配电视剧《人之初》S01 全18集")
	}

	// 3. 现场 2：电影《李子洲》(2025, EnTitle=Ignite) 绝不可匹配日剧《IGNITE》S01
	liZizhou := &domain.MediaInfo{
		Type:    domain.MediaTypeMovie,
		Title:   "李子洲",
		EnTitle: "Ignite",
		Year:    "2025",
		TMDBID:  1561921,
	}
	tor2 := domain.TorrentInfo{
		Title:       "IGNITE.2025.S01.Complete.1080p.30fps.KKTV.WEB-DL.AVC.AAC-QHstudIo",
		Description: "合集",
		SiteName:    "春天",
	}
	p2 := metainfo.ParseTitle(tor2.Title, tor2.Description)
	if p2.SubtitleCNName != "" {
		t.Fatalf("副标题纯包装词 '合集' 不应污染 SubtitleCNName，实际=%q", p2.SubtitleCNName)
	}
	if matchesExpectedMedia(tor2, p2, liZizhou) {
		t.Fatal("电影《李子洲》(2025) 不应匹配日剧 IGNITE S01")
	}

	// 4. 现场 3：电影《火种》(2025, EnTitle=Hope) 绝不可匹配《牙狼~照耀黑暗之人》第19集 [光 Hope] TVrip
	huozhong := &domain.MediaInfo{
		Type:    domain.MediaTypeMovie,
		Title:   "火种",
		EnTitle: "Hope",
		Year:    "2025",
		TMDBID:  1553498,
	}
	tor3 := domain.TorrentInfo{
		Title:       "[光の影字幕组][牙狼~照耀黑暗之人][19][光 Hope][繁日双语][X264][1280x720][TVrip][MP4]",
		Description: "制作人员：片源:NGB",
		SiteName:    "动漫花园",
	}
	p3 := metainfo.ParseTitle(tor3.Title, tor3.Description)
	if p3.ENName != "" {
		t.Fatalf("[19] 之后的单集标题 [光 Hope] 不应污染全剧 ENName，实际=%q", p3.ENName)
	}
	if p3.ResourceType != "TVRip" {
		t.Fatalf("[TVrip] 应识别为 TVRip，实际=%q", p3.ResourceType)
	}
	if matchesExpectedMedia(tor3, p3, huozhong) {
		t.Fatal("电影《火种》(2025) 不应匹配《牙狼》第19集 TVrip")
	}

	// 5. 现场 4：电影《复仇者联盟5》(2026) 绝不可匹配 2012 年无年份《复仇者联盟》第一部（即使虚标 2026 也因续集号 5!=0 被拒）
	avengers5 := &domain.MediaInfo{
		Type:          domain.MediaTypeMovie,
		Title:         "复仇者联盟5",
		EnTitle:       "Avengers: Doomsday",
		OriginalTitle: "Avengers: Doomsday",
		Year:          "2026",
		TMDBID:        1003596,
		IMDBID:        "tt21357150",
	}
	tor4 := domain.TorrentInfo{
		Title:       "[DBD-Raws][4K_HDR][复仇者联盟/The Avengers][2160P][BDRip][HEVC-10bit][中英外挂][FLAC][MKV]",
		Description: "片名：复仇者联盟/The Avengers",
		SiteName:    "动漫花园",
	}
	if matchesExpectedMedia(tor4, metainfo.ParseTitle(tor4.Title, tor4.Description), avengers5) {
		t.Fatal("《复仇者联盟5》(2026) 不应匹配无年份第一部《复仇者联盟》")
	}
	tor4FakeYear := domain.TorrentInfo{
		Title: "[DBD-Raws][4K_HDR][复仇者联盟][2026][2160P][BDRip][HEVC-10bit][FLAC][MKV]",
	}
	if matchesExpectedMedia(tor4FakeYear, metainfo.ParseTitle(tor4FakeYear.Title, ""), avengers5) {
		t.Fatal("即使错标年份 2026，第一部《复仇者联盟》也不应匹配带续集号的《复仇者联盟5》")
	}
	// 反向同样隔离：《复仇者联盟》(2012) 不应匹配《复仇者联盟5》
	if IsMediaNameMatch("复仇者联盟5", "复仇者联盟", domain.MediaTypeMovie) {
		t.Fatal("电影续集《复仇者联盟5》不应通过前缀匹配给第一部《复仇者联盟》")
	}

	// 6. 现场 5&6：电影《悲惨世界》(2026) 绝不可匹配有声读物 MP3 或原声大碟 FLAC
	lesMis := &domain.MediaInfo{
		Type:   domain.MediaTypeMovie,
		Title:  "悲惨世界",
		Year:   "2026",
		TMDBID: 1241803,
	}
	for _, rawTitle := range []string{
		"[有声读物][悲惨世界][MP3]",
		"[Les Misérables(Soundtrack) -《悲惨世界》原声大碟 ][悲惨世界][原声][FLAC]",
	} {
		tor := domain.TorrentInfo{Title: rawTitle, SiteName: "北洋园"}
		if matchesExpectedMedia(tor, metainfo.ParseTitle(tor.Title, ""), lesMis) {
			t.Fatalf("电影《悲惨世界》(2026) 不应匹配非影视资源: %s", rawTitle)
		}
	}

	// 7. 正例防误杀：带正确/±1 年份且含 FLAC 音轨的正片电影必须放行
	torGood := domain.TorrentInfo{
		Title: "[DBD-Raws][4K_HDR][复仇者联盟5/Avengers Doomsday][2026][2160P][BDRip][HEVC-10bit][FLAC][MKV]",
	}
	if !matchesExpectedMedia(torGood, metainfo.ParseTitle(torGood.Title, ""), avengers5) {
		t.Fatal("带正确续集号与年份的 4K FLAC 正片电影应正常匹配放行")
	}
	torGoodPlus1 := domain.TorrentInfo{
		Title: "Avengers.Doomsday.2027.2160p.WEB-DL.H265.DDP5.1-ADWeb",
	}
	if !matchesExpectedMedia(torGoodPlus1, metainfo.ParseTitle(torGoodPlus1.Title, ""), avengers5) {
		t.Fatal("电影允许 ±1 年发行误差，2027 应可匹配 2026 目标电影")
	}
}
