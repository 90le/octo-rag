<template>
  <section class="agent-roles" data-assistant-redact>
    <h3>{{ tr('roles') }}</h3>
    <p>{{ tr('roleHint') }}</p>
    <div v-for="key in agentRoles" :key="key" class="role-setting">
      <span>{{ tr(key) }}</span>
      <t-radio-group :aria-label="tr(key)" :value="roleState(modelValue[key])" :disabled="disabled"
        @change="change(key, $event)">
        <t-radio v-if="saved && saved[key] == null" value="existing">{{ tr('existing') }}</t-radio>
        <t-radio value="candidate">{{ tr('candidate') }}</t-radio>
        <t-radio value="blocked">{{ tr('blocked') }}</t-radio>
      </t-radio-group>
    </div>
    <label class="role-setting">
      <span>{{ tr('tag') }}</span>
      <t-input :value="modelValue.department_tag ?? ''" :maxlength="64" :disabled="disabled"
        :placeholder="tr('tagHint')" clearable @change="changeTag" />
    </label>
  </section>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import type { CustomAgentConfig } from '@/api/agent'
import { agentRoles, roleState, withRole, type AgentRole } from './agentRoles'

const props = defineProps<{ modelValue: CustomAgentConfig; saved?: CustomAgentConfig; disabled?: boolean }>()
const emit = defineEmits<{ 'update:modelValue': [value: CustomAgentConfig] }>()
const { t } = useI18n()
const tr = (key: string) => t('agentEditor.roles.' + key)
function changeTag(value: unknown) {
  if (!props.disabled && typeof value === 'string') emit('update:modelValue', { ...props.modelValue, department_tag: value })
}
function change(key: AgentRole, value: unknown) {
  if (!props.disabled) emit('update:modelValue', withRole(props.modelValue, props.saved, key, value))
}
</script>

<style scoped>
.agent-roles { padding: 16px 0; }
h3 { margin: 0; font-size: var(--app-text-lg); font-weight: 500; }
p { margin: 4px 0 12px; line-height: 1.5; color: var(--td-text-color-secondary); }
.role-setting { display: flex; align-items: center; justify-content: space-between; gap: 8px; flex-wrap: wrap; padding: 8px 0; }
.role-setting :deep(.t-radio-group) { display: flex; flex-wrap: wrap; gap: 8px; }
.role-setting :deep(.t-radio) { margin: 0; white-space: normal; height: auto; }
.role-setting :deep(.t-input__wrap) { max-width: 360px; }
@media (max-width: 720px) {
  .role-setting { flex-direction: column; align-items: stretch; }
}
</style>
