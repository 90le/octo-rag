package octo

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm/clause"
)

// RunProductRelay is called after IM admission, before the ordinary Agent.
// With no enabled target the original channel keeps all of its behavior.
func (a *Adapter) RunProductRelay(ctx context.Context, in im.ProductRelayInput) (handled bool, resultErr error) {
	if a.db == nil || a.api == nil || in.Message == nil || in.Channel == nil || in.Scope == nil || in.Message.ChatType != im.ChatTypeGroup ||
		in.Recheck == nil || in.Reply == nil || in.TenantID != a.tenantID || in.ChannelID != a.channelID || in.AgentID != in.Channel.AgentID || in.AccountID != in.Scope.AccountID {
		return false, nil
	}
	db := a.db.WithContext(ctx)
	// A restart can race with a pause or a role change. Once claimed, the
	// original receipt must never turn into an unrelated Agent execution.
	var claimed int64
	if err := db.Model(&relayClaim{}).Where("tenant_id = ? AND kind = 'plan' AND request_key = ?", a.tenantID,
		relayKey(in.ChannelID, in.Message.MessageID)).Count(&claimed).Error; err != nil {
		if relaySchemaAbsent(err) {
			return false, nil
		}
		return true, err
	}
	if claimed != 0 {
		defer func() {
			if !handled {
				handled, resultErr = true, oi.ErrRelayDenied
			}
		}()
	}
	// Preserve the persisted claim above even when the current message
	// explicitly narrows the set of permitted destinations.
	if !in.AllowsProductInquiry() {
		return false, nil
	}
	var enabled int64
	if err := db.Model(&oi.RelayTarget{}).Where("tenant_id = ? AND enabled = ?", a.tenantID, true).Count(&enabled).Error; err != nil || enabled == 0 {
		return false, nil
	}
	var receipt Inbox
	if err := a.inboxQuery(ctx, in.Message.MessageID).Take(&receipt).Error; err != nil || receipt.State != "processing" {
		return true, oi.ErrRelayDenied
	}
	if receipt.CreatedAt.IsZero() {
		return false, nil
	}
	o := oi.RelayOrigin{ChannelID: a.channelID, ScopeID: in.ScopeID, SessionID: in.SessionID, UserID: in.Message.UserID, Generation: receipt.CreatedAt.UnixNano()}
	f := &relayChannel{relaySource: &relaySource{source: a, channel: in.Channel, msg: in.Message, scope: in.Scope, origin: o, original: in.Message.MessageID}, in: in, claims: relayClaims{a.db}, store: oi.NewStore(a.db)}
	role, err := f.role(ctx)
	if err != nil {
		return false, nil
	}
	permit, strategy, err := f.store.ExpertRestrictions(ctx, a.tenantID, in.AgentID, o.ScopeID)
	if err != nil || strategy == "local_only" {
		return false, nil
	}
	f.strategy = strategy
	input, err := f.LoadRelayInput(ctx, a.tenantID, o, f.original)
	if err != nil {
		return false, nil
	}
	f.candidates, err = f.store.ExpertBindings(ctx, a.tenantID, o.ScopeID, role, permit, input.Question)
	if err != nil || len(f.candidates) == 0 {
		return false, nil
	}
	if strategy == "local_first" {
		local, e := f.ReadRelayLocal(ctx, a.tenantID, o, f.original)
		if e != nil || local != "" {
			return false, nil
		}
		f.localMiss = true
		input.LocalInsufficient = true
	}
	if in.Message.Quote != nil || oi.IsRelayContinuation(input.Question) {
		if err := f.continueTopic(ctx, receipt.CreatedAt, ""); err != nil {
			return false, nil
		}
		o = f.origin
		input.Origin, input.FollowupTurnID, input.FollowupGeneration = o, f.followup, f.previousGeneration
	}
	s := f.store.Relay(f)
	d, err := s.Route(ctx, a.tenantID, input)
	// Multiple question marks are unsafe inside one request, but explicit
	// boundaries can be validated independently without sending the whole text.
	splitQuestion := err == nil && d.Reason == "mixed_question" || errors.Is(err, oi.ErrInvalid) && strings.Contains(input.Question, "\n")
	if splitQuestion && f.followup == "" && strings.ContainsAny(input.Question, ";；\n") {
		split := oi.RelayDecision{Action: "clarify"}
		if _, e := s.ProductParts(ctx, a.tenantID, input, split); e == nil {
			d, err = split, nil
		}
	}
	if err != nil || d.Action == "local" {
		return false, nil
	}
	if len(oi.ExpertComparison(input.Question)) == 2 && d.Action != "clarify" {
		// No partial forwarding when only one of two names was authorized.
		return false, nil
	}
	if d.Action == "local_first" {
		local, e := f.ReadRelayLocal(ctx, a.tenantID, o, f.original)
		if e != nil || local != "" {
			return false, nil
		}
		f.localMiss = true
		input.LocalInsufficient = true
		d, err = s.Route(ctx, a.tenantID, input)
		if err != nil || d.Action != "product" {
			return false, nil
		}
	}
	// A freshly resolved, single-product question can resume the latest
	// uninterrupted session. Never infer a destination from the prior turn.
	if f.followup == "" && (d.Action == "product" || d.Action == "product_first") && !strings.ContainsAny(input.Question, ";；\n") &&
		!strings.Contains(input.Question, "新话题") && !strings.Contains(input.Question, "重新开始") {
		if f.continueTopic(ctx, receipt.CreatedAt, d.TargetID) == nil {
			o = f.origin
			input.Origin, input.FollowupTurnID, input.FollowupGeneration = o, f.followup, f.previousGeneration
			next, e := s.Route(ctx, a.tenantID, input)
			if e != nil || next.TargetID != d.TargetID || next.Revision != d.Revision || next.Action != d.Action {
				return true, oi.ErrRelayDenied
			}
		}
	}
	policy := im.OctoTeamPolicyFor(in.Channel)
	// A required internal check cannot be fulfilled by sending only an
	// external question. Use the existing local evidence worker for new
	// questions; don't create a new external thread for a pinned follow-up.
	if (d.Action == "product" || d.Action == "product_first") && (policy.Mode == types.CollaborationModeRequired || (in.AgentPolicy != nil && in.AgentPolicy.Mode == types.CollaborationModeRequired)) {
		joint := in.JointPolicy()
		if joint.Mode == types.CollaborationModeRequired {
			if input.FollowupTurnID != "" || in.Local == nil {
				return false, nil
			}
			d.Action = "joint"
		}
	}
	if d.Action == "joint" || d.Action == "clarify" {
		policy = in.JointPolicy()
		if policy.Mode == types.CollaborationModeOff {
			// Existing implicit grants stay single-product when internal work
			// is off. Only explicit product policy may schedule multiple queries.
			if strategy != "joint" || !in.ProductOnlyAllowed() {
				return false, nil
			}
			f.productsOnly = true
		}
	}
	// Separate clauses may include unrelated local material. They must all
	// resolve independently before any one product receives a question.
	if d.Action != "clarify" && len(strings.FieldsFunc(input.Question, func(r rune) bool {
		return r == ';' || r == '；' || r == '\n'
	})) > 1 {
		if claimed != 0 {
			return true, oi.ErrRelayDenied
		}
		return true, in.Reply(ctx, "请每次只询问一个产品，或为每个产品分别写出完整问题。")
	}
	deadline := receipt.CreatedAt.Add(time.Duration(min(180, policy.TimeoutSeconds)) * time.Second)
	if !time.Now().Before(deadline) {
		return true, context.DeadlineExceeded
	}
	switch d.Action {
	case "joint", "clarify":
		f.products, err = s.ProductParts(ctx, a.tenantID, input, d)
		if err != nil {
			if claimed != 0 {
				return true, oi.ErrRelayDenied
			}
			return true, in.Reply(ctx, "请按产品分别说明要核实的问题，每个产品单独写一句。")
		}
		for _, part := range f.products {
			sub := input
			sub.Product, sub.Question = part.Product, part.Question
			selected, e := s.Route(ctx, a.tenantID, sub)
			if e != nil || !f.selectTarget(selected) {
				return true, oi.ErrRelayDenied
			}
		}
		schedulerMode := policy.Mode
		if f.productsOnly {
			// Only the private relay transport scheduler receives this capacity.
			// No internal member, local retrieval or LLM can enter this roster.
			schedulerMode = types.CollaborationModeAuto
		}
		ctx = types.WithCollaborationConfig(ctx, &types.CollaborationConfig{Mode: schedulerMode, MaxConcurrency: policy.MaxConcurrency, TimeoutSeconds: policy.TimeoutSeconds})
	case "product", "product_first":
		if !f.selectTarget(d) {
			return true, oi.ErrRelayDenied
		}
	default:
		return false, nil
	}
	if err = f.pinPlan(ctx); err != nil {
		return true, err
	}
	ctx, release, err := f.bindRelayWindow(ctx, deadline)
	if err != nil {
		return true, err
	}
	defer release()
	if err := f.reserveHealth(ctx); err != nil {
		if !errors.Is(err, errRelayCooling) || claimed != 0 {
			return true, err
		}
		return true, f.relayNotice(ctx, o, "产品助手通信暂不可用，已暂停本次咨询。请稍后重试。")
	}
	defer f.finishHealth(ctx)
	deadline = f.window.hard
	if in.Progress != nil {
		in.Progress()
	}
	if len(f.products) > 0 {
		status, e := s.RunRelayBatch(ctx, o, f.original, deadline)
		if e == nil && status != "delivered" {
			e = oi.ErrRelayDenied
		}
		return true, e
	}
	work, stop := context.WithDeadline(ctx, f.window.cutoff)
	defer stop()
	detach := context.AfterFunc(f.window.partial, stop)
	defer detach()
	if f.window.partial.Err() != nil {
		stop()
	}
	err = f.single(work, s, f.window.cutoff)
	if ctx.Err() == nil && f.window.partial.Err() != nil && errors.Is(err, context.Canceled) {
		err = context.DeadlineExceeded
	}
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		// Never overwrite a reply with an uncertain outcome. Use the same
		// single-use path and the original, still-authorized audience.
		if f.CheckRelayOrigin(ctx, f.selected[0], o) == nil {
			return true, f.relayNotice(ctx, o, "本次未取得可核实的产品助手答复，请稍后再试。")
		}
	}
	return true, err
}

// An older schema has no relay transport. Other storage errors must not
// bypass the persisted plan guard on an already accepted request.
func relaySchemaAbsent(err error) bool {
	var postgres interface{ SQLState() string }
	return errors.As(err, &postgres) && postgres.SQLState() == "42P01" ||
		strings.HasPrefix(err.Error(), "no such table: octo_relay_")
}

func (f *relayChannel) selectTarget(d oi.RelayDecision) bool {
	t, ok := f.candidates[d.TargetID]
	if !ok || t.Revision != d.Revision || !t.Enabled {
		return false
	}
	f.selected = append(f.selected, t)
	return true
}

// Reserve the whole selection before the first native write. A replay cannot
// silently switch from one product to another or fan out after a rule edit.
func (f *relayChannel) pinPlan(ctx context.Context) error {
	parts := []string{f.origin.UserID, f.origin.ScopeID, f.origin.SessionID, strconv.FormatInt(f.origin.Generation, 10), strconv.Itoa(len(f.products))}
	if f.productsOnly {
		parts = append(parts, "products-only")
	}
	if f.followup != "" {
		parts = append(parts, f.followup, f.previousQuestion)
	}
	for _, t := range f.selected {
		parts = append(parts, t.ID, strconv.FormatInt(t.Revision, 10))
	}
	first := f.selected[0]
	row := relayClaim{TenantID: first.TenantID, Kind: "plan", RequestKey: relayKey(f.origin.ChannelID, f.original), TargetID: first.ID, Revision: first.Revision, Child: relayKey(parts...)}
	db := f.source.db.WithContext(ctx)
	result := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	if result.Error != nil || result.RowsAffected == 1 {
		return result.Error
	}
	var stored relayClaim
	if db.Where("tenant_id = ? AND kind = ? AND request_key = ?", row.TenantID, row.Kind, row.RequestKey).Take(&stored).Error != nil || stored != row {
		return oi.ErrRelayDenied
	}
	return nil
}

func (f *relayChannel) single(ctx context.Context, s *oi.RelayStore, deadline time.Time) error {
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	tenant, o := f.in.TenantID, f.origin
	existing, err := f.store.ExistingRelayTurns(ctx, tenant, o, f.original)
	if err != nil {
		return err
	}
	var step oi.SingleRelayStep
	switch len(existing) {
	case 0:
		step, err = s.StartSingleRelay(ctx, tenant, o, f.original, deadline)
	case 1:
		step, err = s.ResumeSingleRelay(ctx, tenant, o, existing[0].ID)
	default:
		return oi.ErrRelayDenied
	}
	delay := time.Second
	for err == nil {
		switch step.Status {
		case "delivered":
			return nil
		case "unknown":
			return ErrRelayWriteUnknown
		case "waiting", "unverified", "queued":
		case "timeout":
			return context.DeadlineExceeded
		default:
			return oi.ErrRelayDenied
		}
		select {
		case <-ctx.Done():
			err = ctx.Err()
		case <-time.After(delay):
			delay = min(5*time.Second, delay*2)
			step, err = s.ResumeSingleRelay(ctx, tenant, o, step.TurnID)
		}
	}
	if step.TurnID != "" && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		stop, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer done()
		_ = s.Advance(stop, tenant, o, step.TurnID, "cancelled", "", 0)
	}
	return err
}

func (f *relayChannel) relayNotice(ctx context.Context, o oi.RelayOrigin, text string) error {
	key := relayKey("answer", strconv.FormatUint(f.in.TenantID, 10), o.ChannelID, o.ScopeID, o.UserID, f.original)
	if err := f.window.claimAnswer(ctx, f.selected[0], key); err != nil {
		return err
	}
	send, id := relayReceiptContext(ctx)
	if e := f.in.Reply(send, text); e != nil || *id == "" {
		return ErrRelayWriteUnknown
	}
	keep, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if e := f.claims.Confirm(keep, f.selected[0], "answer", key, "", *id, 0); e != nil {
		return ErrRelayWriteUnknown
	}
	return nil
}
