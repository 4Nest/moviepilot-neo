package metadata

import (
	"container/list"
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/domain"
)

// singleflightCall 表示单次合并中的异步在途调用，通过 waiters 计数确保仅当全部等待方均取消时才中止底层请求。
type singleflightCall[T any] struct {
	done    chan struct{}
	waiters int
	cancel  context.CancelFunc
	val     T
	err     error
}

// singleflightGroup 将同一 Key 的并发上游调用合并为单次真实执行，
// 同时支持单等待方超时/取消安全脱敏（不会误杀同组的其他并发等待方）。
type singleflightGroup[T any] struct {
	mu    sync.Mutex
	calls map[string]*singleflightCall[T]
}

func newSingleflightGroup[T any]() *singleflightGroup[T] {
	return &singleflightGroup[T]{
		calls: make(map[string]*singleflightCall[T]),
	}
}

// Do 对相同 key 的并发调用合并执行 fn；当所有等待方的 ctx 均退出时才取消共享 callCtx。
func (g *singleflightGroup[T]) Do(ctx context.Context, key string, fn func(callCtx context.Context) (T, error)) (T, error) {
	var zero T
	if ctx != nil && ctx.Err() != nil {
		return zero, ctx.Err()
	}
	if g == nil || key == "" {
		return fn(ctx)
	}

	g.mu.Lock()
	if g.calls == nil {
		g.calls = make(map[string]*singleflightCall[T])
	}
	if call, ok := g.calls[key]; ok {
		call.waiters++
		g.mu.Unlock()
		return g.awaitCall(ctx, key, call)
	}

	baseCtx := context.Background()
	if ctx != nil {
		baseCtx = context.WithoutCancel(ctx)
	}
	callCtx, cancel := context.WithCancel(baseCtx)
	call := &singleflightCall[T]{
		done:    make(chan struct{}),
		waiters: 1,
		cancel:  cancel,
	}
	g.calls[key] = call
	g.mu.Unlock()

	go func() {
		defer func() {
			if r := recover(); r != nil {
				call.err = fmt.Errorf("singleflight panic: %v", r)
			}
			cancel()
			g.mu.Lock()
			if g.calls[key] == call {
				delete(g.calls, key)
			}
			g.mu.Unlock()
			close(call.done)
		}()
		call.val, call.err = fn(callCtx)
	}()

	return g.awaitCall(ctx, key, call)
}

func (g *singleflightGroup[T]) awaitCall(ctx context.Context, key string, call *singleflightCall[T]) (T, error) {
	if ctx == nil {
		<-call.done
		return call.val, call.err
	}
	select {
	case <-call.done:
		return call.val, call.err
	case <-ctx.Done():
		g.mu.Lock()
		call.waiters--
		if call.waiters <= 0 {
			if g.calls[key] == call {
				delete(g.calls, key)
			}
			call.cancel()
		}
		g.mu.Unlock()
		var zero T
		return zero, ctx.Err()
	}
}

type ttlLRUEntry[V any] struct {
	key       string
	val       V
	expiresAt time.Time
}

// ttlLRUCache 提供线程安全的有界 LRU + TTL 内存缓存，容量满时先淘汰已过期项再按最久未使用顺序淘汰。
type ttlLRUCache[V any] struct {
	mu       sync.Mutex
	capacity int
	ll       *list.List
	items    map[string]*list.Element
}

func newTTLLRUCache[V any](capacity int) *ttlLRUCache[V] {
	if capacity < 1 {
		capacity = 256
	}
	return &ttlLRUCache[V]{
		capacity: capacity,
		ll:       list.New(),
		items:    make(map[string]*list.Element, min(capacity, 256)),
	}
}

func (c *ttlLRUCache[V]) get(key string) (V, bool) {
	var zero V
	if c == nil || key == "" {
		return zero, false
	}
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		return zero, false
	}
	elem, ok := c.items[key]
	if !ok {
		return zero, false
	}
	ent := elem.Value.(*ttlLRUEntry[V])
	if !ent.expiresAt.IsZero() && now.After(ent.expiresAt) {
		c.ll.Remove(elem)
		delete(c.items, key)
		return zero, false
	}
	c.ll.MoveToFront(elem)
	return ent.val, true
}

func (c *ttlLRUCache[V]) set(key string, val V, ttl time.Duration) {
	if c == nil || key == "" || ttl <= 0 {
		return
	}
	now := time.Now()
	exp := now.Add(ttl)

	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ll == nil {
		c.ll = list.New()
	}
	if c.items == nil {
		c.items = make(map[string]*list.Element, min(c.capacity, 256))
	}
	if elem, ok := c.items[key]; ok {
		ent := elem.Value.(*ttlLRUEntry[V])
		ent.val = val
		ent.expiresAt = exp
		c.ll.MoveToFront(elem)
		return
	}
	// 容量满时优先清理尾部已过期条目，仍满则淘汰最久未使用条目
	for c.ll.Len() >= c.capacity {
		back := c.ll.Back()
		if back == nil {
			break
		}
		oldEnt := back.Value.(*ttlLRUEntry[V])
		c.ll.Remove(back)
		delete(c.items, oldEnt.key)
	}
	// 顺便清理 1 条尾部过期项防冷键占坑
	if back := c.ll.Back(); back != nil {
		if oldEnt := back.Value.(*ttlLRUEntry[V]); !oldEnt.expiresAt.IsZero() && now.After(oldEnt.expiresAt) {
			c.ll.Remove(back)
			delete(c.items, oldEnt.key)
		}
	}
	elem := c.ll.PushFront(&ttlLRUEntry[V]{
		key:       key,
		val:       val,
		expiresAt: exp,
	})
	c.items[key] = elem
}

func (c *ttlLRUCache[V]) clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	if c.ll != nil {
		c.ll.Init()
	}
	if c.items != nil {
		clear(c.items)
	}
	c.mu.Unlock()
}

func (c *ttlLRUCache[V]) len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	n := len(c.items)
	c.mu.Unlock()
	return n
}

var heavyExtraKeys = []string{
	"actors",
	"directors",
	"directors_info",
	"writers",
	"cast",
	"recommendations",
	"episode_groups",
	"certification",
}

func pruneHeavyMediaExtra(extra map[string]any) {
	if len(extra) == 0 {
		return
	}
	for _, k := range heavyExtraKeys {
		delete(extra, k)
	}
}

func cloneExtraMap(src map[string]any) map[string]any {
	if src == nil {
		return nil
	}
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = cloneExtraValue(v)
	}
	return dst
}

func cloneExtraValue(v any) any {
	switch x := v.(type) {
	case []string:
		return append([]string(nil), x...)
	case []int:
		return append([]int(nil), x...)
	case map[int]string:
		m := make(map[int]string, len(x))
		for k, val := range x {
			m[k] = val
		}
		return m
	case []TMDBActor:
		return append([]TMDBActor(nil), x...)
	case []TMDBEpisodeGroup:
		return append([]TMDBEpisodeGroup(nil), x...)
	case []DiscoverItem:
		out := make([]DiscoverItem, len(x))
		for i, item := range x {
			out[i] = cloneDiscoverItem(item)
		}
		return out
	case []map[string]any:
		out := make([]map[string]any, len(x))
		for i, m := range x {
			out[i] = cloneExtraMap(m)
		}
		return out
	case map[string]any:
		return cloneExtraMap(x)
	default:
		return v
	}
}

func cloneDiscoverItem(d DiscoverItem) DiscoverItem {
	cp := d
	if d.AltTitles != nil {
		cp.AltTitles = append([]string(nil), d.AltTitles...)
	}
	if d.GenreIDs != nil {
		cp.GenreIDs = append([]int(nil), d.GenreIDs...)
	}
	if d.Genres != nil {
		cp.Genres = append([]string(nil), d.Genres...)
	}
	if d.Extra != nil {
		cp.Extra = cloneExtraMap(d.Extra)
	}
	return cp
}

func cloneMediaInfo(src domain.MediaInfo) domain.MediaInfo {
	cp := src
	if src.Season != nil {
		s := *src.Season
		cp.Season = &s
	}
	if src.Seasons != nil {
		seasons := make(map[int][]int, len(src.Seasons))
		for k, eps := range src.Seasons {
			seasons[k] = append([]int(nil), eps...)
		}
		cp.Seasons = seasons
	}
	if src.Genres != nil {
		cp.Genres = append([]string(nil), src.Genres...)
	}
	if src.GenreIDs != nil {
		cp.GenreIDs = append([]int(nil), src.GenreIDs...)
	}
	if src.OriginCountry != nil {
		cp.OriginCountry = append([]string(nil), src.OriginCountry...)
	}
	if src.Extra != nil {
		cp.Extra = cloneExtraMap(src.Extra)
	}
	return cp
}

func cloneMediaInfoPtr(src *domain.MediaInfo) *domain.MediaInfo {
	if src == nil {
		return nil
	}
	cp := cloneMediaInfo(*src)
	return &cp
}

func cloneEpisodeAirInfos(src []EpisodeAirInfo) []EpisodeAirInfo {
	if src == nil {
		return nil
	}
	return append([]EpisodeAirInfo(nil), src...)
}

func cloneSeasonAirCalendar(src *SeasonAirCalendar) *SeasonAirCalendar {
	if src == nil {
		return nil
	}
	cp := *src
	cp.Episodes = cloneEpisodeAirInfos(src.Episodes)
	return &cp
}

func cloneTMDBDetailResult(src *TMDBDetailResult) *TMDBDetailResult {
	if src == nil {
		return nil
	}
	cp := &TMDBDetailResult{
		Media:           cloneMediaInfo(src.Media),
		Directors:       append([]string(nil), src.Directors...),
		DirectorsInfo:   append([]TMDBActor(nil), src.DirectorsInfo...),
		Writers:         append([]string(nil), src.Writers...),
		Cast:            append([]string(nil), src.Cast...),
		Actors:          append([]TMDBActor(nil), src.Actors...),
		Certification:   src.Certification,
		Posters:         append([]TMDBImageAsset(nil), src.Posters...),
		Backdrops:       append([]TMDBImageAsset(nil), src.Backdrops...),
		EpisodeGroups:   append([]TMDBEpisodeGroup(nil), src.EpisodeGroups...),
		Calendar:        cloneEpisodeAirInfos(src.Calendar),
	}
	if src.Recommendations != nil {
		cp.Recommendations = make([]DiscoverItem, len(src.Recommendations))
		for i, rec := range src.Recommendations {
			cp.Recommendations[i] = cloneDiscoverItem(rec)
		}
	}
	if len(src.PartialErrors) > 0 {
		cp.PartialErrors = make(map[string]string, len(src.PartialErrors))
		for k, v := range src.PartialErrors {
			cp.PartialErrors[k] = v
		}
	}
	return cp
}

// cloneTMDBDetailResultLite 从完整详情结果零网络开销投影出轻量识别结果，剥离演员/推荐/图集等大对象。
func cloneTMDBDetailResultLite(src *TMDBDetailResult) *TMDBDetailResult {
	if src == nil {
		return nil
	}
	media := cloneMediaInfo(src.Media)
	pruneHeavyMediaExtra(media.Extra)
	cp := &TMDBDetailResult{
		Media:    media,
		Calendar: cloneEpisodeAirInfos(src.Calendar),
	}
	if len(src.PartialErrors) > 0 {
		cp.PartialErrors = make(map[string]string, len(src.PartialErrors))
		for k, v := range src.PartialErrors {
			cp.PartialErrors[k] = v
		}
	}
	return cp
}

func cloneScrapeResult(src *ScrapeResult) *ScrapeResult {
	if src == nil {
		return nil
	}
	cp := &ScrapeResult{
		Media:       cloneMediaInfoPtr(src.Media),
		Calendar:    cloneEpisodeAirInfos(src.Calendar),
		SourcesUsed: append([]string(nil), src.SourcesUsed...),
	}
	if src.Seasons != nil {
		cp.Seasons = make([]SeasonAirCalendar, len(src.Seasons))
		for i, sc := range src.Seasons {
			scCopy := sc
			scCopy.Episodes = cloneEpisodeAirInfos(sc.Episodes)
			cp.Seasons[i] = scCopy
		}
	}
	if len(src.Errors) > 0 {
		cp.Errors = make(map[string]string, len(src.Errors))
		for k, v := range src.Errors {
			cp.Errors[k] = v
		}
	}
	return cp
}

func isTransientMetadataErrMsg(msg string) bool {
	low := strings.ToLower(strings.TrimSpace(msg))
	if low == "" {
		return false
	}
	// 明确 HTTP 404 视为非瞬时资源不存在，允许进入负缓存（仅对资源详情查找生效）
	if strings.Contains(low, "http 404") {
		return false
	}
	return true
}
