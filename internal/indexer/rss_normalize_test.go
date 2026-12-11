package indexer

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestNormalizeRSSPubDateInLocation(t *testing.T) {
	cst := time.FixedZone("CST", 8*3600)
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"rfc1123z_cst", "Fri, 11 Dec 2026 19:31:37 +0800", "2026-12-11 19:31:37"},
		{"rfc1123z_utc_to_cst", "Thu, 10 Dec 2026 09:56:39 +0000", "2026-12-10 17:56:39"},
		{"rfc1123z_tjupt_utc", "Fri, 11 Dec 2026 11:23:47 +0000", "2026-12-11 19:23:47"},
		{"rfc1123_wrong_weekday", "Mon, 11 Dec 2026 19:31:37 +0800", "2026-12-11 19:31:37"},
		{"rfc3339_z", "2026-12-11T11:31:37Z", "2026-12-11 19:31:37"},
		{"already_standard", "2026-12-11 19:31:37", "2026-12-11 19:31:37"},
		{"zero_date_empty", "0000-00-00 00:00:00", ""},
		{"iso_no_tz", "2026-12-11T19:31:37", "2026-12-11 19:31:37"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := NormalizeRSSPubDateInLocation(tc.in, cst)
			if got != tc.want {
				t.Fatalf("NormalizeRSSPubDateInLocation(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestParseRSSStreamWithURL_AudiencesDouluoAndEmptyTags(t *testing.T) {
	xmlData := `<?xml version="1.0" encoding="utf-8"?>
<rss version="2.0">
  <channel>
    <item>
      <title><![CDATA[[剧集]Soul Land S02E183 2023 2160p WEB-DL H265 DDP2.0-ADWeb[[国创连载] 斗罗大陆 第二季 第183集 | 斗罗大陆Ⅱ绝世唐门][1.58 GB][国语 | 中字 | 动画 | 官方]]]></title>
      <link>https://audiences.me/details.php?id=757311</link>
      <description></description>
      <category>剧集</category>
      <enclosure url="https://audiences.me/download.php?id=757311" length="1701786932" type="application/x-bittorrent" />
      <pubDate>Fri, 11 Dec 2026 19:31:37 +0800</pubDate>
    </item>
    <item>
      <title><![CDATA[[电影]Midway 1976 1080p USA Blu-ray AVC DTS-HD MA 2.0-MTeam[中途岛之战 / 中途岛战役 / 中途岛海战 | 类型: 剧情 / 动作 / 历史 / 战争 [美版原盘]][45.14 GB][]]]></title>
      <link>https://audiences.me/details.php?id=757320</link>
      <description></description>
      <category>电影</category>
      <enclosure url="https://audiences.me/download.php?id=757320" length="48463549868" type="application/x-bittorrent" />
      <pubDate>Fri, 11 Dec 2026 19:50:59 +0800</pubDate>
    </item>
  </channel>
</rss>`

	rssURL := "https://audiences.me/torrentrss.php?rows=50&icat=1&ismalldescr=1&isize=1&itags=1"
	for _, u := range []string{rssURL, ""} {
		items, err := ParseRSSStreamWithURL(strings.NewReader(xmlData), nil, u)
		if err != nil {
			t.Fatalf("ParseRSSStreamWithURL(url=%q) failed: %v", u, err)
		}
		if len(items) != 2 {
			t.Fatalf("len(items) = %d, want 2", len(items))
		}

		ep := items[0]
		wantTitle := "Soul Land S02E183 2023 2160p WEB-DL H265 DDP2.0-ADWeb"
		wantDesc := "[国创连载] 斗罗大陆 第二季 第183集 | 斗罗大陆Ⅱ绝世唐门"
		wantLabels := []string{"国语", "中字", "动画", "官方"}
		if ep.Title != wantTitle {
			t.Fatalf("[url=%q] ep.Title = %q, want %q", u, ep.Title, wantTitle)
		}
		if ep.Description != wantDesc {
			t.Fatalf("[url=%q] ep.Description = %q, want %q", u, ep.Description, wantDesc)
		}
		if !reflect.DeepEqual(ep.Labels, wantLabels) {
			t.Fatalf("[url=%q] ep.Labels = %#v, want %#v", u, ep.Labels, wantLabels)
		}
		if ep.Category != "剧集" {
			t.Fatalf("[url=%q] ep.Category = %q, want 剧集", u, ep.Category)
		}
		if strings.Contains(ep.PubDate, "Dec") || strings.Contains(ep.PubDate, "Fri") || len(ep.PubDate) != 19 {
			t.Fatalf("[url=%q] ep.PubDate not normalized: %q", u, ep.PubDate)
		}

		mv := items[1]
		if mv.Title != "Midway 1976 1080p USA Blu-ray AVC DTS-HD MA 2.0-MTeam" {
			t.Fatalf("[url=%q] mv.Title = %q", u, mv.Title)
		}
		wantMvDesc := "中途岛之战 / 中途岛战役 / 中途岛海战 | 类型: 剧情 / 动作 / 历史 / 战争 [美版原盘]"
		if mv.Description != wantMvDesc {
			t.Fatalf("[url=%q] mv.Description = %q, want %q", u, mv.Description, wantMvDesc)
		}
		if len(mv.Labels) != 0 {
			t.Fatalf("[url=%q] mv.Labels = %#v, want empty", u, mv.Labels)
		}
	}
}

func TestParseRSSStreamWithURL_MultiSiteVariants(t *testing.T) {
	t.Run("keepfrds_reversed_cjk_title_and_promo_suffix", func(t *testing.T) {
		xmlData := `<rss><channel><item>
			<title><![CDATA[[电影] 【寻找艾米丽】10bit HEVC版本 英语 简繁英双语字幕  [Finding Emily 2026 BluRay 1080p x265 10bit DDP5.1 MNHD-FRDS] [9.70 GiB] [anonymous] -50%-]]></title>
			<link>https://pt.keepfrds.com/details.php?id=100</link>
			<enclosure url="https://pt.keepfrds.com/download.php?id=100" length="10410254258" />
			<pubDate>Thu, 10 Dec 2026 09:56:39 +0000</pubDate>
		</item></channel></rss>`
		items, err := ParseRSSStreamWithURL(strings.NewReader(xmlData), nil, "https://pt.keepfrds.com/torrentrss.php?icat=1&ismalldescr=1&isize=1&iuplder=1&ispstate=1")
		if err != nil || len(items) != 1 {
			t.Fatalf("err=%v len=%d", err, len(items))
		}
		it := items[0]
		if it.Title != "Finding Emily 2026 BluRay 1080p x265 10bit DDP5.1 MNHD-FRDS" {
			t.Fatalf("unexpected title: %q", it.Title)
		}
		if it.Description != "【寻找艾米丽】10bit HEVC版本 英语 简繁英双语字幕" {
			t.Fatalf("unexpected desc: %q", it.Description)
		}
		if it.Freeleech != "50%" || it.DownloadVolumeFactor != 0.5 {
			t.Fatalf("unexpected promo: freeleech=%q dl=%v", it.Freeleech, it.DownloadVolumeFactor)
		}
	})

	t.Run("totheglory_placeholders_and_bare_size", func(t *testing.T) {
		xmlData := `<rss><channel>
			<item>
				<title><![CDATA[Shameless S09 1080p AMZN WEB-DL DDP 5{@}1 H{@}264-CHDWEB [美剧：无耻之徒(美版) 第九季 全14集 /无耻家庭(美版) | 类型:剧情/喜剧 | 内封官方中字] 54.18 GB]]></title>
				<link>https://totheglory.im/t/123</link>
				<pubDate>Fri, 11 Dec 2026 18:20:23 +0800</pubDate>
			</item>
			<item>
				<title><![CDATA[Tantara 2026 S01E01-E08 2160p NF WEB-DL DDP5{@}1 Atmos H{@}265-DepWeb [梦响年代 第1季 第1-8集 | 原名：천천히 강렬하게 |  58.37 GB]]></title>
				<link>https://totheglory.im/t/124</link>
				<pubDate>Fri, 11 Dec 2026 18:20:03 +0800</pubDate>
			</item>
		</channel></rss>`
		items, err := ParseRSSStreamWithURL(strings.NewReader(xmlData), nil, "https://totheglory.im/putrssde.php?par=abc")
		if err != nil || len(items) != 2 {
			t.Fatalf("err=%v len=%d", err, len(items))
		}
		if items[0].Title != "Shameless S09 1080p AMZN WEB-DL DDP 5.1 H.264-CHDWEB" {
			t.Fatalf("item0 title=%q", items[0].Title)
		}
		if !strings.Contains(items[0].Description, "无耻之徒") || items[0].Size == 0 {
			t.Fatalf("item0 desc=%q size=%d", items[0].Description, items[0].Size)
		}
		if items[1].Title != "Tantara 2026 S01E01-E08 2160p NF WEB-DL DDP5.1 Atmos H.265-DepWeb" {
			t.Fatalf("item1 title=%q", items[1].Title)
		}
		if !strings.HasPrefix(items[1].Description, "梦响年代") || items[1].Size == 0 {
			t.Fatalf("item1 desc=%q size=%d", items[1].Description, items[1].Size)
		}
	})

	t.Run("u2_anime_brackets_protected_and_html_stripped", func(t *testing.T) {
		xmlData := `<rss><channel><item>
			<title><![CDATA[[弱弱老师][Yowayowa Sensei][よわよわ先生][BDRip][1920x1080][TV 01-12 Fin+SP][H264 FLAC MKV]]]></title>
			<link>https://u2.dmhy.org/details.php?id=999</link>
			<description><![CDATA[<span style="word-break:break-all"><img src="https://example.com/a.jpg"/><br/>U2 压制说明</span>]]></description>
			<pubDate>Fri, 11 Dec 2026 14:56:51 +0800</pubDate>
		</item></channel></rss>`
		items, err := ParseRSSStreamWithURL(strings.NewReader(xmlData), nil, "https://u2.dmhy.org/torrentrss.php?ismalldescr=1")
		if err != nil || len(items) != 1 {
			t.Fatalf("err=%v len=%d", err, len(items))
		}
		if items[0].Title != "[弱弱老师][Yowayowa Sensei][よわよわ先生][BDRip][1920x1080][TV 01-12 Fin+SP][H264 FLAC MKV]" {
			t.Fatalf("u2 title should stay intact, got %q", items[0].Title)
		}
		if items[0].Description != "U2 压制说明" {
			t.Fatalf("html should be stripped, got %q", items[0].Description)
		}
	})

	t.Run("tjupt_details_url_desc_replaced_by_subtitle", func(t *testing.T) {
		xmlData := `<rss><channel><item>
			<title><![CDATA[[大陆][云初令][Yunchu's Vengeance S01 2026 2160p IQ WEB-DL H.265 DDP5.1-CHDWEB][第8-9集 | 4K | 国语/简繁英等多国软字幕 | 类别:古装]]]></title>
			<link>https://tjupt.org/details.php?id=656743</link>
			<description>https://tjupt.org/details.php?id=656743&amp;hit=1</description>
			<pubDate>Fri, 11 Dec 2026 11:23:47 +0000</pubDate>
		</item></channel></rss>`
		items, err := ParseRSSStreamWithURL(strings.NewReader(xmlData), nil, "https://tjupt.org/torrentrss.php?ismalldescr=1")
		if err != nil || len(items) != 1 {
			t.Fatalf("err=%v len=%d", err, len(items))
		}
		if items[0].Title != "[大陆][云初令][Yunchu's Vengeance S01 2026 2160p IQ WEB-DL H.265 DDP5.1-CHDWEB]" {
			t.Fatalf("unexpected tjupt title: %q", items[0].Title)
		}
		if items[0].Description != "第8-9集 | 4K | 国语/简繁英等多国软字幕 | 类别:古装" {
			t.Fatalf("unexpected tjupt desc: %q", items[0].Description)
		}
	})

	t.Run("promo_prefix_and_spaced_english_tag", func(t *testing.T) {
		xmlData := `<rss><channel><item>
			<title><![CDATA[[2X免费][剧集]Dune.Prophecy.S01E02.2024.2160p.WEB-DL.DV.H265-Group[沙丘：预言 第2集][4.20 GB][Dolby Vision | 中字 | 官方]]]></title>
			<link>https://example.pt/details.php?id=1</link>
			<pubDate>Fri, 11 Dec 2026 19:00:00 +0800</pubDate>
		</item></channel></rss>`
		items, err := ParseRSSStreamWithURL(strings.NewReader(xmlData), nil, "https://example.pt/torrentrss.php?ifree=1&icat=1&ismalldescr=1&isize=1&itags=1")
		if err != nil || len(items) != 1 {
			t.Fatalf("err=%v len=%d", err, len(items))
		}
		it := items[0]
		if it.Title != "Dune.Prophecy.S01E02.2024.2160p.WEB-DL.DV.H265-Group" {
			t.Fatalf("title=%q", it.Title)
		}
		if it.Description != "沙丘：预言 第2集" {
			t.Fatalf("desc=%q", it.Description)
		}
		wantTags := []string{"Dolby Vision", "中字", "官方"}
		if !reflect.DeepEqual(it.Labels, wantTags) {
			t.Fatalf("labels=%#v want %#v", it.Labels, wantTags)
		}
		if it.Freeleech != "2X免费" || it.DownloadVolumeFactor != 0 || it.UploadVolumeFactor != 2 {
			t.Fatalf("promo=%q dl=%v ul=%v", it.Freeleech, it.DownloadVolumeFactor, it.UploadVolumeFactor)
		}
		if it.Size == 0 {
			t.Fatalf("expected size backfilled from [4.20 GB]")
		}
	})
}
