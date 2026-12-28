import { markRaw } from 'vue'
import { approvalEventFromRecord } from '../../views/chat/components/hostApproval.ts'
import { parseThinkBlocks } from '../../utils/thinkBlocks.ts'
import { ensureRagPipelineHistoryStream } from '../../utils/rag-pipeline-history.ts'
import { isInterruptedTurn, persistedAssistantId, steerStepEvents } from '../../utils/steerStreamFork.ts'
import type {
  ChatMessage,
  ChatTimelineEvent,
  CollaborationStatus,
  CollaborationTaskStatus,
  DurablePromptRecord,
  DurablePromptRequest,
  DurablePromptResponse,
  ReferencesStreamEvent,
  StreamKnowledgeReference,
  TokenUsage,
} from './types.ts'

const TERMINAL_COLLABORATION_STATES = new Set([
  'succeeded', 'completed', 'failed', 'interrupted', 'cancelled', 'canceled', 'timed_out', 'taken_over',
])

const AWAITING_INPUT = 'awaiting_input'
const PROMPT_CARD_TYPES = new Set(['tool_approval_required', 'agent_prompt_required'])

/** Merge HTTP controls and SSE with the same ordering rules. Private usage
 * belongs to the authorized, short-lived panel only, never the transcript. */
export function mergeCollaborationStatus(
  previous: CollaborationStatus | undefined,
  snapshot: CollaborationStatus,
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
  return {
    group_id: snapshot.group_id,
    revision: snapshot.revision,
    status: snapshot.status,
    tasks,
    ...(plan === undefined ? {} : { plan_revision: plan }),
    ...(snapshot.no_files === true || previous?.no_files ? { no_files: true } : {}),
  }
}

/** Whether e is the card of a prompt the user answers (approval, question). */
export function isPromptCard(e: ChatMessage | ChatTimelineEvent | undefined): boolean {
  return PROMPT_CARD_TYPES.has(String(e?.type || ''))
}

export function isAwaitingInput(message: ChatMessage | undefined): boolean {
  return message?.run_state === AWAITING_INPUT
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
      request: p.delegated_task ? { ...request, question: `${p.delegated_task}: ${request.question || ''}` } : request,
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
export function askUserHistoryCard(toolCallId: string, data: Record<string, unknown>): ChatTimelineEvent {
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

export function extractKnowledgeReferences(data: ReferencesStreamEvent): StreamKnowledgeReference[] {
  const refs =
    data.knowledge_references ||
    data.data?.references ||
    data.data?.knowledge_references ||
    []
  return Array.isArray(refs) ? refs : []
}

export function shouldRenderAssistantMessage(session: ChatMessage): boolean {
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

export function shouldShowGlobalTypingIndicator(
  messages: ChatMessage[],
  isLoading: boolean,
  isRecovering = false,
): boolean {
  if (!isLoading && !isRecovering) return false
  if (messages.some((m) => m.role === 'assistant' && m.isAgentMode && !m.is_completed && !isInterruptedTurn(m))) {
    return false
  }
  return true
}

export function recomposeAgentAnswer(message: ChatMessage): string {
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

export const agentStepsAreTruncated = (agentSteps: unknown[] | undefined): boolean =>
  Array.isArray(agentSteps) &&
  agentSteps.some((step) => (step as ChatMessage | undefined)?.truncated === true)

// Steering splits presentation, not the collaboration group. Its current
// snapshot appears only on the last assistant segment of the parent turn.
export function consolidateCollaborationStatus(messagesList: ChatMessage[]): void {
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

export function reconstructEventStreamFromSteps(
  agentSteps: unknown[],
  messageContent: string,
  isCompleted = false,
  isFallback = false,
  agentDurationMs = 0,
  usage?: TokenUsage,
): ChatTimelineEvent[] {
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
        events.push({
          type: 'progress',
          event_id: typeof step.progress_event_id === 'string' && step.progress_event_id ? step.progress_event_id : `step-${step.iteration}-progress`,
          content: progressText,
          done: true,
          iteration: typeof step.iteration === 'number' ? step.iteration : undefined,
          timestamp: stepTimestamp || undefined,
        })
      }
      if (!progressText && preambleText && step.intermediate_answer) {
        events.push({
          type: 'answer',
          event_id: `step-${step.iteration}-answer`,
          content: preambleText,
          done: true,
          intermediate_answer: true,
          timestamp: stepTimestamp || undefined,
        })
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
          // Retired browser calls may contain credentials, receipts and private URLs.
          // Drop the entire call before interpreting any saved display type.
          if (toolCall.name === 'local_browser' || target?.name === 'local_browser') return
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

/** Quick-answer sessions: restore flags lost after history reload. */
export function restoreQuickAnswerFlags(
  item: ChatMessage,
  willContinueStream: boolean,
  isAgentStreamSession: () => boolean,
): void {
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

export function hydrateHistoryMessage(
  raw: ChatMessage,
  preserveIncompleteStreamReactive: boolean,
  isAgentStreamSession: () => boolean,
): ChatMessage {
  const item = preserveIncompleteStreamReactive ? raw : { ...raw }
  if (item.collaboration_status || item.collaborationStatus) {
    item.collaborationStatus = mergeCollaborationStatus(undefined, (item.collaboration_status || item.collaborationStatus)!)
    delete item.collaboration_status
  }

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

  restoreQuickAnswerFlags(item, willContinueStream, isAgentStreamSession)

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

  return item
}
