package im

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestIMCompletionEvidenceOnAgentReturn(t *testing.T) {
	for _, stream := range []bool{false, true} {
		result := startQAExitHandler(t.Context(), stream, true, func(ctx context.Context, bus *event.EventBus) error {
			return bus.EmitAndWait(ctx, event.Event{Type: event.EventAgentComplete, Data: event.AgentCompleteData{
				FinalAnswer: "classified", RequiresEvidence: true,
				RecheckEvidence: func(context.Context) error { return errors.New("revoked") },
				Artifacts:       types.MessageArtifacts{{FileName: "classified.txt"}},
			}})
		})
		got := <-result
		require.ErrorIs(t, got.err, ErrScopeDenied)
		require.NotContains(t, got.answer, "classified")
	}
}

func TestIMCompletionEvidenceBeforeTeamAndFileOutput(t *testing.T) {
	ctx := event.WithCompletionEvidence(t.Context())
	stage := &textOutputStage{}
	ctx = context.WithValue(ctx, textOutputKey{}, stage)
	ctx = context.WithValue(ctx, octoTeamTurnKey{}, &octoTeamTurn{})
	event.BindCompletionEvidence(ctx, event.AgentCompleteData{RequiresEvidence: true})
	msg := &types.Message{ID: "m", Role: "assistant", Content: "private", KnowledgeReferences: types.References{{KnowledgeID: "secret"}}, Artifacts: types.MessageArtifacts{{FileName: "secret.md"}}}
	answer := (&Service{}).finalizeIMArtifacts(ctx, msg, msg.Content, true)
	require.NotContains(t, answer, "private")
	require.Empty(t, msg.Artifacts)
	require.NotNil(t, msg.Artifacts)
	require.Empty(t, msg.KnowledgeReferences)
	require.True(t, stage.closed)
	require.ErrorIs(t, authorizeIMSources(imOutboundContext(ctx)), ErrScopeDenied)
}

func completionEvidenceRun(final string, check func(context.Context) error) func(context.Context, *event.EventBus) error {
	return func(ctx context.Context, bus *event.EventBus) error {
		if err := bus.Emit(ctx, event.Event{
			Type: event.EventAgentFinalAnswer,
			Data: event.AgentFinalAnswerData{Content: final, Done: true},
		}); err != nil {
			return err
		}
		return bus.EmitAndWait(ctx, event.Event{
			Type: event.EventAgentComplete,
			Data: event.AgentCompleteData{
				FinalAnswer: final, RequiresEvidence: true, RecheckEvidence: check,
			},
		})
	}
}

type completionBoundaryAdapter struct {
	Adapter
	mu          sync.Mutex
	cancel      context.CancelFunc
	revoke      func()
	revokeAfter bool
	finalWrites int
	endWrites   int
	replies     int
	final       string
}

func (a *completionBoundaryAdapter) SupportsFullOutputProgress() bool { return true }

func (a *completionBoundaryAdapter) StartStream(context.Context, *IncomingMessage) (string, error) {
	return "completion-boundary-stream", nil
}

func (a *completionBoundaryAdapter) UpdateStreamContent(
	ctx context.Context, _ *IncomingMessage, _ string, _ string,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return event.CheckCompletionEvidence(ctx)
}

func (a *completionBoundaryAdapter) FinalizeStream(
	ctx context.Context, _ *IncomingMessage, _ string, final string,
) error {
	if a.cancel != nil {
		a.cancel()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := event.CheckCompletionEvidence(ctx); err != nil {
		return err
	}
	a.mu.Lock()
	a.finalWrites++
	a.final = final
	a.mu.Unlock()
	if a.revokeAfter && a.revoke != nil {
		a.revoke()
	}
	return nil
}

func (a *completionBoundaryAdapter) EndStream(ctx context.Context, _ *IncomingMessage, _ string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := event.CheckCompletionEvidence(ctx); err != nil {
		return err
	}
	a.mu.Lock()
	a.endWrites++
	a.mu.Unlock()
	return nil
}

func (a *completionBoundaryAdapter) SendReply(
	ctx context.Context, _ *IncomingMessage, reply *ReplyMessage,
) error {
	if a.cancel != nil {
		a.cancel()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := event.CheckCompletionEvidence(ctx); err != nil {
		return err
	}
	a.mu.Lock()
	a.replies++
	a.final = reply.Content
	a.mu.Unlock()
	return nil
}

func (a *completionBoundaryAdapter) snapshot() (finalWrites, endWrites, replies int, content string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.finalWrites, a.endWrites, a.replies, a.final
}

func TestIMCompletionEvidenceAllowsOneAuthorizedFinalDelivery(t *testing.T) {
	for _, mode := range []string{"full", "stream", "plain"} {
		t.Run(mode, func(t *testing.T) {
			service, adapter, _, order := newFullOutputHarness("")
			service.sessionService = &exitSessionService{
				run: completionEvidenceRun("authorized-final", func(context.Context) error { return nil }),
			}
			ctx := event.WithCompletionEvidence(t.Context())
			msg := &IncomingMessage{Platform: PlatformFeishu, UserID: "user", Content: "question"}
			session := &types.Session{ID: "completion-session"}
			var err error
			switch mode {
			case "full":
				err = service.handleMessageFullOutput(
					ctx, msg, session, nil, nil, nil, nil, adapter, adapter, "user", nil,
				)
			case "stream":
				err = service.handleMessageStream(
					ctx, msg, session, nil, nil, nil, nil, adapter, adapter, "user", nil,
				)
			default:
				err = service.fallbackNonStream(
					ctx, msg, session, nil, nil, nil, nil, adapter, "user", nil,
				)
			}
			require.NoError(t, err)
			steps := order.snapshot()
			finalize, replies := 0, 0
			for _, step := range steps {
				switch step {
				case "finalize":
					finalize++
				case "plain-reply":
					replies++
				}
			}
			require.Equal(t, 1, finalize+replies, "final answer must be accepted exactly once: %v", steps)
			require.Equal(t, "authorized-final", adapter.finalContentOrReply(finalize, replies))
		})
	}
}

func (a *fullOutputAdapter) finalContentOrReply(finalize, replies int) string {
	if finalize > 0 {
		return a.finalContent
	}
	if replies > 0 {
		return a.plainContent
	}
	return ""
}

func TestIMFullOutputFinalBoundaryStopHasZeroPlatformWrites(t *testing.T) {
	ctx, cancel := context.WithCancel(event.WithCompletionEvidence(t.Context()))
	adapter := &completionBoundaryAdapter{cancel: cancel}
	service := &Service{
		sessionService: &exitSessionService{
			run: completionEvidenceRun("private-final", func(context.Context) error { return nil }),
		},
		messageService: &fullOutputMessageService{},
		streamManager:  &fullOutputStreamManager{},
	}
	err := service.handleMessageFullOutput(
		ctx,
		&IncomingMessage{Platform: PlatformFeishu, UserID: "user", Content: "question"},
		&types.Session{ID: "stop-boundary"},
		nil, nil, nil, nil, adapter, adapter, "user", nil,
	)
	require.ErrorIs(t, err, context.Canceled)
	finalWrites, endWrites, replies, content := adapter.snapshot()
	require.Zero(t, finalWrites)
	require.Zero(t, endWrites)
	require.Zero(t, replies)
	require.Empty(t, content)
}

func TestIMStreamFinalBoundaryStopHasZeroPlatformWrites(t *testing.T) {
	ctx, cancel := context.WithCancel(event.WithCompletionEvidence(t.Context()))
	adapter := &completionBoundaryAdapter{cancel: cancel}
	service := &Service{
		sessionService: &exitSessionService{
			run: completionEvidenceRun("private-final", func(context.Context) error { return nil }),
		},
		messageService: &fullOutputMessageService{},
		streamManager:  &fullOutputStreamManager{},
	}
	err := service.handleMessageStream(
		ctx,
		&IncomingMessage{Platform: PlatformFeishu, UserID: "user", Content: "question"},
		&types.Session{ID: "stop-stream-boundary"},
		nil, nil, nil, nil, adapter, adapter, "user", nil,
	)
	require.ErrorIs(t, err, ErrScopeDenied)
	finalWrites, endWrites, replies, content := adapter.snapshot()
	require.Zero(t, finalWrites)
	require.Zero(t, endWrites)
	require.Zero(t, replies)
	require.Empty(t, content)
}

func TestIMNonStreamFinalBoundaryStopHasZeroPlatformWrites(t *testing.T) {
	ctx, cancel := context.WithCancel(event.WithCompletionEvidence(t.Context()))
	adapter := &completionBoundaryAdapter{cancel: cancel}
	service := &Service{
		sessionService: &exitSessionService{
			run: completionEvidenceRun("private-final", func(context.Context) error { return nil }),
		},
		messageService: &fullOutputMessageService{},
		streamManager:  &fullOutputStreamManager{},
	}
	err := service.fallbackNonStream(
		ctx,
		&IncomingMessage{Platform: PlatformFeishu, UserID: "user", Content: "question"},
		&types.Session{ID: "stop-plain-boundary"},
		nil, nil, nil, nil, adapter, "user", nil,
	)
	require.ErrorIs(t, err, context.Canceled)
	finalWrites, endWrites, replies, content := adapter.snapshot()
	require.Zero(t, finalWrites)
	require.Zero(t, endWrites)
	require.Zero(t, replies)
	require.Empty(t, content)
}

func TestIMFullOutputRevocationBeforeEndDoesNotRewriteContent(t *testing.T) {
	var revoked atomic.Bool
	adapter := &completionBoundaryAdapter{
		revokeAfter: true,
		revoke:      func() { revoked.Store(true) },
	}
	service := &Service{
		sessionService: &exitSessionService{
			run: completionEvidenceRun("authorized-once", func(context.Context) error {
				if revoked.Load() {
					return errors.New("revoked")
				}
				return nil
			}),
		},
		messageService: &fullOutputMessageService{},
		streamManager:  &fullOutputStreamManager{},
	}
	err := service.handleMessageFullOutput(
		event.WithCompletionEvidence(t.Context()),
		&IncomingMessage{Platform: PlatformFeishu, UserID: "user", Content: "question"},
		&types.Session{ID: "revoke-before-end"},
		nil, nil, nil, nil, adapter, adapter, "user", nil,
	)
	require.ErrorIs(t, err, ErrScopeDenied)
	finalWrites, endWrites, replies, content := adapter.snapshot()
	require.Equal(t, 1, finalWrites)
	require.Zero(t, endWrites)
	require.Zero(t, replies)
	require.Equal(t, "authorized-once", content)
}

func TestIMCompletionEvidenceUnknownFinalizeDoesNotReplay(t *testing.T) {
	for _, mode := range []string{"full", "stream"} {
		t.Run(mode, func(t *testing.T) {
			service, adapter, _, order := newFullOutputHarness("")
			adapter.finalizeErr = errors.New("timed out after request write")
			service.sessionService = &exitSessionService{
				run: completionEvidenceRun("uncertain-final", func(context.Context) error { return nil }),
			}
			ctx := event.WithCompletionEvidence(t.Context())
			msg := &IncomingMessage{Platform: PlatformFeishu, UserID: "user", Content: "question"}
			session := &types.Session{ID: "unknown-final"}
			var err error
			if mode == "full" {
				err = service.handleMessageFullOutput(
					ctx, msg, session, nil, nil, nil, nil, adapter, adapter, "user", nil,
				)
			} else {
				err = service.handleMessageStream(
					ctx, msg, session, nil, nil, nil, nil, adapter, adapter, "user", nil,
				)
			}
			require.Error(t, err)
			require.Zero(t, adapter.plainReplies)
			for _, step := range order.snapshot() {
				require.NotEqual(t, "plain-reply", step)
				require.NotEqual(t, "end", step)
			}
		})
	}
}

func TestIMCompletionEvidenceUnknownFinalizeFailsClosedBeforeVerifierBind(t *testing.T) {
	for _, mode := range []string{"full", "stream"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				service, adapter, _, order := newFullOutputHarness("")
				adapter.finalizeErr = errors.New("timed out after request write")
				service.sessionService = &exitSessionService{
					run: func(ctx context.Context, bus *event.EventBus) error {
						return bus.Emit(ctx, event.Event{
							Type: event.EventAgentFinalAnswer,
							Data: event.AgentFinalAnswerData{Content: "uncertain-final", Done: true},
						})
					},
				}
				ctx := event.WithCompletionEvidence(context.Background())
				msg := &IncomingMessage{Platform: PlatformFeishu, UserID: "user", Content: "question"}
				session := &types.Session{ID: "unknown-final-before-bind"}
				var err error
				if mode == "full" {
					err = service.handleMessageFullOutput(
						ctx, msg, session, nil, nil, nil, nil, adapter, adapter, "user", nil,
					)
				} else {
					err = service.handleMessageStream(
						ctx, msg, session, nil, nil, nil, nil, adapter, adapter, "user", nil,
					)
				}
				require.Error(t, err)
				require.ErrorIs(t, event.CheckCompletionEvidence(ctx), event.ErrCompletionEvidence)
				require.Zero(t, adapter.plainReplies)
				for _, step := range order.snapshot() {
					require.NotEqual(t, "plain-reply", step)
					require.NotEqual(t, "end", step)
				}
			})
		})
	}
}

func TestIMExecuteQARequestQuickQAFinalizeFailureFallsBack(t *testing.T) {
	for _, mode := range []string{"full", "stream"} {
		t.Run(mode, func(t *testing.T) {
			service, adapter, _, _ := newFullOutputHarness("普通结果")
			adapter.finalizeErr = errors.New("update failed")
			ctx, cancel := context.WithCancel(context.Background())
			service.executeQARequest(&qaRequest{
				ctx: ctx, cancel: cancel,
				msg:     &IncomingMessage{Platform: PlatformFeishu, UserID: "user", Content: "问题"},
				session: &types.Session{ID: "quick-fallback"},
				adapter: adapter, channel: &IMChannel{OutputMode: mode}, userKey: "user",
			})
			require.Equal(t, 1, adapter.plainReplies)
			require.Equal(t, "普通结果", adapter.plainContent)
		})
	}
}

func TestIMQuickQABareDisplayReferencesKeepPlainFallback(t *testing.T) {
	for _, mode := range []string{"full", "stream"} {
		t.Run(mode, func(t *testing.T) {
			service, adapter, _, order := newFullOutputHarness("")
			adapter.finalizeErr = errors.New("update failed")
			bare := &types.SearchResult{ID: "one", KnowledgeID: "used", KnowledgeBaseID: "kb"}
			service.sessionService = &exitSessionService{run: func(ctx context.Context, bus *event.EventBus) error {
				if err := bus.EmitAndWait(ctx, event.Event{
					Type: event.EventAgentReferences,
					Data: event.AgentReferencesData{References: []*types.SearchResult{bare}},
				}); err != nil {
					return err
				}
				return bus.Emit(ctx, event.Event{
					Type: event.EventAgentFinalAnswer,
					Data: event.AgentFinalAnswerData{Content: "普通来源结果", Done: true},
				})
			}}
			ctx, cancel := context.WithCancel(context.Background())
			service.executeQARequest(&qaRequest{
				ctx: ctx, cancel: cancel,
				msg:     &IncomingMessage{Platform: PlatformFeishu, UserID: "user", Content: "问题"},
				session: &types.Session{ID: "bare-display-fallback"},
				adapter: adapter, channel: &IMChannel{OutputMode: mode, TenantID: 1, KnowledgeBaseID: "kb"},
				userKey: "user",
			})
			require.Equal(t, 1, adapter.plainReplies)
			require.Equal(t, "普通来源结果", adapter.plainContent)
			require.Contains(t, order.snapshot(), "plain-reply")
		})
	}
}

func TestIMQuickQAVerifiableEvidenceFinalizeDoesNotFallback(t *testing.T) {
	fixture := newSourceEvidenceFixture(t)
	for _, mode := range []string{"full", "stream"} {
		t.Run(mode, func(t *testing.T) {
			service, adapter, _, order := newFullOutputHarness("")
			service.db = fixture.db
			adapter.finalizeErr = errors.New("timed out after request write")
			service.sessionService = &exitSessionService{run: func(ctx context.Context, bus *event.EventBus) error {
				if err := bus.EmitAndWait(ctx, event.Event{
					Type: event.EventAgentReferences,
					Data: event.AgentReferencesData{References: []*types.SearchResult{fixture.chunkRef}},
				}); err != nil {
					return err
				}
				return bus.Emit(ctx, event.Event{
					Type: event.EventAgentFinalAnswer,
					Data: event.AgentFinalAnswerData{Content: "受保护证据结果", Done: true},
				})
			}}
			ctx, cancel := context.WithCancel(context.Background())
			service.executeQARequest(&qaRequest{
				ctx: ctx, cancel: cancel,
				msg:     &IncomingMessage{Platform: PlatformFeishu, UserID: "user", Content: "问题"},
				session: &types.Session{ID: "evidence-finalize-closed"},
				adapter: adapter, channel: &IMChannel{OutputMode: mode, TenantID: 1, KnowledgeBaseID: "kb"},
				userKey: "user",
			})
			require.Zero(t, adapter.plainReplies)
			for _, step := range order.snapshot() {
				require.NotEqual(t, "plain-reply", step)
				require.NotEqual(t, "end", step)
			}
		})
	}
}

func TestIMExecuteQARequestAgentFinalizeFailureFailsClosedBeforeBind(t *testing.T) {
	service, adapter, _, order := newFullOutputHarness("")
	adapter.finalizeErr = errors.New("timed out after request write")
	service.sessionService = &exitSessionService{
		run: func(ctx context.Context, bus *event.EventBus) error {
			if err := bus.Emit(ctx, event.Event{
				Type: event.EventAgentFinalAnswer,
				Data: event.AgentFinalAnswerData{Content: "未确认", Done: true},
			}); err != nil {
				return err
			}
			return bus.EmitAndWait(ctx, event.Event{
				Type: event.EventAgentComplete,
				Data: event.AgentCompleteData{FinalAnswer: "未确认"},
			})
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	agent := &types.CustomAgent{Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning}}
	service.executeQARequest(&qaRequest{
		ctx: ctx, cancel: cancel, agent: agent,
		msg:     &IncomingMessage{Platform: PlatformFeishu, UserID: "user", Content: "问题"},
		session: &types.Session{ID: "agent-pending"}, adapter: adapter,
		channel: &IMChannel{OutputMode: "full"}, userKey: "user",
	})
	require.Zero(t, adapter.plainReplies)
	for _, step := range order.snapshot() {
		require.NotEqual(t, "end", step)
		require.NotEqual(t, "plain-reply", step)
	}
}

func TestIMCompletionEvidenceRevokedAfterPersistenceWithholdsAnswer(t *testing.T) {
	var checks atomic.Int32
	service, adapter, _, _ := newFullOutputHarness("")
	service.sessionService = &exitSessionService{
		run: completionEvidenceRun("must-not-survive", func(context.Context) error {
			if checks.Add(1) > 5 {
				return errors.New("revoked after persistence")
			}
			return nil
		}),
	}
	err := service.handleMessageFullOutput(
		event.WithCompletionEvidence(t.Context()),
		&IncomingMessage{Platform: PlatformFeishu, UserID: "user", Content: "question"},
		&types.Session{ID: "late-revocation"},
		&types.CustomAgent{Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning}},
		nil, nil, nil, adapter, adapter, "user", nil,
	)
	require.ErrorIs(t, err, ErrScopeDenied)
	require.GreaterOrEqual(t, checks.Load(), int32(6))
	require.Empty(t, adapter.finalContent)
	require.Zero(t, adapter.plainReplies)
	stored := service.messageService.(*fullOutputMessageService).latestUpdate()
	require.NotNil(t, stored)
	require.False(t, stored.IsCompleted)
	require.NotContains(t, stored.Content, "must-not-survive")
	require.Empty(t, stored.Artifacts)
	require.Empty(t, stored.KnowledgeReferences)
}

type completionUpdateMessages struct {
	*fullOutputMessageService
	revoked *atomic.Bool
}

func (m *completionUpdateMessages) UpdateMessage(ctx context.Context, msg *types.Message) error {
	m.revoked.Store(true)
	return m.fullOutputMessageService.UpdateMessage(ctx, msg)
}

func TestIMStreamRechecksEvidenceAfterMessageUpdate(t *testing.T) {
	var revoked atomic.Bool
	service, adapter, _, _ := newFullOutputHarness("")
	service.messageService = &completionUpdateMessages{
		fullOutputMessageService: service.messageService.(*fullOutputMessageService),
		revoked:                  &revoked,
	}
	service.sessionService = &exitSessionService{
		run: completionEvidenceRun("private-stream-answer", func(context.Context) error {
			if revoked.Load() {
				return errors.New("revoked during message update")
			}
			return nil
		}),
	}
	err := service.handleMessageStream(
		event.WithCompletionEvidence(t.Context()),
		&IncomingMessage{Platform: PlatformFeishu, UserID: "user", Content: "question"},
		&types.Session{ID: "post-update-revocation"},
		nil, nil, nil, nil, adapter, adapter, "user", nil,
	)
	require.ErrorIs(t, err, ErrScopeDenied)
	stored := service.messageService.(*completionUpdateMessages).latestUpdate()
	require.NotNil(t, stored)
	require.False(t, stored.IsCompleted)
	require.True(t, stored.DerivedOutputWithheld())
	require.NotContains(t, stored.Content, "private-stream-answer")
	require.Empty(t, stored.Artifacts)
	require.Empty(t, stored.KnowledgeReferences)
}

func TestIMCompletionBoundaryWaitsForDelayedCompleteBeforeDelivery(t *testing.T) {
	for _, mode := range []string{"stream", "full"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var revoked atomic.Bool
				doneEmitted := make(chan struct{})
				releaseComplete := make(chan struct{})
				var releaseOnce sync.Once
				release := func() { releaseOnce.Do(func() { close(releaseComplete) }) }
				defer release()

				service, adapter, _, _ := newFullOutputHarness("")
				service.sessionService = &exitSessionService{
					run: func(ctx context.Context, bus *event.EventBus) error {
						if err := bus.Emit(ctx, event.Event{
							Type: event.EventAgentFinalAnswer,
							Data: event.AgentFinalAnswerData{Content: "private-delayed-answer", Done: true},
						}); err != nil {
							return err
						}
						close(doneEmitted)
						select {
						case <-releaseComplete:
						case <-ctx.Done():
							return ctx.Err()
						}
						return bus.EmitAndWait(ctx, event.Event{
							Type: event.EventAgentComplete,
							Data: event.AgentCompleteData{
								FinalAnswer:      "private-delayed-answer",
								RequiresEvidence: true,
								RecheckEvidence: func(context.Context) error {
									if revoked.Load() {
										return errors.New("revoked before complete")
									}
									return nil
								},
							},
						})
					},
				}

				ctx := event.WithCompletionEvidence(context.Background())
				msg := &IncomingMessage{Platform: PlatformFeishu, UserID: "user", Content: "question"}
				session := &types.Session{ID: "delayed-complete-" + mode}
				result := make(chan error, 1)
				go func() {
					if mode == "full" {
						result <- service.handleMessageFullOutput(
							ctx, msg, session, nil, nil, nil, nil, adapter, adapter, "user", nil,
						)
						return
					}
					result <- service.handleMessageStream(
						ctx, msg, session, nil, nil, nil, nil, adapter, adapter, "user", nil,
					)
				}()

				<-doneEmitted
				synctest.Wait()
				require.Nil(t, service.messageService.(*fullOutputMessageService).latestUpdate())
				require.Empty(t, adapter.finalContent)
				require.Zero(t, adapter.plainReplies)

				revoked.Store(true)
				release()
				select {
				case err := <-result:
					require.ErrorIs(t, err, ErrScopeDenied)
				case <-time.After(time.Second):
					t.Fatal("completion boundary did not return after delayed Complete")
				}
				require.Empty(t, adapter.finalContent)
				require.Zero(t, adapter.plainReplies)
				stored := service.messageService.(*fullOutputMessageService).latestUpdate()
				require.NotNil(t, stored)
				require.True(t, stored.DerivedOutputWithheld())
				require.False(t, stored.IsCompleted)
				require.NotContains(t, stored.Content, "private-delayed-answer")
				require.Empty(t, stored.Artifacts)
				require.Empty(t, stored.KnowledgeReferences)
			})
		})
	}
}

func TestIMQuickQAReferencesDoNotWaitForAgentComplete(t *testing.T) {
	for _, mode := range []string{"stream", "full"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				service, adapter, _, _ := newFullOutputHarness("")
				service.sessionService = &exitSessionService{
					run: func(ctx context.Context, bus *event.EventBus) error {
						if err := bus.Emit(ctx, event.Event{
							Type: event.EventAgentReferences,
							Data: event.AgentReferencesData{References: []*types.SearchResult{{
								ID: "chunk-1", KnowledgeID: "doc-1", KnowledgeBaseID: "kb-1", Content: "source",
							}}},
						}); err != nil {
							return err
						}
						return bus.Emit(ctx, event.Event{
							Type: event.EventAgentFinalAnswer,
							Data: event.AgentFinalAnswerData{Content: "referenced answer", Done: true},
						})
					},
				}

				ctx := context.Background()
				msg := &IncomingMessage{Platform: PlatformFeishu, UserID: "user", Content: "question"}
				session := &types.Session{ID: "quick-references-" + mode}
				var err error
				if mode == "full" {
					err = service.handleMessageFullOutput(
						ctx, msg, session, nil, nil, nil, nil, adapter, adapter, "user", nil,
					)
				} else {
					err = service.handleMessageStream(
						ctx, msg, session, nil, nil, nil, nil, adapter, adapter, "user", nil,
					)
				}
				require.NoError(t, err)
				require.Equal(t, "referenced answer", adapter.finalContent)
				require.Zero(t, adapter.plainReplies)
			})
		})
	}
}

type endTimeoutAfterFinalAdapter struct {
	*fullOutputAdapter
}

func (a *endTimeoutAfterFinalAdapter) EndStream(context.Context, *IncomingMessage, string) error {
	return context.DeadlineExceeded
}

type recordingAssistantBinderAdapter struct {
	Adapter
	sessionID, assistantID string
}

func (a *recordingAssistantBinderAdapter) BindTurnAssistant(
	_ context.Context, _ *IncomingMessage, sessionID, assistantID string,
) error {
	a.sessionID, a.assistantID = sessionID, assistantID
	return nil
}

func TestIMRunQABindsAssistantBeforeCompletion(t *testing.T) {
	binder := &recordingAssistantBinderAdapter{}
	ctx := withTurnAssistantBinding(t.Context(), &octoExecutionBinding{
		adapter: binder, msg: IncomingMessage{MessageID: "native-message-1"},
	})
	service := &Service{
		sessionService: &exitSessionService{
			run: completionEvidenceRun("bound-answer", func(context.Context) error { return nil }),
		},
		messageService: &fullOutputMessageService{},
		streamManager:  &fullOutputStreamManager{},
	}
	answer, err := service.runQA(
		ctx, &types.Session{ID: "session-bound"}, "question",
		&types.CustomAgent{Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning}},
		nil, nil, nil, "user", nil,
	)
	require.NoError(t, err)
	require.Equal(t, "bound-answer", answer)
	require.Equal(t, "session-bound", binder.sessionID)
	require.Equal(t, "assistant-message", binder.assistantID)
}

func TestIMStreamEndTimeoutAfterFinalizeKeepsDeliveredHistory(t *testing.T) {
	service, inner, _, _ := newFullOutputHarness("survives-end-timeout")
	adapter := &endTimeoutAfterFinalAdapter{fullOutputAdapter: inner}
	err := service.handleMessageStream(
		t.Context(),
		&IncomingMessage{Platform: PlatformFeishu, UserID: "user", Content: "question"},
		&types.Session{ID: "end-timeout-after-finalize"},
		nil, nil, nil, nil, adapter, adapter, "user", nil,
	)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Equal(t, "survives-end-timeout", adapter.finalContent)
	stored := service.messageService.(*fullOutputMessageService).latestUpdate()
	require.NotNil(t, stored)
	require.True(t, stored.IsCompleted)
	require.False(t, stored.IsFallback)
	require.Equal(t, "survives-end-timeout", stored.Content)
}

func TestIMFullOutputEndTimeoutAfterFinalizeKeepsDeliveredHistory(t *testing.T) {
	service, inner, _, _ := newFullOutputHarness("survives-full-end-timeout")
	adapter := &endTimeoutAfterFinalAdapter{fullOutputAdapter: inner}
	err := service.handleMessageFullOutput(
		t.Context(),
		&IncomingMessage{Platform: PlatformFeishu, UserID: "user", Content: "question"},
		&types.Session{ID: "full-end-timeout-after-finalize"},
		nil, nil, nil, nil, adapter, adapter, "user", nil,
	)
	require.NoError(t, err)
	require.Equal(t, "survives-full-end-timeout", adapter.finalContent)
	stored := service.messageService.(*fullOutputMessageService).latestUpdate()
	require.NotNil(t, stored)
	require.True(t, stored.IsCompleted)
	require.False(t, stored.IsFallback)
	require.Equal(t, "survives-full-end-timeout", stored.Content)
}

func TestIMArtifactTurnRejectsRevokedCompletionEvidence(t *testing.T) {
	scope := &ExecutionScope{
		KnowledgeBaseIDs:  []string{"kb"},
		Revision:          "r1",
		AllowFileDelivery: true,
	}
	adapter := &scopeTestAdapter{scope: scope}
	ctx := event.WithCompletionEvidence(t.Context())
	event.BindCompletionEvidence(ctx, event.AgentCompleteData{
		RequiresEvidence: true,
		RecheckEvidence:  func(context.Context) error { return errors.New("revoked") },
	})
	turn := &imArtifactTurn{
		req: &qaRequest{
			adapter: adapter,
			channel: &IMChannel{Platform: "feishu"},
			msg:     &IncomingMessage{},
		},
		fingerprint: scopeFingerprint(scope),
	}
	require.ErrorIs(t, turn.authorize(ctx), ErrScopeDenied)
}
