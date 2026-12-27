import type { KBCapabilities } from '@/api/agent';
import type { AssistantAccessLevel } from '@/api/assistant';
import type { AgentNotReadyReasonKey } from '@/utils/agent-readiness';
import type { ToolText } from '@/utils/agent-tool-list';
import type { ParserEngineRule } from '@/views/knowledge/settings/KBParserSettings.vue';
import type { AgentEditorDraft } from './agentEditorContext';

// 旧入口把技能沙箱拆成独立 tab；合并后仍接受 section=sandbox。
export const AGENT_EDITOR_SECTION_ALIASES: Record<string, string> = {
  sandbox: 'skills',
  team: 'collaboration',
  experts: 'collaboration',
  department: 'collaboration',
};

export function resolveEditorSection(section?: string | null): string {
  const key = section || 'basic';
  return AGENT_EDITOR_SECTION_ALIASES[key] || key;
}

export const VALID_HIGHLIGHT_FIELDS: AgentNotReadyReasonKey[] = [
  'summary_model',
  'rerank_model',
  'allowed_tools',
];

export const sectionForHighlightField = (field: AgentNotReadyReasonKey): string => {
  if (field === 'allowed_tools') return 'tools';
  return 'model';
};

export const FIELD_FLASH_DURATION_MS = 2400;

export const defaultQuickAnswerMaxCompletionTokens = 2048;
export const defaultSmartReasoningMaxCompletionTokens = 24576;
export const defaultSandboxWriteMaxCompletionTokens = 24576;

export const defaultMaxCompletionTokensFor = (mode: string, sandboxConfigId?: string) => {
  if (mode === 'smart-reasoning') {
    return sandboxConfigId
      ? defaultSandboxWriteMaxCompletionTokens
      : defaultSmartReasoningMaxCompletionTokens;
  }
  return defaultQuickAnswerMaxCompletionTokens;
};

// 知识库相关工具列表（用于 watch(hasKnowledgeBase) 从"无"变"有"时 seed 默认工具）
export const knowledgeBaseTools = ['search_knowledge', 'read_document', 'list_documents'];

// Wiki 读取类工具（用于 watch(agentMode) 切到 smart-reasoning 时 seed 默认工具）
export const wikiReadTools = ['wiki_search', 'wiki_read_page', 'read_document', 'wiki_flag_issue'];

export const defaultFormData = {
  name: '',
  description: '',
  is_builtin: false,
  config: {
    // 基础设置
    agent_mode: 'smart-reasoning' as 'quick-answer' | 'smart-reasoning',
    system_prompt: '',
    context_template: '',
    // 模型设置
    model_id: '',
    deep_task_model_id: '',
    rerank_model_id: '',
    temperature: 0.7,
    max_completion_tokens: 0,
    thinking: false, // 默认禁用思考模式
    reasoning_effort: 'off', // 思考强度；与 thinking 布尔保持同步
    citation_enabled: true, // 默认输出知识库/网页来源引用
    // Agent模式设置
    max_iterations: 10,
    llm_call_timeout: 120,  // 120 seconds
    allowed_tools: [] as string[],
    reflection_enabled: false,
    // MCP 服务设置
    mcp_selection_mode: 'none' as 'all' | 'selected' | 'none',
    mcp_services: [] as string[],
    // 对话中触发 OAuth 授权时的等待超时（秒），默认 600
    mcp_auth_wait_timeout: 600,
    // 执行权限上限，默认自动执行
    access_level: 'auto_write' as AssistantAccessLevel,
    // Skills 设置
    skills_selection_mode: 'none' as 'all' | 'selected' | 'none',
    selected_skills: [] as string[],
    // 技能脚本运行在哪份空间沙箱配置上。留空表示禁用脚本执行。
    sandbox_config_id: '' as string,
    // 知识库设置：新建智能体默认选择 "全部知识库"，
    // 让用户无需先去勾选 KB 即可上手；如有需要可改为 "selected" / "none"。
    kb_selection_mode: 'all' as 'all' | 'selected' | 'none',
    knowledge_bases: [] as string[],
    retrieve_kb_only_when_mentioned: false,
    // 智能推理下的类型预设：新建 agent 时默认给 RAG 问答（最常用场景）。
    // 编辑既有 agent 时会被 agent 自己保存的 agent_type 覆盖。
    agent_type: 'rag-qa' as const,
    system_prompt_id: '' as string,
    // 附件上传设置
    image_upload_enabled: false,
    vlm_model_id: '',
    image_storage_provider: '',
    // 附件图片理解 / 扫描件 OCR 开关（默认关闭，避免解析耗时增加）
    attachment_image_understanding: false,
    // 扫描件 OCR 最大页数（0 = 使用全局默认）
    attachment_ocr_max_pages: 0,
    // 单轮问答等待附件解析完成的最长时间（秒，0 = 使用全局默认）
    attachment_parse_wait_timeout_sec: 0,
    // 聊天附件解析引擎策略（按文件类型选引擎）
    chat_parser_engine_rules: [] as ParserEngineRule[],
    // 文件类型限制
    supported_file_types: [] as string[],
    // 数据分析阶段开关（默认关闭，避免在普通问答上多一次 LLM 调用生成 SQL）
    data_analysis_enabled: false,
    // FAQ 策略设置
    faq_priority_enabled: true, // 是否启用 FAQ 优先策略
    faq_direct_answer_threshold: 0.9, // FAQ 直接回答阈值（相似度高于此值直接使用 FAQ 答案）
    faq_score_boost: 1.2, // FAQ 分数加权系数
    // 网络搜索设置
    web_search_enabled: false,
    web_search_max_results: 5,
    // 多轮对话设置
    multi_turn_enabled: false,
    history_turns: 5,
    retain_retrieval_history: false,
    // 长期记忆：默认跟随空间设置。写 true 与不写等价，只有 false 才会
    // 让这个智能体单独不读记忆。
    memory_enabled: true,
    // 检索策略设置
    embedding_top_k: 10,
    keyword_threshold: 0.3,
    vector_threshold: 0.5,
    rerank_top_k: 5,
    rerank_threshold: 0.5,
    // 高级设置（普通模式）
    enable_query_expansion: true,
    enable_rewrite: true,
    query_understand_model_id: '',
    rewrite_prompt_system: '',
    rewrite_prompt_user: '',
    fallback_strategy: 'model' as 'fixed' | 'model',
    fallback_response: '',
    fallback_prompt: '',
    question_suggestions: {
      starters: {
        enabled: true,
        mode: 'hybrid' as 'curated' | 'knowledge' | 'hybrid',
        items: [] as string[],
        count: 6,
      },
      follow_ups: {
        enabled: false,
        mode: 'hybrid' as 'generated' | 'knowledge' | 'hybrid',
        count: 3,
        model_id: '',
        additional_instruction: '',
        categories: ['clarify', 'deepen', 'action'] as Array<'clarify' | 'deepen' | 'action'>,
        max_context_turns: 2,
        suppress_on_fallback: true,
        suppress_when_answer_asks_question: true,
        knowledge_fallback: true,
        allow_regenerate: false,
      },
    },
    // 已废弃字段（保留兼容）
    welcome_message: '',
  },
};

export function createDefaultFormData(): AgentEditorDraft {
  return JSON.parse(JSON.stringify(defaultFormData));
}

export function buildAvailableFileTypes(t: (key: string) => string) {
  return [
    { value: 'pdf', label: 'PDF', description: t('agentEditor.fileTypes.pdf') },
    { value: 'docx', label: 'Word / WPS', description: t('agentEditor.fileTypes.word') },
    { value: 'txt', label: t('agentEditor.fileTypes.textLabel'), description: t('agentEditor.fileTypes.text') },
    { value: 'md', label: 'Markdown', description: t('agentEditor.fileTypes.markdown') },
    { value: 'csv', label: 'CSV', description: t('agentEditor.fileTypes.csv') },
    { value: 'xlsx', label: 'Excel', description: t('agentEditor.fileTypes.excel') },
    { value: 'et', label: 'WPS (.et)', description: t('agentEditor.fileTypes.excel') },
    { value: 'dps', label: 'WPS (.dps)', description: '.dps' },
    { value: 'jpg', label: t('agentEditor.fileTypes.imageLabel'), description: t('agentEditor.fileTypes.image') },
  ];
}

export function buildToolTexts(t: (key: string) => string): Record<string, ToolText> {
  return {
    thinking: { label: t('agentEditor.tools.thinking'), description: t('agentEditor.tools.thinkingDesc') },
    todo_write: { label: t('agentEditor.tools.todoWrite'), description: t('agentEditor.tools.todoWriteDesc') },
    ask_user: { label: t('agentEditor.tools.askUser'), description: t('agentEditor.tools.askUserDesc') },
    search_conversations: { label: t('agentEditor.tools.searchConversations'), description: t('agentEditor.tools.searchConversationsDesc') },
    search_knowledge: { label: t('agentEditor.tools.searchKnowledge'), description: t('agentEditor.tools.searchKnowledgeDesc') },
    read_document: { label: t('agentEditor.tools.readDocument'), description: t('agentEditor.tools.readDocumentDesc') },
    list_documents: { label: t('agentEditor.tools.listDocuments'), description: t('agentEditor.tools.listDocumentsDesc') },
    source_browse: { label: t('datasource.source.browse'), description: t('datasource.source.sourceHint') },
    github_release_lookup: { label: t('agentEditor.tools.githubReleaseLookup'), description: t('agentEditor.tools.githubReleaseLookupDesc') },
    octo_knowledge_operations: { label: t('agentEditor.tools.octoKnowledgeOperations'), description: t('agentEditor.tools.octoKnowledgeOperationsDesc') },
    query_knowledge_graph: { label: t('agentEditor.tools.queryGraph'), description: t('agentEditor.tools.queryGraphDesc') },
    database_query: { label: t('agentEditor.tools.dbQuery'), description: t('agentEditor.tools.dbQueryDesc') },
    wiki_search: { label: t('agentEditor.tools.wikiSearch'), description: t('agentEditor.tools.wikiSearchDesc') },
    wiki_read_page: { label: t('agentEditor.tools.wikiReadPage'), description: t('agentEditor.tools.wikiReadPageDesc') },
    wiki_flag_issue: { label: t('agentEditor.tools.wikiFlagIssue'), description: t('agentEditor.tools.wikiFlagIssueDesc') },
    wiki_write_page: { label: t('agentEditor.tools.wikiWritePage'), description: t('agentEditor.tools.wikiWritePageDesc') },
    wiki_replace_text: { label: t('agentEditor.tools.wikiReplaceText'), description: t('agentEditor.tools.wikiReplaceTextDesc') },
    wiki_rename_page: { label: t('agentEditor.tools.wikiRenamePage'), description: t('agentEditor.tools.wikiRenamePageDesc') },
    wiki_delete_page: { label: t('agentEditor.tools.wikiDeletePage'), description: t('agentEditor.tools.wikiDeletePageDesc') },
    wiki_read_issue: { label: t('agentEditor.tools.wikiReadIssue'), description: t('agentEditor.tools.wikiReadIssueDesc') },
    wiki_update_issue: { label: t('agentEditor.tools.wikiUpdateIssue'), description: t('agentEditor.tools.wikiUpdateIssueDesc') },
    data_analysis: { label: t('agentEditor.tools.dataAnalysis'), description: t('agentEditor.tools.dataAnalysisDesc') },
    data_schema: { label: t('agentEditor.tools.dataSchema'), description: t('agentEditor.tools.dataSchemaDesc') },
  };
}

export function buildToolGroups(t: (key: string) => string) {
  return [
    { key: 'base', label: t('agentEditor.tools.groupBase') },
    { key: 'source', label: t('datasource.source.readonly') },
    { key: 'rag', label: t('agentEditor.tools.groupRag') },
    { key: 'wiki_read', label: t('agentEditor.tools.groupWikiRead') },
    { key: 'wiki_edit', label: t('agentEditor.tools.groupWikiEdit') },
    { key: 'wiki_issue', label: t('agentEditor.tools.groupWikiIssue') },
    { key: 'data', label: t('agentEditor.tools.groupData') },
  ];
}

export function mapKbToOption(kb: any, shared: boolean, orgName?: string) {
  const strategy = kb.indexing_strategy;
  const caps: KBCapabilities | undefined = kb.capabilities;
  return {
    label: kb.name,
    value: kb.id,
    type: kb.type || 'document',
    count: kb.type === 'faq' ? (kb.chunk_count || 0) : (kb.knowledge_count || 0),
    shared,
    orgName,
    ragEnabled: caps ? (caps.vector || caps.keyword) : (!strategy || strategy.vector_enabled || strategy.keyword_enabled),
    wikiEnabled: caps ? caps.wiki : (strategy?.wiki_enabled || false),
    capabilities: caps,
  };
}
