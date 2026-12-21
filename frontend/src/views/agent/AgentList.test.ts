import assert from 'node:assert/strict'
import test, { type TestContext } from 'node:test'
import * as vue from 'vue'
import * as sorting from '../../utils/resourceSorting.ts'
import { change, fixture, flush } from '../../test-utils/vueFixture.ts'

function setup(t: TestContext, initialScope = 'all') {
  const f = fixture(t)
  const permission = vue.reactive({ contributor: true, pageAccess: true })
  const sharedAgents = vue.reactive<{ agent: { id: string }; permission: string; source_tenant_id: number }[]>([])
  const pins = { favorites: vue.ref<{ type: string; id: string }[]>([]), recents: vue.ref<{ type: string; id: string }[]>([]) }
  const fetchAgentsForList = t.mock.fn(async (_params: unknown, _force: boolean) => ({
    data: [{ id: 'agent', name: 'Updated agent' }], disabled_own_agent_ids: [],
  }))
  const listOrganizationSharedAgents = t.mock.fn(async (_orgId: string) => ({
    success: true, data: [{ agent: { id: 'shared-agent' } }],
  }))
  const page = f.component(new URL('./AgentList.vue', import.meta.url), {
    'vue-router': { useRoute: () => ({ query: {} }), useRouter: () => ({}) },
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'tdesign-vue-next': { MessagePlugin: {} },
    '@/stores/auth': { useAuthStore: () => ({ hasRole: (role: string) => role === 'contributor' && permission.contributor }) },
    '@/stores/ui': { useUIStore: () => ({}) },
    '@/stores/organization': { useOrganizationStore: () => ({
      sharedAgents, async fetchOrganizations() {}, async fetchSharedAgents() {},
    }) },
    '@/stores/chatResources': { useChatResourcesStore: () => ({ fetchAgentsForList }) },
    '@/stores/settings': { useSettingsStore: () => ({}) },
    '@/stores/menu': { useMenuStore: () => ({}) },
    '@/components/settings/useConfirmDelete': { useConfirmDelete: () => ({}) },
    '@/composables/useTenantModelReadiness': { useTenantModelReadiness: () => ({ loaded: vue.ref(true), isReadyForAgent: vue.ref(true) }) },
    '@/composables/useListUrlState': { useListUrlState: () => ({ scope: vue.ref(initialScope), creator: vue.ref('all'), query: vue.ref('') }) },
    '@/composables/useResourcePins': { useResourcePins: () => pins },
    '@/composables/useAssistantPageContext': { useAssistantPageContext() {} },
    '@/stores/assistant': { useAssistantStore: () => permission },
    '@/api/agent': {}, '@/api/chat/index': {}, '@/api/organization': { listOrganizationSharedAgents },
    '@/config/contextualGuides': { markContextualGuideDone() {} }, '@/config/settingsRoute': {},
    '@/utils/resourceListSearch': {}, '@/utils/card-list-badge': {}, '@/utils/resourceSorting': sorting,
  })
  return { ...f, ...page, fetchAgentsForList, listOrganizationSharedAgents, permission, sharedAgents, pins }
}

test('reserved scopes do not request organization agents on mount or selection changes', async t => {
  for (const scope of ['all', 'mine', 'shared', 'favorites', 'recents', '']) {
    await t.test(scope || 'empty', async t => {
      const f = setup(t, scope)
      await flush()
      assert.equal(f.listOrganizationSharedAgents.mock.callCount(), 0)
      for (const selection of ['all', 'favorites', 'recents', 'shared', 'mine', '']) {
        f.vm.spaceSelection = selection
        await flush()
        assert.equal(f.listOrganizationSharedAgents.mock.callCount(), 0)
      }
    })
  }
})

test('organization scopes still load agents and clear them when switching to recents', async t => {
  const f = setup(t, 'organization-one')
  await flush()
  assert.equal(f.listOrganizationSharedAgents.mock.callCount(), 1)
  assert.equal(f.listOrganizationSharedAgents.mock.calls[0].arguments[0], 'organization-one')
  assert.equal(f.vm.spaceAgentsList.length, 1)

  f.vm.spaceSelection = 'recents'
  await flush()
  assert.equal(f.listOrganizationSharedAgents.mock.callCount(), 1)
  assert.equal(f.vm.spaceAgentsList.length, 0)

  f.vm.spaceSelection = 'organization-two'
  await flush()
  assert.equal(f.listOrganizationSharedAgents.mock.callCount(), 2)
  assert.equal(f.listOrganizationSharedAgents.mock.calls[1].arguments[0], 'organization-two')
  assert.equal(f.vm.spaceAgentsList.length, 1)
})

test('refreshes the mounted agent list once per burst, ignoring other areas and unmounted pages', async t => {
  const f = setup(t)
  await flush()
  assert.equal(f.fetchAgentsForList.mock.callCount(), 1)
  f.fetchAgentsForList.mock.resetCalls()
  f.emit(change('knowledge.update'))
  t.mock.timers.tick(300)
  assert.equal(f.fetchAgentsForList.mock.callCount(), 0)
  f.emit(change('agent.create'))
  f.emit(change('agent.delete'))
  t.mock.timers.tick(300)
  await flush()
  assert.equal(f.fetchAgentsForList.mock.callCount(), 1)
  assert.equal(f.fetchAgentsForList.mock.calls[0].arguments[1], true)
  assert.equal(f.vm.agents[0].name, 'Updated agent')
  f.close()
  f.emit(change('agent.update'))
  t.mock.timers.tick(300)
  assert.equal(f.fetchAgentsForList.mock.callCount(), 1)
})

test('the assistant create entry opens its own dialog instead of the editor', async t => {
  const f = setup(t)
  await flush()
  assert.equal(f.vm.assistantCreateVisible, false)
  f.vm.assistantCreateVisible = true
  assert.equal(f.vm.assistantCreateVisible, true)
  assert.equal(f.vm.editorVisible, false)
})

test('assistant creation requires both contribution rights and page access', async t => {
  const f = setup(t)
  await flush()
  assert.equal(f.vm.canCreateWithAssistant, true)
  for (const key of ['contributor', 'pageAccess'] as const) {
    f.vm.assistantCreateVisible = true
    f.permission[key] = false
    await flush()
    assert.equal(f.vm.canCreateWithAssistant, false)
    assert.equal(f.vm.assistantCreateVisible, false)
    f.permission[key] = true
    await flush()
    assert.equal(f.vm.canCreateWithAssistant, true)
    assert.equal(f.vm.assistantCreateVisible, false)
  }
})

test('the original create entry opens the configuration form directly', async t => {
  const f = setup(t)
  await flush()
  f.vm.editingAgent = { id: 'previous-agent' }
  f.vm.editorMode = 'edit'
  f.vm.editorInitialSection = 'knowledge'
  f.vm.handleCreateAgent()
  assert.equal(f.vm.editorVisible, true)
  assert.equal(f.vm.editorMode, 'create')
  assert.equal(f.vm.editorInitialSection, 'basic')
  assert.equal(f.vm.editingAgent, null)
})

test('the editor is deferred until first open and retained for reopen', async t => {
  const f = setup(t)
  await flush()
  assert.equal(f.vm.editorRequested, false)
  f.vm.handleCreateAgent()
  await flush()
  assert.equal(f.vm.editorRequested, true)
  f.vm.editorVisible = false
  await flush()
  assert.equal(f.vm.editorRequested, true)
})

test('late refresh and unmount do not replace the latest agent list', async t => {
  const f = setup(t)
  await flush()
  const row = (id: string) => ({ data: [{ id, name: id }], disabled_own_agent_ids: [] })
  let finish!: (response: ReturnType<typeof row>) => void
  f.fetchAgentsForList.mock.mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
  const first = f.vm.fetchList()
  f.fetchAgentsForList.mock.mockImplementationOnce(async () => row('current'))
  await f.vm.fetchList()
  finish(row('stale'))
  await first
  assert.equal(f.vm.agents[0].id, 'current')
  f.fetchAgentsForList.mock.mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
  const last = f.vm.fetchList()
  f.close()
  finish(row('late'))
  await last
  assert.equal(f.vm.agents[0].id, 'current')
})

test('pinned shared agents inherit current permissions, including revocation', async t => {
  const f = setup(t)
  await flush()
  f.sharedAgents.push({ agent: { id: 'shared' }, permission: 'editor', source_tenant_id: 2 })
  for (const collection of [f.pins.recents, f.pins.favorites]) {
    collection.value.push({ type: 'agent', id: 'shared' })
  }
  for (const permission of ['editor', 'viewer']) {
    f.sharedAgents[0].permission = permission
    for (const rows of [f.vm.favoritesAgentList, f.vm.recentsAgentList]) {
      assert.equal(rows[0].permission, permission)
      assert.equal(rows[0].isMine, false)
    }
  }
  f.sharedAgents.splice(0)
  assert.equal(f.vm.favoritesAgentList.length, 0)
  assert.equal(f.vm.recentsAgentList.length, 0)
})
