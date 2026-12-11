package cloud115

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"sync"
	"time"
)

// dnsCacheEntry 保存内部 DNS 解析结果的短 TTL 缓存，降低高频 115 API 调用的解析抖动。
type dnsCacheEntry struct {
	ips       []string
	expiresAt time.Time
}

type cachedDialer struct {
	dialer   *net.Dialer
	resolver *net.Resolver
	ttl      time.Duration

	mu    sync.RWMutex
	cache map[string]dnsCacheEntry
}

func newCachedDialer(timeout, keepAlive, dnsTTL time.Duration) *cachedDialer {
	return &cachedDialer{
		dialer: &net.Dialer{
			Timeout:   timeout,
			KeepAlive: keepAlive,
		},
		resolver: net.DefaultResolver,
		ttl:      dnsTTL,
		cache:    make(map[string]dnsCacheEntry),
	}
}

func (d *cachedDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return d.dialer.DialContext(ctx, network, addr)
	}
	// IP 字面量或 localhost 直连，避免不必要 DNS 缓存
	if net.ParseIP(host) != nil || host == "localhost" {
		return d.dialer.DialContext(ctx, network, addr)
	}

	ips := d.lookup(ctx, host)
	if len(ips) == 0 {
		return d.dialer.DialContext(ctx, network, addr)
	}
	var lastErr error
	for _, ip := range ips {
		conn, dialErr := d.dialer.DialContext(ctx, network, net.JoinHostPort(ip, port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	// 缓存 IP 全失败时失效缓存并回退标准拨号
	d.mu.Lock()
	delete(d.cache, host)
	d.mu.Unlock()
	if conn, dialErr := d.dialer.DialContext(ctx, network, addr); dialErr == nil {
		return conn, nil
	} else if lastErr != nil {
		return nil, dialErr
	}
	return nil, lastErr
}

func (d *cachedDialer) lookup(ctx context.Context, host string) []string {
	now := time.Now()
	d.mu.RLock()
	entry, ok := d.cache[host]
	d.mu.RUnlock()
	if ok && now.Before(entry.expiresAt) {
		return entry.ips
	}

	addrs, err := d.resolver.LookupHost(ctx, host)
	if err != nil || len(addrs) == 0 {
		return nil
	}
	d.mu.Lock()
	d.cache[host] = dnsCacheEntry{
		ips:       addrs,
		expiresAt: now.Add(d.ttl),
	}
	d.mu.Unlock()
	return addrs
}

// NewHTTP2Transport 构建面向 115 API 的 HTTP/2 TLS 会话复用常驻连接池与内部 DNS 缓存。
func NewHTTP2Transport() *http.Transport {
	cd := newCachedDialer(10*time.Second, 45*time.Second, 3*time.Minute)
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           cd.DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          128,
		MaxIdleConnsPerHost:   64,
		MaxConnsPerHost:       64,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		TLSClientConfig: &tls.Config{
			MinVersion:         tls.VersionTLS12,
			ClientSessionCache: tls.NewLRUClientSessionCache(128),
		},
	}
}
