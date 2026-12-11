package notify

import (
	"errors"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strings"

	"github.com/flosch/pongo2/v6"
)

const (
	maxTemplateInputBytes  = 16 * 1024
	maxTemplateOutputBytes = 64 * 1024
	maxTemplateNestDepth   = 6
)

var (
	// ErrTemplateTooLarge 表示输入模板源码超出安全长度限制。
	ErrTemplateTooLarge = errors.New("通知模板源码超过安全长度上限")
	// ErrTemplateOutputTooLarge 表示渲染后的输出超过安全长度限制。
	ErrTemplateOutputTooLarge = errors.New("通知模板渲染结果超过安全长度上限")
	// ErrTemplateFileAccessDenied 表示沙箱严禁模板读取本地文件或包含外部模板。
	ErrTemplateFileAccessDenied = errors.New("沙箱禁止模板访问文件系统或加载外部模板")
	// ErrBuiltinTemplateNotFound 表示请求的内置模板不存在。
	ErrBuiltinTemplateNotFound = errors.New("内置通知模板不存在")
)

// denyAllTemplateLoader 严禁 pongo2 沙箱执行任何外部模板或文件系统访问。
type denyAllTemplateLoader struct{}

func (denyAllTemplateLoader) Abs(_, _ string) string {
	return ""
}

func (denyAllTemplateLoader) Get(_ string) (io.Reader, error) {
	return nil, ErrTemplateFileAccessDenied
}

// BuiltinTemplate 描述一条预置默认通知模板。
type BuiltinTemplate struct {
	Name        string `json:"name"`
	Label       string `json:"label"`
	TitleTpl    string `json:"title_template"`
	BodyTpl     string `json:"body_template"`
	Description string `json:"description"`
}

// TemplatePreviewResult 表示模板实时预览输出结果。
type TemplatePreviewResult struct {
	Title    string `json:"title"`
	Body     string `json:"body"`
	RichHTML string `json:"rich_html"`
}

// TemplateSandbox 基于受限 pongo2 引擎实现零文件访问、零方法逃逸的通知模板安全沙箱。
type TemplateSandbox struct {
	set       *pongo2.TemplateSet
	builtins  map[string]BuiltinTemplate
	maxInput  int
	maxOutput int
}

// NewTemplateSandbox 创建通知模板安全沙箱并预装默认通知模板。
func NewTemplateSandbox() *TemplateSandbox {
	set := pongo2.NewSet("notify-sandbox", denyAllTemplateLoader{})
	// 禁用一切文件加载、继承、导入和递归宏标签，彻底消除任意文件读取与宏炸弹
	for _, banned := range []string{"include", "extends", "ssi", "import", "from", "macro"} {
		_ = set.BanTag(banned)
	}

	builtins := map[string]BuiltinTemplate{
		"download_start": {
			Name:        "download_start",
			Label:       "开始下载",
			TitleTpl:    "{{ title }}{% if season_episode %} {{ season_episode }}{% endif %} 开始下载",
			BodyTpl:     "站点：{{ site }}\n大小：{{ size }}\n质量：{{ quality }}\n种子：{{ torrent_name }}\n{% if description %}描述：{{ description }}\n{% endif %}时间：{{ time }}",
			Description: "资源提交到下载器时发送",
		},
		"transfer_complete": {
			Name:        "transfer_complete",
			Label:       "整理入库",
			TitleTpl:    "{{ title }}{% if year %} ({{ year }}){% endif %}{% if season_episode %} {{ season_episode }}{% endif %} 已入库",
			BodyTpl:     "评分：{{ vote_average }}\n类型：{{ type }}\n质量：{{ quality }}\n大小：{{ size }}\n{% if overview %}简介：{{ overview }}\n{% endif %}时间：{{ time }}",
			Description: "媒体文件整理刮削入库完成后发送",
		},
		"subscribe_added": {
			Name:        "subscribe_added",
			Label:       "添加订阅",
			TitleTpl:    "{{ title }}{% if year %} ({{ year }}){% endif %} 已添加订阅",
			BodyTpl:     "类型：{{ type }}\n评分：{{ vote_average }}\n来自用户：{{ username }}\n{% if overview %}简介：{{ overview }}\n{% endif %}时间：{{ time }}",
			Description: "新增影视订阅时发送",
		},
		"subscribe_complete": {
			Name:        "subscribe_complete",
			Label:       "订阅完成",
			TitleTpl:    "{{ title }}{% if season_episode %} {{ season_episode }}{% endif %} 已完成订阅",
			BodyTpl:     "评分：{{ vote_average }}\n总集数：{{ total_episode }}\n来自用户：{{ username }}\n时间：{{ time }}",
			Description: "订阅全部集数下载整理完成后发送",
		},
		"system_error": {
			Name:        "system_error",
			Label:       "系统告警",
			TitleTpl:    "{{ title|default:'系统异常告警' }}",
			BodyTpl:     "模块：{{ module|default:'system' }}\n原因：{{ reason }}\n时间：{{ time }}",
			Description: "任务异常或风控熔断时发送",
		},
	}

	return &TemplateSandbox{
		set:       set,
		builtins:  builtins,
		maxInput:  maxTemplateInputBytes,
		maxOutput: maxTemplateOutputBytes,
	}
}

// ListBuiltins 返回全部预置默认通知模板列表（按名称排序）。
func (s *TemplateSandbox) ListBuiltins() []BuiltinTemplate {
	names := make([]string, 0, len(s.builtins))
	for k := range s.builtins {
		names = append(names, k)
	}
	sort.Strings(names)
	out := make([]BuiltinTemplate, 0, len(names))
	for _, k := range names {
		out = append(out, s.builtins[k])
	}
	return out
}

// Render 在严格沙箱内渲染单个模板字符串（自动净化上下文变量为纯数据，禁止文件加载与方法逃逸）。
func (s *TemplateSandbox) Render(templateText string, vars map[string]any) (string, error) {
	if len(templateText) > s.maxInput {
		return "", ErrTemplateTooLarge
	}
	wrapped := "{% autoescape off %}" + templateText + "{% endautoescape %}"
	tpl, err := s.set.FromString(wrapped)
	if err != nil {
		return "", fmt.Errorf("模板语法或安全策略校验失败: %w", err)
	}
	safeCtx := sanitizeContextMap(vars, 0)
	out, err := tpl.Execute(pongo2.Context(safeCtx))
	if err != nil {
		return "", fmt.Errorf("模板渲染失败: %w", err)
	}
	if len(out) > s.maxOutput {
		return "", ErrTemplateOutputTooLarge
	}
	return strings.TrimSpace(out), nil
}

// RenderBuiltin 按内置模板名渲染标题与正文。
func (s *TemplateSandbox) RenderBuiltin(name string, vars map[string]any) (title string, body string, err error) {
	tpl, ok := s.builtins[strings.TrimSpace(name)]
	if !ok {
		return "", "", fmt.Errorf("%w: %s", ErrBuiltinTemplateNotFound, name)
	}
	title, err = s.Render(tpl.TitleTpl, vars)
	if err != nil {
		return "", "", err
	}
	body, err = s.Render(tpl.BodyTpl, vars)
	if err != nil {
		return "", "", err
	}
	return title, body, nil
}

// DefaultPreviewSampleVars 返回用于模板编辑器实时预览的安全样例变量。
func DefaultPreviewSampleVars() map[string]any {
	return map[string]any{
		"title":          "葬送的芙莉莲",
		"year":           "2023",
		"type":           "电视剧",
		"season_episode": "S01E01",
		"total_episode":  28,
		"vote_average":   "9.5",
		"site":           "示例站点",
		"size":           "2.45 GB",
		"quality":        "WEB-DL 2160p H.265",
		"torrent_name":   "Sousou.no.Frieren.S01E01.2160p.WEB-DL.H.265-DEMO.mkv",
		"description":    "第 01 话 冒险的终点 简繁内封字幕",
		"overview":       "打倒魔王的勇者一行凯旋归来，长寿的精灵魔法使踏上重新认识人类之旅。",
		"username":       "admin",
		"module":         "subscribe",
		"reason":         "暂无异常",
		"time":           "2026-12-09 20:00:00",
	}
}

// Preview 结合样例变量实时渲染标题、正文与对应的 Telegram Rich HTML 卡片（绝不含 <blockquote>）。
func (s *TemplateSandbox) Preview(titleTpl, bodyTpl string, customVars map[string]any) (*TemplatePreviewResult, error) {
	merged := DefaultPreviewSampleVars()
	for k, v := range customVars {
		merged[k] = v
	}
	title, err := s.Render(titleTpl, merged)
	if err != nil {
		return nil, err
	}
	body, err := s.Render(bodyTpl, merged)
	if err != nil {
		return nil, err
	}
	richHTML := BuildRichHTMLCard(title, body, RichRenderOptions{})
	return &TemplatePreviewResult{
		Title:    title,
		Body:     body,
		RichHTML: richHTML,
	}, nil
}

// sanitizeContextMap 递归将任意外部上下文净化为纯数据标量/切片/映射，
// 彻底剥离结构体方法、函数闭包与系统句柄，防止模板通过反射调用任意 Go 方法。
func sanitizeContextMap(vars map[string]any, depth int) map[string]any {
	if len(vars) == 0 || depth > maxTemplateNestDepth {
		return map[string]any{}
	}
	out := make(map[string]any, len(vars))
	for k, v := range vars {
		cleanKey := strings.TrimSpace(k)
		if cleanKey == "" || strings.HasPrefix(cleanKey, "_") {
			continue
		}
		if sv, ok := sanitizeValue(v, depth+1); ok {
			out[cleanKey] = sv
		}
	}
	return out
}

func sanitizeValue(v any, depth int) (any, bool) {
	if v == nil || depth > maxTemplateNestDepth {
		return nil, false
	}
	switch x := v.(type) {
	case string, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return x, true
	case map[string]any:
		return sanitizeContextMap(x, depth), true
	case map[string]string:
		m := make(map[string]any, len(x))
		for k, val := range x {
			m[k] = val
		}
		return m, true
	case []string:
		arr := make([]any, len(x))
		for i, item := range x {
			arr[i] = item
		}
		return arr, true
	case []any:
		arr := make([]any, 0, len(x))
		for _, item := range x {
			if sv, ok := sanitizeValue(item, depth+1); ok {
				arr = append(arr, sv)
			}
		}
		return arr, true
	default:
		// 函数、通道、接口句柄与带方法结构体一律禁止直接暴露给模板引擎
		rv := reflect.ValueOf(v)
		switch rv.Kind() {
		case reflect.String:
			return rv.String(), true
		case reflect.Bool:
			return rv.Bool(), true
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			return rv.Int(), true
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			return rv.Uint(), true
		case reflect.Float32, reflect.Float64:
			return rv.Float(), true
		default:
			return nil, false
		}
	}
}
