package mediaproxy

import (
	"container/list"
	"context"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

type linkCacheEntry struct {
	link      domain.CloudDirectLink
	refreshAt time.Time
}

// LinkCache 实现 UA/IP 亲和直链缓存、按 URL t=/x-oss-expires 提前 120s 续期与 singleflight 并发 Range 折叠。
type LinkCache struct {
	resolver       domain.CloudLinkResolver
	ipBucketMode   IPBucketMode
	trustedProxies []*net.IPNet
	refreshAhead   time.Duration
	fallbackTTL    time.Duration
	metrics        *metricsCollector

	mu      sync.RWMutex
	entries map[string]linkCacheEntry
	sf      singleflight.Group
}

func NewLinkCache(
	resolver domain.CloudLinkResolver,
	mode IPBucketMode,
	trusted []*net.IPNet,
	refreshAhead, fallbackTTL time.Duration,
	metrics *metricsCollector,
) *LinkCache {
	if mode == "" {
		mode = IPBucketServerEgress
	}
	if refreshAhead <= 0 {
		refreshAhead = 120 * time.Second
	}
	if fallbackTTL <= 0 {
		fallbackTTL = 10 * time.Minute
	}
	return &LinkCache{
		resolver:       resolver,
		ipBucketMode:   mode,
		trustedProxies: trusted,
		refreshAhead:   refreshAhead,
		fallbackTTL:    fallbackTTL,
		metrics:        metrics,
		entries:        make(map[string]linkCacheEntry),
	}
}

// ResolveIPBucket 根据 ip_bucket_mode 提取缓存分桶 IP：
// - server_egress（默认）返回固定 "egress"，同宿主机统一出口全设备共享；
// - client_ip 按 trusted_proxies 安全提取客户端真实 IP。
func (c *LinkCache) ResolveIPBucket(r *http.Request) string {
	if c.ipBucketMode != IPBucketClientIP || r == nil {
		return "egress"
	}
	return ExtractClientIP(r, c.trustedProxies)
}

// ExtractClientIP 仅在直连 Peer 位于 trusted_proxies 内时才信任 X-Forwarded-For / X-Real-IP。
func ExtractClientIP(r *http.Request, trusted []*net.IPNet) string {
	remoteHost := r.RemoteAddr
	if h, _, err := net.SplitHostPort(remoteHost); err == nil {
		remoteHost = h
	}
	peerIP := net.ParseIP(strings.TrimSpace(remoteHost))
	if peerIP != nil && isTrustedIP(peerIP, trusted) {
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			// 从右向左跳过受信任代理，取第一个不可信的真实客户端 IP
			parts := strings.Split(xff, ",")
			for i := len(parts) - 1; i >= 0; i-- {
				cand := strings.TrimSpace(parts[i])
				if ip := net.ParseIP(cand); ip != nil && !isTrustedIP(ip, trusted) {
					return ip.String()
				}
			}
			if first := strings.TrimSpace(parts[0]); first != "" {
				return first
			}
		}
		if xri := strings.TrimSpace(r.Header.Get("X-Real-IP")); xri != "" {
			if ip := net.ParseIP(xri); ip != nil {
				return ip.String()
			}
		}
	}
	return remoteHost
}

func isTrustedIP(ip net.IP, nets []*net.IPNet) bool {
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

func (c *LinkCache) cacheKey(req domain.CloudLinkRequest, ipBucket string) string {
	target := req.PickCode
	if target == "" && req.ShareCode != "" {
		target = "share:" + req.ShareCode + ":" + req.RemoteFileID
	}
	if target == "" {
		target = "path:" + req.CloudPath
	}
	ua := normalizeUA(req.UserAgent)
	return req.StorageSlug + "|" + target + "|" + ua + "|" + ipBucket
}

func normalizeUA(ua string) string {
	ua = strings.TrimSpace(ua)
	if ua == "" {
		return "default"
	}
	return ua
}

// GetOrResolve 极速命中缓存或 via singleflight 折叠并发 Range 风暴获取直链（提前 120s 续期）。
func (c *LinkCache) GetOrResolve(ctx context.Context, req domain.CloudLinkRequest, ipBucket string) (*domain.CloudDirectLink, bool, error) {
	key := c.cacheKey(req, ipBucket)
	now := time.Now()

	if !req.ForceRefresh {
		if hit, needBgRefresh, ok := c.lookup(key, now); ok {
			if c.metrics != nil {
				c.metrics.cacheHits.Add(1)
			}
			// 进入提前 120s 续期窗口：立刻先返回当前仍有效的缓存（0 延迟），后台静默续期！
			if needBgRefresh && c.resolver != nil {
				go func(rCopy domain.CloudLinkRequest) {
					rCopy.ForceRefresh = true
					rCopy.Priority = domain.QoSP0Realtime
					bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
					defer cancel()
					_, _ = c.fetchAndStore(bgCtx, key, rCopy)
				}(req)
			}
			return hit, true, nil
		}
	}

	if c.resolver == nil {
		return nil, false, ErrInvalidUpstreamURL
	}
	if c.metrics != nil {
		c.metrics.cacheMisses.Add(1)
	}

	val, err, shared := c.sf.Do(key, func() (any, error) {
		if !req.ForceRefresh {
			if hit, _, ok := c.lookup(key, time.Now()); ok {
				return hit, nil
			}
		}
		return c.fetchAndStore(ctx, key, req)
	})
	if shared && c.metrics != nil {
		c.metrics.singleflightCoalesce.Add(1)
	}
	if err != nil {
		return nil, false, err
	}
	link := *(val.(*domain.CloudDirectLink))
	return &link, shared, nil
}

func (c *LinkCache) lookup(key string, now time.Time) (*domain.CloudDirectLink, bool, bool) {
	c.mu.RLock()
	ent, ok := c.entries[key]
	c.mu.RUnlock()
	if !ok {
		return nil, false, false
	}
	if !ent.link.ExpiresAt.IsZero() && now.After(ent.link.ExpiresAt) {
		return nil, false, false
	}
	needRefresh := !ent.refreshAt.IsZero() && now.After(ent.refreshAt)
	cp := ent.link
	cp.FromCache = true
	return &cp, needRefresh, true
}

const maxLinkCacheEntries = 4096

func (c *LinkCache) fetchAndStore(ctx context.Context, key string, req domain.CloudLinkRequest) (*domain.CloudDirectLink, error) {
	link, err := c.resolver.ResolveDirectLink(ctx, req)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	exp := link.ExpiresAt
	if exp.IsZero() {
		exp = extractDirectLinkExpiry(link.URL, now, c.fallbackTTL)
		link.ExpiresAt = exp
	}
	refreshAt := exp.Add(-c.refreshAhead)
	if refreshAt.Before(now) {
		refreshAt = now.Add(15 * time.Second)
	}
	c.mu.Lock()
	if len(c.entries) >= maxLinkCacheEntries {
		for k, v := range c.entries {
			if !v.link.ExpiresAt.IsZero() && now.After(v.link.ExpiresAt) {
				delete(c.entries, k)
			}
		}
		for len(c.entries) >= maxLinkCacheEntries {
			var oldestKey string
			var oldestExp time.Time
			first := true
			for k, v := range c.entries {
				if first || v.link.ExpiresAt.Before(oldestExp) {
					oldestKey = k
					oldestExp = v.link.ExpiresAt
					first = false
				}
			}
			if oldestKey == "" {
				break
			}
			delete(c.entries, oldestKey)
		}
	}
	c.entries[key] = linkCacheEntry{
		link:      *link,
		refreshAt: refreshAt,
	}
	c.mu.Unlock()
	return link, nil
}

func extractDirectLinkExpiry(rawURL string, now time.Time, fallback time.Duration) time.Time {
	u, err := url.Parse(rawURL)
	if err == nil {
		q := u.Query()
		for _, k := range []string{"t", "x-oss-expires", "X-OSS-Expires", "Expires"} {
			v := strings.TrimSpace(q.Get(k))
			if v == "" {
				continue
			}
			var ts int64
			for i := 0; i < len(v); i++ {
				if v[i] < '0' || v[i] > '9' {
					ts = 0
					break
				}
				ts = ts*10 + int64(v[i]-'0')
			}
			if ts > 1577836800 && ts < 4102444800 {
				return time.Unix(ts, 0)
			}
		}
	}
	return now.Add(fallback)
}

// ============================
// 归一化边缘缓存键 & LRU 内存缓存（ImageCache / SubtitleCache）
// ============================

var dynamicQueryStripKeys = map[string]bool{
	"api_key":               true,
	"apikey":                true,
	"playsessionid":         true,
	"starttimeticks":        true,
	"x-playback-session-id": true,
	"tag":                   true,
	"x-emby-token":          true,
}

// NormalizedCacheKey 剥离动态鉴权与会话参数并归一化排序剩余参数，保证图片与字幕高缓存命中率。
func NormalizedCacheKey(u *url.URL) string {
	if u == nil {
		return ""
	}
	p := u.Path
	if len(p) >= 5 && strings.EqualFold(p[:5], "/emby") && (len(p) == 5 || p[5] == '/') {
		p = p[5:]
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	p = strings.ToLower(p)
	q := u.Query()
	keys := make([]string, 0, len(q))
	for k := range q {
		if dynamicQueryStripKeys[strings.ToLower(k)] {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) == 0 {
		return p
	}
	var sb strings.Builder
	sb.WriteString(p)
	sb.WriteByte('?')
	for i, k := range keys {
		if i > 0 {
			sb.WriteByte('&')
		}
		vals := append([]string(nil), q[k]...)
		sort.Strings(vals)
		sb.WriteString(strings.ToLower(k))
		sb.WriteByte('=')
		sb.WriteString(strings.Join(vals, ","))
	}
	return sb.String()
}

type edgeCacheValue struct {
	key         string
	body        []byte
	contentType string
	etag        string
	expiresAt   time.Time
}

// EdgeCache 是线程安全、按字节容量上限 LRU 淘汰的内存缓存，支撑 ImageCache 与 SubtitleCache。
type EdgeCache struct {
	mu       sync.Mutex
	maxBytes int64
	curBytes int64
	ttl      time.Duration
	ll       *list.List
	items    map[string]*list.Element
}

func NewEdgeCache(maxBytes int64, ttl time.Duration) *EdgeCache {
	if maxBytes <= 0 {
		maxBytes = 32 * 1024 * 1024
	}
	if ttl <= 0 {
		ttl = 2 * time.Hour
	}
	return &EdgeCache{
		maxBytes: maxBytes,
		ttl:      ttl,
		ll:       list.New(),
		items:    make(map[string]*list.Element),
	}
}

func (c *EdgeCache) Get(key string) (body []byte, contentType, etag string, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, exists := c.items[key]
	if !exists {
		return nil, "", "", false
	}
	val := el.Value.(*edgeCacheValue)
	if time.Now().After(val.expiresAt) {
		c.removeElementLocked(el)
		return nil, "", "", false
	}
	c.ll.MoveToFront(el)
	cp := make([]byte, len(val.body))
	copy(cp, val.body)
	return cp, val.contentType, val.etag, true
}

func (c *EdgeCache) Set(key string, body []byte, contentType, etag string) {
	size := int64(len(body))
	if size == 0 || size > c.maxBytes/4 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, exists := c.items[key]; exists {
		c.removeElementLocked(el)
	}
	for c.curBytes+size > c.maxBytes {
		back := c.ll.Back()
		if back == nil {
			break
		}
		c.removeElementLocked(back)
	}
	cp := make([]byte, len(body))
	copy(cp, body)
	val := &edgeCacheValue{
		key:         key,
		body:        cp,
		contentType: contentType,
		etag:        etag,
		expiresAt:   time.Now().Add(c.ttl),
	}
	el := c.ll.PushFront(val)
	c.items[key] = el
	c.curBytes += size
}

func (c *EdgeCache) removeElementLocked(el *list.Element) {
	val := el.Value.(*edgeCacheValue)
	c.curBytes -= int64(len(val.body))
	delete(c.items, val.key)
	c.ll.Remove(el)
}
