import assert from 'node:assert/strict'
import test from 'node:test'
import type { ExpertPolicy, ExpertPolicyInput } from '@/api/expertPolicy'
import type { RelayTarget } from '@/api/octoRelay'
import {
  availablePolicyTargets,
  checkedPolicy,
  collaborationSummary,
  matchingPolicy,
  normalizeExpertStrategy,
  policyPayload,
  policyStrategies,
} from './collaborationSummary'

const selected: ExpertPolicy = { mode: 'selected', target_ids: ['product'], revision: 1, strategy: 'inherit' }

test('internal delegation and external consultation are independent across the six settings', () => {
  for (const [mode, local, consult] of [
    ['off', 'bothOff', 'directConsult'],
    ['auto', 'autoLocal', 'autoConsult'],
    ['required', 'requiredLocal', 'requiredConsult'],
  ] as const) {
    assert.equal(collaborationSummary(mode, selected), consult)
    assert.equal(collaborationSummary(mode, { ...selected, mode: 'inherit', target_ids: [] }), consult)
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
  assert.equal(collaborationSummary('off', { ...legacy, external_enabled: true }), 'directConsult')
})

test('default denial and legacy restrictions require an explicit change, independent of internal mode', () => {
  const initial: ExpertPolicy = { mode: 'disabled', strategy: 'inherit', revision: 1, target_ids: [], external_enabled: false }
  const old: ExpertPolicy = { ...selected, strategy: 'local_only', external_enabled: false }
  for (const [mode, off, on] of [
    ['auto', 'autoLocal', 'autoConsult'], ['required', 'requiredLocal', 'requiredConsult'], ['off', 'bothOff', 'directConsult'],
  ] as const) {
    for (const policy of [initial, old]) {
      const saved = checkedPolicy('agent', { success: true, data: policy })
      assert.equal(collaborationSummary(mode, saved), off)
      assert.deepEqual(policyPayload('agent', saved), policy)
      const change = policyPayload('agent', policy.mode === 'disabled'
        ? { ...policy, mode: 'inherit' } : { ...policy, strategy: 'auto' })
      assert.equal(change.external_enabled, true)
      assert.deepEqual(change.target_ids, policy.target_ids)
      assert.equal(collaborationSummary(mode, change, true), on)
      assert.equal(policy.external_enabled, false)
      assert.equal(policyPayload('agent', { ...change, mode: 'disabled' }).external_enabled, false)
    }
  }
  assert.equal(collaborationSummary('off', { ...initial, revision: 0 }), 'bothOff')
  assert.deepEqual(policyPayload('agent', selected), selected)
  assert.equal(Object.hasOwn(policyPayload('scope', old), 'external_enabled'), false)
})

test('invalid responses remain unconfirmed and cannot be turned into inherited access', () => {
  assert.throws(() => checkedPolicy('agent', { success: false, data: selected }))
  for (const bad of [
    { ...selected, revision: 1.5 }, { ...selected, revision: -1 }, { ...selected, target_ids: [] },
    { ...selected, target_ids: ['a', 'a'] }, { ...selected, target_ids: [''] }, { ...selected, mode: 'disabled' },
    { ...selected, strategy: 'local_only', external_enabled: true }, { ...selected, external_enabled: false },
  ] as const) {
    assert.throws(() => checkedPolicy('agent', { success: true, data: { ...bad, target_ids: [...bad.target_ids] } }))
  }
  assert.throws(() => checkedPolicy('scope', { success: true, data: { ...selected, strategy: 'joint' } }))
  assert.throws(() => checkedPolicy('scope', { success: true, data: { ...selected, external_enabled: true } }))
  const prior = { ...selected, target_ids: ['b', 'a'] }
  const actual = checkedPolicy('agent', { success: true, data: prior })
  assert.deepEqual(prior.target_ids, ['b', 'a'])
  assert.ok(matchingPolicy(actual, { ...prior, target_ids: ['a', 'b'] }))
  assert.ok(!matchingPolicy(actual, { ...actual, revision: actual.revision + 1 }))
  assert.ok(!matchingPolicy(actual, { ...actual, external_enabled: true }))
  assert.ok(!matchingPolicy(actual, { ...actual, target_ids: ['a'] }))
})

test('catalog preview excludes paused, unlinked and out-of-scope targets and never widens an empty selection', () => {
  const target: RelayTarget = { id: 'product', enabled: true, revision: 7, bot_uid: 'product-bot',
    account_id: 'sender', group_id: 'group', scope_ids: ['source'] }
  const rows = [target, { ...target, id: 'paused', enabled: false }, { ...target, id: 'unlinked', scope_ids: [] },
    { ...target, id: 'other', scope_ids: ['other'] }]
  assert.equal(availablePolicyTargets(selected, rows), 1)
  assert.equal(availablePolicyTargets(selected, rows, 'other'), 0)
  assert.equal(availablePolicyTargets(selected, rows, 'source'), 1)
  assert.equal(availablePolicyTargets({ ...selected, target_ids: [] }, rows), 0)
  assert.equal(availablePolicyTargets({ ...selected, target_ids: ['paused'] }, rows), 0)
  assert.equal(availablePolicyTargets({ ...selected, target_ids: ['unlinked'] }, rows), 0)
  assert.equal(availablePolicyTargets({ ...selected, mode: 'inherit', target_ids: [] }, rows), 2)
  assert.equal(availablePolicyTargets({ ...selected, external_enabled: false }, rows), 0)
  assert.equal(availablePolicyTargets({ ...selected, strategy: 'local_only' }, rows), 0)
})

test('explicit strategy is retired from selectable options while legacy backend records normalize cleanly', () => {
  assert.deepEqual(policyStrategies, ['inherit', 'auto', 'local_first', 'joint', 'local_only'])
  assert.equal((policyStrategies as readonly string[]).includes('explicit'), false)
  assert.equal(policyStrategies.includes('local_only'), true)
  assert.equal(normalizeExpertStrategy('explicit'), 'auto')
  assert.equal(normalizeExpertStrategy('local_only'), 'local_only')

  const legacyExplicit: ExpertPolicyInput = {
    mode: 'selected',
    target_ids: ['product'],
    revision: 3,
    strategy: 'explicit',
    external_enabled: true,
  }
  const normalized = checkedPolicy('agent', { success: true, data: legacyExplicit })
  assert.deepEqual(normalized, {
    mode: 'selected',
    target_ids: ['product'],
    revision: 3,
    strategy: 'auto',
    external_enabled: true,
  })
  assert.deepEqual(policyPayload('agent', legacyExplicit), normalized)
  assert.equal(collaborationSummary('off', legacyExplicit), 'directConsult')
  assert.equal(collaborationSummary('auto', legacyExplicit), 'autoConsult')
  assert.equal(collaborationSummary('required', legacyExplicit), 'requiredConsult')

  const legacyDisabled = checkedPolicy('agent', {
    success: true,
    data: { mode: 'disabled', target_ids: [], revision: 4, strategy: 'explicit', external_enabled: false },
  })
  assert.equal(legacyDisabled.strategy, 'auto')
  assert.equal(collaborationSummary('auto', legacyDisabled), 'autoLocal')

  const target: RelayTarget = {
    id: 'product', enabled: true, revision: 7, bot_uid: 'product-bot',
    account_id: 'sender', group_id: 'group', scope_ids: ['source'],
  }
  assert.equal(availablePolicyTargets(legacyExplicit, [target]), 1)

  assert.throws(() => checkedPolicy('scope', { success: true, data: { ...selected, strategy: 'explicit' } }))
  assert.throws(() => checkedPolicy('agent', {
    success: true,
    data: { mode: 'selected', target_ids: ['product'], revision: 3, strategy: 'explicit', external_enabled: false },
  }))
  assert.throws(() => checkedPolicy('agent', {
    success: true,
    data: { ...selected, strategy: 'bogus' as ExpertPolicyInput['strategy'] },
  }))
})
