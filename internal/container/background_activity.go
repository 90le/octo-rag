// Package container - background-work wiring.
package container

import (
	"github.com/Tencent/WeKnora/internal/background"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// newBackgroundActivityRegistry returns the registry of live background work.
// With Redis it lives on the binding store, so turn leases, the rebuild check
// and the rewind lock read it in the same Lua call. The memory store uses
// the same lock for activity registration and lifecycle checks.
func newBackgroundActivityRegistry(
	store sandbox.SessionSandboxBindingStore,
) interfaces.ActivityRegistry {
	switch store := store.(type) {
	case *sandbox.RedisSessionSandboxBindingStore:
		return sandbox.NewRedisActivityRegistry(store)
	case *sandbox.MemorySessionSandboxBindingStore:
		return sandbox.NewMemoryActivityRegistry(store)
	}
	return background.NewMemoryActivityRegistry(nil)
}
