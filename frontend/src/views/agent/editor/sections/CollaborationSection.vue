<template>
  <div v-show="currentSection === 'collaboration'" class="section collaboration-section">
    <div class="section-header">
      <h2>{{ t('agentEditor.roles.title') }}</h2>
      <p class="section-description">{{ t('agentEditor.roles.description') }}</p>
    </div>
    <SectionSaveNotice mode="mixed" />
    <div class="settings-group">
      <div v-if="showTeamSettings" class="setting-row">
        <div class="setting-info">
          <label>{{ t('agentEditor.roles.internal') }}</label>
          <p class="desc">{{ t('agentTeam.defaults') }}</p>
          <p v-if="!canCoordinate" class="desc" role="status">{{ t('agentEditor.roles.cannotCoordinate') }}</p>
        </div>
        <div class="setting-control team-controls">
          <AgentTeamSettings v-model="formData.config.collaboration" edit-members :lead-agent-id="editorAgent?.id" :scope="teamScope(authStore)"
            :resources="teamResources" :load-resources="loadTeamResources" :effective-policy="effectivePolicy"
            :disabled="readOnly || saving || !canCoordinate" />
        </div>
      </div>
      <div v-if="showTeamSettings && (effectivePolicy || effectiveLoading || effectiveError)" class="setting-row effective-row">
        <div class="setting-info full-width">
          <EffectivePolicySummary :view="effectivePolicy" :loading="effectiveLoading" :error="effectiveError"
            show-refresh @refresh="loadEffectivePolicy" />
        </div>
      </div>

      <div v-if="expertOwner && currentSection === 'collaboration'" class="setting-row">
        <div class="setting-info">
          <label>{{ t('agentEditor.roles.external') }}</label>
          <p class="desc">{{ t('agentEditor.experts.boundary') }}</p>
        </div>
        <div class="setting-control team-controls">
          <ExpertPolicyButton kind="agent" @saved="externalRevision++" :owner-id="expertOwner.id" :label="expertOwner.name"
            :internal-mode="showTeamSettings ? coordinationMode(formData.config) : undefined"
            :saved-mode="coordinationMode(editorAgent?.config ?? {})"
            :tenant-id="String(authStore.effectiveTenantId)" :disabled="readOnly || saving" />
        </div>
      </div>

      <ExternalAvailability v-if="expertOwner && currentSection === 'collaboration'"
        :key="[authStore.effectiveTenantId, authStore.user?.id, expertOwner.id].join(':')"
        :agent="expertOwner.id" :revision="externalRevision" />

      <div v-if="!expertOwner" class="setting-row">
        <div class="setting-info full-width">
          <label>{{ t('agentEditor.roles.external') }}</label>
          <p class="desc">{{ t(editorMode === 'create' ? 'agentEditor.roles.afterSave' : 'agentEditor.roles.restricted') }}</p>
        </div>
      </div>
      <AgentRoleSettings v-if="showRoleSettings" v-model="formData.config"
        :saved="editorAgent?.config" :disabled="readOnly || saving" />
    </div>
  </div>
</template>

<script setup lang="ts">
import { ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import SectionSaveNotice from '../SectionSaveNotice.vue'
import AgentRoleSettings from '../../AgentRoleSettings.vue'
import { coordinationMode } from '../../agentRoles'
import { teamScope } from '@/utils/agentTeam'
import AgentTeamSettings from '@/components/collaboration/AgentTeamSettings.vue'
import ExternalAvailability from '@/components/ExternalAvailability.vue'
import ExpertPolicyButton from '@/components/ExpertPolicyButton.vue'
import EffectivePolicySummary from '@/components/collaboration/EffectivePolicySummary.vue'
import { getCollaborationPolicy, type CollaborationPolicyView } from '@/api/chat/collaboration'
import { useAgentEditorContext } from '../agentEditorContext'

const { t } = useI18n()

const {
  authStore,
  canCoordinate,
  currentSection,
  editorAgent,
  editorMode,
  expertOwner,
  externalRevision,
  formData,
  loadTeamResources,
  saving,
  showRoleSettings,
  showTeamSettings,
  teamResources,
  readOnly,
} = useAgentEditorContext()

const effectivePolicy = ref<CollaborationPolicyView | null>(null)
const effectiveLoading = ref(false)
const effectiveError = ref('')
let effectiveVersion = 0
async function loadEffectivePolicy() {
  const id = editorAgent.value?.id
  const run = ++effectiveVersion
  effectiveError.value = ''
  if (!id || editorMode.value === 'create') {
    effectivePolicy.value = null
    effectiveLoading.value = false
    return
  }
  effectiveLoading.value = true
  try {
    const { data } = await getCollaborationPolicy(id, { surface: 'web' })
    if (run === effectiveVersion) effectivePolicy.value = data.view
  } catch {
    if (run === effectiveVersion) {
      effectivePolicy.value = null
      effectiveError.value = 'loadFailed'
    }
  } finally {
    if (run === effectiveVersion) effectiveLoading.value = false
  }
}
watch(
  () => [editorAgent.value?.id, editorAgent.value?.updated_at, currentSection.value, showTeamSettings.value],
  () => {
    if (currentSection.value === 'collaboration' && showTeamSettings.value) void loadEffectivePolicy()
  },
  { immediate: true },
)
</script>
