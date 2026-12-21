package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestServerCollaborationBudgetOverrides(t *testing.T) {
	cfg := &Config{Agent: &AgentConfig{WebCollaborationModelLimit: 20, CollaborationEntryReserve: 3}}
	t.Setenv("WEKNORA_AGENT_WEB_COLLABORATION_MODEL_LIMIT", " 42 ")
	t.Setenv("WEKNORA_AGENT_COLLABORATION_ENTRY_RESERVE", "5")
	applyAgentEnvOverrides(cfg)
	require.Equal(t, 42, cfg.Agent.WebCollaborationModelLimit)
	require.Equal(t, 5, cfg.Agent.CollaborationEntryReserve)
	t.Setenv("WEKNORA_AGENT_WEB_COLLABORATION_MODEL_LIMIT", "0")
	t.Setenv("WEKNORA_AGENT_COLLABORATION_ENTRY_RESERVE", "-2")
	applyAgentEnvOverrides(cfg)
	require.Equal(t, 42, cfg.Agent.WebCollaborationModelLimit)
	require.Equal(t, 5, cfg.Agent.CollaborationEntryReserve)
}
