package octo

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/utils"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestOpenKnowledgeRequiresVerifiedAudience(t *testing.T) {
	scope := &octointegration.OpenScope{
		Channel:      octointegration.OpenChannel{BotUID: "bot", EmployeeUIDs: []string{"alice", "bob"}, Private: true},
		KnowledgeIDs: []string{"open"}, Revision: "v1",
	}
	human := groupMember{UID: "alice", Robot: json.RawMessage("0")}
	robot := groupMember{UID: "bot", Robot: json.RawMessage("1")}
	require.True(t, openAudience(scope, "alice", nil))
	require.False(t, openAudience(scope, "friend", nil))
	require.True(t, openAudience(scope, "alice", []groupMember{human, robot}))
	for name, others := range map[string][]groupMember{
		"external":  {{UID: "guest", Robot: json.RawMessage("0")}},
		"unknown":   {{UID: "bob"}},
		"bot":       {{UID: "bob", Robot: json.RawMessage("true")}},
		"duplicate": {human},
	} {
		t.Run(name, func(t *testing.T) {
			require.False(t, openAudience(scope, "alice", append(others, human)))
		})
	}
	require.False(t, openAudience(scope, "bob", []groupMember{human, robot}))
	result := &im.ExecutionScope{KnowledgeBaseIDs: []string{"previous"}, Revision: "old"}
	applyOpen(result, scope)
	require.Equal(t, []string{"open"}, result.KnowledgeBaseIDs)
	require.Equal(t, "old:open:v1", result.Revision)
	require.Equal(t, "v1", result.OpenOriginals)
	require.False(t, result.AllowFileDelivery)
	require.False(t, result.AllowSandboxShell)
	require.Empty(t, result.ManageKnowledgeBaseIDs)
}

func TestOpenKnowledgeRejectsPartialMemberProbe(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		header string
		body   string
	}{
		{"complete", 200, "", `[{"uid":"alice","robot":0}]`},
		{"more", 200, "Link", `[{"uid":"alice","robot":0}]`},
		{"count", 200, "X-Total-Count", `[{"uid":"alice","robot":0}]`},
		{"partial", 206, "", `[{"uid":"alice","robot":0}]`},
		{"cursor", 200, "", `{"next":"more","data":[{"uid":"alice","robot":0}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.header != "" {
					w.Header().Set(tc.header, "2")
				}
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			api := apiClient{base: server.URL, http: server.Client(), token: "fixture"}
			var members completeMembers
			err := api.request(t.Context(), http.MethodGet, "/members", nil, &members)
			if tc.name == "complete" {
				require.NoError(t, err)
				require.Len(t, members, 1)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestOpenKnowledgeNativeAdmission(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "dynamic.db")), &gorm.Config{})
	require.NoError(t, err)
	raw, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, raw.Close()) })
	require.NoError(t, db.AutoMigrate(&octointegration.Scope{}, &octointegration.Binding{}, &octointegration.KnowledgeManagementGrant{}, &types.AuditLog{}))
	for _, file := range []string{"000038_octo_connections.up.sql", "000099_octo_open_knowledge.up.sql"} {
		ddl, e := os.ReadFile(filepath.Join("..", "..", "..", "migrations", "sqlite", file))
		require.NoError(t, e)
		require.NoError(t, db.Exec(string(ddl)).Error)
	}
	now := time.Now()
	group := octointegration.Scope{ID: "room", TenantID: 1, AccountID: "account", GroupID: "group", DisplayName: "room", NameSource: "octo", SyncStatus: "verified", VerifiedAt: &now, MemberQuestionsEnabled: true}
	require.NoError(t, db.Create(&group).Error)
	token := utils.EncPrefix + "fixture"
	require.NoError(t, db.Create(&octointegration.Connection{TenantID: 1, AccountID: "account", Token: token, VerifiedIdentity: types.JSON(`{"bot_uid":"bot"}`)}).Error)
	for _, sql := range []string{
		"CREATE TABLE custom_agents(id TEXT,tenant_id INT,config TEXT,deleted_at DATETIME)",
		`INSERT INTO custom_agents VALUES ('agent',1,'{"kb_selection_mode":"all"}',NULL)`,
		"CREATE TABLE im_channels(id TEXT,tenant_id INT,agent_id TEXT,platform TEXT,enabled BOOLEAN,name TEXT,credentials TEXT,deleted_at DATETIME)",
		`INSERT INTO im_channels VALUES ('channel',1,'agent','octo',TRUE,'Channel','{"account_id":"account","bot_uid":"bot","allowed_dm_uids":["alice","other"]}',NULL)`,
		"CREATE TABLE knowledge_bases(id TEXT,tenant_id INT,name TEXT,is_temporary BOOLEAN,type TEXT,deleted_at DATETIME)",
		"INSERT INTO knowledge_bases VALUES ('one',1,'first',FALSE,'document',NULL),('two',1,'second',FALSE,'document',NULL)",
		`CREATE TABLE knowledges(id TEXT PRIMARY KEY,tenant_id INT,knowledge_base_id TEXT,title TEXT,type TEXT,channel TEXT,parse_status TEXT,enable_status TEXT,file_name TEXT,file_path TEXT,file_hash TEXT,metadata TEXT,updated_at DATETIME,deleted_at DATETIME,octo_lifecycle TEXT,octo_content_revision INT)`,
	} {
		require.NoError(t, db.Exec(sql).Error)
	}
	var outsider atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/bot/user/info":
			_, _ = io.WriteString(w, `{"uid":"alice","name":"A"}`)
		case "/v1/bot/groups/group/members":
			if outsider.Load() {
				_, _ = io.WriteString(w, `[{"uid":"alice","robot":0},{"uid":"other","robot":0}]`)
				return
			}
			_, _ = io.WriteString(w, `[{"uid":"alice","robot":0}]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	adapter, err := NewAdapter("bf_fixture", "bot")
	require.NoError(t, err)
	adapter.api.base = server.URL
	adapter.policy = runtimePolicy(db, adapter, "channel", 1, "account", token)
	ctx := t.Context()
	dm := &im.IncomingMessage{Platform: Platform, UserID: "alice", ChatType: im.ChatTypeDirect}
	msg := &im.IncomingMessage{Platform: Platform, UserID: "alice", ChatType: im.ChatTypeGroup, ChatID: "group", Extra: map[string]string{"octo_channel_id": "group", "octo_group_id": "group", "octo_addressed": "true"}}
	for _, m := range []*im.IncomingMessage{dm, msg} {
		_, err = adapter.AuthorizeExecution(ctx, nil, m)
		require.ErrorIs(t, err, im.ErrScopeDenied)
	}
	store := octointegration.NewStore(db)
	input := octointegration.OpenKnowledgeConfig{ConfirmFullFiles: true, Channels: []octointegration.OpenChannel{{ChannelID: "channel", AgentID: "agent", AccountID: "account", BotUID: "bot", EmployeeUIDs: []string{"alice"}, ScopeIDs: []string{"room"}, Private: true}}}
	var previous string
	for _, ids := range [][]string{{"one"}, {"one", "two"}, {"two"}} {
		input.KnowledgeBaseIDs = ids
		preview, e := store.OpenConfiguration(ctx, 1, &input, false, nil)
		require.NoError(t, e)
		input.PreviewToken = preview.PreviewToken
		saved, e := store.OpenConfiguration(ctx, 1, &input, true, nil)
		require.NoError(t, e)
		input.Revision = saved.Revision
		for _, m := range []*im.IncomingMessage{dm, msg} {
			got, e := adapter.AuthorizeExecution(ctx, nil, m)
			require.NoError(t, e)
			require.Equal(t, ids, got.KnowledgeBaseIDs)
			require.Empty(t, got.ManageKnowledgeBaseIDs)
			require.False(t, got.AllowFileDelivery)
			if m == dm {
				require.NotEqual(t, previous, im.ExecutionScopeFingerprint(got))
				previous = im.ExecutionScopeFingerprint(got)
			}
		}
	}
	outsider.Store(true)
	_, err = adapter.AuthorizeExecution(ctx, nil, msg)
	require.ErrorIs(t, err, im.ErrScopeDenied)
	dm.UserID = "other"
	_, err = adapter.AuthorizeExecution(ctx, nil, dm)
	require.ErrorIs(t, err, im.ErrScopeDenied)
}

func TestOpenKnowledgeSubareaRoster(t *testing.T) {
	scope := &octointegration.OpenScope{Channel: octointegration.OpenChannel{EmployeeUIDs: []string{"employee", "elsewhere"}, BotUID: "bot"}}
	parent := []groupMember{{UID: "employee", Robot: json.RawMessage("false")}, {UID: "bot", Robot: json.RawMessage("true")}}
	require.True(t, validOpenThread(scope, parent, []groupMember{{UID: "employee"}, {UID: "bot"}}))
	for _, bad := range [][]groupMember{
		nil, {{UID: "employee"}, {UID: "elsewhere"}}, {{UID: "employee"}, {UID: "outside"}}, {{UID: "employee"}, {UID: "employee"}}, {{UID: "employee", Robot: json.RawMessage("true")}}, {{UID: "bot", Robot: json.RawMessage("false")}},
	} {
		require.False(t, validOpenThread(scope, parent, bad))
	}
}
