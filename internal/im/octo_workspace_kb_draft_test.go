package im

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	app "github.com/Tencent/WeKnora/internal/application/service"
	filesvc "github.com/Tencent/WeKnora/internal/application/service/file"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type draftKBLookup struct {
	interfaces.KnowledgeBaseService
	db *gorm.DB
}

func (l draftKBLookup) GetKnowledgeBaseByID(ctx context.Context, id string) (*types.KnowledgeBase, error) {
	var kb types.KnowledgeBase
	return &kb, l.db.WithContext(ctx).Where("id=? AND tenant_id=7", id).First(&kb).Error
}

func TestWorkspaceKBDraftNativeLoop(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "loop.db")), &gorm.Config{})
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	require.NoError(t, db.AutoMigrate(&types.Session{}, &types.CustomAgent{}, &types.TenantSandboxConfigEntity{},
		&types.StoredResource{}, &types.ResourceBinding{}, &types.ResourceAccessGrant{}, &types.AuditLog{},
		&types.KnowledgeBase{}, &types.Knowledge{}, &types.Chunk{}, &types.KnowledgeTag{}, &types.KnowledgeTagRelation{},
		&oi.Scope{}, &oi.Binding{}, &oi.KnowledgeManagementGrant{}, &octobusiness.Proposal{}))
	for _, file := range []string{"000098_workspace_policies", "000101_workspace_manifest", "000104_workspace_writes"} {
		ddl, e := os.ReadFile("../../migrations/sqlite/" + file + ".up.sql")
		require.NoError(t, e)
		require.NoError(t, db.Exec(string(ddl)).Error)
	}
	for _, stmt := range []string{
		`INSERT INTO workspace_policies VALUES(7,1,'{"defaults":{"enabled":true,"im":true},"overrides":{}}','operator','test',CURRENT_TIMESTAMP)`,
		`CREATE TABLE im_channels(id TEXT PRIMARY KEY,tenant_id INTEGER,agent_id TEXT,platform TEXT,enabled BOOLEAN,mode TEXT,session_mode TEXT,credentials BLOB,owner_identity_generation TEXT,updated_at DATETIME,deleted_at DATETIME)`,
		`CREATE TABLE im_channel_sessions(id TEXT PRIMARY KEY,im_channel_id TEXT,tenant_id INTEGER,agent_id TEXT,platform TEXT,user_id TEXT,chat_id TEXT,thread_id TEXT DEFAULT '',session_id TEXT,status TEXT,metadata BLOB,updated_at DATETIME,deleted_at DATETIME)`,
	} {
		require.NoError(t, db.Exec(stmt).Error)
	}
	for col, def := range map[string]string{"octo_lifecycle": "TEXT", "octo_content_revision": "BIGINT DEFAULT 0"} {
		if !db.Migrator().HasColumn(&types.Knowledge{}, col) {
			require.NoError(t, db.Exec("ALTER TABLE knowledges ADD COLUMN "+col+" "+def).Error)
		}
	}
	agent := &types.CustomAgent{ID: uuid.NewString(), TenantID: 7, Name: "assistant", Config: types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "cfg", KBSelectionMode: "selected", KnowledgeBases: []string{"open", "bound"}}}
	session := &types.Session{TenantID: 7, SandboxConfigID: "cfg", OwnerAuthSource: types.AuthSourceIM}
	ch := &IMChannel{ID: uuid.NewString(), AgentID: agent.ID, TenantID: 7, Platform: "octo", OwnerIdentityGeneration: uuid.NewString(), Credentials: Credentials(`{"account_id":"account","bot_uid":"bot"}`)}
	require.NoError(t, db.Exec(`INSERT INTO im_channels(id,tenant_id,agent_id,platform,enabled,mode,session_mode,credentials,owner_identity_generation) VALUES(?,7,?,'octo',true,'websocket','user',?,?)`, ch.ID, agent.ID, []byte(ch.Credentials), ch.OwnerIdentityGeneration).Error)
	for _, row := range []any{
		agent, session,
		&types.TenantSandboxConfigEntity{ID: "cfg", TenantID: 7, Name: "office", SandboxType: "docker", Config: &types.TenantSandboxConfig{SandboxType: "docker", Docker: &types.DockerSandboxConfig{Image: "test"}}},
		&oi.Scope{ID: "scope", TenantID: 7, AccountID: "account", GroupID: "group", DisplayName: "Group"},
		&types.KnowledgeBase{ID: "open", TenantID: 7, Name: "Public", IMVisibility: types.KBIMVisibilityTenantPublic},
		&types.KnowledgeBase{ID: "bound", TenantID: 7, Name: "Bound"},
		&oi.Binding{TenantID: 7, ScopeID: "scope", KnowledgeBaseID: "bound"},
		&oi.KnowledgeManagementGrant{TenantID: 7, ScopeID: "scope", KnowledgeBaseID: "open"},
	} {
		require.NoError(t, db.Create(row).Error)
	}
	files := filesvc.NewLocalFileService(t.TempDir(), "")
	repo := repository.NewKnowledgeRepository(db)
	kbs := draftKBLookup{db: db}
	knowledge, err := app.NewKnowledgeService(nil, repo, nil, kbs, nil, nil, nil, nil, nil, nil, files, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil)
	require.NoError(t, err)
	business := app.NewOctoBusiness(db, kbs, knowledge)
	svc := &Service{
		db: db, defaultFileSvc: files, agentService: &stubIMAgentService{agent: agent},
		tenantService: &fileIngestionTenantService{}, octoBusiness: newTestOctoBusinessPort(db, business),
	}
	store := oi.NewStore(db)
	scope := &ExecutionScope{ScopeID: "scope", AccountID: "account", AllowProject: true, CanManageScope: true, Revision: "r"}
	scope.KnowledgeBaseIDs, err = store.QueryKnowledgeBaseIDs(t.Context(), 7, "scope")
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"open", "bound"}, scope.KnowledgeBaseIDs)
	scope.ManageKnowledgeBaseIDs, err = store.ManagedKnowledgeBases(t.Context(), 7, "scope")
	require.NoError(t, err)
	require.Equal(t, []string{"open"}, scope.ManageKnowledgeBaseIDs)
	mapping := &ChannelSession{ID: uuid.NewString(), SessionID: session.ID}
	turn := func(text string) context.Context {
		msg := &IncomingMessage{Platform: "octo", UserID: "employee", ChatID: "group", MessageID: uuid.NewString(), Content: text, ChatType: ChatTypeGroup, Extra: map[string]string{"octo_group_id": "group"}}
		ch.snapshotAdapterIdentity(msg)
		msg.executionScope = scope
		owner, e := validOctoOwnerIdentity(ch.Credentials)
		require.NoError(t, e)
		stable, e := octoStableMappingIdentity(msg, 7, agent.ID, ch.ID, owner)
		require.NoError(t, e)
		metadata, e := json.Marshal(map[string]string{"version": "2", "stable_identity": stable, "execution_scope": scopeFingerprint(scope), "mapping_origin": "v2_native"})
		require.NoError(t, e)
		require.NoError(t, db.Exec(`INSERT OR IGNORE INTO im_channel_sessions(id,im_channel_id,tenant_id,agent_id,platform,user_id,chat_id,session_id,status,metadata) VALUES(?,?,7,?,'octo','employee','group',?,'active',?)`, mapping.ID, ch.ID, agent.ID, session.ID, metadata).Error)
		req := &qaRequest{msg: msg, scope: scope, channelID: ch.ID, channel: ch, adapter: &scopeTestAdapter{scope: scope}}
		ctx := types.WithSessionID(types.WithIMKnowledgeScope(withIMIdentity(t.Context(), ch, msg), scope.KnowledgeBaseIDs), session.ID)
		ctx = svc.businessContext(ctx, req, scope)
		return svc.withIMSandboxGrant(ctx, req.adapter, ch, msg, mapping, session, agent, scope)
	}
	ctx := turn("整理资料")
	checkSource := func(doc, kb, body string) error {
		return octobusiness.VerifyIMSourceEvidence(ctx, db, octobusiness.SourceEvidenceCheck{TenantID: 7, RequireSources: true, References: types.References{
			&types.SearchResult{ID: "chunk-" + doc, KnowledgeID: doc, KnowledgeBaseID: kb, Content: body},
		}})
	}
	var body string
	for _, kb := range scope.KnowledgeBaseIDs {
		id := "doc-" + kb
		require.NoError(t, db.Create(&types.Knowledge{TenantID: 7, ID: id, KnowledgeBaseID: kb, Type: "file", EnableStatus: "enabled"}).Error)
		require.NoError(t, db.Create(&types.Chunk{ID: "chunk-" + id, TenantID: 7, KnowledgeID: id, KnowledgeBaseID: kb, Content: "from " + kb, IsEnabled: true}).Error)
		var chunk types.Chunk
		require.NoError(t, db.Where("knowledge_id=?", id).First(&chunk).Error)
		require.NoError(t, checkSource(id, kb, chunk.Content))
		body += chunk.Content + "\n"
	}
	ws, sc, err := app.OpenSessionWorkspace(ctx, db, files, nil)
	require.NoError(t, err)
	write := func(text, sha string) app.SessionWorkspaceWriteResult {
		v, e := ws.WriteFile(ctx, sc, app.SessionWorkspaceWriteRequest{RelPath: "report.md", Data: []byte(text), ExpectedSHA256: sha, SourceDeps: &types.WorkspaceSourceDeps{DocIDs: []string{"doc-bound", "doc-open"}}})
		require.NoError(t, e)
		return v
	}
	v1 := write(body, "")
	revised := "# Report\n" + body
	v2 := write(revised, v1.SHA256)
	t.Run("prohibitPersistence", func(t *testing.T) {
		for _, call := range []context.Context{
			turn("只在沙箱保存"),
			turn("不要持久化"),
			withIMTurnState(turn("整理资料"), func(st *imTurnState) { st.prohibitPersistence = true }),
			withIMTurnState(turn("只留在沙箱"), func(st *imTurnState) { st.prohibitPersistence = false }),
		} {
			_, e := business.Propose(call, octobusiness.ManagementInput{Action: "save_draft", KnowledgeBaseID: "open", WorkspacePath: "report.md"})
			require.ErrorIs(t, e, shared.ErrDenied)
			var proposals int64
			require.NoError(t, db.Model(&octobusiness.Proposal{}).Count(&proposals).Error)
			require.Zero(t, proposals)
		}
	})
	tools := map[string]types.Tool{}
	for _, tool := range octobusiness.NewTools(business) {
		tools[tool.Name()] = tool
	}
	run := func(call context.Context, name, args string) *types.ToolResult {
		res, e := tools[name].Execute(call, []byte(args))
		require.NoError(t, e)
		return res
	}
	preview := func(rev string) octobusiness.Proposal {
		res := run(turn("保存草稿"), octobusiness.ToolKnowledgePreview, fmt.Sprintf(`{"action":"save_draft","knowledge_base_id":"open","workspace_path":"/workspace/project/report.md","workspace_revision":%q,"content":"untrusted"}`, rev))
		require.True(t, res.Success, res.Error)
		var row octobusiness.Proposal
		require.NoError(t, json.Unmarshal([]byte(res.Output), &row))
		require.Equal(t, "确认 "+row.ID, row.ConfirmationCommand)
		require.NotContains(t, res.Output, "untrusted")
		require.NotContains(t, res.Output, "workspace_session")
		return row
	}
	count := func(n int64) {
		var got int64
		require.NoError(t, db.Model(&types.Knowledge{}).Where("type=?", types.KnowledgeTypeManual).Count(&got).Error)
		require.Equal(t, n, got)
	}
	row := preview("")
	require.Contains(t, string(row.Result), v2.SHA256)
	require.Contains(t, string(row.Result), v2.RevisionID)
	require.Contains(t, string(row.Result), `"name":"report"`)
	var stored octobusiness.Proposal
	require.NoError(t, db.First(&stored, "id=?", row.ID).Error)
	var input octobusiness.ManagementInput
	require.NoError(t, json.Unmarshal(stored.Payload, &input))
	require.Equal(t, revised, input.Content)
	require.Equal(t, "report.md", input.WorkspacePath)
	require.Equal(t, v2.SHA256, input.WorkspaceSHA256)
	require.NotEmpty(t, input.WorkspaceRevision)
	require.Equal(t, v2.RevisionID, input.WorkspaceRevision)
	// This native user can still query the public library, but has lost
	// the separate maintenance grant. Neither propose nor confirm may write.
	scope.ManageKnowledgeBaseIDs = nil
	viewer := turn("保存草稿")
	require.True(t, types.IMKnowledgeScopeAllows(viewer, "open"))
	_, err = business.Propose(viewer, octobusiness.ManagementInput{Action: "save_draft", KnowledgeBaseID: "open", WorkspacePath: "report.md"})
	require.ErrorIs(t, err, shared.ErrDenied)
	var proposals int64
	require.NoError(t, db.Model(&octobusiness.Proposal{}).Count(&proposals).Error)
	require.EqualValues(t, 1, proposals)
	_, err = business.Confirm(turn(row.ConfirmationCommand), row.ID, false)
	require.ErrorIs(t, err, shared.ErrDenied)
	scope.ManageKnowledgeBaseIDs = []string{"open"}
	confirm := func(row octobusiness.Proposal, text string) *types.ToolResult {
		return run(turn(text), octobusiness.ToolKnowledgeConfirm, fmt.Sprintf(`{"proposal_id":%q,"decision":"confirm"}`, row.ID))
	}
	require.False(t, confirm(row, "确认").Success)
	// /new keeps the same group and user. A reply there must not consume
	// the pending operation; the original session confirms it below.
	for _, cancel := range []bool{false, true} {
		command := row.ConfirmationCommand
		if cancel {
			command = row.CancellationCommand
		}
		call := turn(command)
		identity, ok := types.IMWorkspaceIdentityFromContext(call)
		require.True(t, ok)
		identity.SessionID = uuid.NewString()
		other := types.WithIMWorkspaceIdentity(types.WithSessionID(call, identity.SessionID), identity)
		_, e := business.Confirm(other, row.ID, cancel)
		require.ErrorIs(t, e, shared.ErrDenied)
		var pending octobusiness.Proposal
		require.NoError(t, db.First(&pending, "id=?", row.ID).Error)
		require.Equal(t, "pending", pending.Status)
		require.Equal(t, stored.UpdatedAt, pending.UpdatedAt)
	}
	count(0)
	for i, want := range []string{revised, body} {
		if i == 1 {
			row = preview(v1.RevisionID)
		}
		res := confirm(row, row.ConfirmationCommand)
		require.True(t, res.Success, res.Error)
		count(int64(i + 1))
		var saved types.Knowledge
		require.NoError(t, db.Where("type=?", types.KnowledgeTypeManual).Order("created_at DESC").First(&saved).Error)
		meta, e := saved.ManualMetadata()
		require.NoError(t, e)
		require.Equal(t, want, meta.Content)
		require.Equal(t, types.ManualKnowledgeStatusDraft, meta.Status)
		require.False(t, types.IsCurrentReferenceDocument(&saved))
		require.False(t, types.IsPublishedKnowledgeForAnswer(&saved))
		// A stale index hit must not make an unpublished document citable.
		require.NoError(t, db.Create(&types.Chunk{ID: "chunk-" + saved.ID, TenantID: 7, KnowledgeID: saved.ID, KnowledgeBaseID: "open", Content: want, IsEnabled: true}).Error)
		require.Error(t, checkSource(saved.ID, "open", want))
		require.False(t, run(viewer, octobusiness.ToolKnowledgeDocuments, fmt.Sprintf(`{"action":"get","knowledge_base_id":"open","knowledge_id":%q}`, saved.ID)).Success)
		require.True(t, confirm(row, row.ConfirmationCommand).Success)
		count(int64(i + 1))
	}
	cancelled := preview("")
	_, err = business.Confirm(turn(cancelled.CancellationCommand), cancelled.ID, true)
	require.NoError(t, err)
	count(2)
	stale := preview("")
	sameBytes := preview("")
	v3 := write("third", v2.SHA256)
	_, err = business.Confirm(turn(stale.ConfirmationCommand), stale.ID, false)
	require.ErrorIs(t, err, shared.ErrConflict)
	v4 := write(revised, v3.SHA256)
	require.Equal(t, v2.SHA256, v4.SHA256)
	require.NotEqual(t, v2.RevisionID, v4.RevisionID)
	_, err = business.Confirm(turn(sameBytes.ConfirmationCommand), sameBytes.ID, false)
	require.ErrorIs(t, err, shared.ErrConflict)
	count(2)
	revoked := preview(v1.RevisionID)
	reply := turn(revoked.ConfirmationCommand)
	scope.KnowledgeBaseIDs = []string{"open"}
	_, err = business.Confirm(reply, revoked.ID, false)
	require.ErrorIs(t, err, shared.ErrDenied)
	scope.KnowledgeBaseIDs, err = store.QueryKnowledgeBaseIDs(t.Context(), 7, "scope")
	require.NoError(t, err)
	for _, change := range []map[string]any{
		{"enable_status": "disabled"},
		{"type": types.KnowledgeTypeManual, "metadata": `{"status":"draft"}`},
		{"deleted_at": gorm.Expr("CURRENT_TIMESTAMP")},
	} {
		row = preview(v1.RevisionID)
		require.NoError(t, db.Model(&types.Knowledge{}).Where("id=?", "doc-open").UpdateColumns(change).Error)
		_, err = business.Confirm(turn(row.ConfirmationCommand), row.ID, false)
		require.ErrorIs(t, err, shared.ErrDenied)
		require.NoError(t, db.Unscoped().Model(&types.Knowledge{}).Where("id=?", "doc-open").UpdateColumns(map[string]any{"type": "file", "enable_status": "enabled", "deleted_at": nil, "metadata": nil}).Error)
	}
	row = preview("")
	require.NoError(t, db.Delete(&types.KnowledgeBase{}, "id=?", "bound").Error)
	_, err = business.Confirm(turn(row.ConfirmationCommand), row.ID, false)
	require.ErrorIs(t, err, shared.ErrDenied)
	count(2)
}
