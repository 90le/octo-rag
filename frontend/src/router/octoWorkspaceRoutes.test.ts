import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createMemoryHistory, createRouter } from 'vue-router'
import { knowledgeOperationsTarget } from '../config/knowledgeOperationsRoute'
import { channelMenu, operationsMenu, canOpenOctoGroups, octoWorkspaceMenus } from '../config/octoWorkspace'
import { registeredWorkspaceRoutes, octoWorkspaceRoutes } from './octoWorkspaceRoutes'

test('unregistered modules have no matching child or knowledge shortcut', () => {
  for (const menus of [[], [operationsMenu], [channelMenu], octoWorkspaceMenus]) {
    const r = createRouter({
      history: createMemoryHistory(),
      routes: [{ path: '/platform', children: registeredWorkspaceRoutes(menus) }],
    })
    const channel = menus.some(menu => menu.path === channelMenu.path)
    assert.equal(r.hasRoute('knowledgeChannels'), channel)
    assert.equal(r.hasRoute('octoGroups'), channel)
    assert.equal(r.hasRoute('knowledgeReports'), menus.some(menu => menu.path === operationsMenu.path))
    assert.equal(r.hasRoute('knowledgeContacts'), true)
    assert.equal(r.hasRoute('storageSpaces'), true)
    assert.equal(canOpenOctoGroups(r, { hasRole: () => true }, { isSupported: () => true }), channel)
  }
})

test('knowledge shortcuts require the registered route, role and capability', () => {
  const r = { hasRoute: () => true }
  const admin = { hasRole: () => true }
  const crossTenant = { hasRole: () => false, canAccessAllTenants: true }
  const enabled = { isSupported: () => true }
  const disabled = { isSupported: () => false }
  assert.equal(canOpenOctoGroups(r, { hasRole: () => false }, enabled), false)
  assert.equal(canOpenOctoGroups(r, admin, disabled), false)
  assert.equal(canOpenOctoGroups(r, crossTenant, enabled), true)
  assert.equal(canOpenOctoGroups(r, crossTenant, disabled), false)
})

const router = createRouter({
  history: createMemoryHistory(),
  routes: [{ path: '/platform', children: octoWorkspaceRoutes }],
})

test('Octo children preserve names, static paths and distinct administrator roles', () => {
  const expected = new Map([
    ['channels', 'knowledgeChannels'],
    ['channels/octo', 'octoGroups'],
    ['issues', 'knowledgeIssues'],
    ['issues/overview', 'knowledgeOperations'],
    ['issues/quality', 'knowledgeQuality'],
    ['issues/reports', 'knowledgeReports'],
    ['issues/abc', 'knowledgeIssueDetail'],
    ['knowledge-bases/kb1/contacts', 'knowledgeContacts'],
    ['storage-spaces', 'storageSpaces'],
  ])
  assert.equal(octoWorkspaceRoutes.length, expected.size)
  for (const [path, name] of expected) {
    const resolved = router.resolve('/platform/' + path)
    assert.equal(resolved.name, name)
    const system = name === 'storageSpaces'
    assert.deepEqual(resolved.meta, {
      requiresInit: true,
      requiresAuth: true,
      knowledgeOperations: true,
      workspaceMenu: path.startsWith('channels') ? 'channels' : path.startsWith('issues') ? 'issues' : 'knowledge-bases',
      ...(system ? { requiresSystemAdmin: true } : { requiresWorkspaceAdmin: true }),
      ...(path.startsWith('channels') ? { requiredCapability: 'integrations.im' } : {}),
    })
  }
})

test('legacy workspace bookmarks resolve without mounting another settings page', () => {
  const contacts = knowledgeOperationsTarget({ section: 'integration-octo', view: 'contacts', kbId: 'abc' })
  const groups = knowledgeOperationsTarget({ section: 'integration-octo', scope: 'selected' })
  assert.ok(contacts && groups)
  assert.equal(router.resolve(contacts).fullPath, '/platform/knowledge-bases/abc/contacts')
  assert.equal(router.resolve(groups).fullPath, '/platform/channels/octo?scope=selected')
  assert.equal(router.hasRoute('settings'), false)
})

test('deployment prefix appears once in Octo links and legacy bookmark redirects', () => {
  const prefixed = createRouter({
    history: createMemoryHistory('/octo/'),
    routes: [{ path: '/platform', children: octoWorkspaceRoutes }],
  })
  assert.equal(prefixed.resolve('/platform/issues').href, '/octo/platform/issues')
  const groups = knowledgeOperationsTarget({ section: 'integration-octo', scope: 'selected' })
  assert.ok(groups)
  assert.equal(prefixed.resolve(groups).href, '/octo/platform/channels/octo?scope=selected')
})

test('sidebar destinations activate the matching workspace and use the same access policy', () => {
  for (const menu of octoWorkspaceMenus) {
    const target = router.resolve({ name: menu.routeName })
    assert.equal(target.meta.workspaceMenu, menu.path)
    assert.equal(target.meta.requiresWorkspaceAdmin, menu.minRole === 'admin')
    assert.equal(target.meta.requiredCapability, 'requiredCapability' in menu ? menu.requiredCapability : undefined)
  }
  assert.deepEqual(octoWorkspaceMenus.map(item => router.resolve({ name: item.routeName }).path), [
    '/platform/channels', '/platform/issues/overview',
  ])
})
