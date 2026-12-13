package metainfo

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func makeBench100CustomRules() []string {
	words := make([]string, 0, 100)
	for i := 0; i < 80; i++ {
		words = append(words, fmt.Sprintf(`(?i)\[CustomRulePrefix_%02d\] => Replacement_%02d`, i, i))
	}
	for i := 0; i < 10; i++ {
		words = append(words, fmt.Sprintf(`BlockNoiseToken_%02d`, i))
	}
	for i := 0; i < 10; i++ {
		words = append(words, fmt.Sprintf(`ShiftMarker_%02d <> EndMarker_%02d >> EP+%d`, i, i, i+1))
	}
	return words
}

func makeBenchMetainfoSamples() []struct{ title, sub string } {
	return []struct{ title, sub string }{
		{"[LoliHouse] 葬送的芙莉莲 / Sousou no Frieren - 01 [WebRip 1080p HEVC-10bit AAC][简繁日内封字幕]", "备注：简中 / 繁中 / CHS&CHT / 中日双语 / 内封字幕"},
		{"Dune.Part.Two.2024.2160p.UHD.BluRay.REMUX.HEVC.DV.HDR10.TrueHD.7.1.Atmos-FraMeSToR", "沙丘2 | 中英特效字幕"},
		{"[VCB-Studio] 鬼灭之刃 柱训练篇 / Kimetsu no Yaiba Hashira Geiko-hen [01-08 Fin][Ma10p_1080p][x265_flac]", "剧情：预计共8集"},
		{"Severance.S02E01.2025.2160p.ATVP.WEB-DL.DDP5.1.Atmos.DV.H.265-NTb", "人生切割术 第二季 第01集 | 简繁中字"},
		{"现在就出发 S04E20 纯享版 2026 2160p TX WEB-DL H265 DDP2.0-ADWeb", "现在就出发 第四季 纯享"},
	}
}

func BenchmarkMetainfoParseTitle(b *testing.B) {
	samples := makeBenchMetainfoSamples()
	n := len(samples)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s := samples[i%n]
		_ = ParseTitle(s.title, s.sub)
	}
}

func BenchmarkMetainfoParseWithOptions100Rules(b *testing.B) {
	opts := ParseOptions{CustomIdentifiers: makeBench100CustomRules()}
	samples := makeBenchMetainfoSamples()
	n := len(samples)
	// 预热编译缓存
	_ = ParseWithOptions(samples[0].title, samples[0].sub, nil, false, opts)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s := samples[i%n]
		_ = ParseWithOptions(s.title, s.sub, nil, false, opts)
	}
}

func BenchmarkMetainfoEngineParseWithExtra(b *testing.B) {
	eng := NewEngine(ParseOptions{CustomIdentifiers: makeBench100CustomRules()})
	extra := []string{`OldShow => NewShow`}
	labels := []string{"中字", "国语"}
	samples := makeBenchMetainfoSamples()
	n := len(samples)
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s := samples[i%n]
		_, _ = eng.ParseWithExtra(ctx, s.title, s.sub, labels, extra)
	}
}

func TestJinjaASTCacheConcurrencyAndIsolation(t *testing.T) {
	tpl := `{{title}}{% if year %} ({{year}}){% endif %}{% if tmdbid %} {tmdb-{{tmdbid}}}{% endif %}`
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				tid := i + 1
				ctx := map[string]any{
					"title":  fmt.Sprintf("Title_%d", id),
					"year":   "2026",
					"tmdbid": tid,
					"_priv":  "ignored",
				}
				got, err := RenderJinjaTemplate(tpl, ctx)
				if err != nil {
					t.Errorf("RenderJinjaTemplate 失败: %v", err)
					return
				}
				want := fmt.Sprintf("Title_%d (2026) {tmdb-%d}", id, tid)
				if got != want {
					t.Errorf("AST 缓存渲染结果不一致: got=%q want=%q", got, want)
					return
				}
			}
		}(g)
	}
	wg.Wait()

	// 恶意或非法语法模板也应安全缓存并返回错误而不污染其他模板
	if _, err := RenderJinjaTemplate(`{% include "secret.txt" %}`, nil); err == nil {
		t.Fatalf("沙盒应拦截 include")
	}
}

func TestEngineParseCacheCloneIsolationAndVersionInvalidation(t *testing.T) {
	eng := NewEngine(ParseOptions{
		CustomIdentifiers: []string{`WrongTitle => Correct Title`},
	})
	ctx := context.Background()
	title := "WrongTitle.S02E03.2026.2160p.WEB-DL.H265-ADWeb {[tmdbid=42]}"
	pm1, err := eng.Parse(ctx, title, "中字", []string{"root"}, false)
	if err != nil || pm1.Title == "" || pm1.BeginSeason == nil || pm1.ExplicitTMDBID == nil {
		t.Fatalf("首次 Parse 异常: err=%v pm=%+v", err, pm1)
	}

	// 污染首次返回的全部可变指针与切片字段
	pm1.Title = "POISONED"
	*pm1.BeginSeason = 99
	*pm1.ExplicitTMDBID = 99999
	if len(pm1.SubtitleTags) > 0 {
		pm1.SubtitleTags[0] = "POISONED_TAG"
	}
	if len(pm1.ApplyWords) > 0 {
		pm1.ApplyWords[0] = "POISONED_WORD"
	}
	if len(pm1.CustomWords) > 0 {
		pm1.CustomWords[0] = "POISONED_WORD"
	}
	if len(pm1.DirChain) > 0 {
		pm1.DirChain[0] = "POISONED_DIR"
	}
	if len(pm1.Tokens) > 0 {
		pm1.Tokens[0].Raw = "POISONED_TOK"
	}

	// 二次命中 Parse 缓存必须返回完全隔离且未被污染的深拷贝
	pm2, err := eng.Parse(ctx, title, "中字", []string{"root"}, false)
	if err != nil {
		t.Fatalf("二次 Parse 失败: %v", err)
	}
	if pm2.Title == "POISONED" || *pm2.BeginSeason != 2 || *pm2.ExplicitTMDBID != 42 {
		t.Fatalf("Parse 缓存返回了被污染的共享对象: %+v", pm2)
	}
	if len(pm2.SubtitleTags) > 0 && pm2.SubtitleTags[0] == "POISONED_TAG" {
		t.Fatalf("SubtitleTags 切片未深拷贝隔离: %+v", pm2.SubtitleTags)
	}
	if len(pm2.DirChain) > 0 && pm2.DirChain[0] == "POISONED_DIR" {
		t.Fatalf("DirChain 切片未深拷贝隔离: %+v", pm2.DirChain)
	}

	// 热更新配置递增 optionsVersion 后，必须立即失效旧版本缓存
	eng.UpdateOptions(ParseOptions{
		CustomIdentifiers:    []string{`WrongTitle => Updated Title`},
		CustomizationMarkers: []string{`ADWeb`},
	})
	pm3, err := eng.Parse(ctx, title, "中字", []string{"root"}, false)
	if err != nil {
		t.Fatalf("UpdateOptions 后 Parse 失败: %v", err)
	}
	if pm3.Title != "Updated Title" || pm3.Customization != "ADWeb" {
		t.Fatalf("UpdateOptions 后未生效或命中了旧版本缓存: Title=%q Customization=%q", pm3.Title, pm3.Customization)
	}
}

func TestEngineExtraCustomWordsIsolationAndConcurrency(t *testing.T) {
	eng := NewEngine(ParseOptions{
		CustomIdentifiers: []string{`GlobalAlias => GlobalTarget`},
	})
	ctx := context.Background()

	// 1. 订阅级 extraCustomWords 不污染全局或无 extra 调用
	pmExtra, err := eng.ParseWithExtra(ctx, "SubAlias.S01E01.1080p-Group", "", nil, []string{`SubAlias => Sub Target`})
	if err != nil || pmExtra.Title != "Sub Target" {
		t.Fatalf("ParseWithExtra 未应用订阅级识别词: err=%v pm=%+v", err, pmExtra)
	}
	pmPlain, err := eng.Parse(ctx, "SubAlias.S01E01.1080p-Group", "", nil, false)
	if err != nil || pmPlain.Title == "Sub Target" {
		t.Fatalf("ParseWithExtra 污染了常规 Parse: err=%v Title=%q", err, pmPlain.Title)
	}

	// 2. -race 高并发 UpdateOptions + Parse / ParseWithExtra / ParseWithLabels
	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 80; i++ {
				title := fmt.Sprintf("Show_%d.S01E%02d.2026.2160p.WEB-DL.H265-ADWeb", id, (i%12)+1)
				if _, err := eng.Parse(ctx, title, "简繁中字", nil, false); err != nil {
					t.Errorf("并发 Parse 失败: %v", err)
					return
				}
				if _, err := eng.ParseWithLabels(ctx, title, "", []string{"官方", "中字"}); err != nil {
					t.Errorf("并发 ParseWithLabels 失败: %v", err)
					return
				}
				if _, err := eng.ParseWithExtra(ctx, title, "", []string{"中字"}, []string{fmt.Sprintf("Show_%d => Renamed_%d", id, id)}); err != nil {
					t.Errorf("并发 ParseWithExtra 失败: %v", err)
					return
				}
			}
		}(g)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 15; i++ {
			eng.UpdateOptions(ParseOptions{
				CustomIdentifiers:    []string{fmt.Sprintf(`Token_%d => Val_%d`, i, i)},
				CustomizationMarkers: []string{`ADWeb`},
			})
		}
	}()
	wg.Wait()
}

func BenchmarkMetainfoRenderJinjaTemplate(b *testing.B) {
	tpl := `{{title}}{% if year %} ({{year}}){% endif %}{% if tmdbid %} {tmdb-{{tmdbid}}}{% endif %}/{{title}}{% if year %} ({{year}}){% endif %}{% if tmdbid %} {tmdb-{{tmdbid}}}{% endif %}{% set aud = audioCodec | replace(\'DDP \', \'DDP\') | replace(\'DTS-HD MA \', \'DTS-HD.MA\') if audioCodec else \'\' %}{% if videoFormat or webSource or resourceType or videoCodec or videoBit or effect or aud or customization or releaseGroup %} - {% if videoFormat %}[{{videoFormat}}]{% if webSource or resourceType or videoCodec or videoBit or effect or aud or customization %} {% endif %}{% endif %}{{ [webSource, resourceType, videoCodec, videoBit, effect, aud, customization] | select | join(\'.\') | replace(\' \', \'.\') }}{% if releaseGroup %}-{{releaseGroup}}{% endif %}{% endif %}{{fileExt}}`
	pm := ParseTitle("Your Name 2016 2160p UHD BluRay Remux HEVC HDR DTS-HD MA 5.1-Kibo@ADE", "")
	media := &domain.MediaInfo{Title: "你的名字。", Year: "2016", TMDBID: 372058, Type: domain.MediaTypeMovie}
	ctxMap := BuildRenameContext(pm, media, ".mkv")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = RenderJinjaTemplate(tpl, ctxMap)
	}
}
