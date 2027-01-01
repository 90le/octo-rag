package im

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/application/repository"
	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

// The service suite covers the real revision store. Here the test adapter
// observes the actual tool, staging, receipt and transport ordering.
type unifiedDeliveryFixture struct {
	*continuityTurn
	current, old []byte
}

func (u *unifiedDeliveryFixture) ReadWorkspaceDelivery(_ context.Context, rel, revision string) ([]byte, error) {
	if (rel != "notes.md" && rel != "a.pdf") || u.finished {
		return nil, ErrScopeDenied
	}
	switch revision {
	case "", "revision-2":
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

func (u *unifiedDeliveryFixture) BindWorkspaceDeliveryTx(ctx context.Context, tx *gorm.DB, rel, revision, message string, index int, a types.MessageArtifact) error {
	var row types.MessageArtifactRecord
	if tx.Where("message_id=? AND position=?", message, index).Take(&row).Error != nil || row.SourcePath != "/workspace/"+rel || row.ContentHash != a.ContentHash {
		return ErrScopeDenied
	}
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
			require.Equal(t, "/workspace/notes.md", msg.Artifacts[0].SourcePath)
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

type outputStagingDeliveryFixture struct {
	*unifiedDeliveryFixture
	outputs map[string][]byte
	staged  []string
	err     error
}

func (o *outputStagingDeliveryFixture) StageOutputDelivery(_ context.Context, outputRel string) (string, []byte, error) {
	if o.err != nil {
		return "", nil, o.err
	}
	data, ok := o.outputs[outputRel]
	if !ok {
		return "", nil, appservice.ErrWorkspaceUnavailable
	}
	target := path.Base(outputRel)
	o.staged = append(o.staged, outputRel+"->"+target)
	o.current = data
	return target, data, nil
}

func TestUnifiedDeliveryStagesOutputDirectoryFile(t *testing.T) {
	for _, rawPath := range []string{"/workspace/output/deck.html", "output/deck.html", "/workspace/output/sub/deck.html"} {
		t.Run(rawPath, func(t *testing.T) {
			ctx, f, baseTurn, msg, tool := unifiedDeliveryContext(t)
			turn := &outputStagingDeliveryFixture{
				unifiedDeliveryFixture: baseTurn,
				outputs: map[string][]byte{
					"deck.html":     []byte("<html><body>slide 1</body></html>"),
					"sub/deck.html": []byte("<html><body>slide 1</body></html>"),
				},
			}
			// Rebind tool workspace to the output-capable turn fixture.
			st := imTurnStateFromContext(ctx)
			ctx = f.service.withWorkspaceDelivery(ctx, turn, msg.ID)
			tools := octobusiness.SessionArtifactTools(ctx)
			require.Len(t, tools, 1)
			tool = tools[0]

			args, err := json.Marshal(map[string]string{"workspace_path": rawPath})
			require.NoError(t, err)
			result, err := tool.Execute(ctx, args)
			require.NoError(t, err)
			require.True(t, result.Success, result.Error)
			require.Contains(t, result.Output, "deck.html")
			require.Len(t, turn.staged, 1)
			require.Len(t, st.projectOutputStage.workspace, 1)
			require.Equal(t, "deck.html", st.projectOutputStage.workspace[0].rel)
			require.Equal(t, "/workspace/deck.html", st.projectOutputStage.workspace[0].file.SourcePath)

			// Same-turn conflict evicts the superseded v1 selection and blocks auto fallback.
			turn.err = appservice.ErrWorkspaceConflict
			conflictRes, conflictErr := tool.Execute(ctx, args)
			require.NoError(t, conflictErr)
			require.False(t, conflictRes.Success)
			require.Empty(t, st.projectOutputStage.workspace)
			require.True(t, st.projectOutputStage.blockedAuto["deck.html"])

			// Re-stage cleanly, then verify invalid-revision cancellation evicts /workspace/output/ selection.
			turn.err = nil
			reRes, reErr := tool.Execute(ctx, args)
			require.NoError(t, reErr)
			require.True(t, reRes.Success, reRes.Error)
			require.Len(t, st.projectOutputStage.workspace, 1)
			cancelRes, cancelErr := tool.Execute(ctx, json.RawMessage(`{"workspace_path":"/workspace/output/deck.html","workspace_revision":""}`))
			require.NoError(t, cancelErr)
			require.False(t, cancelRes.Success)
			require.Empty(t, st.projectOutputStage.workspace)
			require.True(t, st.projectOutputStage.blockedAuto["deck.html"])

			// Reject output/tmp, traversal, and explicit workspace_revision on /workspace/output/ paths.
			for _, bad := range []string{
				`{"workspace_path":"/workspace/output/tmp/draft.html"}`,
				`{"workspace_path":"/workspace/output/../secret.txt"}`,
				`{"workspace_path":"/workspace/output/deck.html","workspace_revision":"rev-1"}`,
			} {
				badRes, badErr := tool.Execute(ctx, json.RawMessage(bad))
				require.NoError(t, badErr)
				require.False(t, badRes.Success, bad)
			}
		})
	}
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

func (b *batchDeliveryFixture) ReadWorkspaceDelivery(context.Context, string, string) ([]byte, error) {
	return nil, ErrScopeDenied
}

func (b *batchDeliveryFixture) VerifyWorkspaceDelivery(_ context.Context, rel, _, _ string) error {
	b.checks[rel]++
	if rel == b.revoke && b.bindCalls > 0 {
		return ErrScopeDenied
	}
	return nil
}

func (b *batchDeliveryFixture) BindWorkspaceDeliveryTx(ctx context.Context, _ *gorm.DB, _, _, message string, index int, a types.MessageArtifact) error {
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
			require.NoError(t, st.projectOutputStage.addWorkspace(false, st.artifactTurn.snapshot, name, "", []byte(name)))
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
	require.NoError(t, stage.addWorkspace(false, nil, "first.pdf", "", body))
	require.NoError(t, stage.addWorkspace(false, nil, "second.pdf", "", body))
	require.ErrorIs(t, stage.addWorkspace(false, nil, "third.md", "", []byte("x")), errIMBatchCapacity)
	text := []OctoReportArtifact{{Name: "extra.md", Content: "a"}}
	files := []appservice.StagedIMArtifact{{FileName: "other.txt", FileSize: 1, Data: []byte("b")}}
	skipped := stage.budgetDelivery(text, files)
	require.Equal(t, []string{"extra.md", "other.txt"}, skipped)
	require.Empty(t, stage.text)
	require.Len(t, stage.sandbox, 2)
	stage = &imProjectOutputStage{}
	require.NoError(t, stage.addWorkspace(false, nil, "first.pdf", "", body))
	require.NoError(t, stage.addWorkspace(false, nil, "second.pdf", "", body[:len(body)-1]))
	skipped = stage.budgetDelivery(text, files)
	require.Equal(t, []string{"other.txt"}, skipped)
	require.Len(t, stage.text, 1)
	require.Len(t, stage.sandbox, 2)
	stage = &imProjectOutputStage{}
	require.NoError(t, stage.addWorkspace(false, nil, "first.pdf", "", []byte("one")))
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
	require.NoError(t, st.projectOutputStage.addWorkspace(false, st.artifactTurn.snapshot, "first.pdf", "", body))
	require.NoError(t, st.projectOutputStage.addWorkspace(false, st.artifactTurn.snapshot, "second.pdf", "", append([]byte{1}, body[1:]...)))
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

type selectedOutputCollector struct {
	*versionedOutputCollector
	stageCalls int
	read       []string
	outputs    []appservice.StagedIMArtifact
}

func (c *selectedOutputCollector) StageIM(_ context.Context, snapshot *appservice.IMArtifactSnapshot, _ string, selectFile func(string, bool) appservice.IMArtifactSelection) ([]appservice.StagedIMArtifact, error) {
	c.stageCalls++
	var staged []appservice.StagedIMArtifact
	files, remaining := snapshot.RemainingDeliveryBudget()
	for _, item := range c.outputs {
		selection := selectFile(item.FileName, false)
		if selection != appservice.IMArtifactCurrentTurn && selection != appservice.IMArtifactExplicit {
			continue
		}
		if files == 0 || item.FileSize > remaining {
			continue
		}
		remaining -= item.FileSize
		files--
		c.read = append(c.read, item.FileName)
		staged = append(staged, item)
	}
	return staged, nil
}

func TestIMProjectUnboundTextAnswerSkipsOutputProbe(t *testing.T) {
	ctx, f, turn, msg, _ := workspaceDeliveryFor(t, "请解释这个概念")
	g, ok := types.IMSandboxGrantFromContext(ctx)
	require.True(t, ok)
	g.AllowShell = true
	ctx = types.WithIMSandboxGrant(ctx, g)
	collector := &selectedOutputCollector{versionedOutputCollector: f.service.artifactCollector.(*versionedOutputCollector)}
	f.service.artifactCollector = collector
	turn.finishChanged, turn.finishReceipt = false, nil
	const text = "这是已经完成的文字回答。"
	_, answer, err := f.service.finishIMProjectTurn(ctx, turn, msg, text)
	require.NoError(t, err)
	require.True(t, turn.finished)
	require.Equal(t, text, answer)
	require.Zero(t, collector.stageCalls)
	require.Empty(t, msg.Artifacts)
	require.Empty(t, f.transport.sent)
}

func bindUnifiedCollector(ctx context.Context, t *testing.T, f *resendFixture, outputs ...appservice.StagedIMArtifact) (context.Context, *selectedOutputCollector) {
	t.Helper()
	g, ok := types.IMSandboxGrantFromContext(ctx)
	require.True(t, ok)
	g.AllowShell = true
	ctx = types.WithIMSandboxGrant(ctx, g)
	require.NoError(t, g.TurnBarrier.BindProjectSandbox("container", func(context.Context) error { return nil }))
	collector := &selectedOutputCollector{versionedOutputCollector: f.service.artifactCollector.(*versionedOutputCollector), outputs: outputs}
	f.service.artifactCollector = collector
	return ctx, collector
}

func unifiedOutput(name string, size int) appservice.StagedIMArtifact {
	data := make([]byte, size)
	file := makeTestArtifact(name, data)
	return appservice.StagedIMArtifact{FileName: name, SourcePath: "/workspace/output/" + name, FileSize: file.FileSize, ContentHash: file.ContentHash, Data: data}
}

func TestUnifiedDeliverySkipsDuplicatesBeforeCollection(t *testing.T) {
	ctx, f, turn, msg, tool := workspaceDeliveryFor(t, "请发送 a.pdf、b.pdf 和 c.pdf")
	ctx, collector := bindUnifiedCollector(ctx, t, f, unifiedOutput("a.pdf", 20<<20), unifiedOutput("b.pdf", 15<<20), unifiedOutput("c.pdf", 10<<20))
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

func TestUnifiedFailedWorkspaceSelectionBlocksAutomaticSubstitution(t *testing.T) {
	for _, tc := range []struct {
		label, revision string
		large           bool
	}{
		{"missing revision", "missing", false},
		{"oversized historical", "revision-1", true},
		{"oversized current", "", true},
	} {
		for _, retry := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/retry=%t", tc.label, retry), func(t *testing.T) {
				ctx, f, turn, msg, tool := unifiedDeliveryContext(t)
				ctx, collector := bindUnifiedCollector(ctx, t, f, unifiedOutput("notes.md", 20))
				stage := imTurnStateFromContext(ctx).projectOutputStage
				if tc.large {
					if tc.revision == "" {
						turn.current = make([]byte, 21<<20)
					} else {
						turn.old = make([]byte, 21<<20)
					}
				}
				request := func(rev string) *types.ToolResult {
					fields := map[string]string{"workspace_path": "notes.md"}
					if rev != "" {
						fields["workspace_revision"] = rev
					}
					raw, err := json.Marshal(fields)
					require.NoError(t, err)
					result, err := tool.Execute(ctx, raw)
					require.NoError(t, err)
					return result
				}
				result := request(tc.revision)
				require.False(t, result.Success)
				if tc.large {
					require.Contains(t, result.Error, "20 MiB")
				}
				require.True(t, stage.blockedAuto["notes.md"])
				if retry {
					turn.current = []byte("corrected")
					result = request("")
					require.True(t, result.Success, result.Error)
					require.Empty(t, stage.blockedAuto)
				}
				require.Empty(t, f.transport.sent)
				_, _, err := f.service.finishIMProjectTurn(ctx, turn, msg, "done")
				require.NoError(t, err)
				require.Empty(t, collector.read)
				require.Empty(t, turn.saved)
				if retry {
					require.Equal(t, [][]byte{[]byte("corrected")}, f.transport.sent)
				} else {
					require.Empty(t, msg.Artifacts)
					require.Empty(t, f.transport.sent)
				}
			})
		}
	}
}

func TestUnifiedRemainingDeliveryBudget(t *testing.T) {
	ctx, f, turn, msg, tool := workspaceDeliveryFor(t, "请发送全部文件")
	ctx, collector := bindUnifiedCollector(ctx, t, f, unifiedOutput("b.pdf", 20<<20), unifiedOutput("c.pdf", 20<<20), unifiedOutput("d.pdf", 5<<20))
	turn.current = make([]byte, 15<<20)
	out, err := tool.Execute(ctx, json.RawMessage(`{"workspace_path":"a.pdf"}`))
	require.NoError(t, err)
	require.True(t, out.Success, out.Error)
	_, answer, err := f.service.finishIMProjectTurn(ctx, turn, msg, "done")
	require.NoError(t, err)
	require.Equal(t, []string{"b.pdf", "d.pdf"}, collector.read)
	require.Len(t, f.transport.sent, 3, answer)
	for i, size := range []int{15, 20, 5} {
		require.Len(t, f.transport.sent[i], size<<20)
	}
}

func TestUnifiedRemainingBudgetDeduplicatesText(t *testing.T) {
	ctx, f, _, _, _ := unifiedDeliveryContext(t)
	st := imTurnStateFromContext(ctx)
	stage := st.projectOutputStage
	require.NoError(t, stage.addWorkspace(false, st.artifactTurn.snapshot, "notes.md", "", []byte("abc")))
	stage.addText(OctoReportArtifact{Name: "Notes.MD", Content: "duplicate"})
	stage.addText(OctoReportArtifact{Name: "other.md", Content: "1234"})
	st.textOutput.files = types.MessageArtifacts{{FileName: "other.md", FileSize: 4}, {FileName: "sent.md", FileSize: 6}}
	st.textOutput.attempted = []string{"failed.md"}
	stage.blockAuto("dir/blocked.md")
	snapshot, selector := f.service.imProjectArtifactSelector(ctx, st.artifactTurn, stage)
	files, remaining := snapshot.RemainingDeliveryBudget()
	require.Equal(t, 47, files)
	require.EqualValues(t, (40<<20)-13, remaining)
	for _, name := range []string{"other.md", "notes.md", "sent.md", "failed.md", "BLOCKED.md"} {
		require.Equal(t, appservice.IMArtifactAlreadyHandled, selector(name, false))
	}
}

func TestUnifiedWorkspaceCapacityFailureKeepsBlock(t *testing.T) {
	ctx, f, turn, msg, tool := unifiedDeliveryContext(t)
	ctx, collector := bindUnifiedCollector(ctx, t, f, unifiedOutput("notes.md", 20))
	stage := imTurnStateFromContext(ctx).projectOutputStage
	body := make([]byte, 20<<20)
	require.NoError(t, stage.addWorkspace(false, imTurnStateFromContext(ctx).artifactTurn.snapshot, "first.pdf", "", body))
	require.NoError(t, stage.addWorkspace(false, imTurnStateFromContext(ctx).artifactTurn.snapshot, "second.pdf", "", body))
	out, err := tool.Execute(ctx, json.RawMessage(`{"workspace_path":"notes.md"}`))
	require.NoError(t, err)
	require.False(t, out.Success)
	require.Contains(t, out.Error, "40 MiB")
	require.True(t, stage.blockedAuto["notes.md"])
	f.service.stageIMProjectOutputs(ctx, msg, "", stage)
	require.Empty(t, collector.read)
	require.Empty(t, f.transport.sent)
	require.False(t, turn.finished)
}

func TestUnifiedExplicitWorkspaceRevisionNeverChangesWithWording(t *testing.T) {
	ctx, f, turn, msg, tool := workspaceDeliveryFor(t, "请把 notes.md 的第二版发给我")
	result, err := tool.Execute(ctx, json.RawMessage(`{"workspace_path":"notes.md","workspace_revision":"revision-2"}`))
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	require.Equal(t, "revision-2", imTurnStateFromContext(ctx).projectOutputStage.workspace[0].revision)
	_, _, err = f.service.finishIMProjectTurn(ctx, turn, msg, "done")
	require.NoError(t, err)
	require.Equal(t, [][]byte{[]byte("new")}, f.transport.sent)
}

func TestUnifiedFailedWorkspaceSelectionBlocksTextSubstitution(t *testing.T) {
	for _, retry := range []bool{false, true} {
		t.Run(fmt.Sprintf("retry=%t", retry), func(t *testing.T) {
			ctx, f, turn, msg, tool := unifiedDeliveryContext(t)
			f.files.files["notes.md"] = []byte("substitute")
			result, err := tool.Execute(ctx, json.RawMessage(`{"workspace_path":"notes.md","workspace_revision":"missing"}`))
			require.NoError(t, err)
			require.False(t, result.Success)
			result, err = octobusiness.NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"notes.md","content":"substitute"}`))
			require.NoError(t, err)
			require.True(t, result.Success, result.Error)
			stage := imTurnStateFromContext(ctx).projectOutputStage
			require.Len(t, stage.text, 1)
			if retry {
				result, err = tool.Execute(ctx, json.RawMessage(`{"workspace_path":"notes.md","workspace_revision":"revision-1"}`))
				require.NoError(t, err)
				require.True(t, result.Success, result.Error)
				require.Empty(t, stage.blockedAuto)
			}
			_, _, err = f.service.finishIMProjectTurn(ctx, turn, msg, "done")
			require.NoError(t, err)
			require.Empty(t, turn.saved)
			require.Zero(t, f.service.artifactCollector.(*versionedOutputCollector).persistText)
			if retry {
				require.Equal(t, [][]byte{[]byte("old")}, f.transport.sent)
			} else {
				require.Empty(t, msg.Artifacts)
				require.Zero(t, f.transport.attempts)
			}
		})
	}
}

type unconfirmedStopFixture struct{ *unifiedDeliveryFixture }

func (u unconfirmedStopFixture) Finish(ctx context.Context) (*appservice.WorkspaceManifest, bool, error) {
	m, changed, err := u.unifiedDeliveryFixture.Finish(ctx)
	if err != nil {
		return m, changed, err
	}
	return m, changed, sandbox.ErrIMStopUnconfirmed
}

func TestUnifiedMixedStopUnconfirmedKeepsSavedReceipts(t *testing.T) {
	ctx, f, turn, msg, tool := workspaceDeliveryFor(t, "请发送 notes.md 和 draft.txt")
	result, err := tool.Execute(ctx, json.RawMessage(`{"workspace_path":"notes.md"}`))
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	result, err = octobusiness.NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`))
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	ctx, answer, err := f.service.finishIMProjectTurn(ctx, unconfirmedStopFixture{turn}, msg, "done")
	require.NoError(t, err)
	require.NotContains(t, answer, "文件版本或投递授权已变化")
	require.Contains(t, answer, "沙箱停止未确认")
	require.Contains(t, answer, "隔离核验")
	require.Contains(t, answer, "暂未外发")
	require.Zero(t, f.transport.attempts)
	require.Len(t, msg.Artifacts, 2)
	require.Equal(t, "draft.txt", msg.Artifacts[0].FileName)
	require.Equal(t, "notes.md", msg.Artifacts[1].FileName)
	msg.IsCompleted = true
	recordOctoOutputs(ctx, msg, nil)
	binding := imTurnStateFromContext(ctx).outputBinding
	item, err := binding.findOutput(ctx, binding.msg.MessageID)
	require.NoError(t, err)
	require.Equal(t, []string{"saved", "saved"}, item.States)
	require.True(t, item.savedBatch())
	require.Equal(t, "revision-2", item.ProjectRevision)
}

type absentProjectRuntime struct{ *fakeProjectTurnRuntime }

func (r absentProjectRuntime) Begin(context.Context, appservice.IMProjectTurnStart) (appservice.IMProjectTurnSession, error) {
	r.beginCalls++
	return nil, appservice.ErrWorkspaceNoProject
}

type legacyInstructionRuntime struct{ *fakeProjectTurnRuntime }

func (r legacyInstructionRuntime) Begin(ctx context.Context, start appservice.IMProjectTurnStart) (appservice.IMProjectTurnSession, error) {
	turn, err := r.fakeProjectTurnRuntime.Begin(ctx, start)
	return legacyInstructionTurn{turn}, err
}

type legacyInstructionTurn struct {
	appservice.IMProjectTurnSession
}

func (s legacyInstructionTurn) Apply(ctx context.Context) context.Context {
	ctx = s.IMProjectTurnSession.Apply(ctx)
	grant, _ := types.IMSandboxGrantFromContext(ctx)
	return sandbox.WithLegacyIMProject(ctx, grant.TurnBarrier)
}

func TestUnifiedProjectInstructionAfterBegin(t *testing.T) {
	for _, tc := range []struct {
		name              string
		available, legacy bool
	}{
		{name: "unavailable"},
		{name: "unified", available: true},
		{name: "legacy", available: true, legacy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newResendFixture(t)
			f.service.artifactCollector = &fakeIMArtifactCollector{}
			req := f.admit(t, "owner", "group", "生成 note.md 并发送给我", "")
			t.Cleanup(req.cancel)
			ctx := projectNativeContext(f.service.businessContext(req.ctx, req, req.scope))
			grant, ok := types.IMSandboxGrantFromContext(ctx)
			require.True(t, ok)
			grant.AllowShell, grant.AllowFileDelivery = true, true
			grant.TurnBarrier = types.NewIMSandboxTurnBarrier()
			ctx = types.WithIMSandboxGrant(ctx, grant)
			ctx = withIMTurnState(ctx, func(st *imTurnState) { st.executionContext = "existing guidance" })
			ctx = f.service.beginIMArtifactTurn(ctx, req)
			const projectHint = "deliver_artifact(workspace_path="
			const fallback = "所有成品文件统一放入 /workspace/output/"
			before := imTurnStateFromContext(ctx).executionContext
			require.NotContains(t, before, projectHint)
			require.Contains(t, before, fallback)
			ctx = withIMTurnState(ctx, func(st *imTurnState) { st.executionContext += "\n\nlater guidance" })
			runtime := &fakeProjectTurnRuntime{log: &projectOrderLog{}}
			f.service.projectTurns = runtime
			if !tc.available {
				f.service.projectTurns = absentProjectRuntime{runtime}
			} else if tc.legacy {
				f.service.projectTurns = legacyInstructionRuntime{runtime}
			}
			require.False(t, sandbox.LegacyIMProject(ctx))
			opened, turn, _, err := f.service.startIMProjectTurn(ctx, "assistant")
			require.NoError(t, err)
			require.Equal(t, 1, runtime.beginCalls)
			require.Equal(t, tc.available, turn != nil)
			require.Equal(t, tc.legacy, sandbox.LegacyIMProject(opened))
			for _, call := range []context.Context{opened, withIMProjectOutputStage(ctx, opened)} {
				qa := &types.QARequest{}
				addExecutionContext(call, qa)
				require.Contains(t, qa.QuotedContext, "existing guidance")
				require.Contains(t, qa.QuotedContext, "later guidance")
				if tc.available {
					require.Contains(t, qa.QuotedContext, projectHint)
					if tc.legacy {
						require.Contains(t, qa.QuotedContext, "在 /workspace/project/ 编辑和保存持久化文件")
						require.NotContains(t, qa.QuotedContext, "在 /workspace/ 编辑")
					} else {
						require.Contains(t, qa.QuotedContext, "直接在 /workspace/ 编辑和保存持久化文件")
						require.NotContains(t, qa.QuotedContext, "/workspace/project")
					}
					require.NotContains(t, qa.QuotedContext, fallback)
				} else {
					require.NotContains(t, qa.QuotedContext, projectHint)
					require.Contains(t, qa.QuotedContext, fallback)
				}
			}
		})
	}
}

// Model the verifier boundary against the persisted artifact rows and the
// associations observed by the fake turn. The service tests use real SQL links.
type workspaceCopyRuntime struct {
	*fakeProjectTurnRuntime
	fixture *resendFixture
	turn    *unifiedDeliveryFixture
	checks  int
}

func (r *workspaceCopyRuntime) VerifyWorkspaceCopies(ctx context.Context, id string) error {
	r.checks++
	var records []types.MessageArtifactRecord
	if err := r.fixture.service.db.WithContext(ctx).Where("message_id=? AND source_path=?", id, "/workspace/notes.md").Find(&records).Error; err != nil {
		return err
	}
	if len(records) == 0 {
		return nil // Unmarked outputs are not checked by the production verifier.
	}
	if len(records) != 1 || len(r.turn.bindRecords) != 1 || r.turn.bindErr != nil {
		return ErrScopeDenied
	}
	a, link := records[0], r.turn.bindRecords[0]
	if link.MessageID != id || link.Index != a.Position || link.Digest != a.ContentHash || a.SourcePath != "/workspace/notes.md" {
		return ErrScopeDenied
	}
	return nil
}

func TestUnifiedStopUnconfirmedHistoricalResend(t *testing.T) {
	ctx, f, turn, msg, tool := workspaceDeliveryFor(t, "请发送 notes.md 和 draft.txt")
	runtime := &workspaceCopyRuntime{fakeProjectTurnRuntime: &fakeProjectTurnRuntime{}, fixture: f, turn: turn}
	f.service.projectTurns = runtime
	result, err := tool.Execute(ctx, json.RawMessage(`{"workspace_path":"notes.md","workspace_revision":"revision-1"}`))
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	result, err = octobusiness.NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`))
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	ctx, answer, err := f.service.finishIMProjectTurn(ctx, unconfirmedStopFixture{turn}, msg, "done")
	require.NoError(t, err)
	require.Contains(t, answer, "沙箱停止未确认")
	require.Zero(t, f.transport.attempts)
	require.Len(t, turn.bindRecords, 1)
	require.Equal(t, 1, turn.bindRecords[0].Index)
	require.Equal(t, "revision-1", turn.bindRecords[0].RevisionID)
	require.NoError(t, runtime.VerifyWorkspaceCopies(ctx, msg.ID))
	msg.IsCompleted = true
	recordOctoOutputs(ctx, msg, nil)
	f.messages.saved = msg
	imTurnStateFromContext(ctx).artifactTurn.req.cancel()
	resend := f.admit(t, "owner", "group", "重发文件", "1")
	f.service.executeQARequest(resend)
	require.Greater(t, runtime.checks, 1)
	require.Equal(t, [][]byte{[]byte("hello"), []byte("old")}, f.transport.sent)
}

type cleanupCollector struct {
	*versionedOutputCollector
	discarded int
}

func (c *cleanupCollector) DiscardDeliveredText(_ context.Context, _ string, file types.MessageArtifact) error {
	c.discarded++
	delete(c.files.files, file.URL)
	return nil
}

func TestUnifiedWorkspaceBindFailureIsNotResendable(t *testing.T) {
	ctx, f, turn, msg, tool := unifiedDeliveryContext(t)
	result, err := tool.Execute(ctx, json.RawMessage(`{"workspace_path":"notes.md","workspace_revision":"revision-1"}`))
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	cleaner := &cleanupCollector{versionedOutputCollector: f.service.artifactCollector.(*versionedOutputCollector)}
	f.service.artifactCollector = cleaner
	turn.bindErr = ErrScopeDenied
	ctx, answer, err := f.service.finishIMProjectTurn(ctx, unconfirmedStopFixture{turn}, msg, "done")
	require.NoError(t, err)
	require.True(t, imTurnStateFromContext(ctx).projectDeliveryBlocked)
	require.False(t, imTurnStateFromContext(ctx).projectOutputCommitted)
	require.NotContains(t, answer, "重发文件")
	require.Contains(t, answer, "登记未确认")
	require.Zero(t, f.transport.attempts)
	require.Empty(t, msg.Artifacts)
	var count int64
	require.NoError(t, f.service.db.Model(&types.MessageArtifactRecord{}).Where("message_id=?", msg.ID).Count(&count).Error)
	require.Zero(t, count)
	b := imTurnStateFromContext(ctx).outputBinding
	var mapping ChannelSession
	require.NoError(t, b.outputMapping(f.service.db).First(&mapping).Error)
	_, pointers, err := outputPointers(mapping, b.stableOwnerIdentity(), b.scopeDigest)
	require.NoError(t, err)
	require.Empty(t, pointers)
	require.Equal(t, 1, turn.bindCalls)
	require.Equal(t, 1, cleaner.discarded)
}

func TestUnifiedWorkspaceReusesListEligibility(t *testing.T) {
	for _, allowed := range []bool{true, false} {
		t.Run(fmt.Sprint(allowed), func(t *testing.T) {
			f := newResendFixture(t)
			f.save(t, false)
			req := f.admit(t, "owner", "group", "查看文件", "")
			runtime := &fakeProjectTurnRuntime{}
			if !allowed {
				runtime.verifyErr = ErrScopeDenied
			}
			f.service.projectTurns = runtime
			ctx := withIMTurnState(req.ctx, func(st *imTurnState) { st.outputBinding = req.octoBinding })
			ctx = f.service.businessContext(ctx, req, req.scope)
			f.service.artifactCollector = &fakeIMArtifactCollector{}
			ctx = f.service.beginIMArtifactTurn(ctx, req)
			require.Equal(t, 1, runtime.verifyCalls)
			g, ok := types.IMSandboxGrantFromContext(ctx)
			require.True(t, ok && g.AllowFileDelivery)
			g.AllowProject = true
			require.NoError(t, g.TurnBarrier.ClaimLazyProjectTurn())
			ctx = types.WithIMSandboxGrant(ctx, g)
			require.NotNil(t, imTurnStateFromContext(ctx).artifactTurn)
			ctx = f.service.withWorkspaceDelivery(ctx, &unifiedDeliveryFixture{}, "answer")
			require.Equal(t, 1, runtime.verifyCalls)
			tools := octobusiness.SessionArtifactTools(ctx)
			if !allowed {
				require.Len(t, tools, 1)
				return
			}
			require.Len(t, tools, 2)
			runtime.verifyErr = ErrScopeDenied
			out, err := tools[0].Execute(ctx, json.RawMessage("{}"))
			require.NoError(t, err)
			require.False(t, out.Success)
			require.Greater(t, runtime.verifyCalls, 1)
		})
	}
}

func TestUnifiedCapacityFailureReportedAtSeal(t *testing.T) {
	f := newResendFixture(t)
	ctx, _, msg, collector, log := projectOutputContextFor(t, f, "请发送 a.pdf、b.pdf 和 c.pdf")
	f.service.artifactCollector = &versionedOutputCollector{collector, f.files}
	g, ok := types.IMSandboxGrantFromContext(ctx)
	require.True(t, ok)
	g.AllowProject = true
	g.TurnBarrier = types.NewIMSandboxTurnBarrier()
	require.NoError(t, g.TurnBarrier.ClaimLazyProjectTurn())
	ctx = types.WithIMSandboxGrant(ctx, g)
	turn := &capacityWorkspaceTurn{&batchDeliveryFixture{newContinuityTurn(log, msg.ID, "revision"), map[string]int{}, ""}}
	ctx = f.service.withWorkspaceDelivery(ctx, turn, msg.ID)
	tools := octobusiness.SessionArtifactTools(ctx)
	require.Len(t, tools, 1)
	for i, name := range []string{"a.pdf", "b.pdf", "c.pdf", "c.pdf"} {
		out, err := tools[0].Execute(ctx, json.RawMessage(fmt.Sprintf(`{"workspace_path":%q}`, name)))
		require.NoError(t, err)
		require.Equal(t, i < 2, out.Success, out.Error)
	}
	_, answer, err := f.service.finishIMProjectTurn(ctx, turn, msg, "done")
	require.NoError(t, err)
	require.Len(t, f.transport.sent, 2)
	require.Contains(t, answer, "40 MiB")
	require.Equal(t, 1, strings.Count(answer, "c.pdf"), answer)
}

type capacityWorkspaceTurn struct{ *batchDeliveryFixture }

func (*capacityWorkspaceTurn) ReadWorkspaceDelivery(_ context.Context, rel, _ string) ([]byte, error) {
	data := make([]byte, 15<<20)
	data[0] = rel[0]
	return data, nil
}

func TestUnifiedCapacityRetryClearsOmission(t *testing.T) {
	stage := &imProjectOutputStage{}
	data := make([]byte, 15<<20)
	for _, name := range []string{"a.pdf", "b.pdf"} {
		require.NoError(t, stage.addWorkspace(false, nil, name, "", data))
	}
	require.ErrorIs(t, stage.addWorkspace(false, nil, "C.pdf", "", data), errIMBatchCapacity)
	require.Equal(t, "C.pdf", stage.skippedExplicit["c.pdf"])
	require.NoError(t, stage.addWorkspace(false, nil, "c.pdf", "", data[:1]))
	require.Empty(t, stage.skippedExplicit)
}

func TestUnifiedUnboundCurrentCopyRejectsConfirmedResend(t *testing.T) {
	ctx, f, turn, msg, tool := unifiedDeliveryContext(t)
	runtime := &workspaceCopyRuntime{fakeProjectTurnRuntime: &fakeProjectTurnRuntime{}, fixture: f, turn: turn}
	f.service.projectTurns = runtime
	result, err := tool.Execute(ctx, json.RawMessage(`{"workspace_path":"notes.md"}`))
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	ctx, _, err = f.service.finishIMProjectTurn(ctx, unconfirmedStopFixture{turn}, msg, "done")
	require.NoError(t, err)
	require.Len(t, turn.bindRecords, 1)
	turn.bindRecords = nil // Simulate a missing link on retrieval.
	require.Zero(t, f.transport.attempts)
	var row types.MessageArtifactRecord
	require.NoError(t, f.service.db.Where("message_id = ?", msg.ID).Take(&row).Error)
	f.messages.saved = &types.Message{ID: msg.ID, SessionID: msg.SessionID, Role: "assistant", Artifacts: types.MessageArtifacts{row.Artifact()}}
	imTurnStateFromContext(ctx).artifactTurn.req.cancel()
	resend := f.admit(t, "owner", "group", "确认重发文件", "1")
	f.service.executeQARequest(resend)
	require.Positive(t, runtime.checks)
	require.Zero(t, f.transport.attempts)
	require.Equal(t, "/workspace/notes.md", row.SourcePath)
}

func TestUnifiedFailedCorrectionEvictsSelection(t *testing.T) {
	for _, revision := range []string{"mixed", "number", "missing", "revision-1", "oversized", "  ", "", " bad ", strings.Repeat("x", 129)} {
		t.Run(revision, func(t *testing.T) {
			ctx, f, turn, msg, tool := unifiedDeliveryContext(t)
			ctx, collector := bindUnifiedCollector(ctx, t, f, unifiedOutput("notes.md", 20))
			result, err := tool.Execute(ctx, json.RawMessage(`{"workspace_path":"notes.md"}`))
			require.NoError(t, err)
			require.True(t, result.Success, result.Error)
			if revision == "oversized" {
				turn.old = make([]byte, 21<<20)
				revision = "revision-1"
			}
			raw := fmt.Sprintf(`{"workspace_path":"notes.md","workspace_revision":%q}`, revision)
			if revision == "number" {
				raw = `{"workspace_path":"notes.md","workspace_revision":123}`
			}
			if revision == "mixed" {
				raw = `{"workspace_path":"notes.md","workspace_revision":"revision-1","selection":"tok"}`
			}
			result, err = tool.Execute(ctx, json.RawMessage(raw))
			require.NoError(t, err)
			require.False(t, result.Success)
			_, _, err = f.service.finishIMProjectTurn(ctx, turn, msg, "done")
			require.NoError(t, err)
			require.Zero(t, f.transport.attempts)
			require.Empty(t, collector.read)
			require.Empty(t, msg.Artifacts)
		})
	}
}

type unchangedArchiveTurn struct {
	*fakeProjectTurnSession
	hash string
}

func (t unchangedArchiveTurn) HasBaseFile(rel, hash string) bool {
	return rel == "large.pdf" && hash == t.hash
}

func TestUnifiedUnchangedLargeArchive(t *testing.T) {
	file := unifiedOutput("large.pdf", 25<<20)
	for _, hash := range []string{file.ContentHash, "different"} {
		f := newResendFixture(t)
		ctx, _, msg, collector, log := projectOutputContextFor(t, f, "请发送 large.pdf")
		collector.stage = []appservice.StagedIMArtifact{file}
		f.service.projectTurns = &fakeProjectTurnRuntime{log: log}
		turn := unchangedArchiveTurn{&fakeProjectTurnSession{log: log, noChange: true, headRevision: "base", proof: appservice.IMProjectOutputProof{ProjectSourceDigest: goalDigest([]byte("proof"))}}, hash}
		_, answer, err := f.service.finishIMProjectTurn(ctx, turn, msg, "done")
		require.NoError(t, err)
		require.Zero(t, f.transport.attempts)
		require.Contains(t, answer, "25.0 MiB")
		if hash == file.ContentHash {
			require.Contains(t, answer, "已保存")
			require.NotContains(t, answer, "归档未确认")
		} else {
			require.Contains(t, answer, "归档未确认")
		}
	}
}

func TestUnifiedArtifactCenterGroupsWorkspaceVersions(t *testing.T) {
	db := newResendFixture(t).service.db
	require.NoError(t, db.AutoMigrate(&types.Session{}, &types.Message{}, &types.MessageArtifactRecord{}))
	sql, err := os.ReadFile("../../migrations/sqlite/000090_octo_artifact_center.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(sql)).Error)
	session := &types.Session{TenantID: 7, UserID: "owner"}
	require.NoError(t, db.Create(session).Error)
	repo := repository.NewMessageRepository(db)
	for _, args := range []string{`{"workspace_path":"notes.md","workspace_revision":"revision-1"}`, `{"workspace_path":"/workspace/project/notes.md"}`} {
		ctx, f, turn, msg, tool := unifiedDeliveryContext(t)
		result, err := tool.Execute(ctx, json.RawMessage(args))
		require.NoError(t, err)
		require.True(t, result.Success, result.Error)
		_, _, err = f.service.finishIMProjectTurn(ctx, turn, msg, "done")
		require.NoError(t, err)
		require.Len(t, f.transport.sent, 1)
		require.Len(t, msg.Artifacts, 1)
		require.Equal(t, "/workspace/notes.md", msg.Artifacts[0].SourcePath)
		_, err = repo.CreateMessage(t.Context(), &types.Message{SessionID: session.ID, Role: "assistant", Artifacts: msg.Artifacts})
		require.NoError(t, err)
	}
	items, total, err := repo.ListArtifactLibrary(t.Context(), &types.ArtifactLibraryQuery{
		TenantID: 7, UserID: "owner", WebOwnerID: "owner", Center: &types.ArtifactCenterFilter{}, PageSize: 10,
	})
	require.NoError(t, err)
	require.EqualValues(t, 1, total)
	require.Len(t, items, 1)
	require.Equal(t, 2, items[0].VersionCount)
}

func TestLegacyWorkspaceDeliveryPaths(t *testing.T) {
	ctx, _, _, _, _ := unifiedDeliveryContext(t)
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	require.True(t, ok)
	ctx = sandbox.WithLegacyIMProject(ctx, grant.TurnBarrier)
	tool := octobusiness.SessionArtifactTools(ctx)[0]
	stage := imTurnStateFromContext(ctx).projectOutputStage
	for _, file := range []string{"notes.md", "/workspace/notes.md"} {
		result, err := tool.Execute(ctx, json.RawMessage(fmt.Sprintf(`{"workspace_path":%q}`, file)))
		require.NoError(t, err)
		require.False(t, result.Success, file)
		require.Empty(t, stage.workspace)
	}
	result, err := tool.Execute(ctx, json.RawMessage(`{"workspace_path":"/workspace/project/notes.md"}`))
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	require.Len(t, stage.workspace, 1)
	require.Equal(t, "/workspace/project/notes.md", stage.workspace[0].file.SourcePath)
}

func TestUnifiedLegacyWorkspaceOutputPath(t *testing.T) {
	stage := &imProjectOutputStage{}
	require.NoError(t, stage.addWorkspace(true, nil, "output/report.pdf", "", []byte("report")))
	require.Equal(t, "/workspace/project/output/report.pdf", stage.workspace[0].file.SourcePath)
}

type multiFileDeliveryFixture struct {
	*continuityTurn
	files map[string][]byte
}

func (m *multiFileDeliveryFixture) ReadWorkspaceDelivery(_ context.Context, rel, _ string) ([]byte, error) {
	data, ok := m.files[rel]
	if !ok || m.finished {
		return nil, ErrScopeDenied
	}
	return data, nil
}

func (m *multiFileDeliveryFixture) VerifyWorkspaceDelivery(_ context.Context, rel, _, digest string) error {
	data, ok := m.files[rel]
	if !m.finished || !ok || makeTestArtifact(rel, data).ContentHash != digest {
		return ErrScopeDenied
	}
	return nil
}

func (m *multiFileDeliveryFixture) BindWorkspaceDeliveryTx(ctx context.Context, _ *gorm.DB, rel, revision, message string, index int, a types.MessageArtifact) error {
	if err := m.VerifyWorkspaceDelivery(ctx, rel, revision, a.ContentHash); err != nil {
		return err
	}
	if revision == "" {
		revision = m.finishReceipt.RevisionID
	}
	return m.BindDelivery(ctx, revision, message, index, a.ContentHash)
}

func TestMultiAgentAutoDeliverArtifactThreeFilesMidTurn(t *testing.T) {
	files := map[string][]byte{
		"summary.md":    []byte("# Summary\nAll findings."),
		"products.csv":  []byte("name,price\nalpha,10\n"),
		"overview.html": []byte("<html><body>Overview</body></html>"),
	}
	order := []string{"summary.md", "products.csv", "overview.html"}

	for _, tc := range []struct {
		name           string
		createGroupRow bool
	}{
		{"before collaboration group exists (g == nil)", false},
		{"while collaboration group is active/running then completes", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newResendFixture(t)
			require.NoError(t, f.service.db.AutoMigrate(&collaboration.Record{}, &collaboration.PayloadRecord{}, &collaboration.ChildRecord{}))
			ctx, req, msg, collector, log := projectOutputContextFor(t, f, "生成 summary.md、products.csv、overview.html 并发送给我")
			binding := req.octoBinding
			require.NotNil(t, binding)
			f.service.artifactCollector = &versionedOutputCollector{collector, f.files}
			g, ok := types.IMSandboxGrantFromContext(ctx)
			require.True(t, ok)
			g.AllowProject = true
			g.TurnBarrier = types.NewIMSandboxTurnBarrier()
			require.NoError(t, g.TurnBarrier.ClaimLazyProjectTurn())
			ctx = types.WithIMSandboxGrant(ctx, g)

			// Attach guarded multi-agent auto team turn so currentTeamPlan,
			// plan.allowStaging, and projectDeliveryPlan are all exercised.
			teamTurn := &octoTeamTurn{
				guarded:   true,
				authorize: func(context.Context) error { return nil },
			}
			ctx = teamTurn.attach(ctx, binding)
			teamTurn.mu.Lock()
			teamTurn.assistantID = msg.ID
			if tc.createGroupRow {
				teamTurn.status.GroupID = msg.ID
			}
			teamTurn.status.PlanRevision = 0
			teamTurn.mu.Unlock()

			// Sanity-check that currentTeamPlan is active (not short-circuited).
			plan, planErr := currentTeamPlan(ctx)
			require.NoError(t, planErr)
			require.NotNil(t, plan, "guarded teamTurn must produce an active teamPlan")

			var groupScope collaboration.Scope
			var groupRec collaboration.Group
			if tc.createGroupRow {
				c := types.ChannelCollaborationFromContext(ctx)
				p, ok := types.PrincipalFromContext(ctx)
				require.True(t, ok)
				identity, err := json.Marshal([]string{p.ID, c.Platform, c.ChannelID, c.SenderID, c.AccountID, c.ChatID, c.ThreadID, c.ScopeID, c.SessionID, msg.ID})
				require.NoError(t, err)
				digest := sha256.Sum256(identity)
				groupScope = collaboration.Scope{
					ID:        msg.ID,
					TenantID:  binding.tenantID,
					UserID:    "imc:" + hex.EncodeToString(digest[:16]),
					SessionID: binding.sessionID,
				}
				groupRec = collaboration.Group{
					Scope:        groupScope,
					Status:       "active",
					PlanRevision: 0,
					LocalOwner:   "worker",
				}
				raw, err := json.Marshal(groupRec)
				require.NoError(t, err)
				require.NoError(t, f.service.db.Create(&collaboration.Record{
					ID: groupScope.ID, TenantID: groupScope.TenantID,
					UserID: groupScope.UserID, SessionID: groupScope.SessionID,
					Data: string(raw), Status: groupRec.Status, Version: 1,
				}).Error)
			}

			// Verify allowStaging enforces negative safety boundaries:
			// stopping == true, failed == true, or PlanRevision > 0 must reject staging.
			for _, neg := range []struct {
				name  string
				apply func(*octoTeamTurn)
				reset func(*octoTeamTurn)
			}{
				{"stopping", func(tt *octoTeamTurn) { tt.stopping = true }, func(tt *octoTeamTurn) { tt.stopping = false }},
				{"failed", func(tt *octoTeamTurn) { tt.failed = true }, func(tt *octoTeamTurn) { tt.failed = false }},
				{"plan_revision", func(tt *octoTeamTurn) { tt.status.PlanRevision = 1 }, func(tt *octoTeamTurn) { tt.status.PlanRevision = 0 }},
			} {
				teamTurn.mu.Lock()
				neg.apply(teamTurn)
				teamTurn.mu.Unlock()
				allowed, err := plan.allowStaging(ctx)
				require.NoError(t, err, neg.name)
				require.False(t, allowed, "allowStaging must reject when %s", neg.name)
				teamTurn.mu.Lock()
				neg.reset(teamTurn)
				teamTurn.mu.Unlock()
			}
			allowed, err := plan.allowStaging(ctx)
			require.NoError(t, err)
			require.True(t, allowed, "allowStaging must permit mid-turn staging")

			turn := &multiFileDeliveryFixture{newContinuityTurn(log, msg.ID, "revision-3"), files}
			ctx = f.service.withWorkspaceDelivery(ctx, turn, msg.ID)
			tools := octobusiness.SessionArtifactTools(ctx)
			require.Len(t, tools, 1)
			tool := tools[0]

			// Mid-turn: 3x deliver_artifact succeeds while g == nil or group is running.
			for _, name := range order {
				res, err := tool.Execute(ctx, json.RawMessage(fmt.Sprintf(`{"workspace_path":"/workspace/%s"}`, name)))
				require.NoError(t, err)
				require.True(t, res.Success, "%s failed: %s", name, res.Error)
			}
			require.Len(t, imTurnStateFromContext(ctx).projectOutputStage.workspace, 3)

			// Mark collaboration completed before final finishIMProjectTurn verification.
			if tc.createGroupRow {
				groupRec.Status = "completed"
				raw, err := json.Marshal(groupRec)
				require.NoError(t, err)
				require.NoError(t, f.service.db.Model(&collaboration.Record{}).
					Where("id = ?", groupScope.ID).
					Updates(map[string]any{"status": "completed", "data": string(raw)}).Error)
			}

			_, answer, err := f.service.finishIMProjectTurn(ctx, turn, msg, "已完成三份文件交付")
			require.NoError(t, err)
			require.Contains(t, answer, "已发送文件")
			require.Len(t, f.transport.sent, 3, "all 3/3 files must be delivered")
			require.Len(t, msg.Artifacts, 3)
			for i, name := range order {
				require.Equal(t, files[name], f.transport.sent[i])
			}
		})
	}
}

func TestStageWorkspacePrecheckFailureDoesNotPolluteBlockedAuto(t *testing.T) {
	ctx, _, _, _, tool := unifiedDeliveryContext(t)
	stage := imTurnStateFromContext(ctx).projectOutputStage

	// Simulate an authorization/precheck failure (e.g. saveOnly or team precheck denial).
	blockedCtx := withIMTurnState(ctx, func(st *imTurnState) {
		st.saveOnly = true
	})
	res, err := tool.Execute(blockedCtx, json.RawMessage(`{"workspace_path":"/workspace/notes.md"}`))
	require.NoError(t, err)
	require.False(t, res.Success)

	// Precheck failure must NOT pollute stage.blockedAuto so fallback deliver_text_file is never swallowed.
	require.Empty(t, stage.blockedAuto, "precheck/auth failure must not pollute blockedAuto")
}

func TestNonRevocationHydrationFailurePreservesPlainTextReply(t *testing.T) {
	f := newResendFixture(t)
	ctx, _, msg, collector, log := projectOutputContextFor(t, f, "先给我一段纯文本总结")
	collector.stage = nil // no staged attachments and no workspace mutations
	turn := &fakeProjectTurnSession{
		log:       log,
		finishErr: fmt.Errorf("hydrate workspace: %w", appservice.ErrIMWorkspaceHydrationFailed),
	}
	// No workspace mutations to commit and no staged attachments -> plain-text answer survives cleanly.
	_, answer, err := f.service.finishIMProjectTurn(ctx, turn, msg, "这是模型生成的纯文本回答。")
	require.NoError(t, err)
	require.Equal(t, "这是模型生成的纯文本回答。", answer)
	require.False(t, errors.Is(err, ErrScopeDenied))
}
