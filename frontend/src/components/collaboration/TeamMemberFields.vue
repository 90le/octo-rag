<template>
  <div class="member-fields">
    <div class="role-summary">
      <strong>{{ t(member.agent_id ? 'agentTeam.server.assigned' : 'agentTeam.server.temporary') }}</strong>
      <span v-for="field in multiFields" :key="field.key">
        {{ t(`agentTeam.${field.label}`) }} · {{ permissionSummary(member[field.key]) }}
      </span>
    </div>
    <label class="field">
      <span>{{ t('agentTeam.memberName') }}</span>
      <t-input v-model="member.name" :maxlength="48" :aria-label="t('agentTeam.memberName')" />
    </label>
    <label class="field">
      <span>{{ t('agentTeam.role') }}</span>
      <t-textarea v-model="member.role" :maxlength="500" :autosize="{ minRows: 1, maxRows: 4 }"
        :placeholder="t('agentTeam.roleExample')" />
      <small>{{ t('agentTeam.server.completion') }}</small>
    </label>
    <label v-for="field in singleFields" :key="field.key" class="field"
      :class="{ invalid: missing(member[field.key], resources[field.label]) }">
      <span>{{ t(`agentTeam.${field.label}`) }}</span>
      <t-select v-model="member[field.key]" clearable filterable :options="resources[field.label]"
        :placeholder="t('agentTeam.inherit')" :aria-label="t(`agentTeam.${field.label}`)" />
    </label>
    <div v-for="field in multiFields" :key="field.key" class="field"
      :class="{ invalid: missing(member[field.key], resources[field.label]) }">
      <div class="restriction">
        <span>{{ t(`agentTeam.${field.label}`) }}</span>
        <label>
          <input type="checkbox" :checked="member[field.key] == null"
            :aria-label="[t(`agentTeam.${field.label}`), t('agentTeam.inherit')].join(' · ')"
            @change="member[field.key] = member[field.key] == null ? [] : undefined" />
          {{ t('agentTeam.inherit') }}
        </label>
      </div>
      <t-select v-if="member[field.key] != null" :model-value="member[field.key]" multiple clearable filterable
        @update:model-value="(value: unknown) => member[field.key] = Array.isArray(value) ? value : []"
        :options="resources[field.label]" :max="128" :min-collapsed-num="2"
        :placeholder="t('agentTeam.none')" :aria-label="t(`agentTeam.${field.label}`)" />
    </div>
    <template v-if="canEditPricing">
      <label class="price-toggle">
        <input type="checkbox" :checked="!!member.pricing" @change="togglePricing" />
        {{ t('agentTeam.pricing') }}
      </label>
      <div v-if="member.pricing" class="rates">
        <label class="field">
          <span>{{ t('agentTeam.currency') }}</span>
          <t-select v-model="member.pricing.currency" :aria-label="t('agentTeam.currency')">
            <t-option v-for="currency in ['CNY', 'USD']" :key="currency" :value="currency" :label="currency" />
          </t-select>
        </label>
        <label v-for="field in priceFields" :key="field.key" class="field">
          <span>{{ t(`agentTeam.${field.label}`) }}</span>
          <t-input-number :model-value="rate(field.key)" :min="0" :max="1e9" theme="normal"
            :input-props="{ 'aria-label': t(`agentTeam.${field.label}`) }"
            @update:model-value="(value: unknown) => setRate(field.key, value)" />
        </label>
      </div>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAuthStore } from '@/stores/auth'
import type { CollaborationMember } from '@/api/chat/collaboration'
import { missingTeamResource as missing, type TeamResources } from '@/utils/agentTeam'

const { t } = useI18n()
const auth = useAuthStore()
const canEditPricing = computed(() => auth.hasRole('admin'))
const member = defineModel<CollaborationMember>({ required: true })
defineProps<{ resources: TeamResources }>()
function permissionSummary(values?: string[]) {
  return values == null ? t('agentTeam.inherit') : values.length || t('agentTeam.none')
}
const singleFields = [
  { key: 'agent_id', label: 'agents' },
  { key: 'model_id', label: 'models' },
] as const
const multiFields = [
  { key: 'knowledge_base_ids', label: 'knowledgeBases' },
  { key: 'skill_names', label: 'skills' },
] as const

const priceFields = [
  { key: 'input_per_million', label: 'inputRate' },
  { key: 'output_per_million', label: 'outputRate' },
] as const
type Rate = typeof priceFields[number]['key']

// Empty quotes must not become zero-cost estimates. Non-finite draft values
// fail validation before either template storage or API serialization.
function togglePricing() {
  if (!canEditPricing.value) return
  member.value.pricing = member.value.pricing
    ? undefined
    : { currency: 'CNY', input_per_million: NaN, output_per_million: NaN }
}

function rate(key: Rate) {
  const value = member.value.pricing?.[key]
  return Number.isFinite(value) ? value : ''
}

function setRate(key: Rate, value: unknown) {
  if (member.value.pricing) member.value.pricing[key] = typeof value === 'number' ? value : NaN
}
</script>

<style scoped lang="less">
.role-summary {
  display: flex;
  grid-column: 1 / -1;
  flex-wrap: wrap;
  gap: 4px 12px;
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-sm);
}
.role-summary strong { color: var(--td-text-color-primary); }
.field small { color: var(--td-text-color-secondary); }
.member-fields, .rates {
  display: grid;
  gap: 12px;
  grid-template-columns: repeat(2, minmax(0, 1fr));
}
.rates {
  grid-template-columns: minmax(100px, .65fr) repeat(2, minmax(0, 1fr));
  grid-column: 1 / -1;
}
.price-toggle, .restriction, .restriction label {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 4px;
}
.price-toggle, .restriction label { cursor: pointer; }
.price-toggle { grid-column: 1 / -1; }
.restriction { justify-content: space-between; }
.field { display: grid; align-content: start; min-width: 0; gap: 4px; }
.field :deep(.t-input-number) { width: 100%; }
.invalid { color: var(--td-error-color); }
.invalid :deep(.t-input) { border-color: var(--td-error-color); }
input { accent-color: var(--td-brand-color); }
@media (max-width: 540px) {
  .member-fields, .rates { grid-template-columns: minmax(0, 1fr); }
}
</style>
