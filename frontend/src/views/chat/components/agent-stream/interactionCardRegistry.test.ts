import assert from 'node:assert/strict'
import test from 'node:test'
import { isInteractionCardEvent, resolveInteractionCardKind } from './interactionCardRegistry.ts'

const baseOpts = {
  readOnly: false,
  embeddedMode: false,
  showInlineToolApproval: (e: any) => e.type === 'tool_approval_required',
  showInlineHostApproval: (e: any) => e.type === 'agent_prompt_required' && e.kind === 'host_command',
  isModelReview: (e: any) => Boolean(e.modelReview),
}

test('resolveInteractionCardKind maps all five interaction card variants', () => {
  assert.equal(resolveInteractionCardKind({ type: 'tool_approval_required' }, baseOpts), 'tool_approval')
  assert.equal(resolveInteractionCardKind({ type: 'agent_prompt_required', kind: 'ask_user' }, baseOpts), 'ask_user')
  assert.equal(resolveInteractionCardKind({ type: 'mcp_oauth_required' }, baseOpts), 'mcp_oauth')
  assert.equal(resolveInteractionCardKind({ type: 'agent_prompt_required', kind: 'host_command', modelReview: true }, baseOpts), 'host_review')
  assert.equal(resolveInteractionCardKind({ type: 'agent_prompt_required', kind: 'host_command', modelReview: false }, baseOpts), 'host_approval')
  assert.equal(resolveInteractionCardKind({ type: 'tool_call', tool_name: 'search_knowledge' }, baseOpts), null)
})

test('host approval cards are suppressed in readOnly or embedded mode', () => {
  const hostEvt = { type: 'agent_prompt_required', kind: 'host_command' }
  assert.equal(isInteractionCardEvent(hostEvt, { ...baseOpts, readOnly: true }), false)
  assert.equal(isInteractionCardEvent(hostEvt, { ...baseOpts, embeddedMode: true }), false)
})
