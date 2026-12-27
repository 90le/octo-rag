import { computed, ref, watch, type ComputedRef, type Ref } from 'vue'
import type { FAQEntry } from './types'

export interface FaqBatchOperationsDeps {
  getKbId: () => string
  t: (key: string, params?: Record<string, unknown>) => string
  message: {
    error: (msg: string) => void
    success: (msg: string) => void
  }
  api: {
    deleteFAQEntries: (kbId: string, ids: number[]) => Promise<any>
    updateFAQEntryTagBatch: (kbId: string, payload: any) => Promise<any>
    updateFAQEntryFieldsBatch: (kbId: string, payload: any) => Promise<any>
  }
  entries: Ref<FAQEntry[]>
  canEdit: ComputedRef<boolean>
  canManage: ComputedRef<boolean>
  canSelectEntries: ComputedRef<boolean>
  loadEntries: (append?: boolean) => Promise<void>
  loadTags: (reset?: boolean) => Promise<void>
}

export function useFaqBatchOperations(deps: FaqBatchOperationsDeps) {
  const { getKbId, t, message, api, entries, canEdit, canManage, canSelectEntries, loadEntries, loadTags } = deps

  const batchMode = ref(false)
  const selectedRowKeys = ref<number[]>([])
  const batchDeleteLoading = ref(false)
  const batchTagLoading = ref(false)
  const batchStatusAction = ref<'enable' | 'disable' | null>(null)

  const selectedEntries = computed(() => {
    const selectedIds = new Set(selectedRowKeys.value)
    return entries.value.filter(entry => selectedIds.has(entry.id))
  })
  const selectedEnabledCount = computed(() => (
    selectedEntries.value.filter(entry => entry.is_enabled !== false).length
  ))
  const selectedDisabledCount = computed(() => selectedEntries.value.length - selectedEnabledCount.value)
  const batchActionLoading = computed(() => (
    batchDeleteLoading.value
    || batchTagLoading.value
    || batchStatusAction.value != null
  ))

  const handleCardSelect = (entryId: number, checked: boolean) => {
    if (!canSelectEntries.value || batchActionLoading.value) return
    if (checked) {
      batchMode.value = true
      if (!selectedRowKeys.value.includes(entryId)) {
        selectedRowKeys.value.push(entryId)
      }
    } else {
      const index = selectedRowKeys.value.indexOf(entryId)
      if (index > -1) {
        selectedRowKeys.value.splice(index, 1)
      }
    }
  }

  const selectLoadedEntries = () => {
    if (!canSelectEntries.value || batchActionLoading.value) return
    selectedRowKeys.value = [...new Set(entries.value.map(entry => entry.id))]
  }

  const toggleBatchMode = () => {
    if (!canSelectEntries.value || batchActionLoading.value) return
    batchMode.value = !batchMode.value
    if (!batchMode.value) selectedRowKeys.value = []
  }

  const exitBatchMode = () => {
    if (batchActionLoading.value) return
    batchMode.value = false
    selectedRowKeys.value = []
  }

  watch(canSelectEntries, (canSelect) => {
    if (!canSelect) {
      batchMode.value = false
      selectedRowKeys.value = []
    }
  })

  const handleBatchDelete = async () => {
    const kbId = getKbId()
    if (!canManage.value || !selectedRowKeys.value.length || !kbId || batchActionLoading.value) return
    const selectedIds = [...selectedRowKeys.value]
    batchDeleteLoading.value = true
    try {
      await api.deleteFAQEntries(kbId, selectedIds)
      message.success(t('knowledgeEditor.faq.batchDeleteSuccess', { count: selectedIds.length }))
      selectedRowKeys.value = []
      await loadEntries()
    } catch (error: any) {
      message.error(error?.message || t('common.operationFailed'))
    } finally {
      batchDeleteLoading.value = false
    }
  }

  const batchTagDialogVisible = ref(false)
  const batchTagValue = ref<string>('')

  const openBatchTagDialog = () => {
    if (!canEdit.value || !selectedRowKeys.value.length || batchActionLoading.value) return
    batchTagValue.value = ''
    batchTagDialogVisible.value = true
  }

  const handleBatchTag = async () => {
    const kbId = getKbId()
    if (!canEdit.value || !selectedRowKeys.value.length || !kbId || batchActionLoading.value) return
    const selectedIds = [...selectedRowKeys.value]
    batchTagLoading.value = true
    try {
      const updates: Record<number, number | null> = {}
      selectedIds.forEach(id => {
        updates[id] = batchTagValue.value ? Number(batchTagValue.value) : null
      })
      await api.updateFAQEntryTagBatch(kbId, { updates })
      message.success(t('knowledgeEditor.messages.updateSuccess'))
      batchTagDialogVisible.value = false
      selectedRowKeys.value = []
      await loadEntries()
      await loadTags(true)
    } catch (error: any) {
      message.error(error?.message || t('common.operationFailed'))
    } finally {
      batchTagLoading.value = false
    }
  }

  const handleBatchStatusChange = async (isEnabled: boolean) => {
    const kbId = getKbId()
    if (!canEdit.value || !selectedRowKeys.value.length || !kbId || batchActionLoading.value) return
    const selectedIds = [...selectedRowKeys.value]
    batchStatusAction.value = isEnabled ? 'enable' : 'disable'
    try {
      const by_id: Record<number, { is_enabled: boolean }> = {}
      selectedIds.forEach(id => {
        by_id[id] = { is_enabled: isEnabled }
      })
      await api.updateFAQEntryFieldsBatch(kbId, { by_id })
      message.success(t(isEnabled ? 'knowledgeEditor.faq.statusEnableSuccess' : 'knowledgeEditor.faq.statusDisableSuccess'))
      selectedRowKeys.value = []
      await loadEntries()
    } catch (error: any) {
      message.error(error?.message || t('common.operationFailed'))
    } finally {
      batchStatusAction.value = null
    }
  }

  return {
    batchMode,
    selectedRowKeys,
    batchDeleteLoading,
    batchTagLoading,
    batchStatusAction,
    selectedEnabledCount,
    selectedDisabledCount,
    batchActionLoading,
    handleCardSelect,
    selectLoadedEntries,
    toggleBatchMode,
    exitBatchMode,
    handleBatchDelete,
    batchTagDialogVisible,
    batchTagValue,
    openBatchTagDialog,
    handleBatchTag,
    handleBatchStatusChange,
  }
}
