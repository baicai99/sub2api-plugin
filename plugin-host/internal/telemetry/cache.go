package telemetry

import (
	"sync"
	"time"
)

type ttlItem[T any] struct {
	val       T
	expiresAt time.Time
}

// TTLCache is a bounded in-memory TTL cache safe for concurrent use.
type TTLCache[T any] struct {
	maxEntries int
	nowFunc    func() time.Time
	// beforeEvictLock is an optional test hook invoked after RUnlock and before Lock on expiry.
	beforeEvictLock func()

	mu    sync.RWMutex
	items map[string]ttlItem[T]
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

// Set stores a value with the specified TTL.
func (c *TTLCache[T]) Set(key string, val T, ttl time.Duration) {
	if ttl <= 0 {
		return
	}
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.items) >= c.maxEntries {
		for k, it := range c.items {
			if now.After(it.expiresAt) {
				delete(c.items, k)
			}
		}
		if len(c.items) >= c.maxEntries {
			clear(c.items)
		}
	}
	c.items[key] = ttlItem[T]{
		val:       val,
		expiresAt: now.Add(ttl),
	}
}

// Clear removes all cached entries (used when plugin config changes).
func (c *TTLCache[T]) Clear() {
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.items)
}
