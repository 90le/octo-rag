import { emitAssistantDataChange } from '@/utils/assistantDataChange'
import { approvalEventFromRecord, clearComposerApproval, isModelReview, showComposerApproval } from '@/views/chat/components/hostApproval'
import { applyFinalArtifactContent } from '@/utils/finalArtifactContent'
import { parseThinkBlocks } from '@/utils/thinkBlocks'
import { markRaw, nextTick, type Ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { ensureRagPipelineHistoryStream } from '@/utils/rag-pipeline-history'
import { applyMessageCreatedAt, bindServerTurnTimestamps, ensureMessageCreatedAt } from '@/utils/messageTimestamp'
import { isInterruptedTurn, expandSteerForksInHistory, forkAfterInjectedUser, persistedAssistantId, steerStepEvents, resetSteerTurnForReplay } from '@/utils/steerStreamFork'
import type {
  AgentQueryStreamEvent,
  ChatMessage,
  ChatStreamChunk,
  ChatTimelineEvent,
  CollaborationStatus,
  CollaborationTaskStatus,
  MemoryRecalledStreamEvent,
  ReferencesStreamEvent,
  StreamKnowledgeReference,
  TokenUsage,
} from '@/api/chat/streamTypes'
import type { PageActionPrompt } from '@/utils/pageActionResponder'

export type {
  ChatMessage,
  ChatStreamChunk,
  ChatTimelineEvent,
  CollaborationStatus,
  CollaborationTaskStatus,
} from '@/api/chat/streamTypes'

export type MessageUpdatePayload =
  | ChatMessage
  | (ChatStreamChunk & { is_completed?: boolean })

const TERMINAL_COLLABORATION_STATES = new Set([
  'succeeded', 'completed', 'failed', 'interrupted', 'cancelled', 'canceled', 'timed_out', 'taken_over',
])

/** Merge HTTP controls and SSE with the same ordering rules. Private usage
 * belongs to the authorized, short-lived panel only, never the transcript. */
export function mergeCollaborationStatus(
  previous: CollaborationStatus | undefined, snapshot: CollaborationStatus,
): CollaborationStatus | undefined {
  if (!snapshot?.group_id || !Number.isSafeInteger(snapshot.revision) || snapshot.revision < 0
    || !Array.isArray(snapshot.tasks) || snapshot.tasks.some(task => !task || typeof task !== 'object')) return previous
  if (previous && (snapshot.group_id !== previous.group_id || snapshot.revision <= previous.revision)) return previous
  const plan = Number.isSafeInteger(snapshot.plan_revision) && snapshot.plan_revision! >= 0
    ? snapshot.plan_revision : previous?.plan_revision
  const revised = plan !== undefined && plan > (previous?.plan_revision ?? 0)
  const tasks = snapshot.tasks.map((task): CollaborationTaskStatus => {
    const prior = previous?.tasks.find(t => t.id === task.id && t.run_id === task.run_id)
    // A new run may start after a terminal state. A newer snapshot for the
    // same run can retire its controls but cannot make it active again.
    const source = prior && TERMINAL_COLLABORATION_STATES.has(prior.status) && task.status !== prior.status
      && !(revised && task.status === 'cancelled')
      ? { ...prior, actions: [] } : task
    const { usage: _usage, error: _error, ...visible } = source
    return { ...visible, progress: source.progress ? { ...source.progress } : source.progress }
  })
  return { group_id: snapshot.group_id, revision: snapshot.revision, status: snapshot.status, tasks,
    ...(plan === undefined ? {} : { plan_revision: plan }),
    ...(snapshot.no_files === true || previous?.no_files ? { no_files: true } : {}) }
}

// Tools whose results tell open pages what changed (see dataChangeTools on
// the server).
const DATA_CHANGE_TOOLS = new Set([
  'run_operation', 'wiki_write_page', 'wiki_replace_text', 'wiki_rename_page', 'wiki_delete_page', 'wiki_update_issue',
])

export interface UseChatStreamHandlerOptions {
  messagesList: ChatMessage[]
  loading: Ref<boolean>
  isReplying: Ref<boolean>
  currentAssistantMessageId: Ref<string>
  fullContent: Ref<string>
  isAgentStreamSession: () => boolean
  scrollToBottom: (force?: boolean) => void
  onReplyComplete?: (content: string) => void
  onTurnComplete?: (message: ChatMessage) => void
  onError?: (message: string) => void
  /** Main chat: keep the last incomplete message reactive for continue-stream. */
  preserveIncompleteStreamReactive?: boolean
  isFirstEnter?: Ref<boolean>
  scrollContainer?: Ref<HTMLElement | null>
  onAfterMsgList?: () => void | Promise<void>
  onAgentQuery?: (
    data: AgentQueryStreamEvent,
    existingMessage: ChatMessage | undefined,
    created: boolean,
  ) => void
  onMessageCreated?: (message: ChatMessage) => void
  onMessageUpdated?: (message: ChatMessage, payload?: MessageUpdatePayload) => void
  onAgentAnswerDone?: (message: ChatMessage) => void
  onAgentChunkBound?: (message: ChatMessage, created: boolean) => void
  onUserMessageInjected?: (steerId: string) => void
  /** The assistant asks to read or fill the page; answered by the page, not shown. */
  onPageAction?: (prompt: PageActionPrompt) => void
  /** Remote or local stop: the composer overlay must drop server-discarded items. */
  onGenerationStopped?: () => void
  debug?: boolean
}

function mergeToolCallArguments(previous: unknown, incoming: unknown): Record<string, unknown> {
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

const AWAITING_INPUT = 'awaiting_input'

const PROMPT_CARD_TYPES = new Set(['tool_approval_required', 'agent_prompt_required'])

/** Whether e is the card of a prompt the user answers (approval, question). */
export function isPromptCard(e: ChatMessage | ChatTimelineEvent | undefined): boolean {
  return PROMPT_CARD_TYPES.has(String(e?.type || ''))
}

export { isInterruptedTurn }

export function isAwaitingInput(message: ChatMessage | undefined): boolean {
  return message?.run_state === AWAITING_INPUT
}

interface DurablePromptRequest extends Record<string, unknown> {
  question?: string
  service_name?: string
  mcp_tool_name?: string
  description?: string
  args?: unknown
  grant_scope?: string
  grant_lapsed?: string
}

interface DurablePromptResponse extends Record<string, unknown> {
  approved?: boolean
  declined?: boolean
  reason?: string
  modified_args?: unknown
}

interface DurablePromptRecord {
  id?: string
  kind?: string
  status?: string
  created_at?: string
  expires_at?: string | null
  close_reason?: string
  delegated_task?: string
  tool_call_id?: string
  request?: DurablePromptRequest
  response?: DurablePromptResponse
}

/** Rebuilds open and resolved prompt cards from durable history. */
export function pendingPromptEvents(prompt: unknown): ChatTimelineEvent[] {
  const p = prompt as DurablePromptRecord | undefined
  if (!p?.id) return []
  const request: DurablePromptRequest = p.request || {}
  const createdAt = Date.parse(String(p.created_at || ''))
  const requestedAt = Number.isNaN(createdAt) ? undefined : Math.floor(createdAt / 1000)
  const response: DurablePromptResponse = p.response || {}
  const resolved = Boolean(p.status && !['pending', 'suspended'].includes(p.status))
  const state = {
    resolved,
    timestamp: Number.isNaN(createdAt) ? undefined : createdAt,
    canceled: p.status === 'canceled',
    abandoned: ['expired', 'superseded'].includes(p.status || ''),
    resolve_reason: p.close_reason || response.reason,
    suspended: !resolved,
  }
  if (p.kind === 'ask_user') {
    return [{
      type: 'agent_prompt_required',
      pending_id: p.id,
      kind: p.kind,
      delegated_task: p.delegated_task,
      request: p.delegated_task ? { ...request, question: `${p.delegated_task}: ${request.question || ""}` } : request,
      tool_call_id: p.tool_call_id,
      requested_at: requestedAt,
      suspendable: true,
      expires_at: p.expires_at,
      ...state,
      answered: resolved && Boolean(p.response) && !response.declined,
      response,
      resolve_reason: response.declined ? 'declined' : state.resolve_reason,
      timed_out: p.status === 'expired',
    }]
  }
  if (p.kind !== 'tool_approval') return []
  return [{
    type: 'tool_approval_required',
    pending_id: p.id,
    service_name: request.service_name,
    mcp_tool_name: request.mcp_tool_name,
    delegated_task: p.delegated_task,
    description: request.description,
    args_json: response.approved && response.modified_args !== undefined
      ? JSON.stringify(response.modified_args)
      : request.args === undefined ? '' : JSON.stringify(request.args),
    grant_scope: request.grant_scope,
    grant_lapsed: request.grant_lapsed,
    tool_call_id: p.tool_call_id,
    requested_at: requestedAt,
    suspendable: true,
    expires_at: p.expires_at,
    ...state,
    approved: Boolean(response.approved),
  }]
}

/** The card of an ask_user call that finished, from the stored tool result. */
function askUserHistoryCard(toolCallId: string, data: Record<string, unknown>): ChatTimelineEvent {
  return {
    type: 'agent_prompt_required',
    pending_id: `history-${toolCallId}`,
    kind: 'ask_user',
    request: data.question as Record<string, unknown> | undefined,
    tool_call_id: toolCallId,
    resolved: true,
    answered: Boolean(data.answered),
    response: data.answer,
    resolve_reason: typeof data.reason === 'string' ? data.reason : undefined,
    timed_out: Boolean(data.timed_out),
    canceled: Boolean(data.canceled),
  }
}

export function useChatStreamHandler(options: UseChatStreamHandlerOptions) {
  const { t } = useI18n()
  const {
    messagesList,
    loading,
    isReplying,
    currentAssistantMessageId,
    fullContent,
    isAgentStreamSession,
    scrollToBottom,
    onReplyComplete,
    onTurnComplete,
    onError,
    preserveIncompleteStreamReactive = false,
    isFirstEnter,
    scrollContainer,
    onAfterMsgList,
    onAgentQuery,
    onMessageCreated,
    onMessageUpdated,
    onAgentAnswerDone,
    onAgentChunkBound,
    onUserMessageInjected,
    onGenerationStopped,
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

  const findLastMessage = (predicate: (item: ChatMessage) => boolean) => {
    for (let i = messagesList.length - 1; i >= 0; i--) {
      const item = messagesList[i]
      if (predicate(item)) return item
    }
    return undefined
  }

  /** Incomplete assistant for the current turn, even if a later user row is the tail. */
  const getTrailingIncompleteAssistant = () => {
    for (let i = messagesList.length - 1; i >= 0; i--) {
      const item = messagesList[i]
      if (item?.role === 'assistant' && !item.is_completed) return isInterruptedTurn(item) ? undefined : item
    }
    return undefined
  }

  const markAssistantStopped = (message: ChatMessage) => {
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

  /** Finalize any in-flight assistant rows before a new user query is sent. */
  const prepareForNewOutgoingMessage = () => {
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

  /** A new message supersedes the prompt a suspended run waits on. */
  const abandonPendingPrompts = (msg: ChatMessage) => {
    const stream = (msg.agentEventStream as ChatTimelineEvent[] | undefined) || []
    msg.agentEventStream = stream.map((e) =>
      isPromptCard(e) && !e.resolved ? { ...e, resolved: true, abandoned: true } : e,
    )
    msg.run_state = ''
  }

  // A persisted turn can span several bubbles after injected user messages.
  // Close outstanding cards across the turn without discarding partial text.
  const settleTurnRows = (target: ChatMessage, state: 'failed' | 'cancelled' | '') => {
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

  /** Mark the assistant row being stopped without clearing its id (stop API still needs it). */
  const markInFlightAssistantStopped = (messageId?: string) => {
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
      // Quick answers and previously parked approvals retain their legacy
      // presentation contract. Active agent cancellations are unsuccessful.
      const cancelled = isAgentStreamSession() && !isAwaitingInput(target)
      markAssistantStopped(target)
      settleTurnRows(target, cancelled ? 'cancelled' : '')
    }
    fullContent.value = ''
  }

  const extractKnowledgeReferences = (data: ReferencesStreamEvent): StreamKnowledgeReference[] => {
    const refs =
      data.knowledge_references ||
      data.data?.references ||
      data.data?.knowledge_references ||
      []
    return Array.isArray(refs) ? refs : []
  }

  const replaySegments = new Map<string, ChatMessage>()
  const clearReplaySegments = () => {
    replaySegments.clear()
    turnIndex = undefined
  }

  // Prompts, progress and answers can span steer segments. Index just the
  // active persisted turn; replay, corrections and new segments replace its
  // arrays. Ordinary growth indexes only the appended events.
  const createTurnIndex = (message: ChatMessage) => ({
    message,
    id: persistedAssistantId(message),
    rows: messagesList.length,
    stream: message.agentEventStream,
    offset: 0,
    prompts: new Map<string, ChatTimelineEvent>(),
    output: new Map<string, ChatTimelineEvent>(),
    oauth: [] as ChatTimelineEvent[],
  })
  let turnIndex: ReturnType<typeof createTurnIndex> | undefined
  const indexEvent = (index: ReturnType<typeof createTurnIndex>, event: ChatTimelineEvent) => {
    if (event.pending_id && !index.prompts.has(event.pending_id)) index.prompts.set(event.pending_id, event)
    if (event.type === 'mcp_oauth_required') index.oauth.push(event)
    if ((event.type === 'answer' || event.type === 'progress') && event.event_id) {
      index.output.set(event.event_id, event)
    }
  }
  const turnEvents = (message: ChatMessage) => {
    const stream = message.agentEventStream || []
    if (!turnIndex || turnIndex.message !== message || turnIndex.id !== persistedAssistantId(message) ||
        turnIndex.stream !== stream || turnIndex.offset > stream.length || turnIndex.rows !== messagesList.length) {
      turnIndex = createTurnIndex(message)
      if (turnIndex.id) {
        for (const row of messagesList) {
          if (row === message || row.role !== 'assistant' || persistedAssistantId(row) !== turnIndex.id) continue
          for (const event of row.agentEventStream || []) indexEvent(turnIndex, event)
        }
      }
    }
    while (turnIndex.offset < stream.length) indexEvent(turnIndex, stream[turnIndex.offset++])
    return turnIndex
  }

  // Network errors have no terminal event. Settle just the interrupted turn,
  // preserving any text, artifacts and evidence already delivered.
  const finishStreamError = () => {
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

  /** Match the in-flight assistant row by request id or assistant message id. */
  const resolveActiveAssistantMessage = (data: ChatStreamChunk) => {
    const dataId = data.id
    const assistantId =
      data.assistant_message_id ||
      currentAssistantMessageId.value ||
      undefined

    if (dataId && replaySegments.has(dataId)) return replaySegments.get(dataId)

    // A delayed event from an earlier request must not bind to the current
    // assistant merely because it appears later in the transcript.
    if (dataId) {
      const requestMatch = findLastMessage(item => item.role === 'assistant' &&
        (item.request_id === dataId || item.id === dataId))
      if (requestMatch) return requestMatch
    }

    const matched = findLastMessage((item) => {
      if (item.role !== 'assistant') return false
      if (dataId && (item.request_id === dataId || item.id === dataId)) return true
      if (assistantId && (item.id === assistantId || item.request_id === assistantId)) return true
      return false
    })
    if (matched) return matched

    return getTrailingIncompleteAssistant()
  }

  const applyKnowledgeReferences = (data: ReferencesStreamEvent) => {
    const refs = extractKnowledgeReferences(data)
    if (!refs.length) return undefined

    let message = resolveActiveAssistantMessage(data)
    const created = !message
    if (!message) {
      const rowId = data.id || currentAssistantMessageId.value
      message = {
        id: rowId,
        request_id: rowId,
        role: 'assistant',
        content: '',
        showThink: false,
        thinkContent: '',
        thinking: false,
        is_completed: false,
        knowledge_references: [],
      }
      ensureAgentMessageShell(message, data.id)
      messagesList.push(message)
      emitMessageCreated(message)
      loading.value = false
    } else {
      ensureAgentMessageShell(message, data.id)
    }

    message.knowledge_references = refs.slice()
    if (created) onAgentChunkBound?.(message, true)
    emitMessageUpdated(message, data)
    log('[References] Saved to message, count:', refs.length)
    return message
  }

  // Records which long-term memories the answer saw. Unlike references this
  // never creates a message shell: memory arrives before the first token, and
  // an empty bubble that only says "3 memories" would be worse than waiting
  // for the answer's own placeholder.
  const applyUsedMemories = (data: MemoryRecalledStreamEvent) => {
    const memories = data.data?.memories ?? data.memories
    if (!Array.isArray(memories) || memories.length === 0) return undefined

    const message = resolveActiveAssistantMessage(data)
    if (!message) {
      log('[Memory] No assistant message to attach memories to')
      return undefined
    }
    message.used_memories = memories.slice()
    emitMessageUpdated(message, data)
    log('[Memory] Saved to message, count:', memories.length)
    return message
  }

  const ensureAgentMessageShell = (message: ChatMessage, requestId?: string) => {
    if (message.role === 'user') return
    message.isAgentMode = true
    if (!isAgentStreamSession()) {
      message.isRagMode = true
    }
    if (!message.agentEventStream) message.agentEventStream = []
    if (!message._eventMap) message._eventMap = new Map()
    if (!message._pendingToolCalls) message._pendingToolCalls = new Map()
    if (requestId) {
      if (!message.id) message.id = requestId
      if (!message.request_id) message.request_id = requestId
    }
  }

  const shouldRenderAssistantMessage = (session: ChatMessage) => {
    if (!session?.isAgentMode) return true
    if (!session.is_completed) return true
    if (session.collaborationStatus?.tasks.length) return true
    const stream = session.agentEventStream
    if (Array.isArray(stream) && stream.length > 0) return true
    if (Array.isArray(session.knowledge_references) && session.knowledge_references.length > 0) {
      return true
    }
    // A turn can carry its answer as plain content with no timeline events —
    // most visibly after a steer fork, where the events are split across
    // segments and one segment can end up holding only the answer text.
    // Hiding that row loses the reply entirely on reload.
    if (typeof session.content === 'string' && session.content.trim()) return true
    return false
  }

  const shouldShowGlobalTypingIndicator = (
    messages: ChatMessage[],
    isLoading: boolean,
    isRecovering = false,
  ) => {
    if (!isLoading && !isRecovering) return false
    if (messages.some((m) => m.role === 'assistant' && m.isAgentMode && !m.is_completed && !isInterruptedTurn(m))) {
      return false
    }
    return true
  }

  /** Quick-answer sessions: restore flags lost after history reload. */
  const restoreQuickAnswerFlags = (item: ChatMessage, willContinueStream: boolean) => {
    if (isAgentStreamSession() || item.role !== 'assistant') return
    item.isRagMode = true
    if (
      item.agent_steps &&
      Array.isArray(item.agent_steps) &&
      item.agent_steps.length > 0
    ) {
      item.isAgentMode = true
      item.hideContent = true
    }
    ensureRagPipelineHistoryStream(item)
    if (!willContinueStream && item.isRagMode && item.agentEventStream) {
      item.agentEventStream = markRaw(item.agentEventStream)
    }
  }

  const recomposeAgentAnswer = (message: ChatMessage) => {
    const stream = message.agentEventStream as Array<{
      type?: string
      superseded?: boolean
      content?: string
    }> | undefined
    if (!stream) return ''
    let out = ''
    for (const e of stream) {
      if (e.type === 'answer' && !e.superseded && e.content) {
        out += e.content
      }
    }
    return out
  }

  const agentStepsAreTruncated = (agentSteps: unknown[] | undefined) =>
    Array.isArray(agentSteps) &&
    agentSteps.some((step) => (step as ChatMessage | undefined)?.truncated === true)

  // Steering splits presentation, not the collaboration group. Its current
  // snapshot appears only on the last assistant segment of the parent turn.
  const consolidateCollaborationStatus = () => {
    const turns = new Map<string, { last: ChatMessage; snapshot?: CollaborationStatus }>()
    for (const row of messagesList) {
      if (row.role !== 'assistant') continue
      const id = persistedAssistantId(row)
      if (!id) continue
      const previous = turns.get(id)
      const prior = previous?.snapshot
      const incoming = row.collaborationStatus
      const snapshot = !incoming || (prior?.group_id === incoming.group_id && prior.revision > incoming.revision)
        ? prior : incoming
      // Preserve the live segment's group identity throughout each update.
      // Removing and restoring it resets open panels and in-flight controls.
      if (previous && previous.last !== row) delete previous.last.collaborationStatus
      turns.set(id, { last: row, snapshot })
    }
    for (const { last, snapshot } of turns.values()) {
      if (snapshot && last.collaborationStatus !== snapshot) last.collaborationStatus = snapshot
    }
    for (const row of messagesList) {
      if (row.role === 'assistant' && turns.get(persistedAssistantId(row))?.snapshot?.no_files) {
        if (row.artifacts?.length) row.artifacts = []
        row.artifactsCollecting = false
        row.artifactsPendingCount = 0
      }
    }
  }

  const reconstructEventStreamFromSteps = (
    agentSteps: unknown[],
    messageContent: string,
    isCompleted = false,
    isFallback = false,
    agentDurationMs = 0,
    usage?: TokenUsage,
  ) => {
    const events: ChatTimelineEvent[] = []

    if (agentSteps && Array.isArray(agentSteps) && agentSteps.length > 0) {
      agentSteps.forEach((rawStep) => {
        const step = rawStep as Record<string, unknown>
        events.push(...(steerStepEvents(step) as ChatTimelineEvent[]))
        const stepTimestamp = step.timestamp ? new Date(String(step.timestamp)).getTime() : 0
        const toolCalls = step.tool_calls
        const hasToolCalls = toolCalls && Array.isArray(toolCalls) && toolCalls.length > 0

        const reasoningText =
          step.reasoning_content && String(step.reasoning_content).trim()
            ? String(step.reasoning_content)
            : ''
        if (reasoningText) {
          events.push({
            type: 'thinking',
            event_id: `step-${step.iteration}-thought`,
            content: reasoningText,
            done: true,
            thinking: false,
            timestamp: stepTimestamp || undefined,
            duration_ms: typeof step.duration === 'number' ? step.duration : undefined,
          })
        }
        const progressText = step.progress && String(step.progress).trim() ? String(step.progress) : ''
        const preambleText = step.thought && String(step.thought).trim() ? String(step.thought) : ''
        if (progressText) {
          events.push({ type: 'progress', event_id: typeof step.progress_event_id === 'string' && step.progress_event_id ? step.progress_event_id : `step-${step.iteration}-progress`,
            content: progressText, done: true, iteration: typeof step.iteration === 'number' ? step.iteration : undefined, timestamp: stepTimestamp || undefined })
        }
        if (!progressText && preambleText && step.intermediate_answer) {
          events.push({ type: 'answer', event_id: `step-${step.iteration}-answer`,
            content: preambleText, done: true, intermediate_answer: true, timestamp: stepTimestamp || undefined })
        }
        if (!progressText && preambleText && hasToolCalls && !step.intermediate_answer) {
          events.push({
            type: 'answer',
            event_id: `step-${step.iteration}-preamble`,
            content: preambleText,
            done: true,
            superseded: true,
            timestamp: stepTimestamp || undefined,
          })
        }

        const approvals = Array.isArray(step.approvals) ? step.approvals as Record<string, unknown>[] : []
        approvals.forEach((record) => {
          events.push(approvalEventFromRecord(record))
        })

        if (toolCalls && Array.isArray(toolCalls)) {
          toolCalls.forEach((rawToolCall) => {
            const toolCall = rawToolCall as Record<string, unknown>
            if (toolCall.name === 'final_answer') return
            const result = toolCall.result as Record<string, unknown> | undefined
            const resultData = result?.data as Record<string, unknown> | undefined
            const target = toolCall.target as Record<string, unknown> | undefined
            if (resultData?.display_type === 'ask_user') {
              events.push(askUserHistoryCard(String(toolCall.id || ''), resultData))
              return
            }
            events.push({
              type: 'tool_call',
              tool_call_id: typeof toolCall.id === 'string' ? toolCall.id : undefined,
              tool_name: typeof target?.name === 'string' ? target.name : (typeof toolCall.name === 'string' ? toolCall.name : undefined),
              arguments: target?.args || toolCall.args,
              pending: false,
              success: result?.success !== false,
              output: result?.output || '',
              error: result?.error || undefined,
              timestamp: stepTimestamp || undefined,
              duration: typeof toolCall.duration === 'number' ? toolCall.duration : undefined,
              duration_ms: typeof toolCall.duration === 'number' ? toolCall.duration : undefined,
              display_type: typeof resultData?.display_type === 'string' ? resultData.display_type : undefined,
              tool_data: resultData,
            })
          })
        }
      })
    }

    if (isCompleted && (agentDurationMs > 0 || usage)) {
      events.push({
        type: 'agent_complete',
        total_duration_ms: agentDurationMs,
        usage,
      })
    }

    if (messageContent && messageContent.trim()) {
      const answerEvent: ChatTimelineEvent = {
        type: 'answer',
        content: messageContent,
        done: true,
      }
      if (isFallback) answerEvent.is_fallback = true
      // A round the completion cap cut off marks its step. Live streaming
      // carries the same fact on the answer event, but history is rebuilt from
      // agent_steps and never sees those events, so without this a reloaded
      // half-written answer looks finished.
      if (agentStepsAreTruncated(agentSteps)) answerEvent.truncated = true
      events.push(answerEvent)
    } else if (isCompleted) {
      events.push({
        type: 'stop',
        timestamp: Date.now(),
        reason: 'user_requested',
      })
    }

    return events
  }

  /**
   * Readies a suspended message to stream again after its prompt was answered
   * and the server resumed the run. The resumed stream carries only new events,
   * so the timeline built from history stays and the blocked tool call is
   * dropped: the resumed run reports it afresh.
   */
  const prepareResumedMessage = (message: ChatMessage, pendingId: string) => {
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

  const handleMsgList = async (
    data: ChatMessage[],
    isScrollType = false,
    newScrollHeight?: number,
  ) => {
    const chatlist = [...data]
    const existingIds = new Set(messagesList.map((m) => m.id).filter(Boolean))
    const processed: ChatMessage[] = []

    for (const raw of chatlist) {
      const item = preserveIncompleteStreamReactive ? raw : { ...raw }
      if (item.collaboration_status || item.collaborationStatus) {
        item.collaborationStatus = mergeCollaborationStatus(undefined, (item.collaboration_status || item.collaborationStatus)!)
        delete item.collaboration_status
      }
      if (item.id && existingIds.has(item.id)) continue
      if (item.id) existingIds.add(item.id)

      item.isAgentMode = false
      if (item.collaborationStatus) {
        item.isAgentMode = true
        item.hideContent = true
      }
      // A run awaiting input has ended for now: nothing streams until its
      // prompt is answered, so it renders as settled.
      const awaiting = isAwaitingInput(item)
      const willContinueStream = preserveIncompleteStreamReactive && !isInterruptedTurn(item) && (!item.is_completed || awaiting)
      if (willContinueStream) {
        item.agentEventStream = [...(item.agentEventStream || [])]
        item._eventMap = new Map()
        item._pendingToolCalls = new Map()
      } else {
        item.agent_steps = item.agent_steps ? markRaw(item.agent_steps) : item.agent_steps
        item.agentEventStream = markRaw(item.agentEventStream || [])
        item._eventMap = markRaw(new Map())
        item._pendingToolCalls = markRaw(new Map())
      }

      if (item.agent_steps && Array.isArray(item.agent_steps) && item.agent_steps.length > 0) {
        item.isAgentMode = true
        const restoredEvents = reconstructEventStreamFromSteps(
          item.agent_steps as unknown[],
          String(item.content || ''),
          Boolean(item.is_completed),
          Boolean(item.is_fallback),
          Number(item.agent_duration_ms) || 0,
          item.usage,
        )
        item.agentEventStream = willContinueStream ? restoredEvents : markRaw(restoredEvents)
        item.hideContent = true
        if (agentStepsAreTruncated(item.agent_steps as unknown[])) item.truncated = true
      }

      if (awaiting) {
        item.isAgentMode = true
        item.hideContent = true
        const awaitingEvents = (item.agentEventStream as ChatTimelineEvent[])
          .filter((e) => e.type !== 'agent_complete')

        item.agentEventStream = willContinueStream ? awaitingEvents : markRaw(awaitingEvents)
        item.is_completed = true
      }
      const promptCards = [
        ...(Array.isArray(item.prompt_history) ? item.prompt_history : []),
        ...(Array.isArray(item.delegated_prompts) ? item.delegated_prompts : []),
        ...(item.pending_prompt ? [item.pending_prompt] : []),
      ].flatMap(pendingPromptEvents)
      if (promptCards.length) {
        item.isAgentMode = true
        item.hideContent = true
        const events = [...(item.agentEventStream as ChatTimelineEvent[])]
        promptCards.sort((a, b) => Number(a.timestamp || 0) - Number(b.timestamp || 0))
        for (const card of promptCards) {
          const existing = events.findIndex(e => isPromptCard(e) && e.pending_id === card.pending_id)
          if (existing >= 0) {
            // Step snapshots lack durable approval state. Keep their timeline
            // position and metadata, but take the status and expiry from the prompt.
            if (card.type === 'tool_approval_required' && !events[existing].suspendable) {
              events[existing] = { ...events[existing], ...card }
            }
            continue
          }
          // Replace ask_user's tool-result fallback with the authoritative row.
          const fallback = events.findIndex(e => e.pending_id === `history-${card.tool_call_id}` && !card.delegated_task)
          if (fallback >= 0) events.splice(fallback, 1)
          const at = events.findIndex(e =>
            (!card.delegated_task && e.type === 'tool_call' && e.tool_call_id === card.tool_call_id) ||
            (card.timestamp && e.timestamp && Number(e.timestamp) > Number(card.timestamp)) ||
            e.type === 'agent_complete' || (e.type === 'answer' && !e.event_id))
          events.splice(at < 0 ? events.length : at, 0, card)
        }
        item.agentEventStream = willContinueStream ? events : markRaw(events)
      }
      restoreQuickAnswerFlags(item, willContinueStream)

      if (item.content) {
        const parsed = parseThinkBlocks(String(item.content))
        if (parsed.found) {
          item.showThink = Boolean(parsed.think) || parsed.open
          item.thinking = parsed.open
          item.thinkContent = parsed.think
          item.content = parsed.answer.trim()
        } else {
          item.thinkContent = ''
          item.showThink = false
          item.thinking = false
        }
      }

      processed.push(item)
    }

    if (processed.length > 0) {
      if (isScrollType) {
        for (let i = processed.length - 1; i >= 0; i--) {
          messagesList.unshift(processed[i])
        }
        const expanded = expandSteerForksInHistory([...messagesList])
        messagesList.splice(0, messagesList.length, ...expanded)
      } else {
        messagesList.push(...expandSteerForksInHistory(processed))
      }
      consolidateCollaborationStatus()
    }

    if (isFirstEnter?.value) {
      scrollToBottom(true)
    } else if (isScrollType && scrollContainer?.value && typeof newScrollHeight === 'number') {
      nextTick(() => {
        if (!scrollContainer.value) return
        const { scrollHeight } = scrollContainer.value
        scrollContainer.value.scrollTop = scrollHeight - newScrollHeight
      })
    }

    if (onAfterMsgList) {
      await onAfterMsgList()
    }
  }

  const updateAssistantSession = (payload: ChatMessage) => {
    const message = findLastMessage((item) => {
      if (item.role !== 'assistant') return false
      if (item.request_id === payload.id) return true
      return item.id === payload.id
    })
    if (message) {
      if (payload.id && !message.request_id) message.request_id = payload.id
      message.content = payload.content
      message.thinking = payload.thinking
      message.thinkContent = payload.thinkContent
      message.showThink = payload.showThink
      if (!message.knowledge_references) {
        message.knowledge_references = payload.knowledge_references
      }
      if (payload.is_fallback) message.is_fallback = true
      if (payload.is_completed) message.is_completed = true
      emitMessageUpdated(message, payload)
    } else {
      const entry = { ...payload }
      if (entry.id && !entry.request_id) entry.request_id = entry.id
      messagesList.push(entry)
      emitMessageCreated(entry)
      emitMessageUpdated(entry, payload)
    }
    scrollToBottom()
  }

  const reportError = (errorMsg: string) => {
    clearReplaySegments()
    if (onError) {
      onError(errorMsg)
    }
  }

  const handleAgentChunk = (data: ChatStreamChunk) => {
    const dataId = data.id
    let message = resolveActiveAssistantMessage(data)
    if (isInterruptedTurn(message)) return
    let created = false

    if (data.response_type === 'collaboration_status' || data.response_type === 'progress') {
      // These updates describe an existing parent run. Never create a new
      // bubble or attach an unknown/old request to an unrelated active turn.
      const matchesRequest = message && dataId && (message.request_id === dataId || message.id === dataId)
      const matchesAssistant = message && data.assistant_message_id &&
        persistedAssistantId(message) === data.assistant_message_id &&
        (!dataId || !message.request_id || message.request_id === dataId)
      if (!matchesRequest && !matchesAssistant) return
    }

    if (message?.role === 'user') {
      message = undefined
    }

    if (!message) {
      // Background notices attach to a turn that already exists. Opening a
      // shell here would start a new assistant turn after the parent run.
      if (
        data.response_type === 'work_event' ||
        data.response_type === 'work_started' ||
        data.response_type === 'work_finished'
      ) {
        return
      }
      const newMsg: ChatMessage = {
        id: dataId,
        request_id: dataId,
        role: 'assistant',
        content: '',
        isAgentMode: true,
        isRagMode: !isAgentStreamSession(),
        agentEventStream: [],
        _eventMap: new Map(),
        knowledge_references: [],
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

    if (created) {
      onAgentChunkBound?.(message, true)
    }

    ensureAgentMessageShell(message, dataId)
    applyMessageCreatedAt(message, data.created_at)

    if (
      loading.value &&
      (data.response_type === 'thinking' ||
        data.response_type === 'progress' ||
        data.response_type === 'answer' ||
        data.response_type === 'tool_call' ||
        data.response_type === 'tool_approval_required' ||
        data.response_type === 'agent_prompt_required')
    ) {
      log('[Agent Chunk] Closing loading for continued stream')
      loading.value = false
    }

    switch (data.response_type) {
      case 'collaboration_status': {
        const snapshot = data.data
        if (!snapshot?.group_id || !Number.isSafeInteger(snapshot.revision) || !Array.isArray(snapshot.tasks)) break
        const turnID = persistedAssistantId(message)
        const previous = messagesList
          .filter(m => m.role === 'assistant' && persistedAssistantId(m) === turnID)
          .map(m => m.collaborationStatus)
          .filter((s): s is CollaborationStatus => s?.group_id === snapshot.group_id)
          .sort((a, b) => b.revision - a.revision)[0]
        const merged = mergeCollaborationStatus(previous, snapshot)
        if (!merged || merged === previous) break
        message.collaborationStatus = merged
        consolidateCollaborationStatus()
        break
      }
      case 'progress': {
        const dataPayload = data.data
        const eventId = String(dataPayload?.event_id || dataPayload?.id || '')
        if (!eventId) break
        const previous = turnEvents(message).output.get(eventId)
        if (previous?.type === 'progress' && previous.done) break
        if (previous) {
          const wasAnswer = previous.type === 'answer'
          previous.type = 'progress'
          delete previous.superseded
          if (typeof data.content === 'string') previous.content = data.content
          previous.done = Boolean(data.done)
          previous.iteration = dataPayload?.iteration
          if (wasAnswer) {
            // Older streams can emit the provisional text as answer first.
            // Reclassify that same event rather than displaying it twice or
            // seeding the final answer with the progress text.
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
        break
      }
      case 'thinking': {
        const dataPayload = data.data
        const eventId = dataPayload?.event_id
        log('[Thinking Event]', {
          event_id: eventId,
          done: data.done,
          content_length: data.content?.length || 0,
        })
        if (!message.agentEventStream) message.agentEventStream = []
        if (!message._eventMap) message._eventMap = new Map()
        const eventMap = message._eventMap
        const stream = message.agentEventStream

        if (!data.done) {
          let thinkingEvent = eventMap.get(eventId || '')
          if (!thinkingEvent) {
            log('[Thinking] Creating new thinking event, event_id:', eventId)
            thinkingEvent = {
              type: 'thinking',
              event_id: eventId,
              content: '',
              done: false,
              startTime: Date.now(),
              thinking: true,
            }
            stream.push(thinkingEvent)
            if (eventId) eventMap.set(eventId, thinkingEvent)
          }
          if (data.content) {
            thinkingEvent.content = String(thinkingEvent.content || '') + String(data.content)
            log('[Thinking] Event', eventId, 'accumulated:', String(thinkingEvent.content).length, 'chars')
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
        break
      }
      case 'context_compacted': {
        // Shown in the timeline rather than swallowed: after a compaction the
        // agent no longer sees the earlier rounds, and without a marker that
        // reads as the model ignoring what it was told.
        if (!message.agentEventStream) message.agentEventStream = []
        const d = data.data || {}
        message.agentEventStream.push({
          type: 'context_compacted',
          event_id: data.id || `compaction-${Date.now()}`,
          reason: d.reason,
          round: d.round,
          tokens_before: d.tokens_before,
          tokens_after: d.tokens_after,
          messages_before: d.messages_before,
          messages_after: d.messages_after,
          summary: d.summary,
          degraded: d.degraded,
          split_turn: d.split_turn,
        })
        break
      }
      case 'tool_approval_required': {
        if (!message.agentEventStream) message.agentEventStream = []
        const d = data.data || {}
        if (!d.pending_id || turnEvents(message).prompts.has(d.pending_id)) break
        const approvalEvent: ChatTimelineEvent = {
          type: 'tool_approval_required',
          pending_id: d.pending_id,
          service_name: d.service_name,
          mcp_tool_name: d.mcp_tool_name,
          description: d.description,
          delegated_task: d.delegated_task,
          args_json: d.args_json,
          grant_scope: d.grant_scope,
          grant_lapsed: d.grant_lapsed,
          timeout_seconds: d.timeout_seconds,
          hot_wait_seconds: d.hot_wait_seconds,
          suspendable: d.suspendable,
          suspended: d.suspended,
          expires_at: d.expires_at,
          requested_at: d.requested_at,
          tool_call_id: d.tool_call_id,
          kind: d.kind,
          host: d.host,
          resolved: false,
        }
        // Replace the array. A markRaw stream ignores push, so the open chat
        // stayed on "running" until a session reload rebuilt it.
        message.agentEventStream = [
          ...message.agentEventStream,
          approvalEvent,
        ]
        // A model review is a record, not a question for the user.
        if (!isModelReview(approvalEvent)) {
          message.pendingHostApproval = approvalEvent
          showComposerApproval(approvalEvent)
        }
        break
      }
      case 'agent_prompt_required': {
        const d = data.data || {}
        if (d.kind === 'page_action') {
          options.onPageAction?.(d)
          break
        }
        if (!message.agentEventStream) message.agentEventStream = []
        if (!d.pending_id || turnEvents(message).prompts.has(d.pending_id)) break
        ;(message.agentEventStream as ChatTimelineEvent[]).push({
          type: 'agent_prompt_required',
          pending_id: d.pending_id,
          kind: d.kind,
          delegated_task: d.delegated_task,
          request: d.request,
          timeout_seconds: d.timeout_seconds,
          hot_wait_seconds: d.hot_wait_seconds,
          suspendable: d.suspendable,
          suspended: d.suspended,
          expires_at: d.expires_at,
          requested_at: d.requested_at,
          tool_call_id: d.tool_call_id,
          resolved: false,
        })
        break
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
        break
      }
      case 'run_suspended': {
        // The run ended waiting on this prompt; answering it resumes the run.
        const d = data.data || {}
        const card = (message.agentEventStream as ChatTimelineEvent[] | undefined)?.find(
          (e) => isPromptCard(e) && e.pending_id === d.pending_id,
        )
        if (card) {
          card.suspended = true
          card.expires_at = d.expires_at
        }
        message.run_state = AWAITING_INPUT
        break
      }
      case 'run_resumed': {
        message.run_state = ''
        message.is_completed = false
        break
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
        break
      }
      case 'mcp_oauth_required': {
        if (!message.agentEventStream) message.agentEventStream = []
        const d = data.data || {}
        message.agentEventStream.push({
          type: 'mcp_oauth_required',
          pending_id: d.pending_id,
          service_id: d.service_id,
          service_name: d.service_name,
          mcp_tool_name: d.mcp_tool_name,
          timeout_seconds: d.timeout_seconds,
          requested_at: d.requested_at,
          tool_call_id: d.tool_call_id,
          resolved: false,
        })
        break
      }
      case 'mcp_oauth_resolved': {
        const d = data.data || {}
        const pid = d.pending_id
        const sid = d.service_id
        const list = turnEvents(message).oauth
        // Resolve the matching card; also clear any other still-pending cards
        // for the same service (parallel tool calls dedup to a single auth).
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
        break
      }
      case 'tool_call': {
        const dataPayload = data.data
        if (dataPayload?.tool_name === 'final_answer') break
        // A page button follows the answer rather than starting more work; the
        // server retracts that text with a progress event if the turn goes on.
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
        if (dataPayload && (dataPayload.tool_name || dataPayload.tool_call_id)) {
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
            break
          }

          log('[Tool Call]', {
            tool_call_id: toolCallId,
            tool_name: incomingToolName,
            has_arguments: Boolean(incomingArguments),
          })

          let toolCallEvent = pending.get(toolCallId)
          if (!toolCallEvent) {
            toolCallEvent = stream.find(
              (event) => event.type === 'tool_call' && event.tool_call_id === toolCallId,
            )
          }
          if (toolCallEvent) {
            const resolvedMcpTarget =
              toolCallEvent.tool_name === 'call_mcp_tool' && incomingToolName?.startsWith('mcp_')
            if (incomingToolName) toolCallEvent.tool_name = incomingToolName
            if (incomingArguments) {
              if (resolvedMcpTarget) {
                // The executor now supplies the target's arguments; discard
                // the streamed proxy envelope instead of mixing the two.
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
              type: 'tool_call',
              tool_call_id: toolCallId,
              tool_name: incomingToolName,
              arguments: incomingArguments,
              timestamp: Date.now(),
              pending: true,
            }
            stream.push(newToolCallEvent)
            pending.set(toolCallId, newToolCallEvent)
          }
        }
        break
      }
      case 'command_output': {
        const dataPayload = data.data
        const toolCallId = dataPayload?.tool_call_id
        if (!toolCallId) break
        const tool = message.agentEventStream?.find(
          event => event.type === 'tool_call' && event.tool_call_id === toolCallId,
        )
        // Late progress must not resurrect a completed command or attach to
        // another concurrent call just because it uses the same tool name.
        if (tool?.pending && tool.tool_name === 'shell_exec' && !tool.command_output?.done) {
          tool.command_output = dataPayload
        }
        break
      }
      case 'work_event': {
        const inner = data.data?.inner
        if (inner?.response_type === 'command_output' && inner.data?.tool_call_id) {
          // The async tool returns at the yield window, so later previews
          // arrive after pending is cleared. Attach them to that card anyway.
          // done on the preview hides the live tail; it does not complete the tool.
          const toolCallId = inner.data.tool_call_id
          const tool = message.agentEventStream?.find(
            event => event.type === 'tool_call' && event.tool_call_id === toolCallId
              && (event.tool_name === 'shell_exec' || event.tool_name === 'shell_exec_async'),
          )
          if (tool) {
            tool.command_output = { ...inner.data }
          }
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
            state: event?.state ?? 'running',
            title: event?.title,
            kind: event?.kind,
            payload: event?.payload,
          }
        }
      }
      break
      case 'tool_result':
      case 'error': {
        const dataPayload = data.data
        if (data.response_type === 'error' && !dataPayload?.tool_name && !dataPayload?.tool_call_id) {
          const errorMsg = String(data.content || t('chat.processError'))
          if (dataPayload?.terminal === true) {
            settleTurnRows(message, 'failed')
            if (!message.content) message.content = errorMsg
          } else {
            // Legacy quick answers persist a fallback followed by complete.
            // Keep the partial answer and avoid starting successful follow-ups.
            if (!isAgentStreamSession()) message.is_fallback = true
            message.content = message.content?.trim() ? message.content + '\n\n' + errorMsg : errorMsg
            message.is_completed = true
            message.thinking = false
            message.artifactsCollecting = false
          }
          loading.value = false
          isReplying.value = false
          fullContent.value = ''
          currentAssistantMessageId.value = ''
          emitMessageUpdated(message)
          reportError(errorMsg)
          break
        }
        if (dataPayload) {
          const toolCallId = dataPayload.tool_call_id
          const toolName = dataPayload.tool_name
          const success = data.response_type !== 'error' && dataPayload.success !== false
          if (data.response_type === 'tool_result' && dataPayload.success === true && toolName
            && DATA_CHANGE_TOOLS.has(toolName)) {
            emitAssistantDataChange(dataPayload.data_change)
          }
          log('[Tool Result]', {
            tool_call_id: toolCallId,
            tool_name: toolName,
            success,
          })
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
            // Keep stdout/markdown on failure. The error field is often just
            // "exited with code 1" plus a retry hint; the streams live on
            // output / tool_data and are what the terminal card should show.
            toolCallEvent.output = dataPayload.output || data.content
            toolCallEvent.error = !success ? dataPayload.error || data.content : undefined
            const duration =
              dataPayload.duration_ms !== undefined ? dataPayload.duration_ms : dataPayload.duration
            toolCallEvent.duration = duration
            toolCallEvent.duration_ms = duration
            toolCallEvent.display_type = dataPayload.display_type
            toolCallEvent.tool_data = dataPayload
            log('[Tool Result] Updated event in stream')
          } else {
            console.warn('[Tool Result] No pending tool call found for', toolCallId || toolName)
          }
        }
        break
      }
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
          // A protocol correction can arrive after a steer boundary or after
          // that provisional event was reclassified as progress. Retract only
          // this ID, never another round's legitimate answer.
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
        // Replayed provisional answer chunks may follow a progress snapshot
        // for the same event. They must not append to or revive that answer.
        if (!replaceAnswer && (answerEvent?.type === 'progress' ||
            (eventId && turnEvents(message).output.get(eventId)?.type === 'progress'))) break
        if (!answerEvent) {
          answerEvent = { type: 'answer', event_id: eventId, content: '', done: false }
          stream.push(answerEvent)
          if (eventId) eventMap.set(eventId, answerEvent)
        }
        if (replaceAnswer) answerEvent.protocol_replaced = true
        if (!replaceAnswer && !answerEvent.protocol_replaced && !answerEvent.content && message.content && String(message.content).trim()) {
          // Seeding exists for resume paths where message.content holds text no
          // stream event carries. When a live prior answer event exists, its
          // text is already counted by recomposeAgentAnswer, so seeding the new
          // event would duplicate every prior round on the next recompose.
          const hasLivePriorAnswer = stream.some(
            (e) =>
              e !== answerEvent &&
              e.type === 'answer' &&
              !e.superseded &&
              e.content &&
              String(e.content).trim(),
          )
          if (!hasLivePriorAnswer) {
            answerEvent.content = message.content
          }
        }
        if (data.content || replaceAnswer) {
          // Append in O(1) on the normal ordered path. A correction, a
          // replay seed or a late fragment must retain full recomposition.
          const appendTail = !replaceAnswer && !answerEvent.superseded && answerEvent.content &&
            answerEvent === stream.at(-1) && message.content === fullContent.value
          answerEvent.content = replaceAnswer ? String(data.content || '') : String(answerEvent.content || '') + String(data.content)
          message.content = appendTail ? fullContent.value + data.content : recomposeAgentAnswer(message)
          fullContent.value = String(message.content || '')
        }
        if (dataPayload?.is_fallback) {
          answerEvent.is_fallback = true
          message.is_fallback = true
        }
        // The completion cap cut this answer off. The backend sends it on the
        // content chunks and again on the Done marker, because an answer that
        // streamed live only learns of the cap at the close.
        if (dataPayload?.truncated) {
          answerEvent.truncated = true
          message.truncated = true
        }
        if (data.done && !answerEvent.done) {
          answerEvent.done = true
          onAgentAnswerDone?.(message)
          // This closes only the answer segment. Both Agent and quick-answer
          // turns still have to collect artifacts/checkpoint/persist before
          // `complete` makes their files readable and marks the session idle.
        }
        break
      }
      case 'artifacts_pending': {
        if (message.collaborationStatus?.no_files) break
        const pendingCount = Number(data.data?.count)
        message.artifactsCollecting = true
        if (Number.isFinite(pendingCount) && pendingCount > 0) {
          message.artifactsPendingCount = pendingCount
        }
        break
      }
      case 'user_message_injected': {
        // A message the user queued mid-run was accepted into the running
        // turn. Place it under the work so far, then fork a continuation
        // assistant so later thinking/tools/answer render below it.
        const dataPayload = data.data
        const steerId = dataPayload?.steer_id
        log('[Agent] User message injected, steer_id:', steerId)
        let injectedUser: ChatMessage | undefined
        let alreadyInList = false
        if (steerId) {
          const injectedId = dataPayload?.user_message_id
          // Resuming a turn replays this event from the start of the log, by
          // which point history has already loaded the persisted row. Reuse
          // it — synthesizing here would show the same message twice.
          injectedUser = messagesList.find(
            (item) =>
              item.role === 'user' &&
              ((!!injectedId && item.id === injectedId) || item.steer_id === steerId),
          )
          alreadyInList = Boolean(injectedUser)
          if (!injectedUser) {
            // A restored event or promoted follow-up may arrive before its preview.
            injectedUser = {
              id: injectedId || steerId,
              role: 'user',
              content: String(dataPayload?.content || ''),
              steer_id: steerId,
              channel: 'web',
              is_completed: true,
            }
            if (data.created_at) applyMessageCreatedAt(injectedUser, data.created_at)
          }
          if (injectedId) injectedUser.id = injectedId
          if (data.created_at) applyMessageCreatedAt(injectedUser, data.created_at)
        }
        if (injectedUser) {
          if (dataId && !injectedUser.request_id) injectedUser.request_id = dataId
          const continuation = forkAfterInjectedUser(
            messagesList,
            message,
            injectedUser,
            steerId,
          )
          consolidateCollaborationStatus()
          if (dataId && replaySegments.has(dataId)) replaySegments.set(dataId, continuation)
          if (!alreadyInList) emitMessageCreated(injectedUser)
          if (continuation !== message) {
            emitMessageCreated(continuation)
            onAgentChunkBound?.(continuation, true)
          }
          if (steerId) onUserMessageInjected?.(steerId)
        }
        break
      }
      case 'complete': {
        const dataPayload = data.data
        clearReplaySegments()
        log('[Agent] Complete event received')
        applyFinalArtifactContent(message, dataPayload?.final_content)
        loading.value = false
        isReplying.value = false
        message.is_completed = true
        fullContent.value = ''
        currentAssistantMessageId.value = ''
        // Hydrate skill-generated artifacts as soon as the SSE completion
        // event arrives — without this the download button only appears
        // after a page refresh (the assistant message row is fetched via
        // getMessageList which does include the artifacts JSON column).
        // botmsg.vue / AgentStreamDisplay.vue read `message.artifacts`
        // reactively to decide whether to render the download button.
        const streamedArtifacts = dataPayload?.artifacts
        // Empty is authoritative after a text-only revision or a resumed
        // turn. An absent field on old servers still preserves prior files.
        if (message.collaborationStatus?.no_files) message.artifacts = []
        else if (Array.isArray(streamedArtifacts)) message.artifacts = streamedArtifacts
        message.artifactsCollecting = false
        const usage = dataPayload?.usage || data.usage
        if (usage) {
          message.usage = usage
        }
        if (message.agentEventStream && !isAwaitingInput(message)) {
          message.agentEventStream.push({
            type: 'agent_complete',
            total_duration_ms: dataPayload?.total_duration_ms || 0,
            total_steps: dataPayload?.total_steps || 0,
            usage,
          })
        }
        onReplyComplete?.(String(message.content || ''))
        onTurnComplete?.(message)
        break
      }
      case 'stop': {
        log('[Agent] Stop event received')
        if (!message.agentEventStream) message.agentEventStream = []
        message.agentEventStream.push({
          type: 'stop',
          timestamp: Date.now(),
          reason: data.data?.reason || 'user_requested',
        })
        markInFlightAssistantStopped(persistedAssistantId(message))
        loading.value = false
        isReplying.value = false
        fullContent.value = ''
        currentAssistantMessageId.value = ''
        message.artifactsCollecting = false
        break
      }
    }

    scrollToBottom()
  }

  const processStreamChunk = (data: ChatStreamChunk) => {
    log('[Agent Event Received]', {
      response_type: data.response_type,
      id: data.id,
      done: data.done,
      content_length: data.content?.length || 0,
      content_preview: data.content ? String(data.content).substring(0, 50) : '',
      data: data.data,
      session_id: data.session_id,
      assistant_message_id: data.assistant_message_id,
    })

    // Persistence can fail after the entire answer has streamed. Surface the
    // failure separately; the generic error path replaces the answer content.
    if (data.response_type === 'error' && data.data?.stage === 'message_persistence') {
      const message = resolveActiveAssistantMessage(data)
      const errorMsg = String(data.content || t('chat.processError'))
      if (message) {
        message.persistence_error = errorMsg
        if (data.data.terminal === true) settleTurnRows(message, 'failed')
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
      replaySegments.clear()
      const resumeData = data.data || {}
      const replay = resetSteerTurnForReplay(messagesList, String(data.id || ''),
        String(resumeData.resume_pending_id || ''), String(resumeData.resume_tool_call_id || ''))
      if (replay) replaySegments.set(String(data.id), replay)
      if (data.id) {
        const earlyMsg = getTrailingIncompleteAssistant()
        // Only adopt a placeholder that has no request yet (or already this
        // one). An earlier turn whose stream was cut stays incomplete;
        // relabelling it would render this turn's answer in that earlier slot.
        if (earlyMsg && (!earlyMsg.request_id || earlyMsg.request_id === data.id)) {
          earlyMsg.request_id = data.id
        }
      }
      if (data.assistant_message_id) {
        currentAssistantMessageId.value = data.assistant_message_id
        log('[Agent Query] Saved assistant message ID:', data.assistant_message_id)
      }
      log('[Agent Query Event]', {
        session_id: data.session_id || data.data?.session_id,
        assistant_message_id: data.assistant_message_id,
        query: data.data?.query,
        request_id: data.data?.request_id,
      })

      let existingMessage = replay || findLastMessage(
        (item) =>
          item.role === 'assistant' &&
          (item.id === data.id ||
            item.request_id === data.id ||
            (!!data.assistant_message_id && item.id === data.assistant_message_id)),
      )
      const created = !existingMessage
      if (!existingMessage) {
        const assistantId = data.assistant_message_id
        existingMessage = {
          id: assistantId || data.id,
          assistant_message_id: assistantId,
          request_id: data.id,
          role: 'assistant',
          content: '',
          isAgentMode: true,
          isRagMode: !isAgentStreamSession(),
          is_completed: false,
          agentEventStream: [],
          _eventMap: new Map(),
          _pendingToolCalls: new Map(),
          knowledge_references: [],
        }
        messagesList.push(existingMessage)
        emitMessageCreated(existingMessage)
        loading.value = false
        scrollToBottom(true)
        log('[Agent Query] Created agent placeholder message')
      } else {
        ensureAgentMessageShell(existingMessage, data.id)
        if (data.assistant_message_id) {
          existingMessage.id = data.assistant_message_id
          existingMessage.assistant_message_id = data.assistant_message_id
        }
        log('[Agent Query] Continuing stream for existing message')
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
      data.response_type === 'thinking' ||
      data.response_type === 'progress' ||
      data.response_type === 'collaboration_status' ||
      data.response_type === 'tool_call' ||
      data.response_type === 'tool_result' ||
      data.response_type === 'command_output' ||
      data.response_type === 'work_event' ||
      data.response_type === 'work_started' ||
      data.response_type === 'work_finished' ||
      data.response_type === 'reflection' ||
      data.response_type === 'artifacts_pending' ||
      data.response_type === 'context_compacted' ||
      data.response_type === 'user_message_injected' ||
      data.response_type === 'run_suspended' ||
      data.response_type === 'run_resumed' ||
      data.response_type === 'agent_prompt_required' ||
      data.response_type === 'agent_prompt_resolved' ||
      data.response_type === 'tool_approval_required' ||
      data.response_type === 'tool_approval_resolved' ||
      data.response_type === 'mcp_oauth_required' ||
      data.response_type === 'mcp_oauth_resolved'

    const activeAssistant = getTrailingIncompleteAssistant()
    const isCurrentlyAgentMode = activeAssistant?.isAgentMode === true
    const targetsActiveAgentRequest =
      isAgentStreamSession() &&
      !!data.id &&
      (data.id === currentAssistantMessageId.value ||
        activeAssistant?.request_id === data.id ||
        activeAssistant?.id === data.id)
    const isAgentAnswerChunk =
      data.response_type === 'answer' && (isAgentStreamSession() || targetsActiveAgentRequest)
    const isAgentCompleteChunk =
      data.response_type === 'complete' && (isAgentStreamSession() || targetsActiveAgentRequest)

    const shouldHandleAsAgent =
      isAgentOnlyResponse ||
      isCurrentlyAgentMode ||
      isAgentAnswerChunk ||
      isAgentCompleteChunk

    if (data.response_type === 'references') {
      applyKnowledgeReferences(data)
      scrollToBottom()
      return
    }

    if (data.response_type === 'memory_recalled') {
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

    if (data.response_type === 'stop') {
      log('[Stop Event] Non-agent generation stopped')
      const stoppedMessage = findLastMessage((item) => {
        if (item.role !== 'assistant') return false
        if (item.request_id === data.id) return true
        return item.id === data.id
      })
      if (stoppedMessage) stoppedMessage.is_completed = true
      loading.value = false
      isReplying.value = false
      fullContent.value = ''
      currentAssistantMessageId.value = ''
      onGenerationStopped?.()
      return
    }

    const existingMessage = findLastMessage((item) => {
      if (item.role !== 'assistant') return false
      if (item.request_id === data.id) return true
      return item.id === data.id
    })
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
    if (existingMessage?.is_completed && data.done && !data.content) {
      log('[Non-Agent] Ignoring duplicate completion event for completed message')
      return
    }

    fullContent.value += data.content || ''
    const obj: ChatMessage = {
      ...data,
      content: '',
      role: 'assistant',
      showThink: false,
      is_completed: false,
    }

    if (data.data && 'is_fallback' in data.data && data.data.is_fallback) obj.is_fallback = true

    const parsed = parseThinkBlocks(fullContent.value)
    if (parsed.found) {
      obj.thinking = parsed.open
      obj.showThink = Boolean(parsed.think) || parsed.open
      obj.thinkContent = parsed.think
      obj.content = parsed.answer.trim()
    } else {
      obj.content = fullContent.value
    }

    if (!existingMessage) loading.value = false

    // answer.done closes the token stream, not the persisted turn. In
    // particular the final image retry must wait for the subsequent complete.
    // Untyped legacy streams retain their original done behavior.
    const turnDone = Boolean(data.done) && data.response_type !== 'answer'
    if (turnDone) {
      obj.is_completed = true
      onReplyComplete?.(String(obj.content || ''))
      isReplying.value = false
      fullContent.value = ''
      currentAssistantMessageId.value = ''
    }
    updateAssistantSession(obj)
    if (turnDone) {
      const completed = resolveActiveAssistantMessage(data) || obj
      onTurnComplete?.(completed)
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
