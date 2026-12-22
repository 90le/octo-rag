package octo

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// A platform click has its own event ID, but a proposal has only one decision
// and one receipt. Keep the exact triggering event separately for recovery.
const confirmationOriginKey = "octo_card_origin_event_key"

func confirmationReceiptKey(binding confirmationCard) string {
	raw, _ := json.Marshal([]any{"octo-confirmation-receipt", binding.TenantID, binding.ChannelID, binding.ProposalID, binding.MessageID})
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

// The event only identifies a stored binding. Neither the operation nor its
// target is ever taken from data supplied by a card or a language model.
func (a *Adapter) acceptConfirmationEvent(
	ctx context.Context,
	event storedCardEvent,
	handler func(context.Context, *im.IncomingMessage) error,
) (bool, error) {
	var binding confirmationCard
	err := a.db.WithContext(ctx).
		Where("tenant_id = ? AND channel_id = ? AND message_id = ? AND state IN ?",
			a.tenantID, a.channelID, event.MessageID, []string{"sent", "closed"}).
		First(&binding).
		Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if binding.State == "closed" {
		return true, a.setCardEventState(ctx, event.EventKey, "processed")
	}
	var proposal octobusiness.Proposal
	err = a.db.WithContext(ctx).Where("tenant_id = ? AND channel_id = ? AND id = ?",
		a.tenantID, a.channelID, binding.ProposalID).First(&proposal).Error
	if err != nil {
		return false, err
	}
	// Late clicks from the same page or a later scan cannot create a second
	// receipt. Pending transport retries belong to the original inbox row.
	if proposal.Status != "pending" {
		return true, a.setCardEventState(ctx, event.EventKey, "processed")
	}
	var source Inbox
	if err = a.inboxQuery(ctx, proposal.SourceMessageID).First(&source).Error; err != nil {
		return false, err
	}
	var msg im.IncomingMessage
	if json.Unmarshal([]byte(source.Input), &msg) != nil || msg.MessageID != proposal.SourceMessageID ||
		msg.UserID != proposal.UserID {
		return false, errors.New("invalid original confirmation context")
	}
	target, kind, ok := a.typingTarget(&msg)
	if !ok || event.OperatorUID != proposal.UserID || event.TargetID != target || event.TargetType != kind ||
		(event.ActionID != "knowledge_confirm" && event.ActionID != "knowledge_cancel") {
		return true, a.setCardEventState(ctx, event.EventKey, "processed")
	}
	scope, err := a.AuthorizeExecution(ctx, nil, &msg)
	if err != nil || scope == nil || scope.AccountID != proposal.AccountID ||
		scope.ScopeID != proposal.ScopeID ||
		!permitsReply(source.Authority, scope) {
		return true, a.setCardEventState(ctx, event.EventKey, "processed")
	}
	if name := safeDisplayName(scope.SenderName); name != "" {
		msg.UserName = name
	} else if msg.UserName == "" || msg.UserName == msg.UserID {
		msg.UserName = "发起人"
	}
	receiptKey := confirmationReceiptKey(binding)
	msg.MessageID = fmt.Sprintf("octo:%s:card:%s", a.uid, receiptKey)
	msg.MessageType = im.MessageTypeText
	msg.Content = "确认 " + proposal.ID
	if event.ActionID == "knowledge_cancel" {
		msg.Content = "取消 " + proposal.ID
	}
	msg.Quote = nil
	msg.FileKey, msg.FileName, msg.FileSize = "", "", 0
	// A confirmation is a new input. Never inherit the parent team's claim,
	// progress card, file-delivery owner, quote or quality evidence.
	msg.Extra = map[string]string{
		"octo_channel_id": msg.Extra["octo_channel_id"], "octo_channel_type": msg.Extra["octo_channel_type"],
		"octo_group_id": msg.Extra["octo_group_id"], "octo_subarea_id": msg.Extra["octo_subarea_id"],
		"octo_addressed": msg.Extra["octo_addressed"], "octo_card_event_key": receiptKey,
		confirmationOriginKey: event.EventKey, "octo_message_id": event.MessageID, "octo_command_text": msg.Content,
	}
	if err := a.accept(ctx, &msg, handler); err != nil {
		// This direct handler returns errors only before Confirm starts. Keep
		// pre-execution transient failures eligible for a durable retry.
		if !errors.Is(err, im.ErrScopeDenied) {
			_ = a.inboxQuery(context.WithoutCancel(ctx), msg.MessageID).
				Where("state = ? AND error_code = ?", "failed", "dispatch_failed").
				Updates(map[string]any{"state": "queued", "error_code": "", "updated_at": time.Now()}).
				Error
		}
		return false, err
	}
	var saved Inbox
	err = a.inboxQuery(ctx, msg.MessageID).First(&saved).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return true, a.setCardEventState(ctx, event.EventKey, "processed")
	}
	if err != nil {
		return false, err
	}
	if saved.State == "queued" {
		var admitted im.IncomingMessage
		if json.Unmarshal([]byte(saved.Input), &admitted) != nil || admitted.MessageID != saved.MessageID {
			return false, errors.New("invalid stored confirmation input")
		}
		if admitted.Extra[confirmationOriginKey] != event.EventKey {
			// The first authorized click owns a queued retry, even if the
			// second click requests the opposite action.
			return true, a.setCardEventState(ctx, event.EventKey, "processed")
		}
		if err := a.dispatch(ctx, &admitted, handler); err != nil {
			if !errors.Is(err, im.ErrScopeDenied) {
				_ = a.inboxQuery(context.WithoutCancel(ctx), msg.MessageID).
					Where("state = ? AND error_code = ?", "failed", "dispatch_failed").
					Updates(map[string]any{"state": "queued", "error_code": "", "updated_at": time.Now()}).
					Error
			}
			return false, err
		}
	}
	return true, a.setCardEventState(ctx, event.EventKey, "processed")
}

func (a *Adapter) setCardEventState(ctx context.Context, key string, state string) error {
	return a.db.WithContext(ctx).
		Model(&storedCardEvent{}).
		Where("tenant_id = ? AND channel_id = ? AND event_key = ?", a.tenantID, a.channelID, key).
		Updates(map[string]any{"state": state, "updated_at": time.Now()}).
		Error
}

// Prior releases used one inbox ID per click. An upgrade may therefore find
// two admitted inputs for one card. Prefer a receipt that was already saved
// (including pending or uncertain delivery) over generating a new one.
func (a *Adapter) priorConfirmationReceipt(ctx context.Context, binding confirmationCard, event storedCardEvent, current string) (bool, error) {
	prefix := "octo:" + a.uid + ":card:"
	legacy := a.db.WithContext(ctx).Model(&storedCardEvent{}).Select("? || event_key", prefix).
		Where("tenant_id = ? AND channel_id = ? AND message_id = ? AND operator_uid = ?",
			a.tenantID, a.channelID, event.MessageID, event.OperatorUID).
		Where("target_id = ? AND target_type = ? AND action_id IN ?",
			event.TargetID, event.TargetType, []string{"knowledge_confirm", "knowledge_cancel"})
	var count int64
	err := a.db.WithContext(ctx).Model(&Inbox{}).
		Where("tenant_id = ? AND channel_id = ? AND message_id <> ?", a.tenantID, a.channelID, current).
		Where("message_id = ? OR message_id IN (?)", prefix+confirmationReceiptKey(binding), legacy).
		Where("attempts > 0 OR state IN ?", []string{"delivered", "reply_pending"}).Count(&count).Error
	return count != 0, err
}

// Recovery invokes the same handler: only a matching durable event may enter
// the direct path; ordinary messages continue through the existing dispatcher.
func (a *Adapter) confirmationHandler(
	next func(context.Context, *im.IncomingMessage) error,
) func(context.Context, *im.IncomingMessage) error {
	return func(ctx context.Context, msg *im.IncomingMessage) error {
		key := msg.Extra["octo_card_event_key"]
		if key == "" {
			return next(ctx, msg)
		}
		if len(key) != 64 || msg.MessageID != fmt.Sprintf("octo:%s:card:%s", a.uid, key) {
			return im.ErrScopeDenied
		}
		origin := msg.Extra[confirmationOriginKey]
		if origin == "" {
			// Legacy queued inputs used the platform event key as their
			// receipt ID. Keep them recoverable after an upgrade.
			origin = key
		}
		var event storedCardEvent
		if a.db.WithContext(ctx).
			Where("tenant_id = ? AND channel_id = ? AND event_key = ?", a.tenantID, a.channelID, origin).
			First(&event).
			Error != nil {
			return im.ErrScopeDenied
		}
		action := cardAction{
			EventID: event.EventID, MessageID: event.MessageID, ChannelID: event.TargetID,
			ChannelType: byte(event.TargetType), OperatorUID: event.OperatorUID, ActionID: event.ActionID,
		}
		if cardEventKey(action) != origin {
			return im.ErrScopeDenied
		}
		var binding confirmationCard
		if a.db.WithContext(ctx).
			Where("tenant_id = ? AND channel_id = ? AND message_id = ? AND state = ?",
				a.tenantID, a.channelID, event.MessageID, "sent").
			First(&binding).
			Error != nil {
			return im.ErrScopeDenied
		}
		if msg.Extra[confirmationOriginKey] != "" && confirmationReceiptKey(binding) != key {
			return im.ErrScopeDenied
		}
		var proposal octobusiness.Proposal
		if a.db.WithContext(ctx).
			Where("tenant_id = ? AND channel_id = ? AND id = ? AND user_id = ?",
				a.tenantID, a.channelID, binding.ProposalID, event.OperatorUID).
			First(&proposal).
			Error != nil {
			return im.ErrScopeDenied
		}
		target, kind, ok := a.typingTarget(msg)
		if !ok || target != event.TargetID || kind != event.TargetType || msg.UserID != event.OperatorUID ||
			msg.Extra["octo_message_id"] != event.MessageID {
			return im.ErrScopeDenied
		}
		cancel := event.ActionID == "knowledge_cancel"
		if !cancel && event.ActionID != "knowledge_confirm" {
			return im.ErrScopeDenied
		}
		command := "确认 " + proposal.ID
		if cancel {
			command = "取消 " + proposal.ID
		}
		if msg.Content != command {
			return im.ErrScopeDenied
		}
		makePrincipal := func(scope *im.ExecutionScope) octobusiness.Principal {
			return octobusiness.Principal{
				TenantID:                  a.tenantID,
				AccountID:                 scope.AccountID,
				ChannelID:                 a.channelID,
				ScopeID:                   scope.ScopeID,
				ScopeName:                 scope.ScopeName,
				GroupID:                   msg.Extra["octo_group_id"],
				SubareaID:                 msg.Extra["octo_subarea_id"],
				UserID:                    msg.UserID,
				UserName:                  scope.SenderName,
				MessageID:                 msg.MessageID,
				MessageText:               command,
				IsDirect:                  msg.ChatType == im.ChatTypeDirect,
				KnowledgeBaseIDs:          scope.KnowledgeBaseIDs,
				ManageKnowledgeBaseIDs:    scope.ManageKnowledgeBaseIDs,
				CanManageScope:            scope.CanManageScope,
				CanCreateKnowledgeBase:    scope.AllowKnowledgeCreation,
				ReadIssueScopeIDs:         scope.ReadIssueScopeIDs,
				ReadIssueKnowledgeBaseIDs: scope.ReadIssueKnowledgeBaseIDs,
			}
		}
		scope, err := a.AuthorizeExecution(ctx, nil, msg)
		if err != nil || scope == nil || scope.AccountID != proposal.AccountID ||
			scope.ScopeID != proposal.ScopeID {
			return im.ErrScopeDenied
		}
		var saved Inbox
		if a.inboxQuery(ctx, msg.MessageID).First(&saved).Error != nil ||
			!permitsReply(saved.Authority, scope) {
			return im.ErrScopeDenied
		}
		if msg.Extra[confirmationOriginKey] == "" && proposal.Status != "pending" {
			alreadySent, err := a.priorConfirmationReceipt(ctx, binding, event, msg.MessageID)
			if err != nil {
				return err
			}
			if alreadySent {
				a.finishNoReply(ctx, msg)
				return nil
			}
		}
		p := makePrincipal(scope)
		p.Validate = func(callCtx context.Context) (octobusiness.Principal, error) {
			fresh, err := a.AuthorizeExecution(callCtx, nil, msg)
			if err != nil || fresh == nil || !permitsReply(saved.Authority, fresh) {
				return octobusiness.Principal{}, im.ErrScopeDenied
			}
			return makePrincipal(fresh), nil
		}
		// Match the native IM path: storage and parser services depend on the
		// current tenant configuration, not just the numeric tenant ID.
		var tenant types.Tenant
		if err := a.db.WithContext(ctx).Where("id = ?", a.tenantID).First(&tenant).Error; err != nil {
			return err
		}
		ctx = context.WithValue(ctx, types.TenantIDContextKey, a.tenantID)
		ctx = context.WithValue(ctx, types.TenantInfoContextKey, &tenant)
		ctx = context.WithValue(ctx, types.LanguageContextKey, types.DefaultLanguage())
		ctx = context.WithValue(ctx, types.UserIDContextKey, fmt.Sprintf("system-%d", a.tenantID))
		ctx = context.WithValue(ctx, types.TenantRoleContextKey, types.TenantRoleViewer)
		ctx = types.WithPrincipal(
			ctx,
			types.Principal{
				Type: types.PrincipalIMUser,
				ID:   fmt.Sprintf("%d:%s:%s:%s", a.tenantID, a.channelID, msg.Platform, msg.UserID),
			},
		)
		ctx = types.WithIMKnowledgeScope(ctx, scope.KnowledgeBaseIDs)
		if scope.OpenOriginals != nil {
			ctx = types.WithIMOriginals(ctx, scope.OpenOriginals)
		}
		result, err := a.business.Confirm(octobusiness.WithPrincipal(ctx, p), proposal.ID, cancel)
		text := "操作未确认完成，状态可能未知。请先检查知识库和操作记录，再决定是否重新发起。"
		if err != nil && !cancel {
			// A rejected preview (for example a changed revision) can leave
			// the proposal pending. The card is single-use. Keep the original
			// authorized text command available without replaying the click.
			var pending int64
			if err := a.db.WithContext(ctx).Model(&octobusiness.Proposal{}).
				Where("tenant_id = ? AND channel_id = ? AND id = ? AND user_id = ?",
					a.tenantID, a.channelID, proposal.ID, event.OperatorUID).
				Where("status = ? AND expires_at > ?", "pending", time.Now()).Count(&pending).Error; err == nil && pending == 1 {
				text = "本次确认未通过，操作仍待处理。请重新预览，或由发起人在本会话发送「取消 " + proposal.ID + "」。"
			}
		}
		if err == nil && result != nil {
			if result.Action == octobusiness.IssueProposalAction {
				text = confirmationTerminalText(result, time.Now())
			} else {
				switch result.Status {
				case "completed":
					text = "知识变更已执行。"
				case "cancelled":
					text = "知识变更已取消。"
				}
			}
		}
		// SendReply persists its result before attempting delivery. A transport
		// error must not cause the mutation to run again.
		_ = a.SendReply(ctx, msg, &im.ReplyMessage{Content: text, IsFinal: true})
		return nil
	}
}
