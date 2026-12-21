<template>
  <div class="capability-preview">
    <div class="capability-preview__header">
      <div class="capability-preview__title">
        <span>{{ $t('agentEditor.capabilityPreview.title') }}</span>
      </div>
      <t-radio-group v-model="selectedChannel" size="small" variant="default-filled">
        <t-radio-button value="web">{{ $t('agentEditor.capabilityPreview.channels.web') }}</t-radio-button>
        <t-radio-button value="im">{{ $t('agentEditor.capabilityPreview.channels.im') }}</t-radio-button>
        <t-radio-button value="embed">{{ $t('agentEditor.capabilityPreview.channels.embed') }}</t-radio-button>
      </t-radio-group>
    </div>

    <div v-if="loading" class="capability-preview__status">
      {{ $t('common.loading') }}
    </div>
    <div v-else-if="loadError" class="capability-preview__status capability-preview__status--error">
      {{ $t('agentEditor.capabilityPreview.loadFailed') }}
    </div>
    <template v-else-if="snapshot">
      <p class="capability-preview__note">{{ $t('agentEditor.savedPreview') }}</p>
      <div class="capability-preview__chips">
        <span
          v-for="item in capabilityItems"
          :key="item.key"
          class="capability-preview__chip"
          :class="item.enabled ? 'capability-preview__chip--on' : 'capability-preview__chip--off'"
        >
          {{ item.label }}
        </span>
      </div>
      <ul v-if="snapshot.restrictions?.length" class="capability-preview__restrictions">
        <li v-for="(r, idx) in snapshot.restrictions" :key="`${r.capability}-${r.reason_code}-${idx}`">
          <span class="capability-preview__restriction-cap">{{ capabilityLabel(r.capability) }}</span>
          <span class="capability-preview__restriction-sep">·</span>
          <span>{{ reasonLabel(r.reason_code) }}</span>
        </li>
      </ul>
      <p v-if="selectedChannel === 'im'" class="capability-preview__note">
        {{ $t('agentEditor.capabilityPreview.imBaselineNote') }}
      </p>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  getAgentEffectiveCapabilities,
  type AgentEffectiveCapabilities,
  type CapabilityChannel,
} from '@/api/agent'

const props = defineProps<{
  agentId: string
  refreshKey?: string | number
}>()

const { t } = useI18n()
const selectedChannel = ref<CapabilityChannel>('web')
const loading = ref(false)
const loadError = ref(false)
const snapshot = ref<AgentEffectiveCapabilities | null>(null)
let fetchSeq = 0

async function loadCapabilities() {
  if (!props.agentId) {
    snapshot.value = null
    return
  }
  const seq = ++fetchSeq
  loading.value = true
  loadError.value = false
  try {
    const res = await getAgentEffectiveCapabilities(props.agentId, selectedChannel.value)
    if (seq !== fetchSeq) return
    snapshot.value = res?.data ?? null
  } catch {
    if (seq !== fetchSeq) return
    loadError.value = true
    snapshot.value = null
  } finally {
    if (seq === fetchSeq) {
      loading.value = false
    }
  }
}

watch([() => props.agentId, () => props.refreshKey, selectedChannel], () => {
  void loadCapabilities()
}, { immediate: true })

const capabilityItems = computed(() => {
  const s = snapshot.value
  if (!s) return []
  const items = [
    { key: 'web_search', label: capabilityLabel('web_search'), enabled: s.web_search_enabled },
    { key: 'mcp', label: capabilityLabel('mcp'), enabled: s.mcp_enabled },
    { key: 'sandbox', label: capabilityLabel('sandbox'), enabled: s.sandbox_enabled },
    { key: 'skills', label: capabilityLabel('skills'), enabled: s.skills_enabled },
    { key: 'file_delivery', label: capabilityLabel('file_delivery'), enabled: s.file_delivery_enabled },
    { key: 'collaboration', label: capabilityLabel('collaboration'), enabled: s.collaboration_enabled },
  ]
  if (!s.can_act_as_entry) {
    items.unshift({ key: 'entry', label: capabilityLabel('entry'), enabled: false })
  }
  const hasOpRestriction = s.restrictions?.some((r) => r.capability === 'operation_catalog')
  if (s.operation_catalog_enabled || hasOpRestriction) {
    items.push({ key: 'operation_catalog', label: capabilityLabel('operation_catalog'), enabled: s.operation_catalog_enabled })
  }
  if (s.product_docs_enabled) {
    items.push({ key: 'product_docs', label: capabilityLabel('product_docs'), enabled: true })
  }
  return items
})

function capabilityLabel(key: string): string {
  const map: Record<string, string> = {
    entry: t('agentEditor.capabilityPreview.caps.entry'),
    web_search: t('agentEditor.capabilityPreview.caps.webSearch'),
    mcp: t('agentEditor.capabilityPreview.caps.mcp'),
    sandbox: t('agentEditor.capabilityPreview.caps.sandbox'),
    skills: t('agentEditor.capabilityPreview.caps.skills'),
    sandbox_skills: t('agentEditor.capabilityPreview.caps.skills'),
    file_delivery: t('agentEditor.capabilityPreview.caps.fileDelivery'),
    collaboration: t('agentEditor.capabilityPreview.caps.collaboration'),
    operation_catalog: t('agentEditor.capabilityPreview.caps.operationCatalog'),
    product_docs: t('agentEditor.capabilityPreview.caps.productDocs'),
  }
  return map[key] || key
}

function reasonLabel(code: string): string {
  const map: Record<string, string> = {
    disabled_by_role_switch: t('agentEditor.capabilityPreview.reasons.roleSwitch'),
    disabled_by_channel_policy: t('agentEditor.capabilityPreview.reasons.channelPolicy'),
    disabled_by_im_policy: t('agentEditor.capabilityPreview.reasons.imPolicy'),
    disabled_in_quick_answer_mode: t('agentEditor.capabilityPreview.reasons.quickAnswerMode'),
    read_only_shared_agent: t('agentEditor.capabilityPreview.reasons.readOnlyShared'),
    missing_sandbox_config: t('agentEditor.capabilityPreview.reasons.missingSandbox'),
  }
  return map[code] || code
}
</script>
