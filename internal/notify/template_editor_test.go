package notify

import (
	"strings"
	"testing"
)

func TestPythonTemplateDictParseSplitMergeRoundTrip(t *testing.T) {
	// 1. 解析多行隐式拼接 Python 字典字面量（含转义 \n 和 \'）
	raw := `{
    'title': '{{ title_year }}'
             '{% if season_fmt %} {{ season_fmt }}{% endif %} 已入库',
    'text': '{% if site_name %}站点：{{ site_name }}{% endif %}'
            '{% if site_name and size %}\n{% endif %}'
            '{% if size %}大小：{{ size }}{% endif %}'
}`
	plain, rich := SplitNotificationTemplateParts(raw)
	if plain != strings.TrimSpace(raw) || rich != "" {
		t.Fatalf("无 telegram_rich_html 时应原样保留 plainTemplate: plain=%q rich=%q", plain, rich)
	}

	// 2. 合并 Rich HTML 后再无损拆回
	customRich := "<p><b>{{ title_year | e }}</b></p>\n<table striped compact><tr><td>站点</td><td>{{ site_name | e }}</td></tr></table>"
	merged, err := MergeNotificationTemplateParts(plain, customRich, true)
	if err != nil {
		t.Fatalf("MergeNotificationTemplateParts 失败: %v", err)
	}
	if !strings.Contains(merged, "'telegram_rich_html':") {
		t.Fatalf("合并后应包含 telegram_rich_html 字段: %s", merged)
	}
	plain2, rich2 := SplitNotificationTemplateParts(merged)
	if rich2 != customRich {
		t.Fatalf("拆回 rich_html 不一致:\ngot:  %q\nwant: %q", rich2, customRich)
	}
	if strings.Contains(plain2, "telegram_rich_html") {
		t.Fatalf("拆回 plain_template 不应包含 telegram_rich_html: %s", plain2)
	}

	// 3. 置空 Rich HTML 后应移除内嵌 telegram_rich_html
	cleaned, err := MergeNotificationTemplateParts(merged, "", true)
	if err != nil {
		t.Fatalf("清空 Rich HTML 合并失败: %v", err)
	}
	if strings.Contains(cleaned, "telegram_rich_html") {
		t.Fatalf("清空 rich_html 后应移除 telegram_rich_html: %s", cleaned)
	}

	// 4. 兼容 JSON 与新版前端对象格式 {title_template, text_template}
	objPlain, objRich := SplitNotificationTemplateParts(map[string]any{
		"title_template": "{{ title_year }} 开始下载",
		"text_template":  "站点：{{ site_name }}",
	})
	if !strings.Contains(objPlain, "'title': '{{ title_year }} 开始下载'") || objRich != "" {
		t.Fatalf("兼容对象拆分异常: plain=%q rich=%q", objPlain, objRich)
	}
}

func TestJinjaSandboxRenderingAndSecurityAudit(t *testing.T) {
	ctx := map[string]any{
		"title_year": "示例电影 (2024)",
		"site_name":  "示例站点",
		"page_url":   "https://example.com/sample/movie?a=1&b=2",
		"empty_val":  "",
		"score":      8.5,
		"unsafe":     "<script>alert(1)</script>",
	}

	// 1. 验证空白控制、or、is string、.startswith((...))、| e、default、注释
	tpl := `{# 注释不输出 #}
{%- if page_url is string and page_url.startswith(("http://", "https://")) -%}
<a href="{{ page_url | e }}">{{ title_year | e }}</a>
{%- else -%}
<code>{{ (empty_val or '-') | e }}</code>
{%- endif -%}
|{{ missing_var | default("缺省值") }}|{{ unsafe | escape }}`
	out, err := RenderJinjaTemplate(tpl, ctx)
	if err != nil {
		t.Fatalf("RenderJinjaTemplate 失败: %v", err)
	}
	want := `<a href="https://example.com/sample/movie?a=1&amp;b=2">示例电影 (2024)</a>|缺省值|&lt;script&gt;alert(1)&lt;/script&gt;`
	if out != want {
		t.Fatalf("渲染结果不匹配:\ngot:  %q\nwant: %q", out, want)
	}

	// 2. 验证安全审计拦截危险语法、危险变量、双下划线属性及精准行号
	attacks := []struct {
		name     string
		tpl      string
		wantLine int
	}{
		{"include", "line1\n{% include '/etc/passwd' %}", 2},
		{"extends", "{% extends 'base.html' %}", 1},
		{"import", "{% import 'x' as y %}", 1},
		{"macro", "ok\nok2\n{% macro boom() %}x{% endmacro %}", 3},
		{"eval", "{{ eval('1+1') }}", 1},
		{"dunder_attr", "ok\n{{ title_year.__class__ }}", 2},
		{"config_name", "{{ config }}", 1},
		{"open_call", "{{ open('/etc/passwd') }}", 1},
		{"mul_bomb", "{{ 'A' * 99999 }}", 1},
	}
	for _, tc := range attacks {
		diags := AuditJinjaTemplate(tc.tpl)
		if len(diags) == 0 {
			t.Errorf("安全审计应拦截 %s (%s)", tc.name, tc.tpl)
			continue
		}
		if diags[0].Line != tc.wantLine {
			t.Errorf("%s 报错行号期望 %d，实际 %d (%s)", tc.name, tc.wantLine, diags[0].Line, diags[0].Message)
		}
	}

	// 3. 超过 32KB 长度限制报错
	tooLong := strings.Repeat("a", TemplateMaxLength+10)
	if diags := AuditJinjaTemplate(tooLong); len(diags) == 0 {
		t.Fatalf("超过 32KB 模板应被拦截")
	}
}

func TestValidateTelegramRichHTMLRules(t *testing.T) {
	// 1. 合法卡片 + h1 / blockquote 生成 warnings（不阻断）
	htmlWarn := "<h1>标题</h1>\n<blockquote>提示</blockquote>\n<p><a href=\"https://example.com\">链接</a></p>"
	errs, warns := ValidateTelegramRichHTML(htmlWarn, false, true)
	if len(errs) != 0 {
		t.Fatalf("合法标签不应报 Error: %+v", errs)
	}
	if len(warns) < 2 {
		t.Fatalf("期望 <h1> 与 <blockquote> 均产生 Warning，实际=%+v", warns)
	}

	// 2. 非法标签、未闭合标签、td 内嵌块级、非法 href 协议、超 32KB
	badCases := []struct {
		name     string
		html     string
		wantSub  string
		wantLine int
	}{
		{"unknown_tag", "<p>ok</p>\n<div>bad</div>", "不支持的 Telegram Rich HTML 标签", 2},
		{"unclosed", "<p><b>未闭合</p>", "闭合错位", 1},
		{"block_in_td", "<table><tr><td>\n<p>禁止块级</p>\n</td></tr></table>", "不允许嵌套块级标签", 2},
		{"bad_href", `<a href="javascript:alert(1)">点我</a>`, "href 协议不受支持", 1},
		{"void_end_tag", "<br></br>", "自闭合标签", 1},
	}
	for _, tc := range badCases {
		errs, _ := ValidateTelegramRichHTML(tc.html, false, true)
		if len(errs) == 0 {
			t.Errorf("%s 期望报错，实际无错", tc.name)
			continue
		}
		found := false
		for _, e := range errs {
			if strings.Contains(e.Message, tc.wantSub) && e.Line == tc.wantLine {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("%s 未命中期望错误(%q line=%d)，实际=%+v", tc.name, tc.wantSub, tc.wantLine, errs)
		}
	}

	// 3. 超 32768 字符上限报错
	huge := "<p>" + strings.Repeat("字", TelegramRichHTMLMaxChars) + "</p>"
	errs, _ = ValidateTelegramRichHTML(huge, false, true)
	if len(errs) == 0 {
		t.Fatalf("超出 32768 字符应报错")
	}
}

func TestTranspileAndValidateAllDefaultTemplates(t *testing.T) {
	for _, tplType := range []string{
		TemplateTypeDownloadAdded,
		TemplateTypeOrganizeSuccess,
		TemplateTypeSubscribeAdded,
		TemplateTypeSubscribeComplete,
	} {
		raw := DefaultNotificationTemplate(tplType)
		if raw == "" {
			t.Fatalf("缺少内置默认模板: %s", tplType)
		}
		rich := TranspilePlainTemplateToRichHTML(tplType, raw)
		if rich == "" {
			t.Fatalf("模板 %s 转译结果为空", tplType)
		}
		if strings.Contains(strings.ToLower(rich), "<h1") || strings.Contains(strings.ToLower(rich), "<blockquote") {
			t.Fatalf("转译模板 %s 不应含 h1/blockquote: %s", tplType, rich)
		}
		// 对 downloadAdded 检查外层表格守卫与 page_url 超链接
		if tplType == TemplateTypeDownloadAdded {
			if !strings.Contains(rich, "<table bordered striped compact>") || !strings.Contains(rich, `page_url.startswith(("http://", "https://"))`) {
				t.Fatalf("downloadAdded 转译缺少 4 列表格或种子超链接: %s", rich)
			}
		}

		// 完整双样例校验必须通过且预览脱敏
		res := ValidateNotificationTemplateDraft(tplType, raw, rich, func(mediaKind string) (string, string) {
			if mediaKind == "tv" {
				return "https://image.tmdb.org/t/p/original/tv_bd.jpg", ""
			}
			return "https://image.tmdb.org/t/p/original/mv_bd.jpg", ""
		})
		if !res.Valid {
			t.Fatalf("内置模板 %s 校验未通过: plain=%+v rich=%+v", tplType, res.PlainErrors, res.RichErrors)
		}
		mv := res.Previews["movie"]
		tv := res.Previews["tv"]
		if mv.SampleLabel != "示例电影 (2024)" || tv.SampleLabel != "示例剧集 (2024)" {
			t.Fatalf("样例标签未脱敏: mv=%q tv=%q", mv.SampleLabel, tv.SampleLabel)
		}
		if mv.PlainTitle == "" || tv.PlainTitle == "" || mv.RichHTML == "" || tv.RichHTML == "" {
			t.Fatalf("模板 %s 双样例预览不完整: mv=%+v tv=%+v", tplType, mv, tv)
		}
	}
}
