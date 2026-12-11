package api_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func TestLoggingClearEndpoints(t *testing.T) {
	srv, logMgr, _, cleanup := newTestServer(t)
	defer cleanup()

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 登录获取交互式管理员 JWT
	form := url.Values{}
	form.Set("username", "admin")
	form.Set("password", "Admin@2026!")
	loginResp, err := http.PostForm(ts.URL+"/api/v1/login/access-token", form)
	if err != nil || loginResp.StatusCode != http.StatusOK {
		t.Fatalf("管理员登录失败: status=%v err=%v", loginResp, err)
	}
	var loginBody struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.NewDecoder(loginResp.Body).Decode(&loginBody)
	loginResp.Body.Close()
	if loginBody.AccessToken == "" {
		t.Fatalf("未获取到 access_token")
	}

	doReq := func(method, path string, body any, authHeader, apiKey string) *http.Response {
		t.Helper()
		var rdr *bytes.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rdr = bytes.NewReader(b)
		} else {
			rdr = bytes.NewReader(nil)
		}
		req, err := http.NewRequest(method, ts.URL+path, rdr)
		if err != nil {
			t.Fatal(err)
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if authHeader != "" {
			req.Header.Set("Authorization", authHeader)
		}
		if apiKey != "" {
			req.Header.Set("X-API-KEY", apiKey)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	// 1. 鉴权护栏：未登录 401，非交互式 API_TOKEN 403
	unauthResp := doReq(http.MethodPost, "/api/v1/system/logging/clear", map[string]any{"scope": "all"}, "", "")
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("未登录调用 clear 应返回 401，实际=%d", unauthResp.StatusCode)
	}
	unauthResp.Body.Close()

	apiKeyResp := doReq(http.MethodPost, "/api/v1/system/logging/clear", map[string]any{"scope": "all"}, "", "integration_global_api_token")
	if apiKeyResp.StatusCode != http.StatusForbidden {
		t.Fatalf("API_TOKEN 调用交互式超管 clear 应返回 403，实际=%d", apiKeyResp.StatusCode)
	}
	apiKeyResp.Body.Close()

	bearer := "Bearer " + loginBody.AccessToken

	// 2. 写入日志并验证 query 与 scopes 文件大小 > 0
	logMgr.Logger(domain.ScopeDownload).Warn("dl warning before clear")
	logMgr.Logger(domain.ScopeDownload).Error("dl error before clear")
	logMgr.Logger(domain.ScopeSystem).Info("sys info before clear")
	logMgr.Logger("plugin:SeedCleaner").Info("plugin info before clear")

	queryScope := func(scope string) []domain.LogRecord {
		t.Helper()
		resp := doReq(http.MethodGet, "/api/v1/system/logging/query?scope="+url.QueryEscape(scope)+"&limit=50", nil, bearer, "")
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("query(%s) 状态码异常: %d", scope, resp.StatusCode)
		}
		var out struct {
			Success bool               `json:"success"`
			Items   []domain.LogRecord `json:"items"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out.Items
	}

	getScopes := func() (map[string]domain.LogScopeStatus, int64) {
		t.Helper()
		resp := doReq(http.MethodGet, "/api/v1/system/logging/scopes", nil, bearer, "")
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("scopes 状态码异常: %d", resp.StatusCode)
		}
		var out struct {
			Success   bool                    `json:"success"`
			Scopes    []domain.LogScopeStatus `json:"scopes"`
			TotalSize int64                   `json:"total_size"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		m := make(map[string]domain.LogScopeStatus, len(out.Scopes))
		for _, sc := range out.Scopes {
			m[sc.Scope] = sc
		}
		return m, out.TotalSize
	}

	if items := queryScope(domain.ScopeDownload); len(items) < 2 {
		t.Fatalf("清理前 download 应至少 2 条日志，实际=%d", len(items))
	}
	scopesBefore, totalBefore := getScopes()
	if scopesBefore[domain.ScopeDownload].FileSize <= 0 || totalBefore <= 0 {
		t.Fatalf("清理前 download 文件体积应 > 0: dl=%+v total=%d", scopesBefore[domain.ScopeDownload], totalBefore)
	}

	// 3. POST JSON body 清空单板块 download
	clearDlResp := doReq(http.MethodPost, "/api/v1/system/logging/clear", map[string]any{"scope": "download"}, bearer, "")
	if clearDlResp.StatusCode != http.StatusOK {
		t.Fatalf("POST clear(download) 应返回 200，实际=%d", clearDlResp.StatusCode)
	}
	var clearDlOut struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
	_ = json.NewDecoder(clearDlResp.Body).Decode(&clearDlOut)
	clearDlResp.Body.Close()
	if !clearDlOut.Success {
		t.Fatalf("POST clear(download) 应返回 success=true: %+v", clearDlOut)
	}

	if items := queryScope(domain.ScopeDownload); len(items) != 0 {
		t.Fatalf("清空 download 后 query 应返回 0 条，实际=%d", len(items))
	}
	scopesAfterDl, _ := getScopes()
	if st := scopesAfterDl[domain.ScopeDownload]; st.FileSize != 0 || st.ErrorCount1h != 0 || st.WarningCount1h != 0 {
		t.Fatalf("清空 download 后统计应归零: %+v", st)
	}
	// 其他板块（如 plugin:SeedCleaner）仍保留
	if items := queryScope("plugin:SeedCleaner"); len(items) == 0 {
		t.Fatalf("单清 download 不应清空 plugin:SeedCleaner")
	}

	// 4. 清理后再次写入新日志，验证正常落盘与查询
	logMgr.Logger(domain.ScopeDownload).Info("dl fresh log after clear")
	freshDl := queryScope(domain.ScopeDownload)
	if len(freshDl) != 1 || freshDl[0].Message != "dl fresh log after clear" {
		t.Fatalf("清空后重新写入应正常查询: %+v", freshDl)
	}
	scopesFreshDl, _ := getScopes()
	if scopesFreshDl[domain.ScopeDownload].FileSize <= 0 {
		t.Fatalf("清空后重新写入应正常落盘，期望 FileSize > 0，实际=%d", scopesFreshDl[domain.ScopeDownload].FileSize)
	}

	// 5. DELETE query ?scope=all 清空全部板块
	clearAllResp := doReq(http.MethodDelete, "/api/v1/system/logging/clear?scope=all", nil, bearer, "")
	if clearAllResp.StatusCode != http.StatusOK {
		t.Fatalf("DELETE clear(all) 应返回 200，实际=%d", clearAllResp.StatusCode)
	}
	clearAllResp.Body.Close()

	if items := queryScope(domain.ScopeAll); len(items) != 0 {
		t.Fatalf("清空 all 后 query(all) 应返回 0 条，实际=%d", len(items))
	}
	if items := queryScope(domain.ScopeDownload); len(items) != 0 {
		t.Fatalf("清空 all 后 query(download) 应返回 0 条，实际=%d", len(items))
	}
	scopesAfterAll, totalAfterAll := getScopes()
	if totalAfterAll != 0 {
		t.Fatalf("清空 all 后 total_size 应为 0，实际=%d", totalAfterAll)
	}
	for sc, st := range scopesAfterAll {
		if st.FileSize != 0 || st.ErrorCount1h != 0 || st.WarningCount1h != 0 {
			t.Fatalf("清空 all 后板块 %s 统计应归零: %+v", sc, st)
		}
	}

	// 6. 缺省空 body POST clear 应默认按 all 成功执行
	logMgr.Logger(domain.ScopeSystem).Info("sys log before default clear")
	defaultClearResp := doReq(http.MethodPost, "/api/v1/system/logging/clear", nil, bearer, "")
	if defaultClearResp.StatusCode != http.StatusOK {
		t.Fatalf("空 body POST clear 应默认按 all 返回 200，实际=%d", defaultClearResp.StatusCode)
	}
	defaultClearResp.Body.Close()
	if items := queryScope(domain.ScopeSystem); len(items) != 0 {
		t.Fatalf("缺省 POST clear 后 system 应返回 0 条，实际=%d", len(items))
	}

	// 7. 全局清理后再次写入新日志正常落盘与查询
	logMgr.Logger(domain.ScopeSystem).Info("sys log after all clear")
	freshSys := queryScope(domain.ScopeSystem)
	if len(freshSys) != 1 || freshSys[0].Message != "sys log after all clear" {
		t.Fatalf("全局清空后写入 system 日志应正常查询: %+v", freshSys)
	}
	scopesFreshSys, totalFreshSys := getScopes()
	if scopesFreshSys[domain.ScopeSystem].FileSize <= 0 || totalFreshSys <= 0 {
		t.Fatalf("全局清空后新写入应正常落盘: sys=%+v total=%d", scopesFreshSys[domain.ScopeSystem], totalFreshSys)
	}

	// 8. 非法板块返回 400
	badResp := doReq(http.MethodPost, "/api/v1/system/logging/clear", map[string]any{"scope": "not_exist_scope"}, bearer, "")
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("非法板块 clear 应返回 400，实际=%d", badResp.StatusCode)
	}
	badResp.Body.Close()
}
