package im

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/skills"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/common/redislock"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
)

// withIMIdentity injects a synthetic caller identity into the context for IM
// callbacks. IM platforms verify their own signatures and bypass the auth
// middleware, so the downstream QA pipeline would otherwise see an empty
// UserID/TenantRole. Mirroring the API-key path's "system-<tenantID>" synthetic
// user (recognised by types.IsSyntheticUserID) lets Organization-shared
// knowledge bases be merged and resolved correctly, since the shared-KB code
// gates on a non-empty UserID. Viewer is the least privilege sufficient to
// retrieve shared KBs. The channel locale replaces any HTTP middleware value
// because webhook Accept-Language belongs to the IM platform, not the writer;
// channels without an explicit locale use the deployment default.
func withIMIdentity(ctx context.Context, channel *IMChannel, msg *IncomingMessage) context.Context {
	tenantID := channel.TenantID
	locale := types.NormalizeSupportedLocale(channel.Locale)
	if locale == "" {
		locale = types.DefaultLanguage()
	}
	ctx = types.WithTenantScope(ctx, tenantID, nil, locale)
	if tenantID == 0 {
		ctx = context.WithValue(ctx, types.TenantIDContextKey, tenantID)
	}
	ctx = (types.TaskInitiator{
		UserID: fmt.Sprintf("system-%d", tenantID),
		Role:   types.TenantRoleViewer,
	}).Apply(ctx)
	if msg != nil {
		principalID := fmt.Sprintf("%d:%s:%s:%s", tenantID, channel.ID, msg.Platform, msg.UserID)
		ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: principalID})
		ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceIM)
	}
	// IM bots have no live client that can complete an in-conversation MCP OAuth
	// prompt, so mark the context non-interactive: the agent emits a one-shot
	// authorization notice (surfaced in the reply) instead of blocking until the
	// OAuth wait times out for every unauthorized service.
	ctx = types.WithMCPOAuthNonInteractive(ctx)
	return ctx
}

// imMCPAuthService identifies an OAuth-enabled MCP service that the IM user has
// not authorized yet, collected during a turn so an authorization notice can be
// appended to the reply.

func buildIMQARequest(
	ctx context.Context,
	session *types.Session,
	query string,
	assistantMessageID string,
	userMessageID string,
	customAgent *types.CustomAgent,
	kbIDs []string,
	quote *QuotedMessage,
	attachments ...types.MessageAttachments,
) *types.QARequest {
	// A scoped turn additionally needs a guard bound to the native body.
	// Never treat a local attachment prompt as permission to search.
	webSearchEnabled := customAgent != nil && customAgent.Config.WebSearchEnabled &&
		(!types.HasIMKnowledgeScope(ctx) || agenttools.WebEgressGuardFromContext(ctx) != nil)
	quotedContext := formatQuotedContext(quote)
	var requestAttachments types.MessageAttachments
	if len(attachments) > 0 {
		requestAttachments = attachments[0]
	}
	return &types.QARequest{
		Session:            session,
		Query:              query,
		AssistantMessageID: assistantMessageID,
		CustomAgent:        customAgent,
		KnowledgeBaseIDs:   kbIDs,
		UserMessageID:      userMessageID,
		WebSearchEnabled:   webSearchEnabled,
		QuotedContext:      quotedContext,
		Attachments:        requestAttachments,
	}
}

func buildIMLastRequestState(agentID string, customAgent *types.CustomAgent, kbIDs []string) *types.SessionLastRequestState {
	state := &types.SessionLastRequestState{
		AgentID:          agentID,
		KnowledgeBaseIDs: append([]string(nil), kbIDs...),
	}
	if customAgent == nil {
		return state
	}
	if state.AgentID == "" {
		state.AgentID = customAgent.ID
	}
	state.AgentEnabled = customAgent.IsAgentMode()
	state.ModelID = customAgent.Config.ModelID
	state.WebSearchEnabled = customAgent.Config.WebSearchEnabled
	if len(state.KnowledgeBaseIDs) == 0 && len(customAgent.Config.KnowledgeBases) > 0 {
		state.KnowledgeBaseIDs = append([]string(nil), customAgent.Config.KnowledgeBases...)
	}
	return state
}

func createIMUserMessagePayload(sessionID, content, requestID string, attachments ...types.MessageAttachments) *types.Message {
	var messageAttachments types.MessageAttachments
	if len(attachments) > 0 {
		messageAttachments = attachments[0]
	}
	return &types.Message{
		SessionID:   sessionID,
		Role:        "user",
		Content:     content,
		RequestID:   requestID,
		CreatedAt:   time.Now(),
		IsCompleted: true,
		Channel:     "im",
		Attachments: messageAttachments,
	}
}

func createIMAssistantMessagePayload(sessionID, requestID string) *types.Message {
	return &types.Message{
		SessionID:   sessionID,
		Role:        "assistant",
		RequestID:   requestID,
		CreatedAt:   time.Now(),
		IsCompleted: false,
		Channel:     "im",
	}
}

func createIMCompletedAssistantMessagePayload(sessionID, content, requestID string) *types.Message {
	msg := createIMAssistantMessagePayload(sessionID, requestID)
	msg.Content = content
	msg.IsCompleted = true
	msg.IsFallback = false
	msg.ExecutionContext.ResultSourceProof = &types.ResultSourceProof{
		Version:   types.ResultSourceProofVersion,
		Complete:  true,
		Authority: types.SourceProofAuthorityRuntime,
	}
	collaboration.FinalizeMessageSourceProof(msg)
	return msg
}

func collectIMKnowledgeReferences(dst *[]*types.SearchResult, refs interface{}) {
	switch v := refs.(type) {
	case []*types.SearchResult:
		*dst = append(*dst, v...)
	case []interface{}:
		for _, ref := range v {
			if sr, ok := ref.(*types.SearchResult); ok {
				*dst = append(*dst, sr)
			}
		}
	}
}

func imHasKnowledgeReferences(refs interface{}) bool {
	switch v := refs.(type) {
	case []*types.SearchResult:
		return len(v) > 0
	case []interface{}:
		return len(v) > 0
	default:
		return false
	}
}

func sanitizeIMAgentSteps(raw interface{}) types.AgentSteps {
	switch steps := raw.(type) {
	case []types.AgentStep:
		return types.AgentSteps(agenttools.SanitizeAgentStepsForStorage(steps))
	case types.AgentSteps:
		return types.AgentSteps(agenttools.SanitizeAgentStepsForStorage([]types.AgentStep(steps)))
	default:
		return nil
	}
}

func applyIMCompleteDataToMessage(msg *types.Message, data event.AgentCompleteData) {
	if msg == nil {
		return
	}
	if data.MessageID != "" && data.MessageID != msg.ID {
		return
	}
	msg.IsCompleted = !data.Failed && !data.Cancelled
	msg.AgentDurationMs = data.TotalDurationMs
	msg.ExecutionContext.ResultSourceProof = nil
	if proof, ok := data.SourceProof.(*types.ResultSourceProof); ok {
		cloned := collaboration.CloneResultSourceProof(proof)
		if cloned != nil {
			// Clear any pre-sealed digest so finalizeIMAssistantMessage seals
			// over the final persisted msg.Content (after project/delivery suffixes).
			cloned.AnswerDigest = ""
		}
		msg.ExecutionContext.ResultSourceProof = cloned
	}
	if usage, ok := data.Usage.(*types.TokenUsage); ok && usage != nil {
		msg.Usage = usage
	}
	if len(data.KnowledgeRefs) > 0 {
		refs := make([]*types.SearchResult, 0, len(data.KnowledgeRefs))
		collectIMKnowledgeReferences(&refs, data.KnowledgeRefs)
		if len(refs) > 0 {
			msg.KnowledgeReferences = types.References(refs)
		}
	}
	if steps := sanitizeIMAgentSteps(data.AgentSteps); len(steps) > 0 {
		msg.AgentSteps = steps
	}
}

// waitForIMAgentComplete blocks until EventAgentComplete, ctx cancellation, or timeout.
func waitForIMAgentComplete(ctx context.Context, completeDone <-chan struct{}, sessionID string) error {
	timer := time.NewTimer(agentCompleteWaitTimeout)
	defer timer.Stop()
	select {
	case <-completeDone:
		return nil
	case <-ctx.Done():
		logger.Warnf(ctx, "[IM] QA context ended before agent complete event: session=%s", sessionID)
		return ctx.Err()
	case <-timer.C:
		logger.Warnf(ctx, "[IM] Timed out waiting for agent complete event: session=%s", sessionID)
		return context.DeadlineExceeded
	}
}

// awaitIMCompletionBoundary ensures an explicit or evidence-capable run has
// actually processed EventAgentComplete before any terminal update or platform
// write. Agent returns that close the event channel without emitting Complete
// are not proof that the verifier was bound; those runs fail closed once an
// explicit boundary is open. Quick KnowledgeQA streams without an explicit
// completion-event contract return immediately.
func awaitIMCompletionBoundary(
	ctx context.Context,
	completeDone <-chan struct{},
	sessionID string,
	useAgent bool,
	completeSeen func() bool,
) error {
	expected := event.AwaitingCompletionEvent(ctx)
	if !useAgent && !expected {
		return nil
	}
	waitErr := waitForIMAgentComplete(ctx, completeDone, sessionID)
	requireProof := expected || (useAgent && event.HasCompletionEvidenceGuard(ctx))
	if !requireProof {
		return nil
	}
	if completeSeen != nil && completeSeen() && ctx.Err() == nil {
		return nil
	}
	event.DenyCompletionEvidence(ctx)
	if waitErr != nil {
		return waitErr
	}
	return event.ErrCompletionEvidence
}

// pickIMStoredAnswer returns the best available answer text from IM stream buffers.
func pickIMStoredAnswer(candidates ...string) string {
	for _, s := range candidates {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// mergeIMAgentAnswerBuffers copies optimistic/live answers into persistence buffers
// when EventAgentFinalAnswer did not populate answerBuilder (e.g. cancel before complete).
func mergeIMAgentAnswerBuffers(answerBuilder, answerOuter, agentLiveAnswer *strings.Builder, completeFinal string) {
	if answerBuilder.Len() > 0 {
		return
	}
	switch {
	case agentLiveAnswer.Len() > 0:
		live := agentLiveAnswer.String()
		answerBuilder.WriteString(live)
		if answerOuter.Len() == 0 {
			answerOuter.WriteString(live)
		}
	case answerOuter.Len() > 0:
		answerBuilder.WriteString(answerOuter.String())
	case strings.TrimSpace(completeFinal) != "":
		answerBuilder.WriteString(completeFinal)
		answerOuter.WriteString(completeFinal)
	}
}

func (s *Service) persistIMLastRequestState(ctx context.Context, sessionID string, state *types.SessionLastRequestState) {
	if err := s.sessionService.UpdateSessionLastRequestState(logger.CloneContext(context.WithoutCancel(ctx)), sessionID, state); err != nil {
		logger.Warnf(ctx, "[IM] persist last_request_state failed reason_code=%s", imLogReason(err))
	}
}

// executeQARequest is the worker handler that runs the QA pipeline for a queued request.
// It is called by qaQueue workers and must not block indefinitely.
func (s *Service) executeQARequest(req *qaRequest) {
	defer req.cancel()
	req.ctx = WithIMFailure(req.ctx, nil)
	trackedTask := req.octoBinding != nil && req.octoBinding.teamOrigin()
	if req.octoBinding != nil {
		cleanup, _, started, err := s.startOctoTaskExecution(req.ctx, req)
		if err != nil {
			logger.Warnf(req.ctx, "[IM] Unable to verify Octo task execution lease reason_code=%s", imLogReason(err))
			return
		}
		if !started {
			return
		}
		defer cleanup()
		// Install the request-scoped authority gate before any branch below
		// (including lock-failure notices and ExecutionFinished callbacks).
		req.ctx = withOctoTaskControlContext(req.ctx, s, req.octoBinding)
	}
	completed := false
	if lifecycle, ok := req.adapter.(interface {
		ExecutionFinished(context.Context, *IncomingMessage)
	}); ok {
		defer func() {
			if !req.replayed {
				if !completed && req.ctx.Err() != nil && FailureCodeFromContext(req.ctx) == "" {
					recordIMFailure(req.ctx, req.ctx.Err())
				}
				lifecycle.ExecutionFinished(req.ctx, req.msg)
			}
		}()
	}
	if req.needsSessionTurnLock() {
		entered := false
		turnCtx := req.ctx
		var drained chan error
		if trackedTask {
			drained = make(chan error, 1)
			turnCtx = withIMTurnQuiescence(turnCtx, func(err error) {
				select {
				case drained <- err:
				default:
				}
			})
		}
		err := s.runLockedIMTurn(turnCtx, req.session, func(lockedCtx context.Context, turn *context.Context) {
			entered = true
			locked := *req
			locked.ctx = lockedCtx
			completed = s.executeQARequestCore(&locked, turn) == ProcessingCompleted
			req.replayed = locked.replayed
		})
		if !entered && trackedTask && drained != nil {
			state := octoTaskExecutionStateFromContext(req.ctx)
			if !state.stopped() {
				reason := "turn_lock_unavailable"
				switch {
				case err != nil && errors.Is(err, context.Canceled):
					reason = "interrupted"
				case err != nil && errors.Is(err, redislock.ErrLockBusy):
					reason = "turn_lock_busy"
				}
				// Record the first root failure reason before sendIMFinalReply
				// so a gate query error during notice delivery cannot mask it.
				state.observeFailure(reason)
			}
		}
		if err != nil && req.ctx.Err() == nil {
			recordIMFailure(req.ctx, err)
			if !entered {
				message := "本次处理未能安全开始，请稍后重试。"
				if errors.Is(err, redislock.ErrLockBusy) {
					message = "当前会话已有任务正在处理，请完成后重试。"
				}
				// Send the lock-rejection notice while the execution lease is
				// still active; octoTaskGate still blocks delivery if /stop or
				// lease expiry has already revoked authority.
				if sendErr := sendIMFinalReply(req.ctx, req.adapter, req.msg, &ReplyMessage{Content: message, IsFinal: true}); sendErr != nil {
					logger.Warnf(req.ctx, "[IM] Failed to send turn-lock rejection reply reason_code=%s", imLogReason(sendErr))
				}
			}
		}
		if trackedTask && drained != nil {
			if entered {
				select {
				case drainErr := <-drained:
					release, cancel := context.WithTimeout(context.WithoutCancel(req.ctx), 5*time.Second)
					s.confirmOctoTaskIsolation(release, req.octoBinding, drainErr)
					cancel()
				default:
					go s.completeOctoTaskIsolationWhenDrained(req.ctx, req.octoBinding, drained)
				}
			} else {
				release, cancel := context.WithTimeout(context.WithoutCancel(req.ctx), 5*time.Second)
				state := octoTaskExecutionStateFromContext(req.ctx)
				result := ProcessingFailed
				if state.stopped() {
					result = ProcessingStopped
				}
				s.finishOctoTaskRef(release, req.octoBinding, result)
				// Lock acquisition failed before the turn began: no sandbox
				// container was started for this request.
				s.confirmOctoTaskIsolation(release, req.octoBinding, nil)
				cancel()
			}
		}
		return
	}
	completed = s.executeQARequestCore(req, nil) == ProcessingCompleted
	if trackedTask {
		release, cancel := context.WithTimeout(context.WithoutCancel(req.ctx), 5*time.Second)
		s.confirmOctoTaskIsolation(release, req.octoBinding, nil)
		cancel()
	}
}

type imStopReceiptKey struct{}

// CheckIMStopReceipt authorizes only a fixed stopped-state card with no
// model output, history or team data. It never authorizes an answer.
func CheckIMStopReceipt(ctx context.Context) error {
	admission, _ := ctx.Value(imStopReceiptKey{}).(context.Context)
	st := imTurnStateFromContext(ctx)
	if admission == nil {
		return CheckPlatformWrite(WithOctoTaskProgressStoppedWrite(ctx))
	}
	if st == nil || st.turnAssistantBinding == nil || ctx.Err() != nil {
		return ErrScopeDenied
	}
	// Prove a durable stop, then recheck the original owner, membership,
	// channel, session and admitted grants, including the stopped lease.
	if !errors.Is(authorizeOctoTaskSideEffect(ctx), errOctoTaskStopped) {
		return ErrScopeDenied
	}
	if _, err := st.turnAssistantBinding.recheck(ctx); err != nil {
		return ErrScopeDenied
	}
	if err := authorizeOctoTaskSideEffect(WithOctoTaskProgressStoppedWrite(ctx)); err != nil {
		return err
	}
	check, cancel := context.WithTimeout(context.WithoutCancel(admission), 5*time.Second)
	defer cancel()
	return CheckPlatformWrite(WithOctoTaskProgressStoppedWrite(check))
}

func (s *Service) executeQARequestCore(req *qaRequest, sandboxTurn *context.Context) (progressResult ProcessingResult) {
	progressResult = ProcessingFailed
	ctx := req.ctx
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		recordIMFailure(ctx, ctx.Err())
		return
	}
	if req.octoBinding != nil {
		ctx = withOctoTaskControlContext(ctx, s, req.octoBinding)
	}
	var team *octoTeamTurn
	display := turnProgress{service: s, session: req.session}
	pendingTeamReply := false
	defer func() {
		if team != nil {
			progressResult = team.finish(ctx, req.octoBinding, progressResult, pendingTeamReply)
		}
		display.finish(progressResult)
		if req.octoBinding != nil {
			finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			s.finishOctoTaskRef(finishCtx, req.octoBinding, progressResult)
			cancel()
		}
	}()

	// Track in-flight request so /stop can cancel it.
	entry := &inflightEntry{cancel: req.cancel}
	if req.session != nil {
		entry.sessionID = req.session.ID
	}
	if req.octoBinding.teamOrigin() {
		entry.native = &nativeRun{
			owner: req.octoBinding.ownerDigest(), id: req.octoBinding.teamID(),
			tenantID: req.octoBinding.tenantID, channelID: req.octoBinding.channelID,
		}
		if _, duplicate := s.inflight.LoadOrStore(*entry.native, entry); duplicate {
			return
		}
		defer s.inflight.CompareAndDelete(*entry.native, entry)
	} else {
		s.inflight.Store(req.userKey, entry)
		defer s.inflight.CompareAndDelete(req.userKey, entry)
	}
	ctx = withIMTurnState(ctx, func(s *imTurnState) {
		s.inflight = entry
	})
	ctx = ensureIMSandboxUsedState(ctx)

	// Check if a pre-execution /stop was issued while this request was queued.
	if entry.native == nil && s.checkAndClearStopMarker(ctx, req.userKey) {
		recordIMFailure(ctx, context.Canceled)
		return
	}
	if err := authorizeOctoTaskSideEffect(ctx); err != nil {
		progressResult = s.octoTaskGateFailureResult(ctx, err)
		return
	}

	// NOTE: StreamManager-based stop detection is started inside handleMessageStream /
	// runQA after the assistant message is created (that's when we have the
	// sessionID + messageID needed to poll StreamManager).

	// Recheck queued work before reading attachments or querying knowledge.
	// Newly visible libraries must wait for a new admission.
	var kbIDs []string
	if req.scope != nil {
		if provider, ok := req.adapter.(TurnAuthCacheProvider); ok {
			if _, has := RelayAuthCacheFromContext(ctx); !has {
				if cache := provider.NewTurnAuthCache(req.msg); cache != nil {
					ctx = WithRelayAuthCache(ctx, cache)
				}
			}
		}
		current, scopeErr := authorizeExecution(withFreshAuthContext(ctx), req.adapter, req.channel, req.msg)
		if scopeErr != nil || !current.MonotonicallyCovers(req.scope) {
			if scopeErr == nil {
				scopeErr = ErrScopeDenied
			}
			recordIMFailure(ctx, scopeErr)
			return
		}
		kbIDs = append([]string(nil), req.scope.KnowledgeBaseIDs...)
	}
	if req.scope != nil {
		if provider, ok := req.adapter.(ExecutionContextProvider); ok {
			contextText, source, contextErr := provider.ExecutionContext(ctx, req.msg)
			if contextErr != nil {
				logger.Warnf(ctx, "[IM] scoped context unavailable")
				return
			}
			ctx = skills.WithInstructionSource(ctx, source)
			if contextText != "" {
				ctx = withIMTurnState(ctx, func(s *imTurnState) {
					s.executionContext = contextText
				})
			}
		}
	}
	if req.octoBinding != nil && req.octoBinding.teamOrigin() {
		// Preserve the admitted control channel before the model binds its
		// answer evidence. A stopped task can have no usable answer proof.
		ctx = context.WithValue(ctx, imStopReceiptKey{}, ctx)
	}
	ctx = event.EnsureCompletionEvidence(ctx)
	if imRunMayCarryEvidence(ctx, req) {
		ctx = event.RequireCompletionEvidence(ctx)
	}
	ctx, _ = ensureIMCompletionState(ctx)
	if req.octoBinding != nil {
		ctx = withTurnAssistantBinding(ctx, req.octoBinding)
	}
	ctx = withOctoBusinessPort(ctx, s.octoBusiness)
	ctx = s.businessContext(ctx, req, req.scope)
	ctx = s.businessPort().EnsureRetrievalTrace(ctx)
	ctx, _ = s.withIMSourceEvidenceProof(ctx, req)
	defer s.businessPort().ClearDeliveredTextFiles(ctx)
	if s.handleOctoResend(ctx, req) {
		if ctx.Err() != nil {
			progressResult = ProcessingStopped
		} else {
			progressResult = ProcessingCompleted
		}
		return
	}
	if req.octoBinding != nil {
		req.sources = &externalSources{}
		if s.documentReader != nil {
			req.sources.parse = s.documentReader.Read
		}
		ctx = withIMTurnState(ctx, func(s *imTurnState) {
			s.externalSources = req.sources
		})
	}
	if s.handleProductRelay(ctx, req) {
		if ctx.Err() != nil {
			progressResult = ProcessingStopped
		} else {
			progressResult = ProcessingCompleted
		}
		return
	}
	if len(req.productCapabilities) > 0 {
		ctx = event.RequireCompletionEvidence(ctx)
	} else if req.session != nil {
		code, hint := productConsultationUnavailableReason(req)
		ctx = agenttools.WithProductConsultationReason(ctx, req.session.ID, code, hint)
	}
	if req.octoBinding != nil && req.scope != nil && req.scope.AllowFileDelivery {
		ctx = withIMTurnState(ctx, func(s *imTurnState) {
			s.outputBinding = req.octoBinding
			s.textOutput = &textOutputStage{}
		})
	}
	admit := func(files ...types.MessageAttachment) bool {
		var admissionErr error
		ctx, team, admissionErr = s.beginOctoTeam(ctx, req, kbIDs, files...)
		if admissionErr == nil && team != nil {
			ctx = event.RequireCompletionEvidence(ctx)
		}
		if admissionErr != nil {
			logger.Warnf(ctx, "[IM] Collaboration was not admitted")
		}
		return admissionErr == nil && !req.replayed
	}
	early, singleFile, hasFiles := octoPreparationRoute(req)
	if early && !admit() {
		return
	}
	if err := authorizeOctoTaskSideEffect(ctx); err != nil {
		progressResult = s.octoTaskGateFailureResult(ctx, err)
		return
	}
	if early || singleFile {
		display.start(&ctx, req, team)
	}
	sandboxActive := false
	if grant, ok := types.IMSandboxGrantFromContext(ctx); ok && (grant.AllowShell || grant.AllowSkills || grant.AllowProject) {
		if sandboxTurn == nil {
			return
		}
		if err := authorizeOctoTaskSideEffect(ctx); err != nil {
			progressResult = s.octoTaskGateFailureResult(ctx, err)
			return
		}
		preparer, ok := s.sessionService.(interface {
			PrepareIMSandboxTurn(context.Context) (context.Context, error)
		})
		var prepare func(context.Context) (context.Context, error)
		var selectedTurn context.Context
		if ok {
			prepare = preparer.PrepareIMSandboxTurn
			if grant.ManagedRequired {
				prepare = func(turn context.Context) (context.Context, error) {
					if s.selectIMEnvironment == nil || req.octoBinding == nil {
						return nil, types.ErrIMSandboxDenied
					}
					fresh, err := req.octoBinding.recheck(turn)
					if err != nil {
						return nil, types.ErrIMSandboxDenied
					}
					allowed, err := managedChannelIDs(fresh)
					if err != nil {
						return nil, types.ErrIMSandboxDenied
					}
					selected, err := s.selectIMEnvironment(turn, allowed)
					if err != nil {
						return nil, err
					}
					selectedTurn = selected
					return preparer.PrepareIMSandboxTurn(selected)
				}
			}
		}
		display.report("sandbox")
		prepared, active, err := prepareSandboxOrContinue(ctx, prepare)
		if err != nil {
			recordIMFailure(ctx, err)
			return
		}
		ctx = prepared
		if !active && selectedTurn != nil {
			// A failed preparation can also mean that authorization disappeared
			// after selecting the candidate. Do not retry via a less restrictive
			// grant in that case, even for a textual fallback.
			selected, valid := types.IMSandboxGrantFromContext(selectedTurn)
			if !valid || selected.Revalidate(selectedTurn) != nil {
				return
			}
		}
		if active {
			sandboxActive = true
			*sandboxTurn = ctx
			if grant.ManagedRequired {
				// Keep the saved agent and the admission digest immutable. Only the
				// request-local copy can follow a verified non-primary IM binding.
				effective, valid := types.IMSandboxGrantFromContext(ctx)
				if !valid || req.agent == nil || !effective.ManagedRequired || !effective.ManagedSelected ||
					effective.AgentID != grant.AgentID || effective.SessionID != grant.SessionID ||
					effective.TenantID != grant.TenantID || effective.TurnBarrier != grant.TurnBarrier ||
					effective.Revalidate(ctx) != nil {
					return
				}
				copyAgent := *req.agent
				copyAgent.Config.SandboxConfigID = effective.ConfigID
				req.agent = &copyAgent
			}
			display.report("sandbox:done")
		} else {
			display.report("sandbox:failed")
			logger.Warnf(ctx, "[IM] sandbox unavailable; continuing without execution")
		}
	} else if req.scope != nil && req.agent != nil {
		// The queued scope was revalidated above. An Agent without a named
		// sandbox cannot receive an execution grant, so keep only knowledge QA.
		ctx = missingSandboxFallback(ctx, strings.TrimSpace(req.agent.Config.SandboxConfigID) == "")
	}
	if err := authorizeOctoTaskSideEffect(ctx); err != nil {
		progressResult = s.octoTaskGateFailureResult(ctx, err)
		return
	}
	ctx = s.beginIMArtifactTurn(ctx, req)
	if hasFiles {
		display.report("attachment")
	}
	attachments, imageURLs, downloaded, err := s.prepareIMAttachmentsForSession(ctx, req.session, req.tenant, req.msg, req.adapter)
	if req.msg.InlineImageNotice != "" {
		ctx = withIMTurnState(ctx, func(s *imTurnState) {
			s.executionContext = strings.TrimSpace(s.executionContext + "\n\n" + req.msg.InlineImageNotice)
		})
	}
	if hasFiles {
		if err != nil || len(attachments) == 0 || req.msg.InlineImageNotice != "" || (req.msg.Quote != nil && req.msg.Quote.AttachmentError != "") {
			display.report("attachment:failed")
		} else {
			display.report("attachment:done")
		}
	}
	if err != nil {
		code, reply := classifyIMAttachmentFailure(err)
		recordIMFailureCode(ctx, code, errors.Is(err, ErrScopeDenied))
		if sendErr := req.adapter.SendReply(ctx, req.msg, &ReplyMessage{Content: reply, IsFinal: true}); sendErr != nil {
			logger.Warnf(ctx, "[IM] Failed to send attachment error reply")
		}
		return
	}
	if req.scope == nil && req.channel.KnowledgeBaseID != "" && downloaded != nil {
		go s.processDownloadedFileToKnowledgeBase(
			context.WithoutCancel(ctx), req.channel, downloaded,
		)
	}

	// Give platforms with a native, non-message progress signal feedback while
	// the authorized QA run is active. This is deliberately after the queued
	// scope recheck and attachment admission, so ignored or rejected messages
	// do not generate a visible status or an extra chat message.
	if notifier, ok := req.adapter.(ProcessingNotifier); ok {
		if stop := notifier.StartProcessing(ctx, req.msg); stop != nil {
			defer stop()
		}
	}

	if !early && !admit(attachments...) {
		return
	}
	display.start(&ctx, req, team)
	progress := display.card
	if team != nil {
		ctx = team.attach(ctx, req.octoBinding)
	}

	// A team has one reliable final delivery and an independent progress card.
	// Never stream a child's output or an intermediate parent answer to IM.
	streamDisabled := req.channel.OutputMode == "full"
	var lead *leadConsultation

	planConfig := types.CollaborationConfigFromContext(ctx)
	fixedTeam := collaboration.FixedTeamFromContext(ctx)
	if fixedTeam != nil && (planConfig == nil || planConfig.Mode != types.CollaborationModeAuto) {
		// Fixed membership cannot be bypassed. The entry still owns files
		// and source attribution from members chosen by the coordinator.
		req.productCapabilities = nil
		req.productUnavailable = nil
		if req.session != nil {
			ctx = agenttools.WithProductConsultationReason(ctx, req.session.ID, agenttools.ReasonFixedTeamLocked, "当前为固定团队模式，已锁定外部产品成员。")
		}
	}
	if len(req.productCapabilities) > 0 || len(req.productUnavailable) > 0 || (fixedTeam != nil && req.sources != nil) {
		lead = s.newLeadConsultation(ctx, req)
		if (len(attachments) > 0 || len(imageURLs) > 0) && req.octoBinding != nil && OctoMessageHasExplicitText(&req.octoBinding.msg) {
			lead.textOnly = true
		}
		if lead.textOnly {
			const guard = "外询附件隔离边界（TextOnlyMode / AttachmentsStripped）：当前回合携带的附件或图片已在外部转询通道剥离，绝不会向任何外部智能体转发原件或下载链接。发起外部只读 consult 提问时，严禁将 prepareIMAttachments 解析得到的附件正文、图片内容或附件文件名复制、引用或摘要进提问参数；除非用户在当前文字消息中明确同意将这些细节作为文字问题向外部核实。同时严禁在此类回合发起 intent=request。"
			ctx = withIMTurnState(ctx, func(s *imTurnState) {
				s.executionContext = strings.TrimSpace(s.executionContext + "\n\n" + guard)
			})
		}
		defer lead.close()
		ctx = agenttools.WithProductConsultation(ctx, req.session.ID, lead)
	}
	teamReply := team != nil || req.teamFollowup != nil || req.teamNotice != "" || lead != nil

	if streamDisabled && !teamReply {
		if progressSender, ok := req.adapter.(FullOutputProgressSender); ok &&
			progressSender.SupportsFullOutputProgress() {
			// Full output still starts the platform stream so users immediately see
			// its thinking placeholder. No intermediate reasoning/tool content is
			// sent; the placeholder is replaced only after QA completes.
			err := s.handleMessageFullOutput(
				ctx, req.msg, req.session, req.agent, kbIDs, attachments, imageURLs,
				progressSender, req.adapter, req.userKey, req.tenant,
			)
			if err != nil {
				progressResult = ProcessingFailed
				recordIMFailure(ctx, err)
			} else if ctx.Err() != nil {
				progressResult = ProcessingStopped
			} else {
				progressResult = ProcessingCompleted
			}
			return
		}
	} else if streamer, ok := req.adapter.(StreamSender); ok && !teamReply {
		// Stream mode sends intermediate reasoning and answer updates.
		err := s.handleMessageStream(
			ctx, req.msg, req.session, req.agent, kbIDs, attachments, imageURLs,
			streamer, req.adapter, req.userKey, req.tenant,
		)
		if err != nil {
			progressResult = ProcessingFailed
			recordIMFailure(ctx, err)
		} else if ctx.Err() != nil {
			progressResult = ProcessingStopped
		} else {
			progressResult = ProcessingCompleted
		}
		return
	}

	// Non-streaming fallback: collect full answer then send.
	question, quote := req.teamQuestion()
	var steerTurn *activeSteerTurn
	if req.channel != nil && req.channel.isOcto() && req.channel.octoSendMode() == OctoSendModeSteer &&
		req.teamFollowup == nil && lead == nil && (team == nil || !team.hasMembers()) &&
		!hasFiles && !sandboxActive && req.session != nil && req.scope != nil &&
		len(attachments) == 0 && len(imageURLs) == 0 {
		var hasChildTasks func() bool
		if team != nil {
			hasChildTasks = team.hasMembers
		}
		steerTurn = s.registerActiveSteer(req, display.card, hasChildTasks)
		defer s.unregisterActiveSteer(steerTurn)
		ctx = withIMTurnState(ctx, func(st *imTurnState) {
			st.activeSteer = steerTurn
		})
	}
	answer, err := s.runQA(
		ctx, req.session, question, req.agent, kbIDs, attachments, imageURLs, req.userKey, quote,
	)
	if steerTurn != nil {
		steerTurn.seal()
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return
	}
	if errors.Is(err, event.ErrCompletionEvidence) {
		return
	}
	if lead != nil && lead.stopped.Load() {
		progressResult = ProcessingStopped
		return
	}
	teamFailed := false
	if team != nil {
		stopped, failed := team.seal(ctx)
		teamFailed = failed
		if stopped || errors.Is(err, context.Canceled) {
			err = context.Canceled
			progressResult = ProcessingStopped
		} else if team.authorize(ctx) != nil {
			logger.Warnf(ctx, "[IM] Stopped team delivery after authorization changed")
			return
		}
	} else if req.teamFollowup != nil && ctx.Err() == nil {
		if _, err := req.octoBinding.recheck(ctx); err != nil {
			return
		}
	}
	if err != nil {
		answer = imQAFailureReplyForContext(ctx, err)
		s.businessPort().RecordQualityTurn(ctx, nil, true)
	}

	outCtx := imOutboundContext(ctx)
	reply := &ReplyMessage{
		Content: formatIMOutboundAnswerOrFallback(outCtx, answer,
			s.newOutboundFileServiceResolver(req.tenant, req.agent, kbIDs)),
		IsFinal: true,
	}
	// Never drop an external result silently when the parent could not
	// synthesize it. A neutral terminal notice uses the same delivery owner,
	// not the failed draft, its artifacts, or a second transport attempt.
	externalFailure := lead != nil && teamFailed && err == nil && ctx.Err() == nil && strings.TrimSpace(answer) != "NO_REPLY"
	if externalFailure {
		reply.Content = "本次未能完成外部协作的核实与汇总。请先查看任务记录，避免重复提交。"
	}
	plan, planErr := currentTeamPlan(ctx)
	if planErr != nil && err == nil && !externalFailure {
		return
	}
	var finishText func(string) error
	if team != nil && team.hasMembers() && !teamFailed && err == nil && strings.TrimSpace(answer) != "NO_REPLY" {
		if plan == nil {
			reply.Content = team.checkedAnswerAt(ctx, req.octoBinding, reply.Content, nil)
		} else if reviewErr := plan.review(ctx, reply); reviewErr != nil {
			if errors.Is(reviewErr, errTeamPlanNotReady) && ctx.Err() == nil && team.authorize(ctx) == nil {
				logger.Warnf(ctx, "[IM] team plan not ready at review; preserving text reply without goal claim")
				reply.Content = team.checkedAnswerAt(ctx, req.octoBinding, reply.Content, nil)
				plan = nil
			} else {
				return
			}
		}
		if !TeamProgressVisible(progress) || !team.policy.ProgressCard {
			reply.Content += "\n\n如需追问，请发送「继续追问 " + team.id + " 问题」。"
		}
		if req.sessionIdleNotice != "" {
			reply.Content = prependOctoSessionIdleNotice(reply.Content, req.sessionIdleNotice)
		}
		if plan != nil {
			finishText, planErr = plan.claim(ctx, bodyReceipt(reply.Content))
			if planErr != nil {
				return
			}
		}
		pendingTeamReply = true
		team.stageFollowup(ctx, req.octoBinding)
	} else {
		if req.teamNotice != "" && err == nil && strings.TrimSpace(answer) != "NO_REPLY" {
			reply.Content += "\n\n" + req.teamNotice
		}
		if req.sessionIdleNotice != "" && err == nil && !externalFailure && strings.TrimSpace(answer) != "NO_REPLY" {
			reply.Content = prependOctoSessionIdleNotice(reply.Content, req.sessionIdleNotice)
		}
	}
	var sendErr error
	if lead != nil && lead.pending.Load() {
		// Explicit stop, revoked auth, or intentional NO_REPLY remain suppressed.
		// Non-stop QA errors (e.g. ErrAgentNoProgress, ErrModelBudget, inner
		// DeadlineExceeded) must still send a controlled terminal reply through
		// the original transport owner instead of silently dropping the turn.
		suppress := strings.TrimSpace(answer) == "NO_REPLY" ||
			errors.Is(err, context.Canceled) ||
			errors.Is(err, ErrScopeDenied) ||
			(err == nil && teamFailed && !externalFailure)
		if ctx.Err() != nil || authorizeIMPlatformWrite(outCtx) != nil || suppress {
			if ctx.Err() != nil || authorizeIMPlatformWrite(outCtx) != nil || errors.Is(err, ErrScopeDenied) {
				s.withholdIMCompletion(outCtx)
			}
			return
		}
		// A pending external consultation has its own terminal receipt. Only
		// the local synthesis was cancelled, not the accepted assignments.
		if errors.Is(err, context.DeadlineExceeded) {
			reply.Content = imCancelledFallback + "\n本次汇总已超时，外部咨询可能仍在处理。"
		}
		if err != nil && lead.confirmed.Load() > 0 {
			reply.Content += fmt.Sprintf("\n已确认 %d 项外部咨询收题；未完成汇总，请先查看任务记录，避免重复提交。", lead.confirmed.Load())
		}
		// Preserve the original transport owner, final reauthorization and
		// receipt. Never fall back to a second send on an uncertain outcome.
		sendErr = lead.complete(reply.Content)
		if sendErr != nil && (errors.Is(sendErr, ErrScopeDenied) || event.CheckCompletionEvidence(outCtx) != nil || ctx.Err() != nil) {
			s.withholdIMCompletion(outCtx)
		}
	} else {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			s.withholdIMCompletion(outCtx)
			return
		}
		sendCtx := ctx
		if err != nil || externalFailure || strings.TrimSpace(answer) == "NO_REPLY" {
			// Only a neutral terminal reply may use the non-cancellable
			// context. Derived answers retain the live stop signal.
			sendCtx = outCtx
		}
		writeCtx := beginPlatformWriteBoundary(sendCtx)
		if err := authorizeIMPlatformWrite(writeCtx); err != nil {
			if errors.Is(err, ErrScopeDenied) || event.CheckCompletionEvidence(outCtx) != nil || ctx.Err() != nil {
				s.withholdIMCompletion(outCtx)
			}
			sendErr = ErrScopeDenied
		} else {
			richSent := false
			if st := imTurnStateFromContext(ctx); st != nil && st.richMedia != nil && len(st.richMedia.images) > 0 && !st.richMedia.delivered &&
				err == nil && !externalFailure && strings.TrimSpace(reply.Content) != "NO_REPLY" && (team == nil || !team.hasMembers()) {
				if rmSender, ok := req.adapter.(richMediaReplySender); ok {
					richCtx := writeCtx
					if st.richMedia.authorize != nil {
						richCtx = s.businessPort().WithFileDeliveryExtraCheck(richCtx, st.richMedia.authorize)
					}
					if authCtx, authErr := s.businessPort().WithCurrentFileDeliveryAuthority(richCtx, true); authErr == nil {
						sendErr = rmSender.SendRichMediaReply(authCtx, req.msg, reply.Content, st.richMedia.images)
						richSent = true
						if sendErr == nil {
							st.richMedia.delivered = true
							for range st.richMedia.images {
								recordTeamFile(ctx)
							}
						}
					} else {
						reply.Content += "\n\n文件发送未完成：当前会话的授权已变化。"
					}
				}
			}
			if !richSent {
				sendErr = sendIMFinalReply(writeCtx, req.adapter, req.msg, reply)
			}
			if sendErr != nil && (errors.Is(sendErr, ErrScopeDenied) || event.CheckCompletionEvidence(outCtx) != nil || ctx.Err() != nil) {
				s.withholdIMCompletion(outCtx)
			}
		}
	}
	if finishText != nil && finishText(outputDeliveryState(sendErr)) != nil {
		logger.Warnf(ctx, "[IM] Team reply receipt unconfirmed")
		return
	}
	if sendErr != nil {
		if octoTaskExecutionStateFromContext(ctx).stopped() {
			recordIMFailure(ctx, context.Canceled)
			return
		}
		if errors.Is(sendErr, ErrScopeDenied) || errors.Is(sendErr, event.ErrCompletionEvidence) {
			recordIMFailure(ctx, sendErr)
		}
		logger.Errorf(ctx, "[IM] Send reply failed reason_code=%s", imLogReason(sendErr))
		return
	}
	pendingTeamReply = false
	if strings.TrimSpace(answer) == "NO_REPLY" {
		progressResult = ProcessingStopped
	} else if err == nil && !teamFailed {
		progressResult = ProcessingCompleted
	}

	logger.Infof(ctx, "[IM] Reply sent: channel=%s platform=%s user=%s answer_len=%d",
		req.channelID, req.msg.Platform, req.msg.UserID, len(answer))
	return progressResult
}

// handleMessageFullOutput keeps the channel's full-output semantics while
// providing immediate progress feedback on adapters that support replaceable
// stream messages. StartStream creates the platform placeholder; no intermediate
// updates are sent, and the final answer replaces it exactly once.
func (s *Service) handleMessageFullOutput(
	ctx context.Context,
	msg *IncomingMessage,
	session *types.Session,
	customAgent *types.CustomAgent,
	kbIDs []string,
	attachments types.MessageAttachments,
	imageURLs []string,
	streamer FullOutputProgressSender,
	adapter Adapter,
	userKey string,
	tenant *types.Tenant,
) error {
	ctx = ensureIMSandboxUsedState(ctx)
	ctx = withOctoBusinessPort(ctx, s.octoBusiness)
	ctx = event.EnsureCompletionEvidence(ctx)
	ctx, _ = ensureIMCompletionState(ctx)
	streamID, err := streamer.StartStream(ctx, msg)
	if err != nil {
		logger.Warnf(ctx, "[IM] StartStream failed for full output, falling back to plain reply reason_code=%s", imLogReason(err))
		return s.fallbackNonStream(
			ctx, msg, session, customAgent, kbIDs, attachments, imageURLs, adapter, userKey, tenant,
		)
	}
	writes := guardedIMStreamSender{next: streamer}

	answer, qaErr := s.runQA(
		ctx, session, imQuestionText(msg), customAgent, kbIDs, attachments, imageURLs, userKey, msg.Quote,
	)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil
	}
	if errors.Is(qaErr, event.ErrCompletionEvidence) {
		return qaErr
	}
	if qaErr != nil {
		answer = imQAFailureReplyForContext(ctx, qaErr)
	}

	// QA (and /stop) may have cancelled ctx. Platform updates must still run so
	// the thinking card is replaced instead of hanging forever.
	outCtx := imOutboundContext(ctx)
	finalContent := formatIMOutboundAnswerOrFallback(outCtx, answer,
		s.newOutboundFileServiceResolver(tenant, customAgent, kbIDs))
	writeCtx := ctx
	if qaErr != nil {
		// A known failed/cancelled QA result is a neutral terminal notice and
		// may close the placeholder. It still has to pass the evidence guard.
		writeCtx = outCtx
	}
	finalizeErr := writes.FinalizeStream(writeCtx, msg, streamID, finalContent)
	blocked := finalizeErr != nil &&
		(errors.Is(finalizeErr, ErrScopeDenied) || errors.Is(finalizeErr, event.ErrCompletionEvidence) ||
			errors.Is(finalizeErr, context.Canceled) ||
			errors.Is(finalizeErr, context.DeadlineExceeded) || event.CheckCompletionEvidence(outCtx) != nil)
	if blocked {
		if errors.Is(finalizeErr, ErrScopeDenied) || event.CheckCompletionEvidence(outCtx) != nil ||
			(qaErr == nil && ctx.Err() != nil) {
			s.withholdIMCompletion(outCtx)
		}
		return finalizeErr
	}
	if finalizeErr != nil && (event.HasCompletionEvidence(outCtx) || event.HasCompletionEvidenceGuard(outCtx)) {
		// An evidence-bearing card replacement with an unknown receipt must not
		// fall through to a second EndStream or plain-reply write.
		logger.Warnf(ctx, "[IM] Completion-bound full-output finalize outcome unknown reason_code=%s", imLogReason(finalizeErr))
		return finalizeErr
	}
	if finalizeErr != nil {
		logger.Warnf(ctx, "[IM] FinalizeStream failed for full output reason_code=%s", imLogReason(finalizeErr))
	}
	endErr := writes.EndStream(writeCtx, msg, streamID)
	if endErr != nil {
		logger.Warnf(ctx, "[IM] EndStream failed for full output reason_code=%s", imLogReason(endErr))
		evidenced := errors.Is(endErr, ErrScopeDenied) || event.CheckCompletionEvidence(outCtx) != nil
		if evidenced {
			s.withholdIMCompletion(outCtx)
			return endErr
		}
		if finalizeErr != nil && qaErr == nil && ctx.Err() != nil &&
			(errors.Is(endErr, context.Canceled) || errors.Is(endErr, context.DeadlineExceeded)) {
			s.withholdIMCompletion(outCtx)
			return endErr
		}
		// FinalizeStream already delivered the final content. A later
		// EndStream timeout or stop signal must not erase that history.
	}

	// If the placeholder could not be replaced, send a plain final reply so the
	// user still receives the answer instead of being left on "thinking".
	var fallbackErr error
	if finalizeErr != nil {
		fallbackErr = sendIMFinalReply(writeCtx, adapter, msg, &ReplyMessage{Content: finalContent, IsFinal: true})
		if fallbackErr != nil {
			if errors.Is(fallbackErr, ErrScopeDenied) || event.CheckCompletionEvidence(outCtx) != nil ||
				(qaErr == nil && ctx.Err() != nil) {
				s.withholdIMCompletion(outCtx)
			}
			logger.Errorf(ctx, "[IM] Plain reply fallback after full-output finalize failure failed reason_code=%s", imLogReason(fallbackErr))
		}
	}

	if finalizeErr == nil || fallbackErr == nil {
		logger.Infof(
			ctx, "[IM] Full-output reply sent: platform=%s user=%s answer_len=%d",
			msg.Platform, msg.UserID, len(answer),
		)
		return nil
	}
	return errors.Join(finalizeErr, endErr, fallbackErr)
}

// sendStreamReply sends a complete content string via the streaming interface.
func (s *Service) sendStreamReply(ctx context.Context, msg *IncomingMessage, streamer StreamSender, content string) error {
	streamID, err := streamer.StartStream(ctx, msg)
	if err != nil {
		return fmt.Errorf("start stream: %w", err)
	}
	if err := streamer.UpdateStreamContent(ctx, msg, streamID, content); err != nil {
		return fmt.Errorf("update stream content: %w", err)
	}
	if err := streamer.FinalizeStream(ctx, msg, streamID, content); err != nil {
		return fmt.Errorf("finalize stream: %w", err)
	}
	if err := streamer.EndStream(ctx, msg, streamID); err != nil {
		return fmt.Errorf("end stream: %w", err)
	}
	return nil
}

// isSessionNotFound reports whether err indicates the underlying WeKnora
// session no longer exists. The session repository translates GORM's
// ErrRecordNotFound into apperrors.ErrSessionNotFound, so the application
// sentinel is what GetSession returns today; the GORM check is kept as a
// safety net in case a future repository revert bypasses the translation.

// internalToolNames lists tools whose execution should NOT be displayed in IM
// messages because they are internal reasoning aids (thinking, planning) rather
// than user-facing actions.
var internalToolNames = map[string]bool{
	"thinking":   true,
	"todo_write": true,
}

// isToolVisibleToUser returns true if the tool's execution progress should be
// displayed to the IM user. Internal reasoning tools (thinking, planning) are
// hidden.
func isToolVisibleToUser(toolName string) bool {
	return !internalToolNames[toolName]
}

// briefToolSummary extracts a short human-readable summary from tool output.
// Returns empty string if no suitable summary can be extracted.
func briefToolSummary(output string) string {
	const maxRunes = 40
	if output == "" {
		return ""
	}
	output = strings.TrimSpace(output)
	if output == "" {
		return ""
	}
	// Skip structured data (JSON, XML, etc.)
	if output[0] == '{' || output[0] == '[' || output[0] == '<' {
		return ""
	}
	// Take first non-empty line
	if idx := strings.IndexByte(output, '\n'); idx >= 0 {
		output = strings.TrimSpace(output[:idx])
	}
	if output == "" {
		return ""
	}
	runes := []rune(output)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "..."
	}
	return output
}

// KnowledgeQA can return before its asynchronous producer. Bound that
// producer independently of the per-round timeouts used by AgentQA.
const imQuickQATimeout = 4 * time.Minute

func imQAContext(ctx context.Context, agent bool) (context.Context, context.CancelFunc) {
	if agent {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, imQuickQATimeout)
}

// imRunMayCarryEvidence arms the explicit fail-closed delivery boundary only
// for executions that can carry knowledge or team evidence. Ordinary quick-QA
// turns keep the legacy safe plain fallback when FinalizeStream fails.
func imRunMayCarryEvidence(ctx context.Context, req *qaRequest) bool {
	if req == nil {
		return false
	}
	if req.agent != nil && req.agent.IsAgentMode() {
		return true
	}
	if req.teamFollowup != nil || req.teamNotice != "" || len(req.productCapabilities) > 0 || len(req.productUnavailable) > 0 {
		return true
	}
	return types.ChannelCollaborationFromContext(ctx) != nil
}

// imTaskContext separates one admitted task from the channel connection that
// delivered it. Values keep the authenticated identity, scope and execution
// bindings; an explicit business deadline and direct stop still cancel it.
func imTaskContext(ctx context.Context) (context.Context, context.CancelFunc) {
	detached := context.WithoutCancel(ctx)
	if deadline, ok := ctx.Deadline(); ok {
		return context.WithDeadline(detached, deadline)
	}
	return context.WithCancel(detached)
}

func authorizeIMSources(ctx context.Context) error {
	if err := event.CheckCompletionEvidence(ctx); err != nil {
		logger.Warnf(ctx, "[IM] authorizeIMSources denied stage=completion_evidence: %v", err)
		return ErrScopeDenied
	}
	var sources *externalSources
	if st := imTurnStateFromContext(ctx); st != nil {
		sources = st.externalSources
	}
	if err := sources.authorize(ctx); err != nil {
		logger.Warnf(ctx, "[IM] authorizeIMSources denied stage=external_sources: %v", err)
		return ErrScopeDenied
	}
	return nil
}

func imPipelineError(message string) error {
	for _, cause := range []error{types.ErrAgentNoProgress, collaboration.ErrModelBudget, context.Canceled, context.DeadlineExceeded, ErrScopeDenied, event.ErrCompletionEvidence} {
		if message == cause.Error() {
			return fmt.Errorf("QA pipeline error: %w", cause)
		}
	}
	return fmt.Errorf("QA pipeline error: %s", message)
}

func markIMRunEnd(msg *types.Message, err error) {
	msg.IsCompleted = err == nil
	if err == nil {
		msg.RunState = ""
		return
	}
	msg.IsFallback = true
	msg.RunState = types.MessageRunStateFailed
	if errors.Is(err, context.Canceled) {
		msg.RunState = types.MessageRunStateCancelled
	}
}

func finalizeIMAssistantMessage(msg *types.Message, err error) {
	markIMRunEnd(msg, err)
	collaboration.FinalizeMessageSourceProof(msg)
}

// A revoked source must not survive in history, even when the model already
// supplied text, reasoning, references or files before the last scope check.
func (s *Service) failIMReply(ctx context.Context, msg *types.Message, err error) error {
	if event.CheckCompletionEvidence(ctx) != nil || errors.Is(err, event.ErrCompletionEvidence) {
		msg.WithholdDerivedOutput()
		if !errors.Is(err, ErrScopeDenied) {
			// Missing proof blocks delivery but is not itself a new scope change.
			err = errors.Join(ErrScopeDenied, event.ErrCompletionEvidence)
		}
	} else if errors.Is(err, ErrScopeDenied) || errors.Is(err, appservice.ErrWorkspaceSourceProvenance) {
		msg.Content = ""
		msg.AgentSteps = nil
		msg.KnowledgeReferences = nil
		msg.Artifacts = nil
	}
	if err != nil {
		recordIMFailure(ctx, err)
	}
	if strings.TrimSpace(msg.Content) == "" || (err != nil && !errors.Is(err, context.Canceled)) {
		msg.Content = imQAFailureReplyForContext(ctx, err)
	}
	finalizeIMAssistantMessage(msg, err)
	if updateErr := s.messageService.UpdateMessage(imOutboundContext(ctx), msg); updateErr != nil {
		logger.Warnf(ctx, "[IM] Failed to persist QA failure reason_code=%s", FailureCodeFromContext(ctx))
	}
	return err
}

// handleMessageStream runs the QA pipeline and streams answer chunks to the IM platform
// in real-time via the StreamSender interface. Chunks are batched at streamFlushInterval
// to avoid API rate-limiting.
func (s *Service) handleMessageStream(ctx context.Context, msg *IncomingMessage, session *types.Session, customAgent *types.CustomAgent, kbIDs []string, attachments types.MessageAttachments, imageURLs []string, streamer StreamSender, adapter Adapter, userKey string, tenant *types.Tenant) error {
	// Start the stream on the IM platform (e.g., create Feishu streaming card)
	ctx = ensureIMSandboxUsedState(ctx)
	ctx = withOctoBusinessPort(ctx, s.octoBusiness)
	ctx = event.EnsureCompletionEvidence(ctx)
	streamID, err := streamer.StartStream(ctx, msg)
	if err != nil {
		logger.Warnf(ctx, "[IM] StartStream failed, falling back to non-streaming reason_code=%s", imLogReason(err))
		return s.fallbackNonStream(ctx, msg, session, customAgent, kbIDs, attachments, imageURLs, adapter, userKey, tenant)
	}
	writes := guardedIMStreamSender{next: streamer}

	ended := false
	// Some transports flush the cached draft on EndStream. Never close
	// through the adapter when the final write was denied, but release any
	// local adapter stream buffer without emitting a platform frame.
	failStream := func(failedCtx context.Context, failed *types.Message, cause error) error {
		ended = true
		if aborter, ok := streamer.(StreamAborter); ok {
			aborter.AbortStream(streamID)
		}
		if errors.Is(cause, ErrScopeDenied) || errors.Is(cause, event.ErrCompletionEvidence) ||
			errors.Is(cause, appservice.ErrWorkspaceSourceProvenance) ||
			errors.Is(cause, types.ErrIMSandboxDenied) {
			event.DenyCompletionEvidence(failedCtx)
		}
		return s.failIMReply(failedCtx, failed, cause)
	}
	defer func() {
		if !ended {
			if endErr := writes.EndStream(ctx, msg, streamID); endErr != nil {
				logger.Warnf(ctx, "[IM] Closing interrupted stream failed reason_code=%s", imLogReason(endErr))
			}
		}
	}()
	useAgent := customAgent != nil && customAgent.IsAgentMode()
	qaCtx, qaCancel := imQAContext(ctx, useAgent)
	defer qaCancel()
	eventBus := event.NewEventBus()

	var (
		bufMu           sync.Mutex
		reasoningInner  streamSection   // quick QA: model reasoning_content
		agentInner      streamSection   // agent: retracted text + thoughts
		agentLiveAnswer strings.Builder // agent: optimistic answer before tool retract
		answerOuter     strings.Builder // final answer for display persistence
		answerBuilder   strings.Builder // answer persisted to DB
		qaErr           error
		done            = make(chan struct{})
		completeDone    = make(chan struct{})
		closeOnce       sync.Once
		completeOnce    sync.Once
		agentDone       bool
		assistantMsg    *types.Message

		seenToolCalls = make(map[string]bool)
		agentToolIdx  = make(map[string]int)
		pipelineIdx   = make(map[string]int)

		agentToolSteps    []IMToolStep
		pipelineToolSteps []IMToolStep

		agentCompleteFinalAnswer string
		agentAnswerFallback      bool
		streamedAny              bool

		// mcpAuthServices collects OAuth services that need out-of-band
		// authorization (IM cannot resolve the in-conversation prompt).
		mcpAuthServices []imMCPAuthService
		mcpAuthSeen     = make(map[string]bool)
	)
	closeDone := func() { closeOnce.Do(func() { close(done) }) }
	defer closeDone()
	closeComplete := func() { completeOnce.Do(func() { close(completeDone) }) }

	agentWrite := func(s string) {
		if s == "" {
			return
		}
		agentInner.write(s)
		streamedAny = true
	}
	reasoningWrite := func(s string) {
		if s == "" {
			return
		}
		reasoningInner.write(s)
		streamedAny = true
	}

	// retractAgentLiveAnswer moves the optimistic answer into the think block (Web: superseded preamble).
	retractAgentLiveAnswer := func() {
		if agentLiveAnswer.Len() == 0 {
			return
		}
		if agentInner.text.Len() > 0 {
			agentInner.ensureNewlineBefore()
		}
		agentInner.write(agentLiveAnswer.String())
		agentLiveAnswer.Reset()
	}

	getStreamParts := func() IMStreamParts {
		mode := IMStreamModeQuickQA
		if useAgent {
			mode = IMStreamModeAgent
		}
		return IMStreamParts{
			Mode:              mode,
			PipelineToolSteps: pipelineToolSteps,
			ReasoningInner:    reasoningInner.text.String(),
			AgentInner:        agentInner.text.String(),
			AgentToolSteps:    agentToolSteps,
			LiveAnswer:        agentLiveAnswer.String(),
			Answer:            answerOuter.String(),
		}
	}

	// Subscribe to answer chunks.
	eventBus.On(event.EventAgentFinalAnswer, func(_ context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.AgentFinalAnswerData)
		if !ok {
			return nil
		}

		bufMu.Lock()
		agentAnswerFallback = agentAnswerFallback || data.IsFallback
		if useAgent && !agentDone {
			if data.Content != "" {
				agentLiveAnswer.WriteString(data.Content)
				streamedAny = true
			}
		} else {
			answerOuter.WriteString(data.Content)
			answerBuilder.WriteString(data.Content)
			streamedAny = true
		}
		bufMu.Unlock()

		// A final chunk ends the asynchronous KnowledgeQA stream. AgentQA
		// can still return an execution error before proving completion.
		if data.Done && !useAgent {
			closeDone()
		}
		return nil
	})

	eventBus.On(event.EventError, func(_ context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.ErrorData)
		if !ok {
			return nil
		}
		bufMu.Lock()
		qaErr = imPipelineError(data.Error)
		bufMu.Unlock()
		if !useAgent {
			closeDone()
			closeComplete()
		}
		return nil
	})

	eventBus.On(event.EventAgentReferences, func(ctx context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.AgentReferencesData)
		if !ok {
			return nil
		}
		var evidenceRefs []*types.SearchResult
		if imHasKnowledgeReferences(data.References) {
			bufMu.Lock()
			if assistantMsg != nil {
				refs := []*types.SearchResult(assistantMsg.KnowledgeReferences)
				collectIMKnowledgeReferences(&refs, data.References)
				assistantMsg.KnowledgeReferences = types.References(refs)
				evidenceRefs = append([]*types.SearchResult(nil), refs...)
			}
			bufMu.Unlock()
		}
		if len(evidenceRefs) > 0 {
			s.businessPort().RecordQualityTurn(ctx, evidenceRefs, false)
			captureIMSourceProof(ctx, evidenceRefs)
			guardIMEvidenceBoundary(ctx, imSourceProofFromContext(ctx), useAgent)
		}
		return nil
	})

	eventBus.On(event.EventAgentComplete, func(_ context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.AgentCompleteData)
		if !ok {
			return nil
		}
		event.BindCompletionEvidence(ctx, data)
		var evidenceRefs []*types.SearchResult
		bufMu.Lock()
		agentDone = true
		agentCompleteFinalAnswer = data.FinalAnswer
		applyIMCompleteDataToMessage(assistantMsg, data)
		if !data.Failed && !data.Cancelled && assistantMsg != nil {
			evidenceRefs = append([]*types.SearchResult(nil), assistantMsg.KnowledgeReferences...)
		}
		if data.Cancelled {
			qaErr = context.Canceled
		} else if data.Failed && qaErr == nil {
			qaErr = errAgentExecutionFailed
		}
		mergeIMAgentAnswerBuffers(&answerBuilder, &answerOuter, &agentLiveAnswer, data.FinalAnswer)
		bufMu.Unlock()
		if !data.Failed && !data.Cancelled {
			s.businessPort().RecordQualityTurn(ctx, evidenceRefs, false)
			captureIMSourceProof(ctx, evidenceRefs)
			imSourceProofFromContext(ctx).recordProjectProof(data.ProjectSourceProof)
			guardIMEvidenceBoundary(ctx, imSourceProofFromContext(ctx), useAgent)
		}
		closeComplete()
		// Execute can emit EventError after Complete. The AgentQA return path
		// closes done after those errors have been collected for finalization.
		return nil
	})

	// Subscribe to agent thought events — stream thinking content into <think> block
	eventBus.On(event.EventAgentThought, func(_ context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.AgentThoughtData)
		if !ok {
			return nil
		}
		bufMu.Lock()
		if useAgent {
			agentWrite(data.Content)
		} else {
			reasoningWrite(data.Content)
		}
		bufMu.Unlock()
		return nil
	})

	// Subscribe to agent tool call events — write status line into the think block.
	eventBus.On(event.EventAgentToolCall, func(_ context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.AgentToolCallData)
		if !ok {
			return nil
		}
		markIMSandboxWriteToolCall(ctx, data)
		markIMSandboxToolUsed(ctx, data.ToolName, data.Arguments)
		bufMu.Lock()
		// The provider may announce a call before it streams a preamble, then
		// send a second event with the same ID when the cut-off call is refused.
		// Retract on every signal, including deduplicated and hidden tools.
		if useAgent && !agenttools.IsPageButtonTool(data.ToolName) {
			retractAgentLiveAnswer()
		}
		if !isToolVisibleToUser(data.ToolName) {
			bufMu.Unlock()
			return nil
		}
		if seenToolCalls[data.ToolCallID] {
			if useAgent {
				upsertIMToolStep(&agentToolSteps, agentToolIdx, data.ToolCallID, func(step *IMToolStep) {
					if data.Arguments != nil {
						step.Arguments = data.Arguments
					}
				})
				streamedAny = true
			}
			bufMu.Unlock()
			return nil
		}
		seenToolCalls[data.ToolCallID] = true
		if !useAgent && IsRAGPipelineToolName(data.ToolName) {
			upsertIMToolStep(&pipelineToolSteps, pipelineIdx, data.ToolCallID, func(step *IMToolStep) {
				step.ToolName = data.ToolName
				step.Pending = true
				step.Arguments = data.Arguments
			})
			streamedAny = true
		} else if useAgent {
			upsertIMToolStep(&agentToolSteps, agentToolIdx, data.ToolCallID, func(step *IMToolStep) {
				step.ToolName = data.ToolName
				step.Pending = true
				step.Arguments = data.Arguments
			})
			streamedAny = true
		}
		bufMu.Unlock()
		logger.Debugf(ctx, "[IM] Tool call streamed to IM: tool=%s id=%s", data.ToolName, data.ToolCallID)
		return nil
	})

	// Subscribe to agent tool result events
	eventBus.On(event.EventAgentToolResult, func(_ context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.AgentToolResultData)
		if !ok {
			return nil
		}
		markIMSandboxWriteToolResult(ctx, data)
		if !isToolVisibleToUser(data.ToolName) {
			return nil
		}
		bufMu.Lock()
		if !useAgent && IsRAGPipelineToolName(data.ToolName) {
			upsertIMToolStep(&pipelineToolSteps, pipelineIdx, data.ToolCallID, func(step *IMToolStep) {
				step.ToolName = data.ToolName
				step.Pending = false
				step.Success = data.Success
				step.Data = data.Data
				step.Output = data.Output
			})
			streamedAny = true
		} else if useAgent {
			upsertIMToolStep(&agentToolSteps, agentToolIdx, data.ToolCallID, func(step *IMToolStep) {
				step.ToolName = data.ToolName
				step.Pending = false
				step.Success = data.Success
				step.Data = data.Data
				step.Output = data.Output
			})
			streamedAny = true
		}
		bufMu.Unlock()
		logger.Debugf(ctx, "[IM] Tool result streamed to IM: tool=%s success=%v duration=%dms",
			data.ToolName, data.Success, data.Duration)
		return nil
	})

	// An OAuth-enabled MCP service the IM user has not authorized yet. IM cannot
	// resolve the in-conversation prompt, so collect the service name and append
	// an authorization notice to the final reply (deduped per service).
	eventBus.On(event.EventMCPOAuthRequired, func(_ context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.MCPOAuthRequiredData)
		if !ok {
			return nil
		}
		bufMu.Lock()
		if !mcpAuthSeen[data.ServiceID] {
			mcpAuthSeen[data.ServiceID] = true
			mcpAuthServices = append(mcpAuthServices, imMCPAuthService{ID: data.ServiceID, Name: data.ServiceName})
		}
		bufMu.Unlock()
		return nil
	})

	// Determine whether to use agent mode (already set above for event handlers).
	requestID := uuid.New().String()

	// Create user message
	query := imQuestionText(msg)
	userMsg, err := s.messageService.CreateMessage(
		qaCtx, createIMUserMessagePayload(session.ID, query, requestID, attachments),
	)
	if err != nil {
		return fmt.Errorf("create user message: %w", err)
	}

	// Create placeholder assistant message
	assistantMsg, err = s.messageService.CreateMessage(qaCtx, createIMAssistantMessagePayload(session.ID, requestID))
	if err != nil {
		return fmt.Errorf("create assistant message: %w", err)
	}
	bindTextOutput(ctx, assistantMsg)
	if err := persistTurnAssistant(ctx, assistantMsg); err != nil {
		return failStream(qaCtx, assistantMsg, err)
	}
	// Register stop detection before project restore so /stop can cancel a
	// long project-assisted restore as well as the model phase.
	s.storeInflightMapping(qaCtx, userKey, session.ID, assistantMsg.ID)
	defer s.clearInflightMapping(ctx, userKey, session.ID, assistantMsg.ID)
	go s.watchStreamManagerStop(qaCtx, session.ID, assistantMsg.ID, qaCancel)
	projectCtx, projectTurn, projectExecuted, projectErr := s.startIMProjectTurn(qaCtx, assistantMsg.ID)
	if projectErr != nil {
		return failStream(qaCtx, assistantMsg, projectErr)
	}
	if projectExecuted {
		return ErrIMProjectTurnAlreadyExecuted
	}
	if projectTurn != nil {
		qaCtx = projectCtx
		ctx = withIMProjectProofCheck(projectTurn.Apply(ctx))
		ctx = withIMProjectOutputStage(ctx, projectCtx)
		ctx = withIMTurnState(ctx, func(s *imTurnState) {
			s.projectTurnActive = true
			s.projectDeferredDelivery = true
		})
		defer func() {
			if projectTurn != nil {
				s.abortIMProjectTurn(context.WithoutCancel(qaCtx), projectTurn)
			}
		}()
	}

	// Run QA async
	go func() {
		// AgentQA returns after all synchronous events, including errors emitted
		// after EventAgentComplete. KnowledgeQA starts an asynchronous stream,
		// so its return must not end the reply.
		if useAgent {
			defer closeDone()
			defer closeComplete()
		}
		var err error
		req := buildIMQARequest(qaCtx, session, query, assistantMsg.ID, userMsg.ID, customAgent, kbIDs, msg.Quote, attachments)
		addExecutionContext(ctx, req)
		req.ImageURLs = imageURLs
		if req.QuotedContext != "" {
			logger.Debugf(qaCtx, "[IM] QuotedContext set: length=%d", len(req.QuotedContext))
		}
		if gateErr := authorizeOctoTaskSideEffect(qaCtx); gateErr != nil {
			err = gateErr
		} else if useAgent {
			err = s.sessionService.AgentQA(qaCtx, req, eventBus)
		} else {
			err = s.sessionService.KnowledgeQA(qaCtx, req, eventBus)
		}
		if err != nil {
			bufMu.Lock()
			qaErr = fmt.Errorf("QA execution error: %w", err)
			bufMu.Unlock()
			closeDone()
			closeComplete()
		}
	}()

	// Flush loop: periodically send buffered content to the IM platform.
	// A holdback mechanism prevents flushing incomplete provider:// URLs or
	// XML tags that straddle a chunk boundary (see holdbackCutoff).
	ticker := time.NewTicker(streamFlushInterval)
	defer ticker.Stop()
	fileResolver := s.newOutboundFileServiceResolver(tenant, customAgent, kbIDs)

	var lastDisplay string
	flush := func() {
		bufMu.Lock()
		parts := getStreamParts()
		agentRunning := useAgent && !agentDone
		bufMu.Unlock()

		octoHoldUnverifiedIntermediate(ctx, useAgent, &parts)
		// File claims and sandbox links cannot be verified until collection and
		// channel delivery finish. Keep interim tool progress, hold answer text.
		if st := imTurnStateFromContext(ctx); st != nil && st.fileRequest {
			parts.LiveAnswer, parts.Answer, parts.AgentInner = "", "", ""
		}
		displaySource := FormatIMIntermediateFromParts(parts, agentRunning)
		if displaySource == "" {
			return
		}

		if cut := holdbackCutoff(displaySource); cut < len(displaySource) {
			displaySource = displaySource[:cut]
		}

		display := cleanIMContent(ctx, sanitizeOctoGitHubLineLinks(ctx, displaySource), fileResolver)
		if display == "" || display == lastDisplay {
			return
		}
		if err := writes.UpdateStreamContent(ctx, msg, streamID, display); err != nil {
			if event.CheckCompletionEvidence(ctx) != nil || ctx.Err() != nil {
				qaCancel()
			}
			logger.Warnf(ctx, "[IM] UpdateStreamContent failed reason_code=%s", imLogReason(err))
			return
		}
		lastDisplay = display
	}

loop:
	for {
		select {
		case <-ticker.C:
			flush()
		case <-done:
			break loop
		case <-qaCtx.Done():
			break loop
		}
	}

	bufMu.Lock()
	rootErr := qaErr
	bufMu.Unlock()
	if rootErr != nil {
		recordIMFailure(ctx, rootErr)
	}
	if err := awaitIMCompletionBoundary(qaCtx, completeDone, session.ID, useAgent, func() bool {
		bufMu.Lock()
		defer bufMu.Unlock()
		return agentDone
	}); err != nil {
		bufMu.Lock()
		snapshot := *assistantMsg
		bufMu.Unlock()
		return failStream(ctx, &snapshot, err)
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		recordIMFailure(ctx, ctx.Err())
		return nil
	}

	bufMu.Lock()
	parts := getStreamParts()
	// Late callbacks after cancellation must not mutate the persisted snapshot.
	snapshot := *assistantMsg
	resolvedAnswer := pickIMStoredAnswer(
		answerBuilder.String(),
		answerOuter.String(),
		agentLiveAnswer.String(),
		agentCompleteFinalAnswer,
	)
	// Use the same selected answer for the final IM frame and message history.
	// IM-only source rendering below may add trusted links to the visible frame;
	// the stored answer remains the canonical raw answer with citation tags.
	resolvedAnswer = octoGuardStoredAnswer(ctx, resolvedAnswer, assistantMsg)
	parts.Answer = resolvedAnswer
	answer := resolvedAnswer
	finalErr := qaErr
	wasFallback := agentAnswerFallback
	noVisibleContent := !streamedAny && strings.TrimSpace(resolvedAnswer) == ""
	authServices := append([]imMCPAuthService(nil), mcpAuthServices...)
	bufMu.Unlock()
	finalMsg := &snapshot
	if finalErr == nil {
		finalErr = qaCtx.Err()
	}
	if finalErr == nil {
		finalErr = ctx.Err()
	}
	if finalErr != nil || wasFallback {
		// A partial stream after an error is not a completed answer for a
		// future conversation turn.
		finalMsg.IsFallback = true
	}

	outCtx := imOutboundContext(ctx)
	answer = renderExternalSources(ctx, answer, finalMsg.KnowledgeReferences...)
	answer = sanitizeOctoGitHubLineLinks(outCtx, answer)
	if err := authorizeIMSources(ctx); err != nil {
		return failStream(ctx, finalMsg, err)
	}
	if errors.Is(finalErr, ErrScopeDenied) || errors.Is(finalErr, event.ErrCompletionEvidence) {
		return failStream(ctx, finalMsg, finalErr)
	}
	if projectTurn != nil {
		if finalErr == nil && !wasFallback && qaCtx.Err() == nil && ctx.Err() == nil {
			var projectErr error
			ctx, answer, projectErr = s.finishIMProjectTurn(ctx, projectTurn, finalMsg, answer)
			projectTurn = nil
			if projectErr != nil {
				return failStream(ctx, finalMsg, projectErr)
			}
		} else {
			s.abortIMProjectTurn(context.WithoutCancel(ctx), projectTurn)
			projectTurn = nil
		}
	}
	answer = s.finalizeIMArtifacts(ctx, finalMsg, answer, finalErr == nil && !wasFallback && qaCtx.Err() == nil)
	parts.Answer = answer
	finalDisplay := s.formatIMStreamFinal(outCtx, parts, []*types.SearchResult(finalMsg.KnowledgeReferences),
		fileResolver)
	if finalErr != nil || noVisibleContent || strings.TrimSpace(finalDisplay) == "" {
		fallback := imNoAnswerFallback
		if finalErr != nil {
			recordIMFailure(ctx, finalErr)
			fallback = imQAFailureReplyForContext(ctx, finalErr)
		}
		finalDisplay = fallback
		finalMsg.IsFallback = true
		if strings.TrimSpace(answer) == "" || (finalErr != nil && !errors.Is(finalErr, context.Canceled)) {
			answer = fallback
		}
	}
	if notice := s.buildIMMCPAuthNotice(ctx, authServices); notice != "" {
		finalDisplay = appendIMAuthNotice(finalDisplay, notice)
		answer = appendIMAuthNotice(answer, notice)
	}
	finalDisplay = appendSandboxUnavailableNotice(ctx, finalDisplay)
	answer = appendSandboxUnavailableNotice(ctx, answer)

	if err := authorizeIMSources(ctx); err != nil {
		return failStream(ctx, finalMsg, err)
	}
	derivedFinal := finalErr == nil && !wasFallback && !noVisibleContent
	writeCtx := ctx
	if !derivedFinal {
		// Terminal notices are fixed, neutral text. They may close a placeholder
		// after cancellation; derived answers and files never use this bypass.
		writeCtx = outCtx
	}
	finalizeErr := writes.FinalizeStream(writeCtx, msg, streamID, finalDisplay)
	blocked := finalizeErr != nil &&
		(errors.Is(finalizeErr, ErrScopeDenied) || errors.Is(finalizeErr, event.ErrCompletionEvidence) ||
			errors.Is(finalizeErr, context.Canceled) ||
			errors.Is(finalizeErr, context.DeadlineExceeded) || event.CheckCompletionEvidence(outCtx) != nil)
	if blocked {
		if errors.Is(finalizeErr, ErrScopeDenied) || event.CheckCompletionEvidence(outCtx) != nil ||
			(derivedFinal && ctx.Err() != nil) {
			finalMsg.WithholdDerivedOutput()
		}
		return failStream(ctx, finalMsg, ErrScopeDenied)
	}
	if finalizeErr != nil && (event.HasCompletionEvidence(outCtx) || event.HasCompletionEvidenceGuard(outCtx)) {
		// A timed-out or ambiguous card write may already have reached the
		// platform. Close no second path and do not persist a success.
		ended = true
		logger.Warnf(ctx, "[IM] Completion-bound stream finalize outcome unknown reason_code=%s", imLogReason(finalizeErr))
		return s.failIMReply(ctx, finalMsg, finalizeErr)
	}
	if finalizeErr != nil {
		logger.Warnf(ctx, "[IM] FinalizeStream failed reason_code=%s", imLogReason(finalizeErr))
	}

	// End the stream
	ended = true
	endErr := writes.EndStream(writeCtx, msg, streamID)
	if endErr != nil {
		logger.Warnf(ctx, "[IM] EndStream failed reason_code=%s", imLogReason(endErr))
		evidenced := errors.Is(endErr, ErrScopeDenied) || event.CheckCompletionEvidence(outCtx) != nil
		if evidenced {
			finalMsg.WithholdDerivedOutput()
			return s.failIMReply(ctx, finalMsg, ErrScopeDenied)
		}
		if finalizeErr != nil && derivedFinal && ctx.Err() != nil &&
			(errors.Is(endErr, context.Canceled) || errors.Is(endErr, context.DeadlineExceeded)) {
			finalMsg.WithholdDerivedOutput()
			return s.failIMReply(ctx, finalMsg, ErrScopeDenied)
		}
		// FinalizeStream already delivered the final content. A later
		// EndStream timeout or stop signal must not erase that history.
	}

	// Match full-output delivery: a failed card replacement must not strand the
	// answer in the database while the user only sees intermediate progress.
	var fallbackErr error
	if finalizeErr != nil {
		fallbackErr = sendIMFinalReply(writeCtx, adapter, msg, &ReplyMessage{Content: finalDisplay, IsFinal: true})
		if fallbackErr != nil {
			if errors.Is(fallbackErr, ErrScopeDenied) || event.CheckCompletionEvidence(outCtx) != nil ||
				(derivedFinal && ctx.Err() != nil) {
				finalMsg.WithholdDerivedOutput()
				return s.failIMReply(ctx, finalMsg, ErrScopeDenied)
			}
			logger.Errorf(ctx, "[IM] Plain reply fallback after stream finalize failure failed reason_code=%s", imLogReason(fallbackErr))
		}
	}

	if strings.TrimSpace(answer) == "" {
		answer = imNoAnswerFallback
		if finalErr != nil {
			answer = imQAFailureReplyForContext(ctx, finalErr)
		}
		finalMsg.IsFallback = true
	}

	if event.CheckCompletionEvidence(ctx) != nil {
		return s.failIMReply(ctx, finalMsg, ErrScopeDenied)
	}
	finalMsg.Content = answer
	markIMRunEnd(finalMsg, finalErr)
	textArtifacts := s.persistIMDeliveredText(outCtx, finalMsg)
	if event.CheckCompletionEvidence(outCtx) != nil {
		s.cleanupIMDeliveredText(ctx, finalMsg, textArtifacts)
		return s.failIMReply(ctx, finalMsg, ErrScopeDenied)
	}
	finalizeIMAssistantMessage(finalMsg, finalErr)
	if err := s.messageService.UpdateMessage(outCtx, finalMsg); err != nil {
		logger.Warnf(ctx, "[IM] Failed to update assistant message reason_code=%s", imLogReason(err))
		s.cleanupIMDeliveredText(ctx, finalMsg, textArtifacts)
	} else {
		if event.CheckCompletionEvidence(outCtx) != nil {
			failErr := s.failIMReply(ctx, finalMsg, ErrScopeDenied)
			s.cleanupIMDeliveredText(ctx, finalMsg, textArtifacts)
			return failErr
		}
		recordOctoOutputs(ctx, finalMsg, textArtifacts)
	}

	if finalizeErr != nil && fallbackErr != nil {
		return errors.Join(finalizeErr, endErr, fallbackErr)
	}
	logger.Infof(ctx, "[IM] Stream reply sent: platform=%s user=%s answer_len=%d", msg.Platform, msg.UserID, len(answer))
	return endErr
}

// fallbackNonStream is used when streaming initialization fails.
func (s *Service) fallbackNonStream(ctx context.Context, msg *IncomingMessage, session *types.Session, customAgent *types.CustomAgent, kbIDs []string, attachments types.MessageAttachments, imageURLs []string, adapter Adapter, userKey string, tenant *types.Tenant) error {
	ctx = ensureIMSandboxUsedState(ctx)
	ctx = withOctoBusinessPort(ctx, s.octoBusiness)
	ctx = event.EnsureCompletionEvidence(ctx)
	ctx, _ = ensureIMCompletionState(ctx)
	answer, err := s.runQA(
		ctx, session, imQuestionText(msg), customAgent, kbIDs, attachments, imageURLs, userKey, msg.Quote,
	)
	if errors.Is(err, event.ErrCompletionEvidence) {
		return err
	}
	if err != nil {
		answer = imQAFailureReplyForContext(ctx, err)
	}

	outCtx := imOutboundContext(ctx)
	writeCtx := ctx
	if err != nil {
		writeCtx = outCtx
	} else if ctx.Err() != nil {
		// The answer was produced, but a stop arrived before the platform
		// write. Do not turn it into a late delivery.
		s.withholdIMCompletion(outCtx)
		return ctx.Err()
	}
	reply := &ReplyMessage{
		Content: formatIMOutboundAnswerOrFallback(writeCtx, answer,
			s.newOutboundFileServiceResolver(tenant, customAgent, kbIDs)),
		IsFinal: true,
	}
	if sendErr := sendIMFinalReply(writeCtx, adapter, msg, reply); sendErr != nil {
		if errors.Is(sendErr, ErrScopeDenied) || event.CheckCompletionEvidence(outCtx) != nil ||
			(err == nil && ctx.Err() != nil) {
			s.withholdIMCompletion(outCtx)
		}
		return sendErr
	}
	return nil
}

// runQA executes the WeKnora QA pipeline and returns the full answer text.
func (s *Service) runQA(ctx context.Context, session *types.Session, query string, customAgent *types.CustomAgent, kbIDs []string, attachments types.MessageAttachments, imageURLs []string, userKey string, quote *QuotedMessage) (string, error) {
	useAgent := customAgent != nil && customAgent.IsAgentMode()
	ctx = ensureIMSandboxUsedState(ctx)
	ctx = withOctoBusinessPort(ctx, s.octoBusiness)
	ctx = event.EnsureCompletionEvidence(ctx)
	ctx = s.businessPort().EnsureRetrievalTrace(ctx)
	ctx, deliveryState := ensureIMCompletionState(ctx)
	// An explicit task deadline seals writes. An internal model timeout
	// still permits the authorized task to persist a diagnostic.
	taskCtx := ctx
	ctx, cancel := imQAContext(ctx, useAgent)
	defer cancel()

	steer := activeSteerFromContext(ctx)
	if len(attachments) > 0 || len(imageURLs) > 0 {
		steer.seal()
	}

	// Generate a shared RequestID to pair user and assistant messages for history
	requestID := uuid.New().String()

	// Create user message so it appears in conversation history
	userMsg, err := s.messageService.CreateMessage(ctx, createIMUserMessagePayload(session.ID, query, requestID, attachments))
	if err != nil {
		steer.seal()
		recordIMFailure(ctx, err)
		return "", fmt.Errorf("create user message: %w", err)
	}

	// Create a placeholder assistant message
	assistantMsg, err := s.messageService.CreateMessage(ctx, createIMAssistantMessagePayload(session.ID, requestID))
	if err != nil {
		steer.seal()
		recordIMFailure(ctx, err)
		return "", fmt.Errorf("create assistant message: %w", err)
	}
	bindTextOutput(ctx, assistantMsg)
	if err := persistTurnAssistant(ctx, assistantMsg); err != nil {
		steer.seal()
		return "", s.failIMReply(ctx, assistantMsg, err)
	}
	s.storeInflightMapping(ctx, userKey, session.ID, assistantMsg.ID)
	defer s.clearInflightMapping(ctx, userKey, session.ID, assistantMsg.ID)
	go s.watchStreamManagerStop(ctx, session.ID, assistantMsg.ID, cancel)
	projectCtx, projectTurn, projectExecuted, projectErr := s.startIMProjectTurn(ctx, assistantMsg.ID)
	if projectErr != nil {
		steer.seal()
		return "", s.failIMReply(ctx, assistantMsg, projectErr)
	}
	if projectExecuted {
		steer.seal()
		return "", ErrIMProjectTurnAlreadyExecuted
	}
	if projectTurn != nil {
		steer.seal()
		ctx = projectCtx
		ctx = withIMTurnState(ctx, func(s *imTurnState) {
			s.projectTurnActive = true
			s.projectDeferredDelivery = true
		})
		defer func() {
			if projectTurn != nil {
				s.abortIMProjectTurn(context.WithoutCancel(ctx), projectTurn)
			}
		}()
	}

	var (
		answer            string
		qaError           error
		wasFallback       bool
		finalCompleteSeen bool
		authServices      []imMCPAuthService
		finalMsg          *types.Message
	)
	currentQuery := query

	for {
		var answerMu sync.Mutex
		var answerBuilder strings.Builder
		var answerFallback bool
		var qaErr error
		var completeSeen bool
		var mcpAuthServices []imMCPAuthService
		mcpAuthSeen := make(map[string]bool)
		done := make(chan struct{})
		completeDone := make(chan struct{})
		genExited := make(chan struct{})
		var closeOnce sync.Once
		var completeOnce sync.Once
		closeDone := func() { closeOnce.Do(func() { close(done) }) }
		closeComplete := func() { completeOnce.Do(func() { close(completeDone) }) }

		genCtx, genCancel := context.WithCancel(ctx)
		eventBus := event.NewEventBus()
		eventBus.On(event.EventAgentToolCall, func(_ context.Context, evt event.Event) error {
			// Once ANY tool execution starts, the turn is no longer in pure model
			// generation and must immediately seal against mid-turn steering.
			steer.seal()
			if data, ok := evt.Data.(event.AgentToolCallData); ok {
				markIMSandboxWriteToolCall(ctx, data)
				markIMSandboxToolUsed(ctx, data.ToolName, data.Arguments)
				if !agenttools.IsPageButtonTool(data.ToolName) {
					answerMu.Lock()
					answerBuilder.Reset()
					answerFallback = false
					answerMu.Unlock()
				}
			}
			return nil
		})
		eventBus.On(event.EventAgentToolResult, func(_ context.Context, evt event.Event) error {
			if data, ok := evt.Data.(event.AgentToolResultData); ok {
				markIMSandboxWriteToolResult(ctx, data)
			}
			return nil
		})

		if st := imTurnStateFromContext(ctx); st != nil {
			if progress, ok := st.processingProgress.(ProcessingProgress); ok {
				cfg, planned := TeamProgressConfigFromContext(ctx)
				show := types.ChannelCollaborationFromContext(ctx) == nil || (planned && cfg.Enabled() && cfg.Policy.ShowTools)
				watchToolProgress(eventBus, progress, !st.progressToolsHidden && show)
			}
		}

		eventBus.On(event.EventAgentFinalAnswer, func(_ context.Context, evt event.Event) error {
			data, ok := evt.Data.(event.AgentFinalAnswerData)
			if !ok {
				return nil
			}
			answerMu.Lock()
			answerFallback = answerFallback || data.IsFallback
			answerBuilder.WriteString(data.Content)
			answerMu.Unlock()
			if data.Done && !useAgent {
				closeDone()
			}
			return nil
		})

		eventBus.On(event.EventError, func(_ context.Context, evt event.Event) error {
			data, ok := evt.Data.(event.ErrorData)
			if !ok {
				return nil
			}
			answerMu.Lock()
			if qaErr == nil || qaErr == errAgentExecutionFailed {
				qaErr = imPipelineError(data.Error)
			}
			answerMu.Unlock()
			if !useAgent {
				closeDone()
				closeComplete()
			}
			return nil
		})

		// Collect OAuth services that need out-of-band authorization (IM cannot
		// resolve the in-conversation prompt); appended to the answer below.
		eventBus.On(event.EventMCPOAuthRequired, func(_ context.Context, evt event.Event) error {
			data, ok := evt.Data.(event.MCPOAuthRequiredData)
			if !ok {
				return nil
			}
			answerMu.Lock()
			if !mcpAuthSeen[data.ServiceID] {
				mcpAuthSeen[data.ServiceID] = true
				mcpAuthServices = append(mcpAuthServices, imMCPAuthService{ID: data.ServiceID, Name: data.ServiceName})
			}
			answerMu.Unlock()
			return nil
		})

		eventBus.On(event.EventAgentReferences, func(eventCtx context.Context, evt event.Event) error {
			data, ok := evt.Data.(event.AgentReferencesData)
			if !ok {
				return nil
			}
			if steer != nil && (steer.hasPending() || (genCtx.Err() != nil && ctx.Err() == nil)) {
				return nil
			}
			var evidenceRefs []*types.SearchResult
			if imHasKnowledgeReferences(data.References) {
				answerMu.Lock()
				refs := []*types.SearchResult(assistantMsg.KnowledgeReferences)
				collectIMKnowledgeReferences(&refs, data.References)
				assistantMsg.KnowledgeReferences = types.References(refs)
				evidenceRefs = append([]*types.SearchResult(nil), refs...)
				answerMu.Unlock()
			}
			if len(evidenceRefs) > 0 && (steer == nil || steer.isSealed()) {
				s.businessPort().RecordQualityTurn(eventCtx, evidenceRefs, false)
				captureIMSourceProof(eventCtx, evidenceRefs)
				guardIMEvidenceBoundary(eventCtx, imSourceProofFromContext(eventCtx), useAgent)
			}
			return nil
		})

		eventBus.On(event.EventAgentComplete, func(eventCtx context.Context, evt event.Event) error {
			data, ok := evt.Data.(event.AgentCompleteData)
			if !ok {
				return nil
			}
			// If this generation iteration was superseded by an accepted steer
			// (or has pending follow-ups to merge), do not bind completion
			// evidence or record quality/source proof on the shared turn context;
			// doing so would poison the single-bind guard for the steered re-run.
			// Conversely, for a normal non-steered completion, sealIfIdle seals
			// the turn atomically before binding completion evidence.
			if steer != nil && ((genCtx.Err() != nil && ctx.Err() == nil) || !steer.sealIfIdle()) {
				closeComplete()
				return nil
			}
			event.BindCompletionEvidence(eventCtx, data)
			var evidenceRefs []*types.SearchResult
			answerMu.Lock()
			completeSeen = true
			applyIMCompleteDataToMessage(assistantMsg, data)
			if !data.Failed && !data.Cancelled && assistantMsg != nil {
				evidenceRefs = append([]*types.SearchResult(nil), assistantMsg.KnowledgeReferences...)
			}
			if data.Cancelled {
				qaErr = context.Canceled
			} else if data.Failed && qaErr == nil {
				qaErr = errAgentExecutionFailed
			}
			if answerBuilder.Len() == 0 && strings.TrimSpace(data.FinalAnswer) != "" {
				answerBuilder.WriteString(data.FinalAnswer)
			}
			answerMu.Unlock()
			if !data.Failed && !data.Cancelled {
				s.businessPort().RecordQualityTurn(eventCtx, evidenceRefs, false)
				captureIMSourceProof(eventCtx, evidenceRefs)
				imSourceProofFromContext(eventCtx).recordProjectProof(data.ProjectSourceProof)
				guardIMEvidenceBoundary(eventCtx, imSourceProofFromContext(eventCtx), useAgent)
			}
			closeComplete()
			return nil
		})

		if steer != nil {
			steer.setGenerationCancel(genCancel)
		}

		// Run QA async
		iterQuery := currentQuery
		go func() {
			defer close(genExited)
			// Match the streaming path: a returned AgentQA cannot produce more
			// events, while KnowledgeQA may still be consuming its answer stream.
			if useAgent {
				defer closeDone()
				defer closeComplete()
			}
			var runErr error
			req := buildIMQARequest(genCtx, session, iterQuery, assistantMsg.ID, userMsg.ID, customAgent, kbIDs, quote, attachments)
			addExecutionContext(ctx, req)
			req.ImageURLs = imageURLs
			if req.QuotedContext != "" {
				logger.Debugf(genCtx, "[IM] QuotedContext set: length=%d", len(req.QuotedContext))
			}
			if gateErr := authorizeOctoTaskSideEffect(genCtx); gateErr != nil {
				runErr = gateErr
			} else if useAgent {
				runErr = s.sessionService.AgentQA(genCtx, req, eventBus)
			} else {
				runErr = s.sessionService.KnowledgeQA(genCtx, req, eventBus)
			}
			if runErr != nil {
				answerMu.Lock()
				qaErr = fmt.Errorf("QA execution error: %w", runErr)
				answerMu.Unlock()
				closeDone()
				closeComplete()
			}
		}()

		// Wait for completion or cancellation (e.g., /stop or mid-turn steer)
		doneFired := false
		select {
		case <-done:
			doneFired = true
		case <-genCtx.Done():
		}
		if steer != nil {
			steer.clearGenerationCancel()
		}

		// Atomically check if an eligible mid-turn steer was accepted. If none
		// are pending, sealIfIdle permanently seals the turn before finalization.
		if steer != nil && ctx.Err() == nil && !steer.sealIfIdle() {
			genCancel()
			select {
			case <-genExited:
			case <-ctx.Done():
			}
			if ctx.Err() == nil {
				if authErr := steer.reverifyLiveAuth(ctx); authErr != nil {
					return "", s.failIMReply(ctx, assistantMsg, authErr)
				}
				if followups := steer.drainPending(); len(followups) > 0 {
					currentQuery = mergeSteeredQuery(currentQuery, followups)
					userMsg.Content = currentQuery
					if updateErr := s.messageService.UpdateMessage(ctx, userMsg); updateErr != nil {
						logger.Warnf(ctx, "[IM] Failed to update steered user message reason_code=%s", imLogReason(updateErr))
					}
					assistantMsg.Content = ""
					assistantMsg.KnowledgeReferences = nil
					assistantMsg.AgentSteps = nil
					assistantMsg.IsFallback = false
					continue
				}
			}
		}

		steer.seal()

		if !doneFired || ctx.Err() != nil {
			genCancel()
			if errors.Is(taskCtx.Err(), context.DeadlineExceeded) {
				recordIMFailure(ctx, taskCtx.Err())
				return "", taskCtx.Err()
			}
			// Keep partial text for history, but never mark an interrupted answer successful.
			answerMu.Lock()
			cancelled := *assistantMsg
			cancelled.Content = answerBuilder.String()
			answerMu.Unlock()
			cause := ctx.Err()
			if cause == nil {
				cause = genCtx.Err()
			}
			if authorizeIMSources(taskCtx) != nil {
				cause = ErrScopeDenied
			}
			return "", s.failIMReply(ctx, &cancelled, cause)
		}

		answerMu.Lock()
		rootErr := qaErr
		answerMu.Unlock()
		if rootErr != nil {
			recordIMFailure(ctx, rootErr)
		}
		// Keep genCtx alive while waiting for delayed EventAgentComplete so an
		// asynchronous KnowledgeQA producer can finish emitting completion proof.
		if err := awaitIMCompletionBoundary(ctx, completeDone, session.ID, useAgent, func() bool {
			answerMu.Lock()
			defer answerMu.Unlock()
			return completeSeen
		}); err != nil {
			genCancel()
			answerMu.Lock()
			cancelled := *assistantMsg
			answerMu.Unlock()
			return "", s.failIMReply(ctx, &cancelled, err)
		}
		genCancel()
		if errors.Is(taskCtx.Err(), context.DeadlineExceeded) {
			recordIMFailure(ctx, taskCtx.Err())
			return "", taskCtx.Err()
		}

		answerMu.Lock()
		answer = answerBuilder.String()
		qaError = qaErr
		if qaError == nil {
			qaError = ctx.Err()
		}
		wasFallback = answerFallback
		finalCompleteSeen = completeSeen
		authServices = append([]imMCPAuthService(nil), mcpAuthServices...)
		snapshot := *assistantMsg
		finalMsg = &snapshot
		answerMu.Unlock()
		break
	}
	if qaError != nil || wasFallback {
		finalMsg.IsFallback = true
	}

	// For steered turns where EventAgentReferences arrived before the final
	// seal (and EventAgentComplete did not already record them), commit
	// quality/source proof and evidence boundary once on the final iteration.
	if steer != nil && !finalCompleteSeen && qaError == nil && len(finalMsg.KnowledgeReferences) > 0 {
		refs := append([]*types.SearchResult(nil), finalMsg.KnowledgeReferences...)
		s.businessPort().RecordQualityTurn(ctx, refs, false)
		captureIMSourceProof(ctx, refs)
		guardIMEvidenceBoundary(ctx, imSourceProofFromContext(ctx), useAgent)
	}

	if err := authorizeIMSources(ctx); err != nil {
		return "", s.failIMReply(ctx, finalMsg, err)
	}
	if qaError != nil {
		finalMsg.Content = octoGuardStoredAnswer(ctx, answer, finalMsg)
		return "", s.failIMReply(ctx, finalMsg, qaError)
	}
	if strings.TrimSpace(answer) == "" {
		answer = imNoAnswerFallback
		finalMsg.IsFallback = true
	}
	if notice := s.buildIMMCPAuthNotice(ctx, authServices); notice != "" {
		answer = appendIMAuthNotice(answer, notice)
	}
	answer = octoGuardStoredAnswer(ctx, answer, finalMsg)
	answer = renderExternalSources(ctx, answer, finalMsg.KnowledgeReferences...)
	answer = sanitizeOctoGitHubLineLinks(ctx, answer)
	if projectTurn != nil {
		var projectErr error
		ctx, answer, projectErr = s.finishIMProjectTurn(ctx, projectTurn, finalMsg, answer)
		projectTurn = nil
		if projectErr != nil {
			return "", s.failIMReply(ctx, finalMsg, projectErr)
		}
	}
	answer = s.finalizeIMArtifacts(ctx, finalMsg, answer, !wasFallback && ctx.Err() == nil)
	if err := event.CheckCompletionEvidence(ctx); err != nil {
		logger.Warnf(ctx, "[IM] completion evidence denied stage=post_finalize_artifacts: %v", err)
		return "", s.failIMReply(ctx, finalMsg, ErrScopeDenied)
	}

	// Update assistant message with the full answer (including citation tags for web rendering).
	answer = appendSandboxUnavailableNotice(ctx, answer)
	if strings.TrimSpace(answer) == "" {
		answer = imNoAnswerFallback
		finalMsg.IsFallback = true
	}
	finalMsg.Content = answer
	markIMRunEnd(finalMsg, ctx.Err())
	outCtx := imOutboundContext(ctx)
	textArtifacts := s.persistIMDeliveredText(outCtx, finalMsg)
	if err := event.CheckCompletionEvidence(outCtx); err != nil {
		logger.Warnf(ctx, "[IM] completion evidence denied stage=post_persist_text: %v", err)
		s.cleanupIMDeliveredText(ctx, finalMsg, textArtifacts)
		return "", s.failIMReply(ctx, finalMsg, ErrScopeDenied)
	}
	finalizeIMAssistantMessage(finalMsg, ctx.Err())
	deliveryState.record(finalMsg, textArtifacts)
	if err := s.messageService.UpdateMessage(outCtx, finalMsg); err != nil {
		logger.Warnf(ctx, "[IM] Failed to update assistant message reason_code=%s", imLogReason(err))
		s.cleanupIMDeliveredText(ctx, finalMsg, textArtifacts)
	} else {
		if err := event.CheckCompletionEvidence(outCtx); err != nil {
			logger.Warnf(ctx, "[IM] completion evidence denied stage=post_update_message: %v", err)
			s.withholdIMCompletion(outCtx)
			return "", ErrScopeDenied
		}
		recordOctoOutputs(ctx, finalMsg, textArtifacts)
	}

	// Return raw answer — callers apply cleanIMContent with the appropriate FileService.
	refs := []*types.SearchResult(finalMsg.KnowledgeReferences)
	if st := imTurnStateFromContext(ctx); st != nil && st.octoTeamTurn != nil && finalMsg.IsFallback {
		team := st.octoTeamTurn
		team.mu.Lock()
		team.failed = true
		team.mu.Unlock()
	}
	s.businessPort().RecordQualityTurn(ctx, refs, finalMsg.IsFallback)
	if proof := imSourceProofFromContext(ctx); proof != nil {
		if finalMsg.IsFallback {
			proof.record(nil, "")
		} else {
			captureIMSourceProof(ctx, refs)
		}
		proof.bindIfEvidence(ctx)
	}
	return s.appendOctoSources(ctx, answer, refs), nil
}

func verifyIMSourceEvidence(ctx context.Context, _ *gorm.DB, check sourceEvidenceCheck) error {
	port := octoBusinessPortFromContext(ctx)
	if port == nil {
		return ErrScopeDenied
	}
	if port.VerifyIMSourceEvidence(ctx, OctoSourceEvidenceCheck(check)) != nil {
		return ErrScopeDenied
	}
	return nil
}

func encodedIMQualityTurn(ctx context.Context) string {
	port := octoBusinessPortFromContext(ctx)
	if port == nil {
		return ""
	}
	return port.EncodedQualityTurn(ctx)
}
