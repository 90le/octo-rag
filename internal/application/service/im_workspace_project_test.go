package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/application/repository"
	filesvc "github.com/Tencent/WeKnora/internal/application/service/file"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type imWorkspaceTestFixture struct {
	db               *gorm.DB
	root             string
	files            interfaces.FileService
	policy           *TenantSandboxConfigService
	live             bool
	supported        bool
	isolated         bool
	authorized       bool
	writable         bool
	fileDelivery     bool
	storageRemaining int64
	hardLimits       WorkspacePolicy
}

func newIMWorkspaceTestFixture(t *testing.T) *imWorkspaceTestFixture {
	t.Helper()
	dsn := filepath.Join(t.TempDir(), "im-workspace.db") + "?_busy_timeout=5000&_journal_mode=WAL&_foreign_keys=on"
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })

	policySQL, err := os.ReadFile("../../../migrations/sqlite/000098_workspace_policies.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(policySQL)).Error)
	require.NoError(t, db.AutoMigrate(
		&types.Session{}, &types.CustomAgent{}, &types.TenantSandboxConfigEntity{},
		&types.StoredResource{}, &types.ResourceBinding{}, &types.ResourceAccessGrant{}, &types.AuditLog{},
		&types.KnowledgeBase{}, &types.Knowledge{}, &types.Chunk{}, &types.WikiPage{},
		&octointegration.OpenKnowledgePolicy{}, &imWorkspaceMapping{},
	))
	for _, column := range []string{"octo_lifecycle", "octo_content_revision"} {
		if !db.Migrator().HasColumn(&types.Knowledge{}, column) {
			definition := "TEXT"
			if column == "octo_content_revision" {
				definition = "BIGINT NOT NULL DEFAULT 0"
			}
			require.NoError(t, db.Exec("ALTER TABLE knowledges ADD COLUMN "+column+" "+definition).Error)
		}
	}
	for _, name := range []string{"000101_workspace_manifest", "000104_workspace_writes"} {
		sql, err := os.ReadFile("../../../migrations/sqlite/" + name + ".up.sql")
		require.NoError(t, err)
		require.NoError(t, db.Exec(string(sql)).Error)
	}

	for _, tenant := range []uint64{7, 8} {
		config := &types.TenantSandboxConfigEntity{
			ID: fmt.Sprintf("cfg-%d", tenant), TenantID: tenant, Name: "office", SandboxType: "docker",
			Config: &types.TenantSandboxConfig{SandboxType: "docker", Docker: &types.DockerSandboxConfig{Image: "test"}},
		}
		require.NoError(t, db.Create(config).Error)
	}
	policy := &TenantSandboxConfigService{repo: repository.NewTenantSandboxConfigRepository(db), now: time.Now}
	for _, tenant := range []uint64{7, 8} {
		_, err := policy.WorkspacePolicySettings(workspacePolicyCtx(tenant, types.TenantRoleAdmin), tenant, "",
			policyPatch(0, `{"enabled":true,"web":true,"im":true}`))
		require.NoError(t, err)
	}
	for _, agent := range []*types.CustomAgent{
		{TenantID: 7, ID: "agent-a", Name: "assistant-a", Config: types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "cfg-7", KBSelectionMode: "selected", KnowledgeBases: []string{"kb"}}},
		{TenantID: 7, ID: "agent-b", Name: "assistant-b", Config: types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "cfg-7", KBSelectionMode: "selected", KnowledgeBases: []string{"kb"}}},
		{TenantID: 8, ID: "agent-8", Name: "assistant-8", Config: types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "cfg-8", KBSelectionMode: "selected", KnowledgeBases: []string{"kb"}}},
	} {
		require.NoError(t, db.Create(agent).Error)
	}

	root := t.TempDir()
	local := filesvc.NewLocalFileService(root, "")
	files := filesvc.NewResourceCatalogFileService(local, NewResourceCatalog(repository.NewResourceRepository(db)))
	return &imWorkspaceTestFixture{
		db: db, root: root, files: files, policy: policy, live: true,
		supported: true, isolated: true, authorized: true, writable: true, fileDelivery: true,
		storageRemaining: 10 << 20,
	}
}

type imWorkspaceActorSpec struct {
	Tenant           uint64
	AgentID          string
	ConfigID         string
	Subject          string
	ConnectionID     string
	ConversationKind string
	ConversationID   string
	ChatID           string
	ThreadID         string
	ScopeID          string
	BotGeneration    string
	SessionID        string
	MappingID        string
	StableIdentity   string
	LegacyMetadata   bool
	ProjectOnly      bool
	UnknownMetadata  map[string]string
}

type imWorkspaceTestActor struct {
	ctx      context.Context
	identity types.IMWorkspaceIdentity
	session  string
	mapping  string
}

func (f *imWorkspaceTestFixture) addActor(t *testing.T, spec imWorkspaceActorSpec) imWorkspaceTestActor {
	t.Helper()
	if spec.Tenant == 0 {
		spec.Tenant = 7
	}
	if spec.AgentID == "" {
		spec.AgentID = "agent-a"
	}
	if spec.ConfigID == "" {
		spec.ConfigID = fmt.Sprintf("cfg-%d", spec.Tenant)
	}
	if spec.Subject == "" {
		spec.Subject = "alice"
	}
	if spec.ConnectionID == "" {
		spec.ConnectionID = fmt.Sprintf("conn-%d", spec.Tenant)
	}
	if spec.ConversationKind == "" {
		spec.ConversationKind = "group"
	}
	if spec.ConversationID == "" {
		if spec.ConversationKind == "private" {
			spec.ConversationID = spec.Subject
		} else {
			spec.ConversationID = "group-a"
		}
	}
	if spec.ScopeID == "" {
		spec.ScopeID = "scope-a"
	}
	if spec.ThreadID == "" && spec.ConversationKind == "subchannel" {
		spec.ThreadID = spec.ScopeID
	}
	if spec.ConversationKind == "group" {
		spec.ThreadID = ""
		if spec.ChatID == "" {
			spec.ChatID = spec.ConversationID
		}
	}
	if spec.ConversationKind == "subchannel" && spec.ChatID == "" {
		spec.ChatID = spec.ConversationID + "____" + spec.ThreadID
	}
	if spec.BotGeneration == "" {
		spec.BotGeneration = "bot-1"
	}
	if spec.SessionID == "" {
		spec.SessionID = "session-" + workspaceDigest([]byte(fmt.Sprint(spec.Tenant, spec.AgentID, spec.Subject, spec.ConversationKind, spec.ConversationID, spec.ThreadID, spec.ScopeID, spec.BotGeneration)))[:16]
	}
	if spec.MappingID == "" {
		spec.MappingID = "mapping-" + workspaceDigest([]byte(spec.SessionID + "/" + spec.AgentID + "/" + spec.Subject + "/" + spec.ChatID + "/" + spec.ThreadID))[:16]
	}
	if spec.StableIdentity == "" {
		spec.StableIdentity = workspaceDigest([]byte(fmt.Sprint(
			spec.Tenant, spec.ConnectionID, spec.AgentID, spec.BotGeneration, spec.Subject,
			spec.ConversationKind, spec.ConversationID, spec.ThreadID, spec.ScopeID, spec.MappingID, spec.SessionID,
		)))
	}
	if spec.ConversationKind == "private" {
		spec.ChatID = ""
		spec.ThreadID = ""
	}

	require.NoError(t, f.db.Model(&types.Session{}).Create(map[string]any{
		"id": spec.SessionID, "tenant_id": spec.Tenant, "sandbox_config_id": spec.ConfigID,
		"owner_auth_source": types.AuthSourceIM, "created_at": time.Now().UTC(),
	}).Error)
	metadata := map[string]string{
		"version": "2", "stable_identity": spec.StableIdentity, "mapping_origin": "v2_native",
		"execution_scope": workspaceDigest([]byte("execution-" + spec.MappingID)),
	}
	if spec.LegacyMetadata {
		metadata = map[string]string{"execution_scope": metadata["execution_scope"]}
	}
	for key, value := range spec.UnknownMetadata {
		metadata[key] = value
	}
	rawMetadata, err := json.Marshal(metadata)
	require.NoError(t, err)
	require.NoError(t, f.db.Create(&imWorkspaceMapping{
		ID: spec.MappingID, Platform: "octo", UserID: spec.Subject, ChatID: spec.ChatID, ThreadID: spec.ThreadID,
		SessionID: spec.SessionID, TenantID: spec.Tenant, AgentID: spec.AgentID, IMChannelID: spec.ConnectionID,
		Status: "active", Metadata: types.JSON(rawMetadata),
	}).Error)

	identity := types.IMWorkspaceIdentity{
		TenantID: spec.Tenant, SessionID: spec.SessionID, AgentID: spec.AgentID, Subject: spec.Subject,
		ConnectionID: spec.ConnectionID, MappingID: spec.MappingID, AccountID: fmt.Sprintf("account-%d", spec.Tenant),
		BotGeneration: spec.BotGeneration, ConversationID: spec.ConversationID, ConversationKind: spec.ConversationKind,
		SubchannelID: spec.ThreadID, ScopeID: spec.ScopeID, Revision: spec.StableIdentity,
		StableIdentity: spec.StableIdentity, Delivery: !spec.ProjectOnly, Project: spec.ProjectOnly,
	}
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, spec.Tenant)
	ctx = context.WithValue(ctx, types.UserIDContextKey, fmt.Sprintf("system-%d", spec.Tenant))
	ctx = context.WithValue(ctx, types.TenantRoleContextKey, types.TenantRoleViewer)
	ctx = types.WithSessionID(ctx, spec.SessionID)
	ctx = types.WithPrincipal(ctx, types.Principal{
		Type: types.PrincipalIMUser, ID: fmt.Sprintf("%d:%s:octo:%s", spec.Tenant, spec.ConnectionID, spec.Subject),
	})
	ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceIM)
	ctx = types.WithIMKnowledgeScope(ctx, []string{"kb"})
	ctx = types.WithIMSandboxGrant(ctx, types.IMSandboxGrant{
		TenantID: spec.Tenant, SessionID: spec.SessionID, AgentID: spec.AgentID, ConfigID: spec.ConfigID,
		AllowShell: !spec.ProjectOnly, AllowProject: spec.ProjectOnly, Revalidate: func(context.Context) error {
			if !f.live {
				return types.ErrIMSandboxDenied
			}
			return nil
		},
	})
	ctx = types.WithIMWorkspaceIdentity(ctx, identity)
	return imWorkspaceTestActor{ctx: ctx, identity: identity, session: spec.SessionID, mapping: spec.MappingID}
}

func (f *imWorkspaceTestFixture) admission() WorkspaceAdmission {
	return func(ctx context.Context, tx *gorm.DB, scope WorkspaceScope, _ string, _ *WorkspaceManifest) (WorkspacePolicyInput, error) {
		if tx == nil {
			tx = f.db
		}
		var session struct {
			SandboxConfigID string
		}
		if err := tx.WithContext(ctx).Model(&types.Session{}).Select("sandbox_config_id").
			Where("id = ? AND tenant_id = ?", scope.SessionID, scope.TenantID).Take(&session).Error; err != nil {
			return WorkspacePolicyInput{}, ErrWorkspaceUnavailable
		}
		return WorkspacePolicyInput{
			Pin:              SandboxPin{TenantID: scope.TenantID, ConfigID: session.SandboxConfigID},
			Supported:        f.supported,
			Isolated:         f.isolated,
			Authorized:       f.authorized,
			Writable:         f.writable,
			FileDelivery:     f.fileDelivery,
			StorageRemaining: f.storageRemaining,
			HardLimits:       f.hardLimits,
		}, nil
	}
}

func seedIMWorkspace(ctx context.Context, t *testing.T, store *WorkspaceManifestStore, scope WorkspaceScope, fileID, body string) *WorkspaceManifest {
	t.Helper()
	turn, err := store.BeginTurn(ctx, scope, workspaceRequest("", 1<<20), workingFence, nil)
	require.NoError(t, err)
	edit := workspaceEdit(fileID, body)
	edit.Path = fileID + ".txt"
	manifest, err := turn.Save(ctx, []WorkspaceDelta{edit})
	require.NoError(t, err)
	return manifest
}

// Only container storage is synthetic. Each stop destroys its working copy.
// The guard, tools, SQLite ledger, file storage and turn lifecycle are real.
type projectTurnTestContainer struct {
	*imProjectBackend
	body        string
	outputFiles map[string][]byte
}

func (b *projectTurnTestContainer) ReadSessionFileBounded(_ context.Context, _, file string, limit int64) ([]byte, error) {
	if b.outputFiles == nil {
		return nil, os.ErrNotExist
	}
	data, ok := b.outputFiles[file]
	if !ok {
		return nil, os.ErrNotExist
	}
	if int64(len(data)) > limit {
		return nil, sandbox.ErrIMProjectCapacity
	}
	return append([]byte(nil), data...), nil
}

func (b *projectTurnTestContainer) ReadWorkingProjectFile(_ context.Context, _, file string, limit int64) ([]byte, error) {
	if file != "/workspace/project/report.md" || int64(len(b.body)) > limit || b.body == "" {
		return nil, sandbox.ErrIMProjectInvalid
	}
	return []byte(b.body), nil
}

func (b *projectTurnTestContainer) WriteWorkingProjectFile(_ context.Context, _, file string, data []byte, previous string) error {
	if file != "/workspace/project/report.md" || (previous != "" && previous != digestOf(b.body)) {
		return sandbox.ErrIMProjectInvalid
	}
	b.body = string(data)
	return nil
}

func TestIMWorkspaceProjectUnmarkedHistoricalMapping(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	_, scope, err := EnsureIMWorkspaceProject(a.ctx, f.db, f.files, nil, f.admission())
	require.NoError(t, err)
	meta, _ := readIMWorkspaceMetadata(t, f.db, a.mapping)
	delete(meta, "mapping_origin")
	meta["legacy_checkpoint_scope"] = meta["execution_scope"]
	writeIMWorkspaceMetadata(t, f.db, a.mapping, meta)
	_, restored, err := EnsureIMWorkspaceProject(a.ctx, f.db, f.files, nil, f.admission())
	require.NoError(t, err)
	require.Equal(t, scope.ProjectID, restored.ProjectID)
	delete(meta, imWorkspaceProjectsKey)
	writeIMWorkspaceMetadata(t, f.db, a.mapping, meta)
	_, _, err = EnsureIMWorkspaceProject(a.ctx, f.db, f.files, nil, f.admission())
	require.ErrorIs(t, err, ErrWorkspaceNoProject)
	meta["stable_identity"] = workspaceDigest([]byte("other owner"))
	writeIMWorkspaceMetadata(t, f.db, a.mapping, meta)
	_, err = ResolveIMWorkspaceProject(a.ctx, f.db)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
}

// Exercise the real empty-base reservation, seal and source verifier. No
// container operation is needed for a text-only export.
func independentProjectExport(t *testing.T, f *imProjectSourceFixture, sources []types.ResumeSource) (*IMProjectTurnManager, IMProjectOutputProof) {
	t.Helper()
	grant, ok := types.IMSandboxGrantFromContext(f.ctx)
	require.True(t, ok)
	manager := &IMProjectTurnManager{db: f.db, files: f.files}
	pin := SandboxPin{TenantID: grant.TenantID, ConfigID: grant.ConfigID}
	turn, err := manager.beginGuarded(f.ctx, IMProjectTurnStart{TurnID: "export", Fence: workingFence}, nil, grant, pin)
	require.NoError(t, err)
	ctx := WithIMProjectSourceEvidence(turn.Apply(f.ctx), IMProjectSourceEvidence{
		RequireSourceRevalidation: true, ResumeSources: sources,
		ValidateResumeSources: func(context.Context, []types.ResumeSource) error { return nil },
	})
	manifest, changed, err := turn.Finish(ctx)
	require.NoError(t, err)
	require.False(t, changed)
	require.Nil(t, manifest)
	proof := turn.UnchangedProvenance()
	require.True(t, proof.Valid())
	raw, err := json.Marshal(proof)
	require.NoError(t, err)
	var persisted IMProjectOutputProof
	require.NoError(t, json.Unmarshal(raw, &persisted))
	require.NoError(t, manager.VerifyOutputRevision(f.ctx, "", "export", false, false, persisted))
	return manager, persisted
}

func TestIMProjectIndependentExportProvenance(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	manager, proof := independentProjectExport(t, f, f.sources)
	require.NotEmpty(t, proof.ProjectSourceRefs)
	require.NotEmpty(t, proof.ProjectSources)
	verify := func(ctx context.Context, p IMProjectOutputProof) error {
		return manager.VerifyOutputRevision(ctx, "", "export", false, false, p)
	}
	stripped := proof
	stripped.ProjectSourceRefs = nil
	require.ErrorIs(t, verify(f.ctx, stripped), ErrWorkspaceUnavailable)
	stripped.ProjectSources = nil
	require.ErrorIs(t, verify(f.ctx, stripped), ErrWorkspaceUnavailable)
	require.ErrorIs(t, verify(f.ctx, IMProjectOutputProof{}), ErrWorkspaceUnavailable)
	forged := proof
	forged.ProjectSourceDigest = workspaceDigest([]byte("unverified"))
	require.ErrorIs(t, verify(f.ctx, forged), ErrWorkspaceUnavailable)
	require.ErrorIs(t, verify(types.WithIMKnowledgeScope(f.ctx, []string{"other"}), proof), ErrWorkspaceUnavailable)
	revoked := types.WithIMOriginalCheck(f.ctx, func(context.Context, string, string, string) (string, error) { return "", ErrWorkspaceUnavailable })
	require.ErrorIs(t, verify(revoked, proof), ErrWorkspaceUnavailable)
	require.NoError(t, verify(f.ctx, proof))
	require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id = ?", "doc-1").UpdateColumn("enable_status", "disabled").Error)
	require.ErrorIs(t, verify(f.ctx, proof), ErrWorkspaceUnavailable)
}

func TestIMProjectBeginLeavesLegacyMappingUnbound(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	actor := f.addActor(t, imWorkspaceActorSpec{
		Subject: "legacy", ConversationID: "group-project", ProjectOnly: true, LegacyMetadata: true,
	})
	manager := &IMProjectTurnManager{db: f.db, files: f.files}
	_, err := manager.Begin(actor.ctx, IMProjectTurnStart{TurnID: "assistant", Fence: workingFence})
	require.ErrorIs(t, err, ErrWorkspaceNoProject)
	_, err = ResolveIMWorkspaceProject(actor.ctx, f.db)
	require.ErrorIs(t, err, ErrWorkspaceNoProject)
}

func TestIMProjectAutomaticWorkingCopyAcrossStops(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	actor := f.addActor(t, imWorkspaceActorSpec{Subject: "alice", ConversationID: "group-project", ProjectOnly: true})
	pinner := NewSessionSandboxPinner(f.db)
	// Mirror resolveIMSandboxForExecution's normalization of a legacy pin.
	require.NoError(t, pinner.recordOwner(actor.ctx, actor.session, 7))
	pin, found, err := pinner.read(actor.ctx, actor.session)
	require.NoError(t, err)
	require.True(t, found)
	manager := &IMProjectTurnManager{db: f.db, files: f.files, pinner: pinner}
	_, err = ResolveIMWorkspaceProject(actor.ctx, f.db)
	require.ErrorIs(t, err, ErrWorkspaceNoProject)
	var exportProof IMProjectOutputProof
	for round := 0; round <= 5; round++ {
		grant, _ := types.IMSandboxGrantFromContext(actor.ctx)
		grant.TurnBarrier = types.NewIMSandboxTurnBarrier()
		ctx := types.WithIMSandboxGrant(actor.ctx, grant)
		validated, err := validateIMSandboxPin(ctx, pinner, actor.session, false)
		require.NoError(t, err)
		ctx, err = validated.withBaseline(ctx)
		require.NoError(t, err)
		fingerprint, err := validated.fingerprint()
		require.NoError(t, err)
		b := &projectTurnTestContainer{imProjectBackend: &imProjectBackend{imTestBackend: &imTestBackend{}}}
		b.ensureFn = func(context.Context, string, bool) (string, error) { return fmt.Sprintf("container-%d", round), nil }
		b.stopFn = func(context.Context, string, string) error { b.body = ""; return nil }
		b.restoreFn = func(_ context.Context, _, _, rel, sha string, size int64, in io.Reader) error {
			data, err := io.ReadAll(in)
			if err != nil || rel != "report.md" || b.body != "" || int64(len(data)) != size || digestOf(string(data)) != sha {
				return sandbox.ErrIMProjectInvalid
			}
			b.body = string(data)
			return nil
		}
		b.inspectFn = func(context.Context, string, string) (sandbox.IMProjectSnapshot, error) {
			size := int64(len(b.body))
			return sandbox.IMProjectSnapshot{Present: true, TotalBytes: size, Files: []sandbox.IMProjectFile{
				{Path: "report.md", Size: size, SHA256: digestOf(b.body)},
			}}, nil
		}
		b.readFn = func(context.Context, string, string, string, string, int64, int64) ([]byte, error) {
			return []byte(b.body), nil
		}
		guard := &imGuardedSandbox{backend: b, pinner: pinner, configFingerprint: fingerprint}
		start := IMProjectTurnStart{TurnID: fmt.Sprintf("assistant-%d", round), Fence: workingFence}
		turn, err := manager.beginGuarded(ctx, start, guard, grant, pin)
		require.NoError(t, err)
		ctx = tools.WithToolExecContext(turn.Apply(ctx), &tools.ToolExecContext{SessionID: actor.session})
		switch round {
		case 0:
			// Independent text export: no Docker access or empty revision.
			ctx = WithIMProjectSourceEvidence(ctx, IMProjectSourceEvidence{RequireSourceRevalidation: true})
		case 1:
			write, err := tools.NewWriteSandboxFileTool(guard, 0).Execute(ctx,
				[]byte(`{"path":"/workspace/project/report.md","content":"one"}`))
			require.NoError(t, err)
			require.True(t, write.Success, write.Error)
		case 2:
			require.Equal(t, "one", b.body)
			edit, err := tools.NewEditSandboxFileTool(guard).Execute(ctx,
				[]byte(`{"path":"/workspace/project/report.md","edits":[{"old_string":"one","new_string":"two"}]}`))
			require.NoError(t, err)
			require.True(t, edit.Success, edit.Error)
		case 3:
			require.Equal(t, "two", b.body)
			read, err := tools.NewReadFileTool(imProjectToolReader{guard}).Execute(ctx,
				[]byte(`{"path":"/workspace/project/report.md"}`))
			require.NoError(t, err)
			require.True(t, read.Success, read.Error)
			require.Contains(t, read.Output, "two")
		case 4:
			require.NoError(t, guard.WriteWorkingProjectFile(ctx, actor.session, "/workspace/project/report.md", []byte("draft"), ""))
		}
		// The same ineligible source is harmless to an unchanged working
		// copy but must invalidate a proposed revision at the seal.
		checks := 0
		if round >= 3 {
			ctx = WithIMProjectSourceEvidence(ctx, IMProjectSourceEvidence{
				RequireSourceRevalidation: round == 5,
				ResumeSources:             []types.ResumeSource{{Kind: types.ResumeSourceKindDocument, DocumentState: "draft"}},
				ValidateResumeSources:     func(context.Context, []types.ResumeSource) error { checks++; return ErrWorkspaceUnavailable },
			})
		}
		manifest, changed, err := turn.Finish(ctx)
		if round >= 4 {
			require.ErrorIs(t, err, ErrWorkspaceUnavailable)
			require.Equal(t, 1, checks)
		} else {
			require.Zero(t, checks)
			require.NoError(t, err)
		}
		require.Equal(t, round == 1 || round == 2, changed)
		if !changed {
			require.Nil(t, manifest)
		}
		require.Empty(t, b.body)
		require.EqualValues(t, min(round, 1), b.stops.Load())
		require.Error(t, guard.WriteWorkingProjectFile(ctx, actor.session, "/workspace/project/report.md", []byte("late"), ""))
		var revisions int64
		require.NoError(t, f.db.Model(&workspaceRevision{}).Count(&revisions).Error)
		require.EqualValues(t, min(round, 2), revisions)
		if round == 0 {
			exportProof = turn.UnchangedProvenance()
		}
		require.NoError(t, manager.VerifyOutputRevision(ctx, "", "assistant-0", false, false, exportProof))
		require.ErrorIs(t, manager.VerifyOutputRevision(ctx, "", "assistant-0", false, false), ErrWorkspaceUnavailable)
		if round > 0 {
			require.ErrorIs(t, manager.VerifyOutputRevision(ctx, "", "assistant-1", false, false, exportProof), ErrWorkspaceUnavailable)
		}
		if round >= 3 {
			require.ErrorIs(t, manager.VerifyOutputRevision(ctx, "", "assistant-3", false, false, exportProof), ErrWorkspaceUnavailable)
		}
	}
}

func TestIMWorkspaceProjectServerAllocationAndIsolation(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	aliceA := f.addActor(t, imWorkspaceActorSpec{
		Subject: "alice", ConversationID: "group-a", ScopeID: "scope-a",
	})
	storeA, scopeA, err := EnsureIMWorkspaceProject(aliceA.ctx, f.db, f.files, nil, f.admission())
	require.NoError(t, err)
	require.Regexp(t, imWorkspaceProjectID, scopeA.ProjectID)
	require.Equal(t, "im", scopeA.Channel)
	require.Equal(t, "alice", scopeA.Subject)
	require.Equal(t, scopeA.ProjectID, func() string {
		id, err := ResolveIMWorkspaceProject(aliceA.ctx, f.db)
		require.NoError(t, err)
		return id
	}())
	reopened, reopenedScope, err := OpenIMWorkspaceProject(aliceA.ctx, f.db, f.files, nil, f.admission())
	require.NoError(t, err)
	require.Equal(t, scopeA, reopenedScope)
	require.NotNil(t, reopened)
	pA := seedIMWorkspace(aliceA.ctx, t, storeA, scopeA, "a", "alice-group-a")

	_, _, err = OpenWorkspaceProject(aliceA.ctx, f.db, f.files, scopeA.ProjectID, nil, f.admission())
	require.ErrorIs(t, err, ErrWorkspaceUnavailable, "IM adapters cannot pass a project ID directly")
	_, _, err = OpenWorkspaceProject(aliceA.ctx, f.db, f.files, "prj_"+workspaceDigest([]byte("forged")), nil, f.admission())
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)

	bobSameGroup := f.addActor(t, imWorkspaceActorSpec{Subject: "bob", ConversationID: "group-a", ScopeID: "scope-b"})
	storeBob, scopeBob, err := EnsureIMWorkspaceProject(bobSameGroup.ctx, f.db, f.files, nil, f.admission())
	require.NoError(t, err)
	require.NotEqual(t, scopeA.ProjectID, scopeBob.ProjectID)
	require.NotEqual(t, workspaceScopeDigest(scopeA), workspaceScopeDigest(scopeBob))
	seedIMWorkspace(bobSameGroup.ctx, t, storeBob, scopeBob, "b", "bob-group-a")
	_, err = storeA.Read(bobSameGroup.ctx, scopeA, pA.RevisionID)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	_, err = storeBob.Read(aliceA.ctx, scopeBob, "")
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)

	aliceSecondGroup := f.addActor(t, imWorkspaceActorSpec{Subject: "alice", ConversationID: "group-b", ScopeID: "scope-c"})
	storeSecondGroup, secondGroup, err := EnsureIMWorkspaceProject(aliceSecondGroup.ctx, f.db, f.files, nil, f.admission())
	require.NoError(t, err)
	require.NotEqual(t, scopeA.ProjectID, secondGroup.ProjectID)
	seedIMWorkspace(aliceSecondGroup.ctx, t, storeSecondGroup, secondGroup, "c", "alice-group-b")
	_, err = storeA.Read(aliceSecondGroup.ctx, scopeA, "")
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)

	subchannel := f.addActor(t, imWorkspaceActorSpec{
		Subject: "alice", ConversationID: "group-a", ThreadID: "thread-a", ScopeID: "scope-sub",
	})
	_, subchannelScope, err := EnsureIMWorkspaceProject(subchannel.ctx, f.db, f.files, nil, f.admission())
	require.NoError(t, err)
	private := f.addActor(t, imWorkspaceActorSpec{
		Subject: "alice", ConversationKind: "private", ConversationID: "alice", ScopeID: "dm:alice",
	})
	_, privateScope, err := EnsureIMWorkspaceProject(private.ctx, f.db, f.files, nil, f.admission())
	require.NoError(t, err)
	require.NotEqual(t, scopeA.ProjectID, subchannelScope.ProjectID)
	require.NotEqual(t, scopeA.ProjectID, privateScope.ProjectID)
	require.NotEqual(t, subchannelScope.ProjectID, privateScope.ProjectID)

	wrongSubchannelChat := f.addActor(t, imWorkspaceActorSpec{
		Subject: "alice", ConversationKind: "subchannel", ConversationID: "group-a",
		ChatID: "group-a", ThreadID: "thread-a", ScopeID: "scope-wrong-chat-sub",
	})
	_, _, err = EnsureIMWorkspaceProject(wrongSubchannelChat.ctx, f.db, f.files, nil, f.admission())
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	wrongGroupChat := f.addActor(t, imWorkspaceActorSpec{
		Subject: "alice", ConversationKind: "group", ConversationID: "group-a",
		ChatID: "group-other", ScopeID: "scope-wrong-chat-group",
	})
	_, _, err = EnsureIMWorkspaceProject(wrongGroupChat.ctx, f.db, f.files, nil, f.admission())
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	wrongPrivateChat := f.addActor(t, imWorkspaceActorSpec{
		Subject: "carol", ConversationKind: "private", ConversationID: "carol", ScopeID: "dm:carol",
	})
	require.NoError(t, f.db.Model(&imWorkspaceMapping{}).Where("id = ?", wrongPrivateChat.mapping).
		UpdateColumn("chat_id", "leak").Error)
	_, _, err = EnsureIMWorkspaceProject(wrongPrivateChat.ctx, f.db, f.files, nil, f.admission())
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)

	botTwo := f.addActor(t, imWorkspaceActorSpec{
		Subject: "alice", ConversationID: "group-a", ScopeID: "scope-bot2", BotGeneration: "bot-2",
	})
	_, botScope, err := EnsureIMWorkspaceProject(botTwo.ctx, f.db, f.files, nil, f.admission())
	require.NoError(t, err)
	require.NotEqual(t, scopeA.ProjectID, botScope.ProjectID)
	changedBot := types.WithIMWorkspaceIdentity(aliceA.ctx, func() types.IMWorkspaceIdentity {
		id := aliceA.identity
		id.BotGeneration = "bot-2"
		return id
	}())
	_, _, err = OpenIMWorkspaceProject(changedBot, f.db, f.files, nil, f.admission())
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)

	agentB := f.addActor(t, imWorkspaceActorSpec{
		Subject: "alice", AgentID: "agent-b", ConversationID: "group-a", ScopeID: "scope-agent-b",
	})
	_, agentBScope, err := EnsureIMWorkspaceProject(agentB.ctx, f.db, f.files, nil, f.admission())
	require.NoError(t, err)
	require.NotEqual(t, scopeA.ProjectID, agentBScope.ProjectID)
	changedAgent := aliceA.ctx
	changedAgent = types.WithIMWorkspaceIdentity(changedAgent, func() types.IMWorkspaceIdentity {
		id := aliceA.identity
		id.AgentID = "agent-b"
		return id
	}())
	_, _, err = OpenIMWorkspaceProject(changedAgent, f.db, f.files, nil, f.admission())
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)

	tenantEight := f.addActor(t, imWorkspaceActorSpec{
		Tenant: 8, AgentID: "agent-8", ConfigID: "cfg-8", Subject: "alice", ConnectionID: "conn-8",
		ConversationID: "group-8", ScopeID: "scope-8",
	})
	_, tenantEightScope, err := EnsureIMWorkspaceProject(tenantEight.ctx, f.db, f.files, nil, f.admission())
	require.NoError(t, err)
	require.NotEqual(t, scopeA.ProjectID, tenantEightScope.ProjectID)
	require.NotEqual(t, scopeA.TenantID, tenantEightScope.TenantID)
	changedTenant := types.WithIMWorkspaceIdentity(aliceA.ctx, func() types.IMWorkspaceIdentity {
		id := aliceA.identity
		id.TenantID = 8
		return id
	}())
	_, _, err = OpenIMWorkspaceProject(changedTenant, f.db, f.files, nil, f.admission())
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)

	changedScope := types.WithIMWorkspaceIdentity(aliceA.ctx, func() types.IMWorkspaceIdentity {
		id := aliceA.identity
		id.ScopeID = "scope-changed"
		return id
	}())
	_, _, err = OpenIMWorkspaceProject(changedScope, f.db, f.files, nil, f.admission())
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)

	channelWeb := scopeA
	channelWeb.Channel = "web"
	channelWeb.ConnectionID, channelWeb.BotID, channelWeb.BotGeneration = "", "", ""
	channelWeb.ConversationID, channelWeb.ConversationKind, channelWeb.SubchannelID = "", "", ""
	_, err = storeA.Read(aliceA.ctx, channelWeb, pA.RevisionID)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
}

func TestIMWorkspaceProjectMetadataConcurrencyPreservesUnknownKeys(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	outputs := `[{"Input":"in","Message":"m","Owner":"owner","Hashes":["hash"],"States":["saved"]}]`
	receipts := `[{"ID":"team-1","Owner":"owner","InputID":"input-1","Result":"succeeded","FinishedAt":1760000000}]`
	actor := f.addActor(t, imWorkspaceActorSpec{
		Subject: "alice", ConversationID: "group-a", ScopeID: "scope-a",
		UnknownMetadata: map[string]string{
			"unknown_keep": "keep-me", "octo_output_pointers_v1": outputs, "octo_recent_teams": receipts,
		},
	})
	_, err := imWorkspaceStorageKey(f.files, true)
	require.NoError(t, err)

	type result struct {
		store *WorkspaceManifestStore
		scope WorkspaceScope
		err   error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	var wait sync.WaitGroup
	for i := 0; i < 2; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			<-start
			store, scope, err := EnsureIMWorkspaceProject(actor.ctx, f.db.Session(&gorm.Session{NewDB: true}), f.files, nil, f.admission())
			results <- result{store, scope, err}
		}()
	}
	close(start)
	wait.Wait()
	close(results)
	first := <-results
	second := <-results
	require.NoError(t, first.err)
	require.NoError(t, second.err)
	require.Equal(t, first.scope.ProjectID, second.scope.ProjectID)
	require.Equal(t, first.scope, second.scope)

	var stored imWorkspaceMapping
	require.NoError(t, f.db.Where("id = ? AND tenant_id = ?", actor.mapping, 7).Take(&stored).Error)
	var metadata map[string]string
	require.NoError(t, json.Unmarshal(stored.Metadata, &metadata))
	require.Equal(t, "keep-me", metadata["unknown_keep"])
	require.Equal(t, outputs, metadata["octo_output_pointers_v1"])
	require.Equal(t, receipts, metadata["octo_recent_teams"])
	catalog, present, err := decodeIMWorkspaceCatalog(func() map[string]json.RawMessage {
		raw, err := decodeIMWorkspaceMetadata(stored.Metadata)
		require.NoError(t, err)
		return raw
	}())
	require.NoError(t, err)
	require.True(t, present)
	require.Len(t, catalog.Projects, 1)
	require.Equal(t, first.scope.ProjectID, catalog.Projects[0].ProjectID)
}

func readIMWorkspaceMetadata(t *testing.T, db *gorm.DB, mappingID string) (map[string]string, imWorkspaceProjectBinding) {
	t.Helper()
	var stored imWorkspaceMapping
	require.NoError(t, db.Where("id = ?", mappingID).Take(&stored).Error)
	var metadata map[string]string
	require.NoError(t, json.Unmarshal(stored.Metadata, &metadata))
	encoded := metadata[imWorkspaceProjectsKey]
	require.NotEmpty(t, encoded)
	var catalog imWorkspaceProjectCatalog
	require.NoError(t, json.Unmarshal([]byte(encoded), &catalog))
	require.Len(t, catalog.Projects, 1)
	return metadata, catalog.Projects[0]
}

func writeIMWorkspaceMetadata(t *testing.T, db *gorm.DB, mappingID string, metadata map[string]string) {
	t.Helper()
	raw, err := json.Marshal(metadata)
	require.NoError(t, err)
	require.NoError(t, db.Model(&imWorkspaceMapping{}).Where("id = ?", mappingID).UpdateColumn("metadata", types.JSON(raw)).Error)
}

func TestIMWorkspaceProjectFailClosedBoundaries(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	legacy := f.addActor(t, imWorkspaceActorSpec{
		Subject: "legacy", ConversationID: "group-legacy", ScopeID: "scope-legacy", LegacyMetadata: true,
	})
	_, err := ResolveIMWorkspaceProject(legacy.ctx, f.db)
	require.ErrorIs(t, err, ErrWorkspaceNoProject)
	_, _, err = OpenIMWorkspaceProject(legacy.ctx, f.db, f.files, nil, f.admission())
	require.ErrorIs(t, err, ErrWorkspaceNoProject)
	_, _, err = EnsureIMWorkspaceProject(legacy.ctx, f.db, f.files, nil, f.admission())
	require.ErrorIs(t, err, ErrWorkspaceNoProject)
	var metadata map[string]string
	var stored imWorkspaceMapping
	require.NoError(t, f.db.Where("id = ?", legacy.mapping).Take(&stored).Error)
	require.NoError(t, json.Unmarshal(stored.Metadata, &metadata))
	require.NotContains(t, metadata, imWorkspaceProjectsKey, "legacy mappings stay without a project")

	actor := f.addActor(t, imWorkspaceActorSpec{Subject: "alice", ConversationID: "group-a", ScopeID: "scope-a"})
	_, scope, err := EnsureIMWorkspaceProject(actor.ctx, f.db, f.files, nil, f.admission())
	require.NoError(t, err)
	originalMetadata, binding := readIMWorkspaceMetadata(t, f.db, actor.mapping)

	multiple := binding
	multiple.ProjectID = "prj_" + workspaceDigest([]byte("second-project"))
	catalogRaw, err := json.Marshal(imWorkspaceProjectCatalog{Version: 1, Projects: []imWorkspaceProjectBinding{binding, multiple}})
	require.NoError(t, err)
	originalMetadata[imWorkspaceProjectsKey] = string(catalogRaw)
	writeIMWorkspaceMetadata(t, f.db, actor.mapping, originalMetadata)
	_, err = ResolveIMWorkspaceProject(actor.ctx, f.db)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	_, _, err = OpenIMWorkspaceProject(actor.ctx, f.db, f.files, nil, f.admission())
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)

	wrongOwner := binding
	wrongOwner.OwnerDigest = workspaceDigest([]byte("another-owner"))
	originalMetadata, _ = readIMWorkspaceMetadataAfterReset(t, f.db, actor.mapping, binding)
	catalogRaw, err = json.Marshal(imWorkspaceProjectCatalog{Version: 1, Projects: []imWorkspaceProjectBinding{wrongOwner}})
	require.NoError(t, err)
	originalMetadata[imWorkspaceProjectsKey] = string(catalogRaw)
	writeIMWorkspaceMetadata(t, f.db, actor.mapping, originalMetadata)
	_, err = ResolveIMWorkspaceProject(actor.ctx, f.db)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)

	wrongScope := binding
	wrongScope.ScopeDigest = workspaceDigest([]byte("wrong-scope"))
	originalMetadata, _ = readIMWorkspaceMetadataAfterReset(t, f.db, actor.mapping, binding)
	catalogRaw, err = json.Marshal(imWorkspaceProjectCatalog{Version: 1, Projects: []imWorkspaceProjectBinding{wrongScope}})
	require.NoError(t, err)
	originalMetadata[imWorkspaceProjectsKey] = string(catalogRaw)
	writeIMWorkspaceMetadata(t, f.db, actor.mapping, originalMetadata)
	_, _, err = OpenIMWorkspaceProject(actor.ctx, f.db, f.files, nil, f.admission())
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	originalMetadata, _ = readIMWorkspaceMetadataAfterReset(t, f.db, actor.mapping, binding)
	writeIMWorkspaceMetadata(t, f.db, actor.mapping, originalMetadata)

	rootActor := f.addActor(t, imWorkspaceActorSpec{Subject: "unsupported", ConversationID: "group-u", ScopeID: "scope-u"})
	nonWorkspace := &nonWorkspaceFileService{FileService: f.files}
	_, _, err = EnsureIMWorkspaceProject(rootActor.ctx, f.db, nonWorkspace, nil, f.admission())
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	_, err = ResolveIMWorkspaceProject(rootActor.ctx, f.db)
	require.ErrorIs(t, err, ErrWorkspaceNoProject)

	f.isolated = false
	admissionActor := f.addActor(t, imWorkspaceActorSpec{Subject: "unproven", ConversationID: "group-i", ScopeID: "scope-i"})
	_, _, err = EnsureIMWorkspaceProject(admissionActor.ctx, f.db, f.files, nil, f.admission())
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	_, err = ResolveIMWorkspaceProject(admissionActor.ctx, f.db)
	require.ErrorIs(t, err, ErrWorkspaceNoProject)
	f.isolated = true

	f.fileDelivery = false
	deliveryActor := f.addActor(t, imWorkspaceActorSpec{Subject: "no-delivery", ConversationID: "group-d", ScopeID: "scope-d"})
	_, _, err = EnsureIMWorkspaceProject(deliveryActor.ctx, f.db, f.files, nil, f.admission())
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	f.fileDelivery = true

	pinActor := f.addActor(t, imWorkspaceActorSpec{Subject: "pin", ConversationID: "group-p", ScopeID: "scope-p"})
	require.NoError(t, f.db.Model(&types.Session{}).Where("id = ?", pinActor.session).Update("sandbox_config_id", "cfg-missing").Error)
	_, _, err = EnsureIMWorkspaceProject(pinActor.ctx, f.db, f.files, nil, f.admission())
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)

	f.live = false
	_, _, err = OpenIMWorkspaceProject(actor.ctx, f.db, f.files, nil, f.admission())
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	f.live = true
	reopened, reopenedScope, err := OpenIMWorkspaceProject(actor.ctx, f.db, f.files, nil, f.admission())
	require.NoError(t, err)
	require.Equal(t, scope.ProjectID, reopenedScope.ProjectID)
	require.NotNil(t, reopened)
}

type nonWorkspaceFileService struct {
	interfaces.FileService
}

func readIMWorkspaceMetadataAfterReset(t *testing.T, db *gorm.DB, mappingID string, binding imWorkspaceProjectBinding) (map[string]string, imWorkspaceProjectBinding) {
	t.Helper()
	var stored imWorkspaceMapping
	require.NoError(t, db.Where("id = ?", mappingID).Take(&stored).Error)
	var metadata map[string]string
	require.NoError(t, json.Unmarshal(stored.Metadata, &metadata))
	raw, err := json.Marshal(imWorkspaceProjectCatalog{Version: 1, Projects: []imWorkspaceProjectBinding{binding}})
	require.NoError(t, err)
	metadata[imWorkspaceProjectsKey] = string(raw)
	return metadata, binding
}

func TestIMWorkspaceProjectLiveSourcesAndRevocation(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	actor := f.addActor(t, imWorkspaceActorSpec{Subject: "alice", ConversationID: "group-a", ScopeID: "scope-a"})
	_, _, err := EnsureIMWorkspaceProject(actor.ctx, f.db, f.files, nil, f.admission())
	require.NoError(t, err)

	kb := types.KnowledgeBase{
		ID: "kb", TenantID: 7, Name: "source-kb", Type: "document",
		IndexingStrategy: types.IndexingStrategy{VectorEnabled: true, WikiEnabled: true},
	}
	require.NoError(t, f.db.Create(&kb).Error)
	manual, err := types.NewManualKnowledgeMetadata("source", types.ManualKnowledgeStatusPublish, 1).ToJSON()
	require.NoError(t, err)
	baseTime := time.Now().UTC().Add(-3 * time.Hour).Truncate(time.Second)
	document := types.Knowledge{
		ID: "doc", TenantID: 7, KnowledgeBaseID: "kb", Type: types.KnowledgeTypeManual,
		Title: "source", EnableStatus: "enabled", Metadata: manual, UpdatedAt: baseTime,
	}
	require.NoError(t, f.db.Create(&document).Error)
	var storedDocument types.Knowledge
	require.NoError(t, f.db.Where("id = ? AND tenant_id = ?", "doc", 7).Take(&storedDocument).Error)
	require.Equal(t, baseTime, storedDocument.UpdatedAt.UTC())
	chunk := types.Chunk{
		ID: "chunk", TenantID: 7, KnowledgeID: "doc", KnowledgeBaseID: "kb",
		Content: "chunk body", ContentRevision: 2, IsEnabled: true, IndexStatus: "ready", ChunkType: types.ChunkTypeText,
	}
	require.NoError(t, f.db.Create(&chunk).Error)
	wiki := types.WikiPage{
		ID: "wiki", TenantID: 7, KnowledgeBaseID: "kb", Slug: "guide", Title: "Guide",
		PageType: "concept", Status: types.WikiPageStatusPublished, Content: "wiki body", Version: 2,
		SourceRefs: types.StringArray{"doc|source"}, UpdatedAt: baseTime.Add(time.Hour),
	}
	require.NoError(t, f.db.Create(&wiki).Error)
	require.NoError(t, f.db.Create(&types.Knowledge{
		ID: "other", TenantID: 7, KnowledgeBaseID: "kb", Type: types.KnowledgeTypeManual,
		Title: "other", EnableStatus: "enabled", Metadata: manual, UpdatedAt: baseTime,
	}).Error)
	require.NoError(t, f.db.Create(&types.WikiPage{
		ID: "wiki-other", TenantID: 7, KnowledgeBaseID: "kb", Slug: "other", Title: "Other",
		PageType: "concept", Status: types.WikiPageStatusPublished, Content: "other wiki", Version: 1,
		SourceRefs: types.StringArray{"other|Other"}, UpdatedAt: baseTime.Add(time.Hour),
	}).Error)
	require.NoError(t, f.db.Create(&types.WikiPage{
		ID: "wiki-empty", TenantID: 7, KnowledgeBaseID: "kb", Slug: "empty", Title: "Empty",
		PageType: "concept", Status: types.WikiPageStatusPublished, Content: "empty wiki", Version: 1,
		UpdatedAt: baseTime.Add(time.Hour),
	}).Error)
	require.NoError(t, f.db.Create(&types.WikiPage{
		ID: "wiki-malformed", TenantID: 7, KnowledgeBaseID: "kb", Slug: "malformed", Title: "Malformed",
		PageType: "concept", Status: types.WikiPageStatusPublished, Content: "malformed wiki", Version: 1,
		SourceRefs: types.StringArray{"doc|source", ""}, UpdatedAt: baseTime.Add(time.Hour),
	}).Error)

	documentRef := types.WorkspaceSourceRef{
		Kind: types.WorkspaceSourceDocument, TenantID: 7, KnowledgeBaseID: "kb", KnowledgeID: "doc",
		Version: types.KnowledgeDistributionFingerprint(&storedDocument), Digest: types.KnowledgeFingerprint(&storedDocument),
	}
	chunkRef := types.WorkspaceSourceRef{
		Kind: types.WorkspaceSourceChunk, TenantID: 7, KnowledgeBaseID: "kb", KnowledgeID: "doc", ChunkID: "chunk",
		ContentRevision: 2, Digest: workspaceDigest([]byte("chunk body")),
	}
	wikiRef := types.WorkspaceSourceRef{
		Kind: types.WorkspaceSourceWiki, TenantID: 7, KnowledgeBaseID: "kb", WikiSlug: "guide",
		WikiVersion: 2, Digest: types.WikiContentDigest("wiki body"), SourceDocs: types.CanonicalWikiSourceDocs(wiki.SourceRefs),
	}
	otherWikiRef := types.WorkspaceSourceRef{
		Kind: types.WorkspaceSourceWiki, TenantID: 7, KnowledgeBaseID: "kb", WikiSlug: "other",
		WikiVersion: 1, Digest: types.WikiContentDigest("other wiki"),
	}
	emptyWikiRef := types.WorkspaceSourceRef{
		Kind: types.WorkspaceSourceWiki, TenantID: 7, KnowledgeBaseID: "kb", WikiSlug: "empty",
		WikiVersion: 1, Digest: types.WikiContentDigest("empty wiki"),
	}
	malformedWikiRef := types.WorkspaceSourceRef{
		Kind: types.WorkspaceSourceWiki, TenantID: 7, KnowledgeBaseID: "kb", WikiSlug: "malformed",
		WikiVersion: 1, Digest: types.WikiContentDigest("malformed wiki"),
	}

	originalBody := []byte("original bytes")
	originalSHA := workspaceDigest(originalBody)
	require.NoError(t, f.db.Create(&octointegration.OpenKnowledgePolicy{TenantID: 7, Revision: "publish-1", Snapshot: "{}"}).Error)
	require.NoError(t, f.db.Exec(
		"CREATE TABLE octo_open_knowledge_files (tenant_id BIGINT,policy_revision TEXT,knowledge_base_id TEXT,knowledge_id TEXT,name TEXT,sha256 TEXT,revision TEXT,resource_id TEXT)",
	).Error)
	require.NoError(t, f.db.Exec(
		"INSERT INTO octo_open_knowledge_files VALUES (7,'publish-1','kb','doc','source.pdf',?,'source-v1','manual-markdown')",
		originalSHA,
	).Error)
	originalRef := types.KnowledgeOriginalRef{
		TenantID: 7, KnowledgeBaseID: "kb", KnowledgeID: "doc", PolicyRevision: "publish-1",
		ResourceID: "manual-markdown", SourceRevision: "source-v1", SourceSHA256: originalSHA,
		SHA256: originalSHA, Size: int64(len(originalBody)), Name: "source.pdf", Kind: "original", Version: "source-v1",
	}
	liveOriginal := true
	sourceCtx := types.WithIMOriginals(actor.ctx, "publish-1")
	sourceCtx = types.WithIMOriginalCheck(sourceCtx, func(_ context.Context, kbID, docID, resourceID string) (string, error) {
		if !liveOriginal || kbID != "kb" || docID != "doc" || resourceID != "manual-markdown" {
			return "", ErrWorkspaceUnavailable
		}
		return originalSHA, nil
	})
	store, scope, err := OpenIMWorkspaceProject(sourceCtx, f.db, f.files, nil, f.admission())
	require.NoError(t, err)

	for _, ref := range []types.WorkspaceSourceRef{documentRef, chunkRef, wikiRef} {
		require.NoError(t, VerifyWorkspaceSource(sourceCtx, f.db, scope, ref))
	}
	require.NoError(t, VerifyWorkspaceSource(sourceCtx, f.db, scope, otherWikiRef))
	require.NoError(t, VerifyWorkspaceSource(sourceCtx, f.db, scope, emptyWikiRef))
	require.NoError(t, VerifyWorkspaceSource(sourceCtx, f.db, scope, malformedWikiRef))
	body := []byte("draft")
	edit := WorkspaceDelta{
		FileID: "draft", Path: "draft.md", Kind: "document", Size: int64(len(body)), SHA256: workspaceDigest(body),
		Sources:    []types.KnowledgeOriginalRef{originalRef},
		SourceRefs: []types.WorkspaceSourceRef{documentRef, chunkRef, wikiRef},
		Open:       func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil },
	}
	turn, err := store.BeginTurn(sourceCtx, scope, workspaceRequest("", 1<<20), workingFence, nil)
	require.NoError(t, err)
	saved, err := turn.Save(sourceCtx, []WorkspaceDelta{edit})
	require.NoError(t, err)
	require.Len(t, saved.Files, 1)
	require.Equal(t, []types.WorkspaceSourceRef{documentRef, chunkRef, wikiRef}, saved.Files[0].SourceRefs)
	require.Equal(t, []types.KnowledgeOriginalRef{originalRef}, saved.Files[0].Sources)

	assertDenied := func(label string) {
		t.Helper()
		_, err := store.Read(sourceCtx, scope, saved.RevisionID)
		require.ErrorIs(t, err, ErrWorkspaceUnavailable, label)
		var sink bytes.Buffer
		require.ErrorIs(t, store.StageFile(sourceCtx, scope, saved.RevisionID, "draft", &sink), ErrWorkspaceUnavailable, label)
		require.Zero(t, sink.Len(), label)
		_, err = store.BeginTurn(sourceCtx, scope, workspaceRequest(saved.RevisionID, 1<<20), workingFence, nil)
		require.ErrorIs(t, err, ErrWorkspaceUnavailable, label)
		require.ErrorIs(t, store.BindDelivery(sourceCtx, scope, saved.RevisionID, saved.TurnID, 0, saved.Files[0].SHA256),
			ErrWorkspaceUnavailable, label)
	}
	assertAllowed := func(label string) {
		t.Helper()
		current, err := store.Read(sourceCtx, scope, saved.RevisionID)
		require.NoError(t, err, label)
		require.Equal(t, saved.RevisionID, current.RevisionID)
		probe, err := store.BeginTurn(sourceCtx, scope, workspaceRequest(saved.RevisionID, 1<<20), workingFence, nil)
		require.NoError(t, err, label)
		require.NoError(t, probe.Abort(sourceCtx), label)
	}

	restoreTurn, err := store.BeginTurn(sourceCtx, scope, workspaceRequest(saved.RevisionID, 1<<20), workingFence, nil)
	require.NoError(t, err)
	saveTurn, err := store.BeginTurn(sourceCtx, scope, workspaceRequest(saved.RevisionID, 1<<20), workingFence, nil)
	require.NoError(t, err)
	require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id = ?", "doc").UpdateColumn("enable_status", "disabled").Error)
	assertDenied("disabled document")
	require.NoError(t, VerifyWorkspaceSource(sourceCtx, f.db, scope, otherWikiRef))
	require.ErrorIs(t, restoreTurn.Restore(sourceCtx, func(WorkspaceFile) (io.WriteCloser, error) {
		return &workspaceOutput{}, nil
	}), ErrWorkspaceUnavailable)
	_, err = saveTurn.Save(sourceCtx, []WorkspaceDelta{workspaceEdit("draft", "changed")})
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id = ?", "doc").UpdateColumn("enable_status", "enabled").Error)
	assertAllowed("restored document")

	manualDraft, err := types.NewManualKnowledgeMetadata("source", types.ManualKnowledgeStatusDraft, 1).ToJSON()
	require.NoError(t, err)
	require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id = ?", "doc").UpdateColumn("metadata", manualDraft).Error)
	assertDenied("withdrawn document")
	require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id = ?", "doc").UpdateColumn("metadata", manual).Error)
	assertAllowed("republished document")
	require.NoError(t, f.db.Delete(&types.Knowledge{}, "id = ? AND tenant_id = ?", "doc", 7).Error)
	assertDenied("deleted document")
	require.NoError(t, f.db.Exec("UPDATE knowledges SET deleted_at = NULL WHERE id = 'doc' AND tenant_id = 7").Error)
	assertAllowed("restored deleted document")
	require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id = ?", "doc").UpdateColumns(map[string]any{
		"updated_at": storedDocument.UpdatedAt.Add(time.Hour), "octo_content_revision": storedDocument.OctoContentRevision + 1,
	}).Error)
	assertAllowed("document version changed")
	require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id = ?", "doc").UpdateColumns(map[string]any{
		"updated_at": storedDocument.UpdatedAt, "octo_content_revision": storedDocument.OctoContentRevision,
	}).Error)
	assertAllowed("restored document version")

	review := types.KnowledgeLifecycle{
		Revision: 1, State: "approved", Product: "test", Owner: "owner", SourceRef: "source", Version: "v1",
		Fingerprint: types.KnowledgeFingerprint(&storedDocument), SubmittedBy: "submitter", ReviewedBy: "reviewer",
		ReviewedAt: storedDocument.UpdatedAt.Add(2 * time.Hour), ValidFrom: storedDocument.UpdatedAt.Add(-time.Hour),
		ValidUntil: time.Now().UTC().Add(24 * time.Hour),
	}
	rawReview, err := json.Marshal(review)
	require.NoError(t, err)
	require.NoError(t, f.db.Exec("UPDATE knowledges SET octo_lifecycle = ? WHERE id = 'doc' AND tenant_id = 7", string(rawReview)).Error)
	assertAllowed("source approved after wiki page")
	require.NoError(t, f.db.Exec("UPDATE knowledges SET octo_lifecycle = NULL WHERE id = 'doc' AND tenant_id = 7").Error)
	assertAllowed("restored source review")

	require.NoError(t, f.db.Model(&types.Chunk{}).Where("id = ?", "chunk").UpdateColumn("content_revision", 3).Error)
	assertAllowed("chunk revision changed")
	require.NoError(t, f.db.Model(&types.Chunk{}).Where("id = ?", "chunk").UpdateColumn("content_revision", 2).Error)
	assertAllowed("restored chunk revision")
	require.NoError(t, f.db.Model(&types.Chunk{}).Where("id = ?", "chunk").UpdateColumn("content", "changed chunk").Error)
	assertAllowed("chunk digest changed")
	require.NoError(t, f.db.Model(&types.Chunk{}).Where("id = ?", "chunk").UpdateColumns(map[string]any{"content": "chunk body", "content_revision": 2}).Error)
	assertAllowed("restored chunk")

	require.NoError(t, f.db.Model(&types.WikiPage{}).Where("id = ?", "wiki").UpdateColumn("status", types.WikiPageStatusDraft).Error)
	assertDenied("unpublished wiki")
	require.NoError(t, f.db.Model(&types.WikiPage{}).Where("id = ?", "wiki").UpdateColumn("status", types.WikiPageStatusPublished).Error)
	assertAllowed("republished wiki")
	require.NoError(t, f.db.Model(&types.WikiPage{}).Where("id = ?", "wiki").UpdateColumn("version", 3).Error)
	assertAllowed("wiki version changed")
	require.NoError(t, f.db.Model(&types.WikiPage{}).Where("id = ?", "wiki").UpdateColumn("version", 2).Error)
	assertAllowed("restored wiki version")
	require.NoError(t, f.db.Model(&types.WikiPage{}).Where("id = ?", "wiki").UpdateColumn("content", "changed wiki").Error)
	assertAllowed("wiki digest changed")
	require.NoError(t, f.db.Model(&types.WikiPage{}).Where("id = ?", "wiki").UpdateColumns(map[string]any{"content": "wiki body", "version": 2}).Error)
	assertAllowed("restored wiki")

	liveOriginal = false
	assertDenied("revoked original")
	liveOriginal = true
	assertAllowed("restored original")
	require.NoError(t, f.db.Exec("UPDATE octo_open_knowledge_files SET revision='source-v2' WHERE tenant_id=7").Error)
	assertDenied("original source revision changed")
	require.NoError(t, f.db.Exec("UPDATE octo_open_knowledge_files SET revision='source-v1' WHERE tenant_id=7").Error)
	assertAllowed("restored original source revision")
	require.NoError(t, f.db.Exec("UPDATE octo_open_knowledge_files SET sha256=? WHERE tenant_id=7", workspaceDigest([]byte("changed bytes"))).Error)
	assertDenied("original digest changed")
	require.NoError(t, f.db.Exec("UPDATE octo_open_knowledge_files SET sha256=? WHERE tenant_id=7", originalSHA).Error)
	assertAllowed("restored original digest")

	base := &WorkspaceManifest{WorkspaceCommit: WorkspaceCommit{Files: []WorkspaceFile{{SourceRefs: []types.WorkspaceSourceRef{documentRef}}}}}
	require.False(t, retainsWorkspaceOrigins(base, WorkspaceCommit{}))
	require.True(t, retainsWorkspaceOrigins(base, WorkspaceCommit{Files: []WorkspaceFile{{SourceRefs: []types.WorkspaceSourceRef{documentRef}}}}))
}

func TestIMWorkspaceProjectReservationLeaseAndLateWriter(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	limit := int64(10)
	f.hardLimits.UserBytes = &limit
	actor := f.addActor(t, imWorkspaceActorSpec{Subject: "alice", ConversationID: "group-a", ScopeID: "scope-a"})
	store, scope, err := EnsureIMWorkspaceProject(actor.ctx, f.db, f.files, nil, f.admission())
	require.NoError(t, err)

	first, err := store.BeginTurn(actor.ctx, scope, workspaceRequest("", 8), workingFence, nil)
	require.NoError(t, err)
	_, err = store.BeginTurn(actor.ctx, scope, workspaceRequest("", 5), workingFence, nil)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	require.NoError(t, first.Abort(actor.ctx))
	second, err := store.BeginTurn(actor.ctx, scope, workspaceRequest("", 8), workingFence, nil)
	require.NoError(t, err)
	require.NoError(t, second.write.query(f.db).UpdateColumn("expires_at", time.Now().UTC().Add(-time.Minute)).Error)
	_, err = second.Save(actor.ctx, []WorkspaceDelta{workspaceEdit("A", "12345678")})
	require.ErrorIs(t, err, ErrWorkspaceConflict)
	require.NoError(t, store.ReconcileWrites(actor.ctx, scope))
	clean, err := store.BeginTurn(actor.ctx, scope, workspaceRequest("", 8), workingFence, nil)
	require.NoError(t, err)
	require.NoError(t, clean.Abort(actor.ctx))

	limit = 100
	seed, err := store.BeginTurn(actor.ctx, scope, workspaceRequest("", 16), workingFence, nil)
	require.NoError(t, err)
	base, err := seed.Save(actor.ctx, []WorkspaceDelta{workspaceEdit("A", "12345678")})
	require.NoError(t, err)
	old, err := store.BeginTurn(actor.ctx, scope, workspaceRequest(base.RevisionID, 16), workingFence, nil)
	require.NoError(t, err)
	winner, err := store.BeginTurn(actor.ctx, scope, workspaceRequest(base.RevisionID, 16), workingFence, nil)
	require.NoError(t, err)
	committed, err := winner.Save(actor.ctx, []WorkspaceDelta{workspaceEdit("A", "winner!!")})
	require.NoError(t, err)
	_, err = old.Save(actor.ctx, []WorkspaceDelta{workspaceEdit("A", "late!!!!")})
	require.ErrorIs(t, err, ErrWorkspaceConflict)
	require.NoError(t, old.Abort(actor.ctx))
	head, err := store.Read(actor.ctx, scope, "")
	require.NoError(t, err)
	require.Equal(t, committed.RevisionID, head.RevisionID)
	require.Equal(t, "winner!!", func() string {
		var out bytes.Buffer
		require.NoError(t, store.StageFile(actor.ctx, scope, head.RevisionID, "A", &out))
		return out.String()
	}())
}

func TestIMProjectOnlyCapabilityAllowsProjectWithoutDelivery(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	f.fileDelivery = false
	actor := f.addActor(t, imWorkspaceActorSpec{
		Subject: "project-only", ConversationID: "group-project", ScopeID: "scope-project", ProjectOnly: true,
	})
	store, scope, err := EnsureIMWorkspaceProject(actor.ctx, f.db, f.files, nil, f.admission())
	require.NoError(t, err)
	require.Equal(t, "im", scope.Channel)
	reopened, reopenedScope, err := OpenIMWorkspaceProject(actor.ctx, f.db, f.files, nil, f.admission())
	require.NoError(t, err)
	require.Equal(t, scope.ProjectID, reopenedScope.ProjectID)
	_, err = reopened.permit(actor.ctx, f.db, scope, "read", nil)
	require.NoError(t, err)
	_, err = reopened.permit(actor.ctx, f.db, scope, "commit", nil)
	require.NoError(t, err)

	limit := int64(16)
	f.hardLimits.UserBytes = &limit
	first, err := store.BeginTurn(actor.ctx, scope, workspaceRequest("", 16), workingFence, nil)
	require.NoError(t, err)
	_, err = store.BeginTurn(actor.ctx, scope, workspaceRequest("", 16), workingFence, nil)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable, "project reservations must respect quota under the workspace lock")
	edit := workspaceEdit("doc", "project-body")
	edit.Path = "note.txt"
	saved, err := first.Save(actor.ctx, []WorkspaceDelta{edit})
	require.NoError(t, err, "project-only capability must commit without file delivery")
	readBack, err := store.Read(actor.ctx, scope, saved.RevisionID)
	require.NoError(t, err)
	require.Len(t, readBack.Files, 1)
	var out bytes.Buffer
	require.NoError(t, store.StageFile(actor.ctx, scope, saved.RevisionID, edit.FileID, &out))
	require.Equal(t, "project-body", out.String())
	_, err = store.permit(actor.ctx, f.db, scope, "bind", readBack)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable, "delivery must still require the delivery capability")
}
