package service

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestAgentCollaborationPolicySQLiteSaveReadback(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "agent-policy.db")), &gorm.Config{
		Logger: logger.Discard,
	})
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	require.NoError(t, db.AutoMigrate(&types.CustomAgent{}))

	seeded := &types.CustomAgent{
		ID: "parent", TenantID: 7, Name: "parent", CreatedBy: "creator",
		CreatedAt: time.Now().Add(-time.Hour), UpdatedAt: time.Now().Add(-time.Hour),
		Config: types.CustomAgentConfig{
			AgentMode: types.AgentModeSmartReasoning,
			Collaboration: &types.CollaborationConfig{
				Mode: types.CollaborationModeAuto, MaxConcurrency: 2, TimeoutSeconds: 120,
				ModelCallLimit: 120, TokenLimit: 5_000_000,
				CostLimitMicros: 900_000, CostCurrency: "USD",
			},
		},
	}
	require.NoError(t, db.Create(seeded).Error)
	svc := &customAgentService{repo: repository.NewCustomAgentRepository(db)}
	ctx := teamPolicyContext("creator", types.TenantRoleContributor)

	// An older editor saves only the mode. All quota fields and the legacy
	// timeout survive the SQLite round trip.
	saved, err := svc.UpdateAgent(ctx, &types.CustomAgent{
		ID: "parent", Name: "parent",
		Config: types.CustomAgentConfig{
			AgentMode: types.AgentModeSmartReasoning,
			Collaboration: &types.CollaborationConfig{
				Mode: types.CollaborationModeRequired,
			},
		},
	}, nil, "")
	require.NoError(t, err)
	require.Equal(t, 120, saved.Config.Collaboration.ModelCallLimit)
	require.Equal(t, int64(5_000_000), saved.Config.Collaboration.TokenLimit)
	require.Equal(t, int64(900_000), saved.Config.Collaboration.CostLimitMicros)
	require.Equal(t, "USD", saved.Config.Collaboration.CostCurrency)
	require.Equal(t, 120, saved.Config.Collaboration.TimeoutSeconds)

	// A v1.4 editor explicitly clears only Token; other quotas remain, and
	// plain timeout 0 is labelled unlimited by policy version and metadata.
	saved, err = svc.UpdateAgent(ctx, &types.CustomAgent{
		ID: "parent", Name: "parent",
		Config: types.CustomAgentConfig{
			AgentMode: types.AgentModeSmartReasoning,
			Collaboration: &types.CollaborationConfig{
				Mode: types.CollaborationModeAuto, TimeoutSeconds: 0,
				TokenLimit: 0, PolicyVersion: types.CollaborationPolicyVersion,
				PolicyExplicit: []string{
					types.CollaborationFieldTimeoutSeconds,
					types.CollaborationFieldTokenLimit,
				},
			},
		},
	}, nil, "")
	require.NoError(t, err)
	require.Equal(t, types.CollaborationPolicyVersion, saved.Config.Collaboration.PolicyVersion)
	require.True(t, saved.Config.Collaboration.HasExplicit(types.CollaborationFieldTimeoutSeconds))
	require.Zero(t, saved.Config.Collaboration.TimeoutSeconds)
	require.Zero(t, saved.Config.Collaboration.TokenLimit)
	require.Equal(t, 120, saved.Config.Collaboration.ModelCallLimit)
	require.Equal(t, int64(900_000), saved.Config.Collaboration.CostLimitMicros)
	require.Equal(t, "USD", saved.Config.Collaboration.CostCurrency)

	// Re-open from a fresh repository instance and resolve the same runtime
	// policy, proving the save and readback do not depend on in-memory state.
	reloaded, err := (&customAgentService{repo: repository.NewCustomAgentRepository(db)}).
		GetAgentByID(ctx, "parent")
	require.NoError(t, err)
	require.Equal(t, saved.Config.Collaboration, reloaded.Config.Collaboration)
	resolution, err := types.ResolveCollaborationPolicy(types.CollaborationPolicyInput{
		Surface: "web", Agent: reloaded.Config.Collaboration, DeploymentModelCallLimit: 100,
	})
	require.NoError(t, err)
	require.Equal(t, int64(100), resolution.View.ModelCallLimit.Value)
	require.Equal(t, types.PolicySourceDeployment, resolution.View.ModelCallLimit.Source)
	require.Equal(t, types.PolicyStateUnlimited, resolution.View.TokenLimit.State)
	require.Equal(t, types.PolicyStateUnlimited, resolution.View.TimeoutSeconds.State)
	require.Equal(t, int64(900_000), resolution.View.CostLimit.Value)
	require.Equal(t, "USD", resolution.View.CostLimit.Currency)
}
