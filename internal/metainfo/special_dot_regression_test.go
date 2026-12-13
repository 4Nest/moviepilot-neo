package metainfo

import (
	"context"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// TestParseDotSeparatedSpecialTags 验证 P2-3：
// 点分/下划线/空格分隔的带编号特别篇（.SP02. / .OVA01. / _OAD03_ / SP04）能被准确识别为 S00Exx，且片名干净无残留。
func TestParseDotSeparatedSpecialTags(t *testing.T) {
	eng := NewEngine(ParseOptions{})
	ctx := context.Background()

	cases := []struct {
		name      string
		raw       string
		wantTitle string
		wantSeas  int
		wantEp    int
	}{
		{
			name:      "点分Scene特别篇SP02",
			raw:       "Spy.x.Family.SP02.1080p.WEB-DL.H265-TEST",
			wantTitle: "Spy X Family",
			wantSeas:  0,
			wantEp:    2,
		},
		{
			name:      "点分Scene特别篇OVA01",
			raw:       "Frieren.OVA01.1080p.BluRay.x265-GROUP",
			wantTitle: "Frieren",
			wantSeas:  0,
			wantEp:    1,
		},
		{
			name:      "下划线分隔OAD03",
			raw:       "Sousou_no_Frieren_OAD03_1080p_WEB-DL.mkv",
			wantTitle: "Sousou No Frieren",
			wantSeas:  0,
			wantEp:    3,
		},
		{
			name:      "空格分隔SP04",
			raw:       "Spy x Family SP04 1080p WEB-DL.mkv",
			wantTitle: "Spy X Family",
			wantSeas:  0,
			wantEp:    4,
		},
		{
			name:      "字幕组前缀点分SP02",
			raw:       "[SubGroup] Spy.x.Family.SP02.1080p.WEB-DL.mkv",
			wantTitle: "Spy.X.Family",
			wantSeas:  0,
			wantEp:    2,
		},
		{
			name:      "中文点分SP02",
			raw:       "间谍过家家.SP02.1080p.WEB-DL.H265-TEST",
			wantTitle: "间谍过家家",
			wantSeas:  0,
			wantEp:    2,
		},
		{
			name:      "带季号点分特别篇S01.SP01",
			raw:       "Frieren.Beyond.Journeys.End.S01.SP01.1080p.BluRay.x265.mkv",
			wantTitle: "Frieren Beyond Journeys End",
			wantSeas:  0,
			wantEp:    1,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pm, err := eng.Parse(ctx, tc.raw, "", nil, false)
			if err != nil {
				t.Fatalf("Parse(%q) 返回错误: %v", tc.raw, err)
			}
			if pm.Type != domain.MediaTypeTV {
				t.Fatalf("期望 Type=%s，实际=%s (pm=%+v)", domain.MediaTypeTV, pm.Type, pm)
			}
			if pm.BeginSeason == nil || *pm.BeginSeason != tc.wantSeas {
				t.Fatalf("期望 Season=%d，实际=%v (pm=%+v)", tc.wantSeas, pm.BeginSeason, pm)
			}
			if pm.BeginEpisode == nil || *pm.BeginEpisode != tc.wantEp {
				t.Fatalf("期望 Episode=%d，实际=%v (pm=%+v)", tc.wantEp, pm.BeginEpisode, pm)
			}
			if tc.wantTitle != "" && pm.Title != tc.wantTitle {
				t.Fatalf("期望 Title=%q，实际=%q (pm=%+v)", tc.wantTitle, pm.Title, pm)
			}
		})
	}
}
