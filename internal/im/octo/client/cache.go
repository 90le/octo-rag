package client

import (
	"container/list"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

type ttlEntry[K comparable, V any] struct {
	key       K
	value     V
	fetchedAt time.Time
}

// TTLCache is a concurrency-safe, bounded LRU cache with per-entry TTL
// expiration and an injectable clock for deterministic tests.
type TTLCache[K comparable, V any] struct {
	mu         sync.Mutex
	ttl        time.Duration
	maxEntries int
	now        func() time.Time
	items      map[K]*list.Element
	order      *list.List // front = most recently used, back = least recently used
}

// NewTTLCache creates a bounded LRU TTLCache. Non-positive maxEntries disables
// size-based eviction; non-positive ttl expires entries immediately.
func NewTTLCache[K comparable, V any](ttl time.Duration, maxEntries int) *TTLCache[K, V] {
	return &TTLCache[K, V]{
		ttl:        ttl,
		maxEntries: maxEntries,
		now:        time.Now,
		items:      make(map[K]*list.Element),
		order:      list.New(),
	}
}

func (c *TTLCache[K, V]) clockLocked() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// SetClock overrides the time source used for TTL evaluation. Passing nil
// restores time.Now.
func (c *TTLCache[K, V]) SetClock(now func() time.Time) {
	c.mu.Lock()
	c.now = now
	c.mu.Unlock()
}

// Get retrieves key if present and unexpired, promoting it to MRU position.
func (c *TTLCache[K, V]) Get(key K) (V, bool) {
	var zero V
	if c == nil {
		return zero, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		return zero, false
	}
	elem, ok := c.items[key]
	if !ok {
		return zero, false
	}
	entry := elem.Value.(*ttlEntry[K, V])
	if c.ttl <= 0 || c.clockLocked().Sub(entry.fetchedAt) >= c.ttl {
		c.removeElementLocked(elem)
		return zero, false
	}
	c.order.MoveToFront(elem)
	return entry.value, true
}

// Set stores key -> val with the current timestamp, pruning expired entries and
// evicting the least-recently-used item when at capacity.
func (c *TTLCache[K, V]) Set(key K, val V) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		c.items = make(map[K]*list.Element)
		c.order = list.New()
	}
	now := c.clockLocked()
	if elem, ok := c.items[key]; ok {
		entry := elem.Value.(*ttlEntry[K, V])
		entry.value = val
		entry.fetchedAt = now
		c.order.MoveToFront(elem)
		return
	}
	if c.maxEntries > 0 && len(c.items) >= c.maxEntries {
		// First sweep expired entries before evicting live LRU items.
		for elem := c.order.Back(); elem != nil; {
			prev := elem.Prev()
			entry := elem.Value.(*ttlEntry[K, V])
			if c.ttl <= 0 || now.Sub(entry.fetchedAt) >= c.ttl {
				c.removeElementLocked(elem)
			}
			elem = prev
		}
		for len(c.items) >= c.maxEntries {
			oldest := c.order.Back()
			if oldest == nil {
				break
			}
			c.removeElementLocked(oldest)
		}
	}
	elem := c.order.PushFront(&ttlEntry[K, V]{
		key:       key,
		value:     val,
		fetchedAt: now,
	})
	c.items[key] = elem
}

// Delete removes key from the cache if present.
func (c *TTLCache[K, V]) Delete(key K) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.items[key]; ok {
		c.removeElementLocked(elem)
	}
}

// Clear removes all entries from the cache.
func (c *TTLCache[K, V]) Clear() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	clear(c.items)
	if c.order != nil {
		c.order.Init()
	}
}

// Len returns the number of entries currently stored (including not-yet-swept
// expired items).
func (c *TTLCache[K, V]) Len() int {
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.items)
}

func (c *TTLCache[K, V]) removeElementLocked(elem *list.Element) {
	entry := elem.Value.(*ttlEntry[K, V])
	delete(c.items, entry.key)
	c.order.Remove(elem)
}

// Singleflight deduplicates concurrent identical function calls by key and
// returns a typed result without interface casting at call sites.
type Singleflight[V any] struct {
	group singleflight.Group
}

// Do executes fn once per concurrent key, sharing the result across callers.
func (s *Singleflight[V]) Do(key string, fn func() (V, error)) (val V, err error, shared bool) {
	res, err, shared := s.group.Do(key, func() (any, error) {
		return fn()
	})
	if err != nil {
		var zero V
		return zero, err, shared
	}
	return res.(V), nil, shared
}

// Forget removes key from the in-flight map so subsequent callers invoke fn again.
func (s *Singleflight[V]) Forget(key string) {
	s.group.Forget(key)
}
