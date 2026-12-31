package octo

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// Use the real normalized message, intake and claim paths, but no transport.
// Stopping the original heartbeat simulates the first process going away.
func claimedTeamInput(t *testing.T) (*Adapter, *im.IncomingMessage) {
	t.Helper()
	a, msg := durableAdapter(t)
	msg.Extra[teamRecoveryKey] = uuid.NewString()
	msg.Extra[teamEpochKey] = uuid.NewString()
	ctx := t.Context()
	require.NoError(t, a.accept(ctx, msg, func(context.Context, *im.IncomingMessage) error { return nil }))
	require.Error(t, a.PinTeamCheckpoint(ctx, msg, teamCardTaskID, uuid.NewString()))
	lease, stop := context.WithCancel(ctx)
	claimed, err := a.ClaimTeamTurn(lease, msg, teamCardTaskID)
	stop()
	require.NoError(t, err)
	require.True(t, claimed)
	stored := recoveryInput(t, inboxRow(t, a, msg.MessageID))
	require.Empty(t, stored.Extra[teamRecoveryKey])
	require.Empty(t, stored.Extra[teamEpochKey])
	return a, msg
}

func recoveryInput(t *testing.T, row Inbox) *im.IncomingMessage {
	t.Helper()
	var msg im.IncomingMessage
	require.NoError(t, json.Unmarshal([]byte(row.Input), &msg))
	return &msg
}

func expireTeamHeartbeat(t *testing.T, a *Adapter, id string) Inbox {
	t.Helper()
	stale := time.Now().Add(-teamLeaseDuration - time.Minute)
	require.NoError(t, a.inboxQuery(t.Context(), id).UpdateColumn("updated_at", stale).Error)
	return inboxRow(t, a, id)
}

func TestTeamRecoveryPinsOnlyAdmittedInput(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	a, msg := claimedTeamInput(t)
	assistant := uuid.NewString()
	for _, change := range []func(*im.IncomingMessage){
		func(m *im.IncomingMessage) { m.UserID = "another-user" },
		func(m *im.IncomingMessage) { m.ChatID = "another-group" },
		func(m *im.IncomingMessage) { m.Content = "a different request" },
	} {
		other := *msg
		change(&other)
		require.ErrorIs(t, a.PinTeamCheckpoint(ctx, &other, teamCardTaskID, assistant), im.ErrScopeDenied)
	}
	require.ErrorIs(t, a.PinTeamCheckpoint(ctx, msg, "abcdefabcdef", assistant), im.ErrScopeDenied)
	require.ErrorIs(t, a.PinTeamCheckpoint(ctx, msg, teamCardTaskID, "not-an-id"), im.ErrScopeDenied)
	require.Empty(t, recoveryInput(t, inboxRow(t, a, msg.MessageID)).Extra[teamRecoveryKey])
	require.NoError(t, a.PinTeamCheckpoint(ctx, msg, teamCardTaskID, assistant))
	require.NoError(t, a.PinTeamCheckpoint(ctx, msg, teamCardTaskID, assistant))
	require.ErrorIs(t, a.PinTeamCheckpoint(ctx, msg, teamCardTaskID, uuid.NewString()), im.ErrScopeDenied)
	stored := recoveryInput(t, inboxRow(t, a, msg.MessageID))
	require.Equal(t, assistant, stored.Extra[teamRecoveryKey])
	require.Equal(t, msg.Content, stored.Content)
	require.Equal(t, teamCardTaskID, stored.Extra[teamClaimKey])
}

type teamRecoveryCall struct {
	input     *im.IncomingMessage
	assistant string
	release   chan struct{}
	done      <-chan struct{}
}

func (c teamRecoveryCall) finish(t *testing.T) {
	t.Helper()
	close(c.release)
	select {
	case <-c.done: // the adapter's deferred cancel follows the final inbox write
	case <-time.After(3 * time.Second):
		t.Fatal("team recovery did not finish")
	}
}

func TestTeamRecoveryLeaseHandoff(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	a, msg := claimedTeamInput(t)
	assistant := uuid.NewString()
	require.NoError(t, a.PinTeamCheckpoint(ctx, msg, teamCardTaskID, assistant))
	first := restartAdapterForTest(t, a)
	second := restartAdapterForTest(t, a)
	calls := make(chan teamRecoveryCall, 4)
	handle := func(ctx context.Context, in *im.IncomingMessage, id string) error {
		c := teamRecoveryCall{input: in, assistant: id, release: make(chan struct{}), done: ctx.Done()}
		calls <- c
		select {
		case <-c.release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	next := func() teamRecoveryCall {
		t.Helper()
		select {
		case c := <-calls:
			require.Equal(t, assistant, c.assistant)
			require.Equal(t, msg.MessageID, c.input.MessageID)
			require.Equal(t, msg.Content, c.input.Content)
			require.NoError(t, uuid.Validate(c.input.Extra[teamEpochKey]))
			return c
		case <-time.After(3 * time.Second):
			t.Fatal("no team recovery callback")
			return teamRecoveryCall{}
		}
	}
	first.SetTeamRecoveryHandler(handle)
	first.expireTeamClaims(ctx)
	require.Empty(t, recoveryInput(t, inboxRow(t, a, msg.MessageID)).Extra[teamEpochKey], "a fresh lease cannot be taken over")
	stale := expireTeamHeartbeat(t, a, msg.MessageID)
	interrupted, cancel := context.WithCancel(ctx)
	cancel()
	first.expireTeamClaims(interrupted)
	for _, target := range []struct {
		tenant  uint64
		channel string
	}{{a.tenantID + 1, a.channelID}, {a.tenantID, "other-channel"}} {
		foreign := restartAdapterForTest(t, a)
		foreign.tenantID, foreign.channelID = target.tenant, target.channel
		foreign.SetTeamRecoveryHandler(handle)
		foreign.expireTeamClaims(ctx)
		require.Error(t, foreign.PinTeamCheckpoint(ctx, msg, teamCardTaskID, assistant))
		require.Equal(t, stale.Input, inboxRow(t, a, msg.MessageID).Input)
	}
	// During startup a receiver can scan before the service has bound its
	// recovery handler. The unclaimed checkpoint must survive this pass.
	second.expireTeamClaims(ctx)
	require.Equal(t, stale.Input, inboxRow(t, a, msg.MessageID).Input)
	require.Equal(t, "processing", inboxRow(t, a, msg.MessageID).State)
	second.SetTeamRecoveryHandler(handle)

	// Both receivers observed the same stale row. Race the ownership CAS,
	// then force one more scan while the winning handler is still running.
	var race sync.WaitGroup
	for _, receiver := range []*Adapter{first, second} {
		input := recoveryInput(t, stale)
		race.Go(func() {
			receiver.recoverTeamClaim(ctx, stale, input, time.Now().Add(-teamLeaseDuration))
		})
	}
	race.Wait()
	adopted := next()
	first.expireTeamClaims(ctx)
	row := inboxRow(t, a, msg.MessageID)
	require.Equal(t, adopted.input.Extra[teamEpochKey], recoveryInput(t, row).Extra[teamEpochKey])
	require.Empty(t, calls)
	// Even the original receiver's pre-takeover snapshot cannot win a reply.
	sent, err := a.preparePendingReply(ctx, msg, stale, "old answer", "")
	require.ErrorIs(t, err, errTeamAlreadyClaimed)
	require.False(t, sent)
	a.ExecutionFinished(ctx, msg)
	require.Equal(t, "processing", inboxRow(t, a, msg.MessageID).State)

	// A second crash fences the first replacement, too.
	expireTeamHeartbeat(t, first, msg.MessageID)
	second.expireTeamClaims(ctx)
	current := next()
	require.NotEqual(t, adopted.input.Extra[teamEpochKey], current.input.Extra[teamEpochKey])
	row = inboxRow(t, a, msg.MessageID)
	sent, err = first.preparePendingReply(ctx, adopted.input, row, "late answer", "")
	require.ErrorIs(t, err, errTeamAlreadyClaimed)
	require.False(t, sent)
	adopted.finish(t)
	require.Equal(t, "processing", inboxRow(t, a, msg.MessageID).State)
	sent, err = second.preparePendingReply(ctx, current.input, row, "final answer", "")
	require.NoError(t, err)
	require.True(t, sent)
	current.finish(t)
	row = inboxRow(t, a, msg.MessageID)
	require.Equal(t, "reply_pending", row.State)
	require.Equal(t, "final answer", row.Reply)
	require.Equal(t, 1, row.Attempts)
	require.Empty(t, calls)
}

func TestTeamRecoveryRejectsUnsafeInbox(t *testing.T) {
	t.Parallel()
	for _, tc := range []string{"legacy", "revoked", "authority_changed", "attempted", "pending", "delivered", "missing_guard", "quoted", "file"} {
		t.Run(tc, func(t *testing.T) {
			ctx := t.Context()
			a, msg := claimedTeamInput(t)
			if tc != "legacy" {
				require.NoError(t, a.PinTeamCheckpoint(ctx, msg, teamCardTaskID, uuid.NewString()))
			}
			other := restartAdapterForTest(t, a)
			var resumes atomic.Int32
			other.SetTeamRecoveryHandler(func(context.Context, *im.IncomingMessage, string) error {
				resumes.Add(1)
				return im.ErrScopeDenied
			})
			fields := map[string]any{}
			want := "failed"
			switch tc {
			case "revoked":
				other.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
					return nil, im.ErrScopeDenied
				}
			case "authority_changed":
				other.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
					return &im.ExecutionScope{KnowledgeBaseIDs: []string{"replacement"}}, nil
				}
			case "attempted":
				fields["attempts"] = 1
			case "pending", "delivered":
				want = "reply_pending"
				if tc == "delivered" {
					want = "delivered"
				}
				fields["state"], fields["reply"], fields["attempts"] = want, "already committed", 1
			case "missing_guard", "quoted", "file":
				stored := recoveryInput(t, inboxRow(t, a, msg.MessageID))
				switch tc {
				case "missing_guard":
					delete(stored.Extra, fileDeliveryGuardKey)
				case "quoted":
					stored.Quote = &im.QuotedMessage{Content: "old reply"}
				case "file":
					stored.FileKey = "sample-file"
				}
				data, err := json.Marshal(stored)
				require.NoError(t, err)
				fields["input"] = string(data)
			}
			if len(fields) > 0 {
				require.NoError(t, a.inboxQuery(ctx, msg.MessageID).UpdateColumns(fields).Error)
			}
			before := expireTeamHeartbeat(t, a, msg.MessageID)
			other.expireTeamClaims(ctx)
			row := inboxRow(t, a, msg.MessageID)
			require.Equal(t, want, row.State)
			require.Equal(t, before.Input, row.Input)
			require.Equal(t, before.Reply, row.Reply)
			require.Equal(t, before.Attempts, row.Attempts)
			require.Zero(t, resumes.Load())
		})
	}
}
