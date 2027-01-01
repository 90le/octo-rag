package im

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/redis/go-redis/v9"
)

func makeUserKey(channelID, userID, chatID, threadID string) string {
	if threadID != "" {
		return fmt.Sprintf("%s:%s:%s:%s", channelID, userID, chatID, threadID)
	}
	return fmt.Sprintf("%s:%s:%s", channelID, userID, chatID)
}

// ── Cross-instance /stop via StreamManager ───────────────────────────────────
//
// The mechanism mirrors the web StopSession flow:
//   1. /stop writes a stop StreamEvent to StreamManager (keyed by sessionID + messageID)
//   2. A per-request watcher polls StreamManager and cancels the context on detection
//
// A Redis marker (im:stop:{userKey}) is kept as a lightweight pre-execution
// check for requests that haven't created an assistant message yet.

// checkAndClearStopMarker checks if a pre-execution /stop marker exists for
// the given userKey. If found, it deletes the marker and returns true.
func (s *Service) checkAndClearStopMarker(ctx context.Context, userKey string) bool {
	if s.redis == nil {
		return false
	}
	stopKey := RedisKeyStop + userKey
	deleted, err := s.redis.Del(ctx, stopKey).Result()
	if err != nil {
		return false
	}
	return deleted > 0
}

// storeInflightMapping writes the (sessionID, assistantMessageID) to Redis so
// that /stop on any instance can look it up and write to StreamManager.
func (s *Service) storeInflightMapping(ctx context.Context, userKey, sessionID, messageID string) {
	// Overlapping turns can create their messages out of order. An older turn
	// may not install its target on a newer turn's cancel handle.
	var entry *inflightEntry
	if st := imTurnStateFromContext(ctx); st != nil {
		entry = st.inflight
	}
	if entry != nil {
		leaseCtx, end := context.WithCancel(ctx)
		target := &inflightTarget{sessionID: sessionID, assistantMessageID: messageID, endRenewal: end}
		if previous := entry.target.Swap(target); previous != nil && previous.endRenewal != nil {
			previous.endRenewal()
		}
		ctx = leaseCtx
		if entry.native != nil {
			s.publishNativeRun(ctx, *entry.native, messageID)
			return
		}
		if current, _ := s.inflight.Load(userKey); current != entry {
			return
		}
	}
	if s.redis == nil {
		return
	}
	val := sessionID + ":" + messageID
	if err := s.redis.Set(ctx, RedisKeyInflight+userKey, val, inflightTTL).Err(); err != nil {
		logger.Warnf(ctx, "[IM] Failed to store inflight mapping: %v", err)
	} else if entry != nil {
		keepMapping(ctx, s.redis, RedisKeyInflight+userKey, val, false)
	}
}

var releaseInflightTarget = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
  return redis.call("DEL", KEYS[1])
end
return 0`)

// Do not erase a newer task's /stop target when an older one completes.
func (s *Service) clearInflightMapping(ctx context.Context, userKey, sessionID, messageID string) {
	if s.redis == nil {
		return
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	if st := imTurnStateFromContext(ctx); st != nil && st.inflight != nil {
		entry := st.inflight
		if target := entry.target.Load(); target != nil && target.endRenewal != nil && target.sessionID == sessionID && target.assistantMessageID == messageID {
			target.endRenewal()
		}
		if entry.native != nil {
			s.redis.ZRem(cleanup, entry.native.key(), entry.native.member(messageID))
			return
		}
	}
	if err := releaseInflightTarget.Run(cleanup, s.redis, []string{RedisKeyInflight + userKey}, sessionID+":"+messageID).Err(); err != nil {
		logger.Warnf(ctx, "[IM] Failed to release inflight mapping: %v", err)
	}
}

// loadInflightMapping retrieves (sessionID, messageID) from Redis.
func (s *Service) loadInflightMapping(ctx context.Context, userKey string) (sessionID, messageID string, ok bool) {
	if s.redis == nil {
		return "", "", false
	}
	val, err := s.redis.Get(ctx, RedisKeyInflight+userKey).Result()
	if err != nil {
		return "", "", false
	}
	parts := strings.SplitN(val, ":", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// writeStopEvent writes a stop event to StreamManager, matching the web
// StopSession pattern. The QA watcher goroutine detects it and cancels.
func (s *Service) writeStopEvent(ctx context.Context, sessionID, messageID string) error {
	stopEvt := interfaces.StreamEvent{
		ID:        fmt.Sprintf("stop-%d", time.Now().UnixNano()),
		Type:      types.ResponseType(event.EventStop),
		Content:   "",
		Done:      true,
		Timestamp: time.Now(),
		Data: map[string]interface{}{
			"session_id": sessionID,
			"message_id": messageID,
			"reason":     "user_requested",
			"source":     "im",
		},
	}
	if err := s.streamManager.AppendEvent(ctx, sessionID, messageID, stopEvt); err != nil {
		logger.Warnf(ctx, "[IM] Failed to write stop event to StreamManager: %v", err)
		return err
	}
	return nil
}

// watchStreamManagerStop polls StreamManager for stop events and cancels the
// QA context when one is detected. This is the IM equivalent of the web SSE
// handler's stop detection loop. Exits when ctx is done.
func (s *Service) watchStreamManagerStop(ctx context.Context, sessionID, messageID string, cancel context.CancelFunc) {
	if local, ok := s.streamManager.(interfaces.StreamStopWaiter); ok {
		if local.WaitForStop(ctx, sessionID, messageID) {
			cancel()
		}
		return
	}
	ticker := time.NewTicker(stopPollInterval)
	defer ticker.Stop()

	offset := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			events, newOffset, err := s.streamManager.GetEvents(ctx, sessionID, messageID, offset)
			if err != nil {
				continue
			}
			for _, evt := range events {
				if evt.Type == types.ResponseType(event.EventStop) {
					logger.Infof(ctx, "[IM] Stop event from StreamManager, cancelling: session=%s message=%s",
						sessionID, messageID)
					cancel()
					return
				}
			}
			offset = newOffset
		}
	}
}

// isDuplicate checks if a message has already been processed.
//
// Multi-instance mode (Redis available): uses Redis SetNX for cross-instance
// deduplication. If Redis fails, returns true (fail-closed) to prevent
// duplicate processing across instances — a dropped message can be retried
// by the user, but a duplicate LLM response wastes resources and confuses.
//
// Single-instance mode (no Redis): uses a local sync.Map, which is sufficient
// when only one instance receives messages.
func (s *Service) isDuplicate(ctx context.Context, messageID string) bool {
	if s.redis != nil {
		key := RedisKeyDedup + messageID
		ok, err := s.redis.SetNX(ctx, key, "1", dedupTTL).Result()
		if err == nil {
			return !ok // SetNX returns true when key was newly set (not a duplicate)
		}
		// Redis is configured but failed — fail-closed to avoid cross-instance
		// duplicate processing. The user can simply resend the message.
		logger.Errorf(ctx, "[IM] Redis dedup failed (fail-closed, message dropped): %v", err)
		return true
	}
	// Single-instance mode: local dedup is sufficient.
	_, loaded := s.processedMsgs.LoadOrStore(messageID, time.Now())
	return loaded
}

// HandleMessage processes an incoming IM message end-to-end using channel config.
func (s *Service) HandleMessage(ctx context.Context, msg *IncomingMessage, channelID string) error {
	// Reject overly long messages to protect the QA pipeline
	contentRunes := []rune(msg.Content)
	if len(contentRunes) > maxContentLength {
		logger.Warnf(ctx, "[IM] Message too long (%d runes), truncating to %d", len(contentRunes), maxContentLength)
		msg.Content = string(contentRunes[:maxContentLength])
	}

	// Get channel config (moved before rate limit so we can reply to the user)
	adapter, channel, ok := s.GetChannelAdapter(channelID)
	if !ok {
		// Try loading from DB (channel might have been created after service start)
		ch, err := s.GetChannelByID(channelID)
		if err != nil {
			return fmt.Errorf("channel not found: %s", channelID)
		}
		// Start it dynamically
		if err := s.StartChannel(ch); err != nil {
			return fmt.Errorf("start channel %s: %w", channelID, err)
		}
		adapter, channel, ok = s.GetChannelAdapter(channelID)
		if !ok {
			return fmt.Errorf("channel adapter not available after start: %s", channelID)
		}
	}

	// Durable receivers claim authenticated input before calling this dispatcher.
	// Their recovery must not be discarded by an older Redis/process dedup key.
	durableIntake := false
	if receiver, ok := adapter.(interface{ DurableIntake() bool }); ok {
		durableIntake = receiver.DurableIntake()
	}
	if !durableIntake && msg.MessageID != "" && s.isDuplicate(ctx, msg.MessageID) {
		logger.Infof(ctx, "[IM] Skipping duplicate message: %s", msg.MessageID)
		return nil
	}

	// Resolve threadID for key building — only include in thread mode to avoid
	// leaking thread scope into user-mode rate limit / inflight keys.
	var (
		scope    *ExecutionScope
		scopeErr error
	)
	if durableIntake {
		if admitted, ok := consumeFreshAdmittedScope(ctx, adapter, channel, msg); ok {
			scope = admitted
		}
	}
	if scope == nil {
		scope, scopeErr = authorizeExecution(ctx, adapter, channel, msg)
		if scopeErr != nil {
			return scopeErr
		}
	}
	if err := channel.applyExecutionScope(msg, scope); err != nil {
		return err
	}
	if channel.isOcto() {
		frozen := cloneOctoIncoming(msg)
		msg = &frozen
		if handled, voiceErr := s.handleIncomingVoiceTranscription(ctx, adapter, channel, msg, scope); voiceErr != nil {
			return voiceErr
		} else if handled {
			return nil
		}
	}
	teamCommand := parseOctoTeamCommand(msg)
	if teamCommand.fromCard && (!teamCommand.valid() || msg.Content != teamStop+" "+teamCommand.id) {
		return ErrScopeDenied
	}
	threadID := ""
	if channel.SessionMode == string(SessionModeThread) {
		threadID = msg.ThreadID
	}

	// Rate limit: enforce per-user sliding window to prevent abuse.
	// Slash-commands (/stop, /clear, etc.) bypass rate limiting so the user
	// always retains control over the bot even under heavy messaging.
	commandText := slashCommandText(channel, msg)
	if len(contentRunes) > maxContentLength {
		commandText = "" // Never execute a truncated instruction.
	}
	if channel.isOcto() && !teamCommand.fromCard {
		if control, ok := nativeTaskCommand(commandText, msg.Quote != nil || (channel.AgentID != "" && scope != nil)); ok {
			teamCommand = control
			commandText = ""
		} else if cmd := nativeFileCommand(commandText); cmd != "" && msg.FileKey == "" && teamCommand.action == "" {
			msg.octoOutputCommand = cmd
			commandText = ""
		}
	}
	isCommand := s.cmdRegistry.IsRegistered(commandText) || (teamCommand.action == teamStop && teamCommand.valid())
	if !isCommand {
		rateLimitKey := makeUserKey(channelID, msg.UserID, msg.ChatID, threadID)
		if !s.rateLimiter.Allow(ctx, rateLimitKey, s.rateLimitMax) {
			logger.Warnf(ctx, "[IM] Rate limited: channel=%s user=%s chat=%s", channelID, msg.UserID, msg.ChatID)
			_ = adapter.SendReply(ctx, msg, &ReplyMessage{
				Content: "您的消息发送过于频繁，请稍后再试。",
				IsFinal: true,
			})
			return nil
		}
	}

	tenantID := channel.TenantID
	agentID := channel.AgentID

	logger.Infof(ctx, "[IM] HandleMessage: channel=%s platform=%s user=%s chat=%s msgtype=%s content_len=%d",
		channelID, msg.Platform, msg.UserID, msg.ChatID, msg.MessageType, len(msg.Content))
	logger.Debugf(ctx, "[IM] HandleMessage detail: msgid=%s raw_msgtype=%s filekey_len=%d filename_len=%d",
		msg.MessageID, msg.Extra["raw_msgtype"], len(msg.FileKey), len(msg.FileName))

	// ── File/Image message handling ──
	// Freeze only the transport body. Later QA preparation can add a
	// filename, quote, or follow-up context that must stay local.
	nativeQuestion := imNativeQuestion(msg)

	// File messages use the normal QA path as well.  A configured knowledge base
	// only adds a best-effort, asynchronous save; it must never replace or block
	// the reply to this message.  With no configured knowledge base, simply skip
	// the save rather than rejecting the message.
	if msg.MessageType == MessageTypeFile || msg.MessageType == MessageTypeImage {
		msg.Content = fileMessageQAContent(msg)
	}

	// Never send an empty query into rewrite/intent classification. Some IM
	// platforms deliver unsupported rich message shapes with no normalized text;
	// allowing those through makes the model infer an unrelated intent from an
	// empty query (for example, rewriting it as a greeting).
	if hint, empty := emptyIncomingMessageReply(msg); empty {
		logger.Infof(ctx, "[IM] Skipping QA for message without content: type=%s raw_type=%s",
			msg.MessageType, msg.Extra["raw_msgtype"])
		if err := adapter.SendReply(ctx, msg, &ReplyMessage{
			Content: hint,
			IsFinal: true,
		}); err != nil {
			logger.Warnf(ctx, "[IM] Failed to send empty-message hint reply: %v", err)
		}
		return nil
	}

	// 1. Get tenant
	tenant, err := s.tenantService.GetTenantByID(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("get tenant: %w", err)
	}
	sessionCtx := types.WithTenantScope(ctx, 0, tenant, "")
	sessionCtx = withIMTurnState(sessionCtx, func(s *imTurnState) {
		s.freshAdmitted = nil
	})
	sessionCtx = withIMIdentity(sessionCtx, channel, msg)
	if scope != nil {
		sessionCtx = types.WithIMAuthoritySnapshot(sessionCtx, scope.AuthoritySnapshot())
	}

	// 2. Resolve or create a WeKnora session
	channelSession, err := s.resolveSession(sessionCtx, msg, tenantID, agentID, channelID, channel.SessionMode)
	if err != nil {
		return fmt.Errorf("resolve session: %w", err)
	}

	// 3. Resolve custom agent (optional)
	var customAgent *types.CustomAgent
	if agentID != "" {
		agent, err := s.agentService.GetAgentByID(sessionCtx, agentID)
		if err != nil {
			logger.Warnf(ctx, "[IM] Failed to get agent %s: %v, using default", agentID, err)
		} else {
			customAgent = agent
		}
	}

	// Preserve the saved selection for later revalidation; scopeAgent returns a deep copy.
	savedAgent := customAgent

	// ── Slash-command dispatch ──
	// Commands are handled before the QA pipeline so they respond instantly.
	customAgent, err = scopeAgent(customAgent, scope)
	if err != nil {
		return err
	}
	if cmd, args, ok := s.cmdRegistry.Parse(commandText); ok {
		return s.handleCommand(sessionCtx, cmd, args, msg, adapter, channel, channelSession, customAgent)
	}
	// Unrecognised slash-word: show help hint instead of sending to QA.
	if LooksLikeCommand(commandText) {
		_ = adapter.SendReply(ctx, msg, &ReplyMessage{
			Content: "未知指令，发送 `/help` 查看所有可用指令。",
			IsFinal: true,
		})
		return nil
	}

	// 4. Get the WeKnora session
	session, err := s.sessionService.GetSession(sessionCtx, channelSession.SessionID)
	if err != nil {
		// The underlying session may have been deleted from the UI while the
		// ChannelSession mapping still exists (GORM soft-delete does not trigger
		// SQL ON DELETE CASCADE). Recover by soft-deleting the stale mapping and
		// re-creating a fresh session so the IM bot doesn't become permanently
		// unresponsive. (fixes #1046, #1499)
		if isSessionNotFound(err) {
			logger.Warnf(ctx, "[IM] Session %s not found (deleted?), recycling stale channel session %s",
				channelSession.SessionID, channelSession.ID)
			if delErr := s.db.Delete(&ChannelSession{}, "id = ?", channelSession.ID).Error; delErr != nil {
				logger.Warnf(ctx, "[IM] Failed to delete stale channel session %s: %v", channelSession.ID, delErr)
			}
			channelSession, err = s.resolveSession(sessionCtx, msg, tenantID, agentID, channelID, channel.SessionMode)
			if err != nil {
				return fmt.Errorf("resolve session (retry): %w", err)
			}
			session, err = s.sessionService.GetSession(sessionCtx, channelSession.SessionID)
			if err != nil {
				return fmt.Errorf("get session (retry): %w", err)
			}
		} else {
			return fmt.Errorf("get session: %w", err)
		}
	}

	sessionCtx = types.WithSessionID(sessionCtx, session.ID)
	// A grant carries only the selected identity; execution requires independent checks.
	// Bind the original Agent identity; each execution revalidates the live scope.
	binding := s.bindOctoExecution(sessionCtx, adapter, channel, msg, channelSession, session, savedAgent, scope)
	sessionCtx = bindIMTurnWeb(sessionCtx, binding, adapter, channel, msg, scope, nativeQuestion)
	if binding != nil && scope != nil && scope.OpenOriginals != "" {
		sessionCtx = types.WithIMOriginalCheck(sessionCtx, binding.checkOpenOriginal)
		sessionCtx = types.WithKnowledgeOriginals(sessionCtx, turnKnowledgeReader{binding: binding})
		sessionCtx = binding.withPDFRenderer(sessionCtx, savedAgent)
	}
	if handled, controlErr := s.handleProductWaitControl(sessionCtx, binding, adapter, msg); handled {
		return controlErr
	}
	var followup *octoTeamFollowup
	if teamCommand.action == "" && binding != nil && len(contentRunes) <= maxContentLength {
		teamCommand = s.quotedRevision(commandText, binding)
	}
	if teamCommand.action != "" {
		var handled bool
		followup, handled, err = s.handleOctoTeamCommand(sessionCtx, teamCommand, binding, channelSession, scope, adapter, msg)
		if err != nil {
			return err
		}
		if handled && followup == nil {
			return nil
		}
		if !handled {
			teamCommand = octoTeamCommand{}
		}
	}
	sessionCtx = withBoundIMSandboxGrant(sessionCtx, binding, savedAgent, scope)

	query := imQuestionText(msg)
	if followup != nil {
		query = followup.question
	}
	// The history filter needs the admitted question even when no team runs.
	// Keep quoted text, channel instructions and uploads out of retry detection.
	if scope != nil {
		sessionCtx = types.WithCollaborationQuery(sessionCtx, query)
	}

	// Title an untitled IM session from its first text message, like web chats.
	// GenerateTitleAsync self-guards on a non-empty title and persists to the DB;
	// nil eventBus is fine (IM has no live stream — the sidebar reloads it).
	if session.Title == "" && strings.TrimSpace(query) != "" && resendCommand(msg) == "" {
		// Copy the session: the async title goroutine writes Title while the QA
		// worker below shares the same *session.
		sessionForTitle := *session
		titleModelID := ""
		if customAgent != nil && customAgent.Config.ModelID != "" {
			titleModelID = customAgent.Config.ModelID
		}
		s.sessionService.GenerateTitleAsync(sessionCtx, &sessionForTitle, query, titleModelID, nil)
	}

	// Freeze the request before the worker can mutate its agent config.
	// Rejected turns must leave the previous conversation defaults intact.
	lastState := buildIMLastRequestState(agentID, customAgent, nil)

	// Opt-in safe mid-turn steer (Octo send_mode == "steer" only).
	// Eligible plain-text follow-ups from the exact same verified sender & route
	// merge into the active pure-generation turn after inbox & live-auth checks;
	// anything ineligible falls back cleanly to FIFO lane queueing below.
	if channel.isOcto() && channel.octoSendMode() == OctoSendModeSteer && followup == nil {
		steered, steerErr := s.trySteerActiveTurn(sessionCtx, adapter, channel, msg, session, scope, commandText, teamCommand)
		if steerErr != nil {
			return steerErr
		}
		if steered {
			return nil
		}
	}

	// 5. Enqueue the QA request into the bounded worker pool.
	// The worker pool controls LLM concurrency and provides backpressure.
	// The task lifecycle is independent from the channel connection, HTTP
	// callback or progress-card observer. Values (identity, scope, approval
	// bindings) stay with the task; explicit /stop, a real deadline, lease loss
	// and outstanding authorization checks still cancel it.
	qaCtx, qaCancel := imTaskContext(sessionCtx)
	userKey := makeUserKey(channelID, msg.UserID, msg.ChatID, threadID)

	req := &qaRequest{
		ctx:               qaCtx,
		cancel:            qaCancel,
		msg:               msg,
		session:           session,
		agent:             customAgent,
		adapter:           adapter,
		channel:           channel,
		channelID:         channelID,
		scope:             scope,
		octoBinding:       binding,
		teamFollowup:      followup,
		sessionIdleNotice: formatOctoSessionIdleNotice(channel.Locale, msg.octoSessionIdleRotatedTTL),
		tenant:            tenant,
		userKey:           userKey,
	}
	if binding != nil && binding.teamOrigin() {
		policy := OctoTeamPolicyFor(channel)
		if live, liveErr := binding.liveChannel(sessionCtx); liveErr == nil && live != nil {
			policy = OctoTeamPolicyFor(live)
		}
		if _, refErr := s.ensureOctoTaskRef(sessionCtx, binding, policy); refErr != nil && !errors.Is(refErr, errOctoTaskStorageMissing) {
			qaCancel()
			logger.Warnf(ctx, "[IM] Unable to persist Octo task reference")
			_ = adapter.SendReply(ctx, msg, &ReplyMessage{
				Content: "暂时无法保存任务记录，请稍后重试。",
				IsFinal: true,
			})
			return nil
		}
	}

	pos, enqueueErr := s.qaQueue.Enqueue(req)
	if enqueueErr != nil {
		qaCancel()
		suppressReply := false
		if binding != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(sessionCtx), 5*time.Second)
			suppressReply = s.discardQueuedOctoTask(cleanup, binding, "enqueue_rejected")
			cancel()
		}
		logger.Warnf(ctx, "[IM] Queue rejected: user=%s reason=%v", msg.UserID, enqueueErr)
		if !suppressReply {
			_ = adapter.SendReply(ctx, msg, &ReplyMessage{
				Content: "当前排队人数较多，请稍后再试。",
				IsFinal: true,
			})
		}
		return nil
	}
	if binding != nil {
		// Keep the handler-owned context: the worker installs task-scoped values
		// on req.ctx as soon as it dequeues the request.
		s.startQueuedOctoTaskHeartbeat(qaCtx, binding)
	}

	s.persistIMLastRequestState(sessionCtx, session.ID, lastState)

	if pos > 0 && channel.shouldNotifyQueue() {
		logger.Infof(ctx, "[IM] Enqueued: user=%s pos=%d depth=%d", msg.UserID, pos, s.qaQueue.Metrics().Depth)
		// In multi-instance mode the local queue position does not reflect global
		// depth, so use a generic "queued" hint instead of an exact number.
		queueMsg := fmt.Sprintf("收到，前面还有 %d 条消息在处理，请稍候 ⏳", pos)
		if s.redis != nil {
			queueMsg = "收到，当前排队中，请稍候 ⏳"
		}
		_ = adapter.SendReply(ctx, msg, &ReplyMessage{
			Content: queueMsg,
			IsFinal: true,
		})
	} else {
		logger.Infof(ctx, "[IM] Enqueued: user=%s pos=0 (immediate)", msg.UserID)
	}

	return nil
}

func emptyIncomingMessageReply(msg *IncomingMessage) (string, bool) {
	if msg == nil || strings.TrimSpace(imQuestionText(msg)) != "" {
		return "", false
	}
	// Image/file events are allowed to arrive without a caption. Do not depend
	// on fileMessageQAContent having already filled Content — a later reorder
	// of HandleMessage must not reject attachments.
	hasAttachment := msg.MessageType == MessageTypeFile ||
		msg.MessageType == MessageTypeImage ||
		strings.TrimSpace(msg.FileKey) != "" ||
		(msg.Quote != nil && strings.TrimSpace(msg.Quote.FileKey) != "")
	if hasAttachment {
		return "", false
	}
	rawType := ""
	if msg.Extra != nil {
		rawType = strings.ToLower(strings.TrimSpace(msg.Extra["raw_msgtype"]))
	}
	if hint, ok := msg.platformEmptyHint(rawType); ok {
		return hint, true
	}
	switch rawType {
	case "audio":
		return "未能识别这条语音中的文字内容。请改用纯文本发送，或再说一遍。", true
	case "video":
		return "暂不支持视频消息。请改用纯文本发送；图片或文件请单独发送。", true
	default:
		return "未能识别这条消息中的文字内容。请改用纯文本发送；图片或文件请单独发送。", true
	}
}

// handleCommand executes a slash-command and sends the result back to the user.
// It also handles side effects (ActionClear, ActionStop).
func (s *Service) handleCommand(
	ctx context.Context,
	cmd Command,
	args []string,
	msg *IncomingMessage,
	adapter Adapter,
	channel *IMChannel,
	channelSession *ChannelSession,
	customAgent *types.CustomAgent,
) error {
	agentName := ""
	if customAgent != nil {
		agentName = customAgent.Name
	}

	cmdCtx := &CommandContext{
		Incoming:          msg,
		Session:           channelSession,
		TenantID:          channel.TenantID,
		AgentName:         agentName,
		CustomAgent:       customAgent,
		ChannelOutputMode: channel.OutputMode,
	}

	result, err := cmd.Execute(ctx, cmdCtx, args)
	if err != nil {
		logger.Errorf(ctx, "[IM] Command /%s error: %v", cmd.Name(), err)
		_ = adapter.SendReply(ctx, msg, &ReplyMessage{
			Content: "抱歉，执行指令时出现了异常，请稍后再试。",
			IsFinal: true,
		})
		return err
	}

	// Handle service-level side effects.
	switch result.Action {
	case ActionClear:
		// Soft-delete the current ChannelSession so the next IM message
		// starts a completely fresh WeKnora session. Conversation history
		// is keyed by session ID and rebuilt from DB on demand, so no
		// separate cache invalidation step is needed.
		if channelSession == nil || channelSession.UserID != msg.UserID ||
			(!channel.isOcto() && channelSession.ThreadID != "") {
			result.Content = "无法切换共享会话，请在个人会话中使用该指令。"
			break
		}
		q := s.db.WithContext(ctx).Where("id = ? AND tenant_id = ? AND session_id = ? AND user_id = ? AND chat_id = ? AND platform = ?",
			channelSession.ID, channel.TenantID, channelSession.SessionID, msg.UserID, msg.ChatID, string(msg.Platform))
		if channel.isOcto() {
			q = q.Where("im_channel_id = ?", channel.ID)
		}
		updated := q.Delete(&ChannelSession{})
		if updated.Error != nil || updated.RowsAffected != 1 {
			logger.Warnf(ctx, "[IM] Cannot confirm channel session reset: rows=%d error=%v", updated.RowsAffected, updated.Error)
			result.Content = "未能确认会话切换成功，请稍后核实。"
		} else {
			clearThreadID := ""
			if channel.SessionMode == string(SessionModeThread) {
				clearThreadID = msg.ThreadID
			}
			clearKey := makeUserKey(channel.ID, msg.UserID, msg.ChatID, clearThreadID)
			if s.cancelClearedSessionTasks(ctx, channel, msg, channelSession, clearKey) {
				result.Content += " 原会话中仍在运行的任务已请求中止。"
			}
		}
	case ActionStop, actionStatus:
		stopThreadID := ""
		if channel.SessionMode == string(SessionModeThread) {
			stopThreadID = msg.ThreadID
		}
		inflightKey := makeUserKey(channel.ID, msg.UserID, msg.ChatID, stopThreadID)

		// 1. Try local cancel: remove from queue or cancel in-flight.
		var localSessionID, localMessageID string
		if channel.isOcto() || result.Action == actionStatus {
			state := s.commandTask(ctx, inflightKey, channelSession, result.Action == ActionStop)
			result.Content = state
			break
		}
		localStopped := s.qaQueue.Remove(inflightKey)
		if localStopped {
			logger.Infof(ctx, "[IM] Cancelled queued QA: key=%s", inflightKey)
		} else if raw, loaded := s.inflight.LoadAndDelete(inflightKey); loaded {
			e := raw.(*inflightEntry)
			e.cancel()
			localStopped = true
			if target := e.target.Load(); target != nil {
				localSessionID = target.sessionID
				localMessageID = target.assistantMessageID
			}
			logger.Infof(ctx, "[IM] Cancelled in-flight QA: key=%s", inflightKey)
		}

		// 2. Write stop event to StreamManager (same as web StopSession).
		//    For local stop with known IDs, write directly.
		//    For cross-instance, look up Redis inflight mapping to get IDs.
		sessionID, messageID := localSessionID, localMessageID
		if !localStopped && (sessionID == "" || messageID == "") {
			// Try cross-instance lookup.
			sessionID, messageID, _ = s.loadInflightMapping(ctx, inflightKey)
		}
		if sessionID != "" && messageID != "" {
			_ = s.writeStopEvent(ctx, sessionID, messageID)
			logger.Infof(ctx, "[IM] Wrote stop event to StreamManager: session=%s message=%s", sessionID, messageID)
		}

		// A fallback marker is only for a remote request without an assistant
		// message. Leaving one after a targeted stop would cancel a follow-up.
		if s.redis != nil && !localStopped && sessionID == "" {
			s.redis.Set(ctx, RedisKeyStop+inflightKey, "1", stopMarkerTTL)
		}

		if !localStopped && sessionID == "" {
			logger.Infof(ctx, "[IM] Set cross-instance stop marker (no inflight found): key=%s", inflightKey)
		}
	}

	// Send the command reply, respecting the configured output mode.
	sent := false
	if channel.OutputMode != "full" {
		if streamer, ok := adapter.(StreamSender); ok {
			if err := s.sendStreamReply(ctx, msg, streamer, result.Content); err != nil {
				logger.Warnf(ctx, "[IM] Stream reply for command /%s failed, falling back: %v", cmd.Name(), err)
			} else {
				sent = true
			}
		}
	}
	if !sent {
		_ = adapter.SendReply(ctx, msg, &ReplyMessage{
			Content: result.Content,
			IsFinal: true,
		})
	}

	logger.Infof(ctx, "[IM] Command /%s executed: channel=%s user=%s action=%d",
		cmd.Name(), channel.ID, msg.UserID, result.Action)
	return nil
}

func isSessionNotFound(err error) bool {
	return errors.Is(err, apperrors.ErrSessionNotFound) || errors.Is(err, gorm.ErrRecordNotFound)
}

// resolveSession dispatches to the appropriate session resolution strategy
// based on the channel's session mode.
func (s *Service) resolveSession(ctx context.Context, msg *IncomingMessage, tenantID uint64, agentID string, imChannelID string, sessionMode string) (*ChannelSession, error) {
	if msg != nil && msg.Platform == platformOcto {
		ctx = types.WithOctoSessionCreation(ctx)
	}
	switch SessionMode(sessionMode) {
	case SessionModeThread:
		return s.resolveThreadSession(ctx, msg, tenantID, agentID, imChannelID)
	default: // SessionModeUser
		return s.resolveUserSession(ctx, msg, tenantID, agentID, imChannelID)
	}
}

// buildUserSessionTitle produces a human-distinguishable title for a user-mode
// IM session. Platform adapters only surface ChatID, not a readable chat name,
// so we fall back to short ID suffixes to keep group/DM sessions visually distinct.
// Platform prefix is intentionally omitted — the UI renders a platform icon badge
// alongside the title, so the `[feishu]` prefix would be redundant clutter.
func buildUserSessionTitle(msg *IncomingMessage) string {
	var b strings.Builder
	if msg.UserName != "" {
		b.WriteString(msg.UserName)
	} else if msg.UserID != "" {
		b.WriteString("user ")
		b.WriteString(shortID(msg.UserID))
	} else {
		b.WriteString("user")
	}
	if msg.ChatType == ChatTypeGroup && msg.ChatID != "" {
		fmt.Fprintf(&b, " · group %s", shortID(msg.ChatID))
	} else if msg.ChatType == ChatTypeDirect {
		b.WriteString(" · dm")
	}
	return b.String()
}

// buildThreadSessionTitle produces a title for a thread-mode IM session.
// In thread mode different users can share one session, so the user name is
// omitted and chat/thread IDs carry the distinguishing information.
// Platform prefix is omitted for the same reason as buildUserSessionTitle.
func buildThreadSessionTitle(msg *IncomingMessage) string {
	var b strings.Builder
	if msg.ChatID != "" {
		fmt.Fprintf(&b, "chat %s · ", shortID(msg.ChatID))
	}
	b.WriteString("thread ")
	b.WriteString(shortID(msg.ThreadID))
	return b.String()
}

// shortID returns the last 8 characters of id, or id itself when shorter.
// Used to keep long platform IDs readable inside titles without losing uniqueness.
func shortID(id string) string {
	if len(id) > 8 {
		return id[len(id)-8:]
	}
	return id
}

// imInitialSessionTitle picks a new IM session's starting title: "" when the
// message has text to summarise (so it gets a content-based title later, like
// web chats), otherwise the IM identity title so the row is never blank.
func imInitialSessionTitle(msg *IncomingMessage, identityTitle func(*IncomingMessage) string) string {
	if strings.TrimSpace(imQuestionText(msg)) != "" {
		return ""
	}
	return identityTitle(msg)
}

// resolveUserSession finds or creates a ChannelSession keyed by (platform, user_id, chat_id, tenant_id, agent_id).
// Non-Octo user sessions have no thread ID. Octo keys sessions by bot channel instead.
//
// Invariant: a cache miss creates a brand-new session — we never attach a second
// mapping to an existing session. The session-list source filter (repository
// QueryPaged) relies on this one-mapping-per-session property; if this ever
// re-maps an existing session, that JOIN needs a one-row-per-session guard.
func (s *Service) resolveUserSession(ctx context.Context, msg *IncomingMessage, tenantID uint64, agentID string, imChannelID string) (*ChannelSession, error) {
	if msg.Platform != platformOcto {
		return s.resolveNonOctoSession(ctx, msg, tenantID, agentID, imChannelID, "")
	}
	if msg.hasOctoIdentity() {
		return s.resolveOctoIdentitySession(ctx, msg, tenantID, agentID, imChannelID)
	}
	var cs ChannelSession
	lookup := func() *gorm.DB {
		query := s.db.WithContext(ctx).Where(
			"platform = ? AND user_id = ? AND chat_id = ? AND tenant_id = ? AND agent_id = ? AND deleted_at IS NULL",
			string(msg.Platform), msg.UserID, msg.ChatID, tenantID, agentID)
		return msg.Platform.scopeUserSession(query, imChannelID)
	}
	result := lookup().First(&cs)

	if result.Error == nil {
		if sessionScopeMatches(&cs, msg.executionScope) {
			return &cs, nil
		}
		// Keep historical messages for audit, but never reattach a conversation
		// whose knowledge access was narrowed or revoked and reconfigured.
		if err := s.db.WithContext(ctx).Delete(&cs).Error; err != nil {
			return nil, err
		}
		result.Error = gorm.ErrRecordNotFound
	}

	if result.Error != gorm.ErrRecordNotFound {
		return nil, fmt.Errorf("query channel session: %w", result.Error)
	}

	// Create a new WeKnora session. Start untitled when there's text to summarise
	// so it gets a content-based title after the first message (see HandleMessage);
	// fall back to the IM identity title otherwise.
	title := imInitialSessionTitle(msg, buildUserSessionTitle)

	newSession := &types.Session{
		TenantID:    tenantID,
		Title:       title,
		Description: fmt.Sprintf("Auto-created from %s IM integration", msg.Platform),
	}

	createdSession, err := s.sessionService.CreateSession(ctx, newSession)
	if err != nil {
		return nil, fmt.Errorf("create session: %w", err)
	}

	// Create the channel-session mapping; use a unique constraint fallback
	// to handle concurrent creation attempts for the same channel.
	cs = ChannelSession{
		Platform:    string(msg.Platform),
		UserID:      msg.UserID,
		ChatID:      msg.ChatID,
		SessionID:   createdSession.ID,
		TenantID:    tenantID,
		AgentID:     agentID,
		IMChannelID: imChannelID,
		Metadata:    sessionScopeMetadata(msg.executionScope),
	}
	if err := s.db.Create(&cs).Error; err != nil {
		if delErr := s.db.Where("id = ?", createdSession.ID).Delete(createdSession).Error; delErr != nil {
			logger.Warnf(ctx, "[IM] Failed to clean up orphaned session %s: %v", createdSession.ID, delErr)
		}
		var existing ChannelSession
		if findErr := lookup().First(&existing).Error; findErr != nil {
			return nil, fmt.Errorf("create channel session: %w (lookup fallback: %v)", err, findErr)
		}
		if !sessionScopeMatches(&existing, msg.executionScope) {
			return nil, ErrScopeDenied
		}
		return &existing, nil
	}

	logger.Infof(ctx, "[IM] Created new session mapping: channel=%s/%s/%s -> session=%s",
		msg.Platform, msg.UserID, msg.ChatID, createdSession.ID)

	return &cs, nil
}

// resolveThreadSession finds or creates a ChannelSession keyed by (platform, chat_id, thread_id, tenant_id, agent_id).
// In thread mode, each message thread gets its own session. Multiple users in the
// same thread share the same session. Top-level messages use their own ID as
// ThreadID, creating a new session per top-level message.
func (s *Service) resolveThreadSession(ctx context.Context, msg *IncomingMessage, tenantID uint64, agentID string, imChannelID string) (*ChannelSession, error) {
	if msg.Platform == platformOcto {
		// Native Octo admission requires a per-user identity, never a thread.
		return nil, ErrScopeDenied
	}
	return s.resolveNonOctoSession(ctx, msg, tenantID, agentID, imChannelID, msg.ThreadID)
}

// resolveNonOctoSession applies the same checks in both directions when
// user mode and an empty thread ID address the same per-user mapping.
func (s *Service) resolveNonOctoSession(ctx context.Context, msg *IncomingMessage, tenantID uint64, agentID, imChannelID, threadID string) (*ChannelSession, error) {
	// Both unique indexes omit im_channel_id. Check the owner of a
	// matching tuple, including the winner of a concurrent insert. Another
	// bot's mapping must never be reused or archived by this request.
	lookup := func() (*ChannelSession, error) {
		var row ChannelSession
		query := s.db.WithContext(ctx).Where(
			"platform = ? AND chat_id = ? AND tenant_id = ? AND agent_id = ? AND deleted_at IS NULL",
			string(msg.Platform), msg.ChatID, tenantID, agentID,
		)
		if threadID == "" {
			query = msg.Platform.scopeUserSession(query.Where("user_id = ?", msg.UserID), imChannelID)
		} else {
			query = query.Where("thread_id = ?", threadID)
		}
		if err := query.First(&row).Error; err != nil {
			return nil, err
		}
		if row.IMChannelID != imChannelID || row.Status != "active" {
			return nil, ErrScopeDenied
		}
		if msg.executionScope == nil && len(row.Metadata) != 0 {
			// A channel that lost its authorizer cannot inherit scoped history.
			var meta map[string]json.RawMessage
			if json.Unmarshal(row.Metadata, &meta) != nil || meta["execution_scope"] != nil {
				return nil, ErrScopeDenied
			}
		}
		return &row, nil
	}
	previous, err := lookup()
	if err == nil {
		if sessionScopeMatches(previous, msg.executionScope) {
			return previous, nil
		}
		// A new scope starts a new session. Retain the prior messages and
		// archive only this exact mapping, not a concurrent replacement.
		removed := s.db.WithContext(ctx).Where(
			"tenant_id = ? AND im_channel_id = ? AND session_id = ? AND status = ?",
			tenantID, imChannelID, previous.SessionID, "active",
		).Delete(previous)
		if removed.Error != nil {
			return nil, removed.Error
		}
		if removed.RowsAffected != 1 {
			return nil, ErrScopeDenied
		}
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, fmt.Errorf("query channel session: %w", err)
	}

	// Start untitled when there's text to summarise so it gets a content-based
	// title after the first message; fall back to the chat/thread identity title.
	identityTitle := buildThreadSessionTitle
	description := fmt.Sprintf("Thread-based session from %s IM", msg.Platform)
	if threadID == "" {
		identityTitle = buildUserSessionTitle
		description = fmt.Sprintf("Auto-created from %s IM integration", msg.Platform)
	}
	newSession := &types.Session{TenantID: tenantID, Title: imInitialSessionTitle(msg, identityTitle), Description: description}

	createdSession, err := s.sessionService.CreateSession(ctx, newSession)
	if err != nil {
		return nil, fmt.Errorf("create session: %w", err)
	}

	cs := ChannelSession{
		Platform:    string(msg.Platform),
		UserID:      msg.UserID, // record the first creator
		ChatID:      msg.ChatID,
		ThreadID:    threadID,
		SessionID:   createdSession.ID,
		TenantID:    tenantID,
		AgentID:     agentID,
		IMChannelID: imChannelID,
		Metadata:    sessionScopeMetadata(msg.executionScope),
	}

	if err := s.db.WithContext(ctx).Create(&cs).Error; err != nil {
		// Unique constraint fallback for concurrent creation.
		if delErr := s.db.Where("id = ? AND tenant_id = ? AND NOT EXISTS (SELECT 1 FROM im_channel_sessions WHERE session_id = ? AND deleted_at IS NULL)", createdSession.ID, tenantID, createdSession.ID).Delete(createdSession).Error; delErr != nil {
			logger.Warnf(ctx, "[IM] Failed to clean up orphaned session %s: %v", createdSession.ID, delErr)
		}
		existing, findErr := lookup()
		if findErr != nil {
			return nil, fmt.Errorf("create channel session: %w (lookup fallback: %w)", err, findErr)
		}
		if !sessionScopeMatches(existing, msg.executionScope) {
			return nil, ErrScopeDenied
		}
		return existing, nil
	}

	logger.Infof(ctx, "[IM] Created new channel session: platform=%s thread=%s chat=%s -> session=%s",
		msg.Platform, threadID, msg.ChatID, createdSession.ID)
	return &cs, nil
}

func (s *Service) cancelClearedSessionTasks(
	ctx context.Context,
	channel *IMChannel,
	msg *IncomingMessage,
	session *ChannelSession,
	inflightKey string,
) bool {
	if s == nil || channel == nil || msg == nil || session == nil || session.SessionID == "" {
		return false
	}
	cancelled := false
	if channel.isOcto() && s.db != nil {
		now := s.octoTaskNow()
		var taskIDs []string
		_ = s.db.WithContext(ctx).Model(&OctoTaskRef{}).
			Where("tenant_id = ? AND channel_id = ? AND session_id = ? AND channel_session_id = ? AND owner_user_id = ?",
				channel.TenantID, channel.ID, session.SessionID, session.ID, msg.UserID).
			Where("state IN ? AND stop_requested_at IS NULL",
				[]string{octoTaskStateQueued, octoTaskStateRunning, octoTaskStateWaiting}).
			Pluck("task_id", &taskIDs).Error
		res := s.db.WithContext(ctx).Model(&OctoTaskRef{}).
			Where("tenant_id = ? AND channel_id = ? AND session_id = ? AND channel_session_id = ? AND owner_user_id = ?",
				channel.TenantID, channel.ID, session.SessionID, session.ID, msg.UserID).
			Where("state IN ? AND stop_requested_at IS NULL",
				[]string{octoTaskStateQueued, octoTaskStateRunning, octoTaskStateWaiting}).
			Updates(map[string]any{
				"stop_requested_at": now,
				"state":             octoTaskStateStopping,
				"stage":             octoStageStopping,
				"blocked_reason":    "",
				"control_version":   gorm.Expr("control_version + 1"),
				"updated_at":        now,
			})
		if res.Error != nil && !isOctoTaskStorageMissing(res.Error) {
			logger.Warnf(ctx, "[IM] Failed to mark cleared session tasks stopping: session=%s error=%v",
				session.SessionID, res.Error)
		} else if res.RowsAffected > 0 {
			cancelled = true
			for _, taskID := range taskIDs {
				s.notifyOctoTaskStop(ctx, taskID)
			}
		}
	}
	if s.localTurnLocks.cancelWaiters(imTurnKey(&types.Session{ID: session.SessionID, TenantID: channel.TenantID})) {
		cancelled = true
	}
	if s.qaQueue != nil && s.qaQueue.removeSession(inflightKey, session.SessionID) {
		cancelled = true
	}
	if raw, loaded := s.inflight.Load(inflightKey); loaded {
		active := raw.(*inflightEntry)
		if active.sessionID == session.SessionID && s.inflight.CompareAndDelete(inflightKey, active) {
			active.cancel()
			if target := active.target.Load(); target != nil {
				_ = s.writeStopEvent(ctx, target.sessionID, target.assistantMessageID)
			}
			cancelled = true
		}
	}
	if remoteSession, remoteMsg, remote := s.loadInflightMapping(ctx, inflightKey); remote &&
		remoteSession == session.SessionID && remoteMsg != "" {
		if err := s.writeStopEvent(ctx, remoteSession, remoteMsg); err == nil {
			cancelled = true
		}
	}
	return cancelled
}

// ── Agent tool call progress formatting ──────────────────────────────
// These helpers format tool-call / tool-result events as Markdown text
// that is injected into the streaming reply so IM users can see the
// agent's reasoning process in real-time.
// ─────────────────────────────────────────────────────────────────────
