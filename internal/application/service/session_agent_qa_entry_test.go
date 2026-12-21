package service

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestAgentQAEntryRequiresRoleOrOwnedDelegation(t *testing.T) {
	disabled, enabled := false, true
	a := &types.CustomAgent{ID: "worker", Config: types.CustomAgentConfig{AllowAsEntry: &disabled, AllowAsSubagent: &enabled, AgentMode: types.AgentModeSmartReasoning}}
	req := &types.QARequest{Session: &types.Session{ID: "s", TenantID: 1}, CustomAgent: a}
	s := &sessionService{}
	require.ErrorIs(t, s.AgentQA(t.Context(), req, event.NewEventBus()), collaboration.ErrScope)
	req.Session.Kind = types.SessionKindAgentDelegated
	require.ErrorContains(t, s.AgentQA(t.Context(), req, event.NewEventBus()), "scheduler-owned")
}
