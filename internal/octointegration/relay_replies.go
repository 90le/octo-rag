package octointegration

import (
	"cmp"
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// RelayFile binds an authenticated file event to its native question.
// Only the proof of the URL is retained.
type RelayFile struct {
	ID, Child, Question, Name, Proof string
	Seq                              uint32
	Size                             int64
}

// RelayReply is a normalized, authenticated platform event. VerifiedQuestionID
// is an out-of-band correlation from the transport, never inferred from text,
// proximity, a quiet period, or a client-supplied ID. An explicit quote wins.
// A reader can also finalize a stable body after checking its association.
type RelayReply struct {
	FileName                         string `json:"file_name,omitempty"`
	FileSize                         int64  `json:"file_size,omitempty"`
	FileProof                        string `json:"file_proof,omitempty"`
	Seq                              uint32
	ID, GroupID, SubareaID, SenderID string
	QuoteID, VerifiedQuestionID      string
	Kind, Text                       string
	Final                            bool
}

// RelayReplyPage contains a bounded span. Complete means no events were omitted
// inside this span. Never advance from a truncated or ambiguous history.
type RelayReplyPage struct {
	Messages []RelayReply
	Complete bool
}

// RelayReplyReader only reads. SyncReplies reads one page after the cursor
// (zero starts at the exact outbound question, not at the latest page).
// ReplayReplies returns the complete history from that question through the
// inclusive terminal sequence. Adapters must fail closed if history is missing.
type RelayReplyReader interface {
	SyncReplies(ctx context.Context, target RelayTarget, subarea, questionID string, after uint32) (RelayReplyPage, error)
	ReplayReplies(ctx context.Context, target RelayTarget, subarea, questionID string, through uint32) (RelayReplyPage, error)
}

// RelayReplyResult contains untrusted answer material and candidate file message
// IDs only. A caller must independently claim delivery and check file access.
type RelayReplyResult struct {
	Attachments  []RelayFile
	Insufficient bool
	Status       string // waiting, unverified, ready, clarification or timeout
	Text         string
	Files        []string
	CursorSeq    uint32
}

// PollReplies makes one bounded poll. The worker owns scheduling and backoff.
// Keep only a cursor while waiting. Rebuild even the first terminal result from
// trusted history, so a restart cannot silently drop an earlier text segment.
func (s *RelayStore) PollReplies(ctx context.Context, tenant uint64, origin RelayOrigin, id string,
	reader RelayReplyReader,
) (RelayReplyResult, error) {
	row, thread, err := s.lookup(ctx, tenant, origin, id)
	if err != nil {
		return RelayReplyResult{}, err
	}
	if reader == nil || (row.State != "waiting" && row.State != "ready") || !validID(row.QuestionID) {
		return RelayReplyResult{}, ErrRelayDenied
	}
	target, err := s.Target(ctx, tenant, thread.TargetID)
	if err != nil {
		return RelayReplyResult{}, err
	}
	if !target.Enabled || target.Revision != thread.TargetRevision || target.GroupID != thread.GroupID {
		return RelayReplyResult{}, ErrRelayDenied
	}
	deadline := row.DeadlineTime()
	if row.State == "waiting" && !deadline.IsZero() && !time.Now().Before(deadline) {
		if err := s.Advance(ctx, tenant, origin, id, "cancelled", "", 0); err != nil {
			return RelayReplyResult{}, err
		}
		return RelayReplyResult{Status: "timeout", CursorSeq: row.CursorSeq}, nil
	}
	if row.State == "ready" {
		if row.WaitSeconds > 0 && row.ConfirmedAt <= 0 {
			return RelayReplyResult{}, ErrRelayDenied
		}
		// A verified answer committed before the request deadline remains
		// deliverable. Expiry blocks new results, not replaying committed ones.
		deadline = time.Time{}
	}
	var cancel context.CancelFunc
	if deadline.IsZero() {
		ctx, cancel = context.WithCancel(ctx)
	} else {
		ctx, cancel = context.WithDeadline(ctx, deadline)
	}
	defer cancel()
	if err := s.authorize(ctx, thread); err != nil {
		return RelayReplyResult{}, err
	}
	through := row.CursorSeq
	var observed []RelayReply
	if row.State == "waiting" {
		page, err := reader.SyncReplies(ctx, target, thread.SubareaID, row.QuestionID, row.CursorSeq)
		if err != nil {
			return RelayReplyResult{}, err
		}
		span, err := readReplySpan(page, target, thread.SubareaID, row.QuestionID, row.CursorSeq)
		if err != nil {
			return RelayReplyResult{}, err
		}
		if span.terminal.Seq == 0 {
			if span.cursor > row.CursorSeq {
				if err := s.Advance(ctx, tenant, origin, id, "waiting", "", span.cursor); err != nil {
					return RelayReplyResult{}, err
				}
			} else if err := s.confirmRelayRead(ctx, origin, row, "waiting"); err != nil {
				return RelayReplyResult{}, err
			}
			return RelayReplyResult{Status: span.status, CursorSeq: span.cursor}, nil
		}
		observed = span.parts
		through = span.terminal.Seq
		if err := s.confirmRelayRead(ctx, origin, row, "waiting"); err != nil {
			return RelayReplyResult{}, err
		}
	}
	page, err := reader.ReplayReplies(ctx, target, thread.SubareaID, row.QuestionID, through)
	if err != nil {
		return RelayReplyResult{}, err
	}
	span, err := readReplySpan(page, target, thread.SubareaID, row.QuestionID, 0)
	if err != nil || through == 0 || span.terminal.Seq != through {
		return RelayReplyResult{}, ErrRelayDenied
	}
	if row.State == "waiting" {
		// A complete history must reproduce the span we just observed, even when
		// its terminal message alone still matches.
		recent, err := readReplySpan(page, target, thread.SubareaID, row.QuestionID, row.CursorSeq)
		if err != nil || !slices.Equal(recent.parts, observed) {
			return RelayReplyResult{}, ErrRelayDenied
		}
	}
	result := span.result()
	if result.Text == "" && len(result.Files) == 0 {
		return RelayReplyResult{}, ErrRelayDenied
	}
	raw, err := json.Marshal(span.parts)
	if err != nil {
		return RelayReplyResult{}, ErrRelayDenied
	}
	digest := relayDigest(row.ID, row.QuestionID, string(raw))
	initial := digest
	if reviewer, ok := reader.(relayEvidenceReader); ok {
		result, digest, err = reviewer.ReviewRelayEvidence(ctx, target, row, result, digest)
		if err != nil {
			return RelayReplyResult{}, err
		}
	}
	if row.State == "waiting" {
		event := "answered"
		switch {
		case result.Status == "clarification":
			event = "clarification"
		case result.Text == "":
			event = "file_only"
		case result.Insufficient:
			event = "insufficient"
		case digest != initial:
			event = "supplemented"
		}
		if err := s.advanceRelay(ctx, tenant, origin, id, "ready", digest, through, event, false); err != nil {
			return RelayReplyResult{}, err
		}
	} else if row.AnswerRef != digest {
		return RelayReplyResult{}, ErrRelayDenied
	}
	row.AnswerRef, row.CursorSeq = digest, through
	if err := s.confirmRelayRead(ctx, origin, row, "ready"); err != nil {
		return RelayReplyResult{}, err
	}
	return result, nil
}

func (s *RelayStore) confirmRelayRead(ctx context.Context, origin RelayOrigin, row RelayTurn, state string) error {
	live, err := s.Turn(ctx, row.TenantID, origin, row.ID)
	if err != nil {
		return err
	}
	if live.State != state || live.CursorSeq != row.CursorSeq || live.AnswerRef != row.AnswerRef || live.QuestionID != row.QuestionID || ctx.Err() != nil {
		return ErrRelayDenied
	}
	return nil
}

type replySpan struct {
	cursor   uint32
	status   string
	parts    []RelayReply
	terminal RelayReply
}

func readReplySpan(page RelayReplyPage, target RelayTarget, child, question string, after uint32) (replySpan, error) {
	if !page.Complete || len(page.Messages) > 256 {
		return replySpan{}, ErrRelayDenied
	}
	events := slices.Clone(page.Messages)
	slices.SortFunc(events, func(a, b RelayReply) int { return cmp.Compare(a.Seq, b.Seq) })
	span := replySpan{cursor: after, status: "waiting"}
	seen := make(map[string]RelayReply)
	total := 0
	for i, m := range events {
		if m.Seq == 0 || m.GroupID != target.GroupID || m.SubareaID != child ||
			!validID(m.ID) || !validID(m.SenderID) || len(m.Text) > 64<<10 || !utf8.ValidString(m.Text) ||
			len(m.QuoteID) > 128 || len(m.VerifiedQuestionID) > 128 || len(m.Kind) > 32 {
			return replySpan{}, ErrRelayDenied
		}
		if i > 0 && m.Seq == events[i-1].Seq && m != events[i-1] {
			return replySpan{}, ErrRelayDenied
		}
		if m.Seq <= after || span.terminal.Seq != 0 {
			continue
		}
		span.cursor = m.Seq
		if m.SenderID != target.BotUID || m.ID == question {
			continue
		}
		if m.QuoteID == "" && m.VerifiedQuestionID == "" {
			span.status = "unverified"
			continue
		}
		if (m.QuoteID != "" && m.QuoteID != question) || (m.VerifiedQuestionID != "" && m.VerifiedQuestionID != question) {
			continue
		}
		if old, ok := seen[m.ID]; ok {
			old.Seq = m.Seq
			if old == m {
				continue
			}
			if (old.Kind != "card" && old.Kind != "progress") || m.Kind != "card" ||
				old.QuoteID != m.QuoteID || old.VerifiedQuestionID != m.VerifiedQuestionID {
				return replySpan{}, ErrRelayDenied
			}
		}
		seen[m.ID] = m
		switch m.Kind {
		case "progress":
			continue
		case "text", "card", "clarification":
			if (m.Kind == "card" && !m.Final) || strings.TrimSpace(m.Text) == "" || RelayWaitingText(m.Text) {
				continue
			}
		case "file", "end":
			m.Text = ""
		default:
			continue
		}
		total += len(m.Text)
		if total > 256<<10 {
			return replySpan{}, ErrRelayDenied
		}
		span.parts = append(span.parts, m)
		if m.Final || m.Kind == "end" || m.Kind == "clarification" {
			span.terminal = m
		}
	}
	return span, nil
}

var relayWaiting = regexp.MustCompile(`^(?:(?:已?收到(?:您的问题)?|好的|我来查一下|正在(?:查询|检索|搜索|处理|分析|生成|思考|整理)(?:中|(?:相关)?资料)?|(?:查询|检索|搜索|处理|分析|生成|思考|整理)中|请耐心等待|请?稍(?:候|后|等)(?:一下|片刻)?|please wait|searching|processing|thinking)[\s，,。！.!…~～：:]*)+$`)

// RelayWaitingText excludes standalone acknowledgements, never a substantive
// answer that merely starts with a progress phrase.
func RelayWaitingText(s string) bool {
	return relayWaiting.MatchString(strings.ToLower(strings.TrimSpace(s)))
}

func (span replySpan) result() RelayReplyResult {
	r := RelayReplyResult{Status: "ready", CursorSeq: span.terminal.Seq}
	if span.terminal.Kind == "clarification" {
		r.Status = "clarification"
		r.Text = span.terminal.Text
		return r
	}
	var chunks []string
	for _, m := range span.parts {
		switch m.Kind {
		case "file":
			r.Files = append(r.Files, m.ID)
			if m.FileProof != "" {
				question := m.QuoteID
				if question == "" {
					question = m.VerifiedQuestionID
				}
				r.Attachments = append(r.Attachments, RelayFile{ID: m.ID, Child: m.SubareaID, Question: question, Seq: m.Seq, Name: m.FileName, Size: m.FileSize, Proof: m.FileProof})
			}
		case "text":
			chunks = append(chunks, m.Text)
		case "card":
			if m.Text != strings.Join(chunks, "\n") {
				chunks = append(chunks, m.Text)
			}
		}
	}
	r.Text = strings.Join(chunks, "\n")
	return r
}
