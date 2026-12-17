package octointegration

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type replyReaderFixture struct {
	syncPage           RelayReplyPage
	replayPage         *RelayReplyPage
	syncErr, replayErr error
	onSync, onReplay   func()
	cursors, through   []uint32
}

func (r *replyReaderFixture) SyncReplies(_ context.Context, _ RelayTarget, _, _ string, after uint32) (RelayReplyPage, error) {
	r.cursors = append(r.cursors, after)
	if r.onSync != nil {
		r.onSync()
	}
	return r.syncPage, r.syncErr
}

func (r *replyReaderFixture) ReplayReplies(_ context.Context, _ RelayTarget, _, _ string, through uint32) (RelayReplyPage, error) {
	r.through = append(r.through, through)
	if r.onReplay != nil {
		r.onReplay()
	}
	if r.replayPage != nil {
		return *r.replayPage, r.replayErr
	}
	return r.syncPage, r.replayErr
}

func waitingRelayReply(t *testing.T) (*RelayStore, *relayCheck, RelayOrigin, string) {
	t.Helper()
	s, checker, target, origin := setupRelay(t)
	ctx := t.Context()
	require.NoError(t, s.SetEnabled(ctx, 1, target.ID, 1, true))
	turn, err := s.BeginTurn(ctx, 1, target.ID, 2, origin, "child", "user-msg", time.Now().Add(time.Minute))
	require.NoError(t, err)
	require.NoError(t, s.Advance(ctx, 1, origin, turn.ID, "asking", "", 0))
	require.NoError(t, s.Advance(ctx, 1, origin, turn.ID, "waiting", "q1", 0))
	return s, checker, origin, turn.ID
}

func replyEvent(seq uint32, id, kind, text string, final bool) RelayReply {
	return RelayReply{
		Seq: seq, ID: id, GroupID: "dedicated", SubareaID: "child", SenderID: "expert",
		QuoteID: "q1", Kind: kind, Text: text, Final: final,
	}
}

func TestRelayRepliesResumeAndRecover(t *testing.T) {
	ctx := t.Context()
	s, checker, origin, id := waitingRelayReply(t)
	wait := replyEvent(1, "w", "text", "正在查询，请稍候。", true)
	first := replyEvent(2, "a", "text", "第一段", false)
	card := replyEvent(3, "card", "card", "阅读材料中", false)
	r := &replyReaderFixture{syncPage: RelayReplyPage{Complete: true, Messages: []RelayReply{card, first, wait, first}}}
	result, err := s.PollReplies(ctx, 1, origin, id, r)
	require.NoError(t, err)
	require.Equal(t, RelayReplyResult{Status: "waiting", CursorSeq: 3}, result)
	require.Empty(t, r.through)
	// Drop all in-memory state and reconstruct earlier pieces only on completion.
	s = NewStore(s.db).Relay(checker)
	second := replyEvent(4, "b", "text", "第二段", false)
	duplicate := first
	duplicate.Seq = 5
	file := replyEvent(6, "attachment", "file", "ignored external URL", false)
	final := replyEvent(7, "card", "card", "最终卡片", true)
	r.syncPage.Messages = []RelayReply{card, second, duplicate, file, final}
	r.replayPage = &RelayReplyPage{Complete: true, Messages: []RelayReply{first, card, second, wait, duplicate, final, file}}
	result, err = s.PollReplies(ctx, 1, origin, id, r)
	require.NoError(t, err)
	require.Equal(t, RelayReplyResult{Status: "ready", CursorSeq: 7, Text: "第一段\n第二段\n最终卡片", Files: []string{"attachment"}}, result)
	require.Equal(t, []uint32{0, 3}, r.cursors)
	saved, err := s.Turn(ctx, 1, origin, id)
	require.NoError(t, err)
	require.Equal(t, "ready", saved.State)
	require.Len(t, saved.AnswerRef, 64)
	require.NotContains(t, saved.AnswerRef, "第一段")
	restored, err := NewStore(s.db).Relay(checker).PollReplies(ctx, 1, origin, id, r)
	require.NoError(t, err)
	require.Equal(t, result, restored)
	require.Equal(t, []uint32{7, 7}, r.through)
	require.Len(t, r.cursors, 2)
	r.replayPage.Messages[0].Text = "篡改"
	changed, err := s.PollReplies(ctx, 1, origin, id, r)
	require.ErrorIs(t, err, ErrRelayDenied)
	require.Empty(t, changed)
	r.replayPage.Complete = false
	_, err = s.PollReplies(ctx, 1, origin, id, r)
	require.ErrorIs(t, err, ErrRelayDenied)
}

func TestRelayRepliesCannotReuseUnverifiedAnswers(t *testing.T) {
	ctx := t.Context()
	s, _, origin, id := waitingRelayReply(t)
	ai := replyEvent(1, "a", "text", "无证据的答复", true)
	ai.QuoteID = ""
	stale := replyEvent(2, "late", "text", "旧轮迟到", true)
	stale.QuoteID = "previous"
	stale.VerifiedQuestionID = "q1"
	other := replyEvent(3, "spoof", "text", "冒充回复", true)
	other.SenderID = "other"
	r := &replyReaderFixture{syncPage: RelayReplyPage{Complete: true, Messages: []RelayReply{ai, stale, other}}}
	got, err := s.PollReplies(ctx, 1, origin, id, r)
	require.NoError(t, err)
	require.Equal(t, RelayReplyResult{Status: "unverified", CursorSeq: 3}, got)
	ask := replyEvent(4, "ask", "clarification", "请说明产品版本", false)
	ask.QuoteID = ""
	ask.VerifiedQuestionID = "q1"
	r.syncPage.Messages = append(r.syncPage.Messages, ask)
	got, err = s.PollReplies(ctx, 1, origin, id, r)
	require.NoError(t, err)
	require.Equal(t, RelayReplyResult{Status: "clarification", CursorSeq: 4, Text: ask.Text}, got)
	row, err := s.Turn(ctx, 1, origin, id)
	require.NoError(t, err)
	require.Equal(t, "ready", row.State)
}

func TestRelayRepliesTimeoutAndCancellation(t *testing.T) {
	ctx := t.Context()
	s, _, origin, id := waitingRelayReply(t)
	r := &replyReaderFixture{syncPage: RelayReplyPage{Complete: true, Messages: []RelayReply{replyEvent(1, "a", "text", "迟到", true)}}}
	require.NoError(t, s.db.Model(&RelayTurn{}).Where("id = ?", id).UpdateColumn("deadline", time.Now().Unix()-1).Error)
	got, err := s.PollReplies(ctx, 1, origin, id, r)
	require.NoError(t, err)
	require.Equal(t, "timeout", got.Status)
	require.Empty(t, r.cursors)
	row, err := s.Turn(ctx, 1, origin, id)
	require.NoError(t, err)
	require.Equal(t, "cancelled", row.State)
	_, err = s.PollReplies(ctx, 1, origin, id, r)
	require.ErrorIs(t, err, ErrRelayDenied)
	require.Empty(t, r.cursors)
}

func TestRelayRepliesNoDisclosure(t *testing.T) {
	for _, tc := range []string{"tenant", "actor", "room", "partial", "conflict", "offline", "missing-history", "stop", "revoked", "ready-revoked", "changed-terminal"} {
		t.Run(tc, func(t *testing.T) {
			ctx := t.Context()
			s, checker, origin, id := waitingRelayReply(t)
			tenant := uint64(1)
			answer := replyEvent(4, "key", "text", "不得交付", true)
			r := &replyReaderFixture{syncPage: RelayReplyPage{Complete: true, Messages: []RelayReply{answer}}}
			switch tc {
			case "tenant":
				tenant = 2
			case "actor":
				origin.UserID = "other"
			case "room":
				r.syncPage.Messages[0].SubareaID = "wrong"
			case "partial":
				r.syncPage.Complete = false
			case "conflict":
				r.syncPage.Messages = append(r.syncPage.Messages, replyEvent(4, "spoof", "text", "另一条", true))
			case "offline":
				r.syncErr = errors.New("unavailable")
			case "missing-history":
				r.replayErr = errors.New("history lost")
			case "stop":
				r.onSync = func() { require.NoError(t, s.Advance(ctx, 1, origin, id, "cancelled", "", 0)) }
			case "revoked":
				r.onReplay = func() { checker.err = ErrRelayRevoked }
			case "ready-revoked":
				_, err := s.PollReplies(ctx, 1, origin, id, r)
				require.NoError(t, err)
				r.onReplay = func() { checker.err = ErrRelayRevoked }
			case "changed-terminal":
				answer.Text = "变更"
				r.replayPage = &RelayReplyPage{Complete: true, Messages: []RelayReply{answer}}
			}
			got, err := s.PollReplies(ctx, tenant, origin, id, r)
			require.Error(t, err)
			require.Empty(t, got)
			if tc == "actor" || tc == "tenant" {
				require.Empty(t, r.cursors)
			}
		})
	}
}

func TestRelayRepliesLatePriorRoundAndExplicitEnd(t *testing.T) {
	ctx := t.Context()
	s, _, origin, id := waitingRelayReply(t)
	first := replyEvent(1, "a1", "text", "上轮答案", true)
	r := &replyReaderFixture{syncPage: RelayReplyPage{Complete: true, Messages: []RelayReply{first}}}
	_, err := s.PollReplies(ctx, 1, origin, id, r)
	require.NoError(t, err)
	_, thread, err := s.lookup(ctx, 1, origin, id)
	require.NoError(t, err)
	require.NoError(t, s.Advance(ctx, 1, origin, id, "delivering", "", 0))
	require.NoError(t, s.Advance(ctx, 1, origin, id, "delivered", "receipt", 0))
	next, err := s.BeginTurn(ctx, 1, thread.TargetID, thread.TargetRevision, origin, "child", "next-input", time.Now().Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, thread.ID, next.ThreadID)
	require.NoError(t, s.Advance(ctx, 1, origin, next.ID, "asking", "", 0))
	require.NoError(t, s.Advance(ctx, 1, origin, next.ID, "waiting", "q2", 0))
	late := replyEvent(3, "late", "text", "旧轮迟到", true)
	orphan := replyEvent(4, "orphan", "text", "不明轮次", true)
	orphan.QuoteID = ""
	part := replyEvent(5, "a2", "text", "仅当轮文本", false)
	part.QuoteID = "q2"
	end := replyEvent(6, "end", "end", "", false)
	end.QuoteID = "q2"
	r.syncPage.Messages = []RelayReply{late, orphan, part, end}
	got, err := s.PollReplies(ctx, 1, origin, next.ID, r)
	require.NoError(t, err)
	require.Equal(t, RelayReplyResult{Status: "ready", Text: part.Text, CursorSeq: 6}, got)
}

func TestRelayRepliesDoNotAcceptPartialOrContradictoryReplay(t *testing.T) {
	ctx := t.Context()
	s, _, origin, id := waitingRelayReply(t)
	first := replyEvent(1, "a", "text", "首段", false)
	final := replyEvent(2, "b", "text", "结论", true)
	r := &replyReaderFixture{
		syncPage:   RelayReplyPage{Complete: true, Messages: []RelayReply{first, final}},
		replayPage: &RelayReplyPage{Complete: true, Messages: []RelayReply{final}},
	}
	got, err := s.PollReplies(ctx, 1, origin, id, r)
	require.ErrorIs(t, err, ErrRelayDenied)
	require.Empty(t, got)
	row, err := s.Turn(ctx, 1, origin, id)
	require.NoError(t, err)
	require.Equal(t, "waiting", row.State)
	require.Zero(t, row.CursorSeq)
}

func TestAuthenticatedRelayReplyRetainsBodyAndFile(t *testing.T) {
	ctx := t.Context()
	s, _, origin, id := waitingRelayReply(t)
	body := "\r\n## 【操作说明】\r\n- <https://example.invalid/doc>\r\n\r\n邮箱 team@example.invalid\r\n" + strings.Repeat("指标编号 1234567890\n", 240)
	page := RelayReplyPage{Complete: true, Messages: []RelayReply{replyEvent(1, "file-id", "file", "", false), replyEvent(2, "body", "text", body, true)}}
	reader := &replyReaderFixture{syncPage: page, replayPage: &page}
	got, err := s.PollReplies(ctx, 1, origin, id, reader)
	require.NoError(t, err)
	require.Equal(t, body, got.Text)
	source, err := relayAnswerSource("顾问", "说明", got)
	require.NoError(t, err)
	require.Equal(t, body, source.Text)
	require.Equal(t, 1, source.Files)
	require.Equal(t, []string{"file-id"}, source.FileMessageIDs)
}
