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
  review_due?: boolean
  expired?: boolean
  enabled: boolean
  revision: number
}

export interface RelayRule {
  name: string
  responsibility: string
  knowledge_date?: string
  review_date?: string
  expires_on?: string
  business_context?: string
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
  history_revisions?: number[]
  historical_rule?: RelayRule
}
export type RelayProfile = Pick<RelayRule, 'name' | 'responsibility' | 'business_context' | 'answer_exclusions' | 'positive_examples' | 'negative_examples'>
  & Partial<Pick<RelayRule, 'aliases' | 'exclusions' | 'knowledge_date'>>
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
  blocked_reason?: 'local_only' | 'source_unavailable' | 'admin_required'
  confirmation_token?: string
  expires_at?: number
}

interface RelayConfirmation {
  candidate_rule?: RelayRule
  revision: number
  confirmation_token: string
  enable: true
}
type RelayState = Pick<RelayTarget, 'enabled' | 'revision'>

type Response<T> = { success: boolean; data: T }
const root = '/api/v1/octo/relay'
const endpoint = (id: string) => root + '/targets/' + encodeURIComponent(id)

export const previewRelayProfile = (document: string) =>
  post<Response<{ draft: RelayProfile; saved: false; sent: false }>>(root + '/profile/preview', { document })
export const relayBots = (account_id: string, group_id: string) =>
  get<Response<RelayBot[]>>(root + '/bots?' + new URLSearchParams({ account_id, group_id }))
export const relayTargets = (offset: number) =>
  get<Response<RelayTarget[]>>(root + '/targets?offset=' + offset + '&catalog=1')
export const registerRelay = ({ account_id, group_id, bot_uid }: RelayDestination) =>
  post<Response<RelayTarget>>(root + '/targets', { account_id, group_id, bot_uid })
export const readRelayRule = (id: string, revision?: number) =>
  get<Response<RelayView>>(endpoint(id) + '/rule' + (revision === undefined ? '' : '?history_revision=' + revision))
export const saveRelayRule = (id: string, revision: number, rule: RelayRule) =>
  put<Response<RelayView>>(endpoint(id) + '/rule', { revision, rule })
export const preflightRelay = (id: string, revision: number, candidate_rule?: RelayRule) =>
  post<Response<RelayMembership>>(endpoint(id) + '/preflight', { revision, ...(candidate_rule ? { candidate_rule } : {}) })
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
export interface RelayComparison {
  action: string
  reason: string
  strategy: string
  candidates: { name: string; revision: number; reason: string; selected: boolean }[]
  authorization: 'unknown'
  health: 'unknown'
}

export const simulateRelay = (id: string, input: { scope_id: string; role: string; question: string }) =>
  post<Response<{ candidate: boolean; comparison?: RelayComparison; reason?: string; revision: number; dry_run: true; sent: false }>>(endpoint(id) + '/preview', input)
