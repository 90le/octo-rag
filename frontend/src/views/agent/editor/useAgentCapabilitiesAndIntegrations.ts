import { computed, ref, watch, type ComputedRef, type Ref } from 'vue';
import type { Router } from 'vue-router';
import type {
  AllowedToolsWarnings,
  CustomAgent,
  CustomAgentConfig,
} from '@/api/agent';
import type { CollaborationPolicyView } from '@/api/chat/collaboration';
import type { ModelConfig } from '@/api/model';
import type { StorageEngineStatusItem } from '@/api/system';
import type { WebSearchProviderEntity } from '@/api/web-search-provider';
import { integrationSectionKey } from '../../../config/settingsRoute';
import type { useAuthStore } from '@/stores/auth';
import type { useChatResourcesStore } from '@/stores/chatResources';
import type { useEditorResourcesStore } from '@/stores/editorResources';
import { canEditTeam, isTeamAgent, teamAgentOptions, teamKnowledgeOptions, teamModelOptions, teamScope, type TeamResources } from '../../../utils/agentTeam';
import { sameEffectivePolicy } from '../../../utils/collaborationPolicy';
import { selectInitialModelId } from '../../../utils/modelDefaults';
import {
  clampLevel,
  levelEnablesThinking,
  levelFromLegacy,
  modelCanThink,
  modelCannotDisableThinking,
  optionsFor,
  type ReasoningLevel,
} from '../../../utils/reasoningEffort';
import { agentRoles, roleChangesMatch } from '../agentRoles';
import type { AgentEditorDraft, CatalogSkillRow } from './agentEditorContext';
import { defaultMaxCompletionTokensFor } from './agentEditorDefaults';

export interface UseAgentCapabilitiesAndIntegrationsParams {
  props: { visible: boolean; mode: 'create' | 'edit'; readOnly?: boolean };
  authStore: ReturnType<typeof useAuthStore>;
  chatResources: ReturnType<typeof useChatResourcesStore>;
  editorResources: ReturnType<typeof useEditorResourcesStore>;
  formData: Ref<AgentEditorDraft>;
  editorMode: ComputedRef<'create' | 'edit'>;
  editorAgent: ComputedRef<CustomAgent | null>;
  editorInitializing: Ref<boolean>;
  isAgentMode: ComputedRef<boolean>;
  isBuiltinAgent: ComputedRef<boolean>;
  canAssistEditor: ComputedRef<boolean>;
  agentMode: Ref<'quick-answer' | 'smart-reasoning'>;
  skillsSelectionMode: Ref<'all' | 'selected' | 'none'>;
  catalogSkillRows: ComputedRef<CatalogSkillRow[]>;
  kbsInScope: ComputedRef<Array<{ value: string; label: string }>>;
  filteredKbOptionsForPreset: ComputedRef<Array<{ value: string; disabled: boolean }>>;
  router: Router;
  t: (key: string, params?: Record<string, unknown>) => string;
  getEditorInitGeneration: () => number;
  requestClose: (after?: () => void) => void;
  MessagePlugin: { warning: (msg: string) => void };
  getAgentById: (id: string) => Promise<{ data: CustomAgent }>;
  listIMChannels: (agentId: string) => Promise<{ data?: any[] }>;
  listEmbedChannels: (agentId: string) => Promise<{ data?: any[] }>;
  getCollaborationPolicy: (agentId: string, params: { surface?: 'web' | 'im'; channel_id?: string }) => Promise<{ data: { revision?: string; view: CollaborationPolicyView } }>;
}

export function useAgentCapabilitiesAndIntegrations({
  props,
  authStore,
  chatResources,
  editorResources,
  formData,
  editorMode,
  editorAgent,
  editorInitializing,
  isAgentMode,
  isBuiltinAgent,
  canAssistEditor,
  agentMode,
  skillsSelectionMode,
  catalogSkillRows,
  kbsInScope,
  filteredKbOptionsForPreset,
  router,
  t,
  getEditorInitGeneration,
  requestClose,
  MessagePlugin,
  getAgentById,
  listIMChannels,
  listEmbedChannels,
  getCollaborationPolicy,
}: UseAgentCapabilitiesAndIntegrationsParams) {
  const allModels = ref<ModelConfig[]>([]);
  const storageEngineStatus = ref<StorageEngineStatusItem[]>([]);
  const webSearchProviderList = ref<WebSearchProviderEntity[]>([]);
  const collaborationPolicyRevision = ref('');

  // 默认检索参数
  const defaultEmbeddingTopK = ref(10);
  const defaultKeywordThreshold = ref(0.3);
  const defaultVectorThreshold = ref(0.5);
  const defaultRerankTopK = ref(5);
  const defaultRerankThreshold = ref(0.5);
  const defaultTemperature = ref(0.7);

  type McpSelectOption = { label: string; value: string; disabled?: boolean };
  const mcpOptions = computed<McpSelectOption[]>(() => {
    const services = editorResources.mcpServices || [];
    const selectedIds = new Set<string>(formData.value.config.mcp_services || []);
    const serviceById = new Map(services.map((mcp) => [mcp.id, mcp]));
    const options: McpSelectOption[] = [];

    for (const mcp of services) {
      if (mcp.enabled) {
        options.push({ label: mcp.name, value: mcp.id });
      }
    }

    for (const id of selectedIds) {
      const mcp = serviceById.get(id);
      if (mcp && !mcp.enabled) {
        options.push({
          label: `${mcp.name} (${t('mcpSettings.disabled')})`,
          value: mcp.id,
          disabled: true,
        });
      } else if (!mcp) {
        options.push({
          label: t('agentEditor.mcp.unavailableService'),
          value: id,
          disabled: true,
        });
      }
    }

    return options;
  });

  const showMcpServiceSelect = computed(() =>
    mcpOptions.value.length > 0 || (formData.value.config.mcp_services?.length ?? 0) > 0,
  );

  const imageStorageOptions = computed(() => {
    const statusMap: Record<string, boolean> = {};
    for (const e of storageEngineStatus.value) {
      statusMap[e.name] = e.available;
    }
    return [
      { value: 'local', label: t('settings.storage.engineLocal'), disabled: false },
      { value: 'minio', label: 'MinIO', disabled: statusMap.minio === false },
      { value: 'cos', label: t('settings.storage.engineCos'), disabled: statusMap.cos === false },
      { value: 'tos', label: t('settings.storage.engineTos'), disabled: statusMap.tos === false },
      { value: 's3', label: 'Amazon S3', disabled: statusMap.s3 === false },
      { value: 'oss', label: t('settings.storage.engineOss'), disabled: statusMap.oss === false },
    ];
  });

  const starterSuggestionModeOptions = computed(() => [
    { value: 'curated', label: t('agentEditor.questionSuggestions.modeCurated') },
    { value: 'knowledge', label: t('agentEditor.questionSuggestions.modeKnowledge') },
    { value: 'hybrid', label: t('agentEditor.questionSuggestions.modeHybrid') },
  ]);
  const followUpSuggestionModeOptions = computed(() => [
    { value: 'generated', label: t('agentEditor.questionSuggestions.modeGenerated') },
    { value: 'knowledge', label: t('agentEditor.questionSuggestions.modeKnowledge') },
    { value: 'hybrid', label: t('agentEditor.questionSuggestions.modeHybrid') },
  ]);
  const followUpCategoryOptions = computed(() => [
    { value: 'clarify', label: t('agentEditor.questionSuggestions.categoryClarify') },
    { value: 'deepen', label: t('agentEditor.questionSuggestions.categoryDeepen') },
    { value: 'action', label: t('agentEditor.questionSuggestions.categoryAction') },
  ]);

  const addStarterSuggestion = () => {
    const items = formData.value.config.question_suggestions.starters.items;
    if (items.length < 8) items.push('');
  };

  const removeStarterSuggestion = (index: number) => {
    formData.value.config.question_suggestions.starters.items.splice(index, 1);
  };

  const applyDefaultModelsIfEmpty = () => {
    if (props.mode !== 'create' || !formData.value) return;
    const chatModelId = selectInitialModelId(allModels.value, 'KnowledgeQA');
    const rerankModelId = selectInitialModelId(allModels.value, 'Rerank');
    const vlmModelId = selectInitialModelId(allModels.value, 'VLLM');
    const asrModelId = selectInitialModelId(allModels.value, 'ASR');
    if (!formData.value.config.model_id && chatModelId) {
      formData.value.config.model_id = chatModelId;
    }
    if (!formData.value.config.rerank_model_id && rerankModelId) {
      formData.value.config.rerank_model_id = rerankModelId;
    }
    if (!formData.value.config.vlm_model_id && vlmModelId) {
      formData.value.config.vlm_model_id = vlmModelId;
    }
    if (!formData.value.config.asr_model_id && asrModelId) {
      formData.value.config.asr_model_id = asrModelId;
    }
  };

  const effectiveDefaultMaxCompletionTokens = computed(() =>
    defaultMaxCompletionTokensFor(agentMode.value, formData.value.config.sandbox_config_id),
  );

  const maxCompletionTokensMode = computed({
    get: () => (formData.value.config.max_completion_tokens > 0 ? 'custom' : 'default'),
    set: (mode: 'default' | 'custom') => {
      if (mode === 'default') {
        formData.value.config.max_completion_tokens = 0;
        return;
      }
      if (!formData.value.config.max_completion_tokens) {
        formData.value.config.max_completion_tokens = effectiveDefaultMaxCompletionTokens.value;
      }
    },
  });

  const lastFiniteMaxIterations = ref(10);
  const maxIterationsMode = computed({
    get: () => (formData.value.config.max_iterations < 0 ? 'unlimited' : 'limit'),
    set: (mode: 'limit' | 'unlimited') => {
      if (mode === 'unlimited') {
        if (formData.value.config.max_iterations > 1) {
          lastFiniteMaxIterations.value = formData.value.config.max_iterations;
        }
        formData.value.config.max_iterations = -1;
        return;
      }
      const restored = lastFiniteMaxIterations.value > 1 ? lastFiniteMaxIterations.value : 10;
      formData.value.config.max_iterations = restored;
    },
  });

  const selectedChatModel = computed(() =>
    allModels.value.find(model => model.id === formData.value.config.model_id),
  );
  const selectedChatModelCanThink = computed(() => modelCanThink(selectedChatModel.value?.capabilities));
  const selectedChatModelAlwaysThinks = computed(
    () => modelCannotDisableThinking(selectedChatModel.value?.capabilities),
  );
  const reasoningEffortOptions = computed<ReasoningLevel[]>(() => optionsFor(selectedChatModel.value?.capabilities));
  const reasoningEffortLevel = computed<ReasoningLevel>({
    get: () => levelFromLegacy(formData.value.config.thinking, formData.value.config.reasoning_effort),
    set: (level: ReasoningLevel) => {
      formData.value.config.reasoning_effort = level;
      formData.value.config.thinking = levelEnablesThinking(level);
    },
  });

  const clampReasoningEffortToModel = () => {
    if (!selectedChatModel.value) return;
    const clamped = clampLevel(reasoningEffortLevel.value, reasoningEffortOptions.value);
    if (clamped !== reasoningEffortLevel.value) reasoningEffortLevel.value = clamped;
  };
  watch(
    () => [
      editorInitializing.value,
      formData.value.config.model_id,
      reasoningEffortOptions.value.join(','),
    ].join('|'),
    () => {
      if (!editorInitializing.value) clampReasoningEffortToModel();
    },
    { immediate: true },
  );

  const showTeamSettings = computed(() => {
    if (!props.visible || props.readOnly || editorInitializing.value || !isAgentMode.value || !teamScope(authStore)) return false;
    if (editorMode.value === 'create') return authStore.hasRole('contributor');
    const agent = editorAgent.value;
    return !!agent && isTeamAgent(agent, authStore.effectiveTenantId, agentMode.value) && canEditTeam(agent, authStore);
  });

  const showRoleSettings = computed(() => !isBuiltinAgent.value && !authStore.isLiteMode &&
    !editorInitializing.value && canAssistEditor.value &&
    (editorMode.value === 'create' || (!!editorAgent.value && canEditTeam(editorAgent.value, authStore))));

  const canCoordinate = computed(() => formData.value.config.allow_as_entry !== false &&
    formData.value.config.allow_as_team_lead !== false);

  const teamResources = computed<TeamResources>(() => {
    const agents = chatResources.agents.filter(a => !chatResources.disabledOwnAgentIds.includes(a.id));
    const selected = formData.value.config.selected_skills || [];
    const skills = catalogSkillRows.value.filter(s => s.selectable && (skillsSelectionMode.value === 'all'
      || (skillsSelectionMode.value === 'selected' && selected.includes(s.name))));
    return {
      models: teamModelOptions(allModels.value, authStore.effectiveTenantId),
      agents: teamAgentOptions(agents, authStore.effectiveTenantId),
      coordinators: agents.filter(a => a.config?.allow_as_team_lead && a.config.allow_as_subagent !== false && a.config.model_id).map(a => a.id),
      knowledgeBases: teamKnowledgeOptions(kbsInScope.value, filteredKbOptionsForPreset.value),
      skills: skills.map(s => ({ label: s.name, value: s.name })),
    };
  });

  const loadTeamResources = async () => {
    if (!chatResources.isLoaded('agents')) await chatResources.ensureAgents();
  };

  const agentIMChannelCount = ref(0);
  const agentEmbedChannelCount = ref(0);

  async function loadAgentIntegrationCounts(agentId: string) {
    const generation = getEditorInitGeneration();
    const current = () => props.visible && generation === getEditorInitGeneration() && editorAgent.value?.id === agentId;
    try {
      const [imResp, embedResp] = await Promise.all([
        listIMChannels(agentId),
        listEmbedChannels(agentId),
      ]);
      if (!current()) return;
      agentIMChannelCount.value = imResp?.data?.length ?? 0;
      agentEmbedChannelCount.value = embedResp?.data?.length ?? 0;
    } catch {
      if (!current()) return;
      agentIMChannelCount.value = 0;
      agentEmbedChannelCount.value = 0;
    }
  }

  function gotoIntegrations(tab: 'im' | 'embed') {
    const agentId = editorAgent.value?.id;
    if (!agentId) return;
    const generation = getEditorInitGeneration();
    requestClose(() => {
      if (generation !== getEditorInitGeneration()) return;
      void router.push({ path: '/platform/settings', query: { section: integrationSectionKey(tab), agentId } });
    });
  }

  async function verifyRoleChanges(
    id: string,
    submitted: CustomAgentConfig,
    expectedPolicy?: CollaborationPolicyView | null,
  ): Promise<boolean> {
    if (submitted.collaboration?.mode == null && submitted.department_tag == null &&
        !agentRoles.some(key => submitted[key] != null)) return true;
    const tenant = authStore.effectiveTenantId;
    try {
      const { data } = await getAgentById(id);
      const stored = !!tenant && data?.id === id && (data.tenant_id === tenant || (!data.tenant_id && data.is_builtin)) &&
        !!data.config && roleChangesMatch(submitted, data.config);
      if (!stored) return false;
      if (submitted.collaboration) {
        const { data: policy } = await getCollaborationPolicy(id, { surface: 'web' });
        collaborationPolicyRevision.value = policy.revision || '';
        if (expectedPolicy && !sameEffectivePolicy(expectedPolicy, policy.view)) return false;
      }
      return true;
    } catch {
      return false;
    }
  }

  const notifyAllowedToolsWarnings = (warnings?: AllowedToolsWarnings) => {
    if (warnings?.kept_unknown?.length) {
      MessagePlugin.warning(t('agentEditor.tools.keptUnknownWarning', { names: warnings.kept_unknown.join(', ') }));
    }
    if (warnings?.dropped?.length) {
      MessagePlugin.warning(t('agentEditor.tools.droppedWarning', { names: warnings.dropped.join(', ') }));
    }
  };

  return {
    allModels,
    storageEngineStatus,
    webSearchProviderList,
    collaborationPolicyRevision,
    defaultEmbeddingTopK,
    defaultKeywordThreshold,
    defaultVectorThreshold,
    defaultRerankTopK,
    defaultRerankThreshold,
    defaultTemperature,
    mcpOptions,
    showMcpServiceSelect,
    imageStorageOptions,
    starterSuggestionModeOptions,
    followUpSuggestionModeOptions,
    followUpCategoryOptions,
    addStarterSuggestion,
    removeStarterSuggestion,
    applyDefaultModelsIfEmpty,
    effectiveDefaultMaxCompletionTokens,
    maxCompletionTokensMode,
    lastFiniteMaxIterations,
    maxIterationsMode,
    selectedChatModel,
    selectedChatModelCanThink,
    selectedChatModelAlwaysThinks,
    reasoningEffortOptions,
    reasoningEffortLevel,
    clampReasoningEffortToModel,
    showTeamSettings,
    showRoleSettings,
    canCoordinate,
    teamResources,
    loadTeamResources,
    agentIMChannelCount,
    agentEmbedChannelCount,
    loadAgentIntegrationCounts,
    gotoIntegrations,
    verifyRoleChanges,
    notifyAllowedToolsWarnings,
  };
}
