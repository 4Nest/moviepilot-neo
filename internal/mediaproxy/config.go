// Package mediaproxy 实现 MoviePilot-Neo-Go 内置 Neo-Warp Emby/Jellyfin 极致秒开 302 反代引擎。
// 硬边界：仅支持 Emby 与 Jellyfin，严禁支持 Plex 反代；本包位于 L2，仅依赖 L0 internal/domain 窄接口。
package mediaproxy

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

var (
	ErrPlexProxyForbidden = errors.New("mediaproxy: 架构红线禁止对 Plex 启用 302 反代（Plex 仅支持精准局部刷新）")
	ErrInvalidUpstreamURL = errors.New("mediaproxy: 上游 Emby/Jellyfin 地址无效")
	ErrInvalidNeoSig      = errors.New("mediaproxy: 无效或已过期的 neo_sig 直通令牌")
)

// IPBucketMode 控制直链缓存的 IP 分桶维度。
type IPBucketMode string

const (
	IPBucketServerEgress IPBucketMode = "server_egress" // 默认：同宿主机统一出口共享直链缓存
	IPBucketClientIP     IPBucketMode = "client_ip"     // 多出口/CDN 场景按客户端真实 IP 分桶
)

// ClientFilterMode 控制客户端 UA/X-Emby-Client 过滤模式。
type ClientFilterMode string

const (
	ClientFilterOff       ClientFilterMode = "off"
	ClientFilterBlacklist ClientFilterMode = "blacklist"
	ClientFilterWhitelist ClientFilterMode = "whitelist"
)

// Config 定义 Neo-Warp 反代引擎的全部运行配置与 L0 窄接口依赖。
type Config struct {
	Enabled         bool   `json:"enabled"`
	ListenAddr      string `json:"listen_addr"`
	ServerName      string `json:"server_name"`
	ServerType      string `json:"server_type"` // 仅允许 "emby" 或 "jellyfin"（严禁 "plex"）
	UpstreamURL     string `json:"upstream_url"`
	DefaultStorage  string `json:"default_storage"`
	SigningSecret   string `json:"-"` // HMAC-SHA256 签发 neo_sig；严禁明文外泄

	// 起播加速核心开关
	BlockFFprobeOnHit       bool          `json:"block_ffprobe_on_hit"`
	DisableTranscodeForStrm bool          `json:"disable_transcode_for_strm"`
	HeadDirect302           bool          `json:"head_direct_302"` // true: HEAD 秒回 302；false: HEAD 秒回 200+精确 Content-Length
	IPBucketMode            IPBucketMode  `json:"ip_bucket_mode"`
	TrustedProxies          []string      `json:"trusted_proxies,omitempty"`
	LinkRefreshAhead        time.Duration `json:"link_refresh_ahead"`
	LinkFallbackTTL         time.Duration `json:"link_fallback_ttl"`
	NeoSigTTL               time.Duration `json:"neo_sig_ttl"`

	// 两级智能预热（详情页 T-3s + 片尾进度 T-180s）
	PrewarmOnDetail      bool `json:"prewarm_on_detail"`
	PrewarmOnProgress    bool `json:"prewarm_on_progress"`
	PrewarmLeadSeconds   int  `json:"prewarm_lead_seconds"`   // 默认 180s
	PrewarmEpisodesAhead int  `json:"prewarm_episodes_ahead"` // 默认 2（范围 1~2）
	PrewarmMaxPerMinute  int  `json:"prewarm_max_per_minute"` // 默认 30

	// Web 跨域补丁与外部播放器
	ModifyBaseHtmlPlayer bool   `json:"modify_base_html_player"`
	ExternalPlayerURL    string `json:"external_player_url,omitempty"`

	// 边缘缓存与 Emby 字幕样式增强
	ImageCacheTTL        time.Duration `json:"image_cache_ttl"`
	ImageCacheMaxBytes   int64         `json:"image_cache_max_bytes"`
	SubtitleCacheTTL     time.Duration `json:"subtitle_cache_ttl"`
	SubtitleCacheMaxBytes int64        `json:"subtitle_cache_max_bytes"`
	EnableEmbySRTToASS   bool          `json:"enable_emby_srt_to_ass"`
	ASSStyleHeader       string        `json:"ass_style_header,omitempty"`

	// 客户端 UA 过滤器
	ClientFilterMode     ClientFilterMode `json:"client_filter_mode"`
	ClientFilterPatterns []string         `json:"client_filter_patterns,omitempty"`

	// 路径投影（用于将 Emby 看到的 STRM 路径反推为 MediaRelPath）
	StrmRoots []string `json:"strm_roots,omitempty"`

	// L0 窄接口依赖注入（由 L4 cmd/mp-neo 装配，严禁直接导入兄弟 L2 包）
	CloudResolver domain.CloudLinkResolver `json:"-"`
	StrmStore     domain.StrmMetaStore     `json:"-"`
	MediaReader   domain.MediaServerReader `json:"-"`
	Logger        *slog.Logger             `json:"-"`
}

func (c *Config) validateAndApplyDefaults() (*url.URL, []*net.IPNet, error) {
	st := strings.ToLower(strings.TrimSpace(c.ServerType))
	if st == "plex" {
		return nil, nil, ErrPlexProxyForbidden
	}
	if st == "" {
		st = "emby"
	}
	if st != "emby" && st != "jellyfin" {
		return nil, nil, ErrPlexProxyForbidden
	}
	c.ServerType = st

	u, err := url.Parse(strings.TrimSpace(c.UpstreamURL))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, nil, ErrInvalidUpstreamURL
	}

	if c.DefaultStorage == "" {
		c.DefaultStorage = "u115"
	}
	if c.SigningSecret == "" {
		buf := make([]byte, 32)
		_, _ = rand.Read(buf)
		c.SigningSecret = hex.EncodeToString(buf)
	}
	if c.IPBucketMode == "" {
		c.IPBucketMode = IPBucketServerEgress
	}
	if c.LinkRefreshAhead <= 0 {
		c.LinkRefreshAhead = 120 * time.Second
	}
	if c.LinkFallbackTTL <= 0 {
		c.LinkFallbackTTL = 10 * time.Minute
	}
	if c.NeoSigTTL <= 0 {
		c.NeoSigTTL = 6 * time.Hour
	}
	if c.PrewarmLeadSeconds <= 0 {
		c.PrewarmLeadSeconds = 180
	}
	if c.PrewarmEpisodesAhead <= 0 {
		c.PrewarmEpisodesAhead = 2
	}
	if c.PrewarmEpisodesAhead > 2 {
		c.PrewarmEpisodesAhead = 2
	}
	if c.PrewarmMaxPerMinute <= 0 {
		c.PrewarmMaxPerMinute = 30
	}
	if c.ImageCacheTTL <= 0 {
		c.ImageCacheTTL = 24 * time.Hour
	}
	if c.ImageCacheMaxBytes <= 0 {
		c.ImageCacheMaxBytes = 128 * 1024 * 1024
	}
	if c.SubtitleCacheTTL <= 0 {
		c.SubtitleCacheTTL = 2 * time.Hour
	}
	if c.SubtitleCacheMaxBytes <= 0 {
		c.SubtitleCacheMaxBytes = 32 * 1024 * 1024
	}
	if c.ClientFilterMode == "" {
		c.ClientFilterMode = ClientFilterOff
	}
	if c.ASSStyleHeader == "" {
		c.ASSStyleHeader = defaultASSHeader
	}

	var trusted []*net.IPNet
	for _, raw := range c.TrustedProxies {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if strings.Contains(raw, "/") {
			if _, ipnet, err := net.ParseCIDR(raw); err == nil {
				trusted = append(trusted, ipnet)
			}
		} else if ip := net.ParseIP(raw); ip != nil {
			maskBits := 32
			if ip.To4() == nil {
				maskBits = 128
			}
			trusted = append(trusted, &net.IPNet{IP: ip, Mask: net.CIDRMask(maskBits, maskBits)})
		}
	}
	return u, trusted, nil
}

// MetricsSnapshot 汇总 Neo-Warp 实时运行与压测指标（供仪表盘 /cloud & /mediaproxy 展示）。
type MetricsSnapshot struct {
	Redirect302Total     int64   `json:"redirect_302_total"`
	CacheHits            int64   `json:"cache_hits"`
	CacheMisses          int64   `json:"cache_misses"`
	CacheHitRate         float64 `json:"cache_hit_rate"`
	SingleflightCoalesce int64   `json:"singleflight_coalesced"`
	HeadFastHandled      int64   `json:"head_fast_handled"`
	FFprobeBlocked       int64   `json:"ffprobe_blocked"`
	MediaStreamsInjected int64   `json:"media_streams_injected"`
	NeoSigFastPath       int64   `json:"neo_sig_fast_path"`
	PrewarmDetailCount   int64   `json:"prewarm_detail_count"`
	PrewarmProgressCount int64   `json:"prewarm_progress_count"`
	ImageCacheHits       int64   `json:"image_cache_hits"`
	SubtitleCacheHits    int64   `json:"subtitle_cache_hits"`
	SRTConvertedToASS    int64   `json:"srt_converted_to_ass"`
	SRTGuardSkipped      int64   `json:"srt_guard_skipped"`
	ActiveWebSockets     int64   `json:"active_websockets"`
	AvgRedirectLatencyUs float64 `json:"avg_redirect_latency_us"`
}

type metricsCollector struct {
	redirect302Total     atomic.Int64
	redirectLatencyUsSum atomic.Int64
	cacheHits            atomic.Int64
	cacheMisses          atomic.Int64
	singleflightCoalesce atomic.Int64
	headFastHandled      atomic.Int64
	ffprobeBlocked       atomic.Int64
	mediaStreamsInjected atomic.Int64
	neoSigFastPath       atomic.Int64
	prewarmDetailCount   atomic.Int64
	prewarmProgressCount atomic.Int64
	imageCacheHits       atomic.Int64
	subtitleCacheHits    atomic.Int64
	srtConvertedToASS    atomic.Int64
	srtGuardSkipped      atomic.Int64
	activeWebSockets     atomic.Int64
}

func (m *metricsCollector) snapshot() MetricsSnapshot {
	tot := m.redirect302Total.Load()
	hits := m.cacheHits.Load()
	misses := m.cacheMisses.Load()
	var hitRate float64
	if hits+misses > 0 {
		hitRate = float64(hits) / float64(hits+misses)
	}
	var avgUs float64
	if tot > 0 {
		avgUs = float64(m.redirectLatencyUsSum.Load()) / float64(tot)
	}
	return MetricsSnapshot{
		Redirect302Total:     tot,
		CacheHits:            hits,
		CacheMisses:          misses,
		CacheHitRate:         hitRate,
		SingleflightCoalesce: m.singleflightCoalesce.Load(),
		HeadFastHandled:      m.headFastHandled.Load(),
		FFprobeBlocked:       m.ffprobeBlocked.Load(),
		MediaStreamsInjected: m.mediaStreamsInjected.Load(),
		NeoSigFastPath:       m.neoSigFastPath.Load(),
		PrewarmDetailCount:   m.prewarmDetailCount.Load(),
		PrewarmProgressCount: m.prewarmProgressCount.Load(),
		ImageCacheHits:       m.imageCacheHits.Load(),
		SubtitleCacheHits:    m.subtitleCacheHits.Load(),
		SRTConvertedToASS:    m.srtConvertedToASS.Load(),
		SRTGuardSkipped:      m.srtGuardSkipped.Load(),
		ActiveWebSockets:     m.activeWebSockets.Load(),
		AvgRedirectLatencyUs: avgUs,
	}
}
