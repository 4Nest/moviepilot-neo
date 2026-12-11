package api

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/strm"
)

const U115StrmConfigKey = "U115StrmConfig"

// StrmRuntimeConfig 聚合全局 U115StrmConfig 与自动继承自 Directories 的 115 目录同步映射。
type StrmRuntimeConfig struct {
	StrmOutputDir        string             `json:"strm_output_dir"`
	StrmURLTemplate      string             `json:"strm_url_template"`
	EffectiveRedirectURL string             `json:"effective_redirect_url"`
	StrmFollowSubtitles  bool               `json:"strm_follow_subtitles"`
	BDMVMainStreamStrm   bool               `json:"bdmv_main_stream_strm"`
	LifeEventIntervalSec int                `json:"lifeevent_interval_sec"`
	Audit12LibsCron      string             `json:"audit_12libs_cron"`
	StagingPrefixes      []string           `json:"staging_prefixes"`
	CustomMappings       []strm.SyncMapping `json:"custom_mappings"`
	EffectiveMappings    []strm.SyncMapping `json:"effective_mappings"`
}

// DefaultStagingPrefixes 定义严禁生成 STRM 的 115 中转目录前缀。
var DefaultStagingPrefixes = []string{"/BT", "/AnimeBT", "/Offline", "/云下载"}

// LoadStrmRuntimeConfig 从数据库动态组装统一 STRM 配置，并自动同步「目录设置 Directories」中目标存储为 115 的目录规则。
func LoadStrmRuntimeConfig(ctx context.Context, database *db.DB, defaultStrmRoot, fallbackRedirectBaseURL string) StrmRuntimeConfig {
	cfg := StrmRuntimeConfig{
		StrmOutputDir:        strings.TrimSpace(defaultStrmRoot),
		StrmFollowSubtitles:  true,
		BDMVMainStreamStrm:   false,
		LifeEventIntervalSec: 120,
		Audit12LibsCron:      "0 4 * * *",
		StagingPrefixes:      append([]string(nil), DefaultStagingPrefixes...),
	}
	if cfg.StrmOutputDir == "" {
		cfg.StrmOutputDir = "/media/strm"
	}

	var rawMap map[string]any
	if database != nil {
		if raw, ok, err := database.GetConfig(ctx, U115StrmConfigKey); err == nil && ok && raw != nil {
			if m, ok := raw.(map[string]any); ok {
				rawMap = m
			} else if b, merr := json.Marshal(raw); merr == nil {
				_ = json.Unmarshal(b, &rawMap)
			}
		}
	}
	if rawMap != nil {
		if s := firstNonEmptyMapStr(rawMap, "strm_output_dir", "dir_strm_output"); s != "" {
			cfg.StrmOutputDir = s
		}
		if s := firstNonEmptyMapStr(rawMap, "strm_url_template", "dir_strm_template"); s != "" {
			cfg.StrmURLTemplate = s
		}
		if v, exists := rawMap["strm_follow_subtitles"]; exists {
			if b, ok := coerceFlexBool(v); ok {
				cfg.StrmFollowSubtitles = b
			}
		}
		if v, exists := rawMap["bdmv_main_stream_strm"]; exists {
			if b, ok := coerceFlexBool(v); ok {
				cfg.BDMVMainStreamStrm = b
			}
		}
		if n := toIntAnyLocal(rawMap["lifeevent_interval_sec"]); n >= 30 {
			cfg.LifeEventIntervalSec = n
		}
		if s := firstNonEmptyMapStr(rawMap, "audit_12libs_cron"); s != "" {
			cfg.Audit12LibsCron = s
		}
		if sp := parseStringSliceAny(rawMap["staging_prefixes"]); len(sp) > 0 {
			cfg.StagingPrefixes = sp
		}
		if cmRaw, exists := rawMap["custom_mappings"]; exists && cmRaw != nil {
			if b, merr := json.Marshal(cmRaw); merr == nil {
				var custom []strm.SyncMapping
				if json.Unmarshal(b, &custom) == nil {
					for i := range custom {
						custom[i].Source = "custom"
						if strings.TrimSpace(custom[i].StorageSlug) == "" {
							custom[i].StorageSlug = "u115"
						}
						custom[i].CloudDir = normalizeCloudDir(custom[i].CloudDir)
						if strings.TrimSpace(custom[i].StrmDir) == "" {
							custom[i].StrmDir = DeriveMirrorStrmDir(cfg.StrmOutputDir, "/media", custom[i].CloudDir)
						}
						if strings.TrimSpace(custom[i].ID) == "" {
							custom[i].ID = fmt.Sprintf("custom-%d", i+1)
						}
						if strings.TrimSpace(custom[i].Name) == "" {
							custom[i].Name = custom[i].CloudDir
						}
					}
					cfg.CustomMappings = custom
				}
			}
		}
	}

	// 计算完整可达 HTTP RedirectBaseURL（优先用户填写的完整 URL 前缀 / MP_PUBLIC_URL / 运行时监听地址）
	cfg.EffectiveRedirectURL = ResolveEffectiveRedirectBaseURL(ctx, database, cfg.StrmURLTemplate, fallbackRedirectBaseURL)

	// 自动同步「目录设置 Directories」中目标存储为 115 的目录规则
	dirMappings := extract115MappingsFromDirectories(ctx, database, cfg.StrmOutputDir)

	// 合并目录继承映射 + 用户自定义补充映射（同 CloudDir 以用户自定义为准去重）
	seenCloud := make(map[string]bool)
	effective := make([]strm.SyncMapping, 0, len(dirMappings)+len(cfg.CustomMappings))
	for _, cm := range cfg.CustomMappings {
		if cm.CloudDir == "" {
			continue
		}
		seenCloud[strings.ToLower(cm.CloudDir)] = true
		effective = append(effective, cm)
	}
	for _, dm := range dirMappings {
		if dm.CloudDir == "" {
			continue
		}
		key := strings.ToLower(dm.CloudDir)
		if seenCloud[key] {
			continue
		}
		seenCloud[key] = true
		effective = append(effective, dm)
	}
	// 若目录设置和自定义均未配置任何 115 目录，提供默认 /media -> StrmOutputDir 兜底映射
	if len(effective) == 0 {
		effective = append(effective, strm.SyncMapping{
			ID:          "default-media",
			Name:        "默认 115 媒体库",
			Source:      "directory",
			StorageSlug: "u115",
			CloudDir:    "/media",
			StrmDir:     cfg.StrmOutputDir,
			Enabled:     true,
			AutoSync:    true,
		})
	}
	cfg.EffectiveMappings = effective
	return cfg
}

// ResolveEffectiveRedirectBaseURL 推导完整可达 HTTP 重定向基址，确保写入 .strm 的地址可被 Emby/Infuse/Kodi 直接播放。
func ResolveEffectiveRedirectBaseURL(ctx context.Context, database *db.DB, urlTemplate, fallbackBase string) string {
	tpl := strings.TrimSpace(urlTemplate)
	if tpl != "" && !strings.Contains(tpl, "{{") {
		low := strings.ToLower(tpl)
		if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
			return strings.TrimRight(tpl, "/")
		}
	}
	if database != nil {
		for _, k := range []string{"Env:MP_PUBLIC_URL", "MP_PUBLIC_URL", "Env:PUBLIC_URL", "PUBLIC_URL"} {
			if raw, ok, err := database.GetConfig(ctx, k); err == nil && ok && raw != nil {
				if s, isStr := raw.(string); isStr {
					s = strings.TrimRight(strings.TrimSpace(s), "/")
					low := strings.ToLower(s)
					if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
						if strings.HasSuffix(low, "/redirect") {
							return s
						}
						return s + "/redirect"
					}
				}
			}
		}
	}
	fb := strings.TrimRight(strings.TrimSpace(fallbackBase), "/")
	if fb != "" {
		if strings.HasSuffix(strings.ToLower(fb), "/redirect") {
			return fb
		}
		return fb + "/redirect"
	}
	return "http://127.0.0.1:3801/redirect"
}

// DeriveMirrorStrmDir 根据全局 STRM 根目录和云盘目录自动推导镜像本地 STRM 目录。
func DeriveMirrorStrmDir(globalStrmRoot, baseCloudRoot, cloudDir string) string {
	strmRoot := strings.TrimSpace(globalStrmRoot)
	if strmRoot == "" {
		strmRoot = "/media/strm"
	}
	normCloud := normalizeCloudDir(cloudDir)
	normBase := normalizeCloudDir(baseCloudRoot)
	if normCloud == "/" || normCloud == normBase {
		return filepath.Clean(strmRoot)
	}
	sub := strings.TrimLeft(normCloud, "/")
	if normBase != "/" && strings.HasPrefix(normCloud, normBase+"/") {
		sub = strings.TrimLeft(strings.TrimPrefix(normCloud, normBase), "/")
	}
	if sub == "" {
		return filepath.Clean(strmRoot)
	}
	return filepath.Join(filepath.Clean(strmRoot), filepath.FromSlash(sub))
}

func extract115MappingsFromDirectories(ctx context.Context, database *db.DB, globalStrmRoot string) []strm.SyncMapping {
	if database == nil {
		return nil
	}
	raw, ok, err := database.GetConfig(ctx, "Directories")
	if err != nil || !ok || raw == nil {
		return nil
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]strm.SyncMapping, 0, len(arr))
	for idx, it := range arr {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		libStorage := strings.ToLower(strings.TrimSpace(firstNonEmptyMapStr(m, "library_storage", "dir_dest_storage")))
		if libStorage != "u115" && libStorage != "115" {
			continue
		}
		cloudDir := normalizeCloudDir(firstNonEmptyMapStr(m, "library_path", "dir_dest_path"))
		if cloudDir == "" {
			continue
		}
		dirName := firstNonEmptyMapStr(m, "name", "media_category", "media_type")
		if dirName == "" {
			dirName = cloudDir
		}
		explicitStrmDir := firstNonEmptyMapStr(m, "strm_dir", "strm_path")
		if explicitStrmDir == "" {
			explicitStrmDir = DeriveMirrorStrmDir(globalStrmRoot, "/media", cloudDir)
		}
		enabled := true
		if v, exists := m["enabled"]; exists {
			if b, ok := coerceFlexBool(v); ok {
				enabled = b
			}
		}
		out = append(out, strm.SyncMapping{
			ID:            fmt.Sprintf("dir-%d", idx+1),
			Name:          dirName,
			Source:        "directory",
			StorageSlug:   "u115",
			CloudDir:      cloudDir,
			StrmDir:       explicitStrmDir,
			Enabled:       enabled,
			AutoSync:      true,
			DirectoryName: dirName,
		})
	}
	return out
}

// ResolveStrmPathForCloud 根据统一映射表推导云盘文件路径对应的本地 .strm 物理路径，无命中时回退至默认 PathProjector。
func ResolveStrmPathForCloud(cloudPath string, rel domain.MediaRelPath, cfg StrmRuntimeConfig, fallbackProj domain.PathProjector) string {
	if p, _, _, ok := strm.MatchMappingForCloudPath(cloudPath, cfg.EffectiveMappings, fallbackProj); ok && p != "" {
		return p
	}
	return fallbackProj.StrmPath(rel)
}

func normalizeCloudDir(raw string) string {
	s := strings.TrimSpace(strings.ReplaceAll(raw, `\`, "/"))
	if s == "" {
		return ""
	}
	return path.Clean("/" + strings.TrimLeft(s, "/"))
}

func firstNonEmptyMapStr(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, exists := m[k]; exists && v != nil {
			if s, ok := v.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					return trimmed
				}
			}
		}
	}
	return ""
}

func toIntAnyLocal(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case json.Number:
		n, _ := x.Int64()
		return int(n)
	}
	return 0
}

func parseStringSliceAny(v any) []string {
	switch x := v.(type) {
	case []string:
		var out []string
		for _, s := range x {
			if t := strings.TrimSpace(s); t != "" {
				out = append(out, t)
			}
		}
		return out
	case []any:
		var out []string
		for _, it := range x {
			if s, ok := it.(string); ok {
				if t := strings.TrimSpace(s); t != "" {
					out = append(out, t)
				}
			}
		}
		return out
	case string:
		var out []string
		for _, part := range strings.Split(x, ",") {
			if t := strings.TrimSpace(part); t != "" {
				out = append(out, t)
			}
		}
		return out
	}
	return nil
}
