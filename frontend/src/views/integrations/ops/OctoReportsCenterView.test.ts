import assert from 'node:assert/strict'
import test, { type TestContext } from 'node:test'
import { reactive } from 'vue'
import { readFileSync } from 'node:fs'
import { runInNewContext } from 'node:vm'
import ts from 'typescript'
import { fixture, flush } from '../../../test-utils/vueFixture.ts'
import { createDefaultScope, resolveScopeQuery, selectedReportDates } from './useOctoOpsScope'

function reportsFixture(t: TestContext) {
  const f = fixture(t)
  const calls: Array<{ id: string; dates: object }> = []
  const notices: string[] = []
  const updates: number[] = []
  const opsScope = reactive(createDefaultScope())
  const row = { id: 'weekly', period: 'previous_week' }
  const api = {
    issueReport: async () => ({ data: { total: 1 } }),
    workbenchSummary: async () => ({ data: {} }),
    listReportSchedules: async () => ({ data: [row] }),
    listAllReportRuns: async (_status: string, _schedule: string, _offset: number, _limit: number):
      Promise<{ data: Array<{ id: string; status?: string }>; total?: number; attention_total?: number }> => ({ data: [] }),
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
  }, { scopes: [], bots: [], kbs: [], onRunsUpdated: (count: number) => updates.push(count) })
  return { vm, close, calls, notices, row, opsScope, api, updates }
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

test('report history requests one bounded page and encodes the selected schedule and status', () => {
  const source = readFileSync(new URL('../../../api/octo-business.ts', import.meta.url), 'utf8')
  const api: Record<string, any> = {}
  runInNewContext(ts.transpileModule(source, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText, {
    exports: api, URLSearchParams,
    require: (name: string) => {
      assert.equal(name, '@/utils/request')
      return { get: (url: string) => url }
    },
  })
  assert.equal(api.listAllReportRuns(), '/api/v1/octo/business/report-runs?offset=0&limit=20')
  const path = api.listAllReportRuns('uncertain', 'weekly & team', 20, 20)
  const query = new URLSearchParams(path.split('?')[1])
  assert.deepEqual(Object.fromEntries(query), {
    status: 'uncertain', schedule_id: 'weekly & team', offset: '20', limit: '20',
  })
})

test('history pages retain filters while attention badges use the tenant aggregate', async t => {
  const { vm, api, updates } = reportsFixture(t)
  await flush()
  const pages: unknown[][] = []
  api.listAllReportRuns = async (status, schedule, offset, limit) => {
    pages.push([status, schedule, offset, limit])
    return { data: [{ id: String(offset), status }], total: 43, attention_total: 59 }
  }
  vm.historyStatus = 'uncertain'
  vm.historyScheduleId = 'weekly'
  await vm.resetHistoryPage()
  await vm.changeHistoryPage(3)
  assert.equal(vm.historyTotal, 43)
  assert.equal(vm.runs[0].id, '40')
  assert.equal(vm.attentionRunsCount, 59)
  assert.deepEqual(updates, [59, 59])
  vm.historyStatus = 'sent'
  await vm.resetHistoryPage()
  assert.equal(vm.historyPage, 1)
  assert.equal(vm.attentionRunsCount, 59)
  assert.deepEqual(pages, [
    ['uncertain', 'weekly', 0, 20],
    ['uncertain', 'weekly', 40, 20],
    ['sent', 'weekly', 0, 20],
  ])
})

test('history recovers a removed last page, rejects stale totals and clears controls on denial', async t => {
  const { vm, api, updates, notices } = reportsFixture(t)
  await flush()
  let finish!: (page: { data: { id: string }[]; total: number; attention_total: number }) => void
  api.listAllReportRuns = () => new Promise(resolve => { finish = resolve })
  const pending = vm.changeHistoryPage(2)
  const offsets: number[] = []
  api.listAllReportRuns = async (_status, _schedule, offset) => {
    offsets.push(offset)
    return { data: offset ? [] : [{ id: 'current' }], total: 20, attention_total: 0 }
  }
  await vm.loadRuns()
  finish({ data: [{ id: 'stale' }], total: 21, attention_total: 9 })
  await pending
  assert.deepEqual(offsets, [20, 0])
  assert.equal(vm.historyPage, 1)
  assert.equal(vm.runs[0].id, 'current')
  assert.deepEqual(updates, [0])
  api.listAllReportRuns = async () => { throw new Error('denied') }
  await vm.loadRuns()
  assert.equal(vm.runs.length, 0)
  assert.equal(vm.historyTotal, 0)
  assert.deepEqual(notices, ['octoWorkspace.historyFailed'])
  assert.deepEqual(updates, [0], 'denied history does not report a fabricated aggregate')
})
