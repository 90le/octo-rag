package im

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	app "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// No ordinary message handler, model input or saved Web principal can request
// adoption. Only the active receiver of a permanently claimed IM input can.
type teamRecoveryReceiver interface {
	SetTeamRecoveryHandler(func(context.Context, *IncomingMessage, string) error, ...func(context.Context, string) bool)
	PinTeamCheckpoint(context.Context, *IncomingMessage, string, string) error
	VerifyTeamCheckpoint(context.Context, *IncomingMessage, string, string) error
}

type resumingTeamKey struct{}

// A stale inbox heartbeat alone does not revoke a live parent. This is only
// a delay hint: adoption still requires a fresh identity and ownership CAS.
func (s *Service) teamLeaseReady(ctx context.Context, tenant uint64, id string) bool {
	var record collaboration.Record
	err := s.db.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenant, id).First(&record).Error
	if err != nil {
		return errors.Is(err, gorm.ErrRecordNotFound)
	}
	return !record.LeaseActive(time.Now())
}

func withTeamCheckpoint(ctx context.Context, b *octoExecutionBinding) context.Context {
	receiver, ok := b.adapter.(teamRecoveryReceiver)
	q := imQuestionText(&b.msg)
	if !ok || b.msg.MessageType != MessageTypeText || b.msg.Quote != nil || b.msg.FileKey != "" || strings.TrimSpace(q) == "" ||
		octobusiness.WantsFileSaveOnly(q) || octobusiness.WantsFileDelivery(q) {
		return ctx
	}
	// ownerDigest covers stable native ownership, exact mapping, session and
	// bot generation. Current permissions are revalidated separately. Include
	// the full original native question.
	data, _ := json.Marshal([]string{b.ownerDigest(), b.msg.MessageID, q})
	sum := sha256.Sum256(data)
	origin := hex.EncodeToString(sum[:])
	ctx = app.WithChannelCheckpoint(ctx, origin, func(check context.Context, id string) error {
		return receiver.PinTeamCheckpoint(check, &b.msg, b.teamID(), id)
	})
	legacyData, _ := json.Marshal([]string{b.legacyOwnerDigest(), b.msg.MessageID, q})
	legacySum := sha256.Sum256(legacyData)
	if legacyOrigin := hex.EncodeToString(legacySum[:]); legacyOrigin != origin {
		ctx = app.WithLegacyChannelCheckpointOrigins(ctx, legacyOrigin)
	}
	return ctx
}

func (s *Service) resumeOctoTeam(ctx context.Context, source Adapter, channelID string, msg *IncomingMessage, assistantID string) error {
	adapter, channel, ok := s.GetChannelAdapter(channelID)
	if !ok || channel == nil || !channel.isOcto() || source != adapter || msg == nil || msg.Platform != platformOcto || msg.MessageType != MessageTypeText || msg.FileKey != "" || msg.Quote != nil || assistantID == "" || s.stopped.Load() {
		return ErrScopeDenied
	}
	receiver, ok := source.(teamRecoveryReceiver)
	if !ok {
		return ErrScopeDenied
	}
	scope, err := authorizeExecution(ctx, adapter, channel, msg)
	if err != nil || scope == nil || channel.applyExecutionScope(msg, scope) != nil {
		return ErrScopeDenied
	}
	ctx = withIMIdentity(ctx, channel, msg)
	tenant, err := s.tenantService.GetTenantByID(ctx, channel.TenantID)
	if err != nil || tenant == nil || tenant.ID != channel.TenantID {
		return ErrScopeDenied
	}
	ctx = context.WithValue(ctx, types.TenantInfoContextKey, tenant)
	// Read an existing mapping only. resolveSession could retire it and create
	// an unrelated conversation, which is never appropriate during recovery.
	expected, err := validOctoOwnerIdentity(msg.octoIdentity)
	if err != nil {
		return ErrScopeDenied
	}
	stableIdentity, err := octoStableMappingIdentity(msg, channel.TenantID, channel.AgentID, channel.ID, expected)
	if err != nil {
		return ErrScopeDenied
	}
	threadID, ok := octoCanonicalSubarea(msg)
	if !ok {
		return ErrScopeDenied
	}
	var mapping ChannelSession
	db := s.db.WithContext(ctx)
	if err := db.Transaction(func(tx *gorm.DB) error {
		var live struct {
			Credentials             Credentials
			OwnerIdentityGeneration string
		}
		if tx.Table("im_channels").Select("credentials, owner_identity_generation").
			Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ? AND tenant_id = ? AND platform = ? AND deleted_at IS NULL", channel.ID, channel.TenantID, "octo").
			Take(&live).Error != nil {
			return ErrScopeDenied
		}
		current, err := validOctoOwnerIdentity(live.Credentials)
		if err != nil || current != expected || !octoOwnerGenerationMatches(live.OwnerIdentityGeneration, msg.octoIdentityGeneration) {
			return ErrScopeDenied
		}
		found, err := findOctoRecoveryMapping(
			tx, channel.ID, channel.TenantID, channel.AgentID, msg.UserID, msg.ChatID, threadID,
		)
		if err != nil {
			return ErrScopeDenied
		}
		mapping = *found
		proven := octoLegacyNativeOwnershipProven(
			tx, &mapping, msg, channel.TenantID, channel.AgentID, channel.ID, expected, threadID,
		)
		metadata, matched := matchOctoSessionMetadata(&mapping, stableIdentity, scope, proven)
		if !matched {
			return ErrScopeDenied
		}
		if !jsonEqual(mapping.Metadata, metadata) || mapping.ThreadID != threadID {
			update := tx.Model(&ChannelSession{}).
				Where("id = ? AND tenant_id = ? AND im_channel_id = ? AND deleted_at IS NULL", mapping.ID, channel.TenantID, channel.ID).
				Updates(map[string]any{"metadata": metadata, "thread_id": threadID})
			if update.Error != nil || update.RowsAffected != 1 {
				return ErrScopeDenied
			}
			mapping.Metadata, mapping.ThreadID = metadata, threadID
		}
		return nil
	}); err != nil {
		return ErrScopeDenied
	}
	ctx = types.WithSessionID(ctx, mapping.SessionID)
	session, err := s.sessionService.GetSession(ctx, mapping.SessionID)
	if err != nil || session == nil || session.ID != mapping.SessionID || session.TenantID != tenant.ID {
		return ErrScopeDenied
	}
	saved, err := s.agentService.GetAgentByID(ctx, channel.AgentID)
	if err != nil || saved == nil || !saved.IsAgentMode() || !saved.Config.EntryEnabled() || !saved.Config.TeamLeadEnabled() {
		return ErrScopeDenied
	}
	binding := s.bindOctoExecution(ctx, adapter, channel, msg, &mapping, session, saved, scope)
	if !binding.teamOrigin() {
		return ErrScopeDenied
	}
	checkpointTeam := binding.teamID()
	if receiver.VerifyTeamCheckpoint(ctx, msg, checkpointTeam, assistantID) != nil {
		legacy := binding.legacyTeamIDForInput(binding.msg.MessageID)
		if legacy == checkpointTeam || receiver.VerifyTeamCheckpoint(ctx, msg, legacy, assistantID) != nil {
			return ErrScopeDenied
		}
		checkpointTeam = legacy
	}
	if binding == nil {
		return ErrScopeDenied
	}
	if _, err = binding.recheck(ctx); err != nil {
		return err
	}
	agent, err := scopeAgent(saved, scope)
	if err != nil || agent == nil {
		return ErrScopeDenied
	}
	// No sandbox is restored or recreated during a channel takeover.
	var answer, question types.Message
	if db.Where("id = ? AND session_id = ? AND role = ? AND channel = ? AND is_completed = ?", assistantID, session.ID, "assistant", "im", false).First(&answer).Error != nil ||
		answer.RequestID == "" || answer.RunState != "" || answer.Content != "" || answer.IsFallback {
		return ErrScopeDenied
	}
	if db.Where("session_id = ? AND request_id = ? AND role = ? AND channel = ?", session.ID, answer.RequestID, "user", "im").First(&question).Error != nil ||
		question.Content != imQuestionText(msg) || len(question.Attachments) > 0 || len(question.Images) > 0 {
		return ErrScopeDenied
	}
	// Recovery runs under the inbox receiver's observer context. The admitted
	// task keeps its identity and authorization values, while receiver
	// reconnects or disconnects cannot cancel the durable execution.
	ctx, cancel := imTaskContext(ctx)
	defer cancel()
	ctx = types.WithIMKnowledgeScope(ctx, scope.KnowledgeBaseIDs)
	if scope.OpenOriginals != "" {
		ctx = types.WithIMOriginals(ctx, scope.OpenOriginals)
		if binding != nil {
			ctx = types.WithIMOriginalCheck(ctx, binding.checkOpenOriginal)
		}
	}
	ctx = bindIMTurnWeb(ctx, adapter, channel, msg, scope, imNativeQuestion(msg))
	req := &qaRequest{ctx: ctx, cancel: cancel, msg: msg, session: session, agent: agent, adapter: adapter, channel: channel, channelID: channelID, scope: scope, octoBinding: binding, tenant: tenant}
	ctx = event.WithCompletionEvidence(ctx)
	ctx = s.businessContext(ctx, req, scope)
	defer octobusiness.ClearDeliveredTextFiles(ctx)
	cleanup, stopped, started, err := s.startOctoTaskRecoveryExecution(ctx, req)
	if err != nil {
		return ErrScopeDenied
	}
	if stopped || !started {
		return adapter.SendReply(ctx, msg, &ReplyMessage{Content: "NO_REPLY", IsFinal: true})
	}
	defer cleanup()
	// The recovery worker installs the execution-state carrier on req.ctx.
	// Copy only that carrier onto the local context, which also carries the
	// completion-evidence and business values installed below it.
	if state := octoTaskExecutionStateFromContext(req.ctx); state != nil {
		ctx = withOctoTaskExecutionState(ctx, state)
	}
	if binding != nil {
		ctx = withOctoTaskControlContext(ctx, s, binding)
	}
	verify := func(check context.Context) error {
		active, live, ok := s.GetChannelAdapter(channelID)
		if !ok || live == nil || active != source || s.stopped.Load() {
			return ErrScopeDenied
		}
		return receiver.VerifyTeamCheckpoint(check, msg, checkpointTeam, assistantID)
	}
	ctx = context.WithValue(ctx, resumingTeamKey{}, verify)
	result := ProcessingFailed
	defer func() {
		if ctx.Err() != nil && result == ProcessingFailed {
			result = ProcessingStopped
		}
		finishCtx, finishCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		s.finishOctoTaskRef(finishCtx, binding, result)
		finishCancel()
	}()
	err = s.withIMSessionTurnLock(ctx, session, func(locked context.Context) error {
		if external, ok := source.(interface{ HasExternalWait(*IncomingMessage) bool }); ok && external.HasExternalWait(msg) {
			if verify(locked) != nil {
				return ErrScopeDenied
			}
			if stopped, ok := source.(interface{ ExternalWaitStopped(*IncomingMessage) bool }); ok && stopped.ExternalWaitStopped(msg) {
				// Preserve the explicit stop across restart: no reply, no
				// re-ask, and no interrupted-team failure marker.
				return adapter.SendReply(locked, msg, &ReplyMessage{Content: "NO_REPLY", IsFinal: true})
			}
			threadID := ""
			if channel.SessionMode == string(SessionModeThread) {
				threadID = msg.ThreadID
			}
			req.userKey = makeUserKey(channelID, msg.UserID, msg.ChatID, threadID)
			var delivered string
			s.runProductRelay(locked, req, nil, &delivered)
			if delivered == "" {
				return ErrScopeDenied
			}
			// Native delivery already owns the receipt. Only fill the original empty
			// placeholder, never create another question or retry delivery on error.
			write := db.WithContext(locked).Model(&types.Message{}).
				Where("id = ? AND session_id = ? AND request_id = ? AND role = ? AND is_completed = ? AND run_state = '' AND content = ''", answer.ID, session.ID, answer.RequestID, "assistant", false).
				Updates(map[string]any{"content": delivered, "is_completed": true})
			if write.Error != nil || write.RowsAffected != 1 {
				return ErrScopeDenied
			}
			result = ProcessingCompleted
			return nil
		}
		if err := s.resumeTeamAnswer(locked, req, &question, &answer); err != nil {
			return err
		}
		result = ProcessingCompleted
		return nil
	})
	if binding != nil && binding.teamOrigin() {
		release, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		s.finishOctoTaskRef(release, binding, result)
		if err != nil {
			s.markOctoTaskIsolationUnconfirmed(release, binding, binding.teamID())
		} else {
			s.markOctoTaskIsolationReleased(release, binding)
		}
		cancel()
	}
	return err
}

// A subarea has an exact thread_id once written by the current release. Older
// mappings did not set the dedicated column, so a missing exact row may fall
// back only to an empty-thread row for the same native ChatID. A non-empty
// sibling thread is never returned as a fallback.
func findOctoRecoveryMapping(
	tx *gorm.DB, channelID string, tenantID uint64, agentID, userID, chatID, threadID string,
) (*ChannelSession, error) {
	lookup := func(thread string) (*ChannelSession, error) {
		var mapping ChannelSession
		err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("im_channel_id = ? AND tenant_id = ? AND agent_id = ? AND platform = ? AND user_id = ? AND chat_id = ? AND thread_id = ? AND status = ? AND deleted_at IS NULL",
				channelID, tenantID, agentID, "octo", userID, chatID, thread, "active").
			First(&mapping).Error
		return &mapping, err
	}
	mapping, err := lookup(threadID)
	if errors.Is(err, gorm.ErrRecordNotFound) && threadID != "" {
		return lookup("")
	}
	return mapping, err
}

func (s *Service) resumeTeamAnswer(ctx context.Context, req *qaRequest, question, answer *types.Message) error {
	b := req.octoBinding
	ids := req.scope.KnowledgeBaseIDs
	ctx, team, err := s.beginOctoTeam(ctx, req, ids)
	if err != nil || team == nil {
		return ErrScopeDenied
	}
	defer s.octoTeams.CompareAndDelete(team.id, team)
	team.setSyncControlReplay()
	ctx = team.attach(ctx, b)
	qa := buildIMQARequest(ctx, req.session, question.Content, answer.ID, question.ID, req.agent, ids, nil)
	ctx, err = app.ChannelWaitResume(ctx, s.db, qa)
	if err != nil {
		return err
	}
	bus := event.NewEventBus()
	var result event.AgentCompleteData
	bus.On(event.EventAgentComplete, func(_ context.Context, evt event.Event) error {
		if data, ok := evt.Data.(event.AgentCompleteData); ok && data.MessageID == answer.ID && evt.SessionID == req.session.ID && (data.SessionID == "" || data.SessionID == evt.SessionID) {
			event.BindCompletionEvidence(ctx, data)
			result = data
		}
		return nil
	})
	if err = authorizeOctoTaskSideEffect(ctx); err != nil {
		return err
	}
	if err = s.sessionService.AgentQA(ctx, qa, bus); err != nil {
		return err
	}
	if err := s.applyPendingOctoTaskControls(ctx, b, team); err != nil &&
		!errors.Is(err, errOctoTaskControlNotReady) && !errors.Is(err, errOctoTaskLeaseHeld) {
		logger.Warnf(ctx, "[IM] Resumed Octo task controls were not applied: %v", err)
		return err
	}
	stopped, failed := team.seal(ctx)
	if event.CheckCompletionEvidence(ctx) != nil || stopped || failed || !app.ChannelWaitCompleted(ctx) || result.Suspended != nil || strings.TrimSpace(result.FinalAnswer) == "" ||
		strings.TrimSpace(result.FinalAnswer) == "NO_REPLY" || types.IsIMFallbackAnswer(result.FinalAnswer) || team.authorize(ctx) != nil {
		return ErrScopeDenied
	}
	applyIMCompleteDataToMessage(answer, result)
	answer.Content = sanitizeOctoGitHubLineLinks(ctx, octoGuardStoredAnswer(ctx, result.FinalAnswer, answer))
	finalizeIMAssistantMessage(answer, nil)
	if team.authorize(ctx) != nil {
		return ErrScopeDenied
	}
	refs := []*types.SearchResult(answer.KnowledgeReferences)
	text := s.appendOctoSources(ctx, answer.Content, refs)
	text = formatIMOutboundAnswerOrFallback(ctx, text, s.newOutboundFileServiceResolver(req.tenant, req.agent, ids))
	if team.authorize(ctx) != nil || event.CheckCompletionEvidence(ctx) != nil {
		return ErrScopeDenied
	}
	team.stageFollowup(ctx, b)
	octobusiness.RecordQualityTurn(ctx, refs, false)
	liveAuthorize := team.authorizeLive
	if liveAuthorize == nil {
		liveAuthorize = team.authorize
	}
	complete := func(check context.Context) error {
		if check == nil || check.Err() != nil || liveAuthorize(check) != nil || event.CheckCompletionEvidence(check) != nil {
			return ErrScopeDenied
		}
		// This is the same original placeholder. Never insert another parent
		// pair, replace a completed answer, or redeliver a previous receipt.
		write := s.db.WithContext(check).Model(&types.Message{}).
			Where("id = ? AND session_id = ? AND request_id = ? AND role = ? AND is_completed = ? AND run_state = ''",
				answer.ID, answer.SessionID, answer.RequestID, "assistant", false).
			Select("content", "is_completed", "knowledge_references", "agent_steps", "execution_context", "agent_duration_ms", "usage").Updates(answer)
		if write.Error != nil || write.RowsAffected != 1 {
			return ErrScopeDenied
		}
		return nil
	}
	err = deliverRecoveredTeamAnswer(
		complete,
		func(commit func(context.Context) error) error {
			return sendIMFinalReply(withFinalDeliveryCommit(ctx, commit), req.adapter, req.msg,
				&ReplyMessage{Content: text, IsFinal: true})
		},
		func() { s.withholdRecoveredTeamAnswer(ctx, answer) },
	)
	if err != nil {
		team.finish(ctx, b, ProcessingFailed, true)
		return err
	}
	team.finish(ctx, b, ProcessingCompleted, false)
	return nil
}

// deliverRecoveredTeamAnswer invokes a transport that acknowledges the native
// send by running commit before publishing its delivered receipt. A transport
// that returns without running commit is treated as an unconfirmed local
// completion. If any step fails, withhold removes the local derived answer.
func deliverRecoveredTeamAnswer(
	commit func(context.Context) error,
	send func(func(context.Context) error) error,
	withhold func(),
) error {
	if commit == nil || send == nil || withhold == nil {
		return ErrScopeDenied
	}
	committed := false
	hook := func(ctx context.Context) error {
		if committed {
			return ErrScopeDenied
		}
		if err := commit(ctx); err != nil {
			return err
		}
		committed = true
		return nil
	}
	if err := send(hook); err != nil {
		withhold()
		return err
	}
	if !committed {
		withhold()
		return ErrScopeDenied
	}
	return nil
}

func (s *Service) withholdRecoveredTeamAnswer(ctx context.Context, answer *types.Message) {
	if answer == nil {
		return
	}
	outCtx := imOutboundContext(ctx)
	var artifacts []types.MessageArtifact
	seen := map[string]bool{}
	if s.db != nil && answer.ID != "" && answer.SessionID != "" {
		var rows []types.MessageArtifactRecord
		err := s.db.WithContext(outCtx).
			Where("message_id = ? AND session_id = ? AND deleted_at IS NULL", answer.ID, answer.SessionID).
			Order("position").Find(&rows).Error
		if err != nil {
			logger.Warnf(ctx, "[IM] Failed to load unconfirmed recovered team artifacts: %v", err)
		} else {
			for _, row := range rows {
				if row.URL == "" || seen[row.URL] {
					continue
				}
				seen[row.URL] = true
				artifacts = append(artifacts, row.Artifact())
			}
		}
	}
	for _, artifact := range answer.Artifacts {
		if artifact.URL != "" && artifact.DeletedAt == nil && !seen[artifact.URL] {
			seen[artifact.URL] = true
			artifacts = append(artifacts, artifact)
		}
	}
	answer.WithholdDerivedOutput()
	answer.Content = "本次回答未能确认送达，已从历史中清除；请查看任务状态后重试。"
	answer.IsFallback = true
	answer.RunState = types.MessageRunStateFailed
	collaboration.FinalizeMessageSourceProof(answer)
	if s.messageService != nil {
		if err := s.messageService.UpdateMessage(outCtx, answer); err != nil {
			logger.Warnf(ctx, "[IM] Failed to withhold unconfirmed recovered team answer: %v", err)
			return
		}
		if s.db != nil && answer.ID != "" && answer.SessionID != "" {
			if err := s.db.WithContext(outCtx).Where("message_id = ? AND session_id = ?", answer.ID, answer.SessionID).
				Delete(&types.MessageArtifactRecord{}).Error; err != nil {
				logger.Warnf(ctx, "[IM] Failed to clear unconfirmed recovered team artifacts: %v", err)
			}
		}
		s.discardIMDeliveredArtifacts(outCtx, answer, artifacts)
		return
	}
	if s.db == nil {
		return
	}
	executionContext, err := json.Marshal(answer.ExecutionContext)
	if err != nil {
		logger.Warnf(ctx, "[IM] Failed to encode withheld recovered team execution context: %v", err)
		return
	}
	if err := s.db.WithContext(outCtx).Model(&types.Message{}).
		Where("id = ? AND session_id = ? AND role = ?", answer.ID, answer.SessionID, "assistant").
		Updates(map[string]any{
			"content":              answer.Content,
			"is_completed":         false,
			"is_fallback":          true,
			"run_state":            answer.RunState,
			"execution_context":    types.JSON(executionContext),
			"knowledge_references": types.References{},
			"agent_steps":          types.AgentSteps{},
			"sandbox_checkpoint":   nil,
			"context_checkpoint":   nil,
		}).Error; err != nil {
		logger.Warnf(ctx, "[IM] Failed to withhold unconfirmed recovered team answer: %v", err)
		return
	}
	if err := s.db.WithContext(outCtx).Where("message_id = ? AND session_id = ?", answer.ID, answer.SessionID).
		Delete(&types.MessageArtifactRecord{}).Error; err != nil {
		logger.Warnf(ctx, "[IM] Failed to clear unconfirmed recovered team artifacts: %v", err)
	}
	s.discardIMDeliveredArtifacts(outCtx, answer, artifacts)
}

func (s *Service) discardIMDeliveredArtifacts(
	ctx context.Context, msg *types.Message, artifacts []types.MessageArtifact,
) {
	if s == nil || msg == nil || len(artifacts) == 0 {
		return
	}
	collector, ok := s.artifactCollector.(imDeliveredTextCollector)
	if !ok || collector == nil {
		logger.Warnf(ctx, "[IM] Unconfirmed recovered artifacts could not be released: collector unavailable")
		return
	}
	for _, artifact := range artifacts {
		if err := collector.DiscardDeliveredText(ctx, msg.ID, artifact); err != nil {
			logger.Warnf(ctx, "[IM] Failed to release unconfirmed recovered artifact: %v", err)
		}
	}
}
