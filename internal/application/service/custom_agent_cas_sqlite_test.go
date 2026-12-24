package service

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func openAgentCASTestDB(t *testing.T) *gorm.DB {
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

func seedAgentCASTest(t *testing.T, db *gorm.DB) *types.CustomAgent {
	t.Helper()
	seeded := &types.CustomAgent{
		ID: "parent", TenantID: 7, Name: "initial", CreatedBy: "creator",
		CreatedAt: time.Date(2026, 12, 24, 11, 0, 0, 123456000, time.UTC),
		UpdatedAt: time.Date(2026, 12, 24, 12, 0, 0, 123456000, time.UTC),
		Config: types.CustomAgentConfig{
			AgentMode: types.AgentModeSmartReasoning,
			Collaboration: &types.CollaborationConfig{
				Mode: types.CollaborationModeAuto, MaxConcurrency: 3, TimeoutSeconds: 300,
				ModelCallLimit: 120, TokenLimit: 5_000_000,
				PolicyVersion: types.CollaborationPolicyVersion,
				PolicyExplicit: []string{
					types.CollaborationFieldMode, types.CollaborationFieldMaxConcurrency,
					types.CollaborationFieldTimeoutSeconds, types.CollaborationFieldModelCallLimit,
					types.CollaborationFieldTokenLimit,
				},
			},
		},
	}
	require.NoError(t, db.Create(seeded).Error)
	return seeded
}

func agentUpdateRequest(name string) *types.CustomAgent {
	return &types.CustomAgent{ID: "parent", Name: name, Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning}}
}

func TestAgentUpdateExpectedRevisionSQLiteCAS(t *testing.T) {
	db := openAgentCASTestDB(t)
	seeded := seedAgentCASTest(t, db)
	ctx := teamPolicyContext("creator", types.TenantRoleContributor)
	reader := &customAgentService{repo: repository.NewCustomAgentRepository(db)}
	firstEditor := &customAgentService{repo: repository.NewCustomAgentRepository(db)}
	secondEditor := &customAgentService{repo: repository.NewCustomAgentRepository(db)}

	initial, err := reader.GetAgentByID(ctx, "parent")
	require.NoError(t, err)
	require.True(t, initial.UpdatedAt.Equal(seeded.UpdatedAt))
	revision := initial.UpdatedAt.UTC().Format(time.RFC3339Nano)

	saved, err := firstEditor.UpdateAgent(ctx, agentUpdateRequest("first writer"), nil, revision)
	require.NoError(t, err)
	require.Equal(t, "first writer", saved.Name)
	require.Equal(t, 0, saved.UpdatedAt.Nanosecond()%1000, "revision uses PostgreSQL-compatible microsecond precision")
	require.True(t, saved.UpdatedAt.After(initial.UpdatedAt))
	newRevision := saved.UpdatedAt.UTC().Format(time.RFC3339Nano)
	require.NotEqual(t, revision, newRevision)
	persisted, err := reader.GetAgentByID(ctx, "parent")
	require.NoError(t, err)
	require.True(t, persisted.UpdatedAt.Equal(saved.UpdatedAt), "response revision must equal the re-read stored timestamp")

	// A concurrent editor that read the same old revision cannot overwrite.
	_, err = secondEditor.UpdateAgent(ctx, agentUpdateRequest("stale writer"), nil, revision)
	require.ErrorIs(t, err, ErrAgentConflict)
	persisted, err = reader.GetAgentByID(ctx, "parent")
	require.NoError(t, err)
	require.Equal(t, "first writer", persisted.Name)
	require.Equal(t, 3, persisted.Config.Collaboration.MaxConcurrency)
	require.Equal(t, 120, persisted.Config.Collaboration.ModelCallLimit)
	require.Equal(t, int64(5_000_000), persisted.Config.Collaboration.TokenLimit)

	// Reloading and saving with the new revision succeeds and rejects the
	// previous revision afterwards.
	reloaded, err := secondEditor.GetAgentByID(ctx, "parent")
	require.NoError(t, err)
	second, err := secondEditor.UpdateAgent(ctx, agentUpdateRequest("second writer"), nil,
		reloaded.UpdatedAt.UTC().Format(time.RFC3339Nano))
	require.NoError(t, err)
	require.Equal(t, "second writer", second.Name)
	require.True(t, second.UpdatedAt.After(saved.UpdatedAt))
	_, err = firstEditor.UpdateAgent(ctx, agentUpdateRequest("late stale"), nil, newRevision)
	require.ErrorIs(t, err, ErrAgentConflict)
	persisted, err = reader.GetAgentByID(ctx, "parent")
	require.NoError(t, err)
	require.Equal(t, "second writer", persisted.Name)

	_, err = firstEditor.UpdateAgent(ctx, agentUpdateRequest("malformed"), nil, "not-a-revision")
	require.ErrorIs(t, err, ErrAgentConflict)
}

func TestAgentUpdateConcurrentSameRevisionOnlyOneWins(t *testing.T) {
	db := openAgentCASTestDB(t)
	seedAgentCASTest(t, db)
	ctx := teamPolicyContext("creator", types.TenantRoleContributor)
	serviceA := &customAgentService{repo: repository.NewCustomAgentRepository(db)}
	serviceB := &customAgentService{repo: repository.NewCustomAgentRepository(db)}
	snapshotA, err := serviceA.GetAgentByID(ctx, "parent")
	require.NoError(t, err)
	snapshotB, err := serviceB.GetAgentByID(ctx, "parent")
	require.NoError(t, err)
	revision := snapshotA.UpdatedAt.UTC().Format(time.RFC3339Nano)
	require.Equal(t, revision, snapshotB.UpdatedAt.UTC().Format(time.RFC3339Nano))

	start := make(chan struct{})
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for i, svc := range []*customAgentService{serviceA, serviceB} {
		wg.Add(1)
		go func(index int, service *customAgentService) {
			defer wg.Done()
			<-start
			_, err := service.UpdateAgent(ctx, agentUpdateRequest([]string{"winner-a", "winner-b"}[index]), nil, revision)
			results <- err
		}(i, svc)
	}
	close(start)
	wg.Wait()
	close(results)
	var succeeded, conflicted int
	for err := range results {
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, ErrAgentConflict):
			conflicted++
		default:
			t.Fatalf("unexpected concurrent update error: %v", err)
		}
	}
	require.Equal(t, 1, succeeded)
	require.Equal(t, 1, conflicted)
	persisted, err := serviceA.GetAgentByID(ctx, "parent")
	require.NoError(t, err)
	require.Contains(t, []string{"winner-a", "winner-b"}, persisted.Name)
	require.Equal(t, 3, persisted.Config.Collaboration.MaxConcurrency,
		"the winning save must not lose collaboration fields")
	require.Equal(t, int64(5_000_000), persisted.Config.Collaboration.TokenLimit)
}
