package repository

import (
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestCustomAgentConsultationDefaultsAndRollback(t *testing.T) {
	db := setupModelUsageTestDB(t)
	ctx := t.Context()
	repo := NewCustomAgentRepository(db)
	store := octointegration.NewStore(db)
	canConsult := func(tenant uint64, id string, expected bool) {
		t.Helper()
		permit, _, err := store.ExpertRestrictions(ctx, tenant, id, "source")
		require.NoError(t, err)
		require.Equal(t, expected, permit("first"))
		require.False(t, permit("second"))
	}
	newAgent := &types.CustomAgent{ID: "new", TenantID: 1, Name: "Example"}
	require.NoError(t, repo.CreateAgent(ctx, newAgent))
	canConsult(1, newAgent.ID, false)
	// Use old storage writes to represent agents created before separate
	// switches. Two tenants may have the same ID, name and selected list.
	for _, tenant := range []uint64{1, 2} {
		agent := &types.CustomAgent{ID: "same", TenantID: tenant, Name: "Example"}
		if tenant == 1 {
			agent.Config.Collaboration = &types.CollaborationConfig{Mode: types.CollaborationModeOff}
		}
		require.NoError(t, db.Create(agent).Error)
		require.NoError(t, db.Create(&octointegration.ExpertPolicy{TenantID: tenant, Kind: "agent", OwnerID: "same", Mode: "selected", Strategy: "auto", TargetIDs: `["first"]`, Revision: 3}).Error)
	}
	canConsult(1, "same", false)
	canConsult(2, "same", true)
	agent, err := repo.GetAgentByID(ctx, "same", 1)
	require.NoError(t, err)
	agent.Config.Collaboration.Mode = types.CollaborationModeAuto
	require.NoError(t, repo.UpdateAgent(ctx, agent, time.Time{}))
	canConsult(1, "same", false)
	canConsult(2, "same", true)
	var policy octointegration.ExpertPolicy
	require.NoError(t, db.Where("tenant_id=1 AND kind='agent' AND owner_id='same'").Take(&policy).Error)
	require.Equal(t, "local_only", policy.Strategy)
	require.Equal(t, `["first"]`, policy.TargetIDs)
	require.EqualValues(t, 4, policy.Revision)
	require.NoError(t, db.Exec("CREATE TRIGGER reject_agent_policy BEFORE INSERT ON octo_expert_policies BEGIN SELECT RAISE(ABORT,'failure'); END").Error)
	require.Error(t, repo.CreateAgent(ctx, &types.CustomAgent{ID: "failed", TenantID: 1, Name: "Example"}))
	_, err = repo.GetAgentByID(ctx, "failed", 1)
	require.ErrorIs(t, err, ErrCustomAgentNotFound)
	canConsult(2, "same", true)
}
