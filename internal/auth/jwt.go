package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	PurposeAuthentication = "authentication"
	PurposeResource       = "resource"
)

var (
	ErrInvalidToken   = errors.New("token校验不通过")
	ErrTokenRevoked   = errors.New("登录凭证已失效，请重新登录")
	ErrUserInactive   = errors.New("用户不存在或已禁用")
	ErrForbiddenAdmin = errors.New("用户权限不足")
)

// TokenPayload 对应存量 schemas.TokenPayload。
type TokenPayload struct {
	Sub       int64  `json:"sub"`
	Username  string `json:"username"`
	SuperUser bool   `json:"super_user"`
	Level     int    `json:"level"`
	Purpose   string `json:"purpose"`
	PwdVer    string `json:"pwd_ver,omitempty"`
	IssuedAt  int64  `json:"iat,omitempty"`
	ExpiresAt int64  `json:"exp,omitempty"`
}

type jwtClaims struct {
	Username  string `json:"username"`
	SuperUser bool   `json:"super_user"`
	Level     int    `json:"level"`
	Purpose   string `json:"purpose"`
	PwdVer    string `json:"pwd_ver,omitempty"`
	jwt.RegisteredClaims
}

// ComputePasswordFingerprint 精确复刻 Python security.py 的 16 位 HMAC-SHA256 密码指纹，
// 用于改密后精确吊销旧 JWT 而不误杀同秒新登录令牌。
func ComputePasswordFingerprint(secretKey, hashedPassword string) string {
	if secretKey == "" || hashedPassword == "" {
		return ""
	}
	mac := hmac.New(sha256.New, []byte(secretKey))
	_, _ = mac.Write([]byte(hashedPassword))
	return hex.EncodeToString(mac.Sum(nil))[:16]
}

// CreateToken 签发 100% 兼容存量格式的 HS256 JWT（支持 purpose="authentication" 或 "resource"）。
func (s *Service) CreateToken(userID int64, username string, superUser bool, level int, purpose string, pwdVer string, ttl time.Duration) (string, error) {
	if purpose == "" {
		purpose = PurposeAuthentication
	}
	var secret string
	if purpose == PurposeResource {
		secret = s.cfg.ResourceSecretKey
		if ttl <= 0 {
			ttl = time.Duration(s.cfg.ResourceAccessTokenExpireSeconds) * time.Second
		}
	} else {
		secret = s.cfg.SecretKey
		if ttl <= 0 {
			ttl = time.Duration(s.cfg.AccessTokenExpireMinutes) * time.Minute
		}
	}
	if ttl <= 0 {
		return "", errors.New("过期时间必须为正数")
	}

	now := time.Now().UTC()
	claims := jwtClaims{
		Username:  username,
		SuperUser: superUser,
		Level:     level,
		Purpose:   purpose,
		PwdVer:    pwdVer,
		RegisteredClaims: jwt.RegisteredClaims{
			Subject:   strconv.FormatInt(userID, 10),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(now.Add(ttl)),
		},
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return tok.SignedString([]byte(secret))
}

// DecodeToken 严格按 HS256 与用途密钥校验 JWT 签名并解析载荷。
func (s *Service) DecodeToken(tokenStr string, purpose string) (*TokenPayload, error) {
	tokenStr = strings.TrimSpace(tokenStr)
	if tokenStr == "" {
		return nil, ErrInvalidToken
	}
	if purpose == "" {
		purpose = PurposeAuthentication
	}
	secret := s.cfg.SecretKey
	if purpose == PurposeResource {
		secret = s.cfg.ResourceSecretKey
	}

	claims := &jwtClaims{}
	parsed, err := jwt.ParseWithClaims(tokenStr, claims, func(t *jwt.Token) (any, error) {
		if t.Method == nil || t.Method.Alg() != jwt.SigningMethodHS256.Alg() {
			return nil, fmt.Errorf("非法的 JWT 签名算法: %v", t.Header["alg"])
		}
		return []byte(secret), nil
	})
	if err != nil || !parsed.Valid {
		return nil, ErrInvalidToken
	}
	if claims.Purpose != purpose {
		return nil, ErrInvalidToken
	}
	subID, err := strconv.ParseInt(strings.TrimSpace(claims.Subject), 10, 64)
	if err != nil {
		return nil, ErrInvalidToken
	}
	var iat, exp int64
	if claims.IssuedAt != nil {
		iat = claims.IssuedAt.Unix()
	}
	if claims.ExpiresAt != nil {
		exp = claims.ExpiresAt.Unix()
	}
	return &TokenPayload{
		Sub:       subID,
		Username:  claims.Username,
		SuperUser: claims.SuperUser,
		Level:     claims.Level,
		Purpose:   claims.Purpose,
		PwdVer:    claims.PwdVer,
		IssuedAt:  iat,
		ExpiresAt: exp,
	}, nil
}

// SetOrRefreshResourceCookie 签发或续期名为 ProjectName("MoviePilot") 的 HttpOnly resource Cookie，
// 剩余有效期小于 1/3 或上下文/密码指纹变化时自动无缝刷新。
func (s *Service) SetOrRefreshResourceCookie(r *http.Request, w http.ResponseWriter, payload *TokenPayload, pwdVer string) {
	if r == nil || w == nil || payload == nil {
		return
	}
	cookieName := s.cfg.ProjectName
	if cookieName == "" {
		cookieName = "MoviePilot"
	}

	ttlSec := s.cfg.ResourceAccessTokenExpireSeconds
	if ttlSec <= 0 {
		ttlSec = 1800
	}
	ttl := time.Duration(ttlSec) * time.Second

	if c, err := r.Cookie(cookieName); err == nil && c.Value != "" {
		if existing, err := s.DecodeToken(c.Value, PurposeResource); err == nil {
			rem := time.Until(time.Unix(existing.ExpiresAt, 0))
			contextMatch := existing.Sub == payload.Sub &&
				existing.Username == payload.Username &&
				existing.SuperUser == payload.SuperUser &&
				existing.Level == payload.Level &&
				(pwdVer == "" || existing.PwdVer == pwdVer)
			if contextMatch && rem >= ttl/3 {
				return
			}
		}
	}

	tokenStr, err := s.CreateToken(
		payload.Sub,
		payload.Username,
		payload.SuperUser,
		payload.Level,
		PurposeResource,
		pwdVer,
		ttl,
	)
	if err != nil {
		return
	}

	isHTTPS := r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
	http.SetCookie(w, &http.Cookie{
		Name:     cookieName,
		Value:    tokenStr,
		Path:     "/",
		HttpOnly: true,
		Secure:   isHTTPS,
		SameSite: http.SameSiteLaxMode,
	})
}
