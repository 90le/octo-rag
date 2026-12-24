import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { createRequire } from 'node:module'
import { runInNewContext } from 'node:vm'
import test from 'node:test'
import { compileScript, parse } from '@vue/compiler-sfc'
import ts from 'typescript'
import * as vue from 'vue'

const require = createRequire(import.meta.url)
const renderer = vue.createRenderer<any, any>({
  createElement: () => ({}), createText: () => ({}), createComment: () => ({}),
  insert() {}, remove() {}, setElementText() {}, setText() {}, patchProp() {},
  parentNode: () => null, nextSibling: () => null,
})

function fixture() {
  const dialogs: any[] = []
  const navigations: unknown[] = []
  const warnings: string[] = []
  const window = Object.assign(new EventTarget(), { setInterval, clearInterval })
  class HTMLElement {
    isConnected = true
    focus() { document.activeElement = this }
  }
  const overlays: { style: { display: string }; getClientRects(): number[] }[] = []
  const document = { activeElement: new HTMLElement(), querySelectorAll: () => overlays }
  const errors: unknown[][] = []
  const ui = vue.reactive({ showSettingsModal: false })
  const permission = vue.reactive({ admin: true })
  const resources = {
    agentTypePresets: [], promptTemplates: null, storageStatus: [], skillCatalog: [],
    parserEngines: [
      { Name: 'builtin', Available: true, FileTypes: ['pdf', 'xlsx'] },
      { Name: 'anydoc', Available: true, FileTypes: ['pdf', 'xlsx'] },
    ],
    async prefetchAgentEditorDeps() { return true }, async ensureSkills() {}, async ensureSkillCatalog() {},
    async ensureParserEngines(_force = false) {},
    async ensureStorageEngine() {}, resolveUsableStorageProvider: () => 'local',
  }
  const chat = {
    allModels: [{ id: 'model', type: 'KnowledgeQA', is_default: true, capabilities: { thinking_levels: ['auto', 'high'] } }],
    rawKnowledgeBases: [], webSearchProviders: [], sandboxConfigs: [],
    async ensureModels() {}, async ensureKnowledgeBases() {},
    async ensureWebSearchProviders() {}, async ensureSandboxConfigs() {},
  }
  const modules: Record<string, any> = {
    vue,
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key, locale: vue.ref('en') }) },
    'vue-router': { useRouter: () => ({ push: (to: unknown) => navigations.push(to) }) },
    pinia: { storeToRefs: vue.toRefs },
    'tdesign-vue-next': {
      DialogPlugin: { confirm: (options: any) => { dialogs.push(options); return { destroy() {} } } },
      MessagePlugin: { success() {}, error() {}, warning(message: string) { warnings.push(message) } },
    },
    '@/stores/ui': { useUIStore: () => ui },
    '@/stores/auth': { useAuthStore: () => ({ effectiveTenantId: 7, hasRole: () => permission.admin }) },
    '@/stores/organization': { useOrganizationStore: () => ({ sharedKnowledgeBases: [] }) },
    '@/stores/chatResources': { useChatResourcesStore: () => chat },
    '@/stores/editorResources': { useEditorResourcesStore: () => resources },
    '@/stores/deploymentCapabilities': {
      useDeploymentCapabilitiesStore: () => ({ isSupported: () => true, async ensureLoaded() {} }),
    },
    '@/api/agent': { listIMChannels: async () => ({ data: [] }) },
    '@/api/chat/collaboration': {
      getCollaborationPolicy: async () => ({ data: { revision: '', view: {} } }),
      previewCollaborationPolicy: async () => ({ data: { revision: '', view: {} } }),
    },
    '@/utils/collaborationPolicy': { sameEffectivePolicy: () => true },
    '@/api/assistant': { ASSISTANT_ACCESS_LEVELS: ['read_only', 'confirm', 'auto_write'] },
    '@/api/embed': { listEmbedChannels: async () => ({ data: [] }) },
    '@/api/skill': {},
    '@/api/initialization': {},
    '@/api/knowledge-base': { mergeImageActions: () => ({ ocr: { on: [], on_unobserved: true } }) },
    '@/api/system': { isNamedSandboxBackend: () => true },
    '@/utils/clipboard': { copyWithToast() {} },
  }
  function evaluate(code: string) {
    const exports: any = {}
    const compiled = ts.transpileModule(code, {
      compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
    }).outputText
    runInNewContext(compiled, {
      exports, setTimeout, clearTimeout, CustomEvent,
      console: { ...console, error: (...args: unknown[]) => errors.push(args) },
      window, document, HTMLElement,
      require(name: string) {
        if (modules[name]) return modules[name]
        if (name.endsWith('.vue')) return { default: {} }
        if (name.startsWith('@/')) return require('../' + name.slice(2))
        return require(name)
      },
    })
    return exports
  }
  modules['@/composables/useAssistantPageContext'] = { useAssistantPageContext() {} }
  modules['@/composables/useModalShell'] = evaluate(readFileSync(new URL('./useModalShell.ts', import.meta.url), 'utf8'))
  modules['@/utils/assistantDataChange'] = evaluate(readFileSync(new URL('../utils/assistantDataChange.ts', import.meta.url), 'utf8'))
  function mount(path: string, props: Record<string, any>) {
    const { descriptor } = parse(readFileSync(new URL(path, import.meta.url), 'utf8'))
    const script = compileScript(descriptor, { id: 'dirty-test' }).content
      .replace('__expose();', '')
      .replace('return __returned__', '__expose(__returned__); return __returned__')
    const component = evaluate(script).default
    component.render = () => null
    const instance = vue.ref<any>()
    const app = renderer.createApp({ render: () => vue.h(component, { ...props, ref: instance }) })
    app.mount({})
    return { vm: instance.value, unmount: () => { app.unmount(); assert.deepEqual(errors, []) } }
  }
  function shell(visible: vue.Ref<boolean>, ignoreEscape?: () => boolean) {
    const app = renderer.createApp({
      setup() {
        modules['@/composables/useModalShell'].useModalShell({
          visible: () => visible.value, close: () => { visible.value = false }, ignoreEscape,
        })
        return () => null
      },
    })
    app.mount({})
    return () => app.unmount()
  }
  function escape(flags = {}) {
    window.dispatchEvent(Object.assign(new Event('keydown'), { key: 'Escape', ...flags }))
  }
  return { shell, escape, document, HTMLElement, overlays, mount, dialogs, resources, chat, ui, warnings, navigations, api: modules['@/api/agent'], skills: modules['@/api/skill'], permission, emit: modules['@/utils/assistantDataChange'].emitAssistantDataChange }
}

test('Escape follows opening order and restores each trigger after the DOM update', async t => {
  const f = fixture()
  const inner = vue.ref(false), outer = vue.ref(false)
  const trigger = f.document.activeElement, nestedTrigger = new f.HTMLElement()
  t.after(f.shell(inner))
  t.after(f.shell(outer))
  outer.value = true
  nestedTrigger.focus()
  inner.value = true
  new f.HTMLElement().focus()
  f.escape()
  f.escape({ repeat: true })
  assert.equal(inner.value, false)
  assert.equal(outer.value, true)
  await vue.nextTick()
  assert.equal(f.document.activeElement, nestedTrigger)
  f.escape()
  await vue.nextTick()
  assert.equal(outer.value, false)
  assert.equal(f.document.activeElement, trigger)
})

test('an ignored or overlaid Escape never falls through and unmount skips a detached trigger', async t => {
  const f = fixture()
  const outer = vue.ref(true), inner = vue.ref(true)
  t.after(f.shell(outer))
  const trigger = new f.HTMLElement()
  trigger.focus()
  let ignore = true
  const unmount = f.shell(inner, () => ignore)
  f.escape()
  ignore = false
  assert.ok(inner.value && outer.value)
  f.overlays.push({ style: { display: 'none' }, getClientRects: () => [] },
    { style: { display: '' }, getClientRects: () => [1] })
  f.escape()
  assert.ok(inner.value && outer.value)
  f.overlays.pop()
  trigger.isConnected = false
  const active = new f.HTMLElement()
  active.focus()
  unmount()
  await vue.nextTick()
  assert.equal(f.document.activeElement, active)
  f.escape()
  assert.equal(outer.value, false)
})

async function settle() {
  // Drain asynchronous resource loading plus the Vue watchers it triggers.
  await new Promise<void>(resolve => setImmediate(resolve))
  await vue.nextTick()
}

test('agent creation prefills vision and ASR defaults without enabling uploads or replacing explicit choices', async () => {
  const f = fixture()
  f.chat.allModels.push(
    { id: 'vision', type: 'VLLM', is_default: true, capabilities: { thinking_levels: [] } },
    { id: 'asr', type: 'ASR', is_default: true, capabilities: { thinking_levels: [] } },
  )
  const props = vue.reactive({ visible: false, mode: 'create' })
  const { vm, unmount } = f.mount('../views/agent/AgentEditorModal.vue', props)
  try {
    props.visible = true
    await settle()
    assert.equal(vm.formData.config.vlm_model_id, 'vision')
    assert.equal(vm.formData.config.asr_model_id, 'asr')
    assert.ok(!vm.formData.config.image_upload_enabled)
    assert.ok(!vm.formData.config.audio_upload_enabled)
    vm.formData.config.vlm_model_id = 'explicit-vision'
    vm.formData.config.asr_model_id = 'explicit-asr'
    vm.applyDefaultModelsIfEmpty()
    assert.equal(vm.formData.config.vlm_model_id, 'explicit-vision')
    assert.equal(vm.formData.config.asr_model_id, 'explicit-asr')
  } finally { unmount() }
})

test('KB defaults prefill only a new form and leave image parsing and transcription off', async () => {
  const f = fixture()
  for (const type of ['Embedding', 'VLLM', 'ASR']) {
    f.chat.allModels.push({ id: type, type, is_default: true, capabilities: { thinking_levels: [] } })
  }
  const props = vue.reactive({ visible: false, mode: 'create' })
  const { vm, unmount } = f.mount('../views/knowledge/KnowledgeBaseEditorModal.vue', props)
  try {
    props.visible = true
    await settle()
    assert.equal(vm.formData.modelConfig.llmModelId, 'model')
    assert.equal(vm.formData.modelConfig.embeddingModelId, 'Embedding')
    assert.equal(vm.formData.multimodalConfig.vllmModelId, 'VLLM')
    assert.equal(vm.formData.asrConfig.modelId, 'ASR')
    assert.equal(vm.formData.multimodalConfig.enabled, false)
    assert.equal(vm.formData.asrConfig.enabled, false)
    assert.equal(vm.modalShell.isDirty(), false)
    vm.formData.multimodalConfig.vllmModelId = 'custom-vision'
    vm.applyDefaultModelsIfEmpty()
    assert.equal(vm.formData.multimodalConfig.vllmModelId, 'custom-vision')
    vm.savedKbId = 'created'
    vm.formData.asrConfig.modelId = ''
    vm.applyDefaultModelsIfEmpty()
    assert.equal(vm.formData.asrConfig.modelId, '', 'do not apply new defaults to an existing knowledge base')
  } finally { unmount() }
})

for (const mode of ['edit', 'create'] as const) {
  test(`${mode}: initialization stays clean, while real edits require confirmation`, async () => {
    const f = fixture()
    const props = vue.reactive({
      visible: false, mode,
      agent: { id: 'agent', name: 'Original', config: { model_id: 'model', thinking: false } },
      'onUpdate:visible': (value: boolean) => { props.visible = value },
    })
    const { vm, unmount } = f.mount('../views/agent/AgentEditorModal.vue', props)
    try {
      props.visible = true
      await settle()
      assert.equal(vm.editorInitializing, false)
      assert.equal(vm.formData.config.reasoning_effort, 'auto', 'always-on model normalizes the initial off value')
      assert.equal(vm.modalShell.isDirty(), false)
      vm.modalShell.requestClose()
      assert.equal(props.visible, false)
      assert.equal(f.dialogs.length, 0)
      await settle()
      props.visible = true
      await settle()
      const name = vm.formData.name
      vm.formData.name = 'Changed'
      await vue.nextTick()
      vm.modalShell.requestClose()
      assert.equal(f.dialogs.length, 1)
      assert.equal(props.visible, true)
      f.dialogs[0].onClose()
      vm.formData.name = name
      await vue.nextTick()
      assert.equal(vm.modalShell.isDirty(), false, 'reverting an edit restores the clean state')
      vm.formData.config.temperature += 0.1
      vm.modalShell.requestClose()
      assert.equal(f.dialogs.length, 2)
      f.dialogs[1].onConfirm()
      assert.equal(props.visible, false)
    } finally { unmount() }
  })
}

test('closing during initialization does not warn or let a stale load replace the next baseline', async () => {
  const f = fixture()
  let release!: () => void
  const pending = new Promise<void>(resolve => { release = resolve })
  f.resources.ensureSkills = () => pending
  const props = vue.reactive({
    visible: false, mode: 'edit', agent: { id: 'agent', name: 'Original', config: { model_id: 'model' } },
    'onUpdate:visible': (value: boolean) => { props.visible = value },
  })
  const { vm, unmount } = f.mount('../views/agent/AgentEditorModal.vue', props)
  try {
    props.visible = true
    await settle()
    assert.equal(vm.editorInitializing, true)
    vm.modalShell.requestClose()
    assert.equal(props.visible, false)
    assert.equal(f.dialogs.length, 0)
    await settle()
    f.resources.ensureSkills = async () => {}
    props.visible = true
    await settle()
    vm.formData.name = 'Keep this edit'
    release()
    await settle()
    assert.equal(vm.modalShell.isDirty(), true)
  } finally { release(); unmount() }
})

for (const savedRules of [[], [{ file_types: ['xlsx'], engine: 'builtin', xlsx_first_row_as_header: true }]]) {
  test(`parser loading and refresh preserve ${savedRules.length ? 'partial' : 'empty'} saved rules`, async () => {
    const f = fixture()
    let release!: () => void
    f.resources.ensureParserEngines = () => new Promise<void>(resolve => { release = resolve })
    const updates: any[] = []
    const props = vue.reactive({
      parserEngineRules: savedRules,
      'onUpdate:parserEngineRules': (rules: any[]) => { updates.push(rules); props.parserEngineRules = rules },
    })
    const { vm, unmount } = f.mount('../views/knowledge/settings/KBParserSettings.vue', props)
    try {
      release()
      await settle()
      assert.equal(vm.getEngineForGroup(['pdf']), 'builtin', 'defaults are still displayed')
      assert.equal(updates.length, 0, 'loading must not mutate the parent form')
      f.ui.showSettingsModal = true
      await vue.nextTick()
      f.ui.showSettingsModal = false
      await vue.nextTick()
      release()
      await settle()
      assert.equal(updates.length, 0, 'refreshing available engines is not a user edit')
      vm.handleEngineChange(['pdf'], 'anydoc')
      await vue.nextTick()
      assert.equal(updates.length, 1)
      assert.equal(updates[0].find((r: any) => r.file_types.includes('pdf')).engine, 'anydoc')
      if (savedRules.length) {
        assert.equal(updates[0].find((r: any) => r.file_types.includes('xlsx')).xlsx_first_row_as_header, true)
      }
      vm.handleXLSXFirstRowAsHeaderChange(['xlsx'], false)
      assert.equal(updates.length, 2)
      assert.equal(updates[1].find((r: any) => r.file_types.includes('xlsx')).xlsx_first_row_as_header, false)
    } finally { unmount() }
  })
}

test('assistant changes warn without overwriting unsaved agent settings', async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const f = fixture()
  const props = vue.reactive({
    visible: false, mode: 'edit',
    agent: { id: 'agent', name: 'Original', config: { model_id: 'model' } },
  })
  const { vm, unmount } = f.mount('../views/agent/AgentEditorModal.vue', props)
  t.after(unmount)
  props.visible = true
  await settle()
  vm.formData.name = 'unsaved draft'
  const emit = (operation: string, agentIds: string[]) => f.emit({
    operation, area: 'agent', ids: { agent_id: agentIds },
  })
  emit('agent.update', ['other'])
  emit('agent.copy', ['agent', 'copy'])
  t.mock.timers.tick(300)
  assert.deepEqual(f.warnings, [])
  emit('agent.update', ['agent'])
  t.mock.timers.tick(300)
  assert.deepEqual(f.warnings, ['agent.editor.assistantChanged'])
  emit('agent.delete', ['agent'])
  t.mock.timers.tick(300)
  assert.deepEqual(f.warnings, ['agent.editor.assistantChanged', 'agent.editor.assistantDeleted'])
  assert.equal(vm.formData.name, 'unsaved draft')
  assert.equal(vm.modalShell.isDirty(), true)
  props.visible = false
  await settle()
  emit('agent.update', ['agent'])
  t.mock.timers.tick(300)
  assert.equal(f.warnings.length, 2)
})

// Engine FileTypes copied from internal/infrastructure/docparser/engines.go, so
// a drift between the registry and the frontend default routing shows up here
// rather than as a "(default)" badge that fails on upload.
const registryEngines = [
  {
    Name: 'builtin', Available: true,
    FileTypes: ['docx', 'doc', 'wps', 'pdf', 'md', 'markdown', 'mdx', 'xlsx', 'xls', 'et', 'pptx', 'ppt', 'dps', 'epub',
      'html', 'htm', 'mhtml', 'xmind', 'jpg', 'jpeg', 'png', 'gif', 'bmp', 'tiff', 'webp',
      'mp3', 'wav', 'm4a', 'flac', 'ogg'],
  },
  {
    Name: 'simple', Available: true,
    FileTypes: ['md', 'markdown', 'mdx', 'txt', 'csv', 'json', 'jpg', 'jpeg', 'png', 'gif', 'bmp',
      'tiff', 'webp', 'mp3', 'wav', 'm4a', 'flac', 'ogg'],
  },
  { Name: 'anydoc', Available: true, FileTypes: ['docx', 'doc', 'wps', 'xlsx', 'xls', 'et', 'pptx', 'ppt', 'dps', 'pdf', 'docm', 'odp', 'ods', 'odt', 'pptm', 'rtf', 'xlsm'] },
  { Name: 'markitdown', Available: true, FileTypes: ['docx', 'wps', 'pptx', 'ppt', 'dps', 'et'] },
  { Name: 'mineru', Available: true, FileTypes: ['pdf', 'docx', 'doc', 'pptx', 'ppt', 'xlsx'] },
]

async function mountParserSettings(engines: any[]) {
  const f = fixture()
  f.resources.parserEngines = engines
  const props = vue.reactive({ parserEngineRules: [], 'onUpdate:parserEngineRules': () => {} })
  const { vm, unmount } = f.mount('../views/knowledge/settings/KBParserSettings.vue', props)
  await settle()
  return { vm, unmount }
}

test('the default engine badge follows the backend per-type routing', async () => {
  const { vm, unmount } = await mountParserSettings(registryEngines)
  try {
    // PDF is the case anydoc cannot model: engines.go keeps it on builtin.
    assert.equal(vm.getEngineForGroup(['pdf']), 'builtin')
    for (const group of [['md', 'markdown', 'mdx'], ['txt'], ['csv'], ['json'], ['jpg', 'jpeg', 'png']]) {
      assert.equal(vm.getEngineForGroup(group), 'simple', `${group} stays on the Go reader`)
    }
    for (const group of [['docx', 'doc', 'wps'], ['xlsx', 'xls', 'et']]) {
      assert.equal(vm.getEngineForGroup(group), 'builtin')
    }
    assert.equal(vm.getEngineForGroup(['pptx', 'ppt', 'dps']), 'markitdown')
    assert.equal(vm.getEngineForGroup(['docm', 'odt', 'xlsm']), 'anydoc')
    assert.equal(vm.getEngineForGroup(['doc', 'docm']), '')
    assert.equal(vm.getEngineForGroup(['mhtml']), 'builtin', 'anydoc does not claim mhtml')
  } finally { unmount() }
})

test('with anydoc unavailable only ppt/pptx/dps leave builtin for a pinned engine', async () => {
  const { vm, unmount } = await mountParserSettings(
    registryEngines.map(e => (e.Name === 'anydoc' ? { ...e, Available: false } : e)),
  )
  try {
    assert.equal(vm.getEngineForGroup(['pdf']), 'builtin')
    assert.equal(vm.getEngineForGroup(['pptx', 'ppt', 'dps']), 'markitdown', 'knowledgebase.go pins ppt/pptx/dps')
    assert.equal(vm.getEngineForGroup(['docx', 'doc', 'wps']), 'builtin')
    assert.equal(vm.getEngineForGroup(['xlsx', 'xls', 'et']), 'builtin')
    assert.equal(vm.getEngineForGroup(['md', 'markdown']), 'simple')
  } finally { unmount() }
})

test('selecting an engine that supports a subset of group extensions only binds supported ones', async () => {
  let emitted: any[] = []
  const f = fixture()
  f.resources.parserEngines = registryEngines
  const props = vue.reactive({
    parserEngineRules: [],
    'onUpdate:parserEngineRules': (rules: any[]) => { emitted = rules },
  })
  const { vm, unmount } = f.mount('../views/knowledge/settings/KBParserSettings.vue', props)
  await settle()
  try {
    const group = ['docx', 'doc', 'wps']
    const option = vm.getEngineOptions(group).find((o: any) => o.value === 'mineru')
    assert.match(option.selectLabel, /\.docx, \.doc$/)
    vm.handleEngineChange(group, 'mineru')
    const mineruRule = emitted.find(r => r.engine === 'mineru')
    assert.deepEqual([...(mineruRule?.file_types || [])], ['docx', 'doc'])
  } finally { unmount() }
})

test('editing another group preserves pre-existing wps rule when office group uses mineru', async () => {
  let emitted: any[] = []
  const f = fixture()
  f.resources.parserEngines = registryEngines
  const props = vue.reactive({
    parserEngineRules: [
      { file_types: ['docx', 'doc'], engine: 'mineru' },
      { file_types: ['wps'], engine: 'builtin' },
    ],
    'onUpdate:parserEngineRules': (rules: any[]) => { emitted = rules },
  })
  const { vm, unmount } = f.mount('../views/knowledge/settings/KBParserSettings.vue', props)
  await settle()
  try {
    vm.handleEngineChange(['pdf'], 'mineru')
    const wpsRule = emitted.find(r => [...r.file_types].includes('wps'))
    assert.equal(wpsRule?.engine, 'builtin')
    assert.deepEqual([...(wpsRule?.file_types || [])], ['wps'])
  } finally { unmount() }
})

test('changing a partial Office rule keeps other engines and spreadsheet headers independent', async () => {
  let emitted: any[] = []
  const f = fixture()
  f.resources.parserEngines = registryEngines
  const props = vue.reactive({
    parserEngineRules: [
      { file_types: ['wps'], engine: 'builtin' },
      { file_types: ['docx', 'doc'], engine: 'markitdown' },
      { file_types: ['xlsx'], engine: 'builtin', xlsx_first_row_as_header: true },
      { file_types: ['et'], engine: 'builtin', xlsx_first_row_as_header: false },
    ],
    'onUpdate:parserEngineRules': (rules: any[]) => { emitted = rules },
  })
  const { vm, unmount } = f.mount('../views/knowledge/settings/KBParserSettings.vue', props)
  await settle()
  try {
    vm.handleEngineChange(['docx', 'doc', 'wps'], 'mineru')
    assert.equal(vm.getEngineForGroup(['docx', 'doc', 'wps']), 'mineru')
    const rule = (ext: string) => emitted.find(r => r.file_types.includes(ext))
    assert.equal(rule('wps')?.engine, 'builtin')
    assert.equal(rule('docx')?.engine, 'mineru')
    assert.equal(rule('et')?.xlsx_first_row_as_header, false)
    assert.equal(rule('xlsx')?.xlsx_first_row_as_header, true)
    vm.handleEngineChange(['xlsx', 'xls', 'et'], 'anydoc')
    vm.handleEngineChange(['xlsx', 'xls', 'et'], 'builtin')
    assert.equal(rule('et')?.xlsx_first_row_as_header, false)
    assert.equal(rule('xlsx')?.xlsx_first_row_as_header, true)
    vm.handleXLSXFirstRowAsHeaderChange(['xlsx', 'xls', 'et'], true)
    assert.equal(rule('et')?.xlsx_first_row_as_header, true)
    assert.equal(rule('xls')?.xlsx_first_row_as_header, true)
    assert.equal(props.parserEngineRules[3].xlsx_first_row_as_header, false)
  } finally { unmount() }
})

test('a WPS-only upload exposes only engines that can parse that extension', async () => {
  const f = fixture()
  f.resources.parserEngines = registryEngines
  const { vm, unmount } = f.mount('../views/knowledge/settings/KBParserSettings.vue', {
    relevantExtensions: ['.WPS'], embedded: true,
  })
  await settle()
  try {
    assert.equal(vm.fileTypeGroups.length, 1)
    const extensions = vm.fileTypeGroups[0].extensions
    assert.deepEqual([...extensions], ['wps'])
    assert.equal(vm.getEngineOptions(extensions).some((o: any) => o.value === 'mineru'), false)
    assert.equal(vm.getEngineForGroup(extensions), 'builtin')
  } finally { unmount() }
})

test('prompt actions are limited to editable local agent forms', async () => {
  const f = fixture()
  const props = vue.reactive({
    visible: false, mode: 'edit', readOnly: false,
    agent: { id: 'agent', tenant_id: 7, name: 'Local', config: { model_id: 'model' } },
  })
  const { vm, unmount } = f.mount('../views/agent/AgentEditorModal.vue', props)
  try {
    assert.equal(vm.canAssistEditor, false)
    props.visible = true
    await settle()
    assert.equal(vm.canAssistEditor, true)
    props.readOnly = true
    await settle()
    assert.equal(vm.canAssistEditor, false)
    props.agent.tenant_id = 8
    props.readOnly = false
    await settle()
    assert.equal(vm.canAssistEditor, false)
    props.visible = false
    await settle()
    props.mode = 'create'
    props.visible = true
    await settle()
    assert.equal(vm.canAssistEditor, true)
  } finally { unmount() }
})

test('optional editor dependency failure preserves a usable draft', async t => {
  const f = fixture()
  f.chat.ensureSandboxConfigs = async () => { throw new Error('temporarily unavailable') }
  const props = vue.reactive({
    visible: false, mode: 'edit', agent: { id: 'agent', name: 'Original', config: { model_id: 'model' } },
    'onUpdate:visible': (value: boolean) => { props.visible = value },
  })
  const { vm, unmount } = f.mount('../views/agent/AgentEditorModal.vue', props)
  t.after(unmount)
  props.visible = true
  await settle()
  assert.equal(props.visible, true)
  assert.equal(vm.formData.name, 'Original')
  assert.equal(vm.editorInitializing, false)
  assert.deepEqual(f.warnings, ['agentEditor.partialLoad'])
})

test('a lazy editor arriving with visible already true initializes its draft on first mount', async t => {
  const f = fixture()
  const props = vue.reactive({
    visible: true, mode: 'edit', agent: { id: 'agent', name: 'First open', config: { model_id: 'model' } },
  })
  const { vm, unmount } = f.mount('../views/agent/AgentEditorModal.vue', props)
  t.after(unmount)
  await settle()
  assert.equal(vm.formData.name, 'First open')
  assert.equal(vm.editorInitializing, false)
  assert.equal(vm.modalShell.isDirty(), false)
})

function editableAgent(readOnly = false) {
  return vue.reactive({
    visible: true, readOnly, mode: 'edit', agent: {
      id: 'agent', name: 'Original', config: {
        model_id: 'model', agent_mode: 'quick-answer', system_prompt: 'ask', context_template: 'context',
        allowed_tools: ['read_document'], max_iterations: 7,
      },
    },
  })
}

test('agent initialization and mode round trips preserve selected and explicitly empty tools', async t => {
  const f = fixture()
  const { vm, unmount } = f.mount('../views/agent/AgentEditorModal.vue', editableAgent())
  t.after(unmount)
  await settle()
  assert.deepEqual(Array.from(vm.formData.config.allowed_tools), ['read_document'])
  assert.equal(vm.formData.config.max_iterations, 7)
  vm.agentMode = 'smart-reasoning'
  await settle()
  for (const chosen of [['read_document'], []]) {
    vm.formData.config.allowed_tools = chosen
    vm.agentMode = 'quick-answer'
    await settle()
    vm.agentMode = 'smart-reasoning'
    await settle()
    assert.deepEqual(Array.from(vm.formData.config.allowed_tools), chosen)
  }
})

test('empty intent text stays editable and failed saves only normalize a detached payload', async t => {
  const f = fixture()
  let submitted: any
  f.api.updateAgent = async (_id: string, payload: any) => {
    submitted = payload
    throw { status: 409 }
  }
  const { vm, unmount } = f.mount('../views/agent/AgentEditorModal.vue', editableAgent())
  t.after(unmount)
  await settle()
  vm.intentPromptTemplates = [{ id: 'intent', content: 'default' }]
  await settle()
  assert.equal(vm.intentEditorValue, 'default')
  vm.intentEditorValue = 'draft'
  await settle()
  vm.intentEditorValue = ''
  await settle()
  assert.equal(vm.intentEditorValue, '')
  vm.formData.config.question_suggestions.starters.items = ['  first  ', '']
  const before = JSON.stringify(vm.formData)
  await vm.handleSave()
  assert.equal(vm.externalChange, 'changed')
  assert.equal(JSON.stringify(vm.formData), before)
  assert.equal(submitted.config.intent_prompts, undefined)
  assert.deepEqual(Array.from(submitted.config.question_suggestions.starters.items), ['first'])
  assert.equal(vm.modalShell.isDirty(), true)
  vm.resetCurrentIntentPrompt()
  assert.equal(vm.intentEditorValue, 'default')
})

test('concurrent agent refresh requires discard and rejects responses from a previous visit', async t => {
  const f = fixture()
  const props = editableAgent()
  const { vm, unmount } = f.mount('../views/agent/AgentEditorModal.vue', props)
  t.after(unmount)
  await settle()
  vm.formData.name = 'Draft'
  const response = { data: { ...props.agent, name: 'Recent' } }
  f.api.getAgentById = async () => response
  await vm.reloadChangedAgent()
  assert.equal(vm.formData.name, 'Draft')
  f.dialogs.at(-1).onClose()
  assert.equal(vm.formData.name, 'Draft')
  await vm.reloadChangedAgent()
  f.dialogs.at(-1).onConfirm()
  await settle()
  assert.equal(vm.formData.name, 'Recent')
  assert.equal(vm.modalShell.isDirty(), false)
  let finish!: (value: unknown) => void
  f.api.getAgentById = () => new Promise(resolve => { finish = resolve })
  const stale = vm.reloadChangedAgent()
  props.visible = false
  await settle()
  props.visible = true
  await settle()
  finish(response)
  await stale
  assert.equal(vm.formData.name, 'Original')
})

test('integration navigation honors unsaved changes and read-only cannot install or save', async t => {
  const f = fixture()
  const props = editableAgent()
  const { vm, unmount } = f.mount('../views/agent/AgentEditorModal.vue', props)
  t.after(unmount)
  await settle()
  vm.formData.name = 'Draft'
  vm.gotoIntegrations('im')
  assert.equal(f.navigations.length, 0)
  f.dialogs.at(-1).onClose()
  vm.gotoIntegrations('embed')
  f.dialogs.at(-1).onConfirm()
  assert.equal(f.navigations.length, 1)
  props.readOnly = true
  await settle()
  assert.equal(vm.canInstallSkills, false)
  assert.equal(vm.canUpgradeSkillRow({ upgradable: true }), false)
  assert.equal(vm.canInstallSkillRow({ installed: false }), false)
  let writes = 0
  f.api.updateAgent = async () => { writes++ }
  await vm.handleSave()
  assert.equal(writes, 0)
})

test('prompt keyboard delegation follows replaced textareas and releases pending timers', async t => {
  t.mock.timers.enable({ apis: ['setTimeout'] })
  const f = fixture()
  const props = editableAgent()
  const { vm, unmount } = f.mount('../views/agent/AgentEditorModal.vue', props)
  await settle()
  vm.placeholderData.system_prompt = [{ name: 'a' }, { name: 'b' }, { name: 'c' }]
  const press = (target: object) => vm.onPromptKeydown({
    key: 'ArrowDown', target, preventDefault() {}, stopPropagation() {},
  })
  const old = {}, current = {}
  vm.promptTextareaRef = { $el: { querySelector: () => old } }
  vm.showPlaceholderPopup = true
  press(old)
  assert.equal(vm.selectedPlaceholderIndex, 1)
  props.visible = false
  await settle()
  props.visible = true
  await settle()
  vm.promptTextareaRef = { $el: { querySelector: () => current } }
  vm.showPlaceholderPopup = true
  press(old)
  assert.equal(vm.selectedPlaceholderIndex, 1)
  press(current)
  assert.equal(vm.selectedPlaceholderIndex, 2)
  vm.handlePromptInput()
  vm.handleIntentPromptInput()
  unmount()
  t.mock.timers.tick(100)
})

async function skillEditor(t: { after: (fn: () => void) => void }) {
  const f = fixture()
  const props = editableAgent()
  Object.assign(props.agent.config, { sandbox_config_id: 'box-a', agent_mode: 'smart-reasoning' })
  Object.assign(f.chat, { sandboxConfigs: [{ id: 'box-a', name: 'A' }, { id: 'box-b', name: 'B' }] })
  const { vm, unmount } = f.mount('../views/agent/AgentEditorModal.vue', props)
  t.after(unmount)
  await settle()
  const skill = { id: 'skill', name: 'Tool', installations: [{ sandbox_config_id: 'box-a', skill_id: 'installed-a' }] }
  return { ...f, vm, props, skill }
}

test('missing installation ID cannot open the previous sandbox or navigate after a read-only reopen', async t => {
  const f = await skillEditor(t)
  let finish!: () => void
  f.resources.ensureSkills = () => new Promise<void>(resolve => { finish = resolve })
  const stale = f.vm.openSkillInstallProgress({ ...f.skill, installations: [] })
  f.props.visible = false
  await settle()
  f.resources.ensureSkills = async () => {}
  f.props.agent.id = 'another'
  f.props.readOnly = true
  f.props.visible = true
  await settle()
  f.vm.skillCatalog = [f.skill]
  finish()
  await stale
  await f.vm.openSkillInstallProgress(f.skill)
  assert.equal(f.vm.showSkillProgress, false)
  assert.equal(f.vm.skillProgressRecord, null)
  assert.equal(f.vm.skillProgressId, '')
  assert.equal(f.navigations.length, 0)
  assert.equal(f.dialogs.length, 0)
})

test('sandbox progress closes on revocation and cannot revive on a switch away and back', async t => {
  const f = await skillEditor(t)
  await f.vm.openSkillInstallProgress(f.skill)
  assert.equal(f.vm.showSkillProgress, true)
  assert.equal(f.vm.skillProgressId, 'installed-a')
  f.permission.admin = false
  assert.equal(f.vm.showSkillProgress, false)
  assert.equal(f.vm.skillProgressRecord, null)
  f.permission.admin = true
  assert.equal(f.vm.showSkillProgress, false)
  let finish!: () => void
  f.resources.ensureSkills = () => new Promise<void>(resolve => { finish = resolve })
  const stale = f.vm.openSkillInstallProgress({ ...f.skill, installations: [] })
  f.vm.formData.config.sandbox_config_id = 'box-b'
  f.vm.formData.config.sandbox_config_id = 'box-a'
  f.resources.ensureSkills = async () => {}
  f.vm.skillCatalog = [f.skill]
  finish()
  await stale
  assert.equal(f.vm.showSkillProgress, false)
  assert.equal(f.navigations.length, 0)
  assert.equal(f.dialogs.length, 0)
})

test('late install completion cannot refresh another sandbox or release its active install', async t => {
  const f = await skillEditor(t)
  const finish: Array<() => void> = []
  f.skills.installSkillCatalog = () => new Promise(resolve => finish.push(() => resolve({ data: {} })))
  const previous = f.vm.installCatalogToCurrent({ id: 'old', installed: false })
  assert.equal(f.vm.installingCatalogId, 'old')
  f.vm.formData.config.sandbox_config_id = 'box-b'
  await settle()
  const current = f.vm.installCatalogToCurrent({ id: 'new', installed: false })
  let refreshes = 0
  f.resources.ensureSkills = async () => { refreshes++ }
  finish[0]()
  await previous
  assert.equal(refreshes, 0)
  assert.equal(f.vm.installingCatalogId, 'new')
  finish[1]()
  await current
  assert.equal(refreshes, 1)
  assert.equal(f.vm.installingCatalogId, '')
})
