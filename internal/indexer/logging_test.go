package indexer

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
)

type stubFilter struct{}

func (stubFilter) Evaluate(_ context.Context, _ string, _ *domain.ParsedMedia, t *domain.TorrentInfo) (*domain.FilterDecision, error) {
	if strings.Contains(t.Title, "REJECT") {
		return &domain.FilterDecision{Passed: false, RejectReason: "低画质"}, nil
	}
	return &domain.FilterDecision{Passed: true, EncodedPriority: 100}, nil
}

type stubSpider struct {
	results map[string]SpiderResult
	errs    map[string]error
}

func (s *stubSpider) Name() string  { return "stub_log" }
func (s *stubSpider) PageSize() int { return 50 }
func (s *stubSpider) Search(_ context.Context, site *ResolvedSite, _ string, _ domain.MediaType, _ string, _ int) (SpiderResult, error) {
	if err, ok := s.errs[site.Def.Domain]; ok {
		return s.results[site.Def.Domain], err
	}
	return s.results[site.Def.Domain], nil
}

func TestSearchEngineAndSentinelStructuredLogging(t *testing.T) {
	logMgr, err := logging.NewManager(logging.Config{LogDir: t.TempDir(), DefaultLevel: "INFO"})
	if err != nil {
		t.Fatal(err)
	}
	defer logMgr.Close(context.Background())

	sentinel := NewSiteHealthSentinel(nil)
	sentinel.Configure(true, 1, time.Minute)
	sentinel.SetLogger(logMgr.Logger(domain.ScopeSearch))

	spiders := NewSpiderRegistry(nil, nil)
	spiders.register(&stubSpider{
		results: map[string]SpiderResult{
			"good.test": {
				PageSize: 50,
				Torrents: []domain.TorrentInfo{
					{SiteDomain: "good.test", SiteName: "GoodSite", Title: "Movie.2025.2160p", InfoHash: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
					{SiteDomain: "good.test", SiteName: "GoodSite", Title: "Movie.2025.2160p.DUP", InfoHash: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
					{SiteDomain: "good.test", SiteName: "GoodSite", Title: "Movie.2025.REJECT", InfoHash: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
				},
			},
			"bad.test": {AuthFailed: true},
		},
		errs: map[string]error{
			"bad.test": errors.New("HTTP 403 cookie expired"),
		},
	})

	eng := NewSearchEngine(spiders, sentinel)
	eng.SetLogger(logMgr.Logger(domain.ScopeSearch))

	ctx := logging.WithTraceID(context.Background(), "trace-search-001")
	items := eng.Search(ctx, SearchRequest{
		Keywords: []string{"Movie"},
		Filter:   stubFilter{},
		Sites: []*ResolvedSite{
			{Def: SiteDefinition{Domain: "good.test", Name: "GoodSite", Schema: "stub_log"}},
			{Def: SiteDefinition{Domain: "bad.test", Name: "BadSite", Schema: "stub_log"}},
		},
	}, nil)
	if len(items) != 2 {
		t.Fatalf("去重后应保留 2 条，实际=%d", len(items))
	}

	// 恢复熔断站点应打恢复 INFO
	sentinel.RecordSuccess("bad.test")

	res, err := logMgr.Query(domain.LogQueryParams{Scope: domain.ScopeSearch, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	var hasSummary, hasSiteWarn, hasTrip, hasRecover bool
	for _, rec := range res.Items {
		if strings.Contains(rec.Message, "多站聚合搜索完成") {
			hasSummary = true
			if rec.TraceID != "trace-search-001" {
				t.Fatalf("搜索汇总未透传 trace_id: %q", rec.TraceID)
			}
			if rec.Fields["raw_count"] != float64(3) && rec.Fields["raw_count"] != int64(3) && rec.Fields["raw_count"] != 3 {
				t.Fatalf("raw_count 字段异常: %+v", rec.Fields)
			}
			if rec.Fields["dup_skipped"] != float64(1) && rec.Fields["dup_skipped"] != int64(1) && rec.Fields["dup_skipped"] != 1 {
				t.Fatalf("dup_skipped 字段异常: %+v", rec.Fields)
			}
			if rec.Fields["l1_filtered"] != float64(1) && rec.Fields["l1_filtered"] != int64(1) && rec.Fields["l1_filtered"] != 1 {
				t.Fatalf("l1_filtered 字段异常: %+v", rec.Fields)
			}
		}
		if rec.Level == "WARN" && strings.Contains(rec.Message, "BadSite") && strings.Contains(rec.Message, "搜索异常") {
			hasSiteWarn = true
		}
		if rec.Level == "WARN" && strings.Contains(rec.Message, "触发健康熔断") {
			hasTrip = true
		}
		if rec.Level == "INFO" && strings.Contains(rec.Message, "恢复健康，已解除熔断") {
			hasRecover = true
		}
	}
	if !hasSummary || !hasSiteWarn || !hasTrip || !hasRecover {
		t.Fatalf("搜索与哨兵日志覆盖不全: summary=%v warn=%v trip=%v recover=%v items=%+v", hasSummary, hasSiteWarn, hasTrip, hasRecover, res.Items)
	}
}
