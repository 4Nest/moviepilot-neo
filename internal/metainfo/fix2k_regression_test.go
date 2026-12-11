package metainfo

import (
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func TestFix2K_Ep03AndSubtitleGuardAndNumericTitles(t *testing.T) {
	// 1. Track D D3-046: /media/剧集/某动漫 (2024)/Season 2/Ep03.1080p.mkv
	pmEp := ParsePath("/media/剧集/某动漫 (2024)/Season 2/Ep03.1080p.mkv")
	if pmEp.BeginSeason == nil || *pmEp.BeginSeason != 2 {
		t.Fatalf("Ep03 季号期望 2，实际 %v (parsed=%+v)", pmEp.BeginSeason, pmEp)
	}
	if pmEp.BeginEpisode == nil || *pmEp.BeginEpisode != 3 {
		t.Fatalf("Ep03 集数期望 3，实际 %v (parsed=%+v)", pmEp.BeginEpisode, pmEp)
	}
	if pmEp.Title != "某动漫" {
		t.Fatalf("Ep03 片名期望 某动漫，实际 %q (EN=%q)", pmEp.Title, pmEp.ENName)
	}

	// 2. Track B D5 副标题防误杀正片 vs 真花絮保留
	vm := GetContentVariantMatcher(nil)
	mainSubs := []string{
		"导演剪辑版 含花絮与访谈",
		"国粤双语 附制作特辑",
		"完整版（含幕后花絮）",
		"＋英版制作特辑 简繁中字",
		"正片 花絮简繁双语特效字幕",
	}
	for _, s := range mainSubs {
		if got := vm.MatchSubtitleSafe(s); got != domain.VariantMain {
			t.Fatalf("副标题 %q 不应误杀为变体，实际 %q", s, got)
		}
	}
	if got := vm.MatchSubtitleSafe("独立花絮合集 Bonus Extras 制作特辑"); got == domain.VariantMain {
		t.Fatalf("独立花絮合集不应判为正片，实际 %q", got)
	}

	// 2.5 Batch 4: 剧名自含"未播"词（如 "未来未播剧00"）不应误杀为 VariantExtra，真"未播花絮/未播片段"仍应命中
	selfUnreleasedMain := []string{
		"未来未播剧00 第02集 中字",
		"未播剧场 S01E01 1080p",
	}
	for _, s := range selfUnreleasedMain {
		if got := vm.Match(s); got != domain.VariantMain {
			t.Fatalf("剧名自含'未播' %q 不应误杀为变体，实际 %q", s, got)
		}
		if got := vm.MatchSubtitleSafe(s); got != domain.VariantMain {
			t.Fatalf("副标题剧名自含'未播' %q 不应误杀为变体，实际 %q", s, got)
		}
	}
	for _, s := range []string{"第02集 未播花絮", "Show.S01E02.未播片段.1080p", "第02集 未播内容"} {
		if got := vm.Match(s); got != domain.VariantExtra {
			t.Fatalf("真实未播衍生 %q 期望 VariantExtra，实际 %q", s, got)
		}
	}

	// 3. 记录纯数字片名与 BestFullOnly 解析现状（用于排查 Track B）
	samples := []string{
		"1917.2019.2160p.UHD.BluRay.REMUX.HEVC-WiKi00",
		"2012.2009.2160p.UHD.BluRay.HEVC-FRDS01",
		"2046.2004.1080p.BluRay.x264-CHD02",
		"300.2006.2160p.UHD.BluRay.HEVC-HDS03",
		"9-1-1.S01E01.2018.1080p.WEB-DL.H265-NTb04",
		"BestFullOnly00.S01E01.2025.2160p.UHD.BluRay.REMUX-SINGLE",
		"BestFullOnly00.S01.E01-E04.2025.2160p.UHD.BluRay.REMUX-FULLPACK",
		"BestFullOnly00.S01.E01-E04.2025.1080p.WEB-DL-INIT.E01.mkv",
	}
	for _, s := range samples {
		pm := ParseTitle(s, "")
		t.Logf("%-60s => Title=%q EN=%q Year=%q S=%v E=%v..%v Team=%q Pix=%q Type=%q MediaType=%q Variant=%q",
			s, pm.Title, pm.ENName, pm.Year, pm.BeginSeason, pm.BeginEpisode, pm.EndEpisode,
			pm.ResourceTeam, pm.ResourcePix, pm.ResourceType, pm.Type, pm.ContentVariant)
	}
}
