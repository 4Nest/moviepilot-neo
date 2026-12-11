package mcp

import (
	"context"
	"fmt"
	"strings"
)

type registeredResource struct {
	uri         string
	name        string
	description string
	mimeType    string
	adminOnly   bool
	handler     func(ctx context.Context, principal *Principal) (string, error)
}

type registeredPrompt struct {
	name        string
	description string
	arguments   []PromptArgument
	adminOnly   bool
	builder     func(args map[string]any) map[string]any
}

func (s *Server) registerAllResourcesAndPrompts() {
	// ==================== 全部 4 个只读资源 ====================
	s.resources = []*registeredResource{
		{
			uri:         "moviepilot://system/status",
			name:        "系统运行状态摘要",
			description: "MoviePilot Neo 版本、订阅数、下载中任务数、启用站点数、整理队列状态",
			mimeType:    "application/json",
			adminOnly:   true,
			handler: func(ctx context.Context, principal *Principal) (string, error) {
				return s.toolSystemStatus(ctx, map[string]any{}, principal)
			},
		},
		{
			uri:         "moviepilot://subscribes/active",
			name:        "运行中订阅摘要",
			description: "全部处于订阅中（R）状态的影视/综艺订阅精简列表，含进度与内容变体策略",
			mimeType:    "application/json",
			adminOnly:   false,
			handler: func(ctx context.Context, principal *Principal) (string, error) {
				return s.toolSubscribeList(ctx, map[string]any{
					"state":   "R",
					"compact": true,
					"limit":   100,
				}, principal)
			},
		},
		{
			uri:         "moviepilot://sites/status",
			name:        "站点配置与限流概览",
			description: "全部站点启用状态、优先级与流控参数（已脱敏，不含 Cookie/Token）",
			mimeType:    "application/json",
			adminOnly:   true,
			handler: func(ctx context.Context, principal *Principal) (string, error) {
				return s.toolSiteList(ctx, map[string]any{"active_only": false}, principal)
			},
		},
		{
			uri:         "moviepilot://logs/errors",
			name:        "近期告警与错误日志",
			description: "最近 30 条 WARNING 及以上级别的结构化系统日志，用于快速排错",
			mimeType:    "application/json",
			adminOnly:   true,
			handler: func(ctx context.Context, principal *Principal) (string, error) {
				return s.toolSystemLogs(ctx, map[string]any{
					"scope": "all",
					"level": "WARNING",
					"limit": 30,
				}, principal)
			},
		},
	}
	s.resourceMap = make(map[string]*registeredResource, len(s.resources))
	for _, r := range s.resources {
		s.resourceMap[r.uri] = r
	}

	// ==================== 全部 3 个提示词模板 ====================
	s.prompts = []*registeredPrompt{
		{
			name:        "diagnose_subscribe",
			description: "排查指定影视/综艺订阅为何未下载、漏集或衍生筛选异常",
			arguments: []PromptArgument{
				{Name: "title", Description: "订阅片名关键词", Required: true},
			},
			adminOnly: false,
			builder:   promptDiagnoseSubscribe,
		},
		{
			name:        "search_and_subscribe",
			description: "按标准流程搜索 TMDB 身份、检查媒体库后创建订阅",
			arguments: []PromptArgument{
				{Name: "title", Description: "作品名称（可带季号）", Required: true},
				{Name: "variants", Description: "可选衍生白名单，如 Plus,Special", Required: false},
			},
			adminOnly: false,
			builder:   promptSearchAndSubscribe,
		},
		{
			name:        "check_transfer_failures",
			description: "排查近期文件整理失败或衍生重命名冲突原因",
			arguments: []PromptArgument{
				{Name: "title", Description: "可选片名过滤关键词", Required: false},
			},
			adminOnly: true,
			builder:   promptCheckTransferFailures,
		},
	}
	s.promptMap = make(map[string]*registeredPrompt, len(s.prompts))
	for _, p := range s.prompts {
		s.promptMap[p.name] = p
	}
}

func promptDiagnoseSubscribe(args map[string]any) map[string]any {
	target := strings.TrimSpace(fmt.Sprint(args["title"]))
	if target == "" || target == "<nil>" {
		target = "目标剧集/综艺"
	}
	return map[string]any{
		"description": "系统排查订阅未下载、漏集或误下衍生资源的根因",
		"messages": []map[string]any{
			{
				"role": "user",
				"content": map[string]any{
					"type": "text",
					"text": fmt.Sprintf(
						"请帮我排查 MoviePilot 订阅「%s」的运行状态与异常原因：\n"+
							"1. 先调用 subscribe.list(compact=true, keyword=...) 确认订阅 ID、状态、start_episode/lack_episode、include_variants 与 include_variant_types 配置；\n"+
							"2. 调用 media.exists 检查媒体库实际入库集数；\n"+
							"3. 调用 torrent.search 对比当前站点可搜到的正片与衍生资源（注意 content_variant 字段）；\n"+
							"4. 调用 system.logs(scope='subscribe', subscribe_id=...) 查看最近订阅日志，汇总根因与修复建议。",
						target,
					),
				},
			},
		},
	}
}

func promptSearchAndSubscribe(args map[string]any) map[string]any {
	title := strings.TrimSpace(fmt.Sprint(args["title"]))
	if title == "" || title == "<nil>" {
		title = "目标影视作品"
	}
	variants := ""
	if v, ok := args["variants"]; ok && v != nil {
		variants = strings.TrimSpace(fmt.Sprint(v))
	}
	hint := "（如为综艺请先向我确认是否需要开启 include_variants 及指定衍生类型白名单）"
	if variants != "" {
		hint = fmt.Sprintf("，并开启衍生内容（白名单：%s）", variants)
	}
	return map[string]any{
		"description": "先识别并检查媒体库库存，再创建规范的 MoviePilot 订阅",
		"messages": []map[string]any{
			{
				"role": "user",
				"content": map[string]any{
					"type": "text",
					"text": fmt.Sprintf(
						"我想在 MoviePilot 中订阅「%s」%s：\n"+
							"1. 先调用 media.search 精确获取 TMDB ID、年份、类型与季号；\n"+
							"2. 调用 media.exists 确认媒体库是否已有部分集数；\n"+
							"3. 确认无误后调用 subscribe.add 创建订阅并返回订阅 ID 与策略摘要。",
						title, hint,
					),
				},
			},
		},
	}
}

func promptCheckTransferFailures(args map[string]any) map[string]any {
	kw := ""
	if v, ok := args["title"]; ok && v != nil {
		kw = strings.TrimSpace(fmt.Sprint(v))
	}
	scopeDesc := "最近的"
	if kw != "" {
		scopeDesc = fmt.Sprintf("关于「%s」的", kw)
	}
	return map[string]any{
		"description": "排查文件整理失败、重命名冲突或衍生覆写拦截原因",
		"messages": []map[string]any{
			{
				"role": "user",
				"content": map[string]any{
					"type": "text",
					"text": fmt.Sprintf(
						"请排查 MoviePilot %s整理失败记录：\n"+
							"1. 调用 transfer.history(status=false) 获取失败记录与 errmsg；\n"+
							"2. 对失败源文件调用 transfer.preview 检查识别结果、content_variant 与目标路径；\n"+
							"3. 调用 system.logs(scope='transfer', level='WARNING') 核对详细上下文，给出具体处理方案。",
						scopeDesc,
					),
				},
			},
		},
	}
}
