<script setup lang="ts">
import { useI18n } from 'vue-i18n';
import type { FolderEntry } from '../folderTree';

defineProps<{
  folders?: FolderEntry[];
  loadedCount: number;
  /** The full filtered result count may span several pages. */
  totalCount?: number;
}>();
const emit = defineEmits<{ (e: 'open-folder', path: string): void }>();
const { t } = useI18n();
</script>

<template>
  <section v-if="folders?.length" class="doc-section">
    <h3 class="doc-section-header">
      <span>{{ t('knowledgeBase.folderTree.folderSection') }}</span>
      <span class="doc-section-count">{{ folders.length }}</span>
    </h3>
    <nav class="doc-folder-strip" :aria-label="t('knowledgeBase.folderTree.folderSection')">
      <button
        v-for="folder in folders"
        :key="`folder:${folder.path}`"
        type="button"
        class="doc-folder-tile"
        :data-folder-path="folder.path"
        :title="folder.path"
        @click="emit('open-folder', folder.path)"
      >
        <t-icon name="folder" class="doc-folder-tile__icon" size="20px" />
        <span class="doc-folder-tile__name">{{ folder.name }}</span>
        <span class="doc-folder-tile__count"
          :title="t('knowledgeBase.folderTree.countHint', { direct: folder.document_count, total: folder.total_count })">
          {{ t('knowledgeBase.folderTree.folderCardCount', { count: folder.total_count }) }}
        </span>
      </button>
    </nav>
  </section>

  <section v-if="loadedCount" class="doc-section">
    <h3 v-if="folders?.length" class="doc-section-header">
      <span>{{ t('knowledgeBase.folderTree.documentSection') }}</span>
      <span class="doc-section-count">{{ Math.max(totalCount ?? 0, loadedCount) }}</span>
    </h3>
    <slot />
  </section>
</template>

<style scoped lang="less">
.doc-section + .doc-section {
  margin-top: 16px;
}

.doc-section-header {
  display: flex;
  align-items: center;
  gap: 6px;
  margin: 0 0 8px;
  padding: 0 2px;
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-sm);
  font-weight: 500;
  line-height: 20px;
}

.doc-section-count {
  color: var(--td-text-color-placeholder);
  font-variant-numeric: tabular-nums;
}

.doc-folder-strip {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(min(260px, 100%), 1fr));
  gap: 10px;
}

.doc-folder-tile {
  display: flex;
  align-items: center;
  gap: 10px;
  min-width: 0;
  min-height: 48px;
  padding: 10px 12px;
  border: 1px solid transparent;
  border-radius: var(--app-radius-md);
  background: var(--td-bg-color-secondarycontainer);
  color: inherit;
  font: inherit;
  text-align: left;
  cursor: pointer;
  transition: background-color var(--app-motion-base) ease;

  &:hover {
    background: color-mix(in srgb, var(--td-text-color-primary) 12%, var(--td-bg-color-secondarycontainer));
  }

  &:hover .doc-folder-tile__icon {
    color: var(--td-text-color-primary);
  }

  &:focus-visible {
    outline: 2px solid var(--app-focus-border);
    outline-offset: 2px;
  }
}

.doc-folder-tile__icon {
  flex-shrink: 0;
  color: var(--td-text-color-secondary);
  transition: color var(--app-motion-base) ease;
}

.doc-folder-tile__name {
  min-width: 0;
  flex: 1;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  color: var(--td-text-color-primary);
  font-size: var(--app-text-md);
  font-weight: 500;
  line-height: 22px;
}

.doc-folder-tile__count {
  flex-shrink: 0;
  color: var(--td-text-color-placeholder);
  font-size: var(--app-text-xs);
  line-height: 16px;
  font-variant-numeric: tabular-nums;
}
</style>
