package service

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func prepareCoordinatedTurn(t *testing.T) (*channelTestTurn, types.IMMemberCoordinator) {
	t.Helper()
	f := newChannelTestTurn(t)
	f.cfg.Collaboration.MaxConcurrency = 1
	f.cfg.Collaboration.Members[1] = types.CollaborationMember{Name: "planner", AgentID: "lead-two", ModelID: "planner-model", KnowledgeBaseIDs: []string{}}
	c := types.IMMemberCoordinator{TenantID: 7, SessionID: "parent", LeadID: "a", TeamID: "group-plan", TeamRevision: 1, AgentID: "lead-two", AgentVersion: "published", ModelID: "planner-model", Name: "planner", Plan: f.cfg.Collaboration.Clone(), Prices: map[string]*types.CollaborationPricing{"planner": {Currency: "CNY", InputPerMillion: 1}}}
	f.ctx = types.WithIMMemberCoordinator(f.ctx, c)
	return f, c
}

func TestChannelCollaborationCoordinator(t *testing.T) {
	for _, tc := range []struct {
		name, answer string
		revoked, ok  bool
	}{
		{"ordered", `["research"]`, false, true},
		{"cycle", `["planner"]`, false, false},
		{"outside", `["foreign"]`, false, false},
		{"duplicate", `["research","research"]`, false, false},
		{"revoked", `["research"]`, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := prepareCoordinatedTurn(t)
			observations := make(chan channelWorkerObservation, 4)
			f.service.Bind(&collaborationSessions{run: func(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
				observation := f.observe(ctx, req)
				observations <- observation
				if observation.err != nil {
					return observation.err
				}
				answer := "evidence"
				if req.SummaryModelID == "planner-model" {
					answer = tc.answer
					if tc.revoked {
						f.revoked.Store(true)
					}
				}
				return bus.Emit(ctx, event.Event{Type: event.EventAgentComplete, Data: event.AgentCompleteData{FinalAnswer: answer, Usage: &types.TokenUsage{PromptTokens: 3, CompletionTokens: 1, TotalTokens: 4}}})
			}})
			registry := tools.NewToolRegistry()
			require.NoError(t, f.service.attach(f.ctx, &agent.AgentEngine{}, registry, f.cfg, "parent", "message"))
			require.NotContains(t, registry.ListTools(), "spawn_agent")
			turn := f.service.channelTurn(f.scope)
			require.NotNil(t, turn)
			t.Cleanup(func() { turn.parent.End(false) })
			g := f.group(t)
			require.Len(t, g.Members, 1)
			require.Equal(t, "planner", g.Members[0].Name)
			require.NotNil(t, g.Config.Members[1].Pricing)
			f.service.Runtime.Tick(f.ctx)
			planner := receiveChannelWorker(t, observations)
			require.Equal(t, "planner-model", planner.req.SummaryModelID)
			require.Empty(t, planner.registry.ListTools())
			require.False(t, types.IMKnowledgeScopeAllows(planner.ctx, "kb"))
			require.Eventually(t, func() bool {
				f.service.Runtime.Tick(f.ctx)
				current := f.group(t)
				if tc.revoked {
					return f.service.channelTurn(f.scope) == nil
				}
				if !tc.ok {
					return len(current.Events) > 0
				}
				return len(current.Events) >= 2
			}, 6*time.Second, 20*time.Millisecond)
			final := f.group(t)
			if !tc.ok {
				require.Len(t, final.Members, 1)
				require.Empty(t, observations)
				return
			}
			require.Len(t, final.Members, 2)
			worker := receiveChannelWorker(t, observations)
			require.Equal(t, "research", collaboration.FromContext(worker.ctx).Child.Member.Name)
			require.NotContains(t, worker.registry.ListTools(), "spawn_agent")
			require.Nil(t, types.ChannelCollaborationFromContext(worker.ctx))
			require.Equal(t, "succeeded", final.Members[0].Runs[0].State)
			require.Equal(t, "succeeded", final.Members[1].Runs[0].State)
			require.Equal(t, 4, final.Members[0].Runs[0].Result.Usage.TotalTokens)
		})
	}
}

func TestChannelCollaborationCoordinatorPlanBinding(t *testing.T) {
	f, c := prepareCoordinatedTurn(t)
	_, err := checkCoordinator(f.ctx, f.cfg)
	require.NoError(t, err)
	for _, change := range []func(*types.IMMemberCoordinator){
		func(c *types.IMMemberCoordinator) { c.AgentID = c.LeadID },
		func(c *types.IMMemberCoordinator) { c.AgentVersion = "" },
		func(c *types.IMMemberCoordinator) { c.SessionID = "other" },
		func(c *types.IMMemberCoordinator) { c.ModelID = "unapproved" },
		func(c *types.IMMemberCoordinator) { c.TeamRevision = 0 },
	} {
		changed := c
		change(&changed)
		_, err = checkCoordinator(types.WithIMMemberCoordinator(f.ctx, changed), f.cfg)
		require.ErrorIs(t, err, collaboration.ErrScope)
	}
	f.cfg.Collaboration.Members[0].Name = "other"
	_, err = checkCoordinator(f.ctx, f.cfg)
	require.ErrorIs(t, err, collaboration.ErrScope)
}
