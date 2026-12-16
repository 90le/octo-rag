import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { parse, compileTemplate } from '@vue/compiler-sfc'
import { after, before, test } from 'node:test'
import { fileURLToPath } from 'node:url'
import { createServer, type ViteDevServer } from 'vite'
import vue from '@vitejs/plugin-vue'
import { createSSRApp, h, type Component } from 'vue'
import { renderToString } from 'vue/server-renderer'
import { createI18n } from 'vue-i18n'
import zh from '../../../i18n/locales/zh-CN'
import embedZh from '../../../i18n/locales/embed/zh-CN'
let server: ViteDevServer
let Card: Component
before(async () => {
  server = await createServer({ configFile: false, optimizeDeps: { noDiscovery: true, entries: [] }, plugins: [vue()],
    resolve: { alias: { '@': fileURLToPath(new URL('../../../', import.meta.url)) } },
    server: { middlewareMode: true, hmr: false }, appType: 'custom' })
  Card = (await server.ssrLoadModule('/src/views/chat/components/CollaborationTasks.vue')).default
  // Compile the integration component as well: both timeline branches render progress.
  const source = readFileSync(new URL('./AgentStreamDisplay.vue', import.meta.url), 'utf8')
  const { descriptor } = parse(source)
  const compiled = compileTemplate({ source: descriptor.template!.content, filename: 'AgentStreamDisplay.vue', id: 'test' })
  assert.deepEqual(compiled.errors, [])
})
after(async () => { await server?.close() })
async function render(props: Record<string, unknown>, messages: typeof zh | typeof embedZh = zh) {
  const app = createSSRApp({ render: () => h(Card, { toolLabel: () => '搜索网页', ...props }) })
  app.use(createI18n({ legacy: false, locale: 'zh-CN', messages: { 'zh-CN': messages } }))
  return renderToString(app)
}
test('child rows expose a readable task name and current tool without a top summary', async () => {
  const html = await render({ task: { id: 'private-id', name: 'review', displayName: '审核任务',
    sessionId: 's', runId: 'r', status: 'running', progress: { tool_name: 'web_search' } } })
  assert.match(html, /审核任务/)
  assert.match(html, /正在使用工具 · 搜索网页/)
  assert.doesNotMatch(html, /collaboration-summary|private-id|<details/)
})
test('controlled children show localized states without old tool progress or internal identifiers', async () => {
  for (const [status, text] of [['paused', '已暂停'], ['timed_out', '已超时'], ['taken_over', '已接管']]) {
    const html = await render({ task: { id: 'sensitive-id', displayName: '核查', sessionId: 's', status,
      progress: { tool_name: 'web_search' } } })
    assert.ok(html.includes(text))
    assert.doesNotMatch(html, /sensitive-id|搜索网页|is-running|teamActivity\./)
  }
})

test('wait reasons are localized and never display stale tool activity', async () => {
  for (const [waitReason, label] of [['ask_user', '待补充信息'], ['tool_approval', '待审批'],
    ['mcp_oauth', '待认证'], ['product_reply', '等待产品答复']]) {
    const html = await render({ task: { displayName: '核查', status: 'running', waitReason,
      progress: { tool_name: 'web_search' } } })
    assert.ok(html.includes(label))
    assert.doesNotMatch(html, /搜索网页|is-running|teamActivity\./)
  }
})

test('slim visitor history never renders missing private team keys', async () => {
  const html = await render({ disabled: true, task: { displayName: '核查', status: 'paused' } }, embedZh)
  assert.match(html, /状态未知/)
  assert.doesNotMatch(html, /teamActivity\./)
})

test('completed child rows hide obsolete running tool progress', async () => {
  const html = await render({ task: { id: 'a', displayName: '检索', sessionId: 's', status: 'succeeded', progress: { tool_name: 'web_search' } } })
  assert.match(html, /已完成/)
  assert.doesNotMatch(html, /正在使用工具/)
})

test('only a running child animates its icon, and a sealed parent pauses it', async () => {
  for (const status of ['running', 'queued', 'waiting', 'succeeded', 'failed', 'cancelled', 'interrupted', 'needs_attention']) {
    const html = await render({ task: { id: 'a', displayName: '检索', sessionId: 's', status } })
    const icon = html.match(/<svg[^>]*data-icon="agent"[^>]*>/)?.[0]
    assert.ok(icon)
    assert.equal(icon.includes('is-active'), status === 'running')
    const disclosure = html.match(/<svg[^>]*data-icon="chevron-right"[^>]*>/)?.[0]
    assert.ok(disclosure)
    assert.doesNotMatch(disclosure, /is-active/)
  }
  const sealed = await render({
    task: { id: 'a', displayName: '检索', sessionId: 's', status: 'running' }, motionPaused: true,
  })
  assert.doesNotMatch(sealed, /is-active|is-running/)
})
