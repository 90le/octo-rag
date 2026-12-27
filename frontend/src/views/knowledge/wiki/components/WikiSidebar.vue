<template>
  <aside class="wiki-sidebar">
    <div class="wiki-sidebar-header">
      <WikiDocumentRecovery
        :ref="(el: any) => bindRecoveryPanel(el)"
        :knowledge-base-id="knowledgeBaseId"
        :can-edit="canEdit"
        @open-source-doc="id => emit('open-source-doc', id)"
        @open-page="slug => emit('open-page', slug)"
        @retried="emit('retried')"
        @published="emit('published')"
      />

      <div
        v-if="stats && stats.pending_issues > 0"
        class="wiki-global-issues-status"
        @click="emit('open-global-issues')"
      >
        <t-icon name="error-circle" style="color: var(--td-warning-color);" />
        <span class="queue-text">{{ $t('knowledgeEditor.wikiBrowser.globalIssuesCount', { count: stats.pending_issues }) }}</span>
      </div>
      <t-input
        :model-value="searchQuery"
        :placeholder="$t('knowledgeEditor.wikiBrowser.searchPlaceholder')"
        clearable
        @update:model-value="(val: string) => emit('update:searchQuery', val)"
        @enter="emit('search')"
        @clear="emit('clear-search')"
      >
        <template #prefixIcon><t-icon name="search" /></template>
      </t-input>
    </div>

    <div :ref="(el) => bindPageListRef(el as HTMLElement | null)" class="wiki-page-list">
      <template v-if="searchResults !== null">
        <div
          v-for="page in searchResults"
          :key="page.id"
          :class="['wiki-page-item', { active: selectedPageId === page.id }]"
          @click="emit('select-page', page)"
        >
          <div class="wiki-page-item-title">{{ page.title }}</div>
          <div class="wiki-page-item-summary">{{ page.summary }}</div>
          <div class="wiki-page-item-meta">
            <span>{{ formatDate(page.updated_at) }}</span>
          </div>
        </div>
        <div v-if="searchResults.length === 0 && !loading" class="wiki-empty-state">
          <p class="wiki-empty-desc">{{ $t('knowledgeEditor.wikiBrowser.searchNoResults') || '没有找到匹配的页面' }}</p>
        </div>
      </template>

      <template v-else>
        <div
          v-if="indexAvailable"
          :class="['wiki-nav-item', { active: activeSystemView === 'index' }]"
          @click="emit('open-index')"
        >
          <t-icon name="catalog" class="wiki-nav-icon" />
          <span class="wiki-nav-text">{{ $t('knowledgeEditor.wikiBrowser.indexTitle') }}</span>
        </div>

        <div v-if="indexAvailable" class="wiki-sidebar-divider"></div>

        <div v-if="visibleTabs.length > 0 || activeGroup" class="wiki-tree-panel">
          <div v-if="visibleTabs.length > 0" class="wiki-tab-bar">
            <div class="wiki-tab-bar-scroll">
              <div
                v-for="tab in visibleTabs"
                :key="tab.type"
                :class="['wiki-tab', { active: activeTab === tab.type }]"
                @click="emit('set-active-tab', tab.type)"
              >
                <span class="wiki-tab-label">{{ tab.label }}</span>
                <span class="wiki-tab-count">{{ tab.total }}</span>
              </div>
            </div>
            <div class="wiki-tab-bar-actions">
              <div
                class="wiki-view-toggle"
                role="group"
                :aria-label="$t('knowledgeEditor.wikiBrowser.viewModeToggle')"
              >
                <t-tooltip :content="$t('knowledgeEditor.wikiBrowser.viewTree')" placement="top">
                  <button
                    type="button"
                    class="wiki-view-toggle-btn"
                    :class="{ active: sidebarViewMode === 'tree' }"
                    :aria-pressed="sidebarViewMode === 'tree'"
                    :aria-label="$t('knowledgeEditor.wikiBrowser.viewTree')"
                    :disabled="sidebarViewSwitching"
                    @click="emit('switch-view-mode', 'tree')"
                  >
                    <t-icon name="tree-list" />
                  </button>
                </t-tooltip>
                <t-tooltip :content="$t('knowledgeEditor.wikiBrowser.viewList')" placement="top">
                  <button
                    type="button"
                    class="wiki-view-toggle-btn"
                    :class="{ active: sidebarViewMode === 'list' }"
                    :aria-pressed="sidebarViewMode === 'list'"
                    :aria-label="$t('knowledgeEditor.wikiBrowser.viewList')"
                    :disabled="sidebarViewSwitching"
                    @click="emit('switch-view-mode', 'list')"
                  >
                    <t-icon name="view-list" />
                  </button>
                </t-tooltip>
              </div>
              <t-tooltip v-if="canEdit" :content="$t('knowledgeEditor.wikiBrowser.newRootFolder')" placement="top">
                <button
                  type="button"
                  class="wiki-tab-bar-action"
                  :disabled="sidebarViewMode !== 'tree' || sidebarViewSwitching || sidebarTabSwitching"
                  :aria-label="$t('knowledgeEditor.wikiBrowser.newRootFolder')"
                  @click.stop="emit('start-create-root-folder')"
                >
                  <t-icon name="folder-add" />
                </button>
              </t-tooltip>
              <t-tooltip v-if="canEdit" :content="$t('knowledgeEditor.wikiBrowser.newPageBtn')" placement="top">
                <button
                  type="button"
                  class="wiki-tab-bar-action"
                  :aria-label="$t('knowledgeEditor.wikiBrowser.newPageBtn')"
                  @click.stop="emit('open-create-page')"
                >
                  <t-icon name="file-add" />
                </button>
              </t-tooltip>
            </div>
          </div>

          <template v-if="activeGroup && sidebarViewMode === 'tree'">
            <div
              :ref="(el) => bindTreeListRef(el as HTMLElement | null)"
              :class="['wiki-tree-list', { 'wiki-tree-list--root-drop': dropTargetKey === '__root__' }]"
              @dragover.prevent="emit('root-drag-over', $event)"
              @dragleave="emit('directory-drag-leave', '__root__')"
              @drop.prevent="emit('drop-on-directory', $event, '', [])"
            >
              <div
                v-if="creatingRootFolder"
                class="wiki-directory-item wiki-directory-item--editing"
                :style="{ '--wiki-tree-depth': 0 }"
                @click.stop
              >
                <input
                  :ref="(el) => bindCreatingRootFolderInputRef(el as HTMLInputElement | null)"
                  :value="creatingRootFolderName"
                  class="wiki-directory-rename-input"
                  :placeholder="$t('knowledgeEditor.wikiBrowser.folderNamePlaceholder')"
                  @input="(e) => emit('update:creatingRootFolderName', (e.target as HTMLInputElement).value)"
                  @keydown.enter="emit('submit-create-root-folder')"
                  @keydown.esc="emit('cancel-create-root-folder')"
                />
                <div class="wiki-tree-trailing wiki-folder-inline-actions">
                  <t-button
                    variant="text"
                    theme="default"
                    size="small"
                    class="wiki-folder-action-btn confirm"
                    @click.stop="emit('submit-create-root-folder')"
                  >
                    <t-icon name="check" size="16px" />
                  </t-button>
                  <t-button
                    variant="text"
                    theme="default"
                    size="small"
                    class="wiki-folder-action-btn cancel"
                    @click.stop="emit('cancel-create-root-folder')"
                  >
                    <t-icon name="close" size="16px" />
                  </t-button>
                </div>
              </div>
              <template v-for="item in activeTreeRows" :key="item.rowKey">
                <div
                  v-if="item.kind === 'directory'"
                  :class="['wiki-directory-item', { 'wiki-directory-item--drop': dropTargetKey === item.pathKey }]"
                  :style="{ '--wiki-tree-depth': item.depth }"
                  :draggable="editingFolderId !== item.folderId"
                  @click="emit('toggle-directory', item.pathKey)"
                  @dragstart="emit('folder-drag-start', $event, item.folderId, item.path)"
                  @dragend="emit('page-drag-end')"
                  @dragover.prevent.stop="emit('directory-drag-over', $event, item.pathKey)"
                  @dragleave.stop="emit('directory-drag-leave', item.pathKey)"
                  @drop.prevent.stop="emit('drop-on-directory', $event, item.folderId, item.path)"
                >
                  <t-icon :name="item.collapsed ? 'chevron-right' : 'chevron-down'" class="wiki-directory-toggle" />
                  <input
                    v-if="editingFolderId === item.folderId"
                    :value="editingName"
                    class="wiki-directory-rename-input"
                    :placeholder="$t('knowledgeEditor.wikiBrowser.folderNamePlaceholder')"
                    @click.stop
                    @input="(e) => emit('update:editingName', (e.target as HTMLInputElement).value)"
                    @keydown.enter="emit('commit-rename-folder', item.folderId, item.label)"
                    @keydown.esc="emit('cancel-rename-folder')"
                    @blur="emit('commit-rename-folder', item.folderId, item.label)"
                  />
                  <template v-else>
                    <span class="wiki-directory-title">{{ item.label }}</span>
                    <div class="wiki-tree-trailing">
                      <span class="wiki-directory-count">{{ item.count }}</span>
                      <WikiFolderActions
                        v-if="item.folderId"
                        :name="item.label"
                        :page-count="item.count"
                        :has-children="item.hasChildren"
                        @create="(name: string) => emit('create-folder', item.folderId, item.path, name)"
                        @rename="() => emit('start-rename-folder', item.folderId, item.label)"
                        @delete="() => emit('delete-folder', item.folderId)"
                      />
                    </div>
                  </template>
                </div>
                <div
                  v-else-if="item.kind === 'load-more'"
                  class="wiki-directory-load-more"
                  :data-loadmore-key="item.rowKey"
                  :style="{ '--wiki-tree-depth': item.depth }"
                  @click="emit('load-more-directory', item.type, item.path)"
                >
                  <t-loading v-if="item.loading" size="small" />
                  <template v-else>
                    <t-icon name="chevron-down" />
                    <span>{{ $t('knowledgeEditor.wikiBrowser.loadMoreShort') }}</span>
                  </template>
                </div>
                <div
                  v-else
                  :class="['wiki-page-item', 'wiki-page-item--tree', { active: selectedPageId === item.page.id }]"
                  :style="{ '--wiki-tree-depth': item.depth }"
                  :title="item.page.title"
                  draggable="true"
                  @click="emit('select-page', item.page)"
                  @dragstart="emit('page-drag-start', $event, item.page)"
                  @dragend="emit('page-drag-end')"
                >
                  <t-icon
                    :name="getPageIcon(item.page)"
                    :class="['wiki-page-file-icon', `wiki-page-file-icon--${item.page.page_type}`]"
                  />
                  <span class="wiki-page-item-title">{{ item.page.title }}</span>
                </div>
              </template>
            </div>
            <div
              v-if="activeGroup.hasMore"
              :ref="(el) => bindGroupSentinelRef(el as HTMLElement | null)"
              class="wiki-group-sentinel"
              :data-type="activeGroup.type"
            ></div>
            <div v-if="activeGroup.loading" class="wiki-group-loading">
              <t-loading size="small" />
            </div>
          </template>

          <template v-else-if="activeGroup">
            <RecycleScroller
              v-slot="{ item }"
              class="wiki-group-scroller"
              :items="activeFlatPages"
              :item-size="wikiPageItemHeight"
              key-field="id"
              :buffer="400"
              page-mode
            >
              <div
                :class="['wiki-page-item', 'wiki-page-item--list', { active: selectedPageId === item.id }]"
                @click="emit('select-page', item)"
              >
                <div class="wiki-page-item-title">{{ item.title }}</div>
                <div class="wiki-page-item-summary">{{ item.summary }}</div>
                <div class="wiki-page-item-meta">
                  <span>{{ formatDate(item.updated_at) }}</span>
                </div>
              </div>
            </RecycleScroller>
            <div
              v-if="activeFlatState?.hasMore"
              :ref="(el) => bindGroupSentinelRef(el as HTMLElement | null)"
              class="wiki-group-sentinel"
              :data-type="activeGroup.type"
            ></div>
            <div v-if="activeFlatState?.loading" class="wiki-group-loading">
              <t-loading size="small" />
            </div>
          </template>
        </div>

        <div v-if="!hasContentPages && !loading" class="wiki-empty-state">
          <div class="wiki-empty-icon">
            <t-icon name="file-unknown" size="36px" />
          </div>
          <p class="wiki-empty-title">{{ $t('knowledgeEditor.wikiBrowser.emptyTitle') }}</p>
          <p class="wiki-empty-desc">{{ $t('knowledgeEditor.wikiBrowser.emptyDesc') }}</p>
        </div>
      </template>
    </div>
  </aside>
</template>

<script setup lang="ts">
import { RecycleScroller } from 'vue-virtual-scroller'
import type { WikiPage, WikiStats } from '@/api/wiki'
import WikiDocumentRecovery from '../WikiDocumentRecovery.vue'
import WikiFolderActions from '../WikiFolderActions.vue'
import type { SidebarViewMode, WikiTreeRow } from '../useWikiSidebarTree'

defineProps<{
  knowledgeBaseId: string
  canEdit?: boolean
  stats?: WikiStats | null
  searchQuery: string
  searchResults: WikiPage[] | null
  selectedPageId?: string
  loading: boolean
  indexAvailable: boolean
  activeSystemView: '' | 'index'
  visibleTabs: Array<{ type: string; label: string; total: number }>
  activeTab: string
  activeGroup: { type: string; label: string; pages: WikiPage[]; total: number; loading: boolean; hasMore: boolean } | null
  sidebarViewMode: SidebarViewMode
  sidebarViewSwitching: boolean
  sidebarTabSwitching: boolean
  dropTargetKey: string
  creatingRootFolder: boolean
  creatingRootFolderName: string
  activeTreeRows: WikiTreeRow[]
  editingFolderId: string
  editingName: string
  activeFlatPages: WikiPage[]
  activeFlatState: { loading: boolean; hasMore: boolean } | null
  hasContentPages: boolean
  wikiPageItemHeight: number
  formatDate: (dateStr: string) => string
  getPageIcon: (page: WikiPage) => string
  bindRecoveryPanel: (el: any) => void
  bindPageListRef: (el: HTMLElement | null) => void
  bindTreeListRef: (el: HTMLElement | null) => void
  bindGroupSentinelRef: (el: HTMLElement | null) => void
  bindCreatingRootFolderInputRef: (el: HTMLInputElement | null) => void
}>()

const emit = defineEmits<{
  (e: 'update:searchQuery', value: string): void
  (e: 'update:creatingRootFolderName', value: string): void
  (e: 'update:editingName', value: string): void
  (e: 'open-source-doc', id: string): void
  (e: 'open-page', slug: string): void
  (e: 'retried'): void
  (e: 'published'): void
  (e: 'open-global-issues'): void
  (e: 'search'): void
  (e: 'clear-search'): void
  (e: 'select-page', page: WikiPage): void
  (e: 'open-index'): void
  (e: 'set-active-tab', type: string): void
  (e: 'switch-view-mode', mode: SidebarViewMode): void
  (e: 'start-create-root-folder'): void
  (e: 'submit-create-root-folder'): void
  (e: 'cancel-create-root-folder'): void
  (e: 'open-create-page'): void
  (e: 'root-drag-over', event: DragEvent): void
  (e: 'directory-drag-leave', pathKey: string): void
  (e: 'drop-on-directory', event: DragEvent, folderId: string, path: string[]): void
  (e: 'toggle-directory', pathKey: string): void
  (e: 'folder-drag-start', event: DragEvent, folderId: string, path: string[]): void
  (e: 'page-drag-start', event: DragEvent, page: WikiPage): void
  (e: 'page-drag-end'): void
  (e: 'directory-drag-over', event: DragEvent, pathKey: string): void
  (e: 'commit-rename-folder', folderId: string, originalName: string): void
  (e: 'cancel-rename-folder'): void
  (e: 'start-rename-folder', folderId: string, currentName: string): void
  (e: 'create-folder', parentId: string, parentPath: string[], name: string): void
  (e: 'delete-folder', folderId: string): void
  (e: 'load-more-directory', type: string, path: string[]): void
}>()
</script>

<style scoped lang="less">
.wiki-sidebar {
  width: 280px;
  min-width: 240px;
  border-right: 1px solid var(--td-component-stroke);
  display: flex;
  flex-direction: column;
  flex-shrink: 0;
  background: var(--td-bg-color-container);
}

.wiki-sidebar-header {
  padding: 0 10px 8px 0;
  margin-left: -8px;
  padding-left: 8px;
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.wiki-page-list {
  flex: 1;
  overflow-y: auto;
  padding: 0 8px 12px 0;
  margin-left: -8px;
  padding-left: 8px;
}

.wiki-tree-list {
  padding: 0 0 4px;
}

.wiki-tree-panel {
  --wiki-tree-depth-indent: 14px;
  padding: 0;
}

.wiki-tab-bar {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 4px 0 6px;
  position: sticky;
  top: 0;
  z-index: 10;
  background: var(--td-bg-color-container);
}

.wiki-tab-bar-scroll {
  display: flex;
  gap: 16px;
  min-width: 0;
  flex: 1;
  overflow-x: auto;
  scrollbar-width: none;

  &::-webkit-scrollbar {
    display: none;
  }
}

.wiki-tab-bar-actions {
  flex-shrink: 0;
  display: flex;
  align-items: center;
  gap: 6px;
}

.wiki-view-toggle {
  display: inline-flex;
  align-items: center;
  padding: 2px;
  border-radius: var(--app-radius-sm);
  background: var(--td-bg-color-container);
  border: 1px solid var(--td-component-stroke);
}

.wiki-view-toggle-btn {
  width: 24px;
  height: 22px;
  padding: 0;
  border: 0;
  border-radius: var(--app-radius-xs);
  background: transparent;
  color: var(--td-text-color-secondary);
  display: inline-flex;
  align-items: center;
  justify-content: center;
  cursor: pointer;
  transition: background-color var(--app-motion-instant) ease, color var(--app-motion-instant) ease;

  &:hover {
    color: var(--td-text-color-primary);
  }

  &.active {
    color: var(--td-brand-color);
    background: var(--td-bg-color-container);
    box-shadow: 0 1px 2px rgba(0, 0, 0, 0.06);
  }

  .t-icon {
    font-size: var(--app-text-lg);
  }
}

.wiki-tab-bar-action {
  width: 26px;
  height: 26px;
  padding: 0;
  border: 0;
  border-radius: var(--app-radius-sm);
  background: transparent;
  color: var(--td-text-color-secondary);
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
  cursor: pointer;
  transition: background-color var(--app-motion-fast) ease, color var(--app-motion-fast) ease;

  .t-icon {
    font-size: var(--app-text-lg);
  }

  &:hover {
    color: var(--td-brand-color);
    background: var(--td-bg-color-container-hover);
  }

  &:disabled {
    color: var(--td-text-color-placeholder);
    background: transparent;
    cursor: not-allowed;
    opacity: 0.45;
  }
}

.wiki-tree-trailing {
  display: flex;
  align-items: center;
  justify-content: flex-end;
  gap: 2px;
  margin-left: auto;
  flex-shrink: 0;
}

.wiki-group-sentinel {
  height: 1px;
  width: 100%;
}

.wiki-group-loading {
  display: flex;
  justify-content: center;
  padding: 6px 0;
}

.wiki-nav-item {
  display: flex;
  align-items: center;
  gap: 8px;
  min-height: var(--wiki-list-row-min-height);
  padding: 0 10px 0 var(--wiki-list-inset-x);
  border-radius: var(--wiki-list-row-radius);
  cursor: pointer;
  margin-bottom: 0;
  transition: background var(--app-motion-fast) ease, color var(--app-motion-fast) ease;

  &:hover {
    background: var(--td-bg-color-container-hover);
  }

  &.active {
    background: var(--td-bg-color-container-hover);

    .wiki-nav-text {
      color: var(--td-brand-color);
      font-weight: 400;
    }

    .wiki-nav-icon {
      color: var(--td-brand-color);
    }
  }

  .wiki-nav-icon {
    font-size: var(--app-text-xl);
    color: var(--td-text-color-secondary);
  }

  .wiki-nav-text {
    font-size: var(--app-text-base);
    font-weight: 400;
    line-height: 20px;
    color: var(--td-text-color-primary);
  }
}

.wiki-sidebar-divider {
  height: 1px;
  background: var(--td-component-stroke);
  margin: 6px 0;
}

.wiki-tab {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 7px 2px 8px;
  border-radius: 0;
  font-size: var(--app-text-md);
  color: var(--td-text-color-secondary);
  cursor: pointer;
  white-space: nowrap;
  flex-shrink: 0;
  position: relative;
  transition: background var(--app-motion-fast), color var(--app-motion-fast);

  &:hover {
    color: var(--td-text-color-primary);
  }

  &.active {
    color: var(--td-brand-color);
    font-weight: 600;

    &::after {
      content: '';
      position: absolute;
      left: 2px;
      right: 2px;
      bottom: 1px;
      height: 2px;
      border-radius: 2px 2px 0 0;
      background: var(--td-brand-color);
    }
  }

  .wiki-tab-count {
    font-size: var(--app-text-xs);
    padding: 0;
    line-height: 1;
    color: var(--td-text-color-placeholder);
  }

  &.active .wiki-tab-count {
    color: var(--td-brand-color);
    font-weight: 500;
  }
}

.wiki-page-item {
  min-height: var(--wiki-list-row-min-height);
  box-sizing: border-box;
  overflow: hidden;
  padding: 6px 10px 6px var(--wiki-list-inset-x);
  border-radius: var(--wiki-list-row-radius);
  cursor: pointer;
  margin-bottom: 0;
  user-select: none;
  transition: background var(--app-motion-fast) ease, color var(--app-motion-fast) ease;

  &:hover {
    background: var(--td-bg-color-container-hover);
  }

  &.active {
    background: var(--td-bg-color-container-hover);

    .wiki-page-item-title {
      color: var(--td-brand-color);
    }
  }
}

.wiki-group-scroller {
  min-height: 60px;
  margin: 4px 0;
}

.wiki-page-item--list {
  height: 98px;
  padding: 8px 10px 8px var(--wiki-list-inset-x);
}

.wiki-page-item--list .wiki-page-item-title {
  display: block;
  font-size: var(--app-text-base);
  font-weight: 400;
  line-height: 20px;
  margin-bottom: 4px;
  color: var(--td-text-color-primary);
  transition: color var(--app-motion-fast) ease;
}

.wiki-page-item-summary {
  font-size: var(--app-text-sm);
  line-height: 1.5;
  color: var(--td-text-color-secondary);
  display: -webkit-box;
  -webkit-line-clamp: 2;
  -webkit-box-orient: vertical;
  overflow: hidden;
  margin-bottom: 6px;
}

.wiki-page-item-meta {
  display: flex;
  align-items: center;
  justify-content: space-between;
  font-size: var(--app-text-xs);
  color: var(--td-text-color-placeholder);
}

.wiki-directory-item {
  height: 34px;
  box-sizing: border-box;
  overflow: hidden;
  display: flex;
  align-items: center;
  gap: 6px;
  padding: 0 10px 0 calc(var(--wiki-tree-depth, 0) * var(--wiki-tree-depth-indent, 14px) + var(--wiki-list-inset-x));
  border-radius: var(--wiki-list-row-radius);
  cursor: pointer;
  margin: 0;
  color: var(--td-text-color-secondary);
  background: transparent;
  user-select: none;
  transition: background var(--app-motion-fast) ease, color var(--app-motion-fast) ease;

  &:hover {
    background: var(--td-bg-color-container-hover);
    color: var(--td-text-color-primary);

    :deep(.wiki-directory-action--reveal) {
      opacity: 1;
    }
  }
}

.wiki-directory-rename-input {
  flex: 1;
  min-width: 0;
  height: 24px;
  border: 1px solid var(--td-brand-color);
  border-radius: var(--app-radius-xs);
  padding: 0 6px;
  font-size: var(--app-text-md);
  color: var(--td-text-color-primary);
  background: var(--td-bg-color-container);
  outline: none;
}

.wiki-directory-item--drop {
  background: var(--td-brand-color-light);
  box-shadow: inset 0 0 0 1px var(--td-brand-color);
}

.wiki-directory-item--editing {
  cursor: default;

  &:hover {
    background: transparent;
    color: var(--td-text-color-secondary);
  }
}

.wiki-folder-inline-actions {
  display: flex;
  gap: 2px;
  flex-shrink: 0;

  :deep(.t-button) {
    padding: 0 4px;
    height: 24px;
  }

  :deep(.wiki-folder-action-btn) {
    border-radius: var(--app-radius-xs);
    transition: all var(--app-motion-base) ease;

    .t-icon {
      font-size: var(--app-text-base);
    }
  }

  :deep(.wiki-folder-action-btn.confirm) {
    background: transparent;
    color: var(--td-text-color-secondary);

    &:hover {
      background: var(--td-bg-color-secondarycontainer);
      color: var(--td-brand-color);
    }
  }

  :deep(.wiki-folder-action-btn.cancel) {
    background: transparent;
    color: var(--td-text-color-secondary);

    &:hover {
      background: var(--td-bg-color-secondarycontainer);
      color: var(--td-error-color);
    }
  }
}

.wiki-tree-list--root-drop {
  border-radius: var(--app-radius-sm);
  box-shadow: inset 0 0 0 1px var(--td-brand-color);
}

.wiki-directory-toggle,
.wiki-page-file-icon {
  flex: 0 0 auto;
  color: var(--td-text-color-placeholder);
  font-size: var(--app-text-lg);
}

.wiki-directory-title,
.wiki-page-item-title {
  min-width: 0;
  flex: 1;
  font-size: var(--app-text-md);
  color: var(--td-text-color-primary);
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.wiki-directory-title {
  font-weight: 600;
}

.wiki-directory-count {
  flex: 0 0 auto;
  min-width: 16px;
  text-align: right;
  font-size: var(--app-text-xs);
  line-height: 18px;
  color: var(--td-text-color-placeholder);
  font-variant-numeric: tabular-nums;
}

.wiki-directory-load-more {
  height: 30px;
  box-sizing: border-box;
  display: flex;
  align-items: center;
  gap: 6px;
  padding-left: calc(var(--wiki-tree-depth, 0) * var(--wiki-tree-depth-indent, 14px));
  border-radius: var(--app-radius-sm);
  cursor: pointer;
  margin: 1px 0;
  color: var(--td-brand-color);
  font-size: var(--app-text-sm);

  &:hover {
    background: var(--td-brand-color-light);
  }
}

.wiki-page-item--tree {
  display: flex;
  align-items: center;
  gap: 6px;
  height: 34px;
  min-height: 34px;
  padding: 4px 10px 4px calc(var(--wiki-tree-depth, 0) * var(--wiki-tree-depth-indent, 14px) + var(--wiki-list-inset-x));
  border-radius: var(--wiki-list-row-radius);
  margin: 0;

  &.active {
    .wiki-page-file-icon {
      color: var(--td-brand-color);
    }
  }
}

.wiki-page-item--tree .wiki-page-item-title {
  font-size: var(--app-text-base);
  font-weight: 400;
  line-height: 20px;
  color: var(--td-text-color-primary);
  transition: color var(--app-motion-fast) ease;
}
</style>
