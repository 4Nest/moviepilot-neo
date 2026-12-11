package mediaproxy

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"
)

// NeoSigPayload 是植入 PlaybackInfo DirectStreamUrl 的无状态直通令牌载荷。
// 后续 GET/HEAD /Videos/{id}/stream 验签即可直接拿取 pick_code 与精确 file_size，0 次回查 Emby API。
type NeoSigPayload struct {
	ItemID           string `json:"i,omitempty"`
	MediaSourceID    string `json:"m"`
	StorageSlug      string `json:"s"`
	PickCode         string `json:"p,omitempty"`
	ShareCode        string `json:"sc,omitempty"`
	ShareReceiveCode string `json:"rc,omitempty"`
	RemoteFileID     string `json:"f,omitempty"`
	CloudPath        string `json:"cp,omitempty"`
	StrmPath         string `json:"sp,omitempty"`
	FileSize         int64  `json:"z,omitempty"`
	Container        string `json:"c,omitempty"`
	ExpiresAt        int64  `json:"e"`
}

// SignNeoSig 生成紧凑 URL 安全的 HMAC-SHA256 neo_sig 令牌（<base64url(json)>.<base64url(hmac[:16])>）。
func SignNeoSig(secret string, payload NeoSigPayload) (string, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	body := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(body))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16])
	return body + "." + sig, nil
}

// VerifyNeoSig 恒定时间验签并解码 neo_sig 载荷。
func VerifyNeoSig(secret, token string, now time.Time) (*NeoSigPayload, error) {
	dot := strings.IndexByte(token, '.')
	if dot <= 0 || dot >= len(token)-1 {
		return nil, ErrInvalidNeoSig
	}
	body := token[:dot]
	sigPart := token[dot+1:]

	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(body))
	expected := base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16])
	if !hmac.Equal([]byte(expected), []byte(sigPart)) {
		return nil, ErrInvalidNeoSig
	}

	raw, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil {
		return nil, ErrInvalidNeoSig
	}
	var p NeoSigPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, ErrInvalidNeoSig
	}
	if p.ExpiresAt > 0 && now.Unix() > p.ExpiresAt {
		return nil, ErrInvalidNeoSig
	}
	return &p, nil
}

// NormalizeMediaSourceID 兼容 Emby <=4.8 纯数字/哈希 ID 与 Emby >=4.9 `mediasource_` 前缀。
func NormalizeMediaSourceID(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(strings.ToLower(s), "mediasource_") {
		return s[len("mediasource_"):]
	}
	return s
}
