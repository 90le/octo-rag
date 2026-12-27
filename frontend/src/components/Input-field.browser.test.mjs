import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import { computed, effectScope, nextTick, reactive, watch } from 'vue'

const inputField = readFileSync(new URL('./Input-field.vue', import.meta.url), 'utf8')
const inputFieldLess = readFileSync(new URL('./inputField/input-field.less', import.meta.url), 'utf8')
const agentStateSource = readFileSync(new URL('./inputField/useInputAgentState.ts', import.meta.url), 'utf8')
const chatPage = readFileSync(new URL('../views/chat/index.vue', import.meta.url), 'utf8')

test('composer browser button is disabled and opens settings when the extension is offline', () => {
  const button = inputField.slice(
    inputField.indexOf('class="control-btn browser-source-btn"'),
    inputField.indexOf('<BrowserIcon class="control-icon" />'),
  )
  assert.match(button, /disabled: browserConnection\.knownOffline/)
  assert.match(button, /active: settingsStore\.isLocalBrowserEnabled && browserConnection\.online/)
  assert.match(button, /:aria-disabled="browserConnection\.knownOffline"/)
  assert.match(agentStateSource, /if \(browserConnection\.knownOffline\) \{\s*openBrowserConnectionSettings\(\)/)
  assert.match(agentStateSource, /router\.push\(toolboxLocation\('browserconnection'\)\)/)
  assert.match(inputField, /browserConnection\.watchStatus\(\)/)
  assert.match(inputField, /\$t\('localBrowser\.reconnectHint'\)|\$t\(browserSourceUnavailableHint\)/)
})

test('mention button matches icon controls and leaves the count to the selected chips', () => {
  const css = inputFieldLess.slice(inputFieldLess.indexOf('.kb-btn {'), inputFieldLess.indexOf('.kb-btn-text'))
  assert.match(css, /width: 28px/)
  assert.match(css, /&:hover:not\(\.disabled\):not\(\.active\)/)
  assert.doesNotMatch(css, /box-shadow: inset/)
  assert.doesNotMatch(inputField, /class="kb-count"/)
})

test('a selected browser source keeps brand color on hover', () => {
  const css = inputFieldLess.slice(inputFieldLess.indexOf('.browser-source-btn {'))
  assert.match(css, /&:hover:not\(\.disabled\):not\(\.active\)/)
  assert.match(css, /&\.active \{[\s\S]*&:hover \{[\s\S]*color: var\(--td-brand-color\)/)
  assert.doesNotMatch(css.slice(0, css.indexOf('&.active')), /&:hover:not\(\.disabled\) \{/)
})

test('IM continuation starts no browser status or host approval probe and a revoked subscription is released', async () => {
  assert.match(chatPage, /v-if="webSandboxAllowed && composerApprovals\.length"/)
  const props = reactive({ embeddedMode: false, sessionId: 's', webSandboxAllowed: false })
  const hostGate = inputField.slice(inputField.indexOf('const hostApprovalModeVisible = '), inputField.indexOf('// A transcript belongs'))
  const start = inputField.indexOf('watch(() => props.webSandboxAllowed,')
  const subscription = inputField.slice(start, inputField.indexOf('}, { immediate: true });', start) + '}, { immediate: true });'.length)
  let subscriptions = 0
  const scope = effectScope()
  const visible = scope.run(() => runInNewContext(hostGate + subscription + '; hostApprovalModeVisible', {
    computed, watch, props, deploymentCapabilities: { isSupported: () => true },
    browserConnection: { watchStatus() { subscriptions++ }, unwatchStatus() { subscriptions-- } },
  }))
  assert.equal(visible.value, false)
  assert.equal(subscriptions, 0)
  props.webSandboxAllowed = true
  await nextTick()
  assert.equal(visible.value, true)
  assert.equal(subscriptions, 1)
  props.webSandboxAllowed = false
  await nextTick()
  assert.equal(visible.value, false)
  assert.equal(subscriptions, 0)
  scope.stop()
  assert.equal(subscriptions, 0)
})

test('a chat turn does not request the local browser while the extension is known offline or sandbox access is denied', () => {
  assert.match(
    chatPage,
    /local_browser_enabled:\s*!props\.embeddedMode && agentEnabled && webSandboxAllowed\.value && useSettingsStoreInstance\.isLocalBrowserEnabled && !useBrowserConnectionStore\(\)\.knownOffline/,
  )
})
