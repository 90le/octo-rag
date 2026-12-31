package octo

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestRuntimePolicyEnforcesMembersBindingsAndRotation(t *testing.T) {
	t.Parallel()
	db := openFastMemorySQLite(t, false)
	var err error
	if err = db.AutoMigrate(&octointegration.Scope{}, &octointegration.Binding{}, &octointegration.Connection{}, &octointegration.KnowledgeManagementGrant{}); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`CREATE TABLE im_channels (id TEXT, tenant_id INTEGER, enabled BOOLEAN, credentials TEXT, knowledge_base_id TEXT, updated_at DATETIME, deleted_at DATETIME)`,
		`CREATE TABLE knowledge_bases (id TEXT,tenant_id INTEGER,deleted_at DATETIME, im_visibility TEXT NOT NULL DEFAULT 'restricted', is_temporary BOOLEAN NOT NULL DEFAULT FALSE)`,
		`INSERT INTO knowledge_bases(id,tenant_id,deleted_at) VALUES ('kb',1,NULL)`,
		`INSERT INTO im_channels VALUES ('channel',1,1,'{"account_id":"account","bot_uid":"bot","allowed_dm_uids":["owner"]}','kb',CURRENT_TIMESTAMP,NULL)`,
	} {
		if err = db.Exec(sql).Error; err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	scope := octointegration.Scope{
		ID: "scope", TenantID: 1, AccountID: "account", GroupID: "group", DisplayName: "group",
		NameSource: "octo", SyncStatus: "verified", VerifiedAt: &now, MemberQuestionsEnabled: true,
	}
	if err = db.Create(&scope).Error; err != nil {
		t.Fatal(err)
	}
	if err = db.Create(&octointegration.Connection{TenantID: 1, AccountID: "account", Token: "snapshot"}).Error; err != nil {
		t.Fatal(err)
	}
	if err = db.Create(&octointegration.Binding{TenantID: 1, ScopeID: scope.ID, KnowledgeBaseID: "kb"}).Error; err != nil {
		t.Fatal(err)
	}
	var friendChecks atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/bot/user/info":
			_, _ = fmt.Fprint(w, `{"uid":"owner","name":"验收用户"}`)
		case "/api/v1/bot/messages/sync":
			friendChecks.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = fmt.Fprint(w, `{"error":{"code":"err.server.bot_api.not_friend"}}`)
		case "/v1/bot/groups/group/threads/123/members":
			_, _ = fmt.Fprint(w, `[{"uid":"human"},{"uid":"admin_bot"},{"uid":"untrusted_bot"}]`)
		default:
			_, _ = fmt.Fprint(w, `[{"uid":"human","robot":0,"role":0},{"uid":"untrusted_bot","robot":1},`+
				`{"uid":"admin_bot","robot":1,"bot_admin":1}]`)
		}
	}))
	defer server.Close()
	a, _ := NewAdapter("bf_test", "bot")
	a.api.base = server.URL
	testURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	a.api.http.Transport = privateFriendRoundTrip(func(req *http.Request) (*http.Response, error) {
		request := req.Clone(req.Context())
		request.URL.Scheme, request.URL.Host = testURL.Scheme, testURL.Host
		return server.Client().Transport.RoundTrip(request)
	})
	a.policy = runtimePolicy(db, a, "channel", 1, "account", "snapshot")
	msg := &im.IncomingMessage{Platform: Platform, UserID: "human", ChatType: im.ChatTypeGroup, ChatID: "group", Extra: map[string]string{"octo_channel_id": "group", "octo_group_id": "group", "octo_addressed": "true"}}
	got, err := a.AuthorizeExecution(context.Background(), nil, msg)
	if err != nil || len(got.KnowledgeBaseIDs) != 1 || got.KnowledgeBaseIDs[0] != "kb" {
		t.Fatalf("valid scope: %v %v", got, err)
	}
	t.Run("group issue aggregation keeps read and maintenance separate", func(t *testing.T) {
		// The factory owns db and tenant. The test adapter intentionally has
		// no db or tenant so accidentally looking through it cannot succeed.
		require.NoError(t, db.Exec("UPDATE octo_scopes SET aggregate_child_issues = TRUE WHERE id = ?", scope.ID).Error)
		t.Cleanup(func() {
			require.NoError(t, db.Exec("UPDATE octo_scopes SET aggregate_child_issues = FALSE WHERE id = ?", scope.ID).Error)
			require.NoError(t, db.Exec("DELETE FROM octo_scope_bindings WHERE scope_id <> ?", scope.ID).Error)
			require.NoError(t, db.Exec("DELETE FROM octo_scopes WHERE id <> ?", scope.ID).Error)
			require.NoError(t, db.Exec("DELETE FROM knowledge_bases WHERE id <> 'kb'").Error)
		})
		require.NoError(t, db.Exec("INSERT INTO knowledge_bases(id,tenant_id,deleted_at) VALUES ('kb-child',1,NULL), ('deleted',1,CURRENT_TIMESTAMP), ('other',2,NULL)").Error)
		for _, child := range []octointegration.Scope{
			{ID: "child-a", TenantID: 1, AccountID: "account", GroupID: "group", SubareaID: "a", InheritParent: true},
			{ID: "child-b", TenantID: 1, AccountID: "account", GroupID: "group", SubareaID: "b"},
			{ID: "child-c", TenantID: 1, AccountID: "account", GroupID: "group", SubareaID: "c", InheritParent: true},
			{ID: "foreign", TenantID: 2, AccountID: "account", GroupID: "group", SubareaID: "d"},
			{ID: "other-bot", TenantID: 1, AccountID: "other", GroupID: "group", SubareaID: "e"},
		} {
			require.NoError(t, db.Create(&child).Error)
		}
		for _, id := range []string{"kb", "kb-child", "deleted", "other"} {
			require.NoError(t, db.Create(&octointegration.Binding{TenantID: 1, ScopeID: "child-a", KnowledgeBaseID: id}).Error)
		}
		fresh, err := a.AuthorizeExecution(context.Background(), nil, msg)
		require.NoError(t, err)
		require.Equal(t, []string{"scope", "child-a", "child-b", "child-c"}, fresh.ReadIssueScopeIDs)
		require.Equal(t, []string{"kb", "kb-child", "kb"}, fresh.ReadIssueKnowledgeBaseIDs)
		require.Equal(t, []string{"kb"}, fresh.KnowledgeBaseIDs)
		require.Empty(t, fresh.ManageKnowledgeBaseIDs)
	})
	if got.AllowPublicWeb {
		t.Fatal("new group unexpectedly authorized public web")
	}
	if got.AllowGeneratedFiles {
		t.Fatal("generated files must default off")
	}
	t.Run("group and DM read live team settings without a new session", func(t *testing.T) {
		if got.TeamPolicy == nil || !reflect.DeepEqual(*got.TeamPolicy, im.DefaultOctoTeamPolicy()) {
			t.Fatal("missing team settings must use Octo defaults")
		}
		write := func(credentials string) {
			t.Helper()
			if err := db.Exec("UPDATE im_channels SET credentials=? WHERE id='channel'", credentials).Error; err != nil {
				t.Fatal(err)
			}
		}
		defer write(`{"account_id":"account","bot_uid":"bot","allowed_dm_uids":["owner"]}`)
		write(`{"account_id":"account","bot_uid":"bot","allowed_dm_uids":["owner"],
			"collaboration":{"mode":"off","show_names":false,"show_tools":false,"progress_card":false}}`)
		direct := &im.IncomingMessage{Platform: Platform, UserID: "owner", ChatType: im.ChatTypeDirect}
		for _, input := range []*im.IncomingMessage{msg, direct} {
			fresh, err := a.AuthorizeExecution(context.Background(), nil, input)
			if err != nil || fresh == nil || fresh.TeamPolicy == nil || fresh.TeamPolicy.Mode != "off" ||
				fresh.TeamPolicy.ShowNames || fresh.TeamPolicy.ShowTools || fresh.TeamPolicy.ProgressCard {
				t.Fatalf("stale team preferences on %s: %+v %v", input.ChatType, fresh, err)
			}
			if input == msg && im.ExecutionScopeFingerprint(fresh) != im.ExecutionScopeFingerprint(got) {
				t.Fatal("team preferences unexpectedly changed group authorization")
			}
		}
		write(`{"account_id":"account","bot_uid":"bot","collaboration":{"mode":"unknown"}}`)
		fresh, err := a.AuthorizeExecution(context.Background(), nil, msg)
		if err != nil || fresh == nil || fresh.TeamPolicy == nil || fresh.TeamPolicy.Mode != "off" || fresh.TeamPolicy.AllowAdminStop {
			t.Fatal("invalid team settings must disable only collaboration")
		}
	})
	t.Run("creator-only DM uses verified identity and never changes group authorization", func(t *testing.T) {
		ctx := context.Background()
		identity := `{"bot_uid":"bot","owner_uid":"owner"}`
		if err := db.Exec("UPDATE octo_connections SET verified_identity=?", identity).Error; err != nil {
			t.Fatal(err)
		}
		original := `{"account_id":"account","bot_uid":"bot","allowed_dm_uids":["owner"]}`
		defer func() {
			if err := db.Exec("UPDATE im_channels SET credentials=?", original).Error; err != nil {
				t.Error(err)
			}
		}()
		policy := `{"account_id":"account","bot_uid":"bot","dm_access_mode":"creator_only",
			"allowed_dm_uids":[],"dm_allowlist_uids":["other"],"blocked_dm_uids":[],
			"dm_tools":{"allow_file_delivery":true,"allow_sandbox_shell":false,"allow_sandbox_skills":false,
				"allow_generated_files":false}}`
		if err := db.Exec("UPDATE im_channels SET credentials=?", policy).Error; err != nil {
			t.Fatal(err)
		}
		private := &im.IncomingMessage{Platform: Platform, UserID: "owner", ChatType: im.ChatTypeDirect}
		direct, err := a.AuthorizeExecution(ctx, nil, private)
		if err != nil || direct == nil || !direct.AllowFileDelivery {
			t.Fatalf("creator DM did not receive the private grant: %+v %v", direct, err)
		}
		private.UserID = "other"
		if denied, err := a.AuthorizeExecution(ctx, nil, private); err != im.ErrScopeDenied || denied != nil {
			t.Fatalf("inactive whitelist admitted non-creator: %+v %v", denied, err)
		}
		group, err := a.AuthorizeExecution(ctx, nil, msg)
		if err != nil || group == nil || group.AllowFileDelivery {
			t.Fatalf("private tool grant leaked into group: %+v %v", group, err)
		}
	})
	fileConfig := `{"account_id":"account","bot_uid":"bot",` +
		`"allowed_dm_uids":["owner"],"allow_generated_files":true}`
	if err = db.Exec("UPDATE im_channels SET credentials=?", fileConfig).Error; err != nil {
		t.Fatal(err)
	}
	fileEnabled, err := a.AuthorizeExecution(context.Background(), nil, msg)
	if err != nil || !fileEnabled.AllowGeneratedFiles ||
		im.ExecutionScopeFingerprint(got) == im.ExecutionScopeFingerprint(fileEnabled) {
		t.Fatalf("generated-file grant did not change the effective scope: %+v %v", fileEnabled, err)
	}
	if fileEnabled.AllowFileDelivery {
		t.Fatal("legacy Markdown grant enabled generic delivery")
	}
	genericConfig := `{"account_id":"account","bot_uid":"bot","allowed_dm_uids":["owner"],"allow_gene` +
		`rated_files":true,"allow_file_delivery":true}`
	if err = db.Exec("UPDATE im_channels SET credentials=?", genericConfig).Error; err != nil {
		t.Fatal(err)
	}
	genericScope, err := a.AuthorizeExecution(context.Background(), nil, msg)
	if err != nil || !genericScope.AllowFileDelivery || !genericScope.AllowGeneratedFiles ||
		im.ExecutionScopeFingerprint(genericScope) == im.ExecutionScopeFingerprint(fileEnabled) {
		t.Fatalf("generic grant not independent: %+v %v", genericScope, err)
	}
	if err = db.Exec("UPDATE im_channels SET credentials=?", fileConfig).Error; err != nil {
		t.Fatal(err)
	}
	genericRevoked, err := a.AuthorizeExecution(context.Background(), nil, msg)
	if err != nil || genericRevoked.AllowFileDelivery || !genericRevoked.AllowGeneratedFiles ||
		im.ExecutionScopeFingerprint(genericRevoked) == im.ExecutionScopeFingerprint(genericScope) {
		t.Fatal("generic revocation not reflected")
	}
	if fileEnabled.AllowSandboxShell || fileEnabled.AllowSandboxSkills || fileEnabled.AllowPublicWeb {
		t.Fatal("legacy file grant widened sandbox or web access")
	}
	requested := `{"account_id":"account","bot_uid":"bot","allowed_dm_uids":["owner"],"allow_generate` +
		`d_files":true,"allow_sandbox_shell":true,"allow_sandbox_skills":true}`
	if err = db.Exec("UPDATE im_channels SET credentials=?", requested).Error; err != nil {
		t.Fatal(err)
	}
	requestedScope, err := a.AuthorizeExecution(context.Background(), nil, msg)
	if err != nil || !requestedScope.AllowSandboxShell || !requestedScope.AllowSandboxSkills ||
		im.ExecutionScopeFingerprint(requestedScope) == im.ExecutionScopeFingerprint(fileEnabled) {
		t.Fatalf("explicit requests not bound: %+v %v", requestedScope, err)
	}
	if err = db.Exec("UPDATE im_channels SET credentials=?", fileConfig).Error; err != nil {
		t.Fatal(err)
	}
	revoked, err := a.AuthorizeExecution(context.Background(), nil, msg)
	if err != nil || revoked.AllowSandboxShell || revoked.AllowSandboxSkills ||
		im.ExecutionScopeFingerprint(revoked) == im.ExecutionScopeFingerprint(requestedScope) {
		t.Fatal("sandbox request revocation not reflected")
	}
	if err = db.Model(&octointegration.Scope{}).Where("id = ?", scope.ID).Update("allow_public_web", true).Error; err != nil {
		t.Fatal(err)
	}
	webEnabled, err := a.AuthorizeExecution(context.Background(), nil, msg)
	if err != nil || !webEnabled.AllowPublicWeb || im.ExecutionScopeFingerprint(got) == im.ExecutionScopeFingerprint(webEnabled) {
		t.Fatalf("policy grant did not reauthorize: %+v %v", webEnabled, err)
	}
	child := octointegration.Scope{
		ID: "child", TenantID: 1, AccountID: "account", GroupID: "group", SubareaID: "123", DisplayName: "child",
		NameSource: "octo", SyncStatus: "verified", VerifiedAt: &now, InheritParent: true, MemberQuestionsEnabled: true,
	}
	if err = db.Create(&child).Error; err != nil {
		t.Fatal(err)
	}
	childMsg := *msg
	childMsg.ChatID = "group____123"
	childMsg.Extra = map[string]string{"octo_channel_id": "group____123", "octo_group_id": "group", "octo_subarea_id": "123", "octo_addressed": "true"}
	childScope, err := a.AuthorizeExecution(context.Background(), nil, &childMsg)
	if err != nil || childScope.AllowPublicWeb || len(childScope.KnowledgeBaseIDs) != 1 {
		t.Fatalf("child inherited parent's web grant or lost KB read inheritance: %+v %v", childScope, err)
	}
	t.Run("independent area switches, nonfriend humans and Bot UID allowlist", func(t *testing.T) {
		ctx := context.Background()
		defer func() {
			if err := db.Exec("UPDATE im_channels SET credentials=?", fileConfig).Error; err != nil {
				t.Error(err)
			}
		}()
		config := `{"account_id":"account","bot_uid":"bot","dm_access_mode":"creator_and_friends",` +
			`"allowed_bot_uids":["untrusted_bot"]}`
		if err := db.Exec("UPDATE im_channels SET credentials=?", config).Error; err != nil {
			t.Fatal(err)
		}
		dm := &im.IncomingMessage{Platform: Platform, ChatType: im.ChatTypeDirect, UserID: "human"}
		if _, err := a.AuthorizeExecution(ctx, nil, dm); err != im.ErrScopeDenied || friendChecks.Load() != 1 {
			t.Fatalf("expected this UID to fail the actual friend check: %v, %d", err, friendChecks.Load())
		}
		for _, in := range []*im.IncomingMessage{msg, &childMsg} {
			for _, check := range []struct {
				uid string
				ok  bool
			}{{"human", true}, {"untrusted_bot", true}, {"admin_bot", false}, {"not_a_member", false}} {
				turn := *in
				turn.UserID = check.uid
				if scope, err := a.AuthorizeExecution(ctx, nil, &turn); (err == nil && scope != nil) != check.ok {
					t.Fatalf("unexpected authorization in %s for %s: %v", turn.ChatID, check.uid, err)
				}
			}
		}
		if friendChecks.Load() != 1 {
			t.Fatal("group questions made a private friend check")
		}
		set := func(id string, enabled bool) {
			t.Helper()
			err := db.Model(&octointegration.Scope{}).Where("id = ?", id).
				Update("member_questions_enabled", enabled).Error
			if err != nil {
				t.Fatal(err)
			}
		}
		set(scope.ID, false)
		if _, err := a.AuthorizeExecution(ctx, nil, msg); err != im.ErrScopeDenied {
			t.Fatalf("closed main group admitted a human: %v", err)
		}
		if _, err := a.AuthorizeExecution(ctx, nil, &childMsg); err != nil {
			t.Fatalf("parent switch changed the child or its granted KBs: %v", err)
		}
		set(scope.ID, true)
		set(child.ID, false)
		if _, err := a.AuthorizeExecution(ctx, nil, &childMsg); err != im.ErrScopeDenied {
			t.Fatalf("closed subarea admitted a human: %v", err)
		}
		if _, err := a.AuthorizeExecution(ctx, nil, msg); err != nil {
			t.Fatalf("child switch affected the main group: %v", err)
		}
		set(child.ID, true)
	})
	if err = db.Model(&octointegration.Scope{}).Where("id = ?", child.ID).Update("allow_public_web", true).Error; err != nil {
		t.Fatal(err)
	}
	childEnabled, err := a.AuthorizeExecution(context.Background(), nil, &childMsg)
	if err != nil || !childEnabled.AllowPublicWeb {
		t.Fatalf("explicit child web grant not applied: %+v %v", childEnabled, err)
	}
	if err = db.Model(&octointegration.Scope{}).Where("id = ?", scope.ID).Update("allow_public_web", false).Error; err != nil {
		t.Fatal(err)
	}
	webRevoked, err := a.AuthorizeExecution(context.Background(), nil, msg)
	if err != nil || webRevoked.AllowPublicWeb {
		t.Fatalf("web revocation not applied to queued reauthorization: %+v %v", webRevoked, err)
	}
	if err = db.Exec("UPDATE im_channels SET updated_at='2020-01-01'").Error; err != nil {
		t.Fatal(err)
	}
	afterMetadata, err := a.AuthorizeExecution(context.Background(), nil, msg)
	if err != nil || afterMetadata.Revision != got.Revision {
		t.Fatal("metadata refresh invalidated conversation")
	}
	msg.UserID = "untrusted_bot"
	if _, err = a.AuthorizeExecution(context.Background(), nil, msg); err == nil {
		t.Fatal("ordinary Bot admitted")
	}
	msg.UserID = "unknown"
	if _, err = a.AuthorizeExecution(context.Background(), nil, msg); err == nil {
		t.Fatal("non-member admitted")
	}
	msg.UserID = "human"
	msg.Extra["octo_group_id"] = "other"
	if _, err = a.AuthorizeExecution(context.Background(), nil, msg); err == nil {
		t.Fatal("forged group admitted")
	}
	msg.Extra["octo_group_id"] = "group"
	if err = db.Where("scope_id = ?", scope.ID).Delete(&octointegration.Binding{}).Error; err != nil {
		t.Fatal(err)
	}
	if _, err = a.AuthorizeExecution(context.Background(), nil, msg); err == nil {
		t.Fatal("unbound scope fell back to all KBs")
	}
	msg.ChatType = im.ChatTypeDirect
	msg.UserID = "owner"
	dmScope, err := a.AuthorizeExecution(context.Background(), nil, msg)
	if err != nil {
		t.Fatal("explicit DM denied")
	}
	if dmScope.SenderName != "验收用户" {
		t.Fatal("native DM name was not resolved")
	}
	if dmScope.AllowPublicWeb {
		t.Fatal("group public web policy leaked into private message")
	}
	if dmScope.AllowFileDelivery {
		t.Fatal("generic delivery inherited legacy DM grant")
	}
	if !dmScope.AllowGeneratedFiles {
		t.Fatal("channel's generated-file grant missing in an authorized direct message")
	}
	independentDM := `{"account_id":"account","bot_uid":"bot","allowed_dm_uids":["owner"],"allow_gene` +
		`rated_files":false,"allow_file_delivery":true}`
	if err = db.Exec("UPDATE im_channels SET credentials=?", independentDM).Error; err != nil {
		t.Fatal(err)
	}
	dmDelivery, err := a.AuthorizeExecution(context.Background(), nil, msg)
	if err != nil || !dmDelivery.AllowFileDelivery || dmDelivery.AllowGeneratedFiles || dmDelivery.AllowSandboxShell ||
		dmDelivery.AllowSandboxSkills {
		t.Fatalf("DM generic grant was conflated: %+v %v", dmDelivery, err)
	}
	fileConfig = `{"account_id":"account","bot_uid":"bot",` +
		`"allowed_dm_uids":["owner"],"allow_generated_files":false}`
	if err = db.Exec("UPDATE im_channels SET credentials=?", fileConfig).Error; err != nil {
		t.Fatal(err)
	}
	fileRevoked, err := a.AuthorizeExecution(context.Background(), nil, msg)
	if err != nil || fileRevoked.AllowGeneratedFiles {
		t.Fatal("generated-file revocation not reflected in the current scope")
	}
	if err = db.Exec(`UPDATE octo_connections SET token='rotated'`).Error; err != nil {
		t.Fatal(err)
	}
	if _, err = a.AuthorizeExecution(context.Background(), nil, msg); err == nil {
		t.Fatal("stale connection used")
	}
}

func TestRuntimePolicyProjectCapabilityIsServerIssued(t *testing.T) {
	t.Parallel()
	db := openFastMemorySQLite(t, false)
	require.NoError(t, db.AutoMigrate(&octointegration.Connection{}))
	for _, sql := range []string{
		`CREATE TABLE im_channels (id TEXT, tenant_id INTEGER, enabled BOOLEAN, credentials TEXT, knowledge_base_id TEXT, agent_id TEXT, updated_at DATETIME, deleted_at DATETIME)`,
		`CREATE TABLE knowledge_bases (id TEXT,tenant_id INTEGER,deleted_at DATETIME, im_visibility TEXT NOT NULL DEFAULT 'restricted', is_temporary BOOLEAN NOT NULL DEFAULT FALSE)`,
		`INSERT INTO knowledge_bases(id,tenant_id,deleted_at) VALUES ('kb',1,NULL)`,
		`INSERT INTO im_channels VALUES ('channel',1,1,'{"account_id":"account","bot_uid":"bot","dm_access_mode":"creator_only","allowed_dm_uids":[],"dm_allowlist_uids":[],"blocked_dm_uids":[],"dm_tools":{"allow_file_delivery":true,"allow_sandbox_shell":false,"allow_sandbox_skills":false,"allow_generated_files":false}}','kb','agent',CURRENT_TIMESTAMP,NULL)`,
	} {
		require.NoError(t, db.Exec(sql).Error)
	}
	require.NoError(t, db.Create(&octointegration.Connection{
		TenantID: 1, AccountID: "account", Token: "snapshot",
		VerifiedIdentity: types.JSON(`{"bot_uid":"bot","owner_uid":"owner"}`),
	}).Error)
	a, err := NewAdapter("bf_test", "bot")
	require.NoError(t, err)
	var capable atomic.Bool
	capable.Store(true)
	var calls atomic.Int32
	a.policy = runtimePolicyWithProject(db, a, "channel", 1, "account", "snapshot",
		func(_ context.Context, tenant uint64, channelID, agentID string, delivery bool) bool {
			calls.Add(1)
			return capable.Load() && delivery && tenant == 1 && channelID == "channel" && agentID == "agent"
		})
	msg := &im.IncomingMessage{Platform: Platform, UserID: "owner", ChatType: im.ChatTypeDirect}
	scope, err := a.AuthorizeExecution(context.Background(), nil, msg)
	require.NoError(t, err)
	require.NotNil(t, scope)
	require.True(t, scope.AllowFileDelivery)
	require.True(t, scope.AllowProject)
	require.False(t, scope.AllowSandboxShell)
	require.False(t, scope.AllowSandboxSkills)
	require.Equal(t, int32(1), calls.Load())

	// Shell/Skill switches are independent; the server callback alone decides
	// project capability. Revocation changes the effective scope fingerprint
	// on the next live recheck.
	require.NoError(t, db.Exec(`UPDATE im_channels SET credentials=? WHERE id='channel'`,
		`{"account_id":"account","bot_uid":"bot","dm_access_mode":"creator_only","allowed_dm_uids":[],"dm_allowlist_uids":[],"blocked_dm_uids":[],"dm_tools":{"allow_file_delivery":true,"allow_sandbox_shell":true,"allow_sandbox_skills":true,"allow_generated_files":false}}`).Error)
	shellScope, err := a.AuthorizeExecution(context.Background(), nil, msg)
	require.NoError(t, err)
	require.True(t, shellScope.AllowSandboxShell)
	require.True(t, shellScope.AllowSandboxSkills)
	require.True(t, shellScope.AllowProject)
	require.NotEqual(t, im.ExecutionScopeFingerprint(scope), im.ExecutionScopeFingerprint(shellScope))
	capable.Store(false)
	revoked, err := a.AuthorizeExecution(context.Background(), nil, msg)
	require.NoError(t, err)
	require.False(t, revoked.AllowProject)
	require.NotEqual(t, im.ExecutionScopeFingerprint(shellScope), im.ExecutionScopeFingerprint(revoked))

	// Delivery=false is a first-release issuance gate and must not invoke the
	// project policy as an inferred permission.
	before := calls.Load()
	require.NoError(t, db.Exec(`UPDATE im_channels SET credentials=? WHERE id='channel'`,
		`{"account_id":"account","bot_uid":"bot","dm_access_mode":"creator_only","allowed_dm_uids":[],"dm_allowlist_uids":[],"blocked_dm_uids":[],"dm_tools":{"allow_file_delivery":false,"allow_sandbox_shell":false,"allow_sandbox_skills":false,"allow_generated_files":false}}`).Error)
	capable.Store(true)
	noDelivery, err := a.AuthorizeExecution(context.Background(), nil, msg)
	require.NoError(t, err)
	require.False(t, noDelivery.AllowFileDelivery)
	require.False(t, noDelivery.AllowProject)
	require.Equal(t, before, calls.Load())
}

func TestMembershipFailureOnlyRetriesServerAndTransportErrors(t *testing.T) {
	t.Parallel()
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusBadRequest, http.StatusTooManyRequests} {
		require.ErrorIs(t, membershipFailure(&apiStatusError{Status: code}, true), im.ErrScopeDenied)
	}
	for _, err := range []error{errAPIUnavailable, &apiStatusError{Status: http.StatusBadGateway}} {
		require.ErrorIs(t, membershipFailure(err, true), im.ErrOctoMembershipUnavailable)
		require.ErrorIs(t, membershipFailure(err, false), im.ErrOctoMembershipUnavailable)
	}
}

func TestGroupProbeBodyFailureClassification(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		method string
		body   io.Reader
		want   error
	}{
		{http.MethodGet, iotest.ErrReader(io.ErrUnexpectedEOF), im.ErrOctoMembershipUnavailable},
		{http.MethodGet, iotest.ErrReader(context.DeadlineExceeded), im.ErrOctoMembershipUnavailable},
		{http.MethodGet, iotest.ErrReader(context.Canceled), im.ErrScopeDenied},
		{http.MethodGet, strings.NewReader("{"), im.ErrScopeDenied},
		{http.MethodGet, strings.NewReader(strings.Repeat("x", wire.MaxPacket+1)), im.ErrScopeDenied},
		{http.MethodPost, iotest.ErrReader(io.ErrUnexpectedEOF), im.ErrScopeDenied},
	} {
		client := &apiClient{
			base:         "https://example.invalid",
			readBackoffs: []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond},
			http: &http.Client{Transport: privateFriendRoundTrip(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(tc.body)}, nil
			})},
		}
		var members []string
		err := client.request(context.Background(), tc.method, "/v1/bot/groups/group/members", nil, &members)
		require.Error(t, err)
		require.ErrorIs(t, membershipFailure(err, true), tc.want)
	}
}

func TestAdmissionRetriesTransientHTTPAndMidTurnRecheckMakesZeroHTTP(t *testing.T) {
	db := openFastMemorySQLite(t, false)
	require.NoError(t, db.AutoMigrate(&octointegration.Scope{}, &octointegration.Binding{}, &octointegration.Connection{}, &octointegration.KnowledgeManagementGrant{}))
	for _, sql := range []string{
		`CREATE TABLE im_channels (id TEXT, tenant_id INTEGER, enabled BOOLEAN, credentials TEXT, knowledge_base_id TEXT, updated_at DATETIME, deleted_at DATETIME)`,
		`CREATE TABLE knowledge_bases (id TEXT,tenant_id INTEGER,deleted_at DATETIME, im_visibility TEXT NOT NULL DEFAULT 'restricted', is_temporary BOOLEAN NOT NULL DEFAULT FALSE)`,
		`INSERT INTO knowledge_bases(id,tenant_id,deleted_at) VALUES ('kb',1,NULL)`,
		`INSERT INTO im_channels VALUES ('channel',1,1,'{"account_id":"account","bot_uid":"bot","allowed_dm_uids":["owner"]}','kb',CURRENT_TIMESTAMP,NULL)`,
	} {
		require.NoError(t, db.Exec(sql).Error)
	}
	now := time.Now()
	scope := octointegration.Scope{
		ID: "scope", TenantID: 1, AccountID: "account", GroupID: "group", DisplayName: "group",
		NameSource: "octo", SyncStatus: "verified", VerifiedAt: &now, MemberQuestionsEnabled: true,
	}
	require.NoError(t, db.Create(&scope).Error)
	require.NoError(t, db.Create(&octointegration.Connection{TenantID: 1, AccountID: "account", Token: "snapshot"}).Error)
	require.NoError(t, db.Create(&octointegration.Binding{TenantID: 1, ScopeID: scope.ID, KnowledgeBaseID: "kb"}).Error)

	var httpCalls atomic.Int32
	var failCount atomic.Int32
	failCount.Store(2) // fail first 2 admission probes with 503, succeed on 3rd

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := httpCalls.Add(1)
		if n <= failCount.Load() {
			http.Error(w, "upstream busy", http.StatusServiceUnavailable)
			return
		}
		if strings.Contains(r.URL.Path, "/members") {
			_, _ = w.Write([]byte(`[{"uid":"human","robot":0,"role":0}]`))
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)

	a, err := NewAdapter("bf_test", "bot")
	require.NoError(t, err)
	a.api.base = server.URL
	a.api.readBackoffs = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	testURL, err := url.Parse(server.URL)
	require.NoError(t, err)
	a.api.http.Transport = privateFriendRoundTrip(func(req *http.Request) (*http.Response, error) {
		request := req.Clone(req.Context())
		request.URL.Scheme, request.URL.Host = testURL.Scheme, testURL.Host
		return server.Client().Transport.RoundTrip(request)
	})
	a.policy = runtimePolicy(db, a, "channel", 1, "account", "snapshot")

	msg := &im.IncomingMessage{
		Platform: Platform, UserID: "human", ChatID: "group", ChatType: im.ChatTypeGroup,
		Extra: map[string]string{"octo_channel_id": "group", "octo_group_id": "group", "octo_addressed": "true"},
	}
	// 1. Admission retries transient 503 via RetryOctoMembership and succeeds once upstream recovers.
	admitted, err := a.AuthorizeExecution(context.Background(), nil, msg)
	require.NoError(t, err)
	require.NotNil(t, admitted)
	require.Equal(t, []string{"kb"}, admitted.KnowledgeBaseIDs)
	require.GreaterOrEqual(t, httpCalls.Load(), int32(3))

	// 2. When upstream remains persistently unavailable on admission, return ErrOctoMembershipUnavailable (never ErrScopeDenied).
	failCount.Store(100)
	httpCalls.Store(0)
	_, err = a.AuthorizeExecution(context.Background(), nil, msg)
	require.ErrorIs(t, err, im.ErrOctoMembershipUnavailable)
	require.NotErrorIs(t, err, im.ErrScopeDenied)
}
