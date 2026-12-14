<template>
  <KnowledgeOperationsLayout title="渠道接入" description="连接 Bot，选择回复的智能体，再设置各群、子区和私聊可以使用的知识。">
    <template #navigation>
      <nav class="operations-navigation" aria-label="渠道管理">
        <router-link :to="{name:'knowledgeChannels'}" :aria-current="!isGroups?'page':undefined">Bot 与私聊</router-link>
        <router-link :to="{name:'octoGroups'}" :aria-current="isGroups && !isExperts ? 'page' : undefined">Octo 群与 Bot</router-link>
        <router-link :to="{ name: 'octoGroups', query: { view: 'experts' } }" :aria-current="isExperts ? 'page' : undefined">{{ $t('octoWorkspace.center.title') }}</router-link>
      </nav>
    </template>
    <OctoExpertCenter v-if="workspaceKey && isExperts" :key="workspaceKey" />
    <OctoScopePanel v-else-if="workspaceKey && isGroups" :key="workspaceKey" :initial-scope-id="initialScopeId" />
    <template v-else-if="workspaceKey">
      <div class="channel-intro">
        <h2>已连接的 Bot</h2>
        <p>
          连接设置、私聊授权和消息处理记录在同一 Bot 的详情中管理。启用开关与实时连接状态分别显示。
          <a :href="docsUrl('imIntegration')" target="_blank" rel="noopener noreferrer">
            {{ $t('agentEditor.im.docLink') }} <t-icon name="link" />
          </a>
        </p>
      </div>
      <IMChannelPanel :key="workspaceKey" v-model:filter-agent-id="filterAgentId" />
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
import OctoExpertCenter from './OctoExpertCenter.vue'
import OctoScopePanel from './OctoScopePanel.vue'
import KnowledgeOperationsLayout from './KnowledgeOperationsLayout.vue'

const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const filterAgentId = ref('')
const initialScopeId = ref('')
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

// Keyed panels discard their caches and pending edits. Clear the parent's deep-link
// selections before mounting the next tenant, even while router.replace is pending.
watch(workspaceKey, (_, previous) => {
  if (!previous) return
  filterAgentId.value = ''
  initialScopeId.value = ''
  if (route.query.agentId == null && route.query.scope == null) return
  const query = { ...route.query }
  delete query.agentId
  delete query.scope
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
