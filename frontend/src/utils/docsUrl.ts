import { publicAssetUrl } from '../config/octoBrand'

/** Anchors in the guide shipped with the frontend. */
export const DOC_PAGES = {
  home: '', cli: 'cli', tenantAuth: 'access', models: 'models',
  modelsCompat: 'model-compatibility', knowledgeGraph: 'knowledge-graph',
  imIntegration: 'channels', apiOverview: 'api',
  troubleshootingMigrations: 'migrations', sandboxDeployment: 'sandbox',
} as const

export type DocPage = keyof typeof DOC_PAGES

export function docsUrl(page: DocPage, base?: string): string {
  const anchor = DOC_PAGES[page]
  return publicAssetUrl('product-guide.html', base) + (anchor ? '#' + anchor : '')
}
