package cache_test

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/4Nest/moviepilot-neo-go/internal/cache"
)

func TestShardedLRU(t *testing.T) {
	c := cache.NewShardedLRU(64, 4)

	c.Set("k1", "v1", 0)
	if v, ok := c.Get("k1"); !ok || v != "v1" {
		t.Fatalf("期望命中 k1=v1，实际 v=%v ok=%v", v, ok)
	}

	c.Set("exp", "soon", 20*time.Millisecond)
	time.Sleep(35 * time.Millisecond)
	if _, ok := c.Get("exp"); ok {
		t.Fatalf("过期键不应命中")
	}

	c.Set("strm:a", 1, 0)
	c.Set("strm:b", 2, 0)
	c.Set("other:c", 3, 0)
	if n := c.DeleteByPrefix("strm:"); n != 2 {
		t.Fatalf("前缀删除数量错误: got=%d", n)
	}
	if _, ok := c.Get("other:c"); !ok {
		t.Fatalf("不匹配前缀的键不应被误删")
	}

	// 并发读写与淘汰压测（配合 -race 检测数据竞争）
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				key := fmt.Sprintf("g%d:k%d", id, i)
				c.Set(key, i, time.Minute)
				c.Get(key)
			}
		}(g)
	}
	wg.Wait()

	st := c.Stats()
	if st.Size > st.Capacity || st.Evictions == 0 {
		t.Fatalf("LRU 淘汰异常: %+v", st)
	}
}
