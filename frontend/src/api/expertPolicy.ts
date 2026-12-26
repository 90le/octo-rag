import { get, put } from '@/utils/request'

export type PolicyOwner = 'agent' | 'scope'
export type ExpertStrategy = 'inherit' | 'auto' | 'local_first' | 'joint' | 'local_only'
export type LegacyExpertStrategy = ExpertStrategy | 'explicit'
export type ExpertPolicy = {
  mode: 'inherit' | 'selected' | 'disabled'
  target_ids: string[]
  revision: number
  // New agent policies explicitly separate external consultation from team mode.
  // Absent on scope records and on older servers.
  external_enabled?: boolean
  strategy: ExpertStrategy
}
export type ExpertPolicyInput = Omit<ExpertPolicy, 'strategy'> & { strategy: LegacyExpertStrategy }

type Response<T = ExpertPolicy> = { success: boolean; data: T }
const endpoint = (kind: PolicyOwner, id: string) =>
  '/api/v1/octo/relay/policies/' + kind + '/' + encodeURIComponent(id)

export const readExpertPolicy = (kind: PolicyOwner, id: string) => get<Response<ExpertPolicyInput>>(endpoint(kind, id))
export const saveExpertPolicy = (kind: PolicyOwner, id: string, policy: ExpertPolicy) =>
  put<Response<ExpertPolicyInput>>(endpoint(kind, id), policy)
