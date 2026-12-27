import { applyFinalArtifactContent } from '@/utils/finalArtifactContent'
import { emitAssistantDataChange } from '@/utils/assistantDataChange'
import { getCurrentScope, nextTick, onScopeDispose } from 'vue'
import { useI18n } from 'vue-i18n'
import { applyMessageCreatedAt, bindServerTurnTimestamps, ensureMessageCreatedAt } from '@/utils/messageTimestamp'
import { isInterruptedTurn, expandSteerForksInHistory, persistedAssistantId, forkAfterInjectedUser, resetSteerTurnForReplay } from '@/utils/steerStreamFork'
import { createStreamChunkBuffer } from './chatStream/streamChunkBuffer.ts'
import {
  consolidateCollaborationStatus,
  hydrateHistoryMessage,
  isAwaitingInput,
  isPromptCard,
  mergeCollaborationStatus,
  pendingPromptEvents,
  recomposeAgentAnswer,
  shouldRenderAssistantMessage,
  shouldShowGlobalTypingIndicator,
} from './chatStream/historyRebuilder.ts'
import {
  abandonPendingPrompts,
  applyAgentCompleteChunk,
  applyCollaborationStatusChunk,
  applyInjectedUserMessage,
  applyKnowledgeReferencesEvent,
  applyNonAgentStreamChunk,
  applyProgressChunk,
  applyPromptOrApprovalChunk,
  applyThinkingChunk,
  applyToolCallChunk,
  applyToolResultOrErrorChunk,
  applyUsedMemoriesEvent,
  ensureAgentMessageShellOn,
  findLastMessageInList,
  getOrUpdateTurnIndex,
  getTrailingIncompleteAssistantInList,
  markAssistantStopped,
  prepareResumedMessageState,
  resolveActiveAssistantMessageInList,
  settleTurnRows,
} from './chatStream/eventHandlers.ts'
import type {
  ChatMessage,
  ChatStreamChunk,
  ChatTimelineEvent,
  CollaborationStatus,
  CollaborationTaskStatus,
  MemoryRecalledStreamEvent,
  MessageUpdatePayload,
  ReferencesStreamEvent,
  TurnIndex,
  UseChatStreamHandlerOptions,
} from './chatStream/types.ts'

export type {
  ChatMessage, ChatStreamChunk, ChatTimelineEvent, CollaborationStatus,
  CollaborationTaskStatus, MessageUpdatePayload, UseChatStreamHandlerOptions,
}

export { mergeCollaborationStatus, isPromptCard, isInterruptedTurn, isAwaitingInput, pendingPromptEvents }

export function useChatStreamHandler(options: UseChatStreamHandlerOptions) {
  const { t } = useI18n()
  const {
    messagesList, loading, isReplying, currentAssistantMessageId, fullContent,
    isAgentStreamSession, scrollToBottom, onReplyComplete, onTurnComplete, onError,
    preserveIncompleteStreamReactive = false, isFirstEnter, scrollContainer,
    onAfterMsgList, onAgentQuery, onMessageCreated, onMessageUpdated,
    onAgentAnswerDone, onAgentChunkBound, onUserMessageInjected, onGenerationStopped,
    debug = false,
  } = options

  const emitMessageCreated = (message: ChatMessage) => {
    ensureMessageCreatedAt(message)
    onMessageCreated?.(message)
  }

  const emitMessageUpdated = (message: ChatMessage, payload?: MessageUpdatePayload) => {
    if (payload) applyMessageCreatedAt(message, payload.created_at)
    onMessageUpdated?.(message, payload)
  }

  const log = (...args: unknown[]) => {
    if (debug) console.log(...args)
  }

  const chunkBuffer = createStreamChunkBuffer({
    onScroll: (force) => scrollToBottom(force),
  })
  if (getCurrentScope?.()) {
    onScopeDispose?.(() => chunkBuffer.dispose())
  }

  const findLastMessage = (predicate: (item: ChatMessage) => boolean) =>
    findLastMessageInList(messagesList, predicate)

  const getTrailingIncompleteAssistant = () =>
    getTrailingIncompleteAssistantInList(messagesList)

  const prepareForNewOutgoingMessage = () => {
    chunkBuffer.flush()
    clearReplaySegments()
    for (const msg of messagesList) {
      if (msg.role === 'assistant' && !msg.is_completed && !isInterruptedTurn(msg)) {
        markAssistantStopped(msg)
      }
      if (msg.role === 'assistant' && isAwaitingInput(msg)) abandonPendingPrompts(msg)
    }
    fullContent.value = ''
    currentAssistantMessageId.value = ''
  }

  const markInFlightAssistantStopped = (messageId?: string) => {
    chunkBuffer.flush()
    let target: ChatMessage | undefined
    if (messageId) {
      target = messagesList.find(
        (m) =>
          m.role === 'assistant' &&
          (m.id === messageId ||
            m.assistant_message_id === messageId ||
            m.request_id === messageId),
      )
    }
    if (!target) target = getTrailingIncompleteAssistant() || findLastMessage(m => m.role === 'assistant')
    if (target && !isInterruptedTurn(target)) {
      const cancelled = isAgentStreamSession() && !isAwaitingInput(target)
      markAssistantStopped(target)
      settleTurnRows(messagesList, target, cancelled ? 'cancelled' : '')
    }
    fullContent.value = ''
  }

  const replaySegments = new Map<string, ChatMessage>()
  let turnIndex: TurnIndex | undefined
  const clearReplaySegments = () => {
    replaySegments.clear()
    turnIndex = undefined
  }
  const turnEvents = (message: ChatMessage) => {
    turnIndex = getOrUpdateTurnIndex(turnIndex, message, messagesList)
    return turnIndex
  }

  const finishStreamError = () => {
    chunkBuffer.flush()
    const id = currentAssistantMessageId.value
    const message = id
      ? findLastMessage(m => m.role === 'assistant' && persistedAssistantId(m) === id)
      : getTrailingIncompleteAssistant()
    if (message && !isAwaitingInput(message) && !isInterruptedTurn(message)) {
      message.is_completed = true
      message.thinking = false
      message.artifactsCollecting = false
    }
    clearReplaySegments()
    loading.value = false
    isReplying.value = false
    currentAssistantMessageId.value = ''
    fullContent.value = ''
  }

  const resolveActiveAssistantMessage = (data: ChatStreamChunk) =>
    resolveActiveAssistantMessageInList(messagesList, replaySegments, currentAssistantMessageId.value, data)

  const ensureAgentMessageShell = (message: ChatMessage, requestId?: string) =>
    ensureAgentMessageShellOn(message, isAgentStreamSession, requestId)

  const applyKnowledgeReferences = (data: ReferencesStreamEvent) =>
    applyKnowledgeReferencesEvent(data, {
      messagesList, replaySegments, currentAssistantMessageId, loading,
      isAgentStreamSession, emitMessageCreated, emitMessageUpdated, onAgentChunkBound, log,
    })

  const applyUsedMemories = (data: MemoryRecalledStreamEvent) =>
    applyUsedMemoriesEvent(data, {
      messagesList, replaySegments, currentAssistantMessageId, emitMessageUpdated, log,
    })

  const prepareResumedMessage = (message: ChatMessage, pendingId: string) => {
    chunkBuffer.flush()
    prepareResumedMessageState(message, pendingId)
  }

  const handleMsgList = async (
    data: ChatMessage[],
    isScrollType = false,
    newScrollHeight?: number,
  ) => {
    const existingIds = new Set(messagesList.map((m) => m.id).filter(Boolean))
    const processed: ChatMessage[] = []
    for (const raw of data) {
      if (raw.id && existingIds.has(raw.id)) continue
      if (raw.id) existingIds.add(raw.id)
      processed.push(hydrateHistoryMessage(raw, preserveIncompleteStreamReactive, isAgentStreamSession))
    }
    if (processed.length > 0) {
      if (isScrollType) {
        for (let i = processed.length - 1; i >= 0; i--) messagesList.unshift(processed[i])
        const expanded = expandSteerForksInHistory([...messagesList])
        messagesList.splice(0, messagesList.length, ...expanded)
      } else {
        messagesList.push(...expandSteerForksInHistory(processed))
      }
      consolidateCollaborationStatus(messagesList)
    }
    if (isFirstEnter?.value) {
      scrollToBottom(true)
    } else if (isScrollType && scrollContainer?.value && typeof newScrollHeight === 'number') {
      nextTick(() => {
        if (!scrollContainer.value) return
        scrollContainer.value.scrollTop = scrollContainer.value.scrollHeight - newScrollHeight
      })
    }
    if (onAfterMsgList) await onAfterMsgList()
  }

  const reportError = (errorMsg: string) => {
    clearReplaySegments()
    onError?.(errorMsg)
  }

  const handleAgentChunk = (data: ChatStreamChunk) => {
    const dataId = data.id
    let message = resolveActiveAssistantMessage(data)
    if (isInterruptedTurn(message)) return
    let created = false

    if (data.response_type === 'collaboration_status' || data.response_type === 'progress') {
      const matchesRequest = message && dataId && (message.request_id === dataId || message.id === dataId)
      const matchesAssistant = message && data.assistant_message_id &&
        persistedAssistantId(message) === data.assistant_message_id &&
        (!dataId || !message.request_id || message.request_id === dataId)
      if (!matchesRequest && !matchesAssistant) return
    }

    if (message?.role === 'user') message = undefined

    if (!message) {
      if (
        data.response_type === 'work_event' ||
        data.response_type === 'work_started' ||
        data.response_type === 'work_finished'
      ) {
        return
      }
      const newMsg: ChatMessage = {
        id: dataId, request_id: dataId, role: 'assistant', content: '',
        isAgentMode: true, isRagMode: !isAgentStreamSession(),
        agentEventStream: [], _eventMap: new Map(), knowledge_references: [],
      }
      messagesList.push(newMsg)
      emitMessageCreated(newMsg)
      loading.value = false
      scrollToBottom(true)
      message = newMsg
      created = true
    } else {
      onAgentChunkBound?.(message, false)
    }

    if (created) onAgentChunkBound?.(message, true)

    ensureAgentMessageShell(message, dataId)
    applyMessageCreatedAt(message, data.created_at)

    if (
      loading.value &&
      ['thinking', 'progress', 'answer', 'tool_call', 'tool_approval_required', 'agent_prompt_required']
        .includes(String(data.response_type || ''))
    ) {
      log('[Agent Chunk] Closing loading for continued stream')
      loading.value = false
    }

    const isBufferedTextDelta =
      (data.response_type === 'thinking' && !data.done) ||
      (data.response_type === 'answer' &&
        !data.done &&
        !data.data?.replace &&
        !data.data?.truncated &&
        !data.data?.is_fallback)

    if (!isBufferedTextDelta) chunkBuffer.flush()

    if (applyPromptOrApprovalChunk(message, data, turnEvents, options.onPageAction)) {
      chunkBuffer.scheduleScroll(false)
      return
    }

    switch (data.response_type) {
      case 'collaboration_status':
        applyCollaborationStatusChunk(message, data, messagesList)
        break
      case 'progress':
        applyProgressChunk(message, data, messagesList, fullContent, turnEvents)
        break
      case 'thinking':
        applyThinkingChunk(message, data, chunkBuffer.enqueue, log)
        break
      case 'context_compacted': {
        if (!message.agentEventStream) message.agentEventStream = []
        const d = data.data || {}
        message.agentEventStream.push({
          type: 'context_compacted', event_id: data.id || `compaction-${Date.now()}`,
          reason: d.reason, round: d.round, tokens_before: d.tokens_before, tokens_after: d.tokens_after,
          messages_before: d.messages_before, messages_after: d.messages_after,
          summary: d.summary, degraded: d.degraded, split_turn: d.split_turn,
        })
        break
      }
      case 'tool_call':
        applyToolCallChunk(message, data, fullContent, log)
        break
      case 'command_output': {
        const dataPayload = data.data
        const toolCallId = dataPayload?.tool_call_id
        if (!toolCallId) break
        const tool = message.agentEventStream?.find(
          event => event.type === 'tool_call' && event.tool_call_id === toolCallId,
        )
        if (tool?.pending && tool.tool_name === 'shell_exec' && !tool.command_output?.done) {
          tool.command_output = dataPayload
        }
        break
      }
      case 'work_event': {
        const inner = data.data?.inner
        if (inner?.response_type === 'command_output' && inner.data?.tool_call_id) {
          const toolCallId = inner.data.tool_call_id
          const tool = message.agentEventStream?.find(
            event => event.type === 'tool_call' && event.tool_call_id === toolCallId
              && (event.tool_name === 'shell_exec' || event.tool_name === 'shell_exec_async'),
          )
          if (tool) tool.command_output = { ...inner.data }
        }
        break
      }
      case 'work_started':
      case 'work_finished': {
        const event = data.data
        const workId = typeof event?.work_id === 'string' ? event.work_id : ''
        if (workId) {
          if (!message.background_work) message.background_work = {}
          message.background_work[workId] = {
            state: event?.state ?? 'running', title: event?.title, kind: event?.kind, payload: event?.payload,
          }
        }
        break
      }
      case 'tool_result':
      case 'error':
        applyToolResultOrErrorChunk(message, data, {
          messagesList, isAgentStreamSession, t, loading, isReplying, fullContent,
          currentAssistantMessageId, emitMessageUpdated, emitDataChange: emitAssistantDataChange, reportError, log,
        })
        break
      case 'answer': {
        message.thinking = false
        const dataPayload = data.data
        const eventId = dataPayload?.event_id
        if (!message.agentEventStream) message.agentEventStream = []
        if (!message._eventMap) message._eventMap = new Map()
        const eventMap = message._eventMap
        const stream = message.agentEventStream

        let answerEvent = eventId
          ? eventMap.get(eventId)
          : stream.find((e) => e.type === 'answer' && !e.event_id)
        const replaceAnswer = dataPayload?.replace === true
        if (replaceAnswer && eventId) {
          const turnID = persistedAssistantId(message)
          for (const row of messagesList) {
            if (row.role !== 'assistant' || (row !== message && persistedAssistantId(row) !== turnID)) continue
            const events = (row.agentEventStream as ChatTimelineEvent[] | undefined) || []
            for (const prior of events) {
              if (prior.event_id !== eventId || !['answer', 'progress'].includes(String(prior.type))) continue
              prior.content = ''
              prior.done = true
            }
            if (row !== message) {
              row.agentEventStream = events.filter(e => e.event_id !== eventId || !['answer', 'progress'].includes(String(e.type)))
              row._eventMap?.delete(eventId)
            }
            row.content = recomposeAgentAnswer(row)
          }
          answerEvent = eventMap.get(eventId) || stream.find(e => e.event_id === eventId)
          if (answerEvent) {
            Object.assign(answerEvent, { type: 'answer', content: '', done: false, superseded: false })
            eventMap.set(eventId, answerEvent)
          }
        }
        if (!replaceAnswer && (answerEvent?.type === 'progress' ||
            (eventId && turnEvents(message).output.get(eventId)?.type === 'progress'))) break
        if (!answerEvent) {
          answerEvent = { type: 'answer', event_id: eventId, content: '', done: false }
          stream.push(answerEvent)
          if (eventId) eventMap.set(eventId, answerEvent)
        }
        if (replaceAnswer) answerEvent.protocol_replaced = true
        if (!replaceAnswer && !answerEvent.protocol_replaced && !answerEvent.content && message.content && String(message.content).trim()) {
          const hasLivePriorAnswer = stream.some(
            (e) => e !== answerEvent && e.type === 'answer' && !e.superseded && e.content && String(e.content).trim(),
          )
          if (!hasLivePriorAnswer) answerEvent.content = message.content
        }
        if (replaceAnswer) {
          answerEvent.content = String(data.content || '')
          message.content = recomposeAgentAnswer(message)
          fullContent.value = String(message.content || '')
        } else if (data.content) {
          const commitDelta = (delta: string) => {
            const appendTail = !answerEvent!.superseded && answerEvent!.content &&
              answerEvent === stream.at(-1) && message!.content === fullContent.value
            answerEvent!.content = String(answerEvent!.content || '') + delta
            message!.content = appendTail ? fullContent.value + delta : recomposeAgentAnswer(message!)
            fullContent.value = String(message!.content || '')
          }
          if (isBufferedTextDelta) {
            const msgKey = String(message.id || message.request_id || 'active')
            chunkBuffer.enqueue(`answer:${msgKey}:${eventId || ''}`, String(data.content), commitDelta)
          } else {
            commitDelta(String(data.content))
          }
        }
        if (dataPayload?.is_fallback) {
          answerEvent.is_fallback = true
          message.is_fallback = true
        }
        if (dataPayload?.truncated) {
          answerEvent.truncated = true
          message.truncated = true
        }
        if (data.done && !answerEvent.done) {
          answerEvent.done = true
          onAgentAnswerDone?.(message)
        }
        break
      }
      case 'artifacts_pending': {
        if (message.collaborationStatus?.no_files) break
        const pendingCount = Number(data.data?.count)
        message.artifactsCollecting = true
        if (Number.isFinite(pendingCount) && pendingCount > 0) message.artifactsPendingCount = pendingCount
        break
      }
      case 'user_message_injected': {
        applyInjectedUserMessage(message, data, {
          messagesList, replaySegments, forkAfterInjectedUser, emitMessageCreated,
          onAgentChunkBound, onUserMessageInjected,
          consolidateCollaborationStatus: () => consolidateCollaborationStatus(messagesList), log,
        })
        break
      }
      case 'complete':
        applyAgentCompleteChunk(message, data, {
          clearReplaySegments, loading, isReplying, fullContent,
          currentAssistantMessageId, onReplyComplete, onTurnComplete, log,
        })
        break
      case 'stop':
        log('[Agent] Stop event received')
        if (!message.agentEventStream) message.agentEventStream = []
        message.agentEventStream.push({
          type: 'stop', timestamp: Date.now(), reason: data.data?.reason || 'user_requested',
        })
        markInFlightAssistantStopped(persistedAssistantId(message))
        loading.value = false
        isReplying.value = false
        fullContent.value = ''
        currentAssistantMessageId.value = ''
        message.artifactsCollecting = false
        break
    }

    if (isBufferedTextDelta) chunkBuffer.scheduleScroll(false)
    else scrollToBottom()
  }

  const processStreamChunk = (data: ChatStreamChunk) => {
    log('[Agent Event Received]', {
      response_type: data.response_type, id: data.id, done: data.done,
      content_length: data.content?.length || 0,
      content_preview: data.content ? String(data.content).substring(0, 50) : '',
      data: data.data, session_id: data.session_id, assistant_message_id: data.assistant_message_id,
    })

    if (data.response_type === 'error' && data.data?.stage === 'message_persistence') {
      chunkBuffer.flush()
      const message = resolveActiveAssistantMessage(data)
      const errorMsg = String(data.content || t('chat.processError'))
      if (message) {
        message.persistence_error = errorMsg
        if (data.data.terminal === true) settleTurnRows(messagesList, message, 'failed')
        else message.is_completed = true
        message.thinking = false
        message.artifactsCollecting = false
        emitMessageUpdated(message)
      }
      loading.value = false
      isReplying.value = false
      fullContent.value = ''
      currentAssistantMessageId.value = ''
      if (data.id) replaySegments.delete(String(data.id))
      reportError(errorMsg)
      scrollToBottom()
      return
    }

    if (data.response_type === 'agent_query') {
      chunkBuffer.flush()
      replaySegments.clear()
      const resumeData = data.data || {}
      const replay = resetSteerTurnForReplay(messagesList, String(data.id || ''),
        String(resumeData.resume_pending_id || ''), String(resumeData.resume_tool_call_id || ''))
      if (replay) replaySegments.set(String(data.id), replay)
      if (data.id) {
        const earlyMsg = getTrailingIncompleteAssistant()
        if (earlyMsg && (!earlyMsg.request_id || earlyMsg.request_id === data.id)) earlyMsg.request_id = data.id
      }
      if (data.assistant_message_id) currentAssistantMessageId.value = data.assistant_message_id

      let existingMessage = replay || findLastMessage(
        (item) => item.role === 'assistant' &&
          (item.id === data.id || item.request_id === data.id ||
            (!!data.assistant_message_id && item.id === data.assistant_message_id)),
      )
      const created = !existingMessage
      if (!existingMessage) {
        const assistantId = data.assistant_message_id
        existingMessage = {
          id: assistantId || data.id, assistant_message_id: assistantId, request_id: data.id,
          role: 'assistant', content: '', isAgentMode: true, isRagMode: !isAgentStreamSession(),
          is_completed: false, agentEventStream: [], _eventMap: new Map(), _pendingToolCalls: new Map(),
          knowledge_references: [],
        }
        messagesList.push(existingMessage)
        emitMessageCreated(existingMessage)
        loading.value = false
        scrollToBottom(true)
      } else {
        ensureAgentMessageShell(existingMessage, data.id)
        if (data.assistant_message_id) {
          existingMessage.id = data.assistant_message_id
          existingMessage.assistant_message_id = data.assistant_message_id
        }
      }
      bindServerTurnTimestamps(
        messagesList,
        data.data || (data.created_at ? { created_at: data.created_at } : undefined),
        existingMessage,
      )
      onAgentQuery?.(data, existingMessage, created)
      return
    }

    const isAgentOnlyResponse =
      data.response_type === 'thinking' || data.response_type === 'progress' ||
      data.response_type === 'collaboration_status' || data.response_type === 'tool_call' ||
      data.response_type === 'tool_result' || data.response_type === 'command_output' ||
      data.response_type === 'work_event' || data.response_type === 'work_started' ||
      data.response_type === 'work_finished' || data.response_type === 'reflection' ||
      data.response_type === 'artifacts_pending' || data.response_type === 'context_compacted' ||
      data.response_type === 'user_message_injected' || data.response_type === 'run_suspended' ||
      data.response_type === 'run_resumed' || data.response_type === 'agent_prompt_required' ||
      data.response_type === 'agent_prompt_resolved' || data.response_type === 'tool_approval_required' ||
      data.response_type === 'tool_approval_resolved' || data.response_type === 'mcp_oauth_required' ||
      data.response_type === 'mcp_oauth_resolved'

    const activeAssistant = getTrailingIncompleteAssistant()
    const isCurrentlyAgentMode = activeAssistant?.isAgentMode === true
    const targetsActiveAgentRequest =
      isAgentStreamSession() && !!data.id &&
      (data.id === currentAssistantMessageId.value ||
        activeAssistant?.request_id === data.id || activeAssistant?.id === data.id)
    const shouldHandleAsAgent =
      isAgentOnlyResponse || isCurrentlyAgentMode ||
      ((data.response_type === 'answer' || data.response_type === 'complete') &&
        (isAgentStreamSession() || targetsActiveAgentRequest))

    if (data.response_type === 'references') {
      chunkBuffer.flush()
      applyKnowledgeReferences(data)
      scrollToBottom()
      return
    }
    if (data.response_type === 'memory_recalled') {
      chunkBuffer.flush()
      applyUsedMemories(data)
      return
    }
    if (shouldHandleAsAgent || data.response_type === 'error') {
      handleAgentChunk(data)
      if (data.response_type === 'stop') {
        log('[Stop Event] Generation stopped')
        clearReplaySegments()
        loading.value = false
        isReplying.value = false
        currentAssistantMessageId.value = ''
        onGenerationStopped?.()
      }
      return
    }

    const existingMessage = findLastMessage((item) => {
      if (item.role !== 'assistant') return false
      return item.request_id === data.id || item.id === data.id
    })
    const turnDone = Boolean(data.done) && data.response_type !== 'answer'
    const isNonAgentBufferedDelta =
      Boolean(existingMessage) && !existingMessage?.is_completed &&
      (data.response_type === 'answer' || !data.response_type) &&
      !turnDone && !data.done && Boolean(data.content)

    if (!isNonAgentBufferedDelta) chunkBuffer.flush()

    if (data.response_type === 'stop') {
      log('[Stop Event] Non-agent generation stopped')
      if (existingMessage) existingMessage.is_completed = true
      loading.value = false
      isReplying.value = false
      fullContent.value = ''
      currentAssistantMessageId.value = ''
      onGenerationStopped?.()
      return
    }

    if (data.response_type === 'complete' && existingMessage) {
      if (existingMessage.is_completed || isInterruptedTurn(existingMessage)) return
      const metadata = data.data
      applyFinalArtifactContent(existingMessage, metadata?.final_content)
      if (existingMessage.collaborationStatus?.no_files) existingMessage.artifacts = []
      else if (Array.isArray(metadata?.artifacts)) existingMessage.artifacts = metadata.artifacts
      const usage = metadata?.usage || data.usage
      if (usage) existingMessage.usage = usage
      existingMessage.artifactsCollecting = false
      existingMessage.thinking = false
      existingMessage.is_completed = true
      loading.value = false
      isReplying.value = false
      fullContent.value = ''
      currentAssistantMessageId.value = ''
      emitMessageUpdated(existingMessage, { ...data, is_completed: true })
      onReplyComplete?.(String(existingMessage.content || ''))
      onTurnComplete?.(existingMessage)
      scrollToBottom()
      return
    }
    if (existingMessage?.is_completed && data.done && !data.content) return

    const commitNonAgent = (mergedContent: string) =>
      applyNonAgentStreamChunk(data, existingMessage, turnDone, mergedContent, {
        messagesList, replaySegments, currentAssistantMessageId, fullContent, loading, isReplying,
        emitMessageCreated, emitMessageUpdated, scrollToBottom, onReplyComplete, onTurnComplete,
      })

    if (isNonAgentBufferedDelta) {
      chunkBuffer.enqueue(`non-agent:${String(data.id || 'default')}`, String(data.content), commitNonAgent)
    } else {
      commitNonAgent(data.content || '')
    }
  }

  return {
    findLastMessage,
    shouldRenderAssistantMessage,
    shouldShowGlobalTypingIndicator,
    handleMsgList,
    processStreamChunk,
    clearReplaySegments,
    finishStreamError,
    prepareForNewOutgoingMessage,
    prepareResumedMessage,
    markInFlightAssistantStopped,
  }
}
