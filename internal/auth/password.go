// Package auth 实现 100% 兼容存量会话的认证与安全子系统：
// - $2b$ bcrypt 密码哈希与强密码校验
// - HS256 JWT（含 purpose="authentication"|"resource" 与 16 位 pwd_ver HMAC 指纹）
// - MoviePilot resource Cookie 自动签发与提前 1/3 续期
// - RFC 6238 TOTP 二次验证与 Passkey WebAuthn 挑战管理
// - 按账号与 IP 双维度防爆破滑动窗口限流
// - 超管免受外挂 auth.intercept 锁死保护
package auth

import (
	"errors"
	"strings"
	"unicode"

	"golang.org/x/crypto/bcrypt"
)

const bcryptCost = 12

// VerifyPassword 100% 兼容校验存量 Python passlib 签发的 $2b$ / $2a$ / $2y$ bcrypt 哈希。
func VerifyPassword(plainPassword, hashedPassword string) bool {
	if plainPassword == "" || hashedPassword == "" {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hashedPassword), []byte(plainPassword)) == nil
}

// HashPassword 生成标准 $2b$ bcrypt 密码哈希（与 Python passlib 双向无损兼容）。
func HashPassword(plainPassword string) (string, error) {
	if plainPassword == "" {
		return "", errors.New("密码不能为空")
	}
	raw, err := bcrypt.GenerateFromPassword([]byte(plainPassword), bcryptCost)
	if err != nil {
		return "", err
	}
	s := string(raw)
	if strings.HasPrefix(s, "$2a$") {
		s = "$2b$" + s[4:]
	}
	return s, nil
}

// ValidatePasswordStrength 对齐存量 user.py 密码强度策略：
// 长度 6~50 位，且至少包含字母、数字、特殊字符中的两项。
func ValidatePasswordStrength(password string) error {
	runes := []rune(password)
	if len(runes) < 6 || len(runes) > 50 {
		return errors.New("密码需要同时包含字母、数字、特殊字符中的至少两项，且长度大于6位")
	}
	var hasLetter, hasDigit, hasSpecial bool
	for _, r := range runes {
		switch {
		case unicode.IsLetter(r):
			hasLetter = true
		case unicode.IsDigit(r):
			hasDigit = true
		case !unicode.IsSpace(r):
			hasSpecial = true
		}
	}
	kinds := 0
	if hasLetter {
		kinds++
	}
	if hasDigit {
		kinds++
	}
	if hasSpecial {
		kinds++
	}
	if kinds < 2 {
		return errors.New("密码需要同时包含字母、数字、特殊字符中的至少两项，且长度大于6位")
	}
	return nil
}
