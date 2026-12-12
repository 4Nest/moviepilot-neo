package chain

import (
	"context"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/indexer"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
)

type disambigStubMetaGateway struct {
	byTitle map[string]*domain.MediaInfo
	calls   int
}

func (g *disambigStubMetaGateway) SearchMedia(_ context.Context, _ string, _ domain.MediaType, _ int) ([]domain.MediaInfo, error) {
	return nil, nil
}
func (g *disambigStubMetaGateway) RecognizeMedia(_ context.Context, parsed *domain.ParsedMedia) (*domain.MediaInfo, error) {
	g.calls++
	if parsed == nil {
		return nil, nil
	}
	for _, k := range []string{parsed.CNName, parsed.ENName, parsed.Title} {
		if m, ok := g.byTitle[strings.ToLower(strings.TrimSpace(k))]; ok {
			cp := *m
			return &cp, nil
		}
	}
	return nil, nil
}
func (g *disambigStubMetaGateway) GetMediaDetail(_ context.Context, _ string, _ string, _ domain.MediaType) (*domain.MediaInfo, error) {
	return nil, nil
}
func (g *disambigStubMetaGateway) GetEpisodeAirDates(_ context.Context, _ int, _ int, _ int, _ string) ([]EpisodeAirDate, error) {
	return nil, nil
}
func (g *disambigStubMetaGateway) GetEpisodeGroups(_ context.Context, _ int) ([]EpisodeGroupSummary, error) {
	return nil, nil
}
func (g *disambigStubMetaGateway) Discover(_ context.Context, _ string, _ string, _ map[string]string) ([]domain.MediaInfo, error) {
	return nil, nil
}

type captureSubscribeDispatcher struct {
	dispatched []domain.TorrentInfo
}

func (d *captureSubscribeDispatcher) DispatchDownload(_ context.Context, _ *SubscribeRecord, tor domain.TorrentInfo, _ string) (string, error) {
	d.dispatched = append(d.dispatched, tor)
	return tor.InfoHash, nil
}
func (d *captureSubscribeDispatcher) CancelDownload(_ context.Context, _, _ string, _ bool) error {
	return nil
}
func (d *captureSubscribeDispatcher) ListActiveDownloads(_ context.Context) ([]StalledDownloadItem, error) {
	return nil, nil
}

func TestSubscribeAntiMisdownload_RSSAndExecuteAndDisambiguation(t *testing.T) {
	ctx := context.Background()
	repo := newMockSubRepo()
	rec := metainfo.NewEngine(metainfo.ParseOptions{})
	metaGW := &disambigStubMetaGateway{
		byTitle: map[string]*domain.MediaInfo{
			// 模拟：同名同年英文名 "Ignite" (2025) 实际识别为另一部电影 TMDB#999888，而不是订阅《李子洲》TMDB#1561921
			"ignite": {
				Type:   domain.MediaTypeMovie,
				Title:  "另一部点燃",
				Year:   "2025",
				TMDBID: 999888,
			},
			// 模拟：同作品电影《李子洲》英文别名识别返回同 TMDB#1561921
			"li zizhou": {
				Type:   domain.MediaTypeMovie,
				Title:  "李子洲",
				Year:   "2025",
				TMDBID: 1561921,
			},
		},
	}
	dl := &captureSubscribeDispatcher{}
	sc := NewSubscribeChain(SubscribeChainDeps{
		Repo:       repo,
		Recognizer: rec,
		MediaChain: NewMediaChain(rec, metaGW),
		Dispatcher: dl,
	})

	// 1. RSS 匹配层回归：全部 6 例真实生产误下均不得命中对应电影订阅
	subHappy := &SubscribeRecord{ID: 486, Name: "生日快乐", Year: "2025", Type: domain.MediaTypeMovie, TMDBID: 1303034}
	subLi := &SubscribeRecord{ID: 109, Name: "李子洲", Year: "2025", Type: domain.MediaTypeMovie, TMDBID: 1561921}
	subFire := &SubscribeRecord{ID: 124, Name: "火种", Year: "2025", Type: domain.MediaTypeMovie, TMDBID: 1553498}
	subAv5 := &SubscribeRecord{ID: 519, Name: "复仇者联盟5", Year: "2026", Type: domain.MediaTypeMovie, TMDBID: 1003596}
	subLesMis := &SubscribeRecord{ID: 600, Name: "悲惨世界", Year: "2026", Type: domain.MediaTypeMovie, TMDBID: 1241803}

	makeRSSItem := func(title, desc, site string) indexer.SearchResultItem {
		p := metainfo.ParseTitle(title, desc)
		return indexer.SearchResultItem{
			Torrent: domain.TorrentInfo{Title: title, Description: desc, SiteName: site},
			Parsed:  p,
		}
	}

	if rssItemMatchesSubscribeWithAliases(subHappy, makeRSSItem(
		"Light of Dawn S01 2025 2160p WEB-DL H265 DDP2.0-OurTV",
		"官方国语中字人之初 / 血缘相对论 / 生日快乐 全18集 | 类型: 剧情",
		"我堡",
	), []string{"Happy Birthday"}) {
		t.Fatal("RSS 不应将电视剧《人之初》S01 匹配给电影《生日快乐》")
	}
	if rssItemMatchesSubscribeWithAliases(subLi, makeRSSItem(
		"IGNITE.2025.S01.Complete.1080p.30fps.KKTV.WEB-DL.AVC.AAC-QHstudIo",
		"合集",
		"春天",
	), []string{"Ignite"}) {
		t.Fatal("RSS 不应将日剧 IGNITE S01 匹配给电影《李子洲》")
	}
	if rssItemMatchesSubscribeWithAliases(subFire, makeRSSItem(
		"[光の影字幕组][牙狼~照耀黑暗之人][19][光 Hope][繁日双语][X264][1280x720][TVrip][MP4]",
		"制作人员：片源:NGB",
		"动漫花园",
	), []string{"Hope"}) {
		t.Fatal("RSS 不应将《牙狼》[19][光 Hope] TVrip 匹配给电影《火种》")
	}
	if rssItemMatchesSubscribeWithAliases(subAv5, makeRSSItem(
		"[DBD-Raws][4K_HDR][复仇者联盟/The Avengers][2160P][BDRip][HEVC-10bit][中英外挂][FLAC][MKV]",
		"片名：复仇者联盟/The Avengers",
		"动漫花园",
	), []string{"Avengers: Doomsday"}) {
		t.Fatal("RSS 不应将第一部无年份《复仇者联盟》匹配给《复仇者联盟5》(2026)")
	}
	if rssItemMatchesSubscribeWithAliases(subLesMis, makeRSSItem(
		"[有声读物][悲惨世界][MP3]", "", "北洋园",
	), nil) {
		t.Fatal("RSS 不应将有声读物 MP3 匹配给电影《悲惨世界》")
	}
	if rssItemMatchesSubscribeWithAliases(subLesMis, makeRSSItem(
		"[Les Misérables(Soundtrack) -《悲惨世界》原声大碟 ][悲惨世界][原声][FLAC]", "", "北洋园",
	), nil) {
		t.Fatal("RSS 不应将原声大碟 FLAC 匹配给电影《悲惨世界》")
	}

	// 2. ExecuteSubscribeSearch 端到端验证：
	//    同时送入 4 条坏候选（纯音频、剧集 S01、缺年份、以及连年份都相同且无 S01 但二次识别 TMDBID 冲突的异片）+ 1 条真片
	subID, err := sc.AddSubscribe(ctx, &SubscribeRecord{
		Name:   "李子洲",
		Year:   "2025",
		Type:   domain.MediaTypeMovie,
		TMDBID: 1561921,
	}, true, false)
	if err != nil {
		t.Fatalf("新建订阅失败: %v", err)
	}

	cands := []indexer.SearchResultItem{
		{Torrent: domain.TorrentInfo{Title: "[有声读物][李子洲][MP3]", InfoHash: "bad_audio"}},
		{Torrent: domain.TorrentInfo{Title: "IGNITE.2025.S01.Complete.1080p.WEB-DL-QHstudIo", InfoHash: "bad_tv"}},
		{Torrent: domain.TorrentInfo{Title: "Li.Zizhou.1080p.WEB-DL.H264-GROUP", InfoHash: "bad_noyear"}},
		// 同年且无 S01 的英文撞名异片 -> 触发 verifyCandidateSameWork 二次识别发现 TMDB#999888 != 1561921 并拦截
		{Torrent: domain.TorrentInfo{Title: "Ignite.2025.2160p.WEB-DL.H265-OtherGroup", InfoHash: "bad_diff_tmdb"}},
		// 真正同作品候选（经二次识别确认 TMDB#1561921 一致）-> 放行下单
		{Torrent: domain.TorrentInfo{Title: "Li.Zizhou.2025.2160p.WEB-DL.H265-ADWeb", InfoHash: "good_movie"}},
	}

	round, err := sc.ExecuteSubscribeSearch(ctx, subID, "manual", cands)
	if err != nil {
		t.Fatalf("ExecuteSubscribeSearch 失败: %v", err)
	}
	if round.SelectedCount != 1 {
		t.Fatalf("期望仅选中 1 条真正匹配的电影，实际 selected=%d candidates=%+v", round.SelectedCount, round.Candidates)
	}
	if len(dl.dispatched) != 1 || dl.dispatched[0].InfoHash != "good_movie" {
		t.Fatalf("期望仅推送 good_movie，实际推送=%+v", dl.dispatched)
	}

	// 验证二次识别拒绝原因已记入决策追踪卡
	foundDisambigReject := false
	for _, c := range round.Candidates {
		if c.InfoHash == "bad_diff_tmdb" && c.Outcome == "rejected_l1" && strings.Contains(c.Reason, "二次识别为另一部作品") {
			foundDisambigReject = true
		}
	}
	if !foundDisambigReject {
		t.Fatalf("期望 bad_diff_tmdb 因二次同作品识别冲突被拦截，实际决策=%+v", round.Candidates)
	}
}
