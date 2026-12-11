package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	totpPeriodSec = 30
	totpDigits    = 6
)

var base32NoPad = base32.StdEncoding.WithPadding(base32.NoPadding)

// GenerateOTPSecret 生成 160-bit Base32 TOTP 密钥与兼容 Google Authenticator / 1Password 的 otpauth:// URI。
func GenerateOTPSecret(username, issuer string) (secret string, uri string, err error) {
	if issuer == "" {
		issuer = "MoviePilot"
	}
	buf := make([]byte, 20)
	if _, err := rand.Read(buf); err != nil {
		return "", "", err
	}
	secret = base32NoPad.EncodeToString(buf)
	label := url.PathEscape(issuer + ":" + username)
	uri = fmt.Sprintf("otpauth://totp/%s?secret=%s&issuer=%s", label, secret, url.QueryEscape(issuer))
	return secret, uri, nil
}

// ExtractSecretFromURI 从 otpauth://totp/... URI 提取 secret 参数。
func ExtractSecretFromURI(rawURI string) string {
	u, err := url.Parse(strings.TrimSpace(rawURI))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(u.Query().Get("secret"))
}

// ComputeTOTP 计算指定时刻的 6 位 RFC 6238 TOTP 动态口令。
func ComputeTOTP(secret string, at time.Time) (string, error) {
	norm := strings.ToUpper(strings.TrimSpace(secret))
	norm = strings.TrimRight(norm, "=")
	key, err := base32NoPad.DecodeString(norm)
	if err != nil {
		return "", err
	}
	counter := uint64(at.UTC().Unix() / totpPeriodSec)
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], counter)

	mac := hmac.New(sha1.New, key)
	_, _ = mac.Write(msg[:])
	sum := mac.Sum(nil)

	offset := sum[len(sum)-1] & 0x0f
	codeInt := (int(sum[offset]&0x7f) << 24) |
		(int(sum[offset+1]&0xff) << 16) |
		(int(sum[offset+2]&0xff) << 8) |
		int(sum[offset+3]&0xff)
	codeInt %= 1000000
	return fmt.Sprintf("%06d", codeInt), nil
}

// VerifyTOTP 验证 6 位 TOTP 动态口令（支持 ±1 个 30 秒时间片漂移容错，常时间比对）。
func VerifyTOTP(secret, code string, now time.Time) bool {
	code = strings.TrimSpace(code)
	if len(code) != totpDigits || strings.TrimSpace(secret) == "" {
		return false
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	for _, skew := range []time.Duration{-totpPeriodSec * time.Second, 0, totpPeriodSec * time.Second} {
		expected, err := ComputeTOTP(secret, now.Add(skew))
		if err != nil {
			return false
		}
		if subtle.ConstantTimeCompare([]byte(code), []byte(expected)) == 1 {
			return true
		}
	}
	return false
}

type otpChallenge struct {
	uri       string
	secret    string
	expiresAt time.Time
}

// OTPChallengeStore 管理服务端签发的短期（5 分钟）一次性 OTP 绑定挑战，防客户端自造 URI 覆盖。
type OTPChallengeStore struct {
	mu    sync.Mutex
	ttl   time.Duration
	items map[int64]otpChallenge
}

func NewOTPChallengeStore(ttl time.Duration) *OTPChallengeStore {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	return &OTPChallengeStore{
		ttl:   ttl,
		items: make(map[int64]otpChallenge),
	}
}

func (c *OTPChallengeStore) Issue(userID int64, uri, secret string) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	for uid, ch := range c.items {
		if !ch.expiresAt.After(now) {
			delete(c.items, uid)
		}
	}
	c.items[userID] = otpChallenge{
		uri:       uri,
		secret:    secret,
		expiresAt: now.Add(c.ttl),
	}
}

func (c *OTPChallengeStore) Get(userID int64) (uri, secret string, ok bool) {
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	ch, exists := c.items[userID]
	if !exists || !ch.expiresAt.After(now) {
		delete(c.items, userID)
		return "", "", false
	}
	return ch.uri, ch.secret, true
}

func (c *OTPChallengeStore) Consume(userID int64) {
	c.mu.Lock()
	delete(c.items, userID)
	c.mu.Unlock()
}
