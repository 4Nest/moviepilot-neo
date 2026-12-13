package metainfo

import (
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func TestPostSeasonYear_RealWorldNamingFormats(t *testing.T) {
	cases := []struct {
		desc        string
		title       string
		subtitle    string
		isPath      bool
		wantType    domain.MediaType
		wantCN      string
		wantEN      string
		wantSubCN   string
		wantYear    string
		wantSE      string
		wantBeginS  int
		wantBeginEp int
	}{
		{
			desc:        "ADWeb S01E102 后置年份（大主宰）",
			title:       "The Grand Lord S01E102 2023 2160p WEB-DL H265 DDP5.1-ADWeb",
			wantType:    domain.MediaTypeTV,
			wantEN:      "The Grand Lord",
			wantYear:    "2023",
			wantSE:      "S01E102",
			wantBeginS:  1,
			wantBeginEp: 102,
		},
		{
			desc:       "OurTV S01 后置年份（无副标题）",
			title:      "Light of Dawn S01 2025 2160p WEB-DL H265 DDP2.0-OurTV",
			wantType:   domain.MediaTypeTV,
			wantEN:     "Light Of Dawn",
			wantYear:   "2025",
			wantSE:     "S01",
			wantBeginS: 1,
		},
		{
			desc:       "OurTV S01 后置年份（带多别名副标题，保持强TV且提取主中文名）",
			title:      "Light of Dawn S01 2025 2160p WEB-DL H265 DDP2.0-OurTV",
			subtitle:   "官方国语中字人之初 / 血缘相对论 / 生日快乐 全18集 | 类型: 剧情 / 悬疑 / 犯罪",
			wantType:   domain.MediaTypeTV,
			wantEN:     "Light Of Dawn",
			wantSubCN:  "人之初",
			wantYear:   "2025",
			wantSE:     "S01",
			wantBeginS: 1,
		},
		{
			desc:        "AnimeS@ADWeb S02E12 续季后置年份",
			title:       "Yasei no Last Boss ga Arawareta S02E12 2026 1080p CR WEB-DL H264 AAC-AnimeS@ADWeb",
			wantType:    domain.MediaTypeTV,
			wantEN:      "Yasei No Last Boss Ga Arawareta",
			wantYear:    "2026",
			wantSE:      "S02E12",
			wantBeginS:  2,
			wantBeginEp: 12,
		},
		{
			desc:        "续季播出年晚于首播年（Aoashi S02E11 2026）",
			title:       "Aoashi S02E11 2026 1080p CR WEB-DL H264 AAC-AnimeS@ADWeb",
			wantType:    domain.MediaTypeTV,
			wantEN:      "Aoashi",
			wantYear:    "2026",
			wantSE:      "S02E11",
			wantBeginS:  2,
			wantBeginEp: 11,
		},
		{
			desc:       "长跨度续季 S04 后置年份（Re Zero 2026）",
			title:      "Re Zero kara Hajimeru Isekai Seikatsu S04 2026 1080p CR WEB-DL x264 AAC-ADWeb",
			wantType:   domain.MediaTypeTV,
			wantEN:     "Re Zero Kara Hajimeru Isekai Seikatsu",
			wantYear:   "2026",
			wantSE:     "S04",
			wantBeginS: 4,
		},
		{
			desc:       "国漫多季 S05 后置年份（Fights Break Sphere 2022）",
			title:      "Fights Break Sphere S05 2022 2160p WEB-DL H265 DDP2.0-ADWeb",
			wantType:   domain.MediaTypeTV,
			wantEN:     "Fights Break Sphere",
			wantYear:   "2022",
			wantSE:     "S05",
			wantBeginS: 5,
		},
		{
			desc:       "点分隔 S01.2023 后置年份",
			title:      "Renegade.Immortal.S01.2023.2160p.WEB-DL.H265.DDP2.0-ADWeb",
			wantType:   domain.MediaTypeTV,
			wantEN:     "Renegade Immortal",
			wantYear:   "2023",
			wantSE:     "S01",
			wantBeginS: 1,
		},
		{
			desc:        "下划线分隔 S01E102_2023 后置年份",
			title:       "The_Grand_Lord_S01E102_2023_2160p_WEB-DL.mkv",
			wantType:    domain.MediaTypeTV,
			wantEN:      "The Grand Lord",
			wantYear:    "2023",
			wantSE:      "S01E102",
			wantBeginS:  1,
			wantBeginEp: 102,
		},
		{
			desc:       "英文 S01 + 圆括号后置年份",
			title:      "The Grand Lord S01 (2023) 2160p WEB-DL",
			wantType:   domain.MediaTypeTV,
			wantEN:     "The Grand Lord",
			wantYear:   "2023",
			wantSE:     "S01",
			wantBeginS: 1,
		},
		{
			desc:       "英文 S01 + 方括号后置年份",
			title:      "The Grand Lord S01 [2023] 2160p WEB-DL",
			wantType:   domain.MediaTypeTV,
			wantEN:     "The Grand Lord",
			wantYear:   "2023",
			wantSE:     "S01",
			wantBeginS: 1,
		},
		{
			desc:       "多季区间 + 跨年区间（Banshee S01-S04 2013-2016）",
			title:      "Banshee S01-S04 2013-2016 1080p Blu-ray x265 AC3-FRDS",
			wantType:   domain.MediaTypeTV,
			wantEN:     "Banshee",
			wantYear:   "2013",
			wantSE:     "S01-S04",
			wantBeginS: 1,
		},
		{
			desc:       "短季号区间 + 跨年区间（Sherlock S1-S4 2010-2017）",
			title:      "Sherlock S1-S4 2010-2017 1080p Blu-ray x265 10bit AC3-FRDS",
			wantType:   domain.MediaTypeTV,
			wantEN:     "Sherlock",
			wantYear:   "2010",
			wantSE:     "S01-S04",
			wantBeginS: 1,
		},
		{
			desc:       "含重音拉丁字母 + 高季号 S24 后置年份（Pokémon）",
			title:      "Pokémon.S24.2020.1080p.NF.WEB-DL.H.264.AAC-FROGWeb.torrent",
			wantType:   domain.MediaTypeTV,
			wantEN:     "Pokémon",
			wantYear:   "2020",
			wantSE:     "S24",
			wantBeginS: 24,
		},
		{
			desc:       "含重音拉丁字母长标题 + S01 后置年份（Fiancée）",
			title:      "An Observation Log of My Fiancée Who Calls Herself a Villainess S01 2026 1080p BluRay x265-ADE",
			wantType:   domain.MediaTypeTV,
			wantEN:     "An Observation Log Of My Fiancée Who Calls Herself A Villainess",
			wantYear:   "2026",
			wantSE:     "S01",
			wantBeginS: 1,
		},
		{
			desc:        "Anime 方言首括号前缀 + SxxEyy 后置年份（不丢年份）",
			title:       "[剧集]Swallowed Star S07E253 2026 2160p WEB-DL H265 DDP2.0-ADWeb[[国创连载] 吞噬星空 第七季 第253集][国语 | 中字 | 动画 | 官方]",
			wantType:    domain.MediaTypeTV,
			wantEN:      "Swallowed Star",
			wantYear:    "2026",
			wantSE:      "S07E253",
			wantBeginS:  7,
			wantBeginEp: 253,
		},
		{
			desc:       "日文假名 + S01 后置年份（片名不残留 S01）",
			title:      "地雷グリコ S01 2026 1080p AMZN WEB-DL H 264 DDP5.1-ADWeb",
			wantType:   domain.MediaTypeTV,
			wantCN:     "地雷グリコ",
			wantYear:   "2026",
			wantSE:     "S01",
			wantBeginS: 1,
		},
		{
			desc:       "中文片名 + S01 + 括号后置年份（不吞季号不丢TV类型）",
			title:      "仙逆 S01 (2023) 2160p WEB-DL H265-ADWeb",
			wantType:   domain.MediaTypeTV,
			wantCN:     "仙逆",
			wantYear:   "2023",
			wantSE:     "S01",
			wantBeginS: 1,
		},
		{
			desc:       "中英双语点分隔 + S01 + 括号后置年份",
			title:      "仙逆.Renegade.Immortal.S01.(2023).2160p.WEB-DL.H265-ADWeb",
			wantType:   domain.MediaTypeTV,
			wantCN:     "仙逆",
			wantEN:     "Renegade Immortal",
			wantYear:   "2023",
			wantSE:     "S01",
			wantBeginS: 1,
		},
		{
			desc:       "中文片名 + S05 + 括号后置年份",
			title:      "斗破苍穹 S05 (2022) 2160p WEB-DL H265-ADWeb",
			wantType:   domain.MediaTypeTV,
			wantCN:     "斗破苍穹",
			wantYear:   "2022",
			wantSE:     "S05",
			wantBeginS: 5,
		},
		{
			desc:       "中文片名 + Season N + 括号后置年份（不将 Season 3 误判为英文名）",
			title:      "凡人修仙传 Season 3 (2024) 2160p WEB-DL",
			wantType:   domain.MediaTypeTV,
			wantCN:     "凡人修仙传",
			wantEN:     "",
			wantYear:   "2024",
			wantSE:     "S03",
			wantBeginS: 3,
		},
		{
			desc:        "中英双标题 + S01E102 后置年份",
			title:       "大主宰 The Grand Lord S01E102 2023 2160p WEB-DL H265-ADWeb",
			wantType:    domain.MediaTypeTV,
			wantCN:      "大主宰",
			wantEN:      "The Grand Lord",
			wantYear:    "2023",
			wantSE:      "S01E102",
			wantBeginS:  1,
			wantBeginEp: 102,
		},
		{
			desc:     "回归保护：中文电影内含年份 + 括号发行年份",
			title:    "哆啦A梦：大雄的宇宙小战争 2021 (2022) - 1080p",
			wantType: domain.MediaTypeUnknown,
			wantCN:   "哆啦A梦：大雄的宇宙小战争 2021",
			wantYear: "2022",
		},
		{
			desc:        "Archive 无年份目录 + 文件名 S01E102 后置年份（保留年份）",
			title:       "/media/Raw/Anime/Season 01/The.Grand.Lord.S01E102.2023.2160p.WEB-DL.mkv",
			isPath:      true,
			wantType:    domain.MediaTypeTV,
			wantEN:      "The Grand Lord",
			wantYear:    "2023",
			wantSE:      "S01E102",
			wantBeginS:  1,
			wantBeginEp: 102,
		},
		{
			desc:        "Archive 中文作品目录无年份 + Season 目录 + 英文文件名后置年份",
			title:       "/media/Raw/Anime/大主宰/Season 1/The Grand Lord S01E102 2023 2160p.mkv",
			isPath:      true,
			wantType:    domain.MediaTypeTV,
			wantCN:      "大主宰",
			wantEN:      "The Grand Lord",
			wantYear:    "2023",
			wantSE:      "S01E102",
			wantBeginS:  1,
			wantBeginEp: 102,
		},
		{
			desc:        "Archive 回归保护：标准归档目录 (Year) 仍高于文件名后置年份",
			title:       "/media/Anime/大主宰 (2023)/Season 01/The.Grand.Lord.S01E102.2024.2160p.mkv",
			isPath:      true,
			wantType:    domain.MediaTypeTV,
			wantCN:      "大主宰",
			wantEN:      "The Grand Lord",
			wantYear:    "2023",
			wantSE:      "S01E102",
			wantBeginS:  1,
			wantBeginEp: 102,
		},
	}

	for _, tc := range cases {
		t.Run(tc.desc, func(t *testing.T) {
			var pm *domain.ParsedMedia
			if tc.isPath {
				pm = ParsePath(tc.title)
			} else {
				pm = ParseTitle(tc.title, tc.subtitle)
			}
			if pm.Type != tc.wantType {
				t.Errorf("Type = %q, want %q (parsed=%+v)", pm.Type, tc.wantType, pm)
			}
			if pm.CNName != tc.wantCN {
				t.Errorf("CNName = %q, want %q", pm.CNName, tc.wantCN)
			}
			if pm.ENName != tc.wantEN {
				t.Errorf("ENName = %q, want %q", pm.ENName, tc.wantEN)
			}
			if tc.wantSubCN != "" && pm.SubtitleCNName != tc.wantSubCN {
				t.Errorf("SubtitleCNName = %q, want %q", pm.SubtitleCNName, tc.wantSubCN)
			}
			if pm.Year != tc.wantYear {
				t.Errorf("Year = %q, want %q", pm.Year, tc.wantYear)
			}
			if pm.SeasonEpisode != tc.wantSE {
				t.Errorf("SeasonEpisode = %q, want %q", pm.SeasonEpisode, tc.wantSE)
			}
			if tc.wantBeginS > 0 && (pm.BeginSeason == nil || *pm.BeginSeason != tc.wantBeginS) {
				t.Errorf("BeginSeason = %v, want %d", pm.BeginSeason, tc.wantBeginS)
			}
			if tc.wantBeginEp > 0 && (pm.BeginEpisode == nil || *pm.BeginEpisode != tc.wantBeginEp) {
				t.Errorf("BeginEpisode = %v, want %d", pm.BeginEpisode, tc.wantBeginEp)
			}
		})
	}
}
