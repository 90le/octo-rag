<template>
  <div class="memo-markdown-block" v-memo="[html]" v-stable-html="html"></div>
</template>

<script setup lang="ts">
import { vStableHtml } from '@/directives/stableHtml';

defineProps<{
  html: string;
}>();
</script>
