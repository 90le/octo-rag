import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import ts from 'typescript'
import { effectScope, ref } from 'vue'
import * as access from './useSandboxConnection.ts'

type Surface = 'Terminal' | 'Desktop'
const flush = () => new Promise<void>(resolve => setImmediate(resolve))
function fixture(surface: Surface, granted = true) {
  const scope = effectScope()
  const source = readFileSync(new URL('./useSandbox' + surface + '.ts', import.meta.url), 'utf8')
  const compiled = ts.transpileModule(source.replaceAll('import.meta.env.BASE_URL', "'/'"), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText
  const id = ref('web')
  const allowed = ref(granted)
  const timers = new Set<() => void>()
  const tickets: Array<{ url: string; signal: AbortSignal; resolve: () => void; reject: (status: number) => void }> = []
  const sockets: URL[] = []
  let closes = 0
  let storedPtyReads = 0
  let dispose!: () => void
  const element = { addEventListener() {}, removeEventListener() {} }
  const modules: Record<string, unknown> = {
    vue: { ref, onUnmounted(fn: () => void) { dispose = fn } },
    './useSandboxConnection': access,
    '@/utils/sandboxPtyId': { readStoredPtyId() { storedPtyReads++; return 21 }, writeStoredPtyId() {} },
    '@/utils/request': {
      post: (url: string, _body: unknown, config: { signal: AbortSignal }) => new Promise((yes, no) => {
        tickets.push({ url, signal: config.signal, resolve: () => yes({ data: { ticket: 'test-ticket' } }),
          reject: status => no({ $httpStatus: status }) })
      }),
    },
    '@novnc/novnc': { default: class {
      addEventListener() {}
      removeEventListener() {}
      disconnect() { closes++ }
    } },
  }
  const exports = {} as Record<string, (...args: unknown[]) => any>
  runInNewContext(compiled, {
    exports, URLSearchParams, TextEncoder, console, require: (name: string) => {
      assert.ok(name in modules, 'unexpected dependency ' + name)
      return modules[name]
    },
    document: element, window: { location: { protocol: 'https:', host: 'test.invalid' } },
    WebSocket: class {
      constructor(url: string) { sockets.push(new URL(url)) }
      addEventListener() {}
      close() { closes++ }
    },
    setTimeout: (fn: () => void) => { timers.add(fn); return fn },
    clearTimeout: (fn: () => void) => { timers.delete(fn) },
  })
  const session = scope.run(() => exports['useSandbox' + surface](id, ref('agent'), ref('workspace'),
    (requested: string) => allowed.value && requested === 'web'))
  const connect = (provision: boolean) => surface === 'Terminal'
    ? session.connect({ provision }) : session.connect(element, { provision })
  return { session, connect, id, allowed, tickets, sockets, timers,
    ptyReads: () => storedPtyReads, closes: () => closes, close: () => { dispose(); scope.stop() } }
}

for (const surface of ['Terminal', 'Desktop'] as const) {
  test(surface + ' never probes, provisions, restores a PTY or reports activity when access is denied', async t => {
    const f = fixture(surface, false)
    t.after(f.close)
    f.connect(false)
    f.connect(true)
    f.session.reportActivity?.()
    await flush()
    assert.equal(f.tickets.length + f.sockets.length + f.timers.size, 0)
    assert.equal(f.ptyReads(), 0)
  })

  test(surface + ' drops an in-flight ticket on A → IM → A even if the transport ignores cancellation', async t => {
    const f = fixture(surface)
    t.after(f.close)
    f.connect(true)
    await flush()
    assert.equal(f.tickets.length, 1)
    f.id.value = 'im'
    f.id.value = 'web'
    assert.equal(f.tickets[0].signal.aborted, true)
    f.tickets[0].resolve()
    await flush()
    f.connect(true)
    f.session.reportActivity?.()
    await flush()
    assert.equal(f.tickets.length, 1)
    assert.equal(f.sockets.length + f.timers.size, 0)
  })

  test(surface + ' preserves Web lookup versus explicit start and disconnects on revocation', async t => {
    for (const provision of [false, true]) {
      const f = fixture(surface)
      t.after(f.close)
      f.connect(provision)
      await flush()
      assert.equal(f.tickets[0].url, '/api/v1/sessions/web/sandbox/' + surface.toLowerCase() + '-ticket')
      f.tickets[0].resolve()
      await flush()
      assert.equal(f.sockets.length, 1)
      const params = f.sockets[0].searchParams
      assert.equal(params.get('provision'), provision ? '1' : null)
      assert.equal(params.get('agent_id'), provision ? 'agent' : null)
      if (surface === 'Terminal') assert.equal(params.get('pty_id'), '21')
      f.allowed.value = false
      f.session.reportActivity?.()
      assert.equal(f.closes(), 1)
      assert.equal(f.tickets.length, 1)
      assert.equal(f.timers.size, 0)
    }
  })

  test(surface + ' does not retry a rejected ticket automatically', async t => {
    const f = fixture(surface)
    t.after(f.close)
    f.connect(false)
    await flush()
    f.tickets[0].reject(403)
    await flush()
    assert.equal(f.session.status.value, 'unauthorized')
    assert.equal(f.sockets.length + f.timers.size, 0)
  })
}
