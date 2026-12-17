import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import { compileScript, parse } from '@vue/compiler-sfc'
import ts from 'typescript'
import * as vue from 'vue'
import * as team from '../../utils/agentTeam'
import * as fixedTeam from '../../utils/fixedTeam'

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

test('team picker supports local import, IM bindings, rollback, unshare, bound lock, and TeamMemberFields hides pricing from non-admins', async () => {
  const source = readFileSync(new URL('./TeamTemplatePicker.vue', import.meta.url), 'utf8')
  const script = compileScript(parse(source).descriptor, { id: 'picker-lifecycle' }).content
    .replace('__expose();', '').replace('return __returned__', '__expose(__returned__); return __returned__')
  let items = [
    { id: 'v2', revision: 2, lead_agent_id: 'lead', name: 'ServerTeam', shared: true, owned: true, available: true, bound: false },
    { id: 'bound-team', revision: 3, lead_agent_id: 'lead', name: 'BoundTeam', shared: true, owned: true, available: true, bound: true },
  ]
  const fixed = { seats: [{ name: 'bot', kind: 'octo_product', ref: 'target', revision: 4, role: 'Check' }] }
  const imGrant = { account_id: 'acc-1', scope_id: 'scope-1', user_id: 'alice' }
  const config = { mode: 'required', max_concurrency: 2, timeout_seconds: 60, members: [{ name: 'worker', skill_names: [] }] }
  let useFixed = false
  const calls: Array<{ op: string; payload: any }> = []
  const modules: Record<string, unknown> = {
    vue, '@/utils/agentTeam': team, '@/utils/fixedTeam': fixedTeam,
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'tdesign-vue-next': { MessagePlugin: { success() {} } },
    '@/api/octo': {
      listScopes: async (offset: number) => ({ data: offset === 0
        ? Array.from({ length: 100 }, (_, i) => ({ id: 'unverified-' + i, sync_status: 'failed' }))
        : [{ id: 'scope-1', account_id: 'acc-1', group_id: 'group', subarea_id: 'team', display_name: 'Support',
            sync_status: 'verified', name_source: 'octo', verified_at: 'today', member_questions_enabled: true }] }),
    },
    '@/api/teamTemplates': {
      listTeamTemplates: async () => ({ data: { items: items.slice(), can_share: true } }),
      readTeamTemplate: async (row: any) => ({ data: { ...row, config, fixed_team: useFixed ? fixed : undefined, im_grants: row.bound ? [imGrant] : [] } }),
      saveTeamTemplate: async (body: any) => {
        calls.push({ op: 'save', payload: body })
        const created = { id: body.id || 'imported', revision: (body.revision || 0) + 1, lead_agent_id: 'lead', name: body.name, shared: body.shared, owned: true, available: true, bound: !!(body.im_grants?.length) }
        items = [created, ...items.filter(x => x.id !== created.id)]
        return { data: created }
      },
      restoreTeamTemplate: async (row: any, version: number) => {
        calls.push({ op: 'rollback', payload: { id: row.id, revision: row.revision, version } })
        const restored = { ...row, revision: row.revision + 1, shared: false, bound: false }
        items = items.map(x => x.id === row.id ? restored : x)
        return { data: restored }
      },
      unshareTeamTemplate: async (row: any) => {
        calls.push({ op: 'unshare', payload: { id: row.id, revision: row.revision } })
        const unshared = { ...row, revision: row.revision + 1, shared: false, bound: false }
        items = items.map(x => x.id === row.id ? unshared : x)
        return { data: unshared }
      },
    },
  }
  const exports: Record<string, any> = {}
  runInNewContext(ts.transpileModule(script, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText, { exports, require: (key: string) => modules[key] ?? {} })
  exports.default.render = () => null
  const ref = vue.ref<any>()
  const app = renderer.createApp({ render: () => vue.h(exports.default, {
    ref, lead: 'lead', draft: config, busy: false,
    resources: { models: [], agents: [], skills: [], knowledgeBases: [] },
    local: [{ name: 'local-only', config }],
  }) })
  app.mount({})
  await settle()
  const vm = ref.value

  // 1. Import local template with shared IM binding (rejects *_bot, accepts valid grant).
  vm.choice = 'local:local-only'
  await settle()
  vm.name = 'Imported'
  vm.shared = true
  vm.addIMGrant()
  vm.imGrants[0] = { account_id: ' acc-1 ', scope_id: ' scope-1 ', user_id: 'helper_bot' }
  assert.equal(vm.canSave, false)
  vm.imGrants[0].user_id = ' alice '
  assert.equal(vm.canSave, true)
  vm.save()
  await settle()
  assert.equal(calls[0].op, 'save')
  assert.deepEqual(JSON.parse(JSON.stringify(calls[0].payload.im_grants)), [imGrant])
  assert.equal(calls[0].payload.config.mode, 'required')

  // 2. Rollback unbound owned revision.
  vm.choice = 'team:v2'
  await settle()
  vm.version = 1
  vm.restore()
  await settle()
  assert.deepEqual(calls[1], { op: 'rollback', payload: { id: 'v2', revision: 2, version: 1 } })

  // 3. Bound template locks save/restore, only unshare can proceed.
  vm.choice = 'team:bound-team'
  await settle()
  assert.equal(vm.canSave, false)
  vm.restore()
  await settle()
  assert.equal(calls.length, 2)
  vm.unshare()
  await settle()
  assert.deepEqual(calls[2], { op: 'unshare', payload: { id: 'bound-team', revision: 3 } })
  useFixed = true
  vm.manage = true
  vm.choice = 'team:v2'
  await settle()
  vm.fixed.seats[0].role = 'Edited'
  vm.manage = false
  await settle()
  assert.equal(vm.fixed.seats[0].role, 'Check')
  vm.manage = true
  vm.editor = { valid: true }
  vm.shared = true
  vm.addIMGrant()
  vm.imGrants[0] = { ...imGrant, scope_id: '' }
  assert.equal(vm.canSave, false)
  await settle()
  assert.equal(vm.scopeOptions.length, 1)
  assert.match(vm.scopeOptions[0].label, /Support.*team/)
  vm.chooseScope(vm.imGrants[0], 'unverified-1')
  assert.equal(vm.canSave, false)
  vm.chooseScope(vm.imGrants[0], 'scope-1')
  assert.equal(vm.imGrants[0].account_id, 'acc-1')
  vm.imGrants[0].account_id = 'wrong'
  assert.equal(vm.canSave, false)
  vm.chooseScope(vm.imGrants[0], 'scope-1')
  assert.equal(vm.canSave, true)
  vm.save()
  await settle()
  assert.equal(calls[3].payload.revision, 3)
  assert.deepEqual(JSON.parse(JSON.stringify(calls[3].payload.fixed_team)), fixed)
  assert.equal(calls[3].payload.config.members.length, 0)
  app.unmount()

  // 4. TeamMemberFields hides pricing UI and blocks togglePricing for non-admin users.
  const fieldsSource = readFileSync(new URL('./TeamMemberFields.vue', import.meta.url), 'utf8')
  const fieldsDescriptor = parse(fieldsSource).descriptor
  const fieldsScript = compileScript(fieldsDescriptor, { id: 'member-fields' }).content
    .replace('__expose();', '').replace('return __returned__', '__expose(__returned__); return __returned__')
  let isAdmin = false
  const fieldsExports: Record<string, any> = {}
  runInNewContext(ts.transpileModule(fieldsScript, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText, {
    exports: fieldsExports,
    require: (key: string) => ({
      vue,
      'vue-i18n': { useI18n: () => ({ t: (k: string) => k }) },
      '@/stores/auth': { useAuthStore: () => ({ hasRole: () => isAdmin }) },
      '@/utils/agentTeam': team,
    }[key] ?? {}),
  })
  assert.match(fieldsDescriptor.template?.content ?? '', /v-if="canEditPricing"/)
  fieldsExports.default.render = () => null
  const memberRef = vue.ref<any>()
  const member = vue.reactive({ name: 'worker' } as any)
  const fieldsApp = renderer.createApp({
    render: () => vue.h(fieldsExports.default, {
      ref: memberRef,
      modelValue: member,
      resources: { models: [], agents: [], skills: [], knowledgeBases: [] },
    }),
  })
  fieldsApp.mount({})
  await settle()
  assert.equal(memberRef.value.canEditPricing, false)
  memberRef.value.togglePricing()
  assert.equal(member.pricing, undefined)
  isAdmin = true
  fieldsApp.unmount()

  const adminApp = renderer.createApp({
    render: () => vue.h(fieldsExports.default, {
      ref: memberRef,
      modelValue: member,
      resources: { models: [], agents: [], skills: [], knowledgeBases: [] },
    }),
  })
  adminApp.mount({})
  await settle()
  assert.equal(memberRef.value.canEditPricing, true)
  memberRef.value.togglePricing()
  assert.equal(member.pricing.currency, 'CNY')
  adminApp.unmount()
})
