import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import test from 'node:test'
import { checkPickup, confirmReceipt, InvalidFile, streamOriginal, Unavailable, type Pickup } from './streamOriginal.ts'
import { rememberPickup, takePickup, validPickupId } from '../../router/originalPickup.ts'

const file: Pickup = {
  name: 'test.pptx', size: 6, sha256: createHash('sha256').update('abcdef').digest('hex'),
  expires_at: '2030-01-01T00:00:00Z', delivery_state: 'sent', pickup_state: 'pending',
}
const tag = '"' + file.sha256 + '"'
const stream = (body: string, range = false, headers = {}) => new Response(body, {
  status: range ? 206 : 200,
  headers: {
    'Content-Length': range ? '3' : '6', ETag: tag,
    ...(range ? { 'Content-Range': 'bytes 3-5/6' } : {}), ...headers,
  },
})
function destination() {
  const events: string[] = []
  return {
    events,
    async write(bytes: Uint8Array) { events.push(new TextDecoder().decode(bytes)) },
    async close() { events.push('close') },
    async abort() { events.push('abort') },
  }
}

test('bounded download resumes once on the same entity then closes only after verification', async () => {
  const out = destination()
  const progress: number[] = []
  await streamOriginal(file, out, async headers => {
    if (!headers.Range) return stream('abc')
    assert.deepEqual(headers, { Range: 'bytes=3-', 'If-Range': tag })
    return stream('def', true)
  }, new AbortController().signal, n => progress.push(n))
  assert.deepEqual(out.events, ['abc', 'def', 'close'])
  assert.deepEqual(progress, [3, 6])
})

test('revocation, version drift, wrong ranges or digest never close a partial file', async () => {
  for (const resume of [
    () => stream('xyz', true),
    () => stream('def', true, { ETag: '"other"' }),
    () => stream('def', true, { 'Content-Length': '4' }),
    () => stream('def', true, { 'Content-Range': 'bytes 2-4/6' }),
    () => stream('abcdef'),
    () => stream('d', true),
    () => { throw new Unavailable() },
  ]) {
    const out = destination()
    await assert.rejects(streamOriginal(file, out, async headers => headers.Range ? resume() : stream('abc'),
      new AbortController().signal, () => {}), (e: unknown) => e instanceof InvalidFile || e instanceof Unavailable)
    assert.equal(out.events.at(-1), 'abort')
    assert.ok(!out.events.includes('close'))
  }
})

test('write cancellation and storage failures abort before commit', async () => {
  const ctrl = new AbortController()
  const out = destination()
  await assert.rejects(streamOriginal(file, out, async () => stream('abcdef'), ctrl.signal, () => ctrl.abort()))
  assert.deepEqual(out.events, ['abcdef', 'abort'])
  const full = destination()
  full.write = async () => { throw new Error('disk full') }
  await assert.rejects(streamOriginal(file, full, async () => stream('abcdef'), new AbortController().signal, () => {}))
  assert.deepEqual(full.events, ['abort'])
  assert.ok(!checkPickup({ ...file, size: -1 }))
})

test('login return accepts one UUID only and cannot carry a URL or token', () => {
  const id = '12345678-1234-4123-8123-123456789abc'
  assert.ok(validPickupId(id))
  for (const invalid of ['//external', id + '?token=x', id + '#other', '..', null]) assert.ok(!validPickupId(invalid))
  const previous = Object.getOwnPropertyDescriptor(globalThis, 'sessionStorage')
  let raw: string | null = null
  Object.defineProperty(globalThis, 'sessionStorage', { configurable: true, value: {
    getItem: () => raw,
    setItem: (_: string, value: string) => { raw = value },
    removeItem: () => { raw = null },
  } })
  try {
    rememberPickup(id)
    assert.equal(takePickup(), id)
    assert.equal(takePickup(), undefined)
    raw = JSON.stringify({ id, until: 0 })
    assert.equal(takePickup(), undefined)
  } finally {
    if (previous) Object.defineProperty(globalThis, 'sessionStorage', previous)
    else Reflect.deleteProperty(globalThis, 'sessionStorage')
  }
})

test('closing starts before committing bytes and receipt waits for close', async () => {
  const out = destination()
  await streamOriginal(file, out, async () => stream('abcdef'), new AbortController().signal, () => {},
    () => out.events.push('closing'))
  assert.deepEqual(out.events, ['abcdef', 'closing', 'close'])
})

test('only a pending prefix (409) allows a bounded retry of the receipt', async () => {
  for (const [status, expected] of [[409, 6], [404, 1], [500, 1]]) {
    let attempts = 0
    await assert.rejects(confirmReceipt(async () => {
      attempts++
      return new Response(null, { status })
    }, new AbortController().signal, async () => {}))
    assert.equal(attempts, expected)
  }
  const controller = new AbortController()
  let attempts = 0
  await assert.rejects(confirmReceipt(async () => {
    attempts++
    return new Response(null, { status: 409 })
  }, controller.signal, async () => { controller.abort() }))
  assert.equal(attempts, 1)
  const codes = [409, 409, 204]
  await confirmReceipt(async () => new Response(null, { status: codes.shift() }), new AbortController().signal, async () => {})
  assert.equal(codes.length, 0)
})
