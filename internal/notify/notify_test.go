package notify

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func TestTelegramRichHTMLNoBlockquoteNoHeadingAndBalancedSplit(t *testing.T) {
	// 1. 验证无衬线标题 <p><b>...</b></p>、绝不输出 <h1>-<h6> 与 <blockquote>
	card := BuildRichHTMLCard(
		"葬送的芙莉莲 开始下载",
		"站点：示例站点\n大小：2.45 GB\n质量：2160p\n标签：国语 中字 特效\n简介：这是一段很美的剧情简介。\n错误：连接超时详情\n时间：2026-12-09 20:00",
		RichRenderOptions{
			Buttons: [][]RichButton{
				{{Text: "复制", CopyText: "abc", CallbackData: "cb:copy", Style: "primary"}},
			},
			AllowExtended: true,
		},
	)
	lower := strings.ToLower(card)
	if !strings.Contains(card, "<p><b>葬送的芙莉莲 开始下载</b></p>") {
		t.Fatalf("标题未使用无衬线 <p><b>...</b></p>: %s", card)
	}
	for _, forbidden := range []string{"<h1", "<h2", "<h3", "<h4", "<h5", "<h6", "<blockquote", "</blockquote>"} {
		if strings.Contains(lower, forbidden) {
			t.Fatalf("Rich HTML 包含禁止标签 %q: %s", forbidden, card)
		}
	}
	if strings.Contains(lower, "<details") {
		t.Fatalf("短错误/原因应直接外显，不应被自动折叠进 <details>: %s", card)
	}
	if !strings.Contains(card, "连接超时详情") {
		t.Fatalf("短错误详情未直接展示: %s", card)
	}

	// 即使显式 HTML 或 Markdown 输入带 <h1> / <blockquote> / > 引用，也必须被彻底消除
	sanitized := BuildRichHTMLCard("标题", "<h1>大标题</h1><blockquote>引用正文</blockquote>", RichRenderOptions{ExplicitHTML: true})
	if strings.Contains(strings.ToLower(sanitized), "blockquote") || strings.Contains(strings.ToLower(sanitized), "<h1") {
		t.Fatalf("显式 HTML 未净化禁止标签: %s", sanitized)
	}

	// 降级为经典 HTML 同样绝不能出现 <blockquote>（包括 <details> 降级后）
	legacy := DowngradeRichHTMLToLegacyHTML(card)
	if strings.Contains(strings.ToLower(legacy), "blockquote") {
		t.Fatalf("降级后经典 HTML 严禁出现 blockquote: %s", legacy)
	}

	// 2. 标签栈平衡安全分段验证：分段内开闭标签完全配对，续开 <details> 补 <summary>续</summary>
	longDetails := "<details><summary>诊断日志</summary><p><b>" + strings.Repeat("错误行内容&amp;细节\n", 25) + "</b></p></details>"
	chunks := SplitRichHTMLBalanced(longDetails, 120)
	if len(chunks) < 3 {
		t.Fatalf("期望拆分为至少 3 段，实际=%d", len(chunks))
	}
	for i, ch := range chunks {
		if strings.Count(ch, "<details>") != strings.Count(ch, "</details>") {
			t.Fatalf("第 %d 段 <details> 标签不平衡: %s", i, ch)
		}
		if strings.Count(ch, "<b>") != strings.Count(ch, "</b>") {
			t.Fatalf("第 %d 段 <b> 标签不平衡: %s", i, ch)
		}
		if strings.Count(ch, "<p>") != strings.Count(ch, "</p>") {
			t.Fatalf("第 %d 段 <p> 标签不平衡: %s", i, ch)
		}
		if i > 0 && strings.Contains(ch, "<details>") && !strings.Contains(ch, "<summary>续</summary>") {
			t.Fatalf("续块重开 <details> 未补充 <summary>续</summary>: %s", ch)
		}
	}
}

func TestTelegramGateway404CircuitBreakerAndBidirectionalInteraction(t *testing.T) {
	ctx := context.Background()
	var (
		mu             sync.Mutex
		richCalls      int
		legacyCalls    int
		editCalls      int
		answerCalls    int
		lastLegacyBody map[string]any
		lastEditBody   map[string]any
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		defer mu.Unlock()

		switch {
		case strings.HasSuffix(r.URL.Path, "/sendRichMessage"):
			richCalls++
			// 模拟旧 Bot API 网关返回 404 method not found，触发熔断降级
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error_code": 404, "description": "Not Found: method not found"})
		case strings.HasSuffix(r.URL.Path, "/sendMessage"):
			legacyCalls++
			lastLegacyBody = body
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{"message_id": 1001}})
		case strings.HasSuffix(r.URL.Path, "/editMessageText"):
			editCalls++
			lastEditBody = body
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": map[string]any{"message_id": 1001}})
		case strings.HasSuffix(r.URL.Path, "/answerCallbackQuery"):
			answerCalls++
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	tg := NewTelegramClient(TelegramConfig{
		BotToken:           "123456:TEST-SECRET-TOKEN",
		DefaultChatID:      "999001",
		APIBaseURL:         srv.URL,
		WebhookSecret:      "wh-secret",
		RichMessageEnabled: true,
		RichCooldown:       5 * time.Minute,
		HTTPClient:         srv.Client(),
	})

	// 首次发送：先走 sendRichMessage -> 404 熔断 -> 自动降级 sendMessage (HTML且无 blockquote)
	msgID, err := tg.Send(ctx, domain.NotificationMessage{
		Title:   "测试卡片",
		Text:    "站点：演示站\n大小：1.2 GB\n错误：模拟详情",
		Buttons: BuildDeleteConfirmButtons("emby-42"),
	})
	if err != nil || msgID != "1001" {
		t.Fatalf("TG 降级发送失败: id=%q err=%v", msgID, err)
	}
	if !tg.IsRichCircuitOpen() {
		t.Fatalf("期望 404 后开启 Rich 熔断冷却")
	}

	// 第二次发送应直接跳过 sendRichMessage（熔断生效）
	if _, err := tg.Send(ctx, domain.NotificationMessage{Title: "第二条", Text: "正文"}); err != nil {
		t.Fatalf("TG 第二次发送失败: %v", err)
	}
	mu.Lock()
	if richCalls != 1 || legacyCalls != 2 {
		t.Fatalf("期望 richCalls=1 legacyCalls=2，实际 rich=%d legacy=%d", richCalls, legacyCalls)
	}
	if textStr, _ := lastLegacyBody["text"].(string); strings.Contains(strings.ToLower(textStr), "blockquote") {
		t.Fatalf("降级后发送正文包含 blockquote: %s", textStr)
	}
	mu.Unlock()

	// 验证磁力 / ed2k / 115 / 115cdn / anxia 链接自动识别触发入库回调
	var gotIngest IngestEvent
	rawMsgUpdate, _ := json.Marshal(TelegramUpdate{
		UpdateID: 1,
		Message: &TelegramMessage{
			MessageID: 55,
			From:      &TelegramUser{ID: 777, Username: "alice"},
			Chat:      TelegramChat{ID: 999001},
			Text: "请帮我入库：\n" +
				"magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567\n" +
				"ed2k://|file|Movie.mkv|123456|ABCDEF0123456789ABCDEF0123456789|/\n" +
				"https://115.com/s/sw3a1b2c3d4?password=ab12\n" +
				"https://115cdn.com/s/sw9z8y7x6w5 访问码：cd34\n" +
				"https://anxia.com/s/sw555666777?password=ef56",
		},
	})
	handler := TelegramInteractionHandler{
		OnIngestLink: func(_ context.Context, ev IngestEvent) error {
			gotIngest = ev
			return nil
		},
		OnDeleteConfirm: func(_ context.Context, ev DeleteConfirmEvent) (*CallbackResponse, error) {
			if ev.ItemID != "emby-42" || !ev.Confirmed {
				t.Errorf("删片确认回调参数异常: %+v", ev)
			}
			return &CallbackResponse{
				ToastText:    "已删除",
				UpdateCard:   true,
				UpdatedTitle: "删片已完成",
				UpdatedText:  "条目 emby-42 已被确认删除。",
			}, nil
		},
		OnRequestApproval: func(_ context.Context, ev RequestApprovalEvent) (*CallbackResponse, error) {
			if ev.RequestID != "req-99" || !ev.Approved {
				t.Errorf("求片审批回调参数异常: %+v", ev)
			}
			return &CallbackResponse{
				ToastText:    "已批准求片",
				UpdateCard:   true,
				UpdatedTitle: "求片已批准",
				UpdatedText:  "求片单 req-99 已加入订阅。",
			}, nil
		},
	}

	if err := tg.HandleWebhookUpdate(ctx, rawMsgUpdate, "wh-secret", handler); err != nil {
		t.Fatalf("处理入库消息 Update 失败: %v", err)
	}
	if len(gotIngest.Links) != 5 {
		t.Fatalf("期望识别 5 条入库链接 (magnet+ed2k+3个115域名)，实际=%d (%+v)", len(gotIngest.Links), gotIngest.Links)
	}
	shareCodes := map[string]string{}
	for _, l := range gotIngest.Links {
		if l.Kind == "share115" {
			shareCodes[l.ShareCode] = l.ReceiveCode
		}
	}
	if shareCodes["sw3a1b2c3d4"] != "ab12" || shareCodes["sw9z8y7x6w5"] != "cd34" || shareCodes["sw555666777"] != "ef56" {
		t.Fatalf("115 分享码/访问码解析不完整: %+v", shareCodes)
	}

	// 验证删片二次确认与求片审批 inline callback 并自动原地 Edit 更新卡片与按钮状态
	for _, cbData := range []string{"del:confirm:emby-42", "req:approve:req-99"} {
		cbBytes, _ := json.Marshal(TelegramUpdate{
			UpdateID: 2,
			CallbackQuery: &TelegramCallbackQuery{
				ID:      "cb-1",
				From:    TelegramUser{ID: 777, Username: "admin"},
				Message: &TelegramMessage{MessageID: 1001, Chat: TelegramChat{ID: 999001}},
				Data:    cbData,
			},
		})
		if err := tg.HandleWebhookUpdate(ctx, cbBytes, "wh-secret", handler); err != nil {
			t.Fatalf("处理回调 %s 失败: %v", cbData, err)
		}
	}
	mu.Lock()
	if answerCalls != 2 || editCalls != 2 {
		t.Fatalf("期望 answerCalls=2 editCalls=2，实际 answer=%d edit=%d", answerCalls, editCalls)
	}
	if txt, _ := lastEditBody["text"].(string); !strings.Contains(txt, "求片已批准") {
		t.Fatalf("原地 Edit 未更新卡片正文: %+v", lastEditBody)
	}
	mu.Unlock()
}

type mockFlakyDriver struct {
	name     string
	sendFn   func(ctx context.Context, msg domain.NotificationMessage) (string, error)
	editFn   func(ctx context.Context, msg domain.NotificationMessage) error
	attempts int32
}

func (m *mockFlakyDriver) Name() string { return m.name }
func (m *mockFlakyDriver) Send(ctx context.Context, msg domain.NotificationMessage) (string, error) {
	atomic.AddInt32(&m.attempts, 1)
	return m.sendFn(ctx, msg)
}
func (m *mockFlakyDriver) Edit(ctx context.Context, msg domain.NotificationMessage) error {
	if m.editFn != nil {
		return m.editFn(ctx, msg)
	}
	return nil
}

func TestDispatcherRetryPolicyAndGracefulDrain(t *testing.T) {
	ctx := context.Background()

	// 1. 4xx（非 429）严禁重试
	d4xx := &mockFlakyDriver{
		name: "drv400",
		sendFn: func(_ context.Context, _ domain.NotificationMessage) (string, error) {
			return "", &HTTPStatusError{Channel: "drv400", StatusCode: 400, Body: "bad request"}
		},
	}
	// 2. 429 尊重 Retry-After 并在重试后成功
	d429 := &mockFlakyDriver{
		name: "drv429",
		sendFn: func(_ context.Context, _ domain.NotificationMessage) (string, error) {
			if atomic.LoadInt32(&d4xx.attempts) >= 0 { // 仅消除闭包警告
			}
			return "", nil
		},
	}
	var calls429 int32
	d429.sendFn = func(_ context.Context, _ domain.NotificationMessage) (string, error) {
		if atomic.AddInt32(&calls429, 1) == 1 {
			return "", &HTTPStatusError{Channel: "drv429", StatusCode: 429, RetryAfter: 30 * time.Millisecond}
		}
		return "ok-429", nil
	}

	// 3. 5xx 指数退避重试
	var calls500 int32
	d500 := &mockFlakyDriver{
		name: "drv500",
		sendFn: func(_ context.Context, _ domain.NotificationMessage) (string, error) {
			if atomic.AddInt32(&calls500, 1) < 3 {
				return "", &HTTPStatusError{Channel: "drv500", StatusCode: 503}
			}
			return "ok-500", nil
		},
	}

	disp := NewDispatcher(QueueOptions{
		Capacity:       DefaultQueueCapacity,
		MaxRetries:     3,
		BaseRetryDelay: 10 * time.Millisecond,
		MaxRetryDelay:  100 * time.Millisecond,
		DrainTimeout:   2 * time.Second,
	})
	disp.Register(d4xx)
	disp.Register(d429)
	disp.Register(d500)

	if _, err := disp.Send(ctx, domain.NotificationMessage{Channel: "drv400", Title: "t"}); err == nil {
		t.Fatalf("期望 400 返回错误")
	}
	if atomic.LoadInt32(&d4xx.attempts) != 1 {
		t.Fatalf("4xx 绝不能重试，实际尝试=%d", atomic.LoadInt32(&d4xx.attempts))
	}

	start := time.Now()
	id, err := disp.Send(ctx, domain.NotificationMessage{Channel: "drv429", Title: "t"})
	if err != nil || id != "ok-429" || time.Since(start) < 25*time.Millisecond {
		t.Fatalf("429 Retry-After 退避异常: id=%q elapsed=%v err=%v", id, time.Since(start), err)
	}

	if id, err := disp.Send(ctx, domain.NotificationMessage{Channel: "drv500", Title: "t"}); err != nil || id != "ok-500" || atomic.LoadInt32(&calls500) != 3 {
		t.Fatalf("5xx 退避重试失败: id=%q calls=%d err=%v", id, atomic.LoadInt32(&calls500), err)
	}

	// 4. 异步有界队列优雅排空测试（Close 等待所有已入队消息全部送达后退出）
	var drained int32
	dDrain := &mockFlakyDriver{
		name: "drain",
		sendFn: func(_ context.Context, _ domain.NotificationMessage) (string, error) {
			time.Sleep(5 * time.Millisecond)
			atomic.AddInt32(&drained, 1)
			return "ok", nil
		},
	}
	disp.Register(dDrain)
	disp.Start(ctx)
	for i := 0; i < 15; i++ {
		if err := disp.Enqueue(domain.NotificationMessage{Channel: "drain", Title: "batch"}); err != nil {
			t.Fatalf("Enqueue 失败: %v", err)
		}
	}
	if err := disp.Close(context.Background()); err != nil {
		t.Fatalf("优雅排空失败: %v", err)
	}
	if atomic.LoadInt32(&drained) != 15 {
		t.Fatalf("期望排空全部 15 条消息，实际送达=%d", atomic.LoadInt32(&drained))
	}
	if err := disp.Enqueue(domain.NotificationMessage{Channel: "drain", Title: "after-close"}); !errors.Is(err, ErrDispatcherClosed) {
		t.Fatalf("关闭后入队应返回 ErrDispatcherClosed，实际=%v", err)
	}
}

func TestWeComTokenRefreshAndCallbackCrypto(t *testing.T) {
	ctx := context.Background()
	var tokenFetches int32
	var sendCalls int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/cgi-bin/gettoken":
			n := atomic.AddInt32(&tokenFetches, 1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"errcode":      0,
				"access_token": "tok-" + string(rune('0'+n)),
				"expires_in":   7200,
			})
		case "/cgi-bin/message/send":
			c := atomic.AddInt32(&sendCalls, 1)
			// 首次返回 42001 模拟 token 失效，触发自动刷新重发
			if c == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 42001, "errmsg": "access_token expired"})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"errcode": 0, "errmsg": "ok", "msgid": "wx-msg-1"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	wc := NewWeComClient(WeComConfig{
		CorpID:     "ww1234567890",
		AppSecret:  "secret-key",
		AgentID:    1000002,
		ProxyURL:   srv.URL,
		HTTPClient: srv.Client(),
	})

	id, err := wc.Send(ctx, domain.NotificationMessage{Title: "入库通知", Text: "电影已就绪"})
	if err != nil || id != "wx-msg-1" {
		t.Fatalf("WeCom Send 失败: id=%q err=%v", id, err)
	}
	if atomic.LoadInt32(&tokenFetches) != 2 || atomic.LoadInt32(&sendCalls) != 2 {
		t.Fatalf("期望 42001 后触发 2 次 token 拉取和 2 次发送，实际 token=%d send=%d", tokenFetches, sendCalls)
	}

	// 验证企业微信回调加解密往返与签名验证
	aesKey := strings.Repeat("a", 43)
	cryptor, err := NewWeComCryptor("cb-token", aesKey, "ww1234567890")
	if err != nil {
		t.Fatalf("创建 WeComCryptor 失败: %v", err)
	}
	encXML, err := cryptor.EncryptMsg("<xml><Content>hello</Content></xml>", "1700000000", "nonce123")
	if err != nil {
		t.Fatalf("EncryptMsg 失败: %v", err)
	}
	// 提取 Encrypt 与 MsgSignature 验证 DecryptMsg
	var parsed struct {
		Encrypt      string `xml:"Encrypt"`
		MsgSignature string `xml:"MsgSignature"`
	}
	if err := xmlUnmarshalSimple(encXML, &parsed.Encrypt, &parsed.MsgSignature); err != nil {
		t.Fatalf("提取密文 XML 失败: %v", err)
	}
	plain, err := cryptor.DecryptMsg(parsed.MsgSignature, "1700000000", "nonce123", []byte(encXML))
	if err != nil || string(plain) != "<xml><Content>hello</Content></xml>" {
		t.Fatalf("DecryptMsg 往返失败: plain=%q err=%v", string(plain), err)
	}
	if _, err := cryptor.DecryptMsg("wrong-sig", "1700000000", "nonce123", []byte(encXML)); err == nil {
		t.Fatalf("错误签名应校验失败")
	}
}

func xmlUnmarshalSimple(raw string, encryptOut, sigOut *string) error {
	extract := func(tag string) string {
		sTag := "<" + tag + "><![CDATA["
		eTag := "]]></" + tag + ">"
		i := strings.Index(raw, sTag)
		j := strings.Index(raw, eTag)
		if i < 0 || j <= i {
			return ""
		}
		return raw[i+len(sTag) : j]
	}
	*encryptOut = extract("Encrypt")
	*sigOut = extract("MsgSignature")
	if *encryptOut == "" || *sigOut == "" {
		return errors.New("missing cdata fields")
	}
	return nil
}

func TestAppPushSSRFValidationAndAdapters(t *testing.T) {
	ctx := context.Background()

	// 1. SSRF 严防拦截：回环、内网 IP、云元数据、非 http 协议、内嵌凭据全部拒绝
	badURLs := []string{
		"http://127.0.0.1:8080/hook",
		"http://localhost/hook",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/internal",
		"http://192.168.1.10/api",
		"http://[::1]/hook",
		"file:///etc/passwd",
		"https://user:pass@api.day.app/push",
	}
	for _, u := range badURLs {
		if err := ValidateExternalURL(ctx, u, false); !errors.Is(err, ErrSSRFBlocked) {
			t.Fatalf("期望拦截 SSRF URL %q，实际 err=%v", u, err)
		}
	}

	// 2. 适配 Bark / Webhook / Gotify / PushPlus（测试显式允许 loopback httptest）
	var gotGotifyHeader string
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		if h := r.Header.Get("X-Gotify-Key"); h != "" {
			gotGotifyHeader = h
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 42, "code": 200})
	}))
	defer srv.Close()

	gotify := NewAppPushClient(AppPushConfig{
		Provider:            AppPushProviderGotify,
		ServerURL:           srv.URL,
		TokenOrKey:          "gotify-app-key",
		AllowPrivateNetwork: true,
		HTTPClient:          srv.Client(),
	})
	if id, err := gotify.Send(ctx, domain.NotificationMessage{Title: "Gotify", Text: "Hello"}); err != nil || id != "42" || gotGotifyHeader != "gotify-app-key" || gotPath != "/message" {
		t.Fatalf("Gotify 发送异常: id=%q header=%q path=%q err=%v", id, gotGotifyHeader, gotPath, err)
	}

	bark := NewAppPushClient(AppPushConfig{
		Provider:            AppPushProviderBark,
		ServerURL:           srv.URL,
		TokenOrKey:          "bark-key",
		AllowPrivateNetwork: true,
		HTTPClient:          srv.Client(),
	})
	if _, err := bark.Send(ctx, domain.NotificationMessage{Title: "Bark", Text: "Msg"}); err != nil || gotPath != "/push" {
		t.Fatalf("Bark 发送异常: path=%q err=%v", gotPath, err)
	}
}

func TestTemplateSandboxSecurityAndPreview(t *testing.T) {
	sb := NewTemplateSandbox()

	// 1. 正常内置模板渲染与预览（RichHTML 无 blockquote 且使用无衬线标题）
	title, body, err := sb.RenderBuiltin("transfer_complete", DefaultPreviewSampleVars())
	if err != nil {
		t.Fatalf("RenderBuiltin 失败: %v", err)
	}
	if !strings.Contains(title, "葬送的芙莉莲") || !strings.Contains(body, "评分：9.5") {
		t.Fatalf("内置模板渲染内容异常: title=%q body=%q", title, body)
	}
	prev, err := sb.Preview("{{ title }} 已入库", "评分：{{ vote_average }}\n简介：{{ overview }}", nil)
	if err != nil {
		t.Fatalf("Preview 失败: %v", err)
	}
	if strings.Contains(strings.ToLower(prev.RichHTML), "blockquote") {
		t.Fatalf("预览 RichHTML 严禁包含 blockquote: %s", prev.RichHTML)
	}

	// 2. 安全沙箱拦截：禁止 include / extends / ssi 任意文件读取
	for _, attack := range []string{
		`{% include "/etc/passwd" %}`,
		`{% extends "/etc/passwd" %}`,
		`{% ssi "/etc/passwd" %}`,
		`{% macro boom() %}x{% endmacro %}`,
	} {
		if _, err := sb.Render(attack, nil); err == nil {
			t.Fatalf("沙箱未能拦截危险模板标签: %s", attack)
		}
	}

	// 3. 安全沙箱方法逃逸拦截：注入带危险方法的函数/对象会被净化剔除
	called := false
	vars := map[string]any{
		"title": "安全测试",
		"exec": func() string {
			called = true
			return "PWNED"
		},
	}
	rendered, err := sb.Render("{{ title }}|{{ exec() }}", vars)
	if err == nil && (called || strings.Contains(rendered, "PWNED")) {
		t.Fatalf("沙箱未能阻止函数/方法逃逸调用: called=%v rendered=%q", called, rendered)
	}
}
