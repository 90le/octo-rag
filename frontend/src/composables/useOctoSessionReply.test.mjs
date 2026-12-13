import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import vm from 'node:vm'
import ts from 'typescript'
import * as vue from 'vue'
import { parse, compileScript } from 'vue/compiler-sfc'

const source = readFileSync(new URL('./useOctoSessionReply.ts', import.meta.url), 'utf8')
const compiled = ts.transpile(source, { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 })

function setup(t, manualResponse, relayResponse) {
  const auth = vue.reactive({ currentUserId: 'operator', effectiveTenantId: 7, currentTenantRole: 'admin', isLoggedIn: true })
  const result = (reply, fallback) => typeof reply === 'function' ? reply() : (reply ?? fallback)
  const api = {}
  const calls = []
  const notifications = []
  const timers = new Set()
  const modules = {
    vue,
    'vue-i18n': { useI18n: () => ({ t: (key, params) => key + JSON.stringify(params ?? {}) }) },
    '@/stores/auth': { useAuthStore: () => auth },
    'tdesign-vue-next/es/message': { MessagePlugin: { success: m => notifications.push(m), warning: m => notifications.push(m), error: m => notifications.push(m) } },
    '@/api/chat/index': {
      sendOctoManualReply: async (...args) => {
        calls.push(args)
        return result(manualResponse, { success: true, data: { message: { id: 'manual' } } })
      },
      relayMessageToOcto: async (...args) => { calls.push(args); return result(relayResponse, { success: true }) },
    },
  }
  vm.runInNewContext(compiled, {
    exports: api, TextEncoder,
    require(name) { assert.ok(name in modules); return modules[name] },
    setTimeout(fn) { timers.add(fn); return fn },
    clearTimeout(fn) { timers.delete(fn) },
  })
  const scope = vue.effectScope()
  t.after(() => scope.stop())
  const state = {
    currentSession: vue.ref({
      id: 'a', tenant_id: 7,
      im_origin: { platform: 'octo', channel_id: 'bot', user_uid: 'sender', can_reply_octo: true },
    }),
    sessionId: vue.ref('a'), canReply: vue.ref(true), messagesList: vue.reactive([]), isReplying: vue.ref(false),
    resolveAssistantMessageId: message => message.assistant_message_id || message.id,
    isAwaitingInput: message => message.run_state === 'awaiting_input',
    scrollToBottom() {},
  }
  const reply = scope.run(() => api.useOctoSessionReply(state))
  const start = async () => {
    state.isReplying.value = true
    state.messagesList.push({ role: 'user', channel: 'web' })
    reply.beginOctoWebTurn(state.messagesList.at(-1))
    await vue.nextTick()
  }
  const finish = async () => {
    state.isReplying.value = false
    await vue.nextTick()
  }
  const runTimers = async () => {
    for (const fn of [...timers]) fn()
    await new Promise(resolve => setImmediate(resolve))
  }
  const pick = (...files) => {
    const target = { files, value: 'selected', click() {} }
    reply.pickFiles(target)
    reply.onOctoManualFilesPicked({ target })
    assert.equal(target.value, '')
  }
  return { ...state, ...reply, auth, calls, notifications, scope, start, finish, timers, runTimers, pick }
}

const answer = () => ({ id: 'bubble', assistant_message_id: 'message', role: 'assistant', is_completed: true })

test('manual replies retain the quote and file limits, and are not relayed twice', async t => {
  const s = setup(t)
  s.octoManualDraft.value = '  draft  '
  const files = [{ name: 'large', size: 21 * 1024 * 1024 }, ...Array.from({ length: 6 }, (_, i) => ({ name: String(i), size: 100 }))]
  s.pick(...files)
  assert.equal(s.octoManualFiles.value.length, 5)
  s.removeOctoManualFile(1)
  await s.handleSendOctoManual()
  assert.deepEqual(s.calls[0].slice(0, 3), ['a', 'draft', true])
  assert.equal(s.calls[0][3].length, 4)
  assert.equal(s.messagesList[0].channel, 'octo_manual')
  await s.handleRelayToOcto(s.messagesList[0])
  assert.equal(s.calls.length, 1)
})

test('auto relay waits for the completed local turn and uses its persisted message ID once', async t => {
  const s = setup(t)
  s.autoRelayToOcto.value = true
  s.messagesList.push(answer())
  await s.start()
  await s.finish()
  assert.equal(s.timers.size, 0)
  await s.start()
  s.messagesList.push(answer())
  assert.equal(s.timers.size, 0)
  await s.finish()
  assert.equal(s.timers.size, 1)
  await s.runTimers()
  assert.deepEqual(s.calls, [['a', 'message', true]])
  assert.equal(s.messagesList.at(-1).channel, 'octo_relayed')
  await s.handleRelayToOcto(s.messagesList.at(-1))
  assert.equal(s.calls.length, 1)
})

for (const [label, invalidate] of [
  ['route change and return', s => { s.sessionId.value = 'b'; s.sessionId.value = 'a' }],
  ['permission removal', s => { s.canReply.value = false }],
  ['component unmount', s => s.scope.stop()],
]) {
  test(label + ' cancels delayed relay and drops local reply data', async t => {
    const s = setup(t)
    s.autoRelayToOcto.value = true
    s.octoManualDraft.value = 'draft'
    await s.start()
    s.messagesList.push(answer())
    await s.finish()
    const stale = [...s.timers][0]
    invalidate(s)
    assert.equal(s.timers.size, 0)
    assert.equal(s.octoManualDraft.value, '')
    assert.equal(s.autoRelayToOcto.value, false)
    s.autoRelayToOcto.value = true
    stale()
    assert.equal(s.calls.length, 0)
  })
}

test('a late manual response cannot mutate a different session or clear its draft', async t => {
  let settle
  const s = setup(t, new Promise(resolve => { settle = resolve }))
  s.octoManualDraft.value = 'first'
  const response = s.handleSendOctoManual()
  s.sessionId.value = 'b'
  s.octoManualDraft.value = 'second'
  settle({ success: true, data: { message: { id: 'late' } } })
  await response
  assert.equal(s.messagesList.length, 0)
  assert.equal(s.octoManualDraft.value, 'second')
  assert.equal(s.notifications.length, 0)
  s.canReply.value = false
  s.messagesList.push(answer())
  await s.handleRelayToOcto(s.messagesList[0])
  await s.handleSendOctoManual()
  assert.equal(s.calls.length, 1)
})

test('a suspended run blocks automatic and explicit relay until its final answer', async t => {
  const s = setup(t)
  s.autoRelayToOcto.value = true
  await s.start()
  s.messagesList.push(answer(), { ...answer(), run_state: 'awaiting_input' })
  await s.finish()
  await s.handleRelayToOcto(s.messagesList.at(-1))
  assert.equal(s.timers.size, 0)
  assert.equal(s.calls.length, 0)
  s.isReplying.value = true
  await vue.nextTick()
  s.messagesList.at(-1).run_state = ''
  await s.finish()
  await s.runTimers()
  assert.deepEqual(s.calls, [['a', 'message', true]])
})

const file = (name, size = 10) => ({ name, size })
const manualSuccess = { success: true, data: { message: { id: 'm', session_id: 'a' } } }
const rejectWith = error => () => Promise.reject(error)

test('successful delivery consumes only the submitted draft and exact file identities', async t => {
  const s = setup(t)
  const original = file('same')
  const replacement = file('same')
  s.octoManualDraft.value = 'first'
  s.pick(original, file('sent'))
  const sent = s.handleSendOctoManual()
  s.octoManualDraft.value = 'second'
  s.removeOctoManualFile(0)
  s.pick(replacement)
  await Promise.all([sent, s.handleSendOctoManual()])
  assert.equal(s.calls.length, 1)
  assert.equal(s.calls[0][1], 'first')
  assert.equal(s.calls[0][3].length, 2)
  assert.equal(s.messagesList[0].content, 'first')
  assert.equal(s.octoManualDraft.value, 'second')
  assert.equal(s.octoManualFiles.value.length, 1)
  assert.equal(vue.toRaw(s.octoManualFiles.value[0]), replacement)

  const again = s.handleSendOctoManual()
  s.octoManualDraft.value = ''
  s.octoManualDraft.value = 'second'
  await again
  assert.equal(s.octoManualDraft.value, 'second')
  assert.equal(s.octoManualFiles.value.length, 0)
})

test('empty files are skipped, the 20 MiB limit is inclusive and a file alone can be sent', async t => {
  const s = setup(t)
  s.octoManualDraft.value = '  '
  s.pick(file('empty', 0), file('oversized', 20 * 1024 * 1024 + 1))
  await s.handleSendOctoManual()
  assert.equal(s.calls.length, 0)
  assert.equal(s.notifications.length, 2)
  s.pick(file('ok', 20 * 1024 * 1024))
  await s.handleSendOctoManual()
  assert.equal(s.calls.length, 1)
  assert.equal(s.calls[0][1], '')
  assert.equal(s.calls[0][3].length, 1)
  assert.equal(s.calls[0][3][0].name, 'ok')
})

test('UTF-8 limit applies after trimming, including emoji, and never clips a draft', async t => {
  const s = setup(t)
  const exact = '回'.repeat(6664) + '🌐🌐'
  s.octoManualDraft.value = exact + 'a'
  s.pick(file('ok'))
  assert.equal(s.draftBytes.value, 20001)
  assert.equal(s.canSendManual.value, false)
  await s.handleSendOctoManual()
  assert.equal(s.calls.length, 0)
  assert.equal(s.octoManualDraft.value, exact + 'a')
  s.octoManualDraft.value = '  ' + exact + '\n'
  assert.equal(s.draftBytes.value, 20000)
  assert.equal(s.canSendManual.value, true)
  await s.handleSendOctoManual()
  assert.equal(s.calls[0][1], exact)
  assert.equal(s.octoManualDraft.value, '')
})

test('the byte counter follows multipart CRLF normalization without changing JSON replies', async t => {
  const s = setup(t)
  const body = 'a'.repeat(19998) + '\nb'
  s.octoManualDraft.value = body
  assert.equal(s.draftBytes.value, 20000)
  s.pick(file('ok'))
  const form = new FormData()
  form.append('content', body)
  const wire = await new Response(form).formData()
  assert.equal(s.draftBytes.value, Buffer.byteLength(wire.get('content')))
  assert.equal(s.draftBytes.value, 20001)
  await s.handleSendOctoManual()
  assert.equal(s.calls.length, 0)
  s.removeOctoManualFile(0)
  await s.handleSendOctoManual()
  assert.equal(s.calls[0][1], body)
})

for (const [label, error, withBody, delivered] of [
  ['first file failed after text', { status: 502, sent_files: [] }, true, 0],
  ['flattened error', { status: 502, sent_files: [{ receipt: 'private' }] }, true, 1],
  ['HTTP envelope', { response: { status: 502, data: { sent_files: [{ receipt: 'private' }] } } }, false, 1],
  ['business rejection', { success: false, sent_files: ['private'] }, true, 1],
]) {
  test('partial delivery requires review before the next send: ' + label, async t => {
    const s = setup(t, error.success === false ? error : rejectWith({ ...error, message: 'private' }))
    s.octoManualDraft.value = withBody ? 'content' : ''
    s.pick(file('first'), file('second'))
    await s.handleSendOctoManual()
    assert.equal(s.messagesList.length, 0)
    assert.equal(s.octoManualDraft.value, '')
    assert.deepEqual(Array.from(s.octoManualFiles.value, f => f.name), ['first', 'second'].slice(delivered))
    assert.match(s.reviewRequired.value, /octoReply\.partial/)
    assert.doesNotMatch(s.reviewRequired.value + s.notifications.join(''), /private/)
    assert.equal(s.canSendManual.value, false)
    await s.handleSendOctoManual()
    assert.equal(s.calls.length, 1)
    s.reviewRequired.value = ''
    assert.equal(s.canSendManual.value, true)
    await s.handleSendOctoManual()
    assert.equal(s.calls[1][1], '')
    assert.equal(s.calls[1][3].length, 2 - delivered)
  })
}

test('partial delivery preserves newer edits and files while excluding receipts from the chat', async t => {
  const s = setup(t, rejectWith({ status: 502, sent_files: [{ receipt: 'private' }] }))
  s.octoManualDraft.value = 'first'
  s.pick(file('first'), file('second'))
  const sent = s.handleSendOctoManual()
  s.octoManualDraft.value = 'next'
  s.pick(file('next'))
  await sent
  assert.equal(s.octoManualDraft.value, 'next')
  assert.deepEqual(Array.from(s.octoManualFiles.value, f => f.name), ['second', 'next'])
  assert.ok(s.reviewRequired.value)
})

test('unknown outcomes keep the draft and block blind retries, definite rejection allows edits', async t => {
  for (const status of [undefined, 408, 502, 400, 413]) {
    const s = setup(t, rejectWith({ status, error: 'private', message: 'private' }))
    s.octoManualDraft.value = 'draft'
    await s.handleSendOctoManual()
    assert.equal(s.octoManualDraft.value, 'draft')
    assert.equal(s.canSendManual.value, status === 400 || status === 413)
    assert.doesNotMatch(s.reviewRequired.value + s.notifications.join(''), /private/)
  }
})

test('manual replies expose only message fields and never reuse transport metadata', async t => {
  const s = setup(t, { success: true, data: { receipt: 'private', message: { id: 'saved', content: 'body', request_id: 'private', credentials: 'private' } } })
  s.octoManualDraft.value = 'body'
  await s.handleSendOctoManual()
  assert.equal(s.messagesList[0].id, 'saved')
  assert.doesNotMatch(JSON.stringify([s.messagesList, s.notifications, s.calls]), /private/)
})

for (const [label, change] of [
  ['sign out', s => { s.auth.isLoggedIn = false }],
  ['switch user', s => { s.auth.currentUserId = 'new' }],
  ['switch tenant', s => { s.auth.effectiveTenantId = 8 }],
  ['role change', s => { s.auth.currentTenantRole = 'viewer' }],
  ['remove access', s => { s.currentSession.value.im_origin.can_reply_octo = false }],
  ['replace bot', s => { s.currentSession.value.im_origin.channel_id = 'other' }],
  ['change recipient', s => { s.currentSession.value.im_origin.user_uid = 'other' }],
  ['change subarea', s => { s.currentSession.value.im_origin.subarea_id = 'other' }],
  ['navigate and return', s => { s.sessionId.value = 'b'; s.sessionId.value = 'a' }],
]) {
  test(label + ' isolates manual replies, file picker and pending relay', async t => {
    const s = setup(t, manualSuccess)
    s.autoRelayToOcto.value = true
    await s.start()
    s.messagesList.push(answer())
    await s.finish()
    assert.equal(s.timers.size, 1)
    s.octoReplyMode.value = 'manual'
    s.octoManualDraft.value = 'draft'
    s.pick(file('attached'))
    const target = { files: [file('late')], click() {} }
    s.pickFiles(target)
    const sent = s.handleSendOctoManual()
    change(s)
    s.onOctoManualFilesPicked({ target })
    await sent
    await s.runTimers()
    assert.equal(s.autoRelayToOcto.value, false)
    assert.equal(s.manualMode.value, false)
    assert.equal(s.octoManualFiles.value.length, 0)
    assert.equal(s.octoManualDraft.value, '')
    assert.equal(s.messagesList.length, 2)
    assert.equal(s.notifications.length, 0)
    assert.equal(s.calls.length, 1)
  })
}

test('missing bridge, non-Octo origin, tenant mismatch or stale session cannot use either send path', async t => {
  const s = setup(t)
  const previous = s.currentSession.value
  s.messagesList.push(answer())
  for (const session of [
    null,
    { ...previous, im_origin: null },
    { ...previous, id: 'b' },
    { ...previous, tenant_id: 8 },
    { ...previous, im_origin: { platform: 'another', can_reply_octo: true } },
  ]) {
    s.currentSession.value = session
    s.octoManualDraft.value = 'draft'
    await s.handleSendOctoManual()
    await s.handleRelayToOcto(s.messagesList[0])
    assert.equal(s.replyOrigin.value, undefined)
    assert.equal(s.calls.length, 0)
  }
})

test('denied operations clear sensitive draft state and hide remote errors', async t => {
  const denied = rejectWith({ status: 403, error: 'private' })
  const s = setup(t, denied, denied)
  s.octoManualDraft.value = 'draft'
  s.pick(file('attachment'))
  await s.handleSendOctoManual()
  assert.equal(s.octoManualDraft.value, '')
  assert.equal(s.octoManualFiles.value.length, 0)
  assert.equal(s.replyOrigin.value, undefined)
  s.messagesList.push(answer())
  await s.handleRelayToOcto(s.messagesList[0])
  assert.equal(s.calls.length, 1)
  s.currentSession.value = { ...s.currentSession.value }
  await s.handleRelayToOcto(s.messagesList[0])
  assert.equal(s.calls.length, 2)
  assert.equal(s.replyOrigin.value, undefined)
  assert.doesNotMatch(s.notifications.join(''), /private/)
})

test('relay distinguishes partial delivery and uncertain outcomes without resending on click', async t => {
  for (const response of [{ success: true, data: { file_errors: ['private'] } }, rejectWith({ status: 502, error: 'private' })]) {
    const s = setup(t, undefined, response)
    s.messagesList.push(answer())
    const message = s.messagesList[0]
    await Promise.all([s.handleRelayToOcto(message), s.handleRelayToOcto(message)])
    await s.handleRelayToOcto(message)
    assert.equal(s.calls.length, 1)
    assert.equal(s.relayState(message), response.success ? 'partial' : 'review')
    assert.doesNotMatch(s.notifications.join(''), /private/)
    s.acknowledgeRelay(message)
    assert.equal(s.relayState(message), response.success ? 'partial' : 'ready')
  }
})

test('only a complete web answer can be relayed, not another platform or an older bubble', async t => {
  const s = setup(t)
  s.autoRelayToOcto.value = true
  await s.start()
  s.messagesList.push(answer(), { ...answer(), channel: 'octo' })
  await s.finish()
  await s.handleRelayToOcto(s.messagesList.at(-1))
  assert.equal(s.timers.size, 0)
  assert.equal(s.calls.length, 0)
  await s.start()
  s.messagesList.push(answer(), { ...answer(), is_completed: false })
  await s.finish()
  assert.equal(s.timers.size, 0)
})

test('disabling auto-relay cancels existing timers even if immediately re-enabled', async t => {
  const s = setup(t)
  s.autoRelayToOcto.value = true
  await s.start()
  s.messagesList.push(answer())
  await s.finish()
  s.autoRelayToOcto.value = false
  s.autoRelayToOcto.value = true
  await s.runTimers()
  assert.equal(s.calls.length, 0)
})

// Exercise the compiled Vue bindings, including the Ctrl+Enter path, without a
// browser or a real chat. Only the TDesign leaf components are left unmounted.
function renderReply(name, props) {
  const filename = name + '.vue'
  const source = readFileSync(new URL('../views/chat/components/' + filename, import.meta.url), 'utf8')
  const { descriptor, errors } = parse(source, { filename })
  assert.deepEqual(errors, [])
  const script = compileScript(descriptor, { id: name, inlineTemplate: true })
  const exports = {}
  const modules = {
    vue: { ...vue, resolveComponent: name => name },
    'vue-i18n': { useI18n: () => ({ t: key => key }) },
    '@/composables/useOctoSessionReply': { MAX_REPLY_FILES: 5, MAX_REPLY_BYTES: 20000 },
  }
  vm.runInNewContext(ts.transpile(script.content, { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 }), {
    exports,
    require(name) { assert.ok(name in modules); return modules[name] },
  })
  const render = exports.default.setup(props, { expose() {} })
  return () => {
    const nodes = []
    const visit = vnode => {
      nodes.push(vnode)
      if (Array.isArray(vnode.children)) vnode.children.forEach(visit)
    }
    visit(render({}, []))
    return nodes
  }
}

test('composer bindings share draft guards across the button and Ctrl+Enter', async t => {
  const s = setup(t, rejectWith({ status: 502 }))
  const render = renderReply('OctoSessionReplyComposer', { reply: s })
  render().find(v => v.children === 'octoReply.manual').props.onClick()
  assert.equal(s.manualMode.value, true)
  const update = value => render().find(v => v.type === 't-textarea').props['onUpdate:modelValue'](value)
  const submit = () => render().find(v => v.props?.theme === 'primary')
  const shortcut = options => render().find(v => v.props?.onKeydown).props.onKeydown({
    key: 'Enter', ctrlKey: true, preventDefault() {}, ...options,
  })
  update('回'.repeat(6667))
  assert.equal(submit().props.disabled, true)
  shortcut()
  update('body')
  assert.equal(submit().props.disabled, false)
  shortcut({ isComposing: true })
  shortcut({ repeat: true })
  assert.equal(s.calls.length, 0)
  shortcut()
  await new Promise(resolve => setImmediate(resolve))
  assert.equal(s.calls.length, 1)
  assert.equal(submit().props.disabled, true)
  shortcut()
  assert.equal(s.calls.length, 1)
  const alert = render().find(v => v.props?.role === 'alert')
  alert.children.find(v => v.type === 't-button').props.onClick()
  assert.equal(submit().props.disabled, false)
  assert.equal(s.calls.length, 1)
})

test('relay component keeps a visible partial-delivery label instead of a resend button', async t => {
  const s = setup(t, undefined, { success: true, data: { file_errors: ['private'] } })
  s.messagesList.push(answer())
  const render = renderReply('OctoSessionRelay', { reply: s, message: s.messagesList[0] })
  await render().find(v => v.type === 'button').props.onClick()
  assert.equal(render().some(v => v.type === 'button'), false)
  assert.ok(render().some(v => v.children === 'octoReply.incomplete'))
})

test('a server-side duplicate blocks repeated relay, including another bubble with the same ID', async t => {
  const s = setup(t, undefined, rejectWith({ status: 409 }))
  s.messagesList.push(answer(), answer())
  await s.handleRelayToOcto(s.messagesList[0])
  await s.handleRelayToOcto(s.messagesList[1])
  assert.equal(s.calls.length, 1)
  assert.equal(s.relayState(s.messagesList[0]), 'relayed')
  assert.equal(s.relayState(s.messagesList[1]), 'relayed')
})

test('mismatched session responses never consume the current draft or expose another session', async t => {
  const s = setup(t, { success: true, data: { message: { session_id: 'b', content: 'private' }, sent_files: [] } })
  s.octoManualDraft.value = 'current'
  s.pick(file('keep'))
  await s.handleSendOctoManual()
  assert.equal(s.octoManualDraft.value, 'current')
  assert.equal(s.octoManualFiles.value.length, 1)
  assert.equal(s.messagesList.length, 0)
  s.messagesList.push({ ...answer(), session_id: 'b' })
  await s.handleRelayToOcto(s.messagesList[0])
  assert.equal(s.calls.length, 1)
})
