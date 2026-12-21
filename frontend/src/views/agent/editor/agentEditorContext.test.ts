import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import type { CustomAgentConfig } from '../../../api/agent'
import { hydrateAgentPromptRefs, serializeAgentPrompts } from '../../../utils/agentPromptTemplates'
import {
  getSectionSaveSemantics,
  SECTION_SAVE_SEMANTICS,
  type AgentEditorContext,
  type AgentEditorSectionKey,
} from './agentEditorContext.ts'

test('section save semantics explicitly classify draft, mixed, and instant sections', () => {
  assert.equal(getSectionSaveSemantics('basic'), 'draft')
  assert.equal(getSectionSaveSemantics('model'), 'draft')
  assert.equal(getSectionSaveSemantics('skills'), 'mixed')
  assert.equal(getSectionSaveSemantics('collaboration'), 'mixed')
  assert.equal(getSectionSaveSemantics('share'), 'instant')

  const keys = Object.keys(SECTION_SAVE_SEMANTICS) as AgentEditorSectionKey[]
  assert.equal(keys.length, 14)
})

test('mixed and instant sections render SectionSaveNotice with matching mode', () => {
  const skills = readFileSync(new URL('./sections/SkillsSandboxSection.vue', import.meta.url), 'utf8')
  const collaboration = readFileSync(new URL('./sections/CollaborationSection.vue', import.meta.url), 'utf8')
  const modal = readFileSync(new URL('../AgentEditorModal.vue', import.meta.url), 'utf8')

  assert.match(skills, /<SectionSaveNotice mode="mixed"\s*\/>/)
  assert.match(collaboration, /<SectionSaveNotice mode="mixed"\s*\/>/)
  assert.match(modal, /<SectionSaveNotice mode="instant"\s*\/>/)
})

test('editor draft retains retrieval, web and managed sandbox settings across a prompt edit', () => {
  const config = {
    web_fetch_enabled: true, web_fetch_top_n: 4,
    faq_priority_enabled: true, faq_direct_answer_threshold: 0.8, faq_score_boost: 1.2,
    data_analysis_enabled: false, retain_retrieval_history: false, query_understand_model_id: 'rewrite',
    managed_sandbox: { profile: 'office', candidate_ids: ['first', 'second'] },
  } satisfies CustomAgentConfig
  const templates = { system_prompt: [], context_template: [], rewrite: [], fallback: [] }
  const draft = hydrateAgentPromptRefs(config, templates)
  draft.system_prompt = 'edited'
  assert.deepEqual(serializeAgentPrompts(draft, templates), {
    ...config, system_prompt: 'edited', context_template: '',
  })
})

// A catch-all index on the provider or the draft must break type-checking.
type EditorConfig = AgentEditorContext['formData']['value']['config']
type AssertClosed<T extends false> = T
type EditorFieldsAreClosed = AssertClosed<string extends keyof AgentEditorContext | keyof EditorConfig ? true : false>
