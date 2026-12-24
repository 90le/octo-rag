import type { CustomAgent, CustomAgentConfig } from '../../api/agent'

export const agentRoles = ['allow_as_entry', 'allow_as_subagent', 'allow_as_team_lead'] as const
export type AgentRole = typeof agentRoles[number]
export type RoleState = 'existing' | 'candidate' | 'blocked'

// Defaults for new custom agents only. Do not merge into edits or copies.
export function newAgentRoles(): Pick<CustomAgentConfig, AgentRole> {
  return { allow_as_entry: true, allow_as_subagent: true, allow_as_team_lead: true }
}

export function roleState(value?: boolean): RoleState {
  return value == null ? 'existing' : value ? 'candidate' : 'blocked'
}

// "Existing" is only meaningful for a missing field in the persisted record.
// It must never erase an explicit prohibition from a legacy grant.
export function withRole(config: CustomAgentConfig, saved: CustomAgentConfig | undefined,
  key: AgentRole, value: unknown): CustomAgentConfig {
  const next = { ...config }
  if (value === 'existing' && saved && saved[key] == null) delete next[key]
  else if (value === 'candidate' || value === 'blocked') next[key] = value === 'candidate'
  return next
}

export function canOpenRoleEditor(agent: CustomAgent, tenant: number | null, user: string | undefined,
  admin: boolean, kb?: string): boolean {
  if (!tenant || !user || !agent.id || agent.tenant_id !== tenant || agent.is_builtin ||
    (!admin && agent.created_by !== user)) return false
  return !kb || agent.config?.kb_selection_mode === 'all' ||
    (agent.config?.kb_selection_mode === 'selected' && !!agent.config.knowledge_bases?.includes(kb))
}

// A stale editor must not undo an intervening revocation on an unrelated save.
// Omitted values are preserved under the service's update transaction.
export function changedCollaboration(config: CustomAgentConfig, saved: CustomAgentConfig): CustomAgentConfig {
  const next = { ...config }
  for (const key of [...agentRoles, 'department_tag'] as const) {
    if (saved[key] === config[key]) delete next[key]
  }
  if (JSON.stringify(config.collaboration) === JSON.stringify(saved.collaboration)) delete next.collaboration
  return next
}

export function coordinationMode(config: CustomAgentConfig) {
  if (config.allow_as_entry === false) return undefined
  return config.allow_as_team_lead === false ? 'off' : config.collaboration?.mode || 'auto'
}

function collaborationValues(config: CustomAgentConfig['collaboration']) {
  if (!config) return null
  return {
    mode: config.mode || 'auto',
    max_concurrency: config.max_concurrency ?? null,
    timeout_seconds: config.timeout_seconds ?? null,
    model_call_limit: config.model_call_limit ?? 0,
    token_limit: config.token_limit ?? 0,
    cost_limit_micros: config.cost_limit_micros ?? 0,
    cost_currency: config.cost_limit_micros ? (config.cost_currency || '') : '',
    members: (config.members || []).map(member => ({
      name: member.name,
      role: member.role || '',
      agent_id: member.agent_id || '',
      model_id: member.model_id || '',
      skill_names: [...(member.skill_names || [])],
      knowledge_base_ids: [...(member.knowledge_base_ids || [])],
      pricing: member.pricing ? {
        currency: member.pricing.currency,
        input_per_million: member.pricing.input_per_million,
        output_per_million: member.pricing.output_per_million,
      } : null,
    })),
  }
}

// Only compare limits intentionally submitted by this editor. Changes in
// unrelated fields (e.g. normalized templates) must not force a second write.
export function roleChangesMatch(expected: CustomAgentConfig, saved: CustomAgentConfig): boolean {
  return agentRoles.every(key => expected[key] == null || expected[key] === saved[key])
    && (expected.department_tag == null || expected.department_tag === saved.department_tag)
    && (expected.collaboration == null
      || JSON.stringify(collaborationValues(expected.collaboration)) === JSON.stringify(collaborationValues(saved.collaboration)))
}
