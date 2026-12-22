package im

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestOctoIMManagedSandboxIsSeparateFromWeb(t *testing.T) {
	agent := &types.CustomAgent{ID: "a", TenantID: 7, Config: types.CustomAgentConfig{SandboxConfigID: "base", ManagedSandbox: &types.ManagedSandboxSelection{Profile: "office", CandidateIDs: []string{"web"}}}}
	binding := &octoExecutionBinding{tenantID: 7, sessionID: "s"}
	scope := &ExecutionScope{AllowSandboxShell: true}
	for _, managed := range []bool{false, true} {
		if managed {
			agent.Config.IMManagedSandbox = &types.ManagedSandboxSelection{Profile: "office", CandidateIDs: []string{"first"}}
		}
		ctx := withBoundIMSandboxGrant(context.Background(), binding, agent, scope)
		grant, ok := types.IMSandboxGrantFromContext(ctx)
		require.True(t, ok)
		require.Equal(t, managed, grant.ManagedRequired)
		require.False(t, grant.ManagedSelected)
		require.False(t, grant.AllowSkills)
		require.Equal(t, "base", grant.ConfigID)
	}
	require.False(t, equalChannelRuntimeCredentials("octo", []byte(`{"account_id":"one"}`), []byte(`{"account_id":"two"}`)))
	require.True(t, equalChannelRuntimeCredentials("octo", []byte(`{"account_id":"one"}`), []byte(`{"account_id":"one","im_sandbox_candidate_ids":["first"]}`)))
}

func TestOctoIMSandboxCandidateLimit(t *testing.T) {
	ids, err := managedCandidateIDs(nil)
	require.NoError(t, err)
	require.Empty(t, ids)
	const key = "im_sandbox_candidate_ids"
	for _, raw := range []any{true, "first", []any{"first", "first"}, []any{types.SandboxConfigIDGlobalDefault}, []any{" first"}, []any{"a", "b", "c", "d", "e", "f", "g", "h", "i"}, []any{"first", true}} {
		_, err := managedCandidateIDs(map[string]any{key: raw})
		require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	}
	ids, err = managedCandidateIDs(map[string]any{key: []any{"first", "second"}})
	require.NoError(t, err)
	require.Equal(t, []string{"first", "second"}, ids)
}
