import type {
  CollaborationAction, CollaborationError, CollaborationStatus, CollaborationTaskStatus, CollaborationUsage,
} from '@/api/chat/streamTypes'

const actionOrder: CollaborationAction[] = ['pause', 'resume', 'retry', 'takeover']
export const MAX_TAKEOVER_BYTES = 16_000

export function takeoverBytes(content: string) {
  return content.includes('\0') ? 0 : new TextEncoder().encode(content.trim()).length
}

export function availableActions(task?: CollaborationTaskStatus): CollaborationAction[] {
  if (!task?.id || !task.run_id || task.prompt_id || !Number.isSafeInteger(task.control_version)
    || task.control_version! < 0 || !Array.isArray(task.actions)) return []
  return actionOrder.filter(action => task.actions!.includes(action))
}

export function controlPayload(task: CollaborationTaskStatus, action: CollaborationAction, content = '') {
  if (!availableActions(task).includes(action)) throw new Error('Unavailable action')
  const base = { run_id: task.run_id, action, control_version: task.control_version! }
  if (action !== 'takeover') return base
  const bytes = takeoverBytes(content)
  if (!bytes || bytes > MAX_TAKEOVER_BYTES) throw new Error('Invalid takeover size')
  return { ...base, content: content.trim() }
}

export function sameControl(task?: CollaborationTaskStatus, other?: CollaborationTaskStatus) {
  return !!task?.id && !!task.run_id && !!other && task.id === other.id && task.run_id === other.run_id
    && task.session_id === other.session_id && task.prompt_id === other.prompt_id
    && task.control_version === other.control_version
}

export function teamSummary(snapshot: CollaborationStatus, parentDone: boolean) {
  const states = snapshot.tasks.map(task => task.status)
  const total = states.length
  const finished = states.filter(status => ['succeeded', 'taken_over'].includes(status)).length
  const failed = states.filter(status => ['failed', 'interrupted', 'timed_out', 'cancelled'].includes(status)).length
  const pending = snapshot.tasks.filter(task => task.wait_reason !== 'product_reply'
    && ['waiting', 'needs_attention', 'paused'].includes(task.status)).length
  let phase: string = snapshot.status || 'active'
  if (phase === 'active') {
    if (parentDone) phase = 'completed'
    else if (total > 0 && finished + failed === total) phase = 'summarizing'
  }
  if (phase === 'completed' && finished && (failed || states.includes('needs_attention'))) phase = 'partial'
  if (snapshot.stop_reason === 'no_progress') phase = 'attention'
  return { total, finished, failed, pending, phase }
}

/** Confirm identity and generation before using a private HTTP response.
 * A newer tool heartbeat alone does not invalidate a control version. */
export function taskDetails(snapshot: CollaborationStatus, authorized: CollaborationStatus | undefined, admin: boolean) {
  const details = new Map<string, { actions: CollaborationAction[]; usage?: CollaborationUsage }>()
  if (!authorized || authorized.group_id !== snapshot.group_id || authorized.revision > snapshot.revision) return details
  for (const task of snapshot.tasks) {
    const remote = authorized.tasks.find(other => sameControl(task, other))
    if (!remote) continue
    const allowed = availableActions(remote)
    const actions = snapshot.status === 'active' && authorized.status === 'active' && task.status === remote.status
      ? availableActions(task).filter(action => allowed.includes(action))
      : []
    const usage = admin && task.status === remote.status && remote.usage && validUsage(remote.usage)
      ? remote.usage : undefined
    details.set(task.id, { actions, usage })
  }
  return details
}

function validUsage(usage: CollaborationUsage) {
  return [usage.prompt_tokens, usage.completion_tokens, usage.total_tokens]
    .every(value => Number.isSafeInteger(value) && value >= 0)
}

export function usageTotals(values: Array<CollaborationUsage | undefined>) {
  const costs = new Map<string, number>()
  let tokens = 0
  let measured = 0
  let priced = 0
  for (const usage of values) {
    if (!usage || !validUsage(usage)) continue
    tokens += usage.total_tokens
    measured++
    const { currency, estimated_cost: cost } = usage
    if ((currency === 'USD' || currency === 'CNY') && typeof cost === 'number' && Number.isFinite(cost) && cost >= 0) {
      costs.set(currency, (costs.get(currency) || 0) + cost)
      priced++
    }
  }
  return { tokens, measured, priced, costs }
}

const publicReasons = new Set<CollaborationError>([
  'failed', 'timed_out', 'output_limit', 'uncertain', 'cancelled', 'budget_exhausted',
  'no_progress', 'admin_stop', 'model_cost_bound', 'model_cost_budget',
  'model_token_bound', 'model_token_budget', 'deadline', 'lease_lost', 'user_stop', 'access_changed', 'task_budget', 'history_limit', 'interrupted',
])

/** Limit group reasons to public keys from a matching live status read. */
export function teamIncidents(snapshot: CollaborationStatus, verified?: CollaborationStatus) {
  if (!verified || snapshot.group_id !== verified.group_id || snapshot.revision !== verified.revision
    || snapshot.plan_revision !== verified.plan_revision) return []
  const first = verified.first_issue?.code
  const stop = verified.stop_reason
  const out: { label: 'firstIssue' | 'stopReason'; code: CollaborationError }[] = []
  if (first && publicReasons.has(first)) out.push({ label: 'firstIssue', code: first })
  if (stop && first !== stop && publicReasons.has(stop)) out.push({ label: 'stopReason', code: stop })
  return out
}

/** Never treat a server diagnostic or an unknown code as a translation key. */
export function taskErrorCode(task: CollaborationTaskStatus): CollaborationError | undefined {
  if (task.error && publicReasons.has(task.error)) return task.error
  return task.status === 'failed' ? 'failed' : undefined
}

export function canKeepTask(task: CollaborationTaskStatus) {
  if (!task.id || !task.run_id || task.prompt_id || task.error) return false
  return ['queued', 'running', 'paused', 'succeeded'].includes(task.status)
    || (task.status === 'waiting' && task.wait_reason === 'product_reply')
}

/** The reducer replaces snapshots. Progress/usage changes must not trigger GETs. */
export function sameTeamControls(a: CollaborationStatus, b: CollaborationStatus) {
  return a.group_id === b.group_id && a.status === b.status && a.plan_revision === b.plan_revision
    && a.tasks.length === b.tasks.length && a.tasks.every((task, i) => {
      const prior = b.tasks[i]
      return sameControl(task, prior) && task.status === prior.status && task.wait_reason === prior.wait_reason
        && task.error === prior.error && task.actions?.length === prior.actions?.length
        && (!task.actions || (Array.isArray(task.actions) && task.actions.every((action, j) => action === prior.actions?.[j])))
    })
}
