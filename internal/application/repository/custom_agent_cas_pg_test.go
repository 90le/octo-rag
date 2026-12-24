package repository

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Run against a disposable database named weknora_test_* by setting
// WEKNORA_TEST_POSTGRES_DSN. It verifies the real PostgreSQL timestamp
// precision and UTC round trip used by expected_revision CAS.
func TestCustomAgentCASPostgresUTCMicrosecondRoundTrip(t *testing.T) {
	dsn := os.Getenv("WEKNORA_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("disposable PostgreSQL DSN not configured")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	var databaseName string
	require.NoError(t, db.Raw("SELECT current_database()").Scan(&databaseName).Error)
	require.True(t, strings.HasPrefix(databaseName, "weknora_test_"),
		"refusing to mutate non-test PostgreSQL database %q", databaseName)
	require.NoError(t, db.AutoMigrate(&types.CustomAgent{}, &octointegration.ExpertPolicy{}))
	repo := NewCustomAgentRepository(db)
	ctx := context.Background()
	id := uuid.NewString()
	tenant := uint64(17)
	seed := &types.CustomAgent{
		ID: id, TenantID: tenant, Name: "initial", CreatedBy: "creator",
		CreatedAt: time.Now().UTC().Truncate(time.Microsecond),
		UpdatedAt: time.Now().UTC().Truncate(time.Microsecond),
		Config: types.CustomAgentConfig{
			AgentMode: types.AgentModeSmartReasoning,
			Collaboration: &types.CollaborationConfig{
				Mode: types.CollaborationModeAuto, MaxConcurrency: 3, TimeoutSeconds: 600,
				PolicyVersion: types.CollaborationPolicyVersion,
			},
		},
	}
	require.NoError(t, repo.CreateAgent(ctx, seed))
	t.Cleanup(func() {
		_ = db.Unscoped().Where("id = ? AND tenant_id = ?", id, tenant).Delete(&types.CustomAgent{}).Error
		_ = db.Where("tenant_id = ? AND kind = ? AND owner_id = ?", tenant, "agent", id).
			Delete(&octointegration.ExpertPolicy{}).Error
	})
	stored, err := repo.GetAgentByID(ctx, id, tenant)
	require.NoError(t, err)
	require.Equal(t, 0, stored.UpdatedAt.Nanosecond()%1000, "PostgreSQL timestamp is microsecond precision")
	revision := stored.UpdatedAt.UTC().Format(time.RFC3339Nano)
	require.Equal(t, stored.UpdatedAt.UTC().Format(time.RFC3339Nano), revision)

	stored.Name = "first writer"
	// Deliberately submit a timestamp a few nanoseconds finer than PostgreSQL
	// can persist; the repository must normalize and re-read the stored value.
	stored.UpdatedAt = stored.UpdatedAt.Add(time.Nanosecond)
	require.NoError(t, repo.UpdateAgent(ctx, stored, mustParseRevision(t, revision)))
	require.Equal(t, 0, stored.UpdatedAt.Nanosecond()%1000)
	readBack, err := repo.GetAgentByID(ctx, id, tenant)
	require.NoError(t, err)
	require.True(t, readBack.UpdatedAt.Equal(stored.UpdatedAt), "response matches persisted PostgreSQL timestamp")
	require.True(t, readBack.UpdatedAt.After(mustParseRevision(t, revision)))

	stale, err := repo.GetAgentByID(ctx, id, tenant)
	require.NoError(t, err)
	stale.Name = "stale writer"
	stale.UpdatedAt = stale.UpdatedAt.Add(time.Second)
	require.ErrorIs(t, repo.UpdateAgent(ctx, stale, mustParseRevision(t, revision)), ErrCustomAgentConflict)
	final, err := repo.GetAgentByID(ctx, id, tenant)
	require.NoError(t, err)
	require.Equal(t, "first writer", final.Name)
	require.True(t, final.UpdatedAt.Equal(stored.UpdatedAt))
}

func mustParseRevision(t *testing.T, raw string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	require.NoError(t, err)
	return parsed.UTC()
}
