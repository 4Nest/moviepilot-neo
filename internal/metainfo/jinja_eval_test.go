package metainfo

import (
	"context"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func TestRenderRenamePath_LegacyNeoComplexJinja2Templates(t *testing.T) {
	// 用户实际 app.env / DB 中存的真实老版 Neo 收藏完整规格电影模板（含历史 \' 转义、{% set %}、三元 if/else、[list]|select|join|replace）
	movieTplWithEscapes := `{{title}}{% if year %} ({{year}}){% endif %}{% if tmdbid %} {tmdb-{{tmdbid}}}{% endif %}/{{title}}{% if year %} ({{year}}){% endif %}{% if tmdbid %} {tmdb-{{tmdbid}}}{% endif %}{% set aud = audioCodec | replace(\'DDP \', \'DDP\') | replace(\'DD+ \', \'DD+\') | replace(\'DD \', \'DD\') | replace(\'EAC3 \', \'EAC3\') | replace(\'AC3 \', \'AC3\') | replace(\'AAC \', \'AAC\') | replace(\'FLAC \', \'FLAC\') | replace(\'TrueHD \', \'TrueHD\') | replace(\'DTS-HD MA \', \'DTS-HD.MA\') | replace(\'DTS-HD.MA \', \'DTS-HD.MA\') | replace(\'DTS \', \'DTS\') | replace(\'LPCM \', \'LPCM\') | replace(\'Opus \', \'Opus\') if audioCodec else \'\' %}{% if videoFormat or webSource or resourceType or videoCodec or videoBit or effect or aud or customization or releaseGroup %} - {% if videoFormat %}[{{videoFormat}}]{% if webSource or resourceType or videoCodec or videoBit or effect or aud or customization %} {% endif %}{% endif %}{{ [webSource, resourceType, videoCodec, videoBit, effect, aud, customization] | select | join(\'.\') | replace(\' \', \'.\') }}{% if releaseGroup %}{% if videoFormat or webSource or resourceType or videoCodec or videoBit or effect or aud or customization %}-{% endif %}{{releaseGroup}}{% endif %}{% endif %}{% if part %}-{{part}}{% endif %}{{fileExt}}`

	pm := ParseTitle("Your Name 2016 2160p UHD BluRay Remux HEVC HDR DTS-HD MA 5.1-Kibo@ADE", "[热门] 你的名字。 / 君の名は。")
	media := &domain.MediaInfo{
		Title:  "你的名字。",
		Year:   "2016",
		TMDBID: 372058,
		Type:   domain.MediaTypeMovie,
	}
	ext := ExtractSafeMediaExt("Your Name 2016 2160p UHD BluRay Remux HEVC HDR DTS-HD MA 5.1-Kibo@ADE")
	if ext != "" {
		t.Fatalf("非合法后缀不应被误判为 fileExt: got %q", ext)
	}
	ctxMap := BuildRenameContext(pm, media, ".mkv")
	rendered, err := RenderRenamePath(movieTplWithEscapes, ctxMap, "")
	if err != nil {
		t.Fatalf("复杂电影 Jinja2 模板渲染失败: %v", err)
	}
	want := "你的名字。 (2016) {tmdb-372058}/你的名字。 (2016) {tmdb-372058} - [2160p] UHD.BluRay.REMUX.HEVC.HDR.DTS-HD.MA5.1-Kibo@ADE.mkv"
	if rendered != want {
		t.Fatalf("电影模板渲染不符:\nwant: %s\ngot:  %s", want, rendered)
	}

	// 真实磁盘带多余点号文件名：Your.Name.2016.2160p.UHD.BluRay.Remux.HEVC.HDR.DTS-HD.MA.5.1.-Kibo@ADE.mkv
	eng := NewEngine(ParseOptions{})
	pmFile, err := eng.Parse(
		context.Background(),
		"Your.Name.2016.2160p.UHD.BluRay.Remux.HEVC.HDR.DTS-HD.MA.5.1.-Kibo@ADE.mkv",
		"",
		[]string{"Your.Name.2016.2160p.UHD.BluRay.Remux.HEVC.HDR.DTS-HD.MA.5.1-Kibo@ADE"},
		true,
	)
	if err != nil {
		t.Fatalf("Parse 真实文件名失败: %v", err)
	}
	ctxFile := BuildRenameContext(pmFile, media, ".mkv")
	renderedFile, err := RenderRenamePath(movieTplWithEscapes, ctxFile, "")
	if err != nil {
		t.Fatalf("真实文件名渲染失败: %v", err)
	}
	if renderedFile != want {
		t.Fatalf("真实带点文件名渲染不符 (audioCodec=%q releaseGroup=%q resourceType=%q):\nwant: %s\ngot:  %s",
			pmFile.AudioEncode, pmFile.ResourceTeam, pmFile.ResourceType, want, renderedFile)
	}

	// 用户实际 TV 收藏完整规格模板（含 (season|string).zfill(2)、('[' ~ variant ~ ']') if (variant|string).isdigit() else variant）
	tvTpl := `{{title}}{% if year %} ({{year}}){% endif %}{% if tmdbid %} {tmdb-{{tmdbid}}}{% endif %}/Season {{(season|string).zfill(2)}}/{{title}} - {{season_episode}}{% set aud = audioCodec | replace('DDP ', 'DDP') | replace('AAC ', 'AAC') if audioCodec else '' %}{% if variant or videoFormat or webSource or resourceType or videoCodec or videoBit or effect or aud or customization or releaseGroup %} - {% if variant %}{{ ('[' ~ variant ~ ']') if (variant|string).isdigit() else variant }}{% if videoFormat or webSource or resourceType or videoCodec or videoBit or effect or aud or customization %} {% endif %}{% endif %}{% if videoFormat %}[{{videoFormat}}]{% if webSource or resourceType or videoCodec or videoBit or effect or aud or customization %} {% endif %}{% endif %}{{ [webSource, resourceType, videoCodec, videoBit, effect, aud, customization] | select | join('.') | replace(' ', '.') }}{% if releaseGroup %}{% if variant or videoFormat or webSource or resourceType or videoCodec or videoBit or effect or aud or customization %}-{% endif %}{{releaseGroup}}{% endif %}{% endif %}{% if part %}-{{part}}{% endif %}{{fileExt}}`

	pmTV := ParseTitle("Natural High S04E20 Pure 2026 2160p TX WEB-DL H265 DDP2.0-ADWeb", "现在就出发 第四季 纯享")
	mediaTV := &domain.MediaInfo{
		Title:  "现在就出发",
		Year:   "2023",
		TMDBID: 231620,
		Type:   domain.MediaTypeTV,
	}
	ctxTV := BuildRenameContext(pmTV, mediaTV, ".mp4")
	renderedTV, err := RenderRenamePath(tvTpl, ctxTV, "")
	if err != nil {
		t.Fatalf("复杂剧集 Jinja2 模板渲染失败: %v", err)
	}
	if !strings.HasPrefix(renderedTV, "现在就出发 (2023) {tmdb-231620}/Season 04/现在就出发 - S04E20 - ") ||
		!strings.Contains(renderedTV, "[2160p]") ||
		!strings.HasSuffix(renderedTV, "-ADWeb.mp4") {
		t.Fatalf("剧集模板渲染异常: %s", renderedTV)
	}
}

func TestRenderJinjaTemplate_SandboxBlocksDangerousTagsAndUnderscoreAttrs(t *testing.T) {
	if _, err := RenderJinjaTemplate(`{% include "/etc/passwd" %}`, nil); err == nil {
		t.Fatalf("include 标签必须被沙盒拦截")
	}
	if _, err := RenderJinjaTemplate(`{{ title.__class__ }}`, map[string]any{"title": "abc"}); err == nil {
		t.Fatalf("下划线内部属性必须被沙盒拦截")
	}
}
