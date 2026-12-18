<template>
  <div class="collaboration-policy">
    <div class="team-modes" role="radiogroup" :aria-label="t('channelTeam.title')">
      <label v-for="option in modes" :key="option.mode" :class="{ selected: mode === option.mode }">
        <input v-model="mode" type="radio" :name="group" :value="option.mode" :disabled="disabled" />
        <span><strong>{{ option.label }}</strong><small>{{ option.description }}</small></span>
      </label>
    </div>

    <div class="team-limits">
      <div v-if="mode !== 'off' || !limitsValid">
        <strong>{{ t('channelTeam.concurrency') }}</strong>
        <t-select v-model="maxConcurrency" :disabled="disabled" :aria-label="t('channelTeam.concurrency')">
          <t-option v-for="n in concurrencyOptions" :key="n" :value="n" :label="String(n)" />
        </t-select>
      </div>
      <div>
        <strong>{{ t('channelTeam.timeout') }}</strong>
        <t-input-number v-model="timeoutSeconds" :min="minSubtaskSeconds" :max="secondsLimit" :step="1"
          :disabled="disabled" :input-props="{ 'aria-label': t('channelTeam.timeout') }" />
        <div class="duration-presets" role="group" :aria-label="t('channelTeam.timeout')">
          <button v-for="seconds in collaborationTimeoutPresets" :key="seconds" type="button"
            :aria-pressed="timeoutSeconds === seconds" :disabled="disabled || seconds > secondsLimit"
            @click="chooseTimeout(seconds)">{{ t('channelTeam.minutes', { count: seconds / 60 }) }}</button>
        </div>
        <small v-if="limitsValid && timeoutSeconds % 60 === 0 && !presetSelected">
          {{ t('channelTeam.minutes', { count: timeoutSeconds / 60 }) }}
        </small>
      </div>
      <small class="timeout-hint">{{ t('channelTeam.timeoutHint', { max: secondsLimit }) }}</small>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, useId } from 'vue'
import { useI18n } from 'vue-i18n'
import type { CollaborationMode } from '@/api/chat/collaboration'
import { collaborationTimeoutPresets, maxParallelSubtasks, maxSubtaskSeconds, minSubtaskSeconds, validCollaborationLimits } from './collaborationLimits'

const props = withDefaults(defineProps<{
  disabled?: boolean
  maxConcurrencyLimit?: number
  maxSecondsLimit?: number
}>(), {
  disabled: false,
  maxConcurrencyLimit: maxParallelSubtasks,
  maxSecondsLimit: maxSubtaskSeconds,
})
const mode = defineModel<CollaborationMode>('mode', { required: true })
const maxConcurrency = defineModel<number>('maxConcurrency', { required: true })
const timeoutSeconds = defineModel<number>('timeoutSeconds', { required: true })
const { t } = useI18n()
const group = useId()
const concurrencyOptions = computed(() =>
  Array.from({ length: maxParallelSubtasks }, (_, i) => i + 1).filter(n => n <= props.maxConcurrencyLimit))
const secondsLimit = computed(() => Math.min(props.maxSecondsLimit, maxSubtaskSeconds))
const presetSelected = computed(() => collaborationTimeoutPresets.some(seconds => seconds === timeoutSeconds.value))
function chooseTimeout(seconds: number) {
  if (!props.disabled && seconds <= secondsLimit.value && collaborationTimeoutPresets.some(preset => preset === seconds)) {
    timeoutSeconds.value = seconds
  }
}
const limitsValid = computed(() => validCollaborationLimits(
  maxConcurrency.value, timeoutSeconds.value, props.maxConcurrencyLimit, props.maxSecondsLimit,
))
const modes = computed(() => [
  { mode: 'auto', label: t('channelTeam.auto'), description: t('channelTeam.autoHint') },
  { mode: 'required', label: t('channelTeam.required'), description: t('channelTeam.requiredHint') },
  { mode: 'off', label: t('channelTeam.off'), description: t('channelTeam.offHint') },
])
</script>

<style scoped>
.collaboration-policy, .team-modes, .team-limits, .team-limits > div {
  display: grid;
  gap: 10px;
  min-width: 0;
}
.collaboration-policy { gap: 18px; overflow-wrap: anywhere; }
strong { font-weight: 500; }
small { display: block; font-size: 12px; line-height: 1.55; color: var(--td-text-color-secondary); }
.team-modes label {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 9px 12px;
  border: 1px solid var(--td-component-stroke);
  border-radius: var(--td-radius-medium);
  cursor: pointer;
}
.team-modes label.selected { border-color: var(--td-brand-color); background: var(--td-brand-color-light); }
.team-modes input { accent-color: var(--td-brand-color); }
.team-limits { grid-template-columns: repeat(auto-fit, minmax(min(100%, 180px), 1fr)); align-items: start; }
.team-limits :deep(.t-input-number) { width: 100%; }
.timeout-hint { grid-column: 1 / -1; }
.duration-presets { display: flex; flex-wrap: wrap; gap: 6px; }
.duration-presets button {
  border: 1px solid var(--td-component-stroke);
  border-radius: var(--td-radius-medium);
  background: transparent;
  color: var(--td-text-color-primary);
  font: inherit;
  font-size: 12px;
  cursor: pointer;
  padding: 4px 8px;
}
.duration-presets button[aria-pressed="true"] {
  background: var(--td-brand-color-light);
  border-color: var(--td-brand-color);
  color: var(--td-brand-color);
}
.duration-presets button:disabled { color: var(--td-text-color-disabled); cursor: not-allowed; }
</style>
