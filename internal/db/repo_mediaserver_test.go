package db

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func TestMediaServerItemUpsertAndPresenceQuery(t *testing.T) {
	ctx := context.Background()
	d, err := Open(ctx, Config{
		Type:       "sqlite",
		SQLitePath: filepath.Join(t.TempDir(), "ms.db"),
		WALEnable:  true,
	})
	if err != nil {
		t.Fatalf("打开 SQLite 失败: %v", err)
	}
	defer func() { _ = d.Close() }()

	if err := d.UpsertMediaServerItems(ctx, []MediaServerItemRow{
		{
			Server:   "Emby",
			Library:  "电影",
			ItemID:   "mv1",
			ItemType: "电影",
			Title:    "星际穿越",
			Year:     "2014",
			TMDBID:   157336,
			IMDBID:   "tt0816692",
		},
		{
			Server:     "Emby",
			Library:    "动漫",
			ItemID:     "tv1",
			ItemType:   "电视剧",
			Title:      "吞噬星空",
			Year:       "2020",
			TMDBID:     101172,
			SeasonInfo: map[int][]int{1: {1, 2, 3, 4, 5}},
		},
	}); err != nil {
		t.Fatalf("UpsertMediaServerItems 失败: %v", err)
	}

	mvPres, err := d.QueryMediaServerPresence(ctx, domain.MediaTypeMovie, 157336, "", "星际穿越", "2014")
	if err != nil || !mvPres.MovieExists {
		t.Fatalf("期望查询到电影已存在: pres=%+v err=%v", mvPres, err)
	}

	tvPres, err := d.QueryMediaServerPresence(ctx, domain.MediaTypeTV, 101172, "", "吞噬星空", "2020")
	if err != nil || !reflect.DeepEqual(tvPres.SeasonEpisodes[1], []int{1, 2, 3, 4, 5}) {
		t.Fatalf("期望查询到剧集 S01 [1..5]: pres=%+v err=%v", tvPres, err)
	}

	// 验证同 (server, item_id) 覆盖更新
	if err := d.UpsertMediaServerItems(ctx, []MediaServerItemRow{
		{
			Server:     "Emby",
			Library:    "动漫",
			ItemID:     "tv1",
			ItemType:   "电视剧",
			Title:      "吞噬星空",
			Year:       "2020",
			TMDBID:     101172,
			SeasonInfo: map[int][]int{1: {1, 2, 3, 4, 5, 6}},
		},
	}); err != nil {
		t.Fatalf("UpsertMediaServerItems 更新失败: %v", err)
	}
	tvPres2, err := d.QueryMediaServerPresence(ctx, domain.MediaTypeTV, 101172, "", "", "")
	if err != nil || !reflect.DeepEqual(tvPres2.SeasonEpisodes[1], []int{1, 2, 3, 4, 5, 6}) {
		t.Fatalf("期望 Upsert 后更新为 [1..6]: pres=%+v err=%v", tvPres2, err)
	}

	// 验证近期整理成功记录兜底解析 S01 / E07-E09
	_, err = d.Exec(ctx, `INSERT INTO transferhistory (src, dest, mode, type, title, year, tmdbid, seasons, episodes, status, date) VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		"/src/ep.mkv", "/dest/ep.mkv", "copy", "电视剧", "吞噬星空", "2020", 101172, "S01", "E07-E09", true, time.Now().Format("2006-01-02 15:04:05"))
	if err != nil {
		t.Fatalf("插入 transferhistory 失败: %v", err)
	}
	tfPres, err := d.QueryRecentTransferPresence(ctx, domain.MediaTypeTV, 101172, time.Now().Add(-time.Hour))
	if err != nil || !reflect.DeepEqual(tfPres.SeasonEpisodes[1], []int{7, 8, 9}) {
		t.Fatalf("期望解析近期整理集号 [7,8,9]: pres=%+v err=%v", tfPres, err)
	}
}
