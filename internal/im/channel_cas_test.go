package im

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestNonOctoChannelUpdateCAS(t *testing.T) {
	db := newLifecycleTestDB(t)
	svc := newLifecycleTestService(db, nil, "instance-cas")
	t.Cleanup(svc.Stop)
	channel := createLifecycleChannel(t, db, "cas-channel", "agent-1")
	initial, err := svc.GetChannelByIDAndTenant(channel.ID, channel.TenantID)
	require.NoError(t, err)
	stale, err := svc.GetChannelByIDAndTenant(channel.ID, channel.TenantID)
	require.NoError(t, err)
	revision := initial.UpdatedAt.UTC().Format(time.RFC3339Nano)

	initial.Name = "first writer"
	require.NoError(t, svc.UpdateChannelIfUnchanged(initial, revision))
	require.Equal(t, 0, initial.UpdatedAt.Nanosecond()%1000, "revision uses database microsecond precision")
	require.True(t, initial.UpdatedAt.After(stale.UpdatedAt))
	newRevision := initial.UpdatedAt.UTC().Format(time.RFC3339Nano)
	require.NotEqual(t, revision, newRevision)

	stale.Name = "stale writer"
	require.ErrorIs(t, svc.UpdateChannelIfUnchanged(stale, revision), ErrChannelConflict)
	stored, err := svc.GetChannelByIDAndTenant(channel.ID, channel.TenantID)
	require.NoError(t, err)
	require.Equal(t, "first writer", stored.Name, "a stale write must not overwrite the committed value")

	// Metadata-only writes use the same guard.
	stale.Name = "stale metadata"
	require.ErrorIs(t, svc.UpdateChannelMetadataIfUnchanged(stale, false, revision), ErrChannelConflict)
	stored, err = svc.GetChannelByIDAndTenant(channel.ID, channel.TenantID)
	require.NoError(t, err)
	require.Equal(t, "first writer", stored.Name)
	require.NoError(t, svc.UpdateChannelMetadataIfUnchanged(stale, false, newRevision))
	stored, err = svc.GetChannelByIDAndTenant(channel.ID, channel.TenantID)
	require.NoError(t, err)
	require.Equal(t, "stale metadata", stored.Name)
	require.Equal(t, 0, stored.UpdatedAt.Nanosecond()%1000)

	require.ErrorIs(t, svc.UpdateChannelIfUnchanged(stale, "not-a-revision"), ErrChannelConflict)
}

func TestNonOctoChannelConcurrentSameRevisionOnlyOneWins(t *testing.T) {
	db := newLifecycleTestDB(t)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	// Serialize SQLite connections so both goroutines still share one logical
	// table while the second transaction deterministically reads the first
	// commit instead of returning SQLITE_BUSY.
	sqlDB.SetMaxOpenConns(1)
	svc := newLifecycleTestService(db, nil, "instance-cas-concurrent")
	t.Cleanup(svc.Stop)
	channel := createLifecycleChannel(t, db, "cas-race", "agent-1")
	first, err := svc.GetChannelByIDAndTenant(channel.ID, channel.TenantID)
	require.NoError(t, err)
	second, err := svc.GetChannelByIDAndTenant(channel.ID, channel.TenantID)
	require.NoError(t, err)
	revision := first.UpdatedAt.UTC().Format(time.RFC3339Nano)
	first.Name, second.Name = "first", "second"

	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, candidate := range []*IMChannel{first, second} {
		wg.Add(1)
		go func(channel *IMChannel) {
			defer wg.Done()
			<-start
			results <- svc.UpdateChannelIfUnchanged(channel, revision)
		}(candidate)
	}
	close(start)
	wg.Wait()
	close(results)
	var succeeded, conflicted int
	for err := range results {
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, ErrChannelConflict):
			conflicted++
		default:
			t.Fatalf("unexpected concurrent update error: %v", err)
		}
	}
	require.Equal(t, 1, succeeded)
	require.Equal(t, 1, conflicted)
	stored, err := svc.GetChannelByIDAndTenant(channel.ID, channel.TenantID)
	require.NoError(t, err)
	require.Contains(t, []string{"first", "second"}, stored.Name)
}
