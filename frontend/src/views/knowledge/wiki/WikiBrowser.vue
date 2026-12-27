<template>
  <div class="wiki-browser">
    <WikiGraphCanvas
      v-if="view === 'graph'"
      v-model:graph-search-value="graphSearchValue"
      v-model:graph-detail-level="graphDetailLevel"
      v-model:graph-drawer-visible="graphDrawerVisible"
      :knowledge-base-id="knowledgeBaseId"
      :can-edit="canEdit"
      :stats="stats"
      :graph-ready="graphReady"
      :graph-loading="graphLoading"
      :graph-error="graphError"
      :graph-controls-visible="graphControlsVisible"
      :graph-focus-group="graphFocusGroup"
      :graph-group-menu="graphGroupMenu"
      :graph-drawer-page="graphDrawerPage"
      :graph-drawer-content="graphDrawerContent"
      :graph-drawer-neighbor-hint="graphDrawerNeighborHint"
      :graph-drawer-can-bloom="graphDrawerCanBloom"
      :graph-mode="graphMode"
      :graph-center="graphCenter"
      :graph-detail-max="GRAPH_DETAIL_MAX"
      :graph-detail-marks="graphDetailMarks"
      :graph-detail-label="graphDetailLabel"
      :graph-status-card="graphStatusCard"
      :graph-search-effective-options="graphSearchEffectiveOptions"
      :graph-search-loading="graphSearchLoading"
      :graph-help-rows="graphHelpRows"
      :graph-filter-types="graphFilterTypes"
      :graph-familiar-count="graphFamiliarCount"
      :graph-unlinked-slugs="graphUnlinkedSlugs"
      :show-unlinked-nodes="showUnlinkedNodes"
      :show-arrows="showArrows"
      :graph-frontier-count="graphFrontierCount"
      :entity-graph="entityGraph"
      :entity-filters="entityFilters"
      :entity-relation-options="entityRelationOptions"
      :entity-document-options="entityDocumentOptions"
      :entity-has-mixed-edges="entityHasMixedEdges"
      :entity-checking="entityChecking"
      :entity-frontier="entityFrontier"
      :entity-details="entityDetails"
      :entity-detail-loading="entityDetailLoading"
      :entity-detail-node="entityDetailNode"
      :entity-related="entityRelated"
      :entity-related-loading="entityRelatedLoading"
      :entity-drawer-peers="entityDrawerPeers"
      :entity-relation-color="entityRelationColor"
      :entity-mixed-relation-color="entityMixedRelationColor"
      :get-type-theme="getTypeTheme"
      :get-type-label="getTypeLabel"
      :on-remote-search="handleGraphRemoteSearch"
      :on-search-enter="handleGraphSearchEnter"
      :bind-graph-ref="(el) => { graphRef = el }"
      :bind-drawer-body-ref="(el) => { drawerBodyRef = el }"
      :bind-recovery-panel="(el) => { recoveryPanel = el }"
      @focus-group="focusGraphGroup"
      @exit-focus="exitGraphFocus"
      @open-source-doc="(id) => emit('open-source-doc', id)"
      @open-page="navigateToSlug"
      @retried="loadStats"
      @published="refreshPublishedWiki"
      @search-select="handleGraphSearchSelect"
      @open-global-issues="showGlobalIssuesDrawer = true"
      @change-entity-filter="changeEntityFilter"
      @toggle-filter-type="toggleGraphFilterType"
      @toggle-unlinked="toggleUnlinkedNodes"
      @fit-view="fitGraphToView"
      @toggle-arrows="toggleArrows"
      @grow-frontier="growFrontier"
      @load-graph="loadGraph"
      @load-ego="loadEgoGraph"
      @load-bloom="loadBloomNeighbors"
      @drawer-click="handleGraphDrawerClick"
    />

    <template v-else>
      <WikiSidebar
        v-model:search-query="searchQuery"
        v-model:creating-root-folder-name="creatingRootFolderName"
        v-model:editing-name="editingName"
        :knowledge-base-id="knowledgeBaseId"
        :can-edit="canEdit"
        :stats="stats"
        :search-results="searchResults"
        :selected-page-id="selectedPage?.id"
        :loading="loading"
        :index-available="indexAvailable"
        :active-system-view="activeSystemView"
        :visible-tabs="visibleTabs"
        :active-tab="activeTab"
        :active-group="activeGroup"
        :sidebar-view-mode="sidebarViewMode"
        :sidebar-view-switching="sidebarViewSwitching"
        :sidebar-tab-switching="sidebarTabSwitching"
        :drop-target-key="dropTargetKey"
        :creating-root-folder="creatingRootFolder"
        :active-tree-rows="activeTreeRows"
        :editing-folder-id="editingFolderId"
        :active-flat-pages="activeFlatPages"
        :active-flat-state="activeFlatState"
        :has-content-pages="hasContentPages"
        :wiki-page-item-height="WIKI_PAGE_ITEM_HEIGHT"
        :format-date="formatDate"
        :get-page-icon="getPageIcon"
        :bind-recovery-panel="(el) => { recoveryPanel = el }"
        :bind-page-list-ref="(el) => { pageListRef = el }"
        :bind-tree-list-ref="(el) => { treeListRef = el }"
        :bind-group-sentinel-ref="(el) => { groupSentinelRef = el }"
        :bind-creating-root-folder-input-ref="(el) => { creatingRootFolderInputRef = el }"
        @open-source-doc="(id) => emit('open-source-doc', id)"
        @open-page="navigateToSlug"
        @retried="loadStats"
        @published="refreshPublishedWiki"
        @open-global-issues="showGlobalIssuesDrawer = true"
        @search="doSearch"
        @clear-search="searchResults = null"
        @select-page="selectPage"
        @open-index="openIndexView"
        @set-active-tab="setActiveTab"
        @switch-view-mode="switchSidebarViewMode"
        @start-create-root-folder="startCreateRootFolder"
        @submit-create-root-folder="submitCreateRootFolder"
        @cancel-create-root-folder="cancelCreateRootFolder"
        @open-create-page="openCreatePageDialog"
        @root-drag-over="onRootDragOver"
        @directory-drag-leave="onDirectoryDragLeave"
        @drop-on-directory="onDropOnDirectory"
        @toggle-directory="toggleDirectory"
        @folder-drag-start="onFolderDragStart"
        @page-drag-start="onPageDragStart"
        @page-drag-end="onPageDragEnd"
        @directory-drag-over="onDirectoryDragOver"
        @commit-rename-folder="commitRenameFolder"
        @cancel-rename-folder="cancelRenameFolder"
        @start-rename-folder="startRenameFolder"
        @create-folder="createFolder"
        @delete-folder="deleteFolder"
        @load-more-directory="(type, path) => loadPagesForType(type, { categoryPath: path })"
      />

      <WikiReaderPanel
        v-model:show-issues-box="showIssuesBox"
        :selected-page="selectedPage"
        :can-edit="canEdit"
        :nav-history-length="navHistory.length"
        :nav-from-system-view="navFromSystemView"
        :back-label="backLabel"
        :page-issues="pageIssues"
        :editing-page="editingPage"
        :saving-page="savingPage"
        :edit-form="editForm"
        :edit-conflict-version="editConflictVersion"
        :rendered-content="renderedContent"
        :parsed-source-refs="parsedSourceRefs"
        :reading-assistant-actions="readingAssistantActions"
        :active-system-view="activeSystemView"
        :index-loading="indexLoading"
        :index-markdown="indexMarkdown"
        :rendered-index-markdown="renderedIndexMarkdown"
        :index-has-more="indexHasMore"
        :has-content-pages="hasContentPages"
        :get-page-icon="getPageIcon"
        :get-type-label="getTypeLabel"
        :edit-source-visible="editSourceVisible"
        :edit-source-label="editSourceLabel"
        :edit-source-icon="editSourceIcon"
        :format-date="formatDate"
        :slug-display-name="slugDisplayName"
        :bind-reader-body-ref="(el) => { readerBodyRef = el }"
        :bind-index-body-ref="(el) => { indexBodyRef = el }"
        :bind-index-sentinel-ref="(el) => { indexSentinelRef = el }"
        @go-back="goBack"
        @auto-fix="triggerAutoFix"
        @fix-issue="triggerFixIssue"
        @ignore-issue="handleIssueIgnore"
        @save-edit="savePageEdit()"
        @cancel-edit="cancelEditPage"
        @start-edit="startEditPage"
        @open-revisions="openRevisionDrawer"
        @view-graph="(slug) => emit('view-graph', slug)"
        @confirm-delete="confirmDeletePage"
        @content-click="handleContentClick"
        @reload-conflict="reloadLatestIntoEditor"
        @overwrite-conflict="overwriteSavePage"
        @navigate-slug="navigateToSlug"
        @open-source-doc="(id) => emit('open-source-doc', id)"
      />
    </template>

    <WikiRevisionDrawer
      v-model:visible="showRevisionDrawer"
      :kb-id="props.knowledgeBaseId"
      :slug="selectedPage?.slug || ''"
      :current-page="selectedPage"
      :can-edit="props.canEdit"
      @reverted="onPageReverted"
    />

    <WikiModals
      v-model:show-global-issues-drawer="showGlobalIssuesDrawer"
      v-model:show-create-page-dialog="showCreatePageDialog"
      :image-preview-visible="imagePreviewVisible"
      :image-preview-url="imagePreviewUrl"
      :global-issues="globalIssues"
      :creating-page="creatingPage"
      :create-page-form="createPageForm"
      :pending-move="pendingMove"
      :slug-display-name="slugDisplayName"
      @close-image-preview="closeImagePreview"
      @navigate-slug-and-fix="navigateToSlugAndFix"
      @ignore-global-issue="handleGlobalIssueIgnore"
      @submit-create-page="submitCreatePage"
      @sync-create-page-slug="syncCreatePageSlug"
      @mark-slug-touched="createPageSlugTouched = true"
      @cancel-pending-move="cancelPendingMove"
      @confirm-pending-move="confirmPendingMove"
    />
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, shallowRef, watch } from 'vue'
import { useRoute } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { MessagePlugin } from 'tdesign-vue-next'
import { useAssistantDataChange } from '@/utils/assistantDataChange'
import { ensureLiteralSingleTildeOnGlobalMarked } from '@/utils/markedLiteralTilde'
import { hydrateProtectedFileImages, sanitizeMarkdownHTML } from '@/utils/security'
import { getKnowledgeDetails } from '@/api/knowledge-base'
import { useAssistantStore } from '@/stores/assistant'
import { useAssistantPageContext } from '@/composables/useAssistantPageContext'
import {
  listWikiPages,
  listWikiFolders,
  createWikiFolder,
  updateWikiFolder,
  deleteWikiFolder,
  moveWikiPage,
  createWikiPage,
  updateWikiPage,
  deleteWikiPage,
  getWikiPage,
  getWikiIndex,
  getWikiGraph,
  searchWikiPages,
  listWikiIssues,
  updateWikiIssueStatus,
  type WikiGraphData,
  type WikiPage,
  type WikiStats,
} from '@/api/wiki'
import {
  getEntityGraph,
  getEntityGraphDetails,
  probeEntityFrontier,
  searchGraphEntities,
} from './entityGraphSource'
import { GRAPH_DETAIL_MAX, type GraphCluster, type LayoutPlacement } from './wikiGraphLayout'
import WikiDocumentRecovery from './WikiDocumentRecovery.vue'
import WikiRevisionDrawer from './WikiRevisionDrawer.vue'
import WikiGraphCanvas from './WikiGraphCanvas.vue'
import WikiSidebar from './components/WikiSidebar.vue'
import WikiReaderPanel from './components/WikiReaderPanel.vue'
import WikiModals from './components/WikiModals.vue'
import { useWikiSidebarTree, WIKI_PAGE_ITEM_HEIGHT } from './useWikiSidebarTree'
import { useWikiPageReader } from './useWikiPageReader'
import { entityTypesByPair, useWikiGraphData } from './useWikiGraphData'
import { useWikiForceGraph } from './useWikiForceGraph'

const route = useRoute()
const assistant = useAssistantStore()
const { t } = useI18n()

ensureLiteralSingleTildeOnGlobalMarked()

const props = defineProps<{
  knowledgeBaseId: string
  view?: 'browser' | 'graph'
  graphSource?: 'wiki' | 'entities'
  wikiStats?: WikiStats | null
  canEdit?: boolean
}>()

const emit = defineEmits<{
  (e: 'open-source-doc', knowledgeId: string): void
  (e: 'refresh-stats'): void
  (e: 'view-graph', slug: string): void
}>()

const stats = computed(() => props.wikiStats)
const recoveryPanel = ref<InstanceType<typeof WikiDocumentRecovery> | null>(null)

// Shared graph & reader refs bridging the composables without initialization cycles
const graphRef = ref<HTMLElement | null>(null)
const graphData = ref<WikiGraphData | null>(null)
const graphReady = ref(false)
const graphMode = ref<'overview' | 'ego'>('overview')
const graphCenter = ref<string>('')
const graphDetailLevel = ref(GRAPH_DETAIL_MAX)
const graphDetailClusters = shallowRef<GraphCluster[]>([])
const graphDetailPlacements = shallowRef(new Map<string, LayoutPlacement>())
const showArrows = ref(true)
const showUnlinkedNodes = ref(true)
const graphFocusGroup = ref<{ key: string; name: string } | null>(null)
const graphGroups = ref<{ key: string; name: string; count: number }[]>([])
const graphDrawerVisible = ref(false)
const graphHighlightSlug = ref<string | null>(null)
const graphSelectedSlug = ref<string | null>(null)

let sidebarTree: ReturnType<typeof useWikiSidebarTree>
let pageReader: ReturnType<typeof useWikiPageReader>
let graphDataMgr: ReturnType<typeof useWikiGraphData>
let forceGraphMgr: ReturnType<typeof useWikiForceGraph>

function loadStats() {
  emit('refresh-stats')
}

sidebarTree = useWikiSidebarTree({
  getKbId: () => props.knowledgeBaseId,
  t,
  message: MessagePlugin,
  api: {
    listWikiPages,
    listWikiFolders,
    createWikiFolder,
    updateWikiFolder,
    deleteWikiFolder,
    moveWikiPage,
    getWikiIndex,
    searchWikiPages,
  },
  stats,
  selectedPage: computed({
    get: () => pageReader?.selectedPage.value ?? null,
    set: (val: WikiPage | null) => {
      if (pageReader) pageReader.selectedPage.value = val
    },
  }),
  getRouteQuerySlug: () => route.query.slug,
  navigateToSlug: (slug) => pageReader.navigateToSlug(slug),
  renderMarkdown: (content) => pageReader.renderMarkdown(content),
  hydrateBody: (el) => pageReader.hydrateBody(el),
  storage: typeof localStorage !== 'undefined' ? localStorage : undefined,
})

pageReader = useWikiPageReader({
  getKbId: () => props.knowledgeBaseId,
  getView: () => props.view,
  t,
  message: MessagePlugin,
  api: {
    getWikiPage,
    updateWikiPage,
    deleteWikiPage,
    createWikiPage,
    listWikiIssues,
    updateWikiIssueStatus,
    getKnowledgeDetails,
  },
  assistant,
  sanitizeMarkdownHTML,
  hydrateProtectedFileImages,
  pages: sidebarTree.pages,
  activeSystemView: sidebarTree.activeSystemView,
  openIndexView: () => sidebarTree.openIndexView(),
  loadPages: () => sidebarTree.loadPages(),
  loadStats,
  updateSidebarPageTitle: (slug, title) => sidebarTree.updateSidebarPageTitle(slug, title),
  onGraphSearchSelect: (slug) => { void graphDataMgr.handleGraphSearchSelect(slug) },
  logError: (...args) => console.error(...args),
})

graphDataMgr = useWikiGraphData({
  getKbId: () => props.knowledgeBaseId,
  getGraphSource: () => props.graphSource,
  getRouteQuerySlug: () => route.query.slug,
  t,
  api: {
    getWikiGraph,
    getWikiPage,
    searchWikiPages,
  },
  entitySource: {
    getEntityGraph,
    getEntityGraphDetails,
    probeEntityFrontier,
    searchGraphEntities,
  },
  renderMarkdown: (content) => pageReader.renderMarkdown(content),
  hydrateBody: (el) => pageReader.hydrateBody(el),
  getTypeLabel: (type) => sidebarTree.getTypeLabel(type),
  openImagePreview: (url) => {
    pageReader.imagePreviewUrl.value = url
    pageReader.imagePreviewVisible.value = true
  },
  forceGraph: {
    renderGraph: (opts) => forceGraphMgr.renderGraph(opts),
    findGraphNode: (slug) => forceGraphMgr.findGraphNode(slug),
    centerViewportOnNode: (node) => forceGraphMgr.centerViewportOnNode(node as any),
    highlightSelectedNode: (slug) => forceGraphMgr.highlightSelectedNode(slug),
    updateEntityFrontierElements: (keys) => forceGraphMgr.updateEntityFrontierElements(keys),
  },
  graphRef,
  graphData,
  graphReady,
  graphMode,
  graphCenter,
  graphDetailLevel,
  graphDetailClusters,
  graphDetailPlacements,
  showArrows,
  showUnlinkedNodes,
  graphFocusGroup,
  graphGroups,
  graphDrawerVisible,
  graphHighlightSlug,
  graphSelectedSlug,
})

forceGraphMgr = useWikiForceGraph({
  t,
  graphRef,
  graphData,
  graphReady,
  graphMode,
  graphCenter,
  graphDetailLevel,
  graphDetailClusters,
  graphDetailPlacements,
  showArrows,
  showUnlinkedNodes,
  graphUnlinkedSlugs: graphDataMgr.graphUnlinkedSlugs,
  entityGraph: graphDataMgr.entityGraph,
  entityFrontier: graphDataMgr.entityFrontier,
  entityTypesByPair,
  entityRelationColor: graphDataMgr.entityRelationColor,
  entityMixedRelationColor: graphDataMgr.entityMixedRelationColor,
  graphFocusGroup,
  graphGroups,
  graphDrawerVisible,
  graphHighlightSlug,
  graphSelectedSlug,
  openGraphDrawer: (slug) => graphDataMgr.openGraphDrawer(slug),
  openEntityDrawer: (slug, related) => graphDataMgr.openEntityDrawer(slug, related),
  loadEgoGraph: (slug, depth) => graphDataMgr.loadEgoGraph(slug, depth),
  loadBloomNeighbors: (slug, depth) => graphDataMgr.loadBloomNeighbors(slug, depth),
})

const graphGroupMenu = computed(() => graphGroups.value
  .filter(group => group.key !== graphFocusGroup.value?.key)
  .map(group => ({ value: group.key, content: `${group.name} · ${group.count}` })))

const {
  pages,
  indexMarkdown,
  indexLoading,
  indexAvailable,
  indexBodyRef,
  indexSentinelRef,
  activeSystemView,
  renderedIndexMarkdown,
  indexHasMore,
  searchResults,
  searchQuery,
  loading,
  activeTab,
  sidebarViewMode,
  pageListRef,
  sidebarViewSwitching,
  sidebarTabSwitching,
  hasContentPages,
  visibleTabs,
  activeGroup,
  activeFlatPages,
  activeFlatState,
  activeTreeRows,
  groupSentinelRef,
  treeListRef,
  dropTargetKey,
  pendingMove,
  editingFolderId,
  editingName,
  creatingRootFolder,
  creatingRootFolderName,
  creatingRootFolderInputRef,
  getTypeTheme,
  getTypeLabel,
  getPageIcon,
  formatDate,
  toggleDirectory,
  loadPagesForType,
  loadPages,
  openIndexView,
  doSearch,
  switchSidebarViewMode,
  setActiveTab,
  startCreateRootFolder,
  cancelCreateRootFolder,
  submitCreateRootFolder,
  startRenameFolder,
  cancelRenameFolder,
  commitRenameFolder,
  createFolder,
  deleteFolder,
  onPageDragStart,
  onFolderDragStart,
  onPageDragEnd,
  onDirectoryDragOver,
  onRootDragOver,
  onDirectoryDragLeave,
  onDropOnDirectory,
  cancelPendingMove,
  confirmPendingMove,
  cleanupObservers,
} = sidebarTree

const {
  selectedPage,
  navHistory,
  navFromSystemView,
  backLabel,
  readerBodyRef,
  pageIssues,
  showIssuesBox,
  showGlobalIssuesDrawer,
  globalIssues,
  imagePreviewVisible,
  imagePreviewUrl,
  closeImagePreview,
  readingAssistantActions,
  parsedSourceRefs,
  renderedContent,
  editingPage,
  savingPage,
  editForm,
  editConflictVersion,
  showRevisionDrawer,
  showCreatePageDialog,
  creatingPage,
  createPageForm,
  createPageSlugTouched,
  slugDisplayName,
  renderMarkdown,
  hydrateBody,
  handleContentClick,
  selectPage,
  navigateToSlug,
  goBack,
  refreshSelectedPage,
  loadGlobalIssues,
  navigateToSlugAndFix,
  handleGlobalIssueIgnore,
  handleIssueIgnore,
  triggerFixIssue,
  triggerAutoFix,
  startEditPage,
  cancelEditPage,
  savePageEdit,
  overwriteSavePage,
  reloadLatestIntoEditor,
  confirmDeletePage,
  openRevisionDrawer,
  onPageReverted,
  openCreatePageDialog,
  syncCreatePageSlug,
  submitCreatePage,
  editSourceVisible,
  editSourceLabel,
  editSourceIcon,
} = pageReader

const {
  entityGraph,
  entityFilters,
  entityRelationOptions,
  entityDocumentOptions,
  entityDetails,
  entityRelated,
  entityRelatedLoading,
  entityDetailLoading,
  entityDetailNode,
  entityHasMixedEdges,
  entityDrawerPeers,
  entityFrontier,
  entityChecking,
  entityRelationColor,
  entityMixedRelationColor,
  graphLoading,
  graphError,
  graphControlsVisible,
  graphUnlinkedSlugs,
  graphFilterTypes,
  graphDetailMarks,
  graphDetailLabel,
  graphDrawerPage,
  graphDrawerContent,
  graphDrawerNeighborHint,
  graphDrawerCanBloom,
  graphFrontierCount,
  graphFamiliarCount,
  graphHelpRows,
  graphStatusCard,
  graphSearchValue,
  graphSearchLoading,
  graphSearchEffectiveOptions,
  drawerBodyRef,
  loadGraph,
  loadEgoGraph,
  loadBloomNeighbors,
  growFrontier,
  toggleGraphFilterType,
  toggleUnlinkedNodes,
  changeEntityFilter,
  handleGraphDrawerClick,
  handleGraphRemoteSearch,
  handleGraphSearchSelect,
  handleGraphSearchEnter,
  cleanupGraphData,
} = graphDataMgr

const {
  fitGraphToView,
  focusGraphGroup,
  exitGraphFocus,
  toggleArrows,
  dispose: disposeForceGraph,
} = forceGraphMgr

useAssistantPageContext(() => {
  const page = selectedPage.value
  if (!page) return null
  return {
    page: 'wiki',
    knowledgeBaseId: props.knowledgeBaseId,
    wikiSlug: page.slug,
    wikiTitle: page.title,
    wikiIssueIds: pageIssues.value.map(issue => issue.id),
  }
})

function refreshPublishedWiki() {
  void loadPages()
  void refreshSelectedPage()
  if (props.view === 'graph') void loadGraph()
}

watch(stats, (next, previous) => {
  if (!next || entityGraph.value) return
  const finished = !!previous && (previous.is_active || previous.pending_tasks > 0)
    && !next.is_active && !next.pending_tasks
  recoveryPanel.value?.refresh(finished)
  if (finished) refreshPublishedWiki()
})

watch(() => assistant.visible, (visible, wasVisible) => {
  if (!wasVisible || visible || editingPage.value) return
  void refreshSelectedPage()
  void loadStats()
})

watch(() => props.view, (v) => {
  if (v === 'graph') {
    loadGraph()
  } else if (v === 'browser') {
    nextTick(async () => {
      if (readerBodyRef.value && renderedContent.value) {
        await hydrateBody(readerBodyRef.value)
      }
    })
  }
})

watch(() => route.query.slug, (newSlug) => {
  if (entityGraph.value) return
  if (newSlug && typeof newSlug === 'string') {
    if (!selectedPage.value || selectedPage.value.slug !== newSlug) {
      if (props.view === 'graph') {
        handleGraphSearchSelect(newSlug)
      } else {
        navigateToSlug(newSlug)
      }
    }
  }
})

useAssistantDataChange((changes) => {
  if (!changes.some(change => change.ids.knowledgeBaseIds.includes(props.knowledgeBaseId))) return
  void loadPages()
  void refreshSelectedPage()
  void loadStats()
  if (showGlobalIssuesDrawer.value) void loadGlobalIssues()
}, { areas: ['wiki'] })

onMounted(() => {
  if (!entityGraph.value) {
    loadPages()
    if (stats.value && !stats.value.is_active && !stats.value.pending_tasks) loadStats()
  }
  if (props.view === 'graph') loadGraph()
})

onUnmounted(() => {
  cleanupGraphData()
  disposeForceGraph()
  cleanupObservers()
})
</script>

<style scoped lang="less">
.wiki-browser {
  display: flex;
  height: 100%;
  min-height: 0;
  background: var(--td-bg-color-container);
  --wiki-list-inset-x: 10px;
  --wiki-list-row-radius: 6px;
  --wiki-list-row-min-height: 30px;
}
</style>

<style lang="less" src="./components/wiki-shared.less"></style>
<style lang="less" src="@/components/css/wiki-graph-drawer.less"></style>
