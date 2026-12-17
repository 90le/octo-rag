import type { CollaborationConfig } from '@/api/chat/collaboration'
import { defaultCollaborationSeconds, validCollaborationLimits } from './collaborationLimits'

export type ChannelTeam = Required<Pick<CollaborationConfig, 'mode' | 'max_concurrency' | 'timeout_seconds'>> & {
  progress_card: boolean
  show_names: boolean
  show_tools: boolean
  allow_admin_stop: boolean
}

const defaults: ChannelTeam = {
  mode: 'auto',
  max_concurrency: 4,
  timeout_seconds: defaultCollaborationSeconds,
  progress_card: true,
  show_names: true,
  show_tools: true,
  allow_admin_stop: true,
}

// A channel controls execution and public presentation only. Never copy agent
// members, model pricing or any unrecognised server fields into the write.
export function channelTeamPayload(draft: ChannelTeam): ChannelTeam | null {
  const { mode, max_concurrency, timeout_seconds, progress_card, show_names, show_tools, allow_admin_stop } = draft
  if (!['auto', 'required', 'off'].includes(mode) || !validCollaborationLimits(max_concurrency, timeout_seconds) ||
      ![progress_card, show_names, show_tools, allow_admin_stop].every(value => typeof value === 'boolean')) return null
  return { mode, max_concurrency, timeout_seconds, progress_card, show_names, show_tools, allow_admin_stop }
}

export function readChannelTeam(raw?: unknown): ChannelTeam | null {
  if (raw === undefined) return { ...defaults }
  if (!raw || typeof raw !== 'object' || Array.isArray(raw) ||
      Object.keys(raw).some(key => !Object.hasOwn(defaults, key))) return null
  return channelTeamPayload({ ...defaults, ...raw })
}

// The server merges a partial team into the latest persisted policy. Editing
// one switch should not overwrite another administrator's concurrency limit.
export function channelTeamPatch(team: ChannelTeam, stored: unknown): Partial<ChannelTeam> | undefined {
  const before = readChannelTeam(stored)
  if (!before) return undefined
  const changed = Object.entries(team).filter(([key, value]) => value !== before[key as keyof ChannelTeam])
  return changed.length ? Object.fromEntries(changed) : undefined
}
