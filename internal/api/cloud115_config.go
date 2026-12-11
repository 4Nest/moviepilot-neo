package api

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/cloud115"
	"github.com/4Nest/moviepilot-neo-go/internal/db"
)

const cloud115CredsConfigKey = "Cloud115Credentials"

type persistedCloud115Credentials struct {
	OpenAPI cloud115.OpenAPICredential `json:"openapi"`
	Cookies map[string]string          `json:"cookies,omitempty"` // app -> cookie
}

func isMaskedCloudSecret(s string) bool {
	trimmed := strings.TrimSpace(s)
	return trimmed == "" || strings.Contains(trimmed, "******")
}

func cloudStrVal(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return strings.TrimSpace(s)
	}
	return ""
}

func firstNonEmptyCloudStr(vals ...string) string {
	for _, v := range vals {
		if !isMaskedCloudSecret(v) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// LoadCloud115CredentialsFromDB 从数据库 Cloud115Credentials 与 Storages(type=="u115")
// 合并加载 115 双通道凭证并原子热注入运行期 Cloud115 客户端。
func LoadCloud115CredentialsFromDB(ctx context.Context, database *db.DB, cli *cloud115.Client) {
	if database == nil || cli == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var stored persistedCloud115Credentials
	if raw, ok, err := database.GetConfig(ctx, cloud115CredsConfigKey); err == nil && ok && raw != nil {
		if b, err := json.Marshal(raw); err == nil {
			_ = json.Unmarshal(b, &stored)
		}
	}

	cookieByApp := make(map[cloud115.CookieChannelApp]string)
	for appKey, ck := range stored.Cookies {
		if isMaskedCloudSecret(ck) {
			continue
		}
		cookieByApp[normalizeCookieApp(appKey)] = strings.TrimSpace(ck)
	}
	openAPI := stored.OpenAPI
	if isMaskedCloudSecret(openAPI.AccessToken) {
		openAPI.AccessToken = ""
	}
	if isMaskedCloudSecret(openAPI.RefreshToken) {
		openAPI.RefreshToken = ""
	}

	// 从 Storages 里的 u115 实例合并用户手动填写的 Cookie / OpenAPI Token
	if rawStorages, ok, err := database.GetConfig(ctx, "Storages"); err == nil && ok && rawStorages != nil {
		if b, err := json.Marshal(rawStorages); err == nil {
			var list []map[string]any
			if json.Unmarshal(b, &list) == nil {
				for _, item := range list {
					if !strings.EqualFold(cloudStrVal(item["type"]), "u115") {
						continue
					}
					cfgMap, _ := item["config"].(map[string]any)
					if cfgMap == nil {
						continue
					}
					if ck := firstNonEmptyCloudStr(cloudStrVal(cfgMap["cookie"]), cloudStrVal(cfgMap["cookies"])); !isMaskedCloudSecret(ck) {
						app := normalizeCookieApp(cloudStrVal(cfgMap["cookie_app"]))
						cookieByApp[app] = ck
					}
					if tok := cloudStrVal(cfgMap["access_token"]); !isMaskedCloudSecret(tok) {
						openAPI.AccessToken = tok
					}
					if rtok := cloudStrVal(cfgMap["refresh_token"]); !isMaskedCloudSecret(rtok) {
						openAPI.RefreshToken = rtok
					}
					if appID := cloudStrVal(cfgMap["app_id"]); !isMaskedCloudSecret(appID) {
						openAPI.AppID = appID
					}
				}
			}
		}
	}

	// 兼容旧 env / system setting 中指定的 U115_APP_ID
	if strings.TrimSpace(openAPI.AppID) == "" {
		if rawAppID, ok, err := database.GetConfig(ctx, "U115_APP_ID"); err == nil && ok {
			if s := cloudStrVal(rawAppID); !isMaskedCloudSecret(s) {
				openAPI.AppID = s
			}
		}
	}

	cookies := make([]cloud115.CookieCredential, 0, len(cookieByApp))
	for _, app := range []cloud115.CookieChannelApp{
		cloud115.AppWeb,
		cloud115.AppAndroid,
		cloud115.AppTV,
		cloud115.AppAlipayMini,
	} {
		if ck, ok := cookieByApp[app]; ok && ck != "" {
			cookies = append(cookies, cloud115.CookieCredential{
				ID:     "ck-" + string(app),
				App:    app,
				Cookie: ck,
			})
		}
	}
	cli.SyncCredentials(cookies, &openAPI)
}

// PersistCloud115CookieToDB 将扫码换取到的多端 Cookie 持久化写入数据库，并同步回填至已有 u115 存储配置。
func PersistCloud115CookieToDB(database *db.DB, app cloud115.CookieChannelApp, cookie string) {
	if database == nil {
		return
	}
	cookie = strings.TrimSpace(cookie)
	if isMaskedCloudSecret(cookie) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var stored persistedCloud115Credentials
	if raw, ok, err := database.GetConfig(ctx, cloud115CredsConfigKey); err == nil && ok && raw != nil {
		if b, err := json.Marshal(raw); err == nil {
			_ = json.Unmarshal(b, &stored)
		}
	}
	if stored.Cookies == nil {
		stored.Cookies = make(map[string]string)
	}
	normApp := normalizeCookieApp(string(app))
	stored.Cookies[string(normApp)] = cookie
	_ = database.SetConfig(ctx, cloud115CredsConfigKey, stored)

	// 同步回填至 Storages 中已有 u115 实例的 config.cookie，保证编辑存储时可见已配置状态
	syncCredentialToU115Storage(ctx, database, func(cfg map[string]any) {
		cfg["cookie"] = cookie
		cfg["cookie_app"] = string(normApp)
	})
}

// PersistCloud115OpenAPIToDB 将 PKCE 换取或刷新的 OpenAPI 令牌持久化写入数据库，并回填至已有 u115 存储配置。
func PersistCloud115OpenAPIToDB(database *db.DB, cred cloud115.OpenAPICredential) {
	if database == nil {
		return
	}
	if isMaskedCloudSecret(cred.AccessToken) && isMaskedCloudSecret(cred.RefreshToken) {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var stored persistedCloud115Credentials
	if raw, ok, err := database.GetConfig(ctx, cloud115CredsConfigKey); err == nil && ok && raw != nil {
		if b, err := json.Marshal(raw); err == nil {
			_ = json.Unmarshal(b, &stored)
		}
	}
	stored.OpenAPI = cred
	_ = database.SetConfig(ctx, cloud115CredsConfigKey, stored)

	syncCredentialToU115Storage(ctx, database, func(cfg map[string]any) {
		if !isMaskedCloudSecret(cred.AccessToken) {
			cfg["access_token"] = strings.TrimSpace(cred.AccessToken)
		}
		if !isMaskedCloudSecret(cred.RefreshToken) {
			cfg["refresh_token"] = strings.TrimSpace(cred.RefreshToken)
		}
		if !isMaskedCloudSecret(cred.AppID) {
			cfg["app_id"] = strings.TrimSpace(cred.AppID)
		}
	})
}

// BackfillCloud115CredentialsToStorages 在新增/保存 Storages 时，将已通过 OAuth/扫码落库的
// Cloud115Credentials 自动补填至缺少凭据的 u115 存储条目（不覆盖用户手动输入的明文值）。
func BackfillCloud115CredentialsToStorages(ctx context.Context, database *db.DB) {
	if database == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rawCreds, ok, err := database.GetConfig(ctx, cloud115CredsConfigKey)
	if err != nil || !ok || rawCreds == nil {
		return
	}
	b, err := json.Marshal(rawCreds)
	if err != nil {
		return
	}
	var stored persistedCloud115Credentials
	if json.Unmarshal(b, &stored) != nil {
		return
	}

	var firstCookieApp, firstCookieVal string
	for _, app := range []string{
		string(cloud115.AppWeb),
		string(cloud115.AppAndroid),
		string(cloud115.AppTV),
		string(cloud115.AppAlipayMini),
	} {
		if ck := strings.TrimSpace(stored.Cookies[app]); !isMaskedCloudSecret(ck) {
			firstCookieApp = app
			firstCookieVal = ck
			break
		}
	}

	syncCredentialToU115Storage(ctx, database, func(cfg map[string]any) {
		if isMaskedCloudSecret(cloudStrVal(cfg["access_token"])) && !isMaskedCloudSecret(stored.OpenAPI.AccessToken) {
			cfg["access_token"] = strings.TrimSpace(stored.OpenAPI.AccessToken)
		}
		if isMaskedCloudSecret(cloudStrVal(cfg["refresh_token"])) && !isMaskedCloudSecret(stored.OpenAPI.RefreshToken) {
			cfg["refresh_token"] = strings.TrimSpace(stored.OpenAPI.RefreshToken)
		}
		if isMaskedCloudSecret(cloudStrVal(cfg["app_id"])) && !isMaskedCloudSecret(stored.OpenAPI.AppID) {
			cfg["app_id"] = strings.TrimSpace(stored.OpenAPI.AppID)
		}
		if isMaskedCloudSecret(cloudStrVal(cfg["cookie"])) && firstCookieVal != "" {
			cfg["cookie"] = firstCookieVal
			if cloudStrVal(cfg["cookie_app"]) == "" {
				cfg["cookie_app"] = firstCookieApp
			}
		}
	})
}

func syncCredentialToU115Storage(ctx context.Context, database *db.DB, mutate func(cfg map[string]any)) {
	rawStorages, ok, err := database.GetConfig(ctx, "Storages")
	if err != nil || !ok || rawStorages == nil {
		return
	}
	b, err := json.Marshal(rawStorages)
	if err != nil {
		return
	}
	var list []map[string]any
	if json.Unmarshal(b, &list) != nil || len(list) == 0 {
		return
	}
	updated := false
	for i := range list {
		if !strings.EqualFold(cloudStrVal(list[i]["type"]), "u115") {
			continue
		}
		cfgMap, _ := list[i]["config"].(map[string]any)
		if cfgMap == nil {
			cfgMap = make(map[string]any)
			list[i]["config"] = cfgMap
		}
		mutate(cfgMap)
		updated = true
	}
	if updated {
		_ = database.SetConfig(ctx, "Storages", list)
	}
}

func normalizeCookieApp(raw string) cloud115.CookieChannelApp {
	switch cloud115.CookieChannelApp(strings.ToLower(strings.TrimSpace(raw))) {
	case cloud115.AppAndroid:
		return cloud115.AppAndroid
	case cloud115.AppTV:
		return cloud115.AppTV
	case cloud115.AppAlipayMini:
		return cloud115.AppAlipayMini
	default:
		return cloud115.AppWeb
	}
}
