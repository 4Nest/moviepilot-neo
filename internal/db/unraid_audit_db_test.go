package db_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/db"
)

func TestExtendedTablesNullableColumnsScanSafety(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "nullable.db")
	d, err := db.Open(ctx, db.Config{Type: "sqlite", SQLitePath: dbPath, WALEnable: true})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// 1. cloud_file_cache 全部可空列写入 NULL
	if _, err := d.Exec(ctx,
		`INSERT INTO cloud_file_cache (storage_slug, remote_file_id, parent_cid, pick_code, cloud_path, sha1, file_size, is_dir)
		 VALUES (?, ?, NULL, NULL, ?, NULL, NULL, ?)`,
		"u115", "rf-1", "/Movies/Dune.mkv", false,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(ctx,
		`INSERT INTO cloud_file_cache (storage_slug, remote_file_id, parent_cid, pick_code, cloud_path, sha1, file_size, is_dir)
		 VALUES (?, ?, ?, NULL, ?, NULL, NULL, ?)`,
		"u115", "rf-2", "dir-1", "/Movies/Sub.ass", false,
	); err != nil {
		t.Fatal(err)
	}

	c1, err := d.GetCloudFileCacheByID(ctx, "u115", "rf-1")
	if err != nil || c1 == nil || c1.RemoteFileID != "rf-1" || c1.ParentCID != "" || c1.PickCode != "" || c1.SHA1 != "" || c1.FileSize != 0 {
		t.Fatalf("GetCloudFileCacheByID NULL Scan 异常: rec=%+v err=%v", c1, err)
	}
	c2, err := d.GetCloudFileCacheByPath(ctx, "u115", "/Movies/Dune.mkv")
	if err != nil || c2 == nil || c2.RemoteFileID != "rf-1" {
		t.Fatalf("GetCloudFileCacheByPath NULL Scan 异常: rec=%+v err=%v", c2, err)
	}
	children, err := d.ListCloudFileCacheChildren(ctx, "u115", "dir-1")
	if err != nil || len(children) != 1 || children[0].PickCode != "" || children[0].FileSize != 0 {
		t.Fatalf("ListCloudFileCacheChildren NULL Scan 异常: list=%+v err=%v", children, err)
	}

	// 2. offline_task_track 全部可空列写入 NULL
	if _, err := d.Exec(ctx,
		`INSERT INTO offline_task_track (storage_slug, info_hash, name, wp_path_id, target_cid, status, percent, transfer_state, retries, last_error)
		 VALUES (?, ?, NULL, NULL, NULL, NULL, NULL, ?, ?, NULL)`,
		"u115", "deadbeef01", "pending", 0,
	); err != nil {
		t.Fatal(err)
	}
	ot, err := d.GetOfflineTaskTrack(ctx, "u115", "deadbeef01")
	if err != nil || ot == nil || ot.InfoHash != "deadbeef01" || ot.Name != "" || ot.Percent != 0 || ot.LastError != "" {
		t.Fatalf("GetOfflineTaskTrack NULL Scan 异常: rec=%+v err=%v", ot, err)
	}
	ots, err := d.ListOfflineTaskTracks(ctx, "u115")
	if err != nil || len(ots) != 1 || ots[0].TargetCID != "" {
		t.Fatalf("ListOfflineTaskTracks NULL Scan 异常: list=%+v err=%v", ots, err)
	}

	// 3. emby_delete_confirm 全部可空列写入 NULL
	res, err := d.Exec(ctx,
		`INSERT INTO emby_delete_confirm (server_name, item_id, item_name, item_path, cloud_path, strm_path, event_raw, status, tg_msg_id)
		 VALUES (?, ?, NULL, NULL, NULL, NULL, NULL, ?, NULL)`,
		"emby-main", "item-1", "pending",
	)
	if err != nil {
		t.Fatal(err)
	}
	delID, _ := res.LastInsertId()
	dc, err := d.GetEmbyDeleteConfirmByID(ctx, delID)
	if err != nil || dc == nil || dc.ItemID != "item-1" || dc.ItemName != "" || dc.TGMsgID != "" || dc.EventRaw != "" {
		t.Fatalf("GetEmbyDeleteConfirmByID NULL Scan 异常: rec=%+v err=%v", dc, err)
	}
	dcs, err := d.ListEmbyDeleteConfirms(ctx, "pending")
	if err != nil || len(dcs) != 1 || dcs[0].CloudPath != "" {
		t.Fatalf("ListEmbyDeleteConfirms NULL Scan 异常: list=%+v err=%v", dcs, err)
	}
}

func TestCountMediaServerItemsDedupAcrossServers(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "ms_dedup.db")
	d, err := db.Open(ctx, db.Config{Type: "sqlite", SQLitePath: dbPath, WALEnable: true})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	rows := []struct {
		server   string
		itemID   string
		itemType string
		title    string
		tmdbID   any
	}{
		// 同一部电影同时存在于 Emby 与 PLEX（且 item_type 与译名写法不同），必须只计 1 部
		{"Emby", "e-m1", "电影", "搏击俱乐部", 550},
		{"PLEX", "p-m1", "Movie", "Fight Club", 550},
		// 另一部仅有单边存在的电影
		{"Emby", "e-m2", "电影", "盗梦空间", 27205},
		// 同一部电视剧同时存在于 Emby 与 PLEX（且同 tmdbid=100 与电影不冲突场景：电影 tmdbid=100 vs 剧集 tmdbid=100）
		{"Emby", "e-tv1", "电视剧", "权力的游戏", 1399},
		{"PLEX", "p-tv1", "Series", "Game of Thrones", 1399},
		{"Emby", "e-m-sameid", "Movie", "Movie 100", 100},
		{"Emby", "e-tv-sameid", "TV", "TV 100", 100},
		// 无 TMDBID（NULL / 0 / 空串）场景：不同片名不应被折叠为 tmdb:0，双服同片名应去重
		{"Emby", "e-no1", "电影", "独立短片A", nil},
		{"PLEX", "p-no1", "电影", "独立短片A", 0},
		{"Emby", "e-no2", "电影", "独立短片B", ""},
		// Episode 单集记录不应计入电影或剧集总数
		{"Emby", "e-ep1", "Episode", "S01E01", 9999},
	}
	for _, r := range rows {
		if _, err := d.Exec(ctx,
			`INSERT INTO mediaserveritem (server, item_id, item_type, title, tmdbid) VALUES (?, ?, ?, ?, ?)`,
			r.server, r.itemID, r.itemType, r.title, r.tmdbID,
		); err != nil {
			t.Fatal(err)
		}
	}

	movies, tvs, err := d.CountMediaServerItems(ctx)
	if err != nil {
		t.Fatalf("CountMediaServerItems 失败: %v", err)
	}
	// 期望电影：550(1) + 27205(1) + 100(1) + 独立短片A(1) + 独立短片B(1) = 5
	// 期望剧集：1399(1) + 100(1) = 2
	if movies != 5 || tvs != 2 {
		t.Fatalf("双媒体服去重统计结果异常: got movies=%d tvs=%d, want movies=5 tvs=2", movies, tvs)
	}
}
