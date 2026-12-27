<template>
  <SettingsModalShell :visible="visible"
    :title="editorMode === 'create' ? $t('agent.editor.createTitle') : $t('agent.editor.editTitle')"
    v-model="currentSection" :nav-groups="navGroups" :loading="editorInitializing" :z-index="1000"
    overlay-class="agent-editor-shell" nav-guide="agent-editor-sidebar" nav-item-guide-prefix="agent-editor-nav" @close="modalShell.requestClose">
    <div ref="contentWrapperRef" class="content-wrapper" @keydown.capture="onPromptKeydown"
      :data-assistant-ignore="!canAssistEditor || editorInitializing ? '' : undefined"
      :class="{ 'content-wrapper--prompts': currentSection === 'prompts' }">
      <t-alert v-if="externalChange" theme="warning" :close="false">
        {{ $t(externalChange === 'deleted' ? 'agent.editor.assistantDeleted' : 'agentEditor.changedElsewhere') }}
        <t-button v-if="externalChange === 'changed'" variant="text" theme="primary"
          :loading="reloading" :disabled="saving || editorInitializing" @click="reloadChangedAgent">
          {{ $t('agentEditor.reloadChanged') }}
        </t-button>
      </t-alert>
      <BasicSection />
      <PromptsSection />
      <CollaborationSection />
      <ModelSection />
      <MultimodalSection />
      <ConversationSection />
      <SuggestionsSection />
      <ToolsSection />
      <McpSection />
      <SkillsSandboxSection />
      <KnowledgeSection />
      <WebSearchSection />
      <RetrievalSection />

      <!-- 共享管理（仅编辑模式且非内置智能体） -->
      <div v-if="editorMode === 'edit' && editorAgent?.id && !editorAgent?.is_builtin"
        v-show="currentSection === 'share'" class="section">
        <SectionSaveNotice mode="instant" />
        <AgentShareSettings :agent-id="editorAgent.id" :agent="editorAgent" :read-only="props.readOnly" />
      </div>
    </div>

    <template #footer-note>
      <p v-if="isPostCreateSession" class="settings-footer-note">
        <t-icon name="check-circle-filled" class="settings-footer-note__icon" />
        <span>
          <strong>{{ $t('agent.editor.postCreateHint.title') }}</strong>
          {{ $t('agent.editor.postCreateHint.footer') }}
        </span>
      </p>
    </template>
    <template #footer>
      <t-button variant="outline" @click="modalShell.requestClose">
        {{ props.readOnly ? $t('common.close') : $t('common.cancel') }}
      </t-button>
      <t-button v-if="!props.readOnly" theme="primary" data-guide="agent-create-submit" :loading="saving"
        :disabled="editorInitializing || reloading || externalChange === 'deleted'" @click="handleSave">
        {{ saveButtonLabel }}
      </t-button>
    </template>
  </SettingsModalShell>

  <SkillSettings v-if="visible && showSkillAdd && canInstallSkills && !props.readOnly" embedded
    :agent-id="grantAgentId" :initial-sandbox-id="skillTargetId" @sync="syncEditorSkillSelection" @close="closeSkillAction" />
  <SkillGrantDialog v-if="visible && grantItem && grantAgentId && !props.readOnly"
    :item="grantItem" mode="agents" :agent-id="grantAgentId" @sync="syncSkillSelection" @close="closeSkillAction" />
  <SkillGrantCopyDialog v-if="showGrantCopy && grantAgentId && !props.readOnly"
    :agent-id="grantAgentId" @close="showGrantCopy = false" @changed="syncInstalledSkills(true, true)" />
  <SkillCollectionDialog v-if="showSkillCollections && grantAgentId && !props.readOnly"
    :agent-id="grantAgentId" @close="showSkillCollections = false" @sync="syncEditorSkillSelection" />

  <SettingDrawer
    v-if="visible && canInstallSkills"
    v-model:visible="showSkillProgress"
    :title="skillProgressTitle"
    :description="skillProgressDesc"
    :icon="SKILL_ICON"
    width="680px"
    :min-width="560"
    :max-width="920"
    storage-key="setting-drawer:width:skill-catalog-manage"
    :hide-footer="true"
  >
    <SandboxSkillsPanel
      v-if="visible && canInstallSkills && showSkillProgress && skillProgressRecord && skillProgressId"
      :record="skillProgressRecord"
      mode="list"
      hide-add
      :focus-skill-id="skillProgressId"
      @updated="onSkillProgressUpdated"
      @skills-changed="onSkillProgressUpdated"
    />
  </SettingDrawer>

  <AgentCreateContextualGuide :when="visible && editorMode === 'create'" :is-agent-mode="isAgentMode" />
</template>

<script setup lang="ts">
import { provideAgentEditorContext, type AgentEditorDraft, type CatalogSkillRow } from '@/views/agent/editor/agentEditorContext';
import {
  buildAvailableFileTypes,
  createDefaultFormData,
  knowledgeBaseTools,
  resolveEditorSection,
  wikiReadTools,
} from '@/views/agent/editor/agentEditorDefaults';
import {
  buildCreateAgentDraft,
  hydrateEditAgentDraft,
  loadAgentEditorDependencies,
  runFieldHighlight,
} from '@/views/agent/editor/useAgentEditorForm';
import { useAgentCapabilitiesAndIntegrations } from '@/views/agent/editor/useAgentCapabilitiesAndIntegrations';
import { useAgentPrompts } from '@/views/agent/editor/useAgentPrompts';
import { useAgentSkillBindings } from '@/views/agent/editor/useAgentSkillBindings';
import { useAgentToolsAndKb } from '@/views/agent/editor/useAgentToolsAndKb';
import SectionSaveNotice from './editor/SectionSaveNotice.vue';
import BasicSection from './editor/sections/BasicSection.vue';
import PromptsSection from './editor/sections/PromptsSection.vue';
import CollaborationSection from './editor/sections/CollaborationSection.vue';
import ModelSection from './editor/sections/ModelSection.vue';
import MultimodalSection from './editor/sections/MultimodalSection.vue';
import ConversationSection from './editor/sections/ConversationSection.vue';
import SuggestionsSection from './editor/sections/SuggestionsSection.vue';
import ToolsSection from './editor/sections/ToolsSection.vue';
import McpSection from './editor/sections/McpSection.vue';
import SkillsSandboxSection from './editor/sections/SkillsSandboxSection.vue';
import KnowledgeSection from './editor/sections/KnowledgeSection.vue';
import WebSearchSection from './editor/sections/WebSearchSection.vue';
import RetrievalSection from './editor/sections/RetrievalSection.vue';
import { useAssistantDataChange } from '@/utils/assistantDataChange';
import { ref, computed, watch, nextTick, onMounted, onBeforeUnmount } from 'vue';
import { useRouter } from 'vue-router';
import AgentCreateContextualGuide from '@/components/AgentCreateContextualGuide.vue';
import { changedCollaboration, newAgentRoles } from '@/views/agent/agentRoles';
import { teamError } from '@/utils/agentTeam';
import { AGENT_EDITOR_FOCUS_SECTION_EVENT, markContextualGuideDone } from '@/config/contextualGuides';
import { useI18n } from 'vue-i18n';
import { serializeAgentPrompts } from '@/utils/agentPromptTemplates';
import { copyWithToast } from '@/utils/clipboard';
import { DialogPlugin, MessagePlugin } from 'tdesign-vue-next';
import { useModalShell } from '@/composables/useModalShell';
import { useAssistantPageContext } from '@/composables/useAssistantPageContext';
import SettingsModalShell from '@/components/SettingsModalShell.vue';
import {
  createAgent,
  getAgentById,
  updateAgent,
  listIMChannels,
  type CustomAgent,
  type AgentType,
} from '@/api/agent';
import { getCollaborationPolicy, previewCollaborationPolicy, type CollaborationPolicyView } from '@/api/chat/collaboration';
import { type AgentNotReadyReasonKey, agentRequiresRerankModel } from '@/utils/agent-readiness';
import { normalizeLegacyToolNames } from '@/utils/legacy-tool-names';
import { changeSkillGrants, installSkillCatalog, listAgentSkillGrants } from '@/api/skill';
import { skillActivationError, skillGrantSnapshot } from '@/utils/skillGrants';
import SkillGrantDialog from '@/views/settings/SkillGrantDialog.vue';
import SkillGrantCopyDialog from '@/views/settings/SkillGrantCopyDialog.vue';
import SkillCollectionDialog from '@/views/settings/SkillCollectionDialog.vue';
import SkillSettings from '@/views/settings/SkillSettings.vue';
import { isNamedSandboxBackend } from '@/api/system';
import { useUIStore } from '@/stores/ui';
import { useAuthStore } from '@/stores/auth';
import { useOrganizationStore } from '@/stores/organization';
import { useChatResourcesStore } from '@/stores/chatResources';
import { useDeploymentCapabilitiesStore } from '@/stores/deploymentCapabilities';
import { useEditorResourcesStore } from '@/stores/editorResources';
import SandboxSkillsPanel from '@/components/SandboxSkillsPanel.vue';
import SettingDrawer from '@/components/settings/SettingDrawer.vue';
import AgentShareSettings from '@/components/AgentShareSettings.vue';
import { SKILL_ICON } from '@/types/mention';
import { listEmbedChannels } from '@/api/embed';

const uiStore = useUIStore();
const authStore = useAuthStore();
const deploymentCapabilities = useDeploymentCapabilitiesStore();
const router = useRouter();
const orgStore = useOrganizationStore();
const chatResources = useChatResourcesStore();
const editorResources = useEditorResourcesStore();

const { t, locale: i18nLocale } = useI18n();

const props = defineProps<{
  visible: boolean;
  mode: 'create' | 'edit';
  agent?: CustomAgent | null;
  initialSection?: string;
  initialHighlightField?: string;
  readOnly?: boolean;
}>();

const emit = defineEmits<{
  (e: 'update:visible', visible: boolean): void;
  (e: 'success', agent?: CustomAgent): void;
}>();

const savedAgent = ref<CustomAgent | null>(null);
const editorMode = computed(() => (savedAgent.value ? 'edit' : props.mode));
const reloadedAgent = ref<CustomAgent | null>(null);
const editorAgent = computed(() => reloadedAgent.value ?? savedAgent.value ?? props.agent ?? null);
const externalChange = ref<'changed' | 'deleted' | ''>('');
const reloading = ref(false);
let changeVersion = 0;
const externalRevision = ref(0);
const expertOwner = computed(() => {
  const agent = editorAgent.value;
  if (!props.visible || props.readOnly || editorMode.value !== 'edit' || editorInitializing.value ||
    !agent?.id || !authStore.hasRole('admin') || !deploymentCapabilities.isSupported('integrations.im')) return null;
  return agent.tenant_id === authStore.effectiveTenantId || (!agent.tenant_id && agent.is_builtin) ? agent : null;
});
const isPostCreateSession = computed(() => !!savedAgent.value);

useAssistantDataChange((changes) => {
  const agentId = editorAgent.value?.id;
  if (!props.visible || !agentId) return;
  const relevant = changes.filter(change => change.ids.agentIds.includes(agentId)
    && change.operation !== 'agent.copy');
  if (!relevant.length) return;
  const deleted = relevant.some(change => change.operation === 'agent.delete');
  ++changeVersion;
  externalChange.value = deleted ? 'deleted' : 'changed';
  MessagePlugin.warning(t(deleted ? 'agent.editor.assistantDeleted' : 'agent.editor.assistantChanged'));
}, { areas: ['agent'] });

const saveButtonLabel = computed(() =>
  editorMode.value === 'create'
    ? t('agent.editor.buttons.create')
    : t('agent.editor.buttons.saveAndClose')
);

const copyAgentId = async () => {
  await copyWithToast(editorAgent.value?.id, 'common.copied');
};

const currentSection = ref(resolveEditorSection(props.initialSection));
const suggestionTab = ref<'starters' | 'followUps'>('starters');
const contentWrapperRef = ref<HTMLElement | null>(null);
const highlightedField = ref<AgentNotReadyReasonKey | null>(null);
let highlightClearTimer: ReturnType<typeof setTimeout> | null = null;

const clearFieldHighlight = () => {
  if (highlightClearTimer) {
    clearTimeout(highlightClearTimer);
    highlightClearTimer = null;
  }
  highlightedField.value = null;
};

const applyInitialFieldHighlight = (field: string) => runFieldHighlight({
  field,
  generation: editorInitializationGeneration,
  getGeneration: () => editorInitializationGeneration,
  isVisible: () => props.visible,
  currentSection,
  contentWrapperRef,
  highlightedField,
  clearFieldHighlight,
  setHighlightTimer: (timer) => { highlightClearTimer = timer; },
});

const onAgentEditorFocusSection = (event: Event) => {
  const section = (event as CustomEvent<{ section?: string }>).detail?.section;
  if (!section) return;
  const resolved = resolveEditorSection(section);
  if (navItems.value.some((item) => item.key === resolved)) {
    currentSection.value = resolved;
  }
};

onMounted(() => {
  window.addEventListener(AGENT_EDITOR_FOCUS_SECTION_EVENT, onAgentEditorFocusSection);
});

onBeforeUnmount(() => {
  window.removeEventListener(AGENT_EDITOR_FOCUS_SECTION_EVENT, onAgentEditorFocusSection);
  ++editorInitializationGeneration;
  resetSkillManagement();
  stopCatalogPoll();
  clearFieldHighlight();
  clearPromptPopups();
});

const saving = ref(false);
const editorInitializing = ref(false);
const isInitializing = ref(false);
const kbSelectionMode = ref<'all' | 'selected' | 'none'>('none');
const mcpSelectionMode = ref<'all' | 'selected' | 'none'>('none');
const formData = ref<AgentEditorDraft>(createDefaultFormData());

const canAssistEditor = computed(() => {
  if (!props.visible || props.readOnly || !authStore.hasRole('contributor')) return false;
  if (editorMode.value === 'create') return true;
  const agent = editorAgent.value;
  return !!agent && (agent.tenant_id
    ? agent.tenant_id === authStore.effectiveTenantId
    : agent.is_builtin && authStore.hasRole('admin'));
});

useAssistantPageContext(() => {
  if (!canAssistEditor.value || editorInitializing.value) return null;
  return { page: 'agent_editor', section: currentSection.value };
});

const agentMode = computed({
  get: () => formData.value.config.agent_mode,
  set: (val: 'quick-answer' | 'smart-reasoning') => { formData.value.config.agent_mode = val; }
});
const isAgentMode = computed(() => agentMode.value === 'smart-reasoning');
const isBuiltinAgent = computed(() => formData.value.is_builtin === true);

let editorInitializationGeneration = 0;
let revisitingAgentMode = false;

const {
  skillCatalog, catalogReady, installingCatalogId, skillsSelectionMode, hostOnly, skillTargetId,
  hasSandboxSelected, showSkillAdd, showGrantCopy, showSkillCollections, grantItem, skillGrants,
  grantAgentId, hasPromptOption, preselected, pendingSkills, skillSyncFailed, canPreselect,
  togglePreselection, nextSkillRequest, getSkillRequest,
  closeSkillAction, canEnableSkills, canInstallSkills, catalogSkillRows, showCatalogSkillList,
  skillsSelectionHint, catalogSkillGroups, skillStatusHint, skillStatusIcon, isSkillBusy,
  canInstallSkillRow, canUpgradeSkillRow, installsAnUpgrade, skillUpgradeHint, autoBindSoleSandbox,
  openSkillSettings: openSkillSettingsCore, showSkillProgress, skillProgressRecord, skillProgressId,
  skillProgressTitle, skillProgressDesc, resetSkillManagement, openSkillInstallProgress: openSkillInstallProgressCore,
  onSkillProgressUpdated, installCatalogToCurrent, sandboxConfigOptions, backendLabel,
  sandboxTargetLine, selectedSandboxSummary, stopCatalogPoll,
} = useAgentSkillBindings({
  props, editorMode, editorAgent, formData, authStore, chatResources, editorResources,
  deploymentCapabilities, router, t, getEditorInitGeneration: () => editorInitializationGeneration,
  getSyncInstalledSkills: () => syncInstalledSkills,
  MessagePlugin,
  installSkillCatalog: (id, sandboxIds) => installSkillCatalog(id, sandboxIds),
  isNamedSandboxBackend: (type) => Boolean(type && isNamedSandboxBackend(type)),
});

function syncSkillSelection(agent?: CustomAgent) {
  if (!agent || agent.id !== grantAgentId.value || agent.tenant_id !== authStore.effectiveTenantId || !agent.config) {
    skillSyncFailed.value = true;
    return;
  }
  const clean = !modalShell.isDirty();
  skillSyncFailed.value = false;
  const mode = agent.config.skills_selection_mode ?? (agent.config.selected_skills?.length ? 'selected' : 'none');
  skillsSelectionMode.value = mode;
  formData.value.config.skills_selection_mode = mode;
  formData.value.config.selected_skills = [...(agent.config.selected_skills ?? [])];
  if (clean) modalShell.markClean();
}
let selectionSync = 0;
async function syncEditorSkillSelection(agent?: CustomAgent) {
  const current = ++selectionSync;
  skillSyncFailed.value = true;
  if (!agent) return;
  await syncInstalledSkills(true, true);
  if (selectionSync === current && catalogReady.value) syncSkillSelection(agent);
}
async function refreshBindings() {
  const owner = grantAgentId.value;
  if (owner && skillSyncFailed.value) {
    try {
      const agent = await getAgentById(owner);
      if (owner !== grantAgentId.value) return;
      await syncEditorSkillSelection(agent.data);
      return;
    } catch { return; }
  }
  await syncInstalledSkills(true, true);
}

function pruneSelectedSkills(config = formData.value.config) {
  if (!catalogReady.value) return;
  const names = new Set(catalogSkillRows.value
    .filter((skill) => skill.selectable || (skill.installed && isSkillBusy(skill)) || skill.execution === 'prompt' || skill.grant)
    .map((skill) => skill.name));
  const selected: string[] = config.selected_skills || [];
  const kept = selected.filter((name: string) => names.has(name));
  if (kept.length !== selected.length) {
    config.selected_skills = kept;
  }
}

async function syncInstalledSkills(force = false, preserveSelection = false) {
  const generation = nextSkillRequest();
  const owner = grantAgentId.value;
  autoBindSoleSandbox();
  const configId = skillTargetId.value;
  try {
    await editorResources.ensureSkills(configId, undefined, force);
    if (generation !== getSkillRequest()) return;
    const [, rows] = await Promise.all([editorResources.ensureSkillCatalog(force), owner ? listAgentSkillGrants(owner) : null]);
    if (generation !== getSkillRequest()) return;
    skillGrants.value = (rows?.data ?? []).filter(row => row.agent_id === owner);
    for (const row of skillGrants.value) {
      if (row.selected) delete pendingSkills.value[row.catalog_id];
    }
    skillCatalog.value = [...editorResources.skillCatalog];
    catalogReady.value = true;
    autoBindSoleSandbox();
  } catch {
    if (generation !== getSkillRequest()) return;
    catalogReady.value = false;
    if (props.visible) MessagePlugin.warning(t('agentEditor.partialLoad'));
  }
  if (!preserveSelection) pruneSelectedSkills();
}

const openSkillSettings = () => openSkillSettingsCore(modalShell.requestClose);
const openSkillInstallProgress = (skill: CatalogSkillRow) => openSkillInstallProgressCore(skill, modalShell.requestClose);

const prompts = useAgentPrompts({
  props,
  formData,
  isAgentMode,
  hasKnowledgeBase: computed(() => kbSelectionMode.value !== 'none'),
  currentSection,
  agentType: computed({
    get: () => (formData.value.config.agent_type as AgentType) || 'custom',
    set: (val: AgentType) => { formData.value.config.agent_type = val; },
  }),
  agentTypePresets: computed(() => agentTypePresets.value),
  t,
});

const {
  agentSystemPromptTemplates, promptTemplates, intentPromptTemplates, defaultAgentSystemPrompt,
  defaultNormalSystemPrompt, defaultContextTemplate, defaultRewritePromptSystem, defaultRewritePromptUser,
  defaultFallbackPrompt, defaultFallbackResponse, placeholderData, availablePlaceholders,
  contextTemplatePlaceholders, rewriteSystemPlaceholders, rewritePlaceholders, fallbackPlaceholders,
  promptTextareaRef, showPlaceholderPopup, selectedPlaceholderIndex, popupStyle,
  contextTemplateTextareaRef, showContextPlaceholderPopup, selectedContextPlaceholderIndex,
  contextPopupStyle, selectedIntent, intentPromptTextareaRef, intentPromptPopup,
  rewriteSystemPopup, rewriteUserPopup, fallbackPromptPopup, rewriteSystemTextareaRef,
  rewriteUserTextareaRef, fallbackPromptTextareaRef, currentIntentTemplate, currentIntentTemplateDesc,
  isIntentCustomized, activePromptAnchor, conversationSectionDesc, promptNavItems,
  filteredIntentPlaceholders, intentEditorValue, resetCurrentIntentPrompt, systemPromptPlaceholder,
  contextTemplatePlaceholder, applyPromptTemplateDefaults, filteredPlaceholders,
  filteredContextPlaceholders, filteredRewriteSystemPlaceholders, filteredRewriteUserPlaceholders,
  filteredFallbackPlaceholders, handlePromptInput, insertPlaceholder, handleContextTemplateInput,
  insertContextPlaceholder, handleRewriteSystemInput, handleRewriteUserInput, handleFallbackPromptInput,
  handleIntentPromptInput, insertGenericPlaceholder, clearPromptPopups, onPromptKeydown,
  handlePlaceholderClick, handleSystemPromptTemplateSelect, handleAgentSystemPromptResetDefault,
  handleContextTemplateSelect, handleRewriteTemplateSelect, handleFallbackResponseTemplateSelect,
  handleFallbackPromptTemplateSelect, hasPlaceholder,
} = prompts;

const {
  kbOptions, agentTypePresets, agentToolCatalog, storedToolNames, keepAllowedToolsUnset,
  hasKnowledgeBase, kbsInScope, hasRagKnowledgeBase, hasWikiKnowledgeBase, ragKbCount, wikiKbCount,
  hasFaqKnowledgeBase, allowedToolsToSave, storedExtras, groupedAvailableTools, effectiveTools,
  inactiveToolCount, agentType, activeAgentTypePreset, agentTypePresetDescription,
  agentTypeSelectOptions, getPresetDefaultName, getPresetDefaultDescription,
  filteredKbOptionsForPreset, filteredMyKbOptions, filteredSharedKbOptions, applyAgentTypePreset,
  onAgentTypeChange,
} = useAgentToolsAndKb({
  formData, kbSelectionMode, agentMode, isAgentMode, agentSystemPromptTemplates, t, i18nLocale,
  MessagePlugin,
});

const {
  allModels, storageEngineStatus, webSearchProviderList, collaborationPolicyRevision,
  defaultEmbeddingTopK, defaultKeywordThreshold, defaultVectorThreshold, defaultRerankTopK,
  defaultRerankThreshold, defaultTemperature, mcpOptions, showMcpServiceSelect, imageStorageOptions,
  starterSuggestionModeOptions, followUpSuggestionModeOptions, followUpCategoryOptions,
  addStarterSuggestion, removeStarterSuggestion, applyDefaultModelsIfEmpty,
  effectiveDefaultMaxCompletionTokens, maxCompletionTokensMode, lastFiniteMaxIterations,
  maxIterationsMode, selectedChatModel, selectedChatModelCanThink, selectedChatModelAlwaysThinks,
  reasoningEffortOptions, reasoningEffortLevel, clampReasoningEffortToModel, showTeamSettings,
  showRoleSettings, canCoordinate, teamResources, loadTeamResources, agentIMChannelCount,
  agentEmbedChannelCount, loadAgentIntegrationCounts, gotoIntegrations, verifyRoleChanges,
  notifyAllowedToolsWarnings,
} = useAgentCapabilitiesAndIntegrations({
  props, authStore, chatResources, editorResources, formData, editorMode, editorAgent,
  editorInitializing, isAgentMode, isBuiltinAgent, canAssistEditor, agentMode, skillsSelectionMode,
  catalogSkillRows, kbsInScope, filteredKbOptionsForPreset, router, t,
  getEditorInitGeneration: () => editorInitializationGeneration,
  requestClose: (after) => modalShell.requestClose(after),
  MessagePlugin,
  getAgentById: (id) => getAgentById(id),
  listIMChannels: (id) => listIMChannels(id),
  listEmbedChannels: (id) => listEmbedChannels(id),
  getCollaborationPolicy: (id, params) => getCollaborationPolicy(id, params),
});

const availableFileTypes = buildAvailableFileTypes(t);

const showRerankModelField = computed(() => {
  if (!isAgentMode.value) return hasKnowledgeBase.value;
  return needsRerankModel.value;
});

const needsRerankModel = computed(() => {
  if (isAgentMode.value) {
    return agentRequiresRerankModel({
      kb_selection_mode: kbSelectionMode.value,
      allowed_tools: allowedToolsToSave(),
    });
  }
  if (!hasKnowledgeBase.value) return false;
  const mode = kbSelectionMode.value;
  if (mode === 'all') {
    return kbOptions.value.some(kb => kb.ragEnabled);
  }
  if (mode === 'selected') {
    const selectedIds = formData.value.config.knowledge_bases || [];
    return kbOptions.value.some(kb => selectedIds.includes(kb.value) && kb.ragEnabled);
  }
  return false;
});

const navItems = computed(() => {
  const items: { key: string; icon: string; label: string; badge?: number }[] = [
    { key: 'basic', icon: 'info-circle', label: t('agent.editor.basicInfo') },
    { key: 'prompts', icon: 'file-paste', label: t('agent.editor.promptsConfig'), badge: promptNavItems.value.length > 1 ? promptNavItems.value.length : undefined },
    { key: 'model', icon: 'control-platform', label: t('agent.editor.modelConfig') },
    { key: 'suggestions', icon: 'help-circle', label: t('agentEditor.questionSuggestions.navLabel') },
  ];
  items.push({ key: 'conversation', icon: 'chat', label: t('agent.editor.conversationSettings') });
  items.push({ key: 'knowledge', icon: 'folder', label: t('agent.editor.knowledgeConfig') });
  if (hasKnowledgeBase.value && !isAgentMode.value) {
    items.push({ key: 'retrieval', icon: 'search', label: t('agent.editor.retrievalStrategy') });
  }
  items.push({ key: 'websearch', icon: 'internet', label: t('agent.editor.webSearchConfig') });
  items.push({ key: 'multimodal', icon: 'attach', label: t('agentEditor.imageUpload.navLabel') });
  if (isAgentMode.value) {
    items.push({ key: 'tools', icon: 'tools', label: t('agent.editor.toolsConfig') });
    items.push({ key: 'mcp', icon: 'server', label: t('agentEditor.mcp.label') });
    items.push({ key: 'skills', icon: SKILL_ICON, label: t('agent.editor.skillsConfig') });
  }
  if (showTeamSettings.value || showRoleSettings.value || expertOwner.value) {
    items.push({ key: 'collaboration', icon: 'usergroup', label: t('agentEditor.roles.title') });
  }
  if (editorMode.value === 'edit' && editorAgent.value?.id && !editorAgent.value?.is_builtin && !authStore.isLiteMode) {
    items.push({ key: 'share', icon: 'share', label: t('knowledgeEditor.sidebar.share') });
  }
  return items;
});

const navGroups = computed(() => {
  const itemMap = new Map(navItems.value.map((item) => [item.key, item]));
  const pickItems = (keys: string[]) =>
    keys.map((key) => itemMap.get(key)).filter(Boolean) as typeof navItems.value;
  return [
    { key: 'basic', label: t('agentEditor.navGroups.basic'), items: pickItems(['basic', 'prompts', 'model', 'conversation', 'suggestions']) },
    { key: 'knowledge', label: t('agentEditor.navGroups.knowledge'), items: pickItems(['knowledge', 'retrieval', 'websearch']) },
    { key: 'capability', label: t('agentEditor.navGroups.capability'), items: pickItems(['multimodal', 'tools', 'mcp', 'skills']) },
    { key: 'integration', label: t('agentEditor.navGroups.integration'), items: pickItems(['collaboration', 'share']) },
  ].filter((group) => group.items.length > 0);
});

const initKbSelectionMode = () => {
  if (formData.value.config.kb_selection_mode) {
    kbSelectionMode.value = formData.value.config.kb_selection_mode;
  } else if (formData.value.config.knowledge_bases?.length > 0) {
    kbSelectionMode.value = 'selected';
  } else {
    kbSelectionMode.value = 'none';
  }
};

const initMcpSelectionMode = () => {
  if (formData.value.config.mcp_selection_mode) {
    mcpSelectionMode.value = formData.value.config.mcp_selection_mode;
  } else if (formData.value.config.mcp_services?.length > 0) {
    mcpSelectionMode.value = 'selected';
  } else {
    mcpSelectionMode.value = 'none';
  }
};

const initSkillsSelectionMode = () => {
  if (formData.value.config.skills_selection_mode) {
    skillsSelectionMode.value = formData.value.config.skills_selection_mode;
  } else if (formData.value.config.selected_skills?.length > 0) {
    skillsSelectionMode.value = 'selected';
  } else {
    skillsSelectionMode.value = 'none';
  }
  autoBindSoleSandbox();
};

const fillBuiltinAgentDefaults = () => {
  const config = formData.value.config;
  const isAgent = config.agent_mode === 'smart-reasoning';
  if (isAgent) {
    if (!config.system_prompt && defaultAgentSystemPrompt.value) config.system_prompt = defaultAgentSystemPrompt.value;
  } else {
    if (!config.system_prompt && defaultNormalSystemPrompt.value) config.system_prompt = defaultNormalSystemPrompt.value;
    if (!config.context_template && defaultContextTemplate.value) config.context_template = defaultContextTemplate.value;
  }
  if (!config.rewrite_prompt_system && defaultRewritePromptSystem.value) config.rewrite_prompt_system = defaultRewritePromptSystem.value;
  if (!config.rewrite_prompt_user && defaultRewritePromptUser.value) config.rewrite_prompt_user = defaultRewritePromptUser.value;
  if (!config.fallback_prompt && defaultFallbackPrompt.value) config.fallback_prompt = defaultFallbackPrompt.value;
  if (!config.fallback_response && defaultFallbackResponse.value) config.fallback_response = defaultFallbackResponse.value;
};

const loadDependencies = () => loadAgentEditorDependencies({
  chatResources, editorResources, orgStore, allModels, kbOptions, agentTypePresets,
  agentToolCatalog, applyPromptTemplateDefaults, storageEngineStatus, webSearchProviderList,
  placeholderData, defaultEmbeddingTopK, defaultKeywordThreshold, defaultVectorThreshold,
  defaultRerankTopK, defaultRerankThreshold,
});

async function initializeEditor(val: boolean, latest?: CustomAgent) {
  const generation = ++editorInitializationGeneration;
  resetSkillManagement();
  externalChange.value = '';
  reloading.value = false;
  reloadedAgent.value = latest ?? null;
  if (val) {
    void deploymentCapabilities.ensureLoaded();
    editorInitializing.value = true;
    revisitingAgentMode = false;
    isInitializing.value = true;
    try {
      if (!latest) savedAgent.value = null;
      currentSection.value = resolveEditorSection(props.initialSection);
      await nextTick();
      if (generation !== editorInitializationGeneration || !props.visible) return;
      const complete = latest ? true : await loadDependencies();
      if (generation !== editorInitializationGeneration || !props.visible) return;
      if (!complete) MessagePlugin.warning(t('agentEditor.partialLoad'));

      const source = latest ?? props.agent;
      if (editorMode.value === 'edit' && !source?.id) throw new Error('Agent not available');
      if (editorMode.value === 'edit' && source) {
        const agentData = hydrateEditAgentDraft(source, {
          promptTemplates: promptTemplates.value,
          agentToolCatalog: agentToolCatalog.value,
          storedToolNames,
          keepAllowedToolsUnset,
          lastFiniteMaxIterations,
        });
        formData.value = agentData;
        initKbSelectionMode();
        initMcpSelectionMode();
        initSkillsSelectionMode();
        fillBuiltinAgentDefaults();
        void loadAgentIntegrationCounts(agentData.id!);
      } else {
        storedToolNames.value = [];
        keepAllowedToolsUnset.value = false;
        const newFormData = buildCreateAgentDraft({
          isLiteMode: authStore.isLiteMode,
          defaultEmbeddingTopK: defaultEmbeddingTopK.value,
          defaultKeywordThreshold: defaultKeywordThreshold.value,
          defaultVectorThreshold: defaultVectorThreshold.value,
          defaultRerankTopK: defaultRerankTopK.value,
          defaultRerankThreshold: defaultRerankThreshold.value,
          defaultTemperature: defaultTemperature.value,
          defaultAgentSystemPrompt: defaultAgentSystemPrompt.value,
          defaultNormalSystemPrompt: defaultNormalSystemPrompt.value,
          defaultContextTemplate: defaultContextTemplate.value,
          defaultRewritePromptSystem: defaultRewritePromptSystem.value,
          defaultRewritePromptUser: defaultRewritePromptUser.value,
          defaultFallbackPrompt: defaultFallbackPrompt.value,
          defaultFallbackResponse: defaultFallbackResponse.value,
        });
        if (!authStore.isLiteMode) Object.assign(newFormData.config, newAgentRoles());
        formData.value = newFormData;
        kbSelectionMode.value = 'all';
        mcpSelectionMode.value = 'none';
        skillsSelectionMode.value = 'none';
        if (newFormData.config.agent_mode === 'smart-reasoning') {
          const defaultTypeId = newFormData.config.agent_type as AgentType;
          const preset = agentTypePresets.value.find(p => p.id === defaultTypeId) || null;
          if (defaultTypeId && defaultTypeId !== 'custom') applyAgentTypePreset(preset);
          if (!formData.value.name) formData.value.name = getPresetDefaultName(preset);
          if (!formData.value.description) formData.value.description = getPresetDefaultDescription(preset);
        }
        applyDefaultModelsIfEmpty();
      }

      await syncInstalledSkills();
      if (generation !== editorInitializationGeneration || !props.visible) return;
      if (props.initialHighlightField) {
        await applyInitialFieldHighlight(props.initialHighlightField);
        if (generation !== editorInitializationGeneration || !props.visible) return;
      }
    } catch {
      if (generation !== editorInitializationGeneration || !props.visible) return;
      MessagePlugin.error(t('agentEditor.roles.loadFailed'));
      handleClose();
      return;
    } finally {
      if (generation === editorInitializationGeneration && props.visible) {
        clampReasoningEffortToModel();
        await nextTick();
        if (generation !== editorInitializationGeneration || !props.visible) return;
        modalShell.markClean();
        isInitializing.value = false;
        editorInitializing.value = false;
      }
    }
  } else {
    editorInitializing.value = false;
    isInitializing.value = false;
    clearFieldHighlight();
    agentIMChannelCount.value = 0;
    agentEmbedChannelCount.value = 0;
  }
}
watch(() => props.visible, visible => initializeEditor(visible), { immediate: true });

async function reloadChangedAgent() {
  const source = editorAgent.value;
  if (!source?.id || !props.visible || saving.value || reloading.value || editorInitializing.value) return;
  const generation = editorInitializationGeneration;
  const revision = changeVersion;
  const current = () => props.visible && generation === editorInitializationGeneration &&
    editorAgent.value?.id === source.id && revision === changeVersion && !saving.value;
  reloading.value = true;
  try {
    const { data } = await getAgentById(source.id);
    if (!current()) return;
    if (data?.id !== source.id || data.tenant_id !== source.tenant_id || !data.config) {
      MessagePlugin.error(t('agentEditor.roles.loadFailed'));
      return;
    }
    const apply = () => { if (current()) void initializeEditor(true, data); };
    if (!modalShell.isDirty()) return apply();
    const dialog = DialogPlugin.confirm({
      header: t('common.unsavedChanges.title'),
      body: t('common.unsavedChanges.body'),
      theme: 'warning',
      confirmBtn: { content: t('common.unsavedChanges.discard'), theme: 'danger' },
      cancelBtn: t('common.unsavedChanges.keepEditing'),
      onConfirm: () => { dialog.destroy(); apply(); },
      onClose: () => dialog.destroy(),
    });
  } catch {
    if (current()) MessagePlugin.error(t('agentEditor.roles.loadFailed'));
  } finally {
    if (generation === editorInitializationGeneration) reloading.value = false;
  }
}

watch(kbSelectionMode, (mode) => {
  formData.value.config.kb_selection_mode = mode;
  if (mode === 'none' || mode === 'all') formData.value.config.knowledge_bases = [];
});

watch(mcpSelectionMode, (mode) => {
  if (isInitializing.value) return;
  formData.value.config.mcp_selection_mode = mode;
  if (mode === 'none' || mode === 'all') formData.value.config.mcp_services = [];
});

watch(() => formData.value.config.mcp_services, () => {
  if (isInitializing.value || mcpSelectionMode.value !== 'selected') return;
  formData.value.config.mcp_selection_mode = 'selected';
}, { deep: true });

watch(() => formData.value.config.sandbox_config_id, async () => {
  if (!props.visible) return;
  await syncInstalledSkills();
});

watch(skillsSelectionMode, (mode) => {
  if (mode !== 'selected') preselected.value = {};
  formData.value.config.skills_selection_mode = mode;
  if (mode === 'none' || mode === 'all') formData.value.config.selected_skills = [];
  if (mode === 'all' || mode === 'selected') autoBindSoleSandbox();
});

watch(agentMode, (val, oldVal) => {
  if (isInitializing.value || props.readOnly) return;
  if (val === 'smart-reasoning') {
    if (!revisitingAgentMode) keepAllowedToolsUnset.value = false;
    if (!revisitingAgentMode && formData.value.config.allowed_tools.length === 0) {
      const tools: string[] = ['ask_user'];
      if (hasRagKnowledgeBase.value) tools.push(...knowledgeBaseTools);
      if (hasWikiKnowledgeBase.value) tools.push(...wikiReadTools);
      formData.value.config.allowed_tools = tools;
    }
    if (formData.value.config.max_iterations >= 0 && formData.value.config.max_iterations <= 1) {
      formData.value.config.max_iterations = -1;
    }
    if (defaultAgentSystemPrompt.value) {
      const isDefaultNormalPrompt = formData.value.config.system_prompt === defaultNormalSystemPrompt.value;
      if (!formData.value.config.system_prompt || isDefaultNormalPrompt) {
        formData.value.config.system_prompt = defaultAgentSystemPrompt.value;
      }
    }
  } else {
    revisitingAgentMode = oldVal === 'smart-reasoning';
    formData.value.config.max_iterations = 1;
    if (defaultNormalSystemPrompt.value) {
      const isDefaultAgentPrompt = formData.value.config.system_prompt === defaultAgentSystemPrompt.value;
      if (!formData.value.config.system_prompt || isDefaultAgentPrompt) {
        formData.value.config.system_prompt = defaultNormalSystemPrompt.value;
      }
    }
    if (!formData.value.config.context_template && defaultContextTemplate.value) formData.value.config.context_template = defaultContextTemplate.value;
    if (!formData.value.config.rewrite_prompt_system && defaultRewritePromptSystem.value) formData.value.config.rewrite_prompt_system = defaultRewritePromptSystem.value;
    if (!formData.value.config.rewrite_prompt_user && defaultRewritePromptUser.value) formData.value.config.rewrite_prompt_user = defaultRewritePromptUser.value;
    if (!formData.value.config.fallback_prompt && defaultFallbackPrompt.value) formData.value.config.fallback_prompt = defaultFallbackPrompt.value;
    if (!formData.value.config.fallback_response && defaultFallbackResponse.value) formData.value.config.fallback_response = defaultFallbackResponse.value;
  }
});

watch(hasKnowledgeBase, (hasKB, oldHasKB) => {
  if (!hasKB && currentSection.value === 'retrieval') currentSection.value = 'basic';
  if (isInitializing.value || !isAgentMode.value) return;
  if (hasKB && !oldHasKB && !keepAllowedToolsUnset.value) {
    const currentTools = formData.value.config.allowed_tools || [];
    const toolsToAdd = knowledgeBaseTools.filter((tool: string) => !currentTools.includes(tool));
    formData.value.config.allowed_tools = [...currentTools, ...toolsToAdd];
  }
});

watch(isAgentMode, (isAgent) => {
  if (isAgent && (currentSection.value === 'advanced' || currentSection.value === 'retrieval')) {
    currentSection.value = 'basic';
  }
  if (!isAgent && (currentSection.value === 'skills' || currentSection.value === 'sandbox')) {
    currentSection.value = 'basic';
  }
});

watch(() => uiStore.showSettingsModal, async (visible, prevVisible) => {
  if (prevVisible && !visible && props.visible) {
    try {
      await Promise.all([
        chatResources.ensureModels(true),
        editorResources.ensureStorageEngine(true),
        chatResources.ensureSandboxConfigs(true),
      ]);
      if (chatResources.allModels.length > 0) allModels.value = chatResources.allModels;
      if (editorResources.storageStatus.length > 0) storageEngineStatus.value = editorResources.storageStatus;
      await syncInstalledSkills(true);
    } catch (e) {
      console.warn('Failed to refresh data after settings closed', e);
    }
  }
});

watch(() => chatResources.allModels, (list) => {
  if (props.visible) allModels.value = list;
});

const handleAddModel = (subSection: string) => {
  uiStore.openSettings('models', subSection);
};

const handleClose = () => {
  clearPromptPopups();
  emit('update:visible', false);
};

watch([() => authStore.effectiveTenantId, () => authStore.user?.id, () => authStore.currentTenantRole], () => {
  if (!props.visible) return;
  ++editorInitializationGeneration;
  handleClose();
}, { flush: 'sync' });

const modalShell = useModalShell({
  visible: () => props.visible,
  loading: () => editorInitializing.value,
  close: handleClose,
  snapshot: () => [formData.value, preselected.value],
  ignoreEscape: () =>
    showPlaceholderPopup.value ||
    showContextPlaceholderPopup.value ||
    intentPromptPopup.value.show ||
    rewriteSystemPopup.value.show ||
    rewriteUserPopup.value.show ||
    fallbackPromptPopup.value.show,
});

const handleSave = async () => {
  if (editorInitializing.value || saving.value || props.readOnly || !props.visible || reloading.value || externalChange.value === 'deleted') return;
  if (skillSyncFailed.value) {
    currentSection.value = 'skills';
    MessagePlugin.warning(t('settings.skills.center.stale'));
    return;
  }
  const generation = editorInitializationGeneration;
  if (!isBuiltinAgent.value) {
    if (!formData.value.name || !formData.value.name.trim()) {
      MessagePlugin.error(t('agent.editor.nameRequired'));
      currentSection.value = 'basic';
      return;
    }
    if (!formData.value.config.system_prompt || !formData.value.config.system_prompt.trim()) {
      MessagePlugin.error(t('agent.editor.systemPromptRequired'));
      currentSection.value = 'prompts';
      return;
    }
    if (!isAgentMode.value && (!formData.value.config.context_template || !formData.value.config.context_template.trim())) {
      MessagePlugin.error(t('agent.editor.contextTemplateRequired'));
      currentSection.value = 'prompts';
      return;
    }
  }
  if (!isAgentMode.value && formData.value.config.multi_turn_enabled && formData.value.config.enable_rewrite) {
    const rewritePrompt = formData.value.config.rewrite_prompt_user || '';
    if (rewritePrompt.trim() && !hasPlaceholder(rewritePrompt, 'query')) {
      MessagePlugin.error(t('agent.editor.queryMissingInRewrite'));
      currentSection.value = 'prompts';
      return;
    }
  }
  if (!isAgentMode.value && formData.value.config.fallback_strategy === 'model') {
    const fallbackPrompt = formData.value.config.fallback_prompt || '';
    if (fallbackPrompt.trim() && !hasPlaceholder(fallbackPrompt, 'query')) {
      MessagePlugin.error(t('agent.editor.queryMissingInFallback'));
      currentSection.value = 'prompts';
      return;
    }
  }
  if (!formData.value.config.model_id) {
    MessagePlugin.error(t('agent.editor.modelRequired'));
    currentSection.value = 'model';
    return;
  }
  if (formData.value.config.image_upload_enabled && !formData.value.config.vlm_model_id) {
    MessagePlugin.error(t('agentEditor.imageUpload.vlmModelRequired'));
    currentSection.value = 'multimodal';
    return;
  }

  const draft: AgentEditorDraft = JSON.parse(JSON.stringify(formData.value));
  const config = draft.config;
  config.question_suggestions.starters.items = config.question_suggestions.starters.items
    .map((p: string) => p.trim()).filter(Boolean);
  if (config.intent_prompts) {
    for (const [key, value] of Object.entries(config.intent_prompts)) {
      const inherited = intentPromptTemplates.value.find(item => item.id === key)?.content;
      if (!value.trim() || value.trim() === inherited?.trim()) delete config.intent_prompts[key];
    }
    if (!Object.keys(config.intent_prompts).length) delete config.intent_prompts;
  }
  pruneSelectedSkills(config);
  if (hostOnly.value) config.sandbox_config_id = '';

  const team = formData.value.config.collaboration;
  if (team && showTeamSettings.value && team.mode !== 'off'
    && JSON.stringify(team) !== JSON.stringify(editorAgent.value?.config?.collaboration)
    && teamError(team, teamResources.value)) {
    currentSection.value = 'collaboration';
    MessagePlugin.warning(t('agentTeam.changed'));
    return;
  }

  const payload = { ...draft, config: serializeAgentPrompts({ ...config, allowed_tools: allowedToolsToSave() }, promptTemplates.value) };
  saving.value = true;
  try {
    if (editorMode.value === 'create') {
      const pins = isAgentMode.value ? Object.entries(preselected.value).map(([id, bundle_sha256]) => ({ id, bundle_sha256 })) : [];
      const result: any = await createAgent(payload);
      if (generation !== editorInitializationGeneration || !props.visible) return;
      const created = result?.data as CustomAgent | undefined;
      if (!created?.id) throw new Error(result?.message || t('agent.messages.saveFailed'));
      savedAgent.value = created;
      formData.value.id = created.id;
      if (Array.isArray(created.config?.allowed_tools)) {
        formData.value.config.allowed_tools = normalizeLegacyToolNames(created.config.allowed_tools);
        storedToolNames.value = [...formData.value.config.allowed_tools];
        keepAllowedToolsUnset.value = false;
      }
      let activationFailed = false;
      if (pins.length) {
        pendingSkills.value = Object.fromEntries(pins.map(pin => [pin.id, pin.bundle_sha256]));
        try {
          const batch = skillGrantSnapshot('grant', [created.id], pins);
          if (!batch || created.id !== grantAgentId.value) throw new Error('scope');
          await changeSkillGrants({ ...batch, action: 'enable' });
        } catch (error) {
          if (generation !== editorInitializationGeneration || !props.visible) return;
          activationFailed = true;
          MessagePlugin.warning(t('settings.skills.center.' + skillActivationError(error)));
        }
        if (generation !== editorInitializationGeneration || !props.visible) return;
        skillSyncFailed.value = true;
      }
      await refreshBindings();
      if (generation !== editorInitializationGeneration || !props.visible) return;
      if (pins.length) {
        activationFailed ||= Object.keys(pendingSkills.value).length > 0;
        if (!skillSyncFailed.value) {
          created.config.skills_selection_mode = formData.value.config.skills_selection_mode;
          created.config.selected_skills = [...formData.value.config.selected_skills];
        }
      }
      modalShell.markClean();
      markContextualGuideDone('agentCreate');
      currentSection.value = activationFailed || skillSyncFailed.value ? 'skills' : 'basic';
      void loadAgentIntegrationCounts(created.id);
      const verified = await verifyRoleChanges(created.id, payload.config);
      if (generation !== editorInitializationGeneration || !props.visible) return;
      if (verified) MessagePlugin.success(t('agent.messages.created'));
      else MessagePlugin.warning(t('agentEditor.roles.verifyFailed'));
      notifyAllowedToolsWarnings(result?.allowed_tools_warnings);
      emit('success', created);
    } else {
      if (!formData.value.id || editorAgent.value?.id !== formData.value.id) return;
      payload.config = changedCollaboration(payload.config, editorAgent.value?.config ?? {});
      let policyPreview: CollaborationPolicyView | null = null;
      let expectedRevision = '';
      if (payload.config.collaboration) {
        const current = await getCollaborationPolicy(formData.value.id, { surface: 'web' });
        collaborationPolicyRevision.value = current.data.revision || collaborationPolicyRevision.value;
        const preview = await previewCollaborationPolicy(formData.value.id, {
          surface: 'web',
          ...(collaborationPolicyRevision.value ? { revision: collaborationPolicyRevision.value } : {}),
          collaboration: payload.config.collaboration,
        });
        policyPreview = preview.data.view;
        collaborationPolicyRevision.value = preview.data.revision || collaborationPolicyRevision.value;
        expectedRevision = collaborationPolicyRevision.value;
      }
      if (expectedRevision) (payload as any).expected_revision = expectedRevision;
      const updated: any = await updateAgent(formData.value.id, payload);
      if (generation !== editorInitializationGeneration || !props.visible) return;
      const verified = await verifyRoleChanges(formData.value.id, payload.config, policyPreview);
      if (generation !== editorInitializationGeneration || !props.visible) return;
      if (!verified) {
        MessagePlugin.warning(t('agentEditor.roles.verifyFailed'));
        emit('success');
        return;
      }
      MessagePlugin.success(t('agent.messages.updated'));
      emit('success');
      handleClose();
      notifyAllowedToolsWarnings(updated?.allowed_tools_warnings);
    }
  } catch (e: any) {
    if (generation === editorInitializationGeneration && props.visible) {
      if ((e?.status ?? e?.$httpStatus ?? e?.response?.status) === 409) {
        ++changeVersion;
        externalChange.value = 'changed';
        MessagePlugin.warning(t('agentEditor.changedElsewhere'));
      } else {
        MessagePlugin.error(e?.message || t('agent.messages.saveFailed'));
      }
    }
  } finally {
    saving.value = false;
  }
};

provideAgentEditorContext({
  activeAgentTypePreset, activePromptAnchor, addStarterSuggestion, agentEmbedChannelCount,
  agentIMChannelCount, agentMode, agentType, agentTypePresetDescription, agentTypePresets,
  agentTypeSelectOptions, allModels, authStore, availableFileTypes, availablePlaceholders,
  backendLabel, canAssistEditor, canCoordinate, canEnableSkills, canInstallSkillRow,
  canInstallSkills, canPreselect, canUpgradeSkillRow, catalogReady, catalogSkillGroups,
  contextPopupStyle, contextTemplatePlaceholder, contextTemplatePlaceholders,
  contextTemplateTextareaRef, conversationSectionDesc, copyAgentId, currentIntentTemplate,
  currentIntentTemplateDesc, currentSection, defaultFallbackPrompt, defaultFallbackResponse,
  defaultRewritePromptSystem, defaultRewritePromptUser, editorAgent, editorInitializing,
  editorMode, effectiveDefaultMaxCompletionTokens, effectiveTools, expertOwner, externalRevision,
  fallbackPlaceholders, fallbackPromptPopup, fallbackPromptTextareaRef,
  filteredContextPlaceholders, filteredFallbackPlaceholders, filteredIntentPlaceholders,
  filteredMyKbOptions, filteredPlaceholders, filteredRewriteSystemPlaceholders,
  filteredRewriteUserPlaceholders, filteredSharedKbOptions, followUpCategoryOptions,
  followUpSuggestionModeOptions, formData, gotoIntegrations, grantAgentId, grantItem,
  groupedAvailableTools, handleAddModel, handleAgentSystemPromptResetDefault,
  handleContextTemplateInput, handleContextTemplateSelect, handleFallbackPromptInput,
  handleFallbackPromptTemplateSelect, handleFallbackResponseTemplateSelect,
  handleIntentPromptInput, handlePlaceholderClick, handlePromptInput, handleRewriteSystemInput,
  handleRewriteTemplateSelect, handleRewriteUserInput, handleSystemPromptTemplateSelect,
  hasFaqKnowledgeBase, hasKnowledgeBase, hasPromptOption, hasSandboxSelected, highlightedField,
  hostOnly, imageStorageOptions, inactiveToolCount, insertContextPlaceholder,
  insertGenericPlaceholder, insertPlaceholder, installCatalogToCurrent, installingCatalogId,
  installsAnUpgrade, intentEditorValue, intentPromptPopup, intentPromptTemplates,
  intentPromptTextareaRef, isAgentMode, isBuiltinAgent, isIntentCustomized, isPostCreateSession,
  isSkillBusy, kbSelectionMode, loadTeamResources, maxCompletionTokensMode, maxIterationsMode,
  mcpOptions, mcpSelectionMode, needsRerankModel, onAgentTypeChange, openSkillInstallProgress,
  openSkillSettings, pendingSkills, placeholderData, popupStyle, preselected, promptNavItems,
  promptTextareaRef, ragKbCount, readOnly: computed(() => props.readOnly), reasoningEffortLevel,
  reasoningEffortOptions, refreshBindings, removeStarterSuggestion, resetCurrentIntentPrompt,
  rewritePlaceholders, rewriteSystemPlaceholders, rewriteSystemPopup, rewriteSystemTextareaRef,
  rewriteUserPopup, rewriteUserTextareaRef, sandboxConfigOptions, sandboxTargetLine, saving,
  selectedChatModel, selectedChatModelAlwaysThinks, selectedChatModelCanThink,
  selectedContextPlaceholderIndex, selectedIntent, selectedPlaceholderIndex,
  selectedSandboxSummary, showCatalogSkillList, showContextPlaceholderPopup, showGrantCopy,
  showMcpServiceSelect, showPlaceholderPopup, showRerankModelField, showRoleSettings,
  showSkillAdd, showSkillCollections, showTeamSettings, skillCatalog, skillStatusHint,
  skillStatusIcon, skillSyncFailed, skillUpgradeHint, skillsSelectionHint, skillsSelectionMode,
  starterSuggestionModeOptions, storedExtras, suggestionTab, systemPromptPlaceholder,
  teamResources, togglePreselection, uiStore, webSearchProviderList, wikiKbCount,
});
</script>

<style lang="less">
@import './editor/agent-editor-shared.less';
</style>
