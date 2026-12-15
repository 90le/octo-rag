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
const active = /\/(?:platform\/index|Settings|SystemSettings|SettingsModalShell|IntegrationSettingsSection|OctoWorkspace|OctoExpertCenter|OctoPermissionCheck|OctoChannelRecords|OctoChannelEvents|OctoScopePanel|OctoScopeEditor|OctoRelayDialog|OctoExpertImport|IMChannelPanel|KnowledgeOperationsLayout|KnowledgeContactsPage|OctoIssuesPage|OctoReportsCenterView|OctoScopeBar)\.vue$/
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
      isSystemAdmin: location.search.includes("system-global"), hasValidTenant: true, isLoggedIn: true, canAccessAllTenants: false,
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
    let target, preflightCount = 0, staleArea = false
    export async function get(path) {
      calls.push(path)
      if (path === '/api/v1/system/admin/settings') return [
        { key: 'wiki.rewrite_max_input_bytes', value_type: 'int', value: 524288 },
        { key: 'wiki.rewrite_auto_batch', value_type: 'bool', value: false },
      ]
      let data = []
      if (path.includes('/workbench/summary')) data = { kpis: {} }
      if (path.includes('/report?')) data = { total: 0, counts: {}, items: [] }
      if (path.endsWith('/report-schedules')) data = [{ id: 'weekly', name: 'Weekly', period: 'previous_week' }]
      if (path.includes('/directory/')) data = { items: [], total: 0 }
      if (path.endsWith('/configuration')) data = {
        scope: { id: 'area', group_id: 'group', display_name: 'Fixture', account_id: 'account',
          name_source: 'octo', sync_status: 'verified', verified_at: '2026-01-01', member_questions_enabled: true },
        query_ids: [], manage_ids: [], parent_query_ids: [], child_areas: [],
      }
      const bot = { name: 'Sender', account_id: 'account', verified: true, connected: true, group_count: 1 }
      const main = { id: 'area', display_name: 'Demo', group_id: 'group', subarea_id: '', account_id: 'account' }
      if (path === '/api/v1/im-channels') data = [{
        id: 'channel', name: 'Sender', platform: 'octo', agent_id: 'agent', agent_name: 'Expert',
        enabled: true, runtime_status: { state: 'reconnecting' },
      }]
      if (path === '/api/v1/agents/agent/im-channels') data = [{
        id: 'channel', platform: 'octo', agent_id: 'agent', public_config: { account_id: 'account' },
      }]
      if (path === '/api/v1/im-channels/channel/events') data = [
        {message_id: 'm1', state: 'delivered', session_id: 'permitted', attempts: 1, updated_at: '2026-12-14'},
        {message_id: 'm2', state: 'ignored', attempts: 0, updated_at: '2026-12-14'},
      ]
      if (path.includes('/directory/bots?')) data = { items: [bot], total: 1 }
      if (path.includes('/directory/groups?')) data = { items: [{ group_id: 'group', display_name: 'Demo', bot_count: 2, subarea_count: 1 }], total: 1 }
      if (path.includes('/directory/areas?')) data = { items: [{ subarea_id: 'sub', display_name: 'Support' }], total: 1 }
      if (path.includes('/directory/comparison?')) {
        const sub = new URL(path, 'https://example.invalid').searchParams.get('subarea_id')
        const scope = sub ? { ...main, id: 'child', subarea_id: 'sub', display_name: 'Support', inherit_parent: true } : main
        const items = [{ bot, scope, query_count: 3, manage_count: 0 }]
        if (!path.includes('account_id=')) items.push({ bot: { ...bot, name: 'Other', account_id: 'peer' }, scope: null })
        data = { items, total: items.length }
      }
      if (path.endsWith('/child/configuration')) data = {
        ...data, scope: { ...data.scope, id: 'child', subarea_id: 'sub', display_name: 'Support', inherit_parent: true },
        parent_query_ids: ['kb1','kb2'], query_ids: ['kb3'], manage_ids: staleArea ? ['kb1'] : [],
        revision: staleArea ? 'fresh' : 'initial',
      }
      if (path.includes('/directory/bots?filter=verified')) data = {
        items: [{ name: 'Sender', account_id: 'account', verified: true, connected: true }], total: 1,
      }
      if (path.includes('/available-scopes?')) data = [{ group_id: 'group' }, { group_id: 'dedicated', name: 'Relay' }]
      if (path.includes('/relay/bots?account_id=account&group_id=dedicated')) data = [{ bot_uid: 'expert', name: 'Expert' }, { bot_uid: 'alternate', name: 'Alt' }]
      if (path.includes('/octo/scopes?')) data = ['area', 'other', 'extra'].map(id => ({
        id, group_id: 'group', display_name: 'Fixture ' + id, account_id: 'account',
        name_source: 'octo', sync_status: 'verified', verified_at: '2026-01-01', member_questions_enabled: true,
      }))
      if (path.includes('/relay/targets?')) data = target ? [
        { ...target, name: target.rule.name, scope_ids: target.rule.scope_ids, responsibility: target.rule.responsibility, agent_count: 2 },
        { id: 'second', name: 'Another', revision: 1, bot_uid: 'peer', group_id: 'dedicated', account_id: 'account', enabled: false },
      ] : []
      if (path.endsWith('/key/operations')) data = { revision: target.revision, submitted: 8, delivered: 5, answer_rate: 0.75 }
      if (path.endsWith('/relay/targets/key/rule')) data = { ...target, history_revisions: [4] }
      if (path.endsWith('/relay/targets/key/rule?history_revision=4')) data = { ...target, history_revisions: [4],
        historical_rule: { ...target.rule, responsibility: 'Report examples', scope_ids: ['forbidden'], strategy: 'joint', roles: ['member'] },
      }
      if (path.endsWith('/knowledge-bases/kb')) data = { id: 'kb', name: 'Fixture KB' }
      if (path.includes('/contacts?')) data = [{
        id: 'c1', name: 'Contact ' + auth.effectiveTenantId, uid: 'fixture', knowledge_base_id: 'kb',
      }]
      return { success: true, data }
    }
    export async function post(path, body) {
      if (path.startsWith('/api/v1/system/admin/settings/wiki.')) {
        calls.push({ path, body })
        return { key: path.split('/').pop(), value: body.value, value_type: typeof body.value === 'boolean' ? 'bool' : 'int' }
      }
      calls.push({ path, body })
      if (path.endsWith('/child/configuration/preview')) {
        if (!staleArea) { staleArea = true; throw { status: 409 } }
        return { data: { token: 'review', impacts: [{ scope_id: 'child', display_name: 'Support', changes: [{
          knowledge_base_id: 'kb3', before: { query_mode: 'direct' }, after: { query_mode: 'none' },
        }] }] } }
      }
      if (path.endsWith('/octo-permissions')) return { data: {
        decision: 'allowed', reason: 'authorized', knowledge_count: 3, capabilities: { knowledge: 'allowed', files: 'denied', mcp: 'unknown' },
      } }
      if (path.endsWith('/key/preview')) return { data: { revision: target.revision, dry_run: true, sent: false, candidate: body.question === 'Example?',
        comparison: body.question === 'Example?' ? { action: 'product', reason: 'mention', strategy: 'auto',
          candidates: [{ name: 'Edited', revision: 8, reason: 'alias', selected: true }], authorization: 'unknown', health: 'unknown' } : undefined,
        reason: body.question === 'Example?' ? 'alias' : 'mixed_question' } }
      if (path.endsWith('/relay/profile/preview')) {
        if (body.document === 'invalid') throw { status: 400 }
        return { data: { saved: false, sent: false, draft: {
          aliases: ['Dashboard'], exclusions: ['Shipping'], name: 'Other', responsibility: 'Other scope', business_context: 'Advertising reports',
          answer_exclusions: ['Project board'], positive_examples: ['Filter by date?'], negative_examples: null,
          roles: ['member'], scope_ids: ['unauthorized'], strategy: 'joint', reuse_policy: 'auto', enabled: true,
        } } }
      }
      if (path === '/api/v1/octo/relay/targets') {
        target = { ...body, id: 'key', revision: 1, enabled: false }
        return { data: target }
      }
      if (path.endsWith('/relay/targets/key/rule')) {
        if (body.rule.business_context === 'blocked') throw { status: 400, code: 'octo_relay_invalid_field', field: 'business_context', line: 1 }
        if (body.revision === 2) {
          target = { ...target, revision: 3, rule: { ...target.rule, scope_ids: ['other', 'area'] } }
          throw { status: 409 }
        }
        target = { ...target, enabled: false, revision: body.revision + 1, rule: body.rule }
        return { data: target }
      }
      if (path.endsWith('/preflight')) {
        ++preflightCount
        return { data: {
          revision: target.revision, enabled: target.enabled, membership: 'verified', member_count: 4, bot_count: 2,
          delegation: 'not_checked', delivery: 'not_checked',
          affected_scopes: (body.candidate_rule || target.rule).scope_ids.map(id => ({ id, display_name: id === 'other' ? '其他区域' : '当前区域' })),
          confirmation_token: 'preview-' + preflightCount,
          expires_at: Math.floor(Date.now()/1000) + (preflightCount === 2 ? -10 : 300),
          blocked_reason: preflightCount === 3 ? 'source_unavailable' : undefined,
        } }
      }
      if (path.endsWith('/enable') || path.endsWith('/pause')) {
        if (body.revision !== target.revision || body.confirmation_token === 'preview-5') throw { status: 409 }
        target = { ...target, rule: body.candidate_rule || target.rule, revision: target.revision + 1, enabled: path.endsWith('/enable') }
        return { data: { revision: target.revision, enabled: target.enabled } }
      }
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
    await page.getByText('产品助手转询 ›').click()
    const relay = page.locator('.relay')
    await relay.getByLabel('转询专用群').locator('option[value=dedicated]').waitFor({ state: 'attached' })
    assert.equal(await relay.getByLabel('发问连接').inputValue(), 'account')
    assert.equal(await relay.getByLabel('转询专用群').locator('option[value=group]').count(), 0)
    await relay.getByLabel('转询专用群').selectOption('dedicated')
    await relay.getByLabel('群内产品 Bot').selectOption('expert')
    await page.getByRole('button', { name: '填写能力' }).click()
    await relay.getByRole('button', { name: '复制采集提示词' }).waitFor()
    await relay.getByLabel('产品名称').fill('Example')
    await relay.getByLabel('负责范围').fill('Example dashboard')
    const save = page.getByRole('button', { name: '保存草稿' })
    const check = page.getByRole('button', { name: '核对范围', exact: true })
    if (process.env.OCTO_REVIEW_SCREENSHOTS) await page.locator('.t-dialog:visible').last().screenshot({ path: resolve(process.env.OCTO_REVIEW_SCREENSHOTS, 'step2.png') })
    await page.getByRole('button', { name: '返回', exact: true }).click()
    await page.getByRole('button', { name: '填写能力' }).click()
    assert.equal(await relay.getByLabel('产品名称').inputValue(), 'Example')
    await save.click()
    await page.getByText('草稿已保存，未启用。').waitFor()
    assert.equal(await save.isDisabled(), true)
    assert.equal(await relay.getByLabel('发问连接').isDisabled(), true)
    await check.click()
    await relay.getByText(/专用群内全体成员/).waitFor()
    const activate = page.getByRole('button', { name: '开启转询', exact: true })
    const back = page.getByRole('button', { name: '返回', exact: true })
    assert.equal(await activate.isDisabled(), false)
    assert.equal(await relay.getByRole('checkbox').count(), 0)
    assert.equal(await relay.getByText(/已核验群成员/).isVisible(), false)
    await relay.getByText('查看详情').click()
    await relay.getByText(/已核验群成员/).waitFor()
    await back.click()
    await relay.getByLabel('产品名称').fill('Local')
    assert.equal(await check.isDisabled(), true)
    await save.click()
    await relay.getByText(/配置或身份已变化/).waitFor()
    assert.equal(await save.isDisabled(), true)
    await relay.getByText('重新读取').click()
    await relay.getByLabel(/其他 1 个区域/).waitFor()
    assert.equal(await relay.getByLabel('产品名称').inputValue(), 'Example')
    await relay.getByLabel('产品名称').fill('Edited')
    assert.equal(await save.isDisabled(), true)
    await relay.getByLabel(/其他 1 个区域/).check()
    await save.click()
    await page.getByText('草稿已保存，未启用。').waitFor()
    const relayWrites = await page.evaluate(() => window.workspaceFixture.calls.filter(call => call.path))
    const targets = '/api/v1/octo/relay/targets'
    assert.deepEqual(relayWrites.map(r => r.path), [targets, targets + '/key/rule', targets + '/key/preflight',
      targets + '/key/rule', targets + '/key/rule'])
    assert.deepEqual(relayWrites[0].body, { account_id: 'account', group_id: 'dedicated', bot_uid: 'expert' })
    assert.deepEqual(relayWrites[2].body, { revision: 2 })
    assert.deepEqual(relayWrites[4].body.rule.scope_ids, ['other', 'area'])
    assert.equal(relayWrites[4].body.revision, 3)
    await check.click()
    await page.getByText(/预检已过期/).waitFor()
    assert.equal(await activate.isDisabled(), true)
    await back.click()
    await check.click()
    await page.getByText(/每个来源/).waitFor()
    assert.equal(await activate.count(), 0)
    await check.click()
    await relay.getByText(/其他区域/).waitFor()
    await relay.getByText(/由产品侧判断/).waitFor()
    assert.equal(await relay.getByText(/RELAY_DONE/).count(), 0)
    assert.equal(await activate.isDisabled(), false)
    await activate.click()
    await page.getByText(/已启用转询/).waitFor()
    const pause = page.getByRole('button', { name: '关闭转询', exact: true })
    await pause.click()
    await page.getByText(/已暂停全部来源/).waitFor()
    const changes = await page.evaluate(() => window.workspaceFixture.calls.filter(call => /\/(enable|pause)$/.test(call.path)))
    assert.deepEqual(changes, [
      { path: targets + '/key/enable', body: {
        revision: 4, confirmation_token: 'preview-4', enable: true,
      } },
      { path: targets + '/key/pause', body: { revision: 5 } },
    ])
    // A membership change between preview and activation must invalidate the grant.
    await check.click()
    await activate.click()
    await relay.getByText(/配置或身份已变化/).waitFor()
    assert.equal(await activate.count(), 0)
    assert.equal(await pause.count(), 0)
    assert.equal(await check.isDisabled(), true)
    await relay.getByText('重新读取').click()
    await check.waitFor()
    assert.equal(await activate.count(), 0)
    const reuse = relay.getByLabel('子区复用')
    assert.equal(await reuse.inputValue(), 'auto')
    await reuse.selectOption('fresh')
    await relay.getByText('从能力说明导入').click()
    await relay.getByRole('button', { name: '复制采集提示词' }).waitFor()
    const documentText = relay.getByLabel(/粘贴 CAPABILITIES/)
    const previewProfile = relay.getByRole('button', { name: '预览内容' })
    const applyProfile = relay.getByRole('button', { name: '填入空白项' })
    await documentText.fill('invalid')
    await previewProfile.click()
    await relay.getByText(/无法预览/).waitFor()
    await documentText.fill('# Other')
    await previewProfile.click()
    await applyProfile.waitFor()
    await documentText.fill('# Other product')
    assert.equal(await applyProfile.count(), 0)
    await previewProfile.click()
    if (process.env.OCTO_REVIEW_SCREENSHOTS) {
      await relay.locator('summary').first().evaluate(el => el.scrollIntoView({ block: 'start' }))
      await page.locator('.t-dialog:visible').last().screenshot({ path: resolve(process.env.OCTO_REVIEW_SCREENSHOTS, 'import.png') })
    }
    await relay.getByText('采用此项', { exact: true }).first().waitFor()
    await applyProfile.click()
    assert.equal(await relay.getByLabel('产品名称').inputValue(), 'Edited')
    assert.equal(await relay.getByLabel('负责范围').inputValue(), 'Example dashboard')
    assert.equal(await relay.getByLabel(/业务背景/).inputValue(), 'Advertising reports')
    assert.equal(await reuse.inputValue(), 'fresh')
    assert.equal(await check.isDisabled(), true)
    await relay.getByLabel(/其他 1 个区域/).check()
    const terms = relay.getByLabel(/答偏关键词/)
    assert.equal(await terms.inputValue(), 'Project board')
    for (const bad of ['A', 'AA\naa', 'x'.repeat(41), Array.from({ length: 11 }, (_, i) => 'X' + i).join('\n')]) {
      await terms.fill(bad)
      assert.equal(await save.isDisabled(), true)
    }
    await terms.fill('Project board\n账号密码')
    await page.getByText(/第 2 项含敏感内容/).waitFor()
    assert.equal(await save.isDisabled(), true)
    if (process.env.OCTO_REVIEW_SCREENSHOTS) await page.locator('.t-dialog:visible').last().screenshot({ path: resolve(process.env.OCTO_REVIEW_SCREENSHOTS, 'external.png') })
    await terms.fill('Project board\nTask list')
    await relay.getByLabel(/业务背景/).fill('blocked')
    await save.click()
    await page.getByText(/第 1 项含敏感内容/).waitFor()
    assert.equal(await relay.getByLabel('产品别名').inputValue(), 'Dashboard')
    await relay.getByLabel(/业务背景/).fill('Advertising reports')
    await save.click()
    await page.getByText('草稿已保存，未启用。').waitFor()
    const lastRule = await page.evaluate(() => window.workspaceFixture.calls.at(-1).body.rule)
    assert.deepEqual(lastRule, { ...relayWrites[4].body.rule, reuse_policy: 'fresh',
      business_context: 'Advertising reports', answer_exclusions: ['Project board', 'Task list'],
      aliases: ['Dashboard'], exclusions: ['Shipping'], positive_examples: ['Filter by date?'] })
    await check.click()
    await relay.getByText(/Advertising reports/).waitFor()
    assert.equal(await activate.isDisabled(), false)
    await activate.click()
    await page.getByText(/已启用转询/).waitFor()
    assert.deepEqual(await page.evaluate(() => window.workspaceFixture.calls.at(-1).body), {
      revision: 7, confirmation_token: 'preview-6', enable: true,
    })
    await page.locator('.t-dialog').getByText('关闭', { exact: true }).click()
    await relay.waitFor({ state: 'detached' })
    await page.getByRole('link', { name: '外部专家' }).click()
    await expectWorkspace('/platform/channels/octo?view=experts', '.experts')
    const center = page.locator('.experts')
    const row = center.locator('tr').filter({ hasText: 'Edited' })
    await row.getByText(/2 个区域 · 2 个智能体/).waitFor()
    await center.getByText('Another').waitFor()
    assert.equal(await page.locator('.operations-navigation [aria-current=page]').count(), 1)
    const expertWrites = () => page.evaluate(() => window.workspaceFixture.calls.filter(v => v.path))
    const count = (await expertWrites()).length
    await row.getByText('运行记录').click()
    await page.getByText('75.0%').waitFor()
    await page.locator('.t-dialog').getByText('关闭', { exact: true }).click()
    await row.getByText('模拟匹配').click()
    const simulation = page.locator('.simulation')
    await simulation.getByPlaceholder('输入模拟问题').fill('Example?')
    const areaSelect = simulation.locator('select').first()
    await areaSelect.selectOption('extra')
    await simulation.getByText(/不在专家的来源范围/).waitFor()
    assert.equal(await simulation.getByRole('button', { name: '模拟匹配' }).isDisabled(), true)
    await areaSelect.selectOption('other')
    await simulation.getByRole('button', { name: '模拟匹配' }).click()
    await simulation.getByText(/匹配此规则 · 产品别名/).waitFor()
    await simulation.getByText(/拟选用 · Edited v8/).waitFor()
    await simulation.getByText(/未核实实际调用权限/).waitFor()
    if (process.env.OCTO_REVIEW_SCREENSHOTS) await page.locator('.t-dialog:visible').last().screenshot({ path: resolve(process.env.OCTO_REVIEW_SCREENSHOTS, 'comparison.png') })
    assert.deepEqual((await expertWrites()).slice(count), [{ path: targets + '/key/preview',
      body: { scope_id: 'other', role: 'member', question: 'Example?' } }])
    await simulation.getByPlaceholder('输入模拟问题').fill('Two questions')
    assert.equal(await simulation.getByText(/匹配此规则 · 产品别名/).count(), 0)
    assert.equal(await simulation.getByText(/拟选用/).count(), 0)
    await simulation.getByRole('button', { name: '模拟匹配' }).click()
    await simulation.getByText('问题包含多个请求，请拆开后分别模拟。').waitFor()
    assert.deepEqual((await expertWrites()).slice(count).map(v => v.path), [targets + '/key/preview', targets + '/key/preview'])
    await page.locator('.t-dialog').getByText('关闭', { exact: true }).click()
    await row.getByText('配置', { exact: true }).click()
    await relay.getByLabel(/确认变更将影响/).waitFor()
    await relay.getByText(/历史版本/).click()
    await relay.getByLabel('选择已批准版本').selectOption('4')
    await relay.getByText(/Example dashboard → Report examples/).waitFor()
    if (process.env.OCTO_REVIEW_SCREENSHOTS) await page.locator('.t-dialog:visible').last().screenshot({ path: resolve(process.env.OCTO_REVIEW_SCREENSHOTS, 'history.png') })
    await relay.getByText('填入草稿').click()
    assert.equal(await relay.getByLabel('负责范围').inputValue(), 'Report examples')
    assert.equal(await relay.getByLabel('普通成员').isChecked(), false)
    assert.equal(await relay.getByLabel('转询策略').inputValue(), 'auto')
    assert.equal((await expertWrites()).length, count + 2)
    await relay.locator('.t-select__wrap').click()
    await page.locator('.t-select-option').filter({ hasText: 'Fixture extra' }).click()
    await relay.getByText('哪些人可以发起转询').click()
    const replace = page.getByRole('button', { name: '核对变更' })
    assert.equal(await replace.isDisabled(), true)
    await relay.getByLabel(/确认变更将影响/).check()
    await replace.click()
    await relay.getByText(/确认启用前/).waitFor()
    const candidate = (await expertWrites()).at(-1).body.candidate_rule
    assert.deepEqual(candidate.scope_ids, ['other', 'area', 'extra'])
    await activate.click()
    await page.getByText(/已启用转询/).waitFor()
    assert.deepEqual((await expertWrites()).at(-1).body.candidate_rule, candidate)
    await page.locator('.t-dialog').getByText('关闭', { exact: true }).click()
    await row.getByText(/3 个区域/).waitFor()
    await center.getByText(/新增专家/).click()
    await relay.getByLabel('发问连接').waitFor()
    await relay.locator('.t-select__wrap').click()
    await page.locator('.t-select-option').filter({ hasText: 'Fixture extra' }).click()
    await relay.getByText('哪些人可以发起转询').click()
    await relay.getByLabel('转询专用群').selectOption('dedicated')
    await relay.getByLabel('群内产品 Bot').selectOption('alternate')
    if (process.env.OCTO_REVIEW_SCREENSHOTS) await page.locator('.t-dialog:visible').last().screenshot({ path: resolve(process.env.OCTO_REVIEW_SCREENSHOTS, 'step1.png') })
    await page.getByRole('button', { name: '填写能力' }).click()
    assert.equal(await relay.getByLabel('产品名称').inputValue(), '')
    await relay.getByLabel('产品名称').fill('Synthetic')
    await relay.getByLabel('负责范围').fill('Report examples')
    await relay.getByText('高级设置（可选）').click()
    await relay.getByLabel(/业务背景/).fill('blocked')
    const saveAndCheck = page.getByRole('button', { name: '保存并核对范围' })
    const start = (await expertWrites()).length
    await saveAndCheck.click()
    await page.getByText(/第 1 项含敏感内容/).waitFor()
    assert.equal(await relay.getByLabel('产品名称').inputValue(), 'Synthetic')
    await relay.getByLabel(/业务背景/).fill('Reporting')
    await saveAndCheck.click()
    await activate.waitFor()
    assert.equal(await activate.isDisabled(), false)
    assert.deepEqual((await expertWrites()).slice(start).map(v => v.path),
      [targets, targets + '/key/rule', targets + '/key/rule', targets + '/key/preflight'])
    if (process.env.OCTO_REVIEW_SCREENSHOTS) await page.locator('.t-dialog:visible').last().screenshot({ path: resolve(process.env.OCTO_REVIEW_SCREENSHOTS, 'step3.png') })
    await page.evaluate(() => { window.workspaceFixture.auth.effectiveTenantId = 2 })
    await relay.waitFor({ state: 'detached' })
    await page.evaluate(() => { window.workspaceFixture.auth.effectiveTenantId = 1 })
    await page.evaluate(() => window.workspaceFixture.ui.openSettings())
    await modal.getByText('IM 集成', { exact: true }).click()
    await expectWorkspace('/platform/channels', '.im-panel')
    await page.evaluate(() => window.workspaceFixture.ui.openSettings('octo'))
    await expectWorkspace('/platform/channels/octo', 'text=查找已接入的群或 Bot')
    await page.getByRole('link', { name: '机器人', exact: true }).click()
    const card = page.locator('.channel-card').filter({ hasText: 'Sender' })
    await card.getByText('已启用').waitFor()
    await card.getByText('正在重连').waitFor()
    await card.getByText('运行记录').click()
    await expectWorkspace('/platform/channels?view=records&channel=channel', '.channel-records')
    const original = page.getByRole('link', { name: '查看原会话' })
    await original.waitFor()
    assert.equal(await original.count(), 1)
    assert.match(await original.getAttribute('href'), /chat\/permitted/)
    await page.reload()
    await original.waitFor()
    await page.getByRole('link', { name: '机器人', exact: true }).click()
    await card.getByText('服务范围').click()
    await expectWorkspace('/platform/channels/octo?account=account', 'text=查看群 ›')
    await page.getByText('查看群 ›').click()
    await page.getByRole('button', { name: 'Support' }).click()
    await page.locator('td').filter({ hasText: '继承主群查询' }).waitFor()
    await page.getByText('配置 ›', { exact: true }).click()
    await page.getByText(/另有 2 个来自主群/).waitFor()
    await page.getByText('平台信息与角色核对').click()
    const userId = page.locator('.role-input input')
    await userId.fill('member')
    await page.getByText('查看实际权限').click()
    await page.getByText(/可查询 3 个知识库/).waitFor()
    assert.deepEqual((await expertWrites()).at(-1), { path: '/api/v1/im-channels/by-scope/octo-permissions',
      body: { scope_id: 'child', uid: 'member' } })
    await userId.fill('changed')
    await page.getByText(/可查询 3 个知识库/).waitFor({ state: 'detached' })
    await page.getByText('编辑配置').click()
    await page.locator('tr').filter({ hasText: 'kb3' }).getByLabel('直接绑定').uncheck()
    await page.getByRole('button', { name: '预览变更' }).click()
    await page.getByText('重新读取并保留改动').click()
    await page.locator('tr').filter({ hasText: 'kb1' }).locator('input[type=checkbox]:checked').waitFor()
    await page.getByRole('button', { name: '预览变更' }).click()
    await page.getByText(/本区直接绑定.*未开放查询/).waitFor()
    const refreshed = (await expertWrites()).at(-1).body
    assert.equal(refreshed.revision, 'fresh')
    assert.deepEqual(refreshed.configuration.manage_ids, ['kb1'])
    assert.deepEqual(refreshed.configuration.query_ids, [])
    await page.getByRole('button', { name: '取消', exact: true }).click()
    await page.getByText('取消编辑').click()
    await page.getByText('切换 Bot').click()
    await page.getByText('Other', { exact: true }).waitFor()
    await page.getByText('Support · Bot 配置对照').waitFor()
    await page.setViewportSize({ width: 390, height: 820 })
    await page.getByText(/选择其他区域/).click()
    await page.getByRole('button', { name: '主群', exact: true }).click()
    await page.getByText('主群 · Bot 配置对照').waitFor()
    await page.setViewportSize({ width: 1400, height: 900 })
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
    const wikiURL = '/platform/settings?section=system-global&panel=wiki'
    await page.goto(origin + wikiURL)
    const wiki = page.locator('.system-settings [data-section="wiki"][aria-selected="true"]')
    await wiki.waitFor()
    assert.equal(await wiki.count(), 1)
    await page.reload()
    await wiki.waitFor()
    await page.locator('.system-settings [data-section="runtime"]').click()
    await page.locator('.system-settings [data-section="wiki"]').click()
    const limit = page.locator('.system-settings input').first()
    await limit.fill('1048576')
    await limit.press('Tab')
    await page.waitForFunction(() => window.workspaceFixture.calls.some(c =>
      c.path?.endsWith('/wiki.rewrite_max_input_bytes') && c.body.value === 1048576))
    await page.locator('.system-settings .t-switch').first().click()
    await page.waitForFunction(() => window.workspaceFixture.calls.some(c =>
      c.path?.endsWith('/wiki.rewrite_auto_batch') && c.body.value === true))
    assert.deepEqual(errors, [])
  } finally {
    await browser?.close()
    await server.close()
  }
})
