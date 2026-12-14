import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import vm from 'node:vm'
import ts from 'typescript'
import * as vue from 'vue'
import type { CollaborationStatus } from '../api/chat/streamTypes.ts'
import * as activity from '../utils/teamActivity.ts'
import type { TeamActivityScope, useTeamActivity } from './useTeamActivity.ts'

type Request = {
  url: string
  data?: Record<string, unknown>
  signal: AbortSignal
  reply: (snapshot: CollaborationStatus) => void
  fail: (status?: number) => void
}

function load(file: string, modules: Record<string, unknown>) {
  const js = ts.transpileModule(readFileSync(new URL(file, import.meta.url), 'utf8'), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText
  const exports: Record<string, unknown> = {}
  vm.runInNewContext(js, { exports, setTimeout, clearTimeout, AbortController,
    require: (name: string) => {
      assert.ok(name in modules, 'unexpected dependency ' + name)
      return modules[name]
    },
  })
  return exports
}

function snapshot(revision = 1, state = 'running', version = 0): CollaborationStatus {
  return { group_id: 'group', revision, status: 'active', tasks: [{
    id: 'task', name: 'factcheck', agent_id: 'agent', run_id: 'run', session_id: 'child', status: state,
    control_version: version, actions: state === 'paused' ? ['resume', 'takeover'] : ['pause', 'takeover'],
    usage: { prompt_tokens: 2, completion_tokens: 3, total_tokens: 5 },
  }] }
}

function setup() {
  const requests: Request[] = []
  const send = (url: string, { signal }: { signal: AbortSignal }, data?: Request['data']) =>
    new Promise((resolve, reject) => requests.push({ url, data, signal,
      reply: (status) => resolve({ success: true, data: status }),
      fail: (status) => reject({ status, message: 'do not echo server text' }),
    }))
  const api = load('../api/chat/collaborationControl.ts', {
    '@/utils/teamActivity': activity,
    '@/utils/request': {
      get: send,
      post: (url: string, data: Request['data'], opts: { signal: AbortSignal }) => send(url, opts, data),
    },
  })
  let unmount = () => {}
  const module = load('./useTeamActivity.ts', {
    vue: { ...vue, onUnmounted: (callback: () => void) => { unmount = callback } },
    '@/api/chat/collaborationControl': api, '@/utils/teamActivity': activity,
  })
  const use = module.useTeamActivity as typeof useTeamActivity
  const scope = vue.reactive<TeamActivityScope>({
    admin: true, expanded: false, parentDone: false, sessionId: 'main', snapshot: snapshot(),
  })
  const effects = vue.effectScope()
  const panel = effects.run(() => use(scope, next => { scope.snapshot = next }))!
  return { scope, requests, panel, close() { unmount(); effects.stop() } }
}

const flush = () => new Promise<void>(resolve => setImmediate(resolve))

test('opening fetches one authorized snapshot and a double click only submits one versioned operation', async t => {
  const { scope, requests, panel, close } = setup()
  t.after(close)
  assert.equal(requests.length, 0)
  scope.expanded = true
  await flush()
  assert.equal(requests[0].url, '/api/v1/sessions/main/collaboration/group')
  assert.equal(panel.actionsFor('task').length, 0)
  requests[0].reply(snapshot())
  await flush()
  assert.equal(panel.details.value.get('task')?.usage?.total_tokens, 5)
  const pause = panel.perform('task', 'pause')
  await panel.perform('task', 'pause')
  assert.equal(requests.length, 2)
  assert.equal(requests[1].url, '/api/v1/sessions/main/collaboration/group/tasks/task/control')
  assert.deepEqual(requests[1].data, { action: 'pause', run_id: 'run', control_version: 0 })
  requests[1].reply(snapshot(2, 'paused', 1))
  await pause
  await flush()
  assert.equal(scope.snapshot.tasks[0].status, 'paused')
  assert.equal('usage' in scope.snapshot.tasks[0], false)
  assert.deepEqual(panel.actionsFor('task'), ['resume', 'takeover'])
  scope.admin = false
  assert.equal(panel.details.value.get('task')?.usage, undefined)
  scope.admin = true
  assert.equal(panel.details.value.size, 0, 'role changes drop the old private snapshot even if restored')
  scope.parentDone = true
  assert.equal(panel.actionsFor('task').length, 0)
})

test('a stale takeover refreshes on 409, clears the draft and never repeats the write', async t => {
  const { scope, requests, panel, close } = setup()
  t.after(close)
  scope.expanded = true
  await flush()
  requests[0].reply(snapshot())
  await flush()
  panel.startDraft('task')
  panel.draft.value = '  已核对  '
  assert.equal(panel.canSubmit.value, true)
  const write = panel.perform('task', 'takeover')
  assert.equal(requests[1].data?.content, '已核对')
  requests[1].fail(409)
  await flush()
  assert.equal(requests.length, 3)
  assert.equal(requests[2].data, undefined)
  requests[2].reply(snapshot(4, 'paused', 1))
  await write
  assert.equal(panel.draft.value, '')
  assert.equal(panel.notice.value, 'stale')
  assert.equal(scope.snapshot.revision, 4)
  assert.equal(requests.filter(r => r.data).length, 1)
})

test('a lost response blocks repeated controls until refresh and permission loss drops details', async t => {
  const { scope, requests, panel, close } = setup()
  t.after(close)
  scope.expanded = true
  await flush()
  requests[0].reply(snapshot())
  await flush()
  const write = panel.perform('task', 'pause')
  requests[1].fail()
  await write
  await panel.perform('task', 'pause')
  assert.equal(requests.length, 2)
  assert.equal(panel.notice.value, 'controlError')
  const refresh = panel.refresh()
  requests[2].fail(403)
  await refresh
  assert.equal(panel.notice.value, 'denied')
  assert.equal(panel.details.value.size, 0)
})

test('denied graph stays hidden across collapse, failed retries and stale or partial reads', async t => {
  const { scope, requests, panel, close } = setup()
  t.after(close)
  scope.expanded = true
  await flush()
  requests[0].reply(snapshot())
  await flush()
  panel.startDraft('task')
  panel.draft.value = 'draft'
  const refresh = panel.refresh()
  requests[1].fail(403)
  await refresh
  assert.equal(panel.draft.value, '')
  scope.expanded = false
  await flush()
  assert.equal(panel.notice.value, 'denied')
  scope.snapshot = snapshot(2)
  scope.expanded = true
  await flush()
  assert.equal(panel.notice.value, 'denied')
  requests[2].fail(500)
  await flush()
  for (const stale of [snapshot(), { ...snapshot(2), tasks: [] }]) {
    const retry = panel.refresh()
    assert.equal(panel.notice.value, 'denied')
    requests.at(-1)!.reply(stale)
    await retry
    assert.equal(panel.notice.value, 'denied')
    assert.equal(panel.details.value.size, 0)
  }
  const retry = panel.refresh()
  requests.at(-1)!.reply(snapshot(2))
  await retry
  assert.equal(panel.notice.value, '')
  assert.equal(panel.details.value.size, 1)
})

test('a delayed response cannot undo a newer SSE control or repopulate a closed panel', async t => {
  const { scope, requests, panel, close } = setup()
  t.after(close)
  scope.expanded = true
  await flush()
  scope.snapshot = snapshot(3, 'paused', 1)
  requests[0].reply(snapshot())
  await flush()
  assert.equal(scope.snapshot.revision, 3)
  assert.equal(panel.actionsFor('task').length, 0)
  const refresh = panel.refresh()
  scope.expanded = false
  await flush()
  assert.ok(requests[1].signal.aborted)
  requests[1].reply(snapshot(5))
  await refresh
  assert.equal(scope.snapshot.revision, 3)
  assert.equal(panel.details.value.size, 0)
})
