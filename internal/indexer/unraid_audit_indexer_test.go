package indexer

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestFlexStringMapAndUserSiteAuthNumericUID(t *testing.T) {
	// 1. 直接反序列化含整数/大整数/浮点/布尔/null 的存量 PG17 JSON 载荷
	rawJSON := `{
		"site": "audiences",
		"params": {
			"AUDIENCES_UID": 12345678,
			"BIG_UID": 9007199254740991,
			"AUDIENCES_PASSKEY": "pk-secret-01",
			"IS_VIP": true,
			"NULL_FIELD": null,
			"FLOAT_VAL": 1.25
		},
		"backup_site": "mteam",
		"backup_params": {
			"UID": 987654,
			"ENABLED": false,
			"SKIP": null
		}
	}`
	var parsed UserSiteAuthParams
	if err := json.Unmarshal([]byte(rawJSON), &parsed); err != nil {
		t.Fatalf("UserSiteAuthParams 反序列化数值型 UID 失败: %v", err)
	}
	if parsed.Params["AUDIENCES_UID"] != "12345678" {
		t.Fatalf("AUDIENCES_UID 期望 '12345678'（无科学计数法），实际=%q", parsed.Params["AUDIENCES_UID"])
	}
	if parsed.Params["BIG_UID"] != "9007199254740991" {
		t.Fatalf("大整数 BIG_UID 转换异常: %q", parsed.Params["BIG_UID"])
	}
	if parsed.Params["AUDIENCES_PASSKEY"] != "pk-secret-01" {
		t.Fatalf("字符串 PASSKEY 异常: %q", parsed.Params["AUDIENCES_PASSKEY"])
	}
	if parsed.Params["IS_VIP"] != "true" {
		t.Fatalf("布尔值转换异常: %q", parsed.Params["IS_VIP"])
	}
	if parsed.Params["FLOAT_VAL"] != "1.25" {
		t.Fatalf("浮点值转换异常: %q", parsed.Params["FLOAT_VAL"])
	}
	if _, exists := parsed.Params["NULL_FIELD"]; exists {
		t.Fatal("null 字段应被忽略")
	}
	if parsed.BackupParams["UID"] != "987654" || parsed.BackupParams["ENABLED"] != "false" {
		t.Fatalf("BackupParams 转换异常: %+v", parsed.BackupParams)
	}
	if _, exists := parsed.BackupParams["SKIP"]; exists {
		t.Fatal("BackupParams null 字段应被忽略")
	}

	// 2. 端到端验证 SiteAuthManager 从 systemconfig 加载存量数值型 AUDIENCES_UID 并 Reverify 成功
	reg, err := NewBundleRegistry("")
	if err != nil {
		t.Fatal(err)
	}
	store := newMemConfigStore()
	_ = store.SetConfig(context.Background(), SystemConfigKeyUserSiteAuthParams, map[string]any{
		"site": "audiences",
		"params": map[string]any{
			"AUDIENCES_UID":     20260888,
			"AUDIENCES_PASSKEY": "legacy-passkey-xyz",
		},
	})

	var gotUID, gotPK string
	mgr := NewSiteAuthManager(SiteAuthOptions{
		Registry:  reg,
		Store:     store,
		SecretKey: "test-secret-key-32bytes-minimum!",
		Verifier: func(_ context.Context, _ string, _ AuthSiteSpec, params map[string]string) (AuthDiagCode, string) {
			gotUID = params["uid"]
			gotPK = params["passkey"]
			return DiagOK, "ok"
		},
	})
	st := mgr.Bootstrap(context.Background())
	mgr.WaitBackground()
	if gotUID != "20260888" || gotPK != "legacy-passkey-xyz" {
		t.Fatalf("存量数值型 AUDIENCES_UID 续验解析异常: status=%+v uid=%q pk=%q", st, gotUID, gotPK)
	}
	res, rerr := mgr.Reverify(context.Background())
	if rerr != nil || !res.Success || res.AuthLevel != 2 {
		t.Fatalf("Reverify 失败: res=%+v err=%v", res, rerr)
	}
}

func TestFetchSiteRSSInvalidURLFriendlyHint(t *testing.T) {
	ctx := context.Background()
	cli := &http.Client{}

	// 1. 空 RSS 保持静默跳过（返回 nil, nil）
	emptySite := &ResolvedSite{
		Runtime: RuntimeSiteConfig{Name: "馒头", RSS: "   "},
	}
	if items, err := FetchSiteRSS(ctx, cli, emptySite); err != nil || items != nil {
		t.Fatalf("空 RSS 应返回 nil, nil，实际 items=%v err=%v", items, err)
	}

	// 2. "#" 与相对路径等脏 RSS 配置应返回明确可操作的站点编辑指引
	cases := []struct {
		name string
		rss  string
	}{
		{name: "我堡", rss: "#"},
		{name: "猫站", rss: "/link.php?sign=abc"},
		{name: "无效协议站", rss: "ftp://example.com/rss.xml"},
		{name: "缺主机站", rss: "https://"},
	}
	for _, tc := range cases {
		s := &ResolvedSite{
			Runtime: RuntimeSiteConfig{Name: tc.name, RSS: tc.rss},
		}
		_, err := FetchSiteRSS(ctx, cli, s)
		if err == nil {
			t.Fatalf("站点 %s (%q) 应拦截无效 RSS", tc.name, tc.rss)
		}
		msg := err.Error()
		if !strings.Contains(msg, tc.name) || !strings.Contains(msg, tc.rss) || !strings.Contains(msg, "站点编辑") {
			t.Fatalf("无效 RSS 错误提示不够友好: %s", msg)
		}
	}
}
