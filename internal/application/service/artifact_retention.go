package service

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/runtime"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

const (
	artifactRetentionSweepInterval = 24 * time.Hour
	artifactRetentionStartupDelay  = 10 * time.Minute
	artifactRetentionBatchSize     = 200
	artifactRetentionMaxBatches    = 50
)

// ArtifactRetentionPurger deletes expired, un-favorited, un-staged message
// artifacts created after the retention rollout timestamp.
type ArtifactRetentionPurger interface {
	PurgeExpiredArtifacts(ctx context.Context, now time.Time, retentionDays, batchSize int) (int, error)
}

// ArtifactRetentionRunner periodically reclaims expired message artifacts on a
// background ticker, leaving pre-migration history, favorites, and in-flight
// channel deliveries intact.
type ArtifactRetentionRunner struct {
	purger        ArtifactRetentionPurger
	retentionDays int
	interval      time.Duration
	startupDelay  time.Duration
	now           func() time.Time

	startOnce sync.Once
	stopOnce  sync.Once
	stopCh    chan struct{}
	doneCh    chan struct{}
	started   atomic.Bool
}

// NewArtifactRetentionRunner constructs the background artifact retention
// sweeper from the message repository and OCTO_RAG_ARTIFACT_RETENTION_DAYS.
func NewArtifactRetentionRunner(repo interfaces.MessageRepository) *ArtifactRetentionRunner {
	purger, _ := repo.(ArtifactRetentionPurger)
	return &ArtifactRetentionRunner{
		purger:        purger,
		retentionDays: types.ArtifactRetentionDays(),
		interval:      artifactRetentionSweepInterval,
		startupDelay:  artifactRetentionStartupDelay,
		now:           func() time.Time { return time.Now().UTC() },
		stopCh:        make(chan struct{}),
		doneCh:        make(chan struct{}),
	}
}

// Start launches the background sweep goroutine once. Non-positive
// retentionDays or a nil purger turns Start into a clean no-op.
func (r *ArtifactRetentionRunner) Start(ctx context.Context) {
	if r == nil || r.purger == nil {
		return
	}
	r.startOnce.Do(func() {
		r.started.Store(true)
		if r.retentionDays <= 0 {
			logger.Infof(ctx, "[artifact-retention] disabled (retention_days=%d)", r.retentionDays)
			close(r.doneCh)
			return
		}
		logger.Infof(ctx, "[artifact-retention] starting daily sweep: retention_days=%d interval=%s",
			r.retentionDays, r.interval)
		go r.loop()
	})
}

// Stop signals the sweeper to stop and waits until it exits.
func (r *ArtifactRetentionRunner) Stop() {
	r.StopWithin(0)
}

// StopWithin signals the sweeper to stop and waits up to timeout for exit.
func (r *ArtifactRetentionRunner) StopWithin(timeout time.Duration) {
	if r == nil || !r.started.Load() {
		return
	}
	r.stopOnce.Do(func() {
		close(r.stopCh)
	})
	if runtime.WaitFor(r.doneCh, timeout) {
		return
	}
	logger.Warnf(context.Background(), "[artifact-retention] sweep still running after %s; continuing shutdown", timeout)
}

func (r *ArtifactRetentionRunner) loop() {
	defer close(r.doneCh)

	if r.startupDelay > 0 {
		startupTimer := time.NewTimer(r.startupDelay)
		select {
		case <-startupTimer.C:
			startupTimer.Stop()
		case <-r.stopCh:
			startupTimer.Stop()
			return
		}
	}

	r.runOnce()

	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			r.runOnce()
		case <-r.stopCh:
			return
		}
	}
}

// RunOnce executes one bounded retention sweep and returns the number of
// tombstoned artifact rows.
func (r *ArtifactRetentionRunner) RunOnce(ctx context.Context) (int, error) {
	if r == nil || r.purger == nil || r.retentionDays <= 0 {
		return 0, nil
	}
	now := time.Now().UTC()
	if r.now != nil {
		now = r.now().UTC()
	}
	total := 0
	for range artifactRetentionMaxBatches {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		purged, err := r.purger.PurgeExpiredArtifacts(ctx, now, r.retentionDays, artifactRetentionBatchSize)
		total += purged
		if err != nil {
			return total, err
		}
		if purged < artifactRetentionBatchSize {
			break
		}
	}
	return total, nil
}

func (r *ArtifactRetentionRunner) runOnce() {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	purged, err := r.RunOnce(ctx)
	if err != nil {
		logger.Warnf(ctx, "[artifact-retention] sweep failed: retention_days=%d err=%v", r.retentionDays, err)
		return
	}
	if purged > 0 {
		logger.Infof(ctx, "[artifact-retention] sweep complete: purged=%d retention_days=%d",
			purged, r.retentionDays)
	} else {
		logger.Debugf(ctx, "[artifact-retention] sweep complete: purged=0 retention_days=%d",
			r.retentionDays)
	}
}
