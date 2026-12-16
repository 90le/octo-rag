package octo

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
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
	f := newRelayFlow(t)
	rt := registerTestProductExecutor(t, f)
	f.activate(t, "Example", "expert_bot")
	for _, in := range []struct{ id, user, text string }{
		{"40", "alice", "只查本地 Example 如何配置"},
		{"41", "bob", "Example 如何配置"},
	} {
		handled, err := f.run(t, f.question(t, in.id, in.user, in.text))
		require.NoError(t, err)
		require.False(t, handled)
	}
	var count int64
	require.NoError(t, f.a.db.Model(&collaboration.Record{}).Count(&count).Error)
	require.Zero(t, count)
	in := f.question(t, "42", "alice", "Example 如何配置")
	// Use a neutral session key. The fixture's default includes the user name.
	in.SessionID = "synthetic-session"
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
	require.Contains(t, inboxRow(t, f.a, in.Message.MessageID).Reply, "参考设置说明")
	require.Error(t, rt.ResolveRemote(t.Context(), scope, *run.Remote, collaboration.Result{Answer: "late"}))
	handled, err = f.run(t, in)
	require.True(t, handled)
	require.Error(t, err)
	require.EqualValues(t, 1, f.creates.Load())
	require.EqualValues(t, 1, f.asks.Load())
	require.EqualValues(t, 1, f.replies.Load())
}

func TestOctoProductBotExecutorLostReceiptNoReplay(t *testing.T) {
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
	handled, err := flow.run(t, in)
	require.NoError(t, err)
	require.True(t, handled)
	group, err := replacement.Store.Read(ctx, slot.scope)
	require.NoError(t, err)
	require.Equal(t, "completed", group.Status)
	require.False(t, group.Rebinding)
	require.Len(t, group.Members, 1)
	require.Equal(t, 1, group.Members[0].Runs[0].Attempt)
	require.EqualValues(t, 1, flow.creates.Load())
	require.EqualValues(t, 1, flow.asks.Load())
	require.EqualValues(t, 1, flow.replies.Load())
}
