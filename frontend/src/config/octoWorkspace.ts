// Shared by the platform sidebar, settings shortcuts and route metadata.
// A deployment can hide channels without disabling the operations workspace.
export const channelMenu = {
  title: '渠道接入',
  icon: 'channels',
  iconName: 'chat-message',
  path: 'channels',
  routeName: 'knowledgeChannels',
  minRole: 'admin',
  requiredCapability: 'integrations.im',
} as const

export const operationsMenu = {
  title: '知识运营',
  icon: 'issues',
  iconName: 'task',
  path: 'issues',
  routeName: 'knowledgeOperations',
  minRole: 'admin',
} as const

type WorkspaceMenu = typeof channelMenu | typeof operationsMenu
export const octoWorkspaceMenus: readonly WorkspaceMenu[] = [channelMenu, operationsMenu]

// A shortcut must not outlive the registered module or bypass the route policy.
// Knowledge-use checks that protect deletion remain independent of navigation.
export function canOpenOctoGroups(
  router: { hasRoute: (name: string) => boolean },
  auth: { hasRole: (role: 'admin') => boolean; canAccessAllTenants?: boolean },
  deployment: { isSupported: (key: 'integrations.im') => boolean },
) {
  return router.hasRoute('octoGroups') && router.hasRoute(channelMenu.routeName)
    && (auth.hasRole(channelMenu.minRole) || !!auth.canAccessAllTenants)
    && deployment.isSupported(channelMenu.requiredCapability)
}
