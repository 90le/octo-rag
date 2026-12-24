import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import { compileScript, parse } from '@vue/compiler-sfc'
import ts from 'typescript'
import * as vue from 'vue'
import * as helpers from '../../utils/agentTeam'
import type { CollaborationConfig } from '../../api/chat/collaboration'

const read = (path: string) => readFileSync(new URL(path, import.meta.url), 'utf8')
const editor = compileScript(parse(read('./AgentTeamSettings.vue')).descriptor, { id: 'team' }).content
  .replace('__expose();', '').replace('return __returned__', '__expose(__returned__); return __returned__')

function evaluate(code: string, modules: Record<string, unknown>) {
  const exports: Record<string, any> = {}
  const js = ts.transpileModule(code, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText
  const imports: Record<string, unknown> = { vue, '@/utils/agentTeam': helpers, ...modules }
  runInNewContext(js, { exports, require: (name: string) => imports[name] ?? {} })
  return exports
}

const renderer = vue.createRenderer<any, any>({
  createElement: () => ({}), createText: () => ({}), createComment: () => ({}),
  insert() {}, remove() {}, setElementText() {}, setText() {}, patchProp() {},
  parentNode: () => null, nextSibling: () => null,
})

test('editor preserves agent data on cancel, ignores old loads and revalidates reused templates', async t => {
  const updates: CollaborationConfig[] = []
  let rejectOld!: (error: Error) => void
  const old = new Promise<void>((_, reject) => { rejectOld = reject })
  const policy: CollaborationConfig = { mode: 'auto', max_concurrency: 2, members: [{ name: 'first' }] }
  const props = vue.reactive({
    scope: '7:a', editMembers: true, composer: true, policy,
    resources: { agents: [], models: [], skills: [], knowledgeBases: [] },
    loadResources: () => old,
    'onUpdate:modelValue': (value: CollaborationConfig) => updates.push(value),
  })
  const component = evaluate(editor, {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    '@/utils/teamTemplates': { readTeamTemplates: () => [{ name: 'old', config: {
      mode: 'required', max_concurrency: 4, members: [{ name: 'reader', model_id: 'removed' }],
    } }] },
  }).default
  component.render = () => null
  const ref = vue.ref<any>()
  const app = renderer.createApp({ render: () => vue.h(component, { ...props, ref }) })
  app.mount({})
  t.after(() => app.unmount())
  const vm = ref.value
  vm.open()
  vm.draft.members[0].name = 'edited'
  props.scope = '7:b'
  props.loadResources = () => Promise.resolve()
  await vue.nextTick()
  assert.equal(vm.visible, false)
  assert.equal(policy.members![0]!.name, 'first')
  assert.equal(updates.length, 0)
  vm.open()
  rejectOld(new Error('obsolete'))
  await new Promise<void>(resolve => setImmediate(resolve))
  assert.equal(vm.loadFailed, false)
  vm.selectedTemplate = 'old'
  vm.reuse()
  assert.equal(vm.problem, 'limitsError')
  vm.draft.max_concurrency = 2
  assert.equal(vm.problem, 'unavailable')
  vm.apply()
  assert.equal(updates.length, 0)
  vm.removeMember()
  vm.apply()
  assert.deepEqual(updates, [{
    mode: 'required', max_concurrency: 2, timeout_seconds: 0,
    model_call_limit: 0, token_limit: 0, cost_limit_micros: 0,
    policy_version: 1,
    policy_explicit: ['mode', 'max_concurrency', 'timeout_seconds', 'model_call_limit', 'token_limit', 'cost_limit'],
    members: [],
  }])
})

test('legacy Web view materializes concurrency 3 and confirms without widening', async t => {
  const updates: CollaborationConfig[] = []
  // Shape returned by GET /agents/:id after AgentCollaborationView
  // materializes a pre-v1.4 Web agent (stored row had only mode auto).
  const legacy: CollaborationConfig = { mode: 'auto', max_concurrency: 3, timeout_seconds: 600 }
  const props = vue.reactive({
    scope: '7:a', editMembers: true, modelValue: legacy,
    resources: { agents: [], models: [], skills: [], knowledgeBases: [] },
    loadResources: async () => {},
    'onUpdate:modelValue': (value: CollaborationConfig) => updates.push(value),
  })
  const component = evaluate(editor, {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    '@/utils/teamTemplates': { readTeamTemplates: () => [], changeTeamTemplate: () => [] },
  }).default
  component.render = () => null
  const ref = vue.ref<any>()
  const app = renderer.createApp({ render: () => vue.h(component, { ...props, ref }) })
  app.mount({})
  t.after(() => app.unmount())
  const vm = ref.value
  vm.open()
  assert.equal(vm.draft.max_concurrency, 3)
  assert.equal(vm.draft.timeout_seconds, 600)
  vm.apply()
  assert.equal(updates.length, 1)
  assert.equal(updates[0]!.mode, 'auto')
  assert.equal(updates[0]!.max_concurrency, 3)
  assert.equal(updates[0]!.timeout_seconds, 600)
  assert.equal(updates[0]!.policy_version, 1)
  assert.ok(updates[0]!.policy_explicit!.includes('max_concurrency'))
  assert.ok(updates[0]!.policy_explicit!.includes('timeout_seconds'))
  // Only an explicit edit to 4 widens the saved concurrency.
  vm.open()
  vm.draft.max_concurrency = 4
  vm.apply()
  assert.equal(updates.length, 2)
  assert.equal(updates[1]!.max_concurrency, 4)
})

test('composer restricts member resources to the parent and applies an override once', async () => {
  const auth = vue.reactive({ effectiveTenantId: 7, user: { id: 'a' }, hasRole: () => true })
  const agent = vue.ref({ id: 'lead', name: 'Lead', config: {
    agent_mode: 'smart-reasoning', skills_selection_mode: 'all', collaboration: { mode: 'auto' },
  } })
  const settings = vue.reactive({ selectedAgentId: 'lead', isAgentStreamMode: true, selectedAgentSourceTenantId: '',
    settings: { selectedKnowledgeBases: ['x'], selectedSkills: ['plot'] } })
  const context = vue.reactive({ sessionId: 'A', embeddedMode: false, teamDisabled: false })
  const skills = vue.reactive({ skillsConfigId: 'target', skills: [{ name: 'plot' }, { name: 'other' }] })
  const { useChatTeam } = evaluate(read('../../composables/useChatTeam.ts'), {
    '@/stores/auth': { useAuthStore: () => auth },
    '@/stores/settings': { useSettingsStore: () => settings },
    '@/stores/deploymentCapabilities': { useDeploymentCapabilitiesStore: () => ({}) },
    '@/stores/editorResources': { useEditorResourcesStore: () => skills },
    '@/stores/organization': { useOrganizationStore: () => ({ sharedKnowledgeBases: [] }) },
    '@/stores/chatResources': { useChatResourcesStore: () => ({
      agents: [agent.value], disabledOwnAgentIds: [], chatModels: [],
      validKnowledgeBases: [{ id: 'x', name: 'X' }, { id: 'y', name: 'Y' }],
    }) },
  })
  const effects = vue.effectScope()
  try {
    const team = effects.run(() => useChatTeam(context, agent, vue.ref('target'), () => true, () => true))
    assert.equal(team.available.value, true)
    assert.equal(team.resources.value.knowledgeBases.length, 1)
    assert.equal(team.resources.value.skills.length, 1)
    team.choice.value = { mode: 'required', members: [{ name: 'charts', skill_names: ['plot'] }] }
    const snapshot = team.choice.value
    skills.skillsConfigId = 'different'
    assert.equal(team.take(snapshot), null)
    skills.skillsConfigId = 'target'
    assert.equal(team.take(snapshot).config.members[0].name, 'charts')
    assert.equal(team.take(snapshot), null)
    team.choice.value = { mode: 'off' }
    context.sessionId = 'B'
    assert.equal(team.choice.value, undefined)
    context.embeddedMode = true
    assert.equal(team.available.value, false)
    context.embeddedMode = false
    settings.selectedAgentSourceTenantId = '8'
    assert.equal(team.available.value, false)
    settings.selectedAgentSourceTenantId = ''
    team.choice.value = { mode: 'required' }
    auth.user.id = 'b'
    assert.equal(team.choice.value, undefined)
    team.choice.value = { mode: 'required' }
    agent.value.config.collaboration.mode = 'off'
    assert.equal(team.choice.value, undefined)
  } finally { effects.stop() }
})
