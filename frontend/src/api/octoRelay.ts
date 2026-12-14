import { get, post, put } from '@/utils/request'

export interface RelayDestination {
  account_id: string
  group_id: string
  bot_uid: string
}

export interface RelayTarget extends RelayDestination {
  id: string
  name?: string
  enabled: boolean
  revision: number
}

export interface RelayRule {
  name: string
  responsibility: string
  aliases: string[]
  exclusions: string[]
  positive_examples: string[]
  negative_examples: string[]
  scope_ids: string[]
  roles: ('owner' | 'admin' | 'member')[]
  strategy: 'auto' | 'local_first' | 'product_first' | 'joint' | 'local_only'
}

export type RelayView = RelayTarget & { rule: RelayRule | null }
export type RelayBot = { bot_uid: string; name: string }
interface RelayMembership {
  membership: 'verified'
  member_count: number
  bot_count: number
  enabled: boolean
  revision: number
  delegation: 'not_checked'
  delivery: 'not_checked'
}

type Response<T> = { success: boolean; data: T }
const root = '/api/v1/octo/relay'
const endpoint = (id: string) => root + '/targets/' + encodeURIComponent(id)

export const relayBots = (account_id: string, group_id: string) =>
  get<Response<RelayBot[]>>(root + '/bots?' + new URLSearchParams({ account_id, group_id }))
export const relayTargets = (offset: number) =>
  get<Response<RelayTarget[]>>(root + '/targets?offset=' + offset)
export const registerRelay = ({ account_id, group_id, bot_uid }: RelayDestination) =>
  post<Response<RelayTarget>>(root + '/targets', { account_id, group_id, bot_uid })
export const readRelayRule = (id: string) => get<Response<RelayView>>(endpoint(id) + '/rule')
export const saveRelayRule = (id: string, revision: number, rule: RelayRule) =>
  put<Response<RelayView>>(endpoint(id) + '/rule', { revision, rule })
export const preflightRelay = (id: string, revision: number) =>
  post<Response<RelayMembership>>(endpoint(id) + '/preflight', { revision })
