import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import ts from 'typescript'
import { computed } from 'vue'
import { LOCALE_BUNDLES } from '../../i18n/localeKeyAudit'
import { INTEGRATION_PREVIEW_ITEMS } from '../../config/integrations'
import { integrationSectionKey } from '../../config/settingsRoute'
import { SETTINGS_SECTION_MIN_ROLE } from '../../config/settingsAccess'

// Exercise the actual sidebar grouping without mounting the settings panels.
const source = readFileSync(new URL('./Settings.vue', import.meta.url), 'utf8')
const script = source.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)![1]!
const ast = ts.createSourceFile('Settings.ts', script, ts.ScriptTarget.Latest, true)
const grouping = ast.statements.find((statement) =>
  ts.isVariableStatement(statement) && statement.declarationList.declarations.some(
    (declaration) => ts.isIdentifier(declaration.name) && declaration.name.text === 'navGroups',
  ),
)
assert.ok(grouping, 'Settings must define sidebar groups')
const compiled = ts.transpileModule(grouping.getText(ast), {
  compilerOptions: { target: ts.ScriptTarget.ES2022 },
}).outputText

function groupMenu(groupKey: string, visibleKeys: string[]): string[] {
  const groups = runInNewContext(`${compiled}\nnavGroups.value`, {
    computed,
    navItems: { value: visibleKeys.map((key) => ({ key })) },
    t: (key: string) => key,
    integrationSectionKey,
    INTEGRATION_PREVIEW_ITEMS,
  }) as Array<{ key: string; items: Array<{ key: string }> }>
  const group = groups.find((entry) => entry.key === groupKey)
  return Array.from(group?.items ?? [], (item) => item.key)
}

const integrationMenu = (visibleKeys: string[]) => groupMenu('integrations', visibleKeys)

test('workspace navigation keeps defaults visible to viewers and history management admin-only', () => {
  const workspace = ['tenant', 'members', 'defaults', 'chathistory', 'memory']
  const viewer = workspace.filter((key) => SETTINGS_SECTION_MIN_ROLE[key] === 'viewer')
  assert.deepEqual(groupMenu('workspace', viewer), ['tenant', 'members', 'defaults'])
  assert.equal(SETTINGS_SECTION_MIN_ROLE.chathistory, 'admin')
  assert.deepEqual(groupMenu('workspace', workspace), workspace)
})

const integrationKeys = INTEGRATION_PREVIEW_ITEMS.map((item) => integrationSectionKey(item.key))

test('settings sidebar includes every registered integration, including CLI, in navigation order', () => {
  assert.deepEqual(integrationMenu(['general', ...integrationKeys]), integrationKeys)
})

test('settings sidebar preserves visibility filtering without hiding CLI', () => {
  const visible = integrationKeys.filter((key) => key !== 'integration-api' && key !== 'integration-im')
  assert.deepEqual(integrationMenu(visible), visible)
  assert.deepEqual(integrationMenu(['general']), [])
})

// Keep navigation tests tied to the real close handler, without mounting
// settings panels that require backend services.
const closeHandler = ast.statements.find((statement) =>
  ts.isVariableStatement(statement) && statement.declarationList.declarations.some(
    (declaration) => ts.isIdentifier(declaration.name) && declaration.name.text === 'handleClose',
  ),
)
assert.ok(closeHandler, 'Settings must define a close handler')
const compiledClose = ts.transpileModule(closeHandler.getText(ast), {
  compilerOptions: { target: ts.ScriptTarget.ES2022 },
}).outputText

function closeSettings(back: unknown, section = 'members', path = '/platform/settings'): string[] {
  const actions: string[] = []
  class FocusedElement {
    blur() { actions.push('blur') }
  }
  runInNewContext(`${compiledClose}\nhandleClose()`, {
    document: { activeElement: new FocusedElement() },
    HTMLElement: FocusedElement,
    route: { path, query: { section } },
    uiStore: { closeSettings: () => actions.push('close') },
    router: {
      options: { history: { state: { back } } },
      push: (target: string) => actions.push(`push:${target}`),
      back: () => actions.push('back'),
    },
  })
  return actions
}

test('closing a directly opened settings route stays in the application', () => {
  for (const back of [null, undefined, '', 'https://example.com/', '//example.com/', '/login']) {
    assert.deepEqual(closeSettings(back), ['blur', 'close', 'push:/platform/knowledge-bases'])
  }
})

test('closing settings preserves a known in-app previous route', () => {
  for (const back of ['/platform/knowledge-bases', '/platform/chat/session-123']) {
    assert.deepEqual(closeSettings(back), ['blur', 'close', 'back'])
  }
})

test('closing system settings retains its explicit knowledge-base destination', () => {
  for (const section of ['model-catalog', 'system-global', 'runtime-queues', 'platform-api-keys', 'system-audit-log']) {
    assert.deepEqual(closeSettings('/platform/chat/session-123', section), [
      'blur', 'close', 'push:/platform/knowledge-bases',
    ])
  }
})

test('closing an overlaid settings panel leaves the underlying route alone', () => {
  assert.deepEqual(closeSettings(null, 'general', '/platform/chat/session-123'), ['blur', 'close'])
})

function getPageContext(file: ts.SourceFile, globals: Record<string, unknown>) {
  const publisher = file.statements.find((statement) =>
    ts.isExpressionStatement(statement) && statement.getText(file).startsWith('useAssistantPageContext('),
  )
  assert.ok(publisher, 'the visible settings section should supply assistant context')
  const code = ts.transpileModule(publisher.getText(file), {
    compilerOptions: { target: ts.ScriptTarget.ES2022 },
  }).outputText
  return runInNewContext(code, { ...globals, useAssistantPageContext: (read: () => unknown) => read() })
}

test('assistant context uses only the active, visible settings section', () => {
  const visible = { value: false }
  const currentSection = { value: 'system-global' }
  const navItems = { value: [{ key: 'general' }, { key: 'integration-octo' }] }
  const context = () => getPageContext(ast, { visible, currentSection, navItems })
  assert.equal(context(), null)
  visible.value = true
  assert.equal(context().section, undefined)
  currentSection.value = 'integration-octo'
  assert.deepEqual({ ...context() }, { page: 'settings', section: 'integration-octo' })
  navItems.value = []
  assert.equal(context().section, undefined)
})

test('channel workspaces reuse settings guidance without including a tenant, group or bot ID', () => {
  const workspace = readFileSync(new URL('../integrations/OctoWorkspace.vue', import.meta.url), 'utf8')
  const file = ts.createSourceFile('OctoWorkspace.ts', workspace.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)![1]!, ts.ScriptTarget.Latest, true)
  const workspaceKey = { value: '' }
  const isGroups = { value: true }
  const context = () => getPageContext(file, { workspaceKey, isGroups })
  assert.equal(context(), null)
  workspaceKey.value = 'workspace-a'
  assert.deepEqual({ ...context() }, { page: 'settings', section: 'integration-octo' })
  isGroups.value = false
  assert.deepEqual({ ...context() }, { page: 'settings', section: 'integration-im' })
})

test('assistant follows the displayed system panel, including modal tab changes', () => {
  const system = readFileSync(new URL('../system/SystemSettings.vue', import.meta.url), 'utf8')
  const file = ts.createSourceFile('SystemSettings.ts', system.match(/<script setup lang="ts">([\s\S]*?)<\/script>/)![1]!, ts.ScriptTarget.Latest, true)
  for (const panel of ['access', 'users', 'tenant', 'wiki', 'runtime', 'security', 'other']) {
    const current = getPageContext(file, { activeSettingsSection: { value: panel } })
    assert.deepEqual({ ...current }, { page: 'settings', section: `system-global-${panel}` })
  }
})

test('all three locales cover every settings entry and three distinct starter questions', () => {
  const sidebar = script.slice(script.indexOf('const all: NavItem[]'), script.indexOf('const navGroups'))
  const sections = Array.from(sidebar.matchAll(/\{ key: '([^']+)'/g), match => match[1]!)
  assert.ok(sections.includes('members'))
  const expected = new Set([...sections, ...integrationKeys, 'defaults', 'fallback',
    ...['access', 'users', 'tenant', 'wiki', 'runtime', 'security', 'other'].map(panel => `system-global-${panel}`),
  ])
  expected.delete('models') // The model editor already supplies its own model-specific context.
  for (const [locale, bundle] of Object.entries(LOCALE_BUNDLES)) {
    const pages: Record<string, { description: string; q1: string; q2: string; q3: string }> = {
      ...bundle.assistant.settingsPages, ...bundle.octoAssistant.settingsPages,
    }
    for (const section of expected) {
      const page = pages[section]
      assert.ok(page && page.description.trim(), `${locale} ${section}`)
      assert.equal(new Set([page.q1.trim(), page.q2.trim(), page.q3.trim()].filter(Boolean)).size, 3, `${locale} ${section}`)
    }
  }
})
