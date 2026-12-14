<template>
  <t-dialog :visible="visible" :header="tr('copy')" attach="body" width="min(540px, 94vw)"
    :close-on-overlay-click="false" :close-on-esc-keydown="!saving" :close-btn="!saving" @close="close">
    <div class="copy-grants">
      <strong>{{ tr('destination') }} · {{ target?.name }}</strong>
      <p>{{ tr('copyHint') }}</p>
      <t-select v-model="source" filterable :placeholder="tr('source')" :disabled="saving || !agents.length">
        <t-option v-for="agent in sources" :key="agent.id" :value="agent.id" :label="agent.name" />
      </t-select>
      <t-loading v-if="loading" size="small" />
      <p v-else-if="failed" role="alert">{{ tr(failed) }}</p>
      <p v-else-if="!sources.length || (source && !rows.length)">{{ $t('common.noData') }}</p>
      <t-checkbox-group v-else v-model="picked" class="copy-options" :disabled="saving">
        <t-checkbox v-for="row in rows" :key="row.id" :value="row.id" :disabled="!!row.skip">
          {{ row.name }} · {{ row.version || '—' }} · {{ row.digest.slice(0, 10) }}
          <small v-if="row.skip">{{ tr('skipped') }} · {{ tr(row.skip) }}</small>
          <small v-else>{{ tr(row.execution) }} · {{ tr(row.selected ? 'selected' : 'idle') }}</small>
        </t-checkbox>
      </t-checkbox-group>
    </div>
    <template #footer>
      <t-button variant="outline" :disabled="saving" @click="close">{{ $t('common.cancel') }}</t-button>
      <t-button theme="primary" :disabled="!batch || loading || saving || !!failed" :loading="saving" @click="submit">
        {{ tr('approve') }} ({{ picked.length }})
      </t-button>
    </template>
  </t-dialog>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { MessagePlugin } from 'tdesign-vue-next'
import { listAgents, type CustomAgent } from '@/api/agent'
import { changeSkillGrants, listAgentSkillGrants, listSkillCatalog } from '@/api/skill'
import { useAuthStore } from '@/stores/auth'
import { skillCopyBatch, skillCopyCandidates } from '@/utils/skillGrantCopy'

const props = defineProps<{ agentId: string }>()
const emit = defineEmits<{ close: []; changed: [] }>()
const auth = useAuthStore()
const { t } = useI18n()
const tr = (key: string) => t('settings.skills.center.' + key)
const tenant = auth.effectiveTenantId
const destination = props.agentId
const visible = ref(false)
const agents = ref<CustomAgent[]>([])
const target = computed(() => agents.value.find(a => a.id === destination))
const sources = computed(() => agents.value.filter(a => a.id !== destination))
const source = ref('')
const loading = ref(true)
const saving = ref(false)
const failed = ref('')
const picked = ref<string[]>([])
const rows = ref<ReturnType<typeof skillCopyCandidates>>([])
const batch = computed(() => skillCopyBatch(source.value, destination, rows.value, picked.value))
let request = 0
let mounted = true
function valid() {
  return mounted && tenant != null && tenant === auth.effectiveTenantId && auth.hasRole('admin') && props.agentId === destination
}
function close() {
  if (!saving.value) emit('close')
}
watch(() => [auth.effectiveTenantId, auth.currentTenantRole, props.agentId], () => emit('close'))
onUnmounted(() => { mounted = false })
onMounted(async () => {
  if (!valid()) return close()
  visible.value = true
  try {
    const result = await listAgents()
    if (!valid()) return
    agents.value = result.data.filter(a => String(a.tenant_id) === String(tenant)
      && a.id !== 'builtin-skill-installer' && a.config?.agent_mode === 'smart-reasoning')
    if (!target.value) failed.value = 'stale'
  } catch {
    failed.value = 'stale'
  } finally {
    loading.value = false
  }
})

watch(source, async id => {
  const generation = ++request
  picked.value = []
  rows.value = []
  failed.value = ''
  if (!valid() || !target.value || !sources.value.some(a => a.id === id)) return close()
  loading.value = true
  try {
    const [from, to, catalog] = await Promise.all([listAgentSkillGrants(id), listAgentSkillGrants(destination), listSkillCatalog()])
    if (!valid() || generation !== request) return
    rows.value = skillCopyCandidates(id, destination, from.data, to.data, catalog.data, target.value.config.sandbox_config_id || '')
  } catch {
    if (generation === request) failed.value = 'stale'
  } finally {
    if (generation === request) loading.value = false
  }
}, { flush: 'sync' })

async function submit() {
  if (!valid() || !batch.value || loading.value || saving.value || failed.value) return
  saving.value = true
  try {
    await changeSkillGrants(batch.value)
    if (!valid()) return
    MessagePlugin.success(t('common.saveSuccess'))
    emit('changed')
    emit('close')
  } catch (e) {
    if (valid()) failed.value = (e as { status?: number })?.status === 409 ? 'copyConflict' : 'stale'
  } finally {
    saving.value = false
  }
}
</script>

<style scoped>
.copy-grants { display: grid; gap: 12px; overflow-wrap: anywhere; }
.copy-grants strong { color: var(--td-text-color-primary); }
.copy-grants p { margin: 0; }
.copy-options { display: grid; gap: 12px; max-height: min(40vh, 360px); overflow-y: auto; padding: 3px; }
.copy-options small { display: block; color: var(--td-text-color-secondary); font-size: var(--app-text-sm); }
.copy-options :deep(.t-checkbox__label) { white-space: normal; }
</style>
