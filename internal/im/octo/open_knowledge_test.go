package octo

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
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

func TestOriginalAudienceAndManageOnlyScope(t *testing.T) {
	parent := completeMembers{
		{UID: "alice", Robot: json.RawMessage("0")},
		{UID: "bob", Robot: json.RawMessage("false")},
		{UID: "bot", Robot: json.RawMessage("1")},
		{UID: "other", Robot: json.RawMessage("true")},
		{UID: "unknown"},
	}
	require.Equal(t, []string{"alice", "bob"}, originalAudience("bot", parent, parent, false))
	child := completeMembers{{UID: "alice"}, {UID: "bob", Robot: json.RawMessage("1")}, {UID: "other"}, {UID: "bot"}, {UID: "absent"}}
	require.Equal(t, []string{"alice"}, originalAudience("bot", parent, child, true))

	scope := &im.ExecutionScope{Revision: "r", CanManageScope: true, AllowOriginalDelivery: true, OpenOriginals: "old"}
	applyResolvedScope(scope, types.ResolveIMEffectiveScope(types.IMEffectiveScopeInput{ManageIDs: []string{"manage"}}), nil, false)
	got, err := scope.ValidateAndClone()
	require.NoError(t, err)
	require.Nil(t, got.KnowledgeBaseIDs)
	require.Nil(t, got.OriginalKnowledgeBaseIDs)
	require.Empty(t, got.OpenOriginals)
	require.False(t, got.AllowOriginalDelivery)
	require.Equal(t, []string{"manage"}, got.ManageKnowledgeBaseIDs)
}

func TestOriginalAudienceRejectsConflictsAndDeduplicates(t *testing.T) {
	human := groupMember{UID: "a", Robot: json.RawMessage("0")}
	bot := groupMember{UID: "a", Robot: json.RawMessage("1")}
	missing := groupMember{UID: "a"}
	for _, conflict := range [][]groupMember{{bot, human}, {human, bot}, {missing, human}} {
		require.Empty(t, originalAudience("bot", conflict, []groupMember{human}, false))
		require.Empty(t, originalAudience("bot", conflict, []groupMember{missing}, true))
		require.Empty(t, originalAudience("bot", []groupMember{human}, conflict, false))
	}
	parent := []groupMember{human, human}
	require.Equal(t, []string{"a"}, originalAudience("bot", parent, parent, false))
	require.Equal(t, []string{"a"}, originalAudience("bot", parent, []groupMember{missing, human, missing}, true))
	for _, child := range [][]groupMember{{missing, bot}, {bot, missing}, {human, bot}, {bot, human}} {
		require.Empty(t, originalAudience("bot", parent, child, true))
	}
}

func TestOpenKnowledgeNativeMemberEnvelope(t *testing.T) {
	db, a, group := nativeAdmissionFixture(t, &atomic.Bool{}, &atomic.Bool{})
	child := group
	child.ID, child.SubareaID = "thread", "123"
	require.NoError(t, db.Create(&child).Error)
	require.NoError(t, db.Exec("UPDATE knowledge_bases SET im_visibility='tenant_public' WHERE id='one'").Error)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Next-Page", "next")
		switch r.URL.Path {
		case "/v1/bot/groups/group/members":
			_, _ = io.WriteString(w, `{"data":[{"uid":"alice","robot":0},{"uid":"other","robot":0}]}`)
		case "/v1/bot/groups/group/threads/123/members":
			_, _ = io.WriteString(w, `{"data":[{"uid":"alice"}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	a.api.base = server.URL
	msg := &im.IncomingMessage{Platform: Platform, ChatType: im.ChatTypeGroup, UserID: "alice", ChatID: "group", Extra: map[string]string{"octo_group_id": "group", "octo_channel_id": "group", "octo_addressed": "true"}}
	got, err := a.AuthorizeExecution(t.Context(), nil, msg)
	require.NoError(t, err)
	require.Equal(t, []string{"alice", "other"}, got.OriginalAudience)
	msg.ChatID = "group____123"
	msg.Extra["octo_channel_id"], msg.Extra["octo_subarea_id"] = msg.ChatID, "123"
	got, err = a.AuthorizeExecution(t.Context(), nil, msg)
	require.NoError(t, err)
	require.Equal(t, []string{"alice"}, got.OriginalAudience)
	msg.UserID = "other"
	_, err = a.AuthorizeExecution(t.Context(), nil, msg)
	require.ErrorIs(t, err, im.ErrScopeDenied)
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

func nativeAdmissionFixture(t *testing.T, outsider, childMember *atomic.Bool) (*gorm.DB, *Adapter, octointegration.Scope) {
	t.Helper()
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
		"CREATE TABLE knowledge_bases(id TEXT,tenant_id INT,name TEXT,is_temporary BOOLEAN,type TEXT,deleted_at DATETIME, im_visibility TEXT NOT NULL DEFAULT 'restricted')",
		"INSERT INTO knowledge_bases(id,tenant_id,name,is_temporary,type,deleted_at) VALUES ('one',1,'first',FALSE,'document',NULL),('two',1,'second',FALSE,'document',NULL)",
		`CREATE TABLE knowledges(id TEXT PRIMARY KEY,tenant_id INT,knowledge_base_id TEXT,title TEXT,type TEXT,channel TEXT,parse_status TEXT,enable_status TEXT,file_name TEXT,file_path TEXT,file_hash TEXT,metadata TEXT,updated_at DATETIME,deleted_at DATETIME,octo_lifecycle TEXT,octo_content_revision INT)`,
	} {
		require.NoError(t, db.Exec(sql).Error)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/bot/user/info":
			_, _ = io.WriteString(w, `{"uid":"alice","name":"A"}`)
		case "/v1/bot/groups/group/threads/123/members":
			if childMember.Load() {
				_, _ = io.WriteString(w, `[{"uid":"alice"}]`)
			} else {
				_, _ = io.WriteString(w, `[{"uid":"other"}]`)
			}
		case "/v1/bot/groups/group/members":
			if outsider.Load() {
				_, _ = io.WriteString(w, `[{"uid":"alice","robot":0},{"uid":"other","robot":0}]`)
				return
			}
			_, _ = io.WriteString(w, `[{"uid":"alice","robot":0,"role":1}]`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	adapter, err := NewAdapter("bf_fixture", "bot")
	require.NoError(t, err)
	adapter.api.base = server.URL
	adapter.policy = runtimePolicy(db, adapter, "channel", 1, "account", token)
	return db, adapter, group
}

func TestOpenKnowledgeNativeAdmission(t *testing.T) {
	var outsider, childMember atomic.Bool
	db, adapter, group := nativeAdmissionFixture(t, &outsider, &childMember)
	now := *group.VerifiedAt
	ctx := t.Context()
	dm := &im.IncomingMessage{Platform: Platform, UserID: "alice", ChatType: im.ChatTypeDirect}
	msg := &im.IncomingMessage{Platform: Platform, UserID: "alice", ChatType: im.ChatTypeGroup, ChatID: "group", Extra: map[string]string{"octo_channel_id": "group", "octo_group_id": "group", "octo_addressed": "true"}}
	for _, m := range []*im.IncomingMessage{dm, msg} {
		_, err := adapter.AuthorizeExecution(ctx, nil, m)
		require.ErrorIs(t, err, im.ErrScopeDenied)
	}
	t.Run("tenant public follows live admission without manual bindings", func(t *testing.T) {
		exec := func(query string) {
			t.Helper()
			require.NoError(t, db.Exec(query).Error)
		}
		denied := func(in *im.IncomingMessage) {
			t.Helper()
			_, err := adapter.AuthorizeExecution(ctx, nil, in)
			require.ErrorIs(t, err, im.ErrScopeDenied)
		}
		read := func(in *im.IncomingMessage, want ...string) string {
			t.Helper()
			got, err := adapter.AuthorizeExecution(ctx, nil, in)
			require.NoError(t, err)
			require.Equal(t, want, got.KnowledgeBaseIDs)
			require.Equal(t, want, got.OriginalKnowledgeBaseIDs)
			require.Equal(t, types.IMOriginalsLiveMode, got.OpenOriginals)
			require.True(t, got.AllowOriginalDelivery)
			require.False(t, got.AllowFileDelivery || got.AllowSandboxShell || got.AllowSandboxSkills)
			if in == dm {
				validated, err := got.ValidateAndClone()
				require.NoError(t, err)
				require.Equal(t, im.ExecutionScopeFingerprint(got), im.ExecutionScopeFingerprint(validated))
			} else {
				require.Equal(t, []string{"alice"}, got.OriginalAudience)
			}
			if in == msg {
				require.True(t, got.CanManageScope, "group admin still needs a separate KB maintenance grant")
			}
			require.Empty(t, got.ManageKnowledgeBaseIDs)
			return im.ExecutionScopeFingerprint(got)
		}
		exec(`INSERT INTO knowledge_bases(id,tenant_id,im_visibility,deleted_at) VALUES
   ('foreign',2,'tenant_public',NULL),('removed',1,'tenant_public',CURRENT_TIMESTAMP)`)
		denied(dm)
		denied(msg)
		exec("UPDATE knowledge_bases SET im_visibility='tenant_public' WHERE id='one'")
		child := group
		child.ID, child.SubareaID = "thread", "123"
		require.NoError(t, db.Create(&child).Error)
		thread := *msg
		thread.ChatID = "group____123"
		thread.Extra = map[string]string{"octo_channel_id": thread.ChatID, "octo_group_id": "group", "octo_subarea_id": "123", "octo_addressed": "true"}
		denied(&thread)
		childMember.Store(true)
		outsider := *msg
		outsider.UserID = "absent"
		denied(&outsider)
		exec("UPDATE octo_scopes SET verified_at=NULL WHERE id='room'")
		denied(msg)
		require.NoError(t, db.Model(&group).Update("verified_at", now).Error)
		exec("UPDATE octo_scopes SET member_questions_enabled=FALSE WHERE id='room'")
		denied(msg)
		exec("UPDATE octo_scopes SET member_questions_enabled=TRUE WHERE id='room'")
		for _, in := range []*im.IncomingMessage{dm, msg, &thread} {
			read(in, "one")
		}
		exec(`UPDATE im_channels SET credentials=json_set(credentials,'$.dm_knowledge_base_ids',json('["foreign"]'))`)
		denied(dm)
		exec(`UPDATE im_channels SET credentials=json_set(credentials,'$.dm_knowledge_base_ids',json('["two"]'))`)
		require.NoError(t, db.Create(&octointegration.Binding{TenantID: 1, ScopeID: group.ID, KnowledgeBaseID: "two"}).Error)
		exec("UPDATE knowledge_bases SET im_visibility='tenant_public' WHERE id='two'")
		dmDigest, groupDigest := read(dm, "one", "two"), read(msg, "one", "two")
		exec("UPDATE knowledge_bases SET im_visibility='restricted' WHERE tenant_id=1")
		require.NotEqual(t, dmDigest, read(dm, "two"))
		require.NotEqual(t, groupDigest, read(msg, "two"))
		denied(&thread)
		exec("DELETE FROM octo_scope_bindings WHERE scope_id='room'")
		exec("UPDATE im_channels SET credentials=json_remove(credentials,'$.dm_knowledge_base_ids')")
		denied(dm)
		denied(msg)
		exec("DELETE FROM knowledge_bases WHERE id IN ('foreign','removed')")
		exec("DELETE FROM octo_scopes WHERE id='thread'")
	})
	store := octointegration.NewStore(db)
	input := octointegration.OpenKnowledgeConfig{ConfirmFullFiles: true, Channels: []octointegration.OpenChannel{{ChannelID: "channel", AgentID: "agent", AccountID: "account", BotUID: "bot", EmployeeUIDs: []string{"alice"}, ScopeIDs: []string{"room"}, Private: true}}}
	input.KnowledgeBaseIDs = []string{"two"}
	preview, err := store.OpenConfiguration(ctx, 1, &input, false, nil)
	require.NoError(t, err)
	input.PreviewToken = preview.PreviewToken
	_, err = store.OpenConfiguration(ctx, 1, &input, true, nil)
	require.NoError(t, err)
	for _, m := range []*im.IncomingMessage{dm, msg} {
		_, err = adapter.AuthorizeExecution(ctx, nil, m)
		require.ErrorIs(t, err, im.ErrScopeDenied, "legacy snapshot alone cannot authorize a turn")
	}
	outsider.Store(true)
	dm.UserID = "other"
	require.NoError(t, db.Exec("UPDATE knowledge_bases SET im_visibility='tenant_public' WHERE id='one'").Error)
	for _, m := range []*im.IncomingMessage{dm, msg} {
		got, err := adapter.AuthorizeExecution(ctx, nil, m)
		require.NoError(t, err)
		require.Equal(t, []string{"one"}, got.KnowledgeBaseIDs)
		require.Equal(t, got.KnowledgeBaseIDs, got.OriginalKnowledgeBaseIDs)
		require.True(t, got.AllowOriginalDelivery)
		if m == msg {
			require.Equal(t, []string{"alice", "other"}, got.OriginalAudience)
		}
	}
	require.NoError(t, db.Exec(`UPDATE im_channels SET credentials=json_set(credentials, '$.dm_tools',json('{"allow_file_delivery":false,"allow_sandbox_shell":true,"allow_sandbox_skills":true,"allow_generated_files":false}'))`).Error)
	got, err := adapter.AuthorizeExecution(ctx, nil, dm)
	require.NoError(t, err)
	require.True(t, got.AllowSandboxShell && got.AllowSandboxSkills)
	require.False(t, got.AllowOriginalDelivery)
	got, err = adapter.AuthorizeExecution(ctx, nil, msg)
	require.NoError(t, err)
	require.True(t, got.AllowOriginalDelivery)
	require.NoError(t, db.Exec("UPDATE im_channels SET credentials=json_set(credentials,'$.allow_file_delivery',json('false'))").Error)
	fresh, err := adapter.AuthorizeExecution(ctx, nil, msg)
	require.NoError(t, err)
	require.False(t, fresh.AllowOriginalDelivery)
	require.Equal(t, got.OriginalKnowledgeBaseIDs, fresh.OriginalKnowledgeBaseIDs)
	require.False(t, fresh.MonotonicallyCovers(got))
	require.False(t, permitsReply(encodeAuthority(got), fresh))
}

// TestIMScopeParity exercises the actual preview, native policy and store against
// one database as public grants, explicit bindings and open selections change.
func TestIMScopeParity(t *testing.T) {
	var outsider, member atomic.Bool
	member.Store(true)
	db, adapter, group := nativeAdmissionFixture(t, &outsider, &member)
	child := group
	child.ID, child.SubareaID = "thread", "123"
	require.NoError(t, db.Create(&child).Error)
	ctx := t.Context()
	service := im.NewService(db, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	t.Cleanup(service.Stop)
	service.ConfigureOctoPorts(NewBusinessPort(db, nil), NewIntegrationPort(db, nil))
	store := octointegration.NewStore(db)
	exec := func(sql string) { t.Helper(); require.NoError(t, db.Exec(sql).Error) }
	exec(`INSERT INTO knowledge_bases(id,tenant_id,im_visibility,is_temporary,deleted_at) VALUES
 ('foreign',2,'tenant_public',FALSE,NULL),('gone',1,'tenant_public',FALSE,CURRENT_TIMESTAMP),
 ('temp',1,'tenant_public',TRUE,NULL),('manage',1,'restricted',FALSE,NULL)`)
	dm := &im.IncomingMessage{Platform: Platform, UserID: "alice", ChatType: im.ChatTypeDirect}
	room := &im.IncomingMessage{Platform: Platform, UserID: "alice", ChatType: im.ChatTypeGroup, ChatID: "group", Extra: map[string]string{"octo_channel_id": "group", "octo_group_id": "group", "octo_addressed": "true"}}
	thread := *room
	thread.ChatID = "group____123"
	thread.Extra = map[string]string{"octo_channel_id": thread.ChatID, "octo_group_id": "group", "octo_subarea_id": "123", "octo_addressed": "true"}
	scopes := []string{group.ID, child.ID}
	check := func(name string, explicit, public, managed, want []string) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			var channel im.IMChannel
			require.NoError(t, db.First(&channel).Error)
			preview, err := service.OctoPrivatePolicyPreview(ctx, nil, &channel, "alice")
			require.NoError(t, err)
			require.Equal(t, explicit, preview.Policy.KnowledgeIDs)
			require.Equal(t, public, preview.EffectivePublicIDs)
			require.Empty(t, preview.EffectiveOpenIDs)
			selected := preview.Policy.KnowledgeIDs
			effective := append(append([]string{}, selected...), preview.EffectivePublicIDs...)
			slices.Sort(effective)
			require.Equal(t, want, slices.Compact(effective))
			if len(want) == 0 {
				require.Equal(t, "no_knowledge", preview.Problem)
				require.Equal(t, "no_knowledge", preview.Decision)
				require.Empty(t, preview.Token)
			} else {
				require.Equal(t, "allowed", preview.Decision)
				require.Empty(t, preview.Problem)
				require.NotEmpty(t, preview.Token)
			}
			for _, id := range scopes {
				ids, err := store.QueryKnowledgeBaseIDs(ctx, 1, id)
				require.NoError(t, err)
				require.Equal(t, want, ids)
			}
			for _, msg := range []*im.IncomingMessage{dm, room, &thread} {
				got, err := adapter.AuthorizeExecution(ctx, nil, msg)
				if len(want) == 0 {
					require.ErrorIs(t, err, im.ErrScopeDenied)
					continue
				}
				require.NoError(t, err)
				require.Equal(t, want, got.KnowledgeBaseIDs)
				require.Equal(t, want, got.OriginalKnowledgeBaseIDs)
				require.Equal(t, types.IMOriginalsLiveMode, got.OpenOriginals)
				if msg == dm {
					require.Empty(t, got.ManageKnowledgeBaseIDs)
				} else {
					require.Equal(t, managed, got.ManageKnowledgeBaseIDs)
				}
			}
		})
	}
	empty, one, two, both := []string{}, []string{"one"}, []string{"two"}, []string{"one", "two"}
	check("excluded public only", empty, empty, empty, empty)
	exec("UPDATE knowledge_bases SET im_visibility='tenant_public' WHERE id='one'")
	check("public only", empty, one, empty, one)
	exec("UPDATE knowledge_bases SET im_visibility='restricted' WHERE id='one'")
	check("public revoked", empty, empty, empty, empty)
	exec(`UPDATE im_channels SET credentials=json_set(credentials,'$.dm_knowledge_base_ids',json('["two"]'))`)
	for _, id := range scopes {
		require.NoError(t, db.Create(&octointegration.Binding{TenantID: 1, ScopeID: id, KnowledgeBaseID: "two"}).Error)
	}
	check("restricted only", two, empty, empty, two)
	exec("UPDATE knowledge_bases SET im_visibility='tenant_public' WHERE id='one'")
	check("restricted and public", two, one, empty, both)
	input := octointegration.OpenKnowledgeConfig{KnowledgeBaseIDs: two, ConfirmFullFiles: true, Channels: []octointegration.OpenChannel{{ChannelID: "channel", AgentID: "agent", AccountID: "account", BotUID: "bot", EmployeeUIDs: []string{"alice"}, ScopeIDs: scopes, Private: true}}}
	preview, err := store.OpenConfiguration(ctx, 1, &input, false, nil)
	require.NoError(t, err)
	input.PreviewToken = preview.PreviewToken
	_, err = store.OpenConfiguration(ctx, 1, &input, true, nil)
	require.NoError(t, err)
	check("open and public", two, one, empty, both)
	for _, id := range scopes {
		require.NoError(t, db.Create(&octointegration.KnowledgeManagementGrant{TenantID: 1, ScopeID: id, KnowledgeBaseID: "manage"}).Error)
	}
	check("open with separate maintenance", two, one, []string{"manage"}, both)
	exec("UPDATE octo_scope_bindings SET knowledge_base_id='one'")
	exec(`UPDATE im_channels SET credentials=json_set(credentials,'$.dm_knowledge_base_ids',json('["one"]'))`)
	exec("UPDATE knowledge_bases SET im_visibility='restricted' WHERE id='one'")
	check("legacy selection cannot replace binding", one, empty, []string{"manage"}, one)
}
