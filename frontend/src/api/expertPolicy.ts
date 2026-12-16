import { get, put } from '@/utils/request'

export type PolicyOwner = 'agent' | 'scope'
export type ExpertPolicy = {
  mode: 'inherit' | 'selected' | 'disabled'
  target_ids: string[]
  revision: number
  // New agent policies explicitly separate external consultation from team mode.
  // Absent on scope records and on older servers.
  external_enabled?: boolean
  strategy: 'inherit' | 'auto' | 'local_first' | 'joint' | 'explicit' | 'local_only'
}

type Response = { success: boolean; data: ExpertPolicy }
const endpoint = (kind: PolicyOwner, id: string) =>
  '/api/v1/octo/relay/policies/' + kind + '/' + encodeURIComponent(id)

export const readExpertPolicy = (kind: PolicyOwner, id: string) => get<Response>(endpoint(kind, id))
export const saveExpertPolicy = (kind: PolicyOwner, id: string, policy: ExpertPolicy) =>
  put<Response>(endpoint(kind, id), policy)
