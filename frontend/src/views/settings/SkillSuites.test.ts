import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import { reactive } from 'vue'
import { fixture, flush } from '../../test-utils/vueFixture.ts'
import * as grants from '../../utils/skillGrants'
import * as suites from '../../utils/skillSuites'
import type { SkillSuiteReport, SkillSuiteStatus } from '../../api/skill'

const pin = { id: 'office', bundle_sha256: 'a'.repeat(64) }
const collections = ['A', 'B'].map(id => ({ id, revision: 3, name: id, updated_at: '', items: [pin] }))
const request = suites.suiteRequest(collections, ['A', 'B'], ['target'], 'enable')
function report(status: SkillSuiteStatus): SkillSuiteReport {
  return { expected: 'stamp', items: [{ status, collections: ['A', 'B'], agent_id: 'target', catalog_id: 'office',
    name: 'example', bundle_sha256: pin.bundle_sha256, selected: true, granted: true, execution: 'prompt',
    manual: true, retained_by: ['other'] }] }
}
function scenario(t: TestContext, onSync?: (agent?: unknown) => void, f = fixture(t)) {
  const auth = reactive({ effectiveTenantId: 7, currentTenantRole: 'admin', hasRole: () => true })
  const calls: string[] = []
  const state = { current: report('attach'), fail: false, readFails: false, selected: ['example'] }
  const { vm } = f.component(new URL('./SkillCollectionDialog.vue', import.meta.url), {
    'vue-i18n': { useI18n: () => ({ t: (name: string) => name }) },
    'tdesign-vue-next': { MessagePlugin: { success() {} } },
    '@/stores/auth': { useAuthStore: () => auth },
    '@/api/agent': {
      listAgents: async () => ({ data: [{ id: 'target', tenant_id: 7, config: { agent_mode: 'smart-reasoning' } }] }),
      getAgentById: async (id: string) => {
        if (state.readFails) throw new Error('read failed')
        return { data: { id, tenant_id: 7, config: {
          skills_selection_mode: state.selected.length ? 'selected' : 'none', selected_skills: state.selected,
        } } }
      },
    },
    '@/utils/skillGrants': grants,
    '@/utils/skillSuites': suites,
    '@/api/skill': {
      listSkillCatalog: async () => ({ data: [{ ...pin, name: 'example', execution: 'prompt' }] }),
      listSkillCollections: async () => ({ data: collections }),
      previewSkillSuites: async () => { calls.push('preview'); return { success: true, data: state.current } },
      applySkillSuites: async (_: unknown, expected: string) => {
        calls.push('apply:' + expected)
        if (state.fail) throw { status: 503 }
        return { success: true, data: report(onSync ? 'applied' : 'failed') }
      },
    },
  }, { agentId: 'target', onSync })
  return { vm, calls, state, auth }
}

test('send only explicit suite revisions, count shared skills once, reject invalid targets', () => {
  assert.deepEqual(request, { action: 'enable', collections: [{ id: 'A', revision: 3 }, { id: 'B', revision: 3 }], agent_ids: ['target'] })
  assert.equal(suites.suiteRequest(collections, ['A', 'A'], ['target'], 'enable'), null)
  assert.equal(suites.suiteRequest(collections, ['A'], ['target', 'target'], 'enable'), null)
  assert.equal(suites.suiteRequest(collections, ['stale'], ['target'], 'enable'), null)
  const many = Array.from({ length: 50 }, (_, index) => String(index))
  assert.ok(suites.suiteRequest(collections, ['A', 'B'], many, 'enable'))
  const oversized = [{ ...collections[0], items: many.map(id => ({ ...pin, id })) }]
  assert.equal(suites.suiteRequest(oversized, ['A'], many.slice(0, 6), 'enable'), null)
})

test('blocked, revoked and retained entries never authorize a write by themselves', () => {
  for (const status of ['retained', 'unchanged', 'revoked', 'conflict', 'unavailable', 'failed', 'applied', 'disable'] as const) {
    assert.equal(suites.canApplySuite(report(status), request), false)
  }
  assert.ok(suites.canApplySuite(report('attach'), request))
  const revoke = suites.suiteRequest(collections, ['A'], ['target'], 'disable')
  assert.ok(suites.canApplySuite(report('detach'), revoke))
  assert.equal(suites.canApplySuite(report('enable'), revoke), false)
})

test('partial results and uncertain writes require reconciliation before any further write', async t => {
  const { vm, calls, state } = scenario(t)
  await flush()
  vm.chosen = ['A', 'B']
  await vm.submit()
  assert.equal(vm.ready, true)
  await vm.submit()
  assert.equal(vm.applied, true)
  assert.equal(vm.ready, false)
  state.current = report('unchanged')
  await vm.submit()
  assert.equal(vm.ready, false)
  assert.deepEqual(calls, ['preview', 'apply:stamp', 'preview'])
  state.current = report('enable')
  await vm.submit()
  state.fail = true
  await vm.submit()
  assert.equal(vm.ready, false)
  assert.equal(vm.issue, 'unconfirmed')
  await vm.submit()
  assert.deepEqual(calls.slice(-3), ['preview', 'apply:stamp', 'preview'])
})

test('selection, operation and tenant changes invalidate the reviewed plan', async t => {
  const { vm, auth, calls } = scenario(t)
  await flush()
  vm.chosen = ['A']
  await vm.submit()
  vm.chosen.push('B')
  assert.equal(vm.ready, false)
  await vm.submit()
  vm.action = 'disable'
  assert.equal(vm.ready, false)
  vm.action = 'enable'
  await vm.submit()
  auth.effectiveTenantId = 9
  await vm.submit()
  assert.deepEqual(calls, ['preview', 'preview', 'preview'])
  assert.equal(vm.ready, false)
})

// Run the editor selection merge, draft guard and outbound prune from the
// actual SFC, without mounting its unrelated model and knowledge panels.
function editorFixture(t: TestContext) {
  const f = fixture(t)
  const source = readFileSync(new URL('../agent/AgentEditorModal.vue', import.meta.url), 'utf8')
  const embedded = readFileSync(new URL('./SkillSettings.vue', import.meta.url), 'utf8')
  assert.match(source, /<SkillCollectionDialog[^>]+@sync="syncEditorSkillSelection"/)
  assert.match(source, /<SkillSettings[^>]+@sync="syncEditorSkillSelection"/)
  assert.match(embedded, /<SkillCollectionDialog[^>]+@sync="emit\('sync', \$event\)"/)
  const section = (start: string, end: string) => {
    const a = source.indexOf(start)
    const b = source.indexOf(end, a)
    assert.ok(a >= 0 && b > a)
    return source.slice(a, b)
  }
  const code = [
    'const grantAgentId = {value:"target"}, authStore = {effectiveTenantId:7}',
    'const modalShell = {isDirty:()=>true}, skillsSelectionMode={value:"selected"}',
    'const skillSyncFailed={value:false}, catalogReady={value:true}, catalogSkillRows={value:[]}',
    'const editorInitializing={},saving={},reloading={},externalChange={},props={visible:true}',
    'const currentSection={},MessagePlugin={warning(){}},t=String',
    'const formData={value:{name:"edited name",config:{selected_skills:["old"]}}}',
    'async function syncInstalledSkills(){catalogSkillRows.value=[{name:"example",selectable:true}]}',
    section('function syncSkillSelection(', 'async function refreshBindings('),
    section('function pruneSelectedSkills(', 'async function syncInstalledSkills('),
    section('const handleSave = async () => {', 'const generation = editorInitializationGeneration;'),
    'const outgoing=JSON.parse(JSON.stringify(formData.value)); pruneSelectedSkills(outgoing.config); return outgoing }',
    'export { handleSave, syncEditorSkillSelection, catalogReady }',
  ].join('\n')
  return { ...f.evaluate(code, {}), f }
}

test('renaming the agent after a suite change saves fresh selection or fails closed', async t => {
  const editor = editorFixture(t)
  const { vm, state } = scenario(t, editor.syncEditorSkillSelection, editor.f)
  await flush()
  vm.chosen = ['A']
  await vm.submit()
  await vm.submit()
  await flush()
  const renamed = await editor.handleSave()
  assert.equal(renamed.name, 'edited name')
  assert.deepEqual([...renamed.config.selected_skills], ['example'])
  state.current = report('disable')
  state.selected = []
  vm.action = 'disable'
  await vm.submit()
  await vm.submit()
  await flush()
  const disabled = await editor.handleSave()
  assert.equal(disabled.config.skills_selection_mode, 'none')
  assert.equal(disabled.config.selected_skills.length, 0)
})

for (const failure of ['unknown', 'read', 'catalog']) {
  test('the root form refuses a stale save on ' + failure, async t => {
    const editor = editorFixture(t)
    const { vm, state } = scenario(t, editor.syncEditorSkillSelection, editor.f)
    state.fail = failure === 'unknown'
    state.readFails = failure === 'read'
    editor.catalogReady.value = failure !== 'catalog'
    await flush()
    vm.chosen = ['A']
    await vm.submit()
    await vm.submit()
    await flush()
    assert.equal(await editor.handleSave(), undefined)
  })
}
