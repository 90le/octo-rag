package im

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type projectOrderLog struct {
	mu     sync.Mutex
	events []string
}

func (l *projectOrderLog) add(value string) {
	l.mu.Lock()
	l.events = append(l.events, value)
	l.mu.Unlock()
}

func (l *projectOrderLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.events...)
}

type fakeProjectTurnRuntime struct {
	log        *projectOrderLog
	beginCalls int
	session    *fakeProjectTurnSession
}

func (r *fakeProjectTurnRuntime) Begin(context.Context, appservice.IMProjectTurnStart) (appservice.IMProjectTurnSession, error) {
	r.beginCalls++
	r.log.add("project-begin")
	if r.session == nil {
		r.session = &fakeProjectTurnSession{log: r.log}
	}
	return r.session, nil
}

type fakeProjectTurnSession struct {
	log           *projectOrderLog
	finishErr     error
	finishReceipt *appservice.WorkspaceManifest
	finishChanged bool
	finished      bool
	aborted       bool
	executed      bool
}

func (s *fakeProjectTurnSession) AlreadyExecuted() bool { return s.executed }

func (s *fakeProjectTurnSession) Apply(ctx context.Context) context.Context {
	s.log.add("project-apply")
	return ctx
}

func (s *fakeProjectTurnSession) Finish(context.Context) (*appservice.WorkspaceManifest, bool, error) {
	s.log.add("project-finish")
	if s.finishErr != nil {
		return s.finishReceipt, s.finishChanged, s.finishErr
	}
	s.finished = true
	return &appservice.WorkspaceManifest{RevisionID: "revision-1"}, true, nil
}

func (s *fakeProjectTurnSession) Abort(context.Context) error {
	s.log.add("project-abort")
	s.aborted = true
	return nil
}

func projectMainContext() context.Context {
	ctx := types.WithSessionID(context.Background(), "session")
	ctx = types.WithIMSandboxGrant(ctx, types.IMSandboxGrant{
		SessionID: "session", TenantID: 7, ConfigID: "cfg", AllowProject: true,
		Revalidate: func(context.Context) error { return nil },
	})
	return types.WithIMWorkspaceIdentity(ctx, types.IMWorkspaceIdentity{
		TenantID: 7, SessionID: "session", AgentID: "agent", Project: true, Delivery: true,
	})
}

func TestIMProjectStartUsesExplicitIntentOnly(t *testing.T) {
	for _, tc := range []struct {
		name        string
		marker      bool
		saveOnly    bool
		fileRequest bool
		want        bool
	}{
		{name: "ordinary question", want: false},
		{name: "ordinary edit-looking question", want: false},
		{name: "sandbox only", want: false},
		{name: "explicit save only", saveOnly: true, fileRequest: true, want: true},
		{name: "explicit file delivery", fileRequest: true, want: true},
		{name: "explicit server request", marker: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := &projectOrderLog{}
			runtime := &fakeProjectTurnRuntime{log: log}
			service := &Service{projectTurns: runtime}
			ctx := projectMainContext()
			if tc.marker {
				ctx = WithIMProjectTurnRequest(ctx)
			}
			if tc.saveOnly {
				ctx = context.WithValue(ctx, imSaveOnlyKey{}, true)
			}
			if tc.fileRequest {
				ctx = context.WithValue(ctx, imFileRequestKey{}, true)
			}
			_, turn, executed, err := service.startIMProjectTurn(ctx, "assistant-1")
			require.NoError(t, err)
			require.False(t, executed)
			if tc.want {
				require.NotNil(t, turn)
				require.Equal(t, 1, runtime.beginCalls)
			} else {
				require.Nil(t, turn)
				require.Zero(t, runtime.beginCalls, "ordinary/sandbox-only turns must stay on the old path")
			}
		})
	}
}

func TestIMProjectStartReportsAlreadyExecuted(t *testing.T) {
	log := &projectOrderLog{}
	session := &fakeProjectTurnSession{log: log, executed: true}
	runtime := &fakeProjectTurnRuntime{log: log, session: session}
	service := &Service{projectTurns: runtime}
	ctx := WithIMProjectTurnRequest(projectMainContext())
	started, turn, executed, err := service.startIMProjectTurn(ctx, "assistant-1")
	require.NoError(t, err)
	require.True(t, executed)
	require.Nil(t, turn)
	require.True(t, started == ctx)
	require.Equal(t, 1, runtime.beginCalls)
	require.NotContains(t, log.snapshot(), "project-apply")
	require.False(t, session.aborted)
}

type orderedProjectStreamSender struct {
	recordingStreamSender
	log *projectOrderLog
}

func (s *orderedProjectStreamSender) FinalizeStream(
	ctx context.Context, msg *IncomingMessage, streamID, content string,
) error {
	s.log.add("platform-send")
	return s.recordingStreamSender.FinalizeStream(ctx, msg, streamID, content)
}

func projectAnswerRun(log *projectOrderLog) func(context.Context, *event.EventBus) error {
	return func(ctx context.Context, bus *event.EventBus) error {
		log.add("agent-qa")
		if err := bus.Emit(ctx, event.Event{
			Type: event.EventAgentFinalAnswer,
			Data: event.AgentFinalAnswerData{Content: "完成", Done: true},
		}); err != nil {
			return err
		}
		return bus.Emit(ctx, event.Event{
			Type: event.EventAgentComplete,
			Data: event.AgentCompleteData{FinalAnswer: "完成"},
		})
	}
}

func TestIMProjectMainPathFinishesBeforeExternalSend(t *testing.T) {
	for _, stream := range []bool{true, false} {
		name := "runQA"
		if stream {
			name = "stream"
		}
		t.Run(name, func(t *testing.T) {
			log := &projectOrderLog{}
			runtime := &fakeProjectTurnRuntime{log: log}
			messageService := &fullOutputMessageService{}
			service := &Service{
				sessionService: &exitSessionService{run: projectAnswerRun(log)},
				messageService: messageService,
				streamManager:  &fullOutputStreamManager{},
				projectTurns:   runtime,
			}
			ctx := WithIMProjectTurnRequest(projectMainContext())
			session := &types.Session{ID: "session", TenantID: 7}
			agent := &types.CustomAgent{Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning}}
			if stream {
				sender := &orderedProjectStreamSender{log: log}
				err := service.handleMessageStream(
					ctx, &IncomingMessage{Platform: PlatformFeishu, UserID: "user", Content: "继续"},
					session, agent, nil, nil, nil, sender, nil, "user", nil,
				)
				require.NoError(t, err)
			} else {
				_, err := service.runQA(ctx, session, "继续", agent, nil, nil, nil, "user", nil)
				require.NoError(t, err)
			}
			events := log.snapshot()
			require.Contains(t, events, "project-begin")
			require.Contains(t, events, "project-finish")
			require.Contains(t, events, "agent-qa")
			require.Less(t, indexOfEvent(events, "project-begin"), indexOfEvent(events, "agent-qa"))
			if stream {
				require.Contains(t, events, "platform-send")
				require.Less(t, indexOfEvent(events, "project-finish"), indexOfEvent(events, "platform-send"))
			}
			require.True(t, runtime.session.finished)
			require.False(t, runtime.session.aborted)
		})
	}
}

func TestIMProjectAlreadyExecutedNeverRerunsMainPathQA(t *testing.T) {
	for _, stream := range []bool{true, false} {
		name := "runQA"
		if stream {
			name = "stream"
		}
		t.Run(name, func(t *testing.T) {
			log := &projectOrderLog{}
			projectSession := &fakeProjectTurnSession{log: log, executed: true}
			runtime := &fakeProjectTurnRuntime{log: log, session: projectSession}
			service := &Service{
				sessionService: &exitSessionService{run: projectAnswerRun(log)},
				messageService: &fullOutputMessageService{},
				streamManager:  &fullOutputStreamManager{},
				projectTurns:   runtime,
			}
			ctx := WithIMProjectTurnRequest(projectMainContext())
			session := &types.Session{ID: "session", TenantID: 7}
			agent := &types.CustomAgent{Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning}}
			var err error
			if stream {
				err = service.handleMessageStream(
					ctx, &IncomingMessage{Platform: PlatformFeishu, UserID: "user", Content: "继续"},
					session, agent, nil, nil, nil, &orderedProjectStreamSender{log: log}, nil, "user", nil,
				)
			} else {
				_, err = service.runQA(ctx, session, "继续", agent, nil, nil, nil, "user", nil)
			}
			require.ErrorIs(t, err, ErrIMProjectTurnAlreadyExecuted)
			events := log.snapshot()
			require.Equal(t, 1, runtime.beginCalls)
			require.NotContains(t, events, "agent-qa", "a committed turn identity must never rerun the model")
			require.NotContains(t, events, "project-finish")
			require.NotContains(t, events, "platform-send")
			require.False(t, projectSession.aborted)
		})
	}
}

func indexOfEvent(events []string, want string) int {
	for i, event := range events {
		if event == want {
			return i
		}
	}
	return -1
}

func TestIMProjectFailureAbortsAndPreservesOldRevision(t *testing.T) {
	log := &projectOrderLog{}
	session := &fakeProjectTurnSession{log: log, finishErr: errors.New("frozen project missing")}
	runtime := &fakeProjectTurnRuntime{log: log, session: session}
	service := &Service{projectTurns: runtime}
	ctx := WithIMProjectTurnRequest(projectMainContext())
	turn, err := runtime.Begin(ctx, appservice.IMProjectTurnStart{})
	require.NoError(t, err)
	_, _, err = service.finishIMProjectTurn(ctx, turn, nil, "answer")
	require.ErrorContains(t, err, "frozen project missing")
	require.True(t, session.aborted)
	require.False(t, session.finished)
	require.Contains(t, log.snapshot(), "project-abort")
}

type projectOutputCollector struct {
	*deliveredIMArtifactCollector
	stage             []appservice.StagedIMArtifact
	stageCalls        int
	persistText       int
	persistBinary     int
	persistErr        error
	persistSandboxErr error
	stageErr          error
}

func (c *projectOutputCollector) StageIM(
	_ context.Context, _ *appservice.IMArtifactSnapshot, _ string,
	_ func(string, bool) appservice.IMArtifactSelection,
) ([]appservice.StagedIMArtifact, error) {
	c.stageCalls++
	return append([]appservice.StagedIMArtifact(nil), c.stage...), c.stageErr
}

func (c *projectOutputCollector) PersistIMStaged(
	_ context.Context, _ *appservice.IMArtifactSnapshot, _ string, staged []appservice.StagedIMArtifact,
) (types.MessageArtifacts, error) {
	c.persistBinary++
	if c.persistSandboxErr != nil {
		return nil, c.persistSandboxErr
	}
	if c.persistErr != nil {
		return nil, c.persistErr
	}
	out := make(types.MessageArtifacts, 0, len(staged))
	for _, item := range staged {
		out = append(out, makeTestArtifact(item.FileName, item.Data))
	}
	return out, nil
}

func (c *projectOutputCollector) PersistDeliveredText(
	ctx context.Context, sessionID, messageID string, tenant uint64, name string, data []byte,
	authorize func(context.Context) error,
) (types.MessageArtifact, error) {
	c.persistText++
	if c.persistErr != nil {
		return types.MessageArtifact{}, c.persistErr
	}
	return c.deliveredIMArtifactCollector.PersistDeliveredText(ctx, sessionID, messageID, tenant, name, data, authorize)
}

func projectOutputContext(t *testing.T, f *resendFixture) (context.Context, *qaRequest, *types.Message, *projectOutputCollector, *projectOrderLog) {
	t.Helper()
	req := f.admit(t, "owner", "group", "创建文件，先不要发我", "")
	require.NoError(t, f.service.db.AutoMigrate(&types.MessageArtifactRecord{}))
	require.NoError(t, f.service.db.Exec("CREATE TABLE messages (id TEXT PRIMARY KEY, session_id TEXT, role TEXT, is_fallback BOOLEAN, deleted_at DATETIME)").Error)
	reportHash := sha256.Sum256([]byte("report"))
	collector := &projectOutputCollector{
		deliveredIMArtifactCollector: &deliveredIMArtifactCollector{},
		stage: []appservice.StagedIMArtifact{{
			FileName: "report.pdf", SourcePath: "/workspace/output/report.pdf",
			ContentHash: hex.EncodeToString(reportHash[:]), FileSize: int64(len("report")), Data: []byte("report"),
		}},
	}
	f.service.artifactCollector = collector
	f.files.files["draft.txt"] = []byte("hello")
	ctx := context.WithValue(req.ctx, outputBindingKey{}, req.octoBinding)
	ctx = context.WithValue(ctx, textOutputKey{}, &textOutputStage{})
	ctx = f.service.businessContext(ctx, req, req.scope)
	ctx = f.service.beginIMArtifactTurn(ctx, req)
	msg := &types.Message{ID: "answer", SessionID: req.session.ID, Role: "assistant"}
	require.NoError(t, f.service.db.Exec("INSERT INTO messages VALUES (?,?,'assistant',false,NULL)", msg.ID, msg.SessionID).Error)
	bindTextOutput(ctx, msg)
	ctx = context.WithValue(ctx, imProjectOutputStageKey{}, &imProjectOutputStage{})
	ctx = context.WithValue(ctx, imProjectDeferredDeliveryKey{}, true)
	ctx = context.WithValue(ctx, imProjectTurnActiveKey{}, true)
	log := &projectOrderLog{}
	t.Cleanup(req.cancel)
	return ctx, req, msg, collector, log
}

func TestIMProjectCommitFailureHasNoVisibleArtifacts(t *testing.T) {
	f := newResendFixture(t)
	ctx, req, msg, collector, log := projectOutputContext(t, f)
	result, err := octobusiness.NewFileDeliveryTool().Execute(
		ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`),
	)
	require.NoError(t, err)
	require.True(t, result.Success)
	session := &fakeProjectTurnSession{log: log, finishErr: errors.New("project commit failed")}
	_, _, err = f.service.finishIMProjectTurn(ctx, session, msg, "done")
	require.ErrorContains(t, err, "project commit failed")
	require.Zero(t, collector.persistText)
	require.Zero(t, collector.persistBinary)
	var rows []types.MessageArtifactRecord
	require.NoError(t, f.service.db.Find(&rows).Error)
	require.Empty(t, rows, "a failed project commit must not publish visible artifacts")
	_, err = req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.Error(t, err, "a failed project commit must not leave a resend pointer")
	require.Empty(t, f.transport.sent)
}

func TestIMProjectCommittedStopFailureKeepsReceiptAndPersistsOutputs(t *testing.T) {
	f := newResendFixture(t)
	ctx, req, msg, collector, log := projectOutputContext(t, f)
	result, err := octobusiness.NewFileDeliveryTool().Execute(
		ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`),
	)
	require.NoError(t, err)
	require.True(t, result.Success)
	receipt := &appservice.WorkspaceManifest{RevisionID: "revision-saved"}
	session := &fakeProjectTurnSession{
		log: log, finishReceipt: receipt, finishChanged: true,
		finishErr: errors.New("docker stop unconfirmed"),
	}

	ctx, answer, err := f.service.finishIMProjectTurn(ctx, session, msg, "done")
	require.NoError(t, err, "a committed project is not a failed turn when only stop is unconfirmed")
	require.False(t, session.aborted, "a committed revision must never be aborted")
	require.Contains(t, answer, "项目已保存")
	require.Contains(t, answer, "沙箱停止未确认")
	require.Equal(t, 1, collector.persistText)
	require.Equal(t, 1, collector.persistBinary)
	require.Empty(t, f.transport.sent, "the first slice persists saved outputs without external send")

	var rows []types.MessageArtifactRecord
	require.NoError(t, f.service.db.Find(&rows).Error)
	require.Len(t, rows, 2, "committed outputs remain visible and resendable")
	_, err = req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.NoError(t, err)
}

func TestIMProjectCommittedOutputFailureDoesNotFailSavedProject(t *testing.T) {
	for _, stopUnconfirmed := range []bool{false, true} {
		name := "artifact-failure"
		if stopUnconfirmed {
			name = "artifact-and-stop-failure"
		}
		t.Run(name, func(t *testing.T) {
			f := newResendFixture(t)
			ctx, req, msg, collector, log := projectOutputContext(t, f)
			result, err := octobusiness.NewFileDeliveryTool().Execute(
				ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`),
			)
			require.NoError(t, err)
			require.True(t, result.Success, result.Error)
			collector.persistErr = errors.New("artifact registry unavailable")
			session := &fakeProjectTurnSession{
				log: log, finishReceipt: &appservice.WorkspaceManifest{RevisionID: "revision-saved"},
				finishChanged: true,
			}
			if stopUnconfirmed {
				session.finishErr = errors.New("docker stop unconfirmed")
			}

			ctx, answer, err := f.service.finishIMProjectTurn(ctx, session, msg, "done")
			require.NoError(t, err, "a saved project must not be reported as a failed turn")
			require.False(t, session.aborted, "a saved revision must never be aborted")
			require.Contains(t, answer, "项目已保存")
			require.Contains(t, answer, "成品登记未确认")
			require.Contains(t, answer, "未发送附件")
			if stopUnconfirmed {
				require.Contains(t, answer, "沙箱停止未确认")
			}
			require.Equal(t, 1, collector.persistText)
			require.Empty(t, f.transport.sent)
			var rows []types.MessageArtifactRecord
			require.NoError(t, f.service.db.Find(&rows).Error)
			require.Empty(t, rows, "failed artifact registration must not publish partial visible outputs")
			_, err = req.octoBinding.findOutput(ctx, req.msg.MessageID)
			require.Error(t, err, "failed artifact registration must not create a resend pointer")
		})
	}
}

func TestIMProjectSandboxPersistenceFailureLeavesNoPointerOrRows(t *testing.T) {
	f := newResendFixture(t)
	ctx, req, msg, collector, log := projectOutputContext(t, f)
	result, err := octobusiness.NewFileDeliveryTool().Execute(
		ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`),
	)
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	collector.persistSandboxErr = errors.New("sandbox artifact registry failed")
	ctx, answer, err := f.service.finishIMProjectTurn(
		ctx, &fakeProjectTurnSession{log: log}, msg, "done",
	)
	require.NoError(t, err)
	require.Contains(t, answer, "项目已保存")
	require.Contains(t, answer, "成品登记未确认")
	require.Equal(t, 1, collector.persistText)
	require.Equal(t, 1, collector.persistBinary)

	// The main path would now finalize artifacts and index current outputs.
	// Since registration never committed, neither the index nor a resend pointer
	// may claim the prematurely persisted text artifact.
	ctx = f.service.finalizeIMArtifacts(ctx, msg, answer, true)
	msg.IsCompleted = true
	textArtifacts := f.service.persistIMDeliveredText(ctx, msg)
	recordOctoOutputs(ctx, msg, textArtifacts)

	var rows []types.MessageArtifactRecord
	require.NoError(t, f.service.db.Find(&rows).Error)
	require.Empty(t, rows)
	_, err = req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.Error(t, err, "an uncommitted registration must not leave a resend pointer")
	require.Empty(t, f.transport.sent)
}

func TestIMProjectStageFailureWithoutArtifactsNotifiesUser(t *testing.T) {
	f := newResendFixture(t)
	ctx, req, msg, collector, log := projectOutputContext(t, f)
	collector.stage = nil
	collector.stageErr = errors.New("sandbox stage failed")
	ctx, answer, err := f.service.finishIMProjectTurn(
		ctx, &fakeProjectTurnSession{log: log}, msg, "done",
	)
	require.NoError(t, err)
	require.Equal(t, 1, collector.stageCalls)
	require.Contains(t, answer, "未能确认本轮成品已安全保存")
	require.Contains(t, answer, "未发送附件")

	var rows []types.MessageArtifactRecord
	require.NoError(t, f.service.db.Find(&rows).Error)
	require.Empty(t, rows)
	_, err = req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.Error(t, err)
	require.Empty(t, f.transport.sent)
}

func TestIMProjectPartialStageFailureCommitsOnlyVerifiedOutputs(t *testing.T) {
	f := newResendFixture(t)
	ctx, req, msg, collector, log := projectOutputContext(t, f)
	result, err := octobusiness.NewFileDeliveryTool().Execute(
		ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`),
	)
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	collector.stage = nil
	collector.stageErr = errors.New("sandbox stage failed")
	ctx, answer, err := f.service.finishIMProjectTurn(
		ctx, &fakeProjectTurnSession{log: log}, msg, "done",
	)
	require.NoError(t, err)
	require.Contains(t, answer, "已保存 1 份原件")
	require.Contains(t, answer, "部分成品未能确认保存")

	var rows []types.MessageArtifactRecord
	require.NoError(t, f.service.db.Find(&rows).Error)
	require.Len(t, rows, 1)
	ctx = f.service.finalizeIMArtifacts(ctx, msg, answer, true)
	msg.IsCompleted = true
	textArtifacts := f.service.persistIMDeliveredText(ctx, msg)
	recordOctoOutputs(ctx, msg, textArtifacts)
	item, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.NoError(t, err)
	require.True(t, item.savedBatch(), "only the verified text artifact becomes resendable")
	require.Empty(t, f.transport.sent)
}

func TestIMProjectCommitSuccessPersistsThenAllowsResend(t *testing.T) {
	f := newResendFixture(t)
	ctx, req, msg, collector, log := projectOutputContext(t, f)
	result, err := octobusiness.NewFileDeliveryTool().Execute(
		ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`),
	)
	require.NoError(t, err)
	require.True(t, result.Success)
	session := &fakeProjectTurnSession{log: log}
	ctx, _, err = f.service.finishIMProjectTurn(ctx, session, msg, "done")
	require.NoError(t, err)
	require.Equal(t, 1, collector.persistText)
	require.Equal(t, 1, collector.persistBinary)
	var rows []types.MessageArtifactRecord
	require.NoError(t, f.service.db.Find(&rows).Error)
	require.Len(t, rows, 2)
	require.Empty(t, f.transport.sent, "first slice persists and offers resend without external send")
	msg.IsCompleted = true
	recordOctoOutputs(ctx, msg, nil)
	item, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.NoError(t, err)
	require.True(t, item.savedBatch(), "after finalization the saved project outputs are resendable")
	require.False(t, item.Staged)
}

func TestIMProjectReportSinkDoesNotSendBeforeCommit(t *testing.T) {
	for _, saveOnly := range []bool{true, false} {
		name := "deferred"
		if saveOnly {
			name = "save-only"
		}
		t.Run(name, func(t *testing.T) {
			f := newResendFixture(t)
			ctx, _, _, collector, _ := projectOutputContext(t, f)
			if !saveOnly {
				ctx = context.WithValue(ctx, imSaveOnlyKey{}, false)
			}
			directSends := 0
			sink := f.service.projectAwareReportSink(func(context.Context, *octobusiness.ReportArtifact) error {
				directSends++
				return nil
			})
			err := sink(ctx, &octobusiness.ReportArtifact{
				Name: "issues.md", Content: "project report", ContentType: "text/markdown",
			})
			if saveOnly {
				require.NoError(t, err)
			} else {
				var deferred teamFileDeferred
				require.ErrorAs(t, err, &deferred)
			}
			require.Zero(t, directSends, "a project turn must not send a report before project save")
			require.Empty(t, f.transport.sent)
			require.Zero(t, collector.persistText)
			require.Zero(t, collector.persistBinary)

			stage, _ := ctx.Value(imProjectOutputStageKey{}).(*imProjectOutputStage)
			require.NotNil(t, stage)
			stage.mu.Lock()
			require.Len(t, stage.text, 1)
			require.Equal(t, "issues.md", stage.text[0].Name)
			require.Equal(t, "project report", stage.text[0].Content)
			stage.mu.Unlock()
			var rows []types.MessageArtifactRecord
			require.NoError(t, f.service.db.Find(&rows).Error)
			require.Empty(t, rows, "report bytes must stay in memory until the project commits")
		})
	}
}
