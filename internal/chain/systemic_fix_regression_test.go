package chain

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/downloader"
	"github.com/4Nest/moviepilot-neo-go/internal/indexer"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
)

func TestApothecaryDiaries_S01Total24NotExpandedTo72(t *testing.T) {
	eng := metainfo.NewEngine(metainfo.ParseOptions{})
	tor := domain.TorrentInfo{
		SiteName:    "青蛙",
		Title:       "The Apothecary Diaries S01 2023 1080p NF WEB-DL H.264 AAC-FROGWeb",
		Description: "药屋少女的呢喃 / 薬屋のひとりごと / 药师少女的独语 / 类型: 动画 / 古装 / 第1季 完结 全24集",
		Size:        19660 * 1024 * 1024,
	}
	pm, err := eng.Parse(context.Background(), tor.Title, tor.Description, nil, false)
	if err != nil {
		t.Fatalf("Parse failed: %v", err)
	}
	sub := &SubscribeRecord{
		ID:           1,
		Name:         "药屋少女的呢喃",
		Type:         domain.MediaTypeTV,
		Season:       1,
		TotalEpisode: 72,
	}
	eps, isPack := extractCandidateEpisodesForTorrent(sub, tor, pm)
	if len(eps) != 24 || eps[0] != 1 || eps[len(eps)-1] != 24 {
		t.Fatalf("期望精确提取 1..24 集（绝不展开成 72 集），实际 len=%d eps=%v", len(eps), eps)
	}
	if isPack {
		t.Fatalf("24集包覆盖72集订阅时 isPack 不应为 true")
	}
}

func TestMortalsJourney_SizeGuardAndDetailSubtitleRefetch(t *testing.T) {
	eng := metainfo.NewEngine(metainfo.ParseOptions{})
	ctx := context.Background()

	sub := &SubscribeRecord{
		ID:                2,
		Name:              "凡人修仙传",
		Year:              "2020",
		Type:              domain.MediaTypeTV,
		TMDBID:            106449,
		Season:            1,
		TotalEpisode:      211,
		CompletedEpisodes: makeRange(1, 210), // 仅缺 211 集（或全齐），绝不该重下第 18 集
		LackEpisode:       1,
		State:             SubscribeStateRunning,
	}
	truncatedTor := domain.TorrentInfo{
		SiteName:    "彩虹岛",
		Title:       "A Mortal's Journey S01 2020 2160p WEB-DL H264 AAC-CHDWEB",
		Description: "[热门] 官方国语中字 凡人修仙传/凡人修仙传之慕兰之战/A Record of Mortal's Journey to Immortality ..",
		PageURL:     "https://ptchdbits.co/details.php?id=565974",
		Enclosure:   "https://ptchdbits.co/download.php?id=565974",
		Size:        2310 * 1024 * 1024, // 2.31 GB
		Seeders:     36,
	}

	// 1. 即使没有详情回查：2.31 GB 2160p 裸 S01 对 211 集订阅 -> 均集 11 MiB < 120 MiB -> 物理护栏直接拦截，不盲目展开 E01-E211
	pm, _ := eng.Parse(ctx, truncatedTor.Title, truncatedTor.Description, nil, false)
	eps, _ := extractCandidateEpisodesForTorrent(sub, truncatedTor, pm)
	if len(eps) != 0 {
		t.Fatalf("2.31 GB 2160p 裸 S01 不应盲目展开成 211 集，实际返回 %d 集", len(eps))
	}

	// 2. 启用详情页副标题回查后：精准还原 `| 第18集 | 4K` -> E18 已入库 -> rejected_existing，0 推送
	repo := newMockSubRepo()
	subID, err := repo.CreateSubscribe(ctx, sub)
	if err != nil {
		t.Fatalf("CreateSubscribe error: %v", err)
	}
	disp := &antiMisdownloadCaptureDispatcher{}
	sc := NewSubscribeChain(SubscribeChainDeps{
		Repo:       repo,
		Dispatcher: disp,
		Recognizer: eng,
		DetailSubtitleFetcher: func(_ context.Context, _ domain.TorrentInfo) (string, error) {
			return "凡人修仙传/凡人修仙传之慕兰之战/A Record of Mortal's Journey to Immortality | 第18集 | 4K | 类型:动画/奇幻/武侠", nil
		},
	})
	round, err := sc.ExecuteSubscribeSearch(ctx, subID, "manual", []indexer.SearchResultItem{{Torrent: truncatedTor}})
	if err != nil {
		t.Fatalf("SearchAndDownload error: %v", err)
	}
	if round.SelectedCount != 0 || len(disp.dispatched) != 0 {
		t.Fatalf("回查确认 E18 已入库后应拦截误下，实际 selected=%d dispatched=%d", round.SelectedCount, len(disp.dispatched))
	}
	if len(round.Candidates) == 0 || !reflect.DeepEqual(round.Candidates[0].Episodes, []int{18}) {
		t.Fatalf("详情页回查应精准识别为 E18，实际候选记录: %+v", round.Candidates)
	}
}

func TestDispatcher_TorrentBencodePrecheckBlocksCoveredAndSavesEpisodes(t *testing.T) {
	ctx := context.Background()
	database, err := db.Open(ctx, db.Config{Type: "sqlite", SQLitePath: filepath.Join(t.TempDir(), "test.db")})
	if err != nil {
		t.Fatalf("db.Open failed: %v", err)
	}
	defer database.Close()

	// 构造真实合法 Bencode .torrent（内含单集文件 S01E18.mkv）
	torrentBytes, err := downloader.BencodeEncode(map[string]any{
		"announce": "http://tracker.local/announce",
		"info": map[string]any{
			"name":         "A.Mortals.Journey.S01E18.2160p.WEB-DL.H264.AAC-CHDWEB.mkv",
			"length":       int64(2310 * 1024 * 1024),
			"piece length": int64(262144),
			"pieces":       strings.Repeat("a", 20),
		},
	})
	if err != nil {
		t.Fatalf("BencodeEncode failed: %v", err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-bittorrent")
		_, _ = w.Write(torrentBytes)
	}))
	defer srv.Close()

	drv := &captureDownloaderDriver{name: "qb"}
	mgr := downloader.NewMultiManager(nil)
	mgr.RegisterDriver(downloader.InstanceConfig{Name: "qb", Type: downloader.TypeQBittorrent, Default: true, Enabled: true}, drv)

	eng := metainfo.NewEngine(metainfo.ParseOptions{})
	adapter := NewDownloaderDispatcherAdapter(mgr).
		WithHistoryDB(database).
		WithRecognizer(eng).
		WithHTTPClient(srv.Client())

	sub := &SubscribeRecord{
		ID:     3,
		Name:   "凡人修仙传",
		Year:   "2020",
		Type:   domain.MediaTypeTV,
		TMDBID: 106449,
		Season: 1,
	}
	tor := domain.TorrentInfo{
		SiteName:  "彩虹岛",
		Title:     "A Mortal's Journey S01 2020 2160p WEB-DL H264 AAC-CHDWEB",
		Enclosure: srv.URL + "/download.php?id=565974",
	}

	// 场景 1：媒体库已入库 E18，推送前 .torrent 文件清单核验必须直接拦截，不调用 AddTorrent
	coveredCtx := WithSubscribeDispatchMeta(ctx, SubscribeDispatchMeta{
		Episodes:     []int{1, 18, 211},
		MissingSet:   map[int]bool{211: true},
		CompletedSet: map[int]bool{1: true, 18: true},
		BestVersion:  false,
	})
	_, err = adapter.DispatchDownload(coveredCtx, sub, tor, "")
	if !errors.Is(err, ErrTorrentEpisodesAlreadyCovered) {
		t.Fatalf("期望返回 ErrTorrentEpisodesAlreadyCovered 拦截误下，实际 err=%v", err)
	}
	if len(drv.opts) != 0 {
		t.Fatalf("被拦截后绝不应推入下载器，实际 added=%d", len(drv.opts))
	}

	// 场景 2：媒体库确实缺 E18，允许推送并将 `E18` 准确写入 downloadhistory.episodes
	missingCtx := WithSubscribeDispatchMeta(ctx, SubscribeDispatchMeta{
		Episodes:     []int{18},
		MissingSet:   map[int]bool{18: true},
		CompletedSet: map[int]bool{1: true},
		BestVersion:  false,
	})
	hash, err := adapter.DispatchDownload(missingCtx, sub, tor, "")
	if err != nil || hash == "" {
		t.Fatalf("缺集推送失败: hash=%q err=%v", hash, err)
	}
	histMap, err := database.GetDownloadHistoryByHashes(ctx, []string{hash})
	if err != nil {
		t.Fatalf("查询 downloadhistory 失败: %v", err)
	}
	row, ok := histMap[strings.ToLower(hash)]
	if !ok {
		t.Fatalf("未写入 downloadhistory: hash=%s", hash)
	}
	if row.Seasons != "S01" || row.Episodes != "E18" {
		t.Fatalf("期望 downloadhistory 写入 Seasons=S01 Episodes=E18，实际 Seasons=%q Episodes=%q", row.Seasons, row.Episodes)
	}
}

type antiMisdownloadCaptureDispatcher struct {
	dispatched []domain.TorrentInfo
}

func (d *antiMisdownloadCaptureDispatcher) DispatchDownload(_ context.Context, _ *SubscribeRecord, tor domain.TorrentInfo, _ string) (string, error) {
	d.dispatched = append(d.dispatched, tor)
	return "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef", nil
}
func (d *antiMisdownloadCaptureDispatcher) CancelDownload(_ context.Context, _, _ string, _ bool) error {
	return nil
}
func (d *antiMisdownloadCaptureDispatcher) ListActiveDownloads(_ context.Context) ([]StalledDownloadItem, error) {
	return nil, nil
}

func makeRange(from, to int) []int {
	out := make([]int, 0, to-from+1)
	for i := from; i <= to; i++ {
		out = append(out, i)
	}
	return out
}
