package notify

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

const (
	defaultWeComBaseURL    = "https://qyapi.weixin.qq.com"
	weComTextMaxBytes      = 2048
	weComTokenRefreshAhead = 120 * time.Second
)

// WeComConfig 配置企业微信应用消息客户端。
type WeComConfig struct {
	Name          string
	CorpID        string
	AppSecret     string
	AgentID       int
	ProxyURL      string
	DefaultToUser string
	MsgType       string // auto | text | news | markdown
	HTTPClient    *http.Client
}

// WeComClient 实现企业微信 access_token 缓存刷新与文本/图文/Markdown 消息发送。
type WeComClient struct {
	name          string
	corpID        string
	appSecret     string
	agentID       int
	baseURL       string
	defaultToUser string
	msgType       string
	client        *http.Client

	mu          sync.Mutex
	accessToken string
	expiresAt   time.Time
	nowFn       func() time.Time
}

var _ ChannelDriver = (*WeComClient)(nil)

// NewWeComClient 构造企业微信通知驱动。
func NewWeComClient(cfg WeComConfig) *WeComClient {
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	name := strings.TrimSpace(cfg.Name)
	if name == "" {
		name = "wechat"
	}
	toUser := strings.TrimSpace(cfg.DefaultToUser)
	if toUser == "" {
		toUser = "@all"
	}
	return &WeComClient{
		name:          name,
		corpID:        strings.TrimSpace(cfg.CorpID),
		appSecret:     strings.TrimSpace(cfg.AppSecret),
		agentID:       cfg.AgentID,
		baseURL:       strings.TrimRight(firstNonEmpty(cfg.ProxyURL, defaultWeComBaseURL), "/"),
		defaultToUser: toUser,
		msgType:       strings.ToLower(strings.TrimSpace(cfg.MsgType)),
		client:        hc,
		nowFn:         time.Now,
	}
}

func (w *WeComClient) Name() string { return w.name }

func (w *WeComClient) ensureAccessToken(ctx context.Context, forceRefresh bool) (string, error) {
	if w.corpID == "" || w.appSecret == "" {
		return "", errors.New("企业微信 CorpID 或 AppSecret 未配置")
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	if !forceRefresh && w.accessToken != "" && w.nowFn().Before(w.expiresAt) {
		return w.accessToken, nil
	}

	u, err := url.Parse(w.baseURL + "/cgi-bin/gettoken")
	if err != nil {
		return "", errors.New("企业微信接口地址无效")
	}
	q := u.Query()
	q.Set("corpid", w.corpID)
	q.Set("corpsecret", w.appSecret)
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", errors.New("企业微信构造 token 请求失败")
	}
	resp, err := w.client.Do(req)
	if err != nil {
		// 严禁暴露含 corpsecret 的 *url.Error
		return "", errors.New("企业微信获取 access_token 网络失败")
	}
	defer resp.Body.Close()

	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if rerr != nil {
		return "", errors.New("企业微信读取 token 响应失败")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", &HTTPStatusError{Channel: w.name, StatusCode: resp.StatusCode, Body: "gettoken failed"}
	}

	var parsed struct {
		ErrCode     int    `json:"errcode"`
		ErrMsg      string `json:"errmsg"`
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", errors.New("企业微信解析 token JSON 失败")
	}
	if parsed.ErrCode != 0 || strings.TrimSpace(parsed.AccessToken) == "" {
		return "", fmt.Errorf("企业微信获取 access_token 失败: errcode=%d %s", parsed.ErrCode, parsed.ErrMsg)
	}

	ttl := time.Duration(parsed.ExpiresIn) * time.Second
	if ttl > weComTokenRefreshAhead {
		ttl -= weComTokenRefreshAhead
	} else if ttl <= 0 {
		ttl = 30 * time.Minute
	}
	w.accessToken = strings.TrimSpace(parsed.AccessToken)
	w.expiresAt = w.nowFn().Add(ttl)
	return w.accessToken, nil
}

func (w *WeComClient) postMessage(ctx context.Context, payload map[string]any) (string, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", errors.New("企业微信消息序列化失败")
	}

	for attempt := 0; attempt < 2; attempt++ {
		tok, err := w.ensureAccessToken(ctx, attempt > 0)
		if err != nil {
			return "", err
		}
		endpoint := fmt.Sprintf("%s/cgi-bin/message/send?access_token=%s", w.baseURL, url.QueryEscape(tok))
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(encoded))
		if err != nil {
			return "", errors.New("企业微信构造发送请求失败")
		}
		req.Header.Set("Content-Type", "application/json")

		resp, err := w.client.Do(req)
		if err != nil {
			return "", errors.New("企业微信发送消息网络失败")
		}
		raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		_ = resp.Body.Close()
		if rerr != nil {
			return "", errors.New("企业微信读取发送响应失败")
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return "", &HTTPStatusError{
				Channel:    w.name,
				StatusCode: resp.StatusCode,
				RetryAfter: ParseRetryAfter(resp.Header.Get("Retry-After"), w.nowFn()),
			}
		}

		var res struct {
			ErrCode int    `json:"errcode"`
			ErrMsg  string `json:"errmsg"`
			MsgID   string `json:"msgid"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return "", errors.New("企业微信解析发送响应失败")
		}
		// 40014 (不合法 access_token) 或 42001 (access_token 过期) 自动刷新并重试一次
		if (res.ErrCode == 40014 || res.ErrCode == 42001) && attempt == 0 {
			continue
		}
		if res.ErrCode != 0 {
			return "", fmt.Errorf("企业微信发送失败: errcode=%d %s", res.ErrCode, res.ErrMsg)
		}
		return res.MsgID, nil
	}
	return "", errors.New("企业微信发送消息失败")
}

// Send 发送企业微信应用消息（自动路由文本/图文/Markdown，图文失败自动降级纯文本）。
func (w *WeComClient) Send(ctx context.Context, msg domain.NotificationMessage) (string, error) {
	if strings.TrimSpace(msg.Title) == "" && strings.TrimSpace(msg.Text) == "" {
		return "", errors.New("企业微信消息标题与正文不能同时为空")
	}
	toUser := firstNonEmpty(msg.UserID, w.defaultToUser)

	switch w.msgType {
	case "markdown":
		return w.SendMarkdown(ctx, msg.Title, msg.Text, toUser)
	case "text":
		return w.SendText(ctx, msg.Title, msg.Text, msg.Link, toUser)
	default:
		if strings.TrimSpace(msg.Image) != "" {
			id, err := w.SendNews(ctx, msg.Title, msg.Text, msg.Image, msg.Link, toUser)
			if err == nil {
				return id, nil
			}
			// 图文发送失败自动降级为纯文本
			return w.SendText(ctx, msg.Title, msg.Text, msg.Link, toUser)
		}
		return w.SendText(ctx, msg.Title, msg.Text, msg.Link, toUser)
	}
}

// Edit 企业微信应用消息不支持原地修改，返回明确错误。
func (w *WeComClient) Edit(_ context.Context, _ domain.NotificationMessage) error {
	return errors.New("企业微信应用消息不支持原地编辑")
}

// SendText 发送文本应用消息（自动按 2048 字节 UTF-8 字符边界安全分段）。
func (w *WeComClient) SendText(ctx context.Context, title, text, link, toUser string) (string, error) {
	content := strings.TrimSpace(title)
	if body := strings.TrimSpace(strings.ReplaceAll(text, "\n\n", "\n")); body != "" {
		if content != "" {
			content += "\n" + body
		} else {
			content = body
		}
	}
	if strings.TrimSpace(link) != "" {
		content += "\n点击查看：" + strings.TrimSpace(link)
	}
	chunks := splitUTF8ByBytes(content, weComTextMaxBytes)
	var lastID string
	for _, chunk := range chunks {
		id, err := w.postMessage(ctx, map[string]any{
			"touser":  firstNonEmpty(toUser, w.defaultToUser),
			"msgtype": "text",
			"agentid": w.agentID,
			"text":    map[string]string{"content": chunk},
			"safe":    0,
		})
		if err != nil {
			return "", err
		}
		if id != "" {
			lastID = id
		}
	}
	return lastID, nil
}

// SendNews 发送企业微信图文消息（news）。
func (w *WeComClient) SendNews(ctx context.Context, title, text, imageURL, link, toUser string) (string, error) {
	cleanTitle := strings.TrimSpace(title)
	if cleanTitle == "" {
		cleanTitle = "MoviePilot"
	}
	return w.postMessage(ctx, map[string]any{
		"touser":  firstNonEmpty(toUser, w.defaultToUser),
		"msgtype": "news",
		"agentid": w.agentID,
		"news": map[string]any{
			"articles": []map[string]string{
				{
					"title":       cleanTitle,
					"description": strings.TrimSpace(text),
					"picurl":      strings.TrimSpace(imageURL),
					"url":         strings.TrimSpace(link),
				},
			},
		},
	})
}

// SendMarkdown 发送企业微信 Markdown 消息。
func (w *WeComClient) SendMarkdown(ctx context.Context, title, text, toUser string) (string, error) {
	content := strings.TrimSpace(text)
	if strings.TrimSpace(title) != "" {
		if content != "" {
			content = "**" + strings.TrimSpace(title) + "**\n" + content
		} else {
			content = "**" + strings.TrimSpace(title) + "**"
		}
	}
	return w.postMessage(ctx, map[string]any{
		"touser":   firstNonEmpty(toUser, w.defaultToUser),
		"msgtype":  "markdown",
		"agentid":  w.agentID,
		"markdown": map[string]string{"content": content},
	})
}

func splitUTF8ByBytes(s string, maxBytes int) []string {
	if len(s) <= maxBytes {
		return []string{s}
	}
	var chunks []string
	var cur strings.Builder
	for _, line := range strings.Split(s, "\n") {
		lineBytes := line + "\n"
		if len(lineBytes) > maxBytes {
			if cur.Len() > 0 {
				chunks = append(chunks, strings.TrimSpace(cur.String()))
				cur.Reset()
			}
			rem := line
			for len(rem) > maxBytes {
				cut := maxBytes
				for cut > 0 && !utf8.RuneStart(rem[cut]) {
					cut--
				}
				if cut == 0 {
					_, cut = utf8.DecodeRuneInString(rem)
				}
				chunks = append(chunks, strings.TrimSpace(rem[:cut]))
				rem = rem[cut:]
			}
			if strings.TrimSpace(rem) != "" {
				cur.WriteString(rem)
				cur.WriteByte('\n')
			}
			continue
		}
		if cur.Len()+len(lineBytes) > maxBytes {
			chunks = append(chunks, strings.TrimSpace(cur.String()))
			cur.Reset()
		}
		cur.WriteString(lineBytes)
	}
	if cur.Len() > 0 {
		chunks = append(chunks, strings.TrimSpace(cur.String()))
	}
	return chunks
}

// WeComCryptor 实现企业微信回调 URL 验签与 AES-256-CBC (PKCS#7 block=32) 消息加解密。
type WeComCryptor struct {
	token     string
	receiveID string
	aesKey    []byte
}

// NewWeComCryptor 根据回调 Token、43 位 EncodingAESKey 与 CorpID/ReceiveID 构造加解密器。
func NewWeComCryptor(token, encodingAESKey, receiveID string) (*WeComCryptor, error) {
	cleanKey := strings.TrimSpace(encodingAESKey)
	if len(cleanKey) != 43 {
		return nil, errors.New("EncodingAESKey 长度必须为 43 字符")
	}
	rawKey, err := base64.StdEncoding.DecodeString(cleanKey + "=")
	if err != nil || len(rawKey) != 32 {
		return nil, errors.New("EncodingAESKey 解码后必须为 32 字节")
	}
	return &WeComCryptor{
		token:     strings.TrimSpace(token),
		receiveID: strings.TrimSpace(receiveID),
		aesKey:    rawKey,
	}, nil
}

// ComputeSignature 计算企业微信 SHA-1 安全签名。
func (c *WeComCryptor) ComputeSignature(timestamp, nonce, encrypted string) string {
	parts := []string{c.token, timestamp, nonce, encrypted}
	sort.Strings(parts)
	sum := sha1.Sum([]byte(strings.Join(parts, "")))
	return hex.EncodeToString(sum[:])
}

func (c *WeComCryptor) verifySignature(expected, timestamp, nonce, encrypted string) bool {
	computed := c.ComputeSignature(timestamp, nonce, encrypted)
	return subtle.ConstantTimeCompare([]byte(computed), []byte(strings.ToLower(strings.TrimSpace(expected)))) == 1
}

// VerifyURL 校验企业微信回调 URL 签名并解密 echostr。
func (c *WeComCryptor) VerifyURL(msgSignature, timestamp, nonce, echoStr string) (string, error) {
	if !c.verifySignature(msgSignature, timestamp, nonce, echoStr) {
		return "", errors.New("企业微信回调签名校验失败")
	}
	plain, err := c.decryptBase64(echoStr)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

type weComEncryptedXML struct {
	XMLName xml.Name `xml:"xml"`
	Encrypt string   `xml:"Encrypt"`
}

// DecryptMsg 校验 POST XML 回调签名并解密出明文 XML。
func (c *WeComCryptor) DecryptMsg(msgSignature, timestamp, nonce string, postXML []byte) ([]byte, error) {
	var parsed weComEncryptedXML
	if err := xml.Unmarshal(postXML, &parsed); err != nil || strings.TrimSpace(parsed.Encrypt) == "" {
		return nil, errors.New("解析企业微信加密 XML 失败")
	}
	if !c.verifySignature(msgSignature, timestamp, nonce, parsed.Encrypt) {
		return nil, errors.New("企业微信消息签名校验失败")
	}
	return c.decryptBase64(parsed.Encrypt)
}

// EncryptMsg 将回复明文 XML 加密并打包为带签名的企业微信回复 XML。
func (c *WeComCryptor) EncryptMsg(replyXML string, timestamp, nonce string) (string, error) {
	if strings.TrimSpace(timestamp) == "" {
		timestamp = strconv.FormatInt(time.Now().Unix(), 10)
	}
	encB64, err := c.encryptToBase64([]byte(replyXML))
	if err != nil {
		return "", err
	}
	sig := c.ComputeSignature(timestamp, nonce, encB64)
	return fmt.Sprintf("<xml>\n<Encrypt><![CDATA[%s]]></Encrypt>\n<MsgSignature><![CDATA[%s]]></MsgSignature>\n<TimeStamp>%s</TimeStamp>\n<Nonce><![CDATA[%s]]></Nonce>\n</xml>",
		encB64, sig, timestamp, nonce), nil
}

func (c *WeComCryptor) encryptToBase64(plain []byte) (string, error) {
	randomPrefix := make([]byte, 16)
	if _, err := io.ReadFull(rand.Reader, randomPrefix); err != nil {
		return "", err
	}
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(plain)))

	raw := make([]byte, 0, 16+4+len(plain)+len(c.receiveID)+32)
	raw = append(raw, randomPrefix...)
	raw = append(raw, lenBuf[:]...)
	raw = append(raw, plain...)
	raw = append(raw, []byte(c.receiveID)...)
	raw = pkcs7Pad(raw, 32)

	block, err := aes.NewCipher(c.aesKey)
	if err != nil {
		return "", err
	}
	cipherBytes := make([]byte, len(raw))
	mode := cipher.NewCBCEncrypter(block, c.aesKey[:16])
	mode.CryptBlocks(cipherBytes, raw)
	return base64.StdEncoding.EncodeToString(cipherBytes), nil
}

func (c *WeComCryptor) decryptBase64(cipherB64 string) ([]byte, error) {
	cipherBytes, err := base64.StdEncoding.DecodeString(strings.TrimSpace(cipherB64))
	if err != nil {
		return nil, errors.New("Base64 解码密文失败")
	}
	if len(cipherBytes) == 0 || len(cipherBytes)%aes.BlockSize != 0 {
		return nil, errors.New("密文长度不是 AES 块大小的整数倍")
	}
	block, err := aes.NewCipher(c.aesKey)
	if err != nil {
		return nil, err
	}
	plain := make([]byte, len(cipherBytes))
	mode := cipher.NewCBCDecrypter(block, c.aesKey[:16])
	mode.CryptBlocks(plain, cipherBytes)

	unpadded, err := pkcs7Unpad(plain, 32)
	if err != nil {
		return nil, err
	}
	if len(unpadded) < 20 {
		return nil, errors.New("企业微信解密载荷过短")
	}
	msgLen := int(binary.BigEndian.Uint32(unpadded[16:20]))
	if msgLen < 0 || 20+msgLen > len(unpadded) {
		return nil, errors.New("企业微信解密消息长度越界")
	}
	msg := append([]byte(nil), unpadded[20:20+msgLen]...)
	gotReceiveID := string(unpadded[20+msgLen:])
	if c.receiveID != "" && gotReceiveID != c.receiveID {
		return nil, errors.New("企业微信 CorpID/ReceiveID 校验不匹配")
	}
	return msg, nil
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	pad := blockSize - (len(data) % blockSize)
	if pad == 0 {
		pad = blockSize
	}
	return append(data, bytes.Repeat([]byte{byte(pad)}, pad)...)
}

func pkcs7Unpad(data []byte, blockSize int) ([]byte, error) {
	if len(data) == 0 {
		return nil, errors.New("PKCS7 数据为空")
	}
	pad := int(data[len(data)-1])
	if pad < 1 || pad > blockSize || pad > len(data) {
		return nil, errors.New("非法 PKCS7 填充")
	}
	for i := len(data) - pad; i < len(data); i++ {
		if int(data[i]) != pad {
			return nil, errors.New("PKCS7 填充字节不一致")
		}
	}
	return data[:len(data)-pad], nil
}
