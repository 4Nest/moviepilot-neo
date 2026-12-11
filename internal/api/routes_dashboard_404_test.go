package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/api"
	"github.com/4Nest/moviepilot-neo-go/internal/auth"
	"github.com/4Nest/moviepilot-neo-go/internal/config"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/eventbus"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
	"github.com/4Nest/moviepilot-neo-go/internal/mediaserver"
)

func TestDashboardAnd404Fixes(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()

	boot := &config.BootstrapConfig{
		ProjectName:                      "MoviePilot",
		Host:                             "127.0.0.1",
		Port:                             3801,
		ConfigDir:                        tmpDir,
		LogDir:                           filepath.Join(tmpDir, "logs"),
		DBType:                           "sqlite",
		DBSQLitePath:                     filepath.Join(tmpDir, "user.db"),
		DBWALEnable:                      true,
		SecretKey:                        "dash404_secret_key",
		ResourceSecretKey:                "dash404_res_key",
		APIToken:                         "dash404_api_token",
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
	logMgr, err := logging.NewManager(logging.Config{LogDir: boot.LogDir, DefaultLevel: "INFO"})
	if err != nil {
		t.Fatal(err)
	}
	defer logMgr.Close(ctx)
	bus := eventbus.New(16)
	defer bus.Close()
	authSvc := auth.NewService(boot, database, logMgr, nil, nil)
	if err := authSvc.EnsureDefaultAdmin(ctx); err != nil {
		t.Fatal(err)
	}

	plexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/identity":
			_ = json.NewEncoder(w).Encode(map[string]any{"MediaContainer": map[string]any{"machineIdentifier": "m1"}})
		case "/library/sections":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"Directory": []map[string]any{
						{"key": "1", "title": "动画电影", "type": "movie", "Location": []map[string]any{{"path": "/media/anime"}}},
					},
				},
			})
		case "/library/sections/1/all":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"Metadata": []map[string]any{
						{"thumb": "/library/metadata/45563/thumb", "art": "/library/metadata/45563/art"},
					},
				},
			})
		case "/photo/:/transcode":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("PNGMOCK"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer plexSrv.Close()

	msMgr := mediaserver.NewManager(100*time.Millisecond, nil)
	defer msMgr.Close(ctx)
	if _, err := msMgr.Register(mediaserver.ServerConfig{
		Name: "PLEX", Type: mediaserver.ServerTypePlex, Host: plexSrv.URL, APIKey: "tok", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := database.SetConfig(ctx, "MediaServers", []map[string]any{
		{"name": "PLEX", "type": "plex", "enabled": true},
	}); err != nil {
		t.Fatal(err)
	}

	// 插入存量 Plex item（带 /library/metadata/ 前缀）
	if _, err := database.Exec(ctx,
		`INSERT INTO mediaserveritem (server, library, item_id, item_type, title, year, tmdbid) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		"PLEX", "1", "/library/metadata/45563", "电影", "想你了", "2026", 12345,
	); err != nil {
		t.Fatal(err)
	}

	srv := api.NewServer(api.Dependencies{
		Config:      cfgMgr,
		DB:          database,
		Logs:        logMgr,
		Bus:         bus,
		Auth:        authSvc,
		MediaServer: msMgr,
	})
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	tok := loginTestToken(t, ts.URL, "admin", "Admin@2026!")

	// 1. /api/v1/anilist/popular-this-season 不再返回 404
	resp, body := doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/anilist/popular-this-season", tok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("anilist/popular-this-season status=%d body=%s", resp.StatusCode, string(body))
	}

	// 2. /api/v1/mediaserver/latest 归一化 Plex ratingKey
	resp, body = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/mediaserver/latest", tok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("mediaserver/latest status=%d body=%s", resp.StatusCode, string(body))
	}
	var latest []map[string]any
	if err := json.Unmarshal(body, &latest); err != nil || len(latest) == 0 {
		t.Fatalf("latest 解析失败: %v body=%s", err, string(body))
	}
	imgURL, _ := latest[0]["image"].(string)
	if !strings.HasPrefix(imgURL, "/api/v1/mediaserver/image/45563?") {
		t.Fatalf("Plex latest 图片 URL 应归一化为纯数字 ratingKey，实际: %s", imgURL)
	}

	// 3. /api/v1/mediaserver/library 对 Plex 附带 &library=1
	resp, body = doAuthedJSON(t, http.MethodGet, ts.URL+"/api/v1/mediaserver/library", tok, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("mediaserver/library status=%d", resp.StatusCode)
	}
	var libs []map[string]any
	if err := json.Unmarshal(body, &libs); err != nil || len(libs) == 0 {
		t.Fatalf("library 解析失败: %v", err)
	}
	libImg, _ := libs[0]["image"].(string)
	if !strings.Contains(libImg, "library=1") {
		t.Fatalf("Plex 媒体库图片 URL 应含 library=1，实际: %s", libImg)
	}

	// 4. 实际请求两类 Plex 图片代理均返回 200 图片流（不再 404）
	for _, path := range []string{
		imgURL + "&token=dash404_api_token",
		libImg + "&token=dash404_api_token",
	} {
		r2, d2 := doAuthedJSON(t, http.MethodGet, ts.URL+path, tok, nil)
		if r2.StatusCode != http.StatusOK || string(d2) != "PNGMOCK" {
			t.Fatalf("Plex 图片代理失败 path=%s status=%d body=%q", path, r2.StatusCode, string(d2))
		}
	}
}
