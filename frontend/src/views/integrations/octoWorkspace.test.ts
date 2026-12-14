import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import { reactive } from 'vue'
import * as webOwner from '../../api/agent/webOwner'
import * as deploymentCapabilities from '../../config/deploymentCapabilities'
import * as integrations from '../../config/integrations'
import * as knowledgeOperationsRoute from '../../config/knowledgeOperationsRoute'
import * as settingsAccess from '../../config/settingsAccess'
import * as settingsRoute from '../../config/settingsRoute'
import * as toolbox from '../../config/toolbox'
import * as skillTarget from '../../utils/skillTarget'
import * as operationsScope from './ops/useOctoOpsScope'
import { fixture, flush } from '../../test-utils/vueFixture.ts'

function settingsFixture(t: TestContext) {
  const f = fixture(t)
  const pushes: unknown[] = []
  const routes = reactive(new Set(['octoGroups', 'knowledgeChannels']))
  const route = { path: '/platform/chat/current', query: { agentId: 'unrelated', view: 'issues', tab: 'embed' } }
  const auth = reactive({
    currentTenantRole: 'admin',
    canAccessAllTenants: false,
    hasRole(min: string) {
      const roles = ['viewer', 'contributor', 'admin', 'owner']
      return roles.indexOf(this.currentTenantRole) >= roles.indexOf(min)
    },
  })
  const deployment = reactive({
    loaded: true,
    im: true,
    capabilities: { 'settings.sandbox': true },
    isSupported(key: string) { return key !== 'integrations.im' || this.im },
  })
  const ui = reactive({
    showSettingsModal: true,
    settingsInitialSection: '',
    closeSettings() { this.showSettingsModal = false; this.settingsInitialSection = '' },
  })
  const { vm } = f.component(new URL('../settings/Settings.vue', import.meta.url), {
    'vue-router': { useRoute: () => route, useRouter: () => ({ hasRoute: (name: string) => routes.has(name), push: (value: unknown) => pushes.push(value) }) },
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key, te: () => true }) },
    'tdesign-vue-next': { MessagePlugin: { warning: assert.fail } },
    '@/stores/auth': { useAuthStore: () => auth },
    '@/stores/ui': { useUIStore: () => ui },
    '@/stores/deploymentCapabilities': { useDeploymentCapabilitiesStore: () => deployment },
    '@/composables/useModalShell': { useModalShell: () => ({}) },
    '@/composables/useAssistantPageContext': { useAssistantPageContext() {} },
    '@/config/deploymentCapabilities': deploymentCapabilities,
    '@/config/integrations': integrations,
    '@/config/knowledgeOperationsRoute': knowledgeOperationsRoute,
    '@/config/settingsAccess': settingsAccess,
    '@/config/settingsRoute': settingsRoute,
    '@/config/toolbox': toolbox,
    '@/utils/skillTarget': skillTarget,
  })
  return { vm, auth, deployment, routes, ui, pushes, window: f.window }
}

test('the full settings sidebar hides both channel shortcuts unless role and IM deployment allow them', async t => {
  const { vm, auth, deployment, routes } = settingsFixture(t)
  const visible = () => Array.from(vm.navItems, (item: { key: string }) => item.key)
    .filter(key => key === 'integration-im' || key === 'integration-octo')
  for (const role of ['viewer', 'contributor', 'admin', 'owner']) {
    auth.currentTenantRole = role
    await flush()
    assert.deepEqual(visible(), role === 'admin' || role === 'owner' ? ['integration-octo', 'integration-im'] : [])
  }
  auth.currentTenantRole = 'viewer'
  auth.canAccessAllTenants = true
  assert.deepEqual(visible(), ['integration-octo', 'integration-im'])
  routes.delete('octoGroups')
  assert.deepEqual(visible(), ['integration-im'])
  routes.delete('knowledgeChannels')
  assert.deepEqual(visible(), [])
  routes.add('octoGroups')
  routes.add('knowledgeChannels')
  deployment.im = false
  assert.deepEqual(visible(), [])
  assert.ok(vm.navItems.some((item: { key: string }) => item.key === 'integration-embed'))
})

test('clicks, initial shortcuts and settings-nav close an overlay without rendering a second panel', async t => {
  const { vm, ui, pushes, window } = settingsFixture(t)
  vm.handleNavClick({ key: 'integration-octo' })
  assert.equal(ui.showSettingsModal, false)
  assert.deepEqual(pushes.pop(), { name: 'octoGroups', query: {} })
  ui.showSettingsModal = true
  ui.settingsInitialSection = 'integrations'
  await flush()
  assert.equal(ui.showSettingsModal, false)
  assert.deepEqual(pushes.pop(), { name: 'knowledgeChannels', query: {} })
  ui.showSettingsModal = true
  window.dispatchEvent(new CustomEvent('settings-nav', { detail: { section: 'integrations', tab: 'octo', scope: 'group' } }))
  assert.deepEqual(pushes.pop(), { name: 'octoGroups', query: { scope: 'group' } })
  assert.equal(ui.showSettingsModal, false)
  assert.equal(vm.currentSection, 'general')
  assert.equal(pushes.length, 0)
  const section = readFileSync(new URL('./IntegrationSettingsSection.vue', import.meta.url), 'utf8')
  assert.doesNotMatch(section, /OctoBusinessPanel|OctoScopePanel|IMChannelPanel/)
  assert.match(section, /AgentEmbedChannelPanel/)
})

test('selected tenant changes clear the workspace filter and group before the new panels mount', async t => {
  const f = fixture(t)
  const auth = reactive({ currentTenantId: 1, effectiveTenantId: 1 })
  const route = reactive({ name: 'octoGroups', query: { agentId: 'agent', scope: 'group', other: 'keep' } })
  const replacements: unknown[] = []
  const { vm } = f.component(new URL('./OctoWorkspace.vue', import.meta.url), {
    'vue-router': { useRoute: () => route, useRouter: () => ({ replace: (value: unknown) => replacements.push(value) }) },
    '@/stores/auth': { useAuthStore: () => auth },
    '@/utils/docsUrl': { docsUrl: () => '' },
    '@/composables/useAssistantPageContext': { useAssistantPageContext() {} },
  })
  assert.equal(vm.workspaceKey, '1')
  assert.equal(vm.initialScopeId, 'group')
  assert.equal(vm.filterAgentId, 'agent')
  auth.effectiveTenantId = 7
  await flush()
  assert.equal(vm.workspaceKey, '7')
  assert.equal(vm.initialScopeId, '')
  assert.equal(vm.filterAgentId, '')
  assert.deepEqual(JSON.parse(JSON.stringify(replacements)), [{ query: { other: 'keep' } }])
  route.query.scope = 'new-group'
  await flush()
  assert.equal(vm.initialScopeId, 'new-group')
})

test('the IM panel uses the effective tenant and ignores an edit completing after a workspace switch', async t => {
  const f = fixture(t)
  const auth = reactive({ currentTenantId: 1, effectiveTenantId: 7 })
  const channel = { id: 'channel', agent_id: 'agent', platform: 'octo' }
  const resources = {
    rawKnowledgeBases: [{ id: 'home', tenant_id: 1 }, { id: 'active', tenant_id: 7 }],
    agents: [], ensureAgents() {}, ensureKnowledgeBases() {},
  }
  let resolve!: (data: unknown) => void
  const { vm } = f.component(new URL('../../components/IMChannelPanel.vue', import.meta.url), {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'tdesign-vue-next': { MessagePlugin: { error: assert.fail } },
    '@/stores/auth': { useAuthStore: () => auth },
    '@/stores/chatResources': { useChatResourcesStore: () => resources },
    '@/api/agent': {
      listAllIMChannels: async () => ({ data: [channel] }),
      listIMChannels: () => new Promise(done => { resolve = done }),
    },
    '@/api/agent/webOwner': webOwner,
    '@/api/octo': {},
    '@/utils/clipboard': {},
    '@/utils/optionalString': {},
    '@/utils/api-base': {},
    ...Object.fromEntries(['wecom', 'feishu', 'lark', 'slack', 'telegram', 'dingtalk', 'mattermost', 'wechat', 'yunzhijia']
      .map(icon => ['@/assets/img/im/' + icon + '.svg', {}])),
    '@/assets/img/im/qqbot.png': {},
  })
  await flush()
  assert.deepEqual(Array.from(vm.octoKnowledgeBases, (item: { id: string }) => item.id), ['active'])
  const opening = vm.editChannel(channel)
  auth.effectiveTenantId = 8
  resolve({ data: [channel] })
  await opening
  assert.equal(vm.showCreateDialog, false)
  assert.equal(vm.editingChannel, null)
})

test('operations clears cached filters, drafts, and stale metadata across selected tenants', async t => {
  const f = fixture(t)
  const auth = reactive({ currentTenantId: 1, effectiveTenantId: 1 })
  const route = reactive({ name: 'knowledgeIssues', query: { kbId: 'first', schedule_id: 'old', tab: 'history' } })
  const replacements: unknown[] = []
  const notices: string[] = []
  let oldMetadata!: (result: unknown) => void
  let finishIssue!: (result: unknown) => void
  let registrations = 0
  const { opsScope } = operationsScope
  const { vm } = f.component(new URL('./OctoIssuesPage.vue', import.meta.url), {
    './ops/useOctoOpsScope': operationsScope,
    'vue-router': {
      useRoute: () => route,
      useRouter: () => ({ replace: (value: unknown) => replacements.push(value), push: assert.fail }),
    },
    'tdesign-vue-next': { MessagePlugin: {
      success: (message: string) => notices.push(message),
      warning: (message: string) => notices.push(message),
      error: (message: string) => notices.push(message),
    } },
    '@/stores/auth': { useAuthStore: () => auth },
    '@/api/agent': { listAllIMChannels: async () => ({ data: [] }) },
    '@/api/knowledge-base': {
      listKnowledgeBases: () => auth.effectiveTenantId === 1
        ? new Promise(done => { oldMetadata = done })
        : Promise.resolve({ data: [{ id: 'kb-' + auth.effectiveTenantId, name: 'Fixture' }] }),
    },
    '@/api/octo': { listScopes: async () => ({ data: [] }) },
    '@/api/octo-business': {
      workbenchSummary: async () => ({ data: { kpis: {}, open_issues: 3 } }),
      listAllReportRuns: async () => ({ data: [] }),
      createConsoleIssue: () => { registrations++; return new Promise(done => { finishIssue = done }) },
    },
  })
  assert.equal(opsScope.lockedKbId, 'first')
  opsScope.keyword = 'previous'
  auth.effectiveTenantId = 2
  await flush()
  oldMetadata({ data: [{ id: 'first', name: 'Original' }] })
  await flush()
  assert.equal(opsScope.keyword, '')
  assert.equal(opsScope.lockedKbId, '')
  assert.equal(vm.kbs[0].id, 'kb-2')
  assert.equal(vm.counts.openIssues, 3)
  assert.deepEqual(JSON.parse(JSON.stringify(replacements)), [{ query: { tab: 'history' } }])
  vm.openNewIssue()
  vm.manualForm.title = 'Draft'
  const registration = vm.submitManualIssue()
  await vm.submitManualIssue()
  assert.equal(registrations, 1)
  auth.effectiveTenantId = 3
  assert.equal(vm.newIssueOpen, false)
  assert.equal(vm.manualForm.title, '')
  assert.equal(vm.kbs.length, 0)
  assert.equal(vm.counts.openIssues, 0)
  finishIssue({ data: { id: 'old' } })
  await registration
  await flush()
  assert.equal(vm.kbs[0].id, 'kb-3')
  assert.deepEqual(notices, [])
})
