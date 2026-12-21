package session

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/hitl"
	"github.com/Tencent/WeKnora/internal/stream"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestCollaborationAgentQARequest(t *testing.T) {
	agentTemplate := &types.CustomAgent{
		ID: "agent", TenantID: 7, CreatedBy: "creator",
		Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning},
	}
	sess := &types.Session{ID: "s", TenantID: 7}
	h := &Handler{
		sessionService:     &privacySessionServiceStub{session: sess},
		customAgentService: &resolveOwnAgentStub{agent: agentTemplate},
	}
	parse := func(user, cfg string, apiKey bool) (*qaRequestContext, error) {
		c, ctx := newResolveAgentTestContext(7)
		ctx = context.WithValue(ctx, types.UserIDContextKey, user)
		ctx = context.WithValue(ctx, types.TenantRoleContextKey, types.TenantRoleContributor)
		if apiKey {
			ctx = types.WithTenantAPIKeyScope(ctx, types.TenantAPIKeyScope{FullAccess: true})
		}
		body := `{"query":"compare reports","agent_enabled":true,"agent_id":"agent","collaboration":` + cfg + `}`
		c.Request = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body)).WithContext(ctx)
		c.Request.Header.Set("Content-Type", "application/json")
		c.Params = gin.Params{{Key: "session_id", Value: "s"}}
		rc, _, err := h.parseQARequest(c, "AgentQA")
		return rc, err
	}
	const turn = `{"mode":"required","max_concurrency":4,"timeout_seconds":90}`
	_, err := parse("reader", turn, false)
	require.Error(t, err, "only an editor can require delegation")
	rc, err := parse("creator", turn, false)
	require.NoError(t, err)
	req := rc.buildQARequest()
	require.Equal(t, "compare reports", req.Query)
	require.Equal(t, &types.CollaborationConfig{
		Mode: types.CollaborationModeRequired, MaxConcurrency: 4, TimeoutSeconds: 90,
	}, req.Collaboration)

	const team = `{"mode":"required","members":[{"name":"writer","skill_names":[],"knowledge_base_ids":[]}]}`
	rc, err = parse("creator", team, false)
	require.NoError(t, err)
	req = rc.buildQARequest()
	require.Len(t, req.Collaboration.Members, 1)
	require.NotNil(t, req.Collaboration.Members[0].SkillNames)
	require.NotNil(t, req.Collaboration.Members[0].KnowledgeBaseIDs)
	req.Collaboration.Members[0].Name = "changed"
	require.Equal(t, "writer", rc.collaboration.Members[0].Name)
	_, err = parse("reader", team, false)
	require.Error(t, err)
	_, err = parse("reader", `{"members":[]}`, false)
	require.Error(t, err)
	_, err = parse("creator", turn, true)
	require.Error(t, err)
	_, err = parse("creator", `{"max_concurrency":5}`, false)
	require.Error(t, err)
	_, err = parse("creator", `{"members":[{"name":"review","model_id":"unknown"}]}`, false)
	require.Error(t, err)
	sess.IMPlatform = "octo"
	_, err = parse("creator", turn, false)
	require.Error(t, err)
	sess.IMPlatform = ""
	agentTemplate.Config.AgentMode = types.AgentModeQuickAnswer
	_, err = parse("creator", turn, false)
	require.Error(t, err)
	_, err = parse("reader", "null", false)
	require.NoError(t, err)
}

func TestCollaborationSteerNewTurnReadsLivePolicy(t *testing.T) {
	ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7))
	ctx = context.WithValue(ctx, types.UserIDContextKey, "creator")
	previous := &types.CustomAgent{
		ID: "agent", TenantID: 7,
		Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning},
	}
	live := *previous
	live.Config.Collaboration = &types.CollaborationConfig{Mode: types.CollaborationModeOff}
	lookup := &resolveOwnAgentStub{agent: &live}
	h := &Handler{customAgentService: lookup}
	next := &qaRequestContext{
		customAgent: previous, collaboration: &types.CollaborationConfig{Mode: types.CollaborationModeRequired},
	}
	h.resetFollowUpCollaboration(ctx, next)
	require.Nil(t, next.collaboration)
	require.Same(t, &live, next.customAgent)
	require.Nil(t, previous.Config.Collaboration)
	lookup.agent = nil
	h.resetFollowUpCollaboration(ctx, next)
	require.Equal(t, types.CollaborationModeOff, next.collaboration.Mode)
}

func TestCollaborationRestoresTurnOnApproval(t *testing.T) {
	c, ctx := newResolveAgentTestContext(1)
	messages := &resumeMessages{rows: map[string]*types.Message{
		"m": {ID: "m", SessionID: "sess-1", RequestID: "turn", RunState: types.MessageRunStateAwaitingInput},
	}}
	b := hitl.NewBroker(nil, nil)
	policy := &types.CollaborationConfig{
		Mode: types.CollaborationModeRequired, TimeoutSeconds: 60, Members: []types.CollaborationMember{},
	}
	request, err := json.Marshal(types.ResumableAgentRequest{
		AgentID: "a", Query: "original task", Collaboration: policy,
	})
	require.NoError(t, err)
	snapshot, err := json.Marshal(agent.RunSnapshot{Version: agent.RunSnapshotVersion, Request: request})
	require.NoError(t, err)
	require.NoError(t, b.Suspensions().Save(ctx, &types.AgentRunSuspension{
		AssistantMessageID: "m", PromptID: "p", Snapshot: types.JSON(snapshot),
	}))
	h := &Handler{
		promptBroker: b, messageService: messages, streamManager: stream.NewMemoryStreamManager(),
		sessionService:     &resumeSessionService{},
		customAgentService: &resolveOwnAgentStub{agent: &types.CustomAgent{ID: "a"}},
	}
	rc, _, err := h.buildResumeRequest(ctx, c, &types.AgentPrompt{
		ID: "p", SessionID: "sess-1", AssistantMessageID: "m", RequestID: "transport",
	})
	require.NoError(t, err)
	require.Equal(t, policy, rc.buildQARequest().Collaboration)
}
