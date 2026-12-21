package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type failedAgentTurnModel struct {
	fakeAgentChatModel
	err error
}

func (m *failedAgentTurnModel) ChatStream(context.Context, []chat.Message, *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	return nil, m.err
}

// Exercise the actual service and engine together. The error must reach
// direct callers without the service repeating the engine's bus event.
func TestAgentQAPropagatesOneExecutionFailure(t *testing.T) {
	model := &failedAgentTurnModel{err: errors.New("model declined synthetic turn")}
	cfg := &config.Config{}
	s := &sessionService{
		cfg: cfg, modelService: imQAModelService{model: model}, messageRepo: &historyRepo{},
		agentService: &agentService{cfg: cfg, collaboration: &AgentCollaboration{}},
	}
	ctx := types.WithExecutionTenant(t.Context(), 7)
	ctx = types.WithCaller(ctx, types.Caller{TenantID: 7, UserID: "owner", Role: types.TenantRoleAdmin})
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "owner"})
	req := &types.QARequest{
		Session:            &types.Session{ID: "s", TenantID: 7, IMPlatform: "octo"},
		AssistantMessageID: "m", TurnLeaseHeld: true, Query: "summarize the project",
		CustomAgent: &types.CustomAgent{ID: "agent", TenantID: 7, Config: types.CustomAgentConfig{
			AgentMode: types.AgentModeSmartReasoning, ModelID: "fake", MaxIterations: 2,
			KBSelectionMode: "none", WebSearchProviderID: "unused",
		}},
	}
	bus := event.NewEventBus()
	var events []event.EventType
	bus.On(event.EventAgentComplete, func(_ context.Context, e event.Event) error {
		events = append(events, e.Type)
		require.True(t, e.Data.(event.AgentCompleteData).Failed)
		return nil
	})
	bus.On(event.EventError, func(_ context.Context, e event.Event) error {
		events = append(events, e.Type)
		require.NotContains(t, e.Data.(event.ErrorData).Error, model.err.Error())
		return nil
	})
	err := s.AgentQA(ctx, req, bus)
	require.ErrorIs(t, err, model.err)
	require.Equal(t, []event.EventType{event.EventAgentComplete, event.EventError}, events)
}
