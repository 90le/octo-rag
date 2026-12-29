package service

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type draftReadFiles struct {
	interfaces.FileService
	workspaceDriver
	imWorkspaceFreeBytes
	onClose func()
}

func (f draftReadFiles) GetFile(ctx context.Context, path string) (io.ReadCloser, error) {
	r, err := f.FileService.GetFile(ctx, path)
	if err != nil {
		return nil, err
	}
	return draftReadCloser{r, f.onClose}, nil
}

type draftReadCloser struct {
	io.ReadCloser
	onClose func()
}

func (r draftReadCloser) Close() error {
	err := r.ReadCloser.Close()
	r.onClose()
	return err
}

func TestWorkspaceDraftWeb(t *testing.T) {
	db, ctx, files, _ := workspaceAccessFixture(t)
	require.NoError(t, db.AutoMigrate(&types.KnowledgeBase{}, &types.Knowledge{}))
	kb := &types.KnowledgeBase{ID: "kb", TenantID: 7, Name: "Reports", CreatorID: "operator"}
	require.NoError(t, db.Create(kb).Error)
	require.NoError(t, db.Create(&types.Knowledge{ID: "source", TenantID: 7, KnowledgeBaseID: kb.ID, Type: "file", EnableStatus: "enabled"}).Error)
	require.NoError(t, db.Create(&types.KnowledgeBase{ID: "other", TenantID: 7, Name: "Other", CreatorID: "another"}).Error)
	repo := &createKnowledgeFileRepoStub{}
	svc := WorkspaceDraftService{DB: db, Files: files, Knowledge: &knowledgeService{
		repo: repo, kbService: &createKnowledgeFileKBServiceStub{kb: kb}, fileSvc: files,
	}}
	ws, scope, err := OpenSessionWorkspace(ctx, db, files, nil)
	require.NoError(t, err)
	const rel = "dir/报告.md"
	const body = "# 初稿\r\n正文\n"
	v1, err := ws.WriteFile(ctx, scope, SessionWorkspaceWriteRequest{RelPath: rel, Data: []byte(body), SourceDeps: &types.WorkspaceSourceDeps{DocIDs: []string{"source"}}})
	require.NoError(t, err)
	_, err = svc.PreviewWorkspaceDraftSubmission(ctx, "other", rel, "", "")
	require.ErrorIs(t, err, access.ErrForbidden)
	latest, err := svc.PreviewWorkspaceDraftSubmission(ctx, kb.ID, "/workspace/project/"+rel, "", "")
	require.NoError(t, err)
	require.Equal(t, rel, latest.RelPath)
	require.Equal(t, "报告", latest.Title)
	require.Equal(t, v1.VersionID, latest.VersionID)
	require.Equal(t, v1.SHA256, latest.SHA256)
	require.EqualValues(t, len(body), latest.Size)
	for _, revoke := range []bool{false, true} {
		pending, err := svc.PreviewWorkspaceDraftSubmission(ctx, kb.ID, rel, "", "")
		require.NoError(t, err)
		svc.Files = draftReadFiles{files, files.(workspaceDriver), files.(imWorkspaceFreeBytes), func() {
			if revoke {
				require.NoError(t, db.Model(kb).UpdateColumn("creator_id", "other").Error)
			} else {
				require.NoError(t, db.Model(kb).UpdateColumn("updated_at", kb.UpdatedAt.Add(time.Second)).Error)
			}
		}}
		_, err = svc.SubmitWorkspaceFileAsDraft(ctx, pending, v1.SHA256)
		require.Error(t, err)
		require.Zero(t, repo.createCalls)
		svc.Files = files
		require.NoError(t, db.Model(kb).UpdateColumn("creator_id", "operator").Error)
	}
	latest, err = svc.PreviewWorkspaceDraftSubmission(ctx, kb.ID, rel, "", "")
	require.NoError(t, err)
	// Advance the project after StageFile verified the old bytes, before the KB write.
	advanced := false
	svc.Files = draftReadFiles{files, files.(workspaceDriver), files.(imWorkspaceFreeBytes), func() {
		_, e := ws.WriteFile(ctx, scope, SessionWorkspaceWriteRequest{RelPath: rel, Data: []byte("new"), ExpectedSHA256: v1.SHA256})
		require.NoError(t, e)
		advanced = true
	}}
	_, err = svc.SubmitWorkspaceFileAsDraft(ctx, latest, v1.SHA256)
	require.True(t, advanced)
	require.ErrorIs(t, err, ErrWorkspaceConflict)
	require.Zero(t, repo.createCalls)
	svc.Files = files
	preview, err := svc.PreviewWorkspaceDraftSubmission(ctx, kb.ID, "/workspace/"+rel, v1.RevisionID, "")
	require.NoError(t, err)
	for _, sha := range []string{"", digestOf("new")} {
		_, err = svc.SubmitWorkspaceFileAsDraft(ctx, preview, sha)
		require.Error(t, err)
	}
	viewer := context.WithValue(ctx, types.TenantRoleContextKey, types.TenantRoleViewer)
	_, err = svc.PreviewWorkspaceDraftSubmission(viewer, kb.ID, rel, "", "")
	require.ErrorIs(t, err, access.ErrForbidden)
	_, err = svc.SubmitWorkspaceFileAsDraft(types.WithSessionID(ctx, "other"), preview, v1.SHA256)
	require.ErrorIs(t, err, access.ErrForbidden)
	_, err = svc.SubmitWorkspaceFileAsDraft(ctx, &WorkspaceDraftPreview{WorkspaceDraftContent: preview.WorkspaceDraftContent}, v1.SHA256)
	require.ErrorIs(t, err, access.ErrForbidden)
	require.NoError(t, db.Model(&types.Knowledge{}).Where("id=?", "source").UpdateColumn("enable_status", "disabled").Error)
	_, err = svc.SubmitWorkspaceFileAsDraft(ctx, preview, v1.SHA256)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	require.NoError(t, db.Model(&types.Knowledge{}).Where("id=?", "source").UpdateColumn("enable_status", "enabled").Error)
	preview.Content, preview.Title, preview.KnowledgeBaseID = "injected", "injected", "other"
	require.Zero(t, repo.createCalls)
	saved, err := svc.SubmitWorkspaceFileAsDraft(ctx, preview, v1.SHA256)
	require.NoError(t, err)
	meta, err := saved.ManualMetadata()
	require.NoError(t, err)
	require.Equal(t, body, meta.Content)
	require.Equal(t, "报告", saved.Title)
	require.Equal(t, kb.ID, saved.KnowledgeBaseID)
	require.Equal(t, types.ManualKnowledgeStatusDraft, meta.Status)
	require.False(t, types.IsCurrentReferenceDocument(saved))
	_, err = svc.SubmitWorkspaceFileAsDraft(ctx, preview, v1.SHA256)
	require.Error(t, err)
	member := db.Model(&types.TenantMember{}).Where("tenant_id=? AND user_id=?", 7, "operator")
	require.NoError(t, member.Update("role", types.TenantRoleAdmin).Error)
	preview, err = svc.PreviewWorkspaceDraftSubmission(ctx, kb.ID, rel, "", "Final")
	require.NoError(t, err)
	saved, err = svc.SubmitWorkspaceFileAsDraft(ctx, preview, preview.SHA256)
	require.NoError(t, err)
	require.Equal(t, "Final", saved.Title)
	pending, err := svc.PreviewWorkspaceDraftSubmission(ctx, kb.ID, rel, "", "")
	require.NoError(t, err)
	require.NoError(t, member.Update("role", types.TenantRoleViewer).Error)
	_, err = svc.SubmitWorkspaceFileAsDraft(ctx, pending, pending.SHA256)
	require.ErrorIs(t, err, access.ErrForbidden)
	require.NoError(t, db.Delete(&types.TenantMember{}, "tenant_id=?", 7).Error)
	_, err = svc.PreviewWorkspaceDraftSubmission(ctx, kb.ID, rel, "", "")
	require.ErrorIs(t, err, access.ErrForbidden)
	require.Equal(t, 2, repo.createCalls)
}

func TestWorkspaceDraftValidation(t *testing.T) {
	for _, name := range []string{"/workspace/output/report.md", "/workspace/OUTPUT/report.md", "/workspace/Project/report.md", "/workspace/project/project/report.md"} {
		_, err := workspaceDraftPath(name)
		require.ErrorIs(t, err, ErrInvalidWorkspaceDraft, name)
	}
	db, ctx, files, _ := workspaceAccessFixture(t)
	ws, scope, err := OpenSessionWorkspace(ctx, db, files, nil)
	require.NoError(t, err)
	for _, name := range []string{"../a", "/workspace/project/../a", "/workspace/input/secret.txt", "/workspace/.skills/a", "/tmp/a", "a\\b", "/workspace//a", "a/./b", "/workspace/project/"} {
		_, err = ResolveWorkspaceDraftContent(ctx, db, files, nil, name, "")
		require.ErrorIs(t, err, ErrInvalidWorkspaceDraft, name)
	}
	for _, body := range []string{" \t", "a\x00b", "a\xff", strings.Repeat("x", 200001), "<script>alert(1)</script>"} {
		v, err := ws.WriteFile(ctx, scope, SessionWorkspaceWriteRequest{RelPath: "report.md", Data: []byte(body)})
		require.NoError(t, err)
		for _, rev := range []string{"", v.RevisionID} {
			_, err = ResolveWorkspaceDraftContent(ctx, db, files, nil, "report.md", rev)
			require.ErrorIs(t, err, ErrInvalidWorkspaceDraft)
		}
	}
}

func TestWorkspaceDraftDirectTurn(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	actor := f.addActor(t, imWorkspaceActorSpec{ProjectOnly: true})
	parent := withIMSandboxFreshTurn(actor.ctx, true)
	ctx, turn, _, _ := openContinuityTurn(parent, t, f, 1, "report.md")
	require.NoError(t, turn.guard.WriteWorkingProjectFile(ctx, actor.session, projectRoot+"/report.md", []byte("staged"), ""))
	draft, err := ResolveWorkspaceDraftContent(ctx, f.db, f.files, nil, "report.md", "")
	require.ErrorIs(t, err, ErrInvalidWorkspaceDraft)
	require.ErrorContains(t, err, "先将文件保存到项目")
	require.Empty(t, draft.Content)
	committed, changed, err := turn.Finish(ctx)
	require.NoError(t, err)
	require.True(t, changed)
	require.NotEmpty(t, committed.RevisionID)

	ctx, next, _, _ := openContinuityTurn(parent, t, f, 2, "report.md")
	t.Cleanup(func() { _ = next.Abort(ctx) })
	draft, err = ResolveWorkspaceDraftContent(ctx, f.db, f.files, nil, "report.md", "")
	require.NoError(t, err)
	require.Equal(t, "staged", draft.Content)
	require.Equal(t, committed.RevisionID, draft.RevisionID)
	require.Equal(t, digestOf("staged"), draft.SHA256)
	require.NoError(t, next.guard.WriteWorkingProjectFile(ctx, actor.session, projectRoot+"/report.md", []byte("edited"), draft.SHA256))
	_, err = ResolveWorkspaceDraftContent(ctx, f.db, f.files, nil, "report.md", "")
	require.ErrorIs(t, err, ErrInvalidWorkspaceDraft)
	old, err := ResolveWorkspaceDraftContent(ctx, f.db, f.files, nil, "report.md", committed.RevisionID)
	require.NoError(t, err)
	require.Equal(t, draft, old)
	f.live = false
	_, err = ResolveWorkspaceDraftContent(ctx, f.db, f.files, nil, "report.md", committed.RevisionID)
	require.Error(t, err)
}
