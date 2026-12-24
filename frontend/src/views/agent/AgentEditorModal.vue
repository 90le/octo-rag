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
import { CHAT_PARSER_EXTENSIONS, provideAgentEditorContext, type AgentEditorDraft, type CatalogSkillRow, type GenericPlaceholderType, type PlaceholderPopupState } from '@/views/agent/editor/agentEditorContext';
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
import { agentRoles, changedCollaboration, coordinationMode, newAgentRoles, roleChangesMatch } from '@/views/agent/agentRoles';
import { canEditTeam, isTeamAgent, teamAgentOptions, teamError, teamKnowledgeOptions, teamModelOptions, teamScope, type TeamResources } from '@/utils/agentTeam';
import {
  AGENT_EDITOR_FOCUS_SECTION_EVENT,
  markContextualGuideDone,
} from '@/config/contextualGuides';
import { useI18n } from 'vue-i18n';
import { selectInitialModelId } from '@/utils/modelDefaults';
import { hydrateAgentPromptRefs, serializeAgentPrompts } from '@/utils/agentPromptTemplates';
import { copyWithToast } from '@/utils/clipboard';
import { DialogPlugin, MessagePlugin } from 'tdesign-vue-next';
import { useModalShell } from '@/composables/useModalShell'
import { useAssistantPageContext } from '@/composables/useAssistantPageContext'
import SettingsModalShell from '@/components/SettingsModalShell.vue'
import AssistantActionButton from '@/components/assistant/AssistantActionButton.vue'
import {
  createAgent,
  getAgentById,
  updateAgent,
  type CustomAgentConfig,
  listIMChannels,
  type CustomAgent,
  type PlaceholderDefinition,
  type AgentTypePreset,
  type AgentToolCatalog,
  type AllowedToolsWarnings,
  type AgentType,
  type AgentTypeKBFilter,
  type KBCapabilities,
} from '@/api/agent';
import { type ModelConfig } from '@/api/model';
import {
  getCollaborationPolicy, previewCollaborationPolicy, type CollaborationPolicyView,
} from '@/api/chat/collaboration';
import { sameEffectivePolicy } from '@/utils/collaborationPolicy';
import { type AgentNotReadyReasonKey, agentRequiresRerankModel } from '@/utils/agent-readiness';
import { normalizeLegacyToolNames } from '@/utils/legacy-tool-names';
import { changeSkillGrants, installSkillCatalog, listAgentSkillGrants, type SkillCatalogItem, type SkillGrant } from '@/api/skill';
import { skillActivationError, skillGrantSnapshot } from '@/utils/skillGrants';
import SkillGrantDialog from '@/views/settings/SkillGrantDialog.vue';
import SkillGrantCopyDialog from '@/views/settings/SkillGrantCopyDialog.vue';
import SkillCollectionDialog from '@/views/settings/SkillCollectionDialog.vue';
import SkillSettings from '@/views/settings/SkillSettings.vue';
import { installUpgradable, servedPreviousText, upgradeVersions } from '@/utils/skillUpgrade';
import { type WebSearchProviderEntity } from '@/api/web-search-provider';
import {
  isNamedSandboxBackend,
  type SandboxConfigRecord,
  type StorageEngineStatusItem,
  type PromptTemplate,
  type PromptTemplatesConfig,
} from '@/api/system';
import { useUIStore } from '@/stores/ui';
import { useAuthStore } from '@/stores/auth';
import { useOrganizationStore } from '@/stores/organization';
import { useChatResourcesStore } from '@/stores/chatResources';
import { useDeploymentCapabilitiesStore } from '@/stores/deploymentCapabilities';
import { HOST_SKILL_TARGET_ID, hostSkillTargetRecord, hostSkillsOnly } from '@/utils/skillTarget';
import { useEditorResourcesStore } from '@/stores/editorResources';
import SandboxSkillsPanel from '@/components/SandboxSkillsPanel.vue';
import SettingDrawer from '@/components/settings/SettingDrawer.vue';
import KBParserSettings, { type ParserEngineRule } from '@/views/knowledge/settings/KBParserSettings.vue';
import AgentShareSettings from '@/components/AgentShareSettings.vue';
import { SKILL_ICON } from '@/types/mention';
import { listEmbedChannels } from '@/api/embed';
import { ASSISTANT_ACCESS_LEVELS, type AssistantAccessLevel } from '@/api/assistant';
import { getRootZoom, rectToCssPx } from '@/utils/zoom';
import { integrationSectionKey } from '@/config/settingsRoute';
import { toolboxLocation } from '@/config/toolbox';
import {
  deriveKbFilterFromTools,
  type RequirementMissKind,
  type ScopeCapabilities,
} from '@/utils/tool-capabilities';
import {
  allowedToolsToSave as allowedToolsForSave,
  buildToolOptions,
  effectiveToolSelection,
  resolveLoadedAllowedTools,
  storedExtraTools,
  type ToolText,
} from '@/utils/agent-tool-list';
import {
  clampLevel,
  levelDescriptionKey,
  levelEnablesThinking,
  levelFromLegacy,
  levelLabelKey,
  modelCanThink,
  modelCannotDisableThinking,
  optionsFor,
  type ReasoningLevel,
} from '@/utils/reasoningEffort';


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

/** 首次保存创建成功后留在弹窗内，用本地状态切换到编辑模式以展示 IM / 嵌入等入口 */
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

// 旧入口把技能沙箱拆成独立 tab；合并后仍接受 section=sandbox。
const AGENT_EDITOR_SECTION_ALIASES: Record<string, string> = {
  sandbox: 'skills',
  team: 'collaboration',
  experts: 'collaboration',
  department: 'collaboration',
};

function resolveEditorSection(section?: string | null): string {
  const key = section || 'basic';
  return AGENT_EDITOR_SECTION_ALIASES[key] || key;
}

const currentSection = ref(resolveEditorSection(props.initialSection));
const suggestionTab = ref<'starters' | 'followUps'>('starters');
const contentWrapperRef = ref<HTMLElement | null>(null);
const highlightedField = ref<AgentNotReadyReasonKey | null>(null);
let highlightClearTimer: ReturnType<typeof setTimeout> | null = null;

const VALID_HIGHLIGHT_FIELDS: AgentNotReadyReasonKey[] = ['summary_model', 'rerank_model', 'allowed_tools'];

const sectionForHighlightField = (field: AgentNotReadyReasonKey): string => {
  if (field === 'allowed_tools') return 'tools';
  return 'model';
};

const FIELD_FLASH_DURATION_MS = 2400;

const clearFieldHighlight = () => {
  if (highlightClearTimer) {
    clearTimeout(highlightClearTimer);
    highlightClearTimer = null;
  }
  highlightedField.value = null;
};

const applyInitialFieldHighlight = async (field: string) => {
  if (!VALID_HIGHLIGHT_FIELDS.includes(field as AgentNotReadyReasonKey)) return;
  const generation = editorInitializationGeneration;

  const targetField = field as AgentNotReadyReasonKey;
  currentSection.value = sectionForHighlightField(targetField);

  await nextTick();
  await new Promise<void>((resolve) => {
    requestAnimationFrame(() => requestAnimationFrame(() => resolve()));
  });

  if (!props.visible || generation !== editorInitializationGeneration) return;
  clearFieldHighlight();
  highlightedField.value = null;

  const wrapper = contentWrapperRef.value;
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

  if (!props.visible || generation !== editorInitializationGeneration) return;
  highlightedField.value = targetField;

  if (row) {
    const focusTarget = row.querySelector('.t-input, .t-select-input, input, .t-checkbox') as HTMLElement | null;
    focusTarget?.focus({ preventScroll: true });
  }

  highlightClearTimer = setTimeout(() => {
    if (highlightedField.value === targetField) {
      highlightedField.value = null;
    }
    highlightClearTimer = null;
  }, FIELD_FLASH_DURATION_MS);
};

const onAgentEditorFocusSection = (event: Event) => {
  const section = (event as CustomEvent<{ section?: string }>).detail?.section
  if (!section) return
  const resolved = resolveEditorSection(section)
  if (navItems.value.some((item) => item.key === resolved)) {
    currentSection.value = resolved
  }
}

onMounted(() => {
  window.addEventListener(AGENT_EDITOR_FOCUS_SECTION_EVENT, onAgentEditorFocusSection)
})

onBeforeUnmount(() => {
  window.removeEventListener(AGENT_EDITOR_FOCUS_SECTION_EVENT, onAgentEditorFocusSection)
  ++editorInitializationGeneration
  resetSkillManagement()
  stopCatalogPoll()
  clearFieldHighlight()
  clearPromptPopups()
})

const saving = ref(false);
const collaborationPolicyRevision = ref('');
const editorInitializing = ref(false);
const canAssistEditor = computed(() => {
  if (!props.visible || props.readOnly || !authStore.hasRole('contributor')) return false;
  if (editorMode.value === 'create') return true;
  const agent = editorAgent.value;
  return !!agent && (agent.tenant_id
    ? agent.tenant_id === authStore.effectiveTenantId
    : agent.is_builtin && authStore.hasRole('admin'));
});
// AgentList only publishes IDs for local agents. Keep that check in one
// place and refine its section without ever publishing the prompt or draft.
useAssistantPageContext(() => {
  if (!canAssistEditor.value || editorInitializing.value) return null;
  return { page: 'agent_editor', section: currentSection.value };
});
const allModels = ref<ModelConfig[]>([]);
const kbOptions = ref<{ label: string; value: string; type?: 'document' | 'faq'; count?: number; shared?: boolean; orgName?: string; ragEnabled?: boolean; wikiEnabled?: boolean; capabilities?: KBCapabilities }[]>([]);

// 智能体类型预设（仅 smart-reasoning 模式下展示）
const agentTypePresets = ref<AgentTypePreset[]>([]);
// Agent 系统提示词模板缓存（用于切换智能体类型时根据 system_prompt_id 解析出实际文本填入）
const agentSystemPromptTemplates = ref<PromptTemplate[]>([]);
const promptTemplates = ref<PromptTemplatesConfig | null>(null);
const intentPromptTemplates = ref<PromptTemplate[]>([]);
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
const webSearchProviderList = ref<WebSearchProviderEntity[]>([]);
const skillCatalog = ref<SkillCatalogItem[]>([]);
const catalogReady = ref(false);
const installingCatalogId = ref('');
const skillsSelectionMode = ref<'all' | 'selected' | 'none'>('none');
const hostOnly = computed(() => hostSkillsOnly(
  deploymentCapabilities.isSupported('settings.sandbox.remote'),
  deploymentCapabilities.isSupported('settings.sandbox.host'),
));
// Where this agent's skills install and run.
const skillTargetId = computed(() =>
  hostOnly.value ? HOST_SKILL_TARGET_ID : (formData.value.config.sandbox_config_id || ''),
);
const hasSandboxSelected = computed(() => !!skillTargetId.value);
const showSkillAdd = ref(false)
const showGrantCopy = ref(false)
const showSkillCollections = ref(false)
const grantItem = ref<SkillCatalogItem | null>(null)
const skillGrants = ref<SkillGrant[]>([])
const grantAgentId = computed(() => props.visible && authStore.hasRole('admin') && editorMode.value === 'edit'
  && editorAgent.value?.tenant_id === authStore.effectiveTenantId ? editorAgent.value?.id : undefined)
const hasPromptGrant = computed(() => skillGrants.value.some(row => row.execution === 'prompt'))
const hasPromptOption = computed(() => hasPromptGrant.value || skillCatalog.value.some(item => item.execution === 'prompt'))
const preselected = ref<Record<string, string>>({})
const pendingSkills = ref<Record<string, string>>({})
const skillSyncFailed = ref(false)
function canPreselect(skill: SkillCatalogItem) {
  return editorMode.value === 'create' && canInstallSkills.value && !props.readOnly
    && skill.execution === 'prompt' && !!skill.bundle_sha256
}
function togglePreselection(skill: SkillCatalogItem) {
  if (!canPreselect(skill) || !skill.bundle_sha256 || saving.value) return
  if (preselected.value[skill.id]) delete preselected.value[skill.id]
  else {
    if (Object.keys(preselected.value).length >= 50) return MessagePlugin.warning(t('settings.skills.center.batchHint'))
    skillsSelectionMode.value = 'selected'
    preselected.value[skill.id] = skill.bundle_sha256
  }
}
function syncSkillSelection(agent?: CustomAgent) {
  if (!agent || agent.id !== grantAgentId.value || agent.tenant_id !== authStore.effectiveTenantId || !agent.config) {
    skillSyncFailed.value = true
    return
  }
  const clean = !modalShell.isDirty()
  skillSyncFailed.value = false
  const mode = agent.config.skills_selection_mode ?? (agent.config.selected_skills?.length ? 'selected' : 'none')
  skillsSelectionMode.value = mode
  formData.value.config.skills_selection_mode = mode
  formData.value.config.selected_skills = [...(agent.config.selected_skills ?? [])]
  if (clean) modalShell.markClean()
}
let selectionSync = 0
async function syncEditorSkillSelection(agent?: CustomAgent) {
  const current = ++selectionSync
  skillSyncFailed.value = true
  if (!agent) return
  // The save path prunes against the local catalog. Refresh it before
  // releasing the draft, including skills just activated by a suite.
  await syncInstalledSkills(true, true)
  if (selectionSync === current && catalogReady.value) syncSkillSelection(agent)
}
async function refreshBindings() {
  const owner = grantAgentId.value
  if (owner && skillSyncFailed.value) {
    try {
      const agent = await getAgentById(owner)
      if (owner !== grantAgentId.value) return
      await syncEditorSkillSelection(agent.data)
      return
    } catch { return }
  }
  await syncInstalledSkills(true, true)
}
async function closeSkillAction() {
  showSkillAdd.value = false
  grantItem.value = null
  if (props.visible) await syncInstalledSkills(true)
}
let skillRequest = 0
watch([grantAgentId, () => props.visible, () => authStore.effectiveTenantId], () => {
  skillRequest++
  selectionSync++
  showGrantCopy.value = false
  showSkillCollections.value = false
  skillGrants.value = []
  preselected.value = {}
  pendingSkills.value = {}
  skillSyncFailed.value = false
  skillCatalog.value = []
  catalogReady.value = false
  showSkillAdd.value = false
  grantItem.value = null
}, { flush: 'sync' })
const canEnableSkills = computed(() =>
  hostOnly.value || hasPromptOption.value || hasSandboxSelected.value || namedSandboxConfigs().length === 1 || !!grantAgentId.value,
);
const canInstallSkills = computed(() => !props.readOnly && authStore.hasRole('admin') &&
  (!editorAgent.value?.tenant_id || editorAgent.value.tenant_id === authStore.effectiveTenantId));

const catalogSkillRows = computed<CatalogSkillRow[]>(() => {
  const sandboxId = skillTargetId.value
  const grants = new Map(skillGrants.value.map(row => [row.catalog_id, row]))
  return skillCatalog.value.map((item) => {
    const grant = grants.get(item.id)
    const inst = sandboxId
      ? (item.installations || []).find((row) => row.sandbox_config_id === sandboxId)
      : undefined
    const installStatus = inst?.status || ''
    const installEnabled = Boolean(inst?.enabled)
    const installed = Boolean(inst) && installStatus !== 'removed'
    const servedNote = inst ? servedPreviousText(t, inst) : ''
    const selectable = grant?.execution === 'prompt' || (installEnabled && (installStatus === 'ready' || Boolean(servedNote))
      && (!grant || grant.bundle_sha256 === inst?.bundle_sha256))
    const upgradable = Boolean(inst && installUpgradable(item, inst))
    return {
      ...item, grant, installed, selectable, installStatus, installEnabled,
      upgradable, installVersion: inst?.version || '', servedNote,
    }
  })
})

const showCatalogSkillList = computed(() =>
  (skillsSelectionMode.value !== 'none' || !!grantAgentId.value || (canInstallSkills.value && hasPromptOption.value))
  && (hasSandboxSelected.value || hasPromptOption.value || !!grantAgentId.value)
  && catalogSkillRows.value.length > 0,
)

const skillsSelectionHint = computed(() => {
  if (grantAgentId.value || skillCatalog.value.some(item => item.execution === 'prompt')) return t('settings.skills.center.scope')
  if (hostOnly.value) {
    if (skillsSelectionMode.value === 'all') return t('agent.editor.hostSkillsAllListHint')
    if (skillsSelectionMode.value === 'selected') return t('agent.editor.hostSelectSkillsDesc')
    return t('agent.editor.hostSkillsSelectionDesc')
  }
  if (skillsSelectionMode.value === 'all') return t('agent.editor.skillsAllListHint')
  if (skillsSelectionMode.value === 'selected') return t('agent.editor.selectSkillsDesc')
  return t('agent.editor.skillsSelectionDesc')
})

const catalogSkillGroups = computed(() => {
  const ready = catalogSkillRows.value.filter((skill) => skill.selectable)
  const pending = catalogSkillRows.value.filter((skill) => !skill.selectable)
  const groups: { key: 'ready' | 'pending'; label: string; skills: CatalogSkillRow[] }[] = []
  if (ready.length) {
    groups.push({
      key: 'ready',
      label: t('agent.editor.skillsGroupAvailable'),
      skills: ready,
    })
  }
  if (pending.length) {
    groups.push({
      key: 'pending',
      label: t('agent.editor.skillsGroupUnavailable'),
      skills: pending,
    })
  }
  return groups
})

function skillStatusHint(skill: CatalogSkillRow): string {
  if (canPreselect(skill)) return t('settings.skills.center.prompt')
  if (!skill.grant && skill.execution === 'prompt') return t('settings.skills.center.notGranted')
  if (!hasSandboxSelected.value) return t('settings.skills.center.sandboxHint')
  if (!skill.installed) return t('agent.editor.skillNotInstalled')
  if (skill.installStatus === 'installing') return t('settings.sandbox.skillStatusInstalling')
  if (skill.installStatus === 'failed') return t('settings.sandbox.skillStatusFailed')
  if (skill.installStatus === 'removing') return t('settings.sandbox.skillStatusRemoving')
  if (skill.installStatus === 'ready' && !skill.installEnabled) {
    return hostOnly.value ? t('agent.editor.hostSkillDisabled') : t('agent.editor.skillDisabledOnSandbox')
  }
  return t('agent.editor.skillNotReady')
}

function skillStatusIcon(skill: CatalogSkillRow): string {
  if (!skill.installed || skill.installStatus === 'failed') return 'download'
  if (skill.installStatus === 'installing' || skill.installStatus === 'removing') return 'refresh'
  if (skill.installStatus === 'ready' && !skill.installEnabled) return 'close-circle'
  return 'time'
}

function isSkillBusy(skill: CatalogSkillRow): boolean {
  return skill.installStatus === 'installing' || skill.installStatus === 'removing'
}

function canInstallSkillRow(skill: CatalogSkillRow): boolean {
  if (skill.execution === 'prompt') return false
  if (!canInstallSkills.value || !hasSandboxSelected.value) return false
  return !skill.installed || skill.installStatus === 'failed'
}

// Upgrading writes the sandbox image through the same admin-only catalog
// install, so it is offered, and even mentioned, only to those who can run it.
function canUpgradeSkillRow(skill: CatalogSkillRow): boolean {
  return canInstallSkills.value && hasSandboxSelected.value && skill.upgradable
}

// Installing the catalog version over what this sandbox has is an upgrade:
// over an outdated install, or over a failed upgrade whose previous version
// still runs. Only a skill the sandbox has never carried is a plain install.
function installsAnUpgrade(skill: CatalogSkillRow): boolean {
  return skill.upgradable || Boolean(skill.servedNote)
}

function skillUpgradeHint(skill: CatalogSkillRow): string {
  const versions = upgradeVersions(skill, { version: skill.installVersion })
  return versions
    ? t('settings.skills.upgradeFromTo', versions)
    : t('settings.skills.upgradeAvailable')
}

function namedSandboxConfigs(): SandboxConfigRecord[] {
  return chatResources.sandboxConfigs.filter((cfg) => isNamedSandboxBackend(cfg.sandbox_type))
}

function autoBindSoleSandbox() {
  if (!catalogReady.value || hasPromptOption.value || grantAgentId.value) return
  if (hostOnly.value) return
  if (skillsSelectionMode.value === 'none') return
  if (formData.value.config.sandbox_config_id) return
  const configs = namedSandboxConfigs()
  if (configs.length === 1) {
    formData.value.config.sandbox_config_id = configs[0].id
  }
}

function openSkillSettings() {
  if (!props.visible || !canInstallSkills.value) return
  const configId = skillTargetId.value
  const current = skillManagementGuard(configId)
  modalShell.requestClose(() => {
    if (current()) void router.push(toolboxLocation('skills', configId || undefined))
  })
}

const showSkillProgress = ref(false)
const skillProgressRecord = ref<SandboxConfigRecord | null>(null)
const skillProgressId = ref('')
const skillProgressTitle = ref('')
const skillProgressDesc = computed(() => {
  const record = skillProgressRecord.value
  if (!record) return ''
  return t('settings.skills.manageDrawerDesc', { name: record.name })
})

function sandboxRecordById(configId: string): SandboxConfigRecord | undefined {
  if (hostOnly.value && configId === HOST_SKILL_TARGET_ID) return hostSkillTargetRecord(t('settings.skills.hostTarget'))
  return chatResources.sandboxConfigs.find((cfg) => cfg.id === configId)
}

function installOnCurrentSandbox(skill: CatalogSkillRow, configId: string) {
  return (skill.installations || []).find((row) => row.sandbox_config_id === configId)
}

let skillScope = 0
let progressRequest = 0
function resetSkillManagement() {
  ++skillScope
  ++skillRequest
  installingCatalogId.value = ''
  showSkillProgress.value = false
  skillProgressRecord.value = null
  skillProgressId.value = ''
  skillProgressTitle.value = ''
}

// An editor or sandbox can change away and back while a request is in flight.
// Keep the visit counter separate from routine catalog refreshes.
function skillManagementGuard(configId: string) {
  const visit = editorInitializationGeneration
  const scope = skillScope
  return () => visit === editorInitializationGeneration && scope === skillScope &&
    props.visible && canInstallSkills.value && configId === skillTargetId.value
}

async function openSkillInstallProgress(skill: CatalogSkillRow) {
  const configId = skillTargetId.value
  const current = skillManagementGuard(configId)
  if (!current()) return
  const request = ++progressRequest
  if (!sandboxRecordById(configId)) return openSkillSettings()
  let inst = installOnCurrentSandbox(skill, configId)
  if (!inst?.skill_id) {
    await syncInstalledSkills(true)
    if (!current() || request !== progressRequest) return
    const latest = catalogSkillRows.value.find(row => row.id === skill.id)
    inst = latest ? installOnCurrentSandbox(latest, configId) : undefined
  }
  const record = sandboxRecordById(configId)
  if (!record) return
  if (!inst?.skill_id) return openSkillSettings()
  skillProgressRecord.value = record
  skillProgressId.value = inst.skill_id
  skillProgressTitle.value = skill.name
  showSkillProgress.value = true
}

function onSkillProgressUpdated() {
  if (props.visible && canInstallSkills.value && showSkillProgress.value &&
      skillProgressRecord.value?.id === skillTargetId.value) void syncInstalledSkills(true)
}

function pruneSelectedSkills(config = formData.value.config) {
  if (!catalogReady.value) return
  // A skill being upgraded is briefly not ready, and dropping it here would
  // silently unselect it for good once the agent is saved.
  const names = new Set(catalogSkillRows.value
    .filter((skill) => skill.selectable || (skill.installed && isSkillBusy(skill)) || skill.execution === 'prompt' || skill.grant)
    .map((skill) => skill.name))
  const selected: string[] = config.selected_skills || []
  const kept = selected.filter((name: string) => names.has(name))
  if (kept.length !== selected.length) {
    config.selected_skills = kept
  }
}

async function syncInstalledSkills(force = false, preserveSelection = false) {
  const generation = ++skillRequest
  const owner = grantAgentId.value
  autoBindSoleSandbox()
  const configId = skillTargetId.value
  // The editor only edits this workspace's agents, so the sandbox config is
  // local and needs no source-workspace scope.
  try {
    await editorResources.ensureSkills(configId, undefined, force)
    if (generation !== skillRequest) return
    const [_, rows] = await Promise.all([editorResources.ensureSkillCatalog(force), owner ? listAgentSkillGrants(owner) : null])
    if (generation !== skillRequest) return
    skillGrants.value = (rows?.data ?? []).filter(row => row.agent_id === owner)
    for (const row of skillGrants.value) {
      if (row.selected) delete pendingSkills.value[row.catalog_id]
    }
    skillCatalog.value = [...editorResources.skillCatalog]
    catalogReady.value = true
    autoBindSoleSandbox()
  } catch {
    if (generation !== skillRequest) return
    catalogReady.value = false
    if (props.visible) MessagePlugin.warning(t('agentEditor.partialLoad'))
  }
  if (!preserveSelection) pruneSelectedSkills()
}

async function installCatalogToCurrent(skill: CatalogSkillRow) {
  const configId = skillTargetId.value
  const current = skillManagementGuard(configId)
  if (!current() || !sandboxRecordById(configId) || installingCatalogId.value ||
      (!canInstallSkillRow(skill) && !canUpgradeSkillRow(skill))) return
  installingCatalogId.value = skill.id
  const upgrading = installsAnUpgrade(skill)
  try {
    const res = await installSkillCatalog(skill.id, [configId])
    if (!current()) return
    const failed = Object.keys(res?.data?.errors || {}).length
    if (failed > 0) {
      MessagePlugin.warning(t('settings.skills.installPartial', { failed }))
    } else {
      MessagePlugin.success(t(upgrading ? 'settings.skills.upgradeAccepted' : 'settings.skills.installAccepted'))
    }
    await syncInstalledSkills(true)
  } catch (e: any) {
    if (current()) MessagePlugin.error(e?.message || t('settings.sandbox.skillUploadFailed'))
  } finally {
    if (current()) installingCatalogId.value = ''
  }
}
// 空间内的具名沙箱后端配置。始终包含当前已选中的那份，即使它已被删除——
// 否则下拉会静默显示为“不启用沙箱”，看不出该智能体其实指着一份不存在的配置。
const sandboxConfigOptions = computed(() => {
  const configs = chatResources.sandboxConfigs.filter((cfg) => isNamedSandboxBackend(cfg.sandbox_type));
  const selected = formData.value.config.sandbox_config_id;
  if (!selected || configs.some((cfg) => cfg.id === selected)) return configs;
  return [
    ...configs,
    { id: selected, name: t('agent.editor.sandboxBackendMissing'), sandbox_type: '' } as SandboxConfigRecord,
  ];
});
const backendLabel = (type: string) =>
  type ? t(`settings.sandbox.backends.${type}`) : t('common.error');

function sandboxTargetLine(cfg: SandboxConfigRecord): string {
  if (cfg.sandbox_type === 'docker') {
    return cfg.config?.docker?.image?.trim() || ''
  }
  const remote = cfg.config?.e2b || cfg.config?.cube
  const raw = remote?.api_url?.trim() || ''
  if (!raw) return ''
  try {
    return new URL(raw).host
  } catch {
    return raw
  }
}

const selectedSandboxSummary = computed(() => {
  const id = formData.value.config.sandbox_config_id
  const cfg = sandboxConfigOptions.value.find((item) => item.id === id)
  if (!cfg?.sandbox_type) return ''
  const parts = [backendLabel(cfg.sandbox_type), sandboxTargetLine(cfg)]
  const desc = cfg.description?.trim()
  if (desc) parts.push(desc)
  return parts.filter(Boolean).join(' · ')
})
// 存储引擎可用状态（用于图片存储 provider 选择）
const storageEngineStatus = ref<StorageEngineStatusItem[]>([]);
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

// 系统默认配置（用于内置智能体显示默认提示词）
// Agent (smart-reasoning) 模式的默认系统提示词。直接从 prompt-templates
// 的 agent_system_prompt 数组里挑 mode==='rag' && default 的那条得到，
// 与后端 agent.GetProgressiveRAGSystemPrompt 是同一份数据源。
const defaultAgentSystemPrompt = ref('');
const defaultNormalSystemPrompt = ref('');  // 普通模式默认系统提示词（来自 prompt-templates 的 default 项）
const defaultContextTemplate = ref('');
const defaultRewritePromptSystem = ref('');
const defaultRewritePromptUser = ref('');
const defaultFallbackPrompt = ref('');
const defaultFallbackResponse = ref('');
// 默认检索参数
const defaultEmbeddingTopK = ref(10);
const defaultKeywordThreshold = ref(0.3);
const defaultVectorThreshold = ref(0.5);
const defaultRerankTopK = ref(5);
const defaultRerankThreshold = ref(0.5);
const defaultQuickAnswerMaxCompletionTokens = 2048;
const defaultSmartReasoningMaxCompletionTokens = 24576;
const defaultSandboxWriteMaxCompletionTokens = 24576;
const defaultTemperature = ref(0.7);

const defaultMaxCompletionTokensFor = (mode: string, sandboxConfigId?: string) => {
  if (mode === 'smart-reasoning') {
    return sandboxConfigId
      ? defaultSandboxWriteMaxCompletionTokens
      : defaultSmartReasoningMaxCompletionTokens;
  }
  return defaultQuickAnswerMaxCompletionTokens;
};

// 知识库相关工具列表（用于 watch(hasKnowledgeBase) 从"无"变"有"时 seed 默认工具）
const knowledgeBaseTools = ['search_knowledge', 'read_document', 'list_documents'];

// Wiki 读取类工具（用于 watch(agentMode) 切到 smart-reasoning 时 seed 默认工具）
const wikiReadTools = ['wiki_search', 'wiki_read_page', 'read_document', 'wiki_flag_issue'];

// 初始化标志，防止初始化时触发 watch 自动添加工具
const isInitializing = ref(false);

// 知识库选择模式：all=全部, selected=指定, none=不使用
const kbSelectionMode = ref<'all' | 'selected' | 'none'>('none');

// MCP 服务选择模式：all=全部, selected=指定, none=不使用
const mcpSelectionMode = ref<'all' | 'selected' | 'none'>('none');

// 可选工具来自后端工具目录（GET /api/v1/agents/tools）：工具本身、分组、danger 标记
// 和知识库能力要求都以后端为准，前端不再维护工具清单。这里只提供翻译文案；
// 没有翻译的工具（例如后端新增的工具）直接使用目录里的名称和描述，不会被隐藏。
const agentToolCatalog = ref<AgentToolCatalog | null>(null);
// 打开编辑器时已保存的 allowed_tools，用来在取消勾选后继续展示目录之外的保存值。
const storedToolNames = ref<string[]>([]);
// allowed_tools 未设置（null）表示使用后端默认工具，空列表表示不使用内置工具。
// 加载时无法显式写入默认工具（工具目录不可用，或不是智能推理模式）时保持未设置，
// 列表未被修改则保存时原样发送 null。
const keepAllowedToolsUnset = ref(false);
const toolTexts = computed<Record<string, ToolText>>(() => ({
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
}));

// 工具分组元信息
const toolGroups = computed(() => [
  { key: 'base', label: t('agentEditor.tools.groupBase') },
  { key: 'source', label: t('datasource.source.readonly') },
  { key: 'rag', label: t('agentEditor.tools.groupRag') },
  { key: 'wiki_read', label: t('agentEditor.tools.groupWikiRead') },
  { key: 'wiki_edit', label: t('agentEditor.tools.groupWikiEdit') },
  { key: 'wiki_issue', label: t('agentEditor.tools.groupWikiIssue') },
  { key: 'data', label: t('agentEditor.tools.groupData') },
]);

// 知识库分组：我的 vs 共享的
const myKbOptions = computed(() => kbOptions.value.filter(kb => !kb.shared));
const sharedKbOptions = computed(() => kbOptions.value.filter(kb => kb.shared));

// 根据知识库配置动态计算是否有知识库能力
const hasKnowledgeBase = computed(() => {
  return kbSelectionMode.value !== 'none';
});

const showRerankModelField = computed(() => {
  if (!isAgentMode.value) return hasKnowledgeBase.value;
  return needsRerankModel.value;
});

// 当前配置下进入到智能体作用域的知识库列表
// 注意：用户可能选了 knowledge_bases（按库级），也可能选了 knowledge_ids（按文档级）
// 这里仅用于 UI 上的工具可用性判定，按库级来计算
const kbsInScope = computed(() => {
  if (kbSelectionMode.value === 'none') return [];
  if (kbSelectionMode.value === 'all') return kbOptions.value;
  const selectedIds = formData.value.config.knowledge_bases || [];
  return kbOptions.value.filter(kb => selectedIds.includes(kb.value));
});

// 是否存在至少一个启用了 RAG 能力的知识库（向量 or 关键词）
const hasRagKnowledgeBase = computed(() => {
  return kbsInScope.value.some(kb => kb.ragEnabled);
});

// 是否存在至少一个启用了 Wiki 能力的知识库
const hasWikiKnowledgeBase = computed(() => {
  return kbsInScope.value.some(kb => kb.wikiEnabled);
});

// 作用域内 RAG/Wiki 知识库数量（用于顶部状态栏）
const ragKbCount = computed(() => kbsInScope.value.filter(kb => kb.ragEnabled).length);
const wikiKbCount = computed(() => kbsInScope.value.filter(kb => kb.wikiEnabled).length);

// 检测选择的知识库中是否包含 FAQ 类型
const hasFaqKnowledgeBase = computed(() => {
  if (kbSelectionMode.value === 'none') return false;
  if (kbSelectionMode.value === 'all') {
    // 全部知识库模式，检查是否有任何 FAQ 类型的知识库
    return kbOptions.value.some(kb => kb.type === 'faq');
  }
  // 指定知识库模式，检查选中的知识库中是否有 FAQ 类型
  const selectedKbIds = formData.value.config.knowledge_bases || [];
  return kbOptions.value.some(kb => selectedKbIds.includes(kb.value) && kb.type === 'faq');
});

// 把"作用域内 KB 能力"聚合成一个 ScopeCapabilities 对象，交给
// `evaluateToolRequirement` 统一判定；UI 上的所有可用性提示都应出自此处。
const scopeCapabilities = computed<ScopeCapabilities>(() => {
  const scope: ScopeCapabilities = { vector: false, keyword: false, wiki: false, graph: false, faq: false };
  for (const kb of kbsInScope.value) {
    const caps = kb.capabilities;
    if (caps) {
      if (caps.vector) scope.vector = true;
      if (caps.keyword) scope.keyword = true;
      if (caps.wiki) scope.wiki = true;
      if (caps.graph) scope.graph = true;
      if (caps.faq) scope.faq = true;
    } else {
      // 向后兼容：capabilities 尚未加载时，退回到 ragEnabled/wikiEnabled 推断
      if (kb.ragEnabled) { scope.vector = true; scope.keyword = true; }
      if (kb.wikiEnabled) scope.wiki = true;
      if (kb.type === 'faq') scope.faq = true;
    }
  }
  return scope;
});

// 把 evaluateToolRequirement 返回的 missKind 映射到 i18n 文案。
// 新增的 needsGraph / needsFaq 暂时复用 requiresRagKb 文案（"需要 RAG 知识库"），
// 后续可按需增加独立的 i18n 键。
const missKindToReason = (kind: RequirementMissKind): string | undefined => {
  switch (kind) {
    case 'needsKb': return t('agentEditor.tools.requiresKb');
    case 'needsWiki': return t('agentEditor.tools.requiresWikiKb');
    case 'needsRag':
    case 'needsGraph':
    case 'needsFaq': return t('agentEditor.tools.requiresRagKb');
    case 'none':
    default: return undefined;
  }
};

// 保存时的 allowed_tools：保持未设置的列表在未被修改时以 null 发送。
const allowedToolsToSave = (): string[] | null =>
  allowedToolsForSave(formData.value.config.allowed_tools || [], keepAllowedToolsUnset.value);

// 能力不满足时只禁止新勾选；已勾选的工具保持可点击，以便取消勾选（并显示原因）。
const availableTools = computed(() => {
  const options = buildToolOptions(
    agentToolCatalog.value,
    formData.value.config.allowed_tools || [],
    scopeCapabilities.value,
    hasKnowledgeBase.value,
    (name) => toolTexts.value[name],
  );
  return options.map(tool => ({
    ...tool,
    disabledReason: tool.unmet ? missKindToReason(tool.missKind) : undefined,
  }));
});

// 已保存但目录未提供的工具：开关控制的工具或无法识别的名称。
// 勾选状态展示出来以便移除，取消勾选后不能再勾回。
const storedExtras = computed(() => storedExtraTools(
  agentToolCatalog.value,
  [...storedToolNames.value, ...(formData.value.config.allowed_tools || [])],
  formData.value.config.allowed_tools || [],
));

// 按分组切片后的工具列表，用于模板分组渲染
const groupedAvailableTools = computed(() => {
  const map: Record<string, typeof availableTools.value> = {};
  for (const tool of availableTools.value) {
    const g = tool.group || 'base';
    if (!map[g]) map[g] = [];
    map[g].push(tool);
  }
  // 后端新增的分组没有文案时以分组名显示，不隐藏其中的工具
  const known = new Set(toolGroups.value.map(g => g.key));
  const extraGroups = Object.keys(map)
    .filter(key => !known.has(key))
    .map(key => ({ key, label: key }));
  return [...toolGroups.value, ...extraGroups]
    .map(g => ({
      ...g,
      tools: map[g.key] || [],
    }))
    .filter(g => g.tools.length > 0);
});

// ==================== 有效工具预览 ====================
// 最终运行时智能体实际能使用的工具集合（仅做预览展示），与运行时注册规则一致：
//   1) allowed_tools 未设置（null）时，运行时使用目录中的默认工具（default_tools），
//      空列表则不注册任何内置工具；
//   2) 勾选但缺失对应能力（无 KB / 无 Wiki 能力 KB）的工具不会生效，灰显展示；
//   3) 目录之外的保存值（开关控制的工具、无法识别的名称）自身不会注册任何工具；
//   4) 无论是否勾选，web_search / web_fetch 随 web_search_enabled 出现。
const effectiveSelection = computed(() => effectiveToolSelection(
  agentToolCatalog.value,
  allowedToolsToSave(),
  scopeCapabilities.value,
  hasKnowledgeBase.value,
));
const effectiveTools = computed(() => {
  const active = new Set(effectiveSelection.value.names);
  const inactive = new Set(effectiveSelection.value.inactive);
  const items: Array<{ value: string; label: string; reason?: string; active: boolean }> = [];
  // 按工具目录顺序展示
  for (const tool of availableTools.value) {
    if (active.has(tool.value)) {
      items.push({ value: tool.value, label: tool.label, active: true });
    } else if (inactive.has(tool.value)) {
      items.push({ value: tool.value, label: tool.label, active: false, reason: tool.disabledReason });
    }
  }
  if (formData.value.config.web_search_enabled) {
    items.push({ value: 'web_search', label: t('agentEditor.tools.webSearch'), active: true });
    items.push({ value: 'web_fetch', label: t('agentEditor.tools.webFetch'), active: true });
  }
  return items;
});

// 勾选了但当前配置下无法生效的工具数量（用于顶部状态提示）
const inactiveToolCount = computed(() => effectiveTools.value.filter(i => !i.active).length);

// 可用文件类型列表
const availableFileTypes = [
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

// 占位符相关 - 从 API 获取
const placeholderData = ref<{
  system_prompt: PlaceholderDefinition[];
  agent_system_prompt: PlaceholderDefinition[];
  context_template: PlaceholderDefinition[];
  rewrite_system_prompt: PlaceholderDefinition[];
  rewrite_prompt: PlaceholderDefinition[];
  fallback_prompt: PlaceholderDefinition[];
}>({
  system_prompt: [],
  agent_system_prompt: [],
  context_template: [],
  rewrite_system_prompt: [],
  rewrite_prompt: [],
  fallback_prompt: [],
});

// 系统提示词占位符（根据模式动态选择）
const availablePlaceholders = computed(() => {
  return isAgentMode.value ? placeholderData.value.agent_system_prompt : placeholderData.value.system_prompt;
});

// 上下文模板占位符
const contextTemplatePlaceholders = computed(() => placeholderData.value.context_template);

// 改写系统提示词占位符
const rewriteSystemPlaceholders = computed(() => placeholderData.value.rewrite_system_prompt);

// 改写用户提示词占位符
const rewritePlaceholders = computed(() => placeholderData.value.rewrite_prompt);

// 兜底提示词占位符
const fallbackPlaceholders = computed(() => placeholderData.value.fallback_prompt);

const promptTextareaRef = ref<{ $el: HTMLElement } | null>(null);
const showPlaceholderPopup = ref(false);
const selectedPlaceholderIndex = ref(0);
const placeholderPrefix = ref('');
const popupStyle = ref({ top: '0px', left: '0px' });
let placeholderPopupTimer: any = null;

// 上下文模板占位符相关
const contextTemplateTextareaRef = ref<{ $el: HTMLElement } | null>(null);
const showContextPlaceholderPopup = ref(false);
const selectedContextPlaceholderIndex = ref(0);
const contextPlaceholderPrefix = ref('');
const contextPopupStyle = ref({ top: '0px', left: '0px' });
let contextPlaceholderPopupTimer: any = null;

// 意图提示词编辑相关
const selectedIntent = ref('');
const intentPromptTextareaRef = ref<{ $el: HTMLElement } | null>(null);

// 通用占位符弹出相关（用于改写提示词和兜底提示词）
const intentPromptPopup = ref<PlaceholderPopupState>({
  show: false, selectedIndex: 0, prefix: '', style: { top: '0px', left: '0px' }, timer: null, fieldKey: 'intent_prompt', placeholders: []
});

const rewriteSystemPopup = ref<PlaceholderPopupState>({
  show: false, selectedIndex: 0, prefix: '', style: { top: '0px', left: '0px' }, timer: null, fieldKey: 'rewrite_prompt_system', placeholders: []
});
const rewriteUserPopup = ref<PlaceholderPopupState>({
  show: false, selectedIndex: 0, prefix: '', style: { top: '0px', left: '0px' }, timer: null, fieldKey: 'rewrite_prompt_user', placeholders: []
});
const fallbackPromptPopup = ref<PlaceholderPopupState>({
  show: false, selectedIndex: 0, prefix: '', style: { top: '0px', left: '0px' }, timer: null, fieldKey: 'fallback_prompt', placeholders: []
});

const rewriteSystemTextareaRef = ref<{ $el: HTMLElement } | null>(null);
const rewriteUserTextareaRef = ref<{ $el: HTMLElement } | null>(null);
const fallbackPromptTextareaRef = ref<{ $el: HTMLElement } | null>(null);

const navItems = computed(() => {
  const items: { key: string; icon: string; label: string; badge?: number }[] = [
    { key: 'basic', icon: 'info-circle', label: t('agent.editor.basicInfo') },
    { key: 'prompts', icon: 'file-paste', label: t('agent.editor.promptsConfig'), badge: promptNavItems.value.length > 1 ? promptNavItems.value.length : undefined },
    { key: 'model', icon: 'control-platform', label: t('agent.editor.modelConfig') },
    { key: 'suggestions', icon: 'help-circle', label: t('agentEditor.questionSuggestions.navLabel') },
  ];
  // 多轮对话（两种模式都需要：Agent 模式在这里说明历史自动管理、保留检索结果）
  items.push({ key: 'conversation', icon: 'chat', label: t('agent.editor.conversationSettings') });
  // 知识库与检索
  items.push({ key: 'knowledge', icon: 'folder', label: t('agent.editor.knowledgeConfig') });
  // 检索策略只作用于普通模式的问答流程；Agent 模式的检索工具不读这些设置，
  // 显示出来只会让用户调了参数却没有任何效果。
  if (hasKnowledgeBase.value && !isAgentMode.value) {
    items.push({ key: 'retrieval', icon: 'search', label: t('agent.editor.retrievalStrategy') });
  }
  items.push({ key: 'websearch', icon: 'internet', label: t('agent.editor.webSearchConfig') });
  items.push({ key: 'multimodal', icon: 'attach', label: t('agentEditor.imageUpload.navLabel') });
  // Agent 模式能力
  if (isAgentMode.value) {
    items.push({ key: 'tools', icon: 'tools', label: t('agent.editor.toolsConfig') });
    items.push({ key: 'mcp', icon: 'server', label: t('agentEditor.mcp.label') });
    items.push({ key: 'skills', icon: SKILL_ICON, label: t('agent.editor.skillsConfig') });
  }
  if (showTeamSettings.value || showRoleSettings.value || expertOwner.value) {
    items.push({ key: 'collaboration', icon: 'usergroup', label: t('agentEditor.roles.title') });
  }
  // 发布（仅编辑模式）
  if (editorMode.value === 'edit' && editorAgent.value?.id && !editorAgent.value?.is_builtin && !authStore.isLiteMode) {
    items.push({ key: 'share', icon: 'share', label: t('knowledgeEditor.sidebar.share') });
  }
  return items;
});

// 左侧导航分组（参考「头像-设置」的分组方式）
const navGroups = computed(() => {
  const itemMap = new Map(navItems.value.map((item) => [item.key, item]));
  const pickItems = (keys: string[]) =>
    keys.map((key) => itemMap.get(key)).filter(Boolean) as typeof navItems.value;
  return [
    {
      key: 'basic',
      label: t('agentEditor.navGroups.basic'),
      items: pickItems(['basic', 'prompts', 'model', 'conversation', 'suggestions']),
    },
    {
      key: 'knowledge',
      label: t('agentEditor.navGroups.knowledge'),
      items: pickItems(['knowledge', 'retrieval', 'websearch']),
    },
    {
      key: 'capability',
      label: t('agentEditor.navGroups.capability'),
      items: pickItems(['multimodal', 'tools', 'mcp', 'skills']),
    },
    {
      key: 'integration',
      label: t('agentEditor.navGroups.integration'),
      items: pickItems(['collaboration', 'share']),
    },
  ].filter((group) => group.items.length > 0);
});

// 初始数据
const defaultFormData = {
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
    agent_type: 'rag-qa' as AgentType,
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
  }
};

const formData = ref<AgentEditorDraft>(JSON.parse(JSON.stringify(defaultFormData)));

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
  if (props.mode !== 'create' || !formData.value) return
  const chatModelId = selectInitialModelId(allModels.value, 'KnowledgeQA')
  const rerankModelId = selectInitialModelId(allModels.value, 'Rerank')
  const vlmModelId = selectInitialModelId(allModels.value, 'VLLM')
  const asrModelId = selectInitialModelId(allModels.value, 'ASR')
  if (!formData.value.config.model_id && chatModelId) {
    formData.value.config.model_id = chatModelId
  }
  if (!formData.value.config.rerank_model_id && rerankModelId) {
    formData.value.config.rerank_model_id = rerankModelId
  }
  if (!formData.value.config.vlm_model_id && vlmModelId) {
    formData.value.config.vlm_model_id = vlmModelId
  }
  if (!formData.value.config.asr_model_id && asrModelId) {
    formData.value.config.asr_model_id = asrModelId
  }
}

const agentMode = computed({
  get: () => formData.value.config.agent_mode,
  set: (val: 'quick-answer' | 'smart-reasoning') => { formData.value.config.agent_mode = val; }
});

const isAgentMode = computed(() => agentMode.value === 'smart-reasoning');

const showTeamSettings = computed(() => {
  if (!props.visible || props.readOnly || editorInitializing.value || !isAgentMode.value || !teamScope(authStore)) return false;
  if (editorMode.value === 'create') return authStore.hasRole('contributor');
  const agent = editorAgent.value;
  return !!agent && isTeamAgent(agent, authStore.effectiveTenantId, agentMode.value) && canEditTeam(agent, authStore);
});

// Role flags are editable on local custom agents only. An inherited permission
// must remain absent when the user edits a different field.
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

const currentIntentTemplate = computed(() =>
  intentPromptTemplates.value.find((template) => template.id === selectedIntent.value),
);

const currentIntentTemplateDesc = computed(() =>
  currentIntentTemplate.value?.description || '',
);

const isIntentCustomized = (intentId: string) => {
  const overrides = formData.value.config.intent_prompts || {};
  const override = overrides[intentId];
  if (!override?.trim()) return false;
  const template = intentPromptTemplates.value.find((item) => item.id === intentId);
  return override.trim() !== (template?.content || '').trim();
};

const activePromptAnchor = ref('system');

const hasAnyIntentCustomized = computed(() =>
  intentPromptTemplates.value.some((item) => isIntentCustomized(item.id)),
);

// Agent 模式下本组只剩「保留轮数」（以及有知识库时的检索保留），
// 默认文案里的「问题改写」并不展示，故按模式分开。
const conversationSectionDesc = computed(() =>
  isAgentMode.value
    ? t('agentEditor.desc.conversationSectionAgent')
    : t('agentEditor.desc.conversationSection'),
);

const showRewritePrompts = computed(() =>
  !isAgentMode.value
  && formData.value.config.multi_turn_enabled
  && formData.value.config.enable_rewrite,
);

const promptNavItems = computed(() => {
  type PromptNavItem = { key: string; label: string; customized?: boolean };
  const items: PromptNavItem[] = [
    {
      key: 'system',
      label: t('agentEditor.promptNav.system'),
      customized: !!formData.value.config.system_prompt?.trim(),
    },
  ];
  if (!isAgentMode.value) {
    items.push({
      key: 'context',
      label: t('agentEditor.promptNav.context'),
      customized: !!formData.value.config.context_template?.trim(),
    });
    items.push({
      key: 'intent',
      label: t('agentEditor.promptNav.intent'),
      customized: hasAnyIntentCustomized.value,
    });
    if (showRewritePrompts.value) {
      items.push(
        {
          key: 'rewrite-system',
          label: t('agentEditor.promptNav.rewriteSystem'),
          customized: !!formData.value.config.rewrite_prompt_system?.trim(),
        },
        {
          key: 'rewrite-user',
          label: t('agentEditor.promptNav.rewriteUser'),
          customized: !!formData.value.config.rewrite_prompt_user?.trim(),
        },
      );
    }
    if (hasKnowledgeBase.value) {
      items.push({
        key: 'fallback',
        label: t('agentEditor.promptNav.fallback'),
      });
    }
  }
  return items;
});

const syncActivePromptAnchor = () => {
  const items = promptNavItems.value;
  if (!items.length) return;
  if (!items.some((item) => item.key === activePromptAnchor.value)) {
    activePromptAnchor.value = items[0].key;
  }
};

watch(promptNavItems, syncActivePromptAnchor);

watch(currentSection, (section) => {
  if (section === 'prompts') {
    syncActivePromptAnchor();
  }
});

const agentIMChannelCount = ref(0);
const agentEmbedChannelCount = ref(0);

async function loadAgentIntegrationCounts(agentId: string) {
  const generation = editorInitializationGeneration;
  const current = () => props.visible && generation === editorInitializationGeneration && editorAgent.value?.id === agentId;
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
  const generation = editorInitializationGeneration;
  modalShell.requestClose(() => {
    if (generation !== editorInitializationGeneration) return;
    void router.push({ path: '/platform/settings', query: { section: integrationSectionKey(tab), agentId } });
  });
}

const filteredIntentPlaceholders = computed(() => {
  if (!intentPromptPopup.value.prefix) {
    return placeholderData.value.system_prompt;
  }
  const prefix = intentPromptPopup.value.prefix.toLowerCase();
  return placeholderData.value.system_prompt.filter(p => p.name.toLowerCase().startsWith(prefix));
});

// Keep empty edits in the draft. Only the explicit reset and serialization
// restore inherited defaults, so clearing the textarea never refills it.
const intentEditorValue = computed({
  get: (): string => {
    const key = selectedIntent.value;
    return key ? formData.value.config.intent_prompts?.[key] ?? currentIntentTemplate.value?.content ?? '' : '';
  },
  set: (value: string) => {
    const key = selectedIntent.value;
    if (!key || props.readOnly) return;
    formData.value.config.intent_prompts = { ...formData.value.config.intent_prompts, [key]: value };
  },
});

watch(selectedIntent, () => {
  intentPromptPopup.value.show = false;
  intentPromptPopup.value.prefix = '';
});

watch(intentPromptTemplates, templates => {
  if (!templates.some(item => item.id === selectedIntent.value)) selectedIntent.value = templates[0]?.id ?? '';
}, { immediate: true });

const resetCurrentIntentPrompt = () => {
  const key = selectedIntent.value;
  if (props.readOnly || !key || !formData.value.config.intent_prompts) return;
  delete formData.value.config.intent_prompts[key];
  if (!Object.keys(formData.value.config.intent_prompts).length) delete formData.value.config.intent_prompts;
};

// ============================================================================
// 智能体类型预设（仅 smart-reasoning 模式下可见）
// 选择类型后自动填充 system_prompt_id / allowed_tools 等；
// 选择 "custom" 或没有匹配预设时不做任何覆盖。
// ============================================================================

const agentType = computed({
  get: () => (formData.value.config.agent_type as AgentType) || 'custom',
  set: (val: AgentType) => { formData.value.config.agent_type = val; },
});

// 当前激活的预设对象（用于 KB 过滤 / UI 徽章）
const activeAgentTypePreset = computed<AgentTypePreset | null>(() => {
  if (!isAgentMode.value) return null;
  const id = agentType.value;
  if (!id || id === 'custom') return null;
  return agentTypePresets.value.find(p => p.id === id) || null;
});

// 根据当前 locale 挑选 i18n 标签
const agentTypePresetLabel = (p: AgentTypePreset): string => {
  const locale = i18nLocale.value || 'default';
  return p.i18n?.[locale]?.label || p.i18n?.default?.label || p.id;
};
const agentTypePresetDescription = (p: AgentTypePreset): string => {
  const locale = i18nLocale.value || 'default';
  return p.i18n?.[locale]?.description || p.i18n?.default?.description || '';
};

// t-select 的 options 数据：label 给 TDesign 自己（用于选中态显示），desc 走自定义 option slot
const agentTypeSelectOptions = computed(() => {
  return agentTypePresets.value.map(p => ({
    value: p.id,
    label: agentTypePresetLabel(p),
    desc: agentTypePresetDescription(p),
  }));
});

// 为每个预设生成"我的 <label>"的默认名称，让用户可以一键保存
// custom 类型默认名为空（让用户自己想）
const getPresetDefaultName = (preset: AgentTypePreset | null): string => {
  if (!preset || preset.id === 'custom') return '';
  return t('agentEditor.agentType.defaultNamePattern', { label: agentTypePresetLabel(preset) });
};
const getPresetDefaultDescription = (preset: AgentTypePreset | null): string => {
  if (!preset) return '';
  return agentTypePresetDescription(preset);
};

// 判断当前名称/描述是否由系统自动填入（任一预设的默认值 或 空）
// 用于在切换类型时只覆盖"未被用户手动编辑"的值，避免覆盖用户输入
const isNameSystemGenerated = (name: string): boolean => {
  if (!name) return true;
  return agentTypePresets.value.some(p => getPresetDefaultName(p) === name);
};
const isDescriptionSystemGenerated = (desc: string): boolean => {
  if (!desc) return true;
  return agentTypePresets.value.some(p => getPresetDefaultDescription(p) === desc);
};

// 按预设 id 返回面向用户的不兼容原因文案。
// 不要直接把 "vector / keyword / wiki" 这些底层 capability 名回传给用户 —
// 用户不关心技术实现，只想知道"为什么我这个知识库不能用"。
const presetKbMismatchKeyMap: Record<string, string> = {
  'rag-qa': 'ragQa',
  'wiki-qa': 'wikiQa',
  'hybrid-rag-wiki': 'hybridRagWiki',
  'data-analysis': 'dataAnalysis',
};
const presetKbMismatchReason = (preset: AgentTypePreset): string => {
  const subKey = presetKbMismatchKeyMap[preset.id];
  if (subKey) return t(`agentEditor.agentType.kbMismatch.${subKey}`);
  return t('agentEditor.agentType.kbMismatch.generic');
};

// 计算预设的"有效 KB 过滤器"：工具推导 + YAML 增量叠加。
//
// 设计原则：
//   - 工具 → any_of（"KB 至少要能被其中一个工具用得上"）由
//     `deriveKbFilterFromTools` 自动算出；
//   - YAML 里的 `kb_filter` 只负责**工具推不出来**的业务规则（如
//     data-analysis 的 `none_of: ["faq"]`），作为增量合并，而不是整体覆盖；
//   - `all_of` / `none_of` 直接从 YAML 继承（工具不表达这类约束）。
//
// 这样 rag-qa / wiki-qa / hybrid 在 YAML 里彻底不写 `kb_filter`，
// data-analysis 只需声明额外的 `none_of`，"工具→能力"的映射只在
// `@/utils/tool-capabilities` 维护一份。
const effectiveKbFilter = (preset: AgentTypePreset | null): AgentTypeKBFilter | null => {
  if (!preset) return null;
  const derived = deriveKbFilterFromTools(preset.config?.allowed_tools || []);
  const yaml = preset.kb_filter;

  // YAML 提供 any_of 时整体覆盖推导（给显式控制留口子）；否则用推导的
  const anyOf = (yaml?.any_of && yaml.any_of.length > 0) ? yaml.any_of : (derived?.any_of ?? []);
  const allOf = yaml?.all_of ?? [];
  const noneOf = yaml?.none_of ?? [];
  if (anyOf.length === 0 && allOf.length === 0 && noneOf.length === 0) return null;
  return { any_of: anyOf, all_of: allOf, none_of: noneOf };
};

// 评估单个 KB 是否满足给定预设的 kb_filter
const kbSatisfiesPresetFilter = (kb: { capabilities?: KBCapabilities; ragEnabled?: boolean; wikiEnabled?: boolean; type?: string }, preset: AgentTypePreset | null): { ok: boolean; reason: string } => {
  const filter = effectiveKbFilter(preset);
  if (!preset || !filter) return { ok: true, reason: '' };
  const caps = kb.capabilities || {
    vector: !!kb.ragEnabled,
    keyword: !!kb.ragEnabled,
    wiki: !!kb.wikiEnabled,
    graph: false,
    faq: kb.type === 'faq',
  };
  const has = (name: string): boolean => {
    switch (name) {
      case 'vector': return !!caps.vector;
      case 'keyword': return !!caps.keyword;
      case 'wiki': return !!caps.wiki;
      case 'graph': return !!caps.graph;
      case 'faq': return !!caps.faq;
      default: return false;
    }
  };
  const reason = presetKbMismatchReason(preset);
  if (filter.all_of && filter.all_of.length > 0) {
    for (const n of filter.all_of) {
      if (!has(n)) return { ok: false, reason };
    }
  }
  if (filter.any_of && filter.any_of.length > 0) {
    if (!filter.any_of.some(n => has(n))) {
      return { ok: false, reason };
    }
  }
  if (filter.none_of && filter.none_of.length > 0) {
    for (const n of filter.none_of) {
      if (has(n)) return { ok: false, reason };
    }
  }
  return { ok: true, reason: '' };
};

// "快速问答 / RAG 模式"对 KB 的隐式要求：必须有 vector 或 keyword 索引。
// 这里跟 `activeAgentTypePreset` 解耦——quick-answer 没有 agent_type，
// 所以预设链路恒为 null，但 wiki-only KB 在 RAG 模式下检索结果永远为空，
// 必须在 UI 上 disable + 提示，避免用户白选。
const kbSatisfiesQuickAnswerMode = (kb: { capabilities?: KBCapabilities; ragEnabled?: boolean }): { ok: boolean; reason: string } => {
  if (agentMode.value !== 'quick-answer') return { ok: true, reason: '' };
  const hasRag = kb.capabilities
    ? (!!kb.capabilities.vector || !!kb.capabilities.keyword)
    : !!kb.ragEnabled;
  if (hasRag) return { ok: true, reason: '' };
  return { ok: false, reason: t('agentEditor.agentType.kbMismatch.quickAnswer') };
};

// KB 过滤后的选项（用于"指定知识库"下拉）— 不满足的仍保留但标记 disabled + tooltip
const filteredKbOptionsForPreset = computed(() => {
  const preset = activeAgentTypePreset.value;
  return kbOptions.value.map(kb => {
    const presetResult = kbSatisfiesPresetFilter(kb, preset);
    const modeResult = kbSatisfiesQuickAnswerMode(kb);
    const ok = presetResult.ok && modeResult.ok;
    const reason = !presetResult.ok ? presetResult.reason : (!modeResult.ok ? modeResult.reason : '');
    return { ...kb, disabled: !ok, disabledReason: reason };
  });
});
const filteredMyKbOptions = computed(() => filteredKbOptionsForPreset.value.filter(kb => !kb.shared));
const filteredSharedKbOptions = computed(() => filteredKbOptionsForPreset.value.filter(kb => kb.shared));

// 当前选中的 KB 中，有多少个在新预设 / 模式下会被禁用（用于保存前提示）。
// quick-answer 模式下 preset 恒为 null，但 wiki-only KB 仍属"被禁用"，
// 所以这里不再依赖 preset 是否存在，直接看是否有被 disable 的选中项。
const incompatibleSelectedKbCount = computed(() => {
  if (kbSelectionMode.value !== 'selected') return 0;
  const selected = new Set(formData.value.config.knowledge_bases || []);
  return filteredKbOptionsForPreset.value.filter(kb => selected.has(kb.value) && kb.disabled).length;
});

// 应用一个预设的 config 到 formData.config（仅覆盖预设里明确设置的字段，其他不动）
const applyAgentTypePreset = (preset: AgentTypePreset | null) => {
  if (!preset || !preset.config) return;
  const c = preset.config;
  const target = formData.value.config;
  if (c.system_prompt_id !== undefined) {
    target.system_prompt_id = c.system_prompt_id;
    // 根据 system_prompt_id 从已加载的模板列表里查出正文并回填到用户可见的 textarea
    const tmpl = agentSystemPromptTemplates.value.find(t => t.id === c.system_prompt_id);
    if (tmpl && typeof tmpl.content === 'string') {
      target.system_prompt = tmpl.content;
    } else {
      // 模板列表还没加载完 / 或预设引用了不存在的 id：清空让用户感知到变化
      target.system_prompt = '';
      if (c.system_prompt_id) {
        console.warn(`[AgentType] system_prompt_id "${c.system_prompt_id}" not found in agent_system_prompt templates`);
      }
    }
  }
  if (typeof c.temperature === 'number') target.temperature = c.temperature;
  if (typeof c.max_iterations === 'number') target.max_iterations = c.max_iterations;
  if (Array.isArray(c.allowed_tools)) target.allowed_tools = normalizeLegacyToolNames(c.allowed_tools);
  if (typeof c.retain_retrieval_history === 'boolean') target.retain_retrieval_history = c.retain_retrieval_history;
  if (typeof c.faq_priority_enabled === 'boolean') target.faq_priority_enabled = c.faq_priority_enabled;
  if (typeof c.web_search_enabled === 'boolean') target.web_search_enabled = c.web_search_enabled;
  // supported_file_types 采用"强同步"语义：只有 data-analysis 需要限定 csv/xlsx，
  // 其余类型切过来时必须清空，否则会从上一个类型带过来残留。
  if (Array.isArray(c.supported_file_types)) {
    target.supported_file_types = [...c.supported_file_types];
  } else {
    target.supported_file_types = [];
  }
  // kb_selection_mode 同步到 formData 以及 UI 状态（两处都要改，否则单选按钮不更新）
  if (c.kb_selection_mode) {
    target.kb_selection_mode = c.kb_selection_mode;
    kbSelectionMode.value = c.kb_selection_mode;
  }
};

// 用户手动切换类型 → 应用预设
const onAgentTypeChange = (val: AgentType) => {
  // 切换前捕获"名称/描述是否可安全覆盖"
  // 已编辑过的用户输入（不等于任何预设默认值）绝不覆盖
  const canOverrideName = isNameSystemGenerated(formData.value.name);
  const canOverrideDesc = isDescriptionSystemGenerated(formData.value.description);

  agentType.value = val;
  const preset = agentTypePresets.value.find(p => p.id === val) || null;
  if (val !== 'custom') {
    applyAgentTypePreset(preset);
  }

  // 用新预设的默认名/描述刷新自动填充字段
  if (canOverrideName) {
    formData.value.name = getPresetDefaultName(preset);
  }
  if (canOverrideDesc) {
    formData.value.description = getPresetDefaultDescription(preset);
  }

  // 如果新预设与当前已选 KB 冲突，软提示（不强制移除）
  if (incompatibleSelectedKbCount.value > 0) {
    MessagePlugin.warning(
      t('agentEditor.agentType.kbIncompatibleWarn', { count: incompatibleSelectedKbCount.value }),
      4000,
    );
  }
};

// 思考强度：reasoning_effort 为准，旧数据只有 thinking 布尔时按 true→auto / false→off 推导。
// 写入时同步维护 thinking 布尔，保证旧后端 / 旧读取路径继续工作。
const selectedChatModel = computed(() =>
  allModels.value.find(model => model.id === formData.value.config.model_id),
);
const selectedChatModelCanThink = computed(() => modelCanThink(selectedChatModel.value?.capabilities));
// 所选模型无法关闭思考（deepseek-reasoner / qwq-plus / gemini-3 等）时给出提示，
// 否则下拉里没有「关闭」看起来像 bug。
const selectedChatModelAlwaysThinks = computed(
  () => modelCannotDisableThinking(selectedChatModel.value?.capabilities),
);
// 目录上报 capabilities 时严格按 thinking_levels 出选项（含「没有 off」这一事实）；
// 没有 capabilities 的模型（本地 / Ollama / 模型列表未加载）才退回通用梯度。
const reasoningEffortOptions = computed<ReasoningLevel[]>(() => optionsFor(selectedChatModel.value?.capabilities));
const reasoningEffortLevel = computed<ReasoningLevel>({
  get: () => levelFromLegacy(formData.value.config.thinking, formData.value.config.reasoning_effort),
  set: (level: ReasoningLevel) => {
    formData.value.config.reasoning_effort = level;
    formData.value.config.thinking = levelEnablesThinking(level);
  },
});
// 已存等级可能不在所选模型的可用集合里（换模型，或加载了一个旧智能体）：
// 夹到可用集合上，并同步 thinking 布尔（由 setter 负责），避免界面显示「关闭」
// 而后端其实没下发任何开关、模型照样思考。
//
// 只在模型真正解析出来之后才夹：模型列表异步加载期间 capabilities 还是 undefined，
// 此时的通用梯度会把已保存的 max/xhigh 误降级成 auto。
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

// 是否为内置智能体
const isBuiltinAgent = computed(() => {
  return formData.value.is_builtin === true;
});

// 系统提示词的 placeholder
const systemPromptPlaceholder = computed(() => {
  return t('agent.editor.systemPromptPlaceholder');
});

// 上下文模板的 placeholder
const contextTemplatePlaceholder = computed(() => {
  return t('agent.editor.contextTemplatePlaceholder');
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
    // "全部"模式下，只要存在任何一个 RAG 知识库就需要
    return kbOptions.value.some(kb => kb.ragEnabled);
  }
  if (mode === 'selected') {
    const selectedIds = formData.value.config.knowledge_bases || [];
    return kbOptions.value.some(kb => selectedIds.includes(kb.value) && kb.ragEnabled);
  }
  return false;
});

let editorInitializationGeneration = 0;
let revisitingAgentMode = false;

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
    // 先加载依赖数据（包括默认配置）
    // The lazily mounted editor may already be visible during setup.
    // Defer to the end of setup before invoking later-declared helpers.
    await nextTick();
    if (generation !== editorInitializationGeneration || !props.visible) return;
    const complete = latest ? true : await loadDependencies();
    if (generation !== editorInitializationGeneration || !props.visible) return;
    if (!complete) MessagePlugin.warning(t('agentEditor.partialLoad'));

    const source = latest ?? props.agent;
    if (editorMode.value === 'edit' && !source?.id) throw new Error('Agent not available');
    if (editorMode.value === 'edit' && source) {
      const agentData = JSON.parse(JSON.stringify(source));

      // 确保 config 对象存在
      if (!agentData.config) {
        agentData.config = JSON.parse(JSON.stringify(defaultFormData.config));
      }

      // 补全可能缺失的字段
      agentData.config = { ...defaultFormData.config, ...agentData.config };
      if (agentData.config.thinking == null) {
        agentData.config.thinking = false;
      }
      // Legacy rows carry only the boolean: derive the graded level once so
      // the selector and the persisted config agree (true → auto, false → off).
      agentData.config.reasoning_effort = levelFromLegacy(agentData.config.thinking, agentData.config.reasoning_effort);
      agentData.config.thinking = levelEnablesThinking(agentData.config.reasoning_effort);

      agentData.config.question_suggestions = {
        starters: {
          ...defaultFormData.config.question_suggestions.starters,
          ...(agentData.config.question_suggestions?.starters || {}),
          items: agentData.config.question_suggestions?.starters?.items || [],
        },
        follow_ups: {
          ...defaultFormData.config.question_suggestions.follow_ups,
          ...(agentData.config.question_suggestions?.follow_ups || {}),
          categories: agentData.config.question_suggestions?.follow_ups?.categories
            || [...defaultFormData.config.question_suggestions.follow_ups.categories],
        },
      };
      // 确保数组字段存在
      if (!agentData.config.knowledge_bases) agentData.config.knowledge_bases = [];
      // 旧配置里可能还带着已合并的工具名（knowledge_search / grep_chunks /
      // list_knowledge_chunks / get_document_info / wiki_read_source_doc），
      // 映射到新名字并去重，否则复选框对不上工具目录。
      const storedAllowedTools = agentData.config.allowed_tools;
      agentData.config.allowed_tools = normalizeLegacyToolNames(storedAllowedTools);
      if (!agentData.config.mcp_services) agentData.config.mcp_services = [];
      // 授权等待超时：旧数据缺省时用默认 600 秒
      if (agentData.config.mcp_auth_wait_timeout == null || agentData.config.mcp_auth_wait_timeout <= 0) {
        agentData.config.mcp_auth_wait_timeout = 600;
      }
      if (!agentData.config.access_level) agentData.config.access_level = 'auto_write';
      if (!agentData.config.selected_skills) agentData.config.selected_skills = [];
      if (!agentData.config.supported_file_types) agentData.config.supported_file_types = [];
      if (!agentData.config.chat_parser_engine_rules) agentData.config.chat_parser_engine_rules = [];
      // 附件解析调优字段：旧数据缺省时置 0（表示使用全局默认）
      if (agentData.config.attachment_ocr_max_pages == null) agentData.config.attachment_ocr_max_pages = 0;
      if (agentData.config.attachment_parse_wait_timeout_sec == null) agentData.config.attachment_parse_wait_timeout_sec = 0;
      if (agentData.config.max_completion_tokens == null) agentData.config.max_completion_tokens = 0;
      // 长期记忆：后端用 omitempty，跟随空间设置的智能体不带这个字段。
      // 不补成 true 的话开关会显示为"关"，用户随手一存就真的把记忆关了。
      if (agentData.config.memory_enabled == null) agentData.config.memory_enabled = true;

      // 兼容旧数据：如果没有 agent_mode 字段，根据 allowed_tools 推断
      if (!agentData.config.agent_mode) {
        const isAgent = agentData.config.max_iterations < 0 || agentData.config.max_iterations > 1 || (agentData.config.allowed_tools && agentData.config.allowed_tools.length > 0);
        agentData.config.agent_mode = isAgent ? 'smart-reasoning' : 'quick-answer';
      }
      // 从未设置工具列表（null）的智能推理智能体使用后端默认工具：把默认工具显式写入并勾选，
      // 否则空列表一经保存就变成"不使用内置工具"，悄悄改变行为。无法写入时保持未设置。
      // 放在模式推断之后，旧数据推断出的智能推理模式同样适用。
      const loadedTools = resolveLoadedAllowedTools(
        storedAllowedTools == null ? null : agentData.config.allowed_tools,
        agentData.config.agent_mode,
        agentToolCatalog.value,
      );
      agentData.config.allowed_tools = loadedTools.tools;
      keepAllowedToolsUnset.value = loadedTools.keepUnset;
      storedToolNames.value = [...loadedTools.tools];

      agentData.config = hydrateAgentPromptRefs(agentData.config, promptTemplates.value);
      formData.value = agentData;
      if (agentData.config.max_iterations > 1) {
        lastFiniteMaxIterations.value = agentData.config.max_iterations;
      }
      // 初始化知识库选择模式
      initKbSelectionMode();
      initMcpSelectionMode();
      initSkillsSelectionMode();
      // Display inherited defaults for all agents without persisting a copy.
      fillBuiltinAgentDefaults();
      void loadAgentIntegrationCounts(agentData.id);
    } else {
      // 创建新智能体，使用系统默认值
      storedToolNames.value = [];
      keepAllowedToolsUnset.value = false;
      const newFormData = JSON.parse(JSON.stringify(defaultFormData));
      if (!authStore.isLiteMode) Object.assign(newFormData.config, newAgentRoles());
      // 应用系统默认检索参数
      newFormData.config.embedding_top_k = defaultEmbeddingTopK.value;
      newFormData.config.keyword_threshold = defaultKeywordThreshold.value;
      newFormData.config.vector_threshold = defaultVectorThreshold.value;
      newFormData.config.rerank_top_k = defaultRerankTopK.value;
      newFormData.config.rerank_threshold = defaultRerankThreshold.value;
      newFormData.config.max_completion_tokens = 0;
      newFormData.config.max_iterations = -1;
      newFormData.config.temperature = defaultTemperature.value;
      // 应用系统默认提示词（根据模式填充）
      const isAgent = newFormData.config.agent_mode === 'smart-reasoning';
      if (isAgent) {
        // Agent 模式使用 agent-config 的默认系统提示词
        if (defaultAgentSystemPrompt.value) {
          newFormData.config.system_prompt = defaultAgentSystemPrompt.value;
        }
      } else {
        // 快速问答模式：默认提示词来自 prompt-templates 的 default 项
        if (defaultNormalSystemPrompt.value) {
          newFormData.config.system_prompt = defaultNormalSystemPrompt.value;
        }
        if (defaultContextTemplate.value) {
          newFormData.config.context_template = defaultContextTemplate.value;
        }
        if (defaultRewritePromptSystem.value) {
          newFormData.config.rewrite_prompt_system = defaultRewritePromptSystem.value;
        }
        if (defaultRewritePromptUser.value) {
          newFormData.config.rewrite_prompt_user = defaultRewritePromptUser.value;
        }
        if (defaultFallbackPrompt.value) {
          newFormData.config.fallback_prompt = defaultFallbackPrompt.value;
        }
        if (defaultFallbackResponse.value) {
          newFormData.config.fallback_response = defaultFallbackResponse.value;
        }
      }
      formData.value = newFormData;
      // 新建智能体：知识库默认 "全部"，MCP / Skills 仍默认 "不使用"。
      kbSelectionMode.value = 'all';
      mcpSelectionMode.value = 'none';
      skillsSelectionMode.value = 'none';

      // 新建智能推理 agent 时，立即应用默认的 agent_type 预设
      // （补齐 system_prompt / allowed_tools / kb_selection_mode 等），
      // 否则用户在 modal 打开瞬间看到的"默认表单"和类型下拉显示的类型不一致。
      if (newFormData.config.agent_mode === 'smart-reasoning') {
        const defaultTypeId = newFormData.config.agent_type as AgentType;
        const preset = agentTypePresets.value.find(p => p.id === defaultTypeId) || null;
        if (defaultTypeId && defaultTypeId !== 'custom') {
          applyAgentTypePreset(preset);
        }
        // 给新建表单补上"我的 XXX"默认名 + 预设描述，让用户可直接保存；
        // 用户输入过的值不会被覆盖（此处是新建场景，字段必定为空）。
        if (!formData.value.name) {
          formData.value.name = getPresetDefaultName(preset);
        }
        if (!formData.value.description) {
          formData.value.description = getPresetDefaultDescription(preset);
        }
      }
      applyDefaultModelsIfEmpty()
    }

    await syncInstalledSkills()
    if (generation !== editorInitializationGeneration || !props.visible) return;

    if (props.initialHighlightField) {
      await applyInitialFieldHighlight(props.initialHighlightField);
      if (generation !== editorInitializationGeneration || !props.visible) return;
    }
    } catch (error) {
      if (generation !== editorInitializationGeneration || !props.visible) return;
      MessagePlugin.error(t('agentEditor.roles.loadFailed'));
      handleClose();
      return;
    } finally {
      if (generation === editorInitializationGeneration && props.visible) {
        // Model normalization and queued form watchers belong to initialization,
        // so capture the baseline only after they have settled.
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
    // Do not lose edits made while the read was in flight. Confirm only
    // after a valid replacement has arrived for this same editor visit.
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

// 初始化知识库选择模式
const initKbSelectionMode = () => {
  if (formData.value.config.kb_selection_mode) {
    // 如果有保存的模式，直接使用
    kbSelectionMode.value = formData.value.config.kb_selection_mode;
  } else if (formData.value.config.knowledge_bases?.length > 0) {
    // 有指定知识库
    kbSelectionMode.value = 'selected';
  } else {
    kbSelectionMode.value = 'none';
  }
};

// 初始化 MCP 选择模式
const initMcpSelectionMode = () => {
  if (formData.value.config.mcp_selection_mode) {
    // 如果有保存的模式，直接使用
    mcpSelectionMode.value = formData.value.config.mcp_selection_mode;
  } else if (formData.value.config.mcp_services?.length > 0) {
    // 有指定 MCP 服务
    mcpSelectionMode.value = 'selected';
  } else {
    // Empty modes disable MCP at runtime. Reflect that state instead of showing
    // services the agent cannot call until the config is explicitly saved.
    mcpSelectionMode.value = 'none';
  }
};

// 初始化 Skills 选择模式
const initSkillsSelectionMode = () => {
  if (formData.value.config.skills_selection_mode) {
    // 如果有保存的模式，直接使用
    skillsSelectionMode.value = formData.value.config.skills_selection_mode;
  } else if (formData.value.config.selected_skills?.length > 0) {
    // 有指定 Skills
    skillsSelectionMode.value = 'selected';
  } else {
    skillsSelectionMode.value = 'none';
  }
  autoBindSoleSandbox();
};

// 内置智能体：填入系统默认值
const fillBuiltinAgentDefaults = () => {
  const config = formData.value.config;
  const isAgent = config.agent_mode === 'smart-reasoning';

  if (isAgent) {
    // Agent 模式：使用 agent-config 的默认提示词
    if (!config.system_prompt && defaultAgentSystemPrompt.value) {
      config.system_prompt = defaultAgentSystemPrompt.value;
    }
  } else {
    // 普通模式：默认系统提示词、上下文模板等来自 prompt-templates 的 default 项
    if (!config.system_prompt && defaultNormalSystemPrompt.value) {
      config.system_prompt = defaultNormalSystemPrompt.value;
    }
    if (!config.context_template && defaultContextTemplate.value) {
      config.context_template = defaultContextTemplate.value;
    }
  }

  // 通用默认值
  if (!config.rewrite_prompt_system && defaultRewritePromptSystem.value) {
    config.rewrite_prompt_system = defaultRewritePromptSystem.value;
  }
  if (!config.rewrite_prompt_user && defaultRewritePromptUser.value) {
    config.rewrite_prompt_user = defaultRewritePromptUser.value;
  }
  if (!config.fallback_prompt && defaultFallbackPrompt.value) {
    config.fallback_prompt = defaultFallbackPrompt.value;
  }
  if (!config.fallback_response && defaultFallbackResponse.value) {
    config.fallback_response = defaultFallbackResponse.value;
  }
};

// 监听知识库选择模式变化
watch(kbSelectionMode, (mode) => {
  formData.value.config.kb_selection_mode = mode;
  if (mode === 'none') {
    // 不使用知识库，清空相关配置
    formData.value.config.knowledge_bases = [];
  } else if (mode === 'all') {
    // 全部知识库，清空指定列表
    formData.value.config.knowledge_bases = [];
  }
  // selected 模式保持 knowledge_bases 不变
});

// 监听 MCP 选择模式变化
watch(mcpSelectionMode, (mode) => {
  // Hydration may map a legacy empty mode to "all" for display only; do not
  // persist that translation or clear the stored service list until the user
  // actually edits the MCP selection.
  if (isInitializing.value) return;
  formData.value.config.mcp_selection_mode = mode;
  if (mode === 'none') {
    // 不使用 MCP，清空相关配置
    formData.value.config.mcp_services = [];
  } else if (mode === 'all') {
    // 全部 MCP，清空指定列表
    formData.value.config.mcp_services = [];
  }
  // selected 模式保持 mcp_services 不变
});

// Editing a legacy list is an explicit selection even if the radio was
// already displayed as "selected". An empty list must also stay selected,
// since an unset mode would allow every enabled service at runtime.
watch(() => formData.value.config.mcp_services, () => {
  if (isInitializing.value || mcpSelectionMode.value !== 'selected') return;
  formData.value.config.mcp_selection_mode = 'selected';
}, { deep: true });

watch(() => formData.value.config.sandbox_config_id, async () => {
  if (!props.visible) return
  await syncInstalledSkills()
})

watch([
  () => props.visible, () => props.agent?.id, () => editorAgent.value?.id, canInstallSkills,
  () => authStore.effectiveTenantId, () => authStore.user?.id, () => authStore.currentTenantRole,
  skillTargetId, () => sandboxRecordById(skillTargetId.value)?.id,
], resetSkillManagement, { flush: 'sync' })

let catalogPollTimer: number | null = null

function stopCatalogPoll() {
  if (catalogPollTimer != null) {
    window.clearInterval(catalogPollTimer)
    catalogPollTimer = null
  }
}

watch(
  [() => props.visible, catalogSkillRows],
  () => {
    const busy = catalogSkillRows.value.some((skill) =>
      skill.installStatus === 'installing' || skill.installStatus === 'removing',
    )
    if (!props.visible || !busy) {
      stopCatalogPoll()
      return
    }
    if (catalogPollTimer != null) return
    catalogPollTimer = window.setInterval(() => {
      void syncInstalledSkills(true)
    }, 2500)
  },
  { flush: 'post' },
)

// 监听 Skills 选择模式变化
watch(skillsSelectionMode, (mode) => {
  if (mode !== 'selected') preselected.value = {}
  formData.value.config.skills_selection_mode = mode;
  if (mode === 'none') {
    // 不使用 Skills，清空相关配置
    formData.value.config.selected_skills = [];
  } else if (mode === 'all') {
    // 全部 Skills，清空指定列表
    formData.value.config.selected_skills = [];
    autoBindSoleSandbox()
  } else {
    autoBindSoleSandbox()
  }
  // selected 模式保持 selected_skills 不变
});

// 监听模式变化，自动调整配置
watch(agentMode, (val, oldVal) => {
  if (isInitializing.value || props.readOnly) return;
  if (val === 'smart-reasoning') {
    // 切换到 Agent 模式，根据知识库配置启用工具。
    // 注意：默认不注入 thinking / todo_write —— 它们用于显式反思或多步计划，
    // 会显著增加 token 消耗，用户按需手动勾选。
    // 加载智能体时不补工具：空列表表示"不使用内置工具"，是保存的值而不是待填的空白。
    // 用户主动切换模式后列表即为显式选择，不再保持未设置。
    if (!revisitingAgentMode) keepAllowedToolsUnset.value = false;
    if (!revisitingAgentMode && formData.value.config.allowed_tools.length === 0) {
      const tools: string[] = ['ask_user'];
      if (hasRagKnowledgeBase.value) {
        tools.push(...knowledgeBaseTools);
      }
      if (hasWikiKnowledgeBase.value) {
        tools.push(...wikiReadTools);
      }
      formData.value.config.allowed_tools = tools;
    }
    if (formData.value.config.max_iterations >= 0 && formData.value.config.max_iterations <= 1) {
      formData.value.config.max_iterations = -1;
    }
    // 切换到 Agent 模式时，如果系统提示词是快速问答的默认值或为空，替换为 Agent 默认提示词
    if (defaultAgentSystemPrompt.value) {
      const isDefaultNormalPrompt = formData.value.config.system_prompt === defaultNormalSystemPrompt.value;
      if (!formData.value.config.system_prompt || isDefaultNormalPrompt) {
        formData.value.config.system_prompt = defaultAgentSystemPrompt.value;
      }
    }
  } else {
    // Quick answer ignores agent tools. Preserve both a deliberate empty
    // selection and a configured list across a round-trip mode switch.
    revisitingAgentMode = oldVal === 'smart-reasoning';
    formData.value.config.max_iterations = 1; // 设置为1表示单轮 RAG
    // 切换到快速问答模式时，如果系统提示词是 Agent 的默认值或为空，替换为快速问答默认提示词
    if (defaultNormalSystemPrompt.value) {
      const isDefaultAgentPrompt = formData.value.config.system_prompt === defaultAgentSystemPrompt.value;
      if (!formData.value.config.system_prompt || isDefaultAgentPrompt) {
        formData.value.config.system_prompt = defaultNormalSystemPrompt.value;
      }
    }
    // 其他提示词只在为空时填充
    if (!formData.value.config.context_template && defaultContextTemplate.value) {
      formData.value.config.context_template = defaultContextTemplate.value;
    }
    if (!formData.value.config.rewrite_prompt_system && defaultRewritePromptSystem.value) {
      formData.value.config.rewrite_prompt_system = defaultRewritePromptSystem.value;
    }
    if (!formData.value.config.rewrite_prompt_user && defaultRewritePromptUser.value) {
      formData.value.config.rewrite_prompt_user = defaultRewritePromptUser.value;
    }
    if (!formData.value.config.fallback_prompt && defaultFallbackPrompt.value) {
      formData.value.config.fallback_prompt = defaultFallbackPrompt.value;
    }
    if (!formData.value.config.fallback_response && defaultFallbackResponse.value) {
      formData.value.config.fallback_response = defaultFallbackResponse.value;
    }
  }
});

// 监听知识库启用状态变化：
//   - 从"无"变"有"：自动补齐 RAG 基础工具，方便用户开箱即用（仅 seed 行为）；
//   - 从"有"变"无"：**不再**自动擦工具，依赖不满足时由 `availableTools` 标注原因
//     （未勾选的工具禁止勾选）+ 运行时工具注册器过滤。`allowed_tools` 代表用户意图，只应在用户显式操作
//     （切 agent_type / 切 agent_mode / 手勾工具）时变更。
// 历史背景：旧版本在 KB 能力消失时会擦除 KB/Wiki 工具，导致用户切换
// `kb_selection_mode` 到 "selected"、但尚未勾具体 KB 的过渡期里静默丢失工具，
// 对默认工具全是 wiki_* 的内置"维基问答"智能体尤为致命。
watch(hasKnowledgeBase, (hasKB, oldHasKB) => {
  // 如果当前在检索策略页面但没有知识库能力了，切换到基础设置
  if (!hasKB && currentSection.value === 'retrieval') {
    currentSection.value = 'basic';
  }

  // 初始化期间或非 Agent 模式下不自动调整工具
  if (isInitializing.value || !isAgentMode.value) return;

  // 保持未设置（使用默认工具）时不补工具，否则保存后会丢掉默认工具。
  if (hasKB && !oldHasKB && !keepAllowedToolsUnset.value) {
    // 从无知识库变为有知识库，seed 默认的 RAG 工具（仅补齐未勾的）
    const currentTools = formData.value.config.allowed_tools || [];
    const toolsToAdd = knowledgeBaseTools.filter((tool: string) => !currentTools.includes(tool));
    formData.value.config.allowed_tools = [...currentTools, ...toolsToAdd];
  }
});

// 监听运行模式变化，自动切换页面
watch(isAgentMode, (isAgent) => {
  // 如果当前在高级设置或检索策略页面但切换到了Agent模式，切换到基础设置
  if (isAgent && (currentSection.value === 'advanced' || currentSection.value === 'retrieval')) {
    currentSection.value = 'basic';
  }
  if (!isAgent && (currentSection.value === 'skills' || currentSection.value === 'sandbox')) {
    currentSection.value = 'basic';
  }
});

// 监听设置弹窗关闭，刷新模型列表
watch(() => uiStore.showSettingsModal, async (visible, prevVisible) => {
  if (prevVisible && !visible && props.visible) {
    try {
      await Promise.all([
        chatResources.ensureModels(true),
        editorResources.ensureStorageEngine(true),
        chatResources.ensureSandboxConfigs(true),
      ]);
      if (chatResources.allModels.length > 0) {
        allModels.value = chatResources.allModels;
      }
      if (editorResources.storageStatus.length > 0) {
        storageEngineStatus.value = editorResources.storageStatus;
      }
      await syncInstalledSkills(true);
    } catch (e) {
      console.warn('Failed to refresh data after settings closed', e);
    }
  }
});

watch(() => chatResources.allModels, (list) => {
  if (props.visible) {
    allModels.value = list;
  }
});

const mapKbToOption = (kb: any, shared: boolean, orgName?: string) => {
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
};

const applyPromptTemplateDefaults = (cfg: PromptTemplatesConfig | null) => {
  promptTemplates.value = cfg;
  if (!cfg) return;
  if (cfg.agent_system_prompt && Array.isArray(cfg.agent_system_prompt)) {
    agentSystemPromptTemplates.value = cfg.agent_system_prompt;
    const ragDefault =
      cfg.agent_system_prompt.find(t => t.mode === 'rag' && t.default) ||
      cfg.agent_system_prompt.find(t => t.mode === 'rag');
    if (ragDefault?.content) {
      defaultAgentSystemPrompt.value = ragDefault.content;
    }
  }
  const pickDefault = (arr?: PromptTemplate[]): PromptTemplate | undefined =>
    Array.isArray(arr) ? arr.find(t => t.default) : undefined;
  const sysPrompt = pickDefault(cfg.system_prompt);
  if (sysPrompt?.content) defaultNormalSystemPrompt.value = sysPrompt.content;
  const ctxTmpl = pickDefault(cfg.context_template);
  if (ctxTmpl?.content) defaultContextTemplate.value = ctxTmpl.content;
  const rewriteTmpl = pickDefault(cfg.rewrite);
  if (rewriteTmpl?.content) defaultRewritePromptSystem.value = rewriteTmpl.content;
  if (rewriteTmpl?.user) defaultRewritePromptUser.value = rewriteTmpl.user;
  const fallbackList = Array.isArray(cfg.fallback) ? cfg.fallback : [];
  const fixedFallback = fallbackList.find(t => t.default && t.mode !== 'model');
  if (fixedFallback?.content) defaultFallbackResponse.value = fixedFallback.content;
  const modelFallback = fallbackList.find(t => t.mode === 'model' && t.default) || fallbackList.find(t => t.mode === 'model');
  if (modelFallback?.content) defaultFallbackPrompt.value = modelFallback.content;
  if (Array.isArray(cfg.intent_prompts)) {
    intentPromptTemplates.value = cfg.intent_prompts;
  }
};

// 保存成功但后端调整了工具列表时提示用户（保留了无法识别的名称，或移除了由其他设置控制的工具）
const notifyAllowedToolsWarnings = (warnings?: AllowedToolsWarnings) => {
  if (warnings?.kept_unknown?.length) {
    MessagePlugin.warning(t('agentEditor.tools.keptUnknownWarning', { names: warnings.kept_unknown.join(', ') }));
  }
  if (warnings?.dropped?.length) {
    MessagePlugin.warning(t('agentEditor.tools.droppedWarning', { names: warnings.dropped.join(', ') }));
  }
};

// 加载依赖数据（复用空间级缓存，避免重复请求）
const loadDependencies = async () => {
  const [, , editorLoaded, optional] = await Promise.all([
    chatResources.ensureModels(),
    chatResources.ensureKnowledgeBases(),
    editorResources.prefetchAgentEditorDeps(),
    Promise.allSettled([
      chatResources.ensureWebSearchProviders(),
      chatResources.ensureSandboxConfigs(),
    ]),
  ]);

  if (chatResources.allModels.length > 0) {
    allModels.value = chatResources.allModels;
  }

  const myKbs = chatResources.rawKnowledgeBases.map((kb: any) => mapKbToOption(kb, false));
  const myKbIds = new Set(myKbs.map(kb => kb.value));
  const sharedKbs = (orgStore.sharedKnowledgeBases || [])
    .filter((shared: any) => shared.knowledge_base && !myKbIds.has(shared.knowledge_base.id))
    .map((shared: any) => mapKbToOption(shared.knowledge_base, true, shared.org_name));
  kbOptions.value = [...myKbs, ...sharedKbs];

  agentTypePresets.value = editorResources.agentTypePresets as AgentTypePreset[];
  agentToolCatalog.value = editorResources.agentTools as AgentToolCatalog | null;
  applyPromptTemplateDefaults(editorResources.promptTemplates);

  storageEngineStatus.value = editorResources.storageStatus;

  webSearchProviderList.value = chatResources.webSearchProviders as WebSearchProviderEntity[];

  if (editorResources.placeholders) {
    placeholderData.value = editorResources.placeholders;
  }

  const rc = editorResources.tenantRetrievalConfig as Record<string, number> | null;
  if (rc?.embedding_top_k) defaultEmbeddingTopK.value = rc.embedding_top_k;
  if (rc?.keyword_threshold !== undefined) defaultKeywordThreshold.value = rc.keyword_threshold;
  if (rc?.vector_threshold !== undefined) defaultVectorThreshold.value = rc.vector_threshold;
  if (rc?.rerank_top_k) defaultRerankTopK.value = rc.rerank_top_k;
  if (rc?.rerank_threshold !== undefined) defaultRerankThreshold.value = rc.rerank_threshold;
  return editorLoaded && optional.every(result => result.status === 'fulfilled');
};

// 跳转到模型管理页面添加模型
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

// 过滤后的占位符列表
const filteredPlaceholders = computed(() => {
  if (!placeholderPrefix.value) {
    return availablePlaceholders.value;
  }
  const prefix = placeholderPrefix.value.toLowerCase();
  return availablePlaceholders.value.filter(p =>
    p.name.toLowerCase().startsWith(prefix)
  );
});

// 过滤后的上下文模板占位符列表
const filteredContextPlaceholders = computed(() => {
  if (!contextPlaceholderPrefix.value) {
    return contextTemplatePlaceholders.value;
  }
  const prefix = contextPlaceholderPrefix.value.toLowerCase();
  return contextTemplatePlaceholders.value.filter(p =>
    p.name.toLowerCase().startsWith(prefix)
  );
});

// 过滤后的改写系统提示词占位符列表
const filteredRewriteSystemPlaceholders = computed(() => {
  if (!rewriteSystemPopup.value.prefix) {
    return rewriteSystemPlaceholders.value;
  }
  const prefix = rewriteSystemPopup.value.prefix.toLowerCase();
  return rewriteSystemPlaceholders.value.filter(p =>
    p.name.toLowerCase().startsWith(prefix)
  );
});

// 过滤后的改写用户提示词占位符列表
const filteredRewriteUserPlaceholders = computed(() => {
  if (!rewriteUserPopup.value.prefix) {
    return rewritePlaceholders.value;
  }
  const prefix = rewriteUserPopup.value.prefix.toLowerCase();
  return rewritePlaceholders.value.filter(p =>
    p.name.toLowerCase().startsWith(prefix)
  );
});

// 过滤后的兜底提示词占位符列表
const filteredFallbackPlaceholders = computed(() => {
  if (!fallbackPromptPopup.value.prefix) {
    return fallbackPlaceholders.value;
  }
  const prefix = fallbackPromptPopup.value.prefix.toLowerCase();
  return fallbackPlaceholders.value.filter(p =>
    p.name.toLowerCase().startsWith(prefix)
  );
});

// 获取 textarea 元素
const getTextareaElement = (): HTMLTextAreaElement | null => {
  if (promptTextareaRef.value) {
    if (promptTextareaRef.value.$el) {
      return promptTextareaRef.value.$el.querySelector('textarea');
    }
    if (promptTextareaRef.value instanceof HTMLTextAreaElement) {
      return promptTextareaRef.value;
    }
  }
  return null;
};

// 计算光标位置
const calculateCursorPosition = (textarea: HTMLTextAreaElement) => {
  const cursorPos = textarea.selectionStart;
  const textBeforeCursor = formData.value.config.system_prompt.substring(0, cursorPos);

  const style = window.getComputedStyle(textarea);
  // Placeholder popup is `position: fixed` under the root zoom; normalize the
  // visual-pixel rect to CSS pixels so the popup actually lands on the caret.
  const textareaRect = rectToCssPx(textarea.getBoundingClientRect(), getRootZoom());

  const lineHeight = parseFloat(style.lineHeight) || 20;
  const paddingTop = parseFloat(style.paddingTop) || 0;
  const paddingLeft = parseFloat(style.paddingLeft) || 0;

  // 计算当前行号
  const lines = textBeforeCursor.split('\n');
  const currentLine = lines.length - 1;
  const currentLineText = lines[currentLine];

  // 创建临时 span 计算文本宽度
  const span = document.createElement('span');
  span.style.font = style.font;
  span.style.visibility = 'hidden';
  span.style.position = 'absolute';
  span.style.whiteSpace = 'pre';
  span.textContent = currentLineText;
  document.body.appendChild(span);
  const textWidth = span.offsetWidth;
  document.body.removeChild(span);

  const scrollTop = textarea.scrollTop;
  const top = textareaRect.top + paddingTop + (currentLine * lineHeight) - scrollTop + lineHeight + 4;
  const scrollLeft = textarea.scrollLeft;
  const left = textareaRect.left + paddingLeft + textWidth - scrollLeft;

  return { top, left };
};

// 检查并显示占位符提示
const checkAndShowPlaceholderPopup = () => {
  const textarea = getTextareaElement();
  if (!textarea) return;

  const cursorPos = textarea.selectionStart;
  const textBeforeCursor = formData.value.config.system_prompt.substring(0, cursorPos);

  // 查找最近的 {{ 位置
  let lastOpenPos = -1;
  for (let i = textBeforeCursor.length - 1; i >= 1; i--) {
    if (textBeforeCursor[i] === '{' && textBeforeCursor[i - 1] === '{') {
      const textAfterOpen = textBeforeCursor.substring(i + 1);
      if (!textAfterOpen.includes('}}')) {
        lastOpenPos = i - 1;
        break;
      }
    }
  }

  if (lastOpenPos === -1) {
    showPlaceholderPopup.value = false;
    placeholderPrefix.value = '';
    return;
  }

  const textAfterOpen = textBeforeCursor.substring(lastOpenPos + 2);
  placeholderPrefix.value = textAfterOpen;

  const filtered = filteredPlaceholders.value;
  if (filtered.length > 0) {
    nextTick(() => {
      const position = calculateCursorPosition(textarea);
      popupStyle.value = {
        top: `${position.top}px`,
        left: `${position.left}px`
      };
      showPlaceholderPopup.value = true;
      selectedPlaceholderIndex.value = 0;
    });
  } else {
    showPlaceholderPopup.value = false;
  }
};

// 处理输入
const handlePromptInput = () => {
  if (props.readOnly || !props.visible) return;
  if (placeholderPopupTimer) {
    clearTimeout(placeholderPopupTimer);
  }
  placeholderPopupTimer = setTimeout(() => {
    checkAndShowPlaceholderPopup();
  }, 50);
};

// 插入占位符
const insertPlaceholder = (placeholderName: string, fromPopup: boolean = false) => {
  if (props.readOnly || !props.visible) return;
  const textarea = getTextareaElement();
  if (!textarea) return;

  showPlaceholderPopup.value = false;
  placeholderPrefix.value = '';
  selectedPlaceholderIndex.value = 0;

  nextTick(() => {
    const cursorPos = textarea.selectionStart;
    const currentValue = formData.value.config.system_prompt || '';
    const textBeforeCursor = currentValue.substring(0, cursorPos);
    const textAfterCursor = currentValue.substring(cursorPos);

    // 只有从下拉列表选择时才查找 {{ 并替换
    if (fromPopup) {
      let lastOpenPos = -1;
      for (let i = textBeforeCursor.length - 1; i >= 1; i--) {
        if (textBeforeCursor[i] === '{' && textBeforeCursor[i - 1] === '{') {
          lastOpenPos = i - 1;
          break;
        }
      }

      if (lastOpenPos !== -1) {
        const textBeforeOpen = currentValue.substring(0, lastOpenPos);
        const newValue = textBeforeOpen + `{{${placeholderName}}}` + textAfterCursor;
        formData.value.config.system_prompt = newValue;

        nextTick(() => {
          const newCursorPos = textBeforeOpen.length + placeholderName.length + 4;
          textarea.setSelectionRange(newCursorPos, newCursorPos);
          textarea.focus();
        });
        return;
      }
    }

    // 直接在光标位置插入完整占位符
    const newValue = textBeforeCursor + `{{${placeholderName}}}` + textAfterCursor;
    formData.value.config.system_prompt = newValue;

    nextTick(() => {
      const newCursorPos = cursorPos + placeholderName.length + 4;
      textarea.setSelectionRange(newCursorPos, newCursorPos);
      textarea.focus();
    });
  });
};

// 获取上下文模板 textarea 元素
const getContextTemplateTextareaElement = (): HTMLTextAreaElement | null => {
  if (contextTemplateTextareaRef.value) {
    if (contextTemplateTextareaRef.value.$el) {
      return contextTemplateTextareaRef.value.$el.querySelector('textarea');
    }
    if (contextTemplateTextareaRef.value instanceof HTMLTextAreaElement) {
      return contextTemplateTextareaRef.value;
    }
  }
  return null;
};

// 计算上下文模板光标位置
const calculateContextCursorPosition = (textarea: HTMLTextAreaElement) => {
  const cursorPos = textarea.selectionStart;
  const textBeforeCursor = formData.value.config.context_template.substring(0, cursorPos);

  const style = window.getComputedStyle(textarea);
  // See `calculateCursorPosition` for the zoom rationale.
  const textareaRect = rectToCssPx(textarea.getBoundingClientRect(), getRootZoom());

  const lineHeight = parseFloat(style.lineHeight) || 20;
  const paddingTop = parseFloat(style.paddingTop) || 0;
  const paddingLeft = parseFloat(style.paddingLeft) || 0;

  const lines = textBeforeCursor.split('\n');
  const currentLine = lines.length - 1;
  const currentLineText = lines[currentLine];

  const span = document.createElement('span');
  span.style.font = style.font;
  span.style.visibility = 'hidden';
  span.style.position = 'absolute';
  span.style.whiteSpace = 'pre';
  span.textContent = currentLineText;
  document.body.appendChild(span);
  const textWidth = span.offsetWidth;
  document.body.removeChild(span);

  const scrollTop = textarea.scrollTop;
  const top = textareaRect.top + paddingTop + (currentLine * lineHeight) - scrollTop + lineHeight + 4;
  const scrollLeft = textarea.scrollLeft;
  const left = textareaRect.left + paddingLeft + textWidth - scrollLeft;

  return { top, left };
};

// 检查并显示上下文模板占位符提示
const checkAndShowContextPlaceholderPopup = () => {
  const textarea = getContextTemplateTextareaElement();
  if (!textarea) return;

  const cursorPos = textarea.selectionStart;
  const textBeforeCursor = formData.value.config.context_template.substring(0, cursorPos);

  let lastOpenPos = -1;
  for (let i = textBeforeCursor.length - 1; i >= 1; i--) {
    if (textBeforeCursor[i] === '{' && textBeforeCursor[i - 1] === '{') {
      const textAfterOpen = textBeforeCursor.substring(i + 1);
      if (!textAfterOpen.includes('}}')) {
        lastOpenPos = i - 1;
        break;
      }
    }
  }

  if (lastOpenPos === -1) {
    showContextPlaceholderPopup.value = false;
    contextPlaceholderPrefix.value = '';
    return;
  }

  const textAfterOpen = textBeforeCursor.substring(lastOpenPos + 2);
  contextPlaceholderPrefix.value = textAfterOpen;

  const filtered = filteredContextPlaceholders.value;
  if (filtered.length > 0) {
    nextTick(() => {
      const position = calculateContextCursorPosition(textarea);
      contextPopupStyle.value = {
        top: `${position.top}px`,
        left: `${position.left}px`
      };
      showContextPlaceholderPopup.value = true;
      selectedContextPlaceholderIndex.value = 0;
    });
  } else {
    showContextPlaceholderPopup.value = false;
  }
};

// 处理上下文模板输入
const handleContextTemplateInput = () => {
  if (props.readOnly || !props.visible) return;
  if (contextPlaceholderPopupTimer) {
    clearTimeout(contextPlaceholderPopupTimer);
  }
  contextPlaceholderPopupTimer = setTimeout(() => {
    checkAndShowContextPlaceholderPopup();
  }, 50);
};

// 插入上下文模板占位符
const insertContextPlaceholder = (placeholderName: string, fromPopup: boolean = false) => {
  if (props.readOnly || !props.visible) return;
  const textarea = getContextTemplateTextareaElement();
  if (!textarea) return;

  showContextPlaceholderPopup.value = false;
  contextPlaceholderPrefix.value = '';
  selectedContextPlaceholderIndex.value = 0;

  nextTick(() => {
    const cursorPos = textarea.selectionStart;
    const currentValue = formData.value.config.context_template || '';
    const textBeforeCursor = currentValue.substring(0, cursorPos);
    const textAfterCursor = currentValue.substring(cursorPos);

    // 只有从下拉列表选择时才查找 {{ 并替换
    if (fromPopup) {
      let lastOpenPos = -1;
      for (let i = textBeforeCursor.length - 1; i >= 1; i--) {
        if (textBeforeCursor[i] === '{' && textBeforeCursor[i - 1] === '{') {
          lastOpenPos = i - 1;
          break;
        }
      }

      if (lastOpenPos !== -1) {
        const textBeforeOpen = currentValue.substring(0, lastOpenPos);
        const newValue = textBeforeOpen + `{{${placeholderName}}}` + textAfterCursor;
        formData.value.config.context_template = newValue;

        nextTick(() => {
          const newCursorPos = textBeforeOpen.length + placeholderName.length + 4;
          textarea.setSelectionRange(newCursorPos, newCursorPos);
          textarea.focus();
        });
        return;
      }
    }

    // 直接在光标位置插入完整占位符
    const newValue = textBeforeCursor + `{{${placeholderName}}}` + textAfterCursor;
    formData.value.config.context_template = newValue;

    nextTick(() => {
      const newCursorPos = cursorPos + placeholderName.length + 4;
      textarea.setSelectionRange(newCursorPos, newCursorPos);
      textarea.focus();
    });
  });
};


const genericPlaceholderFieldKeyMap: Record<Exclude<GenericPlaceholderType, 'intent'>, keyof typeof formData.value.config> = {
  rewriteSystem: 'rewrite_prompt_system',
  rewriteUser: 'rewrite_prompt_user',
  fallback: 'fallback_prompt',
};

const getGenericPlaceholderFieldValue = (type: GenericPlaceholderType): string => {
  if (type === 'intent') return intentEditorValue.value || '';
  return String(formData.value.config[genericPlaceholderFieldKeyMap[type]] || '');
};

const setGenericPlaceholderFieldValue = (type: GenericPlaceholderType, value: string) => {
  if (type === 'intent') {
    intentEditorValue.value = value;
    return;
  }
  (formData.value.config as any)[genericPlaceholderFieldKeyMap[type]] = value;
};

// 通用获取 textarea 元素
const getGenericTextareaElement = (type: GenericPlaceholderType): HTMLTextAreaElement | null => {
  const refMap = {
    rewriteSystem: rewriteSystemTextareaRef,
    rewriteUser: rewriteUserTextareaRef,
    fallback: fallbackPromptTextareaRef,
    intent: intentPromptTextareaRef,
  };
  const ref = refMap[type];
  if (ref.value) {
    if (ref.value.$el) {
      return ref.value.$el.querySelector('textarea');
    }
    if (ref.value instanceof HTMLTextAreaElement) {
      return ref.value;
    }
  }
  return null;
};

// 通用计算光标位置
const calculateGenericCursorPosition = (textarea: HTMLTextAreaElement, fieldValue: string) => {
  const cursorPos = textarea.selectionStart;
  const textBeforeCursor = fieldValue.substring(0, cursorPos);
  const lines = textBeforeCursor.split('\n');
  const currentLine = lines.length - 1;
  const currentLineText = lines[currentLine];

  // See `calculateCursorPosition` for the zoom rationale.
  const textareaRect = rectToCssPx(textarea.getBoundingClientRect(), getRootZoom());
  const style = window.getComputedStyle(textarea);
  const lineHeight = parseFloat(style.lineHeight) || 20;
  const paddingTop = parseFloat(style.paddingTop) || 0;
  const paddingLeft = parseFloat(style.paddingLeft) || 0;

  const span = document.createElement('span');
  span.style.font = style.font;
  span.style.visibility = 'hidden';
  span.style.position = 'absolute';
  span.style.whiteSpace = 'pre';
  span.textContent = currentLineText;
  document.body.appendChild(span);
  const textWidth = span.offsetWidth;
  document.body.removeChild(span);

  const scrollTop = textarea.scrollTop;
  const top = textareaRect.top + paddingTop + (currentLine * lineHeight) - scrollTop + lineHeight + 4;
  const scrollLeft = textarea.scrollLeft;
  const left = textareaRect.left + paddingLeft + textWidth - scrollLeft;

  return { top, left };
};

// 通用检查并显示占位符弹出
const checkAndShowGenericPlaceholderPopup = (
  type: GenericPlaceholderType,
  popup: typeof rewriteSystemPopup,
  filteredPlaceholders: PlaceholderDefinition[]
) => {
  const textarea = getGenericTextareaElement(type);
  if (!textarea) return;

  const cursorPos = textarea.selectionStart;
  const fieldValue = getGenericPlaceholderFieldValue(type);
  const textBeforeCursor = fieldValue.substring(0, cursorPos);

  let lastOpenPos = -1;
  for (let i = textBeforeCursor.length - 1; i >= 1; i--) {
    if (textBeforeCursor[i] === '{' && textBeforeCursor[i - 1] === '{') {
      const textAfterOpen = textBeforeCursor.substring(i + 1);
      if (!textAfterOpen.includes('}}')) {
        lastOpenPos = i - 1;
        break;
      }
    }
  }

  if (lastOpenPos === -1) {
    popup.value.show = false;
    popup.value.prefix = '';
    return;
  }

  const textAfterOpen = textBeforeCursor.substring(lastOpenPos + 2);
  popup.value.prefix = textAfterOpen;

  if (filteredPlaceholders.length > 0) {
    nextTick(() => {
      const position = calculateGenericCursorPosition(textarea, fieldValue);
      popup.value.style = {
        top: `${position.top}px`,
        left: `${position.left}px`
      };
      popup.value.show = true;
      popup.value.selectedIndex = 0;
    });
  } else {
    popup.value.show = false;
  }
};

// 处理改写系统提示词输入
const handleRewriteSystemInput = () => {
  if (props.readOnly || !props.visible) return;
  if (rewriteSystemPopup.value.timer) {
    clearTimeout(rewriteSystemPopup.value.timer);
  }
  rewriteSystemPopup.value.timer = setTimeout(() => {
    checkAndShowGenericPlaceholderPopup('rewriteSystem', rewriteSystemPopup, filteredRewriteSystemPlaceholders.value);
  }, 50);
};

// 处理改写用户提示词输入
const handleRewriteUserInput = () => {
  if (props.readOnly || !props.visible) return;
  if (rewriteUserPopup.value.timer) {
    clearTimeout(rewriteUserPopup.value.timer);
  }
  rewriteUserPopup.value.timer = setTimeout(() => {
    checkAndShowGenericPlaceholderPopup('rewriteUser', rewriteUserPopup, filteredRewriteUserPlaceholders.value);
  }, 50);
};

// 处理兜底提示词输入
const handleFallbackPromptInput = () => {
  if (props.readOnly || !props.visible) return;
  if (fallbackPromptPopup.value.timer) {
    clearTimeout(fallbackPromptPopup.value.timer);
  }
  fallbackPromptPopup.value.timer = setTimeout(() => {
    checkAndShowGenericPlaceholderPopup('fallback', fallbackPromptPopup, filteredFallbackPlaceholders.value);
  }, 50);
};

// 处理意图提示词输入
const handleIntentPromptInput = () => {
  if (props.readOnly || !props.visible) return;
  if (intentPromptPopup.value.timer) {
    clearTimeout(intentPromptPopup.value.timer);
  }
  intentPromptPopup.value.timer = setTimeout(() => {
    checkAndShowGenericPlaceholderPopup('intent', intentPromptPopup, filteredIntentPlaceholders.value);
  }, 50);
};

// 通用插入占位符
const insertGenericPlaceholder = (type: GenericPlaceholderType, placeholderName: string, fromPopup: boolean = false) => {
  if (props.readOnly || !props.visible) return;
  const textarea = getGenericTextareaElement(type);
  if (!textarea) return;

  const popupMap = {
    rewriteSystem: rewriteSystemPopup,
    rewriteUser: rewriteUserPopup,
    fallback: fallbackPromptPopup,
    intent: intentPromptPopup,
  };

  const popup = popupMap[type];

  popup.value.show = false;
  popup.value.prefix = '';
  popup.value.selectedIndex = 0;

  nextTick(() => {
    const cursorPos = textarea.selectionStart;
    const currentValue = getGenericPlaceholderFieldValue(type);
    const textBeforeCursor = currentValue.substring(0, cursorPos);
    const textAfterCursor = currentValue.substring(cursorPos);

    // 只有从下拉列表选择时才查找 {{ 并替换
    if (fromPopup) {
      let lastOpenPos = -1;
      for (let i = textBeforeCursor.length - 1; i >= 1; i--) {
        if (textBeforeCursor[i] === '{' && textBeforeCursor[i - 1] === '{') {
          lastOpenPos = i - 1;
          break;
        }
      }

      if (lastOpenPos !== -1) {
        const textBeforeOpen = currentValue.substring(0, lastOpenPos);
        const newValue = textBeforeOpen + `{{${placeholderName}}}` + textAfterCursor;
        setGenericPlaceholderFieldValue(type, newValue);

        nextTick(() => {
          const newCursorPos = textBeforeOpen.length + placeholderName.length + 4;
          textarea.setSelectionRange(newCursorPos, newCursorPos);
          textarea.focus();
        });
        return;
      }
    }

    // 直接在光标位置插入完整占位符
    const newValue = textBeforeCursor + `{{${placeholderName}}}` + textAfterCursor;
    setGenericPlaceholderFieldValue(type, newValue);

    nextTick(() => {
      const newCursorPos = cursorPos + placeholderName.length + 4;
      textarea.setSelectionRange(newCursorPos, newCursorPos);
      textarea.focus();
    });
  });
};

// 设置上下文模板 textarea 事件监听
// The wrapper is mounted once. Vue owns this one listener even when a
// v-if replaces a textarea, so new prompt fields need no manual rebinding.
function onPromptKeydown(event: KeyboardEvent) {
  if (props.readOnly || !props.visible || event.isComposing || !event.target) return;
  if (!['ArrowDown', 'ArrowUp', 'Enter', 'Tab', 'Escape'].includes(event.key)) return;
  const handle = (items: PlaceholderDefinition[], index: number, select: (index: number) => void,
    insert: (name: string) => void, close: () => void) => {
    if (!items.length) return;
    event.preventDefault();
    event.stopPropagation();
    if (event.key === 'Escape') close();
    else if (event.key === 'ArrowDown') select((index + 1) % items.length);
    else if (event.key === 'ArrowUp') select((index + items.length - 1) % items.length);
    else if (items[index]) insert(items[index].name);
  };
  if (showPlaceholderPopup.value && event.target === getTextareaElement()) {
    return handle(filteredPlaceholders.value, selectedPlaceholderIndex.value,
      index => { selectedPlaceholderIndex.value = index; }, name => insertPlaceholder(name, true), clearPromptPopups);
  }
  if (showContextPlaceholderPopup.value && event.target === getContextTemplateTextareaElement()) {
    return handle(filteredContextPlaceholders.value, selectedContextPlaceholderIndex.value,
      index => { selectedContextPlaceholderIndex.value = index; }, name => insertContextPlaceholder(name, true), clearPromptPopups);
  }
  for (const [type, popup, items] of [
    ['intent', intentPromptPopup, filteredIntentPlaceholders],
    ['rewriteSystem', rewriteSystemPopup, filteredRewriteSystemPlaceholders],
    ['rewriteUser', rewriteUserPopup, filteredRewriteUserPlaceholders],
    ['fallback', fallbackPromptPopup, filteredFallbackPlaceholders],
  ] as const) {
    if (!popup.value.show || event.target !== getGenericTextareaElement(type)) continue;
    return handle(items.value, popup.value.selectedIndex, index => { popup.value.selectedIndex = index; },
      name => insertGenericPlaceholder(type, name, true), clearPromptPopups);
  }
}

function clearPromptPopups() {
  clearTimeout(placeholderPopupTimer);
  clearTimeout(contextPlaceholderPopupTimer);
  placeholderPopupTimer = contextPlaceholderPopupTimer = null;
  showPlaceholderPopup.value = showContextPlaceholderPopup.value = false;
  placeholderPrefix.value = contextPlaceholderPrefix.value = '';
  for (const popup of [intentPromptPopup, rewriteSystemPopup, rewriteUserPopup, fallbackPromptPopup]) {
    if (popup.value.timer != null) clearTimeout(popup.value.timer);
    popup.value.timer = null;
    popup.value.show = false;
    popup.value.prefix = '';
  }
}

watch([() => props.visible, () => props.readOnly, currentSection, activePromptAnchor], clearPromptPopups);

// 处理点击占位符标签
const handlePlaceholderClick = (type: 'system' | 'context' | 'rewriteSystem' | 'rewriteUser' | 'fallback' | 'intent', placeholderName: string) => {
  if (props.readOnly || !props.visible) return;
  if (type === 'system') {
    insertPlaceholder(placeholderName);
  } else if (type === 'context') {
    insertContextPlaceholder(placeholderName);
  } else {
    insertGenericPlaceholder(type, placeholderName);
  }
};

// 模板选择处理函数
const handleSystemPromptTemplateSelect = (template: PromptTemplate) => {
  formData.value.config.system_prompt = template.content;
  formData.value.config.system_prompt_id = template.id;
};

// Agent 系统提示词的"恢复默认"：
// 当前选中了非 custom 的智能体类型时，"默认"应当是该类型预设绑定的提示词
// （比如 Wiki 问答 → wiki_researcher），而不是 agent_system_prompt 模板表里
// 全局 default: true 的那一条。只有当类型为 custom 或找不到预设绑定的模板时，
// 才回退到 PromptTemplateSelector 传来的全局默认模板。
const handleAgentSystemPromptResetDefault = (fallback: PromptTemplate) => {
  const typeId = agentType.value;
  if (typeId && typeId !== 'custom') {
    const preset = agentTypePresets.value.find(p => p.id === typeId);
    const presetPromptId = preset?.config?.system_prompt_id;
    if (presetPromptId) {
      const tmpl = agentSystemPromptTemplates.value.find(t => t.id === presetPromptId);
      if (tmpl && typeof tmpl.content === 'string') {
        formData.value.config.system_prompt = tmpl.content;
        formData.value.config.system_prompt_id = tmpl.id;
        return;
      }
    }
  }
  // Fallback：没有合适的类型预设，用 PromptTemplateSelector 找到的全局默认
  formData.value.config.system_prompt = fallback.content;
  formData.value.config.system_prompt_id = fallback.id;
};

const handleContextTemplateSelect = (template: PromptTemplate) => {
  formData.value.config.context_template = template.content;
  formData.value.config.context_template_id = template.id;
};

const handleRewriteTemplateSelect = (template: PromptTemplate) => {
  // Rewrite templates contain both content (system) and user fields
  formData.value.config.rewrite_prompt_system = template.content;
  if (template.user) {
    formData.value.config.rewrite_prompt_user = template.user;
  }
};

const handleFallbackResponseTemplateSelect = (template: PromptTemplate) => {
  formData.value.config.fallback_response = template.content;
};

const handleFallbackPromptTemplateSelect = (template: PromptTemplate) => {
  formData.value.config.fallback_prompt = template.content;
};

// 辅助函数：检查提示词是否包含指定占位符
const hasPlaceholder = (text: string | undefined, placeholder: string): boolean => {
  if (!text) return false;
  return text.includes(`{{${placeholder}}}`);
};

async function verifyRoleChanges(id: string, submitted: CustomAgentConfig,
  expectedPolicy?: CollaborationPolicyView | null): Promise<boolean> {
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

const handleSave = async () => {
  if (editorInitializing.value || saving.value || props.readOnly || !props.visible || reloading.value || externalChange.value === 'deleted') return;
  if (skillSyncFailed.value) {
    currentSection.value = 'skills'
    MessagePlugin.warning(t('settings.skills.center.stale'))
    return
  }
  const generation = editorInitializationGeneration;
  // 验证必填项（内置智能体不验证名称和系统提示词）
  if (!isBuiltinAgent.value) {
    if (!formData.value.name || !formData.value.name.trim()) {
      MessagePlugin.error(t('agent.editor.nameRequired'));
      currentSection.value = 'basic';
      return;
    }

    // 自定义智能体必须填写系统提示词
    if (!formData.value.config.system_prompt || !formData.value.config.system_prompt.trim()) {
      MessagePlugin.error(t('agent.editor.systemPromptRequired'));
      currentSection.value = 'prompts';
      return;
    }

    // 自定义智能体普通模式必须填写上下文模板
    if (!isAgentMode.value && (!formData.value.config.context_template || !formData.value.config.context_template.trim())) {
      MessagePlugin.error(t('agent.editor.contextTemplateRequired'));
      currentSection.value = 'prompts';
      return;
    }
  }

  // 校验占位符（普通模式 + 开启多轮对话改写）
  if (!isAgentMode.value && formData.value.config.multi_turn_enabled && formData.value.config.enable_rewrite) {
    const rewritePrompt = formData.value.config.rewrite_prompt_user || '';
    // 只有用户自定义了改写提示词时才校验
    if (rewritePrompt.trim()) {
      if (!hasPlaceholder(rewritePrompt, 'query')) {
        MessagePlugin.error(t('agent.editor.queryMissingInRewrite'));
        currentSection.value = 'prompts';
        return;
      }
    }
  }

  // 校验占位符（兜底策略为模型生成时）
  if (!isAgentMode.value && formData.value.config.fallback_strategy === 'model') {
    const fallbackPrompt = formData.value.config.fallback_prompt || '';
    // 只有用户自定义了兜底提示词时才校验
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

  // 校验 VLM 模型（当图片上传启用时必填）
  if (formData.value.config.image_upload_enabled && !formData.value.config.vlm_model_id) {
    MessagePlugin.error(t('agentEditor.imageUpload.vlmModelRequired'));
    currentSection.value = 'multimodal';
    return;
  }

  // ReRank 模型按运行范围按需使用：知识库范围为 none，或未启用
  // search_knowledge 时不需要；其余情况由对话入口在使用前给出明确提示。

  // Normalize only the outbound copy. Validation and failed requests must
  // preserve the draft, including whitespace, disabled fields and empty edits.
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

  // The parent may have narrowed knowledge, sandbox or skills after editing a member.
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
      const pins = isAgentMode.value ? Object.entries(preselected.value).map(([id, bundle_sha256]) => ({ id, bundle_sha256 })) : []
      const result: any = await createAgent(payload);
      if (generation !== editorInitializationGeneration || !props.visible) return;
      const created = result?.data as CustomAgent | undefined;
      if (!created?.id) {
        throw new Error(result?.message || t('agent.messages.saveFailed'));
      }
      savedAgent.value = created;
      formData.value.id = created.id;
      // 后端可能改写了工具列表（旧名称映射、移除由其他设置控制的工具），与之同步，
      // 避免再次保存时重复提示。
      if (Array.isArray(created.config?.allowed_tools)) {
        formData.value.config.allowed_tools = normalizeLegacyToolNames(created.config.allowed_tools);
        storedToolNames.value = [...formData.value.config.allowed_tools];
        keepAllowedToolsUnset.value = false;
      }
      // Creation and activation are separate transactions. Keep the saved ID
      // even if activation fails so retrying cannot create a second agent.
      let activationFailed = false
      if (pins.length) {
        pendingSkills.value = Object.fromEntries(pins.map(pin => [pin.id, pin.bundle_sha256]))
        try {
          const batch = skillGrantSnapshot('grant', [created.id], pins)
          if (!batch || created.id !== grantAgentId.value) throw new Error('scope')
          await changeSkillGrants({ ...batch, action: 'enable' })
        } catch (error) {
          if (generation !== editorInitializationGeneration || !props.visible) return
          activationFailed = true
          MessagePlugin.warning(t('settings.skills.center.' + skillActivationError(error)))
        }
        if (generation !== editorInitializationGeneration || !props.visible) return
        skillSyncFailed.value = true
      }
      await refreshBindings()
      if (generation !== editorInitializationGeneration || !props.visible) return
      if (pins.length) {
        activationFailed ||= Object.keys(pendingSkills.value).length > 0
        if (!skillSyncFailed.value) {
          created.config.skills_selection_mode = formData.value.config.skills_selection_mode
          created.config.selected_skills = [...formData.value.config.selected_skills]
        }
      }
      modalShell.markClean();
      markContextualGuideDone('agentCreate')
      currentSection.value = activationFailed || skillSyncFailed.value ? 'skills' : 'basic';
      void loadAgentIntegrationCounts(created.id);
      // Bind the created ID before readback. A failed verification must never repeat POST.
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
        // Refresh the list without replaying the write or closing over an unconfirmed change.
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
  activeAgentTypePreset,
  activePromptAnchor,
  addStarterSuggestion,
  agentEmbedChannelCount,
  agentIMChannelCount,
  agentMode,
  agentType,
  agentTypePresetDescription,
  agentTypePresets,
  agentTypeSelectOptions,
  allModels,
  authStore,
  availableFileTypes,
  availablePlaceholders,
  backendLabel,
  canAssistEditor,
  canCoordinate,
  canEnableSkills,
  canInstallSkillRow,
  canInstallSkills,
  canPreselect,
  canUpgradeSkillRow,
  catalogReady,
  catalogSkillGroups,
  contextPopupStyle,
  contextTemplatePlaceholder,
  contextTemplatePlaceholders,
  contextTemplateTextareaRef,
  conversationSectionDesc,
  copyAgentId,
  currentIntentTemplate,
  currentIntentTemplateDesc,
  currentSection,
  defaultFallbackPrompt,
  defaultFallbackResponse,
  defaultRewritePromptSystem,
  defaultRewritePromptUser,
  editorAgent,
  editorInitializing,
  editorMode,
  effectiveDefaultMaxCompletionTokens,
  effectiveTools,
  expertOwner,
  externalRevision,
  fallbackPlaceholders,
  fallbackPromptPopup,
  fallbackPromptTextareaRef,
  filteredContextPlaceholders,
  filteredFallbackPlaceholders,
  filteredIntentPlaceholders,
  filteredMyKbOptions,
  filteredPlaceholders,
  filteredRewriteSystemPlaceholders,
  filteredRewriteUserPlaceholders,
  filteredSharedKbOptions,
  followUpCategoryOptions,
  followUpSuggestionModeOptions,
  formData,
  gotoIntegrations,
  grantAgentId,
  grantItem,
  groupedAvailableTools,
  handleAddModel,
  handleAgentSystemPromptResetDefault,
  handleContextTemplateInput,
  handleContextTemplateSelect,
  handleFallbackPromptInput,
  handleFallbackPromptTemplateSelect,
  handleFallbackResponseTemplateSelect,
  handleIntentPromptInput,
  handlePlaceholderClick,
  handlePromptInput,
  handleRewriteSystemInput,
  handleRewriteTemplateSelect,
  handleRewriteUserInput,
  handleSystemPromptTemplateSelect,
  hasFaqKnowledgeBase,
  hasKnowledgeBase,
  hasPromptOption,
  hasSandboxSelected,
  highlightedField,
  hostOnly,
  imageStorageOptions,
  inactiveToolCount,
  insertContextPlaceholder,
  insertGenericPlaceholder,
  insertPlaceholder,
  installCatalogToCurrent,
  installingCatalogId,
  installsAnUpgrade,
  intentEditorValue,
  intentPromptPopup,
  intentPromptTemplates,
  intentPromptTextareaRef,
  isAgentMode,
  isBuiltinAgent,
  isIntentCustomized,
  isPostCreateSession,
  isSkillBusy,
  kbSelectionMode,
  loadTeamResources,
  maxCompletionTokensMode,
  maxIterationsMode,
  mcpOptions,
  mcpSelectionMode,
  needsRerankModel,
  onAgentTypeChange,
  openSkillInstallProgress,
  openSkillSettings,
  pendingSkills,
  placeholderData,
  popupStyle,
  preselected,
  promptNavItems,
  promptTextareaRef,
  ragKbCount,
  readOnly: computed(() => props.readOnly),
  reasoningEffortLevel,
  reasoningEffortOptions,
  refreshBindings,
  removeStarterSuggestion,
  resetCurrentIntentPrompt,
  rewritePlaceholders,
  rewriteSystemPlaceholders,
  rewriteSystemPopup,
  rewriteSystemTextareaRef,
  rewriteUserPopup,
  rewriteUserTextareaRef,
  sandboxConfigOptions,
  sandboxTargetLine,
  saving,
  selectedChatModel,
  selectedChatModelAlwaysThinks,
  selectedChatModelCanThink,
  selectedContextPlaceholderIndex,
  selectedIntent,
  selectedPlaceholderIndex,
  selectedSandboxSummary,
  showCatalogSkillList,
  showContextPlaceholderPopup,
  showGrantCopy,
  showMcpServiceSelect,
  showPlaceholderPopup,
  showRerankModelField,
  showRoleSettings,
  showSkillAdd,
  showSkillCollections,
  showTeamSettings,
  skillCatalog,
  skillStatusHint,
  skillStatusIcon,
  skillSyncFailed,
  skillUpgradeHint,
  skillsSelectionHint,
  skillsSelectionMode,
  starterSuggestionModeOptions,
  storedExtras,
  suggestionTab,
  systemPromptPlaceholder,
  teamResources,
  togglePreselection,
  uiStore,
  webSearchProviderList,
  wikiKbCount,
});
</script>

<style lang="less">
@import './editor/agent-editor-shared.less';
</style>

<!-- Non-scoped styles: TDesign teleports the popup outside this component, so
     scoped selectors can't reach .agent-type-popup .t-select-option. -->
<style lang="less">
.reasoning-level-select-popup {
  padding: 4px;

  .t-select-option {
    height: auto !important;
    padding: 6px 10px;
    border-radius: var(--app-radius-sm);
    margin: 2px 0;
    white-space: normal;
  }
}

.reasoning-level-option {
  display: flex;
  flex-direction: column;
  gap: 2px;
  line-height: 1.35;
  min-width: 0;

  &__title {
    font-size: var(--app-text-md);
    color: var(--td-text-color-primary);
  }

  &__hint {
    font-size: var(--app-text-sm);
    color: var(--td-text-color-placeholder);
    word-break: break-word;
  }
}

.agent-type-popup {
  .t-select-option {
    // 默认 option 是 32px 单行；我们要双行显示，取消固定高度并放宽 padding
    height: auto !important;
    min-height: 48px;
    line-height: 1.4;
    padding: 8px 12px;
    white-space: normal;
  }
}

.sandbox-config-select-popup {
  .t-select-option {
    height: auto;
    padding: 6px 10px;
  }
}

.agent-type-option {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
  width: 100%;
}

.agent-type-option-label {
  font-size: var(--app-text-md);
  font-weight: 500;
  color: var(--td-text-color-primary);
  line-height: 1.4;
}

.agent-type-option-desc {
  font-size: var(--app-text-sm);
  color: var(--td-text-color-secondary);
  line-height: 1.4;
  white-space: normal;
  overflow-wrap: break-word;
}
</style>
