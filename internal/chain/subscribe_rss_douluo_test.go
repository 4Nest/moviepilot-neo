package chain

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/indexer"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
)

type captureDownloadEvents struct {
	events []map[string]any
}

func (c *captureDownloadEvents) Publish(_ context.Context, topic domain.EventType, payload any) {
	if topic == domain.EventDownloadAdded {
		if m, ok := payload.(map[string]any); ok {
			c.events = append(c.events, m)
		}
	}
}

func (c *captureDownloadEvents) DispatchChain(_ context.Context, _ domain.EventType, _ any) (*domain.ChainEvent, error) {
	return nil, nil
}

func TestDouluoAudiencesRSS_EndToEndSingleEpisodeAndNotificationPayload(t *testing.T) {
	ctx := context.Background()
	_, subRepo, closeDB := openFix2KChainDB(t)
	defer closeDB()

	// 1. 构造与生产一致的「斗罗大陆Ⅱ绝世唐门」订阅（含 S01、total=202、定制词表）
	sub := &SubscribeRecord{
		Name:         "斗罗大陆Ⅱ绝世唐门",
		Year:         "2023",
		Type:         domain.MediaTypeTV,
		TMDBID:       228429,
		IMDBID:       "tt28022382",
		Season:       1,
		TotalEpisode: 202,
		LackEpisode:  21,
		Include:      "ADWeb",
		Quality:      "WEB-?DL|WEB-?RIP",
		Resolution:   "4K|2160p|x2160",
		CustomWords:  "Soul Land S02 => Soul Land II: The Unrivaled Tang \n斗罗大陆.Soul.Land.S02 => Soul Land II: The Unrivaled Tang ",
		Sites:        []int64{3},
		State:        SubscribeStateRunning,
		Username:     "admin",
		MissingEpisodes: map[string][]int{
			"1": {183, 184, 185},
		},
	}
	subID, err := subRepo.CreateSubscribe(ctx, sub)
	if err != nil {
		t.Fatalf("CreateSubscribe: %v", err)
	}

	// 2. 用真实观众站 RSS XML（包含用户截图原始条目）走 ParseRSSStreamWithURL
	rssXML := `<?xml version="1.0" encoding="utf-8"?>
<rss version="2.0"><channel>
  <item>
    <title><![CDATA[[剧集]Soul Land S02E183 2023 2160p WEB-DL H265 DDP2.0-ADWeb[[国创连载] 斗罗大陆 第二季 第183集 | 斗罗大陆Ⅱ绝世唐门][1.58 GB][国语 | 中字 | 动画 | 官方]]]></title>
    <link>https://audiences.me/details.php?id=757311</link>
    <description></description>
    <category>剧集</category>
    <enclosure url="https://audiences.me/download.php?id=757311" length="1701786932" type="application/x-bittorrent" />
    <pubDate>Fri, 11 Dec 2026 19:31:37 +0800</pubDate>
  </item>
</channel></rss>`
	site := &indexer.ResolvedSite{
		Def: indexer.SiteDefinition{Name: "观众", Domain: "audiences.me"},
		Runtime: indexer.RuntimeSiteConfig{
			ID:     3,
			Name:   "观众",
			Domain: "audiences.me",
			RSS:    "https://audiences.me/torrentrss.php?rows=50&icat=1&ismalldescr=1&isize=1&itags=1",
		},
	}
	torrents, err := indexer.ParseRSSStream(strings.NewReader(rssXML), site)
	if err != nil || len(torrents) != 1 {
		t.Fatalf("ParseRSSStream err=%v len=%d", err, len(torrents))
	}

	// 3. 真实 NeoLex Engine（全局词表含同规则）+ ProcessRSSBatch
	eng := metainfo.NewEngine(metainfo.ParseOptions{
		CustomIdentifiers: []string{
			`(?:斗罗大陆\.)?Soul[.\s]Land[.\s]S02 => Soul Land II: The Unrivaled Tang `,
		},
	})
	disp := &fix2kCaptureDispatcher{}
	evCap := &captureDownloadEvents{}
	sc := NewSubscribeChain(SubscribeChainDeps{
		Repo:       subRepo,
		Dispatcher: disp,
		Recognizer: eng,
		Filter:     &unraidAuditPassFilter{},
		Events:     evCap,
		NowFunc:    func() time.Time { return time.Date(2026, 12, 11, 19, 35, 0, 0, time.FixedZone("CST", 8*3600)) },
	})

	downloaded, err := sc.ProcessRSSBatch(ctx, torrents)
	if err != nil {
		t.Fatalf("ProcessRSSBatch: %v", err)
	}
	if downloaded != 1 {
		t.Fatalf("downloaded = %d, want 1", downloaded)
	}
	if len(evCap.events) != 1 {
		t.Fatalf("expected 1 download event, got %d", len(evCap.events))
	}

	ev := evCap.events[0]
	if got := ev["season_episode"]; got != "S01E183" {
		t.Fatalf("season_episode = %v, want S01E183", got)
	}
	if got := ev["download_episodes"]; got != "" {
		t.Fatalf("download_episodes = %v, want empty (must NOT be E01-E202!)", got)
	}
	if got := ev["torrent_title"]; got != "Soul Land S02E183 2023 2160p WEB-DL H265 DDP2.0-ADWeb" {
		t.Fatalf("torrent_title = %v", got)
	}
	if got := ev["original_name"]; got != "Soul Land S02E183 2023 2160p WEB-DL H265 DDP2.0-ADWeb" {
		t.Fatalf("original_name = %v", got)
	}
	if got := ev["description"]; got != "[国创连载] 斗罗大陆 第二季 第183集 | 斗罗大陆Ⅱ绝世唐门" {
		t.Fatalf("description = %v", got)
	}
	if got := ev["labels"]; got != "国语, 中字, 动画, 官方" {
		t.Fatalf("labels = %v, want 国语, 中字, 动画, 官方", got)
	}
	if got, _ := ev["pubdate"].(string); strings.Contains(got, "Fri") || strings.Contains(got, "Dec") || len(got) != 19 {
		t.Fatalf("pubdate not formatted: %q", got)
	}
	if got := ev["tmdbid"]; got != 228429 {
		t.Fatalf("tmdbid = %v, want 228429", got)
	}
	if got := ev["category"]; got != "剧集" {
		t.Fatalf("category = %v, want 剧集", got)
	}

	// 4. 验证数据库里订阅进度只记录了单集 183，未污染全季 1..202
	saved, err := subRepo.GetSubscribe(ctx, subID)
	if err != nil {
		t.Fatalf("GetSubscribe: %v", err)
	}
	if len(saved.EpisodePriority) != 1 || saved.EpisodePriority["183"] == 0 {
		t.Fatalf("EpisodePriority polluted: %#v", saved.EpisodePriority)
	}
}

func TestExtractCandidateEpisodesForTorrent_NeverExpandsSingleEpisodeToFullSeason(t *testing.T) {
	sub := &SubscribeRecord{
		Name:         "斗罗大陆Ⅱ绝世唐门",
		Type:         domain.MediaTypeTV,
		Season:       1,
		TotalEpisode: 202,
	}
	// 场景 A：解析异常导致 BeginEpisode/BeginSeason 皆为空，但原标题明显含单集 S02E183 -> 绝不能展开 1..202
	tor := domain.TorrentInfo{
		Title: "Soul Land S02E183 2023 2160p WEB-DL H265-ADWeb",
	}
	parsedBroken := &domain.ParsedMedia{
		Type:  domain.MediaTypeTV,
		Title: "Soul Land II",
	}
	eps, isPack := extractCandidateEpisodesForTorrent(sub, tor, parsedBroken)
	if len(eps) != 0 || isPack {
		t.Fatalf("expected broken single-episode to return empty/false, got eps=%v isPack=%v", eps, isPack)
	}

	// 场景 B：真正的全季合集包（含 S01 无单集号）-> 正常展开 1..202, isPack=true
	s1 := 1
	torPack := domain.TorrentInfo{
		Title: "Soul Land II S01 2023 Complete 2160p WEB-DL H265-ADWeb",
	}
	parsedPack := &domain.ParsedMedia{
		Type:        domain.MediaTypeTV,
		Title:       "Soul Land II",
		BeginSeason: &s1,
	}
	epsPack, isPackTrue := extractCandidateEpisodesForTorrent(sub, torPack, parsedPack)
	if !isPackTrue || len(epsPack) != 202 {
		t.Fatalf("expected true season pack to expand to 202 eps, got len=%d isPack=%v", len(epsPack), isPackTrue)
	}
}
