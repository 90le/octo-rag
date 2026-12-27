<template>
  <div class="faq-filter-bar">
    <t-input
      :model-value="entrySearchKeyword"
      :placeholder="$t('knowledgeEditor.faq.searchPlaceholder')"
      clearable
      class="faq-search-input"
      @update:model-value="(val: string) => emit('update:entrySearchKeyword', String(val ?? '').trim())"
      @clear="emit('load-entries')"
      @enter="emit('load-entries')"
    >
      <template #prefix-icon>
        <t-icon name="search" size="16px" />
      </template>
    </t-input>
    <div class="faq-filter-bar__filters">
      <KnowledgeTagFilter
        :search="tagSearchQuery"
        :cleared="tagFilterCleared"
        :tags="tagList"
        :selected-ids="selectedTagIds"
        :total="tagTotal"
        :loading="tagLoading"
        :loading-more="tagLoadingMore"
        :has-more="tagHasMore"
        :can-manage="canEdit"
        variant="faq"
        @update:search="(val: string) => emit('update:tagSearchQuery', val)"
        @update:cleared="(val: boolean) => emit('update:tagFilterCleared', val)"
        @change="(ids: string[]) => emit('tag-filter-change', ids)"
        @load-more="emit('load-tags')"
        @manage="emit('open-tag-manage')"
      />
    </div>
    <div class="faq-filter-bar__trailing">
      <div class="faq-view-toggle" role="group" :aria-label="$t('knowledgeBase.viewModeToggle')">
        <t-tooltip :content="$t('knowledgeBase.viewModeGrid')" placement="top">
          <button
            type="button"
            :class="{ active: viewMode === 'grid' }"
            :aria-label="$t('knowledgeBase.viewModeGrid')"
            :aria-pressed="viewMode === 'grid'"
            @click="emit('update:viewMode', 'grid')"
          >
            <t-icon name="view-module" size="16px" />
          </button>
        </t-tooltip>
        <t-tooltip :content="$t('knowledgeBase.viewModeList')" placement="top">
          <button
            type="button"
            :class="{ active: viewMode === 'list' }"
            :aria-label="$t('knowledgeBase.viewModeList')"
            :aria-pressed="viewMode === 'list'"
            @click="emit('update:viewMode', 'list')"
          >
            <t-icon name="view-list" size="16px" />
          </button>
        </t-tooltip>
      </div>
      <t-tooltip
        v-if="canSelectEntries"
        :content="$t(batchMode ? 'common.cancel' : 'menu.batchManage')"
        placement="top"
      >
        <t-button
          variant="text"
          theme="default"
          class="content-bar-icon-btn faq-batch-toggle"
          size="small"
          :class="{ active: batchMode }"
          :aria-pressed="batchMode"
          :disabled="batchActionLoading"
          @click="emit('toggle-batch-mode')"
        >
          <template #icon><t-icon :name="batchMode ? 'close' : 'check-rectangle'" size="16px" /></template>
          {{ $t(batchMode ? 'common.cancel' : 'menu.batchManage') }}
        </t-button>
      </t-tooltip>
      <template v-if="faqCreateOptions.length">
        <t-tooltip :content="$t('knowledgeEditor.faq.createGroup')" placement="top">
          <t-dropdown
            :options="faqCreateOptions"
            trigger="click"
            placement="bottom-right"
            @click="(data: any) => emit('faq-action', data)"
          >
            <t-button variant="text" theme="default" class="content-bar-icon-btn" size="small">
              <template #icon><t-icon name="add" size="16px" /></template>
            </t-button>
          </t-dropdown>
        </t-tooltip>
      </template>
      <t-dropdown
        :options="faqExportOptions"
        trigger="click"
        placement="bottom-right"
        @click="(data: any) => emit('faq-action', data)"
      >
        <t-tooltip :content="$t('knowledgeEditor.faqExport.exportButton')" placement="top">
          <t-button
            variant="text"
            theme="default"
            class="content-bar-icon-btn"
            size="small"
            :loading="exportLoading"
          >
            <template #icon><t-icon name="download" size="16px" /></template>
          </t-button>
        </t-tooltip>
      </t-dropdown>
      <t-tooltip :content="$t('knowledgeEditor.faq.searchTest')" placement="top">
        <t-button
          variant="text"
          theme="default"
          class="content-bar-icon-btn"
          size="small"
          @click="emit('faq-action', { value: 'search' })"
        >
          <template #icon><t-icon name="search" size="16px" /></template>
        </t-button>
      </t-tooltip>
    </div>
  </div>

  <div
    :ref="(el) => bindScrollContainer(el as HTMLElement | null)"
    class="faq-scroll-container"
    :class="{ 'has-batch-bar': (batchMode || selectedRowKeys.length > 0) && canSelectEntries }"
    @scroll="emit('scroll')"
  >
    <div
      v-if="loading && entries.length === 0"
      class="faq-skeleton-grid"
      :class="{ 'faq-skeleton-list': viewMode === 'list' }"
    >
      <div v-for="n in 6" :key="'faq-skel-' + n" class="faq-card faq-card-skeleton">
        <div class="faq-card-header">
          <t-skeleton animation="gradient" :row-col="[{ width: '80%', height: '16px' }]" />
        </div>
        <div class="faq-card-body">
          <t-skeleton
            animation="gradient"
            :row-col="[{ width: '100%', height: '13px' }, { width: '90%', height: '13px' }, { width: '60%', height: '13px' }]"
          />
        </div>
        <div class="faq-skel-footer">
          <t-skeleton
            animation="gradient"
            :row-col="[[{ width: '50px', height: '18px', type: 'rect' }, { width: '60px', height: '18px', type: 'rect' }]]"
          />
        </div>
      </div>
    </div>

    <template v-else-if="entries.length > 0">
      <div
        v-if="viewMode === 'grid'"
        :ref="(el) => bindCardListRef(el as HTMLElement | null)"
        class="faq-card-list"
      >
        <div
          v-for="entry in entries"
          :key="entry.id"
          class="faq-card"
          :class="{ selected: selectedRowKeys.includes(entry.id), 'is-selectable': canSelectEntries }"
          @click="emit('card-select', entry.id, !selectedRowKeys.includes(entry.id))"
        >
          <div class="faq-card-header">
            <div class="faq-header-top">
              <div v-if="canSelectEntries && batchMode" class="faq-card-check" @click.stop>
                <t-checkbox
                  :checked="selectedRowKeys.includes(entry.id)"
                  :disabled="batchActionLoading"
                  :aria-label="entry.standard_question"
                  @change="(checked: boolean) => emit('card-select', entry.id, checked)"
                />
              </div>
              <div class="faq-question" :title="entry.standard_question">
                {{ entry.standard_question }}
              </div>
              <div class="faq-card-actions">
                <t-popup
                  v-if="canManage"
                  v-model="entry.showMore"
                  overlayClassName="card-more-popup"
                  trigger="click"
                  destroy-on-close
                  placement="bottom-right"
                  @visible-change="(visible: boolean) => (entry.showMore = visible)"
                >
                  <div class="card-more-btn" @click.stop>
                    <img class="more-icon" src="@/assets/img/more.png" alt="" />
                  </div>
                  <template #content>
                    <div class="popup-menu" @click.stop>
                      <div class="popup-menu-item" @click.stop="emit('menu-edit', entry)">
                        <t-icon class="menu-icon" name="edit" />
                        <span>{{ $t('common.edit') }}</span>
                      </div>
                      <div class="popup-menu-item delete" @click.stop="emit('menu-delete', entry)">
                        <t-icon class="menu-icon" name="delete" />
                        <span>{{ $t('common.delete') }}</span>
                      </div>
                    </div>
                  </template>
                </t-popup>
              </div>
            </div>
          </div>

          <div class="faq-card-body">
            <div v-if="entry.similar_questions?.length" class="faq-section similar">
              <div
                class="faq-section-label clickable"
                @click.stop="entry.similarCollapsed = !entry.similarCollapsed"
              >
                <span>{{ $t('knowledgeEditor.faq.similarQuestions') }}</span>
                <span class="section-count">({{ entry.similar_questions.length }})</span>
                <t-icon
                  :name="entry.similarCollapsed ? 'chevron-right' : 'chevron-down'"
                  class="collapse-icon"
                />
              </div>
              <Transition name="slide-down">
                <div v-if="!entry.similarCollapsed" class="faq-tags">
                  <FAQTagTooltip
                    v-for="question in entry.similar_questions"
                    :key="question"
                    :content="question"
                    type="similar"
                    placement="top"
                  >
                    <t-tag size="small" variant="light-outline" class="question-tag">
                      {{ question }}
                    </t-tag>
                  </FAQTagTooltip>
                </div>
              </Transition>
            </div>

            <div v-if="entry.negative_questions?.length" class="faq-section negative">
              <div
                class="faq-section-label clickable"
                @click.stop="entry.negativeCollapsed = !entry.negativeCollapsed"
              >
                <span>{{ $t('knowledgeEditor.faq.negativeQuestions') }}</span>
                <span class="section-count">({{ entry.negative_questions.length }})</span>
                <t-icon
                  :name="entry.negativeCollapsed ? 'chevron-right' : 'chevron-down'"
                  class="collapse-icon"
                />
              </div>
              <Transition name="slide-down">
                <div v-if="!entry.negativeCollapsed" class="faq-tags">
                  <FAQTagTooltip
                    v-for="question in entry.negative_questions"
                    :key="question"
                    :content="question"
                    type="negative"
                    placement="top"
                  >
                    <t-tag size="small" theme="warning" variant="light-outline" class="question-tag">
                      {{ question }}
                    </t-tag>
                  </FAQTagTooltip>
                </div>
              </Transition>
            </div>

            <div class="faq-section answers">
              <div
                class="faq-section-label clickable"
                @click.stop="entry.answersCollapsed = !entry.answersCollapsed"
              >
                <span>{{ $t('knowledgeEditor.faq.answers') }}</span>
                <span v-if="entry.answers?.length" class="section-count">({{ entry.answers.length }})</span>
                <t-icon
                  :name="entry.answersCollapsed ? 'chevron-right' : 'chevron-down'"
                  class="collapse-icon"
                />
              </div>
              <Transition name="slide-down">
                <div v-if="!entry.answersCollapsed" class="faq-tags">
                  <FAQTagTooltip
                    v-for="answer in entry.answers"
                    :key="answer"
                    :content="answer"
                    type="answer"
                    placement="top"
                  >
                    <t-tag size="small" theme="success" variant="light-outline" class="question-tag">
                      {{ answer }}
                    </t-tag>
                  </FAQTagTooltip>
                </div>
              </Transition>
            </div>
          </div>

          <div class="faq-card-footer">
            <div class="faq-card-tag" @click.stop>
              <template v-if="canEdit && tagList.length">
                <t-dropdown
                  :options="tagDropdownOptions"
                  trigger="click"
                  @click="(data: any) => emit('entry-tag-change', entry.id, data.value as string)"
                >
                  <t-tag size="small" variant="light-outline" class="faq-tag-chip">
                    <span class="tag-text">{{ getTagName(entry.tag_id) || $t('knowledgeBase.untagged') }}</span>
                  </t-tag>
                </t-dropdown>
              </template>
              <template v-else>
                <t-tag size="small" variant="light-outline" class="faq-tag-chip">
                  <span class="tag-text">{{ getTagName(entry.tag_id) || $t('knowledgeBase.untagged') }}</span>
                </t-tag>
              </template>
            </div>
            <div class="faq-card-status" @click.stop>
              <t-tooltip
                :content="entry.is_enabled ? $t('knowledgeEditor.faq.statusEnabled') : $t('knowledgeEditor.faq.statusDisabled')"
                placement="top"
              >
                <div class="status-item-compact">
                  <t-switch
                    :key="`${entry.id}-${entry.is_enabled}`"
                    size="small"
                    :value="entry.is_enabled"
                    :loading="!!entryStatusLoading[entry.id]"
                    :disabled="!!entryStatusLoading[entry.id] || !canEdit"
                    @click.stop
                    @change="(value: boolean) => emit('entry-status-change', entry, value)"
                  />
                </div>
              </t-tooltip>
            </div>
          </div>
        </div>
      </div>

      <div v-else class="faq-entry-list">
        <div
          v-for="entry in entries"
          :key="entry.id"
          class="faq-list-row"
          :class="{ selected: selectedRowKeys.includes(entry.id), 'is-selectable': canSelectEntries }"
          @click="emit('card-select', entry.id, !selectedRowKeys.includes(entry.id))"
        >
          <div v-if="canSelectEntries" class="faq-list-check" @click.stop>
            <t-checkbox
              :checked="selectedRowKeys.includes(entry.id)"
              :disabled="batchActionLoading"
              :aria-label="entry.standard_question"
              @change="(checked: boolean) => emit('card-select', entry.id, checked)"
            />
          </div>
          <div class="faq-list-main">
            <button
              type="button"
              class="faq-list-question"
              :aria-expanded="!!entry.expanded"
              :aria-controls="`faq-list-details-${entry.id}`"
              @click.stop="entry.expanded = !entry.expanded"
            >
              <span>{{ entry.standard_question }}</span>
              <t-icon :name="entry.expanded ? 'chevron-up' : 'chevron-down'" size="14px" />
            </button>
            <div class="faq-list-tag" @click.stop>
              <t-dropdown
                v-if="canEdit && tagList.length"
                :options="tagDropdownOptions"
                trigger="click"
                @click="(data: any) => emit('entry-tag-change', entry.id, data.value as string)"
              >
                <t-tag
                  size="small"
                  variant="light"
                  :title="getTagName(entry.tag_id) || $t('knowledgeBase.untagged')"
                >
                  <span class="faq-list-tag-text">{{ getTagName(entry.tag_id) || $t('knowledgeBase.untagged') }}</span>
                </t-tag>
              </t-dropdown>
              <t-tag
                v-else
                size="small"
                variant="light"
                :title="getTagName(entry.tag_id) || $t('knowledgeBase.untagged')"
              >
                <span class="faq-list-tag-text">{{ getTagName(entry.tag_id) || $t('knowledgeBase.untagged') }}</span>
              </t-tag>
            </div>
          </div>
          <div class="faq-list-meta">
            <div class="faq-list-counts">
              <span>{{ entry.similar_questions?.length || 0 }} {{ $t('knowledgeEditor.faq.similarQuestions') }}</span>
              <span>{{ entry.negative_questions?.length || 0 }} {{ $t('knowledgeEditor.faq.negativeQuestions') }}</span>
              <span>{{ entry.answers?.length || 0 }} {{ $t('knowledgeEditor.faq.answers') }}</span>
            </div>
            <div class="faq-list-updated">
              {{ $t('knowledgeBase.columnUpdatedAt') }} <time :datetime="entry.updated_at">{{ formatEntryDate(entry.updated_at) }}</time>
            </div>
          </div>
          <div class="faq-list-actions" @click.stop>
            <t-tooltip
              :content="entry.is_enabled ? $t('knowledgeEditor.faq.statusEnabled') : $t('knowledgeEditor.faq.statusDisabled')"
              placement="top"
            >
              <t-switch
                size="small"
                :value="entry.is_enabled"
                :loading="!!entryStatusLoading[entry.id]"
                :disabled="!!entryStatusLoading[entry.id] || !canEdit"
                :aria-label="entry.is_enabled ? $t('knowledgeEditor.faq.statusEnabled') : $t('knowledgeEditor.faq.statusDisabled')"
                @change="(value: boolean) => emit('entry-status-change', entry, value)"
              />
            </t-tooltip>
            <t-popup
              v-if="canManage"
              v-model="entry.showMore"
              overlayClassName="card-more-popup"
              trigger="click"
              destroy-on-close
              placement="bottom-right"
            >
              <button type="button" class="card-more-btn faq-list-more" :aria-label="$t('knowledgeBase.columnActions')">
                <t-icon name="more" size="16px" />
              </button>
              <template #content>
                <div class="popup-menu" @click.stop>
                  <div class="popup-menu-item" @click.stop="emit('menu-edit', entry)">
                    <t-icon class="menu-icon" name="edit" />
                    <span>{{ $t('common.edit') }}</span>
                  </div>
                  <div class="popup-menu-item delete" @click.stop="emit('menu-delete', entry)">
                    <t-icon class="menu-icon" name="delete" />
                    <span>{{ $t('common.delete') }}</span>
                  </div>
                </div>
              </template>
            </t-popup>
          </div>
          <div v-if="entry.expanded" :id="`faq-list-details-${entry.id}`" class="faq-list-details" @click.stop>
            <div
              v-for="section in [
                { key: 'similarQuestions', values: entry.similar_questions },
                { key: 'negativeQuestions', values: entry.negative_questions },
                { key: 'answers', values: entry.answers },
              ].filter(section => section.values?.length)"
              :key="section.key"
              class="faq-list-detail-section"
            >
              <div class="faq-list-detail-label">{{ $t(`knowledgeEditor.faq.${section.key}`) }}</div>
              <ul>
                <li v-for="(value, index) in section.values" :key="index">{{ value }}</li>
              </ul>
            </div>
          </div>
        </div>
      </div>
    </template>

    <template v-else-if="!loading">
      <div class="faq-empty-state">
        <div class="empty-content">
          <t-icon name="file-add" size="48px" class="empty-icon" />
          <div class="empty-text">{{ $t('knowledgeEditor.faq.emptyTitle') }}</div>
          <div class="empty-desc">{{ $t('knowledgeEditor.faq.emptyDesc') }}</div>
        </div>
      </div>
    </template>

    <div v-if="loadingMore" class="faq-load-more">
      <t-loading size="small" :text="$t('common.loading')" />
    </div>
    <div v-if="hasMore === false && entries.length > 0" class="faq-no-more">
      {{ $t('common.noMoreData') }}
    </div>
  </div>
</template>

<script setup lang="ts">
import KnowledgeTagFilter from '../KnowledgeTagFilter.vue'
import FAQTagTooltip from '@/components/FAQTagTooltip.vue'
import type { FAQEntry, FAQViewMode } from './types'

defineProps<{
  entrySearchKeyword: string
  tagSearchQuery: string
  tagFilterCleared: boolean
  tagList: any[]
  selectedTagIds: string[]
  tagTotal: number
  tagLoading: boolean
  tagLoadingMore: boolean
  tagHasMore: boolean
  canEdit: boolean
  canManage: boolean
  canSelectEntries: boolean
  viewMode: FAQViewMode
  batchMode: boolean
  batchActionLoading: boolean
  faqCreateOptions: any[]
  faqExportOptions: any[]
  exportLoading: boolean
  loading: boolean
  loadingMore: boolean
  hasMore: boolean
  entries: FAQEntry[]
  selectedRowKeys: number[]
  entryStatusLoading: Record<number, boolean>
  tagDropdownOptions: Array<{ content: string; value: string }>
  getTagName: (tagId?: number) => string
  formatEntryDate: (value?: string) => string
  bindScrollContainer: (el: HTMLElement | null) => void
  bindCardListRef: (el: HTMLElement | null) => void
}>()

const emit = defineEmits<{
  (e: 'update:entrySearchKeyword', value: string): void
  (e: 'update:tagSearchQuery', value: string): void
  (e: 'update:tagFilterCleared', value: boolean): void
  (e: 'update:viewMode', value: FAQViewMode): void
  (e: 'load-entries'): void
  (e: 'tag-filter-change', ids: string[]): void
  (e: 'load-tags'): void
  (e: 'open-tag-manage'): void
  (e: 'toggle-batch-mode'): void
  (e: 'faq-action', data: { value: string }): void
  (e: 'scroll'): void
  (e: 'card-select', entryId: number, checked: boolean): void
  (e: 'menu-edit', entry: FAQEntry): void
  (e: 'menu-delete', entry: FAQEntry): void
  (e: 'entry-tag-change', entryId: number, value?: string): void
  (e: 'entry-status-change', entry: FAQEntry, value: boolean): void
}>()
</script>

<style scoped lang="less">
.faq-filter-bar {
  padding: 0 0 12px 0;
  flex-shrink: 0;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 8px 12px;

  .faq-search-input {
    flex: 1 1 220px;
    min-width: 0;
    width: auto;
  }

  &__filters {
    flex: 0 0 auto;
    display: flex;
    align-items: center;
    gap: 12px;
    min-width: 0;

    :deep(.t-popup__reference) {
      display: block;
    }
  }

  &__trailing {
    flex: 0 0 auto;
    display: flex;
    align-items: center;
    gap: 4px;
    margin-left: auto;

    :deep(.content-bar-icon-btn) {
      color: var(--td-text-color-secondary);
      background: transparent;
      border: none;

      &:hover {
        color: var(--td-brand-color);
        background: var(--td-bg-color-secondarycontainer);
      }
    }
  }

  @media (max-width: 767px) {
    .faq-search-input {
      flex: 1 1 100%;
    }

    &__filters {
      flex: 1 1 auto;
      min-width: 0;
    }

    &__trailing {
      flex: 0 0 auto;
      margin-left: auto;
    }
  }

  :deep(.t-input) {
    font-size: var(--app-text-md);
    background-color: var(--td-bg-color-secondarycontainer);
    border-color: transparent;
    border-radius: var(--app-radius-sm);
    box-shadow: none !important;

    &:hover,
    &:focus,
    &.t-is-focused {
      border-color: var(--td-brand-color);
      background-color: var(--td-bg-color-container);
      box-shadow: none !important;
    }
  }

  :deep(.t-input__prefix-icon) {
    margin-right: 0;
  }
}

.faq-view-toggle {
  display: inline-flex;
  align-items: center;
  padding: 2px;
  margin-right: 4px;
  border-radius: var(--app-radius-sm);
  background: var(--td-bg-color-secondarycontainer);

  button {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    width: 28px;
    height: 26px;
    padding: 0;
    border: 0;
    border-radius: var(--app-radius-xs);
    background: transparent;
    color: var(--td-text-color-placeholder);
    cursor: pointer;

    &:hover {
      color: var(--td-brand-color);
    }

    &.active {
      background: var(--td-bg-color-container);
      color: var(--td-brand-color);
      box-shadow: 0 1px 3px rgba(0, 0, 0, 0.08);
    }

    &:focus-visible {
      outline: 2px solid var(--td-brand-color);
      outline-offset: 2px;
    }
  }
}

.faq-batch-toggle {
  gap: 4px;
  padding: 0 8px;

  &.active {
    color: var(--td-brand-color);
    background: var(--td-bg-color-secondarycontainer);
  }
}

.faq-card-check {
  flex-shrink: 0;
}

.faq-entry-list {
  overflow: hidden;
  border: 1px solid var(--td-component-stroke);
  border-radius: var(--app-radius-lg);
  background: var(--td-bg-color-container);
}

.faq-list-row {
  position: relative;
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 16px;
  padding: 18px 20px;
  border-bottom: 1px solid var(--td-component-stroke);
  transition: background-color var(--app-motion-fast) ease;

  &:last-child {
    border-bottom: 0;
  }

  &.is-selectable {
    cursor: pointer;
  }

  &:hover {
    background: var(--td-bg-color-container-hover);
  }

  &.selected {
    background: var(--app-selection-bg);

    &::before {
      content: '';
      position: absolute;
      inset: 12px auto 12px 0;
      width: 3px;
      border-radius: var(--app-radius-xs);
      background: var(--td-brand-color);
    }
  }
}

.faq-list-check {
  display: flex;
  flex: 0 0 20px;
  align-items: center;

  :deep(.t-checkbox__label) {
    padding: 0;
  }
}

.faq-list-main {
  flex: 1 1 240px;
  min-width: 0;
}

.faq-list-question {
  display: flex;
  align-items: center;
  gap: 8px;
  max-width: 100%;
  padding: 0;
  border: 0;
  background: transparent;
  color: var(--td-text-color-primary);
  font: inherit;
  font-size: var(--app-text-lg);
  font-weight: 600;
  line-height: 1.5;
  text-align: left;
  cursor: pointer;

  span {
    overflow-wrap: anywhere;
  }

  :deep(.t-icon) {
    flex-shrink: 0;
    color: var(--td-text-color-placeholder);
  }

  &:hover {
    color: var(--td-brand-color);
  }

  &:focus-visible {
    outline: 2px solid var(--td-brand-color);
    outline-offset: 3px;
  }
}

.faq-list-tag {
  width: fit-content;
  max-width: 100%;
  margin-top: 8px;

  :deep(.t-popup__reference) {
    display: block;
    max-width: 100%;
  }

  :deep(.t-tag) {
    max-width: min(240px, 100%);
    color: var(--td-brand-color);
    background: var(--td-brand-color-light);
  }

  :deep(.t-tag > span) {
    min-width: 0;
    max-width: 100%;
  }

  .faq-list-tag-text {
    display: block;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }
}

.faq-list-meta {
  flex: 0 1 auto;
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-md);
  line-height: 1.6;
  text-align: right;
}

.faq-list-counts {
  display: flex;
  flex-wrap: wrap;
  justify-content: flex-end;
  gap: 4px 12px;
}

.faq-list-updated {
  margin-top: 4px;
  color: var(--td-text-color-placeholder);
  font-size: var(--app-text-sm);
}

.faq-list-actions {
  display: flex;
  flex: 0 0 auto;
  align-items: center;
  gap: 16px;
  margin-left: 8px;
}

.faq-list-more {
  padding: 0;
  border: 0;
  background: transparent;
  color: var(--td-text-color-secondary);
}

.faq-list-details {
  flex: 1 1 100%;
  min-width: 0;
  padding-top: 16px;
  border-top: 1px solid var(--td-component-stroke);
  cursor: default;

  .is-selectable & {
    margin-left: 36px;
  }
}

.faq-list-detail-section {
  & + & {
    margin-top: 16px;
  }

  ul {
    margin: 6px 0 0;
    padding-left: 20px;
    color: var(--td-text-color-secondary);
    font-size: var(--app-text-md);
    line-height: 1.7;
    white-space: pre-wrap;
    overflow-wrap: anywhere;
  }
}

.faq-list-detail-label {
  color: var(--td-text-color-primary);
  font-size: var(--app-text-sm);
  font-weight: 600;
}

@media (max-width: 767px) {
  .faq-list-row {
    gap: 12px;
    padding: 16px 12px;
  }

  .faq-list-main {
    flex-basis: 0;
  }

  .faq-list-actions {
    gap: 8px;
    margin-left: 0;
  }

  .faq-list-meta {
    flex-basis: 100%;
    order: 1;
    text-align: left;
  }

  .faq-list-counts {
    justify-content: flex-start;
  }

  .faq-list-details {
    order: 2;
  }

  .faq-list-row.is-selectable {
    .faq-list-meta,
    .faq-list-details {
      margin-left: 32px;
    }
  }
}

.faq-scroll-container {
  flex: 1;
  overflow-y: auto;
  overflow-x: hidden;
  padding-right: 4px;

  &.has-batch-bar {
    padding-bottom: 76px;

    @media (max-width: 760px) {
      padding-bottom: 164px;
    }
  }
}

@keyframes contentFadeIn {
  from {
    opacity: 0;
    transform: translateY(6px);
  }

  to {
    opacity: 1;
    transform: translateY(0);
  }
}

.faq-skeleton-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(280px, 1fr));
  gap: 12px;
  width: 100%;
  animation: contentFadeIn 0.32s ease-out;

  &.faq-skeleton-list {
    grid-template-columns: 1fr;

    .faq-card-skeleton {
      display: grid;
      grid-template-columns: minmax(0, 1fr) 120px;
      align-items: center;
      gap: 12px 24px;
      padding: 20px;

      .faq-card-header {
        grid-column: 1 / -1;
        padding: 0;
        border: 0;
      }

      .faq-skel-footer {
        padding: 0;
        border: 0;
      }
    }
  }
}

.faq-card-skeleton {
  cursor: default;
  height: auto;

  .faq-card-header {
    padding-bottom: 10px;
    border-bottom: 1px solid var(--td-component-stroke);
  }

  .faq-card-body {
    padding: 8px 0;
  }

  .faq-skel-footer {
    padding-top: 8px;
    border-top: 1px solid var(--td-component-stroke);
  }
}

.faq-card-list {
  position: relative;
  width: 100%;
  animation: contentFadeIn 0.32s ease-out;
  min-width: 0;
}

.faq-card {
  border: 1px solid var(--td-component-stroke);
  border-radius: var(--app-radius-lg);
  background: var(--td-bg-color-container);
  padding: 10px;
  box-shadow: 0 1px 3px rgba(0, 0, 0, 0.05);
  display: flex;
  flex-direction: column;
  gap: 6px;
  min-width: 0;
  max-width: 100%;
  overflow: hidden;
  cursor: default;
  transition: border-color var(--app-motion-base) ease, box-shadow var(--app-motion-base) ease, background-color var(--app-motion-base) ease;
  box-sizing: border-box;
  height: fit-content;

  &.is-selectable {
    cursor: pointer;

    &:hover {
      border-color: var(--app-selection-border);
    }
  }

  &.selected {
    border-color: var(--app-selection-border);
    background: var(--td-bg-color-container);
    box-shadow: none;
  }
}

.faq-card-header {
  display: flex;
  flex-direction: column;
  gap: 8px;
  padding-bottom: 10px;
  border-bottom: 1px solid var(--td-component-stroke);
  position: relative;
}

.faq-header-top {
  display: flex;
  align-items: flex-start;
  gap: 10px;
}

.faq-card-actions {
  display: flex;
  align-items: center;
  gap: 6px;
  margin-left: auto;
  flex-shrink: 0;
}

.faq-card-footer {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 6px;
  padding: 8px 12px;
  margin: 0 -10px -10px;
  background: rgba(48, 50, 54, 0.02);
  border-top: 1px solid var(--td-component-stroke);
  flex-wrap: nowrap;
}

.faq-card-status {
  display: flex;
  align-items: center;
  gap: 5px;
  flex-shrink: 0;
  margin-left: auto;
}

.status-item-compact {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 2px 4px;
  border-radius: var(--app-radius-xs);
  background: transparent;
  border: none;
  cursor: pointer;
  transition: all var(--app-motion-base) ease;

  &:hover {
    background: var(--td-bg-color-container-hover);
  }

  :deep(.t-switch) {
    flex-shrink: 0;
  }
}

.faq-card-tag {
  display: flex;
  align-items: center;
  justify-content: flex-start;
  flex: 1;
  min-width: 0;

  :deep(.t-tag) {
    display: inline-flex;
    align-items: center;
    cursor: pointer;
    max-width: 120px;
    height: 20px;
    border-radius: var(--app-radius-xs);
    border-color: var(--td-component-stroke);
    color: var(--td-text-color-disabled);
    padding: 0 6px;
    background: var(--td-bg-color-container-hover);
    font-size: var(--app-text-xs);
    font-weight: 400;
    font-family: var(--app-font-family);
    transition: all var(--app-motion-base) ease;

    &:hover {
      border-color: var(--td-brand-color);
      color: var(--td-brand-color-active);
      background: var(--td-success-color-light);
    }
  }
}

.faq-tag-chip {
  display: inline-flex;
  align-items: center;
  cursor: pointer;

  .tag-text {
    max-width: 100px;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    font-size: var(--app-text-xs);
    font-weight: 400;
    color: var(--td-text-color-disabled);
  }
}

.card-more-btn {
  display: flex;
  width: 28px;
  height: 28px;
  justify-content: center;
  align-items: center;
  border-radius: var(--app-radius-sm);
  cursor: pointer;
  flex-shrink: 0;
  opacity: 0.6;

  &:hover {
    background: var(--td-bg-color-secondarycontainer);
    opacity: 1;
  }

  .more-icon {
    width: 16px;
    height: 16px;
  }
}

.faq-question {
  flex: 1;
  color: var(--td-text-color-primary);
  font-family: var(--app-font-family);
  font-size: var(--app-text-lg);
  font-weight: 600;
  line-height: 1.5;
  word-break: break-word;
  min-width: 0;
  overflow: hidden;
  display: -webkit-box;
  -webkit-line-clamp: 2;
  line-clamp: 2;
  -webkit-box-orient: vertical;
}

.faq-card-body {
  display: flex;
  flex-direction: column;
  gap: 6px;
  flex: 1;
  min-width: 0;
  overflow: hidden;
  contain: layout;
}

.faq-section {
  display: flex;
  flex-direction: column;
  gap: 6px;
  min-width: 0;
  overflow: hidden;

  .faq-section-label {
    color: var(--td-text-color-secondary);
    font-family: var(--app-font-family);
    font-size: var(--app-text-xs);
    font-weight: 600;
    text-transform: uppercase;
    letter-spacing: 0.5px;
    display: flex;
    align-items: center;
    gap: 5px;
    margin-bottom: 1px;

    &::before {
      content: '';
      width: 3px;
      height: 10px;
      background: var(--td-brand-color);
      border-radius: 2px;
      flex-shrink: 0;
    }

    &.clickable {
      cursor: pointer;
      user-select: none;
      padding: 2px 0;
      border-radius: var(--app-radius-xs);

      &:hover {
        color: var(--td-text-color-primary);
        background: var(--td-bg-color-container);
        padding-left: 4px;
        padding-right: 4px;
        margin-left: -4px;
        margin-right: -4px;
      }
    }

    .collapse-icon {
      font-size: var(--app-text-md);
      color: var(--td-text-color-placeholder);
      flex-shrink: 0;
      margin-left: auto;
    }

    .section-count {
      color: var(--td-text-color-placeholder);
      font-weight: 400;
      margin-left: 4px;
    }
  }

  &.answers .faq-section-label::before,
  &.similar .faq-section-label::before {
    background: var(--td-brand-color);
  }

  &.negative .faq-section-label::before {
    background: var(--td-warning-color);
  }
}

.faq-tags {
  display: flex;
  flex-wrap: wrap;
  gap: 5px;
  min-height: 18px;
  min-width: 0;
  width: 100%;
  overflow: hidden;
  contain: layout style paint;

  >* {
    max-width: 100%;
    min-width: 0;
    flex: 0 1 auto;
  }

  >*:first-child:last-child {
    max-width: 100%;
  }
}

.question-tag {
  font-size: var(--app-text-xs);
  padding: 3px 8px;
  max-width: 100%;
  min-width: 0;
  border-radius: 5px;
  font-family: var(--app-font-family);
  flex: 0 1 auto;

  :deep(.t-tag) {
    max-width: 100% !important;
    min-width: 0 !important;
    width: auto !important;
    display: inline-flex !important;
    align-items: center;
    vertical-align: middle;
    overflow: hidden !important;
    box-sizing: border-box;
    background: var(--td-bg-color-container);
    border-color: var(--td-component-stroke);
    color: var(--td-text-color-primary);
  }

  :deep(.t-tag span),
  :deep(.t-tag > span) {
    display: block !important;
    overflow: hidden !important;
    text-overflow: ellipsis !important;
    white-space: nowrap !important;
    max-width: 100% !important;
    width: auto !important;
    line-height: 1.4;
    min-width: 0 !important;
  }
}

.faq-tags :deep(.t-tag) {
  max-width: 100%;
  min-width: 0;
  flex-shrink: 1;
}

.faq-tags :deep(.faq-tag-wrapper) {
  max-width: 100%;
  min-width: 0;
  flex-shrink: 1;
}

.faq-load-more,
.faq-no-more {
  display: flex;
  justify-content: center;
  align-items: center;
  padding: 24px 16px;
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-md);
  font-family: var(--app-font-family);
}

.faq-no-more {
  color: var(--td-text-color-placeholder);
  font-style: italic;
}

.faq-empty-state {
  display: flex;
  justify-content: center;
  align-items: center;
  min-height: 400px;
  padding: 60px 20px;

  .empty-content {
    display: flex;
    flex-direction: column;
    align-items: center;
    gap: 16px;
    text-align: center;
    max-width: 400px;
  }

  .empty-icon {
    color: var(--td-text-color-disabled);
    opacity: 0.6;
  }

  .empty-text {
    color: var(--td-text-color-primary);
    font-family: var(--app-font-family);
    font-size: var(--app-text-2xl);
    font-weight: 600;
    line-height: 28px;
  }

  .empty-desc {
    color: var(--td-text-color-secondary);
    font-family: var(--app-font-family);
    font-size: var(--app-text-base);
    font-weight: 400;
    line-height: 22px;
  }
}
</style>
