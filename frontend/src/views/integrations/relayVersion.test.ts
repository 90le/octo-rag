import test from 'node:test'
import assert from 'node:assert/strict'
import type { RelayMembership, RelayRule, RelaySimulation, RelayView } from '@/api/octoRelay'
import { changedFields, checkVersion, effectiveRule, grant, proposedQuestion } from './relayVersion'

const legacy: RelayRule = {
  name: 'Example', responsibility: 'Reports', scope_ids: ['source'], roles: ['admin'], strategy: 'auto',
  aliases: [], exclusions: [], positive_examples: [], negative_examples: [],
}

test('legacy edits preserve their grant and a roster fallback may only narrow access', () => {
  assert.deepEqual(grant(legacy), { audience_policy: 'strict', consult_expired: false })
  assert.deepEqual(changedFields(legacy, { ...legacy, ...grant(legacy) }), [])
  assert.throws(() => grant({ ...legacy, audience_policy: 'other' } as unknown as RelayRule))
  assert.throws(() => grant({ ...legacy, consult_expired: 1 } as unknown as RelayRule))
  const rule: RelayRule = { ...legacy, purpose: 'request', audience_policy: 'group', consult_expired: true }
  assert.deepEqual(changedFields(legacy, { ...legacy, answer_exclusions: ['Legacy'] }), [])
  assert.deepEqual(grant(rule), { audience_policy: 'group', consult_expired: true })
  assert.deepEqual(grant({ ...rule, purpose: undefined }), grant(rule))
  assert.deepEqual(changedFields(legacy, { ...legacy, purpose: 'consult' }), [])
  assert.equal(effectiveRule(rule, { effective_audience_policy: 'strict' } as RelayMembership).audience_policy, 'strict')
  assert.throws(() => effectiveRule(legacy, { effective_audience_policy: 'group' } as RelayMembership))
})

test('pending edits require a distinct running revision and rule', () => {
  const edit: RelayView = {
    id: 'target', account_id: 'sender', group_id: 'group', bot_uid: 'example',
    rule: legacy, active_rule: legacy, enabled: true, pending: true, revision: 3, active_revision: 2,
  }
  checkVersion(edit)
  assert.throws(() => checkVersion({ ...edit, active_revision: 3 }))
  assert.throws(() => checkVersion({ ...edit, active_rule: undefined }))
  assert.throws(() => checkVersion({ ...edit, enabled: false }))
})

test('only an accepted agent decision can disclose a proposed question', () => {
  const preview: RelaySimulation = {
    candidate: true, reason: 'model_choice', action: 'delegate', revision: 1, dry_run: true, sent: false, proposed_question: 'Example?',
  }
  assert.equal(proposedQuestion(preview, true), 'Example?')
  assert.equal(proposedQuestion(preview, false), '')
  assert.equal(proposedQuestion({ ...preview, candidate: false }, true), '')
  assert.equal(proposedQuestion({ ...preview, action: 'clarify' }, true), '')
  assert.equal(proposedQuestion({ ...preview, reason: 'unknown' }, true), '')
})
