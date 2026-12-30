package repository

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/Tencent/WeKnora/internal/types"
)

// migrateUsers creates the columns soft-delete and the owner lock need.
// AutoMigrate of types.User can fail on SQLite when the jsonb default is
// rejected; the fallback is the same NOT NULL columns the model requires.
func migrateUsers(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.AutoMigrate(&types.User{}); err == nil {
		return
	}
	require.NoError(t, db.Exec(`
		CREATE TABLE IF NOT EXISTS users (
			id varchar(36) PRIMARY KEY,
			username varchar(100) NOT NULL,
			email varchar(255) NOT NULL,
			password_hash varchar(255) NOT NULL,
			avatar varchar(500),
			tenant_id integer,
			is_active numeric,
			can_access_all_tenants numeric,
			is_system_admin numeric,
			preferences text NOT NULL DEFAULT '{}',
			created_at datetime,
			updated_at datetime,
			deleted_at datetime
		)
	`).Error)
}

func TestSessionCreateAndForkRejectSoftDeletedWebUser(t *testing.T) {
	sessions, db := newSessionRepositoryForForkTest(t)
	migrateUsers(t, db)
	ctx := context.Background()
	id := uuid.NewString()
	require.NoError(t, db.Exec("INSERT INTO users (id, username, email, password_hash) VALUES (?, 'test', 'test@example.com', '')", id).Error)
	require.NoError(t, NewUserRepository(db).DeleteUser(ctx, id))
	_, err := sessions.Create(ctx, &types.Session{TenantID: 7, UserID: id})
	require.ErrorIs(t, err, errWebUserDeleted)
	require.ErrorIs(t, sessions.CreateForked(ctx, &types.Session{ID: uuid.NewString(), TenantID: 7, UserID: id}, nil), errWebUserDeleted)
	require.Zero(t, countSessions(t, db, id))
}

func TestSessionCreateAllowsANonCanonicalOwnerWithNoUsersRow(t *testing.T) {
	// No users table at all: a non-UUID owner must not query it.
	dsn := fmt.Sprintf("file:%s?mode=memory&cache=shared&_busy_timeout=5000", uuid.NewString())
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	require.NoError(t, err)
	require.NoError(t, db.AutoMigrate(&types.Session{}))
	sessions := NewSessionRepository(db)

	created, err := sessions.Create(context.Background(), &types.Session{
		TenantID: 7, UserID: "u-1", Title: "plain",
	})
	require.NoError(t, err)
	require.NotEmpty(t, created.ID)
	require.Equal(t, int64(1), countSessions(t, db, "u-1"))
}

func countSessions(t *testing.T, db *gorm.DB, userID string) int64 {
	t.Helper()
	var n int64
	require.NoError(t, db.Model(&types.Session{}).Where("user_id = ?", userID).Count(&n).Error)
	return n
}
