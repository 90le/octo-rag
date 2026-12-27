<script setup lang="ts">
import { ref, onMounted, onBeforeUnmount, onUnmounted, computed, watch, nextTick, type PropType } from "vue";
import { storeToRefs } from 'pinia';
import { useRoute, useRouter, onBeforeRouteUpdate } from 'vue-router';
import { MessagePlugin } from "tdesign-vue-next";
import type { SendMessageOptions } from '@/utils/questionOrigin';
import { useSettingsStore } from '@/stores/settings';
import { useBrowserConnectionStore } from '@/stores/browserConnection';
import { useUIStore } from '@/stores/ui';
import BrowserIcon from '@/components/icons/BrowserIcon.vue';
import { useMenuStore } from '@/stores/menu';
import { stopSession } from '@/api/chat';
import type { SteerQueueItem } from '@/api/chat/steer';
import { chatSubmitShortcut } from '@/utils/chatSubmitShortcut';
import { useOrganizationStore } from '@/stores/organization';
import KnowledgeBaseSelector from './KnowledgeBaseSelector.vue';
import MentionSelector from './MentionSelector.vue';
import { useAuthStore } from '@/stores/auth';
import AgentSelector from './AgentSelector.vue';
import HostApprovalModeSelect from './HostApprovalModeSelect.vue';
import AgentTeamSettings from './collaboration/AgentTeamSettings.vue';
import { useChatTeam } from '@/composables/useChatTeam';
import { getCaretCoordinates } from '@/utils/caret';
import { getRootZoom, rectToCssPx, cssViewportSize } from '@/utils/zoom';
import { type CustomAgent, BUILTIN_QUICK_ANSWER_ID } from '@/api/agent';
import { useChatResourcesStore } from '@/stores/chatResources';
import { useEditorResourcesStore } from '@/stores/editorResources';
import { useDeploymentCapabilitiesStore } from '@/stores/deploymentCapabilities';
import { hostSkillsOnly, mentionSkillTargetId } from '@/utils/skillTarget';
import { useI18n } from 'vue-i18n';
import AttachmentUpload from './AttachmentUpload.vue';
import { type MentionRequestItem } from '@/types/mention';
import { levelLabelKey } from '@/utils/reasoningEffort';
import InputSteerQueue from './inputField/InputSteerQueue.vue';
import InputSelectedChips from './inputField/InputSelectedChips.vue';
import InputModelDropdown from './inputField/InputModelDropdown.vue';
import { CHAT_FILE_DROP_EVENT, useInputAttachments } from './inputField/useInputAttachments';
import { useInputVoice } from './inputField/useInputVoice';
import { useInputAgentState } from './inputField/useInputAgentState';
import { useInputModelState } from './inputField/useInputModelState';
import { useInputMentions } from './inputField/useInputMentions';

const route = useRoute();
const router = useRouter();
const settingsStore = useSettingsStore();
const mentionAuth = useAuthStore();
const browserConnection = useBrowserConnectionStore();
const uiStore = useUIStore();
const orgStore = useOrganizationStore();
const menuStore = useMenuStore();
const chatResources = useChatResourcesStore();
const editorResources = useEditorResourcesStore();
const deploymentCapabilities = useDeploymentCapabilitiesStore();
const {
  agents,
  disabledOwnAgentIds,
  allModels,
  chatModels: availableModels,
  webSearchProviders,
} = storeToRefs(chatResources);
const { t, locale } = useI18n();

const props = defineProps({
  teamDisabled: { type: Boolean, default: false },
  compact: { type: Boolean, default: false },
  autoFocus: { type: Boolean, default: false },
  isReplying: { type: Boolean, required: false },
  composerLocked: { type: Boolean, default: false },
  sessionId: { type: String, required: false },
  webSandboxAllowed: { type: Boolean, default: true },
  assistantMessageId: { type: String, required: false },
  embeddedMode: { type: Boolean, default: false },
  modelId: { type: String, default: '' },
  defaultModelId: { type: String, default: '' },
  queuedSteers: { type: Array as PropType<SteerQueueItem[]>, default: () => [] },
  canSteer: { type: Boolean, default: false },
});

const emit = defineEmits<{
  (e: 'send-msg', query: string, modelId: string, mentionedItems: MentionRequestItem[], imageFiles: File[], attachmentFiles: any[], options: SendMessageOptions): void;
  (e: 'update:modelId', modelId: string): void;
  (e: 'stop-generation'): void;
  (e: 'stop-confirmed'): void;
  (e: 'stop-failed'): void;
  (e: 'steer-msg', query: string, mentionedItems: MentionRequestItem[], delivery: 'inject' | 'after'): void;
  (e: 'promote-steer', steerId: string): void;
  (e: 'remove-steer', steerId: string): void;
  (e: 'retry-steer', steerId: string): void;
}>();

const query = ref("");
const textareaRef = ref<any>(null);
const isComposing = ref(false);

const getTextareaEl = () => {
  if (!textareaRef.value) return null;
  if (textareaRef.value instanceof HTMLTextAreaElement) return textareaRef.value;
  const el = textareaRef.value.$el || textareaRef.value;
  if (!el) return null;
  if (el.tagName === 'TEXTAREA') return el as HTMLTextAreaElement;
  return el.querySelector('textarea');
};

const focusInput = async () => {
  await nextTick();
  const textarea = getTextareaEl();
  if (textarea?.isConnected) textarea.focus({ preventScroll: true });
};

const {
  showAgentModeSelector, agentModeButtonRef, selectedAgentId, selectedAgent,
  selectedSharedAgent, isCustomAgent, hasAgentConfig, currentAgentConfig, agentKnowledgeBases,
  agentKBSelectionMode, sharedAgentKbList, isKnowledgeBaseLockedByAgent,
  isKnowledgeBaseDisabledByAgent, agentModelId, agentSupportedFileTypes, agentAllowedTools,
  agentMode, agentMCPSelectionMode, agentSkillsSelectionMode, isMCPAllowedByAgent, isSkillAllowedByAgent,
  isKbCompatibleWithAgent, isImageUploadEnabledByAgent, isWebSearchConfigured,
  isWebSearchReadinessKnown, showWebSearchButton, showImageUploadButton, isModelLockedByAgent,
  isAgentEnabled, browserSourceUnavailableHint, openBrowserConnectionSettings,
  toggleBrowserSource: toggleBrowserSourceCore, loadWebSearchConfig, loadAgents, enabledAgents,
  updateAgentModeDropdownPosition, toggleAgentModeSelector: toggleAgentModeSelectorCore,
  closeAgentModeSelector, collectAgentNotReadyReasons, showAgentNotReadyMessage,
  handleAgentNotReady, handleSelectAgent: handleSelectAgentCore, handleGoToAgentSettings,
  toggleWebSearch: toggleWebSearchCore,
} = useInputAgentState({
  props, route, router, settingsStore, orgStore, uiStore, browserConnection,
  chatResources, editorResources, agents, disabledOwnAgentIds, allModels, webSearchProviders,
  locale, t, MessagePlugin,
});

const {
  uploadedImages, imageInputRef, attachmentUploadRef, uploadedAttachments,
  handleChatFileDrop, handleImageSelect, removeImage, triggerImageUpload, clearPendingUploads,
  onPaste, onDrop, onDragOver,
} = useInputAttachments({ isImageUploadEnabledByAgent, t, MessagePlugin });

const {
  showVoiceButton, voiceHotkeyText, voiceState, voiceElapsedText,
  onVoiceKeydown, onVoiceKeyup, onVoiceWindowBlur, onVoiceVisibilityChange,
  onVoiceButtonPointerDown, onVoiceButtonPointerUp,
} = useInputVoice({
  props, query, isComposing, hasAgentConfig, currentAgentConfig, selectedAgentId,
  settingsStore, mentionAuth, locale, t, getTextareaEl, MessagePlugin,
});

const isWebSearchEnabled = computed(() => settingsStore.isWebSearchEnabled);
const hostApprovalModeVisible = computed(() =>
  props.webSandboxAllowed && !props.embeddedMode && !!props.sessionId && deploymentCapabilities.isSupported('settings.sandbox.host'),
);
// A transcript belongs to the composer context in which it was recorded.

const skillTarget = computed(() => mentionSkillTargetId(
  hostSkillsOnly(
    deploymentCapabilities.isSupported('settings.sandbox.remote'),
    deploymentCapabilities.isSupported('settings.sandbox.host'),
  ),
  currentAgentConfig.value?.sandbox_config_id,
));

const {
  available: teamAvailable, choice: teamChoice, target: teamTarget, scope: teamScope,
  editMembers: editTeamMembers, policy: teamPolicy, resources: teamResources,
  loadResources: loadTeamResources, take: takeTeam,
} = useChatTeam(props, selectedAgent, skillTarget, kb => {
  if (agentKBSelectionMode.value === 'selected') return agentKnowledgeBases.value.includes(kb.id);
  return agentKBSelectionMode.value === 'all' && isKbCompatibleWithAgent(kb);
}, isSkillAllowedByAgent);

// Pre-declare mention/model mutual refs cleanly
const showMentionRef = ref(false);
const showModelSelectorRef = ref(false);

const modelState = useInputModelState({
  props, router, settingsStore, chatResources, availableModels, selectedAgentId,
  selectedSharedAgent, agentModelId, currentAgentConfig, isModelLockedByAgent,
  showMention: showMentionRef, showAgentModeSelector, t, MessagePlugin,
});

const {
  selectedModelId, showModelSelector, modelButtonRef, modelDropdownStyle, EMBEDDED_AUTO_MODEL,
  readLastChatModelID, initChatModelSelection, loadChatModels, ensureModelSelection,
  handleModelChange: handleModelChangeCore, embeddedDefaultModel, followsDefaultModel,
  composerModel, composerModelId, reasoningLevels, displayedReasoningLevel,
  showReasoningSelector, selectReasoningLevel, selectedModelDisplayName, modelTriggerTooltip,
  selectedModelContextLabel, selectedModelContextIsDefault, selectedModelContextTitle,
  updateModelDropdownPosition, toggleModelSelector, closeModelSelector, handleReasoningVisibleChange,
} = modelState;

watch(showModelSelector, (v) => { showModelSelectorRef.value = v; }, { flush: 'sync' });

const handleModelChange = (value: string) => {
  const embeddedNext = handleModelChangeCore(value);
  if (props.embeddedMode && embeddedNext !== undefined) {
    emit('update:modelId', embeddedNext);
    showModelSelector.value = false;
  }
};

const mentionState = useInputMentions({
  props, query, settingsStore, mentionAuth, orgStore, chatResources, editorResources,
  deploymentCapabilities, selectedAgentId, hasAgentConfig, currentAgentConfig,
  agentKnowledgeBases, agentKBSelectionMode, sharedAgentKbList, agentMode, agentAllowedTools,
  agentSupportedFileTypes, agentMCPSelectionMode, agentSkillsSelectionMode,
  isKnowledgeBaseLockedByAgent, isKnowledgeBaseDisabledByAgent, isMCPAllowedByAgent,
  isSkillAllowedByAgent, isKbCompatibleWithAgent, skillTarget, showAgentModeSelector,
  showModelSelector, getTextareaEl, focusInput, t, MessagePlugin,
});

const {
  showKbSelector, atButtonRef, showMention, mentionQuery, mentionItems, fileIdToKbId,
  mentionActiveIndex, mentionStyle, mentionSelectorRef, mentionStartPos,
  isMentionTriggeredByButton, mentionHasMore, mentionGroupCounts, mentionBrowserKbs,
  mentionLoading, isMentionDisabled, mentionEmptyHint, selectedKbIds, selectedFileIds,
  selectedTags, allSelectedItems, removeSelectedItem, loadKnowledgeBases, loadMCPServices,
  mentionBrowserContext, loadMentionItems, loadMoreMentionItems, onMentionSearchInput,
  closeMentionFromPopup, triggerMention, onMentionSelect, closeMentionSelector,
  clearMentionSearchTimer,
} = mentionState;

watch(showMention, (v) => { showMentionRef.value = v; }, { flush: 'sync' });

watch([selectedAgentId, () => settingsStore.selectedAgentSourceTenantId], () => {
  if (!settingsStore._isApplyingSessionState && !props.embeddedMode) {
    if (showMention.value) loadMentionItems(mentionQuery.value, true);
    if (!isImageUploadEnabledByAgent.value && uploadedImages.value.length > 0) {
      uploadedImages.value.forEach(img => URL.revokeObjectURL(img.preview));
      uploadedImages.value = [];
    }
  }
});

const closeOtherPopups = () => {
  showMention.value = false;
  showModelSelector.value = false;
  showAgentModeSelector.value = false;
};
const toggleBrowserSource = () => toggleBrowserSourceCore(closeOtherPopups);
const toggleWebSearch = () => toggleWebSearchCore(closeOtherPopups);
const toggleAgentModeSelector = () => toggleAgentModeSelectorCore(() => {
  showMention.value = false;
  showModelSelector.value = false;
});
const handleSelectAgent = (agent: CustomAgent, sourceTenantId?: string) =>
  handleSelectAgentCore(agent, sourceTenantId, {
    loadChatModels,
    selectedModelId,
    readLastChatModelID,
    ensureModelSelection,
  });

const onInput = (val: string | InputEvent) => {
  if (isComposing.value) return;
  const inputVal = typeof val === 'string' ? val : query.value;
  const textarea = getTextareaEl();
  if (!textarea) return;
  const cursor = textarea.selectionStart;
  const textBeforeCursor = inputVal.slice(0, cursor);

  if (showMention.value) {
    if (!isMentionTriggeredByButton.value) {
      if (!inputVal || inputVal.length <= mentionStartPos.value || inputVal.charAt(mentionStartPos.value) !== '@') {
        showMention.value = false;
        return;
      }
    }
    if (cursor < mentionStartPos.value) {
      showMention.value = false;
      return;
    }
    const start = isMentionTriggeredByButton.value ? mentionStartPos.value : mentionStartPos.value + 1;
    const q = inputVal.slice(start, cursor);
    if (q.includes(' ')) {
      showMention.value = false;
      return;
    }
    if (q !== mentionQuery.value) onMentionSearchInput(q);
  } else if (textBeforeCursor.endsWith('@')) {
    if (isMentionDisabled.value) return;
    isMentionTriggeredByButton.value = false;
    mentionStartPos.value = cursor - 1;
    showMention.value = true;
    mentionQuery.value = "";

    const coords = getCaretCoordinates(textarea, cursor);
    const zoom = getRootZoom();
    const rect = rectToCssPx(textarea.getBoundingClientRect(), zoom);
    const { width: vw, height: vh } = cssViewportSize(zoom);
    const scrollTop = textarea.scrollTop;
    const menuHeight = 380;

    let left = rect.left + coords.left;
    if (left + 300 > vw) left = vw - 300 - 10;

    const cursorAbsoluteTop = rect.top + coords.top - scrollTop;
    const lineHeight = coords.height;
    const spaceBelow = vh - (cursorAbsoluteTop + lineHeight);

    if (spaceBelow < menuHeight && cursorAbsoluteTop > menuHeight) {
      mentionStyle.value = { left: `${left}px`, bottom: `${vh - cursorAbsoluteTop}px`, top: 'auto' };
    } else {
      mentionStyle.value = { left: `${left}px`, top: `${cursorAbsoluteTop + lineHeight}px`, bottom: 'auto' };
    }

    clearMentionSearchTimer();
    loadMentionItems("");
  }
};

const onCompositionStart = () => { isComposing.value = true; };
const onCompositionEnd = () => {
  isComposing.value = false;
  nextTick(() => onInput(query.value));
};

const clearvalue = () => {
  if (!getTextareaEl()) return;
  query.value = "";
};

const createSession = async (
  val: string,
  delivery: 'inject' | 'after' = 'after',
  options: SendMessageOptions = {},
) => {
  if (props.composerLocked) return;
  if (!val.trim()) {
    MessagePlugin.info(t('input.messages.enterContent'));
    return;
  }
  if (props.isReplying) {
    if (!props.canSteer) {
      MessagePlugin.info(t('input.messages.replying'));
      return;
    }
    if (uploadedAttachments.value.some(item => item.status === 'uploading')) {
      MessagePlugin.warning(t('input.messages.steerAttachmentPending'));
      return;
    }
    if (uploadedAttachments.value.length || uploadedImages.value.length) {
      MessagePlugin.warning(t('input.messages.steerHasAttachments'));
      return;
    }
    const steerMentions: MentionRequestItem[] = (props.embeddedMode ? [] : allSelectedItems.value).map(item => ({
      id: item.id,
      name: item.name,
      type: item.type,
      kb_type: item.type === 'kb' ? (item.kbType || 'document') : undefined,
      kb_id: item.kbId,
      kb_name: item.kbName,
      service_id: item.serviceId,
      skill_name: item.skillName,
    }));
    emit('steer-msg', val.trim(), steerMentions, delivery);
    clearvalue();
    void focusInput();
    return;
  }
  const pendingAttachment = uploadedAttachments.value.find(item => item.status === 'uploading');
  if (pendingAttachment) {
    MessagePlugin.warning(t('chat.attachmentStillProcessing', { name: pendingAttachment.name }));
    return;
  }
  const failedAttachment = uploadedAttachments.value.find(item => item.status === 'failed');
  if (failedAttachment) {
    MessagePlugin.error(failedAttachment.error || t('chat.attachmentParseFailed'));
    return;
  }

  if (props.embeddedMode) {
    emit('send-msg', val, composerModelId.value, [], [], [], options);
    clearvalue();
    void focusInput();
    return;
  }

  const MAX_TOTAL_ATTACHMENTS = 5;
  const combinedAttachmentCount =
    uploadedImages.value.length +
    uploadedAttachments.value.filter(item => item.status !== 'failed').length;
  if (combinedAttachmentCount > MAX_TOTAL_ATTACHMENTS) {
    MessagePlugin.warning(t('chat.attachmentTotalTooMany', { max: MAX_TOTAL_ATTACHMENTS }));
    return;
  }

  const teamSnapshot = teamChoice.value;
  if (!chatResources.isLoaded('models')) await loadChatModels();

  const agentToCheck = selectedAgent.value;
  let actualAgent = agentToCheck;
  if (agentToCheck.is_builtin && !settingsStore.selectedAgentSourceTenantId) {
    let builtin = agents.value.find(a => a.id === selectedAgentId.value);
    if (!builtin) {
      await loadAgents();
      builtin = agents.value.find(a => a.id === selectedAgentId.value);
    }
    actualAgent = builtin || agentToCheck;
  }
  const isAgentMode = actualAgent.config?.agent_mode === 'smart-reasoning';
  const { keys: notReadyKeys, labels: notReadyReasons } = collectAgentNotReadyReasons(
    actualAgent,
    isAgentMode,
    settingsStore.selectedAgentSourceTenantId ?? undefined,
  );
  if (notReadyReasons.length > 0) {
    showAgentNotReadyMessage(
      actualAgent,
      notReadyReasons,
      notReadyKeys,
      settingsStore.selectedAgentSourceTenantId ?? undefined,
    );
    return;
  }
  const mentionedItems: MentionRequestItem[] = allSelectedItems.value.map(item => ({
    id: item.id,
    name: item.name,
    type: item.type,
    kb_type: item.type === 'kb' ? (item.kbType || 'document') : undefined,
    kb_id: item.kbId,
    kb_name: item.kbName,
    service_id: item.serviceId,
    skill_name: item.skillName,
  }));
  const imageFiles = uploadedImages.value.map(img => img.file);
  const attachmentFiles = uploadedAttachments.value;

  ensureModelSelection();
  if (teamSnapshot) {
    const team = takeTeam(teamSnapshot);
    if (!team) {
      MessagePlugin.warning(t('agentTeam.changed'));
      return;
    }
    options = { ...options, team };
  }
  emit('send-msg', val, selectedModelId.value, mentionedItems, imageFiles, attachmentFiles, options);

  uploadedImages.value.forEach(img => URL.revokeObjectURL(img.preview));
  uploadedImages.value = [];
  attachmentUploadRef.value?.clear();
  uploadedAttachments.value = [];
  clearvalue();
  void focusInput();
};

const steerShortcutLabel = /Mac|iPhone|iPad/.test(navigator.platform) ? '⌘ Enter' : 'Alt+Enter';
const firstQueuedSteer = computed(() => props.queuedSteers.find(item =>
  item.delivery === 'after' && !item.pending && !item.promoting && !item.failed));
const injectCurrentInput = () => {
  if (props.composerLocked) return;
  if (!props.isReplying || !props.canSteer) return;
  if (query.value.trim()) void createSession(query.value, 'inject');
  else if (firstQueuedSteer.value) emit('promote-steer', firstQueuedSteer.value.steer_id);
};

const onKeydown = (val: string, event: { e: KeyboardEvent }) => {
  if (isComposing.value || event.e.isComposing || event.e.keyCode === 229) return;
  if (showMention.value) {
    if (event.e.keyCode === 38) { event.e.preventDefault(); mentionSelectorRef.value?.moveActive(-1); return; }
    if (event.e.keyCode === 40) { event.e.preventDefault(); mentionSelectorRef.value?.moveActive(1); return; }
    if (event.e.keyCode === 13) { event.e.preventDefault(); mentionSelectorRef.value?.confirmActive(); return; }
    if (event.e.keyCode === 9 && !event.e.shiftKey) {
      if (mentionSelectorRef.value?.enterActiveGroup()) event.e.preventDefault();
      return;
    }
    if (event.e.keyCode === 27) {
      if (mentionSelectorRef.value?.leaveGroup()) return;
      showMention.value = false;
      return;
    }
  }

  if (event.e.keyCode === 8) {
    const textarea = getTextareaEl();
    if (textarea && textarea.selectionStart === 0 && textarea.selectionEnd === 0 && query.value === '') {
      const items = allSelectedItems.value;
      if (items.length > 0) {
        event.e.preventDefault();
        removeSelectedItem(items[items.length - 1]);
        return;
      }
    }
  }

  const delivery = chatSubmitShortcut(event.e, props.isReplying && props.canSteer);
  if (delivery) {
    event.e.preventDefault();
    if (props.composerLocked) return;
    if (delivery === 'inject' && props.isReplying && props.canSteer) injectCurrentInput();
    else void createSession(val, delivery);
  }
};

const handleStop = async () => {
  if (!props.sessionId) {
    MessagePlugin.warning(t('input.messages.sessionMissing'));
    return;
  }
  if (!props.assistantMessageId) {
    console.error('[Stop] Assistant message ID is empty');
    MessagePlugin.warning(t('input.messages.messageMissing'));
    return;
  }
  const { sessionId, assistantMessageId } = props;
  const current = () => props.sessionId === sessionId && props.assistantMessageId === assistantMessageId;
  emit('stop-generation');
  try {
    await stopSession(sessionId, assistantMessageId);
    if (!current()) return;
    emit('stop-confirmed');
    MessagePlugin.success(t('input.messages.stopSuccess'));
  } catch (error) {
    if (!current()) return;
    console.error('Failed to stop session:', error);
    emit('stop-failed');
    MessagePlugin.error(t('input.messages.stopFailed'));
  }
};

let resizeHandler: (() => void) | null = null;
let scrollHandler: (() => void) | null = null;

onMounted(() => {
  if (props.autoFocus) void focusInput();
  // 嵌入时 agent/KB 由宿主注入，只需模型列表供宿主选择
  if (props.embeddedMode) {
    void loadChatModels();
    return;
  }

  window.addEventListener('keydown', onVoiceKeydown, true);
  window.addEventListener('keyup', onVoiceKeyup, true);
  window.addEventListener('blur', onVoiceWindowBlur);
  document.addEventListener('visibilitychange', onVoiceVisibilityChange);

  watch(() => props.webSandboxAllowed, (allowed, _previous, onCleanup) => {
    if (!allowed) return;
    browserConnection.watchStatus();
    onCleanup(() => browserConnection.unwatchStatus());
  }, { immediate: true });

  initChatModelSelection();
  void Promise.all([
    loadKnowledgeBases(),
    loadWebSearchConfig(),
    loadChatModels(),
    loadAgents(),
    loadMCPServices(),
  ]);
  window.addEventListener(CHAT_FILE_DROP_EVENT, handleChatFileDrop as EventListener);

  const persisted = settingsStore.settings.selectedFileKbMap;
  const ids = settingsStore.settings.selectedFiles || [];
  if (persisted && typeof persisted === 'object' && ids.length > 0) {
    const next: Record<string, string> = {};
    ids.forEach((id: string) => {
      if (persisted[id]) next[id] = persisted[id];
    });
    fileIdToKbId.value = next;
  }

  const kbId = (route.params as any)?.kbId as string;
  if (kbId && !selectedKbIds.value.includes(kbId)) {
    settingsStore.addKnowledgeBase(kbId);
  }

  watch(() => menuStore.prefillQuery, (prefill) => {
    if (!prefill || route.path !== '/platform/creatChat') return;
    query.value = menuStore.consumePrefillQuery();
    requestAnimationFrame(() => { void focusInput(); });
  }, { immediate: true });

  document.addEventListener('click', closeAgentModeSelector);
  document.addEventListener('click', closeModelSelector);
  document.addEventListener('click', closeMentionSelector);

  resizeHandler = () => {
    if (showModelSelector.value) updateModelDropdownPosition();
    if (showAgentModeSelector.value) updateAgentModeDropdownPosition();
  };
  scrollHandler = () => {
    if (showModelSelector.value) updateModelDropdownPosition();
    if (showAgentModeSelector.value) updateAgentModeDropdownPosition();
  };

  window.addEventListener('resize', resizeHandler, { passive: true });
  window.addEventListener('scroll', scrollHandler, { passive: true, capture: true });
});

onBeforeUnmount(() => {
  const textarea = getTextareaEl();
  if (textarea?.isConnected && document.activeElement === textarea) textarea.blur();
});

onUnmounted(() => {
  window.removeEventListener('keydown', onVoiceKeydown, true);
  window.removeEventListener('keyup', onVoiceKeyup, true);
  window.removeEventListener('blur', onVoiceWindowBlur);
  document.removeEventListener('visibilitychange', onVoiceVisibilityChange);
  window.removeEventListener(CHAT_FILE_DROP_EVENT, handleChatFileDrop as EventListener);
  document.removeEventListener('click', closeAgentModeSelector);
  document.removeEventListener('click', closeModelSelector);
  document.removeEventListener('click', closeMentionSelector);
  clearMentionSearchTimer();
  if (resizeHandler) window.removeEventListener('resize', resizeHandler);
  if (scrollHandler) window.removeEventListener('scroll', scrollHandler, { capture: true });
});

watch(() => route.params.kbId, (newKbId) => {
  if (props.embeddedMode) return;
  if (newKbId && typeof newKbId === 'string' && !selectedKbIds.value.includes(newKbId)) {
    settingsStore.addKnowledgeBase(newKbId);
  }
});

watch(() => uiStore.showSettingsModal, (visible, prevVisible) => {
  if (prevVisible && !visible && !props.embeddedMode && props.webSandboxAllowed) {
    void browserConnection.refresh();
  }
});

watch([selectedKbIds, selectedFileIds], ([kbIds, fileIds]) => {
  if (!kbIds.length && !fileIds.length) closeModelSelector();
}, { deep: true });

onBeforeRouteUpdate((_to, _from, next) => {
  if (!props.embeddedMode) {
    clearvalue();
    clearPendingUploads();
  }
  next();
});

defineExpose({
  focusInput,
  getComposerModelId: () => composerModelId.value,
  triggerSend(text: string, options: SendMessageOptions = {}) {
    if (!text.trim()) return;
    query.value = text;
    nextTick(() => createSession(text, 'after', options));
  },
  prefill(text: string) {
    query.value = text;
  },
});
</script>

<template>
  <div class="answers-input" :class="{ 'is-embedded': embeddedMode, 'is-compact': compact }" @drop="onDrop" @dragover="onDragOver">
    <input ref="imageInputRef" type="file" accept="image/jpeg,image/png,image/gif,image/webp" multiple
      style="display:none" @change="handleImageSelect" />
    <InputSteerQueue
      :queued-steers="queuedSteers"
      :first-queued-steer-id="firstQueuedSteer?.steer_id"
      :steer-shortcut-label="steerShortcutLabel"
      @promote-steer="emit('promote-steer', $event)"
      @remove-steer="emit('remove-steer', $event)"
      @retry-steer="emit('retry-steer', $event)"
    />
    <div class="rich-input-container" data-guide="chat-input">
      <div v-if="uploadedImages.length > 0" class="image-preview-bar">
        <div v-for="(img, idx) in uploadedImages" :key="idx" class="image-preview-item">
          <img :src="img.preview" class="image-preview-thumb" />
          <span class="image-preview-remove" @click="removeImage(idx)">×</span>
        </div>
      </div>

      <AttachmentUpload ref="attachmentUploadRef" :max-files="5"
        :session-id="sessionId" :agent-id="selectedAgentId"
        :agent-source-tenant-id="settingsStore.selectedAgentSourceTenantId ?? undefined"
        @update:files="uploadedAttachments = $event" />

      <InputSelectedChips :items="allSelectedItems" :embedded-mode="embeddedMode" @remove="removeSelectedItem">
        <template v-if="$slots.chips" #chips>
          <slot name="chips" />
        </template>
      </InputSelectedChips>

      <t-textarea ref="textareaRef" v-model="query" :placeholder="t('input.placeholder')" name="description" :autosize="true"
        @keydown="onKeydown" @input="onInput" @compositionstart="onCompositionStart" @compositionend="onCompositionEnd"
        @paste="onPaste" />

      <div class="control-bar" :class="{ 'is-embedded': embeddedMode }">
        <div class="control-left">
          <template v-if="!embeddedMode">
            <div ref="agentModeButtonRef" class="control-btn agent-mode-btn" :class="{
              'is-normal': !isCustomAgent && !isAgentEnabled,
              'is-agent': !isCustomAgent && isAgentEnabled,
              'is-custom': isCustomAgent
            }" @click.stop="toggleAgentModeSelector">
              <span class="agent-mode-text">
                {{ selectedAgent.name || (isAgentEnabled ? $t('input.agentMode') : $t('input.normalMode')) }}
              </span>
              <svg width="12" height="12" viewBox="0 0 12 12" fill="currentColor" class="dropdown-arrow"
                :class="{ 'rotate': showAgentModeSelector }">
                <path d="M2.5 4.5L6 8L9.5 4.5H2.5Z" />
              </svg>
            </div>

            <AgentSelector :visible="showAgentModeSelector" :anchorEl="agentModeButtonRef"
              :currentAgentId="selectedAgentId" :agents="enabledAgents" :all-models="allModels"
              @close="closeAgentModeSelector" @select="handleSelectAgent" @not-ready="handleAgentNotReady" />

            <AgentTeamSettings v-if="teamAvailable" :key="teamTarget" v-model="teamChoice" composer :lead-agent-id="selectedAgentId"
              :scope="teamScope" :policy="teamPolicy" :edit-members="editTeamMembers"
              :disabled="composerLocked || isReplying" :resources="teamResources" :load-resources="loadTeamResources" />

            <HostApprovalModeSelect v-if="hostApprovalModeVisible && sessionId" :key="sessionId" :session-id="sessionId" />

            <t-tooltip v-if="webSandboxAllowed && settingsStore.isAgentStreamMode" placement="top" theme="light"
              :popupProps="{ overlayClassName: 'input-field-tooltip' }">
              <template #content>
                <div v-if="!browserConnection.knownOffline" class="browser-source-tooltip">
                  <strong>{{ $t('localBrowser.local') }}</strong>
                  <span>{{ $t('localBrowser.sourceHint') }}</span>
                </div>
                <div v-else class="tooltip-with-link">
                  <span>{{ $t(browserSourceUnavailableHint) }}</span>
                  <a href="#" @click.prevent="openBrowserConnectionSettings">{{ $t('localBrowser.openSettings') }}</a>
                </div>
              </template>
              <button type="button" class="control-btn browser-source-btn"
                :class="{
                  active: settingsStore.isLocalBrowserEnabled && browserConnection.online,
                  disabled: browserConnection.knownOffline,
                }"
                :aria-pressed="settingsStore.isLocalBrowserEnabled && browserConnection.online"
                :aria-disabled="browserConnection.knownOffline"
                :aria-label="$t('localBrowser.local')"
                @click.stop="toggleBrowserSource">
                <BrowserIcon class="control-icon" />
              </button>
            </t-tooltip>

            <t-tooltip v-if="showWebSearchButton" placement="top" theme="light"
              :popupProps="{ overlayClassName: 'input-field-tooltip' }">
              <template #content>
                <span v-if="isWebSearchConfigured">{{ isWebSearchEnabled ? $t('input.webSearch.toggleOff') :
                  $t('input.webSearch.toggleOn') }}</span>
                <div v-else class="tooltip-with-link">
                  <span>{{ $t('input.webSearch.notConfigured') }}</span>
                  <a href="#" @click.prevent="handleGoToAgentSettings('websearch')">{{ $t('input.goToAgentSettings') }}</a>
                </div>
              </template>
              <div class="control-btn websearch-btn" :class="{
                'active': isWebSearchEnabled && isWebSearchConfigured,
                'disabled': !isWebSearchConfigured
              }" @click.stop="toggleWebSearch">
                <svg width="18" height="18" viewBox="0 0 18 18" fill="none" xmlns="http://www.w3.org/2000/svg"
                  class="control-icon websearch-icon" :class="{ 'active': isWebSearchEnabled && isWebSearchConfigured }">
                  <circle cx="9" cy="9" r="7" stroke="currentColor" stroke-width="1.2" fill="none" />
                  <path d="M 9 2 A 3.5 7 0 0 0 9 16" stroke="currentColor" stroke-width="1.2" fill="none" />
                  <path d="M 9 2 A 3.5 7 0 0 1 9 16" stroke="currentColor" stroke-width="1.2" fill="none" />
                  <line x1="2.94" y1="5.5" x2="15.06" y2="5.5" stroke="currentColor" stroke-width="1.2" stroke-linecap="round" />
                  <line x1="2.94" y1="12.5" x2="15.06" y2="12.5" stroke="currentColor" stroke-width="1.2" stroke-linecap="round" />
                </svg>
              </div>
            </t-tooltip>

            <t-tooltip v-if="showImageUploadButton" placement="top" theme="light"
              :popupProps="{ overlayClassName: 'input-field-tooltip' }">
              <template #content>
                <span>{{ $t('chat.imageUploadTooltip') }}</span>
              </template>
              <div class="control-btn image-upload-btn" :class="{ 'active': uploadedImages.length > 0 }" @click.stop="triggerImageUpload()">
                <svg width="18" height="18" viewBox="0 0 1024 1024" fill="currentColor" class="control-icon">
                  <path d="M896 128H128c-35.3 0-64 28.7-64 64v640c0 35.3 28.7 64 64 64h768c35.3 0 64-28.7 64-64V192c0-35.3-28.7-64-64-64zM128 832V192h768l0.1 640H128z" />
                  <path d="M352 448a96 96 0 1 0 0-192 96 96 0 0 0 0 192z" />
                  <path d="M128 768l224-288 160 160 192-256L896 640v128H128z" />
                </svg>
                <span v-if="uploadedImages.length > 0" class="image-count">{{ uploadedImages.length }}</span>
              </div>
            </t-tooltip>

            <t-tooltip placement="top" theme="light" :popupProps="{ overlayClassName: 'input-field-tooltip' }">
              <template #content>
                <span>{{ uploadedAttachments.length > 0 ? $t('chat.attachmentWithCount', { count: uploadedAttachments.length }) : $t('chat.attachmentUploadTooltip') }}</span>
              </template>
              <div class="control-btn attachment-upload-btn" :class="{ 'active': uploadedAttachments.length > 0 }"
                @click.stop="attachmentUploadRef?.triggerFileSelect()">
                <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8"
                  stroke-linecap="round" stroke-linejoin="round" class="control-icon">
                  <path d="M21.44 11.05l-9.19 9.19a6 6 0 0 1-8.49-8.49l9.19-9.19a4 4 0 0 1 5.66 5.66l-9.2 9.19a2 2 0 0 1-2.83-2.83l8.49-8.48" />
                </svg>
                <span v-if="uploadedAttachments.length > 0" class="attachment-count">{{ uploadedAttachments.length }}</span>
              </div>
            </t-tooltip>

            <t-tooltip v-if="showVoiceButton" placement="top" theme="light"
              :popupProps="{ overlayClassName: 'input-field-tooltip' }">
              <template #content>
                <span v-if="voiceState === 'preparing'">{{ $t('input.voicePreparing') }}</span>
                <span v-else-if="voiceState === 'recording'">{{ $t('input.voiceRecording') }}</span>
                <span v-else-if="voiceState === 'transcribing'">{{ $t('input.voiceTranscribing') }}</span>
                <span v-else>{{ $t('input.voiceTooltip', { shortcut: voiceHotkeyText }) }}</span>
              </template>
              <button type="button" class="control-btn voice-input-btn" :class="{
                'is-preparing': voiceState === 'preparing',
                'is-recording': voiceState === 'recording',
                'is-transcribing': voiceState === 'transcribing',
              }" :aria-label="$t('input.voiceTooltip', { shortcut: voiceHotkeyText })"
                :aria-pressed="voiceState === 'preparing' || voiceState === 'recording'" :disabled="voiceState === 'transcribing'"
                @click.stop @pointerdown="onVoiceButtonPointerDown" @pointerup="onVoiceButtonPointerUp"
                @pointercancel="onVoiceButtonPointerUp" @lostpointercapture="onVoiceButtonPointerUp">
                <t-loading v-if="voiceState === 'transcribing'" size="14px" />
                <svg v-else width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor"
                  stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" class="control-icon">
                  <rect x="9" y="3" width="6" height="11" rx="3" />
                  <path d="M5 11a7 7 0 0 0 14 0" />
                  <path d="M12 18v3" />
                </svg>
                <span v-if="voiceState === 'recording'" class="voice-elapsed">{{ voiceElapsedText }}</span>
              </button>
            </t-tooltip>

            <t-tooltip placement="top" theme="light" :popupProps="{ overlayClassName: 'input-field-tooltip' }">
              <template #content>
                <div v-if="isMentionDisabled && isKnowledgeBaseDisabledByAgent" class="tooltip-with-link">
                  <span>{{ $t('input.kbDisabledByAgent') }}</span>
                  <a href="#" @click.prevent="handleGoToAgentSettings('knowledge')">{{ $t('input.goToAgentSettings') }}</a>
                </div>
                <span v-else>{{ allSelectedItems.length > 0 ? $t('input.knowledgeBaseWithCount', { count: allSelectedItems.length }) : $t('input.knowledgeBase') }}</span>
              </template>
              <div ref="atButtonRef" class="control-btn kb-btn" data-guide="chat-kb-mention" :class="{
                'active': allSelectedItems.length > 0,
                'disabled': isMentionDisabled
              }" @click.stop @mousedown.prevent="triggerMention">
                <svg width="18" height="18" viewBox="0 0 20 20" fill="none" xmlns="http://www.w3.org/2000/svg"
                  class="control-icon at-icon">
                  <circle cx="10" cy="10" r="3.5" stroke="currentColor" stroke-width="1.8" />
                  <path d="M13.5 10V11.5C13.5 12.163 13.7634 12.7989 14.2322 13.2678C14.7011 13.7366 15.337 14 16 14C16.663 14 17.2989 13.7366 17.7678 13.2678C18.2366 12.7989 18.5 12.163 18.5 11.5V10C18.5 7.74566 17.6045 5.58365 16.0104 3.98959C14.4163 2.39553 12.2543 1.5 10 1.5C7.74566 1.5 5.58365 2.39553 3.98959 3.98959C2.39553 5.58365 1.5 7.74566 1.5 10C1.5 12.2543 2.39553 14.4163 3.98959 16.0104C5.58365 17.6045 7.74566 18.5 10 18.5H12"
                    stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" />
                </svg>
              </div>
            </t-tooltip>
            <slot name="background-work" />
          </template>
          <slot v-if="embeddedMode" name="background-work" />
          <slot name="controls" />

          <t-tooltip :content="modelTriggerTooltip" :disabled="!modelTriggerTooltip">
            <div class="model-display" :class="{ 'agent-controlled': isModelLockedByAgent }">
              <div ref="modelButtonRef" class="model-selector-trigger" @click.stop="toggleModelSelector">
                <span class="model-selector-name">{{ selectedModelDisplayName }}</span>
                <span v-if="followsDefaultModel && composerModel" class="model-selector-default">
                  {{ $t('input.modelAuto') }}
                </span>
                <span v-else-if="selectedModelContextLabel" class="model-selector-ctx"
                  :class="{ 'is-default': selectedModelContextIsDefault }" :title="selectedModelContextTitle">
                  {{ selectedModelContextLabel }}
                </span>
                <svg width="12" height="12" viewBox="0 0 12 12" fill="currentColor" class="model-dropdown-arrow"
                  :class="{ 'rotate': showModelSelector }">
                  <path d="M2.5 4.5L6 8L9.5 4.5H2.5Z" />
                </svg>
              </div>
            </div>
          </t-tooltip>
          <t-popup v-if="!embeddedMode && reasoningLevels.length > 0" v-model:visible="showReasoningSelector"
            trigger="click" placement="top-right" :disabled="composerLocked"
            :overlay-inner-style="{ padding: '4px', borderRadius: 'var(--app-radius-lg)' }"
            @visible-change="handleReasoningVisibleChange">
            <button type="button" class="model-selector-trigger reasoning-effort-trigger"
              :disabled="composerLocked" :class="{ disabled: composerLocked }"
              :aria-label="`${$t('modelSettings.debug.reasoningEffort')}: ${$t(levelLabelKey(displayedReasoningLevel))}`"
              :title="$t('modelSettings.debug.reasoningEffort')" aria-haspopup="menu" :aria-expanded="showReasoningSelector"
              @keydown.esc="showReasoningSelector = false">
              <span class="model-selector-name">{{ $t(levelLabelKey(displayedReasoningLevel)) }}</span>
              <svg width="12" height="12" viewBox="0 0 12 12" fill="currentColor" class="model-dropdown-arrow"
                :class="{ rotate: showReasoningSelector }">
                <path d="M2.5 4.5L6 8L9.5 4.5H2.5Z" />
              </svg>
            </button>
            <template #content>
              <div class="reasoning-effort-menu" role="menu" :aria-label="$t('modelSettings.debug.reasoningEffort')"
                @keydown.esc="showReasoningSelector = false">
                <div class="reasoning-effort-title" role="presentation">{{ $t('modelSettings.debug.reasoningEffort') }}</div>
                <button v-for="level in reasoningLevels" :key="level" type="button" role="menuitemradio"
                  class="reasoning-effort-option" :class="{ selected: level === displayedReasoningLevel }"
                  :aria-checked="level === displayedReasoningLevel" @click="selectReasoningLevel(level)">
                  <span>{{ $t(levelLabelKey(level)) }}</span>
                  <t-icon v-if="level === displayedReasoningLevel" name="check" size="14px" />
                </button>
              </div>
            </template>
          </t-popup>
        </div>

        <InputModelDropdown
          :visible="showModelSelector"
          :dropdown-style="modelDropdownStyle"
          :available-models="availableModels"
          :composer-model-id="composerModelId"
          :embedded-mode="embeddedMode"
          :embedded-default-model="embeddedDefaultModel"
          :follows-default-model="followsDefaultModel"
          :auto-model-token="EMBEDDED_AUTO_MODEL"
          @close="closeModelSelector"
          @select="handleModelChange"
        />

        <div class="control-right">
          <t-tooltip v-if="isReplying" :content="$t('input.stopGeneration')" placement="top">
            <button type="button" @click="handleStop" class="control-btn stop-btn" :aria-label="$t('input.stopGeneration')">
              <t-icon name="stop" />
            </button>
          </t-tooltip>
          <t-tooltip v-if="!isReplying || (canSteer && query.trim())" :content="`${isReplying && canSteer ? $t('input.steerAfter') : $t('input.send')} · Enter`">
            <button type="button" @click="createSession(query)" class="control-btn send-btn" data-guide="chat-send"
              :disabled="!query.trim() || composerLocked" :class="{ 'disabled': !query.trim() || composerLocked }"
              :aria-label="isReplying && canSteer ? $t('input.steerAfter') : $t('input.send')">
              <t-icon name="arrow-up" />
            </button>
          </t-tooltip>
        </div>
      </div>
    </div>

    <Teleport to="body">
      <MentionSelector ref="mentionSelectorRef" :visible="showMention" :style="mentionStyle" :items="mentionItems" :hasMore="mentionHasMore"
        :loading="mentionLoading" :emptyHint="mentionEmptyHint" :query="mentionQuery" :searchable="isMentionTriggeredByButton"
        :group-counts="mentionGroupCounts" v-model:activeIndex="mentionActiveIndex"
        :browser-knowledge-bases="mentionBrowserKbs" :browser-context="mentionBrowserContext"
        :browser-file-types="agentSupportedFileTypes" :browser-selected-ids="selectedFileIds"
        :browser-whole-kb-ids="settingsStore.getSelectedKnowledgeBases()" :browser-tag-kb-ids="selectedTags.map(tag => tag.kbId)"
        @update:query="onMentionSearchInput" @close="closeMentionFromPopup" @focus-input="getTextareaEl()?.focus()"
        @select="onMentionSelect" @loadMore="loadMoreMentionItems" />
    </Teleport>

    <Teleport to="body">
      <KnowledgeBaseSelector v-model:visible="showKbSelector" :anchorEl="atButtonRef" @close="showKbSelector = false" />
    </Teleport>
  </div>
</template>

<style scoped lang="less">
@import './inputField/input-field.less';
</style>
