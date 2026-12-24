import assert from 'node:assert/strict'
import test from 'node:test'
import type { CollaborationPolicyView } from '../api/chat/collaboration'
import {
  policyExplicitFields, policyUnlimited, sameEffectivePolicy, withV14Policy,
} from './collaborationPolicy'

function view(overrides: Partial<CollaborationPolicyView> = {}): CollaborationPolicyView {
  const value = (v: number, source = 'agent') => ({ value: v, state: v ? 'limited' : 'unlimited', source })
  return {
    surface: 'im', mode: { mode: 'auto', state: 'set', source: 'channel' },
    max_concurrency: value(4, 'channel'), timeout_seconds: value(0, 'system_default'),
    model_call_limit: value(0, 'system_default'), token_limit: value(0, 'system_default'),
    cost_limit: value(0, 'system_default'), main_task_deadline: value(0, 'system_default'),
    external_reply_wait: value(600, 'legacy_fallback'),
    child_inherits_policy: true, child_permissions_intersect: true, ...overrides,
  }
}

test('v1.4 policy explicitly records zero while preserving quota values', () => {
  const team = withV14Policy({
    mode: 'auto', max_concurrency: 4, timeout_seconds: 0, model_call_limit: 0,
    token_limit: 2_000_000, cost_limit_micros: 500_000, cost_currency: 'CNY',
  })
  assert.equal(team.policy_version, 1)
  assert.deepEqual(team.policy_explicit, [
    'mode', 'max_concurrency', 'timeout_seconds', 'model_call_limit', 'token_limit', 'cost_limit',
  ])
  assert.deepEqual(policyExplicitFields({ mode: 'auto', timeout_seconds: 0 }), ['mode', 'timeout_seconds'])
  assert.equal(policyUnlimited({ value: 0, state: 'unlimited', source: 'agent' }), true)
  assert.equal(policyUnlimited({ value: 0, state: 'default', source: 'system_default' }), true)
  assert.equal(policyUnlimited({ value: 10, state: 'limited', source: 'agent' }), false)
})

test('readback comparison covers concurrency, timeout and every quota field', () => {
  const expected = view({ token_limit: { value: 1_000, state: 'limited', source: 'agent' } })
  assert.equal(sameEffectivePolicy(expected, view({
    token_limit: { value: 1_000, state: 'limited', source: 'agent' },
  })), true)
  assert.equal(sameEffectivePolicy(expected, view({
    token_limit: { value: 1_001, state: 'limited', source: 'agent' },
  })), false)
  assert.equal(sameEffectivePolicy(expected, view({
    timeout_seconds: { value: 600, state: 'limited', source: 'legacy_auto' },
  })), false)
  assert.equal(sameEffectivePolicy(expected, view({
    max_concurrency: { value: 3, state: 'limited', source: 'deployment' },
  })), false)
  assert.equal(sameEffectivePolicy(expected, view({
    model_call_limit: { value: 1, state: 'limited', source: 'agent' },
  })), false)
  assert.equal(sameEffectivePolicy(expected, view({
    cost_limit: { value: 1, currency: 'CNY', state: 'limited', source: 'agent' },
  })), false)
  assert.equal(sameEffectivePolicy(expected, view({
    token_limit: expected.token_limit, cost_limit: expected.cost_limit,
  })), true)
})
