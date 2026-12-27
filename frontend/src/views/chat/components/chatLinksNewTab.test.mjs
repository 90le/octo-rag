import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

const referenceDrawer = readFileSync(
  new URL('../../../components/ChatReferencesDrawer.vue', import.meta.url),
  'utf8',
)
const legacyReferences = readFileSync(new URL('./docInfo.vue', import.meta.url), 'utf8')
const agentStream = readFileSync(new URL('./AgentStreamDisplay.vue', import.meta.url), 'utf8')
const agentWikiDrawer = readFileSync(new URL('./agentStream/AgentWikiDrawer.vue', import.meta.url), 'utf8')
const agentPresentation = readFileSync(new URL('./agentStream/useAgentStreamPresentation.ts', import.meta.url), 'utf8')
const agentToolDisplay = readFileSync(new URL('./agentStream/toolDisplay.ts', import.meta.url), 'utf8')
const agentMarkdown = readFileSync(new URL('./agentStream/useStreamMarkdown.ts', import.meta.url), 'utf8')
const chatView = readFileSync(new URL('../index.vue', import.meta.url), 'utf8')

test('reference document links open in a new tab', () => {
  assert.match(
    referenceDrawer,
    /:href="getDocumentHref\(item\)"[\s\S]*?target="_blank"[\s\S]*?rel="noopener noreferrer"/,
  )
  assert.match(
    legacyReferences,
    /:href="getDocumentHref\(group\)"[\s\S]*?target="_blank"[\s\S]*?rel="noopener noreferrer"/,
  )
})

test('wiki drawer navigation and citation fallbacks open in a new tab', () => {
  assert.match(
    agentWikiDrawer,
    /:href="graphHref"[\s\S]*?target="_blank"[\s\S]*?rel="noopener noreferrer"/,
  )
  assert.match(agentPresentation, /window\.open\(href, '_blank', 'noopener,noreferrer'\)/)
  assert.doesNotMatch(agentStream + agentPresentation + agentWikiDrawer, /router\.push\(/)
})

test('agent citations recover drawer references from retrieval tool events', () => {
  assert.match(
    agentPresentation,
    /const getReferencesForDrawer = \([\s\S]*?options\.props\.session\?\.knowledge_references[\s\S]*?fallbackReferences\.value/,
  )
  assert.match(
    agentPresentation,
    /options\.props\.session\?\.agentEventStream[\s\S]*?getToolReferenceItems\(event\)/,
  )
  assert.match(
    agentPresentation,
    /const refs = getReferencesForDrawer\(refsOverride\)[\s\S]*?referencesDrawer\.open\(/,
  )
  assert.match(
    agentToolDisplay,
    /chunk_ids: group\.chunks\.map\(\(chunk\) => chunk\.chunk_id\)\.filter\(Boolean\)/,
  )
  assert.equal(
    agentPresentation.match(/getReferencesForDrawer\(\),/g)?.length,
    2,
  )
  assert.equal(
    agentMarkdown.match(/knowledgeReferences: options\.getReferencesForDrawer\(\),/g)?.length,
    2,
  )
  assert.match(
    referenceDrawer,
    /watch\(highlight,[\s\S]*?scrollToHighlight\(\)/,
  )
  assert.equal(
    agentPresentation.match(/documentTitle: title,[\s\S]*?knowledgeBaseId: kbId,/g)?.length,
    2,
  )
})

test('wiki tool results use the right-side references drawer', () => {
  assert.match(
    agentToolDisplay,
    /toolName === 'wiki_search' \|\| toolName === 'wiki_read_page'[\s\S]*?parseWikiToolReferences/,
  )
  assert.match(
    agentToolDisplay,
    /toolName === 'list_knowledge_chunks' \|\| toolName === 'wiki_read_source_doc'/,
  )
  assert.match(
    agentToolDisplay,
    /export const isReferenceDrawerTool =[\s\S]*?toolName === 'wiki_search'[\s\S]*?toolName === 'wiki_read_page'[\s\S]*?toolName === 'wiki_read_source_doc'/,
  )
  assert.match(agentToolDisplay, /WIKI_EDIT_TOOL_NAMES\.has\(String\(toolName \|\| ''\)\)/)
  assert.match(agentToolDisplay, /WIKI_ISSUE_TOOL_NAMES\.has\(String\(toolName \|\| ''\)\)/)
})

test('citation highlighting waits for drawer entry and only scrolls its own body', () => {
  assert.match(referenceDrawer, /@after-enter="handlePanelAfterEnter"/)
  assert.match(referenceDrawer, /if \(!panelEntered\.value\) return/)
  assert.match(referenceDrawer, /container\.scrollTo\(\{ top: Math\.max\(0, nextTop\), behavior: 'smooth' \}\)/)
  assert.doesNotMatch(referenceDrawer, /el\.scrollIntoView\(/)
})

test('references drawer smoothly shifts the chat area while opening', () => {
  assert.match(referenceDrawer, /\.chat-references-panel \{[\s\S]*?position: fixed;/)
  assert.match(chatView, /'has-references-panel': referencesDrawerVisible/)
  assert.match(chatView, /transition: padding-right (?:0\.3s|var\(--app-motion-slow\)) cubic-bezier\(0\.22, 0\.61, 0\.36, 1\)/)
  // The panel widens while showing an original document; 420px is the list width.
  assert.match(chatView, /&\.has-references-panel:not\(\.is-embedded\)[\s\S]*?padding-right:\s*var\(--references-panel-width, 420px\)/)
})
