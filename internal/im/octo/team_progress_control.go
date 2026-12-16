package octo

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Bound only after sendMessage returned a numeric ID and that ID was stored.
// A restart may finalize a stale display, but must never grant a stale click
// control over a new run.
type progressOwner struct {
	sourceID   string
	stopTaskID string
}

func (a *Adapter) progressStopOwner(id string) *progressOwner {
	value, _ := a.progressOwners.Load(id)
	owner, _ := value.(*progressOwner)
	if owner == nil || owner.stopTaskID == "" {
		return nil
	}
	return owner
}

func (a *Adapter) hasActiveProgressStops() bool {
	found := false
	a.progressOwners.Range(func(_, value any) bool {
		owner, _ := value.(*progressOwner)
		found = owner != nil && owner.stopTaskID != ""
		return !found
	})
	return found
}

// Only the authenticated events poller enters here. The click supplies the
// operator and card identity. The task, account, chat and thread are all
// established by the live worker and its durable source message.
func (a *Adapter) acceptProgressStop(
	ctx context.Context,
	event storedCardEvent,
	handler func(context.Context, *im.IncomingMessage) error,
) (bool, error) {
	complete := func() (bool, error) {
		return true, a.setCardEventState(ctx, event.EventKey, "processed")
	}
	owner := a.progressStopOwner(event.MessageID)
	action := cardAction{
		EventID: event.EventID, MessageID: event.MessageID, ChannelID: event.TargetID,
		ChannelType: byte(event.TargetType), OperatorUID: event.OperatorUID, ActionID: event.ActionID,
	}
	if owner == nil || handler == nil || event.EventKey != cardEventKey(action) ||
		event.TenantID != a.tenantID || event.ChannelID != a.channelID || event.ActionID != "reasoning_stop" ||
		event.OperatorUID == a.uid || event.OperatorUID == "" {
		return complete()
	}

	var source Inbox
	err := a.inboxQuery(ctx, owner.sourceID).Where("state = ?", "processing").First(&source).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return complete()
	}
	if err != nil {
		return false, err
	}
	var original im.IncomingMessage
	if json.Unmarshal([]byte(source.Input), &original) != nil || original.MessageID != owner.sourceID ||
		original.Extra["octo_progress_message_id"] != event.MessageID || original.Extra["octo_progress_closed"] == "true" ||
		original.Extra[teamClaimKey] != owner.stopTaskID ||
		a.ignoresGroupMessage(&original) {
		return complete()
	}
	team := readTeamProgress(original.Extra[teamProgressKey])
	target, kind, ok := a.typingTarget(&original)
	if team == nil || team.TaskID != owner.stopTaskID || !team.FinishedAt.IsZero() ||
		!ok || target != event.TargetID || kind != event.TargetType ||
		(original.ChatType == im.ChatTypeDirect && event.OperatorUID != original.UserID) {
		return complete()
	}
	originalScope, err := a.AuthorizeExecution(ctx, nil, &original)
	if err != nil || !permitsReply(source.Authority, originalScope) {
		return complete()
	}
	policy := originalScope.TeamPolicy
	if policy == nil || !policy.ProgressCard || policy.Mode == types.CollaborationModeOff {
		return complete()
	}

	// Coalesce repeated clicks by this operator, even with different event
	// scores. Never forward original text, attachments or submitted form data.
	key := uuid.NewSHA1(uuid.NameSpaceOID, []byte(event.MessageID+":stop:"+event.OperatorUID))
	cmd := "停止任务 " + owner.stopTaskID
	msg := &im.IncomingMessage{
		Platform: Platform, UserID: event.OperatorUID, UserName: event.OperatorUID,
		MessageID: "octo:" + a.uid + ":progress:" + key.String(),
		ChatType:  original.ChatType, ChatID: original.ChatID, ThreadID: original.ThreadID,
		MessageType: im.MessageTypeText, Content: cmd,
		Extra: map[string]string{
			"octo_addressed": "true", "octo_message_id": event.MessageID,
			"octo_progress_control": "true", "octo_command_text": cmd,
		},
	}
	for _, field := range []string{"octo_channel_id", "octo_channel_type", "octo_group_id", "octo_subarea_id"} {
		msg.Extra[field] = original.Extra[field]
	}
	if event.OperatorUID != original.UserID {
		if !policy.AllowAdminStop {
			return complete()
		}
		operator, err := a.AuthorizeExecution(ctx, nil, msg)
		if err != nil || operator == nil || !operator.CanManageScope ||
			operator.AccountID != originalScope.AccountID || operator.ScopeID != originalScope.ScopeID {
			return complete()
		}
	}
	if a.progressStopOwner(event.MessageID) != owner {
		return complete()
	}
	if err := a.accept(ctx, msg, handler); err != nil && !errors.Is(err, im.ErrScopeDenied) {
		return false, err
	}
	a.finishNoReply(ctx, msg)
	return complete()
}

// ActiveProgressInput accepts a native reply to a live card only. The IM
// service still verifies task ownership, room and policy. Never read the
// quoted display text as an identifier.
func (a *Adapter) ActiveProgressInput(cardID string) string {
	value, _ := a.progressOwners.Load(cardID)
	if owner, ok := value.(*progressOwner); ok && owner != nil {
		return owner.sourceID
	}
	return ""
}
