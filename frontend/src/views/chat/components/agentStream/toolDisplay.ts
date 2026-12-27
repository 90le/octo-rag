import { readDocumentReferences } from '../../../../utils/readDocumentReferences.ts';
import { countGrepDocuments, groupGrepChunkResults } from '../../../../utils/grepResultsGroup.ts';
import { getKnowledgeChunksSummaryHtml } from '../../../../utils/knowledgeChunksDisplay.ts';
import { getAttachmentParsingSummaryHtml } from '../../../../utils/attachmentParsingDisplay.ts';
import { mergeDocumentReferences, type KnowledgeReferenceLike } from '../../../../utils/referenceSources.ts';
import { getMcpToolDisplayType, getMcpToolTitle, mcpToolResultOutput } from '../../../../utils/mcpToolDisplay.ts';
import { getCatalogToolDisplayType, getCatalogToolTitle } from '../../../../utils/catalogToolDisplay.ts';
import { getQueryText, getWikiPageText } from '../../../../utils/agent-tool-display.ts';
import {
  formatToolTitleWithDetail,
  getEventSkillName,
  getReadSkillTarget,
  getAttachmentReadTarget,
  getSandboxToolPath,
  skillScriptTitleCommand,
} from '../../../../utils/skillToolDisplay.ts';
import { previewShellCommand } from '../../../../utils/shellExecResult.ts';
import { parseWikiToolReferences } from '../../../../utils/wikiToolReferences.ts';
import { browserToolTitle } from '../../../../utils/browserToolDisplay.ts';
import { delegateAgentAction } from '../../../../utils/collaborationDisplay.ts';
import type { DisplayType } from '../../../../types/tool-results.ts';

export type Translator = (key: string, params?: Record<string, unknown>) => string;

export const TOOL_NAME_KEYS: Record<string, string> = {
  discover_mcp_tools: 'agentStream.mcp.discoverTools',
  call_mcp_tool: 'agentStream.mcp.callTool',
  search_knowledge: 'agentStream.tools.searchKnowledge',
  read_document: 'agentStream.tools.readDocument',
  list_documents: 'agentStream.tools.listDocuments',
  // Retired names still present in stored chat history
  knowledge_search: 'agentStream.tools.searchKnowledge',
  grep_chunks: 'agentStream.tools.grepChunks',
  web_search: 'agentStream.tools.webSearch',
  web_fetch: 'agentStream.tools.webFetch',
  get_document_info: 'agentStream.tools.getDocumentInfo',
  list_knowledge_chunks: 'agentStream.tools.listKnowledgeChunks',
  get_related_documents: 'agentStream.tools.getRelatedDocuments',
  get_document_content: 'agentStream.tools.getDocumentContent',
  wiki_search: 'agentEditor.tools.wikiSearch',
  wiki_read_page: 'agentEditor.tools.wikiReadPage',
  wiki_read_source_doc: 'agentStream.tools.wikiReadSourceDoc',
  wiki_flag_issue: 'agentEditor.tools.wikiFlagIssue',
  wiki_write_page: 'agentEditor.tools.wikiWritePage',
  wiki_replace_text: 'agentEditor.tools.wikiReplaceText',
  wiki_rename_page: 'agentEditor.tools.wikiRenamePage',
  wiki_delete_page: 'agentEditor.tools.wikiDeletePage',
  wiki_read_issue: 'agentEditor.tools.wikiReadIssue',
  wiki_update_issue: 'agentEditor.tools.wikiUpdateIssue',
  todo_write: 'agentStream.tools.todoWrite',
  ask_user: 'agentStream.tools.askUser',
  knowledge_graph_extract: 'agentStream.tools.knowledgeGraphExtract',
  thinking: 'agentStream.tools.thinking',
  attachment_parsing: 'agentStream.tools.attachmentParsing',
  image_analysis: 'agentStream.tools.imageAnalysis',
  query_understand: 'agentStream.tools.queryUnderstand',
  query_knowledge_graph: 'agentStream.tools.queryKnowledgeGraph',
  read_skill: 'agentStream.tools.readSkill',
  read_file: 'agentStream.tools.readFile',
  execute_skill_script: 'agentStream.tools.executeSkillScript',
  list_sandbox_files: 'agentStream.tools.listSandboxFiles',
  read_sandbox_file: 'agentStream.tools.readSandboxFile',
  write_sandbox_file: 'agentStream.tools.writeSandboxFile',
  edit_sandbox_file: 'agentStream.tools.editSandboxFile',
  shell_exec: 'agentStream.tools.shellExec',
  shell_exec_async: 'agentStream.tools.shellExec',
  local_browser: 'localBrowser.local',
  data_analysis: 'agentStream.tools.dataAnalysis',
  data_schema: 'agentStream.tools.dataSchema',
  database_query: 'agentStream.tools.databaseQuery',
  find_operations: 'agentStream.tools.findOperations',
  run_operation: 'agentStream.tools.runOperation',
  spawn_agent: 'agentStream.tools.spawn_agent',
  list_agents: 'agentStream.tools.list_agents',
  send_message: 'agentStream.tools.send_message',
  followup_task: 'agentStream.tools.followup_task',
  interrupt_agent: 'agentStream.tools.interrupt_agent',
  wait_agent: 'agentStream.tools.wait_agent',
  delegate_agent: 'agentStream.tools.delegate_agent',
  delegate_evidence: 'agentStream.tools.delegate_evidence',
  consult_product: 'agentStream.tools.consult_product',
  consult_team: 'agentStream.tools.consult_team',
  open_page: 'agentStream.tools.openPage',
  view_page: 'agentStream.tools.viewPage',
  read_page: 'agentStream.tools.readPage',
  select_tab: 'agentStream.tools.selectTab',
  fill_page: 'agentStream.tools.fillPage',
  search_weknora_docs: 'agentStream.tools.searchWeKnoraDocs',
  read_weknora_doc: 'agentStream.tools.readWeKnoraDoc',
};

export const TOOL_NAME_ENTRIES = Object.entries(TOOL_NAME_KEYS);

const UUID_RE = /[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}/gi;
const ID_LABEL_RE = /\b(knowledge_base_id|knowledge_id|chunk_id|knowledge_base_ids)\s*[:=]\s*/gi;

export const WIKI_EDIT_TOOL_NAMES = new Set([
  'wiki_write_page',
  'wiki_replace_text',
  'wiki_rename_page',
  'wiki_delete_page',
]);

export const WIKI_ISSUE_TOOL_NAMES = new Set([
  'wiki_flag_issue',
  'wiki_read_issue',
  'wiki_update_issue',
]);

export const formatMCPToolName = (rawName: string): string => {
  const rest = rawName.slice(4);
  const parts = rest.split('_');
  if (parts.length <= 1) return rest;
  return parts.map(p => p.charAt(0).toUpperCase() + p.slice(1)).join(' ');
};

export const getLocalizedToolName = (t: Translator, toolName?: string | null): string => {
  if (!toolName) return t('agent.toolFallback');
  const key = TOOL_NAME_KEYS[toolName];
  if (key) return t(key);
  if (toolName.startsWith('mcp_')) {
    return formatMCPToolName(toolName);
  }
  return toolName;
};

export const sanitizeForDisplay = (
  text: string,
  translate: (key: string) => string = (k) => k,
): string => {
  if (!text) return text;
  let result = text;
  for (const [name, i18nKey] of TOOL_NAME_ENTRIES) {
    if (!result.includes(name)) continue;
    result = result.replaceAll(name, translate(i18nKey));
  }
  result = result.replace(/\bmcp_([a-z0-9_]+)/g, (_match, rest) => {
    const parts = rest.split('_');
    return parts.map((p: string) => p.charAt(0).toUpperCase() + p.slice(1)).join(' ');
  });
  result = result.replace(ID_LABEL_RE, '');
  result = result.replace(UUID_RE, '');
  result = result.replace(/(?<!`)`[ \t]*`(?!`)/g, '');
  result = result.replace(/\(\s*\)/g, '');
  return result;
};

export function escapeHtml(value: string): string {
  return String(value)
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;');
}

export const cleanToolOutputContent = (output: unknown): string => {
  const raw = typeof output === 'string' ? output : '';
  return raw
    .replace(/<\/?knowledge_chunks[^>]*>/gi, '')
    .replace(/<\/?chunk[^>]*>/gi, '')
    .trim();
};

export const getToolKnowledgeBaseId = (toolData: any): string | undefined => {
  if (typeof toolData?.knowledge_base_id === 'string' && toolData.knowledge_base_id) {
    return toolData.knowledge_base_id;
  }
  const kbIds = Array.isArray(toolData?.knowledge_base_ids) ? toolData.knowledge_base_ids : [];
  if (kbIds.length === 1 && typeof kbIds[0] === 'string' && kbIds[0]) {
    return kbIds[0];
  }
  return undefined;
};

export const formatToolResultContent = (value: unknown): string => {
  if (typeof value === 'string') return value.trim();
  if (value == null) return '';
  try {
    return JSON.stringify(value, null, 2);
  } catch {
    return String(value);
  }
};

export const isMcpTool = (toolName?: string | null): boolean =>
  String(toolName || '').startsWith('mcp_');

export const toolResultOutput = (event: any): string | undefined => {
  if (getMcpToolDisplayType(event?.tool_name) || getCatalogToolDisplayType(event?.tool_name)) {
    return event?.output || event?.error;
  }
  return mcpToolResultOutput(event);
};

export const resolveToolDisplayType = (event: any): DisplayType | undefined => {
  const mcpType = getMcpToolDisplayType(event?.tool_name);
  if (mcpType) return mcpType;
  const catalogType = getCatalogToolDisplayType(event?.tool_name);
  if (catalogType) return catalogType;
  if (event?.display_type) return event.display_type as DisplayType;
  if (event?.tool_name === 'consult_product' && event?.tool_data && event?.success !== false) {
    return 'product_consultation';
  }
  if ((event?.tool_name === 'delegate_agent' || event?.tool_name === 'delegate_evidence') && event?.tool_data && event?.success !== false) {
    if (event.tool_data.display_type) return event.tool_data.display_type as DisplayType;
    return event.tool_name === 'delegate_evidence' ? 'delegate_evidence' : 'delegate_agent';
  }
  if (event?.tool_name === 'shell_exec' || event?.tool_name === 'shell_exec_async' ||
      event?.tool_name === 'execute_skill_script') {
    return 'shell_exec';
  }
  if (event?.tool_name === 'work_wait') return 'work_wait';
  if (event?.tool_name === 'list_sandbox_files' && event?.success !== false) {
    return 'list_sandbox_files';
  }
  if (event?.tool_name === 'write_sandbox_file' && event?.success !== false) {
    return 'write_sandbox_file';
  }
  if (event?.tool_name === 'edit_sandbox_file' && event?.success !== false) {
    return 'edit_sandbox_file';
  }
  if (event?.tool_name === 'read_skill' && event?.success !== false) {
    return 'read_skill';
  }
  return undefined;
};

export const formatWikiEditResultContent = (t: Translator, toolData: any): string => {
  const rows: Array<[string, unknown]> = [];
  switch (toolData?.display_type) {
    case 'wiki_write_page':
      rows.push(
        [t('chat.wikiFieldSlug'), toolData.slug],
        [t('chat.wikiFieldTitle'), toolData.title],
        [t('chat.wikiFieldPageType'), toolData.page_type],
        [t('chat.wikiFieldSummary'), toolData.summary],
      );
      break;
    case 'wiki_replace_text':
      rows.push(
        [t('chat.wikiFieldSlug'), toolData.slug],
        [t('chat.wikiFieldTitle'), toolData.title],
        [t('chat.wikiFieldOldText'), toolData.old_text],
        [t('chat.wikiFieldNewText'), toolData.new_text],
      );
      break;
    case 'wiki_rename_page':
      rows.push(
        [t('chat.wikiFieldOldSlug'), toolData.old_slug],
        [t('chat.wikiFieldNewSlug'), toolData.new_slug],
        [t('chat.wikiFieldTitle'), toolData.title],
        [t('chat.wikiFieldAffectedPages'), Array.isArray(toolData.affected_pages)
          ? toolData.affected_pages.join(', ')
          : toolData.affected_pages],
      );
      break;
    case 'wiki_delete_page':
      rows.push(
        [t('chat.wikiFieldSlug'), toolData.slug],
        [t('chat.wikiFieldTitle'), toolData.title],
        [t('chat.wikiFieldAffectedPages'), Array.isArray(toolData.affected_pages)
          ? toolData.affected_pages.join(', ')
          : toolData.affected_pages],
      );
      break;
  }
  return rows
    .filter(([, value]) => value !== undefined && value !== null && String(value).trim())
    .map(([label, value]) => `${label}: ${String(value).trim()}`)
    .join('\n');
};

export const buildToolResultReference = (
  t: Translator,
  event: any,
  content: string,
): KnowledgeReferenceLike[] => {
  if (!content) return [];
  const toolName = String(event.tool_name || '');
  const title = getToolTitle(t, event);
  return [{
    id: event.tool_call_id || toolName,
    chunk_type: 'tool_result',
    knowledge_title: title,
    content,
    metadata: {
      title,
      source: getLocalizedToolName(t, toolName),
      tool: toolName,
    },
  }];
};

export function buildToolReferenceItems(t: Translator, event: any): KnowledgeReferenceLike[] {
  if (!event || event.pending) return [];
  const toolName = event.tool_name;
  const toolData = event.tool_data;

  if (isMcpTool(toolName)) {
    const output = formatToolResultContent(event.output) || formatToolResultContent(toolData);
    return buildToolResultReference(t, event, output);
  }

  if (WIKI_ISSUE_TOOL_NAMES.has(toolName)) {
    return buildToolResultReference(t, event, formatToolResultContent(event.output));
  }

  if (!toolData) return [];

  if (toolName === 'wiki_search' || toolName === 'wiki_read_page') {
    return parseWikiToolReferences(toolName, event.output, event.tool_call_id || toolName)
      .map((item) => ({
        id: item.id,
        chunk_type: 'tool_result',
        knowledge_title: item.title,
        content: item.content,
        metadata: {
          title: item.title,
          source: getLocalizedToolName(t, toolName),
          tool: toolName,
          ...(item.slug ? { slug: item.slug } : {}),
          ...(item.knowledgeBaseId ? { knowledge_base_id: item.knowledgeBaseId } : {}),
        },
      }));
  }

  if (WIKI_EDIT_TOOL_NAMES.has(toolName)) {
    return buildToolResultReference(
      t,
      event,
      formatWikiEditResultContent(t, toolData) || formatToolResultContent(event.output),
    );
  }

  if (toolName === 'web_search') {
    const results = Array.isArray(toolData.results) ? toolData.results : [];
    return results
      .filter((item: any) => item?.url)
      .map((item: any, index: number) => ({
        id: item.url,
        chunk_type: 'web_search',
        knowledge_title: item.title || item.source || item.url,
        content: item.snippet || item.content || '',
        metadata: {
          url: item.url,
          title: item.title || '',
          snippet: item.snippet || item.content || '',
        },
        chunk_index: item.result_index ?? index + 1,
      }));
  }

  if (toolName === 'web_fetch') {
    const results = Array.isArray(toolData.results) ? toolData.results : [];
    return results
      .filter((item: any) => item?.url && (!item.status || item.status === 'success'))
      .map((item: any, index: number) => ({
        id: item.url,
        chunk_type: 'web_search',
        knowledge_title: item.url,
        content: item.summary || item.raw_content || '',
        metadata: {
          url: item.url,
          title: item.url,
          snippet: item.summary || item.raw_content || '',
        },
        chunk_index: index + 1,
      }));
  }

  if (toolName === 'search_knowledge' || toolName === 'knowledge_search') {
    const results = Array.isArray(toolData.results) ? toolData.results : [];
    const fallbackKnowledgeBaseId = getToolKnowledgeBaseId(toolData);
    return mergeDocumentReferences(results
      .filter((item: any) => item?.chunk_id || item?.knowledge_id)
      .map((item: any, index: number) => ({
        id: item.chunk_id || `${item.knowledge_id}-${item.result_index ?? index + 1}`,
        knowledge_id: item.knowledge_id,
        knowledge_title: item.faq_standard_question || item.knowledge_title,
        knowledge_base_id: item.knowledge_base_id || fallbackKnowledgeBaseId,
        chunk_index: item.result_index ?? index + 1,
        chunk_type: item.chunk_type,
        content: item.content || '',
      })));
  }

  if (toolName === 'grep_chunks') {
    const chunkResults = Array.isArray(toolData.chunk_results) ? toolData.chunk_results : [];
    if (chunkResults.length) {
      return groupGrepChunkResults(chunkResults)
        .filter((group) => group.knowledge_id || group.title)
        .map((group, index) => ({
          id: group.knowledge_id || group.key,
          chunk_ids: group.chunks.map((chunk) => chunk.chunk_id).filter(Boolean),
          knowledge_id: group.knowledge_id,
          knowledge_title: group.title,
          knowledge_base_id: group.knowledge_base_id,
          chunk_index: index + 1,
          chunk_type: group.is_faq ? 'faq' : undefined,
          content: group.chunks.map((chunk) => chunk.content).filter(Boolean).slice(0, 3).join('\n\n') || group.match_snippet || '',
        }));
    }

    const knowledgeResults = Array.isArray(toolData.knowledge_results) ? toolData.knowledge_results : [];
    return mergeDocumentReferences(knowledgeResults
      .filter((item: any) => item?.knowledge_id)
      .map((item: any, index: number) => ({
        id: item.knowledge_id,
        knowledge_id: item.knowledge_id,
        knowledge_title: item.faq_question || item.knowledge_title,
        knowledge_base_id: item.knowledge_base_id,
        chunk_index: index + 1,
        content: item.match_snippet || '',
      })));
  }

  if (toolName === 'read_document' || toolName === 'list_knowledge_chunks' || toolName === 'wiki_read_source_doc') {
    return readDocumentReferences(toolData, cleanToolOutputContent(event.output), getToolDescription(t, event));
  }

  return [];
}

export const isReferenceDrawerTool = (toolName?: string | null): boolean =>
  isMcpTool(toolName) ||
  WIKI_EDIT_TOOL_NAMES.has(String(toolName || '')) ||
  WIKI_ISSUE_TOOL_NAMES.has(String(toolName || '')) ||
  toolName === 'search_knowledge' ||
  toolName === 'knowledge_search' ||
  toolName === 'web_search' ||
  toolName === 'web_fetch' ||
  toolName === 'grep_chunks' ||
  toolName === 'read_document' ||
  toolName === 'list_knowledge_chunks' ||
  toolName === 'wiki_search' ||
  toolName === 'wiki_read_page' ||
  toolName === 'wiki_read_source_doc';

export const hasResults = (event: any): boolean => {
  if (!event || !event.tool_data) return true;
  const toolName = event.tool_name;
  if (toolName === 'search_knowledge' || toolName === 'knowledge_search') {
    const count = event.tool_data.results?.length || event.tool_data.count || 0;
    return count > 0;
  }
  if (toolName === 'web_search') {
    const count = event.tool_data.results?.length || event.tool_data.count || 0;
    return count > 0;
  }
  if (toolName === 'grep_chunks') {
    const totalMatches = event.tool_data.total_matches || 0;
    const resultCount = event.tool_data.result_count || 0;
    return totalMatches > 0 || resultCount > 0;
  }
  if (toolName === 'read_document' || toolName === 'list_knowledge_chunks') {
    return false;
  }
  if (toolName === 'attachment_parsing' || toolName === 'image_analysis') {
    return false;
  }
  return true;
};

export const hasExpandableResults = (event: any): boolean => {
  if (isReferenceDrawerTool(event?.tool_name)) return false;
  if (typeof event?.error === 'string' && event.error.trim()) return true;
  if ((event?.tool_name === 'open_page' || event?.tool_name === 'view_page') && event.success !== false) return false;
  if (event?.tool_name === 'fill_page' && event.success !== false) return false;
  if ((event?.tool_name === 'read_page' || event?.tool_name === 'select_tab') && event.success !== false) return false;
  return hasResults(event);
};

export const getToolSummary = (t: Translator, event: any): string => {
  if (!event || event.pending || !event.success) return '';
  const toolName = event.tool_name;
  const toolData = event.tool_data;
  if (toolName === 'search_knowledge' || toolName === 'knowledge_search') {
    return '';
  } else if (toolName === 'get_document_info' || toolName === 'list_documents') {
    if (toolData?.title) {
      return t('agentStream.toolSummary.getDocument', { title: toolData.title });
    }
  } else if (toolName === 'read_document' || toolName === 'list_knowledge_chunks') {
    if (toolData?.faq_question) {
      return t('agentStream.toolSummary.listFaqEntry', { question: toolData.faq_question });
    }
    if (toolData?.fetched_chunks !== undefined) {
      const title = toolData?.knowledge_title || toolData?.knowledge_id || t('agentStream.toolSummary.document');
      return t('agentStream.toolSummary.listChunks', { title, fetched: toolData.fetched_chunks, total: toolData.total_chunks ?? '?' });
    }
  } else if (toolName === 'todo_write') {
    const steps = toolData?.steps;
    if (Array.isArray(steps)) {
      const inProgress = steps.filter((s: any) => s.status === 'in_progress').length;
      const pending = steps.filter((s: any) => s.status === 'pending').length;
      const completed = steps.filter((s: any) => s.status === 'completed').length;
      const parts = [];
      if (inProgress > 0) parts.push(`🚀 ${t('agentStream.plan.inProgress')} ${inProgress}`);
      if (pending > 0) parts.push(`📋 ${t('agentStream.plan.pending')} ${pending}`);
      if (completed > 0) parts.push(`✅ ${t('agentStream.plan.completed')} ${completed}`);
      return parts.join(' · ');
    }
  } else if (toolName === 'thinking') {
    return toolData?.thought ? t('agentStream.toolSummary.deepThinking') : '';
  }
  return '';
};

export const getPlanStatusParts = (event: any) => {
  if (!event || !event.tool_data?.steps) {
    return { inProgress: 0, pending: 0, completed: 0 };
  }
  const steps = event.tool_data.steps;
  if (!Array.isArray(steps)) {
    return { inProgress: 0, pending: 0, completed: 0 };
  }
  return {
    inProgress: steps.filter((s: any) => s.status === 'in_progress').length,
    pending: steps.filter((s: any) => s.status === 'pending').length,
    completed: steps.filter((s: any) => s.status === 'completed').length,
  };
};

export const getPlanStatusItems = (t: Translator, event: any) => {
  const parts = getPlanStatusParts(event);
  const items: Array<{ icon: string; class: string; label: string; count: number }> = [];
  if (parts.inProgress > 0) {
    items.push({ icon: 'play-circle', class: 'in-progress', label: t('agentStream.plan.inProgress'), count: parts.inProgress });
  }
  if (parts.pending > 0) {
    items.push({ icon: 'time', class: 'pending', label: t('agentStream.plan.pending'), count: parts.pending });
  }
  if (parts.completed > 0) {
    items.push({ icon: 'check-circle', class: 'completed', label: t('agentStream.plan.completed'), count: parts.completed });
  }
  return items;
};

export const compactionSummaryText = (t: Translator, event: any): string => {
  const before = Number(event?.tokens_before) || 0;
  const after = Number(event?.tokens_after) || 0;
  const parts: string[] = [];
  if (before > 0 && after > 0) {
    parts.push(
      t('agent.contextCompactedSummary', {
        before: before.toLocaleString(),
        after: after.toLocaleString(),
      }),
    );
  }
  if (event?.degraded) parts.push(t('agent.contextCompactedDegraded'));
  return parts.join(t('agent.stepSummarySeparator'));
};

export const getResultsCount = (toolData: any): number => {
  if (!toolData) return 0;
  return Number(toolData.results?.length ?? toolData.count ?? 0) || 0;
};

export const getGrepResultsSummary = (t: Translator, toolData: any): string => {
  if (!toolData) return '';
  const totalChunks = Number(toolData.total_matches ?? 0) || 0;
  const docCount = countGrepDocuments(toolData);
  if (totalChunks === 0) return t('agentStream.search.noResults');
  return t('agentStream.search.grepSummary', {
    chunks: `<strong>${totalChunks}</strong>`,
    docs: `<strong>${docCount}</strong>`,
  });
};

export const getKnowledgeChunksSummary = (t: Translator, toolData: any): string =>
  getKnowledgeChunksSummaryHtml(t as Parameters<typeof getKnowledgeChunksSummaryHtml>[0], toolData);

export const getAttachmentParsingSummary = (t: Translator, event: any): string =>
  getAttachmentParsingSummaryHtml(t as Parameters<typeof getAttachmentParsingSummaryHtml>[0], event);

export const getSandboxToolDetail = (t: Translator, event: any): string => {
  const target = getAttachmentReadTarget(event);
  if (!target) return getSandboxToolPath(event);
  switch (target.kind) {
    case 'list':
      return t('agentStream.attachmentTarget.list');
    case 'file':
      return target.name || t('agentStream.attachmentTarget.file');
    case 'images':
      return target.name
        ? t('agentStream.attachmentTarget.images', { name: target.name })
        : t('agentStream.attachmentTarget.imagesUnnamed');
    case 'image':
      return target.name
        ? t('agentStream.attachmentTarget.image', { name: target.name, n: target.number })
        : t('agentStream.attachmentTarget.imageUnnamed', { n: target.number });
  }
};

export const getDelegateActionLabel = (t: Translator, event: any): string => {
  const action = delegateAgentAction(event);
  return action ? t(`agentStream.delegateActions.${action}`) : '';
};

export const skillScriptCommandLabel = (event: any): string => {
  const fromData = String(event?.tool_data?.command || event?.arguments?.command || '').trim();
  if (fromData) return fromData;
  const skill = String(event?.tool_data?.skill_name || event?.arguments?.skill_name || '').trim();
  const script = String(event?.tool_data?.script_path || event?.arguments?.script_path || '').trim();
  const path = [skill, script].filter(Boolean).join('/');
  const args = event?.tool_data?.args || event?.arguments?.args;
  if (Array.isArray(args) && args.length) {
    return [path, ...args.map((arg: unknown) => String(arg))].filter(Boolean).join(' ');
  }
  return path;
};

export const getToolDescription = (t: Translator, event: any): string => {
  if (event.tool_name === 'local_browser') return browserToolTitle(t as any, event);
  if (event.pending) {
    if (event.tool_name === 'image_analysis') return t('agentStream.toolStatus.imageAnalyzing');
    if (event.tool_name === 'attachment_parsing') return t('agentStream.toolStatus.attachmentParsing');
    if (event.tool_name === 'query_understand') return t('agentStream.toolStatus.queryUnderstanding');
    if (event.tool_name === 'read_skill') {
      const name = getLocalizedToolName(t, event.tool_name);
      return `${formatToolTitleWithDetail(name, getReadSkillTarget(event))}...`;
    }
    if (event.tool_name === 'execute_skill_script') {
      const name = getLocalizedToolName(t, event.tool_name);
      return `${formatToolTitleWithDetail(name, getEventSkillName(event))}...`;
    }
    if (event.tool_name === 'list_sandbox_files' || event.tool_name === 'read_file' || event.tool_name === 'read_sandbox_file' || event.tool_name === 'write_sandbox_file' || event.tool_name === 'edit_sandbox_file') {
      const name = getLocalizedToolName(t, event.tool_name);
      return `${formatToolTitleWithDetail(name, getSandboxToolDetail(t, event))}...`;
    }
    if (event.tool_name === 'shell_exec' || event.tool_name === 'shell_exec_async') {
      return t('agentStream.toolStatus.shellExecRunning');
    }
    if (event.tool_name === 'delegate_agent' || event.tool_name === 'delegate_evidence') {
      const name = getLocalizedToolName(t, event.tool_name);
      return `${formatToolTitleWithDetail(name, getDelegateActionLabel(t, event))}...`;
    }
    const localizedName = getLocalizedToolName(t, event.tool_name);
    return t('agentStream.toolStatus.calling', { name: localizedName });
  }

  const success = event.success === true;
  const toolName = event.tool_name;

  if (toolName === 'search_knowledge' || toolName === 'knowledge_search') {
    return success ? t('agentStream.toolStatus.searchKb') : t('agentStream.toolStatus.searchKbFailed');
  } else if (toolName === 'wiki_search' || toolName === 'wiki_read_page') {
    const localizedName = getLocalizedToolName(t, toolName);
    return success ? localizedName : t('agentStream.toolStatus.calledFailed', { name: localizedName });
  } else if (toolName === 'web_search') {
    return success ? t('agentStream.toolStatus.webSearch') : t('agentStream.toolStatus.webSearchFailed');
  } else if (toolName === 'grep_chunks') {
    return success ? t('agentStream.toolStatus.grepSearch') : t('agentStream.toolStatus.grepSearchFailed');
  } else if (toolName === 'get_document_info' || toolName === 'list_documents') {
    return success ? t('agentStream.toolStatus.getDocInfo') : t('agentStream.toolStatus.getDocInfoFailed');
  } else if (toolName === 'read_document' || toolName === 'get_document_content' || toolName === 'wiki_read_source_doc') {
    return success ? t('agentStream.toolStatus.viewDocument') : t('agentStream.toolStatus.calledFailed', { name: t('agentStream.toolStatus.viewDocument') });
  } else if (toolName === 'thinking') {
    return success ? t('agentStream.toolStatus.thinkingDone') : t('agentStream.toolStatus.thinkingFailed');
  } else if (toolName === 'todo_write') {
    return success ? t('agentStream.toolStatus.updateTodos') : t('agentStream.toolStatus.updateTodosFailed');
  } else if (toolName === 'image_analysis') {
    return success ? t('agentStream.toolStatus.imageAnalysisDone') : t('agentStream.toolStatus.imageAnalysisFailed');
  } else if (toolName === 'attachment_parsing') {
    return success ? t('agentStream.toolStatus.attachmentParsingDone') : t('agentStream.toolStatus.attachmentParsingFailed');
  } else if (toolName === 'query_understand') {
    return success ? t('agentStream.toolStatus.queryUnderstandDone') : t('agentStream.toolStatus.calledFailed', { name: getLocalizedToolName(t, toolName) });
  } else if (toolName === 'shell_exec' || toolName === 'execute_skill_script' || toolName === 'read_skill' || toolName === 'list_sandbox_files' || toolName === 'read_file' || toolName === 'read_sandbox_file' || toolName === 'write_sandbox_file' || toolName === 'edit_sandbox_file') {
    const localizedName = getLocalizedToolName(t, toolName);
    return success ? localizedName : t('agentStream.toolStatus.calledFailed', { name: localizedName });
  } else {
    const localizedName = getLocalizedToolName(t, toolName);
    return success ? t('agentStream.toolStatus.called', { name: localizedName }) : t('agentStream.toolStatus.calledFailed', { name: localizedName });
  }
};

export const getToolTitle = (t: Translator, event: any): string => {
  if (event.tool_name === 'local_browser') return browserToolTitle(t as any, event);
  const mcpTitle = getMcpToolTitle(t as any, event);
  if (mcpTitle) return mcpTitle;
  const catalogTitle = getCatalogToolTitle(t as any, event);
  if (catalogTitle) return catalogTitle;
  if (event.pending) {
    if (event.tool_name === 'image_analysis') return t('agentStream.toolStatus.imageAnalyzing');
    if (event.tool_name === 'attachment_parsing') return t('agentStream.toolStatus.attachmentParsing');
    if (event.tool_name === 'wiki_search' || event.tool_name === 'wiki_read_page') {
      return `${getLocalizedToolName(t, event.tool_name)}...`;
    }
    if (event.tool_name === 'read_skill') {
      const name = getLocalizedToolName(t, event.tool_name);
      return `${formatToolTitleWithDetail(name, getReadSkillTarget(event))}...`;
    }
    if (event.tool_name === 'execute_skill_script') {
      const name = getLocalizedToolName(t, event.tool_name);
      return `${formatToolTitleWithDetail(name, getEventSkillName(event))}...`;
    }
    if (event.tool_name === 'list_sandbox_files' || event.tool_name === 'read_file' || event.tool_name === 'read_sandbox_file' || event.tool_name === 'write_sandbox_file' || event.tool_name === 'edit_sandbox_file') {
      const name = getLocalizedToolName(t, event.tool_name);
      return `${formatToolTitleWithDetail(name, getSandboxToolDetail(t, event))}...`;
    }
    if (event.tool_name === 'shell_exec' || event.tool_name === 'shell_exec_async') {
      return t('agentStream.toolStatus.shellExecRunning');
    }
    if (event.tool_name === 'delegate_agent' || event.tool_name === 'delegate_evidence') {
      const name = getLocalizedToolName(t, event.tool_name);
      return `${formatToolTitleWithDetail(name, getDelegateActionLabel(t, event))}...`;
    }
    const localizedName = getLocalizedToolName(t, event.tool_name);
    return t('agentStream.toolStatus.calling', { name: localizedName });
  }

  const toolName = event.tool_name;
  const isSearchTool = toolName === 'search_knowledge' || toolName === 'knowledge_search' || toolName === 'wiki_search';
  const isWebSearchTool = toolName === 'web_search';
  const isGrepTool = toolName === 'grep_chunks';

  if (isSearchTool) {
    const baseTitle = getToolDescription(t, event);
    const queryText = getQueryText(event.arguments) || getQueryText(event.tool_data);
    return queryText ? `${baseTitle}：「${queryText}」` : baseTitle;
  }

  if (isWebSearchTool) {
    const baseTitle = getToolDescription(t, event);
    let queryText = '';
    if (event.arguments && typeof event.arguments === 'object' && event.arguments.query) {
      const query = event.arguments.query;
      if (Array.isArray(query)) {
        queryText = query.filter((q: any) => q && typeof q === 'string').join('，');
      } else if (typeof query === 'string') {
        queryText = query;
      }
    } else if (event.tool_data && event.tool_data.query) {
      const query = event.tool_data.query;
      if (Array.isArray(query)) {
        queryText = query.filter((q: any) => q && typeof q === 'string').join('，');
      } else if (typeof query === 'string') {
        queryText = query;
      }
    }
    return queryText ? `${baseTitle}：「${queryText}」` : baseTitle;
  }

  if (isGrepTool) {
    const baseTitle = getToolDescription(t, event);
    let patterns: string[] = [];
    if (event.arguments && typeof event.arguments === 'object') {
      if (Array.isArray(event.arguments.queries)) patterns = event.arguments.queries;
      else if (Array.isArray(event.arguments.patterns)) patterns = event.arguments.patterns;
      else if (event.arguments.query) patterns = [event.arguments.query];
      else if (event.arguments.pattern) patterns = [event.arguments.pattern];
    } else if (event.tool_data) {
      if (Array.isArray(event.tool_data.queries)) patterns = event.tool_data.queries;
      else if (Array.isArray(event.tool_data.patterns)) patterns = event.tool_data.patterns;
      else if (event.tool_data.query) patterns = [event.tool_data.query];
      else if (event.tool_data.pattern) patterns = [event.tool_data.pattern];
    }
    if (patterns.length > 0) {
      const displayPatterns = patterns.slice(0, 2);
      const patternText = displayPatterns.join('、');
      const moreText = patterns.length > 2 ? ` +${patterns.length - 2}` : '';
      return `${baseTitle}：「${patternText}${moreText}」`;
    }
    return baseTitle;
  }

  if (toolName === 'wiki_read_page') {
    const pageLabel = String(
      event.tool_data?.title ||
      getWikiPageText(event.arguments) ||
      getWikiPageText(event.tool_data),
    ).trim();
    const baseTitle = getToolDescription(t, event);
    return pageLabel ? `${baseTitle}：「${sanitizeForDisplay(pageLabel)}」` : baseTitle;
  }

  if (toolName === 'read_skill') {
    return formatToolTitleWithDetail(getToolDescription(t, event), getReadSkillTarget(event));
  }

  if (toolName === 'list_sandbox_files' || toolName === 'read_file' || toolName === 'read_sandbox_file' || toolName === 'write_sandbox_file' || toolName === 'edit_sandbox_file') {
    return formatToolTitleWithDetail(getToolDescription(t, event), getSandboxToolDetail(t, event));
  }

  if (toolName === 'execute_skill_script') {
    const command = previewShellCommand(skillScriptCommandLabel(event));
    const baseTitle = formatToolTitleWithDetail(getToolDescription(t, event), getEventSkillName(event));
    const rest = skillScriptTitleCommand(getEventSkillName(event), command);
    return rest ? `${baseTitle}：${rest}` : baseTitle;
  }

  if (toolName === 'shell_exec') {
    const command = previewShellCommand(skillScriptCommandLabel(event));
    const baseTitle = getToolDescription(t, event);
    return command ? `${baseTitle}：${command}` : baseTitle;
  }

  if (toolName === 'delegate_agent' || toolName === 'delegate_evidence') {
    return formatToolTitleWithDetail(getToolDescription(t, event), getDelegateActionLabel(t, event));
  }

  const summary = getToolSummary(t, event);
  return summary || getToolDescription(t, event);
};

export const formatDuration = (ms?: number): string => {
  if (!ms) return '0s';
  if (ms < 1000) return `${ms}ms`;
  const seconds = Math.floor(ms / 1000);
  if (seconds < 60) return `${seconds}s`;
  const minutes = Math.floor(seconds / 60);
  const remainingSeconds = seconds % 60;
  return `${minutes}m ${remainingSeconds}s`;
};
