<template>
  <section class="generation-panel">
    <div class="generation-tools">
      <t-button theme="primary" :disabled="!retryable.length" :loading="saving"
        @click="retry(retryable)">
        {{ t(key + 'recoverBatch', { count: retryable.length }) }}
      </t-button>
      <t-button variant="outline" :disabled="saving || loading" @click="load()">
        {{ t(key + 'refresh') }}
      </t-button>
    </div>
    <p class="generation-description">{{ t(key + 'scope') }}</p>
    <div v-if="tasks.length" class="generation-summary">
      <t-tag v-if="statusCounts.running > 0" theme="primary" variant="light" size="small">
        {{ t(key + 'summaryRunning', { count: statusCounts.running }) }}
      </t-tag>
      <t-tag v-if="statusCounts.queued > 0" theme="default" variant="light" size="small">
        {{ t(key + 'summaryQueued', { count: statusCounts.queued }) }}
      </t-tag>
      <t-tag v-if="statusCounts.stalled > 0" theme="warning" variant="light" size="small">
        {{ t(key + 'summaryStalled', { count: statusCounts.stalled }) }}
      </t-tag>
      <t-tag v-if="statusCounts.failed > 0" theme="danger" variant="light" size="small">
        {{ t(key + 'summaryFailed', { count: statusCounts.failed }) }}
      </t-tag>
    </div>
    <p v-if="error" role="alert" class="generation-error">{{ error }}</p>
    <p v-if="notice" role="status">{{ notice }}</p>
    <t-loading :loading="loading && !tasks.length">
      <p v-if="!loading && !error && !tasks.length">{{ t(key + 'empty') }}</p>
      <ul v-else class="generation-list">
        <li v-for="task in sortedTasks" :key="task.knowledge_id" class="generation-row">
          <div class="generation-doc">
            <strong>{{ task.title || task.knowledge_id }}</strong>
            <div v-if="task.status === 'stalled'" class="generation-description">{{ t(key + 'stalledHint') }}</div>
            <div v-if="task.error_code" class="generation-description">{{ t(key + task.error_code) }}</div>
            <div v-if="(task.status === 'running' || task.status === 'stalled') && task.claimed_at"
              class="generation-description">{{ t(key + 'claimedAt', { time: formatTime(task.claimed_at) }) }}</div>
            <div v-else-if="task.status === 'queued' && task.enqueued_at"
              class="generation-description">{{ t(key + 'enqueuedAt', { time: formatTime(task.enqueued_at) }) }}</div>
            <div v-if="task.status === 'failed' && task.failed_at" class="generation-description">
              {{ formatTime(task.failed_at) }}
            </div>
            <div v-if="task.attempts > 0 && (task.status === 'queued' || task.status === 'running' || task.status === 'stalled')"
              class="generation-description">{{ t(key + 'attempted', { count: task.attempts }) }}</div>
          </div>
          <t-tag :theme="tagTheme(task.status)" variant="light">{{ t(key + task.status) }}</t-tag>
          <t-button v-if="task.status === 'failed' || task.status === 'stalled'" size="small" variant="text" theme="primary"
            :disabled="saving" @click="retry([task.knowledge_id])">
            {{ t(key + (task.status === 'stalled' ? 'recover' : 'retry')) }}
          </t-button>
        </li>
      </ul>
    </t-loading>
    <div v-if="history.length || nextCursor" class="generation-tools generation-pagination">
      <t-button variant="outline" :disabled="!history.length || loading || saving" @click="previous">
        {{ t(key + 'previous') }}
      </t-button>
      <t-button variant="outline" :disabled="!nextCursor || loading || saving" @click="next">
        {{ t(key + 'next') }}
      </t-button>
    </div>
  </section>
</template>

<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { taskReader, taskTag } from '../../../utils/taskPresentation'
import { listWikiGenerationTasks, retryWikiGenerationTasks, type WikiGenerationTask } from '@/api/wiki'

const props = defineProps<{ kbId: string; visible: boolean }>()
const emit = defineEmits<{ queued: []; published: [] }>()
const { t, locale } = useI18n()
const key = 'knowledgeEditor.wikiBrowser.generation.'
const tasks = ref<WikiGenerationTask[]>([])
const loading = ref(false)
const saving = ref(false)
const error = ref('')
const notice = ref('')
const cursor = ref('')
const nextCursor = ref('')
const history = ref<string[]>([])
const retryable = computed(() => tasks.value
  .filter(task => task.status === 'failed' || task.status === 'stalled')
  .slice(0, 20).map(task => task.knowledge_id))

const statusOrder: Record<WikiGenerationTask['status'], number> = {
  running: 0,
  stalled: 1,
  queued: 2,
  failed: 3,
  unavailable: 4,
  published: 5,
}
const sortedTasks = computed(() => [...tasks.value].sort((a, b) =>
  (statusOrder[a.status] ?? 9) - (statusOrder[b.status] ?? 9),
))
const statusCounts = computed(() => ({
  running: tasks.value.filter(task => task.status === 'running').length,
  queued: tasks.value.filter(task => task.status === 'queued').length,
  stalled: tasks.value.filter(task => task.status === 'stalled').length,
  failed: tasks.value.filter(task => task.status === 'failed').length,
}))
const tagTheme = taskTag
const reader = taskReader<Awaited<ReturnType<typeof listWikiGenerationTasks>>>()

let revision = 0
let scopeVersion = 0
let timer: ReturnType<typeof setTimeout> | undefined

function formatTime(value: string) {
  return new Intl.DateTimeFormat(locale.value, { dateStyle: 'short', timeStyle: 'short' }).format(new Date(value))
}

function schedulePoll() {
  clearTimeout(timer)
  if (props.visible && tasks.value.some(task => task.status === 'queued' || task.status === 'running' || task.status === 'stalled')) {
    timer = setTimeout(() => void load(), 5000)
  }
}

async function load(target = cursor.value): Promise<boolean> {
  clearTimeout(timer)
  const request = ++revision
  loading.value = true
  try {
    const { data } = await reader.read(target, () => listWikiGenerationTasks(props.kbId, target))
    if (request !== revision) return false
    error.value = ''
    const active = new Set(tasks.value.filter(task => task.status === 'queued' || task.status === 'running')
      .map(task => task.knowledge_id))
    tasks.value = data.tasks
    nextCursor.value = data.next_cursor || ''
    cursor.value = target
    if (tasks.value.some(task => task.status === 'published' && active.has(task.knowledge_id))) emit('published')
    return true
  } catch (cause) {
    if (request !== revision) return false
    if ([401, 403, 404].includes((cause as { status?: number })?.status ?? 0)) resetScope()
    error.value = t(key + 'loadError')
    return false
  } finally {
    if (request === revision) {
      loading.value = false
      schedulePoll()
    }
  }
}

async function retry(ids: string[]) {
  if (!props.visible || loading.value || saving.value || !ids.length) return
  const version = scopeVersion
  saving.value = true
  clearTimeout(timer)
  revision++
  reader.invalidate()
  error.value = ''
  notice.value = ''
  try {
    const { data } = await retryWikiGenerationTasks(props.kbId, ids)
    if (!props.visible || version !== scopeVersion) return
    notice.value = t(key + 'queuedNotice', { count: data.queued.length, skipped: data.skipped })
    if (data.dispatch_pending) notice.value += ' ' + t(key + 'dispatchPending')
    if (data.queued.length) emit('queued')
    await load()
  } catch (cause) {
    if (!props.visible || version !== scopeVersion) return
    const status = (cause as { status?: number })?.status
    error.value = t(key + (status === 503 ? 'modelError' : 'retryError'))
    schedulePoll()
  } finally {
    if (version === scopeVersion) saving.value = false
  }
}

async function previous() {
  const target = history.value.at(-1)
  if (target !== undefined && await load(target)) history.value.pop()
}

async function next() {
  const current = cursor.value
  if (nextCursor.value && await load(nextCursor.value)) history.value.push(current)
}

function resetScope() {
  scopeVersion++; revision++; reader.invalidate(); clearTimeout(timer)
  loading.value = saving.value = false
  error.value = notice.value = cursor.value = nextCursor.value = ''
  tasks.value = []; history.value = []
}
watch([() => props.visible, () => props.kbId], ([open]) => {
  resetScope()
  if (open) void load()
}, { immediate: true })
onUnmounted(resetScope)
</script>

<style scoped>
.generation-panel { padding-top: 16px; }
.generation-tools { display: flex; flex-wrap: wrap; gap: 8px; }
.generation-summary { display: flex; flex-wrap: wrap; gap: 6px; margin: 8px 0; }
.generation-description { color: var(--td-text-color-secondary); font-size: 13px; }
.generation-error { color: var(--td-error-color); }
.generation-list { list-style: none; padding: 0; margin: 12px 0; }
.generation-row {
  display: flex;
  align-items: center;
  min-height: 48px;
  gap: 8px;
  padding: 8px 0;
  border-bottom: 1px solid var(--td-component-stroke);
}
.generation-doc { min-width: 0; flex: 1; overflow-wrap: anywhere; }
.generation-pagination { justify-content: flex-end; }
</style>
