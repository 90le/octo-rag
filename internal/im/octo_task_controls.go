package im

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// OctoTaskRef is the durable, bounded reference for an Octo task. It covers
// both zero-delegation turns and collaboration turns without creating a
// virtual team or a second scheduler.
type OctoTaskRef struct {
	TenantID              uint64     `gorm:"primaryKey"`
	ChannelID             string     `gorm:"primaryKey;type:varchar(36)"`
	BotID                 string     `gorm:"primaryKey;type:varchar(128);not null;default:''"`
	TaskID                string     `gorm:"primaryKey;type:varchar(32)"`
	Platform              string     `gorm:"type:varchar(20);not null;default:'octo'"`
	AgentID               string     `gorm:"type:varchar(64);not null;default:''"`
	SessionID             string     `gorm:"type:varchar(128);not null;default:''"`
	ChannelSessionID      string     `gorm:"type:varchar(64);not null;default:''"`
	AccountID             string     `gorm:"type:varchar(128);not null;default:''"`
	ScopeID               string     `gorm:"type:varchar(255);not null;default:''"`
	OwnerUserID           string     `gorm:"type:varchar(255);not null;default:''"`
	OwnerDigest           string     `gorm:"type:varchar(64);not null;default:''"`
	IdentityGeneration    string     `gorm:"type:varchar(128);not null;default:''"`
	ChatType              string     `gorm:"type:varchar(16);not null;default:''"`
	ChatID                string     `gorm:"type:varchar(255);not null;default:''"`
	GroupID               string     `gorm:"type:varchar(128);not null;default:''"`
	SubareaID             string     `gorm:"type:varchar(128);not null;default:''"`
	SourceMessageID       string     `gorm:"type:varchar(255);not null"`
	AssistantMessageID    string     `gorm:"type:varchar(128);not null;default:''"`
	ProgressMessageID     string     `gorm:"type:varchar(128);not null;default:''"`
	ExecutionKind         string     `gorm:"type:varchar(16);not null;default:'single'"`
	CollaborationGroupID  string     `gorm:"type:varchar(64);not null;default:''"`
	FixedTeamID           string     `gorm:"type:varchar(64);not null;default:''"`
	State                 string     `gorm:"type:varchar(24);not null;default:'queued'"`
	ControlVersion        int64      `gorm:"not null;default:0"`
	AppliedControlVersion int64      `gorm:"not null;default:0"`
	PlanRevision          int64      `gorm:"not null;default:0"`
	AdminStopAllowed      bool       `gorm:"not null;default:false"`
	StopRequestedAt       *time.Time `gorm:"type:timestamp"`
	FreezeRequestedAt     *time.Time `gorm:"type:timestamp"`
	LeaseOwner            string     `gorm:"type:varchar(128);not null;default:''"`
	LeaseToken            int64      `gorm:"not null;default:0"`
	LeaseExpiresAt        *time.Time `gorm:"type:timestamp"`
	HeartbeatAt           *time.Time `gorm:"type:timestamp"`
	Stage                 string     `gorm:"type:varchar(32);not null;default:''"`
	BlockedReason         string     `gorm:"type:varchar(64);not null;default:''"`
	DeliveryState         string     `gorm:"type:varchar(32);not null;default:''"`
	ReceivedAt            time.Time  `gorm:"type:timestamp;not null"`
	AcceptedAt            time.Time  `gorm:"type:timestamp;not null"`
	QuiescentAt           *time.Time `gorm:"type:timestamp"`
	IsolationReleasedAt   *time.Time `gorm:"type:timestamp"`
	CreatedAt             time.Time  `gorm:"type:timestamp"`
	UpdatedAt             time.Time  `gorm:"type:timestamp"`
}

// TableName returns the durable task reference table name.
func (OctoTaskRef) TableName() string { return "octo_task_refs" }

// OctoTaskControl is the short-transaction acceptance ledger for task
// queries, stops and existing task actions. Its primary key is the original
// authenticated message (or a receiver-minted card event message), making
// replay idempotent across restarts and workers.
type OctoTaskControl struct {
	TenantID            uint64     `gorm:"primaryKey"`
	ChannelID           string     `gorm:"primaryKey;type:varchar(36)"`
	BotID               string     `gorm:"primaryKey;type:varchar(128)"`
	RequestMessageID    string     `gorm:"primaryKey;type:varchar(255)"`
	TaskID              string     `gorm:"type:varchar(32);not null;default:''"`
	Platform            string     `gorm:"type:varchar(20);not null;default:'octo'"`
	AgentID             string     `gorm:"type:varchar(64);not null;default:''"`
	SessionID           string     `gorm:"type:varchar(128);not null;default:''"`
	ChannelSessionID    string     `gorm:"type:varchar(64);not null;default:''"`
	AccountID           string     `gorm:"type:varchar(128);not null;default:''"`
	ScopeID             string     `gorm:"type:varchar(255);not null;default:''"`
	ActorUserID         string     `gorm:"type:varchar(255);not null;default:''"`
	ActorDigest         string     `gorm:"type:varchar(64);not null;default:''"`
	IdentityGeneration  string     `gorm:"type:varchar(128);not null;default:''"`
	ChatType            string     `gorm:"type:varchar(16);not null;default:''"`
	ChatID              string     `gorm:"type:varchar(255);not null;default:''"`
	GroupID             string     `gorm:"type:varchar(128);not null;default:''"`
	SubareaID           string     `gorm:"type:varchar(128);not null;default:''"`
	SourceKind          string     `gorm:"type:varchar(24);not null;default:''"`
	Action              string     `gorm:"type:varchar(24);not null"`
	TargetVersion       int64      `gorm:"not null;default:0"`
	RuntimeVersion      int64      `gorm:"not null;default:0"`
	ResultVersion       int64      `gorm:"not null;default:0"`
	Sequence            int64      `gorm:"not null;default:0"`
	Content             string     `gorm:"type:text;not null;default:''"`
	RuntimePayload      string     `gorm:"type:text;not null;default:''"`
	MemberTaskID        string     `gorm:"type:varchar(128);not null;default:''"`
	MemberRunID         string     `gorm:"type:varchar(128);not null;default:''"`
	NativeRevision      bool       `gorm:"not null;default:false"`
	OriginalRequestID   string     `gorm:"type:varchar(255);not null;default:''"`
	RequestDigest       string     `gorm:"type:varchar(64);not null"`
	State               string     `gorm:"type:varchar(24);not null"`
	Outcome             string     `gorm:"type:varchar(32);not null;default:''"`
	ErrorCode           string     `gorm:"type:varchar(64);not null;default:''"`
	ReceivedAt          time.Time  `gorm:"type:timestamp;not null"`
	AcceptedAt          time.Time  `gorm:"type:timestamp;not null"`
	AppliedAt           *time.Time `gorm:"type:timestamp"`
	StopAt              *time.Time `gorm:"type:timestamp"`
	QuiescentAt         *time.Time `gorm:"type:timestamp"`
	IsolationReleasedAt *time.Time `gorm:"type:timestamp"`
	CreatedAt           time.Time  `gorm:"type:timestamp"`
	UpdatedAt           time.Time  `gorm:"type:timestamp"`
}

// TableName returns the durable task control table name.
func (OctoTaskControl) TableName() string { return "octo_task_controls" }

const (
	octoTaskKindSingle    = "single"
	octoTaskKindTeam      = "team"
	octoTaskKindFixedTeam = "fixed_team"

	octoTaskStateQueued      = "queued"
	octoTaskStateRunning     = "running"
	octoTaskStateWaiting     = "waiting"
	octoTaskStatePaused      = "paused"
	octoTaskStateStopping    = "stopping"
	octoTaskStateRecoverable = "recoverable"
	octoTaskStateInterrupted = "interrupted"
	octoTaskStateStopped     = "stopped"
	octoTaskStateCompleted   = "completed"
	octoTaskStateFailed      = "failed"
	octoTaskStateCancelled   = "cancelled"

	octoActionList        = "list"
	octoActionStatus      = "status"
	octoActionStop        = "stop"
	octoActionPause       = "pause"
	octoActionResume      = "resume"
	octoActionRetry       = "retry"
	octoActionRevise      = "revise"
	octoActionSupplement  = "supplement"
	octoActionClarifyStop = "clarify_stop"

	octoStageQueued      = "queued"
	octoStageExecuting   = "executing"
	octoStagePaused      = "paused"
	octoStageStopping    = "stopping"
	octoStageInterrupted = "interrupted"
	octoStageStopped     = "stopped"
	octoStageCompleted   = "completed"
	octoStageFailed      = "failed"

	octoDeliveryNotStarted     = "not_started"
	octoDeliveryPending        = "pending"
	octoDeliveryNeedsReconcile = "needs_reconcile"
	octoDeliveryNotRequested   = "not_requested"
	octoDeliveryFrozen         = "frozen"

	octoSourceCard     = "card"
	octoSourceQuote    = "quote"
	octoSourceExplicit = "explicit"
	octoSourceUnique   = "unique"
	octoSourceList     = "list"

	octoControlAccepted  = "accepted"
	octoControlApplied   = "applied"
	octoControlRejected  = "rejected"
	octoControlQuiescent = "quiescent"
	octoControlReleased  = "released"

	octoOutcomeAccepted  = "accepted"
	octoOutcomeApplied   = "applied"
	octoOutcomeRejected  = "rejected"
	octoOutcomeDenied    = "denied"
	octoOutcomeNotFound  = "not_found"
	octoOutcomeFinished  = "finished"
	octoOutcomeStopped   = "stopped"
	octoOutcomeStale     = "stale"
	octoOutcomeAmbiguous = "ambiguous"
	octoOutcomeConflict  = "conflict"
)

var (
	errOctoTaskStorageMissing = errors.New("octo task control tables unavailable")
	errOctoTaskRefInvalid     = errors.New("invalid octo task reference")
)

type octoTaskCandidate struct {
	Ref           OctoTaskRef
	Administrator bool
}

type octoTaskControlInput struct {
	RequestMessageID string
	TaskID           string
	SourceKind       string
	Action           string
	Content          string
	ExpectedVersion  int64
	RuntimeVersion   int64
	RuntimePayload   string
	MemberTaskID     string
	MemberRunID      string
	NativeRevision   bool
	ReceivedAt       time.Time
}

type octoTaskControlDecision struct {
	Replayed                 bool
	DigestMismatch           bool
	StorageMissing           bool
	Accepted                 bool
	Outcome                  string
	State                    string
	ErrorCode                string
	TaskID                   string
	ResultVersion            int64
	AcceptedAt               time.Time
	OriginalRequestMessageID string
	TaskRef                  *OctoTaskRef
}

type octoTaskTarget struct {
	ID                 string
	SourceKind         string
	Matched            bool
	Ambiguous          bool
	BypassNatural      bool
	StorageUnavailable bool
	Administrator      bool
	Ref                *OctoTaskRef
	Candidates         []octoTaskCandidate
}

func isOctoTaskStorageMissing(err error) bool {
	if err == nil {
		return false
	}
	text := strings.ToLower(err.Error())
	table := strings.Contains(text, "octo_task_refs") || strings.Contains(text, "octo_task_controls")
	missing := strings.Contains(text, "no such table") || strings.Contains(text, "does not exist") ||
		strings.Contains(text, "undefined table") || strings.Contains(text, "42p01")
	return table && missing
}

func (b *octoExecutionBinding) octoBotID() string {
	if b == nil {
		return ""
	}
	if b.octoBot != "" {
		return b.octoBot
	}
	if len(b.msg.octoIdentity) > 0 {
		var identity struct {
			BotUID string `json:"bot_uid"`
		}
		if json.Unmarshal(b.msg.octoIdentity, &identity) == nil && identity.BotUID != "" {
			return identity.BotUID
		}
	}
	if provider, ok := b.adapter.(interface{ OctoBotID() string }); ok {
		return provider.OctoBotID()
	}
	return ""
}

func (b *octoExecutionBinding) octoIdentityGeneration() string {
	if b == nil {
		return ""
	}
	return octoOwnerGenerationKey(b.msg.octoIdentityGeneration)
}

func (b *octoExecutionBinding) octoTaskRef(taskID string, policy OctoTeamPolicy, receivedAt, now time.Time) OctoTaskRef {
	botID := b.octoBotID()
	if botID == "" {
		botID = ""
	}
	return OctoTaskRef{
		TenantID: b.tenantID, ChannelID: b.channelID, TaskID: taskID,
		Platform: string(b.msg.Platform), BotID: botID, AgentID: b.agentID,
		SessionID: b.sessionID, ChannelSessionID: b.mappingID,
		AccountID: b.accountID, ScopeID: b.scopeID,
		OwnerUserID: b.msg.UserID, OwnerDigest: b.ownerDigest(),
		IdentityGeneration: b.octoIdentityGeneration(),
		ChatType:           string(b.msg.ChatType), ChatID: b.msg.ChatID,
		GroupID: b.msg.Extra["octo_group_id"], SubareaID: b.subareaID(),
		SourceMessageID: b.msg.MessageID, ExecutionKind: octoTaskKindSingle,
		State: octoTaskStateQueued,
		Stage: octoStageQueued, DeliveryState: octoDeliveryNotStarted,
		AdminStopAllowed: policy.AllowAdminStop && policy.Mode != types.CollaborationModeOff,
		ReceivedAt:       receivedAt, AcceptedAt: now, CreatedAt: now, UpdatedAt: now,
	}
}

func (b *octoExecutionBinding) octoControlBase(requestMessageID, sourceKind, action, digest string, receivedAt, now time.Time) OctoTaskControl {
	return OctoTaskControl{
		TenantID: b.tenantID, ChannelID: b.channelID, BotID: b.octoBotID(),
		RequestMessageID: requestMessageID, Platform: string(b.msg.Platform),
		AgentID: b.agentID, SessionID: b.sessionID, ChannelSessionID: b.mappingID,
		AccountID: b.accountID, ScopeID: b.scopeID,
		ActorUserID: b.msg.UserID, ActorDigest: b.ownerDigest(),
		IdentityGeneration: b.octoIdentityGeneration(),
		ChatType:           string(b.msg.ChatType), ChatID: b.msg.ChatID,
		GroupID: b.msg.Extra["octo_group_id"], SubareaID: b.subareaID(),
		SourceKind: sourceKind, Action: action, RequestDigest: digest,
		State: octoControlAccepted, Outcome: octoOutcomeAccepted,
		ReceivedAt: receivedAt, AcceptedAt: now, CreatedAt: now, UpdatedAt: now,
	}
}

func (b *octoExecutionBinding) sameOctoTaskRoom(ref *OctoTaskRef) bool {
	if b == nil || ref == nil {
		return false
	}
	return ref.TenantID == b.tenantID && ref.ChannelID == b.channelID &&
		ref.Platform == string(b.msg.Platform) && ref.BotID == b.octoBotID() &&
		ref.AgentID == b.agentID && ref.AccountID == b.accountID &&
		ref.ScopeID == b.scopeID && ref.IdentityGeneration == b.octoIdentityGeneration() &&
		ref.ChatType == string(b.msg.ChatType) && ref.ChatID == b.msg.ChatID &&
		ref.GroupID == b.msg.Extra["octo_group_id"] && ref.SubareaID == b.subareaID()
}

func (b *octoExecutionBinding) octoTaskOwnerMatches(ref *OctoTaskRef) bool {
	return b != nil && ref != nil && ref.OwnerUserID == b.msg.UserID &&
		ref.ChannelSessionID == b.mappingID && ref.SessionID == b.sessionID &&
		ref.OwnerDigest != "" && ref.OwnerDigest == b.ownerDigest()
}

func octoAdminCanStopTask(b *octoExecutionBinding, scope *ExecutionScope, policy OctoTeamPolicy, ref *OctoTaskRef) bool {
	return b != nil && ref != nil && b.msg.ChatType == ChatTypeGroup && scope != nil &&
		scope.CanManageScope && policy.Mode != types.CollaborationModeOff &&
		policy.AllowAdminStop && ref.AdminStopAllowed
}

func (b *octoExecutionBinding) authorizeOctoTaskRef(ref *OctoTaskRef, scope *ExecutionScope, policy OctoTeamPolicy) (bool, bool) {
	if !b.sameOctoTaskRoom(ref) {
		return false, false
	}
	if b.octoTaskOwnerMatches(ref) {
		return true, false
	}
	if octoAdminCanStopTask(b, scope, policy, ref) {
		return true, true
	}
	return false, false
}

func octoTaskTerminal(state string) bool {
	switch state {
	case octoTaskStateStopped, octoTaskStateCompleted, octoTaskStateFailed, octoTaskStateCancelled:
		return true
	default:
		return false
	}
}

func (s *Service) octoControlReceivedAt(ctx context.Context, b *octoExecutionBinding, requestMessageID string) time.Time {
	now := time.Now().UTC()
	if s == nil || s.db == nil || b == nil || requestMessageID == "" {
		return now
	}
	var row struct {
		CreatedAt time.Time
	}
	if err := s.db.WithContext(ctx).Session(&gorm.Session{Logger: gormlogger.Discard}).
		Table("octo_message_inbox").Select("created_at").
		Where("tenant_id = ? AND channel_id = ? AND message_id = ?", b.tenantID, b.channelID, requestMessageID).
		Take(&row).Error; err == nil && !row.CreatedAt.IsZero() {
		return row.CreatedAt.UTC()
	}
	return now
}

func (s *Service) ensureOctoTaskRef(ctx context.Context, b *octoExecutionBinding, policy OctoTeamPolicy) (*OctoTaskRef, error) {
	if s == nil || s.db == nil || b == nil || b.msg.MessageID == "" {
		return nil, errOctoTaskRefInvalid
	}
	taskID := b.teamID()
	if !ValidTeamProgressID(taskID) {
		return nil, errOctoTaskRefInvalid
	}
	now := time.Now().UTC()
	ref := b.octoTaskRef(taskID, policy, s.octoControlReceivedAt(ctx, b, b.msg.MessageID), now)
	result := s.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&ref)
	if result.Error != nil {
		if isOctoTaskStorageMissing(result.Error) {
			return nil, errOctoTaskStorageMissing
		}
		return nil, result.Error
	}
	if result.RowsAffected == 0 {
		var existing OctoTaskRef
		err := s.db.WithContext(ctx).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
				ref.TenantID, ref.ChannelID, ref.BotID, ref.TaskID).
			Take(&existing).Error
		if err != nil {
			if isOctoTaskStorageMissing(err) {
				return nil, errOctoTaskStorageMissing
			}
			return nil, err
		}
		if existing.SourceMessageID != ref.SourceMessageID || existing.OwnerDigest != ref.OwnerDigest {
			return nil, errOctoTaskRefInvalid
		}
		return &existing, nil
	}
	return &ref, nil
}

func (s *Service) updateOctoTaskKind(ctx context.Context, b *octoExecutionBinding, taskID, kind, fixedTeamID string) error {
	if s == nil || s.db == nil || b == nil || taskID == "" {
		return nil
	}
	err := s.db.WithContext(ctx).Model(&OctoTaskRef{}).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
			b.tenantID, b.channelID, b.octoBotID(), taskID).
		Updates(map[string]any{
			"execution_kind": kind, "fixed_team_id": fixedTeamID, "updated_at": time.Now().UTC(),
		}).Error
	if isOctoTaskStorageMissing(err) {
		return nil
	}
	return err
}

func (s *Service) updateOctoTaskGroup(
	ctx context.Context,
	b *octoExecutionBinding,
	taskID, groupID string,
	planRevision int64,
) error {
	if s == nil || s.db == nil || b == nil || taskID == "" || (groupID == "" && planRevision <= 0) {
		return nil
	}
	now := s.octoTaskNow()
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		updates := map[string]any{"updated_at": now}
		if planRevision > 0 {
			updates["plan_revision"] = planRevision
		}
		if groupID != "" {
			updates["collaboration_group_id"] = gorm.Expr(
				"CASE WHEN collaboration_group_id = '' THEN ? ELSE collaboration_group_id END", groupID)
		}
		return tx.Model(&OctoTaskRef{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
				b.tenantID, b.channelID, b.octoBotID(), taskID).
			Updates(updates).Error
	})
	if isOctoTaskStorageMissing(err) {
		return nil
	}
	return err
}

func (s *Service) findOctoTaskRef(ctx context.Context, b *octoExecutionBinding, taskID string) (*OctoTaskRef, bool, error) {
	if s == nil || s.db == nil || b == nil || taskID == "" {
		return nil, false, nil
	}
	var ref OctoTaskRef
	err := s.db.WithContext(ctx).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
			b.tenantID, b.channelID, b.octoBotID(), taskID).
		Take(&ref).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, false, nil
	}
	if err != nil {
		if isOctoTaskStorageMissing(err) {
			return nil, false, errOctoTaskStorageMissing
		}
		return nil, false, err
	}
	return &ref, true, nil
}

func (s *Service) octoTaskCandidates(ctx context.Context, b *octoExecutionBinding, scope *ExecutionScope, policy OctoTeamPolicy, activeOnly bool) ([]octoTaskCandidate, bool, error) {
	if s == nil || s.db == nil || b == nil || b.msg.Platform == "" {
		return nil, false, nil
	}
	q := s.db.WithContext(ctx).Model(&OctoTaskRef{}).
		Where("tenant_id = ? AND channel_id = ? AND platform = ? AND bot_id = ?",
			b.tenantID, b.channelID, string(b.msg.Platform), b.octoBotID()).
		Where("agent_id = ? AND account_id = ? AND scope_id = ? AND identity_generation = ?",
			b.agentID, b.accountID, b.scopeID, b.octoIdentityGeneration()).
		Where("chat_type = ? AND chat_id = ? AND group_id = ? AND subarea_id = ?",
			string(b.msg.ChatType), b.msg.ChatID, b.msg.Extra["octo_group_id"], b.subareaID())
	visibility := s.db.Where("owner_user_id = ? AND owner_digest = ? AND channel_session_id = ? AND session_id = ?",
		b.msg.UserID, b.ownerDigest(), b.mappingID, b.sessionID)
	if b.msg.ChatType == ChatTypeGroup && scope != nil && scope.CanManageScope &&
		policy.Mode != types.CollaborationModeOff && policy.AllowAdminStop {
		visibility = visibility.Or("admin_stop_allowed = ?", true)
	}
	q = q.Where(visibility)
	if activeOnly {
		q = q.Where("state IN ?", []string{
			octoTaskStateQueued, octoTaskStateRunning, octoTaskStateWaiting,
			octoTaskStatePaused, octoTaskStateStopping,
			octoTaskStateRecoverable, octoTaskStateInterrupted,
		})
	}
	var rows []OctoTaskRef
	if err := q.Order("updated_at DESC, task_id ASC").Limit(64).Find(&rows).Error; err != nil {
		if isOctoTaskStorageMissing(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	out := make([]octoTaskCandidate, 0, len(rows))
	for i := range rows {
		ref := rows[i]
		if !b.sameOctoTaskRoom(&ref) {
			continue
		}
		own := b.octoTaskOwnerMatches(&ref)
		admin := !own && b.msg.ChatType == ChatTypeGroup &&
			octoAdminCanStopTask(b, scope, policy, &ref)
		if own || admin {
			out = append(out, octoTaskCandidate{Ref: ref, Administrator: admin})
		}
	}
	return out, true, nil
}

func (s *Service) findAuthorizedOctoTask(ctx context.Context, b *octoExecutionBinding, scope *ExecutionScope, policy OctoTeamPolicy, taskID string) (*OctoTaskRef, bool, bool, bool, error) {
	ref, exists, err := s.findOctoTaskRef(ctx, b, taskID)
	if err != nil {
		if errors.Is(err, errOctoTaskStorageMissing) {
			return nil, false, false, false, nil
		}
		return nil, false, false, false, err
	}
	if !exists {
		return nil, false, false, true, nil
	}
	authorized, admin := b.authorizeOctoTaskRef(ref, scope, policy)
	if !authorized {
		return nil, false, true, true, nil
	}
	return ref, admin, true, true, nil
}

func octoControlDigest(b *octoExecutionBinding, input octoTaskControlInput) string {
	raw, _ := json.Marshal([]any{
		"octo-task-control-v1", b.tenantID, b.channelID, b.octoBotID(), string(b.msg.Platform),
		b.agentID, b.accountID, b.scopeID, b.msg.UserID, b.ownerDigest(),
		b.octoIdentityGeneration(), string(b.msg.ChatType), b.msg.ChatID,
		b.msg.Extra["octo_group_id"], b.subareaID(),
		input.RequestMessageID, input.TaskID, input.Action, input.Content,
	})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func octoControlReplay(existing *OctoTaskControl, digest string) octoTaskControlDecision {
	if existing == nil {
		return octoTaskControlDecision{Outcome: octoOutcomeRejected}
	}
	if existing.RequestDigest != digest {
		return octoTaskControlDecision{
			Replayed: true, DigestMismatch: true, Outcome: octoOutcomeConflict,
			State: "conflict", ErrorCode: "request_digest_mismatch",
			TaskID: existing.TaskID,
		}
	}
	acceptedAt := existing.AcceptedAt
	if existing.Action == octoActionStop && existing.StopAt != nil {
		acceptedAt = *existing.StopAt
	}
	return octoTaskControlDecision{
		Replayed: true, Accepted: existing.Outcome == octoOutcomeAccepted ||
			existing.Outcome == octoOutcomeApplied,
		Outcome: existing.Outcome, State: existing.State, ErrorCode: existing.ErrorCode,
		TaskID: existing.TaskID, ResultVersion: existing.ResultVersion,
		AcceptedAt: acceptedAt, OriginalRequestMessageID: existing.OriginalRequestID,
	}
}

func firstOctoTaskStopTx(tx *gorm.DB, b *octoExecutionBinding, taskID string) (*OctoTaskControl, error) {
	var first OctoTaskControl
	err := tx.Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND action = ? AND sequence > 0",
		b.tenantID, b.channelID, b.octoBotID(), taskID, octoActionStop).
		Order("sequence ASC, accepted_at ASC").Take(&first).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &first, nil
}

func (s *Service) rejectOctoTaskControlTx(
	tx *gorm.DB,
	b *octoExecutionBinding,
	requestMessageID, outcome, errorCode string,
	resultVersion int64,
	now time.Time,
) error {
	return tx.Model(&OctoTaskControl{}).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND request_message_id = ?",
			b.tenantID, b.channelID, b.octoBotID(), requestMessageID).
		Updates(map[string]any{
			"state": octoControlRejected, "outcome": outcome, "error_code": errorCode,
			"result_version": resultVersion, "applied_at": gorm.Expr("COALESCE(applied_at, ?)", now),
			"quiescent_at":          gorm.Expr("COALESCE(quiescent_at, ?)", now),
			"isolation_released_at": gorm.Expr("COALESCE(isolation_released_at, ?)", now),
			"updated_at":            now,
		}).Error
}

func (s *Service) finishOctoTaskControlTx(
	tx *gorm.DB,
	b *octoExecutionBinding,
	requestMessageID string,
	action string,
	decision octoTaskControlDecision,
	now time.Time,
) error {
	updates := map[string]any{
		"state": decision.State, "outcome": decision.Outcome,
		"error_code": decision.ErrorCode, "result_version": decision.ResultVersion,
		"sequence": int64(0), "updated_at": now,
	}
	if decision.OriginalRequestMessageID != "" {
		updates["original_request_id"] = decision.OriginalRequestMessageID
	}
	if decision.Accepted {
		updates["sequence"] = decision.ResultVersion
	}
	if action == octoActionStop && (decision.Accepted || decision.OriginalRequestMessageID != "") {
		stopAt := decision.AcceptedAt
		if stopAt.IsZero() {
			stopAt = now
		}
		updates["stop_at"] = stopAt
	}
	if !decision.Accepted {
		updates["applied_at"] = gorm.Expr("COALESCE(applied_at, ?)", now)
		updates["quiescent_at"] = gorm.Expr("COALESCE(quiescent_at, ?)", now)
		updates["isolation_released_at"] = gorm.Expr("COALESCE(isolation_released_at, ?)", now)
	}
	return tx.Model(&OctoTaskControl{}).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND request_message_id = ?",
			b.tenantID, b.channelID, b.octoBotID(), requestMessageID).
		Updates(updates).Error
}

// acceptOctoTaskControl claims the exact inbound message and, for a stop or
// mutation, updates the task barrier in the same short transaction. Callers
// must invoke this before cancelling a local execution or applying an action.
func (s *Service) acceptOctoTaskControl(
	ctx context.Context,
	b *octoExecutionBinding,
	scope *ExecutionScope,
	policy OctoTeamPolicy,
	input octoTaskControlInput,
) (octoTaskControlDecision, error) {
	if s == nil || s.db == nil || b == nil || b.msg.MessageID == "" || input.RequestMessageID == "" || input.Action == "" {
		return octoTaskControlDecision{}, errOctoTaskRefInvalid
	}
	digest := octoControlDigest(b, input)
	received := input.ReceivedAt
	if received.IsZero() {
		received = s.octoControlReceivedAt(ctx, b, input.RequestMessageID)
	}
	now := s.octoTaskNow()
	taskID := strings.TrimSpace(input.TaskID)
	decision := octoTaskControlDecision{TaskID: taskID}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var existing OctoTaskControl
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND request_message_id = ?",
				b.tenantID, b.channelID, b.octoBotID(), input.RequestMessageID).
			Take(&existing).Error
		if err == nil {
			decision = octoControlReplay(&existing, digest)
			return nil
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		row := b.octoControlBase(input.RequestMessageID, input.SourceKind, input.Action, digest, received, now)
		row.TaskID = taskID
		row.TargetVersion = input.ExpectedVersion
		row.RuntimeVersion = input.RuntimeVersion
		row.Content = input.Content
		row.RuntimePayload = input.RuntimePayload
		row.MemberTaskID = input.MemberTaskID
		row.MemberRunID = input.MemberRunID
		row.NativeRevision = input.NativeRevision
		created := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
		if created.Error != nil {
			return created.Error
		}
		if created.RowsAffected == 0 {
			if err := tx.Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND request_message_id = ?",
				b.tenantID, b.channelID, b.octoBotID(), input.RequestMessageID).Take(&existing).Error; err != nil {
				return err
			}
			decision = octoControlReplay(&existing, digest)
			return nil
		}
		decision = octoTaskControlDecision{
			Accepted: true, Outcome: octoOutcomeAccepted, State: octoControlAccepted,
			TaskID: taskID, AcceptedAt: now, ResultVersion: 0,
		}
		if taskID == "" {
			return nil
		}
		var ref OctoTaskRef
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
				b.tenantID, b.channelID, b.octoBotID(), taskID).Take(&ref).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				decision.Accepted = false
				decision.Outcome = octoOutcomeNotFound
				decision.State = octoControlRejected
				decision.ErrorCode = "task_not_found"
				return s.rejectOctoTaskControlTx(tx, b, input.RequestMessageID, decision.Outcome, decision.ErrorCode, 0, now)
			}
			return err
		}
		authorized, _ := b.authorizeOctoTaskRef(&ref, scope, policy)
		if !authorized {
			decision.Accepted = false
			decision.Outcome = octoOutcomeDenied
			decision.State = octoControlRejected
			decision.ErrorCode = "task_scope_denied"
			return s.rejectOctoTaskControlTx(tx, b, input.RequestMessageID, decision.Outcome, decision.ErrorCode, 0, now)
		}
		terminal := octoTaskTerminal(ref.State)
		if input.Action == octoActionList || input.Action == octoActionStatus {
			decision.TaskRef = &ref
			decision.ResultVersion = ref.ControlVersion
			decision.Outcome = octoOutcomeAccepted
			decision.AcceptedAt = now
			return tx.Model(&OctoTaskControl{}).
				Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND request_message_id = ?",
					b.tenantID, b.channelID, b.octoBotID(), input.RequestMessageID).
				Updates(map[string]any{
					"result_version": decision.ResultVersion, "updated_at": now,
				}).Error
		}
		// A repeated stop never rewrites the first stop barrier. It returns the
		// original sequence and accepted time from the first stop control.
		if input.Action == octoActionStop {
			if ref.StopRequestedAt != nil || ref.State == octoTaskStateStopping ||
				ref.State == octoTaskStateStopped || ref.State == octoTaskStateCancelled {
				first, firstErr := firstOctoTaskStopTx(tx, b, taskID)
				if firstErr != nil {
					return firstErr
				}
				decision.Accepted = false
				decision.Outcome = octoOutcomeStopped
				decision.State = octoControlRejected
				decision.ErrorCode = "duplicate_stop"
				if first != nil {
					decision.ResultVersion = first.ResultVersion
					decision.AcceptedAt = first.AcceptedAt
					decision.OriginalRequestMessageID = first.RequestMessageID
					if first.StopAt != nil {
						decision.AcceptedAt = *first.StopAt
					}
				} else {
					decision.ResultVersion = ref.ControlVersion
					if ref.StopRequestedAt != nil {
						decision.AcceptedAt = *ref.StopRequestedAt
					}
				}
				return s.finishOctoTaskControlTx(tx, b, input.RequestMessageID, input.Action, decision, now)
			}
		}
		if ref.StopRequestedAt != nil || ref.State == octoTaskStateStopping ||
			ref.State == octoTaskStateStopped || ref.State == octoTaskStateCancelled {
			decision.Accepted = false
			decision.Outcome = octoOutcomeStopped
			decision.State = octoControlRejected
			decision.ErrorCode = "task_stop_barrier"
			decision.ResultVersion = ref.ControlVersion
			return s.rejectOctoTaskControlTx(tx, b, input.RequestMessageID, decision.Outcome, decision.ErrorCode, ref.ControlVersion, now)
		}
		if terminal {
			decision.Accepted = false
			decision.Outcome = octoOutcomeFinished
			decision.State = octoControlRejected
			decision.ErrorCode = "task_finished"
			return s.rejectOctoTaskControlTx(tx, b, input.RequestMessageID, decision.Outcome, decision.ErrorCode, ref.ControlVersion, now)
		}
		// Every mutating control compares the exact version it observed with the
		// persistent control version in this same transaction.
		if input.ExpectedVersion != ref.ControlVersion {
			decision.Accepted = false
			decision.Outcome = octoOutcomeStale
			decision.State = octoControlRejected
			decision.ErrorCode = "control_version_stale"
			decision.ResultVersion = ref.ControlVersion
			decision.TaskRef = &ref
			return s.rejectOctoTaskControlTx(tx, b, input.RequestMessageID, decision.Outcome, decision.ErrorCode, ref.ControlVersion, now)
		}
		if input.Action == octoActionRevise && ref.PlanRevision > 0 && input.RuntimeVersion > 0 &&
			ref.PlanRevision != input.RuntimeVersion {
			decision.Accepted = false
			decision.Outcome = octoOutcomeStale
			decision.State = octoControlRejected
			decision.ErrorCode = "plan_revision_stale"
			decision.ResultVersion = ref.ControlVersion
			decision.TaskRef = &ref
			return s.rejectOctoTaskControlTx(tx, b, input.RequestMessageID, decision.Outcome, decision.ErrorCode, ref.ControlVersion, now)
		}
		if ref.FreezeRequestedAt != nil && input.Action != octoActionStop && input.Action != octoActionClarifyStop {
			decision.Accepted = false
			decision.Outcome = octoOutcomeStopped
			decision.State = octoControlRejected
			decision.ErrorCode = "stop_clarification_pending"
			decision.ResultVersion = ref.ControlVersion
			return s.rejectOctoTaskControlTx(tx, b, input.RequestMessageID, decision.Outcome, decision.ErrorCode, ref.ControlVersion, now)
		}
		if input.Action == octoActionClarifyStop && ref.FreezeRequestedAt != nil {
			decision.Accepted = false
			decision.Outcome = octoOutcomeStopped
			decision.State = octoControlRejected
			decision.ErrorCode = "stop_clarification_pending"
			decision.ResultVersion = ref.ControlVersion
			return s.rejectOctoTaskControlTx(tx, b, input.RequestMessageID, decision.Outcome, decision.ErrorCode, ref.ControlVersion, now)
		}
		oldVersion := ref.ControlVersion
		ref.ControlVersion++
		ref.UpdatedAt = now
		decision.ResultVersion = ref.ControlVersion
		decision.TaskRef = &ref
		updates := map[string]any{
			"control_version": ref.ControlVersion, "updated_at": now,
		}
		if input.Action == octoActionStop {
			ref.StopRequestedAt = &now
			ref.State = octoTaskStateStopping
			ref.Stage = octoStageStopping
			ref.BlockedReason = ""
			updates["stop_requested_at"] = now
			updates["state"] = ref.State
			updates["stage"] = ref.Stage
			updates["blocked_reason"] = ""
		} else if input.Action == octoActionClarifyStop {
			ref.FreezeRequestedAt = &now
			ref.State = octoTaskStatePaused
			ref.Stage = octoStagePaused
			ref.BlockedReason = "stop_clarification"
			ref.DeliveryState = octoDeliveryFrozen
			updates["freeze_requested_at"] = now
			updates["state"] = ref.State
			updates["stage"] = ref.Stage
			updates["blocked_reason"] = ref.BlockedReason
			updates["delivery_state"] = ref.DeliveryState
		}
		updated := tx.Model(&OctoTaskRef{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND control_version = ?",
				b.tenantID, b.channelID, b.octoBotID(), taskID, oldVersion).
			Updates(updates)
		if updated.Error != nil {
			return updated.Error
		}
		if updated.RowsAffected != 1 {
			decision.Accepted = false
			decision.Outcome = octoOutcomeStale
			decision.State = octoControlRejected
			decision.ErrorCode = "control_version_stale"
			decision.ResultVersion = oldVersion
			return s.rejectOctoTaskControlTx(tx, b, input.RequestMessageID, decision.Outcome, decision.ErrorCode, oldVersion, now)
		}
		decision.Accepted = true
		decision.Outcome = octoOutcomeAccepted
		decision.State = octoControlAccepted
		return s.finishOctoTaskControlTx(tx, b, input.RequestMessageID, input.Action, decision, now)
	})
	if err != nil {
		if isOctoTaskStorageMissing(err) {
			decision.StorageMissing = true
			return decision, nil
		}
		return decision, err
	}
	return decision, nil
}

func (s *Service) completeOctoTaskControl(
	ctx context.Context,
	b *octoExecutionBinding,
	requestMessageID, action, state, outcome string,
	resultVersion int64,
	errorCode string,
) {
	if s == nil || s.db == nil || b == nil || requestMessageID == "" {
		return
	}
	now := s.octoTaskNow()
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row OctoTaskControl
		if err := tx.Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND request_message_id = ?",
			b.tenantID, b.channelID, b.octoBotID(), requestMessageID).Take(&row).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) || isOctoTaskStorageMissing(err) {
				return nil
			}
			return err
		}
		if row.State == octoControlReleased && state != octoControlRejected {
			return nil
		}
		updates := map[string]any{
			"state": state, "outcome": outcome, "result_version": resultVersion,
			"error_code": errorCode, "updated_at": now,
		}
		if state == octoControlApplied || state == octoControlRejected || outcome == octoOutcomeConflict {
			updates["applied_at"] = gorm.Expr("COALESCE(applied_at, ?)", now)
		}
		if action == octoActionList || action == octoActionStatus || state == octoControlRejected || outcome == octoOutcomeConflict {
			updates["quiescent_at"] = gorm.Expr("COALESCE(quiescent_at, ?)", now)
			updates["isolation_released_at"] = gorm.Expr("COALESCE(isolation_released_at, ?)", now)
		}
		if err := tx.Model(&OctoTaskControl{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND request_message_id = ?",
				b.tenantID, b.channelID, b.octoBotID(), requestMessageID).
			Updates(updates).Error; err != nil {
			return err
		}
		if row.TaskID == "" || resultVersion <= 0 || action == octoActionList || action == octoActionStatus {
			return nil
		}
		if state != octoControlApplied && state != octoControlReleased {
			return nil
		}
		return tx.Model(&OctoTaskRef{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND applied_control_version < ?",
				b.tenantID, b.channelID, b.octoBotID(), row.TaskID, resultVersion).
			Updates(map[string]any{"applied_control_version": resultVersion, "updated_at": now}).Error
	})
	if err != nil && !isOctoTaskStorageMissing(err) {
		_ = err // Runtime result remains authoritative after durable acceptance.
	}
}

func octoTaskStatusText(ref *OctoTaskRef) string {
	if ref == nil {
		return noRun
	}
	state := ""
	switch ref.State {
	case octoTaskStateQueued:
		state = "当前任务正在排队。"
	case octoTaskStateRunning:
		state = "当前任务正在执行。"
	case octoTaskStateWaiting:
		state = "当前任务正在等待。"
	case octoTaskStatePaused:
		if ref.BlockedReason == "stop_clarification" {
			state = "已冻结新增操作和外发，请确认暂停还是停止。"
		} else {
			state = "当前任务已暂停。"
		}
	case octoTaskStateRecoverable:
		state = "任务等待恢复。"
	case octoTaskStateInterrupted:
		state = "任务执行中断，等待从安全步骤恢复。"
	case octoTaskStateStopping:
		state = "任务正在停止，等待执行端确认。"
	case octoTaskStateStopped:
		state = "任务已停止。"
	case octoTaskStateCompleted:
		state = "任务已完成。"
	case octoTaskStateFailed:
		state = "任务执行失败。"
	case octoTaskStateCancelled:
		state = "任务已取消。"
	default:
		state = "任务状态待核实。"
	}
	switch ref.DeliveryState {
	case octoDeliveryNeedsReconcile:
		state += " 交付待核。"
	case octoDeliveryFrozen:
		state += " 交付已冻结。"
	}
	return "任务 " + ref.TaskID + " · " + state
}

func octoTaskCandidateLabel(ref *OctoTaskRef) string {
	switch ref.State {
	case octoTaskStateQueued:
		return "排队中"
	case octoTaskStateRunning:
		return "运行中"
	case octoTaskStateWaiting:
		return "等待中"
	case octoTaskStatePaused:
		return "已暂停"
	case octoTaskStateStopping:
		return "停止中"
	case octoTaskStateRecoverable:
		return "等待恢复"
	case octoTaskStateInterrupted:
		return "执行中断"
	default:
		return "处理中"
	}
}

func octoTaskAmbiguousReply(candidates []octoTaskCandidate) string {
	if len(candidates) == 0 {
		return manyRuns
	}
	rows := make([]string, 0, len(candidates))
	adminOnly := len(candidates) > 0
	for _, item := range candidates {
		label := octoTaskCandidateLabel(&item.Ref)
		if item.Administrator {
			label += " · 组内成员任务"
		} else {
			adminOnly = false
		}
		rows = append(rows, item.Ref.TaskID+" · "+label)
	}
	header := "有多个任务，未执行操作。"
	if adminOnly {
		header = "未指定任务号。管理员停止组内成员任务时必须指定任务号，未执行操作。"
	}
	return header + "请发送 /tasks 选择：\n" + strings.Join(rows, "\n") +
		"\n查看 /status 任务号，停止 /stop 任务号"
}

func octoTaskCommandAction(c octoTeamCommand) (string, bool) {
	switch c.action {
	case teamList:
		return octoActionList, true
	case teamDetails:
		return octoActionStatus, true
	case teamStop:
		return octoActionStop, true
	case "pause":
		return octoActionPause, true
	case "resume":
		return octoActionResume, true
	case "retry":
		return octoActionRetry, true
	case teamRevise:
		return octoActionRevise, true
	case teamAdd:
		return octoActionSupplement, true
	case octoActionClarifyStop:
		return octoActionClarifyStop, true
	default:
		return "", false
	}
}

func octoCommandExpectedVersion(ref *OctoTaskRef) int64 {
	if ref != nil {
		return ref.ControlVersion
	}
	return 0
}

type octoCommandRuntimeTarget struct {
	Version      int64
	MemberTaskID string
	MemberRunID  string
	Payload      string
	Reply        string
	Ready        bool
}

func (s *Service) octoCommandRuntimeFor(
	t *octoTeamTurn,
	c octoTeamCommand,
	b *octoExecutionBinding,
) octoCommandRuntimeTarget {
	if t == nil {
		return octoCommandRuntimeTarget{Ready: true}
	}
	t.mu.Lock()
	state := t.status
	revising, sending, stopping := t.revising, t.sending, t.stopping
	control := t.control
	t.mu.Unlock()
	switch c.action {
	case teamRevise:
		if revising || sending || stopping || control.Revise == nil || state.GroupID == "" || state.GroupID != t.assistantID {
			return octoCommandRuntimeTarget{Version: state.PlanRevision}
		}
		prepared, reply, ok := prepareRevisionCommand(c, t.id, state, b.msg.MessageID)
		if !ok {
			return octoCommandRuntimeTarget{Version: state.PlanRevision}
		}
		raw, _ := json.Marshal(prepared)
		return octoCommandRuntimeTarget{Version: prepared.Expected, Payload: string(raw), Reply: reply, Ready: true}
	case "pause", "resume", "retry":
		if control.ControlWithRequestID == nil && control.Control == nil {
			return octoCommandRuntimeTarget{Version: state.PlanRevision}
		}
		for _, task := range state.Tasks {
			if task.ID != "" && task.RunID != "" && task.ControlAction == c.action &&
				memberSelector(t.id, task) == c.content {
				return octoCommandRuntimeTarget{
					Version: task.ControlVersion, MemberTaskID: task.ID, MemberRunID: task.RunID,
					Ready: true,
				}
			}
		}
		return octoCommandRuntimeTarget{Version: state.PlanRevision}
	case teamAdd:
		return octoCommandRuntimeTarget{Version: state.PlanRevision, Ready: control.Supplement != nil}
	}
	return octoCommandRuntimeTarget{Version: state.PlanRevision, Ready: true}
}

func octoControlReplyForDecision(c octoTeamCommand, decision octoTaskControlDecision) string {
	if c.fromCard {
		return ""
	}
	if decision.DigestMismatch || decision.Outcome == octoOutcomeConflict {
		return "该消息已用于其他操作，未重复执行。"
	}
	if decision.Replayed && c.action == teamStop {
		return "任务正在结束，未重复停止。"
	}
	switch decision.Outcome {
	case octoOutcomeFinished:
		return "任务已结束，未重复执行。"
	case octoOutcomeStopped:
		if decision.ErrorCode == "duplicate_stop" {
			return "任务正在结束，未重复停止。"
		}
		if decision.ErrorCode == "stop_clarification_pending" {
			return "已收到模糊停止表达，请先明确暂停还是停止。"
		}
		return "任务正在停止或已停止，不再接收新的修改。"
	case octoOutcomeStale:
		return "任务版本已变化，请刷新后重试，未执行操作。"
	case octoOutcomeDenied, octoOutcomeNotFound:
		return teamUnavailable
	}
	if decision.Replayed && decision.Accepted {
		return "该请求已受理，未重复执行。"
	}
	return teamUnavailable
}

func octoCommandReplyRejected(reply string) bool {
	return reply == teamUnavailable || reply == "" ||
		strings.Contains(reply, "指令已失效") ||
		strings.Contains(reply, "未能确认") ||
		strings.Contains(reply, "尚未修改") ||
		strings.Contains(reply, "未修改任务") ||
		strings.Contains(reply, "暂时无法") ||
		strings.Contains(reply, "任务已结束")
}

func (s *Service) octoTaskTargetForCommand(
	ctx context.Context,
	c octoTeamCommand,
	b *octoExecutionBinding,
	scope *ExecutionScope,
	policy OctoTeamPolicy,
) (octoTaskTarget, error) {
	target := octoTaskTarget{}
	if c.fromCard {
		target.SourceKind = octoSourceCard
	}
	resolveExplicit := func(id, source string) (octoTaskTarget, error) {
		resolved := target
		resolved.SourceKind = source
		ref, admin, exists, available, err := s.findAuthorizedOctoTask(ctx, b, scope, policy, id)
		if err != nil {
			return resolved, err
		}
		if !available {
			resolved.ID, resolved.Matched, resolved.StorageUnavailable = id, true, true
			return resolved, nil
		}
		if exists && ref != nil {
			resolved.ID, resolved.Matched, resolved.Ref, resolved.Administrator = id, true, ref, admin
			return resolved, nil
		}
		if exists && ref == nil {
			// The task exists in the durable index but is outside this actor's
			// room, owner or admin boundary. Do not fall back to another lookup.
			return resolved, nil
		}
		// No durable reference: preserve the legacy live/Redis path. Its own
		// room and owner checks still apply before any mutation.
		resolved.ID, resolved.Matched = id, true
		return resolved, nil
	}
	// A receiver-validated card is the strongest trusted target.
	if c.fromCard {
		if c.id == "" {
			return target, nil
		}
		return resolveExplicit(c.id, octoSourceCard)
	}
	// Trusted quote is next and outranks a typed number. A quote that cannot
	// be authoritatively resolved is never replaced by a guess.
	if b.msg.Quote != nil {
		id, _ := b.quotedTaskID(c)
		if id == "" {
			id, _ = s.durableQuotedTaskID(ctx, b, b.msg.Quote, scope, policy)
		}
		if id == "" {
			return target, nil
		}
		if c.id != "" && c.id != id {
			return target, nil
		}
		return resolveExplicit(id, octoSourceQuote)
	}
	if c.id != "" {
		return resolveExplicit(c.id, octoSourceExplicit)
	}
	// Then the actor's unique active task in the exact room.
	if c.action == teamDetails || c.action == teamStop || c.natural || c.action == octoActionClarifyStop {
		candidates, available, err := s.octoTaskCandidates(ctx, b, scope, policy, true)
		if err != nil {
			return target, err
		}
		if available {
			own := make([]octoTaskCandidate, 0, len(candidates))
			for _, candidate := range candidates {
				if !candidate.Administrator {
					own = append(own, candidate)
				}
			}
			if c.nativeSlash && (c.action == teamDetails || c.action == teamStop) &&
				s.ambiguousNativeRun(ctx, b, len(own)) {
				target.Ambiguous, target.Candidates, target.SourceKind = true, own, octoSourceUnique
				return target, nil
			}
			switch len(own) {
			case 0:
				if len(candidates) > 0 {
					// An administrator may see another member's task, but an
					// unaddressed stop can only select the caller's own unique task.
					target.Ambiguous, target.Candidates, target.SourceKind = true, candidates, octoSourceUnique
					return target, nil
				}
				if c.nativeSlash && (c.action == teamDetails || c.action == teamStop) {
					target.Matched, target.SourceKind = true, octoSourceUnique
				} else if c.natural {
					target.BypassNatural = true
				} else {
					target.Matched = true
				}
			case 1:
				candidate := own[0]
				target.ID, target.Matched, target.Ref, target.Administrator = candidate.Ref.TaskID, true, &candidate.Ref, candidate.Administrator
				target.SourceKind = octoSourceUnique
			default:
				target.Ambiguous, target.Candidates, target.SourceKind = true, own, octoSourceUnique
			}
			return target, nil
		}
	}
	// Legacy path for databases/tests without the new tables.
	if c.nativeSlash && (c.action == teamList || c.action == teamDetails || c.action == teamStop) {
		target.Matched, target.SourceKind, target.StorageUnavailable = true, octoSourceUnique, true
		return target, nil
	}
	if c.action == teamStop || c.action == teamDetails {
		target.Matched = true
		return target, nil
	}
	return target, nil
}

// quotedTaskID preserves the established native task ID derivation for quotes
// of the owner's original question or a live progress card. It is a selector,
// never authority; the durable lookup and existing room checks decide access.
func (b *octoExecutionBinding) quotedTaskID(c octoTeamCommand) (string, bool) {
	q := b.msg.Quote
	if q == nil || c.action == teamList {
		return c.id, true
	}
	if c.nativeSlash {
		id, matched := b.quotedTeamID(c)
		if !matched {
			return "", false
		}
		if id != "" {
			return id, c.id == "" || c.id == id
		}
	}
	// Natural-language and button replies still resolve only an authenticated
	// original message or a live card binding. The durable fallback handles a
	// card after restart.
	if resolver, ok := b.adapter.(interface{ ActiveProgressInput(string) string }); ok {
		if source := resolver.ActiveProgressInput(q.MessageID); source != "" {
			id := b.teamIDForInput(source)
			return id, c.id == "" || c.id == id
		}
	}
	if q.SenderID == b.msg.UserID && !q.IsBotMessage &&
		len(q.MessageID) <= 20 && strings.Trim(q.MessageID, "0123456789") == "" {
		if i := strings.LastIndexByte(b.msg.MessageID, ':'); i > 0 {
			id := b.teamIDForInput(b.msg.MessageID[:i+1] + q.MessageID)
			return id, c.id == "" || c.id == id
		}
	}
	return "", false
}

func (s *Service) durableQuotedTaskID(
	ctx context.Context,
	b *octoExecutionBinding,
	quote *QuotedMessage,
	scope *ExecutionScope,
	policy OctoTeamPolicy,
) (string, bool) {
	if quote == nil || quote.MessageID == "" || s == nil || s.db == nil || b == nil {
		return "", false
	}
	if quote.SenderID == b.msg.UserID && !quote.IsBotMessage &&
		len(quote.MessageID) <= 20 && strings.Trim(quote.MessageID, "0123456789") == "" {
		if i := strings.LastIndexByte(b.msg.MessageID, ':'); i > 0 {
			source := b.msg.MessageID[:i+1] + quote.MessageID
			id := b.teamIDForInput(source)
			if _, _, exists, available, err := s.findAuthorizedOctoTask(ctx, b, scope, policy, id); err == nil && available && exists {
				return id, true
			}
		}
	}
	// The live progress-card registry maps a card ID back to its original
	// inbox row. A restart falls back to the bounded durable candidates below.
	if resolver, ok := b.adapter.(interface{ ActiveProgressInput(string) string }); ok {
		if source := resolver.ActiveProgressInput(quote.MessageID); source != "" {
			id := b.teamIDForInput(source)
			if _, _, exists, available, err := s.findAuthorizedOctoTask(ctx, b, scope, policy, id); err == nil && available && exists {
				return id, true
			}
		}
	}
	candidates, available, err := s.octoTaskCandidates(ctx, b, scope, policy, false)
	if err != nil || !available {
		return "", false
	}
	for _, candidate := range candidates {
		if candidate.Ref.ProgressMessageID != "" && candidate.Ref.ProgressMessageID == quote.MessageID {
			return candidate.Ref.TaskID, true
		}
		var row struct {
			Input string
		}
		if err := s.db.WithContext(ctx).Table("octo_message_inbox").Select("input").
			Where("tenant_id = ? AND channel_id = ? AND message_id = ?",
				candidate.Ref.TenantID, candidate.Ref.ChannelID, candidate.Ref.SourceMessageID).
			Take(&row).Error; err != nil {
			continue
		}
		var original IncomingMessage
		if json.Unmarshal([]byte(row.Input), &original) != nil {
			continue
		}
		if original.Extra["octo_progress_message_id"] == quote.MessageID {
			return candidate.Ref.TaskID, true
		}
	}
	return "", false
}
