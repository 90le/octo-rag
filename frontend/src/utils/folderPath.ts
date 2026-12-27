/** Keep in sync with types.MaxKnowledgeFolderDepth on the server. */
export const MAX_FOLDER_DEPTH = 16
/** Keep in sync with types.MaxKnowledgeFolderSegmentLength on the server. */
export const MAX_FOLDER_SEGMENT_LENGTH = 128
/** Keep in sync with types.MaxKnowledgeFolderPathLength on the server. */
export const MAX_FOLDER_PATH_LENGTH = 1024

/**
 * Canonicalize a user-typed folder path the same way the server does, so the
 * move dialog and relative preview image resolver agree on the canonical path.
 */
export function normalizeFolderPath(path: string): string {
  const segments: string[] = []
  for (const raw of path.replace(/\\/g, '/').split('/')) {
    let segment = raw.trim().replace(/[. ]+$/, '')
    if (!segment || segment === '.' || segment === '..') continue
    if (segment.length > MAX_FOLDER_SEGMENT_LENGTH) {
      segment = segment.slice(0, MAX_FOLDER_SEGMENT_LENGTH).trim()
    }
    if (!segment) continue
    segments.push(segment)
    if (segments.length >= MAX_FOLDER_DEPTH) break
  }
  let normalized = segments.join('/')
  while (normalized.length > MAX_FOLDER_PATH_LENGTH && segments.length > 0) {
    segments.pop()
    normalized = segments.join('/')
  }
  return normalized
}
