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
	canConsult := func(tenant uint64, id string, expectedFirst, expectedSecond bool) {
		t.Helper()
		permit, _, err := store.ExpertRestrictions(ctx, tenant, id, "source")
		require.NoError(t, err)
		require.Equal(t, expectedFirst, permit("first"))
		require.Equal(t, expectedSecond, permit("second"))
	}

	// Non-builtin agent creation no longer implicitly writes disabled rows to octo_expert_policies.
	newAgent := &types.CustomAgent{ID: "new", TenantID: 1, Name: "Example"}
	require.NoError(t, repo.CreateAgent(ctx, newAgent))
	var policyCount int64
	require.NoError(t, db.Model(&octointegration.ExpertPolicy{}).Where("tenant_id = 1 AND kind = 'agent' AND owner_id = ?", newAgent.ID).Count(&policyCount).Error)
	require.Zero(t, policyCount)
	canConsult(1, newAgent.ID, true, true)

	// CollaborationModeOff on create/update must not implicitly write or mutate octo_expert_policies.
	for _, tenant := range []uint64{1, 2} {
		agent := &types.CustomAgent{ID: "same", TenantID: tenant, Name: "Example"}
		if tenant == 1 {
			agent.Config.Collaboration = &types.CollaborationConfig{Mode: types.CollaborationModeOff}
		}
		require.NoError(t, repo.CreateAgent(ctx, agent))
		require.NoError(t, db.Create(&octointegration.ExpertPolicy{
			TenantID: tenant, Kind: "agent", OwnerID: "same", Mode: "selected", Strategy: "auto", TargetIDs: `["first"]`, Revision: 3,
		}).Error)
	}
	canConsult(1, "same", true, false)
	canConsult(2, "same", true, false)

	agent, err := repo.GetAgentByID(ctx, "same", 1)
	require.NoError(t, err)
	agent.Config.Collaboration.Mode = types.CollaborationModeAuto
	require.NoError(t, repo.UpdateAgent(ctx, agent, time.Time{}))
	agent.Config.Collaboration.Mode = types.CollaborationModeOff
	require.NoError(t, repo.UpdateAgent(ctx, agent, agent.UpdatedAt))

	var policy octointegration.ExpertPolicy
	require.NoError(t, db.Where("tenant_id=1 AND kind='agent' AND owner_id='same'").Take(&policy).Error)
	require.Equal(t, "auto", policy.Strategy)
	require.Equal(t, `["first"]`, policy.TargetIDs)
	require.EqualValues(t, 3, policy.Revision)
	canConsult(1, "same", true, false)
	canConsult(2, "same", true, false)

	// Explicit disabled policy blocks consultation cleanly.
	require.NoError(t, db.Model(&octointegration.ExpertPolicy{}).Where("tenant_id=1 AND kind='agent' AND owner_id='same'").
		Updates(map[string]any{"mode": "disabled", "target_ids": "[]", "revision": 4}).Error)
	canConsult(1, "same", false, false)
	canConsult(2, "same", true, false)
}
