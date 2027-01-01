package octo

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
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
	t.Parallel()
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
	in.Fixed = &im.FixedProductPlan{Parent: b, Team: im.OctoTeamTemplate{ID: "team", Revision: 1, LeadAgentID: "agent", FixedTeam: &im.OctoFixedTeam{Seats: []im.OctoTeamSeat{{Kind: im.OctoTeamProduct, Name: "product", Ref: id, Revision: target.Revision}}}}, Grants: map[string]collaboration.FixedProductGrant{}}
	in.Model = nil
	res, err := f.a.DiscoverCapabilities(ctx, in.toDiscoverRequest())
	require.NoError(t, err)
	cards := res.Capabilities
	require.Empty(t, in.Fixed.Grants)
	require.Zero(t, f.asks.Load())
	fixedQuestions := []string{"Example 如何配置", "Sample 如何使用"}
	for i, card := range cards {
		in.Assignments = append(in.Assignments, im.ProductAssignment{Target: card.Target, Question: fixedQuestions[i]})
	}
	handled, err := f.a.DispatchFixedSeat(ctx, in.toFixedSeatRequest())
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
			require.EqualValues(t, 1, f.asks.Load())
			require.NotNil(t, grant.Followup)
			_, _, err = grant.Followup(ctx, *r.Remote, "Example 如何配置")
			require.ErrorIs(t, err, collaboration.ErrScope)
			ticket, finish, err := grant.Followup(ctx, *r.Remote, "还有哪些选项")
			require.NoError(t, err)
			require.NotEqual(t, grant.Ticket, ticket)
			finish(false)
			ticket, finish, err = grant.Followup(ctx, *r.Remote, "还有哪些选项")
			require.NoError(t, err)
			key := "fixed:followup:" + r.ID
			run, err := rt.Send(decision, b.Scope, key, "product", ticket, r.ID, true)
			finish(err == nil)
			require.NoError(t, err)
			again, err := rt.Send(decision, b.Scope, key, "product", ticket, r.ID, true)
			require.NoError(t, err)
			require.Equal(t, run, again)
			for {
				current, err := rt.Store.Read(ctx, b.Scope)
				require.NoError(t, err)
				m := current.Members[0]
				require.Equal(t, grant.Ticket, m.ConfigJSON)
				require.Len(t, m.Runs, 2)
				next := m.Runs[1]
				require.Equal(t, ticket, next.Query)
				if next.State == "succeeded" {
					require.NotNil(t, next.Remote)
					require.Equal(t, r.Remote.TurnID, next.Remote.TurnID)
					require.Equal(t, "600", next.Remote.Receipt)
					require.Greater(t, next.Remote.Cursor, r.Remote.Cursor)
					answer, err = grant.Read(ctx, *next.Remote)
					require.NoError(t, err)
					require.Equal(t, "补充说明", answer)
					_, _, err = grant.Followup(ctx, *next.Remote, "还有哪些选项")
					require.ErrorIs(t, err, collaboration.ErrConflict)
					break
				}
				require.Contains(t, []string{"queued", "running", "waiting"}, next.State)
				_, err = b.Wait(ctx, current.NextSequence, time.Second)
				require.NoError(t, err)
			}
			grant.Close()
			_, _, err = grant.Followup(ctx, *r.Remote, "撤销后不能再次补问")
			require.ErrorIs(t, err, collaboration.ErrScope)
			_, err = grant.Read(ctx, *r.Remote)
			require.ErrorIs(t, err, collaboration.ErrScope)
			break
		}
		require.Contains(t, []string{"queued", "running", "waiting"}, r.State)
		_, err = b.Wait(ctx, g.NextSequence, time.Second)
		require.NoError(t, err)
	}
	require.EqualValues(t, 2, f.asks.Load())
	require.EqualValues(t, 1, f.creates.Load())
	require.Zero(t, f.replies.Load())
}

func TestFixedTeamOnlyAdmitsApprovedProductRevisions(t *testing.T) {
	t.Parallel()
	p := im.FixedProductPlan{Team: im.OctoTeamTemplate{FixedTeam: &im.OctoFixedTeam{Seats: []im.OctoTeamSeat{
		{Kind: im.OctoTeamProduct, Ref: "current", Revision: 1},
		{Kind: im.OctoTeamProduct, Ref: "changed", Revision: 2},
		{Kind: im.OctoTeamProduct, Ref: "disabled", Revision: 1},
		{Kind: im.OctoTeamProduct, Ref: "alias", Revision: 1},
		{Kind: im.OctoTeamLocal, Ref: "internal", Revision: 1},
	}}}}
	candidates := map[string]im.OctoRelayTarget{}
	for _, id := range []string{"current", "changed", "disabled", "internal", "unknown"} {
		candidates[id] = im.OctoRelayTarget{ID: id, Enabled: id != "disabled", Revision: 1}
	}
	candidates["alias"] = candidates["unknown"]
	p.Filter(candidates)
	require.Len(t, candidates, 1)
	require.Equal(t, "current", candidates["current"].ID)
}

func TestFixedTeamLocalAndTwoProducts(t *testing.T) {
	t.Parallel()
	t.Run("rollback", func(t *testing.T) { runMixedTeam(t, false) })
	t.Run("partial_files", func(t *testing.T) { runMixedTeam(t, true) })
}

func runMixedTeam(t *testing.T, withFiles bool) {
	dir := t.TempDir()
	f := newRelayFlowDisk(t)
	rt := collaboration.New(collaboration.NewStore(f.a.db), func(_ context.Context, w collaboration.Work) (collaboration.Result, error) {
		if w.Member.Name != "local" || w.Run.Query != "local question" {
			return collaboration.Result{}, collaboration.ErrScope
		}
		result := collaboration.Result{Answer: "local result", MessageID: w.Run.ID}
		if withFiles {
			for _, name := range []string{"evidence.txt", "summary.txt"} {
				body := []byte("synthetic " + name + " " + w.Run.ID)
				if err := os.WriteFile(filepath.Join(dir, name), body, 0o600); err != nil {
					return collaboration.Result{}, err
				}
				hash := fmt.Sprintf("%x", sha256.Sum256(body))
				result.Artifacts = append(result.Artifacts, types.MessageArtifact{FileName: name, ContentHash: hash, FileSize: int64(len(body)), URL: "resource://" + hash[:22]})
			}
		}
		return result, nil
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
	b, err := rt.AcquireLocalParent(ctx, collaboration.Scope{TenantID: 1, UserID: "alice", SessionID: in.SessionID, ID: teamCardTaskID})
	require.NoError(t, err)
	defer b.End(false)
	ctx, stop := b.Start(ctx)
	defer stop()

	seats := map[string]collaboration.FixedSeat{"local": {Target: collaboration.MemberRef{Kind: collaboration.MemberLocal, Ref: "internal", Version: 1}}}
	team := &im.OctoFixedTeam{Seats: []im.OctoTeamSeat{{Kind: im.OctoTeamLocal, Name: "local", Ref: "internal", Revision: 1}}}
	members := []types.CollaborationMember{{Name: "local", AgentID: "internal"}}
	for i, name := range []string{"first", "second"} {
		target, e := oi.NewStore(f.a.db).Relay(nil).Target(ctx, 1, ids[i])
		require.NoError(t, e)
		ref := collaboration.MemberRef{Kind: collaboration.MemberOctoProduct, Ref: target.ID, Version: target.Revision}
		seats[name] = collaboration.FixedSeat{Target: ref}
		team.Seats = append(team.Seats, im.OctoTeamSeat{Kind: im.OctoTeamProduct, Name: name, Ref: ref.Ref, Revision: ref.Version})
		members = append(members, types.CollaborationMember{Name: name})
	}
	require.NoError(t, rt.ConfigureLocal(ctx, b.Scope, b.ParentOwner, &types.CollaborationConfig{Mode: types.CollaborationModeAuto, Members: members}))
	require.NoError(t, b.BindFixedTeam(ctx, collaboration.FixedTeamPlan{ID: "team", Revision: 1, Entry: "agent", Seats: seats}))
	in.Fixed = &im.FixedProductPlan{Parent: b, Team: im.OctoTeamTemplate{ID: "team", Revision: 1, LeadAgentID: "agent", FixedTeam: team}, Grants: map[string]collaboration.FixedProductGrant{}}
	in.Model = nil
	res, err := f.a.DiscoverCapabilities(ctx, in.toDiscoverRequest())
	require.NoError(t, err)
	cards := res.Capabilities
	require.Empty(t, in.Fixed.Grants)
	require.Zero(t, f.asks.Load())
	fixedQuestions := []string{"Example 如何配置", "Sample 如何使用"}
	for i, card := range cards {
		in.Assignments = append(in.Assignments, im.ProductAssignment{Target: card.Target, Question: fixedQuestions[i]})
	}
	handled, err := f.a.DispatchFixedSeat(ctx, in.toFixedSeatRequest())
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
	if withFiles {
		g, e := rt.Store.Read(ctx, b.Scope)
		require.NoError(t, e)
		done, e := rt.Finish(b.Context(ctx), b.Scope, g.NextSequence)
		require.NoError(t, e)
		require.True(t, done)
		verifyMixedReceipts(ctx, t, f, b.Scope, dir)
		require.EqualValues(t, 2, f.asks.Load())
		require.Zero(t, f.replies.Load())
		return
	}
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

// Exercise the real three-member run and persistent delivery ledger. Only
// the two outbound attachment outcomes are injected, never an employee send.
func verifyMixedReceipts(ctx context.Context, t *testing.T, f *relayFlow, scope collaboration.Scope, dir string) {
	t.Helper()
	store := collaboration.NewStore(f.a.db)
	read := func() *collaboration.Group {
		g, err := store.Read(ctx, scope)
		require.NoError(t, err)
		return g
	}
	g := read()
	plan := g.ReviewGoals(nil)
	require.False(t, plan.Complete)
	require.Len(t, plan.Items, 3)
	var refs []collaboration.GoalReceipt
	for _, item := range plan.Items {
		refs = append(refs, item.Requirements...)
	}
	require.Len(t, refs, 2)
	require.NotEqual(t, refs[0].Digest, refs[1].Digest)
	names := []string{"evidence.txt", "summary.txt"}
	for i := range refs {
		data, err := os.ReadFile(filepath.Join(dir, names[i]))
		require.NoError(t, err)
		require.Equal(t, refs[i].Digest, fmt.Sprintf("%x", sha256.Sum256(data)))
		require.NoError(t, store.ClaimDelivery(ctx, scope, g.PlanRevision, refs[i]))
		refs[i].State = []string{"sent", "failed"}[i]
		require.NoError(t, store.CommitDelivery(ctx, scope, g.PlanRevision, refs[i], false))
	}
	// Reopen the database after the partial outcome. Reconciliation cannot
	// replace bytes, repeat the first file or append another research run.
	var db struct{ File string }
	require.NoError(t, f.a.db.Raw("PRAGMA database_list").Scan(&db).Error)
	require.NotEmpty(t, db.File)
	restored := openNativeClaims(t, db.File).db
	store = collaboration.NewStore(restored)
	partial := read()
	require.False(t, partial.ReviewGoals(nil).Complete)
	require.Equal(t, refs, partial.DeliveryReceipts())
	card, terminal := mixedReceiptCard(t, partial)
	require.ErrorIs(t, store.ClaimDelivery(ctx, scope, g.PlanRevision, refs[0]), collaboration.ErrConflict)
	second := refs[1]
	second.State = "sent"
	wrong := second
	wrong.Digest = refs[0].Digest
	require.ErrorIs(t, store.CommitDelivery(ctx, scope, g.PlanRevision, wrong, true), collaboration.ErrConflict)
	body, err := os.ReadFile(filepath.Join(dir, names[1]))
	require.NoError(t, err)
	require.Equal(t, second.Digest, fmt.Sprintf("%x", sha256.Sum256(body)))
	require.NoError(t, store.CommitDelivery(ctx, scope, g.PlanRevision, second, true))
	require.NoError(t, store.CommitDelivery(ctx, scope, g.PlanRevision, second, true))
	final := read()
	require.True(t, final.ReviewGoals(nil).Complete)
	require.Equal(t, []collaboration.GoalReceipt{refs[0], second}, final.DeliveryReceipts())
	require.Equal(t, g.Members, final.Members)
	require.Equal(t, g.NextSequence, final.NextSequence)
	for range 2 {
		card.adapter.ReconcileTeamFiles(ctx, card.msg, card.msg.MessageID, scope.ID, len(final.DeliveryReceipts()), final.ReviewGoals(nil).Complete)
	}
	updated := teamCardRead(t, card.edits)
	require.Equal(t, terminal.MessageID, updated.MessageID)
	require.Greater(t, updated.Sequence, terminal.Sequence)
	require.Contains(t, updated.ContentEdit, "平台已确认 2 份")
	require.NotContains(t, updated.ContentEdit, "未发出")
	require.Empty(t, card.sends)
	require.Empty(t, card.edits)
}

// The simulated card channel is separate from the product channels. Feed
// it only the public counts from the reopened group, never product bodies.
func mixedReceiptCard(t *testing.T, g *collaboration.Group) (*teamCardFixture, teamCardFrame) {
	t.Helper()
	ctx := t.Context()
	fixture := newTeamCardFixture(t, supportedProgressProfile)
	claimed, err := fixture.adapter.ClaimTeamTurn(ctx, fixture.msg, g.Scope.ID)
	require.NoError(t, err)
	require.True(t, claimed)
	card := fixture.start(t)
	teamCardRead(t, fixture.sends)
	require.Eventually(t, card.TeamProgressVisible, 2*time.Second, 10*time.Millisecond)
	status := types.ChannelCollaborationStatus{GroupID: g.Scope.ID, Revision: 1}
	review := g.ReviewGoals(nil)
	var files im.OutputProgress
	for _, item := range review.Items {
		status.Tasks = append(status.Tasks, types.ChannelCollaborationTask{Started: true, Status: item.State})
		for _, file := range item.Requirements {
			files.Saved++
			switch file.State {
			case "sent":
				files.Sent++
			case "failed":
				files.Failed++
			}
		}
	}
	card.ReportTeamProgress(g.Scope.ID, status)
	card.ReportOutput(files)
	card.ReportGoalReview(!review.Complete)
	card.ReportTeamResult(0, files.Sent)
	require.NoError(t, fixture.adapter.SendReply(ctx, fixture.msg, &im.ReplyMessage{Content: "部分交付", IsFinal: true}))
	teamCardRead(t, fixture.sends)
	card.Finish(im.ProcessingCompleted)
	awaitTeamCardDone(t, card)
	for {
		frame := teamCardRead(t, fixture.edits)
		if !frame.Transient && strings.Contains(frame.ContentEdit, "已完成") {
			require.Contains(t, frame.ContentEdit, "未发出")
			return fixture, frame
		}
	}
}
