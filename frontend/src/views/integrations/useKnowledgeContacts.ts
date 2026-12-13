import { computed, nextTick, onScopeDispose, ref, watch, type Ref } from 'vue'
import type { OctoContact } from '@/api/octo-business'
import { belongsToKnowledgeBase } from './octoBusinessView'

interface ContactServices {
  getKnowledgeBaseById(id: string): Promise<{ data: { id?: string; name: string } }>
  listContacts(id: string): Promise<{ data: OctoContact[] }>
  saveContact(contact: OctoContact): Promise<unknown>
  deleteContact(id: string): Promise<unknown>
}

interface Notifications {
  warning(message: string): unknown
  error(message: string): unknown
  success(message: string): unknown
}

function blankContact(kbId: string): OctoContact {
  return { id: '', knowledge_base_id: kbId, topic: '', name: '', uid: '', details: '', is_default: false }
}

export function useKnowledgeContacts(
  kbId: Readonly<Ref<string>>,
  workspaceKey: Readonly<Ref<string>>,
  api: ContactServices,
  notify: Notifications,
) {
  const knowledgeBase = ref<{ name: string } | null>(null)
  const contacts = ref<OctoContact[]>([])
  const loading = ref(false)
  const error = ref('')
  const saving = ref(false)
  const editing = ref(false)
  const draft = ref(blankContact(''))
  const canEdit = computed(() => Boolean(knowledgeBase.value) && !loading.value && !saving.value && !error.value)

  let generation = 0
  async function load() {
    if (loading.value || !kbId.value || !workspaceKey.value) return
    const version = generation
    const kb = kbId.value
    error.value = ''
    loading.value = true
    contacts.value = []
    try {
      // Check this KB first. A contacts retry or a mutation only refreshes its own list.
      if (!knowledgeBase.value) {
        const { data } = await api.getKnowledgeBaseById(kb)
        if (version !== generation) return
        if (!data || (data.id && data.id !== kb)) throw new Error('Unexpected knowledge base')
        knowledgeBase.value = data
      }
      const { data } = await api.listContacts(kb)
      if (version === generation) contacts.value = (data || []).filter(item => belongsToKnowledgeBase(item, kb))
    } catch {
      if (version !== generation) return
      error.value = knowledgeBase.value
        ? '联系人加载失败，请检查知识库权限。'
        : '无法读取此知识库，请核对当前工作区与访问权限。'
    } finally {
      if (version === generation) loading.value = false
    }
  }

  function editContact(contact?: OctoContact) {
    if (!canEdit.value || (contact && !contacts.value.includes(contact))) return
    draft.value = contact ? { ...contact } : blankContact(kbId.value)
    editing.value = true
  }

  async function mutate(action: () => Promise<unknown>, failureMessage: string, successMessage?: string) {
    const version = generation
    saving.value = true
    try {
      await action()
      if (version !== generation) return
      editing.value = false
      if (successMessage) notify.success(successMessage)
      await load()
    } catch {
      if (version === generation) notify.error(failureMessage)
    } finally {
      if (version === generation) saving.value = false
    }
  }

  async function submitContact() {
    if (!canEdit.value || !editing.value || draft.value.knowledge_base_id !== kbId.value) return
    if (!draft.value.name.trim() || !draft.value.uid.trim()) {
      notify.warning('请填写联系人姓名和原生 UID')
      return
    }
    await mutate(
      () => api.saveContact({ ...draft.value, knowledge_base_id: kbId.value }),
      '联系人保存失败，请检查权限和填写内容',
      '联系人已保存',
    )
  }

  async function removeContact(contact: OctoContact) {
    // A confirmation opened before a tenant switch must not delete a new row with the same id.
    if (!canEdit.value || !contacts.value.includes(contact)) return
    await mutate(() => api.deleteContact(contact.id), '删除失败，联系人保持不变')
  }

  function reset() {
    generation++
    knowledgeBase.value = null
    contacts.value = []
    loading.value = false
    error.value = ''
    saving.value = false
    editing.value = false
    draft.value = blankContact(kbId.value)
  }

  watch([kbId, workspaceKey], async () => {
    reset()
    const version = generation
    // The auth store persists the selected tenant and invalidates caches in the same tick.
    await nextTick()
    if (version === generation) void load()
  }, { immediate: true, flush: 'sync' })
  onScopeDispose(reset)

  return { knowledgeBase, contacts, loading, error, saving, editing, draft, canEdit, load, editContact, submitContact, removeContact }
}
