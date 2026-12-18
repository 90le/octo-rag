import assert from 'node:assert/strict'
import test from 'node:test'
import { STREAM_RESPONSE_TYPES } from './streamTypes.ts'
import {
  classifyStreamResponseType,
  isAgentOnlyStreamResponse,
  STREAM_RESPONSE_CATEGORY_MAP,
  type StreamEventCategory,
} from './streamEventCategory.ts'

const VALID_CATEGORIES = new Set<StreamEventCategory>([
  'content',
  'step',
  'interaction',
  'background',
  'lifecycle',
])

test('every STREAM_RESPONSE_TYPES entry maps to a valid semantic category', () => {
  for (const rt of STREAM_RESPONSE_TYPES) {
    const category = classifyStreamResponseType(rt)
    assert.ok(
      VALID_CATEGORIES.has(category),
      `expected valid category for ${rt}, got ${String(category)}`,
    )
  }
  assert.equal(Object.keys(STREAM_RESPONSE_CATEGORY_MAP).length, STREAM_RESPONSE_TYPES.length)
})

test('interaction and background families are grouped consistently', () => {
  assert.equal(classifyStreamResponseType('tool_approval_required'), 'interaction')
  assert.equal(classifyStreamResponseType('mcp_oauth_required'), 'interaction')
  assert.equal(classifyStreamResponseType('agent_prompt_required'), 'interaction')
  assert.equal(classifyStreamResponseType('collaboration_status'), 'background')
  assert.equal(classifyStreamResponseType('work_started'), 'background')
  assert.equal(classifyStreamResponseType('run_suspended'), 'lifecycle')
})

test('isAgentOnlyStreamResponse matches exact agent-only wire types', () => {
  assert.equal(isAgentOnlyStreamResponse('tool_call'), true)
  assert.equal(isAgentOnlyStreamResponse('tool_approval_required'), true)
  assert.equal(isAgentOnlyStreamResponse('collaboration_status'), true)
  assert.equal(isAgentOnlyStreamResponse('run_suspended'), true)
  assert.equal(isAgentOnlyStreamResponse('answer'), false)
  assert.equal(isAgentOnlyStreamResponse('complete'), false)
  assert.equal(isAgentOnlyStreamResponse('error'), false)
  assert.equal(isAgentOnlyStreamResponse('agent_query'), false)
})
