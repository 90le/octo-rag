package issues

import (
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestManualSourceDigestDeterministic(t *testing.T) {
	a := ManualSourceDigest(`{"Content":"hi"}`, `{"ScopeID":"s1"}`)
	b := ManualSourceDigest(`{"Content":"hi"}`, `{"ScopeID":"s1"}`)
	c := ManualSourceDigest(`{"Content":"bye"}`, `{"ScopeID":"s1"}`)
	require.Equal(t, a, b)
	require.NotEqual(t, a, c)
	require.Len(t, a, 64)
}

func TestIssueServiceRequiresPrincipal(t *testing.T) {
	svc := NewService(shared.NewBase(nil, nil, nil, nil))
	_, err := svc.Contacts(t.Context(), "")
	require.ErrorIs(t, err, shared.ErrDenied)
}

func TestPublicKBRetestAndManualReplyRequireLiveGrant(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	raw, err := db.DB()
	require.NoError(t, err)
	raw.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = raw.Close() })
	require.NoError(t, db.AutoMigrate(&octointegration.Scope{}, &octointegration.Binding{}, &octointegration.KnowledgeManagementGrant{}))
	now := time.Now()
	require.NoError(t, db.Create(&octointegration.Scope{TenantID: 1, ID: "room", AccountID: "bot", GroupID: "group", NameSource: "octo", SyncStatus: "verified", VerifiedAt: &now, MemberQuestionsEnabled: true}).Error)
	for _, sql := range []string{
		`CREATE TABLE knowledge_bases(id TEXT PRIMARY KEY,tenant_id INTEGER,name TEXT,deleted_at DATETIME,im_visibility TEXT NOT NULL DEFAULT 'restricted', is_temporary BOOLEAN NOT NULL DEFAULT FALSE)`,
		`INSERT INTO knowledge_bases(id,tenant_id,name,im_visibility) VALUES ('A',1,'Bound','restricted'),('B',1,'Public','tenant_public'),('foreign',2,'Other','tenant_public')`,
		`CREATE TABLE im_channels(id TEXT,tenant_id INTEGER,platform TEXT,enabled BOOLEAN,agent_id TEXT,credentials TEXT,deleted_at DATETIME)`,
		`INSERT INTO im_channels VALUES ('channel',1,'octo',TRUE,'agent','{"account_id":"bot"}',NULL)`,
		`CREATE TABLE custom_agents(id TEXT,tenant_id INTEGER,config TEXT,deleted_at DATETIME)`,
		`INSERT INTO custom_agents VALUES ('agent',1,'{"model_id":"model","agent_mode":"smart-reasoning"}',NULL)`,
		`CREATE TABLE octo_message_inbox(tenant_id INTEGER,channel_id TEXT,message_id TEXT,input TEXT,authority TEXT,state TEXT)`,
	} {
		require.NoError(t, db.Exec(sql).Error)
	}
	svc := NewService(shared.NewBase(db, nil, nil, nil))

	ctx := t.Context()
	issue := &shared.Issue{TenantID: 1, ScopeID: "room", AccountID: "bot", ChannelID: "channel", GroupID: "group", KnowledgeBaseID: "B", ReporterUID: "member", MessageID: "octo:bot:10"}
	require.NoError(t, db.Exec(`INSERT INTO octo_message_inbox VALUES (1,'channel','octo:bot:10',
  '{"UserID":"member","Content":"Feedback","Extra":{"octo_group_id":"group","octo_message_id":"10"}}',
  '{"AccountID":"bot","ScopeID":"room","KnowledgeBaseIDs":["B"]}','delivered')`).Error)
	agent, err := svc.RetestAgent(ctx, issue)
	require.NoError(t, err)
	require.Equal(t, "agent", agent.ID)
	target, msg, err := svc.ManualReplyTarget(ctx, issue, "feedback")
	require.NoError(t, err)
	require.Equal(t, "B", target.LibraryID)
	require.Equal(t, "member", msg.UserID)
	managed, err := octointegration.NewStore(db).ManagedKnowledgeBases(ctx, 1, "room")
	require.NoError(t, err)
	require.Empty(t, managed)
	denied := func() {
		t.Helper()
		_, err := svc.RetestAgent(ctx, issue)
		require.ErrorIs(t, err, shared.ErrRetestUnavailable)
		_, _, err = svc.ManualReplyTarget(ctx, issue, "feedback")
		require.ErrorIs(t, err, shared.ErrReplySource)
	}
	issue.KnowledgeBaseID = "foreign"
	denied()
	issue.KnowledgeBaseID = "B"
	require.NoError(t, db.Exec("UPDATE knowledge_bases SET im_visibility='restricted' WHERE id='B'").Error)
	denied()
	require.NoError(t, db.Create(&octointegration.KnowledgeManagementGrant{TenantID: 1, ScopeID: "room", KnowledgeBaseID: "B"}).Error)
	denied()
}
