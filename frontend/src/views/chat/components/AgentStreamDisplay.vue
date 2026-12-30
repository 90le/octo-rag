<template>
  <div ref="rootElement" class="agent-stream-display" :class="{ 'is-embedded': embeddedMode, 'is-rag-mode': ragMode, 'is-steer-prefix': session?.steerForked }">

    <t-drawer v-if="selectedChild && !childAgentTabs && canInspectTeam" attach="body" :close-btn="true" :z-index="2000" :visible="true" :header="selectedChild.displayName" size="min(680px, 95vw)" :footer="false" @close="selectedChildId = ''">
      <ChildAgentStream :key="selectedChild.id + ':' + selectedChild.runId" :task="selectedChild" />
    </t-drawer>

    <TeamActivity v-if="hasTeamPanel && sessionId && session.collaborationStatus"
      :key="teamScope" v-model:expanded="teamExpanded" :session-id="sessionId" :snapshot="session.collaborationStatus"
      :admin="authStore.hasRole('admin')" :parent-done="isConversationDone" :tool-label="localizedToolName"
      :file-count="artifactCount" :collecting="artifactsCollecting"
      @open="openChildTask" @status="applyTeamStatus" @denied="closeTeamDetails" />

    <!-- Collapsed intermediate steps (tree root) -->
    <div v-if="shouldShowCollapsedSteps" class="tree-container">
      <div class="tool-event">
        <div class="action-card tree-root" @click="toggleIntermediateSteps">
          <div class="action-header">
            <div class="action-title">
              <ChatTimelineIcon class="action-title-icon" name="agent" />
              <span class="action-name tree-root-summary" v-html="intermediateStepsSummaryHtml"></span>
              <div class="action-show-icon">
                <ChatTimelineIcon width="14" height="14" :name="showIntermediateSteps ? 'chevron-down' : 'chevron-right'" />
              </div>
            </div>
          </div>
        </div>
      </div>
      <!-- Tree children (intermediate steps) -->
      <div v-if="showIntermediateSteps" class="tree-children">
        <ChatMemoryStep
          v-if="hasMemory"
          :memories="memoryItems"
          :expanded="memoryExpanded"
          :forgetting-id="memoryForgettingId"
          @toggle="toggleMemory"
          @forget="forgetMemory"
        />
        <template v-for="(event, index) in visibleIntermediateEvents" :key="getEventKey(event, index)">
          <div v-if="event && event.type" class="tree-child"
            :class="{ 'tree-child-last': !isSegmentDone && index === visibleIntermediateEvents.length - 1, 'tree-child-progress': event.type === 'child_task' }">
            <div class="tree-branch"></div>
            <div class="tree-child-content">
              <AgentEventRenderer
                :event="event"
                :is-segment-done="isSegmentDone"
                :can-inspect-team="canInspectTeam"
                :read-only="readOnly"
                :embed-auth-props="embedAuthProps"
                :interaction-card-kind="getInteractionCardKind(event)"
                :is-event-expanded="isEventExpanded"
                :is-thinking-active="isThinkingActive"
                :is-live-thinking="isLiveThinking"
                :get-thinking-summary="getThinkingSummary"
                :can-open-tool-references="canOpenToolReferences"
                :has-action-result="hasActionResult"
                :show-page-link-in-step="showPageLinkInStep"
                :show-page-edit-in-step="showPageEditInStep"
                :is-page-read-event="isPageReadEvent"
                :render-markdown-content="renderMarkdownContent"
                @open-child-task="openChildTask"
                @toggle-event="toggleEvent"
                @toggle-thinking="toggleThinking"
                @action-card-click="handleActionCardClick"
                @action-header-click="handleActionHeaderClick"
                @dom-updated="handleEventDomUpdated"
              />
            </div>
          </div>
        </template>
        <div v-if="isConversationDone" class="tree-child tree-child-last agent-step-done">
          <div class="tree-branch"></div>
          <div class="tree-child-content">
            <div class="action-card">
              <div class="action-header no-results">
                <div class="action-title">
                  <ChatTimelineIcon class="action-title-icon" name="check-circle" />
                  <span class="action-name">{{ t(wasUserStopped ? 'input.messages.stopSuccess' : 'common.finish') }}</span>
                </div>
              </div>
            </div>
          </div>
        </div>
      </div>
    </div>

    <!-- Event Stream (non-tree mode: before answer starts, or answer events) -->
    <div v-if="displayEvents.length > 0 || showMemoryRow || showAgentActivityIndicator || childActivity"
      class="streaming-steps-container" :class="{
        'is-streaming-timeline': showStreamingTimeline
      }">
      <ChatMemoryStep
        v-if="showMemoryRow"
        class="event-item"
        :memories="memoryItems"
        :expanded="memoryExpanded"
        :is-last="memoryIsLast"
        :forgetting-id="memoryForgettingId"
        @toggle="toggleMemory"
        @forget="forgetMemory"
      />
      <div v-if="earlierStepsCount > 0" class="event-item tree-child earlier-steps-node">
        <div class="tree-branch"></div>
        <div class="tree-child-content">
          <div class="action-card">
            <div class="action-header" role="button" tabindex="0" :aria-expanded="earlierStepsExpanded"
              @click="earlierStepsExpanded = !earlierStepsExpanded"
              @keydown.enter.prevent="earlierStepsExpanded = !earlierStepsExpanded"
              @keydown.space.prevent="earlierStepsExpanded = !earlierStepsExpanded">
              <div class="action-title">
                <ChatTimelineIcon class="action-title-icon" name="ellipsis" />
                <span class="action-name">{{ t('agent.earlierSteps', { count: earlierStepsCount }) }}</span>
                <div class="action-show-icon">
                  <ChatTimelineIcon width="14" height="14" :name="earlierStepsExpanded ? 'chevron-down' : 'chevron-right'" />
                </div>
              </div>
            </div>
          </div>
        </div>
      </div>
      <template v-for="(event, index) in timelineEvents" :key="getEventKey(event, index)">
        <div v-if="event && event.type && !foldedStepKeys.has(getEventKey(event, index))" class="event-item" :class="{
          'event-answer': event.type === 'answer',
          'tree-child': isStreamingTimelineEvent(event),
          'tree-child-progress': event.type === 'child_task',
          'tree-child-last': isStreamingTimelineEvent(event) && !showAgentActivityIndicator && !childActivity && index === lastStreamingTimelineEventIndex
        }">
          <div v-if="isStreamingTimelineEvent(event)" class="tree-branch"></div>
          <div :class="{ 'tree-child-content': isStreamingTimelineEvent(event) }">
            <!-- Answer Event -->
            <div v-if="event.type === 'answer' && (event.done || (event.content && event.content.trim()))"
              class="answer-event">
              <div v-if="event.content && event.content.trim()" class="answer-content markdown-content">
                <MarkdownBlockList
                  v-if="event === activeAnswerEventRef"
                  :blocks="answerBlocks"
                  :tail-html="answerTailHtml"
                />
                <div v-else v-stable-html="renderAnswerContent(event.content)"></div>
              </div>
              <div v-if="event === pinnedAnswerEvent && (pinnedPageLinks.length > 0 || pinnedPageEdits.length > 0)"
                class="answer-page-links">
                <OpenPageCard v-for="link in pinnedPageLinks" :key="link.tool_call_id" :link="link.tool_data" />
                <PageEditCard v-for="edit in pinnedPageEdits" :key="edit.tool_call_id" :fill="edit.tool_data"
                  :tool-call-id="edit.tool_call_id" />
              </div>
              <AgentAnswerToolbar
                v-if="answerFullyRendered && event.done && event.content && event.content.trim()"
                :session="session"
                :session-id="sessionId"
                :can-fork="canFork"
                :can-rewind="canRewind"
                :fork-tooltip="forkTooltip"
                :rewind-tooltip="rewindTooltip"
                :embedded-mode="embeddedMode"
                :read-only="readOnly"
                :has-artifacts="hasArtifacts"
                :artifacts-collecting="artifactsCollecting"
                :artifact-button-collecting="artifactButtonCollecting"
                :artifact-arrived="artifactArrived"
                :artifact-count="artifactCount"
                :is-fallback="event.is_fallback"
                :is-truncated="event.truncated"
                :show-request-info="showRequestInfo"
                :is-conversation-done="isConversationDone"
                :follow-up-loading="followUpLoading"
                @fork="emitFork"
                @rewind="emitRewind"
                @copy="handleCopyAnswer(event)"
                @add-to-knowledge="handleAddToKnowledge(event)"
                @open-artifacts="openArtifactDrawer()"
                @artifact-arrive-end="onArtifactArriveEnd"
              />
            </div>
            <AgentEventRenderer
              v-else-if="event.type !== 'answer'"
              :event="event"
              :is-segment-done="isSegmentDone"
              :can-inspect-team="canInspectTeam"
              :read-only="readOnly"
              :embed-auth-props="embedAuthProps"
              :interaction-card-kind="getInteractionCardKind(event)"
              :is-event-expanded="isEventExpanded"
              :is-thinking-active="isThinkingActive"
              :is-live-thinking="isLiveThinking"
              :get-thinking-summary="getThinkingSummary"
              :can-open-tool-references="canOpenToolReferences"
              :has-action-result="hasActionResult"
              :show-page-link-in-step="showPageLinkInStep"
              :show-page-edit-in-step="showPageEditInStep"
              :is-page-read-event="isPageReadEvent"
              :render-markdown-content="renderMarkdownContent"
              @open-child-task="openChildTask"
              @toggle-event="toggleEvent"
              @toggle-thinking="toggleThinking"
              @action-card-click="handleActionCardClick"
              @action-header-click="handleActionHeaderClick"
              @dom-updated="handleEventDomUpdated"
            />
          </div>
        </div>
      </template>
      <div v-if="showRequestInfo && isConversationDone && !hasDoneAnswerContent" class="answer-toolbar">
        <ChatRequestInfoButton :session="session" :session-id="sessionId" />
      </div>
      <!-- One live tail node shares the timeline trunk, icon alignment and shimmer. -->
      <div v-if="showAgentActivityIndicator || childActivity" class="tree-child tree-child-last streaming-loading-node" role="status" aria-live="polite">
        <div class="tree-branch"></div>
        <div class="tree-child-content">
          <div class="action-card action-pending">
            <div class="action-header no-results">
              <div class="action-title">
                <ChatTimelineIcon class="action-title-icon" name="lightbulb" :active="!isSegmentDone" />
                <span class="action-name">{{ t(childActivity === 'approval' ? 'agentStream.collaboration.status.waiting' : childActivity ? 'agentStream.collaboration.waiting' : 'chat.thinkingAlt') }}</span>
              </div>
            </div>
          </div>
        </div>
      </div>
    </div>

  </div>
  <!-- 引用 hover 浮层（与历史消息共用同一组件） -->
  <ChatCitationFloat :float="citationFloat" :on-enter="cancelCitationClose" :on-leave="scheduleCitationClose" />

  <!-- Image Preview -->
  <picturePreview v-if="imagePreviewVisible" :reviewImg="imagePreviewVisible" :reviewUrl="imagePreviewUrl" @closePreImg="closeImagePreview" />

  <!-- Wiki Page Detail Drawer -->
  <AgentWikiDrawer
    v-model:visible="wikiDrawerVisible"
    :page="wikiDrawerPage"
    :type-theme="getTypeTheme(wikiDrawerPage?.page_type || '')"
    :type-label="getTypeLabel(wikiDrawerPage?.page_type || '')"
    :graph-href="wikiGraphHref"
    :content-html="wikiDrawerContent"
    @body-click="handleWikiDrawerClick"
    @body-ref="wikiDrawerBodyRef = $event"
  />
  <ChatArtifactsDrawer
    v-if="hasArtifacts && useArtifactDrawer && sessionIdForArtifacts && messageIdForArtifacts"
    v-model:visible="showArtifactDrawer"
    :session-id="sessionIdForArtifacts"
    :message-id="messageIdForArtifacts"
    :artifacts="liveArtifacts"
    :preview-index="artifactPreviewIndex"
    :channel-artifact="channelArtifact || readOnly"
  />
</template>

<script setup lang="ts">
import { inject, ref, computed, watch, nextTick } from 'vue';
import { useI18n } from 'vue-i18n';
import 'katex/dist/katex.min.css';
import { useAuthStore } from '@/stores/auth';
import { mergeCollaborationStatus, type CollaborationStatus } from '@/composables/useChatStreamHandler';
import { useStreamingHeightFloor } from '@/composables/useStreamingHeightFloor';
import { chatReadingHistoryKey } from '@/composables/useChatScrollFollow';
import { childAgentTabsKey, childAgentTaskLookupKey, childAgentViewsKey } from '@/composables/useChildAgentTabs';
import { useChildAgentViewer } from '@/composables/useChildAgentViewer';
import { useChatMemoryRow, type UsedMemory } from '@/composables/useChatMemoryRow';
import { persistedAssistantId } from '@/utils/steerStreamFork';
import { collaborationTasks } from '@/utils/collaborationDisplay';
import { hydrateProtectedFileImages } from '@/utils/security';
import { vStableHtml } from '@/directives/stableHtml';
import type { ChatRequestDebugInfo } from '@/utils/chatRequestDebug';

import AgentEventRenderer from './AgentEventRenderer.vue';
import { resolveInteractionCardKind } from './agent-stream/interactionCardRegistry';
import OpenPageCard from './OpenPageCard.vue';
import PageEditCard from './PageEditCard.vue';
import ChatTimelineIcon from '@/components/ChatTimelineIcon.vue';
import ChatRequestInfoButton from '@/components/ChatRequestInfoButton.vue';
import ChatCitationFloat from '@/components/ChatCitationFloat.vue';
import picturePreview from '@/components/picture-preview.vue';
import ChatArtifactsDrawer from './ChatArtifactsDrawer.vue';
import ChatMemoryStep from './ChatMemoryStep.vue';

import MarkdownBlockList from './agentStream/MarkdownBlockList.vue';
import AgentAnswerToolbar from './agentStream/AgentAnswerToolbar.vue';
import AgentWikiDrawer from './agentStream/AgentWikiDrawer.vue';
import { useStreamArtifacts } from './agentStream/useStreamArtifacts.ts';
import { useStreamTimeline } from './agentStream/useStreamTimeline.ts';
import { useStreamMarkdown } from './agentStream/useStreamMarkdown.ts';
import { useAgentWikiDrawer } from './agentStream/useAgentWikiDrawer.ts';
import { useAgentStreamPresentation } from './agentStream/useAgentStreamPresentation.ts';
import { getLocalizedToolName, hasExpandableResults } from './agentStream/toolDisplay.ts';
import { isHostApprovalEvent, isModelReview } from './hostApproval';

interface SessionData {
  id?: string;
  collaborationStatus?: CollaborationStatus;
  assistant_message_id?: string;
  request_id?: string;
  debugRequest?: ChatRequestDebugInfo | Record<string, unknown>;
  isAgentMode?: boolean;
  agentEventStream?: any[];
  knowledge_references?: any[];
  [key: string]: unknown;
}

const props = defineProps<{
  session: SessionData;
  readOnly?: boolean;
  channelArtifact?: boolean;
  childView?: boolean;
  sessionId?: string;
  userQuery?: string;
  embeddedMode?: boolean;
  artifactsInDrawer?: boolean;
  embedChannelId?: string;
  embedToken?: string;
  embedSessionSig?: string;
  embedVisitorId?: string;
  ragMode?: boolean;
  followUpLoading?: boolean;
  canFork?: boolean;
  canRewind?: boolean;
  // The main chat draws the approval above the composer. Embed and skill
  // install have no composer slot, so they render the MCP card inline.
  deferToolApprovals?: boolean;
}>();

const emit = defineEmits<{
  (event: 'render-complete-change', ready: boolean): void;
  (event: 'fork', messageId: string): void;
  (event: 'rewind', messageId: string): void;
}>();

const { t } = useI18n();
const authStore = useAuthStore();
const readingHistory = inject(chatReadingHistoryKey, ref(false)) ?? ref(false);
const rootElement = ref<HTMLElement | null>(null);
const localizedToolName = (toolName?: string | null) => getLocalizedToolName(t, toolName);

const imagePreviewVisible = ref(false);
const imagePreviewUrl = ref('');
const openImagePreview = (url: string) => {
  imagePreviewUrl.value = url;
  imagePreviewVisible.value = true;
};
const closeImagePreview = () => {
  imagePreviewVisible.value = false;
};

const canFork = computed(() => props.canFork === true && !props.embeddedMode);
const canRewind = computed(() => props.canRewind === true && !props.embeddedMode);
const forkTooltip = computed(() => t('chat.branchFromReply'));
const rewindTooltip = computed(() => t('chat.rewind.tooltip'));
const emitFork = () => {
  const messageId = persistedAssistantId(props.session) || String(props.session?.id || '');
  if (messageId) emit('fork', messageId);
};
const emitRewind = () => {
  const messageId = persistedAssistantId(props.session) || String(props.session?.id || '');
  if (messageId) emit('rewind', messageId);
};

const embedAuthProps = computed(() => ({
  embeddedMode: props.embeddedMode,
  embedChannelId: props.embedChannelId,
  embedToken: props.embedToken,
  embedSessionId: props.sessionId,
  embedSessionSig: props.embedSessionSig,
  embedVisitorId: props.embedVisitorId,
}));

const approvalEvent = (event: { type?: string; kind?: string; host?: unknown; resolved?: boolean }) =>
  event?.type === 'tool_approval_required';
const showInlineHostApproval = (event: { type?: string; kind?: string; host?: any; resolved?: boolean }) =>
  approvalEvent(event) && isHostApprovalEvent(event) && (!!event.resolved || isModelReview(event));
const showInlineToolApproval = (event: { type?: string; kind?: string; host?: unknown; resolved?: boolean }) => {
  if (!approvalEvent(event) || isHostApprovalEvent(event)) return false;
  if (event.resolved) return true;
  return !props.deferToolApprovals;
};
const hideApprovalFromTimeline = (event: { type?: string; kind?: string; host?: unknown; resolved?: boolean }) => {
  if (event?.type === 'tool_approval_resolved') return true;
  if (!approvalEvent(event)) return false;
  return !showInlineHostApproval(event) && !showInlineToolApproval(event);
};
const getInteractionCardKind = (event: any) =>
  resolveInteractionCardKind(event, {
    readOnly: props.readOnly,
    embeddedMode: props.embeddedMode,
    showInlineToolApproval,
    showInlineHostApproval,
    isModelReview,
  });

const showRequestInfo = computed(
  () => !props.childView && !props.embeddedMode && !!(props.session?.request_id || props.session?.id),
);

const {
  memoryItems,
  hasMemory,
  expanded: memoryExpanded,
  forgettingId: memoryForgettingId,
  toggle: toggleMemory,
  forget: forgetMemory,
} = useChatMemoryRow(() => props.session?.used_memories as UsedMemory[] | undefined);

const childAgentTabs = inject(childAgentTabsKey, null);
const lookupChildTask = inject(childAgentTaskLookupKey, null);
const teamViews = inject(childAgentViewsKey, null);
const ChildAgentStream = teamViews?.stream;
const TeamActivity = teamViews?.activity;
const canInspectTeam = computed(() => !!teamViews?.allowed.value && !!authStore.currentUserId && !!authStore.effectiveTenantId &&
  !props.childView && !props.readOnly && !props.channelArtifact && !props.embeddedMode && !props.embedToken && !props.embedChannelId);
const teamScope = computed(() => JSON.stringify([
  authStore.currentUserId, authStore.effectiveTenantId, authStore.currentTenantRole, canInspectTeam.value,
  props.sessionId, props.session.collaborationStatus?.group_id,
]));
const teamExpanded = ref(false);
const selectedChildId = useChildAgentViewer();
const applyTeamStatus = (status: CollaborationStatus) => {
  const row = props.session;
  if (!canInspectTeam.value || row.collaborationStatus?.group_id !== status.group_id) return;
  row.collaborationStatus = mergeCollaborationStatus(row.collaborationStatus, status);
  if (row.collaborationStatus?.no_files) {
    row.artifacts = [];
    row.artifactsCollecting = false;
    row.artifactsPendingCount = 0;
  }
};
const openChildTask = (task: ReturnType<typeof collaborationTasks>[number]) => {
  if (!canInspectTeam.value || !task.sessionId) return;
  if (childAgentTabs) childAgentTabs.open(task, () => lookupChildTask
    ? lookupChildTask(task)
    : collaborationTasks(props.session.collaborationStatus).find(item => item.id === task.id));
  else selectedChildId.value = task.id;
};
function closeTeamDetails() {
  selectedChildId.value = '';
  const tasks = collaborationTasks(props.session.collaborationStatus);
  for (const tab of childAgentTabs?.tabs.value || []) {
    if (tasks.some(task => task.id === tab.task.id && task.sessionId === tab.task.sessionId)) childAgentTabs?.close(tab.id);
  }
}
watch(teamScope, () => {
  teamExpanded.value = false;
  selectedChildId.value = '';
}, { flush: 'sync' });
const selectedChild = computed(() => collaborationTasks(props.session.collaborationStatus).find(task => task.id === selectedChildId.value));
const hasCollaborationTasks = computed(() => !props.ragMode && collaborationTasks(props.session.collaborationStatus).length > 0);
const hasTeamPanel = computed(() => canInspectTeam.value && hasCollaborationTasks.value &&
  !!props.sessionId && !!props.session.collaborationStatus?.group_id);

const artifacts = useStreamArtifacts({ props, t });
const {
  protectedFileAccess,
  showArtifactDrawer,
  useArtifactDrawer,
  artifactList,
  liveArtifacts,
  hasArtifacts,
  artifactCount,
  artifactArrived,
  onArtifactArriveEnd,
  artifactsCollecting,
  artifactButtonCollecting,
  sessionIdForArtifacts,
  messageIdForArtifacts,
  artifactPreviewIndex,
  openArtifactDrawer,
  artifactRefContext,
  artifactRefLabels,
} = artifacts;

const timeline = useStreamTimeline({
  session: () => props.session,
  ragMode: () => props.ragMode,
  readingHistory,
  hasCollaborationTasks,
  hasTeamPanel,
  hideApprovalFromTimeline,
  t,
  onAfterToggleIntermediate: () => {
    nextTick(async () => {
      if (rootElement.value) {
        await hydrateProtectedFileImages(rootElement.value, protectedFileAccess.value);
      }
    });
  },
});
const {
  eventStream,
  isEventExpanded,
  toggleEvent,
  isThinkingActive,
  isLiveThinking,
  toggleThinking,
  showIntermediateSteps,
  toggleIntermediateSteps,
  isConversationDone,
  isSegmentDone,
  childActivity,
  wasUserStopped,
  showAgentActivityIndicator,
  isStreamingTimelineEvent,
  showStreamingTimeline,
  lastStreamingTimelineEventIndex,
  hasDoneAnswerContent,
  intermediateStepsSummaryHtml,
  shouldShowCollapsedSteps,
  getThinkingSummary,
  visibleIntermediateEvents,
  displayEvents,
  timelineEvents,
  pinnedAnswerEvent,
  pinnedPageLinks,
  showPageLinkInStep,
  pinnedPageEdits,
  showPageEditInStep,
  isPageReadEvent,
  getEventKey,
  earlierStepsExpanded,
  foldedStepKeys,
  earlierStepsCount,
} = timeline;

const showMemoryRow = computed(
  () => !props.ragMode && hasMemory.value && !shouldShowCollapsedSteps.value,
);
const memoryIsLast = computed(
  () => lastStreamingTimelineEventIndex.value === -1 && !showAgentActivityIndicator.value && !childActivity.value,
);

const { remeasure: remeasureHeightFloor } = useStreamingHeightFloor(rootElement, computed(() => !isSegmentDone.value));

const wikiDrawer = useAgentWikiDrawer({
  protectedFileAccess,
  t,
  onOpenImagePreview: openImagePreview,
});
const {
  wikiDrawerVisible,
  wikiDrawerPage,
  wikiDrawerBodyRef,
  getTypeTheme,
  getTypeLabel,
  wikiDrawerContent,
  openWikiDrawer,
  wikiGraphHref,
  handleWikiDrawerClick,
} = wikiDrawer;

const presentation = useAgentStreamPresentation({
  rootElement,
  props,
  t,
  eventStream,
  protectedFileAccess,
  artifactRefContext,
  openArtifactDrawer,
  toggleEvent,
  openWikiDrawer,
  imagePreviewVisible,
  imagePreviewUrl,
  openImagePreview,
});
const {
  scheduleEnhancements,
  citationFloat,
  cancelCitationClose,
  scheduleCitationClose,
  getReferencesForDrawer,
  canOpenToolReferences,
  handleActionHeaderClick,
  handleActionCardClick,
  entityLinkLabels,
  handleCopyAnswer,
  handleAddToKnowledge,
} = presentation;
const handleEventDomUpdated = () => {
  scheduleEnhancements();
  remeasureHeightFloor();
};
const hasActionResult = (event: any): boolean => canOpenToolReferences(event) || hasExpandableResults(event);

const markdown = useStreamMarkdown({
  rootElement,
  eventStream,
  session: () => props.session,
  isSegmentDone,
  artifactList,
  liveArtifacts,
  artifactRefLabels,
  artifactRefContext,
  protectedFileAccess,
  getReferencesForDrawer,
  entityLinkLabels,
  onRenderCompleteChange: (ready) => emit('render-complete-change', ready),
});
const {
  activeAnswerEventRef,
  answerFullyRendered,
  renderMarkdownContent,
  renderAnswerContent,
  answerBlocks,
  answerTailHtml,
} = markdown;
</script>

<style lang="less" scoped>
@import './agentStream/agent-stream-display.less';

.tree-child :deep(.action-title-icon) {
  position: absolute;
  left: -42px;
  top: 3px;
}

.tree-child :deep(.thinking-event-card .action-title) {
  position: static;
}
</style>

<!-- Inlined @import instead of <style src>: plugin-vue 6.0.6 keys unscoped
     src-style descriptors by the imported file path, so two SFCs sharing the
     same src style (this file and WikiBrowser.vue) overwrite each other's
     descriptor during the build and crash with "reading 'scoped'". -->
<style lang="less">
@import "@/components/css/wiki-graph-drawer.less";
</style>
