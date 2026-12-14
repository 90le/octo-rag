package service

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type stubArtifactPurger struct {
	calls  atomic.Int64
	purged int
	err    error
}

func (s *stubArtifactPurger) PurgeExpiredArtifacts(
	_ context.Context, _ time.Time, _ int, _ int,
) (int, error) {
	s.calls.Add(1)
	if s.err != nil {
		return 0, s.err
	}
	return s.purged, nil
}

func TestArtifactRetentionRunnerLifecycleAndCadence(t *testing.T) {
	t.Run("disabled when retentionDays <= 0", func(t *testing.T) {
		p := &stubArtifactPurger{}
		r := &ArtifactRetentionRunner{
			purger: p, retentionDays: 0, interval: time.Hour,
			stopCh: make(chan struct{}), doneCh: make(chan struct{}),
		}
		r.Start(context.Background())
		r.Stop()
		require.Zero(t, p.calls.Load())
	})

	t.Run("stop before start and idempotent stop", func(_ *testing.T) {
		r := &ArtifactRetentionRunner{
			purger: &stubArtifactPurger{}, retentionDays: 30, interval: time.Hour,
			stopCh: make(chan struct{}), doneCh: make(chan struct{}),
		}
		r.Stop()
		r.Start(context.Background())
		r.Start(context.Background())
		r.Stop()
		r.Stop()
	})

	t.Run("purges on ticker cadence without panic on errors", func(t *testing.T) {
		p := &stubArtifactPurger{purged: 3}
		r := &ArtifactRetentionRunner{
			purger: p, retentionDays: 30, interval: 25 * time.Millisecond, startupDelay: 0,
			stopCh: make(chan struct{}), doneCh: make(chan struct{}),
		}
		r.Start(context.Background())
		time.Sleep(90 * time.Millisecond)
		r.Stop()
		require.GreaterOrEqual(t, p.calls.Load(), int64(2))

		errPurger := &stubArtifactPurger{err: errors.New("simulated db failure")}
		r2 := &ArtifactRetentionRunner{purger: errPurger, retentionDays: 30}
		r2.runOnce()
		require.Equal(t, int64(1), errPurger.calls.Load())
	})
}
