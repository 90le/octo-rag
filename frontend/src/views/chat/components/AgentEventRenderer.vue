<template>
  <CollaborationTasks v-if="event.type === 'child_task'"
    :task="event.task" :motion-paused="isSegmentDone"
    :disabled="!canInspectTeam" :tool-label="localizedToolName"
    @open="emit('open-child-task', $event)" />

  <div v-else-if="event.type === 'plan_task_change'" class="plan-task-change-event">
    <div class="plan-task-change-card">
      <div class="plan-task-change-content">
        <strong>{{ $t('agent.taskLabel') }}</strong> {{ event.task }}
      </div>
    </div>
  </div>

  <div v-else-if="event.type === 'context_compacted'" class="tool-event">
    <div class="action-card">
      <div class="action-header" @click="emit('toggle-event', event.event_id)">
        <div class="action-title">
          <ChatTimelineIcon class="action-title-icon" name="compaction" />
          <span class="action-name">{{ $t('agent.contextCompacted') }}</span>
          <span class="action-summary">{{ compactionSummaryText(t, event) }}</span>
        </div>
      </div>
      <div v-if="event.summary && isEventExpanded(event.event_id)" class="action-details">
        <div class="thinking-detail-content markdown-content">
          <div v-html="renderMarkdownContent(event.summary)"></div>
        </div>
      </div>
    </div>
  </div>

  <ProgressUpdates v-else-if="event.type === 'progress' && event.content"
    :content="event.content" :history="event.progress_history" />

  <div v-else-if="event.type === 'thinking'" class="tool-event">
    <div class="action-card thinking-event-card"
      :class="{ 'action-pending': isThinkingActive(event.event_id) }">
      <div class="action-header" @click="emit('toggle-thinking', event.event_id)">
        <div class="action-title" :class="{
          'thinking-inline-title': !event.title && isEventExpanded(event.event_id),
        }">
          <ChatTimelineIcon class="action-title-icon" name="lightbulb" :active="!isSegmentDone && isThinkingActive(event.event_id)" />
          <span v-if="event.title" class="action-name action-preamble-title">{{ event.title }}</span>
          <div v-else-if="event.content && isEventExpanded(event.event_id)"
            class="thinking-inline-content markdown-content"
            :class="{ 'thinking-live-window': isLiveThinking(event.event_id) }">
            <div class="thinking-inline-markdown" v-html="renderMarkdownContent(event.content)"></div>
          </div>
          <span v-else-if="getThinkingSummary(event)" class="action-summary">{{ getThinkingSummary(event)
            }}</span>
        </div>
      </div>
      <div v-if="event.title && event.content && isEventExpanded(event.event_id)" class="action-details">
        <div class="thinking-detail-content markdown-content"
          :class="{ 'thinking-live-window': isLiveThinking(event.event_id) }">
          <div v-html="renderMarkdownContent(event.content)"></div>
        </div>
      </div>
    </div>
  </div>

  <div v-else-if="event.type === 'tool_call' && event.tool_name === 'thinking'" class="tool-event">
    <div class="action-card"
      :class="{ 'action-pending': event.pending || isThinkingActive(event.tool_call_id) }">
      <div class="action-header" @click="emit('toggle-event', event.tool_call_id)">
        <div class="action-title">
          <ChatTimelineIcon class="action-title-icon" name="lightbulb" :active="!isSegmentDone && (event.pending || isThinkingActive(event.tool_call_id))" />
          <span class="action-name">{{ $t('agent.think') }}</span>
          <span v-if="event.tool_data?.thought_number" class="action-badge">{{
            event.tool_data.thought_number }}/{{ event.tool_data.total_thoughts }}</span>
          <span v-if="getThinkingSummary(event) && !isEventExpanded(event.tool_call_id)"
            class="action-summary">{{ getThinkingSummary(event) }}</span>
        </div>
      </div>
      <div v-if="event.tool_data?.thought && isEventExpanded(event.tool_call_id)" class="action-details">
        <div class="thinking-detail-content markdown-content">
          <div v-html="renderMarkdownContent(event.tool_data.thought)"></div>
        </div>
      </div>
    </div>
  </div>

  <AgentInteractionCard
    v-else-if="interactionCardKind"
    :kind="interactionCardKind"
    :event="event"
    :read-only="readOnly"
    :embed-auth-props="embedAuthProps"
  />

  <div v-else-if="event.type === 'tool_call' && event.tool_name !== 'local_browser'" class="tool-event">
    <div class="action-card" :class="{
      'action-pending': event.pending,
      'action-error': event.success === false,
      'reference-trigger': canOpenToolReferences(event)
    }"
      :role="canOpenToolReferences(event) ? 'button' : undefined"
      :tabindex="canOpenToolReferences(event) ? 0 : undefined"
      @click="emit('action-card-click', event)"
      @keydown.enter="emit('action-card-click', event)"
      @keydown.space.prevent="emit('action-card-click', event)"
    >
      <div class="action-header" @click.stop="emit('action-header-click', event)"
        :class="{ 'no-results': !hasActionResult(event) }">
        <div class="action-title">
          <ChatTimelineIcon v-if="event.tool_name" class="action-title-icon"
            :name="getToolIconName(event.tool_name)" :active="!isSegmentDone && event.pending" />
          <t-tooltip v-if="event.tool_name === 'todo_write' && event.tool_data?.steps"
            :content="t('agent.updatePlan')" placement="top">
            <span class="action-name">{{ $t('agent.updatePlan') }}</span>
          </t-tooltip>
          <t-tooltip v-else :content="getToolTitle(t, event)" placement="top">
            <span class="action-name">{{ getToolTitle(t, event) }}</span>
          </t-tooltip>
          <span v-if="sandboxDiffStat" class="sandbox-diff-stat">
            <span v-if="sandboxDiffStat?.added" class="diff-add">+{{ sandboxDiffStat?.added }}</span>
            <span v-if="sandboxDiffStat?.removed" class="diff-del">-{{ sandboxDiffStat?.removed }}</span>
          </span>
          <button v-if="event.reasoning" type="button" class="action-reasoning-toggle"
            :class="{ 'is-open': isEventExpanded(event.reasoning.id) }"
            :title="t('agent.viewReasoning')" :aria-label="t('agent.viewReasoning')"
            :aria-expanded="isEventExpanded(event.reasoning.id)"
            @click.stop="emit('toggle-event', event.reasoning.id)" @keydown.enter.stop @keydown.space.stop>
            <ChatTimelineIcon name="lightbulb" width="14" height="14" />
          </button>
        </div>
      </div>

      <div v-if="event.reasoning && isEventExpanded(event.reasoning.id)"
        class="action-reasoning thinking-detail-content markdown-content" @click.stop>
        <div v-html="renderMarkdownContent(event.reasoning.content)"></div>
      </div>

      <div v-if="event.pending && getSandboxFilePreview(event)" class="sandbox-file-preview">
        <pre>{{ getSandboxFilePreview(event) }}</pre>
        <div v-if="sandboxPreviewRemaining(event) > 0" class="sandbox-file-preview-more">
          {{ t('agentStream.sandboxFiles.moreLines', { count: sandboxPreviewRemaining(event) }) }}
        </div>
      </div>

      <div v-if="!event.pending && event.tool_name === 'todo_write' && event.tool_data?.steps"
        class="plan-status-summary-fixed">
        <div class="plan-status-text">
          <template v-for="(part, partIndex) in planStatusItems" :key="partIndex">
            <ChatTimelineIcon width="14" height="14" :name="part.icon" :class="['status-icon', part.class]" />
            <span>{{ part.label }} {{ part.count }}</span>
            <span v-if="partIndex < planStatusItems.length - 1" class="separator">·</span>
          </template>
        </div>
      </div>

      <div
        v-if="!event.pending && (event.tool_name === 'search_knowledge' || event.tool_name === 'knowledge_search') && event.tool_data"
        class="search-results-summary-fixed">
        <div class="results-summary-text" v-html="getKnowledgeSearchSummaryHtml(t, event.tool_data)"></div>
      </div>

      <div v-if="!event.pending && event.tool_name === 'web_search' && event.tool_data"
        class="search-results-summary-fixed">
        <div class="results-summary-text"
          v-html="t('agent.webSearchFound', { count: getResultsCount(event.tool_data) })">
        </div>
      </div>

      <div v-if="!event.pending && event.tool_name === 'grep_chunks' && event.tool_data"
        class="search-results-summary-fixed grep-summary">
        <div class="results-summary-text" v-html="getGrepResultsSummary(t, event.tool_data)"></div>
      </div>

      <div v-if="!event.pending && (event.tool_name === 'read_document' || event.tool_name === 'list_knowledge_chunks') && event.tool_data"
        class="search-results-summary-fixed knowledge-chunks-summary">
        <div class="results-summary-text" v-html="getKnowledgeChunksSummary(t, event.tool_data)"></div>
      </div>

      <OpenPageCard v-if="showPageLinkInStep(event)" :link="event.tool_data" />
      <PageEditCard v-if="showPageEditInStep(event)" :fill="event.tool_data" :tool-call-id="event.tool_call_id" />
      <div v-if="isPageReadEvent(event)" class="search-results-summary-fixed">
        <div class="results-summary-text">{{ t('agentStream.pageAccess.viewed', { location: event.tool_data.location }) }}</div>
      </div>

      <SandboxCommandProgress
        v-if="showLiveShellOutput(event)"
        :progress="event.command_output"
      />

      <div v-if="!event.pending && event.tool_name === 'attachment_parsing'"
        class="search-results-summary-fixed attachment-parsing-summary">
        <div class="results-summary-text" v-html="getAttachmentParsingSummary(t, event)"></div>
      </div>

      <div v-if="isEventExpanded(event.tool_call_id) && !event.pending && hasExpandableResults(event)"
        class="action-details">
        <div v-if="resolveToolDisplayType(event)" class="tool-result-wrapper">
          <ToolResultRenderer :display-type="resolveToolDisplayType(event)" :tool-data="event.tool_data"
            :output="toolResultOutput(event)" :arguments="event.arguments" :success="event.success" />
        </div>
        <template v-else>
          <div v-if="event.output" class="tool-output-wrapper">
            <div class="fallback-header">
              <span class="fallback-label">{{ $t('chat.rawOutputLabel') }}</span>
            </div>
            <div class="detail-output-wrapper">
              <div class="detail-output">{{ event.output }}</div>
            </div>
          </div>
          <div v-if="event.error" class="tool-error-wrapper">
            <template v-if="memberFailure">
              <div class="tool-error-header">
                <span class="tool-error-label">{{ $t('agentStream.memberFailure.title') }}</span>
                <span class="tool-error-code">{{ memberFailure.code }}</span>
              </div>
              <dl class="tool-error-fields">
                <div v-if="memberFailure.dispatch" class="tool-error-field">
                  <dt>{{ $t('agentStream.memberFailure.dispatch') }}</dt>
                  <dd>{{ memberFailure.dispatch }}</dd>
                </div>
                <div v-if="memberFailure.retryable !== undefined" class="tool-error-field">
                  <dt>{{ $t('agentStream.memberFailure.retryable') }}</dt>
                  <dd>{{ memberFailure.retryable ? $t('agentStream.memberFailure.yes') : $t('agentStream.memberFailure.no') }}</dd>
                </div>
                <div v-if="memberFailure.reason" class="tool-error-field">
                  <dt>{{ $t('agentStream.memberFailure.reason') }}</dt>
                  <dd>{{ memberFailure.reason }}</dd>
                </div>
                <div v-if="memberFailure.next" class="tool-error-field">
                  <dt>{{ $t('agentStream.memberFailure.next') }}</dt>
                  <dd>{{ memberFailure.next }}</dd>
                </div>
              </dl>
            </template>
            <div v-else class="tool-output-wrapper">
              <div class="fallback-header">
                <span class="fallback-label">{{ $t('agentStream.memberFailure.title') }}</span>
              </div>
              <div class="detail-output-wrapper">
                <div class="detail-output">{{ event.error }}</div>
              </div>
            </div>
          </div>
        </template>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, onUpdated } from 'vue';
import { useI18n } from 'vue-i18n';
import { parseMemberFailure, type CollaborationTaskView } from '@/utils/collaborationDisplay';
import { getAgentToolIconName as getToolIconName } from '@/utils/agent-tool-icons';
import { getKnowledgeSearchSummaryHtml } from '@/utils/agent-tool-display';
import { getSandboxDiffStat, getSandboxFilePreview, sandboxPreviewRemaining } from '@/utils/skillToolDisplay';
import { showLiveShellOutput } from '@/utils/shellProgress';
import SandboxCommandProgress from '@/components/SandboxCommandProgress.vue';
import ToolResultRenderer from './ToolResultRenderer.vue';
import CollaborationTasks from './CollaborationTasks.vue';
import ProgressUpdates from './ProgressUpdates.vue';
import AgentInteractionCard from './agent-stream/AgentInteractionCard.vue';
import type { InteractionCardKind } from './agent-stream/interactionCardRegistry';
import OpenPageCard from './OpenPageCard.vue';
import PageEditCard from './PageEditCard.vue';
import ChatTimelineIcon from '@/components/ChatTimelineIcon.vue';
import {
  compactionSummaryText,
  getAttachmentParsingSummary,
  getGrepResultsSummary,
  getKnowledgeChunksSummary,
  getLocalizedToolName,
  getPlanStatusItems,
  getResultsCount,
  getToolTitle,
  hasExpandableResults,
  resolveToolDisplayType,
  toolResultOutput,
} from './agentStream/toolDisplay.ts';

// Timeline rows include reconstructed history as well as live tool-specific fields.
type TimelineEvent = {
  type: string;
  tool_name?: string;
  tool_data?: any;
  pending?: boolean;
  reasoning?: { id: string; content: string };
  [field: string]: any;
};
type EventPredicate = (event: TimelineEvent) => boolean;

const props = defineProps<{
  event: TimelineEvent;
  isSegmentDone: boolean;
  canInspectTeam: boolean;
  readOnly: boolean;
  embedAuthProps: Record<string, string | boolean | undefined>;
  interactionCardKind: InteractionCardKind | null;
  isEventExpanded: (id: string) => boolean;
  isThinkingActive: (id: string) => boolean;
  isLiveThinking: (id: string) => boolean;
  getThinkingSummary: (event: TimelineEvent) => string;
  canOpenToolReferences: EventPredicate;
  hasActionResult: EventPredicate;
  showPageLinkInStep: EventPredicate;
  showPageEditInStep: EventPredicate;
  isPageReadEvent: EventPredicate;
  renderMarkdownContent: (content: unknown) => string;
}>();

const emit = defineEmits<{
  'open-child-task': [task: CollaborationTaskView];
  'toggle-event': [id: string];
  'toggle-thinking': [id: string];
  'action-card-click': [event: TimelineEvent];
  'action-header-click': [event: TimelineEvent];
  'dom-updated': [];
}>();

// Expanding a row can insert Markdown without re-rendering the parent timeline.
onMounted(() => emit('dom-updated'));
onUpdated(() => emit('dom-updated'));

const { t } = useI18n();
const localizedToolName = (toolName?: string | null) => getLocalizedToolName(t, toolName);
const sandboxDiffStat = computed(() => getSandboxDiffStat(props.event));
const memberFailure = computed(() => parseMemberFailure(props.event.error));
const planStatusItems = computed(() => getPlanStatusItems(t, props.event));
</script>

<style lang="less" scoped>
@import (reference) '@/components/css/chat-markdown.less';
@import (reference) '@/components/css/chat-citations.less';
@import '@/components/css/chat-timeline-loading.less';

@keyframes fadeInUp {
  from {
    opacity: 0;
    transform: translateY(6px);
  }

  to {
    opacity: 1;
    transform: translateY(0);
  }
}

.tool-event {
  animation: fadeInUp 0.25s ease-out;

  .action-card {
    background: transparent;
    border-radius: 0;
    border: 0;
    border-left: 0;
    overflow: visible;
    position: relative;
    transition: border-color var(--app-motion-base) ease;
    box-shadow: none;

    >* {
      position: relative;
      z-index: 1;
    }

    &:hover {
      background: transparent;
    }

    &.reference-trigger {
      cursor: pointer;

      &:hover {
        .action-name,
        .results-summary-text {
          color: var(--td-text-color-primary);
        }
      }
    }

    &.action-error {
      color: var(--td-error-color);
    }

    &.action-pending {
      opacity: 1;
      box-shadow: none;
      background: transparent;
    }
  }
}

.action-header {
  display: flex;
  align-items: center;
  padding: 0;
  color: var(--td-text-color-primary);
  font-weight: 400;
  min-height: 24px;
  cursor: pointer;
  user-select: none;
  transition: background-color var(--app-motion-fast) ease;

  &:hover {
    background-color: transparent;
  }

  &.no-results {
    cursor: default;

    &:hover {
      background-color: transparent;
    }
  }
}

.action-title {
  display: flex;
  align-items: center;
  gap: 12px;
  position: relative;
  flex: 1;
  min-width: 0;

  .action-title-icon {
    color: var(--agent-step-icon-color);
    width: 18px;
    height: 18px;
    flex-shrink: 0;
  }

  :deep(.t-tooltip) {
    flex: 0 1 auto;
    min-width: 0;
  }

  .action-name {
    overflow: hidden;
    text-overflow: ellipsis;
    display: inline-block;
    max-width: 100%;
    vertical-align: middle;
    white-space: nowrap;
    font-size: var(--agent-step-text-size);
    line-height: 1.55;
    font-weight: 400;
    color: var(--agent-step-color);
  }

  .action-preamble-title {
    white-space: normal;
    word-break: break-word;
  }

  .action-badge {
    display: inline-flex;
    align-items: center;
    padding: 0 6px;
    height: 18px;
    border-radius: 9px;
    background: var(--stream-brand-10);
    color: color-mix(in srgb, var(--td-brand-color) 80%, var(--td-text-color-secondary));
    font-size: var(--app-text-xs);
    font-weight: 500;
    white-space: nowrap;
    flex-shrink: 0;
  }

  .action-summary {
    color: var(--agent-step-color);
    font-size: var(--agent-step-summary-size);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    flex-shrink: 1;
  }
}

.sandbox-diff-stat {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  margin-left: 4px;
  font-variant-numeric: tabular-nums;
  font-size: var(--app-text-sm);
  font-weight: 600;
  flex-shrink: 0;
  letter-spacing: 0.02em;

  .diff-add {
    color: var(--td-success-color);
  }

  .diff-del {
    color: var(--td-error-color);
  }
}

.action-reasoning-toggle {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
  width: 20px;
  height: 20px;
  margin-left: -6px;
  padding: 0;
  border: 0;
  border-radius: var(--app-radius-sm);
  background: transparent;
  cursor: pointer;
  opacity: 0.6;
  transition: opacity var(--app-motion-fast) ease, background-color var(--app-motion-fast) ease;

  &:hover,
  &:focus-visible,
  &.is-open {
    opacity: 1;
    background: var(--td-bg-color-container-hover);
  }
}

.action-reasoning {
  user-select: text;
  cursor: text;
}

.sandbox-file-preview {
  margin: 6px 0 0;
  padding: 8px 10px;
  font-family: var(--app-font-family-mono, ui-monospace, SFMono-Regular, Menlo, monospace);
  font-size: var(--app-text-sm);
  line-height: 1.5;
  color: var(--td-text-color-secondary);
  background: var(--td-bg-color-secondarycontainer);
  border-radius: var(--app-radius-sm);

  pre {
    margin: 0;
    white-space: pre-wrap;
    word-break: break-word;
    max-height: 180px;
    overflow: hidden;
  }
}

.sandbox-file-preview-more {
  margin-top: 4px;
  font-size: var(--app-text-sm);
  color: var(--td-text-color-placeholder);
}

.action-details {
  padding: 0;
  border-top: 0;
  background: transparent;
  display: flex;
  flex-direction: column;
}

.tool-result-wrapper {
  margin: 0;
}

.search-results-summary-fixed {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  padding: 2px 0 0 0;
  background: transparent;
  border-top: 0;

  .results-summary-text {
    font-size: var(--agent-step-summary-size);
    font-weight: 400;
    color: var(--agent-step-color);
    line-height: 1.5;

    :deep(strong) {
      color: var(--agent-step-color);
      font-weight: 500;
    }
  }
}

.plan-status-summary-fixed {
  padding: 2px 0 0 0;
  background: transparent;
  border-top: 0;

  .plan-status-text {
    font-size: var(--agent-step-summary-size);
    font-weight: 400;
    color: var(--agent-step-color);
    line-height: 1.5;
    display: flex;
    align-items: center;
    gap: 4px;
    flex-wrap: wrap;

    .status-icon {
      font-size: var(--app-text-base);
      flex-shrink: 0;

      &.in-progress {
        color: var(--td-brand-color);
      }

      &.pending {
        color: var(--td-warning-color);
      }

      &.completed {
        color: var(--td-brand-color);
      }
    }

    .separator {
      color: var(--td-text-color-placeholder);
      margin: 0 4px;
    }

    span:not(.separator) {
      display: inline-flex;
      align-items: center;
      gap: 4px;
    }
  }
}

.plan-task-change-event {
  min-height: 24px;

  .plan-task-change-card {
    padding: 0;
    background: transparent;
    border-radius: 0;
    border: 0;
    font-size: var(--agent-step-text-size);
    color: var(--agent-step-color);
    line-height: 1.55;

    .plan-task-change-content {
      strong {
        color: var(--td-text-color-secondary);
        font-weight: 400;
        margin-right: 6px;
      }
    }
  }
}

.tool-output-wrapper {
  margin: 10px 0;
  padding: 0 8px;

  .fallback-header {
    display: flex;
    align-items: center;
    margin-bottom: 8px;
    padding: 0 4px;

    .fallback-label {
      font-size: var(--app-text-xs);
      color: var(--td-text-color-secondary);
      font-weight: 500;
      line-height: 1.5;
    }
  }

  .detail-output-wrapper {
    position: relative;
    background: var(--td-bg-color-secondarycontainer);
    border: 1px solid var(--td-component-stroke);
    border-radius: var(--app-radius-sm);
    overflow: hidden;
    margin: 0;
    padding: 0;

    .detail-output {
      font-family: var(--app-font-family-mono);
      font-size: var(--app-text-xs);
      color: var(--td-text-color-primary);
      padding: 12px;
      margin: 0;
      white-space: pre-wrap;
      word-break: break-word;
      line-height: 1.6;
      max-height: 400px;
      overflow-y: auto;
      overflow-x: auto;
      background: var(--td-bg-color-container);
      display: block;

      &::-webkit-scrollbar {
        width: 6px;
        height: 6px;
      }

      &::-webkit-scrollbar-track {
        background: var(--td-bg-color-secondarycontainer);
        border-radius: 3px;
      }

      &::-webkit-scrollbar-thumb {
        background: var(--td-bg-color-component-disabled);
        border-radius: 3px;

        &:hover {
          background: var(--td-bg-color-component-disabled);
        }
      }
    }
  }
}

.tool-error-wrapper {
  margin: 10px 0;
  padding: 0 8px;

  .tool-error-header {
    display: flex;
    align-items: center;
    gap: 8px;
    margin-bottom: 6px;
    padding: 0 4px;
  }

  .tool-error-label {
    font-size: var(--app-text-xs);
    color: var(--td-error-color);
    font-weight: 500;
  }

  .tool-error-code {
    font-family: var(--app-font-family-mono);
    font-size: var(--app-text-xs);
    color: var(--td-error-color);
    background: var(--td-error-color-1);
    padding: 1px 6px;
    border-radius: var(--app-radius-xs);
  }

  .tool-error-fields {
    margin: 0;
    padding: 10px 12px;
    background: var(--td-bg-color-container);
    border: 1px solid var(--td-error-color-3);
    border-radius: var(--app-radius-sm);
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .tool-error-field {
    display: flex;
    gap: 8px;
    font-size: var(--app-text-xs);
    line-height: 1.5;

    dt {
      flex: 0 0 auto;
      min-width: 68px;
      color: var(--td-text-color-secondary);
      font-weight: 500;
    }

    dd {
      margin: 0;
      color: var(--td-text-color-primary);
      word-break: break-word;
    }
  }
}

.thinking-detail-content {
  padding: 7px 0 0 0;
  font-size: var(--agent-step-summary-size);
  color: var(--agent-step-color);
  line-height: 1.6;
  max-height: none;
  overflow-y: visible;

  &.markdown-content {
    // Compact thinking-panel Markdown is intentionally not the chat answer body.
    // Answer Markdown typography belongs to chat-markdown.less. Images still need
    // the shared size caps: thinking renders model-authored Markdown through the
    // same pipeline, and a native-size <img> would blow out the step panel.
    .chat-citation-pills();
    .chat-markdown-images();
  }
}

.thinking-inline-title {
  align-items: flex-start;
}

.thinking-inline-content {
  flex: 1;
  min-width: 0;
  color: var(--agent-step-color);
  font-size: var(--agent-step-summary-size);
  line-height: 1.6;
  overflow-wrap: anywhere;
  user-select: text;
  // Same rationale as .thinking-detail-content: bare <img> from model
  // Markdown must not escape the inline reasoning row.
  .chat-markdown-images();

  :deep(.thinking-inline-markdown > :first-child) {
    margin-top: 0;
  }

  :deep(.thinking-inline-markdown > :last-child) {
    margin-bottom: 0;
  }
}

// Bottom-aligned so the newest reasoning stays visible as older lines clip.
.thinking-inline-content.thinking-live-window,
.thinking-detail-content.thinking-live-window {
  display: flex;
  flex-direction: column;
  justify-content: flex-end;
  max-height: calc(1.6em * 5);
  overflow: hidden;

  &.is-overflowing {
    mask-image: linear-gradient(to bottom, transparent, #000 1.6em);
    -webkit-mask-image: linear-gradient(to bottom, transparent, #000 1.6em);
  }
}
</style>
