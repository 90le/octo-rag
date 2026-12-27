import { computed, nextTick, ref, watch, type ComputedRef, type Ref } from 'vue';
import type { Router } from 'vue-router';
import type { CustomAgentConfig } from '@/api/agent';
import type { ModelConfig } from '@/api/model';
import type { useChatResourcesStore } from '@/stores/chatResources';
import type { useSettingsStore } from '@/stores/settings';
import { loadPreference, safeRemoveItem, savePreference, userKey } from '../../composables/preferenceStorage';
import { effectiveContextWindow, formatContextWindow, isDefaultContextWindow } from '../../utils/contextWindow';
import { selectInitialModelId } from '../../utils/modelDefaults';
import { clampLevel, levelFromLegacy, supportedLevels, type ReasoningLevel } from '../../utils/reasoningEffort';
import { cssViewportSize, getRootZoom, rectToCssPx } from '../../utils/zoom';

export interface UseInputModelStateParams {
  props: { embeddedMode: boolean; modelId: string; defaultModelId: string };
  router: Router;
  settingsStore: ReturnType<typeof useSettingsStore>;
  chatResources: ReturnType<typeof useChatResourcesStore>;
  availableModels: Ref<ModelConfig[]>;
  selectedAgentId: ComputedRef<string>;
  selectedSharedAgent: ComputedRef<any>;
  agentModelId: ComputedRef<string | null>;
  currentAgentConfig: ComputedRef<Partial<CustomAgentConfig>>;
  isModelLockedByAgent: ComputedRef<boolean>;
  showMention: Ref<boolean>;
  showAgentModeSelector: Ref<boolean>;
  t: (key: string, params?: Record<string, unknown>) => string;
  MessagePlugin: { warning: (msg: string) => void };
}

export function useInputModelState({
  props,
  router,
  settingsStore,
  chatResources,
  availableModels,
  selectedAgentId,
  selectedSharedAgent,
  agentModelId,
  currentAgentConfig,
  isModelLockedByAgent,
  showMention,
  showAgentModeSelector,
  t,
  MessagePlugin,
}: UseInputModelStateParams) {
  const selectedModelId = computed({
    get: () => settingsStore.conversationModels.selectedChatModelId || '',
    set: (val: string) => settingsStore.updateConversationModels({ selectedChatModelId: val }),
  });
  const showModelSelector = ref(false);
  const modelButtonRef = ref<HTMLElement>();
  const modelDropdownStyle = ref<Record<string, string>>({});

  const LAST_CHAT_MODEL_LEGACY_KEY = 'weknora_last_chat_model_id';
  const readLastChatModelID = (): string => loadPreference('last_chat_model') || '';
  const writeLastChatModelID = (id: string) => {
    if (id) {
      savePreference('last_chat_model', id);
    } else {
      safeRemoveItem(userKey('last_chat_model'));
    }
    safeRemoveItem(LAST_CHAT_MODEL_LEGACY_KEY);
  };

  const initChatModelSelection = () => {
    const lastPick = readLastChatModelID();
    const currentSelectedModel = settingsStore.conversationModels.selectedChatModelId;
    const initialSelection = lastPick || currentSelectedModel || '';
    settingsStore.updateConversationModels({
      summaryModelId: initialSelection,
      selectedChatModelId: initialSelection,
      rerankModelId: '',
    });
    ensureModelSelection();
  };

  const loadChatModels = async (force = false) => {
    try {
      await chatResources.ensureChatModels(force);
      ensureModelSelection();
    } catch (error) {
      console.error('Failed to load chat models:', error);
      chatResources.invalidate('models');
    }
  };

  const ensureModelSelection = () => {
    if (props.embeddedMode || !chatResources.isLoaded('models')) return;
    const shared = !!settingsStore.selectedAgentSourceTenantId;
    if (shared && !selectedSharedAgent.value) return;
    const isAvailable = (id: string | null | undefined) =>
      !!id && ((shared && id === agentModelId.value) || availableModels.value.some(model => model.id === id));
    const lastPick = readLastChatModelID();
    if (lastPick && !isAvailable(lastPick)) writeLastChatModelID('');
    if (isAvailable(selectedModelId.value)) return;
    const replacement = [lastPick, agentModelId.value].find(isAvailable)
      || selectInitialModelId(availableModels.value, 'KnowledgeQA') || '';
    if (replacement !== selectedModelId.value) {
      settingsStore.updateConversationModels({ selectedChatModelId: replacement, summaryModelId: replacement });
    }
  };

  watch(availableModels, ensureModelSelection);

  watch(
    [selectedAgentId, () => settingsStore.selectedAgentSourceTenantId, agentModelId],
    ([, sourceTenantId, newModelId]) => {
      if (props.embeddedMode) return;
      if (!newModelId) {
        ensureModelSelection();
        return;
      }

      const lastPick = readLastChatModelID();
      const isSharedAgent = !!sourceTenantId;
      const agentModelInList = availableModels.value.some(m => m.id === newModelId);

      if (
        lastPick &&
        selectedModelId.value === lastPick &&
        lastPick !== newModelId &&
        (!chatResources.isLoaded('models') || availableModels.value.some(model => model.id === lastPick)) &&
        (!isSharedAgent || agentModelInList)
      ) {
        return;
      }

      if (newModelId !== selectedModelId.value) {
        selectedModelId.value = newModelId;
      }
      ensureModelSelection();
    },
    { immediate: true },
  );

  const handleGoToConversationModels = () => {
    showModelSelector.value = false;
    router.push('/platform/settings');
    setTimeout(() => {
      const event = new CustomEvent('settings-nav', {
        detail: { section: 'models', subsection: 'chat' },
      });
      window.dispatchEvent(event);
    }, 100);
  };

  const EMBEDDED_AUTO_MODEL = '__auto__';

  const handleModelChange = (value: string | number | Array<string | number> | undefined) => {
    const normalized = Array.isArray(value) ? value[0] : value;
    const val = normalized !== undefined && normalized !== null ? String(normalized) : '';

    if (!val) {
      selectedModelId.value = '';
      return;
    }
    if (val === '__add_model__') {
      handleGoToConversationModels();
      return;
    }
    if (props.embeddedMode) {
      return val === EMBEDDED_AUTO_MODEL ? '' : val;
    }

    writeLastChatModelID(val);
    selectedModelId.value = val;
    showModelSelector.value = false;

    settingsStore.updateConversationModels({
      summaryModelId: val,
      selectedChatModelId: val,
      rerankModelId: '',
    });
    return undefined;
  };

  const selectedModel = computed(() => {
    return availableModels.value.find(model => model.id === selectedModelId.value);
  });

  const embeddedPickedModel = computed(() => props.modelId
    ? availableModels.value.find(model => model.id === props.modelId) : undefined);
  const embeddedDefaultModel = computed(() =>
    availableModels.value.find(model => model.id === props.defaultModelId) || availableModels.value[0]);
  const followsDefaultModel = computed(() => props.embeddedMode && !embeddedPickedModel.value);
  const composerModel = computed(() => {
    if (!props.embeddedMode) return selectedModel.value;
    return embeddedPickedModel.value || embeddedDefaultModel.value;
  });
  const composerModelId = computed(() => {
    if (!props.embeddedMode) return selectedModelId.value;
    return composerModel.value?.id || '';
  });

  const reasoningLevels = computed(() => supportedLevels(selectedModel.value?.capabilities));
  const agentReasoningLevel = computed(() => clampLevel(
    levelFromLegacy(currentAgentConfig.value?.thinking, currentAgentConfig.value?.reasoning_effort),
    reasoningLevels.value,
  ));
  const displayedReasoningLevel = computed(() => settingsStore.reasoningEffortOverride || agentReasoningLevel.value);
  const showReasoningSelector = ref(false);
  const selectReasoningLevel = (level: ReasoningLevel) => {
    settingsStore.reasoningEffortOverride = level === agentReasoningLevel.value ? '' : level;
    showReasoningSelector.value = false;
  };
  watch([selectedModel, reasoningLevels, () => settingsStore.reasoningEffortOverride, () => settingsStore._isApplyingSessionState], () => {
    if (!settingsStore._isApplyingSessionState && selectedModel.value && settingsStore.reasoningEffortOverride
      && !reasoningLevels.value.includes(settingsStore.reasoningEffortOverride)) {
      settingsStore.reasoningEffortOverride = '';
    }
  }, { immediate: true, flush: 'sync' });

  // 模型展示名：本空间列表中有则用名称；若为共享智能体且其 model_id 不在本空间列表中则显示“共享智能体配置的模型”
  const modelDisplayName = (model: ModelConfig) => {
    const displayName = model.display_name?.trim();
    return displayName || model.name;
  };

  const selectedModelDisplayName = computed(() => {
    if (composerModel.value) return modelDisplayName(composerModel.value);
    if (!selectedModelId.value || props.embeddedMode) return t('input.notConfigured');
    const isSharedAgent = !!settingsStore.selectedAgentSourceTenantId;
    const modelFromAgent = agentModelId.value && agentModelId.value === selectedModelId.value;
    if (isSharedAgent && modelFromAgent) return t('input.sharedAgentModelLabel');
    return t('input.notConfigured');
  });

  const modelTriggerTooltip = computed(() => {
    if (isModelLockedByAgent.value) return t('input.modelLockedByAgent');
    if (followsDefaultModel.value) return t('input.modelAutoHint');
    return '';
  });

  const contextWindowTitle = (tokens?: number) => {
    if (isDefaultContextWindow(tokens)) {
      return t('model.editor.contextWindowDefaultHint', { value: formatContextWindow(tokens) });
    }
    return t('model.editor.contextWindowTokens', { count: effectiveContextWindow(tokens) });
  };

  const selectedModelContextLabel = computed(() => {
    if (!composerModel.value) return '';
    return formatContextWindow(composerModel.value.parameters?.context_window);
  });

  const selectedModelContextIsDefault = computed(() => {
    return isDefaultContextWindow(composerModel.value?.parameters?.context_window);
  });

  const selectedModelContextTitle = computed(() => {
    if (!composerModel.value) return '';
    return contextWindowTitle(composerModel.value.parameters?.context_window);
  });

  const updateModelDropdownPosition = () => {
    const anchor = modelButtonRef.value;
    if (!anchor) {
      modelDropdownStyle.value = {
        position: 'fixed',
        top: '50%',
        left: '50%',
        transform: 'translate(-50%, -50%)',
      };
      return;
    }

    const zoom = getRootZoom();
    const rect = rectToCssPx(anchor.getBoundingClientRect(), zoom);
    const dropdownWidth = 320;
    const offsetY = 8;
    const { width: vw, height: vh } = cssViewportSize(zoom);

    let left = Math.floor(rect.left);
    const minLeft = 16;
    const maxLeft = Math.max(16, vw - dropdownWidth - 16);
    left = Math.max(minLeft, Math.min(maxLeft, left));

    const preferredDropdownHeight = 280;
    const minDropdownHeight = 200;
    const topMargin = 20;
    const spaceBelow = vh - rect.bottom;
    const spaceAbove = rect.top;

    let actualHeight: number;
    let shouldOpenBelow: boolean;

    if (spaceBelow >= minDropdownHeight + offsetY) {
      actualHeight = Math.min(preferredDropdownHeight, spaceBelow - offsetY - 16);
      shouldOpenBelow = true;
    } else {
      const availableHeight = spaceAbove - offsetY - topMargin;
      actualHeight = availableHeight >= preferredDropdownHeight
        ? preferredDropdownHeight
        : Math.max(minDropdownHeight, availableHeight);
      shouldOpenBelow = false;
    }

    if (shouldOpenBelow) {
      const top = Math.floor(rect.bottom + offsetY);
      modelDropdownStyle.value = {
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
      const bottom = vh - rect.top + offsetY;
      modelDropdownStyle.value = {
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

  const toggleModelSelector = () => {
    showReasoningSelector.value = false;
    if (isModelLockedByAgent.value) {
      MessagePlugin.warning(t('input.modelLockedByAgent'));
      return;
    }
    showMention.value = false;
    showAgentModeSelector.value = false;

    showModelSelector.value = !showModelSelector.value;
    if (showModelSelector.value) {
      if (!availableModels.value.length) {
        loadChatModels();
      }
      nextTick(() => {
        updateModelDropdownPosition();
        requestAnimationFrame(() => {
          updateModelDropdownPosition();
          setTimeout(() => {
            updateModelDropdownPosition();
            document.querySelector('.model-selector-content .model-option.selected')
              ?.scrollIntoView({ block: 'nearest' });
          }, 50);
        });
      });
    }
  };

  const closeModelSelector = () => {
    showModelSelector.value = false;
  };

  const handleReasoningVisibleChange = (visible: boolean) => {
    if (!visible) return;
    closeModelSelector();
    showMention.value = false;
    showAgentModeSelector.value = false;
  };

  return {
    selectedModelId,
    showModelSelector,
    modelButtonRef,
    modelDropdownStyle,
    EMBEDDED_AUTO_MODEL,
    readLastChatModelID,
    writeLastChatModelID,
    initChatModelSelection,
    loadChatModels,
    ensureModelSelection,
    handleModelChange,
    selectedModel,
    embeddedDefaultModel,
    followsDefaultModel,
    composerModel,
    composerModelId,
    reasoningLevels,
    displayedReasoningLevel,
    showReasoningSelector,
    selectReasoningLevel,
    selectedModelDisplayName,
    modelTriggerTooltip,
    selectedModelContextLabel,
    selectedModelContextIsDefault,
    selectedModelContextTitle,
    updateModelDropdownPosition,
    toggleModelSelector,
    closeModelSelector,
    handleReasoningVisibleChange,
  };
}
