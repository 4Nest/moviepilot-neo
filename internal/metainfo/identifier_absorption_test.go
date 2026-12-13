package metainfo

import (
	"slices"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func testIntPtr(v int) *int { return &v }

func TestIdentifierAbsorptionEnhancements(t *testing.T) {
	t.Run("DTS-HDMA紧凑音轨归一化", func(t *testing.T) {
		pm := ParseTitle("Dune.2021.2160p.BluRay.REMUX.HEVC.DTS-HDMA5.1-FGT.mkv", "")
		if pm.AudioEncode != "DTS-HD MA 5.1" {
			t.Fatalf("期望 DTS-HD MA 5.1，实际 %q", pm.AudioEncode)
		}
		if pm.AudioChannels != "5.1" {
			t.Fatalf("期望声道 5.1，实际 %q", pm.AudioChannels)
		}

		pmHR := ParseTitle("Movie.2024.1080p.BluRay.x264.DTS-HDHR7.1-Group.mkv", "")
		if pmHR.AudioEncode != "DTS-HD HR 7.1" {
			t.Fatalf("期望 DTS-HD HR 7.1，实际 %q", pmHR.AudioEncode)
		}
	})

	t.Run("日漫尾部罗马数字季号与固有名白名单防护", func(t *testing.T) {
		cases := []struct {
			title      string
			wantEN     string
			wantSeason *int
			wantEp     int
		}{
			{
				title:      "[VCB-Studio] Kaguya-sama wa Kokurasetai II [01][Ma10p_1080p][x265_flac].mkv",
				wantEN:     "Kaguya-Sama Wa Kokurasetai",
				wantSeason: testIntPtr(2),
				wantEp:     1,
			},
			{
				title:      "[VCB-Studio] Overlord III [13][Ma10p_1080p][x265_flac].mkv",
				wantEN:     "Overlord",
				wantSeason: testIntPtr(3),
				wantEp:     13,
			},
			{
				title:      "[VCB-Studio] Overlord IV [01][Ma10p_1080p][x265_flac].mkv",
				wantEN:     "Overlord",
				wantSeason: testIntPtr(4),
				wantEp:     1,
			},
			{
				// 固有名 Lupin III 不应误拆为 Lupin S03，且保留全大写 III
				title:      "[VCB-Studio] Lupin III [01][Ma10p_1080p].mkv",
				wantEN:     "Lupin III",
				wantSeason: nil,
				wantEp:     1,
			},
		}
		for _, tc := range cases {
			pm := ParsePath(tc.title)
			if pm.ENName != tc.wantEN {
				t.Errorf("%s: 期望 ENName=%q，实际 %q", tc.title, tc.wantEN, pm.ENName)
			}
			if (pm.BeginSeason == nil) != (tc.wantSeason == nil) || (tc.wantSeason != nil && *pm.BeginSeason != *tc.wantSeason) {
				t.Errorf("%s: 期望 Season=%v，实际 %v", tc.title, tc.wantSeason, pm.BeginSeason)
			}
			if pm.BeginEpisode == nil || *pm.BeginEpisode != tc.wantEp {
				t.Errorf("%s: 期望 Ep=%d，实际 %v", tc.title, tc.wantEp, pm.BeginEpisode)
			}
		}
	})

	t.Run("下划线与连字符Fin完结后缀兼容", func(t *testing.T) {
		cases := []struct {
			title  string
			wantE1 int
			wantE2 *int
		}{
			{"[ANi] Show - 12_Fin [1080P].mp4", 12, nil},
			{"[ANi] Show - 24-END [1080P].mp4", 24, nil},
			{"[Sakurato] Show [12_Fin][1080p].mkv", 12, nil},
			{"[LoliHouse] Show [01-12_END][1080p].mkv", 1, testIntPtr(12)},
			{"[Sakurato] Show [12][Fin][1080p].mkv", 12, nil},
		}
		for _, tc := range cases {
			pm := ParsePath(tc.title)
			if pm.Type != domain.MediaTypeTV {
				t.Errorf("%s: 期望 TV，实际 %s", tc.title, pm.Type)
			}
			if pm.Title != "Show" {
				t.Errorf("%s: 期望 Title=Show，实际 %q", tc.title, pm.Title)
			}
			if pm.BeginEpisode == nil || *pm.BeginEpisode != tc.wantE1 {
				t.Errorf("%s: 期望 E1=%d，实际 %v", tc.title, tc.wantE1, pm.BeginEpisode)
			}
			if tc.wantE2 != nil && (pm.EndEpisode == nil || *pm.EndEpisode != *tc.wantE2) {
				t.Errorf("%s: 期望 E2=%d，实际 %v", tc.title, *tc.wantE2, pm.EndEpisode)
			}
		}
	})

	t.Run("双语与多语字幕组合标签补全", func(t *testing.T) {
		titles := []string{
			"[LoliHouse] Oshi no Ko [01][1080p][JPN_SC].mkv",
			"[LoliHouse] Oshi no Ko [01][1080p][JP_TC].mkv",
			"[Sakurato] Frieren [01][1080p][JPCHS_JPTC].mkv",
			"[Group] Show [01][1080p][SC_TC].mkv",
			"[Group] Show [01][1080p][SC&JPN].mkv",
		}
		for _, title := range titles {
			pm := ParsePath(title)
			if !slices.Contains(pm.SubtitleTags, "中字") {
				t.Errorf("%s: 期望 SubtitleTags 包含 中字，实际 %v", title, pm.SubtitleTags)
			}
		}
	})

	t.Run("括号内OVA与OAD圆括号序号及数字前置变体", func(t *testing.T) {
		cases := []struct {
			title  string
			wantS  int
			wantE1 *int
		}{
			{"[VCB-Studio] Show Season 2 [OVA(1)][Ma10p_1080p].mkv", 0, testIntPtr(1)},
			{"[VCB-Studio] Show S1 [13(OVA)][Ma10p_1080p].mkv", 0, testIntPtr(13)},
			{"[VCB-Studio] Show S2 [OAD(02)][Ma10p_1080p].mkv", 0, testIntPtr(2)},
			{"[VCB-Studio] Show [01 OVA][Ma10p_1080p].mkv", 0, testIntPtr(1)},
			{"[VCB-Studio] Show S2 [OVA][Ma10p_1080p].mkv", 0, nil},
			{"[VCB-Studio] Show S2 [01-12][OVA][Ma10p_1080p].mkv", 2, testIntPtr(1)},
		}
		for _, tc := range cases {
			pm := ParsePath(tc.title)
			if pm.Title != "Show" {
				t.Errorf("%s: 期望 Title=Show，实际 %q", tc.title, pm.Title)
			}
			if pm.BeginSeason == nil || *pm.BeginSeason != tc.wantS {
				t.Errorf("%s: 期望 Season=%d，实际 %v", tc.title, tc.wantS, pm.BeginSeason)
			}
			if (pm.BeginEpisode == nil) != (tc.wantE1 == nil) || (tc.wantE1 != nil && *pm.BeginEpisode != *tc.wantE1) {
				t.Errorf("%s: 期望 Ep=%v，实际 %v", tc.title, tc.wantE1, pm.BeginEpisode)
			}
		}
	})

	t.Run("全角4K识别且保留4K Remastered防误判", func(t *testing.T) {
		pmFW := ParsePath("电影名 2025 ４Ｋ HDR10 WEB-DL H265-Group.mkv")
		if pmFW.ResourcePix != "2160p" {
			t.Fatalf("期望 ４Ｋ -> 2160p，实际 %q", pmFW.ResourcePix)
		}
		pmRem := ParsePath("Old.Movie.1994.4K.Remastered.1080p.BluRay.x264-Group.mkv")
		if pmRem.ResourcePix != "1080p" {
			t.Fatalf("期望 4K Remastered 1080p 保持 1080p，实际 %q", pmRem.ResourcePix)
		}
	})

	t.Run("内置动漫字幕组词典补全", func(t *testing.T) {
		groups := []string{"SBSUB", "smzase", "OPFansMaplesnow", "Sakurato", "Haruhana", "KitaujiSub", "Studio GreenTea"}
		m := getReleaseGroupMatcher(nil)
		for _, g := range groups {
			res := m.Match("[" + g + "] Test Show [01][1080p].mkv")
			if res.Team != g {
				t.Errorf("组 %q 期望内置精确命中，实际 %+v", g, res)
			}
		}
	})
}
