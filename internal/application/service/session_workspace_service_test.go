package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/application/repository"
	filesvc "github.com/Tencent/WeKnora/internal/application/service/file"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/skills/skillruntime"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/logger"
)

func TestSessionWorkspaceWebVersionsCAS(t *testing.T) {
	db, ctx, fs, _ := workspaceAccessFixture(t)
	s, scope, err := OpenSessionWorkspace(ctx, db, fs, nil)
	require.NoError(t, err)
	require.Equal(t, "web", scope.Channel)
	_, again, err := OpenSessionWorkspace(ctx, db, fs, nil)
	require.NoError(t, err)
	require.Equal(t, scope, again)
	const rel = "dir/a.txt"
	req := SessionWorkspaceWriteRequest{RelPath: rel, Data: []byte("one"), CreateOnly: true}
	v1, err := s.WriteFile(ctx, scope, req)
	require.NoError(t, err)
	require.Equal(t, digestOf("one"), v1.SHA256)
	_, err = s.WriteFile(ctx, scope, req)
	require.ErrorIs(t, err, sandbox.ErrSandboxFileConflict)
	for _, p := range []string{"dir/A.txt", "DIR/b", "dir", "dir/a.txt/b", "../unsafe", "/workspace/project/absolute"} {
		_, err = s.WriteFile(ctx, scope, SessionWorkspaceWriteRequest{RelPath: p})
		require.Error(t, err, p)
	}
	_, err = s.WriteFile(ctx, scope, SessionWorkspaceWriteRequest{RelPath: "missing", ExpectedSHA256: v1.SHA256})
	require.ErrorIs(t, err, sandbox.ErrSandboxFileConflict)
	_, err = s.WriteFile(ctx, scope, SessionWorkspaceWriteRequest{RelPath: "z.md", Data: []byte("sibling")})
	require.NoError(t, err)
	req.CreateOnly = false
	req.ExpectedSHA256 = v1.SHA256
	req.Data = []byte("two")
	v2, err := s.WriteFile(ctx, scope, req)
	require.NoError(t, err)
	_, err = s.WriteFile(ctx, scope, req)
	require.ErrorIs(t, err, sandbox.ErrSandboxFileConflict)
	require.ErrorContains(t, err, v2.SHA256)
	versions, err := s.ListVersions(ctx, scope, rel)
	require.NoError(t, err)
	require.Equal(t, []SessionWorkspaceWriteResult{v1, v2}, versions)
	files, err := s.ListFiles(ctx, scope, projectRoot)
	require.NoError(t, err)
	require.Len(t, files, 2)
	require.Equal(t, sandbox.RemoteEntryDir, files[0].Type)
	require.Equal(t, projectRoot+"/z.md", files[1].Path)
	info, sha, revision, err := s.StatFile(ctx, scope, rel)
	require.NoError(t, err)
	require.EqualValues(t, 3, info.Size)
	require.Equal(t, v2.RevisionID, revision)
	require.Equal(t, v2.SHA256, sha)
	old, err := s.ReadVersion(ctx, scope, rel, v1.RevisionID)
	require.NoError(t, err)
	require.Equal(t, "one", string(old.Data))
	_, err = s.ReadFile(ctx, scope, rel, 2)
	require.Error(t, err)
	current, err := s.ReadFile(ctx, scope, rel, 3)
	require.NoError(t, err)
	require.Equal(t, "two", string(current.Data))
	require.NoError(t, s.store.Retire(ctx, scope, v1.RevisionID))
	_, err = s.ReadVersion(ctx, scope, rel, v1.RevisionID)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	forged := scope
	forged.ProjectID = "other"
	_, err = s.ListFiles(ctx, forged, projectRoot)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = s.WriteFile(cancelled, scope, req)
	require.Error(t, err)
	require.NoError(t, db.Model(&types.Session{}).Where("id=?", scope.SessionID).UpdateColumn("user_id", "someone-else").Error)
	_, err = s.ListFiles(ctx, scope, projectRoot)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
}

func TestSessionWorkspaceSourceDeps(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	actor := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	ctx := actor.ctx

	require.NoError(t, f.db.Create(&types.KnowledgeBase{ID: "kb", TenantID: 7, Name: "sample"}).Error)
	require.NoError(t, f.db.Create(&types.Knowledge{ID: "doc", TenantID: 7, KnowledgeBaseID: "kb", EnableStatus: "enabled", Type: "file"}).Error)
	s, scope, err := OpenSessionWorkspace(ctx, f.db, f.files, nil)
	require.NoError(t, err)
	const rel = "note.md"
	req := SessionWorkspaceWriteRequest{RelPath: rel, Data: []byte("one"), SourceDeps: &types.WorkspaceSourceDeps{DocIDs: []string{"doc", "doc"}}}
	v1, err := s.WriteFile(ctx, scope, req)
	require.NoError(t, err)
	req.Data = []byte("two")
	req.SourceDeps = &types.WorkspaceSourceDeps{KBIDs: []string{"kb"}}
	_, err = s.WriteFile(ctx, scope, req)
	require.NoError(t, err)
	m, err := s.store.Head(ctx, scope)
	require.NoError(t, err)
	require.Equal(t, &types.WorkspaceSourceDeps{KBIDs: []string{"kb"}, DocIDs: []string{"doc"}}, m.Files[0].SourceDeps)
	file := m.Files[0]
	file.SourceDeps = nil
	legacy := WorkspaceVersionID(file)
	file.SourceDeps = &types.WorkspaceSourceDeps{}
	require.Equal(t, legacy, WorkspaceVersionID(file))
	for _, ids := range [][]string{{"b", "a"}, {"a", "a"}, {" a"}, {""}, make([]string, 4097)} {
		file.SourceDeps = &types.WorkspaceSourceDeps{KBIDs: ids}
		file.VersionID = WorkspaceVersionID(file)
		bad := m.WorkspaceCommit
		bad.Files = []WorkspaceFile{file}
		require.ErrorIs(t, validateWorkspaceCommit(scope, bad), ErrWorkspaceManifest)
	}
	denied := func(call context.Context) {
		_, err := s.ReadFile(call, scope, rel, 32)
		require.ErrorIs(t, err, ErrWorkspaceUnavailable)
		_, err = s.ReadVersion(call, scope, rel, v1.RevisionID)
		require.ErrorIs(t, err, ErrWorkspaceUnavailable)
		_, err = s.ListFiles(call, scope, projectRoot)
		require.ErrorIs(t, err, ErrWorkspaceUnavailable)
		_, err = s.ListVersions(call, scope, rel)
		require.ErrorIs(t, err, ErrWorkspaceUnavailable)
		_, err = s.WriteFile(call, scope, req)
		require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	}
	denied(types.WithIMKnowledgeScope(ctx, []string{"other"}))
	var doc types.Knowledge
	require.NoError(t, f.db.Take(&doc, "id=?", "doc").Error)
	now := time.Now().UTC()
	approval := types.KnowledgeLifecycle{
		Revision: 1, State: "approved", Owner: "owner", Product: "product", SourceRef: "ref", Version: "v1",
		SubmittedBy: "author", ReviewedBy: "reviewer", ReviewedAt: now.Add(-time.Hour), ValidFrom: now.Add(-time.Hour), ValidUntil: now.Add(time.Hour), Fingerprint: types.KnowledgeFingerprint(&doc),
	}
	setLifecycle := func(l types.KnowledgeLifecycle) {
		raw, err := json.Marshal(l)
		require.NoError(t, err)
		require.NoError(t, f.db.Exec("UPDATE knowledges SET octo_lifecycle=? WHERE id='doc'", string(raw)).Error)
	}
	setLifecycle(approval)
	_, err = s.ReadVersion(ctx, scope, rel, v1.RevisionID)
	require.NoError(t, err)
	expired := approval
	expired.ValidUntil = now.Add(-time.Minute)
	setLifecycle(expired)
	denied(ctx)
	approval.Fingerprint = digestOf("obsolete")
	setLifecycle(approval)
	denied(ctx)
	manual, err := types.NewManualKnowledgeMetadata("draft", types.ManualKnowledgeStatusDraft, 1).ToJSON()
	require.NoError(t, err)
	require.NoError(t, f.db.Exec("UPDATE knowledges SET type=?,metadata=?,octo_lifecycle=NULL WHERE id='doc'", types.KnowledgeTypeManual, manual).Error)
	denied(ctx)
	require.NoError(t, f.db.Exec("UPDATE knowledges SET type='file',metadata=NULL WHERE id='doc'").Error)
	for _, set := range []string{`octo_lifecycle='{"state":"pending"}' `, "parse_status='deleting'", "parse_status='cancelled'", "enable_status='disabled'", "octo_lifecycle='draft'", "deleted_at=CURRENT_TIMESTAMP", "tenant_id=8", "knowledge_base_id='missing'"} {
		require.NoError(t, f.db.Exec("UPDATE knowledges SET "+set+" WHERE id='doc'").Error)
		denied(ctx)
		require.NoError(t, f.db.Exec("UPDATE knowledges SET parse_status='completed',enable_status='enabled',octo_lifecycle=NULL,deleted_at=NULL,tenant_id=7,knowledge_base_id='kb' WHERE id='doc'").Error)
	}
	require.NoError(t, f.db.Delete(&types.KnowledgeBase{}, "id=?", "kb").Error)
	denied(ctx)
}

func TestSessionWorkspaceNamedLocal(t *testing.T) {
	f, in, resolver := namedProjectFixture(t)
	actor := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true, ConnectionID: in.ChannelID})
	ctx := actor.ctx
	require.NoError(t, NewSessionSandboxPinner(f.db).recordOwner(ctx, actor.session, 7))
	s, scope, err := OpenSessionWorkspace(ctx, f.db, f.files, resolver)
	require.NoError(t, err)
	_, err = s.WriteFile(ctx, scope, SessionWorkspaceWriteRequest{RelPath: "doc", Data: []byte("local")})
	require.NoError(t, err)
	for _, id := range []string{"backend-b", "named-s3", "disabled", "other-tenant"} {
		setProjectDefault(t, f, id)
		_, err = s.ReadFile(ctx, scope, "doc", 10)
		require.ErrorIs(t, err, ErrWorkspaceUnavailable, id)
		_, _, err = OpenSessionWorkspace(ctx, f.db, f.files, resolver)
		require.Error(t, err, id)
	}
	setProjectDefault(t, f, "backend-a")
	out, err := s.ReadFile(ctx, scope, "doc", 10)
	require.NoError(t, err)
	require.Equal(t, "local", string(out.Data))
	require.NoError(t, f.db.Model(&imWorkspaceMapping{}).Where("id=?", actor.mapping).UpdateColumn("status", "inactive").Error)
	_, err = s.ListFiles(ctx, scope, projectRoot)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
}

func TestSessionWorkspaceZeroDocker(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	actor := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	parent := withIMSandboxFreshTurn(actor.ctx, true)
	ctx, turn, b, _ := openContinuityTurn(parent, t, f, 1, "report.md")
	b.ensureFn = func(context.Context, string, bool) (string, error) {
		t.Error("unexpected Docker lookup")
		return "", ErrWorkspaceUnavailable
	}
	reader := imProjectToolReader{turn.guard}
	write, err := tools.NewWriteSandboxFileTool(turn.guard, 0).Execute(ctx, []byte(`{"path":"project/report.md","content":"one"}`))
	require.NoError(t, err)
	require.True(t, write.Success, write.Error)
	read, err := tools.NewReadFileTool(reader).Execute(ctx, []byte(`{"path":"project/report.md"}`))
	require.NoError(t, err)
	require.True(t, read.Success, read.Error)
	require.Equal(t, digestOf("one"), read.Data["sha256"])
	edit, err := tools.NewEditSandboxFileTool(turn.guard).Execute(ctx, []byte(`{"path":"project/report.md","expected_sha256":"`+digestOf("one")+`","edits":[{"old_string":"one","new_string":"two"}]}`))
	require.NoError(t, err)
	require.True(t, edit.Success, edit.Error)
	for dir, want := range map[string]string{"/workspace": "report.md", projectRoot: "report.md"} {
		result, err := tools.NewListSandboxFilesTool(reader).Execute(ctx, []byte(fmt.Sprintf(`{"path":%q}`, dir)))
		require.NoError(t, err)
		require.True(t, result.Success, result.Error)
		require.Contains(t, result.Output, want)
	}
	require.Error(t, turn.MirrorOutput(ctx, "report.md", []byte("overwritten")))
	require.NoError(t, turn.MirrorOutput(ctx, "copy.md", []byte("copy")))
	require.Error(t, turn.MirrorOutput(ctx, "COPY.md", []byte("collision")))
	require.Empty(t, turn.HeadRevision())
	require.Nil(t, turn.committedReceipt())
	assertNoProjectRevision(t, f)
	m, changed, err := turn.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	latest := turn.HeadRevision()
	require.Equal(t, latest, m.RevisionID)
	require.Equal(t, turn.turn.request.OperationID, m.OperationID)
	require.Equal(t, turn.turn.request.TurnID, m.TurnID)
	require.Len(t, m.Files, 2)
	require.EqualValues(t, 1, m.Sequence)
	require.Zero(t, b.starts.Load())
	require.Zero(t, b.stops.Load())
	require.NoError(t, turn.VerifyDelivery(ctx, latest))
	receipt, executed, err := turn.store.CommittedTurn(ctx, turn.scope, turn.turn.request.OperationID, m.TurnID)
	require.NoError(t, err)
	require.True(t, executed)
	require.Equal(t, latest, receipt.RevisionID)
	require.Error(t, turn.guard.WriteWorkingProjectFile(ctx, actor.session, projectRoot+"/late.md", nil, ""))
	ctx, next, b, calls := openContinuityTurn(parent, t, f, 2, "report.md")
	require.Zero(t, *calls)
	read, err = tools.NewReadFileTool(imProjectToolReader{next.guard}).Execute(ctx, []byte(`{"path":"project/report.md"}`))
	require.NoError(t, err)
	require.True(t, read.Success, read.Error)
	require.Equal(t, digestOf("two"), read.Data["sha256"])
	_, changed, err = next.Finish(WithIMProjectSourceEvidence(ctx, IMProjectSourceEvidence{RequireSourceRevalidation: true}))
	require.NoError(t, err)
	require.False(t, changed)
	require.True(t, next.UnchangedProvenance().Valid())
	require.Zero(t, b.starts.Load())
}

type sessionShellBackend struct{ *projectTurnTestContainer }

func (b *sessionShellBackend) ExecIMShell(_ context.Context, _, _, _, _ string, _ time.Duration, _ map[string]string) (*sandbox.ExecuteResult, error) {
	if b.body != "second" {
		return nil, fmt.Errorf("expected latest file, got %q", b.body)
	}
	b.body = "shell"
	return &sandbox.ExecuteResult{ExitCode: 0}, nil
}

func TestSessionWorkspaceHybrid(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	actor := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	g, _ := types.IMSandboxGrantFromContext(actor.ctx)
	g.AllowShell = true
	parent := withIMSandboxFreshTurn(types.WithIMSandboxGrant(actor.ctx, g), true)
	ctx, turn, b, calls := openContinuityTurn(parent, t, f, 1, "report.md")
	turn.guard.backend = &sessionShellBackend{b}
	file := projectRoot + "/report.md"
	require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, actor.session, file, []byte("first"), ""))
	require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, actor.session, file, []byte("second"), digestOf("first")))
	require.Zero(t, b.starts.Load())
	_, err := turn.guard.ExecShellCommand(ctx, actor.session, "example", "/workspace", time.Second, nil)
	require.NoError(t, err)
	require.Equal(t, 1, *calls)
	data, err := turn.guard.ReadWorkingProjectFile(ctx, actor.session, file, 32)
	require.NoError(t, err)
	require.Equal(t, "shell", string(data))
	require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, actor.session, file, []byte("final"), digestOf("shell")))
	m, changed, err := turn.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	require.EqualValues(t, 1, m.Sequence)
	require.Equal(t, digestOf("final"), m.Files[0].SHA256)
	require.EqualValues(t, 1, b.starts.Load())
	require.EqualValues(t, 1, b.stops.Load())
	require.Empty(t, b.body)
}

func TestCollaborationWorkspaceConcurrentCAS(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	actor := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	parent, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(actor.ctx, true), t, f, 1, "report.md")
	require.NoError(t, turn.guard.WriteWorkingProjectFile(parent, actor.session, projectRoot+"/report.md", []byte("start"), ""))
	scope := collaboration.Scope{TenantID: 7, SessionID: actor.session}
	grant, snapshot := admittedWorkerSandbox(parent, &types.ChannelCollaboration{Reauthorize: workingFence}, scope)
	require.NotNil(t, grant)
	require.False(t, grant.AllowFileDelivery)
	principal, _ := types.PrincipalFromContext(parent)
	ch := &channelCollaborationTurn{parentSandboxGrant: grant, parentSandboxCtx: snapshot, principal: principal, live: context.Background()}
	results := make(chan string, 2)
	start := make(chan struct{})
	for _, name := range []string{"alpha", "beta"} {
		binding := &collaboration.Binding{Scope: scope, Child: &collaboration.Work{Scope: scope, Member: collaboration.Member{SessionID: name}}}
		worker, cancel := ch.workerContext(context.Background(), binding, []string{"kb"})
		t.Cleanup(cancel)
		worker = types.WithoutIMSandboxExecution(worker)
		call, err := ch.sandboxCall(worker)
		require.NoError(t, err)
		require.Same(t, turn.direct, sessionFiles(call))
		agents := &agentService{}
		setup := &agentSetupSandbox{service: agents, session: actor.session, tenant: 7, config: grant.ConfigID, im: true, manager: turn.guard}
		registry := tools.NewToolRegistry()
		member := channelWorkerGrant{tools: []string{tools.ToolWriteSandboxFile, tools.ToolEditSandboxFile}}
		registerChannelSandbox(call, agents, setup, ch, member, registry, &types.AgentConfig{SandboxConfigID: grant.ConfigID})
		toolName := tools.ToolWriteSandboxFile
		args := fmt.Sprintf(`{"path":"project/report.md","expected_sha256":%q,"content":%q}`, digestOf("start"), name)
		if name == "beta" {
			toolName = tools.ToolEditSandboxFile
			args = fmt.Sprintf(`{"path":"project/report.md","expected_sha256":%q,"edits":[{"old_string":"start","new_string":"beta"}]}`, digestOf("start"))
		}
		tool, err := registry.GetTool(toolName)
		require.NoError(t, err)
		go func() {
			<-start
			out, err := tool.Execute(worker, json.RawMessage(args))
			if err != nil || out == nil || len(out.OutputFiles) != 0 {
				results <- fmt.Sprint("failed: ", err)
				return
			}
			if out.Success {
				results <- name
				return
			}
			results <- out.Error
		}()
	}
	close(start)
	a, c := <-results, <-results
	if len(c) < len(a) {
		a, c = c, a
	}
	require.True(t, a == "alpha" || a == "beta", a+" / "+c)
	require.True(t, strings.Contains(c, digestOf(a)), c)
	m, changed, err := turn.Finish(parent)
	require.NoError(t, err)
	require.True(t, changed)
	require.EqualValues(t, 1, m.Sequence)
	require.Equal(t, digestOf(a), m.Files[0].SHA256)
	require.Zero(t, b.starts.Load())
}

func TestSessionWorkspaceMirrorDelivery(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	a.identity.Delivery = true
	parent := withIMSandboxFreshTurn(types.WithIMWorkspaceIdentity(a.ctx, a.identity), true)
	require.NoError(t, f.db.AutoMigrate(&types.MessageArtifactRecord{}))
	_, err := f.policy.WorkspacePolicySettings(workspacePolicyCtx(7, types.TenantRoleAdmin), 7, "", policyPatch(1, `{"enabled":true,"im":true,"file_bytes":512,"session_bytes":600}`))
	require.NoError(t, err)
	catalog := NewResourceCatalog(repository.NewResourceRepository(f.db))
	var download string
	for i, body := range []string{"one", "two"} {
		ctx, turn, b, _ := openContinuityTurn(parent, t, f, i+1, "report.md")
		require.Error(t, turn.MirrorOutput(ctx, "large.txt", make([]byte, 513)))
		require.NoError(t, turn.MirrorOutput(ctx, "report.md", []byte(body)))
		m, changed, err := turn.Finish(ctx)
		require.NoError(t, err)
		require.True(t, changed)
		require.Zero(t, b.starts.Load())
		require.Zero(t, b.projectCalls.Load())
		ref, err := f.files.SaveBytes(ctx, []byte(body), 7, fmt.Sprintf("report-%d.md", i), false)
		require.NoError(t, err)
		require.NotEqual(t, m.Files[0].Resource, ref)
		require.NoError(t, catalog.Bind(ctx, ref, types.ResourceOwnerMessage, m.TurnID, types.ResourceRelationArtifact))
		artifact := types.MessageArtifact{FileName: "report.md", URL: ref, ContentHash: digestOf(body), FileSize: int64(len(body))}
		rows := types.NewMessageArtifactRecords(a.session, m.TurnID, types.MessageArtifacts{artifact})
		require.NoError(t, f.db.Create(&rows).Error)
		require.NoError(t, turn.BindMirroredDelivery(ctx, m.RevisionID, m.TurnID, 0, artifact))
		require.NoError(t, turn.VerifyDelivery(ctx, m.RevisionID))
		if i == 0 {
			download = ref
		}
	}
	reader, err := f.files.GetFile(parent, download)
	require.NoError(t, err)
	data, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.NoError(t, reader.Close())
	require.Equal(t, "one", string(data))
	ctx, turn, b, _ := openContinuityTurn(parent, t, f, 3, "report.md")
	obj := namedProjectResource(t, f, turn.base.Files[0].Resource)
	target := filepath.Join(f.root, filepath.FromSlash(strings.TrimPrefix(obj.PhysicalPath, "local://")))
	require.NoError(t, os.WriteFile(target, []byte("bad"), 0o600))
	_, err = turn.direct.service.ReadFile(ctx, turn.scope, "report.md", 8)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	require.Error(t, turn.MirrorOutput(ctx, "report.md", []byte("copy")))
	require.NoError(t, os.WriteFile(target, []byte("two!"), 0o600))
	_, err = turn.direct.service.ReadFile(ctx, turn.scope, "report.md", 8)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	require.Zero(t, b.starts.Load())
	require.NoError(t, turn.Abort(ctx))
}

func TestSessionWorkspaceLateSources(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	ctx, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(f.ctx, true), t, f.imWorkspaceTestFixture, 1, "report.md")
	require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, turn.scope.SessionID, projectRoot+"/report.md", []byte("summary"), ""))
	assertNoProjectRevision(t, f.imWorkspaceTestFixture)
	ctx = WithIMProjectSourceEvidence(ctx, IMProjectSourceEvidence{RequireSourceRevalidation: true, ResumeSources: f.sources[1:2], ValidateResumeSources: func(context.Context, []types.ResumeSource) error { return nil }})
	m, changed, err := turn.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	require.Len(t, m.Files[0].SourceRefs, 1)
	require.Equal(t, "doc-1", m.Files[0].SourceRefs[0].KnowledgeID)
	require.NoError(t, turn.VerifyDelivery(ctx, m.RevisionID))
	require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id=?", "doc-1").UpdateColumn("enable_status", "disabled").Error)
	require.ErrorIs(t, turn.VerifyDelivery(ctx, m.RevisionID), ErrWorkspaceUnavailable)
	require.EqualValues(t, 1, m.Sequence)
	_, err = turn.store.Head(ctx, turn.scope)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	_, err = turn.direct.service.ReadVersion(ctx, turn.scope, "report.md", m.RevisionID)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	require.Zero(t, b.starts.Load())
}

func TestSessionWorkspaceRevokedOrLostLease(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	ctx, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(a.ctx, true), t, f, 1, "report.md")
	f.live = false
	require.Error(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, projectRoot+"/report.md", []byte("denied"), ""))
	f.live = true
	require.NoError(t, turn.turn.write.query(f.db).UpdateColumn("lease_id", "replaced").Error)
	require.Error(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, projectRoot+"/report.md", []byte("late"), ""))
	_, changed, err := turn.Finish(ctx)
	require.Error(t, err)
	require.False(t, changed)
	require.Zero(t, b.starts.Load())
	var n int64
	require.NoError(t, f.db.Model(&workspaceRevision{}).Count(&n).Error)
	require.Zero(t, n)
}

func TestSessionWorkspaceFailedHydration(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	g, _ := types.IMSandboxGrantFromContext(a.ctx)
	g.AllowShell = true
	ctx, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(types.WithIMSandboxGrant(a.ctx, g), true), t, f, 1, "report.md")
	require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, projectRoot+"/report.md", []byte("saved"), ""))
	b.restoreFn = func(context.Context, string, string, string, string, int64, io.Reader) error {
		return sandbox.ErrIMProjectInvalid
	}
	_, err := turn.guard.ExecShellCommand(ctx, a.session, "example", "/workspace", time.Second, nil)
	require.Error(t, err)
	require.Zero(t, b.calls.Load())
	require.EqualValues(t, 1, b.starts.Load())
	require.Error(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, projectRoot+"/report.md", []byte("late"), ""))
	require.NoError(t, turn.Abort(ctx))
	m, err := turn.store.Head(ctx, turn.scope)
	require.NoError(t, err)
	require.Nil(t, m)
	assertNoProjectRevision(t, f)
}

func assertNoProjectRevision(t *testing.T, f *imWorkspaceTestFixture) {
	t.Helper()
	for _, row := range []any{&workspaceRevision{}, &workspaceClaim{}} {
		var count int64
		require.NoError(t, f.db.Model(row).Count(&count).Error)
		require.Zero(t, count)
	}
}

func TestSessionWorkspaceAbortCancelNoRevision(t *testing.T) {
	for _, mode := range []string{"abort", "cancel", "source-revoked"} {
		t.Run(mode, func(t *testing.T) {
			f := newIMWorkspaceTestFixture(t)
			a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
			ctx, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(a.ctx, true), t, f, 1, "report.md")
			file := projectRoot + "/report.md"
			require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, file, []byte("a"), ""))
			require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, file, []byte("b"), digestOf("a")))
			require.NoError(t, turn.MirrorOutput(ctx, "copy.md", []byte("mirror")))
			assertNoProjectRevision(t, f)
			if mode == "abort" {
				require.NoError(t, turn.Abort(ctx))
			} else {
				if mode == "cancel" {
					cancelled, cancel := context.WithCancel(ctx)
					cancel()
					ctx = cancelled
				} else {
					ctx = WithIMProjectSourceEvidence(ctx, IMProjectSourceEvidence{ResumeSources: []types.ResumeSource{{Kind: types.ResumeSourceKindDocument}}, ValidateResumeSources: func(context.Context, []types.ResumeSource) error { return ErrWorkspaceUnavailable }})
				}
				m, changed, err := turn.Finish(ctx)
				require.Error(t, err)
				require.False(t, changed)
				require.Nil(t, m)
			}
			assertNoProjectRevision(t, f)
			require.Zero(t, b.starts.Load())
		})
	}
}

func TestSessionWorkspaceWebLiveKBSelection(t *testing.T) {
	for _, deps := range []*types.WorkspaceSourceDeps{{KBIDs: []string{"kb"}}, {DocIDs: []string{"doc"}}} {
		db, ctx, fs, _ := workspaceAccessFixture(t)
		require.NoError(t, db.AutoMigrate(&types.KnowledgeBase{}, &types.Knowledge{}))
		require.NoError(t, db.Create(&types.KnowledgeBase{ID: "kb", TenantID: 7, Name: "sample"}).Error)
		require.NoError(t, db.Create(&types.Knowledge{ID: "doc", TenantID: 7, Type: "file", EnableStatus: "enabled", KnowledgeBaseID: "kb"}).Error)
		s, scope, err := OpenSessionWorkspace(ctx, db, fs, nil)
		require.NoError(t, err)
		v, err := s.WriteFile(ctx, scope, SessionWorkspaceWriteRequest{RelPath: "file", Data: []byte("hello"), SourceDeps: deps})
		require.NoError(t, err)
		_, err = s.ReadFile(ctx, scope, "file", 10)
		require.NoError(t, err)
		var agent types.CustomAgent
		require.NoError(t, db.Take(&agent, "id=?", scope.AgentID).Error)
		agent.Config.KnowledgeBases = []string{"other"}
		require.NoError(t, db.Model(&agent).UpdateColumn("config", agent.Config).Error)
		_, err = s.ReadFile(ctx, scope, "file", 10)
		require.ErrorIs(t, err, ErrWorkspaceUnavailable)
		_, err = s.ReadVersion(ctx, scope, "file", v.RevisionID)
		require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	}
}

func TestSessionWorkspaceStandaloneSeal(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	s, scope, err := OpenSessionWorkspace(a.ctx, f.db, f.files, nil)
	require.NoError(t, err)
	g, _ := types.IMSandboxGrantFromContext(a.ctx)
	_, done, err := g.TurnBarrier.BeginProjectWrite()
	require.NoError(t, err)
	drain := make(chan error, 1)
	go func() { drain <- g.TurnBarrier.SealProjectWrites(a.ctx) }()
	require.Eventually(t, func() bool { return !g.TurnBarrier.ProjectWritesOpen() }, time.Second, time.Millisecond)
	_, err = s.WriteFile(a.ctx, scope, SessionWorkspaceWriteRequest{RelPath: "during"})
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	done()
	require.ErrorIs(t, <-drain, types.ErrIMSandboxProjectUnbound)
	_, err = s.WriteFile(a.ctx, scope, SessionWorkspaceWriteRequest{RelPath: "after"})
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	assertNoProjectRevision(t, f)
}

type sessionObjectResolver struct {
	interfaces.StorageBackendResolver
}

func (sessionObjectResolver) ResolveFileService(context.Context, *types.Tenant, string, string, string) (interfaces.FileService, string, error) {
	return nil, "s3", ErrWorkspaceUnavailable
}

func TestSessionWorkspaceNonProjectResend(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	m := &IMProjectTurnManager{db: f.db, storageResolver: sessionObjectResolver{}}
	require.NoError(t, m.VerifyOutputRevision(a.ctx, "", "original", false, false))
	_, _, err := OpenSessionWorkspace(a.ctx, f.db, f.files, m.storageResolver)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
}

func TestSessionWorkspaceTreeLimits(t *testing.T) {
	head := &WorkspaceManifest{}
	for i := range 500 {
		head.Files = append(head.Files, WorkspaceFile{Path: fmt.Sprintf("d%d/a", i)})
	}
	require.NoError(t, validateProjectCapacity(head.Files))
	_, err := validateProjectWrite(head, SessionWorkspaceWriteRequest{RelPath: "other"})
	require.ErrorIs(t, err, sandbox.ErrIMProjectCapacity)
	head.Files = nil
	for i := range 100 {
		head.Files = append(head.Files, WorkspaceFile{Path: fmt.Sprintf("%d-%s", i, strings.Repeat("文", 80))})
	}
	require.NoError(t, validateProjectCapacity(head.Files))
	for i := range 100 {
		head.Files = append(head.Files, WorkspaceFile{Path: fmt.Sprintf("%d-%s", i, strings.Repeat("😀", 60))})
	}
	_, err = validateProjectWrite(head, SessionWorkspaceWriteRequest{RelPath: "extra"})
	require.ErrorIs(t, err, sandbox.ErrIMProjectCapacity)
}

func TestSessionWorkspaceSubagentConcurrentFirstStart(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	g, _ := types.IMSandboxGrantFromContext(a.ctx)
	g.AllowShell = true
	type shellKey struct{}
	started := make(chan struct{})
	var once sync.Once
	ctx := WithIMProjectSourceCheck(types.WithIMSandboxGrant(a.ctx, g), func(call context.Context) error {
		if call.Value(shellKey{}) != nil {
			once.Do(func() { close(started) })
		}
		return nil
	})
	parent, turn, b, calls := openContinuityTurn(withIMSandboxFreshTurn(ctx, true), t, f, 1, "report.md")
	turn.guard.backend = &sessionShellBackend{b}
	grant, snapshot := admittedWorkerSandbox(parent, &types.ChannelCollaboration{Reauthorize: workingFence}, collaboration.Scope{SessionID: a.session, TenantID: 7})
	require.NotNil(t, grant)
	require.False(t, grant.AllowFileDelivery)
	worker := types.WithSharedSandboxSessionID(types.WithIMSandboxGrant(parent, *grant), a.session)
	worker = carryWorkerSandbox(worker, snapshot)
	entered, release := make(chan struct{}), make(chan struct{})
	var gate sync.Once
	turn.turn.fence = func(call context.Context) error {
		if types.SharedSandboxSessionIDFromContext(call) != "" {
			gate.Do(func() { close(entered); <-release })
		}
		return call.Err()
	}
	written := make(chan error, 1)
	go func() {
		out, err := tools.NewWriteSandboxFileTool(turn.guard, 0).Execute(worker, []byte(`{"path":"project/report.md","content":"second"}`))
		if err == nil && !out.Success {
			err = fmt.Errorf("worker: %s", out.Error)
		}
		written <- err
	}()
	select {
	case <-entered:
	case err := <-written:
		t.Fatalf("writer exited early: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("writer never entered")
	}
	shell := make(chan error, 1)
	go func() {
		_, err := turn.guard.ExecShellCommand(context.WithValue(parent, shellKey{}, true), a.session, "example", "/workspace", time.Second, nil)
		shell <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("shell never entered")
	}
	close(release)
	require.NoError(t, <-written)
	require.NoError(t, <-shell)
	require.EqualValues(t, 1, b.starts.Load())
	require.Equal(t, 1, *calls)
	m, changed, err := turn.Finish(parent)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, digestOf("shell"), m.Files[0].SHA256)
}

func TestSessionWorkspaceHybridMirrorLateProvenance(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	g, _ := types.IMSandboxGrantFromContext(f.ctx)
	g.AllowShell = true
	parent := withIMSandboxFreshTurn(types.WithIMSandboxGrant(f.ctx, g), true)
	ctx, turn, b, _ := openContinuityTurn(parent, t, f.imWorkspaceTestFixture, 1, "report.md")
	turn.guard.backend = &sessionShellBackend{b}
	file := projectRoot + "/report.md"
	require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, g.SessionID, file, []byte("second"), ""))
	assertNoProjectRevision(t, f.imWorkspaceTestFixture)
	_, err := turn.guard.ExecShellCommand(ctx, g.SessionID, "example", "/workspace", time.Second, nil)
	require.NoError(t, err)
	require.Equal(t, "shell", b.body)
	require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, g.SessionID, file, []byte("second"), digestOf("shell")))
	var mirrored []byte
	b.restoreFn = func(_ context.Context, _, _, name, _ string, _ int64, r io.Reader) error {
		if name != "copy.md" {
			return sandbox.ErrIMProjectInvalid
		}
		var err error
		mirrored, err = io.ReadAll(r)
		return err
	}
	b.inspectFn = func(context.Context, string, string) (sandbox.IMProjectSnapshot, error) {
		return sandbox.IMProjectSnapshot{Present: true, TotalBytes: int64(len(mirrored) + len(b.body)), Files: []sandbox.IMProjectFile{
			{Path: "copy.md", Size: int64(len(mirrored)), SHA256: workspaceDigest(mirrored)},
			{Path: "report.md", Size: int64(len(b.body)), SHA256: digestOf(b.body)},
		}}, nil
	}
	b.readFn = func(_ context.Context, _, _, name, _ string, _, _ int64) ([]byte, error) {
		if name == "copy.md" {
			return mirrored, nil
		}
		return []byte(b.body), nil
	}
	require.NoError(t, turn.MirrorOutput(ctx, "copy.md", []byte("export")))
	ctx = WithIMProjectSourceEvidence(ctx, IMProjectSourceEvidence{RequireSourceRevalidation: true, ResumeSources: f.sources[1:2], ValidateResumeSources: func(context.Context, []types.ResumeSource) error { return nil }})
	m, changed, err := turn.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	require.Len(t, m.Files, 2)
	require.EqualValues(t, 1, m.Sequence)
	require.Equal(t, turn.turn.request.OperationID, m.OperationID)
	require.EqualValues(t, 1, b.starts.Load())
	require.EqualValues(t, 1, b.stops.Load())
	for _, member := range m.Files {
		require.Len(t, member.SourceRefs, 1)
		require.Equal(t, "doc-1", member.SourceRefs[0].KnowledgeID)
	}
}

func TestSessionWorkspaceLowerFilePolicy(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	_, err := f.policy.WorkspacePolicySettings(workspacePolicyCtx(7, types.TenantRoleAdmin), 7, "",
		policyPatch(1, `{"enabled":true,"im":true,"file_bytes":512}`))
	require.NoError(t, err)
	ctx, turn, _, _ := openContinuityTurn(withIMSandboxFreshTurn(a.ctx, true), t, f, 1, "report.md")
	require.Error(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, projectRoot+"/oversize.md", make([]byte, 513), ""))
	require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, projectRoot+"/report.md", make([]byte, 512), ""))
	m, changed, err := turn.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	require.Len(t, m.Files, 1)
	require.EqualValues(t, 512, m.Files[0].Size)
}

func TestSessionWorkspaceDirectQuotaPrefersWorkingFile(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	_, err := f.policy.WorkspacePolicySettings(workspacePolicyCtx(7, types.TenantRoleAdmin), 7, "", policyPatch(1, `{"enabled":true,"im":true,"session_bytes":600}`))
	require.NoError(t, err)
	ctx, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(a.ctx, true), t, f, 1, "report.md")
	require.NoError(t, turn.MirrorOutput(ctx, "copy.md", make([]byte, 350)))
	require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, projectRoot+"/report.md", make([]byte, 350), ""))
	require.Error(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, projectRoot+"/more.md", make([]byte, 300), ""))
	m, changed, err := turn.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	require.Zero(t, b.starts.Load())
	require.Len(t, m.Files, 1)
	require.Equal(t, "report.md", m.Files[0].Path)
}

func TestSessionWorkspaceStagedLatency(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	ctx, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(a.ctx, true), t, f, 1, "report.md")
	defer func() { require.NoError(t, turn.Abort(ctx)) }()
	file := projectRoot + "/report.md"
	const rounds = 100
	var elapsed [4]time.Duration
	for i := range rounds {
		start := time.Now()
		err := turn.guard.WriteWorkingProjectFile(ctx, a.session, file, []byte(fmt.Sprint(i)), "")
		elapsed[0] += time.Since(start)
		require.NoError(t, err)
		start = time.Now()
		_, err = turn.guard.ReadWorkingProjectFile(ctx, a.session, file, 10)
		elapsed[1] += time.Since(start)
		require.NoError(t, err)
		start = time.Now()
		_, _, err = turn.guard.StatWorkingProjectFile(ctx, a.session, file, 10)
		elapsed[2] += time.Since(start)
		require.NoError(t, err)
		start = time.Now()
		_, err = (imProjectToolReader{turn.guard}).ListSessionFiles(ctx, a.session, projectRoot)
		elapsed[3] += time.Since(start)
		require.NoError(t, err)
	}
	require.Zero(t, b.starts.Load())
	t.Logf("mean write/read/stat/list %v %v %v %v", elapsed[0]/rounds, elapsed[1]/rounds, elapsed[2]/rounds, elapsed[3]/rounds)
}

func directWorkspaceWorker(parent context.Context, t *testing.T, turn *IMProjectTurn, ids []string, reauthorize func(context.Context) error) func(string, string) (*types.ToolResult, error) {
	t.Helper()
	scope := collaboration.Scope{TenantID: turn.scope.TenantID, SessionID: turn.scope.SessionID}
	grant, snapshot := admittedWorkerSandbox(parent, &types.ChannelCollaboration{Reauthorize: reauthorize}, scope)
	require.NotNil(t, grant)
	require.False(t, grant.AllowFileDelivery)
	principal, _ := types.PrincipalFromContext(parent)
	ch := &channelCollaborationTurn{parentSandboxGrant: grant, parentSandboxCtx: snapshot, principal: principal, live: context.Background()}
	binding := &collaboration.Binding{Scope: scope, Child: &collaboration.Work{Scope: scope, Member: collaboration.Member{SessionID: "child"}}}
	worker, cancel := ch.workerContext(context.Background(), binding, ids)
	t.Cleanup(cancel)
	worker = types.WithoutIMSandboxExecution(worker)
	call, err := ch.sandboxCall(worker)
	require.NoError(t, err)
	_, hasOriginals := types.IMOriginalsFromContext(call)
	require.False(t, hasOriginals)
	agents := &agentService{}
	setup := &agentSetupSandbox{service: agents, session: scope.SessionID, tenant: scope.TenantID, config: grant.ConfigID, im: true, manager: turn.guard}
	registry := tools.NewToolRegistry()
	member := channelWorkerGrant{tools: []string{tools.ToolReadFile, tools.ToolWriteSandboxFile, tools.ToolEditSandboxFile}}
	registerChannelSandbox(call, agents, setup, ch, member, registry, &types.AgentConfig{SandboxConfigID: grant.ConfigID})
	return func(name, args string) (*types.ToolResult, error) {
		t.Helper()
		tool, err := registry.GetTool(name)
		require.NoError(t, err)
		out, err := tool.Execute(worker, json.RawMessage(args))
		if out != nil {
			require.Empty(t, out.OutputFiles)
		}
		return out, err
	}
}

func TestSessionWorkspaceWorkerPostWriteRevocation(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	parent, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(a.ctx, true), t, f, 1, "report.md")
	// The first fence checks the reservation, the second checks the cloned body.
	// Revoke only the worker when the final authorization is requested.
	fences := 0
	turn.turn.fence = func(call context.Context) error {
		if types.SharedSandboxSessionIDFromContext(call) != "" {
			fences++
		}
		return call.Err()
	}
	worker := directWorkspaceWorker(parent, t, turn, []string{"kb"}, func(context.Context) error {
		if fences >= 2 {
			return types.ErrIMSandboxDenied
		}
		return nil
	})
	result, err := worker(tools.ToolWriteSandboxFile, `{"path":"project/report.md","content":"not authorized"}`)
	require.True(t, err != nil || result != nil && !result.Success)
	require.GreaterOrEqual(t, fences, 2)
	m, changed, err := turn.Finish(parent)
	require.NoError(t, err)
	require.False(t, changed)
	require.Nil(t, m)
	assertNoProjectRevision(t, f)
	require.Zero(t, b.starts.Load())
}

func TestSessionWorkspaceFirstContainerFailure(t *testing.T) {
	for _, stage := range []string{"ensure", "start"} {
		t.Run(stage, func(t *testing.T) {
			f := newIMWorkspaceTestFixture(t)
			a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
			g, _ := types.IMSandboxGrantFromContext(a.ctx)
			g.AllowShell = true
			ctx, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(types.WithIMSandboxGrant(a.ctx, g), true), t, f, 1, "report.md")
			file := projectRoot + "/report.md"
			require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, file, []byte("before"), ""))
			if stage == "ensure" {
				b.ensureFn = func(context.Context, string, bool) (string, error) { return "", ErrWorkspaceUnavailable }
			} else {
				b.startFn = func(context.Context, string, string) error { return ErrWorkspaceUnavailable }
			}
			_, err := turn.guard.ExecShellCommand(ctx, a.session, "example", "/workspace", time.Second, nil)
			require.Error(t, err)
			_, err = turn.guard.ReadWorkingProjectFile(ctx, a.session, file, 16)
			require.Error(t, err)
			b.ensureFn = func(context.Context, string, bool) (string, error) {
				t.Error("failed container must not be retried")
				return "", ErrWorkspaceUnavailable
			}
			_, err = turn.guard.ExecShellCommand(ctx, a.session, "retry", "/workspace", time.Second, nil)
			require.Error(t, err)
			out, err := tools.NewWriteSandboxFileTool(turn.guard, 0).Execute(ctx, []byte(`{"path":"project/report.md","content":"late"}`))
			require.True(t, err != nil || out != nil && !out.Success)
			m, changed, err := turn.Finish(ctx)
			require.Error(t, err)
			require.False(t, changed)
			require.Nil(t, m)
			assertNoProjectRevision(t, f)
		})
	}
}

func TestSessionWorkspaceSlowHydrationRenewsLease(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	g, _ := types.IMSandboxGrantFromContext(a.ctx)
	g.AllowShell = true
	parent := withIMSandboxFreshTurn(types.WithIMSandboxGrant(a.ctx, g), true)
	ctx, first, b, _ := openContinuityTurn(parent, t, f, 1, "report.md")
	require.NoError(t, first.guard.WriteWorkingProjectFile(ctx, a.session, projectRoot+"/report.md", []byte("second"), ""))
	_, _, err := first.Finish(ctx)
	require.NoError(t, err)
	g.TurnBarrier = types.NewIMSandboxTurnBarrier()
	parent = types.WithIMSandboxGrant(parent, g)
	manager := first.manager
	pin, err := manager.pinner.Read(parent, a.session)
	require.NoError(t, err)
	validated, err := validateIMSandboxPin(parent, manager.pinner, a.session, false)
	require.NoError(t, err)
	parent, err = validated.withBaseline(parent)
	require.NoError(t, err)
	original := b.restoreFn
	b.restoreFn = func(call context.Context, sid, id, name, sha string, size int64, in io.Reader) error {
		time.Sleep(350 * time.Millisecond)
		return original(call, sid, id, name, sha, size, in)
	}
	first.guard.backend = &sessionShellBackend{b}
	start := IMProjectTurnStart{TurnID: "short-lease", Fence: workingFence, ReservationTTL: 150 * time.Millisecond}
	session, err := manager.beginGuarded(parent, start, first.guard, g, pin)
	require.NoError(t, err)
	turn := session.(*IMProjectTurn)
	ctx = turn.Apply(parent)
	t.Cleanup(func() { require.NoError(t, turn.Abort(ctx)) })
	before := turn.turn.expiresAt.Load()
	_, err = turn.guard.ExecShellCommand(ctx, a.session, "example", "/workspace", time.Second, nil)
	require.NoError(t, err)
	require.Greater(t, turn.turn.expiresAt.Load(), before)
	m, changed, err := turn.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, digestOf("shell"), m.Files[0].SHA256)
}

func TestCollaborationWorkspaceParentOriginalChecks(t *testing.T) {
	f := newIMProjectSourceFixture(t)
	originals, _, err := workspaceSourceRefsFromResumeSources(f.ctx, f.db, f.files, f.scope, f.sources[3:], nil, true)
	require.NoError(t, err)
	require.Len(t, originals, 1)
	seed, err := f.store.BeginTurn(f.ctx, f.scope, workspaceRequest("", 64), workingFence, nil)
	require.NoError(t, err)
	change := workspaceEdit("report", "old")
	change.Path = "report.md"
	change.Sources = originals
	_, err = seed.Save(f.ctx, []WorkspaceDelta{change})
	require.NoError(t, err)
	ctx, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(f.ctx, true), t, f.imWorkspaceTestFixture, 2, "report.md")
	t.Cleanup(func() { require.NoError(t, turn.Abort(ctx)) })
	live := true
	worker := directWorkspaceWorker(ctx, t, turn, []string{"kb"}, func(call context.Context) error {
		g, _ := types.IMSandboxGrantFromContext(call)
		if !live || g.AllowFileDelivery {
			return types.ErrIMSandboxDenied
		}
		return nil
	})
	const read = `{"path":"project/report.md"}`
	out, err := worker(tools.ToolReadFile, read)
	require.NoError(t, err)
	require.True(t, out.Success, out.Error)
	require.Equal(t, digestOf("old"), out.Data["sha256"])
	out, err = worker(tools.ToolEditSandboxFile, `{"path":"project/report.md","edits":[{"old_string":"old","new_string":"new"}]}`)
	require.NoError(t, err)
	require.True(t, out.Success, out.Error)
	require.Empty(t, out.OutputFiles)
	data, err := turn.guard.ReadWorkingProjectFile(ctx, f.scope.SessionID, projectRoot+"/report.md", 8)
	require.NoError(t, err)
	require.Equal(t, "new", string(data))
	narrow := directWorkspaceWorker(ctx, t, turn, []string{"other"}, workingFence)
	out, err = narrow(tools.ToolReadFile, read)
	require.True(t, err != nil || out != nil && !out.Success)
	live = false
	out, err = worker(tools.ToolReadFile, read)
	require.True(t, err != nil || out != nil && !out.Success)
	live = true
	require.NoError(t, f.db.Exec("DELETE FROM octo_open_knowledge_files WHERE knowledge_id='doc-1'").Error)
	out, err = worker(tools.ToolReadFile, read)
	require.True(t, err != nil || out != nil && !out.Success)
	_, changed, err := turn.Finish(ctx)
	require.Error(t, err)
	require.False(t, changed)
	require.Zero(t, b.starts.Load())
}

func TestSessionWorkspaceRejectedProposalKeepsMirror(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	ctx, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(a.ctx, true), t, f, 1, "report.md")
	require.NoError(t, turn.MirrorOutput(ctx, "report.md", []byte("first")))
	fences := 0
	turn.turn.fence = func(call context.Context) error {
		fences++
		return call.Err()
	}
	reject := func(context.Context) error {
		if fences >= 2 {
			return types.ErrIMSandboxDenied
		}
		return nil
	}
	denied, _ := types.IMSandboxGrantFromContext(ctx)
	denied.Revalidate = reject
	require.ErrorIs(t, turn.MirrorOutput(types.WithIMSandboxGrant(ctx, denied), "extra.md", []byte("rejected")), ErrWorkspaceUnavailable)
	require.NotContains(t, turn.direct.staged, "extra.md")
	require.NotContains(t, turn.mirrored, "extra.md")
	fences = 0
	worker := directWorkspaceWorker(ctx, t, turn, []string{"kb"}, reject)
	result, err := worker(tools.ToolWriteSandboxFile, `{"path":"project/report.md","content":"replacement"}`)
	require.True(t, err != nil || result != nil && !result.Success)
	require.GreaterOrEqual(t, fences, 2)
	require.Equal(t, digestOf("first"), turn.mirrored["report.md"].SHA256)
	require.Equal(t, "first", string(turn.direct.staged["report.md"].Data))
	m, changed, err := turn.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	require.Len(t, m.Files, 1)
	require.Equal(t, digestOf("first"), m.Files[0].SHA256)
	require.Zero(t, b.starts.Load())
}

func TestSessionWorkspaceAdmissionFailureKeepsStagedEdits(t *testing.T) {
	for _, reason := range []string{"project-only", "startup-busy"} {
		t.Run(reason, func(t *testing.T) {
			f := newIMWorkspaceTestFixture(t)
			a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
			ctx, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(a.ctx, true), t, f, 1, "report.md")
			require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, projectRoot+"/report.md", []byte("kept"), ""))
			if reason == "project-only" {
				out, err := tools.NewListSandboxFilesTool(imProjectToolReader{turn.guard}).Execute(ctx, []byte(`{"path":"/workspace/output"}`))
				require.NoError(t, err)
				require.False(t, out.Success)
				require.Contains(t, out.Error, types.ErrIMSandboxDenied.Error())
			} else {
				_, done, starter, err := turn.grant.TurnBarrier.BeginProjectWriteStart(ctx)
				require.NoError(t, err)
				defer done()
				require.True(t, starter)
				_, _, _, err = turn.guard.guardKind(ctx, a.session, imGuardProjectWrite)
				done()
				require.ErrorContains(t, err, "start is in progress")
			}
			m, changed, err := turn.Finish(ctx)
			require.NoError(t, err)
			require.True(t, changed)
			require.Len(t, m.Files, 1)
			require.Equal(t, digestOf("kept"), m.Files[0].SHA256)
			require.Zero(t, b.starts.Load())
		})
	}
}

func TestSessionWorkspaceNestedStandaloneWrite(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	ctx, turn, _, _ := openContinuityTurn(withIMSandboxFreshTurn(a.ctx, true), t, f, 1, "report.md")
	require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, projectRoot+"/report.md", []byte("draft"), ""))
	// renewCtx retains the exact grant passed to Begin, without Apply.
	raw := turn.renewCtx
	require.Nil(t, sessionFiles(raw))
	check := func(call context.Context) {
		t.Helper()
		s, scope, err := OpenSessionWorkspace(call, f.db, f.files, nil)
		require.NoError(t, err)
		_, err = s.WriteFile(call, scope, SessionWorkspaceWriteRequest{RelPath: "extra.md", Data: []byte("nested")})
		require.ErrorIs(t, err, ErrWorkspaceConflict)
	}
	check(ctx)
	check(raw)
	require.NoError(t, turn.Abort(ctx))
	check(raw)
	assertNoProjectRevision(t, f)
}

func TestSessionWorkspaceDirectStatLimits(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	ctx, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(a.ctx, true), t, f, 1, "report.md")
	defer func() { require.NoError(t, turn.Abort(ctx)) }()
	file := projectRoot + "/report.md"
	require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, file, []byte("123456"), ""))
	for _, tc := range []struct {
		limit int64
		want  error
	}{
		{0, sandbox.ErrIMProjectCapacity}, {sandbox.IMMaxProjectFileBytes + 1, sandbox.ErrIMProjectCapacity}, {1, sandbox.ErrIMProjectInvalid},
	} {
		t.Run(fmt.Sprint(tc.limit), func(t *testing.T) {
			size, digest, err := turn.guard.StatWorkingProjectFile(ctx, a.session, file, tc.limit)
			require.ErrorIs(t, err, tc.want)
			require.Zero(t, size)
			require.Empty(t, digest)
		})
	}
	size, digest, err := turn.guard.StatWorkingProjectFile(ctx, a.session, file, 6)
	require.NoError(t, err)
	require.EqualValues(t, 6, size)
	require.Equal(t, digestOf("123456"), digest)
	require.Zero(t, b.starts.Load())
}

// Use real catalog, grant, policy, archive and manifest checks. Only the
// external runtime inventory is simulated.
func TestSessionWorkspaceStandaloneRuntime(t *testing.T) {
	db, ctx, fs, _ := workspaceAccessFixture(t)
	require.NoError(t, db.AutoMigrate(&types.TenantSkillCatalogEntity{}, &types.TenantSkillEntity{}))
	for _, name := range []string{"000089_octo_skill_center", "000094_octo_skill_collections", "000100_octo_skill_suite_sources"} {
		ddl, err := os.ReadFile("../../../migrations/sqlite/" + name + ".up.sql")
		require.NoError(t, err)
		require.NoError(t, db.Exec(string(ddl)).Error)
	}
	skills := newInstallFixture(t).svc
	skills.skills = repository.NewTenantSkillRepository(db)
	skills.configs = repository.NewTenantSandboxConfigRepository(db)
	skills.resolver = skillBundleResolver{fs: fs}
	cfg := usableSkillImageConfig("cfg", 7)
	cfg.Name = "office"
	cfg.Config.Docker.NetworkMode = "none"
	cfg.Config.SkillImage.OwnerFingerprint = sandbox.SkillOwnerFingerprint(cfg.Config)
	require.NoError(t, skills.configs.Update(ctx, cfg))
	bundle := zipBundle(t, map[string]string{
		"SKILL.md": validSkillMD, "scripts/run.py": "pass",
		skillruntime.Manifest: `{"platforms":["linux-amd64"],"offline":true,"requires":[{"kind":"command","name":"python3","min":"v3.11"}],"inputs":["md"],"outputs":["html"],"check_id":"render-v1"}`,
	})
	catalog, err := skills.RegisterCatalogFromArchive(ctx, 7, bundle)
	require.NoError(t, err)
	installed := &types.TenantSkillEntity{ID: "installed", TenantID: 7, SandboxConfigID: "cfg", CatalogID: catalog.ID, Name: catalog.Name, BundleSHA256: catalog.BundleSHA256, Status: types.SkillStatusReady, Enabled: true}
	require.NoError(t, db.Create(installed).Error)
	grant := SkillGrantBatch{Action: "enable", AgentIDs: []string{"agent"}, Skills: []SkillGrantItem{{catalog.ID, catalog.BundleSHA256}}}
	require.NoError(t, skills.ChangeSkillGrants(skillActivationAdmin(ctx), 7, grant))
	env := skillruntime.Environment{Tenant: 7, ConfigID: "cfg", Channel: "web", Image: cfg.Config.SkillImage.SnapshotID, Platform: "linux-amd64", Verifier: "runtime-v1", StagingPolicy: "web-snapshot-v1", Capabilities: map[string]string{"command/python3": "v3.11.0"}}
	env.Offline, env.NetworkFingerprint = sandbox.SkillWebNetwork(cfg.Config)
	skills.WithSkillRuntimeObservation(func(context.Context, skillruntime.Environment, string, string) (string, map[string]string, *skillruntime.Evidence) {
		return env.Platform, env.Capabilities, &skillruntime.Evidence{Fingerprint: env.Fingerprint(), BundleSHA256: catalog.BundleSHA256, CheckID: "render-v1", Passed: true, CheckedAt: skills.clock()()}
	})
	plain, scope, err := OpenSessionWorkspace(ctx, db, fs, skills.resolver)
	require.NoError(t, err)
	runtime := NewWorkspaceRuntime(installed.ID, catalog.BundleSHA256, "", env)
	req := workspaceRequest("", 16)
	req.Runtime = &runtime
	seed, err := plain.store.BeginTurn(ctx, scope, req, workingFence, skills.GuardWorkspaceRuntime)
	require.NoError(t, err)
	original := workspaceEdit("report", "old")
	original.Path = "report.md"
	first, err := seed.Save(ctx, []WorkspaceDelta{original})
	require.NoError(t, err)
	edit := SessionWorkspaceWriteRequest{RelPath: original.Path, Data: []byte("new")}
	_, err = plain.WriteFile(ctx, scope, edit)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable, "missing inventory")
	ctx = WithSessionWorkspaceSkills(ctx, skills)
	s, reopened, err := OpenSessionWorkspace(ctx, db, fs, skills.resolver)
	require.NoError(t, err)
	require.Equal(t, scope, reopened)
	saved, err := s.WriteFile(ctx, scope, edit)
	require.NoError(t, err)
	require.Equal(t, first.Sequence+1, saved.Sequence)
	require.NotNil(t, plain.runtime)
	edit.Data = []byte("denied")
	env.Capabilities["command/python3"] = "v3.10.0"
	_, err = s.WriteFile(ctx, scope, edit)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	env.Capabilities["command/python3"] = "v3.11.0"
	require.NoError(t, db.Model(installed).UpdateColumn("enabled", false).Error)
	_, err = s.WriteFile(ctx, scope, edit)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	var count int64
	require.NoError(t, db.Model(&workspaceRevision{}).Count(&count).Error)
	require.EqualValues(t, 2, count)
}

func TestSessionWorkspaceFinishAfterStop(t *testing.T) {
	for _, direct := range []bool{true, false} {
		t.Run(fmt.Sprint(direct), func(t *testing.T) {
			f := newIMWorkspaceTestFixture(t)
			a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
			ctx, turn, _, _ := openContinuityTurn(withIMSandboxFreshTurn(a.ctx, direct), t, f, 1, "report.md")
			if direct {
				require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, projectRoot+"/report.md", []byte("staged"), ""))
			}
			require.NoError(t, turn.grant.TurnBarrier.SealAndStop(ctx))
			m, changed, err := turn.Finish(ctx)
			require.ErrorIs(t, err, types.ErrIMSandboxProjectClosed)
			require.False(t, changed)
			require.Nil(t, m)
			assertNoProjectRevision(t, f)
		})
	}
}

func TestSessionWorkspaceStopWaitsForDirectCommit(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	ctx, turn, _, _ := openContinuityTurn(withIMSandboxFreshTurn(a.ctx, true), t, f, 1, "report.md")
	require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, projectRoot+"/report.md", []byte("staged"), ""))
	entered, release := make(chan struct{}), make(chan struct{})
	var gate sync.Once
	turn.turn.fence = func(call context.Context) error {
		gate.Do(func() { close(entered); <-release })
		return call.Err()
	}
	finished := make(chan error, 1)
	go func() {
		m, changed, err := turn.Finish(ctx)
		if err == nil && (!changed || m == nil || m.Sequence != 1) {
			err = fmt.Errorf("missing direct commit")
		}
		finished <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("commit not entered")
	}
	started, stopped := make(chan struct{}), make(chan error, 1)
	go func() { close(started); stopped <- turn.grant.TurnBarrier.SealAndStop(ctx) }()
	<-started
	select {
	case err := <-stopped:
		close(release)
		t.Fatalf("stop returned while commit was blocked (stop %v, finish %v)", err, <-finished)
	case <-time.After(50 * time.Millisecond):
	}
	close(release)
	require.NoError(t, <-finished)
	require.NoError(t, <-stopped)
	require.NoError(t, turn.grant.TurnBarrier.SealAndStop(ctx))
}

func TestSessionWorkspaceWorkerDuringStartup(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	grant, _ := types.IMSandboxGrantFromContext(a.ctx)
	grant.AllowShell = true
	parent, turn, b, calls := openContinuityTurn(withIMSandboxFreshTurn(types.WithIMSandboxGrant(a.ctx, grant), true), t, f, 1, "report.md")
	turn.guard.backend = &sessionShellBackend{b}
	file := projectRoot + "/report.md"
	require.NoError(t, turn.guard.WriteWorkingProjectFile(parent, a.session, file, []byte("second"), ""))
	child, snapshot := admittedWorkerSandbox(parent, &types.ChannelCollaboration{Reauthorize: workingFence}, collaboration.Scope{SessionID: a.session, TenantID: 7})
	require.NotNil(t, child)
	checking, resume := make(chan struct{}), make(chan struct{})
	worker := types.WithSharedSandboxSessionID(types.WithIMSandboxGrant(a.ctx, *child), a.session)
	var once sync.Once
	worker = WithIMProjectSourceCheck(worker, func(context.Context) error {
		once.Do(func() { close(checking); <-resume })
		return nil
	})
	worker = carryWorkerSandbox(worker, snapshot)
	starting, running := make(chan struct{}), make(chan struct{})
	b.startFn = func(context.Context, string, string) error { close(starting); <-running; return nil }
	restore := b.restoreFn
	b.restoreFn = func(call context.Context, sid, id, name, digest string, size int64, in io.Reader) error {
		select {
		case <-running:
			return restore(call, sid, id, name, digest, size, in)
		default:
			return fmt.Errorf("restore before start completed")
		}
	}
	readDone := make(chan error, 1)
	go func() { _, err := turn.guard.ReadWorkingProjectFile(worker, a.session, file, 64); readDone <- err }()
	select {
	case <-checking:
	case <-time.After(5 * time.Second):
		close(resume)
		t.Fatal("worker did not start preflight")
	}
	shellDone := make(chan error, 1)
	go func() {
		_, err := turn.guard.ExecShellCommand(parent, a.session, "example", "/workspace", time.Second, nil)
		shellDone <- err
	}()
	select {
	case <-starting:
	case <-time.After(5 * time.Second):
		close(resume)
		close(running)
		t.Fatal("container startup not entered")
	}
	close(resume)
	select {
	case err := <-readDone:
		if err == nil || !strings.Contains(err.Error(), "start is in progress") {
			t.Errorf("expected transient admission error, got %v", err)
		}
	case <-time.After(5 * time.Second):
		close(running)
		t.Fatal("worker blocked on startup")
	}
	if _, ready := turn.grant.TurnBarrier.ProjectSandboxStarted(); ready || turn.direct.failed.Load() || b.projectCalls.Load() != 0 {
		t.Error("worker attempted premature hydration")
	}
	close(running)
	require.NoError(t, <-shellDone)
	id, ready := turn.grant.TurnBarrier.ProjectSandboxStarted()
	require.True(t, ready)
	require.Equal(t, "container-1", id)
	require.Equal(t, 1, *calls)
	m, changed, err := turn.Finish(parent)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, digestOf("shell"), m.Files[0].SHA256)
}

type sessionListingBackend struct {
	*sessionShellBackend
	projectLists int
}

func (b *sessionListingBackend) ListIMProjectFiles(context.Context, string) ([]sandbox.RemoteDirEntry, error) {
	b.projectLists++
	return []sandbox.RemoteDirEntry{
		{Path: "/workspace/dir/report.md", Type: sandbox.RemoteEntryFile, Size: int64(len(b.body))},
		{Path: "/workspace/other.txt", Type: sandbox.RemoteEntryFile, Size: int64(len(b.body))},
		{Path: "/workspace/tmp/qa.log", Type: sandbox.RemoteEntryFile, Size: 1},
	}, nil
}

func (b *sessionListingBackend) ListIMSessionFiles(_ context.Context, _, dir string) ([]sandbox.RemoteDirEntry, error) {
	var entries []sandbox.RemoteDirEntry
	for _, file := range []string{"/workspace/dir/report.md", "/workspace/output/a", "/workspace/output/b", "/workspace/other.txt", "/workspace/input/example", "/workspace/.skills/hidden", "/workspace/tmp/qa.log"} {
		if strings.HasPrefix(file, dir+"/") {
			entries = append(entries, sandbox.RemoteDirEntry{Path: file, Type: sandbox.RemoteEntryFile, Size: int64(len(b.body))})
		}
	}
	return entries, nil
}

func TestSessionWorkspaceRestorePathAndHybridListing(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	g, _ := types.IMSandboxGrantFromContext(a.ctx)
	g.AllowShell = true
	ctx := types.WithIMSandboxGrant(a.ctx, g)
	s, scope, err := OpenSessionWorkspace(ctx, f.db, f.files, nil)
	require.NoError(t, err)
	const name = "dir/report.md"
	t.Run("path", func(t *testing.T) {
		bad := SessionWorkspaceWriteRequest{RelPath: " draft.md", Data: []byte("unsafe")}
		_, err := validateProjectWrite(nil, bad)
		require.ErrorIs(t, err, ErrWorkspaceManifest)
		_, err = s.WriteFile(ctx, scope, bad)
		require.ErrorIs(t, err, ErrWorkspaceManifest)
		assertNoProjectRevision(t, f)
	})
	_, err = s.WriteFile(ctx, scope, SessionWorkspaceWriteRequest{RelPath: name, Data: []byte("second")})
	require.NoError(t, err)
	ctx, turn, b, calls := openContinuityTurn(withIMSandboxFreshTurn(ctx, true), t, f, 1, name)
	backend := &sessionListingBackend{sessionShellBackend: &sessionShellBackend{b}}
	turn.guard.backend = backend
	reader := imProjectToolReader{turn.guard}
	check := func(hybrid bool) {
		t.Helper()
		entries, err := reader.ListSessionFiles(ctx, a.session, projectRoot)
		require.NoError(t, err)
		require.Contains(t, entries, sandbox.RemoteDirEntry{Path: projectRoot + "/dir", Name: "dir", Type: sandbox.RemoteEntryDir})
		if hybrid {
			require.Len(t, entries, 2)
			require.Equal(t, 1, backend.projectLists)
		} else {
			require.Zero(t, backend.projectLists)
		}
		entries, err = reader.ListSessionFiles(ctx, a.session, projectRoot+"/dir")
		require.NoError(t, err)
		require.Len(t, entries, 1)
		require.Equal(t, projectRoot+"/"+name, entries[0].Path)
		require.Equal(t, "report.md", entries[0].Name)
		if hybrid {
			require.EqualValues(t, len("shell"), entries[0].Size)
		} else {
			require.EqualValues(t, len("second"), entries[0].Size)
		}
		root, err := reader.ListSessionFiles(ctx, a.session, "/workspace")
		require.NoError(t, err)
		expected := []sandbox.RemoteDirEntry{{Path: "/workspace/dir", Name: "dir", Type: sandbox.RemoteEntryDir}}
		if hybrid {
			expected = append(expected,
				sandbox.RemoteDirEntry{Name: "input", Path: "/workspace/input", Type: sandbox.RemoteEntryDir},
				sandbox.RemoteDirEntry{Name: "output", Path: "/workspace/output", Type: sandbox.RemoteEntryDir},
				sandbox.RemoteDirEntry{Name: "other.txt", Path: "/workspace/other.txt", Type: sandbox.RemoteEntryFile, Size: int64(len("shell"))},
				sandbox.RemoteDirEntry{Name: "tmp", Path: "/workspace/tmp", Type: sandbox.RemoteEntryDir},
			)
			scratch, err := reader.ListSessionFiles(ctx, a.session, "/workspace/tmp")
			require.NoError(t, err)
			require.Len(t, scratch, 1)
			require.Equal(t, "/workspace/tmp/qa.log", scratch[0].Path)
		}
		require.ElementsMatch(t, expected, root)
	}
	check(false)
	_, err = turn.guard.ExecShellCommand(ctx, a.session, "example", "/workspace", time.Second, nil)
	require.NoError(t, err)
	require.Equal(t, 1, *calls)
	check(true)
	require.Equal(t, 1, backend.projectLists)
	_, changed, err := turn.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
}

func TestSessionWorkspaceDirectSealGuards(t *testing.T) {
	ctx := t.Context()
	forbidden := func(context.Context) error { t.Fatal("unexpected commit"); return nil }
	t.Run("bound", func(t *testing.T) {
		b := types.NewIMSandboxTurnBarrier()
		require.NoError(t, b.BindProjectSandbox("container", workingFence))
		require.ErrorIs(t, b.SealProjectDirect(ctx, forbidden), types.ErrIMSandboxProjectBinding)
		require.NoError(t, b.SealAndStop(ctx))
	})
	t.Run("lost lease", func(t *testing.T) {
		b := types.NewIMSandboxTurnBarrier()
		require.NoError(t, b.BindLeaseCheck(func(context.Context) error { return ErrWorkspaceConflict }))
		require.ErrorIs(t, b.SealProjectDirect(ctx, forbidden), ErrWorkspaceConflict)
		require.NoError(t, b.SealAndStop(ctx))
	})
	t.Run("retry only stop", func(t *testing.T) {
		b := types.NewIMSandboxTurnBarrier()
		track, done, err := b.Begin()
		require.NoError(t, err)
		stops := 0
		track("cleanup", func(context.Context) error {
			stops++
			if stops == 1 {
				return sandbox.ErrIMStopUnconfirmed
			}
			return nil
		})
		done()
		err = b.SealProjectDirect(ctx, func(context.Context) error { return ErrWorkspaceConflict })
		require.ErrorIs(t, err, ErrWorkspaceConflict)
		require.ErrorIs(t, err, sandbox.ErrIMStopUnconfirmed)
		require.ErrorIs(t, b.SealProjectDirect(ctx, forbidden), ErrWorkspaceConflict)
		require.Equal(t, 2, stops)
	})
}

func TestSessionWorkspaceHydrationRevocation(t *testing.T) {
	for _, source := range []string{"base", "staged"} {
		t.Run(source, func(t *testing.T) {
			f := newIMWorkspaceTestFixture(t)
			a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
			g, _ := types.IMSandboxGrantFromContext(a.ctx)
			g.AllowShell = true
			var revoked atomic.Bool
			g.Revalidate = func(ctx context.Context) error {
				if source == "staged" && revoked.Load() {
					return types.ErrIMSandboxDenied
				}
				return ctx.Err()
			}
			parent := withIMSandboxFreshTurn(types.WithIMSandboxGrant(a.ctx, g), true)
			parent = WithIMProjectSourceCheck(parent, func(ctx context.Context) error {
				if source == "base" && revoked.Load() {
					return ErrWorkspaceUnavailable
				}
				return ctx.Err()
			})
			if source == "base" {
				s, scope, err := OpenSessionWorkspace(parent, f.db, f.files, nil)
				require.NoError(t, err)
				_, err = s.WriteFile(parent, scope, SessionWorkspaceWriteRequest{RelPath: "report.md", Data: []byte("base")})
				require.NoError(t, err)
			}
			ctx, turn, b, _ := openContinuityTurn(parent, t, f, 1, "report.md")
			if source == "staged" {
				require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, projectRoot+"/report.md", []byte("staged"), ""))
			}
			entered := make(chan struct{})
			cancelled := make(chan struct{})
			b.restoreFn = func(call context.Context, _, _, _, _ string, _ int64, _ io.Reader) error {
				close(entered)
				<-call.Done()
				close(cancelled)
				return call.Err()
			}
			if source == "staged" {
				b.stopFn = func(context.Context, string, string) error { return sandbox.ErrIMStopUnconfirmed }
			}
			run, cancel := context.WithTimeout(ctx, 3500*time.Millisecond)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := turn.guard.ExecShellCommand(run, a.session, "example", "/workspace", time.Second, nil)
				done <- err
			}()
			select {
			case <-entered:
			case err := <-done:
				t.Fatalf("restore never entered: %v", err)
			case <-run.Done():
				t.Fatal("restore never entered")
			}
			start := time.Now()
			revoked.Store(true)
			err := <-done
			elapsed := time.Since(start)
			require.Error(t, err)
			require.NoError(t, turn.Abort(ctx))
			require.Less(t, elapsed, 1500*time.Millisecond, "blocked restore only stopped at the outer timeout")
			require.NoError(t, run.Err())
			select {
			case <-cancelled:
			default:
				t.Fatal("restore was not cancelled")
			}
			require.Positive(t, b.stops.Load())
			require.Zero(t, b.calls.Load())
			require.True(t, turn.direct.failed.Load())
			if source == "staged" {
				require.ErrorIs(t, err, sandbox.ErrIMStopUnconfirmed)
			}
			t.Logf("%s restore cancelled and stop attempted after %s", source, elapsed)
		})
	}
}

func TestSessionWorkspaceBlockedHydrationClose(t *testing.T) {
	for _, method := range []string{"finish", "abort", "abort-during-finish"} {
		t.Run(method, func(t *testing.T) {
			f := newIMWorkspaceTestFixture(t)
			a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
			g, _ := types.IMSandboxGrantFromContext(a.ctx)
			g.AllowShell = true
			ctx, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(types.WithIMSandboxGrant(a.ctx, g), true), t, f, 1, "report.md")
			require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, projectRoot+"/report.md", []byte("pending"), ""))
			entered, release := make(chan struct{}), make(chan struct{})
			b.restoreFn = func(call context.Context, _, _, _, _ string, _ int64, _ io.Reader) error {
				close(entered)
				select {
				case <-release:
					return sandbox.ErrIMProjectInvalid
				case <-call.Done():
					return call.Err()
				}
			}
			done := make(chan error, 1)
			go func() {
				_, err := turn.guard.ExecShellCommand(ctx, a.session, "example", "/workspace", time.Second, nil)
				done <- err
			}()
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				close(release)
				t.Fatal("restore did not start")
			}
			stopped := turn.grant.TurnBarrier.WorkerStop()
			var finishing chan error
			if method == "abort-during-finish" {
				finishing = make(chan error, 1)
				go func() { _, _, err := turn.Finish(ctx); finishing <- err }()
				require.Eventually(t, func() bool { return !turn.grant.TurnBarrier.ProjectWritesOpen() }, time.Second, time.Millisecond)
			}
			deadline, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
			defer cancel()
			closed := make(chan error, 1)
			go func() {
				if method != "finish" {
					closed <- turn.Abort(deadline)
					return
				}
				m, changed, err := turn.Finish(deadline)
				if m != nil || changed {
					err = fmt.Errorf("published while restoring")
				}
				closed <- err
			}()
			select {
			case err := <-closed:
				if method == "finish" {
					if !errors.Is(err, context.DeadlineExceeded) || stopped.Err() == nil || turn.grant.TurnBarrier.ProjectWritesOpen() {
						t.Errorf("finish did not time out and close workers: %v", err)
					}
				} else if err != nil {
					t.Errorf("abort: %v", err)
				}
			case <-time.After(500 * time.Millisecond):
				t.Error("close blocked on restore")
				close(release)
				t.Logf("after release: run=%v close=%v", <-done, <-closed)
				return
			}
			close(release)
			require.Error(t, <-done)
			if finishing != nil {
				require.Error(t, <-finishing)
			}
			require.NoError(t, turn.grant.TurnBarrier.SealAndStop(ctx))
			assertNoProjectRevision(t, f)
		})
	}
}

func TestSessionWorkspaceWebVolumeIdentity(t *testing.T) {
	db, ctx, _, _ := workspaceAccessFixture(t)
	root := t.TempDir()
	fs := filesvc.NewLocalFileService(root, "")
	s, scope, err := OpenSessionWorkspace(ctx, db, fs, nil)
	require.NoError(t, err)
	req := SessionWorkspaceWriteRequest{RelPath: "report.md", Data: []byte("original")}
	v, err := s.WriteFile(ctx, scope, req)
	require.NoError(t, err)
	marker := filepath.Join(root, ".octo-workspace-volume")
	original, err := os.ReadFile(marker)
	require.NoError(t, err)
	checkDenied := func(t *testing.T) {
		t.Helper()
		_, err := s.ReadFile(ctx, scope, req.RelPath, 64)
		require.ErrorIs(t, err, ErrWorkspaceUnavailable)
		_, err = s.ListFiles(ctx, scope, projectRoot)
		require.ErrorIs(t, err, ErrWorkspaceUnavailable)
		_, _, _, err = s.StatFile(ctx, scope, req.RelPath)
		require.ErrorIs(t, err, ErrWorkspaceUnavailable)
		_, err = s.ReadVersion(ctx, scope, req.RelPath, v.RevisionID)
		require.ErrorIs(t, err, ErrWorkspaceUnavailable)
		_, err = s.ListVersions(ctx, scope, req.RelPath)
		require.ErrorIs(t, err, ErrWorkspaceUnavailable)
		_, err = s.WriteFile(ctx, scope, req)
		require.ErrorIs(t, err, ErrWorkspaceUnavailable)
		_, _, err = OpenSessionWorkspace(ctx, db, filesvc.NewLocalFileService(root, ""), nil)
		require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	}
	require.NoError(t, os.Remove(marker))
	t.Run("removed", checkDenied)
	_, err = os.Stat(marker)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.NotEmpty(t, fs.(workspaceDriver).WorkspaceStoreKey(true))
	t.Run("regenerated", checkDenied)
	require.NoError(t, os.WriteFile(marker, original, 0o600))
	reopened, again, err := OpenSessionWorkspace(ctx, db, fs, nil)
	require.NoError(t, err)
	read, err := reopened.ReadFile(ctx, again, req.RelPath, 64)
	require.NoError(t, err)
	require.Equal(t, req.Data, read.Data)
}

func TestSessionWorkspaceInvalidDepsReleaseReservation(t *testing.T) {
	db, ctx, fs, _ := workspaceAccessFixture(t)
	s, scope, err := OpenSessionWorkspace(ctx, db, fs, nil)
	require.NoError(t, err)
	for name, edits := range map[string][]WorkspaceDeltaWithDeps{
		"edits": make([]WorkspaceDeltaWithDeps, 4097),
		"ids":   {{WorkspaceDelta: workspaceEdit("note", "text"), SourceDeps: &types.WorkspaceSourceDeps{KBIDs: []string{"kb"}, DocIDs: make([]string, 4096)}}},
	} {
		t.Run(name, func(t *testing.T) {
			turn, err := s.store.BeginTurn(ctx, scope, workspaceRequest("", 128), workingFence, nil)
			require.NoError(t, err)
			_, err = turn.SaveWithSourceDeps(ctx, edits)
			require.ErrorIs(t, err, ErrWorkspaceManifest)
			var row workspaceWrite
			require.NoError(t, turn.write.query(db).Take(&row).Error)
			require.Equal(t, "aborted", row.State)
			require.Zero(t, row.ReservedBytes)
		})
	}
}

func TestSessionWorkspaceDirectDrainDeadline(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	ctx, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(a.ctx, true), t, f, 1, "report.md")
	entered, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := turn.direct.withDirect(ctx, a.session, func(context.Context, *directWorkspaceOp) error {
			close(entered)
			<-release
			return nil
		})
		done <- err
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("direct admission: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("direct admission stalled")
	}
	deadline, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	// A safety timer prevents a regression from hanging this test indefinitely.
	safety := time.AfterFunc(time.Second, func() { close(release) })
	m, changed, err := turn.Finish(deadline)
	if safety.Stop() {
		close(release)
	} else {
		t.Error("finish waited for the tree lock")
	}
	require.Error(t, <-done)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Nil(t, m)
	require.False(t, changed)
	require.Error(t, turn.grant.TurnBarrier.WorkerStop().Err())
	require.Zero(t, b.starts.Load())
	assertNoProjectRevision(t, f)
}

func TestSessionWorkspaceAbortInterruptsDirectDrain(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	ctx, turn, _, _ := openContinuityTurn(withIMSandboxFreshTurn(a.ctx, true), t, f, 1, "report.md")
	require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, projectRoot+"/report.md", []byte("draft"), ""))
	entered, release := make(chan struct{}), make(chan struct{})
	opDone := make(chan error, 1)
	go func() {
		_, err := turn.direct.withDirect(ctx, a.session, func(context.Context, *directWorkspaceOp) error {
			close(entered)
			<-release
			return nil
		})
		opDone <- err
	}()
	select {
	case <-entered:
	case err := <-opDone:
		t.Fatalf("operation rejected: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("operation stalled")
	}
	finished := make(chan error, 1)
	go func() {
		m, changed, err := turn.Finish(ctx)
		if m != nil || changed {
			err = fmt.Errorf("unexpected commit")
		}
		finished <- err
	}()
	select {
	case <-turn.grant.TurnBarrier.WorkerStop().Done():
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("finish never sealed")
	}
	deadline, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	aborted := make(chan error, 1)
	start := time.Now()
	go func() { aborted <- turn.Abort(deadline) }()
	select {
	case err := <-aborted:
		t.Logf("abort latency %s", time.Since(start))
		if err != nil {
			t.Errorf("abort failed: %v", err)
		}
	case <-time.After(200 * time.Millisecond):
		close(release)
		t.Fatalf("abort waited for the blocked operation (op %v, finish %v, abort %v)", <-opDone, <-finished, <-aborted)
	}
	select {
	case err := <-finished:
		close(release)
		require.ErrorIs(t, err, ErrWorkspaceConflict)
	case <-time.After(time.Second):
		close(release)
		t.Fatal("abort did not wake finish")
	}
	require.Error(t, <-opDone)
	var row workspaceWrite
	require.NoError(t, turn.turn.write.query(f.db).Take(&row).Error)
	require.Equal(t, "aborted", row.State)
	assertNoProjectRevision(t, f)
}

func TestSessionWorkspaceRawContextCannotStart(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	g, _ := types.IMSandboxGrantFromContext(a.ctx)
	g.AllowShell = true
	ctx, turn, b, restores := openContinuityTurn(withIMSandboxFreshTurn(types.WithIMSandboxGrant(a.ctx, g), true), t, f, 1, "report.md")
	turn.guard.backend = &sessionShellBackend{b}
	require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, projectRoot+"/report.md", []byte("second"), ""))
	lookups := 0
	ensure := b.ensureFn
	b.ensureFn = func(ctx context.Context, sid string, create bool) (string, error) {
		lookups++
		return ensure(ctx, sid, create)
	}
	raw := turn.renewCtx
	require.Nil(t, sessionFiles(raw))
	foreign := turn.grant
	foreign.TurnBarrier = types.NewIMSandboxTurnBarrier()
	for _, call := range []context.Context{raw, types.WithIMSandboxGrant(ctx, foreign)} {
		_, err := turn.guard.ExecShellCommand(call, a.session, "example", "/workspace", time.Second, nil)
		require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	}
	_, bound := turn.grant.TurnBarrier.ProjectSandboxID()
	require.False(t, bound)
	require.Zero(t, lookups)
	require.Zero(t, b.starts.Load())
	require.Zero(t, *restores)
	_, err := turn.guard.ExecShellCommand(ctx, a.session, "example", "/workspace", time.Second, nil)
	require.NoError(t, err)
	require.EqualValues(t, 1, b.starts.Load())
	require.Equal(t, 1, *restores)
	m, changed, err := turn.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, digestOf("shell"), m.Files[0].SHA256)
}

func TestSessionWorkspaceRecreateRenamedPath(t *testing.T) {
	for _, mode := range []string{"standalone", "direct", "hybrid"} {
		t.Run(mode, func(t *testing.T) {
			f := newIMWorkspaceTestFixture(t)
			a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
			g, _ := types.IMSandboxGrantFromContext(a.ctx)
			g.AllowShell = true
			ctx := types.WithIMSandboxGrant(a.ctx, g)
			s, scope, err := OpenSessionWorkspace(ctx, f.db, f.files, nil)
			require.NoError(t, err)
			first, err := s.WriteFile(ctx, scope, SessionWorkspaceWriteRequest{RelPath: "a.md", Data: []byte("second")})
			require.NoError(t, err)
			id := imProjectNewFileID(scope, "a.md")
			rename, err := s.store.BeginTurn(ctx, scope, workspaceRequest(first.RevisionID, 0), workingFence, nil)
			require.NoError(t, err)
			_, err = rename.Save(ctx, []WorkspaceDelta{{FileID: id, Kind: "file", Path: "b.md", Size: first.Size, SHA256: first.SHA256}})
			require.NoError(t, err)
			if mode == "standalone" {
				_, err = s.WriteFile(ctx, scope, SessionWorkspaceWriteRequest{RelPath: "a.md", Data: []byte("new"), CreateOnly: true})
				require.NoError(t, err)
			} else {
				call, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(ctx, true), t, f, 1, "b.md")
				if mode == "direct" {
					require.NoError(t, turn.guard.WriteWorkingProjectFile(call, a.session, projectRoot+"/a.md", []byte("new"), ""))
				} else {
					turn.guard.backend = &sessionShellBackend{b}
					_, err = turn.guard.ExecShellCommand(call, a.session, "example", "/workspace", time.Second, nil)
					require.NoError(t, err)
					b.inspectFn = func(context.Context, string, string) (sandbox.IMProjectSnapshot, error) {
						return sandbox.IMProjectSnapshot{Present: true, TotalBytes: 9, Files: []sandbox.IMProjectFile{
							{Path: "a.md", Size: 3, SHA256: digestOf("new")}, {Path: "b.md", Size: 6, SHA256: first.SHA256},
						}}, nil
					}
					b.readFn = func(context.Context, string, string, string, string, int64, int64) ([]byte, error) {
						return []byte("new"), nil
					}
				}
				_, changed, err := turn.Finish(call)
				require.NoError(t, err)
				require.True(t, changed)
			}
			head, err := s.store.Head(ctx, scope)
			require.NoError(t, err)
			require.Len(t, head.Files, 2)
			old, ok := projectFile(head, "b.md")
			require.True(t, ok)
			require.Equal(t, id, old.FileID)
			created, ok := projectFile(head, "a.md")
			require.True(t, ok)
			require.NotEqual(t, id, created.FileID)
			for path, body := range map[string]string{"a.md": "new", "b.md": "second"} {
				read, err := s.ReadFile(ctx, scope, path, 16)
				require.NoError(t, err)
				require.Equal(t, body, string(read.Data))
			}
		})
	}
}

type workspaceSQLCounter struct {
	logger.Interface
	queries atomic.Int64
}

func (c *workspaceSQLCounter) Trace(_ context.Context, _ time.Time, _ func() (string, int64), _ error) {
	c.queries.Add(1)
}

func TestSessionWorkspaceVersionQueryBudget(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	ctx := a.ctx
	require.NoError(t, f.db.Create(&types.KnowledgeBase{ID: "kb", TenantID: 7, Name: "sample"}).Error)
	require.NoError(t, f.db.Create(&types.Knowledge{ID: "doc", TenantID: 7, KnowledgeBaseID: "kb", Type: "file", EnableStatus: "enabled"}).Error)
	s, scope, err := OpenSessionWorkspace(ctx, f.db, f.files, nil)
	require.NoError(t, err)
	// Cross a page boundary without paying for a 100x100 fixture on every CI run.
	const width, depth = 20, 35
	var previous string
	var want []SessionWorkspaceWriteResult
	var historical WorkspaceFile
	for n := 1; n <= depth; n++ {
		turn, err := s.store.BeginTurn(ctx, scope, workspaceRequest(previous, 4096), workingFence, nil)
		require.NoError(t, err)
		edits := []WorkspaceDeltaWithDeps{}
		if n == 1 {
			for i := 1; i < width; i++ {
				edits = append(edits, WorkspaceDeltaWithDeps{WorkspaceDelta: workspaceEdit(fmt.Sprint(i), "sibling")})
			}
		} else {
			edits = append(edits, WorkspaceDeltaWithDeps{WorkspaceDelta: workspaceEdit("1", fmt.Sprint(n))})
		}
		changed := n == 1 || n == depth/2 || n == depth
		if changed {
			edit := workspaceEdit("target", fmt.Sprint(n))
			edit.Path = "target.md"
			edits = append(edits, WorkspaceDeltaWithDeps{WorkspaceDelta: edit, SourceDeps: &types.WorkspaceSourceDeps{DocIDs: []string{"doc"}}})
		}
		m, err := turn.SaveWithSourceDeps(ctx, edits)
		require.NoError(t, err)
		previous = m.RevisionID
		if changed {
			target, ok := projectFile(m, "target.md")
			require.True(t, ok)
			if n == depth/2 {
				historical = target
			}
			want = append(want, fileRevision(m, target))
		}
	}
	counter := &workspaceSQLCounter{Interface: f.db.Logger}
	f.db.Logger = counter
	versions, err := s.ListVersions(ctx, scope, "target.md")
	require.NoError(t, err)
	require.Len(t, versions, 3)
	require.Equal(t, want, versions)
	t.Logf("%d files x %d revisions: %d SQL statements", width, depth, counter.queries.Load())
	require.Positive(t, counter.queries.Load())
	require.Less(t, counter.queries.Load(), int64(64))
	denied := func() {
		t.Helper()
		got, err := s.ListVersions(ctx, scope, "target.md")
		require.ErrorIs(t, err, ErrWorkspaceUnavailable)
		require.Empty(t, got)
	}
	require.NoError(t, f.db.Exec("UPDATE knowledges SET enable_status='disabled' WHERE id='doc'").Error)
	denied()
	require.NoError(t, f.db.Exec("UPDATE knowledges SET enable_status='enabled' WHERE id='doc'").Error)
	// A skipped sibling-only revision must still pass the payload and chain checks.
	var unchanged workspaceRevision
	require.NoError(t, f.db.Take(&unchanged, "scope_key=? AND sequence_no=?", workspaceScopeDigest(scope), 2).Error)
	changeRow := func(body, digest string) {
		t.Helper()
		require.NoError(t, f.db.Model(&workspaceRevision{}).Where("id=?", unchanged.ID).Updates(map[string]any{"manifest_json": body, "payload_hash": digest}).Error)
	}
	changeRow(unchanged.ManifestJSON, digestOf("broken"))
	denied()
	var broken WorkspaceCommit
	require.NoError(t, json.Unmarshal([]byte(unchanged.ManifestJSON), &broken))
	broken.ExpectedRevision = previous
	raw, err := json.Marshal(broken)
	require.NoError(t, err)
	changeRow(string(raw), workspaceDigest(raw))
	denied()
	changeRow(unchanged.ManifestJSON, unchanged.PayloadHash)
	require.NoError(t, s.store.Retire(ctx, scope, unchanged.ID))
	after, err := s.ListVersions(ctx, scope, "target.md")
	require.NoError(t, err)
	require.Equal(t, want, after)
	obj := namedProjectResource(t, f, historical.Resource)
	require.NoError(t, f.db.Model(&obj).UpdateColumn("content_hash", digestOf("wrong")).Error)
	denied()
	require.NoError(t, f.db.Model(&obj).UpdateColumn("content_hash", historical.SHA256).Error)
	require.NoError(t, f.db.Where("resource_id=? AND owner_id=?", obj.ID, want[1].RevisionID).Delete(&types.ResourceBinding{}).Error)
	denied()
}

func TestSessionWorkspaceSingleReadBudget(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	ctx := a.ctx
	s, scope, err := OpenSessionWorkspace(ctx, f.db, f.files, nil)
	require.NoError(t, err)
	turn, err := s.store.BeginTurn(ctx, scope, workspaceRequest("", 4096), workingFence, nil)
	require.NoError(t, err)
	var edits []WorkspaceDelta
	for i := 0; i < 100; i++ {
		edits = append(edits, workspaceEdit(fmt.Sprint(i), fmt.Sprintf("body-%d", i)))
	}
	m, err := turn.Save(ctx, edits)
	require.NoError(t, err)
	target := m.Files[0]
	counter := &workspaceSQLCounter{Interface: f.db.Logger}
	f.db.Logger = counter
	for _, revision := range []string{"", m.RevisionID} {
		counter.queries.Store(0)
		var got SessionWorkspaceReadResult
		if revision == "" {
			got, err = s.ReadFile(ctx, scope, target.Path, 1024)
		} else {
			got, err = s.ReadVersion(ctx, scope, target.Path, revision)
		}
		require.NoError(t, err)
		require.Equal(t, target.SHA256, workspaceDigest(got.Data))
		t.Logf("100 files, one read: %d SQL statements", counter.queries.Load())
		require.Positive(t, counter.queries.Load())
		require.Less(t, counter.queries.Load(), int64(80))
	}
	obj := namedProjectResource(t, f, target.Resource)
	require.NoError(t, f.db.Model(&obj).UpdateColumn("content_hash", digestOf("wrong")).Error)
	_, err = s.ReadFile(ctx, scope, target.Path, 1024)
	require.Error(t, err)
	require.NoError(t, f.db.Model(&obj).UpdateColumn("content_hash", target.SHA256).Error)
	require.NoError(t, f.db.Where("resource_id=? AND owner_id=?", obj.ID, m.RevisionID).Delete(&types.ResourceBinding{}).Error)
	_, err = s.ReadVersion(ctx, scope, target.Path, m.RevisionID)
	require.Error(t, err)
}

func TestSessionWorkspaceAdmissionRetry(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	ctx, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(a.ctx, true), t, f, 1, "report.md")
	defer func() { _ = turn.Abort(ctx) }()
	canceled, cancel := context.WithCancel(ctx)
	canceled = WithIMProjectSourceCheck(canceled, func(context.Context) error { cancel(); return context.Canceled })
	_, _, _, err := turn.guard.guardKind(canceled, a.session, imGuardProjectWrite)
	require.Error(t, err)
	require.Zero(t, b.starts.Load())
	_, _, done, err := turn.guard.guardKind(ctx, a.session, imGuardProjectWrite)
	require.NoError(t, err)
	done()
	require.EqualValues(t, 1, b.starts.Load())
}

func TestSessionWorkspacePinnedRead(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	ctx := a.ctx
	s, scope, err := OpenSessionWorkspace(ctx, f.db, f.files, nil)
	require.NoError(t, err)
	first, err := s.WriteFile(ctx, scope, SessionWorkspaceWriteRequest{RelPath: "notes.md", Data: []byte("old")})
	require.NoError(t, err)
	base, err := s.manifest(ctx, scope, first.RevisionID)
	require.NoError(t, err)
	d := &SessionWorkspaceFileStore{owner: &IMProjectTurn{base: base, scope: scope}, service: s}
	_, err = s.WriteFile(ctx, scope, SessionWorkspaceWriteRequest{RelPath: "notes.md", Data: []byte("new"), ExpectedSHA256: digestOf("old")})
	require.NoError(t, err)
	got, err := d.read(ctx, "notes.md", 3)
	require.NoError(t, err)
	require.Equal(t, "old", string(got.Data))
	_, err = d.read(ctx, "notes.md", 2)
	require.Error(t, err)
}

type unifiedShellBackend struct {
	*projectTurnTestContainer
	summary string
}

func (b *unifiedShellBackend) ExecIMShell(_ context.Context, _, _, command, _ string, _ time.Duration, _ map[string]string) (*sandbox.ExecuteResult, error) {
	if b.body != "two" || command != "cat /workspace/notes.md > /workspace/summary.txt" {
		return nil, fmt.Errorf("unexpected command %q or hydration %q", command, b.body)
	}
	b.summary = b.body
	return &sandbox.ExecuteResult{ExitCode: 0}, nil
}

func TestSessionWorkspaceUnifiedHybrid(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	g, _ := types.IMSandboxGrantFromContext(a.ctx)
	g.AllowShell = true
	parent := withIMSandboxFreshTurn(types.WithIMSandboxGrant(a.ctx, g), true)
	ctx, first, b, _ := openContinuityTurn(parent, t, f, 1, "notes.md")
	out, err := tools.NewWriteSandboxFileTool(first.guard, 0).Execute(ctx, []byte(`{"path":"/workspace/notes.md","content":"one"}`))
	require.NoError(t, err)
	require.True(t, out.Success, out.Error)
	m, changed, err := first.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	require.Zero(t, b.starts.Load())
	ctx, second, b, restored := openContinuityTurn(parent, t, f, 2, "notes.md")
	shell := &unifiedShellBackend{projectTurnTestContainer: b}
	second.guard.backend = shell
	out, err = tools.NewEditSandboxFileTool(second.guard).Execute(ctx, []byte(`{"path":"/workspace/notes.md","edits":[{"old_string":"one","new_string":"two"}]}`))
	require.NoError(t, err)
	require.True(t, out.Success, out.Error)
	reader := imProjectToolReader{second.guard}
	for _, dir := range []string{"", "/workspace"} {
		out, err = tools.NewListSandboxFilesTool(reader).Execute(ctx, []byte(fmt.Sprintf(`{"path":%q}`, dir)))
		require.NoError(t, err)
		require.True(t, out.Success, out.Error)
		require.Contains(t, out.Output, "notes.md")
		require.NotContains(t, out.Output, "project/")
	}
	for _, p := range []string{"/workspace/notes.md", "/workspace/project/notes.md"} {
		out, err = tools.NewReadFileTool(reader).Execute(ctx, []byte(fmt.Sprintf(`{"path":%q}`, p)))
		require.NoError(t, err)
		require.True(t, out.Success, out.Error)
		require.Equal(t, digestOf("two"), out.Data["sha256"])
	}
	old, err := second.ReadWorkspaceDelivery(ctx, "notes.md", m.RevisionID)
	require.NoError(t, err)
	require.Equal(t, "one", string(old))
	current, err := second.ReadWorkspaceDelivery(ctx, "notes.md", "")
	require.NoError(t, err)
	require.Equal(t, "two", string(current))
	require.Zero(t, b.starts.Load())
	b.inspectFn = func(context.Context, string, string) (sandbox.IMProjectSnapshot, error) {
		return sandbox.IMProjectSnapshot{Present: true, TotalBytes: 6, Files: []sandbox.IMProjectFile{
			{Path: "notes.md", SHA256: digestOf(b.body), Size: 3}, {Path: "summary.txt", SHA256: digestOf(shell.summary), Size: 3},
		}}, nil
	}
	out, err = tools.NewShellExecTool(second.guard, nil).Execute(ctx, []byte(`{"command":"cat /workspace/notes.md > /workspace/summary.txt"}`))
	require.NoError(t, err)
	require.True(t, out.Success, out.Error)
	require.Equal(t, 1, *restored)
	next, changed, err := second.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	require.Len(t, next.Files, 2)
	require.EqualValues(t, 2, next.Sequence)
	require.EqualValues(t, 1, b.starts.Load())
	require.EqualValues(t, 1, b.stops.Load())
	for _, item := range next.Files {
		require.Equal(t, digestOf("two"), item.SHA256)
	}
	require.NoError(t, second.VerifyWorkspaceDelivery(ctx, "notes.md", m.RevisionID, digestOf("one")))
	require.Error(t, second.VerifyWorkspaceDelivery(ctx, "notes.md", "", digestOf("one")))
}

func TestSessionWorkspaceUnifiedLimits(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	ctx, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(a.ctx, true), t, f, 1, "large.md")
	writer := tools.NewWriteSandboxFileTool(turn.guard, 0)
	legacy := &WorkspaceManifest{}
	legacy.Files = []WorkspaceFile{{Path: "tmp/old.log"}}
	require.True(t, hasLegacyReservedProjectPath(legacy))
	require.False(t, imPersistentTarget(ctx, "/workspace/tmp/qa.log"))
	require.True(t, imPersistentTarget(ctx, "/workspace/docs/tmp/qa.log"))
	for _, rel := range []string{"tmp/x", "project/tmp/x", "input/x", ".skills/x", "project/input/x", "project/project/x", "project/output/x", ".git/x", "output/../x", "project/../x"} {
		out, err := writer.Execute(ctx, []byte(fmt.Sprintf(`{"path":%q,"content":"no"}`, rel)))
		require.NoError(t, err)
		require.False(t, out.Success, rel)
	}
	data := "before" + strings.Repeat("a", (21<<20)-6)
	args, err := json.Marshal(map[string]string{"path": "/workspace/large.md", "content": data})
	require.NoError(t, err)
	out, err := writer.Execute(ctx, args)
	require.NoError(t, err)
	require.True(t, out.Success, out.Error)
	require.Contains(t, out.Output, "20 MiB")
	out, err = tools.NewEditSandboxFileTool(turn.guard).Execute(ctx, []byte(`{"path":"large.md","edits":[{"old_string":"before","new_string":"edited"}]}`))
	require.NoError(t, err)
	require.True(t, out.Success, out.Error)
	require.Contains(t, out.Output, "20 MiB")
	_, err = turn.guard.ReadWorkingProjectFile(ctx, a.session, "/workspace/large.md", 8<<20)
	require.Error(t, err)
	delivery, err := turn.ReadWorkspaceDelivery(ctx, "large.md", "")
	require.NoError(t, err)
	require.Len(t, delivery, 21<<20)
	m, changed, err := turn.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	require.EqualValues(t, 21<<20, m.Files[0].Size)
	require.Zero(t, b.starts.Load())
}

func TestSessionWorkspaceUnifiedDeliveryRevoked(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	require.NoError(t, f.db.Create(&types.KnowledgeBase{ID: "kb", TenantID: 7, Name: "sample"}).Error)
	require.NoError(t, f.db.Create(&types.Knowledge{ID: "doc", TenantID: 7, KnowledgeBaseID: "kb", Type: "file", EnableStatus: "enabled"}).Error)
	s, scope, err := OpenSessionWorkspace(a.ctx, f.db, f.files, nil)
	require.NoError(t, err)
	m, err := s.WriteFile(a.ctx, scope, SessionWorkspaceWriteRequest{RelPath: "note.md", Data: []byte("one"), SourceDeps: &types.WorkspaceSourceDeps{DocIDs: []string{"doc"}}})
	require.NoError(t, err)
	ctx, turn, _, _ := openContinuityTurn(withIMSandboxFreshTurn(a.ctx, true), t, f, 1, "note.md")
	defer func() { _ = turn.Abort(ctx) }()
	_, err = turn.ReadWorkspaceDelivery(ctx, "note.md", m.RevisionID)
	require.NoError(t, err)
	for _, revision := range []string{"", m.RevisionID} {
		_, err = turn.ReadWorkspaceDelivery(types.WithIMKnowledgeScope(ctx, []string{"other"}), "note.md", revision)
		require.Error(t, err)
	}
	require.NoError(t, f.db.Exec("UPDATE knowledges SET enable_status='disabled' WHERE id='doc'").Error)
	for _, revision := range []string{"", m.RevisionID} {
		_, err = turn.ReadWorkspaceDelivery(ctx, "note.md", revision)
		require.Error(t, err)
	}
}

func TestSessionWorkspaceHistoricalReceipt(t *testing.T) {
	t.Run("single", func(t *testing.T) { checkHistoricalReceipt(t, false) })
	t.Run("mixed unconfirmed stop", func(t *testing.T) { checkHistoricalReceipt(t, true) })
}

func checkHistoricalReceipt(t *testing.T, mixed bool) {
	t.Helper()
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	a.identity.Delivery = true
	parent := withIMSandboxFreshTurn(types.WithIMWorkspaceIdentity(a.ctx, a.identity), true)
	require.NoError(t, f.db.AutoMigrate(&types.MessageArtifactRecord{}))
	catalog := NewResourceCatalog(repository.NewResourceRepository(f.db))
	ctx, first, _, _ := openContinuityTurn(parent, t, f, 1, "notes.md")
	require.NoError(t, first.guard.WriteWorkingProjectFile(ctx, a.session, "/workspace/project/notes.md", []byte("old"), ""))
	v1, _, err := first.Finish(ctx)
	require.NoError(t, err)
	ctx, next, _, _ := openContinuityTurn(parent, t, f, 2, "notes.md")
	require.NoError(t, next.guard.WriteWorkingProjectFile(ctx, a.session, "/workspace/notes.md", []byte("new"), digestOf("old")))
	data, err := next.ReadWorkspaceDelivery(ctx, "notes.md", v1.RevisionID)
	require.NoError(t, err)
	require.Equal(t, "old", string(data))
	if mixed {
		track, done, err := next.grant.TurnBarrier.Begin()
		require.NoError(t, err)
		track("cleanup", func(context.Context) error { return sandbox.ErrIMStopUnconfirmed })
		done()
	}
	v2, changed, err := next.Finish(ctx)
	if mixed {
		require.ErrorIs(t, err, sandbox.ErrIMStopUnconfirmed)
	} else {
		require.NoError(t, err)
	}
	require.True(t, changed)
	require.NotNil(t, v2)
	ref, err := f.files.SaveBytes(ctx, data, 7, "download.md", false)
	require.NoError(t, err)
	require.NoError(t, catalog.Bind(ctx, ref, types.ResourceOwnerMessage, v2.TurnID, types.ResourceRelationArtifact))
	artifact := types.MessageArtifact{FileName: "notes.md", SourcePath: "/workspace/notes.md", URL: ref, ContentHash: digestOf("old"), FileSize: 3}
	var batch types.MessageArtifacts
	if mixed {
		batch = append(batch, types.MessageArtifact{FileName: "draft.txt", URL: "draft.txt", ContentHash: digestOf("hello"), FileSize: 5})
	}
	index := len(batch)
	records := types.NewMessageArtifactRecords(a.session, v2.TurnID, append(batch, artifact))
	require.NoError(t, f.db.Create(&records).Error)
	require.Error(t, next.manager.VerifyWorkspaceCopies(ctx, v2.TurnID))
	require.Error(t, next.BindWorkspaceDelivery(ctx, "notes.md", "", v2.TurnID, index, artifact))
	require.NoError(t, next.BindWorkspaceDelivery(ctx, "notes.md", v1.RevisionID, v2.TurnID, index, artifact))
	require.NoError(t, next.manager.VerifyWorkspaceCopies(ctx, v2.TurnID))
	var link workspaceDelivery
	require.NoError(t, f.db.Where("message_id=?", v2.TurnID).Take(&link).Error)
	require.Equal(t, index, link.ArtifactIndex)
	require.Equal(t, v1.RevisionID, link.RevisionID)
	require.Equal(t, artifact.ContentHash, link.ArtifactSHA256)
	// Compatibility with previously persisted revision URIs, including
	// rejection of an otherwise valid URI naming a different revision.
	for _, revision := range []string{v1.RevisionID, v2.RevisionID} {
		require.NoError(t, f.db.Model(&records[index]).Update("source_path", "workspace-version://"+revision+"/notes.md").Error)
		err := next.manager.VerifyWorkspaceCopies(ctx, v2.TurnID)
		require.Equal(t, revision == v1.RevisionID, err == nil)
	}
}

func TestSessionWorkspaceCurrentCopyRequiresExactBinding(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	a.identity.Delivery = true
	parent := withIMSandboxFreshTurn(types.WithIMWorkspaceIdentity(a.ctx, a.identity), true)
	require.NoError(t, f.db.AutoMigrate(&types.MessageArtifactRecord{}))
	ctx, turn, _, _ := openContinuityTurn(parent, t, f, 1, "notes.md")
	body := []byte("new")
	require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, "/workspace/notes.md", body, ""))
	head, _, err := turn.Finish(ctx)
	require.NoError(t, err)
	ref, err := f.files.SaveBytes(ctx, body, 7, "download.md", false)
	require.NoError(t, err)
	catalog := NewResourceCatalog(repository.NewResourceRepository(f.db))
	require.NoError(t, catalog.Bind(ctx, ref, types.ResourceOwnerMessage, head.TurnID, types.ResourceRelationArtifact))
	artifact := types.MessageArtifact{FileName: "notes.md", SourcePath: "/workspace/notes.md", URL: ref, ContentHash: digestOf("new"), FileSize: 3}
	records := types.NewMessageArtifactRecords(a.session, head.TurnID, types.MessageArtifacts{artifact})
	tx := f.db.WithContext(ctx).Begin()
	require.NoError(t, tx.Create(&records).Error)
	require.NoError(t, turn.BindWorkspaceDeliveryTx(ctx, tx, "notes.md", "", head.TurnID, 0, artifact))
	var links int64
	require.NoError(t, tx.Model(&workspaceDelivery{}).Count(&links).Error)
	require.EqualValues(t, 1, links)
	require.NoError(t, tx.Rollback().Error)
	require.NoError(t, f.db.Model(&workspaceDelivery{}).Count(&links).Error)
	require.Zero(t, links)
	require.NoError(t, f.db.Create(&records).Error)
	verify := func() error { return turn.manager.VerifyWorkspaceCopies(ctx, head.TurnID) }
	require.ErrorIs(t, verify(), ErrWorkspaceUnavailable)
	require.ErrorIs(t, turn.BindWorkspaceDeliveryTx(ctx, f.db, "notes.md", "", head.TurnID, 0, artifact), ErrWorkspaceConflict)
	require.NoError(t, turn.BindWorkspaceDelivery(ctx, "notes.md", "", head.TurnID, 0, artifact))
	require.NoError(t, verify())
	grant, _ := types.IMSandboxGrantFromContext(ctx)
	grant.Revalidate = func(context.Context) error { return types.ErrIMSandboxDenied }
	require.Error(t, turn.manager.VerifyWorkspaceCopies(types.WithIMSandboxGrant(ctx, grant), head.TurnID))
	for column, value := range map[string]any{"position": 1, "source_path": "workspace-version://other/notes.md", "content_hash": digestOf("other")} {
		tx := f.db.Begin()
		require.NoError(t, tx.Model(&types.MessageArtifactRecord{}).Where("message_id = ?", head.TurnID).Update(column, value).Error)
		manager := &IMProjectTurnManager{db: tx, files: f.files}
		require.ErrorIs(t, manager.VerifyWorkspaceCopies(ctx, head.TurnID), ErrWorkspaceUnavailable, column)
		require.NoError(t, tx.Rollback().Error)
	}
}

type legacyTurnBackend struct {
	*projectTurnTestContainer
	files map[string]string
}

func (*legacyTurnBackend) PrepareIMWorkspace(context.Context, string, string) error {
	return errors.New("legacy sessions cannot install the unified alias")
}

func (b *legacyTurnBackend) ReadWorkingProjectFile(ctx context.Context, _, file string, limit int64) ([]byte, error) {
	data, ok := b.files[file]
	if !ok || !sandbox.LegacyIMProject(ctx) || int64(len(data)) > limit {
		return nil, ErrWorkspaceUnavailable
	}
	return []byte(data), nil
}

func (b *legacyTurnBackend) WriteWorkingProjectFile(ctx context.Context, _, file string, data []byte, previous string) error {
	if !sandbox.LegacyIMProject(ctx) || digestOf(b.files[file]) != previous {
		return ErrWorkspaceConflict
	}
	b.files[file] = string(data)
	return nil
}

func (b *legacyTurnBackend) ListIMSessionFiles(ctx context.Context, _, dir string) ([]sandbox.RemoteDirEntry, error) {
	if !sandbox.LegacyIMProject(ctx) {
		return nil, ErrWorkspaceUnavailable
	}
	var out []sandbox.RemoteDirEntry
	for name, data := range b.files {
		if strings.HasPrefix(name, dir+"/") {
			out = append(out, sandbox.RemoteDirEntry{Path: name, Type: sandbox.RemoteEntryFile, Size: int64(len(data))})
		}
	}
	return out, nil
}

func (b *legacyTurnBackend) StatSessionFile(_ context.Context, _, file string) (*sandbox.RemoteStatEntry, error) {
	body, ok := b.files[file]
	if !ok || strings.HasPrefix(file, projectRoot+"/") {
		return nil, ErrWorkspaceUnavailable
	}
	return &sandbox.RemoteStatEntry{Type: sandbox.RemoteEntryFile, Path: file, Size: int64(len(body))}, nil
}

func (b *legacyTurnBackend) ReadSessionFileBounded(_ context.Context, _, file string, limit int64) ([]byte, error) {
	data, ok := b.files[file]
	if !ok || int64(len(data)) > limit || strings.HasPrefix(file, projectRoot+"/") {
		return nil, ErrWorkspaceUnavailable
	}
	return []byte(data), nil
}

func (b *legacyTurnBackend) WriteSessionWorkspaceFileIfMatch(_ context.Context, _, file string, data []byte, previous string) error {
	if strings.HasPrefix(file, projectRoot+"/") || previous != "" && previous != digestOf(b.files[file]) {
		return ErrWorkspaceConflict
	}
	b.files[file] = string(data)
	return nil
}

func (b *legacyTurnBackend) ExecIMShell(ctx context.Context, _, _, command, _ string, _ time.Duration, _ map[string]string) (*sandbox.ExecuteResult, error) {
	if !sandbox.LegacyIMProject(ctx) || command != "cat /workspace/notes.md /workspace/project/notes.md" {
		return nil, ErrWorkspaceConflict
	}
	return &sandbox.ExecuteResult{Stdout: b.files["/workspace/notes.md"] + " " + b.files[projectRoot+"/notes.md"]}, nil
}

func TestSessionWorkspaceLegacyReservedHydration(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	a.identity.Delivery = true
	a.ctx = types.WithIMWorkspaceIdentity(a.ctx, a.identity)
	g, _ := types.IMSandboxGrantFromContext(a.ctx)
	g.AllowShell = true
	parent := types.WithIMSandboxGrant(a.ctx, g)
	service, scope, err := OpenSessionWorkspace(parent, f.db, f.files, nil)
	require.NoError(t, err)
	seed, err := service.store.BeginTurn(parent, scope, workspaceRequest("", 4096), workingFence, nil)
	require.NoError(t, err)
	report, csv := workspaceEdit("report", "old"), workspaceEdit("csv", "one")
	report.Path, csv.Path = "output/report.pdf", "input/data.csv"
	base, err := seed.Save(parent, []WorkspaceDelta{report, csv})
	require.NoError(t, err)
	require.True(t, hasLegacyReservedProjectPath(base))
	ctx, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(parent, true), t, f, 1, "")
	require.True(t, sandbox.LegacyIMProject(ctx))
	backend := &legacyTurnBackend{b, map[string]string{}}
	turn.guard.backend = backend
	b.restoreFn = func(call context.Context, _, _, rel, hash string, size int64, src io.Reader) error {
		body, err := io.ReadAll(src)
		if err != nil || !sandbox.LegacyIMProject(call) || int64(len(body)) != size || workspaceDigest(body) != hash {
			return ErrWorkspaceUnavailable
		}
		backend.files[projectRoot+"/"+rel] = string(body)
		return nil
	}
	b.inspectFn = func(call context.Context, _, _ string) (sandbox.IMProjectSnapshot, error) {
		if !sandbox.LegacyIMProject(call) {
			return sandbox.IMProjectSnapshot{}, ErrWorkspaceUnavailable
		}
		snapshot := sandbox.IMProjectSnapshot{Present: true}
		for _, rel := range []string{csv.Path, "notes.md", report.Path} {
			body := backend.files[projectRoot+"/"+rel]
			snapshot.Files = append(snapshot.Files, sandbox.IMProjectFile{Path: rel, SHA256: digestOf(body), Size: int64(len(body))})
			snapshot.TotalBytes += int64(len(body))
		}
		return snapshot, nil
	}
	b.readFn = func(call context.Context, _, _, rel, _ string, _, limit int64) ([]byte, error) {
		return backend.ReadWorkingProjectFile(call, a.session, projectRoot+"/"+rel, limit)
	}
	reader := imProjectToolReader{turn.guard}
	checkFiles := func() {
		t.Helper()
		for _, rel := range []string{csv.Path, report.Path} {
			out, err := tools.NewReadFileTool(reader).Execute(ctx, []byte(fmt.Sprintf(`{"path":"/workspace/project/%s"}`, rel)))
			require.NoError(t, err)
			require.True(t, out.Success, out.Error)
		}
		items, err := reader.ListSessionFiles(ctx, a.session, projectRoot)
		require.NoError(t, err)
		require.Len(t, items, 3)
		require.Equal(t, "input", items[0].Name)
		require.Equal(t, "notes.md", items[1].Name)
		require.Equal(t, "output", items[2].Name)
	}
	writer := tools.NewWriteSandboxFileTool(turn.guard, 0)
	saved, err := writer.Execute(ctx, []byte(`{"path":"/workspace/project/notes.md","content":"persistent"}`))
	require.NoError(t, err)
	require.True(t, saved.Success, saved.Error)
	checkFiles()
	require.Error(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, projectRoot+"/input/new.md", []byte("no"), ""))
	require.Error(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, "/workspace/input/data.csv", []byte("no"), ""))
	edit := tools.NewEditSandboxFileTool(turn.guard)
	result, err := edit.Execute(ctx, []byte(`{"path":"/workspace/project/input/data.csv","edits":[{"old_string":"one","new_string":"two"}]}`))
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	require.Zero(t, b.starts.Load())
	temp, err := writer.Execute(ctx, []byte(`{"path":"/workspace/notes.md","content":"temporary"}`))
	require.NoError(t, err)
	require.True(t, temp.Success, temp.Error)
	require.EqualValues(t, 1, b.starts.Load())
	require.Equal(t, map[string]string{projectRoot + "/input/data.csv": "two", projectRoot + "/output/report.pdf": "old", projectRoot + "/notes.md": "persistent", "/workspace/notes.md": "temporary"}, backend.files)
	checkFiles()
	root, err := reader.ListSessionFiles(ctx, a.session, "/workspace")
	require.NoError(t, err)
	require.Len(t, root, 2)
	require.Equal(t, "notes.md", root[0].Name)
	require.Equal(t, "project", root[1].Name)
	for file, body := range map[string]string{"/workspace/notes.md": "temporary", projectRoot + "/notes.md": "persistent"} {
		out, err := tools.NewReadFileTool(reader).Execute(ctx, []byte(fmt.Sprintf(`{"path":%q}`, file)))
		require.NoError(t, err)
		require.True(t, out.Success, out.Error)
		require.Equal(t, digestOf(body), out.Data["sha256"])
		out, err = edit.Execute(ctx, []byte(fmt.Sprintf(`{"path":%q,"edits":[{"old_string":%q,"new_string":%q}]}`, file, body, body+"-edited")))
		require.NoError(t, err)
		require.True(t, out.Success, out.Error)
	}
	shell, err := tools.NewShellExecTool(turn.guard, nil).Execute(ctx, []byte(`{"command":"cat /workspace/notes.md /workspace/project/notes.md"}`))
	require.NoError(t, err)
	require.True(t, shell.Success, shell.Error)
	require.Contains(t, shell.Output, "temporary-edited persistent-edited")
	_, err = turn.guard.ReadWorkingProjectFile(ctx, a.session, "/workspace/notes.md", 64)
	require.Error(t, err)
	require.Error(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, "/workspace/notes.md", []byte("blocked"), ""))
	result, err = edit.Execute(ctx, []byte(`{"path":"/workspace/project/output/report.pdf","edits":[{"old_string":"old","new_string":"new"}]}`))
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	next, changed, err := turn.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	require.EqualValues(t, 1, b.stops.Load())
	for rel, body := range map[string]string{csv.Path: "two", report.Path: "new", "notes.md": "persistent-edited"} {
		file, ok := projectFile(next, rel)
		require.True(t, ok)
		require.Equal(t, digestOf(body), file.SHA256)
	}
	require.NoError(t, f.db.AutoMigrate(&types.MessageArtifactRecord{}))
	ref, err := f.files.SaveBytes(ctx, []byte("new"), 7, "report.pdf", false)
	require.NoError(t, err)
	catalog := NewResourceCatalog(repository.NewResourceRepository(f.db))
	require.NoError(t, catalog.Bind(ctx, ref, types.ResourceOwnerMessage, next.TurnID, types.ResourceRelationArtifact))
	artifact := types.MessageArtifact{FileName: "report.pdf", SourcePath: "/workspace/project/output/report.pdf", URL: ref, ContentHash: digestOf("new"), FileSize: 3}
	rows := types.NewMessageArtifactRecords(a.session, next.TurnID, types.MessageArtifacts{artifact})
	require.NoError(t, f.db.Create(&rows).Error)
	require.Error(t, turn.manager.VerifyWorkspaceCopies(ctx, next.TurnID))
	require.NoError(t, turn.BindWorkspaceDelivery(ctx, report.Path, "", next.TurnID, 0, artifact))
	require.NoError(t, turn.manager.VerifyWorkspaceCopies(ctx, next.TurnID))
}

func TestSessionWorkspaceListSandboxVersions(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	require.NoError(t, f.db.Create(&types.KnowledgeBase{ID: "kb", TenantID: 7, Name: "sample"}).Error)
	require.NoError(t, f.db.Create(&types.Knowledge{ID: "doc", TenantID: 7, KnowledgeBaseID: "kb", Type: "file", EnableStatus: "enabled"}).Error)
	service, scope, err := OpenSessionWorkspace(a.ctx, f.db, f.files, nil)
	require.NoError(t, err)
	write := func(body string) string {
		v, err := service.WriteFile(a.ctx, scope, SessionWorkspaceWriteRequest{RelPath: "notes.md", Data: []byte(body), SourceDeps: &types.WorkspaceSourceDeps{DocIDs: []string{"doc"}}})
		require.NoError(t, err)
		return v.RevisionID
	}
	first, second := write("v1"), write("v2")
	ctx, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(a.ctx, true), t, f, 1, "notes.md")
	defer func() { _ = turn.Abort(ctx) }()
	list := tools.NewListSandboxFilesTool(imProjectToolReader{turn.guard})
	args := []byte(`{"path":"/workspace/notes.md","include_versions":true}`)
	out, err := list.Execute(ctx, args)
	require.NoError(t, err)
	require.True(t, out.Success, out.Error)
	var page struct {
		Versions []sandbox.IMWorkspaceVersion `json:"versions"`
	}
	require.NoError(t, json.Unmarshal([]byte(out.Output), &page))
	require.Len(t, page.Versions, 2)
	require.Equal(t, false, out.Data["truncated"])
	require.Equal(t, 2, out.Data["total_versions"])
	require.Equal(t, 2, page.Versions[0].FileVersion)
	require.Equal(t, 1, page.Versions[1].FileVersion)
	require.Equal(t, second, page.Versions[0].RevisionID)
	require.Equal(t, first, page.Versions[1].RevisionID)
	data, err := turn.ReadWorkspaceDelivery(ctx, "notes.md", page.Versions[1].RevisionID)
	require.NoError(t, err)
	require.Equal(t, "v1", string(data))
	out, err = list.Execute(ctx, []byte(`{"path":"project/notes.md","include_versions":true,"max_entries":1}`))
	require.NoError(t, err)
	require.Contains(t, out.Output, second)
	require.NotContains(t, out.Output, first)
	require.Equal(t, true, out.Data["truncated"])
	require.Equal(t, 2, out.Data["total_versions"])
	require.NoError(t, f.db.Exec("UPDATE knowledges SET enable_status='disabled' WHERE id='doc'").Error)
	out, err = list.Execute(ctx, args)
	require.NoError(t, err)
	require.False(t, out.Success)
	require.NotContains(t, out.Output, first)
	require.Empty(t, out.Data)
	require.Zero(t, b.starts.Load())
}

func TestSessionWorkspaceDeliverySQLBudget(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	ctx, turn, _, _ := openContinuityTurn(withIMSandboxFreshTurn(a.ctx, true), t, f, 1, "")
	for i := range 24 {
		name := fmt.Sprintf("doc-%02d.md", i)
		require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, "/workspace/"+name, []byte(name), ""))
	}
	m, changed, err := turn.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	counter := &workspaceSQLCounter{Interface: f.db.Logger}
	f.db.Logger = counter
	for _, file := range m.Files {
		require.NoError(t, turn.VerifyWorkspaceDelivery(ctx, file.Path, "", file.SHA256))
	}
	t.Logf("%d attachment checks: %d SQL statements", len(m.Files), counter.queries.Load())
	require.Positive(t, counter.queries.Load())
	require.Less(t, counter.queries.Load(), int64(90*len(m.Files)))
	target := namedProjectResource(t, f, m.Files[0].Resource)
	require.NoError(t, f.db.Model(&target).UpdateColumn("content_hash", digestOf("changed")).Error)
	require.Error(t, turn.VerifyWorkspaceDelivery(ctx, m.Files[0].Path, "", m.Files[0].SHA256))
}

func TestSessionWorkspaceBatchHistoricalVerification(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	a.identity.Delivery = true
	parent := withIMSandboxFreshTurn(types.WithIMWorkspaceIdentity(a.ctx, a.identity), true)
	ctx, first, _, _ := openContinuityTurn(parent, t, f, 1, "")
	const members = 8
	write := func(turn *IMProjectTurn, name, content string) {
		t.Helper()
		require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, "/workspace/"+name, []byte(content), ""))
	}
	for i := range members {
		name := fmt.Sprintf("file-%02d.md", i)
		write(first, name, name)
	}
	write(first, "large.bin", strings.Repeat("x", 2<<20))
	old, _, err := first.Finish(ctx)
	require.NoError(t, err)
	ctx, next, _, _ := openContinuityTurn(parent, t, f, 2, "")
	write(next, "large.bin", "short")
	head, _, err := next.Finish(ctx)
	require.NoError(t, err)
	var links []workspaceDelivery
	for i := range members {
		name := fmt.Sprintf("file-%02d.md", i)
		links = append(links, workspaceDelivery{ScopeKey: workspaceScopeDigest(next.scope), RevisionID: old.RevisionID, MessageID: head.TurnID, ArtifactIndex: i, ArtifactSHA256: digestOf(name)})
	}
	require.NoError(t, f.db.Create(&links).Error)
	meter := &meteredWorkspaceFiles{FileService: f.files, workspaceDriver: f.files.(workspaceDriver)}
	next.manager.files = meter
	verify := func() error { return next.manager.VerifyOutputRevision(ctx, head.RevisionID, head.TurnID, true, false) }
	require.NoError(t, verify())
	t.Logf("%d historical members, %d object reads, %d bytes", members, meter.cost.Reads, meter.cost.ReadBytes)
	require.Less(t, meter.cost.ReadBytes, int64(1024))
	require.LessOrEqual(t, meter.cost.Reads, len(head.Files)+members)
	require.NoError(t, f.db.Model(&workspaceDelivery{}).Where("message_id=? AND artifact_index=?", head.TurnID, 0).UpdateColumn("artifact_sha256", digestOf("absent")).Error)
	require.Error(t, verify())
}

type workDirBackend struct {
	*projectTurnTestContainer
	dirs []string
}

func (b *workDirBackend) ExecIMShell(ctx context.Context, _, _, _, dir string, _ time.Duration, _ map[string]string) (*sandbox.ExecuteResult, error) {
	b.dirs = append(b.dirs, dir)
	if !sandbox.LegacyIMProject(ctx) && (dir == projectRoot || strings.HasPrefix(dir, projectRoot+"/")) {
		return nil, errors.New("workspace bootstrap refuses symlinks")
	}
	return &sandbox.ExecuteResult{Stdout: dir}, nil
}

func TestIMProjectShellWorkingDirectory(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy=%t", legacy), func(t *testing.T) {
			f := newIMWorkspaceTestFixture(t)
			a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
			g, _ := types.IMSandboxGrantFromContext(a.ctx)
			g.AllowShell = true
			parent := types.WithIMSandboxGrant(a.ctx, g)
			if legacy {
				service, scope, err := OpenSessionWorkspace(parent, f.db, f.files, nil)
				require.NoError(t, err)
				seed, err := service.store.BeginTurn(parent, scope, workspaceRequest("", 4096), workingFence, nil)
				require.NoError(t, err)
				input := workspaceEdit("input", "old")
				input.Path = "input/old.txt"
				_, err = seed.Save(parent, []WorkspaceDelta{input})
				require.NoError(t, err)
			}
			ctx, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(parent, true), t, f, 1, "input/old.txt")
			defer func() { _ = turn.Abort(ctx) }()
			backend := &workDirBackend{projectTurnTestContainer: b}
			turn.guard.backend = backend
			registry := tools.NewToolRegistry()
			(&agentService{}).registerSandboxShellTool(ctx, registry, turn.guard, &types.AgentConfig{}, tools.HostApprovals{})
			tool, err := registry.GetTool(tools.ToolShellExec)
			require.NoError(t, err)
			if !legacy {
				for _, raw := range []string{"/workspace/project/../input", "project/sub/../../input"} {
					out, err := tool.Execute(ctx, []byte(fmt.Sprintf(`{"command":"pwd","work_dir":%q}`, raw)))
					require.NoError(t, err)
					require.False(t, out.Success)
				}
				require.Zero(t, b.starts.Load())
			}
			for _, dir := range []string{projectRoot, projectRoot + "/sub", "/workspace/project-other", "/tmp"} {
				result, err := tool.Execute(ctx, []byte(fmt.Sprintf(`{"command":"pwd","work_dir":%q}`, dir)))
				require.NoError(t, err)
				require.True(t, result.Success, result.Error)
			}
			root := "/workspace"
			if legacy {
				root = projectRoot
			}
			require.Equal(t, []string{root, root + "/sub", "/workspace/project-other", "/tmp"}, backend.dirs)
			require.EqualValues(t, 1, b.starts.Load())
			require.Zero(t, b.stops.Load())
			if !legacy {
				_, err := turn.guard.ExecShellCommand(ctx, a.session, "pwd", projectRoot+"/../input", time.Second, nil)
				require.Error(t, err)
				require.Len(t, backend.dirs, 4)
			}
		})
	}
}

func TestSessionWorkspaceDeliveryReadsExactRevision(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	service, scope, err := OpenSessionWorkspace(a.ctx, f.db, f.files, nil)
	require.NoError(t, err)
	write := func(body string) string {
		v, err := service.WriteFile(a.ctx, scope, SessionWorkspaceWriteRequest{RelPath: "report.md", Data: []byte(body)})
		require.NoError(t, err)
		return v.RevisionID
	}
	v1, v2 := write("first"), write("second")
	ctx, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(a.ctx, true), t, f, 1, "report.md")
	defer func() { _ = turn.Abort(ctx) }()
	check := func(rev, want string) {
		t.Helper()
		data, err := turn.ReadWorkspaceDelivery(ctx, "report.md", rev)
		if want == "" {
			require.Error(t, err)
			require.Empty(t, data)
			return
		}
		require.NoError(t, err)
		require.Equal(t, want, string(data))
	}
	check("missing-revision", "")
	check(v1, "first")
	check(v2, "second")
	check("", "second")
	require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, a.session, "/workspace/report.md", []byte("pending"), digestOf("second")))
	check(v2, "second")
	check(v1, "first")
	check("missing-revision", "")
	check("", "pending")
	require.Zero(t, b.starts.Load())
	_, _, done, err := turn.guard.guardKind(ctx, a.session, imGuardProjectWrite)
	require.NoError(t, err)
	done()
	b.body = "shell"
	check(v2, "second")
	check(v1, "first")
	check("missing-revision", "")
	check("", "shell")
	require.NoError(t, turn.Abort(ctx))
	check(v1, "")
}

func TestSessionWorkspaceFileVersionWindow(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	service, scope, err := OpenSessionWorkspace(a.ctx, f.db, f.files, nil)
	require.NoError(t, err)
	var revisions []string
	for version := 1; version <= 12; version++ {
		for _, name := range []string{"other.txt", "notes.md"} {
			result, err := service.WriteFile(a.ctx, scope, SessionWorkspaceWriteRequest{RelPath: name, Data: []byte(fmt.Sprintf("%s-v%d", name, version))})
			require.NoError(t, err)
			if name == "notes.md" {
				revisions = append(revisions, result.RevisionID)
			}
		}
	}
	ctx, turn, b, _ := openContinuityTurn(withIMSandboxFreshTurn(a.ctx, true), t, f, 1, "notes.md")
	defer func() { _ = turn.Abort(ctx) }()
	out, err := tools.NewListSandboxFilesTool(imProjectToolReader{turn.guard}).Execute(ctx, []byte(`{"path":"/workspace/notes.md","include_versions":true}`))
	require.NoError(t, err)
	require.True(t, out.Success, out.Error)
	var page struct {
		Truncated bool `json:"truncated"`
		Total     int  `json:"total_versions"`
		Versions  []struct {
			Number   int    `json:"file_version"`
			Total    int    `json:"total_versions"`
			Revision string `json:"workspace_revision"`
			Sequence int    `json:"sequence"`
		} `json:"versions"`
	}
	require.NoError(t, json.Unmarshal([]byte(out.Output), &page))
	require.True(t, page.Truncated)
	require.Equal(t, 12, page.Total)
	require.Equal(t, true, out.Data["truncated"])
	require.Len(t, page.Versions, 10)
	for i, v := range page.Versions {
		number := 12 - i
		require.Equal(t, number, v.Number)
		require.Equal(t, 12, v.Total)
		require.Equal(t, 2*number, v.Sequence)
		require.Equal(t, revisions[number-1], v.Revision)
	}
	require.Zero(t, b.starts.Load())
}

func TestSessionWorkspacePrunedVersionNumber(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	a := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	service, scope, err := OpenSessionWorkspace(a.ctx, f.db, f.files, nil)
	require.NoError(t, err)
	write := func(data string) string {
		v, err := service.WriteFile(a.ctx, scope, SessionWorkspaceWriteRequest{RelPath: "notes.md", Data: []byte(data)})
		require.NoError(t, err)
		return v.RevisionID
	}
	first, second := write("one"), write("two")
	require.NoError(t, service.store.Retire(a.ctx, scope, first))
	ctx, turn, _, _ := openContinuityTurn(withIMSandboxFreshTurn(a.ctx, true), t, f, 1, "notes.md")
	defer func() { _ = turn.Abort(ctx) }()
	list := tools.NewListSandboxFilesTool(imProjectToolReader{turn.guard})
	out, err := list.Execute(ctx, []byte(`{"path":"notes.md","include_versions":true}`))
	require.NoError(t, err)
	require.True(t, out.Success, out.Error)
	require.NotContains(t, out.Output, "file_version")
	require.Equal(t, true, out.Data["truncated"])
	require.Equal(t, true, out.Data["history_incomplete"])
	var page struct {
		Versions []struct {
			Revision    string `json:"workspace_revision"`
			FileVersion int    `json:"file_version"`
			Incomplete  bool   `json:"history_incomplete"`
		} `json:"versions"`
	}
	require.NoError(t, json.Unmarshal([]byte(out.Output), &page))
	require.Len(t, page.Versions, 1)
	require.Equal(t, second, page.Versions[0].Revision)
	require.True(t, page.Versions[0].Incomplete)
	require.Zero(t, page.Versions[0].FileVersion)
	data, err := turn.ReadWorkspaceDelivery(ctx, "notes.md", second)
	require.NoError(t, err)
	require.Equal(t, "two", string(data))
}

func TestSessionWorkspaceRestoreRevision(t *testing.T) {
	ctx, _, _, w := webToolsFixture(t)
	ws, sc := w.ws, w.ws.scope
	write := func(body string) SessionWorkspaceWriteResult {
		v, err := ws.WriteFile(ctx, sc, SessionWorkspaceWriteRequest{RelPath: "a.md", Data: []byte(body)})
		require.NoError(t, err)
		return v
	}
	one := write("one")
	two := write("two")
	old, err := ws.RestoreRevision(ctx, sc, one.RevisionID)
	require.NoError(t, err)
	require.NotEqual(t, one.RevisionID, old.RevisionID)
	require.Equal(t, two.RevisionID, old.ExpectedRevision)
	require.Equal(t, one.SHA256, old.Files[0].SHA256)
	empty, err := ws.RestoreRevision(ctx, sc, "")
	require.NoError(t, err)
	require.Empty(t, empty.Files)
	require.True(t, empty.EmptyReset)
	again, err := ws.RestoreRevision(ctx, sc, "")
	require.NoError(t, err)
	require.Equal(t, empty.RevisionID, again.RevisionID)
	write("three")
	history, err := ws.ListVersions(ctx, sc, "a.md")
	require.NoError(t, err)
	require.Len(t, history, 4)
	for i, v := range []string{"one", "two", "one", "three"} {
		require.Equal(t, digestOf(v), history[i].SHA256)
	}
}

func TestSessionWorkspaceVerifyRestoreReadOnly(t *testing.T) {
	ctx, _, _, w := webToolsFixture(t)
	ws, scope := w.ws, w.ws.scope
	v, err := ws.WriteFile(ctx, scope, SessionWorkspaceWriteRequest{RelPath: "a.md", Data: []byte("v1")})
	require.NoError(t, err)
	head, err := ws.WriteFile(ctx, scope, SessionWorkspaceWriteRequest{RelPath: "a.md", Data: []byte("v2")})
	require.NoError(t, err)
	for _, target := range []string{v.RevisionID, ""} {
		require.NoError(t, ws.VerifyRestore(ctx, scope, target))
		require.Error(t, ws.VerifyRestore(types.WithAccessLevel(ctx, types.AssistantAccessReadOnly), scope, target))
		current, err := ws.manifest(ctx, scope, "")
		require.NoError(t, err)
		require.Equal(t, head.RevisionID, current.RevisionID)
		require.Equal(t, head.Sequence, current.Sequence)
	}
}
