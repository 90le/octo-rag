import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import * as vue from 'vue'
import { createI18n } from 'vue-i18n'
import { compileScript, parse } from 'vue/compiler-sfc'
import { renderToString } from 'vue/server-renderer'
import { DOMParser, type Node, type Element } from '@xmldom/xmldom'
import { Alert, Checkbox, Input, Select, Option, Tag } from 'tdesign-vue-next'
import { fixture } from '../../test-utils/vueFixture'
import zhCN from '../../i18n/locales/zh-CN/settings.ts'
import zhTW from '../../i18n/locales/zh-TW/settings.ts'
import enUS from '../../i18n/locales/en-US/settings.ts'
import * as policy from './workspacePolicy.ts'
import {
  changes, policyURL, toDraft, samePolicyScope, policyFailure,
  byteLimits, defaultUnitForLimit, formatBytesHuman, bytesStringToUnitInput, unitInputToBytesString,
  formatBytesPair,
} from './workspacePolicy.ts'

test('legacy empty settings do not enable persistence or alter omitted fields', () => {
  const legacy = toDraft({})
  assert.equal(legacy.enabled, '')
  assert.deepEqual(changes(legacy, legacy), {})
  const current = toDraft({ enabled: true, im: false, session_bytes: 100 })
  assert.deepEqual(changes(current, { ...current, im: '', session_bytes: '0' }), { im: null, session_bytes: 0 })
  assert.deepEqual(changes(current, { ...current, enabled: 'false' }), { enabled: false })
  assert.deepEqual(changes(current, { ...current, session_bytes: '' }), { session_bytes: null })
})

test('reject invalid or lossy limits before calling the server', () => {
  const blank = toDraft({})
  for (const value of ['-1', '1e3', '0.5', 'Infinity', '9007199254740992', ' ']) {
    assert.equal(changes(blank, { ...blank, file_bytes: value }), null)
  }
  assert.equal(changes(blank, { ...blank, idle_days: '36501' }), null)
  assert.equal(changes(blank, { ...blank, versions: '1000001' }), null)
  assert.equal(changes(blank, { ...blank, enabled: 'unknown' }), null)
})

test('workspace and named policies use separate admin paths', () => {
  assert.equal(policyURL(), '/api/v1/sandbox-configs/workspace-policy/persistence')
  assert.equal(policyURL('a/b'), '/api/v1/sandbox-configs/a%2Fb/persistence-policy')
})

test('a stale tab or retried request cannot substitute another scope at the same revision', () => {
  const read = { tenant: '7', actor: 'alice', config: 'cfg' }
  assert.ok(samePolicyScope(read, { ...read }))
  for (const other of [{ tenant: '8' }, { actor: 'bob' }, { config: '' }]) {
    assert.equal(samePolicyScope(read, { ...read, ...other }), false)
  }
  assert.equal(samePolicyScope(undefined, read), false)
})

test('authentication loss hides the form, conflicts and unknown results require refresh', () => {
  for (const status of [401, 403]) assert.deepEqual(policyFailure({ $httpStatus: status }), { hide: true, message: 'failed' })
  assert.deepEqual(policyFailure({ status: 409 }), { hide: false, message: 'conflict' })
  assert.deepEqual(policyFailure(null), { hide: false, message: 'failed' })
})

const MiB = 1024 ** 2
const GiB = 1024 ** 3

test('different byte limits are distinguishable even when their human labels round to the same value', () => {
  assert.deepEqual(formatBytesPair(MiB, MiB + 1), ['1048576 B', '1048577 B'])
  assert.deepEqual(formatBytesPair(MiB, 2 * MiB), ['1 MiB', '2 MiB'])
  assert.deepEqual(formatBytesPair(MiB, MiB), ['1 MiB', '1 MiB'])
})

test('TDesign renders the runtime alert title and both channel descriptions from the drawer', async () => {
  const drawer = readFileSync(new URL('../SandboxConfigEditorDrawer.vue', import.meta.url), 'utf8')
  const alert = drawer.match(/<t-alert\b[^>]*\bruntime-scope\b[^>]*>[\s\S]*?<\/t-alert>/)?.[0]
  assert.ok(alert)
  const labels = zhCN.settings.sandbox
  const app = vue.createSSRApp({ render: vue.compile(alert) })
  app.component('t-alert', Alert)
  app.use(createI18n({ legacy: false, locale: 'zh-CN', messages: { 'zh-CN': zhCN } }))
  const html = await renderToString(app)
  for (const text of [labels.runtimeScope, labels.webRuntime, labels.imRuntime]) {
    assert.ok(html.includes(text), `Missing runtime text: ${text}`)
  }
})

test('the mounted editor names each native TDesign input, including units, after locale changes', async t => {
  const doc = new DOMParser().parseFromString('<root/>', 'text/xml')
  // Only the popup layout and browser events are inert. Vue mounts the real input/select trees.
  const browser = {
    requestAnimationFrame: () => 0, cancelAnimationFrame() {},
    document: { removeEventListener() {}, detachEvent() {} },
  }
  for (const [key, value] of Object.entries(browser)) {
    const original = Object.getOwnPropertyDescriptor(globalThis, key)
    Object.defineProperty(globalThis, key, { value, configurable: true })
    t.after(() => {
      if (original) Object.defineProperty(globalThis, key, original)
      else Reflect.deleteProperty(globalThis, key)
    })
  }
  const renderer = vue.createRenderer<Node, Element>({
    createElement: tag => Object.assign(doc.createElement(tag), {
      style: {}, addEventListener() {}, removeEventListener() {},
    }),
    createText: text => doc.createTextNode(text),
    createComment: text => doc.createComment(text),
    insert: (node, parent, anchor) => { parent.insertBefore(node, anchor ?? null) },
    remove: node => { node.parentNode?.removeChild(node) },
    parentNode: node => node.parentNode as Element | null,
    nextSibling: node => node.nextSibling,
    setText(node, text) { node.nodeValue = text },
    setElementText(el, text) { el.textContent = text },
    patchProp(el, key, _, value) {
      if (typeof value === 'string') el.setAttribute(key, value)
    },
  })
  const { descriptor } = parse(readFileSync(new URL('./WorkspacePolicyEditor.vue', import.meta.url), 'utf8'))
  const script = compileScript(descriptor, { id: 'policy', inlineTemplate: true }).content
  const locale = vue.ref('en')
  const translate = (key: string) => locale.value + ':' + key.split('.').pop()
  const channel = {
    limits: Object.fromEntries(policy.limits.map(key => [key, 100])),
    sources: Object.fromEntries(policy.limits.map(key => [key, 'default'])),
  }
  const data = { scope: { tenant: '1', actor: 'demo', config: '' }, defaults: {}, preview: { web: channel, im: channel } }
  const editor = fixture(t).evaluate(script, {
    vue, './workspacePolicy': policy, 'vue-i18n': { useI18n: () => ({ t: translate }) },
    '@/stores/auth': { useAuthStore: () => ({ effectiveTenantId: 1, currentUserId: 'demo', hasRole: () => true }) },
    '@/utils/request': { get: async () => ({ data }) }, 'tdesign-vue-next': {},
  }).default
  const app = renderer.createApp(editor)
  let open!: () => Promise<void>
  app.component('t-button', attrs => { open ??= attrs.onClick; return null })
  app.component('t-dialog', (attrs, { slots }) => attrs.visible && slots.default?.())
  app.component('t-tag', Tag).component('t-input', Input).component('t-select', Select).component('t-option', Option)
  app.component('t-checkbox', Checkbox).component('t-alert', Alert)
  app.mount(doc.documentElement!)
  try {
    await open()
    for (const language of ['en', 'zh']) {
      locale.value = language
      await vue.nextTick()
      const controls = new Set([...policy.flags, ...policy.limits, ...byteLimits.map(k => k + '_unit'), 'reason'])
      const inputs = Array.from(doc.getElementsByTagName('input'))
      assert.equal(inputs.length, controls.size)
      for (const input of inputs) {
        let wrapper = input.parentNode as Element
        while (wrapper && !wrapper.hasAttribute('data-setting')) wrapper = wrapper.parentNode as Element
        const key = wrapper.getAttribute('data-setting')!
        assert.ok(controls.delete(key), key)
        assert.notEqual(input.getAttribute('type'), 'hidden')
        const expected = key.endsWith('_unit') ? translate(key.slice(0, -5)) + ' ' + translate('unit') : translate(key)
        assert.equal(input.getAttribute('aria-label'), expected, key)
      }
    }
  } finally {
    app.unmount()
  }
})

test('display prefers exact binary multiples before rounding non-multiples', () => {
  for (const [bytes, label] of [
    [0, '0 B'], [100, '100 B'], [1024, '1 KiB'], [3 * MiB, '3 MiB'], [2 * GiB, '2 GiB'],
    [GiB + MiB, '1025 MiB'], [MiB + 1024, '1025 KiB'], [1536, '1.5 KiB'],
    [MiB + 1, '1 MiB'], [MiB + 123456, '1.12 MiB'], [Math.floor(5 * GiB / 3), '1.67 GiB'],
    [GiB + GiB / 2 + 1, '1.5 GiB'],
  ] as const) assert.equal(formatBytesHuman(bytes), label)
})

test('WorkspacePolicyEditor removes static hardcoded IM cap notice and sandbox tmpfs labels agree across locales', () => {
  const editorSource = readFileSync(new URL('./WorkspacePolicyEditor.vue', import.meta.url), 'utf8')
  assert.doesNotMatch(editorSource, /hard-caps|hardCaps|IM_WORKSPACE_HARD_CAPS/)
  const drawerSource = readFileSync(new URL('../SandboxConfigEditorDrawer.vue', import.meta.url), 'utf8')
  assert.match(drawerSource, /v-model="docker\.workspace_tmpfs_mb"/)
  for (const { settings } of [zhCN, zhTW, enUS]) {
    const { imRuntime, dockerWorkspaceTmpfs, dockerWorkspaceTmpfsHelp } = settings.sandbox
    assert.match(imRuntime, /600.*120/)
    assert.equal(typeof dockerWorkspaceTmpfs, 'string')
    assert.ok(dockerWorkspaceTmpfs.trim().length > 0)
    assert.equal(typeof dockerWorkspaceTmpfsHelp, 'string')
    assert.ok(dockerWorkspaceTmpfsHelp.includes('512') && dockerWorkspaceTmpfsHelp.includes('256') && dockerWorkspaceTmpfsHelp.includes('2048'))
  }
})

test('editing uses default units for unset and zero quotas and exact units for saved values', () => {
  for (const key of byteLimits) {
    const unit = key === 'file_bytes' ? 'MiB' : 'GiB'
    assert.equal(defaultUnitForLimit(key), unit)
    for (const amount of ['', '0']) assert.deepEqual(bytesStringToUnitInput(amount, key), { amount, unit })
    for (const raw of ['100', '1024', String(MiB + 1), String(Number.MAX_SAFE_INTEGER)]) {
      assert.deepEqual(bytesStringToUnitInput(raw, key), { amount: raw, unit: 'B' })
    }
    assert.deepEqual(bytesStringToUnitInput(String(3 * GiB), key), { amount: '3', unit: 'GiB' })
    assert.deepEqual(bytesStringToUnitInput(String(1536 * MiB), key), { amount: '1536', unit: 'MiB' })
  }
})

test('quota inputs accept only whole safe byte amounts, including the exact unit boundaries', () => {
  for (const [unit, factor] of [['B', 1], ['MiB', MiB], ['GiB', GiB]] as const) {
    assert.equal(unitInputToBytesString('  ', unit), '')
    assert.equal(unitInputToBytesString('0', unit), '0')
    assert.equal(unitInputToBytesString(' 003 ', unit), String(3 * factor))
    const max = Math.floor(Number.MAX_SAFE_INTEGER / factor)
    assert.equal(unitInputToBytesString(String(max), unit), String(max * factor))
    for (const raw of ['-1', '+1', '1.5', '1e2', '1 2', '0x10', 'NaN', String(max + 1), '9'.repeat(400)]) {
      const invalid = unitInputToBytesString(raw, unit)
      assert.equal(invalid, '-1')
      const blank = toDraft({})
      assert.equal(changes(blank, { ...blank, user_bytes: invalid }), null)
    }
  }
})

test('quota round trips preserve legacy bytes and patch only changed fields, including inherit and zero', () => {
  const before = toDraft({ session_bytes: GiB, user_bytes: 1536 * MiB, tenant_bytes: 0, file_bytes: 100 })
  const after = { ...before }
  for (const key of byteLimits) {
    const { amount, unit } = bytesStringToUnitInput(before[key], key)
    after[key] = unitInputToBytesString(amount, unit)
  }
  assert.deepEqual(changes(before, after), {})
  after.session_bytes = unitInputToBytesString('', 'GiB')
  after.user_bytes = unitInputToBytesString('0', 'MiB')
  after.tenant_bytes = unitInputToBytesString('10', 'GiB')
  assert.deepEqual(changes(before, after), { session_bytes: null, user_bytes: 0, tenant_bytes: 10 * GiB })
})
