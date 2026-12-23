package octointegration

import (
	"context"
	"time"
)

// PlanFixedProducts validates the entire split before any seat is dispatched.
// The fixed parent owns scheduling. No child or question is opened here.
func (s *RelayStore) PlanFixedProducts(ctx context.Context, origin RelayOrigin, original string, deadline time.Time) (*RelayBatch, error) {
	return s.planRelayBatch(ctx, origin, original, deadline, 0)
}

// PlanFixedProductsWithWait validates the roster without assigning a shared
// root deadline. Each selected product receives its own confirmed send clock.
func (s *RelayStore) PlanFixedProductsWithWait(ctx context.Context, origin RelayOrigin, original string, hardDeadline time.Time, wait time.Duration) (*RelayBatch, error) {
	return s.planRelayBatch(ctx, origin, original, hardDeadline, wait)
}

// StartFixedProduct opens only the seat chosen by the coordinator. The exact
// question comes from the independently revalidated, pinned route.
func (b *RelayBatch) StartFixedProduct(ctx context.Context, t RelayTarget, deadline time.Time, owner MultiRelayAdapter) (RelayMemberReceipt, error) {
	return b.StartFixedProductWithWait(ctx, t, deadline, 0, owner)
}

// StartFixedProductWithWait applies a per-request wait to the selected seat.
func (b *RelayBatch) StartFixedProductWithWait(ctx context.Context, t RelayTarget, hardDeadline time.Time, wait time.Duration, owner MultiRelayAdapter) (RelayMemberReceipt, error) {
	ref := RelayMemberReceipt{Target: t, Original: b.original}
	for i, j := range b.jobs {
		if j.target.ID != t.ID || j.target.Revision != t.Revision || t.TenantID != b.input.Parent.TenantID {
			continue
		}
		if b.current(ctx, i) != nil || owner.CheckRelayOrigin(ctx, t, b.origin) != nil {
			break
		}
		var turn RelayTurn
		var child string
		var err error
		if wait > 0 {
			turn, child, err = b.store.OpenRelayTurnWithWait(ctx, t.TenantID, t.ID, t.Revision, b.origin, b.original, hardDeadline, wait)
		} else {
			turn, child, err = b.store.OpenRelayTurn(ctx, t.TenantID, t.ID, t.Revision, b.origin, b.original, hardDeadline)
		}
		if err != nil {
			return ref, err
		}
		if turn.State != "pending" {
			return ref, ErrRelayInFlight
		}
		ref.TurnID = turn.ID
		if err = b.store.Advance(ctx, t.TenantID, b.origin, turn.ID, "asking", "", 0); err != nil {
			return ref, err
		}
		ack, sendErr := owner.AskRelayProduct(ctx, t, child, turn.RequestKey, j.question)
		step, err := b.store.singleReceipt(ctx, t.TenantID, b.origin, turn.ID, "waiting", ack, sendErr)
		if step.Status == "unknown" {
			return ref, ErrRelayInFlight
		}
		if err != nil {
			return ref, err
		}
		row, thread, err := b.store.lookup(ctx, t.TenantID, b.origin, turn.ID)
		ref.QuestionID = ack
		if err != nil || step.Status != "waiting" || row.State != "waiting" || !ref.matches(row, thread) {
			return ref, ErrRelayInFlight
		}
		return ref, nil
	}
	return ref, ErrRelayDenied
}

// ReadFixedAnswer replays a confirmed observation without invoking the single
// product delivery or supplementary-question paths. No reply goes to the group.
func (s *RelayStore) ReadFixedAnswer(ctx context.Context, o RelayOrigin, ref RelayMemberReceipt) (string, error) {
	result, err := s.ReadFixedResult(ctx, o, ref)
	if err != nil {
		return "", err
	}
	return relayMaterial(result.Text)
}

// ReadFixedResult replays only the previously observed native span, including
// file identities. It does not download or authorize delivery of a file.
func (s *RelayStore) ReadFixedResult(ctx context.Context, o RelayOrigin, ref RelayMemberReceipt) (RelayReplyResult, error) {
	reader, ok := s.auth.(MultiRelayAdapter)
	if !ok || ref.Digest == "" || ref.Cursor == 0 {
		return RelayReplyResult{}, ErrRelayDenied
	}
	row, thread, err := s.lookup(ctx, ref.Target.TenantID, o, ref.TurnID)
	if err != nil || !ref.matches(row, thread) || row.State != "waiting" && row.State != "ready" {
		return RelayReplyResult{}, ErrRelayDenied
	}
	probe := &memberReplyReader{RelayReplyReader: reader, expected: ref.Digest, cursor: ref.Cursor}
	// Suppress the native review hook, which can ask another question.
	probe.RelayReplyReader = struct{ RelayReplyReader }{reader}
	result, err := s.PollReplies(ctx, ref.Target.TenantID, o, ref.TurnID, probe)
	if err != nil || result.Insufficient || result.Status != "ready" || (result.Text == "" && len(result.Attachments) == 0) ||
		(result.Text != "" && (reader.CheckRelayText(ctx, ref.Target, o, ref.Original, "answer", result.Text) != nil ||
			reader.CheckRelaySummary(ctx, ref.Target.TenantID, o, ref.Original, result.Text) != nil)) {
		return RelayReplyResult{}, ErrRelayDenied
	}
	return result, nil
}
