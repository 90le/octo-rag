<template>
  <div class="integrations-settings">
    <div class="integrations-settings__body" :class="{ 'integrations-settings__body--landing': isLandingSection }">
      <div v-if="tab === 'embed'" class="section">
        <div class="section-header">
          <h2>{{ $t('agentEditor.embed.title') }}</h2>
          <p class="section-description">{{ $t('agentEditor.embed.description') }}</p>
        </div>
        <AgentEmbedChannelPanel v-model:filter-agent-id="filterAgentId" />
      </div>

      <div v-if="tab === 'api'" class="section">
        <div class="section-header">
          <h2>{{ $t('integrations.api.title') }}</h2>
          <p class="section-description">{{ $t('integrations.api.subtitle') }}</p>
        </div>
        <ApiIntegrationSettings />
      </div>

      <div v-if="tab === 'mcpserver'" class="section">
        <div class="section-header">
          <h2>{{ $t('integrations.mcpserver.title') }}</h2>
          <p class="section-description">{{ $t('integrations.mcpserver.subtitle') }}</p>
        </div>
        <McpServerIntegrationSettings />
      </div>

      <ChromeExtensionLanding v-if="tab === 'chrome'" />
      <ClawSkillLanding v-if="tab === 'claw'" />
      <CliIntegrationLanding v-if="tab === 'cli'" />
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import AgentEmbedChannelPanel from '@/components/AgentEmbedChannelPanel.vue'
import ApiIntegrationSettings from '@/views/integrations/ApiIntegrationSettings.vue'
import McpServerIntegrationSettings from '@/views/integrations/McpServerIntegrationSettings.vue'
import ChromeExtensionLanding from '@/views/integrations/ChromeExtensionLanding.vue'
import ClawSkillLanding from '@/views/integrations/ClawSkillLanding.vue'
import CliIntegrationLanding from '@/views/integrations/CliIntegrationLanding.vue'
import type { IntegrationTab } from '@/config/integrations'

const filterAgentId = ref('')

const props = defineProps<{
  tab: IntegrationTab
}>()

const route = useRoute()
const isLandingSection = computed(
  () => props.tab === 'chrome' || props.tab === 'claw' || props.tab === 'cli',
)

watch(
  () => route.query.agentId,
  (agentId) => { filterAgentId.value = typeof agentId === 'string' ? agentId : '' },
  { immediate: true },
)
</script>

<style scoped lang="less">
@import (reference) '@/components/css/settings-section.less';

.integrations-settings {
  display: flex;
  flex-direction: column;
}

.integrations-settings__body {
  min-width: 0;
}

.integrations-settings__body--landing {
  max-width: 760px;
}

.section-header {
  .settings-section-header();
}
</style>
