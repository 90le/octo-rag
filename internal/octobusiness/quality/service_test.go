package quality

import (
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestQualityDefaultsAndQuestionKey(t *testing.T) {
	cfg := Defaults(9)
	require.Equal(t, uint64(9), cfg.TenantID)
	require.Equal(t, 4, cfg.PerRun)
	require.Equal(t, 24, cfg.DailyLimit)
	require.Equal(t, 10, cfg.SamplePercent)
	require.Equal(t, QuestionKey("GEO v1.2?"), QuestionKey("geo  v1.2!"))
	require.NotEqual(t, QuestionKey("GEO v1.2"), QuestionKey("GEO v12"))
}

func TestQualityServiceRequiresConsolePrincipal(t *testing.T) {
	svc := NewService(shared.NewBase(nil, nil, nil, nil))
	_, _, _, _, _, err := svc.LoadQualityRowsV3(t.Context(), "s1", shared.QualityFilterV3{})
	require.ErrorIs(t, err, shared.ErrDenied)
}

func TestQualityScopeRechecksMixedInboxAuthority(t *testing.T) {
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

	ctx := shared.WithPrincipal(t.Context(), shared.Principal{Console: true, TenantID: 1, UserID: "admin", ChannelID: "console"})
	require.NoError(t, db.Create(&octointegration.Binding{TenantID: 1, ScopeID: "room", KnowledgeBaseID: "A"}).Error)
	entry := InboxRow{
		MessageID: "question", State: "delivered",
		Input:     `{"MessageType":"text","ChatType":"group","UserID":"member","Content":"How long?","Extra":{"octo_group_id":"group"}}`,
		Authority: `{"AccountID":"bot","ScopeID":"room","KnowledgeBaseIDs":["A","B"]}`,
	}
	require.NoError(t, db.Exec("INSERT INTO octo_message_inbox VALUES (1,'channel',?,?,?,?)", entry.MessageID, entry.Input, entry.Authority, entry.State).Error)
	check := func(public bool) {
		t.Helper()
		scope, err := svc.QualityScope(ctx, "room")
		require.NoError(t, err)
		require.True(t, scope.Permits("A"))
		require.False(t, scope.Permits("foreign"))
		require.Equal(t, public, scope.Permits("B"))
		_, ok := entry.Row(scope)
		require.Equal(t, public, ok)
		row, err := svc.QualityOperationRow(ctx, scope, entry.MessageID)
		if public {
			require.NoError(t, err)
			require.Len(t, scope.Libraries, 2)
			require.Equal(t, []string{"A", "B"}, row.Libraries)
		} else {
			require.ErrorIs(t, err, shared.ErrDenied)
		}
	}
	check(true)
	require.NoError(t, db.Exec("UPDATE knowledge_bases SET im_visibility='tenant_public' WHERE id='A'").Error)
	check(true)
	require.NoError(t, db.Exec("UPDATE knowledge_bases SET im_visibility='restricted' WHERE id='B'").Error)
	check(false)
	require.NoError(t, db.Exec("UPDATE knowledge_bases SET im_visibility='tenant_public',deleted_at=CURRENT_TIMESTAMP WHERE id='B'").Error)
	check(false)
}
