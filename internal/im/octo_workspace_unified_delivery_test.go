package im

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// The service suite covers the real revision store. Here the test adapter
// observes the actual tool, staging, receipt and transport ordering.
type unifiedDeliveryFixture struct {
	*continuityTurn
	current, old []byte
}

func (u *unifiedDeliveryFixture) ReadWorkspaceDelivery(_ context.Context, rel, revision string, requireEarlier bool) ([]byte, error) {
	if (rel != "notes.md" && rel != "a.pdf") || u.finished {
		return nil, ErrScopeDenied
	}
	if requireEarlier && (revision != "revision-1" || u.old == nil) {
		return nil, appservice.ErrNoEarlierWorkspaceVersion
	}
	switch revision {
	case "":
		return u.current, nil
	case "revision-1":
		return u.old, nil
	}
	return nil, ErrScopeDenied
}

func (u *unifiedDeliveryFixture) VerifyWorkspaceDelivery(_ context.Context, rel, revision, digest string) error {
	data := u.current
	if revision == "revision-1" {
		data = u.old
	}
	if !u.finished || (rel != "notes.md" && rel != "a.pdf") || makeTestArtifact(rel, data).ContentHash != digest {
		return ErrScopeDenied
	}
	return nil
}

func (u *unifiedDeliveryFixture) BindWorkspaceDelivery(ctx context.Context, rel, revision, message string, index int, a types.MessageArtifact) error {
	if err := u.VerifyWorkspaceDelivery(ctx, rel, revision, a.ContentHash); err != nil {
		return err
	}
	if revision == "" {
		revision = u.finishReceipt.RevisionID
	}
	return u.BindDelivery(ctx, revision, message, index, a.ContentHash)
}

func unifiedDeliveryContext(t *testing.T) (context.Context, *resendFixture, *unifiedDeliveryFixture, *types.Message, types.Tool) {
	t.Helper()
	return workspaceDeliveryFor(t, "请发送 notes.md")
}

func workspaceDeliveryFor(t *testing.T, question string) (context.Context, *resendFixture, *unifiedDeliveryFixture, *types.Message, types.Tool) {
	t.Helper()
	f := newResendFixture(t)
	ctx, _, msg, collector, log := projectOutputContextFor(t, f, question)
	f.service.artifactCollector = &versionedOutputCollector{collector, f.files}
	g, ok := types.IMSandboxGrantFromContext(ctx)
	require.True(t, ok)
	g.AllowProject = true
	g.TurnBarrier = types.NewIMSandboxTurnBarrier()
	require.NoError(t, g.TurnBarrier.ClaimLazyProjectTurn())
	ctx = types.WithIMSandboxGrant(ctx, g)
	turn := &unifiedDeliveryFixture{newContinuityTurn(log, msg.ID, "revision-2"), []byte("new"), []byte("old")}
	ctx = f.service.withWorkspaceDelivery(ctx, turn, msg.ID)
	tools := octobusiness.SessionArtifactTools(ctx)
	require.Len(t, tools, 1)
	require.Equal(t, "deliver_artifact", tools[0].Name())
	return ctx, f, turn, msg, tools[0]
}

func TestUnifiedDeliveryCommitAndReceipt(t *testing.T) {
	for _, tc := range []struct{ arg, want, rev string }{
		{`{"workspace_path":"/workspace/notes.md"}`, "new", "revision-2"},
		{`{"workspace_path":"/workspace/project/notes.md","workspace_revision":"revision-1"}`, "old", "revision-1"},
	} {
		t.Run(tc.rev, func(t *testing.T) {
			ctx, f, turn, msg, tool := unifiedDeliveryContext(t)
			for range 2 {
				result, err := tool.Execute(ctx, json.RawMessage(tc.arg))
				require.NoError(t, err)
				require.True(t, result.Success, result.Error)
				require.Empty(t, f.transport.sent)
				require.Empty(t, msg.Artifacts)
			}
			ctx, answer, err := f.service.finishIMProjectTurn(ctx, turn, msg, "done")
			require.NoError(t, err)
			require.Contains(t, answer, "已发送文件")
			require.Equal(t, [][]byte{[]byte(tc.want)}, f.transport.sent)
			require.Len(t, turn.bindRecords, 1)
			require.Equal(t, tc.rev, turn.bindRecords[0].RevisionID)
			require.Len(t, msg.Artifacts, 1)
			require.Empty(t, turn.saved)
			_ = f.service.finalizeIMArtifacts(ctx, msg, answer, true)
			msg.IsCompleted = true
			recordOctoOutputs(ctx, msg, nil)
			require.Len(t, f.transport.sent, 1)
			item, err := imTurnStateFromContext(ctx).outputBinding.findOutput(ctx, imTurnStateFromContext(ctx).outputBinding.msg.MessageID)
			require.NoError(t, err)
			require.Equal(t, []string{"sent"}, item.deliveryStates())
		})
	}
}

func TestUnifiedDeliveryDenials(t *testing.T) {
	ctx, f, turn, msg, tool := unifiedDeliveryContext(t)
	const arg = `{"workspace_path":"notes.md"}`
	deny := func(call context.Context, raw string) {
		t.Helper()
		result, err := tool.Execute(call, json.RawMessage(raw))
		require.NoError(t, err)
		require.False(t, result.Success, raw)
	}
	for _, raw := range []string{`{"workspace_path":"missing"}`, `{"workspace_path":"output/notes.md"}`, `{"workspace_path":"notes.md","workspace_revision":"missing"}`, `{"workspace_path":"notes.md","selection":"fake"}`, `{"workspace_revision":"revision-1"}`, `{"workspace_path":"../notes.md"}`} {
		deny(ctx, raw)
	}
	for _, block := range []func(*imTurnState){
		func(st *imTurnState) { st.saveOnly = true },
		func(st *imTurnState) { st.privateOriginalTurn = true },
		func(st *imTurnState) { st.prohibitFileDelivery = true },
		func(st *imTurnState) { st.prohibitPersistence = true },
	} {
		deny(withIMTurnState(ctx, block), arg)
	}
	deny(types.WithSharedSandboxSessionID(ctx, msg.SessionID), arg)
	turn.current = make([]byte, 21<<20)
	result, err := tool.Execute(ctx, json.RawMessage(arg))
	require.NoError(t, err)
	require.False(t, result.Success)
	for _, part := range []string{"21.0 MiB", "20 MiB", "会话工作区", "拆分", "压缩"} {
		require.Contains(t, result.Error, part)
	}
	require.NotContains(t, result.Error, "已保存")
	require.NotContains(t, result.Error, "Web")
	require.Empty(t, imTurnStateFromContext(ctx).projectOutputStage.workspace)
	require.Empty(t, f.transport.sent)
}

func TestUnifiedDeliveryNoSendOnConflict(t *testing.T) {
	for _, fail := range []bool{true, false} {
		ctx, f, turn, msg, tool := unifiedDeliveryContext(t)
		result, err := tool.Execute(ctx, json.RawMessage(`{"workspace_path":"notes.md"}`))
		require.NoError(t, err)
		require.True(t, result.Success, result.Error)
		if fail {
			turn.finishReceipt = nil
			turn.finishChanged = false
			turn.finishErr = ErrScopeDenied
		} else {
			turn.current = []byte("later edit")
		}
		_, _, err = f.service.finishIMProjectTurn(ctx, turn, msg, "done")
		if fail {
			require.Error(t, err)
		}
		require.Empty(t, f.transport.sent)
		require.Empty(t, msg.Artifacts)
	}
}

func TestUnifiedLargeLegacyOutputNotice(t *testing.T) {
	f := newResendFixture(t)
	ctx, _, msg, collector, log := projectOutputContextFor(t, f, "请发送 large.pdf")
	body := make([]byte, 21<<20)
	file := makeTestArtifact("large.pdf", body)
	collector.stage = []appservice.StagedIMArtifact{{FileName: file.FileName, SourcePath: "/workspace/output/large.pdf", ContentHash: file.ContentHash, FileSize: file.FileSize, Data: body}}
	turn := newContinuityTurn(log, msg.ID, "revision")
	_, answer, err := f.service.finishIMProjectTurn(ctx, turn, msg, "done")
	require.NoError(t, err)
	require.Contains(t, answer, "21.0 MiB")
	require.Contains(t, answer, "20 MiB")
	require.NotContains(t, answer, "Web")
	require.Contains(t, answer, "已保存")
	require.Len(t, turn.saved["large.pdf"], len(body))
	require.Zero(t, collector.persistBinary)
	require.Empty(t, f.transport.sent)
}

type batchDeliveryFixture struct {
	*continuityTurn
	checks map[string]int
	revoke string
}

func (b *batchDeliveryFixture) ReadWorkspaceDelivery(context.Context, string, string, bool) ([]byte, error) {
	return nil, ErrScopeDenied
}

func (b *batchDeliveryFixture) VerifyWorkspaceDelivery(_ context.Context, rel, _, _ string) error {
	b.checks[rel]++
	if rel == b.revoke && b.bindCalls > 0 {
		return ErrScopeDenied
	}
	return nil
}

func (b *batchDeliveryFixture) BindWorkspaceDelivery(ctx context.Context, _, _, message string, index int, a types.MessageArtifact) error {
	return b.BindDelivery(ctx, b.finishReceipt.RevisionID, message, index, a.ContentHash)
}

func TestUnifiedDeliverySelectionChecksLinear(t *testing.T) {
	for _, revoked := range []string{"", "file-01.md"} {
		f := newResendFixture(t)
		ctx, _, msg, collector, log := projectOutputContextFor(t, f, "请发送全部文件")
		collector.stage = nil
		f.service.artifactCollector = &versionedOutputCollector{collector, f.files}
		turn := &batchDeliveryFixture{newContinuityTurn(log, msg.ID, "revision"), map[string]int{}, revoked}
		st := imTurnStateFromContext(ctx)
		const count = 16
		for i := 0; i < count; i++ {
			name := fmt.Sprintf("file-%02d.md", i)
			require.NoError(t, st.projectOutputStage.addWorkspace(st.artifactTurn.snapshot, name, "", []byte(name)))
		}
		_, _, err := f.service.finishIMProjectTurn(ctx, turn, msg, "done")
		require.NoError(t, err)
		if revoked != "" {
			require.Equal(t, [][]byte{[]byte("file-00.md")}, f.transport.sent)
			continue
		}
		require.Len(t, f.transport.sent, count)
		require.Len(t, turn.checks, count)
		for name, calls := range turn.checks {
			require.Greater(t, calls, 1, name)
			require.Less(t, calls, count, name)
		}
	}
}

func TestUnifiedDeliveryMixedBudget(t *testing.T) {
	const mib = 1 << 20
	body := make([]byte, 20*mib)
	stage := &imProjectOutputStage{}
	require.NoError(t, stage.addWorkspace(nil, "first.pdf", "", body))
	require.NoError(t, stage.addWorkspace(nil, "second.pdf", "", body))
	require.ErrorIs(t, stage.addWorkspace(nil, "third.md", "", []byte("x")), errIMBatchCapacity)
	text := []OctoReportArtifact{{Name: "extra.md", Content: "a"}}
	files := []appservice.StagedIMArtifact{{FileName: "other.txt", FileSize: 1, Data: []byte("b")}}
	skipped := stage.budgetDelivery(text, files)
	require.Equal(t, []string{"extra.md", "other.txt"}, skipped)
	require.Empty(t, stage.text)
	require.Len(t, stage.sandbox, 2)
	stage = &imProjectOutputStage{}
	require.NoError(t, stage.addWorkspace(nil, "first.pdf", "", body))
	require.NoError(t, stage.addWorkspace(nil, "second.pdf", "", body[:len(body)-1]))
	skipped = stage.budgetDelivery(text, files)
	require.Equal(t, []string{"other.txt"}, skipped)
	require.Len(t, stage.text, 1)
	require.Len(t, stage.sandbox, 2)
	stage = &imProjectOutputStage{}
	require.NoError(t, stage.addWorkspace(nil, "first.pdf", "", []byte("one")))
	for i := 0; i < 48; i++ {
		text = append(text, OctoReportArtifact{Name: fmt.Sprintf("item-%d.txt", i), Content: "data"})
	}
	files = append(files, appservice.StagedIMArtifact{FileName: "FIRST.pdf", Data: body, FileSize: 20 * mib})
	skipped = stage.budgetDelivery(text, files)
	require.Equal(t, []string{"other.txt"}, skipped)
	require.Equal(t, 50, len(stage.text)+len(stage.sandbox))
}

func TestUnifiedBudgetReportsOmittedFiles(t *testing.T) {
	f := newResendFixture(t)
	ctx, _, msg, collector, log := projectOutputContextFor(t, f, "请发送全部文件")
	f.service.artifactCollector = &versionedOutputCollector{collector, f.files}
	turn := &batchDeliveryFixture{newContinuityTurn(log, msg.ID, "revision"), map[string]int{}, ""}
	st := imTurnStateFromContext(ctx)
	body := make([]byte, 20<<20)
	require.NoError(t, st.projectOutputStage.addWorkspace(st.artifactTurn.snapshot, "first.pdf", "", body))
	require.NoError(t, st.projectOutputStage.addWorkspace(st.artifactTurn.snapshot, "second.pdf", "", append([]byte{1}, body[1:]...)))
	st.projectOutputStage.addText(OctoReportArtifact{Name: "extra.md", Content: "extra"})
	_, answer, err := f.service.finishIMProjectTurn(ctx, turn, msg, "done")
	require.NoError(t, err)
	require.Contains(t, answer, "40 MiB")
	require.Contains(t, answer, "extra.md")
	require.Contains(t, answer, "report.pdf")
	require.Len(t, msg.Artifacts, 2)
	require.Len(t, f.transport.sent, 2)
	require.Zero(t, collector.persistText)
	require.Equal(t, 1, collector.persistBinary)
	require.NotContains(t, answer, "登记未确认")
}

func TestUnifiedArchiveAndDeliveryBudget(t *testing.T) {
	f := newResendFixture(t)
	ctx, _, msg, collector, log := projectOutputContextFor(t, f, "请发送全部文件")
	f.service.artifactCollector = &versionedOutputCollector{collector, f.files}
	collector.stage = nil
	for i, name := range []string{"a.pdf", "b.pdf"} {
		data := make([]byte, (30-15*i)<<20)
		file := makeTestArtifact(name, data)
		collector.stage = append(collector.stage, appservice.StagedIMArtifact{FileName: name, SourcePath: "/workspace/output/" + name, Data: data, ContentHash: file.ContentHash, FileSize: file.FileSize})
	}
	turn := newContinuityTurn(log, msg.ID, "revision")
	_, answer, err := f.service.finishIMProjectTurn(ctx, turn, msg, "done")
	require.NoError(t, err)
	require.Contains(t, answer, "30.0 MiB")
	require.Contains(t, answer, "20 MiB")
	require.Contains(t, answer, "已保存")
	require.Len(t, turn.saved["a.pdf"], 30<<20)
	require.Len(t, msg.Artifacts, 1)
	require.Equal(t, "b.pdf", msg.Artifacts[0].FileName)
	require.Len(t, f.transport.sent, 1)
	require.Len(t, f.transport.sent[0], 15<<20)
}

func TestUnifiedStagingLimitReportsFile(t *testing.T) {
	f := newResendFixture(t)
	ctx, _, msg, collector, log := projectOutputContextFor(t, f, "请发送全部文件")
	collector.stageErr = &appservice.IMStagingLimitError{Names: []string{"skipped.pdf"}}
	_, answer, err := f.service.finishIMProjectTurn(ctx, newContinuityTurn(log, msg.ID, "revision"), msg, "done")
	require.NoError(t, err)
	require.Contains(t, answer, "skipped.pdf")
	require.Contains(t, answer, "超出")
}

func TestUnifiedWorkspaceChannelDocumentation(t *testing.T) {
	data, err := os.ReadFile("octo/README.md")
	require.NoError(t, err)
	text := string(data)
	for _, term := range []string{"/workspace/notes.md", "/workspace/project/", "/workspace/output/", "不启动 Docker", "deliver_artifact", "workspace_revision"} {
		require.Contains(t, text, term)
	}
	require.NotContains(t, text, "每轮在模型运行前把已提交的工作文件恢复")
}

func TestUnifiedEarlierDeliveryRefusesCurrent(t *testing.T) {
	ctx, f, turn, msg, tool := workspaceDeliveryFor(t, "把上一版 notes.md 发给我")
	request := func(revision string) *types.ToolResult {
		t.Helper()
		body, err := json.Marshal(map[string]string{"workspace_path": "notes.md", "workspace_revision": revision})
		require.NoError(t, err)
		result, err := tool.Execute(ctx, body)
		require.NoError(t, err)
		return result
	}
	turn.old = nil
	only := request("revision-1")
	require.False(t, only.Success)
	require.Contains(t, only.Error, "更早")
	turn.old = []byte("old")
	latest := request("revision-2")
	require.False(t, latest.Success)
	require.Contains(t, latest.Error, "更早")
	require.Empty(t, imTurnStateFromContext(ctx).projectOutputStage.workspace)
	earlier := request("revision-1")
	require.True(t, earlier.Success, earlier.Error)
	require.Empty(t, f.transport.sent)
	_, _, err := f.service.finishIMProjectTurn(ctx, turn, msg, "done")
	require.NoError(t, err)
	require.Equal(t, [][]byte{[]byte("old")}, f.transport.sent)
	require.Equal(t, "revision-1", turn.bindRecords[0].RevisionID)
}

type selectedOutputCollector struct {
	*versionedOutputCollector
	read []string
}

func (c *selectedOutputCollector) StageIM(_ context.Context, _ *appservice.IMArtifactSnapshot, _ string, selectFile func(string, bool) appservice.IMArtifactSelection) ([]appservice.StagedIMArtifact, error) {
	var staged []appservice.StagedIMArtifact
	remaining := appservice.IMArtifactBatchBytes
	for i, name := range []string{"a.pdf", "b.pdf", "c.pdf"} {
		if selectFile(name, false) == appservice.IMArtifactAlreadyHandled {
			continue
		}
		size := int64(20-i*5) << 20
		if size > remaining {
			continue
		}
		remaining -= size
		c.read = append(c.read, name)
		data := make([]byte, size)
		file := makeTestArtifact(name, data)
		staged = append(staged, appservice.StagedIMArtifact{FileName: name, SourcePath: "/workspace/output/" + name, FileSize: size, ContentHash: file.ContentHash, Data: data})
	}
	return staged, nil
}

func TestUnifiedDeliverySkipsDuplicatesBeforeCollection(t *testing.T) {
	ctx, f, turn, msg, tool := workspaceDeliveryFor(t, "请发送 a.pdf、b.pdf 和 c.pdf")
	g, ok := types.IMSandboxGrantFromContext(ctx)
	require.True(t, ok)
	g.AllowShell = true
	ctx = types.WithIMSandboxGrant(ctx, g)
	require.NoError(t, g.TurnBarrier.BindProjectSandbox("container", func(context.Context) error { return nil }))
	collector := &selectedOutputCollector{versionedOutputCollector: f.service.artifactCollector.(*versionedOutputCollector)}
	f.service.artifactCollector = collector
	turn.current = make([]byte, 1<<20)
	result, err := tool.Execute(ctx, json.RawMessage(`{"workspace_path":"a.pdf"}`))
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	_, answer, err := f.service.finishIMProjectTurn(ctx, turn, msg, "done")
	require.NoError(t, err)
	require.Equal(t, []string{"b.pdf", "c.pdf"}, collector.read)
	require.Len(t, f.transport.sent, 3, answer)
	require.Len(t, msg.Artifacts, 3)
	for i, size := range []int{1, 15, 10} {
		require.Len(t, f.transport.sent[i], size<<20)
		require.Equal(t, []string{"a.pdf", "b.pdf", "c.pdf"}[i], msg.Artifacts[i].FileName)
	}
	require.NotContains(t, turn.saved, "a.pdf")
}
