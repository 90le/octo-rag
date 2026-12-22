package service

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestInheritedModelPolicyNarrowingAndProviderBound(t *testing.T) {
	stored := &types.CollaborationConfig{ModelCallLimit: 12, TokenLimit: 4000}
	turn := &types.CollaborationConfig{ModelCallLimit: 6, TokenLimit: 7000}
	require.True(t, CollaborationNeedsEditor(stored, turn))
	got, err := mergeTurnCollaboration(stored, turn)
	require.NoError(t, err)
	require.Equal(t, 6, got.ModelCallLimit)
	require.EqualValues(t, 4000, got.TokenLimit)
	require.Equal(t, "agent+turn", got.PolicyOrigin)
	require.Equal(t, 12, stored.ModelCallLimit)
	turn.TokenLimit = -1
	require.Error(t, turn.Validate())
	var model types.Model
	model.Parameters.ContextWindow = 1024
	require.Zero(t, teamTokenBound(&model))
	model.Parameters.MaxOutputTokens = 256
	require.EqualValues(t, 1280, teamTokenBound(&model))
}
