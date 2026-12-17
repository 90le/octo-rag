package octo

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/models/chat"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
)

type relayWindowContextKey struct{}

// The execution handle is private to the native parent. Workers cannot use
// their read capability to construct an employee answer.
func withRelayWindow(ctx context.Context, w relayWindow) context.Context {
	return context.WithValue(ctx, relayWindowContextKey{}, w)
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
	if f.in.Reply == nil || len(f.selected) == 0 || f.in.Recheck(ctx) != nil {
		return "", oi.ErrRelayDenied
	}
	input, err := f.LoadRelayInput(ctx, f.in.TenantID, f.origin, f.original)
	if err != nil {
		return "", err
	}
	window, single := ctx.Value(relayWindowContextKey{}).(relayWindow)
	if single {
		if len(f.selected) != 1 || len(sources) != 1 {
			return "", oi.ErrRelayDenied
		}
		early, err := f.closeRelayWait(ctx, window, 1, 1)
		if err != nil {
			return "", err
		}
		if early {
			return "未能在收答时限内完成核实，本题暂无可确认的产品结论。", nil
		}
	}
	for _, t := range f.selected {
		if f.CheckRelayOrigin(ctx, t, f.origin) != nil {
			return "", oi.ErrRelayDenied
		}
	}
	if !im.OctoTeamPolicyFor(f.channel).ShowNames {
		for i := range sources {
			if !sources[i].Local {
				sources[i].DisplayName = "产品助手"
			}
		}
	}
	if f.in.Review != nil {
		raw, marshalErr := json.Marshal(sources)
		if marshalErr != nil {
			return "", oi.ErrRelayDenied
		}
		answer, reviewErr := f.in.Review(ctx, string(raw))
		if reviewErr != nil || f.CheckRelaySummary(ctx, f.in.TenantID, f.origin, f.original, answer) != nil {
			return "", oi.ErrRelayDenied
		}
		return answer, nil
	}
	var model chat.Chat
	if f.in.Model != nil && oi.RelayQuestionIntent(input.Question) != oi.RelayRequest {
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
	if f.in.Recheck(ctx) != nil {
		return oi.ErrRelayDenied
	}
	if _, err := f.closeRelayWait(ctx, window, 0, 1); err != nil {
		return err
	}
	store := f.store.Relay(f)
	if turnID != "" {
		if err := store.Advance(ctx, f.in.TenantID, f.origin, turnID, "cancelled", "", 0); err != nil {
			return err
		}
	}
	return store.RelayGapAnswer(ctx, f.in.TenantID, f.origin, f.original)
}
