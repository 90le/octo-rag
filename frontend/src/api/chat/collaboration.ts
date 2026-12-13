/** Service policy. Requests can narrow authorized resources, never grant access. */
export type CollaborationMode = 'auto' | 'required' | 'off'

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
  members?: CollaborationMember[]
}
