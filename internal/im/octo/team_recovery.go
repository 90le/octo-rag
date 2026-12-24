package octo

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/google/uuid"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

const (
	teamRecoveryKey = "octo_team_parent"
	teamEpochKey    = "octo_team_epoch"
)

// SetTeamRecoveryHandler is called by the owning IM service only after its
// adapter starts. The handler must revalidate the original task independently.
func (a *Adapter) SetTeamRecoveryHandler(f func(context.Context, *im.IncomingMessage, string) error, probe ...func(context.Context, string) bool) {
	a.teamRecoveryMu.Lock()
	defer a.teamRecoveryMu.Unlock()
	a.teamRecovery = f
	a.teamLeaseReady = nil
	if len(probe) > 0 {
		a.teamLeaseReady = probe[0]
	}
}

// PinTeamCheckpoint stores the assistant row locator, never the IM grant or
// worker configuration. A first execution cannot replace an earlier locator.
func (a *Adapter) PinTeamCheckpoint(ctx context.Context, msg *im.IncomingMessage, taskID, assistantID string) error {
	if a == nil || a.db == nil || msg == nil || msg.MessageID == "" || !im.ValidTeamProgressID(taskID) || uuid.Validate(assistantID) != nil {
		return im.ErrScopeDenied
	}
	scope, err := a.AuthorizeExecution(ctx, nil, msg)
	if err != nil {
		return im.ErrScopeDenied
	}
	for range 4 {
		var row Inbox
		if err = a.inboxQuery(ctx, msg.MessageID).Where("state = ?", "processing").First(&row).Error; err != nil {
			return err
		}
		var stored im.IncomingMessage
		if json.Unmarshal([]byte(row.Input), &stored) != nil || stored.MessageID != msg.MessageID || !a.sameTeamConversation(&stored, msg) ||
			stored.Content != msg.Content || stored.Extra[teamClaimKey] != taskID || stored.Extra[fileDeliveryGuardKey] != "1" ||
			stored.Extra[teamEpochKey] != "" || !permitsReply(row.Authority, scope) {
			return im.ErrScopeDenied
		}
		if existing := stored.Extra[turnAssistantKey]; existing != "" && existing != assistantID {
			return im.ErrScopeDenied
		}
		if id := stored.Extra[teamRecoveryKey]; id != "" {
			if id == assistantID {
				return nil
			}
			return im.ErrScopeDenied
		}
		stored.Extra[teamRecoveryKey] = assistantID
		raw, err := json.Marshal(stored)
		if err != nil {
			return err
		}
		ok, err := a.updateInboxSnapshot(ctx, msg.MessageID, row, map[string]any{"input": string(raw), "updated_at": time.Now()})
		if err != nil || ok {
			return err
		}
	}
	return errTeamAlreadyClaimed
}

// An old receiver may wake up after process suspension. Fence its heartbeat
// and finalizer, including the original worker which had no epoch.
func (a *Adapter) ownedTeamInbox(ctx context.Context, id, epoch string) *gorm.DB {
	q := a.inboxQuery(ctx, id)
	key := strings.ReplaceAll(teamEpochKey, "_", "!_")
	if epoch == "" {
		return q.Where("input NOT LIKE ? ESCAPE '!'", "%\""+key+"\":\"%")
	}
	if uuid.Validate(epoch) != nil {
		return q.Where("1=0")
	}
	return q.Where("input LIKE ? ESCAPE '!'", "%\""+key+"\":\""+epoch+"\"%")
}

// Return true when the legacy interruption path must leave this inbox alone.
// The original inbox and parent group each have their own ownership CAS.
func (a *Adapter) recoverTeamClaim(ctx context.Context, row Inbox, msg *im.IncomingMessage, before time.Time) bool {
	assistant := msg.Extra[teamRecoveryKey]
	if assistant == "" || uuid.Validate(assistant) != nil || msg.Extra[fileDeliveryGuardKey] != "1" ||
		msg.Platform != Platform || msg.MessageType != im.MessageTypeText || msg.Quote != nil || msg.FileKey != "" || a.ignoresGroupMessage(msg) ||
		row.Reply != "" || row.Attempts != 0 || row.ErrorCode != "" {
		return false
	}
	a.teamRecoveryMu.RLock()
	handler, ready := a.teamRecovery, a.teamLeaseReady
	a.teamRecoveryMu.RUnlock()
	if handler == nil || (ready != nil && !ready(ctx, assistant)) {
		// Channel registration can still be finishing during the first scan.
		return true
	}
	scope, err := a.AuthorizeExecution(ctx, nil, msg)
	if err != nil || !permitsReply(row.Authority, scope) {
		return false
	}
	epoch := uuid.NewString()
	msg.Extra[teamEpochKey] = epoch
	data, err := json.Marshal(msg)
	if err != nil {
		return false
	}
	moved := a.inboxQuery(ctx, row.MessageID).Session(&gorm.Session{Logger: gormlogger.Discard}).
		Where("state = ? AND input = ? AND authority = ? AND attempts = 0 AND updated_at < ?", "processing", row.Input, row.Authority, before).
		UpdateColumns(map[string]any{"input": string(data), "updated_at": time.Now()})
	if moved.Error != nil || moved.RowsAffected != 1 {
		return true
	}
	go func() {
		live, cancel := context.WithCancel(ctx)
		defer cancel()
		go a.keepTeamLease(live, msg.MessageID, epoch)
		if err := handler(live, msg, assistant); err != nil {
			_ = a.ownedTeamInbox(context.WithoutCancel(ctx), msg.MessageID, epoch).Where("state = ?", "processing").
				Updates(map[string]any{"state": "failed", "error_code": interruptedTeamCode, "updated_at": time.Now()}).Error
			return
		}
		a.ExecutionFinished(live, msg)
	}()
	return true
}

// VerifyTeamCheckpoint binds a renewed scheduler lease to this exact live
// receiver before it may use the secured waiting point or publish a result.
func (a *Adapter) VerifyTeamCheckpoint(ctx context.Context, msg *im.IncomingMessage, task, assistant string) error {
	if msg == nil || msg.Extra[teamEpochKey] == "" || !im.ValidTeamProgressID(task) {
		return im.ErrScopeDenied
	}
	var row Inbox
	if a.ownedTeamInbox(ctx, msg.MessageID, msg.Extra[teamEpochKey]).Where("state = ? AND attempts = 0", "processing").First(&row).Error != nil {
		return im.ErrScopeDenied
	}
	var original im.IncomingMessage
	if json.Unmarshal([]byte(row.Input), &original) != nil || original.MessageID != msg.MessageID || original.Content != msg.Content ||
		!a.sameTeamConversation(&original, msg) || original.Extra[teamClaimKey] != task || original.Extra[teamRecoveryKey] != assistant ||
		original.Extra[teamEpochKey] != msg.Extra[teamEpochKey] || original.Extra[fileDeliveryGuardKey] != "1" {
		return im.ErrScopeDenied
	}
	return nil
}
