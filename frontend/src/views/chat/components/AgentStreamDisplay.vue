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
              <CollaborationTasks v-if="event.type === 'child_task'" :task="event.task" :motion-paused="isSegmentDone" :disabled="!canInspectTeam" :tool-label="localizedToolName" @open="openChildTask" />

              <!-- Plan Task Change Event -->
              <div v-if="event.type === 'plan_task_change'" class="plan-task-change-event">
                <div class="plan-task-change-card">
                  <div class="plan-task-change-content">
                    <strong>{{ $t('agent.taskLabel') }}</strong> {{ event.task }}
                  </div>
                </div>
              </div>

              <!-- Context Compaction -->
              <div v-if="event.type === 'context_compacted'" class="tool-event">
                <div class="action-card">
                  <div class="action-header" @click="toggleEvent(event.event_id)">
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

              <ProgressUpdates v-if="event.type === 'progress' && event.content"
                :content="event.content" :history="event.progress_history" />

              <div v-if="event.type === 'thinking'" class="tool-event">
                <div class="action-card thinking-event-card"
                  :class="{ 'action-pending': isThinkingActive(event.event_id) }">
                  <div class="action-header" @click="toggleThinking(event.event_id)">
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

              <!-- Thinking Tool Call -->
              <div v-else-if="event.type === 'tool_call' && event.tool_name === 'thinking'" class="tool-event">
                <div class="action-card"
                  :class="{ 'action-pending': event.pending || isThinkingActive(event.tool_call_id) }">
                  <div class="action-header" @click="toggleEvent(event.tool_call_id)">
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

              <!-- Inline interaction cards (tool approval, ask_user, MCP OAuth, host approval) -->
              <AgentInteractionCard
                v-else-if="getInteractionCardKind(event)"
                :kind="getInteractionCardKind(event)!"
                :event="event"
                :read-only="readOnly"
                :embed-auth-props="embedAuthProps"
              />

              <!-- Tool Call Event (non-thinking) -->
              <div v-else-if="event.type === 'tool_call'" class="tool-event">
                <div class="action-card" :class="{
                  'action-pending': event.pending,
                  'action-error': event.success === false,
                  'reference-trigger': canOpenToolReferences(event)
                }"
                  :role="canOpenToolReferences(event) ? 'button' : undefined"
                  :tabindex="canOpenToolReferences(event) ? 0 : undefined"
                  @click="handleActionCardClick(event)"
                  @keydown.enter="handleActionCardClick(event)"
                  @keydown.space.prevent="handleActionCardClick(event)"
                >
                  <div class="action-header" @click.stop="handleActionHeaderClick(event)"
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
                      <span v-if="getSandboxDiffStat(event)" class="sandbox-diff-stat">
                        <span v-if="getSandboxDiffStat(event)?.added" class="diff-add">+{{ getSandboxDiffStat(event)?.added }}</span>
                        <span v-if="getSandboxDiffStat(event)?.removed" class="diff-del">-{{ getSandboxDiffStat(event)?.removed }}</span>
                      </span>
                      <button v-if="event.reasoning" type="button" class="action-reasoning-toggle"
                        :class="{ 'is-open': isEventExpanded(event.reasoning.id) }"
                        :title="t('agent.viewReasoning')" :aria-label="t('agent.viewReasoning')"
                        :aria-expanded="isEventExpanded(event.reasoning.id)"
                        @click.stop="toggleEvent(event.reasoning.id)" @keydown.enter.stop @keydown.space.stop>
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
                      <template v-for="(part, partIndex) in getPlanStatusItems(t, event)" :key="partIndex">
                        <ChatTimelineIcon width="14" height="14" :name="part.icon" :class="['status-icon', part.class]" />
                        <span>{{ part.label }} {{ part.count }}</span>
                        <span v-if="partIndex < getPlanStatusItems(t, event).length - 1" class="separator">·</span>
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
                    <BrowserToolDetails v-if="event.tool_name === 'local_browser'" :event="event" />
                    <div v-else-if="resolveToolDisplayType(event)" class="tool-result-wrapper">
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
                        <template v-if="getMemberFailure(event.error)">
                          <div class="tool-error-header">
                            <span class="tool-error-label">{{ $t('agentStream.memberFailure.title') }}</span>
                            <span class="tool-error-code">{{ getMemberFailure(event.error)!.code }}</span>
                          </div>
                          <dl class="tool-error-fields">
                            <div v-if="getMemberFailure(event.error)!.dispatch" class="tool-error-field">
                              <dt>{{ $t('agentStream.memberFailure.dispatch') }}</dt>
                              <dd>{{ getMemberFailure(event.error)!.dispatch }}</dd>
                            </div>
                            <div v-if="getMemberFailure(event.error)!.retryable !== undefined" class="tool-error-field">
                              <dt>{{ $t('agentStream.memberFailure.retryable') }}</dt>
                              <dd>{{ getMemberFailure(event.error)!.retryable ? $t('agentStream.memberFailure.yes') : $t('agentStream.memberFailure.no') }}</dd>
                            </div>
                            <div v-if="getMemberFailure(event.error)!.reason" class="tool-error-field">
                              <dt>{{ $t('agentStream.memberFailure.reason') }}</dt>
                              <dd>{{ getMemberFailure(event.error)!.reason }}</dd>
                            </div>
                            <div v-if="getMemberFailure(event.error)!.next" class="tool-error-field">
                              <dt>{{ $t('agentStream.memberFailure.next') }}</dt>
                              <dd>{{ getMemberFailure(event.error)!.next }}</dd>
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

            <CollaborationTasks v-if="event.type === 'child_task'" :task="event.task" :motion-paused="isSegmentDone" :disabled="!canInspectTeam" :tool-label="localizedToolName" @open="openChildTask" />

            <!-- Plan Task Change Event -->
            <div v-if="event.type === 'plan_task_change'" class="plan-task-change-event">
              <div class="plan-task-change-card">
                <div class="plan-task-change-content">
                  <strong>{{ $t('agent.taskLabel') }}</strong> {{ event.task }}
                </div>
              </div>
            </div>

            <!-- Context Compaction -->
            <div v-if="event.type === 'context_compacted'" class="tool-event">
              <div class="action-card">
                <div class="action-header" @click="toggleEvent(event.event_id)">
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

            <ProgressUpdates v-if="event.type === 'progress' && event.content"
                :content="event.content" :history="event.progress_history" />

            <div v-if="event.type === 'thinking'" class="tool-event">
              <div class="action-card thinking-event-card"
                :class="{ 'action-pending': isThinkingActive(event.event_id) }">
                <div class="action-header" @click="toggleThinking(event.event_id)">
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
                    <span v-else-if="getThinkingSummary(event) && !isEventExpanded(event.event_id)"
                      class="action-summary">{{ getThinkingSummary(event) }}</span>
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

            <!-- Inline interaction cards (tool approval, ask_user, MCP OAuth, host approval) -->
            <AgentInteractionCard
              v-else-if="getInteractionCardKind(event)"
              :kind="getInteractionCardKind(event)!"
              :event="event"
              :read-only="readOnly"
              :embed-auth-props="embedAuthProps"
            />

            <!-- Thinking Tool Call -->
            <div v-else-if="event.type === 'tool_call' && event.tool_name === 'thinking'" class="tool-event">
              <div class="action-card"
                :class="{ 'action-pending': event.pending || isThinkingActive(event.tool_call_id) }">
                <div class="action-header" @click="toggleEvent(event.tool_call_id)">
                  <div class="action-title">
                    <ChatTimelineIcon class="action-title-icon" name="lightbulb" :active="!isSegmentDone && (event.pending || isThinkingActive(event.tool_call_id))" />
                    <span class="action-name">{{ $t('agent.think') }}</span>
                    <span v-if="event.tool_data?.thought_number" class="action-badge">{{ event.tool_data.thought_number
                    }}/{{ event.tool_data.total_thoughts }}</span>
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

            <!-- Answer Event -->
            <div v-else-if="event.type === 'answer' && (event.done || (event.content && event.content.trim()))"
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

            <!-- Tool Call Event (non-thinking) -->
            <div v-else-if="event.type === 'tool_call'" class="tool-event">
              <div class="action-card" :class="{
                'action-pending': event.pending,
                'action-error': event.success === false,
                'reference-trigger': canOpenToolReferences(event)
              }"
                :role="canOpenToolReferences(event) ? 'button' : undefined"
                :tabindex="canOpenToolReferences(event) ? 0 : undefined"
                @click="handleActionCardClick(event)"
                @keydown.enter="handleActionCardClick(event)"
                @keydown.space.prevent="handleActionCardClick(event)"
              >
                <div class="action-header" @click.stop="handleActionHeaderClick(event)"
                  :class="{ 'no-results': !hasActionResult(event) }">
                  <div class="action-title">
                    <ChatTimelineIcon v-if="event.tool_name" class="action-title-icon" :name="getToolIconName(event.tool_name)" :active="!isSegmentDone && event.pending" />
                    <t-tooltip v-if="event.tool_name === 'todo_write' && event.tool_data?.steps"
                      :content="t('agent.updatePlan')" placement="top">
                      <span class="action-name">
                        {{ $t('agent.updatePlan') }}
                      </span>
                    </t-tooltip>
                    <t-tooltip v-else :content="getToolTitle(t, event)" placement="top">
                      <span class="action-name">{{ getToolTitle(t, event) }}</span>
                    </t-tooltip>
                    <span v-if="getSandboxDiffStat(event)" class="sandbox-diff-stat">
                      <span v-if="getSandboxDiffStat(event)?.added" class="diff-add">+{{ getSandboxDiffStat(event)?.added }}</span>
                      <span v-if="getSandboxDiffStat(event)?.removed" class="diff-del">-{{ getSandboxDiffStat(event)?.removed }}</span>
                    </span>
                    <button v-if="event.reasoning" type="button" class="action-reasoning-toggle"
                      :class="{ 'is-open': isEventExpanded(event.reasoning.id) }"
                      :title="t('agent.viewReasoning')" :aria-label="t('agent.viewReasoning')"
                      :aria-expanded="isEventExpanded(event.reasoning.id)"
                      @click.stop="toggleEvent(event.reasoning.id)" @keydown.enter.stop @keydown.space.stop>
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
                    <template v-for="(part, partIndex) in getPlanStatusItems(t, event)" :key="partIndex">
                      <ChatTimelineIcon width="14" height="14" :name="part.icon" :class="['status-icon', part.class]" />
                      <span>{{ part.label }} {{ part.count }}</span>
                      <span v-if="partIndex < getPlanStatusItems(t, event).length - 1" class="separator">·</span>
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
                  <BrowserToolDetails v-if="event.tool_name === 'local_browser'" :event="event" />
                  <div v-else-if="resolveToolDisplayType(event)" class="tool-result-wrapper">
                    <ToolResultRenderer :display-type="resolveToolDisplayType(event)" :tool-data="event.tool_data"
                      :output="toolResultOutput(event)" :arguments="event.arguments" :success="event.success" />
                  </div>

                  <div v-else-if="event.output" class="tool-output-wrapper">
                    <div class="fallback-header">
                      <span class="fallback-label">{{ $t('chat.rawOutputLabel') }}</span>
                    </div>
                    <div class="detail-output-wrapper">
                      <div class="detail-output">{{ event.output }}</div>
                    </div>
                  </div>
                  <div v-else-if="event.error" class="tool-error-wrapper">
                    <template v-if="getMemberFailure(event.error)">
                      <div class="tool-error-header">
                        <span class="tool-error-label">{{ $t('agentStream.memberFailure.title') }}</span>
                        <span class="tool-error-code">{{ getMemberFailure(event.error)!.code }}</span>
                      </div>
                      <dl class="tool-error-fields">
                        <div v-if="getMemberFailure(event.error)!.dispatch" class="tool-error-field">
                          <dt>{{ $t('agentStream.memberFailure.dispatch') }}</dt>
                          <dd>{{ getMemberFailure(event.error)!.dispatch }}</dd>
                        </div>
                        <div v-if="getMemberFailure(event.error)!.retryable !== undefined" class="tool-error-field">
                          <dt>{{ $t('agentStream.memberFailure.retryable') }}</dt>
                          <dd>{{ getMemberFailure(event.error)!.retryable ? $t('agentStream.memberFailure.yes') : $t('agentStream.memberFailure.no') }}</dd>
                        </div>
                        <div v-if="getMemberFailure(event.error)!.reason" class="tool-error-field">
                          <dt>{{ $t('agentStream.memberFailure.reason') }}</dt>
                          <dd>{{ getMemberFailure(event.error)!.reason }}</dd>
                        </div>
                        <div v-if="getMemberFailure(event.error)!.next" class="tool-error-field">
                          <dt>{{ $t('agentStream.memberFailure.next') }}</dt>
                          <dd>{{ getMemberFailure(event.error)!.next }}</dd>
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
                </div>
              </div>
            </div>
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
import { inject, ref, computed, type ComputedRef, watch, nextTick } from 'vue';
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
import { collaborationTasks, parseMemberFailure } from '@/utils/collaborationDisplay';
import { getAgentToolIconName } from '@/utils/agent-tool-icons';
import { getKnowledgeSearchSummaryHtml } from '@/utils/agent-tool-display';
import { getSandboxDiffStat as calculateSandboxDiffStat, getSandboxFilePreview, sandboxPreviewRemaining } from '@/utils/skillToolDisplay';
import { showLiveShellOutput } from '@/utils/shellProgress';
import { hydrateProtectedFileImages } from '@/utils/security';
import { vStableHtml } from '@/directives/stableHtml';
import type { ChatRequestDebugInfo } from '@/utils/chatRequestDebug';

import SandboxCommandProgress from '@/components/SandboxCommandProgress.vue';
import ToolResultRenderer from './ToolResultRenderer.vue';
import CollaborationTasks from './CollaborationTasks.vue';
import ProgressUpdates from './ProgressUpdates.vue';
import AgentInteractionCard from './agent-stream/AgentInteractionCard.vue';
import { resolveInteractionCardKind } from './agent-stream/interactionCardRegistry';
import OpenPageCard from './OpenPageCard.vue';
import PageEditCard from './PageEditCard.vue';
import ChatTimelineIcon from '@/components/ChatTimelineIcon.vue';
import ChatRequestInfoButton from '@/components/ChatRequestInfoButton.vue';
import ChatCitationFloat from '@/components/ChatCitationFloat.vue';
import picturePreview from '@/components/picture-preview.vue';
import ChatArtifactsDrawer from './ChatArtifactsDrawer.vue';
import ChatMemoryStep from './ChatMemoryStep.vue';
import BrowserToolDetails from './BrowserToolDetails.vue';

import MarkdownBlockList from './agentStream/MarkdownBlockList.vue';
import AgentAnswerToolbar from './agentStream/AgentAnswerToolbar.vue';
import AgentWikiDrawer from './agentStream/AgentWikiDrawer.vue';
import { useStreamArtifacts } from './agentStream/useStreamArtifacts.ts';
import { useStreamTimeline } from './agentStream/useStreamTimeline.ts';
import { useStreamMarkdown } from './agentStream/useStreamMarkdown.ts';
import { useAgentWikiDrawer } from './agentStream/useAgentWikiDrawer.ts';
import { useAgentStreamPresentation } from './agentStream/useAgentStreamPresentation.ts';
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
const getToolIconName = getAgentToolIconName;
const localizedToolName = (toolName?: string | null) => getLocalizedToolName(t, toolName);
const getMemberFailure = (error: unknown) => parseMemberFailure(error);

function byEvent<T>(project: (event: any) => T) {
  const entries = new WeakMap<object, ComputedRef<T>>();
  return (event: any): T => {
    if (!event || typeof event !== 'object') return project(event);
    let result = entries.get(event);
    if (!result) {
      result = computed(() => project(event));
      entries.set(event, result);
    }
    return result.value;
  };
}
const getSandboxDiffStat = byEvent(calculateSandboxDiffStat);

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

useStreamingHeightFloor(rootElement, computed(() => !isSegmentDone.value));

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
</style>

<!-- Inlined @import instead of <style src>: plugin-vue 6.0.6 keys unscoped
     src-style descriptors by the imported file path, so two SFCs sharing the
     same src style (this file and WikiBrowser.vue) overwrite each other's
     descriptor during the build and crash with "reading 'scoped'". -->
<style lang="less">
@import "@/components/css/wiki-graph-drawer.less";
</style>
