<template>
  <div class="markdown-block-list">
    <MemoMarkdownBlock
      v-for="block in blocks"
      :key="block.id"
      :html="block.html"
    />
    <div v-if="tailHtml" class="markdown-tail-block" v-stable-html="tailHtml"></div>
  </div>
</template>

<script setup lang="ts">
import { vStableHtml } from '@/directives/stableHtml';
import MemoMarkdownBlock from './MemoMarkdownBlock.vue';

export interface MemoizedMarkdownBlockItem {
  id: string;
  html: string;
}

defineProps<{
  blocks: MemoizedMarkdownBlockItem[];
  tailHtml: string;
}>();
</script>
