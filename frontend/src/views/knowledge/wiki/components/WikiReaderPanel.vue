<template>
  <div class="wiki-content">
    <div class="wiki-reader">
      <div class="wiki-reader-inner">
        <template v-if="selectedPage">
          <div v-if="navHistoryLength > 0 || navFromSystemView" class="wiki-nav-bar">
            <a href="#" class="wiki-nav-back" @click.prevent="emit('go-back')">
              <t-icon name="arrow-left" size="14px" />
              <span>{{ backLabel }}</span>
            </a>
          </div>

          <div class="wiki-reader-header">
            <div class="wiki-reader-title-row">
              <div class="wiki-reader-title-block">
                <h2 v-if="!editingPage" class="wiki-reader-title">
                  <span class="wiki-reader-title-text">{{ selectedPage.title }}</span>

                  <t-popup
                    v-if="pageIssues.length > 0"
                    :visible="showIssuesBox"
                    placement="bottom-left"
                    trigger="click"
                    :overlayInnerStyle="{ padding: 0, boxShadow: 'var(--td-shadow-3)', borderRadius: '8px', width: '560px', maxWidth: '90vw' }"
                    @update:visible="(val: boolean) => emit('update:showIssuesBox', val)"
                  >
                    <span
                      class="wiki-issue-trigger"
                      :title="$t('knowledgeEditor.wikiBrowser.issueTitle', { count: pageIssues.length })"
                    >
                      <t-icon name="error-circle-filled" style="color: var(--td-warning-color);" />
                    </span>

                    <template #content>
                      <div class="wiki-issue-popup-content">
                        <div class="wiki-issue-popup-header">
                          <div class="wiki-issue-popup-title">
                            <span>{{ $t('knowledgeEditor.wikiBrowser.issueFixSuggestions', { count: pageIssues.length }) }}</span>
                          </div>
                          <AssistantButton
                            v-if="canEdit"
                            :label="$t('knowledgeEditor.wikiBrowser.issueFixBtn')"
                            @click="emit('auto-fix')"
                          />
                        </div>
                        <div class="wiki-issue-popup-list">
                          <div v-for="issue in pageIssues" :key="issue.id" class="wiki-issue-popup-item">
                            <div class="wiki-issue-popup-main">
                              <div class="wiki-issue-popup-tags">
                                <t-tag v-if="issue.issue_type === 'mixed_entities'" theme="warning" variant="light" size="small">
                                  {{ $t('knowledgeEditor.wikiBrowser.issueMixed') }}
                                </t-tag>
                                <t-tag v-else-if="issue.issue_type === 'contradictory_facts'" theme="danger" variant="light" size="small">
                                  {{ $t('knowledgeEditor.wikiBrowser.issueConflict') }}
                                </t-tag>
                                <t-tag v-else-if="issue.issue_type === 'out_of_date'" theme="default" variant="light" size="small">
                                  {{ $t('knowledgeEditor.wikiBrowser.issueOutdated') }}
                                </t-tag>
                                <t-tag v-else theme="primary" variant="light" size="small">
                                  {{ $t('knowledgeEditor.wikiBrowser.issueAttention') }}
                                </t-tag>
                              </div>
                              <div class="wiki-issue-popup-desc">
                                {{ issue.description }}
                              </div>
                              <div class="wiki-issue-popup-meta">
                                <span class="wiki-issue-popup-reporter">
                                  {{ issue.reported_by === 'wiki-researcher-agent' ?
                                    $t('knowledgeEditor.wikiBrowser.issueAiLinter') :
                                    $t('knowledgeEditor.wikiBrowser.issueReportedBy', { reporter: issue.reported_by }) }}
                                </span>
                                <div v-if="canEdit" class="wiki-issue-popup-actions">
                                  <AssistantButton
                                    :label="$t('knowledgeEditor.wikiBrowser.issueFixSingle')"
                                    @click="emit('fix-issue', issue)"
                                  />
                                  <span
                                    class="wiki-issue-popup-action"
                                    style="color: var(--td-text-color-placeholder);"
                                    @click="emit('ignore-issue', issue.id)"
                                  >
                                    {{ $t('knowledgeEditor.wikiBrowser.issueIgnore') }}
                                  </span>
                                </div>
                              </div>
                            </div>
                          </div>
                        </div>
                      </div>
                    </template>
                  </t-popup>
                </h2>
                <t-input
                  v-else
                  v-model="editForm.title"
                  class="wiki-edit-field wiki-edit-field--title"
                  :placeholder="$t('knowledgeEditor.wikiBrowser.editTitlePlaceholder')"
                />
                <div class="wiki-reader-title-badges wiki-reader-title-badges--secondary">
                  <span v-if="editingPage" class="wiki-badge wiki-badge--editing">
                    {{ $t('knowledgeEditor.wikiBrowser.editingBadge') }}
                  </span>
                  <span class="wiki-badge wiki-badge--type">
                    <t-icon :name="getPageIcon(selectedPage)" />
                    {{ getTypeLabel(selectedPage.page_type) }}
                  </span>
                  <span class="wiki-badge wiki-badge--ver">
                    {{ $t('knowledgeEditor.wikiBrowser.version', { ver: selectedPage.version }) }}
                  </span>
                  <t-tooltip
                    v-if="editSourceVisible(selectedPage.last_edit_source)"
                    :content="editSourceLabel(selectedPage.last_edit_source)"
                  >
                    <span class="wiki-badge wiki-badge--source">
                      <t-icon :name="editSourceIcon(selectedPage.last_edit_source)" />
                      {{ editSourceLabel(selectedPage.last_edit_source) }}
                    </span>
                  </t-tooltip>
                  <span
                    v-for="alias in (selectedPage.aliases || [])"
                    :key="alias"
                    class="wiki-badge wiki-badge--alias"
                    :title="`${$t('knowledgeEditor.wikiBrowser.aliases')} ${alias}`"
                  >
                    <t-icon name="link" />
                    {{ alias }}
                  </span>
                </div>
                <p v-if="!editingPage && selectedPage.summary" class="wiki-reader-lead">{{ selectedPage.summary }}</p>
                <t-textarea
                  v-if="editingPage"
                  v-model="editForm.summary"
                  class="wiki-edit-field wiki-edit-field--summary"
                  :autosize="{ minRows: 2, maxRows: 4 }"
                  :placeholder="$t('knowledgeEditor.wikiBrowser.editSummaryPlaceholder')"
                />
              </div>
              <div class="wiki-reader-aside">
                <div
                  class="wiki-reader-actions"
                  role="toolbar"
                  :aria-label="$t('knowledgeEditor.wikiBrowser.pageActions')"
                >
                  <template v-if="editingPage">
                    <t-button theme="primary" size="small" :loading="savingPage" @click="emit('save-edit')">
                      {{ $t('common.save') }}
                    </t-button>
                    <t-button variant="text" size="small" :disabled="savingPage" @click="emit('cancel-edit')">
                      {{ $t('common.cancel') }}
                    </t-button>
                  </template>
                  <template v-else>
                    <AssistantActionsButton
                      icon-only
                      :label="$t('assistant.actions.readContent')"
                      :actions="readingAssistantActions"
                    />
                    <t-tooltip v-if="canEdit" :content="$t('knowledgeEditor.wikiBrowser.editBtn')" placement="top">
                      <button
                        type="button"
                        class="wiki-action-btn"
                        :aria-label="$t('knowledgeEditor.wikiBrowser.editBtn')"
                        @click="emit('start-edit')"
                      >
                        <t-icon name="edit" />
                      </button>
                    </t-tooltip>
                    <t-tooltip :content="$t('knowledgeEditor.wikiBrowser.historyBtn')" placement="top">
                      <button
                        type="button"
                        class="wiki-action-btn"
                        :aria-label="$t('knowledgeEditor.wikiBrowser.historyBtn')"
                        @click="emit('open-revisions')"
                      >
                        <t-icon name="history" />
                      </button>
                    </t-tooltip>
                    <t-tooltip :content="$t('knowledgeEditor.wikiBrowser.viewInGraph')" placement="top">
                      <button
                        type="button"
                        class="wiki-action-btn"
                        :aria-label="$t('knowledgeEditor.wikiBrowser.viewInGraph')"
                        @click="emit('view-graph', selectedPage.slug)"
                      >
                        <t-icon name="chart-bubble" />
                      </button>
                    </t-tooltip>
                    <t-popconfirm
                      v-if="canEdit"
                      theme="danger"
                      :content="$t('knowledgeEditor.wikiBrowser.deletePageConfirm', { title: selectedPage.title })"
                      @confirm="emit('confirm-delete')"
                    >
                      <t-tooltip :content="$t('knowledgeEditor.wikiBrowser.deletePageBtn')" placement="top">
                        <button
                          type="button"
                          class="wiki-action-btn wiki-action-btn--danger"
                          :aria-label="$t('knowledgeEditor.wikiBrowser.deletePageBtn')"
                        >
                          <t-icon name="delete" />
                        </button>
                      </t-tooltip>
                    </t-popconfirm>
                  </template>
                </div>
                <div v-if="!editingPage" class="wiki-reader-aside-meta">
                  <span class="wiki-reader-aside-meta-item">
                    <t-icon name="time" size="14px" />
                    {{ formatDate(selectedPage.updated_at) }}
                  </span>
                </div>
              </div>
            </div>
          </div>

          <div
            v-if="!editingPage"
            :ref="(el) => bindReaderBodyRef(el as HTMLElement | null)"
            class="wiki-reader-body"
            v-html="renderedContent"
            @click="emit('content-click', $event)"
          ></div>

          <div v-else class="wiki-page-editor">
            <t-textarea
              v-model="editForm.content"
              class="wiki-edit-field wiki-edit-field--content"
              :autosize="{ minRows: 16, maxRows: 40 }"
              :placeholder="$t('knowledgeEditor.wikiBrowser.editContentPlaceholder')"
            />
            <t-alert
              v-if="editConflictVersion !== null"
              theme="warning"
              class="wiki-page-editor-conflict"
              :message="$t('knowledgeEditor.wikiBrowser.editConflictHint', { ver: editConflictVersion })"
            >
              <template #operation>
                <span class="wiki-page-editor-conflict-actions">
                  <t-link theme="primary" hover="color" @click="emit('reload-conflict')">
                    {{ $t('knowledgeEditor.wikiBrowser.editConflictReload') }}
                  </t-link>
                  <t-link theme="warning" hover="color" @click="emit('overwrite-conflict')">
                    {{ $t('knowledgeEditor.wikiBrowser.editConflictOverwrite') }}
                  </t-link>
                </span>
              </template>
            </t-alert>
          </div>

          <footer
            v-if="!editingPage && (selectedPage.in_links?.length || parsedSourceRefs.length)"
            class="wiki-reader-footer"
          >
            <div v-if="selectedPage.in_links?.length" class="wiki-reader-footer-row">
              <span class="wiki-reader-footer-label">{{ $t('knowledgeEditor.wikiBrowser.linkedFrom') }}</span>
              <span class="wiki-reader-footer-value">
                <a
                  v-for="link in selectedPage.in_links"
                  :key="'in-' + link"
                  href="#"
                  class="wiki-content-link"
                  @click.prevent="emit('navigate-slug', link)"
                >
                  {{ slugDisplayName(link) }}
                </a>
              </span>
            </div>
            <div v-if="parsedSourceRefs.length" class="wiki-reader-footer-row">
              <span class="wiki-reader-footer-label">{{ $t('knowledgeEditor.wikiBrowser.sources') }}</span>
              <span class="wiki-reader-footer-value">
                <a
                  v-for="refItem in parsedSourceRefs"
                  :key="refItem.id"
                  href="#"
                  class="wiki-content-link"
                  @click.prevent="emit('open-source-doc', refItem.id)"
                >
                  {{ refItem.title }}
                </a>
              </span>
            </div>
          </footer>
        </template>

        <template v-else-if="activeSystemView === 'index'">
          <div class="wiki-reader-header">
            <h2 class="wiki-reader-title">{{ $t('knowledgeEditor.wikiBrowser.indexTitle') }}</h2>
            <div class="wiki-reader-meta">
              <t-tag size="small" theme="default" variant="light-outline">
                {{ $t('knowledgeEditor.wikiBrowser.indexOverviewTag') }}
              </t-tag>
            </div>
          </div>
          <div v-if="indexLoading && !indexMarkdown" class="wiki-reader-empty">
            <p class="wiki-empty-title">{{ $t('knowledgeEditor.wikiBrowser.loading') }}</p>
          </div>
          <template v-else-if="indexMarkdown">
            <div
              :ref="(el) => bindIndexBodyRef(el as HTMLElement | null)"
              class="wiki-reader-body wiki-index-body"
              v-html="renderedIndexMarkdown"
              @click="emit('content-click', $event)"
            ></div>
            <div
              v-if="indexHasMore"
              :ref="(el) => bindIndexSentinelRef(el as HTMLElement | null)"
              class="wiki-index-sentinel"
            >
              <span v-if="indexLoading" class="wiki-index-loading">
                {{ $t('knowledgeEditor.wikiBrowser.loading') }}
              </span>
            </div>
          </template>
          <div v-else-if="!indexLoading" class="wiki-reader-empty">
            <p class="wiki-empty-title">{{ $t('knowledgeEditor.wikiBrowser.indexEmpty') }}</p>
          </div>
        </template>

        <div v-else class="wiki-reader-empty">
          <div class="wiki-empty-icon">
            <t-icon name="browse" size="48px" />
          </div>
          <p v-if="hasContentPages" class="wiki-empty-title">
            {{ $t('knowledgeEditor.wikiBrowser.selectPageHint') }}
          </p>
          <template v-else>
            <p class="wiki-empty-title">{{ $t('knowledgeEditor.wikiBrowser.emptyTitle') }}</p>
            <p class="wiki-empty-desc">{{ $t('knowledgeEditor.wikiBrowser.emptyDesc') }}</p>
          </template>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import AssistantButton from '@/components/assistant/AssistantButton.vue'
import AssistantActionsButton from '@/components/assistant/AssistantActionsButton.vue'
import type { WikiPage, WikiPageIssue } from '@/api/wiki'

defineProps<{
  selectedPage: WikiPage | null
  canEdit?: boolean
  navHistoryLength: number
  navFromSystemView: '' | 'index'
  backLabel: string
  pageIssues: WikiPageIssue[]
  showIssuesBox: boolean
  editingPage: boolean
  savingPage: boolean
  editForm: { title: string; summary: string; content: string }
  editConflictVersion: number | null
  renderedContent: string
  parsedSourceRefs: Array<{ id: string; title: string }>
  readingAssistantActions: Array<{ key: string; label: string; query: string }>
  activeSystemView: '' | 'index'
  indexLoading: boolean
  indexMarkdown: string
  renderedIndexMarkdown: string
  indexHasMore: boolean
  hasContentPages: boolean
  getPageIcon: (page: WikiPage) => string
  getTypeLabel: (type: string) => string
  editSourceVisible: (source?: string) => boolean
  editSourceLabel: (source?: string) => string
  editSourceIcon: (source?: string) => string
  formatDate: (dateStr: string) => string
  slugDisplayName: (slug: string) => string
  bindReaderBodyRef: (el: HTMLElement | null) => void
  bindIndexBodyRef: (el: HTMLElement | null) => void
  bindIndexSentinelRef: (el: HTMLElement | null) => void
}>()

const emit = defineEmits<{
  (e: 'update:showIssuesBox', value: boolean): void
  (e: 'go-back'): void
  (e: 'auto-fix'): void
  (e: 'fix-issue', issue: WikiPageIssue): void
  (e: 'ignore-issue', issueId: string): void
  (e: 'save-edit'): void
  (e: 'cancel-edit'): void
  (e: 'start-edit'): void
  (e: 'open-revisions'): void
  (e: 'view-graph', slug: string): void
  (e: 'confirm-delete'): void
  (e: 'content-click', event: MouseEvent): void
  (e: 'reload-conflict'): void
  (e: 'overwrite-conflict'): void
  (e: 'navigate-slug', slug: string): void
  (e: 'open-source-doc', id: string): void
}>()
</script>

<style scoped lang="less">
.wiki-content {
  flex: 1;
  display: flex;
  flex-direction: column;
  min-width: 0;
  overflow: hidden;
}

.wiki-reader {
  flex: 1;
  overflow-y: auto;
  padding: 0 24px 16px;
}

.wiki-reader-inner {
  width: 100%;
}

.wiki-reader-header {
  margin-bottom: 24px;
}

.wiki-reader-lead {
  margin: 10px 0 0;
  font-size: var(--app-text-lg);
  line-height: 1.65;
  color: var(--td-text-color-secondary);
}

.wiki-reader-title-block {
  flex: 1;
  min-width: 0;
}

.wiki-reader-aside {
  flex-shrink: 0;
  display: flex;
  flex-direction: column;
  align-items: flex-end;
  gap: 8px;
}

.wiki-reader-aside-meta {
  display: flex;
  flex-direction: column;
  align-items: flex-end;
  gap: 4px;
  max-width: 220px;
}

.wiki-reader-aside-meta-item {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  font-size: var(--app-text-sm);
  line-height: 1.4;
  color: var(--td-text-color-placeholder);
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
}

.wiki-badge {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 8px;
  border-radius: var(--app-radius-xs);
  font-size: var(--app-text-sm);
  line-height: 1.4;
  color: var(--td-text-color-secondary);
  background: var(--td-bg-color-secondarycontainer);

  .t-icon {
    font-size: var(--app-text-md);
    flex-shrink: 0;
  }
}

.wiki-badge--ver {
  font-family: var(--td-font-family-mono);
  font-variant-numeric: tabular-nums;
}

.wiki-badge--editing {
  color: var(--td-warning-color);
  background: var(--td-warning-color-1);
}

.wiki-badge--source {
  cursor: default;
}

.wiki-badge--alias {
  max-width: 240px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.wiki-nav-bar {
  margin-bottom: 8px;
}

.wiki-nav-back {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  font-size: var(--app-text-md);
  color: var(--td-text-color-secondary);
  text-decoration: none;
  padding: 4px 8px;
  margin-left: -8px;
  border-radius: var(--app-radius-xs);
  transition: all var(--app-motion-fast);

  &:hover {
    color: var(--td-brand-color);
    background: var(--td-bg-color-container-hover);
  }
}

.wiki-reader-title-row {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 20px;
}

.wiki-reader-title {
  margin: 0;
  font-size: 26px;
  font-weight: 600;
  line-height: 1.3;
  color: var(--td-text-color-primary);
  min-width: 0;
  display: flex;
  align-items: center;
  gap: 8px;
}

.wiki-reader-title-text {
  min-width: 0;
}

.wiki-reader-title-badges {
  display: inline-flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
}

.wiki-reader-title-badges--secondary {
  margin-top: 8px;
}

.wiki-edit-field {
  width: 100%;

  :deep(.t-input),
  :deep(.t-textarea) {
    border-radius: var(--app-radius-md);
    background: var(--td-bg-color-container);
    transition: border-color var(--app-motion-fast) ease, box-shadow var(--app-motion-fast) ease;
  }

  :deep(.t-input:focus-within),
  :deep(.t-textarea:focus-within) {
    border-color: var(--td-brand-color);
    box-shadow: 0 0 0 2px color-mix(in srgb, var(--td-brand-color) 10%, transparent);
  }
}

.wiki-edit-field--title {
  width: 100%;

  :deep(.t-input__inner) {
    font-size: 22px;
    font-weight: 600;
    line-height: 1.35;
    padding: 10px 12px;
    height: auto;
    min-height: 44px;
  }
}

.wiki-edit-field--summary {
  margin: 10px 0 0;

  :deep(.t-textarea__inner) {
    font-size: var(--app-text-base);
    line-height: 1.6;
    padding: 10px 12px;
    resize: vertical;
  }
}

.wiki-edit-field--content {
  :deep(.t-textarea__inner) {
    font-family: var(--td-font-family-mono);
    font-size: var(--app-text-base);
    line-height: 1.7;
    padding: 12px 14px;
    resize: vertical;
  }
}

.wiki-reader-actions {
  display: flex;
  align-items: center;
  gap: 2px;
  flex-shrink: 0;
}

.wiki-action-btn {
  width: 32px;
  height: 32px;
  padding: 0;
  border: 0;
  border-radius: var(--app-radius-sm);
  background: transparent;
  color: var(--td-text-color-placeholder);
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
  cursor: pointer;
  transition: color var(--app-motion-fast) ease;

  .t-icon {
    font-size: var(--app-text-xl);
  }

  &:hover {
    color: var(--td-text-color-primary);
  }

  &.wiki-action-btn--danger:hover {
    color: var(--td-error-color);
  }
}

.wiki-page-editor {
  display: flex;
  flex-direction: column;
  gap: 12px;
  margin-top: 16px;
}

.wiki-page-editor-conflict {
  margin-bottom: 0;
}

.wiki-page-editor-conflict-actions {
  display: inline-flex;
  align-items: center;
  gap: 12px;
}

.wiki-reader-footer {
  margin-top: 32px;
  padding-top: 18px;
  border-top: 1px solid var(--td-component-stroke);
  display: flex;
  flex-direction: column;
  gap: 10px;
}

.wiki-reader-footer-row {
  display: flex;
  align-items: baseline;
  gap: 16px;
  font-size: var(--app-text-md);
  line-height: 1.65;
}

.wiki-reader-footer-label {
  flex: 0 0 64px;
  font-size: var(--app-text-sm);
  color: var(--td-text-color-placeholder);
}

.wiki-reader-footer-value {
  min-width: 0;
  flex: 1;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px 20px;
}

.wiki-reader-footer .wiki-content-link {
  color: var(--td-brand-color);
  text-decoration: none;
  border-bottom: 1px dashed var(--td-brand-color);
  cursor: pointer;
  font-weight: 500;

  &:hover {
    border-bottom-style: solid;
    text-decoration: none !important;
  }
}

.wiki-index-sentinel {
  display: flex;
  align-items: center;
  justify-content: center;
  min-height: 32px;
  padding: 16px 0 24px;
  color: var(--td-text-color-placeholder);
  font-size: var(--app-text-md);
}

.wiki-index-loading {
  opacity: 0.7;
}

.wiki-issue-trigger {
  margin-left: 8px;
  cursor: pointer;
  display: flex;
  align-items: center;
  justify-content: center;
  font-size: var(--app-text-3xl);
  transition: opacity var(--app-motion-base) ease;

  &:hover {
    opacity: 0.8;
  }
}

.wiki-issue-popup-content {
  display: flex;
  flex-direction: column;
  background: var(--td-bg-color-container);
  border-radius: var(--app-radius-md);
  overflow: hidden;
}

.wiki-issue-popup-header {
  display: flex;
  justify-content: space-between;
  align-items: center;
  padding: 12px 16px;
  background: var(--td-bg-color-secondarycontainer);
  border-bottom: 1px solid var(--td-component-stroke);
}

.wiki-issue-popup-title {
  display: flex;
  align-items: center;
  font-weight: 500;
  font-size: var(--app-text-base);
  color: var(--td-text-color-primary);
}
</style>
