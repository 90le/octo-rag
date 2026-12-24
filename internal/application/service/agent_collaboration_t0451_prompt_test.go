package service

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/approval"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/hitl"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// TestT0451InvalidatedWaitingPromptReconcilesAfterSessionRotation revises a
// waiting run that owns a real broker prompt and stale owner lease, immediately
// reopens the same member with a rotated child session, then rebuilds the
// Runtime and verifies exact prompt cancellation and subsequent scheduling.
func TestT0451InvalidatedWaitingPromptReconcilesAfterSessionRotation(t *testing.T) {
	s, _, _, ctx := collaborationService(t)
	streams := &childTestStreams{}
	broker := hitl.NewBroker(nil, nil)
	gate := approval.NewGate(nil, nil, broker)
	s.BindRecovery(broker, gate, streams)
	var revisedAnswer atomic.Bool
	ownerCh := make(chan string, 1)
	s.Bind(&collaborationSessions{run: func(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
		if revisedAnswer.Load() {
			return bus.Emit(ctx, event.Event{
				Type: event.EventAgentComplete, SessionID: req.Session.ID,
				Data: event.AgentCompleteData{MessageID: req.AssistantMessageID, FinalAnswer: "revised answer"},
			})
		}
		snapshot, _ := json.Marshal(agent.RunSnapshot{Version: agent.RunSnapshotVersion})
		decision, err := gate.RequestBuiltinApproval(ctx, approval.PendingRequest{
			TenantID: 7, UserID: "web_user:u", SessionID: req.Session.ID,
			AssistantMessageID: req.AssistantMessageID, ToolCallID: "write",
			RegisteredToolName: "write", Args: json.RawMessage(`{}`),
			Snapshot: snapshot, SnapshotVersion: agent.RunSnapshotVersion, EventBus: bus,
		})
		if err != nil {
			return err
		}
		if decision.Suspended != nil {
			g, err := s.Runtime.Store.Read(ctx, collaboration.Scope{
				TenantID: 7, UserID: "u", SessionID: "parent", ID: "parent-message",
			})
			if err != nil {
				return err
			}
			if len(g.Members) != 1 || len(g.Members[0].Runs) != 1 || g.Members[0].Runs[0].Owner == "" {
				return collaboration.ErrConflict
			}
			ownerCh <- g.Members[0].Runs[0].Owner
			return bus.Emit(ctx, event.Event{
				Type: event.EventAgentComplete, SessionID: req.Session.ID,
				Data: event.AgentCompleteData{MessageID: req.AssistantMessageID, Suspended: decision.Suspended},
			})
		}
		return nil
	}})
	scope := collaboration.Scope{TenantID: 7, UserID: "u", SessionID: "parent", ID: "parent-message"}
	require.NoError(t, s.Runtime.Store.Ensure(ctx, scope))
	config, err := s.resolve(ctx, "a", types.AssistantAccessReadOnly)
	require.NoError(t, err)
	_, err = s.Runtime.Spawn(ctx, scope, "spawn", "writer", "a", config, "write with approval")
	require.NoError(t, err)
	startCollaborationTestRuntime(ctx, t, s.Runtime)
	require.Eventually(t, func() bool {
		g, err := s.Runtime.Store.Read(ctx, scope)
		return err == nil && len(g.Members) == 1 && len(g.Members[0].Runs) == 1 &&
			g.Members[0].Runs[0].State == "waiting" && g.Members[0].Runs[0].PromptID != ""
	}, 3*time.Second, 5*time.Millisecond)
	stopCollaborationTestRuntime(t, s.Runtime)

	before, err := s.Runtime.Store.Read(ctx, scope)
	require.NoError(t, err)
	member := before.Members[0]
	oldRun := member.Runs[0]
	oldSession := member.SessionID
	promptID := oldRun.PromptID
	require.NotEmpty(t, oldSession)
	require.NotEmpty(t, promptID)
	require.NotEmpty(t, oldRun.MessageID)
	realOwner := <-ownerCh
	require.NotEmpty(t, realOwner, "the waiting prompt must retain the owner token issued to its worker")
	// Persist the real prompt and worker owner together with a live legacy
	// lease, matching records written across the running -> waiting boundary.
	require.NoError(t, s.Runtime.Store.Change(ctx, scope, func(g *collaboration.Group) error {
		v := g.Members[0].Runs[0]
		v.Owner = realOwner
		v.Lease = time.Now().Add(2 * time.Second)
		return nil
	}))

	require.NoError(t, s.Runtime.ReviseGoals(ctx, scope, collaboration.GoalRevision{
		RequestID: "redo-waiting-prompt", Expected: 0, Goal: "redo the waiting task",
		AffectedRuns: []collaboration.RunRef{{TaskID: member.ID, RunID: oldRun.ID}},
	}))
	revised, err := s.Runtime.Store.Read(ctx, scope)
	require.NoError(t, err)
	old := revised.Members[0].Runs[0]
	require.Equal(t, "interrupted", old.State)
	require.True(t, old.CancelRequested)
	require.Empty(t, old.Owner)
	require.Equal(t, realOwner, old.DrainingOwner, "a live waiting owner remains counted until its lease ends")
	require.Equal(t, oldSession, old.PromptSessionID)
	require.Equal(t, promptID, old.PromptID)
	require.Contains(t, old.PromptCancelReason, "invalidated by goal revision 1")

	rev1 := int64(1)
	reopened, err := s.Runtime.SpawnBatchWithReceipts(ctx, scope, []collaboration.SpawnRequest{{
		Key: "spawn", Name: "writer", AgentID: "a", Config: config, Query: "write revised",
		ExplicitPlan: true, ExpectedPlanRevision: &rev1,
	}})
	require.NoError(t, err)
	require.Equal(t, member.ID, reopened[0].MemberID)
	require.NotEqual(t, oldRun.ID, reopened[0].RunID)
	rotated, err := s.Runtime.Store.Read(ctx, scope)
	require.NoError(t, err)
	require.NotEqual(t, oldSession, rotated.Members[0].SessionID, "reopening rotates the logical member's child session")
	require.Equal(t, oldSession, rotated.Members[0].Runs[0].PromptSessionID, "the displaced prompt keeps its exact historical session")

	// Rebuild Runtime and broker from durable state after the session rotation.
	broker = hitl.NewBroker(broker.Store(), nil, hitl.WithSuspensionStore(broker.Suspensions()))
	gate = approval.NewGate(nil, nil, broker)
	s.Runtime = collaboration.New(collaboration.NewStore(s.db), s.run)
	s.Runtime.Reconcile = s.reconcile
	s.BindRecovery(broker, gate, streams)
	afterRestart, err := s.Runtime.Store.Read(ctx, scope)
	require.NoError(t, err)
	require.NoError(t, s.reconcile(ctx, afterRestart), "exact historical run/prompt/session must reconcile without ErrScope")
	prompt, err := broker.Store().Get(ctx, promptID)
	require.NoError(t, err)
	require.NotNil(t, prompt)
	require.Equal(t, types.AgentPromptCanceled, prompt.Status)
	reconciled, err := s.Runtime.Store.Read(ctx, scope)
	require.NoError(t, err)
	require.Equal(t, "interrupted", reconciled.Members[0].Runs[0].State)
	require.Empty(t, reconciled.Members[0].Runs[0].PromptID, "the canceled prompt reference is cleared on the exact old run")

	revisedAnswer.Store(true)
	startCollaborationTestRuntime(ctx, t, s.Runtime)
	require.Eventually(t, func() bool {
		g, err := s.Runtime.Store.Read(ctx, scope)
		if err != nil || len(g.Members) != 1 || len(g.Members[0].Runs) != 2 {
			return false
		}
		oldRun, current := g.Members[0].Runs[0], g.Members[0].Runs[1]
		return current.ID == reopened[0].RunID && current.State == "succeeded" &&
			oldRun.State == "interrupted" && oldRun.DrainingOwner == "" &&
			!g.HasLiveDrainingRun(time.Now())
	}, 6*time.Second, 10*time.Millisecond)
	final, err := s.Runtime.Store.Read(ctx, scope)
	require.NoError(t, err)
	require.Equal(t, "succeeded", final.Members[0].Runs[1].State, "successor scheduling completes after the invalidated prompt is reconciled")
	require.Empty(t, final.Members[0].Runs[0].PromptID)
	require.False(t, final.HasLiveDrainingRun(time.Now()))
}
