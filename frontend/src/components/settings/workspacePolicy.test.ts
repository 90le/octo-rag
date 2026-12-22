import test from 'node:test'
import assert from 'node:assert/strict'
import { changes, policyURL, toDraft, samePolicyScope, policyFailure } from './workspacePolicy.ts'

test('legacy empty settings do not enable persistence or alter omitted fields', () => {
  const legacy = toDraft({})
  assert.equal(legacy.enabled, '')
  assert.deepEqual(changes(legacy, legacy), {})
  const current = toDraft({ enabled: true, im: false, session_bytes: 100 })
  assert.deepEqual(changes(current, { ...current, im: '', session_bytes: '0' }), { im: null, session_bytes: 0 })
  assert.deepEqual(changes(current, { ...current, enabled: 'false' }), { enabled: false })
  assert.deepEqual(changes(current, { ...current, session_bytes: '' }), { session_bytes: null })
})

test('reject invalid or lossy limits before calling the server', () => {
  const blank = toDraft({})
  for (const value of ['-1', '1e3', '0.5', 'Infinity', '9007199254740992', ' ']) {
    assert.equal(changes(blank, { ...blank, file_bytes: value }), null)
  }
  assert.equal(changes(blank, { ...blank, idle_days: '36501' }), null)
  assert.equal(changes(blank, { ...blank, versions: '1000001' }), null)
  assert.equal(changes(blank, { ...blank, enabled: 'unknown' }), null)
})

test('workspace and named policies use separate admin paths', () => {
  assert.equal(policyURL(), '/api/v1/sandbox-configs/workspace-policy/persistence')
  assert.equal(policyURL('a/b'), '/api/v1/sandbox-configs/a%2Fb/persistence-policy')
})

test('a stale tab or retried request cannot substitute another scope at the same revision', () => {
  const read = { tenant: '7', actor: 'alice', config: 'cfg' }
  assert.ok(samePolicyScope(read, { ...read }))
  for (const other of [{ tenant: '8' }, { actor: 'bob' }, { config: '' }]) {
    assert.equal(samePolicyScope(read, { ...read, ...other }), false)
  }
  assert.equal(samePolicyScope(undefined, read), false)
})

test('authentication loss hides the form, conflicts and unknown results require refresh', () => {
  for (const status of [401, 403]) assert.deepEqual(policyFailure({ $httpStatus: status }), { hide: true, message: 'failed' })
  assert.deepEqual(policyFailure({ status: 409 }), { hide: false, message: 'conflict' })
  assert.deepEqual(policyFailure(null), { hide: false, message: 'failed' })
})
