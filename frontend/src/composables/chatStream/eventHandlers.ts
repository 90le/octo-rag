import { applyFinalArtifactContent } from '../../utils/finalArtifactContent.ts'
import { clearComposerApproval, isModelReview, showComposerApproval } from '../../views/chat/components/hostApproval.ts'
import { applyMessageCreatedAt, ensureMessageCreatedAt } from '../../utils/messageTimestamp.ts'
import { isInterruptedTurn, persistedAssistantId } from '../../utils/steerStreamFork.ts'
import { parseThinkBlocks } from '../../utils/thinkBlocks.ts'
import {
  consolidateCollaborationStatus,
  extractKnowledgeReferences,
  isAwaitingInput,
  isPromptCard,
  mergeCollaborationStatus,
  recomposeAgentAnswer,
} from './historyRebuilder.ts'
import type {
  ChatMessage,
  ChatStreamChunk,
  ChatTimelineEvent,
  CollaborationStatus,
  MemoryRecalledStreamEvent,
  MessageUpdatePayload,
  ReferencesStreamEvent,
  TurnIndex,
} from './types.ts'
import type { PageActionPrompt } from '@/utils/pageActionResponder'

export const DATA_CHANGE_TOOLS = new Set([
  'run_operation', 'wiki_write_page', 'wiki_replace_text', 'wiki_rename_page', 'wiki_delete_page', 'wiki_update_issue',
])

export function mergeToolCallArguments(previous: unknown, incoming: unknown): Record<string, unknown> {
  const prev =
    previous && typeof previous === 'object' && !Array.isArray(previous)
      ? (previous as Record<string, unknown>)
      : {}
  const next =
    incoming && typeof incoming === 'object' && !Array.isArray(incoming)
      ? (incoming as Record<string, unknown>)
      : { value: incoming }
  return { ...prev, ...next }
}

export function createTurnIndex(message: ChatMessage, messagesListLength: number): TurnIndex {
  return {
    message,
    id: persistedAssistantId(message),
    rows: messagesListLength,
    stream: message.agentEventStream,
    offset: 0,
    prompts: new Map<string, ChatTimelineEvent>(),
    output: new Map<string, ChatTimelineEvent>(),
    oauth: [] as ChatTimelineEvent[],
  }
}

export function indexTurnEvent(index: TurnIndex, event: ChatTimelineEvent): void {
  if (event.pending_id && !index.prompts.has(event.pending_id)) index.prompts.set(event.pending_id, event)
  if (event.type === 'mcp_oauth_required') index.oauth.push(event)
  if ((event.type === 'answer' || event.type === 'progress') && event.event_id) {
    index.output.set(event.event_id, event)
  }
}

export function getOrUpdateTurnIndex(
  current: TurnIndex | undefined,
  message: ChatMessage,
  messagesList: ChatMessage[],
): TurnIndex {
  const stream = message.agentEventStream || []
  let index = current
  if (
    !index ||
    index.message !== message ||
    index.id !== persistedAssistantId(message) ||
    index.stream !== stream ||
    index.offset > stream.length ||
    index.rows !== messagesList.length
  ) {
    index = createTurnIndex(message, messagesList.length)
    if (index.id) {
      for (const row of messagesList) {
        if (row === message || row.role !== 'assistant' || persistedAssistantId(row) !== index.id) continue
        for (const event of row.agentEventStream || []) indexTurnEvent(index, event)
      }
    }
  }
  while (index.offset < stream.length) indexTurnEvent(index, stream[index.offset++])
  return index
}

export function findLastMessageInList(
  messagesList: ChatMessage[],
  predicate: (item: ChatMessage) => boolean,
): ChatMessage | undefined {
  for (let i = messagesList.length - 1; i >= 0; i--) {
    const item = messagesList[i]
    if (predicate(item)) return item
  }
  return undefined
}

/** Incomplete assistant for the current turn, even if a later user row is the tail. */
export function getTrailingIncompleteAssistantInList(messagesList: ChatMessage[]): ChatMessage | undefined {
  for (let i = messagesList.length - 1; i >= 0; i--) {
    const item = messagesList[i]
    if (item?.role === 'assistant' && !item.is_completed) return isInterruptedTurn(item) ? undefined : item
  }
  return undefined
}

export function markAssistantStopped(message: ChatMessage): void {
  if (!message) return
  message.run_state = ''
  message.is_completed = true
  if (message.isAgentMode) {
    if (!message.agentEventStream) message.agentEventStream = []
    const stream = message.agentEventStream as ChatTimelineEvent[]
    if (!stream.some((e) => e.type === 'stop')) {
      stream.push({
        type: 'stop',
        timestamp: Date.now(),
        reason: 'user_requested',
      })
    }
  }
}

export function abandonPendingPrompts(msg: ChatMessage): void {
  const stream = (msg.agentEventStream as ChatTimelineEvent[] | undefined) || []
  msg.agentEventStream = stream.map((e) =>
    isPromptCard(e) && !e.resolved ? { ...e, resolved: true, abandoned: true } : e,
  )
  msg.run_state = ''
}

export function settleTurnRows(
  messagesList: ChatMessage[],
  target: ChatMessage,
  state: 'failed' | 'cancelled' | '',
): void {
  const turnId = persistedAssistantId(target)
  for (const row of messagesList) {
    if (row.role !== 'assistant' || (row !== target && (!turnId || persistedAssistantId(row) !== turnId))) continue
    row.run_state = state
    if (state && !row.steerForked) row.is_completed = false
    row.thinking = false
    row.artifactsCollecting = false
    for (const e of row.agentEventStream || []) {
      if (isPromptCard(e) && !e.resolved) Object.assign(e, { resolved: true, canceled: true })
      if (e.pending) Object.assign(e, { pending: false, canceled: true })
      if (e.type === 'answer' || e.type === 'thinking') e.done = true
    }
    row._pendingToolCalls?.clear()
  }
}

export function prepareResumedMessageState(message: ChatMessage, pendingId: string): void {
  const stream = (message.agentEventStream as ChatTimelineEvent[] | undefined) || []
  const card = stream.find((e) => isPromptCard(e) && e.pending_id === pendingId)
  const blockedCall = card?.tool_call_id
  message.agentEventStream = stream.filter((e) => {
    if (e.type === 'agent_complete' || e.type === 'stop') return false
    return !(blockedCall && e.type === 'tool_call' && e.tool_call_id === blockedCall)
  })
  message._eventMap = new Map()
  message._pendingToolCalls = new Map()
  message.run_state = ''
  message.is_completed = false
}

export function resolveActiveAssistantMessageInList(
  messagesList: ChatMessage[],
  replaySegments: Map<string, ChatMessage>,
  currentAssistantMessageId: string,
  data: ChatStreamChunk,
): ChatMessage | undefined {
  const dataId = data.id
  const assistantId = data.assistant_message_id || currentAssistantMessageId || undefined
  if (dataId && replaySegments.has(dataId)) return replaySegments.get(dataId)
  if (dataId) {
    const requestMatch = findLastMessageInList(messagesList, item => item.role === 'assistant' &&
      (item.request_id === dataId || item.id === dataId))
    if (requestMatch) return requestMatch
  }
  const matched = findLastMessageInList(messagesList, (item) => {
    if (item.role !== 'assistant') return false
    if (dataId && (item.request_id === dataId || item.id === dataId)) return true
    if (assistantId && (item.id === assistantId || item.request_id === assistantId)) return true
    return false
  })
  return matched || getTrailingIncompleteAssistantInList(messagesList)
}

export function ensureAgentMessageShellOn(
  message: ChatMessage,
  isAgentStreamSession: () => boolean,
  requestId?: string,
): void {
  if (message.role === 'user') return
  message.isAgentMode = true
  if (!isAgentStreamSession()) message.isRagMode = true
  if (!message.agentEventStream) message.agentEventStream = []
  if (!message._eventMap) message._eventMap = new Map()
  if (!message._pendingToolCalls) message._pendingToolCalls = new Map()
  if (requestId) {
    if (!message.id) message.id = requestId
    if (!message.request_id) message.request_id = requestId
  }
}

export function applyKnowledgeReferencesEvent(
  data: ReferencesStreamEvent,
  ctx: {
    messagesList: ChatMessage[]
    replaySegments: Map<string, ChatMessage>
    currentAssistantMessageId: { value: string }
    loading: { value: boolean }
    isAgentStreamSession: () => boolean
    emitMessageCreated: (m: ChatMessage) => void
    emitMessageUpdated: (m: ChatMessage, p?: MessageUpdatePayload) => void
    onAgentChunkBound?: (m: ChatMessage, created: boolean) => void
    log: (...args: unknown[]) => void
  },
): ChatMessage | undefined {
  const refs = extractKnowledgeReferences(data)
  if (!refs.length) return undefined
  let message = resolveActiveAssistantMessageInList(ctx.messagesList, ctx.replaySegments, ctx.currentAssistantMessageId.value, data)
  const created = !message
  if (!message) {
    const rowId = data.id || ctx.currentAssistantMessageId.value
    message = {
      id: rowId, request_id: rowId, role: 'assistant', content: '',
      showThink: false, thinkContent: '', thinking: false, is_completed: false, knowledge_references: [],
    }
    ensureAgentMessageShellOn(message, ctx.isAgentStreamSession, data.id)
    ctx.messagesList.push(message)
    ctx.emitMessageCreated(message)
    ctx.loading.value = false
  } else {
    ensureAgentMessageShellOn(message, ctx.isAgentStreamSession, data.id)
  }
  message.knowledge_references = refs.slice()
  if (created) ctx.onAgentChunkBound?.(message, true)
  ctx.emitMessageUpdated(message, data)
  ctx.log('[References] Saved to message, count:', refs.length)
  return message
}

export function applyUsedMemoriesEvent(
  data: MemoryRecalledStreamEvent,
  ctx: {
    messagesList: ChatMessage[]
    replaySegments: Map<string, ChatMessage>
    currentAssistantMessageId: { value: string }
    emitMessageUpdated: (m: ChatMessage, p?: MessageUpdatePayload) => void
    log: (...args: unknown[]) => void
  },
): ChatMessage | undefined {
  const memories = data.data?.memories ?? data.memories
  if (!Array.isArray(memories) || memories.length === 0) return undefined
  const message = resolveActiveAssistantMessageInList(ctx.messagesList, ctx.replaySegments, ctx.currentAssistantMessageId.value, data)
  if (!message) {
    ctx.log('[Memory] No assistant message to attach memories to')
    return undefined
  }
  message.used_memories = memories.slice()
  ctx.emitMessageUpdated(message, data)
  ctx.log('[Memory] Saved to message, count:', memories.length)
  return message
}

export function applyCollaborationStatusChunk(
  message: ChatMessage,
  data: Extract<ChatStreamChunk, { response_type: 'collaboration_status' }>,
  messagesList: ChatMessage[],
): void {
  const snapshot = data.data
  if (!snapshot?.group_id || !Number.isSafeInteger(snapshot.revision) || !Array.isArray(snapshot.tasks)) return
  const turnID = persistedAssistantId(message)
  const previous = messagesList
    .filter(m => m.role === 'assistant' && persistedAssistantId(m) === turnID)
    .map(m => m.collaborationStatus)
    .filter((s): s is CollaborationStatus => s?.group_id === snapshot.group_id)
    .sort((a, b) => b.revision - a.revision)[0]
  const merged = mergeCollaborationStatus(previous, snapshot)
  if (!merged || merged === previous) return
  message.collaborationStatus = merged
  consolidateCollaborationStatus(messagesList)
}

export function applyProgressChunk(
  message: ChatMessage,
  data: Extract<ChatStreamChunk, { response_type: 'progress' }>,
  messagesList: ChatMessage[],
  fullContent: { value: string },
  turnEvents: (m: ChatMessage) => TurnIndex,
): void {
  const dataPayload = data.data
  const eventId = String(dataPayload?.event_id || dataPayload?.id || '')
  if (!eventId) return
  const previous = turnEvents(message).output.get(eventId)
  if (previous?.type === 'progress' && previous.done) return
  if (previous) {
    const wasAnswer = previous.type === 'answer'
    previous.type = 'progress'
    delete previous.superseded
    if (typeof data.content === 'string') previous.content = data.content
    previous.done = Boolean(data.done)
    previous.iteration = dataPayload?.iteration
    if (wasAnswer) {
      for (const row of messagesList) {
        if (row.agentEventStream?.includes(previous)) {
          row.content = recomposeAgentAnswer(row)
          if (row === message) fullContent.value = String(row.content || '')
        }
      }
    }
  } else {
    ;(message.agentEventStream as ChatTimelineEvent[]).push({
      type: 'progress', event_id: eventId, content: String(data.content || ''),
      done: Boolean(data.done), iteration: dataPayload?.iteration,
    })
  }
}

export function applyThinkingChunk(
  message: ChatMessage,
  data: Extract<ChatStreamChunk, { response_type: 'thinking' }>,
  enqueue: (key: string, delta: string, apply: (mergedDelta: string) => void) => void,
  log: (...args: unknown[]) => void,
): void {
  const dataPayload = data.data
  const eventId = dataPayload?.event_id
  log('[Thinking Event]', { event_id: eventId, done: data.done, content_length: data.content?.length || 0 })
  if (!message.agentEventStream) message.agentEventStream = []
  if (!message._eventMap) message._eventMap = new Map()
  const eventMap = message._eventMap
  const stream = message.agentEventStream
  if (!data.done) {
    let thinkingEvent = eventMap.get(eventId || '')
    if (!thinkingEvent) {
      log('[Thinking] Creating new thinking event, event_id:', eventId)
      thinkingEvent = {
        type: 'thinking', event_id: eventId, content: '', done: false, startTime: Date.now(), thinking: true,
      }
      stream.push(thinkingEvent)
      if (eventId) eventMap.set(eventId, thinkingEvent)
    }
    if (data.content) {
      const msgKey = String(message.id || message.request_id || 'active')
      enqueue(`thinking:${msgKey}:${eventId || ''}`, String(data.content), (mergedDelta) => {
        thinkingEvent!.content = String(thinkingEvent!.content || '') + mergedDelta
        log('[Thinking] Event', eventId, 'accumulated:', String(thinkingEvent!.content).length, 'chars')
      })
    }
  } else {
    const thinkingEvent = eventMap.get(eventId || '')
    if (thinkingEvent) {
      thinkingEvent.done = true
      thinkingEvent.thinking = false
      thinkingEvent.duration_ms =
        dataPayload?.duration_ms || Date.now() - Number(thinkingEvent.startTime || Date.now())
      thinkingEvent.completed_at = dataPayload?.completed_at || Date.now()
      log('[Thinking] Event completed, duration:', thinkingEvent.duration_ms, 'ms')
    } else {
      console.warn('[Thinking] Received done for unknown event_id:', eventId)
    }
  }
}

export function applyToolCallChunk(
  message: ChatMessage,
  data: Extract<ChatStreamChunk, { response_type: 'tool_call' }>,
  fullContent: { value: string },
  log: (...args: unknown[]) => void,
): void {
  const dataPayload = data.data
  if (dataPayload?.tool_name === 'final_answer') return
  if (message.agentEventStream && dataPayload?.tool_name !== 'open_page') {
    let retracted = false
    for (const ev of message.agentEventStream) {
      if (ev.type === 'answer' && !ev.superseded && ev.content && String(ev.content).trim()) {
        ev.superseded = true
        ev.done = true
        retracted = true
      }
    }
    if (retracted) {
      message.content = recomposeAgentAnswer(message)
      fullContent.value = String(message.content || '')
    }
  }
  if (!dataPayload || (!dataPayload.tool_name && !dataPayload.tool_call_id)) return
  if (!message.agentEventStream) message.agentEventStream = []
  if (!message._pendingToolCalls) message._pendingToolCalls = new Map()
  const pending = message._pendingToolCalls
  const stream = message.agentEventStream
  const incomingToolName = dataPayload.tool_name
  const incomingArguments = dataPayload.arguments
  const toolCallId =
    dataPayload.tool_call_id ||
    (incomingToolName ? `${incomingToolName}_${Date.now()}` : null)
  if (!toolCallId) {
    console.warn('[Tool Call] Received event without identifiable tool_call_id:', dataPayload)
    return
  }
  log('[Tool Call]', { tool_call_id: toolCallId, tool_name: incomingToolName, has_arguments: Boolean(incomingArguments) })
  let toolCallEvent = pending.get(toolCallId)
  if (!toolCallEvent) {
    toolCallEvent = stream.find((event) => event.type === 'tool_call' && event.tool_call_id === toolCallId)
  }
  if (toolCallEvent) {
    const resolvedMcpTarget =
      toolCallEvent.tool_name === 'call_mcp_tool' && incomingToolName?.startsWith('mcp_')
    if (incomingToolName) toolCallEvent.tool_name = incomingToolName
    if (incomingArguments) {
      if (resolvedMcpTarget) {
        toolCallEvent.arguments = incomingArguments
      } else {
        toolCallEvent.arguments = mergeToolCallArguments(toolCallEvent.arguments, incomingArguments)
      }
    }
    toolCallEvent.pending = true
    if (!toolCallEvent.timestamp) toolCallEvent.timestamp = Date.now()
    pending.set(toolCallId, toolCallEvent)
  } else {
    const newToolCallEvent: ChatTimelineEvent = {
      type: 'tool_call', tool_call_id: toolCallId, tool_name: incomingToolName,
      arguments: incomingArguments, timestamp: Date.now(), pending: true,
    }
    stream.push(newToolCallEvent)
    pending.set(toolCallId, newToolCallEvent)
  }
}

export function applyToolResultOrErrorChunk(
  message: ChatMessage,
  data: Extract<ChatStreamChunk, { response_type: 'tool_result' | 'error' }>,
  ctx: {
    messagesList: ChatMessage[]
    isAgentStreamSession: () => boolean
    t: (key: string) => string
    loading: { value: boolean }
    isReplying: { value: boolean }
    fullContent: { value: string }
    currentAssistantMessageId: { value: string }
    emitMessageUpdated: (message: ChatMessage, payload?: ChatStreamChunk) => void
    emitDataChange?: (dataChange: unknown) => void
    reportError: (errorMsg: string) => void
    log: (...args: unknown[]) => void
  },
): void {
  const dataPayload = data.data
  if (data.response_type === 'error' && !dataPayload?.tool_name && !dataPayload?.tool_call_id) {
    const errorMsg = String(data.content || ctx.t('chat.processError'))
    if (dataPayload?.terminal === true) {
      settleTurnRows(ctx.messagesList, message, 'failed')
      if (!message.content) message.content = errorMsg
    } else {
      if (!ctx.isAgentStreamSession()) message.is_fallback = true
      message.content = message.content?.trim() ? message.content + '\n\n' + errorMsg : errorMsg
      message.is_completed = true
      message.thinking = false
      message.artifactsCollecting = false
    }
    ctx.loading.value = false
    ctx.isReplying.value = false
    ctx.fullContent.value = ''
    ctx.currentAssistantMessageId.value = ''
    ctx.emitMessageUpdated(message)
    ctx.reportError(errorMsg)
    return
  }
  if (!dataPayload) return
  const toolCallId = dataPayload.tool_call_id
  const toolName = dataPayload.tool_name
  const success = data.response_type !== 'error' && dataPayload.success !== false
  if (data.response_type === 'tool_result' && dataPayload.success === true && toolName
    && DATA_CHANGE_TOOLS.has(toolName)) {
    ctx.emitDataChange?.(dataPayload.data_change)
  }
  ctx.log('[Tool Result]', { tool_call_id: toolCallId, tool_name: toolName, success })
  let toolCallEvent: ChatTimelineEvent | undefined
  const pending = message._pendingToolCalls
  if (pending) {
    if (toolCallId && pending.has(toolCallId)) {
      toolCallEvent = pending.get(toolCallId)
      pending.delete(toolCallId)
    } else if (!toolCallId) {
      Array.from(pending.entries()).some(([key, value]) => {
        if (value.tool_name === toolName) {
          toolCallEvent = value
          pending.delete(key)
          return true
        }
        return false
      })
    }
  }
  if (toolCallEvent) {
    toolCallEvent.pending = false
    toolCallEvent.success = success
    toolCallEvent.output = dataPayload.output || data.content
    toolCallEvent.error = !success ? dataPayload.error || data.content : undefined
    const duration =
      dataPayload.duration_ms !== undefined ? dataPayload.duration_ms : dataPayload.duration
    toolCallEvent.duration = duration
    toolCallEvent.duration_ms = duration
    toolCallEvent.display_type = dataPayload.display_type
    toolCallEvent.tool_data = dataPayload as Record<string, unknown>
    ctx.log('[Tool Result] Updated event in stream')
  } else {
    console.warn('[Tool Result] No pending tool call found for', toolCallId || toolName)
  }
}

export function applyPromptOrApprovalChunk(
  message: ChatMessage,
  data: ChatStreamChunk,
  turnEvents: (msg: ChatMessage) => TurnIndex,
  onPageAction?: (prompt: PageActionPrompt) => void,
): boolean {
  switch (data.response_type) {
    case 'tool_approval_required': {
      if (!message.agentEventStream) message.agentEventStream = []
      const d = data.data || {}
      if (!d.pending_id || turnEvents(message).prompts.has(d.pending_id)) return true
      const approvalEvent: ChatTimelineEvent = {
        type: 'tool_approval_required', pending_id: d.pending_id, service_name: d.service_name,
        mcp_tool_name: d.mcp_tool_name, description: d.description, delegated_task: d.delegated_task,
        args_json: d.args_json, grant_scope: d.grant_scope, grant_lapsed: d.grant_lapsed,
        timeout_seconds: d.timeout_seconds, hot_wait_seconds: d.hot_wait_seconds,
        suspendable: d.suspendable, suspended: d.suspended, expires_at: d.expires_at,
        requested_at: d.requested_at, tool_call_id: d.tool_call_id, kind: d.kind, host: d.host, resolved: false,
      }
      message.agentEventStream = [...message.agentEventStream, approvalEvent]
      if (!isModelReview(approvalEvent)) {
        message.pendingHostApproval = approvalEvent
        showComposerApproval(approvalEvent)
      }
      return true
    }
    case 'agent_prompt_required': {
      const d = data.data || {}
      if (d.kind === 'page_action') {
        onPageAction?.(d)
        return true
      }
      if (!message.agentEventStream) message.agentEventStream = []
      if (!d.pending_id || turnEvents(message).prompts.has(d.pending_id)) return true
      ;(message.agentEventStream as ChatTimelineEvent[]).push({
        type: 'agent_prompt_required', pending_id: d.pending_id, kind: d.kind, delegated_task: d.delegated_task,
        request: d.request, timeout_seconds: d.timeout_seconds, hot_wait_seconds: d.hot_wait_seconds,
        suspendable: d.suspendable, suspended: d.suspended, expires_at: d.expires_at,
        requested_at: d.requested_at, tool_call_id: d.tool_call_id, resolved: false,
      })
      return true
    }
    case 'agent_prompt_resolved': {
      const d = data.data || {}
      const ev = d.pending_id ? turnEvents(message).prompts.get(d.pending_id) : undefined
      if (ev?.type === 'agent_prompt_required') {
        ev.resolved = true
        ev.answered = d.answered
        ev.response = d.response
        ev.resolve_reason = d.reason
        ev.timed_out = d.timed_out
        ev.canceled = d.canceled
      }
      return true
    }
    case 'run_suspended': {
      const d = data.data || {}
      const card = (message.agentEventStream as ChatTimelineEvent[] | undefined)?.find(
        (e) => isPromptCard(e) && e.pending_id === d.pending_id,
      )
      if (card) {
        card.suspended = true
        card.expires_at = d.expires_at
      }
      message.run_state = 'awaiting_input'
      return true
    }
    case 'run_resumed': {
      message.run_state = ''
      message.is_completed = false
      return true
    }
    case 'tool_approval_resolved': {
      const d = data.data || {}
      const pid = d.pending_id
      const ev = pid ? turnEvents(message).prompts.get(pid) : undefined
      if (ev?.type === 'tool_approval_required') {
        ev.resolved = true
        ev.approved = d.approved
        ev.resolve_reason = d.reason
        ev.timed_out = d.timed_out
        ev.canceled = d.canceled
        ev.resolve_scope = d.scope
        ev.risk_level = d.risk_level
        message.agentEventStream = [...(message.agentEventStream || [])]
      }
      const pending = message.pendingHostApproval
      if (pending && pending.pending_id === pid) {
        message.pendingHostApproval = null
      }
      clearComposerApproval(typeof pid === 'string' ? pid : undefined)
      return true
    }
    case 'mcp_oauth_required': {
      if (!message.agentEventStream) message.agentEventStream = []
      const d = data.data || {}
      message.agentEventStream.push({
        type: 'mcp_oauth_required', pending_id: d.pending_id, service_id: d.service_id,
        service_name: d.service_name, mcp_tool_name: d.mcp_tool_name,
        timeout_seconds: d.timeout_seconds, requested_at: d.requested_at,
        tool_call_id: d.tool_call_id, resolved: false,
      })
      return true
    }
    case 'mcp_oauth_resolved': {
      const d = data.data || {}
      const pid = d.pending_id
      const sid = d.service_id
      const list = turnEvents(message).oauth
      list?.forEach((e) => {
        if (e.type !== 'mcp_oauth_required' || e.resolved) return
        if (e.pending_id === pid || (sid && e.service_id === sid && d.authorized)) {
          e.resolved = true
          e.authorized = d.authorized
          e.resolve_reason = d.reason
          e.timed_out = d.timed_out
          e.canceled = d.canceled
        }
      })
      return true
    }
    default:
      return false
  }
}

export function applyInjectedUserMessage(
  message: ChatMessage,
  data: Extract<ChatStreamChunk, { response_type: 'user_message_injected' }>,
  ctx: {
    messagesList: ChatMessage[]
    replaySegments: Map<string, ChatMessage>
    forkAfterInjectedUser: (
      messagesList: ChatMessage[],
      message: ChatMessage,
      injectedUser: ChatMessage,
      steerId?: string,
    ) => ChatMessage
    emitMessageCreated: (msg: ChatMessage) => void
    onAgentChunkBound?: (message: ChatMessage, created: boolean) => void
    onUserMessageInjected?: (steerId: string) => void
    consolidateCollaborationStatus: () => void
    log: (...args: unknown[]) => void
  },
): void {
  const dataId = data.id
  const dataPayload = data.data
  const steerId = dataPayload?.steer_id
  ctx.log('[Agent] User message injected, steer_id:', steerId)
  let injectedUser: ChatMessage | undefined
  let alreadyInList = false
  if (steerId) {
    const injectedId = dataPayload?.user_message_id
    injectedUser = ctx.messagesList.find(
      (item) =>
        item.role === 'user' &&
        ((!!injectedId && item.id === injectedId) || item.steer_id === steerId),
    )
    alreadyInList = Boolean(injectedUser)
    if (!injectedUser) {
      injectedUser = {
        id: injectedId || steerId, role: 'user', content: String(dataPayload?.content || ''),
        steer_id: steerId, channel: 'web', is_completed: true,
      }
      if (data.created_at) applyMessageCreatedAt(injectedUser, data.created_at)
    }
    if (injectedId) injectedUser.id = injectedId
    if (data.created_at) applyMessageCreatedAt(injectedUser, data.created_at)
  }
  if (injectedUser) {
    if (dataId && !injectedUser.request_id) injectedUser.request_id = dataId
    const continuation = ctx.forkAfterInjectedUser(ctx.messagesList, message, injectedUser, steerId)
    ctx.consolidateCollaborationStatus()
    if (dataId && ctx.replaySegments.has(dataId)) ctx.replaySegments.set(dataId, continuation)
    if (!alreadyInList) ctx.emitMessageCreated(injectedUser)
    if (continuation !== message) {
      ctx.emitMessageCreated(continuation)
      ctx.onAgentChunkBound?.(continuation, true)
    }
    if (steerId) ctx.onUserMessageInjected?.(steerId)
  }
}

export function applyAgentCompleteChunk(
  message: ChatMessage,
  data: Extract<ChatStreamChunk, { response_type: 'complete' }>,
  ctx: {
    clearReplaySegments: () => void
    loading: { value: boolean }
    isReplying: { value: boolean }
    fullContent: { value: string }
    currentAssistantMessageId: { value: string }
    onReplyComplete?: (content: string) => void
    onTurnComplete?: (message: ChatMessage) => void
    log: (...args: unknown[]) => void
  },
): void {
  const dataPayload = data.data
  ctx.clearReplaySegments()
  ctx.log('[Agent] Complete event received')
  applyFinalArtifactContent(message, dataPayload?.final_content)
  ctx.loading.value = false
  ctx.isReplying.value = false
  message.is_completed = true
  ctx.fullContent.value = ''
  ctx.currentAssistantMessageId.value = ''
  const streamedArtifacts = dataPayload?.artifacts
  if (message.collaborationStatus?.no_files) message.artifacts = []
  else if (Array.isArray(streamedArtifacts)) message.artifacts = streamedArtifacts
  message.artifactsCollecting = false
  const usage = dataPayload?.usage || data.usage
  if (usage) message.usage = usage
  if (message.agentEventStream && !isAwaitingInput(message)) {
    message.agentEventStream.push({
      type: 'agent_complete',
      total_duration_ms: dataPayload?.total_duration_ms || 0,
      total_steps: dataPayload?.total_steps || 0,
      usage,
    })
  }
  ctx.onReplyComplete?.(String(message.content || ''))
  ctx.onTurnComplete?.(message)
}

export function applyNonAgentStreamChunk(
  data: ChatStreamChunk,
  existingMessage: ChatMessage | undefined,
  turnDone: boolean,
  mergedContent: string,
  ctx: {
    messagesList: ChatMessage[]
    replaySegments: Map<string, ChatMessage>
    currentAssistantMessageId: { value: string }
    fullContent: { value: string }
    loading: { value: boolean }
    isReplying: { value: boolean }
    emitMessageCreated: (m: ChatMessage) => void
    emitMessageUpdated: (m: ChatMessage, p?: MessageUpdatePayload) => void
    scrollToBottom: (force?: boolean) => void
    onReplyComplete?: (content: string) => void
    onTurnComplete?: (message: ChatMessage) => void
  },
): void {
  ctx.fullContent.value += mergedContent
  const obj: ChatMessage = {
    ...data, content: '', role: 'assistant', showThink: false, is_completed: false,
  }
  if (data.data && 'is_fallback' in data.data && data.data.is_fallback) obj.is_fallback = true
  const parsed = parseThinkBlocks(ctx.fullContent.value)
  if (parsed.found) {
    obj.thinking = parsed.open
    obj.showThink = Boolean(parsed.think) || parsed.open
    obj.thinkContent = parsed.think
    obj.content = parsed.answer.trim()
  } else {
    obj.content = ctx.fullContent.value
  }
  if (!existingMessage) ctx.loading.value = false
  if (turnDone) {
    obj.is_completed = true
    ctx.onReplyComplete?.(String(obj.content || ''))
    ctx.isReplying.value = false
    ctx.fullContent.value = ''
    ctx.currentAssistantMessageId.value = ''
  }
  const message = findLastMessageInList(ctx.messagesList, (item) => {
    if (item.role !== 'assistant') return false
    if (item.request_id === obj.id) return true
    return item.id === obj.id
  })
  if (message) {
    if (obj.id && !message.request_id) message.request_id = obj.id
    message.content = obj.content
    message.thinking = obj.thinking
    message.thinkContent = obj.thinkContent
    message.showThink = obj.showThink
    if (!message.knowledge_references) message.knowledge_references = obj.knowledge_references
    if (obj.is_fallback) message.is_fallback = true
    if (obj.is_completed) message.is_completed = true
    ctx.emitMessageUpdated(message, obj)
  } else {
    const entry = { ...obj }
    if (entry.id && !entry.request_id) entry.request_id = entry.id
    ensureMessageCreatedAt(entry)
    ctx.messagesList.push(entry)
    ctx.emitMessageCreated(entry)
    ctx.emitMessageUpdated(entry, obj)
  }
  ctx.scrollToBottom()
  if (turnDone) {
    const completed = resolveActiveAssistantMessageInList(ctx.messagesList, ctx.replaySegments, ctx.currentAssistantMessageId.value, data) || obj
    ctx.onTurnComplete?.(completed)
  }
}

export function isNonAnswerBufferedEvent(message: ChatMessage): boolean {
  return isAwaitingInput(message) || isInterruptedTurn(message)
}
