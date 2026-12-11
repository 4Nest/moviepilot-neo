package chain

import (
	"context"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// DashboardSnapshot 对应前端 Bento 仪表盘全量实时指标聚合。
type DashboardSnapshot struct {
	GeneratedAt        time.Time             `json:"generated_at"`
	Storage            StorageMetric         `json:"storage"`
	Cloud115           Cloud115Metric        `json:"cloud115"`
	NeoWarp            NeoWarpMetric         `json:"neo_warp"`
	MediaLibrary       MediaLibraryMetric    `json:"media_library"`
	Download           DownloadMetric        `json:"download"`
	PendingApprovals   PendingApprovalMetric `json:"pending_approvals"`
	RecentTransfers    []RecentTransferItem  `json:"recent_transfers"`
	ActiveSubscribes   int                   `json:"active_subscribes"`
	SiteCircuitOpenCnt int                   `json:"site_circuit_open_count"`
}

type StorageMetric struct {
	TotalBytes int64 `json:"total_bytes"`
	UsedBytes  int64 `json:"used_bytes"`
	FreeBytes  int64 `json:"free_bytes"`
}

type Cloud115Metric struct {
	TotalBytes  int64                  `json:"total_bytes"`
	UsedBytes   int64                  `json:"used_bytes"`
	FreeBytes   int64                  `json:"free_bytes"`
	GuardState  domain.CloudGuardState `json:"guard_state"`
	StrmCount   int64                  `json:"strm_count"`
}

type NeoWarpMetric struct {
	Enabled         bool    `json:"enabled"`
	RedirectsToday  int64   `json:"redirects_today"`
	PrewarmHitRate  float64 `json:"prewarm_hit_rate"`
	AvgLatencyMs    float64 `json:"avg_latency_ms"`
	MediaInfoCached int64   `json:"mediainfo_cached"`
}

type MediaLibraryMetric struct {
	MovieCount   int64 `json:"movie_count"`
	TVCount      int64 `json:"tv_count"`
	EpisodeCount int64 `json:"episode_count"`
	UserCount    int64 `json:"user_count"`
}

type DownloadMetric struct {
	ActiveCount     int   `json:"active_count"`
	DownloadSpeedBS int64 `json:"download_speed_bps"`
	UploadSpeedBS   int64 `json:"upload_speed_bps"`
}

type PendingApprovalMetric struct {
	EmbyDeleteConfirm int `json:"emby_delete_confirm"`
	SubscribeApproval int `json:"subscribe_approval"`
}

type RecentTransferItem struct {
	ID            int64  `json:"id"`
	Title         string `json:"title"`
	SeasonEpisode string `json:"season_episode,omitempty"`
	DestStorage   string `json:"dest_storage"`
	CloudUploaded bool   `json:"cloud_uploaded"`
	StrmPath      string `json:"strm_path,omitempty"`
	Status        bool   `json:"status"`
	Date          string `json:"date"`
}

// DashboardDataSource 抽象仪表盘各维度的只读聚合接口（由 L4 注入各模块提供器）。
type DashboardDataSource interface {
	GetStorageMetric(ctx context.Context) StorageMetric
	GetCloud115Metric(ctx context.Context) Cloud115Metric
	GetNeoWarpMetric(ctx context.Context) NeoWarpMetric
	GetMediaLibraryMetric(ctx context.Context) MediaLibraryMetric
	GetDownloadMetric(ctx context.Context) DownloadMetric
	GetPendingApprovals(ctx context.Context) PendingApprovalMetric
	ListRecentTransfers(ctx context.Context, limit int) []RecentTransferItem
	CountActiveSubscribes(ctx context.Context) int
	CountOpenSiteCircuits(ctx context.Context) int
}

// DashboardChain 聚合全站仪表盘实时数据。
type DashboardChain struct {
	source DashboardDataSource
}

// NewDashboardChain 创建仪表盘编排链。
func NewDashboardChain(source DashboardDataSource) *DashboardChain {
	return &DashboardChain{source: source}
}

// Snapshot 生成实时仪表盘快照。
func (c *DashboardChain) Snapshot(ctx context.Context) DashboardSnapshot {
	snap := DashboardSnapshot{GeneratedAt: time.Now().UTC()}
	if c.source == nil {
		return snap
	}
	snap.Storage = c.source.GetStorageMetric(ctx)
	snap.Cloud115 = c.source.GetCloud115Metric(ctx)
	snap.NeoWarp = c.source.GetNeoWarpMetric(ctx)
	snap.MediaLibrary = c.source.GetMediaLibraryMetric(ctx)
	snap.Download = c.source.GetDownloadMetric(ctx)
	snap.PendingApprovals = c.source.GetPendingApprovals(ctx)
	snap.RecentTransfers = c.source.ListRecentTransfers(ctx, 10)
	snap.ActiveSubscribes = c.source.CountActiveSubscribes(ctx)
	snap.SiteCircuitOpenCnt = c.source.CountOpenSiteCircuits(ctx)
	return snap
}
