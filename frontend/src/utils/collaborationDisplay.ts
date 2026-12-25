import type { ChatMessage, ChatTimelineEvent, CollaborationTaskStatus } from '@/api/chat/streamTypes'

/** Presentation projection; never expose runtime IDs or raw tool payloads. */
export interface CollaborationTaskView {
  id: string
  name: string
  sessionId: string
  runId: string
  displayName: string
  role?: string
  status: string
  waitReason?: CollaborationTaskStatus['wait_reason']
  progress?: { phase?: string; tool_name?: string; iteration?: number }
  latestMessage: string
}
const statuses = new Set(['queued', 'running', 'waiting', 'succeeded', 'failed', 'interrupted', 'cancelled', 'cancelling', 'needs_attention', 'paused', 'timed_out', 'taken_over'])

export function collaborationStatusKey(status: string, reason?: CollaborationTaskView['waitReason']): string {
  if (reason && ['waiting', 'needs_attention', 'running'].includes(status)
    && ['ask_user', 'tool_approval', 'mcp_oauth', 'product_reply'].includes(reason)) {
    return `teamActivity.wait.${reason}`
  }
  return ['paused', 'timed_out', 'taken_over'].includes(status)
    ? `teamActivity.status.${status}`
    : `agentStream.collaboration.status.${statuses.has(status) ? status : 'unknown'}`
}

function toolName(value: unknown): string | undefined {
  return typeof value === 'string' && /^[\w.:-]{1,128}$/.test(value) ? value : undefined
}

/** Keep the handler's original events for SSE resumption. The child viewer
 * gets only answer text, artifacts and a ledger of tool names/outcomes. */
export function childAnswerView(message: ChatMessage, answerText: (text: string) => string): ChatMessage {
  const events: ChatTimelineEvent[] = []
  for (const event of message.agentEventStream || []) {
    const { type, event_id, timestamp, iteration, done } = event
    if (type === 'answer' && !event.superseded && !event.intermediate_answer) {
      events.push({ type, event_id, timestamp, iteration, done, content: answerText(event.content || ''),
        truncated: event.truncated, is_fallback: event.is_fallback })
    } else if (type === 'tool_call' && event.tool_name !== 'thinking' && toolName(event.tool_name)) {
      events.push({ type, event_id, timestamp, iteration, done, tool_name: event.tool_name,
        tool_call_id: event.tool_call_id, pending: event.pending, canceled: event.canceled, success: event.success })
    }
  }
  const { id, assistant_message_id, role, is_completed, isAgentMode, run_state,
    artifacts, artifactsCollecting, artifactsPendingCount, agent_duration_ms } = message
  return { id, assistant_message_id, role, is_completed, isAgentMode, run_state,
    artifacts, artifactsCollecting, artifactsPendingCount, agent_duration_ms,
    content: answerText(message.content || ''), agentEventStream: events }
}

export function collaborationTasks(snapshot: unknown): CollaborationTaskView[] {
  const tasks = (snapshot as any)?.tasks
  if (!Array.isArray(tasks)) return []
  return tasks.filter((task: any) => task && typeof task === 'object').map((task: any, index: number) => {
    const latest = task.latest_message
    const message = typeof latest === 'string' ? latest : latest?.content ?? latest?.message
    return {
      id: String(task.id || task.member_id || task.name || task.task_name || index),
      name: String(task.name || task.task_name || ''),
      sessionId: String(task.session_id || ''),
      runId: String(task.run_id || ''),
      displayName: String(task.display_name || task.name || task.task_name || ''),
      role: typeof task.role === 'string' ? task.role : undefined,
      waitReason: task.wait_reason,
      status: task.cancel_requested && ['queued', 'running', 'waiting', 'paused'].includes(task.status)
        ? 'cancelling' : statuses.has(task.status) ? task.status : 'unknown',
      progress: task.progress && typeof task.progress === 'object' ? {
        phase: task.progress.phase, tool_name: toolName(task.progress.tool_name), iteration: task.progress.iteration,
      } : undefined,
      latestMessage: typeof message === 'string' ? message : '',
    }
  })
}
export const DELEGATE_AGENT_ACTIONS = new Set([
  'list',
  'assign',
  'followup',
  'wait',
  'team',
  'deliver_files',
  'save_files',
  'read_file',
  'cite',
  'read_original',
  'include_original',
  'send_message',
  'interrupt',
])

export const DELEGATE_EVIDENCE_ACTIONS = new Set([
  'deliver_files',
  'save_files',
  'read_file',
  'cite',
  'read_original',
  'include_original',
])

const SAFE_ERROR_CODE_RE = /^[a-z0-9_.-]{1,64}$/i
const OMITTED_HISTORY_RE = /^(?:Tool completed \((?:[^)]+;\s*)?payload omitted from history\)|Product consultation \((?:[^)]+)\)|Product consultation completed \(details omitted from history\))$/i

export interface MemberFailureSummary {
  code: string
  dispatch?: string
  retryable?: boolean
  next?: string
  reason?: string
}

export interface ProductConsultationTargetSummary {
  label: string
  status?: string
}

export interface ProductConsultationSummary {
  targets: ProductConsultationTargetSummary[]
  status?: string
  sourceCount?: number
  code?: string
  dispatch?: string
  retryable?: boolean
  next?: string
  reason?: string
  externalReason?: string
  hasStructuredData: boolean
}

function safeShortString(value: unknown, maxLength = 500): string | undefined {
  if (typeof value !== 'string') return undefined
  const trimmed = value.trim()
  if (!trimmed) return undefined
  return trimmed.length > maxLength ? trimmed.slice(0, maxLength) : trimmed
}

/** Extract only allow-listed action verbs for delegate_agent / delegate_evidence without leaking raw args. */
export function delegateAgentAction(event: any): string | undefined {
  if (event?.tool_name !== 'delegate_agent' && event?.tool_name !== 'delegate_evidence') return undefined
  const raw = typeof event?.arguments?.action === 'string'
    ? event.arguments.action
    : typeof event?.tool_data?.action === 'string'
      ? event.tool_data.action
      : undefined
  const action = raw?.trim()
  if (!action) return undefined
  if (event.tool_name === 'delegate_evidence') {
    return DELEGATE_EVIDENCE_ACTIONS.has(action) ? action : undefined
  }
  return DELEGATE_AGENT_ACTIONS.has(action) ? action : undefined
}

/** Parse a MemberFailure JSON string or object using an explicit field allow-list. */
export function parseMemberFailure(error: unknown): MemberFailureSummary | null {
  let obj: Record<string, unknown> | null = null
  if (typeof error === 'string') {
    const trimmed = error.trim()
    if (!trimmed.startsWith('{') || !trimmed.endsWith('}')) return null
    try {
      const parsed = JSON.parse(trimmed)
      if (parsed && typeof parsed === 'object' && !Array.isArray(parsed)) {
        obj = parsed as Record<string, unknown>
      }
    } catch {
      return null
    }
  } else if (error && typeof error === 'object' && !Array.isArray(error)) {
    obj = error as Record<string, unknown>
  }
  if (!obj) return null
  const code = safeShortString(obj.code, 64)
  if (!code || !SAFE_ERROR_CODE_RE.test(code)) return null
  return {
    code,
    dispatch: safeShortString(obj.dispatch, 64),
    retryable: typeof obj.retryable === 'boolean' ? obj.retryable : undefined,
    next: safeShortString(obj.next, 500),
    reason: safeShortString(obj.reason, 500),
  }
}

export function isOmittedHistoryPlaceholder(text: unknown): boolean {
  return typeof text === 'string' && OMITTED_HISTORY_RE.test(text.trim())
}

/** Extract safe display fields for product_consultation / delegate_agent tool_data. */
export function summarizeProductConsultation(data: unknown): ProductConsultationSummary {
  const obj = data && typeof data === 'object' && !Array.isArray(data)
    ? data as Record<string, unknown>
    : {}
  const targets: ProductConsultationTargetSummary[] = []
  if (Array.isArray(obj.targets)) {
    for (const item of obj.targets) {
      if (typeof item === 'string') {
        const label = safeShortString(item, 120)
        if (label) targets.push({ label })
      } else if (item && typeof item === 'object' && !Array.isArray(item)) {
        const row = item as Record<string, unknown>
        const label = safeShortString(row.display_name, 120)
          || safeShortString(row.name, 120)
          || safeShortString(row.ref, 120)
        const status = safeShortString(row.status, 64)
        if (label) targets.push(status ? { label, status } : { label })
      }
    }
  }
  const status = safeShortString(obj.status, 64)
  const rawCount = obj.source_count
  const sourceCount = typeof rawCount === 'number' && Number.isFinite(rawCount) && rawCount >= 0
    ? Math.floor(rawCount)
    : undefined
  const codeRaw = safeShortString(obj.code, 64)
  const code = codeRaw && SAFE_ERROR_CODE_RE.test(codeRaw) ? codeRaw : undefined
  const dispatch = safeShortString(obj.dispatch, 64)
  const retryable = typeof obj.retryable === 'boolean' ? obj.retryable : undefined
  const next = safeShortString(obj.next, 500)
  const reason = safeShortString(obj.reason, 500)
  const externalReason = safeShortString(obj.external_reason, 500)
  const hasStructuredData = Boolean(
    targets.length > 0
    || status
    || sourceCount !== undefined
    || code
    || dispatch
    || retryable !== undefined
    || next
    || reason
    || externalReason,
  )
  return {
    targets,
    status,
    sourceCount,
    code,
    dispatch,
    retryable,
    next,
    reason,
    externalReason,
    hasStructuredData,
  }
}

function isWaitToolCall(event: any): boolean {
  if (event?.type !== 'tool_call') return false
  if (event.tool_name === 'wait_agent') return true
  return event.tool_name === 'delegate_agent' && delegateAgentAction(event) === 'wait'
}

function isListToolCall(event: any): boolean {
  if (event?.type !== 'tool_call') return false
  if (event.tool_name === 'list_agents') return true
  return event.tool_name === 'delegate_agent' && delegateAgentAction(event) === 'list'
}

function internalDelegateRefs(event: any): string[] {
  const assignments = event?.arguments?.assignments
  if (!Array.isArray(assignments) || assignments.length === 0) return []
  const refs: string[] = []
  for (const item of assignments) {
    const ref = item?.ref
    if (typeof ref !== 'string' || !ref.startsWith('internal:')) return []
    const name = ref.slice('internal:'.length).trim()
    if (!name) return []
    refs.push(name)
  }
  return refs
}

function matchDelegatedTasks(event: any, tasks: CollaborationTaskView[]): CollaborationTaskView[] {
  if (event?.type !== 'tool_call') return []
  if (event.tool_name === 'spawn_agent') {
    const found = tasks.find(t => t.id === event.tool_data?.member_id
      || t.name === event.arguments?.task_name || t.name === event.arguments?.name)
    return found ? [found] : []
  }
  if (event.tool_name === 'followup_task' && event.success !== false && !event.canceled) {
    const target = event.arguments?.target
    const found = tasks.find(t => t.id === target || t.name === target || `/root/${t.name}` === target)
    return found ? [found] : []
  }
  if (event.tool_name === 'delegate_agent') {
    const action = delegateAgentAction(event)
    const refs = internalDelegateRefs(event)
    if (!refs.length) return []
    if (action === 'assign') {
      const receipts = Array.isArray(event.tool_data?.receipts) ? event.tool_data.receipts : []
      const matched: CollaborationTaskView[] = []
      for (const ref of refs) {
        const receipt = receipts.find((r: any) => r?.task_name === ref)
        const task = tasks.find(t =>
          (receipt?.member_id && t.id === receipt.member_id)
          || (refs.length === 1 && event.tool_data?.member_id && t.id === event.tool_data.member_id)
          || t.name === ref)
        if (task && !matched.some(item => item.id === task.id)) matched.push(task)
      }
      return matched
    }
    if (action === 'followup' && refs.length === 1 && event.success !== false && !event.canceled) {
      const ref = refs[0]
      const found = tasks.find(t => t.id === ref || t.name === ref)
      return found ? [found] : []
    }
  }
  return []
}

export function collaborationWaitState(events: any[] = [], settled = false): 'waiting' | 'finished' | 'failed' | undefined {
  const waits = events.filter(isWaitToolCall)
  if (!waits.length) return undefined
  if (!settled && waits.some(event => event.pending && !event.canceled)) return 'waiting'
  return waits[waits.length - 1].success === false ? 'failed' : 'finished'
}
/** Current activity belongs at the live response tail, not the first wait call. */
export function collaborationActivity(events: any[], snapshot: unknown, settled = false): 'waiting' | 'approval' | undefined {
  if (settled || events.some(event => event?.type === 'stop' || event?.type === 'agent_complete')) return undefined
  if (collaborationWaitState(events) !== 'waiting') return undefined
  return events.some(isUnresolvedCollaborationPrompt) || collaborationTasks(snapshot).some(task =>
    task.status === 'waiting' && task.waitReason !== 'product_reply')
    ? 'approval' : 'waiting'
}
/** All wait polls share the task panel; they must not multiply timeline rows. */
export function withoutCollaborationWaits(events: any[]): any[] {
  return events.filter(event => !isWaitToolCall(event))
}

export function isCollaborationTaskActive(status: string): boolean {
  return ['queued', 'running', 'waiting', 'cancelling'].includes(status)
}
export function isUnresolvedCollaborationPrompt(event: any): boolean {
  return ['tool_approval_required', 'agent_prompt_required', 'mcp_oauth_required'].includes(event?.type)
    && !event.resolved && !event.canceled && !event.abandoned
}
/** Count the actual calls, including calls represented by the task panel. */
export function countToolCalls(events: any[]): number {
  const calls = events.filter(event => event?.type === 'tool_call')
  const ids = new Set(calls.map(event => event.tool_call_id).filter(Boolean))
  return ids.size + calls.filter(event => !event.tool_call_id).length
}

/** Keep child rows at their spawn/continuation location, including restored snapshots. */
export function collaborationTimeline(events: any[], snapshot: unknown, settled = false, panelMounted = false): any[] {
  const tasks = collaborationTasks(snapshot)
  const seen = new Set<string>()
  const result: any[] = []
  const waitState = collaborationWaitState(events, settled)
  const lastWait = events.filter(isWaitToolCall).at(-1)
  for (const event of events) {
    const matched = matchDelegatedTasks(event, tasks)
    if (matched.length) {
      for (const task of matched) {
        if (!panelMounted && !seen.has(task.id)) result.push({ type: 'child_task', event_id: `child-${task.id}`, task, timestamp: event.timestamp })
        seen.add(task.id)
      }
      continue
    }
    if (tasks.length && isListToolCall(event)) continue
    if (isWaitToolCall(event)) {
      // Successful polls (including timeouts) are plumbing, not milestones.
      // Preserve an actual failure in the normal tool row for inspection.
      if (event === lastWait && waitState === 'failed') result.push(event)
      continue
    }
    result.push(event)
  }
  // Both expanded and collapsed panels own the group, including after denial.
  if (panelMounted) return result
  // A restored segment may lack the original spawn calls. Keep orphan rows in
  // the transcript before its answer, never in a separate top status panel.
  const missing = tasks.filter(t => !seen.has(t.id)).map(task => ({ type: 'child_task', event_id: `child-${task.id}`, task }))
  const answer = result.findIndex(e => e.type === 'answer' && !e.superseded)
  result.splice(answer < 0 ? result.length : answer, 0, ...missing)
  return result
}
