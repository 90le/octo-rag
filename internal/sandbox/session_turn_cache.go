package sandbox

import (
	"context"
	"sync"
)

type turnSandboxCacheKey struct{}

type turnHandleKey struct {
	manager *SessionBoundManager
	session SessionSandboxKey
}

// turnSandboxCache holds resolved live handles for one non-IM Web agent turn so
// concurrent writes, reads, and shell commands reuse the same container handle
// without contending on the per-session Redis lifecycle lock or running repeated
// DB + Docker Inspect round trips.
//
// IM turns never consult or populate this cache; they always execute through
// resolveInspectedIMScope and TurnBarrier.
type turnSandboxCache struct {
	mu      sync.RWMutex
	handles map[turnHandleKey]RemoteSandboxHandle
}

func withTurnSandboxCache(ctx context.Context) context.Context {
	if existing, ok := ctx.Value(turnSandboxCacheKey{}).(*turnSandboxCache); ok && existing != nil {
		return ctx
	}
	return context.WithValue(ctx, turnSandboxCacheKey{}, &turnSandboxCache{
		handles: make(map[turnHandleKey]RemoteSandboxHandle),
	})
}

func turnSandboxCacheFromContext(ctx context.Context) *turnSandboxCache {
	if ctx == nil {
		return nil
	}
	cache, _ := ctx.Value(turnSandboxCacheKey{}).(*turnSandboxCache)
	return cache
}

func (c *turnSandboxCache) get(m *SessionBoundManager, key SessionSandboxKey) RemoteSandboxHandle {
	if c == nil {
		return nil
	}
	c.mu.RLock()
	h := c.handles[turnHandleKey{manager: m, session: key}]
	c.mu.RUnlock()
	return h
}

func (c *turnSandboxCache) set(m *SessionBoundManager, key SessionSandboxKey, h RemoteSandboxHandle) {
	if c == nil || h == nil {
		return
	}
	c.mu.Lock()
	c.handles[turnHandleKey{manager: m, session: key}] = h
	c.mu.Unlock()
}

func (c *turnSandboxCache) delete(m *SessionBoundManager, key SessionSandboxKey) {
	if c == nil {
		return
	}
	c.mu.Lock()
	delete(c.handles, turnHandleKey{manager: m, session: key})
	c.mu.Unlock()
}
