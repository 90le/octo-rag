import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import type { CustomAgent, CustomAgentConfig } from '../../api/agent'
import { agentRoles, coordinationMode, canOpenRoleEditor, changedCollaboration, newAgentRoles, roleChangesMatch, roleState, withRole } from './agentRoles'

test('new role defaults only establish eligibility, with no bindings or team policy', () => {
  const config = newAgentRoles()
  assert.deepEqual(config, { allow_as_entry: true, allow_as_subagent: true, allow_as_team_lead: true })
  for (const key of agentRoles) {
    assert.equal(roleState(config[key]), 'candidate')
    assert.equal(withRole(config, undefined, key, 'existing')[key], true)
  }
})

test('legacy limits remain distinct from a missing flag and cannot be reset to inherit', () => {
  for (const key of agentRoles) {
    const before: CustomAgentConfig = { [key]: false, department_tag: 'Ops' }
    assert.equal(roleState(before[key]), 'blocked')
    assert.deepEqual(withRole(before, before, key, 'existing'), before)
    assert.deepEqual(withRole(before, before, key, 'invalid'), before)
    const allowed = withRole(before, before, key, 'candidate')
    assert.equal(allowed[key], true)
    assert.equal(before[key], false)
    assert.equal(roleState(undefined), 'existing')
    const changed = withRole({}, {}, key, 'blocked')
    assert.deepEqual(changed, { [key]: false })
    assert.deepEqual(withRole(changed, {}, key, 'existing'), {})
  }
})

test('an unrelated update cannot resubmit stale role, collaboration or department settings after revocation', () => {
  const saved: CustomAgentConfig = { ...newAgentRoles(), department_tag: 'Ops', collaboration: { mode: 'required' } }
  const draft = JSON.parse(JSON.stringify(saved))
  assert.deepEqual(changedCollaboration({ ...draft, model_id: 'new' }, saved), { model_id: 'new' })
  assert.deepEqual(changedCollaboration({ ...draft, allow_as_entry: false, department_tag: '' }, saved),
    { allow_as_entry: false, department_tag: '' })
  assert.deepEqual(changedCollaboration({ ...draft, collaboration: { mode: 'off' } }, saved), { collaboration: { mode: 'off' } })
  assert.deepEqual(draft, saved)
})

test('the directory links only editable local profiles and checks the requested knowledge base', () => {
  const profile: CustomAgent = { id: 'agent', name: 'Writer', tenant_id: 1, created_by: 'me',
    is_builtin: false, config: { kb_selection_mode: 'none', knowledge_bases: ['old'] } }
  assert.ok(canOpenRoleEditor(profile, 1, 'me', false))
  assert.ok(!canOpenRoleEditor(profile, 1, 'me', false, 'old'))
  assert.ok(!canOpenRoleEditor(profile, 1, 'other', false))
  assert.ok(!canOpenRoleEditor(profile, 2, 'me', true))
  assert.ok(!canOpenRoleEditor(profile, 1, undefined, true))
  assert.ok(!canOpenRoleEditor({ ...profile, is_builtin: true }, 1, 'me', true))
  profile.config.kb_selection_mode = 'selected'
  assert.ok(canOpenRoleEditor(profile, 1, 'admin', true, 'old'))
  assert.ok(!canOpenRoleEditor(profile, 1, 'admin', true, 'another'))
})

test('both list menus and legacy links use the same collaboration section', () => {
  const read = (file: string) => readFileSync(new URL(file, import.meta.url), 'utf8')
  const editor = read('AgentEditorModal.vue')
  const collaborationSection = read('editor/sections/CollaborationSection.vue')
  const directory = read('InternalExpertDialog.vue')
  assert.match(editor, /key: 'collaboration', icon: 'usergroup'/)
  assert.match(editor, /<CollaborationSection\s*\/>/)
  assert.match(collaborationSection, /class="section collaboration-section"/)
  for (const component of ['AgentTeamSettings', 'ExpertPolicyButton', 'AgentRoleSettings']) assert.ok(collaborationSection.includes('<' + component))
  assert.match(editor, /newFormData\.config, newAgentRoles\(\)/)
  assert.match(editor, /payload\.config = changedCollaboration/)
  assert.equal(read('AgentList.vue').match(/@click\.stop="handleEdit\(agent, 'collaboration'\)"/g)?.length, 2)
  assert.match(directory, /name: 'agentList', query: \{ edit: agent\.id, section: 'collaboration'/)
  assert.doesNotMatch(directory, /createInternalExpert/)
})

test('disabled role limits apply before the configured team mode', () => {
  const base: CustomAgentConfig = { collaboration: { mode: 'required' } }
  assert.equal(coordinationMode(base), 'required')
  assert.equal(coordinationMode({}), 'auto')
  assert.equal(coordinationMode({ ...base, allow_as_entry: false }), undefined)
  assert.equal(coordinationMode({ ...base, allow_as_team_lead: false }), 'off')
  assert.equal(coordinationMode({ ...base, allow_as_subagent: false }), 'required')
})

test('readback verifies each changed role and mode without requiring an unrelated field to match', () => {
  const changes: CustomAgentConfig = { ...newAgentRoles(), collaboration: { mode: 'off' }, department_tag: '' }
  assert.ok(roleChangesMatch(changes, { ...changes, model_id: 'other' }))
  for (const key of agentRoles) {
    assert.ok(!roleChangesMatch(changes, { ...changes, [key]: false }))
    assert.ok(!roleChangesMatch(changes, { ...changes, [key]: undefined }))
  }
  assert.ok(!roleChangesMatch(changes, { ...changes, collaboration: { mode: 'auto' } }))
  const quotas = {
    ...changes,
    collaboration: {
      mode: 'required' as const, max_concurrency: 4, timeout_seconds: 0,
      model_call_limit: 100, token_limit: 2_000_000, cost_limit_micros: 500_000, cost_currency: 'CNY' as const,
      policy_version: 1,
    },
  }
  assert.ok(roleChangesMatch(quotas, { ...quotas, collaboration: { ...quotas.collaboration } }))
  assert.ok(!roleChangesMatch(quotas, { ...quotas, collaboration: { ...quotas.collaboration, timeout_seconds: 600 } }))
  assert.ok(!roleChangesMatch(quotas, { ...quotas, collaboration: { ...quotas.collaboration, model_call_limit: 0 } }))
  assert.ok(!roleChangesMatch(quotas, { ...quotas, collaboration: { ...quotas.collaboration, token_limit: 0 } }))
  assert.ok(!roleChangesMatch(quotas, { ...quotas, collaboration: { ...quotas.collaboration, cost_limit_micros: 0 } }))
  assert.ok(!roleChangesMatch(changes, { ...changes, department_tag: 'old' }))
  assert.ok(roleChangesMatch({ allow_as_entry: false }, { allow_as_entry: false, allow_as_team_lead: false }))
})
