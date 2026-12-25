<template>
  <section class="effective-policy" :aria-labelledby="heading" aria-live="polite">
    <div class="effective-head">
      <div>
        <h4 :id="heading">{{ t('channelTeam.effective.title') }}</h4>
        <p>{{ t('channelTeam.effective.subtitle') }}</p>
      </div>
      <t-button v-if="showRefresh" size="small" variant="text" :loading="loading" @click="$emit('refresh')">
        {{ t('channelTeam.effective.refresh') }}
      </t-button>
    </div>
    <p v-if="loading" class="effective-status" role="status">{{ t('channelTeam.effective.loading') }}</p>
    <t-alert v-else-if="error" theme="warning" class="effective-alert">{{ t('channelTeam.effective.loadFailed') }}</t-alert>
    <template v-else-if="view">
      <div class="effective-tags">
        <t-tag size="small" variant="light">{{ t('channelTeam.effective.childInherited') }}</t-tag>
        <t-tag size="small" variant="light">{{ t('channelTeam.effective.permissionsIntersect') }}</t-tag>
        <t-tag v-if="view.legacy || view.requires_review" size="small" theme="warning" variant="light">
          {{ t('channelTeam.effective.legacy') }}
        </t-tag>
      </div>
      <t-alert v-if="view.requires_review" theme="warning" class="effective-alert">
        {{ t('channelTeam.effective.review') }}
      </t-alert>
      <dl class="effective-grid">
        <div>
          <dt>{{ t('channelTeam.effective.mainDeadline') }}</dt>
          <dd>{{ deadlineText(view.main_task_deadline) }}</dd>
          <small>{{ sourceText(view.main_task_deadline) }}</small>
        </div>
        <div>
          <dt>{{ t('channelTeam.effective.childTimeout') }}</dt>
          <dd>{{ secondsText(view.timeout_seconds) }}</dd>
          <small>{{ sourceText(view.timeout_seconds) }}</small>
          <small v-if="view.timeout_seconds.overridden" class="override">
            {{ overrideText(view.timeout_seconds, secondsValueText) }}
          </small>
        </div>
        <div>
          <dt>{{ t('channelTeam.effective.externalWait') }}</dt>
          <dd>{{ externalWaitText(view.external_reply_wait) }}</dd>
          <small>{{ sourceText(view.external_reply_wait) }}</small>
        </div>
        <div>
          <dt>{{ t('channelTeam.effective.mode') }}</dt>
          <dd>{{ modeText(view.mode) }}</dd>
          <small>{{ sourceText(view.mode) }}</small>
        </div>
        <div>
          <dt>{{ t('channelTeam.effective.concurrency') }}</dt>
          <dd>{{ view.max_concurrency.value || 1 }}</dd>
          <small>{{ sourceText(view.max_concurrency) }}</small>
          <small v-if="view.max_concurrency.overridden" class="override">
            {{ overrideText(view.max_concurrency, value => String(value || 1)) }}
          </small>
        </div>
        <div>
          <dt>{{ t('channelTeam.effective.tokenLimit') }}</dt>
          <dd>{{ quotaText(view.token_limit) }}</dd>
          <small>{{ sourceText(view.token_limit) }}</small>
          <small v-if="view.token_limit.overridden" class="override">
            {{ overrideText(view.token_limit, value => quotaTextValue(value, '')) }}
          </small>
        </div>
        <div>
          <dt>{{ t('channelTeam.effective.modelCallLimit') }}</dt>
          <dd>{{ quotaText(view.model_call_limit) }}</dd>
          <small>{{ sourceText(view.model_call_limit) }}</small>
          <small v-if="view.model_call_limit.overridden" class="override">
            {{ overrideText(view.model_call_limit, value => quotaTextValue(value, '')) }}
          </small>
        </div>
        <div>
          <dt>{{ t('channelTeam.effective.costLimit') }}</dt>
          <dd>{{ quotaText(view.cost_limit) }}</dd>
          <small>{{ sourceText(view.cost_limit) }}</small>
          <small v-if="view.cost_limit.overridden" class="override">
            {{ costOverrideText(view.cost_limit) }}
          </small>
        </div>
      </dl>
      <ul v-if="view.differences?.length" class="effective-differences">
        <li v-for="difference in view.differences" :key="difference.field + difference.reason">
          {{ t('channelTeam.effective.difference', {
            field: fieldText(difference.field),
            stored: difference.stored || t('channelTeam.effective.unlimited'),
            effective: difference.effective || t('channelTeam.effective.unlimited'),
            reason: reasonText(difference.reason),
          }) }}
        </li>
      </ul>
      <p class="effective-note">{{ t('channelTeam.effective.confirmNote') }}</p>
    </template>
  </section>
</template>

<script setup lang="ts">
import { useId } from 'vue'
import { useI18n } from 'vue-i18n'
import type { CollaborationPolicyValue, CollaborationPolicyView } from '@/api/chat/collaboration'
import { policyUnlimited } from '@/utils/collaborationPolicy'

withDefaults(defineProps<{
  view?: CollaborationPolicyView | null
  loading?: boolean
  error?: string
  showRefresh?: boolean
}>(), {
  view: null,
  loading: false,
  error: '',
  showRefresh: false,
})
defineEmits<{ refresh: [] }>()
const { t, locale } = useI18n()
const heading = useId()
const number = (value: number) => new Intl.NumberFormat(locale.value).format(value)

function modeText(value?: CollaborationPolicyValue) {
  const mode = value?.mode || value?.stored_mode || 'auto'
  return t(`channelTeam.${mode}`)
}
const DEFAULT_EXTERNAL_REPLY_WAIT_SECONDS = 600
function secondsText(value?: CollaborationPolicyValue) {
  if (policyUnlimited(value)) return t('channelTeam.effective.unlimited')
  return t('channelTeam.effective.seconds', { count: number(value!.value || 0) })
}
function externalWaitText(value?: CollaborationPolicyValue) {
  if (policyUnlimited(value)) return t('channelTeam.effective.seconds', { count: number(DEFAULT_EXTERNAL_REPLY_WAIT_SECONDS) })
  return secondsText(value)
}
function secondsValueText(value: number) {
  if (!value) return t('channelTeam.effective.unlimited')
  return t('channelTeam.effective.seconds', { count: number(value) })
}
function deadlineText(value?: CollaborationPolicyValue) {
  if (!value || value.state !== 'limited' || !value.deadline) return t('channelTeam.effective.unlimited')
  const date = new Date(value.deadline)
  return Number.isNaN(date.getTime())
    ? t('channelTeam.effective.deadline', { time: value.deadline })
    : t('channelTeam.effective.deadline', { time: date.toLocaleString(locale.value) })
}
function quotaTextValue(value: number, currency: string) {
  if (!value) return t('channelTeam.effective.unlimited')
  if (currency) return `${currency} ${number(value / 1_000_000)}`
  return number(value)
}
function quotaText(value?: CollaborationPolicyValue) {
  if (policyUnlimited(value)) return t('channelTeam.effective.unlimited')
  return quotaTextValue(value!.value || 0, value?.currency || '')
}
function sourceName(source: string) {
  const normalized = source.replace('+', '_')
  const key = `channelTeam.effective.sources.${normalized}`
  const translated = t(key)
  if (translated !== key) return translated
  return source.split('+').map(part => {
    const partKey = `channelTeam.effective.sources.${part}`
    const label = t(partKey)
    return label === partKey ? part : label
  }).join(' + ')
}
function sourceText(value?: CollaborationPolicyValue) {
  return t('channelTeam.effective.source', { source: sourceName(value?.source || 'system_default') })
}
function fieldText(field: string) {
  const key = `channelTeam.effective.fields.${field}`
  const text = t(key)
  return text === key ? field : text
}
function reasonText(reason: string) {
  const key = `channelTeam.effective.reasons.${reason}`
  const text = t(key)
  return text === key ? reason : text
}
function overrideText(value: CollaborationPolicyValue, formatter: (value: number) => string) {
  return t('channelTeam.effective.overridden', {
    stored: formatter(value.stored_value || 0),
    effective: formatter(value.value || 0),
  })
}
function costOverrideText(value: CollaborationPolicyValue) {
  return overrideText(value, amount => quotaTextValue(amount, value.currency || value.stored_currency || ''))
}
</script>

<style scoped>
.effective-policy {
  display: grid;
  gap: 12px;
  min-width: 0;
  padding: 14px;
  border: 1px solid var(--td-component-stroke);
  border-radius: var(--td-radius-large);
  background: var(--td-bg-color-container);
  overflow-wrap: anywhere;
}
.effective-head { display: flex; align-items: flex-start; justify-content: space-between; gap: 12px; }
h4, p, dl, dd { margin: 0; }
h4 { font-size: var(--app-text-md); }
p, small { color: var(--td-text-color-secondary); font-size: var(--app-text-sm); line-height: 1.55; }
.effective-status { padding: 8px 0; }
.effective-alert { margin: 0; }
.effective-tags { display: flex; flex-wrap: wrap; gap: 6px; }
.effective-grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(min(100%, 160px), 1fr));
  gap: 10px;
}
.effective-grid > div {
  display: grid;
  gap: 3px;
  padding: 10px;
  border-radius: var(--td-radius-medium);
  background: var(--td-bg-color-container-hover);
}
dt { color: var(--td-text-color-secondary); font-size: var(--app-text-sm); }
dd { font-weight: 500; }
small { display: block; }
.override { color: var(--td-warning-color); }
.effective-differences {
  display: grid;
  gap: 4px;
  margin: 0;
  padding: 10px 10px 10px 26px;
  border-radius: var(--td-radius-medium);
  background: var(--td-warning-color-light);
  color: var(--td-text-color-primary);
  font-size: var(--app-text-sm);
  line-height: 1.55;
}
.effective-note { color: var(--td-text-color-secondary); }
</style>
