package im

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type permissionAdapter struct {
	*bridgeAdapter
	state string
	reads int
	check func(*IncomingMessage) (*ExecutionScope, error)
}

func (a *permissionAdapter) RuntimeStatus() ChannelRuntimeStatus {
	return ChannelRuntimeStatus{State: a.state}
}

func (a *permissionAdapter) AuthorizeExecution(_ context.Context, _ *IMChannel, msg *IncomingMessage) (*ExecutionScope, error) {
	a.reads++
	return a.check(msg)
}

func permissionFixture(t *testing.T) (context.Context, *Service, *permissionAdapter) {
	t.Helper()
	f := newBridgeFixture(t)
	db := f.service.db
	require.NoError(t, db.AutoMigrate(&octointegration.Scope{}, &octointegration.Connection{}))
	require.NoError(t, db.Create(&octointegration.Connection{TenantID: 7, AccountID: "account", Token: "fixture"}).Error)
	for _, sql := range []string{
		"CREATE TABLE knowledge_bases (id TEXT,tenant_id INTEGER,deleted_at DATETIME,im_visibility TEXT NOT NULL DEFAULT 'restricted', is_temporary BOOLEAN NOT NULL DEFAULT FALSE)",
		"CREATE TABLE tenant_members (user_id TEXT,tenant_id INTEGER,status TEXT,role TEXT,deleted_at DATETIME)",
		"CREATE TABLE users (id TEXT,is_active BOOLEAN,deleted_at DATETIME)",
		"INSERT INTO users VALUES ('admin',1,NULL)",
		"INSERT INTO tenant_members VALUES ('admin',7,'active','admin',NULL)",
	} {
		require.NoError(t, db.Exec(sql).Error)
	}
	start := time.Now()
	for id, child := range map[string]string{"scope:group": "", "scope:child": "child", "outside": ""} {
		tenant := uint64(7)
		if id == "outside" {
			tenant = 9
		}
		require.NoError(t, db.Create(&octointegration.Scope{ID: id, TenantID: tenant, GroupID: "group", AccountID: "account", SubareaID: child, NameSource: "octo", SyncStatus: "verified", VerifiedAt: &start, MemberQuestionsEnabled: true}).Error)
	}
	creds := Credentials(`{"account_id":"account","bot_uid":"bot","dm_access_mode":"allowlist","dm_allowlist_uids":["employee"],"dm_knowledge_base_ids":["private-doc"]}`)
	require.NoError(t, db.Exec("UPDATE im_channels SET credentials=?", []byte(creds)).Error)
	f.service.channels["channel"].Channel.Credentials = creds
	a := &permissionAdapter{bridgeAdapter: f.adapter, state: "online"}
	f.service.channels["channel"].Adapter = a
	a.check = func(msg *IncomingMessage) (*ExecutionScope, error) {
		require.Equal(t, "employee", msg.UserID)
		require.Empty(t, msg.Content)
		if msg.ChatType == ChatTypeDirect {
			require.Empty(t, msg.ChatID)
			return &ExecutionScope{AccountID: "account", ScopeID: "dm:employee", Revision: "1", KnowledgeBaseIDs: []string{"private-doc"}}, nil
		}
		require.Equal(t, "group", msg.Extra["octo_group_id"])
		require.Equal(t, msg.ChatID, msg.Extra["octo_channel_id"])
		id := "scope:group"
		if msg.Extra["octo_subarea_id"] != "" {
			require.Equal(t, "group____child", msg.ChatID)
			id = "scope:child"
		}
		return &ExecutionScope{AccountID: "account", ScopeID: id, Revision: "2", KnowledgeBaseIDs: []string{"confidential", "confidential"}}, nil
	}
	ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7))
	ctx = types.WithCaller(ctx, types.Caller{UserID: "admin", TenantID: 7, Role: types.TenantRoleAdmin})
	return types.WithPrincipal(ctx, types.Principal{ID: "admin", Type: types.PrincipalWebUser}), f.service, a
}

func TestOctoPermissionPreview(t *testing.T) {
	ctx, s, a := permissionFixture(t)
	for _, scope := range []string{"scope:group", "scope:child", ""} {
		channel := "by-scope"
		if scope == "" {
			channel = "channel"
		}
		result, err := s.PreviewOctoPermissions(ctx, channel, scope, "employee", scope == "")
		require.NoError(t, err)
		require.Equal(t, "allowed", result.Decision)
		require.False(t, result.CheckedAt.IsZero())
		require.Equal(t, 1, result.KnowledgeCount)
		require.Equal(t, "denied", result.Capabilities["mcp"])
		require.Equal(t, "unknown", result.Capabilities["collaboration"])
		require.ElementsMatch(t, []string{"scope_disabled", "agent_disabled"}, result.Restrictions["public_web"])
		require.Contains(t, result.Restrictions["skills"], "not_configured")
		if scope == "" {
			require.Contains(t, result.Restrictions["relay"], "channel_disabled")
		}
		payload, err := json.Marshal(result)
		require.NoError(t, err)
		for _, sensitive := range []string{"employee", "confidential", "private-doc", "account", "bot_uid", "scope:child"} {
			require.NotContains(t, string(payload), sensitive)
		}
	}
	require.Equal(t, 3, a.reads)
	require.Empty(t, a.replies)
	var n int64
	require.NoError(t, s.db.Table("sessions").Count(&n).Error)
	require.Zero(t, n)
}

func TestOctoPermissionPreviewGateCombinations(t *testing.T) {
	channel := &IMChannel{Platform: "octo", Credentials: Credentials(`{"collaboration":{"mode":"off"}}`)}
	agent := &types.CustomAgent{Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning, WebSearchEnabled: true, SandboxConfigID: "dedicated", SkillsSelectionMode: "selected", SelectedSkills: []string{"guide"}, Collaboration: &types.CollaborationConfig{Mode: types.CollaborationModeOff}}}
	scope := &ExecutionScope{ScopeID: "room", KnowledgeBaseIDs: []string{"kb"}, AllowSandboxShell: true, AllowSandboxSkills: true, AllowPublicWeb: true}
	out := previewOctoAgent(channel, agent, scope)
	require.Equal(t, "allowed", out.Capabilities["public_web"])
	require.Equal(t, "unknown", out.Capabilities["skills"])
	require.Equal(t, "unknown", out.Capabilities["sandbox"])
	require.ElementsMatch(t, []string{"channel_disabled", "agent_disabled"}, out.Restrictions["collaboration"])
	agent.Config.AllowedTools = []string{}
	out = previewOctoAgent(channel, agent, scope)
	require.Equal(t, "denied", out.Capabilities["knowledge"])
	require.Equal(t, "denied", out.Capabilities["public_web"])
	require.Zero(t, out.KnowledgeCount)
}

func TestOctoPermissionPreviewRevocationAndUnknown(t *testing.T) {
	ctx, s, a := permissionFixture(t)
	for _, bad := range []context.Context{
		types.WithCaller(ctx, types.Caller{TenantID: 7, UserID: "admin", Role: types.TenantRoleViewer}),
		types.WithExecutionTenant(ctx, 9),
		types.WithPrincipal(ctx, types.Principal{ID: "admin", Type: types.PrincipalWebUser, ActingVia: "automation"}),
		types.WithTenantAPIKeyScope(ctx, types.TenantAPIKeyScope{}),
	} {
		_, err := s.PreviewOctoPermissions(bad, "by-scope", "scope:group", "employee", false)
		require.ErrorIs(t, err, ErrWebOwnerForbidden)
	}
	denied, err := s.PreviewOctoPermissions(ctx, "channel", "", "not-listed", true)
	require.NoError(t, err)
	require.Equal(t, "denied", denied.Decision)
	outside, err := s.PreviewOctoPermissions(ctx, "by-scope", "outside", "employee", false)
	require.NoError(t, err)
	require.Equal(t, "unknown", outside.Decision)
	a.state = "reconnecting"
	result, err := s.PreviewOctoPermissions(ctx, "by-scope", "scope:group", "employee", false)
	require.NoError(t, err)
	require.Equal(t, "offline", result.Reason)
	require.Zero(t, a.reads)
	a.state = "online"
	original := a.check
	a.check = func(msg *IncomingMessage) (*ExecutionScope, error) {
		scope, err := original(msg)
		scope.AccountID = "other"
		return scope, err
	}
	result, err = s.PreviewOctoPermissions(ctx, "channel", "", "employee", true)
	require.NoError(t, err)
	require.Equal(t, "unknown", result.Decision)
	require.Zero(t, result.KnowledgeCount)
	a.check = func(msg *IncomingMessage) (*ExecutionScope, error) {
		require.NoError(t, s.db.Exec("UPDATE tenant_members SET role='viewer'").Error)
		return original(msg)
	}
	_, err = s.PreviewOctoPermissions(ctx, "by-scope", "scope:child", "employee", false)
	require.ErrorIs(t, err, ErrWebOwnerForbidden)
	require.Empty(t, a.replies)
}

type permissionRelayAdapter struct {
	*permissionAdapter
	ProductRelay
}

func TestPreviewOctoDMExternalRelay(t *testing.T) {
	ctx, s, adapter := permissionFixture(t)
	db := s.db
	require.NoError(t, db.AutoMigrate(&types.CustomAgent{}, &octointegration.ExpertPolicy{}))
	agent := s.agentService.(*stubIMAgentService).agent
	require.NoError(t, db.Create(agent).Error)
	state := s.channels["channel"]
	check := func(capability, reason string) {
		t.Helper()
		out, err := s.PreviewOctoPermissions(ctx, "channel", "", "employee", true)
		require.NoError(t, err)
		require.Equal(t, "allowed", out.Decision)
		require.Equal(t, capability, out.Capabilities["relay"])
		require.Equal(t, []string{reason}, out.Restrictions["relay"])
	}
	set := func(mode string) {
		t.Helper()
		require.NoError(t, db.Exec(`UPDATE im_channels SET credentials=json_set(credentials,
			'$.collaboration',json_object('mode',?,'allow_dm_external_relay',json('true')))`, mode).Error)
		require.NoError(t, db.First(state.Channel).Error)
	}
	check("denied", "channel_disabled")
	set("off")
	check("denied", "channel_disabled")
	set("auto")
	check("denied", "adapter_unavailable")
	state.Adapter = &permissionRelayAdapter{adapter, stubProductRelayAdapter{}}
	check("unknown", "runtime_required")
	require.NoError(t, db.Create(&octointegration.ExpertPolicy{
		TenantID: 7, Kind: "agent", OwnerID: "agent", Mode: "disabled", Strategy: "inherit", TargetIDs: "[]", Revision: 1,
	}).Error)
	check("denied", "policy_disabled")
	require.Empty(t, adapter.replies)
	for n, want := range map[int]string{125: "unknown", 126: "denied"} {
		scope := &ExecutionScope{ScopeID: "dm:" + strings.Repeat("a", n), KnowledgeBaseIDs: []string{"kb"}}
		out := previewOctoAgent(state.Channel, agent, scope)
		require.Equal(t, want, out.Capabilities["relay"])
	}
}

func TestOctoPermissionPreviewTenantPublic(t *testing.T) {
	ctx, s, a := permissionFixture(t)
	require.NoError(t, s.db.Exec("INSERT INTO knowledge_bases(id,tenant_id,deleted_at,im_visibility) VALUES ('other',8,NULL,'tenant_public'),('gone',7,CURRENT_TIMESTAMP,'tenant_public'),('public',7,NULL,'tenant_public'),('private-doc',7,NULL,'restricted')").Error)
	for _, tc := range []struct {
		explicit string
		live     []string
	}{
		{"[]", []string{"public"}},
		{`["private-doc"]`, []string{"public", "private-doc"}},
		{`["private-doc","public"]`, []string{"public", "private-doc"}},
	} {
		cfg := Credentials(`{"account_id":"account","bot_uid":"bot","dm_access_mode":"allowlist","dm_allowlist_uids":["employee"],"dm_knowledge_base_ids":` + tc.explicit + `}`)
		require.NoError(t, s.db.Exec("UPDATE im_channels SET credentials=?", []byte(cfg)).Error)
		s.channels["channel"].Channel.Credentials = cfg
		a.check = func(*IncomingMessage) (*ExecutionScope, error) {
			return &ExecutionScope{AccountID: "account", ScopeID: "dm:employee", Revision: "1", KnowledgeBaseIDs: tc.live}, nil
		}
		out, err := s.PreviewOctoPermissions(ctx, "channel", "", "employee", true)
		require.NoError(t, err)
		require.Equal(t, "allowed", out.Decision)
		require.Equal(t, len(tc.live), out.KnowledgeCount)
		denied, err := s.PreviewOctoPermissions(ctx, "channel", "", "stranger", true)
		require.NoError(t, err)
		require.Equal(t, "denied", denied.Decision)
	}
	require.NoError(t, s.db.Exec("UPDATE knowledge_bases SET im_visibility='restricted' WHERE id='public'").Error)
	cfg := Credentials(`{"account_id":"account","bot_uid":"bot","dm_access_mode":"creator_only","dm_knowledge_base_ids":[]}`)
	require.NoError(t, s.db.Exec("UPDATE im_channels SET credentials=?", []byte(cfg)).Error)
	s.channels["channel"].Channel.Credentials = cfg
	empty, err := s.PreviewOctoPermissions(ctx, "channel", "", "employee", true)
	require.NoError(t, err)
	require.Equal(t, "denied", empty.Decision)
	require.Equal(t, []string{"no_knowledge"}, empty.Restrictions["knowledge"])
	require.NoError(t, s.db.Exec("DROP TABLE knowledge_bases").Error)
	out, err := s.PreviewOctoPermissions(ctx, "channel", "", "employee", true)
	require.NoError(t, err)
	require.Equal(t, "unknown", out.Decision)
	require.Equal(t, 3, a.reads)
}

type permissionOpenPort struct {
	OctoIntegrationPort
}

func (p permissionOpenPort) ResolveOpenScope(_ context.Context, conn OctoConnectionInfo, channelID, agentID, bot, scopeID string, private bool) (*OctoOpenScope, error) {
	if conn.TenantID != 7 || conn.AccountID != "account" || channelID != "channel" || agentID != "agent" || bot != "bot" || scopeID != "" || !private {
		return nil, ErrOctoDenied
	}
	return &OctoOpenScope{KnowledgeIDs: []string{"open"}, Revision: "release"}, nil
}

func TestOctoPermissionPreviewOpenAndPublic(t *testing.T) {
	ctx, s, a := permissionFixture(t)
	s.octoIntegration = permissionOpenPort{s.integrationPort()}
	cfg := Credentials(`{"account_id":"account","bot_uid":"bot","dm_access_mode":"allowlist","dm_allowlist_uids":["employee"],"dm_knowledge_base_ids":[]}`)
	require.NoError(t, s.db.Exec("UPDATE im_channels SET credentials=?", []byte(cfg)).Error)
	s.channels["channel"].Channel.Credentials = cfg
	live := []string{"open"}
	a.check = func(*IncomingMessage) (*ExecutionScope, error) {
		return &ExecutionScope{AccountID: "account", ScopeID: "dm:employee", Revision: "1", KnowledgeBaseIDs: live, OpenOriginals: "release", OriginalKnowledgeBaseIDs: []string{"open"}}, nil
	}
	check := func(decision string, n int) {
		t.Helper()
		out, err := s.PreviewOctoPermissions(ctx, "channel", "", "employee", true)
		require.NoError(t, err)
		require.Equal(t, decision, out.Decision)
		require.Equal(t, n, out.KnowledgeCount)
	}
	check("allowed", 1)
	require.NoError(t, s.db.Exec("INSERT INTO knowledge_bases(id,tenant_id,im_visibility) VALUES ('public',7,'tenant_public')").Error)
	check("unknown", 0)
	live = []string{"open", "public"}
	check("allowed", 2)
	// The open selection replaces explicit bindings, even when nonempty.
	cfg = Credentials(`{"account_id":"account","bot_uid":"bot","dm_access_mode":"allowlist","dm_allowlist_uids":["employee"],"dm_knowledge_base_ids":["explicit"]}`)
	require.NoError(t, s.db.Exec("UPDATE im_channels SET credentials=?", []byte(cfg)).Error)
	s.channels["channel"].Channel.Credentials = cfg
	check("allowed", 2)
	require.NoError(t, s.db.Exec("DELETE FROM octo_connections").Error)
	check("unknown", 0)
	require.Equal(t, 4, a.reads)
}
