package octo

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

const (
	fileDeliveryGuardKey = "octo_file_delivery_guard_v1"
	turnAssistantKey     = "octo_turn_assistant_v1"
	turnSessionKey       = "octo_turn_session_v1"
	steeredIntoKey       = "octo_steered_into"
)

var _ im.SteerInboxCoordinator = (*Adapter)(nil)

// VerifyAndReserveSteer confirms that the follow-up message is already durably
// persisted in octo_message_inbox, the target turn is still actively
// processing with no delivery/ambiguous receipt, and live authorization
// (AuthorizeExecution + permitsReply) permits both rows.
func (a *Adapter) VerifyAndReserveSteer(
	ctx context.Context,
	followup *im.IncomingMessage,
	targetMessageID string,
) (*im.ExecutionScope, error) {
	if a == nil || followup == nil || followup.MessageID == "" || targetMessageID == "" || followup.MessageID == targetMessageID {
		return nil, errors.New("invalid steer reference")
	}
	if a.db == nil {
		return a.AuthorizeExecution(ctx, nil, followup)
	}
	var followupRow Inbox
	if err := a.inboxQuery(ctx, followup.MessageID).First(&followupRow).Error; err != nil {
		return nil, errors.New("steer follow-up not persisted in inbox")
	}
	if followupRow.State != "queued" && followupRow.State != "processing" {
		return nil, errors.New("steer follow-up inbox state ineligible")
	}
	var followupStored im.IncomingMessage
	if json.Unmarshal([]byte(followupRow.Input), &followupStored) != nil ||
		followupStored.MessageID != followup.MessageID ||
		followupRow.AckDigest != "" ||
		followupStored.Extra[nativeAckKey] != "" {
		return nil, errors.New("steer follow-up has invalid or ambiguous receipt")
	}

	var targetRow Inbox
	if err := a.inboxQuery(ctx, targetMessageID).First(&targetRow).Error; err != nil {
		return nil, errors.New("steer target not found in inbox")
	}
	if targetRow.State != "processing" {
		return nil, errors.New("steer target is not in processing state")
	}
	var targetStored im.IncomingMessage
	if json.Unmarshal([]byte(targetRow.Input), &targetStored) != nil ||
		targetStored.MessageID != targetMessageID ||
		targetRow.AckDigest != "" ||
		targetRow.TeamClaimID != "" ||
		targetRow.ReplyPlanState != "" ||
		targetStored.Extra[nativeAckKey] != "" ||
		targetStored.Extra[teamClaimKey] != "" ||
		targetStored.Extra[relayReplyClaim] != "" {
		return nil, errors.New("steer target has delivery receipt or team claim")
	}

	scope, err := a.AuthorizeExecution(ctx, nil, followup)
	if err != nil {
		return nil, err
	}
	if !permitsReply(followupRow.Authority, scope) || !permitsReply(targetRow.Authority, scope) {
		return nil, im.ErrScopeDenied
	}
	return scope, nil
}

// CompleteSteeredFollowup records that a persisted follow-up inbox row was
// cleanly merged into targetMessageID so recovery will never re-dispatch it
// or mark it as a missing reply.
func (a *Adapter) CompleteSteeredFollowup(ctx context.Context, followupMessageID, targetMessageID string) error {
	if a == nil || a.db == nil || followupMessageID == "" || targetMessageID == "" {
		return nil
	}
	return a.db.Session(&gorm.Session{Logger: gormlogger.Discard}).
		WithContext(ctx).
		Transaction(func(tx *gorm.DB) error {
			var row Inbox
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("tenant_id = ? AND channel_id = ? AND message_id = ? AND state IN ?",
					a.tenantID, a.channelID, followupMessageID, []string{"queued", "processing"}).
				First(&row).Error; err != nil {
				return err
			}
			var original map[string]json.RawMessage
			if json.Unmarshal([]byte(row.Input), &original) != nil || original == nil {
				return errors.New("invalid stored Octo input")
			}
			extra := map[string]string{}
			if raw := original["Extra"]; len(raw) > 0 && string(raw) != "null" {
				if err := json.Unmarshal(raw, &extra); err != nil || extra == nil {
					return errors.New("invalid stored Octo metadata")
				}
			}
			extra[steeredIntoKey] = targetMessageID
			encodedExtra, err := json.Marshal(extra)
			if err != nil {
				return err
			}
			original["Extra"] = encodedExtra
			encoded, err := json.Marshal(original)
			if err != nil {
				return err
			}
			return tx.Model(&Inbox{}).
				Where("tenant_id = ? AND channel_id = ? AND message_id = ? AND state IN ?",
					a.tenantID, a.channelID, followupMessageID, []string{"queued", "processing"}).
				Updates(map[string]any{
					"state":      "finished",
					"error_code": "",
					"input":      string(encoded),
					"updated_at": time.Now(),
				}).Error
		})
}

// ReopenSteeredFollowup atomically restores a follow-up inbox row from
// "finished" back to "processing" when a concurrent seal aborts the steer
// right after CompleteSteeredFollowup committed. Only rows explicitly marked
// with steeredIntoKey == targetMessageID may be reopened.
func (a *Adapter) ReopenSteeredFollowup(ctx context.Context, followupMessageID, targetMessageID string) error {
	if a == nil || a.db == nil || followupMessageID == "" || targetMessageID == "" {
		return nil
	}
	return a.db.Session(&gorm.Session{Logger: gormlogger.Discard}).
		WithContext(ctx).
		Transaction(func(tx *gorm.DB) error {
			var row Inbox
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("tenant_id = ? AND channel_id = ? AND message_id = ? AND state = ?",
					a.tenantID, a.channelID, followupMessageID, "finished").
				First(&row).Error; err != nil {
				return err
			}
			var original map[string]json.RawMessage
			if json.Unmarshal([]byte(row.Input), &original) != nil || original == nil {
				return errors.New("invalid stored Octo input")
			}
			extra := map[string]string{}
			if raw := original["Extra"]; len(raw) > 0 && string(raw) != "null" {
				if err := json.Unmarshal(raw, &extra); err != nil || extra == nil {
					return errors.New("invalid stored Octo metadata")
				}
			}
			if extra[steeredIntoKey] != targetMessageID {
				return errors.New("steer inbox target mismatch")
			}
			delete(extra, steeredIntoKey)
			encodedExtra, err := json.Marshal(extra)
			if err != nil {
				return err
			}
			original["Extra"] = encodedExtra
			encoded, err := json.Marshal(original)
			if err != nil {
				return err
			}
			result := tx.Model(&Inbox{}).
				Where("tenant_id = ? AND channel_id = ? AND message_id = ? AND state = ? AND input = ?",
					a.tenantID, a.channelID, followupMessageID, "finished", row.Input).
				Updates(map[string]any{
					"state":      "processing",
					"error_code": "",
					"input":      string(encoded),
					"updated_at": time.Now(),
				})
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return errors.New("steer inbox reopen conflict")
			}
			return nil
		})
}

// Inbox persists authenticated input before the transport acknowledges it. It
// also stores the completed reply, so delivery retries never run the model or
// knowledge mutations again. Payloads are tenant-private and never in logs.
type Inbox struct {
	ChannelID      string `gorm:"primaryKey;index:idx_octo_inbox_delivery,priority:2;index:idx_octo_inbox_team_claim,priority:2;index:idx_octo_inbox_ack_digest,priority:2;index:idx_octo_inbox_progress_seq,priority:2"`
	MessageID      string `gorm:"primaryKey"`
	TenantID       uint64 `gorm:"not null;index:idx_octo_inbox_delivery,priority:1;index:idx_octo_inbox_team_claim,priority:1;index:idx_octo_inbox_ack_digest,priority:1;index:idx_octo_inbox_progress_seq,priority:1"`
	Input          string
	Reply          string
	Authority      string
	State          string `gorm:"index:idx_octo_inbox_delivery,priority:3;index:idx_octo_inbox_team_claim,priority:3;index:idx_octo_inbox_ack_digest,priority:3;index:idx_octo_inbox_progress_seq,priority:3"`
	Attempts       int
	ErrorCode      string
	ProgressSeq    int64  `gorm:"not null;default:0;index:idx_octo_inbox_progress_seq,priority:4"`
	AckDigest      string `gorm:"type:varchar(128);not null;default:'';index:idx_octo_inbox_ack_digest,priority:4"`
	TeamClaimID    string `gorm:"type:varchar(128);not null;default:'';index:idx_octo_inbox_team_claim,priority:4"`
	ReplyPlanState string `gorm:"type:varchar(32);not null;default:''"`
	CreatedAt      time.Time
	UpdatedAt      time.Time `gorm:"index:idx_octo_inbox_delivery,priority:4"`
}

func (Inbox) TableName() string { return "octo_message_inbox" }

func (a *Adapter) accept(ctx context.Context, msg *im.IncomingMessage, handler func(context.Context, *im.IncomingMessage) error) error {
	return a.acceptCore(ctx, ctx, msg, handler, false)
}

// acceptDurableAsync authorizes and durably persists msg under intakeCtx
// (bounded by the active WS connection and per-message timeout), then hands off
// handler execution to a bounded per-lane async pool running under execCtx so
// HandleMessage never stalls WS intake or delays RECVACK (Invariant #11).
// Already-persisted turns keep executing under execCtx across transient WS
// reconnects.
func (a *Adapter) acceptDurableAsync(
	intakeCtx context.Context,
	execCtx context.Context,
	msg *im.IncomingMessage,
	handler func(context.Context, *im.IncomingMessage) error,
) error {
	return a.acceptCore(intakeCtx, execCtx, msg, handler, true)
}

func (a *Adapter) acceptCore(
	intakeCtx context.Context,
	execCtx context.Context,
	msg *im.IncomingMessage,
	handler func(context.Context, *im.IncomingMessage) error,
	async bool,
) error {
	// Acknowledge an unaddressed group message without retaining it or
	// looking up membership. Quotes are only context for an admitted turn.
	if a.ignoresGroupMessage(msg) {
		return nil
	}
	if a.db == nil {
		if async {
			res, ok := a.asyncDispatch().reserve(intakeLaneKey(msg))
			if !ok {
				a.recordInboundDrop(intakeCtx, "exec_queue_full", msg.ChatType)
				return errors.New("octo async dispatch queue full")
			}
			res.commit(execCtx, func() {
				if err := handler(execCtx, msg); err != nil {
					a.recordInboundDrop(execCtx, "dispatch_failed", msg.ChatType)
				}
			})
			return nil
		}
		return handler(execCtx, msg)
	}
	// Replies in a dedicated relay room are consumed by ordered sync only.
	// A whitelisted robot must not recursively enter ordinary QA, even after
	// an administrator pauses the destination while its reply is in flight.
	if msg.ChatType == im.ChatTypeGroup && strings.HasSuffix(msg.UserID, "_bot") && msg.Extra["octo_subarea_id"] != "" {
		var count int64
		err := a.db.WithContext(intakeCtx).Table("octo_relay_threads").
			Where("tenant_id = ? AND group_id = ? AND subarea_id = ?", a.tenantID, msg.Extra["octo_group_id"], msg.Extra["octo_subarea_id"]).Count(&count).Error
		if err != nil && !relaySchemaAbsent(err) {
			return err
		}
		if count > 0 {
			// Never trust WS payload as answer evidence; only wake waiters to
			// run an immediate verified SyncReplies.
			collaboration.NotifyRemoteWakeup(msg.Extra["octo_subarea_id"])
			var turnIDs []string
			if qErr := a.db.WithContext(intakeCtx).Table("octo_relay_turns r").
				Joins("JOIN octo_relay_threads t ON t.tenant_id = r.tenant_id AND t.id = r.thread_id").
				Where("t.tenant_id = ? AND t.group_id = ? AND t.subarea_id = ? AND r.state = 'waiting'",
					a.tenantID, msg.Extra["octo_group_id"], msg.Extra["octo_subarea_id"]).
				Pluck("r.id", &turnIDs).Error; qErr == nil {
				for _, tid := range turnIDs {
					collaboration.NotifyRemoteWakeup(tid)
				}
			}
			return nil
		}
		// A supplemental evidence child has a durable creation receipt but
		// deliberately never becomes a reusable employee conversation.
		err = a.db.WithContext(intakeCtx).Table("octo_relay_claims c").
			Joins("JOIN octo_relay_targets t ON t.tenant_id=c.tenant_id AND t.id=c.target_id").
			Where("c.tenant_id=? AND c.kind='thread' AND c.receipt=? AND t.group_id=?", a.tenantID, msg.Extra["octo_subarea_id"], msg.Extra["octo_group_id"]).Count(&count).Error
		if err != nil && !relaySchemaAbsent(err) {
			return err
		}
		if count > 0 {
			collaboration.NotifyRemoteWakeup(msg.Extra["octo_subarea_id"])
			return nil
		}
	}
	// Admission happens before retention, attachment download, or model calls.
	scope, err := a.AuthorizeExecution(intakeCtx, nil, msg)
	isDeletionReceipt := false
	if err != nil {
		if receipt := a.deletionReceipt(intakeCtx, msg); receipt != nil {
			scope, err = receipt, nil
			isDeletionReceipt = true
		}
	}
	if err != nil {
		if errors.Is(err, im.ErrScopeDenied) {
			return nil
		}
		return err
	}
	msg.ProtectPrivateOriginal(scope)
	// Progress and relay replies use the immutable intake snapshot, before
	// the IM service enriches the name. Keep the UID only for addressing.
	if scope != nil && msg.ChatType == im.ChatTypeGroup && msg.UserName == msg.UserID {
		if name := safeDisplayName(scope.SenderName); name != "" && name != msg.UserID {
			msg.UserName = name
		}
	}
	// These references are minted by the receiver, never supplied by input.
	delete(msg.Extra, teamEpochKey)
	delete(msg.Extra, teamRecoveryKey)
	delete(msg.Extra, turnAssistantKey)
	delete(msg.Extra, turnSessionKey)
	delete(msg.Extra, nativeAckKey)
	delete(msg.Extra, replyPlanKey)
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	// Reserve the async execution slot before inserting the inbox row so a full
	// execution queue never leaves an unacknowledged orphan row behind.
	var reservation *asyncDispatchReservation
	if async {
		var ok bool
		reservation, ok = a.asyncDispatch().reserve(intakeLaneKey(msg))
		if !ok {
			a.recordInboundDrop(intakeCtx, "exec_queue_full", msg.ChatType)
			return errors.New("octo async dispatch queue full")
		}
	}
	row := Inbox{ChannelID: a.channelID, MessageID: msg.MessageID, TenantID: a.tenantID, Input: string(data), State: "queued", Authority: encodeAuthority(scope)}
	var result *gorm.DB
	if a.asyncRecoveryActive.Load() {
		a.recoveryGate.RLock()
		result = a.db.WithContext(intakeCtx).Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
		if result.Error == nil && result.RowsAffected > 0 {
			a.liveAccepted.Store(msg.MessageID, struct{}{})
		}
		a.recoveryGate.RUnlock()
	} else {
		result = a.db.WithContext(intakeCtx).Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	}
	if result.Error != nil {
		reservation.release()
		return result.Error
	}
	if result.RowsAffected == 0 {
		reservation.release()
		return nil
	}
	a.lastAcceptedNano.Store(time.Now().UnixNano())
	if msg.ChatType == im.ChatTypeDirect {
		a.rememberRecentDMPeer(msg.UserID)
	}
	dispatchCtx := execCtx
	if !isDeletionReceipt && scope != nil {
		dispatchCtx = im.WithFreshAdmittedScope(dispatchCtx, a, a.channelID, a.tenantID, msg, scope)
	}
	if async {
		reservation.commit(execCtx, func() {
			if err := a.dispatch(dispatchCtx, msg, handler); err != nil {
				reason := "dispatch_failed"
				if errors.Is(err, im.ErrScopeDenied) {
					reason = "dispatch_scope_denied"
				}
				a.recordInboundDrop(execCtx, reason, msg.ChatType)
			}
		})
		return nil
	}
	return a.dispatch(dispatchCtx, msg, handler)
}

func (a *Adapter) inboxQuery(ctx context.Context, id string) *gorm.DB {
	return a.db.WithContext(ctx).Model(&Inbox{}).Where("tenant_id = ? AND channel_id = ? AND message_id = ?", a.tenantID, a.channelID, id)
}

func (a *Adapter) ignoreUnmentionedInbox(ctx context.Context, msg *im.IncomingMessage) error {
	if a.db == nil {
		return nil
	}
	return a.inboxQuery(ctx, msg.MessageID).Where("state IN ?", []string{"queued", "processing", "reply_pending"}).
		Updates(map[string]any{
			"state": "ignored", "error_code": "native_mention_required", "updated_at": time.Now(),
		}).Error
}

// Mark new-version processing in the existing inbox row, atomically with its
// transition to processing. Progress-card updates preserve Extra, unlike an
// ad-hoc top-level JSON field. No file journal row is needed for text-only turns.
func (a *Adapter) markGuardedProcessing(ctx context.Context, msg *im.IncomingMessage) error {
	return a.db.Session(&gorm.Session{Logger: gormlogger.Discard}).
		WithContext(ctx).
		Transaction(func(tx *gorm.DB) error {
			var row Inbox
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("tenant_id = ? AND channel_id = ? AND message_id = ?", a.tenantID, a.channelID, msg.
					MessageID).First(&row).Error; err != nil {
				return err
			}
			var original map[string]json.RawMessage
			if json.Unmarshal([]byte(row.Input), &original) != nil || original == nil {
				return errors.New("invalid stored Octo input")
			}
			extra := map[string]string{}
			if raw := original["Extra"]; len(raw) > 0 && string(raw) != "null" {
				if err := json.Unmarshal(raw, &extra); err != nil || extra == nil {
					return errors.New("invalid stored Octo metadata")
				}
			}
			if row.TeamClaimID != "" || extra[teamClaimKey] != "" || extra[relayReplyClaim] != "" {
				return errTeamAlreadyClaimed
			}
			extra[fileDeliveryGuardKey] = "1"
			encodedExtra, err := json.Marshal(extra)
			if err != nil {
				return err
			}
			original["Extra"] = encodedExtra
			encoded, err := json.Marshal(original)
			if err != nil {
				return err
			}
			result := tx.Model(&Inbox{}).
				Where("tenant_id = ? AND channel_id = ? AND message_id = ?", a.tenantID, a.channelID, msg.MessageID).
				Updates(map[string]any{"state": "processing", "input": string(encoded), "updated_at": time.Now()})
			if result.Error != nil {
				return result.Error
			}
			if result.RowsAffected != 1 {
				return errors.New("octo input unavailable")
			}
			return nil
		})
}

// BindTurnAssistant links the newly created assistant row to its durable
// channel input before the run can persist a completed answer. The same
// server-minted fields let recovery find and withhold an unconfirmed answer
// after a crash or source revocation.
func (a *Adapter) BindTurnAssistant(ctx context.Context, msg *im.IncomingMessage, sessionID, assistantID string) error {
	if a == nil || a.db == nil || msg == nil || msg.MessageID == "" || sessionID == "" || len(sessionID) > 128 ||
		sessionID != strings.TrimSpace(sessionID) || strings.ContainsAny(sessionID, "\r\n\x00") || uuid.Validate(assistantID) != nil {
		return im.ErrScopeDenied
	}
	return a.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var row Inbox
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("tenant_id = ? AND channel_id = ? AND message_id = ? AND state = ?",
				a.tenantID, a.channelID, msg.MessageID, "processing").
			First(&row).Error; err != nil {
			return im.ErrScopeDenied
		}
		var stored im.IncomingMessage
		if json.Unmarshal([]byte(row.Input), &stored) != nil || stored.MessageID != msg.MessageID ||
			!a.sameTeamConversation(&stored, msg) {
			return im.ErrScopeDenied
		}
		var original map[string]json.RawMessage
		if json.Unmarshal([]byte(row.Input), &original) != nil || original == nil {
			return im.ErrScopeDenied
		}
		extra := map[string]string{}
		if raw := original["Extra"]; len(raw) > 0 && string(raw) != "null" {
			if json.Unmarshal(raw, &extra) != nil || extra == nil {
				return im.ErrScopeDenied
			}
		}
		if existing := extra[turnAssistantKey]; existing != "" && existing != assistantID {
			return im.ErrScopeDenied
		}
		if existing := extra[turnSessionKey]; existing != "" && existing != sessionID {
			return im.ErrScopeDenied
		}
		if existing := extra[teamRecoveryKey]; existing != "" && existing != assistantID {
			return im.ErrScopeDenied
		}
		extra[turnAssistantKey] = assistantID
		extra[turnSessionKey] = sessionID
		encodedExtra, err := json.Marshal(extra)
		if err != nil {
			return err
		}
		original["Extra"] = encodedExtra
		encoded, err := json.Marshal(original)
		if err != nil {
			return err
		}
		result := tx.Model(&Inbox{}).
			Where("tenant_id = ? AND channel_id = ? AND message_id = ? AND state = ? AND input = ?",
				a.tenantID, a.channelID, msg.MessageID, "processing", row.Input).
			UpdateColumns(map[string]any{"input": string(encoded), "updated_at": time.Now()})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return im.ErrScopeDenied
		}
		return nil
	})
}

// withholdInterruptedAssistant resolves the server-bound assistant row for an
// unfinished inbox input. A placeholder with no derived output may resume.
// Any completed or partially persisted answer cannot prove final authorization
// after recovery, so it is cleared and reported as handled.
func (a *Adapter) withholdInterruptedAssistant(ctx context.Context, msg *im.IncomingMessage) (bool, error) {
	return a.withholdAssistant(ctx, msg, true)
}

// withholdRevokedAssistant clears even a suspended prompt: the active grant
// that admitted it is gone, so its persisted body and derived files must not
// remain readable from history.
func (a *Adapter) withholdRevokedAssistant(ctx context.Context, msg *im.IncomingMessage) (bool, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return a.withholdAssistant(cleanupCtx, msg, false)
}

// failRevokedInbox resolves the server-bound assistant before marking the
// durable input failed. It never turns a revoked or narrowed grant into an
// ordinary ignored message and never rewrites an already delivered receipt.
func (a *Adapter) failRevokedInbox(ctx context.Context, messageID string) error {
	if a == nil || a.db == nil || messageID == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	ctx = cleanupCtx
	var withholdErr error
	var row Inbox
	if a.inboxQuery(ctx, messageID).First(&row).Error == nil && row.State != "delivered" {
		var source im.IncomingMessage
		if json.Unmarshal([]byte(row.Input), &source) == nil {
			if _, err := a.withholdRevokedAssistant(ctx, &source); err != nil {
				withholdErr = err
				logger.Warnf(ctx, "[IM] Octo revoked assistant withhold incomplete")
			}
		}
	}
	code := "authorization_changed"
	if withholdErr != nil {
		code = "recovery_withhold_failed"
	}
	updateErr := a.inboxQuery(ctx, messageID).Where("state IN ?", []string{"queued", "processing", "reply_pending"}).Updates(map[string]any{
		"state": "failed", "error_code": code, "reply": "", "updated_at": time.Now(),
	}).Error
	return errors.Join(withholdErr, updateErr)
}

func (a *Adapter) withholdAssistant(ctx context.Context, msg *im.IncomingMessage, preserveAwaiting bool) (bool, error) {
	if a == nil || a.db == nil || msg == nil {
		return false, nil
	}
	assistantID, sessionID := msg.Extra[turnAssistantKey], msg.Extra[turnSessionKey]
	if assistantID == "" || sessionID == "" || uuid.Validate(assistantID) != nil {
		return false, nil
	}
	var record types.Message
	query := a.db.WithContext(ctx).Where("id = ? AND role = ?", assistantID, "assistant")
	if sessionID != "" {
		query = query.Where("session_id = ?", sessionID)
	}
	err := query.First(&record).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if preserveAwaiting && record.RunState == types.MessageRunStateAwaitingInput {
		return false, nil
	}
	var artifacts []types.MessageArtifactRecord
	artifactQuery := a.db.WithContext(ctx).Where("message_id = ? AND deleted_at IS NULL", assistantID)
	if sessionID != "" {
		artifactQuery = artifactQuery.Where("session_id = ?", sessionID)
	}
	artifactLoadErr := artifactQuery.Find(&artifacts).Error
	if artifactLoadErr != nil {
		logger.Warnf(ctx, "[IM] Octo could not load assistant artifacts before withholding")
	}
	if artifactLoadErr == nil && !record.IsCompleted && strings.TrimSpace(record.Content) == "" && record.RunState == "" && !record.IsFallback && len(artifacts) == 0 {
		return false, nil
	}
	record.WithholdDerivedOutput()
	record.Content = "本次回答在确认送达前中断，已从历史中清除；请查看任务状态后重新提交。"
	record.IsFallback = true
	record.RunState = types.MessageRunStateFailed
	// The derived body and references must be withheld even when artifact row
	// cleanup later fails. Never couple the last readable copy to metadata GC.
	messageQuery := a.db.WithContext(ctx).Model(&types.Message{}).Where("id = ? AND role = ?", assistantID, "assistant")
	if sessionID != "" {
		messageQuery = messageQuery.Where("session_id = ?", sessionID)
	}
	if err := messageQuery.Updates(map[string]any{
		"content":              record.Content,
		"is_completed":         false,
		"is_fallback":          true,
		"run_state":            record.RunState,
		"knowledge_references": types.References{},
		"agent_steps":          types.AgentSteps{},
		"sandbox_checkpoint":   nil,
		"context_checkpoint":   nil,
	}).Error; err != nil {
		return true, err
	}
	var errs []error
	if artifactLoadErr != nil {
		errs = append(errs, artifactLoadErr)
	}
	if artifactLoadErr == nil && len(artifacts) > 0 {
		artifactDelete := a.db.WithContext(ctx).Where("message_id = ?", assistantID)
		if sessionID != "" {
			artifactDelete = artifactDelete.Where("session_id = ?", sessionID)
		}
		if deleteErr := artifactDelete.Delete(&types.MessageArtifactRecord{}).Error; deleteErr != nil {
			logger.Warnf(ctx, "[IM] Octo could not delete withheld artifact rows")
			errs = append(errs, deleteErr)
		}
		if cleanErr := a.cleanupPersistedArtifacts(ctx, artifacts); cleanErr != nil {
			logger.Warnf(ctx, "[IM] Octo withheld assistant artifact cleanup incomplete")
			errs = append(errs, cleanErr)
		}
	}
	return true, errors.Join(errs...)
}

// interruptedAssistantAwaitingInput separates a durable user-prompt wait
// from an ordinary interrupted run. Recovery must leave the inbox processing
// row and prompt untouched instead of dispatching the turn a second time.
func (a *Adapter) interruptedAssistantAwaitingInput(ctx context.Context, msg *im.IncomingMessage) (bool, error) {
	if a == nil || a.db == nil || msg == nil {
		return false, nil
	}
	assistantID, sessionID := msg.Extra[turnAssistantKey], msg.Extra[turnSessionKey]
	if assistantID == "" || sessionID == "" || uuid.Validate(assistantID) != nil {
		return false, nil
	}
	var record struct {
		RunState string
	}
	err := a.db.WithContext(ctx).Model(&types.Message{}).
		Select("run_state").
		Where("id = ? AND session_id = ? AND role = ?", assistantID, sessionID, "assistant").
		Take(&record).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return record.RunState == types.MessageRunStateAwaitingInput, nil
}

func (a *Adapter) dispatch(ctx context.Context, msg *im.IncomingMessage, handler func(context.Context, *im.IncomingMessage) error) error {
	if a.deletionReceipt(ctx, msg) != nil {
		return a.SendReply(ctx, msg, &im.ReplyMessage{Content: deletionReceiptText, IsFinal: true})
	}
	if err := a.markGuardedProcessing(ctx, msg); err != nil {
		if errors.Is(err, errTeamAlreadyClaimed) {
			return nil
		}
		return err
	}
	ctx = withOctoTurnState(ctx, func(s *octoTurnState) {
		s.fileDeliveryOwner = uuid.NewString()
	})
	if err := handler(ctx, msg); err != nil {
		if errors.Is(err, im.ErrScopeDenied) {
			failErr := a.failRevokedInbox(context.WithoutCancel(ctx), msg.MessageID)
			return errors.Join(err, failErr)
		}
		_ = a.inboxQuery(context.WithoutCancel(ctx), msg.MessageID).Updates(map[string]any{"state": "failed", "error_code": "dispatch_failed", "updated_at": time.Now()}).Error
		return err
	}
	return nil
}

// ExecutionFinished closes an admitted execution that did not already record a
// delivery outcome. A completed agent run without a final reply is a failed
// delivery, not a successful inbox outcome: treating it as finished would hide
// a lost finalizer/stream reply and leave no safe retry payload.
//
// Only pending reply delivery is retried automatically. This method must not
// synthesize another reply because a transport outcome can be ambiguous.
func (a *Adapter) ExecutionFinished(ctx context.Context, msg *im.IncomingMessage) {
	if a.db == nil || msg == nil {
		return
	}
	{
		// A mutation can commit just before its Agent deadline expires. Preserve
		// the proven fixed receipt with bounded fresh authorization, even then.
		finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		var row Inbox
		if a.inboxQuery(finishCtx, msg.MessageID).Select("state").First(&row).Error == nil && row.State == "processing" && a.deletionReceipt(finishCtx, msg) != nil {
			_ = a.SendReply(finishCtx, msg, &im.ReplyMessage{Content: deletionReceiptText, IsFinal: true})
		}
	}
	code := im.FailureCodeFromContext(ctx)
	owned := a.ownedTeamInbox(context.WithoutCancel(ctx), msg.MessageID, msg.Extra[teamEpochKey])
	if code != "" {
		// A failure notice can itself be delivered successfully. Preserve that
		// receipt and never overwrite a pending retry or transport failure.
		_ = owned.Session(&gorm.Session{}).Where("state = ? AND error_code = ?", "delivered", "").
			UpdateColumn("error_code", code).Error
	} else if ctx.Err() != nil {
		code = "execution_interrupted"
	} else {
		code = "final_reply_missing"
	}
	_ = owned.Where("state = ?", "processing").Updates(map[string]any{
		"state": "failed", "error_code": code, "updated_at": time.Now(),
	}).Error
}

// finishNoReply records the explicit no-reply contract separately from a
// missing final reply. The latter is a delivery failure; NO_REPLY is a terminal
// decision and must stay terminal without triggering an outbound retry.
func (a *Adapter) finishNoReply(ctx context.Context, msg *im.IncomingMessage) {
	if a.db == nil || msg == nil {
		return
	}
	if ctx.Err() != nil {
		a.ExecutionFinished(ctx, msg)
		return
	}
	_ = a.inboxQuery(context.WithoutCancel(ctx), msg.MessageID).Where("state = ?", "processing").Updates(map[string]any{
		"state":      "finished",
		"error_code": "",
		"updated_at": time.Now(),
	}).Error
}

// startAsyncInboxRecovery launches startup inbox recovery in a background
// goroutine so the WebSocket connection opens immediately on restart. While
// active, recoveryGate + liveAccepted guarantee that live messages inserted
// concurrently by accept() are never misclassified or double-dispatched.
func (a *Adapter) startAsyncInboxRecovery(ctx context.Context, handler func(context.Context, *im.IncomingMessage) error) {
	if a == nil || a.db == nil {
		return
	}
	if !a.asyncRecoveryActive.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer func() {
			a.recoveryGate.Lock()
			a.asyncRecoveryActive.Store(false)
			a.liveAccepted.Range(func(key, _ any) bool {
				a.liveAccepted.Delete(key)
				return true
			})
			a.recoveryGate.Unlock()
		}()
		a.recoverInbox(ctx, handler)
	}()
}

func (a *Adapter) recoverInbox(ctx context.Context, handler func(context.Context, *im.IncomingMessage) error) {
	var cursorTime time.Time
	cursorID := ""
	seen := make(map[string]struct{})
	for ctx.Err() == nil {
		var rows []Inbox
		var liveSnapshot map[string]struct{}
		query := a.db.WithContext(ctx).Where("tenant_id = ? AND channel_id = ? AND state IN ?", a.tenantID, a.channelID, []string{"queued", "processing", "reply_pending"})
		if cursorID != "" {
			query = query.Where("created_at > ? OR (created_at = ? AND message_id > ?)", cursorTime, cursorTime, cursorID)
		}
		var findErr error
		if a.asyncRecoveryActive.Load() {
			a.recoveryGate.Lock()
			findErr = query.Order("created_at, message_id").Limit(20).Find(&rows).Error
			if findErr == nil && len(rows) > 0 {
				liveSnapshot = make(map[string]struct{})
				a.liveAccepted.Range(func(key, _ any) bool {
					if id, ok := key.(string); ok {
						liveSnapshot[id] = struct{}{}
					}
					return true
				})
			}
			a.recoveryGate.Unlock()
		} else {
			findErr = query.Order("created_at, message_id").Limit(20).Find(&rows).Error
		}
		if findErr != nil {
			logger.Warnf(ctx, "[IM] Octo inbox recovery unavailable")
			return
		}
		if len(rows) == 0 {
			return
		}
		for _, row := range rows {
			if ctx.Err() != nil {
				return
			}
			cursorTime, cursorID = row.CreatedAt, row.MessageID
			if _, duplicate := seen[row.MessageID]; duplicate {
				continue
			}
			seen[row.MessageID] = struct{}{}
			if _, isLive := liveSnapshot[row.MessageID]; isLive {
				continue
			}
			if _, isLive := a.liveAccepted.Load(row.MessageID); isLive {
				continue
			}
			var msg im.IncomingMessage
			if json.Unmarshal([]byte(row.Input), &msg) != nil || msg.MessageID != row.MessageID {
				_ = a.inboxQuery(ctx, row.MessageID).Updates(map[string]any{"state": "failed", "error_code": "invalid_stored_input", "updated_at": time.Now()}).Error
				continue
			}
			if a.ignoresGroupMessage(&msg) {
				_ = a.ignoreUnmentionedInbox(ctx, &msg)
				continue
			}
			if row.State == "reply_pending" {
				if ack, valid := inboxAckDigest(row, &msg); !valid || ack != "" {
					if _, err := a.reconcileAcknowledgedReply(ctx, row, &msg); err != nil {
						logger.Warnf(ctx, "[IM] Octo acknowledged reply reconciliation unavailable")
					}
					continue
				}
				if (row.TeamClaimID != "" || msg.Extra[teamClaimKey] != "") && row.ErrorCode == "" && time.Since(row.UpdatedAt) < 25*time.Second {
					// Another receiver can still be awaiting the platform ACK.
					// The normal retry loop owns stale pending deliveries.
					continue
				}
				if row.Attempts >= 3 {
					_ = a.inboxQuery(ctx, row.MessageID).Updates(map[string]any{"state": "failed", "error_code": "delivery_retry_exhausted", "updated_at": time.Now()}).Error
					continue
				}
				a.retryStoredReply(ctx, &msg, row.Reply)
			} else {
				if row.State == "processing" && a.deletionReceipt(ctx, &msg) == nil {
					awaiting, awaitingErr := a.interruptedAssistantAwaitingInput(ctx, &msg)
					if awaitingErr != nil {
						logger.Warnf(ctx, "[IM] Octo recovered awaiting-input state unavailable")
						continue
					}
					if awaiting {
						// A suspended prompt is a durable wait, not an
						// interrupted execution. Keep the claim intact for
						// the matching native resume and never dispatch it.
						// Revalidate before preserving it: a prompt admitted
						// under a revoked or narrowed grant must not leave
						// its body, references or files readable in history.
						scope, authErr := a.AuthorizeExecution(ctx, nil, &msg)
						if authErr != nil || !permitsReply(row.Authority, scope) {
							_, err := a.withholdRevokedAssistant(ctx, &msg)
							code := "authorization_changed"
							if err != nil {
								logger.Warnf(ctx, "[IM] Octo revoked awaiting-input assistant could not be withheld")
								code = "recovery_withhold_failed"
							}
							_ = a.inboxQuery(ctx, row.MessageID).Where("state = ?", "processing").
								Updates(map[string]any{
									"state": "failed", "error_code": code, "reply": "", "updated_at": time.Now(),
								}).Error
							continue
						}
						continue
					}
					handled, err := a.withholdInterruptedAssistant(ctx, &msg)
					if err != nil {
						logger.Warnf(ctx, "[IM] Octo recovered assistant could not be withheld")
						_, _ = a.updateInboxSnapshot(ctx, row.MessageID, row, map[string]any{
							"state": "failed", "error_code": "recovery_withhold_failed", "updated_at": time.Now(),
						})
						continue
					}
					if handled {
						_, _ = a.updateInboxSnapshot(ctx, row.MessageID, row, map[string]any{
							"state": "failed", "error_code": "recovery_assistant_withheld", "updated_at": time.Now(),
						})
						continue
					}
					if row.TeamClaimID != "" || msg.Extra[teamClaimKey] != "" {
						// Never fence a live team or rerun a child after restart.
						// The periodic reconciler closes abandoned claims.
						continue
					}
					journal := a.fileDeliveryStore()
					if journal == nil {
						logger.Warnf(ctx, "[IM] Octo file delivery recovery unavailable")
						continue
					}
					_, unsafe, err := journal.recovery(ctx, fileTurn{
						tenant: a.tenantID, channel: a.channelID,
						source: row.MessageID,
					})
					if err != nil {
						logger.Warnf(ctx, "[IM] Octo file delivery recovery unavailable")
						continue
					}
					guarded := msg.Extra[fileDeliveryGuardKey] == "1"
					if !guarded || unsafe {
						code := "file_delivery_recovery_blocked"
						if !guarded {
							code = "file_delivery_history_unavailable"
						}
						_ = a.inboxQuery(ctx, row.MessageID).Where("state = ?", "processing").
							Updates(map[string]any{"state": "failed", "error_code": code, "updated_at": time.
								Now()}).Error
						continue
					}
				}
				_ = a.dispatch(ctx, &msg, handler)
			}
		}
	}
}

// A pending reply already has an authorized, immutable answer. Reconcile
// its existing card promptly without rerunning QA.
func (a *Adapter) retryStoredReply(ctx context.Context, msg *im.IncomingMessage, reply string) {
	_ = a.SendReply(ctx, msg, &im.ReplyMessage{Content: reply, IsFinal: true})
	if msg.Extra["octo_progress_message_id"] != "" {
		a.recoverDeliveredCard(ctx, msg.MessageID)
	}
}

var (
	// deliveryRetryBackoffs schedules fast event-driven retries for retryable
	// outbound send failures instead of waiting for a 30s ticker + 25s window.
	deliveryRetryBackoffs = []time.Duration{
		1 * time.Second,
		3 * time.Second,
		10 * time.Second,
	}
	// deliverySafetySweepInterval is the low-frequency background sweep that
	// recovers cross-instance stale rows, expires team claims, and closes
	// exhausted retries without generating idle DB polling QPS.
	deliverySafetySweepInterval = 5 * time.Minute
	// deliveryCrossInstanceQuiet prevents the low-frequency safety sweep from
	// racing with another replica's in-flight send attempt.
	deliveryCrossInstanceQuiet = 25 * time.Second
)

func deliveryRetryDelay(attempt int) time.Duration {
	if len(deliveryRetryBackoffs) == 0 {
		return time.Second
	}
	idx := attempt - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(deliveryRetryBackoffs) {
		idx = len(deliveryRetryBackoffs) - 1
	}
	return deliveryRetryBackoffs[idx]
}

func (a *Adapter) ensureRetryWakeLocked() chan struct{} {
	if a.retryWake == nil {
		a.retryWake = make(chan struct{}, 1)
	}
	return a.retryWake
}

func (a *Adapter) wakeDeliveryRetry(messageID string, attempt int) {
	if a == nil || messageID == "" {
		return
	}
	dueAt := time.Now().Add(deliveryRetryDelay(attempt))
	a.retryMu.Lock()
	if a.retrySchedule == nil {
		a.retrySchedule = make(map[string]time.Time)
	}
	if existing, ok := a.retrySchedule[messageID]; !ok || dueAt.Before(existing) {
		a.retrySchedule[messageID] = dueAt
	}
	wake := a.ensureRetryWakeLocked()
	a.retryMu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

func (a *Adapter) clearDeliveryRetry(messageID string) {
	if a == nil || messageID == "" {
		return
	}
	a.retryMu.Lock()
	delete(a.retrySchedule, messageID)
	a.retryMu.Unlock()
}

func (a *Adapter) nextDeliveryRetryDelay(now time.Time) (time.Duration, bool) {
	a.retryMu.Lock()
	defer a.retryMu.Unlock()
	if len(a.retrySchedule) == 0 {
		return 0, false
	}
	var earliest time.Time
	for _, due := range a.retrySchedule {
		if earliest.IsZero() || due.Before(earliest) {
			earliest = due
		}
	}
	wait := earliest.Sub(now)
	if wait < 0 {
		wait = 0
	}
	return wait, true
}

func (a *Adapter) takeDueDeliveryRetries(now time.Time) []string {
	a.retryMu.Lock()
	defer a.retryMu.Unlock()
	if len(a.retrySchedule) == 0 {
		return nil
	}
	var due []string
	for id, at := range a.retrySchedule {
		if !at.After(now) {
			due = append(due, id)
			delete(a.retrySchedule, id)
		}
	}
	return due
}

func (a *Adapter) retryDeliveries(ctx context.Context) {
	a.retryMu.Lock()
	wake := a.ensureRetryWakeLocked()
	a.retryMu.Unlock()

	var (
		retryTimer  *time.Timer
		retryTimerC <-chan time.Time
	)
	stopRetryTimer := func() {
		if retryTimer != nil {
			if !retryTimer.Stop() {
				select {
				case <-retryTimer.C:
				default:
				}
			}
			retryTimerC = nil
		}
	}
	armRetryTimer := func() {
		delay, ok := a.nextDeliveryRetryDelay(time.Now())
		if !ok {
			stopRetryTimer()
			return
		}
		if retryTimer == nil {
			retryTimer = time.NewTimer(delay)
		} else {
			if !retryTimer.Stop() {
				select {
				case <-retryTimer.C:
				default:
				}
			}
			retryTimer.Reset(delay)
		}
		retryTimerC = retryTimer.C
	}
	defer stopRetryTimer()

	armRetryTimer()
	safetyTicker := time.NewTicker(deliverySafetySweepInterval)
	defer safetyTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-wake:
			armRetryTimer()
		case <-retryTimerC:
			retryTimerC = nil
			a.processDueDeliveryRetries(ctx)
			armRetryTimer()
		case <-safetyTicker.C:
			a.runDeliverySafetySweep(ctx)
			armRetryTimer()
		}
	}
}

func (a *Adapter) processDueDeliveryRetries(ctx context.Context) {
	if a.db == nil {
		return
	}
	dueIDs := a.takeDueDeliveryRetries(time.Now())
	if len(dueIDs) == 0 {
		return
	}
	activeSet := make(map[string]struct{})
	for _, id := range a.activeDeliveryIDs() {
		activeSet[id] = struct{}{}
	}
	readyIDs := make([]string, 0, len(dueIDs))
	for _, id := range dueIDs {
		if _, busy := activeSet[id]; busy {
			a.wakeDeliveryRetry(id, 1)
			continue
		}
		readyIDs = append(readyIDs, id)
	}
	if len(readyIDs) == 0 {
		return
	}
	var rows []Inbox
	if a.db.WithContext(ctx).
		Where("tenant_id = ? AND channel_id = ? AND state = ? AND message_id IN ?",
			a.tenantID, a.channelID, "reply_pending", readyIDs).
		Find(&rows).Error != nil {
		for _, id := range readyIDs {
			a.wakeDeliveryRetry(id, 2)
		}
		return
	}
	a.processPendingDeliveryRows(ctx, rows, true)
}

func (a *Adapter) runDeliverySafetySweep(ctx context.Context) {
	if a.db == nil {
		return
	}
	a.expireTeamClaims(ctx)
	a.markExhaustedReplies(ctx)
	before := time.Now().Add(-deliveryCrossInstanceQuiet)
	active := a.activeDeliveryIDs()

	// 1) Acknowledged pending replies awaiting reconciliation, indexed via
	// idx_octo_inbox_ack_digest regardless of attempts count.
	ackQ := a.db.WithContext(ctx).
		Where("tenant_id = ? AND channel_id = ? AND state = ? AND ack_digest > '' AND updated_at < ?",
			a.tenantID, a.channelID, "reply_pending", before)
	if len(active) > 0 {
		ackQ = ackQ.Where("message_id NOT IN ?", active)
	}
	var rows []Inbox
	if ackQ.Limit(20).Find(&rows).Error != nil {
		return
	}

	// 2) Unacknowledged pending replies (and legacy pre-migration acked rows
	// whose ack_digest column is empty). Exhausted unacknowledged rows were
	// already transitioned to failed by markExhaustedReplies above.
	if len(rows) < 20 {
		pendingQ := a.db.WithContext(ctx).
			Where("tenant_id = ? AND channel_id = ? AND state = ? AND ack_digest = '' AND updated_at < ?",
				a.tenantID, a.channelID, "reply_pending", before)
		if len(active) > 0 {
			pendingQ = pendingQ.Where("message_id NOT IN ?", active)
		}
		var pending []Inbox
		if pendingQ.Limit(20-len(rows)).Find(&pending).Error != nil {
			return
		}
		rows = append(rows, pending...)
	}
	a.processPendingDeliveryRows(ctx, rows, false)
}

func (a *Adapter) processPendingDeliveryRows(ctx context.Context, rows []Inbox, rescheduleAck bool) {
	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}
		var msg im.IncomingMessage
		if json.Unmarshal([]byte(row.Input), &msg) != nil {
			continue
		}
		if ack, valid := inboxAckDigest(row, &msg); !valid || ack != "" {
			if _, err := a.reconcileAcknowledgedReply(ctx, row, &msg); err != nil {
				logger.Warnf(ctx, "[IM] Octo acknowledged reply reconciliation unavailable")
				if rescheduleAck {
					a.wakeDeliveryRetry(row.MessageID, row.Attempts+1)
				}
			}
			continue
		}
		if row.Attempts >= 3 {
			a.markExhaustedReplies(ctx)
			continue
		}
		a.retryStoredReply(ctx, &msg, row.Reply)
	}
}

// A send failure that exhausts the retry budget is terminal immediately, not
// only after a later restart. A concurrent successful delivery is never reverted.
func (a *Adapter) recordReplyFailure(ctx context.Context, id, code string) {
	if a.db == nil {
		return
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = a.inboxQuery(writeCtx, id).Where("state = ?", "reply_pending").Updates(map[string]any{
		"state":      gorm.Expr("CASE WHEN attempts >= ? THEN ? ELSE state END", 3, "failed"),
		"error_code": gorm.Expr("CASE WHEN attempts >= ? THEN ? ELSE ? END", 3, "delivery_retry_exhausted", code),
		"updated_at": time.Now(),
	}).Error
	var row struct {
		State    string
		Attempts int
	}
	if a.inboxQuery(writeCtx, id).Select("state", "attempts").Take(&row).Error == nil {
		if row.State == "reply_pending" && row.Attempts < 3 {
			a.wakeDeliveryRetry(id, row.Attempts)
		} else {
			a.clearDeliveryRetry(id)
		}
	}
}

func (a *Adapter) markExhaustedReplies(ctx context.Context) {
	if a.db == nil {
		return
	}
	// An interrupted relay send may have reached the platform. Leave its
	// unknown outcome intact and let the existing card reconciler close it.
	// The HTTP timeout and final receipt write are both shorter than a minute.
	_ = a.db.WithContext(ctx).Model(&Inbox{}).
		Where("tenant_id = ? AND channel_id = ? AND state = ? AND updated_at < ?", a.tenantID, a.channelID, "relay_unknown", time.Now().Add(-time.Minute)).
		Updates(map[string]any{"state": "failed", "updated_at": time.Now()}).Error
	// Indexed lookup via idx_octo_inbox_ack_digest instead of input NOT LIKE.
	// Filter out any legacy pre-migration row that recorded nativeAckKey only
	// inside input JSON so acknowledged replies are never marked exhausted.
	q := a.db.WithContext(ctx).Model(&Inbox{}).
		Select("message_id", "input").
		Where("tenant_id = ? AND channel_id = ? AND state = ? AND ack_digest = '' AND attempts >= ?",
			a.tenantID, a.channelID, "reply_pending", 3)
	if active := a.activeDeliveryIDs(); len(active) > 0 {
		q = q.Where("message_id NOT IN ?", active)
	}
	var candidates []Inbox
	if q.Limit(100).Find(&candidates).Error != nil || len(candidates) == 0 {
		return
	}
	exhaustedIDs := make([]string, 0, len(candidates))
	for _, c := range candidates {
		var msg im.IncomingMessage
		if json.Unmarshal([]byte(c.Input), &msg) == nil && msg.Extra[nativeAckKey] != "" {
			continue
		}
		exhaustedIDs = append(exhaustedIDs, c.MessageID)
	}
	if len(exhaustedIDs) == 0 {
		return
	}
	_ = a.db.WithContext(ctx).Model(&Inbox{}).
		Where("tenant_id = ? AND channel_id = ? AND state = ? AND ack_digest = '' AND attempts >= ? AND message_id IN ?",
			a.tenantID, a.channelID, "reply_pending", 3, exhaustedIDs).
		Updates(map[string]any{"state": "failed", "error_code": "delivery_retry_exhausted", "updated_at": time.Now()}).Error
}
