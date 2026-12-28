import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import { setImmediate } from 'node:timers/promises'
import axios, { type AxiosAdapter } from 'axios'
import ts from 'typescript'
import * as pinia from 'pinia'
import * as vue from 'vue'
import { octoWorkspaceRoutes } from '../router/octoWorkspaceRoutes'
import { createSequencedRefresh } from './sequencedRefresh'

// Run the real bootstrap and store with a DOM-free app and a controlled API.
function start(api: (() => Promise<unknown>) | { adapter: AxiosAdapter }, cachedUser = true, cachedTenant = cachedUser) {
  const storage = new Map([['weknora_token', 'test'], ['weknora_refresh_token', 'rt-1']])
  if (cachedUser) storage.set('weknora_user', JSON.stringify({ id: 'user' }))
  if (cachedTenant) {
    storage.set('weknora_tenant', JSON.stringify({ id: '1' }))
    storage.set('weknora_memberships', JSON.stringify([{ tenant_id: 1, role: 'viewer' }]))
  }
  const localStorage = {
    getItem: (key: string) => storage.get(key) ?? null,
    setItem: (key: string, value: string) => storage.set(key, value),
    removeItem: (key: string) => storage.delete(key),
  }
  const noop = () => {}
  const root = pinia.createPinia()
  pinia.setActivePinia(root)
  const mounts: string[] = []
  type Route = { path: string, fullPath: string, meta: object, query: object, matched: object[] }
  type Guard = (to: Route, from: object, next: (target?: string) => void) => Promise<void>
  let guard!: Guard
  const replacements: string[] = []
  const router = {
    currentRoute: vue.ref<Route>({ path: '/', fullPath: '/', meta: {}, query: {}, matched: [] }),
    replace: (path: string) => { replacements.push(path) },
    beforeEach: (fn: Guard) => { guard = fn },
    beforeResolve: noop,
    afterEach: noop,
    isReady: async () => {},
  }
  const modules: Record<string, unknown> = {
    vue: { ...vue, createApp: () => ({ config: {}, use: noop, mount: (id: string) => mounts.push(id) }) },
    pinia: { ...pinia, createPinia: () => root },
    'vue-router': { createRouter: () => router, createWebHistory: noop },
    './octoWorkspaceRoutes': { octoWorkspaceRoutes },
    './originalPickup': { takePickup: noop },
    '@/stores/ui': { useUIStore: () => ({ closeSettings: noop }) },
    '@/stores/deploymentCapabilities': {
      useDeploymentCapabilitiesStore: () => ({ ensureLoaded: noop, isSupported: () => true }),
    },
    './i18n': { initI18n: noop },
    '@/utils/tdesign-icon-offline': { installTDesignIconOfflineGuard: noop },
    '@/utils/disable-autofill': { installAutofillGuard: noop },
    '@/composables/useFont': { initFont: noop, reloadFontFromStorage: noop },
    '@/composables/useTheme': { initTheme: noop, reloadThemeFromStorage: noop },
    '@/composables/preferenceStorage': { resetMigrationLatch: noop },
    '@/stores/sequencedRefresh': { createSequencedRefresh },
    './api-base': { getApiBaseUrl: () => '' },
  }
  function load(file: string) {
    const source = readFileSync(new URL(file, import.meta.url), 'utf8')
      .replaceAll('import.meta.env', '({ BASE_URL: "/", DEV: false })')
    const { outputText } = ts.transpileModule(source, {
      compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022, esModuleInterop: false },
    })
    const exports = {}
    new Function('exports', 'require', 'localStorage', outputText)(
      exports, (id: string) => modules[id] ?? {}, localStorage,
    )
    return exports
  }
  modules['@/utils/authRefresh'] = modules['./authRefresh'] = load('../utils/authRefresh.ts')
  if (typeof api === 'function') {
    modules['@/api/auth'] = { getCurrentUser: api, userInfoFromApi: (user: unknown) => user }
  } else {
    // Exercise the real Axios interceptors and auth endpoints with an in-memory transport.
    modules.axios = { default: { create: () => axios.create({ adapter: api.adapter }) } }
    modules['./index'] = { generateRandomString: () => 'request-id' }
    modules['@/i18n'] = { default: { global: { t: (key: string) => key } } }
    modules['@/utils/request'] = load('../utils/request.ts')
    modules['@/api/auth'] = modules['../api/auth/index'] = load('../api/auth/index.ts')
  }
  const auth = load('./auth.ts') as typeof import('./auth')
  modules['@/stores/auth'] = auth
  modules['./router'] = load('../router/index.ts')
  load('../main.ts')
  const navigate = async (path: string, meta: object = {}, query: object = {}) => {
    const targets: (string | undefined)[] = []
    const to = { path, fullPath: path, meta, query, matched: [{}] }
    await guard(to, {}, target => targets.push(target))
    if (targets.length === 1 && targets[0] === undefined) router.currentRoute.value = to
    return targets
  }
  return { mounts, store: auth.useAuthStore(root), storage, navigate, replacements }
}

test('cached session mounts while auth/me is pending, then updates both capabilities', async () => {
  let finish!: (response: unknown) => void
  const pending = new Promise(resolve => { finish = resolve })
  let calls = 0
  const { mounts, store } = start(() => { calls++; return pending })
  const observed: boolean[][] = []
  const stop = vue.watchEffect(() => {
    observed.push([store.canCreateTenant, store.autoAcceptInvitation])
  })
  await setImmediate()
  assert.deepEqual(mounts, ['#app'])
  assert.equal(calls, 1)
  assert.deepEqual(observed, [[false, false]])
  finish({ success: true, data: {
    user: { id: 'user' }, tenant: { id: 1 },
    capabilities: { can_create_tenant: true, auto_accept_invitation: true },
  } })
  await setImmediate()
  stop()
  assert.deepEqual(observed, [[false, false], [true, true]])
  assert.deepEqual(mounts, ['#app'])
})

test('failed refresh leaves both privileges disabled', async () => {
  const { mounts, store } = start(async () => { throw new Error('offline') })
  await setImmediate()
  assert.deepEqual(mounts, ['#app'])
  assert.equal(store.canCreateTenant, false)
  assert.equal(store.autoAcceptInvitation, false)
})

function delayedAuth(cached = true, cachedTenant = cached) {
  let resolve!: (response: unknown) => void
  const pending = new Promise(done => { resolve = done })
  let calls = 0
  const app = start(() => { calls++; return pending }, cached, cachedTenant)
  const finish = (role: string | null = 'admin', enabled = true) => resolve({ success: true, data: {
    user: { id: 'user' }, tenant: role ? { id: 1 } : null,
    memberships: role ? [{ tenant_id: 1, role }] : [],
    capabilities: { can_create_tenant: enabled, auto_accept_invitation: enabled },
  } })
  return { ...app, finish, calls: () => calls }
}

test('startup accepts the retried auth/me after Axios renews the expired token', async () => {
  const requests: unknown[] = []
  const { store, storage } = start({
    adapter: async config => {
      requests.push([config.url, config.headers.Authorization])
      if (requests.length === 1) {
        throw Object.assign(new Error('expired'), { config, response: { status: 401 } })
      }
      const data = config.url === '/api/v1/auth/refresh'
        ? { success: true, access_token: 'renewed', refresh_token: 'rt-2' }
        : { success: true, data: {
          user: { id: 'restored' }, tenant: { id: 7 },
          memberships: [{ tenant_id: 7, role: 'admin' }],
          capabilities: { can_create_tenant: true, auto_accept_invitation: true },
        } }
      return { config, status: 200, statusText: 'OK', headers: {}, data }
    },
  }, false)
  await setImmediate()
  assert.deepEqual(requests, [
    ['/api/v1/auth/me', 'Bearer test'],
    ['/api/v1/auth/refresh', 'Bearer test'],
    ['/api/v1/auth/me', 'Bearer renewed'],
  ])
  assert.equal(store.authMeSynced, true)
  assert.equal(store.token, 'renewed')
  assert.equal(store.refreshToken, 'rt-2')
  assert.equal(storage.get('weknora_token'), 'renewed')
  assert.equal(storage.get('weknora_refresh_token'), 'rt-2')
  assert.equal(store.user?.id, 'restored')
  assert.equal(store.tenant?.id, '7')
  assert.equal(JSON.parse(storage.get('weknora_user')!).id, 'restored')
  assert.equal(JSON.parse(storage.get('weknora_tenant')!).id, '7')
  assert.equal(store.currentTenantRole, 'admin')
  assert.equal(store.canCreateTenant, true)
  assert.equal(store.autoAcceptInvitation, true)
})

test('late startup response cannot replace a newer OIDC login or its persisted identity', async () => {
  const { store, storage, finish, calls } = delayedAuth()
  await setImmediate()
  assert.equal(calls(), 1)
  const oldRequest = store.ensureAuthMe()
  store.setToken('new-token')
  store.setUser({ ...store.user!, id: 'new-user' })
  store.setTenant({ ...store.tenant!, id: '2' })
  store.setMemberships([{ tenant_id: 2, role: 'owner' }])
  store.setCanCreateTenant(true)
  store.setAutoAcceptInvitation(true)
  const snapshot = new Map(storage)
  finish('viewer', false)
  assert.equal(await oldRequest, false)
  assert.equal(store.token, 'new-token')
  assert.equal(store.user?.id, 'new-user')
  assert.equal(store.tenant?.id, '2')
  assert.deepEqual(store.memberships, [{ tenant_id: 2, role: 'owner' }])
  assert.equal(store.canCreateTenant, true)
  assert.equal(store.autoAcceptInvitation, true)
  assert.deepEqual(storage, snapshot)
})

test('a token change in storage alone discards an in-flight response', async () => {
  const { store, storage, finish } = delayedAuth()
  await setImmediate()
  const oldRequest = store.ensureAuthMe()
  storage.set('weknora_token', 'other-session')
  finish()
  assert.equal(await oldRequest, false)
  assert.equal(store.currentTenantRole, 'viewer')
  assert.equal(store.canCreateTenant, false)
})

test('user change invalidates even same-token queued work and starts a fresh request', async () => {
  const { store, calls, finish } = delayedAuth()
  await setImmediate()
  const previous = store.ensureAuthMe()
  const queued = store.refreshFromAuthMe()
  store.setUser({ ...store.user!, id: 'next' })
  const fresh = store.ensureAuthMe()
  await setImmediate()
  assert.equal(calls(), 2)
  finish()
  assert.equal(await previous, false)
  assert.equal(await queued, false)
  assert.equal(await fresh, true)
  assert.equal(calls(), 2)
})

for (const path of ['/login', '/register']) {
  test('token-only navigation waits for session recovery on ' + path, async () => {
    const { store, calls, finish, navigate } = delayedAuth(false)
    await setImmediate()
    let settled = false
    const navigation = navigate(path, { requiresAuth: false }).finally(() => { settled = true })
    await setImmediate()
    assert.equal(settled, false)
    assert.equal(calls(), 1)
    finish()
    assert.deepEqual(await navigation, [path === '/login' ? '/platform/knowledge-bases' : undefined])
    assert.equal(calls(), 1)
    assert.equal(store.isLoggedIn, true)
    assert.equal(store.tenant?.id, '1')
    assert.equal(store.canCreateTenant, true)
    assert.equal(store.autoAcceptInvitation, true)
  })
}

test('a restored login with an invitation reaches Login.vue for redemption', async () => {
  const { store, finish, navigate, replacements } = delayedAuth(false)
  await setImmediate()
  const navigation = navigate('/login', { requiresAuth: false }, { token: 'invite' })
  finish(null)
  assert.deepEqual(await navigation, [undefined])
  assert.equal(store.isLoggedIn, true)
  assert.deepEqual(replacements, [])
})

test('a newly joined user keeps the workspace deep link after calibration', async () => {
  const { calls, finish, navigate, store, replacements } = delayedAuth(true, false)
  await setImmediate()
  assert.equal(store.hasValidTenant, false)
  let settled = false
  const navigation = navigate('/platform/knowledge-bases/42').finally(() => { settled = true })
  await setImmediate()
  assert.equal(settled, false)
  finish()
  assert.deepEqual(await navigation, [undefined])
  assert.equal(store.hasValidTenant, true)
  assert.deepEqual(replacements, [])
  assert.equal(calls(), 1)
})

test('cached workspace renders immediately, then loss of the last tenant redirects once', async () => {
  const { store, calls, finish, navigate, replacements } = delayedAuth()
  await setImmediate()
  assert.deepEqual(await navigate('/platform/knowledge-bases'), [undefined])
  assert.equal(store.authMeSynced, false)
  assert.deepEqual(replacements, [])
  finish(null)
  await setImmediate()
  assert.equal(store.authMeSynced, true)
  assert.equal(store.hasValidTenant, false)
  assert.deepEqual(replacements, ['/onboarding/workspace'])
  assert.deepEqual(await navigate('/onboarding/workspace', { requiresTenant: false }), [undefined])
  assert.deepEqual(replacements, ['/onboarding/workspace'])
  assert.equal(calls(), 1)
})

test('protected token-only restoration shares the startup request', async () => {
  const { navigate, calls, finish } = delayedAuth(false)
  await setImmediate()
  assert.equal(calls(), 1)
  const navigation = navigate('/platform/knowledge-bases')
  finish()
  assert.deepEqual(await navigation, ['/platform/knowledge-bases'])
  assert.equal(calls(), 1)
})

test('channels waits for promotion while ordinary navigation proceeds without auth/me', async () => {
  const { navigate, calls, finish, store } = delayedAuth()
  await setImmediate()
  assert.equal(calls(), 1)
  const channels = octoWorkspaceRoutes.find(route => route.name === 'knowledgeChannels')!
  assert.equal(channels.meta?.requiresWorkspaceAdmin, true)
  assert.equal(store.currentTenantRole, 'viewer')
  let settled = false
  const path = '/platform/' + channels.path
  const landing = navigate(path, channels.meta).finally(() => { settled = true })
  assert.deepEqual(await navigate('/platform/knowledge-bases'), [undefined])
  await setImmediate()
  assert.equal(settled, false)
  finish('admin')
  assert.deepEqual(await landing, [undefined])
  assert.equal(store.currentTenantRole, 'admin')
  assert.deepEqual(await navigate(path, channels.meta), [undefined])
  assert.equal(calls(), 1)
})

test('stale 401 after OIDC login does not refresh or clear replacement credentials', async () => {
  const requests: unknown[] = []
  let failOld!: () => void
  const { store, storage } = start({
    adapter: async config => {
      requests.push([config.url, config.headers.Authorization])
      if (config.url === '/api/v1/auth/me' && requests.length === 1) {
        await new Promise<void>(resolve => { failOld = resolve })
        throw Object.assign(new Error('expired'), { config, response: { status: 401 } })
      }
      throw new Error('unexpected refresh or retry for superseded session: ' + config.url)
    },
  })
  await setImmediate()
  const oldRequest = store.ensureAuthMe()
  store.setToken('oidc-new-token')
  store.setRefreshToken('oidc-new-rt')
  store.setUser({ ...store.user!, id: 'oidc-user' })
  failOld()
  assert.equal(await oldRequest, false)
  assert.deepEqual(requests, [['/api/v1/auth/me', 'Bearer test']])
  assert.equal(store.token, 'oidc-new-token')
  assert.equal(storage.get('weknora_token'), 'oidc-new-token')
  assert.equal(storage.get('weknora_refresh_token'), 'oidc-new-rt')
  assert.equal(store.user?.id, 'oidc-user')
})

test('workspace onboarding waits for calibration and redirects when a tenant is already assigned', async () => {
  const { store, finish, navigate, calls } = delayedAuth(true, false)
  await setImmediate()
  assert.equal(store.hasValidTenant, false)
  let settled = false
  const landing = navigate('/onboarding/workspace', { requiresTenant: false }).finally(() => { settled = true })
  await setImmediate()
  assert.equal(settled, false)
  finish('member')
  assert.deepEqual(await landing, ['/platform/knowledge-bases'])
  assert.equal(store.hasValidTenant, true)
  assert.equal(calls(), 1)
})
