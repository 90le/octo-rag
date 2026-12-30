import assert from 'node:assert/strict'
import test from 'node:test'
import { execFileSync } from 'node:child_process'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { runInNewContext } from 'node:vm'
import ts from 'typescript'
import { effectScope, ref } from 'vue'
import * as connection from '../../../composables/useSandboxConnection.ts'

const terminal = readFileSync(new URL('./SandboxTerminal.vue', import.meta.url), 'utf8')
const promptUrl = new URL('../../../../../docker/sandbox-pty-prompt.sh', import.meta.url)
const prompt = readFileSync(promptUrl, 'utf8')
const promptPath = fileURLToPath(promptUrl)

test('xterm palette keeps prompt green but ls directories blue', () => {
  assert.match(terminal, /brightGreen: '#07c05f'/)
  assert.match(terminal, /brightBlue: '#729fcf'/)
  assert.doesNotMatch(terminal, /brightBlue: '#07c05f'/)
  assert.match(terminal, /brightCyan: '#34e2e2'/)
  assert.doesNotMatch(terminal, /brightCyan: '#08dd6e'/)
  assert.match(prompt, /\\033\[01;32m/)
  assert.match(prompt, /\\033\[01;34m/)
  assert.doesNotMatch(prompt, /\\033\[01;31m/)
  assert.match(prompt, /\]\\W\\\[/)
  assert.doesNotMatch(prompt, /\]\\w\\\[/)
})

test('hidden terminal does not resize the live PTY to a zero-size fit', () => {
  assert.match(terminal, /function containerHasPtySize/)
  assert.match(terminal, /clientWidth >= 20/)
  assert.match(terminal, /clientHeight >= 20/)
  const start = terminal.indexOf('function applyFit')
  const end = terminal.indexOf('function fitAndFocus')
  assert.ok(start >= 0 && end > start)
  const applyFit = terminal.slice(start, end)
  assert.match(applyFit, /containerHasPtySize\(\)/)
  assert.match(applyFit, /xterm\.cols < 2 \|\| xterm\.rows < 2/)
})

test('PTY output attaches after the first fit so FitAddon cannot wipe the prompt', () => {
  const start = terminal.indexOf('function mountTerminal')
  const end = terminal.indexOf('function unmountTerminal')
  assert.ok(start >= 0 && end > start)
  const mount = terminal.slice(start, end)
  const fitAt = mount.indexOf('applyFit()')
  const outputAt = mount.indexOf('terminal.onOutput')
  assert.ok(fitAt >= 0, 'mountTerminal must fit xterm')
  assert.ok(outputAt >= 0, 'mountTerminal must attach PTY output')
  assert.ok(
    fitAt < outputAt,
    'FitAddon.fit() clears the renderer when cols/rows change; flushing the buffered prompt before that fit leaves an empty cursor until the next keystroke',
  )
  assert.match(terminal, /xterm\.refresh\(0,\s*xterm\.rows\s*-\s*1\)/)
})

test('empty PTY screen is nudged with SIGWINCH, not keystrokes', () => {
  assert.match(terminal, /schedulePromptNudge/)
  assert.match(terminal, /estimatePtySize/)
  assert.match(terminal, /resize\(cols,\s*rows\s*-\s*1\)/)
  assert.doesNotMatch(terminal, /sendInput\(PTY_PROMPT_NUDGE\)/)
  assert.doesNotMatch(terminal, /sendInput\('\\x0c'\)/)
  assert.doesNotMatch(terminal, /sendInput\('\\r'\)/)
})

test('panel open looks up a running sandbox and only provisions on an explicit click', () => {
  assert.match(terminal, /connectLookup/)
  assert.match(terminal, /onMounted\(\(\) => \{\s*connectLookup\(\)/)
  assert.match(terminal, /connect\(\{ provision: false/)
  assert.match(terminal, /connect\(\{ provision: true/)
  assert.match(terminal, /status === 'paused'/)
  assert.match(terminal, /chat\.sandbox\.paused/)
  assert.doesNotMatch(terminal, /not_started/)
})

test('a non-reattachable (Docker) terminal never redials silently after ready', () => {
  const composable = readFileSync(
    new URL('../../../composables/useSandboxTerminal.ts', import.meta.url),
    'utf8',
  )
  assert.match(composable, /reattachable\.value = frame\.reattachable !== false/)
  assert.match(composable, /if \(readyReceived && !reattachable\.value\) return\s*scheduleReconnect\(\)/)
  assert.match(composable, /code === 'SANDBOX_PAUSED' \|\| code === 'SANDBOX_STOPPED'/)
  assert.match(terminal, /chat\.sandbox\.idleDisconnectedNewShell/)
  assert.match(terminal, /chat\.sandbox\.disconnectedNewShell/)
  assert.match(terminal, /chat\.sandbox\.stopped/)
})

test('interactive bash defines Debian-style ls aliases', () => {
  const out = execFileSync('bash', [
    '--norc',
    '--noprofile',
    '-ic',
    `. '${promptPath}'; alias ll; alias la; alias l; alias ls; alias grep`,
  ], { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] })
  assert.match(out, /alias ll='ls -alF'/)
  assert.match(out, /alias la='ls -A'/)
  assert.match(out, /alias l='ls -CF'/)
  assert.match(out, /alias ls='ls --color=auto'/)
  assert.match(out, /alias grep='grep --color=auto'/)
})

test('interactive prompt script does not export PS1 or PROMPT_COMMAND', () => {
  assert.doesNotMatch(prompt, /export PS1/)
  assert.doesNotMatch(prompt, /export PROMPT_COMMAND/)
})

function terminalFixture(t) {
  const source = readFileSync(new URL('../../../composables/useSandboxTerminal.ts', import.meta.url), 'utf8')
  const compiled = ts.transpileModule(source.replaceAll('import.meta.env.BASE_URL', "'/'"), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2022 },
  }).outputText
  const modules = {
    vue: { ref, onUnmounted() {} },
    './useSandboxConnection': connection,
    '@/utils/sandboxPtyId': { readStoredPtyId: () => null, writeStoredPtyId() {} },
    '@/utils/request': { post: async () => ({ data: { ticket: 'test' } }) },
  }
  let socket
  const urls = []
  const exports = {}
  runInNewContext(compiled, {
    exports, require: name => modules[name], URLSearchParams, TextEncoder,
    window: { location: { protocol: 'https:', host: 'test.invalid' } },
    WebSocket: class {
      constructor(url) { socket = this; urls.push(new URL(url)) }
      close() {}
    },
  })
  const scope = effectScope()
  const id = ref('session')
  const session = scope.run(() => exports.useSandboxTerminal(id, ref('agent'), ref(null), () => true))
  t.after(() => { session.dispose(); scope.stop() })
  return {
    session, id, urls,
    closeHandler() { return socket.onclose },
    detail(translate) {
      return exports.workspaceSaveDetail(session.workspaceSaveReason.value, session.workspaceSaveError.value, translate)
    },
    async connect(pending) {
      session.connect()
      await new Promise(resolve => setImmediate(resolve))
      this.frame({ type: 'ready', pending_recovery: pending })
    },
    frame(frame) { socket.onmessage({ data: JSON.stringify(frame) }) },
    idle() { socket.onclose({ code: 1008, reason: 'IDLE_DISCONNECTED' }) },
  }
}

test('workspace save failure survives idle disconnect and clears on session switch', async t => {
  const f = terminalFixture(t)
  await f.connect()
  f.frame({ type: 'error', code: 'IDLE_DISCONNECTED' })
  f.frame({ type: 'error', code: 'workspace_save_failed', message: 'Save conflict', reason: 'save_conflict' })
  f.idle()
  assert.equal(f.session.status.value, 'idle')
  assert.equal(f.session.workspaceSaveError.value, 'Save conflict')
  assert.equal(f.session.pendingRecovery.value, true)
  assert.equal(f.session.workspaceSaveReason.value, 'save_conflict')
  f.id.value = 'another'
  assert.equal(f.session.workspaceSaveReason.value, '')
  assert.equal(f.session.workspaceSaveError.value, '')
  assert.equal(f.session.pendingRecovery.value, false)
})

test('recovery ready retains the warning until a clean ready', async t => {
  const f = terminalFixture(t)
  await f.connect(true)
  assert.equal(f.session.pendingRecovery.value, true)
  f.frame({ type: 'exited' })
  f.frame({ type: 'error', code: 'workspace_save_failed', message: 'Size limit', reason: 'capacity_exceeded' })
  assert.equal(f.session.status.value, 'exited')
  f.idle()
  await f.connect(true)
  assert.equal(f.session.status.value, 'ready')
  assert.equal(f.session.pendingRecovery.value, true)
  assert.equal(f.session.workspaceSaveError.value, 'Size limit')
  assert.equal(f.session.workspaceSaveReason.value, 'capacity_exceeded')
  f.idle()
  await f.connect()
  assert.equal(f.session.pendingRecovery.value, false)
  assert.equal(f.session.workspaceSaveError.value, '')
  assert.match(terminal, /v-if="pendingRecovery \|\| workspaceSaveError"/)
  assert.equal(f.session.workspaceSaveReason.value, '')
  assert.match(terminal, /\{\{ saveDetail \}\}/)
})

test('terminal save reasons select local guidance and preserve unknown server messages', async t => {
  const f = terminalFixture(t)
  await f.connect()
  for (const locale of ['zh-CN', 'zh-TW', 'en-US']) {
    const { default: messages } = await import('../../../i18n/locales/' + locale + '/chat.ts')
    const translate = key => key.split('.').reduce((node, part) => node[part], messages)
    for (const [reason, key] of Object.entries({
      auth_revoked: 'authRevoked', capacity_exceeded: 'capacityExceeded',
      save_conflict: 'saveConflict', save_unconfirmed: 'saveUnconfirmed',
    })) {
      f.frame({ type: 'error', code: 'workspace_save_failed', reason, message: 'Server detail' })
      const detail = f.detail(translate)
      assert.equal(detail, messages.chat.sandbox.workspaceSaveReasons[key])
      assert.ok(detail && detail !== 'Server detail')
      if (locale.startsWith('zh')) assert.match(detail, /[\u4e00-\u9fff]/)
    }
    for (const reason of ['custom', undefined]) {
      f.frame({ type: 'error', code: 'workspace_save_failed', reason, message: 'Server detail' })
      assert.equal(f.detail(translate), 'Server detail')
    }
  }
})

test('workspace_saved clears recovery before or after exit and survives idle close', async t => {
  for (const exitFirst of [false, true]) {
    const f = terminalFixture(t)
    await f.connect()
    f.frame({ type: 'error', code: 'workspace_save_failed', reason: 'save_conflict', message: 'Conflict' })
    f.idle()
    await f.connect(true)
    assert.equal(f.session.pendingRecovery.value, true)
    if (exitFirst) f.frame({ type: 'exited' })
    f.frame({ type: 'workspace_saved' })
    if (!exitFirst) f.frame({ type: 'exited' })
    assert.equal(f.session.status.value, 'exited')
    f.idle()
    assert.equal(f.session.pendingRecovery.value, false)
    assert.equal(f.session.workspaceSaveError.value, '')
    assert.equal(f.session.workspaceSaveReason.value, '')
  }
})

test('disconnect without a save result keeps pending recovery without inventing an error', async t => {
  const f = terminalFixture(t)
  await f.connect(true)
  f.frame({ type: 'exited' })
  f.idle()
  assert.equal(f.session.pendingRecovery.value, true)
  assert.equal(f.session.workspaceSaveError.value, '')
  assert.equal(f.session.workspaceSaveReason.value, '')
  assert.match(terminal, /workspaceSaveError \? t\('chat\.sandbox\.workspaceSaveFailed'\) : t\('chat\.sandbox\.pendingRecovery'\)/)
})

test('a reconnect click during save waits for the old socket and preserves explicit start options', async t => {
  for (const frame of [{ type: 'exited' }, { type: 'error', code: 'IDLE_DISCONNECTED' }, { type: 'error', code: 'INTERNAL' }]) {
    const f = terminalFixture(t)
    await f.connect(true)
    f.frame(frame)
    f.session.connect({ provision: true, cols: 90, rows: 25 })
    f.session.connect({ provision: true, cols: 100, rows: 30 })
    await new Promise(resolve => setImmediate(resolve))
    assert.equal(f.urls.length, 1)
    f.frame({ type: 'workspace_saved' })
    f.closeHandler()({ code: frame.type === 'exited' ? 1000 : 1008, reason: frame.code || '' })
    await new Promise(resolve => setImmediate(resolve))
    assert.equal(f.urls.length, 2)
    const query = f.urls[1].searchParams
    assert.equal(query.get('provision'), '1')
    assert.equal(query.get('agent_id'), 'agent')
    assert.equal(query.get('cols'), '100')
    assert.equal(query.get('rows'), '30')
    assert.equal(f.session.pendingRecovery.value, false)
  }
})

test('dispose and session changes discard queued terminal reconnects', async t => {
  for (const mode of ['dispose', 'switch']) {
    const f = terminalFixture(t)
    await f.connect()
    f.frame({ type: 'exited' })
    f.session.connect({ provision: true })
    const lateClose = f.closeHandler()
    if (mode === 'dispose') f.session.dispose()
    else f.id.value = 'next'
    lateClose({ code: 1000 })
    await new Promise(resolve => setImmediate(resolve))
    assert.equal(f.urls.length, 1)
  }
})

test('a queued lookup does not inherit a prior request to provision', async t => {
  const f = terminalFixture(t)
  await f.connect()
  f.frame({ type: 'exited' })
  f.session.connect({ provision: true })
  f.session.connect()
  f.idle()
  await new Promise(resolve => setImmediate(resolve))
  assert.equal(f.urls.length, 2)
  assert.equal(f.urls[1].searchParams.has('provision'), false)
})
