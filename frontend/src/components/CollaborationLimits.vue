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
        <t-input-number v-model="timeoutSeconds" :min="0" :max="secondsLimit" :step="1"
          :disabled="disabled" :input-props="{ 'aria-label': t('channelTeam.timeout') }" />
        <div class="duration-presets" role="group" :aria-label="t('channelTeam.timeout')">
          <button v-for="seconds in collaborationTimeoutPresets" :key="seconds" type="button"
            :aria-pressed="timeoutSeconds === seconds" :disabled="disabled || seconds > secondsLimit"
            @click="chooseTimeout(seconds)">{{ presetLabel(seconds) }}</button>
        </div>
        <small v-if="limitsValid && timeoutSeconds > 0 && timeoutSeconds % 60 === 0 && !presetSelected">
          {{ t('channelTeam.minutes', { count: timeoutSeconds / 60 }) }}
        </small>
      </div>
      <small class="timeout-hint">{{ t('channelTeam.timeoutHint', { max: secondsLimit }) }}</small>
    </div>
    <div v-if="showQuotas" class="team-quotas">
      <div>
        <strong>{{ t('channelTeam.modelCallLimit') }}</strong>
        <t-input-number v-model="modelCallLimit" :min="0" :step="1" :disabled="disabled"
          :input-props="{ 'aria-label': t('channelTeam.modelCallLimit') }" />
        <small>{{ t('channelTeam.zeroUnlimited') }}</small>
      </div>
      <div>
        <strong>{{ t('channelTeam.tokenLimit') }}</strong>
        <t-input-number v-model="tokenLimit" :min="0" :step="1000" :disabled="disabled"
          :input-props="{ 'aria-label': t('channelTeam.tokenLimit') }" />
        <small>{{ t('channelTeam.zeroUnlimited') }}</small>
      </div>
      <div>
        <strong>{{ t('channelTeam.costLimit') }}</strong>
        <div class="cost-control">
          <t-input-number v-model="costLimitMicros" :min="0" :step="10000" :disabled="disabled"
            :input-props="{ 'aria-label': t('channelTeam.costLimit') }" />
          <t-select v-model="costCurrency" :disabled="disabled || !costLimitMicros"
            :aria-label="t('agentTeam.currency')">
            <t-option value="CNY" :label="t('channelTeam.currencyCNY')" />
            <t-option value="USD" :label="t('channelTeam.currencyUSD')" />
          </t-select>
        </div>
        <small>{{ t('channelTeam.costHint') }}</small>
      </div>
      <small class="quota-hint">{{ t('channelTeam.quotaHint') }}</small>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, useId } from 'vue'
import { useI18n } from 'vue-i18n'
import type { CollaborationMode } from '@/api/chat/collaboration'
import { collaborationTimeoutPresets, maxParallelSubtasks, maxSubtaskSeconds, validCollaborationLimits } from './collaborationLimits'

const props = withDefaults(defineProps<{
  disabled?: boolean
  maxConcurrencyLimit?: number
  maxSecondsLimit?: number
  showQuotas?: boolean
}>(), {
  disabled: false,
  maxConcurrencyLimit: maxParallelSubtasks,
  maxSecondsLimit: maxSubtaskSeconds,
  showQuotas: false,
})
const mode = defineModel<CollaborationMode>('mode', { required: true })
const maxConcurrency = defineModel<number>('maxConcurrency', { required: true })
const timeoutSeconds = defineModel<number>('timeoutSeconds', { required: true })
const modelCallLimit = defineModel<number>('modelCallLimit', { default: 0 })
const tokenLimit = defineModel<number>('tokenLimit', { default: 0 })
const costLimitMicros = defineModel<number>('costLimitMicros', { default: 0 })
const costCurrency = defineModel<'CNY' | 'USD'>('costCurrency', { default: 'CNY' })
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
function presetLabel(seconds: number) {
  return seconds === 0 ? t('channelTeam.effective.unlimited') : t('channelTeam.minutes', { count: seconds / 60 })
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
.team-quotas {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(min(100%, 180px), 1fr));
  gap: 10px;
  align-items: start;
  padding-top: 12px;
  border-top: 1px solid var(--td-component-stroke);
}
.team-quotas > div { display: grid; gap: 6px; min-width: 0; }
.team-quotas :deep(.t-input-number), .cost-control :deep(.t-select) { width: 100%; }
.cost-control { display: grid; grid-template-columns: minmax(0, 1fr) 78px; gap: 6px; }
.quota-hint { grid-column: 1 / -1; }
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
