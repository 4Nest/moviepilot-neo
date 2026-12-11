package mediaserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPlexRatingKeyAndFetchImage(t *testing.T) {
	cases := map[string]string{
		"45563":                    "45563",
		"/library/metadata/45563":  "45563",
		"/library/metadata/12345/": "12345",
		"":                         "",
		"../etc/passwd":            "",
		"abc":                      "",
	}
	for in, want := range cases {
		if got := PlexRatingKey(in); got != want {
			t.Fatalf("PlexRatingKey(%q) = %q, want %q", in, got, want)
		}
	}

	var seenTranscodeURL []string
	plexSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Plex-Token") != "plex_tok" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/identity":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{"machineIdentifier": "mach-99"},
			})
		case "/library/sections/1/all":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"MediaContainer": map[string]any{
					"Metadata": []map[string]any{
						{"thumb": "/library/metadata/9001/thumb/11", "art": "/library/metadata/9001/art/22"},
					},
				},
			})
		case "/photo/:/transcode":
			seenTranscodeURL = append(seenTranscodeURL, r.URL.Query().Get("url"))
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte("JPEGDATA"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer plexSrv.Close()

	cli := NewPlexClient(ServerConfig{
		Name:    "PLEX",
		Type:    ServerTypePlex,
		Host:    plexSrv.URL,
		APIKey:  "plex_tok",
		Enabled: true,
	})

	// 1. 条目海报（兼容 "/library/metadata/45563" 存量格式）
	rc, ct, err := cli.FetchImage(context.Background(), "/library/metadata/45563", "Primary", 360, false)
	if err != nil {
		t.Fatalf("FetchImage item 失败: %v", err)
	}
	data, _ := io.ReadAll(rc)
	rc.Close()
	if ct != "image/jpeg" || string(data) != "JPEGDATA" {
		t.Fatalf("意外图片响应 ct=%s data=%q", ct, string(data))
	}

	// 2. 媒体库卡片（librarySection=true）应取最新条目 art 并走 transcode
	rc2, _, err := cli.FetchImage(context.Background(), "1", "Primary", 480, true)
	if err != nil {
		t.Fatalf("FetchImage library 失败: %v", err)
	}
	rc2.Close()

	if len(seenTranscodeURL) != 2 || seenTranscodeURL[0] != "/library/metadata/45563/thumb" || seenTranscodeURL[1] != "/library/metadata/9001/art/22" {
		t.Fatalf("transcode url 不符合预期: %v", seenTranscodeURL)
	}

	// 3. BuildPlayURL 兼容 "/library/metadata/45563"
	playURL := cli.BuildPlayURL(context.Background(), "/library/metadata/45563")
	if playURL == "" || playURL == plexSrv.URL+"/web/index.html" {
		t.Fatalf("BuildPlayURL 未生成详情跳转链接: %s", playURL)
	}
}
