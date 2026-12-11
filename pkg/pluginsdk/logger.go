package pluginsdk

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sync"
	"time"
)

// PluginLogLine 是插件输出到 stdout 的结构化日志协议，宿主管道会精准解析并汇入 plugin:<id>。
type PluginLogLine struct {
	TS     int64          `json:"ts_ms"`
	Level  string         `json:"level"`
	Msg    string         `json:"msg"`
	Fields map[string]any `json:"fields,omitempty"`
}

// Logger 为插件提供结构化日志输出，自动落入宿主 NeoLog v2 的 plugin:<id> 板块。
type Logger struct {
	mu  sync.Mutex
	out io.Writer
}

// NewLogger 创建写入指定输出流的插件日志器（默认 os.Stdout）。
func NewLogger(out io.Writer) *Logger {
	if out == nil {
		out = os.Stdout
	}
	return &Logger{out: out}
}

var defaultLogger = NewLogger(os.Stdout)

// LogDebug 输出 DEBUG 级别结构化日志。
func LogDebug(msg string, fields ...map[string]any) { defaultLogger.Log("DEBUG", msg, fields...) }

// LogInfo 输出 INFO 级别结构化日志。
func LogInfo(msg string, fields ...map[string]any) { defaultLogger.Log("INFO", msg, fields...) }

// LogWarn 输出 WARN 级别结构化日志。
func LogWarn(msg string, fields ...map[string]any) { defaultLogger.Log("WARN", msg, fields...) }

// LogError 输出 ERROR 级别结构化日志。
func LogError(msg string, fields ...map[string]any) { defaultLogger.Log("ERROR", msg, fields...) }

// Log 写入一条结构化 JSONL 日志。
func (l *Logger) Log(level, msg string, fields ...map[string]any) {
	if l == nil {
		return
	}
	var merged map[string]any
	if len(fields) > 0 {
		merged = make(map[string]any)
		for _, f := range fields {
			for k, v := range f {
				merged[k] = v
			}
		}
	}
	line := PluginLogLine{
		TS:     time.Now().UnixMilli(),
		Level:  level,
		Msg:    msg,
		Fields: merged,
	}
	raw, err := json.Marshal(line)
	if err != nil {
		l.mu.Lock()
		_, _ = fmt.Fprintf(l.out, "[%s] %s\n", level, msg)
		l.mu.Unlock()
		return
	}
	raw = append(raw, '\n')
	l.mu.Lock()
	_, _ = l.out.Write(raw)
	l.mu.Unlock()
}
