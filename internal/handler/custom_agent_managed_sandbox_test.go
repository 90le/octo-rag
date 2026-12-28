package handler

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type managedSandboxLookup map[string]*types.TenantSandboxConfigEntity

func (m managedSandboxLookup) Get(_ context.Context, _ uint64, id string) (*types.TenantSandboxConfigEntity, error) {
	return m[id], nil
}

func TestManagedSandboxSave(t *testing.T) {
	t.Setenv(sandbox.DockerBackendEnabledEnv, "true")
	db := managedSandboxLookup{}
	for _, id := range []string{"base", "candidate"} {
		db[id] = &types.TenantSandboxConfigEntity{TenantID: 7, ID: id, SandboxType: "docker", Config: &types.TenantSandboxConfig{SandboxType: "docker", ManagedProfile: "data", Docker: &types.DockerSandboxConfig{Image: "approved@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}}
	}
	h := &CustomAgentHandler{sandboxConfigs: db}
	ctx := agentTenantContext()
	cfg := types.CustomAgentConfig{SandboxConfigID: "base", ManagedSandbox: &types.ManagedSandboxSelection{Profile: "data", CandidateIDs: []string{"candidate"}}}
	require.NoError(t, h.validateAgentSandboxConfig(ctx, cfg))
	value, err := cfg.Value()
	require.NoError(t, err)
	var restored types.CustomAgentConfig
	require.NoError(t, restored.Scan(value))
	require.Equal(t, cfg.ManagedSandbox, restored.ManagedSandbox)
	db["candidate"].TenantID = 8
	require.Error(t, h.validateAgentSandboxConfig(ctx, cfg))
	delete(db, "candidate")
	require.Error(t, h.validateAgentSandboxConfig(ctx, cfg))
	cfg.SandboxConfigID = ""
	require.Error(t, h.validateAgentSandboxConfig(ctx, cfg))
}
