package mediaproxy

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
)

type stubProxyResolver struct {
	err error
}

func (r *stubProxyResolver) ResolveDirectLink(_ context.Context, req domain.CloudLinkRequest) (*domain.CloudDirectLink, error) {
	if r.err != nil {
		return nil, r.err
	}
	return &domain.CloudDirectLink{
		URL:       "https://cdn.example.com/v.mkv?sign=secret_proxy_sig",
		ExpiresAt: time.Now().Add(10 * time.Minute),
		PickCode:  req.PickCode,
	}, nil
}
func (r *stubProxyResolver) PrewarmDirectLink(context.Context, domain.CloudLinkRequest) error { return nil }
func (r *stubProxyResolver) GuardState(context.Context, string) domain.CloudGuardState {
	return domain.CloudGuardState{}
}

func TestMediaProxyLoggingIsolationAndWarnings(t *testing.T) {
	logMgr, err := logging.NewManager(logging.Config{LogDir: t.TempDir(), DefaultLevel: "INFO"})
	if err != nil {
		t.Fatal(err)
	}
	defer logMgr.Close(context.Background())

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	resolver := &stubProxyResolver{}
	secret := "test-signing-secret-123456"
	p, err := NewProxy(Config{
		Enabled:       true,
		ServerType:    "emby",
		UpstreamURL:   upstream.URL,
		SigningSecret: secret,
		CloudResolver: resolver,
		Logger:        logMgr.Logger(domain.ScopeMediaProxy),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	sig, err := SignNeoSig(secret, NeoSigPayload{
		ItemID:      "101",
		StorageSlug: "u115",
		PickCode:    "pk_ok",
		ExpiresAt:   time.Now().Add(time.Hour).Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 正常 302 回源成功 -> INFO 留在 mediaproxy，不进 all
	req1 := httptest.NewRequest(http.MethodGet, "/emby/Videos/101/stream?neo_sig="+sig, nil)
	rec1 := httptest.NewRecorder()
	p.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusFound {
		t.Fatalf("期望 302，实际=%d", rec1.Code)
	}

	// 2. 直链解析失败 -> WARN 进 mediaproxy 且镜像进 all
	resolver.err = errors.New("115 429 rate limited")
	sig2, _ := SignNeoSig(secret, NeoSigPayload{
		ItemID:      "102",
		StorageSlug: "u115",
		PickCode:    "pk_fail",
		ExpiresAt:   time.Now().Add(time.Hour).Unix(),
	})
	req2 := httptest.NewRequest(http.MethodGet, "/emby/Videos/102/stream?neo_sig="+sig2, nil)
	rec2 := httptest.NewRecorder()
	p.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusBadGateway {
		t.Fatalf("期望 502，实际=%d", rec2.Code)
	}

	// 3. 无效 neo_sig 回源降级 -> WARN 进 all
	req3 := httptest.NewRequest(http.MethodGet, "/emby/Videos/103/stream?neo_sig=invalid.token", nil)
	rec3 := httptest.NewRecorder()
	p.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("回源透传期望 200，实际=%d", rec3.Code)
	}

	mpRes, _ := logMgr.Query(domain.LogQueryParams{Scope: domain.ScopeMediaProxy, Limit: 20})
	allRes, _ := logMgr.Query(domain.LogQueryParams{Scope: domain.ScopeAll, Limit: 20})

	var has302Info, hasFailWarn, hasFallbackWarn bool
	for _, r := range mpRes.Items {
		if strings.Contains(r.Message, "secret_proxy_sig") {
			t.Fatalf("mediaproxy 日志泄露签名: %+v", r)
		}
		if r.Level == "INFO" && strings.Contains(r.Message, "302 直链回源签发成功") {
			has302Info = true
		}
	}
	for _, r := range allRes.Items {
		if r.Scope == domain.ScopeMediaProxy && r.Level == "INFO" {
			t.Fatalf("mediaproxy 正常 302 INFO 不应镜像进 all: %+v", r)
		}
		if r.Level == "WARN" && strings.Contains(r.Message, "302 重定向解析云端直链失败") {
			hasFailWarn = true
		}
		if r.Level == "WARN" && strings.Contains(r.Message, "回源降级透传至上游媒体服") {
			hasFallbackWarn = true
		}
	}
	if !has302Info || !hasFailWarn || !hasFallbackWarn {
		t.Fatalf("mediaproxy 日志覆盖不足: ok302=%v fail=%v fallback=%v", has302Info, hasFailWarn, hasFallbackWarn)
	}
}
