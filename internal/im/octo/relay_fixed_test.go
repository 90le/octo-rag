package octo

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/im"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestFixedTeamProductTicketOnlyDispatchesOnce(t *testing.T) {
	f := newRelayFlow(t)
	rt := registerTestProductExecutor(t, f)
	id := strings.TrimPrefix(f.activate(t, "Example", "expert_bot"), "/targets/")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	target, err := oi.NewStore(f.a.db).Relay(nil).Target(ctx, 1, id)
	require.NoError(t, err)
	in := f.question(t, "42", "alice", "Example 如何配置")
	in.SessionID = "synthetic-session"
	ctx = types.WithChannelCollaboration(ctx, &types.ChannelCollaboration{
		TenantID: in.TenantID, Platform: "octo", ChannelID: in.ChannelID, SenderID: in.Message.UserID, ChatID: in.Message.ChatID, ThreadID: in.Message.ThreadID,
		SessionID: in.SessionID, ScopeID: in.ScopeID, AccountID: in.AccountID, Reauthorize: in.Recheck, Progress: func(types.ChannelCollaborationStatus) {},
	})
	b, err := rt.AcquireLocalParent(ctx, collaboration.Scope{TenantID: 1, UserID: "alice", SessionID: in.SessionID, ID: "fixed-42"})
	require.NoError(t, err)
	defer b.End(false)
	ctx, stop := b.Start(ctx)
	defer stop()
	ref := collaboration.MemberRef{Kind: collaboration.MemberOctoProduct, Ref: id, Version: target.Revision}
	cfg := &types.CollaborationConfig{Mode: types.CollaborationModeAuto, Members: []types.CollaborationMember{{Name: "product"}}}
	require.NoError(t, rt.ConfigureLocal(ctx, b.Scope, b.ParentOwner, cfg))
	require.NoError(t, b.BindFixedTeam(ctx, collaboration.FixedTeamPlan{ID: "team", Revision: 1, Entry: "agent", Seats: map[string]collaboration.FixedSeat{"product": {Target: ref}}}))
	in.Fixed = &im.FixedProductPlan{Parent: b, Team: oi.TeamTemplate{ID: "team", Revision: 1, LeadAgentID: "agent", FixedTeam: &oi.FixedTeam{Seats: []oi.TeamSeat{{Kind: oi.TeamProduct, Name: "product", Ref: id, Revision: target.Revision}}}}, Grants: map[string]collaboration.FixedProductGrant{}}
	in.Model = nil
	var cards []im.ProductCapability
	in.Discover = func(list []im.ProductCapability) { cards = list }
	handled, err := f.a.RunProductRelay(ctx, in)
	require.NoError(t, err)
	require.False(t, handled)
	require.Empty(t, in.Fixed.Grants)
	require.Zero(t, f.asks.Load())
	in.Discover = nil
	fixedQuestions := []string{"Example 如何配置", "Sample 如何使用"}
	for i, card := range cards {
		in.Assignments = append(in.Assignments, im.ProductAssignment{Target: card.Target, Question: fixedQuestions[i]})
	}
	handled, err = f.a.RunProductRelay(ctx, in)
	require.NoError(t, err)
	require.True(t, handled)
	require.Zero(t, f.asks.Load())
	grant := in.Fixed.Grants["product"]
	require.NotEmpty(t, grant.Ticket)
	defer grant.Close()
	require.NoError(t, grant.Check(ctx))
	requests := []collaboration.SpawnRequest{{Key: "fixed:product", Name: "product", Target: ref, Query: grant.Ticket, Config: grant.Ticket}}
	decision := b.FixedContext(ctx, collaboration.FixedDecision{Actor: "agent"})
	ids, err := rt.SpawnBatch(decision, b.Scope, requests)
	require.NoError(t, err)
	replay, err := rt.SpawnBatch(decision, b.Scope, requests)
	require.NoError(t, err)
	require.Equal(t, ids, replay)
	for {
		g, err := rt.Store.Read(ctx, b.Scope)
		require.NoError(t, err)
		r := g.Members[0].Runs[0]
		if r.State == "succeeded" {
			require.NotNil(t, r.Remote)
			answer, err := grant.Read(ctx, *r.Remote)
			require.NoError(t, err)
			require.Contains(t, answer, "参考设置说明")
			grant.Close()
			_, err = grant.Read(ctx, *r.Remote)
			require.ErrorIs(t, err, collaboration.ErrScope)
			break
		}
		require.Contains(t, []string{"queued", "running", "waiting"}, r.State)
		_, err = b.Wait(ctx, g.NextSequence, time.Second)
		require.NoError(t, err)
	}
	require.EqualValues(t, 1, f.asks.Load())
	require.Zero(t, f.replies.Load())
}

func TestFixedTeamOnlyAdmitsApprovedProductRevisions(t *testing.T) {
	p := im.FixedProductPlan{Team: oi.TeamTemplate{FixedTeam: &oi.FixedTeam{Seats: []oi.TeamSeat{
		{Kind: oi.TeamProduct, Ref: "current", Revision: 1},
		{Kind: oi.TeamProduct, Ref: "changed", Revision: 2},
		{Kind: oi.TeamProduct, Ref: "disabled", Revision: 1},
		{Kind: oi.TeamProduct, Ref: "alias", Revision: 1},
		{Kind: oi.TeamLocal, Ref: "internal", Revision: 1},
	}}}}
	candidates := map[string]oi.RelayTarget{}
	for _, id := range []string{"current", "changed", "disabled", "internal", "unknown"} {
		candidates[id] = oi.RelayTarget{ID: id, Enabled: id != "disabled", Revision: 1}
	}
	candidates["alias"] = candidates["unknown"]
	p.Filter(candidates)
	require.Len(t, candidates, 1)
	require.Equal(t, "current", candidates["current"].ID)
}

func TestFixedTeamLocalAndTwoProducts(t *testing.T) {
	f := newRelayFlow(t)
	rt := collaboration.New(collaboration.NewStore(f.a.db), func(_ context.Context, w collaboration.Work) (collaboration.Result, error) {
		if w.Member.Name != "local" || w.Run.Query != "local question" {
			return collaboration.Result{}, collaboration.ErrScope
		}
		return collaboration.Result{Answer: "local result"}, nil
	})
	rt.Poll = 25 * time.Millisecond
	f.a.productExecutor = NewOctoProductBotExecutor(rt)
	require.NoError(t, rt.RegisterExecutor(f.a.productExecutor))
	rt.Start(t.Context())
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		require.NoError(t, rt.Stop(stopCtx))
	})
	ids := []string{strings.TrimPrefix(f.activate(t, "Example", "expert_bot"), "/targets/"), strings.TrimPrefix(f.activate(t, "Sample", "second_bot"), "/targets/")}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	in := f.question(t, "42", "alice", "Example 如何配置；Sample 如何使用")
	in.SessionID = "synthetic-session"
	ctx = types.WithChannelCollaboration(ctx, &types.ChannelCollaboration{
		TenantID: in.TenantID, Platform: "octo", ChannelID: in.ChannelID, SenderID: in.Message.UserID, ChatID: in.Message.ChatID, ThreadID: in.Message.ThreadID,
		SessionID: in.SessionID, ScopeID: in.ScopeID, AccountID: in.AccountID, Reauthorize: in.Recheck, Progress: func(types.ChannelCollaborationStatus) {},
	})
	b, err := rt.AcquireLocalParent(ctx, collaboration.Scope{TenantID: 1, UserID: "alice", SessionID: in.SessionID, ID: "fixed-42"})
	require.NoError(t, err)
	defer b.End(false)
	ctx, stop := b.Start(ctx)
	defer stop()

	seats := map[string]collaboration.FixedSeat{"local": {Target: collaboration.MemberRef{Kind: collaboration.MemberLocal, Ref: "internal", Version: 1}}}
	team := &oi.FixedTeam{Seats: []oi.TeamSeat{{Kind: oi.TeamLocal, Name: "local", Ref: "internal", Revision: 1}}}
	members := []types.CollaborationMember{{Name: "local", AgentID: "internal"}}
	for i, name := range []string{"first", "second"} {
		target, e := oi.NewStore(f.a.db).Relay(nil).Target(ctx, 1, ids[i])
		require.NoError(t, e)
		ref := collaboration.MemberRef{Kind: collaboration.MemberOctoProduct, Ref: target.ID, Version: target.Revision}
		seats[name] = collaboration.FixedSeat{Target: ref}
		team.Seats = append(team.Seats, oi.TeamSeat{Kind: oi.TeamProduct, Name: name, Ref: ref.Ref, Revision: ref.Version})
		members = append(members, types.CollaborationMember{Name: name})
	}
	require.NoError(t, rt.ConfigureLocal(ctx, b.Scope, b.ParentOwner, &types.CollaborationConfig{Mode: types.CollaborationModeAuto, Members: members}))
	require.NoError(t, b.BindFixedTeam(ctx, collaboration.FixedTeamPlan{ID: "team", Revision: 1, Entry: "agent", Seats: seats}))
	in.Fixed = &im.FixedProductPlan{Parent: b, Team: oi.TeamTemplate{ID: "team", Revision: 1, LeadAgentID: "agent", FixedTeam: team}, Grants: map[string]collaboration.FixedProductGrant{}}
	in.Model = nil
	var cards []im.ProductCapability
	in.Discover = func(list []im.ProductCapability) { cards = list }
	handled, err := f.a.RunProductRelay(ctx, in)
	require.NoError(t, err)
	require.False(t, handled)
	require.Empty(t, in.Fixed.Grants)
	require.Zero(t, f.asks.Load())
	in.Discover = nil
	fixedQuestions := []string{"Example 如何配置", "Sample 如何使用"}
	for i, card := range cards {
		in.Assignments = append(in.Assignments, im.ProductAssignment{Target: card.Target, Question: fixedQuestions[i]})
	}
	handled, err = f.a.RunProductRelay(ctx, in)
	require.NoError(t, err)
	require.True(t, handled)
	require.Len(t, in.Fixed.Grants, 2)
	require.Zero(t, f.asks.Load())
	requests := []collaboration.SpawnRequest{{Name: "local", Key: "fixed:local", AgentID: "internal", Target: seats["local"].Target, Query: "local question", Config: "local"}}
	for _, name := range []string{"first", "second"} {
		grant := in.Fixed.Grants[name]
		defer grant.Close()
		requests = append(requests, collaboration.SpawnRequest{Name: name, Key: "fixed:" + name, Target: seats[name].Target, Config: grant.Ticket, Query: grant.Ticket})
	}
	decision := b.FixedContext(ctx, collaboration.FixedDecision{Actor: "agent"})
	results, err := rt.SpawnBatch(decision, b.Scope, requests)
	require.NoError(t, err)
	require.Len(t, results, 3)
	for {
		g, e := rt.Store.Read(ctx, b.Scope)
		require.NoError(t, e)
		completed := 0
		for _, m := range g.Members {
			run := m.Runs[0]
			if run.State != "succeeded" {
				require.Contains(t, []string{"queued", "running", "waiting"}, run.State, m.Name)
				continue
			}
			completed++
			if m.Name == "local" {
				require.Nil(t, run.Remote)
				continue
			}
			require.NotNil(t, run.Remote)
			answer, e := in.Fixed.Grants[m.Name].Read(ctx, *run.Remote)
			require.NoError(t, e)
			require.Contains(t, answer, map[string]string{"first": "参考设置说明", "second": "第二份资料"}[m.Name])
		}
		if completed == 3 {
			break
		}
		_, e = b.Wait(ctx, g.NextSequence, time.Second)
		require.NoError(t, e)
	}
	repeat, err := rt.SpawnBatch(decision, b.Scope, requests)
	require.NoError(t, err)
	require.Equal(t, results, repeat)
	require.EqualValues(t, 2, f.asks.Load())
	require.Zero(t, f.replies.Load())
	// A rollback can only drain the original plan. Reopening the store must
	// not hand these receipts to an unbound legacy caller or republish a
	// withdrawn answer. The other product retains its own evidence.
	restored := collaboration.NewStore(f.a.db)
	before, err := restored.Read(ctx, b.Scope)
	require.NoError(t, err)
	require.NotNil(t, before.FixedTeam)
	require.Len(t, before.Members, 3)
	_, err = rt.SpawnBatch(b.Context(ctx), b.Scope, requests)
	require.ErrorIs(t, err, collaboration.ErrConflict)
	f.adminRequest(t, "POST", "/targets/"+ids[0]+"/pause", gin.H{"revision": seats["first"].Target.Version})
	after, err := restored.Read(ctx, b.Scope)
	require.NoError(t, err)
	require.Equal(t, before.Requests, after.Requests)
	for _, m := range after.Members {
		if m.Name == "local" {
			continue
		}
		handle := m.Runs[0].Remote
		require.NotNil(t, handle)
		answer, err := in.Fixed.Grants[m.Name].Read(ctx, *handle)
		if m.Name == "first" {
			require.Error(t, err)
			require.Empty(t, answer)
		} else {
			require.NoError(t, err)
			require.Contains(t, answer, "第二份资料")
		}
	}
	require.EqualValues(t, 2, f.asks.Load())
	require.Zero(t, f.replies.Load())
}
