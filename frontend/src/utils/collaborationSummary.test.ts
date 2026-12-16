import assert from 'node:assert/strict'
import test from 'node:test'
import type { ExpertPolicy } from '@/api/expertPolicy'
import { collaborationSummary } from './collaborationSummary'

const selected: ExpertPolicy = { mode: 'selected', target_ids: ['product'], revision: 1, strategy: 'inherit' }

test('internal delegation and external consultation are independent across the six settings', () => {
  for (const [mode, local, consult] of [
    ['off', 'bothOff', 'directConsult'],
    ['auto', 'autoLocal', 'autoConsult'],
    ['required', 'requiredLocal', 'requiredConsult'],
  ] as const) {
    assert.equal(collaborationSummary(mode, selected), consult)
    assert.equal(collaborationSummary(mode, { ...selected, mode: 'inherit' }), consult)
    const policies: ExpertPolicy[] = [{ ...selected, mode: 'disabled' }, { ...selected, strategy: 'local_only' },
      { ...selected, target_ids: [] }]
    for (const policy of policies) {
      assert.equal(collaborationSummary(mode, policy), local)
    }
  }
})

test('a missing policy cannot prove either access or revocation', () => {
  const legacy: ExpertPolicy = { mode: 'inherit', strategy: 'inherit', revision: 0, target_ids: [] }
  for (const mode of ['off', 'auto', 'required'] as const) {
    assert.equal(collaborationSummary(mode, legacy), 'unconfirmed')
    assert.equal(collaborationSummary(mode, { ...selected, revision: -1 }), 'unconfirmed')
  }
})
