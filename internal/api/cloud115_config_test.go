package api

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/cloud115"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
)

func TestCloud115CredentialsPersistAndHotReload(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "cloud115_test.db")
	database, err := db.Open(ctx, db.Config{Type: "sqlite", SQLitePath: dbPath})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer database.Close()

	// 1. 预置一个空的 u115 存储项
	if err := database.SetConfig(ctx, "Storages", []map[string]any{
		{"type": "local", "name": "本地存储", "config": map[string]any{}},
		{"type": "u115", "name": "115 网盘", "config": map[string]any{}},
	}); err != nil {
		t.Fatalf("seed Storages: %v", err)
	}

	// 2. 扫码持久化 Cookie 与 OpenAPI Token
	PersistCloud115CookieToDB(database, cloud115.AppWeb, "UID=10001; CID=abcd; SEID=efgh")
	PersistCloud115OpenAPIToDB(database, cloud115.OpenAPICredential{
		AccessToken:  "access-token-sample",
		RefreshToken: "refresh-token-sample",
	})

	// 3. 新建客户端（模拟服务重启）并从 DB 恢复凭证
	cli := cloud115.NewClient(cloud115.Config{StorageSlug: "u115"})
	defer cli.Close()
	if cli.HasCookieChannel() || cli.HasOpenAPIChannel() {
		t.Fatalf("fresh client should not have credentials before loading")
	}

	LoadCloud115CredentialsFromDB(ctx, database, cli)
	if !cli.HasCookieChannel() {
		t.Fatalf("expected cookie channel to be loaded from DB")
	}
	if !cli.HasOpenAPIChannel() {
		t.Fatalf("expected openapi channel to be loaded from DB")
	}
	if got := cli.ActiveChannelLabel(); got != "cookie" {
		t.Fatalf("active channel = %q, want cookie", got)
	}
}

func TestBackfillCloud115CredentialsToNewlyAddedStorage(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "cloud115_backfill.db")
	database, err := db.Open(ctx, db.Config{Type: "sqlite", SQLitePath: dbPath})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer database.Close()

	// 1. 先通过 OAuth 完成授权（此时 Storages 尚未保存 u115 条目）
	PersistCloud115OpenAPIToDB(database, cloud115.OpenAPICredential{
		AppID:        "100197847",
		AccessToken:  "real-oauth-access-token",
		RefreshToken: "real-oauth-refresh-token",
	})

	// 2. 用户随后点击「保存存储」，新建 u115 存储，前端提交的是掩码占位符
	if err := database.SetConfig(ctx, "Storages", []map[string]any{
		{"type": "local", "name": "本地存储", "config": map[string]any{"path": "/media"}},
		{"type": "u115", "name": "115 主盘", "config": map[string]any{"access_token": "******"}},
	}); err != nil {
		t.Fatalf("save storages: %v", err)
	}

	// 3. 执行回填后，Storages 里的 u115 应补齐真实凭据（供二次编辑时展示脱敏状态）
	BackfillCloud115CredentialsToStorages(ctx, database)

	raw, ok, err := database.GetConfig(ctx, "Storages")
	if err != nil || !ok {
		t.Fatalf("get storages: ok=%v err=%v", ok, err)
	}
	items, ok := raw.([]any)
	if !ok || len(items) != 2 {
		t.Fatalf("unexpected storages: %#v", raw)
	}
	u115Item, _ := items[1].(map[string]any)
	cfg, _ := u115Item["config"].(map[string]any)
	if cfg["access_token"] != "real-oauth-access-token" || cfg["refresh_token"] != "real-oauth-refresh-token" {
		t.Fatalf("expected backfilled oauth tokens, got %#v", cfg)
	}
}

func TestLoadCloud115RuntimePolicyAndGuardStatePersistence(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "cloud115_policy.db")
	database, err := db.Open(ctx, db.Config{Type: "sqlite", SQLitePath: dbPath})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer database.Close()

	// 1. 保存 U115StrmConfig 运行期 QPS 与冷却配置，验证热加载生效
	if err := database.SetConfig(ctx, "U115StrmConfig", map[string]any{
		"channel_priority":        "openapi_first",
		"api_qps":                 2.0,
		"downurl_qps":             1.5,
		"cloudguard_cooldown_min": 45,
	}); err != nil {
		t.Fatalf("save U115StrmConfig: %v", err)
	}
	cli := cloud115.NewClient(cloud115.Config{StorageSlug: "u115"})
	defer cli.Close()
	LoadCloud115CredentialsFromDB(ctx, database, cli)

	prio, apiQPS, downQPS, maxCd := cli.RuntimePolicy()
	if prio != cloud115.PriorityOpenAPIFirst || apiQPS != 2.0 || downQPS != 1.5 || maxCd != 45*time.Minute {
		t.Fatalf("运行期速率与风控策略未生效: prio=%s api=%.2f down=%.2f cd=%v", prio, apiQPS, downQPS, maxCd)
	}

	// 2. 触发单通道阶梯冷却 -> 持久化 -> 新客户端（重启）恢复冷却态
	cli.QoS().SetOnGuardChange(func(snap cloud115.PersistedGuardSnapshot) {
		PersistCloud115GuardStateToDB(database, snap)
	})
	tier, cd := cli.QoS().RecordChannelRateLimit(ctx, "openapi", "OpenAPI 触发访问上限风控", 45*time.Minute)
	if tier != 1 || cd != 30*time.Second {
		t.Fatalf("首次限流应进入 L1 30s，实际 tier=%d cd=%v", tier, cd)
	}

	cliRestarted := cloud115.NewClient(cloud115.Config{StorageSlug: "u115"})
	defer cliRestarted.Close()
	LoadCloud115GuardStateFromDB(ctx, database, cliRestarted)
	cooling, _, gotTier, _, gotReason := cliRestarted.QoS().ChannelGuardInfo("openapi")
	if !cooling || gotTier != 1 || gotReason != "OpenAPI 触发访问上限风控" {
		t.Fatalf("重启后未正确恢复 OpenAPI 冷却态: cooling=%v tier=%d reason=%q", cooling, gotTier, gotReason)
	}
}
