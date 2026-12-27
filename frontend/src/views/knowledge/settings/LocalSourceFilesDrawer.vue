<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { MessagePlugin } from 'tdesign-vue-next'
import { useI18n } from 'vue-i18n'
import {
  getLocalSourceFiles,
  unquarantineLocalSourceFiles,
  type DataSource,
  type LocalSourceFilePage,
  type LocalSourceFileState,
} from '@/api/datasource'

const props = defineProps<{ source: DataSource | null; canManage: boolean }>()
const visible = defineModel<boolean>('visible', { default: false })
const emit = defineEmits<{
  (event: 'sync', source: DataSource): void
  (event: 'unquarantined', source: DataSource): void
}>()
const { t } = useI18n()
const statuses = ['indexed', 'processing', 'failed', 'ignored', 'missing_retained', 'pending_delete', 'removed'] as const
const filter = ref('')
const page = ref<LocalSourceFilePage | null>(null)
const items = ref<LocalSourceFileState[]>([])
const loading = ref(false)
const unquarantining = ref(false)
const unquarantineCleared = ref(false)
const error = ref('')
let generation = 0

function formatRetryTime(value?: string): string {
  if (!value) return ''
  const d = new Date(value)
  if (isNaN(d.getTime()) || d.getFullYear() <= 1970) return ''
  return d.toLocaleString()
}

const hasQuarantinedOrBackedOff = computed(() =>
  items.value.some(item => item.quarantined || (item.fail_count ?? 0) > 0 || Boolean(formatRetryTime(item.next_retry_at))),
)

const sourceQuarantinedCount = computed(() => {
  if (unquarantineCleared.value) return 0
  const n = props.source?.latest_sync_log?.result?.quarantined_count ?? props.source?.last_sync_result?.quarantined_count ?? 0
  return typeof n === 'number' && n > 0 ? n : 0
})

const showQuarantineAlert = computed(() => hasQuarantinedOrBackedOff.value || sourceQuarantinedCount.value > 0)

async function load(reset = false) {
  const source = props.source
  if (!source || loading.value) return
  const current = generation
  const offset = reset ? 0 : items.value.length
  loading.value = true; error.value = ''
  if (reset) { items.value = []; page.value = null }
  try {
    const response: any = await getLocalSourceFiles(source.id, filter.value, offset)
    const next = (response?.data ?? response) as LocalSourceFilePage
    if (current !== generation || source.id !== props.source?.id) return
    items.value = reset ? next.items : [...items.value, ...next.items]
    page.value = next
  } catch (e: any) { if (current === generation) error.value = e?.message || t('storageSpaces.fileStatusUnavailable') }
  finally { if (current === generation) loading.value = false }
}

async function handleRetryQuarantined(paths?: string[]) {
  const source = props.source
  if (!source || !props.canManage || unquarantining.value) return
  unquarantining.value = true
  try {
    const response: any = await unquarantineLocalSourceFiles(source.id, paths)
    const payload = response?.data ?? response
    const count = Number(payload?.unquarantined ?? 0)
    if (count > 0) {
      unquarantineCleared.value = true
      MessagePlugin.success(t('storageSpaces.unquarantineSuccess', { count }))
      emit('unquarantined', source)
    } else {
      MessagePlugin.info(t('storageSpaces.unquarantineNone'))
    }
    ++generation
    loading.value = false
    await load(true)
  } catch (e: any) {
    const status = e?.status ?? e?.$httpStatus
    if (status === 409) {
      MessagePlugin.warning(e?.message || t('storageSpaces.unquarantineSyncRunning'))
    } else {
      MessagePlugin.error(e?.message || t('storageSpaces.unquarantineFailed'))
    }
  } finally {
    unquarantining.value = false
  }
}

watch(() => [visible.value, props.source?.id] as const, ([open]) => {
  ++generation; loading.value = false; unquarantining.value = false; unquarantineCleared.value = false; filter.value = ''; items.value = []; page.value = null; error.value = ''
  if (open && props.source) void load(true)
})
function selectFilter(value: string) {
  if (value === filter.value) return
  ++generation; loading.value = false; filter.value = value; void load(true)
}
function statusText(value: string) { return t(`storageSpaces.fileStatuses.${value}`) }
function reasonText(value?: string) {
  if (!value) return ''
  const key = `storageSpaces.fileReasons.${value}`
  const message = t(key)
  return message === key ? value : message
}
</script>

<template>
  <t-drawer v-model:visible="visible" size="680px" destroy-on-close>
    <template #header>{{ t('storageSpaces.fileStatusTitle') }} · {{ source?.name }}</template>
    <p class="hint">{{ t('storageSpaces.fileStatusHint') }}</p>
    <div class="toolbar">
      <t-button variant="outline" :loading="loading" @click="load(true)">{{ t('sourceRoots.refresh') }}</t-button>
      <t-button v-if="canManage && source" variant="outline" @click="emit('sync', source)">{{ t('storageSpaces.retrySync') }}</t-button>
      <t-button
        v-if="canManage && source && showQuarantineAlert"
        theme="warning"
        variant="outline"
        :loading="unquarantining"
        :disabled="loading"
        @click="handleRetryQuarantined()"
      >
        {{ t('storageSpaces.retryQuarantined') }}
      </t-button>
    </div>
    <t-alert
      v-if="showQuarantineAlert"
      theme="warning"
      class="quarantine-alert"
      :title="t('storageSpaces.quarantinedAlertTitle')"
      :message="t('storageSpaces.quarantinedAlertDesc')"
    >
      <template v-if="canManage && source" #operation>
        <t-button
          size="small"
          variant="text"
          :loading="unquarantining"
          :disabled="loading"
          @click="handleRetryQuarantined()"
        >
          {{ t('storageSpaces.retryQuarantined') }}
        </t-button>
      </template>
    </t-alert>
    <div v-if="page" class="filters">
      <t-button size="small" :variant="filter === '' ? 'base' : 'outline'" @click="selectFilter('')">{{ t('storageSpaces.fileAll') }}</t-button>
      <t-button v-for="status in statuses" :key="status" size="small" :variant="filter === status ? 'base' : 'outline'" @click="selectFilter(status)">{{ statusText(status) }} {{ page.counts[status] || 0 }}</t-button>
    </div>
    <t-alert v-if="error" theme="warning" :message="error" />
    <t-loading :loading="loading">
      <p v-if="!items.length && !loading && !error" class="hint">{{ t('storageSpaces.fileStatusEmpty') }}</p>
      <div v-for="item in items" :key="item.path" class="file-row">
        <div>
          <strong>{{ item.path }}</strong>
          <p class="hint">{{ reasonText(item.reason) }} <span v-if="item.status === 'failed' && item.has_previous">{{ t('storageSpaces.previousPreserved') }}</span></p>
          <p v-if="item.ocr_failed_images" class="hint" role="status">{{ t('storageSpaces.ocrIncomplete', { count: item.ocr_failed_images }) }}</p>
          <div v-if="item.quarantined || formatRetryTime(item.next_retry_at)" class="file-meta">
            <t-tag v-if="item.quarantined" size="small" theme="warning" variant="light">{{ t('storageSpaces.quarantinedBadge') }}</t-tag>
            <t-tag v-if="formatRetryTime(item.next_retry_at)" size="small" theme="default" variant="light">{{ t('storageSpaces.nextRetryAt', { time: formatRetryTime(item.next_retry_at) }) }}</t-tag>
          </div>
          <small class="hint">{{ new Date(item.observed_at).toLocaleString() }}</small>
        </div>
        <t-tag :theme="item.status === 'failed' || item.status === 'pending_delete' || item.ocr_failed_images || item.quarantined ? 'warning' : item.status === 'indexed' ? 'success' : 'default'" variant="light">{{ statusText(item.status) }}</t-tag>
      </div>
      <t-button v-if="page?.has_more" variant="outline" :loading="loading" @click="load(false)">{{ t('storageSpaces.reviewLoadMore') }}</t-button>
    </t-loading>
  </t-drawer>
</template>

<style scoped lang="less">
.hint {
  font-size: var(--app-text-sm);
  line-height: 1.6;
  color: var(--td-text-color-secondary);
}

.toolbar,
.filters {
  display: flex;
  flex-wrap: wrap;
  gap: var(--app-space-2);
  margin: var(--app-space-3) 0;
}

.quarantine-alert {
  margin-bottom: var(--app-space-3);
}

.file-row {
  display: flex;
  justify-content: space-between;
  gap: var(--app-space-4);
  padding: var(--app-space-3) 0;
  border-bottom: 1px solid var(--td-component-border);

  strong {
    overflow-wrap: anywhere;
  }

  p {
    margin: var(--app-space-1) 0;
  }

  > div {
    min-width: 0;
  }
}

.file-meta {
  display: flex;
  flex-wrap: wrap;
  gap: var(--app-space-1);
  margin: var(--app-space-1) 0;
}
</style>
