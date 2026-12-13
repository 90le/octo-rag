import type { KnowledgeFolderNode, KnowledgeFolderTree } from '../api/knowledge-base';
import type { MentionItem } from '../types/mention';

export interface BrowserKnowledgeBase { id: string; name: string; orgName?: string }

/**
 * Keep the directory browser anchored to the trigger without drifting when its
 * content height changes, while clamping it inside the visual viewport
 * (including mobile zoom and on-screen keyboards).
 *
 * When `anchor.bottom` (visual Y coordinate of the menu's bottom edge) is
 * provided alongside `anchor.layoutHeight`, the menu stays bottom-anchored so
 * it grows/shrinks upward from the chat input instead of floating above it.
 */
export function fitBrowserViewport(
  anchor: { left: number; top: number; width: number; bottom?: number; layoutHeight?: number },
  viewport: { left: number; top: number; width: number; height: number },
  zoom = 1,
) {
  const margin = 8;
  const maxWidth = Math.max(0, viewport.width - margin * 2);
  const width = Math.min(anchor.width, maxWidth);
  const left = Math.max(viewport.left + margin, Math.min(anchor.left, viewport.left + viewport.width - width - margin));
  const maxViewportHeight = Math.max(0, viewport.height - margin * 2);

  if (typeof anchor.bottom === 'number' && typeof anchor.layoutHeight === 'number') {
    const minBottomY = viewport.top + margin;
    const maxBottomY = viewport.top + viewport.height - margin;
    const clampedBottomY = Math.max(minBottomY, Math.min(anchor.bottom, maxBottomY));
    const availableAbove = Math.max(0, clampedBottomY - minBottomY);
    const maxHeight = Math.min(360 * zoom, availableAbove, maxViewportHeight);
    return {
      left: `${left / zoom}px`,
      top: 'auto',
      bottom: `${(anchor.layoutHeight - clampedBottomY) / zoom}px`,
      minHeight: '0',
      maxHeight: `${maxHeight / zoom}px`,
      maxWidth: `${maxWidth / zoom}px`,
    };
  }

  const height = Math.min(360 * zoom, maxViewportHeight);
  return {
    left: `${left / zoom}px`,
    top: `${Math.max(viewport.top + margin, Math.min(anchor.top, viewport.top + viewport.height - height - margin)) / zoom}px`,
    bottom: 'auto',
    minHeight: '0',
    maxHeight: `${height / zoom}px`,
    maxWidth: `${maxWidth / zoom}px`,
  };
}

export interface BrowserFile extends MentionItem {
  type: 'file';
  kbId: string;
  folderPath: string;
  fileName: string;
  fileType: string;
  sourceType: string;
  parseStatus: string;
}

const record = (value: unknown): value is Record<string, any> => !!value && typeof value === 'object' && !Array.isArray(value);
const count = (value: unknown): value is number => Number.isSafeInteger(value) && (value as number) >= 0;

export function adaptFolderTree(response: unknown): KnowledgeFolderTree {
  if (!record(response) || response.success !== true || !record(response.data)) throw new Error('Invalid folder response');
  const tree = response.data;
  const validNodes = (nodes: unknown): nodes is KnowledgeFolderNode[] => Array.isArray(nodes) && nodes.every(node =>
    record(node) && typeof node.path === 'string' && !!node.path && typeof node.name === 'string' &&
    count(node.document_count) && count(node.total_count) && (node.children === undefined || validNodes(node.children)));
  if (!count(tree.root_document_count) || !count(tree.total_document_count) || !validNodes(tree.folders)) throw new Error('Invalid folder tree');
  return tree as KnowledgeFolderTree;
}

export function adaptFilePage(response: unknown, kb: BrowserKnowledgeBase) {
  if (!record(response) || response.success !== true || !Array.isArray(response.data) ||
    !count(response.total) || !count(response.page) || response.page < 1 ||
    !count(response.page_size) || response.page_size < 1) throw new Error('Invalid file page');
  const items: BrowserFile[] = response.data.map((file: unknown) => {
    if (!record(file) || typeof file.id !== 'string' || !file.id || file.knowledge_base_id !== kb.id ||
      typeof file.folder_path !== 'string' || typeof (file.title || file.file_name) !== 'string') throw new Error('Invalid file');
    return {
      id: file.id, name: file.title || file.file_name, type: 'file', kbId: kb.id, kbName: kb.name,
      orgName: kb.orgName, folderPath: file.folder_path, fileName: typeof file.file_name === 'string' ? file.file_name : '',
      fileType: file.file_type || '',
      sourceType: file.type || '', parseStatus: file.parse_status || '',
    };
  });
  return { items: [...new Map(items.map(item => [item.id, item])).values()], total: response.total,
    page: response.page, pageSize: response.page_size, hasMore: response.page * response.page_size < response.total };
}

// Mirror AgentFileTypeGroup in internal/utils/import_filetypes.go. ET can be
// indexed as a document, but an XLSX-only data assistant cannot query it.
const agentFileGroups = new Map<string, string>()
for (const group of [['doc', 'docx', 'wps'], ['xls', 'xlsx'], ['jpg', 'jpeg', 'png']] as const) {
  for (const ext of group) agentFileGroups.set(ext, group[0])
}

function agentFileGroup(extension: string) {
  return agentFileGroups.get(extension) ?? extension
}

/** Match the extension aliases used by the existing global file search. */
export function fileDisabledReason(file: BrowserFile, supported: readonly string[], selected: readonly string[] = []) {
  if (selected.includes(file.id)) return 'selected';
  if (file.parseStatus === 'deleting') return 'deleting';
  if (!supported.length) return '';
  // SearchKnowledgeInScopes uses source type for URL/HTML and filename
  // suffixes otherwise. Display titles and parser types are editable.
  const dot = file.fileName.lastIndexOf('.');
  const extension = dot >= 0 ? file.fileName.slice(dot + 1).toLowerCase() : '';
  const family = agentFileGroup(extension);
  const allowed = supported.some(type => {
    const ext = type.trim().replace(/^\./, '').toLowerCase();
    if (ext === 'url' || ext === 'html') return file.sourceType === 'url';
    return ext !== '' && family === agentFileGroup(ext);
  });
  return allowed ? '' : 'unsupported';
}

export function browserErrorKind(error: unknown): 'forbidden' | 'missing' | 'error' {
  const status = record(error) ? error.$httpStatus ?? error.status : undefined;
  return status === 401 || status === 403 ? 'forbidden' : status === 404 ? 'missing' : 'error';
}
