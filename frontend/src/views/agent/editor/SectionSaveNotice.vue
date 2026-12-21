<template>
  <div class="section-save-notice" :class="`section-save-notice--${mode}`" role="note">
    <t-icon :name="!readOnly && mode === 'instant' ? 'check-circle' : 'info-circle'" size="14px" class="section-save-notice__icon" />
    <span>{{ message }}</span>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAgentEditorContext, type SectionSaveSemantics } from './agentEditorContext'

const props = defineProps<{
  mode: Exclude<SectionSaveSemantics, 'draft'>
}>()

const { t } = useI18n()
const { readOnly } = useAgentEditorContext()

const message = computed(() =>
  readOnly.value ? t('agentEditor.saveSemantics.readOnly')
    : props.mode === 'instant'
      ? t('agentEditor.saveSemantics.instant')
      : t('agentEditor.saveSemantics.mixed'),
)
</script>
