import type { RouteRecordRaw } from 'vue-router'
import { channelMenu, operationsMenu } from '../config/octoWorkspace'

const workspace = () => import('../views/integrations/OctoWorkspace.vue')
const issues = () => import('../views/integrations/OctoIssuesPage.vue')

const base = { requiresInit: true, requiresAuth: true, knowledgeOperations: true }
const admin = { ...base, requiresWorkspaceAdmin: true }
const channel = { ...admin, workspaceMenu: channelMenu.path, requiredCapability: channelMenu.requiredCapability }
const operations = { ...admin, workspaceMenu: operationsMenu.path }

// These are platform children. The shared router enforces their access metadata
// and owns the settings outlet, including redirects for existing bookmarks.
export const octoWorkspaceRoutes: RouteRecordRaw[] = [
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
