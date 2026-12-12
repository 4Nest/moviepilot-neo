package chain

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

func TestMatchAndApplySubscribeCategoryRule_LegacyAndOriginalSchema(t *testing.T) {
	// 100% 模拟 Unraid PG17 存量 SubscribeCategoryRules JSON
	rawJSON := `[
		{"enabled": false, "type": "电视剧", "categories": ["国产剧"], "id": "disabled-first", "include": "SHOULD_SKIP"},
		{"enabled": true, "type": "电视剧", "categories": ["国产剧", "日番"], "id": "mula9in0-cdjofd", "resolution": "4K|2160p|x2160", "effect": "Dolby[\\s.]+Vision|DOVI|[\\s.]+DV[\\s.]+", "include": "ADWeb", "sites": [3], "filter_groups": ["国产剧与综艺"], "downloader": "qB-Main", "save_path": "/downloads/tv/{name}"},
		{"enabled": true, "type": "电视剧", "categories": ["综艺"], "id": "mv2k8jdu-i7i7sl", "sites": [3], "include": "ADWeb"}
	]`
	var rules []SubscribeCategoryRule
	if err := json.Unmarshal([]byte(rawJSON), &rules); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}

	// 应跳过禁用的第一条，命中第二条
	matched := MatchSubscribeCategoryRule(domain.MediaTypeTV, "国产剧", rules)
	if matched == nil || matched.ID != "mula9in0-cdjofd" {
		t.Fatalf("expected rule mula9in0-cdjofd, got %+v", matched)
	}
	// 电影类型不应命中电视剧规则
	if bad := MatchSubscribeCategoryRule(domain.MediaTypeMovie, "国产剧", rules); bad != nil {
		t.Fatalf("movie should not match tv rule, got %+v", bad)
	}

	// 只填充订阅中原本为空的字段，不覆盖用户显式设置的 Include
	sub := &SubscribeRecord{
		Name:    "庆余年",
		Year:    "2024",
		Type:    domain.MediaTypeTV,
		Include: "FRDS",
	}
	if !ApplySubscribeCategoryRule(sub, matched) {
		t.Fatalf("expected ApplySubscribeCategoryRule to return true")
	}
	if sub.Include != "FRDS" {
		t.Fatalf("explicit Include must not be overwritten, got %q", sub.Include)
	}
	if sub.Resolution != "4K|2160p|x2160" {
		t.Fatalf("unexpected resolution: %q", sub.Resolution)
	}
	if sub.Effect != `Dolby[\s.]+Vision|DOVI|[\s.]+DV[\s.]+` {
		t.Fatalf("unexpected effect: %q", sub.Effect)
	}
	if !reflect.DeepEqual(sub.Sites, []int64{3}) {
		t.Fatalf("unexpected sites: %v", sub.Sites)
	}
	if !reflect.DeepEqual(sub.FilterGroups, []string{"国产剧与综艺"}) {
		t.Fatalf("unexpected filter_groups: %v", sub.FilterGroups)
	}
	if sub.Downloader != "qB-Main" {
		t.Fatalf("unexpected downloader: %q", sub.Downloader)
	}
	if sub.SavePath != "/downloads/tv/庆余年 (2024)" {
		t.Fatalf("unexpected save_path: %q", sub.SavePath)
	}
}

func TestBackfillSubscribeFromDownload_StandardFieldsAndGuards(t *testing.T) {
	sub := &SubscribeRecord{
		ID:          101,
		Name:        "测试剧集",
		Type:        domain.MediaTypeTV,
		BestVersion: false,
	}
	tor := domain.TorrentInfo{
		SiteID: 3,
		Title:  "Test.Show.S01E01.2025.2160p.CR.WEB-DL.H265.DV.AAC-ADWeb",
	}
	parsed := &domain.ParsedMedia{
		Title:          "Test Show",
		ResourcePix:    "2160p",
		ResourceType:   "WEB-DL",
		ResourceEffect: "Dolby Vision",
		ResourceTeam:   "ADWeb",
	}

	updated := BackfillSubscribeFromDownload(sub, tor, parsed, []string{
		"resolution", "quality", "effect", "web_source", "include", "sites",
	}, []int64{1, 3, 5})
	if len(updated) != 5 {
		t.Fatalf("expected 5 updated fields (resolution/quality/effect/include/sites), got %v", updated)
	}
	if sub.Resolution != `4K|2160p|x2160` {
		t.Fatalf("expected canonical 4K option, got %q", sub.Resolution)
	}
	if sub.Quality != `WEB-?DL|WEB-?RIP` {
		t.Fatalf("expected canonical WEB-DL option, got %q", sub.Quality)
	}
	if sub.Effect != `Dolby[\s.]+Vision|DOVI|[\s.]+DV[\s.]+` {
		t.Fatalf("expected canonical DV option, got %q", sub.Effect)
	}
	if sub.Include != `CR.+ADWeb` {
		t.Fatalf("expected web_source + team in title order 'CR.+ADWeb', got %q", sub.Include)
	}
	if !reflect.DeepEqual(sub.Sites, []int64{3}) {
		t.Fatalf("expected sites [3], got %v", sub.Sites)
	}

	// 洗版订阅应跳过回填，避免锁死升级范围
	washSub := &SubscribeRecord{ID: 102, Name: "洗版剧集", Type: domain.MediaTypeTV, BestVersion: true}
	if got := BackfillSubscribeFromDownload(washSub, tor, parsed, SubscribeBackfillFields, nil); len(got) != 0 {
		t.Fatalf("best_version subscribe should skip backfill, got %v", got)
	}

	// HDR Vivid 二次防线：不能误回填普通 HDR
	vividSub := &SubscribeRecord{ID: 103, Name: "臻彩剧集", Type: domain.MediaTypeTV}
	vividTor := domain.TorrentInfo{
		SiteID: 3,
		Title:  "Drama.S01E01.2160p.WEB-DL.HDR.Vivid.H265-ADWeb",
	}
	vividParsed := &domain.ParsedMedia{ResourceEffect: "HDR"}
	BackfillSubscribeFromDownload(vividSub, vividTor, vividParsed, []string{"effect"}, nil)
	if vividSub.Effect != "" {
		t.Fatalf("HDR Vivid should not backfill plain HDR, got %q", vividSub.Effect)
	}

	// 站点不在 RssSites 范围内时不应回填 sites
	siteSub := &SubscribeRecord{ID: 104, Name: "非RSS站", Type: domain.MediaTypeTV}
	BackfillSubscribeFromDownload(siteSub, tor, parsed, []string{"sites"}, []int64{1, 2})
	if len(siteSub.Sites) != 0 {
		t.Fatalf("site outside RssSites must not be backfilled, got %v", siteSub.Sites)
	}
}
