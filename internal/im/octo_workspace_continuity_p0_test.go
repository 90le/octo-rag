package im

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// The channel fixture keeps independent download objects for successive
// versions of the same name. The service tests exercise the real turn store.
type versionedOutputCollector struct {
	*projectOutputCollector
	files *resendFiles
}

func (c *versionedOutputCollector) PersistIMStaged(ctx context.Context, snap *appservice.IMArtifactSnapshot, id string, staged []appservice.StagedIMArtifact) (types.MessageArtifacts, error) {
	out, err := c.projectOutputCollector.PersistIMStaged(ctx, snap, id, staged)
	for i := range out {
		out[i].URL = types.ResourceScheme + out[i].ContentHash[:types.ResourceHandleLength]
		c.files.files[out[i].URL] = staged[i].Data
	}
	return out, err
}

type continuityTurn struct {
	*fakeProjectTurnSession
	saved     map[string]string
	fail      bool
	mirrorErr error
}

func (c *continuityTurn) MirrorOutput(_ context.Context, name string, data []byte) error {
	if c.mirrorErr != nil {
		return c.mirrorErr
	}
	if c.finished || c.fail {
		return errors.New("unavailable")
	}
	c.saved[name] = string(data)
	return nil
}

func (c *continuityTurn) BindMirroredDelivery(ctx context.Context, revision, message string, index int, file types.MessageArtifact) error {
	if !c.finished || c.saved[file.FileName] == "" {
		return ErrScopeDenied
	}
	return c.BindDelivery(ctx, revision, message, index, file.ContentHash)
}

func (c *continuityTurn) Finish(ctx context.Context) (*appservice.WorkspaceManifest, bool, error) {
	for name, body := range c.saved {
		a := makeTestArtifact(name, []byte(body))
		c.finishReceipt.Files = append(c.finishReceipt.Files, appservice.WorkspaceFile{Path: name, SHA256: a.ContentHash, Size: a.FileSize, Resource: "project-object"})
	}
	return c.fakeProjectTurnSession.Finish(ctx)
}

func newContinuityTurn(log *projectOrderLog, id, rev string) *continuityTurn {
	return &continuityTurn{fakeProjectTurnSession: &fakeProjectTurnSession{log: log, finishChanged: true, finishReceipt: &appservice.WorkspaceManifest{
		RevisionID: rev, WorkspaceCommit: appservice.WorkspaceCommit{TurnID: id},
	}}, saved: map[string]string{}}
}

func TestIMProjectOutputEditAndResendFirstVersion(t *testing.T) {
	f := newResendFixture(t)
	ctx, req, msg, collector, log := projectOutputContextFor(t, f, "生成 note.md 并发送给我")
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	require.True(t, ok && grant.AllowFileDelivery)
	f.service.artifactCollector = &versionedOutputCollector{collector, f.files}
	runtime := &fakeProjectTurnRuntime{log: log}
	f.service.projectTurns = runtime
	finish := func(ctx context.Context, msg *types.Message, rev, body string) *continuityTurn {
		a := makeTestArtifact("note.md", []byte(body))
		collector.stage = []appservice.StagedIMArtifact{{FileName: a.FileName, SourcePath: "/workspace/output/note.md", Data: []byte(body), ContentHash: a.ContentHash, FileSize: a.FileSize}}
		turn := newContinuityTurn(log, msg.ID, rev)
		ctx, answer, err := f.service.finishIMProjectTurn(ctx, turn, msg, "done")
		require.NoError(t, err)
		require.Contains(t, answer, "已发送文件")
		require.Equal(t, body, turn.saved["note.md"])
		require.Len(t, turn.bindRecords, 1)
		require.Equal(t, rev, turn.bindRecords[0].RevisionID)
		require.True(t, imProjectRevisionMember(turn.finishReceipt, msg.ID, msg.Artifacts[0], map[string]string{"note.md": a.ContentHash}))
		_ = f.service.finalizeIMArtifacts(ctx, msg, answer, true)
		msg.IsCompleted = true
		recordOctoOutputs(ctx, msg, nil)
		return turn
	}
	first := finish(ctx, msg, "revision-1", "first")
	f.messages.saved = msg
	req.cancel()
	next := f.admit(t, "owner", "group", "修改 note.md 并发送给我", "")
	ctx = withIMTurnState(next.ctx, func(st *imTurnState) { st.outputBinding = next.octoBinding; st.textOutput = &textOutputStage{} })
	ctx = f.service.businessContext(ctx, next, next.scope)
	ctx = f.service.beginIMArtifactTurn(ctx, next)
	row := types.NewMessageArtifactRecords(msg.SessionID, msg.ID, msg.Artifacts)[0]
	require.NoError(t, f.service.verifyIMArtifactRead(ctx, next, row))
	require.Equal(t, "revision-1", runtime.verifyRevision)
	runtime.verifyErr = ErrScopeDenied
	require.Error(t, f.service.verifyIMArtifactRead(ctx, next, row))
	runtime.verifyErr = nil
	nextMsg := &types.Message{ID: "answer-next", SessionID: next.session.ID, Role: "assistant"}
	require.NoError(t, f.service.db.Exec("INSERT INTO messages VALUES (?,?,'assistant',false,NULL)", nextMsg.ID, nextMsg.SessionID).Error)
	bindTextOutput(ctx, nextMsg)
	ctx = withIMTurnState(ctx, func(st *imTurnState) {
		st.projectOutputStage = &imProjectOutputStage{}
		st.projectDeferredDelivery = true
		st.projectTurnActive = true
	})
	finish(ctx, nextMsg, "revision-2", strings.ReplaceAll(first.saved["note.md"], "first", "second"))
	next.cancel()
	require.Equal(t, [][]byte{[]byte("first"), []byte("second")}, f.transport.sent)
	resend := f.admit(t, "owner", "group", "重发文件", "1")
	f.service.executeQARequest(resend)
	require.Equal(t, "revision-1", runtime.verifyRevision)
	require.Equal(t, [][]byte{[]byte("first"), []byte("second"), []byte("first")}, f.transport.sent)
}

func TestIMProjectMirrorBoundaries(t *testing.T) {
	turn := newContinuityTurn(&projectOrderLog{}, "msg", "rev")
	files := []appservice.StagedIMArtifact{{FileName: "note.md", Data: []byte("x")}, {FileName: "../bad", Data: []byte("x")}, {FileName: "keep.md", Data: []byte("ok")}}
	texts := []OctoReportArtifact{{Name: "NOTE.md", Content: "duplicate"}, {Name: "straße.md", Content: "x"}, {Name: "STRASSE.md", Content: "y"}, {Name: "aux.txt", Content: "unsafe"}}
	mirrored, err := mirrorIMProjectOutputs(t.Context(), turn, texts, files)
	require.NoError(t, err)
	require.Len(t, mirrored, 1)
	require.Equal(t, map[string]string{"keep.md": "ok"}, turn.saved)
	f := newResendFixture(t)
	ctx, _, msg, _, log := projectOutputContext(t, f)
	result, err := octobusiness.NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`))
	require.NoError(t, err)
	require.True(t, result.Success)
	save := newContinuityTurn(log, msg.ID, "rev")
	_, _, err = f.service.finishIMProjectTurn(ctx, save, msg, "done")
	require.NoError(t, err)
	require.Equal(t, map[string]string{"draft.txt": "hello", "report.pdf": "report"}, save.saved)
	require.Len(t, msg.Artifacts, 2)
	require.Empty(t, f.transport.sent)
}

func TestIMProjectMirrorFailureKeepsDelivery(t *testing.T) {
	for _, test := range []struct{ name, body string }{
		{"note.md", "different case"},
		{"large.md", strings.Repeat("x", 1024)},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newResendFixture(t)
			ctx, _, msg, collector, log := projectOutputContextFor(t, f, "生成 "+test.name+" 并发送给我")
			file := makeTestArtifact(test.name, []byte(test.body))
			collector.stage = []appservice.StagedIMArtifact{{FileName: file.FileName, SourcePath: "/workspace/output/" + test.name, Data: []byte(test.body), FileSize: file.FileSize, ContentHash: file.ContentHash}}
			f.files.files[test.name] = []byte(test.body)
			turn := newContinuityTurn(log, msg.ID, "revision")
			// The service tests exercise both real preflight failures. Here
			// the same refusal must keep the old head and permit delivery.
			turn.fail = true
			turn.noChange = true
			turn.headRevision = "revision-1"
			turn.proof = appservice.IMProjectOutputProof{ProjectSourceDigest: goalDigest([]byte("proof"))}
			f.service.projectTurns = &fakeProjectTurnRuntime{log: log}
			_, _, err := f.service.finishIMProjectTurn(ctx, turn, msg, "done")
			require.NoError(t, err)
			require.Empty(t, turn.saved)
			require.Zero(t, turn.bindCalls)
			require.Equal(t, [][]byte{[]byte(test.body)}, f.transport.sent)
		})
	}
}

func TestIMSessionArtifactExternalBatchIsResendOnly(t *testing.T) {
	f := newResendFixture(t)
	seed := f.admit(t, "owner", "group", "生成 note.md", "")
	file := makeTestArtifact("note.md", []byte("sample"))
	file.URL = types.ResourceScheme + strings.Repeat("a", types.ResourceHandleLength)
	msg := &types.Message{ID: "saved-reply", SessionID: seed.session.ID, Role: "assistant", IsCompleted: true, Artifacts: types.MessageArtifacts{file}}
	f.messages.saved = msg
	require.NoError(t, seed.octoBinding.rememberOutputs(seed.ctx, msg, msg.Artifacts, false))
	seed.cancel()
	req := f.admit(t, "owner", "group", "查看之前的文件清单", "")
	b := req.octoBinding
	b.adapter = &externalFileTestAdapter{&stageTestAdapter{f.transport, func(string) error { return nil }}, true}
	row := types.NewMessageArtifactRecords(msg.SessionID, msg.ID, msg.Artifacts)[0]
	check := func(external bool) {
		t.Helper()
		ctx := f.service.businessContext(req.ctx, req, req.scope)
		list := octobusiness.SessionArtifactTools(ctx)
		require.NotEmpty(t, list)
		require.Equal(t, "list_session_artifacts", list[0].Name())
		tool := appservice.IMArtifactListTool{Tool: list[0]}
		result, err := tool.Execute(ctx, json.RawMessage("{}"))
		require.NoError(t, err)
		require.True(t, result.Success, result.Error)
		require.Contains(t, result.Output, "note.md")
		err = f.service.verifyIMArtifactRead(ctx, req, row)
		if external {
			require.ErrorIs(t, err, ErrScopeDenied)
			require.NotContains(t, result.Output, "read_path")
			require.NotContains(t, result.Output, file.URL)
		} else {
			require.NoError(t, err)
			require.Contains(t, result.Output, file.URL)
		}
	}
	check(false)
	// Preserve all metadata and authorization except for the relay origin.
	var mapping ChannelSession
	require.NoError(t, b.outputMapping(f.service.db).First(&mapping).Error)
	meta, list, err := outputPointers(mapping, b.stableOwnerIdentity(), b.scopeDigest)
	require.NoError(t, err)
	require.Len(t, list, 1)
	list[0].External = []externalFileOrigin{{Target: "approved", Revision: 3}}
	raw, err := json.Marshal(list)
	require.NoError(t, err)
	meta[outputPointersKey] = string(raw)
	raw, err = json.Marshal(meta)
	require.NoError(t, err)
	require.NoError(t, f.service.db.Model(&mapping).UpdateColumn("metadata", types.JSON(raw)).Error)
	check(true)
	require.Zero(t, f.files.reads)
	require.Empty(t, f.transport.sent)
}

func TestIMProjectOnlyTurnOmitsOutputInstruction(t *testing.T) {
	f := newResendFixture(t)
	f.service.artifactCollector = &fakeIMArtifactCollector{}
	req := f.admit(t, "owner", "group", "生成 note.md 并发送给我", "")
	ctx := f.service.businessContext(req.ctx, req, req.scope)
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	require.True(t, ok)
	grant.AllowProject, grant.AllowFileDelivery = true, true
	grant.AllowShell, grant.AllowSkills = false, false
	ctx = f.service.beginIMArtifactTurn(types.WithIMSandboxGrant(ctx, grant), req)
	require.NotContains(t, imTurnStateFromContext(ctx).executionContext, "/workspace/output")
}

// Exercise channel finalization with the actual text tool and a collector
// whose StageIM would probe the sandbox and return a spurious binary.
func TestIMProjectExplicitTextSaveDoesNotProbeDocker(t *testing.T) {
	f := newResendFixture(t)
	ctx, _, msg, collector, log := projectOutputContext(t, f)
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	require.True(t, ok)
	grant.AllowProject, grant.AllowShell, grant.AllowSkills = true, true, true
	ctx = types.WithIMSandboxGrant(ctx, grant)
	ctx = withIMTurnState(ctx, func(st *imTurnState) {
		st.saveOnly = true
		st.fileRequest = true
		st.projectTurnRequested = true
		st.artifactTurn.explicitRequest = true
	})
	require.NotNil(t, imTurnStateFromContext(ctx).artifactTurn.snapshot)
	result, err := octobusiness.NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`))
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	turn := newContinuityTurn(log, msg.ID, "revision")
	_, _, err = f.service.finishIMProjectTurn(ctx, turn, msg, "done")
	require.NoError(t, err)
	require.True(t, turn.finished)
	require.Equal(t, map[string]string{"draft.txt": "hello"}, turn.saved)
	require.Zero(t, collector.stageCalls)
	require.Equal(t, 1, collector.persistText)
	require.Len(t, msg.Artifacts, 1)
	_, bound := grant.TurnBarrier.ProjectSandboxID()
	require.False(t, bound)
	require.Empty(t, f.transport.sent)
}
