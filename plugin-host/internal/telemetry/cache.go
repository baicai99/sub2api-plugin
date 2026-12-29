package telemetry

import (
	"sync"
	"time"
)

type ttlItem[T any] struct {
	val       T
	expiresAt time.Time
	seq       uint64
}

// TTLCache is a bounded in-memory TTL cache safe for concurrent use.
type TTLCache[T any] struct {
	maxEntries int
	nowFunc    func() time.Time
	// beforeEvictLock is an optional test hook invoked after RUnlock and before Lock on expiry.
	beforeEvictLock func()

	mu      sync.RWMutex
	gen     uint64
	nextSeq uint64
	items   map[string]ttlItem[T]
}

// NewTTLCache creates a bounded TTL cache.
func NewTTLCache[T any](maxEntries int) *TTLCache[T] {
	if maxEntries <= 0 {
		maxEntries = 512
	}
	return &TTLCache[T]{
		maxEntries: maxEntries,
		nowFunc:    time.Now,
		items:      make(map[string]ttlItem[T]),
	}
}

func (c *TTLCache[T]) now() time.Time {
	if c.nowFunc != nil {
		return c.nowFunc()
	}
	return time.Now()
}

// Get retrieves a non-expired cached value.
func (c *TTLCache[T]) Get(key string) (T, bool) {
	now := c.now()
	c.mu.RLock()
	item, ok := c.items[key]
	c.mu.RUnlock()
	if !ok {
		var zero T
		return zero, false
	}
	if now.After(item.expiresAt) {
		if c.beforeEvictLock != nil {
			c.beforeEvictLock()
		}
		c.mu.Lock()
		if cur, exists := c.items[key]; exists {
			if !c.now().After(cur.expiresAt) {
				c.mu.Unlock()
				return cur.val, true
			}
			delete(c.items, key)
		}
		c.mu.Unlock()
		var zero T
		return zero, false
	}
	return item.val, true
}

// Gen returns the current cache invalidation generation counter.
func (c *TTLCache[T]) Gen() uint64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.gen
}

// Set stores a value with the specified TTL.
func (c *TTLCache[T]) Set(key string, val T, ttl time.Duration) {
	if ttl <= 0 {
		return
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.setLocked(key, val, ttl, now)
}

// SetIfGen stores a value with the specified TTL ONLY if the cache generation still equals
// expectedGen while holding c.mu.Lock(), eliminating check-then-set TOCTOU against Clear().
func (c *TTLCache[T]) SetIfGen(key string, val T, ttl time.Duration, expectedGen uint64) bool {
	if ttl <= 0 {
		return false
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gen != expectedGen {
		return false
	}
	c.setLocked(key, val, ttl, now)
	return true
}

func (c *TTLCache[T]) setLocked(key string, val T, ttl time.Duration, now time.Time) {
	if _, exists := c.items[key]; !exists && len(c.items) >= c.maxEntries {
		// Pass 1: evict all expired entries first.
		for k, it := range c.items {
			if now.After(it.expiresAt) {
				delete(c.items, k)
			}
		}
		// Pass 2: if still at capacity, evict only 1 entry with earliest expiresAt (tie-break lowest seq).
		if len(c.items) >= c.maxEntries {
			var (
				victimKey string
				victim    ttlItem[T]
				hasVictim bool
			)
			for k, it := range c.items {
				if !hasVictim ||
					it.expiresAt.Before(victim.expiresAt) ||
					(it.expiresAt.Equal(victim.expiresAt) && it.seq < victim.seq) {
					victimKey = k
					victim = it
					hasVictim = true
				}
			}
			if hasVictim {
				delete(c.items, victimKey)
			}
		}
	}
	c.nextSeq++
	c.items[key] = ttlItem[T]{
		val:       val,
		expiresAt: now.Add(ttl),
		seq:       c.nextSeq,
	}
}

// Clear removes all cached entries and atomically advances the generation counter under lock.
func (c *TTLCache[T]) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen++
	clear(c.items)
}
