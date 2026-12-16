import assert from 'node:assert/strict'
import test from 'node:test'
import { reactive } from 'vue'
import { createI18n } from 'vue-i18n'
import zh from '../../i18n/locales/zh-CN/channelTeam'
import en from '../../i18n/locales/en-US/channelTeam'
import { fixture, flush } from '../../test-utils/vueFixture.ts'
import { restoreScopeDraft, scopeDraft } from './octoScopeDraft'
import type { OctoConfigurationSnapshot } from '../../api/octo'

const i18n = { useI18n: () => createI18n({ legacy: false, locale: 'zh-CN', messages: { 'zh-CN': zh, 'en-US': en } }).global }
const check = new URL('./OctoPermissionCheck.vue', import.meta.url)

test('private checks use the channel ID, clear results after revocation and discard late reads', async t => {
  const auth = reactive({ effectiveTenantId: 1, admin: true, hasRole() { return this.admin } })
  const calls: unknown[] = []
  let finish!: (result: unknown) => void
  const { vm } = fixture(t).component(check, {
    'vue-i18n': i18n,
    '@/stores/auth': { useAuthStore: () => auth },
    '@/api/octo': { inspectOctoPermissions(input: unknown) {
      calls.push(input)
      return new Promise(resolve => { finish = resolve })
    } },
  }, { channelId: 'channel', label: 'Test' })
  const reply = { data: { decision: 'allowed', reason: 'authorized', capabilities: { files: 'denied', knowledge: 'allowed' }, knowledge_count: 1 } }
  await vm.check()
  assert.equal(calls.length, 0)
  vm.privateUser = ' member '
  const pending = vm.check()
  assert.deepEqual(JSON.parse(JSON.stringify(calls)), [{ channel_id: 'channel', uid: 'member' }])
  auth.effectiveTenantId = 2
  finish(reply)
  await pending
  assert.equal(vm.privateUser, '')
  assert.equal(vm.result, undefined)
  vm.privateUser = 'other'
  const next = vm.check()
  finish(reply)
  await next
  assert.equal(vm.result.knowledge_count, 1)
  assert.deepEqual(Array.from(vm.rows[0].names), ['知识检索'])
  assert.deepEqual(Array.from(vm.rows[1].names), ['文件投递'])
  assert.ok(vm.rows[2].names.includes('技能'))
  auth.admin = false
  await flush()
  assert.equal(vm.result, undefined)
  assert.equal(vm.privateUser, '')
  await vm.check()
  assert.equal(calls.length, 2)
})

test('unknown membership never makes a capability available', async t => {
  const { vm } = fixture(t).component(check, {
    'vue-i18n': i18n,
    '@/stores/auth': { useAuthStore: () => ({ effectiveTenantId: 1, hasRole: () => true }) },
    '@/api/octo': { inspectOctoPermissions: async () => ({ data: {
      decision: 'unknown', reason: 'unverified', capabilities: { files: 'allowed' },
    } }) },
  }, { scopeId: 'area', uid: 'user', label: 'Demo' })
  await vm.check()
  assert.equal(vm.rows.length, 1)
  assert.equal(vm.rows[0].state, 'unknown')
  assert.equal(vm.checkedAt, '')
  assert.equal(vm.restrictions.length, 0)
})

test('group checks show server time and every safe restriction without repeating or exposing unknown fields', async t => {
  const checked = '2026-12-14T15:20:19Z'
  const { vm } = fixture(t).component(check, {
    'vue-i18n': i18n,
    '@/stores/auth': { useAuthStore: () => ({ effectiveTenantId: 1, hasRole: () => true }) },
    '@/api/octo': { inspectOctoPermissions: async () => ({ data: {
      decision: 'allowed', reason: 'authorized', knowledge_count: 1, checked_at: checked,
      capabilities: { knowledge: 'allowed', skills: 'denied', sandbox: 'unknown', files: 'denied' },
      restrictions: {
        knowledge: ['forbidden'], skills: ['agent_disabled', 'policy_disabled', 'policy_disabled'],
        sandbox: ['session_required', 'policy_disabled'], files: ['internal-error-42', 'constructor'],
        internal_area: ['no_knowledge'],
      },
    } }) },
  }, { scopeId: 'area', uid: 'user', label: 'Demo' })
  await vm.check()
  assert.equal(vm.checkedAt, new Date(checked).toLocaleString('zh-CN'))
  assert.deepEqual(JSON.parse(JSON.stringify(vm.restrictions)), [
    { reason: '其他限制原因暂时无法核实', names: ['文件投递'] },
    { reason: '需要在实际会话中核实', names: ['沙箱脚本'] },
    { reason: '当前策略未允许', names: ['沙箱脚本', '技能'] },
    { reason: '智能体未启用此能力', names: ['技能'] },
  ])
  vm.locale = 'en-US'
  assert.equal(vm.checkedAt, new Date(checked).toLocaleString('en-US'))
  assert.equal(vm.restrictions[0].reason, 'Other restriction could not be verified')
  assert.deepEqual(Array.from(vm.rows[0].names), ['Knowledge search'])
})

test('refresh after a conflict keeps only local edits and retains independent changes from other administrators', () => {
  const snapshot = {
    scope: { inherit_parent: true, allow_public_web: false, member_questions_enabled: true },
    query_ids: ['a', 'b'], manage_ids: ['m'],
  } as OctoConfigurationSnapshot
  const before = scopeDraft(snapshot)
  const draft = { ...before, query_ids: ['b', 'c'], allow_public_web: true }
  const latest = {
    ...snapshot, scope: { ...snapshot.scope, member_questions_enabled: false },
    query_ids: ['a', 'd'], manage_ids: ['another'],
  }
  const result = restoreScopeDraft(before, draft, latest)
  assert.deepEqual(result.query_ids, ['d', 'c'])
  assert.deepEqual(result.manage_ids, ['another'])
  assert.equal(result.member_questions_enabled, false)
  assert.equal(result.allow_public_web, true)
  assert.deepEqual(latest.query_ids, ['a', 'd'])
  assert.equal(latest.scope.allow_public_web, false)
})
