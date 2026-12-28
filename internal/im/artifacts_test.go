package im

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type fakeIMArtifactCollector struct {
	artifacts types.MessageArtifacts
	err       error
	snapshots int
	collects  int
}

type deliveredIMArtifactCollector struct{ fakeIMArtifactCollector }

// Exercise the tool and the same checkpoint -> assistant update -> pointer
// sequence used by both reply modes. Rebuild the reader only from stored rows.
func (f *resendFixture) saveDrafts(t *testing.T, texts, binaries int, corrupt string) outputPointer {
	t.Helper()
	return f.saveDraftBatch(t, texts, binaries, corrupt, false)
}

func (f *resendFixture) saveDraftBatch(t *testing.T, texts, binaries int, corrupt string, toolHeld bool) outputPointer {
	t.Helper()
	prompt := fmt.Sprintf("创建%d个测试文件，先不要发我", texts+binaries)
	if toolHeld {
		prompt = "随便写"
	}
	req := f.admit(t, "owner", "group", prompt, "")
	defer req.cancel()
	db := f.service.db
	require.NoError(t, db.AutoMigrate(&types.MessageArtifactRecord{}))
	require.NoError(t, db.Exec("CREATE TABLE IF NOT EXISTS messages (id TEXT PRIMARY KEY, session_id TEXT, role TEXT, is_fallback BOOLEAN, deleted_at DATETIME)").Error)
	msg := &types.Message{ID: "answer-" + req.msg.MessageID, SessionID: req.session.ID, Role: "assistant"}
	require.NoError(t, db.Exec("INSERT INTO messages VALUES (?,?,'assistant',false,NULL)", msg.ID, msg.SessionID).Error)
	collector := &deliveredIMArtifactCollector{}
	f.service.artifactCollector = collector
	ctx := req.ctx
	if binaries == 0 {
		ctx = types.WithoutIMSandboxExecution(ctx)
	}
	log := &receiptProgressLog{}
	ctx = withIMTurnState(ctx, func(s *imTurnState) {
		s.processingProgress = log
		s.outputBinding = req.octoBinding
		s.textOutput = &textOutputStage{}
	})
	ctx = f.service.businessContext(ctx, req, req.scope)
	ctx = f.service.beginIMArtifactTurn(ctx, req)
	instruction := ""
	if st := imTurnStateFromContext(ctx); st != nil {
		instruction = st.executionContext
	}
	if toolHeld {
		require.False(t, imTurnStateFromContext(ctx).saveOnly)
	} else {
		require.Contains(t, instruction, "暂存")
		require.Contains(t, instruction, "禁止发送")
	}
	bindTextOutput(ctx, msg)
	var expected []string
	for i := range texts + binaries {
		name := fmt.Sprintf("draft%d.txt", i)
		data := []byte("正文-" + name)
		if i >= texts {
			name = fmt.Sprintf("draft%d.pdf", i)
			data = []byte{0, byte(i), 255}
			artifact := makeTestArtifact(name, data)
			artifact.SourcePath = "/workspace/output/" + name
			collector.artifacts = append(collector.artifacts, artifact)
		}
		if name == corrupt {
			f.files.files[name] = []byte("damaged")
		} else {
			f.files.files[name] = data
			expected = append(expected, name)
		}
		if i < texts {
			input := map[string]any{"name": name, "content": string(data)}
			if toolHeld {
				input["save_only"] = true
			}
			args, err := json.Marshal(input)
			require.NoError(t, err)
			result, err := octobusiness.NewFileDeliveryTool().Execute(ctx, args)
			require.NoError(t, err)
			require.Equal(t, name != corrupt, result.Success, result.Error)
		}
	}
	answer := f.service.finalizeIMArtifacts(ctx, msg, "已发送附件 [下载](sandbox:fake.pdf)", true)
	require.NotContains(t, answer, "已发送")
	require.NotContains(t, answer, "sandbox:")
	require.Empty(t, f.transport.sent)
	require.False(t, octobusiness.HasDeliveredFile(ctx))
	if binaries == 0 {
		require.Zero(t, collector.snapshots)
		require.Zero(t, collector.collects)
		require.NotContains(t, instruction, "/workspace")
	} else {
		require.Equal(t, 1, collector.collects)
	}
	saved, failed := 0, false
	for _, event := range log.events {
		require.Zero(t, event.Sent+event.Uncertain+event.Failed)
		require.Equal(t, event.Saved, event.Staged)
		saved += event.Saved
		failed = failed || event.SaveFailed
	}
	require.Equal(t, len(expected), saved)
	require.Equal(t, corrupt != "" || len(expected) == 0, failed)
	msg.IsCompleted = true
	text := f.service.persistIMDeliveredText(ctx, msg)
	require.Nil(t, text)
	if texts > 0 && corrupt == "" {
		require.Nil(t, msg.Artifacts)
	}
	recordOctoOutputs(ctx, msg, text)
	item, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
	var rows []types.MessageArtifactRecord
	require.NoError(t, db.Where("message_id = ?", msg.ID).Order("position").Find(&rows).Error)
	require.Len(t, rows, len(expected))
	if len(expected) == 0 {
		require.Error(t, err)
		require.Contains(t, answer, "未能确认")
		require.NotContains(t, answer, "已保存")
		return outputPointer{}
	}
	require.NoError(t, err)
	require.True(t, item.savedBatch())
	require.Len(t, item.Hashes, len(expected))
	require.Contains(t, answer, fmt.Sprintf("已保存 %d 份", len(expected)))
	require.Contains(t, answer, strings.Join(expected, "、"))
	require.Contains(t, answer, time.Unix(item.Expires, 0).UTC().Format("2006-01-02 15:04 UTC"))
	require.Contains(t, answer, "未发送附件")
	if corrupt != "" {
		require.Contains(t, answer, "未能确认保存："+corrupt)
	}
	msg.Artifacts = nil
	for i, row := range rows {
		require.Equal(t, expected[i], row.FileName)
		require.Equal(t, row.ContentHash, item.Hashes[i])
		require.Equal(t, "saved", item.States[i])
		msg.Artifacts = append(msg.Artifacts, row.Artifact())
	}
	require.Equal(t, outputVersion(msg.Artifacts), item.Version)
	f.messages.saved = msg
	f.files.reads = 0
	f.service.artifactCollector = nil
	return item
}

func TestIMSaveOnlyFollowUpCollectsSandboxAndTextTogether(t *testing.T) {
	f := newResendFixture(t)
	item := f.saveDraftBatch(t, 1, 1, "", true)
	require.Equal(t, []string{"saved", "saved"}, item.States)
	require.Zero(t, f.transport.attempts)
}

func TestIMSaveOnlyVerifiedSubset(t *testing.T) {
	for _, tc := range []struct {
		texts, binaries int
		corrupt         string
	}{
		{0, 0, ""},
		{1, 0, "draft0.txt"},
		{3, 0, "draft1.txt"},
		{1, 2, "draft1.pdf"},
		{1, 1, "draft1.pdf"},
		{0, 2, "draft0.pdf"},
	} {
		t.Run(fmt.Sprintf("%d-%d-%s", tc.texts, tc.binaries, tc.corrupt), func(t *testing.T) {
			f := newResendFixture(t)
			item := f.saveDrafts(t, tc.texts, tc.binaries, tc.corrupt)
			if len(item.Hashes) > 0 {
				req := f.admit(t, "owner", "group", "文件发我", "")
				f.service.executeQARequest(req)
				require.Len(t, f.transport.sent, len(item.Hashes))
			}
		})
	}
}

func TestIMSaveOnlyFollowUpStagesWithoutUpload(t *testing.T) {
	for _, tc := range []struct {
		prompt string
		stage  bool
		saved  bool
	}{
		{"随便写", true, true},
		{"随便写", false, false},
		{"不要保存文件", true, false},
		{"不要生成", true, false},
	} {
		t.Run(fmt.Sprintf("%s/stage=%t", tc.prompt, tc.stage), func(t *testing.T) {
			f, _, msgs := newExternalOriginalFixture(t, "group")
			req := f.admit(t, "owner", "group", tc.prompt, "")
			defer req.cancel()
			msg, err := msgs.CreateMessage(req.ctx, &types.Message{
				SessionID: req.session.ID, Role: "assistant", Content: "draft",
			})
			require.NoError(t, err)
			log := &receiptProgressLog{}
			ctx := f.service.businessContext(types.WithoutIMSandboxExecution(req.ctx), req, req.scope)
			ctx = withIMTurnState(ctx, func(st *imTurnState) {
				st.outputBinding = req.octoBinding
				st.processingProgress = log
				if tc.stage {
					st.textOutput = &textOutputStage{}
				}
			})
			ctx = f.service.beginIMArtifactTurn(ctx, req)
			bindTextOutput(ctx, msg)
			require.False(t, imTurnStateFromContext(ctx).saveOnly)
			args := json.RawMessage(`{"name":"draft.md","content":"hello","save_only":true}`)
			result, err := octobusiness.NewFileDeliveryTool().Execute(ctx, args)
			require.NoError(t, err)
			require.Equal(t, tc.saved, result.Success, result.Error)
			require.False(t, octobusiness.HasDeliveredFile(ctx))
			require.Empty(t, f.transport.sent)
			files, uncertain := textOutputSnapshot(ctx)
			require.False(t, uncertain)
			if !tc.saved {
				require.Empty(t, files)
				return
			}
			require.JSONEq(t, `{"name":"draft.md","saved":true,"delivered":false}`, result.Output)
			require.Equal(t, []OutputProgress{{Saved: 1, Staged: 1}}, log.events)
			require.Len(t, files, 1)
			require.Equal(t, "draft.md", files[0].FileName)
			answer := f.service.finalizeIMArtifacts(ctx, msg, "已生成 draft.md", true)
			require.Contains(t, answer, "已保存 1 份原件，按要求未发送附件")
			require.NotContains(t, answer, "文件未确认")
			msg.IsCompleted = true
			recordOctoOutputs(ctx, msg, f.service.persistIMDeliveredText(ctx, msg))
			item, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
			require.NoError(t, err)
			require.True(t, item.savedBatch())
			require.Empty(t, f.transport.sent)
		})
	}
}

func TestIMTextStageRejectsPersistenceOptOutBeforeWrite(t *testing.T) {
	for _, tc := range []struct {
		prompt string
		block  bool
	}{
		{"请勿保存", false},
		{"请发送 Markdown 文件", true},
	} {
		t.Run(tc.prompt, func(t *testing.T) {
			f, _, msgs := newExternalOriginalFixture(t, "group")
			req := f.admit(t, "owner", "group", tc.prompt, "")
			defer req.cancel()
			msg, err := msgs.CreateMessage(req.ctx, &types.Message{SessionID: req.session.ID, Role: "assistant"})
			require.NoError(t, err)
			ctx := f.service.businessContext(req.ctx, req, req.scope)
			ctx = withIMTurnState(ctx, func(st *imTurnState) {
				st.outputBinding = req.octoBinding
				st.textOutput = &textOutputStage{}
				st.prohibitPersistence = tc.block
			})
			bindTextOutput(ctx, msg)
			sink := f.service.stageTextDelivery(func(context.Context, *OctoReportArtifact) error {
				t.Fatal("prohibited text reached the sender")
				return nil
			})
			require.ErrorIs(t, sink(ctx, &OctoReportArtifact{Name: "report.md", Content: "text"}), ErrScopeDenied)
			require.Zero(t, f.service.defaultFileSvc.(*editObjects).writes)
		})
	}
}

func TestIMSaveOnlyNoStageNeverFallsBackToUpload(t *testing.T) {
	f := newResendFixture(t)
	req := f.admit(t, "owner", "group", "创建一个文件，先不要发我", "")
	ctx := f.service.businessContext(types.WithoutIMSandboxExecution(req.ctx), req, req.scope)
	ctx = f.service.beginIMArtifactTurn(ctx, req)
	result, err := octobusiness.NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"draft.txt","content":"draft"}`))
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Empty(t, f.transport.sent)
	require.False(t, octobusiness.HasDeliveredFile(ctx))
}

func TestIMSaveOnlyFollowUpCannotEnterAutoSendProjectBatch(t *testing.T) {
	f, _, msgs := newExternalOriginalFixture(t, "group")
	req := f.admit(t, "owner", "group", "随便写", "")
	defer req.cancel()
	msg, err := msgs.CreateMessage(req.ctx, &types.Message{SessionID: req.session.ID, Role: "assistant"})
	require.NoError(t, err)
	project := &imProjectOutputStage{}
	ctx := f.service.businessContext(req.ctx, req, req.scope)
	ctx = withIMTurnState(ctx, func(st *imTurnState) {
		st.outputBinding = req.octoBinding
		st.textOutput = &textOutputStage{}
		st.projectOutputStage = project
	})
	bindTextOutput(ctx, msg)
	args := json.RawMessage(`{"name":"draft.md","content":"hello","save_only":true}`)
	result, err := octobusiness.NewFileDeliveryTool().Execute(ctx, args)
	require.NoError(t, err)
	require.False(t, result.Success)
	texts, _, _, err := project.snapshotOutputs()
	require.NoError(t, err)
	require.Empty(t, texts)
	require.Empty(t, f.transport.sent)
}

func (*deliveredIMArtifactCollector) DiscardDeliveredText(context.Context, string, types.MessageArtifact) error {
	return nil
}

func (f *deliveredIMArtifactCollector) PersistDeliveredText(
	ctx context.Context, _, _ string, _ uint64, name string, data []byte,
	authorize func(context.Context) error,
) (types.MessageArtifact, error) {
	if err := authorize(ctx); err != nil {
		return types.MessageArtifact{}, err
	}
	return makeTestArtifact(name, data), nil
}

func TestIMRecordsConfirmedTextWithoutSandbox(t *testing.T) {
	scope := &ExecutionScope{
		AccountID: "a", ScopeID: "s", Revision: "r", KnowledgeBaseIDs: []string{"kb"},
		AllowFileDelivery: true,
	}
	adapter := &artifactTestAdapter{scopeTestAdapter: &scopeTestAdapter{scope: scope}}
	req := &qaRequest{
		msg: &IncomingMessage{
			UserID: "u", MessageID: "m", Content: "发送文件 report.txt", ChatType: ChatTypeDirect,
			Extra: map[string]string{},
		},
		channel: &IMChannel{TenantID: 7, Platform: "octo"}, channelID: "channel", adapter: adapter,
	}
	s := wireTestOctoService(&Service{artifactCollector: &deliveredIMArtifactCollector{}})
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(7))
	ctx = types.WithSessionID(ctx, "session")
	ctx = s.businessContext(ctx, req, scope)
	result, err := octobusiness.NewFileDeliveryTool().Execute(
		ctx, json.RawMessage(`{"name":"report.txt","content":"hello"}`),
	)
	require.NoError(t, err)
	require.True(t, result.Success)
	confirmed := renderConfirmedTextDelivery(ctx, "文件已发送：report.txt")
	require.NotContains(t, confirmed, "其他文件")
	mixed := renderConfirmedTextDelivery(ctx, "文件已发送：report.txt 和 [下载](sandbox:missing.pptx)")
	require.Contains(t, mixed, "其他文件是否已生成或发送")
	require.NotContains(t, mixed, "sandbox:")
	msg := &types.Message{ID: "answer", SessionID: "session"}
	s.persistIMDeliveredText(ctx, msg)
	require.Len(t, msg.Artifacts, 1)
	require.Equal(t, "report.txt", msg.Artifacts[0].FileName)
	wrong := &types.Message{ID: "answer", SessionID: "other"}
	s.persistIMDeliveredText(ctx, wrong)
	require.Empty(t, wrong.Artifacts)
}

func (f *fakeIMArtifactCollector) SnapshotIM(
	context.Context, string, string, uint64, uint64, func(string) bool,
) (*appservice.IMArtifactSnapshot, error) {
	f.snapshots++
	return &appservice.IMArtifactSnapshot{}, nil
}

func (f *fakeIMArtifactCollector) CollectIMWithSkipped(
	_ context.Context,
	_ *appservice.IMArtifactSnapshot,
	_ string,
	selected func(string, bool) appservice.IMArtifactSelection,
) (types.MessageArtifacts, int, error) {
	f.collects++
	skipped := 0
	counts := map[string]int{}
	for _, artifact := range f.artifacts {
		counts[artifact.FileName]++
	}
	var result types.MessageArtifacts
	for _, artifact := range f.artifacts {
		relative := strings.TrimPrefix(artifact.SourcePath, "/workspace/output/")
		if relative == "" {
			relative = artifact.FileName
		}
		switch selected(relative, counts[artifact.FileName] > 1) {
		case appservice.IMArtifactExplicit, appservice.IMArtifactCurrentTurn:
			result = append(result, artifact)
		case appservice.IMArtifactNotSelected:
			skipped++
		}
	}
	return result, skipped, f.err
}

func (f *fakeIMArtifactCollector) ValidateIM(context.Context, *appservice.IMArtifactSnapshot, bool) error {
	return nil
}

func imArtifactTestGrant(ctx context.Context) context.Context {
	return types.WithIMSandboxGrant(ctx, types.IMSandboxGrant{
		SessionID: "session", TenantID: 7, ConfigID: "cfg",
		Revalidate: func(context.Context) error { return nil },
	})
}

type memoryIMArtifactFiles struct {
	*stubIMFileService
	files map[string][]byte
}

func (f *memoryIMArtifactFiles) GetFile(_ context.Context, key string) (io.ReadCloser, error) {
	data, ok := f.files[key]
	if !ok {
		return nil, errors.New("missing")
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

type artifactTestAdapter struct {
	*scopeTestAdapter
	sent        []string
	data        [][]byte
	fail        string
	failErr     error
	packageName string
}

func (a *artifactTestAdapter) SendGeneratedFileWithResult(
	ctx context.Context, in *IncomingMessage, name string, data []byte, contentType string,
) (string, error) {
	if err := a.SendGeneratedFile(ctx, in, name, data, contentType); err != nil {
		return "", err
	}
	if a.packageName != "" {
		return a.packageName, nil
	}
	return name, nil
}

func (a *artifactTestAdapter) SendGeneratedFile(
	ctx context.Context, _ *IncomingMessage, name string, data []byte, _ string,
) error {
	if err := octobusiness.ValidateFileDeliveryAuthority(ctx); err != nil {
		return err
	}
	if name == a.fail {
		if a.failErr != nil {
			return a.failErr
		}
		return errors.New("send failed")
	}
	a.sent = append(a.sent, name)
	a.data = append(a.data, append([]byte(nil), data...))
	return nil
}

func makeTestArtifact(name string, data []byte) types.MessageArtifact {
	digest := sha256.Sum256(data)
	return types.MessageArtifact{
		URL: name, FileName: name, FileSize: int64(len(data)), ContentHash: hex.EncodeToString(digest[:]),
	}
}

// K01 measures the saved-artifact reader, not the platform's upload capacity.
func TestIMArtifactReadBoundaryBaseline(t *testing.T) {
	const limit = 20 << 20
	payload := make([]byte, limit+1)
	files := &memoryIMArtifactFiles{files: map[string][]byte{"original": payload[:limit]}}
	svc := &Service{defaultFileSvc: files}
	original := makeTestArtifact("original", payload[:limit])
	data, err := svc.readIMArtifact(t.Context(), original)
	require.NoError(t, err)
	require.Len(t, data, limit)

	files.files["original"] = payload
	for _, item := range []types.MessageArtifact{original, makeTestArtifact("original", payload)} {
		data, err = svc.readIMArtifact(t.Context(), item)
		require.Error(t, err)
		require.Empty(t, data)
	}
}

func TestIMArtifactTurnDeliversBoundedBinaryAndReportsPartialFailure(t *testing.T) {
	data := []byte{0, 1, 255, 2}
	first := makeTestArtifact("example.pdf", data)
	second := makeTestArtifact("example.txt", []byte("hello"))
	private := makeTestArtifact("private.csv", []byte("private"))
	private.SourcePath = "/workspace/output/tmp/private.csv"
	scope := &ExecutionScope{
		AccountID: "account", ScopeID: "scope", Revision: "r",
		KnowledgeBaseIDs: []string{"kb"}, AllowFileDelivery: true,
	}
	adapter := &artifactTestAdapter{
		scopeTestAdapter: &scopeTestAdapter{scope: scope}, fail: second.FileName, packageName: "example.pdf.zip",
	}
	agent := &types.CustomAgent{TenantID: 7}
	agent.Config.SandboxConfigID = "cfg"
	req := &qaRequest{
		msg: &IncomingMessage{
			UserID:    "user",
			MessageID: "message",
			Content:   "请生成文件并发送给我",
			ChatType:  ChatTypeDirect,
			Extra:     map[string]string{},
		},
		channel: &IMChannel{TenantID: 7, Platform: "octo"}, channelID: "channel",
		session: &types.Session{ID: "session", TenantID: 7}, agent: agent, adapter: adapter, scope: scope,
	}
	collector := &fakeIMArtifactCollector{artifacts: types.MessageArtifacts{first, second, private}}
	s := wireTestOctoService(&Service{
		artifactCollector: collector,
		defaultFileSvc: &memoryIMArtifactFiles{
			files: map[string][]byte{first.URL: data, second.URL: []byte("hello")},
		},
	})
	ctx := s.businessContext(context.Background(), req, scope)
	ctx = imArtifactTestGrant(ctx)
	ctx = s.beginIMArtifactTurn(ctx, req)
	message := &types.Message{ID: "answer"}
	answer := s.finishIMArtifactTurn(ctx, message,
		"附件已发送。已整理：请点击下载：[下载PDF](sandbox:example.pdf)、![文本](sandbox:example.txt)。正文保留。")
	require.Equal(t, 1, collector.snapshots)
	require.Equal(t, 1, collector.collects)
	require.Equal(t, []string{"example.pdf"}, adapter.sent)
	require.Equal(t, data, adapter.data[0])
	require.Len(t, message.Artifacts, 2)
	require.Contains(t, answer, "已发送文件：example.pdf.zip（包含 example.pdf）")
	require.Contains(t, answer, "请下载 ZIP 压缩包并解压后查看其中的文件。")
	require.Contains(t, answer, "文件发送状态待确认")
	require.Contains(t, answer, "正文保留。")
	require.NotContains(t, answer, "请点击下载")
	require.NotContains(t, answer, "!文本")
	require.NotContains(t, answer, "sandbox:example.pdf")
	require.NotContains(t, answer, "sandbox:example.txt")
	require.Contains(t, answer, "文件发送状态未知，请先检查会话再重试：example.txt")
}

func TestRenderIMArtifactAnswer(t *testing.T) {
	tests := []struct {
		name, answer string
		names        []string
		uncertain    bool
		want         string
	}{
		{"image and download", "说明。请点击下载：![下载图片](sandbox:pic.png)！", []string{"pic.png"}, false, "说明。pic.png！"},
		{
			"other links untouched", "![图](sandbox:other.png) [报告](sandbox:report.pdf)",
			[]string{"report.pdf"},
			false, "![图](sandbox:other.png) 报告",
		},
		{"uncertain", "文件已发送。[下载](sandbox:report.pdf) 正常回答。", nil, true, "文件发送状态待确认。report.pdf 正常回答。"},
		{"ordinary punctuation", "注意！[报告](sandbox:report.pdf)", nil, false, "注意！报告"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, renderIMArtifactAnswer(tc.answer, tc.names, tc.uncertain))
		})
	}
}

func TestIMGroupCreationWithoutSendDoesNotStartCapture(t *testing.T) {
	scope := &ExecutionScope{
		AccountID:         "a",
		ScopeID:           "s",
		Revision:          "r",
		KnowledgeBaseIDs:  []string{"kb"},
		AllowFileDelivery: true,
	}
	adapter := &artifactTestAdapter{scopeTestAdapter: &scopeTestAdapter{scope: scope}}
	collector := &fakeIMArtifactCollector{}
	req := &qaRequest{
		msg: &IncomingMessage{
			UserID:    "u",
			MessageID: "m",
			Content:   "只生成 report.pdf，保存在沙箱",
			ChatType:  ChatTypeGroup,
			Extra:     map[string]string{},
		},
		channel: &IMChannel{TenantID: 7, Platform: "octo"}, channelID: "channel",
		session: &types.Session{
			ID:       "session",
			TenantID: 7,
		}, agent: &types.CustomAgent{TenantID: 7}, adapter: adapter, scope: scope,
	}
	s := wireTestOctoService(&Service{artifactCollector: collector})
	ctx := imArtifactTestGrant(s.businessContext(context.Background(), req, scope))
	ctx = s.beginIMArtifactTurn(ctx, req)
	_ = s.finishIMArtifactTurn(ctx, &types.Message{ID: "answer"}, "[报告](sandbox:report.pdf)")
	require.Zero(t, collector.snapshots)
	require.Empty(t, adapter.sent)
}

func TestIMArtifactTurnRechecksScopeAndContent(t *testing.T) {
	scope := &ExecutionScope{
		AccountID:         "a",
		ScopeID:           "s",
		Revision:          "r",
		KnowledgeBaseIDs:  []string{"kb"},
		AllowFileDelivery: true,
	}
	adapter := &artifactTestAdapter{scopeTestAdapter: &scopeTestAdapter{scope: scope}}
	agent := &types.CustomAgent{TenantID: 7}
	agent.Config.SandboxConfigID = "cfg"
	req := &qaRequest{
		msg: &IncomingMessage{
			UserID:    "u",
			MessageID: "m",
			Content:   "请发送 file.txt",
			ChatType:  ChatTypeGroup,
			Extra:     map[string]string{},
		},
		channel: &IMChannel{TenantID: 7, Platform: "octo"}, channelID: "channel",
		session: &types.Session{ID: "session", TenantID: 7}, agent: agent, adapter: adapter, scope: scope,
	}
	file := makeTestArtifact("file.txt", []byte("expected"))
	collector := &fakeIMArtifactCollector{artifacts: types.MessageArtifacts{file}}
	s := wireTestOctoService(&Service{artifactCollector: collector, defaultFileSvc: &memoryIMArtifactFiles{
		files: map[string][]byte{file.URL: []byte("modified")},
	}})
	ctx := s.businessContext(context.Background(), req, scope)
	ctx = imArtifactTestGrant(ctx)
	ctx = s.beginIMArtifactTurn(ctx, req)
	answer := s.finishIMArtifactTurn(ctx, &types.Message{ID: "answer"}, "未成功发送文件。已生成 [下载](sandbox:file.txt)")
	require.Contains(t, answer, "文件发送失败")
	require.Contains(t, answer, "未成功发送文件。")
	require.NotContains(t, answer, "已生成")
	require.NotContains(t, answer, "sandbox:")
	require.Empty(t, adapter.sent, "changed bytes must never leave the workspace")

	ctx = s.businessContext(context.Background(), req, scope)
	ctx = imArtifactTestGrant(ctx)
	ctx = s.beginIMArtifactTurn(ctx, req)
	scope.AllowFileDelivery = false
	answer = s.finishIMArtifactTurn(ctx, &types.Message{ID: "answer-2"}, "未能成功生成文件。")
	require.Equal(t, "未能成功生成文件。", answer)
	answer = s.finishIMArtifactTurn(ctx, &types.Message{ID: "answer-3"}, "已生成文件。")
	require.Contains(t, answer, "文件发送未完成")
	require.NotContains(t, answer, "已生成")
	require.Equal(t, 1, collector.collects, "revocation must prevent collection")
	require.Empty(t, adapter.sent)
}

func TestIMFullOutputConnectsAgentCompletionToFileDelivery(t *testing.T) {
	data := []byte{0x25, 0x50, 0x44, 0x46, 0x00, 0xff}
	file := makeTestArtifact("sample.pdf", data)
	scope := &ExecutionScope{
		AccountID: "account", ScopeID: "scope", Revision: "r",
		KnowledgeBaseIDs: []string{"kb"}, AllowFileDelivery: true,
	}
	adapter := &artifactTestAdapter{scopeTestAdapter: &scopeTestAdapter{scope: scope}}
	agent := &types.CustomAgent{TenantID: 7, Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning}}
	req := &qaRequest{
		msg: &IncomingMessage{
			UserID:    "user",
			MessageID: "question",
			Content:   "请生成 PDF 文件",
			ChatType:  ChatTypeDirect,
			Extra:     map[string]string{},
		},
		channel: &IMChannel{TenantID: 7, Platform: "octo"}, channelID: "channel",
		session: &types.Session{ID: "session", TenantID: 7}, agent: agent, adapter: adapter, scope: scope,
	}
	messages := &fullOutputMessageService{}
	s := wireTestOctoService(&Service{
		artifactCollector: &fakeIMArtifactCollector{artifacts: types.MessageArtifacts{file}},
		defaultFileSvc:    &memoryIMArtifactFiles{files: map[string][]byte{file.URL: data}},
		messageService:    messages,
		streamManager:     &fullOutputStreamManager{},
		sessionService: &exitSessionService{run: func(ctx context.Context, bus *event.EventBus) error {
			return bus.Emit(ctx, event.Event{
				Type: event.EventAgentComplete,
				Data: event.AgentCompleteData{FinalAnswer: "已生成 [报告](sandbox:sample.pdf)"},
			})
		}},
	})
	ctx := imArtifactTestGrant(s.businessContext(context.Background(), req, scope))
	ctx = s.beginIMArtifactTurn(ctx, req)
	answer, err := s.runQA(ctx, req.session, req.msg.Content, agent, nil, nil, nil, "user", nil)
	require.NoError(t, err)
	require.Equal(t, []string{"sample.pdf"}, adapter.sent)
	require.Equal(t, data, adapter.data[0])
	require.Contains(t, answer, "已发送文件：sample.pdf")
	require.NotContains(t, answer, "sandbox:sample.pdf")
	saved := messages.latestUpdate()
	require.NotNil(t, saved)
	require.Len(t, saved.Artifacts, 1)
	require.True(t, saved.IsCompleted)
}

func TestIMGroupNaturalRequestUsesReferencedFiles(t *testing.T) {
	scope := &ExecutionScope{
		AccountID:         "a",
		ScopeID:           "s",
		Revision:          "r",
		KnowledgeBaseIDs:  []string{"kb"},
		AllowFileDelivery: true,
	}
	adapter := &artifactTestAdapter{scopeTestAdapter: &scopeTestAdapter{scope: scope}}
	report := makeTestArtifact("report.pdf", []byte("report"))
	private := makeTestArtifact("private.csv", []byte("private"))
	private.SourcePath = "/workspace/output/tmp/private.csv"
	collector := &fakeIMArtifactCollector{artifacts: types.MessageArtifacts{report, private}}
	req := &qaRequest{
		msg: &IncomingMessage{
			UserID:    "u",
			MessageID: "m",
			Content:   "请生成 PDF 文件并发送给我",
			ChatType:  ChatTypeGroup,
			Extra:     map[string]string{},
		},
		channel: &IMChannel{TenantID: 7, Platform: "octo"}, channelID: "channel",
		session: &types.Session{
			ID:       "session",
			TenantID: 7,
		}, agent: &types.CustomAgent{TenantID: 7}, adapter: adapter, scope: scope,
	}
	s := wireTestOctoService(&Service{
		artifactCollector: collector,
		defaultFileSvc: &memoryIMArtifactFiles{
			files: map[string][]byte{report.URL: []byte("report"), private.URL: []byte("private")},
		},
	})
	ctx := imArtifactTestGrant(s.businessContext(context.Background(), req, scope))
	ctx = s.beginIMArtifactTurn(ctx, req)
	answer := s.finishIMArtifactTurn(
		ctx,
		&types.Message{ID: "first"},
		"[报告](sandbox:report.pdf) [明细](sandbox:private.csv)",
	)
	require.Equal(t, []string{"report.pdf"}, adapter.sent)
	require.Contains(t, answer, "已发送文件")

	req.msg.Content = "请发送 report.pdf"
	ctx = imArtifactTestGrant(s.businessContext(context.Background(), req, scope))
	ctx = s.beginIMArtifactTurn(ctx, req)
	answer = s.finishIMArtifactTurn(ctx, &types.Message{ID: "second"}, "报告已准备。")
	require.Equal(t, []string{"report.pdf", "report.pdf"}, adapter.sent)
	require.Contains(t, answer, "已发送文件：report.pdf")
}

func TestIMGroupTemporaryAndAmbiguousNamesFailClosed(t *testing.T) {
	scope := &ExecutionScope{
		AccountID:         "a",
		ScopeID:           "s",
		Revision:          "r",
		KnowledgeBaseIDs:  []string{"kb"},
		AllowFileDelivery: true,
	}
	adapter := &artifactTestAdapter{scopeTestAdapter: &scopeTestAdapter{scope: scope}}
	one := makeTestArtifact("report.pdf", []byte("one"))
	one.URL = "one"
	one.SourcePath = "/workspace/output/a/report.pdf"
	two := makeTestArtifact("report.pdf", []byte("two"))
	two.URL = "two"
	two.SourcePath = "/workspace/output/b/report.pdf"
	temp := makeTestArtifact("draft.csv", []byte("tmp"))
	temp.SourcePath = "/workspace/output/tmp/draft.csv"
	collector := &fakeIMArtifactCollector{artifacts: types.MessageArtifacts{one, two, temp}}
	req := &qaRequest{
		msg: &IncomingMessage{
			UserID:    "u",
			MessageID: "m",
			Content:   "请发送 report.pdf 和 draft.csv",
			ChatType:  ChatTypeGroup,
			Extra:     map[string]string{},
		},
		channel: &IMChannel{TenantID: 7, Platform: "octo"}, channelID: "channel",
		session: &types.Session{
			ID:       "session",
			TenantID: 7,
		}, agent: &types.CustomAgent{TenantID: 7}, adapter: adapter, scope: scope,
	}
	s := wireTestOctoService(&Service{
		artifactCollector: collector,
		defaultFileSvc: &memoryIMArtifactFiles{
			files: map[string][]byte{"one": []byte("one"), "two": []byte("two"), temp.URL: []byte("tmp")},
		},
	})
	ctx := imArtifactTestGrant(s.businessContext(context.Background(), req, scope))
	ctx = s.beginIMArtifactTurn(ctx, req)
	_ = s.finishIMArtifactTurn(ctx, &types.Message{ID: "first"}, "答复")
	require.Empty(t, adapter.sent, "a basename cannot select multiple paths or an unrequested temporary path")

	req.msg.Content = "请发送 a/report.pdf 和 b/report.pdf"
	ctx = imArtifactTestGrant(s.businessContext(context.Background(), req, scope))
	ctx = s.beginIMArtifactTurn(ctx, req)
	_ = s.finishIMArtifactTurn(ctx, &types.Message{ID: "second"}, "答复")
	require.Equal(t, []string{"report.pdf", "report.pdf"}, adapter.sent)
	require.Equal(t, [][]byte{[]byte("one"), []byte("two")}, adapter.data)

	req.msg.Content = "请发送 tmp/draft.csv"
	ctx = imArtifactTestGrant(s.businessContext(context.Background(), req, scope))
	ctx = s.beginIMArtifactTurn(ctx, req)
	_ = s.finishIMArtifactTurn(ctx, &types.Message{ID: "third"}, "答复")
	require.Equal(t, []string{"report.pdf", "report.pdf", "draft.csv"}, adapter.sent)
	require.Equal(t, []byte("tmp"), adapter.data[2])
}

func TestIMGroupAmbiguousRootNeedsAnExplicitRelativePath(t *testing.T) {
	scope := &ExecutionScope{
		AccountID:         "a",
		ScopeID:           "s",
		Revision:          "r",
		KnowledgeBaseIDs:  []string{"kb"},
		AllowFileDelivery: true,
	}
	adapter := &artifactTestAdapter{scopeTestAdapter: &scopeTestAdapter{scope: scope}}
	root := makeTestArtifact("report.pdf", []byte("root"))
	root.URL, root.SourcePath = "root", "/workspace/output/report.pdf"
	nested := makeTestArtifact("report.pdf", []byte("nested"))
	nested.URL, nested.SourcePath = "nested", "/workspace/output/sub/report.pdf"
	req := &qaRequest{
		msg: &IncomingMessage{
			UserID:    "u",
			MessageID: "m",
			Content:   "请发送 report.pdf",
			ChatType:  ChatTypeGroup,
			Extra:     map[string]string{},
		},
		channel: &IMChannel{TenantID: 7, Platform: "octo"}, channelID: "channel",
		session: &types.Session{
			ID:       "session",
			TenantID: 7,
		}, agent: &types.CustomAgent{TenantID: 7}, adapter: adapter, scope: scope,
	}
	s := wireTestOctoService(&Service{
		artifactCollector: &fakeIMArtifactCollector{artifacts: types.MessageArtifacts{root, nested}},
		defaultFileSvc: &memoryIMArtifactFiles{
			files: map[string][]byte{"root": []byte("root"), "nested": []byte("nested")},
		},
	})
	ctx := imArtifactTestGrant(s.businessContext(context.Background(), req, scope))
	ctx = s.beginIMArtifactTurn(ctx, req)
	_ = s.finishIMArtifactTurn(ctx, &types.Message{ID: "first"}, "答复")
	require.Empty(t, adapter.sent)
	req.msg.Content = "请发送 ./report.pdf"
	ctx = imArtifactTestGrant(s.businessContext(context.Background(), req, scope))
	ctx = s.beginIMArtifactTurn(ctx, req)
	_ = s.finishIMArtifactTurn(ctx, &types.Message{ID: "second"}, "答复")
	require.Equal(t, []string{"report.pdf"}, adapter.sent)
	require.Equal(t, [][]byte{[]byte("root")}, adapter.data)
}

func TestIMPPTRequestCollectsAndDeliversRealOutput(t *testing.T) {
	for _, tc := range []struct {
		name, request, answer string
		chat                  ChatType
	}{
		{"direct-link", "请生成一个PPT", "已生成 [下载PPT](sandbox:mofang_pro_intro.pptx)", ChatTypeDirect},
		{"direct-name", "请生成一个PPT", "已生成 mofang_pro_intro.pptx。", ChatTypeDirect},
		{"group-link", "生成PPT给我", "已生成 [下载PPT](sandbox:mofang_pro_intro.pptx)", ChatTypeGroup},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scope := &ExecutionScope{
				AccountID: "a", ScopeID: "s", Revision: "r", KnowledgeBaseIDs: []string{"kb"}, AllowFileDelivery: true,
			}
			adapter := &artifactTestAdapter{scopeTestAdapter: &scopeTestAdapter{scope: scope}}
			file := makeTestArtifact("mofang_pro_intro.pptx", []byte("real presentation"))
			collector := &fakeIMArtifactCollector{artifacts: types.MessageArtifacts{file}}
			req := &qaRequest{
				msg:     &IncomingMessage{UserID: "u", MessageID: "m", Content: tc.request, ChatType: tc.chat},
				channel: &IMChannel{TenantID: 7, Platform: "octo"}, channelID: "channel",
				session: &types.Session{ID: "session", TenantID: 7}, agent: &types.CustomAgent{TenantID: 7},
				adapter: adapter, scope: scope,
			}
			files := map[string][]byte{file.URL: []byte("real presentation")}
			s := wireTestOctoService(&Service{
				artifactCollector: collector,
				defaultFileSvc:    &memoryIMArtifactFiles{files: files},
			})
			ctx := s.beginIMArtifactTurn(imArtifactTestGrant(s.businessContext(context.Background(), req, scope)), req)
			instruction := ""
			if st := imTurnStateFromContext(ctx); st != nil {
				instruction = st.executionContext
			}
			require.Contains(t, instruction, "/workspace/output/")
			result := s.finishIMArtifactTurn(ctx, &types.Message{ID: "answer"}, tc.answer)
			require.Equal(t, 1, collector.snapshots)
			require.Equal(t, []string{file.FileName}, adapter.sent)
			require.Contains(t, result, "已发送文件：mofang_pro_intro.pptx")
			require.NotContains(t, result, "sandbox:")
		})
	}
}

func TestIMUnconfirmedFileClaimsAndLinks(t *testing.T) {
	s := &Service{}
	req := &qaRequest{channel: &IMChannel{Platform: "octo"}, msg: &IncomingMessage{Content: "请生成PPT"}}
	ctx := s.beginIMArtifactTurn(context.Background(), req)
	answer := s.finishIMArtifactTurn(ctx, &types.Message{},
		"已生成并发送文件：[下载](sandbox:mofang_pro_intro.pptx)，备用 sandbox:missing.pptx")
	require.NotContains(t, answer, "sandbox:")
	require.NotContains(t, answer, "已生成")
	require.Contains(t, answer, "文件未确认生成或发送")
}

func TestIMSaveOnlyLeavesOtherPlatformsAlone(t *testing.T) {
	s := &Service{}
	req := &qaRequest{channel: &IMChannel{Platform: "feishu"}, msg: &IncomingMessage{Content: "创建三个文件，暂不发"}}
	ctx := s.beginIMArtifactTurn(context.Background(), req)
	require.Nil(t, imTurnStateFromContext(ctx))
	require.Equal(t, "正常答复", s.finishIMArtifactTurn(ctx, &types.Message{}, "正常答复"))
}

func TestIMPPTGroupAdmissionKeepsSendAndPermissionBoundaries(t *testing.T) {
	for _, tc := range []struct {
		text    string
		allowed bool
		want    int
	}{
		{"生成PPT给我", true, 1},
		{"生成PPT，不要发送", true, 1},
		{"分别生成三个文件，先不发", true, 1},
		{"创建3个文件先不要发我", true, 1},
		{"先创建文件，暂不发", true, 1},
		{"创建文件，先不发", true, 1},
		{"创建文件，先不要发我", false, 0},
		{"不要创建文件，也不要发", true, 0},
		{"生成文件，只在沙箱保存", true, 0},
		{"生成幻灯片", true, 1},
		{"生成PPT给我", false, 0},
	} {
		t.Run(tc.text, func(t *testing.T) {
			scope := &ExecutionScope{
				AccountID: "a", ScopeID: "s", Revision: "r", KnowledgeBaseIDs: []string{"kb"},
				AllowFileDelivery: tc.allowed,
			}
			adapter := &artifactTestAdapter{scopeTestAdapter: &scopeTestAdapter{scope: scope}}
			collector := &fakeIMArtifactCollector{}
			req := &qaRequest{
				msg:     &IncomingMessage{UserID: "u", MessageID: "m", Content: tc.text, ChatType: ChatTypeGroup},
				channel: &IMChannel{TenantID: 7, Platform: "octo"}, channelID: "channel",
				session: &types.Session{ID: "session", TenantID: 7}, agent: &types.CustomAgent{TenantID: 7},
				adapter: adapter, scope: scope,
			}
			s := wireTestOctoService(&Service{artifactCollector: collector})
			_ = s.beginIMArtifactTurn(imArtifactTestGrant(s.businessContext(context.Background(), req, scope)), req)
			require.Equal(t, tc.want, collector.snapshots)
		})
	}
}

func TestIMMultiFileHTMLAndPPTXDeliversBothWithoutLiteralAnswerNames(t *testing.T) {
	scope := &ExecutionScope{
		AccountID: "a", ScopeID: "s", Revision: "r", KnowledgeBaseIDs: []string{"kb"}, AllowFileDelivery: true,
	}
	adapter := &artifactTestAdapter{scopeTestAdapter: &scopeTestAdapter{scope: scope}}
	htmlFile := makeTestArtifact("bot对话测试专区-群与子区说明.html", []byte("<html><body>ok</body></html>"))
	htmlFile.SourcePath = "/workspace/output/bot对话测试专区-群与子区说明.html"
	pptxFile := makeTestArtifact("bot对话测试专区-群与子区说明.pptx", []byte("PKpptx"))
	pptxFile.SourcePath = "/workspace/output/bot对话测试专区-群与子区说明.pptx"
	collector := &fakeIMArtifactCollector{artifacts: types.MessageArtifacts{htmlFile, pptxFile}}
	req := &qaRequest{
		msg: &IncomingMessage{
			UserID: "u", MessageID: "m",
			Content:  "@秒针业问 介绍本群子区，并生成html和pptx介绍给我",
			ChatType: ChatTypeGroup, Extra: map[string]string{},
		},
		channel: &IMChannel{TenantID: 7, Platform: "octo"}, channelID: "channel",
		session: &types.Session{ID: "session", TenantID: 7}, agent: &types.CustomAgent{TenantID: 7},
		adapter: adapter, scope: scope,
	}
	s := wireTestOctoService(&Service{
		artifactCollector: collector,
		defaultFileSvc: &memoryIMArtifactFiles{
			files: map[string][]byte{
				htmlFile.URL: []byte("<html><body>ok</body></html>"),
				pptxFile.URL: []byte("PKpptx"),
			},
		},
	})
	ctx := s.beginIMArtifactTurn(imArtifactTestGrant(s.businessContext(context.Background(), req, scope)), req)
	msg := &types.Message{ID: "answer"}
	// Model summarizes with friendly labels instead of repeating exact filenames.
	result := s.finishIMArtifactTurn(ctx, msg, "已生成两份介绍文件：\n- 群与子区说明 HTML\n- 群与子区说明 PPTX")
	require.Equal(t, []string{htmlFile.FileName, pptxFile.FileName}, adapter.sent)
	require.Len(t, msg.Artifacts, 2)
	require.Contains(t, result, htmlFile.FileName)
	require.Contains(t, result, pptxFile.FileName)
}

func TestIMMoreThanFiveFilesBundlesIntoSingleZip(t *testing.T) {
	scope := &ExecutionScope{
		AccountID: "a", ScopeID: "s", Revision: "r", KnowledgeBaseIDs: []string{"kb"}, AllowFileDelivery: true,
	}
	adapter := &artifactTestAdapter{scopeTestAdapter: &scopeTestAdapter{scope: scope}}
	var artifacts types.MessageArtifacts
	fileMap := map[string][]byte{}
	for i := 1; i <= 6; i++ {
		name := "chart_" + string(rune('0'+i)) + ".png"
		data := []byte("imgdata-" + name)
		art := makeTestArtifact(name, data)
		art.SourcePath = "/workspace/output/" + name
		artifacts = append(artifacts, art)
		fileMap[art.URL] = data
	}
	req := &qaRequest{
		msg: &IncomingMessage{
			UserID: "u", MessageID: "m", Content: "请生成 6 张图表给我", ChatType: ChatTypeDirect, Extra: map[string]string{},
		},
		channel: &IMChannel{TenantID: 7, Platform: "octo"}, channelID: "channel",
		session: &types.Session{ID: "session", TenantID: 7}, agent: &types.CustomAgent{TenantID: 7},
		adapter: adapter, scope: scope,
	}
	s := wireTestOctoService(&Service{
		artifactCollector: &fakeIMArtifactCollector{artifacts: artifacts},
		defaultFileSvc:    &memoryIMArtifactFiles{files: fileMap},
	})
	ctx := s.beginIMArtifactTurn(imArtifactTestGrant(s.businessContext(context.Background(), req, scope)), req)
	result := s.finishIMArtifactTurn(ctx, &types.Message{ID: "answer"}, "已生成 6 张图表。")
	require.Equal(t, []string{"outputs-bundle.zip"}, adapter.sent)
	require.Contains(t, result, "outputs-bundle.zip")
	require.Contains(t, result, "chart_1.png")
	require.Contains(t, result, "chart_6.png")
}

func TestIMOpenEndedFifteenFileTypesDeliversAllFifteenInBundleZip(t *testing.T) {
	scope := &ExecutionScope{
		AccountID: "a", ScopeID: "s", Revision: "r", KnowledgeBaseIDs: []string{"kb"}, AllowFileDelivery: true,
	}
	adapter := &artifactTestAdapter{scopeTestAdapter: &scopeTestAdapter{scope: scope}}
	names := []string{
		"01-yewen-intro.md", "02-yewen-intro.html", "03-yewen-intro.txt", "04-yewen-intro.json",
		"05-yewen-intro.csv", "06-yewen-intro.yaml", "07-yewen-intro.xml", "08-yewen-intro.rtf",
		"09-yewen-intro.svg", "10-yewen-intro.tex", "11-yewen-intro.docx", "12-yewen-intro.xlsx",
		"13-yewen-intro.pptx", "14-yewen-intro.pdf", "15-yewen-intro.toml",
	}
	var artifacts types.MessageArtifacts
	fileMap := map[string][]byte{}
	for _, name := range names {
		data := []byte("content-" + name)
		art := makeTestArtifact(name, data)
		art.SourcePath = "/workspace/output/" + name
		artifacts = append(artifacts, art)
		fileMap[art.URL] = data
	}
	req := &qaRequest{
		msg: &IncomingMessage{
			UserID: "u", MessageID: "m",
			Content:  "使用Markdown、HTML、Word (.docx)、JSON、CSV、PPT、PDF包括不限于等15种文件类型方式简短介绍你自己，并文件给我。",
			ChatType: ChatTypeGroup, Extra: map[string]string{},
		},
		channel: &IMChannel{TenantID: 7, Platform: "octo"}, channelID: "channel",
		session: &types.Session{ID: "session", TenantID: 7}, agent: &types.CustomAgent{TenantID: 7},
		adapter: adapter, scope: scope,
	}
	s := wireTestOctoService(&Service{
		artifactCollector: &fakeIMArtifactCollector{artifacts: artifacts},
		defaultFileSvc:    &memoryIMArtifactFiles{files: fileMap},
	})
	ctx := s.beginIMArtifactTurn(imArtifactTestGrant(s.businessContext(context.Background(), req, scope)), req)
	msg := &types.Message{ID: "answer"}
	result := s.finishIMArtifactTurn(ctx, msg, "15种格式已全部生成。")
	require.Equal(t, []string{"outputs-bundle.zip"}, adapter.sent)
	require.Len(t, msg.Artifacts, 15)
	for _, name := range names {
		require.Contains(t, result, name)
	}
}

const (
	missingOutputFooter    = "未发送文件：本轮未检测到可投递的成品文件，请检查生成结果后重试。"
	mismatchedOutputFooter = "未发送文件：输出目录中存在文件，但与本轮要求的文件名或路径不匹配，请明确目标文件名后重试。"
)

func TestArtifactMissingFooterSkippedOnPureTextClarification(t *testing.T) {
	newSetup := func(query string, collectorErr error) (*Service, *qaRequest, *artifactTestAdapter, context.Context) {
		scope := &ExecutionScope{
			AccountID: "a", ScopeID: "s", Revision: "r",
			KnowledgeBaseIDs: []string{"kb"}, AllowFileDelivery: true,
		}
		adapter := &artifactTestAdapter{scopeTestAdapter: &scopeTestAdapter{scope: scope}}
		agent := &types.CustomAgent{
			TenantID: 7,
			Config:   types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning, SandboxConfigID: "cfg"},
		}
		req := &qaRequest{
			msg: &IncomingMessage{
				UserID: "u", MessageID: "m", Content: query, ChatType: ChatTypeDirect, Extra: map[string]string{},
			},
			channel: &IMChannel{TenantID: 7, Platform: "octo"}, channelID: "channel",
			session: &types.Session{ID: "session", TenantID: 7}, agent: agent, adapter: adapter, scope: scope,
		}
		collector := &fakeIMArtifactCollector{err: collectorErr}
		s := wireTestOctoService(&Service{
			artifactCollector: collector,
			messageService:    &fullOutputMessageService{},
			streamManager:     &fullOutputStreamManager{},
		})
		ctx := imArtifactTestGrant(s.businessContext(context.Background(), req, scope))
		ctx = s.beginIMArtifactTurn(ctx, req)
		return s, req, adapter, ctx
	}

	const fileQuery = "请帮我整理这份文档并生成 .md 文件发送给我"

	t.Run("follow-up receives output guidance without requiring a file", func(t *testing.T) {
		s, _, adapter, ctx := newSetup("随便写", nil)
		st := imTurnStateFromContext(ctx)
		require.NotNil(t, st)
		require.Contains(t, st.executionContext, "若本轮经多轮上下文确认需生成文件交付，请将成品统一放入 /workspace/output/")
		require.False(t, st.fileRequest)
		require.NotNil(t, st.artifactTurn)
		require.False(t, st.artifactTurn.explicitRequest)
		const reply = "请补充一下主题。"
		require.Equal(t, reply, s.finishIMArtifactTurn(ctx, &types.Message{ID: "answer"}, reply))
		require.Empty(t, adapter.sent)
	})

	t.Run("confirmation is not evidence of delivery", func(t *testing.T) {
		const reply = "已确认文件已发送，请查收。"
		for _, sendFailed := range []bool{false, true} {
			s, _, adapter, ctx := newSetup("请生成并发送 a.pdf", nil)
			want := missingOutputFooter
			if sendFailed {
				data := []byte("report")
				file := makeTestArtifact("a.pdf", data)
				s.artifactCollector.(*fakeIMArtifactCollector).artifacts = types.MessageArtifacts{file}
				s.defaultFileSvc = &memoryIMArtifactFiles{files: map[string][]byte{file.URL: data}}
				adapter.fail, adapter.failErr = file.FileName, teamFileFailure{}
				want = "文件发送失败：a.pdf。"
			}
			got := s.finishIMArtifactTurn(ctx, &types.Message{ID: "answer"}, reply)
			require.NotContains(t, got, "已发送")
			require.Contains(t, got, "文件发送状态待确认")
			require.Contains(t, got, want)
			require.Empty(t, adapter.sent)
		}
	})

	t.Run("pure text clarification skips missing-file footer", func(t *testing.T) {
		s, _, adapter, ctx := newSetup(fileQuery, nil)
		reply := "我已经完成了背景梳理，请先说明需要整理哪部分内容后再生成 .md 文件。"
		got := s.finishIMArtifactTurn(ctx, &types.Message{ID: "answer"}, reply)
		require.Equal(t, reply, got)
		require.NotContains(t, got, "未发送文件")
		require.NotContains(t, got, "未找到可确认属于本轮的目标文件")
		require.Empty(t, adapter.sent)
	})

	t.Run("read-only tools on WantsFileDelivery skip missing-file footer in runQA and stream", func(t *testing.T) {
		for _, stream := range []bool{false, true} {
			s, req, _, ctx := newSetup(fileQuery, nil)
			reply := "已查阅知识库和工作区列表，请问需要输出哪一章节的 Markdown？"
			s.sessionService = &exitSessionService{run: func(runCtx context.Context, bus *event.EventBus) error {
				for _, toolName := range []string{agenttools.ToolSearchKnowledge, agenttools.ToolListSandboxFiles, agenttools.ToolReadFile} {
					require.NoError(t, bus.EmitAndWait(runCtx, event.Event{
						Type: event.EventAgentToolCall,
						Data: event.AgentToolCallData{ToolCallID: "call-" + toolName, ToolName: toolName},
					}))
					require.NoError(t, bus.EmitAndWait(runCtx, event.Event{
						Type: event.EventAgentToolResult,
						Data: event.AgentToolResultData{ToolCallID: "call-" + toolName, ToolName: toolName, Success: true},
					}))
				}
				require.NoError(t, bus.Emit(runCtx, event.Event{
					Type: event.EventAgentFinalAnswer,
					Data: event.AgentFinalAnswerData{Content: reply, Done: true},
				}))
				return bus.EmitAndWait(runCtx, event.Event{
					Type: event.EventAgentComplete,
					Data: event.AgentCompleteData{FinalAnswer: reply},
				})
			}}
			if stream {
				streamAdapter := &struct {
					*fullOutputAdapter
					*artifactTestAdapter
				}{
					fullOutputAdapter:   &fullOutputAdapter{order: &fullOutputOrder{}},
					artifactTestAdapter: req.adapter.(*artifactTestAdapter),
				}
				err := s.handleMessageStream(
					ctx, req.msg, req.session, req.agent, nil, nil, nil, streamAdapter, streamAdapter, "u", nil,
				)
				require.NoError(t, err)
				require.Equal(t, reply, streamAdapter.finalContent)
				require.NotContains(t, streamAdapter.finalContent, "未发送文件")
			} else {
				got, err := s.runQA(ctx, req.session, req.msg.Content, req.agent, nil, nil, nil, "u", nil)
				require.NoError(t, err)
				require.Equal(t, reply, got)
				require.NotContains(t, got, "未发送文件")
			}
		}
	})

	t.Run("trigger a: sandbox link preserves missing-file footer", func(t *testing.T) {
		for _, reply := range []string{
			"整理完成，请点击下载：[报告](sandbox:report.md)",
			"整理完成，文件地址：sandbox:report.md",
		} {
			s, _, _, ctx := newSetup(fileQuery, nil)
			got := s.finishIMArtifactTurn(ctx, &types.Message{ID: "answer"}, reply)
			require.Contains(t, got, "未发送文件：未找到本轮生成的目标文件（report.md），请确认生成结果后重试。")
			require.NotContains(t, got, "sandbox:")
		}
	})

	t.Run("trigger b: generated or sent claim preserves missing-file footer", func(t *testing.T) {
		for _, reply := range []string{
			"已经生成并发送了报告文件。",
			"文件已发送，请查收。",
			"已发送文件 report.md。",
		} {
			s, _, _, ctx := newSetup(fileQuery, nil)
			got := s.finishIMArtifactTurn(ctx, &types.Message{ID: "answer"}, reply)
			require.Contains(t, got, missingOutputFooter)
			require.NotContains(t, got, "已发送")
		}
	})

	t.Run("only successful output writes trigger a warning in both QA modes and step fallback", func(t *testing.T) {
		success := &types.ToolResult{Success: true}
		failed := &types.ToolResult{Success: false}
		output := map[string]any{"path": "/workspace/output/summary.md"}
		write := map[string]any{"command": "echo report > /workspace/output/report.md"}
		probe := map[string]any{"command": "ls -la /workspace/output/"}
		for _, tc := range []struct {
			name, tool string
			args       map[string]any
			result     *types.ToolResult
			reply      string
			warn       bool
		}{
			{"pending", agenttools.ToolWriteSandboxFile, output, nil, "脚本已执行。", false},
			{"write", agenttools.ToolWriteSandboxFile, output, success, "脚本已执行。", true},
			{"edit", agenttools.ToolEditSandboxFile, output, success, "脚本已执行。", true},
			{"shell", agenttools.ToolShellExec, write, success, "脚本已执行。", true},
			{"async", agenttools.ToolShellExecAsync, write, success, "脚本已执行。", true},
			{"skill", agenttools.ToolExecuteApprovedSkill, nil, success, "脚本已执行。", false},
			{"other path", agenttools.ToolWriteSandboxFile, map[string]any{"path": "tmp/a.md"}, success, "脚本已执行。", false},
			{"probe", agenttools.ToolShellExec, probe, success, "目录为空。", false},
			{"refusal", agenttools.ToolShellExec, probe, success, "已完成环境检查，无法生成 PDF。", false},
			{"failed shell", agenttools.ToolShellExec, write, failed, "未能成功生成 PDF。", false},
			{"failed write", agenttools.ToolWriteSandboxFile, output, failed, "文件写入失败。", false},
			{"failed without explanation", agenttools.ToolWriteSandboxFile, output, failed, "操作结束。", false},
			{"no abnormality", agenttools.ToolShellExec, write, success, "脚本执行完毕，未发现异常。", true},
			{"unrelated failure", agenttools.ToolShellExec, write, success, "脚本执行完毕，读取日志失败。", true},
			{"explicit refusal", agenttools.ToolShellExec, write, success, "没有文件读写权限。", false},
			{"successful tool reports failure", agenttools.ToolShellExec, write, success, "未能成功生成 PDF。", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				want := tc.reply
				if tc.warn {
					want += "\n\n" + missingOutputFooter
				}
				for _, stream := range []bool{false, true} {
					s, req, adapter, ctx := newSetup(fileQuery, nil)
					s.sessionService = &exitSessionService{run: func(runCtx context.Context, bus *event.EventBus) error {
						require.NoError(t, bus.EmitAndWait(runCtx, event.Event{
							Type: event.EventAgentToolCall,
							Data: event.AgentToolCallData{ToolCallID: "call-1", ToolName: tc.tool, Arguments: tc.args},
						}))
						if tc.result != nil {
							require.NoError(t, bus.EmitAndWait(runCtx, event.Event{
								Type: event.EventAgentToolResult,
								Data: event.AgentToolResultData{ToolCallID: "call-1", ToolName: tc.tool, Success: tc.result.Success},
							}))
						}
						require.NoError(t, bus.Emit(runCtx, event.Event{
							Type: event.EventAgentFinalAnswer,
							Data: event.AgentFinalAnswerData{Content: tc.reply, Done: true},
						}))
						return bus.EmitAndWait(runCtx, event.Event{
							Type: event.EventAgentComplete,
							Data: event.AgentCompleteData{FinalAnswer: tc.reply},
						})
					}}
					if stream {
						out := &struct {
							*fullOutputAdapter
							*artifactTestAdapter
						}{&fullOutputAdapter{order: &fullOutputOrder{}}, adapter}
						err := s.handleMessageStream(ctx, req.msg, req.session, req.agent, nil, nil, nil, out, out, "u", nil)
						require.NoError(t, err)
						require.Equal(t, want, out.finalContent)
					} else {
						got, err := s.runQA(ctx, req.session, req.msg.Content, req.agent, nil, nil, nil, "u", nil)
						require.NoError(t, err)
						require.Equal(t, want, got)
					}
				}
				s, _, _, ctx := newSetup(fileQuery, nil)
				msg := &types.Message{ID: "answer", AgentSteps: types.AgentSteps{{
					ToolCalls: []types.ToolCall{{ID: "tc-1", Name: tc.tool, Args: tc.args, Result: tc.result}},
				}}}
				require.Equal(t, want, s.finishIMArtifactTurn(ctx, msg, tc.reply))
			})
		}
	})

	t.Run("skipped current outputs and link precedence", func(t *testing.T) {
		for _, files := range []types.MessageArtifacts{
			{{FileName: "a.pdf", SourcePath: "/workspace/output/x/a.pdf"}, {FileName: "a.pdf", SourcePath: "/workspace/output/y/a.pdf"}},
			{{FileName: "a.pdf", SourcePath: "/workspace/output/tmp/a.pdf"}},
			{{FileName: "other.pdf"}},
		} {
			s, _, adapter, ctx := newSetup("请发送 a.pdf", nil)
			s.artifactCollector.(*fakeIMArtifactCollector).artifacts = files
			got := s.finishIMArtifactTurn(ctx, &types.Message{ID: "answer"}, "说明")
			require.Equal(t, "说明\n\n"+mismatchedOutputFooter, got)
			got = s.finishIMArtifactTurn(ctx, &types.Message{ID: "answer"}, "未能成功生成 PDF。[下载](sandbox:a.pdf)")
			require.Equal(t, "未能成功生成 PDF。a.pdf\n\n未发送文件：未找到本轮生成的目标文件（a.pdf），请确认生成结果后重试。", got)
			require.Empty(t, adapter.sent)
		}
	})

	t.Run("trigger d: collectErr preserves error footer", func(t *testing.T) {
		for _, query := range []string{fileQuery, "普通问题"} {
			s, _, _, ctx := newSetup(query, errors.New("sandbox collect failed"))
			got := s.finishIMArtifactTurn(ctx, &types.Message{ID: "answer"}, "说明文字。")
			require.Contains(t, got, "文件未能收集，请检查文件大小或沙箱状态后重试。")
		}
	})
}
