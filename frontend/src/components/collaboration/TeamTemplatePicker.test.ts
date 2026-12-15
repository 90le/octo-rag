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
  let protectedOnApply = false
  let revoke = false
  let release!: () => void
  const delayed = new Promise<void>(done => { release = done })
  const config = { mode: 'auto', members: [{ name: 'test', skill_names: [] }] }
  const modules: Record<string, unknown> = {
    vue, '@/utils/agentTeam': team, 'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'tdesign-vue-next': { MessagePlugin: { success() {} } },
    '@/api/teamTemplates': {
      listTeamTemplates: async () => ({ data: { items: [row], can_share: true } }),
      readTeamTemplate: async (_row: unknown, purpose: string) => {
        assert.equal(purpose, reads % 2 === 0 ? 'manage' : 'apply')
        reads++
        if (protectedOnApply) return { data: { ...row, config, policy: { roster: 'flexible', allow_member_skills: true } } }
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
  for (const policy of [
    { coordinator_agent_id: 'other' }, { supplements: [{ id: 'e', revision: 4 }] }, { allow_member_skills: true },
  ]) {
    vm.setPolicy({ roster: 'flexible', ...policy })
    assert.equal(vm.protectedTemplate, true)
    await vm.apply()
    assert.equal(reads, 1)
    assert.equal(applied, 0)
  }
  vm.setPolicy({ roster: 'fixed', coordinator_agent_id: 'lead' })
  vm.item.protected = true
  await vm.apply()
  assert.equal(reads, 1)
  assert.equal(applied, 0)
  vm.item.protected = false
  protectedOnApply = true
  await vm.apply()
  assert.equal(applied, 0)
  assert.equal(vm.protectedTemplate, true)
  protectedOnApply = false
  reads = 1
  vm.setPolicy({ roster: 'fixed' })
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
    { id: 'coordinated', revision: 1, lead_agent_id: 'lead', name: 'Coordinated', shared: true, owned: true, available: true, bound: false },
    { id: 'v2', revision: 2, lead_agent_id: 'lead', name: 'ServerTeam', shared: true, owned: true, available: true, bound: false },
    { id: 'bound-team', revision: 3, lead_agent_id: 'lead', name: 'BoundTeam', shared: true, owned: true, available: true, bound: true },
  ]
  const imGrant = { account_id: 'acc-1', scope_id: 'scope-1', user_id: 'alice' }
  const config = vue.reactive({ mode: 'required', max_concurrency: 2, timeout_seconds: 60, members: [{ name: 'worker', skill_names: [] }] })
  const expert = { id: 'expert', revision: 4, agent_id: 'internal', name: 'specialist', status: 'published',
    permissions: ['invoke'], allow_delegation: true, allow_leadership: true }
  const calls: Array<{ op: string; payload: any }> = []
  const modules: Record<string, unknown> = {
    vue, '@/utils/agentTeam': team, 'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'tdesign-vue-next': { MessagePlugin: { success() {} } },
    '@/api/internalExpert': {
      listInternalExperts: async () => ({ data: [
        expert,
        { ...expert, id: 'hidden', permissions: ['discover'] },
        { ...expert, id: 'old', status: 'paused' },
        { ...expert, id: 'lead-agent', agent_id: 'lead' },
        { ...expert, id: 'no-grant', allow_delegation: false },
      ] }),
    },
    '@/api/teamTemplates': {
      listTeamTemplates: async () => ({ data: { items: items.slice(), can_share: true } }),
      readTeamTemplate: async (row: any) => ({ data: { ...row, config, im_grants: row.bound ? [imGrant] : [] } }),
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
    resources: { models: [], agents: [{ label: 'specialist', value: 'internal' }], skills: [], knowledgeBases: [] },
    local: [{ name: 'local-only', config }],
  }) })
  app.mount({})
  await settle()
  const vm = ref.value

  assert.equal(vm.roster, 'flexible')
  vm.manage = true
  await settle()
  assert.equal(vm.candidates.length, 1)
  assert.equal(vm.leaders.length, 0)
  vm.extras = ['expert:3']
  assert.ok(vm.policyError)
  vm.changeRoster('fixed')
  assert.equal(vm.extras.length, 0)
  vm.coordinator = 'internal'
  assert.ok(vm.policyError)
  config.members.push({ name: 'other', agent_id: 'internal' } as any)
  vm.setPolicy({ roster: 'fixed', coordinator_agent_id: 'internal' })
  vm.choice = 'team:coordinated'
  await settle()
  assert.equal(vm.roster, 'fixed')
  assert.equal(vm.leaders.length, 1)
  vm.coordinator = 'internal'
  assert.equal(vm.policyError, 'agentTeam.server.coordScope')
  vm.imGrants = [{ ...imGrant }]
  assert.equal(vm.policyError, '')
  const owner = config.members[1] as any
  owner.skill_names = ['skill']
  assert.equal(vm.policyError, 'agentTeam.server.coordMembers')
  owner.skill_names = []
  assert.equal(vm.policyError, '')
  const worker = config.members.shift()!
  assert.equal(vm.policyError, 'agentTeam.server.coordMembers')
  config.members.unshift({ ...worker, model_id: 'override' } as any)
  assert.equal(vm.policyError, 'agentTeam.server.coordMembers')
  config.members[0] = worker
  config.members.push({ name: 'duplicate', agent_id: 'internal' } as any)
  assert.equal(vm.policyError, 'agentTeam.server.invalidRole')
  config.members.pop()
  assert.equal(vm.canSave, true)
  vm.save()
  await settle()
  const saved = calls.pop()!
  assert.equal(saved.payload.shared, true)
  assert.equal(saved.payload.policy.coordinator_agent_id, 'internal')
  assert.deepEqual(JSON.parse(JSON.stringify(saved.payload.im_grants)), [imGrant])
  assert.equal(vm.canSave, false)
  config.members.pop()

  // 1. Import local template with shared IM binding (rejects *_bot, accepts valid grant).
  vm.choice = 'local:local-only'
  await settle()
  vm.name = 'Imported'
  vm.roster = 'flexible'
  vm.extras = ['expert:4']
  vm.memberSkills = true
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
  assert.deepEqual(JSON.parse(JSON.stringify(calls[0].payload.policy)), {
    roster: 'flexible', supplements: [{ id: 'expert', revision: 4 }], allow_member_skills: true,
  })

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
  assert.equal(memberRef.value.permissionSummary(undefined), 'agentTeam.inherit')
  assert.equal(memberRef.value.permissionSummary([]), 'agentTeam.none')
  assert.equal(memberRef.value.permissionSummary(['one']), 1)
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
