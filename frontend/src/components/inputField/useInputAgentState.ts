import { computed, h, nextTick, ref, watch, type ComputedRef, type Ref } from 'vue';
import type { RouteLocationNormalizedLoaded, Router } from 'vue-router';
import type { CustomAgent, CustomAgentConfig } from '@/api/agent';
import { BUILTIN_QUICK_ANSWER_ID, BUILTIN_SMART_REASONING_ID } from '../../api/agent';
import type { MCPService } from '@/api/mcp-service';
import type { ModelConfig } from '@/api/model';
import type { useBrowserConnectionStore } from '@/stores/browserConnection';
import type { useChatResourcesStore } from '@/stores/chatResources';
import type { useEditorResourcesStore } from '@/stores/editorResources';
import type { useOrganizationStore } from '@/stores/organization';
import type { useSettingsStore } from '@/stores/settings';
import type { useUIStore } from '@/stores/ui';
import { toolboxLocation } from '../../config/toolbox';
import { customAgentStreamMode } from '../../utils/agent-mode';
import {
  canLocallyConfigureAgent,
  getAgentNotReadyReasonKeys,
  resolveAgentNotReadyHighlight,
  resolveAgentNotReadySection,
  type AgentNotReadyReasonKey,
} from '../../utils/agent-readiness';
import {
  isAgentWebSearchEnabled,
  isAgentWebSearchReady,
  isTenantWebSearchReady,
} from '../../utils/agentWebSearch';
import { formatLocalizedList } from '../../utils/format-list';
import {
  kbSatisfiesAgentRequirements,
  type ScopeCapabilities,
} from '../../utils/tool-capabilities';
import { cssViewportSize, getRootZoom, rectToCssPx } from '../../utils/zoom';

export interface UseInputAgentStateParams {
  props: { embeddedMode: boolean; webSandboxAllowed: boolean };
  route: RouteLocationNormalizedLoaded;
  router: Router;
  settingsStore: ReturnType<typeof useSettingsStore>;
  orgStore: ReturnType<typeof useOrganizationStore>;
  uiStore: ReturnType<typeof useUIStore>;
  browserConnection: ReturnType<typeof useBrowserConnectionStore>;
  chatResources: ReturnType<typeof useChatResourcesStore>;
  editorResources: ReturnType<typeof useEditorResourcesStore>;
  agents: Ref<CustomAgent[]>;
  disabledOwnAgentIds: Ref<string[]>;
  allModels: Ref<ModelConfig[]>;
  webSearchProviders: Ref<any[]>;
  locale: Ref<string>;
  t: (key: string, params?: Record<string, unknown>) => string;
  MessagePlugin: { success: (msg: string) => void; warning: (opts: any) => void };
}

export function useInputAgentState({
  props,
  route,
  router,
  settingsStore,
  orgStore,
  uiStore,
  browserConnection,
  chatResources,
  editorResources,
  agents,
  disabledOwnAgentIds,
  allModels,
  webSearchProviders,
  locale,
  t,
  MessagePlugin,
}: UseInputAgentStateParams) {
  const showAgentModeSelector = ref(false);
  const agentModeButtonRef = ref<HTMLElement>();
  const agentModeDropdownStyle = ref<Record<string, string>>({});

  const selectedAgentId = computed({
    get: () => settingsStore.selectedAgentId || BUILTIN_QUICK_ANSWER_ID,
    set: (val: string) => settingsStore.selectAgent(val),
  });

  const selectedAgent = computed(() => {
    const sourceTenantId = settingsStore.selectedAgentSourceTenantId;
    if (sourceTenantId && orgStore.sharedAgents?.length) {
      const shared = orgStore.sharedAgents.find(
        s => s.agent.id === selectedAgentId.value && String(s.source_tenant_id) === sourceTenantId,
      );
      if (shared?.agent) return shared.agent as CustomAgent;
    }
    const mine = agents.value.find(a => a.id === selectedAgentId.value);
    if (mine) return mine;
    return {
      id: BUILTIN_QUICK_ANSWER_ID,
      name: t('input.normalMode'),
      is_builtin: true,
      config: { agent_mode: 'quick-answer' as const },
    } as CustomAgent;
  });

  const selectedSharedAgent = computed(() => {
    const sourceTenantId = settingsStore.selectedAgentSourceTenantId;
    if (!sourceTenantId) return undefined;
    return orgStore.sharedAgents?.find(
      s => s.agent.id === selectedAgentId.value && String(s.source_tenant_id) === sourceTenantId,
    );
  });

  const isCustomAgent = computed(() => {
    const agent = selectedAgent.value;
    return agent && !agent.is_builtin;
  });

  const hasAgentConfig = computed(() => {
    const agent = selectedAgent.value;
    const sourceTenantId = settingsStore.selectedAgentSourceTenantId;
    if (agent?.is_builtin && !sourceTenantId) {
      const builtinAgent = agents.value.find(a => a.id === agent.id);
      return !!builtinAgent?.config;
    }
    return !!agent?.config;
  });

  const currentAgentConfig = computed<Partial<CustomAgentConfig>>(() => {
    const agent = selectedAgent.value;
    const sourceTenantId = settingsStore.selectedAgentSourceTenantId;
    if (agent?.is_builtin && !sourceTenantId) {
      const builtinAgent = agents.value.find(a => a.id === agent.id);
      return builtinAgent?.config || {};
    }
    return agent?.config || {};
  });

  const agentKnowledgeBases = computed(() => {
    if (!hasAgentConfig.value) return [];
    return currentAgentConfig.value?.knowledge_bases || [];
  });

  const agentKBSelectionMode = computed(() => {
    if (!hasAgentConfig.value) return null;
    return currentAgentConfig.value?.kb_selection_mode || 'all';
  });

  const sharedAgentKbList = ref<Array<{ id: string; name: string; type?: string; knowledge_count?: number; chunk_count?: number }>>([]);

  watch([selectedAgentId, () => settingsStore.selectedAgentSourceTenantId], async ([agentId, sourceTenantId], _, onCleanup) => {
    let stale = false;
    onCleanup(() => { stale = true; });
    sharedAgentKbList.value = [];
    if (sourceTenantId && agentId) {
      try {
        const list = await chatResources.ensureAgentKnowledgeBases(agentId, sourceTenantId);
        if (stale) return;
        sharedAgentKbList.value = list.map((kb: any) => ({
          id: kb.id,
          name: kb.name,
          type: kb.type || 'document',
          knowledge_count: kb.knowledge_count,
          chunk_count: kb.chunk_count,
        }));
      } catch {
        // A failed prefetch leaves the new scope empty until the next request.
      }
    }
  }, { immediate: true });

  const isWebSearchEnabledByAgent = computed(() => {
    if (!hasAgentConfig.value) return null;
    return isAgentWebSearchEnabled(currentAgentConfig.value);
  });

  const isWebSearchDisabledByAgent = computed(() => {
    return hasAgentConfig.value && isWebSearchEnabledByAgent.value !== true;
  });

  const isKnowledgeBaseLockedByAgent = computed(() => {
    if (!hasAgentConfig.value) return false;
    return agentKBSelectionMode.value === 'none';
  });

  const isKnowledgeBaseDisabledByAgent = computed(() => {
    if (!hasAgentConfig.value) return false;
    return agentKBSelectionMode.value === 'none';
  });

  const agentModelId = computed(() => {
    if (!hasAgentConfig.value) return null;
    return currentAgentConfig.value?.model_id || null;
  });

  const agentSupportedFileTypes = computed(() => {
    if (!hasAgentConfig.value) return [];
    return currentAgentConfig.value?.supported_file_types || [];
  });

  const agentAllowedTools = computed<string[]>(() => {
    if (!hasAgentConfig.value) return [];
    return currentAgentConfig.value?.allowed_tools || [];
  });

  type SelectionMode = 'all' | 'selected' | 'none';
  const normalizeSelectionMode = (mode?: string): SelectionMode => {
    return mode === 'all' || mode === 'selected' || mode === 'none' ? mode : 'none';
  };

  const agentMCPSelectionMode = computed<SelectionMode>(() => {
    if (!settingsStore.isAgentStreamMode || !hasAgentConfig.value) return 'none';
    return normalizeSelectionMode(currentAgentConfig.value?.mcp_selection_mode);
  });

  const agentMCPServiceIds = computed<string[]>(() => {
    if (agentMCPSelectionMode.value !== 'selected') return [];
    return currentAgentConfig.value?.mcp_services || [];
  });

  const isMCPAllowedByAgent = (service: MCPService) => {
    if (!settingsStore.isAgentStreamMode || !service.enabled) return false;
    const mode = agentMCPSelectionMode.value;
    if (mode === 'none') return false;
    if (mode === 'selected') return agentMCPServiceIds.value.includes(service.id);
    return true;
  };

  const agentSkillsSelectionMode = computed<SelectionMode>(() => {
    if (!settingsStore.isAgentStreamMode || !hasAgentConfig.value) return 'none';
    return normalizeSelectionMode(currentAgentConfig.value?.skills_selection_mode);
  });

  const agentSelectedSkills = computed<string[]>(() => {
    if (agentSkillsSelectionMode.value !== 'selected') return [];
    return currentAgentConfig.value?.selected_skills || [];
  });

  const isSkillAllowedByAgent = (skillName: string) => {
    if (!settingsStore.isAgentStreamMode || !editorResources.skillsAvailable) return false;
    const mode = agentSkillsSelectionMode.value;
    if (mode === 'none') return false;
    if (mode === 'selected') return agentSelectedSkills.value.includes(skillName);
    return true;
  };

  watch([selectedAgentId, agentMCPSelectionMode, agentSkillsSelectionMode], ([newAgentId], [oldAgentId]) => {
    if (props.embeddedMode || settingsStore._isApplyingSessionState) return;
    if (newAgentId === oldAgentId || oldAgentId === undefined) return;

    const mcpMode = agentMCPSelectionMode.value;
    if (mcpMode === 'none') {
      settingsStore.settings.selectedMCPServices = [];
    } else if (mcpMode === 'selected') {
      const allowed = new Set(agentMCPServiceIds.value);
      settingsStore.settings.selectedMCPServices = (settingsStore.settings.selectedMCPServices || [])
        .filter(id => allowed.has(id));
    }

    const skillsMode = agentSkillsSelectionMode.value;
    if (skillsMode === 'none') {
      settingsStore.settings.selectedSkills = [];
    } else if (skillsMode === 'selected') {
      const allowed = new Set(agentSelectedSkills.value);
      settingsStore.settings.selectedSkills = (settingsStore.settings.selectedSkills || [])
        .filter(name => allowed.has(name));
    }
  });

  const kbToScopeCaps = (kb: any): Partial<ScopeCapabilities> => {
    if (kb?.capabilities) {
      return {
        vector: !!kb.capabilities.vector,
        keyword: !!kb.capabilities.keyword,
        wiki: !!kb.capabilities.wiki,
        graph: !!kb.capabilities.graph,
        faq: !!kb.capabilities.faq,
      };
    }
    const s = kb?.indexing_strategy;
    return {
      vector: s ? !!s.vector_enabled : false,
      keyword: s ? !!s.keyword_enabled : false,
      wiki: s ? !!s.wiki_enabled : false,
      graph: s ? !!s.graph_enabled : false,
      faq: kb?.type === 'faq',
    };
  };

  const agentMode = computed(() => {
    if (!hasAgentConfig.value) return '';
    return currentAgentConfig.value?.agent_mode || '';
  });

  const isKbCompatibleWithAgent = (kb: any): boolean => {
    if (!hasAgentConfig.value) return true;
    if (agentKBSelectionMode.value !== 'all') return true;
    return kbSatisfiesAgentRequirements(kbToScopeCaps(kb), agentMode.value, agentAllowedTools.value);
  };

  const isImageUploadEnabledByAgent = computed(() => {
    if (!hasAgentConfig.value) return false;
    return currentAgentConfig.value?.image_upload_enabled === true;
  });

  const isWebSearchReadinessKnown = computed(
    () => !settingsStore.selectedAgentSourceTenantId || selectedSharedAgent.value !== undefined,
  );

  const isWebSearchConfigured = computed(() => {
    if (hasAgentConfig.value) {
      return isAgentWebSearchReady(
        currentAgentConfig.value,
        webSearchProviders.value,
        selectedSharedAgent.value?.web_search_ready,
      );
    }
    return isTenantWebSearchReady(webSearchProviders.value);
  });

  const showWebSearchButton = computed(() => {
    if (hasAgentConfig.value && settingsStore.selectedAgentSourceTenantId && !isWebSearchReadinessKnown.value) {
      return false;
    }
    if (!hasAgentConfig.value) {
      return isTenantWebSearchReady(webSearchProviders.value);
    }
    return isAgentWebSearchReady(
      currentAgentConfig.value,
      webSearchProviders.value,
      selectedSharedAgent.value?.web_search_ready,
    );
  });
  const showImageUploadButton = computed(() => isImageUploadEnabledByAgent.value);

  const isModelLockedByAgent = computed(() => false);
  const isAgentEnabled = computed(() => settingsStore.isAgentEnabled);

  const browserSourceUnavailableHint = computed(() => {
    if (!browserConnection.enabled) return 'localBrowser.unavailable';
    if (browserConnection.device) return 'localBrowser.reconnectHint';
    return 'localBrowser.settingsHint';
  });

  const openBrowserConnectionSettings = () => {
    void router.push(toolboxLocation('browserconnection'));
  };

  const toggleBrowserSource = (closeOtherPopups: () => void) => {
    if (!props.webSandboxAllowed || props.embeddedMode) return;
    closeOtherPopups();
    if (browserConnection.knownOffline) {
      openBrowserConnectionSettings();
      return;
    }
    settingsStore.toggleLocalBrowser(!settingsStore.isLocalBrowserEnabled);
  };

  const loadWebSearchConfig = async (force = false) => {
    try {
      await chatResources.ensureWebSearchProviders(force);
      if (isWebSearchReadinessKnown.value && !isWebSearchConfigured.value && settingsStore.isWebSearchEnabled) {
        settingsStore.toggleWebSearch(false);
      }
    } catch (error) {
      console.error('Failed to load web search config:', error);
      chatResources.invalidate('webSearchProviders');
      if (!settingsStore.selectedAgentSourceTenantId && settingsStore.isWebSearchEnabled) {
        settingsStore.toggleWebSearch(false);
      }
    }
  };

  const syncSelectedAgentModeFromConfig = () => {
    if (props.embeddedMode) return;
    const agent = selectedAgent.value;
    if (!agent || agent.id !== selectedAgentId.value) return;
    const shouldEnable = customAgentStreamMode(selectedAgentId.value, agent.config);
    if (shouldEnable === null || shouldEnable === settingsStore.isAgentEnabled) return;
    settingsStore.toggleAgent(shouldEnable);
  };

  const loadAgents = async (force = false) => {
    try {
      await chatResources.ensureAgents(force);
      ensureSelectedAgentNotDisabled();
      syncSelectedAgentModeFromConfig();
    } catch (error) {
      console.error('Failed to load agents:', error);
    }
  };

  watch(
    () => [selectedAgentId.value, currentAgentConfig.value?.agent_mode, settingsStore.isAgentEnabled] as const,
    () => syncSelectedAgentModeFromConfig(),
  );

  // 默认选中的 builtin（builtin-quick-answer）也可能被当前空间管理员停用。
  const ensureSelectedAgentNotDisabled = () => {
    if (settingsStore.selectedAgentSourceTenantId) return;
    const currentId = settingsStore.selectedAgentId || BUILTIN_QUICK_ANSWER_ID;
    if (!disabledOwnAgentIds.value.includes(currentId)) return;

    const isEnabled = (id: string) =>
      agents.value.some(a => a.id === id) && !disabledOwnAgentIds.value.includes(id);

    let fallback: CustomAgent | undefined;
    if (isEnabled(BUILTIN_SMART_REASONING_ID)) {
      fallback = agents.value.find(a => a.id === BUILTIN_SMART_REASONING_ID);
    } else if (isEnabled(BUILTIN_QUICK_ANSWER_ID)) {
      fallback = agents.value.find(a => a.id === BUILTIN_QUICK_ANSWER_ID);
    } else {
      fallback = agents.value.find(a => !disabledOwnAgentIds.value.includes(a.id));
    }
    if (!fallback) return;

    settingsStore.selectAgent(fallback.id, null, fallback.config);
  };

  const enabledAgents = computed(() =>
    agents.value.filter(a => !disabledOwnAgentIds.value.includes(a.id)),
  );

  const updateAgentModeDropdownPosition = () => {
    const anchor = agentModeButtonRef.value;
    if (!anchor) {
      agentModeDropdownStyle.value = {
        position: 'fixed',
        top: '50%',
        left: '50%',
        transform: 'translate(-50%, -50%)',
      };
      return;
    }

    const zoom = getRootZoom();
    const rect = rectToCssPx(anchor.getBoundingClientRect(), zoom);
    const dropdownWidth = 200;
    const offsetY = 8;
    const { width: vw, height: vh } = cssViewportSize(zoom);

    let left = Math.floor(rect.left);
    const minLeft = 16;
    const maxLeft = Math.max(16, vw - dropdownWidth - 16);
    left = Math.max(minLeft, Math.min(maxLeft, left));

    const preferredDropdownHeight = 140;
    const minDropdownHeight = 100;
    const topMargin = 20;
    const spaceBelow = vh - rect.bottom;
    const spaceAbove = rect.top;

    let actualHeight: number;
    if (spaceBelow >= minDropdownHeight + offsetY) {
      actualHeight = Math.min(preferredDropdownHeight, spaceBelow - offsetY - 16);
      const top = Math.floor(rect.bottom + offsetY);
      agentModeDropdownStyle.value = {
        position: 'fixed !important',
        width: `${dropdownWidth}px`,
        left: `${left}px`,
        top: `${top}px`,
        maxHeight: `${actualHeight}px`,
        transform: 'none !important',
        margin: '0 !important',
        padding: '0 !important',
      };
    } else {
      const availableHeight = spaceAbove - offsetY - topMargin;
      actualHeight = availableHeight >= preferredDropdownHeight
        ? preferredDropdownHeight
        : Math.max(minDropdownHeight, availableHeight);
      const bottom = vh - rect.top + offsetY;
      agentModeDropdownStyle.value = {
        position: 'fixed !important',
        width: `${dropdownWidth}px`,
        left: `${left}px`,
        bottom: `${bottom}px`,
        maxHeight: `${actualHeight}px`,
        transform: 'none !important',
        margin: '0 !important',
        padding: '0 !important',
      };
    }
  };

  const toggleAgentModeSelector = (closeOtherPopups: () => void) => {
    closeOtherPopups();
    showAgentModeSelector.value = !showAgentModeSelector.value;
    if (showAgentModeSelector.value) {
      if (!chatResources.isLoaded('agents')) {
        void loadAgents(true);
      }
      nextTick(() => {
        updateAgentModeDropdownPosition();
        requestAnimationFrame(() => {
          updateAgentModeDropdownPosition();
          setTimeout(() => {
            updateAgentModeDropdownPosition();
          }, 50);
        });
      });
    }
  };

  const closeAgentModeSelector = () => {
    showAgentModeSelector.value = false;
  };

  const formatAgentNotReadyReasons = (
    reasonKeys: AgentNotReadyReasonKey[],
    isBuiltin: boolean,
  ): string[] => {
    return reasonKeys.map((key) => {
      if (key === 'summary_model') {
        return isBuiltin
          ? t('input.agentMissingSummaryModel')
          : t('input.customAgentMissingSummaryModel');
      }
      if (key === 'rerank_model') {
        return isBuiltin
          ? t('input.agentMissingRerankModel')
          : t('input.customAgentMissingRerankModel');
      }
      return t('input.agentMissingAllowedTools');
    });
  };

  const collectAgentNotReadyReasons = (
    agent: CustomAgent,
    isAgentMode: boolean,
    sourceTenantId?: string,
  ): { keys: AgentNotReadyReasonKey[]; labels: string[] } => {
    const isSharedAgent = !!sourceTenantId;
    const keys = getAgentNotReadyReasonKeys(agent.config, allModels.value, {
      isAgentMode,
      isSharedAgent,
    });
    return {
      keys,
      labels: formatAgentNotReadyReasons(keys, agent.is_builtin),
    };
  };

  const goToAgentEditor = (
    agent: CustomAgent,
    section = 'model',
    highlight?: AgentNotReadyReasonKey,
    sourceTenantId?: string,
  ) => {
    router.push({
      path: '/platform/agents',
      query: {
        edit: agent.id,
        section,
        ...(highlight ? { highlight } : {}),
        ...(sourceTenantId ? { sourceTenantId } : {}),
      },
    });
  };

  const showAgentNotReadyMessage = (
    agent: CustomAgent,
    reasons: string[],
    reasonKeys?: AgentNotReadyReasonKey[],
    sourceTenantId?: string,
  ) => {
    const reasonsText = formatLocalizedList(reasons, locale.value);
    const isRemoteShared = !canLocallyConfigureAgent(sourceTenantId);

    const messageContent = h('div', { style: 'display: flex; flex-direction: column; gap: 8px; max-width: 320px;' }, [
      h(
        'span',
        { style: 'color: var(--td-text-color-primary); line-height: 1.5;' },
        isRemoteShared
          ? t('input.sharedAgentNotReadyDetail', { agentName: agent.name, reasons: reasonsText })
          : t('input.agentNotReadyDetail', { agentName: agent.name, reasons: reasonsText }),
      ),
      ...(isRemoteShared ? [] : [
        h('a', {
          href: '#',
          onClick: (e: Event) => {
            e.preventDefault();
            const section = resolveAgentNotReadySection(reasonKeys || ['summary_model']);
            const highlight = resolveAgentNotReadyHighlight(reasonKeys || ['summary_model']);
            goToAgentEditor(agent, section, highlight, sourceTenantId);
          },
          style: 'color: var(--td-brand-color); text-decoration: none; font-weight: 500; cursor: pointer; align-self: flex-start;',
          onMouseenter: (e: Event) => {
            (e.target as HTMLElement).style.textDecoration = 'underline';
          },
          onMouseleave: (e: Event) => {
            (e.target as HTMLElement).style.textDecoration = 'none';
          },
        }, t('input.goToAgentEditor')),
      ]),
    ]);

    MessagePlugin.warning({
      content: () => messageContent,
      duration: 5000,
    });
  };

  const handleAgentNotReady = (
    agent: CustomAgent,
    labels: string[],
    keys: AgentNotReadyReasonKey[],
    sourceTenantId?: string,
  ) => {
    showAgentNotReadyMessage(agent, labels, keys, sourceTenantId);
  };

  const handleSelectAgent = async (
    agent: CustomAgent,
    sourceTenantId: string | undefined,
    modelHooks: {
      loadChatModels: () => Promise<void>;
      selectedModelId: Ref<string>;
      readLastChatModelID: () => string;
      ensureModelSelection: () => void;
    },
  ) => {
    if (!chatResources.isLoaded('models')) {
      await modelHooks.loadChatModels();
    }

    const isAgentType = agent.config?.agent_mode === 'smart-reasoning';
    const actualAgent = agent.is_builtin && !sourceTenantId
      ? (agents.value.find(a => a.id === agent.id) || agent)
      : agent;

    const { keys: notReadyKeys, labels: notReadyReasons } = collectAgentNotReadyReasons(
      actualAgent,
      isAgentType,
      sourceTenantId,
    );

    if (notReadyReasons.length > 0) {
      showAgentModeSelector.value = false;
      showAgentNotReadyMessage(actualAgent, notReadyReasons, notReadyKeys, sourceTenantId);
      return;
    }

    settingsStore.selectAgent(agent.id, sourceTenantId, actualAgent.config);

    const agentModel = agent.config?.model_id;
    if (agentModel && agentModel.trim() !== '') {
      modelHooks.selectedModelId.value = agentModel;
    } else {
      const lastPick = modelHooks.readLastChatModelID();
      if (lastPick) {
        modelHooks.selectedModelId.value = lastPick;
      }
    }
    modelHooks.ensureModelSelection();

    showAgentModeSelector.value = false;

    const isModeBuiltin =
      agent.id === BUILTIN_QUICK_ANSWER_ID || agent.id === BUILTIN_SMART_REASONING_ID;
    const message = isModeBuiltin
      ? (isAgentType ? t('input.messages.agentSwitchedOn') : t('input.messages.agentSwitchedOff'))
      : t('input.messages.agentSelected', { name: agent.name });
    MessagePlugin.success(message);
  };

  const handleGoToWebSearchSettings = () => {
    uiStore.openSettings('websearch');
    if (route.path !== '/platform/settings') {
      router.push('/platform/settings');
    }
  };

  const handleGoToAgentSettings = (section?: string) => {
    const agent = selectedAgent.value;
    if (!agent) {
      router.push('/platform/agents');
      return;
    }
    const q: Record<string, string> = { edit: agent.id };
    if (section) q.section = section;
    router.push({ path: '/platform/agents', query: q });
  };

  const handleGoToWebSearchConfig = () => {
    if (hasAgentConfig.value && selectedAgent.value) {
      handleGoToAgentSettings('websearch');
      return;
    }
    handleGoToWebSearchSettings();
  };

  const toggleWebSearch = (closeOtherPopups: () => void) => {
    closeOtherPopups();

    if (isWebSearchDisabledByAgent.value) {
      MessagePlugin.warning(t('input.webSearchDisabledByAgent'));
      return;
    }

    if (!isWebSearchConfigured.value) {
      const messageContent = h('div', { style: 'display: flex; flex-direction: column; gap: 6px; max-width: 280px;' }, [
        h('span', { style: 'color: var(--td-text-color-primary); line-height: 1.5;' }, t('input.messages.webSearchNotConfigured')),
        h('a', {
          href: '#',
          onClick: (e: Event) => {
            e.preventDefault();
            handleGoToWebSearchConfig();
          },
          style: 'color: var(--td-brand-color); text-decoration: none; font-weight: 500; cursor: pointer; align-self: flex-start;',
          onMouseenter: (e: Event) => {
            (e.target as HTMLElement).style.textDecoration = 'underline';
          },
          onMouseleave: (e: Event) => {
            (e.target as HTMLElement).style.textDecoration = 'none';
          },
        }, t('input.goToAgentSettings')),
      ]);
      MessagePlugin.warning({
        content: () => messageContent,
        duration: 5000,
      });
      return;
    }

    const currentValue = settingsStore.isWebSearchEnabled;
    const newValue = !currentValue;
    settingsStore.toggleWebSearch(newValue);
    MessagePlugin.success(newValue ? t('input.messages.webSearchEnabled') : t('input.messages.webSearchDisabled'));
  };

  return {
    showAgentModeSelector,
    agentModeButtonRef,
    agentModeDropdownStyle,
    selectedAgentId,
    selectedAgent,
    selectedSharedAgent,
    isCustomAgent,
    hasAgentConfig,
    currentAgentConfig,
    agentKnowledgeBases,
    agentKBSelectionMode,
    sharedAgentKbList,
    isWebSearchDisabledByAgent,
    isKnowledgeBaseLockedByAgent,
    isKnowledgeBaseDisabledByAgent,
    agentModelId,
    agentSupportedFileTypes,
    agentAllowedTools,
    agentMode,
    agentMCPSelectionMode,
    agentSkillsSelectionMode,
    isMCPAllowedByAgent,
    isSkillAllowedByAgent,
    isKbCompatibleWithAgent,
    isImageUploadEnabledByAgent,
    isWebSearchConfigured,
    isWebSearchReadinessKnown,
    showWebSearchButton,
    showImageUploadButton,
    isModelLockedByAgent,
    isAgentEnabled,
    browserSourceUnavailableHint,
    openBrowserConnectionSettings,
    toggleBrowserSource,
    loadWebSearchConfig,
    loadAgents,
    enabledAgents,
    updateAgentModeDropdownPosition,
    toggleAgentModeSelector,
    closeAgentModeSelector,
    collectAgentNotReadyReasons,
    showAgentNotReadyMessage,
    handleAgentNotReady,
    handleSelectAgent,
    handleGoToAgentSettings,
    toggleWebSearch,
  };
}
