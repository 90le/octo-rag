import { inject, provide, type ComputedRef, type InjectionKey, type Ref } from 'vue'
import type {
  AgentType, AgentTypePreset, CustomAgent, CustomAgentConfig, KBCapabilities,
  PlaceholderDefinition, PlaceholdersResponse,
} from '@/api/agent'
import type { ModelConfig } from '@/api/model'
import type { SkillCatalogItem, SkillGrant } from '@/api/skill'
import type { PromptTemplate, SandboxConfigRecord } from '@/api/system'
import type { WebSearchProviderEntity } from '@/api/web-search-provider'
import type { useAuthStore } from '@/stores/auth'
import type { useUIStore } from '@/stores/ui'
import type { AgentNotReadyReasonKey } from '@/utils/agent-readiness'
import type { EditorToolOption, StoredExtraTool } from '@/utils/agent-tool-list'
import type { TeamResources } from '@/utils/agentTeam'
import type { ReasoningLevel } from '@/utils/reasoningEffort'

export type AgentEditorSectionKey =
  | 'basic'
  | 'prompts'
  | 'collaboration'
  | 'model'
  | 'multimodal'
  | 'conversation'
  | 'suggestions'
  | 'tools'
  | 'mcp'
  | 'skills'
  | 'knowledge'
  | 'websearch'
  | 'retrieval'
  | 'share'

/**
 * Distinguishes how changes inside each editor section persist:
 * - `draft`: saved together when clicking the bottom Save button.
 * - `mixed`: combines draft form fields with independently persisted grants or policies.
 * - `instant`: persisted immediately via dedicated endpoints outside the main Save button.
 */
export type SectionSaveSemantics = 'draft' | 'mixed' | 'instant'

export const SECTION_SAVE_SEMANTICS: Record<AgentEditorSectionKey, SectionSaveSemantics> = {
  basic: 'draft',
  prompts: 'draft',
  collaboration: 'mixed',
  model: 'draft',
  multimodal: 'draft',
  conversation: 'draft',
  suggestions: 'draft',
  tools: 'draft',
  mcp: 'draft',
  skills: 'mixed',
  knowledge: 'draft',
  websearch: 'draft',
  retrieval: 'draft',
  share: 'instant',
}

// File extensions offered in the agent-level chat attachment parsing policy.
export const CHAT_PARSER_EXTENSIONS: string[] = [
  'pdf', 'doc', 'docx', 'wps', 'xls', 'xlsx', 'et', 'ppt', 'pptx', 'dps', 'epub', 'mhtml',
  'txt', 'md', 'markdown', 'csv', 'json', 'xml', 'html', 'yaml', 'yml', 'log',
  'jpg', 'jpeg', 'png', 'gif', 'bmp', 'tiff', 'webp',
]

export function getSectionSaveSemantics(section: AgentEditorSectionKey): SectionSaveSemantics {
  return SECTION_SAVE_SEMANTICS[section]
}

// Existing agents may omit defaults. The editor normalizes these controls
// before rendering, including null allowed_tools (which means server defaults).
export type AgentEditorDraft = Partial<CustomAgent> & {
  name: string
  description: string
  is_builtin: boolean
  config: CustomAgentConfig & Required<Pick<CustomAgentConfig,
    'agent_mode' | 'agent_type' | 'system_prompt' | 'context_template' |
    'model_id' | 'max_iterations' | 'max_completion_tokens' | 'question_suggestions' |
    'knowledge_bases' | 'mcp_services' | 'selected_skills' | 'supported_file_types' |
    'chat_parser_engine_rules' | 'rewrite_prompt_system' | 'rewrite_prompt_user' | 'fallback_prompt'
  >> & { allowed_tools: string[] }
}

export type CatalogSkillRow = SkillCatalogItem & {
  grant?: SkillGrant
  installed: boolean
  selectable: boolean
  installStatus: string
  installEnabled: boolean
  upgradable: boolean
  installVersion: string
  servedNote: string
}

export type GenericPlaceholderType = 'rewriteSystem' | 'rewriteUser' | 'fallback' | 'intent'

type PopupStyle = { top: string; left: string }
type TextareaRef = Ref<{ $el: HTMLElement } | null>

export interface PlaceholderPopupState {
  show: boolean
  selectedIndex: number
  prefix: string
  style: PopupStyle
  timer: ReturnType<typeof setTimeout> | null
  fieldKey: string
  placeholders: PlaceholderDefinition[]
}

type SelectOption = { value: string; label: string; disabled?: boolean }
type KnowledgeOption = SelectOption & {
  type?: 'document' | 'faq'
  count?: number
  shared?: boolean
  orgName?: string
  ragEnabled?: boolean
  wikiEnabled?: boolean
  capabilities?: KBCapabilities
  disabledReason: string
}

type SelectionMode = NonNullable<CustomAgentConfig['kb_selection_mode']>
type InsertPlaceholder = (name: string, fromPopup?: boolean) => void
type PickTemplate = (template: PromptTemplate) => void

export interface AgentEditorCoreContext {
  authStore: ReturnType<typeof useAuthStore>
  uiStore: ReturnType<typeof useUIStore>
  currentSection: Ref<string>
  editorMode: ComputedRef<'create' | 'edit'>
  editorAgent: ComputedRef<CustomAgent | null>
  editorInitializing: Ref<boolean>
  isAgentMode: ComputedRef<boolean>
  isBuiltinAgent: ComputedRef<boolean>
  isPostCreateSession: ComputedRef<boolean>
  readOnly: ComputedRef<boolean>
  saving: Ref<boolean>
  formData: Ref<AgentEditorDraft>
  agentMode: Ref<NonNullable<CustomAgentConfig['agent_mode']>>
  kbSelectionMode: Ref<SelectionMode>
  mcpSelectionMode: Ref<SelectionMode>
  skillsSelectionMode: Ref<SelectionMode>
  hasKnowledgeBase: ComputedRef<boolean>
  needsRerankModel: ComputedRef<boolean>
}

interface PromptControls {
  promptNavItems: ComputedRef<{ key: string; label: string; customized?: boolean }[]>
  activePromptAnchor: Ref<string>
  canAssistEditor: ComputedRef<boolean>
  selectedIntent: Ref<string>
  intentEditorValue: Ref<string>
  intentPromptTemplates: Ref<PromptTemplate[]>
  currentIntentTemplate: ComputedRef<PromptTemplate | undefined>
  currentIntentTemplateDesc: ComputedRef<string>
  isIntentCustomized: (intentId: string) => boolean
  resetCurrentIntentPrompt: () => void
  defaultFallbackPrompt: Ref<string>
  defaultFallbackResponse: Ref<string>
  defaultRewritePromptSystem: Ref<string>
  defaultRewritePromptUser: Ref<string>
  handleAgentSystemPromptResetDefault: PickTemplate
  handleContextTemplateSelect: PickTemplate
  handleFallbackPromptTemplateSelect: PickTemplate
  handleFallbackResponseTemplateSelect: PickTemplate
  handleRewriteTemplateSelect: PickTemplate
  handleSystemPromptTemplateSelect: PickTemplate
  handlePromptInput: () => void
  handleContextTemplateInput: () => void
  handleFallbackPromptInput: () => void
  handleIntentPromptInput: () => void
  handleRewriteSystemInput: () => void
  handleRewriteUserInput: () => void
  systemPromptPlaceholder: ComputedRef<string>
  contextTemplatePlaceholder: ComputedRef<string>
  placeholderData: Ref<Omit<PlaceholdersResponse, 'all'>>
  availablePlaceholders: ComputedRef<PlaceholderDefinition[]>
  contextTemplatePlaceholders: ComputedRef<PlaceholderDefinition[]>
  fallbackPlaceholders: ComputedRef<PlaceholderDefinition[]>
  rewritePlaceholders: ComputedRef<PlaceholderDefinition[]>
  rewriteSystemPlaceholders: ComputedRef<PlaceholderDefinition[]>
  filteredContextPlaceholders: ComputedRef<PlaceholderDefinition[]>
  filteredFallbackPlaceholders: ComputedRef<PlaceholderDefinition[]>
  filteredIntentPlaceholders: ComputedRef<PlaceholderDefinition[]>
  filteredPlaceholders: ComputedRef<PlaceholderDefinition[]>
  filteredRewriteSystemPlaceholders: ComputedRef<PlaceholderDefinition[]>
  filteredRewriteUserPlaceholders: ComputedRef<PlaceholderDefinition[]>
  promptTextareaRef: TextareaRef
  contextTemplateTextareaRef: TextareaRef
  fallbackPromptTextareaRef: TextareaRef
  intentPromptTextareaRef: TextareaRef
  rewriteSystemTextareaRef: TextareaRef
  rewriteUserTextareaRef: TextareaRef
  popupStyle: Ref<PopupStyle>
  contextPopupStyle: Ref<PopupStyle>
  fallbackPromptPopup: Ref<PlaceholderPopupState>
  intentPromptPopup: Ref<PlaceholderPopupState>
  rewriteSystemPopup: Ref<PlaceholderPopupState>
  rewriteUserPopup: Ref<PlaceholderPopupState>
  selectedPlaceholderIndex: Ref<number>
  selectedContextPlaceholderIndex: Ref<number>
  showPlaceholderPopup: Ref<boolean>
  showContextPlaceholderPopup: Ref<boolean>
  handlePlaceholderClick: (type: 'system' | 'context' | GenericPlaceholderType, name: string) => void
  insertContextPlaceholder: InsertPlaceholder
  insertPlaceholder: InsertPlaceholder
  insertGenericPlaceholder: (type: GenericPlaceholderType, name: string, fromPopup?: boolean) => void
}

interface SkillControls {
  canEnableSkills: ComputedRef<boolean>
  canInstallSkills: ComputedRef<boolean>
  hostOnly: ComputedRef<boolean>
  hasSandboxSelected: ComputedRef<boolean>
  hasPromptOption: ComputedRef<boolean>
  catalogReady: Ref<boolean>
  catalogSkillGroups: ComputedRef<{ key: 'ready' | 'pending'; label: string; skills: CatalogSkillRow[] }[]>
  skillCatalog: Ref<SkillCatalogItem[]>
  skillSyncFailed: Ref<boolean>
  grantAgentId: ComputedRef<string | undefined>
  grantItem: Ref<SkillCatalogItem | null>
  preselected: Ref<Record<string, string>>
  pendingSkills: Ref<Record<string, string>>
  showCatalogSkillList: ComputedRef<boolean>
  showGrantCopy: Ref<boolean>
  showSkillAdd: Ref<boolean>
  showSkillCollections: Ref<boolean>
  installingCatalogId: Ref<string>
  skillsSelectionHint: ComputedRef<string>
  skillStatusHint: (skill: CatalogSkillRow) => string
  skillStatusIcon: (skill: CatalogSkillRow) => string
  skillUpgradeHint: (skill: CatalogSkillRow) => string
  isSkillBusy: (skill: CatalogSkillRow) => boolean
  canInstallSkillRow: (skill: CatalogSkillRow) => boolean
  canUpgradeSkillRow: (skill: CatalogSkillRow) => boolean
  installsAnUpgrade: (skill: CatalogSkillRow) => boolean
  installCatalogToCurrent: (skill: CatalogSkillRow) => Promise<void>
  openSkillInstallProgress: (skill: CatalogSkillRow) => Promise<void>
  openSkillSettings: () => void
  canPreselect: (skill: SkillCatalogItem) => boolean
  togglePreselection: (skill: SkillCatalogItem) => void
  refreshBindings: () => Promise<void>
  sandboxConfigOptions: ComputedRef<SandboxConfigRecord[]>
  selectedSandboxSummary: ComputedRef<string>
  sandboxTargetLine: (cfg: SandboxConfigRecord) => string
  backendLabel: (type: string) => string
}

export interface AgentEditorContext extends AgentEditorCoreContext, PromptControls, SkillControls {
  agentType: Ref<AgentType>
  activeAgentTypePreset: ComputedRef<AgentTypePreset | null>
  agentTypePresets: Ref<AgentTypePreset[]>
  agentTypePresetDescription: (preset: AgentTypePreset) => string
  agentTypeSelectOptions: ComputedRef<{ value: AgentType; label: string; desc: string }[]>
  onAgentTypeChange: (value: AgentType) => void
  copyAgentId: () => Promise<void>
  agentEmbedChannelCount: Ref<number>
  agentIMChannelCount: Ref<number>
  gotoIntegrations: (tab: 'im' | 'embed') => void
  expertOwner: ComputedRef<CustomAgent | null>
  externalRevision: Ref<number>
  canCoordinate: ComputedRef<boolean>
  teamResources: ComputedRef<TeamResources>
  loadTeamResources: () => Promise<void>
  showRoleSettings: ComputedRef<boolean>
  showTeamSettings: ComputedRef<boolean>

  allModels: Ref<ModelConfig[]>
  handleAddModel: (subSection: string) => void
  selectedChatModel: ComputedRef<ModelConfig | undefined>
  selectedChatModelAlwaysThinks: ComputedRef<boolean>
  selectedChatModelCanThink: ComputedRef<boolean>
  showRerankModelField: ComputedRef<boolean>
  highlightedField: Ref<AgentNotReadyReasonKey | null>
  effectiveDefaultMaxCompletionTokens: ComputedRef<number>
  maxCompletionTokensMode: Ref<'custom' | 'default'>
  maxIterationsMode: Ref<'limit' | 'unlimited'>
  reasoningEffortLevel: Ref<ReasoningLevel>
  reasoningEffortOptions: ComputedRef<ReasoningLevel[]>
  availableFileTypes: (SelectOption & { description: string })[]
  imageStorageOptions: ComputedRef<SelectOption[]>

  conversationSectionDesc: ComputedRef<string>
  suggestionTab: Ref<'starters' | 'followUps'>
  starterSuggestionModeOptions: ComputedRef<SelectOption[]>
  followUpCategoryOptions: ComputedRef<SelectOption[]>
  followUpSuggestionModeOptions: ComputedRef<SelectOption[]>
  addStarterSuggestion: () => void
  removeStarterSuggestion: (index: number) => void

  effectiveTools: ComputedRef<{ value: string; label: string; reason?: string; active: boolean }[]>
  groupedAvailableTools: ComputedRef<{
    key: string
    label: string
    tools: (EditorToolOption & { disabledReason?: string })[]
  }[]>
  storedExtras: ComputedRef<StoredExtraTool[]>
  inactiveToolCount: ComputedRef<number>
  showMcpServiceSelect: ComputedRef<boolean>
  mcpOptions: ComputedRef<SelectOption[]>
  hasFaqKnowledgeBase: ComputedRef<boolean>
  ragKbCount: ComputedRef<number>
  wikiKbCount: ComputedRef<number>
  filteredMyKbOptions: ComputedRef<KnowledgeOption[]>
  filteredSharedKbOptions: ComputedRef<KnowledgeOption[]>
  webSearchProviderList: Ref<WebSearchProviderEntity[]>
}

export const AGENT_EDITOR_CONTEXT_KEY: InjectionKey<AgentEditorContext> = Symbol('AgentEditorContext')

export function provideAgentEditorContext(ctx: AgentEditorContext): void {
  provide(AGENT_EDITOR_CONTEXT_KEY, ctx)
}

export function useAgentEditorContext(): AgentEditorContext {
  const ctx = inject(AGENT_EDITOR_CONTEXT_KEY)
  if (!ctx) {
    throw new Error('useAgentEditorContext() must be called inside AgentEditorModal')
  }
  return ctx
}
