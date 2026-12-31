package octo

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/logger"
)

const (
	teamClaimKey        = "octo_team_claim"
	teamLeaseDuration   = 2 * time.Minute
	interruptedTeamCode = "team_execution_interrupted"
)

var errTeamAlreadyClaimed = errors.New("octo team turn already claimed")

// ClaimTeamTurn runs before the first child, including when cards are disabled.
// Keep the claim on the original inbox row so the no-replay fence survives both
// a channel restart and a new policy that would now choose a single agent.
func (a *Adapter) ClaimTeamTurn(ctx context.Context, msg *im.IncomingMessage, taskID string) (bool, error) {
	if a == nil || a.db == nil || msg == nil || !im.ValidTeamProgressID(taskID) ||
		msg.Platform != Platform || msg.MessageID == "" || a.ignoresGroupMessage(msg) {
		return false, im.ErrScopeDenied
	}
	var row Inbox
	if err := a.inboxQuery(ctx, msg.MessageID).First(&row).Error; err != nil {
		return false, err
	}
	var original im.IncomingMessage
	if json.Unmarshal([]byte(row.Input), &original) != nil || original.MessageID != row.MessageID ||
		!a.sameTeamConversation(&original, msg) || original.Extra[fileDeliveryGuardKey] != "1" {
		return false, im.ErrScopeDenied
	}
	if row.State != "processing" || row.TeamClaimID != "" || original.Extra[teamClaimKey] != "" {
		return false, nil
	}
	scope, err := a.AuthorizeExecution(ctx, nil, msg)
	if err != nil || !permitsReply(row.Authority, scope) {
		return false, im.ErrScopeDenied
	}
	original.Extra[teamClaimKey] = taskID
	raw, err := json.Marshal(&original)
	if err != nil {
		return false, err
	}
	claimed, err := a.updateInboxSnapshot(ctx, msg.MessageID, row, map[string]any{
		"input":         string(raw),
		"team_claim_id": taskID,
		"updated_at":    time.Now(),
	})
	if err != nil || !claimed {
		return false, err
	}
	go a.keepTeamLease(ctx, msg.MessageID, "")
	return true, nil
}

func (a *Adapter) sameTeamConversation(source, caller *im.IncomingMessage) bool {
	if source.Platform != Platform || caller.Platform != Platform || source.UserID == "" ||
		caller.UserID != source.UserID || source.ChatType != caller.ChatType ||
		source.ChatID != caller.ChatID || source.ThreadID != caller.ThreadID ||
		a.ignoresGroupMessage(source) || a.ignoresGroupMessage(caller) {
		return false
	}
	for _, key := range []string{"octo_channel_type", "octo_channel_id", "octo_group_id", "octo_subarea_id"} {
		if source.Extra[key] != caller.Extra[key] {
			return false
		}
	}
	return true
}

// A permanent intake claim is never dispatched again. A different receiver
// may adopt a safe wait only after the inbox and scheduler leases expire.
func (a *Adapter) keepTeamLease(ctx context.Context, id, epoch string) {
	tick := time.NewTicker(teamLeaseDuration / 4)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			result := a.ownedTeamInbox(ctx, id, epoch).Where("state = ?", "processing").UpdateColumn("updated_at", time.Now())
			if result.Error == nil && result.RowsAffected == 0 {
				return
			}
		}
	}
}

// Called by the existing final-card reconciler. Never redispatch a claimed
// parent or fake a successful reply. Pending deliveries and knowledge
// confirmations retain their separate durable recovery paths.
func (a *Adapter) expireTeamClaims(ctx context.Context) {
	before := time.Now().Add(-teamLeaseDuration)
	var rows []Inbox
	// Primary indexed scan via idx_octo_inbox_team_claim (tenant_id, channel_id, state, team_claim_id).
	if a.db.WithContext(ctx).
		Where("tenant_id = ? AND channel_id = ? AND state = ? AND team_claim_id > '' AND updated_at < ?",
			a.tenantID, a.channelID, "processing", before).
		Limit(100).Find(&rows).Error != nil {
		return
	}
	// Bounded indexed fallback for legacy pre-migration processing rows whose
	// team_claim_id column is empty while octo_team_claim exists in input JSON.
	if len(rows) < 100 {
		var legacy []Inbox
		if a.db.WithContext(ctx).
			Where("tenant_id = ? AND channel_id = ? AND state = ? AND team_claim_id = '' AND updated_at < ?",
				a.tenantID, a.channelID, "processing", before).
			Limit(100-len(rows)).Find(&legacy).Error == nil {
			for _, row := range legacy {
				if strings.Contains(row.Input, teamClaimKey) {
					rows = append(rows, row)
				}
			}
		}
	}
	slices.SortFunc(rows, func(x, y Inbox) int {
		return x.UpdatedAt.Compare(y.UpdatedAt)
	})
	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}
		var msg im.IncomingMessage
		if json.Unmarshal([]byte(row.Input), &msg) != nil || msg.MessageID != row.MessageID ||
			!im.ValidTeamProgressID(msg.Extra[teamClaimKey]) || a.deletionReceipt(ctx, &msg) != nil {
			continue
		}
		scope, authErr := a.AuthorizeExecution(ctx, nil, &msg)
		if authErr != nil || !permitsReply(row.Authority, scope) {
			_, err := a.withholdRevokedAssistant(ctx, &msg)
			if err != nil {
				logger.Warnf(ctx, "[IM] Octo expired revoked team assistant could not be withheld")
				_ = a.inboxQuery(ctx, row.MessageID).Where("state = ? AND updated_at < ?", "processing", before).
					Updates(map[string]any{"state": "failed", "error_code": "recovery_withhold_failed", "updated_at": time.Now()}).Error
				continue
			}
			_ = a.inboxQuery(ctx, row.MessageID).Where("state = ? AND updated_at < ?", "processing", before).
				Updates(map[string]any{"state": "failed", "error_code": "authorization_changed", "reply": "", "updated_at": time.Now()}).Error
			continue
		}
		handled, err := a.withholdInterruptedAssistant(ctx, &msg)
		if err != nil {
			logger.Warnf(ctx, "[IM] Octo expired team assistant could not be withheld")
			_ = a.inboxQuery(ctx, row.MessageID).Where("state = ? AND updated_at < ?", "processing", before).
				Updates(map[string]any{"state": "failed", "error_code": "recovery_withhold_failed", "updated_at": time.Now()}).Error
			continue
		}
		if handled {
			_ = a.inboxQuery(ctx, row.MessageID).Where("state = ? AND updated_at < ?", "processing", before).
				Updates(map[string]any{"state": "failed", "error_code": "recovery_assistant_withheld", "updated_at": time.Now()}).Error
			continue
		}
		if a.recoverTeamClaim(ctx, row, &msg, before) {
			continue
		}
		// A heartbeat or reply may have won the race since the scan.
		result := a.inboxQuery(ctx, row.MessageID).Where("state = ? AND updated_at < ?", "processing", before).
			Updates(map[string]any{"state": "failed", "error_code": interruptedTeamCode, "updated_at": time.Now()})
		if result.Error != nil {
			a.warnCardPolling(ctx, "team_expiration")
		}
	}
}
