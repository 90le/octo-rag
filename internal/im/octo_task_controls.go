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
	TenantID             uint64     `gorm:"primaryKey"`
	ChannelID            string     `gorm:"primaryKey;type:varchar(36)"`
	TaskID               string     `gorm:"primaryKey;type:varchar(32)"`
	Platform             string     `gorm:"type:varchar(20);not null;default:'octo'"`
	BotID                string     `gorm:"type:varchar(128);not null;default:''"`
	AgentID              string     `gorm:"type:varchar(64);not null;default:''"`
	SessionID            string     `gorm:"type:varchar(128);not null;default:''"`
	ChannelSessionID     string     `gorm:"type:varchar(64);not null;default:''"`
	AccountID            string     `gorm:"type:varchar(128);not null;default:''"`
	ScopeID              string     `gorm:"type:varchar(255);not null;default:''"`
	OwnerUserID          string     `gorm:"type:varchar(255);not null;default:''"`
	OwnerDigest          string     `gorm:"type:varchar(64);not null;default:''"`
	IdentityGeneration   string     `gorm:"type:varchar(128);not null;default:''"`
	ChatType             string     `gorm:"type:varchar(16);not null;default:''"`
	ChatID               string     `gorm:"type:varchar(255);not null;default:''"`
	GroupID              string     `gorm:"type:varchar(128);not null;default:''"`
	SubareaID            string     `gorm:"type:varchar(128);not null;default:''"`
	SourceMessageID      string     `gorm:"type:varchar(255);not null"`
	AssistantMessageID   string     `gorm:"type:varchar(128);not null;default:''"`
	ProgressMessageID    string     `gorm:"type:varchar(128);not null;default:''"`
	ExecutionKind        string     `gorm:"type:varchar(16);not null;default:'single'"`
	CollaborationGroupID string     `gorm:"type:varchar(64);not null;default:''"`
	FixedTeamID          string     `gorm:"type:varchar(64);not null;default:''"`
	State                string     `gorm:"type:varchar(24);not null;default:'queued'"`
	ControlVersion       int64      `gorm:"not null;default:0"`
	AdminStopAllowed     bool       `gorm:"not null;default:false"`
	StopRequestedAt      *time.Time `gorm:"type:timestamp"`
	ReceivedAt           time.Time  `gorm:"type:timestamp;not null"`
	AcceptedAt           time.Time  `gorm:"type:timestamp;not null"`
	QuiescentAt          *time.Time `gorm:"type:timestamp"`
	IsolationReleasedAt  *time.Time `gorm:"type:timestamp"`
	CreatedAt            time.Time  `gorm:"type:timestamp"`
	UpdatedAt            time.Time  `gorm:"type:timestamp"`
}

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
	ResultVersion       int64      `gorm:"not null;default:0"`
	RequestDigest       string     `gorm:"type:varchar(64);not null"`
	State               string     `gorm:"type:varchar(24);not null"`
	Outcome             string     `gorm:"type:varchar(32);not null;default:''"`
	ErrorCode           string     `gorm:"type:varchar(64);not null;default:''"`
	ReceivedAt          time.Time  `gorm:"type:timestamp;not null"`
	AcceptedAt          time.Time  `gorm:"type:timestamp;not null"`
	QuiescentAt         *time.Time `gorm:"type:timestamp"`
	IsolationReleasedAt *time.Time `gorm:"type:timestamp"`
	CreatedAt           time.Time  `gorm:"type:timestamp"`
	UpdatedAt           time.Time  `gorm:"type:timestamp"`
}

func (OctoTaskControl) TableName() string { return "octo_task_controls" }

const (
	octoTaskKindSingle    = "single"
	octoTaskKindTeam      = "team"
	octoTaskKindFixedTeam = "fixed_team"

	octoTaskStateQueued    = "queued"
	octoTaskStateRunning   = "running"
	octoTaskStateWaiting   = "waiting"
	octoTaskStatePaused    = "paused"
	octoTaskStateStopping  = "stopping"
	octoTaskStateStopped   = "stopped"
	octoTaskStateCompleted = "completed"
	octoTaskStateFailed    = "failed"
	octoTaskStateCancelled = "cancelled"

	octoActionList       = "list"
	octoActionStatus     = "status"
	octoActionStop       = "stop"
	octoActionPause      = "pause"
	octoActionResume     = "resume"
	octoActionRetry      = "retry"
	octoActionRevise     = "revise"
	octoActionSupplement = "supplement"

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
	ReceivedAt       time.Time
}

type octoTaskControlDecision struct {
	Replayed       bool
	DigestMismatch bool
	StorageMissing bool
	Accepted       bool
	Outcome        string
	State          string
	ErrorCode      string
	TaskID         string
	ResultVersion  int64
	AcceptedAt     time.Time
	TaskRef        *OctoTaskRef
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
		State:            octoTaskStateQueued,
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

func octoTaskActive(state string) bool {
	switch state {
	case octoTaskStateQueued, octoTaskStateRunning, octoTaskStateWaiting, octoTaskStatePaused, octoTaskStateStopping:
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

func (s *Service) updateOctoTaskGroup(ctx context.Context, b *octoExecutionBinding, taskID, groupID string) error {
	if s == nil || s.db == nil || b == nil || taskID == "" || groupID == "" {
		return nil
	}
	err := s.db.WithContext(ctx).Model(&OctoTaskRef{}).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND collaboration_group_id = ''",
			b.tenantID, b.channelID, b.octoBotID(), taskID).
		Updates(map[string]any{"collaboration_group_id": groupID, "updated_at": time.Now().UTC()}).Error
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
	if activeOnly {
		q = q.Where("state IN ?", []string{
			octoTaskStateQueued, octoTaskStateRunning, octoTaskStateWaiting,
			octoTaskStatePaused, octoTaskStateStopping,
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
	return octoTaskControlDecision{
		Replayed: true, Accepted: existing.Outcome == octoOutcomeAccepted ||
			existing.Outcome == octoOutcomeApplied,
		Outcome: existing.Outcome, State: existing.State, ErrorCode: existing.ErrorCode,
		TaskID: existing.TaskID, ResultVersion: existing.ResultVersion,
		AcceptedAt: existing.AcceptedAt,
	}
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
	now := time.Now().UTC()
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
			TaskID: taskID, AcceptedAt: now,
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
				return tx.Model(&OctoTaskControl{}).
					Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND request_message_id = ?",
						b.tenantID, b.channelID, b.octoBotID(), input.RequestMessageID).
					Updates(map[string]any{
						"state": decision.State, "outcome": decision.Outcome,
						"error_code": decision.ErrorCode, "updated_at": now,
					}).Error
			}
			return err
		}
		authorized, _ := b.authorizeOctoTaskRef(&ref, scope, policy)
		if !authorized {
			decision.Accepted = false
			decision.Outcome = octoOutcomeDenied
			decision.State = octoControlRejected
			decision.ErrorCode = "task_scope_denied"
			return tx.Model(&OctoTaskControl{}).
				Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND request_message_id = ?",
					b.tenantID, b.channelID, b.octoBotID(), input.RequestMessageID).
				Updates(map[string]any{
					"state": decision.State, "outcome": decision.Outcome,
					"error_code": decision.ErrorCode, "updated_at": now,
				}).Error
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
		if input.Action == octoActionStop {
			if terminal {
				decision.Accepted = false
				decision.Outcome = octoOutcomeFinished
				decision.State = octoControlRejected
				decision.ErrorCode = "task_finished"
			} else {
				ref.ControlVersion++
				ref.StopRequestedAt = &now
				ref.State = octoTaskStateStopping
				ref.UpdatedAt = now
				decision.ResultVersion = ref.ControlVersion
				decision.TaskRef = &ref
				if err := tx.Model(&OctoTaskRef{}).
					Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
						b.tenantID, b.channelID, b.octoBotID(), taskID).
					Updates(map[string]any{
						"control_version": ref.ControlVersion, "stop_requested_at": now,
						"state": ref.State, "updated_at": now,
					}).Error; err != nil {
					return err
				}
			}
		} else if ref.StopRequestedAt != nil || ref.State == octoTaskStateStopping || terminal {
			decision.Accepted = false
			if terminal && ref.StopRequestedAt == nil {
				decision.Outcome = octoOutcomeFinished
				decision.ErrorCode = "task_finished"
			} else {
				decision.Outcome = octoOutcomeStopped
				decision.ErrorCode = "task_stop_barrier"
			}
			decision.State = octoControlRejected
		} else {
			ref.ControlVersion++
			ref.UpdatedAt = now
			decision.ResultVersion = ref.ControlVersion
			decision.TaskRef = &ref
			if err := tx.Model(&OctoTaskRef{}).
				Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
					b.tenantID, b.channelID, b.octoBotID(), taskID).
				Updates(map[string]any{
					"control_version": ref.ControlVersion, "updated_at": now,
				}).Error; err != nil {
				return err
			}
		}
		if !decision.Accepted {
			decision.State = octoControlRejected
		}
		if decision.Accepted {
			decision.Outcome = octoOutcomeAccepted
			decision.State = octoControlAccepted
		}
		return tx.Model(&OctoTaskControl{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND request_message_id = ?",
				b.tenantID, b.channelID, b.octoBotID(), input.RequestMessageID).
			Updates(map[string]any{
				"state": decision.State, "outcome": decision.Outcome,
				"error_code": decision.ErrorCode, "result_version": decision.ResultVersion,
				"updated_at": now,
			}).Error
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
	now := time.Now().UTC()
	updates := map[string]any{
		"state": state, "outcome": outcome, "result_version": resultVersion,
		"error_code": errorCode, "updated_at": now,
	}
	if action == octoActionList || action == octoActionStatus || state == octoControlRejected || outcome == octoOutcomeConflict {
		updates["quiescent_at"] = now
		updates["isolation_released_at"] = now
	}
	err := s.db.WithContext(ctx).Model(&OctoTaskControl{}).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND request_message_id = ?",
			b.tenantID, b.channelID, b.octoBotID(), requestMessageID).
		Updates(updates).Error
	_ = err // Observability only; control acceptance is already durable.
}

func (s *Service) beginOctoTaskExecution(ctx context.Context, b *octoExecutionBinding) (bool, bool) {
	if s == nil || s.db == nil || b == nil {
		return true, false
	}
	run, stopped := true, false
	now := time.Now().UTC()
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ref OctoTaskRef
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
				b.tenantID, b.channelID, b.octoBotID(), b.teamID()).Take(&ref).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if ref.StopRequestedAt != nil || ref.State == octoTaskStateStopping || ref.State == octoTaskStateStopped || ref.State == octoTaskStateCancelled {
			run, stopped = false, true
			updates := map[string]any{
				"state": octoTaskStateStopped, "updated_at": now,
			}
			if ref.QuiescentAt == nil {
				updates["quiescent_at"] = now
			}
			if ref.IsolationReleasedAt == nil {
				updates["isolation_released_at"] = now
			}
			if err := tx.Model(&OctoTaskRef{}).
				Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
					b.tenantID, b.channelID, b.octoBotID(), b.teamID()).Updates(updates).Error; err != nil {
				return err
			}
			return tx.Model(&OctoTaskControl{}).
				Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND quiescent_at IS NULL",
					b.tenantID, b.channelID, b.octoBotID(), b.teamID()).
				Updates(map[string]any{
					"quiescent_at": now, "isolation_released_at": now,
					"state": octoControlReleased, "updated_at": now,
				}).Error
		}
		if octoTaskTerminal(ref.State) {
			run = false
			return nil
		}
		return tx.Model(&OctoTaskRef{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
				b.tenantID, b.channelID, b.octoBotID(), b.teamID()).
			Updates(map[string]any{"state": octoTaskStateRunning, "updated_at": now}).Error
	})
	if err != nil {
		if isOctoTaskStorageMissing(err) {
			return true, false
		}
		return true, false
	}
	return run, stopped
}

func (s *Service) octoTaskStopRequested(ctx context.Context, b *octoExecutionBinding) bool {
	stopped, _ := s.octoTaskStopState(ctx, b)
	return stopped
}

func (s *Service) octoTaskStopState(ctx context.Context, b *octoExecutionBinding) (bool, bool) {
	if s == nil || s.db == nil || b == nil {
		return false, true
	}
	var ref struct {
		StopRequestedAt *time.Time
	}
	err := s.db.WithContext(ctx).Model(&OctoTaskRef{}).
		Select("stop_requested_at").
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
			b.tenantID, b.channelID, b.octoBotID(), b.teamID()).
		Take(&ref).Error
	if err != nil {
		if isOctoTaskStorageMissing(err) {
			return false, false
		}
		return false, true
	}
	return ref.StopRequestedAt != nil, true
}

func (s *Service) watchOctoTaskStop(ctx context.Context, req *qaRequest) {
	if s == nil || req == nil || req.octoBinding == nil || req.cancel == nil {
		return
	}
	stopped, available := s.octoTaskStopState(ctx, req.octoBinding)
	if stopped {
		req.cancel()
		return
	}
	if !available {
		return
	}
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			check, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			stopped, available := s.octoTaskStopState(check, req.octoBinding)
			cancel()
			if stopped {
				req.cancel()
				return
			}
			if !available {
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
	now := time.Now().UTC()
	state := octoTaskStateForProcessing(result)
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var ref OctoTaskRef
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
				b.tenantID, b.channelID, b.octoBotID(), taskID).Take(&ref).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if ref.StopRequestedAt != nil {
			state = octoTaskStateStopped
		}
		if octoTaskTerminal(ref.State) && ref.State != octoTaskStateStopping {
			state = ref.State
		}
		updates := map[string]any{"state": state, "updated_at": now}
		if ref.QuiescentAt == nil {
			updates["quiescent_at"] = now
		}
		if err := tx.Model(&OctoTaskRef{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
				b.tenantID, b.channelID, b.octoBotID(), taskID).Updates(updates).Error; err != nil {
			return err
		}
		return tx.Model(&OctoTaskControl{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND quiescent_at IS NULL",
				b.tenantID, b.channelID, b.octoBotID(), taskID).
			Updates(map[string]any{"quiescent_at": now, "updated_at": now}).Error
	})
	if err != nil && !isOctoTaskStorageMissing(err) {
		// The runtime result remains authoritative; timeline completion is best effort.
		_ = err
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
	now := time.Now().UTC()
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&OctoTaskRef{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND isolation_released_at IS NULL",
				b.tenantID, b.channelID, b.octoBotID(), taskID).
			Updates(map[string]any{"isolation_released_at": now, "updated_at": now}).Error; err != nil {
			return err
		}
		return tx.Model(&OctoTaskControl{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND quiescent_at IS NOT NULL AND isolation_released_at IS NULL",
				b.tenantID, b.channelID, b.octoBotID(), taskID).
			Updates(map[string]any{
				"isolation_released_at": now, "state": octoControlReleased, "updated_at": now,
			}).Error
	})
	if err != nil && !isOctoTaskStorageMissing(err) {
		_ = err
	}
}

func (s *Service) finishQueuedOctoStop(ctx context.Context, b *octoExecutionBinding, taskID string) {
	if b == nil {
		return
	}
	s.finishOctoTaskRefFor(ctx, b, taskID, ProcessingStopped)
	s.markOctoTaskIsolationReleasedFor(ctx, b, taskID)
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
		state = "当前任务已暂停。"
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
	default:
		return "处理中"
	}
}

func octoTaskAmbiguousReply(candidates []octoTaskCandidate) string {
	if len(candidates) == 0 {
		return manyRuns
	}
	rows := make([]string, 0, len(candidates))
	for _, item := range candidates {
		label := octoTaskCandidateLabel(&item.Ref)
		if item.Administrator {
			label += " · 组内成员任务"
		}
		rows = append(rows, item.Ref.TaskID+" · "+label)
	}
	return "有多个任务，未执行操作。请发送 /tasks 选择：\n" + strings.Join(rows, "\n") +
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
	default:
		return "", false
	}
}

func octoCommandTargetVersion(ref *OctoTaskRef, t *octoTeamTurn, c octoTeamCommand) int64 {
	if t != nil {
		t.mu.Lock()
		defer t.mu.Unlock()
		if c.action == teamRevise && t.status.PlanRevision > 0 {
			return t.status.PlanRevision
		}
		if c.action == "pause" || c.action == "resume" || c.action == "retry" {
			for _, task := range t.status.Tasks {
				if task.ID != "" && task.RunID != "" && task.ControlAction == c.action &&
					memberSelector(t.id, task) == c.content {
					return task.ControlVersion
				}
			}
		}
		if t.status.PlanRevision > 0 {
			return t.status.PlanRevision
		}
	}
	if ref != nil {
		return ref.ControlVersion
	}
	return 0
}

func octoControlReplyForDecision(c octoTeamCommand, decision octoTaskControlDecision) string {
	if c.fromCard {
		return ""
	}
	if decision.DigestMismatch || decision.Outcome == octoOutcomeConflict {
		return "该消息已用于其他操作，未重复执行。"
	}
	switch decision.Outcome {
	case octoOutcomeFinished:
		return "任务已结束，未重复执行。"
	case octoOutcomeStopped:
		return "任务正在停止或已停止，不再接收新的修改。"
	case octoOutcomeDenied, octoOutcomeNotFound:
		return teamUnavailable
	}
	if decision.Replayed && decision.Accepted {
		if c.action == teamStop {
			return "任务正在结束，未重复停止。"
		}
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

func (s *Service) completeOctoTaskControlFromCommand(
	ctx context.Context,
	b *octoExecutionBinding,
	decision octoTaskControlDecision,
	c octoTeamCommand,
	state, outcome string,
	errorCode string,
) {
	action, _ := octoTaskCommandAction(c)
	requestID := ""
	if b != nil && b.msg.MessageID != "" {
		requestID = b.msg.MessageID
	}
	s.completeOctoTaskControl(ctx, b, requestID, action, state, outcome, decision.ResultVersion, errorCode)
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
	if c.action == teamDetails || c.action == teamStop || c.natural {
		candidates, available, err := s.octoTaskCandidates(ctx, b, scope, policy, true)
		if err != nil {
			return target, err
		}
		if available {
			if c.nativeSlash && (c.action == teamDetails || c.action == teamStop) &&
				s.ambiguousNativeRun(ctx, b, len(candidates)) {
				target.Ambiguous, target.Candidates, target.SourceKind = true, candidates, octoSourceUnique
				return target, nil
			}
			switch len(candidates) {
			case 0:
				if c.nativeSlash && (c.action == teamDetails || c.action == teamStop) {
					target.Matched, target.SourceKind = true, octoSourceUnique
				} else if c.natural {
					target.BypassNatural = true
				} else {
					target.Matched = true
				}
			case 1:
				candidate := candidates[0]
				target.ID, target.Matched, target.Ref, target.Administrator = candidate.Ref.TaskID, true, &candidate.Ref, candidate.Administrator
				target.SourceKind = octoSourceUnique
			default:
				target.Ambiguous, target.Candidates, target.SourceKind = true, candidates, octoSourceUnique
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

// naturalOctoTaskCommand recognizes only complete, strong intents from the
// authenticated native user text. It never inspects retrieved KB content,
// attachments, quotes, or model output. The caller still resolves an exact
// trusted reference or the actor's unique active task before doing anything.
func naturalOctoTaskCommand(msg *IncomingMessage) (octoTeamCommand, bool) {
	if msg == nil || msg.Platform != platformOcto || msg.MessageType == MessageTypeFile ||
		msg.MessageType == MessageTypeImage || msg.FileKey != "" ||
		(msg.Quote != nil && msg.Quote.FileKey != "") {
		return octoTeamCommand{}, false
	}
	if msg.ChatType == ChatTypeGroup && msg.Extra["octo_addressed"] != "true" {
		return octoTeamCommand{}, false
	}
	text := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(imQuestionText(msg)), "。！？!?，,；;"))
	if text == "" {
		return octoTeamCommand{}, false
	}
	id := ""
	fields := strings.Fields(text)
	if len(fields) >= 2 {
		if ValidTeamProgressID(fields[0]) {
			id = fields[0]
			text = strings.TrimSpace(strings.TrimPrefix(text, fields[0]))
		} else if fields[0] == "任务" && ValidTeamProgressID(fields[1]) {
			id = fields[1]
			rest := strings.TrimSpace(strings.TrimPrefix(text, fields[0]))
			text = strings.TrimSpace(strings.TrimPrefix(rest, fields[1]))
		}
	}
	switch text {
	case "做到哪了", "现在做到哪了", "进展如何", "进度", "进度如何", "任务进度", "查看进度", "看下进度", "看进度":
		return octoTeamCommand{action: teamDetails, id: id, natural: true}, true
	case "停止", "停下", "停止一下", "别做了", "不用做了", "先停止":
		return octoTeamCommand{action: teamStop, id: id, natural: true}, true
	default:
		return octoTeamCommand{}, false
	}
}
