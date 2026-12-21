import assert from 'node:assert/strict'
import test from 'node:test'
import { pollTaskProgress } from './taskProgressPoll'

test('poll has one in-flight request and a hard deadline, then rejects late results', async t => {
  t.mock.timers.enable({ apis: ['setTimeout', 'setInterval'] })
  let calls = 0
  let failures = 0
  let accepted = false
  let finish!: () => void
  pollTaskProgress(3000, async current => {
    calls++
    await new Promise<void>(resolve => { finish = resolve })
    accepted = current()
  }, () => failures++)
  t.mock.timers.tick(31 * 60_000)
  finish()
  await Promise.resolve()
  assert.equal(calls, 1)
  assert.equal(accepted, false)
  assert.equal(failures, 1)
})

test('poll resets consecutive failures on recovery and stops immediately for missing tasks', async t => {
  t.mock.timers.enable({ apis: ['setTimeout', 'setInterval'] })
  const tick = async () => {
    t.mock.timers.tick(2000)
    await Promise.resolve()
  }
  for (const status of [404, 410, 503]) {
    let count = 0
    const failures: boolean[] = []
    pollTaskProgress(2000, async () => {
      if (++count !== 3) throw { $httpStatus: status }
    }, expired => failures.push(expired))
    for (let i = 0; i < 8; i++) await tick()
    assert.equal(count, status === 503 ? 6 : 1)
    assert.deepEqual(failures, [status !== 503])
  }
})

test('stopping a poll clears both timers', t => {
  t.mock.timers.enable({ apis: ['setTimeout', 'setInterval'] })
  const stop = pollTaskProgress(2000, async () => assert.fail('late poll'), () => assert.fail('late timeout'))
  stop()
  t.mock.timers.tick(31 * 60_000)
})
