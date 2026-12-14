import assert from 'node:assert/strict'
import test, { type TestContext } from 'node:test'
import { effectScope, nextTick, ref } from 'vue'
import { useWikiStats } from './useWikiStats.ts'
import type { WikiStats } from '../../api/wiki/index.ts'

const active: WikiStats = {
  is_active: true, pending_tasks: 1, pending_issues: 0, total_pages: 1,
  total_links: 0, orphan_count: 0, recent_updates: [], pages_by_type: {},
}
const idle = { ...active, is_active: false, pending_tasks: 0 }

function setup(t: TestContext) {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const id = ref('a')
  const viewer = ref('first')
  const calls: Array<{
    id: string
    signal: AbortSignal
    resolve: (result: WikiStats) => void
    reject: (error: Error) => void
  }> = []
  const scope = effectScope()
  t.after(() => scope.stop())
  const controller = scope.run(() => useWikiStats(
    () => id.value,
    (id, signal) => new Promise<WikiStats>((resolve, reject) => calls.push({ id, signal, resolve, reject })),
    () => viewer.value,
  ))!
  return { id, viewer, calls, scope, ...controller }
}

test('same KB with another viewer drops late events and stops polling on access loss', async t => {
  const { calls, viewer, stats, scheduleWikiStatusProbes } = setup(t)
  viewer.value = 'second'
  viewer.value = 'first'
  assert.equal(calls.length, 3)
  calls[2].resolve(active)
  calls[1].resolve(idle)
  calls[0].resolve(idle)
  await nextTick()
  assert.equal(stats.value, active)
  t.mock.timers.tick(5000)
  scheduleWikiStatusProbes()
  calls[3].reject(Object.assign(new Error('denied'), { status: 403 }))
  await nextTick()
  assert.equal(stats.value, null)
  t.mock.timers.tick(20000)
  assert.equal(calls.length, 4)
})

test('one poll source, no overlapping requests, idle stops the timer', async t => {
  const { calls, stats } = setup(t)
  assert.equal(calls.length, 1)
  calls[0].resolve(active)
  await nextTick()
  t.mock.timers.tick(5000)
  assert.equal(calls.length, 2)
  t.mock.timers.tick(15000)
  assert.equal(calls.length, 2)
  calls[1].reject(new Error('temporary'))
  await nextTick()
  assert.equal(stats.value, active)
  t.mock.timers.tick(5000)
  assert.equal(calls.length, 3)
  calls[2].resolve(idle)
  await nextTick()
  t.mock.timers.tick(20000)
  assert.equal(stats.value, idle)
  assert.equal(calls.length, 3)
})

test('switching A to B to A ignores late responses and drops scheduled probes on disposal', async t => {
  const { id, calls, stats, scope, scheduleWikiStatusProbes, fetchWikiStatusOnce } = setup(t)
  scheduleWikiStatusProbes()
  id.value = 'b'
  await nextTick()
  assert.equal(calls[0].signal.aborted, true)
  id.value = 'a'
  await nextTick()
  assert.deepEqual(calls.map(call => call.id), ['a', 'b', 'a'])
  calls[2].resolve(idle)
  calls[1].resolve(active)
  calls[0].resolve(active)
  await nextTick()
  assert.equal(stats.value, idle)
  t.mock.timers.tick(15000)
  assert.equal(calls.length, 3)
  scheduleWikiStatusProbes()
  fetchWikiStatusOnce()
  scope.stop()
  assert.equal(calls[3].signal.aborted, true)
  calls[3].resolve(active)
  await nextTick()
  t.mock.timers.tick(15000)
  assert.equal(calls.length, 4)
  assert.equal(stats.value, idle)
})

test('retry refreshes coalesce and a queued task replaces delayed upload probes', async t => {
  const { calls, id, stats, fetchWikiStatusOnce, scheduleWikiStatusProbes } = setup(t)
  fetchWikiStatusOnce()
  fetchWikiStatusOnce()
  assert.equal(calls.length, 1)
  calls[0].resolve(idle)
  await nextTick()
  assert.equal(calls.length, 2)
  calls[1].resolve(idle)
  await nextTick()
  scheduleWikiStatusProbes()
  t.mock.timers.tick(500)
  calls[2].resolve({ ...idle, pending_tasks: 2 })
  await nextTick()
  t.mock.timers.tick(4999)
  assert.equal(calls.length, 3)
  t.mock.timers.tick(1)
  assert.equal(calls.length, 4)
  calls[3].resolve(active)
  await nextTick()
  id.value = ''
  await nextTick()
  assert.equal(stats.value, null)
  t.mock.timers.tick(20000)
  assert.equal(calls.length, 4)
})
