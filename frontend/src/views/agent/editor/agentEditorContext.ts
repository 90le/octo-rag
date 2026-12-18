import { inject, provide, type ComputedRef, type InjectionKey, type Ref } from 'vue'
import type { CustomAgent } from '@/api/agent'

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

// Core strongly-typed reactive state shared across all extracted editor sections.
export interface AgentEditorCoreContext {
  currentSection: Ref<string>
  editorMode: ComputedRef<'create' | 'edit'>
  editorAgent: ComputedRef<CustomAgent | null | undefined>
  isAgentMode: ComputedRef<boolean>
  isBuiltinAgent: ComputedRef<boolean>
  isPostCreateSession: ComputedRef<boolean>
  readOnly: ComputedRef<boolean>
  saving: Ref<boolean>
  formData: Ref<any>
  agentMode: Ref<string>
  kbSelectionMode: Ref<string>
  mcpSelectionMode: Ref<string>
  skillsSelectionMode: Ref<string>
  hasKnowledgeBase: ComputedRef<boolean>
  needsRerankModel: ComputedRef<boolean>
}

// Section subcomponents destructure reactive refs and callbacks provided by
// AgentEditorModal.vue so Vue template auto-unwrapping works identically.
export type AgentEditorContext = AgentEditorCoreContext & Record<string, any>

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
