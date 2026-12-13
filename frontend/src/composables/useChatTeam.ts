import { computed, ref, watch, type ComputedRef } from 'vue'
import type { CustomAgent } from '@/api/agent'
import type { CollaborationConfig } from '@/api/chat/collaboration'
import { useAuthStore } from '@/stores/auth'
import { useChatResourcesStore } from '@/stores/chatResources'
import { useDeploymentCapabilitiesStore } from '@/stores/deploymentCapabilities'
import { useEditorResourcesStore } from '@/stores/editorResources'
import { useOrganizationStore } from '@/stores/organization'
import { useSettingsStore } from '@/stores/settings'
import {
  canEditTeam, copyTeam, isTeamAgent, teamAgentOptions, teamError, teamModelOptions, teamScope,
  type TeamResources, type TeamSend,
} from '@/utils/agentTeam'

interface ComposerContext {
  sessionId?: string
  embeddedMode: boolean
  teamDisabled: boolean
}

export function useChatTeam(
  context: ComposerContext,
  agent: ComputedRef<CustomAgent>,
  skillTarget: ComputedRef<string>,
  canUseKnowledgeBase: (kb: { id: string; name: string }) => boolean,
  canUseSkill: (name: string) => boolean,
) {
  const auth = useAuthStore()
  const chat = useChatResourcesStore()
  const editor = useEditorResourcesStore()
  const deployment = useDeploymentCapabilitiesStore()
  const settings = useSettingsStore()
  const organization = useOrganizationStore()
  const choice = ref<CollaborationConfig>()
  const scope = computed(() => teamScope(auth))
  const editMembers = computed(() => canEditTeam(agent.value, auth))
  const policy = computed(() => agent.value.config?.collaboration)
  const available = computed(() => !context.embeddedMode && !context.teamDisabled && !!scope.value
    && settings.isAgentStreamMode && !settings.selectedAgentSourceTenantId
    && settings.selectedAgentId === agent.value.id && !chat.disabledOwnAgentIds.includes(agent.value.id)
    && isTeamAgent(agent.value, auth.effectiveTenantId))
  const target = computed(() => available.value
    ? JSON.stringify([scope.value, auth.currentTenantRole, context.sessionId, agent.value.id, editMembers.value, policy.value?.mode])
    : '')
  watch(target, () => { choice.value = undefined }, { flush: 'sync' })

  const resources = computed<TeamResources>(() => {
    if (!available.value || !editMembers.value) return { agents: [], models: [], knowledgeBases: [], skills: [] }
    const selectedKBs = settings.settings.selectedKnowledgeBases || []
    const selectedSkills = settings.settings.selectedSkills || []
    const shared = (organization.sharedKnowledgeBases || []).map(item => item.knowledge_base)
    const bases = new Map<string, string>()
    for (const kb of [...chat.validKnowledgeBases, ...shared]) {
      if (kb?.id && (!selectedKBs.length || selectedKBs.includes(kb.id)) && canUseKnowledgeBase(kb)) {
        bases.set(kb.id, kb.name)
      }
    }
    const skills = editor.skillsConfigId === skillTarget.value ? editor.skills : []
    return {
      models: teamModelOptions(chat.chatModels, auth.effectiveTenantId),
      agents: teamAgentOptions(chat.agents.filter(a => !chat.disabledOwnAgentIds.includes(a.id)), auth.effectiveTenantId),
      knowledgeBases: Array.from(bases, ([value, label]) => ({ value, label })),
      skills: skills.filter(s => canUseSkill(s.name) && (!selectedSkills.length || selectedSkills.includes(s.name)))
        .map(s => ({ value: s.name, label: s.name })),
    }
  })

  async function loadResources() {
    const key = target.value
    if (!key || !editMembers.value) return
    const needsSkills = ['all', 'selected'].includes(agent.value.config?.skills_selection_mode || '')
    await Promise.all([
      chat.isLoaded('models') || chat.ensureModels(),
      chat.isLoaded('knowledgeBases') || chat.ensureKnowledgeBases(),
      needsSkills && deployment.ensureLoaded(),
    ])
    if (key === target.value && needsSkills && skillTarget.value) await editor.ensureSkills(skillTarget.value)
  }

  // Called after readiness checks. A changed target or replaced draft must not
  // apply its settings to a send which started before the change.
  function take(snapshot: CollaborationConfig): TeamSend | null {
    if (snapshot !== choice.value || !available.value || policy.value?.mode === 'off'
      || (snapshot.members != null && !editMembers.value)
      || teamError(snapshot, resources.value, policy.value)) return null
    choice.value = undefined
    return {
      scope: scope.value, role: auth.currentTenantRole, sessionId: context.sessionId || '', agentId: agent.value.id,
      config: copyTeam(snapshot),
    }
  }

  return { available, target, scope, editMembers, choice, policy, resources, loadResources, take }
}
