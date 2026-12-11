package cloud115

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/logging"
)

func TestCloud115GuardCooldownRecoveryAndChannelSwitchLogging(t *testing.T) {
	logMgr, err := logging.NewManager(logging.Config{LogDir: t.TempDir(), DefaultLevel: "INFO"})
	if err != nil {
		t.Fatal(err)
	}
	defer logMgr.Close(context.Background())

	// 1. 验证 CloudGuard 触发冷却 WARN 与到期自动恢复 INFO
	qos := NewQoSScheduler("u115", 10, 10, 40*time.Millisecond, nil, nil)
	defer qos.Close()
	qos.SetLogger(logMgr.Logger(domain.ScopeCloud115))

	ctx := logging.WithTraceID(context.Background(), "trace-c115-001")
	qos.TripGuard(ctx, "HTTP 429 限流", 40*time.Millisecond)
	if !qos.IsGlobalGuardActive() {
		t.Fatal("TripGuard 后应进入冷却态")
	}
	time.Sleep(60 * time.Millisecond)
	if qos.IsGlobalGuardActive() {
		t.Fatal("冷却到期后应自动退出冷却态")
	}

	// 2. 验证 Cookie 通道 429 后热切至 OpenAPI 通道日志（绝不泄露 Cookie/Token/签名）
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/files/download"):
			w.WriteHeader(http.StatusTooManyRequests)
		case r.URL.Path == "/open/ufile/downurl":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"pk1":{"file_name":"demo.mkv","file_size":1024,"pick_code":"pk1","url":{"url":"https://cdn.115.com/demo.mkv?sign=secret_sig_999&t=4100000000"}}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cli := NewClient(Config{
		StorageSlug:     "u115",
		WebAPIBaseURL:   srv.URL,
		OpenAPIBaseURL:  srv.URL,
		ChannelPriority: PriorityCookieFirst,
		GuardCooldown:   5 * time.Second,
		Cookies: []CookieCredential{
			{ID: "ck-1", App: AppWeb, Cookie: "UID=secret_uid; SEID=secret_seid_888"},
		},
		OpenAPI: OpenAPICredential{
			AccessToken: "secret_openapi_token_777",
			ExpiresIn:   7200,
			RefreshTime: time.Now().Unix(),
		},
		Logger: logMgr.Logger(domain.ScopeCloud115),
	})
	defer cli.Close()

	link, err := cli.ResolveDirectLink(ctx, domain.CloudLinkRequest{
		StorageSlug: "u115",
		PickCode:    "pk1",
		Priority:    domain.QoSP0Realtime,
	})
	if err != nil || link == nil || link.Channel != "openapi" {
		t.Fatalf("应从 429 Cookie 通道热切至 openapi 成功: link=%+v err=%v", link, err)
	}

	res, _ := logMgr.Query(domain.LogQueryParams{Scope: domain.ScopeCloud115, Limit: 30})
	var hasTrip, hasRecover, hasFailover bool
	for _, rec := range res.Items {
		for _, secret := range []string{"secret_seid_888", "secret_openapi_token_777", "secret_sig_999"} {
			if strings.Contains(rec.Message, secret) {
				t.Fatalf("cloud115 日志泄露敏感信息 %q: %+v", secret, rec)
			}
		}
		if rec.Level == "WARN" && strings.Contains(rec.Message, "CloudGuard 风控冷却触发") {
			hasTrip = true
		}
		if rec.Level == "INFO" && strings.Contains(rec.Message, "自动恢复正常调度") {
			hasRecover = true
		}
		if rec.Level == "WARN" && strings.Contains(rec.Message, "热切至[openapi]成功") {
			hasFailover = true
		}
	}
	if !hasTrip || !hasRecover || !hasFailover {
		t.Fatalf("cloud115 日志缺失: trip=%v recover=%v failover=%v items=%+v", hasTrip, hasRecover, hasFailover, res.Items)
	}
}
