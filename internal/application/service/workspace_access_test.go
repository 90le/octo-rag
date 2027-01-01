package service

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/application/repository"
	filesvc "github.com/Tencent/WeKnora/internal/application/service/file"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type workspaceTestShare struct {
	agent *types.CustomAgent
	role  types.TenantRole
}

func (s *workspaceTestShare) GetSharedAgentForTenant(_ context.Context, tenant uint64, role types.TenantRole, id string, source ...uint64) (*types.CustomAgent, error) {
	if len(source) != 1 || source[0] != 8 || tenant != 7 || id != "agent" {
		return nil, ErrWorkspaceUnavailable
	}
	s.role = role
	return s.agent, nil
}

func workspaceAccessFixture(t *testing.T) (*gorm.DB, context.Context, interfaces.FileService, WorkspaceAdmission) {
	t.Helper()
	policy, repo := workspacePolicyDB(t)
	db := repo.db
	require.NoError(t, db.AutoMigrate(&types.Session{}, &types.TenantMember{}, &types.TenantSandboxConfigEntity{},
		&types.CustomAgent{}, &types.StoredResource{}, &types.ResourceBinding{}, &types.ResourceAccessGrant{}, &types.AuditLog{}))
	createSandboxOriginTable(t, db)
	ddl, err := os.ReadFile("../../../migrations/sqlite/000101_workspace_manifest.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(ddl)).Error)
	ddl, err = os.ReadFile("../../../migrations/sqlite/000104_workspace_writes.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(ddl)).Error)
	admin := workspacePolicyCtx(7, types.TenantRoleAdmin)
	_, err = policy.WorkspacePolicySettings(admin, 7, "", policyPatch(0, `{"enabled":true,"web":true,"im":true}`))
	require.NoError(t, err)
	require.NoError(t, db.Create(&types.TenantMember{UserID: "operator", TenantID: 7, Role: types.TenantRoleContributor, Status: types.TenantMemberStatusActive, JoinedAt: time.Now()}).Error)
	require.NoError(t, db.Create(&types.TenantSandboxConfigEntity{ID: "cfg", TenantID: 7, Name: "office", SandboxType: "docker", Config: &types.TenantSandboxConfig{SandboxType: "docker", Docker: &types.DockerSandboxConfig{Image: "test"}}}).Error)
	require.NoError(t, db.Create(&types.CustomAgent{TenantID: 7, ID: "agent", Name: "assistant", Config: types.CustomAgentConfig{
		AgentMode: "smart-reasoning", SandboxConfigID: "cfg", KBSelectionMode: "selected", KnowledgeBases: []string{"kb"},
	}}).Error)
	require.NoError(t, db.Model(&types.Session{}).Create(map[string]any{
		"id": "web-session", "tenant_id": 7, "user_id": "operator", "created_at": time.Now().UTC(),
		"owner_auth_source": types.AuthSourceWeb, "sandbox_config_id": "cfg", "agent_config": `{"agent_id":"agent","agent_enabled":true}`,
	}).Error)
	ctx := types.WithSessionID(types.WithPrincipalAuthSource(types.WithPrincipal(admin, types.Principal{Type: types.PrincipalWebUser, ID: "operator"}), types.AuthSourceWeb), "web-session")
	admit := func(context.Context, *gorm.DB, WorkspaceScope, string, *WorkspaceManifest) (WorkspacePolicyInput, error) {
		return WorkspacePolicyInput{Pin: SandboxPin{TenantID: 7, ConfigID: "cfg"}, Writable: true, FileDelivery: true, Isolated: true, Supported: true, Authorized: true, StorageRemaining: 10 << 20}, nil
	}
	return db, ctx, filesvc.NewLocalFileService(t.TempDir(), ""), admit
}

func TestWorkspaceAccessLiveIdentity(t *testing.T) {
	db, ctx, files, admit := workspaceAccessFixture(t)
	store, scope, err := OpenWorkspaceProject(ctx, db, files, "project", nil, admit)
	require.NoError(t, err)
	require.Equal(t, "operator", scope.Subject)
	require.Equal(t, "web", scope.Channel)
	for _, bad := range []context.Context{
		types.WithPrincipal(ctx, types.Principal{ID: "other", Type: types.PrincipalWebUser}),
		types.WithPrincipal(ctx, types.Principal{ID: "operator", Type: types.PrincipalMCPEndpoint}),
		types.WithPrincipal(ctx, types.Principal{ID: "operator", Type: types.PrincipalEmbedVisitor}),
		types.WithTenantAPIKeyScope(ctx, types.TenantAPIKeyScope{KeyID: 9, FullAccess: true}),
		collaboration.WithBinding(ctx, &collaboration.Binding{Child: &collaboration.Work{}}),
		types.WithSessionID(ctx, "other"),
	} {
		_, _, err := OpenWorkspaceProject(bad, db, files, "project", nil, admit)
		require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	}
	_, err = store.permit(types.WithAccessLevel(ctx, types.AssistantAccessReadOnly), db, scope, "commit", nil)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	require.NoError(t, db.Model(&types.TenantMember{}).Where("tenant_id = ?", 7).Update("role", types.TenantRoleViewer).Error)
	_, err = store.permit(ctx, db, scope, "commit", nil)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	require.NoError(t, db.Model(&types.TenantMember{}).Where("tenant_id = ?", 7).Update("role", types.TenantRoleContributor).Error)
	require.NoError(t, db.Model(&types.Session{}).Where("id = ?", "web-session").Updates(map[string]any{"sandbox_config_tenant_id": 8, "sandbox_config_id": "lender-cfg"}).Error)
	_, err = store.permit(ctx, db, scope, "read", nil)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)

	// The lender owns only the compute binding. Re-resolve its active share
	// on every operation and charge project data to the borrower.
	require.NoError(t, db.Create(&types.TenantSandboxConfigEntity{ID: "lender-cfg", TenantID: 8, Name: "office", SandboxType: "docker", Config: &types.TenantSandboxConfig{SandboxType: "docker"}}).Error)
	svc := &TenantSandboxConfigService{repo: repository.NewTenantSandboxConfigRepository(db), now: time.Now}
	_, err = svc.WorkspacePolicySettings(workspacePolicyCtx(8, types.TenantRoleAdmin), 8, "", policyPatch(0, `{"enabled":true,"web":true}`))
	require.NoError(t, err)
	shares := &workspaceTestShare{agent: &types.CustomAgent{ID: "agent", TenantID: 8, Config: types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "lender-cfg"}}}
	lender := func(c context.Context, tx *gorm.DB, sc WorkspaceScope, action string, m *WorkspaceManifest) (WorkspacePolicyInput, error) {
		limits, err := admit(c, tx, sc, action, m)
		limits.Pin = SandboxPin{TenantID: 8, ConfigID: "lender-cfg"}
		return limits, err
	}
	shared, borrower, err := OpenWorkspaceProject(ctx, db, files, "project", shares, lender)
	require.NoError(t, err)
	require.Equal(t, uint64(7), borrower.TenantID)
	require.NotEqual(t, scope.Generation, borrower.Generation)
	require.Equal(t, types.TenantRoleContributor, shares.role)
	viewer := types.WithCaller(ctx, types.Caller{TenantID: 7, UserID: "operator", Role: types.TenantRoleViewer})
	_, err = shared.permit(viewer, db, borrower, "commit", nil)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	require.Equal(t, types.TenantRoleViewer, shares.role)
	require.NoError(t, db.Create(&types.TenantSandboxConfigEntity{ID: "new-cfg", TenantID: 8, Name: "office-v2", SandboxType: "docker", Config: &types.TenantSandboxConfig{SandboxType: "docker"}}).Error)
	require.NoError(t, db.Model(&types.Session{}).Where("id = ?", "web-session").Update("sandbox_config_id", "new-cfg").Error)
	shares.agent.Config.SandboxConfigID = "new-cfg"
	another := func(c context.Context, tx *gorm.DB, sc WorkspaceScope, action string, m *WorkspaceManifest) (WorkspacePolicyInput, error) {
		limits, err := lender(c, tx, sc, action, m)
		limits.Pin.ConfigID = "new-cfg"
		return limits, err
	}
	_, moved, err := OpenWorkspaceProject(ctx, db, files, "project", shares, another)
	require.NoError(t, err)
	require.NotEqual(t, borrower.Generation, moved.Generation)
	require.NoError(t, db.Model(&types.Session{}).Where("id = ?", "web-session").Update("sandbox_config_id", "lender-cfg").Error)
	shares.agent.Config.SandboxConfigID = "lender-cfg"
	shares.agent = nil
	_, err = shared.permit(ctx, db, borrower, "read", nil)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)

	require.NoError(t, db.Model(&types.Session{}).Create(map[string]any{"id": "im-session", "tenant_id": 7, "created_at": time.Now().UTC(), "sandbox_config_id": "cfg", "owner_auth_source": types.AuthSourceIM}).Error)
	require.NoError(t, db.AutoMigrate(&imWorkspaceMapping{}))
	im := types.WithSessionID(types.WithPrincipalAuthSource(types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "7:channel:octo:employee"}), types.AuthSourceIM), "im-session")
	im = context.WithValue(im, types.UserIDContextKey, "system-7")
	im = context.WithValue(im, types.TenantRoleContextKey, types.TenantRoleViewer)
	im = types.WithIMKnowledgeScope(im, nil)
	enabled := true
	im = types.WithIMSandboxGrant(im, types.IMSandboxGrant{
		TenantID: 7, SessionID: "im-session", AgentID: "agent", ConfigID: "cfg", AllowShell: true,
		Revalidate: func(context.Context) error {
			if !enabled {
				return types.ErrIMSandboxDenied
			}
			return nil
		},
	})
	stable := workspaceDigest([]byte("native-owner"))
	native := types.IMWorkspaceIdentity{
		TenantID: 7, Subject: "employee", ConnectionID: "channel", SessionID: "im-session", AgentID: "agent",
		MappingID: "mapping", AccountID: "account", BotGeneration: "v1", ConversationKind: "subchannel", ConversationID: "group", SubchannelID: "thread", ScopeID: "scope", Revision: stable, Delivery: true,
		StableIdentity: stable,
	}
	current := types.WithIMWorkspaceIdentity(im, native)
	metadata, err := json.Marshal(map[string]string{"version": "2", "stable_identity": stable, "execution_scope": workspaceDigest([]byte("scope")), "mapping_origin": "v2_native"})
	require.NoError(t, err)
	require.NoError(t, db.Create(&imWorkspaceMapping{
		ID: "mapping", Platform: "octo", UserID: "employee", ChatID: "group____thread", ThreadID: "thread",
		SessionID: "im-session", TenantID: 7, AgentID: "agent", IMChannelID: "channel", Status: "active", Metadata: types.JSON(metadata),
	}).Error)
	_, _, err = OpenWorkspaceProject(current, db, files, "prj_"+workspaceDigest([]byte("forged")), nil, admit)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable, "IM callers cannot submit an arbitrary project ID")
	worker, group, err := EnsureIMWorkspaceProject(current, db, files, nil, admit)
	require.NoError(t, err)
	_, err = worker.permit(current, db, group, "commit", nil)
	require.NoError(t, err)
	require.Equal(t, types.TenantRoleViewer, types.TenantRoleFromContext(current))
	// A later turn may carry a different legacy revision and authorization
	// scope. The project generation follows only the stable native owner.
	reopenedIdentity := native
	reopenedIdentity.Revision = "mutable-revision"
	reopenedCtx := types.WithIMWorkspaceIdentity(types.WithIMKnowledgeScope(im, []string{"another-open-library"}), reopenedIdentity)
	_, reopened, err := OpenIMWorkspaceProject(reopenedCtx, db, files, nil, admit)
	require.NoError(t, err)
	require.Equal(t, group.Generation, reopened.Generation)
	for _, mutate := range []func(*types.IMWorkspaceIdentity){
		func(i *types.IMWorkspaceIdentity) { i.BotGeneration = "v2" },
		func(i *types.IMWorkspaceIdentity) { i.ConversationID = "other" },
		func(i *types.IMWorkspaceIdentity) { i.SubchannelID = "other" },
		func(i *types.IMWorkspaceIdentity) { i.SubchannelID = "" },
		func(i *types.IMWorkspaceIdentity) { i.MappingID = "new" },
		func(i *types.IMWorkspaceIdentity) { i.Delivery = false },
	} {
		other := native
		mutate(&other)
		_, err = worker.permit(types.WithIMWorkspaceIdentity(im, other), db, group, "read", nil)
		require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	}
	projectGrant := types.IMSandboxGrant{
		TenantID: 7, SessionID: "im-session", AgentID: "agent", ConfigID: "cfg", AllowProject: true,
		Revalidate: func(context.Context) error {
			if !enabled {
				return types.ErrIMSandboxDenied
			}
			return nil
		},
	}
	projectNative := native
	projectNative.Delivery, projectNative.Project = false, true
	projectCtx := types.WithIMWorkspaceIdentity(types.WithIMSandboxGrant(im, projectGrant), projectNative)
	projectAdmit := func(call context.Context, tx *gorm.DB, sc WorkspaceScope, action string, m *WorkspaceManifest) (WorkspacePolicyInput, error) {
		in, admitErr := admit(call, tx, sc, action, m)
		in.FileDelivery = false
		return in, admitErr
	}
	projectStore, projectScope, err := OpenIMWorkspaceProject(projectCtx, db, files, nil, projectAdmit)
	require.NoError(t, err, "Project-only runtime access must not depend on delivery")
	_, err = projectStore.permit(projectCtx, db, projectScope, "read", nil)
	require.NoError(t, err)
	_, err = projectStore.permit(projectCtx, db, projectScope, "commit", nil)
	require.NoError(t, err)
	_, err = projectStore.permit(projectCtx, db, projectScope, "bind", nil)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable, "delivery must still require Delivery")
	enabled = false
	_, err = worker.permit(current, db, group, "read", nil)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
}

func TestWorkspaceAccessOriginalRevocation(t *testing.T) {
	for _, revision := range []string{"publish", types.IMOriginalsLiveMode} {
		t.Run(revision, func(t *testing.T) { testWorkspaceAccessOriginalRevocation(t, revision) })
	}
}

func testWorkspaceAccessOriginalRevocation(t *testing.T, revision string) {
	previous := &WorkspaceManifest{WorkspaceCommit: WorkspaceCommit{Runtime: &WorkspaceRuntime{SkillID: "A", BundleSHA256: workspaceDigest([]byte("a"))}}}
	require.False(t, retainsWorkspaceOrigins(previous, WorkspaceCommit{Runtime: &WorkspaceRuntime{SkillID: "B", BundleSHA256: workspaceDigest([]byte("b"))}}))
	require.False(t, retainsWorkspaceOrigins(previous, WorkspaceCommit{}))
	require.True(t, retainsWorkspaceOrigins(previous, previous.WorkspaceCommit))
	db, ctx, _, admit := workspaceAccessFixture(t)
	require.NoError(t, db.AutoMigrate(&types.Knowledge{}, &octointegration.OpenKnowledgePolicy{}))
	require.NoError(t, db.Exec("CREATE TABLE knowledge_bases (id TEXT,tenant_id BIGINT,type TEXT,is_temporary BOOLEAN,deleted_at DATETIME, im_visibility TEXT NOT NULL DEFAULT 'restricted')").Error)
	require.NoError(t, db.Exec("INSERT INTO knowledge_bases(id,tenant_id,type,is_temporary,deleted_at) VALUES ('kb',7,'document',false,NULL)").Error)
	require.NoError(t, db.Create(&octointegration.OpenKnowledgePolicy{TenantID: 7, Revision: "publish", Snapshot: "{}"}).Error)
	body, err := types.NewManualKnowledgeMetadata("source", types.ManualKnowledgeStatusPublish, 1).ToJSON()
	require.NoError(t, err)
	doc := types.Knowledge{TenantID: 7, KnowledgeBaseID: "kb", ID: "doc", Type: types.KnowledgeTypeManual, Title: "source", EnableStatus: "enabled", Metadata: body}
	require.NoError(t, db.Create(&doc).Error)
	var stored types.Knowledge
	require.NoError(t, db.Where("id = ?", "doc").Take(&stored).Error)
	sha := workspaceDigest([]byte("source"))
	raw, err := json.Marshal([]any{types.KnowledgeDistributionFingerprint(&stored), 1, sha})
	require.NoError(t, err)
	version := workspaceDigest(raw)
	require.NoError(t, db.Exec("CREATE TABLE octo_open_knowledge_files (tenant_id BIGINT,policy_revision TEXT,knowledge_base_id TEXT,knowledge_id TEXT,name TEXT,sha256 TEXT,revision TEXT,resource_id TEXT)").Error)
	require.NoError(t, db.Exec("INSERT INTO octo_open_knowledge_files VALUES (7,'publish','kb','doc','source.md',?,?,'manual-markdown')", sha, version).Error)
	root := t.TempDir()
	fs := filesvc.NewLocalFileService(root, "")
	catalog := NewResourceCatalog(repository.NewResourceRepository(db))
	files := filesvc.NewResourceCatalogFileService(fs, catalog)
	store, scope, err := OpenWorkspaceProject(ctx, db, files, "project", nil, admit)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(root, "7", "workspace"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(root, "7", "workspace", "draft.md"), []byte("draft"), 0o600))
	digest := workspaceDigest([]byte("draft"))
	ref, err := catalog.Register(ctx, 7, "local://7/workspace/draft.md", interfaces.ResourceRegistration{OriginalName: "draft.md", Size: 5, ContentHash: digest})
	require.NoError(t, err)
	original, err := catalog.Resolve(ctx, ref)
	require.NoError(t, err)
	require.NoError(t, db.Create(&types.ResourceAccessGrant{TokenHash: resourceLocationHash("old-grant"), ResourceID: original.ID, ExpiresAt: time.Now().Add(time.Hour)}).Error)
	_, err = catalog.ResolveAccessGrant(ctx, "old-grant")
	require.Error(t, err)
	_, err = catalog.CreateAccessGrant(ctx, ref, time.Minute)
	require.Error(t, err)
	_, err = files.GetFile(ctx, ref)
	require.Error(t, err)
	f := WorkspaceFile{
		FileID: "source", Path: "draft.md", Kind: "document", Resource: ref, SHA256: digest, Size: 5,
		Sources: []types.KnowledgeOriginalRef{{TenantID: 7, KnowledgeBaseID: "kb", KnowledgeID: "doc", PolicyRevision: revision, ResourceID: "manual-markdown", SourceSHA256: sha, SHA256: sha, SourceRevision: version, Kind: "markdown_export", Size: 6}},
	}
	if types.IsIMOriginalsLiveMode(revision) {
		actor := workspaceActor{scope: scope, pin: SandboxPin{TenantID: 7}, agent: &types.CustomAgent{Config: types.CustomAgentConfig{KBSelectionMode: "selected", KnowledgeBases: []string{"kb"}}}}
		ref := f.Sources[0]
		require.True(t, actor.allowsSource(ctx, db, ref))
		bad := ref
		bad.SourceSHA256 = strings.Repeat("0", 64)
		require.False(t, actor.allowsSource(ctx, db, bad))
		actor.agent.Config.KnowledgeBases = []string{"other"}
		require.False(t, actor.allowsSource(ctx, db, ref))
	}
	f.VersionID = WorkspaceVersionID(f)
	write := WorkspaceCommit{OperationID: "operation", TurnID: "message", Creator: scope.Subject, Files: []WorkspaceFile{f}}
	_, err = store.Commit(ctx, scope, write)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable, "a bare resource handle cannot seed a project")
	req := workspaceRequest("", 5)
	req.OperationID, req.TurnID = write.OperationID, write.TurnID
	turn, err := store.BeginTurn(ctx, scope, req, workingFence, nil)
	require.NoError(t, err)
	edit := workspaceEdit("source", "draft")
	edit.Path, edit.Sources = f.Path, f.Sources
	p1, err := turn.Save(ctx, []WorkspaceDelta{edit})
	require.NoError(t, err)
	f = p1.Files[0]
	write.OperationID, write.ExpectedRevision, write.BaseRevision = "edit", p1.RevisionID, p1.RevisionID
	dropped := f
	dropped.Sources = nil
	dropped.VersionID = WorkspaceVersionID(dropped)
	write.Files = []WorkspaceFile{dropped}
	_, err = store.Commit(ctx, scope, write)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	f.Path = "renamed.md"
	write.Files = []WorkspaceFile{f}
	p2, err := store.Commit(ctx, scope, write)
	require.NoError(t, err)
	var out bytes.Buffer
	require.NoError(t, store.StageFile(ctx, scope, p2.RevisionID, f.FileID, &out))
	require.Equal(t, "draft", out.String())
	job, err := store.PrepareRetirement(ctx, scope, p1.RevisionID)
	require.NoError(t, err)
	require.ErrorIs(t, job(types.WithSessionID(ctx, "wrong")), ErrWorkspaceUnavailable)
	require.NoError(t, db.Model(&types.Knowledge{}).Where("id = ?", "doc").Update("enable_status", "disabled").Error)
	out.Reset()
	require.ErrorIs(t, store.StageFile(ctx, scope, p2.RevisionID, f.FileID, &out), ErrWorkspaceUnavailable)
	require.Zero(t, out.Len())
	for _, id := range []string{p1.RevisionID, p2.RevisionID} {
		_, err = store.Read(ctx, scope, id)
		require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	}
	var n int64
	require.NoError(t, db.Model(&types.AuditLog{}).Where("tenant_id = ? AND outcome = ?", 7, types.AuditOutcomeDenied).Count(&n).Error)
	require.Positive(t, n)
}

func TestWorkspaceIMSourceSurvivesUnrelatedReleaseAndFailsClosedOnRevocation(t *testing.T) {
	db, _, _, _ := workspaceAccessFixture(t)
	require.NoError(t, db.AutoMigrate(&octointegration.OpenKnowledgePolicy{}))
	require.NoError(t, db.Exec("CREATE TABLE octo_open_knowledge_files (tenant_id BIGINT,policy_revision TEXT,knowledge_base_id TEXT,knowledge_id TEXT,name TEXT,sha256 TEXT,revision TEXT,resource_id TEXT)").Error)
	sha := workspaceDigest([]byte("source bytes"))
	ref := types.KnowledgeOriginalRef{
		TenantID: 7, KnowledgeBaseID: "kb", KnowledgeID: "doc", ResourceID: "resource",
		PolicyRevision: "publish-1", SourceRevision: "source-v1", SourceSHA256: sha,
	}
	// The tenant-wide release moved because another library was published.
	// The source identity, version and bytes did not move.
	require.NoError(t, db.Create(&octointegration.OpenKnowledgePolicy{TenantID: 7, Revision: "publish-2", Snapshot: "{}"}).Error)
	require.NoError(t, db.Exec(
		"INSERT INTO octo_open_knowledge_files VALUES (7,'publish-2','kb','doc','source.md',?,?,'resource')",
		sha, ref.SourceRevision,
	).Error)
	actor := workspaceActor{
		scope: WorkspaceScope{TenantID: 7, Channel: "im"},
		pin:   SandboxPin{TenantID: 7, ConfigID: "cfg"},
		agent: &types.CustomAgent{TenantID: 7, ID: "agent"},
	}
	allowed := true
	ctx := types.WithIMKnowledgeScope(context.Background(), []string{"kb"})
	ctx = types.WithIMOriginals(ctx, "publish-2")
	ctx = types.WithIMOriginalCheck(ctx, func(_ context.Context, kb, doc, resource string) (string, error) {
		if !allowed || kb != ref.KnowledgeBaseID || doc != ref.KnowledgeID || resource != ref.ResourceID {
			return "", ErrWorkspaceUnavailable
		}
		return sha, nil
	})
	require.True(t, actor.allowsSource(ctx, db, ref))

	// Removing read scope, revoking the live source, changing its version or
	// changing its approved bytes all deny even though the old base exists.
	require.False(t, actor.allowsSource(types.WithIMKnowledgeScope(ctx, []string{"other"}), db, ref))
	allowed = false
	require.False(t, actor.allowsSource(ctx, db, ref))
	allowed = true
	require.NoError(t, db.Exec("UPDATE octo_open_knowledge_files SET revision='source-v2' WHERE tenant_id=7").Error)
	require.False(t, actor.allowsSource(ctx, db, ref))
	require.NoError(t, db.Exec("UPDATE octo_open_knowledge_files SET revision=?, sha256=? WHERE tenant_id=7", ref.SourceRevision, workspaceDigest([]byte("changed bytes"))).Error)
	require.False(t, actor.allowsSource(ctx, db, ref))
	require.NoError(t, db.Exec("UPDATE octo_open_knowledge_files SET sha256=? WHERE tenant_id=7", sha).Error)
	require.True(t, actor.allowsSource(ctx, db, ref))
	require.NoError(t, db.Exec("DELETE FROM octo_open_knowledge_files WHERE tenant_id=7").Error)
	require.False(t, actor.allowsSource(ctx, db, ref))
}

func TestWorkspaceIMLiveSourceSurvivesBackgroundSyncAndBlocksRevocation(t *testing.T) {
	db, _, _, _ := workspaceAccessFixture(t)
	require.NoError(t, db.AutoMigrate(&types.KnowledgeBase{}, &types.Knowledge{}))
	require.NoError(t, db.Create(&types.KnowledgeBase{ID: "kb", TenantID: 7, Name: "KB"}).Error)
	require.NoError(t, db.Create(&types.Knowledge{
		ID: "doc", TenantID: 7, KnowledgeBaseID: "kb", Title: "Guide",
		Type: "file", ParseStatus: "completed", EnableStatus: "enabled",
	}).Error)
	ref := types.KnowledgeOriginalRef{
		TenantID: 7, KnowledgeBaseID: "kb", KnowledgeID: "doc", ResourceID: "old-res-1",
		PolicyRevision: types.IMOriginalsLiveMode, SourceRevision: "old-rev-1",
		SourceSHA256: workspaceDigest([]byte("old version bytes")),
	}
	actor := workspaceActor{
		scope: WorkspaceScope{TenantID: 7, Channel: "im"},
		pin:   SandboxPin{TenantID: 7, ConfigID: "cfg"},
		agent: &types.CustomAgent{TenantID: 7, ID: "agent"},
	}
	ctx := types.WithIMKnowledgeScope(context.Background(), []string{"kb"})
	ctx = types.WithIMOriginals(ctx, types.IMOriginalsLiveMode)

	// Background sync refreshed the document's bytes/resource without touching
	// authorization or publication: live IM workspace source stays valid.
	require.True(t, actor.allowsSource(ctx, db, ref))

	// Real revocations still fail closed immediately.
	require.False(t, actor.allowsSource(types.WithIMKnowledgeScope(ctx, []string{"other"}), db, ref))
	require.False(t, actor.allowsSource(types.WithIMOriginalScope(ctx, types.IMOriginalsLiveMode, []string{"other"}), db, ref))
	require.NoError(t, db.Model(&types.Knowledge{}).Where("id = ?", "doc").Update("enable_status", "disabled").Error)
	require.False(t, actor.allowsSource(ctx, db, ref))
	require.NoError(t, db.Model(&types.Knowledge{}).Where("id = ?", "doc").Update("enable_status", "enabled").Error)
	require.True(t, actor.allowsSource(ctx, db, ref))
	require.NoError(t, db.Where("id = ?", "doc").Delete(&types.Knowledge{}).Error)
	require.False(t, actor.allowsSource(ctx, db, ref))
}
