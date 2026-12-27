<template>
  <div class="faq-manager">
    <div class="faq-content">
      <FaqHeader
        :kb-id="props.kbId"
        :kb-info="kbInfo"
        :knowledge-list="knowledgeList"
        :can-view-uses="authStore.hasRole('admin') || authStore.canAccessAllTenants"
        :is-lite-mode="authStore.isLiteMode"
        :can-manage="canManage"
        :show-import-result-badge="showImportResultBadge"
        :import-result-expanded="importResultExpanded"
        :import-result-badge="importResultBadge"
        :import-result-summary="importResultSummary"
        :import-result="importResult"
        :is-import-in-progress="isImportInProgress"
        :import-task-status="importState.taskStatus"
        :import-progress-icon="importProgressIcon"
        :import-progress-text="importProgressText"
        :format-import-time="formatImportTime"
        @navigate-kb-list="handleNavigateToKbList"
        @navigate-current-kb="handleNavigateToCurrentKB"
        @select-kb="(id) => handleKnowledgeDropdownSelect({ value: id })"
        @open-contacts="router.push({ name: 'knowledgeContacts', params: { kbId: props.kbId } })"
        @open-settings="handleOpenKBSettings"
        @toggle-import-result="importResultExpanded = !importResultExpanded"
        @download-failed="downloadFailedEntries"
        @close-import-result="closeImportResult"
      />

      <div class="faq-main">
        <div class="faq-card-area">
          <FaqEntryList
            v-model:entry-search-keyword="entrySearchKeyword"
            v-model:tag-search-query="tagSearchQuery"
            v-model:tag-filter-cleared="tagFilterCleared"
            v-model:view-mode="viewMode"
            :tag-list="tagList"
            :selected-tag-ids="selectedTagIds"
            :tag-total="tagTotal"
            :tag-loading="tagLoading"
            :tag-loading-more="tagLoadingMore"
            :tag-has-more="tagHasMore"
            :can-edit="canEdit"
            :can-manage="canManage"
            :can-select-entries="canSelectEntries"
            :batch-mode="batchMode"
            :batch-action-loading="batchActionLoading"
            :faq-create-options="faqCreateOptions"
            :faq-export-options="faqExportOptions"
            :export-loading="exportLoading"
            :loading="loading"
            :loading-more="loadingMore"
            :has-more="hasMore"
            :entries="entries"
            :selected-row-keys="selectedRowKeys"
            :entry-status-loading="entryStatusLoading"
            :tag-dropdown-options="tagDropdownOptions"
            :get-tag-name="getTagName"
            :format-entry-date="formatEntryDate"
            :bind-scroll-container="(el) => { scrollContainer = el }"
            :bind-card-list-ref="(el) => { cardListRef = el }"
            @load-entries="loadEntries()"
            @tag-filter-change="handleTagFilterChange"
            @load-tags="loadTags()"
            @open-tag-manage="openTagManageDrawer"
            @toggle-batch-mode="toggleBatchMode"
            @faq-action="handleFaqAction"
            @scroll="handleScroll"
            @card-select="handleCardSelect"
            @menu-edit="handleMenuEdit"
            @menu-delete="handleMenuDelete"
            @entry-tag-change="handleEntryTagChange"
            @entry-status-change="handleEntryStatusChange"
          />

          <div class="faq-batch-bar-anchor">
            <FAQBatchBar
              :count="selectedRowKeys.length"
              :enabled-count="selectedEnabledCount"
              :disabled-count="selectedDisabledCount"
              :can-edit="canEdit"
              :can-manage="canManage"
              :visible="batchMode"
              :tag-loading="batchTagLoading"
              :status-action="batchStatusAction"
              :delete-loading="batchDeleteLoading"
              @cancel="exitBatchMode"
              @select-loaded="selectLoadedEntries"
              @batch-tag="openBatchTagDialog"
              @enable="handleBatchStatusChange(true)"
              @disable="handleBatchStatusChange(false)"
              @delete="handleBatchDelete"
            />
          </div>
        </div>
      </div>
    </div>

    <FaqEditorDrawer
      v-model:visible="editorVisible"
      v-model:answer-input="answerInput"
      v-model:similar-input="similarInput"
      v-model:negative-input="negativeInput"
      :editor-mode="editorMode"
      :editor-form="editorForm"
      :editor-rules="editorRules"
      :saving-entry="savingEntry"
      :faq-answer-selection="faqAnswerSelection"
      :faq-assistant-selection="faqAssistantSelection"
      :tag-select-options="tagSelectOptions"
      :bind-form-ref="(el) => { editorFormRef = el }"
      @close="handleEditorClose"
      @submit="handleSubmitEntry"
      @add-answer="addAnswer"
      @remove-answer="removeAnswer"
      @add-similar="addSimilar"
      @remove-similar="removeSimilar"
      @add-negative="addNegative"
      @remove-negative="removeNegative"
    />

    <FaqImportModal
      v-model:visible="importVisible"
      :import-state="importState"
      :file-input-ref="fileInputRef"
      :bind-file-input-ref="(el) => { fileInputRef = el }"
      :download-example-options="downloadExampleOptions"
      @download-example="handleDownloadExample"
      @file-change="handleFileChange"
      @file-drop="handleFileDrop"
      @cancel="handleCancelImport"
      @import="handleImport"
    />

    <FaqBatchTagModal
      v-model:visible="batchTagDialogVisible"
      v-model:tag-value="batchTagValue"
      :selected-count="selectedRowKeys.length"
      :tag-select-options="tagSelectOptions"
      :loading="batchTagLoading"
      :disabled="batchActionLoading"
      @confirm="handleBatchTag"
    />

    <FaqSearchDrawer
      v-model:visible="searchDrawerVisible"
      :searching="searching"
      :has-searched="hasSearched"
      :search-results="searchResults"
      :search-form="searchForm"
      @search="handleSearch"
      @toggle-result="toggleResult"
    />

    <KbTagManageDrawer
      v-model:visible="tagManageDrawerVisible"
      :kb-id="props.kbId"
      :is-faq="true"
      @changed="onTagManageChanged"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, h, nextTick, onMounted, onUnmounted, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import { Icon as TIcon, MessagePlugin } from 'tdesign-vue-next'
import * as XLSX from 'xlsx'
import Papa from 'papaparse'
import { useAssistantDataChange } from '@/utils/assistantDataChange'
import { pollTaskProgress } from '../taskProgressPoll'
import { useConfirmDelete } from '@/components/settings/useConfirmDelete'
import { useAuthStore } from '@/stores/auth'
import { useOrganizationStore } from '@/stores/organization'
import { useChatResourcesStore } from '@/stores/chatResources'
import { useUIStore } from '@/stores/ui'
import {
  listFAQEntries,
  upsertFAQEntries,
  createFAQEntry,
  updateFAQEntry,
  updateFAQEntryFieldsBatch,
  deleteFAQEntries,
  searchFAQEntries,
  exportFAQEntries,
  listKnowledgeTags,
  updateFAQEntryTagBatch,
  getKnowledgeBaseById,
  getFAQImportProgress,
  updateFAQImportResultDisplayStatus,
} from '@/api/knowledge-base'
import FAQBatchBar from './FAQBatchBar.vue'
import KbTagManageDrawer from './KbTagManageDrawer.vue'
import FaqHeader from './faq/FaqHeader.vue'
import FaqEntryList from './faq/FaqEntryList.vue'
import FaqEditorDrawer from './faq/FaqEditorDrawer.vue'
import FaqImportModal from './faq/FaqImportModal.vue'
import FaqBatchTagModal from './faq/FaqBatchTagModal.vue'
import FaqSearchDrawer from './faq/FaqSearchDrawer.vue'
import { useFaqListState } from './faq/useFaqListState'
import { useFaqBatchOperations } from './faq/useFaqBatchOperations'
import { useFaqEntryEditor } from './faq/useFaqEntryEditor'
import { useFaqImportExport } from './faq/useFaqImportExport'
import { useFaqSearchTest } from './faq/useFaqSearchTest'

const props = defineProps<{
  kbId: string
}>()

const { t } = useI18n()
const confirmDelete = useConfirmDelete()
const router = useRouter()
const uiStore = useUIStore()
const authStore = useAuthStore()
const orgStore = useOrganizationStore()
const chatResources = useChatResourcesStore()

const isOwner = computed(() => {
  if (!kbInfo.value) return false
  const creatorId = (kbInfo.value as any).creator_id || ''
  const userId = authStore.user?.id || ''
  if (!creatorId) return false
  return creatorId === userId && authStore.hasRole('contributor')
})

const currentSharedKb = computed(() =>
  orgStore.sharedKnowledgeBases.find((s) => s.knowledge_base?.id === props.kbId) ?? null,
)

const isViaShare = computed(() => !!currentSharedKb.value)

const canEdit = computed(() => {
  if (isViaShare.value) return orgStore.canEditKB(props.kbId, false)
  if (isOwner.value) return true
  if (authStore.hasRole('admin')) return true
  return orgStore.canEditKB(props.kbId, false)
})

const canManage = computed(() => {
  if (isViaShare.value) return orgStore.canManageKB(props.kbId, false)
  if (isOwner.value) return true
  if (authStore.hasRole('admin')) return true
  return orgStore.canManageKB(props.kbId, false)
})

const canSelectEntries = computed(() => canEdit.value || canManage.value)

// Forward-declared batch selection ref bridged to list state and batch ops
let batchOps: ReturnType<typeof useFaqBatchOperations>

const listState = useFaqListState({
  getKbId: () => props.kbId,
  t,
  message: MessagePlugin,
  api: {
    listFAQEntries,
    listKnowledgeTags,
    updateFAQEntryTagBatch,
    updateFAQEntryFieldsBatch,
    getKnowledgeBaseById,
  },
  uiStore,
  orgStore,
  chatResources,
  selectedRowKeys: computed({
    get: () => batchOps?.selectedRowKeys.value ?? [],
    set: (val: number[]) => {
      if (batchOps) batchOps.selectedRowKeys.value = val
    },
  }),
  storage: typeof localStorage !== 'undefined' ? localStorage : undefined,
  raf: typeof requestAnimationFrame === 'function' ? requestAnimationFrame : undefined,
})

const {
  loading,
  loadingMore,
  entries,
  viewMode,
  formatEntryDate,
  entryStatusLoading,
  scrollContainer,
  cardListRef,
  hasMore,
  entrySearchKeyword,
  tagList,
  tagLoading,
  selectedTagIds,
  tagFilterCleared,
  tagManageDrawerVisible,
  tagSearchQuery,
  tagHasMore,
  tagLoadingMore,
  tagTotal,
  tagDropdownOptions,
  tagSelectOptions,
  kbInfo,
  knowledgeList,
  loadKnowledgeInfo,
  loadKnowledgeList,
  getTagName,
  handleTagFilterChange,
  openTagManageDrawer,
  onTagManageChanged,
  loadTags,
  handleEntryTagChange,
  handleEntryStatusChange,
  loadEntries,
  handleScroll,
  arrangeCards,
  handleResize,
  resetPaginationForKbSwitch,
  resetFiltersAfterImport,
  cleanupTimers,
} = listState

batchOps = useFaqBatchOperations({
  getKbId: () => props.kbId,
  t,
  message: MessagePlugin,
  api: {
    deleteFAQEntries,
    updateFAQEntryTagBatch,
    updateFAQEntryFieldsBatch,
  },
  entries,
  canEdit,
  canManage,
  canSelectEntries,
  loadEntries,
  loadTags,
})

const {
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
} = batchOps

watch(batchMode, () => nextTick(arrangeCards))

const editorOps = useFaqEntryEditor({
  getKbId: () => props.kbId,
  t,
  message: MessagePlugin,
  confirmDelete,
  api: {
    createFAQEntry,
    updateFAQEntry,
    deleteFAQEntries,
  },
  loadEntries,
})

const {
  editorVisible,
  editorMode,
  editorForm,
  editorFormRef,
  savingEntry,
  answerInput,
  similarInput,
  negativeInput,
  faqAnswerSelection,
  faqAssistantSelection,
  editorRules,
  openEditor,
  handleEditorClose,
  addAnswer,
  removeAnswer,
  addSimilar,
  removeSimilar,
  addNegative,
  removeNegative,
  handleSubmitEntry,
  handleMenuEdit,
  handleMenuDelete,
} = editorOps

const importOps = useFaqImportExport({
  getKbId: () => props.kbId,
  t,
  message: MessagePlugin,
  api: {
    upsertFAQEntries,
    exportFAQEntries,
    getFAQImportProgress,
    updateFAQImportResultDisplayStatus,
  },
  pollTaskProgress,
  XLSX,
  Papa,
  loadEntries,
  loadTags,
  resetFiltersAfterImport,
  storage: typeof localStorage !== 'undefined' ? localStorage : undefined,
  openUrl: typeof window !== 'undefined' ? (url, target) => window.open(url, target) : undefined,
})

const {
  importVisible,
  fileInputRef,
  importState,
  importResult,
  importResultExpanded,
  showImportResultBadge,
  isImportInProgress,
  importResultBadge,
  importResultSummary,
  importProgressIcon,
  importProgressText,
  openImportDialog,
  processFile,
  handleFileChange,
  handleFileDrop,
  stopPolling,
  handleCancelImport,
  restoreImportTask,
  loadImportResult,
  closeImportResult,
  downloadFailedEntries,
  formatImportTime,
  handleImport,
  downloadExampleOptions,
  handleDownloadExample,
  exportLoading,
  handleExportCSV,
  handleExportJSON,
  resetImportForKbSwitch,
  getImportGeneration,
} = importOps

const searchOps = useFaqSearchTest({
  getKbId: () => props.kbId,
  t,
  message: MessagePlugin,
  searchFAQEntries,
})

const {
  searchDrawerVisible,
  searching,
  hasSearched,
  searchResults,
  searchForm,
  handleSearch,
  toggleResult,
} = searchOps

const faqExportOptions = computed(() => [
  { content: t('knowledgeEditor.faqExport.exportCSV'), value: 'export_csv' },
  { content: t('knowledgeEditor.faqExport.exportJSON'), value: 'export_json' },
])

const faqCreateOptions = computed(() => {
  if (!canEdit.value) return []
  return [
    { content: t('knowledgeEditor.faq.editorCreate'), value: 'create', prefixIcon: () => h(TIcon, { name: 'add', size: '16px' }) },
    { content: t('knowledgeEditor.faqImport.importButton'), value: 'import', prefixIcon: () => h(TIcon, { name: 'upload', size: '16px' }) },
  ]
})

const handleFaqAction = (data: { value: string }) => {
  switch (data.value) {
    case 'create':
      openEditor()
      break
    case 'import':
      openImportDialog()
      break
    case 'search':
      searchDrawerVisible.value = true
      break
    case 'export_csv':
      handleExportCSV()
      break
    case 'export_json':
      handleExportJSON()
      break
    case 'export':
      handleExportCSV()
      break
  }
}

const handleNavigateToKbList = () => {
  router.push('/platform/knowledge-bases')
}

const handleNavigateToCurrentKB = () => {
  if (!props.kbId) return
  router.push(`/platform/knowledge-bases/${props.kbId}`)
}

const handleOpenKBSettings = () => {
  if (!props.kbId) {
    MessagePlugin.warning(t('knowledgeEditor.messages.missingId'))
    return
  }
  uiStore.openKBSettings(props.kbId)
}

const handleKnowledgeDropdownSelect = (data: { value: string }) => {
  if (!data?.value || data.value === props.kbId) return
  router.push(`/platform/knowledge-bases/${data.value}`)
}

watch(
  () => props.kbId,
  async (newKbId) => {
    resetPaginationForKbSwitch()
    batchMode.value = false
    selectedRowKeys.value = []

    const generation = resetImportForKbSwitch()
    if (!newKbId) {
      kbInfo.value = null
      return
    }

    const info = await loadKnowledgeInfo(newKbId)
    if (!info || info.type !== 'faq' || generation !== getImportGeneration()) {
      return
    }

    loadEntries()
    loadTags(true)
    await restoreImportTask()
  },
  { immediate: true },
)

useAssistantDataChange((changes) => {
  if (!changes.some(change => change.ids.knowledgeBaseIds.includes(props.kbId))) return
  void loadEntries()
  void loadTags(true)
}, { areas: ['faq'] })

onMounted(async () => {
  orgStore.fetchSharedKnowledgeBases()
  loadKnowledgeList()
  window.addEventListener('resize', handleResize)
  if (props.kbId) {
    await loadImportResult()
  }
})

onUnmounted(() => {
  stopPolling()
  window.removeEventListener('resize', handleResize)
  cleanupTimers()
})
</script>

<style scoped lang="less">
.faq-manager {
  display: flex;
  flex-direction: column;
  height: 100%;
}

.faq-content {
  flex: 1;
  display: flex;
  flex-direction: column;
  min-height: 0;
  gap: 20px;
}

.faq-main {
  display: flex;
  flex: 1;
  min-height: 0;
  background: transparent;
  border: none;
}

.faq-card-area {
  position: relative;
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  min-height: 0;
  padding: 0;
  border: none;
  overflow: hidden;
  background: transparent;
}

.faq-batch-bar-anchor {
  position: absolute;
  right: 0;
  bottom: 12px;
  left: 0;
  z-index: 6;
  display: flex;
  justify-content: center;
  padding: 0 16px;
  pointer-events: none;

  &>* {
    pointer-events: auto;
  }
}
</style>

<style lang="less" src="./faq/faq-shared.less"></style>
