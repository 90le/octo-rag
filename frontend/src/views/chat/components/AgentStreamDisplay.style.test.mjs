import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'
import test from 'node:test'
import vm from 'node:vm'
import { computed, reactive, ref } from 'vue'
import { isAssistantTurnComplete } from '../../../utils/steerStreamFork.ts'

import { useDeferredTimelineCompletion } from '../../../composables/useChatScrollFollow.ts'
import { collaborationWaitState, collaborationActivity } from '../../../utils/collaborationDisplay.ts'

const here = dirname(fileURLToPath(import.meta.url))
const source = readFileSync(join(here, 'AgentStreamDisplay.vue'), 'utf8')
const renderer = readFileSync(join(here, 'AgentEventRenderer.vue'), 'utf8')
const styleSource = readFileSync(join(here, 'agentStream/agent-stream-display.less'), 'utf8')
const wikiDrawerSource = readFileSync(join(here, 'agentStream/AgentWikiDrawer.vue'), 'utf8')
const timelineSource = readFileSync(join(here, 'agentStream/useStreamTimeline.ts'), 'utf8')
const toolDisplaySource = readFileSync(join(here, 'agentStream/toolDisplay.ts'), 'utf8')

test('both timelines use the shared event renderer and retain tree positioning', () => {
  const [collapsed, live] = source.split('v-for="(event, index) in timelineEvents"')
  assert.match(collapsed, /in visibleIntermediateEvents"[\s\S]*<AgentEventRenderer\s+:event="event"/)
  assert.match(live, /<AgentEventRenderer\s+v-else-if="event.type !== 'answer'"\s+:event="event"/)
  for (const branch of [collapsed, live]) {
    assert.match(branch, /<AgentEventRenderer\b[^>]*@dom-updated="handleEventDomUpdated"/)
  }
  assert.match(source, /const \{ remeasure: remeasureHeightFloor \} = useStreamingHeightFloor\(rootElement,/)
  assert.match(source, /const handleEventDomUpdated = \(\) => \{\s*scheduleEnhancements\(\);\s*remeasureHeightFloor\(\);\s*\}/)
  assert.match(source, /\.tree-child :deep\(\.action-title-icon\)\s*\{\s*position: absolute;\s*left: -42px;\s*top: 3px;/)
  assert.match(source, /\.tree-child :deep\(\.thinking-event-card \.action-title\)\s*\{\s*position: static;/)
  assert.match(renderer, /@import '@\/components\/css\/chat-timeline-loading.less'/)
  assert.match(renderer, /\.chat-citation-pills\(\)/)
  assert.equal(renderer.match(/\.chat-markdown-images\(\)/g)?.length, 2)
  assert.match(renderer, /\.thinking-live-window[\s\S]*&\.is-overflowing/)
})

test('streamed responses do not mount a hidden Wiki drawer that steals composer focus', () => {
  assert.match(source, /<AgentWikiDrawer\s+v-model:visible="wikiDrawerVisible"/)
  assert.match(wikiDrawerSource, /<t-drawer\s+v-if="visible"\s+:visible="visible"/)
})

test('steer seals animation while keeping the preceding timeline open without completion', () => {
  const doneStart = timelineSource.indexOf('const isConversationDone =')
  const doneEnd = timelineSource.indexOf('\n  const collaborationWait =', doneStart)
  const stateBlock = timelineSource.slice(doneStart, doneEnd)
    .replaceAll('options.session()', 'props.session')
    .replaceAll('options.readingHistory', 'readingHistory')
  const collapseStart = timelineSource.indexOf('const shouldShowCollapsedSteps =')
  const collapseEnd = timelineSource.indexOf('\n  const displayEvents =', collapseStart)
  const collapseBlock = timelineSource.slice(collapseStart, collapseEnd)
    .replaceAll('options.ragMode()', 'props.ragMode')
  const props = reactive({ ragMode: false, session: { steerForked: true, is_completed: true } })
  const state = vm.runInNewContext(`${stateBlock}\n${collapseBlock}\n({ isConversationDone, isSegmentDone, shouldShowCollapsedSteps })`, {
    props, computed, isAssistantTurnComplete, intermediateStepsCount: { value: 2 },
    useDeferredTimelineCompletion, readingHistory: ref(false), eventStream: ref([]),
    collaborationWaitState, collaborationActivity,
    isAwaitingInput: (m) => m?.run_state === 'awaiting_input',
  })
  assert.equal(state.isSegmentDone.value, true)
  assert.equal(state.isConversationDone.value, false)
  assert.equal(state.shouldShowCollapsedSteps.value, false)
  props.session.steerForked = false
  assert.equal(state.isConversationDone.value, true)
  assert.equal(state.shouldShowCollapsedSteps.value, true)
  props.session.run_state = 'awaiting_input'
  assert.equal(state.isConversationDone.value, false)
  assert.equal(state.shouldShowCollapsedSteps.value, false)
})

test('agent steps use compact muted timeline styling', () => {
  const theme = readFileSync(join(here, '../../../components/css/chat-timeline-theme.less'), 'utf8')
  assert.match(styleSource, /\.chat-timeline-theme\(\)/)
  assert.match(theme, /--agent-step-text-size:\s*14px/)
  assert.match(theme, /--agent-step-summary-size:\s*13px/)
  assert.match(theme, /--agent-step-icon-color:\s*var\(--agent-step-color\)/)
  assert.match(styleSource, /max-height:\s*none/)
  assert.match(styleSource, /overflow-y:\s*visible/)
  assert.match(styleSource, /\.tree-root \.action-name\s*\{[\s\S]*font-size:\s*(?:14px|var\(--app-text-base\))/)
  assert.match(styleSource, /\.tree-child \.action-title-icon\s*\{[\s\S]*position:\s*absolute/)
  assert.doesNotMatch(source + renderer + styleSource, /maskIconStyle|icon-mask|<BrowserIcon/)
  assert.match(renderer, /<ChatTimelineIcon v-if="event.tool_name"/)
})

test('expanded agent step log keeps model thinking in the tool timeline', () => {
  assert.match(timelineSource, /visibleIntermediateEvents\s*=\s*computed\(\(\) =>\s*attachReasoningToTools\(intermediateEvents\.value, canAttachReasoning\)/)
  assert.match(source, /v-for="\(event, index\) in timelineEvents"/)
  assert.match(renderer, /class="action-reasoning thinking-detail-content markdown-content"/)
  assert.match(source, /v-for="\(event, index\) in visibleIntermediateEvents"/)
})

test('streaming log renders reasoning alongside tool calls', () => {
  assert.match(timelineSource, /if \(!timelineCompleted\.value\)\s*\{\s*return result;\s*\}/)
})

test('expanded model reasoning stays inline without a separate thinking title', () => {
  assert.match(renderer, /class="thinking-inline-content markdown-content"/)
  assert.match(renderer, /class="thinking-inline-markdown" v-html="renderMarkdownContent\(event\.content\)"/)
  assert.match(renderer, /event\.title && event\.content && isEventExpanded\(event\.event_id\)/)
  assert.match(renderer, /\.thinking-inline-title\s*\{[\s\S]*align-items:\s*flex-start/)
  assert.match(renderer, /\.thinking-inline-content\s*\{[\s\S]*margin-top:\s*0/)
  assert.doesNotMatch(styleSource + renderer, /\.thinking-inline-title > \.action-title-icon/)
  assert.match(styleSource, /\.tree-child \.thinking-event-card \.action-title\s*\{[\s\S]*position:\s*static/)
})

test('streaming tool log uses the same timeline structure', () => {
  assert.match(source, /'is-streaming-timeline': showStreamingTimeline/)
  assert.match(source, /'tree-child': isStreamingTimelineEvent\(event\)/)
  assert.match(source, /class="tree-child tree-child-last streaming-loading-node"/)
  assert.match(styleSource, /chat-timeline-loading\.less/)
  assert.match(timelineSource, /lastStreamingTimelineEventIndex\s*=\s*computed/)
})

test('final done row uses an existing common translation key', () => {
  assert.match(source, /t\(wasUserStopped \? 'input\.messages\.stopSuccess' : 'common\.finish'\)/)
  assert.doesNotMatch(source + renderer, /\$t\('common\.done'\)/)
  assert.match(source, /'tree-child-last': !isSegmentDone && index === visibleIntermediateEvents\.length - 1/)
})

test('tool rows use line icon names instead of legacy asset masks', () => {
  assert.match(renderer, /getAgentToolIconName/)
  assert.match(renderer, /:name="getToolIconName\(event\.tool_name\)"/)
  assert.match(toolDisplaySource, /wiki_search: 'agentEditor\.tools\.wikiSearch'/)
  assert.match(toolDisplaySource, /wiki_read_page: 'agentEditor\.tools\.wikiReadPage'/)
  assert.match(toolDisplaySource, /wiki_read_source_doc: 'agentStream\.tools\.wikiReadSourceDoc'/)
  assert.match(toolDisplaySource, /list_sandbox_files: 'agentStream\.tools\.listSandboxFiles'/)
  assert.match(toolDisplaySource, /read_sandbox_file: 'agentStream\.tools\.readSandboxFile'/)
  assert.match(toolDisplaySource, /write_sandbox_file: 'agentStream\.tools\.writeSandboxFile'/)
  assert.match(toolDisplaySource, /edit_sandbox_file: 'agentStream\.tools\.editSandboxFile'/)
  assert.match(toolDisplaySource, /getReadSkillTarget/)
  assert.match(toolDisplaySource, /tool_name === 'list_sandbox_files'/)
  assert.match(toolDisplaySource, /toolName === 'get_document_content' \|\| toolName === 'wiki_read_source_doc'/)
  assert.doesNotMatch(source + renderer + toolDisplaySource, /getToolIcon\(event\.tool_name\)/)
})

test('rag mode delegates pre-answer loading to pipeline and adds no row after answer starts', () => {
  assert.match(timelineSource, /if \(options\.ragMode\(\) \|\| hasAnswerStarted\.value\) return false/)
  assert.match(source, /v-if="displayEvents\.length > 0 \|\| showMemoryRow \|\| showAgentActivityIndicator \|\| childActivity"/)
  assert.doesNotMatch(source + renderer, /ChatActivityIndicator/)
})

test('rag mode keeps model thinking out of the answer stream component', () => {
  const displayEventsBlock = timelineSource.slice(
    timelineSource.indexOf('const displayEvents = computed'),
    timelineSource.indexOf('const timelineEvents = computed'),
  )
  assert.match(displayEventsBlock, /if \(options\.ragMode\(\)\)\s*\{[\s\S]*e\.type === 'answer'/)
  assert.doesNotMatch(
    displayEventsBlock,
    /attachment_parsing/,
  )
  assert.doesNotMatch(
    displayEventsBlock,
    /if \(options\.ragMode\(\)\)\s*\{[\s\S]*e\.type === 'answer' \|\| e\.type === 'thinking'/,
  )
})

test('only the collapsed root summary shows an expand chevron', () => {
  assert.match(source, /tree-root-summary[\s\S]*class="action-show-icon"/)
  assert.match(source, /showIntermediateSteps \? 'chevron-down' : 'chevron-right'/)
  assert.doesNotMatch(source + renderer, /isEventExpanded\(event\.tool_call_id\) \? 'chevron/)
  assert.doesNotMatch(source + renderer, /isEventExpanded\(event\.event_id\) \? 'chevron/)
})

// Recalled memory is one more thing the turn did before answering, so it rides
// the same timeline as the steps instead of sitting in a card above them. It has
// to travel into the collapsed tree with them, and appear exactly once.
test('recalled memory rides the agent timeline as its leading row', () => {
  const template = source.split('<script')[0]
  assert.equal((template.match(/<ChatMemoryStep/g) || []).length, 2)
  assert.match(template, /<div v-if="showIntermediateSteps" class="tree-children">\s*\n\s*<ChatMemoryStep/)
  assert.match(template, /<ChatMemoryStep\s*\n\s*v-if="showMemoryRow"/)
  assert.match(template, /<ChatMemoryStep[\s\S]*?:is-last="memoryIsLast"/)
  assert.match(source, /!props\.ragMode && hasMemory\.value && !shouldShowCollapsedSteps\.value/)
  assert.match(
    source,
    /const memoryIsLast = computed\([\s\S]*lastStreamingTimelineEventIndex\.value === -1/,
  )
})

test('pending tool rows do not render an extra axis dot', () => {
  assert.doesNotMatch(styleSource + renderer, /&\.action-pending\s*\{[\s\S]*&::after/)
})

test('agent mode shows a native placeholder before answer whenever nothing is pending', () => {
  assert.match(timelineSource, /if \(isSegmentDone\.value\) return false/)
  assert.match(timelineSource, /return !hasPendingStreamingActivity\.value/)
  assert.match(timelineSource, /const hasPendingStreamingActivity = computed/)
  assert.match(timelineSource, /event\.thinking === true \|\| isThinkingActive\(event\.event_id\)/)
  assert.match(
    timelineSource,
    /return isUnresolvedCollaborationPrompt\(event\)/,
  )
  assert.match(source, /class="action-card action-pending"/)
  assert.match(source, /childActivity \? 'agentStream\.collaboration\.waiting' : 'chat\.thinkingAlt'/)
  assert.match(styleSource, /chat-timeline-loading\.less/)
})
