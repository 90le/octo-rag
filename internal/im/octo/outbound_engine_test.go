package octo

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestOutboundDeliveryEnginePipelineAndWriteBoundaries(t *testing.T) {
	t.Parallel()

	t.Run("multi-segment delivery opens fresh write boundary per segment and paces delay", func(t *testing.T) {
		a := &Adapter{}
		a.setSegmentDelayForTest(time.Millisecond)
		var boundaries []uint64
		var sent []string

		baseCtx := withNewWriteBoundary(im.WithRelayAuthCache(t.Context(), a.NewTurnAuthCache(&im.IncomingMessage{MessageID: "m1"})))
		_, _, initialBoundary := turnAuthCacheFromContextWithBoundary(baseCtx)
		rcpt, err := a.deliverSegmentedText(baseCtx, segmentedDeliverySpec{
			PrecomputedSegments: []string{"seg-1", "seg-2", "seg-3"},
			WriteBoundary:       boundaryAfterFirst,
			BeforeSegment: func(segCtx context.Context, _, _ int, _ string, _, _ bool) error {
				_, _, bID := turnAuthCacheFromContextWithBoundary(segCtx)
				boundaries = append(boundaries, bID)
				return nil
			},
			SendSegment: func(_ context.Context, segIdx, _ int, seg string, _ bool) (string, error) {
				sent = append(sent, seg)
				return "rcpt-" + string(rune('1'+segIdx)), nil
			},
		})
		require.NoError(t, err)
		require.Equal(t, "rcpt-1", rcpt)
		require.Equal(t, []string{"seg-1", "seg-2", "seg-3"}, sent)
		require.Len(t, boundaries, 3)
		require.Equal(t, initialBoundary, boundaries[0])
		require.NotEqual(t, boundaries[0], boundaries[1])
		require.NotEqual(t, boundaries[1], boundaries[2])
	})

	t.Run("overflow sent emits single lead-in and triggers OnOverflowSent", func(t *testing.T) {
		a := &Adapter{}
		a.setSegmentDelayForTest(0)
		huge := makeMultiParagraphReply(7, 1700)
		var onSentName, onSentLead string
		var sentLeadFlags []bool

		rcpt, err := a.deliverSegmentedText(t.Context(), segmentedDeliverySpec{
			Text:          huge,
			AllowOverflow: true,
			WriteBoundary: boundaryAfterFirstOrOverflow,
			TryOverflow: func(context.Context) (string, string, error) {
				return "reply-deadbeef.md", "sent", nil
			},
			OnOverflowSent: func(_ context.Context, name, leadIn string) error {
				onSentName, onSentLead = name, leadIn
				return nil
			},
			SendSegment: func(_ context.Context, _, total int, seg string, isLeadIn bool) (string, error) {
				require.Equal(t, 1, total)
				require.Equal(t, onSentLead, seg)
				sentLeadFlags = append(sentLeadFlags, isLeadIn)
				return "lead-rcpt", nil
			},
		})
		require.NoError(t, err)
		require.Equal(t, "lead-rcpt", rcpt)
		require.Equal(t, "reply-deadbeef.md", onSentName)
		require.Contains(t, onSentLead, "reply-deadbeef.md")
		require.Equal(t, []bool{true}, sentLeadFlags)
	})

	t.Run("overflow failed falls back to inline segments with fresh write boundary on seg 0", func(t *testing.T) {
		a := &Adapter{}
		a.setSegmentDelayForTest(0)
		huge := makeMultiParagraphReply(7, 1700)
		var fallbackCalled atomic.Bool
		var seg0Boundary uint64
		var segCount int

		baseCtx := withNewWriteBoundary(im.WithRelayAuthCache(t.Context(), a.NewTurnAuthCache(&im.IncomingMessage{MessageID: "m2"})))
		_, _, initialBoundary := turnAuthCacheFromContextWithBoundary(baseCtx)
		_, err := a.deliverSegmentedText(baseCtx, segmentedDeliverySpec{
			Text:          huge,
			AllowOverflow: true,
			WriteBoundary: boundaryAfterFirstOrOverflow,
			TryOverflow: func(context.Context) (string, string, error) {
				return "", "failed", errors.New("presign unavailable")
			},
			OnOverflowFallback: func(context.Context) {
				fallbackCalled.Store(true)
			},
			BeforeSegment: func(segCtx context.Context, segIdx, _ int, _ string, _, overflowAttempted bool) error {
				require.True(t, overflowAttempted)
				if segIdx == 0 {
					_, _, seg0Boundary = turnAuthCacheFromContextWithBoundary(segCtx)
				}
				return nil
			},
			SendSegment: func(_ context.Context, _, _ int, _ string, isLeadIn bool) (string, error) {
				require.False(t, isLeadIn)
				segCount++
				return "chunk-rcpt", nil
			},
		})
		require.NoError(t, err)
		require.True(t, fallbackCalled.Load())
		require.Greater(t, segCount, octoMaxInlineSegments)
		require.NotEqual(t, initialBoundary, seg0Boundary)
	})

	t.Run("overflow unknown stops fail-closed with zero text segments", func(t *testing.T) {
		a := &Adapter{}
		a.setSegmentDelayForTest(0)
		huge := makeMultiParagraphReply(7, 1700)
		var unknownCalled bool
		var sends int

		_, err := a.deliverSegmentedText(t.Context(), segmentedDeliverySpec{
			Text:          huge,
			AllowOverflow: true,
			TryOverflow: func(context.Context) (string, string, error) {
				return "", "unknown", errFileDeliveryUncertain
			},
			OnOverflowUnknown: func(_ context.Context, err error) error {
				unknownCalled = true
				return err
			},
			SendSegment: func(context.Context, int, int, string, bool) (string, error) {
				sends++
				return "never", nil
			},
		})
		require.ErrorIs(t, err, errFileDeliveryUncertain)
		require.True(t, unknownCalled)
		require.Zero(t, sends)
	})
}

func TestSessionBridgeDeterministicClientMsgNoAndDurableOverflowJournal(t *testing.T) {
	t.Parallel()

	t.Run("quoted bridge reply uses deterministic UUIDv5 without collisions across distinct messages", func(t *testing.T) {
		h := newOverflowHarness(t, false)
		msg1 := h.seedInbox(t, "9801", "alice", "group1", 2, "第一次提问")
		msg2 := h.seedInbox(t, "9802", "alice", "group1", 2, "第二次提问")
		q1, err := json.Marshal(msg1)
		require.NoError(t, err)
		q2, err := json.Marshal(msg2)
		require.NoError(t, err)

		bodyA := makeMultiParagraphReply(2, 1650)
		bodyB := makeMultiParagraphReply(2, 1640) + " 差异内容"

		// Same (turn, body) retried -> identical UUIDv5 client_msg_no per segment.
		_, err = h.adapter.SendSessionBridgeReply(t.Context(), 1, "group1", 2, bodyA, string(q1), "alice", "Alice")
		require.NoError(t, err)
		firstRun := h.snapshotSends()
		require.GreaterOrEqual(t, len(firstRun), 2)
		for _, s := range firstRun {
			parsed, pErr := uuid.Parse(s.ClientMsgNo)
			require.NoError(t, pErr, "expected UUIDv5 client_msg_no, got %q", s.ClientMsgNo)
			require.Equal(t, uuid.Version(5), parsed.Version())
		}

		_, err = h.adapter.SendSessionBridgeReply(t.Context(), 1, "group1", 2, bodyA, string(q1), "alice", "Alice")
		require.NoError(t, err)
		allAfterRetry := h.snapshotSends()
		require.Len(t, allAfterRetry, len(firstRun)*2)
		for i := range firstRun {
			require.Equal(t, firstRun[i].ClientMsgNo, allAfterRetry[len(firstRun)+i].ClientMsgNo)
		}

		// Same turn, different body -> distinct UUIDv5.
		beforeB := len(h.snapshotSends())
		_, err = h.adapter.SendSessionBridgeReply(t.Context(), 1, "group1", 2, bodyB, string(q1), "alice", "Alice")
		require.NoError(t, err)
		sendsB := h.snapshotSends()[beforeB:]
		require.NotEqual(t, firstRun[0].ClientMsgNo, sendsB[0].ClientMsgNo)

		// Different turn, same body -> distinct UUIDv5.
		beforeTurn2 := len(h.snapshotSends())
		_, err = h.adapter.SendSessionBridgeReply(t.Context(), 1, "group1", 2, bodyA, string(q2), "alice", "Alice")
		require.NoError(t, err)
		sendsTurn2 := h.snapshotSends()[beforeTurn2:]
		require.NotEqual(t, firstRun[0].ClientMsgNo, sendsTurn2[0].ClientMsgNo)

		// Unquoted sends with identical body do NOT collide.
		beforeUnquoted := len(h.snapshotSends())
		_, err = h.adapter.SendSessionBridgeReply(t.Context(), 1, "group1", 2, "简短回复", "", "alice", "Alice")
		require.NoError(t, err)
		_, err = h.adapter.SendSessionBridgeReply(t.Context(), 1, "group1", 2, "简短回复", "", "alice", "Alice")
		require.NoError(t, err)
		unquoted := h.snapshotSends()[beforeUnquoted:]
		require.Len(t, unquoted, 2)
		require.NotEqual(t, unquoted[0].ClientMsgNo, unquoted[1].ClientMsgNo)
	})

	t.Run("bridge overflow uses durable fileDeliveryJournal to prevent duplicate upload on crash retry", func(t *testing.T) {
		h := newOverflowHarness(t, true)
		msg := h.seedInbox(t, "9803", "alice", "group1", 2, "桥接持久化防重测试")
		q, err := json.Marshal(msg)
		require.NoError(t, err)
		hugeBody := makeMultiParagraphReply(7, 1700)

		// Simulate crash right after type:8 .md file succeeded (send #1 succeeds, lead-in send #2 returns 502).
		h.mu.Lock()
		h.failSendAt = 2
		h.failSendStatus = http.StatusBadGateway
		h.mu.Unlock()

		_, err = h.adapter.SendSessionBridgeReply(t.Context(), 1, "group1", 2, hugeBody, string(q), "alice", "Alice")
		require.Error(t, err)
		require.Len(t, h.uploads, 1, "first attempt should upload .md once")
		sendsBeforeRetry := h.snapshotSends()
		require.Len(t, sendsBeforeRetry, 1)
		require.Equal(t, 8, sendsBeforeRetry[0].RawPayload.Type)

		// Verify durable journal recorded "sent".
		var sentCount int64
		require.NoError(t, h.adapter.db.Model(&fileDeliveryEntry{}).Where("state = ?", "sent").Count(&sentCount).Error)
		require.Equal(t, int64(1), sentCount)

		// Retry after crash: fileDeliveryJournal recovers confirmed .md without re-uploading or resending type:8.
		h.mu.Lock()
		h.failSendAt = 0
		h.mu.Unlock()

		rcpt, err := h.adapter.SendSessionBridgeReply(t.Context(), 1, "group1", 2, hugeBody, string(q), "alice", "Alice")
		require.NoError(t, err)
		require.NotEmpty(t, rcpt)
		sendsAfterRetry := h.snapshotSends()
		require.Len(t, sendsAfterRetry, 2, "retry must send ONLY the lead-in without duplicate type:8 file")
		require.Equal(t, 1, sendsAfterRetry[1].RawPayload.Type)
		require.Contains(t, sendsAfterRetry[1].RawPayload.Content, sendsBeforeRetry[0].RawPayload.Name)

		// A distinct huge body quoting the same turn gets its own journal turn key and succeeds cleanly.
		hugeBody2 := makeMultiParagraphReply(7, 1705) + "\n\n不同全文内容"
		rcpt2, err := h.adapter.SendSessionBridgeReply(t.Context(), 1, "group1", 2, hugeBody2, string(q), "alice", "Alice")
		require.NoError(t, err)
		require.NotEmpty(t, rcpt2)
		sendsFinal := h.snapshotSends()
		require.Len(t, sendsFinal, 4)
		require.Equal(t, 8, sendsFinal[2].RawPayload.Type)
		require.Equal(t, 1, sendsFinal[3].RawPayload.Type)
	})

	t.Run("bridge file uses deterministic UUIDv5 when quoted and unique random when unquoted", func(t *testing.T) {
		h := newOverflowHarness(t, true)
		msg := h.seedInbox(t, "9804", "alice", "group1", 2, "发一份报告")
		q, err := json.Marshal(msg)
		require.NoError(t, err)
		payload := []byte("report-bytes")

		_, _, err = h.adapter.SendSessionBridgeFile(t.Context(), 1, "group1", 2, "summary.txt", payload, "text/plain", string(q))
		require.NoError(t, err)
		_, _, err = h.adapter.SendSessionBridgeFile(t.Context(), 1, "group1", 2, "summary.txt", payload, "text/plain", string(q))
		require.NoError(t, err)

		sends := h.snapshotSends()
		require.Len(t, sends, 2)
		parsed, err := uuid.Parse(sends[0].ClientMsgNo)
		require.NoError(t, err)
		require.Equal(t, uuid.Version(5), parsed.Version())
		require.Equal(t, sends[0].ClientMsgNo, sends[1].ClientMsgNo)

		// Unquoted sends use unique random keys.
		_, _, err = h.adapter.SendSessionBridgeFile(t.Context(), 1, "group1", 2, "summary.txt", payload, "text/plain", "")
		require.NoError(t, err)
		_, _, err = h.adapter.SendSessionBridgeFile(t.Context(), 1, "group1", 2, "summary.txt", payload, "text/plain", "")
		require.NoError(t, err)
		all := h.snapshotSends()
		require.Len(t, all, 4)
		require.True(t, strings.HasPrefix(all[2].ClientMsgNo, "webfile:"))
		require.NotEqual(t, all[2].ClientMsgNo, all[3].ClientMsgNo)
	})

	t.Run("bridge overflow falls back to stateless upload when db is nil", func(t *testing.T) {
		h := newOverflowHarness(t, true)
		h.adapter.db = nil
		h.adapter.fileJournal = nil
		hugeBody := makeMultiParagraphReply(7, 1700)

		sentName, outcome, err := h.adapter.deliverBridgeOverflowMarkdown(
			t.Context(), 1, "group1", 2, hugeBody, sha256Hex([]byte(hugeBody)), "batch-1", "", nil, "alice", "Alice",
		)
		require.NoError(t, err)
		require.Equal(t, "sent", outcome)
		require.True(t, strings.HasSuffix(sentName, ".md"))
		require.Len(t, h.uploads, 1)
		sends := h.snapshotSends()
		require.Len(t, sends, 1)
		require.Equal(t, 8, sends[0].RawPayload.Type)
	})
}
