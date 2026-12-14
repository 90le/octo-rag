import assert from 'node:assert/strict'
import test from 'node:test'
import { taskPhase, taskReader, taskTag } from './taskPresentation.ts'

test('task presentation keeps partial, waiting, paused and cancellation distinct from successful publication', () => {
  for (const [status, phase] of Object.entries({
    queued: 'waiting', finalizing: 'running', awaiting_approval: 'needs_input', stalled: 'paused',
    partial: 'partial', published: 'completed', failed: 'failed', cancelling: 'cancelling',
    cancelled: 'cancelled', unavailable: 'unknown', generated: 'unknown', constructor: 'unknown',
  })) assert.equal(taskPhase(status), phase)
  assert.equal(taskTag('unavailable'), 'default')
  assert.equal(taskTag('stalled'), 'warning')
})

test('only an identical in-flight query for the same viewer is reused', async () => {
  const a = taskReader<string>()
  const b = taskReader<string>()
  let calls = 0
  const fetch = async () => String(++calls)
  const first = a.read('queue', fetch)
  assert.equal(first, a.read('queue', fetch))
  assert.notEqual(first, b.read('queue', fetch))
  a.read('other', fetch)
  assert.notEqual(first, a.read('queue', fetch))
  a.invalidate()
  assert.equal(await a.read('queue', fetch), '5')
  assert.equal(await a.read('queue', fetch), '6')
})
