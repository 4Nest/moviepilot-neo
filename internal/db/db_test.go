package db_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func TestLegacySQLiteTakeoverBackupAndRollingLimit(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "user.db")

	// 1. 构造模拟存量 Python user.db（仅有旧表、不含 5 张新表，且保留 mediaserveritem.tvdbid VARCHAR 与中文 MediaType）
	rawConn, err := sql.Open("sqlite", "file:"+filepath.ToSlash(dbPath))
	if err != nil {
		t.Fatal(err)
	}
	legacySQL := []string{
		`CREATE TABLE "user" (id INTEGER PRIMARY KEY, name VARCHAR NOT NULL, hashed_password VARCHAR, is_active BOOLEAN, is_superuser BOOLEAN, is_otp BOOLEAN, otp_secret VARCHAR, settings TEXT, email VARCHAR, avatar VARCHAR, notification_identity VARCHAR(32) DEFAULT '')`,
		`INSERT INTO "user" (id, name, hashed_password, is_active, is_superuser, notification_identity) VALUES (1, 'admin', '$2b$12$dummyhash', 1, 1, 'ident001')`,
		`CREATE TABLE systemconfig (id INTEGER PRIMARY KEY, key VARCHAR, value TEXT)`,
		`INSERT INTO systemconfig (key, value) VALUES ('LegacyKey', '"keep_me"')`,
		`CREATE TABLE mediaserveritem (id INTEGER PRIMARY KEY, server VARCHAR, item_id VARCHAR, item_type VARCHAR, title VARCHAR, tvdbid VARCHAR)`,
		`INSERT INTO mediaserveritem (server, item_id, item_type, title, tvdbid) VALUES ('emby', 'it1', '电视剧', 'TestTV', 'tvdb-9981')`,
	}
	for _, stmt := range legacySQL {
		if _, err := rawConn.Exec(stmt); err != nil {
			t.Fatalf("构建存量测试库失败: %v", err)
		}
	}
	_ = rawConn.Close()

	// 2. 提前放置 3 份历史备份，验证首次接管新建第 4 份后自动滚动裁剪回 3 份
	for i := 1; i <= 3; i++ {
		oldBak := filepath.Join(tmpDir, "user.db.pre_neo_go.2025010"+string(rune('0'+i))+"_000000.bak")
		if err := os.WriteFile(oldBak, []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}
		ts := time.Date(2025, 1, i, 0, 0, 0, 0, time.UTC)
		_ = os.Chtimes(oldBak, ts, ts)
	}

	// 3. 接管挂载存量 user.db
	d, err := db.Open(ctx, db.Config{
		Type:           "sqlite",
		SQLitePath:     dbPath,
		WALEnable:      true,
		AutoBackupKeep: 3,
	})
	if err != nil {
		t.Fatalf("接管存量 user.db 失败: %v", err)
	}
	defer d.Close()

	if d.LastBackupPath == "" {
		t.Fatalf("首次接管不含扩展表的存量 user.db 必须触发自动在线备份")
	}
	if _, err := os.Stat(d.LastBackupPath); err != nil {
		t.Fatalf("备份文件不存在: %s (%v)", d.LastBackupPath, err)
	}

	// 检查滚动保留份数 <= 3
	entries, _ := os.ReadDir(tmpDir)
	bakCount := 0
	for _, e := range entries {
		if strings.Contains(e.Name(), ".pre_neo_go.") && strings.HasSuffix(e.Name(), ".bak") {
			bakCount++
		}
	}
	if bakCount != 3 {
		t.Fatalf("滚动备份应严格保留 3 份，实际=%d", bakCount)
	}

	// 4. 校验既有数据与列定义 100% 完好
	u, err := d.GetUserByName(ctx, "admin")
	if err != nil || u == nil || u.HashedPassword != "$2b$12$dummyhash" {
		t.Fatalf("存量用户读取损坏: u=%+v err=%v", u, err)
	}
	var tvdb string
	if err := d.QueryRow(ctx, `SELECT tvdbid FROM mediaserveritem WHERE item_id = ?`, "it1").Scan(&tvdb); err != nil || tvdb != "tvdb-9981" {
		t.Fatalf("存量 mediaserveritem.tvdbid VARCHAR 读取异常: tvdb=%q err=%v", tvdb, err)
	}
	val, ok, err := d.GetConfig(ctx, "LegacyKey")
	if err != nil || !ok || val != "keep_me" {
		t.Fatalf("存量 systemconfig 读取异常: val=%v ok=%v err=%v", val, ok, err)
	}

	// 5. 校验 WAL 截断可执行
	if err := d.WALTruncate(ctx); err != nil {
		t.Fatalf("WALTruncate 失败: %v", err)
	}
}

func TestStrmRecordMediaInfoZstdAndSafetyLock(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "neo.db")
	d, err := db.Open(ctx, db.Config{Type: "sqlite", SQLitePath: dbPath, WALEnable: true})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	// 1. 强断言：cloud_path 严禁写入 HTTP URL
	err = d.UpsertStrmRecord(ctx, &domain.StrmRecord{
		StrmPath:     "/strm/Movies/Dune.strm",
		MediaRelPath: "Movies/Dune.mkv",
		CloudPath:    "https://cdn.115.com/bad",
	})
	if !errors.Is(err, domain.ErrHTTPURLAsCloudPath) {
		t.Fatalf("应拦截 HTTP URL 写入 cloud_path，实际 err=%v", err)
	}

	// 2. 插入 transferhistory（未改列）+ strm_record(cloud_uploaded=true) 验证单次 SQL 保种安全锁
	res, err := d.Exec(ctx,
		`INSERT INTO transferhistory (src, dest, dest_storage, type, title, status, date) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		"/downloads/Dune.mkv", "/media/Movies/Dune.mkv", "local", string(domain.MediaTypeMovie), "沙丘", true, time.Now().Format("2006-01-02 15:04:05"),
	)
	if err != nil {
		t.Fatal(err)
	}
	tid, _ := res.LastInsertId()

	if err := d.UpsertStrmRecord(ctx, &domain.StrmRecord{
		StrmPath:         "/strm/Movies/Dune.strm",
		MediaRelPath:     "Movies/Dune.mkv",
		StorageSlug:      "u115",
		PickCode:         "abc123pick",
		ShareCode:        "sw1234",
		ShareReceiveCode: "xy99",
		CloudPath:        "/media/Movies/Dune.mkv",
		FileSize:         45000000000,
		Source:           "organize",
		TransferID:       &tid,
		CloudUploaded:    true,
	}); err != nil {
		t.Fatal(err)
	}

	safeItems, err := d.ListSafeTransferredItems(ctx)
	if err != nil || len(safeItems) != 1 || !safeItems[0].CloudUploaded || safeItems[0].StrmPath != "/strm/Movies/Dune.strm" {
		t.Fatalf("保种安全锁 JOIN 校验失败: items=%+v err=%v", safeItems, err)
	}

	// 3. 验证 strm_mediainfo_cache zstd 压缩率与无损还原
	streams := []domain.MediaStream{
		{Index: 0, Type: "Video", Codec: "hevc", Width: 3840, Height: 2160, BitDepth: 10, VideoRange: "HDR", VideoRangeType: "DOVIWithHDR10", DVProfile: 8},
		{Index: 1, Type: "Audio", Codec: "truehd", Language: "eng", Channels: 8, ChannelLayout: "7.1", IsDefault: true},
		{Index: 2, Type: "Subtitle", Codec: "ass", Language: "chi", Title: "简体特效"},
	}
	compressed, err := db.CompressMediaStreams(streams)
	if err != nil {
		t.Fatal(err)
	}
	if len(compressed) >= 400 {
		t.Fatalf("精简 MediaStreams 经 zstd 压缩后期望 <400B，实际=%dB", len(compressed))
	}

	if err := d.UpsertStrmMediaInfo(ctx, &domain.StrmMediaInfo{
		StorageSlug:  "u115",
		MediaKey:     "abc123pick",
		MediaRelPath: "Movies/Dune.mkv",
		PickCode:     "abc123pick",
		FileSize:     45000000000,
		Container:    "mkv",
		RuntimeTicks: 93000000000,
		VideoRange:   "DoVi",
		DVProfile:    "8",
		Streams:      streams,
		ProbedSource: "local_ingest",
		ProbeStatus:  "ready",
	}); err != nil {
		t.Fatal(err)
	}
	gotMI, err := d.GetStrmMediaInfo(ctx, "u115", "abc123pick")
	if err != nil || gotMI == nil || len(gotMI.Streams) != 3 || gotMI.Streams[0].DVProfile != 8 {
		t.Fatalf("MediaInfo 缓存解压还原异常: got=%+v err=%v", gotMI, err)
	}

	// 4. 验证读写分离双池并发零 SQLITE_BUSY
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				if idx%2 == 0 {
					_ = d.SetConfig(ctx, "concurrent_key", map[string]int{"i": idx, "j": j})
				} else {
					_, _, _ = d.GetConfig(ctx, "concurrent_key")
					_, _ = d.GetStrmByPickCode(ctx, "u115", "abc123pick")
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestPostgresRebind(t *testing.T) {
	in := `SELECT * FROM systemconfig WHERE key = ? AND note != 'why? ''really?''' AND id > ?`
	got := db.RebindForDialect(db.DialectPostgres, in)
	want := `SELECT * FROM systemconfig WHERE key = $1 AND note != 'why? ''really?''' AND id > $2`
	if got != want {
		t.Fatalf("PostgreSQL Rebind 错位:\ngot:  %s\nwant: %s", got, want)
	}
	if db.RebindForDialect(db.DialectSQLite, in) != in {
		t.Fatalf("SQLite 方言不应改写占位符")
	}
}

func TestTransferHistoryWildcardStatusSizeAndMovieE00Sanitize(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "history.db")
	d, err := db.Open(ctx, db.Config{
		Type:       "sqlite",
		SQLitePath: dbPath,
		WALEnable:  true,
	})
	if err != nil {
		t.Fatalf("Open 失败: %v", err)
	}
	defer d.Close()

	// 创建真实本地文件用于验证 os.Stat 兜底回填体积
	realMovieDest := filepath.Join(tmpDir, "Your.Name.2016.mkv")
	movieBytes := make([]byte, 4096)
	if err := os.WriteFile(realMovieDest, movieBytes, 0o600); err != nil {
		t.Fatalf("写入测试视频文件失败: %v", err)
	}

	// 插入 3 条历史：1 条带脏 E00 且无 src_fileitem 的电影、1 条带 src_fileitem.size 的成功剧集、1 条失败记录
	if _, err := d.Exec(ctx,
		`INSERT INTO transferhistory (src, src_storage, dest, dest_storage, mode, type, category, title, year, episodes, status, date)
		 VALUES (?, 'local', ?, 'local', 'link', '电影', '动画电影', '你的名字。', '2016', 'E00', 1, '2026-12-10 15:51:00')`,
		"/downloads/Your.Name.2016.mkv", realMovieDest,
	); err != nil {
		t.Fatalf("插入电影历史失败: %v", err)
	}
	if _, err := d.Exec(ctx,
		`INSERT INTO transferhistory (src, src_storage, src_fileitem, dest, dest_storage, mode, type, category, title, year, seasons, episodes, status, date)
		 VALUES (?, 'local', ?, ?, 'local', 'link', '电视剧', '日番', '死神', '2004', 'S02', 'E42', 1, '2026-12-10 16:00:00')`,
		"/downloads/Bleach.S02E42.mkv", `{"size":941455769}`, "/media/日番/死神/S02E42.mkv",
	); err != nil {
		t.Fatalf("插入剧集历史失败: %v", err)
	}
	if _, err := d.Exec(ctx,
		`INSERT INTO transferhistory (src, src_storage, dest, dest_storage, mode, type, category, title, status, errmsg, date)
		 VALUES (?, 'local', '', 'local', 'move', '电视剧', '日韩剧', '政盗鲁邦', 0, '未匹配到媒体信息', '2026-12-10 16:05:00')`,
		"/downloads/Lupin.S01E09.mkv",
	); err != nil {
		t.Fatalf("插入失败历史失败: %v", err)
	}

	// 1. 全量查询：验证电影 E00 被清洗、本地文件 os.Stat 回填 4096、src_fileitem.size 回填 941455769
	list, total, err := d.ListTransferHistory(ctx, "", nil, 1, 1000)
	if err != nil {
		t.Fatalf("ListTransferHistory 失败: %v", err)
	}
	if total != 3 || len(list) != 3 {
		t.Fatalf("期望 3 条，实际 total=%d len=%d", total, len(list))
	}
	var movieRow, tvRow *db.TransferHistoryView
	for i := range list {
		switch list[i].Title {
		case "你的名字。":
			movieRow = &list[i]
		case "死神":
			tvRow = &list[i]
		}
	}
	if movieRow == nil || movieRow.Episodes != "" || movieRow.Size != 4096 || movieRow.Category != "动画电影" {
		t.Fatalf("电影历史记录清洗/回填异常: %+v", movieRow)
	}
	if tvRow == nil || tvRow.Size != 941455769 || tvRow.Seasons != "S02" || tvRow.Episodes != "E42" {
		t.Fatalf("剧集历史记录体积异常: %+v", tvRow)
	}

	// 2. 通配符搜索：*名字? 命中电影
	wildList, wildTotal, err := d.ListTransferHistory(ctx, "*名字?", nil, 1, 50)
	if err != nil {
		t.Fatalf("通配符查询失败: %v", err)
	}
	if wildTotal != 1 || len(wildList) != 1 || wildList[0].Title != "你的名字。" {
		t.Fatalf("通配符 *名字? 期望命中《你的名字。》，实际 total=%d list=%+v", wildTotal, wildList)
	}

	// 3. 中文快捷状态搜索：「失败」与「成功」
	failList, failTotal, err := d.ListTransferHistory(ctx, "失败", nil, 1, 50)
	if err != nil || failTotal != 1 || len(failList) != 1 || failList[0].Status {
		t.Fatalf("中文状态搜索「失败」异常: total=%d list=%+v err=%v", failTotal, failList, err)
	}
	okList, okTotal, err := d.ListTransferHistory(ctx, "成功", nil, 1, 50)
	if err != nil || okTotal != 2 || len(okList) != 2 {
		t.Fatalf("中文状态搜索「成功」异常: total=%d len=%d err=%v", okTotal, len(okList), err)
	}

	// 4. 清空全部记录
	deleted, err := d.ClearTransferHistory(ctx)
	if err != nil || deleted != 3 {
		t.Fatalf("ClearTransferHistory 期望删除 3 条，实际 deleted=%d err=%v", deleted, err)
	}
	afterList, afterTotal, err := d.ListTransferHistory(ctx, "", nil, 1, 50)
	if err != nil || afterTotal != 0 || len(afterList) != 0 {
		t.Fatalf("清空后应无记录: total=%d len=%d err=%v", afterTotal, len(afterList), err)
	}
}
