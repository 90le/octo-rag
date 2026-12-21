import assert from 'node:assert/strict'
import { resolve } from 'node:path'
import test from 'node:test'
import { fileURLToPath, pathToFileURL } from 'node:url'
import vue from '@vitejs/plugin-vue'
import { createServer } from 'vite'

const enabled = process.env.BROWSERSKILL_TEST_CHROMIUM && process.env.BROWSERSKILL_TEST_PLAYWRIGHT
const root = fileURLToPath(new URL('../../../../', import.meta.url))

// Keep the same history and growing Markdown on every run. Timings are
// diagnostic only. The correctness check covers every appended chunk.
const entry = `
  import { createApp, h, nextTick, reactive } from 'vue'
  import { createPinia } from 'pinia'
  import { createMemoryHistory, createRouter } from 'vue-router'
  import TDesign from 'tdesign-vue-next'
  import i18n from '/src/i18n/index.ts'
  import Display from '/src/views/chat/components/AgentStreamDisplay.vue'

  const stream = Array.from({ length: 40 }, (_, i) => ({
    id: 't' + i, type: 'thinking', done: true,
    content: '## Condition ' + i + '\\n\\n' + ('cached **step** data ' + i + ' ').repeat(30),
  }))
  const prefix = '## Briefing\\n\\nA short **summary** for each item.\\n\\n- item one\\n- item two\\n\\n'.repeat(30)
  stream.push({ id: 'a', type: 'answer', content: prefix, done: false })
  const session = reactive({ id: 'm', role: 'assistant', is_completed: false, agentEventStream: stream })
  const router = createRouter({
    history: createMemoryHistory(), routes: [{ path: '/', component: { render: () => null } }],
  })
  createApp({ render: () => h(Display, { session, sessionId: 's', readOnly: true }) })
    .use(createPinia()).use(i18n).use(router).use(TDesign).mount('#app')

  const frame = () => new Promise(resolve => requestAnimationFrame(resolve))
  window.measureStream = async () => {
    const answer = session.agentEventStream.at(-1)
    const frames = [], updates = []
    await frame()
    let previous = performance.now()
    for (let i = 0; i < 110; i++) {
      const start = performance.now()
      answer.content += ' frame-' + i
      await nextTick()
      // Include layout in the measured Vue update.
      void document.body.offsetHeight
      const end = performance.now()
      await frame()
      const now = performance.now()
      if (i >= 10) {
        frames.push(now - previous)
        updates.push(end - start)
      }
      previous = now
    }
    answer.done = true
    session.is_completed = true
    session.isDone = true
    const finish = performance.now()
    await nextTick()
    while (!document.body.innerText.includes('frame-109') && performance.now() - finish < 30000) await frame()
    const finishMs = performance.now() - finish
    const p95 = values => values.sort((a, b) => a - b)[95]
    return { frameP95: p95(frames), updateP95: p95(updates), finishMs }
  }
`

test('stream completion renders every chunk once after a long history', { skip: !enabled, timeout: 150000 }, async t => {
  const { chromium } = await import(pathToFileURL(process.env.BROWSERSKILL_TEST_PLAYWRIGHT).href)
  const fixture = {
    name: 'stream-display-fixture',
    enforce: 'pre',
    resolveId(id) { if (id === '/fixture.js') return '\0fixture' },
    load(id) { if (id === '\0fixture') return entry },
    configureServer(server) {
      server.middlewares.use((req, res, next) => {
        if (req.url !== '/') return next()
        res.setHeader('Content-Type', 'text/html; charset=utf-8')
        res.end('<div id="app"></div><script type="module" src="/fixture.js"></script>')
      })
    },
  }
  const cacheDir = resolve(root, '../.scratch/vite-stream-display')
  const server = await createServer({
    root, cacheDir, envFile: false, configFile: false, plugins: [fixture, vue()],
    resolve: { alias: { '@': resolve(root, 'src') } },
    define: { __FRONTEND_VERSION__: '"fixture"', __FRONTEND_COMMIT__: '"fixture"' },
    server: { host: '127.0.0.1', port: 0, hmr: false, watch: null, fs: { allow: [root, cacheDir] } },
  })
  let browser
  try {
    await server.listen()
    const url = server.resolvedUrls.local[0]
    browser = await chromium.launch({ executablePath: process.env.BROWSERSKILL_TEST_CHROMIUM, headless: true })
    const page = await browser.newPage({ viewport: { width: 1200, height: 850 } })
    const errors = []
    page.on('pageerror', error => errors.push(error.message))
    await page.route('**/*', route => route.request().url().startsWith(url) ? route.continue() : route.abort())
    await page.goto(url, { waitUntil: 'commit' })
    await page.waitForFunction(() => typeof window.measureStream === 'function', null, { timeout: 90000 })
    const metrics = await page.evaluate(() => window.measureStream())
    t.diagnostic(JSON.stringify(metrics))
    const answer = await page.locator('.answer-content').innerText()
    assert.deepEqual(answer.match(/frame-\d+/g), Array.from({ length: 110 }, (_, i) => 'frame-' + i))
    assert.equal(answer.match(/Briefing/g)?.length, 30)
    assert.deepEqual(errors, [])
  } finally {
    await browser?.close()
    await server.close()
  }
})
