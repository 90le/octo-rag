<template>
  <div class="profile-prompt">
    <t-button variant="outline" :disabled="disabled" @click="copyPrompt">{{ tr('copyRequest') }}</t-button>
    <small role="status">{{ tr(state) }}</small>
    <textarea v-if="state === 'manualRequest'" :aria-label="tr('copyRequest')" readonly
      :value="expertProfilePrompt" rows="6" @focus="selectPrompt" />
  </div>
</template>

<script setup lang="ts">
import { ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { copyToClipboard } from '@/utils/clipboard'
import { expertProfilePrompt } from './octoExpertPrompt'

defineProps<{ disabled: boolean }>()
const { t } = useI18n()
const tr = (key: string) => t('octoWorkspace.relay.' + key)
const state = ref('requestHint')
async function copyPrompt() {
  state.value = await copyToClipboard(expertProfilePrompt) ? 'copiedRequest' : 'manualRequest'
}
function selectPrompt(event: FocusEvent) {
  if (event.target instanceof HTMLTextAreaElement) event.target.select()
}
</script>

<style scoped>
.profile-prompt { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; margin-top: 8px; }
small { flex: 1 1 220px; color: var(--td-text-color-secondary); font-size: 13px; }
textarea { width: 100%; border: 1px solid var(--td-component-border); border-radius: var(--td-radius-default); background: var(--td-bg-color-container); color: inherit; font: inherit; resize: vertical; }
</style>
