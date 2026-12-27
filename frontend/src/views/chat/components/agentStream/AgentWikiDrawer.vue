<template>
  <!-- Mount on demand: a hidden TDesign drawer steals focus when each response mounts. -->
  <t-drawer
    v-if="visible"
    :visible="visible"
    :header="page?.title || ''"
    size="480px"
    :footer="false"
    placement="right"
    attach="body"
    :show-overlay="true"
    :close-btn="true"
    :close-on-overlay-click="true"
    class="wiki-graph-drawer"
    @update:visible="emit('update:visible', $event)"
  >
    <template v-if="page">
      <div class="wiki-reader-meta wiki-drawer-meta-bar">
        <div class="wiki-drawer-meta-tags">
          <t-tag size="small" :theme="typeTheme" variant="light-outline">
            {{ typeLabel }}
          </t-tag>
          <span class="wiki-reader-meta-text">
            {{ $t('knowledgeEditor.wikiBrowser.version', { ver: page.version || 1 }) }}
          </span>
        </div>
        <t-link
          theme="primary"
          hover="color"
          :href="graphHref"
          target="_blank"
          rel="noopener noreferrer"
        >
          <template #prefixIcon><t-icon name="chart-bubble" /></template>
          {{ $t('knowledgeEditor.wikiBrowser.viewInGraph') }}
        </t-link>
      </div>
      <div
        ref="drawerBodyRef"
        class="wiki-reader-body"
        v-html="contentHtml"
        @click="emit('body-click', $event)"
      ></div>
    </template>
  </t-drawer>
</template>

<script setup lang="ts">
import { ref, watch } from 'vue';
import type { WikiPage } from '@/api/wiki';

defineProps<{
  visible: boolean;
  page: WikiPage | null;
  typeTheme: string;
  typeLabel: string;
  graphHref: string;
  contentHtml: string;
}>();

const emit = defineEmits<{
  (event: 'update:visible', value: boolean): void;
  (event: 'body-click', mouseEvent: MouseEvent): void;
  (event: 'body-ref', el: HTMLElement | null): void;
}>();

const drawerBodyRef = ref<HTMLElement | null>(null);
watch(drawerBodyRef, (el) => {
  emit('body-ref', el);
}, { immediate: true });
</script>

<style lang="less" scoped>
.wiki-drawer-meta-bar {
  margin-bottom: 16px;
  display: flex;
  justify-content: space-between;
  align-items: center;
}

.wiki-drawer-meta-tags {
  display: flex;
  align-items: center;
  gap: 12px;
}
</style>
