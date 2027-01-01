package octo

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestRelayWindowClock(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	w, err := relayWindowLimits(start, start.Add(180*time.Second))
	require.NoError(t, err)
	require.Equal(t, start.Add(162*time.Second), w.CollectBy)
	require.Equal(t, start.Add(180*time.Second), w.HardBy)
	for sec, want := range map[int]string{0: "", 29: "", 30: "remind", 59: "remind", 60: "choose", 161: "choose", 162: "summarize", 179: "summarize"} {
		require.Equal(t, want, w.phase(start.Add(time.Duration(sec)*time.Second)))
	}
	require.False(t, w.choose(start.Add(59*time.Second), "answer"))
	require.False(t, w.choose(w.CollectBy, "continue"))
	require.False(t, w.choose(start.Add(time.Minute), "approve"))
	for _, choice := range []string{"continue", "answer", "stop"} {
		at := start.Add(time.Minute)
		candidate := w
		require.True(t, candidate.choose(at, choice))
		require.Equal(t, w.HardBy, candidate.HardBy)
		require.Equal(t, w.CollectBy, candidate.CollectBy)
		if choice == "continue" {
			require.Equal(t, "continue", candidate.phase(at))
			require.True(t, candidate.choose(at.Add(time.Second), "answer"))
		}
		require.False(t, candidate.choose(at.Add(2*time.Second), "continue"))
	}
	short, err := relayWindowLimits(start, start.Add(10*time.Second), start.Add(6*time.Second), start.Add(time.Minute))
	require.NoError(t, err)
	require.Equal(t, start.Add(5*time.Second), short.CollectBy)
	require.Equal(t, "summarize", short.phase(start.Add(30*time.Second)))
	_, err = relayWindowLimits(start, start.Add(time.Second))
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestRelayWaitCardPreservesChoicesAndFiles(t *testing.T) {
	t.Parallel()
	p := &progressCard{updates: make(chan struct{}, 1)}
	v := im.ProductWaitProgress{Phase: "choose", CollectBy: time.Now().Add(time.Minute), Total: 1}
	p.ReportProductWait(v)
	p.output = im.OutputProgress{Saved: 1, Sent: 1}
	res, ok := p.renderCard(CardModeCompact, "one", "reasoning", nil, false, false, false, false, false, 16<<10, 0)
	require.True(t, ok)
	raw, err := json.Marshal(res.Payload)
	require.NoError(t, err)
	text := string(raw)
	for _, want := range []string{"收答截止", "先答", "停止", "继续", "平台已确认"} {
		require.Contains(t, text, want)
	}
	v.Phase = "summarize"
	p.ReportProductWait(v)
	v.Phase = "remind"
	p.ReportProductWait(v)
	resSum, ok := p.renderCard(CardModeCompact, "one", "reasoning", nil, false, false, false, false, false, 16<<10, 0)
	require.True(t, ok)
	require.Equal(t, "正在汇总", resSum.StatusLabel)
	resDone, ok := p.renderCard(CardModeCompact, "one", "completed", nil, false, false, false, false, false, 16<<10, 0)
	require.True(t, ok)
	require.Equal(t, "已部分回复", resDone.StatusLabel)
}

func waitFixture(t *testing.T) (*relayFlow, *relayChannel, relayWindow) {
	t.Helper()
	return waitFixtureFor(t, newRelayFlow(t))
}

func waitFixtureFor(t *testing.T, flow *relayFlow) (*relayFlow, *relayChannel, relayWindow) {
	t.Helper()
	ctx := t.Context()
	id := strings.TrimPrefix(flow.activate(t, "Example", "expert_bot"), "/targets/")
	in := flow.question(t, "42", "alice", "Example 如何配置")
	in.WaitOwner = relayKey("bound-session")
	store := oi.NewStore(flow.a.db)
	target, err := store.Relay(nil).Target(ctx, in.TenantID, id)
	require.NoError(t, err)
	source := &relaySource{
		source: flow.a, channel: in.Channel, msg: in.Message, scope: in.Scope, original: in.Message.MessageID,
		origin: oi.RelayOrigin{ChannelID: in.ChannelID, ScopeID: in.ScopeID, SessionID: in.SessionID, UserID: in.Message.UserID, Generation: 1},
	}
	_, strategy, err := store.ExpertRestrictions(ctx, in.TenantID, in.AgentID, in.ScopeID)
	require.NoError(t, err)
	f := &relayChannel{
		relaySource: source, in: in, store: store, claims: relayClaims{flow.a.db},
		strategy: strategy, selected: []oi.RelayTarget{target}, candidates: map[string]oi.RelayTarget{id: target},
	}
	pin := relayClaim{
		TenantID: in.TenantID, Kind: "plan", RequestKey: relayKey(in.ChannelID, f.original),
		TargetID: id, Revision: target.Revision, Child: relayKey("immutable"),
	}
	require.NoError(t, flow.a.db.Create(&pin).Error)
	now := time.Now().Add(-65 * time.Second)
	w, err := flow.a.changeRelayWindow(ctx, f.msg, in.WaitOwner, pin.Child, func(w *relayWindow) error {
		var err error
		*w, err = relayWindowLimits(now, now.Add(180*time.Second))
		return err
	})
	require.NoError(t, err)
	return flow, f, w
}

func waitMessage(t *testing.T, flow *relayFlow, id, user, text string) *im.IncomingMessage {
	t.Helper()
	in := flow.question(t, id, user, text, "42")
	require.NotNil(t, in.Message.Quote)
	in.Message.Quote.SenderID = "alice"
	raw, err := json.Marshal(in.Message)
	require.NoError(t, err)
	require.NoError(t, flow.a.inboxQuery(t.Context(), in.Message.MessageID).UpdateColumn("input", string(raw)).Error)
	return in.Message
}

func TestRelayWindowResumeAndSingleTerminal(t *testing.T) {
	t.Parallel()
	flow, f, w := waitFixture(t)
	ctx := t.Context()
	m := waitMessage(t, flow, "43", "alice", "继续")
	ok, err := flow.a.ControlProductWait(ctx, m, w.Owner, f.origin.SessionID, f.channel)
	require.True(t, ok)
	require.NoError(t, err)
	require.Equal(t, "finished", inboxRow(t, flow.a, m.MessageID).State)
	restored, err := f.openRelayWindow(ctx, time.Now().Add(30*time.Minute))
	require.NoError(t, err)
	require.Equal(t, "continue", restored.Choice)
	require.True(t, w.Started.Equal(restored.Started))
	require.True(t, w.CollectBy.Equal(restored.CollectBy))
	require.True(t, w.HardBy.Equal(restored.HardBy))
	early, err := f.checkRelayWait(ctx, restored, 0, 1)
	require.NoError(t, err)
	require.False(t, early)
	m = waitMessage(t, flow, "44", "alice", "先答")
	ok, err = flow.a.ControlProductWait(ctx, m, w.Owner, f.origin.SessionID, f.channel)
	require.True(t, ok)
	require.NoError(t, err)
	require.ErrorIs(t, f.checkRelaySupplement(ctx), context.DeadlineExceeded)
	var wg sync.WaitGroup
	var won atomic.Int32
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if early, err := f.closeRelayWait(ctx, restored, 1, 1); err == nil && early {
				won.Add(1)
			}
		}()
	}
	wg.Wait()
	require.EqualValues(t, 1, won.Load())
	_, err = f.openRelayWindow(ctx, time.Now().Add(time.Minute))
	require.ErrorIs(t, err, oi.ErrRelayDenied)
	require.Zero(t, flow.asks.Load())
	require.Zero(t, flow.replies.Load())
}

func TestRelayWindowRejectsStaleAndWrongOwner(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"other human", "new session", "plan changed", "premature", "revoked", "expired"} {
		t.Run(scenario, func(t *testing.T) {
			flow, f, w := waitFixture(t)
			ctx := t.Context()
			observeExpert(t, flow, true)
			actor, owner := "alice", w.Owner
			switch scenario {
			case "other human":
				actor = "bob"
			case "new session":
				owner = relayKey("other")
			case "revoked":
				flow.adminRequest(t, "POST", "/targets/"+f.selected[0].ID+"/pause", map[string]any{"revision": f.selected[0].Revision})
			case "plan changed":
				require.NoError(t, flow.a.db.Model(&relayClaim{}).Where("kind = 'plan'").UpdateColumn("child", relayKey("new-plan")).Error)
			case "expired":
				_, err := flow.a.changeRelayWindow(ctx, f.msg, owner, w.Plan, func(current *relayWindow) error {
					current.CollectBy = time.Now().Add(-time.Second)
					return nil
				})
				require.NoError(t, err)
			}
			m := waitMessage(t, flow, "44", actor, "先答")
			if scenario == "premature" {
				require.NoError(t, flow.a.inboxQuery(ctx, m.MessageID).UpdateColumn("created_at", w.Started.Add(time.Second)).Error)
			}
			handled, _ := flow.a.ControlProductWait(ctx, m, owner, f.origin.SessionID, f.channel)
			require.True(t, handled)
			var source im.IncomingMessage
			require.NoError(t, json.Unmarshal([]byte(inboxRow(t, flow.a, f.original).Input), &source))
			current, ok := readRelayWindow(source.Extra[relayWindowKey])
			require.True(t, ok)
			require.Empty(t, current.Choice)
			require.Zero(t, flow.asks.Load())
		})
	}
}

func TestRelayWindowStopsWithoutRemoteCancelClaim(t *testing.T) {
	t.Parallel()
	flow, f, w := waitFixture(t)
	ctx := t.Context()
	sent := observeExpert(t, flow, true)
	m := waitMessage(t, flow, "44", "alice", "停止")
	handled, err := flow.a.ControlProductWait(ctx, m, w.Owner, f.origin.SessionID, f.channel)
	require.True(t, handled)
	require.NoError(t, err)
	require.Len(t, sent(), 1)
	require.Contains(t, sent()[0], "对方执行状态未知")
	_, err = f.closeRelayWait(ctx, w, 1, 1)
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, "finished", inboxRow(t, flow.a, f.original).State)
	require.ErrorIs(t, f.checkRelaySupplement(ctx), oi.ErrRelayDenied)
	require.Zero(t, flow.asks.Load())
}

func TestRelayWindowPersistsWallClock(t *testing.T) {
	t.Parallel()
	now := time.Now()
	w, err := relayWindowLimits(now, time.Now().Add(20*time.Second))
	require.NoError(t, err)
	w.Owner, w.Plan = "owner", "plan"
	raw, err := json.Marshal(w)
	require.NoError(t, err)
	got, ok := readRelayWindow(string(raw))
	require.True(t, ok)
	require.Equal(t, w, got)
}

func TestLeadExternalWaitStartsAtConfirmationNotReceipt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		caseName string
		age      int
		limit    int
	}{
		{"late lead selection", 200, 600},
		{"old root-sized setting", 200, 180},
		{"short per-request wait", 200, 20},
	} {
		t.Run(tc.caseName, func(t *testing.T) {
			f := newRelayFlow(t)
			f.activate(t, "Example", "expert_bot")
			in := f.question(t, "42", "alice", "Example 如何配置")
			in = selectCutoverLead(t, f, in)
			in.AgentPolicy = &types.CollaborationConfig{Mode: types.CollaborationModeAuto, TimeoutSeconds: tc.limit}
			require.NoError(t, f.a.inboxQuery(t.Context(), in.Message.MessageID).Update("created_at", time.Now().Add(-time.Duration(tc.age)*time.Second)).Error)
			handled, err := f.run(t, in)
			require.True(t, handled)
			require.NoError(t, err)
			require.EqualValues(t, 1, f.asks.Load())
			require.EqualValues(t, 1, f.replies.Load())
		})
	}
}

func TestRelayWindowFollowsEarliestRoot(t *testing.T) {
	t.Parallel()
	start := time.Now().UTC()
	for _, tc := range []struct {
		name    string
		seconds int
		limits  []time.Time
	}{
		{"default", 600, nil},
		{"long", 1800, []time.Time{start.Add(30 * time.Minute)}},
		{"shorter", 420, []time.Time{start.Add(30 * time.Minute), start.Add(7 * time.Minute)}},
		{"upper bound", 3600, []time.Time{start.Add(2 * time.Hour)}},
		{"old cutoff", 180, []time.Time{start.Add(180 * time.Second), start.Add(30 * time.Minute)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, err := relayWindowLimits(start, tc.limits...)
			require.NoError(t, err)
			duration := time.Duration(tc.seconds) * time.Second
			require.Equal(t, start.Add(duration), w.HardBy)
			require.Equal(t, w.HardBy.Add(-duration/10), w.CollectBy)
		})
	}
}

func TestRelayBatchWaitChoices(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"停止", "先答", "继续"} {
		t.Run(command, func(t *testing.T) {
			flow, f, w := waitFixture(t)
			ctx := t.Context()
			observeExpert(t, flow, true)
			f.selected = append(f.selected, oi.RelayTarget{ID: "second"})
			var seen im.ProductWaitProgress
			f.in.WaitProgress = func(v im.ProductWaitProgress) { seen = v }
			wait := f.batchWait(w)
			mask, done, err := wait(ctx, 3, 2, false)
			require.NoError(t, err)
			require.False(t, done)
			require.EqualValues(t, 3, mask)
			require.Equal(t, "choose", seen.Phase)
			require.Equal(t, 1, seen.Received)
			require.Equal(t, 2, seen.Total)
			m := waitMessage(t, flow, "43", "alice", command)
			ok, err := flow.a.ControlProductWait(ctx, m, w.Owner, f.origin.SessionID, f.channel)
			require.NoError(t, err)
			require.True(t, ok)
			mask, done, err = wait(ctx, 7, 2, false)
			switch command {
			case "停止":
				require.ErrorIs(t, err, context.Canceled)
				require.ErrorIs(t, err, oi.ErrRelayNotSent)
				var notSent *oi.RelayNotSentError
				require.ErrorAs(t, err, &notSent)
				require.Equal(t, "stop", notSent.Control)
				require.Equal(t, "stop", seen.Phase)
				require.Error(t, f.checkRelayContinuation(ctx))
				flow.a.finishNoReply(ctx, f.msg)
				err = f.checkRelayContinuation(ctx)
				require.ErrorAs(t, err, &notSent)
				require.Equal(t, "stop", notSent.Control)
			case "先答":
				require.NoError(t, err)
				require.True(t, done)
				require.EqualValues(t, 3, mask)
				require.Equal(t, 1, seen.Received)
				require.Equal(t, "summarize", seen.Phase)
				require.Error(t, f.checkRelayContinuation(ctx))
				var notSent *oi.RelayNotSentError
				require.ErrorAs(t, f.checkRelayContinuation(ctx), &notSent)
				require.Equal(t, "answer", notSent.Control)
				_, _, err = wait(ctx, 7, 2, true)
				require.Error(t, err)
			case "继续":
				require.NoError(t, err)
				require.False(t, done)
				require.True(t, w.CollectBy.Equal(seen.CollectBy))
				require.Equal(t, "continue", seen.Phase)
				mask, done, err = wait(ctx, 7, 2, true)
				require.NoError(t, err)
				require.True(t, done)
				require.EqualValues(t, 7, mask)
				require.NoError(t, f.checkRelayContinuation(ctx))
				var source im.IncomingMessage
				require.NoError(t, json.Unmarshal([]byte(inboxRow(t, flow.a, f.original).Input), &source))
				current, ok := readRelayWindow(source.Extra[relayWindowKey])
				require.True(t, ok)
				require.True(t, current.Closed)
				require.EqualValues(t, 7, current.Ready, "natural completion must persist the verified completion mask")
			}
			require.Zero(t, flow.asks.Load())
		})
	}
}

func TestRelayWindowSoftExpiryDoesNotCancelMembers(t *testing.T) {
	t.Parallel()
	flow, f, w := waitFixture(t)
	ctx := t.Context()
	observeExpert(t, flow, true)
	f.selected = append(f.selected, oi.RelayTarget{ID: "second"})
	f.wait = 5 * time.Minute
	var seen im.ProductWaitProgress
	f.in.WaitProgress = func(v im.ProductWaitProgress) { seen = v }
	w, err := flow.a.changeRelayWindow(ctx, f.msg, w.Owner, w.Plan, func(current *relayWindow) error {
		current.PerRequest = true
		current.CollectBy = time.Now().Add(-time.Second)
		return nil
	})
	require.NoError(t, err)
	mask, done, err := f.batchWait(w)(ctx, 1, 2, false)
	require.NoError(t, err)
	require.False(t, done, "automatic soft expiry must not close or cancel the batch")
	require.EqualValues(t, 1, mask)
	require.Equal(t, "choose", seen.Phase, "the observer keeps offering controls without ending collection")
	require.NoError(t, f.checkRelayContinuation(ctx), "members may continue after the observer soft window")
	require.Zero(t, flow.asks.Load())
}

func TestRelayWindowPerRequestControlsSurviveSoftExpiry(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"继续", "先答", "停止"} {
		t.Run(command, func(t *testing.T) {
			flow, f, w := waitFixture(t)
			ctx := t.Context()
			observeExpert(t, flow, true)
			f.wait = 5 * time.Minute
			w, err := flow.a.changeRelayWindow(ctx, f.msg, w.Owner, w.Plan, func(current *relayWindow) error {
				current.PerRequest = true
				current.CollectBy = time.Now().Add(-time.Second)
				return nil
			})
			require.NoError(t, err)
			m := waitMessage(t, flow, "43", "alice", command)
			ok, err := flow.a.ControlProductWait(ctx, m, w.Owner, f.origin.SessionID, f.channel)
			require.NoError(t, err)
			require.True(t, ok)
			var source im.IncomingMessage
			require.NoError(t, json.Unmarshal([]byte(inboxRow(t, flow.a, f.original).Input), &source))
			current, valid := readRelayWindow(source.Extra[relayWindowKey])
			require.True(t, valid)
			switch command {
			case "继续":
				require.Equal(t, "continue", current.Choice)
			case "先答":
				require.Equal(t, "answer", current.Choice)
			case "停止":
				require.Equal(t, "stop", current.Choice)
			}
			require.False(t, current.Closed)
		})
	}
}

func TestRelayWindowStopWinsBeforeCollectionCloses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, choice, first, stop string
	}{
		{"continue", "继续", "43", "44"},
		{"answer", "先答", "45", "46"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			flow, f, w := waitFixture(t)
			ctx := t.Context()
			observeExpert(t, flow, true)
			f.wait = 5 * time.Minute
			w, err := flow.a.changeRelayWindow(ctx, f.msg, w.Owner, w.Plan, func(current *relayWindow) error {
				current.PerRequest = true
				current.CollectBy = time.Now().Add(-time.Second)
				return nil
			})
			require.NoError(t, err)
			first := waitMessage(t, flow, tc.first, "alice", tc.choice)
			ok, err := flow.a.ControlProductWait(ctx, first, w.Owner, f.origin.SessionID, f.channel)
			require.NoError(t, err)
			require.True(t, ok)

			stop := waitMessage(t, flow, tc.stop, "alice", "停止")
			ok, err = flow.a.ControlProductWait(ctx, stop, w.Owner, f.origin.SessionID, f.channel)
			require.NoError(t, err)
			require.True(t, ok)

			var source im.IncomingMessage
			require.NoError(t, json.Unmarshal([]byte(inboxRow(t, flow.a, f.original).Input), &source))
			current, valid := readRelayWindow(source.Extra[relayWindowKey])
			require.True(t, valid)
			require.Equal(t, "stop", current.Choice)
		})
	}
}

func TestRelayWindowRebasePreservesTaskProgress(t *testing.T) {
	t.Parallel()
	flow, f, w := waitFixture(t)
	ctx := t.Context()
	f.wait = 5 * time.Minute
	now := time.Now()
	w, err := flow.a.changeRelayWindow(ctx, f.msg, w.Owner, w.Plan, func(current *relayWindow) error {
		started := now.Add(-200 * time.Second)
		hard := now.Add(-10 * time.Second)
		bounds, err := relayWindowLimits(started, hard)
		if err != nil {
			return err
		}
		current.Started, current.CollectBy, current.HardBy = bounds.Started, bounds.CollectBy, bounds.HardBy
		current.PerRequest = true
		current.Ready = 5
		current.BatchSize = 2
		current.Choice = "continue"
		return nil
	})
	require.NoError(t, err)
	require.False(t, now.Before(w.HardBy))

	rebased, err := f.openRelayWindow(ctx, now.Add(5*time.Minute))
	require.NoError(t, err)
	require.True(t, rebased.PerRequest)
	require.True(t, rebased.Started.After(w.Started))
	require.Equal(t, "continue", rebased.Choice)
	require.EqualValues(t, 5, rebased.Ready)
	require.Equal(t, 2, rebased.BatchSize)
}

func TestExternalWaitRequiresOriginalLeadWindow(t *testing.T) {
	t.Parallel()
	flow, f, w := waitFixture(t)
	registerTestProductExecutor(t, flow)
	in := f.in
	in.Discover = func([]im.ProductCapability) { t.Fatal("unexpected discovery") }
	require.False(t, flow.a.HasExternalWait(in.Message))
	in.Message.Extra[teamEpochKey] = "takeover"
	w.Plan = "lead:" + w.Plan
	plan := relayClaim{Child: w.Plan}
	check := func(state relayWindow, want bool) {
		t.Helper()
		encoded, err := json.Marshal(state)
		require.NoError(t, err)
		in.Message.Extra[relayWindowKey] = string(encoded)
		require.True(t, flow.a.HasExternalWait(in.Message))
		require.Equal(t, want, flow.a.canResumeExternal(in, plan))
	}
	check(w, true)
	w.Choice = "stop"
	check(w, false)
	w.Choice = "continue"
	check(w, true)
	w.Closed = true
	check(w, false)
	w.Closed = false
	w.Owner = "changed"
	check(w, false)
	w.Owner = in.WaitOwner
	plan.Child = "fixed:another"
	check(w, false)
	// A mismatched persisted plan cannot fall back to a new delegation.
	handled, err := flow.run(t, in)
	require.True(t, handled)
	require.ErrorIs(t, err, oi.ErrRelayDenied)
	require.Zero(t, flow.asks.Load())
	require.Zero(t, flow.replies.Load())
}
