import { computed, ref, type ComputedRef, type Ref } from 'vue';
import type {
  AgentToolCatalog,
  AgentType,
  AgentTypeKBFilter,
  AgentTypePreset,
  KBCapabilities,
} from '@/api/agent';
import type { PromptTemplate } from '@/api/system';
import {
  allowedToolsToSave as allowedToolsForSave,
  buildToolOptions,
  effectiveToolSelection,
  storedExtraTools,
} from '../../../utils/agent-tool-list';
import { normalizeLegacyToolNames } from '../../../utils/legacy-tool-names';
import {
  deriveKbFilterFromTools,
  type RequirementMissKind,
  type ScopeCapabilities,
} from '../../../utils/tool-capabilities';
import type { AgentEditorDraft } from './agentEditorContext';
import { buildToolGroups, buildToolTexts } from './agentEditorDefaults';

export interface EditorKbOption {
  label: string;
  value: string;
  type?: 'document' | 'faq';
  count?: number;
  shared?: boolean;
  orgName?: string;
  ragEnabled?: boolean;
  wikiEnabled?: boolean;
  capabilities?: KBCapabilities;
}

export interface UseAgentToolsAndKbParams {
  formData: Ref<AgentEditorDraft>;
  kbSelectionMode: Ref<'all' | 'selected' | 'none'>;
  agentMode: Ref<'quick-answer' | 'smart-reasoning'>;
  isAgentMode: ComputedRef<boolean>;
  agentSystemPromptTemplates: Ref<PromptTemplate[]>;
  t: (key: string, params?: Record<string, unknown>) => string;
  i18nLocale: Ref<string>;
  MessagePlugin: { warning: (msg: string, duration?: number) => void };
}

export function useAgentToolsAndKb({
  formData,
  kbSelectionMode,
  agentMode,
  isAgentMode,
  agentSystemPromptTemplates,
  t,
  i18nLocale,
  MessagePlugin,
}: UseAgentToolsAndKbParams) {
  const kbOptions = ref<EditorKbOption[]>([]);
  const agentTypePresets = ref<AgentTypePreset[]>([]);
  const agentToolCatalog = ref<AgentToolCatalog | null>(null);
  const storedToolNames = ref<string[]>([]);
  const keepAllowedToolsUnset = ref(false);

  const toolTexts = computed(() => buildToolTexts(t));
  const toolGroups = computed(() => buildToolGroups(t));

  const myKbOptions = computed(() => kbOptions.value.filter(kb => !kb.shared));
  const sharedKbOptions = computed(() => kbOptions.value.filter(kb => kb.shared));

  const hasKnowledgeBase = computed(() => kbSelectionMode.value !== 'none');

  const kbsInScope = computed(() => {
    if (kbSelectionMode.value === 'none') return [];
    if (kbSelectionMode.value === 'all') return kbOptions.value;
    const selectedIds = formData.value.config.knowledge_bases || [];
    return kbOptions.value.filter(kb => selectedIds.includes(kb.value));
  });

  const hasRagKnowledgeBase = computed(() => kbsInScope.value.some(kb => kb.ragEnabled));
  const hasWikiKnowledgeBase = computed(() => kbsInScope.value.some(kb => kb.wikiEnabled));

  const ragKbCount = computed(() => kbsInScope.value.filter(kb => kb.ragEnabled).length);
  const wikiKbCount = computed(() => kbsInScope.value.filter(kb => kb.wikiEnabled).length);

  const hasFaqKnowledgeBase = computed(() => {
    if (kbSelectionMode.value === 'none') return false;
    if (kbSelectionMode.value === 'all') {
      return kbOptions.value.some(kb => kb.type === 'faq');
    }
    const selectedKbIds = formData.value.config.knowledge_bases || [];
    return kbOptions.value.some(kb => selectedKbIds.includes(kb.value) && kb.type === 'faq');
  });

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
        if (kb.ragEnabled) { scope.vector = true; scope.keyword = true; }
        if (kb.wikiEnabled) scope.wiki = true;
        if (kb.type === 'faq') scope.faq = true;
      }
    }
    return scope;
  });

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

  const allowedToolsToSave = (): string[] | null =>
    allowedToolsForSave(formData.value.config.allowed_tools || [], keepAllowedToolsUnset.value);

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

  const storedExtras = computed(() => storedExtraTools(
    agentToolCatalog.value,
    [...storedToolNames.value, ...(formData.value.config.allowed_tools || [])],
    formData.value.config.allowed_tools || [],
  ));

  const groupedAvailableTools = computed(() => {
    const map: Record<string, typeof availableTools.value> = {};
    for (const tool of availableTools.value) {
      const g = tool.group || 'base';
      if (!map[g]) map[g] = [];
      map[g].push(tool);
    }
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

  const inactiveToolCount = computed(() => effectiveTools.value.filter(i => !i.active).length);

  // 智能体类型预设（仅 smart-reasoning 模式下可见）
  const agentType = computed({
    get: () => (formData.value.config.agent_type as AgentType) || 'custom',
    set: (val: AgentType) => { formData.value.config.agent_type = val; },
  });

  const activeAgentTypePreset = computed<AgentTypePreset | null>(() => {
    if (!isAgentMode.value) return null;
    const id = agentType.value;
    if (!id || id === 'custom') return null;
    return agentTypePresets.value.find(p => p.id === id) || null;
  });

  const agentTypePresetLabel = (p: AgentTypePreset): string => {
    const locale = i18nLocale.value || 'default';
    return p.i18n?.[locale]?.label || p.i18n?.default?.label || p.id;
  };
  const agentTypePresetDescription = (p: AgentTypePreset): string => {
    const locale = i18nLocale.value || 'default';
    return p.i18n?.[locale]?.description || p.i18n?.default?.description || '';
  };

  const agentTypeSelectOptions = computed(() => {
    return agentTypePresets.value.map(p => ({
      value: p.id,
      label: agentTypePresetLabel(p),
      desc: agentTypePresetDescription(p),
    }));
  });

  const getPresetDefaultName = (preset: AgentTypePreset | null): string => {
    if (!preset || preset.id === 'custom') return '';
    return t('agentEditor.agentType.defaultNamePattern', { label: agentTypePresetLabel(preset) });
  };
  const getPresetDefaultDescription = (preset: AgentTypePreset | null): string => {
    if (!preset) return '';
    return agentTypePresetDescription(preset);
  };

  const isNameSystemGenerated = (name: string): boolean => {
    if (!name) return true;
    return agentTypePresets.value.some(p => getPresetDefaultName(p) === name);
  };
  const isDescriptionSystemGenerated = (desc: string): boolean => {
    if (!desc) return true;
    return agentTypePresets.value.some(p => getPresetDefaultDescription(p) === desc);
  };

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

  const effectiveKbFilter = (preset: AgentTypePreset | null): AgentTypeKBFilter | null => {
    if (!preset) return null;
    const derived = deriveKbFilterFromTools(preset.config?.allowed_tools || []);
    const yaml = preset.kb_filter;

    const anyOf = (yaml?.any_of && yaml.any_of.length > 0) ? yaml.any_of : (derived?.any_of ?? []);
    const allOf = yaml?.all_of ?? [];
    const noneOf = yaml?.none_of ?? [];
    if (anyOf.length === 0 && allOf.length === 0 && noneOf.length === 0) return null;
    return { any_of: anyOf, all_of: allOf, none_of: noneOf };
  };

  const kbSatisfiesPresetFilter = (
    kb: { capabilities?: KBCapabilities; ragEnabled?: boolean; wikiEnabled?: boolean; type?: string },
    preset: AgentTypePreset | null,
  ): { ok: boolean; reason: string } => {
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

  const kbSatisfiesQuickAnswerMode = (
    kb: { capabilities?: KBCapabilities; ragEnabled?: boolean },
  ): { ok: boolean; reason: string } => {
    if (agentMode.value !== 'quick-answer') return { ok: true, reason: '' };
    const hasRag = kb.capabilities
      ? (!!kb.capabilities.vector || !!kb.capabilities.keyword)
      : !!kb.ragEnabled;
    if (hasRag) return { ok: true, reason: '' };
    return { ok: false, reason: t('agentEditor.agentType.kbMismatch.quickAnswer') };
  };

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

  const incompatibleSelectedKbCount = computed(() => {
    if (kbSelectionMode.value !== 'selected') return 0;
    const selected = new Set(formData.value.config.knowledge_bases || []);
    return filteredKbOptionsForPreset.value.filter(kb => selected.has(kb.value) && kb.disabled).length;
  });

  const applyAgentTypePreset = (preset: AgentTypePreset | null) => {
    if (!preset || !preset.config) return;
    const c = preset.config;
    const target = formData.value.config;
    if (c.system_prompt_id !== undefined) {
      target.system_prompt_id = c.system_prompt_id;
      const tmpl = agentSystemPromptTemplates.value.find(item => item.id === c.system_prompt_id);
      if (tmpl && typeof tmpl.content === 'string') {
        target.system_prompt = tmpl.content;
      } else {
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
    if (Array.isArray(c.supported_file_types)) {
      target.supported_file_types = [...c.supported_file_types];
    } else {
      target.supported_file_types = [];
    }
    if (c.kb_selection_mode) {
      target.kb_selection_mode = c.kb_selection_mode;
      kbSelectionMode.value = c.kb_selection_mode;
    }
  };

  const onAgentTypeChange = (val: AgentType) => {
    const canOverrideName = isNameSystemGenerated(formData.value.name);
    const canOverrideDesc = isDescriptionSystemGenerated(formData.value.description);

    agentType.value = val;
    const preset = agentTypePresets.value.find(p => p.id === val) || null;
    if (val !== 'custom') {
      applyAgentTypePreset(preset);
    }

    if (canOverrideName) {
      formData.value.name = getPresetDefaultName(preset);
    }
    if (canOverrideDesc) {
      formData.value.description = getPresetDefaultDescription(preset);
    }

    if (incompatibleSelectedKbCount.value > 0) {
      MessagePlugin.warning(
        t('agentEditor.agentType.kbIncompatibleWarn', { count: incompatibleSelectedKbCount.value }),
        4000,
      );
    }
  };

  return {
    kbOptions,
    agentTypePresets,
    agentToolCatalog,
    storedToolNames,
    keepAllowedToolsUnset,
    myKbOptions,
    sharedKbOptions,
    hasKnowledgeBase,
    kbsInScope,
    hasRagKnowledgeBase,
    hasWikiKnowledgeBase,
    ragKbCount,
    wikiKbCount,
    hasFaqKnowledgeBase,
    scopeCapabilities,
    allowedToolsToSave,
    availableTools,
    storedExtras,
    groupedAvailableTools,
    effectiveTools,
    inactiveToolCount,
    agentType,
    activeAgentTypePreset,
    agentTypePresetDescription,
    agentTypeSelectOptions,
    getPresetDefaultName,
    getPresetDefaultDescription,
    filteredKbOptionsForPreset,
    filteredMyKbOptions,
    filteredSharedKbOptions,
    applyAgentTypePreset,
    onAgentTypeChange,
  };
}
