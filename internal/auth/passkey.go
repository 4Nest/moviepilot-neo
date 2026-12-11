package auth

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"sync"
	"time"
)

// PasskeyChallenge 保存一次服务端签发的 WebAuthn 注册或认证挑战（5 分钟一次性消费）。
type PasskeyChallenge struct {
	Token     string
	Challenge string // Base64URL 无填充随机 32 字节
	UserID    int64
	Username  string
	Kind      string // register | authenticate
	RPID      string
	Origin    string
	ExpiresAt time.Time
}

// PasskeyChallengeStore 管理短期一次性 WebAuthn 挑战事务。
type PasskeyChallengeStore struct {
	mu    sync.Mutex
	ttl   time.Duration
	items map[string]PasskeyChallenge
}

func NewPasskeyChallengeStore(ttl time.Duration) *PasskeyChallengeStore {
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}
	return &PasskeyChallengeStore{
		ttl:   ttl,
		items: make(map[string]PasskeyChallenge),
	}
}

func randomB64URL(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return base64.RawURLEncoding.EncodeToString(buf)
}

// Issue 创建并返回新的 Passkey 挑战事务。
func (s *PasskeyChallengeStore) Issue(kind string, userID int64, username, rpID, origin string) PasskeyChallenge {
	now := time.Now()
	ch := PasskeyChallenge{
		Token:     randomB64URL(24),
		Challenge: randomB64URL(32),
		UserID:    userID,
		Username:  username,
		Kind:      kind,
		RPID:      rpID,
		Origin:    origin,
		ExpiresAt: now.Add(s.ttl),
	}
	s.mu.Lock()
	for tok, item := range s.items {
		if !item.ExpiresAt.After(now) {
			delete(s.items, tok)
		}
	}
	s.items[ch.Token] = ch
	s.mu.Unlock()
	return ch
}

// Consume 原子读取并销毁指定 transaction_token（一次性防重放）。
func (s *PasskeyChallengeStore) Consume(token, expectedKind string) (PasskeyChallenge, bool) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	ch, ok := s.items[token]
	if !ok {
		return PasskeyChallenge{}, false
	}
	delete(s.items, token)
	if !ch.ExpiresAt.After(now) || (expectedKind != "" && ch.Kind != expectedKind) {
		return PasskeyChallenge{}, false
	}
	return ch, true
}

// StandardizeCredentialID 将 Base64/Base64URL 形式的凭证 ID 统一规范为无填充 Base64URL。
func StandardizeCredentialID(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("无效的凭证")
	}
	decoded, err := decodeFlexibleBase64(s)
	if err != nil {
		return "", errors.New("无效的凭证编码")
	}
	return base64.RawURLEncoding.EncodeToString(decoded), nil
}

func decodeFlexibleBase64(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	if b, err := base64.RawURLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	if b, err := base64.URLEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(s); err == nil {
		return b, nil
	}
	return base64.StdEncoding.DecodeString(s)
}

type webAuthnClientData struct {
	Type      string `json:"type"`
	Challenge string `json:"challenge"`
	Origin    string `json:"origin"`
}

// VerifyClientDataJSON 校验 WebAuthn clientDataJSON 的 type、challenge 与 origin 一致性。
func VerifyClientDataJSON(clientDataB64, expectedType, expectedChallenge, expectedOrigin string) ([]byte, error) {
	raw, err := decodeFlexibleBase64(clientDataB64)
	if err != nil {
		return nil, errors.New("clientDataJSON 解码失败")
	}
	var cd webAuthnClientData
	if err := json.Unmarshal(raw, &cd); err != nil {
		return nil, errors.New("clientDataJSON 格式无效")
	}
	if cd.Type != expectedType {
		return nil, errors.New("WebAuthn 类型不匹配")
	}
	if cd.Challenge != expectedChallenge {
		return nil, errors.New("WebAuthn 挑战值不匹配")
	}
	if expectedOrigin != "" && !strings.EqualFold(strings.TrimRight(cd.Origin, "/"), strings.TrimRight(expectedOrigin, "/")) {
		return nil, errors.New("WebAuthn Origin 不匹配")
	}
	return raw, nil
}

// VerifyPasskeyAssertion 校验 WebAuthn 认证断言（clientDataJSON + authenticatorData RP Hash + ES256 签名 + 签名计数器防克隆）。
func VerifyPasskeyAssertion(
	clientDataB64, authenticatorDataB64, signatureB64 string,
	expectedChallenge, expectedOrigin, expectedRPID string,
	storedPubKey string,
	currentSignCount int,
) (newSignCount int, err error) {
	clientDataRaw, err := VerifyClientDataJSON(clientDataB64, "webauthn.get", expectedChallenge, expectedOrigin)
	if err != nil {
		return currentSignCount, err
	}
	authData, err := decodeFlexibleBase64(authenticatorDataB64)
	if err != nil || len(authData) < 37 {
		return currentSignCount, errors.New("authenticatorData 无效")
	}
	// 校验 RP ID Hash（前 32 字节）
	if expectedRPID != "" {
		rpHash := sha256.Sum256([]byte(expectedRPID))
		for i := 0; i < 32; i++ {
			if authData[i] != rpHash[i] {
				return currentSignCount, errors.New("WebAuthn RP ID 校验失败")
			}
		}
	}
	// Flags 位检查：bit 0 = User Present (UP)
	if authData[32]&0x01 == 0 {
		return currentSignCount, errors.New("WebAuthn 未确认用户存在")
	}
	signCount := int(binary.BigEndian.Uint32(authData[33:37]))
	if currentSignCount > 0 && signCount > 0 && signCount <= currentSignCount {
		return currentSignCount, errors.New("WebAuthn 签名计数器异常（疑似凭证克隆）")
	}

	// 解析存储的公钥（支持 PKIX Base64 或 JSON {x,y} P-256 格式）并校验 ES256 签名
	sigBytes, err := decodeFlexibleBase64(signatureB64)
	if err != nil {
		return currentSignCount, errors.New("WebAuthn 签名解码失败")
	}
	pub, err := parseStoredECDSAPublicKey(storedPubKey)
	if err != nil {
		return currentSignCount, err
	}
	clientHash := sha256.Sum256(clientDataRaw)
	signedPayload := make([]byte, 0, len(authData)+len(clientHash))
	signedPayload = append(signedPayload, authData...)
	signedPayload = append(signedPayload, clientHash[:]...)
	digest := sha256.Sum256(signedPayload)

	if !ecdsa.VerifyASN1(pub, digest[:], sigBytes) {
		return currentSignCount, errors.New("WebAuthn 签名验证不通过")
	}
	return signCount, nil
}

func parseStoredECDSAPublicKey(stored string) (*ecdsa.PublicKey, error) {
	raw, err := decodeFlexibleBase64(stored)
	if err == nil {
		if pubAny, err := x509.ParsePKIXPublicKey(raw); err == nil {
			if ecPub, ok := pubAny.(*ecdsa.PublicKey); ok {
				return ecPub, nil
			}
		}
	}
	// 兼容 JSON {"x":"...","y":"..."} 坐标格式
	var jwk struct {
		X string `json:"x"`
		Y string `json:"y"`
	}
	if err := json.Unmarshal([]byte(stored), &jwk); err == nil && jwk.X != "" && jwk.Y != "" {
		xb, err1 := decodeFlexibleBase64(jwk.X)
		yb, err2 := decodeFlexibleBase64(jwk.Y)
		if err1 == nil && err2 == nil {
			return &ecdsa.PublicKey{
				Curve: elliptic.P256(),
				X:     new(big.Int).SetBytes(xb),
				Y:     new(big.Int).SetBytes(yb),
			}, nil
		}
	}
	return nil, errors.New("无法解析已存储的 PassKey 公钥")
}
