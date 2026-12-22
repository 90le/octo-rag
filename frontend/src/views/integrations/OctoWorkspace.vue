<template>
  <KnowledgeOperationsLayout :title="$t('octoWorkspace.channels.title')" :description="$t('octoWorkspace.channels.description')">
    <template #navigation>
      <nav class="operations-navigation" :aria-label="$t('octoWorkspace.channels.navigation')">
        <router-link :to="{name:'knowledgeChannels'}" :aria-current="!isGroups && !isRecords ?'page':undefined">{{ $t('octoWorkspace.channels.bots') }}</router-link>
        <router-link :to="{name:'octoGroups'}" :aria-current="isGroups && !isExperts ? 'page' : undefined">{{ $t('octoWorkspace.channels.groups') }}</router-link>
        <router-link :to="{name:'knowledgeChannels',query:{view:'records'}}" :aria-current="isRecords ? 'page' : undefined">{{ $t('octoWorkspace.channels.records') }}</router-link>
        <router-link :to="{ name: 'octoGroups', query: { view: 'experts' } }" :aria-current="isExperts ? 'page' : undefined">{{ $t('octoWorkspace.center.title') }}</router-link>
      </nav>
    </template>
    <OctoChannelRecords v-if="workspaceKey && isRecords" :key="workspaceKey" :channel-id="initialChannel" />
    <OctoExpertCenter v-else-if="workspaceKey && isExperts" :key="workspaceKey" />
    <OctoScopePanel v-else-if="workspaceKey && isGroups" :key="workspaceKey" :initial-scope-id="initialScopeId" :initial-account="initialAccount" />
    <template v-else-if="workspaceKey">
      <div class="channel-intro">
        <OctoOpenKnowledge v-if="auth.hasRole('admin')" :key="workspaceKey + ':open:' + auth.currentUserId" />
        <h2>{{ $t('octoWorkspace.channels.connected') }}</h2>
        <p>
          {{ $t('octoWorkspace.channels.intro') }}
          <a :href="docsUrl('imIntegration')" target="_blank" rel="noopener noreferrer">
            {{ $t('agentEditor.im.docLink') }} <t-icon name="link" />
          </a>
        </p>
      </div>
      <IMChannelPanel :key="workspaceKey" v-model:filter-agent-id="filterAgentId"
        @scope="account => router.push({name:'octoGroups', query:{account}})"
        @records="channel => router.push({name:'knowledgeChannels', query:{view:'records', channel}})" />
    </template>
  </KnowledgeOperationsLayout>
</template>
<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useAssistantPageContext } from '@/composables/useAssistantPageContext'
import { useAuthStore } from '@/stores/auth'
import { docsUrl } from '@/utils/docsUrl'
import IMChannelPanel from '@/components/IMChannelPanel.vue'
import OctoOpenKnowledge from './OctoOpenKnowledge.vue'
import OctoChannelRecords from './OctoChannelRecords.vue'
import OctoExpertCenter from './OctoExpertCenter.vue'
import OctoScopePanel from './OctoScopePanel.vue'
import KnowledgeOperationsLayout from './KnowledgeOperationsLayout.vue'

const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const filterAgentId = ref('')
const initialScopeId = ref('')
const initialAccount = ref('')
const initialChannel = ref('')
const isRecords = computed(() => route.name === 'knowledgeChannels' && route.query.view === 'records')
const isGroups = computed(() => route.name === 'octoGroups')
const isExperts = computed(() => isGroups.value && route.query.view === 'experts' && !route.query.scope)
const workspaceKey = computed(() => String(auth.effectiveTenantId || ''))
useAssistantPageContext(() => workspaceKey.value
  ? { page: 'settings', section: isGroups.value ? 'integration-octo' : 'integration-im' }
  : null)
watch(
  () => route.query.agentId,
  (agentId) => { filterAgentId.value = typeof agentId === 'string' ? agentId : '' },
  { immediate: true },
)
watch(
  () => route.query.scope,
  (scope) => { initialScopeId.value = typeof scope === 'string' ? scope : '' },
  { immediate: true },
)

watch(() => route.query.account, value => { initialAccount.value = typeof value === 'string' ? value : '' }, { immediate: true })
watch(() => route.query.channel, value => { initialChannel.value = typeof value === 'string' ? value : '' }, { immediate: true })

// Keyed panels discard their caches and pending edits. Clear the parent's deep-link
// selections before mounting the next tenant, even while router.replace is pending.
watch(workspaceKey, (_, previous) => {
  if (!previous) return
  filterAgentId.value = ''
  initialScopeId.value = ''
  initialAccount.value = ''
  initialChannel.value = ''
  if (route.query.agentId == null && route.query.scope == null && route.query.account == null && route.query.channel == null) return
  const query = { ...route.query }
  delete query.agentId
  delete query.scope
  delete query.channel
  delete query.account
  void router.replace({ query })
})
</script>
<style scoped>
.channel-intro { margin-bottom: 20px; }
.channel-intro h2 { font-size: 18px; margin: 0 0 8px; }
.channel-intro p { color: var(--td-text-color-secondary); line-height: 1.6; margin: 0; }
.channel-intro a { color: var(--td-brand-color); text-decoration: none; }
.channel-intro a:hover { text-decoration: underline; }
</style>
