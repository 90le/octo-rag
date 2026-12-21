import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import ts from 'typescript'
import { computed, ref } from 'vue'
import { isInterruptedTurn } from '../../utils/steerStreamFork'
import { historyHasMoreAfterAttempt } from '../../utils/historyPagination'
import { matchesTeamSend, teamSessionAllowed } from '../../utils/agentTeam'

// Exercise the page's actual load and route handlers with deferred transports.
const source = readFileSync(new URL('./index.vue', import.meta.url), 'utf8').replaceAll('\r\n', '\n')
function block(from: string, to: string) {
  const start = source.indexOf(from)
  const end = source.indexOf(to, start)
  assert(start >= 0 && end > start, `Missing load boundary: ${from}`)
  return source.slice(start, end)
}
function deferred<T = any>() {
  let resolve!: (value: T) => void
  let reject!: (error: Error) => void
  const promise = new Promise<T>((yes, no) => {
    resolve = yes
    reject = no
  })
  return { promise, resolve, reject }
}
const flush = () => new Promise<void>((resolve) => setImmediate(resolve))

// Compile the shared page code once. Each test supplies independent refs and transports.
const after = block('    onAfterMsgList: async () => {', '    onAgentQuery: ')
  .replace('    onAfterMsgList: ', 'const afterHistory = ')
  .replace(/,\s*$/, ';\n')
const body =
  block('const normalizeRouteParam = ', 'const inheritedChildTabs = ') +
  block('const currentSession = ref', 'const isAutomationSession = ') +
  block('const loadSessionAndHydrate = ', 'const inputFieldRef = ref') +
  block('const hydrateSteerQueue = ', 'const {\n    findLastMessage,') +
  block('watch([() => route.params]', 'const scrollFollow = ') +
  block('const getmsgList = ', 'const dropSteerQueueItem = ') +
  block('const pendingSuggestions = ', 'const recordSuggestionEvent = ') +
  after +
  block('const handleSessionMutation = ', 'const endSessionVisit = ') +
  block('let attachingSteerFollowUp', 'const sendMsg = ') +
  block('const RECOVER_POLL_INTERVAL = ', 'provide(resumeSuspendedRunKey,') +
  block('const sendMsg = ', '    // 将@提及的知识库') +
  'recordSend(value); };\n' +
  block('const endSessionVisit = ', '</script>')
const code =
  ts.transpileModule(body, {
    compilerOptions: { target: ts.ScriptTarget.ES2022 },
  }).outputText +
  `
  return {
    currentSession, chatMode, loadSessionAndHydrate, getmsgList, afterHistory, hydrateSteerQueue,
    handleSessionMutation, sendMsg, clearData, recoverIncompleteMessage, resumeSuspendedRun,
    attachSteerFollowUp, handleStopGeneration, handleStopFailed, loadFollowUpSuggestions,
  };`

function fixture(
  options: {
    session?: (id: string) => Promise<any>
    messages?: (query: any) => Promise<any>
    queue?: (id: string) => Promise<any>
    channel?: (id: string) => Promise<any>
    embedded?: boolean
    stream?: () => Promise<void>
    suggestions?: () => Promise<any>
    poll?: (query: any) => Promise<any>
    readImage?: () => Promise<string>
  } = {},
) {
  let change!: (value: { chatid: string }[]) => Promise<void>
  let beforeMount!: () => void
  let mount!: () => Promise<void>
  let dispose!: () => void
  let leave!: (...args: any[]) => void
  let update!: (...args: any[]) => void
  const timers = new Set<() => void | Promise<void>>()
  const uploads: string[] = []
  const rows: any[] = [],
    hydrated: any[] = [],
    calls: any[] = [],
    streams: any[] = [],
    errors: any[] = [],
    sent: any[] = []
  const context: Record<string, any> = {
    ref,
    computed,
    historyHasMoreAfterAttempt,
    session_id: ref('A'),
    route: { query: {} },
    channelBeforeId: ref(''),
    getChannelArtifactChat: options.channel,
    startBackgroundWork() {},
    props: { embeddedMode: options.embedded ?? false },
    firstQuery: ref(''),
    firstTeam: ref(null),
    chatAuth: { user: { id: 'owner' }, effectiveTenantId: 7 },
    matchesTeamSend, teamSessionAllowed, webSandboxAllowed: ref(true),
    usemenuStore: { changeFirstQuery: () => {
      context.firstQuery.value = ''
      context.firstTeam.value = null
    } },
    t: (key: string) => key,
    MessagePlugin: { warning: (key: string) => errors.push(key) },
    messagesList: rows,
    steerQueue: ref([]),
    getSession:
      options.session ?? (async (id: string) => ({ data: { id, last_request_state: id } })),
    fetchMessageList: async (query: any) => {
      calls.push({ ...query })
      return options.messages ? options.messages(query) : { data: [] }
    },
    listSteerSession: options.queue ?? (async () => ({ items: [] })),
    useSettingsStoreInstance: {
      hydrateSessionInputState: (...args: any[]) => hydrated.push(args),
      restoreDefaultsIfSnapshotted() {},
    },
    cancelSuggestedQuestionsFetch() {},
    fetchSuggestedQuestionsIfNeeded() {},
    clearCitationChunkCache() {},
    console: { error: (...args: any[]) => errors.push(args), warn() {}, log() {} },
    watch: (_value: any, callback: typeof change) => {
      change = callback
    },
    onBeforeMount: (callback: typeof beforeMount) => {
      beforeMount = callback
    },
    onMounted: (callback: typeof mount) => {
      mount = callback
    },
    onUnmounted: (callback: () => void) => {
      dispose = callback
    },
    onBeforeRouteLeave: (callback: typeof leave) => {
      leave = callback
    },
    onBeforeRouteUpdate: (callback: typeof update) => {
      update = callback
    },
    sessionActivity: { detach() {}, update() {} },
    activitySessionId: ref('A'),
    stopStream() {},
    setTimeout: (callback: () => void) => {
      timers.add(callback)
      return callback
    },
    clearTimeout: (callback: () => void) => timers.delete(callback),
    getMessageList: options.poll,
    isPromptCard: (event: any) => event.type === 'tool_approval_required',
    prepareResumedMessage() {},
    prepareForNewOutgoingMessage() {},
    fileToBase64: options.readImage,
    uploadTemporaryAttachment: async (sid: string) => {
      uploads.push(sid)
      return { data: { id: 'uploaded' } }
    },
    referencesDrawer: { close() {} },
    fullContent: ref(''),
    recoverPollTimer: null,
    isImRecovering: ref(false),
    window: { addEventListener() {}, removeEventListener() {} },
    SESSION_MUTATION_EVENT: 'mutation',
    backgroundPoller: { dispose() {} },
    clearComposerApproval() {},
    getMessageSuggestions: options.suggestions,
    resolveAssistantMessageId: (row: any) => row.id,
    isAutomationSession: ref(false),
    isInterruptedTurn,
    scrollTimer: undefined,
    askedMessage: ref({}),
    pendingSuggestionAttribution: null,
    pendingSuggestionKnowledgeBaseIds: [],
    clearReplaySegments() {},
    findLastMessage: (predicate: (row: any) => boolean) => [...rows].reverse().find(predicate),
    isAwaitingInput: (row: any) => row?.run_state === 'awaiting_input',
    persistedAssistantId: (row: any) => row.id,
    previewSteerMessage: (_rows: any[], item: any) => rows.push({ id: item.steer_id }),
    startStream: async (request: any) => {
      streams.push(request)
      await options.stream?.()
    },
    error: ref(null),
    isAttachingImStream: ref(false),
    composerLocked: ref(false),
    recordSend: (value: string) => sent.push(value),
  }
  for (const name of [
    'isFirstEnter',
    'scrollLock',
    'historyLoading',
    'historyLoadingMore',
    'hasMoreHistory',
    'loading',
    'isReplying',
    'userHasScrolledUp',
  ])
    context[name] = ref(name === 'hasMoreHistory')
  context.created_at = ref('')
  context.currentAssistantMessageId = ref('')
  context.limit = ref(20)
  let afterHistory!: () => Promise<void>
  context.handleMsgList = async (batch: any[]) => {
    rows.push(...batch)
    await afterHistory()
  }
  const page = new Function(...Object.keys(context), code)(...Object.values(context))
  afterHistory = page.afterHistory
  // Direct history and send tests start from an already writable web visit.
  page.chatMode.value = 'web'
  return {
    page,
    context,
    rows,
    hydrated,
    calls,
    streams,
    errors,
    sent,
    uploads,
    timerCount: () => timers.size,
    runTimer: () => {
      const timer = timers.values().next().value
      assert.ok(timer)
      timers.delete(timer)
      return timer()
    },
    change: (id: string) => change([{ chatid: id }]),
    mount: () => {
      beforeMount()
      return mount()
    },
    dispose: () => dispose(),
    leave: () => leave({}, {}, () => {}),
    update: () => update({}, {}, () => {}),
  }
}

test('returning to A ignores detail and composer settings from its previous visit', async () => {
  const held = deferred()
  let first = true
  const f = fixture({
    session: async (id) => {
      if (id === 'A' && first) {
        first = false
        return held.promise
      }
      return { data: { id, last_request_state: id + '-current' } }
    },
  })
  const old = f.page.loadSessionAndHydrate('A')
  await f.change('B')
  await f.change('A')
  held.resolve({ data: { id: 'A', last_request_state: 'A-stale' } })
  await old
  assert.equal(f.page.currentSession.value.last_request_state, 'A-current')
  assert.equal(
    f.hydrated.some((args) => args[0] === 'A-stale'),
    false,
  )
})

test('returning to A ignores history and cursor from its previous visit', async () => {
  const held = deferred()
  let first = true
  const f = fixture({
    messages: async (query) => {
      if (query.session_id === 'A' && first) {
        first = false
        return held.promise
      }
      return { data: [{ id: query.session_id + '-current', created_at: 'current' }] }
    },
  })
  const old = f.page.getmsgList({ session_id: 'A' })
  await f.change('B')
  await flush()
  await f.change('A')
  await flush()
  held.resolve({ data: [{ id: 'A-stale', created_at: 'stale' }] })
  await old
  assert.deepEqual(
    f.rows.map((row) => row.id),
    ['A-current'],
  )
  assert.equal(f.context.created_at.value, 'current')
})

test('obsolete route hydration does not start another request for the current chat', async () => {
  const held = deferred()
  let first = true
  const f = fixture({
    session: async (id) => {
      if (id === 'B' && first) {
        first = false
        return held.promise
      }
      return { data: { id } }
    },
  })
  const old = f.change('B')
  await f.change('A')
  await flush()
  const before = f.calls.length
  held.resolve({ data: { id: 'B' } })
  await old
  await flush()
  assert.equal(f.calls.length, before)
})

test('an old history completion cannot release the new visit loading flags', async () => {
  const oldPage = deferred(),
    currentPage = deferred()
  const f = fixture({
    messages: async (query) => (query.session_id === 'A' ? oldPage.promise : currentPage.promise),
  })
  const old = f.page.getmsgList({ session_id: 'A' })
  await f.change('B')
  await flush()
  f.context.historyLoadingMore.value = true
  oldPage.resolve({ data: [] })
  await old
  assert.equal(f.context.historyLoading.value, true)
  assert.equal(f.context.historyLoadingMore.value, true)
  currentPage.resolve({ data: [] })
  await flush()
  assert.equal(f.context.historyLoading.value, false)
})

test('an obsolete failed page leaves the current visit and its pagination state alone', async () => {
  const held = deferred()
  const f = fixture({
    messages: async (query) => (query.session_id === 'A' ? held.promise : { data: [] }),
  })
  const old = f.page.getmsgList({ session_id: 'A' }, true)
  await f.change('B')
  await flush()
  f.context.historyLoading.value = true
  f.context.historyLoadingMore.value = true
  held.reject(new Error('Synthetic old failure'))
  await old
  assert.equal(f.context.historyLoading.value, true)
  assert.equal(f.context.historyLoadingMore.value, true)
  assert.equal(f.errors.length, 0)
})

test('leaving or disposing the page invalidates pending detail and history writes', async () => {
  for (const action of ['leave', 'dispose'] as const) {
    const detail = deferred(),
      history = deferred()
    const f = fixture({ session: () => detail.promise, messages: () => history.promise })
    const pending = [f.page.loadSessionAndHydrate('A'), f.page.getmsgList({ session_id: 'A' })]
    f[action]()
    detail.resolve({ data: { id: 'A', last_request_state: 'late' } })
    history.resolve({ data: [{ id: 'late', created_at: 'late' }] })
    await Promise.all(pending)
    assert.equal(f.page.currentSession.value, null, action)
    assert.deepEqual(f.rows, [], action)
    assert.deepEqual(f.hydrated, [], action)
  }
})

test('a stale queue restore cannot inject messages or resume a stream in another visit', async () => {
  const queue = deferred()
  const f = fixture({ queue: () => queue.promise })
  const old = f.page.getmsgList({ session_id: 'A' })
  // Trigger the real post-history callback with an incomplete assistant.
  f.rows.push({ id: 'A-assistant', role: 'assistant', is_completed: false })
  const after = f.page.afterHistory()
  await f.change('B')
  f.rows.push({ id: 'B-assistant', role: 'assistant', is_completed: false })
  queue.resolve({ items: [{ steer_id: 'old-steer', delivery: 'inject', content: 'old' }] })
  await Promise.all([old, after])
  await flush()
  assert.equal(
    f.rows.some((row) => row.id === 'old-steer'),
    false,
  )
  assert.deepEqual(f.streams, [])
  assert.deepEqual(f.context.steerQueue.value, [])
})

test('current failures preserve the history cursor and a later retry can succeed', async () => {
  let failing = true
  const f = fixture({
    messages: async () => {
      if (failing) throw new Error('Synthetic current failure')
      return { data: [{ id: 'older', created_at: 'older' }] }
    },
  })
  f.rows.push({ id: 'existing' })
  f.context.created_at.value = 'cursor'
  await f.page.getmsgList({ session_id: 'A', created_at: 'cursor' }, true)
  assert.equal(f.context.created_at.value, 'cursor')
  assert.equal(f.context.hasMoreHistory.value, true)
  assert.deepEqual(
    f.rows.map((row) => row.id),
    ['existing'],
  )
  failing = false
  await f.page.getmsgList({ session_id: 'A', created_at: 'cursor' }, true)
  assert.deepEqual(
    f.rows.map((row) => row.id),
    ['existing', 'older'],
  )
})

test('current detail retains a new-chat draft and embedded detail skips global settings', async () => {
  const f = fixture()
  f.context.firstQuery.value = 'draft'
  await f.page.loadSessionAndHydrate('A')
  assert.deepEqual(f.hydrated, [['A', true]])
  const embedded = fixture({ embedded: true })
  await embedded.page.loadSessionAndHydrate('A')
  await embedded.change('B')
  assert.deepEqual(embedded.hydrated, [])
  assert.deepEqual(embedded.calls, [])
})

test('a send waiting for old detail hydration cannot continue in the next visit', async () => {
  const held = deferred()
  let first = true
  const f = fixture({
    session: async (id) => {
      if (id === 'A' && first) {
        first = false
        return held.promise
      }
      return { data: { id } }
    },
  })
  const pending = f.page.sendMsg('A draft')
  await f.change('B')
  held.resolve({ data: { id: 'A' } })
  await pending
  assert.deepEqual(f.sent, [])
  await f.page.sendMsg('B draft')
  assert.deepEqual(f.sent, ['B draft'])
})

test('clearing messages invalidates the earlier history response', async () => {
  const held = deferred()
  const f = fixture({ messages: () => held.promise })
  f.context.historyLoading.value = true
  const old = f.page.getmsgList({ session_id: 'A' })
  f.page.handleSessionMutation({ detail: { sessionId: 'A', messagesCleared: true } })
  held.resolve({ data: [{ id: 'cleared', created_at: 'old' }] })
  await old
  assert.deepEqual(f.rows, [])
  assert.equal(f.context.historyLoading.value, false)
  assert.equal(f.context.hasMoreHistory.value, true)
})

test('late detail failures do not report errors against a later visit', async () => {
  const held = deferred()
  const f = fixture({ session: async (id) => (id === 'A' ? held.promise : { data: { id } }) })
  const old = f.page.loadSessionAndHydrate('A')
  await f.change('B')
  held.reject(new Error('Synthetic obsolete denial'))
  await old
  assert.equal(f.page.currentSession.value.id, 'B')
  assert.deepEqual(f.errors, [])
})

test('an obsolete explicit history request does not consume the current pagination lock', async () => {
  const f = fixture()
  await f.change('B')
  await flush()
  const count = f.calls.length
  await f.page.getmsgList({ session_id: 'A' }, true)
  assert.equal(f.calls.length, count)
  assert.equal(f.context.historyLoadingMore.value, false)
})

test('embedded disposal prevents its pending history from resuming a stream', async () => {
  const held = deferred()
  const f = fixture({ embedded: true, messages: () => held.promise })
  const old = f.page.getmsgList({ session_id: 'A' })
  f.dispose()
  held.resolve({
    data: [{ id: 'embedded-old', created_at: 'old', role: 'assistant', is_completed: false }],
  })
  await old
  assert.deepEqual(f.rows, [])
  assert.deepEqual(f.streams, [])
})

test('current history still restores the queue and resumes its incomplete reply', async () => {
  const f = fixture({
    messages: async () => ({
      data: [
        { id: 'reply-A', role: 'assistant', is_completed: false, channel: 'im', created_at: 'now' },
      ],
    }),
    queue: async () => ({
      items: [{ steer_id: 'queued-A', content: 'current', delivery: 'inject' }],
    }),
  })
  await f.page.getmsgList({ session_id: 'A' })
  assert.equal(f.context.steerQueue.value[0].steer_id, 'queued-A')
  assert.deepEqual(f.streams, [
    { session_id: 'A', query: 'reply-A', method: 'GET', url: '/api/v1/sessions/continue-stream' },
  ])
  assert.equal(f.context.isAttachingImStream.value, false)
})

test('old stream completion does not clear the next visit IM attach flag', async () => {
  const held = deferred()
  const f = fixture({
    stream: () => held.promise,
    messages: async (query) => ({
      data:
        query.session_id === 'A'
          ? [
              {
                id: 'reply-A',
                role: 'assistant',
                is_completed: false,
                channel: 'im',
                created_at: 'old',
              },
            ]
          : [],
    }),
  })
  const old = f.page.getmsgList({ session_id: 'A' })
  await flush()
  assert.equal(f.streams.length, 1)
  await f.change('B')
  await flush()
  f.context.isAttachingImStream.value = true
  held.resolve(undefined)
  await old
  assert.equal(f.context.isAttachingImStream.value, true)
})

test('an embedded view keeps its pending history when the host route changes', async () => {
  const held = deferred()
  const f = fixture({ embedded: true, messages: () => held.promise })
  const pending = f.page.getmsgList({ session_id: 'A' })
  f.update()
  f.leave()
  await f.change('B')
  held.resolve({ data: [{ id: 'embedded-current', created_at: 'now' }] })
  await pending
  assert.deepEqual(
    f.rows.map((row) => row.id),
    ['embedded-current'],
  )
})

test('the first mount and route load cannot start a second history request after A → B → A', async () => {
  for (const start of ['mount', 'change'] as const) {
    const held = deferred()
    let first = true
    const f = fixture({
      session: async (id) => {
        if (first) {
          first = false
          return held.promise
        }
        return { data: { id } }
      },
    })
    const old = start === 'mount' ? f.mount() : f.change('A')
    await f.change('B')
    await f.change('A')
    held.resolve({ data: { id: 'A' } })
    await old
    await flush()
    assert.deepEqual(f.calls.map((query) => query.session_id), ['B', 'A'], start)
  }
})

test('a read-only Octo visit never resumes streams, restores queues or sends web messages', async () => {
  let queues = 0
  const f = fixture({
    session: async (id) => ({ data: { id, im_platform: 'octo' } }),
    channel: async (id) => ({
      success: true,
      data: {
        session: { id },
        messages: [{ id: 'im', role: 'assistant', is_completed: false, channel: 'im' }],
      },
    }),
    queue: async () => {
      queues++
      return { items: [] }
    },
  })
  await f.mount()
  await f.page.sendMsg('forbidden')
  assert.equal(f.page.chatMode.value, 'channel')
  assert.equal(f.context.channelBeforeId.value, 'im')
  assert.deepEqual(f.rows.map((row) => row.id), ['im'])
  assert.equal(queues, 0)
  assert.deepEqual(f.calls, [])
  assert.deepEqual(f.sent, [])
  assert.deepEqual(f.streams, [])
})

test('a parked approval does not resume while loading its history', async () => {
  const f = fixture({
    messages: async () => ({
      data: [
        { id: 'older', role: 'assistant', is_completed: false },
        { id: 'awaiting', role: 'assistant', is_completed: false, run_state: 'awaiting_input' },
      ],
    }),
  })
  await f.mount()
  await flush()
  assert.deepEqual(f.streams, [])
  assert.equal(f.context.isReplying.value, false)
})

test('session title updates cannot change the authoritative sandbox decision or origin', async () => {
  const f = fixture({ session: async id => ({ success: true, data: {
    id, title: 'before', web_sandbox_allowed: false, im_platform: 'octo', can_continue: true,
  } }) })
  await f.page.loadSessionAndHydrate('A')
  f.page.handleSessionMutation({ detail: { sessionId: 'A', patch: {
    title: 'renamed', web_sandbox_allowed: true, im_platform: '', can_continue: false,
  } } })
  assert.equal(f.page.currentSession.value.title, 'renamed')
  assert.equal(f.page.currentSession.value.web_sandbox_allowed, false)
  assert.equal(f.page.currentSession.value.im_platform, 'octo')
  assert.equal(f.page.currentSession.value.can_continue, true)
})

test('old image reads cannot upload to a new visit or release its loading flags', async () => {
  for (const result of ['read', 'failed'] as const) {
    const held = deferred<string>()
    const f = fixture({ readImage: () => held.promise })
    await f.page.loadSessionAndHydrate('A')
    const send = f.page.sendMsg('draft', '', [], [{}])
    await f.change('B')
    f.context.isReplying.value = f.context.loading.value = true
    if (result === 'read') held.resolve('data:image/png;base64,test')
    else held.reject(new Error('Synthetic image read failure'))
    await send
    assert.deepEqual(f.uploads, [])
    assert.deepEqual(f.sent, [])
    assert.equal(f.context.loading.value, true)
    assert.equal(f.context.isReplying.value, true)
  }
})

test('a late IM recovery poll cannot erase a revisited conversation or start a reload', async () => {
  const held = deferred()
  const f = fixture({ poll: () => held.promise })
  f.context.currentAssistantMessageId.value = 'old-im'
  f.page.recoverIncompleteMessage()
  const poll = f.runTimer()
  await f.change('B')
  await f.change('A')
  f.rows.push({ id: 'new' })
  f.context.currentAssistantMessageId.value = 'new'
  f.context.isReplying.value = true
  held.resolve({ data: [{ id: 'old-im', is_completed: true }] })
  await poll
  assert.deepEqual(f.rows.map((row) => row.id), ['new'])
  assert.equal(f.context.currentAssistantMessageId.value, 'new')
  assert.equal(f.context.isReplying.value, true)
  assert.equal(f.calls.length, 2)
})

test('a current IM recovery poll still reloads its finished reply', async () => {
  const f = fixture({
    poll: async () => ({ data: [{ id: 'im', is_completed: true }] }),
    messages: async () => ({ data: [{ id: 'im', is_completed: true }] }),
  })
  f.context.currentAssistantMessageId.value = 'im'
  f.page.recoverIncompleteMessage()
  await f.runTimer()
  await flush()
  assert.deepEqual(f.rows.map((row) => row.id), ['im'])
  assert.equal(f.context.isImRecovering.value, false)
})

test('an approval retry runs only in the visit that answered it', async () => {
  for (const revisit of [false, true]) {
    const f = fixture()
    f.rows.push({
      id: 'assistant', role: 'assistant',
      agentEventStream: [{ type: 'tool_approval_required', pending_id: 'approval' }],
    })
    const approval = f.page.resumeSuspendedRun('approval')
    if (revisit) {
      await f.change('B')
      await f.change('A')
    }
    f.runTimer()
    await approval
    assert.deepEqual(f.streams, revisit ? [] : [{
      session_id: 'A', query: 'assistant', method: 'GET',
      url: '/api/v1/sessions/continue-stream', resume_pending_id: 'approval',
    }])
  }
})

test('an old follow-up poll cannot restart after A → B → A', async () => {
  const held = deferred()
  const f = fixture({ poll: () => held.promise })
  f.context.steerQueue.value = [{ steer_id: 'old', content: 'old' }]
  const followUp = f.page.attachSteerFollowUp('assistant')
  await f.change('B')
  await f.change('A')
  held.resolve({ data: [{ id: 'follow-up', role: 'assistant', is_completed: false }] })
  await followUp
  assert.deepEqual(f.streams, [])
  assert.equal(f.context.currentAssistantMessageId.value, '')
})

test('a pending queue restore cannot revive cleared or closed messages', async () => {
  for (const action of ['clear', 'leave', 'dispose'] as const) {
    const queue = deferred()
    const f = fixture({ queue: () => queue.promise })
    const pending = f.page.afterHistory()
    if (action === 'clear') f.page.handleSessionMutation({ detail: { sessionId: 'A', messagesCleared: true } })
    else f[action]()
    queue.resolve({ items: [{ steer_id: 'stale', content: 'old', delivery: 'inject' }] })
    await pending
    assert.deepEqual(f.rows, [], action)
    assert.deepEqual(f.context.steerQueue.value, [], action)
    assert.deepEqual(f.streams, [], action)
  }
})

test('a pending team draft cannot be hydrated into another chat', async () => {
  const f = fixture()
  f.context.firstQuery.value = 'new chat'
  f.context.firstTeam.value = { sessionId: 'B' }
  await f.page.loadSessionAndHydrate('A')
  assert.deepEqual(f.hydrated, [['A', false]])
  assert.equal(f.context.firstQuery.value, '')
  assert.equal(f.context.firstTeam.value, null)
})

test('a workspace switch during image preparation cancels the team turn before upload', async () => {
  const held = deferred<string>()
  const f = fixture({ readImage: () => held.promise })
  await f.page.loadSessionAndHydrate('A')
  Object.assign(f.context.useSettingsStoreInstance, { selectedAgentId: 'lead', isAgentStreamMode: true })
  const team = { scope: '7:owner', agentId: 'lead', sessionId: 'A', config: { mode: 'required' } }
  const pending = f.page.sendMsg('research', '', [], [{}], [], { team })
  f.context.chatAuth.effectiveTenantId = 8
  held.resolve('image')
  await pending
  assert.deepEqual(f.uploads, [])
  assert.deepEqual(f.sent, [])
  assert.deepEqual(f.errors, ['agentTeam.changed'])
  assert.equal(f.context.isReplying.value, false)
})

test('a team override cannot be posted after historical channel evidence disables Web access', async () => {
  const f = fixture()
  await f.page.loadSessionAndHydrate('A')
  Object.assign(f.context.useSettingsStoreInstance, { selectedAgentId: 'lead', isAgentStreamMode: true })
  f.context.webSandboxAllowed.value = false
  const team = { scope: '7:owner', agentId: 'lead', sessionId: 'A', config: { mode: 'required' } }
  await f.page.sendMsg('team', '', [], [], [], { team })
  assert.deepEqual(f.sent, [])
  assert.deepEqual(f.errors, ['agentTeam.changed'])
  await f.page.sendMsg('ordinary')
  assert.deepEqual(f.sent, ['ordinary'])
})

test('failed stop resumes the original GET, never a newly visited session', async () => {
  for (const stale of [true, false]) {
    const f = fixture()
    f.context.currentAssistantMessageId.value = 'assistant'
    f.rows.push({ role: 'assistant', id: 'assistant', is_completed: false })
    f.page.handleStopGeneration()
    assert.equal(f.rows[0].is_completed, true)
    if (stale) f.leave()
    f.page.handleStopFailed()
    assert.deepEqual(f.streams, stale ? [] : [{
      session_id: 'A', query: 'assistant', method: 'GET', url: '/api/v1/sessions/continue-stream',
    }])
    assert.equal(f.context.isReplying.value, !stale)
    assert.equal(f.rows[0].is_completed, stale)
  }
})

test('suggestion polling is single-flight and releases its timer on unmount', async () => {
  let calls = 0
  const f = fixture({ suggestions: async () => {
    calls++
    return { data: { status: 'generating' } }
  } })
  const row = { id: 'reply' }
  const first = f.page.loadFollowUpSuggestions(row)
  await f.page.loadFollowUpSuggestions(row)
  assert.equal(calls, 1)
  assert.equal(f.timerCount(), 1)
  f.dispose()
  await first
  assert.equal(f.timerCount(), 0)
  assert.equal(calls, 1)
  assert.equal('suggestionSet' in row, false)
})

for (const run_state of ['failed', 'cancelled', 'awaiting_input']) {
  test('history does not attach to ' + run_state + ' or to an earlier unfinished turn', async () => {
    const f = fixture({ messages: async () => ({ data: [
      { id: 'old', role: 'assistant', is_completed: false },
      { id: 'terminal', role: 'assistant', is_completed: run_state === 'awaiting_input', run_state },
      { id: 'queued', role: 'user' },
    ] }) })
    await f.mount()
    await flush()
    assert.deepEqual(f.streams, [])
    assert.equal(f.context.isReplying.value, false)
  })

  test('follow-up polling skips ' + run_state + ' and attaches only to the new legacy run', async () => {
    let polls = 0
    const f = fixture({ poll: async () => ({ data: [
      { id: 'old', role: 'assistant', is_completed: false },
      { id: 'terminal', role: 'assistant', is_completed: false, run_state },
      ...(polls++ ? [{ id: 'new', role: 'assistant', is_completed: false, run_state: '' }] : []),
    ] }) })
    f.context.steerQueue.value = [{ steer_id: 'queued', content: 'next' }]
    const pending = f.page.attachSteerFollowUp('previous')
    await flush()
    assert.equal(f.streams.length, 0)
    f.runTimer()
    await pending
    assert.deepEqual(f.streams, [{
      session_id: 'A', query: 'new', method: 'GET', url: '/api/v1/sessions/continue-stream',
    }])
  })
}
