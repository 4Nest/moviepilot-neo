package notify

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

const (
	defaultTelegramAPIBase = "https://api.telegram.org"
	defaultRichCooldown    = 10 * time.Minute
	coverFetchTimeout      = 8 * time.Second
	coverMaxBytes          = 10 << 20 // 10MB 封面拉取上限
)

// TelegramConfig 配置 Telegram Bot 发送端与双向交互客户端。
type TelegramConfig struct {
	Name               string
	BotToken           string
	DefaultChatID      string
	APIBaseURL         string
	WebhookSecret      string
	RichMessageEnabled bool
	RichCooldown       time.Duration
	PollTimeoutSec     int
	HTTPClient         *http.Client
	Logger             *slog.Logger
}

// IngestLink 表示从用户 Telegram 消息中自动识别出的磁力 / ed2k / 115 分享链接。
type IngestLink struct {
	Kind        string `json:"kind"` // magnet | ed2k | share115
	RawURL      string `json:"raw_url"`
	ShareCode   string `json:"share_code,omitempty"`
	ReceiveCode string `json:"receive_code,omitempty"` // 115 访问码
}

// IngestEvent 表示用户发送可入库链接时触发的回调事件。
type IngestEvent struct {
	ChatID    string       `json:"chat_id"`
	UserID    string       `json:"user_id"`
	Username  string       `json:"username,omitempty"`
	MessageID string       `json:"message_id"`
	Text      string       `json:"text"`
	Links     []IngestLink `json:"links"`
}

// DeleteConfirmEvent 表示删片二次确认 inline callback 事件。
type DeleteConfirmEvent struct {
	ChatID    string `json:"chat_id"`
	UserID    string `json:"user_id"`
	Username  string `json:"username,omitempty"`
	MessageID string `json:"message_id"`
	ItemID    string `json:"item_id"`
	Confirmed bool   `json:"confirmed"` // true=确认删除, false=取消删除
}

// RequestApprovalEvent 表示求片审批 inline callback 事件。
type RequestApprovalEvent struct {
	ChatID    string `json:"chat_id"`
	UserID    string `json:"user_id"`
	Username  string `json:"username,omitempty"`
	MessageID string `json:"message_id"`
	RequestID string `json:"request_id"`
	Approved  bool   `json:"approved"` // true=批准, false=拒绝
}

// CallbackResponse 定义业务回调处理后返回给 Telegram 引擎的原地卡片更新指令。
type CallbackResponse struct {
	ToastText    string
	ShowAlert    bool
	UpdateCard   bool
	UpdatedTitle string
	UpdatedText  string
	Buttons      [][]domain.ActionButton
}

// TelegramInteractionHandler 定义 Telegram 双向交互事件回调集合。
type TelegramInteractionHandler struct {
	OnIngestLink      func(ctx context.Context, ev IngestEvent) error
	OnDeleteConfirm   func(ctx context.Context, ev DeleteConfirmEvent) (*CallbackResponse, error)
	OnRequestApproval func(ctx context.Context, ev RequestApprovalEvent) (*CallbackResponse, error)
	OnTextMessage     func(ctx context.Context, msg *TelegramMessage) error
	OnCallback        func(ctx context.Context, cb *TelegramCallbackQuery) (*CallbackResponse, error)
}

// TelegramUpdate 对应 Telegram Bot API Update JSON 结构。
type TelegramUpdate struct {
	UpdateID      int64                  `json:"update_id"`
	Message       *TelegramMessage       `json:"message,omitempty"`
	CallbackQuery *TelegramCallbackQuery `json:"callback_query,omitempty"`
}

// TelegramUser 对应 Telegram User 结构。
type TelegramUser struct {
	ID        int64  `json:"id"`
	Username  string `json:"username,omitempty"`
	FirstName string `json:"first_name,omitempty"`
}

// TelegramChat 对应 Telegram Chat 结构。
type TelegramChat struct {
	ID   int64  `json:"id"`
	Type string `json:"type,omitempty"`
}

// TelegramMessage 对应 Telegram Message 结构。
type TelegramMessage struct {
	MessageID int64         `json:"message_id"`
	From      *TelegramUser `json:"from,omitempty"`
	Chat      TelegramChat  `json:"chat"`
	Text      string        `json:"text,omitempty"`
	Caption   string        `json:"caption,omitempty"`
}

// TelegramCallbackQuery 对应 Telegram Inline Button CallbackQuery 结构。
type TelegramCallbackQuery struct {
	ID      string           `json:"id"`
	From    TelegramUser     `json:"from"`
	Message *TelegramMessage `json:"message,omitempty"`
	Data    string           `json:"data,omitempty"`
}

var (
	reMagnetLink   = regexp.MustCompile(`(?i)magnet:\?xt=urn:(?:btih|btmh):[^\s<>"']+`)
	reED2KLink     = regexp.MustCompile(`(?i)ed2k://\|file\|[^\s<>"']+`)
	reShare115Link = regexp.MustCompile(`(?i)https?://(?:[a-z0-9-]+\.)?(?:115\.com|115cdn\.com|anxia\.com)/s/([a-z0-9]+)(?:\?[^\s<>"']*)?`)
	reReceiveCode  = regexp.MustCompile(`(?i)(?:访问码|提取码|密码)\s*[:：=]?\s*([a-z0-9]{4})\b`)
)

// ExtractIngestLinks 从文本中提取全部磁力、ed2k 与 115（115.com / 115cdn.com / anxia.com）分享链接。
func ExtractIngestLinks(text string) []IngestLink {
	if strings.TrimSpace(text) == "" {
		return nil
	}
	seen := make(map[string]struct{})
	var out []IngestLink

	addUnique := func(link IngestLink) {
		key := link.Kind + "|" + strings.ToLower(link.RawURL)
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		out = append(out, link)
	}

	for _, m := range reMagnetLink.FindAllString(text, -1) {
		addUnique(IngestLink{Kind: "magnet", RawURL: strings.TrimRight(m, ".,;)")})
	}
	for _, m := range reED2KLink.FindAllString(text, -1) {
		addUnique(IngestLink{Kind: "ed2k", RawURL: strings.TrimRight(m, ".,;)")})
	}

	globalPwd := ""
	if pm := reReceiveCode.FindStringSubmatch(text); len(pm) >= 2 {
		globalPwd = pm[1]
	}
	matches := reShare115Link.FindAllStringSubmatchIndex(text, -1)
	for i, loc := range matches {
		raw := strings.TrimRight(text[loc[0]:loc[1]], ".,;)")
		shareCode := text[loc[2]:loc[3]]
		pwd := ""
		if u, err := url.Parse(raw); err == nil {
			pwd = strings.TrimSpace(u.Query().Get("password"))
			if pwd == "" {
				pwd = strings.TrimSpace(u.Query().Get("receive_code"))
			}
		}
		if pwd == "" {
			// 优先从本条链接尾部至下一条 115 链接或换行之间的邻近窗口提取访问码，避免多链接串码
			endIdx := len(text)
			if i+1 < len(matches) && matches[i+1][0] < endIdx {
				endIdx = matches[i+1][0]
			}
			tail := text[loc[1]:endIdx]
			if nl := strings.IndexByte(tail, '\n'); nl >= 0 {
				tail = tail[:nl]
			}
			if pm := reReceiveCode.FindStringSubmatch(tail); len(pm) >= 2 {
				pwd = pm[1]
			} else if len(matches) == 1 {
				pwd = globalPwd
			}
		}
		addUnique(IngestLink{
			Kind:        "share115",
			RawURL:      raw,
			ShareCode:   shareCode,
			ReceiveCode: pwd,
		})
	}
	return out
}

// BuildDeleteConfirmButtons 生成删片二次确认标准 inline 按钮行。
func BuildDeleteConfirmButtons(itemID string) [][]domain.ActionButton {
	return [][]domain.ActionButton{
		{
			{Text: "✅ 确认删除", CallbackData: "del:confirm:" + strings.TrimSpace(itemID)},
			{Text: "❌ 取消", CallbackData: "del:cancel:" + strings.TrimSpace(itemID)},
		},
	}
}

// BuildRequestApprovalButtons 生成求片审批标准 inline 按钮行。
func BuildRequestApprovalButtons(requestID string) [][]domain.ActionButton {
	return [][]domain.ActionButton{
		{
			{Text: "✅ 同意求片", CallbackData: "req:approve:" + strings.TrimSpace(requestID)},
			{Text: "🚫 拒绝", CallbackData: "req:reject:" + strings.TrimSpace(requestID)},
		},
	}
}

// TelegramClient 实现 Telegram Rich Message 发送、旧网关 404/501 熔断降级、原地编辑与双向交互。
type TelegramClient struct {
	name          string
	botToken      string
	defaultChatID string
	apiBaseURL    string
	webhookSecret string
	richEnabled   bool
	richCooldown  time.Duration
	pollTimeout   int
	client        *http.Client
	logger        *slog.Logger

	mu                sync.RWMutex
	richDisabledUntil time.Time
	nowFn             func() time.Time
}

// 编译期断言 TelegramClient 同时实现 ChannelDriver 与 domain.NotificationSender。
var (
	_ ChannelDriver             = (*TelegramClient)(nil)
	_ domain.NotificationSender = (*TelegramClient)(nil)
)

// NewTelegramClient 构造 Telegram 客户端。
func NewTelegramClient(cfg TelegramConfig) *TelegramClient {
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 25 * time.Second}
	}
	name := strings.TrimSpace(cfg.Name)
	if name == "" {
		name = "telegram"
	}
	cooldown := cfg.RichCooldown
	if cooldown <= 0 {
		cooldown = defaultRichCooldown
	}
	pollSec := cfg.PollTimeoutSec
	if pollSec <= 0 {
		pollSec = 25
	}
	return &TelegramClient{
		name:          name,
		botToken:      strings.TrimSpace(cfg.BotToken),
		defaultChatID: strings.TrimSpace(cfg.DefaultChatID),
		apiBaseURL:    strings.TrimRight(firstNonEmpty(cfg.APIBaseURL, defaultTelegramAPIBase), "/"),
		webhookSecret: strings.TrimSpace(cfg.WebhookSecret),
		richEnabled:   cfg.RichMessageEnabled,
		richCooldown:  cooldown,
		pollTimeout:   pollSec,
		client:        hc,
		logger:        cfg.Logger,
		nowFn:         time.Now,
	}
}

func (t *TelegramClient) Name() string { return t.name }

// IsRichCircuitOpen 返回当前是否处于旧网关 404/501 熔断降级冷却期。
func (t *TelegramClient) IsRichCircuitOpen() bool {
	t.mu.RLock()
	until := t.richDisabledUntil
	t.mu.RUnlock()
	return t.nowFn().Before(until)
}

func (t *TelegramClient) tripRichCircuit() {
	t.mu.Lock()
	t.richDisabledUntil = t.nowFn().Add(t.richCooldown)
	t.mu.Unlock()
}

func (t *TelegramClient) resolveChatID(userID string) (string, error) {
	chatID := strings.TrimSpace(userID)
	if chatID == "" {
		chatID = t.defaultChatID
	}
	if chatID == "" {
		return "", errors.New("Telegram chat_id 未配置")
	}
	return chatID, nil
}

func (t *TelegramClient) callAPI(ctx context.Context, method string, payload map[string]any) (json.RawMessage, error) {
	if t.botToken == "" {
		return nil, errors.New("Telegram bot_token 未配置")
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return nil, errors.New("Telegram 请求序列化失败")
	}
	endpoint := fmt.Sprintf("%s/bot%s/%s", t.apiBaseURL, t.botToken, method)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(encoded))
	if err != nil {
		return nil, errors.New("Telegram 请求构造失败")
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := t.client.Do(req)
	if err != nil {
		// 严禁直接包装 *url.Error，避免泄露 /bot<token>/
		return nil, fmt.Errorf("Telegram %s 网络请求失败", method)
	}
	defer resp.Body.Close()

	return t.parseAPIResponse(method, resp)
}

func (t *TelegramClient) callAPIMultipart(
	ctx context.Context,
	method string,
	fields map[string]string,
	fileField, fileName, mimeType string,
	fileBytes []byte,
) (json.RawMessage, error) {
	if t.botToken == "" {
		return nil, errors.New("Telegram bot_token 未配置")
	}
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for k, v := range fields {
		if err := writer.WriteField(k, v); err != nil {
			return nil, errors.New("Telegram multipart 字段构造失败")
		}
	}
	if fileField != "" && len(fileBytes) > 0 {
		if fileName == "" {
			fileName = "cover.jpg"
		}
		if mimeType == "" {
			mimeType = "application/octet-stream"
		}
		h := make(textproto.MIMEHeader)
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, fileField, fileName))
		h.Set("Content-Type", mimeType)
		part, err := writer.CreatePart(h)
		if err != nil {
			return nil, errors.New("Telegram multipart 文件分片构造失败")
		}
		if _, err := part.Write(fileBytes); err != nil {
			return nil, errors.New("Telegram multipart 文件写入失败")
		}
	}
	if err := writer.Close(); err != nil {
		return nil, errors.New("Telegram multipart 封装失败")
	}

	endpoint := fmt.Sprintf("%s/bot%s/%s", t.apiBaseURL, t.botToken, method)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &body)
	if err != nil {
		return nil, errors.New("Telegram 请求构造失败")
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())

	resp, err := t.client.Do(req)
	if err != nil {
		// 严禁直接包装 *url.Error，避免泄露 /bot<token>/
		return nil, fmt.Errorf("Telegram %s 网络请求失败", method)
	}
	defer resp.Body.Close()

	return t.parseAPIResponse(method, resp)
}

func (t *TelegramClient) parseAPIResponse(method string, resp *http.Response) (json.RawMessage, error) {
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if rerr != nil {
		return nil, fmt.Errorf("Telegram %s 读取响应失败", method)
	}

	var envelope struct {
		OK          bool            `json:"ok"`
		Result      json.RawMessage `json:"result"`
		ErrorCode   int             `json:"error_code"`
		Description string          `json:"description"`
		Parameters  struct {
			RetryAfter int `json:"retry_after"`
		} `json:"parameters"`
	}
	_ = json.Unmarshal(raw, &envelope)

	if resp.StatusCode < 200 || resp.StatusCode >= 300 || !envelope.OK {
		code := resp.StatusCode
		if envelope.ErrorCode > 0 {
			code = envelope.ErrorCode
		}
		retryAfter := ParseRetryAfter(resp.Header.Get("Retry-After"), t.nowFn())
		if retryAfter == 0 && envelope.Parameters.RetryAfter > 0 {
			retryAfter = time.Duration(envelope.Parameters.RetryAfter) * time.Second
		}
		desc := strings.TrimSpace(envelope.Description)
		if desc == "" {
			desc = strings.TrimSpace(string(raw))
		}
		// 脱敏防止意外回显 token / chat_id
		if t.botToken != "" {
			desc = strings.ReplaceAll(desc, t.botToken, "***REDACTED***")
		}
		return nil, &HTTPStatusError{
			Channel:    t.name,
			StatusCode: code,
			Body:       desc,
			RetryAfter: retryAfter,
		}
	}
	return envelope.Result, nil
}

// fetchCoverImage 复用当前客户端代理/传输层，在 8s 超时与 10MB 上限内抓取合法图片字节；
// 失败或非图片时静默返回空字节，绝不阻塞消息发送。
func (t *TelegramClient) fetchCoverImage(ctx context.Context, imageURL string) ([]byte, string, string) {
	trimmed := strings.TrimSpace(imageURL)
	if !isSafeHTTPURL(trimmed) {
		return nil, "", ""
	}
	fetchCtx, cancel := context.WithTimeout(ctx, coverFetchTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, trimmed, nil)
	if err != nil {
		return nil, "", ""
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; MoviePilot-Neo-Go/1.0)")

	hc := &http.Client{
		Timeout:   coverFetchTimeout,
		Transport: t.client.Transport,
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, "", ""
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", ""
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, coverMaxBytes+1))
	if err != nil || len(data) == 0 || len(data) > coverMaxBytes {
		return nil, "", ""
	}
	fileName, mimeType, ok := DetectImageMeta(data)
	if !ok {
		return nil, "", ""
	}
	return data, fileName, mimeType
}

func isRateLimitErr(err error) bool {
	var se *HTTPStatusError
	if errors.As(err, &se) {
		if se.StatusCode == http.StatusTooManyRequests {
			return true
		}
		low := strings.ToLower(se.Body)
		if strings.Contains(low, "too many requests") || (strings.Contains(low, "429") && strings.Contains(low, "retry after")) {
			return true
		}
	}
	return false
}

func isRichUnsupportedErr(err error) bool {
	var se *HTTPStatusError
	if errors.As(err, &se) {
		if se.StatusCode == http.StatusNotFound || se.StatusCode == http.StatusNotImplemented {
			return true
		}
		low := strings.ToLower(se.Body)
		for _, tok := range []string{
			"method not found",
			"unknown method",
			"not implemented",
			"bot_rich_messages",
		} {
			if strings.Contains(low, tok) {
				return true
			}
		}
		if strings.Contains(low, "rich_message") || strings.Contains(low, "sendrichmessage") || strings.Contains(low, "rich message") {
			for _, reason := range []string{"not supported", "unsupported", "not allowed", "disabled", "premium"} {
				if strings.Contains(low, reason) {
					return true
				}
			}
		}
	}
	return false
}

func isLegacyHTMLRejectedErr(err error) bool {
	var se *HTTPStatusError
	if errors.As(err, &se) && se.StatusCode == http.StatusBadRequest {
		low := strings.ToLower(se.Body)
		return strings.Contains(low, "can't parse entities") || strings.Contains(low, "unsupported start tag") || strings.Contains(low, "parse")
	}
	return false
}

func isExtendedButtonRejectedErr(err error) bool {
	var se *HTTPStatusError
	if errors.As(err, &se) && se.StatusCode == http.StatusBadRequest {
		low := strings.ToLower(se.Body)
		return strings.Contains(low, "copy_text") ||
			strings.Contains(low, "button style") ||
			strings.Contains(low, "button_style") ||
			strings.Contains(low, `unknown field "style"`) ||
			strings.Contains(low, "style") && strings.Contains(low, "button") ||
			strings.Contains(low, "icon_custom_emoji_id") ||
			strings.Contains(low, "disabledbutton") ||
			strings.Contains(low, "disabled") && strings.Contains(low, "button") ||
			strings.Contains(low, "inline keyboard")
	}
	return false
}

func extractTelegramMessageID(result json.RawMessage) string {
	var msg struct {
		MessageID int64 `json:"message_id"`
	}
	if json.Unmarshal(result, &msg) == nil && msg.MessageID > 0 {
		return strconv.FormatInt(msg.MessageID, 10)
	}
	return ""
}

// Send 发送通知消息：
// - 支持自定义 RichHTML / RichMarkdown 优先路由与 ForcePlain 直走传统通道；
// - 支持 Bot API 10.1+ 封面图 multipart（tg://photo?id=cover + attach://cover）上传；
// - 三层无缝降级容错（扩展按钮剥离重试 -> 含图去图重试 -> 404/501/unsupported 10分钟熔断降级，非 429 兜底本条降级必达，429 绝不降级）；
// - 传统模式支持 sendPhoto 海报封面发送及超 1024 字符续段 sendMessage、sendPhoto 失败自动回退纯 sendMessage。
func (t *TelegramClient) Send(ctx context.Context, msg domain.NotificationMessage) (string, error) {
	chatID, err := t.resolveChatID(msg.UserID)
	if err != nil {
		return "", err
	}
	richButtons := ActionButtonsToRich(msg.Buttons)

	var (
		imgBytes []byte
		imgName  string
		imgMime  string
	)
	if isSafeHTTPURL(msg.Image) {
		imgBytes, imgName, imgMime = t.fetchCoverImage(ctx, msg.Image)
	}

	var fallbackRichHTML string

	// 1. 若未强制普通模式、已启用 Rich Message（或显式 ForceRich）且未触发旧网关熔断，优先尝试 sendRichMessage
	if !msg.ForcePlain && (t.richEnabled || msg.ForceRich) && !t.IsRichCircuitOpen() {
		prepared := BuildRichMessageContent(msg, len(imgBytes) > 0, richButtons, true)
		fallbackRichHTML = prepared.FallbackHTML

		id, sentCount, rerr := t.sendRichSegments(ctx, chatID, prepared, richButtons, imgBytes, imgName, imgMime)
		if rerr == nil {
			return id, nil
		}
		// 429 限流绝不降级，避免重复轰炸
		if isRateLimitErr(rerr) {
			return "", rerr
		}
		// 404/501/不支持 Rich -> 触发 10 分钟熔断冷却
		tripped := false
		if isRichUnsupportedErr(rerr) {
			t.tripRichCircuit()
			tripped = true
		}
		if t.logger != nil {
			t.logger.WarnContext(ctx, "Telegram Rich Message 发送失败，自动降级为传统 HTML 消息",
				"channel", t.name,
				"circuit_tripped", tripped,
				"sent_segments", sentCount,
				"reason", rerr.Error(),
			)
		}
		// 若首段已成功发出，不通过传统通道重发整条消息
		if sentCount > 0 {
			return id, nil
		}
		// 首段未发出：无论是熔断还是单条非 429 错误，一律无缝降级到传统模式确保推送必达
	}

	// 2. 传统发送模式（支持 sendPhoto 封面海报 + 续段 sendMessage + 自动纯文本终极兜底）
	var legacyHTML string
	if msg.ForcePlain {
		legacyHTML = BuildPlainLegacyHTML(msg)
	} else {
		if fallbackRichHTML == "" {
			if strings.TrimSpace(msg.RichHTML) != "" {
				fallbackRichHTML = msg.RichHTML
			} else if strings.TrimSpace(msg.RichMarkdown) != "" {
				fallbackRichHTML = RenderMarkdownToSafeRichHTML(msg.RichMarkdown)
			} else {
				fallbackRichHTML = BuildRichHTMLCard(msg.Title, msg.Text, RichRenderOptions{
					TorrentLink:   msg.Link,
					ExplicitHTML:  strings.EqualFold(strings.TrimSpace(msg.ParseMode), "html"),
					AllowExtended: false,
				})
			}
		}
		legacyHTML = DowngradeRichHTMLToLegacyHTML(fallbackRichHTML)
	}
	return t.sendLegacySegments(ctx, chatID, legacyHTML, richButtons, false, msg.Image, imgBytes, imgName, imgMime)
}

func (t *TelegramClient) sendRichSegments(
	ctx context.Context,
	chatID string,
	prepared RichPreparedContent,
	buttons [][]RichButton,
	coverBytes []byte,
	coverName, coverMime string,
) (string, int, error) {
	var segments []string
	if prepared.IsMarkdown {
		segments = SplitRichMarkdownBalanced(prepared.Content, TelegramRichSafeChars)
	} else {
		segments = SplitRichHTMLBalanced(prepared.Content, TelegramRichSafeChars)
	}
	if len(segments) == 0 {
		return "", 0, errors.New("Telegram Rich 消息正文为空")
	}

	allowExtended := true
	var (
		lastMsgID string
		sentCount int
	)

	for idx := 0; idx < len(segments); idx++ {
		segContent := segments[idx]
		strippedMedia := false

		for {
			richObj := map[string]any{}
			if prepared.IsMarkdown {
				richObj["markdown"] = segContent
			} else {
				richObj["html"] = segContent
			}

			useMultipart := false
			if !strippedMedia && len(coverBytes) > 0 && strings.Contains(segContent, "tg://photo?id=cover") {
				richObj["media"] = []map[string]any{
					{
						"id": "cover",
						"media": map[string]any{
							"type":  "photo",
							"media": "attach://cover",
						},
					},
				}
				useMultipart = true
			}

			var kb map[string]any
			if idx == len(segments)-1 && len(buttons) > 0 && (prepared.IsMarkdown || !strings.Contains(strings.ToLower(segContent), "<tg-button-row")) {
				kb = BuildInlineKeyboard(buttons, allowExtended)
			}

			var (
				res json.RawMessage
				err error
			)
			if useMultipart {
				rmJSON, merr := json.Marshal(richObj)
				if merr != nil {
					return lastMsgID, sentCount, errors.New("Telegram Rich 消息序列化失败")
				}
				fields := map[string]string{
					"chat_id":      chatID,
					"rich_message": string(rmJSON),
				}
				if kb != nil {
					if kbJSON, kerr := json.Marshal(kb); kerr == nil {
						fields["reply_markup"] = string(kbJSON)
					}
				}
				res, err = t.callAPIMultipart(ctx, "sendRichMessage", fields, "cover", coverName, coverMime, coverBytes)
			} else {
				payload := map[string]any{
					"chat_id":      chatID,
					"rich_message": richObj,
				}
				if kb != nil {
					payload["reply_markup"] = kb
				}
				res, err = t.callAPI(ctx, "sendRichMessage", payload)
			}

			if err == nil {
				if id := extractTelegramMessageID(res); id != "" {
					lastMsgID = id
				}
				sentCount++
				break
			}

			// 429 或明确不支持 sendRichMessage 直接上抛给调用方处理
			if isRateLimitErr(err) || isRichUnsupportedErr(err) {
				return lastMsgID, sentCount, err
			}

			// 降级层 (a)：扩展按钮字段被拒 -> 剥离扩展按钮属性并同步后续分段重试
			hasButtons := len(buttons) > 0 || (!prepared.IsMarkdown && strings.Contains(strings.ToLower(segContent), "<tg-button"))
			if allowExtended && hasButtons && isExtendedButtonRejectedErr(err) {
				allowExtended = false
				if !prepared.IsMarkdown {
					segContent = DowngradeRichButtonsInHTML(segContent, buttons)
					segments[idx] = segContent
					for rem := idx + 1; rem < len(segments); rem++ {
						segments[rem] = DowngradeRichButtonsInHTML(segments[rem], buttons)
					}
				}
				continue
			}

			// 降级层 (b)：含图片或 media 附件被拒 -> 剥离图片标签与 media 附件重试纯 Rich
			if !strippedMedia && (useMultipart || HasRichMediaContent(segContent, prepared.IsMarkdown)) {
				strippedMedia = true
				if prepared.IsMarkdown {
					segContent = StripRichMediaMarkdown(segContent)
				} else {
					segContent = StripRichMediaHTML(segContent)
				}
				if strings.TrimSpace(segContent) == "" {
					segContent = "<p>-</p>"
					if prepared.IsMarkdown {
						segContent = "-"
					}
				}
				segments[idx] = segContent
				continue
			}

			return lastMsgID, sentCount, err
		}
	}
	return lastMsgID, sentCount, nil
}

func (t *TelegramClient) sendLegacySegments(
	ctx context.Context,
	chatID, legacyHTML string,
	buttons [][]RichButton,
	allowExtended bool,
	imageURL string,
	imageBytes []byte,
	imageName, imageMime string,
) (string, error) {
	if strings.TrimSpace(legacyHTML) == "" {
		legacyHTML = "-"
	}

	hasImage := len(imageBytes) > 0 || isSafeHTTPURL(imageURL)
	if hasImage {
		photoSegs := SplitRichHTMLBalancedWithFirstLimit(legacyHTML, TelegramLegacyCaptionMaxChars, TelegramLegacyMaxChars)
		if len(photoSegs) > 0 && len([]rune(photoSegs[0])) <= 1024 {
			var kb map[string]any
			if len(photoSegs) == 1 && len(buttons) > 0 {
				kb = BuildInlineKeyboard(buttons, allowExtended)
			}
			photoID, photoErr := t.sendLegacyPhoto(ctx, chatID, photoSegs[0], kb, imageURL, imageBytes, imageName, imageMime)
			if photoErr == nil {
				lastMsgID := photoID
				if len(photoSegs) > 1 {
					tailID, tailErr := t.sendLegacyTextChunks(ctx, chatID, photoSegs[1:], buttons, allowExtended)
					if tailErr != nil {
						return lastMsgID, tailErr
					}
					if tailID != "" {
						lastMsgID = tailID
					}
				}
				return lastMsgID, nil
			}
			// 429 限流不回退，避免重复轰炸
			if isRateLimitErr(photoErr) {
				return "", photoErr
			}
			// sendPhoto 失败：自动回退纯 sendMessage 发送全部段落
		}
	}

	segments := SplitRichHTMLBalanced(legacyHTML, TelegramLegacyMaxChars)
	return t.sendLegacyTextChunks(ctx, chatID, segments, buttons, allowExtended)
}

func (t *TelegramClient) sendLegacyPhoto(
	ctx context.Context,
	chatID, caption string,
	kb map[string]any,
	imageURL string,
	imageBytes []byte,
	imageName, imageMime string,
) (string, error) {
	sendAttempt := func(capText, parseMode string) (json.RawMessage, error) {
		if len(imageBytes) > 0 {
			fields := map[string]string{
				"chat_id": chatID,
				"caption": capText,
			}
			if parseMode != "" {
				fields["parse_mode"] = parseMode
			}
			if kb != nil {
				if kbJSON, err := json.Marshal(kb); err == nil {
					fields["reply_markup"] = string(kbJSON)
				}
			}
			return t.callAPIMultipart(ctx, "sendPhoto", fields, "photo", imageName, imageMime, imageBytes)
		}
		payload := map[string]any{
			"chat_id": chatID,
			"photo":   strings.TrimSpace(imageURL),
			"caption": capText,
		}
		if parseMode != "" {
			payload["parse_mode"] = parseMode
		}
		if kb != nil {
			payload["reply_markup"] = kb
		}
		return t.callAPI(ctx, "sendPhoto", payload)
	}

	res, err := sendAttempt(caption, "HTML")
	if err != nil && isLegacyHTMLRejectedErr(err) {
		res, err = sendAttempt(StripHTMLToPlainText(caption), "")
	}
	if err != nil {
		return "", err
	}
	return extractTelegramMessageID(res), nil
}

func (t *TelegramClient) sendLegacyTextChunks(
	ctx context.Context,
	chatID string,
	segments []string,
	buttons [][]RichButton,
	allowExtended bool,
) (string, error) {
	var lastMsgID string
	for idx, seg := range segments {
		payload := map[string]any{
			"chat_id":                  chatID,
			"text":                     seg,
			"parse_mode":               "HTML",
			"disable_web_page_preview": true,
		}
		if idx == len(segments)-1 && len(buttons) > 0 {
			if kb := BuildInlineKeyboard(buttons, allowExtended); kb != nil {
				payload["reply_markup"] = kb
			}
		}
		res, err := t.callAPI(ctx, "sendMessage", payload)
		if err != nil && isLegacyHTMLRejectedErr(err) {
			// HTML 解析失败终极降级为纯文本
			plainPayload := map[string]any{
				"chat_id":                  chatID,
				"text":                     StripHTMLToPlainText(seg),
				"disable_web_page_preview": true,
			}
			if kb, ok := payload["reply_markup"]; ok {
				plainPayload["reply_markup"] = kb
			}
			res, err = t.callAPI(ctx, "sendMessage", plainPayload)
		}
		if err != nil {
			return "", err
		}
		if id := extractTelegramMessageID(res); id != "" {
			lastMsgID = id
		}
	}
	return lastMsgID, nil
}

// Edit 原地更新已有 Telegram 消息的正文卡片与 inline 按钮状态。
func (t *TelegramClient) Edit(ctx context.Context, msg domain.NotificationMessage) error {
	chatID, err := t.resolveChatID(msg.UserID)
	if err != nil {
		return err
	}
	msgID, err := strconv.ParseInt(strings.TrimSpace(msg.MessageID), 10, 64)
	if err != nil || msgID <= 0 {
		return errors.New("Edit 缺少有效的 message_id")
	}

	richButtons := ActionButtonsToRich(msg.Buttons)
	kb := BuildInlineKeyboard(richButtons, !t.IsRichCircuitOpen())

	// 若未提供正文与标题，仅原地更新按钮状态
	if strings.TrimSpace(msg.Title) == "" && strings.TrimSpace(msg.Text) == "" {
		payload := map[string]any{
			"chat_id":    chatID,
			"message_id": msgID,
		}
		if kb != nil {
			payload["reply_markup"] = kb
		} else {
			payload["reply_markup"] = map[string]any{"inline_keyboard": [][]any{}}
		}
		_, err := t.callAPI(ctx, "editMessageReplyMarkup", payload)
		return ignoreNotModifiedError(err)
	}

	richHTML := BuildRichHTMLCard(msg.Title, msg.Text, RichRenderOptions{
		TorrentLink:   msg.Link,
		AllowExtended: !t.IsRichCircuitOpen(),
	})
	legacyHTML := DowngradeRichHTMLToLegacyHTML(richHTML)
	if legacyHTML == "" {
		legacyHTML = "-"
	}
	payload := map[string]any{
		"chat_id":                  chatID,
		"message_id":               msgID,
		"text":                     legacyHTML,
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
	}
	if kb != nil {
		payload["reply_markup"] = kb
	} else {
		payload["reply_markup"] = map[string]any{"inline_keyboard": [][]any{}}
	}
	_, err = t.callAPI(ctx, "editMessageText", payload)
	if err != nil && isExtendedButtonRejectedErr(err) {
		if plainKB := BuildInlineKeyboard(richButtons, false); plainKB != nil {
			payload["reply_markup"] = plainKB
		} else {
			payload["reply_markup"] = map[string]any{"inline_keyboard": [][]any{}}
		}
		_, err = t.callAPI(ctx, "editMessageText", payload)
	}
	if err != nil && isLegacyHTMLRejectedErr(err) {
		delete(payload, "parse_mode")
		payload["text"] = StripHTMLToPlainText(legacyHTML)
		_, err = t.callAPI(ctx, "editMessageText", payload)
	}
	return ignoreNotModifiedError(err)
}

func ignoreNotModifiedError(err error) error {
	if err == nil {
		return nil
	}
	var se *HTTPStatusError
	if errors.As(err, &se) && strings.Contains(strings.ToLower(se.Body), "message is not modified") {
		return nil
	}
	return err
}

// AnswerCallbackQuery 回复 inline 按钮点击事件，立即消除 Telegram 客户端转圈状态。
func (t *TelegramClient) AnswerCallbackQuery(ctx context.Context, callbackQueryID, text string, showAlert bool) error {
	payload := map[string]any{
		"callback_query_id": callbackQueryID,
	}
	if strings.TrimSpace(text) != "" {
		payload["text"] = strings.TrimSpace(text)
	}
	if showAlert {
		payload["show_alert"] = true
	}
	_, err := t.callAPI(ctx, "answerCallbackQuery", payload)
	return err
}

// HasWebhookSecret 返回当前 Telegram 客户端是否已配置非空 Webhook Secret。
func (t *TelegramClient) HasWebhookSecret() bool {
	return t != nil && t.webhookSecret != ""
}

// VerifyWebhookSecret 使用常时间比较校验 Webhook 请求头 X-Telegram-Bot-Api-Secret-Token。
// 安全铁律：当 webhookSecret 未配置（为空）时一律返回 false，禁止无条件放行。
func (t *TelegramClient) VerifyWebhookSecret(gotSecret string) bool {
	if t == nil || t.webhookSecret == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(t.webhookSecret), []byte(strings.TrimSpace(gotSecret))) == 1
}

// HandleWebhookUpdate 校验 Secret 后解析并分发单条 Telegram Webhook Update JSON 载荷。
func (t *TelegramClient) HandleWebhookUpdate(ctx context.Context, rawBody []byte, secretHeader string, handler TelegramInteractionHandler) error {
	if !t.VerifyWebhookSecret(secretHeader) {
		return errors.New("Telegram Webhook Secret 校验失败")
	}
	return t.HandleVerifiedWebhookUpdate(ctx, rawBody, handler)
}

// HandleVerifiedWebhookUpdate 在调用方已完成外部鉴权（Webhook Secret 或 API_TOKEN）后，
// 解析并分发单条 Telegram Webhook Update JSON 载荷。
func (t *TelegramClient) HandleVerifiedWebhookUpdate(ctx context.Context, rawBody []byte, handler TelegramInteractionHandler) error {
	var upd TelegramUpdate
	if err := json.Unmarshal(rawBody, &upd); err != nil {
		return fmt.Errorf("解析 Telegram Update 失败: %w", err)
	}
	return t.DispatchUpdate(ctx, upd, handler)
}

// DispatchUpdate 分发单条 Update：自动识别磁力/ed2k/115 分享入库链接、删片确认与求片审批 inline 按钮回调并原地更新卡片。
func (t *TelegramClient) DispatchUpdate(ctx context.Context, upd TelegramUpdate, handler TelegramInteractionHandler) error {
	if upd.CallbackQuery != nil {
		return t.handleCallbackQuery(ctx, upd.CallbackQuery, handler)
	}
	if upd.Message != nil {
		return t.handleMessage(ctx, upd.Message, handler)
	}
	return nil
}

func (t *TelegramClient) handleMessage(ctx context.Context, msg *TelegramMessage, handler TelegramInteractionHandler) error {
	content := strings.TrimSpace(msg.Text)
	if content == "" {
		content = strings.TrimSpace(msg.Caption)
	}
	if links := ExtractIngestLinks(content); len(links) > 0 && handler.OnIngestLink != nil {
		ev := IngestEvent{
			ChatID:    strconv.FormatInt(msg.Chat.ID, 10),
			MessageID: strconv.FormatInt(msg.MessageID, 10),
			Text:      content,
			Links:     links,
		}
		if msg.From != nil {
			ev.UserID = strconv.FormatInt(msg.From.ID, 10)
			ev.Username = msg.From.Username
		}
		return handler.OnIngestLink(ctx, ev)
	}
	if handler.OnTextMessage != nil {
		return handler.OnTextMessage(ctx, msg)
	}
	return nil
}

func (t *TelegramClient) handleCallbackQuery(ctx context.Context, cb *TelegramCallbackQuery, handler TelegramInteractionHandler) error {
	chatID := ""
	msgID := ""
	if cb.Message != nil {
		chatID = strconv.FormatInt(cb.Message.Chat.ID, 10)
		msgID = strconv.FormatInt(cb.Message.MessageID, 10)
	}
	userID := strconv.FormatInt(cb.From.ID, 10)
	data := strings.TrimSpace(cb.Data)

	var (
		cbResp *CallbackResponse
		err    error
	)

	switch {
	case (strings.HasPrefix(data, "del:confirm:") || strings.HasPrefix(data, "del:cancel:")) && handler.OnDeleteConfirm != nil:
		confirmed := strings.HasPrefix(data, "del:confirm:")
		itemID := strings.TrimPrefix(strings.TrimPrefix(data, "del:confirm:"), "del:cancel:")
		cbResp, err = handler.OnDeleteConfirm(ctx, DeleteConfirmEvent{
			ChatID:    chatID,
			UserID:    userID,
			Username:  cb.From.Username,
			MessageID: msgID,
			ItemID:    itemID,
			Confirmed: confirmed,
		})
	case (strings.HasPrefix(data, "req:approve:") || strings.HasPrefix(data, "req:reject:")) && handler.OnRequestApproval != nil:
		approved := strings.HasPrefix(data, "req:approve:")
		reqID := strings.TrimPrefix(strings.TrimPrefix(data, "req:approve:"), "req:reject:")
		cbResp, err = handler.OnRequestApproval(ctx, RequestApprovalEvent{
			ChatID:    chatID,
			UserID:    userID,
			Username:  cb.From.Username,
			MessageID: msgID,
			RequestID: reqID,
			Approved:  approved,
		})
	default:
		if handler.OnCallback != nil {
			cbResp, err = handler.OnCallback(ctx, cb)
		}
	}

	toast := ""
	showAlert := false
	if cbResp != nil {
		toast = cbResp.ToastText
		showAlert = cbResp.ShowAlert
	}
	_ = t.AnswerCallbackQuery(ctx, cb.ID, toast, showAlert)
	if err != nil {
		return err
	}

	// 根据回调指令自动原地 Edit 更新卡片与按钮状态
	if cbResp != nil && cbResp.UpdateCard && chatID != "" && msgID != "" {
		return t.Edit(ctx, domain.NotificationMessage{
			Channel:   t.name,
			UserID:    chatID,
			MessageID: msgID,
			Title:     cbResp.UpdatedTitle,
			Text:      cbResp.UpdatedText,
			Buttons:   cbResp.Buttons,
		})
	}
	return nil
}

// PollOnce 拉取一批最新 Update（返回下一次应传入的 nextOffset）。
func (t *TelegramClient) PollOnce(ctx context.Context, offset int64, handler TelegramInteractionHandler) (int64, error) {
	payload := map[string]any{
		"offset":  offset,
		"timeout": t.pollTimeout,
	}
	raw, err := t.callAPI(ctx, "getUpdates", payload)
	if err != nil {
		return offset, err
	}
	var updates []TelegramUpdate
	if err := json.Unmarshal(raw, &updates); err != nil {
		return offset, fmt.Errorf("解析 getUpdates 列表失败: %w", err)
	}
	nextOffset := offset
	for _, upd := range updates {
		if upd.UpdateID >= nextOffset {
			nextOffset = upd.UpdateID + 1
		}
		_ = t.DispatchUpdate(ctx, upd, handler)
	}
	return nextOffset, nil
}

// StartPolling 启动长轮询循环，直至 ctx 被取消。
func (t *TelegramClient) StartPolling(ctx context.Context, handler TelegramInteractionHandler) error {
	var offset int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		next, err := t.PollOnce(ctx, offset, handler)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if serr := sleepWithContext(ctx, 2*time.Second); serr != nil {
				return serr
			}
			continue
		}
		offset = next
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
