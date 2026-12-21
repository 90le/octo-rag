<template>
  <div ref="viewport" class="child-stream" @scroll="onScroll">
    <div class="child-stream-content">
      <p v-if="task.role" class="child-role">{{ task.role }}</p>
      <p v-if="task.waitReason !== 'product_reply' && (task.status === 'waiting' || task.status === 'needs_attention')" class="child-pending">
        {{ t('teamActivity.pendingHint') }}
      </p>
      <p v-if="!latestAssignment && !failure" role="status">{{ t(collaborationStatusKey(task.status, task.waitReason)) }}</p>
      <p v-if="loading && !messages.length">{{ t('common.loading') }}</p>
      <div v-if="failure" class="child-stream-error" role="alert">
        {{ failure }} <button type="button" @click="refresh">{{ t('common.retry') }}</button>
      </div>
      <template v-for="message in messages" :key="String(message.id)">
        <details v-if="message.role === 'user'" class="child-assignment">
          <summary>
            <span class="child-assignment-label">
              <ChatTimelineIcon class="child-assignment-icon" name="task" />
              {{ t('agentStream.collaboration.assignment') }}
            </span>
            <span v-if="message === latestAssignment" class="child-assignment-status" :class="task.status" role="status">
              <span class="child-assignment-dot" aria-hidden="true" />
              {{ t(collaborationStatusKey(task.status, task.waitReason)) }}
            </span>
            <ChatTimelineIcon class="child-assignment-chevron" name="chevron-right" width="14" height="14" />
          </summary>
          <div class="child-assignment-body">{{ answerText(message.content || '') }}</div>
        </details>
        <AgentStreamDisplay v-else-if="message.role === 'assistant'" :session="displayedAnswer(message)"
          :session-id="task.sessionId" child-view artifacts-in-drawer />
      </template>
    </div>
  </div>
</template>
<script setup lang="ts">
import { computed, type ComputedRef, defineAsyncComponent, nextTick, onMounted, onUnmounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import ChatTimelineIcon from '@/components/ChatTimelineIcon.vue'
import { useChatScrollFollow } from '@/composables/useChatScrollFollow'
import { getMessageList } from '@/api/chat'
import { useStream } from '@/api/chat/streame'
import { isAwaitingInput, isInterruptedTurn, useChatStreamHandler, type ChatMessage } from '@/composables/useChatStreamHandler'
import { parseThinkBlocks } from '@/utils/thinkBlocks'
import { childAnswerView, collaborationStatusKey, isCollaborationTaskActive, type CollaborationTaskView } from '@/utils/collaborationDisplay'
const AgentStreamDisplay = defineAsyncComponent(() => import('./AgentStreamDisplay.vue'))
const props = defineProps<{ task: CollaborationTaskView; active?: boolean }>()
const { t } = useI18n()
const messages = reactive<ChatMessage[]>([])
const answerText = (text: string) => parseThinkBlocks(text).answer
// A live token should not project or re-render every earlier child reply.
const answers = new WeakMap<ChatMessage, ComputedRef<ChatMessage>>()
function displayedAnswer(message: ChatMessage) {
  let view = answers.get(message)
  if (!view) {
    view = computed(() => childAnswerView(message, answerText))
    answers.set(message, view)
  }
  return view.value
}
const latestAssignment = computed(() => [...messages].reverse().find(message => message.role === 'user'))
const viewport = ref<HTMLElement | null>(null)
const loading = ref(false)
const isReplying = ref(false)
const currentAssistantMessageId = ref('')
const fullContent = ref('')
const failure = ref('')
let closed = false
let refreshing = false
let refreshRequested = false
let retryDelay = 2000
let timer: ReturnType<typeof setTimeout> | undefined
const readingHistory = ref(false)
let historySignature = ''
const scrollFollow = useChatScrollFollow(viewport, readingHistory, computed(() => props.active !== false))
const { onScroll, scrollToBottom } = scrollFollow
let savedScrollTop = 0
watch(() => props.active, active => {
  if (active === false) savedScrollTop = viewport.value?.scrollTop || 0
  else void nextTick(() => {
    if (viewport.value) {
      viewport.value.scrollTop = readingHistory.value ? savedScrollTop : viewport.value.scrollHeight
      scrollFollow.rememberPosition()
    }
  })
})
const stream = useStream()
const handler = useChatStreamHandler({ messagesList: messages, loading, isReplying,
  currentAssistantMessageId, fullContent, isAgentStreamSession: () => true, scrollToBottom,
  preserveIncompleteStreamReactive: true })
stream.onChunk(data => { if (!closed) handler.processStreamChunk(data) })
async function refresh() {
  if (closed || refreshing || stream.isStreaming.value) return
  clearTimeout(timer)
  refreshing = true
  let denied = false
  loading.value = true
  try {
    const response = await getMessageList({ session_id: props.task.sessionId, limit: 100, created_at: '' })
    if (closed) return
    const rows = (response?.data || []) as ChatMessage[]
    const signature = JSON.stringify(rows)
    if (signature !== historySignature) {
      messages.splice(0)
      await handler.handleMsgList(rows)
      historySignature = signature
    }
    failure.value = ''
    // Suspended messages are settled for rendering, but may resume on the same
    // message ID. Never mistake that presentation flag for a terminal task.
    const latest = [...messages].reverse().find(m => m.role === 'assistant')
    const waiting = isAwaitingInput(latest)
    const pending = latest && !isInterruptedTurn(latest) && (!latest.is_completed || waiting) ? latest : undefined
    if (pending && isCollaborationTaskActive(props.task.status) && (!waiting || props.task.status === 'running')) {
      currentAssistantMessageId.value = String(pending.id)
      if (waiting) handler.prepareResumedMessage(pending, String(pending.pending_prompt?.id || ''))
      await stream.startStream({ session_id: props.task.sessionId, query: String(pending.id),
        method: 'GET', url: '/api/v1/sessions/continue-stream' })
      if (!closed && stream.error.value) failure.value = t('teamActivity.loadError')
    }
  } catch (error: unknown) {
    denied = [401, 403, 404].includes(Number((error as { status?: number })?.status))
    if (denied) {
      messages.splice(0)
      historySignature = ''
    }
    if (!closed) failure.value = t(denied ? 'teamActivity.denied' : 'teamActivity.loadError')
  } finally {
    refreshing = false
    loading.value = false
    // A suspended child resumes via its parent status. Disconnected active
    // runs retry with backoff instead of polling a failing service in a loop.
    if (!failure.value) retryDelay = 2000
    const poll = isCollaborationTaskActive(props.task.status) && props.task.status !== 'waiting'
    if (!closed && !denied && (refreshRequested || poll)) {
      timer = setTimeout(refresh, refreshRequested ? 0 : retryDelay)
      if (failure.value) retryDelay = Math.min(30_000, retryDelay * 2)
    }
    refreshRequested = false
  }
}
watch(() => props.task.status, status => {
  if (refreshing) {
    refreshRequested = true
    if (stream.isStreaming.value && !isCollaborationTaskActive(status)) stream.stopStream()
  } else if (!stream.isStreaming.value) void refresh()
})
onMounted(refresh)
onUnmounted(() => { closed = true; clearTimeout(timer); stream.stopStream() })
</script>
<style scoped lang="less">
@import '../../../components/css/chat-scrollbar.less';
@import (reference) '@/components/css/chat-timeline-theme.less';
.child-stream { .chat-timeline-theme(); height: 100%; box-sizing: border-box; overflow-y: auto; overscroll-behavior-y: contain; padding: 18px 16px 24px; font-size: var(--app-text-base); .chat-scrollbar(); }
.child-assignment {
  margin: 0 0 16px;
  border-radius: var(--app-radius-md);
  background: color-mix(in srgb, var(--td-text-color-primary) 3%, transparent);
}
.child-assignment summary {
  display: flex;
  align-items: center;
  gap: 12px;
  min-height: 36px;
  padding: 6px 10px;
  box-sizing: border-box;
  border-radius: var(--app-radius-md);
  color: var(--agent-step-color);
  font-size: var(--agent-step-text-size, 14px);
  line-height: 1.55;
  list-style: none;
  cursor: pointer;
  transition: color var(--app-motion-fast) ease;
}
.child-assignment summary::-webkit-details-marker { display: none; }
.child-assignment summary:hover, .child-assignment[open] summary { color: var(--td-text-color-primary); }
.child-assignment summary:focus-visible { outline: 2px solid var(--td-brand-color); outline-offset: 2px; }
.child-assignment-label { display: inline-flex; align-items: center; gap: 12px; min-width: 0; }
.child-assignment-icon { flex-shrink: 0; color: inherit; }
.child-assignment-chevron { margin-left: auto; flex-shrink: 0; color: var(--td-text-color-placeholder); transition: transform var(--app-motion-fast) ease; }
.child-assignment[open] .child-assignment-chevron { transform: rotate(90deg); }
.child-assignment-status { display: inline-flex; align-items: center; gap: 6px; flex-shrink: 0; color: var(--td-text-color-placeholder); font-size: var(--agent-step-summary-size, 13px); }
.child-assignment-dot { width: 6px; height: 6px; border-radius: 50%; background: currentColor; }
.child-assignment-status.running { color: var(--td-brand-color); }
.child-assignment-status.running .child-assignment-dot { animation: child-assignment-pulse 1.6s ease-out infinite; }
.child-assignment-status.waiting, .child-assignment-status.paused, .child-assignment-status.needs_attention { color: var(--td-warning-color); }
.child-assignment-status.failed, .child-assignment-status.timed_out { color: var(--td-error-color); }
.child-assignment-body {
  margin: 0;
  padding: 2px 12px 12px 40px;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  color: var(--td-text-color-secondary);
  font-size: var(--agent-step-summary-size, 13px);
  line-height: 1.7;
}
@keyframes child-assignment-pulse {
  0% { box-shadow: 0 0 0 0 color-mix(in srgb, var(--td-brand-color) 45%, transparent); }
  100% { box-shadow: 0 0 0 6px transparent; }
}
@media (prefers-reduced-motion: reduce) {
  .child-assignment-chevron, .child-assignment summary { transition: none; }
  .child-assignment-status.running .child-assignment-dot { animation: none; }
}
.child-role, .child-pending { margin: 0 0 12px; overflow-wrap: anywhere; color: var(--td-text-color-secondary); }
.child-pending { color: var(--td-warning-color); }
.child-stream-error { color: var(--td-error-color); margin: 12px 0; }
</style>
