package chain

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/db"
	"github.com/4Nest/moviepilot-neo-go/internal/domain"
	"github.com/4Nest/moviepilot-neo-go/internal/eventbus"
	"github.com/4Nest/moviepilot-neo-go/internal/filter"
	"github.com/4Nest/moviepilot-neo-go/internal/indexer"
	"github.com/4Nest/moviepilot-neo-go/internal/metadata"
	"github.com/4Nest/moviepilot-neo-go/internal/metainfo"
)

// ==================== 独立沙盒测试基础设施（零污染真实环境） ====================

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type capturedLogEntry struct {
	Level  slog.Level
	Msg    string
	Fields map[string]any
}

type captureLogHandler struct {
	mu      *sync.Mutex
	entries *[]capturedLogEntry
	attrs   []slog.Attr
}

func newCaptureLogger() (*slog.Logger, *captureLogHandler) {
	h := &captureLogHandler{
		mu:      &sync.Mutex{},
		entries: &[]capturedLogEntry{},
	}
	return slog.New(h), h
}

func (h *captureLogHandler) Enabled(_ context.Context, _ slog.Level) bool { return true }

func (h *captureLogHandler) Handle(_ context.Context, r slog.Record) error {
	fields := make(map[string]any)
	for _, a := range h.attrs {
		fields[a.Key] = a.Value.Any()
	}
	r.Attrs(func(a slog.Attr) bool {
		fields[a.Key] = a.Value.Any()
		return true
	})
	h.mu.Lock()
	*h.entries = append(*h.entries, capturedLogEntry{
		Level:  r.Level,
		Msg:    r.Message,
		Fields: fields,
	})
	h.mu.Unlock()
	return nil
}

func (h *captureLogHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	cp := append([]slog.Attr(nil), h.attrs...)
	cp = append(cp, attrs...)
	return &captureLogHandler{mu: h.mu, entries: h.entries, attrs: cp}
}

func (h *captureLogHandler) WithGroup(_ string) slog.Handler { return h }

func (h *captureLogHandler) Snapshot() []capturedLogEntry {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]capturedLogEntry(nil), (*h.entries)...)
}

func (h *captureLogHandler) Reset() {
	h.mu.Lock()
	*h.entries = nil
	h.mu.Unlock()
}

type dispatchedRecord struct {
	SubscribeID int64
	VersionID   string
	Downloader  string
	SavePath    string
	Torrent     domain.TorrentInfo
	Hash        string
}

type sandboxDispatcher struct {
	mu           sync.Mutex
	dispatched   []dispatchedRecord
	cancelled    []string
	active       []StalledDownloadItem
	dispatchErr  error
	dispatchHook func(sub *SubscribeRecord, tor domain.TorrentInfo, versionID string) (string, error)
}

func (d *sandboxDispatcher) DispatchDownload(_ context.Context, sub *SubscribeRecord, tor domain.TorrentInfo, versionID string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.dispatchErr != nil {
		return "", d.dispatchErr
	}
	if d.dispatchHook != nil {
		h, err := d.dispatchHook(sub, tor, versionID)
		if err != nil {
			return "", err
		}
		d.dispatched = append(d.dispatched, dispatchedRecord{
			SubscribeID: sub.ID,
			VersionID:   versionID,
			Downloader:  sub.Downloader,
			SavePath:    sub.SavePath,
			Torrent:     tor,
			Hash:        h,
		})
		return h, nil
	}
	h := strings.ToLower(strings.TrimSpace(tor.InfoHash))
	if h == "" {
		h = TorrentFingerprint(tor)
	}
	d.dispatched = append(d.dispatched, dispatchedRecord{
		SubscribeID: sub.ID,
		VersionID:   versionID,
		Downloader:  sub.Downloader,
		SavePath:    sub.SavePath,
		Torrent:     tor,
		Hash:        h,
	})
	return h, nil
}

func (d *sandboxDispatcher) CancelDownload(_ context.Context, _, hash string, _ bool) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cancelled = append(d.cancelled, strings.ToLower(strings.TrimSpace(hash)))
	return nil
}

func (d *sandboxDispatcher) ListActiveDownloads(_ context.Context) ([]StalledDownloadItem, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]StalledDownloadItem(nil), d.active...), nil
}

func (d *sandboxDispatcher) SnapshotDispatched() []dispatchedRecord {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]dispatchedRecord(nil), d.dispatched...)
}

func (d *sandboxDispatcher) SnapshotCancelled() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.cancelled...)
}

type sandboxEventRecorder struct {
	mu     sync.Mutex
	events []domain.EventType
}

func (e *sandboxEventRecorder) Publish(_ context.Context, evType domain.EventType, _ any) {
	e.mu.Lock()
	e.events = append(e.events, evType)
	e.mu.Unlock()
}

func (e *sandboxEventRecorder) DispatchChain(_ context.Context, evType domain.EventType, payload any) (*domain.ChainEvent, error) {
	return &domain.ChainEvent{Type: evType, Payload: payload}, nil
}

func (e *sandboxEventRecorder) Count(evType domain.EventType) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, t := range e.events {
		if t == evType {
			n++
		}
	}
	return n
}

type dynamicCalendarGateway struct {
	mu       sync.Mutex
	calls    int
	lastEG   string
	err      error
	byGroup  map[string][]EpisodeAirDate
	onCall   func(callNum int, tmdbID, bangumiID, season int, epGroup string) ([]EpisodeAirDate, error)
	details  map[string]*domain.MediaInfo
	groups   []EpisodeGroupSummary
}

func (g *dynamicCalendarGateway) SearchMedia(_ context.Context, _ string, _ domain.MediaType, _ int) ([]domain.MediaInfo, error) {
	return nil, nil
}
func (g *dynamicCalendarGateway) RecognizeMedia(_ context.Context, _ *domain.ParsedMedia) (*domain.MediaInfo, error) {
	return nil, nil
}
func (g *dynamicCalendarGateway) GetMediaDetail(_ context.Context, _, id string, _ domain.MediaType) (*domain.MediaInfo, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.details != nil {
		if m, ok := g.details[id]; ok {
			cp := *m
			return &cp, nil
		}
	}
	return nil, nil
}
func (g *dynamicCalendarGateway) GetEpisodeAirDates(_ context.Context, tmdbID, bangumiID, season int, epGroup string) ([]EpisodeAirDate, error) {
	g.mu.Lock()
	g.calls++
	c := g.calls
	g.lastEG = epGroup
	hook := g.onCall
	err := g.err
	var out []EpisodeAirDate
	if g.byGroup != nil {
		if list, ok := g.byGroup[epGroup]; ok {
			out = append([]EpisodeAirDate(nil), list...)
		} else if list, ok := g.byGroup[""]; ok {
			out = append([]EpisodeAirDate(nil), list...)
		}
	}
	g.mu.Unlock()
	if hook != nil {
		return hook(c, tmdbID, bangumiID, season, epGroup)
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}
func (g *dynamicCalendarGateway) GetEpisodeGroups(_ context.Context, _ int) ([]EpisodeGroupSummary, error) {
	return g.groups, nil
}
func (g *dynamicCalendarGateway) Discover(_ context.Context, _, _ string, _ map[string]string) ([]domain.MediaInfo, error) {
	return nil, nil
}
func (g *dynamicCalendarGateway) CallCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.calls
}

type subscribeSandbox struct {
	t          *testing.T
	db         *db.DB
	repo       *DBSubscribeRepository
	disp       *sandboxDispatcher
	events     *sandboxEventRecorder
	filterEng  *filter.Engine
	lexEng     *metainfo.Engine
	metaGW     *dynamicCalendarGateway
	mediaChain *MediaChain
	logger     *slog.Logger
	logCap     *captureLogHandler
	nowMu      sync.Mutex
	now        time.Time
	earlyDays  atomic.Int64
	loc        *time.Location
	subChecker ExternalSubtitleChecker
	chain      *SubscribeChain
}

func buildRichFilterProfiles() []domain.StructuredFilterProfile {
	return []domain.StructuredFilterProfile{
		{
			Name:    "default",
			Enabled: true,
			L1: domain.L1HardGates{
				BlockedSources:    []string{"CAM", "TS"},
				BlockDVP5:         true,
				BlockHitAndRun:    true,
				MinSeeders:        1,
			},
			L2Tiers: []domain.L2QualityTier{
				{Name: "Tier 0: 4K REMUX", Resolutions: []string{"2160p"}, Sources: []string{"REMUX"}},
				{Name: "Tier 1: 4K BluRay/WEB", Resolutions: []string{"2160p"}, Sources: []string{"BluRay", "WEB-DL", "WebRip"}},
				{Name: "Tier 2: 1080p BluRay/REMUX", Resolutions: []string{"1080p"}, Sources: []string{"REMUX", "BluRay", "BDRIP"}},
				{Name: "Tier 3: 1080p WEB-DL", Resolutions: []string{"1080p"}, Sources: []string{"WEB-DL", "WebRip", "HDTV"}},
			},
			L3Weights: []domain.L3WeightRule{
				{ID: "dvp8", Label: "杜比视界P8", Feature: "dvp8", Weight: 20},
				{ID: "effect_sub", Label: "特效字幕", Feature: "effect_sub", Weight: 15},
				{ID: "chinese_sub", Label: "中文字幕", Feature: "chinese_sub", Weight: 15},
				{ID: "mandarin", Label: "国语配音", Feature: "mandarin", Weight: 10},
				{ID: "atmos", Label: "杜比全景声", Feature: "atmos", Weight: 10},
			},
			UpgradeMinDelta: 20,
		},
		{
			Name:    "strict_l1",
			Enabled: true,
			L1: domain.L1HardGates{
				BlockedSources:      []string{"CAM", "TS"},
				BlockDVP5:           true,
				RequireChineseSub:   true,
				BlockHitAndRun:      true,
				MinSeeders:          5,
				MinSizeGBPerEpisode: 1.0,
				MaxSizeGBPerEpisode: 30.0,
			},
			L2Tiers: []domain.L2QualityTier{
				{Name: "Tier 0: 4K REMUX", Resolutions: []string{"2160p"}, Sources: []string{"REMUX"}},
				{Name: "Tier 1: 4K WEB", Resolutions: []string{"2160p"}, Sources: []string{"WEB-DL"}},
				{Name: "Tier 2: 1080p WEB", Resolutions: []string{"1080p"}, Sources: []string{"WEB-DL"}},
			},
			L3Weights: []domain.L3WeightRule{
				{ID: "dvp8", Label: "DV P8", Feature: "dvp8", Weight: 20},
				{ID: "chinese_sub", Label: "中字", Feature: "chinese_sub", Weight: 15},
				{ID: "effect_sub", Label: "特效", Feature: "effect_sub", Weight: 15},
			},
			UpgradeMinDelta: 20,
		},
		{
			Name:    "4k_dv_only",
			Enabled: true,
			L1: domain.L1HardGates{
				BlockDVP5: true,
			},
			L2Tiers: []domain.L2QualityTier{
				{Name: "Tier 0: 4K REMUX DV", Resolutions: []string{"2160p"}, Sources: []string{"REMUX"}, Dynamic: []string{"DVP8"}},
				{Name: "Tier 1: 4K WEB DV", Resolutions: []string{"2160p"}, Sources: []string{"WEB-DL"}, Dynamic: []string{"DVP8"}},
			},
			L3Weights: []domain.L3WeightRule{
				{ID: "chinese_sub", Label: "中字", Feature: "chinese_sub", Weight: 15},
			},
			UpgradeMinDelta: 15,
		},
		{
			Name:    "1080p_cn_only",
			Enabled: true,
			L1: domain.L1HardGates{
				RequireChineseSub: true,
			},
			L2Tiers: []domain.L2QualityTier{
				{Name: "Tier 0: 1080p BluRay", Resolutions: []string{"1080p"}, Sources: []string{"BluRay", "REMUX"}},
				{Name: "Tier 1: 1080p WEB", Resolutions: []string{"1080p"}, Sources: []string{"WEB-DL"}},
			},
			L3Weights: []domain.L3WeightRule{
				{ID: "effect_sub", Label: "特效", Feature: "effect_sub", Weight: 15},
			},
			UpgradeMinDelta: 15,
		},
		{
			Name:    "top_archive_profile",
			Enabled: true,
			L2Tiers: []domain.L2QualityTier{
				{Name: "Tier 0: 4K REMUX", Resolutions: []string{"2160p"}, Sources: []string{"REMUX"}},
				{Name: "Tier 1: 1080p WEB", Resolutions: []string{"1080p"}, Sources: []string{"WEB-DL"}},
			},
			L3Weights: []domain.L3WeightRule{
				{ID: "dvp8", Label: "DV P8", Feature: "dvp8", Weight: 20},
				{ID: "chinese_sub", Label: "中字", Feature: "chinese_sub", Weight: 15},
			},
			UpgradeMinDelta: 15,
		},
	}
}

func newSubscribeSandbox(t *testing.T, opts ...func(*subscribeSandbox)) *subscribeSandbox {
	t.Helper()
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "sandbox_subscribe.db")
	database, err := db.Open(ctx, db.Config{
		Type:       "sqlite",
		SQLitePath: dbPath,
		WALEnable:  true,
	})
	if err != nil {
		t.Fatalf("打开沙盒 SQLite 失败: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })

	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		shanghai = time.FixedZone("CST", 8*3600)
	}

	logger, logCap := newCaptureLogger()
	metaGW := &dynamicCalendarGateway{byGroup: make(map[string][]EpisodeAirDate)}
	lex := metainfo.NewEngine(metainfo.ParseOptions{})
	sb := &subscribeSandbox{
		t:          t,
		db:         database,
		repo:       NewDBSubscribeRepository(database),
		disp:       &sandboxDispatcher{},
		events:     &sandboxEventRecorder{},
		filterEng:  filter.NewEngine(buildRichFilterProfiles()),
		lexEng:     lex,
		metaGW:     metaGW,
		mediaChain: NewMediaChain(lex, metaGW),
		logger:     logger,
		logCap:     logCap,
		now:        time.Date(2026, 12, 10, 12, 0, 0, 0, shanghai),
		loc:        shanghai,
	}
	sb.earlyDays.Store(DefaultCalendarEarlyDays)
	for _, fn := range opts {
		fn(sb)
	}
	sb.chain = NewSubscribeChain(SubscribeChainDeps{
		Repo:                  sb.repo,
		Dispatcher:            sb.disp,
		MediaChain:            sb.mediaChain,
		Recognizer:            sb.lexEng,
		Filter:                sb.filterEng,
		StrmStore:             sb.db,
		Events:                sb.events,
		SubChecker:            sb.subChecker,
		Location:              sb.loc,
		CalendarEarlyDaysFunc: func(context.Context) int { return int(sb.earlyDays.Load()) },
		NowFunc: func() time.Time {
			sb.nowMu.Lock()
			defer sb.nowMu.Unlock()
			return sb.now
		},
		Logger: sb.logger,
	})
	return sb
}

func (sb *subscribeSandbox) SetNow(tm time.Time) {
	sb.nowMu.Lock()
	sb.now = tm
	sb.nowMu.Unlock()
}

func ptrInt(v int) *int       { return &v }
func ptrBool(v bool) *bool    { return &v }
func ptrStr(v string) *string { return &v }

func mkCand(title, hash string, parsed *domain.ParsedMedia, extra ...func(*domain.TorrentInfo)) indexer.SearchResultItem {
	tor := domain.TorrentInfo{
		Title:    title,
		InfoHash: hash,
		SiteName: "SandboxPT",
		SiteID:   1,
		Seeders:  25,
		Size:     4 * 1024 * 1024 * 1024,
	}
	for _, fn := range extra {
		fn(&tor)
	}
	return indexer.SearchResultItem{Torrent: tor, Parsed: parsed}
}

// ==================== 全量 48 场景沙盒自回归压测 ====================

func TestSubscribeMassiveSandboxRegression(t *testing.T) {
	// =========================================================================
	// 模块 A：单版本常规电影/剧集追更、起播集、集数偏移、合集覆盖、已入库跳过（10 例）
	// =========================================================================

	t.Run("A01_MovieRegularTrackAndArchive", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, err := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "奥本海默", Year: "2023", Type: domain.MediaTypeMovie, TMDBID: 872585,
		}, true, false)
		if err != nil {
			t.Fatal(err)
		}
		r, err := sb.chain.ExecuteSubscribeSearch(ctx, subID, "immediate", []indexer.SearchResultItem{
			mkCand("Oppenheimer.2023.2160p.UHD.BluRay.REMUX.H265-FraMeSToR", "mov_h1",
				&domain.ParsedMedia{Type: domain.MediaTypeMovie, ResourcePix: "2160p", ResourceType: "REMUX"}),
		})
		if err != nil || r.SelectedCount != 1 {
			t.Fatalf("电影首搜应命中 1 条: round=%+v err=%v", r, err)
		}
		if len(sb.chain.ActiveLeasesSnapshot()) != 1 {
			t.Fatalf("应建立 1 条电影在途租约")
		}
		if err := sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{
			SubscribeID:  subID,
			MediaRelPath: "Movies/Oppenheimer (2023)/Oppenheimer.2160p.REMUX.mkv",
		}); err != nil {
			t.Fatal(err)
		}
		if got, _ := sb.repo.GetSubscribe(ctx, subID); got != nil {
			t.Fatalf("未开洗版电影入库后应自动归档删除，仍存在: %+v", got)
		}
		hist, err := sb.db.ListSubscribeHistory(ctx, "电影", 1, 10)
		if err != nil || len(hist) != 1 {
			t.Fatalf("归档后应写入 subscribehistory，实际 len=%d err=%v", len(hist), err)
		}
		if sb.events.Count(domain.EventSubscribeComplete) != 1 {
			t.Fatalf("应发布 EventSubscribeComplete")
		}
	})

	t.Run("A02_TVSequentialTrackAndArchive", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, err := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "三体", Year: "2024", Type: domain.MediaTypeTV, TMDBID: 108545, Season: 1, TotalEpisode: 3, StartEpisode: 1,
		}, true, false)
		if err != nil {
			t.Fatal(err)
		}
		for ep := 1; ep <= 3; ep++ {
			r, err := sb.chain.ExecuteSubscribeSearch(ctx, subID, "manual", []indexer.SearchResultItem{
				mkCand(fmt.Sprintf("Three.Body.S01E%02d.1080p.WEB-DL", ep), fmt.Sprintf("tb_e%d", ep),
					&domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(ep), ResourcePix: "1080p", ResourceType: "WEB-DL"}),
			})
			if err != nil || r.SelectedCount != 1 {
				t.Fatalf("E%02d 应选中 1 条: %+v err=%v", ep, r, err)
			}
			_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID, Season: 1, Episodes: []int{ep}})
		}
		if got, _ := sb.repo.GetSubscribe(ctx, subID); got != nil {
			t.Fatalf("3 集全部入库后应自动归档，实际仍留存: %+v", got)
		}
		if sb.events.Count(domain.EventSubscribeComplete) != 1 {
			t.Fatalf("剧集集齐归档应发布 EventSubscribeComplete")
		}
	})

	t.Run("A03_StartEpisodeSkipsEarlierAndNoFalseUpgrade", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, err := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "中途追更剧", Type: domain.MediaTypeTV, Season: 1, TotalEpisode: 8, StartEpisode: 5, BestVersion: true,
		}, true, false)
		if err != nil {
			t.Fatal(err)
		}
		r, err := sb.chain.ExecuteSubscribeSearch(ctx, subID, "manual", []indexer.SearchResultItem{
			mkCand("MidShow.S01E01.2160p.REMUX", "mid_e1", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "2160p", ResourceType: "REMUX"}),
			mkCand("MidShow.S01E04.2160p.REMUX", "mid_e4", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(4), ResourcePix: "2160p", ResourceType: "REMUX"}),
			mkCand("MidShow.S01E05.1080p.WEB-DL", "mid_e5", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(5), ResourcePix: "1080p", ResourceType: "WEB-DL"}),
		})
		if err != nil {
			t.Fatal(err)
		}
		if r.SelectedCount != 1 || len(sb.disp.SnapshotDispatched()) != 1 || sb.disp.SnapshotDispatched()[0].Hash != "mid_e5" {
			t.Fatalf("StartEpisode=5 时即使开启洗版也必须跳过 E01/E04 只下 E05，实际 round=%+v disp=%+v", r, sb.disp.SnapshotDispatched())
		}
	})

	t.Run("A04_EpisodeOffsetSubtraction", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, err := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "偏移番剧", Type: domain.MediaTypeTV, Season: 2, TotalEpisode: 12, StartEpisode: 1, EpisodeOffset: "EP-12",
		}, true, false)
		if err != nil {
			t.Fatal(err)
		}
		// 种子标注 S02E13/S02E14（绝对集数）以及非法偏移后 <=0 的 E12
		r, err := sb.chain.ExecuteSubscribeSearch(ctx, subID, "manual", []indexer.SearchResultItem{
			mkCand("OffsetAnime.S02E12.1080p.WEB-DL", "off_e12", &domain.ParsedMedia{BeginSeason: ptrInt(2), BeginEpisode: ptrInt(12), ResourcePix: "1080p", ResourceType: "WEB-DL"}),
			mkCand("OffsetAnime.S02E13.1080p.WEB-DL", "off_e13", &domain.ParsedMedia{BeginSeason: ptrInt(2), BeginEpisode: ptrInt(13), ResourcePix: "1080p", ResourceType: "WEB-DL"}),
			mkCand("OffsetAnime.S02E14.1080p.WEB-DL", "off_e14", &domain.ParsedMedia{BeginSeason: ptrInt(2), BeginEpisode: ptrInt(14), ResourcePix: "1080p", ResourceType: "WEB-DL"}),
		})
		if err != nil || r.SelectedCount != 2 {
			t.Fatalf("EP-12 偏移后应跳过 E12(->0) 并精准命中 E13(->1)、E14(->2)，实际 %+v err=%v", r, err)
		}
		leases := sb.chain.ActiveLeasesSnapshot()
		var eps []int
		for _, l := range leases {
			eps = append(eps, l.Key.Episode)
		}
		slices.Sort(eps)
		if !reflect.DeepEqual(eps, []int{1, 2}) {
			t.Fatalf("偏移后的在途租约集号应为 [1 2]，实际 %v", eps)
		}
	})

	t.Run("A05_EpisodeOffsetAdditionAndLinear", func(t *testing.T) {
		if got, ok := evalEpisodeOffsetFormula("EP+1", 3); !ok || got != 4 {
			t.Fatalf("EP+1(3) 应为 4，实际 %d ok=%v", got, ok)
		}
		if got, ok := evalEpisodeOffsetFormula("2*EP-1", 3); !ok || got != 5 {
			t.Fatalf("2*EP-1(3) 应为 5，实际 %d ok=%v", got, ok)
		}
		if got, ok := evalEpisodeOffsetFormula("-10", 15); !ok || got != 5 {
			t.Fatalf("-10(15) 应为 5，实际 %d ok=%v", got, ok)
		}
		if got, ok := evalEpisodeOffsetFormula("EP*2+2", 2); !ok || got != 6 {
			t.Fatalf("EP*2+2(2) 应为 6，实际 %d ok=%v", got, ok)
		}
		// 非法表达式不崩溃安全退回原值
		if got := applyEpisodeOffset("invalid??", []int{3, 4}); !reflect.DeepEqual(got, []int{3, 4}) {
			t.Fatalf("非法偏移表达式应安全回退原集号，实际 %v", got)
		}
	})

	t.Run("A06_SeasonPackCoverageAndFoldSingles", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "合集剧", Type: domain.MediaTypeTV, Season: 1, TotalEpisode: 6, StartEpisode: 1,
		}, true, false)
		r, err := sb.chain.ExecuteSubscribeSearch(ctx, subID, "manual", []indexer.SearchResultItem{
			mkCand("PackShow.S01.Complete.2160p.WEB-DL", "pack_all", &domain.ParsedMedia{BeginSeason: ptrInt(1), ResourcePix: "2160p", ResourceType: "WEB-DL"}),
			mkCand("PackShow.S01E01.2160p.WEB-DL", "pack_e1", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "2160p", ResourceType: "WEB-DL"}),
			mkCand("PackShow.S01E02.2160p.WEB-DL", "pack_e2", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(2), ResourcePix: "2160p", ResourceType: "WEB-DL"}),
		})
		if err != nil || !r.SeasonPackUsed || r.SelectedCount != 1 || r.FoldedBySeasonPack != 2 {
			t.Fatalf("同轮合集应折叠 2 条单集仅下全季包: %+v err=%v", r, err)
		}
		if len(sb.chain.ActiveLeasesSnapshot()) != 6 {
			t.Fatalf("全季包应为 1..6 集建立 6 条在途租约，实际 %d", len(sb.chain.ActiveLeasesSnapshot()))
		}
	})

	t.Run("A07_SkipAlreadyIngestedEpisodes", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "跳过已入库剧", Type: domain.MediaTypeTV, Season: 1, TotalEpisode: 3, StartEpisode: 1, BestVersion: false,
		}, true, false)
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID, Season: 1, Episodes: []int{1, 2}})

		r, err := sb.chain.ExecuteSubscribeSearch(ctx, subID, "manual", []indexer.SearchResultItem{
			mkCand("SkipShow.S01E01.2160p.REMUX", "skip_e1", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "2160p", ResourceType: "REMUX"}),
			mkCand("SkipShow.S01E02.2160p.REMUX", "skip_e2", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(2), ResourcePix: "2160p", ResourceType: "REMUX"}),
			mkCand("SkipShow.S01E03.1080p.WEB-DL", "skip_e3", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(3), ResourcePix: "1080p", ResourceType: "WEB-DL"}),
		})
		if err != nil || r.SelectedCount != 1 || r.CoveredExisting != 2 {
			t.Fatalf("未开洗版时应跳过已入库 E01/E02 只下 E03，实际 %+v err=%v", r, err)
		}
	})

	t.Run("A08_CrossSeasonAndS00Isolation", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subS1, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "季隔离剧", Type: domain.MediaTypeTV, Season: 1, TotalEpisode: 4, StartEpisode: 1,
		}, true, false)
		r, err := sb.chain.ExecuteSubscribeSearch(ctx, subS1, "manual", []indexer.SearchResultItem{
			mkCand("IsoShow.S00E01.1080p.WEB-DL", "iso_s0", &domain.ParsedMedia{BeginSeason: ptrInt(0), BeginEpisode: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL"}),
			mkCand("IsoShow.S02E01.1080p.WEB-DL", "iso_s2", &domain.ParsedMedia{BeginSeason: ptrInt(2), BeginEpisode: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL"}),
			mkCand("IsoShow.S01E01.1080p.WEB-DL", "iso_s1", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL"}),
		})
		if err != nil || r.SelectedCount != 1 || r.RejectedL1Count != 2 {
			t.Fatalf("S01 订阅必须拦截 S00 特别篇与 S02 只选 S01，实际 %+v err=%v", r, err)
		}
	})

	t.Run("A09_ExcludeReleaseGroupAndVariantGuard", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name:                "综艺变体测试",
			Type:                domain.MediaTypeTV,
			Season:              1,
			TotalEpisode:        4,
			StartEpisode:        1,
			Exclude:             "预告|花絮",
			ReleaseGroup:        "ADWeb|HHWEB",
			IncludeVariants:     true,
			IncludeVariantTypes: []string{"Plus"},
		}, true, false)
		r, err := sb.chain.ExecuteSubscribeSearch(ctx, subID, "manual", []indexer.SearchResultItem{
			mkCand("Show.S01E01.预告.1080p.WEB-DL-ADWeb", "v_exc", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL", ResourceTeam: "ADWeb"}),
			mkCand("Show.S01E01.1080p.WEB-DL-Other", "v_rg", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL", ResourceTeam: "Other"}),
			mkCand("Show.S01E01.Pure.1080p.WEB-DL-ADWeb", "v_pure", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ContentVariant: domain.VariantPure, ResourcePix: "1080p", ResourceType: "WEB-DL", ResourceTeam: "ADWeb"}),
			mkCand("Show.S01E01.Plus.1080p.WEB-DL-ADWeb", "v_plus", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ContentVariant: domain.VariantPlus, ResourcePix: "1080p", ResourceType: "WEB-DL", ResourceTeam: "ADWeb"}),
		})
		if err != nil || r.SelectedCount != 1 || r.RejectedL1Count != 3 {
			t.Fatalf("排除/官组/变体白名单过滤异常: %+v err=%v", r, err)
		}
		if sb.disp.SnapshotDispatched()[0].Hash != "v_plus" {
			t.Fatalf("应仅放行白名单 Plus 变体 ADWeb，实际 %+v", sb.disp.SnapshotDispatched())
		}
	})

	t.Run("A10_BackfillOnFirstDownloadAndDBRoundTrip", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "回填持久化剧", Type: domain.MediaTypeTV, Season: 1, TotalEpisode: 4, StartEpisode: 1,
			BackfillOnFirstDL: true, BestVersion: false,
		}, true, false)
		r1, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "immediate", []indexer.SearchResultItem{
			mkCand("BF.S01E01.1080p.WEB-DL-Enc@ADWeb", "bf_1", &domain.ParsedMedia{
				BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL",
				ReleaseGroupSource: "Enc@ADWeb", ResourceTeam: "ADWeb",
			}),
		})
		if r1.SelectedCount != 1 {
			t.Fatalf("首轮应命中: %+v", r1)
		}
		loaded, _ := sb.repo.GetSubscribe(ctx, subID)
		if loaded.Include != "Enc@ADWeb" || loaded.Resolution != "1080p" || loaded.Quality != "WEB-DL" {
			t.Fatalf("SQLite 回读自动回填字段异常: inc=%q res=%q qual=%q", loaded.Include, loaded.Resolution, loaded.Quality)
		}
		// 非洗版模式下锁定回填的官组与规格，拦截其他组
		r2, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "manual", []indexer.SearchResultItem{
			mkCand("BF.S01E02.1080p.WEB-DL-OtherGroup", "bf_2_other", &domain.ParsedMedia{
				BeginSeason: ptrInt(1), BeginEpisode: ptrInt(2), ResourcePix: "1080p", ResourceType: "WEB-DL", ResourceTeam: "OtherGroup",
			}),
		})
		if r2.SelectedCount != 0 || r2.RejectedL1Count != 1 {
			t.Fatalf("非洗版模式应锁定首下回填官组，实际 %+v", r2)
		}
	})

	// =========================================================================
	// 模块 B：洗版全链路（L1/L2/L3、真实 MediaInfo 基线、强放、Hold、整季洗版、顶档归档）（11 例）
	// =========================================================================

	t.Run("B01_L1HardGatesRejectBadCandidates", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "严格门槛电影", Type: domain.MediaTypeMovie, FilterGroups: []string{"strict_l1"},
		}, true, false)
		r, err := sb.chain.ExecuteSubscribeSearch(ctx, subID, "manual", []indexer.SearchResultItem{
			// CAM 淘汰
			mkCand("Film.2026.1080p.CAM.中字", "l1_cam", &domain.ParsedMedia{Type: domain.MediaTypeMovie, ResourcePix: "1080p", ResourceType: "CAM", SubtitleTags: []string{"中字"}}),
			// DVP5 淘汰
			mkCand("Film.2026.2160p.WEB-DL.DV.P5.中字", "l1_dvp5", &domain.ParsedMedia{Type: domain.MediaTypeMovie, ResourcePix: "2160p", ResourceType: "WEB-DL", SubtitleTags: []string{"中字"}}),
			// 否定中字淘汰
			mkCand("Film.2026.2160p.WEB-DL.无中字", "l1_nocn", &domain.ParsedMedia{Type: domain.MediaTypeMovie, ResourcePix: "2160p", ResourceType: "WEB-DL", Negated: domain.NegatedFeatures{NoChineseSub: true}}),
			// H&R 淘汰
			mkCand("Film.2026.2160p.WEB-DL.中字", "l1_hr", &domain.ParsedMedia{Type: domain.MediaTypeMovie, ResourcePix: "2160p", ResourceType: "WEB-DL", SubtitleTags: []string{"中字"}}, func(t *domain.TorrentInfo) { t.HitAndRun = true }),
			// 低做种淘汰 (<5)
			mkCand("Film.2026.2160p.WEB-DL.中字", "l1_seed", &domain.ParsedMedia{Type: domain.MediaTypeMovie, ResourcePix: "2160p", ResourceType: "WEB-DL", SubtitleTags: []string{"中字"}}, func(t *domain.TorrentInfo) { t.Seeders = 2 }),
			// 体积过小淘汰 (<1GB)
			mkCand("Film.2026.2160p.WEB-DL.中字", "l1_small", &domain.ParsedMedia{Type: domain.MediaTypeMovie, ResourcePix: "2160p", ResourceType: "WEB-DL", SubtitleTags: []string{"中字"}}, func(t *domain.TorrentInfo) { t.Size = 300 * 1024 * 1024 }),
			// 合规种放行
			mkCand("Film.2026.2160p.WEB-DL.HDR10.DV.中字", "l1_ok", &domain.ParsedMedia{Type: domain.MediaTypeMovie, ResourcePix: "2160p", ResourceType: "WEB-DL", SubtitleTags: []string{"中字"}}, func(t *domain.TorrentInfo) { t.Size = 8 * 1024 * 1024 * 1024; t.Seeders = 30 }),
		})
		if err != nil || r.SelectedCount != 1 || r.RejectedL1Count != 6 {
			t.Fatalf("L1 硬门槛应淘汰 6 条放行 1 条，实际 %+v err=%v", r, err)
		}
		if sb.disp.SnapshotDispatched()[0].Hash != "l1_ok" {
			t.Fatalf("应仅推送 l1_ok")
		}
	})

	t.Run("B02_L2CrossTierUnconditionalUpgrade", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "跨档洗版电影", Type: domain.MediaTypeMovie, BestVersion: true, UpgradeMinDelta: 200, FilterGroups: []string{"default"},
		}, true, false)
		// 先入库 1080p WEB-DL（Tier 3）
		r1, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "immediate", []indexer.SearchResultItem{
			mkCand("Cross.2026.1080p.WEB-DL.中字.特效字幕", "cross_1080", &domain.ParsedMedia{
				Type: domain.MediaTypeMovie, ResourcePix: "1080p", ResourceType: "WEB-DL", SubtitleTags: []string{"中字", "特效字幕"},
			}),
		})
		if r1.SelectedCount != 1 {
			t.Fatalf("首下失败: %+v", r1)
		}
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID})

		// 即使 UpgradeMinDelta=200 且新种无 L3 加分，4K WEB-DL（Tier 1）仍跨高档无条件洗版！
		r2, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "rss", []indexer.SearchResultItem{
			mkCand("Cross.2026.2160p.WEB-DL.H265", "cross_4k", &domain.ParsedMedia{
				Type: domain.MediaTypeMovie, ResourcePix: "2160p", ResourceType: "WEB-DL",
			}),
		})
		if r2.SelectedCount != 1 {
			t.Fatalf("L2 跨高档应无条件洗版，实际 %+v", r2)
		}
	})

	t.Run("B03_L3SameTierDeltaBlockAndAllow", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "同档分差电影", Type: domain.MediaTypeMovie, BestVersion: true, UpgradeMinDelta: 20, FilterGroups: []string{"default"},
		}, true, false)
		// 先入库 Tier 1 (4K WEB-DL, L3=0)
		_, _ = sb.chain.ExecuteSubscribeSearch(ctx, subID, "immediate", []indexer.SearchResultItem{
			mkCand("Delta.2026.2160p.WEB-DL.H265", "delta_base", &domain.ParsedMedia{
				Type: domain.MediaTypeMovie, ResourcePix: "2160p", ResourceType: "WEB-DL",
			}),
		})
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID})

		// 同档仅加 Atmos (+10 < 20) -> 应被 rejected_delta 拦截！
		rBlock, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "rss", []indexer.SearchResultItem{
			mkCand("Delta.2026.2160p.WEB-DL.Atmos.H265", "delta_small", &domain.ParsedMedia{
				Type: domain.MediaTypeMovie, ResourcePix: "2160p", ResourceType: "WEB-DL", AudioTags: []string{"Atmos"},
			}),
		})
		if rBlock.SelectedCount != 0 || rBlock.DeltaInsufficient != 1 {
			t.Fatalf("同档分差 10 < 20 应被拦截，实际 %+v", rBlock)
		}

		// 同档加 中字(+15) + 特效(+15) = +30 >= 20 -> 放行洗版！
		rAllow, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "rss", []indexer.SearchResultItem{
			mkCand("Delta.2026.2160p.WEB-DL.简繁特效字幕.H265", "delta_big", &domain.ParsedMedia{
				Type: domain.MediaTypeMovie, ResourcePix: "2160p", ResourceType: "WEB-DL", SubtitleTags: []string{"中字", "特效字幕"},
			}),
		})
		if rAllow.SelectedCount != 1 {
			t.Fatalf("同档分差 30 >= 20 应放行洗版，实际 %+v", rAllow)
		}
	})

	t.Run("B04_RealMediaInfoBaselineProtectionAndExternalSub", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t, func(s *subscribeSandbox) {
			s.subChecker = func(_ context.Context, rel string) (bool, bool) {
				return strings.Contains(rel, "extsub"), strings.Contains(rel, "extsub")
			}
		})
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "真实探头保护剧", Type: domain.MediaTypeTV, Season: 1, TotalEpisode: 2, StartEpisode: 1,
			BestVersion: true, UpgradeMinDelta: 20, FilterGroups: []string{"default"},
		}, true, false)
		relPath := domain.MediaRelPath("TV/Real/S01E01.REMUX.extsub.mkv")
		if err := sb.db.UpsertStrmMediaInfo(ctx, &domain.StrmMediaInfo{
			StorageSlug:  "u115",
			MediaKey:     "pc-real-b04",
			MediaRelPath: relPath.String(),
			ProbeStatus:  "ready",
			VideoRange:   "DoVi",
			DVProfile:    "DVP8",
			Streams: []domain.MediaStream{
				{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160, DVProfile: 8, VideoRange: "DoVi"},
				{Type: "Audio", Codec: "truehd", Language: "chi", Title: "国语 Atmos"},
			},
		}); err != nil {
			t.Fatal(err)
		}
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{
			SubscribeID: subID, Season: 1, Episodes: []int{1}, MediaRelPath: relPath,
		})
		// 验证真实基线识别到了外挂特效中字，保护已入库 4K REMUX DVP8 + 国语 Atmos + 外挂特效中字
		enc, l3, usedReal := sb.chain.EvaluateExistingMediaBaseline(ctx, func() *SubscribeRecord {
			s, _ := sb.repo.GetSubscribe(ctx, subID)
			return s
		}(), "default", 1)
		if !usedReal || l3 < 50 || enc <= 0 {
			t.Fatalf("应命中真实 MediaInfo + 外挂特效中字基线，实际 usedReal=%v l3=%d enc=%d", usedReal, l3, enc)
		}
		// 同样是 4K REMUX 但仅带普通中字无外挂特效 -> 必须被真实基线拦下
		r, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "rss", []indexer.SearchResultItem{
			mkCand("Real.S01E01.2160p.REMUX.中字", "b04_worse", &domain.ParsedMedia{
				BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "2160p", ResourceType: "REMUX", SubtitleTags: []string{"中字"},
			}),
		})
		if r.SelectedCount != 0 || r.DeltaInsufficient != 1 {
			t.Fatalf("真实 MediaInfo + 外挂字幕基线应拦下更差 REMUX，实际 %+v", r)
		}
	})

	t.Run("B05_RealMediaInfoUpgradeRecomputesPriority", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "探头重算剧", Type: domain.MediaTypeTV, Season: 1, TotalEpisode: 3, StartEpisode: 1,
			BestVersion: true, FilterGroups: []string{"default"},
		}, true, false)
		lowRel := domain.MediaRelPath("TV/Recomp/S01E01.1080p.WEB-DL.mkv")
		highRel := domain.MediaRelPath("TV/Recomp/S01E01.2160p.REMUX.mkv")
		_ = sb.db.UpsertStrmMediaInfo(ctx, &domain.StrmMediaInfo{
			StorageSlug: "local", MediaKey: "k-low", MediaRelPath: lowRel.String(), ProbeStatus: "ready",
			Streams: []domain.MediaStream{{Type: "Video", Codec: "h264", Width: 1920, Height: 1080}},
		})
		_ = sb.db.UpsertStrmMediaInfo(ctx, &domain.StrmMediaInfo{
			StorageSlug: "local", MediaKey: "k-high", MediaRelPath: highRel.String(), ProbeStatus: "ready",
			VideoRange: "DoVi", DVProfile: "DVP8",
			Streams: []domain.MediaStream{
				{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160, DVProfile: 8, VideoRange: "DoVi"},
				{Type: "Subtitle", Codec: "ass", Language: "chi", Title: "特效中字"},
			},
		})
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID, Season: 1, Episodes: []int{1}, MediaRelPath: lowRel})
		s1, _ := sb.repo.GetSubscribe(ctx, subID)
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID, Season: 1, Episodes: []int{1}, MediaRelPath: highRel})
		s2, _ := sb.repo.GetSubscribe(ctx, subID)
		if s2.EpisodePriority["1"] <= s1.EpisodePriority["1"] || s2.ExistingRelPaths[1] != highRel.String() {
			t.Fatalf("洗版后应更新真实优先级与路径: before=%d after=%d rel=%q", s1.EpisodePriority["1"], s2.EpisodePriority["1"], s2.ExistingRelPaths[1])
		}
	})

	t.Run("B06_ForceApproveCandidateByIDAndDecisionPersistence", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "强放电影", Type: domain.MediaTypeMovie, FilterGroups: []string{"strict_l1"},
		}, true, false)
		r1, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "manual", []indexer.SearchResultItem{
			mkCand("ForceFilm.2026.1080p.CAM", "force_cam_hash", &domain.ParsedMedia{Type: domain.MediaTypeMovie, ResourcePix: "1080p", ResourceType: "CAM"}),
		})
		if r1.RejectedL1Count != 1 || len(r1.Candidates) != 1 {
			t.Fatalf("期望被 L1 拒绝 1 条: %+v", r1)
		}
		candID := r1.Candidates[0].CandidateID
		h, err := sb.chain.ForceApproveCandidate(ctx, subID, candID)
		if err != nil || h != "force_cam_hash" {
			t.Fatalf("ForceApproveCandidate 失败: h=%q err=%v", h, err)
		}
		after, _ := sb.repo.GetSubscribe(ctx, subID)
		if after.DecisionSummary == nil || len(after.DecisionSummary.Rounds) != 2 || after.DecisionSummary.Rounds[1].Trigger != "force_approve" {
			t.Fatalf("强制放行后应保留历史轮次并追加 force_approve 轮次: %+v", after.DecisionSummary)
		}
	})

	t.Run("B07_HoldForBestVersionTransition", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "完结待机剧", Type: domain.MediaTypeTV, Season: 1, TotalEpisode: 2, StartEpisode: 1,
			BestVersion: true, HoldForBestVersion: true, FilterGroups: []string{"default"},
		}, true, false)
		// 1080p WEB-DL（Tier 3）集齐 2 集 -> 不归档，进入 State='H'
		_, _ = sb.chain.ExecuteSubscribeSearch(ctx, subID, "immediate", []indexer.SearchResultItem{
			mkCand("Hold.S01E01.1080p.WEB-DL", "hold_e1", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL"}),
			mkCand("Hold.S01E02.1080p.WEB-DL", "hold_e2", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(2), ResourcePix: "1080p", ResourceType: "WEB-DL"}),
		})
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID, Season: 1, Episodes: []int{1, 2}})
		sub, _ := sb.repo.GetSubscribe(ctx, subID)
		if sub == nil || sub.State != SubscribeStateHold || sub.DecisionSummary == nil || !sub.DecisionSummary.HoldMode {
			t.Fatalf("1080p 集齐且开 HoldForBestVersion 应切入 H 待机态，实际 %+v", sub)
		}
	})

	t.Run("B08_BestVersionFullRejectsSingleAcceptsPack", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "整季洗版剧", Type: domain.MediaTypeTV, Season: 1, TotalEpisode: 2, StartEpisode: 1,
			BestVersion: true, BestVersionFull: true, HoldForBestVersion: true, FilterGroups: []string{"default"},
		}, true, false)
		_, _ = sb.chain.ExecuteSubscribeSearch(ctx, subID, "immediate", []indexer.SearchResultItem{
			mkCand("FullWash.S01E01.1080p.WEB-DL", "fw_e1", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL"}),
			mkCand("FullWash.S01E02.1080p.WEB-DL", "fw_e2", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(2), ResourcePix: "1080p", ResourceType: "WEB-DL"}),
		})
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID, Season: 1, Episodes: []int{1, 2}})

		// 集齐后仅洗全季整包：高分单集必须拦截
		rSingle, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "rss", []indexer.SearchResultItem{
			mkCand("FullWash.S01E01.2160p.REMUX", "fw_s_remux", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "2160p", ResourceType: "REMUX"}),
		})
		if rSingle.SelectedCount != 0 || rSingle.CoveredExisting != 1 {
			t.Fatalf("BestVersionFull 应拦截零散单集洗版，实际 %+v", rSingle)
		}
		// 全季 REMUX 合集包必须放行洗版
		rPack, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "rss", []indexer.SearchResultItem{
			mkCand("FullWash.S01.Complete.2160p.REMUX", "fw_pack_remux", &domain.ParsedMedia{BeginSeason: ptrInt(1), ResourcePix: "2160p", ResourceType: "REMUX"}),
		})
		if rPack.SelectedCount != 1 || !rPack.SeasonPackUsed {
			t.Fatalf("BestVersionFull 应放行全季合集包洗版，实际 %+v", rPack)
		}
	})

	t.Run("B09_TopTierReachedAutoArchiveMovie", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "顶档自动归档电影", Type: domain.MediaTypeMovie, BestVersion: true, UpgradeMinDelta: 15,
			FilterGroups: []string{"top_archive_profile"},
		}, true, false)
		// 第一轮：Tier 0 (4K REMUX) 无 DV 无中字（L3=0，maxPossibleL3=35，差 35 >= 15）-> 未封顶，不能归档！
		r1, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "immediate", []indexer.SearchResultItem{
			mkCand("TopMov.2026.2160p.REMUX.H265", "top_m1", &domain.ParsedMedia{Type: domain.MediaTypeMovie, ResourcePix: "2160p", ResourceType: "REMUX"}),
		})
		if r1.SelectedCount != 1 {
			t.Fatal("首下应选中")
		}
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID})
		if got, _ := sb.repo.GetSubscribe(ctx, subID); got == nil {
			t.Fatalf("Tier 0 无 L3 满配时尚存在同档洗版空间，不应过早归档")
		}
		// 第二轮：洗版为 Tier 0 + DV P8 + 中字（L3=35，剩余空间 0 < 15）-> 数学封顶自动归档！
		r2, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "rss", []indexer.SearchResultItem{
			mkCand("TopMov.2026.2160p.REMUX.DV.P8.HDR10.中字.H265", "top_m2", &domain.ParsedMedia{
				Type: domain.MediaTypeMovie, ResourcePix: "2160p", ResourceType: "REMUX", SubtitleTags: []string{"中字"},
			}),
		})
		if r2.SelectedCount != 1 {
			t.Fatalf("应选中顶档满配洗版源: %+v", r2)
		}
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID})
		if got, _ := sb.repo.GetSubscribe(ctx, subID); got != nil {
			t.Fatalf("达到数学顶档封顶后应自动归档，实际仍留存: %+v", got)
		}
		if sb.events.Count(domain.EventSubscribeComplete) != 1 {
			t.Fatalf("顶档自动归档应发布 EventSubscribeComplete")
		}
	})

	t.Run("B10_TopTierReachedAutoArchiveTVFromHold", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "待机升顶档剧", Type: domain.MediaTypeTV, Season: 1, TotalEpisode: 2, StartEpisode: 1,
			BestVersion: true, HoldForBestVersion: true, UpgradeMinDelta: 15, FilterGroups: []string{"top_archive_profile"},
		}, true, false)
		// 1080p 集齐 -> 进 Hold
		_, _ = sb.chain.ExecuteSubscribeSearch(ctx, subID, "immediate", []indexer.SearchResultItem{
			mkCand("HoldTop.S01.Complete.1080p.WEB-DL", "ht_1080", &domain.ParsedMedia{BeginSeason: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL"}),
		})
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID, Season: 1, Episodes: []int{1, 2}})
		subH, _ := sb.repo.GetSubscribe(ctx, subID)
		if subH == nil || subH.State != SubscribeStateHold {
			t.Fatalf("应先进入 H 待机态，实际 %+v", subH)
		}
		// 全季 4K REMUX + DV P8 + 中字洗版入库 -> 全集数学封顶自动归档！
		_, _ = sb.chain.ExecuteSubscribeSearch(ctx, subID, "rss", []indexer.SearchResultItem{
			mkCand("HoldTop.S01.Complete.2160p.REMUX.DV.P8.HDR10.中字", "ht_top", &domain.ParsedMedia{
				BeginSeason: ptrInt(1), ResourcePix: "2160p", ResourceType: "REMUX", SubtitleTags: []string{"中字"},
			}),
		})
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID, Season: 1, Episodes: []int{1, 2}})
		if got, _ := sb.repo.GetSubscribe(ctx, subID); got != nil {
			t.Fatalf("Hold 态洗版全集达顶档后应自动归档，实际 %+v", got)
		}
	})

	t.Run("B11_ExplicitTopTierNoteAutoArchive", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "显式封顶标记电影", Type: domain.MediaTypeMovie, BestVersion: true, HoldForBestVersion: true,
			Note: map[string]any{"top_tier_reached": true},
		}, true, false)
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID})
		if got, _ := sb.repo.GetSubscribe(ctx, subID); got != nil {
			t.Fatalf("显式 top_tier_reached=true 应自动归档，实际 %+v", got)
		}
	})

	// =========================================================================
	// 模块 C：多版本并行追更（4K DV + 1080p 中字 / 双字幕组 / 独立回消 / 全齐归档）（8 例）
	// =========================================================================

	t.Run("C01_DualVersion4KDVAnd1080pCNParallelDispatch", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, err := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "双版本并行剧", Type: domain.MediaTypeTV, Season: 1, TotalEpisode: 2, StartEpisode: 1,
			VersionMode: "all",
			VersionRules: []VersionRule{
				{VersionID: "v-4k-dv", Name: "4K DV收藏", FilterGroups: []string{"4k_dv_only"}, Downloader: "qb-4k", SavePath: "/dl/4k"},
				{VersionID: "v-1080-cn", Name: "1080p中字", FilterGroups: []string{"1080p_cn_only"}, Downloader: "qb-1080", SavePath: "/dl/1080"},
			},
		}, true, false)
		if err != nil {
			t.Fatal(err)
		}
		r, err := sb.chain.ExecuteSubscribeSearch(ctx, subID, "immediate", []indexer.SearchResultItem{
			mkCand("Dual.S01E01.2160p.WEB-DL.DV.HDR10.H265", "dual_4k_e1", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "2160p", ResourceType: "WEB-DL"}),
			mkCand("Dual.S01E01.1080p.WEB-DL.中字.H264", "dual_1080_e1", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL", SubtitleTags: []string{"中字"}}),
		})
		if err != nil || r.SelectedCount != 2 {
			t.Fatalf("双版本应同时精准命中 2 条独立种子，实际 %+v err=%v", r, err)
		}
		disps := sb.disp.SnapshotDispatched()
		if len(disps) != 2 {
			t.Fatalf("应推送 2 次，实际 %d", len(disps))
		}
		byVer := map[string]dispatchedRecord{}
		for _, d := range disps {
			byVer[d.VersionID] = d
		}
		if byVer["v-4k-dv"].Hash != "dual_4k_e1" || byVer["v-4k-dv"].Downloader != "qb-4k" || byVer["v-4k-dv"].SavePath != "/dl/4k" {
			t.Fatalf("4K 版本推送目标异常: %+v", byVer["v-4k-dv"])
		}
		if byVer["v-1080-cn"].Hash != "dual_1080_e1" || byVer["v-1080-cn"].Downloader != "qb-1080" || byVer["v-1080-cn"].SavePath != "/dl/1080" {
			t.Fatalf("1080p 版本推送目标异常: %+v", byVer["v-1080-cn"])
		}
	})

	t.Run("C02_DualReleaseGroupIndependentProgress", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "双字幕组番", Type: domain.MediaTypeTV, Season: 1, TotalEpisode: 2, StartEpisode: 1,
			VersionMode: "all",
			VersionRules: []VersionRule{
				{VersionID: "v-ani", Name: "ANi", ReleaseGroup: "ANi", SavePath: "/dl/ani"},
				{VersionID: "v-loli", Name: "LoliHouse", ReleaseGroup: "LoliHouse", SavePath: "/dl/loli"},
			},
		}, true, false)
		r, err := sb.chain.ExecuteSubscribeSearch(ctx, subID, "manual", []indexer.SearchResultItem{
			mkCand("[ANi] Anime - S01E01 [1080p WEB-DL]", "ani_e1", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL", ResourceTeam: "ANi"}),
			mkCand("[LoliHouse] Anime - S01E01 [1080p WEB-DL]", "loli_e1", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL", ResourceTeam: "LoliHouse"}),
		})
		if err != nil || r.SelectedCount != 2 {
			t.Fatalf("双字幕组应并行命中各 1 条，实际 %+v err=%v", r, err)
		}
	})

	t.Run("C03_SingleVersionIngestOnlyClearsOwnVersion", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "独立回消番", Type: domain.MediaTypeTV, Season: 1, TotalEpisode: 2, StartEpisode: 1,
			VersionMode: "all",
			VersionRules: []VersionRule{
				{VersionID: "v-ani", Name: "ANi", ReleaseGroup: "ANi"},
				{VersionID: "v-loli", Name: "LoliHouse", ReleaseGroup: "LoliHouse"},
			},
		}, true, false)
		// 仅 ANi E01 入库
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{
			SubscribeID: subID, Season: 1, Episodes: []int{1}, VersionID: "v-ani",
		})
		sub, _ := sb.repo.GetSubscribe(ctx, subID)
		if !reflect.DeepEqual(sub.VersionProgress["v-ani"].CompletedEpisodes, []int{1}) || len(sub.VersionProgress["v-loli"].CompletedEpisodes) != 0 {
			t.Fatalf("单版本回消串扰: %+v", sub.VersionProgress)
		}
		// 下轮同时来 ANi E01 和 LoliHouse E01 -> ANi E01 必须跳过，LoliHouse E01 必须命中！
		r, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "manual", []indexer.SearchResultItem{
			mkCand("[ANi] Show S01E01 1080p WEB-DL", "ani_dup", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL", ResourceTeam: "ANi"}),
			mkCand("[LoliHouse] Show S01E01 1080p WEB-DL", "loli_need", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL", ResourceTeam: "LoliHouse"}),
		})
		if r.SelectedCount != 1 || sb.disp.SnapshotDispatched()[0].Hash != "loli_need" || sb.disp.SnapshotDispatched()[0].VersionID != "v-loli" {
			t.Fatalf("仅 v-loli 应继续追 E01，实际 round=%+v disp=%+v", r, sb.disp.SnapshotDispatched())
		}
	})

	t.Run("C04_AllVersionsCompleteBeforeArchive", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "全版本齐归档", Type: domain.MediaTypeTV, Season: 1, TotalEpisode: 2, StartEpisode: 1,
			VersionMode: "all",
			VersionRules: []VersionRule{
				{VersionID: "v1", Name: "V1", ReleaseGroup: "G1"},
				{VersionID: "v2", Name: "V2", ReleaseGroup: "G2"},
			},
		}, true, false)
		// V1 全部 2 集集齐 -> 绝不可归档，仍需等 V2
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID, Season: 1, Episodes: []int{1, 2}, VersionID: "v1"})
		mid, _ := sb.repo.GetSubscribe(ctx, subID)
		if mid == nil || mid.LackEpisode != 2 || !mid.VersionProgress["v1"].Completed || mid.VersionProgress["v2"].Completed {
			t.Fatalf("仅 V1 集齐时不应归档: %+v", mid)
		}
		// V2 第 1 集入库 -> 仍缺 1 集
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID, Season: 1, Episodes: []int{1}, VersionID: "v2"})
		mid2, _ := sb.repo.GetSubscribe(ctx, subID)
		if mid2 == nil || mid2.LackEpisode != 1 {
			t.Fatalf("V2 缺第 2 集时 LackEpisode 应为 1，实际 %+v", mid2)
		}
		// V2 第 2 集入库 -> 全部版本集齐，正式归档！
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID, Season: 1, Episodes: []int{2}, VersionID: "v2"})
		if end, _ := sb.repo.GetSubscribe(ctx, subID); end != nil {
			t.Fatalf("全部版本集齐后应归档，实际仍存在: %+v", end)
		}
	})

	t.Run("C05_AnyVersionModeArchivesOnFirstComplete", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "任一版本归档", Type: domain.MediaTypeTV, Season: 1, TotalEpisode: 2, StartEpisode: 1,
			VersionMode: "any",
			VersionRules: []VersionRule{
				{VersionID: "v1", Name: "V1"},
				{VersionID: "v2", Name: "V2"},
			},
		}, true, false)
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID, Season: 1, Episodes: []int{1, 2}, VersionID: "v1"})
		if got, _ := sb.repo.GetSubscribe(ctx, subID); got != nil {
			t.Fatalf("any 模式下首个版本集齐应归档，实际 %+v", got)
		}
	})

	t.Run("C06_DisabledVersionRuleSkipped", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "停用版本隔离", Type: domain.MediaTypeTV, Season: 1, TotalEpisode: 1, StartEpisode: 1,
			VersionMode: "all",
			VersionRules: []VersionRule{
				{VersionID: "v-on", Name: "启用版", Enabled: ptrBool(true), ReleaseGroup: "G1"},
				{VersionID: "v-off", Name: "停用版", Enabled: ptrBool(false), ReleaseGroup: "G2"},
			},
		}, true, false)
		r, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "manual", []indexer.SearchResultItem{
			mkCand("Show.S01E01.1080p.WEB-DL-G2", "off_g2", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL", ResourceTeam: "G2"}),
		})
		if r.SelectedCount != 0 {
			t.Fatalf("停用版本规则不应触发下载，实际 %+v", r)
		}
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID, Season: 1, Episodes: []int{1}, VersionID: "v-on"})
		if got, _ := sb.repo.GetSubscribe(ctx, subID); got != nil {
			t.Fatalf("停用版本不应阻塞唯一启用版本集齐归档: %+v", got)
		}
	})

	t.Run("C07_MultiVersionIndependentUpgradeAndLeaseIsolation", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "多版本租约隔离", Type: domain.MediaTypeTV, Season: 1, TotalEpisode: 2, StartEpisode: 1,
			VersionMode: "all",
			VersionRules: []VersionRule{
				{VersionID: "v-a", Name: "A版", ReleaseGroup: "GA", BestVersion: true, SavePath: "/dl/a"},
				{VersionID: "v-b", Name: "B版", ReleaseGroup: "GB", BestVersion: true, SavePath: "/dl/b"},
			},
		}, true, false)
		// 两版同时下 1080p E01
		_, _ = sb.chain.ExecuteSubscribeSearch(ctx, subID, "immediate", []indexer.SearchResultItem{
			mkCand("IsoL.S01E01.1080p.WEB-DL-GA", "ga_1080", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL", ResourceTeam: "GA"}),
			mkCand("IsoL.S01E01.1080p.WEB-DL-GB", "gb_1080", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL", ResourceTeam: "GB"}),
		})
		// A 版来了 4K REMUX 抢占取消 A 版旧在途 -> 绝不可误取消 B 版的 gb_1080！
		rUp, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "rss", []indexer.SearchResultItem{
			mkCand("IsoL.S01E01.2160p.REMUX-GA", "ga_4k", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "2160p", ResourceType: "REMUX", ResourceTeam: "GA"}),
		})
		if rUp.SelectedCount != 1 {
			t.Fatalf("A 版高优候选应抢占成功: %+v", rUp)
		}
		cancelled := sb.disp.SnapshotCancelled()
		if !reflect.DeepEqual(cancelled, []string{"ga_1080"}) {
			t.Fatalf("仅应取消 A 版旧租约 ga_1080，严禁误取消 B 版，实际 cancelled=%v", cancelled)
		}
	})

	t.Run("C08_MultiVersionTransferFailedOnlyRevokesTargetVersion", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "多版本失败隔离", Type: domain.MediaTypeTV, Season: 1, TotalEpisode: 2, StartEpisode: 1,
			VersionMode: "all",
			VersionRules: []VersionRule{
				{VersionID: "v1", Name: "V1"},
				{VersionID: "v2", Name: "V2"},
			},
		}, true, false)
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID, Season: 1, Episodes: []int{1}, VersionID: "v1"})
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID, Season: 1, Episodes: []int{1}, VersionID: "v2"})
		_ = sb.chain.HandleTransferFailed(ctx, TransferFailedEventPayload{
			SubscribeID: subID, Season: 1, Episodes: []int{1}, VersionID: "v2", DownloadHash: "bad_v2_h", Reason: "校验损坏",
		})
		sub, _ := sb.repo.GetSubscribe(ctx, subID)
		if !reflect.DeepEqual(sub.VersionProgress["v1"].CompletedEpisodes, []int{1}) || len(sub.VersionProgress["v2"].CompletedEpisodes) != 0 {
			t.Fatalf("V2 撤回不应影响 V1 已完成进度: %+v", sub.VersionProgress)
		}
	})

	t.Run("C09_MultiVersionTemporaryExtraEpisodeExpandsBothVersions", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "星穹铁道番剧", Type: domain.MediaTypeTV, TMDBID: 50099, Season: 1, TotalEpisode: 2, StartEpisode: 1,
			VersionMode: "all", HoldForBestVersion: true,
			VersionRules: []VersionRule{
				{VersionID: "v-ani", Name: "ANi", ReleaseGroup: "ANi", BestVersion: true},
				{VersionID: "v-loli", Name: "LoliHouse", ReleaseGroup: "LoliHouse", BestVersion: true},
			},
		}, true, false)
		// 双版本先全部集齐 2 集 -> 进入 Hold
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID, Season: 1, Episodes: []int{1, 2}, VersionID: "v-ani"})
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID, Season: 1, Episodes: []int{1, 2}, VersionID: "v-loli"})
		sHold, _ := sb.repo.GetSubscribe(ctx, subID)
		if sHold == nil || sHold.State != SubscribeStateHold {
			t.Fatalf("双版本集齐后应进入 Hold 态，实际 %+v", sHold)
		}
		// RSS 临时加更流出 E03 (ANi) -> TotalEpisode 扩展至 3，两个版本均重新缺 E03，状态恢复 R
		n, err := sb.chain.ProcessRSSBatch(ctx, []domain.TorrentInfo{
			{Title: "[ANi] 星穹铁道番剧 S01E03 1080p WEB-DL", InfoHash: "mv_extra_ani_e3", SiteName: "Mikan", Seeders: 20},
		})
		if err != nil || n != 1 {
			t.Fatalf("多版本临时加更应命中 ANi E03，实际 n=%d err=%v", n, err)
		}
		after, _ := sb.repo.GetSubscribe(ctx, subID)
		if after.TotalEpisode != 3 || after.State != SubscribeStateRunning || after.VersionProgress["v-loli"].Completed {
			t.Fatalf("多版本加更扩容后双版本应均恢复缺 E03，实际 total=%d state=%q vp=%+v", after.TotalEpisode, after.State, after.VersionProgress)
		}
	})

	// =========================================================================
	// 模块 D：并发、在途租约防重/抢占、整理失败撤回拉黑、死种清理、冷却恢复（7 例）
	// =========================================================================

	t.Run("D01_InFlightLeasePreventsDuplicateDispatch", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "租约防重剧", Type: domain.MediaTypeTV, Season: 1, TotalEpisode: 2, StartEpisode: 1, BestVersion: true,
		}, true, false)
		r1, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "immediate", []indexer.SearchResultItem{
			mkCand("Lease.S01E01.2160p.WEB-DL", "l_v1", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "2160p", ResourceType: "WEB-DL"}),
		})
		if r1.SelectedCount != 1 {
			t.Fatal("首下应成功")
		}
		// 24h 后仍在 48h 租约期内 -> 同档同集禁止重复下
		sb.SetNow(sb.now.Add(24 * time.Hour))
		r2, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "rss", []indexer.SearchResultItem{
			mkCand("Lease.S01E01.2160p.WEB-DL.Another", "l_v2", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "2160p", ResourceType: "WEB-DL"}),
		})
		if r2.SelectedCount != 0 || r2.CoveredInFlight != 1 {
			t.Fatalf("租约期内应拦截同档重复下，实际 %+v", r2)
		}
		// 超过 48h 租约过期 -> 允许重新补下
		sb.SetNow(sb.now.Add(30 * time.Hour))
		r3, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "manual", []indexer.SearchResultItem{
			mkCand("Lease.S01E01.2160p.WEB-DL.Retry", "l_v3", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "2160p", ResourceType: "WEB-DL"}),
		})
		if r3.SelectedCount != 1 {
			t.Fatalf("租约过期后应重新允许下载，实际 %+v", r3)
		}
	})

	t.Run("D02_HigherPriorityPreemptsAndCancelsOldLease", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "抢占取消剧", Type: domain.MediaTypeTV, Season: 1, TotalEpisode: 2, StartEpisode: 1,
		}, true, false)
		_, _ = sb.chain.ExecuteSubscribeSearch(ctx, subID, "immediate", []indexer.SearchResultItem{
			mkCand("Preempt.S01E01.1080p.WEB-DL", "old_1080_hash", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL"}),
		})
		r2, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "rss", []indexer.SearchResultItem{
			mkCand("Preempt.S01E01.2160p.REMUX", "new_4k_hash", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "2160p", ResourceType: "REMUX"}),
		})
		if r2.SelectedCount != 1 {
			t.Fatalf("高优候选应抢占成功: %+v", r2)
		}
		if !reflect.DeepEqual(sb.disp.SnapshotCancelled(), []string{"old_1080_hash"}) {
			t.Fatalf("抢占时必须取消旧低优任务，实际 cancelled=%v", sb.disp.SnapshotCancelled())
		}
	})

	t.Run("D03_TransferFailedRevokesAndBlacklists", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "整理失败撤回剧", Type: domain.MediaTypeTV, Season: 1, TotalEpisode: 1, StartEpisode: 1,
			BestVersion: true, HoldForBestVersion: true,
		}, true, false)
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID, Season: 1, Episodes: []int{1}})
		_ = sb.chain.HandleTransferFailed(ctx, TransferFailedEventPayload{
			SubscribeID: subID, Season: 1, Episodes: []int{1}, DownloadHash: "corrupt_hash_1", Reason: "ffmpeg探头损坏",
		})
		sub, _ := sb.repo.GetSubscribe(ctx, subID)
		if sub.State != SubscribeStateRunning || sub.LackEpisode != 1 || len(sub.CompletedEpisodes) != 0 {
			t.Fatalf("整理失败后应撤回完成集并由 Hold 切回 R: %+v", sub)
		}
		r, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "manual", []indexer.SearchResultItem{
			mkCand("Corrupt.S01E01.2160p.REMUX", "corrupt_hash_1", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "2160p", ResourceType: "REMUX"}),
			mkCand("Healthy.S01E01.1080p.WEB-DL", "healthy_hash_2", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL"}),
		})
		if r.RejectedBlacklist != 1 || r.SelectedCount != 1 || sb.disp.SnapshotDispatched()[0].Hash != "healthy_hash_2" {
			t.Fatalf("应拉黑坏种并顺位换源选中健康种，实际 %+v", r)
		}
	})

	t.Run("D04_ReapStalled6hZeroProgressAndSwapSource", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "死种巡检剧", Type: domain.MediaTypeTV, Season: 1, TotalEpisode: 2, StartEpisode: 1,
		}, true, false)
		_, _ = sb.chain.ExecuteSubscribeSearch(ctx, subID, "immediate", []indexer.SearchResultItem{
			mkCand("Stall.S01E01.1080p.WEB-DL", "dead_6h_hash", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL"}),
		})
		sb.disp.active = []StalledDownloadItem{
			{Downloader: "qb", DownloadHash: "dead_6h_hash", Title: "Dead 7h", Progress: 0, AddedAt: sb.now.UTC().Add(-7 * time.Hour)},
			{Downloader: "qb", DownloadHash: "young_2h_hash", Title: "Young 2h", Progress: 0, AddedAt: sb.now.UTC().Add(-2 * time.Hour)},
			{Downloader: "qb", DownloadHash: "moving_8h_hash", Title: "Moving 8h", Progress: 0.15, AddedAt: sb.now.UTC().Add(-8 * time.Hour)},
		}
		reaped, err := sb.chain.ReapStalledDownloads(ctx)
		if err != nil || !reflect.DeepEqual(reaped, []string{"dead_6h_hash"}) {
			t.Fatalf("应仅回收超 6h 且 0 进度的 dead_6h_hash，实际 %v err=%v", reaped, err)
		}
		if len(sb.chain.ActiveLeasesSnapshot()) != 0 {
			t.Fatalf("死种回收后必须释放其占坑租约")
		}
		if sb.events.Count(domain.EventDownloadFailed) != 1 {
			t.Fatalf("应发布 EventDownloadFailed")
		}
		blocked, _ := sb.repo.IsDownloadBlacklisted(ctx, "dead_6h_hash", sb.now.UTC())
		if !blocked {
			t.Fatalf("死种必须写入 downloadfailure 冷却黑名单")
		}
	})

	t.Run("D05_BlacklistCooldownExpiryRecovers", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "冷却解禁剧", Type: domain.MediaTypeMovie,
		}, true, false)
		_ = sb.chain.HandleTransferFailed(ctx, TransferFailedEventPayload{
			SubscribeID: subID, DownloadHash: "cool_hash", Reason: "网络波动",
		})
		// 冷却期内（第 3 天）被拦截
		sb.SetNow(sb.now.Add(3 * 24 * time.Hour))
		r1, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "manual", []indexer.SearchResultItem{
			mkCand("Cool.2026.1080p.WEB-DL", "cool_hash", &domain.ParsedMedia{Type: domain.MediaTypeMovie, ResourcePix: "1080p", ResourceType: "WEB-DL"}),
		})
		if r1.RejectedBlacklist != 1 || r1.SelectedCount != 0 {
			t.Fatalf("冷却期内应被黑名单拦截: %+v", r1)
		}
		// 冷却期后（第 8 天）自动恢复解禁
		sb.SetNow(sb.now.Add(5 * 24 * time.Hour))
		r2, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "manual", []indexer.SearchResultItem{
			mkCand("Cool.2026.1080p.WEB-DL", "cool_hash", &domain.ParsedMedia{Type: domain.MediaTypeMovie, ResourcePix: "1080p", ResourceType: "WEB-DL"}),
		})
		if r2.RejectedBlacklist != 0 || r2.SelectedCount != 1 {
			t.Fatalf("冷却期结束后应自动解禁并放行，实际 %+v", r2)
		}
	})

	t.Run("D06_ConcurrentSearchAndRebasePreservesDecisionsAndUserEdits", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "并发安全压测剧", Type: domain.MediaTypeTV, Season: 1, TotalEpisode: 10, StartEpisode: 1, UserNote: "初始备注",
		}, true, false)
		// 先模拟外部预写一条历史决策轮次
		s0, _ := sb.repo.GetSubscribe(ctx, subID)
		s0.DecisionSummary = &SubscribeDecisionHistory{
			Rounds: []DecisionRoundSummary{{
				RoundID:    "external-r0",
				Trigger:    "manual",
				TotalFound: 1,
				Candidates: []CandidateDecisionRecord{{CandidateID: "ext-cand-1", Title: "Ext.S01E01", Outcome: "rejected_l1"}},
			}},
		}
		_ = sb.repo.SaveSubscribe(ctx, s0)

		var wg sync.WaitGroup
		for i := 0; i < 6; i++ {
			idx := i + 1
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _ = sb.chain.ExecuteSubscribeSearch(ctx, subID, "rss", []indexer.SearchResultItem{
					mkCand(fmt.Sprintf("Conc.S01E%02d.1080p.WEB-DL", idx), fmt.Sprintf("conc_h_%d", idx),
						&domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(idx), ResourcePix: "1080p", ResourceType: "WEB-DL"}),
				})
			}()
		}
		// 并发更新用户备注与提前更新开关（模拟 PUT）
		wg.Add(1)
		go func() {
			defer wg.Done()
			unlock, err := sb.chain.AcquireSubscribeLock(ctx, subID)
			if err != nil {
				return
			}
			defer unlock()
			cur, _ := sb.repo.GetSubscribe(ctx, subID)
			if cur != nil {
				cur.UserNote = "并发更新后备注"
				cur.EarlyRelease = true
				cur.EarlyReleaseDays = 9
				_ = sb.repo.SaveSubscribe(ctx, cur)
			}
		}()
		wg.Wait()

		final, _ := sb.repo.GetSubscribe(ctx, subID)
		if final.UserNote != "并发更新后备注" || !final.EarlyRelease || final.EarlyReleaseDays != 9 {
			t.Fatalf("并发写前 Rebase 丢失用户编辑字段: note=%q er=%v erd=%d", final.UserNote, final.EarlyRelease, final.EarlyReleaseDays)
		}
		foundExt := false
		for _, rd := range final.DecisionSummary.Rounds {
			if rd.RoundID == "external-r0" {
				foundExt = true
				break
			}
		}
		if !foundExt {
			t.Fatalf("并发写前 Rebase 不应丢失外部已有决策轮次 external-r0")
		}
	})

	t.Run("D07_DecisionSummaryCap20RoundsAnd80Candidates", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "账单裁剪剧", Type: domain.MediaTypeMovie, FilterGroups: []string{"strict_l1"},
		}, true, false)
		cands := make([]indexer.SearchResultItem, 0, 110)
		for i := 0; i < 109; i++ {
			cands = append(cands, mkCand(fmt.Sprintf("Cap.2026.CAM.%d", i), fmt.Sprintf("cap_rej_%d", i),
				&domain.ParsedMedia{Type: domain.MediaTypeMovie, ResourceType: "CAM"}))
		}
		cands = append(cands, mkCand("Cap.2026.2160p.REMUX.中字", "cap_sel",
			&domain.ParsedMedia{Type: domain.MediaTypeMovie, ResourcePix: "2160p", ResourceType: "REMUX", SubtitleTags: []string{"中字"}},
			func(ti *domain.TorrentInfo) { ti.Size = 10 * 1024 * 1024 * 1024; ti.Seeders = 20 }))
		for roundIdx := 0; roundIdx < 24; roundIdx++ {
			sb.SetNow(sb.now.Add(time.Minute))
			_, _ = sb.chain.ExecuteSubscribeSearch(ctx, subID, "manual", cands)
		}
		got, _ := sb.repo.GetSubscribe(ctx, subID)
		if len(got.DecisionSummary.Rounds) != MaxDecisionRounds {
			t.Fatalf("决策轮次应严格滚动保留 %d 轮，实际 %d", MaxDecisionRounds, len(got.DecisionSummary.Rounds))
		}
		if len(got.DecisionSummary.Rounds[0].Candidates) != MaxDecisionCandidatesPerRound {
			t.Fatalf("单轮候选应裁剪至 %d 条，实际 %d", MaxDecisionCandidatesPerRound, len(got.DecisionSummary.Rounds[0].Candidates))
		}
	})

	// =========================================================================
	// 模块 E：播出日历混合双通道全部异常边界 + 时区 + RSS 唤醒 + 日志降噪（12 例）
	// =========================================================================

	t.Run("E01_TimezoneAsiaShanghaiMidnightNo8HourDrift", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		// 东八区 2026-12-10 00:30 +08:00 == UTC 2026-12-09 16:30（旧 UTC 逻辑会把 today 误算为 12-09，导致 12-11 被休眠！）
		sb.SetNow(time.Date(2026, 12, 10, 0, 30, 0, 0, sb.loc))
		sb.metaGW.byGroup[""] = []EpisodeAirDate{
			{SeasonNumber: 1, EpisodeNumber: 1, AirDate: "2026-12-11"},
		}
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "东八区零点剧", Type: domain.MediaTypeTV, TMDBID: 50001, Season: 1, TotalEpisode: 1, StartEpisode: 1,
		}, true, false)
		sub, _ := sb.repo.GetSubscribe(ctx, subID)
		plan := sb.chain.PlanCalendarBackfill(ctx, sub)
		if !plan.ShouldSearch || plan.Dormant || !reflect.DeepEqual(plan.TargetEpisodes, []int{1}) {
			t.Fatalf("东八区 00:30 时 today=12-10，提前 1 天窗应放行 12-11 集，实际 %+v", plan)
		}
	})

	t.Run("E02_GlobalEarlyWindowConfigurable", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		sb.SetNow(time.Date(2026, 12, 10, 10, 0, 0, 0, sb.loc))
		sb.metaGW.byGroup[""] = []EpisodeAirDate{
			{SeasonNumber: 1, EpisodeNumber: 1, AirDate: "2026-12-13"}, // +3 天
			{SeasonNumber: 1, EpisodeNumber: 2, AirDate: "2026-12-14"}, // +4 天
		}
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "全局窗口剧", Type: domain.MediaTypeTV, TMDBID: 50002, Season: 1, TotalEpisode: 2, StartEpisode: 1,
		}, true, false)
		sub, _ := sb.repo.GetSubscribe(ctx, subID)

		// 默认 1 天 -> 全部休眠
		p1 := sb.chain.PlanCalendarBackfill(ctx, sub)
		if !p1.Dormant || p1.EarlyWindowDays != 1 {
			t.Fatalf("全局默认 1 天应休眠，实际 %+v", p1)
		}
		// 动态调全局提前窗为 3 天 -> 放行 E01(+3d)，保留 E02(+4d) 未播
		sb.earlyDays.Store(3)
		p2 := sb.chain.PlanCalendarBackfill(ctx, sub)
		if !p2.ShouldSearch || p2.EarlyWindowDays != 3 || !reflect.DeepEqual(p2.TargetEpisodes, []int{1}) || !reflect.DeepEqual(p2.UnairedEpisodes, []int{2}) {
			t.Fatalf("全局窗口调为 3 天后应放行 E01 拦 E02，实际 %+v", p2)
		}
	})

	t.Run("E03_PerShowEarlyReleaseDefault7DaysAndCustomDays", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		sb.SetNow(time.Date(2026, 12, 10, 10, 0, 0, 0, sb.loc))
		sb.metaGW.byGroup[""] = []EpisodeAirDate{
			{SeasonNumber: 1, EpisodeNumber: 1, AirDate: "2026-12-16"}, // +6 天
			{SeasonNumber: 1, EpisodeNumber: 2, AirDate: "2026-12-21"}, // +11 天
		}
		// 单剧开启提前更新（默认 7 天）-> 持久化到 SQLite note JSON（零改表列）
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "超前点播剧", Type: domain.MediaTypeTV, TMDBID: 50003, Season: 1, TotalEpisode: 2, StartEpisode: 1,
			EarlyRelease: true,
		}, true, false)
		loaded, _ := sb.repo.GetSubscribe(ctx, subID)
		if !loaded.EarlyRelease {
			t.Fatalf("SQLite 回读 EarlyRelease 应为 true")
		}
		p7 := sb.chain.PlanCalendarBackfill(ctx, loaded)
		if !p7.ShouldSearch || p7.EarlyWindowDays != 7 || !reflect.DeepEqual(p7.TargetEpisodes, []int{1}) || !reflect.DeepEqual(p7.UnairedEpisodes, []int{2}) {
			t.Fatalf("单剧开启超前点播默认 7 天应放行 +6d 集拦 +11d 集，实际 %+v", p7)
		}
		// 自定义提前 12 天
		loaded.EarlyReleaseDays = 12
		_ = sb.repo.SaveSubscribe(ctx, loaded)
		reloaded, _ := sb.repo.GetSubscribe(ctx, subID)
		p12 := sb.chain.PlanCalendarBackfill(ctx, reloaded)
		if !p12.ShouldSearch || p12.EarlyWindowDays != 12 || !reflect.DeepEqual(p12.TargetEpisodes, []int{1, 2}) {
			t.Fatalf("自定义提前 12 天应放行全部 2 集，实际 %+v", p12)
		}
	})

	t.Run("E04_DormantSkipsCalendarSearchNeverBlocksRSS", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		sb.metaGW.byGroup[""] = []EpisodeAirDate{
			{SeasonNumber: 1, EpisodeNumber: 1, AirDate: "2026-12-25"},
		}
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "休眠不拦RSS剧", Type: domain.MediaTypeTV, TMDBID: 50004, Season: 1, TotalEpisode: 1, StartEpisode: 1,
			State: SubscribeStateRunning,
		}, true, false)
		sb.logCap.Reset()

		// 1. calendar 巡检休眠且日志严格降为 DEBUG，不污染 INFO
		rCal, err := sb.chain.ExecuteSubscribeSearch(ctx, subID, "calendar", nil)
		if err != nil || rCal.DormantReason == "" {
			t.Fatalf("calendar 应休眠: %+v err=%v", rCal, err)
		}
		for _, entry := range sb.logCap.Snapshot() {
			if entry.Level >= slog.LevelInfo && strings.Contains(entry.Msg, "休眠") {
				t.Fatalf("空转休眠日志应走 DebugContext 而非 INFO: %+v", entry)
			}
		}

		// 2. RSS 被动监听绝不被休眠拦截，直接命中推送
		n, err := sb.chain.ProcessRSSBatch(ctx, []domain.TorrentInfo{
			{Title: "休眠不拦RSS剧 S01E01 2160p WEB-DL", InfoHash: "rss_dormant_ok", SiteName: "Mikan", Seeders: 15},
		})
		if err != nil || n != 1 {
			t.Fatalf("休眠态绝不可拦截 RSS，期望下载 1 条，实际 n=%d err=%v", n, err)
		}
	})

	t.Run("E05_RSSEarlyLeak2To7DaysRefreshesCalendarUnlocksAndLogs", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		sb.metaGW.byGroup[""] = []EpisodeAirDate{
			{SeasonNumber: 1, EpisodeNumber: 1, AirDate: "2026-12-01"},
			{SeasonNumber: 1, EpisodeNumber: 2, AirDate: "2026-12-15"}, // 提前 5 天偷跑
		}
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "提前偷跑剧", Type: domain.MediaTypeTV, TMDBID: 50005, Season: 1, TotalEpisode: 2, StartEpisode: 1,
			State: SubscribeStateRunning,
		}, true, false)
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID, Season: 1, Episodes: []int{1}})
		// 先走一次 calendar 确认休眠
		rCal1, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "calendar", nil)
		if rCal1.DormantReason == "" {
			t.Fatalf("E02 未开播前应休眠")
		}
		callsBefore := sb.metaGW.CallCount()
		sb.logCap.Reset()

		// RSS 提前 5 天偷跑流出 E02
		n, err := sb.chain.ProcessRSSBatch(ctx, []domain.TorrentInfo{
			{Title: "提前偷跑剧 S01E02 2160p WEB-DL", InfoHash: "early_leak_e2", SiteName: "HDHome", Seeders: 40},
		})
		if err != nil || n != 1 {
			t.Fatalf("RSS 提前 5 天偷跑应直接下单 1 条，实际 n=%d err=%v", n, err)
		}
		if sb.metaGW.CallCount() <= callsBefore {
			t.Fatalf("RSS 命中提前更新集后应触发动态刷新 TMDB 日历")
		}
		// 校验中文结构化唤醒日志（含触发集号、原日历日期、唤醒动作）
		foundWakeupLog := false
		for _, entry := range sb.logCap.Snapshot() {
			if entry.Level == slog.LevelInfo && strings.Contains(entry.Msg, "唤醒") {
				if entry.Fields["original_air_date"] == "2026-12-15" && fmt.Sprint(entry.Fields["triggered_episodes"]) == "[2]" && entry.Fields["action"] != "" {
					foundWakeupLog = true
					break
				}
			}
		}
		if !foundWakeupLog {
			t.Fatalf("未找到含原日历日期/触发集号/唤醒动作的结构化中文唤醒日志，实际=%+v", sb.logCap.Snapshot())
		}
		// 后续 calendar 巡检必须识别 E02 已被 RSS 解锁，不再误休眠！
		subAfter, _ := sb.repo.GetSubscribe(ctx, subID)
		planAfter := sb.chain.PlanCalendarBackfill(ctx, subAfter)
		if planAfter.Dormant || !slices.Contains(planAfter.TargetEpisodes, 2) || !slices.Contains(planAfter.UnlockedEpisodes, 2) {
			t.Fatalf("RSS 解锁 E02 后后续日历规划不应再次误休眠，实际 %+v", planAfter)
		}
	})

	t.Run("E06_RSSPlatformRescheduleEarlierRefreshesCalendar", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		// 模拟平台临时改期：第 1 次查日历为 12-20，RSS 触发刷新后 TMDB 返回最新 12-10，并自动唤醒全站 SearchChain 拉回高清版！
		var rescheduled atomic.Bool
		sb.metaGW.onCall = func(_ int, _, _, _ int, _ string) ([]EpisodeAirDate, error) {
			if rescheduled.Load() {
				return []EpisodeAirDate{{SeasonNumber: 1, EpisodeNumber: 1, AirDate: "2026-12-10"}}, nil
			}
			return []EpisodeAirDate{{SeasonNumber: 1, EpisodeNumber: 1, AirDate: "2026-12-20"}}, nil
		}

		// 搭建本地 Mock PT 站（通过 Transport 拦截 nyaa.si RSS 搜索，100% 离线走真实 SearchChain 全链路）
		ptSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:nyaa="https://nyaa.si/xmlns/nyaa"><channel>
  <item>
    <title>改期剧 S01E01 2160p WEB-DL H265</title>
    <enclosure url="magnet:?xt=urn:btih:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" length="4000000000" />
    <nyaa:seeders>50</nyaa:seeders>
  </item>
</channel></rss>`))
		}))
		defer ptSrv.Close()
		mockCli := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				cloned := req.Clone(req.Context())
				cloned.URL.Scheme = "http"
				cloned.URL.Host = strings.TrimPrefix(ptSrv.URL, "http://")
				return http.DefaultTransport.RoundTrip(cloned)
			}),
		}
		reg, _ := indexer.NewBundleRegistry("")
		siteChain := NewSiteChain(reg, nil, nil, nil, &staticSiteRepo{
			sites: []indexer.RuntimeSiteConfig{{ID: 1, Name: "动漫花园", Domain: "dmhy.org", URL: "https://dmhy.org/", IsActive: true, Public: true}},
		})
		siteChain.SetHTTPClient(mockCli)
		spiderReg := indexer.NewSpiderRegistry(mockCli, nil)
		searchEng := indexer.NewSearchEngine(spiderReg, nil)
		sb.chain.deps.SearchChain = NewSearchChain(siteChain, searchEng, sb.lexEng, sb.filterEng)

		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "改期剧", Type: domain.MediaTypeTV, TMDBID: 50006, Season: 1, TotalEpisode: 1, StartEpisode: 1,
			State: SubscribeStateRunning, FilterGroups: []string{"default"},
		}, true, false)
		// 先确认休眠
		if rCal, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "calendar", nil); rCal.DormantReason == "" {
			t.Fatal("改期前应休眠")
		}
		// 平台改期提前播，RSS 先抓到一个被 L1 淘汰的 CAM 抢跑版 -> 触发刷新日历 + 自动唤醒 rss_wakeup 从 PT 站补搜到 2160p WEB-DL！
		rescheduled.Store(true)
		n, err := sb.chain.ProcessRSSBatch(ctx, []domain.TorrentInfo{
			{Title: "改期剧 S01E01 1080p CAM", InfoHash: "bad_cam_leak", SiteName: "LeakSite", Seeders: 10},
		})
		if err != nil || n != 1 {
			t.Fatalf("RSS 抢跑低画质版被拒后应触发 rss_wakeup 补搜拉回高清版 1 条，实际 n=%d err=%v logs=%+v", n, err, sb.logCap.Snapshot())
		}
		disps := sb.disp.SnapshotDispatched()
		if len(disps) != 1 || !strings.Contains(disps[0].Torrent.Enclosure, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa") || !strings.Contains(disps[0].Torrent.Title, "2160p WEB-DL") {
			t.Fatalf("唤醒补搜应选中 PT 站 2160p WEB-DL，实际 %+v", disps)
		}
	})

	t.Run("E07_RSSTemporaryExtraEpisodesExpandsTotalEpisode", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		sb.metaGW.byGroup[""] = []EpisodeAirDate{
			{SeasonNumber: 1, EpisodeNumber: 16, AirDate: "2026-12-09"},
		}
		// 原标 16 集且已集齐转入 Hold 待机态
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "庆余年", Type: domain.MediaTypeTV, TMDBID: 50007, Season: 1, TotalEpisode: 16, StartEpisode: 1,
			BestVersion: true, HoldForBestVersion: true,
		}, true, false)
		all16 := make([]int, 16)
		for i := range all16 {
			all16[i] = i + 1
		}
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID, Season: 1, Episodes: all16})
		sHold, _ := sb.repo.GetSubscribe(ctx, subID)
		if sHold.State != SubscribeStateHold {
			t.Fatalf("扩容前应处于 Hold 态，实际 %q", sHold.State)
		}
		sb.logCap.Reset()

		// 平台临时多放出 E17-E18！
		n, err := sb.chain.ProcessRSSBatch(ctx, []domain.TorrentInfo{
			{Title: "庆余年 S01E17-E18 2160p WEB-DL", InfoHash: "extra_17_18", SiteName: "ADWeb", Seeders: 88},
		})
		if err != nil || n != 1 {
			t.Fatalf("RSS 临时加更 E17-E18 应自动扩容并下单，实际 n=%d err=%v", n, err)
		}
		after, _ := sb.repo.GetSubscribe(ctx, subID)
		if after.TotalEpisode != 18 || after.State != SubscribeStateRunning || !reflect.DeepEqual(getSeasonMissingEpisodes(after), []int{17, 18}) {
			t.Fatalf("总集数应从 16 扩展至 18，补齐缺集 [17,18] 并从 H 恢复 R，实际 total=%d state=%q miss=%v", after.TotalEpisode, after.State, getSeasonMissingEpisodes(after))
		}
		// 校验中文日志含原总集数 16 -> 新总集数 18
		loggedExpand := false
		for _, entry := range sb.logCap.Snapshot() {
			if entry.Level == slog.LevelInfo && entry.Fields["original_total_episode"] == int64(16) && entry.Fields["new_total_episode"] == int64(18) {
				loggedExpand = true
				break
			}
		}
		if !loggedExpand {
			t.Fatalf("应记录含 original_total_episode=16 与 new_total_episode=18 的结构化中文日志，实际 %+v", sb.logCap.Snapshot())
		}
	})

	t.Run("E08_MultiEpisodeBroadcastE01E02Together", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		sb.metaGW.byGroup[""] = []EpisodeAirDate{
			{SeasonNumber: 1, EpisodeNumber: 1, AirDate: "2026-12-10"}, // 已播
			{SeasonNumber: 1, EpisodeNumber: 2, AirDate: "2026-12-14"}, // 提前 4 天
		}
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "连播剧", Type: domain.MediaTypeTV, TMDBID: 50008, Season: 1, TotalEpisode: 2, StartEpisode: 1,
		}, true, false)
		n, err := sb.chain.ProcessRSSBatch(ctx, []domain.TorrentInfo{
			{Title: "连播剧 S01E01-E02 2160p WEB-DL", InfoHash: "multi_e1_e2", SiteName: "HDHome", Seeders: 30},
		})
		if err != nil || n != 1 {
			t.Fatalf("多集连播 E01-E02 应命中 1 条，实际 n=%d err=%v", n, err)
		}
		leases := sb.chain.ActiveLeasesSnapshot()
		if len(leases) != 2 {
			t.Fatalf("多集连播应同时为 E01/E02 建立 2 条租约，实际 %d", len(leases))
		}
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID, Season: 1, Episodes: []int{1, 2}})
		if got, _ := sb.repo.GetSubscribe(ctx, subID); got != nil {
			t.Fatalf("两集入库后应集齐归档，实际 %+v", got)
		}
	})

	t.Run("E09_FullSeasonPackEarlyLeakBeforeAirDates", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		sb.metaGW.byGroup[""] = []EpisodeAirDate{
			{SeasonNumber: 1, EpisodeNumber: 1, AirDate: "2026-12-20"},
			{SeasonNumber: 1, EpisodeNumber: 2, AirDate: "2026-12-21"},
			{SeasonNumber: 1, EpisodeNumber: 3, AirDate: "2026-12-22"},
		}
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "全季提前流出剧", Type: domain.MediaTypeTV, TMDBID: 50009, Season: 1, TotalEpisode: 3, StartEpisode: 1,
			State: SubscribeStateRunning,
		}, true, false)
		// 先确认休眠
		if rCal, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "calendar", nil); rCal.DormantReason == "" {
			t.Fatal("全季未播前应休眠")
		}
		n, err := sb.chain.ProcessRSSBatch(ctx, []domain.TorrentInfo{
			{Title: "全季提前流出剧 S01 Complete 2160p NF WEB-DL", InfoHash: "early_pack_hash", SiteName: "NF", Seeders: 99},
		})
		if err != nil || n != 1 {
			t.Fatalf("全季合集提前流出应唤醒并下载，实际 n=%d err=%v", n, err)
		}
		sub, _ := sb.repo.GetSubscribe(ctx, subID)
		plan := sb.chain.PlanCalendarBackfill(ctx, sub)
		if plan.Dormant || len(plan.UnlockedEpisodes) != 3 {
			t.Fatalf("全季合集唤醒后应解锁全部 3 集，实际 %+v", plan)
		}
	})

	t.Run("E10_S00SpecialsSeasonSubscriptionAndCalendar", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		sb.metaGW.byGroup[""] = []EpisodeAirDate{
			{SeasonNumber: 0, EpisodeNumber: 1, AirDate: "2026-12-10"},
			{SeasonNumber: 0, EpisodeNumber: 2, AirDate: "2026-12-25"},
		}
		subID, err := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "特别篇番剧", Type: domain.MediaTypeTV, TMDBID: 50010, Season: 0, TotalEpisode: 2, StartEpisode: 1,
			Note: map[string]any{"explicit_season_zero": true},
		}, true, false)
		if err != nil {
			t.Fatal(err)
		}
		sub, _ := sb.repo.GetSubscribe(ctx, subID)
		if sub.Season != 0 || !reflect.DeepEqual(getSeasonMissingEpisodes(sub), []int{1, 2}) {
			t.Fatalf("S00 特别篇订阅应保持 Season=0 且缺失集在 '0' 键，实际 season=%d miss=%v", sub.Season, sub.MissingEpisodes)
		}
		plan := sb.chain.PlanCalendarBackfill(ctx, sub)
		if !plan.ShouldSearch || !reflect.DeepEqual(plan.TargetEpisodes, []int{1}) || !reflect.DeepEqual(plan.UnairedEpisodes, []int{2}) {
			t.Fatalf("S00 特别篇日历应放行 E01 拦 E02，实际 %+v", plan)
		}
		// 匹配校验：放行 S00E01，严拦 S01E01 与无季号正片
		r, _ := sb.chain.ExecuteSubscribeSearch(ctx, subID, "manual", []indexer.SearchResultItem{
			mkCand("SpecialAnime.S01E01.1080p.WEB-DL", "sp_wrong_s1", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL"}),
			mkCand("SpecialAnime.E01.1080p.WEB-DL", "sp_wrong_none", &domain.ParsedMedia{BeginEpisode: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL"}),
			mkCand("SpecialAnime.S00E01.1080p.WEB-DL", "sp_ok_s0", &domain.ParsedMedia{BeginSeason: ptrInt(0), BeginEpisode: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL"}),
		})
		if r.SelectedCount != 1 || r.RejectedL1Count != 2 || sb.disp.SnapshotDispatched()[0].Hash != "sp_ok_s0" {
			t.Fatalf("S00 特别篇应仅放行 S00E01 拦 S01/无季号，实际 %+v", r)
		}
	})

	t.Run("E11_EpisodeGroupSwitchUpdatesCalendarPlan", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		sb.metaGW.byGroup[""] = []EpisodeAirDate{
			{SeasonNumber: 1, EpisodeNumber: 1, AirDate: "2026-12-25"}, // 默认播出季未播
		}
		sb.metaGW.byGroup["eg-abs"] = []EpisodeAirDate{
			{SeasonNumber: 1, EpisodeNumber: 1, AirDate: "2026-12-08"}, // 绝对集数剧集组已播
		}
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "剧集组切换番", Type: domain.MediaTypeTV, TMDBID: 50011, Season: 1, TotalEpisode: 1, StartEpisode: 1,
			EpisodeGroup: nil,
		}, true, false)
		s1, _ := sb.repo.GetSubscribe(ctx, subID)
		if p1 := sb.chain.PlanCalendarBackfill(ctx, s1); !p1.Dormant {
			t.Fatalf("默认播出季应休眠，实际 %+v", p1)
		}
		// 切换剧集组为 eg-abs 并落库 SQLite
		s1.EpisodeGroup = ptrStr("eg-abs")
		_ = sb.repo.SaveSubscribe(ctx, s1)
		s2, _ := sb.repo.GetSubscribe(ctx, subID)
		if p2 := sb.chain.PlanCalendarBackfill(ctx, s2); !p2.ShouldSearch || p2.Dormant {
			t.Fatalf("切换为 eg-abs 剧集组后应放行补搜，实际 %+v", p2)
		}
		// 显式清空三态 "" 切回默认季
		s2.EpisodeGroup = ptrStr("")
		_ = sb.repo.SaveSubscribe(ctx, s2)
		s3, _ := sb.repo.GetSubscribe(ctx, subID)
		if s3.EpisodeGroup == nil || *s3.EpisodeGroup != "" {
			t.Fatalf("三态 episode_group 显式清空态应完整保留，实际 %v", s3.EpisodeGroup)
		}
		if p3 := sb.chain.PlanCalendarBackfill(ctx, s3); !p3.Dormant {
			t.Fatalf("切回默认季后应恢复休眠，实际 %+v", p3)
		}
	})

	t.Run("E12_HoldStateNeverDormantAndNoCalendarSourceFailOpen", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		sb.metaGW.byGroup[""] = []EpisodeAirDate{
			{SeasonNumber: 1, EpisodeNumber: 1, AirDate: "2026-12-01"},
		}
		// 1. 已完结转洗版待机 H 绝不被日历误休眠
		holdSub := &SubscribeRecord{
			ID: 901, Name: "待机洗版剧", Type: domain.MediaTypeTV, TMDBID: 50012, Season: 1,
			State: SubscribeStateHold, BestVersion: true, HoldForBestVersion: true, CompletedEpisodes: []int{1},
		}
		if pHold := sb.chain.PlanCalendarBackfill(ctx, holdSub); !pHold.ShouldSearch || pHold.Dormant {
			t.Fatalf("完结洗版待机态 H 绝不可被日历误休眠，实际 %+v", pHold)
		}
		// 2. 无外部 ID 保守放行
		noIDSub := &SubscribeRecord{
			ID: 902, Name: "无TMDBID剧", Type: domain.MediaTypeTV, Season: 1, State: SubscribeStateRunning,
			MissingEpisodes: map[string][]int{"1": {1, 2}},
		}
		if pNoID := sb.chain.PlanCalendarBackfill(ctx, noIDSub); !pNoID.ShouldSearch || len(pNoID.TargetEpisodes) != 2 {
			t.Fatalf("无日历源时必须保守放行全部缺集，实际 %+v", pNoID)
		}
		// 3. 日历接口报错时保守放行
		sb.metaGW.err = errors.New("tmdb 503")
		errSub := &SubscribeRecord{
			ID: 903, Name: "日历超时剧", Type: domain.MediaTypeTV, TMDBID: 50013, Season: 1, State: SubscribeStateRunning,
			MissingEpisodes: map[string][]int{"1": {1, 2}},
		}
		if pErr := sb.chain.PlanCalendarBackfill(ctx, errSub); !pErr.ShouldSearch || len(pErr.TargetEpisodes) != 2 {
			t.Fatalf("日历接口异常时必须保守放行，实际 %+v", pErr)
		}
		// 4. 单集缺少 AirDate 或格式为空保守放行该集
		sb.metaGW.err = nil
		sb.metaGW.byGroup[""] = []EpisodeAirDate{
			{SeasonNumber: 1, EpisodeNumber: 1, AirDate: ""},           // 空日期 -> 保守放行
			{SeasonNumber: 1, EpisodeNumber: 2, AirDate: "2026-12-28"}, // 未开播
		}
		partialSub := &SubscribeRecord{
			ID: 904, Name: "缺日期剧", Type: domain.MediaTypeTV, TMDBID: 50014, Season: 1, State: SubscribeStateRunning,
			MissingEpisodes: map[string][]int{"1": {1, 2}},
		}
		pPart := sb.chain.PlanCalendarBackfill(ctx, partialSub)
		if !pPart.ShouldSearch || !reflect.DeepEqual(pPart.TargetEpisodes, []int{1}) || !reflect.DeepEqual(pPart.UnairedEpisodes, []int{2}) {
			t.Fatalf("空 AirDate 集应保守放行，实际 %+v", pPart)
		}
	})

	t.Run("E13_HighSNRLoggingStrictLevelAudit", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		sb.metaGW.byGroup[""] = []EpisodeAirDate{
			{SeasonNumber: 1, EpisodeNumber: 1, AirDate: "2026-12-28"},
		}
		subID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "高信噪比日志审计剧", Type: domain.MediaTypeTV, TMDBID: 50015, Season: 1, TotalEpisode: 1, StartEpisode: 1,
			State: SubscribeStateRunning,
		}, true, false)
		pausedID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "暂停静默剧", Type: domain.MediaTypeMovie, State: SubscribeStatePaused,
		}, true, false)
		sb.logCap.Reset()

		// 1. 全量空转操作：calendar 休眠 + 暂停跳过 + 重复 new_sub 跳过 + RSS 0 命中 -> 必须 0 条 INFO/WARN/ERROR！
		_, _ = sb.chain.ExecuteSubscribeSearch(ctx, subID, "calendar", nil)
		_, _ = sb.chain.ExecuteSubscribeSearch(ctx, subID, "new_sub", nil)
		_, _ = sb.chain.ExecuteSubscribeSearch(ctx, pausedID, "immediate", nil)
		_, _ = sb.chain.ProcessRSSBatch(ctx, []domain.TorrentInfo{
			{Title: "完全无关电影 2026 1080p", InfoHash: "unrelated_rss_1", SiteName: "Other"},
		})
		for _, e := range sb.logCap.Snapshot() {
			if e.Level >= slog.LevelInfo {
				t.Fatalf("空转/休眠/暂停/RSS无命中严禁刷出 INFO 及以上日志，实际出现: level=%s msg=%q fields=%+v", e.Level, e.Msg, e.Fields)
			}
		}

		// 2. 实际有动作（RSS 唤醒 + 推送下载）-> 必须输出含标准字段键的 INFO 日志！
		sb.logCap.Reset()
		n, err := sb.chain.ProcessRSSBatch(ctx, []domain.TorrentInfo{
			{Title: "高信噪比日志审计剧 S01E01 2160p WEB-DL", InfoHash: "snr_hit_e1", SiteName: "HDHome", Seeders: 25},
		})
		if err != nil || n != 1 {
			t.Fatalf("期望命中 1 条，实际 n=%d err=%v", n, err)
		}
		hasWakeup, hasDispatch, hasSummarySpan := false, false, false
		for _, e := range sb.logCap.Snapshot() {
			if e.Level == slog.LevelInfo {
				if strings.Contains(e.Msg, "唤醒") && e.Fields["sub_id"] == subID {
					hasWakeup = true
				}
				if strings.Contains(e.Msg, "推送下载") && e.Fields["site"] == "HDHome" && e.Fields["hash"] == "snr_hit_e1" {
					hasDispatch = true
				}
				if strings.Contains(e.Msg, "匹配完成") {
					if _, ok := e.Fields["span_ms"]; ok {
						hasSummarySpan = true
					}
				}
			}
		}
		if !hasWakeup || !hasDispatch || !hasSummarySpan {
			t.Fatalf("高信噪比动作日志缺失: wakeup=%v dispatch=%v span=%v entries=%+v", hasWakeup, hasDispatch, hasSummarySpan, sb.logCap.Snapshot())
		}
	})

	// =========================================================================
	// 模块 F：56部实盘回归根治（入库 TotalEpisode 自动上调 / 防重复订阅 / 多版本统计口径去重 / 释放剩余租约）
	// =========================================================================

	t.Run("F01_IngestExceedsTotalEpisodeAutoRaisesTotal", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		// 1. 单版本剧集：初始 TotalEpisode=5，第 10 集入库后 TotalEpisode 必须自动上调至 10，避免出现 10/5 进度
		subID, err := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "长篇连载剧", Type: domain.MediaTypeTV, TMDBID: 61001, Season: 1, TotalEpisode: 5, StartEpisode: 1,
		}, true, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{
			SubscribeID: subID, Season: 1, Episodes: []int{1, 10}, MediaRelPath: "国产剧/长篇连载剧/Season 01/S01E10.mkv",
		}); err != nil {
			t.Fatal(err)
		}
		got, err := sb.repo.GetSubscribe(ctx, subID)
		if err != nil || got == nil {
			t.Fatalf("读取订阅失败: got=%+v err=%v", got, err)
		}
		if got.TotalEpisode != 10 {
			t.Fatalf("入库集号 10 > TotalEpisode 5 时应自动上调至 10，实际=%d", got.TotalEpisode)
		}

		// 2. 多版本剧集：初始 TotalEpisode=5，v1 入库第 8 集后 TotalEpisode 自动上调至 8
		mvID, err := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "多版本连载剧", Type: domain.MediaTypeTV, TMDBID: 61002, Season: 1, TotalEpisode: 5, StartEpisode: 1,
			VersionMode: "all",
			VersionRules: []VersionRule{
				{VersionID: "v1", Name: "V1"},
				{VersionID: "v2", Name: "V2"},
			},
		}, true, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{
			SubscribeID: mvID, Season: 1, Episodes: []int{8}, VersionID: "v1", MediaRelPath: "日番/多版本连载剧/Season 01/S01E08.mkv",
		}); err != nil {
			t.Fatal(err)
		}
		gotMV, err := sb.repo.GetSubscribe(ctx, mvID)
		if err != nil || gotMV == nil {
			t.Fatalf("读取多版本订阅失败: got=%+v err=%v", gotMV, err)
		}
		if gotMV.TotalEpisode != 8 {
			t.Fatalf("多版本入库集号 8 > TotalEpisode 5 时应自动上调至 8，实际=%d", gotMV.TotalEpisode)
		}
	})

	t.Run("F02_AddSubscribeDuplicateDetectionGuard", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)

		// 1. 电影防重（不同 Season 均归一化为 0）
		mID, err := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "哪吒之魔童闹海", Type: domain.MediaTypeMovie, TMDBID: 980477, Season: 0,
		}, true, false)
		if err != nil || mID <= 0 {
			t.Fatalf("首次添加电影订阅失败: %v", err)
		}
		if _, dupErr := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "哪吒之魔童闹海", Type: domain.MediaTypeMovie, TMDBID: 980477, Season: 1,
		}, true, false); dupErr == nil || !strings.Contains(dupErr.Error(), fmt.Sprintf("该媒体已存在订阅（#%d 哪吒之魔童闹海）", mID)) {
			t.Fatalf("同电影 TMDBID 重复订阅必须报错，实际 err=%v", dupErr)
		}
		// 暂停态未归档订阅同样必须防重
		_ = sb.db.UpdateSubscribeState(ctx, mID, SubscribeStatePaused)
		if _, dupPaused := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "哪吒之魔童闹海", Type: domain.MediaTypeMovie, TMDBID: 980477,
		}, true, false); dupPaused == nil || !strings.Contains(dupPaused.Error(), "该媒体已存在订阅") {
			t.Fatalf("暂停态未归档订阅也必须防重，实际 err=%v", dupPaused)
		}
		// 同 TMDBID 但不同 Type（电影 vs 电视剧）必须允许
		if _, tvSameID := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "同名剧集", Type: domain.MediaTypeTV, TMDBID: 980477, Season: 1,
		}, true, false); tvSameID != nil {
			t.Fatalf("同 TMDBID 不同 Type 不应误拦: %v", tvSameID)
		}

		// 2. 电视剧防重：同季 + nil/"" EpisodeGroup 等价；不同季 / S00 特别篇 / 不同 EpisodeGroup 允许
		tv1ID, err := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "葬送的芙莉莲", Type: domain.MediaTypeTV, TMDBID: 209867, Season: 1, EpisodeGroup: nil,
		}, true, false)
		if err != nil {
			t.Fatal(err)
		}
		emptyEG := ""
		if _, dupErr := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "葬送的芙莉莲", Type: domain.MediaTypeTV, TMDBID: 209867, Season: 0, EpisodeGroup: &emptyEG,
		}, true, false); dupErr == nil || !strings.Contains(dupErr.Error(), fmt.Sprintf("该媒体已存在订阅（#%d 葬送的芙莉莲）", tv1ID)) {
			t.Fatalf("默认季(0->1)且 nil 与空串 EpisodeGroup 重复订阅应拦截，实际 err=%v", dupErr)
		}
		// S02 允许
		if _, s2Err := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "葬送的芙莉莲", Type: domain.MediaTypeTV, TMDBID: 209867, Season: 2,
		}, true, false); s2Err != nil {
			t.Fatalf("合法多季 S02 不应被防重误拦: %v", s2Err)
		}
		// 显式 S00 特别篇允许
		if _, s0Err := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "葬送的芙莉莲", Type: domain.MediaTypeTV, TMDBID: 209867, Season: 0,
			Note: map[string]any{"explicit_season_zero": true},
		}, true, false); s0Err != nil {
			t.Fatalf("合法 S00 特别篇不应被 S01 防重误拦: %v", s0Err)
		}
		// 不同 EpisodeGroup 允许，相同 EpisodeGroup 拦截
		egA := "eg-6398"
		if _, egErr := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "葬送的芙莉莲", Type: domain.MediaTypeTV, TMDBID: 209867, Season: 1, EpisodeGroup: &egA,
		}, true, false); egErr != nil {
			t.Fatalf("不同 EpisodeGroup 不应被防重误拦: %v", egErr)
		}
		if _, egDupErr := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "葬送的芙莉莲", Type: domain.MediaTypeTV, TMDBID: 209867, Season: 1, EpisodeGroup: &egA,
		}, true, false); egDupErr == nil {
			t.Fatal("相同 EpisodeGroup 重复订阅必须被拦截")
		}

		// 3. DoubanID 与 BangumiID 防重
		if _, err := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "豆瓣剧", Type: domain.MediaTypeTV, DoubanID: "3541415", Season: 1,
		}, true, false); err != nil {
			t.Fatal(err)
		}
		if _, err := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "豆瓣剧重复", Type: domain.MediaTypeTV, DoubanID: "3541415", Season: 1,
		}, true, false); err == nil {
			t.Fatal("同 DoubanID 重复订阅必须拦截")
		}
		if _, err := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "Bangumi番", Type: domain.MediaTypeTV, BangumiID: 400602, Season: 1,
		}, true, false); err != nil {
			t.Fatal(err)
		}
		if _, err := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "Bangumi番重复", Type: domain.MediaTypeTV, BangumiID: 400602, Season: 1,
		}, true, false); err == nil {
			t.Fatal("同 BangumiID 重复订阅必须拦截")
		}
	})

	t.Run("F03_MultiVersionDecisionSummaryDeduplicatedCounts", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, err := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "双版本统计口径剧", Type: domain.MediaTypeTV, TMDBID: 61003, Season: 1, TotalEpisode: 2, StartEpisode: 1,
			VersionMode: "all",
			VersionRules: []VersionRule{
				{VersionID: "v-4k-dv", Name: "4K DV收藏", FilterGroups: []string{"4k_dv_only"}, Downloader: "qb-4k", SavePath: "/dl/4k"},
				{VersionID: "v-1080-cn", Name: "1080p中字", FilterGroups: []string{"1080p_cn_only"}, Downloader: "qb-1080", SavePath: "/dl/1080"},
			},
		}, true, false)
		if err != nil {
			t.Fatal(err)
		}
		// 模拟 6 条候选：
		// - 1 条命中 v-4k-dv (被 v-1080-cn L1 淘汰)
		// - 1 条命中 v-1080-cn (被 v-4k-dv L1 淘汰)
		// - 1 条同为 4K DV E01 次优候选 (在 v-4k-dv 中 covered_inflight，在 v-1080-cn 中 rejected_l1)
		// - 3 条全版本均被 L1 淘汰 (CAM / 720p 无中字 / DVP5)
		cands := []indexer.SearchResultItem{
			mkCand("MV.S01E01.2160p.REMUX.DV.P8.HDR10.H265", "mv_4k_top", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "2160p", ResourceType: "REMUX"}),
			mkCand("MV.S01E01.2160p.WEB-DL.DV.HDR10.H265", "mv_4k_sub", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "2160p", ResourceType: "WEB-DL"}),
			mkCand("MV.S01E01.1080p.WEB-DL.中字.H264", "mv_1080_top", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL", SubtitleTags: []string{"中字"}}),
			mkCand("MV.S01E01.720p.WEB-DL.H264", "mv_bad_1", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "720p", ResourceType: "WEB-DL"}),
			mkCand("MV.S01E01.CAM.H264", "mv_bad_2", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "1080p", ResourceType: "CAM"}),
			mkCand("MV.S01E01.2160p.WEB-DL.DVP5.H265", "mv_bad_3", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "2160p", ResourceType: "WEB-DL"}),
		}
		r, err := sb.chain.ExecuteSubscribeSearch(ctx, subID, "manual", cands)
		if err != nil {
			t.Fatal(err)
		}
		sum := r.SelectedCount + r.RejectedL1Count + r.RejectedBlacklist + r.CoveredInFlight + r.CoveredExisting + r.DeltaInsufficient + r.FoldedBySeasonPack
		if sum > r.TotalFound {
			t.Fatalf("多版本决策卡统计口径超额（重复累加）: sum=%d > total_found=%d, round=%+v", sum, r.TotalFound, r)
		}
		if r.TotalFound != 6 || r.SelectedCount != 2 || r.CoveredInFlight != 1 || r.RejectedL1Count != 3 {
			t.Fatalf("多版本唯一候选统计不符预期: want total=6 sel=2 inflight=1 l1=3, got %+v", r)
		}
	})

	t.Run("F04_ReleaseLeasesByHashUnlocksRemainingEpisodes", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, err := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "半季包释放租约剧", Type: domain.MediaTypeTV, TMDBID: 61004, Season: 1, TotalEpisode: 10, StartEpisode: 1,
		}, true, false)
		if err != nil {
			t.Fatal(err)
		}
		// 下发一个全季包占坑 1..10，再下发另一个 hash 占坑第 11 集（另一条订阅）
		_, _ = sb.chain.ExecuteSubscribeSearch(ctx, subID, "immediate", []indexer.SearchResultItem{
			mkCand("HalfPack.S01.2160p.WEB-DL.H265", "hash_half_pack", &domain.ParsedMedia{BeginSeason: ptrInt(1), ResourcePix: "2160p", ResourceType: "WEB-DL"}),
		})
		otherID, _ := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "独立剧", Type: domain.MediaTypeTV, TMDBID: 61005, Season: 1, TotalEpisode: 1, StartEpisode: 1,
		}, true, false)
		_, _ = sb.chain.ExecuteSubscribeSearch(ctx, otherID, "immediate", []indexer.SearchResultItem{
			mkCand("Other.S01E01.2160p.WEB-DL.H265", "hash_other", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "2160p", ResourceType: "WEB-DL"}),
		})
		// 模拟 E01/E02 入库（消耗 2 条租约，剩余 8 条）
		_ = sb.chain.HandleIngestEvent(ctx, TransferCompleteEventPayload{SubscribeID: subID, Season: 1, Episodes: []int{1, 2}})
		released := sb.chain.ReleaseLeasesByHash("HASH_HALF_PACK")
		if released != 8 {
			t.Fatalf("期望释放半季包剩余 8 条在途租约，实际=%d", released)
		}
		rem := sb.chain.ActiveLeasesSnapshot()
		if len(rem) != 1 || rem[0].DownloadHash != "hash_other" {
			t.Fatalf("应仅保留无关种子的 1 条在途租约，实际=%+v", rem)
		}
	})

	t.Run("F05_SecondarySeasonPackFoldAndRejectedDetailRetention", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, err := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "多全季包与明细留存剧", Type: domain.MediaTypeTV, TMDBID: 61006, Season: 1, TotalEpisode: 12, StartEpisode: 1,
			FilterGroups: []string{"strict_l1"},
		}, true, false)
		if err != nil {
			t.Fatal(err)
		}
		// 2 个合格全季包 + 1 条单集 + 5 条 L1 淘汰 -> 次优全季包也必须进入 folded_by_pack，保证分项之和 == TotalFound
		cands := []indexer.SearchResultItem{
			mkCand("DualPack.S01.Complete.2160p.REMUX.中字", "pack_top", &domain.ParsedMedia{BeginSeason: ptrInt(1), ResourcePix: "2160p", ResourceType: "REMUX", SubtitleTags: []string{"中字"}},
				func(ti *domain.TorrentInfo) { ti.Size = 24 * 1024 * 1024 * 1024; ti.Seeders = 80 }),
			mkCand("DualPack.S01.Complete.1080p.WEB-DL.中字", "pack_second", &domain.ParsedMedia{BeginSeason: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL", SubtitleTags: []string{"中字"}},
				func(ti *domain.TorrentInfo) { ti.Size = 15 * 1024 * 1024 * 1024; ti.Seeders = 40 }),
			mkCand("DualPack.S01E01.1080p.WEB-DL.中字", "ep_single", &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(1), ResourcePix: "1080p", ResourceType: "WEB-DL", SubtitleTags: []string{"中字"}},
				func(ti *domain.TorrentInfo) { ti.Size = 2 * 1024 * 1024 * 1024; ti.Seeders = 30 }),
		}
		for i := 0; i < 5; i++ {
			cands = append(cands, mkCand(fmt.Sprintf("DualPack.S01E0%d.CAM", i+1), fmt.Sprintf("bad_cam_%d", i),
				&domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(i + 1), ResourceType: "CAM"}))
		}
		r, err := sb.chain.ExecuteSubscribeSearch(ctx, subID, "manual", cands)
		if err != nil {
			t.Fatal(err)
		}
		sum := r.SelectedCount + r.FoldedBySeasonPack + r.RejectedL1Count + r.RejectedBlacklist + r.CoveredInFlight + r.CoveredExisting + r.DeltaInsufficient
		if sum != r.TotalFound {
			t.Fatalf("决策卡汇总分项之和(%d)必须严格等于 TotalFound(%d): %+v", sum, r.TotalFound, r)
		}
		if r.SelectedCount != 1 || r.FoldedBySeasonPack != 2 || r.RejectedL1Count != 5 {
			t.Fatalf("期望 selected=1 folded=2(含次优全季包与单集) rejected_l1=5，实际 %+v", r)
		}

		// 验证 trimRoundCandidates 在大量高分 skipped 存在时仍为 rejected_l1 保留代表性明细
		raw := make([]CandidateDecisionRecord, 0, 183)
		raw = append(raw, CandidateDecisionRecord{CandidateID: "sel-1", Outcome: "selected", EncodedPriority: 5000})
		for i := 0; i < 177; i++ {
			raw = append(raw, CandidateDecisionRecord{CandidateID: fmt.Sprintf("cov-%d", i), Outcome: "rejected_existing", EncodedPriority: 4000 - i})
		}
		for i := 0; i < 5; i++ {
			raw = append(raw, CandidateDecisionRecord{CandidateID: fmt.Sprintf("rej-%d", i), Outcome: "rejected_l1", EncodedPriority: 0})
		}
		trimmed := trimRoundCandidates(raw, MaxDecisionCandidatesPerRound)
		if len(trimmed) != MaxDecisionCandidatesPerRound {
			t.Fatalf("截断后应为 %d 条，实际 %d", MaxDecisionCandidatesPerRound, len(trimmed))
		}
		rejKept := 0
		selKept := 0
		for _, rec := range trimmed {
			if rec.Outcome == "rejected_l1" {
				rejKept++
			}
			if rec.Outcome == "selected" {
				selKept++
			}
		}
		if selKept != 1 || rejKept != 5 {
			t.Fatalf("截断后应保留 1 条 selected 与全部 5 条 rejected_l1，实际 sel=%d rej=%d", selKept, rejKept)
		}
	})
}

// TestAudit500ChainAdaptersLeasesAndCards 验证 540+ 实测暴露的链路核心修复：
// 1. GetMediaDetail 兼容 themoviedb/tmdb_id 与 SearchMedia 精确排序+混合中英/逗号重试；
// 2. EventSubscribeDeleted / ReleaseLeasesBySubscribeID 防删除重加 ID 复用被残留租约锁死；
// 3. 决策卡 folded_by_pack / rejected_inflight / 推流失败 errRec 元数据字段完整性；
// 4. FetchRSSFeeds 公开站默认公共 RSS 兜底零配置抓取。
func TestAudit500ChainAdaptersLeasesAndCards(t *testing.T) {
	t.Run("G01_MetadataGetDetailAliasAndSearchMediaRankingFallback", func(t *testing.T) {
		ctx := context.Background()
		var searchQueries []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/movie/14161":
				_, _ = w.Write([]byte(`{"id":14161,"title":"2012","original_title":"2012","original_language":"en","release_date":"2009-10-10","genres":[{"id":28,"name":"动作"}],"origin_country":["US"]}`))
			case "/movie/14161/credits", "/movie/14161/images", "/movie/14161/external_ids", "/movie/14161/release_dates", "/movie/14161/recommendations":
				_, _ = w.Write([]byte(`{}`))
			case "/search/movie":
				q := r.URL.Query().Get("query")
				searchQueries = append(searchQueries, q)
				switch q {
				case "2012":
					_, _ = w.Write([]byte(`{"page":1,"results":[{"id":750900,"title":"2012","release_date":"2020-01-01","vote_count":1,"vote_average":10.0},{"id":555,"title":"2012世界末日","release_date":"2008-01-01","vote_count":45,"vote_average":5.1},{"id":14161,"title":"2012","original_title":"2012","release_date":"2009-10-10","vote_count":12000,"vote_average":5.9}]}`))
				case "Biong Biong 地球娱乐室", "轮回七次的恶役千金，在前敌国享受随心所欲的新婚生活":
					_, _ = w.Write([]byte(`{"page":1,"results":[]}`))
				case "地球娱乐室":
					_, _ = w.Write([]byte(`{"page":1,"results":[{"id":2001,"name":"Biong Biong 地球娱乐室","first_air_date":"2022-06-24","vote_count":60}]}`))
				case "轮回七次的恶役千金":
					_, _ = w.Write([]byte(`{"page":1,"results":[{"id":2002,"name":"轮回七次的恶役千金，在前敌国享受随心所欲的新婚生活","first_air_date":"2024-01-07","vote_count":120}]}`))
				default:
					_, _ = w.Write([]byte(`{"page":1,"results":[]}`))
				}
			case "/search/tv", "/search/multi":
				q := r.URL.Query().Get("query")
				searchQueries = append(searchQueries, q)
				switch q {
				case "地球娱乐室":
					_, _ = w.Write([]byte(`{"page":1,"results":[{"id":2001,"media_type":"tv","name":"Biong Biong 地球娱乐室","first_air_date":"2022-06-24","vote_count":60}]}`))
				case "轮回七次的恶役千金":
					_, _ = w.Write([]byte(`{"page":1,"results":[{"id":2002,"media_type":"tv","name":"轮回七次的恶役千金，在前敌国享受随心所欲的新婚生活","first_air_date":"2024-01-07","vote_count":120}]}`))
				default:
					_, _ = w.Write([]byte(`{"page":1,"results":[]}`))
				}
			default:
				_, _ = w.Write([]byte(`{}`))
			}
		}))
		defer srv.Close()

		tmdbCli := metadata.NewTMDBClient(metadata.TMDBConfig{
			APIKeyOrToken: "0123456789abcdef0123456789abcdef",
			BaseURL:       srv.URL,
			HTTPClient:    srv.Client(),
		})
		agg := metadata.NewAggregator(metadata.AggregatorConfig{TMDB: tmdbCli})
		adapter := NewMetadataAggregatorAdapter(agg, tmdbCli)

		for _, src := range []string{"themoviedb", "tmdb_id", metadata.SourceTMDB} {
			info, err := adapter.GetMediaDetail(ctx, src, "14161", domain.MediaTypeMovie)
			if err != nil || info == nil || info.TMDBID != 14161 {
				t.Fatalf("GetMediaDetail(%q, 14161) 应正常解析 TMDB 详情: info=%+v err=%v", src, info, err)
			}
		}

		ranked, err := adapter.SearchMedia(ctx, "2012", domain.MediaTypeMovie, 1)
		if err != nil || len(ranked) != 3 || ranked[0].TMDBID != 14161 || ranked[0].VoteCount != 12000 {
			t.Fatalf("SearchMedia(2012) 应保留 VoteCount 并优先排序高热度精确匹配正片 14161: got=%+v err=%v", ranked, err)
		}

		if resMixed, err := adapter.SearchMedia(ctx, "Biong Biong 地球娱乐室", domain.MediaTypeTV, 1); err != nil || len(resMixed) == 0 || resMixed[0].TMDBID != 2001 {
			t.Fatalf("混合中英片名应降级搜纯中文段命中 2001: got=%+v err=%v queries=%v", resMixed, err, searchQueries)
		}
		if resLong, err := adapter.SearchMedia(ctx, "轮回七次的恶役千金，在前敌国享受随心所欲的新婚生活", domain.MediaTypeTV, 1); err != nil || len(resLong) == 0 || resLong[0].TMDBID != 2002 {
			t.Fatalf("逗号长标题应截取前半主片名重试命中 2002: got=%+v err=%v", resLong, err)
		}
	})

	t.Run("G02_DeleteEventLeaseReleaseAndDecisionRecordCompleteness", func(t *testing.T) {
		ctx := context.Background()
		sb := newSubscribeSandbox(t)
		subID, err := sb.chain.AddSubscribe(ctx, &SubscribeRecord{
			Name: "决策卡与租约清理剧", Type: domain.MediaTypeTV, TMDBID: 62001, Season: 1, TotalEpisode: 6, StartEpisode: 1,
		}, true, false)
		if err != nil {
			t.Fatal(err)
		}
		mkFull := func(title, hash, desc, site, dom string, ep int) indexer.SearchResultItem {
			item := mkCand(title, hash, &domain.ParsedMedia{BeginSeason: ptrInt(1), BeginEpisode: ptrInt(ep), ResourcePix: "2160p", ResourceType: "WEB-DL"})
			item.Torrent.Description = desc
			item.Torrent.SiteName = site
			item.Torrent.SiteDomain = dom
			item.Torrent.Enclosure = "https://" + dom + "/dl/" + hash
			item.Torrent.PageURL = "https://" + dom + "/t/" + hash
			item.Torrent.Size = 4 << 30
			item.Torrent.Seeders = 25
			return item
		}
		cands := []indexer.SearchResultItem{
			mkFull("Show.S01E01.2160p.WEB-DL-TopGrp", "h_top", "Top 副标题", "TopSite", "top.example", 1),
			mkFull("Show.S01E01.2160p.WEB-DL-LowGrp", "h_dup", "Dup 副标题", "DupSite", "dup.example", 1),
		}
		// 1. 同一集被覆盖为 rejected_inflight 时，必须保留站点/域名/描述/链接/体积等完整元数据
		round, err := sb.chain.ExecuteSubscribeSearch(ctx, subID, "manual", cands)
		if err != nil {
			t.Fatal(err)
		}
		var dupFound bool
		for _, rec := range round.Candidates {
			if rec.Outcome == "rejected_inflight" {
				dupFound = true
				if rec.SiteDomain != "dup.example" || rec.Description != "Dup 副标题" || rec.PageURL == "" || rec.Size == 0 || rec.Seeders != 25 {
					t.Fatalf("rejected_inflight 决策卡元数据缺失: %+v", rec)
				}
			}
		}
		if !dupFound {
			t.Fatalf("预期存在 rejected_inflight 决策卡: %+v", round.Candidates)
		}

		// 2. 推送下载失败时 errRec 也必须保留完整元数据
		sb.disp.dispatchErr = errors.New("qb offline")
		roundErr, err := sb.chain.ExecuteSubscribeSearch(ctx, subID, "manual", []indexer.SearchResultItem{
			mkFull("Show.S01E02.2160p.WEB-DL-Grp", "h_err", "Err 副标题", "ErrSite", "err.example", 2),
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(roundErr.Candidates) != 1 || roundErr.Candidates[0].SiteDomain != "err.example" || roundErr.Candidates[0].InfoHash != "h_err" || roundErr.Candidates[0].Enclosure == "" {
			t.Fatalf("推送失败决策卡 errRec 元数据缺失: %+v", roundErr.Candidates)
		}
		sb.disp.dispatchErr = nil

		// 3. 发布 EventSubscribeDeleted 后，同 subID 关联租约必须全量清除
		if len(sb.chain.ActiveLeasesSnapshot()) == 0 {
			t.Fatal("前置条件失败：期望存在活跃租约")
		}
		memBus := eventbus.New(16)
		defer memBus.Close()
		unsubReal := sb.chain.BindEvents(memBus)
		defer unsubReal()
		memBus.Publish(ctx, domain.EventSubscribeDeleted, map[string]any{"subscribe_id": subID})
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) {
			if len(sb.chain.ActiveLeasesSnapshot()) == 0 {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if rem := sb.chain.ActiveLeasesSnapshot(); len(rem) != 0 {
			t.Fatalf("收到 EventSubscribeDeleted 后应释放订阅全部租约，实际残留=%+v", rem)
		}
	})

	t.Run("G03_PublicSiteDefaultRSSFallbackFetch", func(t *testing.T) {
		ctx := context.Background()
		reg, err := indexer.NewBundleRegistry("")
		if err != nil {
			t.Fatal(err)
		}
		repo := &stubSiteRepo{sites: []indexer.RuntimeSiteConfig{
			{ID: 1, Name: "Mikan", Domain: "mikanani.me", URL: "https://mikanani.me/", Public: true, IsActive: true, Pri: 1},
			{ID: 2, Name: "Anibt", Domain: "anibt.net", URL: "https://anibt.net/", Public: true, IsActive: true, Pri: 2},
		}}
		sc := NewSiteChain(reg, nil, nil, nil, repo)
		var hitHosts []string
		var hitMu sync.Mutex
		sc.SetHTTPClient(&http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				hitMu.Lock()
				hitHosts = append(hitHosts, r.URL.Host+r.URL.Path)
				hitMu.Unlock()
				body := `<?xml version="1.0"?><rss version="2.0"><channel><item><title>[Test] Anime - 01</title><enclosure url="magnet:?xt=urn:btih:1111111111111111111111111111111111111111" type="application/x-bittorrent" length="1024"/></item></channel></rss>`
				if r.URL.Host == "anibt.net" {
					body = `<?xml version="1.0"?><rss version="2.0" xmlns:anibt="https://anibt.net/ns"><channel><item><title>[Ani] Ep 01</title><anibt:torrenturl>magnet:?xt=urn:btih:2222222222222222222222222222222222222222</anibt:torrenturl><anibt:filesize>500 MiB</anibt:filesize></item></channel></rss>`
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/rss+xml"}},
					Body:       io.NopCloser(strings.NewReader(body)),
				}, nil
			}),
		})
		items, err := sc.FetchRSSFeeds(ctx, nil, 2)
		if err != nil || len(items) != 2 {
			t.Fatalf("公开站未配 Runtime.RSS 时应走默认公共 RSS 成功抓回 2 条，实际 len=%d err=%v hits=%v", len(items), err, hitHosts)
		}
	})
}

type stubSiteRepo struct {
	sites []indexer.RuntimeSiteConfig
}

func (r *stubSiteRepo) ListActiveSites(_ context.Context) ([]indexer.RuntimeSiteConfig, error) {
	return r.sites, nil
}
func (r *stubSiteRepo) UpdateSiteCredentials(_ context.Context, _ int64, _, _ string) error {
	return nil
}
func (r *stubSiteRepo) SaveSiteUserData(_ context.Context, _ *indexer.SiteUserData) error {
	return nil
}
