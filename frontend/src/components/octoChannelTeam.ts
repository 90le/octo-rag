import type { CollaborationConfig, CollaborationPolicyField } from '@/api/chat/collaboration'
import { defaultCollaborationSeconds, validCollaborationLimits } from './collaborationLimits'
import { policyExplicitFields } from '../utils/collaborationPolicy'

export type ChannelTeam = Required<Pick<CollaborationConfig, 'mode' | 'max_concurrency' | 'timeout_seconds'>> & {
  policy_version: number
  policy_explicit: CollaborationPolicyField[]
  progress_card: boolean
  show_names: boolean
  show_tools: boolean
  allow_admin_stop: boolean
  allow_dm_external_relay: boolean
}

const defaults: ChannelTeam = {
  mode: 'auto',
  max_concurrency: 4,
  timeout_seconds: 0,
  policy_version: 1,
  policy_explicit: ['mode', 'max_concurrency', 'timeout_seconds'],
  progress_card: true,
  show_names: true,
  show_tools: true,
  allow_admin_stop: true,
  allow_dm_external_relay: false,
}

// A channel controls execution and public presentation only. Never copy agent
// members, model pricing or any unrecognised server fields into the write.
export function channelTeamPayload(draft: ChannelTeam): ChannelTeam | null {
  const {
    mode, max_concurrency, timeout_seconds, policy_version, progress_card,
    show_names, show_tools, allow_admin_stop, allow_dm_external_relay,
  } = draft
  const normalizedVersion = policy_version == null ? 1 : policy_version
  if (![0, 1].includes(normalizedVersion)) return null
  const allowedExplicit = new Set<string>([
    'mode', 'max_concurrency', 'timeout_seconds', 'model_call_limit',
    'token_limit', 'cost_limit', 'cost_currency',
  ])
  if (draft.policy_explicit != null && (!Array.isArray(draft.policy_explicit)
    || draft.policy_explicit.some(field => !allowedExplicit.has(field)))) return null
  if (!['auto', 'required', 'off'].includes(mode) || !validCollaborationLimits(max_concurrency, timeout_seconds) ||
      ![progress_card, show_names, show_tools, allow_admin_stop, allow_dm_external_relay].every(value => typeof value === 'boolean')) return null
  const payload: ChannelTeam = {
    mode, max_concurrency, timeout_seconds, policy_version: normalizedVersion,
    policy_explicit: policyExplicitFields({ ...draft, policy_version: normalizedVersion }),
    progress_card, show_names, show_tools, allow_admin_stop, allow_dm_external_relay,
  }
  return payload
}

export function readChannelTeam(raw?: unknown): ChannelTeam | null {
  if (raw === undefined) return {
    ...defaults, policy_explicit: [...defaults.policy_explicit],
  }
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null
  const record = raw as Record<string, unknown>
  const known: Record<string, unknown> = {}
  for (const key of Object.keys(defaults)) {
    if (Object.hasOwn(record, key)) known[key] = record[key]
  }
  const rawVersion = known.policy_version
  if (rawVersion != null && rawVersion !== 0 && rawVersion !== 1) return null
  const legacy = rawVersion == null || rawVersion === 0
  const rawMode = known.mode ?? defaults.mode
  const implicitLegacyTimeout = legacy && rawMode !== 'off' ? defaultCollaborationSeconds : 0
  const timeout = known.timeout_seconds == null && legacy ? implicitLegacyTimeout : known.timeout_seconds
  const candidate = {
    ...defaults,
    ...known,
    timeout_seconds: timeout ?? defaults.timeout_seconds,
    policy_version: legacy ? 0 : 1,
    policy_explicit: Array.isArray(known.policy_explicit) ? known.policy_explicit : [],
  }
  return channelTeamPayload(candidate as ChannelTeam)
}

// The server merges a partial team into the latest persisted policy. Editing
// one switch should not overwrite another administrator's concurrency limit.
export function channelTeamPatch(team: ChannelTeam, stored: unknown): Partial<ChannelTeam> | undefined {
  const before = readChannelTeam(stored)
  if (!before) return undefined
  const fields = [
    'mode', 'max_concurrency', 'timeout_seconds', 'progress_card',
    'show_names', 'show_tools', 'allow_admin_stop', 'allow_dm_external_relay',
  ] as const
  const changed = fields.filter(key => team[key] !== before[key])
  if (!changed.length) return undefined
  const patch: Partial<ChannelTeam> = Object.fromEntries(
    changed.map(key => [key, team[key]]),
  ) as Partial<ChannelTeam>
  const core = changed.filter(key => ['mode', 'max_concurrency', 'timeout_seconds'].includes(key)) as CollaborationPolicyField[]
  if (core.length && (before.policy_version >= 1 || core.includes('timeout_seconds'))) {
    patch.policy_version = 1
    patch.policy_explicit = policyExplicitFields({
      ...before,
      ...patch,
      policy_version: 1,
      policy_explicit: [...(before.policy_explicit || []), ...core],
    } as CollaborationConfig)
  }
  return patch
}
