import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import test from 'node:test'
import { fileURLToPath } from 'node:url'
import { runInNewContext } from 'node:vm'
import { compileScript, compileTemplate, parse } from '@vue/compiler-sfc'
import ts from 'typescript'
import { createRenderer, nextTick } from 'vue'

const require = createRequire(import.meta.url)
const filename = fileURLToPath(new URL('./WikiBrowser.vue', import.meta.url))
const { descriptor } = parse(readFileSync(filename, 'utf8'), { filename })
const script = compileScript(descriptor, { id: 'wiki-backlink-browser-test' }).content
  .replace('__expose();', '')
  .replace('return __returned__', '__expose(__returned__); return __returned__')
const compiled = ts.transpileModule(script, {
  compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
}).outputText

function page(slug: string, titles: Record<string, string> = {}) {
  return { id: slug, slug, title: slug, content: '', version: 1, in_links: Object.keys(titles), in_link_titles: titles }
}

async function fixture(graphSource?: 'entities', failOverview = false, beforeFocus?: (slug: string) => Promise<void>, onCanvas?: Set<string>) {
  const calls: { name: string; args: any[] }[] = []
  const errors: unknown[][] = []
  let response: any = page('first')
  let failure: Error | undefined
  const api = {
    getWikiPage: async (...args: any[]) => {
      calls.push({ name: 'getWikiPage', args })
      if (failure) throw failure
      return { data: response }
    },
    updateWikiPage: async (...args: any[]) => {
      calls.push({ name: 'updateWikiPage', args })
      const { in_link_titles, ...updated } = response
      return { data: { ...updated, ...args[2], version: updated.version + 1 } }
    },
    listWikiIssues: async () => [],
    listWikiPages: async () => ({ pages: [], total: 0 }),
    listWikiFolders: async () => ({ folders: [] }),
    getWikiIndex: async () => ({ groups: [] }),
    getWikiStats: async () => ({}),
  }
  const entitySource = {
    getEntityGraph: async (_kb: string, options: { center?: string }) => {
      calls.push({ name: 'getEntityGraph', args: [_kb, options.center] })
      if (failOverview && !options.center) throw new Error('overview unavailable')
      if (options.center && beforeFocus) await beforeFocus(options.center)
      return { nodes: [{ slug: 'exact', title: 'Acme', page_type: 'entity', link_count: 0 }], edges: [],
        meta: { mode: options.center ? 'ego' : 'overview', center: options.center, returned: 1, total: 1, truncated: false } }
    },
    searchGraphEntities: async (kb: string, q: string, limit: number, source?: string) => {
      calls.push({ name: 'searchGraphEntities', args: [kb, q, limit, source] })
      return [{ label: q, value: 'exact' }]
    },
    getEntityGraphDetails: async (_kb: string, key: string) => {
      calls.push({ name: 'getEntityGraphDetails', args: [_kb, key] })
      return { title: key === 'exact' ? 'Acme' : key, document: null, sources: [], attributes: [], relations: [], truncated: false }
    },
  }
  const exports: any = {}
  runInNewContext(compiled, {
    exports, console: { error: (...args: unknown[]) => errors.push(args) },
    setTimeout, clearTimeout, setInterval, clearInterval, AbortController,
    localStorage: { getItem: () => null, setItem() {} },
    require(name: string) {
      if (name === 'vue' || name === 'marked') return require(name)
      if (name === 'vue-router') return { useRouter: () => ({}), useRoute: () => ({ query: {} }) }
      if (name === 'vue-i18n') return { useI18n: () => ({ t: (key: string) => key }) }
      if (name === '@/stores/assistant') return { useAssistantStore: () => ({ visible: false }) }
      if (name === '@/composables/useAssistantPageContext') return { useAssistantPageContext() {} }
      if (name === '@/utils/assistantDataChange') return { useAssistantDataChange() {} }
      if (name === '@/stores/settings') return { useSettingsStore: () => ({}) }
      if (name === '@/api/wiki') return api
      if (name === './entityGraphSource') return entitySource
      if (name === './entityGraphExploration') return require(`${name}.ts`)
      if (name === 'tdesign-vue-next') return { MessagePlugin: { success() {}, error() {} } }
      // DOM sanitization has separate tests; this fixture exercises the actual
      // component's title resolution and Markdown caller before that boundary.
      if (name === '@/utils/security') return { sanitizeMarkdownHTML: (html: string) => html, hydrateProtectedFileImages: async () => {} }
      if (name === './useWikiGraphForce' && onCanvas) {
        const real = require(`${name}.ts`)
        return {
          ...real,
          useWikiGraphForce: (...args: any[]) => ({
            ...real.useWikiGraphForce(...args),
            findGraphNode: (slug: string) => (onCanvas.has(slug) ? { x: 0, y: 0 } : undefined),
          }),
        }
      }
      if (name.startsWith('./wiki') || name.startsWith('./useWiki')) return require(`${name}.ts`)
      if (name === '@/utils/markedLiteralTilde') return require('../../../utils/markedLiteralTilde.ts')
      if (name.endsWith('.vue') || name.startsWith('./components/') || ['vue-virtual-scroller', '@/api/knowledge-base', '@/api/chat'].includes(name)) return { default: {} }
      throw new Error(`Unexpected component dependency: ${name}`)
    },
  })
  exports.default.render = () => null
  const renderer = createRenderer<any, any>({
    createElement: () => ({}), createText: () => ({}), createComment: () => ({}),
    insert() {}, remove() {}, setElementText() {}, setText() {}, patchProp() {},
    parentNode: () => null, nextSibling: () => null,
  })
  const app = renderer.createApp(exports.default, { knowledgeBaseId: 'kb-1', graphSource, view: graphSource ? 'graph' : undefined })
  const vm: any = app.mount({})
  await new Promise(resolve => setImmediate(resolve))
  await nextTick()
  return {
    vm, calls, errors,
    respond(value: any) { response = value; failure = undefined },
    fail() { failure = new Error('page lookup failed') },
    close: () => app.unmount(),
  }
}

test('entity search recovers from an initial overview error by loading the selected ego graph', async () => {
  const f = await fixture('entities', true)
  try {
    assert.equal(f.vm.graphError, true)
    assert.equal(f.vm.graphData, null)
    assert.equal(f.vm.graphControlsVisible, true)
    await f.vm.handleGraphRemoteSearch(' Alpha ')
    await new Promise(resolve => setTimeout(resolve, 220)) // remote search debounce
    assert.deepEqual(f.calls.find(c => c.name === 'searchGraphEntities')?.args, ['kb-1', 'Alpha', 20, undefined])
    const [result] = f.vm.graphSearchEffectiveOptions
    assert.equal(result.label, 'Alpha')
    await f.vm.handleGraphSearchSelect(result.value)
    assert.equal(f.vm.graphData.meta.mode, 'ego')
    assert.equal(f.vm.graphData.meta.center, 'exact')
    assert.equal(f.vm.graphError, false)
    assert.equal(f.vm.graphControlsVisible, true)
  } finally { f.close() }
})

test('a delayed search jump cannot reopen the drawer after a newer selection', async () => {
  let release!: () => void
  const delayed = new Promise<void>(resolve => { release = resolve })
  const f = await fixture('entities', false, async slug => {
    if (slug === 'B') await delayed
  })
  try {
    const first = f.vm.handleGraphSearchSelect('B')
    assert.ok(f.calls.some(call => call.name === 'getEntityGraph' && call.args[1] === 'B'))
    await f.vm.handleGraphSearchSelect('C')
    await nextTick()
    assert.equal(f.vm.entityDetailNode, 'C')
    release()
    await first
    await nextTick()
    assert.equal(f.vm.graphCenter, 'C')
    assert.equal(f.vm.graphData.meta.center, 'C')
    assert.equal(f.vm.graphDrawerVisible, true)
    assert.equal(f.vm.entityDetailNode, 'C')
    assert.equal(f.vm.entityDetails.title, 'C')
    assert.deepEqual(f.calls.filter(c => c.name === 'getEntityGraphDetails').map(c => c.args[1]), ['C'])
  } finally { release(); f.close() }
})

test('selecting a node already on canvas cancels an in-flight search jump', async () => {
  let release!: () => void
  const delayed = new Promise<void>(resolve => { release = resolve })
  const f = await fixture('entities', false, async slug => {
    if (slug === 'B') await delayed
  }, new Set(['C']))
  try {
    const first = f.vm.handleGraphSearchSelect('B')
    assert.ok(f.calls.some(call => call.name === 'getEntityGraph' && call.args[1] === 'B'))
    await f.vm.handleGraphSearchSelect('C')
    await nextTick()
    assert.equal(f.vm.graphSelectedSlug, 'C')
    assert.equal(f.vm.entityDetailNode, 'C')
    assert.equal(f.vm.graphLoading, false)
    release()
    await first
    await nextTick()
    assert.notEqual(f.vm.graphCenter, 'B')
    assert.equal(f.vm.graphSelectedSlug, 'C')
    assert.equal(f.vm.entityDetailNode, 'C')
    assert.equal(f.vm.entityDetails.title, 'C')
    assert.equal(f.vm.graphLoading, false)
    assert.deepEqual(f.calls.filter(c => c.name === 'getEntityGraphDetails').map(c => c.args[1]), ['C'])
  } finally { release(); f.close() }
})

const canvasFile = fileURLToPath(new URL('./WikiGraphCanvas.vue', import.meta.url))
const canvas = parse(readFileSync(canvasFile, 'utf8'), { filename: canvasFile }).descriptor

test('the error overlay sits below both interactive graph controls', () => {
  function zIndex(name: string) {
    const rule = canvas.styles[0].content.match(new RegExp(`\\.${name}\\s*\\{[^}]*z-index:\\s*(\\d+)`))
    assert.ok(rule, name)
    return Number(rule[1])
  }
  const overlay = zIndex('wiki-graph-empty')
  assert.ok(overlay < zIndex('wiki-graph-search-container'))
  assert.ok(overlay < zIndex('wiki-graph-legend'))
  assert.ok(zIndex('wiki-graph-empty.is-loading') > zIndex('wiki-graph-search-container'))
  assert.ok(zIndex('wiki-graph-empty.is-loading') > zIndex('wiki-graph-legend'))
})

test('the canvas keeps search above the error and only offers usable filters', () => {
  const template = compileTemplate({
    id: 'wiki-canvas-test', filename: canvasFile, source: canvas.template!.content,
    compilerOptions: { isTS: true },
  })
  assert.deepEqual(template.errors, [])
  const code = ts.transpileModule(template.code, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText
  // Inspect the real template's top-level VNodes without mounting TDesign.
  const exports: any = {}
  const vue = { ...require('vue'), resolveComponent: (name: string) => name }
  runInNewContext(code, { exports, require: () => vue })
  function classes(overrides: Record<string, unknown> = {}) {
    const root = exports.render({
      $t: (key: string) => key, entityGraph: true, graphControlsVisible: true, graphError: true,
      graphReady: false, entityFilters: {}, entityDocumentOptions: [], entityRelationOptions: [],
      entityRelationColor: () => '', graphUnlinkedSlugs: new Set(), graphFilterTypes: new Set(),
      entityFrontier: { expandable: new Set(), unknown: 0 }, ...overrides,
    }, [])
    return root.children.map((node: any) => node.props?.class).join(' ').split(/\s+/)
  }
  const initial = classes()
  assert.ok(initial.includes('wiki-graph-empty'))
  assert.ok(!initial.includes('is-loading'))
  assert.ok(classes({ graphLoading: true, graphError: false }).includes('is-loading'))
  assert.ok(initial.includes('wiki-graph-search-container'))
  assert.ok(!initial.includes('wiki-graph-legend'))
  for (const state of [
    { entityRelationOptions: ['link'] }, { entityDocumentOptions: [{ value: 'd', label: 'Doc' }] },
    { entityFilters: { relation_type: 'link' } }, { entityFilters: { source_document: 'd' } },
    { graphReady: true }, { graphError: false }, { entityGraph: false },
  ]) assert.ok(classes(state).includes('wiki-graph-legend'), JSON.stringify(state))
  assert.ok(!classes({ graphControlsVisible: false, graphReady: true }).includes('wiki-graph-legend'))
})

test('entity mode opens an overview immediately and uses the shared jump and drawer flow', async () => {
  const f = await fixture('entities')
  try {
    assert.equal(f.vm.graphData.meta.mode, 'overview')
    assert.equal(f.vm.graphSearchEffectiveOptions[0].label, 'Acme')
    await f.vm.handleGraphSearchSelect('exact')
    await nextTick()
    assert.equal(f.vm.graphData.meta.center, 'exact')
    assert.equal(f.vm.entityDetails.title, 'Acme')
    assert.deepEqual(f.calls.map(call => call.name).sort(), [
      'getEntityGraph', 'getEntityGraph', 'getEntityGraph', 'getEntityGraphDetails',
    ])
  } finally { f.close() }
})

test('page navigation consumes all response titles without a separate title request', async () => {
  const f = await fixture()
  try {
    const titles = Object.fromEntries(Array.from({ length: 2507 }, (_, i) => [`concept/${i}-${'a'.repeat(200)}`, `标题 ${i}`]))
    f.respond(page('first', titles))
    await f.vm.selectPage({ id: 'first', slug: 'first' })
    await nextTick()
    for (const [slug, title] of Object.entries(titles)) assert.equal(f.vm.slugDisplayName(slug), title)
    assert.equal(f.calls.length, 1)
    assert.deepEqual(f.calls[0], { name: 'getWikiPage', args: ['kb-1', 'first'] })
    assert.equal(f.errors.length, 0)
  } finally { f.close() }
})

test('navigation, same-page refresh, history and clearing use the matching page map', async () => {
  const f = await fixture()
  try {
    f.respond(page('first', { 'concept/shared': 'First title' }))
    await f.vm.selectPage({ id: 'first', slug: 'first' })
    f.respond(page('second', { 'concept/shared': 'Second title' }))
    await f.vm.navigateToSlug('second')
    assert.equal(f.vm.slugDisplayName('concept/shared'), 'Second title')
    f.respond(page('second', { 'concept/shared': 'Refreshed title' }))
    await f.vm.refreshSelectedPage()
    assert.equal(f.vm.slugDisplayName('concept/shared'), 'Refreshed title')
    f.vm.goBack()
    assert.equal(f.vm.selectedPage.slug, 'first')
    assert.equal(f.vm.slugDisplayName('concept/shared'), 'First title')
    f.vm.selectedPage = null
    assert.equal(f.vm.slugDisplayName('concept/shared'), 'shared')
    assert.equal(f.errors.length, 0)
  } finally { f.close() }
})

test('Markdown caller handles prototype names, missing titles and explicit labels', async () => {
  const f = await fixture()
  try {
    f.respond(page('current'))
    await f.vm.navigateToSlug('current')
    for (const slug of ['constructor', 'toString', '__proto__', 'hasOwnProperty']) {
      const html = f.vm.renderMarkdown(`[[${slug}]]`)
      assert.ok(html.includes(`data-slug="${slug}"`))
      assert.ok(html.includes(`>${require('marked').marked.parseInline(slug)}</a>`))
      assert.match(f.vm.renderMarkdown(`[[${slug}|Explicit label]]`), />Explicit label<\/a>/)
    }
    f.vm.pages = [{ slug: 'concept/loaded', title: 'Loaded title' }]
    assert.match(f.vm.renderMarkdown('[[concept/loaded]] [[concept/missing]]'), />Loaded title<\/a>.*>missing<\/a>/)
    f.respond(page('current', JSON.parse('{"constructor":"构造函数","__proto__":"原型"}')))
    await f.vm.refreshSelectedPage()
    assert.match(f.vm.renderMarkdown('[[constructor]] [[__proto__]]'), />构造函数<\/a>.*>原型<\/a>/)
    assert.equal(f.errors.length, 0)
  } finally { f.close() }
})

test('reader renders relative Markdown document links as formatted text', async () => {
  const f = await fixture()
  try {
    const html = f.vm.renderMarkdown('[**Lark**](../lark.md) [gateway][doc]\n\n[doc]: rdm/gateway.MD?rev=1#setup')
    assert.equal(html, '<p><strong>Lark</strong> gateway</p>\n')

    const ordinary = [
      '[external](https://example.com/guide.md)', '[host](//example.com/guide.md)',
      '[site](/docs/guide.md)', '[fragment](#guide.md)', '[file](manual.pdf)',
      '![diagram](diagram.png)', '`[source](../guide.md)`',
    ].join(' ')
    const { marked } = require('marked')
    assert.equal(f.vm.renderMarkdown(ordinary), marked.parse(ordinary))
    assert.match(marked.parse('[doc](guide.md)'), /href="guide.md"/)
  } finally { f.close() }
})

test('saving page edits retains titles omitted from the mutation response', async () => {
  const f = await fixture()
  try {
    f.respond(page('current', { 'concept/unloaded': 'Unloaded title' }))
    await f.vm.navigateToSlug('current')
    await nextTick()
    f.vm.startEditPage()
    f.vm.editForm.title = 'Edited title'
    await f.vm.savePageEdit()
    assert.equal(f.vm.selectedPage.title, 'Edited title')
    assert.equal(f.vm.slugDisplayName('concept/unloaded'), 'Unloaded title')
    assert.equal(f.errors.length, 0)
  } finally { f.close() }
})

test('failed navigation retains the displayed page and reports the failure', async () => {
  const f = await fixture()
  try {
    f.respond(page('first', { 'concept/shared': 'First title' }))
    await f.vm.navigateToSlug('first')
    f.fail()
    await f.vm.navigateToSlug('second')
    assert.equal(f.vm.selectedPage.slug, 'first')
    assert.equal(f.vm.slugDisplayName('concept/shared'), 'First title')
    assert.equal(f.errors.length, 1)
  } finally { f.close() }
})
