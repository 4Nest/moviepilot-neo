package indexer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// FlareSolverrClient 封装可选外置 FlareSolverr v1 网关（零无头浏览器依赖）。
type FlareSolverrClient struct {
	endpoint   string
	maxTimeout int
	httpClient *http.Client
}

// FlareSolverrResult 返回外置网关解析后的页面 HTML、Cookie 与 User-Agent。
type FlareSolverrResult struct {
	Status     int
	HTML       string
	Cookie     string
	UserAgent  string
	FinalURL   string
}

// NewFlareSolverrClient 创建可选 FlareSolverr 网关客户端（endpoint 为空表示未启用）。
func NewFlareSolverrClient(endpoint string, maxTimeoutMs int, cli *http.Client) *FlareSolverrClient {
	ep := strings.TrimRight(strings.TrimSpace(endpoint), "/")
	if maxTimeoutMs <= 0 {
		maxTimeoutMs = 60000
	}
	if cli == nil {
		cli = &http.Client{Timeout: time.Duration(maxTimeoutMs+5000) * time.Millisecond}
	}
	return &FlareSolverrClient{
		endpoint:   ep,
		maxTimeout: maxTimeoutMs,
		httpClient: cli,
	}
}

// Enabled 返回是否已配置外置 FlareSolverr 网关。
func (f *FlareSolverrClient) Enabled() bool {
	return f != nil && f.endpoint != ""
}

// IsCloudflareChallenge 检测响应是否为 Cloudflare 防护质询页。
func IsCloudflareChallenge(statusCode int, headers http.Header, body string) bool {
	if statusCode != http.StatusForbidden && statusCode != http.StatusServiceUnavailable {
		return false
	}
	lower := strings.ToLower(body)
	hasCFHeader := false
	if headers != nil {
		if strings.Contains(strings.ToLower(headers.Get("Server")), "cloudflare") || headers.Get("CF-Ray") != "" {
			hasCFHeader = true
		}
	}
	if strings.Contains(lower, "just a moment...") ||
		strings.Contains(lower, "cf-browser-verification") ||
		strings.Contains(lower, "challenges.cloudflare.com") ||
		strings.Contains(lower, "_cf_chl_opt") {
		return true
	}
	return hasCFHeader && strings.Contains(lower, "cloudflare")
}

// Fetch 通过外置 FlareSolverr v1 请求页面（注意：不向日志打印 Cookie）。
func (f *FlareSolverrClient) Fetch(ctx context.Context, targetURL, cookie string) (*FlareSolverrResult, error) {
	if !f.Enabled() {
		return nil, errors.New("未配置外置 FlareSolverr 网关")
	}
	payload := map[string]any{
		"cmd":        "request.get",
		"url":        targetURL,
		"maxTimeout": f.maxTimeout,
	}
	if cookies := parseCookieHeaderToList(cookie); len(cookies) > 0 {
		payload["cookies"] = cookies
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	apiURL := f.endpoint
	if !strings.HasSuffix(apiURL, "/v1") {
		apiURL += "/v1"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, apiURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := f.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("请求 FlareSolverr 网关失败: %w", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, err
	}
	var parsed struct {
		Status   string `json:"status"`
		Message  string `json:"message"`
		Solution struct {
			URL       string `json:"url"`
			Status    int    `json:"status"`
			Response  string `json:"response"`
			UserAgent string `json:"userAgent"`
			Cookies   []struct {
				Name  string `json:"name"`
				Value string `json:"value"`
			} `json:"cookies"`
		} `json:"solution"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return nil, fmt.Errorf("解析 FlareSolverr 响应失败: %w", err)
	}
	if !strings.EqualFold(parsed.Status, "ok") {
		return nil, fmt.Errorf("FlareSolverr 返回失败: %s", parsed.Message)
	}

	cookieParts := make([]string, 0, len(parsed.Solution.Cookies))
	for _, ck := range parsed.Solution.Cookies {
		if ck.Name != "" {
			cookieParts = append(cookieParts, ck.Name+"="+ck.Value)
		}
	}
	return &FlareSolverrResult{
		Status:    parsed.Solution.Status,
		HTML:      parsed.Solution.Response,
		Cookie:    strings.Join(cookieParts, "; "),
		UserAgent: parsed.Solution.UserAgent,
		FinalURL:  parsed.Solution.URL,
	}, nil
}

func parseCookieHeaderToList(cookie string) []map[string]string {
	if strings.TrimSpace(cookie) == "" {
		return nil
	}
	parts := strings.Split(cookie, ";")
	out := make([]map[string]string, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		idx := strings.IndexByte(p, '=')
		if idx <= 0 {
			continue
		}
		out = append(out, map[string]string{
			"name":  strings.TrimSpace(p[:idx]),
			"value": strings.TrimSpace(p[idx+1:]),
		})
	}
	return out
}
