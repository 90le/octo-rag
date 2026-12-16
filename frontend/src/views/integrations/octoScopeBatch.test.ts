import assert from 'node:assert/strict'
import test from 'node:test'
import { fixture, flush } from '../../test-utils/vueFixture.ts'
import zh from '../../i18n/locales/zh-CN/channelTeam'
import {
  applyBatchOperation,
  executeBatchPreview,
  executeBatchSave,
  summarizePreviewDiff,
} from './octoScopeBatch'
import type { OctoConfigurationPreview, OctoConfigurationSnapshot, OctoScopeConfiguration } from '@/api/octo'

const baseConfig = (over: Partial<OctoScopeConfiguration> = {}): OctoScopeConfiguration => ({
  query_ids: ['kb-1'],
  manage_ids: [],
  inherit_parent: true,
  allow_knowledge_creation: false,
  aggregate_child_issues: false,
  allow_public_web: false,
  member_questions_enabled: true,
  ...over,
})

const snapshotOf = (id: string, revision: string, cfg: OctoScopeConfiguration): OctoConfigurationSnapshot => ({
  scope: {
    id,
    account_id: 'bot-1',
    group_id: 'group-1',
    subarea_id: id === 'main' ? '' : id,
    display_name: id,
    name_source: 'octo',
    sync_status: 'verified',
    checked_at: null,
    verified_at: '2026-01-01T00:00:00Z',
    sync_error: '',
    inherit_parent: cfg.inherit_parent,
    allow_knowledge_creation: cfg.allow_knowledge_creation,
    aggregate_child_issues: cfg.aggregate_child_issues,
    allow_public_web: cfg.allow_public_web,
    member_questions_enabled: cfg.member_questions_enabled,
  },
  query_ids: cfg.query_ids,
  manage_ids: cfg.manage_ids,
  parent_query_ids: ['kb-1'],
  child_areas: [],
  revision,
})

test('applyBatchOperation handles grant, revoke, and copy without mutating non-KB flags', () => {
  const baseline = baseConfig({ query_ids: ['kb-1'], manage_ids: ['kb-1'], allow_public_web: true })
  const editable = new Set(['kb-1', 'kb-2'])

  const granted = applyBatchOperation(baseline, { mode: 'grant', kbIds: ['kb-2', 'kb-foreign'], query: true, manage: false }, editable)
  assert.equal(granted.changed, true)
  assert.deepEqual(granted.next.query_ids, ['kb-1', 'kb-2'])
  assert.deepEqual(granted.next.manage_ids, ['kb-1'])
  assert.deepEqual(granted.skippedKBs, ['kb-foreign'])
  assert.equal(granted.next.allow_public_web, true)

  const revoked = applyBatchOperation(granted.next, { mode: 'revoke', kbIds: ['kb-1'], query: true, manage: true }, editable)
  assert.equal(revoked.changed, true)
  assert.deepEqual(revoked.next.query_ids, ['kb-2'])
  assert.deepEqual(revoked.next.manage_ids, [])

  const copied = applyBatchOperation(baseline, {
    mode: 'copy',
    source: baseConfig({ query_ids: ['kb-2', 'kb-foreign'], manage_ids: ['kb-2'], allow_public_web: false, inherit_parent: false }),
  }, editable)
  assert.equal(copied.changed, true)
  assert.deepEqual(copied.next.query_ids, ['kb-2'])
  assert.deepEqual(copied.next.manage_ids, ['kb-2'])
  assert.deepEqual(copied.skippedKBs, ['kb-foreign'])
  // Target flags stay untouched when copying KB grants.
  assert.equal(copied.next.allow_public_web, true)
  assert.equal(copied.next.inherit_parent, true)
})

test('summarizePreviewDiff reports additions, revocations, inherited fallbacks, and child impact', () => {
  const preview: OctoConfigurationPreview = {
    token: 'tok-1',
    impacts: [
      {
        scope_id: 'sub-1',
        display_name: 'Subarea 1',
        subarea_id: 'sub-1',
        changes: [
          { knowledge_base_id: 'kb-2', before: { query_mode: 'none', can_manage: false }, after: { query_mode: 'direct', can_manage: true } },
          { knowledge_base_id: 'kb-1', before: { query_mode: 'direct', can_manage: true }, after: { query_mode: 'inherited', can_manage: false } },
        ],
      },
      {
        scope_id: 'sub-child',
        display_name: 'Child',
        subarea_id: 'sub-child',
        changes: [
          { knowledge_base_id: 'kb-2', before: { query_mode: 'none', can_manage: false }, after: { query_mode: 'inherited', can_manage: false } },
        ],
      },
    ],
  }
  const summary = summarizePreviewDiff(preview, 'sub-1')
  assert.deepEqual(summary.added, ['kb-2'])
  assert.deepEqual(summary.revoked, ['kb-1'])
  assert.deepEqual(summary.inheritedFallback, ['kb-1'])
  assert.equal(summary.affectedChildren, 1)
})

test('executeBatchPreview and executeBatchSave isolate skipped targets and 409 conflicts per item', async () => {
  const targets = [
    { id: 's1', label: '群 1' },
    { id: 's2', label: '群 2（冲突）' },
    { id: 's3', label: '群 3（已一致）' },
    { id: 's4', label: '群 4（无权读取）' },
  ]
  const previewItems = await executeBatchPreview(targets, { mode: 'grant', kbIds: ['kb-2'], query: true, manage: false }, {
    editableKBs: new Set(['kb-1', 'kb-2']),
    async readConfig(id) {
      if (id === 's4') throw new Error('forbidden')
      if (id === 's3') return { data: snapshotOf(id, 'rev-3', baseConfig({ query_ids: ['kb-1', 'kb-2'] })) }
      return { data: snapshotOf(id, `rev-${id}`, baseConfig({ query_ids: ['kb-1'] })) }
    },
    async previewConfig(id, revision) {
      return {
        data: {
          token: `tok-${id}-${revision}`,
          impacts: [{
            scope_id: id,
            display_name: id,
            subarea_id: id,
            changes: [{ knowledge_base_id: 'kb-2', before: { query_mode: 'none', can_manage: false }, after: { query_mode: 'direct', can_manage: false } }],
          }],
        },
      }
    },
  })

  assert.equal(previewItems.map(i => i.status).join(','), 'ready,ready,skipped,error')
  assert.deepEqual(previewItems[0]!.summary?.added, ['kb-2'])

  const saveResults = await executeBatchSave(previewItems, {
    async saveConfig(id) {
      if (id === 's2') {
        const err = new Error('stale') as Error & { code: string; status: number }
        err.code = 'octo_stale_preview'
        err.status = 409
        throw err
      }
      return { data: { token: '', impacts: [] } }
    },
  })

  assert.equal(saveResults[0]!.status, 'saved')
  assert.equal(saveResults[1]!.status, 'failed')
  assert.equal(saveResults[1]!.reason, 'stale409')
  assert.match(zh.channelTeam.directory.stale409, /409/)
  assert.equal(saveResults[2]!.status, 'skipped')
  assert.equal(saveResults[3]!.status, 'failed')
})

test('changing workspaces cancels outstanding batch reads before preview or subsequent saves', async () => {
  const targets = ['a', 'b'].map(id => ({ id, label: id }))
  const calls: string[] = []
  let current = true
  const preview = await executeBatchPreview(targets, { mode: 'grant', kbIds: ['kb-2'], query: true, manage: false }, {
    isCurrent: () => current,
    async readConfig(id) {
      calls.push('read-' + id)
      current = false
      return { data: snapshotOf(id, 'rev', baseConfig()) }
    },
    async previewConfig(id) {
      calls.push('preview-' + id)
      return { data: { token: 'test', impacts: [] } }
    },
  })
  assert.deepEqual(preview, [])
  assert.deepEqual(calls, ['read-a'])
  current = true
  const result = await executeBatchSave(targets.map(target => ({
    ...target, scopeId: target.id, status: 'ready' as const, skippedKBs: [], revision: 'rev', token: 'test', draft: baseConfig(),
  })), {
    isCurrent: () => current,
    async saveConfig(id) {
      calls.push('save-' + id)
      current = false
      return { data: { token: '', impacts: [] } }
    },
  })
  assert.equal(result.length, 1)
  assert.deepEqual(calls, ['read-a', 'save-a'])
})

test('batch dialog requires a fresh preview before submitting the same selection again', async t => {
  let saves = 0
  const { vm } = fixture(t).component(new URL('./OctoScopeBatchDialog.vue', import.meta.url), {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    '@/api/octo': {
      readOctoConfiguration: async (id: string) => ({ data: snapshotOf(id, 'rev', baseConfig()) }),
      previewOctoConfiguration: async () => ({ data: { token: 'test', impacts: [] } }),
      saveOctoConfiguration: async () => { saves++; throw { status: 409 } },
    },
  }, { visible: true, scopes: [{ id: 'target', label: 'Demo' }], kbs: [], fixedKbId: 'kb-2' })
  vm.selectAll()
  await flush()
  await vm.runPreview()
  assert.equal(vm.readyCount, 1)
  await vm.runSave()
  await vm.runSave()
  assert.equal(saves, 1)
  assert.equal(vm.saveResults[0].reason, 'stale409')
  await vm.runPreview()
  await vm.runSave()
  assert.equal(saves, 2)
})
