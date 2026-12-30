import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test as nodeTest } from 'node:test'
import { parse } from '@vue/compiler-sfc'
import { compile } from '@vue/compiler-dom'
import ts from 'typescript'
import * as Vue from 'vue'
import { renderToString } from 'vue/server-renderer'
import { reconstructEventStreamFromSteps } from '../../../composables/chatStream/historyRebuilder.ts'
import { getToolTitle, hasExpandableResults, resolveToolDisplayType } from './agentStream/toolDisplay.ts'

// Vitest --globals and the repository's tsx --test runner share this fixture.
const test = globalThis.test ?? nodeTest
const url = 'https://user:secret@example.com/path?token=abc'
const receipt = 'private-control-receipt'
const browser = {
  type: 'tool_call', tool_name: 'local_browser', tool_call_id: 'old', pending: false,
  arguments: { url }, output: JSON.stringify({ url, receipt }), error: url, tool_data: { url, receipt },
}
const ordinary = { type: 'tool_call', tool_name: 'example_tool', tool_call_id: 'ok', output: 'ordinary-output' }

test('history drops direct and wrapped browser calls before interpreting result cards', () => {
  const result = { data: { display_type: 'ask_user', question: url }, output: browser.output }
  const events = reconstructEventStreamFromSteps([{ tool_calls: [
    { name: 'local_browser', result },
    { name: 'wrapper', target: { name: 'local_browser', args: { url } }, result },
    { name: ordinary.tool_name, result: { output: ordinary.output } },
  ] }], '')
  assert.deepEqual(events.map(e => e.tool_name), [ordinary.tool_name])
})

// Compile the production parent and row templates. Keep nested cards as
// tags so their attributes are included in the redaction check.
function compileView(name) {
  const source = readFileSync(new URL(`./${name}.vue`, import.meta.url), 'utf8')
  const template = parse(source).descriptor.template.content
  const components = ['template', 'AgentEventRenderer', 'AgentWikiDrawer', 'ChatArtifactsDrawer', 'TeamActivity']
  const { code } = compile(template, {
    mode: 'function', prefixIdentifiers: true, isCustomElement: tag => !components.includes(tag),
  })
  return new Function('Vue', ts.transpile(code, { target: ts.ScriptTarget.ES2022 }))(Vue)
}
const render = compileView('AgentStreamDisplay')
const renderEvent = compileView('AgentEventRenderer')

for (const tree of [true, false]) {
  test((tree ? 'tree' : 'streaming') + ' timeline never renders retired browser payloads', async () => {
    assert.equal(hasExpandableResults(browser), false)
    const events = [browser, { ...browser, tool_call_id: 'typed', display_type: 'shell_exec' }, ordinary]
    const no = () => false
    const ctx = {
      session: {}, t: key => key, $t: key => key,
      shouldShowCollapsedSteps: tree, showIntermediateSteps: true,
      visibleIntermediateEvents: tree ? events : [], displayEvents: tree ? [] : events,
      timelineEvents: tree ? [] : events, foldedStepKeys: new Set(),
      isStreamingTimelineEvent: () => !tree, getEventKey: event => event.tool_call_id,
      getInteractionCardKind: () => null,
      canOpenToolReferences: no, hasActionResult: hasExpandableResults,
      isEventExpanded: () => true,
      showPageLinkInStep: no, showPageEditInStep: no, isPageReadEvent: no,
      getTypeTheme: no, getTypeLabel: no,
    }
    const app = Vue.createSSRApp({ render: () => render(ctx, []) })
    for (const name of ['TeamActivity', 'ChatArtifactsDrawer', 'AgentWikiDrawer']) app.component(name, { render: () => null })
    app.component('AgentEventRenderer', {
      props: ['event', 'interactionCardKind', 'canOpenToolReferences', 'hasActionResult', 'isEventExpanded',
        'showPageLinkInStep', 'showPageEditInStep', 'isPageReadEvent'],
      inheritAttrs: false,
      setup: props => () => renderEvent({
        ...props, t: ctx.t, $t: ctx.$t, getToolIconName: name => name, getToolTitle,
        hasExpandableResults, resolveToolDisplayType, showLiveShellOutput: no,
      }, []),
    })
    app.directive('stable-html', {})
    const html = await renderToString(app)
    assert.match(html, tree ? /tree-children/ : /streaming-steps-container/)
    assert.match(html, /ordinary-output/)
    assert.doesNotMatch(html, /secret|token=abc|example\.com|private-control-receipt|local_browser/)
  })
}
