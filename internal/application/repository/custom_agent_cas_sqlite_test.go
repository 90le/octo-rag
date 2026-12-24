package repository

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func openCustomAgentCASRepoDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "agent-cas.db")), &gorm.Config{
		Logger: logger.Discard,
	})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.CustomAgent{}))
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	sqlDB.SetMaxOpenConns(1)
	return db
}

func seedCustomAgentCASRepo(t *testing.T, db *gorm.DB) *types.CustomAgent {
	t.Helper()
	seed := &types.CustomAgent{
		ID: "cas-agent", TenantID: 7, Name: "initial", CreatedBy: "creator",
		CreatedAt: time.Date(2026, 12, 24, 11, 0, 0, 123456000, time.UTC),
		UpdatedAt: time.Date(2026, 12, 24, 12, 0, 0, 123456000, time.UTC),
		Config: types.CustomAgentConfig{
			AgentMode: types.AgentModeSmartReasoning,
			Collaboration: &types.CollaborationConfig{
				Mode: types.CollaborationModeAuto, MaxConcurrency: 3, TimeoutSeconds: 300,
				ModelCallLimit: 120, TokenLimit: 5_000_000,
				PolicyVersion: types.CollaborationPolicyVersion,
			},
		},
	}
	require.NoError(t, db.Create(seed).Error)
	return seed
}

func TestCustomAgentRepositoryUpdateAgentCAS(t *testing.T) {
	db := openCustomAgentCASRepoDB(t)
	seed := seedCustomAgentCASRepo(t, db)
	repo := NewCustomAgentRepository(db)
	ctx := t.Context()
	first, err := repo.GetAgentByID(ctx, seed.ID, seed.TenantID)
	require.NoError(t, err)
	stale, err := repo.GetAgentByID(ctx, seed.ID, seed.TenantID)
	require.NoError(t, err)
	expected := first.UpdatedAt

	first.Name = "first writer"
	first.UpdatedAt = first.UpdatedAt.Add(time.Millisecond)
	require.NoError(t, repo.UpdateAgent(ctx, first, expected))
	require.Equal(t, 0, first.UpdatedAt.Nanosecond()%1000, "repository normalizes to microsecond precision")
	persisted, err := repo.GetAgentByID(ctx, seed.ID, seed.TenantID)
	require.NoError(t, err)
	require.True(t, persisted.UpdatedAt.Equal(first.UpdatedAt), "persisted updated_at is read back")
	require.Equal(t, "first writer", persisted.Name)
	require.Equal(t, 3, persisted.Config.Collaboration.MaxConcurrency)
	require.Equal(t, int64(5_000_000), persisted.Config.Collaboration.TokenLimit)

	stale.Name = "stale writer"
	stale.UpdatedAt = stale.UpdatedAt.Add(time.Second)
	require.ErrorIs(t, repo.UpdateAgent(ctx, stale, expected), ErrCustomAgentConflict)
	persisted, err = repo.GetAgentByID(ctx, seed.ID, seed.TenantID)
	require.NoError(t, err)
	require.Equal(t, "first writer", persisted.Name)
	require.True(t, persisted.UpdatedAt.Equal(first.UpdatedAt))

	// Even if a caller's replacement timestamp is not newer, a successful
	// write advances the revision so the old token cannot match again.
	next, err := repo.GetAgentByID(ctx, seed.ID, seed.TenantID)
	require.NoError(t, err)
	previous := next.UpdatedAt
	next.Name = "second writer"
	next.UpdatedAt = previous
	require.NoError(t, repo.UpdateAgent(ctx, next, previous))
	require.True(t, next.UpdatedAt.After(previous))
	require.ErrorIs(t, repo.UpdateAgent(ctx, stale, previous), ErrCustomAgentConflict)
}

func TestCustomAgentRepositoryUpdateAgentConcurrentCAS(t *testing.T) {
	db := openCustomAgentCASRepoDB(t)
	seed := seedCustomAgentCASRepo(t, db)
	repo := NewCustomAgentRepository(db)
	ctx := t.Context()
	first, err := repo.GetAgentByID(ctx, seed.ID, seed.TenantID)
	require.NoError(t, err)
	second, err := repo.GetAgentByID(ctx, seed.ID, seed.TenantID)
	require.NoError(t, err)
	expected := first.UpdatedAt
	first.Name, second.Name = "first", "second"

	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for _, candidate := range []*types.CustomAgent{first, second} {
		wg.Add(1)
		go func(agent *types.CustomAgent) {
			defer wg.Done()
			<-start
			results <- repo.UpdateAgent(ctx, agent, expected)
		}(candidate)
	}
	close(start)
	wg.Wait()
	close(results)
	var succeeded, conflicted int
	for err := range results {
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, ErrCustomAgentConflict):
			conflicted++
		default:
			t.Fatalf("unexpected concurrent update error: %v", err)
		}
	}
	require.Equal(t, 1, succeeded)
	require.Equal(t, 1, conflicted)
	persisted, err := repo.GetAgentByID(ctx, seed.ID, seed.TenantID)
	require.NoError(t, err)
	require.Contains(t, []string{"first", "second"}, persisted.Name)
	require.Equal(t, 3, persisted.Config.Collaboration.MaxConcurrency)
	require.Equal(t, int64(5_000_000), persisted.Config.Collaboration.TokenLimit)
}
