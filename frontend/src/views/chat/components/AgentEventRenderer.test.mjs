import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import test from 'node:test'
import ts from 'typescript'
import { createRenderer, createSSRApp, h, nextTick, onUpdated, ref, shallowRef } from 'vue'
import { compileScript, parse } from 'vue/compiler-sfc'
import { renderToString } from 'vue/server-renderer'
import { useStreamingHeightFloor } from '../../../composables/useStreamingHeightFloor.ts'
import { hasExpandableResults } from './agentStream/toolDisplay.ts'

// Compile both setup and template. Only leaf components and translations are
// stand-ins: the production summary, failure and display-type helpers run here.
const source = readFileSync(new URL('./AgentEventRenderer.vue', import.meta.url), 'utf8')
const { descriptor, errors } = parse(source)
assert.deepEqual(errors, [])
const script = compileScript(descriptor, { id: 'agent-event-renderer', inlineTemplate: true })
const js = ts.transpileModule(script.content, {
  compilerOptions: { target: ts.ScriptTarget.ES2022, module: ts.ModuleKind.CommonJS },
}).outputText
const require = createRequire(import.meta.url)
const t = (key, params = {}) => [key, ...Object.values(params)].join(' ')
const exports = {}
function load(id) {
  if (id === 'vue-i18n') return { useI18n: () => ({ t }) }
  if (id.endsWith('.vue')) {
    const name = id.split('/').at(-1).replace('.vue', '')
    return { __esModule: true, default: props => h('span', { 'data-card': name },
      props.task?.displayName ?? props.content ?? props.kind ?? props.output) }
  }
  if (id.startsWith('@/')) return require(id.replace('@/', '../../../') + '.ts')
  return require(id)
}
new Function('require', 'exports', js)(load, exports)
const Renderer = exports.default
const no = () => false
const tool = (name, data = {}) => ({ type: 'tool_call', tool_call_id: 'call', tool_name: name, tool_data: data })
function rowProps(event, overrides = {}) {
  return {
    event, isSegmentDone: false, canInspectTeam: true, readOnly: false,
    embedAuthProps: {}, interactionCardKind: null,
    isEventExpanded: no, isThinkingActive: no, isLiveThinking: no,
    getThinkingSummary: () => 'short summary', canOpenToolReferences: no,
    hasActionResult: hasExpandableResults, showPageLinkInStep: no, showPageEditInStep: no, isPageReadEvent: no,
    renderMarkdownContent: value => `<em>${value}</em>`, ...overrides,
  }
}
function configureApp(app) {
  app.config.globalProperties.$t = t
  app.component('t-tooltip', { inheritAttrs: false, setup: (_, { slots }) => () => slots.default() })
  return app
}
async function render(event, overrides) {
  return renderToString(configureApp(createSSRApp(Renderer, rowProps(event, overrides))))
}
const expanded = { isEventExpanded: () => true }

test('plan changes and compaction render in place, with details only on expansion', async () => {
  const plan = await render({ type: 'plan_task_change', task: 'Review changes' })
  assert.match(plan, /^<div class="plan-task-change-event"[^>]*>.*agent.taskLabel.*Review changes/s)
  const event = { type: 'context_compacted', event_id: 'c', summary: 'details', tokens_before: 90, tokens_after: 30 }
  const closed = await render(event)
  assert.match(closed, /agent.contextCompactedSummary 90 30/)
  assert.doesNotMatch(closed, /details/)
  assert.match(await render(event, expanded), /action-details.*<em>details<\/em>/s)
})

// Keep the patched host tree available to DOM update listeners.
const node = () => ({ children: [] })
const walk = el => [el, ...el.children.flatMap(walk)]
function createRowHost() {
  return createRenderer({
    createElement: node, createText: node, createComment: node,
    patchProp(el, key, _, value) { el[key] = value },
    setText(el, value) { el.text = value },
    setElementText(el, value) { el.text = value },
    insert(el, parent, anchor) {
      el.parent = parent
      parent.children.splice(anchor ? parent.children.indexOf(anchor) : parent.children.length, 0, el)
    },
    remove(el) { el.parent.children.splice(el.parent.children.indexOf(el), 1) },
    parentNode: el => el.parent,
    nextSibling: el => el.parent.children[el.parent.children.indexOf(el) + 1],
  })
}

test('independent compaction toggles notify the parent after detail markup is patched', async () => {
  const host = createRowHost()
  const root = node()
  const open = ref(false)
  const snapshots = []
  const app = host.createApp(Renderer, rowProps(
    { type: 'context_compacted', event_id: 'c', summary: 'details' },
    {
      isEventExpanded: id => id === 'c' && open.value,
      onToggleEvent(id) {
        assert.equal(id, 'c')
        open.value = !open.value
      },
      onDomUpdated() {
        snapshots.push(walk(root).find(el => el.innerHTML)?.innerHTML)
      },
    },
  ))
  configureApp(app).mount(root)
  try {
    const header = walk(root).find(el => el.class === 'action-header')
    header.onClick()
    await nextTick()
    header.onClick()
    await nextTick()
    assert.deepEqual(snapshots, [undefined, '<em>details</em>', undefined])
  } finally {
    app.unmount()
  }
})

test('a child-only collapse remeasures the streaming floor without an outer resize', async () => {
  const previousWindow = globalThis.window
  const open = ref(true)
  const root = node()
  let parentUpdates = 0
  const app = createRowHost().createApp({
    setup() {
      const el = shallowRef(null)
      const { remeasure } = useStreamingHeightFloor(el, ref(true))
      onUpdated(() => parentUpdates++)
      const props = rowProps({ type: 'context_compacted', event_id: 'c', summary: 'details' }, {
        isEventExpanded: () => open.value,
        onToggleEvent: () => { open.value = !open.value },
        onDomUpdated: remeasure,
      })
      return () => h('section', {
        ref: el,
        style: {},
        getBoundingClientRect: () => ({ top: 0 }),
      }, [h('div', {
        getBoundingClientRect: () => ({ bottom: walk(root).some(n => n.class === 'action-details') ? 600 : 100 }),
      }, [h(Renderer, props)])])
    },
  })
  configureApp(app)
  globalThis.window = { innerHeight: 800 }
  try {
    app.mount(root)
    const style = root.children[0].style
    assert.equal(style.minHeight, '600px')
    walk(root).find(el => el.class === 'action-header').onClick()
    await nextTick()
    assert.equal(parentUpdates, 0)
    assert.equal(style.minHeight, '340px')
  } finally {
    app.unmount()
    if (previousWindow === undefined) delete globalThis.window
    else globalThis.window = previousWindow
  }
})

test('untitled thinking switches between summary and live inline markdown, titled thinking uses details', async () => {
  const event = { type: 'thinking', event_id: 'id', content: 'reasoning' }
  const closed = await render(event)
  assert.match(closed, /action-summary.*short summary/)
  assert.doesNotMatch(closed, /reasoning/)
  const live = await render(event, { ...expanded, isThinkingActive: () => true, isLiveThinking: () => true })
  assert.match(live, /action-pending.*thinking-inline-content markdown-content thinking-live-window.*<em>reasoning<\/em>/s)
  assert.doesNotMatch(live, /action-details|short summary/)
  const titled = { ...event, title: 'Preamble' }
  assert.doesNotMatch(await render(titled), /reasoning/)
  assert.match(await render(titled, expanded), /action-preamble-title.*Preamble.*action-details.*<em>reasoning<\/em>/s)
})

test('thinking tool uses its call id for the badge, summary and expanded thought', async () => {
  const event = tool('thinking', { thought: 'inspect', thought_number: 1, total_thoughts: 2 })
  assert.match(await render(event), /action-badge.*1\/2.*short summary/s)
  const open = await render(event, { isEventExpanded: id => id === 'call' })
  assert.match(open, /<em>inspect<\/em>/)
  assert.doesNotMatch(open, /short summary/)
})

test('child tasks, non-empty progress and resolved interaction kinds reach their own components', async () => {
  assert.match(await render({ type: 'child_task', task: { displayName: 'Review' } }), /CollaborationTasks.*Review/)
  assert.match(await render({ type: 'progress', content: 'working' }), /ProgressUpdates.*working/)
  assert.doesNotMatch(await render({ type: 'progress', content: '' }), /ProgressUpdates/)
  const prompt = { type: 'agent_prompt_required' }
  assert.match(await render(prompt, { interactionCardKind: 'ask_user' }), /AgentInteractionCard.*ask_user/)
  assert.doesNotMatch(await render(prompt), /AgentInteractionCard/)
})

test('search, grep, web and plan summaries retain their counts and hide while pending', async () => {
  for (const [event, summary] of [
    [tool('knowledge_search', { count: 3 }), /foundResults.*3/],
    [tool('grep_chunks', { total_matches: 4 }), /grepSummary.*<strong>4<\/strong>/],
    [tool('web_search', { results: [{}, {}] }), /webSearchFound 2/],
    [tool('todo_write', { steps: [{ status: 'pending' }, { status: 'completed' }] }), /plan.pending 1.*plan.completed 1/s],
  ]) {
    assert.match(await render(event), summary)
    assert.doesNotMatch(await render({ ...event, pending: true }), /summary-fixed/)
  }
})

test('fallback keeps raw output alongside parsed member failure and omits retired browser tools', async () => {
  const event = {
    ...tool('example_tool'), output: 'ordinary-output', success: false,
    error: JSON.stringify({ code: 'worker_busy', dispatch: 'blocked', retryable: false, reason: 'busy', next: 'wait' }),
  }
  const html = await render(event, expanded)
  assert.match(html, /tool-output-wrapper.*ordinary-output.*tool-error-wrapper.*tool-error-code.*worker_busy/s)
  assert.match(html, /blocked.*memberFailure.no.*busy.*wait/s)
  assert.match(await render({ ...event, error: 'plain error' }, expanded), /ordinary-output.*plain error/s)
  assert.doesNotMatch(await render({ ...event, tool_name: 'local_browser' }, expanded), /tool-event|ordinary-output|worker_busy/)
})
