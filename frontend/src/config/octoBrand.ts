/** Public product identity for new snippets. Wire names and persisted keys remain stable. */
export const OCTO_PRODUCT = '业问 Octo'
export const OCTO_ID = 'octo'
export const OCTO_WIDGET_FILE = 'octo-widget.js'

/** Paths below Vite's public base, including reverse-proxy prefixes. */
export function publicAssetUrl(file: string, base = import.meta.env?.BASE_URL || '/'): string {
  return `${base.replace(/\/+$/, '')}/${file}`
}
