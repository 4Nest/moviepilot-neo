package notify

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestTelegramVerifyWebhookSecretEmptyDenied(t *testing.T) {
	ctx := context.Background()

	// 1. nil 客户端与空 Secret 客户端绝不放行
	var nilTG *TelegramClient
	if nilTG.HasWebhookSecret() || nilTG.VerifyWebhookSecret("") || nilTG.VerifyWebhookSecret("any") {
		t.Fatal("nil TelegramClient 必须拒绝 Webhook Secret 校验")
	}

	emptyTG := NewTelegramClient(TelegramConfig{
		BotToken:      "123456:TEST",
		WebhookSecret: "   ",
	})
	if emptyTG.HasWebhookSecret() {
		t.Fatal("空白 WebhookSecret 不应视为已配置")
	}
	if emptyTG.VerifyWebhookSecret("") || emptyTG.VerifyWebhookSecret("anything") {
		t.Fatal("webhookSecret 为空时 VerifyWebhookSecret 必须返回 false，严禁无条件放行")
	}

	rawUpd, _ := json.Marshal(TelegramUpdate{
		UpdateID: 100,
		Message: &TelegramMessage{
			MessageID: 1,
			Chat:      TelegramChat{ID: 123},
			Text:      "ping",
		},
	})
	called := false
	err := emptyTG.HandleWebhookUpdate(ctx, rawUpd, "", TelegramInteractionHandler{
		OnTextMessage: func(_ context.Context, _ *TelegramMessage) error {
			called = true
			return nil
		},
	})
	if err == nil || called {
		t.Fatalf("未配置 webhookSecret 时 HandleWebhookUpdate 必须拒绝执行，actual err=%v called=%v", err, called)
	}

	// 2. 配置有效 Secret 后仅精确匹配放行
	secTG := NewTelegramClient(TelegramConfig{
		BotToken:      "123456:TEST",
		WebhookSecret: "tg-sec-xyz",
	})
	if !secTG.HasWebhookSecret() {
		t.Fatal("非空 WebhookSecret 应返回 HasWebhookSecret=true")
	}
	if secTG.VerifyWebhookSecret("") || secTG.VerifyWebhookSecret("wrong-sec") {
		t.Fatal("空或错误 Secret 必须校验失败")
	}
	if !secTG.VerifyWebhookSecret("tg-sec-xyz") || !secTG.VerifyWebhookSecret(" tg-sec-xyz ") {
		t.Fatal("合法 Secret 必须校验通过")
	}
	if err := secTG.HandleWebhookUpdate(ctx, rawUpd, "tg-sec-xyz", TelegramInteractionHandler{
		OnTextMessage: func(_ context.Context, _ *TelegramMessage) error {
			called = true
			return nil
		},
	}); err != nil || !called {
		t.Fatalf("合法 Secret 应正常分发 Update: err=%v called=%v", err, called)
	}

	// 3. HandleVerifiedWebhookUpdate 供上层已完成 API_TOKEN 鉴权后调用
	called = false
	if err := emptyTG.HandleVerifiedWebhookUpdate(ctx, rawUpd, TelegramInteractionHandler{
		OnTextMessage: func(_ context.Context, _ *TelegramMessage) error {
			called = true
			return nil
		},
	}); err != nil || !called {
		t.Fatalf("HandleVerifiedWebhookUpdate 应正常解析并分发: err=%v called=%v", err, called)
	}
}

func TestValidateExternalURLAndClientAllowedPrivateRanges(t *testing.T) {
	ctx := context.Background()
	SetAllowedPrivateRangesResolver(nil)
	t.Cleanup(func() { SetAllowedPrivateRangesResolver(nil) })

	// 1. JSON 数组格式：放行白名单 CIDR，未放行内网/回环/元数据仍阻断
	t.Setenv("IMAGE_PROXY_ALLOWED_PRIVATE_RANGES", `["198.18.0.0/16", "192.168.50.0/24", "100.64.0.0/10"]`)
	allowed := []string{
		"https://198.18.0.1/poster.jpg",
		"http://192.168.50.8:8080/poster.jpg",
		"http://100.64.5.9/poster.jpg",
	}
	for _, u := range allowed {
		if err := ValidateExternalURL(ctx, u, false); err != nil {
			t.Fatalf("白名单 CIDR URL %q 应放行，实际 err=%v", u, err)
		}
	}
	blocked := []string{
		"http://192.168.1.10/poster.jpg",
		"http://10.0.0.1/poster.jpg",
		"http://127.0.0.1:8080/poster.jpg",
		"http://169.254.169.254/latest/meta-data/",
	}
	for _, u := range blocked {
		if err := ValidateExternalURL(ctx, u, false); !errors.Is(err, ErrSSRFBlocked) {
			t.Fatalf("非白名单受限 URL %q 仍须被拦截，实际 err=%v", u, err)
		}
	}

	// 2. 逗号分隔格式 + 无效/全通通配符防御（0.0.0.0/0 绝不可放行）
	t.Setenv("IMAGE_PROXY_ALLOWED_PRIVATE_RANGES", "bad-cidr, 0.0.0.0/0, 10.88.0.0/16, 172.20.1.5")
	if err := ValidateExternalURL(ctx, "http://10.88.2.3/a.png", false); err != nil {
		t.Fatalf("逗号分隔 CIDR 10.88.0.0/16 应放行: %v", err)
	}
	if err := ValidateExternalURL(ctx, "http://172.20.1.5/a.png", false); err != nil {
		t.Fatalf("单 IP 白名单 172.20.1.5 应放行: %v", err)
	}
	if err := ValidateExternalURL(ctx, "http://192.168.1.1/a.png", false); !errors.Is(err, ErrSSRFBlocked) {
		t.Fatalf("0.0.0.0/0 必须被忽略且不能放行非白名单私网，实际 err=%v", err)
	}

	// 3. NewSSRFSafeHTTPClient 建连阶段同样遵守白名单放行与非白名单阻断
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	// 先未放行 127.0.0.1 -> 建连被 ErrSSRFBlocked 阻断
	t.Setenv("IMAGE_PROXY_ALLOWED_PRIVATE_RANGES", `["198.18.0.0/16"]`)
	cli := NewSSRFSafeHTTPClient(3*time.Second, false)
	if _, err := cli.Get(srv.URL); err == nil || !strings.Contains(err.Error(), ErrSSRFBlocked.Error()) {
		t.Fatalf("未放行 loopback 时 NewSSRFSafeHTTPClient 应阻断请求，实际 err=%v", err)
	}

	// 放行 127.0.0.1/32 -> 真实建连成功
	t.Setenv("IMAGE_PROXY_ALLOWED_PRIVATE_RANGES", `["127.0.0.1/32"]`)
	resp, err := cli.Get(srv.URL)
	if err != nil {
		t.Fatalf("白名单放行 127.0.0.1/32 后请求失败: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("期望 HTTP 200，实际 %d", resp.StatusCode)
	}
}
