package metainfo

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func TestNeoLexV2_Regression12Fixes(t *testing.T) {
	t.Run("1_中英混合单英文电影名拆分与混合名保护", func(t *testing.T) {
		pm := ParseTitle("盗梦空间.Inception.2010.2160p.UHD.BluRay.REMUX.HEVC-Group", "")
		if pm.CNName != "盗梦空间" || pm.ENName != "Inception" {
			t.Fatalf("盗梦空间 Inception 拆分失败: CN=%q EN=%q", pm.CNName, pm.ENName)
		}
		if pm.ResourceType != "UHD BluRay REMUX" {
			t.Fatalf("UHD BluRay REMUX 保留失败: got %q", pm.ResourceType)
		}
		// 保护单全大写/编号混合片名不被误拆
		pm2 := ParseTitle("数码宝贝 BEATBREAK S01E01 1080p WEB-DL", "")
		if !strings.Contains(pm2.Title, "BEATBREAK") {
			t.Fatalf("数码宝贝 BEATBREAK 不应被误拆: CN=%q EN=%q Title=%q", pm2.CNName, pm2.ENName, pm2.Title)
		}
	})

	t.Run("2_动漫剧场版不硬判TV", func(t *testing.T) {
		pm := ParseTitle("[VCB-Studio] Kimi no Na wa. [Ma10p_1080p][x265_flac].mkv", "")
		if pm.Type == domain.MediaTypeTV {
			t.Fatalf("无季集单文件动漫不应硬判 TV: Type=%q", pm.Type)
		}
	})

	t.Run("3_未知中文短字幕组不误判片名", func(t *testing.T) {
		pm := ParseTitle("[漫游][Sousou no Frieren][01-12][1080p]", "")
		if pm.CNName == "漫游" {
			t.Fatalf("漫游 不应被误判为片名: CN=%q EN=%q", pm.CNName, pm.ENName)
		}
		if !strings.Contains(pm.ENName, "Frieren") {
			t.Fatalf("应提取 Frieren: EN=%q", pm.ENName)
		}
	})

	t.Run("4_无括号动漫横杠集号路由", func(t *testing.T) {
		pm := ParseTitle("葬送的芙莉莲 - 01 [1080p].mp4", "")
		if pm.BeginEpisode == nil || *pm.BeginEpisode != 1 || pm.Type != domain.MediaTypeTV {
			t.Fatalf("无括号 - 01 漏解: Type=%q E=%v CN=%q", pm.Type, pm.BeginEpisode, pm.CNName)
		}
		if FormatSeasonString(pm) != "S01" || pm.SeasonEpisode != "S01E01" {
			t.Fatalf("缺省季号应补 S01: season=%q se=%q", FormatSeasonString(pm), pm.SeasonEpisode)
		}
	})

	t.Run("5_S01E01-12缺省E集范围与年份防护", func(t *testing.T) {
		pm := ParseTitle("Some.Show.S01E01-12.1080p.WEB-DL.H265-Group", "")
		if pm.BeginEpisode == nil || *pm.BeginEpisode != 1 || pm.EndEpisode == nil || *pm.EndEpisode != 12 {
			t.Fatalf("S01E01-12 解析失败: B=%v E=%v", pm.BeginEpisode, pm.EndEpisode)
		}
		pm2 := ParseTitle("Some.Show.S01E01-2026.1080p.WEB-DL", "")
		if pm2.EndEpisode != nil {
			t.Fatalf("S01E01-2026 年份不应被当成结束集: E=%v", pm2.EndEpisode)
		}
	})

	t.Run("6_纯文件尾部数字防护与4位长番支持", func(t *testing.T) {
		pmMovie := ParsePath("复仇者联盟 5.mkv")
		if pmMovie.BeginEpisode != nil {
			t.Fatalf("复仇者联盟 5.mkv 不应把 5 误切为集号: E=%v CN=%q", pmMovie.BeginEpisode, pmMovie.CNName)
		}
		pmConan := ParsePath("名侦探柯南 1142.mkv")
		if pmConan.BeginEpisode == nil || *pmConan.BeginEpisode != 1142 || pmConan.CNName != "名侦探柯南" {
			t.Fatalf("名侦探柯南 1142.mkv 4位集号解析失败: CN=%q E=%v", pmConan.CNName, pmConan.BeginEpisode)
		}
	})

	t.Run("7_国产剧噪音清洗与副标题中文片名提示提取", func(t *testing.T) {
		pm := ParseTitle("Natural High S04E20 Pure 2026 2160p TX WEB-DL H265 DDP2.0-ADWeb", "现在就出发 第四季 纯享 第05期上纯享 | 现在就出发4")
		if pm.SubtitleCNName != "现在就出发" {
			t.Fatalf("副标题中文片名提示提取失败: got %q", pm.SubtitleCNName)
		}
		if pm.Title != "Natural High" {
			t.Fatalf("不应污染主标题: got %q", pm.Title)
		}
		pmDom := ParseTitle("狂飙 39集全 未删减版 杜比视界 国语中字 4K", "")
		if pmDom.CNName != "狂飙" {
			t.Fatalf("国产剧噪音清洗失败: got %q", pmDom.CNName)
		}
	})

	t.Run("8_副标题词表Overlay与单侧偏移及多锚点", func(t *testing.T) {
		eng := NewEngine(ParseOptions{
			CustomIdentifiers: []string{
				"错别片名=>正确片名",
				`<> \[1080p\] >> EP+12`,
			},
		})
		pm, err := eng.Parse(context.Background(), "错别片名 - 01 [1080p]", "{[tmdbid=12345]} {[type=tv]}", nil, false)
		if err != nil {
			t.Fatalf("Parse error: %v", err)
		}
		if pm.CNName != "正确片名" {
			t.Fatalf("无空格替换词未生效: CN=%q", pm.CNName)
		}
		if pm.BeginEpisode == nil || *pm.BeginEpisode != 13 {
			t.Fatalf("单侧 <> 偏移未生效: E=%v", pm.BeginEpisode)
		}
		if pm.ExplicitTMDBID == nil || *pm.ExplicitTMDBID != 12345 || pm.ExplicitType != domain.MediaTypeTV {
			t.Fatalf("副标题多 {[...]} 显式锚点未全部生效: id=%v type=%q", pm.ExplicitTMDBID, pm.ExplicitType)
		}
	})

	t.Run("9_ParsedMedia新增字段填充与ParseWithLabels", func(t *testing.T) {
		eng := NewEngine(ParseOptions{})
		pm, err := eng.ParseWithLabels(context.Background(), "Dune.Part.Two.2024.2160p.WEB-DL.DDP5.1.DV.HDR.H.265-Group", "无国语", []string{"中字", "国语"})
		if err != nil {
			t.Fatalf("ParseWithLabels error: %v", err)
		}
		if pm.DVProfile != "DVP8" {
			t.Fatalf("WEB-DL DV+HDR 应推导 DVP8, got %q", pm.DVProfile)
		}
		if pm.Confidence <= 0 || pm.Confidence != pm.OverallConfidence {
			t.Fatalf("Confidence 未同步: conf=%v overall=%v", pm.Confidence, pm.OverallConfidence)
		}
		if len(pm.NegatedFeatures) == 0 || pm.NegatedFeatures[0] != "NO_MANDARIN" {
			t.Fatalf("NegatedFeatures 未填充: %v", pm.NegatedFeatures)
		}
		hasZH := false
		for _, st := range pm.SubtitleTags {
			if st == "中字" {
				hasZH = true
			}
		}
		if !hasZH {
			t.Fatalf("SiteLabels 中字未融合: %v", pm.SubtitleTags)
		}
		for _, at := range pm.AudioTags {
			if at == "国语" {
				t.Fatalf("被否定的国语标签不应融合: %v", pm.AudioTags)
			}
		}
	})
}

func TestLiveABCompare50Samples(t *testing.T) {
	if os.Getenv("MP_LIVE_EVAL") == "" {
		t.Skip("set MP_LIVE_EVAL=1 to run 50-sample A/B comparison")
	}
	rawSamples, err := os.ReadFile("/tmp/mp_recog_samples.json")
	if err != nil {
		t.Skipf("samples file missing: %v", err)
	}
	rawOld, err := os.ReadFile("/tmp/mp_recog_old.json")
	if err != nil {
		t.Skipf("old baseline missing: %v", err)
	}
	var samples []map[string]any
	var oldRes []map[string]any
	if err := json.Unmarshal(rawSamples, &samples); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rawOld, &oldRes); err != nil {
		t.Fatal(err)
	}
	eng := NewEngine(ParseOptions{})
	diffs := 0
	for i, s := range samples {
		title, _ := s["title"].(string)
		sub, _ := s["subtitle"].(string)
		pm, _ := eng.Parse(context.Background(), title, sub, nil, false)
		var old map[string]any
		if i < len(oldRes) {
			old = oldRes[i]
		}
		oldTitle, _ := old["title"].(string)
		oldSE, _ := old["season_episode"].(string)
		oldYear, _ := old["year"].(string)
		oldPix, _ := old["resource_pix"].(string)
		if !strings.EqualFold(strings.TrimSpace(pm.Title), strings.TrimSpace(oldTitle)) ||
			pm.SeasonEpisode != oldSE || pm.Year != oldYear || !strings.EqualFold(pm.ResourcePix, oldPix) {
			diffs++
			fmt.Printf("[#%02d] %s\n  OLD: title=%q se=%q year=%q pix=%q type=%v\n  NEW: title=%q cn=%q en=%q subCN=%q se=%q year=%q pix=%q type=%q restype=%q dv=%q\n",
				i+1, title,
				oldTitle, oldSE, oldYear, oldPix, old["type"],
				pm.Title, pm.CNName, pm.ENName, pm.SubtitleCNName, pm.SeasonEpisode, pm.Year, pm.ResourcePix, pm.Type, pm.ResourceType, pm.DVProfile)
		}
	}
	fmt.Printf("50-sample A/B comparison completed: total=%d diff_rows=%d\n", len(samples), diffs)
}

func TestAnimeBracketSpecialEpisodeRecognizedAsSeasonZero(t *testing.T) {
	eng := NewEngine(ParseOptions{})
	cases := []struct {
		name      string
		raw       string
		isFile    bool
		wantTitle string
		wantSE    string
	}{
		{
			name:      "BracketSP01",
			raw:       "[VCB-Studio] Violet Evergarden [SP01][Ma10p_1080p][x265_flac].mkv",
			isFile:    true,
			wantTitle: "Violet Evergarden",
			wantSE:    "S00E01",
		},
		{
			name:      "BracketOVA02",
			raw:       "[SubsPlease] Horimiya [OVA02][1080p].mkv",
			isFile:    true,
			wantTitle: "Horimiya",
			wantSE:    "S00E02",
		},
		{
			name:      "DashSP03",
			raw:       "[Moozzi2] Violet Evergarden - SP03 [1920x1080].mkv",
			isFile:    true,
			wantTitle: "Violet Evergarden",
			wantSE:    "S00E03",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pm, err := eng.Parse(context.Background(), tc.raw, "", nil, tc.isFile)
			if err != nil {
				t.Fatalf("Parse 失败: %v", err)
			}
			if pm.Type != domain.MediaTypeTV {
				t.Fatalf("特典单集应识别为电视剧，实际=%v", pm.Type)
			}
			if pm.BeginSeason == nil || *pm.BeginSeason != 0 {
				t.Fatalf("特典单集 BeginSeason 应为 0，实际=%v", pm.BeginSeason)
			}
			if pm.SeasonEpisode != tc.wantSE {
				t.Fatalf("期望 SeasonEpisode=%q，实际=%q", tc.wantSE, pm.SeasonEpisode)
			}
			if !strings.EqualFold(strings.TrimSpace(pm.Title), tc.wantTitle) {
				t.Fatalf("期望 Title=%q，实际=%q", tc.wantTitle, pm.Title)
			}
		})
	}
}

