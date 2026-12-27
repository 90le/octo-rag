import { nextTick, type Ref } from 'vue';
import type { AgentToolCatalog, AgentType, AgentTypePreset, CustomAgent, PlaceholderDefinition } from '@/api/agent';
import type { ModelConfig } from '@/api/model';
import type { PromptTemplatesConfig, StorageEngineStatusItem } from '@/api/system';
import type { WebSearchProviderEntity } from '@/api/web-search-provider';
import type { useAuthStore } from '@/stores/auth';
import type { useChatResourcesStore } from '@/stores/chatResources';
import type { useEditorResourcesStore } from '@/stores/editorResources';
import type { useOrganizationStore } from '@/stores/organization';
import type { AgentNotReadyReasonKey } from '@/utils/agent-readiness';
import { resolveLoadedAllowedTools } from '../../../utils/agent-tool-list';
import { hydrateAgentPromptRefs } from '../../../utils/agentPromptTemplates';
import { normalizeLegacyToolNames } from '../../../utils/legacy-tool-names';
import { levelEnablesThinking, levelFromLegacy } from '../../../utils/reasoningEffort';
import { newAgentRoles } from '../agentRoles';
import type { AgentEditorDraft } from './agentEditorContext';
import {
  createDefaultFormData,
  FIELD_FLASH_DURATION_MS,
  mapKbToOption,
  sectionForHighlightField,
  VALID_HIGHLIGHT_FIELDS,
} from './agentEditorDefaults';
import type { EditorKbOption } from './useAgentToolsAndKb';

export interface HydrateAgentDraftDeps {
  promptTemplates: PromptTemplatesConfig | null;
  agentToolCatalog: AgentToolCatalog | null;
  storedToolNames: Ref<string[]>;
  keepAllowedToolsUnset: Ref<boolean>;
  lastFiniteMaxIterations: Ref<number>;
}

export function hydrateEditAgentDraft(
  source: CustomAgent,
  deps: HydrateAgentDraftDeps,
): AgentEditorDraft {
  const agentData = JSON.parse(JSON.stringify(source));
  const baseConfig = createDefaultFormData().config;
  agentData.config = { ...baseConfig, ...(agentData.config || {}) };
  if (agentData.config.thinking == null) agentData.config.thinking = false;
  agentData.config.reasoning_effort = levelFromLegacy(agentData.config.thinking, agentData.config.reasoning_effort);
  agentData.config.thinking = levelEnablesThinking(agentData.config.reasoning_effort);
  agentData.config.question_suggestions = {
    starters: {
      ...baseConfig.question_suggestions.starters,
      ...(agentData.config.question_suggestions?.starters || {}),
      items: agentData.config.question_suggestions?.starters?.items || [],
    },
    follow_ups: {
      ...baseConfig.question_suggestions.follow_ups,
      ...(agentData.config.question_suggestions?.follow_ups || {}),
      categories: agentData.config.question_suggestions?.follow_ups?.categories
        || [...baseConfig.question_suggestions.follow_ups.categories],
    },
  };
  if (!agentData.config.knowledge_bases) agentData.config.knowledge_bases = [];
  const storedAllowedTools = agentData.config.allowed_tools;
  agentData.config.allowed_tools = normalizeLegacyToolNames(storedAllowedTools);
  if (!agentData.config.mcp_services) agentData.config.mcp_services = [];
  if (agentData.config.mcp_auth_wait_timeout == null || agentData.config.mcp_auth_wait_timeout <= 0) {
    agentData.config.mcp_auth_wait_timeout = 600;
  }
  if (!agentData.config.access_level) agentData.config.access_level = 'auto_write';
  if (!agentData.config.selected_skills) agentData.config.selected_skills = [];
  if (!agentData.config.supported_file_types) agentData.config.supported_file_types = [];
  if (!agentData.config.chat_parser_engine_rules) agentData.config.chat_parser_engine_rules = [];
  if (agentData.config.attachment_ocr_max_pages == null) agentData.config.attachment_ocr_max_pages = 0;
  if (agentData.config.attachment_parse_wait_timeout_sec == null) agentData.config.attachment_parse_wait_timeout_sec = 0;
  if (agentData.config.max_completion_tokens == null) agentData.config.max_completion_tokens = 0;
  if (agentData.config.memory_enabled == null) agentData.config.memory_enabled = true;
  if (!agentData.config.agent_mode) {
    const isAgent = agentData.config.max_iterations < 0 || agentData.config.max_iterations > 1
      || (agentData.config.allowed_tools && agentData.config.allowed_tools.length > 0);
    agentData.config.agent_mode = isAgent ? 'smart-reasoning' : 'quick-answer';
  }
  const loadedTools = resolveLoadedAllowedTools(
    storedAllowedTools == null ? null : agentData.config.allowed_tools,
    agentData.config.agent_mode,
    deps.agentToolCatalog,
  );
  agentData.config.allowed_tools = loadedTools.tools;
  deps.keepAllowedToolsUnset.value = loadedTools.keepUnset;
  deps.storedToolNames.value = [...loadedTools.tools];
  agentData.config = hydrateAgentPromptRefs(agentData.config, deps.promptTemplates);
  if (agentData.config.max_iterations > 1) {
    deps.lastFiniteMaxIterations.value = agentData.config.max_iterations;
  }
  return agentData;
}

export interface CreateAgentDraftDeps {
  isLiteMode: boolean;
  defaultEmbeddingTopK: number;
  defaultKeywordThreshold: number;
  defaultVectorThreshold: number;
  defaultRerankTopK: number;
  defaultRerankThreshold: number;
  defaultTemperature: number;
  defaultAgentSystemPrompt: string;
  defaultNormalSystemPrompt: string;
  defaultContextTemplate: string;
  defaultRewritePromptSystem: string;
  defaultRewritePromptUser: string;
  defaultFallbackPrompt: string;
  defaultFallbackResponse: string;
}

export function buildCreateAgentDraft(deps: CreateAgentDraftDeps): AgentEditorDraft {
  const newFormData = createDefaultFormData();
  if (!deps.isLiteMode) Object.assign(newFormData.config, newAgentRoles());
  newFormData.config.embedding_top_k = deps.defaultEmbeddingTopK;
  newFormData.config.keyword_threshold = deps.defaultKeywordThreshold;
  newFormData.config.vector_threshold = deps.defaultVectorThreshold;
  newFormData.config.rerank_top_k = deps.defaultRerankTopK;
  newFormData.config.rerank_threshold = deps.defaultRerankThreshold;
  newFormData.config.max_completion_tokens = 0;
  newFormData.config.max_iterations = -1;
  newFormData.config.temperature = deps.defaultTemperature;
  const isAgent = newFormData.config.agent_mode === 'smart-reasoning';
  if (isAgent) {
    if (deps.defaultAgentSystemPrompt) newFormData.config.system_prompt = deps.defaultAgentSystemPrompt;
  } else {
    if (deps.defaultNormalSystemPrompt) newFormData.config.system_prompt = deps.defaultNormalSystemPrompt;
    if (deps.defaultContextTemplate) newFormData.config.context_template = deps.defaultContextTemplate;
    if (deps.defaultRewritePromptSystem) newFormData.config.rewrite_prompt_system = deps.defaultRewritePromptSystem;
    if (deps.defaultRewritePromptUser) newFormData.config.rewrite_prompt_user = deps.defaultRewritePromptUser;
    if (deps.defaultFallbackPrompt) newFormData.config.fallback_prompt = deps.defaultFallbackPrompt;
    if (deps.defaultFallbackResponse) newFormData.config.fallback_response = deps.defaultFallbackResponse;
  }
  return newFormData;
}

export interface LoadEditorDependenciesParams {
  chatResources: ReturnType<typeof useChatResourcesStore>;
  editorResources: ReturnType<typeof useEditorResourcesStore>;
  orgStore: ReturnType<typeof useOrganizationStore>;
  allModels: Ref<ModelConfig[]>;
  kbOptions: Ref<EditorKbOption[]>;
  agentTypePresets: Ref<AgentTypePreset[]>;
  agentToolCatalog: Ref<AgentToolCatalog | null>;
  applyPromptTemplateDefaults: (cfg: PromptTemplatesConfig | null) => void;
  storageEngineStatus: Ref<StorageEngineStatusItem[]>;
  webSearchProviderList: Ref<WebSearchProviderEntity[]>;
  placeholderData: Ref<{
    system_prompt: PlaceholderDefinition[];
    agent_system_prompt: PlaceholderDefinition[];
    context_template: PlaceholderDefinition[];
    rewrite_system_prompt: PlaceholderDefinition[];
    rewrite_prompt: PlaceholderDefinition[];
    fallback_prompt: PlaceholderDefinition[];
  }>;
  defaultEmbeddingTopK: Ref<number>;
  defaultKeywordThreshold: Ref<number>;
  defaultVectorThreshold: Ref<number>;
  defaultRerankTopK: Ref<number>;
  defaultRerankThreshold: Ref<number>;
}

export async function loadAgentEditorDependencies(params: LoadEditorDependenciesParams): Promise<boolean> {
  const { chatResources, editorResources, orgStore } = params;
  const [, , editorLoaded, optional] = await Promise.all([
    chatResources.ensureModels(),
    chatResources.ensureKnowledgeBases(),
    editorResources.prefetchAgentEditorDeps(),
    Promise.allSettled([
      chatResources.ensureWebSearchProviders(),
      chatResources.ensureSandboxConfigs(),
    ]),
  ]);

  if (chatResources.allModels.length > 0) params.allModels.value = chatResources.allModels;

  const myKbs = chatResources.rawKnowledgeBases.map((kb: any) => mapKbToOption(kb, false));
  const myKbIds = new Set(myKbs.map(kb => kb.value));
  const sharedKbs = (orgStore.sharedKnowledgeBases || [])
    .filter((shared: any) => shared.knowledge_base && !myKbIds.has(shared.knowledge_base.id))
    .map((shared: any) => mapKbToOption(shared.knowledge_base, true, shared.org_name));
  params.kbOptions.value = [...myKbs, ...sharedKbs];

  params.agentTypePresets.value = editorResources.agentTypePresets as AgentTypePreset[];
  params.agentToolCatalog.value = editorResources.agentTools as AgentToolCatalog | null;
  params.applyPromptTemplateDefaults(editorResources.promptTemplates);
  params.storageEngineStatus.value = editorResources.storageStatus;
  params.webSearchProviderList.value = chatResources.webSearchProviders as WebSearchProviderEntity[];

  if (editorResources.placeholders) params.placeholderData.value = editorResources.placeholders;

  const rc = editorResources.tenantRetrievalConfig as Record<string, number> | null;
  if (rc?.embedding_top_k) params.defaultEmbeddingTopK.value = rc.embedding_top_k;
  if (rc?.keyword_threshold !== undefined) params.defaultKeywordThreshold.value = rc.keyword_threshold;
  if (rc?.vector_threshold !== undefined) params.defaultVectorThreshold.value = rc.vector_threshold;
  if (rc?.rerank_top_k) params.defaultRerankTopK.value = rc.rerank_top_k;
  if (rc?.rerank_threshold !== undefined) params.defaultRerankThreshold.value = rc.rerank_threshold;
  return editorLoaded && optional.every(result => result.status === 'fulfilled');
}

export async function runFieldHighlight(params: {
  field: string;
  generation: number;
  getGeneration: () => number;
  isVisible: () => boolean;
  currentSection: Ref<string>;
  contentWrapperRef: Ref<HTMLElement | null>;
  highlightedField: Ref<AgentNotReadyReasonKey | null>;
  clearFieldHighlight: () => void;
  setHighlightTimer: (timer: ReturnType<typeof setTimeout> | null) => void;
}): Promise<void> {
  if (!VALID_HIGHLIGHT_FIELDS.includes(params.field as AgentNotReadyReasonKey)) return;
  const targetField = params.field as AgentNotReadyReasonKey;
  params.currentSection.value = sectionForHighlightField(targetField);

  await nextTick();
  await new Promise<void>((resolve) => {
    requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
  });

  if (!params.isVisible() || params.generation !== params.getGeneration()) return;
  params.clearFieldHighlight();
  params.highlightedField.value = null;

  const wrapper = params.contentWrapperRef.value;
  const row = wrapper?.querySelector(`[data-agent-field="${targetField}"]`) as HTMLElement | null;
  if (row && wrapper) {
    const rowTop = row.offsetTop;
    const scrollTarget = rowTop - wrapper.clientHeight / 2 + row.clientHeight / 2;
    wrapper.scrollTo({ top: Math.max(0, scrollTarget), behavior: 'auto' });

    await nextTick();
    await new Promise<void>((resolve) => {
      requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
    });
  }

  if (!params.isVisible() || params.generation !== params.getGeneration()) return;
  params.highlightedField.value = targetField;

  if (row) {
    const focusTarget = row.querySelector('.t-input, .t-select-input, input, .t-checkbox') as HTMLElement | null;
    focusTarget?.focus({ preventScroll: true });
  }

  params.setHighlightTimer(setTimeout(() => {
    if (params.highlightedField.value === targetField) {
      params.highlightedField.value = null;
    }
    params.setHighlightTimer(null);
  }, FIELD_FLASH_DURATION_MS));
}
