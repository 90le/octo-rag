package im

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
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
	defaultOctoTaskStopPoll         = 200 * time.Millisecond
)

// OctoTaskIntent is a structured control decision supplied by the trusted
// main-agent or receiver path. Free-form message text is never classified by
// keyword here; a nil resolver leaves ordinary text on the model path.
type OctoTaskIntent struct {
	Action  string
	TaskID  string
	Content string
}

const (
	// OctoTaskIntentStatus reports the current task snapshot.
	OctoTaskIntentStatus = "status"
	// OctoTaskIntentStop is an unambiguous request to terminate the task.
	OctoTaskIntentStop = "stop"
	// OctoTaskIntentClarifyStop freezes new work and asks whether to pause or stop.
	OctoTaskIntentClarifyStop = "clarify_stop"
)

var (
	errOctoTaskLeaseHeld       = errors.New("octo task lease is held")
	errOctoTaskControlNotReady = errors.New("octo task control runtime is not ready")
)

// SetOctoTaskIntentResolver installs the trusted structured control resolver.
// It may classify the authenticated user's input, but it never grants task
// authority; target, room, operator and policy checks happen again below.
func (s *Service) SetOctoTaskIntentResolver(
	resolver func(context.Context, *IncomingMessage) (OctoTaskIntent, bool, error),
) {
	if s == nil {
		return
	}
	s.octoTaskIntent = resolver
}

func (s *Service) resolveOctoTaskIntent(ctx context.Context, msg *IncomingMessage) (octoTeamCommand, bool) {
	if s == nil || s.octoTaskIntent == nil || msg == nil {
		return octoTeamCommand{}, false
	}
	intent, ok, err := s.octoTaskIntent(ctx, msg)
	if err != nil || !ok {
		return octoTeamCommand{}, false
	}
	c := octoTeamCommand{
		id:         intent.TaskID,
		content:    intent.Content,
		natural:    true,
		structured: true,
	}
	switch intent.Action {
	case OctoTaskIntentStatus:
		c.action = teamDetails
	case OctoTaskIntentStop:
		c.action = teamStop
	case OctoTaskIntentClarifyStop:
		c.action = octoActionClarifyStop
	default:
		return octoTeamCommand{}, false
	}
	return c, true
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

func (s *Service) newOctoTaskLeaseOwner() string {
	id := uuid.NewString()
	if s != nil && s.instanceID != "" {
		return s.instanceID + ":" + id
	}
	return id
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
	case "", octoDeliveryNotStarted, octoDeliveryFrozen:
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
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND action = ? AND quiescent_at IS NULL",
			b.tenantID, b.channelID, b.octoBotID(), taskID, octoActionStop).
		Updates(map[string]any{
			"state": octoControlReleased, "outcome": octoOutcomeStopped,
			"applied_at":   gorm.Expr("COALESCE(applied_at, ?)", now),
			"quiescent_at": now, "isolation_released_at": now, "updated_at": now,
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
		if ref.StopRequestedAt != nil || ref.State == octoTaskStateStopping ||
			ref.State == octoTaskStateStopped || ref.State == octoTaskStateCancelled {
			stopped, run = true, false
			return finalizeOctoTaskStopTx(tx, b, b.teamID(), &ref, now)
		}
		if ref.FreezeRequestedAt != nil || ref.State == octoTaskStatePaused {
			run = false
			return nil
		}
		if octoTaskTerminal(ref.State) || (!takeover && octoTaskLeaseLive(&ref, now)) {
			run = false
			return nil
		}
		owner := s.newOctoTaskLeaseOwner()
		token := ref.LeaseToken + 1
		expires := now.Add(s.octoTaskLeaseDuration())
		delivery := ref.DeliveryState
		if delivery == "" || delivery == octoDeliveryNotStarted || delivery == octoDeliveryFrozen {
			delivery = octoDeliveryPending
		}
		result := tx.Model(&OctoTaskRef{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND control_version = ? AND lease_token = ?",
				b.tenantID, b.channelID, b.octoBotID(), b.teamID(), ref.ControlVersion, ref.LeaseToken).
			Updates(map[string]any{
				"state": octoTaskStateRunning, "stage": octoStageExecuting, "blocked_reason": "",
				"delivery_state": delivery, "lease_owner": owner, "lease_token": token,
				"lease_expires_at": expires, "heartbeat_at": now, "updated_at": now,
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
	watchCtx, stopWatch := context.WithCancel(req.ctx)
	go s.watchOctoTaskStop(watchCtx, req)
	go s.heartbeatOctoTaskLease(watchCtx, req)
	cleanup := func() {
		stopWatch()
		release, cancel := context.WithTimeout(context.WithoutCancel(req.ctx), 5*time.Second)
		s.markOctoTaskIsolationReleased(release, req.octoBinding)
		cancel()
	}
	return cleanup, false, true, nil
}

func (s *Service) touchOctoTaskLease(ctx context.Context, b *octoExecutionBinding) (bool, bool) {
	if s == nil || s.db == nil || b == nil || b.octoLeaseOwner == "" || b.octoLeaseToken == 0 {
		return false, false
	}
	now := s.octoTaskNow()
	result := s.db.WithContext(ctx).Model(&OctoTaskRef{}).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND lease_owner = ? AND lease_token = ? AND stop_requested_at IS NULL AND freeze_requested_at IS NULL AND state IN ?",
			b.tenantID, b.channelID, b.octoBotID(), b.teamID(), b.octoLeaseOwner, b.octoLeaseToken,
			[]string{octoTaskStateQueued, octoTaskStateRunning, octoTaskStateWaiting, octoTaskStateRecoverable, octoTaskStateInterrupted}).
		Updates(map[string]any{
			"lease_expires_at": now.Add(s.octoTaskLeaseDuration()),
			"heartbeat_at":     now, "updated_at": now,
		})
	if result.Error != nil {
		if isOctoTaskStorageMissing(result.Error) {
			return true, false
		}
		return false, false
	}
	return result.RowsAffected == 1, result.RowsAffected == 1
}

func (s *Service) heartbeatOctoTaskLease(ctx context.Context, req *qaRequest) {
	interval := s.octoTaskHeartbeatInterval()
	if interval <= 0 {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			check, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			held, available := s.touchOctoTaskLease(check, req.octoBinding)
			cancel()
			if !available {
				return
			}
			if !held {
				req.cancel()
				return
			}
		}
	}
}

func (s *Service) octoTaskExecutionControl(
	ctx context.Context,
	b *octoExecutionBinding,
) (stopped, frozen, leaseHeld, available bool) {
	if s == nil || s.db == nil || b == nil {
		return false, false, true, false
	}
	var ref struct {
		StopRequestedAt   *time.Time
		FreezeRequestedAt *time.Time
		LeaseOwner        string
		LeaseToken        int64
		LeaseExpiresAt    *time.Time
	}
	err := s.db.WithContext(ctx).Model(&OctoTaskRef{}).
		Select("stop_requested_at", "freeze_requested_at", "lease_owner", "lease_token", "lease_expires_at").
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
			b.tenantID, b.channelID, b.octoBotID(), b.teamID()).Take(&ref).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || isOctoTaskStorageMissing(err) {
		return false, false, true, false
	}
	if err != nil {
		return false, false, true, true
	}
	stopped = ref.StopRequestedAt != nil
	frozen = ref.FreezeRequestedAt != nil
	if b.octoLeaseToken > 0 {
		leaseHeld = ref.LeaseOwner == b.octoLeaseOwner && ref.LeaseToken == b.octoLeaseToken &&
			ref.LeaseExpiresAt != nil && ref.LeaseExpiresAt.After(s.octoTaskNow())
	}
	return stopped, frozen, leaseHeld, true
}

func (s *Service) watchOctoTaskStop(ctx context.Context, req *qaRequest) {
	if s == nil || req == nil || req.octoBinding == nil || req.cancel == nil {
		return
	}
	check := func() bool {
		probe, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		stopped, frozen, held, available := s.octoTaskExecutionControl(probe, req.octoBinding)
		if stopped || frozen || (available && !held) {
			req.cancel()
			return false
		}
		return available
	}
	if !check() {
		return
	}
	ticker := time.NewTicker(defaultOctoTaskStopPoll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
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
	state := octoTaskStateForProcessing(result)
	stage := octoStageFailed
	blocked := ""
	delivery := octoDeliveryNotStarted
	switch state {
	case octoTaskStateCompleted:
		stage, delivery = octoStageCompleted, octoDeliveryPending
	case octoTaskStateStopped:
		stage, delivery = octoStageStopped, octoDeliveryNotRequested
	default:
		stage, delivery = octoStageFailed, octoDeliveryNeedsReconcile
	}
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
			if ref.LeaseToken != b.octoLeaseToken || ref.LeaseOwner != b.octoLeaseOwner {
				return nil
			}
		} else if ref.LeaseToken > 0 {
			return nil
		}
		if ref.StopRequestedAt != nil {
			state, stage, blocked = octoTaskStateStopped, octoStageStopped, ""
			if ref.DeliveryState == octoDeliveryPending {
				delivery = octoDeliveryNeedsReconcile
			} else {
				delivery = octoDeliveryNotRequested
			}
		} else if ref.FreezeRequestedAt != nil {
			state, stage, blocked, delivery = octoTaskStatePaused, octoStagePaused, "stop_clarification", octoDeliveryFrozen
		} else if octoTaskTerminal(ref.State) && ref.State != octoTaskStateStopping {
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
		if ref.IsolationReleasedAt == nil {
			if err := tx.Model(&OctoTaskRef{}).
				Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
					b.tenantID, b.channelID, b.octoBotID(), taskID).
				Updates(map[string]any{"isolation_released_at": now, "updated_at": now}).Error; err != nil {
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

func (s *Service) finishQueuedOctoStop(ctx context.Context, b *octoExecutionBinding, taskID string) {
	if b == nil {
		return
	}
	s.finishOctoTaskRefFor(ctx, b, taskID, ProcessingStopped)
	s.markOctoTaskIsolationReleasedFor(ctx, b, taskID)
}

func (s *Service) octoTaskRecoveryLoop() {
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

func (s *Service) recoverOctoTaskControlsOnce() {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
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
		Where("(state = ? AND (lease_owner = '' OR lease_expires_at IS NULL) AND updated_at <= ?) OR (state IN ? AND (lease_owner = '' OR lease_expires_at IS NULL OR lease_expires_at <= ?))",
			octoTaskStateQueued, cutoff,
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
			return finalizeOctoTaskStopTx(tx, b, ref.TaskID, &ref, now)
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
	if ref.StopRequestedAt != nil || ref.FreezeRequestedAt != nil || octoTaskTerminal(ref.State) {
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
				s.completeOctoTaskControl(ctx, b, row.RequestMessageID, row.Action,
					octoControlRejected, octoOutcomeStale, row.Sequence, "runtime_rejected")
				continue
			}
			return err
		}
		s.completeOctoTaskControl(ctx, b, row.RequestMessageID, row.Action,
			octoControlApplied, octoOutcomeApplied, row.Sequence, "")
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
