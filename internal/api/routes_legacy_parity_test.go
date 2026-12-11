package api_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/api"
	"github.com/4Nest/moviepilot-neo-go/internal/auth"
	"github.com/4Nest/moviepilot-neo-go/internal/cache"
	"github.com/4Nest/moviepilot-neo-go/internal/chain"
	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/downloader"
	"github.com/4Nest/moviepilot-neo-go/internal/eventbus"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
	"github.com/4Nest/moviepilot-neo-go/internal/mediaserver"
	"github.com/4Nest/moviepilot-neo-go/internal/metadata"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
)

// 1x1 有效 PNG 图片字节（用于海报下载与站点图标代理测试）
var samplePNGBytes = []byte{
	0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n',
	0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R',
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
	0x08, 0x02, 0x00, 0x00, 0x00, 0x90, 0x77, 0x53,
	0xde, 0x00, 0x00, 0x00, 0x0c, 'I', 'D', 'A',
	'T', 0x08, 0xd7, 0x63, 0xf8, 0xcf, 0xc0, 0x00,
	0x00, 0x03, 0x01, 0x01, 0x00, 0x18, 0xdd, 0x8d,
	0xb0, 0x00, 0x00, 0x00, 0x00, 'I', 'E', 'N',
	'D', 0xae, 0x42, 0x60, 0x82,
}

func TestLegacyParityAllEndpoints(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()

	// 1. Mock 远程图片服务（海报 + 站点图标 + 站点 RSS）
	var faviconHits atomic.Int32
	var receivedFavCookie atomic.Value
	remoteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/poster/frieren.jpg", "/poster/yourname.jpg":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(samplePNGBytes)
		case "/favicon.ico":
			faviconHits.Add(1)
			receivedFavCookie.Store(r.Header.Get("Cookie"))
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(samplePNGBytes)
		case "/rss.xml":
			w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0"><channel><title>MockPT</title>
<item>
  <title>Frieren.Beyond.Journeys.End.S01E01.1080p.WEB-DL</title>
  <description>葬送的芙莉莲 第01集 简繁字幕</description>
  <link>https://mockpt.test/details.php?id=101</link>
  <enclosure url="https://mockpt.test/download.php?id=101" length="1500000000" type="application/x-bittorrent"/>
  <pubDate>Tue, 10 Dec 2026 08:00:00 +0800</pubDate>
</item>
<item>
  <title>Your.Name.2016.2160p.UHD.BluRay</title>
  <description>你的名字 4K 蓝光原盘</description>
  <link>https://mockpt.test/details.php?id=102</link>
  <enclosure url="https://mockpt.test/download.php?id=102" length="45000000000" type="application/x-bittorrent"/>
  <pubDate>Tue, 10 Dec 2026 07:00:00 +0800</pubDate>
</item>
</channel></rss>`))
		case "/health-ok":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("pong"))
		case "/health-503":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			http.NotFound(w, r)
		}
	}))
	defer remoteSrv.Close()

	// 2. Mock 403 站点（测试站点图标回退干净 SVG 首字母）
	forbiddenSiteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "forbidden", http.StatusForbidden)
	}))
	defer forbiddenSiteSrv.Close()

	// 3. Mock TMDB API（覆盖剧集详情、单季分集、剧集组、搜索、电影详情、trending）
	tmdbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		p := strings.TrimPrefix(r.URL.Path, "/3")
		switch p {
		case "/tv/1399":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":                 1399,
				"name":               "葬送的芙莉莲",
				"original_name":      "葬送のフリーレン",
				"original_language":  "ja",
				"overview":           "打倒魔王之后的故事",
				"poster_path":        remoteSrv.URL + "/poster/frieren.jpg",
				"first_air_date":     "2023-09-29",
				"vote_average":       8.9,
				"number_of_seasons":  2,
				"number_of_episodes": 6,
				"seasons": []map[string]any{
					{"season_number": 1, "episode_count": 4, "name": "第 1 季"},
					{"season_number": 2, "episode_count": 2, "name": "第 2 季"},
				},
			})
		case "/tv/1399/season/1":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"season_number": 1,
				"name":          "第 1 季",
				"air_date":      "2023-09-29",
				"episodes": []map[string]any{
					{"season_number": 1, "episode_number": 1, "name": "冒险的终点", "overview": "勇者一行归来", "air_date": "2023-09-29", "runtime": 24, "still_path": "/s1e1.jpg", "vote_average": 8.8},
					{"season_number": 1, "episode_number": 2, "name": "没必要是魔法", "overview": "收徒菲伦", "air_date": "2023-09-29", "runtime": 24, "still_path": "/s1e2.jpg", "vote_average": 8.6},
				},
			})
		case "/tv/1399/episode_groups":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"id": "eg-001", "name": "篇章分组", "episode_count": 3, "group_count": 2, "type": 6},
				},
			})
		case "/tv/episode_group/eg-001":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":   "eg-001",
				"name": "篇章分组",
				"groups": []map[string]any{
					{
						"order": 1,
						"name":  "启程篇",
						"episodes": []map[string]any{
							{"order": 0, "season_number": 1, "episode_number": 1, "name": "冒险的终点", "overview": "第一集", "air_date": "2023-09-29", "runtime": 24, "vote_average": 8.8},
							{"order": 1, "season_number": 1, "episode_number": 2, "name": "没必要是魔法", "overview": "第二集", "air_date": "2023-09-29", "runtime": 24, "vote_average": 8.6},
						},
					},
					{
						"order": 2,
						"name":  "一级魔法使篇",
						"episodes": []map[string]any{
							{"order": 0, "season_number": 1, "episode_number": 18, "name": "一级魔法使测验", "overview": "测验开始", "air_date": "2024-01-12", "runtime": 24, "vote_average": 9.1},
						},
					},
				},
			})
		case "/movie/372058":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":                372058,
				"title":             "你的名字。",
				"original_title":    "君の名は。",
				"original_language": "ja",
				"overview":          "彗星降临之夜的奇迹羁绊",
				"poster_path":       remoteSrv.URL + "/poster/yourname.jpg",
				"release_date":      "2016-08-26",
				"runtime":           106,
				"vote_average":      8.5,
				"genres":            []map[string]any{{"id": 16, "name": "动画"}},
			})
		case "/movie/372058/external_ids":
			_ = json.NewEncoder(w).Encode(map[string]any{"imdb_id": "tt5311514"})
		case "/tv/1399/external_ids":
			_ = json.NewEncoder(w).Encode(map[string]any{"imdb_id": "tt22248376", "tvdb_id": 424536})
		case "/search/movie", "/search/multi":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"id": 372058, "media_type": "movie", "title": "你的名字。", "original_title": "Your Name", "release_date": "2016-08-26", "vote_average": 8.5},
				},
			})
		case "/search/tv":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"id": 1399, "media_type": "tv", "name": "葬送的芙莉莲", "original_name": "Frieren", "first_air_date": "2023-09-29", "vote_average": 8.9},
				},
			})
		case "/trending/all/week":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"results": []map[string]any{
					{"id": 372058, "media_type": "movie", "title": "你的名字。", "release_date": "2016-08-26"},
				},
			})
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer tmdbSrv.Close()

	// 4. Mock Emby 媒体服务器（供 modulelist/moduletest 与 nettest/targets 测试）
	embySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/Users"):
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"Id": "u1", "Name": "admin", "Policy": map[string]any{"IsAdministrator": true}},
			})
		case strings.Contains(r.URL.Path, "/Views") || strings.Contains(r.URL.Path, "MediaFolders"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"Items": []map[string]any{
					{"Id": "lib-1", "Name": "动漫番剧", "CollectionType": "tvshows"},
				},
			})
		case strings.Contains(r.URL.Path, "VirtualFolders"):
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"Name": "动漫番剧", "ItemId": "lib-1", "Locations": []string{"/media/tv"}},
			})
		default:
			_, _ = w.Write([]byte(`{"ServerName":"MockEmby","Version":"4.10.0"}`))
		}
	}))
	defer embySrv.Close()

	// 5. Mock qBittorrent 下载器（校验 Base64 torrent_content 与 multipart .torrent 上传）
	var (
		qbMu         sync.Mutex
		qbUploaded   [][]byte
		qbFileNames  []string
	)
	qbSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/auth/login":
			http.SetCookie(w, &http.Cookie{Name: "SID", Value: "sid-legacy"})
			_, _ = w.Write([]byte("Ok."))
		case "/api/v2/app/version":
			_, _ = w.Write([]byte("v5.1.0-legacy"))
		case "/api/v2/torrents/add":
			if err := r.ParseMultipartForm(8 << 20); err == nil {
				if f, hdr, ferr := r.FormFile("torrents"); ferr == nil {
					defer f.Close()
					b, _ := io.ReadAll(f)
					qbMu.Lock()
					qbUploaded = append(qbUploaded, b)
					if hdr != nil {
						qbFileNames = append(qbFileNames, hdr.Filename)
					}
					qbMu.Unlock()
				}
			}
			_, _ = w.Write([]byte("Ok."))
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer qbSrv.Close()

	// 6. 组装完整测试 Server
	boot := &config.BootstrapConfig{
		ProjectName:                      "MoviePilot",
		Host:                             "127.0.0.1",
		Port:                             3802,
		ConfigDir:                        tmpDir,
		LogDir:                           filepath.Join(tmpDir, "logs"),
		DBType:                           "sqlite",
		DBSQLitePath:                     filepath.Join(tmpDir, "user.db"),
		DBWALEnable:                      true,
		SecretKey:                        "legacy_parity_secret_key_001",
		ResourceSecretKey:                "legacy_parity_res_secret_001",
		APIToken:                         "legacy_parity_api_token",
		Superuser:                        "admin",
		SuperuserPassword:                "Admin@2026!",
		AccessTokenExpireMinutes:         60,
		ResourceAccessTokenExpireSeconds: 1800,
	}
	database, err := db.Open(ctx, db.Config{Type: "sqlite", SQLitePath: boot.DBSQLitePath, WALEnable: true})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	cfgMgr := config.NewManager(boot, database)
	// 将 TMDB_API_KEY / TMDB_API_DOMAIN 写入 DB，便于直查剧集组和模块测试
	_ = database.SetConfig(ctx, "Env:TMDB_API_KEY", "0123456789abcdef0123456789abcdef")
	_ = database.SetConfig(ctx, "Env:TMDB_API_DOMAIN", tmdbSrv.URL)

	logMgr, err := logging.NewManager(logging.Config{LogDir: boot.LogDir, DefaultLevel: "INFO"})
	if err != nil {
		t.Fatal(err)
	}
	defer logMgr.Close(ctx)

	bus := eventbus.New(64)
	defer bus.Close()
	lru := cache.NewShardedLRU(256, 4)
	authSvc := auth.NewService(boot, database, logMgr, nil, nil)
	if err := authSvc.EnsureDefaultAdmin(ctx); err != nil {
		t.Fatal(err)
	}

	tmdbCli := metadata.NewTMDBClient(metadata.TMDBConfig{
		APIKeyOrToken:   "0123456789abcdef0123456789abcdef",
		BaseURL:         tmdbSrv.URL + "/3",
		ImageBaseURL:    remoteSrv.URL,
		BackdropBaseURL: remoteSrv.URL,
		HTTPClient:      tmdbSrv.Client(),
	})
	metaAgg := metadata.NewAggregator(metadata.AggregatorConfig{TMDB: tmdbCli})
	lexEngine := metainfo.NewEngine(metainfo.ParseOptions{})
	mediaChain := chain.NewMediaChain(lexEngine, chain.NewMetadataAggregatorAdapter(metaAgg, tmdbCli))

	dlMgr := downloader.NewMultiManager(qbSrv.Client())
	if _, err := dlMgr.Register(downloader.InstanceConfig{
		Name: "qB-Main", Type: downloader.TypeQBittorrent, Host: qbSrv.URL, Username: "admin", Password: "pwd", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	msMgr := mediaserver.NewManager(time.Second, bus)
	if _, err := msMgr.Register(mediaserver.ServerConfig{
		Name: "Emby-Main", Type: mediaserver.ServerTypeEmby, Host: embySrv.URL, APIKey: "emby-key", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	subRepo := chain.NewDBSubscribeRepository(database)

	srv := api.NewServer(api.Dependencies{
		Config:        cfgMgr,
		DB:            database,
		Logs:          logMgr,
		Cache:         lru,
		Bus:           bus,
		Auth:          authSvc,
		Recognizer:    lexEngine,
		Metadata:      metaAgg,
		MediaChain:    mediaChain,
		Downloader:    dlMgr,
		MediaServer:   msMgr,
		SubscribeRepo: subRepo,
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	adminTok := loginTestToken(t, ts.URL, "admin", "Admin@2026!")

	// 创建普通非管理员用户，用于验证管理员端点权限隔离
	hashedBob, err := auth.HashPassword("Bob@2026!")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(ctx,
		`INSERT INTO user (name, email, hashed_password, is_active, is_superuser, is_otp) VALUES (?, ?, ?, ?, ?, ?)`,
		"bob", "bob@example.com", hashedBob, true, false, false,
	); err != nil {
		t.Fatal(err)
	}
	bobTok := loginTestToken(t, ts.URL, "bob", "Bob@2026!")

	// ==================== 测试 1：媒体详情分季与剧集组实查（含路由无冲突校验） ====================
	t.Run("TMDBSeasonEpisodesAndEpisodeGroup", func(t *testing.T) {
		// 1a. 已有路由 /api/v1/tmdb/seasons/{tmdbid} 仍正常命中
		resp, body := doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/tmdb/seasons/1399", adminTok, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"1":[1,2,3,4]`) {
			t.Fatalf("GET /tmdb/seasons/1399 回归失败: status=%d body=%s", resp.StatusCode, string(body))
		}

		// 1b. 新增路由 GET /api/v1/tmdb/{tmdbid}/{season}
		resp, body = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/tmdb/1399/1", adminTok, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /tmdb/1399/1 失败: status=%d body=%s", resp.StatusCode, string(body))
		}
		var eps []struct {
			SeasonNumber  int     `json:"season_number"`
			EpisodeNumber int     `json:"episode_number"`
			Name          string  `json:"name"`
			Overview      string  `json:"overview"`
			AirDate       string  `json:"air_date"`
			Runtime       int     `json:"runtime"`
			StillPath     string  `json:"still_path"`
			VoteAverage   float64 `json:"vote_average"`
		}
		if err := json.Unmarshal(body, &eps); err != nil || len(eps) != 2 || eps[0].EpisodeNumber != 1 || eps[0].Name != "冒险的终点" || eps[0].Runtime != 24 {
			t.Fatalf("GET /tmdb/1399/1 返回字段不符: err=%v body=%s", err, string(body))
		}

		// 非法数字路径返回 400
		resp, _ = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/tmdb/notnum/1", adminTok, nil)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("非法 tmdbid 应返回 400，实际=%d", resp.StatusCode)
		}

		// 1c. GET /api/v1/media/group/seasons/{groupId}（带 tmdbid 走 Aggregator.Scrape）
		resp, body = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/media/group/seasons/eg-001?tmdbid=1399", adminTok, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /media/group/seasons/eg-001?tmdbid=1399 失败: status=%d body=%s", resp.StatusCode, string(body))
		}
		var grpSeasons []struct {
			SeasonNumber int `json:"season_number"`
			Name         string `json:"name"`
			EpisodeCount int `json:"episode_count"`
			Episodes     []struct {
				EpisodeNumber int    `json:"episode_number"`
				Name          string `json:"name"`
			} `json:"episodes"`
		}
		if err := json.Unmarshal(body, &grpSeasons); err != nil || len(grpSeasons) != 2 || grpSeasons[0].EpisodeCount != 2 || grpSeasons[1].EpisodeCount != 1 {
			t.Fatalf("剧集组分季解析失败: err=%v body=%s", err, string(body))
		}

		// 1d. 不带 tmdbid 时直查 TMDB /tv/episode_group/{groupId} 并保留原分组名称
		resp, body = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/media/group/seasons/eg-001", adminTok, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "启程篇") || !strings.Contains(string(body), "一级魔法使篇") {
			t.Fatalf("不带 tmdbid 的剧集组分季查询失败: status=%d body=%s", resp.StatusCode, string(body))
		}
	})

	// ==================== 测试 2：媒体库逐集/分季入库状态与批量检查 ====================
	t.Run("MediaServerNotExistsAndExistsRemote", func(t *testing.T) {
		// 写入 mediaserveritem（第 1 季已有 1,2 集）与 transferhistory（第 1 季第 3 集 + 第 2 季完整 1-2 集）
		if _, err := database.Exec(ctx,
			`INSERT INTO mediaserveritem (server, item_id, item_type, title, year, tmdbid, path, seasoninfo) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			"Emby-Main", "series-1399", "Series", "葬送的芙莉莲", "2023", 1399, "/media/tv/Frieren", `{"1":[1,2]}`,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Exec(ctx,
			`INSERT INTO transferhistory (src, src_storage, dest, dest_storage, mode, type, title, year, tmdbid, seasons, episodes, status, date) VALUES (?, 'local', ?, 'local', 'copy', '电视剧', '葬送的芙莉莲', '2023', 1399, 'S01', 'E03', 1, '2026-12-10 10:00:00')`,
			"/dl/frieren.s01e03.mkv", "/media/tv/Frieren/Season 1/S01E03.mkv",
		); err != nil {
			t.Fatal(err)
		}
		if _, err := database.Exec(ctx,
			`INSERT INTO transferhistory (src, src_storage, dest, dest_storage, mode, type, title, year, tmdbid, seasons, episodes, status, date) VALUES (?, 'local', ?, 'local', 'copy', '电视剧', '葬送的芙莉莲', '2023', 1399, 'S02', 'E01-E02', 1, '2026-12-10 10:05:00')`,
			"/dl/frieren.s02.mkv", "/media/tv/Frieren/Season 2/S02E01-E02.mkv",
		); err != nil {
			t.Fatal(err)
		}

		// 2a. POST /api/v1/mediaserver/exists_remote
		resp, body := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/mediaserver/exists_remote", adminTok, map[string]any{
			"tmdb_id": 1399,
			"type":    "电视剧",
		})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST exists_remote 失败: %d %s", resp.StatusCode, string(body))
		}
		var existsMap map[string][]int
		if err := json.Unmarshal(body, &existsMap); err != nil || len(existsMap["1"]) != 3 || len(existsMap["2"]) != 2 {
			t.Fatalf("exists_remote 汇总集号异常: err=%v body=%s", err, string(body))
		}

		// 2b. GET /api/v1/mediaserver/exists_remote?tmdbid=1399&season=1
		resp, body = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/mediaserver/exists_remote?tmdbid=1399&season=1", adminTok, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"1":[1,2,3]`) {
			t.Fatalf("GET exists_remote 指定季失败: %d %s", resp.StatusCode, string(body))
		}

		// 2c. POST /api/v1/mediaserver/notexists：S1 缺第 4 集，S2 完整已入库不返回，S3 全部缺失 [1,2,3]
		resp, body = doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/mediaserver/notexists", adminTok, map[string]any{
			"tmdb_id": 1399,
			"type":    "电视剧",
			"seasons": map[string][]int{
				"1": {1, 2, 3, 4},
				"2": {1, 2},
				"3": {1, 2, 3},
			},
		})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("POST notexists 失败: %d %s", resp.StatusCode, string(body))
		}
		var missing []struct {
			Season       int   `json:"season"`
			Episodes     []int `json:"episodes"`
			TotalEpisode int   `json:"total_episode"`
			StartEpisode int   `json:"start_episode"`
		}
		if err := json.Unmarshal(body, &missing); err != nil || len(missing) != 2 {
			t.Fatalf("notexists 期望 2 季（S1 缺 E4，S3 缺 E1-3；S2 满集隐藏），实际: err=%v body=%s", err, string(body))
		}
		if missing[0].Season != 1 || len(missing[0].Episodes) != 1 || missing[0].Episodes[0] != 4 || missing[0].TotalEpisode != 4 {
			t.Fatalf("S1 缺失信息不符: %+v", missing[0])
		}
		if missing[1].Season != 3 || len(missing[1].Episodes) != 3 || missing[1].TotalEpisode != 3 {
			t.Fatalf("S3 缺失信息不符: %+v", missing[1])
		}

		// 2d. 电影缺失判定
		resp, body = doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/mediaserver/notexists", adminTok, map[string]any{
			"tmdb_id": 372058,
			"type":    "电影",
		})
		if resp.StatusCode != http.StatusOK || len(strings.TrimSpace(string(body))) <= 2 {
			t.Fatalf("未入库电影应返回非空缺失数组: %s", string(body))
		}
	})

	// ==================== 测试 3：文件管理原地刮削、目录识别与安全下载/图片预览 ====================
	t.Run("MediaScrapeRecognizeFileAndSafeStorage", func(t *testing.T) {
		mediaRoot := filepath.Join(tmpDir, "media")
		movieDir := filepath.Join(mediaRoot, "Your Name (2016)")
		if err := os.MkdirAll(movieDir, 0o755); err != nil {
			t.Fatal(err)
		}
		movieFile := filepath.Join(movieDir, "Your.Name.2016.1080p.BluRay.mkv")
		if err := os.WriteFile(movieFile, []byte("fake-mkv-content"), 0o644); err != nil {
			t.Fatal(err)
		}

		// 3a. 电影单文件原地刮削：写 .nfo + 下载 poster.jpg
		resp, body := doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/media/scrape/local?tmdbid=372058&type_name=movie", adminTok, map[string]any{
			"path": movieFile,
		})
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"success":true`) || !strings.Contains(string(body), `"poster_downloaded":true`) {
			t.Fatalf("电影原地刮削失败: status=%d body=%s", resp.StatusCode, string(body))
		}
		nfoRaw, err := os.ReadFile(filepath.Join(movieDir, "Your.Name.2016.1080p.BluRay.nfo"))
		if err != nil {
			t.Fatalf("未生成电影 NFO 文件: %v", err)
		}
		nfoStr := string(nfoRaw)
		for _, want := range []string{"<movie>", "<title>你的名字。</title>", "<year>2016</year>", "<tmdbid>372058</tmdbid>", "<imdbid>tt5311514</imdbid>", "<plot>彗星降临之夜的奇迹羁绊</plot>", "<rating>8.5</rating>"} {
			if !strings.Contains(nfoStr, want) {
				t.Fatalf("电影 NFO 缺少 %q，实际内容:\n%s", want, nfoStr)
			}
		}
		posterRaw, err := os.ReadFile(filepath.Join(movieDir, "poster.jpg"))
		if err != nil || !bytes.Equal(posterRaw, samplePNGBytes) {
			t.Fatalf("未正确下载 poster.jpg: err=%v len=%d", err, len(posterRaw))
		}

		// 3b. 剧集目录原地刮削：生成 tvshow.nfo + 单集 episodedetails .nfo
		tvDir := filepath.Join(mediaRoot, "Frieren (2023)")
		tvSeason1 := filepath.Join(tvDir, "Season 1")
		if err := os.MkdirAll(tvSeason1, 0o755); err != nil {
			t.Fatal(err)
		}
		epFile := filepath.Join(tvSeason1, "Frieren.S01E01.1080p.mkv")
		if err := os.WriteFile(epFile, []byte("fake-ep-content"), 0o644); err != nil {
			t.Fatal(err)
		}
		resp, body = doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/media/scrape/local?tmdbid=1399&type_name=tv", adminTok, map[string]any{
			"path": tvDir,
		})
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"success":true`) {
			t.Fatalf("剧集目录刮削失败: status=%d body=%s", resp.StatusCode, string(body))
		}
		tvShowNFO, err := os.ReadFile(filepath.Join(tvDir, "tvshow.nfo"))
		if err != nil || !strings.Contains(string(tvShowNFO), "<tvshow>") || !strings.Contains(string(tvShowNFO), "<tmdbid>1399</tmdbid>") {
			t.Fatalf("未生成合规 tvshow.nfo: err=%v content=%s", err, string(tvShowNFO))
		}
		epNFO, err := os.ReadFile(filepath.Join(tvSeason1, "Frieren.S01E01.1080p.nfo"))
		if err != nil || !strings.Contains(string(epNFO), "<episodedetails>") || !strings.Contains(string(epNFO), "<episode>1</episode>") {
			t.Fatalf("未生成合规单集 NFO: err=%v content=%s", err, string(epNFO))
		}

		// 3c. GET /api/v1/media/recognize_file（保留上级目录上下文）
		recPath := "/media/Your Name (2016)/Your.Name.2016.1080p.mkv"
		resp, body = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/media/recognize_file?path="+url.QueryEscape(recPath), adminTok, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"meta_info"`) || !strings.Contains(string(body), `"media_info"`) || !strings.Contains(string(body), "你的名字。") {
			t.Fatalf("GET /media/recognize_file 识别失败: status=%d body=%s", resp.StatusCode, string(body))
		}

		// 3d. GET /api/v1/media/recognize 支持 path 与 custom_words
		resp, body = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/media/recognize?path="+url.QueryEscape(recPath)+"&custom_words=FOO,BAR", adminTok, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"FOO"`) || !strings.Contains(string(body), "你的名字。") {
			t.Fatalf("GET /media/recognize(path+custom_words) 失败: status=%d body=%s", resp.StatusCode, string(body))
		}

		// 3e. GET /api/v1/storage/image & /storage/download 正常读取
		imgPath := filepath.Join(movieDir, "poster.jpg")
		resp, body = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/storage/image?path="+url.QueryEscape(imgPath), adminTok, nil)
		if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "image/") || !bytes.Equal(body, samplePNGBytes) {
			t.Fatalf("GET /storage/image 预览失败: status=%d ct=%q len=%d", resp.StatusCode, resp.Header.Get("Content-Type"), len(body))
		}

		resp, body = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/storage/download?path="+url.QueryEscape(movieFile), adminTok, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Disposition"), "attachment") || string(body) != "fake-mkv-content" {
			t.Fatalf("GET /storage/download 下载失败: status=%d cd=%q body=%q", resp.StatusCode, resp.Header.Get("Content-Disposition"), string(body))
		}

		// 3f. 安全拦截：路径穿越、系统敏感路径、user.db、符号链接逃逸、非图片后缀
		resp, _ = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/storage/download?path="+url.QueryEscape(movieDir+"/../../etc/passwd"), adminTok, nil)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("路径穿越应返回 403，实际=%d", resp.StatusCode)
		}
		resp, _ = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/storage/download?path="+url.QueryEscape(boot.DBSQLitePath), adminTok, nil)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("访问 user.db 应返回 403，实际=%d", resp.StatusCode)
		}
		symlinkToDB := filepath.Join(movieDir, "evil.txt")
		_ = os.Symlink(boot.DBSQLitePath, symlinkToDB)
		resp, _ = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/storage/download?path="+url.QueryEscape(symlinkToDB), adminTok, nil)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("软链接逃逸指向 user.db 应返回 403，实际=%d", resp.StatusCode)
		}
		resp, _ = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/storage/image?path="+url.QueryEscape(movieFile), adminTok, nil)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("非图片扩展名访问 /storage/image 应返回 403，实际=%d", resp.StatusCode)
		}
		resp, _ = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/storage/download?path="+url.QueryEscape(movieFile), bobTok, nil)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("普通用户访问 /storage/download 应返回 403，实际=%d", resp.StatusCode)
		}
	})

	// ==================== 测试 4：整理历史删源/目标文件 + Base64 / Multipart .torrent 上传 ====================
	t.Run("TransferDeleteFilesAndTorrentUpload", func(t *testing.T) {
		// 4a. 整理历史删除 deletesrc=true & deletedest=true
		delDir := filepath.Join(tmpDir, "transfer_del")
		if err := os.MkdirAll(delDir, 0o755); err != nil {
			t.Fatal(err)
		}
		srcFile := filepath.Join(delDir, "src.mkv")
		destFile := filepath.Join(delDir, "dest.mkv")
		_ = os.WriteFile(srcFile, []byte("src"), 0o644)
		_ = os.WriteFile(destFile, []byte("dest"), 0o644)

		res, err := database.Exec(ctx,
			`INSERT INTO transferhistory (src, src_storage, dest, dest_storage, mode, type, title, status, date) VALUES (?, 'local', ?, 'local', 'copy', '电影', 'TestDel', 1, '2026-12-10 12:00:00')`,
			srcFile, destFile,
		)
		if err != nil {
			t.Fatal(err)
		}
		histID, _ := res.LastInsertId()

		resp, body := doAuthedJSON(t, http.MethodDelete, ts.URL+"/api/v1/history/transfer?id="+strconv.FormatInt(histID, 10)+"&deletesrc=true&deletedest=true", adminTok, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"src_deleted":true`) || !strings.Contains(string(body), `"dest_deleted":true`) {
			t.Fatalf("DELETE /history/transfer 删源文件/目标文件失败: status=%d body=%s", resp.StatusCode, string(body))
		}
		if _, err := os.Stat(srcFile); !os.IsNotExist(err) {
			t.Fatalf("源文件未被物理删除: %s", srcFile)
		}
		if _, err := os.Stat(destFile); !os.IsNotExist(err) {
			t.Fatalf("目标文件未被物理删除: %s", destFile)
		}

		// 4b. Base64 torrent_content 上传下载
		const fakeBencode1 = "d8:announce19:http://tracker/b6414:infod4:name9:demo1.mkvee"
		b64Content := base64.StdEncoding.EncodeToString([]byte(fakeBencode1))
		resp, body = doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/download/add", adminTok, map[string]any{
			"torrent_content": b64Content,
			"filename":        "demo1.torrent",
			"save_path":       "/downloads/b64",
			"media_in": map[string]any{
				"title":  "你的名字。",
				"year":   "2016",
				"type":   "电影",
				"tmdbid": 372058,
			},
		})
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"success":true`) {
			t.Fatalf("Base64 torrent_content 添加下载失败: status=%d body=%s", resp.StatusCode, string(body))
		}

		// 4c. multipart/form-data file 字段上传 .torrent
		const fakeBencode2 = "d8:announce19:http://tracker/mp024:infod4:name9:demo2.mkvee"
		var mpBuf bytes.Buffer
		mw := multipart.NewWriter(&mpBuf)
		_ = mw.WriteField("save_path", "/downloads/multipart")
		_ = mw.WriteField("title", "MultipartUploadMovie")
		fw, err := mw.CreateFormFile("file", "demo2.torrent")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write([]byte(fakeBencode2))
		_ = mw.Close()

		mpReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/v1/download/add", &mpBuf)
		mpReq.Header.Set("Content-Type", mw.FormDataContentType())
		mpReq.Header.Set("Authorization", "Bearer "+adminTok)
		mpResp, err := http.DefaultClient.Do(mpReq)
		if err != nil {
			t.Fatal(err)
		}
		mpBody, _ := io.ReadAll(mpResp.Body)
		mpResp.Body.Close()
		if mpResp.StatusCode != http.StatusOK || !strings.Contains(string(mpBody), `"success":true`) {
			t.Fatalf("multipart 上传 .torrent 添加下载失败: status=%d body=%s", mpResp.StatusCode, string(mpBody))
		}

		qbMu.Lock()
		gotUploads := len(qbUploaded)
		got1 := ""
		got2 := ""
		if gotUploads >= 2 {
			got1 = string(qbUploaded[0])
			got2 = string(qbUploaded[1])
		}
		qbMu.Unlock()
		if gotUploads != 2 || got1 != fakeBencode1 || got2 != fakeBencode2 {
			t.Fatalf("qB 未收到两次完整 .torrent 字节: count=%d got1=%q got2=%q", gotUploads, got1, got2)
		}
		dlHist, err := database.ListDownloadHistory(ctx, 1, 10)
		if err != nil || len(dlHist) < 2 {
			t.Fatalf("下载历史未写入两次上传记录: err=%v count=%d", err, len(dlHist))
		}

		// 4d. 非法非 bencode torrent_content 必须被拦截
		resp, body = doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/download/add", adminTok, map[string]any{
			"torrent_content": base64.StdEncoding.EncodeToString([]byte("<html>not a torrent</html>")),
		})
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"success":false`) {
			t.Fatalf("非法 torrent_content 未被拦截: status=%d body=%s", resp.StatusCode, string(body))
		}
	})

	// ==================== 测试 5：顶栏 3 大系统工具（NetTest / ModuleTest / CacheStats&Clear） ====================
	t.Run("SystemToolsNetTestModuleTestCache", func(t *testing.T) {
		// 5a. NetTest targets & probe
		resp, body := doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/system/nettest/targets", adminTok, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"tmdb_api"`) || !strings.Contains(string(body), `"mediaserver:Emby-Main"`) {
			t.Fatalf("GET /system/nettest/targets 异常: status=%d body=%s", resp.StatusCode, string(body))
		}
		resp, body = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/system/nettest?url="+url.QueryEscape(remoteSrv.URL+"/health-ok"), adminTok, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"success":true`) || !strings.Contains(string(body), `"status_code":200`) {
			t.Fatalf("GET /system/nettest 探活正常地址失败: status=%d body=%s", resp.StatusCode, string(body))
		}
		resp, body = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/system/nettest?url="+url.QueryEscape(remoteSrv.URL+"/health-503"), adminTok, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"success":false`) || !strings.Contains(string(body), `"status_code":503`) {
			t.Fatalf("GET /system/nettest 503 状态码判断异常: status=%d body=%s", resp.StatusCode, string(body))
		}

		// 5b. ModuleList & ModuleTest
		resp, body = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/system/modulelist", adminTok, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /system/modulelist 失败: %d %s", resp.StatusCode, string(body))
		}
		for _, modID := range []string{"database", "metadata", "downloader", "mediaserver", "cloud115", "mediaproxy", "indexer", "pluginhost"} {
			if !strings.Contains(string(body), `"`+modID+`"`) {
				t.Fatalf("modulelist 缺少核心模块 %s: %s", modID, string(body))
			}
		}
		for _, modID := range []string{"database", "metadata", "downloader", "mediaserver"} {
			resp, body = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/system/moduletest/"+modID, adminTok, nil)
			if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"success":true`) {
				t.Fatalf("GET /system/moduletest/%s 探测失败: status=%d body=%s", modID, resp.StatusCode, string(body))
			}
		}

		// 5c. Cache stats & prefix clear
		lru.Set("recog:item1", "v1", time.Minute)
		lru.Set("recog:item2", "v2", time.Minute)
		lru.Set("cal:keep", "v3", time.Minute)
		_, _ = lru.Get("recog:item1")

		resp, body = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/system/cache/stats", adminTok, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"hits":`) || !strings.Contains(string(body), `"size":`) {
			t.Fatalf("GET /system/cache/stats 异常: status=%d body=%s", resp.StatusCode, string(body))
		}

		resp, body = doAuthedJSON(t, http.MethodDelete, ts.URL+"/api/v1/system/cache/clear?prefix=recog:", adminTok, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"success":true`) {
			t.Fatalf("DELETE /system/cache/clear?prefix=recog: 失败: status=%d body=%s", resp.StatusCode, string(body))
		}
		if _, hit := lru.Get("recog:item1"); hit {
			t.Fatalf("recog: 前缀缓存未被清理")
		}
		if _, hit := lru.Get("cal:keep"); !hit {
			t.Fatalf("按 recog: 清理不应误删 cal:keep")
		}

		resp, body = doAuthedJSON(t, http.MethodDelete, ts.URL+"/api/v1/system/cache/clear?prefix=all", adminTok, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"success":true`) {
			t.Fatalf("全量清空缓存失败: status=%d body=%s", resp.StatusCode, string(body))
		}
		if _, hit := lru.Get("cal:keep"); hit {
			t.Fatalf("全量清空缓存后 cal:keep 仍存在")
		}
	})

	// ==================== 测试 6：站点图标缓存代理、资源自动拉取、优先级排序 & 订阅文件统计 ====================
	t.Run("SiteIconResourcePrioritiesAndSubscribeFiles", func(t *testing.T) {
		site1, err := database.UpsertSite(ctx, &db.SiteRow{
			Name:     "AlphaPT",
			Domain:   "alphapt.test",
			URL:      remoteSrv.URL,
			RSS:      remoteSrv.URL + "/rss.xml",
			Cookie:   "sid=icon-cookie",
			Pri:      1,
			IsActive: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		site2, err := database.UpsertSite(ctx, &db.SiteRow{
			Name:     "BetaPT",
			Domain:   "betapt.test",
			URL:      forbiddenSiteSrv.URL,
			Pri:      2,
			IsActive: true,
		})
		if err != nil {
			t.Fatal(err)
		}

		// 6a. GET /api/v1/site/icon/{id}：真实抓取 + Cookie 透传 + 24h 内存缓存
		resp, body := doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/site/icon/"+strconv.FormatInt(site1.ID, 10), adminTok, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "data:image/png;base64,") {
			t.Fatalf("站点图标拉取失败: status=%d body=%s", resp.StatusCode, string(body))
		}
		if gotCk, _ := receivedFavCookie.Load().(string); gotCk != "sid=icon-cookie" {
			t.Fatalf("站点图标拉取未携带站点 Cookie: got=%q", gotCk)
		}
		// 第二次命中缓存不再访问远端
		resp, body = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/site/icon/"+strconv.FormatInt(site1.ID, 10), adminTok, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"cached":true`) || faviconHits.Load() != 1 {
			t.Fatalf("站点图标未命中 24h 内存缓存: hits=%d body=%s", faviconHits.Load(), string(body))
		}
		// 浏览器 <img> Accept: image/* 直出二进制 PNG
		rawReq, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/v1/site/icon/"+strconv.FormatInt(site1.ID, 10), nil)
		rawReq.Header.Set("Authorization", "Bearer "+adminTok)
		rawReq.Header.Set("Accept", "image/webp,image/png,image/*;q=0.8")
		rawResp, err := http.DefaultClient.Do(rawReq)
		if err != nil {
			t.Fatal(err)
		}
		rawBytes, _ := io.ReadAll(rawResp.Body)
		rawResp.Body.Close()
		if rawResp.StatusCode != http.StatusOK || rawResp.Header.Get("Content-Type") != "image/png" || !bytes.Equal(rawBytes, samplePNGBytes) {
			t.Fatalf("站点图标 raw 图片模式响应异常: status=%d ct=%q len=%d", rawResp.StatusCode, rawResp.Header.Get("Content-Type"), len(rawBytes))
		}

		// 远端 403 失败回退干净 SVG 首字母图标
		resp, body = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/site/icon/"+strconv.FormatInt(site2.ID, 10), adminTok, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "data:image/svg+xml;base64,") || !strings.Contains(string(body), `"fallback":true`) {
			t.Fatalf("站点图标失败回退 SVG 异常: status=%d body=%s", resp.StatusCode, string(body))
		}

		// 6b. GET /api/v1/site/resource/{id}（无 keyword 自动拉取最新种子 + 带 keyword 过滤）
		resp, body = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/site/resource/"+strconv.FormatInt(site1.ID, 10), adminTok, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "Frieren.Beyond.Journeys.End") || !strings.Contains(string(body), "Your.Name.2016") {
			t.Fatalf("GET /site/resource 无 keyword 拉取失败: status=%d body=%s", resp.StatusCode, string(body))
		}
		resp, body = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/site/resource/"+strconv.FormatInt(site1.ID, 10)+"?keyword=Frieren", adminTok, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "Frieren.Beyond.Journeys.End") || strings.Contains(string(body), "Your.Name.2016") {
			t.Fatalf("GET /site/resource 带 keyword 过滤失败: status=%d body=%s", resp.StatusCode, string(body))
		}

		// 6c. POST /api/v1/site/priorities 批量更新站点优先级
		resp, body = doAuthedJSON(t, http.MethodPost, ts.URL+"/api/v1/site/priorities", adminTok, []map[string]any{
			{"id": site1.ID, "pri": 20},
			{"id": site2.ID, "pri": 5},
		})
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"updated":2`) {
			t.Fatalf("POST /site/priorities 更新失败: status=%d body=%s", resp.StatusCode, string(body))
		}
		sitesAfter, err := database.ListSites(ctx)
		if err != nil || len(sitesAfter) < 2 || sitesAfter[0].ID != site2.ID || sitesAfter[0].Pri != 5 || sitesAfter[1].ID != site1.ID || sitesAfter[1].Pri != 20 {
			t.Fatalf("站点优先级未按预期更新排序: err=%v sites=%+v", err, sitesAfter)
		}

		// 6d. GET /api/v1/subscribe/files/{id} 汇总订阅关联文件与统计（同时验证不与 /subscribe/{seg1}/{seg2} 冲突）
		sub := &chain.SubscribeRecord{
			Name:         "葬送的芙莉莲",
			Year:         "2023",
			Type:         domain.MediaTypeTV,
			TMDBID:       1399,
			Season:       1,
			TotalEpisode: 4,
			StartEpisode: 1,
			State:        "R",
			Username:     "admin",
		}
		subID, err := subRepo.CreateSubscribe(ctx, sub)
		if err != nil || subID <= 0 {
			t.Fatalf("创建测试订阅失败: id=%d err=%v", subID, err)
		}
		resp, body = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/subscribe/files/"+strconv.FormatInt(subID, 10), adminTok, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /subscribe/files/%d 失败: status=%d body=%s", subID, resp.StatusCode, string(body))
		}
		var subFilesResp struct {
			Subscribe map[string]any            `json:"subscribe"`
			Episodes  map[string]map[string]any `json:"episodes"`
			Summary   struct {
				TotalEpisodes   int   `json:"total_episodes"`
				LibraryCount    int   `json:"library_count"`
				MissingCount    int   `json:"missing_count"`
				MissingEpisodes []int `json:"missing_episodes"`
			} `json:"summary"`
		}
		if err := json.Unmarshal(body, &subFilesResp); err != nil {
			t.Fatalf("解析 /subscribe/files 响应失败: %v body=%s", err, string(body))
		}
		// S1 共有 4 集：E01/E02 来自 mediaserveritem，E03 来自 transferhistory，缺失 E04
		if subFilesResp.Summary.TotalEpisodes != 4 || subFilesResp.Summary.LibraryCount != 3 || subFilesResp.Summary.MissingCount != 1 || len(subFilesResp.Summary.MissingEpisodes) != 1 || subFilesResp.Summary.MissingEpisodes[0] != 4 {
			t.Fatalf("订阅文件统计异常: summary=%+v body=%s", subFilesResp.Summary, string(body))
		}
		// 回归验证原有两段订阅查询 /api/v1/subscribe/media/{mediaid} 仍正常命中
		resp, body = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/subscribe/media/tmdb:1399?season=1", adminTok, nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "葬送的芙莉莲") {
			t.Fatalf("GET /subscribe/media/tmdb:1399 回归失败: status=%d body=%s", resp.StatusCode, string(body))
		}
	})
}
