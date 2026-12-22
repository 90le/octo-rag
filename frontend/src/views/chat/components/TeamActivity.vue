<template>
  <section class="team-activity" :aria-label="t('teamActivity.title')">
    <button type="button" class="team-toggle" :aria-expanded="expanded" :disabled="busy === 'write' || !!editing || !!groupDraft"
      @click="emit('update:expanded', !expanded)">
      <ChatTimelineIcon name="agent" />
      <span class="team-heading">
        <strong>{{ t('teamActivity.title') }}</strong>
        <template v-if="!denied">
          <span class="team-counter" role="status" aria-atomic="true">{{ t('teamActivity.finished', summary) }}</span>
          <span v-if="summary.pending" class="team-pending">{{ t('teamActivity.pending', { count: summary.pending }) }}</span>
          <span v-if="summary.failed" class="team-failed">{{ t('teamActivity.failed', { count: summary.failed }) }}</span>
          <span v-if="!expanded">{{ phase }}</span>
          <span v-if="collecting">{{ t('agent.artifactDrawer.collecting') }}</span>
          <span v-if="fileCount">{{ t('teamActivity.files', { count: fileCount }) }}</span>
        </template>
        <span v-else-if="!expanded" class="team-notice">{{ t('teamActivity.denied') }}</span>
      </span>
      <ChatTimelineIcon :name="expanded ? 'chevron-down' : 'chevron-right'" width="14" height="14" />
    </button>
    <div v-if="!denied" class="team-track" aria-hidden="true">
      <span v-for="task in tasks" :key="task.id" :class="task.status" />
    </div>
    <div v-if="expanded" class="team-body">
      <div class="team-root">
        <ChatTimelineIcon name="agent" />
        <strong>{{ t('teamActivity.parent') }}</strong>
        <span v-if="!denied" role="status">{{ phase }}</span>
        <button v-if="canRevise" ref="goalButton" class="team-action" type="button"
          :disabled="!!busy || !!editing || !!groupDraft" @click="startGroup('goal')">
          {{ t('teamActivity.revise') }}
        </button>
        <button v-if="canCancel" ref="cancelButton" class="team-action" type="button"
          :disabled="!!busy || !!editing || !!groupDraft" @click="startGroup('cancel')">
          {{ t('teamActivity.cancelGroup') }}
        </button>
        <button class="team-action team-refresh" type="button" :disabled="!!busy || !!groupDraft" @click="refresh">
          {{ busy === 'read' ? t('teamActivity.syncing') : busy ? t('common.loading') : t('teamActivity.refresh') }}
        </button>
      </div>
      <template v-if="!denied">
        <p v-for="reason in incidents" :key="reason.label" class="team-failed">
          {{ t('teamActivity.' + reason.label) }} {{ t('teamActivity.failure.' + reason.code) }}
        </p>
      </template>
      <p v-if="notice" role="alert" class="team-notice">{{ t('teamActivity.' + notice) }}</p>
      <div v-if="!denied && groupDraft" class="team-draft" @keydown.stop @keydown.esc="busy !== 'write' && dismissGroup()">
        <template v-if="groupDraft.kind === 'goal'">
          <label>
            <strong>{{ t('teamActivity.newGoal') }}</strong>
            <textarea v-focus v-model="draft" rows="3" :disabled="!!busy" :aria-invalid="size > MAX_TAKEOVER_BYTES" />
          </label>
          <p>{{ t('teamActivity.keepHint') }}</p>
          <div v-if="keepable.length" class="team-options">
            <label v-for="task in keepable" :key="task.run_id">
              <input v-model="keep" type="checkbox" :value="task.id" :disabled="!!busy" />
              {{ task.display_name || task.name || t('agentStream.collaboration.unnamed') }}
            </label>
          </div>
          <p v-if="!keep.length" class="team-pending" role="status">{{ t('teamActivity.keepNone') }}</p>
          <label>
            <input v-model="noFiles" type="checkbox" :disabled="!!busy || requiresText" />
            {{ t('teamActivity.noFiles') }}
          </label>
        </template>
        <p v-else role="alert">{{ t('teamActivity.cancelHint') }}</p>
        <div class="team-controls">
          <span v-if="groupDraft.kind === 'goal'" :class="{ 'team-failed': size > MAX_TAKEOVER_BYTES }">
            {{ t('teamActivity.bytes', { used: size, max: MAX_TAKEOVER_BYTES }) }}
          </span>
          <button type="button" class="team-action" :disabled="!!busy" @click="dismissGroup">
            {{ t('common.cancel') }}
          </button>
          <button type="button" class="team-action" :disabled="!canConfirm" @click="confirmGroup">
            {{ groupDraft.kind === 'cancel' ? t('teamActivity.confirmCancel') : t('teamActivity.saveGoal') }}
          </button>
        </div>
      </div>
      <ul v-if="!denied" class="team-branches" :aria-label="t('teamActivity.graph')" :aria-busy="!!busy">
        <li v-for="task in tasks" :key="task.id" class="team-node">
          <CollaborationTasks :task="task" :motion-paused="parentDone" :disabled="!details.has(task.id) || !!busy"
            :tool-label="toolLabel" @open="emit('open', $event)" />
          <p v-if="task.role" class="team-role">{{ task.role }}</p>
          <p v-if="errorCodes.has(task.id)" class="team-failed">
            {{ t('teamActivity.failure.' + errorCodes.get(task.id)) }}
          </p>
          <p v-if="!parentDone && task.waitReason !== 'product_reply' && (task.status === 'waiting' || task.status === 'needs_attention')" class="team-pending">
            <button v-if="canFocus(task.id)" type="button" class="team-action" @click="focusPending(task.id)">
              {{ t('teamActivity.review') }}
            </button>
            <span v-else>{{ t('teamActivity.pendingHint') }}</span>
          </p>
          <p v-if="admin && usageByTask.has(task.id)" class="team-usage">{{ usageByTask.get(task.id) }}</p>
          <div v-if="editing?.id === task.id" class="team-draft" @keydown.stop @keydown.esc="busy !== 'write' && dismissDraft()">
            <label>
              {{ t('teamActivity.takeoverHint') }}
              <textarea v-focus v-model="draft" rows="4"
                :disabled="busy === 'write'" :aria-invalid="size > MAX_TAKEOVER_BYTES" />
            </label>
            <div class="team-controls">
              <span :class="{ 'team-failed': size > MAX_TAKEOVER_BYTES }">
                {{ t('teamActivity.bytes', { used: size, max: MAX_TAKEOVER_BYTES }) }}
              </span>
              <button type="button" class="team-action" :disabled="busy === 'write'" @click="dismissDraft">
                {{ t('common.cancel') }}
              </button>
              <button type="button" class="team-action" :disabled="!canSubmit" @click="perform(task.id, 'takeover')">
                {{ t('teamActivity.submit') }}
              </button>
            </div>
          </div>
          <div v-else-if="actionsFor(task.id).length" class="team-controls">
            <button v-for="action in actionsFor(task.id)" :key="action" type="button" class="team-action"
              :ref="el => { if (action === 'takeover') rememberButton(task.id, el) }"
              :aria-label="(task.displayName || t('agentStream.collaboration.unnamed')) + ' · ' + t('teamActivity.action.' + action)"
              :disabled="!!busy || !!editing || !!groupDraft" @click="action === 'takeover' ? startDraft(task.id) : perform(task.id, action)">
              {{ t('teamActivity.action.' + action) }}
            </button>
          </div>
        </li>
      </ul>
      <p v-if="!denied && admin && totals.measured" class="team-usage team-total">
        {{ t('teamActivity.total', { tokens: number.format(totals.tokens), measured: totals.measured, total: tasks.length }) }}
        <span v-if="totals.priced"> · {{ t('teamActivity.cost', { cost: formatCosts(totals.costs) }) }}</span>
        <span v-if="totals.priced < totals.measured"> · {{ t('teamActivity.partialCost') }}</span>
      </p>
    </div>
  </section>
</template>
<script setup lang="ts">
import { computed, nextTick, ref, watch, type Directive } from 'vue'
import { useI18n } from 'vue-i18n'
import type { CollaborationStatus } from '@/api/chat/streamTypes'
import ChatTimelineIcon from '@/components/ChatTimelineIcon.vue'
import { usePromptDock } from '@/composables/usePromptDock'
import { useTeamActivity, type TeamActivityScope } from '../../../composables/useTeamActivity'
import { collaborationTasks, type CollaborationTaskView } from '@/utils/collaborationDisplay'
import { MAX_TAKEOVER_BYTES, teamSummary, usageTotals } from '@/utils/teamActivity'
import CollaborationTasks from './CollaborationTasks.vue'

const props = defineProps<TeamActivityScope & { toolLabel: (name: string) => string; fileCount?: number; collecting?: boolean }>()
const emit = defineEmits<{
  open: [task: CollaborationTaskView]
  status: [snapshot: CollaborationStatus]
  denied: []
  'update:expanded': [expanded: boolean]
}>()
const { t, locale } = useI18n()
const tasks = computed(() => collaborationTasks(props.snapshot))
const summary = computed(() => teamSummary(props.snapshot, props.parentDone))
const phase = computed(() => t('teamActivity.phase.' + summary.value.phase))
const { busy, notice, details, actionsFor, editing, draft, size, canSubmit, startDraft, cancelDraft, perform, refresh,
  canCancel, canRevise, canConfirm, groupDraft, keep, noFiles, requiresText, keepable, incidents, errorCodes, startGroup, confirmGroup,
} = useTeamActivity(props, status => emit('status', status))
const goalButton = ref<HTMLButtonElement>()
const cancelButton = ref<HTMLButtonElement>()
async function dismissGroup() {
  const button = groupDraft.value?.kind === 'cancel' ? cancelButton : goalButton
  cancelDraft()
  await nextTick()
  button.value?.focus()
}
const denied = computed(() => notice.value === 'denied')
watch(denied, value => { if (value) emit('denied') }, { flush: 'sync' })
const vFocus: Directive<HTMLTextAreaElement> = { mounted: element => element.focus() }
const takeoverButtons = new Map<string, HTMLButtonElement>()
function rememberButton(id: string, element: unknown) {
  if (element instanceof HTMLButtonElement) takeoverButtons.set(id, element)
  else takeoverButtons.delete(id)
}
async function dismissDraft() {
  const id = editing.value?.id
  cancelDraft()
  await nextTick()
  if (id) takeoverButtons.get(id)?.focus()
}

const dock = usePromptDock()
function pendingId(id: string) {
  return props.snapshot.tasks.find(task => task.id === id)?.prompt_id || ''
}
function canFocus(id: string) {
  return !props.parentDone && !busy.value && details.value.has(id) && !!dock?.isDocked(pendingId(id))
}
function focusPending(id: string) {
  if (canFocus(id)) dock?.focus(pendingId(id))
}

const number = computed(() => new Intl.NumberFormat(locale.value))
const totals = computed(() => usageTotals(Array.from(details.value.values(), detail => detail.usage)))
function formatCosts(costs: Map<string, number>) {
  return Array.from(costs, ([currency, amount]) => new Intl.NumberFormat(locale.value, {
    style: 'currency', currency, currencyDisplay: 'code', maximumFractionDigits: 8,
  }).format(amount)).join(' + ')
}
const usageByTask = computed(() => {
  const labels = new Map<string, string>()
  for (const [id, { usage }] of details.value) {
    if (!usage) continue
    const cost = formatCosts(usageTotals([usage]).costs)
    const label = t('teamActivity.usage', {
      tokens: number.value.format(usage.total_tokens),
      input: number.value.format(usage.prompt_tokens),
      output: number.value.format(usage.completion_tokens),
    })
    labels.set(id, cost ? label + ' · ' + t('teamActivity.cost', { cost }) : label)
  }
  return labels
})
</script>
<style scoped lang="less">
.team-activity {
  --team-line: var(--td-component-stroke);
  min-width: 0;
  margin-block: 6px 12px;
  color: var(--td-text-color-secondary);
  font-size: var(--agent-step-summary-size, 13px);
  line-height: 1.6;
  overflow-wrap: anywhere;
  strong { font-weight: 600; color: var(--td-text-color-primary); }
  button { cursor: pointer; font: inherit; }
  button:disabled { cursor: default; opacity: .6; }
  button:focus-visible, textarea:focus-visible { outline: 2px solid var(--td-brand-color); outline-offset: 2px; }
  p { margin: 4px 0 0; }
}
.team-toggle, .team-heading, .team-root, .team-controls {
  display: flex;
  align-items: center;
  gap: 4px 10px;
  flex-wrap: wrap;
  text-align: start;
}
.team-toggle {
  width: 100%;
  min-height: 34px;
  border: 0;
  padding: 4px 0;
  background: transparent;
  color: inherit;
  flex-wrap: nowrap;
  &:hover strong { color: var(--td-brand-color); }
}
.team-heading { flex: 1; min-width: 0; }
.team-pending { color: var(--td-warning-color); }
.team-failed, .team-notice { color: var(--td-error-color); }
.team-track {
  display: flex;
  gap: 3px;
  span { flex: 1; height: 4px; border-radius: var(--app-radius-pill); background: var(--td-bg-color-component); }
  .running { background: var(--td-brand-color); }
  .succeeded, .taken_over { background: var(--td-success-color); }
  .waiting, .paused, .needs_attention { background: var(--td-warning-color); }
  .failed, .timed_out, .interrupted { background: var(--td-error-color); }
}
.team-body { padding: 10px 0 4px; }
.team-root { min-height: 30px; }
.team-action {
  min-height: 28px;
  border: 1px solid var(--team-line);
  border-radius: var(--app-radius-sm, 6px);
  background: transparent;
  padding: 2px 10px;
  color: var(--td-brand-color);
  &:hover:not(:disabled) { background: var(--td-brand-color-light); border-color: currentColor; }
}
.team-refresh { margin-inline-start: auto; }
.team-branches { list-style: none; padding: 0; margin: 0 0 0 8px; }
.team-node {
  position: relative;
  padding: 12px 0 6px 24px;
  min-width: 0;
  &::before, &::after {
    position: absolute;
    left: 0;
    content: '';
    pointer-events: none;
  }
  &::before {
    top: 0;
    width: 17px;
    height: 24px;
    border-bottom-left-radius: var(--app-radius-md);
    border-left: 1px solid var(--team-line);
    border-bottom: 1px solid var(--team-line);
  }
  &:not(:last-child)::after { top: 16px; bottom: 0; border-left: 1px solid var(--team-line); }
  :deep(.child-task-row) { min-height: 28px; }
  :deep(.child-task-activity) { white-space: normal; text-align: right; margin-inline-start: auto; }
  :deep(.child-task-chevron) { opacity: 1; }
  :deep(.child-task-name) { white-space: normal; overflow-wrap: anywhere; }
}
.team-role { white-space: pre-line; }
.team-controls { margin-top: 6px; gap: 6px; }
.team-draft {
  padding-top: 8px;
  textarea {
    display: block;
    box-sizing: border-box;
    width: 100%;
    margin-top: 6px;
    resize: vertical;
    font: inherit;
    padding: 8px;
    color: var(--td-text-color-primary);
    background: var(--td-bg-color-container);
    border: 1px solid var(--team-line);
    border-radius: var(--app-radius-sm, 6px);
  }
  .team-options { display: flex; gap: 6px 14px; flex-wrap: wrap; margin-block: 8px; }
  .team-controls { justify-content: end; }
  span { margin-inline-end: auto; }
}
.team-usage { font-variant-numeric: tabular-nums; }
.team-total { border-top: 1px solid var(--team-line); padding-top: 8px; }
@media (max-width: 640px) {
  .team-action { min-height: 36px; }
  .team-node :deep(.child-task-row) { gap: 8px; min-height: 36px; }
}
</style>
