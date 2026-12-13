import { reactive } from 'vue'
import type { DeliveryTarget } from '@/api/octo-business'

export interface OctoOpsScopeState {
  keyword: string
  sourceValue: string // '' | 'type:group' | 'type:subarea' | 'type:dm' | 'scope:<id>'
  kbId: string
  lockedKbId: string
  channelId: string
  days: number // 7 | 14 | 30 | 0 (custom)
  customFrom: string
  customTo: string
}

function isoDateOffset(daysAgo: number): string {
  const d = new Date()
  d.setDate(d.getDate() - daysAgo)
  return d.toISOString().slice(0, 10)
}

export function createDefaultScope(): OctoOpsScopeState {
  return {
    keyword: '',
    sourceValue: '',
    kbId: '',
    lockedKbId: '',
    channelId: '',
    days: 14,
    customFrom: isoDateOffset(14),
    customTo: isoDateOffset(0),
  }
}

export const opsScope = reactive<OctoOpsScopeState>(createDefaultScope())

// The toolbar is shared across operations routes. Keep its choices within a
// workspace, including when the user switches tenants on an unrelated page.
let scopeWorkspace: string | undefined
export function bindOpsWorkspace(workspace: string) {
  if (scopeWorkspace === workspace) return
  scopeWorkspace = workspace
  Object.assign(opsScope, createDefaultScope())
}

export function resetOpsScope() {
  opsScope.keyword = ''
  opsScope.sourceValue = ''
  if (!opsScope.lockedKbId) {
    opsScope.kbId = ''
  }
  opsScope.channelId = ''
  opsScope.days = 14
}

export function resolveScopeQuery(state: OctoOpsScopeState): {
  scope_id: string
  source_type: string
  knowledge_base_id: string
  channel_id: string
  keyword: string
  from: string
  to: string
} {
  let scope_id = ''
  let source_type = ''
  if (state.sourceValue.startsWith('scope:')) {
    scope_id = state.sourceValue.slice(6)
  } else if (state.sourceValue.startsWith('type:')) {
    source_type = state.sourceValue.slice(5)
  }
  const now = new Date()
  let from: Date
  let to: Date = now
  if (state.days === 0 && state.customFrom && state.customTo) {
    const startStr = state.customFrom <= state.customTo ? state.customFrom : state.customTo
    const endStr = state.customFrom <= state.customTo ? state.customTo : state.customFrom
    from = new Date(`${startStr}T00:00:00+08:00`)
    to = new Date(new Date(`${endStr}T00:00:00+08:00`).getTime() + 86400_000)
  } else {
    const span = state.days || 14
    from = new Date(now.getTime() - span * 86400_000)
  }
  return {
    scope_id,
    source_type,
    knowledge_base_id: state.lockedKbId || state.kbId,
    channel_id: state.channelId,
    keyword: state.keyword.trim(),
    from: from.toISOString(),
    to: to.toISOString(),
  }
}

// Manual runs use the toolbar's inclusive Beijing calendar dates, but retain
// the subscription's own data scope. The API accepts an exclusive end time.
export function selectedReportDates(state: OctoOpsScopeState, now = Date.now()):
  | { from: string; to: string }
  | { error: 'required' | 'invalid' | 'tooLong' | 'future' } {
  if (state.days !== 0 || !state.customFrom || !state.customTo) {
    return { error: 'required' }
  }
  for (const value of [state.customFrom, state.customTo]) {
    const day = new Date(value + 'T00:00:00Z')
    if (!Number.isFinite(day.getTime()) || day.toISOString().slice(0, 10) !== value) {
      return { error: 'invalid' }
    }
  }
  const { from, to } = resolveScopeQuery(state)
  const start = Date.parse(from)
  const end = Date.parse(to)
  if (end - start > 93 * 86400_000) return { error: 'tooLong' }
  if (end - 86400_000 > now || start >= now) return { error: 'future' }
  return { from, to: new Date(Math.min(end, now)).toISOString() }
}

/**
 * Remaps selected multi-target delivery destinations when the operator switches
 * the sending Octo Bot, flagging destinations not belonging to the new Bot.
 */
export function partitionTargetsForBot(
  targets: DeliveryTarget[],
  validGroupKeys: Set<string>,
  verifiedFriendUIDs: Set<string>,
): { valid: DeliveryTarget[]; invalid: DeliveryTarget[] } {
  const valid: DeliveryTarget[] = []
  const invalid: DeliveryTarget[] = []
  for (const t of targets) {
    if (t.kind === 'group') {
      if (validGroupKeys.has(t.key)) valid.push(t)
      else invalid.push(t)
    } else if (t.kind === 'dm') {
      if (t.uid && verifiedFriendUIDs.has(t.uid)) valid.push(t)
      else invalid.push(t)
    }
  }
  return { valid, invalid }
}

/**
 * Computes R06-compliant default issue kind for a QA sample: technical, parse,
 * retrieval, or interrupted failures must default to 'bug', never 'missing'.
 */
export function defaultIssueKindForQA(row: {
  outcome?: string
  interrupted?: boolean
  unavailable_sources?: number
  review?: { suggestion?: string; reason?: string }
}): 'missing' | 'bug' | 'suggestion' {
  if (
    row.interrupted ||
    row.outcome === 'failed' ||
    row.outcome === 'retrieval_warning' ||
    (row.unavailable_sources || 0) > 0
  ) {
    return 'bug'
  }
  if (row.outcome === 'suspected_gap' || row.review?.suggestion === 'process') {
    return 'missing'
  }
  return 'suggestion'
}
