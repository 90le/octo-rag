package octo

import (
	"context"
	"errors"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/models/chat"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
)

// The execution handle is private to the native parent. Workers cannot use
// their read capability to construct an employee answer.
func withRelayWindow(ctx context.Context, w relayWindow) context.Context {
	return withOctoTurnState(ctx, func(s *octoTurnState) {
		copyW := w
		s.relayWindow = &copyW
	})
}

// LeadBatchReviewer allows a native runtime batch to return verified evidence
// to the live entry. A legacy inbox recovery has no such in-process owner.
func (f *relayChannel) LeadBatchReviewer() oi.RelayAnswerReviewer {
	if f.in.Review == nil {
		return nil
	}
	return f
}

// ReviewRelayAnswer is called only after replay of the observed digest and
// bounded evidence checks. Check the owner again after a slow model call.
func (f *relayChannel) ReviewRelayAnswer(ctx context.Context, sources []oi.RelaySummarySource) (string, error) {
	if f.in.Reply == nil || len(f.selected) == 0 || f.recheck(ctx) != nil {
		return "", oi.ErrRelayDenied
	}
	input, err := f.LoadRelayInput(ctx, f.in.TenantID, f.origin, f.original)
	if err != nil {
		return "", err
	}
	var window relayWindow
	single := false
	if st := octoTurnStateFromContext(ctx); st != nil && st.relayWindow != nil {
		window = *st.relayWindow
		single = true
	}
	if single {
		if len(f.selected) != 1 || len(sources) != 1 {
			return "", oi.ErrRelayDenied
		}
		early, err := f.closeRelayWait(ctx, window, 1, 1)
		if err != nil {
			return "", err
		}
		if early {
			if len(sources) == 0 || (sources[0].Text == "" && len(sources[0].Attachments) == 0) {
				return "未能在收答时限内完成核实，本题暂无可确认的产品结论。", nil
			}
		}
	}
	for _, t := range f.selected {
		if f.CheckRelayOrigin(ctx, t, f.origin) != nil {
			return "", oi.ErrRelayDenied
		}
	}
	if len(f.in.Assignments) == 1 && len(sources) == 1 && !sources[0].Local {
		sources[0].Intent = f.in.Assignments[0].Intent
	}
	if !im.OctoTeamPolicyFor(f.channel).ShowNames {
		for i := range sources {
			if !sources[i].Local {
				sources[i].DisplayName = "产品助手"
			}
		}
	}
	if f.in.Review != nil {
		raw, err := f.leadEvidence(ctx, sources)
		if err != nil {
			return "", err
		}
		answer, reviewErr := f.in.Review(ctx, raw)
		if reviewErr != nil || f.CheckRelaySummary(ctx, f.in.TenantID, f.origin, f.original, answer) != nil {
			return "", oi.ErrRelayDenied
		}
		return answer, nil
	}
	if f.recoverTurn != "" && len(sources) == 1 {
		name, e := f.store.RelaySourceName(ctx, f.selected[0])
		if e != nil {
			return "", e
		}
		if !im.OctoTeamPolicyFor(f.channel).ShowNames {
			name = "外部智能体"
		}
		sources[0].DisplayName, sources[0].External = name, true
	}
	var model chat.Chat
	if f.in.Model != nil && (len(sources) != 1 || sources[0].Intent != oi.RelayRequest) {
		model, err = f.in.Model(ctx)
		if err != nil {
			model = nil
		}
	}
	// Leave some of the reserved budget for validation and the actual send.
	check := ctx
	if end, ok := ctx.Deadline(); ok {
		var cancel context.CancelFunc
		check, cancel = context.WithDeadline(ctx, end.Add(-max(500*time.Millisecond, time.Until(end)/5)))
		defer cancel()
	}
	answer, partial, err := oi.SynthesizeRelayAnswer(check, model, input.Question, sources)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		answer, partial, err = oi.SynthesizeRelayAnswer(ctx, nil, input.Question, sources)
	}
	if err != nil || f.CheckRelaySummary(ctx, f.in.TenantID, f.origin, f.original, answer) != nil {
		return "", oi.ErrRelayDenied
	}
	if single && partial && f.in.WaitProgress != nil {
		f.in.WaitProgress(im.ProductWaitProgress{Phase: "partial", CollectBy: window.CollectBy, Received: 1, Total: 1})
	}
	return answer, nil
}

// The normal parent close path cancels queued and active local work. Never
// label an unacknowledged ask as cancelled or initiate a second ask.
func (f *relayChannel) finishRelayGap(ctx context.Context, window relayWindow, turnID string) error {
	if err := f.checkRelayDeliveryControl(ctx); err != nil {
		return err
	}
	if !window.Closed && window.Choice != "answer" {
		if _, err := f.closeRelayWait(ctx, window, 0, 1); err != nil {
			return err
		}
	}
	store := f.store.Relay(f)
	if turnID != "" {
		if err := store.Advance(ctx, f.in.TenantID, f.origin, turnID, "cancelled", "", 0); err != nil {
			return err
		}
	}
	return store.RelayGapAnswer(ctx, f.in.TenantID, f.origin, f.original)
}

// finishRelayNotSent is the owner-side terminal path after an adapter proved
// that an explicit stop or answer won before native transport I/O. Stop closes
// without a reply; answer emits the normal single gap under its delivery key.
func (f *relayChannel) finishRelayNotSent(ctx context.Context) error {
	window, state, present, err := f.persistedRelayControl(ctx)
	if err != nil || !present {
		return oi.ErrRelayDenied
	}
	switch window.Choice {
	case "stop":
		if state == "processing" {
			f.finishRelayStopNoReply(ctx)
		}
		if state == "processing" || state == "finished" {
			return nil
		}
	case "answer":
		if state == "processing" {
			return f.deliverSingleOutcome(ctx, window, "")
		}
	}
	return oi.ErrRelayDenied
}

func (f *relayChannel) intentFor(t oi.RelayTarget) string {
	for _, part := range f.in.Assignments {
		if toOIRelayTarget(part.Target) == t {
			return part.Intent
		}
	}
	return ""
}

func (f *relayChannel) citation(ctx context.Context, t oi.RelayTarget, source oi.RelaySummarySource) (string, error) {
	name, err := f.store.RelaySourceName(ctx, t)
	if err != nil {
		return "", err
	}
	if !im.OctoTeamPolicyFor(f.channel).ShowNames {
		name = "外部智能体"
	}
	status := ""
	if f.intentFor(t) == oi.RelayRequest {
		status = oi.RelayReceiptText(source)
	}
	return f.in.Cite(name, source.Text, status, func(c context.Context) error {
		return f.CheckRelayOrigin(c, t, f.origin)
	}, t.ID), nil
}

func (f *relayChannel) leadEvidence(ctx context.Context, sources []oi.RelaySummarySource) (string, error) {
	return f.leadEvidenceForTargets(ctx, f.selected, sources)
}
