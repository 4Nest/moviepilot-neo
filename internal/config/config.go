// Package config 负责核心启动引导配置（app.env 收敛）、废弃配置项清理、
// 首次启动只读吸收旧业务配置进 systemconfig（绝不修改原 app.env）、敏感字段掩码脱敏与五域设置投影。
// 本包属于 L1 基础设施层，仅依赖标准库与 L0 internal/domain。
package config

import (
	"bufio"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// AppVersion 标识 MoviePilot-Neo-Go 当前构建版本（可由 -ldflags 覆盖）。
var (
	AppVersion   = "v2.0.0-go"
	BuildSHA     = "dev"
	BuildChannel = "neo-go"
	BuildTime    = "unknown"
)

// BootstrapConfig 仅收敛纯进程启动引导配置（修改需重启进程）。
type BootstrapConfig struct {
	ProjectName string
	Host        string
	Port        int
	ConfigDir   string
	LogDir      string

	DBType         string
	DBSQLitePath   string
	DBWALEnable    bool
	DBPGHost       string
	DBPGPort       int
	DBPGDatabase   string
	DBPGUsername   string
	DBPGPassword   string
	DBPGSSLMode    string
	DBPoolSize     int
	DBMaxOverflow  int
	DBPoolRecycle  int

	SecretKey                        string
	ResourceSecretKey                string
	APIToken                         string
	Superuser                        string
	SuperuserPassword                string
	AccessTokenExpireMinutes         int
	ResourceAccessTokenExpireSeconds int
	Dev                              bool

	// RawLegacyEnv 保留启动时从 app.env 只读解析出的原始键值映射（绝不回写原文件）。
	RawLegacyEnv map[string]string
	EnvFilePath  string
}

// bootstrapOnlyKeys 定义归属 app.env 引导层的键名，不会被吸收为业务 systemconfig。
var bootstrapOnlyKeys = map[string]bool{
	"PROJECT_NAME":                         true,
	"HOST":                                 true,
	"PORT":                                 true,
	"NGINX_PORT":                           true,
	"CONFIG_DIR":                           true,
	"LOG_DIR":                              true,
	"DB_TYPE":                              true,
	"DB_SQLITE_PATH":                       true,
	"DB_WAL_ENABLE":                        true,
	"DB_POSTGRESQL_HOST":                   true,
	"DB_POSTGRESQL_PORT":                   true,
	"DB_POSTGRESQL_DATABASE":               true,
	"DB_POSTGRESQL_USERNAME":               true,
	"DB_POSTGRESQL_PASSWORD":               true,
	"DB_POSTGRESQL_SSLMODE":                true,
	"DB_POSTGRESQL_POOL_SIZE":              true,
	"DB_POSTGRESQL_MAX_OVERFLOW":           true,
	"DB_POSTGRESQL_POOL_RECYCLE":           true,
	"SECRET_KEY":                           true,
	"RESOURCE_SECRET_KEY":                  true,
	"API_TOKEN":                            true,
	"SUPERUSER":                            true,
	"SUPERUSER_PASSWORD":                   true,
	"ACCESS_TOKEN_EXPIRE_MINUTES":          true,
	"RESOURCE_ACCESS_TOKEN_EXPIRE_SECONDS": true,
	"DEV":                                  true,
	"ALLOWED_HOSTS":                        true,
}

// deprecatedExactKeys 彻底清理的历史废弃/冗余配置精确键名。
var deprecatedExactKeys = map[string]bool{
	"RUST_ACCEL":                    true,
	"RUST_ACCEL_ENABLED":            true,
	"PLUGIN_MARKET":                 true,
	"PIP_PROXY":                     true,
	"CUSTOM_PIP_INDICES":            true,
	"PLUGIN_AUTO_RELOAD":            true,
	"PLUGIN_MIRROR":                 true,
	"PACKAGE_CACHE_ROOT":            true,
	"MP_SERVER_HOST":                true,
	"PLUGIN_STATISTIC_SHARE":        true,
	"SUBSCRIBE_STATISTIC_SHARE":     true,
	"MOVIEPILOT_URL":                true,
	"MOVIEPILOT_API_KEY":            true,
	"AUTO_UPDATE_RESOURCE":          true,
	"PLEX_PROXY_ENABLE":             true,
	"PLEX_302_ENABLE":               true,
	"CIRVEL_ENABLE":                 true,
	"CIRVEL_WEBHOOK_TOKEN":          true,
	"CACHE_BACKEND_TYPE":            true,
	"CACHE_BACKEND_URL":             true,
	"BIG_MEMORY_MODE":               true,
	"DOH_ENABLE":                    true,
	"DOH_RESOLVERS":                 true,
	"ANIME_GENREIDS":                true,
	"AUTO_DOWNLOAD_USER":            true,
	"DOWNLOAD_SUBTITLE":             true,
	"MEDIA_RECOGNIZE_SHARE":         true,
	"SCRAP_FOLLOW_TMDB":             true,
	"LOG_BACKUP_COUNT":              true,
	"SITEDATA_REFRESH_INTERVAL":     true,
	"SITE_CIRCUIT_BREAKER_COOLDOWN": true,
	"SITE_SENTINEL_ALERT":           true,
}

// deprecatedPrefixes 彻底清理的废弃配置前缀族。
var deprecatedPrefixes = []string{
	"CLOAKBROWSER_",
	"EXTERNAL_MUVYO_",
	"MUVYO_BRIDGE_",
	"PLEX_PROXY_",
	"CIRVEL_",
	"CACHE_BACKEND_",
	"AI_AGENT_",
	"LLM_",
}

// SensitiveReadBlocklist 禁止通过任意设置读取接口回显的核心安全密钥。
var SensitiveReadBlocklist = map[string]bool{
	"SECRET_KEY":             true,
	"RESOURCE_SECRET_KEY":    true,
	"SUPERUSER_PASSWORD":     true,
	"DB_POSTGRESQL_PASSWORD": true,
}

// SensitiveWriteBlocklist 禁止通过 Web 设置接口覆盖的底层安全引导键。
var SensitiveWriteBlocklist = map[string]bool{
	"SECRET_KEY":             true,
	"RESOURCE_SECRET_KEY":    true,
	"SUPERUSER":              true,
	"SUPERUSER_PASSWORD":     true,
	"DB_TYPE":                true,
	"DB_POSTGRESQL_HOST":     true,
	"DB_POSTGRESQL_PORT":     true,
	"DB_POSTGRESQL_DATABASE": true,
	"DB_POSTGRESQL_USERNAME": true,
	"DB_POSTGRESQL_PASSWORD": true,
	"CONFIG_DIR":             true,
	"HOST":                   true,
	"PORT":                   true,
}

// IsBootstrapKey 判断键名是否属于纯启动引导配置。
func IsBootstrapKey(key string) bool {
	return bootstrapOnlyKeys[strings.ToUpper(strings.TrimSpace(key))]
}

// IsDeprecatedKey 判断键名是否属于已彻底移除的历史废弃配置（18+ 项）。
func IsDeprecatedKey(key string) bool {
	upper := strings.ToUpper(strings.TrimSpace(key))
	if deprecatedExactKeys[upper] {
		return true
	}
	for _, pfx := range deprecatedPrefixes {
		if strings.HasPrefix(upper, pfx) {
			return true
		}
	}
	return false
}

// ListDeprecatedKeys 返回所有精确废弃键清单（用于审计与测试）。
func ListDeprecatedKeys() []string {
	keys := make([]string, 0, len(deprecatedExactKeys))
	for k := range deprecatedExactKeys {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// LoadBootstrap 从环境变量与 <CONFIG_DIR>/app.env（只读，绝不改动原文件）加载启动引导配置。
// 优先级：显式进程环境变量 > app.env 文件 > 默认值。
func LoadBootstrap(explicitConfigDir string) (*BootstrapConfig, error) {
	cfgDir := strings.TrimSpace(explicitConfigDir)
	if cfgDir == "" {
		cfgDir = strings.TrimSpace(os.Getenv("CONFIG_DIR"))
	}
	if cfgDir == "" {
		cfgDir = "./config"
	}
	absCfgDir, err := filepath.Abs(cfgDir)
	if err == nil {
		cfgDir = absCfgDir
	}

	envPath := filepath.Join(cfgDir, "app.env")
	fileMap, err := ParseDotEnv(envPath)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	if fileMap == nil {
		fileMap = map[string]string{}
	}

	lookup := func(key, def string) string {
		if v, ok := os.LookupEnv(key); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
		if v, ok := fileMap[key]; ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
		return def
	}
	lookupInt := func(key string, def int) int {
		raw := lookup(key, "")
		if raw == "" {
			return def
		}
		n, err := strconv.Atoi(raw)
		if err != nil {
			return def
		}
		return n
	}
	lookupBool := func(key string, def bool) bool {
		raw := strings.ToLower(lookup(key, ""))
		switch raw {
		case "true", "1", "yes", "on":
			return true
		case "false", "0", "no", "off":
			return false
		default:
			return def
		}
	}

	logDir := lookup("LOG_DIR", filepath.Join(cfgDir, "logs"))
	sqlitePath := lookup("DB_SQLITE_PATH", filepath.Join(cfgDir, "user.db"))
	secretKey := lookup("SECRET_KEY", "")
	if secretKey == "" {
		secretKey = randomURLSafeToken(32)
	}
	resourceSecretKey := lookup("RESOURCE_SECRET_KEY", "")
	if resourceSecretKey == "" {
		// 未显式配置 RESOURCE_SECRET_KEY 时，基于持久化 SECRET_KEY 确定性派生，
		// 避免容器重启后密钥漂移导致磁盘上已有 .strm 的 /redirect HMAC 签名全线失效（403）。
		sum := sha256.Sum256([]byte("mp-neo-resource-v1:" + secretKey))
		resourceSecretKey = base64.RawURLEncoding.EncodeToString(sum[:])
	}

	cfg := &BootstrapConfig{
		ProjectName:                      lookup("PROJECT_NAME", "MoviePilot"),
		Host:                             lookup("HOST", "0.0.0.0"),
		Port:                             lookupInt("PORT", 3001),
		ConfigDir:                        cfgDir,
		LogDir:                           logDir,
		DBType:                           strings.ToLower(lookup("DB_TYPE", "sqlite")),
		DBSQLitePath:                     sqlitePath,
		DBWALEnable:                      lookupBool("DB_WAL_ENABLE", true),
		DBPGHost:                         lookup("DB_POSTGRESQL_HOST", "localhost"),
		DBPGPort:                         lookupInt("DB_POSTGRESQL_PORT", 5432),
		DBPGDatabase:                     lookup("DB_POSTGRESQL_DATABASE", "moviepilot"),
		DBPGUsername:                     lookup("DB_POSTGRESQL_USERNAME", "moviepilot"),
		DBPGPassword:                     lookup("DB_POSTGRESQL_PASSWORD", "moviepilot"),
		DBPGSSLMode:                      lookup("DB_POSTGRESQL_SSLMODE", "disable"),
		DBPoolSize:                       lookupInt("DB_POSTGRESQL_POOL_SIZE", 10),
		DBMaxOverflow:                    lookupInt("DB_POSTGRESQL_MAX_OVERFLOW", 20),
		DBPoolRecycle:                    lookupInt("DB_POSTGRESQL_POOL_RECYCLE", 1800),
		SecretKey:                        secretKey,
		ResourceSecretKey:                resourceSecretKey,
		APIToken:                         lookup("API_TOKEN", ""),
		Superuser:                        lookup("SUPERUSER", "admin"),
		SuperuserPassword:                lookup("SUPERUSER_PASSWORD", ""),
		AccessTokenExpireMinutes:         lookupInt("ACCESS_TOKEN_EXPIRE_MINUTES", 60*24*8),
		ResourceAccessTokenExpireSeconds: lookupInt("RESOURCE_ACCESS_TOKEN_EXPIRE_SECONDS", 60*30),
		Dev:                              lookupBool("DEV", false),
		RawLegacyEnv:                     fileMap,
		EnvFilePath:                      envPath,
	}
	return cfg, nil
}

// ParseDotEnv 只读解析 KEY=VALUE 格式的 app.env 文件（支持单双引号与注释）。
func ParseDotEnv(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	res := make(map[string]string)
	scanner := bufio.NewScanner(f)
	// 支持超长单行（如自定义识别词或 Cookie）
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:eq])
		val := strings.TrimSpace(line[eq+1:])
		val = unquoteEnvValue(val)
		res[key] = val
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return res, nil
}

func unquoteEnvValue(raw string) string {
	if len(raw) >= 2 {
		if raw[0] == '"' && raw[len(raw)-1] == '"' {
			if unq, err := strconv.Unquote(raw); err == nil {
				return unq
			}
			return raw[1 : len(raw)-1]
		}
		if raw[0] == '\'' && raw[len(raw)-1] == '\'' {
			inner := raw[1 : len(raw)-1]
			// 兼容 Python dotenv / MoviePilot 在单引号内使用 \' 转义单引号的写法
			return strings.ReplaceAll(inner, `\'`, `'`)
		}
	}
	// 非引号包裹时剥离行尾空格+#注释
	if idx := strings.Index(raw, " #"); idx >= 0 {
		return strings.TrimSpace(raw[:idx])
	}
	return raw
}

func randomURLSafeToken(numBytes int) string {
	b := make([]byte, numBytes)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
