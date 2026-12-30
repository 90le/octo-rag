//go:build docker_integration

package service

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type imProjectDockerChecker struct {
	tenant  uint64
	session string
}

func (c imProjectDockerChecker) SessionExists(_ context.Context, key sandbox.SessionSandboxKey) (bool, error) {
	return c.tenant == key.TenantID && c.session == key.SessionID, nil
}

type imProjectDockerLoader struct {
	config *types.TenantSandboxConfig
}

func (l imProjectDockerLoader) Load(context.Context, uint64, string) (sandbox.ResolvedTenantSandboxConfig, error) {
	return sandbox.ResolvedTenantSandboxConfig{Found: true, Config: l.config}, nil
}

func projectDockerFence(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || !grant.AllowProject {
		return types.ErrIMSandboxDenied
	}
	return grant.Revalidate(ctx)
}

func TestIMProjectHeadOnlyNewDocumentAndAudit(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	ctx := f.ctx
	baseDoc := types.Knowledge{ID: "base-doc", TenantID: 7, KnowledgeBaseID: "kb", Type: "file", Title: "base", EnableStatus: "enabled"}
	require.NoError(t, f.db.Create(&baseDoc).Error)
	require.NoError(t, f.db.Where("id=?", "base-doc").Take(&baseDoc).Error)
	edit := workspaceEdit("deck", "data")
	edit.Path = "deck.txt"
	edit.SourceRefs = []types.WorkspaceSourceRef{{
		Kind: types.WorkspaceSourceDocument, TenantID: 7, KnowledgeBaseID: "kb", KnowledgeID: baseDoc.ID,
		Version: types.KnowledgeDistributionFingerprint(&baseDoc), Digest: types.KnowledgeFingerprint(&baseDoc),
	}}
	seed, err := f.store.BeginTurn(ctx, f.scope, workspaceRequest("", 16), workingFence, nil)
	require.NoError(t, err)
	base, err := seed.Save(ctx, []WorkspaceDelta{edit})
	require.NoError(t, err)
	pinner := NewSessionSandboxPinner(f.db)
	validated, err := validateIMSandboxPin(ctx, pinner, f.scope.SessionID, false)
	require.NoError(t, err)
	ctx, err = validated.withBaseline(ctx)
	require.NoError(t, err)
	fp, err := validated.fingerprint()
	require.NoError(t, err)
	backend := &imProjectBackend{imTestBackend: &imTestBackend{}}
	backend.ensureFn = func(context.Context, string, bool) (string, error) { return "container", nil }
	guard := &imGuardedSandbox{backend: backend, pinner: pinner, configFingerprint: fp}
	manager := &IMProjectTurnManager{db: f.db, files: f.files, pinner: pinner}
	grant, _ := types.IMSandboxGrantFromContext(ctx)
	start := IMProjectTurnStart{TurnID: "export-2", Fence: workingFence}
	turn, err := manager.beginGuarded(ctx, start, guard, grant, SandboxPin{TenantID: 7, ConfigID: "cfg-7"})
	require.NoError(t, err)
	ctx = WithIMProjectSourceEvidence(turn.Apply(ctx), IMProjectSourceEvidence{
		RequireSourceRevalidation: true, ResumeSources: f.sources[1:2],
		ValidateResumeSources: func(context.Context, []types.ResumeSource) error { return nil },
	})
	_, changed, err := turn.Finish(ctx)
	require.NoError(t, err)
	require.False(t, changed)
	proof := turn.UnchangedProvenance()
	require.Len(t, proof.ProjectSourceRefs, 1)
	require.Equal(t, "doc-1", proof.ProjectSourceRefs[0].KnowledgeID)
	verify := func(proofs ...IMProjectOutputProof) error {
		return manager.VerifyOutputRevision(ctx, base.RevisionID, start.TurnID, true, true, proofs...)
	}
	require.NoError(t, verify(proof))
	require.NoError(t, turn.VerifyDelivery(ctx, base.RevisionID))
	require.Zero(t, projectPrepareDenials(t, f))
	require.ErrorIs(t, verify(), ErrWorkspaceUnavailable)
	bad := proof
	bad.ProjectSourceRefs = nil
	require.ErrorIs(t, verify(bad), ErrWorkspaceUnavailable)
	require.ErrorIs(t, manager.VerifyOutputRevision(ctx, "", start.TurnID, false, false, proof), ErrWorkspaceUnavailable)
	require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id=?", "doc-1").UpdateColumn("enable_status", "disabled").Error)
	require.NoError(t, manager.VerifyRevision(ctx, base.RevisionID))
	require.ErrorIs(t, verify(proof), ErrWorkspaceUnavailable)
	require.ErrorIs(t, turn.VerifyDelivery(ctx, base.RevisionID), ErrWorkspaceUnavailable)
	require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id=?", "doc-1").UpdateColumn("enable_status", "enabled").Error)
	require.NoError(t, verify(proof))
	require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id=?", "base-doc").UpdateColumn("enable_status", "disabled").Error)
	require.ErrorIs(t, verify(proof), ErrWorkspaceUnavailable)
	require.ErrorIs(t, turn.VerifyDelivery(ctx, base.RevisionID), ErrWorkspaceUnavailable)
}

func projectPrepareDenials(t *testing.T, f *imProjectSourceFixture) int64 {
	t.Helper()
	var count int64
	require.NoError(t, f.db.Model(&types.AuditLog{}).Where("action=? AND outcome=?", "workspace.prepare", types.AuditOutcomeDenied).Count(&count).Error)
	return count
}

func TestIMProjectIndexedBindingIdentity(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	_, proof := independentProjectExport(t, f, f.sources[1:2])
	other := f.addActor(t, imWorkspaceActorSpec{Subject: "other", SessionID: "another", ProjectOnly: true})
	store, otherScope, err := EnsureIMWorkspaceProject(other.ctx, f.db, f.files, nil, f.admission())
	require.NoError(t, err)
	seed, err := store.BeginTurn(other.ctx, otherScope, workspaceRequest("", 16), workingFence, nil)
	require.NoError(t, err)
	require.NoError(t, seed.Abort(other.ctx))
	manager := &IMProjectTurnManager{db: f.db, files: f.files}
	identity, _ := types.IMWorkspaceIdentityFromContext(f.ctx)
	_, binding := readIMWorkspaceMetadata(t, f.db, identity.MappingID)
	var statements []string
	require.NoError(t, f.db.Callback().Query().After("gorm:query").Register("test:indexed_project", func(tx *gorm.DB) {
		if tx.Statement.Table == "octo_workspace_heads" {
			statements = append(statements, tx.Statement.SQL.String())
		}
	}))
	_, resolved, err := manager.openRevisionVerificationForBinding(f.ctx, identity, f.files, binding, nil)
	require.NoError(t, err)
	require.Equal(t, f.scope, resolved)
	require.Len(t, statements, 1)
	require.Contains(t, statements[0], "tenant_id = ? AND scope_key = ?")
	wrong := binding
	wrong.ScopeDigest = workspaceScopeDigest(otherScope)
	_, _, err = manager.openRevisionVerificationForBinding(f.ctx, identity, f.files, wrong, nil)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	require.NoError(t, manager.VerifyOutputRevision(f.ctx, "", "export", false, false, proof))
	// A single extra space still decodes to the same struct, but no longer
	// hashes to the stored key.
	require.NoError(t, f.db.Exec("UPDATE octo_workspace_heads SET identity_json=identity_json || ' ' WHERE scope_key=?", binding.ScopeDigest).Error)
	_, _, err = manager.openRevisionVerificationForBinding(f.ctx, identity, f.files, binding, nil)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
}

func TestIMProjectIndependentDocumentResendIntegration(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	manager, proof := independentProjectExport(t, f, f.sources[1:2])
	require.Zero(t, projectPrepareDenials(t, f))
	require.NoError(t, manager.VerifyOutputRevision(f.ctx, "", "export", false, false, proof))
	require.Zero(t, projectPrepareDenials(t, f))
	forged := proof
	forged.ProjectSourceDigest = workspaceDigest([]byte("forged"))
	require.ErrorIs(t, manager.VerifyOutputRevision(f.ctx, "", "export", false, false, forged), ErrWorkspaceUnavailable)
	require.EqualValues(t, 1, projectPrepareDenials(t, f))
	require.Empty(t, proof.ProjectSources)
	require.Len(t, proof.ProjectSourceRefs, 1)
	require.Equal(t, types.WorkspaceSourceDocument, proof.ProjectSourceRefs[0].Kind)
	require.NoError(t, f.db.Where("id=? AND tenant_id=?", "doc-1", 7).Delete(&types.Knowledge{}).Error)
	require.ErrorIs(t, manager.VerifyOutputRevision(f.ctx, "", "export", false, false, proof), ErrWorkspaceUnavailable)
}

func TestDockerIMProjectTurnManagerIntegration(t *testing.T) {
	image := strings.TrimSpace(os.Getenv("DOCKER_INTEGRATION_IMAGE"))
	cleanImage := strings.TrimSpace(os.Getenv(sandbox.IMTrustedImageEnv))
	if image == "" || cleanImage == "" {
		if os.Getenv("WEKNORA_REQUIRE_INTEGRATION") == "1" {
			t.Fatal("Docker project integration requires DOCKER_INTEGRATION_IMAGE and OCTO_IM_SANDBOX_CLEAN_IMAGE_ID")
		}
		t.Skip("Docker integration image is not configured")
	}
	t.Setenv(sandbox.DockerBackendEnabledEnv, "true")
	cfg := sandbox.DefaultConfig()
	cfg.Type = sandbox.SandboxTypeDocker
	cfg.DockerImage = image
	cfg.DockerHost = strings.TrimSpace(os.Getenv("DOCKER_INTEGRATION_HOST"))
	cfg.DefaultTimeout = 2 * time.Minute

	f := newIMWorkspaceTestFixture(t)
	actor := f.addActor(t, imWorkspaceActorSpec{Subject: "alice", ConversationID: "group-project"})
	ctx := actor.ctx
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	require.True(t, ok)
	grant.AllowShell, grant.AllowProject = true, true
	ctx = types.WithIMSandboxGrant(ctx, grant)
	identity, ok := types.IMWorkspaceIdentityFromContext(ctx)
	require.True(t, ok)
	identity.Project = true
	ctx = types.WithIMWorkspaceIdentity(ctx, identity)
	ctx = types.WithSandboxTenantID(ctx, 7)
	pinner := NewSessionSandboxPinner(f.db)
	validated, err := validateIMSandboxPin(ctx, pinner, actor.session, false)
	require.NoError(t, err)
	ctx, err = validated.withBaseline(ctx)
	require.NoError(t, err)
	ctx = types.WithIMSandboxPolicy(ctx, strings.Repeat("a", 64))
	ctx = withIMSandboxFreshTurn(ctx, true)

	resolver, err := sandbox.NewTenantSandboxResolver(sandbox.TenantSandboxResolverDeps{
		GlobalConfig: cfg, DefaultManager: sandbox.NewDisabledManager(),
		Store:   sandbox.NewMemorySessionSandboxBindingStore(),
		Checker: imProjectDockerChecker{tenant: 7, session: actor.session},
		Loader: imProjectDockerLoader{config: &types.TenantSandboxConfig{
			SandboxType: "docker",
			Docker:      &types.DockerSandboxConfig{Image: image, Host: cfg.DockerHost, NetworkMode: "none"},
		}},
	})
	require.NoError(t, err)
	manager := NewIMProjectTurnManager(
		f.db, f.files, nil, pinner, resolver, sandbox.NewDisabledManager(), f.policy, nil,
	)
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if resolved, err := resolver.Resolve(cleanup, 7, "cfg-7"); err == nil {
			if backend, ok := resolved.(*sandbox.SessionBoundManager); ok {
				_ = backend.DestroySession(cleanup, actor.session)
			}
		}
	}()

	// A legacy pin has no stored owner yet. The production resolver must bind
	// the session tenant before workspace admission compares physical pins.
	guard, _, pin, err := manager.guard(ctx)
	require.NoError(t, err)
	_, err = ResolveIMWorkspaceProject(ctx, f.db)
	require.ErrorIs(t, err, ErrWorkspaceNoProject)
	// A text export need not start Docker. The released empty-base
	// reservation is still required to authorize a later resend.
	empty, err := manager.Begin(ctx, IMProjectTurnStart{TurnID: "export", Fence: projectDockerFence})
	require.NoError(t, err)
	_, changed, err := empty.Finish(WithIMProjectSourceEvidence(empty.Apply(ctx), IMProjectSourceEvidence{
		RequireSourceRevalidation: true,
	}))
	require.NoError(t, err)
	require.False(t, changed)
	require.NoError(t, manager.VerifyOutputRevision(ctx, "", "export", false, false, empty.UnchangedProvenance()))
	require.ErrorIs(t, manager.VerifyOutputRevision(ctx, "", "export", false, false), ErrWorkspaceUnavailable)
	grant.TurnBarrier = types.NewIMSandboxTurnBarrier()
	ctx = types.WithIMSandboxGrant(ctx, grant)
	first, err := manager.Begin(ctx, IMProjectTurnStart{
		TurnID: "turn-1", LeaseID: "lease-1", Fence: projectDockerFence,
	})
	require.NoError(t, err)
	ctx = first.Apply(ctx)
	store, scope, err := OpenIMWorkspaceProject(ctx, f.db, f.files, nil, manager.admission(f.files, pin))
	require.NoError(t, err)
	write, err := tools.NewWriteSandboxFileTool(guard, 0).Execute(
		tools.WithToolExecContext(ctx, &tools.ToolExecContext{SessionID: actor.session}),
		[]byte(`{"path":"/workspace/project/report.md","content":"first"}`))
	require.NoError(t, err)
	require.True(t, write.Success, write.Error)
	result, err := guard.ExecShellCommand(
		ctx, actor.session, "mkdir -p /workspace/project && printf 'first' > /workspace/project/note.txt",
		"/workspace", 30*time.Second, nil,
	)
	require.NoError(t, err)
	require.True(t, result.IsSuccess(), result.Stderr)
	manifest, changed, err := first.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "first", func() string {
		var out bytes.Buffer
		require.NoError(t, store.StageFile(ctx, scope, manifest.RevisionID, manifest.Files[0].FileID, &out))
		return out.String()
	}())

	// The same session, config and policy receive a clean working copy on the
	// next turn after the old container was stopped and quiesced.
	ctx2 := actor.ctx
	grant2, _ := types.IMSandboxGrantFromContext(ctx2)
	grant2.AllowShell, grant2.AllowProject = true, true
	grant2.TurnBarrier = types.NewIMSandboxTurnBarrier()
	ctx2 = types.WithIMSandboxGrant(ctx2, grant2)
	identity2, _ := types.IMWorkspaceIdentityFromContext(ctx2)
	identity2.Project = true
	ctx2 = types.WithIMWorkspaceIdentity(ctx2, identity2)
	ctx2 = types.WithSandboxTenantID(ctx2, 7)
	ctx2 = types.WithIMSandboxPolicy(ctx2, strings.Repeat("a", 64))
	validated2, err := validateIMSandboxPin(ctx2, pinner, actor.session, false)
	require.NoError(t, err)
	ctx2, err = validated2.withBaseline(ctx2)
	require.NoError(t, err)
	ctx2, err = prepareIMSandboxBinding(ctx2, pinner, resolver, actor.session)
	require.NoError(t, err)
	ctx2 = withIMSandboxFreshTurn(ctx2, true)

	second, err := manager.Begin(ctx2, IMProjectTurnStart{
		TurnID: "turn-2", LeaseID: "lease-2", Fence: projectDockerFence,
	})
	require.NoError(t, err)
	ctx2 = second.Apply(ctx2)
	guard2, _, _, err := manager.guard(ctx2)
	require.NoError(t, err)
	edit, err := tools.NewEditSandboxFileTool(guard2).Execute(
		tools.WithToolExecContext(ctx2, &tools.ToolExecContext{SessionID: actor.session}),
		[]byte(`{"path":"/workspace/project/report.md","edits":[{"old_string":"first","new_string":"second"}]}`))
	require.NoError(t, err)
	require.True(t, edit.Success, edit.Error)
	result, err = guard2.ExecShellCommand(
		ctx2, actor.session, "printf 'second' > /workspace/project/note.txt",
		"/workspace", 30*time.Second, nil,
	)
	require.NoError(t, err)
	require.True(t, result.IsSuccess(), result.Stderr)
	manifest2, changed, err := second.Finish(ctx2)
	require.NoError(t, err)
	require.True(t, changed)
	require.NotEqual(t, manifest.RevisionID, manifest2.RevisionID)
	require.Equal(t, "second", func() string {
		var out bytes.Buffer
		require.NoError(t, store.StageFile(ctx2, scope, manifest2.RevisionID, manifest2.Files[0].FileID, &out))
		return out.String()
	}())

	// Re-entering the already committed assistant turn must report the durable
	// receipt before touching a container, model or new revision.
	replayed, err := manager.Begin(ctx2, IMProjectTurnStart{
		TurnID: "turn-2", LeaseID: "lease-replay", Fence: projectDockerFence,
	})
	require.NoError(t, err)
	require.True(t, replayed.AlreadyExecuted())
	head, err := store.Read(ctx2, scope, "")
	require.NoError(t, err)
	require.Equal(t, manifest2.RevisionID, head.RevisionID)

	require.ErrorIs(t, manager.VerifyOutputRevision(ctx2, "", "turn-2", false, false, empty.UnchangedProvenance()), ErrWorkspaceUnavailable)
	// An unchanged snapshot must recheck the source inside the seal when
	// an export was staged, but not for a plain question.
	for _, export := range []bool{false, true} {
		g, _ := types.IMSandboxGrantFromContext(actor.ctx)
		g.AllowShell, g.AllowProject, g.TurnBarrier = true, true, types.NewIMSandboxTurnBarrier()
		check := types.WithIMSandboxGrant(ctx, g)
		check, err = prepareIMSandboxBinding(check, pinner, resolver, actor.session)
		require.NoError(t, err)
		id := "plain"
		if export {
			id = "output-only"
		}
		probe, err := manager.Begin(check, IMProjectTurnStart{TurnID: id, Fence: projectDockerFence})
		require.NoError(t, err)
		calls := 0
		evidence := IMProjectSourceEvidence{
			RequireSourceRevalidation: export,
			ResumeSources:             []types.ResumeSource{{Kind: types.ResumeSourceKindDocument}},
			ValidateResumeSources:     func(context.Context, []types.ResumeSource) error { calls++; return ErrWorkspaceUnavailable },
		}
		_, modified, err := probe.Finish(WithIMProjectSourceEvidence(probe.Apply(check), evidence))
		require.False(t, modified)
		if export {
			require.ErrorIs(t, err, ErrWorkspaceUnavailable)
			require.Equal(t, 1, calls)
		} else {
			require.NoError(t, err)
			require.Zero(t, calls)
		}
	}

	// Partial deletion commits when at least one project file remains.
	// Emptying the entire project must still fail closed and keep the prior revision.
	ctx3 := actor.ctx
	grant3, _ := types.IMSandboxGrantFromContext(ctx3)
	grant3.AllowShell, grant3.AllowProject = true, true
	grant3.TurnBarrier = types.NewIMSandboxTurnBarrier()
	ctx3 = types.WithIMSandboxGrant(ctx3, grant3)
	identity3, _ := types.IMWorkspaceIdentityFromContext(ctx3)
	identity3.Project = true
	ctx3 = types.WithIMWorkspaceIdentity(ctx3, identity3)
	ctx3 = types.WithSandboxTenantID(ctx3, 7)
	ctx3 = types.WithIMSandboxPolicy(ctx3, strings.Repeat("a", 64))
	validated3, err := validateIMSandboxPin(ctx3, pinner, actor.session, false)
	require.NoError(t, err)
	ctx3, err = validated3.withBaseline(ctx3)
	require.NoError(t, err)
	ctx3, err = prepareIMSandboxBinding(ctx3, pinner, resolver, actor.session)
	require.NoError(t, err)
	ctx3 = withIMSandboxFreshTurn(ctx3, true)
	third, err := manager.Begin(ctx3, IMProjectTurnStart{
		TurnID: "turn-3", LeaseID: "lease-3", Fence: projectDockerFence,
	})
	require.NoError(t, err)
	ctx3 = third.Apply(ctx3)
	guard3, _, _, err := manager.guard(ctx3)
	require.NoError(t, err)
	restored, err := guard3.ReadWorkingProjectFile(ctx3, actor.session, "/workspace/project/report.md", 64)
	require.NoError(t, err)
	require.Equal(t, "second", string(restored))
	result, err = guard3.ExecShellCommand(
		ctx3, actor.session, "ln -s report.md /workspace/project/link.md", "/workspace", 30*time.Second, nil,
	)
	require.NoError(t, err)
	require.True(t, result.IsSuccess(), result.Stderr)
	toolCtx := tools.WithToolExecContext(ctx3, &tools.ToolExecContext{SessionID: actor.session})
	write, err = tools.NewWriteSandboxFileTool(guard3, 0).Execute(toolCtx,
		[]byte(`{"path":"/workspace/project/link.md","content":"unsafe"}`))
	require.NoError(t, err)
	require.False(t, write.Success)
	edit, err = tools.NewEditSandboxFileTool(guard3).Execute(toolCtx,
		[]byte(`{"path":"/workspace/project/link.md","edits":[{"old_string":"second","new_string":"unsafe"}]}`))
	require.NoError(t, err)
	require.False(t, edit.Success)
	result, err = guard3.ExecShellCommand(
		ctx3, actor.session, "rm -- /workspace/project/link.md /workspace/project/note.txt",
		"/workspace", 30*time.Second, nil,
	)
	require.NoError(t, err)
	require.True(t, result.IsSuccess(), result.Stderr)
	manifest3, changed3, err := third.Finish(ctx3)
	require.NoError(t, err)
	require.True(t, changed3)
	require.NotEqual(t, manifest2.RevisionID, manifest3.RevisionID)
	require.Len(t, manifest3.Files, 1)
	require.Equal(t, "report.md", manifest3.Files[0].Path)
	head, err = store.Read(ctx3, scope, "")
	require.NoError(t, err)
	require.Equal(t, manifest3.RevisionID, head.RevisionID)

	ctx4 := actor.ctx
	grant4, _ := types.IMSandboxGrantFromContext(ctx4)
	grant4.AllowShell, grant4.AllowProject = true, true
	grant4.TurnBarrier = types.NewIMSandboxTurnBarrier()
	ctx4 = types.WithIMSandboxGrant(ctx4, grant4)
	identity4, _ := types.IMWorkspaceIdentityFromContext(ctx4)
	identity4.Project = true
	ctx4 = types.WithIMWorkspaceIdentity(ctx4, identity4)
	ctx4 = types.WithSandboxTenantID(ctx4, 7)
	ctx4 = types.WithIMSandboxPolicy(ctx4, strings.Repeat("a", 64))
	validated4, err := validateIMSandboxPin(ctx4, pinner, actor.session, false)
	require.NoError(t, err)
	ctx4, err = validated4.withBaseline(ctx4)
	require.NoError(t, err)
	ctx4, err = prepareIMSandboxBinding(ctx4, pinner, resolver, actor.session)
	require.NoError(t, err)
	ctx4 = withIMSandboxFreshTurn(ctx4, true)
	fourth, err := manager.Begin(ctx4, IMProjectTurnStart{
		TurnID: "turn-4", LeaseID: "lease-4", Fence: projectDockerFence,
	})
	require.NoError(t, err)
	ctx4 = fourth.Apply(ctx4)
	guard4, _, _, err := manager.guard(ctx4)
	require.NoError(t, err)
	result, err = guard4.ExecShellCommand(
		ctx4, actor.session, "rm -- /workspace/project/report.md", "/workspace", 30*time.Second, nil,
	)
	require.NoError(t, err)
	require.True(t, result.IsSuccess(), result.Stderr)
	_, _, err = fourth.Finish(ctx4)
	require.Error(t, err)
	head, err = store.Read(ctx4, scope, "")
	require.NoError(t, err)
	require.Equal(t, manifest3.RevisionID, head.RevisionID)
}
