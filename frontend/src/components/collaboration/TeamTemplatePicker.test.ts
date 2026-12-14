import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import { compileScript, parse } from '@vue/compiler-sfc'
import ts from 'typescript'
import * as vue from 'vue'
import * as team from '../../utils/agentTeam'

const renderer = vue.createRenderer<any, any>({
  createElement: () => ({}), createText: () => ({}), createComment: () => ({}),
  insert() {}, remove() {}, setElementText() {}, setText() {}, patchProp() {},
  parentNode: () => null, nextSibling: () => null,
})
const settle = () => new Promise<void>(done => setImmediate(done))

test('workspace picker previews before copying, rechecks a revision and discards old workspace reads', async () => {
  const source = readFileSync(new URL('./TeamTemplatePicker.vue', import.meta.url), 'utf8')
  const script = compileScript(parse(source).descriptor, { id: 'picker' }).content
    .replace('__expose();', '').replace('return __returned__', '__expose(__returned__); return __returned__')
  const row = { id: 'cloud', revision: 2, lead_agent_id: 'lead', name: 'A', owned: true, available: true }
  let reads = 0, writes = 0, applied = 0
  let revoke = false
  let release!: () => void
  const delayed = new Promise<void>(done => { release = done })
  const config = { mode: 'auto', members: [{ name: 'test', skill_names: [] }] }
  const modules: Record<string, unknown> = {
    vue, '@/utils/agentTeam': team, 'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'tdesign-vue-next': { MessagePlugin: { success() {} } },
    '@/api/teamTemplates': {
      listTeamTemplates: async () => ({ data: { items: [row], can_share: true } }),
      readTeamTemplate: async () => {
        reads++
        if (revoke) throw new Error('revoked')
        if (reads === 4) await delayed
        return { data: { ...row, config } }
      },
      saveTeamTemplate: async () => { writes++; return { data: row } },
    },
  }
  const exports: Record<string, any> = {}
  runInNewContext(ts.transpileModule(script, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText, { exports, require: (key: string) => modules[key] ?? {} })
  exports.default.render = () => null
  const ref = vue.ref<any>()
  const app = renderer.createApp({ render: () => vue.h(exports.default, {
    ref, lead: 'lead', draft: config, busy: false, resources: { models: [], agents: [], skills: [], knowledgeBases: [] },
    local: [{ name: 'local', config }], onApply: () => applied++,
  }) })
  app.mount({})
  await settle()
  const vm = ref.value
  assert.equal(reads + writes, 0)
  vm.choice = 'team:cloud'
  await settle()
  assert.equal(reads, 1)
  assert.equal(vm.preview.members[0].skill_names.length, 0)
  assert.equal(applied + writes, 0)
  revoke = true
  await vm.apply()
  assert.equal(reads, 2)
  assert.equal(applied + writes, 0)
  assert.equal(vm.preview, undefined)
  revoke = false
  await vm.reload()
  assert.equal(reads, 3)
  const pending = vm.apply()
  app.unmount()
  release()
  await pending
  assert.equal(reads, 4)
  assert.equal(applied + writes, 0)
})
