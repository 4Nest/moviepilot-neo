package mediaserver

import (
	"context"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
)

// RefreshBatchFunc 在防抖窗口到期后一次性提交批量路径刷新。
type RefreshBatchFunc func(ctx context.Context, serverName string, paths []string) error

// RefreshDebouncer 实现 Emby / Jellyfin 30s 路径防抖批量局部刷新：
// 同一媒体服务器在窗口期内的密集入库路径自动去重、父子路径收敛后单次批量提交，避免高频扫库风暴。
type RefreshDebouncer struct {
	window   time.Duration
	onFlush  RefreshBatchFunc

	mu      sync.Mutex
	pending map[string]map[string]struct{} // serverName -> set(paths)
	timers  map[string]*time.Timer
	closed  bool
}

func NewRefreshDebouncer(window time.Duration, onFlush RefreshBatchFunc) *RefreshDebouncer {
	if window <= 0 {
		window = DefaultRefreshDebounce
	}
	return &RefreshDebouncer{
		window:  window,
		onFlush: onFlush,
		pending: make(map[string]map[string]struct{}),
		timers:  make(map[string]*time.Timer),
	}
}

// Add 将待刷新路径加入指定服务器的防抖队列并重置/启动窗口计时器。
func (d *RefreshDebouncer) Add(serverName, targetPath string) {
	p := normalizePosixPath(targetPath)
	if serverName == "" || p == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}
	if d.pending[serverName] == nil {
		d.pending[serverName] = make(map[string]struct{})
	}
	d.pending[serverName][p] = struct{}{}

	if old := d.timers[serverName]; old != nil {
		old.Reset(d.window)
		return
	}
	srv := serverName
	d.timers[srv] = time.AfterFunc(d.window, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = d.FlushServer(ctx, srv)
	})
}

// FlushServer 立刻排空并批量提交指定服务器的全部挂起刷新路径。
func (d *RefreshDebouncer) FlushServer(ctx context.Context, serverName string) error {
	d.mu.Lock()
	pathSet := d.pending[serverName]
	delete(d.pending, serverName)
	if t := d.timers[serverName]; t != nil {
		t.Stop()
		delete(d.timers, serverName)
	}
	d.mu.Unlock()

	if len(pathSet) == 0 || d.onFlush == nil {
		return nil
	}
	paths := compactRefreshPaths(pathSet)
	return d.onFlush(ctx, serverName, paths)
}

// FlushAll 排空所有服务器的待刷新批次（供优雅停机调用）。
func (d *RefreshDebouncer) FlushAll(ctx context.Context) error {
	d.mu.Lock()
	servers := make([]string, 0, len(d.pending))
	for s := range d.pending {
		servers = append(servers, s)
	}
	d.mu.Unlock()

	var firstErr error
	for _, s := range servers {
		if err := d.FlushServer(ctx, s); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// Close 停止新防抖计时并排空残留刷新批次。
func (d *RefreshDebouncer) Close(ctx context.Context) error {
	d.mu.Lock()
	d.closed = true
	d.mu.Unlock()
	return d.FlushAll(ctx)
}

// compactRefreshPaths 对同批次路径做去重和按目录收敛：如果某父目录已在批次中则折叠其子路径。
func compactRefreshPaths(set map[string]struct{}) []string {
	list := make([]string, 0, len(set))
	for p := range set {
		list = append(list, p)
	}
	sort.Slice(list, func(i, j int) bool {
		if len(list[i]) != len(list[j]) {
			return len(list[i]) < len(list[j])
		}
		return list[i] < list[j]
	})

	var out []string
	for _, cand := range list {
		covered := false
		for _, kept := range out {
			// 仅当 kept 是无扩展名的目录且为 cand 祖先时折叠
			if path.Ext(path.Base(kept)) == "" && (cand == kept || strings.HasPrefix(cand, kept+"/")) {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, cand)
		}
	}
	return out
}
