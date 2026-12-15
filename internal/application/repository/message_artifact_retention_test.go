package repository

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestPurgeExpiredArtifactsRespectsProtectionAndNotice(t *testing.T) {
	db := newArtifactCenterDB(t)
	r := &messageRepository{db: db}
	ctx := t.Context()

	t.Setenv("OCTO_RAG_ARTIFACT_RETENTION_DAYS", "30")
	t.Setenv("OCTO_RAG_ARTIFACT_EXPIRY_NOTICE_DAYS", "7")

	now := time.Now().UTC().Truncate(time.Second)
	startsAt := now.AddDate(0, 0, -40)
	require.NoError(t, db.Exec("UPDATE octo_artifact_retention SET starts_at = ? WHERE id = 1", startsAt).Error)

	// Setup minimal IM tables used by listArtifactCenter and protectStagedArtifacts checks.
	for _, sql := range []string{
		"CREATE TABLE im_channel_web_owners (tenant_id integer, im_channel_id text, web_user_id text, deleted_at datetime)",
		"CREATE TABLE im_channels (id text, tenant_id integer, platform text, deleted_at datetime)",
		"CREATE TABLE tenant_members (tenant_id integer, user_id text, status text, deleted_at datetime)",
		"CREATE TABLE users (id text, is_active boolean, deleted_at datetime)",
		"INSERT INTO im_channels VALUES ('channel', 7, 'octo', NULL)",
		"INSERT INTO users VALUES ('alice', 1, NULL)",
		"INSERT INTO tenant_members VALUES (7, 'alice', 'active', NULL)",
		"INSERT INTO im_channel_web_owners VALUES (7, 'channel', 'alice', NULL)",
	} {
		require.NoError(t, db.Exec(sql).Error)
	}

	sid := createSession(t, db, &types.Session{TenantID: 7, UserID: "alice", Title: "Retention"})
	chanSid := createSession(t, db, &types.Session{TenantID: 7})
	require.NoError(t, db.Create(&testIMChannelSession{
		ID: "map-staged", SessionID: chanSid, TenantID: 7, Platform: "octo", IMChannelID: "channel",
	}).Error)

	makeWebArtifact := func(name string, created time.Time) types.ArtifactCoordinate {
		t.Helper()
		a := testArtifact(name, "/work/"+name, created)
		a.ContentHash = "hash-" + name
		msg, err := r.CreateMessage(ctx, &types.Message{
			SessionID: sid, Role: "assistant", Artifacts: types.MessageArtifacts{a},
		})
		require.NoError(t, err)
		return types.ArtifactCoordinate{SessionID: sid, MessageID: msg.ID, Index: 0}
	}

	// 1. Pre-migration legacy row (before starts_at): never purged.
	legacy := makeWebArtifact("legacy.pdf", startsAt.Add(-24*time.Hour))
	// 2. Expired ordinary row: should be purged.
	expired := makeWebArtifact("expired.pdf", startsAt.Add(24*time.Hour))
	// 3. Favorited expired row: never purged.
	fav := makeWebArtifact("fav.pdf", startsAt.Add(48*time.Hour))
	require.NoError(t, r.SetArtifactFavorite(ctx, 7, "alice", fav, true))
	// 4. Expiring soon (27 days old -> 3 days remaining, within 7-day notice window): kept + expiring_soon=true.
	// 5. Fresh row (5 days old -> 25 days remaining): kept + expiring_soon=false.
	expiringSoon := makeWebArtifact("soon.pdf", now.AddDate(0, 0, -27))
	fresh := makeWebArtifact("fresh.pdf", now.AddDate(0, 0, -5))

	// 6. Staged channel row that is older than retentionDays: protected while Staged=true.
	stagedArt := testArtifact("staged.pdf", "/chan/staged", startsAt.Add(36*time.Hour))
	stagedArt.ContentHash = "hash-staged"
	stagedMsg, err := r.CreateMessage(ctx, &types.Message{
		SessionID: chanSid, Role: "assistant", Artifacts: types.MessageArtifacts{stagedArt},
	})
	require.NoError(t, err)

	// 7. Failed-delivery channel row within 30 days: must NOT be purged early (same 30d window).
	failedRecentSid := createSession(t, db, &types.Session{TenantID: 7})
	require.NoError(t, db.Create(&testIMChannelSession{
		ID: "map-failed", SessionID: failedRecentSid, TenantID: 7, Platform: "octo", IMChannelID: "channel",
	}).Error)
	failedArt := testArtifact("failed-recent.pdf", "/chan/failed", now.AddDate(0, 0, -10))
	failedArt.ContentHash = "hash-failed"
	failedMsg, err := r.CreateMessage(ctx, &types.Message{
		SessionID: failedRecentSid, Role: "assistant", Artifacts: types.MessageArtifacts{failedArt},
	})
	require.NoError(t, err)

	writeMeta := func(mappingID, msgID, hash, state string, staged bool) {
		t.Helper()
		ptr, err := json.Marshal([]any{map[string]any{
			"Staged": staged, "Message": msgID, "States": []string{state}, "Hashes": []string{hash},
		}})
		require.NoError(t, err)
		meta, err := json.Marshal(map[string]string{"octo_output_pointers_v1": string(ptr)})
		require.NoError(t, err)
		require.NoError(t, db.Exec("UPDATE im_channel_sessions SET metadata = ? WHERE id = ?", string(meta), mappingID).Error)
	}
	writeMeta("map-staged", stagedMsg.ID, "hash-staged", "sent", true)
	writeMeta("map-failed", failedMsg.ID, "hash-failed", "failed", false)

	// Verify ExpiringSoon projection BEFORE purge.
	rows, _, err := r.ListArtifactLibrary(ctx, &types.ArtifactLibraryQuery{
		TenantID: 7, UserID: "alice", WebOwnerID: "alice", Center: &types.ArtifactCenterFilter{}, PageSize: 20,
	})
	require.NoError(t, err)
	byMsg := map[string]*types.ArtifactLibraryItem{}
	for _, row := range rows {
		byMsg[row.MessageID] = row
	}
	require.True(t, byMsg[expiringSoon.MessageID].ExpiringSoon)
	require.NotNil(t, byMsg[expired.MessageID].RetainUntil)
	require.False(t, byMsg[expired.MessageID].ExpiringSoon)
	require.False(t, byMsg[fresh.MessageID].ExpiringSoon)
	require.False(t, byMsg[fav.MessageID].ExpiringSoon)
	require.False(t, byMsg[legacy.MessageID].ExpiringSoon)

	// Run retention purge at `now`: only `expired` should be tombstoned!
	purged, err := r.PurgeExpiredArtifacts(ctx, now, 30, 50)
	require.NoError(t, err)
	require.Equal(t, 1, purged)

	assertDeleted := func(msgID string, wantDeleted bool) {
		t.Helper()
		var rec types.MessageArtifactRecord
		require.NoError(t, db.Where("message_id = ?", msgID).Take(&rec).Error)
		require.Equal(t, wantDeleted, rec.DeletedAt != nil, "msgID=%s", msgID)
	}
	assertDeleted(expired.MessageID, true)
	assertDeleted(legacy.MessageID, false)
	assertDeleted(fav.MessageID, false)
	assertDeleted(expiringSoon.MessageID, false)
	assertDeleted(fresh.MessageID, false)
	assertDeleted(stagedMsg.ID, false)
	assertDeleted(failedMsg.ID, false)

	// Once staged flag clears, the older channel artifact becomes eligible for purge;
	// running past failedRecent's 30-day window also cleans up the failed delivery.
	writeMeta("map-staged", stagedMsg.ID, "hash-staged", "sent", false)
	purged, err = r.PurgeExpiredArtifacts(ctx, now, 30, 50)
	require.NoError(t, err)
	require.Equal(t, 1, purged)
	assertDeleted(stagedMsg.ID, true)
}
