package im

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/service"
	filesvc "github.com/Tencent/WeKnora/internal/application/service/file"
	"github.com/google/uuid"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestWorkspaceIdentityAdmission(t *testing.T) {
	agent := &types.CustomAgent{ID: "assistant", TenantID: 7, Config: types.CustomAgentConfig{SandboxConfigID: "cfg"}}
	scope := &ExecutionScope{AllowFileDelivery: true, AllowSandboxShell: true, Revision: fmt.Sprint(uuid.NewString(), uuid.NewString(), time.Now().UTC(), uuid.NewString())}
	b := &octoExecutionBinding{
		tenantID: 7, channelID: "connection", accountID: "bot", sessionID: "session", agentID: "assistant", mappingID: "mapping", scopeID: "scope",
		msg: IncomingMessage{ChatType: ChatTypeGroup, Platform: platformOcto, UserID: "employee", Extra: map[string]string{"octo_group_id": "group", "octo_subarea_id": "thread"}},
	}
	bind := func() (types.IMWorkspaceIdentity, bool) {
		return types.IMWorkspaceIdentityFromContext(withBoundIMSandboxGrant(t.Context(), b, agent, scope))
	}
	_, ok := bind()
	require.False(t, ok)
	b.msg.octoIdentity = []byte("{}")
	b.msg.octoIdentityGeneration = "first"
	actor, ok := bind()
	require.True(t, ok)
	require.Equal(t, "subchannel", actor.ConversationKind)
	require.Equal(t, "thread", actor.SubchannelID)
	require.Equal(t, "mapping", actor.MappingID)
	require.Len(t, actor.Revision, 64)
	initial := actor.Revision
	scope.OpenOriginals = uuid.NewString()
	scope.Revision += ":open:" + scope.OpenOriginals
	scope.KnowledgeBaseIDs = append(scope.KnowledgeBaseIDs, "another-kb")
	scope.AllowPublicWeb = true
	scope.AllowSandboxSkills = true
	actor, ok = bind()
	require.True(t, ok)
	require.Equal(t, initial, actor.Revision)
	require.Equal(t, initial, actor.StableIdentity)
	for _, kind := range []ChatType{ChatTypeGroup, ChatTypeDirect} {
		t.Run(string(kind), func(t *testing.T) { checkNativeWorkspaceAdmission(t, kind) })
	}
	b.msg.ChatType = ChatTypeDirect
	_, ok = bind()
	require.False(t, ok)
	b.msg.Extra = nil
	actor, ok = bind()
	require.True(t, ok)
	require.Equal(t, "employee", actor.ConversationID)
	require.Equal(t, "private", actor.ConversationKind)
}

func TestWorkspaceIdentityAllowsMigratedEmptyOwnerGeneration(t *testing.T) {
	agent := &types.CustomAgent{ID: "assistant", TenantID: 7, Config: types.CustomAgentConfig{SandboxConfigID: "cfg"}}
	scope := &ExecutionScope{
		AccountID: "account", ScopeID: "scope", AllowFileDelivery: true,
		AllowSandboxShell: true, Revision: "legacy-empty-generation",
	}
	msg := &IncomingMessage{
		Platform: "octo", UserID: "employee", ChatType: ChatTypeGroup, ChatID: "group",
		Extra:        map[string]string{"octo_group_id": "group", "octo_channel_id": "group"},
		octoIdentity: []byte(`{"account_id":"account","bot_uid":"bot"}`),
		// A row migrated before owner_identity_generation existed keeps "".
		octoIdentityGeneration: "", executionScope: scope,
	}
	owner, err := validOctoOwnerIdentity(msg.octoIdentity)
	require.NoError(t, err)
	stable, err := octoStableMappingIdentity(msg, 7, agent.ID, "connection", owner)
	require.NoError(t, err)
	b := &octoExecutionBinding{
		tenantID: 7, channelID: "connection", accountID: "account", sessionID: "session",
		agentID: agent.ID, mappingID: "mapping", scopeID: scope.ScopeID, stableIdentity: stable, msg: *msg,
	}
	ctx := withBoundIMSandboxGrant(t.Context(), b, agent, scope)
	identity, ok := types.IMWorkspaceIdentityFromContext(ctx)
	require.True(t, ok)
	require.Equal(t, octoLegacyEmptyOwnerGeneration, identity.BotGeneration)
	require.Equal(t, stable, identity.StableIdentity)

	rotated := *msg
	rotated.octoIdentityGeneration = "rotated"
	next, err := octoStableMappingIdentity(&rotated, 7, agent.ID, "connection", owner)
	require.NoError(t, err)
	require.NotEqual(t, stable, next)
	require.False(t, octoOwnerGenerationMatches("", "rotated"))
}

func checkNativeWorkspaceAdmission(t *testing.T, kind ChatType) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "native.db")), &gorm.Config{})
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	require.NoError(t, db.AutoMigrate(&types.Session{}, &types.CustomAgent{}, &types.TenantSandboxConfigEntity{}))
	for _, stmt := range []string{
		`CREATE TABLE im_channels(id TEXT PRIMARY KEY,tenant_id INTEGER,agent_id TEXT,platform TEXT,enabled BOOLEAN,mode TEXT,session_mode TEXT,credentials BLOB,owner_identity_generation TEXT,updated_at DATETIME,deleted_at DATETIME)`,
		`CREATE TABLE im_channel_sessions(id TEXT PRIMARY KEY,im_channel_id TEXT,tenant_id INTEGER,agent_id TEXT,platform TEXT,user_id TEXT,chat_id TEXT,thread_id TEXT DEFAULT '',session_id TEXT,status TEXT,metadata BLOB,updated_at DATETIME,deleted_at DATETIME)`,
		`CREATE TABLE workspace_policies(tenant_id INTEGER PRIMARY KEY,revision BIGINT,settings TEXT)`,
		`INSERT INTO workspace_policies VALUES(7,1,'{"defaults":{"enabled":true,"im":true},"overrides":{}}')`,
	} {
		require.NoError(t, db.Exec(stmt).Error)
	}
	id := uuid.NewString()
	ch := &IMChannel{ID: uuid.NewString(), AgentID: id, TenantID: 7, Platform: "octo", OwnerIdentityGeneration: uuid.NewString(), Credentials: Credentials(`{"account_id":"account","bot_uid":"bot"}`)}
	require.NoError(t, db.Exec(`INSERT INTO im_channels(id,tenant_id,agent_id,platform,enabled,mode,session_mode,credentials,owner_identity_generation) VALUES(?,7,?,'octo',true,'websocket','user',?,?)`, ch.ID, id, []byte(ch.Credentials), ch.OwnerIdentityGeneration).Error)
	agent := &types.CustomAgent{ID: id, TenantID: 7, Name: "assistant", Config: types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "cfg"}}
	require.NoError(t, db.Create(agent).Error)
	session := &types.Session{TenantID: 7, SandboxConfigID: "cfg", OwnerAuthSource: types.AuthSourceIM}
	require.NoError(t, db.Create(session).Error)
	cfg := &types.TenantSandboxConfigEntity{ID: "cfg", TenantID: 7, Name: "office", SandboxType: "docker", Config: &types.TenantSandboxConfig{SandboxType: "docker", Docker: &types.DockerSandboxConfig{Image: "test"}}}
	require.NoError(t, db.Create(cfg).Error)
	msg := &IncomingMessage{ChatType: kind, Platform: "octo", UserID: "employee", ChatID: "dm"}
	ch.snapshotAdapterIdentity(msg)
	scope := &ExecutionScope{ScopeID: "dm:employee", AccountID: "account", AllowFileDelivery: true, AllowSandboxShell: true, KnowledgeBaseIDs: []string{"kb"}, Revision: fmt.Sprint(ch.ID, id, time.Now().UTC())}
	threadID := ""
	if kind == ChatTypeGroup {
		scope.ScopeID = uuid.NewString()
		scope.Revision += scope.ScopeID
		msg.ChatID = "group____thread"
		msg.Extra = map[string]string{"octo_group_id": "group", "octo_subarea_id": "thread"}
		threadID = "thread"
	} else {
		msg.ChatID = ""
		scope.OpenOriginals = uuid.NewString()
		scope.Revision += ":open:" + scope.OpenOriginals
	}
	require.Greater(t, len(scope.Revision), 128)
	msg.executionScope = scope
	owner, err := validOctoOwnerIdentity(ch.Credentials)
	require.NoError(t, err)
	stable, err := octoStableMappingIdentity(msg, 7, id, ch.ID, owner)
	require.NoError(t, err)
	metadata, err := json.Marshal(map[string]string{
		"version": "2", "stable_identity": stable, "execution_scope": scopeFingerprint(scope), "mapping_origin": "v2_native",
	})
	require.NoError(t, err)
	mapping := &ChannelSession{ID: uuid.NewString(), SessionID: session.ID}
	require.NoError(t, db.Exec(`INSERT INTO im_channel_sessions(id,im_channel_id,tenant_id,agent_id,platform,user_id,chat_id,thread_id,session_id,status,metadata) VALUES(?,?,7,?,'octo',?,?,?,?,'active',?)`, mapping.ID, ch.ID, id, msg.UserID, msg.ChatID, threadID, session.ID, metadata).Error)
	svc := &Service{db: db, agentService: &stubIMAgentService{agent: agent}, tenantService: &fileIngestionTenantService{}}
	ctx := types.WithSessionID(types.WithIMKnowledgeScope(withIMIdentity(t.Context(), ch, msg), scope.KnowledgeBaseIDs), session.ID)
	ctx = svc.withIMSandboxGrant(ctx, &scopeTestAdapter{scope: scope}, ch, msg, mapping, session, agent, scope)
	admission := func(context.Context, *gorm.DB, service.WorkspaceScope, string, *service.WorkspaceManifest) (service.WorkspacePolicyInput, error) {
		return service.WorkspacePolicyInput{Pin: service.SandboxPin{TenantID: 7, ConfigID: "cfg"}, Writable: true, FileDelivery: true, Authorized: true, Supported: true, Isolated: true, StorageRemaining: 1024}, nil
	}
	fs := filesvc.NewLocalFileService(t.TempDir(), "")
	_, _, err = service.OpenWorkspaceProject(ctx, db, fs, "project", nil, admission)
	require.ErrorIs(t, err, service.ErrWorkspaceUnavailable)
	_, project, err := service.EnsureIMWorkspaceProject(ctx, db, fs, nil, admission)
	require.NoError(t, err)
	require.Len(t, project.Generation, 64)
	require.Equal(t, msg.UserID, project.Subject)
	scope.Revision += "changed"
	_, reopened, err := service.OpenIMWorkspaceProject(ctx, db, fs, nil, admission)
	require.NoError(t, err)
	require.Equal(t, project.ProjectID, reopened.ProjectID)
	scope.AllowSandboxShell = false
	_, _, err = service.OpenIMWorkspaceProject(ctx, db, fs, nil, admission)
	require.ErrorIs(t, err, service.ErrWorkspaceUnavailable)
}
