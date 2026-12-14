<template>
  <t-dialog :visible="visible" attach="body" width="min(510px, 94vw)" :header="tr(mode === 'versions' ? 'versions' : 'title')"
    :close-on-overlay-click="false" :close-on-esc-keydown="!saving" :close-btn="!saving" @close="close">
    <div class="grants">
      <strong>{{ item.name }} · {{ item.version || item.bundle_sha256?.slice(0, 12) }}</strong>
      <t-loading v-if="loading" size="small" />
      <p v-else-if="failed">{{ tr('stale') }}</p>
      <template v-else-if="mode === 'versions'">
        <t-radio-group v-model="rollback" class="options" :disabled="saving">
          <t-radio v-for="v in versions" :key="v.bundle_sha256" :value="v.bundle_sha256"
            :disabled="!canRollbackSkill(v, digest)">
            {{ v.version || '—' }} · {{ v.bundle_sha256.slice(0, 10) }} · {{ tr(v.execution) }}
            {{ v.current ? tr('current') : '' }}
            <small v-if="v.dependencies?.length">{{ v.dependencies.join(', ') }}</small>
          </t-radio>
        </t-radio-group>
        <p>{{ tr('rollbackHint') }}</p>
      </template>
      <template v-else>
        <p>{{ tr(current?.execution || 'unavailable') }} · {{ tr('scope') }}</p>
        <p v-if="current?.dependencies?.length">{{ current.dependencies.join(', ') }}</p>
        <t-radio-group v-model="action" variant="default-filled-inverted" :disabled="saving">
          <t-radio-button value="grant">{{ tr('grant') }}</t-radio-button>
          <t-radio-button value="revoke">{{ tr('revoke') }}</t-radio-button>
        </t-radio-group>
        <t-input v-if="rows.length > 6" v-model="filter" clearable :placeholder="$t('menu.search')" :disabled="saving" />
        <t-checkbox-group v-model="picked" class="options" :disabled="saving">
          <t-checkbox v-for="row in filtered" :key="row.id" :value="row.id" :disabled="row.disabled">
            {{ row.name }}
            <small>{{ row.hint }}</small>
          </t-checkbox>
        </t-checkbox-group>
        <p v-if="!filtered.length">{{ $t('common.noData') }}</p>
        <p v-if="picked.length && !batch">{{ tr('batchHint') }}</p>
      </template>
    </div>
    <template #footer>
      <t-button variant="outline" :disabled="saving" @click="close">{{ $t('common.cancel') }}</t-button>
      <t-button theme="primary" :loading="saving" :disabled="!canSubmit" @click="submit">
        {{ tr(mode === 'versions' ? 'rollback' : action === 'grant' ? 'approve' : 'remove') }}
        <span v-if="mode === 'agents' && picked.length">（{{ picked.length }}）</span>
      </t-button>
    </template>
  </t-dialog>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { MessagePlugin } from 'tdesign-vue-next'
import { listAgents, type CustomAgent } from '@/api/agent'
import {
  listSkillGrants, listSkillVersions, rollbackSkillVersion, changeSkillGrants,
  type SkillCatalogItem, type SkillVersion, type SkillGrant,
} from '@/api/skill'
import { useAuthStore } from '@/stores/auth'
import { canRollbackSkill, skillAgentBatch } from '@/utils/skillGrants'

const props = defineProps<{ item: SkillCatalogItem; mode: 'agents' | 'versions'; agentId?: string }>()
const emit = defineEmits<{ close: []; changed: [] }>()
const auth = useAuthStore()
const { t } = useI18n()
const tr = (key: string) => t('settings.skills.center.' + key)
const loading = ref(true)
const visible = ref(false)
const failed = ref(false)
const saving = ref(false)
const action = ref<'grant' | 'revoke'>('grant')
const picked = ref<string[]>([])
const filter = ref('')
const rollback = ref('')
const agents = ref<CustomAgent[]>([])
const versions = ref<SkillVersion[]>([])
const grants = ref<SkillGrant[]>([])
const current = computed(() => versions.value.find(v => v.current))
const digest = props.item.bundle_sha256 || ''
const tenant = auth.effectiveTenantId
let mounted = true
function valid() {
  return mounted && tenant != null && tenant === auth.effectiveTenantId && auth.hasRole('admin')
}
function close() {
  if (!saving.value) emit('close')
}
watch(() => [auth.effectiveTenantId, auth.currentTenantRole], () => emit('close'))
watch(action, () => { picked.value = []; filter.value = '' })
onUnmounted(() => { mounted = false })
onMounted(async () => {
  try {
    if (!valid()) return close()
    visible.value = true
    const [history, roster, permissions] = await Promise.all([
      listSkillVersions(props.item.id),
      props.mode === 'agents' ? listAgents() : null,
      props.mode === 'agents' ? listSkillGrants(props.item.id) : null,
    ])
    if (!valid()) return
    versions.value = history.data
    if (!digest || current.value?.bundle_sha256 !== digest) {
      failed.value = true
      return
    }
    grants.value = permissions?.data ?? []
    if (props.agentId && grants.value.some(row => row.agent_id === props.agentId && row.bundle_sha256 === digest)) {
      action.value = 'revoke'
    }
    agents.value = (roster?.data ?? []).filter(a =>
      (!props.agentId || props.agentId === a.id) && String(a.tenant_id) === String(tenant)
      && a.id !== 'builtin-skill-installer' && (a.config?.agent_mode === 'smart-reasoning' || grants.value.some(g => g.agent_id === a.id)))
  } catch {
    failed.value = true
  } finally {
    loading.value = false
  }
})

const rows = computed(() => {
  const byAgent = new Map(grants.value.map(grant => [grant.agent_id, grant]))
  return agents.value.map(agent => {
    const grant = byAgent.get(agent.id)
    const cfg = agent.config
    const selected = grant?.selected ?? (cfg?.skills_selection_mode === 'all'
      || cfg?.skills_selection_mode === 'selected' && cfg.selected_skills?.includes(props.item.name))
    const context = [tr(grant ? 'granted' : 'notGranted'), tr(selected ? 'selected' : 'idle')]
    if (grant && grant.bundle_sha256 !== digest) context.push(tr('pinned') + ' ' + grant.bundle_sha256.slice(0, 10))
    if ((grant?.execution ?? current.value?.execution) === 'sandbox' && !grant?.active) context.push(tr('sandboxHint'))
    const disabled = action.value === 'revoke' ? !grant
      : grant?.bundle_sha256 === digest || cfg?.agent_mode !== 'smart-reasoning'
        || !['prompt', 'sandbox'].includes(current.value?.execution || '')
    return { id: agent.id, name: agent.name, hint: context.join(' · '), disabled }
  })
})
const filtered = computed(() => rows.value.filter(row => row.name.toLowerCase().includes(filter.value.trim().toLowerCase())))
const batch = computed(() => skillAgentBatch(action.value, picked.value, props.item.id, digest, grants.value))
const canSubmit = computed(() => !loading.value && !failed.value && !saving.value && valid() &&
  (props.mode === 'versions' ? versions.value.some(v => rollback.value === v.bundle_sha256 && canRollbackSkill(v, digest))
    : !!batch.value && picked.value.every(id => rows.value.some(row => row.id === id && !row.disabled))))

async function submit() {
  if (!canSubmit.value) return
  saving.value = true
  try {
    if (props.mode === 'versions') await rollbackSkillVersion(props.item.id, rollback.value, digest)
    else if (batch.value) await changeSkillGrants(batch.value)
    else return
    if (!valid()) return
    MessagePlugin.success(t('common.saveSuccess'))
    emit('changed')
    emit('close')
  } catch {
    if (valid()) failed.value = true
  } finally {
    saving.value = false
  }
}
</script>

<style scoped>
.grants { display: grid; gap: 12px; overflow-wrap: anywhere; }
.grants strong { color: var(--td-text-color-primary); }
.grants p { margin: 0; }
.options { display: grid; gap: 12px; max-height: min(40vh, 360px); overflow-y: auto; padding: 3px; }
.options small { display: block; color: var(--td-text-color-secondary); font-size: var(--app-text-sm); }
.options :deep(.t-checkbox__label), .options :deep(.t-radio__label) { white-space: normal; }
</style>
