import assert from 'node:assert/strict'
import test, { type TestContext } from 'node:test'
import { fixture, flush } from '../../test-utils/vueFixture.ts'
import { copyPolicy, effectiveChannels, fileDiff, sameChannel } from './openKnowledge'
import type { OpenSnapshot } from '../../api/openKnowledge'

const channel = { channel_id: 'c', agent_id: 'a', account_id: 'account', bot_uid: 'bot' }
const initial: OpenSnapshot = {
  revision: 'r1', channels: [], knowledge_base_ids: [],
  available_libraries: [{ id: 'kb', name: 'Library' }],
  available_channels: [{ ...channel, name: 'Channel', scopes: [{ id: 's', name: 'Scope' }],
    eligible_knowledge_base_ids: ['kb'], effective_knowledge_base_ids: ['kb'] }],
  files: [],
}

function open(t: TestContext, read = async () => ({ success: true, data: initial }), granted = ['kb']) {
  const previews: any[] = []
  const writes: any[] = []
  const panel = fixture(t).component(new URL('./OctoOpenKnowledge.vue', import.meta.url), {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'tdesign-vue-next': { MessagePlugin: { success() {} } },
    '@/api/openKnowledge': {
      readOpenPolicy: read,
      previewOpenPolicy: async (policy: OpenSnapshot) => {
        previews.push(policy)
        return { success: true, data: { ...initial, ...policy, preview_token: 'preview',
          available_channels: initial.available_channels.map(ch => ({ ...ch, effective_knowledge_base_ids: granted })) } }
      },
      applyOpenPolicy: async (policy: OpenSnapshot, token: string) => {
        writes.push({ policy, token })
        throw new Error('unknown')
      },
    },
  })
  return { ...panel, previews, writes }
}

test('same bytes with a changed source revision must appear in the proposed change', () => {
  const file = { knowledge_base_id: 'kb', knowledge_id: 'k', name: 'deck', sha256: 'abc', revision: '1', resource_id: 'obj' }
  const next = { ...file, revision: '2' }
  assert.deepEqual(fileDiff([file], [next]), { added: [next], removed: [file], unchanged: [] })
  assert.equal(sameChannel(channel, { ...channel, bot_uid: 'new' }), false)
  assert.deepEqual(copyPolicy(initial), { revision: 'r1', knowledge_base_ids: [], channels: [] })
})

test('empty policy grants nothing, requires explicit employee roster, audience and full-file confirmation', async t => {
  const { vm, previews, writes } = open(t)
  vm.start()
  await flush()
  assert.equal(vm.draft.channels.length, 0)
  vm.toggle(channel)
  vm.draft.knowledge_base_ids.push('kb')
  vm.draft.channels[0].roster = 'alice,alice\nbob'
  assert.equal(vm.draft.channels[0].allow_original_delivery, true)
  assert.equal(vm.invalid, true)
  vm.draft.channels[0].scope_ids.push('s')
  assert.equal(vm.invalid, false)
  await vm.review()
  assert.equal(previews.length, 0)
  vm.confirmed = true
  await vm.review()
  assert.deepEqual([...previews[0].channels[0].employee_uids], ['alice', 'bob'])
  assert.equal(previews[0].channels[0].roster, undefined)
  assert.equal(vm.preview.preview_token, 'preview')
  vm.draft.channels[0].private = true
  assert.equal(vm.confirmed, false)
  await vm.save()
  assert.equal(writes.length, 0)
  vm.confirmed = true
  await vm.review()
  await vm.save()
  assert.equal(writes.length, 1)
  assert.equal(writes[0].token, 'preview')
  assert.equal(writes[0].policy.channels[0].allow_original_delivery, true)
  assert.equal(writes[0].policy.channels[0].allow_file_delivery, undefined)
  assert.equal(vm.uncertain, true)
  await vm.save()
  assert.equal(writes.length, 1)
  await vm.load()
  assert.equal(vm.uncertain, false)
  assert.equal(vm.confirmed, false)
})

test('removing stale bindings requires explicit input and a fresh preview', async t => {
  const { vm } = open(t, async () => ({ success: true, data: {
    ...initial, channels: [{ ...channel, agent_id: 'gone', scope_ids: ['s'], private: false, employee_uids: ['alice'] }],
  } }))
  vm.start()
  await flush()
  assert.equal(vm.invalid, true)
  vm.toggle(channel)
  assert.equal(vm.invalid, true)
  vm.draft.channels.splice(0, 1)
  assert.equal(vm.invalid, false)
  assert.equal(vm.confirmed, false)
})

test('an old tenant response cannot reopen a disposed panel', async t => {
  const { vm, close } = open(t)
  vm.start()
  close()
  await flush()
  assert.equal(vm.draft, undefined)
})

test('new delivery defaults do not migrate a missing or explicitly disabled saved choice', async t => {
  const { vm, previews } = open(t, async () => ({ success: true, data: {
    ...initial, knowledge_base_ids: ['kb'], channels: [{ ...channel, scope_ids: ['s'], private: true, employee_uids: ['alice'] }],
  } }))
  vm.start()
  await flush()
  assert.equal(vm.draft.channels[0].allow_original_delivery, false)
  vm.confirmed = true
  await vm.review()
  assert.equal(previews[0].channels[0].allow_original_delivery, false)
  vm.draft.channels[0].allow_original_delivery = true
  assert.equal(vm.preview, undefined)
  assert.equal(vm.confirmed, false)
  vm.toggle(channel)
  vm.toggle(channel)
  assert.equal(vm.draft.channels[0].allow_original_delivery, false)
})

test('the group and private delivery restrictions override an enabled original grant separately', () => {
  const policy = { ...channel, scope_ids: ['s'], private: true, employee_uids: ['alice'], allow_original_delivery: true }
  const view = (group?: boolean, dm?: boolean, enabled = true) => effectiveChannels({
    ...initial, knowledge_base_ids: ['kb'], channels: [{ ...policy, allow_original_delivery: enabled }],
    available_channels: [{ ...initial.available_channels[0], original_delivery_blocked: group, private_original_delivery_blocked: dm }],
  })[0]
  assert.equal(view(true, false).groupDelivery, 'blocked')
  assert.equal(view(true, false).privateDelivery, 'allowed')
  assert.equal(view(false, true).privateDelivery, 'blocked')
  assert.equal(view(false, false, false).groupDelivery, 'off')
  assert.equal(view().privateDelivery, 'unknown')
})

test('each audience preview is filtered by the actual returned intersection', () => {
  const policy = { ...channel, private: true, scope_ids: [], employee_uids: ['alice'] }
  const file = { knowledge_base_id: 'kb', knowledge_id: 'id', sha256: '', name: 'A', revision: 'v1', resource_id: '' }
  const snapshot = { ...initial, knowledge_base_ids: ['kb', 'other'],
    channels: [policy, { ...policy, channel_id: 'b' }],
    available_channels: [...initial.available_channels, { ...initial.available_channels[0], channel_id: 'b', effective_knowledge_base_ids: ['other'] }],
    files: [file, { ...file, knowledge_base_id: 'other', name: 'B' }] }
  const views = effectiveChannels(snapshot)
  assert.deepEqual(views.map(v => v.files.map(f => f.name)), [['A'], ['B']])
  assert.equal(views[0].files[0].sha256, '')
  assert.equal(effectiveChannels({ ...snapshot, available_channels: [] })[0].valid, false)
})

test('clearing only libraries is invalid; full disable requires a fresh preview', async t => {
  const { vm, previews } = open(t, async () => ({ success: true, data: {
    ...initial, knowledge_base_ids: ['kb'], channels: [{ ...channel, scope_ids: ['s'], private: false, employee_uids: ['alice'] }],
  } }))
  vm.start()
  await flush()
  vm.draft.knowledge_base_ids = []
  assert.equal(vm.invalid, true)
  vm.confirmed = true
  await vm.review()
  assert.equal(previews.length, 0)
  vm.clearAll()
  assert.equal(vm.confirmed, false)
  assert.equal(vm.disabling, true)
  vm.confirmed = true
  await vm.review()
  assert.equal(previews[0].knowledge_base_ids.length, 0)
  assert.equal(previews[0].channels.length, 0)
})

test('a server-side loss of eligible libraries prevents saving a preview token', async t => {
  const { vm, writes } = open(t, undefined, [])
  vm.start()
  await flush()
  vm.toggle(channel)
  vm.draft.knowledge_base_ids.push('kb')
  vm.draft.channels[0].private = true
  vm.draft.channels[0].roster = 'alice'
  vm.confirmed = true
  await vm.review()
  assert.equal(vm.uncertain, true)
  assert.equal(vm.preview, undefined)
  await vm.save()
  assert.equal(writes.length, 0)
})
