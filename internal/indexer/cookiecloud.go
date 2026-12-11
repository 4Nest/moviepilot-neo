package indexer

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

var ignoredCookieNames = map[string]struct{}{
	"CookieAutoDeleteBrowsingDataCleanup":  {},
	"CookieAutoDeleteCleaningDiscarded":    {},
}

// CookieCloudConfig 定义 CookieCloud 远程或本地同步参数。
type CookieCloudConfig struct {
	ServerURL   string `json:"server_url"`
	UUID        string `json:"uuid"`
	Password    string `json:"-"` // 严禁序列化明文
	EnableLocal bool   `json:"enable_local"`
	LocalDir    string `json:"local_dir,omitempty"`
}

// CookieCloudDomainData 表示单个域名从 CookieCloud 解密得到的 Cookie、cf_clearance 与透传 UA。
type CookieCloudDomainData struct {
	Domain      string
	Cookie      string
	CFClearance string
	UserAgent   string
}

// CookieCloudSyncReport 汇总一次增量安全同步结果（严禁包含 Cookie 明文）。
type CookieCloudSyncReport struct {
	TotalDomains     int      `json:"total_domains"`
	UpdatedDomains   []string `json:"updated_domains,omitempty"`
	SkippedHealthy   []string `json:"skipped_healthy,omitempty"`
	PatchedCFOnly    []string `json:"patched_cf_only,omitempty"`
	Error            string   `json:"error,omitempty"`
}

// CookieCloudClient 实现 CookieCloud AES-CBC 解密与「仅失活覆盖 + UA/cf_clearance 透传」同步策略。
type CookieCloudClient struct {
	cfg        CookieCloudConfig
	httpClient *http.Client
}

// NewCookieCloudClient 创建 CookieCloud 客户端。
func NewCookieCloudClient(cfg CookieCloudConfig, cli *http.Client) *CookieCloudClient {
	if cli == nil {
		cli = &http.Client{Timeout: 20 * time.Second}
	}
	return &CookieCloudClient{cfg: cfg, httpClient: cli}
}

type ccEnvelope struct {
	Encrypted string `json:"encrypted"`
	UserAgent string `json:"user_agent,omitempty"`
	UA        string `json:"ua,omitempty"`
}

type ccCookieItem struct {
	Domain string `json:"domain"`
	Name   string `json:"name"`
	Value  string `json:"value"`
}

// Download 拉取并解密 CookieCloud 密文，返回按规范域名分组的 Cookie 与 UA 信息。
func (c *CookieCloudClient) Download(ctx context.Context) (map[string]CookieCloudDomainData, error) {
	uuid := strings.TrimSpace(c.cfg.UUID)
	pass := strings.TrimSpace(c.cfg.Password)
	if (!c.cfg.EnableLocal && strings.TrimSpace(c.cfg.ServerURL) == "") || uuid == "" || pass == "" {
		return nil, errors.New("CookieCloud 参数不完整")
	}

	var env ccEnvelope
	if c.cfg.EnableLocal {
		var err error
		env, err = c.loadLocal(uuid)
		if err != nil {
			return nil, err
		}
	} else {
		base := strings.TrimRight(strings.TrimSpace(c.cfg.ServerURL), "/")
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/get/"+uuid, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", "application/json")
		resp, err := c.httpClient.Do(req)
		if err != nil {
			return nil, fmt.Errorf("请求 CookieCloud 服务器失败: %w", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("CookieCloud 返回异常 HTTP 状态码: %d", resp.StatusCode)
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			return nil, fmt.Errorf("解析 CookieCloud 响应失败: %w", err)
		}
	}

	if strings.TrimSpace(env.Encrypted) == "" {
		return nil, errors.New("CookieCloud 响应缺少 encrypted 密文")
	}

	passphrase := deriveCookieCloudKey(uuid, pass)
	plaintext, err := DecryptCryptoJSAESCBC(env.Encrypted, passphrase)
	if err != nil {
		return nil, fmt.Errorf("CookieCloud AES-CBC 解密失败: %w", err)
	}

	var payload map[string]json.RawMessage
	if err := json.Unmarshal(plaintext, &payload); err != nil {
		return nil, fmt.Errorf("解析 CookieCloud 明文 JSON 失败: %w", err)
	}

	globalUA := firstNonEmpty(env.UserAgent, env.UA)
	if uaRaw, ok := payload["user_agent"]; ok {
		var s string
		if json.Unmarshal(uaRaw, &s) == nil && strings.TrimSpace(s) != "" {
			globalUA = strings.TrimSpace(s)
		}
	} else if uaRaw, ok := payload["ua"]; ok {
		var s string
		if json.Unmarshal(uaRaw, &s) == nil && strings.TrimSpace(s) != "" {
			globalUA = strings.TrimSpace(s)
		}
	}

	cookieMapRaw := payload
	if nested, ok := payload["cookie_data"]; ok {
		var inner map[string]json.RawMessage
		if json.Unmarshal(nested, &inner) == nil {
			cookieMapRaw = inner
		}
	}

	domainItems := make(map[string][]ccCookieItem)
	for _, rawList := range cookieMapRaw {
		var items []ccCookieItem
		if err := json.Unmarshal(rawList, &items); err != nil {
			continue
		}
		for _, item := range items {
			d := NormalizeDomain(strings.TrimLeft(item.Domain, "."))
			if d == "" || strings.TrimSpace(item.Name) == "" {
				continue
			}
			if _, ignored := ignoredCookieNames[item.Name]; ignored {
				continue
			}
			domainItems[d] = append(domainItems[d], item)
		}
	}

	result := make(map[string]CookieCloudDomainData, len(domainItems))
	for dom, items := range domainItems {
		onlyCF := true
		var cfVal string
		parts := make([]string, 0, len(items))
		seen := make(map[string]struct{}, len(items))
		for _, it := range items {
			if it.Name != "cf_clearance" {
				onlyCF = false
			} else {
				cfVal = it.Value
			}
			if _, dup := seen[it.Name]; dup {
				continue
			}
			seen[it.Name] = struct{}{}
			parts = append(parts, it.Name+"="+it.Value)
		}
		if onlyCF || len(parts) == 0 {
			continue
		}
		result[dom] = CookieCloudDomainData{
			Domain:      dom,
			Cookie:      strings.Join(parts, "; "),
			CFClearance: cfVal,
			UserAgent:   globalUA,
		}
	}
	return result, nil
}

func (c *CookieCloudClient) loadLocal(uuid string) (ccEnvelope, error) {
	if strings.ContainsAny(uuid, `/\`) || strings.Contains(uuid, "..") {
		return ccEnvelope{}, errors.New("拦截非法的本地 CookieCloud UUID")
	}
	baseDir, err := filepath.Abs(c.cfg.LocalDir)
	if err != nil || baseDir == "" {
		return ccEnvelope{}, errors.New("本地 CookieCloud 目录未配置")
	}
	targetPath, err := filepath.Abs(filepath.Join(baseDir, uuid+".json"))
	if err != nil || !strings.HasPrefix(targetPath, baseDir+string(os.PathSeparator)) {
		return ccEnvelope{}, errors.New("拦截越界的本地 CookieCloud 文件路径")
	}
	raw, err := os.ReadFile(targetPath)
	if err != nil {
		return ccEnvelope{}, fmt.Errorf("读取本地 CookieCloud 文件失败: %w", err)
	}
	var env ccEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return ccEnvelope{}, err
	}
	return env, nil
}

// SiteLivenessChecker 检测站点现有 Cookie 是否依然有效。
type SiteLivenessChecker func(ctx context.Context, site RuntimeSiteConfig) bool

// SiteCredentialUpdater 持久化更新站点 Cookie 与 UA。
type SiteCredentialUpdater func(ctx context.Context, siteID int64, cookie string, ua string) error

// SyncOnlyWhenExpired 严格执行「仅现有 Cookie 测活失效才覆盖」策略，并透传 UA 与 cf_clearance。
func (c *CookieCloudClient) SyncOnlyWhenExpired(
	ctx context.Context,
	sites []RuntimeSiteConfig,
	checker SiteLivenessChecker,
	updater SiteCredentialUpdater,
) (CookieCloudSyncReport, error) {
	downloaded, err := c.Download(ctx)
	if err != nil {
		return CookieCloudSyncReport{Error: err.Error()}, err
	}

	report := CookieCloudSyncReport{TotalDomains: len(downloaded)}
	for _, site := range sites {
		if site.Public {
			continue
		}
		dom := NormalizeDomain(firstNonEmpty(site.Domain, site.URL))
		ccData, ok := downloaded[dom]
		if !ok {
			continue
		}

		// 若站点已有 Cookie 且测活仍健康，严禁盲目覆盖；仅在缺少 cf_clearance 或 UA 时无痛补全
		if strings.TrimSpace(site.Cookie) != "" && checker != nil && checker(ctx, site) {
			patchedCookie := mergeCFClearance(site.Cookie, ccData.CFClearance)
			patchedUA := site.UA
			if strings.TrimSpace(patchedUA) == "" && ccData.UserAgent != "" {
				patchedUA = ccData.UserAgent
			}
			if patchedCookie != site.Cookie || patchedUA != site.UA {
				if updater != nil {
					_ = updater(ctx, site.ID, patchedCookie, patchedUA)
				}
				report.PatchedCFOnly = append(report.PatchedCFOnly, dom)
			} else {
				report.SkippedHealthy = append(report.SkippedHealthy, dom)
			}
			continue
		}

		// 现有站点为空或测活失效 -> 覆盖同步新 Cookie + 透传 UA
		newUA := firstNonEmpty(ccData.UserAgent, site.UA)
		if updater != nil {
			if uerr := updater(ctx, site.ID, ccData.Cookie, newUA); uerr != nil {
				continue
			}
		}
		report.UpdatedDomains = append(report.UpdatedDomains, dom)
	}
	return report, nil
}

func mergeCFClearance(existingCookie, cfClearance string) string {
	if strings.TrimSpace(cfClearance) == "" {
		return existingCookie
	}
	parts := strings.Split(existingCookie, ";")
	out := make([]string, 0, len(parts)+1)
	replaced := false
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		if strings.HasPrefix(p, "cf_clearance=") {
			out = append(out, "cf_clearance="+cfClearance)
			replaced = true
		} else {
			out = append(out, p)
		}
	}
	if !replaced {
		out = append(out, "cf_clearance="+cfClearance)
	}
	return strings.Join(out, "; ")
}

func deriveCookieCloudKey(uuid, password string) []byte {
	sum := md5.Sum([]byte(uuid + "-" + password))
	return []byte(hex.EncodeToString(sum[:])[:16])
}

// DecryptCryptoJSAESCBC 纯 Go 解密 CryptoJS.AES.encrypt (OpenSSL "Salted__" + EVP_BytesToKey MD5 + AES-256-CBC PKCS7)。
func DecryptCryptoJSAESCBC(encryptedB64 string, passphrase []byte) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encryptedB64))
	if err != nil {
		return nil, err
	}
	if len(raw) < 16 || string(raw[:8]) != "Salted__" {
		return nil, errors.New("缺少 OpenSSL Salted__ 头部")
	}
	salt := raw[8:16]
	ciphertext := raw[16:]
	if len(ciphertext) == 0 || len(ciphertext)%aes.BlockSize != 0 {
		return nil, errors.New("AES-CBC 密文长度不是分组整数倍")
	}

	key, iv := evpBytesToKeyMD5(passphrase, salt, 32, 16)
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	plaintext := make([]byte, len(ciphertext))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(plaintext, ciphertext)

	return pkcs7Unpad(plaintext, aes.BlockSize)
}

// EncryptCryptoJSAESCBC 提供与 CryptoJS 完全兼容的 AES-256-CBC 加密（便于单测与本地测试）。
func EncryptCryptoJSAESCBC(plaintext, passphrase, salt8 []byte) (string, error) {
	if len(salt8) != 8 {
		return "", errors.New("salt 必须为 8 字节")
	}
	key, iv := evpBytesToKeyMD5(passphrase, salt8, 32, 16)
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	padded := pkcs7Pad(plaintext, aes.BlockSize)
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(ct, padded)

	var out bytes.Buffer
	out.WriteString("Salted__")
	out.Write(salt8)
	out.Write(ct)
	return base64.StdEncoding.EncodeToString(out.Bytes()), nil
}

func evpBytesToKeyMD5(password, salt []byte, keyLen, ivLen int) (key, iv []byte) {
	total := keyLen + ivLen
	derived := make([]byte, 0, total+16)
	var prev []byte
	for len(derived) < total {
		h := md5.New()
		h.Write(prev)
		h.Write(password)
		h.Write(salt)
		prev = h.Sum(nil)
		derived = append(derived, prev...)
	}
	return derived[:keyLen], derived[keyLen:total]
}

func pkcs7Pad(data []byte, blockSize int) []byte {
	padLen := blockSize - (len(data) % blockSize)
	padding := bytes.Repeat([]byte{byte(padLen)}, padLen)
	return append(append([]byte(nil), data...), padding...)
}

func pkcs7Unpad(data []byte, blockSize int) ([]byte, error) {
	if len(data) == 0 || len(data)%blockSize != 0 {
		return nil, errors.New("PKCS7 填充长度非法")
	}
	padLen := int(data[len(data)-1])
	if padLen == 0 || padLen > blockSize || padLen > len(data) {
		return nil, errors.New("PKCS7 填充值非法")
	}
	for _, b := range data[len(data)-padLen:] {
		if int(b) != padLen {
			return nil, errors.New("PKCS7 填充校验失败")
		}
	}
	return data[:len(data)-padLen], nil
}
