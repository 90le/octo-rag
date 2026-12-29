package im

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/stretchr/testify/require"
)

func TestOpenPrivatePreviewPreservesStoredSelection(t *testing.T) {
	db := newLifecycleTestDB(t)
	require.NoError(t, db.AutoMigrate(&octointegration.Connection{}, &octointegration.Scope{}, &octointegration.OpenKnowledgePolicy{}, &types.AuditLog{}))
	for _, stmt := range []string{
		"CREATE TABLE octo_open_knowledge_files(tenant_id INT)",
		"CREATE TABLE knowledge_bases(id TEXT,tenant_id INT,name TEXT,is_temporary BOOLEAN,type TEXT,deleted_at DATETIME, im_visibility TEXT NOT NULL DEFAULT 'restricted')",
		"INSERT INTO knowledge_bases(id,tenant_id,name,is_temporary,type,deleted_at) VALUES ('a',1,'a',FALSE,'document',NULL),('b',1,'b',FALSE,'document',NULL),('dynamic',1,'dynamic',FALSE,'document',NULL)",
		"CREATE TABLE custom_agents(id TEXT,tenant_id INT,config TEXT,deleted_at DATETIME)",
		`INSERT INTO custom_agents VALUES ('agent',1,'{"kb_selection_mode":"all"}',NULL)`,
		`CREATE TABLE knowledges(id TEXT PRIMARY KEY,tenant_id INT,knowledge_base_id TEXT,title TEXT,type TEXT,channel TEXT,parse_status TEXT,enable_status TEXT,file_name TEXT,file_path TEXT,file_hash TEXT,metadata TEXT,updated_at DATETIME,deleted_at DATETIME,octo_lifecycle TEXT,octo_content_revision INT)`,
	} {
		require.NoError(t, db.Exec(stmt).Error)
	}
	require.NoError(t, db.Create(&octointegration.Connection{TenantID: 1, AccountID: "account", Token: utils.EncPrefix + "fixture", VerifiedIdentity: types.JSON(`{"bot_uid":"bot"}`)}).Error)
	channel := &IMChannel{ID: "channel", AgentID: "agent", Platform: "octo", TenantID: 1, Enabled: true, Mode: "websocket", SessionMode: "user", KnowledgeBaseID: "a", Credentials: Credentials(`{"account_id":"account","bot_uid":"bot","allowed_dm_uids":["alice"]}`)}
	require.NoError(t, db.Create(channel).Error)
	store := octointegration.NewStore(db)
	ctx := t.Context()
	apply := func(c octointegration.OpenKnowledgeConfig) string {
		p, e := store.OpenConfiguration(ctx, 1, &c, false, nil)
		require.NoError(t, e)
		c.PreviewToken = p.PreviewToken
		saved, e := store.OpenConfiguration(ctx, 1, &c, true, nil)
		require.NoError(t, e)
		return saved.Revision
	}
	revision := apply(octointegration.OpenKnowledgeConfig{KnowledgeBaseIDs: []string{"dynamic"}, ConfirmFullFiles: true, Channels: []octointegration.OpenChannel{
		{ChannelID: "channel", AgentID: "agent", AccountID: "account", BotUID: "bot", EmployeeUIDs: []string{"alice"}, Private: true},
	}})
	svc := newLifecycleTestService(db, nil, "open-private")
	t.Cleanup(svc.Stop)
	require.NoError(t, db.Exec("UPDATE knowledge_bases SET im_visibility='tenant_public' WHERE id='b'").Error)
	preview, err := svc.OctoPrivatePolicyPreview(ctx, channel, channel, "")
	require.NoError(t, err)
	require.Equal(t, []string{"a"}, preview.Policy.KnowledgeIDs)
	require.Equal(t, []string{"dynamic"}, preview.EffectiveOpenIDs)
	require.Equal(t, []string{"b"}, preview.EffectivePublicIDs)
	tampered := *channel
	tampered.KnowledgeBaseID = "b"
	require.ErrorIs(t, svc.PrepareOctoPrivateSave(ctx, channel, &tampered, preview.Token), ErrOctoPrivatePreview)
	tampered.KnowledgeBaseID = "missing"
	require.ErrorIs(t, svc.PrepareOctoPrivateSave(ctx, channel, &tampered, preview.Token), ErrOctoPrivateInvalid)
	apply(octointegration.OpenKnowledgeConfig{Revision: revision})
	restored, err := svc.OctoPrivatePolicyPreview(ctx, channel, channel, "")
	require.NoError(t, err)
	require.Empty(t, restored.EffectiveOpenIDs)
	require.Equal(t, []string{"a"}, restored.Policy.KnowledgeIDs)
	require.NotEqual(t, preview.Token, restored.Token)
}
