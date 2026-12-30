export const flags = ['enabled', 'im', 'web', 'personal_cleanup', 'restore_history'] as const
export const byteLimits = ['session_bytes', 'user_bytes', 'tenant_bytes', 'file_bytes'] as const
export const retentionLimits = ['idle_days', 'versions', 'reminder_days', 'trash_days'] as const
export const limits = [...byteLimits, ...retentionLimits] as const
export type ByteUnit = 'B' | 'MiB' | 'GiB'
export const IM_WORKSPACE_HARD_CAPS = {
  activeBytes: 128 * 1024 * 1024,
  fileBytes: 32 * 1024 * 1024,
  readBytes: 8 * 1024 * 1024,
  attachmentBytes: 20 * 1024 * 1024,
} as const

const factors = { B: 1, MiB: 1024 ** 2, GiB: 1024 ** 3 }

export function defaultUnitForLimit(key: string): ByteUnit {
  return key === 'file_bytes' ? 'MiB' : 'GiB'
}

export function formatBytesHuman(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`
  const units = [['GiB', factors.GiB], ['MiB', factors.MiB], ['KiB', 1024]] as const
  const [unit, factor] = units.find(([, size]) => bytes % size === 0)
    ?? units.find(([, size]) => bytes >= size)!
  return `${Number((bytes / factor).toFixed(2))} ${unit}`
}

export function formatBytesPair(before: number, after: number): [string, string] {
  const left = formatBytesHuman(before)
  const right = formatBytesHuman(after)
  return before !== after && left === right ? [`${before} B`, `${after} B`] : [left, right]
}

// Display rounding is never used to seed an editable quota.
export function bytesStringToUnitInput(raw: string, key: string): { amount: string; unit: ByteUnit } {
  if (raw === '' || raw === '0') return { amount: raw, unit: defaultUnitForLimit(key) }
  const bytes = Number(raw)
  if (/^\d+$/.test(raw) && Number.isSafeInteger(bytes) && bytes > 0) {
    for (const unit of ['GiB', 'MiB'] as const) {
      if (bytes % factors[unit] === 0) return { amount: String(bytes / factors[unit]), unit }
    }
  }
  return { amount: raw, unit: 'B' }
}

export function unitInputToBytesString(amount: string, unit: ByteUnit): string {
  const value = amount.trim()
  if (!value) return ''
  if (!/^\d+$/.test(value)) return '-1'
  const bytes = Number(value) * factors[unit]
  return Number.isSafeInteger(bytes) ? String(bytes) : '-1'
}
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
