package config_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/config"
)

type memConfigStore struct {
	data map[string]any
}

func (s *memConfigStore) GetConfig(_ context.Context, key string) (any, bool, error) {
	v, ok := s.data[key]
	return v, ok, nil
}
func (s *memConfigStore) SetConfig(_ context.Context, key string, value any) error {
	s.data[key] = value
	return nil
}
func (s *memConfigStore) ListConfigs(_ context.Context) (map[string]any, error) {
	cp := make(map[string]any, len(s.data))
	for k, v := range s.data {
		cp[k] = v
	}
	return cp, nil
}

func TestReadOnlyAbsorbDeprecatedCleanupAndMasking(t *testing.T) {
	tmpDir := t.TempDir()
	envPath := filepath.Join(tmpDir, "app.env")
	origContent := `# 旧版 Python app.env 样本
HOST=0.0.0.0
PORT=3001
SECRET_KEY=super_secret_bootstrap_key_1234567890
API_TOKEN=legacy_api_token_abcdef123456
TMDB_API_KEY=tmdb_secret_key_9876543210
PROXY_HOST=http://user:my_secret_pass@127.0.0.1:7890
MOVIE_RENAME_FORMAT="{{title}} ({{year}})"
GLOBAL_IMAGE_CACHE=true
# 以下是需要被彻底清理的废弃项
RUST_ACCEL=true
PLUGIN_MARKET=https://example.com/plugins
CLOAKBROWSER_MIRROR=https://example.com/cb
EXTERNAL_MUVYO_URL=http://127.0.0.1:7811
AUTO_UPDATE_RESOURCE=true
PLEX_PROXY_ENABLE=true
`
	if err := os.WriteFile(envPath, []byte(origContent), 0o644); err != nil {
		t.Fatal(err)
	}

	boot, err := config.LoadBootstrap(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	store := &memConfigStore{data: map[string]any{}}
	mgr := config.NewManager(boot, store)

	ctx := context.Background()
	report, err := mgr.AbsorbLegacyEnv(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// 1. 原 app.env 文件必须纹丝不动（保证随时可无损切回原 Python 后端）
	afterBytes, err := os.ReadFile(envPath)
	if err != nil || string(afterBytes) != origContent {
		t.Fatalf("app.env 被意外修改！必须严格只读吸收")
	}

	// 2. 废弃项必须被识别并忽略，绝不写入 systemconfig
	if len(report.IgnoredDeprecated) != 6 {
		t.Fatalf("应检出 6 项废弃配置，实际=%v", report.IgnoredDeprecated)
	}
	if _, exists := store.data["Env:RUST_ACCEL"]; exists {
		t.Fatalf("废弃项 RUST_ACCEL 不应写入 systemconfig")
	}
	if _, exists := store.data["Env:SECRET_KEY"]; exists {
		t.Fatalf("引导安全键 SECRET_KEY 不应吸收为业务键")
	}

	// 3. 业务键成功吸收并支持脱敏投影
	if store.data["Env:GLOBAL_IMAGE_CACHE"] != true {
		t.Fatalf("GLOBAL_IMAGE_CACHE 吸收值异常: %v", store.data["Env:GLOBAL_IMAGE_CACHE"])
	}
	proj, err := mgr.EnvProjection(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, leaked := proj["SECRET_KEY"]; leaked {
		t.Fatalf("SECRET_KEY 严禁出现在 EnvProjection 中")
	}
	if proj["TMDB_API_KEY"] != "tm******10" {
		t.Fatalf("TMDB_API_KEY 应脱敏掩码，实际=%v", proj["TMDB_API_KEY"])
	}
	if proj["PROXY_HOST"] != "http://user:******@127.0.0.1:7890" {
		t.Fatalf("PROXY_HOST 应仅脱敏密码，实际=%v", proj["PROXY_HOST"])
	}

	// 4. 更新接口拦截安全写黑名单与占位掩码保护
	_, blocked, _, err := mgr.UpdateEnv(ctx, map[string]any{"SECRET_KEY": "hacked"})
	if err != nil || len(blocked) != 1 || blocked[0] != "SECRET_KEY" {
		t.Fatalf("应拦截对 SECRET_KEY 的写操作: blocked=%v err=%v", blocked, err)
	}
	_, _, _, err = mgr.UpdateEnv(ctx, map[string]any{"TMDB_API_KEY": "tm******10"})
	if err != nil {
		t.Fatal(err)
	}
	if store.data["Env:TMDB_API_KEY"] != "tmdb_secret_key_9876543210" {
		t.Fatalf("回传掩码不应覆盖真实密钥: got=%v", store.data["Env:TMDB_API_KEY"])
	}

	// 5. 校验五域十五模块数量精确等于 5 域 15 模块
	domains := config.SettingsDomainsMeta()
	if len(domains) != 5 {
		t.Fatalf("设置中心必须为 5 大业务域，实际=%d", len(domains))
	}
	modCount := 0
	for _, d := range domains {
		modCount += len(d.Modules)
	}
	if modCount != 15 {
		t.Fatalf("设置中心必须为 15 个高内聚模块，实际=%d", modCount)
	}
}

func TestNestedSecretMaskingAndPreserveOnSave(t *testing.T) {
	// 1. UserSiteAuthParams 嵌套脱敏（保留 auth_site，掩码 PASSKEY/UID）
	siteAuth := map[string]any{
		"auth_site": "audiences",
		"params": map[string]any{
			"AUDIENCES_PASSKEY": "pk_secret_value_998877",
			"AUDIENCES_UID":     "1234567890",
		},
	}
	maskedAuth := config.MaskStructuredValue("UserSiteAuthParams", siteAuth).(map[string]any)
	if maskedAuth["auth_site"] != "audiences" {
		t.Fatalf("非密钥字段 auth_site 不应被掩码: %v", maskedAuth["auth_site"])
	}
	params := maskedAuth["params"].(map[string]any)
	if params["AUDIENCES_PASSKEY"] != "pk******77" {
		t.Fatalf("嵌套 PASSKEY 未脱敏: %v", params["AUDIENCES_PASSKEY"])
	}
	if params["AUDIENCES_UID"] != "12******90" {
		t.Fatalf("嵌套 UID 未脱敏: %v", params["AUDIENCES_UID"])
	}

	// 2. Downloaders / MediaServers / Notifications 嵌套对象数组脱敏与重排写回保留原密钥
	origDownloaders := []any{
		map[string]any{
			"name": "qB-Main",
			"type": "qbittorrent",
			"config": map[string]any{
				"host":     "http://127.0.0.1:8080",
				"username": "admin",
				"password": "qb_real_password_888",
			},
		},
		map[string]any{
			"name": "TR-Backup",
			"type": "transmission",
			"config": map[string]any{
				"host":     "http://127.0.0.1:9091",
				"password": "tr_real_password_999",
			},
		},
	}
	maskedDL := config.MaskStructuredValue("Downloaders", origDownloaders).([]any)
	cfg0 := maskedDL[0].(map[string]any)["config"].(map[string]any)
	if cfg0["password"] != "qb******88" {
		t.Fatalf("Downloaders[0].config.password 未脱敏: %v", cfg0["password"])
	}

	// 模拟前端调换数组顺序、只改 host、password 仍传掩码值
	incomingReordered := []any{
		map[string]any{
			"name": "TR-Backup",
			"type": "transmission",
			"config": map[string]any{
				"host":     "http://127.0.0.1:19091",
				"password": "tr******99",
			},
		},
		map[string]any{
			"name": "qB-Main",
			"type": "qbittorrent",
			"config": map[string]any{
				"host":     "http://127.0.0.1:8080",
				"username": "admin",
				"password": "qb******88",
			},
		},
	}
	merged := config.PreserveMaskedSecrets(origDownloaders, incomingReordered).([]any)
	mergedTR := merged[0].(map[string]any)["config"].(map[string]any)
	mergedQB := merged[1].(map[string]any)["config"].(map[string]any)
	if mergedTR["password"] != "tr_real_password_999" || mergedTR["host"] != "http://127.0.0.1:19091" {
		t.Fatalf("数组重排保存后 TR 原密码丢失或新 host 未生效: %+v", mergedTR)
	}
	if mergedQB["password"] != "qb_real_password_888" {
		t.Fatalf("数组重排保存后 qB 原密码丢失: %+v", mergedQB)
	}

	// 3. Notifications TELEGRAM_TOKEN & MediaServers apikey 脱敏
	notifs := []any{
		map[string]any{"name": "TG", "config": map[string]any{"TELEGRAM_TOKEN": "123456:ABCDEF_REAL_TOKEN", "chat_id": "1001"}},
	}
	maskedNotifs := config.MaskStructuredValue("Notifications", notifs).([]any)
	tgCfg := maskedNotifs[0].(map[string]any)["config"].(map[string]any)
	if tgCfg["TELEGRAM_TOKEN"] != "12******EN" || tgCfg["chat_id"] != "1001" {
		t.Fatalf("Notifications 脱敏异常: %+v", tgCfg)
	}
}

func TestSubscribeDefaultRSSAndAPITokenHotUpdate(t *testing.T) {
	tmpDir := t.TempDir()
	boot, err := config.LoadBootstrap(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	store := &memConfigStore{data: map[string]any{}}
	mgr := config.NewManager(boot, store)
	ctx := context.Background()

	// 1. 默认订阅模式必须为 rss，默认定时补搜间隔为 24
	projMasked, err := mgr.EnvProjection(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if projMasked["SUBSCRIBE_MODE"] != "rss" {
		t.Fatalf("默认 SUBSCRIBE_MODE 应为 rss，实际=%v", projMasked["SUBSCRIBE_MODE"])
	}
	if projMasked["SUBSCRIBE_SEARCH_INTERVAL"] != 24 {
		t.Fatalf("默认 SUBSCRIBE_SEARCH_INTERVAL 应为 24，实际=%v", projMasked["SUBSCRIBE_SEARCH_INTERVAL"])
	}

	// 2. 更新 API_TOKEN 与 GITHUB_TOKEN 后，Bootstrap.APIToken 热生效，且明文/脱敏投影区分清晰
	newToken := "mp_hot_updated_token_9876543210"
	ghToken := "ghp_plaintext_token_abcdef123456"
	updated, blocked, _, err := mgr.UpdateEnv(ctx, map[string]any{
		"API_TOKEN":    newToken,
		"GITHUB_TOKEN": ghToken,
	})
	if err != nil {
		t.Fatalf("UpdateEnv 失败: %v", err)
	}
	if len(blocked) != 0 || len(updated) != 2 {
		t.Fatalf("期望更新 2 项且 0 拦截，实际 updated=%v blocked=%v", updated, blocked)
	}
	if boot.APIToken != newToken {
		t.Fatalf("API_TOKEN 写入后 Bootstrap.APIToken 未热生效: got=%q want=%q", boot.APIToken, newToken)
	}

	projMasked, err = mgr.EnvProjection(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if projMasked["API_TOKEN"] == newToken || projMasked["GITHUB_TOKEN"] == ghToken {
		t.Fatalf("maskSecrets=true 时 API_TOKEN/GITHUB_TOKEN 不应返回明文: %v / %v", projMasked["API_TOKEN"], projMasked["GITHUB_TOKEN"])
	}

	projRaw, err := mgr.EnvProjection(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if projRaw["API_TOKEN"] != newToken || projRaw["GITHUB_TOKEN"] != ghToken {
		t.Fatalf("maskSecrets=false 时应返回原文: got=%v / %v", projRaw["API_TOKEN"], projRaw["GITHUB_TOKEN"])
	}
}

func TestDeprecatedRedisAndLegacyKeysAndPoolDefaults(t *testing.T) {
	for _, k := range []string{
		"CACHE_BACKEND_TYPE",
		"CACHE_BACKEND_URL",
		"AI_AGENT_ENABLE",
		"LLM_API_KEY",
		"BIG_MEMORY_MODE",
		"DOH_ENABLE",
		"DOH_RESOLVERS",
		"LOG_BACKUP_COUNT",
		"SITE_CIRCUIT_BREAKER_COOLDOWN",
	} {
		if !config.IsDeprecatedKey(k) {
			t.Fatalf("废弃键 %s 应被 IsDeprecatedKey 拦截", k)
		}
	}

	tmpDir := t.TempDir()
	boot, err := config.LoadBootstrap(tmpDir)
	if err != nil {
		t.Fatal(err)
	}
	if boot.DBPoolSize != 10 || boot.DBMaxOverflow != 20 {
		t.Fatalf("PG 连接池默认值不符: pool=%d overflow=%d", boot.DBPoolSize, boot.DBMaxOverflow)
	}
	mgr := config.NewManager(boot, &memConfigStore{data: map[string]any{}})
	proj, err := mgr.EnvProjection(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if proj["LOG_MAX_FILE_SIZE"] != 10 || proj["TRANSFER_THREADS"] != 2 {
		t.Fatalf("运行期默认值不符: LOG_MAX_FILE_SIZE=%v TRANSFER_THREADS=%v", proj["LOG_MAX_FILE_SIZE"], proj["TRANSFER_THREADS"])
	}
}
