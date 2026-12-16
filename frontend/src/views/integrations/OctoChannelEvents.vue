<template>
  <component :is="inline ? 'section' : Drawer" v-bind="inline ? {} : drawerProps" @update:visible="visible = $event">
    <p>{{ t('octoWorkspace.channels.eventsHint') }}</p>
    <t-button variant="outline" :loading="loading" @click="load">{{ t('octoWorkspace.channels.refresh') }}</t-button>
    <t-alert v-if="error" theme="error" role="alert">{{ t('octoWorkspace.channels.statusFailed') }}</t-alert>
    <t-table :data="rows" :columns="columns" :loading="loading" row-key="message_id"
      :empty="error ? t('octoWorkspace.channels.statusRetry') : t('octoWorkspace.channels.noEvents')">
      <template #state="{ row }">
        <t-tag :theme="row.state === 'failed' ? 'danger' : row.state === 'delivered' ? 'success' : 'default'">
          {{ eventLabel(row.state) }}
        </t-tag>
      </template>
      <template #error_code="{ row }">{{ eventLabel(row.error_code) }}</template>
      <template #updated_at="{ row }">{{ eventTime(row.updated_at) }}</template>
      <template #source="{ row }">
        <router-link v-if="row.session_id" :to="{ name: 'chat', params: { chatid: row.session_id } }">
          {{ t('octoWorkspace.channels.viewSource') }}
        </router-link>
        <span v-else>—</span>
      </template>
      <template #message_id="{ row }"><small>{{ row.message_id }}</small></template>
    </t-table>
    <p>{{ t('octoWorkspace.channels.deliveryHint') }}</p>
  </component>
</template>

<script setup lang="ts">
import { Drawer } from 'tdesign-vue-next'
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { channelEvents, type OctoChannelEvent } from '@/api/octo'
import { useAuthStore } from '@/stores/auth'

const visible = defineModel<boolean>('visible', { default: false })
const props = defineProps<{ channelId: string; channelName: string; inline?: boolean }>()
const auth = useAuthStore()
const { t, locale } = useI18n()
const drawerProps = computed(() => ({
  visible: visible.value, attach: 'body',
  header: (props.channelName || t('octoWorkspace.channels.channel')) + ' · ' + t('octoWorkspace.channels.events'),
  size: 'min(780px, 100vw)', footer: false, closeBtn: true, closeOnEscKeydown: true,
}))
const rows = ref<OctoChannelEvent[]>([])
const loading = ref(false)
const error = ref(false)
let version = 0
const codes = new Set([
  'queued', 'processing', 'reply_pending', 'delivered', 'finished', 'ignored', 'failed',
  'dispatch_failed', 'send_failed', 'delivery_not_acknowledged', 'authorization_changed',
  'execution_interrupted', 'delivery_retry_exhausted', 'invalid_stored_input',
])
function eventLabel(code?: string) {
  return code && codes.has(code) ? t('octoWorkspace.channels.' + code) : code || '—'
}
function eventTime(value: string) {
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value : date.toLocaleString(locale.value)
}
const columns = computed(() => [
  { colKey: 'state', title: t('octoWorkspace.channels.state'), minWidth: 180 },
  { colKey: 'attempts', title: t('octoWorkspace.channels.attempts'), minWidth: 100 },
  { colKey: 'error_code', title: t('octoWorkspace.channels.details'), minWidth: 200 },
  { colKey: 'updated_at', title: t('octoWorkspace.channels.updated'), minWidth: 180 },
  { colKey: 'source', title: t('octoWorkspace.channels.source'), minWidth: 110 },
  { colKey: 'message_id', title: t('octoWorkspace.channels.messageId'), minWidth: 230 },
])
function reset() {
  version++
  rows.value = []
  loading.value = false
  error.value = false
}
async function load() {
  reset()
  if (!props.channelId) return
  const request = version
  loading.value = true
  try {
    const result = await channelEvents(props.channelId)
    if (request === version) rows.value = result.data
  } catch {
    if (request === version) error.value = true
  } finally {
    if (request === version) loading.value = false
  }
}
watch(() => [visible.value, props.channelId], () => {
  if (props.inline || visible.value) void load()
  else reset()
}, { immediate: true })
watch(() => auth.effectiveTenantId, () => {
  reset()
  visible.value = false
})
onBeforeUnmount(() => { version++ })
</script>

<style scoped>
p { font-size: 13px; color: var(--td-text-color-secondary); line-height: 1.65; }
.t-table { margin-top: 16px; }
.t-table :deep(.t-tag) { height: auto; white-space: normal; overflow-wrap: anywhere; }
small { overflow-wrap: anywhere; }
</style>
