import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import {
  getSectionSaveSemantics,
  SECTION_SAVE_SEMANTICS,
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
