package chain

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/indexer"
)

type unraidAuditPassFilter struct{}

func (f *unraidAuditPassFilter) Evaluate(_ context.Context, _ string, _ *domain.ParsedMedia, _ *domain.TorrentInfo) (*domain.FilterDecision, error) {
	return &domain.FilterDecision{
		Passed:          true,
		TierCount:       1,
		TierIndex:       0,
		EncodedPriority: 2500,
	}, nil
}

type unraidAuditStubRecognizer struct {
	parseFn func(title, subtitle string) *domain.ParsedMedia
}

func (r *unraidAuditStubRecognizer) Parse(_ context.Context, title, subtitle string, _ []string, _ bool) (*domain.ParsedMedia, error) {
	if r.parseFn != nil {
		return r.parseFn(title, subtitle), nil
	}
	return &domain.ParsedMedia{Title: title}, nil
}

func (r *unraidAuditStubRecognizer) ParseBatch(ctx context.Context, items []domain.RecognizeInput) ([]*domain.ParsedMedia, error) {
	out := make([]*domain.ParsedMedia, len(items))
	for i, it := range items {
		p, err := r.Parse(ctx, it.Title, it.Subtitle, it.DirChain, it.IsFile)
		if err != nil {
			return nil, err
		}
		out[i] = p
	}
	return out, nil
}

// TestUnraidAudit_MovieRSSSeriesAndDescriptionGuard 验证 P0-#3：
// 1. 电影订阅 #514 "试探" 严防误匹配带 S01 / 全110集 / MediaTypeTV 等特征的短剧或剧集；
// 2. 停止拼接 Description 剧情简介做裸子串匹配，彻底拦截“陌生试探到彼此信任”等简介或长标题撞词；
// 3. 极短片名（中文 ≤3 字 / 英文 ≤4 字符）需解析片名精确相等或标题词边界命中，且不误伤正常电影/剧集 RSS 订阅。
func TestUnraidAudit_MovieRSSSeriesAndDescriptionGuard(t *testing.T) {
	movieSub := &SubscribeRecord{
		ID:     514,
		Name:   "试探",
		Type:   domain.MediaTypeMovie,
		Season: 0,
		State:  SubscribeStateRunning,
	}

	s1, e1 := 1, 1
	cases := []struct {
		name string
		sub  *SubscribeRecord
		item indexer.SearchResultItem
		want bool
	}{
		{
			name: "生产实证_短剧含S01与全110集及简介含试探_必须拦截",
			sub:  movieSub,
			item: indexer.SearchResultItem{
				Torrent: domain.TorrentInfo{
					Title:       "冷面丈夫宠成宝八零喜事多三季 S01 2025 1080p 全110集",
					Description: "男女主在时代浪潮中从陌生试探到彼此信任的甜蜜故事",
				},
				Parsed: &domain.ParsedMedia{
					Type:        domain.MediaTypeTV,
					Title:       "冷面丈夫宠成宝八零喜事多三季",
					BeginSeason: &s1,
					EpisodeList: []int{1, 2, 110},
				},
			},
			want: false,
		},
		{
			name: "仅简介撞词但标题不含片名_必须拦截",
			sub:  movieSub,
			item: indexer.SearchResultItem{
				Torrent: domain.TorrentInfo{
					Title:       "Some.Other.Movie.2025.2160p.WEB-DL",
					Description: "关于一场危险试探与救赎的悬疑剧情简介",
				},
				Parsed: &domain.ParsedMedia{
					Type:  domain.MediaTypeMovie,
					Title: "Some Other Movie",
				},
			},
			want: false,
		},
		{
			name: "长标题中汉字无边界撞词_必须拦截",
			sub:  movieSub,
			item: indexer.SearchResultItem{
				Torrent: domain.TorrentInfo{
					Title: "从陌生试探到彼此信任.2025.1080p.WEB-DL",
				},
				Parsed: &domain.ParsedMedia{
					Type:  domain.MediaTypeMovie,
					Title: "从陌生试探到彼此信任",
				},
			},
			want: false,
		},
		{
			name: "电影订阅遇到S01E01/EP01/第1季/全集标识_即使同名也必须拦截",
			sub:  movieSub,
			item: indexer.SearchResultItem{
				Torrent: domain.TorrentInfo{
					Title: "试探 S01E01 2025 1080p WEB-DL",
				},
				Parsed: &domain.ParsedMedia{
					Type:         domain.MediaTypeMovie,
					Title:        "试探",
					BeginSeason:  &s1,
					BeginEpisode: &e1,
				},
			},
			want: false,
		},
		{
			name: "电影订阅遇到纯标题EP12标识_必须拦截",
			sub:  movieSub,
			item: indexer.SearchResultItem{
				Torrent: domain.TorrentInfo{
					Title: "试探 EP12 2025 1080p",
				},
			},
			want: false,
		},
		{
			name: "电影订阅遇到纯标题第1季标识_必须拦截",
			sub:  movieSub,
			item: indexer.SearchResultItem{
				Torrent: domain.TorrentInfo{
					Title: "试探 第1季 2025 1080p",
				},
			},
			want: false,
		},
		{
			name: "电影订阅遇到真实电影标题词边界命中_必须放行",
			sub:  movieSub,
			item: indexer.SearchResultItem{
				Torrent: domain.TorrentInfo{
					Title: "试探.2025.2160p.WEB-DL.H265-ADWeb",
				},
				Parsed: &domain.ParsedMedia{
					Type:  domain.MediaTypeMovie,
					Title: "试探",
				},
			},
			want: true,
		},
		{
			name: "电影订阅英文主标题+解析CNName精确匹配_必须放行",
			sub:  movieSub,
			item: indexer.SearchResultItem{
				Torrent: domain.TorrentInfo{
					Title:       "The.Test.2025.2160p.WEB-DL",
					Description: "试探 | 中文字幕",
				},
				Parsed: &domain.ParsedMedia{
					Type:   domain.MediaTypeMovie,
					Title:  "The Test",
					CNName: "试探",
				},
			},
			want: true,
		},
		{
			name: "英文极短片名Her不可误命中Hero或There",
			sub: &SubscribeRecord{
				ID:     515,
				Name:   "Her",
				Type:   domain.MediaTypeMovie,
				Season: 0,
			},
			item: indexer.SearchResultItem{
				Torrent: domain.TorrentInfo{
					Title: "Hero.2002.1080p.BluRay.x264",
				},
				Parsed: &domain.ParsedMedia{
					Type:  domain.MediaTypeMovie,
					Title: "Hero",
				},
			},
			want: false,
		},
		{
			name: "英文极短片名Her词边界命中_必须放行",
			sub: &SubscribeRecord{
				ID:     515,
				Name:   "Her",
				Type:   domain.MediaTypeMovie,
				Season: 0,
			},
			item: indexer.SearchResultItem{
				Torrent: domain.TorrentInfo{
					Title: "Her.2013.2160p.WEB-DL.DDP5.1",
				},
				Parsed: &domain.ParsedMedia{
					Type:  domain.MediaTypeMovie,
					Title: "Her",
				},
			},
			want: true,
		},
		{
			name: "剧集短片名信号正常命中S02E01",
			sub: &SubscribeRecord{
				ID:     516,
				Name:   "信号",
				Type:   domain.MediaTypeTV,
				Season: 2,
			},
			item: indexer.SearchResultItem{
				Torrent: domain.TorrentInfo{
					Title: "信号.S02E01.2025.1080p.WEB-DL",
				},
				Parsed: &domain.ParsedMedia{
					Type:         domain.MediaTypeTV,
					Title:        "信号",
					BeginSeason:  ptrInt(2),
					BeginEpisode: ptrInt(1),
				},
			},
			want: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := rssItemMatchesSubscribe(tc.sub, tc.item)
			if got != tc.want {
				t.Fatalf("%s: got=%v want=%v", tc.name, got, tc.want)
			}
		})
	}
}

// TestUnraidAudit_ProcessRSSBatchShortDramaBlockedEndToEnd 端到端验证 ProcessRSSBatch 拦截短剧误推送，放行真电影。
func TestUnraidAudit_ProcessRSSBatchShortDramaBlockedEndToEnd(t *testing.T) {
	ctx := context.Background()
	_, subRepo, closeDB := openFix2KChainDB(t)
	defer closeDB()

	disp := &fix2kCaptureDispatcher{}
	recog := &unraidAuditStubRecognizer{
		parseFn: func(title, _ string) *domain.ParsedMedia {
			if strings.Contains(title, "八零喜事多") {
				s1 := 1
				return &domain.ParsedMedia{
					Type:        domain.MediaTypeTV,
					Title:       "冷面丈夫宠成宝八零喜事多三季",
					BeginSeason: &s1,
					EpisodeList: []int{1, 2},
				}
			}
			return &domain.ParsedMedia{
				Type:  domain.MediaTypeMovie,
				Title: "试探",
			}
		},
	}
	sc := NewSubscribeChain(SubscribeChainDeps{
		Repo:       subRepo,
		Dispatcher: disp,
		Recognizer: recog,
		Filter:     &unraidAuditPassFilter{},
	})

	_, err := sc.AddSubscribe(ctx, &SubscribeRecord{
		Name:   "试探",
		Type:   domain.MediaTypeMovie,
		TMDBID: 951400,
		Season: 0,
		State:  SubscribeStateRunning,
	}, true, false)
	if err != nil {
		t.Fatalf("AddSubscribe 失败: %v", err)
	}

	// 1. 投喂撞词短剧（标题含 S01 全110集，简介含“试探”） -> 必须 0 命中
	matched1, err := sc.ProcessRSSBatch(ctx, []domain.TorrentInfo{
		{
			Title:       "冷面丈夫宠成宝八零喜事多三季 S01 1080p 全110集",
			Description: "两人从陌生试探到彼此信任",
			InfoHash:    "short_drama_110_hash",
			SiteName:    "憨憨",
			Seeders:     50,
		},
	})
	if err != nil || matched1 != 0 || len(disp.snapshot()) != 0 {
		t.Fatalf("电影订阅绝不能被短剧 RSS 触发下单: matched=%d calls=%d err=%v", matched1, len(disp.snapshot()), err)
	}

	// 2. 投喂真实电影“试探” -> 正常下单 1 条
	matched2, err := sc.ProcessRSSBatch(ctx, []domain.TorrentInfo{
		{
			Title:       "试探.2025.2160p.WEB-DL.H265",
			Description: "试探 2025 正片",
			InfoHash:    "real_movie_probe_hash",
			SiteName:    "Audiences",
			Seeders:     25,
		},
	})
	if err != nil || matched2 != 1 || len(disp.snapshot()) != 1 {
		t.Fatalf("真实电影 RSS 应正常命中下单 1 条: matched=%d calls=%d err=%v", matched2, len(disp.snapshot()), err)
	}
}

// TestUnraidAudit_DownloadFailurePythonTimeFormats 验证 P2-#12：
// IsDownloadBlacklisted 兼容存量 Python "2006-01-02 15:04:05" / "2006-01-02T15:04:05" 与 RFC3339 时间格式。
func TestUnraidAudit_DownloadFailurePythonTimeFormats(t *testing.T) {
	ctx := context.Background()
	database, err := db.Open(ctx, db.Config{
		Type:       "sqlite",
		SQLitePath: filepath.Join(t.TempDir(), "user.db"),
		WALEnable:  true,
	})
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer database.Close()

	repo := NewDBSubscribeRepository(database)
	now := time.Now()
	futureLocal := now.Add(2 * time.Hour)
	pastLocal := now.Add(-2 * time.Hour)

	rows := []struct {
		fp        string
		nextRetry string
		want      bool
	}{
		{
			fp:        "py_space_active",
			nextRetry: futureLocal.Format("2006-01-02 15:04:05"),
			want:      true,
		},
		{
			fp:        "py_space_expired",
			nextRetry: pastLocal.Format("2006-01-02 15:04:05"),
			want:      false,
		},
		{
			fp:        "py_iso_active",
			nextRetry: futureLocal.Format("2006-01-02T15:04:05"),
			want:      true,
		},
		{
			fp:        "py_iso_expired",
			nextRetry: pastLocal.Format("2006-01-02T15:04:05"),
			want:      false,
		},
		{
			fp:        "go_rfc3339_active",
			nextRetry: now.UTC().Add(2 * time.Hour).Format(time.RFC3339),
			want:      true,
		},
		{
			fp:        "invalid_fmt",
			nextRetry: "not-a-timestamp",
			want:      false,
		},
	}

	for _, r := range rows {
		if _, err := database.Exec(ctx,
			`INSERT INTO downloadfailure (fingerprint, torrent_name, error_message, retry_count, first_failed_at, last_failed_at, next_retry_at)
			 VALUES (?, ?, ?, 1, ?, ?, ?)`,
			r.fp, "Test", "python legacy error",
			pastLocal.Format("2006-01-02 15:04:05"),
			pastLocal.Format("2006-01-02 15:04:05"),
			r.nextRetry,
		); err != nil {
			t.Fatalf("插入 downloadfailure (%s) 失败: %v", r.fp, err)
		}

		got, err := repo.IsDownloadBlacklisted(ctx, r.fp, now)
		if err != nil {
			t.Fatalf("IsDownloadBlacklisted(%s) 返回错误: %v", r.fp, err)
		}
		if got != r.want {
			t.Fatalf("IsDownloadBlacklisted(%s, next=%q): got=%v want=%v", r.fp, r.nextRetry, got, r.want)
		}
	}
}
