package im

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/application/repository"
	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type resendTestAdapter struct {
	*bridgeAdapter
	allow    bool
	lookups  int
	sent     [][]byte
	target   []string
	sendErr  error
	attempts int
}

func (a *resendTestAdapter) AuthorizeExecution(ctx context.Context, ch *IMChannel, m *IncomingMessage) (*ExecutionScope, error) {
	scope, err := a.bridgeAdapter.AuthorizeExecution(ctx, ch, m)
	if err == nil {
		scope.AllowFileDelivery = a.allow
		scope.AllowSandboxShell = true
	}
	return scope, err
}

func (a *resendTestAdapter) OriginalArtifactInput(_ context.Context, _ *IncomingMessage, rawID string) (string, error) {
	a.lookups++
	if rawID != "1" {
		return "", ErrScopeDenied
	}
	// Even a resolved ID must not grant another actor access to the original.
	return "octo:bot:1", nil
}

func (a *resendTestAdapter) SendGeneratedFile(ctx context.Context, in *IncomingMessage, name string, data []byte, _ string) error {
	if err := octobusiness.ValidateFileDeliveryAuthority(ctx); err != nil {
		return err
	}
	a.attempts++
	if a.sendErr != nil {
		return a.sendErr
	}
	a.sent = append(a.sent, append([]byte(nil), data...))
	a.target = append(a.target, in.MessageID+"/"+name)
	return nil
}

type resendMessages struct {
	*fullOutputMessageService
	saved *types.Message
	reads int
}

func (m *resendMessages) GetMessage(_ context.Context, sessionID, id string) (*types.Message, error) {
	m.reads++
	if m.saved == nil || sessionID != m.saved.SessionID || id != m.saved.ID {
		return nil, errors.New("wrong message or session")
	}
	return m.saved, nil
}

type resendSessions struct {
	*bridgeSessions
	models, prepares int
}

func (s *resendSessions) AgentQA(context.Context, *types.QARequest, *event.EventBus) error {
	s.models++
	return errors.New("unexpected regeneration")
}

func (s *resendSessions) PrepareIMSandboxTurn(ctx context.Context) (context.Context, error) {
	s.prepares++
	return ctx, errors.New("unexpected sandbox preparation")
}

type resendFiles struct {
	*memoryIMArtifactFiles
	onRead func()
	reads  int
}

func (f *resendFiles) GetFile(ctx context.Context, key string) (io.ReadCloser, error) {
	f.reads++
	if f.onRead != nil {
		f.onRead()
	}
	return f.memoryIMArtifactFiles.GetFile(ctx, key)
}

type resendFixture struct {
	*bridgeFixture
	transport *resendTestAdapter
	messages  *resendMessages
	files     *resendFiles
	data      []byte
}

func newResendFixture(t *testing.T) *resendFixture {
	t.Helper()
	f := &resendFixture{bridgeFixture: newBridgeFixture(t), data: []byte{0, 1, 2, 3, 255}}
	f.transport = &resendTestAdapter{bridgeAdapter: f.adapter, allow: true}
	f.messages = &resendMessages{fullOutputMessageService: &fullOutputMessageService{}}
	f.files = &resendFiles{memoryIMArtifactFiles: &memoryIMArtifactFiles{files: map[string][]byte{"report.pdf": f.data}}}
	f.service.channels["channel"].Adapter = f.transport
	f.service.agentService.(*stubIMAgentService).agent.Config.SandboxConfigID = "named-sandbox"
	f.service.messageService = f.messages
	f.service.defaultFileSvc = f.files
	sessions := &resendSessions{bridgeSessions: f.sessions}
	f.service.sessionService = sessions
	collector := &fakeIMArtifactCollector{}
	f.service.artifactCollector = collector
	t.Cleanup(func() {
		require.Zero(t, sessions.models)
		require.Zero(t, sessions.prepares)
		require.Zero(t, collector.snapshots)
		require.Zero(t, collector.collects)
	})
	return f
}

// Use actual admission and reauthorization. Update only an unmodified fixture
// scope stamp, never the saved output pointer from a previous turn.
func (f *resendFixture) admit(t *testing.T, user, chat, text, quote string) *qaRequest {
	t.Helper()
	msg := f.input(t, user, chat, text)
	if quote != "" {
		msg.Quote = &QuotedMessage{MessageID: quote, SenderID: "owner"}
	}
	base, err := f.adapter.AuthorizeExecution(t.Context(), nil, msg)
	require.NoError(t, err)
	live, err := f.transport.AuthorizeExecution(t.Context(), nil, msg)
	require.NoError(t, err)
	require.NoError(t, f.service.db.Exec("UPDATE im_channel_sessions SET metadata=? WHERE id=? AND metadata=?",
		[]byte(sessionScopeMetadata(live)), "m-s-"+user+"-"+chat, []byte(sessionScopeMetadata(base))).Error)
	f.send(t, msg)
	require.Len(t, f.service.qaQueue.queue, 1)
	req := f.service.qaQueue.dequeue()
	t.Cleanup(req.cancel)
	require.True(t, req.octoBinding.teamOrigin())
	grant, ok := types.IMSandboxGrantFromContext(req.ctx)
	require.True(t, ok && grant.AllowShell)
	return req
}

func (f *resendFixture) save(t *testing.T, uncertain bool) {
	t.Helper()
	req := f.admit(t, "owner", "group", "生成并发送报告", "")
	file := makeTestArtifact("report.pdf", f.data)
	file.CreatedAt = time.Now()
	msg := &types.Message{
		ID: "original-answer", SessionID: req.session.ID, Role: "assistant", IsCompleted: true,
		Artifacts: types.MessageArtifacts{file}, CreatedAt: time.Now(),
	}
	f.messages.saved = msg
	require.NoError(t, req.octoBinding.rememberOutputs(req.ctx, msg, msg.Artifacts, uncertain))
	req.cancel()
}

func TestOctoResendOriginalWithoutGeneration(t *testing.T) {
	f := newResendFixture(t)
	f.save(t, false)
	req := f.admit(t, "owner", "group", "重发文件", "1")
	f.service.executeQARequest(req)
	require.Equal(t, 1, f.transport.lookups)
	require.Equal(t, 1, f.messages.reads)
	require.Equal(t, 1, f.files.reads)
	require.Equal(t, []string{req.msg.MessageID + "/report.pdf"}, f.transport.target)
	require.Len(t, f.transport.sent, 1)
	require.Equal(t, sha256.Sum256(f.data), sha256.Sum256(f.transport.sent[0]))
	require.Contains(t, f.reply(t, req.msg), "原件")
}

func TestOctoResendProjectOriginalRechecksRevisionWithoutModel(t *testing.T) {
	for _, headOnly := range []bool{false, true} {
		name := "member"
		if headOnly {
			name = "head-only"
		}
		t.Run(name, func(t *testing.T) {
			f := newResendFixture(t)
			seed := f.admit(t, "owner", "group", "生成并发送报告", "")
			file := makeTestArtifact("report.pdf", f.data)
			file.CreatedAt = time.Now()
			msg := &types.Message{
				ID: "project-answer", SessionID: seed.session.ID, Role: "assistant",
				IsCompleted: true, Artifacts: types.MessageArtifacts{file}, CreatedAt: time.Now(),
			}
			f.messages.saved = msg
			ctx := withIMTurnState(seed.ctx, func(s *imTurnState) {
				s.projectOutputRevision = "revision-0"
				s.projectOutputPointer = true
				if headOnly {
					s.projectOutputHeadOnly = true
					s.projectOutputProof.ProjectSourceDigest = goalDigest([]byte("head proof"))
				}
			})
			require.NoError(t, seed.octoBinding.rememberOutputs(ctx, msg, msg.Artifacts, false))
			seed.cancel()

			runtime := &fakeProjectTurnRuntime{}
			f.service.projectTurns = runtime
			req := f.admit(t, "owner", "group", "重发文件", "1")
			f.service.executeQARequest(req)
			require.GreaterOrEqual(t, runtime.verifyCalls, 2,
				"handleOctoResend must recheck the project revision before disclosure")
			require.Equal(t, "revision-0", runtime.verifyRevision)
			require.Equal(t, "project-answer", runtime.verifyMessage)
			require.True(t, runtime.verifyBound)
			require.Equal(t, headOnly, runtime.verifyHeadOnly)
			require.Equal(t, []string{req.msg.MessageID + "/report.pdf"}, f.transport.target)
			require.Equal(t, [][]byte{f.data}, f.transport.sent)

			runtime.verifyErr = errors.New("project source revoked")
			beforeDenied := runtime.verifyCalls
			denied := f.admit(t, "owner", "group", "重发文件", "1")
			f.service.executeQARequest(denied)
			require.Equal(t, beforeDenied+1, runtime.verifyCalls)
			require.Len(t, f.transport.sent, 1, "a revoked project revision must not disclose cached bytes")
			require.Contains(t, f.reply(t, denied.msg), "未找到可安全重发的原件")
		})
	}
}

func TestOctoResendOralSavedTimeline(t *testing.T) {
	for _, batch := range []struct{ texts, binaries int }{{3, 0}, {0, 3}, {1, 2}, {1, 0}} {
		for _, text := range []string{"文件发我？", "把刚才三个都发来", "把暂存的三个文件发给我", "现在发我吧", "把暂存的那几个发出来"} {
			if _, counted := requestedBatchSize(text); counted && batch.texts+batch.binaries == 1 {
				continue
			}
			t.Run(fmt.Sprintf("%d-%d-%s", batch.texts, batch.binaries, text), func(t *testing.T) {
				f := newResendFixture(t)
				f.save(t, false)
				for _, question := range []string{"创建文件失败", "产品有哪些功能？"} {
					req := f.admit(t, "owner", "group", question, "")
					ctx := withIMTurnState(req.ctx, func(s *imTurnState) {
						s.outputBinding = req.octoBinding
					})
					recordOctoOutputs(ctx, &types.Message{
						ID: req.msg.MessageID, SessionID: req.session.ID,
						Role: "assistant", IsCompleted: true, IsFallback: question == "创建文件失败",
					}, nil)
					req.cancel()
				}
				item := f.saveDrafts(t, batch.texts, batch.binaries, "")
				req := f.admit(t, "owner", "group", text, "")
				old, err := req.octoBinding.findOutput(req.ctx, "octo:bot:1")
				require.NoError(t, err)
				require.Equal(t, "original-answer", old.Message)
				f.service.executeQARequest(req)
				require.Zero(t, f.transport.lookups)
				require.Len(t, f.transport.sent, len(item.Hashes))
				require.Equal(t, len(item.Hashes), f.files.reads)
				for i, file := range f.messages.saved.Artifacts {
					require.Equal(t, req.msg.MessageID+"/"+file.FileName, f.transport.target[i])
					require.Equal(t, f.files.files[file.URL], f.transport.sent[i])
				}
			})
		}
	}
}

func TestOctoResendOralCommands(t *testing.T) {
	command := func(text string) string {
		return resendCommand(&IncomingMessage{Platform: platformOcto, MessageType: MessageTypeText, Content: text})
	}
	for text, count := range map[string]int{
		"文件发我": 0, "文件发给我！ ": 0, "现在发给我吧": 0, "把刚才几个都发来": 0,
		"把暂存的几个文件发出来": 0, "把暂存的文件发出来": 0, "把刚才暂存的发出来": 0, "把暂存的文件发给我": 0,
		"把刚才那个发来": 1, "把暂存的那个文件发给我": 1, "把刚才两个文件都发来": 2,
		"把暂存的3个文件发给我 ？ ": 3, "把刚才十一个都发来": 11, "把暂存的二十个文件发给我": 20,
	} {
		cmd := command(text)
		require.NotEmpty(t, cmd, text)
		n, counted := requestedBatchSize(cmd)
		require.Equal(t, count != 0, counted, text)
		require.Equal(t, count, n, text)
	}
	for _, text := range []string{"重新生成文件发我", "重做并把文件发给我", "新建三个文件现在发我", "修改后把暂存的文件发出来", "追加内容后文件发我", "覆盖文件发我", "不要把刚才三个都发来"} {
		require.Empty(t, command(text), text)
	}
	edit := "修改文件 2 追加 文件发我？"
	require.Equal(t, edit, command(edit))
}

func TestOctoResendOralBoundaries(t *testing.T) {
	for _, scenario := range []string{"ambiguous", "count", "expired", "deleted", "revoked", "user", "chat", "thread"} {
		t.Run(scenario, func(t *testing.T) {
			f := newResendFixture(t)
			f.saveDrafts(t, 2, 0, "")
			user, chat, text := "owner", "group", "文件发我？"
			switch scenario {
			case "ambiguous":
				f.saveDrafts(t, 1, 0, "")
			case "count":
				text = "把刚才三个都发来"
			case "user":
				user = "other"
			case "chat":
				chat = "subarea"
			}
			req := f.admit(t, user, chat, text, "")
			b := req.octoBinding
			switch scenario {
			case "ambiguous":
				_, err := b.findOutput(req.ctx, "")
				require.ErrorIs(t, err, errAmbiguousOutput)
			case "expired":
				var row ChannelSession
				require.NoError(t, b.outputMapping(f.service.db).First(&row).Error)
				meta, list, err := outputPointers(row, b.stableOwnerIdentity(), b.scopeDigest)
				require.NoError(t, err)
				list[0].Expires = time.Now().Add(-time.Minute).Unix()
				data, err := json.Marshal(list)
				require.NoError(t, err)
				meta[outputPointersKey] = string(data)
				data, err = json.Marshal(meta)
				require.NoError(t, err)
				require.NoError(t, f.service.db.Model(&row).UpdateColumn("metadata", types.JSON(data)).Error)
			case "deleted":
				now := time.Now()
				f.messages.saved.Artifacts[1].DeletedAt = &now
			case "revoked":
				f.files.onRead = func() { f.adapter.revoked.Store(true) }
			case "thread":
				b.msg.ThreadID, req.msg.ThreadID = "other-thread", "other-thread"
			}
			f.service.executeQARequest(req)
			require.Empty(t, f.transport.sent)
			if scenario == "revoked" {
				require.Equal(t, 1, f.files.reads)
			} else {
				require.Zero(t, f.files.reads)
			}
			if scenario == "ambiguous" {
				answer := f.reply(t, req.msg)
				require.Contains(t, answer, "引用原提问")
				require.Contains(t, answer, "查看文件")
			}
			if scenario == "count" {
				require.Contains(t, f.reply(t, req.msg), "数量不符")
			}
		})
	}
}

func TestOctoResendOralPartialRetry(t *testing.T) {
	f := newResendFixture(t)
	item := f.saveDrafts(t, 2, 1, "")
	a := &retryProbe{resendTestAdapter: f.transport, failure: teamFileFailure{}, failAt: 1}
	f.service.channels["channel"].Adapter = a
	first := f.admit(t, "owner", "group", "现在发我吧", "")
	f.service.executeQARequest(first)
	require.Len(t, a.sent, 1)
	retry := f.admit(t, "owner", "group", "把文件全部发给我", "")
	partial, err := retry.octoBinding.findOutput(retry.ctx, item.Input)
	require.NoError(t, err)
	require.Equal(t, []string{"sent", "failed", "saved"}, partial.deliveryStates())
	f.service.executeQARequest(retry)
	require.Len(t, a.sent, 3)
	for i, file := range f.messages.saved.Artifacts {
		require.Equal(t, f.files.files[file.URL], a.sent[i])
	}
}

func TestOctoResendUncertainNeedsExplicitQuotedConfirmation(t *testing.T) {
	f := newResendFixture(t)
	f.save(t, true)
	for _, tc := range []struct{ text, quote string }{
		{"文件没收到", ""}, {"重发文件", "1"}, {"确认重发文件", ""},
	} {
		req := f.admit(t, "owner", "group", tc.text, tc.quote)
		f.service.executeQARequest(req)
		require.Contains(t, f.reply(t, req.msg), "确认重发文件")
		require.Empty(t, f.transport.sent)
		require.Zero(t, f.messages.reads)
		require.Zero(t, f.files.reads)
	}
	req := f.admit(t, "owner", "group", "确认重发文件", "1")
	f.service.executeQARequest(req)
	require.Equal(t, [][]byte{f.data}, f.transport.sent)
}

func TestOctoResendNothingLeavesOnDenialOrStop(t *testing.T) {
	for _, scenario := range []string{"disabled", "revoked", "other-owner", "other-room", "unresolved", "cancelled", "stop-during-read", "revoke-during-read", "changed", "deleted", "incomplete"} {
		t.Run(scenario, func(t *testing.T) {
			f := newResendFixture(t)
			if scenario == "disabled" {
				f.transport.allow = false
			} else {
				f.save(t, false)
			}
			user, chat, quote := "owner", "group", "1"
			switch scenario {
			case "other-owner":
				user = "other"
			case "other-room":
				chat = "subarea"
			case "unresolved":
				quote = "99"
			}
			req := f.admit(t, user, chat, "重发文件", quote)
			switch scenario {
			case "revoked":
				f.adapter.revoked.Store(true)
			case "cancelled":
				req.cancel()
			case "stop-during-read":
				f.files.onRead = req.cancel
			case "revoke-during-read":
				f.files.onRead = func() { f.adapter.revoked.Store(true) }
			case "changed":
				f.files.files["report.pdf"] = []byte{0, 1, 2, 3, 254}
			case "deleted":
				now := time.Now()
				f.messages.saved.Artifacts[0].DeletedAt = &now
			case "incomplete":
				f.messages.saved.IsCompleted = false
			}
			ctx := f.service.businessContext(req.ctx, req, req.scope)
			require.True(t, f.service.handleOctoResend(ctx, req))
			require.Empty(t, f.transport.sent)
			switch scenario {
			case "stop-during-read", "revoke-during-read", "changed":
				require.Equal(t, 1, f.files.reads)
			case "deleted", "incomplete":
				require.Equal(t, 1, f.messages.reads)
				require.Zero(t, f.files.reads)
			default:
				require.Zero(t, f.messages.reads)
				require.Zero(t, f.files.reads)
			}
			if scenario == "disabled" {
				require.Zero(t, f.transport.lookups)
			}
		})
	}
}

func TestOctoResendDoesNotGuessBetweenTasks(t *testing.T) {
	f := newResendFixture(t)
	f.save(t, false)
	f.save(t, false)
	req := f.admit(t, "owner", "group", "重发文件", "")
	f.service.executeQARequest(req)
	require.Empty(t, f.transport.sent)
	require.Zero(t, f.messages.reads)
	require.Contains(t, f.reply(t, req.msg), "引用原提问")
}

func TestOctoResendImmutableOutputVersion(t *testing.T) {
	f := newResendFixture(t)
	req := f.admit(t, "owner", "group", "生成并发送报告", "")
	b := req.octoBinding
	msg := &types.Message{ID: "answer", SessionID: req.session.ID, Role: "assistant", IsCompleted: true}
	files := types.MessageArtifacts{makeTestArtifact("report.pdf", f.data)}
	save := func(uncertain bool) error { return b.rememberOutputs(req.ctx, msg, files, uncertain) }
	require.NoError(t, save(true))
	original, err := b.findOutput(req.ctx, b.msg.MessageID)
	require.NoError(t, err)
	require.NoError(t, save(true))
	require.ErrorIs(t, save(false), ErrScopeDenied)
	files[0] = makeTestArtifact("report.pdf", []byte("changed"))
	require.ErrorIs(t, save(true), ErrScopeDenied)
	after, err := b.findOutput(req.ctx, b.msg.MessageID)
	require.NoError(t, err)
	require.Equal(t, original, after)
	require.Empty(t, f.transport.sent)
}

func TestOctoResendDetectsMissingOutputWrite(t *testing.T) {
	f := newResendFixture(t)
	req := f.admit(t, "owner", "group", "生成并发送报告", "")
	b := req.octoBinding
	require.NoError(t, f.service.db.Exec("CREATE TRIGGER ignore_output BEFORE UPDATE OF metadata ON im_channel_sessions BEGIN SELECT RAISE(IGNORE); END").Error)
	msg := &types.Message{ID: "answer", SessionID: req.session.ID, Role: "assistant", IsCompleted: true}
	files := types.MessageArtifacts{makeTestArtifact("report.pdf", f.data)}
	require.Error(t, b.rememberOutputs(req.ctx, msg, files, false))
	require.Empty(t, f.transport.sent)
}

func TestOctoSlashOriginals(t *testing.T) {
	for _, tc := range []struct {
		body, quote string
		count       int
	}{
		{"/files", "", 0}, {"/send all", "", 0}, {"/send 2", "1", 1}, {"/send all", "1", 2}, {"/send 00", "1", 0},
	} {
		t.Run(tc.body+"-"+tc.quote, func(t *testing.T) {
			f := newSelectionFixture(t, false)
			req := f.admit(t, "owner", "group", tc.body, tc.quote)
			f.service.executeQARequest(req)
			require.Len(t, f.transport.sent, tc.count)
			if tc.body == "/files" {
				require.Contains(t, f.reply(t, req.msg), "2. report.pdf")
			}
			if tc.count == 1 {
				require.Equal(t, []byte("second"), f.transport.sent[0])
			}
		})
	}
	for _, text := range []string{"/send", "/send all now", "/send 1,2", "/send -1", "/send confirm", "/files all", "请 /send all"} {
		require.Empty(t, nativeFileCommand(text))
	}
}

func TestCommitOutputBatchGoalDeliveryStatesAndSaveOnly(t *testing.T) {
	for _, saveOnly := range []bool{false, true} {
		name := "normal-goal-delivery"
		if saveOnly {
			name = "save-only-goal-delivery"
		}
		t.Run(name, func(t *testing.T) {
			f := newResendFixture(t)
			require.NoError(t, f.service.db.AutoMigrate(&types.MessageArtifactRecord{}))
			require.NoError(t, f.service.db.Exec("CREATE TABLE IF NOT EXISTS messages (id TEXT PRIMARY KEY, session_id TEXT, role TEXT, is_fallback BOOLEAN, deleted_at DATETIME)").Error)
			req := f.admit(t, "owner", "group", "生成并发送报告", "")
			defer req.cancel()
			msg := &types.Message{ID: "goal-answer", SessionID: req.session.ID, Role: "assistant"}
			require.NoError(t, f.service.db.Exec("INSERT INTO messages VALUES (?,?,'assistant',false,NULL)", msg.ID, msg.SessionID).Error)

			team := &octoTeamTurn{
				guarded:     true,
				assistantID: msg.ID,
				binding:     req.octoBinding,
				authorize:   func(context.Context) error { return nil },
			}
			ctx := withIMTurnState(req.ctx, func(s *imTurnState) {
				s.octoTeamTurn = team
				s.saveOnly = saveOnly
				s.hasSaveOnly = true
			})
			files := types.MessageArtifacts{makeTestArtifact("report.pdf", f.data)}
			require.NoError(t, req.octoBinding.commitOutputBatch(ctx, msg, files, true, true, 0))

			staged, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
			require.NoError(t, err)
			require.True(t, staged.GoalDelivery)
			require.Empty(t, staged.Origins)
			if saveOnly {
				require.Empty(t, staged.States, "save-only GoalDelivery staged batch must leave States empty")
				msg.IsCompleted = true
				require.NoError(t, req.octoBinding.rememberOutputs(ctx, msg, files, false))
				finalPtr, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
				require.NoError(t, err)
				require.Equal(t, []string{"saved"}, finalPtr.States)
			} else {
				require.Equal(t, []string{"unknown"}, staged.States, "normal GoalDelivery staged batch must initialize States to unknown")
				require.NoError(t, req.octoBinding.noteTeamReceipt(ctx, msg.ID, files, 0, "sent"))
				updated, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
				require.NoError(t, err)
				require.Equal(t, []string{"sent"}, updated.States)
			}
		})
	}
}

type failingCreateResendMessages struct {
	*resendMessages
	createErr error
	attempts  int
}

func (m *failingCreateResendMessages) CreateMessage(ctx context.Context, msg *types.Message) (*types.Message, error) {
	m.attempts++
	if m.createErr != nil {
		return nil, m.createErr
	}
	return m.resendMessages.CreateMessage(ctx, msg)
}

func TestOctoResendPersistsMessagesAndFeedsMultiTurnHistory(t *testing.T) {
	f := newResendFixture(t)
	db := f.service.db
	require.NoError(t, db.AutoMigrate(&types.Message{}, &types.MessageArtifactRecord{}))
	repo := repository.NewMessageRepository(db)
	f.service.messageService = &editMessages{MessageService: f.service.messageService, repo: repo}

	// Seed Turn 1 in DB: user asks to generate file, assistant produces & saves report.pdf.
	seed := f.admit(t, "owner", "group", "帮我生成一份报告", "")
	defer seed.cancel()
	turn1Time := time.Now().Add(-2 * time.Minute)
	_, err := repo.CreateMessage(seed.ctx, &types.Message{
		SessionID: seed.session.ID, RequestID: "turn-1", Role: "user",
		Content: "帮我生成一份报告", IsCompleted: true, Channel: "im", CreatedAt: turn1Time,
	})
	require.NoError(t, err)
	file := makeTestArtifact("report.pdf", f.data)
	file.CreatedAt = turn1Time.Add(time.Second)
	turn1Assistant, err := repo.CreateMessage(seed.ctx, &types.Message{
		SessionID: seed.session.ID, RequestID: "turn-1", Role: "assistant",
		Content: "已为您生成 report.pdf，需要时告诉我即可发送。", IsCompleted: true, Channel: "im",
		Artifacts: types.MessageArtifacts{file}, CreatedAt: turn1Time.Add(time.Second),
	})
	require.NoError(t, err)
	require.NoError(t, seed.octoBinding.rememberOutputs(seed.ctx, turn1Assistant, turn1Assistant.Artifacts, false))

	// Turn 2: user says "文件发我。" -> intercepted synchronously by handleOctoResend.
	req := f.admit(t, "owner", "group", "文件发我。", "")
	f.service.executeQARequest(req)
	require.Len(t, f.transport.sent, 1)
	require.Equal(t, f.data, f.transport.sent[0])
	receipt := f.reply(t, req.msg)
	require.Contains(t, receipt, "已重新发送原件")

	// Verify both user and assistant messages were persisted with matching RequestID.
	expectedReqID := octoResendRequestID(req.session.ID, req.msg.MessageID)
	var persisted []*types.Message
	require.NoError(t, db.Where("session_id = ? AND request_id = ?", req.session.ID, expectedReqID).
		Order("created_at ASC").Find(&persisted).Error)
	require.Len(t, persisted, 2)
	require.Equal(t, "user", persisted[0].Role)
	require.Equal(t, "文件发我。", persisted[0].Content)
	require.True(t, persisted[0].IsCompleted)
	require.Equal(t, "assistant", persisted[1].Role)
	require.Equal(t, receipt, persisted[1].Content)
	require.True(t, persisted[1].IsCompleted)
	require.False(t, persisted[1].IsFallback)
	require.NotNil(t, persisted[1].ExecutionContext.ResultSourceProof)
	require.True(t, persisted[1].ExecutionContext.ResultSourceProof.Complete)
	_, err = collaboration.ValidateStoredResultSourceProof(persisted[1].ExecutionContext.ResultSourceProof, persisted[1].Content)
	require.NoError(t, err)

	// Idempotent replay of the same incoming message ID must not duplicate rows.
	f.service.persistOctoResendTurn(req.ctx, req, "重发文件", receipt)
	var count int64
	require.NoError(t, db.Model(&types.Message{}).
		Where("session_id = ? AND request_id = ?", req.session.ID, expectedReqID).Count(&count).Error)
	require.Equal(t, int64(2), count)

	// Turn 3: LoadAgentHistory for "前面2个消息我说了什么？" in scoped IM context sees BOTH Turn 1 and Turn 2!
	nextCtx := types.WithIMKnowledgeScope(t.Context(), []string{"kb"})
	nextCtx = types.WithCollaborationQuery(nextCtx, "前面2个消息我说了什么？")
	loaded, _, err := appservice.LoadAgentHistory(nextCtx, repo, req.session.ID, 10000, true)
	require.NoError(t, err)
	require.Len(t, loaded, 4)
	require.Equal(t, "user", loaded[0].Role)
	require.Equal(t, "帮我生成一份报告", loaded[0].Content)
	require.Equal(t, "assistant", loaded[1].Role)
	require.Equal(t, "已为您生成 report.pdf，需要时告诉我即可发送。", loaded[1].Content)
	require.Equal(t, "user", loaded[2].Role)
	require.Equal(t, "文件发我。", loaded[2].Content)
	require.Equal(t, "assistant", loaded[3].Role)
	require.Equal(t, receipt, loaded[3].Content)
}

func TestOctoResendPersistenceFailureDoesNotBreakDelivery(t *testing.T) {
	f := newResendFixture(t)
	f.save(t, false)
	failing := &failingCreateResendMessages{
		resendMessages: f.messages,
		createErr:      errors.New("db temporarily unavailable"),
	}
	f.service.messageService = failing

	req := f.admit(t, "owner", "group", "文件发我。", "")
	f.service.executeQARequest(req)
	require.Len(t, f.transport.sent, 1, "DB persistence failure must never break file delivery")
	require.Equal(t, f.data, f.transport.sent[0])
	require.Contains(t, f.reply(t, req.msg), "已重新发送原件")
	require.Equal(t, 1, failing.attempts)
}
