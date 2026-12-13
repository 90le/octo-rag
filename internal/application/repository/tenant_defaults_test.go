package repository

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestSetDefaultSettingsIsolatedFromOtherTenantUpdates(t *testing.T) {
	db := setupTestDB(t)
	ctx := context.Background()
	repo := NewTenantRepository(db)
	tenant := &types.Tenant{Name: "one", Status: "active", DefaultSettings: &types.DefaultSettings{ChatModelID: "old"}}
	other := &types.Tenant{Name: "two", Status: "active"}
	require.NoError(t, repo.CreateTenant(ctx, tenant))
	require.NoError(t, repo.CreateTenant(ctx, other))

	current := &types.DefaultSettings{UtilityModelID: "utility", ChatModelID: "chat"}
	require.NoError(t, repo.SetDefaultSettings(ctx, tenant.ID, current))
	tenant.Name = "renamed"
	require.NoError(t, repo.UpdateTenant(ctx, tenant)) // this snapshot still contains "old"
	got, err := repo.GetTenantByID(ctx, tenant.ID)
	require.NoError(t, err)
	require.Equal(t, current, got.DefaultSettings)
	require.Equal(t, "renamed", got.Name)
	untouched, err := repo.GetTenantByID(ctx, other.ID)
	require.NoError(t, err)
	require.Nil(t, untouched.DefaultSettings)

	require.NoError(t, repo.SetDefaultSettings(ctx, tenant.ID, &types.DefaultSettings{}))
	got, err = repo.GetTenantByID(ctx, tenant.ID)
	require.NoError(t, err)
	require.Equal(t, &types.DefaultSettings{}, got.DefaultSettings)
	require.Equal(t, "renamed", got.Name)
	require.NoError(t, repo.DeleteTenant(ctx, tenant.ID))
	require.ErrorIs(t, repo.SetDefaultSettings(ctx, tenant.ID, current), ErrTenantNotFound)
	require.Error(t, repo.SetDefaultSettings(ctx, 0, current))
	require.Error(t, repo.SetDefaultSettings(ctx, other.ID, nil))
}

func TestWorkspaceDefaultsAndHistorySurviveStaleTenantUpdates(t *testing.T) {
	for _, order := range []string{"models then history", "history then models"} {
		t.Run(order, func(t *testing.T) {
			ctx := t.Context()
			repo := NewTenantRepository(setupTestDB(t))
			tenant := &types.Tenant{
				Name: "workspace", Status: "active",
				DefaultSettings: &types.DefaultSettings{ChatModelID: "old-chat"},
				ChatHistoryConfig: &types.ChatHistoryConfig{
					Enabled: true, EmbeddingModelID: "embedding", KnowledgeBaseID: "old-history",
				},
			}
			require.NoError(t, repo.CreateTenant(ctx, tenant))
			stale, err := repo.GetTenantByID(ctx, tenant.ID)
			require.NoError(t, err)
			require.Equal(t, "old-chat", stale.DefaultSettings.ChatModelID)
			require.True(t, stale.ChatHistoryConfig.Enabled)

			models := &types.DefaultSettings{ChatModelID: "new-chat", UtilityModelID: "utility"}
			paused := &types.ChatHistoryConfig{EmbeddingModelID: "embedding"}
			saveModels := func() { require.NoError(t, repo.SetDefaultSettings(ctx, tenant.ID, models)) }
			clearHistory := func() { require.NoError(t, repo.SetChatHistoryConfig(ctx, tenant.ID, paused)) }
			if order == "models then history" {
				saveModels()
				clearHistory()
			} else {
				clearHistory()
				saveModels()
			}

			// An unrelated request started before both writes and finishes last.
			stale.Name = "renamed"
			require.NoError(t, repo.UpdateTenant(ctx, stale))
			got, err := repo.GetTenantByID(ctx, tenant.ID)
			require.NoError(t, err)
			require.Equal(t, stale.Name, got.Name)
			require.Equal(t, models, got.DefaultSettings)
			require.Equal(t, paused, got.ChatHistoryConfig)
		})
	}
}
