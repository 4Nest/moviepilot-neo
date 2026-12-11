package indexer

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
)

func TestFix2K_SubtitleAliasesAndMediaMatch(t *testing.T) {
	// Track B NoCalShow00: 副标题含空格后置标签 "无日历源剧00 中字" 且仅有 doubanid (无 EnTitle) 时应剥离标签并匹配成功
	aliases := extractSubtitleTitleAliases("无日历源剧00 中字")
	foundClean := false
	for _, a := range aliases {
		if a == "无日历源剧00" {
			foundClean = true
			break
		}
	}
	if !foundClean {
		t.Fatalf("期望提取出干净别名 无日历源剧00，实际=%v", aliases)
	}

	media := &domain.MediaInfo{
		Type:     domain.MediaTypeTV,
		Title:    "无日历源剧00",
		DoubanID: "35000001",
		Year:     "2026",
	}
	tor := domain.TorrentInfo{
		Title:       "NoCalShow00.S01E01.2026.1080p.WEB-DL.H265-ADWeb",
		Description: "无日历源剧00 中字",
	}
	parsed := metainfo.ParseTitle(tor.Title, tor.Description)
	if !matchesExpectedMedia(tor, parsed, media) {
		t.Fatalf("副标题带后置标签时 matchesExpectedMedia 应匹配成功")
	}
}

func TestFix2K_KameptCategoryAndOverrideCopy(t *testing.T) {
	// 1. kamept.com applySpecialSiteDefaults 清空默认 Category 避免 401/404/405 丢种，同时保留 Template="NexusPhp"
	reg, err := NewBundleRegistry("")
	if err != nil {
		t.Fatalf("加载内嵌 bundle 失败: %v", err)
	}
	overrideSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"sites": {
				"kamept.com": {
					"id": "kamept",
					"name": "KamePT",
					"domain": "kamept.com",
					"template": "NexusPhp"
				},
				"custom-rss.example": {
					"id": "customrss",
					"name": "CustomRSS",
					"domain": "custom-rss.example",
					"template": "NexusPhp",
					"encoding": "UTF-8",
					"alias_of": "other.example",
					"rss_search_url": "https://custom-rss.example/torznab?q={keyword}"
				}
			}
		}`))
	}))
	defer overrideSrv.Close()

	// 验证 applySpecialSiteDefaults 对 kamept.com 行为
	kameDef := &SiteDefinition{
		ID:       "kamept",
		Name:     "KamePT",
		Domain:   "kamept.com",
		Template: "NexusPhp",
	}
	applySpecialSiteDefaults("kamept.com", kameDef)
	if kameDef.Category == nil || len(kameDef.Category.Movie) != 0 || len(kameDef.Category.TV) != 0 {
		t.Fatalf("kamept.com 应设置空 CategoryConfig 覆写，实际=%+v", kameDef.Category)
	}
	if kameDef.Template != "NexusPhp" {
		t.Fatalf("kamept.com 应保留 NexusPhp 模板以便自动继承 Search/Torrents，实际=%q", kameDef.Template)
	}

	// 验证 applyOverride 复制 RSSSearchURL / Encoding / Template / AliasOf
	base := SiteDefinition{ID: "x", Name: "X", Domain: "x.example"}
	over := SiteDefinition{
		Template:     "NexusPhp",
		Encoding:     "GBK",
		AliasOf:      "mirror.example",
		RSSSearchURL: "https://x.example/api?t=search&q={keyword}",
	}
	merged := applyOverride(base, over)
	if merged.RSSSearchURL != over.RSSSearchURL || merged.Encoding != "GBK" ||
		merged.Template != "NexusPhp" || merged.AliasOf != "mirror.example" {
		t.Fatalf("applyOverride 未完整复制热更新字段: %+v", merged)
	}
	_ = reg
}

func TestFix2K_TorznabAttrParsing(t *testing.T) {
	xmlData := `<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:torznab="http://torznab.com/schemas/2015/feed">
  <channel>
    <item>
      <title>Sample.Show.S01E01.1080p.WEB-DL-GROUP</title>
      <link>https://torz.example/dl/1?apikey=secret</link>
      <description>测试 Torznab</description>
      <enclosure url="https://torz.example/dl/1.torrent" length="0" type="application/x-bittorrent" />
      <torznab:attr name="seeders" value="42" />
      <torznab:attr name="peers" value="55" />
      <torznab:attr name="size" value="2147483648" />
      <torznab:attr name="imdbid" value="tt1234567" />
      <torznab:attr name="downloadvolumefactor" value="0" />
    </item>
  </channel>
</rss>`
	items, err := ParseRSSStream(strings.NewReader(xmlData), &ResolvedSite{
		Def:     SiteDefinition{ID: "1", Name: "MockTorznab", Domain: "torz.example"},
		Runtime: RuntimeSiteConfig{ID: 1, Name: "MockTorznab", Domain: "torz.example"},
	})
	if err != nil {
		t.Fatalf("ParseRSSStream 解析失败: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("期望解析 1 条 Torznab 种子，实际 %d", len(items))
	}
	it := items[0]
	if it.Seeders != 42 || it.Peers != 55 || it.Size != 2147483648 || it.IMDBID != "tt1234567" {
		t.Fatalf("Torznab 属性提取不完整: %+v", it)
	}
}
