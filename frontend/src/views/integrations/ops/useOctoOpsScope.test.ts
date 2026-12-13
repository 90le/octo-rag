import test from 'node:test'
import assert from 'node:assert/strict'
import {
  createDefaultScope,
  defaultIssueKindForQA,
  opsScope,
  partitionTargetsForBot,
  resetOpsScope,
  resolveScopeQuery,
  selectedReportDates,
} from './useOctoOpsScope.ts'

test('resolveScopeQuery handles default 14d, private DM type, specific scope, locked KB and reversed custom range', () => {
  const s = createDefaultScope()
  assert.equal(s.days, 14)

  const dmScope = { ...s, sourceValue: 'type:dm', kbId: 'kb-media', keyword: ' 聚光 ' }
  const q1 = resolveScopeQuery(dmScope)
  assert.equal(q1.scope_id, '')
  assert.equal(q1.source_type, 'dm')
  assert.equal(q1.knowledge_base_id, 'kb-media')
  assert.equal(q1.keyword, '聚光')

  // Locked KB overrides kbId
  const locked = { ...s, kbId: 'kb-other', lockedKbId: 'kb-locked' }
  assert.equal(resolveScopeQuery(locked).knowledge_base_id, 'kb-locked')

  // Reversed custom dates are normalized automatically in +08:00
  const reversed = { ...s, sourceValue: 'scope:sc-1', days: 0, customFrom: '2026-11-15', customTo: '2026-11-01' }
  const q2 = resolveScopeQuery(reversed)
  assert.equal(q2.scope_id, 'sc-1')
  assert.equal(q2.source_type, '')
  assert.ok(q2.from < q2.to)
  assert.equal(q2.from, new Date('2026-11-01T00:00:00+08:00').toISOString())
  assert.equal(q2.to, new Date('2026-11-16T00:00:00+08:00').toISOString())
})

test('resetOpsScope preserves lockedKbId while clearing other filters', () => {
  opsScope.keyword = 'abc'
  opsScope.sourceValue = 'type:dm'
  opsScope.lockedKbId = 'kb-locked'
  opsScope.kbId = 'kb-locked'
  opsScope.days = 30
  resetOpsScope()
  assert.equal(opsScope.keyword, '')
  assert.equal(opsScope.sourceValue, '')
  assert.equal(opsScope.kbId, 'kb-locked')
  assert.equal(opsScope.days, 14)
  // clean up shared reactive state
  opsScope.lockedKbId = ''
  opsScope.kbId = ''
})

test('partitionTargetsForBot separates valid shared targets from incompatible targets on bot switch', () => {
  const targets = [
    { key: 'group:g-mgmt', kind: 'group' as const, group_id: 'g-mgmt', label: '管理层周报群', channel_kind: '主群' },
    { key: 'group:g-only-a', kind: 'group' as const, group_id: 'g-only-a', label: '内测群A', channel_kind: '主群' },
    { key: 'dm:uid-qbb', kind: 'dm' as const, uid: 'uid-qbb', label: '邱彬彬', channel_kind: '私聊' },
    { key: 'dm:uid-linm', kind: 'dm' as const, uid: 'uid-linm', label: '林敏', channel_kind: '私聊' },
  ]
  const res = partitionTargetsForBot(targets, new Set(['group:g-mgmt']), new Set(['uid-qbb']))
  assert.deepEqual(res.valid.map((t) => t.key), ['group:g-mgmt', 'dm:uid-qbb'])
  assert.deepEqual(res.invalid.map((t) => t.key), ['group:g-only-a', 'dm:uid-linm'])
})

test('defaultIssueKindForQA enforces R06 guard for technical/parse/retrieval/interrupted failures', () => {
  assert.equal(defaultIssueKindForQA({ interrupted: true, outcome: 'suspected_gap' }), 'bug')
  assert.equal(defaultIssueKindForQA({ outcome: 'failed' }), 'bug')
  assert.equal(defaultIssueKindForQA({ outcome: 'retrieval_warning' }), 'bug')
  assert.equal(defaultIssueKindForQA({ unavailable_sources: 2, outcome: 'answered' }), 'bug')
  assert.equal(defaultIssueKindForQA({ outcome: 'suspected_gap' }), 'missing')
  assert.equal(defaultIssueKindForQA({ outcome: 'answered', review: { suggestion: 'process' } }), 'missing')
  assert.equal(defaultIssueKindForQA({ outcome: 'answered', review: { suggestion: 'watch' } }), 'suggestion')
})

test('manual report dates use the toolbar timezone and never request future data', () => {
  const now = Date.parse('2026-05-02T10:00:00+08:00')
  const scope = { ...createDefaultScope(), days: 0, customFrom: '2026-05-01', customTo: '2026-05-01' }
  assert.deepEqual(selectedReportDates(scope, now), {
    from: '2026-04-30T16:00:00.000Z', to: '2026-05-01T16:00:00.000Z',
  })
  assert.deepEqual(selectedReportDates({ ...scope, customFrom: '2026-05-02' }, now), {
    from: '2026-04-30T16:00:00.000Z', to: new Date(now).toISOString(),
  })
  assert.deepEqual(selectedReportDates({ ...scope, customTo: '' }, now), { error: 'required' })
  assert.deepEqual(selectedReportDates({ ...scope, customFrom: '2026-02-30' }, now), { error: 'invalid' })
  assert.deepEqual(selectedReportDates({ ...scope, customTo: '2026-05-03' }, now), { error: 'future' })
  assert.deepEqual(selectedReportDates({ ...scope, customFrom: '2026-01-01' }, now), { error: 'tooLong' })
  assert.ok('from' in selectedReportDates({ ...scope, customFrom: '2026-01-29' }, now))
})
