import assert from 'node:assert/strict'
import { test } from 'node:test'
import type { ChatMessage, CollaborationStatus, CollaborationTaskStatus } from '../api/chat/streamTypes.ts'
import { availableActions, controlPayload, taskDetails, teamSummary, teamIncidents, takeoverBytes, usageTotals } from './teamActivity.ts'
import { childAnswerView, collaborationStatusKey, collaborationTasks } from './collaborationDisplay.ts'
import { parseThinkBlocks } from './thinkBlocks.ts'

const task: CollaborationTaskStatus = {
  id: 'research', run_id: 'run', session_id: 'child', name: 'research', agent_id: 'agent',
  status: 'running', actions: ['pause', 'takeover', 'unknown', 'pause'], control_version: 0,
}
const status: CollaborationStatus = { group_id: 'group', revision: 8, status: 'active', tasks: [task] }
test('first issue and subsequent stop require a matching authorized revision', () => {
  const failure: CollaborationStatus = { ...status,
    first_issue: { code: 'model_token_budget', step: 'member', actor: 'system', at: '2026-01-01', plan_revision: 1 },
    stop_reason: 'user_stop' }
  assert.deepEqual(teamIncidents(status, failure), [
    { label: 'firstIssue', code: 'model_token_budget' }, { label: 'stopReason', code: 'user_stop' },
  ])
  assert.deepEqual(teamIncidents(status, { ...failure, revision: 9 }), [])
  assert.deepEqual(teamIncidents(status, { ...failure, group_id: 'other' }), [])
  assert.deepEqual(teamIncidents(status, { ...status, stop_reason: 'diagnostic' as never }), [])
  assert.deepEqual(teamIncidents(status), [])
})

test('no progress is a pending review, not an operator cancellation', () => {
  assert.equal(teamSummary({ ...status, status: 'cancelled', stop_reason: 'no_progress' }, true).phase, 'attention')
})

test('successful and blocked members leave a partial result', () => {
  const tasks = ['succeeded', 'needs_attention'].map(s => ({ ...task, status: s }))
  assert.equal(teamSummary({ ...status, tasks, status: 'completed' }, true).phase, 'partial')
})

const usage = { prompt_tokens: 8, completion_tokens: 2, total_tokens: 10, estimated_cost: 0.003, currency: 'USD' }

test('controls require server actions, run identity and a nonnegative task version including zero', () => {
  assert.deepEqual(availableActions(task), ['pause', 'takeover'])
  for (const overrides of [{ actions: [] }, { control_version: undefined }, { control_version: -1 },
    { control_version: 0.1 }, { run_id: '' }, { id: '' }, { prompt_id: 'waiting-for-approval' }]) {
    assert.deepEqual(availableActions({ ...task, ...overrides }), [])
  }
  assert.deepEqual(controlPayload(task, 'pause', 'must not send this draft'), {
    action: 'pause', run_id: 'run', control_version: 0,
  })
  assert.throws(() => controlPayload(task, 'retry'))
})

test('takeover validates the actual transmitted UTF-8 text and strips no result symbols', () => {
  const max = '测'.repeat(5332) + '🚀'
  assert.equal(takeoverBytes(max), 16_000)
  assert.deepEqual(controlPayload(task, 'takeover', ' ' + max + ' '), {
    action: 'takeover', run_id: 'run', control_version: 0, content: max,
  })
  for (const invalid of ['   ', max + 'x', 'bad\0text']) assert.throws(() => controlPayload(task, 'takeover', invalid))
})

test('private usage is bound to the correct group, task generation and administrator', () => {
  const remote = { ...status, tasks: [{ ...task, actions: ['pause'], usage }] }
  assert.deepEqual(taskDetails(status, remote, true).get(task.id), { actions: ['pause'], usage })
  assert.equal(taskDetails(status, remote, false).get(task.id)?.usage, undefined)
  assert.deepEqual(taskDetails({ ...status, status: 'completed' }, remote, true).get(task.id)?.actions, [])
  assert.equal(taskDetails(status, undefined, true).size, 0)
  for (const stale of [{ ...remote, group_id: 'elsewhere' }, { ...remote, revision: 9 },
    { ...remote, tasks: [{ ...task, usage, run_id: 'other' }] },
    { ...remote, tasks: [{ ...task, usage, session_id: 'other' }] },
    { ...remote, tasks: [{ ...task, usage, prompt_id: 'other' }] },
    { ...remote, tasks: [{ ...task, usage, control_version: 1 }] }]) {
    assert.equal(taskDetails(status, stale, true).size, 0)
  }
  const pending = { ...status, revision: 9, tasks: [{ ...task, status: 'waiting' }] }
  assert.deepEqual(taskDetails(pending, remote, true).get(task.id), { actions: [], usage: undefined })
})

test('estimates never combine currencies or invent usage and cost for missing entries', () => {
  const sum = usageTotals([usage, { ...usage, currency: 'CNY', estimated_cost: 0.04 },
    { ...usage, estimated_cost: undefined }, undefined, { ...usage, total_tokens: -1 },
    { ...usage, estimated_cost: 0 }])
  assert.equal(sum.measured, 4)
  assert.equal(sum.priced, 3)
  assert.equal(sum.tokens, 40)
  assert.deepEqual([...sum.costs], [['USD', 0.003], ['CNY', 0.04]])
})

test('completed children do not finish the group, paused tasks require attention and timeouts count separately', () => {
  const group = { ...status, tasks: ['succeeded', 'taken_over', 'timed_out'].map(s => ({ ...task, status: s })) }
  assert.deepEqual(teamSummary(group, false), { total: 3, finished: 2, failed: 1, pending: 0, phase: 'summarizing' })
  assert.equal(teamSummary(group, true).phase, 'partial')
  assert.equal(teamSummary({ ...group, tasks: group.tasks.slice(0, 2) }, true).phase, 'completed')
  assert.equal(teamSummary({ ...group, status: 'cancelled' }, true).phase, 'cancelled')
  group.tasks.push({ ...task, status: 'paused' })
  assert.equal(teamSummary(group, false).pending, 1)
  assert.equal(teamSummary(group, false).phase, 'active')
  for (const s of ['paused', 'timed_out', 'taken_over']) {
    assert.equal(collaborationStatusKey(s), 'teamActivity.status.' + s)
    assert.equal(collaborationTasks({ tasks: [{ ...task, status: s }] })[0].status, s)
  }
})

test('a product reply is not a user action and an old reason cannot override a terminal state', () => {
  const tasks = (['ask_user', 'tool_approval', 'mcp_oauth', 'product_reply'] as const)
    .map(wait_reason => ({ ...task, status: 'waiting', wait_reason }))
  assert.equal(teamSummary({ ...status, tasks }, false).pending, 3)
  for (const view of collaborationTasks({ tasks })) {
    assert.equal(collaborationStatusKey(view.status, view.waitReason), 'teamActivity.wait.' + view.waitReason)
    assert.equal(collaborationStatusKey('cancelled', view.waitReason), 'agentStream.collaboration.status.cancelled')
  }
})

test('child timeline only projects public answer and tool activity without mutating the resumable stream', () => {
  const hidden = 'private-value'
  const raw: ChatMessage = {
    role: 'assistant', content: '<think>' + hidden + '</think>Final',
    thinkContent: hidden, usage: { prompt_tokens: 800, completion_tokens: 199, total_tokens: 999 }, request_id: hidden,
    agentEventStream: [
      { type: 'thinking', content: hidden },
      { type: 'tool_call', tool_name: 'thinking', output: hidden },
      { type: 'tool_call', tool_name: 'web_search', arguments: { input: hidden }, output: hidden, success: true },
      { type: 'tool_call', tool_name: 'invalid ' + hidden },
      { type: 'tool_approval_required', args_json: hidden },
      { type: 'answer', superseded: true, content: hidden },
      { type: 'answer', protocol_replaced: true, content: '<think>' + hidden + '</think>Final' },
    ],
  }
  const view = childAnswerView(raw, text => parseThinkBlocks(text).answer)
  assert.deepEqual(view.agentEventStream?.map(item => item.type), ['tool_call', 'answer'])
  assert.equal(view.agentEventStream?.[0].tool_name, 'web_search')
  assert.equal(view.agentEventStream?.[1].content, 'Final')
  assert.equal(view.content, 'Final')
  assert.doesNotMatch(JSON.stringify(view), /private-value|999|args_json|thinkContent/)
  assert.equal(raw.agentEventStream?.[2].output, hidden)
})
