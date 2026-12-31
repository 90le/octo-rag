package octo

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/models/chat"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func registerTestProductExecutor(t *testing.T, f *relayFlow) *collaboration.Runtime {
	t.Helper()
	rt := collaboration.New(collaboration.NewStore(f.a.db), nil)
	rt.Poll = 25 * time.Millisecond
	f.a.productExecutor = NewOctoProductBotExecutor(rt)
	require.NoError(t, rt.RegisterExecutor(f.a.productExecutor))
	rt.Start(t.Context())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, rt.Stop(ctx))
	})
	return rt
}

func TestOctoProductBotExecutorChannelFlow(t *testing.T) {
	t.Parallel()
	f := newRelayFlow(t)
	rt := registerTestProductExecutor(t, f)
	f.activate(t, "Example", "expert_bot")
	for _, in := range []struct{ id, user, text string }{
		{"40", "alice", "/local Example 如何配置"},
		{"41", "bob", "Example 如何配置"},
	} {
		handled, err := f.run(t, f.question(t, in.id, in.user, in.text))
		require.NoError(t, err)
		require.False(t, handled)
	}
	var count int64
	require.NoError(t, f.a.db.Model(&collaboration.Record{}).Count(&count).Error)
	require.Zero(t, count)
	f.wantReply = "暂时无法核实"
	in := f.question(t, "42", "alice", "Example 如何配置")
	// Use a neutral session key. The fixture's default includes the user name.
	in.SessionID = "synthetic-session"
	in.Model = scriptedRelayModel
	handled, err := f.run(t, in)
	require.NoError(t, err)
	require.True(t, handled)
	var rec collaboration.Record
	require.NoError(t, f.a.db.Take(&rec).Error)
	require.Equal(t, "completed", rec.Status)
	for _, secret := range []string{"alice", "Example 如何配置", "参考设置说明", flowOrigin, "expert_bot"} {
		require.NotContains(t, rec.Data, secret)
	}
	scope := collaboration.Scope{TenantID: rec.TenantID, SessionID: rec.SessionID, UserID: rec.UserID, ID: rec.ID}
	g, err := rt.Store.Read(t.Context(), scope)
	require.NoError(t, err)
	require.Len(t, g.Members, 1)
	require.Equal(t, collaboration.MemberOctoProduct, g.Members[0].Target.Kind)
	require.Len(t, g.Members[0].Runs, 1)
	run := g.Members[0].Runs[0]
	require.Equal(t, "succeeded", run.State)
	require.NotNil(t, run.Remote)
	require.NotEmpty(t, run.Remote.Digest)
	require.Equal(t, "500", run.Remote.Receipt)
	var row oi.RelayTurn
	require.NoError(t, f.a.db.Where("id=?", run.Remote.TurnID).Take(&row).Error)
	require.Equal(t, "delivered", row.State)
	require.Equal(t, "900", row.ReceiptID)
	// No entry model is configured in this fixture. The fallback must
	// explicitly signal missing verification and never forward worker text.
	body := inboxRow(t, f.a, in.Message.MessageID).Reply
	require.Contains(t, body, "暂时无法核实")
	require.NotContains(t, body, "参考设置说明")
	require.Error(t, rt.ResolveRemote(t.Context(), scope, *run.Remote, collaboration.Result{Answer: "late"}))
	handled, err = f.run(t, in)
	require.True(t, handled)
	require.Error(t, err)
	require.EqualValues(t, 1, f.creates.Load())
	require.EqualValues(t, 1, f.asks.Load())
	require.EqualValues(t, 1, f.replies.Load())
}

type relayEntryChat interface{ chat.Chat }

type syntheticRelayReviewer struct {
	relayEntryChat
	calls atomic.Int32
	input string
}

func (m *syntheticRelayReviewer) Chat(_ context.Context, msgs []chat.Message, opts *chat.ChatOptions) (*types.ChatResponse, error) {
	if len(msgs) == 2 && strings.Contains(msgs[1].Content, `"candidates"`) {
		return &types.ChatResponse{Content: chooseFixtureProducts(msgs[1].Content)}, nil
	}
	m.calls.Add(1)
	if opts == nil || !opts.Isolated || len(msgs) != 2 {
		return nil, oi.ErrRelayDenied
	}
	m.input = msgs[1].Content
	return &types.ChatResponse{Content: `{"answer":"请查阅配置指南。","support":[{"source":1,"quote":"参考设置说明"}],"gap":"适用版本"}`}, nil
}

func TestOctoProductBotExecutorEntryChecksEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, reply, want string }{
		{"supported", "参考设置说明", "请查阅配置指南"},
		{"unrelated", "另一项业务的年度总结", "暂时无法核实"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRelayFlow(t)
			registerTestProductExecutor(t, f)
			f.activate(t, "Example", "expert_bot")
			f.firstAnswer, f.wantReply = tc.reply, tc.want
			in := f.question(t, "42", "alice", "Example 如何配置")
			model := &syntheticRelayReviewer{}
			in.Model = func(context.Context) (chat.Chat, error) { return model, nil }
			handled, err := f.run(t, in)
			require.NoError(t, err)
			require.True(t, handled)
			require.EqualValues(t, 1, model.calls.Load())
			require.Contains(t, model.input, "Example 如何配置")
			require.Contains(t, model.input, tc.reply)
			for _, hidden := range []string{flowOrigin, "expert_bot", "alice", "产品助手 · Example"} {
				require.NotContains(t, model.input, hidden)
			}
			body := inboxRow(t, f.a, in.Message.MessageID).Reply
			require.Contains(t, body, tc.want)
			require.NotContains(t, body, tc.reply)
			if tc.name == "supported" {
				require.Contains(t, body, "适用版本")
			} else {
				require.NotContains(t, body, "请查阅配置指南")
			}
			require.EqualValues(t, 1, f.asks.Load())
			require.EqualValues(t, 1, f.replies.Load())
		})
	}
}

func TestOctoProductBotExecutorLostReceiptNoReplay(t *testing.T) {
	t.Parallel()
	f := newRelayFlow(t)
	rt := registerTestProductExecutor(t, f)
	f.activate(t, "Example", "expert_bot")
	in := f.question(t, "42", "alice", "Example 如何配置")
	f.loseReceipt.Store(true)
	handled, err := f.run(t, in)
	require.True(t, handled)
	require.ErrorIs(t, err, ErrRelayWriteUnknown)
	var rec collaboration.Record
	require.NoError(t, f.a.db.Take(&rec).Error)
	g, err := rt.Store.Read(t.Context(), collaboration.Scope{TenantID: rec.TenantID, SessionID: rec.SessionID, UserID: rec.UserID, ID: rec.ID})
	require.NoError(t, err)
	require.Len(t, g.Members, 1)
	require.Equal(t, "needs_attention", g.Members[0].Runs[0].State)
	f.loseReceipt.Store(false)
	handled, err = f.run(t, in)
	require.True(t, handled)
	require.Error(t, err)
	// A process with the previous single-product sender must not adopt it.
	f.a.productExecutor = nil
	handled, err = f.run(t, in)
	require.True(t, handled)
	require.ErrorIs(t, err, oi.ErrRelayDenied)
	require.EqualValues(t, 1, f.creates.Load())
	require.EqualValues(t, 1, f.asks.Load())
	require.Zero(t, f.replies.Load())
}

// Stop the first scheduler after the native question acknowledgement. A new
// runtime must reconstruct authority from the original inbox, never resend
// the question or reuse the first runtime's credentials.
func TestOctoProductBotExecutorRestartsFromReceipt(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"legacy", "lead", "composed", "edited"} {
		t.Run(mode, func(t *testing.T) {
			lead := mode != "legacy"
			flow := newRelayFlow(t)
			path := flow.activate(t, "Example", "expert_bot")
			in := flow.question(t, "42", "alice", "Example 如何配置")
			ctx := types.WithChannelCollaboration(t.Context(), &types.ChannelCollaboration{
				TenantID: in.TenantID, Platform: string(Platform), ChannelID: in.ChannelID,
				SenderID: in.Message.UserID, ChatID: in.Message.ChatID, ThreadID: in.Message.ThreadID,
				SessionID: in.SessionID, ScopeID: in.ScopeID, AccountID: in.AccountID, Reauthorize: in.Recheck,
			})
			db := flow.a.db
			rt := collaboration.New(collaboration.NewStore(db), nil)
			ex := NewOctoProductBotExecutor(rt)
			require.NoError(t, rt.RegisterExecutor(ex))
			flow.a.productExecutor = ex
			row := inboxRow(t, flow.a, in.Message.MessageID)
			o := oi.RelayOrigin{ChannelID: in.ChannelID, ScopeID: in.ScopeID, SessionID: in.SessionID, UserID: in.Message.UserID, Generation: row.CreatedAt.UnixNano()}
			s := oi.NewStore(db)
			target, err := s.Relay(nil).Target(ctx, in.TenantID, path[len("/targets/"):])
			require.NoError(t, err)
			_, strategy, err := s.ExpertRestrictions(ctx, in.TenantID, in.AgentID, in.ScopeID)
			require.NoError(t, err)
			f := &relayChannel{
				relaySource: &relaySource{source: flow.a, channel: in.Channel, msg: in.Message, scope: in.Scope, origin: o, original: in.Message.MessageID},
				in:          in, claims: relayClaims{db}, store: s, strategy: strategy,
				candidates: map[string]oi.RelayTarget{target.ID: target}, selected: []oi.RelayTarget{target},
			}
			if lead {
				question := "Example 如何配置"
				if mode == "composed" || mode == "edited" {
					question = "Example 的设置步骤有哪些？"
				}
				f.in.Assignments = []im.ProductAssignment{{Target: toIMRelayTarget(target), Question: question}}
				in.Discover = func([]im.ProductCapability) { t.Fatal("rediscovery on recovery") }
			}
			durable, err := f.pinPlan(ctx)
			require.NoError(t, err)
			require.True(t, durable)
			slot, digest, err := f.memberSource(ctx)
			require.NoError(t, err)
			b, err := rt.AcquireRecoverableParent(ctx, slot.scope, digest)
			require.NoError(t, err)
			until := time.Now().Add(time.Minute)
			require.NoError(t, rt.ConfigureLocal(ctx, b.Scope, b.ParentOwner, nil))
			require.NoError(t, b.SaveWait(ctx, []byte(digest), until))
			ex.grants.Store(slot, &productGrant{f: f, parent: b, digest: digest, deadline: until})
			_, err = rt.SpawnBatch(b.Context(ctx), slot.scope, []collaboration.SpawnRequest{
				{Key: digest, Name: "product", Target: slot.target, Config: digest, Query: digest},
			})
			require.NoError(t, err)
			rt.TickLocal(ctx, slot.scope)
			require.Eventually(t, func() bool {
				group, err := rt.Store.Read(ctx, slot.scope)
				return err == nil && group.Members[0].Runs[0].State == "waiting"
			}, 10*time.Second, 20*time.Millisecond)
			require.EqualValues(t, 1, flow.asks.Load())
			require.Zero(t, flow.replies.Load())
			ex.grants.Delete(slot)
			require.NoError(t, rt.Store.Change(ctx, slot.scope, func(group *collaboration.Group) error {
				group.ParentLease = time.Now().Add(150 * time.Millisecond)
				return nil
			}))
			replacement := registerTestProductExecutor(t, flow)
			flow.wantReply = "请查阅配置指南"
			model := &syntheticRelayReviewer{}
			in.Model = func(context.Context) (chat.Chat, error) { return model, nil }
			flow.editedQuestion.Store(mode == "edited")
			handled, err := flow.run(t, in)
			if mode == "edited" {
				require.True(t, handled)
				require.ErrorIs(t, err, oi.ErrRelayDenied)
				require.EqualValues(t, 1, flow.asks.Load())
				require.Zero(t, flow.replies.Load())
				require.Zero(t, model.calls.Load())
				return
			}
			require.NoError(t, err)
			require.True(t, handled)
			group, err := replacement.Store.Read(ctx, slot.scope)
			require.NoError(t, err)
			require.Equal(t, "completed", group.Status)
			require.False(t, group.Rebinding)
			if lead {
				require.Contains(t, inboxRow(t, flow.a, in.Message.MessageID).Reply, "外部智能体来源：Example")
			}
			require.EqualValues(t, 1, model.calls.Load())
			require.NotContains(t, inboxRow(t, flow.a, in.Message.MessageID).Reply, "参考设置说明")
			require.Len(t, group.Members, 1)
			require.Equal(t, 1, group.Members[0].Runs[0].Attempt)
			require.EqualValues(t, 1, flow.creates.Load())
			require.EqualValues(t, 1, flow.asks.Load())
			require.EqualValues(t, 1, flow.replies.Load())
		})
	}
}

type durableSingleHarness struct {
	flow   *relayFlow
	rt     *collaboration.Runtime
	ex     *ProductBotExecutor
	f      *relayChannel
	slot   productSlot
	digest string
	b      *collaboration.Binding
	in     relayInput
	ctx    context.Context
	window relayWindow
	target oi.RelayTarget
	grant  *productGrant
}

func newDurableSingleHarness(t *testing.T) *durableSingleHarness {
	t.Helper()
	flow := newRelayFlow(t)
	path := flow.activate(t, "Example", "expert_bot")
	in := flow.question(t, "42", "alice", "Example 如何配置")
	in.SessionID = "synthetic-session"
	ctx := types.WithChannelCollaboration(t.Context(), &types.ChannelCollaboration{
		TenantID: in.TenantID, Platform: string(Platform), ChannelID: in.ChannelID,
		SenderID: in.Message.UserID, ChatID: in.Message.ChatID, ThreadID: in.Message.ThreadID,
		SessionID: in.SessionID, ScopeID: in.ScopeID, AccountID: in.AccountID, Reauthorize: in.Recheck,
	})
	rt := collaboration.New(collaboration.NewStore(flow.a.db), nil)
	rt.Poll = 10 * time.Millisecond
	ex := NewOctoProductBotExecutor(rt)
	flow.a.productExecutor = ex
	require.NoError(t, rt.RegisterExecutor(ex))
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, rt.Stop(stopCtx))
	})
	row := inboxRow(t, flow.a, in.Message.MessageID)
	o := oi.RelayOrigin{
		ChannelID: in.ChannelID, ScopeID: in.ScopeID, SessionID: in.SessionID,
		UserID: in.Message.UserID, Generation: row.CreatedAt.UnixNano(),
	}
	store := oi.NewStore(flow.a.db)
	target, err := store.Relay(nil).Target(ctx, in.TenantID, strings.TrimPrefix(path, "/targets/"))
	require.NoError(t, err)
	_, strategy, err := store.ExpertRestrictions(ctx, in.TenantID, in.AgentID, in.ScopeID)
	require.NoError(t, err)
	f := &relayChannel{
		relaySource: &relaySource{source: flow.a, channel: in.Channel, msg: in.Message, scope: in.Scope, origin: o, original: in.Message.MessageID},
		in:          in, claims: relayClaims{flow.a.db}, store: store, strategy: strategy,
		candidates: map[string]oi.RelayTarget{target.ID: target}, selected: []oi.RelayTarget{target},
		wait: 5 * time.Minute,
	}
	durable, err := f.pinPlan(ctx)
	require.NoError(t, err)
	require.True(t, durable)
	window, err := f.openRelayWindow(ctx, time.Now().Add(5*time.Minute))
	require.NoError(t, err)
	slot, digest, err := f.memberSource(ctx)
	require.NoError(t, err)
	b, err := rt.AcquireRecoverableParent(ctx, slot.scope, digest)
	require.NoError(t, err)
	require.NoError(t, rt.ConfigureLocal(ctx, b.Scope, b.ParentOwner, &types.CollaborationConfig{Mode: types.CollaborationModeAuto}))
	require.NoError(t, b.SaveWait(ctx, []byte(digest), time.Now().Add(time.Hour)))
	grant := &productGrant{f: f, parent: b, digest: digest, deadline: time.Now().Add(time.Hour)}
	ex.grants.Store(slot, grant)
	_, err = rt.SpawnBatch(b.Context(ctx), slot.scope, []collaboration.SpawnRequest{
		{Key: digest, Name: "product", Target: slot.target, Config: digest, Query: digest},
	})
	require.NoError(t, err)
	return &durableSingleHarness{
		flow: flow, rt: rt, ex: ex, f: f, slot: slot, digest: digest, b: b,
		in: in, ctx: ctx, window: window, target: target, grant: grant,
	}
}

func (h *durableSingleHarness) waitForRunState(t *testing.T, want string) *collaboration.Group {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	actual := "<missing>"
	detail := ""
	for time.Now().Before(deadline) {
		group, readErr := h.rt.Store.Read(h.ctx, h.slot.scope)
		if readErr == nil && len(group.Members) == 1 && len(group.Members[0].Runs) == 1 {
			run := group.Members[0].Runs[0]
			actual = run.State
			if actual == want {
				return group
			}
			detail = " failure=" + run.Failure + " error=" + run.Result.Error
		} else {
			actual = "<missing>"
			if readErr != nil {
				actual += ": " + readErr.Error()
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("run state = %q, want %q%s", actual, want, detail)
	return nil
}

func (h *durableSingleHarness) tick(t *testing.T) {
	t.Helper()
	h.rt.TickLocal(h.ctx, h.slot.scope)
}

func (h *durableSingleHarness) persistControl(t *testing.T, change func(*relayWindow) error) {
	t.Helper()
	plan, err := h.flow.a.relayPlan(h.ctx, h.f.original)
	require.NoError(t, err)
	owner := h.in.WaitOwner
	if owner == "" {
		owner = "unbound:" + relayKey(h.in.SessionID, h.f.original)
	}
	_, err = h.flow.a.changeRelayWindow(h.ctx, h.in.Message, owner, plan.Child, change)
	require.NoError(t, err)
}

func TestDurableSingleStopBeforeAskAndDelivery(t *testing.T) {
	t.Parallel()
	t.Run("before_ask", func(t *testing.T) {
		h := newDurableSingleHarness(t)
		h.persistControl(t, func(w *relayWindow) error {
			w.Choice = "stop"
			return nil
		})
		_, err := h.f.AskRelayProduct(h.ctx, h.target, testRelayChild, "stop-before-ask", "Example 如何配置")
		require.ErrorIs(t, err, oi.ErrRelayNotSent)
		var notSent *oi.RelayNotSentError
		require.ErrorAs(t, err, &notSent)
		require.Equal(t, "stop", notSent.Control)
		require.Zero(t, h.flow.asks.Load())
		require.Zero(t, h.flow.replies.Load())
		require.Equal(t, "finished", inboxRow(t, h.flow.a, h.f.original).State)
		// A late runtime tick or replay cannot revive the stopped request.
		h.tick(t)
		group := h.waitForRunState(t, "cancelled")
		require.Equal(t, "cancelled", group.StatusView().Tasks[0].Status)
		require.Zero(t, h.flow.asks.Load())
		require.Zero(t, h.flow.replies.Load())
		_, _ = h.flow.a.DispatchAssignments(h.ctx, h.in.toDispatchRequest())
		require.Zero(t, h.flow.asks.Load())
		require.Zero(t, h.flow.replies.Load())
	})

	t.Run("before_delivery_after_member_succeeded", func(t *testing.T) {
		h := newDurableSingleHarness(t)
		h.tick(t)
		h.waitForRunState(t, "waiting")
		require.EqualValues(t, 1, h.flow.asks.Load())
		h.tick(t)
		group := h.waitForRunState(t, "succeeded")
		handle := *group.Members[0].Runs[0].Remote
		h.persistControl(t, func(w *relayWindow) error {
			w.Choice = "stop"
			return nil
		})
		require.ErrorIs(t, h.grant.waitSingle(h.ctx, h.slot, h.window), context.Canceled)
		require.Zero(t, h.flow.replies.Load(), "a succeeded member cannot bypass an explicit stop")
		require.Equal(t, "finished", inboxRow(t, h.flow.a, h.f.original).State)
		h.b.End(false)
		require.Error(t, h.rt.ResolveRemote(h.ctx, h.slot.scope, handle, collaboration.Result{Answer: "late"}))
		h.tick(t)
		require.Zero(t, h.flow.replies.Load())
		require.EqualValues(t, 1, h.flow.asks.Load())
	})
}

func TestRelaySinglePreSendControlCancelsAndDeliversAtMostOneGap(t *testing.T) {
	t.Parallel()
	for _, choice := range []string{"answer", "stop"} {
		t.Run(choice, func(t *testing.T) {
			h := newDurableSingleHarness(t)
			h.flow.wantReply = "无法确认本题结论"
			h.persistControl(t, func(w *relayWindow) error {
				w.Choice = choice
				return nil
			})
			require.NoError(t, h.f.single(h.ctx, h.f.store.Relay(h.f), time.Time{}, 5*time.Minute))
			rows, err := h.f.store.ExistingRelayTurns(h.ctx, h.in.TenantID, h.f.origin, h.f.original)
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.Equal(t, "cancelled", rows[0].State)
			require.Empty(t, rows[0].QuestionID)
			require.Zero(t, h.flow.asks.Load(), "explicit control won before native transport")
			row := inboxRow(t, h.flow.a, h.f.original)
			if choice == "answer" {
				require.EqualValues(t, 1, h.flow.replies.Load())
				require.Contains(t, row.Reply, "无法确认本题结论")
				require.Equal(t, "delivered", row.State)
			} else {
				require.Zero(t, h.flow.replies.Load())
				require.Equal(t, "finished", row.State)
			}
			_ = h.f.single(h.ctx, h.f.store.Relay(h.f), time.Time{}, 5*time.Minute)
			require.Zero(t, h.flow.asks.Load())
			if choice == "answer" {
				require.EqualValues(t, 1, h.flow.replies.Load(), "pre-send recovery must not duplicate the gap")
			}
		})
	}
}

func TestDurableSinglePreSendControlReleasesTurnAndDeliversOneGap(t *testing.T) {
	t.Parallel()
	for _, choice := range []string{"answer", "stop"} {
		t.Run(choice, func(t *testing.T) {
			h := newDurableSingleHarness(t)
			h.flow.wantReply = "无法确认本题结论"
			h.persistControl(t, func(w *relayWindow) error {
				w.Choice = choice
				return nil
			})
			h.tick(t)
			h.waitForRunState(t, "cancelled")
			rows, err := h.f.store.ExistingRelayTurns(h.ctx, h.in.TenantID, h.f.origin, h.f.original)
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.Equal(t, "cancelled", rows[0].State)
			require.Empty(t, rows[0].QuestionID, "cancelled asking boundary must carry no native receipt")
			require.Zero(t, h.flow.asks.Load())

			require.NoError(t, h.grant.waitSingle(h.ctx, h.slot, h.window))
			row := inboxRow(t, h.flow.a, h.f.original)
			if choice == "answer" {
				require.EqualValues(t, 1, h.flow.replies.Load())
				require.Contains(t, row.Reply, "无法确认本题结论")
				require.Equal(t, "delivered", row.State)
			} else {
				require.Zero(t, h.flow.replies.Load())
				require.Equal(t, "finished", row.State)
			}
			_ = h.grant.waitSingle(h.ctx, h.slot, h.window)
			require.Zero(t, h.flow.asks.Load())
			if choice == "answer" {
				require.EqualValues(t, 1, h.flow.replies.Load())
			}
		})
	}
}

func TestDurableSingleExpiryPreservesCommittedResultOrDeliversOneGap(t *testing.T) {
	t.Parallel()
	t.Run("all_expired_owner_continues", func(t *testing.T) {
		h := newDurableSingleHarness(t)
		h.flow.wantReply = "无法确认本题结论"
		h.tick(t)
		h.waitForRunState(t, "waiting")
		rows, err := h.f.store.ExistingRelayTurns(h.ctx, h.in.TenantID, h.f.origin, h.f.original)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		require.Equal(t, "waiting", rows[0].State)
		require.NoError(t, h.rt.Store.Change(h.ctx, h.slot.scope, func(group *collaboration.Group) error {
			run := group.Members[0].Runs[0]
			run.State, run.CancelRequested = "timed_out", true
			return nil
		}))
		require.NoError(t, h.grant.waitSingle(h.ctx, h.slot, h.window))
		require.EqualValues(t, 1, h.flow.replies.Load())
		require.Equal(t, "delivered", inboxRow(t, h.flow.a, h.f.original).State)
		require.Contains(t, inboxRow(t, h.flow.a, h.f.original).Reply, "无法确认本题结论")
		require.EqualValues(t, 1, h.flow.asks.Load(), "expiry gap must not re-ask")
	})

	t.Run("result_committed_before_deadline_is_preserved", func(t *testing.T) {
		h := newDurableSingleHarness(t)
		h.tick(t)
		h.waitForRunState(t, "waiting")
		rows, err := h.f.store.ExistingRelayTurns(h.ctx, h.in.TenantID, h.f.origin, h.f.original)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		result, err := h.f.store.Relay(h.f).PollReplies(h.ctx, h.in.TenantID, h.f.origin, rows[0].ID, h.f)
		require.NoError(t, err)
		require.Equal(t, "ready", result.Status)
		require.NoError(t, h.rt.Store.Change(h.ctx, h.slot.scope, func(group *collaboration.Group) error {
			run := group.Members[0].Runs[0]
			run.State, run.CancelRequested = "timed_out", true
			return nil
		}))
		require.NoError(t, h.grant.waitSingle(h.ctx, h.slot, h.window))
		require.EqualValues(t, 1, h.flow.replies.Load())
		reply := inboxRow(t, h.flow.a, h.f.original).Reply
		require.Contains(t, reply, "参考设置说明")
		require.NotContains(t, reply, "无法确认本题结论")
		require.EqualValues(t, 1, h.flow.asks.Load())
	})
}

func TestDurableSingleExpiredAnswerAndStopRecoverAfterRestart(t *testing.T) {
	t.Parallel()
	for _, choice := range []string{"answer", "stop"} {
		t.Run(choice, func(t *testing.T) {
			h := newDurableSingleHarness(t)
			h.tick(t)
			h.waitForRunState(t, "waiting")
			// Expire the persisted per-request clock as well as the observer
			// window. A durable explicit answer/stop must still win.
			require.NoError(t, h.flow.a.db.Model(&oi.RelayTurn{}).
				Where("tenant_id=? AND original_id=?", h.in.TenantID, h.f.original).
				UpdateColumn("confirmed_at", time.Now().Add(-10*time.Minute).Unix()).Error)
			past := time.Now().Add(-10 * time.Minute)
			expired, err := relayWindowLimits(past, time.Now().Add(-time.Minute))
			require.NoError(t, err)
			expired.PerRequest = true
			expired.Choice = choice
			expired.Closed = choice == "answer"
			h.persistControl(t, func(w *relayWindow) error {
				*w = expired
				return nil
			})
			h.ex.grants.Delete(h.slot)
			require.NoError(t, h.rt.Store.Change(h.ctx, h.slot.scope, func(group *collaboration.Group) error {
				group.ParentLease = time.Now().Add(100 * time.Millisecond)
				return nil
			}))
			h.flow.wantReply = "无法确认本题结论"
			replacement := collaboration.New(collaboration.NewStore(h.flow.a.db), nil)
			ex := NewOctoProductBotExecutor(replacement)
			h.flow.a.productExecutor = ex
			require.NoError(t, replacement.RegisterExecutor(ex))
			replacement.Poll = 10 * time.Millisecond
			handled, err := h.flow.run(t, h.in)
			require.True(t, handled)
			require.NoError(t, err)
			if choice == "stop" {
				require.Zero(t, h.flow.replies.Load())
				require.Equal(t, "finished", inboxRow(t, h.flow.a, h.f.original).State)
			} else {
				require.EqualValues(t, 1, h.flow.replies.Load())
				require.Contains(t, inboxRow(t, h.flow.a, h.f.original).Reply, "无法确认本题结论")
				_, _ = h.flow.run(t, h.in)
				require.EqualValues(t, 1, h.flow.replies.Load())
			}
			require.EqualValues(t, 1, h.flow.asks.Load(), "restart recovery must not re-ask")
		})
	}
}

func askingPreflightBarrier(t *testing.T, flow *relayFlow, expected ...int) (<-chan struct{}, func()) {
	t.Helper()
	reached, release := make(chan struct{}), make(chan struct{})
	count := 1
	if len(expected) > 0 {
		count = expected[0]
	}
	var (
		mu       sync.Mutex
		held     int
		released bool
	)
	flow.setPreflightHook(func() {
		var row struct{ State string }
		err := flow.a.db.Raw("SELECT state FROM octo_relay_turns WHERE state = 'asking' LIMIT 1").Scan(&row).Error
		if err != nil || row.State != "asking" {
			return
		}
		mu.Lock()
		if released {
			mu.Unlock()
			return
		}
		held++
		if held == count {
			close(reached)
		}
		mu.Unlock()
		<-release
	})
	var releaseOnce sync.Once
	return reached, func() {
		releaseOnce.Do(func() {
			mu.Lock()
			released = true
			mu.Unlock()
			close(release)
		})
	}
}

func waitForBarrier(t *testing.T, ch <-chan struct{}, description string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for %s", description)
	}
}

func TestRelayPreSendContextCancellationCancelsTurnInsteadOfUnknown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		deadline bool
		cancel   error
	}{
		{"cancel", false, context.Canceled},
		{"deadline", true, context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newDurableSingleHarness(t)
			reached, release := askingPreflightBarrier(t, h.flow)
			ctx, stop := context.WithCancel(t.Context())
			if tc.deadline {
				stop()
				ctx, stop = context.WithDeadline(t.Context(), time.Now().Add(2*time.Second))
			}
			defer stop()
			type outcome struct {
				ref oi.RelayMemberReceipt
				err error
			}
			done := make(chan outcome, 1)
			go func() {
				ref, err := h.f.store.Relay(h.f).StartRelayMemberWithWait(ctx, h.target, h.f.origin, h.f.original, time.Time{}, 5*time.Minute)
				done <- outcome{ref, err}
			}()
			waitForBarrier(t, reached, "preflight")
			if tc.deadline {
				select {
				case <-ctx.Done():
				case <-time.After(4 * time.Second):
					t.Fatal("context deadline did not expire at the preflight barrier")
				}
			} else {
				stop()
			}
			release()
			got := <-done
			require.ErrorIs(t, got.err, oi.ErrRelayNotSent)
			require.ErrorIs(t, got.err, tc.cancel)
			var notSent *oi.RelayNotSentError
			require.ErrorAs(t, got.err, &notSent)
			rows, err := h.f.store.ExistingRelayTurns(t.Context(), h.in.TenantID, h.f.origin, h.f.original)
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.Equal(t, "cancelled", rows[0].State)
			require.Empty(t, rows[0].QuestionID)
			require.Zero(t, rows[0].ConfirmedAt)
			require.Zero(t, h.flow.asks.Load())
			require.Zero(t, h.flow.replies.Load())
			var active, unknown, audits int64
			require.NoError(t, h.flow.a.db.Table("octo_relay_turns").
				Where("original_id = ? AND (state IN ? OR (state = ? AND question_id = ?))", h.f.original, []string{"asking", "waiting"}, "unknown", "").
				Count(&active).Error)
			require.NoError(t, h.flow.a.db.Model(&oi.RelayTurn{}).Where("original_id = ? AND state = ?", h.f.original, "unknown").Count(&unknown).Error)
			require.NoError(t, h.flow.a.db.Model(&types.AuditLog{}).
				Where("scope_type = ? AND action = ?", "octo_relay", "octo.relay.cancelled").Count(&audits).Error)
			require.Zero(t, active)
			require.Zero(t, unknown)
			require.EqualValues(t, 1, audits)
		})
	}
}

func TestDurableSinglePreflightControlBarrierCancelsWithoutNativeSend(t *testing.T) {
	t.Parallel()
	for _, choice := range []string{"answer", "stop"} {
		t.Run(choice, func(t *testing.T) {
			h := newDurableSingleHarness(t)
			h.flow.wantReply = "无法确认本题结论"
			reached, release := askingPreflightBarrier(t, h.flow)
			h.tick(t)
			waitForBarrier(t, reached, "asking preflight")
			h.persistControl(t, func(w *relayWindow) error {
				w.Choice = choice
				return nil
			})
			release()

			group := h.waitForRunState(t, "cancelled")
			require.Equal(t, "cancelled", group.StatusView().Tasks[0].Status)
			view := im.NewTeamProgressView([]types.ChannelCollaborationTask{{Status: "cancelled"}}, im.OctoTeamPolicy{})
			require.Equal(t, "已停止", view.Members[0].Stage)
			require.NoError(t, h.grant.waitSingle(h.ctx, h.slot, h.window))

			wantState := "finished"
			wantReplies := int32(0)
			if choice == "answer" {
				wantState, wantReplies = "delivered", 1
			}
			var inbox Inbox
			require.Eventually(t, func() bool {
				err := h.flow.a.db.Where("message_id = ?", h.f.original).First(&inbox).Error
				return err == nil && inbox.State == wantState
			}, 5*time.Second, 10*time.Millisecond)
			if choice == "answer" {
				require.Contains(t, inbox.Reply, "无法确认本题结论")
				require.EqualValues(t, 1, strings.Count(inbox.Reply, "无法确认本题结论"))
			} else {
				require.Empty(t, inbox.Reply)
			}
			require.Zero(t, h.flow.asks.Load(), "preflight control must block native send")
			require.Equal(t, wantReplies, h.flow.replies.Load())

			rows, err := h.f.store.ExistingRelayTurns(t.Context(), h.in.TenantID, h.f.origin, h.f.original)
			require.NoError(t, err)
			require.Len(t, rows, 1)
			require.Equal(t, "cancelled", rows[0].State)
			require.Empty(t, rows[0].QuestionID)
			require.Zero(t, rows[0].ConfirmedAt)
			var active, unknown, audits int64
			require.NoError(t, h.flow.a.db.Table("octo_relay_turns").
				Where("original_id = ? AND (state IN ? OR (state = ? AND question_id = ?))", h.f.original, []string{"asking", "waiting"}, "unknown", "").
				Count(&active).Error)
			require.NoError(t, h.flow.a.db.Model(&oi.RelayTurn{}).Where("original_id = ? AND state = ?", h.f.original, "unknown").Count(&unknown).Error)
			require.NoError(t, h.flow.a.db.Model(&types.AuditLog{}).
				Where("scope_type = ? AND action = ?", "octo_relay", "octo.relay.cancelled").Count(&audits).Error)
			require.Zero(t, active)
			require.Zero(t, unknown)
			require.EqualValues(t, 1, audits)
		})
	}
}

func TestRelayMemberExecutorPreservesReadyTurnOnSynthesisFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		state      string
		err        error
		wantCancel bool
	}{
		{"ready_synthesis_failed", "ready", oi.NewRelayNotSentCause(oi.ErrSynthesisFailed), false},
		{"ready_wrapped_denied_not_sent", "ready", oi.NewRelayNotSentCause(oi.ErrRelayDenied), false},
		{"ready_deadline", "ready", context.DeadlineExceeded, false},
		{"ready_canceled", "ready", context.Canceled, false},
		{"ready_real_revocation", "ready", oi.ErrRelayRevoked, true},
		{"ready_bare_denied", "ready", oi.ErrRelayDenied, true},
		{"waiting_deadline", "waiting", context.DeadlineExceeded, true},
		{"waiting_revoked", "waiting", oi.ErrRelayRevoked, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.wantCancel, shouldCancelRelayTurnState(tc.state, tc.err))
		})
	}
}

func TestProductBotExecutorSharesAuthCacheWithLiveGuard(t *testing.T) {
	t.Parallel()
	flow := newRelayFlow(t)
	path := flow.activate(t, "Example", "expert_bot")
	in := flow.question(t, "42", "alice", "Example 如何配置")
	ctx := types.WithChannelCollaboration(t.Context(), &types.ChannelCollaboration{
		TenantID: in.TenantID, Platform: string(Platform), ChannelID: in.ChannelID,
		SenderID: in.Message.UserID, ChatID: in.Message.ChatID, ThreadID: in.Message.ThreadID,
		SessionID: in.SessionID, ScopeID: in.ScopeID, AccountID: in.AccountID, Reauthorize: in.Recheck,
	})
	var rechecks, guardCalls atomic.Int32
	var guardErr atomic.Value
	rawRecheck := in.Recheck
	in.Recheck = func(c context.Context) error {
		rechecks.Add(1)
		return rawRecheck(c)
	}
	s := oi.NewStore(flow.a.db)
	target, err := s.Relay(nil).Target(ctx, in.TenantID, path[len("/targets/"):])
	require.NoError(t, err)
	_, strategy, err := s.ExpertRestrictions(ctx, in.TenantID, in.AgentID, in.ScopeID)
	require.NoError(t, err)
	cache := newTurnAuthCache()
	o := oi.RelayOrigin{ChannelID: in.ChannelID, ScopeID: in.ScopeID, SessionID: in.SessionID, UserID: in.Message.UserID, Generation: 1}
	base := &relayChannel{
		relaySource: &relaySource{source: flow.a, channel: in.Channel, msg: in.Message, scope: in.Scope, origin: o, original: in.Message.MessageID, authCache: cache},
		in:          in, claims: relayClaims{flow.a.db}, store: s, strategy: strategy,
		candidates: map[string]oi.RelayTarget{target.ID: target}, selected: []oi.RelayTarget{target},
	}
	member := *base
	member.recheckGuard = func(context.Context) error {
		guardCalls.Add(1)
		if v := guardErr.Load(); v != nil {
			return v.(error)
		}
		return nil
	}
	rt := collaboration.New(collaboration.NewStore(flow.a.db), nil)
	ex := NewOctoProductBotExecutor(rt)
	slot := productSlot{
		scope:  collaboration.Scope{TenantID: in.TenantID, UserID: "imc:test", SessionID: in.SessionID, ID: "g-cache"},
		target: collaboration.MemberRef{Kind: collaboration.MemberOctoProduct, Ref: target.ID, Version: target.Revision},
	}
	w := collaboration.Work{
		Scope:  slot.scope,
		Member: collaboration.Member{ID: "m1", Target: slot.target, ConfigJSON: "digest"},
		Run: collaboration.Run{
			ID: "r1", Attempt: 1, Query: "digest",
			Remote: &collaboration.ExecutionHandle{RequestID: "req1", MemberID: "m1", RunID: "r1", Attempt: 1, Deadline: time.Now().Add(time.Minute)},
		},
	}
	ex.grants.Store(slot, &productGrant{f: &member, digest: "digest", deadline: time.Now().Add(time.Minute)})
	// Repeated Capabilities checks must reuse authCache (1 raw Recheck) while
	// running recheckGuard live on every invocation without singleflight deadlock.
	require.NoError(t, ex.Capabilities(ctx, w))
	require.NoError(t, ex.Capabilities(ctx, w))
	require.EqualValues(t, 1, rechecks.Load())
	require.EqualValues(t, 2, guardCalls.Load())
	// Live guard failure must immediately deny even with warm authCache.
	guardErr.Store(collaboration.ErrScope)
	require.ErrorIs(t, ex.Capabilities(ctx, w), collaboration.ErrScope)
	require.EqualValues(t, 3, guardCalls.Load())
	// Detached context with cached entry must still evaluate live guard.
	detached := context.WithoutCancel(ctx)
	require.ErrorIs(t, ex.Capabilities(detached, w), collaboration.ErrScope)
	require.EqualValues(t, 4, guardCalls.Load())
}
