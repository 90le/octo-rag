package im

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestOctoPrivatePreviewAndHotSave(t *testing.T) {
	ctx := context.Background()
	db := newLifecycleTestDB(t)
	require.NoError(t, db.AutoMigrate(&octointegration.Connection{}))
	require.NoError(t, db.Exec("CREATE TABLE knowledge_bases (id TEXT, tenant_id INTEGER, deleted_at DATETIME, im_visibility TEXT NOT NULL DEFAULT 'restricted', is_temporary BOOLEAN NOT NULL DEFAULT FALSE)").Error)
	require.NoError(t, db.Exec("INSERT INTO knowledge_bases(id,tenant_id,deleted_at) VALUES ('kb', 1, NULL), ('foreign', 2, NULL)").Error)
	require.NoError(t, db.Create(&octointegration.Connection{
		TenantID: 1, AccountID: "account", Token: "encrypted-fixture",
		VerifiedIdentity: types.JSON(`{"bot_uid":"bot","owner_uid":"owner"}`),
	}).Error)
	channel := &IMChannel{
		ID: "channel", TenantID: 1, AgentID: "agent", Platform: "octo", Enabled: true, KnowledgeBaseID: "kb",
		Mode: "websocket", SessionMode: "user",
		Credentials: Credentials(`{"account_id":"account","bot_uid":"bot","allowed_dm_uids":["peer","owner"],
			"allowed_bot_uids":["group-bot"],"allow_sandbox_shell":true}`),
	}
	require.NoError(t, db.Create(channel).Error)
	counters := &lifecycleFactoryCounters{}
	svc := newLifecycleTestService(db, nil, "octo-private-test")
	svc.RegisterAdapterFactory("octo", counters.factory())
	t.Cleanup(svc.Stop)
	require.NoError(t, svc.StartChannel(channel))
	original, err := svc.GetChannelByIDAndTenant(channel.ID, 1)
	require.NoError(t, err)
	legacyConfig, err := ParseCredentials(original.Credentials)
	require.NoError(t, err)
	legacy, err := ReadOctoPrivatePolicy(original, legacyConfig)
	require.NoError(t, err)
	require.Equal(t, "allowed", legacy.Decision("peer", "", nil))
	require.True(t, legacy.Tools.Shell)

	next := *original
	next.Credentials = Credentials(`{"account_id":"account","bot_uid":"bot","allowed_dm_uids":[],
		"dm_access_mode":"creator_only","dm_allowlist_uids":["peer","owner"],"blocked_dm_uids":["owner"],
		"allowed_bot_uids":["group-bot"],"allow_sandbox_shell":true,"dm_knowledge_base_ids":["kb"],
		"dm_tools":{"allow_file_delivery":false,"allow_sandbox_shell":false,
			"allow_sandbox_skills":false,"allow_generated_files":false}}`)
	preview, err := svc.OctoPrivatePolicyPreview(ctx, original, &next, "owner")
	require.NoError(t, err)
	require.Equal(t, "blocked", preview.Decision)
	require.Equal(t, "not_creator", preview.Policy.Decision("peer", preview.OwnerUID, nil))
	require.Equal(t, "allowed", legacy.Decision("owner", preview.OwnerUID, nil))
	require.Empty(t, preview.Problem)
	require.NotEmpty(t, preview.Token)
	require.ErrorIs(t, svc.PrepareOctoPrivateSave(ctx, original, &next, ""), ErrOctoPrivatePreview)

	tampered := next
	tampered.Credentials = Credentials(`{"account_id":"account","bot_uid":"bot","dm_access_mode":"allowlist",
		"dm_allowlist_uids":["peer"],"dm_knowledge_base_ids":["kb"]}`)
	require.ErrorIs(t, svc.PrepareOctoPrivateSave(ctx, original, &tampered, preview.Token), ErrOctoPrivatePreview)
	tampered.Credentials = Credentials(`{"account_id":"account","bot_uid":"bot","dm_access_mode":"creator_only",
		"dm_knowledge_base_ids":["foreign"]}`)
	foreign, err := svc.OctoPrivatePolicyPreview(ctx, original, &tampered, "owner")
	require.NoError(t, err)
	require.Equal(t, "invalid_knowledge", foreign.Decision)
	require.Empty(t, foreign.Token)

	require.NoError(t, svc.PrepareOctoPrivateSave(ctx, original, &next, preview.Token))
	require.NoError(t, svc.UpdateChannel(&next))
	svc.reloadChannelFromDB(channel.ID, "test replica reload")
	require.EqualValues(t, 1, counters.starts.Load())
	require.Zero(t, counters.stops.Load())
	saved, err := svc.GetChannelByIDAndTenant(channel.ID, 1)
	require.NoError(t, err)
	stored, err := ParseCredentials(saved.Credentials)
	require.NoError(t, err)
	require.Empty(t, stored["allowed_dm_uids"], "rollback readers fail closed")
	require.Equal(t, []any{"group-bot"}, stored["allowed_bot_uids"])
	require.True(t, GetExplicitBool(stored, "allow_sandbox_shell"), "group tool grant retained")
	after, err := ReadOctoPrivatePolicy(saved, stored)
	require.NoError(t, err)
	require.Equal(t, []string{"owner", "peer"}, after.AllowedUIDs)
	require.False(t, after.Tools.Shell)
	require.ErrorIs(t, svc.PrepareOctoPrivateSave(ctx, saved, &next, preview.Token), ErrOctoPrivatePreview)
	require.ErrorIs(t, svc.UpdateChannel(original), ErrOctoPrivatePreview, "stale row cannot overwrite the policy")

	friends := *saved
	friends.Credentials = Credentials(`{"account_id":"account","bot_uid":"bot","allowed_dm_uids":[],
		"dm_access_mode":"creator_and_friends","dm_allowlist_uids":["peer","owner"],
		"blocked_dm_uids":["owner"],"dm_knowledge_base_ids":["kb"],
		"allowed_bot_uids":["group-bot"],"allow_sandbox_shell":true,
		"dm_tools":{"allow_file_delivery":false,"allow_sandbox_shell":false,
			"allow_sandbox_skills":false,"allow_generated_files":false}}`)
	var calls int
	var isFriend bool
	var lookupErr error
	checker := func(_ context.Context, connection OctoConnectionInfo, uid string) (bool, error) {
		calls++
		require.Equal(t, "account", connection.AccountID)
		require.Equal(t, "outside-list", uid)
		return isFriend, lookupErr
	}
	blocked, err := svc.previewOctoPrivatePolicy(ctx, saved, &friends, "owner", checker)
	require.NoError(t, err)
	require.Equal(t, "blocked", blocked.Decision)
	require.Zero(t, calls, "blacklist wins before the platform lookup")
	isFriend = true
	allowed, err := svc.previewOctoPrivatePolicy(ctx, saved, &friends, "outside-list", checker)
	require.NoError(t, err)
	require.Equal(t, "allowed", allowed.Decision)
	isFriend = false
	revoked, err := svc.previewOctoPrivatePolicy(ctx, saved, &friends, "outside-list", checker)
	require.NoError(t, err)
	require.Equal(t, "not_friend", revoked.Decision)
	lookupErr = errors.New("test network failure")
	failed, err := svc.previewOctoPrivatePolicy(ctx, saved, &friends, "outside-list", checker)
	require.NoError(t, err)
	require.Equal(t, "friend_unavailable", failed.Decision)
	require.Equal(t, 3, calls)
	require.NoError(t, svc.PrepareOctoPrivateSave(ctx, saved, &friends, allowed.Token))
	require.NoError(t, svc.UpdateChannel(&friends))
	svc.reloadChannelFromDB(channel.ID, "friends-mode replica reload")
	require.EqualValues(t, 1, counters.starts.Load())
	require.Zero(t, counters.stops.Load())
	savedFriends, err := svc.GetChannelByIDAndTenant(channel.ID, 1)
	require.NoError(t, err)
	storedFriends, err := ParseCredentials(savedFriends.Credentials)
	require.NoError(t, err)
	require.Equal(t, "creator_and_friends", storedFriends["dm_access_mode"])
	require.Equal(t, []any{"owner", "peer"}, storedFriends["dm_allowlist_uids"])
	require.Equal(t, []any{"group-bot"}, storedFriends["allowed_bot_uids"])
}

func TestOctoPrivatePreviewTenantPublic(t *testing.T) {
	ctx := t.Context()
	db := newLifecycleTestDB(t)
	require.NoError(t, db.AutoMigrate(&octointegration.Connection{}))
	require.NoError(t, db.Create(&octointegration.Connection{TenantID: 1, AccountID: "account", Token: "fixture", VerifiedIdentity: types.JSON(`{"bot_uid":"bot","owner_uid":"owner"}`)}).Error)
	require.NoError(t, db.Exec("CREATE TABLE knowledge_bases (id TEXT,tenant_id INTEGER,deleted_at DATETIME,im_visibility TEXT NOT NULL DEFAULT 'restricted', is_temporary BOOLEAN NOT NULL DEFAULT FALSE)").Error)
	require.NoError(t, db.Exec("INSERT INTO knowledge_bases(id,tenant_id,deleted_at,im_visibility) VALUES ('foreign',2,NULL,'tenant_public'),('deleted',1,CURRENT_TIMESTAMP,'tenant_public'),('first',1,NULL,'restricted'),('second',1,NULL,'restricted')").Error)
	require.NoError(t, db.Exec("INSERT INTO knowledge_bases(id,tenant_id,is_temporary,im_visibility) VALUES ('temp',1,TRUE,'tenant_public')").Error)
	svc := newLifecycleTestService(db, nil, "public-preview")
	t.Cleanup(svc.Stop)
	channel := IMChannel{ID: "channel", TenantID: 1, Platform: "octo", AgentID: "agent"}
	configure := func(mode, ids string) {
		channel.Credentials = Credentials(`{"account_id":"account","bot_uid":"bot","dm_access_mode":"` + mode + `","dm_allowlist_uids":["owner"],"dm_knowledge_base_ids":` + ids + `}`)
	}
	preview := func() OctoPrivatePreview {
		t.Helper()
		out, err := svc.OctoPrivatePolicyPreview(ctx, nil, &channel, "owner")
		require.NoError(t, err)
		return out
	}
	configure("creator_only", "[]")
	require.Equal(t, "no_knowledge", preview().Problem)
	require.ErrorIs(t, svc.PrepareOctoPrivateSave(ctx, nil, &channel, ""), ErrOctoPrivateInvalid)
	require.NoError(t, db.Exec("UPDATE knowledge_bases SET im_visibility='tenant_public' WHERE tenant_id=1").Error)
	for _, mode := range []string{"creator_only", "creator_and_friends", "allowlist"} {
		configure(mode, "[]")
		out := preview()
		require.Empty(t, out.Problem)
		require.Empty(t, out.Policy.KnowledgeIDs)
		require.Equal(t, []string{"first", "second"}, out.EffectivePublicIDs)
		require.Empty(t, out.EffectiveOpenIDs)
		require.Equal(t, "allowed", out.Decision)
		require.NotEmpty(t, out.Token)
		require.NoError(t, svc.PrepareOctoPrivateSave(ctx, nil, &channel, out.Token))
		cfg, err := ParseCredentials(channel.Credentials)
		require.NoError(t, err)
		require.Equal(t, []any{}, cfg["dm_knowledge_base_ids"])
	}
	// Keep one live public KB: only the preview token should become stale.
	configure("creator_only", "[]")
	old := preview()
	require.NoError(t, db.Exec("UPDATE knowledge_bases SET im_visibility='restricted' WHERE id='first'").Error)
	require.Equal(t, "allowed", preview().Decision)
	require.ErrorIs(t, svc.PrepareOctoPrivateSave(ctx, nil, &channel, old.Token), ErrOctoPrivatePreview)
	for _, id := range []string{"foreign", "deleted", "missing"} {
		configure("allowlist", `["`+id+`"]`)
		require.Equal(t, "invalid_knowledge", preview().Problem)
	}
	configure("allowlist", "[]")
	require.NoError(t, db.Exec("DROP TABLE knowledge_bases").Error)
	_, err := svc.OctoPrivatePolicyPreview(ctx, nil, &channel, "owner")
	require.Error(t, err)
}
