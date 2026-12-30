package container

import (
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/im"
	octoIM "github.com/Tencent/WeKnora/internal/im/octo"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
)

func TestOctoIMPortDelegation(t *testing.T) {
	ctx := t.Context()
	business := newOctoBusinessPort(nil, nil)
	integration := newOctoIntegrationPort(nil, nil)
	require.IsType(t, octoIM.NewBusinessPort(nil, nil), business)
	require.IsType(t, octoIM.NewIntegrationPort(nil, nil), integration)
	_, err := business.ValidatedPrincipal(ctx)
	require.ErrorIs(t, err, im.ErrOctoDenied)
	require.Error(t, business.VerifyIMSourceEvidence(ctx, im.OctoSourceEvidenceCheck{TenantID: 1, RequireSources: true}))
	_, err = integration.EffectiveBindings(ctx, 1, "scope")
	require.ErrorIs(t, err, im.ErrOctoDenied)
	conn := im.OctoConnectionInfo{TenantID: 1, AccountID: "a"}
	_, err = integration.ResolveOpenScope(ctx, conn, "c", "agent", "bot", "", true)
	require.ErrorIs(t, err, im.ErrOctoDenied)
	db, err := gorm.Open(sqlite.Open(":memory:"))
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, db.AutoMigrate(&oi.OpenKnowledgePolicy{}))
	integration = newOctoIntegrationPort(db, nil)
	open, err := integration.ResolveOpenScope(ctx, conn, "c", "agent", "bot", "", true)
	require.NoError(t, err)
	require.Nil(t, open)
	conn.OpenKnowledgeRevision = "stale"
	open, err = integration.ResolveOpenScope(ctx, conn, "c", "agent", "bot", "", true)
	require.Nil(t, open)
	require.ErrorIs(t, err, oi.ErrInvalid)
	require.ErrorIs(t, err, im.ErrOctoInvalid)
	_, err = integration.CheckDMFriend(ctx, conn, "u")
	require.ErrorIs(t, err, oi.ErrEncryption)
	require.ErrorIs(t, err, im.ErrOctoEncryption)
}
