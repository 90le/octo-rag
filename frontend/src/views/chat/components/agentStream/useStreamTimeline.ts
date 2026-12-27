import { computed, ref, watch, type ComputedRef, type Ref } from 'vue';
import { isAssistantTurnComplete } from '@/utils/steerStreamFork';
import { isAwaitingInput } from '@/composables/useChatStreamHandler';
import { useDeferredTimelineCompletion } from '@/composables/useChatScrollFollow';
import {
  attachReasoningToTools,
  earlierStepKeys,
  foldProgressIntoThinking,
  groupProgressUpdates,
} from '@/utils/agentTimelinePresentation';
import {
  collaborationActivity,
  collaborationTimeline,
  collaborationWaitState,
  countToolCalls,
  isUnresolvedCollaborationPrompt,
} from '@/utils/collaborationDisplay';
import { isAssistantPageLink } from '@/utils/assistantPageLink';
import { thinkingEqualsAnswer } from '@/utils/finalAnswer';
import { formatDuration, sanitizeForDisplay } from './toolDisplay.ts';
import i18n from '@/i18n';

export interface UseStreamTimelineOptions {
  session: () => Record<string, any> | undefined;
  ragMode: () => boolean | undefined;
  readingHistory: Ref<boolean>;
  hasCollaborationTasks: ComputedRef<boolean>;
  hasTeamPanel: ComputedRef<boolean>;
  hideApprovalFromTimeline: (event: any) => boolean;
  t: (key: string, params?: Record<string, unknown>) => string;
  onAfterToggleIntermediate?: () => void;
}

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

export function useStreamTimeline(options: UseStreamTimelineOptions) {
  const eventStream = computed(() => options.session()?.agentEventStream || []);
  const expandedEvents = ref<Set<string>>(new Set());

  const isEventExpanded = (eventId: string): boolean => expandedEvents.value.has(eventId);

  const toggleEvent = (eventId: string) => {
    if (expandedEvents.value.has(eventId)) {
      expandedEvents.value.delete(eventId);
    } else {
      expandedEvents.value.add(eventId);
    }
  };

  const activeThinkingIds = ref<Set<string>>(new Set());
  const isThinkingActive = (eventId: string): boolean => activeThinkingIds.value.has(eventId);

  const deferredThinkingFolds = new Set<string>();
  const userExpandedThinking = ref<Set<string>>(new Set());
  const isLiveThinking = (eventId: string): boolean => !userExpandedThinking.value.has(eventId);

  const toggleThinking = (eventId: string) => {
    if (expandedEvents.value.has(eventId) && !userExpandedThinking.value.has(eventId)) {
      userExpandedThinking.value.add(eventId);
      return;
    }
    toggleEvent(eventId);
    if (expandedEvents.value.has(eventId)) userExpandedThinking.value.add(eventId);
    else userExpandedThinking.value.delete(eventId);
  };

  const trailingThinkingIds = computed(() => {
    const stream = eventStream.value;
    const ids = new Set<string>();
    for (let i = stream.length - 1; i >= 0; i--) {
      const event = stream[i];
      if (!event) continue;
      if (event.type !== 'thinking' && !(event.type === 'tool_call' && event.tool_name === 'thinking')) break;
      const id = event.type === 'thinking' ? event.event_id : event.tool_call_id;
      if (id) ids.add(id);
    }
    return ids;
  });

  watch([trailingThinkingIds, options.readingHistory], ([newActiveIds]) => {
    for (const id of newActiveIds) expandedEvents.value.add(id);

    for (const oldId of activeThinkingIds.value) {
      if (!newActiveIds.has(oldId)) deferredThinkingFolds.add(oldId);
    }
    if (!options.readingHistory.value) {
      for (const id of deferredThinkingFolds) {
        if (!newActiveIds.has(id) && !userExpandedThinking.value.has(id)) expandedEvents.value.delete(id);
      }
      deferredThinkingFolds.clear();
    }
    activeThinkingIds.value = newActiveIds;
  }, { immediate: true });

  const showIntermediateSteps = ref(false);

  const toggleIntermediateSteps = () => {
    showIntermediateSteps.value = !showIntermediateSteps.value;
    options.onAfterToggleIntermediate?.();
  };

  const hasAnswerStarted = computed(() => {
    const stream = eventStream.value;
    if (!stream || !Array.isArray(stream)) return false;
    return stream.some((e: any) => e.type === 'answer' && !e.superseded && e.content && e.content.trim());
  });

  const agentDurationMs = computed(() =>
    eventStream.value.find((e: any) => e.type === 'agent_complete' && e.total_duration_ms)?.total_duration_ms || 0,
  );

  const isConversationDone = computed(
    () => isAssistantTurnComplete(options.session()) && !isAwaitingInput(options.session()),
  );
  const timelineCompleted = useDeferredTimelineCompletion(isConversationDone, options.readingHistory);
  const isSegmentDone = computed(() => Boolean(options.session()?.steerForked) || isConversationDone.value);
  const collaborationWait = computed(() => collaborationWaitState(eventStream.value, isSegmentDone.value));
  const childActivity = computed(() =>
    options.ragMode() || options.hasTeamPanel.value
      ? undefined
      : collaborationActivity(eventStream.value, options.session()?.collaborationStatus, isSegmentDone.value),
  );

  const wasUserStopped = computed(() => eventStream.value.some((e: any) => e.type === 'stop'));

  const isThinkingLikeEvent = (event: any): boolean => {
    if (event.type === 'thinking') return true;
    if (event.type === 'tool_call' && event.tool_name === 'thinking') return true;
    return false;
  };

  const getThinkingContent = (event: any): string => {
    if (event.type === 'thinking') return event.content || '';
    if (event.type === 'tool_call' && event.tool_name === 'thinking') {
      return event.tool_data?.thought || event.output || '';
    }
    return '';
  };

  const translateSanitize = (key: string) => i18n.global.t(key);
  const getThinkingSummary = byEvent((event: any): string => {
    const content = getThinkingContent(event);
    if (!content) return '';
    const cleaned = sanitizeForDisplay(content, translateSanitize)
      .replace(/^#+\s+/gm, '')
      .replace(/\*\*/g, '')
      .replace(/\*/g, '')
      .replace(/`/g, '')
      .replace(/\n+/g, ' ')
      .trim();
    if (cleaned.length <= 50) return cleaned;
    return cleaned.slice(0, 50) + '...';
  });

  const buildFullEventList = (stream: any[]) => {
    const askedCalls = new Set(
      stream
        .filter((e: any) => e?.type === 'agent_prompt_required' && e.tool_call_id)
        .map((e: any) => e.tool_call_id),
    );
    const validStream = stream.filter((e: any) => e && typeof e === 'object' && e.type);
    let lastTask: string | null = null;
    const result: any[] = [];

    for (let i = 0; i < validStream.length; i++) {
      const event = validStream[i];
      if (event.type === 'tool_call' && event.tool_name === 'todo_write' && event.tool_data?.task) {
        const currentTask = event.tool_data.task;
        if (lastTask === null || currentTask !== lastTask) {
          result.push({
            type: 'plan_task_change',
            task: currentTask,
            event_id: `plan-task-change-${event.tool_call_id || i}`,
            timestamp: event.timestamp || Date.now(),
          });
        }
        lastTask = currentTask;
      }

      if (isThinkingLikeEvent(event) && result.length > 0) {
        const prev = result[result.length - 1];
        if (isThinkingLikeEvent(prev)) {
          const prevContent = prev._mergedContent || getThinkingContent(prev);
          const curContent = getThinkingContent(event);

          if (curContent && prevContent && prevContent.includes(curContent)) {
            continue;
          }
          if (curContent && prevContent && curContent.includes(prevContent)) {
            result[result.length - 1] = {
              type: 'thinking',
              event_id: prev.event_id,
              content: curContent,
              thinking: prev.thinking || event.thinking,
              timestamp: prev.timestamp,
              _mergedContent: curContent,
            };
            continue;
          }

          const merged = [prevContent, curContent].filter(Boolean).join('\n\n');
          result[result.length - 1] = {
            type: 'thinking',
            event_id: prev.event_id,
            content: merged,
            thinking: prev.thinking || event.thinking,
            timestamp: prev.timestamp,
            _mergedContent: merged,
          };
          continue;
        }
      }

      result.push(event);
    }

    const folded = collaborationTimeline(
      foldProgressIntoThinking(result),
      options.session()?.collaborationStatus,
      isSegmentDone.value,
      options.hasTeamPanel.value,
    ).filter((e: any) => !(e.type === 'tool_call' && askedCalls.has(e.tool_call_id)));

    return groupProgressUpdates(folded.filter((e: any) => {
      if (e.type !== 'thinking') return true;
      const content = typeof e.content === 'string' ? e.content : '';
      const title = typeof e.title === 'string' ? e.title : '';
      return content.trim().length > 0 || title.trim().length > 0;
    }));
  };

  const fullEventList = computed(() => buildFullEventList(eventStream.value));

  const finalContent = computed(() => {
    const stream = eventStream.value;
    if (!stream || stream.length === 0) return null;
    if (!isSegmentDone.value) return null;

    const answerEvents = stream.filter((e: any) => e.type === 'answer' && !e.superseded);
    const hasAnswerContent = answerEvents.some((e: any) => e.content && e.content.trim());
    if (hasAnswerContent) return { type: 'answer' };

    if (shouldShowCollapsedSteps.value) return null;
    const wasStopped = stream.some((e: any) => e.type === 'stop');
    if (wasStopped) return null;

    const thinkingEvents = stream.filter((e: any) => e.type === 'thinking' && e.content && e.content.trim());
    if (thinkingEvents.length > 0) {
      const lastThinking = thinkingEvents[thinkingEvents.length - 1];
      const doneAnswer = answerEvents.find((e: any) => e.done === true);
      return {
        type: 'thinking',
        event_id: lastThinking.event_id,
        showAnswerToolbar: !!doneAnswer,
      };
    }

    return null;
  });

  const hiddenThinkingEventIds = computed<Set<string>>(() => {
    const hidden = new Set<string>();
    const stream = eventStream.value;
    if (!stream || !Array.isArray(stream)) return hidden;

    const final = finalContent.value;
    if (final && final.type === 'thinking') {
      const hasRealAnswer = stream.some(
        (e: any) => e.type === 'answer' && !e.superseded && e.content && e.content.trim(),
      );
      if (!hasRealAnswer && final.event_id) {
        hidden.add(final.event_id);
      }
    }

    const answerContent = stream
      .filter((e: any) => e.type === 'answer' && !e.superseded && e.content)
      .map((e: any) => e.content)
      .join('');
    if (answerContent.trim()) {
      const merged = fullEventList.value;
      for (const e of merged) {
        if (e.type !== 'thinking' || !e.event_id) continue;
        if (hidden.has(e.event_id)) continue;
        const bodyMatches = e.content && thinkingEqualsAnswer(e.content, answerContent);
        const titleOnlyMatches = e.title && !(e.content && e.content.trim()) &&
          thinkingEqualsAnswer(e.title, answerContent);
        if (bodyMatches || titleOnlyMatches) {
          hidden.add(e.event_id);
        }
      }
    }

    return hidden;
  });

  const intermediateEvents = computed(() => {
    const stream = eventStream.value;
    if (!stream || !Array.isArray(stream)) return [];
    const result = fullEventList.value;
    const hidden = hiddenThinkingEventIds.value;
    return result.filter((e: any) => {
      if (e.type === 'answer' || e.type === 'agent_complete') return false;
      if (options.hideApprovalFromTimeline(e)) return false;
      if (e.type === 'user_message_injected') return false;
      if (e.type === 'thinking' && e.event_id && hidden.has(e.event_id)) return false;
      return true;
    });
  });

  const canAttachReasoning = (event: any): boolean =>
    event.thinking !== true && !isThinkingActive(event.event_id) && !isEventExpanded(event.event_id);

  const visibleIntermediateEvents = computed(() =>
    attachReasoningToTools(intermediateEvents.value, canAttachReasoning),
  );

  const intermediateStepsCount = computed(() => {
    if (!hasAnswerStarted.value && !isSegmentDone.value && !options.hasCollaborationTasks.value) return 0;
    return intermediateEvents.value.filter(
      (e: any) => e.type === 'thinking' || e.type === 'progress' || e.type === 'tool_call' || e.type === 'child_task' || e.type === 'agent_prompt_required',
    ).length;
  });

  const reasoningRoundsCount = computed(() => {
    if (!hasAnswerStarted.value && !isSegmentDone.value && !options.hasCollaborationTasks.value) return 0;
    return intermediateEvents.value.filter((e: any) => e.type === 'thinking').length;
  });

  const toolCallsCount = computed(() => {
    if (!hasAnswerStarted.value && !isSegmentDone.value && !options.hasCollaborationTasks.value) return 0;
    return countToolCalls(eventStream.value);
  });

  const intermediateStepsSummary = computed(() => {
    if (!eventStream.value) return '';
    const rounds = reasoningRoundsCount.value;
    const tools = toolCallsCount.value;
    const elapsed = agentDurationMs.value;
    const parts: string[] = [];
    if (rounds > 0) parts.push(options.t('agent.reasoningRounds', { rounds }));
    if (tools > 0) parts.push(options.t('agent.toolCalls', { tools }));
    if (parts.length === 0) {
      parts.push(options.t('agent.stepsCompleted', { steps: intermediateStepsCount.value }));
    }
    if (elapsed > 0) {
      parts.push(options.t('agent.durationSuffix', { duration: formatDuration(elapsed) }));
    }
    return parts.join(options.t('agent.stepSummarySeparator'));
  });

  const intermediateStepsSummaryHtml = computed(() => intermediateStepsSummary.value);

  const shouldShowCollapsedSteps = computed(() => {
    if (options.ragMode()) return false;
    const hasSteps = intermediateStepsCount.value > 0;
    return hasSteps && timelineCompleted.value;
  });

  const displayEvents = computed(() => {
    const stream = eventStream.value;
    if (!stream || !Array.isArray(stream)) return [];

    const result = fullEventList.value.filter(
      (e: any) => e.type !== 'user_message_injected' && !options.hideApprovalFromTimeline(e),
    );

    if (options.ragMode()) {
      return result.filter((e: any) => e.type === 'answer');
    }

    if (!timelineCompleted.value) {
      return result;
    }

    const foregroundEvents = result.filter((e: any) => e.type === 'answer');
    if (foregroundEvents.length > 0) {
      return foregroundEvents;
    }

    if (shouldShowCollapsedSteps.value) {
      return [];
    }

    const final = finalContent.value;
    if (!final) {
      return result;
    }

    if (final.type === 'thinking') {
      const thinking = result.find((e: any) =>
        e.type === 'thinking' && e.event_id === final.event_id,
      );
      if (!thinking || !thinking.content) return result;
      return [{
        type: 'answer',
        event_id: thinking.event_id,
        content: thinking.content,
        done: true,
        _promoted_from_thinking: true,
      }];
    }

    return result;
  });

  const timelineEvents = computed(() => attachReasoningToTools(displayEvents.value, canAttachReasoning));

  const hasPendingStreamingActivity = computed(() => {
    return displayEvents.value.some((event: any) => {
      if (!event) return false;
      if (event.pending === true) return true;
      if (event.type === 'thinking' && (event.thinking === true || isThinkingActive(event.event_id))) {
        return true;
      }
      return isUnresolvedCollaborationPrompt(event);
    });
  });

  const showAgentActivityIndicator = computed(() => {
    if (isSegmentDone.value) return false;
    if (options.ragMode() || hasAnswerStarted.value) return false;
    if (collaborationWait.value === 'waiting') return false;
    return !hasPendingStreamingActivity.value;
  });

  const isStreamingTimelineEvent = (event: any): boolean =>
    !isConversationDone.value && event?.type && event.type !== 'answer';

  const showStreamingTimeline = computed(() =>
    displayEvents.value.some((event: any) => isStreamingTimelineEvent(event))
    || showAgentActivityIndicator.value
    || Boolean(childActivity.value),
  );

  const lastStreamingTimelineEventIndex = computed(() => {
    if (isConversationDone.value) return -1;
    for (let i = timelineEvents.value.length - 1; i >= 0; i -= 1) {
      if (isStreamingTimelineEvent(timelineEvents.value[i])) return i;
    }
    return -1;
  });

  const hasDoneAnswerContent = computed(() => {
    const stream = eventStream.value;
    if (!stream || stream.length === 0) return false;
    return stream.some((e: any) => e.type === 'answer' && e.done && e.content && e.content.trim());
  });

  const isPageLinkEvent = (event: any): boolean =>
    event?.type === 'tool_call'
    && (event.tool_name === 'open_page' || event.tool_name === 'view_page')
    && !event.pending
    && event.success !== false
    && isAssistantPageLink(event.tool_data);

  const pinnedAnswerEvent = computed(() => {
    if (!isConversationDone.value) return null;
    const events = displayEvents.value;
    for (let i = events.length - 1; i >= 0; i--) {
      if (events[i]?.type === 'answer') return events[i];
    }
    return null;
  });

  const pinnedPageLinks = computed(() => {
    if (!pinnedAnswerEvent.value) return [];
    return eventStream.value.filter(isPageLinkEvent);
  });

  const showPageLinkInStep = (event: any): boolean =>
    isPageLinkEvent(event) && pinnedPageLinks.value.length === 0;

  const isPageEditEvent = (event: any): boolean =>
    event?.type === 'tool_call'
    && event.tool_name === 'fill_page'
    && !event.pending
    && event.success !== false
    && Array.isArray(event.tool_data?.applied)
    && !!event.tool_call_id;

  const pinnedPageEdits = computed(() => {
    if (!pinnedAnswerEvent.value) return [];
    return eventStream.value.filter(isPageEditEvent);
  });

  const showPageEditInStep = (event: any): boolean =>
    isPageEditEvent(event) && pinnedPageEdits.value.length === 0;

  const isPageReadEvent = (event: any): boolean =>
    event?.type === 'tool_call'
    && (event.tool_name === 'read_page' || event.tool_name === 'select_tab')
    && !event.pending
    && event.success !== false
    && !!event.tool_data?.location;

  const getEventKey = (event: any, index: number): string => {
    if (!event) return `event-${index}`;
    if (event.event_id) return `event-${event.event_id}`;
    if (event.type === 'tool_approval_required' && event.pending_id) {
      return `approval-${event.pending_id}`;
    }
    if (event.type === 'mcp_oauth_required' && event.pending_id) {
      return `mcp-oauth-${event.pending_id}`;
    }
    if (event.type === 'agent_prompt_required' && event.pending_id) {
      return `prompt-${event.pending_id}`;
    }
    if (event.tool_call_id) return `tool-${event.tool_call_id}`;
    return `event-${index}-${event.type || 'unknown'}`;
  };

  const isStickyStep = (event: any): boolean =>
    event.pending === true ||
    event.type === 'child_task' ||
    ['tool_approval_required', 'mcp_oauth_required', 'agent_prompt_required', 'ask_user'].includes(event.type) ||
    (event.type === 'thinking' && (event.thinking === true || isThinkingActive(event.event_id)));

  const earlierStepTargets = computed(() => earlierStepKeys(
    timelineEvents.value.map((event: any, index: number) => ({
      key: getEventKey(event, index),
      step: isStreamingTimelineEvent(event),
      sticky: isStickyStep(event),
    })),
  ));

  const earlierStepsExpanded = ref(false);
  const foldedStepKeys = ref<Set<string>>(new Set());
  watch([earlierStepTargets, options.readingHistory], ([targets, reading]) => {
    if (!reading && !earlierStepsExpanded.value) foldedStepKeys.value = new Set(targets);
  }, { immediate: true });
  watch(earlierStepsExpanded, (expanded) => {
    foldedStepKeys.value = expanded ? new Set() : new Set(earlierStepTargets.value);
  });

  const earlierStepsCount = computed(() =>
    earlierStepsExpanded.value ? earlierStepTargets.value.length : foldedStepKeys.value.size,
  );

  return {
    eventStream,
    expandedEvents,
    isEventExpanded,
    toggleEvent,
    activeThinkingIds,
    isThinkingActive,
    userExpandedThinking,
    isLiveThinking,
    toggleThinking,
    trailingThinkingIds,
    showIntermediateSteps,
    toggleIntermediateSteps,
    hasAnswerStarted,
    agentDurationMs,
    isConversationDone,
    timelineCompleted,
    isSegmentDone,
    collaborationWait,
    childActivity,
    wasUserStopped,
    hasPendingStreamingActivity,
    showAgentActivityIndicator,
    isStreamingTimelineEvent,
    showStreamingTimeline,
    lastStreamingTimelineEventIndex,
    hasDoneAnswerContent,
    finalContent,
    intermediateStepsCount,
    reasoningRoundsCount,
    toolCallsCount,
    intermediateStepsSummary,
    intermediateStepsSummaryHtml,
    shouldShowCollapsedSteps,
    getThinkingSummary,
    fullEventList,
    hiddenThinkingEventIds,
    intermediateEvents,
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
  };
}
