import type { RouteRecordRaw } from 'vue-router'
import { channelMenu, operationsMenu, octoWorkspaceMenus } from '../config/octoWorkspace'

const workspace = () => import('../views/integrations/OctoWorkspace.vue')
const issues = () => import('../views/integrations/OctoIssuesPage.vue')

const base = { requiresInit: true, requiresAuth: true, knowledgeOperations: true }
const admin = { ...base, requiresWorkspaceAdmin: true }
function workspaceMeta(menu: typeof channelMenu | typeof operationsMenu) {
  return {
    ...base,
    workspaceMenu: menu.path,
    requiresWorkspaceAdmin: menu.minRole === 'admin',
    ...('requiredCapability' in menu ? { requiredCapability: menu.requiredCapability } : {}),
  }
}
const channel = workspaceMeta(channelMenu)
const operations = workspaceMeta(operationsMenu)

// These are platform children. The shared router enforces their access metadata
// and owns the settings outlet, including redirects for existing bookmarks.
const children: RouteRecordRaw[] = [
  { path: channelMenu.path, name: channelMenu.routeName, component: workspace, meta: { ...channel } },
  { path: 'channels/octo', name: 'octoGroups', component: workspace, meta: { ...channel } },
  { path: 'issues', name: 'knowledgeIssues', component: issues, meta: { ...operations } },
  { path: 'issues/overview', name: operationsMenu.routeName, component: issues, meta: { ...operations } },
  { path: 'issues/quality', name: 'knowledgeQuality', component: issues, meta: { ...operations } },
  { path: 'issues/reports', name: 'knowledgeReports', component: issues, meta: { ...operations } },
  { path: 'issues/:issueId', name: 'knowledgeIssueDetail', component: issues, meta: { ...operations } },
  {
    path: 'knowledge-bases/:kbId/contacts',
    name: 'knowledgeContacts',
    component: () => import('../views/integrations/KnowledgeContactsPage.vue'),
    meta: { ...admin, workspaceMenu: 'knowledge-bases' },
  },
  {
    path: 'storage-spaces',
    name: 'storageSpaces',
    component: () => import('../views/storage-spaces/StorageSpacesPage.vue'),
    meta: { ...base, workspaceMenu: 'knowledge-bases', requiresSystemAdmin: true },
  },
]

export function registeredWorkspaceRoutes(menus: typeof octoWorkspaceMenus) {
  return children.filter(({ meta }) => meta?.workspaceMenu === 'knowledge-bases'
    || menus.some(menu => menu.path === meta?.workspaceMenu))
}

export const octoWorkspaceRoutes = registeredWorkspaceRoutes(octoWorkspaceMenus)
