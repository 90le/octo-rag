import { computed, nextTick, ref, watch, type ComputedRef, type Ref } from 'vue';
import type { CustomAgentConfig } from '@/api/agent';
import { batchQueryKnowledge, listKnowledgeTags, searchKnowledge } from '../../api/knowledge-base';
import { listMCPServices, type MCPService } from '../../api/mcp-service';
import type { useAuthStore } from '@/stores/auth';
import type { useChatResourcesStore } from '@/stores/chatResources';
import type { useDeploymentCapabilitiesStore } from '@/stores/deploymentCapabilities';
import type { useEditorResourcesStore } from '@/stores/editorResources';
import type { useOrganizationStore } from '@/stores/organization';
import type { useSettingsStore } from '@/stores/settings';
import type { MentionItem, MentionItemType } from '@/types/mention';
import type { BrowserKnowledgeBase } from '@/utils/mentionFileBrowser';
import { deriveKbFilterForAgent, toolsConsumeFiles } from '../../utils/tool-capabilities';
import { cssViewportSize, getRootZoom, rectToCssPx } from '../../utils/zoom';

export interface UseInputMentionsParams {
  props: { embeddedMode: boolean; sessionId?: string };
  query: Ref<string>;
  settingsStore: ReturnType<typeof useSettingsStore>;
  mentionAuth: ReturnType<typeof useAuthStore>;
  orgStore: ReturnType<typeof useOrganizationStore>;
  chatResources: ReturnType<typeof useChatResourcesStore>;
  editorResources: ReturnType<typeof useEditorResourcesStore>;
  deploymentCapabilities: ReturnType<typeof useDeploymentCapabilitiesStore>;
  selectedAgentId: ComputedRef<string>;
  hasAgentConfig: ComputedRef<boolean>;
  currentAgentConfig: ComputedRef<Partial<CustomAgentConfig>>;
  agentKnowledgeBases: ComputedRef<string[]>;
  agentKBSelectionMode: ComputedRef<string | null>;
  sharedAgentKbList: Ref<Array<{ id: string; name: string; type?: string; knowledge_count?: number; chunk_count?: number }>>;
  agentMode: ComputedRef<string>;
  agentAllowedTools: ComputedRef<string[]>;
  agentSupportedFileTypes: ComputedRef<string[]>;
  agentMCPSelectionMode: ComputedRef<'all' | 'selected' | 'none'>;
  agentSkillsSelectionMode: ComputedRef<'all' | 'selected' | 'none'>;
  isKnowledgeBaseLockedByAgent: ComputedRef<boolean>;
  isKnowledgeBaseDisabledByAgent: ComputedRef<boolean>;
  isMCPAllowedByAgent: (service: MCPService) => boolean;
  isSkillAllowedByAgent: (skillName: string) => boolean;
  isKbCompatibleWithAgent: (kb: any) => boolean;
  skillTarget: ComputedRef<string>;
  showAgentModeSelector: Ref<boolean>;
  showModelSelector: Ref<boolean>;
  getTextareaEl: () => HTMLTextAreaElement | null;
  focusInput: () => Promise<void>;
  t: (key: string) => string;
  MessagePlugin: { warning: (msg: string) => void };
}

export function useInputMentions({
  props,
  query,
  settingsStore,
  mentionAuth,
  orgStore,
  chatResources,
  editorResources,
  deploymentCapabilities,
  selectedAgentId,
  hasAgentConfig,
  currentAgentConfig,
  agentKnowledgeBases,
  agentKBSelectionMode,
  sharedAgentKbList,
  agentMode,
  agentAllowedTools,
  agentSupportedFileTypes,
  agentMCPSelectionMode,
  agentSkillsSelectionMode,
  isKnowledgeBaseLockedByAgent,
  isKnowledgeBaseDisabledByAgent,
  isMCPAllowedByAgent,
  isSkillAllowedByAgent,
  isKbCompatibleWithAgent,
  skillTarget,
  showAgentModeSelector,
  showModelSelector,
  getTextareaEl,
  focusInput,
  t,
  MessagePlugin,
}: UseInputMentionsParams) {
  const showKbSelector = ref(false);
  const atButtonRef = ref<HTMLElement>();

  const showMention = ref(false);
  const mentionQuery = ref('');
  const mentionItems = ref<MentionItem[]>([]);
  const fileIdToKbId = ref<Record<string, string>>({});
  const mcpServices = ref<MCPService[]>([]);
  const mentionActiveIndex = ref(0);
  const mentionStyle = ref<Record<string, string>>({});
  const mentionSelectorRef = ref<any>(null);
  const mentionStartPos = ref(0);
  const isMentionTriggeredByButton = ref(false);
  const mentionHasMore = ref(false);
  const mentionGroupCounts = ref<Partial<Record<MentionItemType, number>>>({});
  const mentionAllowedKbIds = ref<Set<string> | null>(null);
  const mentionBrowserKbs = ref<BrowserKnowledgeBase[]>([]);
  const mentionLoading = ref(false);
  const mentionOffset = ref(0);
  const MENTION_PAGE_SIZE = 20;

  const isMentionDisabled = computed(() => {
    if (props.embeddedMode) return true;
    if (settingsStore.isAgentStreamMode && isKnowledgeBaseDisabledByAgent.value) {
      return agentMCPSelectionMode.value === 'none' && agentSkillsSelectionMode.value === 'none';
    }
    return isKnowledgeBaseLockedByAgent.value && !settingsStore.isAgentStreamMode;
  });

  const mentionEmptyHint = computed(() => {
    if (mentionQuery.value) return '';
    if (!hasAgentConfig.value) return '';
    if (agentKBSelectionMode.value !== 'all') return '';
    if (mentionItems.value.length !== 0) return '';
    const filter = deriveKbFilterForAgent(agentMode.value, agentAllowedTools.value);
    if (!filter) return '';
    return t('mentionDetail.noCompatibleKbForAgent');
  });

  const sharedAgentOrgName = computed(() => {
    const sourceTenantId = settingsStore.selectedAgentSourceTenantId;
    const agentId = selectedAgentId.value;
    if (!sourceTenantId || !agentId || !orgStore.sharedAgents?.length) return '';
    const shared = orgStore.sharedAgents.find(
      (s: any) => s.agent?.id === agentId && String(s.source_tenant_id) === sourceTenantId,
    );
    return shared?.org_name || shared?.shared_by_username || '';
  });

  const selectedKbIds = computed(() => settingsStore.settings.selectedKnowledgeBases || []);
  const selectedFileIds = computed(() => settingsStore.settings.selectedFiles || []);
  const selectedTags = computed(() => settingsStore.settings.selectedTags || []);
  const selectedMCPServiceIds = computed(() => settingsStore.settings.selectedMCPServices || []);
  const selectedSkillNames = computed(() => settingsStore.settings.selectedSkills || []);

  const knowledgeBases = computed(() => chatResources.validKnowledgeBases);
  const fileList = ref<Array<{ id: string; name: string }>>([]);

  const selectedKbs = computed(() => {
    const own = knowledgeBases.value.filter(kb => selectedKbIds.value.includes(kb.id));
    const sharedList = orgStore.sharedKnowledgeBases || [];
    const sharedMapped = sharedList
      .filter((s: any) => s.knowledge_base != null && selectedKbIds.value.includes(s.knowledge_base.id))
      .map((s: any) => ({
        id: s.knowledge_base.id,
        name: s.knowledge_base.name,
        type: s.knowledge_base.type || 'document',
        knowledge_count: s.knowledge_base.knowledge_count,
        chunk_count: s.knowledge_base.chunk_count,
        org_name: s.org_name || '',
      }));
    const ownIds = new Set(own.map(kb => kb.id));
    const sharedOnly = sharedMapped.filter((kb: any) => !ownIds.has(kb.id));
    const sharedOnlyIds = new Set(sharedOnly.map((kb: any) => kb.id));
    const agentOrg = sharedAgentOrgName.value;
    const sharedFromAgent = (sharedAgentKbList.value || [])
      .filter(kb => selectedKbIds.value.includes(kb.id) && !ownIds.has(kb.id) && !sharedOnlyIds.has(kb.id))
      .map(kb => ({
        id: kb.id,
        name: kb.name,
        type: kb.type || 'document',
        knowledge_count: kb.knowledge_count,
        chunk_count: kb.chunk_count,
        org_name: agentOrg || '',
      }));
    return [...own, ...sharedOnly, ...sharedFromAgent];
  });

  const selectedFiles = computed(() => {
    return selectedFileIds.value.map((id: string) => {
      const found = fileList.value.find(f => f.id === id);
      return found || { id, name: 'Loading...' };
    });
  });

  const skillMentionItems = computed<MentionItem[]>(() => {
    return selectedSkillNames.value
      .filter((name: string) => isSkillAllowedByAgent(name))
      .map((name: string) => {
        const skill = editorResources.skills.find(s => s.name === name);
        return {
          id: name,
          name: skill?.name || name,
          type: 'skill' as const,
          skillName: name,
          description: skill?.description || '',
        };
      });
  });

  const toMCPMentionItem = (svc: MCPService): MentionItem => ({
    id: svc.id,
    name: svc.name,
    type: 'mcp',
    description: svc.usage_instructions || svc.description || '',
    toolCount: svc.catalog?.tool_count,
    catalogStale: Boolean(svc.catalog?.stale),
    catalogSynced: Boolean(svc.catalog),
  });

  const selectedMCPItems = computed<MentionItem[]>(() => {
    return selectedMCPServiceIds.value
      .map((id: string) => mcpServices.value.find(service => service.id === id))
      .filter((svc): svc is MCPService => !!svc && isMCPAllowedByAgent(svc))
      .map(toMCPMentionItem);
  });

  const allSelectedItems = computed(() => {
    const agentKbIds = agentKnowledgeBases.value;
    const allKbs = selectedKbs.value.map(kb => ({
      ...kb,
      type: 'kb' as const,
      kbType: kb.type,
      isAgentConfigured: agentKbIds.includes(kb.id),
    }));

    const sharedKbOrgMap: Record<string, string> = {};
    (orgStore.sharedKnowledgeBases || []).forEach((s: any) => {
      if (s.knowledge_base?.id != null && s.org_name) {
        sharedKbOrgMap[String(s.knowledge_base.id)] = s.org_name;
      }
    });
    if (sharedAgentOrgName.value) {
      (sharedAgentKbList.value || []).forEach((kb) => {
        sharedKbOrgMap[String(kb.id)] = sharedAgentOrgName.value;
      });
    }
    const files = selectedFiles.value.map((f: { id: string; name: string }) => {
      const kbId = fileIdToKbId.value[f.id];
      const org_name = kbId ? sharedKbOrgMap[String(kbId)] || '' : '';
      return {
        ...f,
        type: 'file' as const,
        isAgentConfigured: false,
        org_name,
      };
    });

    const agentConfiguredKbs = allKbs.filter(kb => kb.isAgentConfigured);
    const userSelectedKbs = allKbs.filter(kb => !kb.isAgentConfigured);
    const tags = selectedTags.value.map((tag: any) => ({
      id: tag.id,
      name: tag.name,
      type: 'tag' as const,
      kbId: tag.kbId,
      kbName: tag.kbName,
      description: tag.kbName || '',
      isAgentConfigured: false,
    }));

    return [...agentConfiguredKbs, ...userSelectedKbs, ...files, ...tags, ...selectedMCPItems.value, ...skillMentionItems.value];
  });

  const removeSelectedItem = (item: MentionItem) => {
    if (item.type === 'kb') {
      settingsStore.removeKnowledgeBase(item.id);
    } else if (item.type === 'file') {
      settingsStore.removeFile(item.id);
    } else if (item.type === 'tag') {
      settingsStore.removeTag(item.id, item.kbId);
    } else if (item.type === 'mcp') {
      settingsStore.removeMCPService(item.id);
    } else if (item.type === 'skill') {
      settingsStore.removeSkill(item.skillName || item.id);
    }
  };

  const loadKnowledgeBases = async (force = false) => {
    try {
      await chatResources.ensureKnowledgeBases(force);
      const validKbs = knowledgeBases.value;
      const validKbIds = new Set(validKbs.map((kb: any) => kb.id));
      const sharedKbIds = new Set(
        (orgStore.sharedKnowledgeBases || []).map((s: any) => s.knowledge_base?.id).filter(Boolean),
      );
      let sharedAgentKbIdSet = new Set<string>();
      const sourceTenantId = settingsStore.selectedAgentSourceTenantId;
      const agentId = settingsStore.selectedAgentId;
      if (sourceTenantId && agentId) {
        try {
          const list = await chatResources.ensureAgentKnowledgeBases(agentId, sourceTenantId, force);
          list.forEach((kb: any) => kb?.id && sharedAgentKbIdSet.add(kb.id));
        } catch {
          sharedAgentKbIdSet = new Set();
        }
      }
      const currentSelectedIds = settingsStore.settings.selectedKnowledgeBases || [];
      const validSelectedIds = currentSelectedIds.filter(
        (id: string) => validKbIds.has(id) || sharedKbIds.has(id) || sharedAgentKbIdSet.has(id),
      );
      if (validSelectedIds.length !== currentSelectedIds.length) {
        settingsStore.selectKnowledgeBases(validSelectedIds);
      }
    } catch (error) {
      console.error('Failed to load knowledge bases:', error);
    }
  };

  const loadFiles = async () => {
    const ids = selectedFileIds.value;
    if (ids.length === 0) return;
    const missingIds = ids.filter((id: string) => !fileList.value.find(f => f.id === id));
    if (missingIds.length === 0) return;

    try {
      const byKbId = new Map<string, string[]>();
      const noKbId: string[] = [];
      missingIds.forEach((id: string) => {
        const kbId = fileIdToKbId.value[id];
        if (kbId) {
          if (!byKbId.has(kbId)) byKbId.set(kbId, []);
          byKbId.get(kbId)!.push(id);
        } else {
          noKbId.push(id);
        }
      });

      const allNewFiles: Array<{ id: string; name: string }> = [];
      const agentIdForBatch = settingsStore.selectedAgentSourceTenantId ? settingsStore.selectedAgentId : undefined;
      const runBatch = async (batchIds: string[], kbId?: string, agentId?: string) => {
        const q = new URLSearchParams();
        batchIds.forEach((id: string) => q.append('ids', id));
        const sourceTenantId = agentId ? settingsStore.selectedAgentSourceTenantId ?? undefined : undefined;
        const res: any = await batchQueryKnowledge(q.toString(), kbId, agentId, sourceTenantId);
        if (res.data && Array.isArray(res.data)) {
          res.data.forEach((f: any) => allNewFiles.push({ id: f.id, name: f.title || f.file_name }));
        }
      };

      for (const [kbId, batchIds] of byKbId) {
        await runBatch(batchIds, kbId);
      }
      if (noKbId.length > 0) {
        await runBatch(noKbId, undefined, agentIdForBatch);
      }
      if (allNewFiles.length > 0) {
        fileList.value = [...fileList.value, ...allNewFiles];
      }
    } catch (e) {
      console.error('Failed to load files', e);
    }
  };

  const currentAgentScope = computed(() => {
    const sourceTenantId = settingsStore.selectedAgentSourceTenantId;
    if (!sourceTenantId || !selectedAgentId.value) return undefined;
    return { agentId: selectedAgentId.value, sourceTenantId };
  });

  const agentScopeKey = (scope?: { agentId: string; sourceTenantId: string | number }) =>
    scope ? `${scope.sourceTenantId}:${scope.agentId}` : '';

  let mcpServicesRequestKey = '';

  const loadMCPServices = async () => {
    const scope = currentAgentScope.value;
    const requestKey = agentScopeKey(scope);
    mcpServicesRequestKey = requestKey;
    try {
      const list = await listMCPServices(scope);
      if (mcpServicesRequestKey !== requestKey) return;
      mcpServices.value = list;
    } catch (error) {
      console.error('Failed to load MCP services:', error);
      if (mcpServicesRequestKey !== requestKey) return;
      mcpServices.value = [];
    }
  };

  watch(currentAgentScope, () => {
    void loadMCPServices();
  });

  watch(selectedFileIds, () => {
    loadFiles();
  }, { immediate: true });

  let lastMentionQuery = '';
  let mentionLoadSeq = 0;
  let mentionSearchTimer: ReturnType<typeof setTimeout> | null = null;

  const mentionBrowserContext = computed(() => ({
    key: JSON.stringify([mentionAuth.user?.id, mentionAuth.selectedTenantId, mentionAuth.tenant?.id,
      props.sessionId, selectedAgentId.value, settingsStore.selectedAgentSourceTenantId,
      agentKBSelectionMode.value, [...agentKnowledgeBases.value].sort(), [...agentAllowedTools.value].sort(),
      [...agentSupportedFileTypes.value].sort()]),
    agent_id: settingsStore.selectedAgentSourceTenantId ? selectedAgentId.value || undefined : undefined,
    agent_source_tenant_id: settingsStore.selectedAgentSourceTenantId || undefined,
  }));

  watch(() => mentionBrowserContext.value.key, () => {
    showMention.value = false;
    ++mentionLoadSeq;
    mentionBrowserKbs.value = [];
    mentionItems.value = [];
    mentionLoading.value = false;
  }, { flush: 'sync' });

  watch(showMention, visible => {
    if (!visible) {
      ++mentionLoadSeq;
      if (mentionSearchTimer) clearTimeout(mentionSearchTimer);
      mentionSearchTimer = null;
      mentionBrowserKbs.value = [];
      mentionLoading.value = false;
    }
  }, { flush: 'sync' });

  const loadMentionItems = async (q: string, resetIndex = true, append = false) => {
    const seq = append ? mentionLoadSeq : ++mentionLoadSeq;
    const isStale = () => seq !== mentionLoadSeq;
    const nextGroupCounts: Partial<Record<MentionItemType, number>> = append ? mentionGroupCounts.value : {};
    if (!append) {
      mentionOffset.value = 0;
    }

    let kbItems: any[] = [];
    let tagItems: MentionItem[] = [];
    let mcpItems: MentionItem[] = [];
    let skillItems: MentionItem[] = [];
    if (!append) {
      let availableKbs: any[];
      const sourceTenantId = settingsStore.selectedAgentSourceTenantId;
      const agentId = selectedAgentId.value;
      if (sourceTenantId && agentId) {
        try {
          const list = await chatResources.ensureAgentKnowledgeBases(agentId, sourceTenantId);
          if (isStale()) return;
          const orgLabel = sharedAgentOrgName.value || '';
          availableKbs = list.map((kb: any) => ({
            id: kb.id,
            name: kb.name,
            type: kb.type || 'document',
            knowledge_count: kb.knowledge_count,
            chunk_count: kb.chunk_count,
            org_name: orgLabel,
            capabilities: kb.capabilities,
            indexing_strategy: kb.indexing_strategy,
          }));
          sharedAgentKbList.value = list.map((kb: any) => ({
            id: kb.id,
            name: kb.name,
            type: kb.type || 'document',
            knowledge_count: kb.knowledge_count,
            chunk_count: kb.chunk_count,
          }));
        } catch (e) {
          if (isStale()) return;
          console.error('[Mention] listKnowledgeBases(agent_id) error:', e);
          availableKbs = [];
          sharedAgentKbList.value = [];
        }
      } else {
        sharedAgentKbList.value = [];
        availableKbs = [...knowledgeBases.value];
        const sharedList = orgStore.sharedKnowledgeBases || [];
        const sharedKbsForMention = sharedList
          .filter((s: any) => s.knowledge_base != null)
          .map((s: any) => ({
            id: s.knowledge_base.id,
            name: s.knowledge_base.name,
            type: s.knowledge_base.type || 'document',
            knowledge_count: s.knowledge_base.knowledge_count,
            chunk_count: s.knowledge_base.chunk_count,
            org_name: s.org_name || '',
            capabilities: s.knowledge_base.capabilities,
            indexing_strategy: s.knowledge_base.indexing_strategy,
          }));
        const ownIds = new Set(availableKbs.map((kb: any) => kb.id));
        sharedKbsForMention.forEach((kb: any) => {
          if (!ownIds.has(kb.id)) {
            availableKbs.push(kb);
            ownIds.add(kb.id);
          }
        });
      }

      if (hasAgentConfig.value) {
        const kbMode = agentKBSelectionMode.value;
        const isSharedAgent = !!(sourceTenantId && agentId);
        if (kbMode === 'none') {
          availableKbs = [];
        } else if (!isSharedAgent) {
          if (kbMode === 'selected') {
            const configuredKbIds = agentKnowledgeBases.value;
            availableKbs = availableKbs.filter((kb: any) => configuredKbIds.includes(kb.id));
          } else if (kbMode === 'all') {
            availableKbs = availableKbs.filter((kb: any) => isKbCompatibleWithAgent(kb));
          }
        }
      }

      mentionAllowedKbIds.value = hasAgentConfig.value
        ? new Set(availableKbs.map((kb: any) => String(kb.id)))
        : null;

      if (isStale()) return;
      const canBrowseFiles = !hasAgentConfig.value || (agentKBSelectionMode.value !== 'none' && toolsConsumeFiles(agentAllowedTools.value));
      mentionBrowserKbs.value = canBrowseFiles ? availableKbs.filter((kb: any) => !kb.type || kb.type === 'document')
        .map((kb: any) => ({ id: String(kb.id), name: kb.name, orgName: kb.org_name })) : [];
      const kbs = availableKbs.filter((kb: any) =>
        !q || (kb.name && kb.name.toLowerCase().includes(q.toLowerCase())),
      );
      kbItems = await Promise.all(kbs.map(async (kb: any) => {
        const kbType = kb.type || 'document';
        let count = kbType === 'faq' ? Number(kb.chunk_count || 0) : Number(kb.knowledge_count || 0);
        if (!count) {
          const detail = await chatResources.fetchKnowledgeBaseById(kb.id);
          if (detail) {
            count = detail.type === 'faq'
              ? Number(detail.chunk_count || 0)
              : Number(detail.knowledge_count || 0);
          }
        }
        return {
          id: kb.id,
          name: kb.name,
          type: 'kb' as const,
          kbType: kbType === 'faq' ? 'faq' as const : 'document' as const,
          count,
          orgName: kb.org_name || sharedAgentOrgName.value || undefined,
        };
      }));
      if (isStale()) return;
      nextGroupCounts.kb = kbItems.length;

      const tagKeyword = q.trim();
      try {
        const tagResults = await Promise.all(availableKbs.map(async (kb: any) => {
          const res: any = await listKnowledgeTags(kb.id, { page: 1, page_size: 20, keyword: tagKeyword || undefined });
          const payload = res?.data ?? res;
          const list = Array.isArray(payload?.data) ? payload.data : (Array.isArray(payload) ? payload : []);
          return list.map((tag: any) => ({
            id: tag.id,
            name: tag.name,
            type: 'tag' as const,
            kbId: kb.id,
            kbName: kb.name,
          }));
        }));
        tagItems = tagResults.flat();
        nextGroupCounts.tag = tagItems.length;
      } catch (e) {
        console.error('[Mention] listKnowledgeTags error:', e);
        tagItems = [];
      }
      if (isStale()) return;

      const mcpMode = agentMCPSelectionMode.value;
      if (mcpMode !== 'none') {
        mcpItems = mcpServices.value
          .filter(service => isMCPAllowedByAgent(service))
          .filter(service => !q || service.name?.toLowerCase().includes(q.toLowerCase()) || (service.usage_instructions || service.description || '').toLowerCase().includes(q.toLowerCase()))
          .map(toMCPMentionItem);
      }

      const skillsMode = agentSkillsSelectionMode.value;
      if (skillsMode !== 'none') {
        await deploymentCapabilities.ensureLoaded();
        if (isStale()) return;
        const loaded = await editorResources.ensureSkills(skillTarget.value, currentAgentScope.value)
          .then(() => true, () => false);
        if (isStale()) return;
        skillItems = (loaded ? editorResources.skills : [])
          .filter(skill => isSkillAllowedByAgent(skill.name))
          .map(skill => ({
            id: skill.name,
            name: skill.name,
            type: 'skill' as const,
            skillName: skill.name,
            description: skill.description || '',
          }))
          .filter(skill => {
            if (!q) return true;
            const keyword = q.toLowerCase();
            return skill.name.toLowerCase().includes(keyword)
              || (skill.description || '').toLowerCase().includes(keyword);
          });
      }
    }

    if (isStale()) return;
    let fileItems: any[] = [];
    const kbModeAllowsFiles = !hasAgentConfig.value || agentKBSelectionMode.value !== 'none';
    const toolsAllowFiles = !hasAgentConfig.value || toolsConsumeFiles(agentAllowedTools.value);
    const shouldLoadFiles = kbModeAllowsFiles && toolsAllowFiles;

    const fileSearchKeyword = q.trim();
    if (shouldLoadFiles) {
      mentionLoading.value = true;
      try {
        const fileTypesParam = agentSupportedFileTypes.value.length > 0 ? agentSupportedFileTypes.value : undefined;
        const sourceTenantId = settingsStore.selectedAgentSourceTenantId;
        const agentId = selectedAgentId.value;
        const searchOptions = {
          ...(sourceTenantId && agentId ? { agent_id: agentId, agent_source_tenant_id: sourceTenantId } : {}),
          recent: !fileSearchKeyword,
        };
        const res: any = await searchKnowledge(
          fileSearchKeyword,
          mentionOffset.value,
          MENTION_PAGE_SIZE,
          fileTypesParam,
          searchOptions,
        );
        if (isStale()) return;
        if (res.data && Array.isArray(res.data)) {
          let files = res.data;
          const rawTotal = typeof res.total === 'number' ? res.total : undefined;
          const apiPageSize = res.data.length;
          if (mentionAllowedKbIds.value) {
            const allowed = mentionAllowedKbIds.value;
            files = files.filter((f: any) => {
              const kbId = f.knowledge_base_id ?? f.kb_id;
              return kbId != null && allowed.has(String(kbId));
            });
          }
          const sharedKbOrgMap: Record<string, string> = {};
          (orgStore.sharedKnowledgeBases || []).forEach((s: any) => {
            if (s.knowledge_base?.id != null && s.org_name) {
              sharedKbOrgMap[String(s.knowledge_base.id)] = s.org_name;
            }
          });
          const agentOrgLabel = sourceTenantId && agentId ? sharedAgentOrgName.value : '';
          fileItems = files.map((f: any) => {
            const kbId = f.knowledge_base_id ?? f.kb_id;
            const kbIdStr = kbId != null ? String(kbId) : '';
            const fileOrgName = agentOrgLabel || (kbIdStr ? sharedKbOrgMap[kbIdStr] : undefined);
            return {
              id: f.id,
              name: f.title || f.file_name,
              type: 'file' as const,
              kbName: f.knowledge_base_name || '',
              kbId: kbId || undefined,
              orgName: fileOrgName || undefined,
            };
          });
          if (!append) {
            const clientFiltered = !!mentionAllowedKbIds.value && fileItems.length < apiPageSize;
            if (!clientFiltered && rawTotal != null) {
              nextGroupCounts.file = rawTotal;
            } else {
              delete nextGroupCounts.file;
            }
          }
        }
        mentionHasMore.value = res.has_more || false;
        mentionOffset.value += fileItems.length;
      } catch (e) {
        if (isStale()) return;
        console.error('[Mention] searchKnowledge error:', e);
        mentionHasMore.value = false;
      } finally {
        if (!isStale()) mentionLoading.value = false;
      }
    } else {
      if (isStale()) return;
      mentionHasMore.value = false;
    }

    if (isStale()) return;
    if (!append) mentionGroupCounts.value = nextGroupCounts;
    if (append) {
      mentionItems.value = [...mentionItems.value, ...fileItems];
    } else {
      mentionItems.value = [...kbItems, ...tagItems, ...mcpItems, ...skillItems, ...fileItems];
    }

    if (resetIndex || q !== lastMentionQuery) {
      mentionActiveIndex.value = 0;
    }
    if (mentionActiveIndex.value >= mentionItems.value.length) {
      mentionActiveIndex.value = Math.max(0, mentionItems.value.length - 1);
    }
    lastMentionQuery = q;
  };

  const loadMoreMentionItems = () => {
    if (mentionHasMore.value && !mentionLoading.value) {
      loadMentionItems(lastMentionQuery, false, true);
    }
  };

  const onMentionSearchInput = (q: string) => {
    mentionQuery.value = q;
    if (mentionSearchTimer) clearTimeout(mentionSearchTimer);
    mentionSearchTimer = setTimeout(() => {
      mentionSearchTimer = null;
      loadMentionItems(q, true);
    }, 180);
  };

  const closeMentionFromPopup = () => {
    showMention.value = false;
    void focusInput();
  };

  const triggerMention = () => {
    if (isMentionDisabled.value) {
      const msgKey = isKnowledgeBaseDisabledByAgent.value ? 'input.kbDisabledByAgent' : 'input.kbLockedByAgent';
      MessagePlugin.warning(t(msgKey));
      return;
    }

    const textarea = getTextareaEl();
    if (!textarea) return;

    showAgentModeSelector.value = false;
    showModelSelector.value = false;

    textarea.focus();

    showMention.value = true;
    isMentionTriggeredByButton.value = true;
    mentionQuery.value = '';
    mentionStartPos.value = textarea.selectionStart;

    const zoom = getRootZoom();
    const rect = rectToCssPx(textarea.getBoundingClientRect(), zoom);
    const { height: vh } = cssViewportSize(zoom);
    const menuHeight = 380;

    const spaceAbove = rect.top;
    const spaceBelow = vh - rect.bottom;

    if (spaceAbove > menuHeight || spaceAbove > spaceBelow) {
      mentionStyle.value = {
        left: `${rect.left}px`,
        bottom: `${vh - rect.top + 8}px`,
        top: 'auto',
      };
    } else {
      mentionStyle.value = {
        left: `${rect.left}px`,
        top: `${rect.bottom + 8}px`,
        bottom: 'auto',
      };
    }

    if (mentionSearchTimer) clearTimeout(mentionSearchTimer);
    loadMentionItems('');
  };

  const onMentionSelect = (item: any) => {
    if (!showMention.value) return;
    if (item.type === 'kb') {
      settingsStore.addKnowledgeBase(item.id);
    } else if (item.type === 'file') {
      settingsStore.addFile(item.id);
      if (item.kbId) {
        fileIdToKbId.value[item.id] = item.kbId;
        settingsStore.setFileKbMap({ [item.id]: item.kbId });
      }
      if (!fileList.value.find(f => f.id === item.id)) {
        fileList.value.push({ id: item.id, name: item.name });
      }
    } else if (item.type === 'tag') {
      if (item.kbId) {
        settingsStore.addTag({ id: item.id, name: item.name, kbId: item.kbId, kbName: item.kbName });
      }
    } else if (item.type === 'mcp') {
      settingsStore.addMCPService(item.id);
    } else if (item.type === 'skill') {
      settingsStore.addSkill(item.skillName || item.id);
    }

    const textarea = getTextareaEl();
    if (textarea) {
      if (!isMentionTriggeredByButton.value) {
        const cursor = textarea.selectionStart;
        const textBeforeAt = query.value.slice(0, mentionStartPos.value);
        const textAfterCursor = query.value.slice(cursor);
        query.value = textBeforeAt + textAfterCursor;

        nextTick(() => {
          textarea.selectionStart = textarea.selectionEnd = mentionStartPos.value;
          textarea.focus();
        });
      } else {
        const cursor = textarea.selectionStart;
        if (cursor > mentionStartPos.value) {
          const textBeforeStart = query.value.slice(0, mentionStartPos.value);
          const textAfterCursor = query.value.slice(cursor);
          query.value = textBeforeStart + textAfterCursor;

          nextTick(() => {
            textarea.selectionStart = textarea.selectionEnd = mentionStartPos.value;
            textarea.focus();
          });
        } else {
          textarea.focus();
        }
      }
    }

    showMention.value = false;
  };

  const removeFile = (id: string) => {
    settingsStore.removeFile(id);
    delete fileIdToKbId.value[id];
  };

  const closeMentionSelector = (e: MouseEvent) => {
    const target = e.target as HTMLElement;
    if (target.closest('.rich-input-container')) {
      return;
    }
    showMention.value = false;
  };

  const cleanupMentionTimer = () => {
    if (mentionSearchTimer) clearTimeout(mentionSearchTimer);
  };

  return {
    showKbSelector,
    atButtonRef,
    showMention,
    mentionQuery,
    mentionItems,
    fileIdToKbId,
    mentionActiveIndex,
    mentionStyle,
    mentionSelectorRef,
    mentionStartPos,
    isMentionTriggeredByButton,
    mentionHasMore,
    mentionGroupCounts,
    mentionBrowserKbs,
    mentionLoading,
    isMentionDisabled,
    mentionEmptyHint,
    selectedKbIds,
    selectedFileIds,
    selectedTags,
    allSelectedItems,
    removeSelectedItem,
    loadKnowledgeBases,
    loadMCPServices,
    mentionBrowserContext,
    loadMentionItems,
    loadMoreMentionItems,
    onMentionSearchInput,
    closeMentionFromPopup,
    triggerMention,
    onMentionSelect,
    removeFile,
    closeMentionSelector,
    cleanupMentionTimer,
    clearMentionSearchTimer: cleanupMentionTimer,
  };
}
