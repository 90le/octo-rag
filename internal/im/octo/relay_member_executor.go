package octo

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
)

// ProductBotExecutor runs only on a freshly admitted native turn. The
// scheduler owns work and leases; this map holds non-serializable capabilities,
// never the state of a task. Endpoint IDs alone do not authorize any work.
type ProductBotExecutor struct {
	rt     *collaboration.Runtime
	grants sync.Map // productSlot -> *productGrant
}

type productSlot struct {
	scope  collaboration.Scope
	target collaboration.MemberRef
}

type productGrant struct {
	fixed    *fixedQuestions
	batch    *oi.RelayBatch
	f        *relayChannel
	parent   *collaboration.Binding
	digest   string
	deadline time.Time
}

// NewOctoProductBotExecutor binds the native channel to the shared scheduler.
func NewOctoProductBotExecutor(rt *collaboration.Runtime) *ProductBotExecutor {
	return &ProductBotExecutor{rt: rt}
}

// Kind identifies the Octo product channel.
func (*ProductBotExecutor) Kind() collaboration.MemberKind {
	return collaboration.MemberOctoProduct
}

func (e *ProductBotExecutor) grant(w collaboration.Work) (*productGrant, error) {
	raw, ok := e.grants.Load(productSlot{w.Scope, w.Member.Target})
	h := w.Run.Remote
	if !ok || h == nil || h.MemberID != w.Member.ID || h.RunID != w.Run.ID || h.Attempt != w.Run.Attempt || h.RequestID == "" {
		return nil, collaboration.ErrScope
	}
	g := raw.(*productGrant)
	if w.Member.ConfigJSON != g.digest || (!g.deadline.IsZero() && !time.Now().Before(g.deadline)) {
		return nil, collaboration.ErrScope
	}
	if previous := w.Run.PreviousRemote; previous != nil {
		if g.fixed == nil {
			return nil, collaboration.ErrScope
		}
		raw, ok := g.fixed.tickets.Load(w.Run.Query)
		if !ok || raw.(*fixedQuestion).previous != *previous {
			return nil, collaboration.ErrScope
		}
	} else if w.Run.Query != g.digest {
		return nil, collaboration.ErrScope
	}
	return g, nil
}

// Capabilities rejects a Web session, a replayed model argument,
// an old channel role, or a grant that no longer owns the original parent.
func (e *ProductBotExecutor) Capabilities(ctx context.Context, w collaboration.Work) error {
	g, err := e.grant(w)
	if err != nil {
		return err
	}
	if err := g.f.recheck(ctx); err != nil {
		return err
	}
	if g.f.verifyExpertAccess(ctx, g.f.selected[0]) != nil {
		return collaboration.ErrScope
	}
	return nil
}

// Execute sends an admitted question and returns its native receipt.
func (e *ProductBotExecutor) Execute(ctx context.Context, w collaboration.Work) (collaboration.Result, error) {
	g, err := e.grant(w)
	if err != nil || w.Run.Remote.TurnID != "" || w.Run.Remote.Receipt != "" || w.Run.PreviousRemote != nil {
		return collaboration.Result{}, collaboration.ErrScope
	}
	h := *w.Run.Remote
	// h.Deadline bounds only this transport invocation. The reply wait is
	// persisted per request and starts at the trusted send confirmation.
	var cancel context.CancelFunc
	if !h.Deadline.IsZero() {
		ctx, cancel = context.WithDeadline(ctx, h.Deadline)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	defer cancel()
	f := *g.f
	// Every native operation rechecks the current lease, not only the
	// admission preceding a possibly slow directory or membership lookup.
	f.in.Reply = nil
	prevGuard := g.f.recheckGuard
	f.recheckGuard = func(check context.Context) error {
		if prevGuard != nil {
			if err := prevGuard(check); err != nil {
				return err
			}
		}
		return e.rt.CheckOwner(check, w)
	}
	var ref oi.RelayMemberReceipt
	hard := g.f.hard
	if !g.parent.Deadline.IsZero() && (hard.IsZero() || g.parent.Deadline.Before(hard)) {
		hard = g.parent.Deadline
	}
	if hard.IsZero() && g.f.wait == 0 {
		hard = g.deadline
	}
	if g.f.wait > 0 && g.batch != nil {
		ref, err = g.batch.StartFixedProductWithWait(ctx, f.selected[0], hard, g.f.wait, &f)
	} else if g.f.wait > 0 && g.fixed != nil {
		ref, err = f.store.Relay(&f).StartAdditionalRelayMemberWithWait(ctx, f.selected[0], f.origin, f.original, hard, g.f.wait)
	} else if g.f.wait > 0 {
		ref, err = f.store.Relay(&f).StartRelayMemberWithWait(ctx, f.selected[0], f.origin, f.original, hard, g.f.wait)
	} else if g.batch != nil {
		ref, err = g.batch.StartFixedProduct(ctx, f.selected[0], hard, &f)
	} else if g.fixed != nil {
		ref, err = f.store.Relay(&f).StartAdditionalRelayMember(ctx, f.selected[0], f.origin, f.original, hard)
	} else {
		ref, err = f.store.Relay(&f).StartRelayMember(ctx, f.selected[0], f.origin, f.original, hard)
	}
	if errors.Is(err, oi.ErrRelayInFlight) || errors.Is(err, ErrRelayWriteUnknown) {
		return collaboration.Result{}, collaboration.ErrRemoteUnknown
	}
	if err != nil {
		var notSent *oi.RelayNotSentError
		if errors.As(err, &notSent) && notSent.StoppedBeforeDispatch() {
			return collaboration.Result{}, errors.Join(collaboration.ErrStoppedBeforeDispatch, err)
		}
		return collaboration.Result{}, err
	}
	h.TurnID, h.Receipt = ref.TurnID, ref.QuestionID
	lookupCtx, stopLookup := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	requestDeadline, turnErr := f.store.Relay(&f).LookupTiming(lookupCtx, f.in.TenantID, f.origin, ref.TurnID)
	stopLookup()
	if g.f.wait > 0 && (turnErr != nil || requestDeadline.IsZero()) {
		// The question is already confirmed; do not replay it with a weaker
		// or invented fallback deadline if its durable clock cannot be read.
		return collaboration.Result{}, collaboration.ErrRemoteUnknown
	}
	if turnErr == nil && !requestDeadline.IsZero() {
		if !h.Deadline.IsZero() && requestDeadline.After(h.Deadline) {
			requestDeadline = h.Deadline
		}
		h.Deadline = requestDeadline
	}
	return collaboration.Result{Remote: &h}, nil
}

// Cancel reports that stopping local work cannot undo a sent question.
func (*ProductBotExecutor) Cancel(context.Context, collaboration.Work) error {
	return collaboration.ErrCancelUnsupported
}

func (g *productGrant) receipt(h collaboration.ExecutionHandle) oi.RelayMemberReceipt {
	return oi.RelayMemberReceipt{
		Target: g.f.selected[0], Original: g.f.original, TurnID: h.TurnID,
		QuestionID: h.Receipt, Cursor: h.Cursor, Digest: h.Digest,
	}
}

// Lookup checks the bound request without repeating a write.
func (e *ProductBotExecutor) Lookup(ctx context.Context, w collaboration.Work) (collaboration.Result, error) {
	g, err := e.grant(w)
	if err != nil {
		return collaboration.Result{}, err
	}
	h := *w.Run.Remote
	if w.Run.PreviousRemote != nil {
		raw, ok := g.fixed.runs.Load(h.RunID)
		if !ok {
			return collaboration.Result{}, collaboration.ErrScope
		}
		_, digest, cursor, err := g.pollFollowup(ctx, raw.(*fixedQuestion), h)
		if err != nil {
			return collaboration.Result{}, err
		}
		h.Cursor, h.Digest = cursor, digest
		result := collaboration.Result{Remote: &h}
		if digest != "" {
			result.Answer = "已定位补充答复，等待入口核对。"
		}
		return result, nil
	}
	ref, err := g.f.store.Relay(g.f).ReadRelayMember(ctx, g.f.origin, g.receipt(h))
	if errors.Is(err, oi.ErrRelayDenied) || errors.Is(err, oi.ErrRelayRevoked) {
		return collaboration.Result{}, collaboration.ErrScope
	}
	if err != nil {
		return collaboration.Result{}, err
	}
	h.Cursor, h.Digest = ref.Cursor, ref.Digest
	result := collaboration.Result{Remote: &h}
	if ref.Digest != "" {
		// Keep the private reply in its native history. Only the entry owner
		// may replay that exact digest, review it and send the final answer.
		result.Answer = "已定位产品答复，等待入口核对。"
	}
	return result, nil
}

func (f *relayChannel) memberSource(ctx context.Context) (productSlot, string, error) {
	authority := types.ChannelCollaborationFromContext(ctx)
	if authority == nil || authority.Platform != string(Platform) || authority.Reauthorize == nil ||
		authority.TenantID != f.in.TenantID || authority.ChannelID != f.origin.ChannelID ||
		authority.ScopeID != f.origin.ScopeID || authority.SenderID != f.origin.UserID ||
		authority.ChatID != f.msg.ChatID || authority.ThreadID != f.msg.ThreadID ||
		authority.AccountID != f.in.AccountID || authority.SessionID != f.origin.SessionID ||
		len(f.selected) != 1 || len(f.products) != 0 || authority.Reauthorize(ctx) != nil {
		return productSlot{}, "", collaboration.ErrScope
	}
	t := f.selected[0]
	in, err := f.LoadRelayInput(ctx, t.TenantID, f.origin, f.original)
	if err != nil || f.CheckRelayOrigin(ctx, t, f.origin) != nil {
		return productSlot{}, "", collaboration.ErrScope
	}
	scope := oi.RelayBatchParent(t.TenantID, f.origin, f.original)
	target := collaboration.MemberRef{Kind: collaboration.MemberOctoProduct, Ref: t.ID, Version: t.Revision}
	digest := relayKey(scope.ID, scope.UserID, scope.SessionID, f.original, relayScopeKey(*f.scope), f.in.AgentID,
		f.in.AccountID, t.ID, strconv.FormatInt(t.Revision, 10), t.ConnectionRevision, f.strategy, f.followup, in.Question)
	return productSlot{scope, target}, digest, nil
}

// Inbox recovery can run before the old process's last heartbeat expires.
// Wait for that exact outstanding lease once. ResumeLocalParent performs
// another CAS and a fresh admission, so a live owner cannot be displaced.
func (e *ProductBotExecutor) awaitLease(ctx context.Context, slot productSlot, digest string, deadline time.Time) error {
	group, err := e.rt.Store.Read(ctx, slot.scope)
	if err != nil {
		return err
	}
	if group.Status != "active" || group.OriginDigest != digest || group.ParentWait == nil ||
		len(group.Members) != 1 || group.Members[0].Target != slot.target || len(group.Members[0].Runs) != 1 {
		return collaboration.ErrConflict
	}
	lease := group.ParentLease
	run := group.Members[0].Runs[0]
	if run.Owner != "" && run.Lease.After(lease) {
		lease = run.Lease
	}
	if (!deadline.IsZero() && !lease.Before(deadline)) || !lease.Before(group.ParentWait.Until) {
		return collaboration.ErrConflict
	}
	if delay := time.Until(lease); delay > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
	return nil
}

func (e *ProductBotExecutor) runSingle(ctx context.Context, f *relayChannel, deadline time.Time) error {
	if e.rt == nil || (!deadline.IsZero() && !time.Now().Before(deadline)) {
		return collaboration.ErrScope
	}
	slot, digest, err := f.memberSource(ctx)
	if err != nil {
		return err
	}
	var b *collaboration.Binding
	if f.recoverTurn != "" {
		// Never acquire a fresh parent when resuming an observed receipt.
		err = collaboration.ErrConflict
	} else {
		b, err = e.rt.AcquireRecoverableParent(ctx, slot.scope, digest)
	}
	if errors.Is(err, collaboration.ErrConflict) {
		if err := e.awaitLease(ctx, slot, digest, deadline); err != nil {
			return err
		}
		b, err = e.rt.ResumeLocalParent(ctx, slot.scope, digest, func(check context.Context) error {
			current, proof, checkErr := f.memberSource(check)
			if checkErr != nil || current != slot || proof != digest {
				return collaboration.ErrScope
			}
			return nil
		})
	}
	if err != nil {
		return err
	}
	runDeadline := deadline
	if b.Recovered && (runDeadline.IsZero() || b.WaitUntil.Before(runDeadline)) {
		runDeadline = b.WaitUntil
	}
	var cancel context.CancelFunc
	if runDeadline.IsZero() {
		ctx, cancel = context.WithCancel(ctx)
	} else {
		ctx, cancel = context.WithDeadline(ctx, runDeadline)
	}
	defer cancel()
	ctx, stop := b.Start(ctx)
	defer stop()
	defer b.End(false)
	windowLimit := f.uiDeadline
	if windowLimit.IsZero() {
		windowLimit = deadline
	}
	if windowLimit.IsZero() {
		windowLimit = time.Now().Add(f.wait)
	}
	window, err := f.openRelayWindow(ctx, windowLimit)
	if err != nil {
		if control, state, present, controlErr := f.persistedRelayControl(ctx); controlErr == nil && present {
			if control.Choice == "stop" {
				_ = f.checkRelayStopControl(ctx)
				return nil
			}
			if state == "processing" && (control.Choice == "answer" || control.Closed ||
				(control.PerRequest && errors.Is(err, context.DeadlineExceeded))) {
				// Explicit terminal controls are not reopened or turned into
				// an ordinary failure after restart.
				return f.deliverSingleOutcome(ctx, control, "")
			}
		}
		return err
	}
	ctx = withRelayWindow(ctx, window)
	member := *f
	prevGuard := f.recheckGuard
	member.recheckGuard = func(check context.Context) error {
		if ctx.Err() != nil {
			return collaboration.ErrScope
		}
		if prevGuard != nil {
			if err := prevGuard(check); err != nil {
				return err
			}
		}
		return e.rt.CheckParent(check, b.Scope, b.ParentOwner)
	}
	g := &productGrant{f: &member, parent: b, digest: digest, deadline: deadline}
	if _, loaded := e.grants.LoadOrStore(slot, g); loaded {
		return collaboration.ErrConflict
	}
	defer e.grants.CompareAndDelete(slot, g)
	if err = member.checkRelayStopControl(ctx); err != nil {
		return err
	}
	if b.Recovered {
		// Reattach to the original read checkpoint only. Never spawn work
		// on a recovered receipt, even if no native acknowledgement exists.
		err = e.rt.Store.Change(b.Context(ctx), b.Scope, func(group *collaboration.Group) error {
			if !group.Rebinding || group.OriginDigest != digest || group.ParentWait == nil ||
				string(group.ParentWait.Snapshot) != digest || len(group.Members) != 1 ||
				group.Members[0].Target != slot.target || len(group.Members[0].Runs) != 1 {
				return collaboration.ErrScope
			}
			v := group.Members[0].Runs[0]
			if v.State != "waiting" && v.State != "succeeded" || v.Remote == nil ||
				v.Remote.TurnID == "" || v.Remote.Receipt == "" || (f.recoverTurn != "" && v.Remote.TurnID != f.recoverTurn) {
				return collaboration.ErrRemoteUnknown
			}
			group.Rebinding = false
			return nil
		})
	} else {
		if window.Choice == "answer" || window.Closed {
			return g.f.deliverSingleOutcome(ctx, window, "")
		}
		// The external wait never becomes an internal member execution limit.
		cfg := &types.CollaborationConfig{Mode: types.CollaborationModeAuto}
		if err = e.rt.ConfigureLocal(ctx, b.Scope, b.ParentOwner, cfg); err != nil {
			return err
		}
		waitUntil := deadline
		if waitUntil.IsZero() {
			waitUntil = time.Now().Add(24 * time.Hour)
		}
		if err = b.SaveWait(ctx, []byte(digest), waitUntil); err != nil {
			return err
		}
		_, err = e.rt.SpawnBatch(b.Context(ctx), b.Scope, []collaboration.SpawnRequest{
			{Key: digest, Name: "product", Target: slot.target, Config: digest, Query: digest},
		})
	}
	if err != nil {
		return err
	}
	err = g.waitSingle(ctx, slot, window)
	if shouldCancelRelayTurn(err) {
		// Close only an acknowledged local wait. Never recast an ambiguous
		// question or entry delivery as cancelled, nor claim remote recall.
		// Preserve verified "ready" replies on synthesis or non-revocation errors;
		// only genuine revocation cancels a ready turn.
		record, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		if e.rt.CheckParent(record, b.Scope, b.ParentOwner) == nil {
			rows, lookupErr := f.store.ExistingRelayTurns(record, f.in.TenantID, f.origin, f.original)
			if lookupErr == nil && len(rows) == 1 && shouldCancelRelayTurnState(rows[0].State, err) {
				_ = f.store.Relay(f).Advance(record, f.in.TenantID, f.origin, rows[0].ID, "cancelled", "", 0)
			}
		}
	}
	return err
}

func shouldCancelRelayTurn(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, oi.ErrRelayDenied) || errors.Is(err, oi.ErrRelayRevoked)
}

func shouldCancelRelayTurnState(state string, err error) bool {
	switch state {
	case "waiting":
		return shouldCancelRelayTurn(err)
	case "ready":
		revoked := errors.Is(err, oi.ErrRelayRevoked) || (errors.Is(err, oi.ErrRelayDenied) && !errors.Is(err, oi.ErrRelayNotSent))
		return revoked && !errors.Is(err, oi.ErrSynthesisFailed)
	default:
		return false
	}
}

func (g *productGrant) waitSingle(ctx context.Context, slot productSlot, window relayWindow) error {
	resumeSlot := types.ParkWorkerSlot(ctx)
	defer resumeSlot()
	b := g.parent
	for {
		group, err := b.Runtime.Store.Read(ctx, b.Scope)
		if err != nil {
			return err
		}
		if !b.Runtime.IsLocal(group) || group.ParentOwner != b.ParentOwner || !time.Now().Before(group.ParentLease) ||
			group.Rebinding || group.Status != "active" || group.OriginDigest != g.digest ||
			len(group.Members) != 1 || group.Members[0].Target != slot.target || len(group.Members[0].Runs) != 1 {
			return collaboration.ErrScope
		}
		v := group.Members[0].Runs[0]
		switch v.State {
		case "queued", "running", "waiting":
			if err := g.f.checkRelayStopControl(ctx); err != nil {
				return err
			}
			early, checkErr := g.f.checkRelayWait(ctx, window, 0, 1)
			if checkErr != nil {
				return checkErr
			}
			if early {
				// An explicit early answer preserves any already persisted reply
				// and otherwise emits one neutral gap. Never infer an external
				// cancellation or retry a send that may be in flight.
				return g.f.deliverSingleOutcome(ctx, window, remoteTurnID(v.Remote))
			}
			turnID := remoteTurnID(v.Remote)
			if turnID != "" {
				wakeTurn, unsubTurn := collaboration.SubscribeRemoteWakeup(turnID)
				waitCtx, cancelWait := context.WithCancel(ctx)
				doneWatch := make(chan struct{})
				go func() {
					defer close(doneWatch)
					select {
					case <-waitCtx.Done():
					case <-wakeTurn:
						cancelWait()
					}
				}()
				_, err = b.Wait(waitCtx, group.NextSequence, time.Second)
				cancelWait()
				<-doneWatch
				unsubTurn()
			} else {
				_, err = b.Wait(ctx, group.NextSequence, time.Second)
			}
			if err != nil && !errors.Is(err, context.Canceled) {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
		case "succeeded":
			if err := g.f.checkRelayDeliveryControl(ctx); err != nil {
				return err
			}
			h := v.Remote
			if v.CancelRequested || h == nil || h.Digest == "" || h.PlanRevision != group.PlanRevision ||
				h.MemberID != group.Members[0].ID || h.RunID != v.ID || h.Attempt != v.Attempt {
				return collaboration.ErrConflict
			}
			step, err := g.f.store.Relay(g.f).DeliverRelayMember(ctx, g.f.origin, g.receipt(*h))
			if err != nil {
				return err
			}
			if step.Status == "unknown" {
				return ErrRelayWriteUnknown
			}
			if step.Status != "delivered" {
				return oi.ErrRelayDenied
			}
			done, err := b.Runtime.Finish(b.Context(ctx), b.Scope, group.NextSequence)
			if err != nil {
				return err
			}
			if !done {
				return collaboration.ErrConflict
			}
			return nil
		case "needs_attention":
			return ErrRelayWriteUnknown
		case "timed_out":
			return g.f.deliverSingleOutcome(ctx, window, remoteTurnID(v.Remote))
		case "failed", "cancelled":
			control, _, present, err := g.f.persistedRelayControl(ctx)
			if err != nil || !present {
				return oi.ErrRelayDenied
			}
			if control.Choice == "stop" {
				g.f.finishRelayStopNoReply(ctx)
				return nil
			}
			if control.Choice == "answer" {
				return g.f.deliverSingleOutcome(ctx, window, remoteTurnID(v.Remote))
			}
			return oi.ErrRelayDenied
		default:
			return oi.ErrRelayDenied
		}
	}
}

func remoteTurnID(h *collaboration.ExecutionHandle) string {
	if h == nil {
		return ""
	}
	return h.TurnID
}

// deliverSingleOutcome is the owner's terminal fallback for one durable
// product request. It first preserves a reply already committed before the
// request ended. With no committed reply it emits the single neutral gap
// answer, so expiry never becomes final_reply_missing and never re-asks.
func (f *relayChannel) deliverSingleOutcome(ctx context.Context, window relayWindow, turnID string) error {
	if err := f.checkRelayDeliveryControl(ctx); err != nil {
		return err
	}
	rows, err := f.store.ExistingRelayTurns(ctx, f.in.TenantID, f.origin, f.original)
	if err != nil {
		return err
	}
	if len(rows) > 1 {
		return oi.ErrRelayDenied
	}
	if len(rows) == 1 {
		row := rows[0]
		if row.State == "ready" && row.QuestionID != "" && row.AnswerRef != "" && row.CursorSeq > 0 && row.ReceiptID == "" {
			if row.WaitSeconds > 0 && row.ConfirmedAt <= 0 {
				return oi.ErrRelayDenied
			}
			ref := oi.RelayMemberReceipt{
				Target: f.selected[0], Original: f.original, TurnID: row.ID,
				QuestionID: row.QuestionID, Digest: row.AnswerRef, Cursor: row.CursorSeq,
			}
			step, err := f.store.Relay(f).DeliverRelayMember(ctx, f.origin, ref)
			if err != nil {
				return err
			}
			if step.Status == "unknown" {
				return ErrRelayWriteUnknown
			}
			if step.Status != "delivered" {
				return oi.ErrRelayDenied
			}
			return nil
		}
		if row.State != "cancelled" {
			turnID = row.ID
		}
	}
	return f.finishRelayGap(ctx, window, turnID)
}
