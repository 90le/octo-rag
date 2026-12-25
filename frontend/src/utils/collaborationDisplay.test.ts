import assert from 'node:assert/strict'
import { test } from 'node:test'
import {
  collaborationTimeline,
  collaborationTasks,
  collaborationWaitState,
  withoutCollaborationWaits,
  collaborationActivity,
  delegateAgentAction,
  parseMemberFailure,
  summarizeProductConsultation,
  isOmittedHistoryPlaceholder,
} from './collaborationDisplay'
import { isCollaborationTool, getAgentToolIconName } from './agent-tool-icons'

test('parallel tasks retain separate identities and readable latest messages', () => {
  const tasks = collaborationTasks({ tasks: [
    { id: 'a', name: 'research', status: 'running', latest_message: { content: 'Found evidence' }, progress: { phase: 'tool_running', tool_name: 'web_search' } },
    { member_id: 'b', task_name: 'review', status: 'waiting', latest_message: { arbitrary: 'do not render JSON' } },
  ] })
  assert.deepEqual(tasks.map(t => [t.id, t.name, t.status, t.latestMessage]), [['a','research','running','Found evidence'], ['b','review','waiting','']])
  assert.equal(tasks[0].progress?.tool_name, 'web_search')
})
test('wait polls fold without hiding actual progress or losing active wait', () => {
  const events = [
    { type: 'tool_call', tool_name: 'wait_agent', pending: false, output: '{"timed_out":true}' },
    { type: 'progress', content: 'Review is still running' },
    { type: 'tool_call', tool_name: 'wait_agent', pending: true },
  ]
  assert.equal(collaborationWaitState(events), 'waiting')
  assert.equal(collaborationWaitState(events, true), 'finished')
  assert.deepEqual(withoutCollaborationWaits(events), [events[1]])
  assert.equal(collaborationWaitState([]), undefined)
})
test('cancellation and missing snapshots do not claim task completion', () => {
  assert.deepEqual(collaborationTasks(undefined), [])
  const tasks = collaborationTasks({ tasks: [{ id: 'a', status: 'running', cancel_requested: true }, { id: 'b', status: 'future-status' }] })
  assert.deepEqual(tasks.map(t => t.status), ['cancelling', 'unknown'])
})

test('failed wait remains visible instead of becoming a successful wait summary', () => {
  assert.equal(collaborationWaitState([{ type: 'tool_call', tool_name: 'wait_agent', pending: false, success: false }]), 'failed')
})

test('tool counts include calls represented by the task panel without mutating history', async () => {
  const { countToolCalls } = await import('./collaborationDisplay')
  const events = [
    { type: 'tool_call', tool_name: 'spawn_agent', tool_call_id: 'spawn' },
    { type: 'thinking', content: 'private reasoning' },
    { type: 'progress', content: 'First progress' },
    { type: 'tool_call', tool_name: 'list_agents', tool_call_id: 'list' },
    { type: 'tool_call', tool_name: 'wait_agent', tool_call_id: 'wait-1' },
    { type: 'progress', content: 'Latest progress' },
    { type: 'tool_call', tool_name: 'wait_agent', tool_call_id: 'wait-2' },
    { type: 'tool_approval_required', pending_id: 'one', resolved: false },
    { type: 'agent_prompt_required', pending_id: 'two', resolved: false },
    { type: 'tool_approval_required', pending_id: 'old', resolved: true },
    { type: 'answer', content: 'Result' },
  ]
  assert.equal(countToolCalls(events), 4)
  assert.equal(countToolCalls([...events, events[0]]), 4)
  assert.equal(events.filter(e => e.type === 'progress').length, 2, 'full history is untouched')
})
test('display name is distinct from the logical assignment name', () => {
  const [task] = collaborationTasks({ tasks: [{ id: 'id', name: 'review', display_name: '质量审核员', status: 'succeeded' }] })
  assert.equal(task.displayName, '质量审核员')
  assert.equal(task.name, 'review')
})

test('child rows stay at spawn position and concurrent waits share one row', async () => {
  const { collaborationTimeline } = await import('./collaborationDisplay')
  const events = [
    { type: 'progress', content: 'Starting' },
    { type: 'tool_call', tool_name: 'spawn_agent', arguments: { task_name: 'a' } },
    { type: 'tool_call', tool_name: 'spawn_agent', arguments: { task_name: 'b' } },
    { type: 'tool_call', tool_name: 'wait_agent', pending: false },
    { type: 'progress', content: 'Checking' },
    { type: 'tool_call', tool_name: 'wait_agent', pending: true },
  ]
  const snapshot = { tasks: [{ id: 'a', name: 'a', session_id: 'sa', run_id: 'ra', status: 'running' },
    { id: 'b', name: 'b', session_id: 'sb', run_id: 'rb', status: 'waiting' }] }
  const result = collaborationTimeline(events, snapshot)
  assert.deepEqual(result.map(e => e.type), ['progress', 'child_task', 'child_task', 'progress'])
  assert.equal(result[1].task.sessionId, 'sa')
  assert.equal(result[2].task.sessionId, 'sb')
  assert.equal(result.filter(e => e.type === 'child_wait').length, 0, 'live waiting belongs at the response tail')
  const restored = collaborationTimeline([{ type: 'answer', content: 'Result' }], snapshot, true)
  assert.deepEqual(restored.map(e => e.type), ['child_task', 'child_task', 'answer'])
  // Panel ownership stays the same when toggled, including after a denied read.
  assert.deepEqual(collaborationTimeline(events, snapshot, false, true).map(e => e.type), ['progress', 'progress'])
  assert.deepEqual(collaborationTimeline([{ type: 'answer' }], snapshot, true, true), [{ type: 'answer' }])
  assert.deepEqual(collaborationTimeline(events, snapshot, false, false), result)
})


test('live waiting follows approval state and stops on cancellation, completion, or parent resumption', async () => {
  const { collaborationActivity, collaborationTimeline } = await import('./collaborationDisplay')
  const wait = { type: 'tool_call', tool_name: 'wait_agent', pending: true }
  const events: any[] = [{ ...wait, pending: false }, ...Array.from({ length: 60 }, () => ({ type: 'progress', content: 'progress' })), wait]
  const snapshot = { tasks: [{ id: 'a', status: 'running' }, { id: 'b', status: 'running' }] }
  assert.equal(collaborationActivity(events, snapshot), 'waiting')
  const prompt = { type: 'tool_approval_required', resolved: false }
  events.push(prompt)
  assert.equal(collaborationActivity(events, snapshot), 'approval')
  prompt.resolved = true
  assert.equal(collaborationActivity(events, snapshot), 'waiting')
  assert.equal(collaborationActivity(events, snapshot, true), undefined)
  assert.equal(collaborationActivity([...events, { type: 'stop' }], snapshot), undefined)
  assert.equal(collaborationActivity([...events, { type: 'agent_complete' }], snapshot), undefined)
  wait.pending = false
  assert.equal(collaborationActivity(events, snapshot), undefined, 'a running child alone does not mean its parent is waiting')
  const history = collaborationTimeline(events, snapshot, true)
  assert.equal(history.filter(e => e.type === 'child_wait' || e.tool_name === 'wait_agent').length, 0, 'completed polls are not user-facing milestones')
})


test('successful and timed-out waits disappear from history while real errors remain inspectable', async () => {
  const { collaborationTimeline } = await import('./collaborationDisplay')
  const completed = { type: 'tool_call', tool_name: 'wait_agent', pending: false, success: true, tool_data: { timed_out: true } }
  const failure = { ...completed, success: false, output: 'Connection failed' }
  assert.deepEqual(collaborationTimeline([completed], undefined, true), [])
  assert.deepEqual(collaborationTimeline([completed, failure], undefined, true), [failure])
})

test('a continued child stays at its followup position in the new parent turn', () => {
  for (const target of ['child-id', 'novelist', '/root/novelist']) {
    const snapshot = { tasks: [{ id: 'child-id', name: 'novelist', session_id: 'original-session', run_id: 'new-run', status: 'running' }] }
    const events = [
      { type: 'progress', content: '继续写第一章' },
      { type: 'tool_call', tool_name: 'followup_task', arguments: { target }, success: true, timestamp: 'now' },
      { type: 'thinking', content: 'Waiting for the chapter' },
      { type: 'tool_call', tool_name: 'wait_agent', success: true },
    ]
    const rows = collaborationTimeline(events, snapshot)
    assert.deepEqual(rows.map(row => row.type), ['progress', 'child_task', 'thinking'])
    assert.equal(rows[1].task.sessionId, 'original-session')
    assert.equal(rows[1].task.runId, 'new-run')
    assert.equal(rows[1].timestamp, 'now')
    events[1].success = false
    assert.ok(collaborationTimeline(events, snapshot).some(row => row.tool_name === 'followup_task'), 'failed continuation remains visible')
  }
})

test('parseMemberFailure extracts safe structured fields and drops unexpected secrets', () => {
  const parsed = parseMemberFailure(JSON.stringify({
    code: 'invalid',
    dispatch: 'none',
    retryable: true,
    next: 'Check member ref and retry',
    reason: 'Target missing from roster',
    secret_token: 'should-never-surface',
  }))
  assert.deepEqual(parsed, {
    code: 'invalid',
    dispatch: 'none',
    retryable: true,
    next: 'Check member ref and retry',
    reason: 'Target missing from roster',
  })
  assert.equal('secret_token' in parsed!, false)
  assert.equal(parseMemberFailure('Plain error message'), null)
  assert.equal(parseMemberFailure('{"not_a_failure":true}'), null)
  assert.equal(parseMemberFailure('{invalid json'), null)
})

test('summarizeProductConsultation extracts safe summary data and hides omitted-history placeholder', () => {
  const summary = summarizeProductConsultation({
    display_type: 'product_consultation',
    targets: [
      { ref: 'ext-1', display_name: 'alpha-bot', status: 'succeeded' },
      { ref: 'ext-2', name: 'beta-bot', status: 'failed' },
      'gamma-bot',
    ],
    status: 'partial',
    source_count: 3,
    code: 'no_answer',
    dispatch: 'sent',
    retryable: false,
    next: 'Explain unverified parts',
    external_reason: 'beta-bot did not respond',
    raw_payload: 'do-not-expose',
  })
  assert.equal(summary.hasStructuredData, true)
  assert.deepEqual(summary.targets, [
    { label: 'alpha-bot', status: 'succeeded' },
    { label: 'beta-bot', status: 'failed' },
    { label: 'gamma-bot' },
  ])
  assert.equal(summary.status, 'partial')
  assert.equal(summary.sourceCount, 3)
  assert.equal(summary.code, 'no_answer')
  assert.equal(summary.dispatch, 'sent')
  assert.equal(summary.retryable, false)
  assert.equal(summary.next, 'Explain unverified parts')
  assert.equal(summary.externalReason, 'beta-bot did not respond')
  assert.equal('raw_payload' in summary, false)
  assert.equal(isOmittedHistoryPlaceholder('Tool completed (product_consultation; payload omitted from history)'), true)
  assert.equal(isOmittedHistoryPlaceholder('Tool completed (payload omitted from history)'), true)
  assert.equal(isOmittedHistoryPlaceholder('Verified summary from alpha-bot'), false)
  assert.equal(summarizeProductConsultation({}).hasStructuredData, false)
})

test('delegate_agent folds waits, lists, assigns, and followups and drives live wait state', () => {
  const waitPending = { type: 'tool_call', tool_name: 'delegate_agent', arguments: { action: 'wait' }, pending: true }
  const waitDone = { type: 'tool_call', tool_name: 'delegate_agent', arguments: { action: 'wait' }, pending: false, success: true }
  const listCall = { type: 'tool_call', tool_name: 'delegate_agent', arguments: { action: 'list' }, pending: false, success: true }
  const assignCall = {
    type: 'tool_call',
    tool_name: 'delegate_agent',
    arguments: { action: 'assign', assignments: [{ ref: 'internal:alpha-bot', question: 'Check docs' }] },
    pending: false,
    success: true,
  }
  const followupCall = {
    type: 'tool_call',
    tool_name: 'delegate_agent',
    arguments: { action: 'followup', assignments: [{ ref: 'internal:alpha-bot', question: 'Clarify findings' }] },
    pending: false,
    success: true,
  }
  const snapshot = { tasks: [{ id: 't-1', name: 'alpha-bot', display_name: 'Alpha Bot', session_id: 's-1', run_id: 'r-1', status: 'running' }] }
  const events = [listCall, assignCall, waitDone, { type: 'progress', content: 'Working' }, followupCall, waitPending]

  assert.equal(collaborationWaitState(events), 'waiting')
  assert.equal(collaborationActivity(events, snapshot), 'waiting')
  assert.equal(collaborationWaitState(events, true), 'finished')
  assert.deepEqual(withoutCollaborationWaits([waitDone, listCall, waitPending]), [listCall])

  const timeline = collaborationTimeline(events, snapshot)
  assert.deepEqual(timeline.map(e => e.type), ['child_task', 'progress'])
  assert.equal(timeline[0].task.displayName, 'Alpha Bot')

  const failedWait = { ...waitDone, success: false, output: '', error: '{"code":"timeout","dispatch":"unknown","retryable":false,"next":"Check task"}' }
  assert.equal(collaborationWaitState([failedWait], true), 'failed')
  assert.deepEqual(collaborationTimeline([failedWait], snapshot, true, true), [failedWait])
})

test('delegateAgentAction allow-lists actions and collaboration tools share agent icon', () => {
  assert.equal(delegateAgentAction({ tool_name: 'delegate_agent', arguments: { action: 'deliver_files', refs: ['secret-ref'] } }), 'deliver_files')
  assert.equal(delegateAgentAction({ tool_name: 'delegate_evidence', arguments: { action: 'read_original', refs: ['ext-1'] } }), 'read_original')
  assert.equal(delegateAgentAction({ tool_name: 'delegate_evidence', arguments: { action: 'assign' } }), undefined)
  assert.equal(delegateAgentAction({ tool_name: 'delegate_agent', arguments: { action: 'unknown_secret_action' } }), undefined)
  assert.equal(delegateAgentAction({ tool_name: 'spawn_agent', arguments: { action: 'assign' } }), undefined)
  for (const name of ['delegate_agent', 'delegate_evidence', 'consult_product', 'consult_team']) {
    assert.equal(isCollaborationTool(name), true)
    assert.equal(getAgentToolIconName(name), 'agent')
  }
})

test('multi-internal batch delegate_agent assign folds all child tasks cleanly', () => {
  const batchAssign = {
    type: 'tool_call',
    tool_name: 'delegate_agent',
    arguments: {
      action: 'assign',
      assignments: [
        { ref: 'internal:alpha', question: 'Check A' },
        { ref: 'internal:beta', question: 'Check B' },
      ],
    },
    tool_data: {
      receipts: [
        { task_name: 'alpha', member_id: 'm-1' },
        { task_name: 'beta', member_id: 'm-2' },
      ],
    },
    pending: false,
    success: true,
  }
  const snapshot = {
    tasks: [
      { id: 'm-1', name: 'alpha', display_name: 'Alpha', status: 'running' },
      { id: 'm-2', name: 'beta', display_name: 'Beta', status: 'succeeded' },
    ],
  }
  const unfolded = collaborationTimeline([batchAssign], snapshot, false, false)
  assert.deepEqual(unfolded.map(e => e.type), ['child_task', 'child_task'])
  assert.deepEqual(unfolded.map(e => e.task.id), ['m-1', 'm-2'])
  assert.deepEqual(collaborationTimeline([batchAssign], snapshot, false, true), [])
})

test('isOmittedHistoryPlaceholder matches Product consultation history summaries', () => {
  assert.equal(isOmittedHistoryPlaceholder('Product consultation (list, external_reason=policy_disabled)'), true)
  assert.equal(isOmittedHistoryPlaceholder('Product consultation (assign, status=ok, targets=2, sources=2)'), true)
  assert.equal(isOmittedHistoryPlaceholder('Product consultation completed (details omitted from history)'), true)
  assert.equal(isOmittedHistoryPlaceholder('Product consultation returned actual findings'), false)
})
