// Opt in with the same local Chromium / Playwright paths as the other browser tests.
import assert from 'node:assert/strict'
import { resolve } from 'node:path'
import test from 'node:test'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { createServer } from 'vite'
import vue from '@vitejs/plugin-vue'

const enabled = process.env.BROWSERSKILL_TEST_CHROMIUM && process.env.BROWSERSKILL_TEST_PLAYWRIGHT
const root = fileURLToPath(new URL('../../../', import.meta.url))

// Run the actual application router, platform outlet, global modal, channel
// panels and contacts page. Keep unrelated panels and external services out.
const active = /\/(?:platform\/index|Settings|SettingsModalShell|IntegrationSettingsSection|OctoWorkspace|OctoScopePanel|IMChannelPanel|KnowledgeOperationsLayout|KnowledgeContactsPage|OctoIssuesPage|OctoReportsCenterView|OctoScopeBar)\.vue$/
const modules = {
  entry: `
    import { createApp, h } from 'vue'
    import { createPinia } from 'pinia'
    import { RouterView } from 'vue-router'
    import TDesign from 'tdesign-vue-next'
    import 'tdesign-vue-next/dist/tdesign.css'
    import router from '/src/router/index.ts'
    import { useUIStore } from '/src/stores/ui.ts'
    import { useMenuStore } from '/src/stores/menu.ts'
    import i18n, { auth, deployment, calls } from 'workspace:services'
    const app = createApp({ render: () => h(RouterView) })
    app.use(createPinia()).use(i18n).use(TDesign).use(router)
    await router.isReady()
    window.workspaceFixture = { router, ui: useUIStore(), menu: useMenuStore(), auth, deployment, calls }
    app.mount('#app')
  `,
  empty: 'export default { render: () => null }',
  services: `
    import { reactive } from 'vue'
    import { createI18n } from 'vue-i18n'
    import zh from '/src/i18n/locales/zh-CN.ts'
    export default createI18n({ legacy: false, locale: 'zh-CN', messages: { 'zh-CN': zh } })
    export const calls = []
    export const auth = reactive({
      currentTenantId: 1, effectiveTenantId: 1, currentTenantRole: 'admin',
      hasValidTenant: true, isLoggedIn: true, canAccessAllTenants: false,
      hasRole(min) { return min === 'viewer' || (this.currentTenantRole === 'admin' && min !== 'owner') },
    })
    export const deployment = reactive({
      loaded: true, im: true, capabilities: {},
      ensureLoaded() {}, isSupported(key) { return key !== 'integrations.im' || this.im },
    })
    export const useAuthStore = () => auth
    export const useDeploymentCapabilitiesStore = () => deployment
    export const useCommandPaletteStore = () => ({})
    export const useSettingsStore = () => ({})
    export function useAssistantPageContext() {}
    export const useChatResourcesStore = () => ({
      agents: [], rawKnowledgeBases: [], prefetchChatInput() {}, ensureAgents() {}, ensureKnowledgeBases() {},
    })
    export async function get(path) {
      calls.push(path)
      let data = []
      if (path.includes('/workbench/summary')) data = { kpis: {} }
      if (path.includes('/report?')) data = { total: 0, counts: {}, items: [] }
      if (path.endsWith('/report-schedules')) data = [{ id: 'weekly', name: 'Weekly', period: 'previous_week' }]
      if (path.includes('/directory/')) data = { items: [], total: 0 }
      if (path.endsWith('/configuration')) data = { scope: { id: 'area', group_id: 'group', display_name: 'Fixture' } }
      if (path.endsWith('/knowledge-bases/kb')) data = { id: 'kb', name: 'Fixture KB' }
      if (path.includes('/contacts?')) data = [{
        id: 'c1', name: 'Contact ' + auth.effectiveTenantId, uid: 'fixture', knowledge_base_id: 'kb',
      }]
      return { success: true, data }
    }
    export async function post(path, body) {
      calls.push({ path, body })
      if (path !== '/api/v1/octo/business/report-schedules/weekly/runs') throw new Error('unexpected fixture write')
      return { success: true, data: { status: 'pending' } }
    }
    export { post as patch, post as put, post as del, post as postUpload, post as getDown }
  `,
}

const fixture = {
  name: 'octo-workspace-fixture',
  enforce: 'pre',
  resolveId(id) {
    const path = id.replaceAll('\\', '/').replace(/\.ts$/, '')
    if (path === '/workspace-entry.js') return '\0workspace:entry'
    if (path === 'workspace:services' || /\/(?:stores\/(?:auth|deploymentCapabilities|settings|commandPalette|chatResources)|utils\/request|composables\/useAssistantPageContext|i18n)$/.test(path)) return '\0workspace:services'
    if (path.endsWith('.vue') && !active.test(path)) return '\0workspace:empty'
  },
  load(id) {
    if (id.startsWith('\0workspace:')) return modules[id.slice('\0workspace:'.length)]
  },
  configureServer(server) {
    server.middlewares.use((req, res, next) => {
      if (!req.url.startsWith('/platform/')) return next()
      res.setHeader('Content-Type', 'text/html; charset=utf-8')
      res.end('<div id="app"></div><script type="module" src="/workspace-entry.js"></script>')
    })
  },
}

test('workspace bookmarks, clicks and refreshes mount one outlet and preserve tenant boundaries', { skip: !enabled }, async () => {
  const { chromium } = await import(pathToFileURL(process.env.BROWSERSKILL_TEST_PLAYWRIGHT).href)
  const cacheDir = resolve(root, '../.scratch/vite-workspace-browser')
  const server = await createServer({
    root, cacheDir, configFile: false, plugins: [fixture, vue()],
    resolve: { alias: { '@': resolve(root, 'src') }, preserveSymlinks: true },
    optimizeDeps: { noDiscovery: true, include: ['vue', 'pinia', 'vue-router', 'vue-i18n', 'tdesign-vue-next', 'tdesign-vue-next/es/message'] },
    server: { host: '127.0.0.1', port: 0, hmr: false, fs: { allow: [root, cacheDir] } },
  })
  let browser
  try {
    await server.listen()
    const origin = 'http://127.0.0.1:' + server.httpServer.address().port
    browser = await chromium.launch({ executablePath: process.env.BROWSERSKILL_TEST_CHROMIUM, headless: true })
    const page = await browser.newPage({ viewport: { width: 1400, height: 900 } })
    await page.route('**/*', route => {
      const url = new URL(route.request().url())
      return url.origin === origin && !url.pathname.startsWith('/api/') ? route.continue() : route.abort()
    })
    const errors = []
    page.on('pageerror', error => errors.push(error.message))
    const workspaceMenus = () => page.evaluate(() => window.workspaceFixture.menu.visibleMenuArr
      .map(item => item.path).filter(path => path === 'channels' || path === 'issues'))
    const modal = page.locator('.all-settings-overlay')
    const workspace = page.locator('.knowledge-operations-page')
    async function expectWorkspace(path, selector) {
      await page.waitForURL(origin + path)
      await page.locator(selector).first().waitFor()
      await modal.waitFor({ state: 'detached' })
      assert.equal(await workspace.count(), 1)
      assert.equal(await page.locator(selector).count(), 1)
    }

    await page.goto(origin + '/platform/settings?section=general')
    await modal.first().waitFor()
    assert.equal(await modal.count(), 1)
    assert.deepEqual(await workspaceMenus(), ['channels', 'issues'])
    await page.reload()
    await modal.first().waitFor()
    assert.equal(await modal.count(), 1)
    await modal.getByText('IM 集成', { exact: true }).click()
    await expectWorkspace('/platform/channels', '.im-panel')
    await page.reload()
    await expectWorkspace('/platform/channels', '.im-panel')

    await page.goto(origin + '/platform/settings?section=im&agentId=agent')
    await expectWorkspace('/platform/channels?agentId=agent', '.im-panel')
    await page.goto(origin + '/platform/integrations?tab=octo&scope=area')
    await expectWorkspace('/platform/channels/octo?scope=area', 'text=区域配置')
    await page.reload()
    await expectWorkspace('/platform/channels/octo?scope=area', 'text=区域配置')
    await page.evaluate(() => window.workspaceFixture.ui.openSettings())
    await modal.getByText('IM 集成', { exact: true }).click()
    await expectWorkspace('/platform/channels', '.im-panel')
    await page.evaluate(() => window.workspaceFixture.ui.openSettings('octo'))
    await expectWorkspace('/platform/channels/octo', 'text=群与 Bot 管理')
    await page.evaluate(() => {
      window.workspaceFixture.ui.openSettings()
      window.dispatchEvent(new CustomEvent('settings-nav', { detail: { section: 'im', agentId: 'selected' } }))
    })
    await expectWorkspace('/platform/channels?agentId=selected', '.im-panel')

    await page.goto(origin + '/platform/settings?section=integration-octo&view=contacts&kbId=kb')
    await expectWorkspace('/platform/knowledge-bases/kb/contacts', '.contact-grid article')
    assert.deepEqual(await page.evaluate(() => window.workspaceFixture.calls), [
      '/api/v1/knowledge-bases/kb', '/api/v1/octo/business/contacts?knowledge_base_id=kb',
    ])
    await page.getByText('Contact 1', { exact: true }).waitFor()
    await page.evaluate(() => { window.workspaceFixture.auth.effectiveTenantId = 2 })
    await page.getByText('Contact 2', { exact: true }).waitFor()
    assert.equal(await page.getByText('Contact 1', { exact: true }).count(), 0)

    for (const gate of ['role', 'deployment']) {
      await page.evaluate(async gate => {
        const { auth, deployment, router, ui } = window.workspaceFixture
        auth.currentTenantRole = gate === 'role' ? 'viewer' : 'admin'
        deployment.im = gate !== 'deployment'
        await router.push('/platform/settings?section=integration-im')
        ui.openSettings()
      }, gate)
      await page.waitForURL(origin + '/platform/knowledge-bases')
      await modal.waitFor()
      assert.deepEqual(await workspaceMenus(), gate === 'role' ? [] : ['issues'])
      assert.equal(await modal.getByText('IM 集成', { exact: true }).count(), 0)
      assert.equal(await modal.getByText('Octo 群与子区', { exact: true }).count(), 0)
    }
    // IM can be disabled independently of the reports workspace.
    await page.evaluate(() => window.workspaceFixture.router.push('/platform/settings?section=octo&view=schedule'))
    await page.waitForURL(origin + '/platform/issues/reports')
    await modal.waitFor({ state: 'detached' })
    await page.locator('.ops-shell').waitFor()
    await page.evaluate(() => window.workspaceFixture.router.push('/platform/issues/reports?tab=history&schedule_id=weekly'))
    await page.getByRole('button', { name: '自定义' }).click()
    await page.getByLabel('起始日期', { exact: true }).fill('2025-04-02')
    await page.getByLabel('结束日期', { exact: true }).fill('2025-04-05')
    await page.getByRole('button', { name: '按所选日期生成' }).click()
    const writes = await page.evaluate(() => window.workspaceFixture.calls.filter(call => typeof call !== 'string'))
    assert.deepEqual(writes, [{
      path: '/api/v1/octo/business/report-schedules/weekly/runs',
      body: { from: '2025-04-01T16:00:00.000Z', to: '2025-04-05T16:00:00.000Z' },
    }])
    await page.evaluate(() => {
      window.workspaceFixture.calls.length = 0
      window.workspaceFixture.auth.effectiveTenantId = 3
    })
    await page.waitForURL(origin + '/platform/issues/reports?tab=history')
    await page.locator('.scope-dates').waitFor({ state: 'detached' })
    assert.equal(await page.getByRole('button', { name: '按所选日期生成' }).count(), 0)
    assert.equal(await page.evaluate(() => window.workspaceFixture.calls.some(path =>
      typeof path === 'string' && path.includes('schedule_id=weekly'))), false)
    // Revoke in place without asking the caller to navigate away first.
    await page.evaluate(() => { window.workspaceFixture.auth.currentTenantRole = 'viewer' })
    await page.waitForURL(origin + '/platform/knowledge-bases')
    await workspace.waitFor({ state: 'detached' })
    assert.deepEqual(await workspaceMenus(), [])
    await page.evaluate(async () => {
      const { auth, deployment, router } = window.workspaceFixture
      auth.currentTenantRole = 'admin'
      deployment.im = true
      await router.push('/platform/channels/octo')
    })
    await expectWorkspace('/platform/channels/octo', '.octo-management')
    await page.evaluate(() => { window.workspaceFixture.deployment.im = false })
    await page.waitForURL(origin + '/platform/knowledge-bases')
    await workspace.waitFor({ state: 'detached' })
    assert.deepEqual(await workspaceMenus(), ['issues'])
    assert.deepEqual(errors, [])
  } finally {
    await browser?.close()
    await server.close()
  }
})
