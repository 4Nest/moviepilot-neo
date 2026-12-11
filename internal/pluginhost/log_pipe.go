package pluginhost

import (
	"bufio"
	"encoding/json"
	"io"
	"regexp"
	"strings"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

// 敏感字段正则脱敏表（对齐 NeoLog v2 深度脱敏规范，严禁凭据明文入日志）。
var sensitivePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._~+/=-]{6,}`),
	regexp.MustCompile(`(?i)((?:api_?key|passkey|token|password|new_password|secret|x-emby-token|x-plugin-token|cookie|uid|seid|sign|k)\s*[:=]\s*["']?)[^\s"',;&}]+`),
}

// SanitizeLogText 对插件输出文本执行敏感凭据脱敏。
func SanitizeLogText(text string) string {
	out := text
	for _, re := range sensitivePatterns {
		out = re.ReplaceAllString(out, `${1}***`)
	}
	return out
}

func sanitizeFields(fields map[string]any) map[string]any {
	if len(fields) == 0 {
		return nil
	}
	out := make(map[string]any, len(fields))
	for k, v := range fields {
		lk := strings.ToLower(k)
		if strings.Contains(lk, "password") ||
			strings.Contains(lk, "token") ||
			strings.Contains(lk, "cookie") ||
			strings.Contains(lk, "secret") ||
			strings.Contains(lk, "apikey") ||
			strings.Contains(lk, "api_key") ||
			strings.Contains(lk, "passkey") {
			out[k] = "***"
			continue
		}
		if s, ok := v.(string); ok {
			out[k] = SanitizeLogText(s)
		} else {
			out[k] = v
		}
	}
	return out
}

// pipePluginOutput 持续读取子进程 stdout / stderr 并结构化汇入 NeoLog v2 专属板块 plugin:<id>。
func pipePluginOutput(pluginID string, streamName string, defaultLevel string, r io.Reader, sink LogSink) {
	if r == nil {
		return
	}
	scope := "plugin:" + pluginID
	scanner := bufio.NewScanner(r)
	// 支持最大 256KB 单行日志，避免长错误栈截断
	scanner.Buffer(make([]byte, 4096), 256*1024)
	for scanner.Scan() {
		raw := strings.TrimSpace(scanner.Text())
		if raw == "" {
			continue
		}
		if sink == nil {
			continue
		}
		// 优先尝试解析 pluginsdk 结构化 JSONL 行
		if strings.HasPrefix(raw, "{") && strings.HasSuffix(raw, "}") {
			var line pluginsdk.PluginLogLine
			if err := json.Unmarshal([]byte(raw), &line); err == nil && line.Msg != "" {
				lvl := strings.ToUpper(strings.TrimSpace(line.Level))
				if lvl == "" {
					lvl = defaultLevel
				}
				fields := sanitizeFields(line.Fields)
				if fields == nil {
					fields = map[string]any{}
				}
				fields["stream"] = streamName
				fields["plugin_id"] = pluginID
				sink.WritePluginLog(scope, lvl, SanitizeLogText(line.Msg), fields)
				continue
			}
		}
		sink.WritePluginLog(scope, defaultLevel, SanitizeLogText(raw), map[string]any{
			"stream":    streamName,
			"plugin_id": pluginID,
		})
	}
}
