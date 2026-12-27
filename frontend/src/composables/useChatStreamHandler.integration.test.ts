import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import vm from 'node:vm'
import ts from 'typescript'
import * as vue from 'vue'
import * as finalContent from '../utils/finalArtifactContent.ts'
import * as history from '../utils/rag-pipeline-history.ts'
import * as timestamps from '../utils/messageTimestamp.ts'
import * as steering from '../utils/steerStreamFork.ts'
import { forkableMessageIds } from '../views/chat/forkPoint.ts'
import { rewindableMessageIds } from '../views/chat/rewindView.ts'
import * as thinkBlocks from '../utils/thinkBlocks.ts'
import * as dataChange from '../utils/assistantDataChange.ts'
import * as hostApproval from '../views/chat/components/hostApproval.ts'
import * as streamChunkBuffer from './chatStream/streamChunkBuffer.ts'
import * as historyRebuilder from './chatStream/historyRebuilder.ts'
import * as eventHandlers from './chatStream/eventHandlers.ts'
import { useProtectedImageRecovery } from './useProtectedImageRecovery.ts'
import { clearProtectedFileFailureCache, hydrateProtectedFileImages } from '../utils/security.ts'
import { setDefaultProtectedFileAccess } from '../utils/protectedFileAccess.ts'
import type { useChatStreamHandler as StreamHandler, ChatStreamChunk } from './useChatStreamHandler.ts'
import type { StreamResponseType } from '../api/chat/streamTypes.ts'

// Load the entire production SSE handler, not a sliced switch branch. Only
// useI18n needs a setup-context stub; every state transition/helper is real.
const source = readFileSync(new URL('./useChatStreamHandler.ts', import.meta.url), 'utf8')
const compiled = ts.transpileModule(source, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
}).outputText
const modules: Record<string, unknown> = {
  vue, 'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
  '@/utils/finalArtifactContent': finalContent,
  '@/utils/rag-pipeline-history': history,
  '@/utils/messageTimestamp': timestamps,
  '@/utils/steerStreamFork': steering,
  '@/utils/thinkBlocks': thinkBlocks,
  '@/utils/assistantDataChange': dataChange,
  '@/views/chat/components/hostApproval': hostApproval,
  './chatStream/streamChunkBuffer.ts': streamChunkBuffer,
  './chatStream/historyRebuilder.ts': historyRebuilder,
  './chatStream/eventHandlers.ts': eventHandlers,
}
const exports: { useChatStreamHandler?: typeof StreamHandler } = {}
vm.runInNewContext(compiled, {
  exports, console,
  require: (id: string) => {
    assert.ok(id in modules, `unexpected import ${id}`)
    return modules[id]
  },
})
const useChatStreamHandler = exports.useChatStreamHandler!

function setup(t: TestContext, mode: 'ordinary' | 'quick-timeline' | 'agent') {
  const effects = vue.effectScope()
  const oldWindow = (globalThis as any).window
  const oldFetch = globalThis.fetch
  ;(globalThis as any).window = { location: { origin: 'http://localhost' }, addEventListener() {} }
  clearProtectedFileFailureCache()
  t.after(() => {
    effects.stop()
    globalThis.fetch = oldFetch
    ;(globalThis as any).window = oldWindow
    setDefaultProtectedFileAccess(null)
    clearProtectedFileFailureCache()
  })
  const source = `local://2/exports/${mode}-${encodeURIComponent(t.name)}.png`
  const attrs: Record<string, string> = { src: source }
  const img = {
    dataset: {} as Record<string, string>, style: { display: '' },
    get src() { return attrs.src }, set src(value: string) { attrs.src = value },
    getAttribute: (key: string) => attrs[key] || '',
    setAttribute: (key: string, value: string) => { attrs[key] = value },
    removeAttribute: (key: string) => { delete attrs[key] },
  }
  const root = { querySelectorAll: () => [img] } as unknown as ParentNode
  const message = vue.reactive<Record<string, any>>({
    id: 'assistant', assistant_message_id: 'assistant', request_id: 'request', role: 'assistant',
    content: '', is_completed: false, isAgentMode: mode !== 'ordinary',
  })
  const messagesList = vue.reactive([message])
  const loading = vue.ref(true), isReplying = vue.ref(true)
  const currentAssistantMessageId = vue.ref('assistant'), fullContent = vue.ref('')
  const replies: string[] = [], turns: unknown[] = [], errors: string[] = []
  const handler = useChatStreamHandler({
    messagesList, loading, isReplying, currentAssistantMessageId, fullContent,
    isAgentStreamSession: () => mode === 'agent', scrollToBottom() {},
    onReplyComplete: content => replies.push(content), onTurnComplete: message => turns.push(message),
    onError: error => errors.push(error),
  })
  const access = () => ({ mode: 'message' as const, sessionId: 'session', messageId: String(message.assistant_message_id) })
  const revealed = vue.ref(Number.MAX_SAFE_INTEGER)
  const ready = vue.computed(() => Boolean(message.is_completed) && !message.persistence_error
    && revealed.value >= message.content.length)
  effects.run(() => useProtectedImageRecovery(() => root, access, () => ready.value))
  let persisted = false
  const requests: Array<{ url: string; headers: unknown }> = []
  globalThis.fetch = async (url, init) => {
    requests.push({ url: String(url), headers: init?.headers })
    // Immediate body decoding makes flushing Vue/microtasks deterministic.
    return {
      ok: persisted, status: persisted ? 200 : 403,
      headers: new Headers(), blob: async () => new Blob(['png'], { type: 'image/png' }),
    } as Response
  }
  const answer = `![host image](${source})`
  const send = (response_type: StreamResponseType, content = '', done = false, data: Record<string, unknown> = {}) => {
    handler.processStreamChunk({ id: 'request', response_type, content, done, data } as ChatStreamChunk)
  }
  return {
    message, messagesList, loading, isReplying, currentAssistantMessageId, replies, turns, errors, img, requests, answer, send, revealed,
    persist: () => { persisted = true },
    render: () => hydrateProtectedFileImages(root, access()),
    flush: async () => {
      await vue.nextTick()
      await vue.nextTick()
      await new Promise(resolve => setImmediate(resolve))
    },
  }
}

test('a continuation created during replay renders each answer chunk before completion', async t => {
  const h = setup(t, 'agent')
  h.send('agent_query')
  h.send('user_message_injected', '', false, { steer_id: 'steer', content: 'Please continue' })
  const continuation = h.messagesList[2]
  assert.equal(continuation.role, 'assistant')

  const rendered: string[] = []
  const stop = vue.watchEffect(() => {
    const text = continuation.agentEventStream[0]?.content
    if (text) rendered.push(text)
  })
  t.after(stop)

  h.send('answer', 'First', false, { event_id: 'answer' })
  await vue.nextTick()
  assert.deepEqual(rendered, ['First'])
  h.send('answer', ' chunk', false, { event_id: 'answer' })
  await vue.nextTick()
  assert.deepEqual(rendered, ['First', 'First chunk'])
  assert.equal(continuation.is_completed, false)
})

for (const mode of ['ordinary', 'quick-timeline'] as const) {
  test(`${mode}: only the persisted quick answer records trailing usage`, t => {
    const h = setup(t, mode)
    h.send('answer', 'ready', false, { event_id: 'answer' })
    h.send('answer', '', true, { event_id: 'answer', done: true })
    assert.equal(h.message.usage, undefined)
    assert.equal(h.turns.length, 0)
    const usage = { prompt_tokens: 17, completion_tokens: 2, total_tokens: 19 }
    h.send('complete', '', true, { final_content: 'ready', usage })
    h.send('complete', '', true, { final_content: 'late', usage: { total_tokens: 99 } })
    assert.equal(h.message.content, 'ready')
    assert.deepEqual(h.message.usage, usage)
    assert.equal(h.turns.length, 1)
  })

  test(`${mode}: a delayed complete cannot attach usage after stop`, t => {
    const h = setup(t, mode)
    h.send('answer', 'partial', false, { event_id: 'answer' })
    h.send('stop', '', true)
    h.send('complete', '', true, { final_content: 'late', usage: { total_tokens: 99 } })
    assert.equal(h.message.content, 'partial')
    assert.equal(h.message.usage, undefined)
    assert.equal(h.turns.length, 0)
  })
}

for (const mode of ['ordinary', 'quick-timeline', 'agent'] as const) {
  test(`${mode}: answer.done → persistence → complete retries the image exactly once`, async t => {
    const h = setup(t, mode)
    h.send('answer', h.answer, false, { event_id: 'answer' })
    await h.render() // Actual streaming render before authorization evidence is saved.
    assert.equal(h.requests.length, 1)
    h.send('answer', '', true, { event_id: 'answer', done: true })
    await h.flush() // Arbitrarily slow checkpoint/artifact collection can run here.
    assert.equal(h.message.is_completed, false)
    assert.equal(h.isReplying.value, true)
    assert.equal(h.currentAssistantMessageId.value, 'assistant')
    assert.equal(h.replies.length, 0)
    assert.equal(h.turns.length, 0)
    assert.equal(h.requests.length, 1, 'answer.done must not trigger the final retry')
    h.persist()
    h.send('complete', '', true, { final_content: h.answer, artifacts: [{ file_name: 'chart.png' }] })
    await h.flush()
    assert.match(h.img.src, /^blob:/)
    assert.equal(h.requests.length, 2, 'completion bypasses the earlier 403 cooldown')
    assert.equal(h.message.content, h.answer)
    assert.equal(h.message.is_completed, true)
    assert.equal(h.isReplying.value, false)
    assert.equal(h.replies.length, 1)
    assert.equal(h.turns.length, 1)
    assert.equal(h.message.artifacts[0].file_name, 'chart.png')
  })

  test(`${mode}: persistence failure preserves the streamed answer and timeline`, async t => {
    const h = setup(t, mode)
    h.send('answer', h.answer, false, { event_id: 'answer' })
    h.send('answer', '', true, { event_id: 'answer', done: true })
    const timeline = JSON.stringify(h.message.agentEventStream)
    h.send('error', 'Failed to save assistant message', true, { stage: 'message_persistence' })
    await h.flush()
    assert.equal(h.message.content, h.answer)
    assert.equal(JSON.stringify(h.message.agentEventStream), timeline)
    assert.equal(h.message.persistence_error, 'Failed to save assistant message')
    assert.equal(h.message.is_completed, true)
    assert.equal(h.isReplying.value, false)
    assert.deepEqual(h.errors, ['Failed to save assistant message'])
    assert.equal(h.turns.length, 0, 'unsaved output must not start follow-up requests')
    assert.equal(h.requests.length, 0, 'a persistence error must not trigger a completion retry')
  })
}

test('a live host approval reaches the composer while the tool is still running', async t => {
  const h = setup(t, 'agent')
  hostApproval.clearComposerApproval()
  h.send('tool_call', '', false, { tool_call_id: 'call-1', tool_name: 'shell_exec', arguments: { command: 'rm a.txt' } })
  h.send('tool_approval_required', 'MCP tool requires human approval', true, {
    pending_id: 'pending-1', kind: 'host_command', tool_call_id: 'call-1',
    host: { reason: 'delete', command: 'rm a.txt', allow_session: true },
  })
  await h.flush()
  assert.equal(hostApproval.pendingComposerApprovals.value[0]?.pending_id, 'pending-1')
  h.send('tool_approval_required', 'MCP tool requires human approval', true, {
    pending_id: 'pending-2', kind: 'host_command', tool_call_id: 'call-2',
    host: { reason: 'delete', command: 'rm b.txt', allow_session: true },
  })
  await h.flush()
  assert.deepEqual(hostApproval.pendingComposerApprovals.value.map((item) => item.pending_id), ['pending-1', 'pending-2'])
  h.send('tool_approval_resolved', '', true, { pending_id: 'pending-1', approved: true, scope: 'once' })
  await h.flush()
  assert.deepEqual(hostApproval.pendingComposerApprovals.value.map((item) => item.pending_id), ['pending-2'])
})

test('a model review stays in the timeline and never reaches the composer', async t => {
  const h = setup(t, 'agent')
  hostApproval.clearComposerApproval()
  h.send('tool_approval_required', '', true, {
    pending_id: 'review-1', kind: 'host_command', tool_call_id: 'call-1',
    host: { reason: 'delete', command: 'rm ~/Desktop/a.txt', reviewer: 'model', allow_session: false },
  })
  await h.flush()
  assert.deepEqual(hostApproval.pendingComposerApprovals.value, [])
})

test('ordinary completion waits for the buffered typewriter before recovering images', async t => {
  const h = setup(t, 'ordinary')
  h.revealed.value = 0
  h.send('answer', h.answer)
  await h.render()
  h.send('answer', '', true)
  h.persist()
  h.send('complete', '', true, { final_content: h.answer })
  await h.flush()
  assert.equal(h.requests.length, 1)
  h.revealed.value = h.answer.length
  await h.flush()
  assert.equal(h.requests.length, 2)
  assert.match(h.img.src, /^blob:/)
})

test('corrected message IDs reauthorize images without requiring completion', async t => {
  const h = setup(t, 'ordinary')
  h.send('answer', h.answer)
  await h.render()
  h.persist()
  h.message.assistant_message_id = 'corrected'
  await h.flush()
  assert.equal(h.requests.length, 2)
  assert.ok(h.requests[1].url.startsWith('/api/v1/sessions/session/messages/corrected/files?'))
  assert.match(h.img.src, /^blob:/)
})

test('completion retries preserve the embed authentication plane', async t => {
  const h = setup(t, 'ordinary')
  setDefaultProtectedFileAccess({ mode: 'embed', channelId: 'channel', token: 'embed-token' })
  h.send('answer', h.answer)
  await h.render()
  h.send('answer', '', true)
  h.persist()
  h.send('complete', '', true, { final_content: h.answer })
  await h.flush()
  assert.equal(h.requests.length, 2)
  assert.ok(h.requests.every(request => request.url.startsWith('/api/v1/embed/channel/files?')))
  assert.deepEqual(h.requests[1].headers, { Authorization: 'Embed embed-token' })
  assert.match(h.img.src, /^blob:/)
})

test('history conversion keeps channel answer references and artifacts in their original positions', async () => {
  const messagesList = vue.reactive<any[]>([])
  const handler = useChatStreamHandler({
    messagesList, loading: vue.ref(false), isReplying: vue.ref(false),
    currentAssistantMessageId: vue.ref(''), fullContent: vue.ref(''),
    isAgentStreamSession: () => false, scrollToBottom() {},
  })
  const artifacts = [{ file_name: 'report.pdf', file_type: '.pdf' }]
  const references = [{ knowledge_id: 'kb-1', chunk_id: 'chunk-1' }]
  await handler.handleMsgList([{ id: 'a1', role: 'assistant', content: '**answer**', is_completed: true, artifacts, knowledge_references: references } as any], false)
  assert.equal(messagesList[0].content, '**answer**')
  assert.deepEqual(messagesList[0].artifacts, artifacts)
  assert.deepEqual(messagesList[0].knowledge_references, references)
})

test('continued quick-answer events stay reactive and callbacks see final artifacts, usage and timeline', async () => {
  const messagesList = vue.reactive<any[]>([])
  const snapshots: string[] = []
  const capture = () => {
    const m = messagesList[0]
    snapshots.push([m.artifacts?.length, m.usage?.total_tokens, m.agentEventStream.at(-1)?.type].join('/'))
  }
  const handler = useChatStreamHandler({
    messagesList, loading: vue.ref(true), isReplying: vue.ref(true),
    currentAssistantMessageId: vue.ref('a'), fullContent: vue.ref(''),
    isAgentStreamSession: () => false, scrollToBottom() {}, preserveIncompleteStreamReactive: true,
    onTurnComplete: capture, onReplyComplete: capture,
  })
  await handler.handleMsgList([{ role: 'assistant', id: 'a', request_id: 'r', is_completed: false }])
  assert.ok(vue.isReactive(messagesList[0].agentEventStream))
  handler.processStreamChunk({ response_type: 'agent_query', id: 'r', assistant_message_id: 'a' } as any)
  handler.processStreamChunk({ response_type: 'complete', id: 'r', data: {
    artifacts: [{ id: 'file' }], usage: { total_tokens: 5 },
  } } as any)
  assert.deepEqual(snapshots, ['1/5/agent_complete', '1/5/agent_complete'])
})

test('network failure settles the current reply and releases cached replay rows', () => {
  const old = { role: 'assistant', id: 'a', request_id: 'r', is_completed: false, content: '' }
  const messagesList = [old]
  const loading = vue.ref(true), isReplying = vue.ref(true)
  const handler = useChatStreamHandler({
    messagesList, loading, isReplying,
    currentAssistantMessageId: vue.ref('a'), fullContent: vue.ref(''),
    isAgentStreamSession: () => true, scrollToBottom() {},
  })
  handler.processStreamChunk({ response_type: 'agent_query', id: 'r', assistant_message_id: 'a' } as any)
  old.content = 'partial'
  handler.finishStreamError()
  assert.equal(old.is_completed, true)
  assert.equal(isReplying.value, false)
  assert.equal(loading.value, false)
  const next = { role: 'assistant', id: 'b', request_id: 'r', is_completed: false, content: '' }
  messagesList.splice(0, 1, next)
  handler.processStreamChunk({ response_type: 'answer', id: 'r', content: 'new' } as any)
  assert.equal(next.content, 'new')
  assert.equal(old.content, 'partial')
})

test('failed and cancelled history never becomes a live turn or a successful completion', async () => {
  for (const run_state of ['failed', 'cancelled']) {
    const messagesList = vue.reactive<any[]>([])
    const handler = useChatStreamHandler({
      messagesList, loading: vue.ref(false), isReplying: vue.ref(false),
      currentAssistantMessageId: vue.ref(''), fullContent: vue.ref(''),
      isAgentStreamSession: () => true, scrollToBottom() {}, preserveIncompleteStreamReactive: true,
    })
    await handler.handleMsgList([{
      id: 'old', role: 'assistant', run_state, is_completed: false, content: 'partial',
      agent_steps: [{ iteration: 1 }],
    }])
    const row = messagesList[0]
    assert.equal(steering.isAssistantTurnComplete(row), true)
    assert.equal(handler.shouldShowGlobalTypingIndicator(messagesList, true), true)
    handler.prepareForNewOutgoingMessage()
    assert.equal(row.run_state, run_state)
    assert.equal(row.is_completed, false)
    assert.equal(row.content, 'partial')
    assert.ok(!row.agentEventStream.some((event: any) => event.type === 'agent_complete'))
  }
})

for (const state of ['failed', 'cancelled']) {
  test('successful turns on both sides of a ' + state + ' reply remain usable live and after reload', async () => {
    const messagesList = vue.reactive<any[]>([])
    const loading = vue.ref(false), isReplying = vue.ref(false), currentAssistantMessageId = vue.ref('')
    const replies: string[] = [], errors: string[] = []
    const handler = useChatStreamHandler({
      messagesList, loading, isReplying, currentAssistantMessageId, fullContent: vue.ref(''),
      isAgentStreamSession: () => true, scrollToBottom() {}, preserveIncompleteStreamReactive: true,
      onTurnComplete: m => replies.push(String(m.id)), onError: e => errors.push(e),
    })
    const begin = (id: string, text: string) => {
      handler.prepareForNewOutgoingMessage()
      isReplying.value = loading.value = true
      handler.processStreamChunk({ response_type: 'agent_query', id, assistant_message_id: id })
      handler.processStreamChunk({ response_type: 'answer', id, content: text, data: { event_id: id } })
    }
    const complete = (id: string) => handler.processStreamChunk({ response_type: 'complete', id, done: true })
    begin('a1', 'first')
    complete('a1')
    begin('a2', 'partial')
    handler.processStreamChunk({ response_type: 'artifacts_pending', id: 'a2', data: { count: 1 } })
    if (state === 'failed') {
      handler.processStreamChunk({ response_type: 'error', id: 'a2', content: 'interrupted', done: true,
        data: { terminal: true, stage: 'agent_execution' } })
    } else {
      handler.processStreamChunk({ response_type: 'stop', id: 'a2', done: true })
    }
    assert.equal(isReplying.value, false)
    assert.equal(loading.value, false)
    assert.equal(currentAssistantMessageId.value, '')
    assert.equal(messagesList[1].artifactsCollecting, false)
    assert.deepEqual(errors, state === 'failed' ? ['interrupted'] : [])
    complete('a2') // A stale complete must not revive or promote the failed run.
    begin('a3', 'last')
    complete('a3')
    assert.deepEqual(replies, ['a1', 'a3'])
    const check = () => {
      assert.deepEqual(messagesList.map(m => m.content), ['first', 'partial', 'last'])
      assert.deepEqual(messagesList.map(m => m.is_completed), [true, false, true])
      assert.equal(messagesList[1].run_state, state)
      assert.deepEqual([...forkableMessageIds(messagesList)], ['a1', 'a3'])
      assert.deepEqual([...rewindableMessageIds(messagesList)], ['a1'])
    }
    check()
    const snapshot = messagesList.map(({ role, id, is_completed, run_state, content }) =>
      ({ role, id, is_completed, run_state, content }))
    messagesList.splice(0)
    await handler.handleMsgList(snapshot)
    check()
  })
}

test('a tool error stays local and quick-answer fallback still receives complete', t => {
  const h = setup(t, 'quick-timeline')
  h.send('tool_call', '', false, { tool_name: 'search', tool_call_id: 'lookup' })
  h.send('error', 'tool failed', true, { tool_name: 'search', tool_call_id: 'lookup' })
  assert.equal(h.isReplying.value, true)
  assert.equal(h.message.agentEventStream[0].success, false)
  h.send('answer', 'partial', false, { event_id: 'answer' })
  h.send('error', 'fallback', true, { stage: 'chat_completion' })
  h.send('complete', '', true)
  assert.equal(h.message.content, 'partial\n\nfallback')
  assert.equal(h.message.is_completed, true)
  assert.equal(h.message.is_fallback, true)
  assert.equal(steering.isInterruptedTurn(h.message), false)
  assert.equal(h.turns.length, 0, 'a fallback answer does not trigger successful follow-ups')
})
