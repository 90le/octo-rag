import assert from 'node:assert/strict'
import test, { type TestContext } from 'node:test'
import { reactive } from 'vue'
import { fixture, flush } from '../../test-utils/vueFixture'
import { isTenantWebSearchReady } from '../../utils/agentWebSearch'
import type { DefaultSettings } from '../../api/default-settings'
import type { WebSearchProviderEntity } from '../../api/web-search-provider'

const initial: DefaultSettings = {
  chat_model_id: 'chat', utility_model_id: 'utility', embedding_model_id: 'embed',
  rerank_model_id: 'rerank', vlm_model_id: 'vision', asr_model_id: 'asr',
}

function setup(t: TestContext, read = async () => ({ data: { ...initial } })) {
  const f = fixture(t)
  const api = {
    getTenantDefaultSettings: t.mock.fn(read),
    updateTenantDefaultSettings: t.mock.fn(async (_settings: DefaultSettings) => ({})),
    patchWebSearchProvider: t.mock.fn(async (_id: string, _patch: { is_default: boolean }) => ({})),
  }
  const auth = reactive({
    effectiveTenantId: 7,
    currentUserId: 'user',
    admin: true,
    hasRole: (): boolean => auth.admin,
  })
  const capability = reactive({ webSearch: true, isSupported: (): boolean => capability.webSearch })
  const store = reactive({
    invalidate: t.mock.fn(() => {}),
    allModels: [], webSearchProviders: [{ id: 'search', name: 'Search', is_default: false }] as WebSearchProviderEntity[],
    ensureModels: t.mock.fn(async (_force?: boolean) => {}),
    ensureWebSearchProviders: t.mock.fn(async (_force?: boolean) => {}),
  })
  const { vm } = f.component(new URL('./DefaultSettings.vue', import.meta.url), {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'tdesign-vue-next': { MessagePlugin: { success() {}, error() {} } },
    '@/api/default-settings': api,
    '@/api/web-search-provider': api,
    '@/stores/auth': { useAuthStore: () => auth },
    '@/stores/ui': { useUIStore: () => ({}) },
    '@/stores/chatResources': { useChatResourcesStore: () => store },
    '@/stores/deploymentCapabilities': { useDeploymentCapabilitiesStore: () => capability },
  })
  return { vm, store, api, auth, capability }
}

test('blocks saves until all persisted slots have loaded', async t => {
  let resolve!: (value: { data: DefaultSettings }) => void
  const { vm, api } = setup(t, () => new Promise(done => { resolve = done }))
  assert.equal(vm.settingsLoaded, false)
  await vm.onModelChange('chat_model_id', 'new-chat')
  assert.equal(api.updateTenantDefaultSettings.mock.callCount(), 0)
  resolve({ data: initial })
  await flush()
  assert.equal(vm.settingsLoaded, true)
  await vm.onModelChange('chat_model_id', 'new-chat')
  const saved = api.updateTenantDefaultSettings.mock.calls[0].arguments[0]
  assert.deepEqual({ ...saved }, { ...initial, chat_model_id: 'new-chat' })
})

test('a failed initial load stays read-only until a successful retry', async t => {
  const { vm, api } = setup(t, async () => { throw new Error('offline') })
  await flush()
  assert.equal(vm.settingsLoadFailed, true)
  await vm.onModelChange('chat_model_id', 'new-chat')
  assert.equal(api.updateTenantDefaultSettings.mock.callCount(), 0)
  api.getTenantDefaultSettings.mock.mockImplementation(async () => ({ data: initial }))
  await vm.loadSettings()
  assert.equal(vm.settingsLoaded, true)
  assert.equal(vm.settingsLoadFailed, false)
  await vm.onModelChange('chat_model_id', 'new-chat')
  assert.equal(api.updateTenantDefaultSettings.mock.callCount(), 1)
})

test('does not roll back a saved setting when model refresh fails', async t => {
  const { vm, api, store } = setup(t)
  await flush()
  store.ensureModels.mock.mockImplementation(async () => { throw new Error('offline') })
  await vm.onModelChange('chat_model_id', 'new-chat')
  assert.equal(api.updateTenantDefaultSettings.mock.callCount(), 1)
  assert.equal(vm.settings.chat_model_id, 'new-chat')
  assert.equal(vm.settingsLoadFailed, true)
  assert.equal(vm.settingsLoaded, false)
})

test('saving and clearing web search updates the state consumed by chat', async t => {
  const { vm, api, store } = setup(t)
  await flush()
  assert.equal(isTenantWebSearchReady(store.webSearchProviders), false)
  await vm.onWebSearchChange('search')
  assert.equal(isTenantWebSearchReady(store.webSearchProviders), true)
  assert.equal(vm.webSearchDefaultId, 'search')
  await vm.onWebSearchChange('')
  assert.equal(isTenantWebSearchReady(store.webSearchProviders), false)
  assert.equal(api.patchWebSearchProvider.mock.callCount(), 2)
  assert.equal(store.ensureWebSearchProviders.mock.callCount(), 3)
})

test('a stale workspace load cannot change the form or be saved into the new workspace', async t => {
  let resolve!: (value: { data: DefaultSettings }) => void
  const { vm, api, auth, store } = setup(t, () => new Promise(done => { resolve = done }))
  const newer = { ...initial, chat_model_id: 'next' }
  api.getTenantDefaultSettings.mock.mockImplementation(async () => ({ data: newer }))
  auth.effectiveTenantId = 8
  assert.equal(vm.settingsLoaded, false)
  await flush()
  assert.equal(vm.settings.chat_model_id, 'next')
  resolve({ data: initial })
  await flush()
  assert.equal(vm.settings.chat_model_id, 'next')
  assert.equal(store.invalidate.mock.callCount(), 1)
  await vm.onModelChange('rerank_model_id', 'next-rerank')
  assert.deepEqual({ ...api.updateTenantDefaultSettings.mock.calls[0].arguments[0] }, { ...newer, rerank_model_id: 'next-rerank' })
})

test('an incomplete snapshot cannot erase omitted slots on save', async t => {
  const { vm, api } = setup(t, async () => ({ data: { chat_model_id: 'partial' } as DefaultSettings }))
  await flush()
  assert.equal(vm.settingsLoadFailed, true)
  await vm.onModelChange('rerank_model_id', 'next-rerank')
  assert.equal(api.updateTenantDefaultSettings.mock.callCount(), 0)
})

test('viewers can see choices without permission to change either resource', async t => {
  const { vm, api, auth } = setup(t)
  auth.admin = false
  await flush()
  assert.equal(vm.settings.chat_model_id, 'chat')
  assert.equal(vm.webSearchLoaded, true)
  await vm.onModelChange('chat_model_id', 'no')
  await vm.onWebSearchChange('search')
  assert.equal(api.updateTenantDefaultSettings.mock.callCount(), 0)
  assert.equal(api.patchWebSearchProvider.mock.callCount(), 0)
})

test('provider edits require deployment support and a current provider list', async t => {
  const { vm, api, capability, store } = setup(t)
  await flush()
  await vm.onWebSearchChange('missing')
  store.ensureWebSearchProviders.mock.mockImplementation(async () => { throw new Error('offline') })
  await vm.loadWebSearchProviders()
  assert.equal(vm.webSearchLoadFailed, true)
  await vm.onWebSearchChange('search')
  store.ensureWebSearchProviders.mock.mockImplementation(async () => {})
  await vm.loadWebSearchProviders()
  assert.equal(vm.webSearchLoaded, true)
  capability.webSearch = false
  await flush()
  await vm.onWebSearchChange('search')
  assert.equal(api.patchWebSearchProvider.mock.callCount(), 0)
})

test('an old provider PATCH cannot change the new account’s cache', async t => {
  const { vm, api, auth, store } = setup(t)
  await flush()
  let resolve!: (value: {}) => void
  api.patchWebSearchProvider.mock.mockImplementation(() => new Promise<{}>(done => { resolve = done }))
  const save = vm.onWebSearchChange('search')
  auth.currentUserId = 'new-user'
  store.webSearchProviders = [{ id: 'new', name: 'New', is_default: true }] as WebSearchProviderEntity[]
  await flush()
  resolve({})
  await save
  assert.equal(vm.webSearchDefaultId, 'new')
  assert.equal(store.ensureWebSearchProviders.mock.callCount(), 2)
})

test('a failed update rolls back only in its originating workspace', async t => {
  const { vm, api, auth } = setup(t)
  await flush()
  api.updateTenantDefaultSettings.mock.mockImplementation(async () => { throw new Error('offline') })
  await vm.onModelChange('chat_model_id', 'bad')
  assert.equal(vm.settings.chat_model_id, 'chat')
  let reject!: (reason: Error) => void
  api.updateTenantDefaultSettings.mock.mockImplementation(() => new Promise<{}>((_resolve, fail) => { reject = fail }))
  const save = vm.onModelChange('chat_model_id', 'old')
  api.getTenantDefaultSettings.mock.mockImplementation(async () => ({ data: { ...initial, chat_model_id: 'new' } }))
  auth.effectiveTenantId = 9
  await flush()
  reject(new Error('old workspace'))
  await save
  assert.equal(vm.settings.chat_model_id, 'new')
  assert.equal(vm.saving, false)
})
