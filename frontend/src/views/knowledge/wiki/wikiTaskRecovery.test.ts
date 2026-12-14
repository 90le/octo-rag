import assert from 'node:assert/strict'
import test from 'node:test'
import { ref } from 'vue'
import { fixture, flush } from '../../../test-utils/vueFixture.ts'

function dependencies(api: object) {
  return {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key, locale: ref('zh-CN') }) },
    'tdesign-vue-next': { MessagePlugin: { success() {} } },
    '@/api/wiki': api,
  }
}

for (const canEdit of [false, true]) {
  test('Wiki recovery retries only failed or partial documents, canEdit=' + canEdit, async t => {
    const writes: string[][] = []
    const { vm } = fixture(t).component(new URL('./WikiDocumentRecovery.vue', import.meta.url), dependencies({
      listWikiDocuments: async () => ({ documents: [
        { knowledge_id: 'one', wiki_status: 'failed', parse_status: 'completed' },
        { knowledge_id: 'two', wiki_status: 'partial', parse_status: 'completed' },
        { knowledge_id: 'done', wiki_status: 'completed' },
      ], failed_total: 2, total: 3 }),
      retryWikiDocuments: async (_: string, ids: string[]) => { writes.push(ids); return { requeued: ids.length } },
    }), { knowledgeBaseId: 'kb', canEdit })
    await flush()
    assert.equal(vm.failedTotal, 2)
    await vm.retry(['done'])
    await Promise.all([vm.retry(['one', 'two']), vm.retry(['one'])])
    assert.deepEqual(writes, canEdit ? [['one', 'two']] : [])
  })
}

test('stalled recovery ignores duplicate actions and stops polling after publication', async t => {
  let reads = 0
  let writes = 0
  const { vm } = fixture(t).component(new URL('./WikiGenerationDrawer.vue', import.meta.url), dependencies({
    listWikiGenerationTasks: async () => ({ data: { tasks: [
      { knowledge_id: 'doc', status: ['stalled', 'running', 'published'][reads++] },
    ] } }),
    retryWikiGenerationTasks: async () => { writes++; return { data: { queued: ['doc'], skipped: 0 } } },
  }), { kbId: 'kb', visible: true })
  await flush()
  assert.equal(vm.retryable[0], 'doc')
  await Promise.all([vm.retry(['doc']), vm.retry(['doc'])])
  assert.equal(writes, 1)
  t.mock.timers.tick(5000)
  await flush()
  assert.equal(vm.tasks[0].status, 'published')
  t.mock.timers.tick(30000)
  assert.equal(reads, 3)
})

test('switching to generation pauses document polls until returning or a completion event', async t => {
  let reads = 0
  const { vm } = fixture(t).component(new URL('./WikiDocumentRecovery.vue', import.meta.url), dependencies({
    listWikiDocuments: async () => ({ documents: [], total: 0, failed_total: ++reads }),
  }), { knowledgeBaseId: 'kb', canEdit: true })
  await flush()
  vm.open()
  await flush()
  vm.view = 'tasks'
  await flush()
  vm.refresh(false)
  await flush()
  assert.equal(reads, 2)
  vm.refresh(true)
  await flush()
  assert.equal(vm.failedTotal, 3)
  vm.view = 'documents'
  await flush()
  assert.equal(reads, 4)
  vm.visible = false
  vm.refresh(false)
  await flush()
  assert.equal(reads, 4)
})

test('leaving the task tab ignores pending publication and tears down polling', async t => {
  let reads = 0
  let publish!: (result: unknown) => void
  let published = 0
  const { close } = fixture(t).component(new URL('./WikiGenerationDrawer.vue', import.meta.url), dependencies({
    listWikiGenerationTasks: async () => ++reads === 1
      ? { data: { tasks: [{ knowledge_id: 'doc', status: 'running' }] } }
      : new Promise(resolve => { publish = resolve }),
  }), { kbId: 'kb', visible: true, onPublished: () => { published++ } })
  await flush()
  t.mock.timers.tick(5000)
  close()
  publish({ data: { tasks: [{ knowledge_id: 'doc', status: 'published' }] } })
  await flush()
  t.mock.timers.tick(10000)
  assert.equal(reads, 2)
  assert.equal(published, 0)
})
