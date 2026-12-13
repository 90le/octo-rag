import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test, { type TestContext } from 'node:test'
import { reactive } from 'vue'
import type { OctoContact } from '../../api/octo-business'
import { fixture, flush } from '../../test-utils/vueFixture.ts'

const page = new URL('./KnowledgeContactsPage.vue', import.meta.url)

function contact(kb: string): OctoContact {
  return { id: 'c1', knowledge_base_id: kb, topic: '合同', name: '成员', uid: 'u1', details: '', is_default: false }
}

function contactsFixture(t: TestContext) {
  const f = fixture(t)
  const auth = reactive({ currentTenantId: 1, effectiveTenantId: 1 })
  const route = reactive({ params: { kbId: 'kb1' } })
  const calls: string[] = []
  const notices: string[] = []
  const saved: OctoContact[] = []
  const getKB = async (kb: string) => ({ data: { id: kb, name: 'name-' + kb } })
  const list = async (kb: string) => ({ data: [contact(kb), contact('another-kb')] })
  const actions = {
    getKB,
    list,
    save: async (data: OctoContact) => { saved.push(data) },
    remove: async (_id: string) => {},
  }
  const { vm, close } = f.component(page, {
    'vue-router': { useRoute: () => route },
    'tdesign-vue-next': { MessagePlugin: {
      success: (message: string) => notices.push(message),
      warning: (message: string) => notices.push(message),
      error: (message: string) => notices.push(message),
    } },
    '@/stores/auth': { useAuthStore: () => auth },
    '@/api/knowledge-base': {
      getKnowledgeBaseById: (id: string) => { calls.push('kb:' + id); return actions.getKB(id) },
    },
    '@/api/octo-business': {
      listContacts: (id: string) => { calls.push('list:' + id); return actions.list(id) },
      saveContact: (data: OctoContact) => { calls.push('save:' + data.knowledge_base_id); return actions.save(data) },
      deleteContact: (id: string) => { calls.push('delete:' + id); return actions.remove(id) },
    },
  })
  return { vm, close, auth, route, calls, notices, saved, actions, getKB, list }
}

test('a normal visit checks the requested KB then fetches only its own contacts', async t => {
  const { vm, calls } = contactsFixture(t)
  await flush()
  assert.deepEqual(calls, ['kb:kb1', 'list:kb1'])
  assert.equal(vm.knowledgeBase.name, 'name-kb1')
  assert.deepEqual(vm.contacts, [contact('kb1')])
  assert.equal(vm.canEdit, true)
  const template = readFileSync(page, 'utf8')
  assert.match(template, /<t-popconfirm[^>]+@confirm="removeContact\(contact\)"/)
  assert.doesNotMatch(template, /OctoBusinessPanel|listKnowledgeBases|listScopes/)
})

test('permission errors stop before listing, list retries reuse the authorized KB', async t => {
  const { vm, calls, actions, getKB, list } = contactsFixture(t)
  actions.getKB = async () => { throw new Error('denied') }
  await flush()
  assert.deepEqual(calls, ['kb:kb1'])
  assert.match(vm.error, /知识库/)
  assert.equal(vm.canEdit, false)
  actions.getKB = getKB
  actions.list = async () => { throw new Error('failed') }
  await vm.load()
  assert.match(vm.error, /联系人/)
  actions.list = list
  await vm.load()
  assert.equal(vm.error, '')
  assert.deepEqual(calls, ['kb:kb1', 'kb:kb1', 'list:kb1', 'list:kb1'])
})

test('edits validate name and UID, preserve defaults, prevent duplicate writes and refresh only the list', async t => {
  const { vm, saved, calls, notices } = contactsFixture(t)
  await flush()
  vm.editContact()
  vm.draft.name = 'Alice'
  vm.draft.uid = '   '
  await vm.submitContact()
  assert.equal(saved.length, 0)
  assert.match(notices[0]!, /UID/)
  vm.draft.uid = 'member'
  vm.draft.is_default = true
  await Promise.all([vm.submitContact(), vm.submitContact()])
  assert.equal(saved.length, 1)
  assert.equal(saved[0]!.is_default, true)
  assert.equal(saved[0]!.knowledge_base_id, 'kb1')
  assert.equal(vm.editing, false)
  vm.editContact(vm.contacts[0])
  vm.draft.name = 'Edited'
  assert.equal(vm.contacts[0].name, '成员')
  await vm.submitContact()
  assert.equal(saved[1]!.id, 'c1')
  await vm.removeContact(vm.contacts[0])
  assert.deepEqual(calls, ['kb:kb1', 'list:kb1', 'save:kb1', 'list:kb1', 'save:kb1', 'list:kb1', 'delete:c1', 'list:kb1'])
})

test('failed edits retain the draft, failed deletes leave the saved row untouched', async t => {
  const { vm, actions, notices } = contactsFixture(t)
  await flush()
  vm.editContact(vm.contacts[0])
  vm.draft.name = 'Draft'
  actions.save = async () => { throw new Error('failed') }
  await vm.submitContact()
  assert.equal(vm.editing, true)
  assert.equal(vm.draft.name, 'Draft')
  assert.equal(vm.contacts[0].name, '成员')
  assert.equal(vm.saving, false)
  vm.editing = false
  actions.remove = async () => { throw new Error('failed') }
  await vm.removeContact(vm.contacts[0])
  assert.match(notices[1]!, /删除失败/)
  assert.equal(vm.contacts.length, 1)
})

test('a late KB response never starts a contact request after switching KBs', async t => {
  const { vm, route, calls, actions, getKB } = contactsFixture(t)
  let resolve!: (value: Awaited<ReturnType<typeof getKB>>) => void
  actions.getKB = () => new Promise(done => { resolve = done })
  await flush()
  actions.getKB = getKB
  route.params.kbId = 'kb2'
  await flush()
  resolve(await getKB('kb1'))
  await flush()
  assert.deepEqual(calls, ['kb:kb1', 'kb:kb2', 'list:kb2'])
  assert.deepEqual(vm.contacts, [contact('kb2')])
})

test('changing the selected tenant clears drafts and stale confirmations even when IDs coincide', async t => {
  const { vm, auth, calls, notices, actions } = contactsFixture(t)
  await flush()
  const original = vm.contacts[0]
  vm.editContact(original)
  let resolve!: () => void
  actions.save = () => new Promise(done => { resolve = done })
  const saving = vm.submitContact()
  auth.effectiveTenantId = 2
  assert.equal(vm.editing, false)
  assert.equal(vm.draft.name, '')
  assert.equal(vm.knowledgeBase, null)
  assert.deepEqual(vm.contacts, [])
  await flush()
  await vm.removeContact(original)
  vm.editContact(original)
  assert.equal(vm.editing, false)
  resolve()
  await saving
  assert.deepEqual(notices, [])
  assert.deepEqual(calls, ['kb:kb1', 'list:kb1', 'save:kb1', 'kb:kb1', 'list:kb1'])
})

test('a stale list cannot overwrite the new workspace and unmount invalidates pending requests', async t => {
  const { vm, auth, close, actions, list } = contactsFixture(t)
  let resolve!: (value: Awaited<ReturnType<typeof list>>) => void
  actions.list = () => new Promise(done => { resolve = done })
  await flush()
  actions.list = list
  auth.effectiveTenantId = 2
  await flush()
  resolve({ data: [] })
  await flush()
  assert.deepEqual(vm.contacts, [contact('kb1')])
  actions.list = () => new Promise(done => { resolve = done })
  const refresh = vm.load()
  close()
  resolve(await list('kb1'))
  await refresh
  assert.deepEqual(vm.contacts, [])
})
