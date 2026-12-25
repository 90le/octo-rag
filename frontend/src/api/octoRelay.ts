import { get, post, put } from '@/utils/request'

export interface RelayDestination {
  account_id: string
  group_id: string
  bot_uid: string
}

export interface RelayTarget extends RelayDestination {
  id: string
  name?: string
  responsibility?: string
  scope_ids?: string[]
  agent_count?: number
  enabled: boolean
  revision: number
  pending?: boolean
  active_revision?: number
}

export interface RelayRule {
  purpose?: '' | 'consult' | 'request'
  consult_expired?: boolean
  audience_policy?: 'strict' | 'group'
  name: string
  short_name?: string
  responsibility: string
  business_context?: string
  // Legacy rule metadata only. Never import or edit these terms.
  answer_exclusions?: string[]
  reuse_policy?: 'auto' | 'fresh'
  aliases: string[]
  exclusions: string[]
  positive_examples: string[]
  negative_examples: string[]
  scope_ids: string[]
  roles: ('owner' | 'admin' | 'member')[]
  strategy: 'auto' | 'local_first' | 'product_first' | 'joint' | 'local_only'
}

export type RelayView = RelayTarget & {
  rule: RelayRule | null
  active_rule?: RelayRule
  history?: number[]
}
export type RelayProfile = Pick<RelayRule, 'name' | 'responsibility' | 'business_context' | 'positive_examples' | 'negative_examples'>
  & Partial<Pick<RelayRule, 'short_name' | 'aliases' | 'exclusions'>>
export type RelayProfilePreview = RelayProfile & { knowledge_date?: string }
export type RelayBot = { bot_uid: string; name: string }
export interface RelayMembership {
  membership: 'verified'
  member_count: number
  bot_count: number
  enabled: boolean
  revision: number
  delegation: 'not_checked'
  delivery: 'not_checked'
  affected_scopes?: { id: string; display_name: string }[]
  blocked_reason?: 'local_only' | 'source_unavailable' | 'admin_required' | 'audience_unverified' | 'pending_delivery'
  effective_audience_policy?: 'strict' | 'group'
  confirmation_token?: string
  expires_at?: number
}

interface RelayConfirmation {
  revision: number
  confirmation_token: string
  consult_expired: boolean
  audience_policy: NonNullable<RelayRule['audience_policy']>
}
type RelayState = Pick<RelayTarget, 'enabled' | 'revision'>

type Response<T> = { success: boolean; data: T }
const root = '/api/v1/octo/relay'
const endpoint = (id: string) => root + '/targets/' + encodeURIComponent(id)

export const previewRelayProfile = (document: string) =>
  post<Response<{ draft: RelayProfilePreview; saved: false; sent: false }>>(root + '/profile/preview', { document })
export const relayBots = (account_id: string, group_id: string) =>
  get<Response<RelayBot[]>>(root + '/bots?' + new URLSearchParams({ account_id, group_id }))
export const relayTargets = (offset: number) =>
  get<Response<RelayTarget[]>>(root + '/targets?offset=' + offset + '&catalog=1')
export const registerRelay = ({ account_id, group_id, bot_uid }: RelayDestination) =>
  post<Response<RelayTarget>>(root + '/targets', { account_id, group_id, bot_uid })
export const readRelayRule = (id: string, revision?: number) =>
  get<Response<RelayView>>(endpoint(id) + '/rule' + (revision == null ? '' : '?revision=' + revision))
export const saveRelayRule = (id: string, revision: number, rule: RelayRule) =>
  put<Response<RelayView>>(endpoint(id) + '/rule', { revision, rule })
export const preflightRelay = (id: string, revision: number) =>
  post<Response<RelayMembership>>(endpoint(id) + '/preflight', { revision })
export const enableRelay = (id: string, confirmation: RelayConfirmation) =>
  post<Response<RelayState>>(endpoint(id) + '/enable', confirmation)
export const pauseRelay = (id: string, revision: number) =>
  post<Response<RelayState>>(endpoint(id) + '/pause', { revision })

export interface RelayOperations {
  revision: number
  enabled: boolean
  active: number
  limit: number
  pending: number
  submitted: number
  delivered: number
  unknown: number
  expired: number
  insufficient: number
  answer_rate: number | null
  last_delivered_at: string | null
}

export const relayOperations = (id: string) => get<Response<RelayOperations>>(endpoint(id) + '/operations')
export interface RelaySimulation {
  candidate: boolean
  reason?: string
  primary_blocker?: string
  fix_path?: string
  action?: 'local' | 'delegate' | 'clarify' | 'compare' | 'refuse' | 'local_first'
  proposed_question?: string
  assignment_valid?: boolean
  revision: number
  dry_run: true
  sent: false
}
export const simulateRelay = (id: string, input: {
  scope_id: string; role: string; question: string; agent_id?: string; local_only?: boolean; no_delegation?: boolean
}) => post<Response<RelaySimulation>>(endpoint(id) + '/preview', input, input.agent_id ? { timeout: 50000 } : undefined)

export interface RelayAvailability {
  id: string
  name: string
  short_name?: string
  reason: string
  responded: boolean
}

export const relayAvailability = (agent_id: string, scope_id: string, role: string) =>
  get<Response<RelayAvailability[]>>(root + '/availability?' + new URLSearchParams({ agent_id, scope_id, role }))
