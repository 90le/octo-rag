import assert from 'node:assert/strict'
import test, { type TestContext } from 'node:test'
import { fixture, flush } from '../../test-utils/vueFixture.ts'
import { copyPolicy, fileDiff, sameChannel, type OpenSnapshot } from './openKnowledge'

const channel = { channel_id: 'c', agent_id: 'a', account_id: 'account', bot_uid: 'bot' }
const initial: OpenSnapshot = {
  revision: 'r1', channels: [], knowledge_base_ids: [],
  available_libraries: [{ id: 'kb', name: 'Library' }],
  available_channels: [{ ...channel, name: 'Channel', scopes: [{ id: 's', name: 'Scope' }] }],
  files: [],
}

function open(t: TestContext, read = async () => ({ success: true, data: initial })) {
  const previews: any[] = []
  const writes: any[] = []
  const panel = fixture(t).component(new URL('./OctoOpenKnowledge.vue', import.meta.url), {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    'tdesign-vue-next': { MessagePlugin: { success() {} } },
    '@/api/openKnowledge': {
      readOpenPolicy: read,
      previewOpenPolicy: async (policy: OpenSnapshot) => {
        previews.push(policy)
        return { success: true, data: { ...initial, ...policy, preview_token: 'preview' } }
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
