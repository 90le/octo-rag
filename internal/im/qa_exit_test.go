package im

import (
	"context"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Tencent/WeKnora/internal/application/service/chat_pipeline"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/stream"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type exitSessionService struct {
	interfaces.SessionService
	run func(context.Context, *event.EventBus) error
}

func (s *exitSessionService) AgentQA(ctx context.Context, _ *types.QARequest, bus *event.EventBus) error {
	return s.run(ctx, bus)
}

func (s *exitSessionService) KnowledgeQA(ctx context.Context, _ *types.QARequest, bus *event.EventBus) error {
	return s.run(ctx, bus)
}

type qaExitResult struct {
	answer string
	err    error
}

func TestIMSandboxCancellationExplainsTemporaryFiles(t *testing.T) {
	ctx := types.WithIMSandboxGrant(context.Background(), types.IMSandboxGrant{
		SessionID: "session", TenantID: 7, ConfigID: "cfg", AllowShell: true,
		Revalidate: func(context.Context) error { return nil },
	})
	got := imQAFailureReplyForContext(ctx, context.Canceled)
	if got == imCancelledFallback || !strings.Contains(got, "临时文件可能丢失") {
		t.Fatalf("cancellation notice missing: %q", got)
	}
}

// Exercise both real consumers; for runQA, render errors as fallbackNonStream does.
func startQAExitHandler(
	ctx context.Context, stream, agent bool, run func(context.Context, *event.EventBus) error,
) <-chan qaExitResult {
	service := &Service{
		sessionService: &exitSessionService{run: run}, messageService: &fullOutputMessageService{},
		streamManager: &fullOutputStreamManager{},
	}
	var customAgent *types.CustomAgent
	if agent {
		customAgent = &types.CustomAgent{Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning}}
	}
	result := make(chan qaExitResult, 1)
	go func() {
		session := &types.Session{ID: "session"}
		if stream {
			sender := &recordingStreamSender{}
			err := service.handleMessageStream(ctx,
				&IncomingMessage{Platform: PlatformFeishu, UserID: "user", Content: "question"},
				session, customAgent, nil, nil, nil, sender, nil, "user", nil)
			_, final, ended := sender.snapshot()
			if err == nil && !ended {
				err = errors.New("handler returned without ending stream")
			}
			_ = service.waitForIMSandboxQuiescence(ctx, "test")
			result <- qaExitResult{answer: final, err: err}
			return
		}
		answer, err := service.runQA(ctx, session, "question", customAgent, nil, nil, nil, "user", nil)
		if err != nil {
			answer = imQAFailureReply(err)
		}
		_ = service.waitForIMSandboxQuiescence(ctx, "test")
		result <- qaExitResult{answer: answer, err: err}
	}()
	return result
}

func checkQAExitResult(t *testing.T, result <-chan qaExitResult, stream, failed bool, want string) {
	t.Helper()
	// Wait for all runnable goroutines before inspecting the result. This exposes
	// premature completion without scheduler-dependent sleeps or real-time delays.
	synctest.Wait()
	select {
	case got := <-result:
		wantErr := failed && !stream
		if (got.err != nil) != wantErr || got.answer != want {
			t.Fatalf("answer=%q err=%v; want answer=%q error=%v", got.answer, got.err, want, wantErr)
		}
	default:
		t.Fatal("QA consumer did not return")
	}
}

func TestIMQAAgentReturnClosesReply(t *testing.T) {
	for _, stream := range []bool{true, false} {
		mode := "runQA"
		if stream {
			mode = "stream"
		}
		for _, tc := range []struct {
			name   string
			events []event.Event
			err    error
			want   string
			failed bool
		}{
			{name: "no events", want: imNoAnswerFallback},
			{name: "complete only", want: "completed answer", events: []event.Event{
				{Type: event.EventAgentComplete, Data: event.AgentCompleteData{FinalAnswer: "completed answer"}},
			}},
			{name: "partial answer", want: "partial answer", events: []event.Event{
				{Type: event.EventAgentFinalAnswer, Data: event.AgentFinalAnswerData{Content: "partial answer"}},
			}},
			{name: "terminal answer without complete", want: "final answer", events: []event.Event{
				{
					Type: event.EventAgentFinalAnswer,
					Data: event.AgentFinalAnswerData{Content: "final answer", Done: true},
				},
			}},
			{name: "normal completion", want: "final answer", events: []event.Event{
				{
					Type: event.EventAgentFinalAnswer,
					Data: event.AgentFinalAnswerData{Content: "final answer", Done: true},
				},
				{Type: event.EventAgentComplete, Data: event.AgentCompleteData{FinalAnswer: "final answer"}},
			}},
			{
				name: "initialization error", err: errors.New("model unavailable"), failed: true,
				want: imQAFailureReply(errors.New("QA execution error: model unavailable")),
			},
			{
				name: "error event", failed: true,
				want: imQAFailureReply(errors.New("QA pipeline error: upstream failed")),
				events: []event.Event{
					{Type: event.EventError, Data: event.ErrorData{Error: "upstream failed"}},
				},
			},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					started := time.Now()
					result := startQAExitHandler(ctx, stream, true, func(
						ctx context.Context, bus *event.EventBus,
					) error {
						for _, evt := range tc.events {
							if err := bus.Emit(ctx, evt); err != nil {
								return err
							}
						}
						return tc.err
					})
					checkQAExitResult(t, result, stream, tc.failed, tc.want)
					if time.Since(started) >= time.Second {
						t.Fatal("reply relied on the completion wait timeout")
					}
				})
			})
		}
	}
}

func TestIMQACompleteBeforeError(t *testing.T) {
	for _, stream := range []bool{true, false} {
		mode := "runQA"
		if stream {
			mode = "stream"
		}
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				releaseError := make(chan struct{})
				result := startQAExitHandler(ctx, stream, true, func(ctx context.Context, bus *event.EventBus) error {
					if err := bus.Emit(ctx, event.Event{
						Type: event.EventAgentComplete, Data: event.AgentCompleteData{},
					}); err != nil {
						return err
					}
					// executeLoop emits Complete in its defer; Execute then emits Error,
					// and AgentQA returns nil. Hold that boundary to expose early finalization.
					select {
					case <-releaseError:
					case <-ctx.Done():
					}
					_ = bus.Emit(ctx, event.Event{
						Type: event.EventError, Data: event.ErrorData{Error: "upstream failed"},
					})
					return nil
				})
				synctest.Wait()
				select {
				case got := <-result:
					t.Fatalf("Complete ended the reply before Error: %+v", got)
				default:
				}
				close(releaseError)
				want := imQAFailureReply(errors.New("QA pipeline error: upstream failed"))
				checkQAExitResult(t, result, stream, true, want)
			})
		})
	}
}

func TestIMZeroStepNormalChatCancelSkipsSandboxWarning(t *testing.T) {
	newGrantCtx := func(base context.Context) context.Context {
		return types.WithIMSandboxGrant(base, types.IMSandboxGrant{
			SessionID:  "session",
			TenantID:   7,
			ConfigID:   "cfg",
			AllowShell: true,
			Revalidate: func(context.Context) error { return nil },
		})
	}

	for _, stream := range []bool{true, false} {
		mode := "runQA"
		if stream {
			mode = "stream"
		}

		t.Run(mode+"/zero_step_cancel_skips_warning", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(newGrantCtx(context.Background()))
				defer cancel()

				messages := &fullOutputMessageService{}
				sender := &recordingStreamSender{}
				service := &Service{
					sessionService: &exitSessionService{run: func(runCtx context.Context, bus *event.EventBus) error {
						// Non-sandbox tools like thinking must NOT flip sandboxUsed.
						_ = bus.Emit(runCtx, event.Event{
							Type: event.EventAgentToolCall,
							Data: event.AgentToolCallData{ToolCallID: "tc-think", ToolName: "thinking"},
						})
						<-runCtx.Done()
						return runCtx.Err()
					}},
					messageService: messages,
					streamManager:  &fullOutputStreamManager{},
				}

				customAgent := &types.CustomAgent{Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning}}
				session := &types.Session{ID: "session", TenantID: 7}
				done := make(chan qaExitResult, 1)
				go func() {
					if stream {
						err := service.handleMessageStream(
							ctx,
							&IncomingMessage{Platform: PlatformFeishu, UserID: "user", Content: "你好"},
							session, customAgent, nil, nil, nil, sender, nil, "user", nil,
						)
						_, final, _ := sender.snapshot()
						done <- qaExitResult{answer: final, err: err}
						return
					}
					answer, err := service.runQA(ctx, session, "你好", customAgent, nil, nil, nil, "user", nil)
					done <- qaExitResult{answer: answer, err: err}
				}()

				synctest.Wait()
				cancel()
				synctest.Wait()

				got := <-done
				if stream {
					require.NoError(t, got.err)
					require.Equal(t, imCancelledFallback, got.answer)
					require.NotContains(t, got.answer, "未完成的沙箱临时文件可能丢失")
				} else {
					require.ErrorIs(t, got.err, context.Canceled)
				}
				stored := messages.latestUpdate()
				require.NotNil(t, stored)
				require.Equal(t, imCancelledFallback, stored.Content)
				require.NotContains(t, stored.Content, "未完成的沙箱临时文件可能丢失")
			})
		})

		for _, toolName := range []string{
			"shell_exec",
			"write_sandbox_file",
			"edit_sandbox_file",
			"write_script",
			"apply_patch",
			"sandbox_ls",
			"local_browser",
		} {
			t.Run(mode+"/sandbox_used_cancel_keeps_warning/"+toolName, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					ctx, cancel := context.WithCancel(newGrantCtx(context.Background()))
					defer cancel()

					messages := &fullOutputMessageService{}
					sender := &recordingStreamSender{}
					service := &Service{
						sessionService: &exitSessionService{run: func(runCtx context.Context, bus *event.EventBus) error {
							require.NoError(t, bus.EmitAndWait(runCtx, event.Event{
								Type: event.EventAgentToolCall,
								Data: event.AgentToolCallData{ToolCallID: "tc-sandbox", ToolName: toolName},
							}))
							<-runCtx.Done()
							return runCtx.Err()
						}},
						messageService: messages,
						streamManager:  &fullOutputStreamManager{},
					}

					customAgent := &types.CustomAgent{Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning}}
					session := &types.Session{ID: "session", TenantID: 7}
					done := make(chan qaExitResult, 1)
					go func() {
						if stream {
							err := service.handleMessageStream(
								ctx,
								&IncomingMessage{Platform: PlatformFeishu, UserID: "user", Content: "执行沙箱任务"},
								session, customAgent, nil, nil, nil, sender, nil, "user", nil,
							)
							_, final, _ := sender.snapshot()
							done <- qaExitResult{answer: final, err: err}
							return
						}
						answer, err := service.runQA(ctx, session, "执行沙箱任务", customAgent, nil, nil, nil, "user", nil)
						done <- qaExitResult{answer: answer, err: err}
					}()

					synctest.Wait()
					cancel()
					synctest.Wait()

					got := <-done
					if stream {
						require.NoError(t, got.err)
						require.Contains(t, got.answer, imCancelledFallback)
						require.Contains(t, got.answer, "未完成的沙箱临时文件可能丢失")
					} else {
						require.ErrorIs(t, got.err, context.Canceled)
					}
					stored := messages.latestUpdate()
					require.NotNil(t, stored)
					require.Contains(t, stored.Content, "未完成的沙箱临时文件可能丢失")
				})
			})
		}
	}
}

func TestIMQAWaitsForPendingEvents(t *testing.T) {
	for _, stream := range []bool{true, false} {
		mode := "runQA"
		if stream {
			mode = "stream"
		}
		for _, agent := range []bool{true, false} {
			name := "knowledge async answer"
			if agent {
				name = "agent completion after terminal answer"
			}
			t.Run(mode+"/"+name, func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					release := make(chan struct{})
					result := startQAExitHandler(ctx, stream, agent, func(
						ctx context.Context, bus *event.EventBus,
					) error {
						answer := event.Event{
							Type: event.EventAgentFinalAnswer,
							Data: event.AgentFinalAnswerData{Content: "answer", Done: true},
						}
						if agent {
							if err := bus.Emit(ctx, answer); err != nil {
								return err
							}
							select {
							case <-release:
							case <-ctx.Done():
								return ctx.Err()
							}
							return bus.Emit(ctx, event.Event{
								Type: event.EventAgentComplete, Data: event.AgentCompleteData{FinalAnswer: "answer"},
							})
						}
						go func() {
							select {
							case <-release:
								_ = bus.Emit(ctx, answer)
							case <-ctx.Done():
							}
						}()
						return nil
					})
					synctest.Wait()
					select {
					case got := <-result:
						t.Fatalf("reply ended before pending event: %+v", got)
					default:
					}
					close(release)
					checkQAExitResult(t, result, stream, false, "answer")
				})
			})
		}
	}
}

func TestIMQACancellationStopsProducer(t *testing.T) {
	for _, stream := range []bool{true, false} {
		mode := "runQA"
		if stream {
			mode = "stream"
		}
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				stopped := make(chan struct{})
				result := startQAExitHandler(ctx, stream, true, func(ctx context.Context, _ *event.EventBus) error {
					<-ctx.Done()
					close(stopped)
					return ctx.Err()
				})
				synctest.Wait()
				cancel()
				synctest.Wait()
				select {
				case got := <-result:
					if stream && got.err != nil {
						t.Fatal(got.err)
					}
					if !stream && !errors.Is(got.err, context.Canceled) {
						t.Fatalf("expected cancellation, got %v", got.err)
					}
				default:
					t.Fatal("cancellation did not end the reply")
				}
				select {
				case <-stopped:
				default:
					t.Fatal("QA producer did not stop")
				}
			})
		})
	}
}

// The turn owner must not release its lock while an asynchronous AgentQA
// sandbox operation or stop is pending.
func TestIMQACancellationWaitsForSandboxStopBeforeReturn(t *testing.T) {
	for _, stream := range []bool{true, false} {
		name := "runQA"
		if stream {
			name = "stream"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				base, cancel := context.WithCancel(context.Background())
				defer cancel()
				ctx := types.WithIMSandboxGrant(
					base,
					types.IMSandboxGrant{
						SessionID:  "session",
						TenantID:   7,
						ConfigID:   "cfg",
						AllowShell: true,
						Revalidate: func(context.Context) error { return nil },
					},
				)
				started, finishOp, stopStarted, finishStop := make(
					chan struct{},
				), make(
					chan struct{},
				), make(
					chan struct{},
				), make(
					chan struct{},
				)
				attempts := 0
				result := startQAExitHandler(ctx, stream, true, func(callCtx context.Context, _ *event.EventBus) error {
					grant, ok := types.IMSandboxGrantFromContext(callCtx)
					if !ok {
						return errors.New("grant missing")
					}
					track, done, err := grant.TurnBarrier.Begin()
					if err != nil {
						return err
					}
					track("container", func(context.Context) error {
						attempts++
						if attempts == 1 {
							return errors.New("docker unavailable")
						}
						close(stopStarted)
						<-finishStop
						return nil
					})
					close(started)
					<-callCtx.Done()
					<-finishOp
					done()
					return callCtx.Err()
				})
				<-started
				cancel()
				synctest.Wait()
				select {
				case <-result:
					t.Fatal("handler returned while sandbox operation was active")
				default:
				}
				grant, _ := types.IMSandboxGrantFromContext(ctx)
				_, _, err := grant.TurnBarrier.Begin()
				if err == nil {
					t.Fatal("sealed turn accepted another sandbox operation")
				}
				close(finishOp)
				<-stopStarted
				if attempts != 2 {
					t.Fatalf("expected stop retry, got %d", attempts)
				}
				synctest.Wait()
				select {
				case <-result:
					t.Fatal("handler returned before container stop was confirmed")
				default:
				}
				close(finishStop)
				synctest.Wait()
				select {
				case <-result:
				default:
					t.Fatal("handler did not return after confirmed stop")
				}
			})
		})
	}
}

type closedStreamModel struct{}

func (closedStreamModel) GetModelID() string   { return "closed-stream" }
func (closedStreamModel) GetModelName() string { return "closed-stream" }

func (closedStreamModel) Chat(context.Context, []chat.Message, *chat.ChatOptions) (*types.ChatResponse, error) {
	return nil, errors.New("expected a streaming request")
}

func (closedStreamModel) ChatStream(
	context.Context, []chat.Message, *chat.ChatOptions,
) (<-chan types.StreamResponse, error) {
	responses := make(chan types.StreamResponse)
	close(responses)
	return responses, nil
}

type closedStreamModels struct{ interfaces.ModelService }

func (closedStreamModels) GetChatModel(context.Context, string) (chat.Chat, error) {
	return closedStreamModel{}, nil
}

// Exercise the real asynchronous plugin and both IM consumers together. An
// empty provider channel must produce a failure before the QA deadline.
func TestIMQAClosedProviderStream(t *testing.T) {
	for _, streaming := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			plugin := chatpipeline.NewPluginChatCompletionStream(chatpipeline.NewEventManager(), closedStreamModels{})
			run := func(ctx context.Context, bus *event.EventBus) error {
				cm := &types.ChatManage{}
				cm.UserContent = "question"
				cm.SessionID = "session"
				cm.EventBus = event.NewEventBusAdapter(bus)
				if err := plugin.OnEvent(ctx, types.CHAT_COMPLETION_STREAM, cm, func() *chatpipeline.PluginError {
					return nil
				}); err != nil {
					t.Errorf("stream setup failed: %v", err)
					return err.Err
				}
				return nil
			}
			result := startQAExitHandler(t.Context(), streaming, false, run)
			checkQAExitResult(t, result, streaming, true, imErrorFallback)
		})
	}
}

func TestIMQAQuickSilentProducerDeadline(t *testing.T) {
	for _, stream := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			result := startQAExitHandler(t.Context(), stream, false, func(context.Context, *event.EventBus) error { return nil })
			synctest.Wait()
			time.Sleep(imQuickQATimeout + time.Second)
			checkQAExitResult(t, result, stream, true, imTimeoutFallback)
		})
	}
}

type failingCreateMessages struct {
	fullOutputMessageService
	failAt int
}

func (s *failingCreateMessages) CreateMessage(ctx context.Context, msg *types.Message) (*types.Message, error) {
	s.failAt--
	if s.failAt == 0 {
		return nil, errors.New("insert failed")
	}
	return s.fullOutputMessageService.CreateMessage(ctx, msg)
}

func TestIMStreamInsertFailuresEndCard(t *testing.T) {
	for _, n := range []int{1, 2} {
		s, a, _, order := newFullOutputHarness("answer")
		s.messageService = &failingCreateMessages{failAt: n}
		err := s.handleMessageStream(t.Context(), &IncomingMessage{Content: "q"}, &types.Session{ID: "s"}, nil, nil, nil, nil, a, a, "u", nil)
		if err == nil || strings.Join(order.snapshot(), ",") != "start,end" {
			t.Fatalf("insert %d: events %v err=%v", n, order.snapshot(), err)
		}
	}
}

func TestIMSourcesRecheckedBeforeStreamAndFallback(t *testing.T) {
	for _, mode := range []string{"stream", "full", "plain"} {
		s, a, _, _ := newFullOutputHarness("private")
		sources := &externalSources{}
		sources.track("member", func(context.Context) error { return ErrScopeDenied })
		ctx := withIMTurnState(t.Context(), func(s *imTurnState) {
			s.externalSources = sources
		})
		msg, session := &IncomingMessage{Content: "q"}, &types.Session{ID: "s"}
		var err error
		switch mode {
		case "stream":
			err = s.handleMessageStream(ctx, msg, session, nil, nil, nil, nil, a, a, "u", nil)
		case "full":
			err = s.handleMessageFullOutput(ctx, msg, session, nil, nil, nil, nil, a, a, "u", nil)
		case "plain":
			err = s.fallbackNonStream(ctx, msg, session, nil, nil, nil, nil, a, "u", nil)
		}
		if !errors.Is(err, ErrScopeDenied) || a.plainReplies != 0 || a.finalContent != "" || a.updates != 0 {
			t.Fatalf("%s: unauthorized send or missing rejection: %v", mode, err)
		}
	}
}

type lateCancelMessages struct {
	fullOutputMessageService
	cancel context.CancelFunc
}

func (m *lateCancelMessages) UpdateMessage(ctx context.Context, msg *types.Message) error {
	m.cancel()
	if err := ctx.Err(); err != nil {
		return err
	}
	return m.fullOutputMessageService.UpdateMessage(ctx, msg)
}

func TestIMQALateCancellationPreservesHistory(t *testing.T) {
	s, _, _, _ := newFullOutputHarness("delivered")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	messages := &lateCancelMessages{cancel: cancel}
	s.messageService = messages
	answer, err := s.runQA(ctx, &types.Session{ID: "s"}, "question", nil, nil, nil, nil, "u", nil)
	stored := messages.latestUpdate()
	if err != nil || answer != "delivered" || stored == nil || stored.Content != answer || !stored.IsCompleted {
		t.Fatalf("answer=%q err=%v stored=%v", answer, err, stored)
	}
}

func TestIMQAPartialStreamErrorIsNotSuccess(t *testing.T) {
	for _, stream := range []bool{true, false} {
		s, a, _, _ := newFullOutputHarness("")
		s.sessionService = &exitSessionService{run: func(ctx context.Context, bus *event.EventBus) error {
			if err := bus.Emit(ctx, event.Event{Type: event.EventAgentFinalAnswer, Data: event.AgentFinalAnswerData{Content: "incomplete"}}); err != nil {
				return err
			}
			return bus.Emit(ctx, event.Event{Type: event.EventError, Data: event.ErrorData{Error: types.StreamEndedEarlyError}})
		}}
		session := &types.Session{ID: "s"}
		if stream {
			err := s.handleMessageStream(t.Context(), &IncomingMessage{Content: "q"}, session, nil, nil, nil, nil, a, a, "u", nil)
			if err != nil || a.finalContent != imErrorFallback || a.plainReplies != 0 {
				t.Fatalf("unexpected delivery: %q, %v", a.finalContent, err)
			}
		} else {
			answer, err := s.runQA(t.Context(), session, "q", nil, nil, nil, nil, "u", nil)
			if err == nil || answer != "" {
				t.Fatalf("partial answer accepted: %q", answer)
			}
		}
		stored := s.messageService.(*fullOutputMessageService).latestUpdate()
		if stored == nil || stored.Content != imErrorFallback || stored.IsCompleted || !stored.IsFallback || stored.RunState != types.MessageRunStateFailed {
			t.Fatalf("failure history contains a draft or was completed: %+v", stored)
		}
	}
}

type retryDisplaySender struct{ recordingStreamSender }

func (s *retryDisplaySender) UpdateStreamContent(ctx context.Context, msg *IncomingMessage, id, content string) error {
	if err := s.recordingStreamSender.UpdateStreamContent(ctx, msg, id, content); err != nil {
		return err
	}
	chunks, _, _ := s.snapshot()
	if len(chunks) == 1 {
		return errors.New("unavailable")
	}
	return nil
}

func TestIMFlushRetriesFailureAndSkipsUnchangedFrames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, _, _, _ := newFullOutputHarness("")
		s.streamManager = stream.NewMemoryStreamManager()
		sender := &retryDisplaySender{}
		s.sessionService = &exitSessionService{run: func(ctx context.Context, bus *event.EventBus) error {
			emit := func(text string, done bool) error {
				return bus.Emit(ctx, event.Event{Type: event.EventAgentFinalAnswer, Data: event.AgentFinalAnswerData{Content: text, Done: done}})
			}
			if err := emit("first", false); err != nil {
				return err
			}
			time.Sleep(4*streamFlushInterval + time.Millisecond)
			if err := emit(" second", false); err != nil {
				return err
			}
			time.Sleep(3 * streamFlushInterval)
			return emit("", true)
		}}
		require.NoError(t, s.handleMessageStream(t.Context(), &IncomingMessage{Content: "question"}, &types.Session{ID: "s"}, nil, nil, nil, nil, sender, nil, "u", nil))
		chunks, final, ended := sender.snapshot()
		require.Equal(t, []string{"first", "first", "first second"}, chunks)
		require.Equal(t, "first second", final)
		require.True(t, ended)
	})
}

func TestIMLocalStopDoesNotWaitForPoll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := stream.NewMemoryStreamManager()
		s := &Service{streamManager: m}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go s.watchStreamManagerStop(ctx, "s", "m", cancel)
		synctest.Wait()
		require.NoError(t, m.AppendEvent(ctx, "s", "m", interfaces.StreamEvent{Type: "stop", Done: true}))
		synctest.Wait()
		require.ErrorIs(t, ctx.Err(), context.Canceled)
	})
}

func TestIMRunQAPreservesNoProgressOverGenericError(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(context.Context, *event.EventBus) error
	}{
		{
			name: "complete_failed_then_error_event",
			setup: func(ctx context.Context, bus *event.EventBus) error {
				_ = bus.Emit(ctx, event.Event{Type: event.EventAgentComplete, Data: event.AgentCompleteData{Failed: true}})
				_ = bus.Emit(ctx, event.Event{Type: event.EventError, Data: event.ErrorData{Error: types.ErrAgentNoProgress.Error()}})
				return nil
			},
		},
		{
			name: "final_answer_complete_failed_then_typed_return",
			setup: func(ctx context.Context, bus *event.EventBus) error {
				_ = bus.Emit(ctx, event.Event{Type: event.EventAgentFinalAnswer, Data: event.AgentFinalAnswerData{Content: "partial", Done: true}})
				_ = bus.Emit(ctx, event.Event{Type: event.EventAgentComplete, Data: event.AgentCompleteData{Failed: true}})
				return types.ErrAgentNoProgress
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				result := startQAExitHandler(t.Context(), false, true, tc.setup)
				synctest.Wait()
				got := <-result
				require.ErrorIs(t, got.err, types.ErrAgentNoProgress)
				require.Contains(t, got.answer, "调整要求")
			})
		})
	}
}
