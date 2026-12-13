import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import * as pinia from 'pinia'
import * as vue from 'vue'
import { fixture, flush } from '../test-utils/vueFixture'
import * as images from '../utils/imageProcessingConfig'
import * as defaults from '../utils/modelDefaults'

const source = (file: string) => readFileSync(new URL(file, import.meta.url), 'utf8')

function setup(t: TestContext) {
  const f = fixture(t)
  const auth = vue.reactive({
    user: { id: 'user-a' }, effectiveTenantId: 7, editor: true,
    hasRole: (role: string): boolean => auth.editor && role === 'contributor',
  })
  const api = f.evaluate(source('../api/assistant.ts'), {
    '@/utils/request': { get: async () => ({ data: {} }) },
  })
  const stores = f.evaluate(source('../stores/assistant.ts'), {
    vue, pinia, './auth': { useAuthStore: () => auth }, '@/api/assistant': api,
  })
  const root = pinia.createPinia()
  const assistant = stores.useAssistantStore(root)
  t.after(() => pinia.disposePinia(root))
  const composable = f.evaluate(source('./useAssistantPageContext.ts'), {
    vue, '@/stores/assistant': { useAssistantStore: () => assistant },
  })
  return { f, auth, assistant, composable, toPayload: stores.toPageContextPayload }
}

test('a KB dialog replaces a chat message until it closes and never publishes unsaved fields', async t => {
  const { f, auth, assistant, composable, toPayload } = setup(t)
  const chat = { page: 'chat', chatSessionId: 'session', messageId: 'message' }
  assistant.publishPageContext(Symbol(), chat)
  assistant.setPageSelection({ text: 'Background text' })
  let loaded!: () => void
  const waiting = new Promise<void>(resolve => { loaded = resolve })
  const { vm, close } = f.component(new URL('../views/knowledge/KnowledgeBaseEditorModal.vue', import.meta.url), {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'tdesign-vue-next': { MessagePlugin: { error: assert.fail } },
    '@/config/contextualGuides': { KB_EDITOR_FOCUS_SECTION_EVENT: 'focus' },
    '@/composables/useAssistantPageContext': composable,
    '@/composables/useModalShell': { useModalShell: () => ({ markClean() {} }) },
    '@/utils/imageProcessingConfig': images,
    '@/utils/imageAttrDisplay': {}, '@/utils/modelDefaults': defaults, '@/utils/clipboard': {},
    '@/api/initialization': {},
    '@/api/knowledge-base': {
      getKnowledgeBaseById: async () => {
        await waiting
        return { data: { id: 'local', name: 'Saved name', creator_id: 'user-a', tenant_id: 7, summary_model_id: 'chat' } }
      },
      listKnowledgeFiles: async () => ({ total: 0 }),
      mergeImageActions: () => ({ ocr: { on: [] } }),
      fetchImageAttrSchema: async () => null,
    },
    '@/stores/auth': { useAuthStore: () => auth },
    '@/stores/ui': { useUIStore: () => ({}) },
    '@/stores/chatResources': { useChatResourcesStore: () => ({ allModels: [], async ensureModels() {} }) },
    '@/stores/editorResources': { useEditorResourcesStore: () => ({
      async ensureStorageEngine() {}, resolveUsableStorageProvider: () => 'local',
    }) },
  }, { visible: false, mode: 'edit', kbId: 'local' })
  vm.$.props.visible = true
  await flush()
  assert.equal(assistant.pageContext, null)
  assert.equal(assistant.pageSelection, null)
  loaded()
  await flush()
  assert.equal(vm.canAssistEditor, true)
  vm.formData.name = 'Draft name'
  vm.formData.wikiConfig.contentInstructions = 'Private draft'
  vm.currentSection = 'vectorStore'
  await flush()
  assert.equal(assistant.pageContext.knowledgeBaseName, 'Saved name')
  assert.equal(assistant.pageContext.chatModelId, 'chat')
  assert.deepEqual(JSON.parse(JSON.stringify(toPayload(assistant.pageContext))), {
    page: 'knowledge_base', section: 'vector_store', knowledge_base_id: 'local',
  })
  assistant.setPageSelection({ text: 'Selected in editor' })
  auth.editor = false
  await flush()
  assert.equal(vm.canAssistEditor, false)
  assert.equal(assistant.pageContext, null)
  assert.equal(assistant.pageSelection, null)
  auth.editor = true
  await flush()
  assert.equal(assistant.pageContext.knowledgeBaseId, 'local')
  close()
  assert.deepEqual({ ...assistant.pageContext }, chat)
})

test('an independent dialog wins over a background publisher that finishes loading later', t => {
  const { assistant } = setup(t)
  const editor = Symbol()
  assistant.setPageSelection({ text: 'Background' })
  assistant.publishPageContext(editor, {}, 'dialog')
  assert.equal(assistant.pageSelection, null)
  const wiki = { page: 'wiki', wikiSlug: 'private', wikiIssueIds: ['issue'] }
  assistant.publishPageContext(Symbol(), wiki)
  assert.equal(assistant.pageContext, null)
  assistant.publishPageContext(editor, { page: 'knowledge_base', section: 'basic' }, 'dialog')
  assert.deepEqual({ ...assistant.pageContext }, { page: 'knowledge_base', section: 'basic' })
  assistant.retractPageContext(editor)
  assert.deepEqual({ ...assistant.pageContext }, wiki)
})

test('leaving an agent prompt or changing editors drops the previous selection', t => {
  const { assistant } = setup(t)
  const editor = Symbol()
  assistant.publishPageContext(editor, { page: 'agent_editor', agentId: 'a', section: 'prompts' })
  assistant.setPageSelection({ text: 'Private draft' })
  assistant.publishPageContext(editor, { page: 'agent_editor', agentId: 'a', section: 'models' })
  assert.equal(assistant.pageSelection, null)
  assistant.setPageSelection({ text: 'Model' })
  assistant.publishPageContext(editor, { page: 'agent_editor', agentId: 'b', section: 'models' })
  assert.equal(assistant.pageSelection, null)
  assistant.setPageSelection({ text: 'Another model' })
  assistant.retractPageContext(editor)
  assert.equal(assistant.pageSelection, null)
})

test('disabling page access blocks page metadata and any delayed selection', t => {
  const { assistant } = setup(t)
  assistant.publishPageContext(Symbol(), { page: 'agent_editor', agentId: 'local' })
  assistant.setPageView('Agent')
  assistant.setPageSelection({ text: 'Draft' })
  assert.ok(assistant.contextAttached)
  assistant.setPageAccess(false)
  assistant.setPageSelection({ text: 'Delayed' })
  assert.equal(assistant.contextAttached, false)
  assert.equal(assistant.pageSelection, null)
  assistant.setPageAccess(true)
  assert.equal(assistant.pageSelection, null)
})

for (const identity of ['workspace', 'account']) {
  test('changing the ' + identity + ' drops pending page details and drafts', async t => {
    const { assistant, auth } = setup(t)
    assistant.publishPageContext(Symbol(), { page: 'knowledge_base', knowledgeBaseId: 'local' })
    assistant.setPageSelection({ text: 'Draft' })
    assistant.setPageView('Private view')
    assistant.setPageDraft({ kind: 'model', draft: { type: 'chat' } })
    assistant.open({ query: 'Old request' })
    assistant.setSession('old')
    assistant.ask('Queued from the old page')
    if (identity === 'workspace') auth.effectiveTenantId = 8
    else auth.user.id = 'user-b'
    await flush()
    assert.equal(assistant.pageContext, null)
    assert.equal(assistant.pageSelection, null)
    assert.equal(assistant.pageView, '')
    assert.equal(assistant.takePageDraft('model'), null)
    assert.equal(assistant.takePendingRequest(), null)
    assert.equal(assistant.takeQueuedMessage(), null)
  })
}
