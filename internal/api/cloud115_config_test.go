package api

import (
	"context"
	"path/filepath"
	"testing"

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
