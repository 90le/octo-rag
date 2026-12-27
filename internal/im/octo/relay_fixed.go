package octo

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/im"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
)

// A fixed team already owns a parent. Keep the verified split, replacing
// only the synthetic batch scope with the current authenticated binding.
type fixedBatchChannel struct{ *relayChannel }

// LoadRelayBatch loads only the fixed assignment for this parent.
func (f fixedBatchChannel) LoadRelayBatch(ctx context.Context, tenant uint64, o oi.RelayOrigin, original string) (oi.RelayBatchInput, error) {
	in, err := f.relayChannel.LoadRelayBatch(ctx, tenant, o, original)
	if err == nil {
		in.Parent = f.in.Fixed.Parent.Scope
	}
	return in, err
}

func fixedParentKey(p *im.FixedProductPlan) string {
	if p == nil || p.Parent == nil || p.Parent.ParentOwner == "" || p.Parent.Scope.ID == "" {
		return ""
	}
	return "fixed:" + relayKey(p.Team.ID, strconv.FormatInt(p.Team.Revision, 10), p.Parent.Scope.ID, p.Parent.Scope.SessionID, p.Parent.Scope.UserID, p.Parent.ParentOwner)
}

func (f *relayChannel) bindFixedProducts(ctx context.Context, deadline time.Time) error {
	p, e := f.in.Fixed, f.source.productExecutor
	if p == nil || p.Parent == nil || p.Team.FixedTeam == nil || p.Grants == nil || len(p.Grants) != 0 || e == nil || e.rt == nil || e.rt != p.Parent.Runtime || len(f.selected) == 0 {
		return collaboration.ErrScope
	}
	b := p.Parent
	if b.Child != nil || b.Closing || b.Scope.TenantID != f.in.TenantID || b.Scope.SessionID != f.origin.SessionID || e.rt.CheckParent(ctx, b.Scope, b.ParentOwner) != nil {
		return collaboration.ErrScope
	}
	var batch *oi.RelayBatch
	hard := f.hard
	if raw := f.msg.Extra[relayWindowKey]; raw != "" {
		w, ok := readRelayWindow(raw)
		if !ok {
			return collaboration.ErrScope
		}
		if !w.PerRequest {
			// A fixed task admitted before per-request timing keeps its
			// original absolute cutoff and never adopts the new UI window.
			f.wait = 0
			hard = w.HardBy
		}
	}
	if !b.Deadline.IsZero() && (hard.IsZero() || b.Deadline.Before(hard)) {
		hard = b.Deadline
	}
	if hard.IsZero() && f.wait == 0 {
		hard = deadline
	}
	if len(f.products) > 0 {
		var err error
		if f.wait > 0 {
			batch, err = f.store.Relay(fixedBatchChannel{f}).PlanFixedProductsWithWait(collaboration.WithBinding(ctx, b), f.origin, f.original, hard, f.wait)
		} else {
			batch, err = f.store.Relay(fixedBatchChannel{f}).PlanFixedProducts(collaboration.WithBinding(ctx, b), f.origin, f.original, hard)
		}
		if err != nil {
			return err
		}
	} else if len(f.selected) != 1 {
		return collaboration.ErrScope
	}
	for i, t := range f.selected {
		name := ""
		for _, s := range p.Team.FixedTeam.Seats {
			if s.Kind == oi.TeamProduct && s.Ref == t.ID && s.Revision == t.Revision {
				name = s.Name
				break
			}
		}
		if name == "" || p.Grants[name].Ticket != "" {
			return collaboration.ErrScope
		}
		member := *f
		member.selected = []oi.RelayTarget{t}
		member.products = nil
		// A follow-up or evidence check belongs to this seat alone. Never
		// rebuild its question from the complete multi-product receipt.
		if len(f.in.Assignments) > 0 {
			if i >= len(f.in.Assignments) || toOIRelayTarget(f.in.Assignments[i].Target) != t {
				return collaboration.ErrScope
			}
			member.in.Assignments = f.in.Assignments[i : i+1 : i+1]
		}
		member.in.Recheck = func(check context.Context) error {
			if ctx.Err() != nil || (!hard.IsZero() && !time.Now().Before(hard)) || f.recheck(check) != nil {
				return collaboration.ErrScope
			}
			return e.rt.CheckParent(check, b.Scope, b.ParentOwner)
		}
		slot, proof, err := member.memberSource(ctx)
		if err != nil {
			return err
		}
		slot.scope = b.Scope
		digest := relayKey("fixed", proof, b.Scope.ID, b.ParentOwner, p.Team.ID, strconv.FormatInt(p.Team.Revision, 10), name)
		grant := &productGrant{fixed: &fixedQuestions{origin: f}, batch: batch, f: &member, parent: b, digest: digest, deadline: hard}
		if _, loaded := e.grants.LoadOrStore(slot, grant); loaded {
			return collaboration.ErrConflict
		}
		check := func(check context.Context) error {
			active, ok := e.grants.Load(slot)
			if !ok || active != grant || member.in.Recheck(check) != nil || member.verifyExpertAccess(check, t) != nil {
				return collaboration.ErrScope
			}
			return nil
		}
		p.Grants[name] = collaboration.FixedProductGrant{
			Ticket: digest, Check: check, Close: func() { e.grants.CompareAndDelete(slot, grant) },
			Followup: func(c context.Context, h collaboration.ExecutionHandle, question string) (string, func(bool), error) {
				if check(c) != nil {
					return "", nil, collaboration.ErrScope
				}
				return grant.prepareFollowup(c, h, question)
			},
			Read: func(c context.Context, h collaboration.ExecutionHandle) (string, error) {
				if check(c) != nil {
					return "", collaboration.ErrScope
				}
				body, question, e := grant.readFixed(c, h)
				if e != nil || f.in.Cite == nil || len(member.in.Assignments) != 1 {
					return body, e
				}
				if f.in.Track != nil {
					f.in.Track(t.ID, func(checkCtx context.Context) error { return f.CheckRelayOrigin(checkCtx, t, f.origin) })
				}
				marker, e := f.citation(c, t, oi.RelaySummarySource{Text: body, Question: question, Intent: member.in.Assignments[0].Intent})
				if e != nil {
					return "", e
				}
				return body + "\n" + marker, nil
			},
		}
	}
	_, err := f.pinPlan(ctx)
	return err
}

// Only opaque tickets are persisted. A follow-up never replaces the
// member's initial config, recipient, owner or native conversation.
type fixedQuestions struct {
	origin  *relayChannel
	tickets sync.Map // ticket -> *fixedQuestion
	runs    sync.Map // run ID -> *fixedQuestion
}
type fixedQuestion struct {
	previous                collaboration.ExecutionHandle
	child, question, prompt string
}

func (g *productGrant) readFixed(ctx context.Context, h collaboration.ExecutionHandle) (string, string, error) {
	if h.RunID == "" || h.Receipt == "" || h.Digest == "" || h.Cursor == 0 || g.fixed == nil || g.f.recheck(ctx) != nil {
		return "", "", collaboration.ErrScope
	}
	if raw, ok := g.fixed.runs.Load(h.RunID); ok {
		task := raw.(*fixedQuestion)
		body, digest, _, err := g.pollFollowup(ctx, task, h)
		if err != nil || digest != h.Digest {
			return "", "", collaboration.ErrScope
		}
		return body, task.question, nil
	}
	result, err := g.f.store.Relay(g.f).ReadFixedResult(ctx, g.f.origin, g.receipt(h))
	body := result.Text
	if err == nil && len(result.Attachments) > 0 && g.fixed.origin != nil {
		offers := g.fixed.origin.attachmentOffers(ctx, g.f.selected[0], result.Attachments)
		if len(offers) > 0 {
			raw, e := json.Marshal(offers)
			if e != nil {
				return "", "", e
			}
			body += "\nattachments: " + string(raw)
		}
	}
	var q string
	if len(g.f.in.Assignments) == 1 {
		q = g.f.in.Assignments[0].Question
	}
	return body, q, err
}

func (g *productGrant) prepareFollowup(ctx context.Context, previous collaboration.ExecutionHandle, proposed string) (string, func(bool), error) {
	f := g.f
	total, member := im.ExternalTurnBudget(f.in.MaxIterations)
	if g.fixed == nil || len(f.in.Assignments) != 1 || total <= 1 || member <= 1 || !f.in.AllowsProductInquiry() ||
		(!g.deadline.IsZero() && !time.Now().Before(g.deadline)) ||
		(g.f.wait == 0 && !time.Now().Before(previous.Deadline)) || f.checkRelaySupplement(ctx) != nil {
		return "", nil, collaboration.ErrScope
	}
	in, err := f.load(ctx)
	task := f.in.Assignments[0]
	q, ok := oi.LeadRelayQuestion(in.Question, proposed)
	if err != nil || !ok || toOIRelayTarget(task.Target) != f.selected[0] || oi.RelayQuestionIntent(in.Question) != oi.RelayConsult || oi.RelayQuestionIntent(task.Question) != oi.RelayConsult || oi.RelayQuestionIntent(q) != oi.RelayConsult || sameRelayQuestion(task.Question, q) || sameRelayQuestion(in.Question, q) {
		return "", nil, collaboration.ErrScope
	}
	// Re-read the authenticated receipt before granting another question.
	if _, _, err = g.readFixed(ctx, previous); err != nil {
		return "", nil, err
	}
	target := toOIRelayTarget(task.Target)
	var rows []relayClaim
	if f.source.db.WithContext(ctx).Where("tenant_id=? AND kind='question' AND target_id=? AND revision=? AND receipt=?", target.TenantID, target.ID, target.Revision, previous.Receipt).Limit(2).Find(&rows).Error != nil || len(rows) != 1 || !relayChild(rows[0].Child) || rows[0].Seq == 0 || rows[0].Seq >= previous.Cursor {
		return "", nil, collaboration.ErrScope
	}
	expert, err := f.store.ExternalExpert(ctx, target)
	if err != nil {
		return "", nil, err
	}
	prompt, err := expert.PrepareQuestion(q)
	if err != nil {
		return "", nil, err
	}
	ticket := relayKey("fixed-follow", g.digest, previous.RunID, previous.Digest, prompt)
	conflict := false
	ticketCount := 0
	g.fixed.tickets.Range(func(_, v any) bool {
		ticketCount++
		other := v.(*fixedQuestion)
		conflict = sameRelayQuestion(q, other.question) || previous.RunID == other.previous.RunID
		return !conflict
	})
	if conflict || ticketCount >= member-1 {
		return "", nil, collaboration.ErrConflict
	}
	next := &fixedQuestion{previous: previous, child: rows[0].Child, question: q, prompt: prompt}
	if _, found := g.fixed.tickets.LoadOrStore(ticket, next); found {
		return "", nil, collaboration.ErrConflict
	}
	return ticket, func(commit bool) {
		if !commit {
			g.fixed.tickets.CompareAndDelete(ticket, next)
		}
	}, nil
}

func (g *productGrant) pollFollowup(ctx context.Context, task *fixedQuestion, h collaboration.ExecutionHandle) (string, string, uint32, error) {
	prior := task.previous
	if h.MemberID != prior.MemberID || h.TurnID != prior.TurnID || h.Receipt == "" || h.Receipt == prior.Receipt || !time.Now().Before(h.Deadline) {
		return "", "", 0, collaboration.ErrScope
	}
	t := g.f.selected[0]
	native, err := g.f.native(ctx, t)
	if err != nil {
		return "", "", 0, err
	}
	native.previousChild, native.previousEnd = task.child, prior.Cursor
	var page oi.RelayReplyPage
	if h.Digest != "" {
		page, err = native.ReplayReplies(ctx, t, task.child, h.Receipt, h.Cursor)
	} else {
		page, err = native.SyncReplies(ctx, t, task.child, h.Receipt, 0)
	}
	if err != nil {
		return "", "", 0, err
	}
	for _, m := range page.Messages {
		if !m.Final {
			continue
		}
		replay, err := native.ReplayReplies(ctx, t, task.child, h.Receipt, m.Seq)
		if err != nil {
			return "", "", 0, err
		}
		result, digest, err := verifyEvidence(t, relayClaim{Child: task.child, Receipt: h.Receipt, Seq: m.Seq}, page, replay, prior.Digest)
		return result.Text, digest, m.Seq, err
	}
	return "", "", 0, nil
}

// Followup is available only for a verified previous run and a new grant.
// It never invokes Execute, creates a child, or retries an uncertain write.
func (e *ProductBotExecutor) Followup(ctx context.Context, previous collaboration.ExecutionHandle, w collaboration.Work) (collaboration.Result, error) {
	empty := collaboration.Result{}
	g, err := e.grant(w)
	if err != nil || g.fixed == nil || w.Run.PreviousRemote == nil || *w.Run.PreviousRemote != previous || w.Run.Remote.TurnID != "" || w.Run.Remote.Receipt != "" {
		return empty, collaboration.ErrScope
	}
	raw, ok := g.fixed.tickets.Load(w.Run.Query)
	if !ok {
		return empty, collaboration.ErrScope
	}
	task := raw.(*fixedQuestion)
	h := *w.Run.Remote
	if h.MemberID != previous.MemberID || h.RunID == previous.RunID || h.PlanRevision != previous.PlanRevision || task.previous != previous {
		return empty, collaboration.ErrScope
	}
	transportDeadline := h.Deadline
	if g.f.wait == 0 {
		if previous.Deadline.Before(h.Deadline) {
			h.Deadline = previous.Deadline
		}
		if !g.deadline.IsZero() && g.deadline.Before(h.Deadline) {
			h.Deadline = g.deadline
		}
	}
	sendDeadline := transportDeadline
	if g.f.wait == 0 {
		sendDeadline = h.Deadline
	}
	var cancel context.CancelFunc
	if !sendDeadline.IsZero() {
		ctx, cancel = context.WithDeadline(ctx, sendDeadline)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	defer cancel()
	if _, _, err = g.readFixed(ctx, previous); err != nil {
		return empty, err
	}
	t := g.f.selected[0]
	n, err := g.f.native(ctx, t)
	if err != nil {
		return empty, err
	}
	check := n.Check
	n.Check = func(c context.Context, target oi.RelayTarget) error {
		if e.rt.CheckOwner(c, w) != nil || g.f.checkRelaySupplement(c) != nil {
			return collaboration.ErrScope
		}
		return check(c, target)
	}
	if _, found := g.fixed.runs.LoadOrStore(h.RunID, task); found {
		return empty, collaboration.ErrRemoteUnknown
	}
	id, err := n.AskRelayProduct(ctx, t, task.child, relayKey("follow", w.Run.Query, previous.Receipt), task.prompt)
	if errors.Is(err, oi.ErrRelayInFlight) || errors.Is(err, ErrRelayWriteUnknown) {
		return empty, collaboration.ErrRemoteUnknown
	}
	if err != nil {
		return empty, err
	}
	if g.f.wait > 0 {
		confirmed, confirmErr := g.f.claims.ConfirmationTime(ctx, t, id)
		if confirmErr != nil || confirmed.IsZero() {
			return empty, oi.ErrRelayDenied
		}
		requestDeadline := confirmed.Add(g.f.wait)
		if !g.f.hard.IsZero() && g.f.hard.Before(requestDeadline) {
			requestDeadline = g.f.hard
		}
		if !transportDeadline.IsZero() && requestDeadline.After(transportDeadline) {
			requestDeadline = transportDeadline
		}
		h.Deadline = requestDeadline
	} else if h.Deadline.IsZero() {
		// Legacy calls always carried an absolute transport budget.
		return empty, oi.ErrRelayDenied
	}
	h.TurnID, h.Receipt = previous.TurnID, id
	return collaboration.Result{Remote: &h}, nil
}
