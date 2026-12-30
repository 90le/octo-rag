package sandbox

import (
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/background"
	"github.com/Tencent/WeKnora/internal/background/backgroundtest"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

func TestRedisActivityRegistryContract(t *testing.T) {
	backgroundtest.RunActivityRegistryContract(t,
		func(t *testing.T) (interfaces.ActivityRegistry, backgroundtest.Advance) {
			store, _, mini := newRedisBindingTestStore(t)
			now := time.Date(2026, 10, 14, 10, 0, 0, 0, time.UTC)
			mini.SetTime(now)
			advance := func(d time.Duration) {
				now = now.Add(d)
				mini.SetTime(now)
				mini.FastForward(d) // also expires key TTLs
			}
			return NewRedisActivityRegistry(store), advance
		})
}

func TestRedisActivityRegistryUsesBindingHashTag(t *testing.T) {
	store, _, _ := newRedisBindingTestStore(t)
	key := SessionSandboxKey{TenantID: 7, SessionID: "s1"}
	require.Equal(t, "weknora:sandbox:session:{test:7:s1}:activity", store.activityKey(key))
	require.Equal(t, "weknora:sandbox:session:{test:7:s1}:turn", store.turnKey(key))
}

func TestRedisActivityRegistryRejectsInvalidSession(t *testing.T) {
	store, _, _ := newRedisBindingTestStore(t)
	r := NewRedisActivityRegistry(store)
	err := r.Add(t.Context(), interfaces.SessionRef{}, interfaces.BackgroundActivity{ID: "x"}, time.Minute, 0)
	require.Error(t, err)
}

func TestRedisActivityBlocksRewindOnlyInItsOwnSession(t *testing.T) {
	store, _, _ := newRedisBindingTestStore(t)
	r := NewRedisActivityRegistry(store)
	ctx := t.Context()
	a := interfaces.SessionRef{TenantID: 7, SessionID: "a"}
	b := interfaces.SessionRef{TenantID: 7, SessionID: "b"}
	item := interfaces.BackgroundActivity{ID: "job", Kind: "shell", StartedAt: time.Now()}
	require.NoError(t, r.Add(ctx, a, item, time.Minute, 0))
	_, err := store.TryLockRewind(ctx, SessionSandboxKey{TenantID: 7, SessionID: "a"})
	require.ErrorIs(t, err, ErrSessionWorkActive)
	unlock, err := store.TryLockRewind(ctx, SessionSandboxKey{TenantID: 7, SessionID: "b"})
	require.NoError(t, err)
	defer unlock()
	require.ErrorIs(t, r.Add(ctx, b, item, time.Minute, 0), ErrSessionRewindLocked)
	require.NoError(t, r.Remove(ctx, a, item.ID))
	release, err := store.TryLockRewind(ctx, SessionSandboxKey{TenantID: 7, SessionID: "a"})
	require.NoError(t, err)
	release()
}

func TestActivityRegistryRefreshTitle(t *testing.T) {
	store, _, _ := newRedisBindingTestStore(t)
	for name, registry := range map[string]interfaces.ActivityRegistry{"memory": background.NewMemoryActivityRegistry(nil), "redis": NewRedisActivityRegistry(store)} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			ref := interfaces.SessionRef{TenantID: 7, SessionID: "s1"}
			item := interfaces.BackgroundActivity{ID: "pty", Kind: interfaces.ActivityKindSandboxTerminal, StartedAt: time.Unix(100, 0), Title: "base:"}
			require.NoError(t, registry.Add(ctx, ref, item, time.Minute, 1))
			for _, title := range []string{"base:next", ""} {
				item.Title = title
				require.NoError(t, registry.Add(ctx, ref, item, time.Minute, 1))
				live, err := registry.List(ctx, ref)
				require.NoError(t, err)
				require.Len(t, live, 1)
				require.Equal(t, "base:next", live[0].Title)
			}
		})
	}
}
