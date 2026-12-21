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
      'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
      'vue-router': { useRoute: () => reactive({ query: {} }), useRouter: () => ({}) },
      '@/stores/auth': { useAuthStore: () => ({ effectiveTenantId: 1 }) },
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
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'vue-router': { useRoute: () => reactive({ query: {} }), useRouter: () => ({}) },
    '@/stores/auth': { useAuthStore: () => ({ effectiveTenantId: 1 }) },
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

for (const change of ['unmount', 'switch tenant', 'change header', 'same tenant']) {
  test('bulk review checks original workspace before starting a scan: ' + change, async t => {
    const batch = deferred()
    const auth = reactive({ effectiveTenantId: 7 })
    let header = '7'
    let scans = 0
    let refreshes = 0
    const { vm, close } = fixture(t, {
      getItem: key => key === 'weknora_selected_tenant_id' ? header : null,
      setItem() {}, removeItem() {},
    }).component(new URL('./OctoQualitySplitView.vue', import.meta.url), {
      'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
      'vue-router': { useRoute: () => reactive({ query: {} }), useRouter: () => ({}) },
      '@/stores/auth': { useAuthStore: () => auth },
      'tdesign-vue-next': { MessagePlugin: {} },
      '@/api/octo-business': {
        listQuality: async () => { refreshes++; return { data: { rows: [{ id: 'first', question: 'First' }], stats: {} } } },
        qualityStatus: async () => ({ data: {} }),
        batchQuality: () => batch.promise,
        runQualityNow: async () => { scans++ },
      },
    }, { kbs: [] })
    await flush()
    vm.toggleOne('first', true)
    const pending = vm.bulkAction('review', '')
    assert.equal(vm.submitting, true)
    if (change === 'unmount') close()
    if (change === 'switch tenant') auth.effectiveTenantId = 8
    if (change === 'change header') header = '8'
    batch.resolve({ data: [{ state: 'updated' }] })
    await pending
    assert.equal(scans, change === 'same tenant' ? 1 : 0)
    assert.equal(refreshes, change === 'same tenant' ? 2 : 1)
  })
}

for (const switchLibrary of [false, true]) {
  test('deep analysis refresh keeps selection and latest form: switch library ' + switchLibrary, async t => {
    const refreshed = deferred()
    let reads = 0
    const row = { id: 'first', question: 'First', review: { library_id: 'default' } }
    const { vm } = fixture(t).component(new URL('./OctoQualitySplitView.vue', import.meta.url), {
      'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
      'vue-router': { useRoute: () => reactive({ query: {} }), useRouter: () => ({}) },
      '@/stores/auth': { useAuthStore: () => ({ effectiveTenantId: 7 }) },
      'tdesign-vue-next': { MessagePlugin: { success() {} } },
      '@/api/octo-business': {
        listQuality: () => ++reads === 1 ? Promise.resolve({ data: { rows: [row], stats: {} } }) : refreshed.promise,
        qualityStatus: async () => ({ data: {} }),
        listContacts: async () => ({ data: [] }),
        analyzeQuality: async () => ({ data: { finding: { title: 'Evidence', reason: 'Verified' } } }),
      },
    }, { kbs: [{ id: 'default', name: 'Docs' }, { id: 'chosen', name: 'Chosen' }] })
    await flush()
    vm.analyzeKbId = 'chosen'
    const pending = vm.runDeepAnalyze()
    await flush()
    assert.equal(reads, 2)
    assert.equal(vm.deepDraft.finding.title, 'Evidence')
    assert.equal(vm.newIssue.note, 'Verified')
    vm.newIssue.title = 'Operator edit'
    if (switchLibrary) vm.analyzeKbId = 'default'
    refreshed.resolve({ data: { rows: [{ ...row, review: { library_id: 'server', title: 'Older title' } }], stats: {} } })
    await pending
    assert.equal(vm.newIssue.title, 'Operator edit')
    assert.equal(vm.activeId, 'first')
    assert.equal(vm.analyzeKbId, switchLibrary ? 'default' : 'chosen')
    if (switchLibrary) assert.equal(vm.deepDraft, null)
    else assert.equal(vm.effectiveFinding.title, 'Evidence')
    assert.equal(vm.analyzing, false)
  })
}
