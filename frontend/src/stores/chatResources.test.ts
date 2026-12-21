import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import * as vue from 'vue'
import * as pinia from 'pinia'
import * as resources from './resourceCache.ts'
import * as localized from './localizedResourceCache.ts'
import { change, fixture, flush } from '../test-utils/vueFixture.ts'

function setup(t: TestContext) {
  const f = fixture(t)
  const api = {
    listKnowledgeBases: t.mock.fn(async () => ({ data: [{ id: 'kb' }] })),
    getKnowledgeBaseById: t.mock.fn(async () => ({ data: { id: 'kb' } })),
    listAgents: t.mock.fn(async () => ({ data: [{ id: 'agent' }] })),
    isNamedSandboxBackend: () => true,
    listSandboxConfigs: async () => ({ data: [{ id: 'config' }] }),
    listModels: t.mock.fn(async () => [{ id: 'model' }]),
  }
  const { useChatResourcesStore } = f.evaluate(readFileSync(new URL('./chatResources.ts', import.meta.url), 'utf8'), {
    vue, pinia, '@/utils/assistantDataChange': f.dataChange,
    '@/api/knowledge-base': api, '@/api/agent': api,
    '@/api/model': api, '@/api/web-search-provider': {}, '@/api/system': api,
    '@/utils/request': { getCurrentLanguage: () => 'en-US' },
    '@/stores/organization': { useOrganizationStore: () => ({
      async fetchSharedKnowledgeBases() {}, async fetchSharedAgents() {},
    }) },
    './resourceCache': resources, './localizedResourceCache': localized,
  })
  const root = pinia.createPinia()
  pinia.setActivePinia(root)
  t.after(() => pinia.disposePinia(root))
  return { ...f, api, store: useChatResourcesStore() }
}

test('refreshes agent selectors and invalidates per-agent KB access snapshots', async t => {
  const { store, api, emit } = setup(t)
  await store.ensureAgentKnowledgeBases('agent')
  await store.ensureAgentKnowledgeBases('agent')
  assert.equal(api.listKnowledgeBases.mock.callCount(), 1)
  emit(change('agent.update', { agent_id: ['agent'] }))
  t.mock.timers.tick(300)
  await flush()
  assert.equal(api.listAgents.mock.callCount(), 1)
  assert.equal(store.agents[0].id, 'agent')
  await store.ensureAgentKnowledgeBases('agent')
  assert.equal(api.listKnowledgeBases.mock.callCount(), 2)
  store.$dispose()
  emit(change('agent.delete'))
  t.mock.timers.tick(300)
  await flush()
  assert.equal(api.listAgents.mock.callCount(), 1)
})

for (const operation of ['knowledge_base.generate_profile', 'knowledge.delete', 'faq.update_entry', 'wiki.revert']) {
  test(`refreshes KB selectors and invalidates details on ${operation}`, async t => {
    const { store, api, emit } = setup(t)
    await store.fetchKnowledgeBaseById('kb')
    await store.fetchKnowledgeBaseById('kb')
    assert.equal(api.getKnowledgeBaseById.mock.callCount(), 1)
    emit(change(operation, { knowledge_base_id: ['kb'] }))
    t.mock.timers.tick(300)
    await flush()
    assert.equal(api.listKnowledgeBases.mock.callCount(), 1)
    await store.fetchKnowledgeBaseById('kb')
    assert.equal(api.getKnowledgeBaseById.mock.callCount(), 2)
  })
}

test('refreshes the model selectors on a model change', async t => {
  const { store, api, emit } = setup(t)
  emit(change('model.update'))
  t.mock.timers.tick(300)
  await flush()
  assert.equal(api.listModels.mock.callCount(), 1)
  assert.equal(store.allModels[0].id, 'model')
  assert.equal(api.listAgents.mock.callCount(), 0)
})

test('ignores unknown areas', async t => {
  const { api, emit } = setup(t)
  emit(change('unknown.update'))
  t.mock.timers.tick(300)
  await flush()
  assert.equal(api.listAgents.mock.callCount(), 0)
  assert.equal(api.listKnowledgeBases.mock.callCount(), 0)
  assert.equal(api.listModels.mock.callCount(), 0)
})

test('sandbox failures do not mark an empty result loaded or replace an existing snapshot', async t => {
  const { api, store } = setup(t)
  const success = api.listSandboxConfigs
  const fail = async () => { throw new Error('offline') }
  api.listSandboxConfigs = fail
  await assert.rejects(store.ensureSandboxConfigs(), /offline/)
  assert.equal(store.isLoaded('sandboxConfigs'), false)
  api.listSandboxConfigs = success
  await store.ensureSandboxConfigs()
  api.listSandboxConfigs = fail
  await assert.rejects(store.ensureSandboxConfigs(true), /offline/)
  assert.equal(store.sandboxConfigs[0].id, 'config')
})

test('editor retries failed skills, isolates scopes and degrades optional dependencies', async t => {
  const f = setup(t)
  const fail = async () => { throw new Error('offline') }
  const data = async () => ({ data: [] })
  const skills = { listSkills: async () => ({ data: [{ name: 'skill' }] }) }
  const agent = {
    getAgentTools: async () => ({ data: { tools: [] } }),
    getAgentTypePresets: data, getPlaceholders: data,
  }
  const { useEditorResourcesStore } = f.evaluate(readFileSync(new URL('./editorResources.ts', import.meta.url), 'utf8'), {
    vue, pinia, '@/api/system': { getStorageEngineStatus: data, getStorageEngineConfig: data, getPromptTemplates: data },
    '@/api/skill': skills, '@/api/agent': agent, '@/api/retrieval': { getTenantRetrievalConfig: data },
    '@/api/mcp-service': { listMCPServices: fail }, './resourceCache': resources, './storageEngineAccess': {},
  })
  const store = useEditorResourcesStore()
  const success = skills.listSkills
  skills.listSkills = fail
  await assert.rejects(store.ensureSkills('A'), /offline/)
  assert.equal(store.skillsConfigId, '')
  skills.listSkills = success
  await store.ensureSkills('A')
  skills.listSkills = fail
  await assert.rejects(store.ensureSkills('A'), /offline/)
  assert.equal(store.skills[0].name, 'skill')
  await assert.rejects(store.ensureSkills('B'), /offline/)
  assert.equal(store.skills.length, 0)
  assert.equal(await store.prefetchAgentEditorDeps(), false)
  agent.getAgentTools = fail
  await assert.rejects(store.prefetchAgentEditorDeps(), /offline/)
})
