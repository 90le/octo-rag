package repository

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func newArtifactCenterDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := newArtifactTestDB(t)
	sql, err := os.ReadFile("../../../migrations/sqlite/000090_octo_artifact_center.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(sql)).Error)
	require.NoError(t, db.Exec("ALTER TABLE im_channel_sessions ADD COLUMN metadata TEXT DEFAULT '{}'").Error)
	return db
}

func TestArtifactCenterBookmarksAndVersions(t *testing.T) {
	db := newArtifactCenterDB(t)
	r := &messageRepository{db: db}
	ctx := t.Context()
	t.Setenv("OCTO_RAG_ARTIFACT_RETENTION_DAYS", "13")
	now := time.Now().UTC().Add(time.Minute).Truncate(time.Second)
	sid := createSession(t, db, &types.Session{TenantID: 7, UserID: "alice", Title: "Review_1"})
	makeVersion := func(name string, created time.Time) types.ArtifactCoordinate {
		t.Helper()
		a := testArtifact(name, "/work/version", created)
		a.ContentHash = name
		msg, err := r.CreateMessage(ctx, &types.Message{SessionID: sid, RequestID: "task", Role: "assistant", AgentID: "writer", Artifacts: types.MessageArtifacts{a}})
		require.NoError(t, err)
		return types.ArtifactCoordinate{SessionID: sid, MessageID: msg.ID, Index: 0}
	}
	first := makeVersion("original.pptx", now.Add(-time.Hour))
	next := makeVersion("next.pptx", now)
	fetch := func(f types.ArtifactCenterFilter, n int) []*types.ArtifactLibraryItem {
		t.Helper()
		rows, count, err := r.ListArtifactLibrary(ctx, &types.ArtifactLibraryQuery{
			TenantID: 7, UserID: "alice", WebOwnerID: "alice", Center: &f, PageSize: 20,
		})
		require.NoError(t, err)
		require.Len(t, rows, n)
		require.EqualValues(t, n, count)
		return rows
	}
	row := fetch(types.ArtifactCenterFilter{Task: "Review_", AgentID: "writer"}, 1)[0]
	require.Equal(t, next.MessageID, row.MessageID)
	require.Equal(t, 2, row.VersionCount)
	require.NotNil(t, row.RetainUntil)
	require.True(t, row.RetainUntil.Equal(now.AddDate(0, 0, 13)))
	require.Nil(t, row.ExpiresAt)
	require.Equal(t, "saved", row.DeliveryState)
	require.False(t, *row.Favorite)
	fetch(types.ArtifactCenterFilter{AgentID: "other"}, 0)
	fetch(types.ArtifactCenterFilter{Task: "ReviewX"}, 0)
	fetch(types.ArtifactCenterFilter{From: now.Add(time.Second)}, 0)
	fetch(types.ArtifactCenterFilter{DeliveryState: "sent"}, 0)
	history := fetch(types.ArtifactCenterFilter{Task: "task", Anchor: &next}, 2)
	require.Nil(t, history[1].RetainUntil)
	require.Equal(t, first.MessageID, history[1].MessageID)
	require.ErrorIs(t, r.SetArtifactFavorite(ctx, 7, "other", next, true), gorm.ErrRecordNotFound)
	require.ErrorIs(t, r.SetArtifactFavorite(ctx, 8, "alice", next, true), gorm.ErrRecordNotFound)
	for range 2 {
		require.NoError(t, r.SetArtifactFavorite(ctx, 7, "alice", next, true))
	}
	require.Nil(t, fetch(types.ArtifactCenterFilter{Favorite: true}, 1)[0].RetainUntil)
	require.NoError(t, r.SetArtifactFavorite(ctx, 7, "alice", next, false))
	fetch(types.ArtifactCenterFilter{Favorite: true}, 0)
	require.NoError(t, r.SetArtifactFavorite(ctx, 7, "alice", first, true))
	require.Equal(t, first.MessageID, fetch(types.ArtifactCenterFilter{Favorite: true}, 1)[0].MessageID)
	require.NoError(t, db.Exec("UPDATE messages SET deleted_at=CURRENT_TIMESTAMP WHERE id=?", first.MessageID).Error)
	fetch(types.ArtifactCenterFilter{Anchor: &first}, 0)
	fetch(types.ArtifactCenterFilter{Favorite: true}, 0)
	require.ErrorIs(t, r.SetArtifactFavorite(ctx, 7, "alice", first, true), gorm.ErrRecordNotFound)
}

func TestArtifactCenterChannelReceipt(t *testing.T) {
	db := newArtifactCenterDB(t)
	r := &messageRepository{db: db}
	ctx := t.Context()
	for _, sql := range []string{
		"CREATE TABLE im_channel_web_owners (tenant_id integer, im_channel_id text,web_user_id text,deleted_at datetime)",
		"CREATE TABLE im_channels (id text,tenant_id integer,platform text,deleted_at datetime)",
		"CREATE TABLE tenant_members (tenant_id integer,user_id text,status text,deleted_at datetime)",
		"CREATE TABLE users (id text,is_active boolean,deleted_at datetime)",
		"INSERT INTO im_channels VALUES ('channel',7,'octo',NULL)",
		"INSERT INTO users VALUES ('alice',1,NULL)",
		"INSERT INTO tenant_members VALUES (7,'alice','active',NULL)",
		"INSERT INTO im_channel_web_owners VALUES (7,'channel','alice',NULL)",
	} {
		require.NoError(t, db.Exec(sql).Error)
	}
	sid := createSession(t, db, &types.Session{TenantID: 7})
	require.NoError(t, db.Create(&testIMChannelSession{ID: "mapping", SessionID: sid, TenantID: 7, Platform: "octo", IMChannelID: "channel"}).Error)
	a := testArtifact("one.pptx", "/x", time.Now())
	a.ContentHash = "hash"
	msg, err := r.CreateMessage(ctx, &types.Message{SessionID: sid, Role: "assistant", Artifacts: types.MessageArtifacts{a}})
	require.NoError(t, err)
	addr := types.ArtifactCoordinate{SessionID: sid, MessageID: msg.ID}
	q := &types.ArtifactLibraryQuery{TenantID: 7, UserID: "alice", WebOwnerID: "alice", Source: "channel", Center: &types.ArtifactCenterFilter{}}
	rows := []types.MessageArtifactRecord{{MessageID: msg.ID}}
	for _, tc := range []struct {
		staged            bool
		hash, state, want string
	}{
		{true, "hash", "sent", "staged"},
		{false, "hash", "sent", "sent"},
		{false, "changed", "sent", "unknown"},
		{false, "hash", "saved", "saved"},
		{false, "changed", "saved", "unknown"},
		{true, "hash", "saved", "staged"},
		{false, "hash", "unexpected", "unknown"},
	} {
		data, err := json.Marshal([]any{map[string]any{"Staged": tc.staged, "Message": msg.ID, "States": []string{tc.state}, "Hashes": []string{tc.hash}, "Expires": 42424242}})
		require.NoError(t, err)
		meta, err := json.Marshal(map[string]string{"octo_output_pointers_v1": string(data)})
		require.NoError(t, err)
		require.NoError(t, db.Exec("UPDATE im_channel_sessions SET metadata=?", string(meta)).Error)
		q.Center.DeliveryState = tc.want
		items, count, err := r.ListArtifactLibrary(ctx, q)
		require.NoError(t, err)
		require.EqualValues(t, 1, count)
		require.Equal(t, tc.want, items[0].DeliveryState)
		require.Equal(t, tc.staged, protectStagedArtifacts(db, "mapping", rows) != nil)
		if tc.hash == "hash" {
			require.EqualValues(t, 42424242, items[0].ExpiresAt.Unix())
		} else {
			require.Nil(t, items[0].ExpiresAt)
		}
	}
	for _, hold := range []time.Duration{-time.Minute, time.Minute} {
		receipts := []any{map[string]any{"State": "pending", "Until": time.Now().Add(hold).Unix()}}
		payload, err := json.Marshal([]any{map[string]any{"Message": msg.ID, "Resends": receipts}})
		require.NoError(t, err)
		meta, err := json.Marshal(map[string]string{"octo_output_pointers_v1": string(payload)})
		require.NoError(t, err)
		require.NoError(t, db.Exec("UPDATE im_channel_sessions SET metadata=?", string(meta)).Error)
		require.Equal(t, hold > 0, protectStagedArtifacts(db, "mapping", rows) != nil)
	}
	require.NoError(t, r.SetArtifactFavorite(ctx, 7, "alice", addr, true))
	require.NoError(t, db.Exec("UPDATE im_channel_web_owners SET deleted_at=CURRENT_TIMESTAMP").Error)
	q.Center.Favorite = true
	_, total, err := r.ListArtifactLibrary(ctx, q)
	require.NoError(t, err)
	require.Zero(t, total)
	require.ErrorIs(t, r.SetArtifactFavorite(ctx, 7, "alice", addr, true), gorm.ErrRecordNotFound)
}

// Reuse the existing isolated PostgreSQL delete fixture, including its live
// ownership grants and rollback. Exercise PG-specific extraction from JSONB.
func testPostgresArtifactCenter(t *testing.T, tx *gorm.DB) {
	t.Helper()
	migration, err := os.ReadFile("../../../migrations/versioned/000174_octo_artifact_center.up.sql")
	require.NoError(t, err)
	require.NoError(t, tx.Exec(string(migration)).Error)
	for _, sql := range []string{
		"ALTER TABLE sessions ADD COLUMN kind TEXT DEFAULT '', ADD COLUMN user_id TEXT, ADD COLUMN description TEXT DEFAULT '', ADD COLUMN title TEXT DEFAULT ''",
		"ALTER TABLE messages ADD COLUMN request_id TEXT DEFAULT '', ADD COLUMN agent_id TEXT DEFAULT '', ADD COLUMN created_at TIMESTAMPTZ DEFAULT now()",
		"ALTER TABLE im_channel_sessions ADD COLUMN metadata JSONB DEFAULT '{}', ADD COLUMN agent_id TEXT DEFAULT ''",
		"UPDATE message_artifacts SET content_hash='hash' WHERE message_id='m1'",
		`UPDATE im_channel_sessions SET metadata=jsonb_build_object('octo_output_pointers_v1','[{"Message":"m1","Hashes":["hash"],"States":["sent"],"Expires":123456}]'::text)`,
	} {
		require.NoError(t, tx.Exec(sql).Error)
	}
	r := &messageRepository{db: tx}
	coord := types.ArtifactCoordinate{SessionID: "session", MessageID: "m1"}
	require.NoError(t, r.SetArtifactFavorite(t.Context(), 7, "alice", coord, true))
	items, n, err := r.ListArtifactLibrary(t.Context(), &types.ArtifactLibraryQuery{
		TenantID: 7, UserID: "alice", WebOwnerID: "alice", Center: &types.ArtifactCenterFilter{Anchor: &coord, Favorite: true, DeliveryState: "sent"},
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	require.EqualValues(t, 123456, items[0].ExpiresAt.Unix())
	require.True(t, *items[0].Favorite)
}
