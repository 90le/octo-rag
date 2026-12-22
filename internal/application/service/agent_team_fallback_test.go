package service

import (
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestResolvedAgentWindowAfterExplicitReselection(t *testing.T) {
	require.Equal(t, 128000, resolvedAgentWindow(1000000, 128000))
	require.Equal(t, 1000000, resolvedAgentWindow(0, 1000000))
	require.Equal(t, 128000, resolvedAgentWindow(128000, 1000000))
	m := types.Model{ID: "main", TenantID: 4, Type: types.ModelTypeKnowledgeQA, Status: types.ModelStatusActive, UpdatedAt: time.Now(), Parameters: types.ModelParameters{Provider: "example", BaseURL: "https://example.invalid", ContextWindow: 1000000, MaxOutputTokens: 2000, ExtraConfig: map[string]string{"team_tool_contract": "v1"}}}
	alt := m
	alt.ID = "small"
	alt.Parameters.ContextWindow = 128000
	require.False(t, equivalentTeamModel(4, &m, &alt), "automatic fallback cannot reduce a running model's capabilities")
}

func TestFixedTeamAlternateNeedsTenantApprovalAndEquivalentTools(t *testing.T) {
	m := types.Model{ID: "main", TenantID: 4, Type: types.ModelTypeKnowledgeQA, Status: types.ModelStatusActive, UpdatedAt: time.Now(), Parameters: types.ModelParameters{Provider: "example", BaseURL: "https://example.invalid", ContextWindow: 50000, MaxOutputTokens: 2000, ExtraConfig: map[string]string{"team_tool_contract": "v1"}}}
	a := m
	a.ID = "alt"
	require.True(t, equivalentTeamModel(4, &m, &a))
	for _, mutate := range []func(*types.Model){
		func(x *types.Model) { x.TenantID++ },
		func(x *types.Model) { x.Parameters.BaseURL += "other" },
		func(x *types.Model) { x.Parameters.ContextWindow-- },
		func(x *types.Model) { x.Parameters.ExtraConfig = nil },
		func(x *types.Model) { x.IsBuiltin = true },
	} {
		x := a
		mutate(&x)
		require.False(t, equivalentTeamModel(4, &m, &x))
	}
}
