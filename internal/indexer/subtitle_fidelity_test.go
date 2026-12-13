package indexer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func TestHTMLSpider_NexusPHPThumbnailAndTruncatedTitleFidelity(t *testing.T) {
	site := &ResolvedSite{
		Def: SiteDefinition{
			Domain: "qingwapt.com",
			Name:   "青蛙",
			URL:    "https://www.qingwapt.com/",
			Torrents: &TorrentsConfig{
				List: ListSelectorConfig{Selector: "table.torrents > tbody > tr:has(table.torrentname)"},
				Fields: map[string]FieldConfig{
					"title":       {Selector: "table.torrentname a[href*='details.php']", Attribute: "title"},
					"description": {Selector: "table.torrentname td.embedded"},
					"details":     {Selector: "table.torrentname a[href*='details.php']", Attribute: "href"},
					"download":    {Selector: "a[href*='download.php']", Attribute: "href"},
					"size":        {Selector: "td:nth-child(5)"},
					"seeders":     {Selector: "td:nth-child(6)"},
					"leechers":    {Selector: "td:nth-child(7)"},
					"grabs":       {Selector: "td:nth-child(8)"},
				},
			},
		},
		Runtime: RuntimeSiteConfig{
			ID:   10,
			Name: "青蛙",
			URL:  "https://www.qingwapt.com/",
		},
	}

	// 场景 1：青蛙真实结构（第 1 个 td.embedded 为 46x46 封面缩略图，第 2 个 td.embedded 为标题+副标题）
	// 场景 2：彩虹岛真实结构（<a> 可见文本截断为 `...S01E1..`，伴随促销倒计时与截断副标题 `..`）
	sampleHTML := `<html><body><table class="torrents"><tbody>
<tr>
  <td class="rowfollow">动漫</td>
  <td class="rowfollow">
    <table class="torrentname"><tr>
      <td class="embedded" style="width:46px"><img class="nexus-lazy-load" src="cover.jpg"/></td>
      <td class="embedded">
        <a title="The Apothecary Diaries S01 2023 1080p NF WEB-DL H.264 AAC-FROGWeb" href="details.php?id=9901"><b>The Apothecary Diaries S01 2023 1080p NF WEB-DL H.264 AAC-FROGWeb</b></a>
        <br/>
        <span class="tag">官方</span><span class="tag">中字</span>
        药屋少女的呢喃 / 薬屋のひとりごと / 药师少女的独语 / 类型: 动画 / 古装 / 第1季 完结 全24集
      </td>
    </tr></table>
  </td>
  <td>0</td><td>2025-01-06</td><td>19.66 GB</td><td>28</td><td>1</td><td>100</td>
</tr>
<tr>
  <td class="rowfollow">动画</td>
  <td class="rowfollow">
    <table class="torrentname"><tr>
      <td class="embedded">
        <a title="A Mortal's Journey S01E18 2020 2160p WEB-DL H264 AAC-CHDWEB" href="details.php?id=579608"><b>A Mortal's Journey S01E1..</b></a>
        <b>[<font class="hot">热门</font>]</b>
        <span title="2026-07-27">剩余时间：47时59分</span>
        <br/>
        <span class="tag tag-gf">官方</span><span class="tag tag-gy">国语</span><span class="tag tag-zz">中字</span>
        凡人修仙传/凡人修仙传之慕兰之战/A Record of Mortal's Journey to Immortality ..
      </td>
    </tr></table>
  </td>
  <td>0</td><td>2026-07-25</td><td>2.31 GB</td><td>36</td><td>2</td><td>88</td>
</tr>
</tbody></table></body></html>`

	sp := NewHTMLSpider(site, nil, nil)
	items, err := sp.ParseHTML(sampleHTML, false)
	if err != nil {
		t.Fatalf("ParseHTML 失败: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("期望解析 2 条种子，实际 %d", len(items))
	}

	// 验证青蛙：完整保留副标题（含 `全24集`）、标签与正文以空格分隔不粘连、自动采集标签
	frog := items[0]
	if !strings.Contains(frog.Description, "药屋少女的呢喃") || !strings.Contains(frog.Description, "全24集") {
		t.Fatalf("青蛙副标题丢失或不全: %q", frog.Description)
	}
	if strings.Contains(frog.Description, "官方中字") || strings.Contains(frog.Description, "中字药屋") {
		t.Fatalf("标签与副标题正文不应粘连: %q", frog.Description)
	}
	if len(frog.Labels) < 2 {
		t.Fatalf("青蛙标签未自动采集: %v", frog.Labels)
	}

	// 验证彩虹岛：绝不混入被截断的英文主标题 `...S01E1..` 和 `剩余时间`
	chd := items[1]
	if strings.Contains(chd.Description, "S01E1..") || strings.Contains(chd.Description, "A Mortal's Journey") {
		t.Fatalf("彩虹岛截断主标题污染了副标题: %q", chd.Description)
	}
	if strings.Contains(chd.Description, "剩余时间") {
		t.Fatalf("促销倒计时未从副标题剥离: %q", chd.Description)
	}
	if !strings.Contains(chd.Description, "凡人修仙传") || !LooksTruncatedSubtitle(chd.Description) {
		t.Fatalf("彩虹岛副标题异常: %q", chd.Description)
	}
}

func TestSpiderRegistry_FetchDetailSubtitleAndCache(t *testing.T) {
	var hits int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		if r.Header.Get("Cookie") != "c_secure_uid=1" {
			http.Error(w, "unauthorized", http.StatusForbidden)
			return
		}
		_, _ = w.Write([]byte(`<html><body><table>
<tr><td class="rowhead">下载</td><td class="rowfollow">test.torrent</td></tr>
<tr><td class="rowhead">副标题</td><td class="rowfollow">凡人修仙传/凡人修仙传之慕兰之战/A Record of Mortal's Journey to Immortality | 第18集 | 4K | 类型:动画/奇幻/武侠</td></tr>
</table></body></html>`))
	}))
	defer srv.Close()

	reg := NewSpiderRegistry(srv.Client(), nil)
	tor := domain.TorrentInfo{
		PageURL:    srv.URL + "/details.php?id=565974",
		SiteCookie: "c_secure_uid=1",
	}

	sub1, err := reg.FetchDetailSubtitle(context.Background(), tor)
	if err != nil {
		t.Fatalf("FetchDetailSubtitle 首次失败: %v", err)
	}
	if !strings.Contains(sub1, "第18集") || !strings.Contains(sub1, "凡人修仙传") {
		t.Fatalf("详情页副标题提取异常: %q", sub1)
	}

	// 二次调用应直接命中缓存，不再请求站点
	sub2, err := reg.FetchDetailSubtitle(context.Background(), tor)
	if err != nil || sub2 != sub1 {
		t.Fatalf("缓存读取失败: sub2=%q err=%v", sub2, err)
	}
	if gotHits := atomic.LoadInt32(&hits); gotHits != 1 {
		t.Fatalf("期望详情页只请求 1 次（二次走缓存），实际请求 %d 次", gotHits)
	}
}

func TestHTMLSpider_SpringSundayAndU2PromoSubtitleDateCategory(t *testing.T) {
	// 1. 春天 springsunday.net：torrent-pro-free 促销 + 限时倒计时 + torrent-smalldescr 副标题（拒绝误抓 "中字"）+ 分类
	ssdSite := &ResolvedSite{
		Def: SiteDefinition{
			Name:   "春天",
			Domain: "springsunday.net",
			URL:    "https://springsunday.net/",
			Torrents: &TorrentsConfig{
				List: ListSelectorConfig{Selector: "table.torrents > tbody > tr"},
				Fields: map[string]FieldConfig{
					"title":       {Selector: "table.torrentname a[href*='details.php']", Attribute: "title"},
					"description": {Selector: "div.torrent-smalldescr span"},
					"labels":      {Selector: "div.torrent-smalldescr span.torrent-tag"},
					"details":     {Selector: "table.torrentname a[href*='details.php']", Attribute: "href"},
					"download":    {Selector: "a[href*='download.php']", Attribute: "href"},
					"size":        {Selector: "td:nth-child(5)"},
					"seeders":     {Selector: "td:nth-child(6)"},
					"leechers":    {Selector: "td:nth-child(7)"},
					"grabs":       {Selector: "td:nth-child(8)"},
				},
			},
		},
	}
	ssdHTML := `<html><body><table class="torrents"><tbody>
	<tr class="sticky_bg">
		<td class="rowfollow nowrap"><a href="?cat=501"><img alt="Movies(电影)" title="Movies(电影)" /></a></td>
		<td class="rowfollow"><table class="torrentname"><tr><td class="embedded">
			<div class="torrent-title">
				<a title="Beautiful.Creatures.2013.1080p.Blu-ray-CMCT" href="details.php?id=635205&amp;hit=1">Beautiful.Creatures.2013</a>
				<span class="torrent-pro-icon torrent-pro-free" title="免费">Free</span>
				<span>(限时<span title="2026-12-14 08:11:45">19时17分</span>)</span>
			</div>
			<div class="torrent-smalldescr">
				<a href="/torrents.php?subtitlezh=1"><span class="torrent-tag torrent-subtitlezh"><span title="中文字幕">中字</span></span></a>
				<span title="美丽生灵 Beautiful Creatures (2013) 港版原盘">美丽生灵 Beautiful Creatures (2013) 港版原盘</span>
			</div>
		</td><td><a href="download.php?id=635205">dl</a></td></tr></table></td>
		<td>0</td><td><span title="2026-12-13 10:00:00">2时</span></td><td>15.2 GB</td><td>88</td><td>2</td><td>100</td>
	</tr>
	</tbody></table></body></html>`

	ssdSpider := NewHTMLSpider(ssdSite, nil, nil)
	ssdItems, err := ssdSpider.ParseHTML(ssdHTML, false)
	if err != nil || len(ssdItems) != 1 {
		t.Fatalf("春天解析失败: len=%d err=%v", len(ssdItems), err)
	}
	ssd := ssdItems[0]
	if ssd.DownloadVolumeFactor != 0 || ssd.Freeleech != "免费" {
		t.Fatalf("春天 Free 促销未识别: dl=%v label=%q", ssd.DownloadVolumeFactor, ssd.Freeleech)
	}
	if ssd.FreeDateDiff != "19时17分" {
		t.Fatalf("春天促销限时未识别: %q", ssd.FreeDateDiff)
	}
	if !strings.Contains(ssd.Description, "美丽生灵") || ssd.Description == "中字" {
		t.Fatalf("春天副标题抓错: %q", ssd.Description)
	}
	if ssd.Category != "Movies(电影)" {
		t.Fatalf("春天分类未提取: %q", ssd.Category)
	}

	// 2. 幼儿园 u2.dmhy.org：span.halfdown 50% + <time title="2026-12-13 12:01:30"> 带 &shy; 清洗 + BDRip 分类
	u2Site := &ResolvedSite{
		Def: SiteDefinition{
			Name:   "幼儿园",
			Domain: "u2.dmhy.org",
			URL:    "https://u2.dmhy.org/",
			Torrents: &TorrentsConfig{
				List: ListSelectorConfig{Selector: "table.torrents > tbody > tr"},
				Fields: map[string]FieldConfig{
					"title":      {Selector: "table.torrentname a[href*='details.php']"},
					"details":    {Selector: "table.torrentname a[href*='details.php']", Attribute: "href"},
					"download":   {Selector: "a[href*='download.php']", Attribute: "href"},
					"date_added": {Selector: "td:nth-child(4)"},
					"size":       {Selector: "td:nth-child(5)"},
					"seeders":    {Selector: "td:nth-child(6)"},
					"leechers":   {Selector: "td:nth-child(7)"},
					"grabs":      {Selector: "td:nth-child(8)"},
				},
			},
		},
	}
	u2HTML := `<html><body><table class="torrents"><tbody>
	<tr>
		<td class="rowfollow nowrap"><a href="?cat=12">BDRip</a></td>
		<td class="rowfollow"><table class="torrentname">
			<tr><td class="embedded"><a href="details.php?id=66869">[乌鸦不择主][BDRip][1920x1080]</a></td><td><a href="download.php?id=66869">dl</a></td></tr>
			<tr><td class="embedded"><b>[<span class="halfdown">50%</span>]</b></td><td>7.75</td></tr>
		</table></td>
		<td>1</td>
		<td class="rowfollow nowrap"><time title="2026-12-13 12:01:30">52&shy;分钟<br />41&shy;秒</time></td>
		<td class="rowfollow">41.713<br />GiB</td>
		<td>38</td><td>6</td><td>41</td>
	</tr>
	</tbody></table></body></html>`

	u2Spider := NewHTMLSpider(u2Site, nil, nil)
	u2Items, err := u2Spider.ParseHTML(u2HTML, false)
	if err != nil || len(u2Items) != 1 {
		t.Fatalf("U2 解析失败: len=%d err=%v", len(u2Items), err)
	}
	u2 := u2Items[0]
	if u2.DownloadVolumeFactor != 0.5 || u2.Freeleech != "50%" {
		t.Fatalf("U2 50%% 促销未识别: dl=%v label=%q", u2.DownloadVolumeFactor, u2.Freeleech)
	}
	if u2.PubDate != "2026-12-13 12:01:30" {
		t.Fatalf("U2 标准时间未从 <time title> 恢复: %q", u2.PubDate)
	}
	if strings.Contains(u2.DateElapsed, "\u00ad") {
		t.Fatalf("U2 相对时间仍含软连字符: %q", u2.DateElapsed)
	}
	if u2.Category != "BDRip" {
		t.Fatalf("U2 分类未提取: %q", u2.Category)
	}
}
