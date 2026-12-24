import assert from 'node:assert/strict'
import test from 'node:test'
import type { CustomAgent } from '../api/agent'
import type { CollaborationConfig, CollaborationMember } from '../api/chat/collaboration'
import type { ModelConfig } from '../api/model'
import {
  canEditTeam, copyTeam, isTeamAgent, matchesTeamSend, nextMemberName, teamAgentOptions, teamChange, teamMemberPreview,
  teamDraft, teamError, teamKnowledgeOptions, teamModelOptions, teamScope, teamSessionAllowed, type TeamResources,
} from './agentTeam'
import { readTeamTemplates, changeTeamTemplate } from './teamTemplates'

const account = { effectiveTenantId: 7, user: { id: 'owner:7' } }
const ownerAgent: CustomAgent = {
  id: 'research', name: 'Research', is_builtin: false, tenant_id: 7, created_by: 'owner:7',
  config: { agent_mode: 'smart-reasoning' },
}
const resources: TeamResources = {
  models: [{ value: 'm', label: 'Analysis' }],
  agents: [{ value: 'a', label: 'Reports' }],
  skills: [{ value: 'plot', label: 'plot' }],
  knowledgeBases: [{ value: 'data', label: 'Data' }],
}

test('Web drafts inherit defaults, preserve explicit empty lists and narrow saved limits', () => {
  assert.deepEqual(teamDraft(), {
    mode: 'auto', max_concurrency: 4, timeout_seconds: 0,
    model_call_limit: 0, token_limit: 0, cost_limit_micros: 0, cost_currency: 'CNY',
    policy_version: 1, policy_explicit: [], members: [],
  })
  const saved: CollaborationConfig = JSON.parse(JSON.stringify({
    mode: '', max_concurrency: 2, timeout_seconds: 100,
    members: [{ name: 'sales', skill_names: [], knowledge_base_ids: null }],
  }))
  const draft = teamDraft(undefined, saved)
  assert.deepEqual(draft, { mode: 'auto', max_concurrency: 2, timeout_seconds: 100,
    model_call_limit: 0, token_limit: 0, cost_limit_micros: 0, cost_currency: 'CNY',
    policy_version: 1, policy_explicit: [],
    members: [{ name: 'sales', skill_names: [] }] })
  assert.equal('members' in teamChange(draft, true, true, saved), false)
  assert.deepEqual(teamChange({ ...draft, members: [] }, true, true, saved).members, [])
  draft.members[0]!.skill_names!.push('plot')
  assert.deepEqual(saved.members![0]!.skill_names, [])
  assert.deepEqual(teamDraft({ mode: 'auto', members: [] }, saved).members, [])
  assert.deepEqual(copyTeam(JSON.parse('{"mode":"auto","members":null}')), { mode: 'auto' })
  assert.equal(teamError(draft, resources, saved), undefined)
  assert.equal(teamError({ ...draft, max_concurrency: 3 }, resources, saved), 'limitsError')
  assert.equal(teamError({ ...draft, timeout_seconds: 101 }, resources, saved), 'limitsError')
  assert.equal(teamError(draft, resources, { mode: 'off' }), 'modeError')
  assert.deepEqual(teamChange({ ...draft, mode: 'off' }, true, true), { mode: 'off' })
  assert.equal('members' in teamChange(draft, true, false), false)
  const savedDraft = teamChange(draft, false, true)
  assert.equal(savedDraft.policy_version, 1)
  assert.ok(savedDraft.policy_explicit!.includes('timeout_seconds'))
  assert.equal(savedDraft.timeout_seconds, 100)
  assert.equal(savedDraft.model_call_limit, 0)
  assert.equal(savedDraft.token_limit, 0)
  assert.equal(savedDraft.cost_limit_micros, 0)
  assert.equal('cost_currency' in savedDraft, false)
})

test('team filters reject stale, cross-workspace and special-purpose selections', () => {
  const agents = [ownerAgent, { ...ownerAgent, tenant_id: 8 }, { ...ownerAgent, config: {} },
    ...['builtin-weknora-assistant', 'builtin-wiki-fixer', 'builtin-skill-installer'].map(id => ({ ...ownerAgent, id }))]
  assert.equal(isTeamAgent(ownerAgent, null), false)
  assert.deepEqual(teamAgentOptions(agents, 7), [{ value: 'research', label: 'Research' }])
  const model = { id: 'm', name: 'model', type: 'KnowledgeQA', source: 'remote', parameters: {} } as ModelConfig
  assert.deepEqual(teamModelOptions([model, { ...model, status: 'downloading' }, { ...model, tenant_id: 8 },
    { ...model, type: 'Embedding' }, { ...model, deleted_at: 'yesterday' }], 7), [{ value: 'm', label: 'model' }])
  assert.equal(canEditTeam(ownerAgent, { ...account, hasRole: role => role === 'contributor' }), true)
  assert.equal(canEditTeam(ownerAgent, { ...account, hasRole: () => false }), false)
  assert.equal(canEditTeam({ ...ownerAgent, is_builtin: true }, { ...account, hasRole: role => role === 'contributor' }), false)
  assert.equal(canEditTeam({ ...ownerAgent, tenant_id: 8 }, { ...account, hasRole: () => true }), false)
  assert.equal(canEditTeam(ownerAgent, { ...account, user: null, hasRole: () => true }), false)
  const member: CollaborationMember = { name: 'sales', skill_names: ['plot'], knowledge_base_ids: ['data'], agent_id: 'a', model_id: 'm' }
  assert.equal(teamError({ mode: 'required', members: [member] }, resources), undefined)
  for (const key of Object.keys(resources)) {
    assert.equal(teamError({ mode: 'required', members: [member] }, { ...resources, [key]: [] }), 'unavailable')
  }
})

test('team validation catches bad limits, duplicate members, invalid rates and oversized references', () => {
  for (const n of [0, 1.5, 5, NaN]) assert.equal(teamError({ mode: 'auto', max_concurrency: n }), 'limitsError')
  for (const n of [9, 10.1, 3601]) assert.equal(teamError({ mode: 'auto', timeout_seconds: n }), 'limitsError')
  assert.equal(teamError({ mode: 'auto', timeout_seconds: 0 }), undefined)
  assert.equal(teamError({ mode: 'auto', model_call_limit: -1 }), 'quotaError')
  assert.equal(teamError({ mode: 'auto', token_limit: 1.5 }), 'quotaError')
  assert.equal(teamError({ mode: 'auto', cost_limit_micros: 100 }), 'quotaError')
  assert.equal(teamError({ mode: 'auto', cost_limit_micros: 100, cost_currency: 'USD' }), undefined)
  assert.equal(teamError({ mode: 'required', max_concurrency: 4, timeout_seconds: 3600 }), undefined)
  const check = (...members: CollaborationMember[]) => teamError({ mode: 'auto', members })
  assert.equal(check(...Array(17).fill({ name: 'x' })), 'memberLimit')
  assert.equal(check({ name: 'x' }, { name: 'x' }), 'nameError')
  assert.equal(nextMemberName([{ name: 'member_1' }, { name: 'member_3' }]), 'member_2')
  assert.equal(check({ name: 'Bad ID' }), 'nameError')
  assert.equal(check({ name: 'x', role: '文'.repeat(501) }), 'roleError')
  assert.equal(check({ name: 'x', skill_names: ['plot', 'plot'] }), 'selectionError')
  assert.equal(check({ name: 'x', knowledge_base_ids: ['文'.repeat(86)] }), 'selectionError')
  const pricing = { currency: 'USD' as const, input_per_million: 0.01, output_per_million: 0 }
  assert.equal(check({ name: 'x', pricing }), undefined)
  for (const rate of [NaN, -1, 1e9 + 1]) {
    assert.equal(check({ name: 'x', pricing: { ...pricing, output_per_million: rate } }), 'priceError')
  }
})

test('send binding checks account, workspace, agent and exact session independently', () => {
  const team = { scope: teamScope(account), sessionId: 'A', agentId: 'a', config: { mode: 'off' as const } }
  assert.equal(matchesTeamSend(team, account, 'a', 'A'), true)
  assert.equal(matchesTeamSend(team, account, 'b', 'A'), false)
  assert.equal(matchesTeamSend(team, account, 'a', 'B'), false)
  assert.equal(matchesTeamSend(team, { ...account, user: { id: 'other' } }, 'a', 'A'), false)
  assert.equal(matchesTeamSend(team, { ...account, effectiveTenantId: 9 }, 'a', 'A'), false)
  assert.equal(teamSessionAllowed({}), true)
  assert.equal(teamSessionAllowed({ web_sandbox_allowed: true }), true)
  assert.equal(teamSessionAllowed({ web_sandbox_allowed: false }), false)
  assert.equal(teamSessionAllowed({ web_sandbox_allowed: true, im_platform: 'octo' }), false)
  for (const session of [null, { im_platform: 'octo' }, { kind: 'assistant' }, { kind: 'agent_delegated' },
    { kind: 'automation' }, { description: 'skill_maintenance:install' }]) assert.equal(teamSessionAllowed(session), false)
})

test('only explicit saves persist allowlisted data for one local account and tenant', t => {
  const prior = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
  const store = new Map<string, string>()
  Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: {
    getItem: (key: string) => store.get(key) ?? null,
    setItem: (key: string, value: string) => store.set(key, value),
    removeItem: (key: string) => store.delete(key),
  } })
  t.after(() => {
    if (prior) Object.defineProperty(globalThis, 'localStorage', prior)
    else Reflect.deleteProperty(globalThis, 'localStorage')
  })
  const scope = teamScope(account)
  const config = { mode: 'required' as const, token: 'omit', members: [{
    name: 'sales', role: 'Review', model_id: 'm', skill_names: [], parameters: { api_key: 'omit' },
    pricing: { currency: 'CNY' as const, input_per_million: 1, output_per_million: 2, extra: 'omit' },
  }] }
  teamDraft(config)
  assert.equal(store.size, 0)
  assert.throws(() => changeTeamTemplate('', 'sales', config))
  changeTeamTemplate(scope, 'sales', config)
  assert.ok(!Array.from(store.values()).join('').includes('omit'))
  assert.deepEqual(readTeamTemplates(teamScope({ ...account, user: { id: 'other' } })), [])
  assert.deepEqual(readTeamTemplates(teamScope({ ...account, effectiveTenantId: 8 })), [])
  const snapshot = readTeamTemplates(scope)
  assert.deepEqual(snapshot, [{ name: 'sales', config: copyTeam(config) }])
  changeTeamTemplate(scope, 'sales', { mode: 'auto' })
  assert.deepEqual(readTeamTemplates(scope), [{ name: 'sales', config: { mode: 'auto' } }])
  changeTeamTemplate(scope, 'sales')
  assert.equal(store.size, 0)
})

test('team choices cannot resurrect a disabled, stale or out-of-scope knowledge base', () => {
  const scope = ['one', 'two', 'gone'].map(value => ({ value, label: value }))
  const preset = ['one', 'two', 'other'].map(value => ({ value, disabled: value === 'two' }))
  const knowledgeBases = teamKnowledgeOptions(scope, preset)
  assert.deepEqual(knowledgeBases, [scope[0]])
  assert.deepEqual(teamKnowledgeOptions([], preset), [])
  const resources = { models: [], skills: [], agents: [], knowledgeBases }
  assert.equal(teamError({ mode: 'auto', members: [{ name: 'review', knowledge_base_ids: ['two'] }] }, resources), 'unavailable')
})

test('agent settings preserve custom seconds and minute presets on save and reload', () => {
  for (const timeout_seconds of [0, 10, 137, 600, 1800, 3600]) {
    const draft = teamDraft({ mode: 'auto', timeout_seconds })
    assert.equal(teamError(draft), undefined)
    const saved = teamChange(draft, false, true)
    assert.equal(teamDraft(saved).timeout_seconds, timeout_seconds)
  }
  assert.equal(teamError(teamDraft({ mode: 'auto', timeout_seconds: 1800 }), undefined,
    { mode: 'auto', timeout_seconds: 600 }), 'limitsError')
  assert.equal(teamError(teamDraft({ mode: 'auto', timeout_seconds: 0 }), undefined,
    { mode: 'auto', timeout_seconds: 600 }), undefined)
})

test('member preview never widens the parent or reveals unavailable expert resources', () => {
  const expert: CustomAgent = { ...ownerAgent, config: {
    agent_mode: 'smart-reasoning', kb_selection_mode: 'selected', knowledge_bases: ['k1', 'hidden'],
    skills_selection_mode: 'selected', selected_skills: ['plot'], retrieve_kb_only_when_mentioned: true,
  } }
  const options = { ...resources, agents: teamAgentOptions([expert], 7),
    knowledgeBases: [{ value: 'k1', label: 'First' }, { value: 'k2', label: 'Second' }],
    skills: [{ value: 'plot', label: 'Plot' }, { value: 'other', label: 'Other' }],
  }
  const m = { name: 'worker', agent_id: 'research' }
  assert.deepEqual(teamMemberPreview(m, options), { knowledgeBases: [], skills: ['Plot'], outside: false })
  assert.deepEqual(teamMemberPreview({ ...m, knowledge_base_ids: ['k1', 'k2'], skill_names: [] }, options),
    { knowledgeBases: ['First'], skills: [], outside: true })
  assert.equal(teamMemberPreview(m, { ...options, agents: [] }), null)
  assert.equal(teamMemberPreview(m, { ...options, agents: teamAgentOptions([expert], 8) }), null)
  assert.deepEqual(teamAgentOptions([{ ...expert, config: { ...expert.config, allow_as_subagent: false } }], 7), [])
  assert.deepEqual(teamMemberPreview({ name: 'inherit' }, options),
    { knowledgeBases: ['First', 'Second'], skills: ['Plot', 'Other'], outside: false })
})
