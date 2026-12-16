import assert from 'node:assert/strict'
import { resolve } from 'node:path'
import test from 'node:test'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { createServer } from 'vite'
import vue from '@vitejs/plugin-vue'

const enabled = process.env.BROWSERSKILL_TEST_CHROMIUM && process.env.BROWSERSKILL_TEST_PLAYWRIGHT
const root = fileURLToPath(new URL('../../', import.meta.url))
const fixture = {
  name: 'expert-policy-fixture',
  enforce: 'pre',
  resolveId(id) {
    if (id === '/policy.js') return '\0entry'
    if (/\/(?:stores\/(?:auth|deploymentCapabilities)|utils\/request)(?:\.ts)?$/.test(id.replaceAll('\\', '/'))) return '\0services'
  },
  load(id) {
    if (id === '\0entry') return `
      import { createApp, h } from 'vue'
      import { createI18n } from 'vue-i18n'
      import TDesign from 'tdesign-vue-next'
      import 'tdesign-vue-next/dist/tdesign.css'
      import zh from '/src/i18n/locales/zh-CN/agent.ts'
      import Button from '/src/components/ExpertPolicyButton.vue'
      import octo from '/src/i18n/locales/zh-CN/octo.ts'
      createApp({render: () => ['agent', 'scope'].map(kind => h(Button,
        {kind, tenantId: '9', ownerId: kind + '1', label: kind, internalMode: kind === 'agent' ? window.auth.internalMode : undefined, savedMode: 'off'}))})
        .use(createI18n({legacy:false, locale:'zh-CN', messages:{'zh-CN':{...zh,...octo}}})).use(TDesign).mount('#app')
    `
    if (id === '\0services') return `
      import { reactive } from 'vue'
      const auth = window.auth = reactive({admin:true, internalMode:"off", effectiveTenantId:9, hasRole(){return this.admin}})
      export const useAuthStore = () => auth
      export const useDeploymentCapabilitiesStore = () => ({ isSupported:()=>true })
      window.writes = []
      export const post = () => { throw Error() }
      export async function get(path) {
        if (path.includes('/policies/')) {
          if (window.wait) await new Promise(resolve => window.resume = resolve)
          return {data:{mode:'inherit',strategy:'inherit',target_ids:[],revision:7}}
        }
        if (!path.includes('/targets?')) throw Error()
        window.pages = (window.pages || 0) + 1
        const offset = Number(new URL(path, location.href).searchParams.get('offset'))
        return {data:Array.from({length:offset ? 1 : 100}, (_,i) => ({
          id:'t'+(i+offset), bot_uid:'Expert'+(i+offset), group_id:'G', enabled:true, scope_ids:['scope1']
        }))}
      }
      export async function put(path, body) {
        window.writes.push([path,body])
        if (window.conflict) throw {status:409}
        return {data:{...body,revision:body.revision+1}}
      }
    `
  },
  configureServer(server) {
    server.middlewares.use((req, res, next) => {
      if (req.url !== '/') return next()
      res.setHeader('Content-Type', 'text/html; charset=utf-8')
      res.end('<div id="app"></div><script type="module" src="/policy.js"></script>')
    })
  },
}

test('expert policy supports paginated multi-select and rejects stale saves across owners and tenants', {skip:!enabled}, async () => {
  const { chromium } = await import(pathToFileURL(process.env.BROWSERSKILL_TEST_PLAYWRIGHT).href)
  const cacheDir = resolve(root, '../.scratch/vite-expert-policy')
  const server = await createServer({
    root, cacheDir, configFile:false, plugins:[fixture, vue()],
    resolve:{alias:{'@':resolve(root,'src')}},
    optimizeDeps:{noDiscovery:true, include:['vue','vue-i18n','tdesign-vue-next']},
    server:{host:'127.0.0.1',port:0,hmr:false,fs:{allow:[root,cacheDir]}},
  })
  let browser
  try {
    await server.listen()
    const origin = 'http://127.0.0.1:' + server.httpServer.address().port
    browser = await chromium.launch({ executablePath:process.env.BROWSERSKILL_TEST_CHROMIUM,headless:true })
    const page = await browser.newPage()
    page.setDefaultTimeout(15000)
    const errors = []
    page.on('pageerror', error => errors.push(error.message))
    await page.route('**/*', route => {
      const url = new URL(route.request().url())
      return url.origin === origin && !url.pathname.startsWith('/api/') ? route.continue() : route.abort()
    })
    await page.goto(origin, {timeout: 60000}); assert.deepEqual(errors,[])
    const agent = page.getByRole('button',{name:/配置授权/})
    const scope = page.getByRole('button',{name:/外部专家权限/})
    const save = page.getByRole('button',{name:'保存授权'})
    await page.getByText(/仍可咨询已授权的产品助手/).waitFor()
    await agent.click()
    const draft = page.locator('.draft-summary')
    await draft.getByText(/当前选择预览/).waitFor()
    for (const [mode, on, off] of [
      ['auto', '可按需内部协作或咨询', '按需内部协作，外部咨询关闭'],
      ['required', '产品咨询不能替代内部委派', '须内部分工，外部咨询关闭'],
      ['off', '仍可咨询已授权的产品助手', '两项均已关闭'],
    ]) {
      await page.evaluate(mode => { window.auth.internalMode = mode }, mode)
      await page.locator('.expert-policy').getByText('继承现有授权', { exact: true }).click()
      await draft.filter({ hasText: on }).waitFor()
      await page.locator('.expert-policy').getByText('禁止使用', { exact: true }).click()
      await draft.filter({ hasText: off }).waitFor()
      assert.deepEqual(await page.evaluate(() => window.writes), [])
    }
    await page.getByText('仅限指定专家').click()
    assert.equal(await save.isDisabled(),true)
    const search = page.locator('.expert-policy .t-select').first()
    await search.click()
    await page.getByText('Expert0 / G',{exact:true}).click()
    await page.getByText('Expert100 / G',{exact:true}).click()
    await page.locator('.expert-policy strong').first().click()
    await page.locator('.expert-policy .t-select').last().click()
    await page.getByText('仅明确指定时调用',{exact:true}).click()
    await save.click()
    await save.waitFor({state:'hidden'})
    // The saved summary belongs to the button. No duplicate policy state or
    // separate dirty flag is needed in the enclosing agent form.
    await page.locator('.policy-summary').filter({ hasText: '仅明确指定时调用' }).waitFor()
    await scope.click()
    await page.getByText('禁止使用').click()
    assert.equal(await page.getByText('调用策略').count(),0)
    await save.click()
    await save.waitFor({state:'hidden'})
    assert.deepEqual(await page.evaluate(() => window.writes),[
      ['/api/v1/octo/relay/policies/agent/agent1',{mode:'selected',target_ids:['t0','t100'],strategy:'explicit',revision:7}],
      ['/api/v1/octo/relay/policies/scope/scope1',{mode:'disabled',target_ids:[],strategy:'inherit',revision:7}],
    ])
    await page.evaluate(() => {window.conflict = true})
    await agent.click()
    await page.getByText('禁止使用').click()
    await save.click()
    await page.getByText('重新读取').waitFor()
    await page.locator('.expert-policy').getByText('禁止使用').waitFor()
    assert.equal(await save.isDisabled(),true)
    await page.evaluate(() => {window.wait = true})
    await page.getByText('重新读取').click()
    await page.waitForFunction(() => !!window.resume)
    await page.evaluate(() => {window.auth.effectiveTenantId = 10; window.resume()})
    await agent.waitFor({state:'hidden'})
    await page.evaluate(() => {window.auth.admin = false; window.auth.effectiveTenantId = 9})
    assert.equal(await page.locator('.expert-policy').count(),0)
    assert.equal(await scope.count(),0)
    assert.equal(await page.evaluate(() => window.pages),6)
    assert.deepEqual(errors,[])
  } finally {
    await browser?.close()
    await server.close()
  }
})
