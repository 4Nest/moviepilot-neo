package chain

import (
	"context"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/indexer"
)

// TestSeason2AbsoluteEpisodeOffsetRSSMatching 验证 S02+ 配置 EpisodeOffset 的番剧订阅：
// 1. 无季号绝对集数（如 - 11 / - 12，EP-10 映射为 1 / 2）在 RSS 匹配与季号校验中精准放行；
// 2. 无季号前季旧集（如 - 01 / - 10，EP-10 映射 <= 0）与显式 S01 种子仍被严格拦截；
// 3. 无集号合集不因 EpisodeOffset 放行，避免误下 S01 整季包。
func TestSeason2AbsoluteEpisodeOffsetRSSMatching(t *testing.T) {
	sub := &SubscribeRecord{
		ID:            601,
		Name:          "鬼灭之刃",
		Year:          "2019",
		Type:          domain.MediaTypeTV,
		TMDBID:        85937,
		Season:        2,
		TotalEpisode:  2,
		StartEpisode:  1,
		EpisodeOffset: "EP-10",
		State:         SubscribeStateRunning,
	}

	ep1 := 1
	ep10 := 10
	ep11 := 11
	ep12 := 12
	s1 := 1
	s2 := 2

	cases := []struct {
		name      string
		tor       domain.TorrentInfo
		parsed    *domain.ParsedMedia
		wantMatch bool
	}{
		{
			name: "无季号绝对集数11经EP-10映射为S02E01应放行",
			tor: domain.TorrentInfo{
				Title: "[LoliHouse] 鬼灭之刃 / Kimetsu no Yaiba - 11 [WebRip 1080p HEVC-10bit AAC]",
			},
			parsed: &domain.ParsedMedia{
				Title:        "鬼灭之刃",
				CNName:       "鬼灭之刃",
				Type:         domain.MediaTypeTV,
				BeginEpisode: &ep11,
			},
			wantMatch: true,
		},
		{
			name: "无季号绝对集数12经EP-10映射为S02E02应放行",
			tor: domain.TorrentInfo{
				Title: "[LoliHouse] 鬼灭之刃 / Kimetsu no Yaiba - 12 [WebRip 1080p HEVC-10bit AAC]",
			},
			parsed: &domain.ParsedMedia{
				Title:        "鬼灭之刃",
				CNName:       "鬼灭之刃",
				Type:         domain.MediaTypeTV,
				BeginEpisode: &ep12,
			},
			wantMatch: true,
		},
		{
			name: "无季号绝对集数01经EP-10映射为负数必须拦截",
			tor: domain.TorrentInfo{
				Title: "[LoliHouse] 鬼灭之刃 / Kimetsu no Yaiba - 01 [WebRip 1080p HEVC-10bit AAC]",
			},
			parsed: &domain.ParsedMedia{
				Title:        "鬼灭之刃",
				CNName:       "鬼灭之刃",
				Type:         domain.MediaTypeTV,
				BeginEpisode: &ep1,
			},
			wantMatch: false,
		},
		{
			name: "无季号绝对集数10经EP-10映射为0必须拦截",
			tor: domain.TorrentInfo{
				Title: "[LoliHouse] 鬼灭之刃 / Kimetsu no Yaiba - 10 [WebRip 1080p HEVC-10bit AAC]",
			},
			parsed: &domain.ParsedMedia{
				Title:        "鬼灭之刃",
				CNName:       "鬼灭之刃",
				Type:         domain.MediaTypeTV,
				BeginEpisode: &ep10,
			},
			wantMatch: false,
		},
		{
			name: "显式标注S01即使集数为11也必须拦截",
			tor: domain.TorrentInfo{
				Title: "[LoliHouse] 鬼灭之刃 S01E11 [WebRip 1080p HEVC-10bit AAC]",
			},
			parsed: &domain.ParsedMedia{
				Title:        "鬼灭之刃",
				CNName:       "鬼灭之刃",
				Type:         domain.MediaTypeTV,
				BeginSeason:  &s1,
				BeginEpisode: &ep11,
			},
			wantMatch: false,
		},
		{
			name: "无季号无集号合集不可放行防误下S01合集",
			tor: domain.TorrentInfo{
				Title: "[LoliHouse] 鬼灭之刃 / Kimetsu no Yaiba [合集][WebRip 1080p]",
			},
			parsed: &domain.ParsedMedia{
				Title:  "鬼灭之刃",
				CNName: "鬼灭之刃",
				Type:   domain.MediaTypeTV,
			},
			wantMatch: false,
		},
		{
			name: "显式标注S02E01应正常放行",
			tor: domain.TorrentInfo{
				Title: "[LoliHouse] 鬼灭之刃 S02E01 [WebRip 1080p]",
			},
			parsed: &domain.ParsedMedia{
				Title:        "鬼灭之刃",
				CNName:       "鬼灭之刃",
				Type:         domain.MediaTypeTV,
				BeginSeason:  &s2,
				BeginEpisode: &ep1,
			},
			wantMatch: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			okSeason, reason := checkSeasonOnly(sub, tc.tor, tc.parsed)
			if okSeason != tc.wantMatch {
				t.Fatalf("checkSeasonOnly() = (%v, %q), want %v", okSeason, reason, tc.wantMatch)
			}
			rssMatched := rssItemMatchesSubscribeWithAliases(sub, indexer.SearchResultItem{
				Torrent: tc.tor,
				Parsed:  tc.parsed,
			}, []string{"Kimetsu no Yaiba"})
			if rssMatched != tc.wantMatch {
				t.Fatalf("rssItemMatchesSubscribeWithAliases() = %v, want %v", rssMatched, tc.wantMatch)
			}
		})
	}

	// 验证零偏移/恒等偏移 (EP+0) 绝不会放行无季号老种闯入 S02
	zeroOffsetSub := *sub
	zeroOffsetSub.EpisodeOffset = "EP+0"
	if okZero, _ := checkSeasonOnly(&zeroOffsetSub, domain.TorrentInfo{Title: "Signal.2016.2160p.BluRay-BiVerse"}, &domain.ParsedMedia{
		Title:        "Signal",
		Type:         domain.MediaTypeTV,
		BeginEpisode: &ep1,
	}); okZero {
		t.Fatalf("EpisodeOffset=EP+0 时无季号老种不应放行进入 S02")
	}

	// 验证 ApplyEpisodeOffset 导出行为
	got := ApplyEpisodeOffset("EP-10", []int{9, 10, 11, 12})
	if len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("ApplyEpisodeOffset(EP-10, [9,10,11,12]) = %v, want [1 2]", got)
	}
	_ = context.Background()
}
