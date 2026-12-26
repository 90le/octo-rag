package octointegration

import (
	"context"
	"slices"
)

// Supplemental questions run only inside a previously admitted waiting turn.
// A ready turn may replay the exact evidence but must never ask again.
type relayEvidenceReader interface {
	ReviewRelayEvidence(context.Context, RelayTarget, RelayTurn, RelayReplyResult, string) (RelayReplyResult, string, error)
}

// Preserve optional channel capabilities across the batch parent wrapper.
func (a *relayBatchAttempt) ReviewRelayEvidence(ctx context.Context, t RelayTarget, row RelayTurn, r RelayReplyResult, digest string) (RelayReplyResult, string, error) {
	if reviewer, ok := a.MultiRelayAdapter.(relayEvidenceReader); ok {
		return reviewer.ReviewRelayEvidence(ctx, t, row, r, digest)
	}
	return r, digest, nil
}

// VerifyRelaySupplement applies the same authenticated span and replay rules
// as PollReplies. No files are promoted into a text answer.
func VerifyRelaySupplement(t RelayTarget, child, question string, observed, replay RelayReplyPage) (RelayReplyResult, error) {
	a, err := readReplySpan(observed, t, child, question, 0)
	if err != nil || a.terminal.Seq == 0 {
		return RelayReplyResult{}, ErrRelayDenied
	}
	b, err := readReplySpan(replay, t, child, question, 0)
	if err != nil || !slices.Equal(a.parts, b.parts) || b.terminal != a.terminal || b.result().Text == "" {
		return RelayReplyResult{}, ErrRelayDenied
	}
	return b.result(), nil
}

// RelayEvidenceNeed inspects only structured reply fields, never natural language.
func RelayEvidenceNeed(r RelayReplyResult) string {
	if r.Status == "clarification" {
		return "employee"
	}
	if r.Status == "ready" && r.Insufficient {
		return "evidence"
	}
	return ""
}
