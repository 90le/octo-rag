import { get, post } from '../../utils/request'

/** Service policy. Requests can narrow authorized resources, never grant access. */
export type CollaborationMode = 'auto' | 'required' | 'off'
export type CollaborationPolicyField =
  | 'mode' | 'max_concurrency' | 'timeout_seconds'
  | 'model_call_limit' | 'token_limit' | 'cost_limit' | 'cost_currency'

export interface CollaborationPricing {
  currency: 'CNY' | 'USD'
  input_per_million: number
  output_per_million: number
}

export interface CollaborationMember {
  name: string
  role?: string
  agent_id?: string
  model_id?: string
  /** Missing means inherit, [] disables a capability for this role. */
  skill_names?: string[]
  knowledge_base_ids?: string[]
  pricing?: CollaborationPricing
}

export interface CollaborationConfig {
  mode: CollaborationMode
  max_concurrency?: number
  timeout_seconds?: number
  model_call_limit?: number
  token_limit?: number
  cost_limit_micros?: number
  cost_currency?: 'CNY' | 'USD' | ''
  policy_version?: number
  policy_explicit?: CollaborationPolicyField[]
  members?: CollaborationMember[]
}

export interface CollaborationPolicyValue {
  mode?: CollaborationMode
  value?: number
  currency?: string
  deadline?: string
  state: 'default' | 'limited' | 'unlimited' | 'off' | 'set' | 'legacy' | string
  source: string
  stored_mode?: CollaborationMode
  stored_value?: number
  stored_currency?: string
  stored_state?: string
  requires_review?: boolean
  overridden?: boolean
}

export interface CollaborationPolicyDifference {
  field: string
  stored?: string
  effective?: string
  reason: string
}

export interface CollaborationPolicyView {
  surface: 'web' | 'im'
  legacy?: boolean
  requires_review?: boolean
  mode: CollaborationPolicyValue
  max_concurrency: CollaborationPolicyValue
  timeout_seconds: CollaborationPolicyValue
  model_call_limit: CollaborationPolicyValue
  token_limit: CollaborationPolicyValue
  cost_limit: CollaborationPolicyValue
  main_task_deadline: CollaborationPolicyValue
  external_reply_wait: CollaborationPolicyValue
  child_inherits_policy: boolean
  child_permissions_intersect: boolean
  differences?: CollaborationPolicyDifference[]
  policy_version?: number
}

export interface CollaborationPolicyResponse {
  revision: string
  channel_revision?: string
  view: CollaborationPolicyView
}

export interface CollaborationPolicyPreview {
  surface?: 'web' | 'im'
  channel_id?: string
  revision?: string
  collaboration?: CollaborationConfig
  channel_collaboration?: CollaborationConfig
}

export function getCollaborationPolicy(agentId: string, params: {
  surface?: 'web' | 'im'
  channel_id?: string
} = {}) {
  const query = new URLSearchParams()
  if (params.surface) query.set('surface', params.surface)
  if (params.channel_id) query.set('channel_id', params.channel_id)
  const qs = query.toString()
  return get<{ data: CollaborationPolicyResponse }>(
    `/api/v1/agents/${encodeURIComponent(agentId)}/collaboration-policy${qs ? `?${qs}` : ''}`,
  )
}

export function previewCollaborationPolicy(agentId: string, data: CollaborationPolicyPreview) {
  return post<{ data: CollaborationPolicyResponse }>(
    `/api/v1/agents/${encodeURIComponent(agentId)}/collaboration-policy/preview`, data,
  )
}
