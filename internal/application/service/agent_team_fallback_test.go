package service

import (
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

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
