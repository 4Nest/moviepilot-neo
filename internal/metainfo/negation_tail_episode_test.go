package metainfo

import (
	"context"
	"testing"
)

func TestSubtitleStructuredTailRescueAfterGenreCutoff(t *testing.T) {
	eng := NewEngine(ParseOptions{})
	ctx := context.Background()

	t.Run("药屋少女：类型后独立斜杠尾段第1季完结全24集必须保留且零污染片名", func(t *testing.T) {
		pm, err := eng.Parse(
			ctx,
			"The Apothecary Diaries S01 2023 1080p NF WEB-DL H.264 AAC-FROGWeb",
			"药屋少女的呢喃 / 薬屋のひとりごと / 药师少女的独语 / 类型: 动画 / 古装 / 第1季 完结 全24集",
			nil, false,
		)
		if err != nil {
			t.Fatalf("Parse error: %v", err)
		}
		if pm.BeginSeason == nil || *pm.BeginSeason != 1 {
			t.Fatalf("期望 BeginSeason=1, got %v", pm.BeginSeason)
		}
		if pm.TotalEpisode != 24 {
			t.Fatalf("期望 TotalEpisode=24, got %d", pm.TotalEpisode)
		}
		if pm.SubtitleCNName != "药屋少女的呢喃" {
			t.Fatalf("期望 SubtitleCNName=药屋少女的呢喃, got %q", pm.SubtitleCNName)
		}
	})

	t.Run("类型后跟随中文数字全二十四集与单集第18集", func(t *testing.T) {
		pm1, err := eng.Parse(
			ctx,
			"Test Anime S01 2024 1080p WEB-DL-Group",
			"测试番剧 / 类型: 动画 / 奇幻 / 全二十四集",
			nil, false,
		)
		if err != nil {
			t.Fatalf("Parse error: %v", err)
		}
		if pm1.TotalEpisode != 24 {
			t.Fatalf("期望中文数字全二十四集解析 TotalEpisode=24, got %d", pm1.TotalEpisode)
		}

		pm2, err := eng.Parse(
			ctx,
			"A Mortal's Journey S01 2020 2160p WEB-DL H264 AAC-CHDWEB",
			"凡人修仙传 / 主演: 钱文青 / 类型: 动画 / 第18集",
			nil, false,
		)
		if err != nil {
			t.Fatalf("Parse error: %v", err)
		}
		if pm2.BeginEpisode == nil || *pm2.BeginEpisode != 18 {
			t.Fatalf("期望解析出单集 E18, got %v", pm2.BeginEpisode)
		}
	})

	t.Run("类型后夹带剧情简介时，剧情简介内的假季集仍必须严格截断隔离", func(t *testing.T) {
		pm, err := eng.Parse(
			ctx,
			"Dune Part Two 2024 2160p UHD BluRay-Group",
			"沙丘2 / 类型: 科幻 / 剧情简介: 第一季共12集 / 全24集",
			nil, false,
		)
		if err != nil {
			t.Fatalf("Parse error: %v", err)
		}
		if pm.BeginSeason != nil || pm.TotalEpisode != 0 {
			t.Fatalf("剧情简介后的假季集必须仍被隔离: S=%v TotalEp=%d", pm.BeginSeason, pm.TotalEpisode)
		}
	})
}
