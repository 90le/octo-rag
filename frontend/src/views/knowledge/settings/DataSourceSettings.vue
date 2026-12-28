<script setup lang="ts">
import { ref, computed, watch, onMounted, onBeforeUnmount } from 'vue'
import { MessagePlugin } from 'tdesign-vue-next'
import { useI18n } from 'vue-i18n'
import { useConnectorLabel } from '@/composables/useConnectorLabel'
import {
  listDataSources,
  triggerSync,
  pauseDataSource,
  resumeDataSource,
  type DataSource,
} from '@/api/datasource'
import { humanizeCron, relativeTime } from '@/utils/cronHumanize'
import DataSourceEditorDialog from './DataSourceEditorDialog.vue'
import GitHubBulkImportDialog from './GitHubBulkImportDialog.vue'
import GitHubScheduleMigrationDialog from './GitHubScheduleMigrationDialog.vue'
import DataSourceSyncLogs from './DataSourceSyncLogs.vue'
import DataSourceTypeIcon from './DataSourceTypeIcon.vue'
import SourceBrowserDrawer from './SourceBrowserDrawer.vue'
import DataSourceDeleteDialog from './DataSourceDeleteDialog.vue'
import DataSourceRestartRecoveryDialog from './DataSourceRestartRecoveryDialog.vue'
import LocalDeletionReviewDialog from './LocalDeletionReviewDialog.vue'
import LocalSourceFilesDrawer from './LocalSourceFilesDrawer.vue'
import { canPreviewRestartRecoveryForSource } from './datasourceRestartRecoveryState'
import { githubSourceHealth, type GitHubHealthView } from './githubSourceHealth'
import { useAuthStore } from '@/stores/auth'
import { listSourceSnapshots, type SourceSummary } from '@/api/source-snapshot'
import { useAssistantDataChange } from '@/utils/assistantDataChange'

const props = defineProps<{ kbId: string }>()
const emit = defineEmits<{ (e: 'count', value: number): void }>()
const { t, te } = useI18n()
const authStore = useAuthStore()

// 后端 /datasource 的 list/logs 是 Viewer+，但所有写操作（POST/PUT/DELETE
// 以及 sync/pause/resume/validate）都是 Admin+。低权限用户保留只读视图，
// 增删改和触发同步全部隐藏，而不是按下去再撞 403。
const canManageDataSource = computed(() => authStore.hasRole('admin'))

const dataSources = ref<DataSource[]>([])
const sourceSummaries = ref<Record<string, SourceSummary>>({})
const githubHealthByID = computed<Record<string, GitHubHealthView>>(() => {
  const views: Record<string, GitHubHealthView> = {}
  for (const source of dataSources.value) {
    const view = githubSourceHealth(source)
    if (view) views[source.id] = view
  }
  return views
})
const loading = ref(false)
const editorVisible = ref(false)
const githubBulkVisible = ref(false)
const githubMigrationVisible = ref(false)
const editingDs = ref<DataSource | null>(null)
const logsVisible = ref(false)
const sourceVisible = ref(false)
const sourceId = ref('')
const logsDsId = ref('')
const logsDsName = ref('')
const deletingDs = ref<DataSource | null>(null)
const deleteVisible = ref(false)
const recoveringDs = ref<DataSource | null>(null)
const restartRecoveryVisible = ref(false)
const deletionReviewSource = ref<DataSource | null>(null)
const deletionReviewVisible = ref(false)
const localFilesSource = ref<DataSource | null>(null)
const localFilesVisible = ref(false)
const pollTimer = ref<number | null>(null)

function stopPolling() {
  if (pollTimer.value !== null) {
    window.clearTimeout(pollTimer.value)
    pollTimer.value = null
  }
}

function schedulePolling() {
  stopPolling()
  pollTimer.value = window.setTimeout(() => {
    loadList(true)
  }, 3000)
}

async function loadList(silent = false) {
  if (!silent) loading.value = true
  try {
    const res = await listDataSources(props.kbId)
    dataSources.value = res?.data || res || []
    if (editingDs.value) {
      const updated = dataSources.value.find(d => d.id === editingDs.value?.id)
      if (updated) editingDs.value = updated
    }
    emit('count', dataSources.value.length)

    if (dataSources.value.some(ds => ds.type === 'local_folder' && ds.config?.settings?.mode === 'source')) {
      try {
        const summaries = await listSourceSnapshots(props.kbId)
        sourceSummaries.value = Object.fromEntries(summaries.map(s => [s.id, s]))
      } catch {
        // A missing summary must not turn an otherwise healthy source list into an error.
        sourceSummaries.value = {}
      }
    } else {
      sourceSummaries.value = {}
    }

    const hasRunningSync = dataSources.value.some(ds => ds.latest_sync_log?.status === 'running')
    if (hasRunningSync) {
      schedulePolling()
    } else {
      stopPolling()
    }
  } catch (e: any) {
    console.error(e)
  } finally {
    if (!silent) loading.value = false
  }
}

function openCreate() {
  editingDs.value = null
  editorVisible.value = true
}

function openGitHubBulk() {
  githubBulkVisible.value = true
}

function openGitHubMigration() {
  githubMigrationVisible.value = true
}

function isSupportedSource(ds: DataSource) {
  return ds.type === 'github' || ds.type === 'local_folder'
}

function canEditSource(ds: DataSource) {
  return canManageDataSource.value && isSupportedSource(ds)
}

function openEdit(ds: DataSource) {
  editingDs.value = ds
  editorVisible.value = true
}

function openLogs(ds: DataSource) {
  logsDsId.value = ds.id
  logsDsName.value = ds.name
  logsVisible.value = true
}

function openLocalFiles(ds: DataSource) {
  localFilesSource.value = ds
  localFilesVisible.value = true
}

function openDeleteDialog(ds: DataSource) {
  deletingDs.value = ds
  deleteVisible.value = true
}

function onDeleteDialogVisibleChange(visible: boolean) {
  deleteVisible.value = visible
  if (!visible) deletingDs.value = null
}

function openRestartRecoveryDialog(ds: DataSource) {
  recoveringDs.value = ds
  restartRecoveryVisible.value = true
}

function onRestartRecoveryVisibleChange(visible: boolean) {
  restartRecoveryVisible.value = visible
  if (!visible) recoveringDs.value = null
}

async function onDataSourceDeleted() {
  await loadList()
}

async function onRestartRecoveryCompleted() {
  // A restart recovery is distinct from normal source sync, so only the
  // explicit dialog polls its run. Refresh this card list once a terminal run
  // arrives to reflect any resulting source/knowledge status.
  await loadList(true)
}

async function handleSync(ds: DataSource) {
  try {
    await triggerSync(ds.id)
    MessagePlugin.success(t('datasource.syncTriggered'))
    await loadList(true)
  } catch (e: any) {
    MessagePlugin.error(e?.message || e?.error || t('datasource.syncFailed'))
  }
}

async function handlePause(ds: DataSource) {
  try {
    await pauseDataSource(ds.id)
    MessagePlugin.success(t('datasource.paused'))
    loadList()
  } catch (e: any) {
    MessagePlugin.error(e?.message || e?.error || t('datasource.pauseFailed'))
  }
}

async function handleResume(ds: DataSource) {
  try {
    await resumeDataSource(ds.id)
    MessagePlugin.success(t('datasource.resumed'))
    loadList()
  } catch (e: any) {
    MessagePlugin.error(e?.message || e?.error || t('datasource.resumeFailed'))
  }
}

// Older rows carry free text. Translate only a known single error code.
function sourceErrorLabel(message: string) {
  if (/^[a-z0-9_]+$/.test(message) && te(`storageSpaces.syncErrors.${message}`)) {
    return t(`storageSpaces.syncErrors.${message}`)
  }
  return message
}

function statusLabel(status: string) {
  return t(`datasource.status.${status}`)
}

const { connectorLabel } = useConnectorLabel()

function syncModeLabel(mode: string) {
  return t(`datasource.syncMode.${mode}`)
}

/**
 * GitHub has two intentionally independent usages. Show that choice on the
 * card, rather than exposing its implementation detail (snapshot) or the
 * generic transport schedule (incremental).
 */
function dataSourceUsageLabel(ds: DataSource) {
  if (ds.type === 'github' || ds.type === 'local_folder') {
    return ds.config?.settings?.mode === 'source'
      ? t('datasource.source.readonly')
      : t('datasource.source.documents')
  }
  return ds.config?.settings?.mode === 'source'
    ? t('datasource.source.snapshot')
    : syncModeLabel(ds.sync_mode)
}

function scheduleLabel(cron: string) {
  return humanizeCron(cron, t)
}

function lastSyncTime(ds: DataSource) {
  return relativeTime(ds.type === 'github' ? githubHealthByID.value[ds.id]?.attemptAt || null : ds.last_sync_at, t)
}

function lastSyncFullTime(ds: DataSource) {
  const value = ds.type === 'github' ? githubHealthByID.value[ds.id]?.attemptAt : ds.last_sync_at
  if (!value) return ''
  return new Date(value).toLocaleString()
}

function fullTime(value: string | null): string {
  return value ? new Date(value).toLocaleString() : ''
}

function githubHealthLabel(view: GitHubHealthView): string {
  return t(`datasource.githubBulk.health.kind.${view.kind}`)
}

function githubHealthFailedLabel(view: GitHubHealthView): string {
  return view.total > 0
    ? t('datasource.githubBulk.health.failedOfTotal', { failed: view.failed, total: view.total })
    : t('datasource.githubBulk.health.failedCount', { failed: view.failed })
}

function syncResultPills(ds: DataSource) {
  const log = ds.type === 'github' ? ds.latest_sync_summary || ds.latest_sync_log : ds.latest_sync_log
  if (!log) return []
  const pills: { text: string; cls: string }[] = []
  if (log.items_created > 0) pills.push({ text: `+${log.items_created}`, cls: 'created' })
  if (log.items_updated > 0) pills.push({ text: `~${log.items_updated}`, cls: 'updated' })
  if (log.items_deleted > 0) pills.push({ text: `-${log.items_deleted}`, cls: 'deleted' })
  if (log.items_failed > 0) pills.push({ text: `${log.items_failed} ${t('datasource.logMetric.failed')}`, cls: 'failed' })
  if (log.items_skipped > 0) pills.push({ text: `${log.items_skipped} ${t('datasource.logMetric.skipped')}`, cls: 'skipped' })
  return pills
}

function lastSyncStatusLabel(ds: DataSource) {
  const log = ds.latest_sync_log
  if (!log) return '--'
  return t(`datasource.logStatus.${log.status}`)
}

function isSyncRunning(ds: DataSource) {
  return ds.latest_sync_log?.status === 'running'
}

function skippedCount(source?: SourceSummary) {
  return Object.values(source?.skipped || {}).reduce((total, count) => total + count, 0)
}

function quarantinedCount(ds: DataSource): number {
  const count = ds.latest_sync_log?.result?.quarantined_count ?? ds.last_sync_result?.quarantined_count ?? 0
  return typeof count === 'number' && count > 0 ? count : 0
}

function onEditorSaved() {
  editorVisible.value = false
  loadList()
}

function onGitHubBulkSaved() {
  loadList()
}

onMounted(loadList)
watch(logsVisible, (open, wasOpen) => {
  if (!open && wasOpen) void loadList(true)
})

useAssistantDataChange(() => { void loadList(true) }, { areas: ['data_source'] })
onBeforeUnmount(stopPolling)
</script>

<template>
  <div class="ds-settings">
    <div class="section-header">
      <h2>{{ t('datasource.title') }}</h2>
      <p class="section-description">{{ t('datasource.description') }}</p>
    </div>

    <t-loading :loading="loading" size="small" class="ds-list-loading">
      <div
        v-if="!loading && dataSources.length === 0 && !canManageDataSource"
        class="empty-state"
      >
        <t-empty :description="t('datasource.empty')" />
      </div>

      <div v-else-if="!loading" class="ds-grid">
        <article
          v-for="ds in dataSources"
          :key="ds.id"
          :class="['ds-card', `ds-card--${ds.type}`, { 'ds-card--clickable': canEditSource(ds) }]"
          @click="canEditSource(ds) ? openEdit(ds) : undefined"
        >
          <div class="ds-card__badge">
            <DataSourceTypeIcon :type="ds.type" variant="badge" />
          </div>
          <div class="ds-card__body">
            <div class="ds-card__header">
              <h3 class="ds-card__title" :title="ds.name"><button v-if="canEditSource(ds)" type="button" class="ds-card__title-button" @click.stop="openEdit(ds)">{{ ds.name }}</button><span v-else>{{ ds.name }}</span></h3>
              <div class="ds-card__actions" @click.stop>
                <t-dropdown trigger="click" :min-column-width="140" attach="body">
                  <t-button
                    variant="text"
                    shape="square"
                    size="small"
                    class="ds-card__action-btn"
                    :aria-label="`${t('modelCatalog.more')}: ${ds.name}`"
                    @click.stop
                  >
                    <template #icon><t-icon name="ellipsis" /></template>
                  </t-button>
                  <template #dropdown>
                    <t-dropdown-menu>
                      <t-dropdown-item v-if="ds.config?.settings?.mode === 'source'" @click="sourceId=ds.id;sourceVisible=true">{{ t('datasource.source.browse') }}</t-dropdown-item>
                      <t-dropdown-item v-if="canEditSource(ds)" @click="openEdit(ds)">
                        <t-icon name="edit" /> {{ t('datasource.edit') }}
                      </t-dropdown-item>
                      <t-dropdown-item
                        v-if="canPreviewRestartRecoveryForSource(ds, canManageDataSource)"
                        @click="openRestartRecoveryDialog(ds)"
                      >
                        <t-icon name="refresh" /> {{ t('datasource.restartRecovery.action') }}
                      </t-dropdown-item>
                      <t-dropdown-item
                        v-if="canEditSource(ds)"
                        :disabled="isSyncRunning(ds)"
                        @click="handleSync(ds)"
                      >
                        <t-icon name="refresh" :class="{ 'ds-icon-spin': isSyncRunning(ds) }" />
                        {{ isSyncRunning(ds) ? t('datasource.logStatus.running') : t('datasource.syncNow') }}
                      </t-dropdown-item>
                      <t-dropdown-item @click="openLogs(ds)">
                        <t-icon name="root-list" /> {{ t('datasource.logs') }}
                      </t-dropdown-item>
                      <t-dropdown-item v-if="ds.type === 'local_folder' && ds.config?.settings?.mode !== 'source'" @click="openLocalFiles(ds)">
                        <t-icon name="file" /> {{ t('storageSpaces.fileStatusTitle') }}
                      </t-dropdown-item>
                      <t-dropdown-item v-if="canManageDataSource && ds.type === 'local_folder' && ds.sync_deletions" @click="deletionReviewSource = ds; deletionReviewVisible = true">
                        <t-icon name="browse" /> {{ t('storageSpaces.deletionReviewTitle') }}
                      </t-dropdown-item>
                      <t-dropdown-item
                        v-if="canEditSource(ds) && ds.status === 'active'"
                        @click="handlePause(ds)"
                      >
                        <t-icon name="pause-circle" /> {{ t('datasource.pause') }}
                      </t-dropdown-item>
                      <t-dropdown-item
                        v-else-if="canEditSource(ds) && ds.status === 'paused'"
                        @click="handleResume(ds)"
                      >
                        <t-icon name="play-circle" /> {{ t('datasource.resume') }}
                      </t-dropdown-item>
                      <t-dropdown-item
                        v-if="canManageDataSource"
                        theme="error"
                        class="ds-dropdown-delete-item"
                        @click="openDeleteDialog(ds)"
                      >
                        <t-icon name="delete" />
                        <span>{{ t('datasource.delete') }}</span>
                      </t-dropdown-item>
                    </t-dropdown-menu>
                  </template>
                </t-dropdown>
              </div>
            </div>
            <p class="ds-card__subtitle">
              {{ connectorLabel(ds.type) }} · {{ dataSourceUsageLabel(ds) }}
              <span class="ds-card__sep">·</span>
              <span v-if="!isSupportedSource(ds)" class="ds-card__status">{{ t('datasource.retired') }}</span>
              <span v-else class="ds-card__status" :class="`ds-card__status--${ds.status}`">
                <span class="ds-status-dot" aria-hidden="true" />
                {{ ds.type === 'github' && ds.status === 'active' ? t('datasource.githubBulk.health.enabled') : statusLabel(ds.status) }}
              </span>
            </p>
            <p class="ds-card__detail">
              <template v-if="isSupportedSource(ds)">
                {{ scheduleLabel(ds.sync_schedule) }}
                <span class="ds-card__sep">·</span>
              </template>
              <t-tooltip :content="lastSyncFullTime(ds)" :disabled="!lastSyncFullTime(ds)">
                <span><template v-if="ds.type === 'github'">{{ t('datasource.githubBulk.health.lastAttempt') }} </template>{{ lastSyncTime(ds) || '--' }}</span>
              </t-tooltip>
              <template v-if="ds.latest_sync_log">
                <span v-if="ds.type !== 'github' || syncResultPills(ds).length" class="ds-card__sep">·</span>
                <span
                  v-if="ds.type !== 'github'"
                  class="ds-card__sync-result"
                  :class="`ds-card__sync-result--${ds.latest_sync_log.status}`"
                >
                  {{ lastSyncStatusLabel(ds) }}
                </span>
                <span
                  v-for="pill in syncResultPills(ds)"
                  :key="pill.cls"
                  class="ds-card__metric"
                >{{ pill.text }}</span>
              </template>
            </p>
            <div v-if="ds.type === 'github' && githubHealthByID[ds.id]" class="ds-card__health" @click.stop>
              <t-tag size="small" variant="light" :theme="githubHealthByID[ds.id].theme">
                {{ githubHealthLabel(githubHealthByID[ds.id]) }}
              </t-tag>
              <span v-if="githubHealthByID[ds.id].failed > 0" class="ds-card__health-count">
                {{ githubHealthFailedLabel(githubHealthByID[ds.id]) }}
              </span>
              <span v-if="githubHealthByID[ds.id].successAt" :title="fullTime(githubHealthByID[ds.id].successAt)">
                {{ t('datasource.githubBulk.health.lastSuccess') }} {{ relativeTime(githubHealthByID[ds.id].successAt, t) }}
              </span>
              <span v-if="githubHealthByID[ds.id].retryAt && githubHealthByID[ds.id].kind === 'cooldown'">
                {{ t('datasource.githubBulk.health.retryAfter') }} {{ fullTime(githubHealthByID[ds.id].retryAt) }}
              </span>
              <t-button variant="text" size="small" @click.stop="openLogs(ds)">
                {{ t('datasource.githubBulk.health.logs') }}
              </t-button>
            </div>
            <div v-if="ds.error_message && (ds.type !== 'github' || ds.status === 'error')" class="ds-card__error">
              <t-icon name="error-circle-filled" size="14px" />
              <span>{{ sourceErrorLabel(ds.error_message) }}</span>
            </div>
            <button
              v-if="ds.type === 'local_folder' && quarantinedCount(ds) > 0"
              type="button"
              class="ds-card__quarantine"
              @click.stop="openLocalFiles(ds)"
            >
              <t-icon name="error-circle-filled" size="14px" />
              <span>{{ t('storageSpaces.quarantinedBanner', { count: quarantinedCount(ds) }) }}</span>
            </button>
            <div v-if="ds.type === 'local_folder' && ds.config?.settings?.mode === 'source'" class="ds-card__snapshot" @click.stop>
              <template v-if="sourceSummaries[ds.id]?.snapshot_id">
                <span>{{ t('datasource.source.indexedCount', { count: sourceSummaries[ds.id].file_count }) }}</span>
                <span :class="{ 'ds-card__snapshot-warning': skippedCount(sourceSummaries[ds.id]) > 0 }">{{ t('datasource.source.skippedCount', { count: skippedCount(sourceSummaries[ds.id]) }) }}</span>
              </template>
              <span v-else>{{ t('datasource.source.snapshotUnavailable') }}</span>
              <t-button variant="text" size="small" @click.stop="sourceId=ds.id;sourceVisible=true">{{ t('datasource.source.browse') }}</t-button>
            </div>
            <div v-if="ds.type === 'local_folder'" class="ds-card__quick-actions" @click.stop>
              <t-button v-if="ds.config?.settings?.mode !== 'source'" variant="text" size="small" @click.stop="openLocalFiles(ds)">{{ t('storageSpaces.fileStatusTitle') }}</t-button>
              <t-button variant="text" size="small" @click.stop="openLogs(ds)">{{ t('datasource.logs') }}</t-button>
            </div>
          </div>
        </article>

        <button
          v-if="canManageDataSource"
          type="button"
          class="ds-card ds-card--add"
          @click="openCreate"
        >
          <span class="ds-card--add__icon" aria-hidden="true">
            <t-icon name="add" />
          </span>
          <span class="ds-card--add__label">{{ t('datasource.add') }}</span>
        </button>

        <button
          v-if="canManageDataSource"
          type="button"
          class="ds-card ds-card--add ds-card--github-bulk"
          @click="openGitHubBulk"
        >
          <span class="ds-card--add__icon ds-card--github-bulk__icon" aria-hidden="true">
            <DataSourceTypeIcon type="github" :size="18" />
          </span>
          <span class="ds-card--add__label">{{ t('datasource.githubBulk.add') }}</span>
          <span class="ds-card--add__hint">{{ t('datasource.githubBulk.addHint') }}</span>
        </button>

        <button
          v-if="canManageDataSource && dataSources.some(ds => ds.type === 'github')"
          type="button"
          class="ds-card ds-card--add ds-card--github-bulk"
          @click="openGitHubMigration"
        >
          <span class="ds-card--add__icon ds-card--github-bulk__icon" aria-hidden="true">
            <DataSourceTypeIcon type="github" :size="18" />
          </span>
          <span class="ds-card--add__label">{{ t('datasource.githubBulk.migration.title') }}</span>
          <span class="ds-card--add__hint">{{ t('datasource.githubBulk.migration.cardHint') }}</span>
        </button>
      </div>
    </t-loading>

    <DataSourceEditorDialog
      v-model:visible="editorVisible"
      :kb-id="kbId"
      :data-source="editingDs"
      @saved="onEditorSaved"
    />

    <GitHubBulkImportDialog
      v-model:visible="githubBulkVisible"
      :kb-id="kbId"
      :data-sources="dataSources"
      @saved="onGitHubBulkSaved"
    />

    <GitHubScheduleMigrationDialog
      v-model:visible="githubMigrationVisible"
      :kb-id="kbId"
      @applied="loadList(true)"
    />

    <DataSourceSyncLogs
      v-model:visible="logsVisible"
      :data-source-id="logsDsId"
      :data-source-name="logsDsName"
    />
    <LocalDeletionReviewDialog v-model:visible="deletionReviewVisible" :source="deletionReviewSource" @completed="loadList(true)" />
    <LocalSourceFilesDrawer
      v-model:visible="localFilesVisible"
      :source="localFilesSource"
      :can-manage="canManageDataSource"
      @sync="handleSync"
      @unquarantined="loadList(true)"
    />
  </div>
  <SourceBrowserDrawer v-model:visible="sourceVisible" :kb-id="kbId" :initial-source-id="sourceId" />
  <DataSourceDeleteDialog
    :visible="deleteVisible"
    :data-source="deletingDs"
    @update:visible="onDeleteDialogVisibleChange"
    @completed="onDataSourceDeleted"
  />
  <DataSourceRestartRecoveryDialog
    :visible="restartRecoveryVisible"
    :data-source="recoveringDs"
    @update:visible="onRestartRecoveryVisibleChange"
    @completed="onRestartRecoveryCompleted"
  />
</template>

<style scoped lang="less">
@import './datasource-surface.less';
.ds-settings {
  width: 100%;
  min-width: 0;
}

.section-header {
  margin-bottom: 28px;

  h2 {
    font-size: var(--app-text-3xl);
    font-weight: 600;
    color: var(--td-text-color-primary);
    margin: 0 0 8px 0;
  }

  .section-description {
    font-size: var(--app-text-base);
    color: var(--td-text-color-secondary);
    margin: 0;
    line-height: 1.6;
  }
}

.ds-list-loading {
  min-height: 120px;
}

.empty-state {
  padding: 32px 0;
}

.ds-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(min(100%, 340px), 1fr));
  gap: 16px;
  min-width: 0;
  align-items: stretch;

  .ds-card--add {
    width: 100%;
    height: 100%;
  }
}

.ds-card {
  box-sizing: border-box;
  position: relative;
  display: flex;
  align-items: flex-start;
  gap: 12px;
  padding: 18px;
  .ds-surface-card();
  text-align: left;
  font: inherit;
  color: inherit;
  min-width: 0;

  &--clickable {
    cursor: pointer;
    width: 100%;
    .ds-surface-card--interactive();
  }

  &--add {
    flex-direction: column;
    align-items: center;
    justify-content: center;
    gap: 8px;
    min-height: 140px;
    border-style: dashed;
    background: transparent;
    color: var(--td-text-color-placeholder);
    cursor: pointer;
    width: 100%;

    &:hover,
    &:focus-visible {
      color: var(--td-brand-color);
      border-color: var(--td-brand-color);
      background: color-mix(in srgb, var(--td-brand-color) 6%, transparent);
      box-shadow: none;
    }

    &:focus-visible {
      outline: 2px solid var(--td-brand-color);
      outline-offset: 2px;
    }

    &__icon {
      display: flex;
      align-items: center;
      justify-content: center;
      width: 32px;
      height: 32px;
      border-radius: var(--app-radius-md);
      background: color-mix(in srgb, var(--td-brand-color) 10%, transparent);
      color: var(--td-brand-color);
      font-size: var(--app-text-2xl);
    }

    &__label {
      font-size: var(--app-text-md);
      font-weight: 500;
      line-height: 1.4;
    }

    &__hint {
      color: var(--td-text-color-placeholder);
      font-size: 11px;
      line-height: 1.45;
      text-align: center;
    }
  }

  &--github-bulk {
    color: var(--td-text-color-primary);

    &__icon {
      background: var(--td-bg-color-container);
      box-shadow: inset 0 0 0 1px var(--td-component-stroke);
      color: var(--td-text-color-primary);
    }
  }

  &__badge {
    flex-shrink: 0;
    width: 36px;
    height: 36px;
    border-radius: 9px;
    display: flex;
    align-items: center;
    justify-content: center;
    margin-top: 1px;
    font-size: var(--app-text-lg);
    font-weight: 600;
    letter-spacing: 0.02em;
    background: color-mix(in srgb, var(--td-brand-color) 12%, transparent);
    color: var(--td-text-color-brand);
    overflow: hidden;
  }

  &__body {
    flex: 1;
    min-width: 0;
  }

  &__header {
    display: flex;
    align-items: center;
    gap: 6px;
    min-width: 0;
  }

  &__title {
    flex: 1;
    min-width: 0;
    margin: 0;
    font-size: var(--app-text-base);
    font-weight: 600;
    line-height: 1.4;
    color: var(--td-text-color-primary);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  &__title-button {
    max-width: 100%;
    padding: 0;
    border: 0;
    background: transparent;
    color: inherit;
    font: inherit;
    text-align: left;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    cursor: pointer;
  }

  &__subtitle {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 4px;
    margin: 2px 0 0;
    font-size: var(--app-text-sm);
    line-height: 1.5;
    color: var(--td-text-color-secondary);
    min-width: 0;
    overflow-wrap: anywhere;
  }

  &__status {
    display: inline-flex;
    align-items: center;
    gap: 4px;

    &--active {
      color: var(--td-success-color);
    }

    &--paused {
      color: var(--td-warning-color);
    }

    &--error {
      color: var(--td-error-color);
    }
  }

  &__detail {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 4px;
    margin: 4px 0 0;
    font-size: var(--app-text-sm);
    line-height: 1.45;
    color: var(--td-text-color-placeholder);
    min-width: 0;
    overflow-wrap: anywhere;
  }

  &__sync-result {
    font-weight: 500;
    color: var(--td-text-color-secondary);

    &--success {
      color: var(--td-success-color);
    }

    &--failed {
      color: var(--td-error-color);
    }

    &--running {
      color: var(--td-brand-color);
    }

    &--partial {
      color: var(--td-warning-color);
    }
  }

  &__metric {
    font-size: var(--app-text-xs);
    font-variant-numeric: tabular-nums;
    color: var(--td-text-color-disabled);
  }

  &__health {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 6px 8px;
    min-width: 0;
    margin-top: 8px;
    padding: 6px 8px;
    border: 1px solid var(--td-component-stroke);
    border-radius: 6px;
    background: var(--td-bg-color-secondarycontainer);
    color: var(--td-text-color-secondary);
    font-size: 11px;
    line-height: 1.5;
    text-align: left;

    :deep(.t-button) { margin-left: auto; padding: 0 2px; height: auto; }
  }

  &__health-count { font-variant-numeric: tabular-nums; }

  &__snapshot {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 6px 12px;
    margin-top: 10px;
    color: var(--td-text-color-secondary);
    font-size: var(--app-text-sm);
    :deep(.t-button) { height: auto; min-height: 28px; padding: 2px 4px; }
  }

  &__snapshot-warning { color: var(--td-warning-color); }

  &__quick-actions {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 4px 12px;
    min-width: 0;
    margin-top: 12px;
    padding-top: 10px;
    border-top: 1px solid var(--td-component-stroke);

    :deep(.t-button) {
      height: auto;
      min-height: 28px;
      padding: 2px 4px;
      color: var(--td-brand-color);
    }
  }

  &__sep {
    color: var(--td-text-color-disabled);
    user-select: none;
  }

  &__error {
    display: flex;
    align-items: flex-start;
    gap: 6px;
    min-width: 0;
    margin-top: 8px;
    padding: 8px 10px;
    border-radius: var(--app-radius-sm);
    background: var(--td-error-color-1);
    color: var(--td-error-color);
    font-size: var(--app-text-sm);
    line-height: 1.45;
    text-align: left;

    span {
      min-width: 0;
      overflow-wrap: anywhere;
      word-break: break-word;
    }
  }

  &__quarantine {
    display: flex;
    align-items: center;
    gap: var(--app-space-2);
    width: 100%;
    min-width: 0;
    margin-top: var(--app-space-2);
    padding: var(--app-space-2) var(--app-space-3);
    border: 1px solid var(--td-warning-color-3);
    border-radius: var(--app-radius-sm);
    background: var(--td-warning-color-1);
    color: var(--td-warning-color-7);
    font: inherit;
    font-size: var(--app-text-sm);
    line-height: 1.45;
    text-align: left;
    cursor: pointer;
    transition: background var(--app-motion-fast) ease, border-color var(--app-motion-fast) ease;

    &:hover,
    &:focus-visible {
      background: var(--td-warning-color-2);
      border-color: var(--td-warning-color-4);
    }

    &:focus-visible {
      outline: 2px solid var(--td-warning-color);
      outline-offset: 2px;
    }

    span {
      min-width: 0;
      overflow-wrap: anywhere;
      word-break: break-word;
    }
  }

  &__actions {
    flex-shrink: 0;
    display: flex;
    align-items: center;
    gap: 2px;
    margin-left: auto;
  }

  &__action-btn {
    flex-shrink: 0;
    padding: 2px;
    color: var(--td-text-color-secondary);
    transition: color var(--app-motion-fast) ease;

    &:hover,
    &:focus-visible {
      background: var(--td-bg-color-secondarycontainer);
      color: var(--td-text-color-primary);
    }
  }

}

.ds-status-dot {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: currentColor;
  flex-shrink: 0;
}

.ds-icon-spin {
  animation: wk-spin 1s linear infinite;
}

:deep(.t-dropdown__item.ds-dropdown-delete-item) {
  border-top: 1px solid var(--td-component-stroke);
  margin-top: 4px;
  padding-top: 4px;
}
</style>
