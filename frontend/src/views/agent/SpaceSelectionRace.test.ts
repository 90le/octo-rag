import assert from 'node:assert/strict'
import test, { type TestContext } from 'node:test'
import * as vue from 'vue'
import { fixture, flush } from '../../test-utils/vueFixture'

const plain = <T>(value: T): T => JSON.parse(JSON.stringify(value))

function deferred<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason: Error) => void
  const promise = new Promise<T>((accept, fail) => { resolve = accept; reject = fail })
  return { promise, resolve, reject }
}

function commonDeps(scopeRef: vue.Ref<string>) {
  return {
    'vue-router': {
      useRoute: () => vue.reactive({ query: {} }),
      useRouter: () => ({ push() {}, replace() {}, hasRoute: () => false }),
    },
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'tdesign-vue-next': {
      MessagePlugin: { success() {}, error() {}, warning() {}, info() {} },
      Icon: {},
    },
    '@/composables/useAssistantPageContext': { useAssistantPageContext() {} },
    '@/stores/auth': {
      useAuthStore: () => ({ hasRole: () => true, user: { id: 'u-1' }, isLiteMode: false }),
    },
    '@/stores/ui': { useUIStore: () => ({ showKBEditorModal: false }) },
    '@/stores/assistant': { useAssistantStore: () => ({ pageAccess: true }) },
    '@/stores/settings': { useSettingsStore: () => ({}) },
    '@/stores/menu': { useMenuStore: () => ({}) },
    '@/stores/organization': {
      useOrganizationStore: () => ({
        sharedAgents: [],
        organizations: [],
        resourceCounts: null,
        fetchOrganizations: async () => {},
        fetchSharedAgents: async () => {},
        sharedKnowledgeBases: [],
        fetchSharedKnowledgeBases: async () => {},
      }),
    },
    '@/stores/chatResources': {
      useChatResourcesStore: () => ({
        fetchAgentsForList: async () => ({ success: true, data: [] }),
        fetchKnowledgeBasesForList: async () => [],
      }),
    },
    '@/api/agent': { deleteAgent: async () => {}, copyAgent: async () => {} },
    '@/api/chat/index': { createSessions: async () => {} },
    '@/composables/useTenantModelReadiness': {
      useTenantModelReadiness: () => ({
        loaded: vue.ref(true),
        isReadyForAgent: vue.ref(true),
        isReadyForDocumentKb: vue.ref(true),
      }),
    },
    '@/composables/useListUrlState': {
      useListUrlState: () => ({ scope: scopeRef, creator: vue.ref('all'), query: vue.ref('') }),
    },
    '@/composables/useResourcePins': {
      useResourcePins: () => ({
        favorites: vue.ref([]),
        recents: vue.ref([]),
        isFavorite: () => false,
        toggleFavorite() {},
        touchRecent() {},
      }),
    },
    '@/components/settings/useConfirmDelete': {
      useConfirmDelete: () => ({ confirmDelete: async () => false }),
    },
    '@/config/contextualGuides': {
      focusAgentEditorSection() {},
      isContextualGuideDone: () => true,
      markContextualGuideDone() {},
    },
    '@/config/settingsRoute': { integrationSectionKey: 'integration' },
    '@/utils/resourceListSearch': { matchesResourceQuery: () => true },
    '@/utils/kbPermission': { permissionCanManageKB: () => true },
    '@/utils/card-list-badge': { shouldShowResourceOriginBadge: () => false },
    '@/utils/resourceSorting': {
      DEFAULT_RESOURCE_SORT: 'updated_desc',
      sortResourcesWithinGroups: (items: any[]) => items,
    },
    '@/utils/index': { formatStringDate: (d: Date) => d.toISOString() },
  }
}

function agentSetup(t: TestContext, initialScope = 'mine') {
  const scope = vue.ref(initialScope)
  let handler: (orgId: string) => Promise<unknown> = async () => ({ success: true, data: [] })
  const api = {
    listOrganizationSharedAgents: t.mock.fn((orgId: string) => handler(orgId)),
  }
  const { vm, close } = fixture(t).component(
    new URL('./AgentList.vue', import.meta.url),
    { ...commonDeps(scope), '@/api/organization': api },
  )
  return {
    vm,
    close,
    scope,
    api,
    setHandler: (fn: (orgId: string) => Promise<unknown>) => { handler = fn },
  }
}

test('a stale space agent response does not overwrite the newly selected space', async (t) => {
  const { vm, scope, api, setHandler } = agentSetup(t)

  // 切到 org-a，请求挂起
  const first = deferred<unknown>()
  setHandler((orgId) => (orgId === 'org-a' ? first.promise : Promise.resolve({
    success: true, data: [{ id: 'agent-b', name: 'B' }],
  })))
  scope.value = 'org-a'
  await flush()
  assert.equal(vm.spaceAgentsLoading, true)

  // 还没返回就切到 org-b
  scope.value = 'org-b'
  await flush()
  await flush()
  assert.deepEqual(plain(vm.spaceAgentsList.map((a: any) => a.id)), ['agent-b'])
  assert.equal(vm.spaceAgentsLoading, false)

  // 旧请求现在才落地：不得覆盖 org-b 的列表，也不得把 loading 打开
  first.resolve({ success: true, data: [{ id: 'agent-a', name: 'A' }] })
  await flush()
  await flush()
  assert.deepEqual(
    plain(vm.spaceAgentsList.map((a: any) => a.id)),
    ['agent-b'],
    'org-a 的迟到响应覆盖了 org-b 的列表',
  )
  assert.equal(vm.spaceAgentsLoading, false)
  assert.equal(api.listOrganizationSharedAgents.mock.callCount(), 2)
})

test('a stale space agent failure does not clear the newly selected space', async (t) => {
  const { vm, scope, setHandler } = agentSetup(t)

  const first = deferred<unknown>()
  setHandler((orgId) => (orgId === 'org-a' ? first.promise : Promise.resolve({
    success: true, data: [{ id: 'agent-b' }],
  })))
  scope.value = 'org-a'
  await flush()

  scope.value = 'org-b'
  await flush()
  await flush()
  assert.deepEqual(plain(vm.spaceAgentsList.map((a: any) => a.id)), ['agent-b'])

  // 旧请求失败：不得清空新列表
  first.reject(new Error('org-a request failed'))
  await flush()
  await flush()
  assert.deepEqual(
    plain(vm.spaceAgentsList.map((a: any) => a.id)),
    ['agent-b'],
    'org-a 的迟到失败清空了 org-b 的列表',
  )
})

test('leaving every space clears the list and the loading flag', async (t) => {
  const { vm, scope, setHandler } = agentSetup(t)

  const pending = deferred<unknown>()
  setHandler(() => pending.promise)
  scope.value = 'recents'
  await flush()
  assert.equal(vm.spaceAgentsList.length, 0)
  assert.equal(vm.spaceAgentsLoading, false)
})

function kbListSetup(t: TestContext) {
  const scope = vue.ref('mine')
  let handler: (orgId: string) => Promise<unknown> = async () => ({ success: true, data: [] })
  const { vm, close } = fixture(t).component(
    new URL('../knowledge/KnowledgeBaseList.vue', import.meta.url),
    {
      ...commonDeps(scope),
      '@/stores/deploymentCapabilities': { useDeploymentCapabilitiesStore: () => ({ isSupported: () => false }) },
      '@/api/organization': { listOrganizationSharedKnowledgeBases: (orgId: string) => handler(orgId) },
      '@/api/knowledge-base': {},
      '@/api/octo': { effectiveKBUses: async () => ({ success: true, data: [] }) },
      '@/views/integrations/octoKBUsesDisplay': { sortedDeletionImpact: (rows: unknown[]) => rows },
    },
  )
  return { vm, close, scope, setHandler: (fn: typeof handler) => { handler = fn } }
}

for (const [page, setup, list, counts, loading] of [
  ['AgentList', agentSetup, 'spaceAgentsList', 'spaceAgentCountByOrg', 'spaceAgentsLoading'],
  ['KnowledgeBaseList', kbListSetup, 'spaceKbsList', 'spaceCountByOrg', 'spaceKbsLoading'],
] as const) {
  for (const outcome of ['success', 'failure']) {
    test(page + ' ignores late ' + outcome + ' after unmount', async t => {
      const { vm, close, scope, setHandler } = setup(t)
      const request = deferred<unknown>()
      setHandler(() => request.promise)
      scope.value = 'org-a'
      await flush()
      assert.equal(vm[loading], true)
      close()
      const before = plain({ list: vm[list], counts: vm[counts], loading: vm[loading] })
      if (outcome === 'success') request.resolve({ success: true, data: [{ id: 'late' }] })
      else request.reject(new Error('late denial'))
      await flush()
      assert.deepEqual(plain({ list: vm[list], counts: vm[counts], loading: vm[loading] }), before)
    })
  }

  test(page + ' keeps only the latest space list, counts and loading flag', async t => {
    const { vm, scope, setHandler } = setup(t)
    const first = deferred<unknown>()
    const last = deferred<unknown>()
    setHandler(orgId => orgId === 'org-a' ? first.promise : last.promise)
    scope.value = 'org-a'
    await flush()
    scope.value = 'org-b'
    await flush()
    first.resolve({ success: true, data: [{ id: 'stale' }] })
    await flush()
    assert.deepEqual(plain(vm[list]), [])
    assert.equal(vm[counts]['org-a'], undefined)
    assert.equal(vm[loading], true)
    last.resolve({ success: true, data: [{ id: 'current' }] })
    await flush()
    assert.deepEqual(plain(vm[list]), [{ id: 'current' }])
    assert.equal(vm[counts]['org-b'], 1)
    assert.equal(vm[loading], false)

    const next = deferred<unknown>()
    setHandler(() => next.promise)
    scope.value = 'org-c'
    await flush()
    assert.deepEqual(plain(vm[list]), [])
    assert.equal(vm[loading], true)
    next.reject(new Error('current denial'))
    await flush()
    assert.deepEqual(plain(vm[list]), [])
    assert.equal(vm[loading], false)
  })
}

test('the old shared knowledge URL normalizes to all and ignores pending requests', async t => {
  const { vm, scope, setHandler } = kbListSetup(t)
  const pending = deferred<unknown>()
  setHandler(() => pending.promise)
  scope.value = 'org-a'
  await flush()
  scope.value = 'shared'
  await flush()
  assert.equal(scope.value, 'all')
  assert.equal(vm.spaceKbsLoading, false)
  pending.resolve({ success: true, data: [{ id: 'late' }] })
  await flush()
  assert.deepEqual(plain(vm.spaceKbsList), [])
  assert.equal(vm.spaceCountByOrg['org-a'], undefined)
})
