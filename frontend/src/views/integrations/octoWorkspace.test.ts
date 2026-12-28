import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import { reactive } from 'vue'
import { createI18n } from 'vue-i18n'
import { LOCALE_BUNDLES, type LocaleName } from '../../i18n/localeKeyAudit'
import { channelLabels } from '../../i18n/locales/channelLabels'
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
  const auth = reactive({ currentTenantId: 1, effectiveTenantId: 7, hasRole: (role: string) => role === 'admin' })
  const channel = { id: 'channel', agent_id: 'agent', platform: 'octo' }
  const resources = {
    rawKnowledgeBases: [{ id: 'home', tenant_id: 1 }, { id: 'active', tenant_id: 7 }],
    agents: [], ensureAgents() {}, ensureKnowledgeBases() {},
  }
  let resolve!: (data: unknown) => void
  const { global } = createI18n({ legacy: false, locale: 'zh-CN', messages: LOCALE_BUNDLES })
  const { vm } = f.component(new URL('../../components/IMChannelPanel.vue', import.meta.url), {
    'vue-i18n': { useI18n: () => global },
    'tdesign-vue-next': { MessagePlugin: { error: assert.fail } },
    '@/stores/auth': { useAuthStore: () => auth },
    '@/stores/chatResources': { useChatResourcesStore: () => resources },
    '@/api/agent': {
      listAllIMChannels: async () => ({ data: [channel] }),
      listIMChannels: () => new Promise(done => { resolve = done }),
    },
    '@/api/chat/collaboration': {
      getCollaborationPolicy: async () => ({ data: { revision: '', view: {} } }),
      previewCollaborationPolicy: async () => ({ data: { revision: '', view: {} } }),
    },
    '@/utils/collaborationPolicy': { sameEffectivePolicy: () => true },
    '@/api/agent/webOwner': webOwner,
    '@/api/octo': {},
    '@/utils/clipboard': {},
    '@/utils/optionalString': {},
    '@/utils/api-base': {},
    ...Object.fromEntries(['wecom', 'feishu', 'lark']
      .map(icon => ['@/assets/img/im/' + icon + '.svg', {}])),
  })
  await flush()
  assert.equal(vm.formData.platform, 'octo')
  assert.deepEqual(Array.from(vm.platformOptions, (option: { value: string }) => option.value),
    ['octo', 'wecom', 'feishu', 'lark'])
  const panel = readFileSync(new URL('../../components/IMChannelPanel.vue', import.meta.url), 'utf8')
  assert.match(panel, /class="channel-platform">\s*{{ platformLabel\(channel.platform\) }}/)
  assert.match(panel, /<t-popconfirm :content="deleteConfirmation\(channel.platform\)"/)
  for (const platform of ['slack', 'wechat', 'legacy_unknown']) {
    const label = platform === 'legacy_unknown' ? platform : global.t('agentEditor.im.' + platform)
    assert.equal(vm.platformLabel(platform), label)
    assert.ok(vm.deleteConfirmation(platform).includes(label))
    await vm.editChannel({ ...channel, name: 'Same name', platform })
    assert.equal(vm.showCreateDialog, false)
  }
  assert.notEqual(vm.deleteConfirmation('slack'), vm.deleteConfirmation('wechat'))
  assert.equal(vm.deleteConfirmation('octo'), global.t('agentEditor.im.deleteConfirm'))
  vm.openCreate()
  assert.equal(vm.formData.platform, 'octo')
  assert.equal(vm.formData.output_mode, 'full')
  assert.equal(vm.editingEnabled, false)
  vm.showCreateDialog = false
  vm.resetForm()
  assert.equal(vm.octoTeamDraft, null)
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

test('channel records switch all six languages in place and discard late events from another workspace', async t => {
  const f = fixture(t)
  const auth = reactive({ effectiveTenantId: 1 })
  const { global } = createI18n({ legacy: false, locale: 'zh-CN', fallbackLocale: false, messages: LOCALE_BUNDLES })
  let requests = 0
  let finish!: (result: unknown) => void
  const { vm } = f.component(new URL('./OctoChannelEvents.vue', import.meta.url), {
    'vue-i18n': { useI18n: () => global },
    'tdesign-vue-next': { Drawer: {} },
    '@/stores/auth': { useAuthStore: () => auth },
    '@/api/octo': { channelEvents: () => {
      requests++
      return new Promise(resolve => { finish = resolve })
    } },
  }, { channelId: 'test', channelName: 'Bot', inline: true })
  assert.equal(vm.eventLabel('ignored'), '权限变更，未发送')
  assert.equal(vm.eventLabel('future_code'), 'future_code')
  assert.equal(vm.eventLabel(), '—')
  const timestamp = '2026-06-05T04:03:02Z'
  for (const language of Object.keys(LOCALE_BUNDLES) as LocaleName[]) {
    global.locale.value = language
    const labels = channelLabels[language]
    for (const key of Object.keys(labels)) assert.ok(global.te('octoWorkspace.channels.' + key, language))
    assert.equal(vm.columns[0].title, labels.state)
    assert.equal(vm.drawerProps.header, 'Bot · ' + labels.events)
    assert.equal(vm.eventLabel('delivered'), labels.delivered)
    assert.equal(vm.eventLabel('authorization_changed'), labels.authorization_changed)
    assert.equal(vm.eventTime(timestamp), new Date(timestamp).toLocaleString(language))
  }
  assert.equal(requests, 1)
  auth.effectiveTenantId = 2
  await flush()
  finish({ data: [{ message_id: 'old', session_id: 'previous' }] })
  await flush()
  assert.equal(vm.rows.length, 0)
  assert.equal(vm.loading, false)
})

test('private access warnings and preview tools follow the current locale without changing the policy', t => {
  const f = fixture(t)
  const { global } = createI18n({ legacy: false, locale: 'zh-CN', fallbackLocale: false, messages: LOCALE_BUNDLES })
  const policy = {
    mode: 'allowlist', allowed_uids: ['one', 'two'], blocked_uids: ['two'], knowledge_base_ids: ['missing'],
    tools: { allow_file_delivery: false, allow_sandbox_shell: true, allow_sandbox_skills: false, allow_generated_files: false },
  }
  const { vm } = f.component(new URL('../../components/OctoPrivateAccess.vue', import.meta.url), {
    'vue-i18n': { useI18n: () => global },
  }, { modelValue: policy, knowledgeBases: [], preview: { policy }, busy: false })
  assert.equal(vm.summary(policy), '白名单 1 个可用 · 黑名单 1 个 · 1 个知识库')
  for (const language of Object.keys(LOCALE_BUNDLES) as LocaleName[]) {
    global.locale.value = language
    const labels = channelLabels[language]
    assert.equal(vm.modes[1].label, labels.dmCreator)
    assert.equal(vm.reasons.friend_unavailable, labels.dmFriendFailed)
    assert.equal(vm.shownTools[0], labels.shell)
    assert.equal(vm.knowledgeOptions[0].label, labels.dmMissing.replace('{id}', 'missing'))
    assert.equal(vm.overlap, 1)
  }
  assert.deepEqual(policy.knowledge_base_ids, ['missing'])
  assert.equal(vm.baseNames(['actual']), 'actual')
  assert.equal(vm.baseNames([]), '—')
})
