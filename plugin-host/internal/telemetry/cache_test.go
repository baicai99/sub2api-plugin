package telemetry

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

func TestTTLCache_BoundedEvictionRetention(t *testing.T) {
	var mu sync.Mutex
	curTime := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return curTime
	}
	advance := func(d time.Duration) {
		mu.Lock()
		curTime = curTime.Add(d)
		mu.Unlock()
	}

	const capacity = 100
	c := NewTTLCache[int](capacity)
	c.nowFunc = getNow

	// 1. Fill cache to full capacity with 100 hot keys (same TTL; seq 1..100).
	for i := 0; i < capacity; i++ {
		c.Set(fmt.Sprintf("hot-%03d", i), i, 60*time.Second)
	}

	// 2. Updating an existing key at full capacity must NOT evict any key.
	c.Set("hot-050", 5000, 60*time.Second)
	c.mu.RLock()
	sizeAfterUpdate := len(c.items)
	c.mu.RUnlock()
	if sizeAfterUpdate != capacity {
		t.Fatalf("updating existing key at capacity changed len to %d, want %d", sizeAfterUpdate, capacity)
	}
	if v, ok := c.Get("hot-000"); !ok || v != 0 {
		t.Fatalf("updating existing key evicted hot-000: (%d, %v)", v, ok)
	}

	// 3. Insert 5 new keys beyond capacity -> only 5 earliest-expiring/lowest-seq entries evicted,
	// retaining 95/100 (95% > 90%) of hot keys (no full clear avalanche).
	for i := 0; i < 5; i++ {
		c.Set(fmt.Sprintf("overflow-%d", i), 1000+i, 60*time.Second)
	}
	retained := 0
	for i := 0; i < capacity; i++ {
		if _, ok := c.Get(fmt.Sprintf("hot-%03d", i)); ok {
			retained++
		}
	}
	retentionPct := float64(retained) * 100.0 / float64(capacity)
	if retentionPct <= 90.0 {
		t.Fatalf("expected >90%% hot-key retention on overflow, got %d/%d (%.1f%%)", retained, capacity, retentionPct)
	}
	if retained != 95 {
		t.Fatalf("expected exact 95/100 hot keys retained after 5 overflow inserts, got %d", retained)
	}
	// Deterministic FIFO tie-break: hot-000..hot-004 (lowest seq) evicted, hot-005..hot-099 retained.
	for i := 0; i < 5; i++ {
		if _, ok := c.Get(fmt.Sprintf("hot-%03d", i)); ok {
			t.Fatalf("expected earliest seq key hot-%03d to be evicted", i)
		}
	}
	for i := 5; i < capacity; i++ {
		if _, ok := c.Get(fmt.Sprintf("hot-%03d", i)); !ok {
			t.Fatalf("expected hot-%03d to remain cached", i)
		}
	}

	// 4. Pass 1 evicts expired entries before evicting any live entry.
	c2 := NewTTLCache[string](3)
	c2.nowFunc = getNow
	c2.Set("short", "s", 5*time.Second)
	c2.Set("mid", "m", 20*time.Second)
	c2.Set("long", "l", 60*time.Second)

	advance(10 * time.Second) // "short" is now expired, "mid" and "long" are live
	c2.Set("new-1", "n1", 30*time.Second)
	if _, ok := c2.Get("mid"); !ok {
		t.Fatal("Pass 1 should have evicted expired 'short' instead of live 'mid'")
	}
	if _, ok := c2.Get("long"); !ok {
		t.Fatal("Pass 1 should have preserved live 'long'")
	}

	// 5. Pass 2 evicts the entry with earliest expiresAt (not merely insertion order).
	// Cache now holds: "mid" (expires +10s), "long" (expires +50s), "new-1" (expires +30s).
	c2.Set("new-2", "n2", 40*time.Second)
	if _, ok := c2.Get("mid"); ok {
		t.Fatal("Pass 2 should have evicted earliest-expiring 'mid'")
	}
	if _, ok := c2.Get("long"); !ok {
		t.Fatal("Pass 2 should have preserved 'long'")
	}
	if _, ok := c2.Get("new-1"); !ok {
		t.Fatal("Pass 2 should have preserved 'new-1'")
	}
	if _, ok := c2.Get("new-2"); !ok {
		t.Fatal("newly inserted 'new-2' must be present")
	}

	// 6. Concurrent stress test under -race keeps map bounded <= maxEntries.
	c3 := NewTTLCache[int](32)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				k := fmt.Sprintf("g%d-k%d", id, i%40)
				c3.Set(k, i, time.Duration(10+i%50)*time.Millisecond)
				_, _ = c3.Get(k)
			}
		}(g)
	}
	wg.Wait()
	c3.mu.RLock()
	finalLen := len(c3.items)
	c3.mu.RUnlock()
	if finalLen > 32 {
		t.Fatalf("cache exceeded maxEntries=32 under concurrent load: len=%d", finalLen)
	}
}
