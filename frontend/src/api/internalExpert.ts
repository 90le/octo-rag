import { get, post, put } from '@/utils/request'

export type ExpertPermission = 'discover' | 'invoke' | 'edit' | 'publish'
export interface ExpertGrant {
  organization_id: string
  user_id: string
  permissions: ExpertPermission[]
}
export interface ExpertIMGrant {
  account_id: string
  scope_id: string // Empty only for a specific direct-message user.
  user_id: string
}
export interface InternalExpertDraft {
  agent_id: string
  name: string
  responsibility: string
  positive_examples: string[]
  negative_examples: string[]
  knowledge_base_ids: string[]
  allow_delegation: boolean
  allow_leadership?: boolean
  grants: ExpertGrant[]
  im_grants?: ExpertIMGrant[]
}
export interface InternalExpert extends InternalExpertDraft {
  id: string
  owner_id: string
  revision: number
  status: 'draft' | 'published' | 'paused' | 'stale'
  permissions: ExpertPermission[]
}
export interface ExpertDependencies {
  teams: number
  channels: number
  revision: number
}
export interface ExpertSimulation extends ExpertDependencies {
  matched: boolean
  sent: false
  simulation_token: string
}

type Response<T> = { success: boolean; data: T }
const root = '/api/v1/octo/experts'
const path = (id: string) => root + '/' + encodeURIComponent(id)

export const listInternalExperts = () => get<Response<InternalExpert[]>>(root)
export const createInternalExpert = (draft: InternalExpertDraft) =>
  post<Response<InternalExpert>>(root, { draft })
export const updateInternalExpert = (id: string, revision: number, draft: InternalExpertDraft) =>
  put<Response<InternalExpert>>(path(id), { revision, draft })
export const internalExpertDependencies = (id: string) =>
  get<Response<ExpertDependencies>>(path(id) + '/dependencies')
export const simulateInternalExpert = (id: string, revision: number, question: string) =>
  post<Response<ExpertSimulation>>(path(id) + '/simulate', { revision, question })
export const publishInternalExpert = (id: string, revision: number, simulation_token: string) =>
  post<Response<InternalExpert>>(path(id) + '/publish', { revision, simulation_token })
export const pauseInternalExpert = (id: string, revision: number) =>
  post<Response<InternalExpert>>(path(id) + '/pause', { revision })
