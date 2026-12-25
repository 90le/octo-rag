package octointegration

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// RelayMemberReceipt identifies a product reply within its authorized source.
// It carries only immutable references. Neither a handle nor the observation
// digest permits a new send or changes where the reply can be delivered.
type RelayMemberReceipt struct {
	Target                               RelayTarget
	Original, TurnID, QuestionID, Digest string
	Cursor                               uint32
}

func (r RelayMemberReceipt) matches(turn RelayTurn, thread relayThread) bool {
	return r.Target.Enabled && r.Target.TenantID == turn.TenantID && r.Target.ID == thread.TargetID &&
		r.Target.Revision == thread.TargetRevision && r.Target.GroupID == thread.GroupID &&
		turn.OriginalID == r.Original && turn.ID == r.TurnID && turn.QuestionID != "" && turn.QuestionID == r.QuestionID
}

// StartRelayMember performs only the initial question. It never calls an
// employee delivery method, even when the transport replies immediately.
func (s *RelayStore) StartRelayMember(ctx context.Context, target RelayTarget, o RelayOrigin, original string, deadline time.Time) (RelayMemberReceipt, error) {
	return s.startMember(ctx, target, o, original, deadline, 0, false)
}

// StartAdditionalRelayMember uses the target-bound turn claim, never the
// original single-answer key. The caller must have pinned the expanded roster.
func (s *RelayStore) StartAdditionalRelayMember(ctx context.Context, target RelayTarget, o RelayOrigin, original string, deadline time.Time) (RelayMemberReceipt, error) {
	return s.startMember(ctx, target, o, original, deadline, 0, true)
}

// StartRelayMemberWithWait starts each member's own external wait at its
// first trusted send confirmation.
func (s *RelayStore) StartRelayMemberWithWait(ctx context.Context, target RelayTarget, o RelayOrigin, original string, hardDeadline time.Time, wait time.Duration) (RelayMemberReceipt, error) {
	return s.startMember(ctx, target, o, original, hardDeadline, wait, false)
}

// StartAdditionalRelayMemberWithWait is the add-member variant with the same
// per-request confirmation clock.
func (s *RelayStore) StartAdditionalRelayMemberWithWait(ctx context.Context, target RelayTarget, o RelayOrigin, original string, hardDeadline time.Time, wait time.Duration) (RelayMemberReceipt, error) {
	return s.startMember(ctx, target, o, original, hardDeadline, wait, true)
}

func (s *RelayStore) startMember(ctx context.Context, target RelayTarget, o RelayOrigin, original string, deadline time.Time, wait time.Duration, additional bool) (RelayMemberReceipt, error) {
	ref := RelayMemberReceipt{Target: target, Original: original}
	step, err := s.startSingleRelay(ctx, target.TenantID, o, original, deadline, wait, &target, additional)
	ref.TurnID = step.TurnID
	if step.Status == "unknown" {
		return ref, ErrRelayInFlight
	}
	if err != nil {
		return ref, err
	}
	if step.Status == "queued" {
		// A durable member must have a verified native receipt to wait. An
		// unattempted question is safe to close and must not be sent on replay.
		if err = s.Advance(ctx, target.TenantID, o, step.TurnID, "cancelled", "", 0); err != nil {
			return ref, err
		}
		return ref, ErrRelayCapacity
	}
	if step.Status != "waiting" {
		return ref, ErrRelayDenied
	}
	row, thread, err := s.lookup(ctx, target.TenantID, o, step.TurnID)
	if err != nil {
		return ref, ErrRelayInFlight
	}
	ref.QuestionID = row.QuestionID
	if !ref.matches(row, thread) || row.State != "waiting" {
		return ref, ErrRelayInFlight
	}
	return ref, nil
}

// Reading a response must not execute the legacy supplementary-question hook.
// PollReplies has already verified sender, sequence and full replay at this
// point. Stop before it commits "ready", leaving the entry agent in charge of
// the evidence decision and final delivery. Replaying a changed span fails.
var errMemberObserved = errors.New("product reply observed")

type memberReplyReader struct {
	RelayReplyReader
	expected, observed, event string
	cursor                    uint32
}

func classifyRelayReplyEvent(result RelayReplyResult) string {
	switch {
	case result.Status == "clarification":
		return "clarification"
	case strings.TrimSpace(result.Text) == "":
		return "file_only"
	case result.Insufficient || RelayEvidenceNeed(result) == "evidence":
		return "insufficient"
	case RelayEvidenceNeed(result) == "employee":
		return "clarification"
	default:
		return "answered"
	}
}

func (r *memberReplyReader) ReviewRelayEvidence(ctx context.Context, target RelayTarget, turn RelayTurn, reply RelayReplyResult, digest string) (RelayReplyResult, string, error) {
	if r.expected == "" {
		r.observed, r.cursor, r.event = digest, reply.CursorSeq, classifyRelayReplyEvent(reply)
		return reply, digest, errMemberObserved
	}
	if r.expected != digest || r.cursor != reply.CursorSeq {
		return RelayReplyResult{}, "", ErrRelayDenied
	}
	if reviewer, ok := r.RelayReplyReader.(relayEvidenceReader); ok {
		return reviewer.ReviewRelayEvidence(ctx, target, turn, reply, digest)
	}
	return reply, digest, nil
}

// ReadRelayMember advances an authenticated read cursor. It never creates a
// thread or dispatches a message, including for an insufficient response.
func (s *RelayStore) ReadRelayMember(ctx context.Context, o RelayOrigin, ref RelayMemberReceipt) (RelayMemberReceipt, error) {
	reader, ok := s.auth.(RelayReplyReader)
	if !ok || ref.Digest != "" {
		return ref, ErrRelayDenied
	}
	row, thread, err := s.lookup(ctx, ref.Target.TenantID, o, ref.TurnID)
	if err != nil {
		return ref, err
	}
	if !ref.matches(row, thread) || ref.Cursor > row.CursorSeq || row.State != "waiting" {
		return ref, ErrRelayDenied
	}
	probe := &memberReplyReader{RelayReplyReader: reader}
	result, err := s.PollReplies(ctx, ref.Target.TenantID, o, ref.TurnID, probe)
	if errors.Is(err, errMemberObserved) {
		if probe.observed == "" || probe.cursor == 0 {
			return ref, ErrRelayDenied
		}
		event := probe.event
		if event == "" {
			event = "answered"
		}
		if err := s.advanceRelay(ctx, ref.Target.TenantID, o, ref.TurnID, "ready", probe.observed, probe.cursor, event, false); err != nil {
			return ref, err
		}
		ref.Digest, ref.Cursor = probe.observed, probe.cursor
		return ref, nil
	}
	if err != nil {
		return ref, err
	}
	if result.Status == "timeout" {
		return ref, context.DeadlineExceeded
	}
	ref.Cursor = result.CursorSeq
	return ref, nil
}

// DeliverRelayMember is called only by the entry owner. It reloads the source,
// replays the same observed answer and uses the original single-delivery key.
func (s *RelayStore) DeliverRelayMember(ctx context.Context, o RelayOrigin, ref RelayMemberReceipt) (SingleRelayStep, error) {
	if !validID(ref.Digest) || ref.Cursor == 0 {
		return SingleRelayStep{}, ErrRelayDenied
	}
	return s.resumeSingleRelay(ctx, ref.Target.TenantID, o, ref.TurnID, &ref)
}

// MatchesRelayMemberEvidence authenticates the original observation before
// a new question can reuse that remote subarea.
func MatchesRelayMemberEvidence(t RelayTarget, turn RelayTurn, child string, page RelayReplyPage) bool {
	span, err := readReplySpan(page, t, child, turn.QuestionID, 0)
	if err != nil || span.terminal.Seq == 0 || span.terminal.Seq != turn.CursorSeq {
		return false
	}
	raw, err := json.Marshal(span.parts)
	return err == nil && turn.AnswerRef == relayDigest(turn.ID, turn.QuestionID, string(raw))
}
