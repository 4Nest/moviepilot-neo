package logging

import (
	"fmt"
	"regexp"
	"strings"
)

const redactedMask = "***REDACTED***"

var (
	// 匹配 Authorization Bearer / Basic 令牌
	reBearer = regexp.MustCompile(`(?i)\b(Bearer|Basic)\s+[A-Za-z0-9\-._~+/=]{6,}`)
	// 匹配 Header / Key-Value 形式的凭据字段（含 Cookie / UID / CID / SEID / KID / passkey / api_key / X-Emby-Token 等）
	reHeaderOrKV = regexp.MustCompile(`(?i)\b(X-API-KEY|X-Emby-Token|api_key|apikey|passkey|password|passwd|secret_key|secret|access_token|refresh_token|authorization|cookie|set-cookie|UID|CID|SEID|KID)\s*([:=])\s*([^\s;,\]"']{3,})`)
	// 匹配 URL Query 参数中的敏感签名与密钥（含 115 直链 sign= / k= / t= / OSS Signature= / token= / apikey=）
	reURLQuerySecret = regexp.MustCompile(`(?i)([?&](?:sign|k|t|token|apikey|api_key|passkey|secret|signature|ossaccesskeyid|x-emby-token|neo_sig)=)([^&\s"']+)`)
	// 匹配代理 URL 或普通 URL 中的账密 http://user:pass@host
	reURLUserPass = regexp.MustCompile(`(?i)\b((?:https?|socks5h?)://[^:\s/@]+:)([^@\s/]+)(@)`)
	// 匹配 mpm_ 个人 MCP 令牌明文
	reMCPToken = regexp.MustCompile(`\bmpm_[A-Za-z0-9_\-]{8,}`)
)

var sensitiveFieldKeySubstrings = []string{
	"cookie",
	"token",
	"secret",
	"password",
	"passwd",
	"passkey",
	"apikey",
	"api_key",
	"authorization",
	"seid",
	"credential",
	"private_key",
	"otp_secret",
	"hashed_password",
}

// RedactString 对日志消息及任意字符串值执行强制深度脱敏，严禁任何 Cookie/Token/密钥/直链签名明文落盘。
func RedactString(raw string) string {
	if raw == "" {
		return ""
	}
	s := raw
	s = reBearer.ReplaceAllString(s, "$1 "+redactedMask)
	s = reURLUserPass.ReplaceAllString(s, "${1}"+redactedMask+"${3}")
	s = reURLQuerySecret.ReplaceAllString(s, "${1}"+redactedMask)
	s = reHeaderOrKV.ReplaceAllString(s, "${1}${2}"+redactedMask)
	s = reMCPToken.ReplaceAllString(s, "mpm_"+redactedMask)
	return s
}

// isSensitiveFieldKey 判断结构化日志字段键名本身是否代表敏感凭据。
func isSensitiveFieldKey(key string) bool {
	lower := strings.ToLower(strings.TrimSpace(key))
	if lower == "uid" || lower == "cid" || lower == "seid" || lower == "kid" {
		return true
	}
	for _, sub := range sensitiveFieldKeySubstrings {
		if strings.Contains(lower, sub) {
			return true
		}
	}
	return false
}

// RedactFields 递归脱敏结构化日志字段字典，返回脱敏副本。
func RedactFields(in map[string]any) map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		if isSensitiveFieldKey(k) {
			out[k] = redactedMask
			continue
		}
		out[k] = redactAny(v)
	}
	return out
}

func redactAny(v any) any {
	switch val := v.(type) {
	case nil:
		return nil
	case string:
		return RedactString(val)
	case []string:
		cp := make([]string, len(val))
		for i, item := range val {
			cp[i] = RedactString(item)
		}
		return cp
	case map[string]any:
		return RedactFields(val)
	case []any:
		cp := make([]any, len(val))
		for i, item := range val {
			cp[i] = redactAny(item)
		}
		return cp
	case fmt.Stringer:
		return RedactString(val.String())
	default:
		return v
	}
}
