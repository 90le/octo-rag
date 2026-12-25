package octointegration

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
)

type relayComparisonSource struct {
	label string
	body  string // empty for missing, unverified or clarification-only replies
}

// Match complete, explicit field/value lines only. Never infer a cause or a
// numeric relationship from free prose, headings, units or neighboring fields.
var relayComparisonField = regexp.MustCompile(
	`^(?:[-*] |[0-9]{1,2}[.、] *)?(?:\*\*)?([\p{Han}A-Za-z][\p{Han}A-Za-z0-9 ]{1,19})(?:\*\*)? *[:：] *(?:\*\*)? *([\p{Han}A-Za-z0-9][\p{Han}A-Za-z0-9 .%/、，,（）()_-]{0,47})(?:\*\*)?。?$`,
)

// Return a bounded, deterministic index into the attributed originals below.
// Keep conflicting wordings side by side. Do not turn a missing field into
// agreement, or treat one source giving multiple values as a single value.
func relayComparison(sources []relayComparisonSource) string {
	type value struct{ label, text string }
	fields := map[string][]value{}
	var keys []string
	missing := false
	for _, src := range sources {
		if src.body == "" || relayStopEvidence.MatchString(src.body) || RelayEvidenceNeed(RelayReplyResult{Status: "ready", Text: src.body}) != "" {
			missing = true
			continue
		}
		if strings.Contains(src.body, "```") || strings.Contains(src.body, "~~~") {
			continue
		}
		seen := map[string]string{}
		var order []string
		for raw := range strings.SplitSeq(src.body, "\n") {
			// Local snippets carry their document title. Retain it unmodified
			// in the source section, not as part of a comparable field.
			if src.label == "本地知识" && strings.HasPrefix(raw, "《") {
				_, raw, _ = strings.Cut(raw, "》")
			}
			m := relayComparisonField.FindStringSubmatch(strings.TrimSpace(raw))
			if m == nil {
				continue
			}
			key, text := strings.TrimSpace(m[1]), strings.TrimSpace(m[2])
			if prior, ok := seen[key]; !ok {
				order = append(order, key)
				seen[key] = text
			} else if prior != text {
				seen[key] = ""
			}
		}
		for _, key := range order {
			if seen[key] != "" {
				if _, exists := fields[key]; !exists {
					keys = append(keys, key)
				}
				fields[key] = append(fields[key], value{src.label, seen[key]})
			}
		}
	}
	var different, same []string
	for _, key := range keys {
		items := fields[key]
		if len(items) < 2 {
			continue
		}
		var parts []string
		diff := false
		for _, v := range items {
			diff = diff || v.text != items[0].text
			parts = append(parts, v.label+"「"+v.text+"」")
		}
		if diff {
			different = append(different, "- "+key+"表述不同。"+strings.Join(parts, "，"))
		} else {
			same = append(same, "- "+key+"表述相同。"+strings.Join(parts, "，"))
		}
	}
	out := "【来源对照】"
	if missing {
		out += "\n\n部分来源缺少可比答复，详见下方各来源。"
	}
	if len(different) > 0 {
		out += "\n\n同名字段存在不同表述，请先核对统计范围、时间和版本。"
	}
	// At most four source sections plus this introduction share 2,000
	// characters. Fit whole comparisons so the last source is never cut off.
	count := 0
	for _, line := range append(different, same...) {
		if count < 3 && utf8.RuneCountInString(out)+2+utf8.RuneCountInString(line) <= 330 {
			out += "\n\n" + line
			count++
		}
	}
	if count == 0 {
		out += "\n\n现有材料不足以直接对照，请先确认要比较的指标和适用条件。"
	}
	return out
}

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
	return b.deliver(ctx, nil)
}

func (b *RelayBatch) deliver(ctx, parent context.Context) (string, error) {
	states, done, err := b.snapshot(ctx)
	if err != nil {
		return "", err
	}
	if !done {
		return "waiting", nil
	}
	return b.deliverSelected(ctx, parent, states)
}

func (b *RelayBatch) deliverSelected(ctx, parent context.Context, states map[string]string) (string, error) {
	var err error
	tenant := b.input.Parent.TenantID
	deliveryDeadline := b.hard
	if deliveryDeadline.IsZero() && b.wait == 0 {
		deliveryDeadline = b.jobs[0].turn.DeadlineTime()
	}
	var cancel context.CancelFunc
	if deliveryDeadline.IsZero() {
		ctx, cancel = context.WithCancel(ctx)
	} else {
		ctx, cancel = context.WithDeadline(ctx, deliveryDeadline)
	}
	defer cancel()
	lines := []string{"【本地知识】\n\n未取得可核实内容"}
	sources := []relayComparisonSource{{label: "本地知识"}}
	evidence := []RelaySummarySource{{DisplayName: "本地知识", Local: true}}
	b.mu.Lock()
	local := b.local
	b.mu.Unlock()
	if states["relay_local"] == "succeeded" && local != "" {
		lines[0] = "【本地知识】\n\n" + local
		sources[0].body = local
		evidence[0].Text = local
	}
	var accepted []int
	requests := b.requests()
	for i, j := range b.jobs {
		if b.current(ctx, i) != nil {
			return "", ErrRelayDenied
		}
		line := "【产品助手 · " + j.name + "】\n\n未取得可核实内容"
		src := relayComparisonSource{label: "产品助手 · " + j.name}
		checked := RelaySummarySource{DisplayName: src.label, Question: j.question}
		if states[requests[i+1].Name] == "succeeded" {
			result, err := b.store.PollReplies(ctx, tenant, b.origin, j.turn.ID, b.adapter)
			if err != nil {
				return "", ErrRelayDenied
			}
			text, err := relayMaterial(result.Text)
			if result.Status == "ready" || result.Status == "clarification" {
				checked, err = relayAnswerSource(src.label, j.question, result)
				if err != nil {
					return "", err
				}
				text = checked.Text
			}
			if err == nil && (result.Status == "ready" || result.Status == "clarification") {
				if result.Status == "clarification" {
					text = "需要补充信息\n\n" + text
				} else if !result.Insufficient {
					src.body = text
				}
				line = "【产品助手 · " + j.name + "】\n\n" + text
				if b.adapter.CheckRelayText(ctx, j.target, b.origin, b.original, "answer", line) != nil {
					return "", ErrRelayDenied
				}
				accepted = append(accepted, i)
			}
		}
		lines = append(lines, line)
		sources = append(sources, src)
		evidence = append(evidence, checked)
	}
	if b.compare {
		lines = append([]string{relayComparison(sources)}, lines...)
	}
	// The runtime wrapper embeds only MultiRelayAdapter. A live Lead on
	// the original channel owns synthesis even when the batch was wrapped.
	// Historical receipts retain their original rendering and receipt keys.
	reviewer, _ := b.adapter.(RelayAnswerReviewer)
	if attempt, ok := b.adapter.(*relayBatchAttempt); ok {
		if owner, ok := attempt.MultiRelayAdapter.(interface{ LeadBatchReviewer() RelayAnswerReviewer }); ok {
			reviewer = owner.LeadBatchReviewer()
		}
	}
	// Delay Advance(ready -> delivering) until synthesis succeeds so a
	// synthesis failure transitions cleanly to cancelled (ErrRelayNotSent)
	// instead of poisoning accepted turns as unknown.
	sealed := reviewer != nil && parent != nil && len(accepted) > 0
	if sealed {
		_, sealed = parent.Deadline()
	}
	var pinned []string
	attempted := false
	defer func() {
		if attempted {
			return
		}
		for _, id := range pinned {
			_, _ = b.store.singleReceipt(ctx, tenant, b.origin, id, "unknown", "", ErrRelayDenied)
		}
	}()
	seal := func() error {
		for _, i := range accepted {
			if e := b.store.Advance(ctx, tenant, b.origin, b.jobs[i].turn.ID, "delivering", "", 0); e != nil {
				return e
			}
			pinned = append(pinned, b.jobs[i].turn.ID)
		}
		return nil
	}
	reviewCtx := ctx
	if sealed {
		reviewCtx = parent
	}
	var answer string
	if reviewer != nil {
		var summaryErr error
		answer, err = reviewer.ReviewRelayAnswer(reviewCtx, evidence)
		if err == nil && reviewCtx.Err() == nil {
			summaryErr = b.adapter.CheckRelaySummary(reviewCtx, tenant, b.origin, b.original, answer)
		}
		if err != nil || summaryErr != nil || reviewCtx.Err() != nil {
			if reviewCtx.Err() != nil {
				cancelCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer stop()
				for _, i := range accepted {
					_ = b.store.advanceRelay(cancelCtx, tenant, b.origin, b.jobs[i].turn.ID, "cancelled", "", 0, "", true)
				}
				return "", NewRelayNotSentCause(reviewCtx.Err())
			}
			if errors.Is(err, ErrRelayRevoked) || errors.Is(summaryErr, ErrRelayRevoked) {
				return "", ErrRelayRevoked
			}
			// Keep verified replies in "ready" (never "cancelled" or "unknown")
			// so recovery can reconcile them without re-asking.
			return "", NewRelayNotSentCause(ErrSynthesisFailed)
		}
	} else {
		answer, err = b.budgetRelaySummary(reviewCtx, lines)
		if err != nil {
			return "", err
		}
	}
	if sealed {
		if err = seal(); err != nil {
			return "", err
		}
		if parent.Err() != nil {
			return "", parent.Err()
		}
		ctx = parent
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
	if !sealed {
		if err = seal(); err != nil {
			return "", err
		}
	}
	if err = b.verify(ctx); err != nil {
		return "", err
	}
	attempted = true
	ack, sendErr := b.adapter.ReplyRelayOrigin(ctx, tenant, b.origin, b.original, key, answer)
	status := "delivered"
	if errors.Is(sendErr, ErrRelayNotSent) {
		status = "cancelled"
		for _, i := range accepted {
			step, receiptErr := b.store.singleReceipt(ctx, tenant, b.origin, b.jobs[i].turn.ID, "delivered", ack, sendErr)
			if receiptErr != nil && (step.Status != "cancelled" || !errors.Is(receiptErr, ErrRelayNotSent)) {
				return "unknown", receiptErr
			}
		}
		return status, nil
	} else if sendErr != nil || !validID(ack) {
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
