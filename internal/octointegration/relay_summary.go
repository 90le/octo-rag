package octointegration

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
)

// Progress uses the original channel's coalescing callback, never a new card.
func (b *RelayBatch) Progress(ctx context.Context) (bool, error) {
	_, done, err := b.snapshot(ctx)
	return done, err
}

func (b *RelayBatch) snapshot(ctx context.Context) (map[string]string, bool, error) {
	if err := b.verify(ctx); err != nil {
		return nil, false, err
	}
	g, err := b.binding.Runtime.Store.Read(ctx, b.input.Parent)
	if err != nil || g.Status != "active" {
		return nil, false, ErrRelayDenied
	}
	v := g.StatusView()
	status := types.ChannelCollaborationStatus{GroupID: v.GroupID, Revision: v.Revision}
	states := map[string]string{}
	done := true
	for _, t := range v.Tasks {
		switch t.Status {
		case "succeeded", "failed", "cancelled", "timed_out", "interrupted", "taken_over":
		default:
			done = false
		}
		states[t.ID] = t.Status
		status.Tasks = append(status.Tasks, types.ChannelCollaborationTask{ID: t.ID, RunID: t.RunID, Name: t.Name, Status: t.Status, Started: t.Status != "queued"}.Public(b.channel.RoleLabel))
	}
	out := map[string]string{}
	for _, r := range b.requests() {
		state := states[g.Requests[r.Key]]
		if state == "" {
			return nil, false, ErrRelayDenied
		}
		out[r.Name] = state
	}
	if b.channel.Progress != nil {
		b.channel.Progress(status)
	}
	return out, done, nil
}

// budgetRelaySummary preserves the labels and disclaimer. Short sources
// return unused space to longer ones. Check each complete section before
// clipping, including local evidence which has no product disclosure gate.
func (b *RelayBatch) budgetRelaySummary(ctx context.Context, lines []string) (string, error) {
	const footer = "各来源独立列示。如有冲突，请核实后采用，产品助手答复未经本地核验。"
	const marker = "…（已截断）"
	const limit = 2000
	const separator = "\n\n"
	left := limit - utf8.RuneCountInString(footer) - len(lines)*len(separator)
	order := make([]int, len(lines))
	sizes := make([]int, len(lines))
	total := 0
	for i, line := range lines {
		order[i], sizes[i] = i, utf8.RuneCountInString(line)
		total += sizes[i]
	}
	check := func(text string) error {
		return b.adapter.CheckRelaySummary(ctx, b.input.Parent.TenantID, b.origin, b.original, text)
	}
	if total > left {
		for _, line := range lines {
			if check(line) != nil {
				return "", ErrRelayDenied
			}
		}
		slices.SortStableFunc(order, func(a, b int) int { return sizes[a] - sizes[b] })
		for pos, i := range order {
			budget := left / (len(lines) - pos)
			if sizes[i] > budget {
				keep := budget - utf8.RuneCountInString(marker)
				if keep <= 0 {
					return "", ErrRelayDenied
				}
				lines[i] = string([]rune(lines[i])[:keep]) + marker
				sizes[i] = budget
			}
			left -= sizes[i]
		}
	}
	answer := strings.Join(lines, separator) + separator + footer
	if utf8.RuneCountInString(answer) > limit || check(answer) != nil {
		return "", ErrRelayDenied
	}
	return answer, nil
}

// Deliver is parent-only. Re-read verified replies and apply all current
// disclosure checks. No attachment, raw reference or child reply is forwarded.
func (b *RelayBatch) Deliver(ctx context.Context) (string, error) {
	states, done, err := b.snapshot(ctx)
	if err != nil {
		return "", err
	}
	if !done {
		return "waiting", nil
	}
	tenant := b.input.Parent.TenantID
	ctx, cancel := context.WithDeadline(ctx, time.Unix(b.jobs[0].turn.Deadline, 0))
	defer cancel()
	lines := []string{"【本地知识】\n\n未取得可核实内容"}
	b.mu.Lock()
	local := b.local
	b.mu.Unlock()
	if states["relay_local"] == "succeeded" && local != "" {
		lines[0] = "【本地知识】\n\n" + local
	}
	var accepted []int
	requests := b.requests()
	for i, j := range b.jobs {
		if b.current(ctx, i) != nil {
			return "", ErrRelayDenied
		}
		line := "【产品助手 · " + j.name + "】\n\n未取得可核实内容"
		if states[requests[i+1].Name] == "succeeded" {
			result, err := b.store.PollReplies(ctx, tenant, b.origin, j.turn.ID, b.adapter)
			if err != nil {
				return "", ErrRelayDenied
			}
			text, err := relayMaterial(result.Text)
			if err == nil && (result.Status == "ready" || result.Status == "clarification") {
				if result.Status == "clarification" {
					text = "需要补充信息\n\n" + text
				}
				line = "【产品助手 · " + j.name + "】\n\n" + text
				if b.adapter.CheckRelayText(ctx, j.target, b.origin, b.original, "answer", line) != nil {
					return "", ErrRelayDenied
				}
				accepted = append(accepted, i)
			}
		}
		lines = append(lines, line)
	}
	answer, err := b.budgetRelaySummary(ctx, lines)
	if err != nil {
		return "", err
	}
	key := singleRelayKey("answer", tenant, b.origin, b.original)
	// Fence even a local-only failure report. Store no body in the request map.
	p := b.binding
	if err = p.Runtime.Store.Change(ctx, p.Scope, func(g *collaboration.Group) error {
		if g.Status != "active" || g.ParentOwner != p.ParentOwner || time.Now().After(g.ParentLease) || g.Requests[key] != "" || len(g.Requests) >= 512 {
			return ErrRelayDenied
		}
		g.Requests[key] = p.Scope.ID
		return nil
	}); err != nil {
		return "", err
	}
	for _, i := range accepted {
		if err = b.current(ctx, i); err != nil {
			return "", err
		}
	}
	// Advance performs a live check before taking the target lock. Never
	// wrap all sources in a transaction across remote authorization calls.
	// A failed claim leaves earlier claims fenced for reconciliation.
	for _, i := range accepted {
		if err = b.store.Advance(ctx, tenant, b.origin, b.jobs[i].turn.ID, "delivering", "", 0); err != nil {
			return "", err
		}
	}
	if err = b.verify(ctx); err != nil {
		return "", err
	}
	ack, sendErr := b.adapter.ReplyRelayOrigin(ctx, tenant, b.origin, b.original, key, answer)
	status := "delivered"
	if sendErr != nil || !validID(ack) {
		status = "unknown"
	}
	for _, i := range accepted {
		if _, err := b.store.singleReceipt(ctx, tenant, b.origin, b.jobs[i].turn.ID, "delivered", ack, sendErr); err != nil {
			return "unknown", err
		}
	}
	return status, nil
}

// RelayCandidateReviewer is an additional opt-in authority. It must check the
// authenticated reviewer, source provenance, exact answer digest, destination
// knowledge scope and validity against an approval independent of the asker.
type RelayCandidateReviewer interface {
	RelayReplyReader
	CheckRelayCandidate(context.Context, RelayCandidate) error
}

// RelayCandidate identifies reviewed evidence without copying its contents.
type RelayCandidate struct {
	TenantID                                     uint64
	TargetID, TurnID, AnswerRef, KnowledgeBaseID string
	Revision                                     int64
	ExpiresAt                                    time.Time
}

// ReviewRelayCandidate returns a short-lived reference, never a knowledge
// record or a gap. Importers must revalidate the reference before use.
func (s *RelayStore) ReviewRelayCandidate(ctx context.Context, tenant uint64, o RelayOrigin, id, kb string, expiry time.Time) (RelayCandidate, error) {
	var empty RelayCandidate
	auth, ok := s.auth.(RelayCandidateReviewer)
	if !ok || !validID(kb) || !expiry.After(time.Now()) {
		return empty, ErrRelayDenied
	}
	turn, thread, err := s.lookup(ctx, tenant, o, id)
	if err != nil || turn.State != "delivered" || !validID(turn.ReceiptID) || !validID(turn.AnswerRef) || s.authorize(ctx, thread) != nil {
		return empty, ErrRelayDenied
	}
	draft := RelayCandidate{TenantID: tenant, TargetID: thread.TargetID, Revision: thread.TargetRevision, TurnID: id, AnswerRef: turn.AnswerRef, KnowledgeBaseID: kb, ExpiresAt: expiry}
	if auth.CheckRelayCandidate(ctx, draft) != nil || !expiry.After(time.Now()) || s.authorize(ctx, thread) != nil {
		return empty, ErrRelayDenied
	}
	// A delivery can be a clarification. Never promote it or changed, missing
	// or file-only evidence to a candidate, even with a valid approval.
	target, err := s.Target(ctx, tenant, thread.TargetID)
	if err != nil || !target.Enabled || target.Revision != thread.TargetRevision {
		return empty, ErrRelayDenied
	}
	page, err := auth.ReplayReplies(ctx, target, thread.SubareaID, turn.QuestionID, turn.CursorSeq)
	if err != nil {
		return empty, ErrRelayDenied
	}
	span, err := readReplySpan(page, target, thread.SubareaID, turn.QuestionID, 0)
	if err != nil || span.terminal.Seq != turn.CursorSeq || span.result().Status != "ready" {
		return empty, ErrRelayDenied
	}
	if _, err = relayMaterial(span.result().Text); err != nil {
		return empty, ErrRelayDenied
	}
	raw, err := json.Marshal(span.parts)
	if err != nil || relayDigest(turn.ID, turn.QuestionID, string(raw)) != turn.AnswerRef || !expiry.After(time.Now()) || s.authorize(ctx, thread) != nil {
		return empty, ErrRelayDenied
	}
	return draft, nil
}
