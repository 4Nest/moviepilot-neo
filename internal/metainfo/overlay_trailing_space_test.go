package metainfo

import (
	"context"
	"testing"
)

func TestCustomReplacePreservesTrailingSpaceAndSeasonStripGuard(t *testing.T) {
	eng := NewEngine(ParseOptions{
		CustomIdentifiers: []string{
			`(?:斗罗大陆\.)?Soul[.\s]Land[.\s]S02 => Soul Land II: The Unrivaled Tang `,
		},
	})

	pm, err := eng.ParseWithLabels(
		context.Background(),
		"Soul Land S02E183 2023 2160p WEB-DL H265 DDP2.0-ADWeb",
		"[国创连载] 斗罗大陆 第二季 第183集 | 斗罗大陆Ⅱ绝世唐门",
		[]string{"国语", "中字", "动画", "官方"},
	)
	if err != nil {
		t.Fatalf("ParseWithLabels error: %v", err)
	}
	if pm.BeginEpisode == nil || *pm.BeginEpisode != 183 {
		t.Fatalf("BeginEpisode = %v, want 183 (title=%q)", pm.BeginEpisode, pm.Title)
	}
	if pm.BeginSeason != nil {
		t.Fatalf("BeginSeason = %d, want nil (subtitle 「第二季」 must not overwrite season stripped by custom word)", *pm.BeginSeason)
	}
	if pm.SeasonEpisode != "S01E183" {
		t.Fatalf("SeasonEpisode = %q, want S01E183", pm.SeasonEpisode)
	}
	hasCNSub := false
	for _, s := range pm.SubtitleTags {
		if s == "中字" {
			hasCNSub = true
		}
	}
	if !hasCNSub {
		t.Fatalf("expected 中字 in SubtitleTags, got %#v", pm.SubtitleTags)
	}
	hasMandarin := false
	for _, a := range pm.AudioTags {
		if a == "国语" {
			hasMandarin = true
		}
	}
	if !hasMandarin {
		t.Fatalf("expected 国语 in AudioTags, got %#v", pm.AudioTags)
	}
}

func TestParseWithExtraAppliesSubscribeCustomWords(t *testing.T) {
	// 全局无任何词表时，订阅级 CustomWords 通过 ParseWithExtra 同样生效并保留尾部空格
	eng := NewEngine(ParseOptions{})
	pm, err := eng.ParseWithExtra(
		context.Background(),
		"Soul Land S02E183 2023 2160p WEB-DL H265 DDP2.0-ADWeb",
		"[国创连载] 斗罗大陆 第二季 第183集 | 斗罗大陆Ⅱ绝世唐门",
		[]string{"国语", "中字"},
		[]string{"Soul Land S02 => Soul Land II: The Unrivaled Tang "},
	)
	if err != nil {
		t.Fatalf("ParseWithExtra error: %v", err)
	}
	if pm.BeginEpisode == nil || *pm.BeginEpisode != 183 {
		t.Fatalf("BeginEpisode = %v, want 183", pm.BeginEpisode)
	}
	if pm.BeginSeason != nil {
		t.Fatalf("BeginSeason = %d, want nil", *pm.BeginSeason)
	}
	if pm.SeasonEpisode != "S01E183" {
		t.Fatalf("SeasonEpisode = %q, want S01E183", pm.SeasonEpisode)
	}
}

func TestNormalSubtitleSeasonStillBackfillsWithoutSeasonStrip(t *testing.T) {
	eng := NewEngine(ParseOptions{})
	pm, err := eng.Parse(
		context.Background(),
		"MyShow E05 2026 1080p WEB-DL H265-Group",
		"我的番剧 第二季 第05集",
		nil,
		false,
	)
	if err != nil {
		t.Fatalf("Parse error: %v", err)
	}
	if pm.BeginSeason == nil || *pm.BeginSeason != 2 {
		t.Fatalf("expected normal subtitle season backfill to S02, got %v", pm.BeginSeason)
	}
	if pm.BeginEpisode == nil || *pm.BeginEpisode != 5 {
		t.Fatalf("BeginEpisode = %v, want 5", pm.BeginEpisode)
	}
}
