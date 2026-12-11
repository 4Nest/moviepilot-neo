// Package cache 提供线程安全的分片 LRU 内存缓存（支持 TTL 与前缀批量失效），
// 属于 L1 基础设施层，仅依赖标准库与 L0。
package cache

import (
	"container/list"
	"hash/fnv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Store 定义统一缓存契约（便于后续平滑接入 Redis 等可选后端）。
type Store interface {
	Get(key string) (any, bool)
	Set(key string, val any, ttl time.Duration)
	Delete(key string)
	DeleteByPrefix(prefix string) int
	Clear()
	Stats() Stats
}

// Stats 汇总缓存命中与容量统计。
type Stats struct {
	Hits      int64 `json:"hits"`
	Misses    int64 `json:"misses"`
	Evictions int64 `json:"evictions"`
	Size      int   `json:"size"`
	Capacity  int   `json:"capacity"`
}

type cacheEntry struct {
	key       string
	value     any
	expiresAt time.Time // 零值表示永不过期
}

type shard struct {
	mu       sync.Mutex
	capacity int
	ll       *list.List
	items    map[string]*list.Element
}

func newShard(capacity int) *shard {
	if capacity < 1 {
		capacity = 1
	}
	return &shard{
		capacity: capacity,
		ll:       list.New(),
		items:    make(map[string]*list.Element, capacity),
	}
}

// ShardedLRU 实现高并发分片 LRU 内存缓存。
type ShardedLRU struct {
	shards    []*shard
	shardMask uint32
	capacity  int

	hits      atomic.Int64
	misses    atomic.Int64
	evictions atomic.Int64
}

// NewShardedLRU 创建分片数为 shardCount（自动圆整为 2 的幂）的 LRU 缓存。
func NewShardedLRU(totalCapacity int, shardCount int) *ShardedLRU {
	if totalCapacity < 16 {
		totalCapacity = 256
	}
	if shardCount < 1 {
		shardCount = 16
	}
	// 圆整到 2 的幂以使用位掩码取模
	n := 1
	for n < shardCount {
		n <<= 1
	}
	if n > totalCapacity {
		n = 1
		for (n << 1) <= totalCapacity {
			n <<= 1
		}
	}
	perShard := (totalCapacity + n - 1) / n
	shards := make([]*shard, n)
	for i := 0; i < n; i++ {
		shards[i] = newShard(perShard)
	}
	return &ShardedLRU{
		shards:    shards,
		shardMask: uint32(n - 1),
		capacity:  perShard * n,
	}
}

func (c *ShardedLRU) shardFor(key string) *shard {
	h := fnv.New32a()
	_, _ = h.Write([]byte(key))
	return c.shards[h.Sum32()&c.shardMask]
}

// Get 读取未过期的缓存值，命中时刷新 LRU 位置。
func (c *ShardedLRU) Get(key string) (any, bool) {
	s := c.shardFor(key)
	s.mu.Lock()
	defer s.mu.Unlock()

	elem, ok := s.items[key]
	if !ok {
		c.misses.Add(1)
		return nil, false
	}
	entry := elem.Value.(*cacheEntry)
	if !entry.expiresAt.IsZero() && time.Now().After(entry.expiresAt) {
		s.ll.Remove(elem)
		delete(s.items, key)
		c.misses.Add(1)
		return nil, false
	}
	s.ll.MoveToFront(elem)
	c.hits.Add(1)
	return entry.value, true
}

// Set 写入缓存项；ttl <= 0 表示永不过期。
func (c *ShardedLRU) Set(key string, val any, ttl time.Duration) {
	s := c.shardFor(key)
	var exp time.Time
	if ttl > 0 {
		exp = time.Now().Add(ttl)
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if elem, ok := s.items[key]; ok {
		entry := elem.Value.(*cacheEntry)
		entry.value = val
		entry.expiresAt = exp
		s.ll.MoveToFront(elem)
		return
	}

	if s.ll.Len() >= s.capacity {
		oldest := s.ll.Back()
		if oldest != nil {
			oldEntry := oldest.Value.(*cacheEntry)
			s.ll.Remove(oldest)
			delete(s.items, oldEntry.key)
			c.evictions.Add(1)
		}
	}
	elem := s.ll.PushFront(&cacheEntry{
		key:       key,
		value:     val,
		expiresAt: exp,
	})
	s.items[key] = elem
}

// Delete 删除指定键。
func (c *ShardedLRU) Delete(key string) {
	s := c.shardFor(key)
	s.mu.Lock()
	defer s.mu.Unlock()

	if elem, ok := s.items[key]; ok {
		s.ll.Remove(elem)
		delete(s.items, key)
	}
}

// DeleteByPrefix 删除所有以 prefix 开头的缓存键，返回清除条数。
func (c *ShardedLRU) DeleteByPrefix(prefix string) int {
	removed := 0
	for _, s := range c.shards {
		s.mu.Lock()
		for k, elem := range s.items {
			if strings.HasPrefix(k, prefix) {
				s.ll.Remove(elem)
				delete(s.items, k)
				removed++
			}
		}
		s.mu.Unlock()
	}
	return removed
}

// Clear 清空全部分片缓存。
func (c *ShardedLRU) Clear() {
	for _, s := range c.shards {
		s.mu.Lock()
		s.ll.Init()
		clear(s.items)
		s.mu.Unlock()
	}
}

// Stats 返回缓存当前统计信息。
func (c *ShardedLRU) Stats() Stats {
	totalSize := 0
	for _, s := range c.shards {
		s.mu.Lock()
		totalSize += len(s.items)
		s.mu.Unlock()
	}
	return Stats{
		Hits:      c.hits.Load(),
		Misses:    c.misses.Load(),
		Evictions: c.evictions.Load(),
		Size:      totalSize,
		Capacity:  c.capacity,
	}
}
