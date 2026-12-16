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
export function collaborationWaitState(events: any[] = [], settled = false): 'waiting' | 'finished' | 'failed' | undefined {
  const waits = events.filter(event => event?.type === 'tool_call' && event.tool_name === 'wait_agent')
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
  return events.filter(event => !(event?.type === 'tool_call' && event.tool_name === 'wait_agent'))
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
  const lastWait = events.filter(event => event?.type === 'tool_call' && event.tool_name === 'wait_agent').at(-1)
  for (const event of events) {
    if (event.type === 'tool_call' && (event.tool_name === 'spawn_agent'
      || (event.tool_name === 'followup_task' && event.success !== false && !event.canceled))) {
      const target = event.arguments?.target
      const task = tasks.find(t => event.tool_name === 'followup_task'
        ? t.id === target || t.name === target || `/root/${t.name}` === target
        : t.id === event.tool_data?.member_id
          || t.name === event.arguments?.task_name || t.name === event.arguments?.name)
      if (task) {
        if (!panelMounted && !seen.has(task.id)) result.push({ type: 'child_task', event_id: `child-${task.id}`, task, timestamp: event.timestamp })
        seen.add(task.id)
        continue
      }
    }
    if (tasks.length && event.type === 'tool_call' && event.tool_name === 'list_agents') continue
    if (event.type === 'tool_call' && event.tool_name === 'wait_agent') {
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
