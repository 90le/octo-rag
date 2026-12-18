import assert from 'node:assert/strict'
import { resolve } from 'node:path'
import test from 'node:test'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { createServer } from 'vite'
import vue from '@vitejs/plugin-vue'

const enabled = process.env.BROWSERSKILL_TEST_CHROMIUM && process.env.BROWSERSKILL_TEST_PLAYWRIGHT
const root = fileURLToPath(new URL('../../', import.meta.url))

test('collaboration timeout presets preserve seconds and obey the parent limit', { skip: !enabled }, async () => {
  const { chromium } = await import(pathToFileURL(process.env.BROWSERSKILL_TEST_PLAYWRIGHT).href)
  const cacheDir = resolve(root, '../.scratch/vite-timeout')
  const fixture = {
    name: 'timeout-controls',
    enforce: 'pre',
    resolveId(id) { if (id === '/limits.js') return '\0limits' },
    load(id) {
      if (id === '\0limits') return `
        import { createApp, h, ref } from 'vue'
        import { createI18n } from 'vue-i18n'
        import TDesign from 'tdesign-vue-next'
        import 'tdesign-vue-next/dist/tdesign.css'
        import Limits from '/src/components/CollaborationLimits.vue'
        import zh from '/src/i18n/locales/zh-CN/channelTeam.ts'
        const seconds = ref(137)
        const mode = ref('auto')
        const max = ref(3600)
        createApp({render: () => h('main', [
          h(Limits, { mode:mode.value, maxConcurrency:2, timeoutSeconds:seconds.value, maxSecondsLimit:max.value,
            'onUpdate:mode': v=>mode.value=v, 'onUpdate:timeoutSeconds': v=>seconds.value=v }),
          h('output', String(seconds.value)),
          h('button', {onClick:()=>{mode.value='off';max.value=1800}}, 'restrict')
        ])}).use(createI18n({legacy:false,locale:'zh',messages:{zh}})).use(TDesign).mount('#app')
      `
    },
    configureServer(server) {
      server.middlewares.use((req, res, next) => {
        if (req.url !== '/') return next()
        res.setHeader('Content-Type', 'text/html; charset=utf-8')
        res.end('<div id="app"></div><script type="module" src="/limits.js"></script>')
      })
    },
  }
  const server = await createServer({
    root, cacheDir, configFile:false, plugins:[fixture, vue()],
    resolve:{alias:{'@':resolve(root,'src')}},
    optimizeDeps:{noDiscovery:true, include:['vue','vue-i18n','tdesign-vue-next']},
    server:{host:'127.0.0.1',port:0,hmr:false,fs:{allow:[root,cacheDir]}},
  })
  let browser
  try {
    await server.listen()
    browser = await chromium.launch({ executablePath:process.env.BROWSERSKILL_TEST_CHROMIUM, headless:true })
    const page = await browser.newPage({viewport:{width:375,height:760}})
    await page.goto('http://127.0.0.1:' + server.httpServer.address().port)
    const output = page.locator('output')
    assert.equal(await output.textContent(), '137')
    const preset = min => page.getByRole('button',{name:min + ' 分钟',exact:true})
    for (const n of [10,60,30]) {
      await preset(n).click()
      assert.equal(await output.textContent(), String(n * 60))
    }
    await page.getByText('restrict').click()
    assert.equal(await preset(60).isDisabled(), true)
    await preset(10).click()
    assert.equal(await output.textContent(),'600')
  } finally {
    await browser?.close()
    await server.close()
  }
})
