import assert from 'node:assert/strict'
import test from 'node:test'
import type { SkillCollection, SkillGrant, SkillVersion } from '../api/skill'
import {
  buildSkillCollectionApplyPayload,
  buildSkillCollectionSavePayload,
  canRollbackSkill,
  skillAgentBatch,
  skillGrantSnapshot,
} from './skillGrants'

const first = 'a'.repeat(64)
const second = 'b'.repeat(64)
const prompt: SkillGrant = { name: 'faq', selected: false, active: false, agent_id: 'one', catalog_id: 'faq', execution: 'prompt', bundle_sha256: first }
test('a reviewed template pins a finite set of agents and versions', () => {
  const agents = ['one', 'two']
  const pins = [{ id: 'faq', bundle_sha256: first }, { id: 'brief', bundle_sha256: second }]
  const batch = skillGrantSnapshot('grant', agents, pins)
  agents.push('third')
  pins[0].bundle_sha256 = second
  assert.deepEqual(batch, {
    action: 'grant', agent_ids: ['one', 'two'],
    skills: [{ id: 'faq', bundle_sha256: first }, { id: 'brief', bundle_sha256: second }],
  })
})

test('reject implicit, stale or oversized batches', () => {
  const pins = Array.from({ length: 6 }, (_, i) => ({ id: String(i), bundle_sha256: first }))
  const agents = Array.from({ length: 50 }, (_, i) => String(i))
  assert.ok(skillGrantSnapshot('grant', agents, pins.slice(0, 5)))
  assert.equal(skillGrantSnapshot('grant', agents, pins), null)
  assert.equal(skillGrantSnapshot('grant', [], pins), null)
  assert.equal(skillGrantSnapshot('grant', ['one', 'one'], pins), null)
  assert.equal(skillGrantSnapshot('revoke', agents, [{ id: 'faq', bundle_sha256: '' }]), null)
  assert.equal(skillGrantSnapshot('grant', ['one'], [pins[0], { ...pins[0], bundle_sha256: second }]), null)
})

test('agent grants use explicit pins and only revoke the reviewed version', () => {
  const grants = [prompt, { ...prompt, agent_id: 'two', bundle_sha256: second }]
  assert.deepEqual(skillAgentBatch('revoke', ['one'], 'faq', second, grants), {
    action: 'revoke', agent_ids: ['one'], skills: [{ id: 'faq', bundle_sha256: first }],
  })
  assert.equal(skillAgentBatch('revoke', ['one', 'two'], 'faq', second, grants), null)
  assert.equal(skillAgentBatch('grant', ['two'], 'faq', second, grants), null)
  assert.equal(skillAgentBatch('grant', ['one'], 'other', second, grants), null)
  assert.equal(skillAgentBatch('revoke', ['other'], 'faq', second, grants), null)
  assert.ok(skillAgentBatch('grant', ['one', 'three'], 'faq', second, grants))
})

test('only another verified archive can be selected for rollback', () => {
  const version: SkillVersion = { current: false, bundle_sha256: second, version: '1.0', execution: 'prompt', dependencies: [] }
  assert.equal(canRollbackSkill(version, first), true)
  assert.equal(canRollbackSkill({ ...version, execution: 'unavailable' }, first), false)
  assert.equal(canRollbackSkill({ ...version, current: true }, first), false)
  assert.equal(canRollbackSkill(version, second), false)
  assert.equal(canRollbackSkill(version, ''), false)
})

test('skill collection save and apply payloads pin finite snapshots and revisions', () => {
  const pins = [{ id: 'faq', bundle_sha256: first }]
  const created = buildSkillCollectionSavePayload(' Ops Pack ', ' Reviewed ', pins)
  assert.deepEqual(created, {
    name: 'Ops Pack',
    description: 'Reviewed',
    items: [{ id: 'faq', bundle_sha256: first }],
  })
  assert.equal(buildSkillCollectionSavePayload('  ', '', pins), null)
  assert.equal(buildSkillCollectionSavePayload('Ops', '', []), null)
  assert.equal(buildSkillCollectionSavePayload('Ops', '', [pins[0], { id: 'faq', bundle_sha256: second }]), null)

  const col: SkillCollection = {
    id: 'col-1',
    name: 'Ops Pack',
    items: pins,
    revision: 2,
    updated_at: '',
  }
  assert.deepEqual(buildSkillCollectionSavePayload('Ops Pack', '', pins, col), {
    id: 'col-1',
    name: 'Ops Pack',
    description: undefined,
    items: pins,
    expected_revision: 2,
  })
  assert.deepEqual(buildSkillCollectionApplyPayload(col, ['one', 'two']), {
    agent_ids: ['one', 'two'],
    expected_revision: 2,
  })
  assert.equal(buildSkillCollectionApplyPayload({ ...col, revision: 0 }, ['one']), null)
  assert.equal(buildSkillCollectionApplyPayload(col, ['one', 'one']), null)
  assert.equal(buildSkillCollectionApplyPayload(col, []), null)
})
