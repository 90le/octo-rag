package im

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/common/redislock"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	defaultOctoTaskLeaseTTL         = 60 * time.Second
	defaultOctoTaskHeartbeat        = 15 * time.Second
	defaultOctoTaskRecoveryInterval = 15 * time.Second
	defaultOctoTaskStopPoll         = 5 * time.Second
	defaultOctoTaskQueueTTL         = 2 * queueTimeout
)

var (
	errOctoTaskLeaseHeld       = errors.New("octo task lease is held")
	errOctoTaskControlNotReady = errors.New("octo task control runtime is not ready")
)

type octoTaskLeaseGuard struct {
	mu         sync.Mutex
	validUntil time.Time
}

func newOctoTaskLeaseGuard(now time.Time, ttl time.Duration) *octoTaskLeaseGuard {
	return &octoTaskLeaseGuard{validUntil: now.Add(ttl)}
}

func (g *octoTaskLeaseGuard) extend(now time.Time, ttl time.Duration) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.validUntil = now.Add(ttl)
	g.mu.Unlock()
}

func (g *octoTaskLeaseGuard) expired(now time.Time) bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return !now.Before(g.validUntil)
}

func (s *Service) octoTaskNow() time.Time {
	if s != nil && s.octoTaskClock != nil {
		return s.octoTaskClock().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) octoTaskLeaseDuration() time.Duration {
	if s != nil && s.octoTaskLeaseTTL > 0 {
		return s.octoTaskLeaseTTL
	}
	return defaultOctoTaskLeaseTTL
}

func (s *Service) octoTaskHeartbeatInterval() time.Duration {
	if s != nil && s.octoHeartbeatTTL > 0 {
		return s.octoHeartbeatTTL
	}
	return defaultOctoTaskHeartbeat
}

func (s *Service) octoTaskRecoveryInterval() time.Duration {
	if s != nil && s.octoRecoveryTTL > 0 {
		return s.octoRecoveryTTL
	}
	return defaultOctoTaskRecoveryInterval
}

func (s *Service) octoTaskStopPollInterval() time.Duration {
	if s != nil && s.octoStopPollTTL > 0 {
		return s.octoStopPollTTL
	}
	return defaultOctoTaskStopPoll
}

func (s *Service) subscribeOctoTaskStop(taskID string) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	if s == nil || taskID == "" {
		return ch, func() {}
	}
	s.octoTaskStopMu.Lock()
	if s.octoTaskStopSubs == nil {
		s.octoTaskStopSubs = make(map[string]map[chan struct{}]struct{})
	}
	if s.octoTaskStopSubs[taskID] == nil {
		s.octoTaskStopSubs[taskID] = make(map[chan struct{}]struct{})
	}
	s.octoTaskStopSubs[taskID][ch] = struct{}{}
	s.octoTaskStopMu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			s.octoTaskStopMu.Lock()
			defer s.octoTaskStopMu.Unlock()
			delete(s.octoTaskStopSubs[taskID], ch)
			if len(s.octoTaskStopSubs[taskID]) == 0 {
				delete(s.octoTaskStopSubs, taskID)
			}
		})
	}
}

func (s *Service) notifyOctoTaskStopLocal(taskID string) {
	if s == nil || taskID == "" {
		return
	}
	s.octoTaskStopMu.Lock()
	defer s.octoTaskStopMu.Unlock()
	for ch := range s.octoTaskStopSubs[taskID] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (s *Service) publishOctoTaskStopRemote(ctx context.Context, taskID string) {
	if s == nil || s.redis == nil || taskID == "" || s.stopped.Load() {
		return
	}
	pubCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	if err := s.redis.Publish(pubCtx, RedisChannelOctoTaskStopPrefix+taskID, "1").Err(); err != nil {
		logger.Warnf(ctx, "[IM] Publish Octo task stop event failed: %v", err)
	}
}

// notifyOctoTaskStop wakes local watchers immediately and broadcasts a
// best-effort Redis Pub/Sub signal to peer replicas. DB stop_requested_at and
// lease_token remain the sole authoritative write-boundary gate.
func (s *Service) notifyOctoTaskStop(ctx context.Context, taskID string) {
	if s == nil || taskID == "" {
		return
	}
	s.notifyOctoTaskStopLocal(taskID)
	s.publishOctoTaskStopRemote(ctx, taskID)
}

func (s *Service) ensureOctoTaskStopSubscriber() {
	if s == nil || s.redis == nil || s.stopped.Load() {
		return
	}
	s.octoStopSubOnce.Do(func() {
		pubsub := s.redis.PSubscribe(context.Background(), RedisChannelOctoTaskStopPrefix+"*")
		subCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		_, _ = pubsub.Receive(subCtx)
		cancel()
		go func() {
			defer func() { _ = pubsub.Close() }()
			msgCh := pubsub.Channel()
			for {
				select {
				case <-s.stopCh:
					return
				case msg, ok := <-msgCh:
					if !ok {
						return
					}
					if taskID, ok := strings.CutPrefix(msg.Channel, RedisChannelOctoTaskStopPrefix); ok && taskID != "" {
						s.notifyOctoTaskStopLocal(taskID)
					}
				}
			}
		}()
	})
}

func (s *Service) newOctoTaskLeaseOwner() string {
	id := uuid.NewString()
	if s != nil && s.instanceID != "" {
		return s.instanceID + ":" + id
	}
	return id
}

func (s *Service) octoTaskQueueLease(now time.Time) (string, int64, *time.Time) {
	if s == nil || s.instanceID == "" {
		return "", 0, nil
	}
	expires := now.Add(defaultOctoTaskQueueTTL)
	return s.instanceID, 1, &expires
}

func octoTaskLeaseLive(ref *OctoTaskRef, now time.Time) bool {
	return ref != nil && ref.LeaseOwner != "" && ref.LeaseExpiresAt != nil && ref.LeaseExpiresAt.After(now)
}

func (s *Service) octoTaskLeaseHeld(ctx context.Context, b *octoExecutionBinding) (bool, bool, error) {
	if s == nil || s.db == nil || b == nil || b.octoLeaseOwner == "" || b.octoLeaseToken == 0 {
		return false, true, nil
	}
	var ref struct {
		LeaseOwner     string
		LeaseToken     int64
		LeaseExpiresAt *time.Time
	}
	err := s.db.WithContext(ctx).Model(&OctoTaskRef{}).
		Select("lease_owner", "lease_token", "lease_expires_at").
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
			b.tenantID, b.channelID, b.octoBotID(), b.teamID()).Take(&ref).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || isOctoTaskStorageMissing(err) {
		return true, false, nil
	}
	if err != nil {
		return false, true, err
	}
	held := ref.LeaseOwner == b.octoLeaseOwner && ref.LeaseToken == b.octoLeaseToken &&
		ref.LeaseExpiresAt != nil && ref.LeaseExpiresAt.After(s.octoTaskNow())
	return held, true, nil
}

func finalizeOctoTaskStopTx(tx *gorm.DB, b *octoExecutionBinding, taskID string, ref *OctoTaskRef, now time.Time) error {
	if tx == nil || b == nil || ref == nil {
		return nil
	}
	delivery := ref.DeliveryState
	switch delivery {
	case "", octoDeliveryNotStarted:
		delivery = octoDeliveryNotRequested
	case octoDeliveryPending:
		delivery = octoDeliveryNeedsReconcile
	}
	updates := map[string]any{
		"state": octoTaskStateStopped, "stage": octoStageStopped, "blocked_reason": "",
		"delivery_state": delivery, "lease_owner": "", "lease_token": ref.LeaseToken + 1,
		"lease_expires_at": nil,
		"updated_at":       now,
	}
	if ref.QuiescentAt == nil {
		updates["quiescent_at"] = now
	}
	if ref.IsolationReleasedAt == nil {
		updates["isolation_released_at"] = now
	}
	result := tx.Model(&OctoTaskRef{}).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND lease_token = ?",
			b.tenantID, b.channelID, b.octoBotID(), taskID, ref.LeaseToken).
		Updates(updates)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return nil
	}
	if err := tx.Model(&OctoTaskControl{}).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND action = ?",
			b.tenantID, b.channelID, b.octoBotID(), taskID, octoActionStop).
		Updates(map[string]any{
			"state": octoControlReleased, "outcome": octoOutcomeStopped,
			"applied_at":            gorm.Expr("COALESCE(applied_at, ?)", now),
			"quiescent_at":          gorm.Expr("COALESCE(quiescent_at, ?)", now),
			"isolation_released_at": gorm.Expr("COALESCE(isolation_released_at, ?)", now), "updated_at": now,
		}).Error; err != nil {
		return err
	}
	if err := tx.Model(&OctoTaskControl{}).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND quiescent_at IS NULL",
			b.tenantID, b.channelID, b.octoBotID(), taskID).
		Updates(map[string]any{
			"state": octoControlReleased, "applied_at": gorm.Expr("COALESCE(applied_at, ?)", now),
			"quiescent_at": now, "isolation_released_at": now, "updated_at": now,
		}).Error; err != nil {
		return err
	}
	if err := tx.Model(&OctoTaskControl{}).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND quiescent_at IS NOT NULL AND isolation_released_at IS NULL",
			b.tenantID, b.channelID, b.octoBotID(), taskID).
		Updates(map[string]any{
			"state": octoControlReleased, "applied_at": gorm.Expr("COALESCE(applied_at, ?)", now),
			"isolation_released_at": now, "updated_at": now,
		}).Error; err != nil {
		return err
	}
	return advanceOctoAppliedControlVersionTx(tx, b, taskID, now)
}

func (s *Service) settleStoppedOctoTask(
	ctx context.Context,
	b *octoExecutionBinding,
	taskID string,
	localQueue bool,
) bool {
	if s == nil || s.db == nil || b == nil || taskID == "" {
		return false
	}
	now := s.octoTaskNow()
	settled := false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ref OctoTaskRef
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
				b.tenantID, b.channelID, b.octoBotID(), taskID).Take(&ref).Error
		if errors.Is(err, gorm.ErrRecordNotFound) || isOctoTaskStorageMissing(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if ref.State == octoTaskStateStopped {
			settled = true
			return nil
		}
		if ref.StopRequestedAt == nil {
			return nil
		}
		// Only a task that never began execution can be settled without a
		// worker acknowledgement. A running/stopping task with an expired
		// lease must remain stopping until the worker confirms quiescence and
		// the sandbox/container confirms isolation release.
		neverStarted := ref.ExecutionStartedAt == nil
		if ref.State != octoTaskStateQueued && ref.State != octoTaskStateRecoverable && !neverStarted {
			return nil
		}
		if octoTaskLeaseLive(&ref, now) {
			ownedLocalQueue := localQueue && s.instanceID != "" && ref.LeaseOwner == s.instanceID
			ownedQueueOnly := ref.ExecutionStartedAt == nil && s.instanceID != "" && ref.LeaseOwner == s.instanceID
			if !ownedLocalQueue && !ownedQueueOnly {
				return nil
			}
		} else if localQueue && s.instanceID != "" && ref.LeaseOwner != "" && ref.LeaseOwner != s.instanceID {
			return nil
		}
		if err := finalizeOctoTaskStopTx(tx, b, taskID, &ref, now); err != nil {
			return err
		}
		settled = true
		return nil
	})
	return err == nil && settled
}

func advanceOctoAppliedControlVersionTx(tx *gorm.DB, b *octoExecutionBinding, taskID string, now time.Time) error {
	if tx == nil || b == nil || taskID == "" {
		return nil
	}
	var applied int64
	if err := tx.Model(&OctoTaskControl{}).Select("COALESCE(MAX(result_version), 0)").
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND result_version > 0 AND (state = ? OR outcome IN ?)",
			b.tenantID, b.channelID, b.octoBotID(), taskID, octoControlApplied,
			[]string{octoOutcomeApplied, octoOutcomeStopped}).
		Scan(&applied).Error; err != nil {
		return err
	}
	if applied <= 0 {
		return nil
	}
	return tx.Model(&OctoTaskRef{}).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND applied_control_version < ?",
			b.tenantID, b.channelID, b.octoBotID(), taskID, applied).
		Updates(map[string]any{"applied_control_version": applied, "updated_at": now}).Error
}

// beginOctoTaskExecution claims a fenced execution lease in one short
// transaction. Stop and freeze barriers are checked under the same row lock
// before a worker may start.
func (s *Service) beginOctoTaskExecution(ctx context.Context, b *octoExecutionBinding) (bool, bool, error) {
	return s.beginOctoTaskExecutionWithTakeover(ctx, b, false)
}

// beginOctoTaskRecoveryExecution is used only after the existing receiver
// recovery fence has proven the previous scheduler lease is no longer live.
// It rotates the task lease token so the old worker is fenced immediately.
func (s *Service) beginOctoTaskRecoveryExecution(ctx context.Context, b *octoExecutionBinding) (bool, bool, error) {
	return s.beginOctoTaskExecutionWithTakeover(ctx, b, true)
}

func (s *Service) beginOctoTaskExecutionWithTakeover(
	ctx context.Context,
	b *octoExecutionBinding,
	takeover bool,
) (bool, bool, error) {
	if s == nil || s.db == nil || b == nil {
		return true, false, nil
	}
	now := s.octoTaskNow()
	run, stopped := false, false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ref OctoTaskRef
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
				b.tenantID, b.channelID, b.octoBotID(), b.teamID()).Take(&ref).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			run = true
			return nil
		}
		if err != nil {
			return err
		}
		if ref.State == octoTaskStateStopped || ref.State == octoTaskStateCancelled {
			stopped, run = true, false
			return nil
		}
		if ref.StopRequestedAt != nil || ref.State == octoTaskStateStopping {
			stopped, run = true, false
			if ref.State == octoTaskStateQueued || ref.State == octoTaskStateRecoverable || ref.ExecutionStartedAt == nil {
				return finalizeOctoTaskStopTx(tx, b, b.teamID(), &ref, now)
			}
			return nil
		}
		if ref.State == octoTaskStatePaused {
			run = false
			return nil
		}
		sameQueueOwner := ref.State == octoTaskStateQueued && s.instanceID != "" && ref.LeaseOwner == s.instanceID
		if octoTaskTerminal(ref.State) || (!takeover && octoTaskLeaseLive(&ref, now) && !sameQueueOwner) {
			run = false
			return nil
		}
		owner := s.newOctoTaskLeaseOwner()
		token := ref.LeaseToken + 1
		expires := now.Add(s.octoTaskLeaseDuration())
		delivery := ref.DeliveryState
		if delivery == "" || delivery == octoDeliveryNotStarted {
			delivery = octoDeliveryPending
		}
		result := tx.Model(&OctoTaskRef{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND control_version = ? AND lease_token = ?",
				b.tenantID, b.channelID, b.octoBotID(), b.teamID(), ref.ControlVersion, ref.LeaseToken).
			Updates(map[string]any{
				"state": octoTaskStateRunning, "stage": octoStageExecuting, "blocked_reason": "",
				"delivery_state": delivery, "lease_owner": owner, "lease_token": token,
				"lease_expires_at": expires, "execution_started_at": gorm.Expr("COALESCE(execution_started_at, ?)", now),
				"heartbeat_at": now, "updated_at": now,
			})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return errOctoTaskLeaseHeld
		}
		b.octoLeaseOwner, b.octoLeaseToken = owner, token
		run = true
		return nil
	})
	if err != nil {
		if isOctoTaskStorageMissing(err) {
			return true, false, nil
		}
		if errors.Is(err, errOctoTaskLeaseHeld) {
			return false, false, nil
		}
		return false, false, err
	}
	return run, stopped, nil
}

func (s *Service) startOctoTaskExecution(ctx context.Context, req *qaRequest) (func(), bool, bool, error) {
	return s.startOctoTaskExecutionMode(ctx, req, false)
}

func (s *Service) startOctoTaskRecoveryExecution(ctx context.Context, req *qaRequest) (func(), bool, bool, error) {
	return s.startOctoTaskExecutionMode(ctx, req, true)
}

func (s *Service) startOctoTaskExecutionMode(
	ctx context.Context,
	req *qaRequest,
	takeover bool,
) (func(), bool, bool, error) {
	if req == nil || req.octoBinding == nil {
		return func() {}, false, false, nil
	}
	var (
		run, stopped bool
		err          error
	)
	for attempt := 0; attempt < 3; attempt++ {
		if takeover {
			run, stopped, err = s.beginOctoTaskRecoveryExecution(ctx, req.octoBinding)
		} else {
			run, stopped, err = s.beginOctoTaskExecution(ctx, req.octoBinding)
		}
		if err == nil || ctx.Err() != nil {
			break
		}
		if attempt < 2 {
			timer := time.NewTimer(time.Duration(attempt+1) * 100 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return func() {}, stopped, false, ctx.Err()
			case <-timer.C:
			}
		}
	}
	if err != nil || !run {
		return func() {}, stopped, false, err
	}
	state := &octoTaskExecutionState{}
	req.ctx = withOctoTaskExecutionState(req.ctx, state)
	watchCtx, stopWatch := context.WithCancel(req.ctx)
	if req.octoBinding.octoLeaseToken > 0 {
		leaseGuard := newOctoTaskLeaseGuard(s.octoTaskNow(), s.octoTaskLeaseDuration())
		go s.watchOctoTaskStop(watchCtx, req, leaseGuard, state)
		go s.heartbeatOctoTaskLease(watchCtx, req, leaseGuard, state)
	}
	cleanup := func() {
		stopWatch()
	}
	return cleanup, false, true, nil
}

func (s *Service) touchOctoTaskLease(ctx context.Context, b *octoExecutionBinding) (bool, error) {
	if s == nil || s.db == nil || b == nil || b.octoLeaseOwner == "" || b.octoLeaseToken == 0 {
		return false, errOctoTaskLeaseHeld
	}
	now := s.octoTaskNow()
	result := s.db.WithContext(ctx).Model(&OctoTaskRef{}).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND lease_owner = ? AND lease_token = ? AND stop_requested_at IS NULL AND lease_expires_at IS NOT NULL AND lease_expires_at > ? AND state IN ?",
			b.tenantID, b.channelID, b.octoBotID(), b.teamID(), b.octoLeaseOwner, b.octoLeaseToken,
			now,
			[]string{octoTaskStateQueued, octoTaskStateRunning, octoTaskStateWaiting, octoTaskStateRecoverable, octoTaskStateInterrupted}).
		Updates(map[string]any{
			"lease_expires_at": now.Add(s.octoTaskLeaseDuration()),
			"heartbeat_at":     now, "updated_at": now,
		})
	if result.Error != nil {
		if isOctoTaskStorageMissing(result.Error) {
			return true, nil
		}
		return false, result.Error
	}
	if result.RowsAffected != 1 {
		return false, nil
	}
	return true, nil
}

func (s *Service) heartbeatOctoTaskLease(
	ctx context.Context,
	req *qaRequest,
	leaseGuard *octoTaskLeaseGuard,
	state *octoTaskExecutionState,
) {
	interval := s.octoTaskHeartbeatInterval()
	if interval <= 0 {
		return
	}
	backoff := interval / 2
	if backoff > 2*time.Second {
		backoff = 2 * time.Second
	}
	if backoff < 20*time.Millisecond {
		backoff = 20 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			delay := backoff
			for {
				now := s.octoTaskNow()
				if leaseGuard.expired(now) {
					state.observeFailure("lease_lost")
					req.cancel()
					return
				}
				check, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
				renewed, err := s.touchOctoTaskLease(check, req.octoBinding)
				cancel()
				now = s.octoTaskNow()
				if err == nil {
					if !renewed {
						state.observeFailure("lease_lost")
						req.cancel()
						return
					}
					leaseGuard.extend(now, s.octoTaskLeaseDuration())
					break
				}
				if leaseGuard.expired(now) {
					state.observeFailure("control_plane_unavailable")
					req.cancel()
					return
				}
				timer := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
				if delay < 2*time.Second {
					delay *= 2
					if delay > 2*time.Second {
						delay = 2 * time.Second
					}
				}
			}
		}
	}
}

func (s *Service) octoTaskExecutionControl(
	ctx context.Context,
	b *octoExecutionBinding,
) (stopped, leaseHeld, available bool, err error) {
	if s == nil || s.db == nil || b == nil || b.octoLeaseToken == 0 {
		return false, true, false, nil
	}
	var ref struct {
		StopRequestedAt *time.Time
		LeaseOwner      string
		LeaseToken      int64
		LeaseExpiresAt  *time.Time
	}
	err = s.db.WithContext(ctx).Model(&OctoTaskRef{}).
		Select("stop_requested_at", "lease_owner", "lease_token", "lease_expires_at").
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
			b.tenantID, b.channelID, b.octoBotID(), b.teamID()).Take(&ref).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || isOctoTaskStorageMissing(err) {
		if isOctoTaskStorageMissing(err) {
			return false, true, false, nil
		}
		return false, false, true, nil
	}
	if err != nil {
		return false, true, true, err
	}
	stopped = ref.StopRequestedAt != nil
	leaseHeld = ref.LeaseOwner == b.octoLeaseOwner && ref.LeaseToken == b.octoLeaseToken &&
		ref.LeaseExpiresAt != nil && ref.LeaseExpiresAt.After(s.octoTaskNow())
	return stopped, leaseHeld, true, nil
}

func (s *Service) watchOctoTaskStop(
	ctx context.Context,
	req *qaRequest,
	leaseGuard *octoTaskLeaseGuard,
	state *octoTaskExecutionState,
) {
	if s == nil || req == nil || req.octoBinding == nil || req.cancel == nil || req.octoBinding.octoLeaseToken == 0 {
		return
	}
	s.ensureOctoTaskStopSubscriber()
	stopWake, unsubStop := s.subscribeOctoTaskStop(req.octoBinding.teamID())
	defer unsubStop()

	check := func() bool {
		probe, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		stopped, held, available, err := s.octoTaskExecutionControl(probe, req.octoBinding)
		if err != nil {
			if leaseGuard.expired(s.octoTaskNow()) {
				state.observeFailure("control_plane_unavailable")
				req.cancel()
				return false
			}
			return true
		}
		if stopped {
			state.observeStop()
			req.cancel()
			return false
		}
		if available && !held {
			state.observeFailure("lease_lost")
			req.cancel()
			return false
		}
		return available
	}
	if !check() {
		return
	}
	ticker := time.NewTicker(s.octoTaskStopPollInterval())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-stopWake:
			if !check() {
				return
			}
		case <-ticker.C:
			if !check() {
				return
			}
		}
	}
}

func octoTaskStateForProcessing(result ProcessingResult) string {
	switch result {
	case ProcessingCompleted:
		return octoTaskStateCompleted
	case ProcessingStopped:
		return octoTaskStateStopped
	default:
		return octoTaskStateFailed
	}
}

func (s *Service) finishOctoTaskRef(ctx context.Context, b *octoExecutionBinding, result ProcessingResult) {
	if b == nil {
		return
	}
	s.finishOctoTaskRefFor(ctx, b, b.teamID(), result)
}

func (s *Service) finishOctoTaskRefFor(ctx context.Context, b *octoExecutionBinding, taskID string, result ProcessingResult) {
	if s == nil || s.db == nil || b == nil {
		return
	}
	now := s.octoTaskNow()
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ref OctoTaskRef
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
				b.tenantID, b.channelID, b.octoBotID(), taskID).Take(&ref).Error
		if errors.Is(err, gorm.ErrRecordNotFound) || isOctoTaskStorageMissing(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if b.octoLeaseToken > 0 {
			if ref.LeaseToken != b.octoLeaseToken {
				return nil
			}
			if ref.LeaseOwner != b.octoLeaseOwner &&
				(ref.LeaseOwner != "" || (ref.State != octoTaskStateStopping && ref.State != octoTaskStateCompleted)) {
				return nil
			}
		} else if ref.LeaseToken > 0 {
			return nil
		}
		if ref.State == octoTaskStateStopped {
			return nil
		}
		if ref.StopRequestedAt != nil || ref.State == octoTaskStateStopping {
			delivery := ref.DeliveryState
			switch delivery {
			case octoDeliveryPending:
				delivery = octoDeliveryNeedsReconcile
			case "", octoDeliveryNotStarted:
				delivery = octoDeliveryNotRequested
			}
			updates := map[string]any{
				"state": octoTaskStateStopping, "stage": octoStageStopping,
				"blocked_reason": "isolation_pending", "delivery_state": delivery,
				"lease_owner": "", "lease_expires_at": nil, "updated_at": now,
			}
			if ref.QuiescentAt == nil {
				updates["quiescent_at"] = now
			}
			if err := tx.Model(&OctoTaskRef{}).
				Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
					b.tenantID, b.channelID, b.octoBotID(), taskID).Updates(updates).Error; err != nil {
				return err
			}
			return tx.Model(&OctoTaskControl{}).
				Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND action <> ? AND quiescent_at IS NULL",
					b.tenantID, b.channelID, b.octoBotID(), taskID, octoActionStop).
				Updates(map[string]any{"quiescent_at": now, "updated_at": now}).Error
		}
		state := octoTaskStateForProcessing(result)
		var stage, delivery string
		blocked := ""
		switch state {
		case octoTaskStateCompleted:
			stage, delivery = octoStageCompleted, octoDeliveryPending
		case octoTaskStateStopped:
			stage, delivery = octoStageStopped, octoDeliveryNotRequested
		default:
			stage, delivery = octoStageFailed, octoDeliveryNeedsReconcile
		}
		failureReason := octoTaskExecutionStateFromContext(ctx).failure()
		if result == ProcessingStopped && ref.StopRequestedAt == nil && ref.State != octoTaskStateStopping {
			// A cancelled or authority-lost context without a durable stop
			// barrier is an execution failure, never a user-visible stopped.
			state, stage, delivery = octoTaskStateFailed, octoStageFailed, octoDeliveryNeedsReconcile
			blocked = failureReason
			if blocked == "" {
				blocked = "interrupted"
			}
		} else if result != ProcessingCompleted && failureReason != "" {
			blocked = failureReason
		}
		if octoTaskTerminal(ref.State) && ref.State != octoTaskStateStopping {
			state = ref.State
			stage = ref.Stage
			blocked = ref.BlockedReason
			delivery = ref.DeliveryState
		}
		updates := map[string]any{
			"state": state, "stage": stage, "blocked_reason": blocked,
			"delivery_state": delivery, "lease_owner": "", "lease_expires_at": nil, "updated_at": now,
		}
		if ref.QuiescentAt == nil {
			updates["quiescent_at"] = now
		}
		if err := tx.Model(&OctoTaskRef{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
				b.tenantID, b.channelID, b.octoBotID(), taskID).Updates(updates).Error; err != nil {
			return err
		}
		if err := tx.Model(&OctoTaskControl{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND quiescent_at IS NULL",
				b.tenantID, b.channelID, b.octoBotID(), taskID).
			Updates(map[string]any{"quiescent_at": now, "updated_at": now}).Error; err != nil {
			return err
		}
		return tx.Model(&OctoTaskControl{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND state = ? AND action NOT IN ?",
				b.tenantID, b.channelID, b.octoBotID(), taskID, octoControlAccepted,
				[]string{octoActionStop, octoActionList, octoActionStatus}).
			Updates(map[string]any{
				"state": octoControlRejected, "outcome": octoOutcomeFinished,
				"error_code": "task_finished", "applied_at": gorm.Expr("COALESCE(applied_at, ?)", now),
				"quiescent_at": gorm.Expr("COALESCE(quiescent_at, ?)", now), "updated_at": now,
			}).Error
	})
	if err != nil && !isOctoTaskStorageMissing(err) {
		logger.Warnf(ctx, "[IM] Octo task completion fence unavailable")
	}
}

func (s *Service) markOctoTaskIsolationReleased(ctx context.Context, b *octoExecutionBinding) {
	if b == nil {
		return
	}
	s.markOctoTaskIsolationReleasedFor(ctx, b, b.teamID())
}

func (s *Service) confirmOctoTaskIsolation(ctx context.Context, b *octoExecutionBinding, sandboxErr error) {
	if b == nil {
		return
	}
	if sandboxErr != nil {
		s.markOctoTaskIsolationUnconfirmed(ctx, b, b.teamID())
		return
	}
	s.markOctoTaskIsolationReleasedFor(ctx, b, b.teamID())
}

func (s *Service) completeOctoTaskIsolationWhenDrained(
	ctx context.Context,
	b *octoExecutionBinding,
	drained <-chan error,
) {
	if b == nil || drained == nil {
		return
	}
	err, ok := <-drained
	if !ok {
		return
	}
	release, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	s.confirmOctoTaskIsolation(release, b, err)
}

func (s *Service) markOctoTaskIsolationUnconfirmed(ctx context.Context, b *octoExecutionBinding, taskID string) {
	if s == nil || s.db == nil || b == nil {
		return
	}
	now := s.octoTaskNow()
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ref OctoTaskRef
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
				b.tenantID, b.channelID, b.octoBotID(), taskID).Take(&ref).Error
		if errors.Is(err, gorm.ErrRecordNotFound) || isOctoTaskStorageMissing(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if b.octoLeaseToken > 0 {
			if ref.LeaseToken != b.octoLeaseToken || (ref.LeaseOwner != "" && ref.LeaseOwner != b.octoLeaseOwner) {
				return nil
			}
		} else if ref.LeaseToken > 0 {
			return nil
		}
		if ref.State == octoTaskStateStopped && ref.IsolationReleasedAt != nil {
			return nil
		}
		return tx.Model(&OctoTaskRef{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
				b.tenantID, b.channelID, b.octoBotID(), taskID).
			Updates(map[string]any{
				"blocked_reason": gorm.Expr(
					"CASE WHEN blocked_reason IN ('', ?, ?) THEN ? ELSE blocked_reason END",
					"isolation_pending", "isolation_unconfirmed", "isolation_unconfirmed"),
				"updated_at": now,
			}).Error
	})
	if err != nil && !isOctoTaskStorageMissing(err) {
		logger.Warnf(ctx, "[IM] Octo task isolation confirmation failed: %v", err)
	}
}

func (s *Service) markOctoTaskIsolationReleasedFor(ctx context.Context, b *octoExecutionBinding, taskID string) {
	if s == nil || s.db == nil || b == nil {
		return
	}
	now := s.octoTaskNow()
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ref OctoTaskRef
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
				b.tenantID, b.channelID, b.octoBotID(), taskID).Take(&ref).Error
		if errors.Is(err, gorm.ErrRecordNotFound) || isOctoTaskStorageMissing(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if b.octoLeaseToken > 0 {
			if ref.LeaseToken != b.octoLeaseToken || (ref.LeaseOwner != "" && ref.LeaseOwner != b.octoLeaseOwner) {
				return nil
			}
		} else if ref.LeaseToken > 0 {
			return nil
		}
		if ref.QuiescentAt == nil && ref.State != octoTaskStateQueued && ref.State != octoTaskStateRecoverable {
			return nil
		}
		if ref.State == octoTaskStateStopped {
			if ref.IsolationReleasedAt == nil {
				if err := tx.Model(&OctoTaskRef{}).
					Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
						b.tenantID, b.channelID, b.octoBotID(), taskID).
					Updates(map[string]any{"isolation_released_at": now, "updated_at": now}).Error; err != nil {
					return err
				}
			}
		} else if ref.StopRequestedAt != nil || ref.State == octoTaskStateStopping {
			return finalizeOctoTaskStopTx(tx, b, taskID, &ref, now)
		} else if ref.IsolationReleasedAt == nil {
			if err := tx.Model(&OctoTaskRef{}).
				Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
					b.tenantID, b.channelID, b.octoBotID(), taskID).
				Updates(map[string]any{
					"isolation_released_at": now,
					"blocked_reason": gorm.Expr(
						"CASE WHEN blocked_reason IN (?, ?) THEN '' ELSE blocked_reason END",
						"isolation_pending", "isolation_unconfirmed"),
					"updated_at": now,
				}).Error; err != nil {
				return err
			}
		}
		if err := tx.Model(&OctoTaskControl{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND action = ? AND quiescent_at IS NOT NULL",
				b.tenantID, b.channelID, b.octoBotID(), taskID, octoActionStop).
			Updates(map[string]any{
				"state": octoControlReleased, "outcome": octoOutcomeStopped,
				"applied_at":            gorm.Expr("COALESCE(applied_at, ?)", now),
				"isolation_released_at": gorm.Expr("COALESCE(isolation_released_at, ?)", now), "updated_at": now,
			}).Error; err != nil {
			return err
		}
		if err := tx.Model(&OctoTaskControl{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND quiescent_at IS NOT NULL AND isolation_released_at IS NULL",
				b.tenantID, b.channelID, b.octoBotID(), taskID).
			Updates(map[string]any{
				"state": octoControlReleased, "applied_at": gorm.Expr("COALESCE(applied_at, ?)", now),
				"isolation_released_at": now, "updated_at": now,
			}).Error; err != nil {
			return err
		}
		return advanceOctoAppliedControlVersionTx(tx, b, taskID, now)
	})
	if err != nil && !isOctoTaskStorageMissing(err) {
		logger.Warnf(ctx, "[IM] Octo task isolation release unavailable")
	}
}

func (s *Service) finishQueuedOctoStop(ctx context.Context, b *octoExecutionBinding, taskID string) bool {
	return s.settleStoppedOctoTask(ctx, b, taskID, true)
}

func (s *Service) startQueuedOctoTaskHeartbeat(ctx context.Context, b *octoExecutionBinding) {
	if s == nil || s.db == nil || s.instanceID == "" || ctx == nil || b == nil || !b.teamOrigin() {
		return
	}
	interval := s.octoTaskHeartbeatInterval()
	if interval <= 0 {
		return
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				probe, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
				ok, err := s.touchQueuedOctoTaskLease(probe, b)
				cancel()
				if err == nil && !ok {
					return
				}
			}
		}
	}()
}

func (s *Service) touchQueuedOctoTaskLease(ctx context.Context, b *octoExecutionBinding) (bool, error) {
	if s == nil || s.db == nil || s.instanceID == "" || b == nil || !b.teamOrigin() {
		return true, nil
	}
	now := s.octoTaskNow()
	result := s.db.WithContext(ctx).Model(&OctoTaskRef{}).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND state = ? AND lease_owner = ? AND lease_token = ? AND stop_requested_at IS NULL AND lease_expires_at IS NOT NULL AND lease_expires_at > ?",
			b.tenantID, b.channelID, b.octoBotID(), b.teamID(), octoTaskStateQueued, s.instanceID, 1, now).
		Updates(map[string]any{
			"lease_expires_at": now.Add(defaultOctoTaskQueueTTL),
			"heartbeat_at":     now, "updated_at": now,
		})
	if result.Error != nil {
		if isOctoTaskStorageMissing(result.Error) {
			return true, nil
		}
		return false, result.Error
	}
	return result.RowsAffected == 1, nil
}

// discardQueuedOctoTask closes a queued task that was rejected, timed out, or
// cancelled before any worker began execution. A queued task never started a
// tool or sandbox, so it is the one path that may settle without a worker ack.
// It reports whether the caller must suppress any fallback platform reply:
// a durable stop barrier wins over a local timeout, and a control-plane error
// cannot prove that a stop was not persisted, so both fail closed.
func (s *Service) discardQueuedOctoTask(
	ctx context.Context, b *octoExecutionBinding, reason string,
) (suppressReply bool) {
	if s == nil || s.db == nil || b == nil || !b.teamOrigin() {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := s.octoTaskNow()
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ref OctoTaskRef
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
				b.tenantID, b.channelID, b.octoBotID(), b.teamID()).Take(&ref).Error
		if errors.Is(err, gorm.ErrRecordNotFound) || isOctoTaskStorageMissing(err) {
			return nil
		}
		if err != nil {
			return err
		}
		suppressReply = ref.StopRequestedAt != nil || ref.State == octoTaskStateStopping ||
			ref.State == octoTaskStateStopped || ref.State == octoTaskStateCancelled
		queuedOnly := ref.State == octoTaskStateQueued || ref.State == octoTaskStateRecoverable
		stoppedBeforeStart := ref.State == octoTaskStateStopping && ref.StopRequestedAt != nil && ref.ExecutionStartedAt == nil
		if !queuedOnly && !stoppedBeforeStart {
			return nil
		}
		if ref.ExecutionStartedAt != nil {
			return nil
		}
		if ref.LeaseOwner != "" && s.instanceID != "" && ref.LeaseOwner != s.instanceID {
			return nil
		}
		if ref.StopRequestedAt != nil {
			return finalizeOctoTaskStopTx(tx, b, ref.TaskID, &ref, now)
		}
		state, stage := octoTaskStateFailed, octoStageFailed
		if reason == "cancelled" {
			state = octoTaskStateCancelled
		}
		updates := map[string]any{
			"state": state, "stage": stage, "blocked_reason": reason,
			"delivery_state": octoDeliveryNotRequested,
			"lease_owner":    "", "lease_token": ref.LeaseToken + 1, "lease_expires_at": nil,
			"quiescent_at":          gorm.Expr("COALESCE(quiescent_at, ?)", now),
			"isolation_released_at": gorm.Expr("COALESCE(isolation_released_at, ?)", now),
			"updated_at":            now,
		}
		if err := tx.Model(&OctoTaskRef{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND state = ?",
				b.tenantID, b.channelID, b.octoBotID(), ref.TaskID, ref.State).
			Updates(updates).Error; err != nil {
			return err
		}
		if err := tx.Model(&OctoTaskControl{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND quiescent_at IS NULL",
				b.tenantID, b.channelID, b.octoBotID(), ref.TaskID).
			Updates(map[string]any{
				"quiescent_at": now, "isolation_released_at": now, "updated_at": now,
			}).Error; err != nil {
			return err
		}
		if err := tx.Model(&OctoTaskControl{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND state = ? AND action NOT IN ?",
				b.tenantID, b.channelID, b.octoBotID(), ref.TaskID, octoControlAccepted,
				[]string{octoActionStop, octoActionList, octoActionStatus}).
			Updates(map[string]any{
				"state": octoControlRejected, "outcome": octoOutcomeFinished,
				"error_code": "task_finished", "applied_at": gorm.Expr("COALESCE(applied_at, ?)", now),
				"quiescent_at":          gorm.Expr("COALESCE(quiescent_at, ?)", now),
				"isolation_released_at": gorm.Expr("COALESCE(isolation_released_at, ?)", now), "updated_at": now,
			}).Error; err != nil {
			return err
		}
		return advanceOctoAppliedControlVersionTx(tx, b, ref.TaskID, now)
	})
	if err != nil && !isOctoTaskStorageMissing(err) {
		logger.Warnf(ctx, "[IM] Octo queued task discard failed: %v", err)
		return true
	}
	if isOctoTaskStorageMissing(err) {
		return false
	}
	return suppressReply
}

func discardQueuedOctoRequest(req *qaRequest, reason string) bool {
	if req == nil || req.octoBinding == nil || req.octoBinding.service == nil || !req.octoBinding.teamOrigin() {
		return false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(req.ctx), 5*time.Second)
	defer cancel()
	return req.octoBinding.service.discardQueuedOctoTask(ctx, req.octoBinding, reason)
}

func (s *Service) octoTaskRecoveryLoop() {
	defer s.releaseOctoTaskRecoveryLeader()
	s.recoverOctoTaskControlsOnce()
	ticker := time.NewTicker(s.octoTaskRecoveryInterval())
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			s.recoverOctoTaskControlsOnce()
		}
	}
}

func (s *Service) octoTaskRecoveryLeaseTTL() time.Duration {
	ttl := 2 * s.octoTaskRecoveryInterval()
	if ttl < 200*time.Millisecond {
		ttl = 200 * time.Millisecond
	}
	return ttl
}

func (s *Service) tryAcquireOctoTaskRecoveryLeader(ctx context.Context) bool {
	if s == nil || s.redis == nil {
		return true
	}
	owner := s.instanceID
	if owner == "" {
		return true
	}
	ttl := s.octoTaskRecoveryLeaseTTL()
	renewed, err := redislock.Renew(ctx, s.redis, RedisKeyOctoTaskRecoveryLeader, owner, ttl)
	if err == nil && renewed {
		return true
	}
	if err != nil {
		logger.Warnf(ctx, "[IM] Octo task recovery leader renew failed: %v", err)
		return false
	}
	ok, err := s.redis.SetNX(ctx, RedisKeyOctoTaskRecoveryLeader, owner, ttl).Result()
	if err != nil {
		logger.Warnf(ctx, "[IM] Octo task recovery leader election failed: %v", err)
		return false
	}
	return ok
}

func (s *Service) releaseOctoTaskRecoveryLeader() {
	if s == nil || s.redis == nil || s.instanceID == "" {
		return
	}
	releaseCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, _ = redislock.Release(releaseCtx, s.redis, RedisKeyOctoTaskRecoveryLeader, s.instanceID)
}

func (s *Service) recoverOctoTaskControlsOnce() {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if !s.tryAcquireOctoTaskRecoveryLeader(ctx) {
		return
	}
	if err := s.RecoverOctoTaskControls(ctx); err != nil && !isOctoTaskStorageMissing(err) {
		logger.Warnf(ctx, "[IM] Octo task control recovery unavailable: %v", err)
	}
}

// RecoverOctoTaskControls reconciles expired execution leases and completes
// durable stop barriers. It never mutates completed tasks and leaves pending
// control commands intact for idempotent application when their runtime binds.
func (s *Service) RecoverOctoTaskControls(ctx context.Context) error {
	if s == nil || s.db == nil {
		return nil
	}
	now := s.octoTaskNow()
	cutoff := now.Add(-s.octoTaskLeaseDuration())
	var rows []OctoTaskRef
	if err := s.db.WithContext(ctx).Model(&OctoTaskRef{}).
		Where("(state = ? AND (lease_owner = '' OR lease_expires_at IS NULL OR lease_expires_at <= ?) AND updated_at <= ?) OR (state IN ? AND (lease_owner = '' OR lease_expires_at IS NULL OR lease_expires_at <= ?))",
			octoTaskStateQueued, now, cutoff,
			[]string{octoTaskStateRunning, octoTaskStateStopping}, now).
		Order("updated_at ASC, task_id ASC").Limit(200).Find(&rows).Error; err != nil {
		if isOctoTaskStorageMissing(err) {
			return nil
		}
		return err
	}
	for i := range rows {
		if err := s.reconcileOctoTaskRef(ctx, &rows[i], now, cutoff); err != nil {
			return err
		}
	}
	return s.releaseRecoveredTerminalControls(ctx, now)
}

func (s *Service) reconcileOctoTaskRef(ctx context.Context, observed *OctoTaskRef, now, cutoff time.Time) error {
	if observed == nil {
		return nil
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ref OctoTaskRef
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
				observed.TenantID, observed.ChannelID, observed.BotID, observed.TaskID).Take(&ref).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if ref.State != observed.State || ref.LeaseToken != observed.LeaseToken {
			return nil
		}
		b := &octoExecutionBinding{
			tenantID: ref.TenantID, channelID: ref.ChannelID,
			msg: IncomingMessage{Platform: platformFromOctoRef(ref)},
		}
		b.octoBot = ref.BotID
		b.octoLeaseOwner, b.octoLeaseToken = "", 0
		switch ref.State {
		case octoTaskStateQueued:
			if s.localQueuedOctoTask(&ref) {
				return nil
			}
			if octoTaskLeaseLive(&ref, now) || ref.UpdatedAt.After(cutoff) {
				return nil
			}
			updates := map[string]any{
				"state": octoTaskStateRecoverable, "stage": octoStageQueued,
				"blocked_reason": "recovery_pending", "delivery_state": octoDeliveryNotStarted,
				"lease_owner": "", "lease_expires_at": nil, "updated_at": now,
			}
			return tx.Model(&OctoTaskRef{}).
				Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND state = ? AND lease_token = ?",
					ref.TenantID, ref.ChannelID, ref.BotID, ref.TaskID, octoTaskStateQueued, ref.LeaseToken).
				Updates(updates).Error
		case octoTaskStateRunning:
			if octoTaskLeaseLive(&ref, now) {
				return nil
			}
			if ref.StopRequestedAt != nil {
				delivery := ref.DeliveryState
				if delivery == "" || delivery == octoDeliveryNotStarted || delivery == octoDeliveryPending {
					delivery = octoDeliveryNeedsReconcile
				}
				if ref.ExecutionStartedAt == nil {
					return finalizeOctoTaskStopTx(tx, b, ref.TaskID, &ref, now)
				}
				return tx.Model(&OctoTaskRef{}).
					Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND state = ? AND lease_token = ?",
						ref.TenantID, ref.ChannelID, ref.BotID, ref.TaskID, octoTaskStateRunning, ref.LeaseToken).
					Updates(map[string]any{
						"state": octoTaskStateStopping, "stage": octoStageStopping,
						"blocked_reason": "isolation_unconfirmed", "delivery_state": delivery,
						"lease_owner": "", "lease_expires_at": nil, "updated_at": now,
					}).Error
			}
			delivery := ref.DeliveryState
			if delivery == "" || delivery == octoDeliveryNotStarted || delivery == octoDeliveryPending {
				delivery = octoDeliveryNeedsReconcile
			}
			return tx.Model(&OctoTaskRef{}).
				Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND state = ? AND lease_token = ?",
					ref.TenantID, ref.ChannelID, ref.BotID, ref.TaskID, octoTaskStateRunning, ref.LeaseToken).
				Updates(map[string]any{
					"state": octoTaskStateInterrupted, "stage": octoStageInterrupted,
					"blocked_reason": "lease_expired", "delivery_state": delivery,
					"lease_owner": "", "lease_token": ref.LeaseToken + 1,
					"lease_expires_at": nil, "updated_at": now,
				}).Error
		case octoTaskStateStopping:
			if octoTaskLeaseLive(&ref, now) {
				return nil
			}
			if ref.ExecutionStartedAt == nil {
				return finalizeOctoTaskStopTx(tx, b, ref.TaskID, &ref, now)
			}
			delivery := ref.DeliveryState
			if delivery == "" || delivery == octoDeliveryNotStarted || delivery == octoDeliveryPending {
				delivery = octoDeliveryNeedsReconcile
			}
			// Expired lease without a worker ack cannot prove tools or the
			// container stopped. Keep stopping and require reconciliation.
			return tx.Model(&OctoTaskRef{}).
				Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND state = ? AND lease_token = ?",
					ref.TenantID, ref.ChannelID, ref.BotID, ref.TaskID, octoTaskStateStopping, ref.LeaseToken).
				Updates(map[string]any{
					"blocked_reason": "isolation_unconfirmed", "delivery_state": delivery,
					"lease_owner": "", "lease_expires_at": nil, "updated_at": now,
				}).Error
		}
		return nil
	})
}

func (s *Service) localQueuedOctoTask(ref *OctoTaskRef) bool {
	if s == nil || s.qaQueue == nil || ref == nil {
		return false
	}
	s.qaQueue.mu.Lock()
	defer s.qaQueue.mu.Unlock()
	for _, req := range s.qaQueue.queue {
		if req != nil && req.octoBinding != nil && req.octoBinding.tenantID == ref.TenantID &&
			req.octoBinding.channelID == ref.ChannelID && req.octoBinding.octoBotID() == ref.BotID &&
			req.octoBinding.teamID() == ref.TaskID {
			return true
		}
	}
	return false
}

func platformFromOctoRef(ref OctoTaskRef) Platform {
	if ref.Platform != "" {
		return Platform(ref.Platform)
	}
	return platformOcto
}

func (s *Service) releaseRecoveredTerminalControls(ctx context.Context, now time.Time) error {
	if s == nil || s.db == nil {
		return nil
	}
	terminal := []string{octoTaskStateStopped, octoTaskStateCompleted, octoTaskStateFailed, octoTaskStateCancelled}
	var refs []OctoTaskRef
	if err := s.db.WithContext(ctx).Model(&OctoTaskRef{}).
		Where("state IN ? AND isolation_released_at IS NOT NULL", terminal).
		Where(`EXISTS (SELECT 1 FROM octo_task_controls c
			WHERE c.tenant_id = octo_task_refs.tenant_id
			  AND c.channel_id = octo_task_refs.channel_id
			  AND c.bot_id = octo_task_refs.bot_id
			  AND c.task_id = octo_task_refs.task_id
			  AND c.quiescent_at IS NOT NULL
			  AND c.isolation_released_at IS NULL)`).
		Order("updated_at ASC").Limit(200).Find(&refs).Error; err != nil {
		if isOctoTaskStorageMissing(err) {
			return nil
		}
		return err
	}
	for i := range refs {
		ref := refs[i]
		if err := s.db.WithContext(ctx).Model(&OctoTaskControl{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND quiescent_at IS NOT NULL AND isolation_released_at IS NULL",
				ref.TenantID, ref.ChannelID, ref.BotID, ref.TaskID).
			Updates(map[string]any{
				"state": octoControlReleased, "applied_at": gorm.Expr("COALESCE(applied_at, ?)", now),
				"isolation_released_at": gorm.Expr("COALESCE(isolation_released_at, ?)", now), "updated_at": now,
			}).Error; err != nil {
			return err
		}
	}
	return nil
}

func (t *octoTeamTurn) controlSnapshot() types.ChannelCollaborationControl {
	if t == nil {
		return types.ChannelCollaborationControl{}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stopping || t.sending {
		return types.ChannelCollaborationControl{}
	}
	return t.control
}

func octoControlPermanentRuntimeError(err error) bool {
	return errors.Is(err, collaboration.ErrConflict) ||
		errors.Is(err, collaboration.ErrScope) ||
		errors.Is(err, collaboration.ErrInvalidControl)
}

// applyPendingOctoTaskControls replays accepted commands in sequence order.
// The underlying collaboration callbacks are request-id idempotent, so a
// crash after the callback commits and before the ledger update is safe.
func (s *Service) applyPendingOctoTaskControls(ctx context.Context, b *octoExecutionBinding, team *octoTeamTurn) error {
	if s == nil || s.db == nil || b == nil || team == nil {
		return nil
	}
	held, available, err := s.octoTaskLeaseHeld(ctx, b)
	if err != nil {
		return err
	}
	if available && !held {
		return errOctoTaskLeaseHeld
	}
	var ref OctoTaskRef
	if err := s.db.WithContext(ctx).Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
		b.tenantID, b.channelID, b.octoBotID(), b.teamID()).Take(&ref).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) || isOctoTaskStorageMissing(err) {
			return nil
		}
		return err
	}
	if ref.StopRequestedAt != nil || octoTaskTerminal(ref.State) {
		return nil
	}
	var rows []OctoTaskControl
	if err := s.db.WithContext(ctx).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND state = ? AND action IN ? AND applied_at IS NULL",
			b.tenantID, b.channelID, b.octoBotID(), b.teamID(), octoControlAccepted,
			[]string{octoActionPause, octoActionResume, octoActionRetry, octoActionRevise, octoActionSupplement}).
		Order("sequence ASC, accepted_at ASC").Find(&rows).Error; err != nil {
		if isOctoTaskStorageMissing(err) {
			return nil
		}
		return err
	}
	for i := range rows {
		row := &rows[i]
		if err := s.applyPinnedOctoTaskControl(ctx, b, team, row); err != nil {
			if errors.Is(err, errOctoTaskControlNotReady) || errors.Is(err, errOctoTaskLeaseHeld) {
				return err
			}
			if octoControlPermanentRuntimeError(err) {
				if completeErr := s.completeOctoTaskControl(ctx, b, row.RequestMessageID, row.Action,
					octoControlRejected, octoOutcomeStale, row.Sequence, "runtime_rejected"); completeErr != nil {
					return completeErr
				}
				continue
			}
			return err
		}
		if err := s.completeOctoTaskControl(ctx, b, row.RequestMessageID, row.Action,
			octoControlApplied, octoOutcomeApplied, row.Sequence, ""); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) applyPinnedOctoTaskControl(
	ctx context.Context,
	b *octoExecutionBinding,
	team *octoTeamTurn,
	row *OctoTaskControl,
) error {
	if row == nil {
		return nil
	}
	control := team.controlSnapshot()
	switch row.Action {
	case octoActionPause, octoActionResume, octoActionRetry:
		if row.MemberTaskID == "" || row.MemberRunID == "" {
			return collaboration.ErrInvalidControl
		}
		if control.ControlWithRequestID != nil {
			return control.ControlWithRequestID(ctx, row.RequestMessageID, row.MemberTaskID, row.MemberRunID, row.Action, row.RuntimeVersion)
		}
		if control.Control == nil {
			return errOctoTaskControlNotReady
		}
		return control.Control(ctx, row.MemberTaskID, row.MemberRunID, row.Action, row.RuntimeVersion)
	case octoActionSupplement:
		if control.Supplement == nil {
			return errOctoTaskControlNotReady
		}
		return control.Supplement(ctx, row.RequestMessageID, row.Content)
	case octoActionRevise:
		if control.Revise == nil {
			return errOctoTaskControlNotReady
		}
		var cmd types.ChannelGoalRevision
		if row.RuntimePayload == "" || json.Unmarshal([]byte(row.RuntimePayload), &cmd) != nil {
			return collaboration.ErrInvalidControl
		}
		if team.applyRevisionCommand(ctx, cmd, b) {
			return nil
		}
		return collaboration.ErrConflict
	default:
		return collaboration.ErrInvalidControl
	}
}
