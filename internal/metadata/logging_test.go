package metadata

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
)

func TestMetadataLoggingScopeIsolationAndDegradeWarn(t *testing.T) {
	logMgr, err := logging.NewManager(logging.Config{LogDir: t.TempDir(), DefaultLevel: "INFO"})
	if err != nil {
		t.Fatal(err)
	}
	defer logMgr.Close(context.Background())

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/movie/100") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":100,"title":"测试电影","original_title":"Test Movie","release_date":"2025-01-01"}`))
			return
		}
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	tmdb := NewTMDBClient(TMDBConfig{BaseURL: srv.URL, APIKeyOrToken: "secret_tmdb_key_999"})
	agg := NewAggregator(AggregatorConfig{
		TMDB:   tmdb,
		Logger: logMgr.Logger(domain.ScopeMetadata),
	})

	ctx := logging.WithTraceID(context.Background(), "trace-meta-001")
	// 1. 正常刮削：INFO 留在 metadata，不进 all
	if _, err := agg.Scrape(ctx, ScrapeQuery{TMDBID: 100, MediaType: domain.MediaTypeMovie}); err != nil {
		t.Fatal(err)
	}
	// 2. 限流失败：WARN 同时镜像进 all
	_, _ = agg.Scrape(ctx, ScrapeQuery{TMDBID: 429, MediaType: domain.MediaTypeMovie, Title: "限流影片"})

	metaRes, _ := logMgr.Query(domain.LogQueryParams{Scope: domain.ScopeMetadata, Limit: 20})
	allRes, _ := logMgr.Query(domain.LogQueryParams{Scope: domain.ScopeAll, Limit: 20})

	var metaInfo, allWarn int
	for _, rec := range metaRes.Items {
		if strings.Contains(rec.Message, "secret_tmdb_key_999") {
			t.Fatalf("泄露 TMDB Key: %+v", rec)
		}
		if rec.Level == "INFO" && strings.Contains(rec.Message, "元数据刮削完成") {
			metaInfo++
		}
	}
	for _, rec := range allRes.Items {
		if rec.Scope == domain.ScopeMetadata && rec.Level == "INFO" {
			t.Fatalf("metadata 正常 INFO 不应镜像进 all: %+v", rec)
		}
		if rec.Scope == domain.ScopeMetadata && rec.Level == "WARN" && strings.Contains(rec.Message, "元数据多源识别失败") {
			allWarn++
		}
	}
	if metaInfo != 1 || allWarn != 1 {
		t.Fatalf("metadata 日志隔离不符预期: metaInfo=%d allWarn=%d", metaInfo, allWarn)
	}
}
