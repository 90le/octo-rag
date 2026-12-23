package im

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestOctoSessionRejectsStaleAdapterIdentity(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "sessions.db")), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	for _, sql := range []string{
		`CREATE TABLE im_channel_sessions (id TEXT PRIMARY KEY, platform TEXT, user_id TEXT, chat_id TEXT,
 thread_id TEXT, session_id TEXT, tenant_id INTEGER, agent_id TEXT, im_channel_id TEXT, status TEXT,
 metadata TEXT, created_at DATETIME, updated_at DATETIME, deleted_at DATETIME)`,
		`CREATE TABLE im_channels(id TEXT PRIMARY KEY, tenant_id INTEGER, platform TEXT,
 credentials TEXT, deleted_at DATETIME)`,
		`CREATE TABLE audit_logs(id INTEGER PRIMARY KEY, tenant_id INTEGER, action TEXT, target_type TEXT,
 target_id TEXT, target_user_id TEXT, outcome TEXT)`,
		`CREATE TABLE sessions(id TEXT PRIMARY KEY, deleted_at DATETIME)`,
		`INSERT INTO im_channels VALUES ('channel',1,'octo','{"account_id":"a","bot_uid":"b"}',NULL)`,
	} {
		require.NoError(t, db.Exec(sql).Error)
	}
	migration, err := os.ReadFile("../../migrations/sqlite/000052_im_channel_web_owners.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(migration)).Error)
	svc := &Service{db: db, sessionService: &octoSessionService{}}
	msg := &IncomingMessage{
		Platform: "octo", UserID: "user", ChatType: ChatTypeDirect,
		octoIdentity: []byte(`{"account_id":"a","bot_uid":"b"}`),
		executionScope: &ExecutionScope{
			AccountID: "a", ScopeID: "dm:user", KnowledgeBaseIDs: []string{"kb"}, Revision: "v1",
		},
	}
	require.NoError(t, db.Table("im_channels").Select("owner_identity_generation").
		Where("id = ?", "channel").Scan(&msg.octoIdentityGeneration).Error)
	require.Empty(t, msg.octoIdentityGeneration, "a row present before the migration keeps the empty default")
	first, err := svc.resolveUserSession(context.Background(), msg, 1, "agent", "channel")
	require.NoError(t, err)
	again, err := svc.resolveUserSession(context.Background(), msg, 1, "agent", "channel")
	require.NoError(t, err)
	require.Equal(t, first.SessionID, again.SessionID)
	require.NoError(t, db.Exec(`UPDATE im_channels SET credentials='{"account_id":"new","bot_uid":"b"}'`).Error)
	_, err = svc.resolveUserSession(context.Background(), msg, 1, "agent", "channel")
	require.ErrorIs(t, err, ErrScopeDenied)
	msg.octoIdentity = []byte(`{"account_id":"new","bot_uid":"b"}`)
	msg.executionScope.AccountID = "new"
	_, err = svc.resolveUserSession(context.Background(), msg, 1, "agent", "channel")
	require.ErrorIs(t, err, ErrScopeDenied, "the old empty generation cannot be reused after credential rotation")
	require.NoError(t, db.Table("im_channels").Select("owner_identity_generation").
		Where("id = ?", "channel").Scan(&msg.octoIdentityGeneration).Error)
	require.NotEmpty(t, msg.octoIdentityGeneration)
	next, err := svc.resolveUserSession(context.Background(), msg, 1, "agent", "channel")
	require.NoError(t, err)
	require.NotEqual(t, first.SessionID, next.SessionID)
	require.NoError(t, db.Exec(`UPDATE im_channels SET credentials='{"account_id":"a","bot_uid":"b"}'`).Error)
	msg.octoIdentity = []byte(`{"account_id":"a","bot_uid":"b"}`)
	msg.executionScope.AccountID = "a"
	msg.octoIdentityGeneration = ""
	_, err = svc.resolveUserSession(context.Background(), msg, 1, "agent", "channel")
	require.ErrorIs(t, err, ErrScopeDenied)
	require.NoError(t, db.Table("im_channels").Select("owner_identity_generation").
		Where("id = ?", "channel").Scan(&msg.octoIdentityGeneration).Error)
	third, err := svc.resolveUserSession(context.Background(), msg, 1, "agent", "channel")
	require.NoError(t, err)
	require.NotEqual(t, first.SessionID, third.SessionID)
	oldGeneration := msg.octoIdentityGeneration
	require.NoError(t, db.Exec(`DELETE FROM im_channels WHERE id='channel'`).Error)
	require.NoError(t, db.Exec(`INSERT INTO im_channels(id,tenant_id,platform,credentials)
 VALUES ('channel',1,'octo','{"account_id":"a","bot_uid":"b"}')`).Error)
	_, err = svc.resolveUserSession(context.Background(), msg, 1, "agent", "channel")
	require.ErrorIs(t, err, ErrScopeDenied)
	require.NoError(t, db.Table("im_channels").Select("owner_identity_generation").
		Where("id = ?", "channel").Scan(&msg.octoIdentityGeneration).Error)
	require.NotEqual(t, oldGeneration, msg.octoIdentityGeneration)
	_, err = svc.resolveUserSession(context.Background(), msg, 1, "agent", "channel")
	require.NoError(t, err)
}

func TestOctoMigratedEmptyGenerationUpgradesLegacyMapping(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "migrated-sessions.db")), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	for _, sql := range []string{
		`CREATE TABLE im_channel_sessions (id TEXT PRIMARY KEY, platform TEXT, user_id TEXT, chat_id TEXT,
 thread_id TEXT, session_id TEXT, tenant_id INTEGER, agent_id TEXT, im_channel_id TEXT, status TEXT,
 metadata TEXT, created_at DATETIME, updated_at DATETIME, deleted_at DATETIME)`,
		`CREATE TABLE im_channels(id TEXT PRIMARY KEY, tenant_id INTEGER, platform TEXT,
 credentials TEXT, deleted_at DATETIME)`,
		`CREATE TABLE audit_logs(id INTEGER PRIMARY KEY, tenant_id INTEGER, action TEXT, target_type TEXT,
 target_id TEXT, target_user_id TEXT, outcome TEXT)`,
		`CREATE TABLE sessions(id TEXT PRIMARY KEY, tenant_id INTEGER, deleted_at DATETIME)`,
		`INSERT INTO im_channels VALUES ('channel',1,'octo','{"account_id":"a","bot_uid":"b"}',NULL)`,
		`INSERT INTO sessions VALUES ('legacy-session',1,NULL)`,
	} {
		require.NoError(t, db.Exec(sql).Error)
	}
	scope := &ExecutionScope{
		AccountID: "a", ScopeID: "dm:user", KnowledgeBaseIDs: []string{"kb"}, Revision: "legacy-v1",
	}
	require.NoError(t, db.Exec(
		`INSERT INTO im_channel_sessions
		 (id,platform,user_id,chat_id,thread_id,session_id,tenant_id,agent_id,im_channel_id,status,metadata,created_at,updated_at)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`,
		"legacy-mapping", "octo", "user", "", "", "legacy-session", 1, "agent", "channel", "active",
		[]byte(sessionScopeMetadata(scope)),
	).Error)
	migration, err := os.ReadFile("../../migrations/sqlite/000052_im_channel_web_owners.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(migration)).Error)
	var generation string
	require.NoError(t, db.Table("im_channels").Select("owner_identity_generation").
		Where("id = ?", "channel").Scan(&generation).Error)
	require.Empty(t, generation)

	svc := &Service{db: db, sessionService: &octoSessionService{}}
	msg := &IncomingMessage{
		Platform: "octo", UserID: "user", ChatType: ChatTypeDirect,
		octoIdentity: []byte(`{"account_id":"a","bot_uid":"b"}`), octoIdentityGeneration: generation,
		executionScope: scope,
	}
	got, err := svc.resolveUserSession(context.Background(), msg, 1, "agent", "channel")
	require.NoError(t, err)
	require.Equal(t, "legacy-mapping", got.ID)
	require.Equal(t, "legacy-session", got.SessionID)
	var metadata map[string]any
	require.NoError(t, json.Unmarshal(got.Metadata, &metadata))
	require.Equal(t, "2", metadata["version"])
	require.NotEmpty(t, metadata["stable_identity"])

	// Rotating credentials changes the live generation and retires the old
	// mapping. A stale empty generation cannot revive it or inherit the new
	// identity, even with new credentials.
	require.NoError(t, db.Exec(`UPDATE im_channels SET credentials='{"account_id":"new","bot_uid":"b"}'`).Error)
	_, err = svc.resolveUserSession(context.Background(), msg, 1, "agent", "channel")
	require.ErrorIs(t, err, ErrScopeDenied)
	msg.octoIdentity = []byte(`{"account_id":"new","bot_uid":"b"}`)
	msg.executionScope.AccountID = "new"
	_, err = svc.resolveUserSession(context.Background(), msg, 1, "agent", "channel")
	require.ErrorIs(t, err, ErrScopeDenied)
	require.NoError(t, db.Table("im_channels").Select("owner_identity_generation").
		Where("id = ?", "channel").Scan(&msg.octoIdentityGeneration).Error)
	require.NotEmpty(t, msg.octoIdentityGeneration)
	next, err := svc.resolveUserSession(context.Background(), msg, 1, "agent", "channel")
	require.NoError(t, err)
	require.NotEqual(t, got.ID, next.ID)
	require.NotEqual(t, got.SessionID, next.SessionID)
}
