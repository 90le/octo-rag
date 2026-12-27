import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import vm from 'node:vm'
import ts from 'typescript'
import * as vue from 'vue'
import { marked } from 'marked'
import { createStreamChunkBuffer } from '../../../composables/chatStream/streamChunkBuffer.ts'
import * as streamChunkBuffer from '../../../composables/chatStream/streamChunkBuffer.ts'
import * as historyRebuilder from '../../../composables/chatStream/historyRebuilder.ts'
import * as eventHandlers from '../../../composables/chatStream/eventHandlers.ts'
import * as finalContent from '../../../utils/finalArtifactContent.ts'
import * as history from '../../../utils/rag-pipeline-history.ts'
import * as timestamps from '../../../utils/messageTimestamp.ts'
import * as thinkBlocks from '../../../utils/thinkBlocks.ts'
import * as steering from '../../../utils/steerStreamFork.ts'
import * as dataChange from '../../../utils/assistantDataChange.ts'
import * as hostApproval from './hostApproval.ts'
import { configureMarkedForChatMarkdown, renderChatMarkdown } from '../../../utils/chatMarkdownRenderer.ts'
import { protectProviderImageSrcInHTML } from '../../../utils/security.ts'
import { createBlockMemoizedMarkdownEngine, splitMarkdownBlocks } from './agentStream/markdownBlocks.ts'
import type { useChatStreamHandler as StreamHandler } from '../../../composables/useChatStreamHandler.ts'

function loadHandlerWithRaf(rafMock: {
  requestAnimationFrame: (cb: () => void) => number
  cancelAnimationFrame: (id: number) => void
}) {
  const source = readFileSync(new URL('../../../composables/useChatStreamHandler.ts', import.meta.url), 'utf8')
  const compiled = ts.transpileModule(source, {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText
  const modules: Record<string, unknown> = {
    vue,
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    '@/utils/finalArtifactContent': finalContent,
    '@/utils/assistantDataChange': dataChange,
    '@/utils/rag-pipeline-history': history,
    '@/utils/messageTimestamp': timestamps,
    '@/utils/steerStreamFork': steering,
    '@/utils/thinkBlocks': thinkBlocks,
    '@/views/chat/components/hostApproval': hostApproval,
    './chatStream/streamChunkBuffer.ts': streamChunkBuffer,
    './chatStream/historyRebuilder.ts': historyRebuilder,
    './chatStream/eventHandlers.ts': eventHandlers,
  }
  const exports: { useChatStreamHandler?: typeof StreamHandler } = {}
  vm.runInNewContext(compiled, {
    exports,
    console,
    requestAnimationFrame: rafMock.requestAnimationFrame,
    cancelAnimationFrame: rafMock.cancelAnimationFrame,
    require: (id: string) => {
      assert.ok(id in modules, `unexpected import ${id}`)
      return modules[id]
    },
  })
  return exports.useChatStreamHandler!
}

function buildRealisticStreamingDocument(): string {
  const sections: string[] = []
  for (let i = 0; i < 28; i++) {
    sections.push(
      `## Section ${i + 1}: Architecture & Streaming Analysis\n\n` +
      `This paragraph explains **block-memoized markdown** rendering for section ${i + 1} with ` +
      `inline \`code_token_${i}\` and a citation <kb chunk_id="chunk-${i}" doc="Spec-${i}.md" kb_id="kb-1"/>.\n\n` +
      `\`\`\`typescript\n` +
      `export function processFrame_${i}(delta: string, count: number): number {\n` +
      `  const merged = delta.trim();\n` +
      `  return merged.length + count + ${i};\n` +
      `}\n` +
      `\`\`\`\n\n` +
      `- Verified frame coalescing step ${i}.1\n` +
      `- Preserved completed block memoization ${i}.2`,
    )
  }
  return sections.join('\n\n')
}

test('high-frequency 1,000-chunk streaming with rAF coalescing + block-memoized markdown stays within P95 <= 16.7ms', (t) => {
  configureMarkedForChatMarkdown()
  const fullDocument = buildRealisticStreamingDocument()
  assert.ok(fullDocument.length > 12_000, `expected >12KB markdown doc, got ${fullDocument.length}`)

  // Split document into >= 1,000 realistic token chunks (~10-14 chars each).
  const chunks: string[] = []
  const step = Math.max(1, Math.floor(fullDocument.length / 1050))
  for (let offset = 0; offset < fullDocument.length; offset += step) {
    chunks.push(fullDocument.slice(offset, offset + step))
  }
  assert.ok(chunks.length >= 1000, `expected >= 1000 chunks, got ${chunks.length}`)

  // Deterministic frame-driven rAF scheduler.
  let nextRafId = 1
  const pendingFrames = new Map<number, () => void>()
  const rafMock = {
    requestAnimationFrame(cb: () => void): number {
      const id = nextRafId++
      pendingFrames.set(id, cb)
      return id
    },
    cancelAnimationFrame(id: number): void {
      pendingFrames.delete(id)
    },
  }

  const origRaf = globalThis.requestAnimationFrame
  const origCancelRaf = globalThis.cancelAnimationFrame
  globalThis.requestAnimationFrame = rafMock.requestAnimationFrame as typeof requestAnimationFrame
  globalThis.cancelAnimationFrame = rafMock.cancelAnimationFrame as typeof cancelAnimationFrame
  t.after(() => {
    globalThis.requestAnimationFrame = origRaf
    globalThis.cancelAnimationFrame = origCancelRaf
  })

  const useChatStreamHandler = loadHandlerWithRaf(rafMock)
  const messagesList = vue.reactive<Record<string, any>[]>([])
  const loading = vue.ref(true)
  const isReplying = vue.ref(true)
  const currentAssistantMessageId = vue.ref('a-perf')
  const fullContent = vue.ref('')
  let scrollCalls = 0
  let reactiveUpdates = 0

  const handler = useChatStreamHandler({
    messagesList: messagesList as any,
    loading,
    isReplying,
    currentAssistantMessageId,
    fullContent,
    isAgentStreamSession: () => true,
    scrollToBottom: () => { scrollCalls += 1 },
  })

  const stopWatch = vue.watch(
    () => messagesList[0]?.content,
    () => { reactiveUpdates += 1 },
    { flush: 'sync' },
  )
  t.after(stopWatch)

  const renderer = new marked.Renderer()
  const engine = createBlockMemoizedMarkdownEngine({
    renderer,
    escapeMarkdown: (md) => md,
    sanitizeHtml: (html) => protectProviderImageSrcInHTML(html),
  })

  const knowledgeReferences = Array.from({ length: 28 }, (_, i) => ({
    id: `chunk-${i}`,
    knowledge_title: `Spec-${i}.md`,
    knowledge_base_id: 'kb-1',
    content: `Reference ${i}`,
  }))

  handler.processStreamChunk({
    response_type: 'agent_query',
    id: 'req-perf',
    assistant_message_id: 'a-perf',
  })

  const frameDurationsMs: number[] = []
  const chunksPerFrame = Math.ceil(chunks.length / 64)
  let totalFlushedFrames = 0
  let lastRenderedHtml = ''

  // Warm up engine once before measuring frame timings.
  engine.renderIncremental({
    source: '## Warmup\n\nWarming up parser caches.',
    streaming: true,
    knowledgeReferences,
  })
  engine.clear()

  for (let i = 0; i < chunks.length; i += chunksPerFrame) {
    const batch = chunks.slice(i, i + chunksPerFrame)
    const frameStart = performance.now()

    for (const piece of batch) {
      handler.processStreamChunk({
        response_type: 'answer',
        id: 'req-perf',
        content: piece,
        done: false,
        data: { event_id: 'ans-perf' },
      })
    }

    // Exactly one rAF frame should be scheduled for the entire batch of chunks.
    assert.equal(pendingFrames.size, 1, 'chunks in the same frame must coalesce to a single rAF callback')

    const callbacks = Array.from(pendingFrames.values())
    pendingFrames.clear()
    for (const cb of callbacks) cb()
    totalFlushedFrames += 1

    const streamedText = String(messagesList[0].content || '')
    const rendered = engine.renderIncremental({
      source: streamedText,
      streaming: true,
      knowledgeReferences,
      contextKey: 'perf-stream',
    })
    lastRenderedHtml = rendered.fullHtml

    frameDurationsMs.push(performance.now() - frameStart)
  }

  // Final completion flushes cleanly.
  handler.processStreamChunk({
    response_type: 'answer',
    id: 'req-perf',
    content: '',
    done: true,
    data: { event_id: 'ans-perf' },
  })
  handler.processStreamChunk({
    response_type: 'complete',
    id: 'req-perf',
    done: true,
    data: { final_content: fullDocument },
  })

  assert.equal(messagesList[0].content, fullDocument)
  assert.equal(messagesList[0].is_completed, true)
  assert.ok(lastRenderedHtml.length > 0)

  // Verify rAF coalescing reduced reactive mutations and scroll calls from 1000+ down to ~64 frames.
  assert.ok(reactiveUpdates <= totalFlushedFrames + 2, `expected coalesced reactive updates <= ${totalFlushedFrames + 2}, got ${reactiveUpdates}`)
  assert.ok(scrollCalls <= totalFlushedFrames + 5, `expected coalesced scroll calls <= ${totalFlushedFrames + 5}, got ${scrollCalls}`)

  const sorted = [...frameDurationsMs].sort((a, b) => a - b)
  const p95Index = Math.min(sorted.length - 1, Math.floor(sorted.length * 0.95))
  const p95Ms = sorted[p95Index]
  const maxMs = sorted[sorted.length - 1]
  t.diagnostic(`60fps streaming benchmark: chunks=${chunks.length}, frames=${totalFlushedFrames}, P95=${p95Ms.toFixed(3)}ms, max=${maxMs.toFixed(3)}ms`)
  assert.ok(p95Ms <= 16.7, `expected P95 frame processing latency <= 16.7ms, got ${p95Ms.toFixed(3)}ms`)

  // Verify final completed HTML parity vs. unbatched full-document renderChatMarkdown.
  const finalIncremental = engine.renderIncremental({
    source: fullDocument,
    streaming: false,
    knowledgeReferences,
    contextKey: 'perf-final',
  })
  const blockTexts = splitMarkdownBlocks(fullDocument, { minTailChars: 0 })
  const unbatchedFromSameBlocks = [
    ...blockTexts.completedBlocks,
    ...(blockTexts.tail.trim() ? [blockTexts.tail] : []),
  ]
    .map((block) =>
      renderChatMarkdown(block, {
        renderer,
        escapeMarkdown: (md) => md,
        sanitizeHtml: (html) => protectProviderImageSrcInHTML(html),
        streaming: false,
        knowledgeReferences,
      }),
    )
    .join('')
  assert.equal(finalIncremental.fullHtml, unbatchedFromSameBlocks)
  assert.ok(finalIncremental.blocks.length >= 15, `expected >= 15 memoized blocks, got ${finalIncremental.blocks.length}`)
})

test('streamChunkBuffer flushes synchronously without rAF and flushes immediately on terminal boundaries', () => {
  const originalRaf = globalThis.requestAnimationFrame
  const originalCancel = globalThis.cancelAnimationFrame
  // Force synchronous fallback (Node test environment).
  ;(globalThis as any).requestAnimationFrame = undefined
  ;(globalThis as any).cancelAnimationFrame = undefined

  try {
    let accumulated = ''
    let scrolls = 0
    const syncBuf = createStreamChunkBuffer({ onScroll: () => { scrolls += 1 } })
    syncBuf.enqueue('a', 'hello ', (d) => { accumulated += d })
    syncBuf.enqueue('a', 'world', (d) => { accumulated += d })
    syncBuf.scheduleScroll()
    assert.equal(accumulated, 'hello world')
    assert.equal(scrolls, 1)
    assert.equal(syncBuf.hasPending(), false)
  } finally {
    globalThis.requestAnimationFrame = originalRaf
    globalThis.cancelAnimationFrame = originalCancel
  }

  // With rAF active, explicit flush() before done/complete/error/abort loses zero chunks.
  let pendingCb: (() => void) | null = null
  let canceled = 0
  let committed = ''
  const rafBuf = createStreamChunkBuffer({
    scheduleFrame: (cb) => { pendingCb = cb; return 42 },
    cancelFrame: () => { canceled += 1; pendingCb = null },
    onScroll: () => {},
  })
  rafBuf.enqueue('k', 'part-1 ', (d) => { committed += d })
  rafBuf.enqueue('k', 'part-2', (d) => { committed += d })
  assert.equal(committed, '')
  assert.equal(rafBuf.hasPending(), true)
  rafBuf.flush()
  assert.equal(committed, 'part-1 part-2')
  assert.equal(canceled, 1)
  assert.equal(pendingCb, null)
  assert.equal(rafBuf.hasPending(), false)
})

test('splitMarkdownBlocks preserves multi-paragraph reference link definitions and full-doc HTML parity', () => {
  configureMarkedForChatMarkdown()
  const doc = [
    'Paragraph one references [the architectural specification][arch-spec] for streaming Markdown rendering.',
    'Paragraph two adds more prose so that the overall document exceeds the minimum 256-character split threshold cleanly without splitting before the reference definition at the end of the response.',
    '[arch-spec]: https://example.com/spec "Architecture Spec"',
  ].join('\n\n')
  assert.ok(doc.length >= 256, `expected >= 256 chars, got ${doc.length}`)

  const split = splitMarkdownBlocks(doc)
  assert.deepEqual(split.completedBlocks, [])
  assert.equal(split.tail, doc)

  const renderer = new marked.Renderer()
  const engine = createBlockMemoizedMarkdownEngine({
    renderer,
    escapeMarkdown: (md) => md,
    sanitizeHtml: (html) => protectProviderImageSrcInHTML(html),
  })
  const incremental = engine.renderIncremental({ source: doc, streaming: false })
  const unbatched = renderChatMarkdown(doc, {
    renderer,
    escapeMarkdown: (md) => md,
    sanitizeHtml: (html) => protectProviderImageSrcInHTML(html),
    streaming: false,
  })
  assert.equal(incremental.fullHtml, unbatched)
  assert.match(incremental.fullHtml, /href="https:\/\/example\.com\/spec"/)
})
