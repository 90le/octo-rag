package octointegration

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func batchRuntimeFixture(t *testing.T) (context.Context, *RelayStore, *multiFixture, RelayOrigin) {
	t.Helper()
	ctx, s, m, o, _, _ := makeBatch(t)
	return ctx, s, m, o
}

func restartBatchContext(ctx context.Context, m *multiFixture, o RelayOrigin) context.Context {
	m.input.Parent = RelayBatchParent(1, o, "original")
	return collaboration.WithBinding(ctx, nil)
}

func TestRelayBatchRuntime(t *testing.T) {
	for _, tc := range []string{"combined", "partial", "lost"} {
		t.Run(tc, func(t *testing.T) {
			ctx, s, m, o := batchRuntimeFixture(t)
			ctx = restartBatchContext(ctx, m, o)
			want := "delivered"
			if tc == "partial" {
				m.failed = "dedicated-two"
			}
			if tc == "lost" {
				m.lose = "answer"
				want = "unknown"
			}
			for range 2 {
				state, err := s.RunRelayBatch(ctx, o, "original", time.Now().Add(time.Minute))
				require.NoError(t, err)
				require.Equal(t, want, state)
			}
			require.Len(t, m.keys, 2)
			require.Len(t, m.deliveries, 1)
			require.Contains(t, m.deliveries[0].text, "【本地知识】\n\n已启用")
			require.Contains(t, m.deliveries[0].text, "【产品助手 · Example】\n\n已启用")
			if tc == "partial" {
				require.Contains(t, m.deliveries[0].text, "【产品助手 · Beta】\n\n未取得可核实内容")
			}
			require.NotEmpty(t, m.progress)
			for _, p := range m.progress {
				require.Equal(t, m.input.Parent.ID, p.GroupID)
				require.Len(t, p.Tasks, 3)
			}
			var group []collaboration.Record
			require.NoError(t, s.db.Find(&group).Error)
			for _, g := range group {
				for _, secret := range []string{"查询例一", "查询例二", "手册 3", "dedicated", "当前配置"} {
					require.NotContains(t, g.Data, secret)
				}
			}
		})
	}
}

func TestRelayBatchRuntimeRecovery(t *testing.T) {
	for _, tc := range []string{"waiting", "unknown", "changed", "inflight", "sending", "expired"} {
		t.Run(tc, func(t *testing.T) {
			ctx, s, m, o := batchRuntimeFixture(t)
			deadline := time.Now().Add(time.Minute)
			b, err := s.PrepareRelayBatch(ctx, o, "original", deadline)
			require.NoError(t, err)
			first := b.jobs[0]
			require.NoError(t, s.Advance(ctx, 1, o, first.turn.ID, "asking", "", 0))
			question, err := m.AskRelayProduct(ctx, first.target, first.child, first.turn.RequestKey, first.question)
			require.NoError(t, err)
			if tc != "unknown" {
				require.NoError(t, s.Advance(ctx, 1, o, first.turn.ID, "waiting", question, 0))
			}
			old := relayBatchRecord{TenantID: 1, RequestKey: singleRelayKey("batch", 1, o, "original"), Owner: "expired", State: "running", Deadline: deadline.Unix(), PlanDigest: b.planDigest()}
			switch tc {
			case "inflight":
				old.Lease = deadline.Unix()
			case "expired":
				old.Deadline = time.Now().Add(-time.Second).Unix()
			case "sending":
				old.State = "sending"
			case "changed":
				m.input.Products[0].Question = "不同的问题"
			}
			require.NoError(t, s.db.Create(&old).Error)
			ctx = restartBatchContext(ctx, m, o)
			// A fresh store has no channel runner or child state from the old process.
			s = NewStore(s.db).Relay(m)
			state, err := s.RunRelayBatch(ctx, o, "original", time.Now().Add(2*time.Minute))
			switch tc {
			case "waiting", "unknown":
				require.NoError(t, err)
				require.Equal(t, "delivered", state)
				require.Len(t, m.deliveries, 1)
				require.Len(t, m.keys, 2)
				if tc == "unknown" {
					require.Contains(t, m.deliveries[0].text, "【产品助手 · Example】\n\n未取得可核实内容")
				} else {
					require.Equal(t, 2, strings.Count(m.deliveries[0].text, "当前配置"))
				}
				var live relayBatchRecord
				require.NoError(t, s.db.Take(&live).Error)
				require.Equal(t, deadline.Unix(), live.Deadline)
				require.Equal(t, "delivered", live.State)
				return
			case "changed":
				require.ErrorIs(t, err, ErrRelayDenied)
			case "inflight":
				require.ErrorIs(t, err, ErrRelayInFlight)
			case "sending":
				require.NoError(t, err)
				require.Equal(t, "unknown", state)
			case "expired":
				require.NoError(t, err)
				require.Equal(t, "timeout", state)
			}
			require.Len(t, m.keys, 1)
			require.Empty(t, m.deliveries)
		})
	}
}

func TestRelayBatchPreSendControlCancelsInsteadOfUnknown(t *testing.T) {
	ctx, s, m, o := batchRuntimeFixture(t)
	ctx = restartBatchContext(ctx, m, o)
	m.notSent = NewRelayNotSent("answer")
	state, err := s.RunRelayBatch(ctx, o, "original", time.Now().Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, "delivered", state)
	require.Empty(t, m.keys, "pre-send control must not invoke native transport")
	require.Len(t, m.deliveries, 1)
	require.Equal(t, 2, strings.Count(m.deliveries[0].text, "未取得可核实内容"))

	var rows []RelayTurn
	require.NoError(t, s.db.Where("tenant_id=? AND original_id=?", 1, "original").Find(&rows).Error)
	require.Len(t, rows, 2)
	for _, row := range rows {
		require.Equal(t, "cancelled", row.State)
		require.Empty(t, row.QuestionID)
		require.Zero(t, row.ConfirmedAt)
	}
	var targets []RelayTarget
	require.NoError(t, s.db.Find(&targets).Error)
	require.Len(t, targets, 2)
	for _, target := range targets {
		ops, err := s.operations(ctx, 1, target.ID)
		require.NoError(t, err)
		require.Zero(t, ops.Active)
		require.Zero(t, ops.Unknown)
		require.EqualValues(t, 1, ops.Cancelled)
	}
}

func TestRelayBatchPreSendContextProofCancelsInsteadOfUnknown(t *testing.T) {
	ctx, s, m, o := batchRuntimeFixture(t)
	ctx = restartBatchContext(ctx, m, o)
	m.notSent = NewRelayNotSentCause(context.DeadlineExceeded)
	state, err := s.RunRelayBatch(ctx, o, "original", time.Now().Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, "delivered", state)
	require.Empty(t, m.keys, "pre-send context failure must not invoke native transport")
	var rows []RelayTurn
	require.NoError(t, s.db.Where("tenant_id=? AND original_id=?", 1, "original").Find(&rows).Error)
	require.Len(t, rows, 2)
	for _, row := range rows {
		require.Equal(t, "cancelled", row.State)
		require.Empty(t, row.QuestionID)
		require.Zero(t, row.ConfirmedAt)
	}
	var targets []RelayTarget
	require.NoError(t, s.db.Find(&targets).Error)
	require.Len(t, targets, 2)
	for _, target := range targets {
		ops, err := s.operations(ctx, 1, target.ID)
		require.NoError(t, err)
		require.Zero(t, ops.Active)
		require.Zero(t, ops.Unknown)
		require.EqualValues(t, 1, ops.Cancelled)
	}
}

func TestRelayBatchRuntimeGuards(t *testing.T) {
	for _, tc := range []string{"cancel", "off", "revoked", "source", "actor", "parent", "local_only"} {
		t.Run(tc, func(t *testing.T) {
			ctx, s, m, o := batchRuntimeFixture(t)
			ctx = restartBatchContext(ctx, m, o)
			c := types.ChannelCollaborationFromContext(ctx)
			switch tc {
			case "cancel":
				c.Bind = func(ctrl types.ChannelCollaborationControl) { require.NoError(t, ctrl.Stop(ctx)) }
			case "off":
				ctx = types.WithCollaborationConfig(ctx, &types.CollaborationConfig{Mode: types.CollaborationModeOff})
			case "revoked":
				m.revoke = true
			case "source":
				c.ScopeID = "other"
			case "actor":
				c.SenderID = "other"
			case "parent":
				m.input.Parent.ID = "other"
			case "local_only":
				in := m.inputs["original"]
				in.Question = "/local"
				m.inputs["original"] = in
			}
			ctx = types.WithChannelCollaboration(ctx, c)
			state, err := s.RunRelayBatch(ctx, o, "original", time.Now().Add(time.Minute))
			require.Error(t, err)
			if tc == "cancel" {
				require.Equal(t, "cancelled", state)
			}
			require.Empty(t, m.byKey)
			require.Empty(t, m.deliveries)
		})
	}
}

type blockingBatchTransport struct {
	*multiFixture
	started chan string
	stopped chan string
}

func (f *blockingBatchTransport) ReadRelayLocal(ctx context.Context, _ uint64, _ RelayOrigin, _ string) (string, error) {
	f.started <- "local"
	<-ctx.Done()
	f.stopped <- "local"
	return "", ctx.Err()
}

func (f *blockingBatchTransport) AskRelayProduct(ctx context.Context, t RelayTarget, _, _, _ string) (string, error) {
	f.started <- t.ID
	<-ctx.Done()
	f.stopped <- t.ID
	return "", ctx.Err()
}

func TestRelayBatchRuntimeStopAndConcurrency(t *testing.T) {
	for _, capacity := range []int{1, 3} {
		ctx, s, m, o := batchRuntimeFixture(t)
		ctx = restartBatchContext(ctx, m, o)
		f := &blockingBatchTransport{multiFixture: m, started: make(chan string, 3), stopped: make(chan string, 3)}
		s = NewStore(s.db).Relay(f)
		ctl := make(chan types.ChannelCollaborationControl, 1)
		c := types.ChannelCollaborationFromContext(ctx)
		c.Bind = func(control types.ChannelCollaborationControl) { ctl <- control }
		ctx = types.WithChannelCollaboration(ctx, c)
		ctx = types.WithCollaborationConfig(ctx, &types.CollaborationConfig{Mode: types.CollaborationModeAuto, MaxConcurrency: capacity})
		done := make(chan string, 1)
		go func() {
			state, _ := s.RunRelayBatch(ctx, o, "original", time.Now().Add(time.Minute))
			done <- state
		}()
		receive := func(ch <-chan string) string {
			t.Helper()
			select {
			case msg := <-ch:
				return msg
			case <-time.After(8 * time.Second):
				t.Fatal("batch did not reach expected state")
				return ""
			}
		}
		running := map[string]bool{}
		for range capacity {
			running[receive(f.started)] = true
		}
		require.Len(t, running, capacity)
		require.True(t, running["local"])
		require.NoError(t, (<-ctl).Stop(ctx))
		require.Equal(t, "cancelled", receive(done))
		for range capacity {
			delete(running, receive(f.stopped))
		}
		require.Empty(t, running)
		require.Empty(t, f.started)
		require.Empty(t, m.deliveries)
		// A late retry cannot relaunch cancelled members, including queued work.
		again, err := s.RunRelayBatch(ctx, o, "original", time.Now().Add(time.Minute))
		require.NoError(t, err)
		require.Equal(t, "cancelled", again)
		require.Empty(t, f.started)
	}
}

type blockedLeadBatchTransport struct {
	*multiFixture
	started      chan string
	localRelease chan struct{}
	productStop  chan string
}

func (f *blockedLeadBatchTransport) ReadRelayLocal(_ context.Context, _ uint64, _ RelayOrigin, _ string) (string, error) {
	f.started <- "local"
	<-f.localRelease
	return "late local result", nil
}

func (f *blockedLeadBatchTransport) AskRelayProduct(ctx context.Context, t RelayTarget, _, _, _ string) (string, error) {
	f.started <- t.ID
	<-ctx.Done()
	f.productStop <- t.ID
	return "", ctx.Err()
}

func TestRelayBatchStopConvergesWithBlockedLocal(t *testing.T) {
	ctx, s, m, o := batchRuntimeFixture(t)
	ctx = restartBatchContext(ctx, m, o)
	f := &blockedLeadBatchTransport{
		multiFixture: m, started: make(chan string, 3),
		localRelease: make(chan struct{}), productStop: make(chan string, 2),
	}
	s = NewStore(s.db).Relay(f)
	stop := make(chan struct{})
	wait := func(_ context.Context, ready uint32, _ int, _ bool) (uint32, bool, error) {
		select {
		case <-stop:
			return 0, false, NewRelayNotSent("stop")
		default:
			return ready, false, nil
		}
	}
	type result struct {
		state string
		err   error
	}
	done := make(chan result, 1)
	go func() {
		state, err := s.RunRelayBatchWithWaitPolicy(ctx, o, "original", time.Time{}, time.Minute, wait)
		done <- result{state, err}
	}()
	for range 3 {
		select {
		case <-f.started:
		case <-time.After(5 * time.Second):
			t.Fatal("lead batch did not start all members")
		}
	}
	released := false
	unblock := func() {
		if !released {
			released = true
			close(f.localRelease)
		}
	}
	defer unblock()
	close(stop)
	select {
	case got := <-done:
		require.NoError(t, got.err)
		require.Equal(t, "cancelled", got.state)
	case <-time.After(4 * time.Second):
		t.Fatal("stopped lead batch did not converge")
	}
	for range 2 {
		select {
		case <-f.productStop:
		case <-time.After(2 * time.Second):
			t.Fatal("stopped product member ignored cancellation")
		}
	}
	require.Empty(t, m.deliveries)
	var batchRecord relayBatchRecord
	require.NoError(t, s.db.Where("tenant_id = ? AND request_key = ?", 1, singleRelayKey("batch", 1, o, "original")).Take(&batchRecord).Error)
	require.Equal(t, "cancelled", batchRecord.State)
	var rec collaboration.Record
	require.NoError(t, s.db.Where("id = ?", batchRecord.Owner).Take(&rec).Error)
	var group collaboration.Group
	require.NoError(t, json.Unmarshal([]byte(rec.Data), &group))
	require.Equal(t, "cancelled", group.Status)
	require.Equal(t, "user_stop", group.StopReason)
	require.NotEmpty(t, group.StatusView().Tasks)
	for _, task := range group.StatusView().Tasks {
		require.Equal(t, "cancelled", task.Status, task.Name)
	}
	unblock()
	require.Empty(t, m.deliveries, "late local result must remain fenced after cancellation")
}

type longBatchTransport struct {
	*multiFixture
	localTail, productTail string
}

func (f *longBatchTransport) ReadRelayLocal(context.Context, uint64, RelayOrigin, string) (string, error) {
	return strings.Repeat("本", 1500) + f.localTail, nil
}

func (f *longBatchTransport) SyncReplies(ctx context.Context, target RelayTarget, child, q string, after uint32) (RelayReplyPage, error) {
	return f.ReplayReplies(ctx, target, child, q, after)
}

func (f *longBatchTransport) ReplayReplies(_ context.Context, target RelayTarget, child, q string, _ uint32) (RelayReplyPage, error) {
	token := "甲"
	if target.GroupID == "dedicated-two" {
		token = "乙"
	}
	event := RelayReply{ID: "long", Seq: 1, Kind: "text", Final: true, GroupID: target.GroupID, SubareaID: child, SenderID: target.BotUID, QuoteID: q, Text: strings.Repeat(token, 1600) + f.productTail}
	return RelayReplyPage{Messages: []RelayReply{event}, Complete: true}, nil
}

func TestRelayBatchRuntimeLongSummary(t *testing.T) {
	for _, tc := range []string{"three", "local_tail", "product_tail"} {
		t.Run(tc, func(t *testing.T) {
			ctx, s, m, o := batchRuntimeFixture(t)
			f := &longBatchTransport{multiFixture: m}
			switch tc {
			case "local_tail":
				f.localTail = "secret-file"
			case "product_tail":
				f.productTail = "secret-file"
			}
			s = NewStore(s.db).Relay(f)
			ctx = restartBatchContext(ctx, m, o)
			state, err := s.RunRelayBatch(ctx, o, "original", time.Now().Add(time.Minute))
			if tc != "three" {
				require.ErrorIs(t, err, ErrRelayDenied)
				require.Empty(t, m.deliveries)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "delivered", state)
			require.Len(t, m.deliveries, 1)
			answer := m.deliveries[0].text
			require.Len(t, []rune(answer), 2000)
			require.Equal(t, 3, strings.Count(answer, "…（已截断）"))
			for _, prefix := range []string{"【本地知识】\n\n本", "【产品助手 · Example】\n\n甲", "【产品助手 · Beta】\n\n乙"} {
				require.Contains(t, answer, prefix)
			}
			for _, token := range []string{"本", "甲", "乙"} {
				require.Greater(t, strings.Count(answer, token), 600)
			}
			require.True(t, strings.HasSuffix(answer, "产品助手答复未经本地核验。"))
		})
	}
}

type batchLeadProbe struct {
	*multiFixture
	review func(context.Context)
}

func (m *batchLeadProbe) LeadBatchReviewer() RelayAnswerReviewer { return m }
func (m *batchLeadProbe) ReviewRelayAnswer(ctx context.Context, _ []RelaySummarySource) (string, error) {
	m.review(ctx)
	return "两方材料已核实", ctx.Err()
}

func TestRelayBatchLeadDeliveryOwnsFinalBudget(t *testing.T) {
	for _, mode := range []string{"delivered", "stop", "revoked"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, m, o := batchRuntimeFixture(t)
			root := time.Now().Add(45 * time.Second)
			ctx, stop := context.WithDeadline(restartBatchContext(ctx, m, o), root)
			defer stop()
			cutoff := time.Now().Add(15 * time.Second)
			seen := false
			s.auth = &batchLeadProbe{m, func(c context.Context) {
				seen = true
				end, ok := c.Deadline()
				require.True(t, ok && end.Equal(root))
				var turns []RelayTurn
				require.NoError(t, s.db.Find(&turns).Error)
				require.Len(t, turns, 2)
				for _, turn := range turns {
					require.Equal(t, cutoff.Unix(), turn.Deadline)
					require.Equal(t, "ready", turn.State)
				}
				switch mode {
				case "stop":
					stop()
				case "revoked":
					m.input.Products = nil
				}
			}}
			state, err := s.RunRelayBatch(ctx, o, "original", cutoff)
			require.True(t, seen)
			if mode != "delivered" {
				require.Error(t, err)
				require.Empty(t, m.deliveries)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "delivered", state)
			require.Len(t, m.deliveries, 1)
		})
	}
}

type waitingSecondMember struct{ *multiFixture }

func (f *waitingSecondMember) SyncReplies(ctx context.Context, t RelayTarget, child, q string, after uint32) (RelayReplyPage, error) {
	if t.GroupID == "dedicated-two" {
		return RelayReplyPage{Complete: true}, nil
	}
	return f.multiFixture.SyncReplies(ctx, t, child, q, after)
}

func TestRelayBatchWaitAnswerRetainsOnlyConfirmed(t *testing.T) {
	for _, mode := range []string{"answer", "stop", "invalid"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, m, o := batchRuntimeFixture(t)
			ctx = restartBatchContext(ctx, m, o)
			s = NewStore(s.db).Relay(&waitingSecondMember{m})
			wait := func(_ context.Context, ready uint32, total int, _ bool) (uint32, bool, error) {
				require.Equal(t, 2, total)
				if ready&2 == 0 {
					return ready, false, nil
				}
				if mode == "stop" {
					return 0, false, context.Canceled
				}
				if mode == "invalid" {
					return 7, true, nil
				}
				return ready, true, nil
			}
			for range 2 {
				state, err := s.RunRelayBatchWithWait(ctx, o, "original", time.Now().Add(time.Minute), wait)
				if mode == "answer" {
					require.NoError(t, err)
					require.Equal(t, "delivered", state)
					require.Len(t, m.deliveries, 1)
					require.Contains(t, m.deliveries[0].text, "Example】\n\n已启用")
					require.Contains(t, m.deliveries[0].text, "Beta】\n\n未取得可核实内容")
					require.NotContains(t, m.deliveries[0].text, "未启用")
				} else {
					require.NotEqual(t, "delivered", state)
					require.Empty(t, m.deliveries)
				}
			}
		})
	}
}

type expiryBatchTransport struct {
	*multiFixture
	hold    map[string]bool
	holdAll bool
}

func (f *expiryBatchTransport) SyncReplies(ctx context.Context, t RelayTarget, child, q string, after uint32) (RelayReplyPage, error) {
	if f.holdAll || f.hold[t.GroupID] {
		return RelayReplyPage{Complete: true}, nil
	}
	return f.multiFixture.SyncReplies(ctx, t, child, q, after)
}

func (f *expiryBatchTransport) ReplayReplies(ctx context.Context, t RelayTarget, child, q string, through uint32) (RelayReplyPage, error) {
	if f.holdAll || f.hold[t.GroupID] {
		return RelayReplyPage{Complete: true}, nil
	}
	return f.multiFixture.ReplayReplies(ctx, t, child, q, through)
}

func TestRelayBatchPerRequestExpiryKeepsPartialAndOwnerContinues(t *testing.T) {
	for _, mode := range []string{"partial", "all"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, m, o := batchRuntimeFixture(t)
			ctx = restartBatchContext(ctx, m, o)
			transport := &expiryBatchTransport{multiFixture: m, hold: map[string]bool{}}
			if mode == "all" {
				transport.holdAll = true
			} else {
				transport.hold["dedicated-two"] = true
			}
			s = NewStore(s.db).Relay(transport)
			expired := false
			wait := func(call context.Context, ready uint32, total int, done bool) (uint32, bool, error) {
				require.Equal(t, 2, total)
				if !expired {
					var rows []RelayTurn
					require.NoError(t, s.db.Find(&rows).Error)
					if len(rows) != 2 {
						return ready, false, nil
					}
					for _, row := range rows {
						if row.State != "ready" && (row.State != "waiting" || row.ConfirmedAt == 0) {
							return ready, false, nil
						}
					}
					var threads []struct {
						ID       string
						TargetID string
					}
					require.NoError(t, s.db.Table("octo_relay_threads").Select("id,target_id").Find(&threads).Error)
					targets := map[string]string{}
					for _, thread := range threads {
						targets[thread.ID] = thread.TargetID
					}
					now := time.Now().Unix()
					for _, row := range rows {
						target, err := s.Target(call, 1, targets[row.ThreadID])
						require.NoError(t, err)
						if mode == "all" || target.GroupID == "dedicated-two" {
							require.NoError(t, s.db.Model(&RelayTurn{}).
								Where("tenant_id = 1 AND id = ?", row.ID).
								UpdateColumn("confirmed_at", now-61).Error)
						}
					}
					expired = true
				}
				if done {
					return ready, true, nil
				}
				return ready, false, nil
			}
			state, err := s.RunRelayBatchWithWaitPolicy(ctx, o, "original", time.Time{}, time.Minute, wait)
			require.NoError(t, err)
			require.Equal(t, "delivered", state)
			require.True(t, expired)
			require.Len(t, m.deliveries, 1)
			answer := m.deliveries[0].text
			if mode == "partial" {
				require.Contains(t, answer, "【产品助手 · Example】\n\n已启用")
				require.Contains(t, answer, "【产品助手 · Beta】\n\n未取得可核实内容")
			} else {
				require.Contains(t, answer, "【产品助手 · Example】\n\n未取得可核实内容")
				require.Contains(t, answer, "【产品助手 · Beta】\n\n未取得可核实内容")
			}
			var rec collaboration.Record
			require.NoError(t, s.db.Order("updated_at DESC").Take(&rec).Error)
			var group collaboration.Group
			require.NoError(t, json.Unmarshal([]byte(rec.Data), &group))
			states := map[string]string{}
			for _, task := range group.StatusView().Tasks {
				states[task.Name] = task.Status
			}
			for name, got := range states {
				if strings.HasPrefix(name, "relay_product_") {
					if mode == "all" || name == "relay_product_2" {
						require.Equal(t, "timed_out", got, "expired batch child %s must not be failed", name)
					} else {
						require.Equal(t, "succeeded", got)
					}
				}
			}
			require.Len(t, states, 3)
			require.Len(t, m.keys, 2, "expiry must not re-ask or add a new question")
		})
	}
}

func TestRelayBatchDrainsAbnormalExit(t *testing.T) {
	for _, mode := range []string{"wait error", "cancel", "deadline", "delivery error"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, m, o := batchRuntimeFixture(t)
			ctx = restartBatchContext(ctx, m, o)
			f := &blockedLeadBatchTransport{
				multiFixture: m, started: make(chan string, 3),
				localRelease: make(chan struct{}), productStop: make(chan string, 2),
			}
			defer close(f.localRelease)
			s = NewStore(s.db).Relay(f)
			timeout := 10 * time.Second
			if mode == "deadline" {
				timeout = 2 * time.Second
			}
			ctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			waitErr := errors.New("wait failed")
			wait := func(ctx context.Context, _ uint32, _ int, _ bool) (uint32, bool, error) {
				for range 3 {
					select {
					case <-f.started:
					case <-ctx.Done():
						return 0, false, errors.New("members failed to start")
					}
				}
				switch mode {
				case "cancel":
					cancel()
					<-ctx.Done()
					return 0, false, ctx.Err()
				case "deadline":
					<-ctx.Done()
					return 0, false, ctx.Err()
				case "delivery error":
					m.lose = "answer"
					return 0, true, nil
				default:
					return 0, false, waitErr
				}
			}
			state, err := s.RunRelayBatchWithWaitPolicy(ctx, o, "original", time.Time{}, time.Minute, wait)
			switch mode {
			case "wait error":
				require.ErrorIs(t, err, waitErr)
				require.Equal(t, "failed", state)
			case "cancel":
				require.ErrorIs(t, err, context.Canceled)
				require.Equal(t, "cancelled", state)
			case "deadline":
				require.ErrorIs(t, err, context.DeadlineExceeded)
				require.Equal(t, "timeout", state)
			case "delivery error":
				require.Equal(t, "unknown", state)
			}
			var batch relayBatchRecord
			require.NoError(t, s.db.Where("tenant_id = ? AND request_key = ?", 1, singleRelayKey("batch", 1, o, "original")).Take(&batch).Error)
			require.Equal(t, state, batch.State)
			var row collaboration.Record
			require.NoError(t, s.db.Where("id = ?", batch.Owner).Take(&row).Error)
			var group collaboration.Group
			require.NoError(t, json.Unmarshal([]byte(row.Data), &group))
			require.Equal(t, "cancelled", group.Status)
			reasons := map[string]string{"wait error": "failed", "cancel": "interrupted", "deadline": "deadline", "delivery error": "uncertain"}
			require.Equal(t, reasons[mode], group.StopReason)
			for _, task := range group.StatusView().Tasks {
				require.NotEqual(t, "running", task.Status)
			}
			for range 2 {
				select {
				case <-f.productStop:
				case <-time.After(2 * time.Second):
					t.Fatal("product worker was not cancelled")
				}
			}
		})
	}
}

func TestRelayBatchDeliveredPreservesSuccessOnCleanupFailure(t *testing.T) {
	transient := errors.New("temporary worker store failure")
	for _, failures := range [][]error{{transient, nil}, {nil, transient}, {transient, transient}} {
		state, err := relayBatchCleanupResult(t.Context(), "delivered", nil, failures...)
		require.Equal(t, "delivered", state)
		require.NoError(t, err)
	}
	state, err := relayBatchCleanupResult(t.Context(), "failed", context.DeadlineExceeded, transient, nil)
	require.Equal(t, "unknown", state)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.ErrorIs(t, err, transient)
}
