import assert from 'node:assert/strict'
import { createRequire } from 'node:module'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { reactive } from 'vue'
import { createI18n } from 'vue-i18n'
import zh from '../../i18n/locales/zh-CN/channelTeam'
import octo from '../../i18n/locales/zh-CN/octo'
import * as octoScopeDisplay from './octoScopeDisplay'
import * as octoScopeDraft from './octoScopeDraft'
import * as octoKBUsesDisplay from './octoKBUsesDisplay'
import * as operationsScope from './ops/useOctoOpsScope'
import { fixture, flush } from '../../test-utils/vueFixture.ts'

const require = createRequire(import.meta.url)

test('listAllIMChannels coalesces concurrent in-flight requests per tenant/token and never caches stale results', async () => {
  const agentPath = require.resolve('../../api/agent/index.ts')
  const reqPath = require.resolve('../../utils/request.ts')
  const i18nPath = require.resolve('../../i18n/index.ts')

  const origReq = require.cache[reqPath]
  const origI18n = require.cache[i18nPath]
  const origAgent = require.cache[agentPath]
  const origStorage = (globalThis as { localStorage?: unknown }).localStorage

  let gets = 0
  let resolvers: Array<(value: unknown) => void> = []
  const store = new Map<string, string>([
    ['weknora_token', 'tok-a'],
    ['weknora_selected_tenant_id', '7'],
  ])
  ;(globalThis as { localStorage: unknown }).localStorage = {
    getItem: (k: string) => store.get(k) ?? null,
    setItem: (k: string, v: string) => store.set(k, v),
  }
  require.cache[i18nPath] = { id: i18nPath, filename: i18nPath, loaded: true, exports: { default: { global: {} } } } as NodeModule
  require.cache[reqPath] = {
    id: reqPath,
    filename: reqPath,
    loaded: true,
    exports: {
      get: () => {
        gets++
        return new Promise(resolve => { resolvers.push(resolve) })
      },
      post: async () => ({}),
      put: async () => ({}),
      del: async () => ({}),
    },
  } as NodeModule
  delete require.cache[agentPath]

  try {
    const agentApi = require('../../api/agent/index.ts')
    agentApi.invalidateIMChannelsReader()

    // 1. Two concurrent callers in the same tenant trigger only 1 GET (2 -> 1 deduplication).
    const p1 = agentApi.listAllIMChannels()
    const p2 = agentApi.listAllIMChannels()
    assert.equal(gets, 1)
    resolvers[0]!({ data: [{ id: 'ch-1' }] })
    const [r1, r2] = await Promise.all([p1, p2])
    assert.equal(r1.data[0].id, 'ch-1')
    assert.equal(r2.data[0].id, 'ch-1')

    // 2. Settled read does NOT cache stale responses; next call fetches fresh data.
    const p3 = agentApi.listAllIMChannels()
    assert.equal(gets, 2)
    resolvers[1]!({ data: [{ id: 'ch-2' }] })
    assert.equal((await p3).data[0].id, 'ch-2')

    // 3. Tenant switch isolates concurrent requests cleanly.
    const t7 = agentApi.listAllIMChannels()
    store.set('weknora_selected_tenant_id', '8')
    const t8 = agentApi.listAllIMChannels()
    assert.equal(gets, 4)
    resolvers[2]!({ data: [{ id: 'ch-t7' }] })
    resolvers[3]!({ data: [{ id: 'ch-t8' }] })
    assert.equal((await t7).data[0].id, 'ch-t7')
    assert.equal((await t8).data[0].id, 'ch-t8')
  } finally {
    delete require.cache[agentPath]
    if (origAgent) require.cache[agentPath] = origAgent
    if (origReq) require.cache[reqPath] = origReq
    else delete require.cache[reqPath]
    if (origI18n) require.cache[i18nPath] = origI18n
    else delete require.cache[i18nPath]
    if (origStorage === undefined) delete (globalThis as { localStorage?: unknown }).localStorage
    else (globalThis as { localStorage?: unknown }).localStorage = origStorage
  }
})

test('OctoIssuesPage skips redundant workbenchSummary on overview while keeping it on issues view', async t => {
  const f = fixture(t)
  const auth = reactive({ currentTenantId: 1, effectiveTenantId: 7 })
  const route = reactive({ name: 'knowledgeOperations', query: {}, params: {} as Record<string, string> })
  let summaryCalls = 0
  const reportRequests: unknown[][] = []
  let finishCount!: (reply: unknown) => void

  const { vm } = f.component(new URL('./OctoIssuesPage.vue', import.meta.url), {
    './ops/useOctoOpsScope': operationsScope,
    'vue-router': { useRoute: () => route, useRouter: () => ({ replace() {}, push() {} }) },
    'tdesign-vue-next': { MessagePlugin: { success() {}, warning() {}, error() {} } },
    '@/stores/auth': { useAuthStore: () => auth },
    '@/api/agent': { listAllIMChannels: async () => ({ data: [] }) },
    '@/api/knowledge-base': { listKnowledgeBases: async () => ({ data: [] }) },
    '@/api/octo': { listScopes: async () => ({ data: [] }) },
    '@/api/octo-business': {
      workbenchSummary: async () => { summaryCalls++; return { data: { kpis: {}, open_issues: 2 } } },
      listAllReportRuns: async (...args: unknown[]) => {
        reportRequests.push(args)
        if (reportRequests.length === 1) return { data: [{ status: 'sent' }], attention_total: 71 }
        return new Promise(resolve => { finishCount = resolve })
      },
      createConsoleIssue: async () => ({ data: { id: 'new' } }),
    },
  })
  await flush()
  assert.equal(summaryCalls, 0, 'overview delegates workbenchSummary to mounted OctoWorkbenchView')

  assert.deepEqual(reportRequests, [['', '', 0, 1]])
  assert.equal(vm.counts.pendingReports, 71, 'the badge is independent of the returned page')
  route.name = 'knowledgeIssues'
  const stale = vm.refreshCounts()
  vm.onRunsUpdated(43)
  finishCount({ data: [], attention_total: 99 })
  await stale
  assert.equal(vm.counts.pendingReports, 43, 'a new history count wins over a late badge response')
  assert.equal(summaryCalls, 1, 'non-overview views fetch workbenchSummary once')
  route.name = 'knowledgeReports'
  await vm.refreshCounts()
  assert.equal(reportRequests.length, 2, 'the reports view already requests a page with counts')
})

test('OctoKBUses embeds shared OctoScopeEditor with dirty guard and reload on save', async t => {
  const f = fixture(t)
  const auth = reactive({ effectiveTenantId: 7 })
  let usesCalls = 0
  let confirmReply = false
  ;(f.window as unknown as { confirm: () => boolean }).confirm = () => confirmReply

  const { vm } = f.component(new URL('./OctoKBUses.vue', import.meta.url), {
    './octoKBUsesDisplay': octoKBUsesDisplay,
    'vue-i18n': { useI18n: () => ({ t: (k: string) => k }) },
    'tdesign-vue-next': { MessagePlugin: { success() {}, warning() {}, error() {} } },
    '@/stores/auth': { useAuthStore: () => auth },
    '@/api/octo': {
      listScopes: async () => ({ success: true, data: [{ id: 's1', display_name: 'Group', account_id: 'bot', group_id: 'g1', subarea_id: '' }] }),
      effectiveKBUses: async () => { usesCalls++; return { success: true, tenant_public: usesCalls === 1, data: [] } },
      bindKB: async () => ({}),
      unbindKB: async () => ({}),
    },
  }, { kbId: 'kb-1' })

  await vm.open()
  assert.equal(usesCalls, 1)
  assert.equal(vm.tenantPublic, true)
  assert.equal(vm.groups.length, 0)
  assert.equal(vm.queryLabel({ query_mode: 'none', can_manage: true }), 'channelTeam.area.tenantPublicQuery')
  assert.equal(vm.unbindImpact({ query_mode: 'direct' }), 'octoWorkspace.openKnowledge.publicUnbind')
  vm.openEditor('s1')
  assert.equal(vm.activeScopeId, 's1')
  vm.editorDirty = true
  assert.equal(vm.closeEditor(), false)
  assert.equal(vm.activeScopeId, 's1')
  confirmReply = true
  assert.equal(vm.closeEditor(), true)
  assert.equal(vm.activeScopeId, '')
  vm.openEditor('s1')
  vm.onEditorSaved()
  await flush()
  assert.equal(usesCalls, 2)
  assert.equal(vm.tenantPublic, false)
  assert.equal(vm.queryLabel({ query_mode: 'none', can_manage: true }), '不可查询（仅维护）')
})

test('OctoScopeEditor detects inherited fallback on direct revoke and emits saved', async t => {
  const f = fixture(t)
  let savedEmits = 0
  const snapshot = {
    scope: {
      id: 'sub-1', account_id: 'bot', group_id: 'g1', subarea_id: 'sub-1', display_name: 'Sub',
      name_source: 'octo', sync_status: 'verified', sync_error: '', checked_at: null, verified_at: '2026-01-01',
      inherit_parent: true, allow_knowledge_creation: false, aggregate_child_issues: false, allow_public_web: false,
      member_questions_enabled: true,
    },
    query_ids: ['kb-1'],
    manage_ids: [],
    parent_query_ids: ['kb-1'],
    child_areas: [],
    revision: 'rev-1',
  }

  const { vm } = f.component(new URL('./OctoScopeEditor.vue', import.meta.url), {
    'vue-i18n': { useI18n: () => createI18n({ legacy: false, locale: 'zh-CN', messages: { 'zh-CN': zh } }).global },
    './octoScopeDraft': octoScopeDraft,
    './octoScopeDisplay': octoScopeDisplay,
    'tdesign-vue-next': { MessagePlugin: { info: async () => {}, success: async () => {} } },
    '@/api/knowledge-base': { listKnowledgeBases: async () => ({ data: [
      { id: 'kb-1', name: 'KB 1', tenant_id: 7, im_visibility: 'tenant_public' },
      { id: 'kb-2', name: 'KB 2', tenant_id: '7', im_visibility: 'tenant_public' },
      { id: 'foreign', name: 'Foreign', tenant_id: 8, im_visibility: 'tenant_public' },
      { id: 'unknown', name: 'Unknown', im_visibility: 'tenant_public' },
    ] }) },
    '@/api/octo': {
      readOctoConfiguration: async () => ({ data: snapshot }),
      previewOctoConfiguration: async () => ({ data: { token: 'tok-1', public_query_ids: [], impacts: [] } }),
      saveOctoConfiguration: async () => ({ data: { token: 'tok-1', impacts: [] } }),
      removeOctoScope: async () => ({}),
      syncScopeName: async () => ({ data: snapshot.scope }),
      inspectMemberRole: async () => ({ data: { role: 'member' } }),
    },
  }, { scopeId: 'sub-1', tenantId: '7', onSaved: () => { savedEmits++ } })

  await flush()
  assert.equal(vm.boundQueryIDs.size, 1)
  assert.equal(vm.effectiveQueryCount, 2)
  assert.deepEqual(Array.from(vm.tenantPublicIDs), ['kb-1', 'kb-2'])
  assert.deepEqual(Array.from(vm.rows, (row: any) => row.id), ['kb-1', 'kb-2'])
  vm.startEdit()
  assert.deepEqual(Array.from(vm.draft.query_ids), ['kb-1'])
  vm.togglePolicy('member_questions_enabled')
  assert.deepEqual(Array.from(vm.policyChanges), ['本区成员可提问 · 开启 → 关闭'])
  vm.togglePolicy('member_questions_enabled')
  vm.toggle('query_ids', 'kb-1')
  assert.equal(vm.fallsBackToInherited('kb-1'), true)
  assert.deepEqual(Array.from(vm.draft.query_ids), [])
  assert.equal(vm.effectiveQueryCount, 2)
  vm.togglePolicy('inherit_parent')
  assert.equal(vm.boundQueryIDs.size, 0)
  const unbound = { query_mode: 'none', can_manage: false }
  assert.equal(vm.accessLabel(unbound, 'kb-1'), '通过空间公开仍可查询 / 未授权维护')
  assert.equal(vm.accessLabel({ ...unbound, can_manage: true }, 'kb-1'), '通过空间公开仍可查询 / 已授权维护')
  assert.equal(vm.accessLabel(unbound, 'foreign'), '未开放查询 / 未授权维护')
  assert.equal(vm.effectiveQueryCount, 2)
  vm.togglePolicy('inherit_parent')
  vm.snapshot.public_query_ids = ['kb-1']
  assert.deepEqual(Array.from(vm.tenantPublicIDs), ['kb-1'])
  await vm.review()
  assert.equal(vm.accessLabel(unbound, 'kb-1'), '未开放查询 / 未授权维护')
  await vm.save()
  await flush()
  assert.equal(savedEmits, 1)
})

test('OctoIssueRetests skips polling while hidden and OctoQualitySplitView clears scan timer on unmount', () => {
  const retests = readFileSync(new URL('./OctoIssueRetests.vue', import.meta.url), 'utf8')
  assert.match(retests, /if\s*\(!document\.hidden && !loading\.value\)\s*void load\(\)/)

  const quality = readFileSync(new URL('./ops/OctoQualitySplitView.vue', import.meta.url), 'utf8')
  assert.match(quality, /clearTimeout\(scanRefreshTimer\)/)
  assert.match(quality, /onBeforeUnmount\(\(\)\s*=>\s*\{[\s\S]*clearTimeout\(scanRefreshTimer\)/)
})

test('OctoPrivateAccess counts the effective union without editing DM bindings', async t => {
  const f = fixture(t)
  const policy = reactive({ mode: 'allowlist', allowed_uids: ['member'], blocked_uids: [], knowledge_base_ids: [] as string[], tools: {} })
  const preview = reactive({
    policy, effective_public_knowledge_ids: ['public'], effective_open_knowledge_ids: undefined as string[] | undefined,
  })
  const { vm } = f.component(new URL('../../components/OctoPrivateAccess.vue', import.meta.url), {
    'vue-i18n': { useI18n: () => createI18n({ legacy: false, locale: 'zh-CN', messages: { 'zh-CN': octo } }).global },
  }, { modelValue: policy, preview, knowledgeBases: [{ id: 'public', name: 'Shared' }], busy: false })
  await flush()
  assert.equal(vm.effectiveKnowledgeCount, 1)
  assert.equal(vm.baseNames(preview.effective_public_knowledge_ids), 'Shared')
  assert.equal(policy.knowledge_base_ids.length, 0)
  policy.knowledge_base_ids.push('explicit')
  assert.equal(vm.effectiveKnowledgeCount, 2)
  preview.effective_open_knowledge_ids = ['obsolete']
  assert.equal(vm.effectiveKnowledgeCount, 2)
  assert.deepEqual(policy.knowledge_base_ids, ['explicit'])
  preview.effective_public_knowledge_ids.push('explicit')
  assert.equal(vm.effectiveKnowledgeCount, 2)
  preview.effective_open_knowledge_ids = undefined
  preview.effective_public_knowledge_ids = []
  policy.knowledge_base_ids = []
  assert.equal(vm.effectiveKnowledgeCount, 0)
})

test('IM visibility is configured on the knowledge base without a separate channel drawer', () => {
  const source = (path: string) => readFileSync(new URL(path, import.meta.url), 'utf8')
  assert.doesNotMatch(source('./OctoWorkspace.vue'), /OctoOpenKnowledge/)
  assert.doesNotMatch(source('../../components/OctoPrivateAccess.vue'), /effective_open_knowledge_ids/)
  const settings = source('../knowledge/settings/KBShareSettings.vue')
  assert.deepEqual([...settings.matchAll(/<t-radio value="([^"]+)"/g)].map(m => m[1]), ['restricted', 'tenant_public'])
  assert.match(settings, /share.imRestrictedHint/)
  assert.match(settings, /share.imTenantPublicHint/)
})
