package octo

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
)

// ControlProductWait is called before the QA queue. The quote is a selector,
// never authority. Read both messages from the authenticated inbox and match
// the exact original author, location, session binding and frozen plan.
func (a *Adapter) ControlProductWait(ctx context.Context, msg *im.IncomingMessage, owner, session string, ch *im.IMChannel) (bool, error) {
	action := im.ProductWaitChoice(msg)
	if action == "" || a.db == nil || owner == "" || session == "" || ch == nil || ch.ID != a.channelID || ch.TenantID != a.tenantID {
		return false, nil
	}
	var cmd Inbox
	var native im.IncomingMessage
	if a.inboxQuery(ctx, msg.MessageID).Where("state = 'processing'").Take(&cmd).Error != nil ||
		json.Unmarshal([]byte(cmd.Input), &native) != nil || native.MessageID != msg.MessageID ||
		!a.sameTeamConversation(&native, msg) || im.ProductWaitChoice(&native) != action ||
		(native.ChatType == im.ChatTypeDirect && native.Quote.MessageID != msg.Quote.MessageID) {
		return true, im.ErrScopeDenied
	}
	if native.Quote == nil {
		// Do not take over ordinary "continue" unless this person has an
		// active product question. Never default to the most recent one.
		var count int64
		err := a.db.WithContext(ctx).Model(&Inbox{}).Where(
			"tenant_id = ? AND channel_id = ? AND state = 'processing' AND input LIKE ? AND input LIKE ?",
			a.tenantID, a.channelID, "%"+relayWindowKey+"%", "%"+owner+"%").Count(&count).Error
		if err != nil || count == 0 {
			return err != nil, err
		}
		return true, a.SendReply(ctx, msg, &im.ReplyMessage{Content: "请引用您要操作的原提问，@我回复「继续」「先答」或「停止」。", IsFinal: true})
	}
	stale := func() (bool, error) {
		return true, a.SendReply(ctx, msg, &im.ReplyMessage{Content: "当前没有可操作的等待任务。请核对本人原提问和收答截止时间。", IsFinal: true})
	}
	if native.Quote.SenderID != msg.UserID || !wire.DecimalID(native.Quote.MessageID) {
		return stale()
	}
	original := "octo:" + a.uid + ":" + native.Quote.MessageID
	var row Inbox
	var source im.IncomingMessage
	if original == msg.MessageID || a.inboxQuery(ctx, original).Take(&row).Error != nil ||
		json.Unmarshal([]byte(row.Input), &source) != nil || source.MessageID != original ||
		source.Extra["octo_message_id"] != native.Quote.MessageID || !a.sameTeamConversation(&source, &native) {
		return stale()
	}
	window, ok := readRelayWindow(source.Extra[relayWindowKey])
	if !ok || row.State != "processing" || window.Owner != owner || window.Closed ||
		(!window.PerRequest && !time.Now().Before(window.CollectBy)) {
		return stale()
	}
	plan, err := a.relayPlan(ctx, original)
	if err != nil || plan.Child != window.Plan {
		return stale()
	}
	scope, err := a.AuthorizeExecution(ctx, ch, &source)
	if err != nil || scope == nil || !permitsReply(row.Authority, scope) || !permitsReply(cmd.Authority, scope) {
		return true, im.ErrScopeDenied
	}
	origin := oi.RelayOrigin{ChannelID: a.channelID, ScopeID: scope.ScopeID, SessionID: session, UserID: source.UserID}
	binding := relaySource{source: a, channel: ch, msg: &source, scope: scope, origin: origin, original: original}
	role, err := binding.role(ctx)
	if err != nil {
		return true, im.ErrScopeDenied
	}
	// A configuration change invalidates old choices even before the next poll.
	store := oi.NewStore(a.db)
	permit, strategy, err := store.ExpertRestrictions(ctx, a.tenantID, ch.AgentID, scope.ScopeID)
	if err != nil || strategy == "local_only" || !permit(plan.TargetID) {
		return true, im.ErrScopeDenied
	}
	targets, err := store.RelayBindings(ctx, a.tenantID, scope.ScopeID, role)
	if t := targets[plan.TargetID]; err != nil || !t.Enabled || t.Revision != plan.Revision {
		return true, im.ErrScopeDenied
	}
	_, err = a.changeRelayWindow(ctx, &source, owner, plan.Child, func(current *relayWindow) error {
		// A replayed button/command cannot become valid simply by sitting
		// in an inbox until the choices would have appeared.
		if !current.Started.Equal(window.Started) || !current.CollectBy.Equal(window.CollectBy) ||
			(!current.PerRequest && !time.Now().Before(current.CollectBy)) || !current.choose(cmd.CreatedAt, action) {
			return oi.ErrRelayDenied
		}
		return nil
	})
	if err != nil {
		return stale()
	}
	if action == "stop" && !wire.DecimalID(source.Extra["octo_progress_message_id"]) {
		return true, a.SendReply(ctx, msg, &im.ReplyMessage{Content: "已停止等待，对方执行状态未知。", IsFinal: true})
	}
	a.finishNoReply(ctx, msg)
	return true, nil
}
