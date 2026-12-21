import assert from 'node:assert/strict'
import test from 'node:test'
import { reactive } from 'vue'
import { fixture, flush } from '../../../test-utils/vueFixture.ts'

function deferred() {
  let resolve!: (value: unknown) => void
  let reject!: (error: Error) => void
  const promise = new Promise<unknown>((done, fail) => { resolve = done; reject = fail })
  return { promise, resolve, reject }
}

const views = [
  { view: 'OctoIssuesListView', api: 'listIssues', state: 'issues', data: { items: [{ id: 'new' }], total: 1 } },
  { view: 'OctoQualitySplitView', api: 'listQuality', state: 'page', data: { rows: [{ id: 'new', question: 'sample' }], stats: {} } },
  { view: 'OctoWorkbenchView', api: 'workbenchSummary', state: 'summary', data: { id: 'new', kpis: {} } },
]

for (const { view, api, state, data } of views) {
  test(view + ' applies only the latest reply, loading state and error', async t => {
    const reads: ReturnType<typeof deferred>[] = []
    const errors: string[] = []
    const { vm, close } = fixture(t).component(new URL('./' + view + '.vue', import.meta.url), {
      'vue-router': { useRoute: () => reactive({ query: {} }), useRouter: () => ({}) },
      'tdesign-vue-next': { MessagePlugin: { error: (message: string) => errors.push(message) } },
      '@/api/octo-business': {
        [api]: () => { const read = deferred(); reads.push(read); return read.promise },
        qualityStatus: async () => ({ data: {} }),
      },
    }, { kbs: [] })
    assert.equal(reads.length, 1)
    vm.reload()
    vm.reload()
    assert.equal(reads.length, 3)
    reads[1]!.reject(new Error('late failure'))
    await flush()
    assert.equal(vm.loading, true)
    assert.equal(errors.length, 0)
    reads[2]!.resolve({ data })
    await flush()
    assert.equal(vm.loading, false)
    assert.deepEqual(vm[state], 'items' in data ? data.items : data)
    reads[0]!.resolve({ data: { items: [], rows: [], id: 'old', kpis: {} } })
    await flush()
    assert.deepEqual(vm[state], 'items' in data ? data.items : data)
    vm.reload()
    close()
    reads[3]!.reject(new Error('after unmount'))
    await flush()
    assert.equal(errors.length, 0)
    assert.equal(vm.error || '', '')
  })
}

test('quality sample switch discards previous contacts and analysis', async t => {
  const contacts: ReturnType<typeof deferred>[] = []
  const analysis = deferred()
  const rows = [{ id: 'first', question: 'First' }, { id: 'second', question: 'Second' }]
  const { vm } = fixture(t).component(new URL('./OctoQualitySplitView.vue', import.meta.url), {
    'vue-router': { useRoute: () => reactive({ query: {} }), useRouter: () => ({}) },
    'tdesign-vue-next': { MessagePlugin: { success() {}, error() {} } },
    '@/api/octo-business': {
      listQuality: async () => ({ data: { rows, stats: {} } }),
      qualityStatus: async () => ({ data: {} }),
      listContacts: () => { const read = deferred(); contacts.push(read); return read.promise },
      analyzeQuality: () => analysis.promise,
    },
  }, { kbs: [{ id: 'kb', name: 'Docs' }] })
  await flush()
  const pending = vm.runDeepAnalyze()
  vm.selectRow(rows[1])
  contacts[1]!.resolve({ data: [{ id: 'new', name: 'New' }] })
  contacts[0]!.resolve({ data: [{ id: 'old', name: 'Old' }] })
  analysis.resolve({ data: { finding: { title: 'stale analysis' } } })
  await pending
  await flush()
  assert.equal(vm.newIssueContacts[0].value, 'new')
  assert.equal(vm.newIssue.title, 'Second')
  assert.equal(vm.deepDraft, null)
  assert.equal(vm.analyzing, false)
})

test('sharing loads once, discards late agent or tenant results and refuses read-only writes', async t => {
  const auth = reactive({ effectiveTenantId: 1 })
  const calls: string[] = []
  const reads: ReturnType<typeof deferred>[] = []
  const notices: string[] = []
  let organizations = 0
  const writing = deferred()
  const store = {
    organizations: [{ id: 'org', my_role: 'admin' }],
    fetchOrganizations: async () => { organizations++ },
    shareAgent: async () => { calls.push('share'); return writing.promise },
    unshareAgent: async () => { calls.push('unshare'); return { success: true } },
  }
  const { vm } = fixture(t).component(new URL('../../../components/AgentShareSettings.vue', import.meta.url), {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'tdesign-vue-next': { MessagePlugin: { success: (message: string) => notices.push(message), error: (message: string) => notices.push(message) } },
    '@/stores/auth': { useAuthStore: () => auth },
    '@/stores/organization': { useOrganizationStore: () => store },
    '@/api/organization': { listAgentShares: () => { const read = deferred(); reads.push(read); return read.promise } },
  }, { agentId: 'A' })
  await flush()
  assert.equal(reads.length, 1)
  assert.equal(organizations, 1)
  vm.$.props.agentId = 'B'
  await flush()
  assert.equal(reads.length, 2)
  reads[1]!.resolve({ success: true, data: [] })
  await flush()
  vm.selectedOrgId = 'org'
  const saving = vm.handleShare()
  assert.deepEqual(calls, ['share'])
  vm.$.props.readOnly = true
  await flush()
  const row = { id: 'share-b', organization_id: 'org', agent_id: 'B' }
  reads[2]!.resolve({ success: true, data: [row] })
  reads[0]!.resolve({ success: true, data: [{ id: 'stale' }] })
  writing.resolve({ success: true })
  await saving
  await flush()
  assert.equal(reads.length, 3)
  assert.equal(vm.shares[0].id, row.id)
  assert.equal(vm.shareColumns.some((column: { colKey: string }) => column.colKey === 'actions'), false)
  assert.equal(vm.submitting, false)
  assert.deepEqual(notices, [])
  await vm.handleUnshare(row)
  vm.selectedOrgId = 'org'
  await vm.handleShare()
  assert.deepEqual(calls, ['share'])
  auth.effectiveTenantId = 2
  await flush()
  assert.equal(vm.shares.length, 0)
  assert.equal(vm.selectedOrgId, '')
  assert.equal(reads.length, 4)
  vm.$.props.agentId = ''
  reads[3]!.resolve({ success: true, data: [row] })
  await flush()
  assert.equal(vm.shares.length, 0)
})
