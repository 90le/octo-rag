import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { createSSRApp } from 'vue'
import { compileScript, parse } from 'vue/compiler-sfc'
import { renderToString } from 'vue/server-renderer'
import { getKnowledgeSearchSummaryHtml } from '../../../utils/agent-tool-display.ts'
import { synthesizeRagPipelineToolEvents } from '../../../utils/rag-pipeline-history.ts'

const source = readFileSync(new URL('./AgentStreamDisplay.vue', import.meta.url), 'utf8')
const renderer = readFileSync(new URL('./AgentEventRenderer.vue', import.meta.url), 'utf8')
const { descriptor, errors } = parse(renderer)
assert.deepEqual(errors, [])

// Both timelines delegate to this production search outlet.
// Keep their v-if and v-html directives so a stale local counter fails here.
function searchOutlets(node) {
  const isKnowledgeSearch = node.props?.some(
    p => p.name === 'if' && p.exp?.content.includes('knowledge_search'),
  )
  if (isKnowledgeSearch && node.props.some(p => p.value?.content === 'search-results-summary-fixed')) {
    return [node.loc.source]
  }
  return (node.children ?? []).flatMap(searchOutlets)
}

const t = (key, args) => key === 'agentStream.search.foundResultsFromFiles'
  ? args.count + ' results in ' + args.files + ' files'
  : key

test('live and historical search steps count distinct documents in both timeline layouts', async () => {
  assert.equal(source.match(/<AgentEventRenderer\b/g)?.length, 2)
  const [tree, liveTimeline] = source.split('in timelineEvents"')
  assert.match(tree, /in visibleIntermediateEvents"[\s\S]*<AgentEventRenderer/)
  assert.match(liveTimeline, /<AgentEventRenderer/)
  const script = compileScript(descriptor, { id: 'agent-event-renderer' })
  assert.equal(script.imports.getKnowledgeSearchSummaryHtml?.source, '@/utils/agent-tool-display')
  const outlets = searchOutlets(descriptor.template.ast)
  assert.equal(outlets.length, 1)
  const rows = [
    { knowledge_id: 'a', knowledge_title: 'A' },
    { knowledge_id: 'a', knowledge_title: 'A' },
    { knowledge_id: 'b', knowledge_title: 'B' },
    { knowledge_id: 'https://example.org', chunk_type: 'web_search' },
  ]
  const history = synthesizeRagPipelineToolEvents({ knowledge_references: rows })
    .find(event => event.tool_name === 'knowledge_search')
  const live = { tool_name: 'search_knowledge', tool_data: { results: rows, kb_counts: { one: 3 } } }
  for (const template of outlets) {
    const render = event => renderToString(createSSRApp({
      template,
      setup: () => ({ event, t, getKnowledgeSearchSummaryHtml }),
    }))
    for (const event of [live, history]) {
      assert.match(await render(event), /<strong>4<\/strong> results in <strong>2<\/strong> files/)
    }
    assert.doesNotMatch(await render({ ...live, pending: true }), /results-summary-text/)
    assert.match(await render({ ...live, tool_data: { count: 3, kb_counts: { one: 3 } } }),
      /agentStream\.search\.foundResults</)
    assert.match(await render({ ...live, tool_data: { results: [], candidate_count: 2 } }),
      /agentStream\.search\.candidatesBelowThreshold/)
  }
})
