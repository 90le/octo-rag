export const flags = ['enabled', 'im', 'web', 'personal_cleanup', 'restore_history'] as const
export const limits = ['session_bytes', 'user_bytes', 'tenant_bytes', 'file_bytes', 'idle_days', 'versions', 'reminder_days', 'trash_days'] as const
type Flag = typeof flags[number]
type Limit = typeof limits[number]
export type Policy = Partial<Record<Flag, boolean | null> & Record<Limit, number | null>>
export type Draft = Record<Flag | Limit, string>
export interface PolicyScope {
  tenant: string
  actor: string
  config: string
}

export function samePolicyScope(actual: PolicyScope | undefined, expected: PolicyScope) {
  return !!actual && !!expected.tenant && !!expected.actor &&
    actual.tenant === expected.tenant && actual.actor === expected.actor && actual.config === expected.config
}

export function policyFailure(err: { $httpStatus?: number; status?: number } | null) {
  const status = err?.$httpStatus ?? err?.status
  return { hide: status === 401 || status === 403, message: status === 409 ? 'conflict' : 'failed' }
}

export interface PolicyView {
  scope: PolicyScope
  preview_token?: string
  revision: number
  defaults: Policy
  override?: Policy
  backend?: string
  shorter_retention?: boolean
  preview: Record<'im' | 'web', {
    allowed_by_settings: boolean
    personal_cleanup: boolean
    restore_history: boolean
    denied_by?: string
    limits: Record<Limit, number>
    sources: Record<Limit, string>
  }>
}

export function toDraft(policy: Policy): Draft {
  return Object.fromEntries([...flags, ...limits].map(k => [k, String(policy[k] ?? '')])) as Draft
}

export function changes(before: Draft, after: Draft): Policy | null {
  const patch: Policy = {}
  for (const k of flags) {
    if (before[k] === after[k]) continue
    if (!['', 'true', 'false'].includes(after[k])) return null
    patch[k] = after[k] === '' ? null : after[k] === 'true'
  }
  for (const k of limits) {
    if (before[k] === after[k]) continue
    if (!after[k]) { patch[k] = null; continue }
    const value = Number(after[k])
    const max = k === 'versions' ? 1000000 : k.endsWith('_days') ? 36500 : Number.MAX_SAFE_INTEGER
    if (!/^\d+$/.test(after[k]) || !Number.isSafeInteger(value) || value > max) return null
    patch[k] = value
  }
  return patch
}

export function policyURL(id?: string) {
  const path = id ? `${encodeURIComponent(id)}/persistence-policy` : 'workspace-policy/persistence'
  return `/api/v1/sandbox-configs/${path}`
}
