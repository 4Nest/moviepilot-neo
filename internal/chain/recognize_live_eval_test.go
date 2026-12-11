package chain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/metadata"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
)

func TestLive13SandboxSeedsEndToEndRecognition(t *testing.T) {
	if os.Getenv("MP_LIVE_EVAL") == "" {
		t.Skip("set MP_LIVE_EVAL=1 to run live TMDB 13-seed recognition evaluation")
	}
	raw, err := os.ReadFile("/tmp/mp_live13_seeds.json")
	if err != nil {
		t.Fatalf("read /tmp/mp_live13_seeds.json: %v", err)
	}
	type seed struct {
		WantTitle   string `json:"want_title"`
		TorrentName string `json:"torrent_name"`
		TorrentDesc string `json:"torrent_desc"`
		WantTMDBID  int    `json:"want_tmdbid"`
		WantType    string `json:"want_type"`
		WantYear    string `json:"want_year"`
	}
	var seeds []seed
	if err := json.Unmarshal(raw, &seeds); err != nil {
		t.Fatalf("unmarshal seeds: %v", err)
	}
	apiKey := os.Getenv("TMDB_API_KEY")
	if apiKey == "" {
		apiKey = "db55323b8d3e4154498498a75642b381"
	}
	tmdb := metadata.NewTMDBClient(metadata.TMDBConfig{APIKeyOrToken: apiKey})
	agg := metadata.NewAggregator(metadata.AggregatorConfig{
		TMDB:    tmdb,
		Douban:  metadata.NewDoubanClient(metadata.DoubanConfig{}),
		Bangumi: metadata.NewBangumiClient(metadata.BangumiConfig{}),
	})
	eng := metainfo.NewEngine(metainfo.ParseOptions{})
	mc := NewMediaChain(eng, NewMetadataAggregatorAdapter(agg, tmdb))

	hits := 0
	for i, s := range seeds {
		start := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		pm, info, err := mc.Recognize(ctx, s.TorrentName, s.TorrentDesc, nil, false)
		cancel()
		elapsed := time.Since(start)
		gotID := 0
		gotTitle := ""
		gotYear := ""
		gotType := ""
		if info != nil {
			gotID = info.TMDBID
			gotTitle = info.Title
			gotYear = info.Year
			gotType = string(info.Type)
		}
		ok := gotID == s.WantTMDBID
		if ok {
			hits++
		}
		status := "MISS"
		if ok {
			status = "PASS"
		}
		fmt.Printf("[%02d] %-4s (%4dms) want=%d(%s/%s) got=%d(%s/%s/%s) | parsed: title=%q cn=%q en=%q subCN=%q se=%q year=%q type=%q | err=%v\n",
			i+1, status, elapsed.Milliseconds(),
			s.WantTMDBID, s.WantTitle, s.WantYear,
			gotID, gotTitle, gotYear, gotType,
			pm.Title, pm.CNName, pm.ENName, pm.SubtitleCNName, pm.SeasonEpisode, pm.Year, pm.Type, err)
	}
	fmt.Printf("LIVE 13-SEED SUMMARY: %d/%d (%.1f%%)\n", hits, len(seeds), float64(hits)*100/float64(len(seeds)))
}
