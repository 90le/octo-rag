import assert from 'node:assert/strict'
import test, { type TestContext } from 'node:test'
import { reactive } from 'vue'
import { fixture, flush } from '../../../test-utils/vueFixture.ts'
import { createDefaultScope, resolveScopeQuery, selectedReportDates } from './useOctoOpsScope'

function reportsFixture(t: TestContext) {
  const f = fixture(t)
  const calls: Array<{ id: string; dates: object }> = []
  const notices: string[] = []
  const opsScope = reactive(createDefaultScope())
  const row = { id: 'weekly', period: 'previous_week' }
  const api = {
    issueReport: async () => ({ data: { total: 1 } }),
    workbenchSummary: async () => ({ data: {} }),
    listReportSchedules: async () => ({ data: [row] }),
    listAllReportRuns: async () => ({ data: [] as Array<{ id: string }> }),
    generateReportRun: async (id: string, dates: object) => {
      calls.push({ id, dates })
      return { data: { status: 'pending' } }
    },
    sendReportRunV3: () => assert.fail('generating a report must never send it'),
  }
  const record = (message: string) => notices.push(message)
  const { vm, close } = f.component(new URL('./OctoReportsCenterView.vue', import.meta.url), {
    'vue-router': { useRoute: () => ({ query: {} }) },
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'tdesign-vue-next': { MessagePlugin: { success: record, warning: record, error: record } },
    '@/api/octo-business': api,
    './useOctoOpsScope': { opsScope, resolveScopeQuery, selectedReportDates },
  }, { scopes: [], bots: [], kbs: [] })
  return { vm, close, calls, notices, row, opsScope, api }
}

test('subscription generation keeps the default period and accepts an explicit custom date range', async t => {
  const { vm, calls, notices, row, opsScope } = reportsFixture(t)
  await flush()
  assert.equal(vm.reload, vm.loadAll, 'the fixture preserves the public reload alias')
  await vm.generateNow(row, true)
  assert.equal(calls.length, 0)
  assert.deepEqual(notices, ['octoWorkspace.datesRequired'])
  Object.assign(opsScope, { days: 0, customFrom: '2025-04-02', customTo: '2025-04-05' })
  await vm.generateNow(row)
  assert.deepEqual(Object.keys(calls[0]!.dates), [])
  await Promise.all([vm.generateNow(row, true), vm.generateNow(row, true)])
  assert.equal(calls.length, 2)
  assert.deepEqual(calls[1], {
    id: row.id,
    dates: { from: '2025-04-01T16:00:00.000Z', to: '2025-04-05T16:00:00.000Z' },
  })
  assert.equal(vm.sub, 'history')
  assert.equal(vm.historySchedule.id, row.id)
})

test('late report and history requests cannot overwrite a newer selection', async t => {
  const { vm, api } = reportsFixture(t)
  await flush()
  let finishReport!: (value: { data: { total: number } }) => void
  let finishHistory!: (value: { data: Array<{ id: string }> }) => void
  api.issueReport = () => new Promise(done => { finishReport = done })
  api.listAllReportRuns = () => new Promise(done => { finishHistory = done })
  const first = Promise.all([vm.loadOverview(), vm.loadRuns()])
  api.issueReport = async () => ({ data: { total: 7 } })
  api.listAllReportRuns = async () => ({ data: [{ id: 'latest' }] })
  await Promise.all([vm.loadOverview(), vm.loadRuns()])
  finishReport({ data: { total: 1 } })
  finishHistory({ data: [{ id: 'earlier' }] })
  await first
  assert.equal(vm.reportData.total, 7)
  assert.equal(vm.runs[0].id, 'latest')
})

test('export treats report titles and body as plain text', t => {
  const { vm } = reportsFixture(t)
  const text = '</title><script>test()</script>&'
  const escaped = '&lt;/title&gt;&lt;script&gt;test()&lt;/script&gt;&amp;'
  const html = vm.wrapHtmlDoc(text, text)
  assert.ok(!html.includes('<script>'))
  for (const tag of ['title', 'h1', 'pre']) {
    assert.ok(html.includes('<' + tag + '>' + escaped + '</' + tag + '>'))
  }
})

test('a pending destination can still be approved when an earlier destination needs reconciliation', t => {
  const { vm } = reportsFixture(t)
  for (const status of ['uncertain', 'failed']) {
    assert.equal(vm.canApprovePending({ status, deliveries: [{ status }, { status: 'pending' }] }), true)
    assert.equal(vm.canApprovePending({ status, deliveries: [{ status }, { status: 'sent' }] }), false)
  }
  assert.equal(vm.canApprovePending({ status: 'pending', deliveries: [{ status: 'sending' }] }), false)
  assert.equal(vm.canApprovePending({ status: 'pending', deliveries: [] }), true)
})
