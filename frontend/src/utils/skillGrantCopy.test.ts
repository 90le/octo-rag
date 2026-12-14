import assert from 'node:assert/strict'
import test from 'node:test'
import type { SkillCatalogItem, SkillGrant } from '../api/skill'
import { skillCopyBatch, skillCopyCandidates } from './skillGrantCopy'

const digest = 'a'.repeat(64)
const grant: SkillGrant = { catalog_id: 'a', name: 'brief', agent_id: 'source', execution: 'prompt', selected: false, active: false, bundle_sha256: digest }
const item: SkillCatalogItem = { id: 'a', name: 'brief', execution: 'prompt', version: '2', bundle_sha256: digest, installations: [], created_at: '', updated_at: '' }

test('copy only the checked pins, including unused prompt grants, with no selection or follow state', () => {
  const rows = skillCopyCandidates('source', 'target', [grant, { ...grant, catalog_id: 'b' }], [], [item, { ...item, id: 'b' }], '')
  assert.equal(rows[0].selected, false)
  assert.deepEqual(skillCopyBatch('source', 'target', rows, ['a']), {
    action: 'grant', copy_from_agent_id: 'source', agent_ids: ['target'], skills: [{ id: 'a', bundle_sha256: digest }],
  })
  for (const picked of [[], ['a', 'a'], ['unknown']]) assert.equal(skillCopyBatch('source', 'target', rows, picked), null)
})

test('skip existing, outdated, disabled or ambiguous grants without changing a version', () => {
  assert.deepEqual(skillCopyCandidates('source', 'source', [grant], [], [item], ''), [])
  assert.deepEqual(skillCopyCandidates('other', 'target', [grant], [], [item], ''), [])
  assert.deepEqual(skillCopyCandidates('source', 'target', [grant, grant], [], [item], ''), [])
  const existing = skillCopyCandidates('source', 'target', [grant], [{ ...grant, agent_id: 'target', bundle_sha256: 'b'.repeat(64) }], [item], '')
  assert.equal(existing[0].skip, 'granted')
  const outdated = skillCopyCandidates('source', 'target', [grant], [], [{ ...item, bundle_sha256: 'b'.repeat(64) }], '')
  assert.equal(outdated[0].skip, 'obsolete')
  assert.equal(outdated[0].version, undefined)
  for (const rows of [existing, outdated, skillCopyCandidates('source', 'target', [grant], [], [{ ...item, execution: 'unavailable' }], '')]) {
    assert.equal(skillCopyBatch('source', 'target', rows, ['a']), null)
  }
})

test('copy scripts only from an active grant to a matching enabled installation', () => {
  const script: SkillGrant = { ...grant, execution: 'sandbox', selected: true, active: true }
  const installed = { sandbox_config_id: 'box', status: 'ready', enabled: true, bundle_sha256: digest, skill_id: 'file', updated_at: '' }
  const check = (g: SkillGrant, row = installed) => skillCopyCandidates('source', 'target', [g], [], [{ ...item, execution: 'sandbox', installations: [row] }], 'box')[0].skip
  assert.equal(check(script), '')
  assert.equal(check({ ...script, active: false }), 'unavailable')
  assert.equal(check(script, { ...installed, enabled: false }), 'sandboxHint')
  assert.equal(check(script, { ...installed, sandbox_config_id: 'other' }), 'sandboxHint')
  assert.equal(check(script, { ...installed, bundle_sha256: 'b'.repeat(64) }), 'sandboxHint')
})
