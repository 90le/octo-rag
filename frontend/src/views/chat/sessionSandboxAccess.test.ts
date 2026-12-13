import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import ts from 'typescript'
import { computed, effectScope, nextTick, reactive, ref, watch } from 'vue'
import { canUseWebSandbox, sessionIMPlatform } from './sessionSandboxAccess.ts'
import { isChannelArtifactMessage } from './channelArtifactMode.ts'
import { collectSessionArtifacts } from '../../utils/sessionArtifacts.ts'
import type { ChatSessionDetail } from '../../api/chat/streamTypes.ts'

test('machine access requires matching confirmed details and is separate from Web continuation', () => {
  const allowed = { id: 's', web_sandbox_allowed: true }
  for (const mode of ['loading', 'channel', 'error']) {
    assert.equal(canUseWebSandbox('s', allowed, mode, false, 'loaded'), false)
  }
  assert.equal(canUseWebSandbox('s', null, 'web', false, 'loaded'), false)
  assert.equal(canUseWebSandbox('other', allowed, 'web', false, 'loaded'), false)
  assert.equal(canUseWebSandbox('s', allowed, 'web', true, 'loaded'), false)
  assert.equal(canUseWebSandbox('s', allowed, 'web', false, 'pending'), true)
  assert.equal(canUseWebSandbox('s', { id: 's' }, 'web', false, 'pending'), false)
  assert.equal(canUseWebSandbox('s', { id: 's' }, 'web', false, 'loaded'), true)
  for (const data of [{ web_sandbox_allowed: false }, { web_sandbox_allowed: 'true' }, { can_continue: true },
    { im_platform: 'OCTO' }, { im_platform: 'feishu' }, { im_origin: { platform: 'octo' } },
    { owner_auth_source: 'IM' }, { ...allowed, im_platform: 'octo' }, { description: 'Auto-created from octo IM integration' },
    { description: 'Thread-based session from octo IM' }]) {
    assert.equal(canUseWebSandbox('s', { id: 's', ...data } as ChatSessionDetail, 'web', false, 'loaded'), false)
  }
})

function source(path: string) {
  const body = readFileSync(new URL(path, import.meta.url), 'utf8').replaceAll('\r\n', '\n')
  return (from: string, to: string) => {
    const start = body.indexOf(from), end = body.indexOf(to, start)
    assert.ok(start >= 0 && end > start, 'missing boundary ' + from)
    return body.slice(start, end)
  }
}
const page = source('./index.vue')
const provider = source('../../composables/useChatSandboxPanel.ts')
const side = source('../../components/chat/SandboxSidePanel.vue')
const compile = (code: string) => ts.transpile(code, { target: ts.ScriptTarget.ES2022 })
const setup = compile(
  provider('export function provideChatSandboxPanel(', 'export function useChatSandboxPanel(').replace('export function', 'function')
  + page('const sessionVisitGuard = ', 'const isAutomationSession = ')
  + page('const sandboxHistory = ', 'const backgroundItems = ')
  + page('const loadSessionAndHydrate = ', 'const inputFieldRef = ')
  + page('const sessionArtifacts = ', '// The panel already deleted')
  + page('const fetchMessageList = ', '// The server is the source of truth'),
)
const sideSetup = compile(side('const canUseRuntime = ', '// --- 左缘'))

function fixture(detail: ChatSessionDetail) {
  const scope = effectScope()
  const data = {
    ref, computed, watch, nextTick, canUseWebSandbox, sessionIMPlatform, isChannelArtifactMessage, collectSessionArtifacts,
    CHAT_SANDBOX_PANEL_KEY: Symbol(), provide() {}, initialPanelWidth: () => 420, t: (s: string) => s,
    session_id: ref(detail.id), currentSession: ref(null), chatMode: ref('loading'), sessionLoadVersion: 0,
    firstQuery: ref(''), props: { embeddedMode: false }, messagesList: reactive<object[]>([]),
    useSettingsStoreInstance: { hydrateSessionInputState() {} },
    getSession: async (id: string) => ({ success: true, data: { ...detail, id } }),
    getMessageList: async (): Promise<unknown> => ({ data: [] }),
  }
  const state = scope.run(() => runInNewContext(setup + ';({ loadSessionAndHydrate, webSandboxAllowed, sandboxPanel, fetchMessageList, sessionArtifacts, showSessionPanel })', data))
  let probes = 0
  const mount = () => scope.run(() => runInNewContext(sideSetup + ';({ desktopMounted, terminalMounted, tabs })', {
    ...data, panel: state.sandboxPanel, props: { sessionId: data.session_id.value, agentId: 'a' },
    useChatResourcesStore: () => ({
      agents: [{ id: 'a', config: { sandbox_config_id: 'c' } }],
      sandboxConfigs: [{ id: 'c', config: { desktop_enabled: true } }],
      ensureSandboxConfigs: async () => { probes++ },
    }),
    useDeploymentCapabilitiesStore: () => ({ isSupported: () => true }),
  }))
  return { state, data, mount, probes: () => probes, stop: () => scope.stop() }
}

test('owned Octo history remains writable with channel and Web files but no probes or retained terminal', async t => {
  const f = fixture({ id: 'octo', im_platform: 'octo', can_continue: true })
  t.after(f.stop)
  const { state, data } = f
  await state.loadSessionAndHydrate('octo')
  assert.equal(data.chatMode.value, 'web')
  assert.equal(state.showSessionPanel.value, false)
  data.messagesList.push(
    { id: 'im-item', channel: 'im', artifacts: [{ index: 2, file_name: 'report.pdf' }] },
    { id: 'web-item', channel: 'web', artifacts: [{ index: 0, file_name: 'review.pdf' }] },
  )
  assert.equal(state.showSessionPanel.value, true)
  const files = state.sessionArtifacts.value
  assert.equal(files[0].channelArtifact, true)
  assert.equal(files[0].index, 2)
  assert.equal(files[1].channelArtifact, undefined)
  const panel = state.sandboxPanel
  panel.open('terminal')
  assert.equal(panel.visible.value, false)
  panel.toggleArtifacts('web-item')
  assert.equal(panel.visible.value, true)
  const scope = f.mount()
  for (const tab of ['terminal', 'desktop']) {
    panel.activeTab.value = tab // emulate a stale tab from a prior Web visit
    await nextTick()
    assert.equal(scope.terminalMounted.value, false)
    assert.equal(scope.desktopMounted.value, false)
  }
  assert.deepEqual(Array.from(scope.tabs.value, (tab: any) => tab.id), ['artifacts'])
  assert.equal(f.probes(), 0)
})

test('legacy history is checked before Web lookup and a late A response cannot unlock a new A visit', async t => {
  const f = fixture({ id: 'A' })
  t.after(f.stop)
  const { data, state } = f
  await state.loadSessionAndHydrate('A')
  assert.equal(state.webSandboxAllowed.value, false)
  let finish!: (data: unknown) => void
  data.getMessageList = () => new Promise(resolve => { finish = resolve })
  const stale = state.fetchMessageList({ session_id: 'A', created_at: '' })
  for (const id of ['B', 'A']) {
    data.session_id.value = id
    await state.loadSessionAndHydrate(id)
  }
  finish({ data: [] })
  await stale
  assert.equal(state.webSandboxAllowed.value, false)
  data.getMessageList = async () => ({ data: [] })
  await state.fetchMessageList({ session_id: 'A', created_at: '' })
  assert.ok(state.webSandboxAllowed.value)
  const view = f.mount()
  state.sandboxPanel.open('terminal')
  await nextTick()
  assert.equal(view.terminalMounted.value, true)
  assert.equal(f.probes(), 1)
  data.getMessageList = async () => ({ data: [{ channel: 'im' }] })
  await state.fetchMessageList({ session_id: 'A', created_at: 'earlier' })
  assert.equal(view.terminalMounted.value, false)
  assert.equal(state.sandboxPanel.visible.value, false)
  data.getMessageList = async () => ({ data: [] })
  await state.fetchMessageList({ session_id: 'A', created_at: '' })
  assert.equal(state.webSandboxAllowed.value, false)
})
