<template>
  <div class="faq-header">
    <div class="faq-header-title">
      <div class="faq-title-row">
        <h2 class="faq-breadcrumb">
          <button type="button" class="breadcrumb-link" @click="emit('navigate-kb-list')">
            {{ $t('menu.knowledgeBase') }}
          </button>
          <t-icon name="chevron-right" class="breadcrumb-separator" />
          <KBSwitcherDropdown
            v-if="knowledgeList.length"
            :kb-list="knowledgeList"
            :current-kb-id="kbId"
            @select="(id) => emit('select-kb', id)"
          >
            <button type="button" class="breadcrumb-link dropdown" :disabled="!kbId">
              <template v-if="!kbInfo">
                <t-skeleton animation="gradient" :row-col="[{ width: '120px', height: '20px' }]" />
              </template>
              <template v-else>
                <span>{{ kbInfo.name }}</span>
                <t-icon name="chevron-down" />
              </template>
            </button>
          </KBSwitcherDropdown>
          <button
            v-else
            type="button"
            class="breadcrumb-link"
            :disabled="!kbId"
            @click="emit('navigate-current-kb')"
          >
            <template v-if="!kbInfo">
              <t-skeleton animation="gradient" :row-col="[{ width: '120px', height: '20px' }]" />
            </template>
            <template v-else>
              {{ kbInfo.name }}
            </template>
          </button>
          <t-icon name="chevron-right" class="breadcrumb-separator" />
          <span class="breadcrumb-current">{{ $t('knowledgeEditor.faq.title') }}</span>
        </h2>
        <div class="kb-title-actions">
          <OctoKBUses v-if="canViewUses" :kb-id="kbId" />
          <t-button v-if="canViewUses" variant="text" size="small" @click="emit('open-contacts')">联系人</t-button>
          <KBInfoPopover v-if="kbInfo && !isLiteMode" :kb-info="kbInfo" />
          <t-tooltip v-if="canManage" :content="$t('knowledgeBase.settings')" placement="top">
            <button type="button" class="kb-settings-button" @click="emit('open-settings')">
              <t-icon name="setting" size="16px" />
            </button>
          </t-tooltip>
          <div
            v-if="showImportResultBadge"
            class="faq-import-host"
            :class="{ 'is-expanded': importResultExpanded }"
          >
            <button
              type="button"
              class="faq-import-trigger"
              :aria-label="$t('faqManager.import.recentResult')"
              @click.stop="emit('toggle-import-result')"
            >
              <t-icon
                v-if="importResultBadge"
                :name="importResultBadge.icon"
                :style="{ color: importResultBadge.color }"
                size="16px"
              />
            </button>
            <div class="faq-import-panel">
              <div class="faq-import-strip faq-import-strip--result faq-import-strip--panel">
                <span class="faq-import-strip__text">{{ importResultSummary }}</span>
                <t-tag
                  size="small"
                  variant="light"
                  :theme="importResult!.import_mode === 'append' ? 'primary' : 'warning'"
                >
                  {{ importResult!.import_mode === 'append' ? $t('faqManager.import.appendMode') : $t('faqManager.import.replaceMode') }}
                </t-tag>
                <t-button
                  v-if="importResult!.failed_entries_url && importResult!.failed_count > 0"
                  variant="text"
                  theme="danger"
                  size="small"
                  class="faq-import-strip__link"
                  @click="emit('download-failed')"
                >
                  {{ $t('faqManager.import.downloadReasons') }}
                </t-button>
                <span class="faq-import-strip__time">{{ formatImportTime(importResult!.imported_at) }}</span>
                <button
                  type="button"
                  class="faq-import-strip__close"
                  :aria-label="$t('common.close')"
                  @click="emit('close-import-result')"
                >
                  <t-icon name="close" size="14px" />
                </button>
              </div>
            </div>
          </div>
          <div
            v-else-if="isImportInProgress && importTaskStatus"
            class="faq-import-strip faq-import-strip--in-title"
            :class="`faq-import-strip--${importTaskStatus.status}`"
          >
            <t-icon
              :name="importProgressIcon"
              size="16px"
              class="faq-import-strip__icon"
              :class="{ 'is-spinning': importTaskStatus.status === 'running' }"
            />
            <span class="faq-import-strip__text">{{ importProgressText }}</span>
            <div class="faq-import-strip__bar">
              <div class="faq-import-strip__bar-fill" :style="{ width: `${importTaskStatus.progress}%` }" />
            </div>
            <span class="faq-import-strip__count">{{ importTaskStatus.processed }}/{{ importTaskStatus.total }}</span>
          </div>
        </div>
      </div>
      <p class="faq-subtitle">{{ $t('knowledgeEditor.faq.subtitle') }}</p>
    </div>
  </div>
</template>

<script setup lang="ts">
import OctoKBUses from '@/views/integrations/OctoKBUses.vue'
import KBInfoPopover from '@/components/KBInfoPopover.vue'
import KBSwitcherDropdown from '@/components/KBSwitcherDropdown.vue'
import type { FAQImportResultView, FAQImportTaskStatus } from './types'

defineProps<{
  kbId: string
  kbInfo: any
  knowledgeList: Array<{ id: string; name: string; type?: string }>
  canViewUses: boolean
  isLiteMode: boolean
  canManage: boolean
  showImportResultBadge: boolean
  importResultExpanded: boolean
  importResultBadge: { icon: string; color: string } | null
  importResultSummary: string
  importResult: FAQImportResultView | null
  isImportInProgress: boolean
  importTaskStatus: FAQImportTaskStatus | null
  importProgressIcon: string
  importProgressText: string
  formatImportTime: (timeStr?: string) => string
}>()

const emit = defineEmits<{
  (e: 'navigate-kb-list'): void
  (e: 'navigate-current-kb'): void
  (e: 'select-kb', id: string): void
  (e: 'open-contacts'): void
  (e: 'open-settings'): void
  (e: 'toggle-import-result'): void
  (e: 'download-failed'): void
  (e: 'close-import-result'): void
}>()
</script>

<style scoped lang="less">
.faq-header {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 12px;
  flex-shrink: 0;

  .faq-header-title {
    display: flex;
    flex-direction: column;
    gap: 4px;
  }

  .faq-title-row {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
    width: 100%;

    .faq-import-strip--in-title {
      margin-bottom: 0;
      flex: 0 1 auto;
      min-width: 0;
      max-width: min(420px, 40vw);

      .faq-import-strip__text {
        max-width: 220px;
      }
    }
  }

  .kb-title-actions {
    display: inline-flex;
    align-items: center;
    gap: 6px;
    flex-shrink: 0;
  }

  .faq-breadcrumb {
    display: flex;
    align-items: center;
    gap: 6px;
    margin: 0;
    font-size: var(--app-text-3xl);
    font-weight: 600;
    color: var(--td-text-color-primary);
  }

  .breadcrumb-link {
    border: none;
    background: transparent;
    padding: 4px 8px;
    margin: -4px -8px;
    font: inherit;
    color: var(--td-text-color-secondary);
    cursor: pointer;
    display: inline-flex;
    align-items: center;
    gap: 4px;
    border-radius: var(--app-radius-sm);
    transition: all var(--app-motion-instant) ease;

    &:hover:not(:disabled) {
      color: var(--td-success-color);
      background: var(--td-bg-color-container);
    }

    &:disabled {
      cursor: not-allowed;
      color: var(--td-text-color-placeholder);
    }

    &.dropdown {
      padding-right: 6px;

      :deep(.t-icon) {
        font-size: var(--app-text-base);
        transition: transform var(--app-motion-instant) ease;
      }

      &:hover:not(:disabled) {
        :deep(.t-icon) {
          transform: translateY(1px);
        }
      }
    }
  }

  .breadcrumb-separator {
    font-size: var(--app-text-base);
    color: var(--td-text-color-placeholder);
  }

  .breadcrumb-current {
    color: var(--td-text-color-primary);
    font-weight: 600;
  }

  h2 {
    margin: 0;
    color: var(--td-text-color-primary);
    font-family: var(--app-font-family);
    font-size: var(--app-text-4xl);
    font-weight: 600;
    line-height: 32px;
  }

  .faq-subtitle {
    margin: 0;
    color: var(--td-text-color-placeholder);
    font-family: var(--app-font-family);
    font-size: var(--app-text-base);
    font-weight: 400;
    line-height: 20px;
  }
}

.faq-import-host {
  position: relative;
  flex-shrink: 0;

  .faq-import-trigger {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    border: none;
    background: transparent;
    padding: 2px;
    margin: 0;
    color: var(--td-success-color);
    cursor: pointer;
    line-height: 1;
    transition: opacity var(--app-motion-fast) ease;

    &:hover {
      opacity: 0.75;
    }
  }

  .faq-import-panel {
    position: absolute;
    top: calc(100% + 8px);
    left: 0;
    z-index: 200;
    opacity: 0;
    visibility: hidden;
    pointer-events: none;
    transform: translateY(-4px);
    transition: opacity var(--app-motion-fast) ease, transform var(--app-motion-fast) ease, visibility var(--app-motion-fast) ease;
  }

  &:hover .faq-import-panel,
  &.is-expanded .faq-import-panel,
  &:focus-within .faq-import-panel {
    opacity: 1;
    visibility: visible;
    pointer-events: auto;
    transform: translateY(0);
  }

  .faq-import-strip--panel {
    margin-bottom: 0;
    padding: 8px 10px;
    font-size: var(--app-text-sm);
    white-space: nowrap;
    box-shadow: 0 4px 16px rgba(0, 0, 0, 0.1);

    .faq-import-strip__text {
      max-width: 360px;
    }
  }
}

.faq-import-strip {
  display: inline-flex;
  align-items: center;
  width: fit-content;
  gap: 8px;
  max-width: 100%;
  margin-bottom: 10px;
  padding: 4px 8px 4px 10px;
  border-radius: var(--app-radius-sm);
  font-size: var(--app-text-sm);
  line-height: 1.4;
  color: var(--td-text-color-secondary);
  background: var(--td-bg-color-secondarycontainer);
  border: 1px solid var(--td-component-stroke);

  &__icon {
    flex-shrink: 0;
    color: var(--td-text-color-placeholder);

    &.is-spinning {
      animation: wk-spin 1s linear infinite;
    }
  }

  &__text {
    flex: 0 1 auto;
    min-width: 0;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
    max-width: 520px;
  }

  &__bar {
    flex-shrink: 0;
    width: 72px;
    height: 4px;
    border-radius: 2px;
    background: rgba(0, 0, 0, 0.08);
    overflow: hidden;
  }

  &__bar-fill {
    height: 100%;
    border-radius: 2px;
    background: var(--td-brand-color);
    transition: width var(--app-motion-slow) ease;
  }

  &__count {
    flex-shrink: 0;
    font-size: var(--app-text-sm);
    font-variant-numeric: tabular-nums;
    color: var(--td-text-color-placeholder);
  }

  &__time {
    flex-shrink: 0;
    font-size: var(--app-text-sm);
    color: var(--td-text-color-placeholder);
    white-space: nowrap;
  }

  &__link {
    flex-shrink: 0;
    padding: 0 4px;
    height: auto;
    font-size: var(--app-text-sm);
  }

  &__close {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    flex-shrink: 0;
    width: 20px;
    height: 20px;
    margin: 0;
    padding: 0;
    border: none;
    border-radius: var(--app-radius-xs);
    background: transparent;
    color: var(--td-text-color-placeholder);
    cursor: pointer;
    transition: background var(--app-motion-fast) ease, color var(--app-motion-fast) ease;

    &:hover {
      background: rgba(0, 0, 0, 0.06);
      color: var(--td-text-color-secondary);
    }
  }

  &--result {
    .faq-import-strip__icon {
      color: var(--td-success-color);
    }
  }

  &--running {
    .faq-import-strip__icon {
      color: var(--td-brand-color);
    }
  }

  &--success {
    .faq-import-strip__icon {
      color: var(--td-success-color);
    }

    .faq-import-strip__bar-fill {
      background: var(--td-success-color);
    }
  }

  &--failed {
    border-color: rgba(227, 77, 89, 0.3);
    background: rgba(227, 77, 89, 0.06);

    .faq-import-strip__icon {
      color: var(--td-error-color);
    }

    .faq-import-strip__text {
      color: var(--td-error-color);
    }

    .faq-import-strip__bar-fill {
      background: var(--td-error-color);
    }
  }
}

.kb-settings-button {
  width: 30px;
  height: 30px;
  border: none;
  border-radius: 50%;
  background: var(--td-bg-color-secondarycontainer);
  display: inline-flex;
  align-items: center;
  justify-content: center;
  color: var(--td-text-color-secondary);
  cursor: pointer;
  transition: all var(--app-motion-base) ease;
  padding: 0;

  &:hover:not(:disabled) {
    background: var(--td-success-color-light);
    color: var(--td-brand-color);
  }

  &:disabled {
    cursor: not-allowed;
    opacity: 0.4;
  }

  :deep(.t-icon) {
    font-size: var(--app-text-2xl);
  }
}
</style>
