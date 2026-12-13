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

export const octoWorkspaceMenus = [channelMenu, operationsMenu] as const
