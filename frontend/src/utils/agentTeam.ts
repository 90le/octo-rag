import type { CustomAgent } from '@/api/agent'
import type { CollaborationConfig, CollaborationMember, CollaborationPricing } from '@/api/chat/collaboration'
import type { ModelConfig } from '@/api/model'
import { maxSubtaskSeconds, validCollaborationLimits } from '../components/collaborationLimits'
import { policyExplicitFields } from './collaborationPolicy'

export const MAX_TEAM_MEMBERS = 16
export const teamModes = ['auto', 'required', 'off'] as const
export type TeamOption = { value: string; label: string }
type ResourceLimit = 'all' | readonly string[]
type TeamAgentOption = TeamOption & {
  limits?: { knowledgeBases: ResourceLimit; skills: ResourceLimit; mentionOnly: boolean }
}

export interface TeamResources {
  models: TeamOption[]
  agents: TeamAgentOption[]
  coordinators?: string[]
  skills: TeamOption[]
  knowledgeBases: TeamOption[]
}

type TeamIdentity = { effectiveTenantId: number | null; currentTenantRole?: string; user: { id: string } | null }

export function teamScope(auth: TeamIdentity): string {
  const userId = auth.user?.id
  return auth.effectiveTenantId && userId ? `${auth.effectiveTenantId}:${encodeURIComponent(userId)}` : ''
}

export function canEditTeam(agent: CustomAgent, auth: TeamIdentity & { hasRole: (role: 'admin' | 'contributor') => boolean }): boolean {
  if (!teamScope(auth) || (agent.tenant_id && Number(agent.tenant_id) !== auth.effectiveTenantId)) return false
  return auth.hasRole('admin') || (!agent.is_builtin && auth.hasRole('contributor') && agent.created_by === auth.user?.id)
}

export function isTeamAgent(agent: CustomAgent | null | undefined, tenantId: number | null,
  mode = agent?.config?.agent_mode): boolean {
  return !!agent?.id && !!tenantId && (!agent.tenant_id || Number(agent.tenant_id) === tenantId)
    && mode === 'smart-reasoning'
    && !['builtin-weknora-assistant', 'builtin-wiki-fixer', 'builtin-skill-installer'].includes(agent.id)
}

export function teamAgentOptions(agents: CustomAgent[], tenantId: number | null): TeamAgentOption[] {
  return agents.filter(agent => isTeamAgent(agent, tenantId) && agent.config.allow_as_subagent !== false)
    .map((agent): TeamAgentOption => {
      const { config } = agent
      const option: TeamAgentOption = { value: agent.id, label: agent.name }
      // An abbreviated catalog row is not evidence of an unrestricted expert.
      if (config.kb_selection_mode || config.knowledge_bases || config.skills_selection_mode) {
        option.limits = {
          knowledgeBases: config.kb_selection_mode === 'all' ? 'all'
            : (!config.kb_selection_mode || config.kb_selection_mode === 'selected') ? [...(config.knowledge_bases ?? [])] : [],
          skills: config.skills_selection_mode === 'all' ? 'all'
            : config.skills_selection_mode === 'selected' ? [...(config.selected_skills ?? [])] : [],
          mentionOnly: !!config.retrieve_kb_only_when_mentioned,
        }
      }
      return option
    })
}

// Show only the parent's visible labels. The runtime independently rechecks
// the selected template, effective grants and every explicit resource.
export function teamMemberPreview(member: CollaborationMember, resources: TeamResources) {
  const limits = resources.agents.find(a => a.value === member.agent_id)?.limits
  if (member.agent_id && !limits) return null
  const intersect = (items: TeamOption[], limit: ResourceLimit, selected?: string[]) => {
    const labels = items.filter(item => (limit === 'all' || limit.includes(item.value))
      && (selected == null || selected.includes(item.value))).map(item => item.label)
    return { labels, outside: selected != null && selected.length !== labels.length }
  }
  const kbLimit = limits?.mentionOnly && member.knowledge_base_ids == null ? [] : limits?.knowledgeBases ?? 'all'
  const knowledgeBases = intersect(resources.knowledgeBases, kbLimit, member.knowledge_base_ids)
  const skills = intersect(resources.skills, limits?.skills ?? 'all', member.skill_names)
  return { knowledgeBases: knowledgeBases.labels, skills: skills.labels, outside: knowledgeBases.outside || skills.outside }
}

/** Member choices stay inside both the parent selection and the active agent type. */
export function teamKnowledgeOptions(scope: readonly TeamOption[], preset: readonly {value: string; disabled: boolean}[]): TeamOption[] {
  const allowed = new Set(preset.filter(kb => !kb.disabled).map(kb => kb.value))
  return scope.filter(kb => allowed.has(kb.value)).map(({ value, label }) => ({ value, label }))
}

export function teamModelOptions(models: ModelConfig[], tenantId: number | null): TeamOption[] {
  return models.filter(model => model.id && model.type === 'KnowledgeQA' && !model.deleted_at
    && (!model.status || model.status === 'active')
    && (model.is_builtin || !model.tenant_id || Number(model.tenant_id) === tenantId))
    .map(model => ({ value: model.id!, label: model.display_name || model.name }))
}

export function teamSessionAllowed(session?: {
  kind?: string; im_platform?: string; im_origin?: unknown; description?: string; web_sandbox_allowed?: boolean
} | null) {
  return !!session && !session.kind && !session.im_platform && !session.im_origin
    && (session.web_sandbox_allowed === undefined || session.web_sandbox_allowed === true)
    && !session.description?.startsWith('skill_maintenance:')
}

// The scope travels in memory only. A new chat binds its first send to the
// created session before routing, so a stale navigation cannot reuse a team.
export interface TeamSend {
  scope: string
  role?: string
  agentId: string
  sessionId: string
  config: CollaborationConfig
}

export function matchesTeamSend(team: TeamSend, auth: TeamIdentity, agentId: string, sessionId: string) {
  return !!team.scope && team.scope === teamScope(auth) && team.role === auth.currentTenantRole
    && !!agentId && team.agentId === agentId && !!sessionId && team.sessionId === sessionId
}

export function teamLimits(policy?: CollaborationConfig) {
  const timeout = policy?.timeout_seconds
  return {
    maxConcurrency: policy?.max_concurrency || 4,
    maxSeconds: timeout == null || timeout === 0 ? maxSubtaskSeconds : Math.min(timeout, maxSubtaskSeconds),
  }
}

// Project every field instead of serializing model, knowledge or agent objects.
// Never merge unknown keys from localStorage into the agent or the next POST.
export function copyTeam(config: CollaborationConfig): CollaborationConfig {
  const team: CollaborationConfig = { mode: config.mode || 'auto' }
  if (config.max_concurrency != null) team.max_concurrency = config.max_concurrency
  if (config.timeout_seconds != null) team.timeout_seconds = config.timeout_seconds
  if (config.model_call_limit != null) team.model_call_limit = config.model_call_limit
  if (config.token_limit != null) team.token_limit = config.token_limit
  if (config.cost_limit_micros != null) team.cost_limit_micros = config.cost_limit_micros
  if (config.cost_currency) team.cost_currency = config.cost_currency
  if (config.policy_version != null) team.policy_version = config.policy_version
  if (config.policy_explicit != null) team.policy_explicit = [...config.policy_explicit]
  if (config.members != null) {
    team.members = config.members.map(m => {
      const member: CollaborationMember = { name: m.name }
      if (m.role) member.role = m.role
      if (m.agent_id) member.agent_id = m.agent_id
      if (m.model_id) member.model_id = m.model_id
      if (m.knowledge_base_ids != null) member.knowledge_base_ids = [...m.knowledge_base_ids]
      if (m.skill_names != null) member.skill_names = [...m.skill_names]
      if (m.pricing) {
        const { currency, input_per_million, output_per_million } = m.pricing
        member.pricing = { currency, input_per_million, output_per_million }
      }
      return member
    })
  }
  return team
}

export function teamDraft(config?: CollaborationConfig, policy?: CollaborationConfig) {
  const seed = copyTeam(config ?? policy ?? {
    mode: 'auto', max_concurrency: 4, timeout_seconds: 0,
    model_call_limit: 0, token_limit: 0, cost_limit_micros: 0, cost_currency: 'CNY',
    policy_version: 1,
  })
  return {
    mode: seed.mode,
    max_concurrency: seed.max_concurrency ?? policy?.max_concurrency ?? 4,
    timeout_seconds: seed.timeout_seconds ?? policy?.timeout_seconds ?? 0,
    model_call_limit: seed.model_call_limit ?? 0,
    token_limit: seed.token_limit ?? 0,
    cost_limit_micros: seed.cost_limit_micros ?? 0,
    cost_currency: (seed.cost_currency || 'CNY') as 'CNY' | 'USD',
    policy_version: seed.policy_version ?? 1,
    policy_explicit: [...(seed.policy_explicit ?? [])],
    members: seed.members ?? copyTeam(policy ?? { mode: 'auto' }).members ?? [],
  }
}

export function teamChange(draft: CollaborationConfig, composer: boolean, editMembers: boolean, policy?: CollaborationConfig) {
  if (composer && draft.mode === 'off') return { mode: draft.mode }
  const result = copyTeam(draft)
  result.policy_version = 1
  if (!result.cost_limit_micros) delete result.cost_currency
  result.policy_explicit = policyExplicitFields(result)
  // Leave an inherited team on the agent. A resumed task must resolve its
  // current policy instead of replaying a stale copy as an explicit override.
  if (!editMembers || (composer && JSON.stringify(result.members ?? [])
    === JSON.stringify(policy ? copyTeam(policy).members ?? [] : []))) delete result.members
  return result
}

export function nextMemberName(members: CollaborationMember[]) {
  let next = 1
  while (members.some(m => m.name === `member_${next}`)) next++
  return `member_${next}`
}

const validId = (id: unknown, bytes: number) => typeof id === 'string'
  && !!id && id.trim() === id && !/\p{Cc}/u.test(id) && new TextEncoder().encode(id).length <= bytes
const validIds = (ids: unknown) => ids == null || (Array.isArray(ids) && ids.length <= 128
  && new Set(ids).size === ids.length && ids.every(id => validId(id, 256)))
const validRate = (rate: number) => Number.isFinite(rate) && rate >= 0 && rate <= 1e9
const validPrice = (price: CollaborationPricing) => (price.currency === 'CNY' || price.currency === 'USD')
  && validRate(price.input_per_million) && validRate(price.output_per_million)
export function missingTeamResource(value: string | string[] | undefined, options: TeamOption[]) {
  const ids = Array.isArray(value) ? value : value ? [value] : []
  return ids.some(id => !options.some(option => option.value === id))
}

export function teamError(config: CollaborationConfig, resources?: TeamResources, policy?: CollaborationConfig) {
  const limits = teamLimits(policy)
  if (!config || !teamModes.includes(config.mode) || (policy?.mode === 'off' && config.mode !== 'off')) return 'modeError'
  const { max_concurrency, timeout_seconds, members } = config
  if (!validCollaborationLimits(max_concurrency ?? 1, timeout_seconds ?? 10,
    limits.maxConcurrency, limits.maxSeconds)) return 'limitsError'
  const quota = (value: number | undefined) => value == null || (Number.isInteger(value) && value >= 0)
  if (!quota(config.model_call_limit) || !quota(config.token_limit) || !quota(config.cost_limit_micros)
    || ((config.cost_limit_micros ?? 0) > 0 && config.cost_currency !== 'CNY' && config.cost_currency !== 'USD')) {
    return 'quotaError'
  }
  if (members == null) return
  if (!Array.isArray(members) || members.length > MAX_TEAM_MEMBERS) return 'memberLimit'
  const names = new Set<string>()
  for (const m of members) {
    if (!m || typeof m.name !== 'string' || !/^[a-z][a-z0-9_]{0,47}$/.test(m.name)
      || names.has(m.name)) return 'nameError'
    names.add(m.name)
    if (m.role != null && (typeof m.role !== 'string' || m.role.includes('\0') || [...m.role].length > 500)) return 'roleError'
    if (m.pricing != null && !validPrice(m.pricing)) return 'priceError'
    if ((m.model_id != null && m.model_id !== '' && !validId(m.model_id, 128))
      || (m.agent_id != null && m.agent_id !== '' && !validId(m.agent_id, 64))
      || !validIds(m.knowledge_base_ids) || !validIds(m.skill_names)) return 'selectionError'
    if (resources && (missingTeamResource(m.agent_id, resources.agents)
      || missingTeamResource(m.model_id, resources.models)
      || missingTeamResource(m.knowledge_base_ids, resources.knowledgeBases)
      || missingTeamResource(m.skill_names, resources.skills))) return 'unavailable'
  }
}
