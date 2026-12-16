<template>
  <t-dialog :visible="visible" attach="body" width="min(540px, 94vw)" :header="tr(mode === 'versions' ? 'versions' : 'title')"
    :close-on-overlay-click="false" :close-on-esc-keydown="!saving" :close-btn="!saving" @close="close">
    <div class="grants">
      <strong>{{ item.name }} · {{ item.version || tr('current') }}</strong>
      <t-loading v-if="loading" size="small" />
      <p v-else-if="failed" role="alert">{{ tr('stale') }}
        <t-button variant="text" @click="load">{{ $t('common.retry') }}</t-button>
      </p>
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
        <p>{{ tr('scope') }}</p>
        <t-radio-group v-model="action" class="actions" :disabled="saving">
          <t-radio v-for="key in actions" :key="key" :value="key">{{ tr(key) }}</t-radio>
        </t-radio-group>
        <p v-if="action === 'deselect'">{{ tr('keepGrant') }}</p>
        <t-input v-if="rows.length > 6" v-model="filter" clearable :placeholder="$t('menu.search')" :disabled="saving" />
        <t-checkbox-group v-model="picked" class="options" :disabled="saving">
          <t-checkbox v-for="row in filtered" :key="row.id" :value="row.id" :disabled="row.disabled">
            {{ row.name }}
            <small>{{ row.hint }}</small>
            <small v-if="results[row.id]" role="status">{{ tr(results[row.id]) }}</small>
          </t-checkbox>
        </t-checkbox-group>
        <p v-if="!filtered.length">{{ $t('common.noData') }}</p>
        <p v-if="picked.length && !batches">{{ tr('batchHint') }}</p>
        <details v-for="version in reviewedVersions" :key="version.bundle_sha256">
          <summary>{{ version.version || tr(version.current ? 'current' : 'obsolete') }} · {{ tr(version.execution) }}
            {{ version.dependencies?.join(', ') }}
          </summary>
          <code>{{ version.bundle_sha256 }}</code>
        </details>
      </template>
    </div>
    <template #footer>
      <t-button variant="outline" :disabled="saving" @click="close">{{ $t('common.cancel') }}</t-button>
      <t-button :theme="action === 'disable' ? 'danger' : 'primary'" :loading="saving" :disabled="!canSubmit" @click="submit">
        {{ tr(mode === 'versions' ? 'rollback' : confirmKey) }}
        <span v-if="mode === 'agents' && picked.length"> ({{ picked.length }})</span>
      </t-button>
    </template>
  </t-dialog>
</template>

<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { MessagePlugin } from 'tdesign-vue-next'
import { listAgents, type CustomAgent } from '@/api/agent'
import {
  listSkillGrants, listSkillVersions, rollbackSkillVersion, changeSkillGrants,
  type SkillCatalogItem, type SkillVersion, type SkillGrant,
} from '@/api/skill'
import { useAuthStore } from '@/stores/auth'
import { applySkillActivations, canRollbackSkill, skillActivationBatches, type SkillToggle } from '@/utils/skillGrants'

const props = defineProps<{ item: SkillCatalogItem; mode: 'agents' | 'versions'; agentId?: string }>()
const emit = defineEmits<{ close: []; changed: []; sync: [agent?: CustomAgent] }>()
const auth = useAuthStore()
const { t } = useI18n()
const tr = (key: string) => t('settings.skills.center.' + key)
const loading = ref(true)
const visible = ref(false)
const failed = ref(false)
const saving = ref(false)
const actions: SkillToggle[] = ['enable', 'deselect', 'disable']
const action = ref<SkillToggle>('enable')
const picked = ref<string[]>([])
const results = ref<Record<string, string>>({})
const filter = ref('')
const rollback = ref('')
const agents = ref<CustomAgent[]>([])
const versions = ref<SkillVersion[]>([])
const grants = ref<SkillGrant[]>([])
const current = computed(() => versions.value.find(v => v.current))
const digest = props.item.bundle_sha256 || ''
const tenant = auth.effectiveTenantId
const trigger = document.activeElement
let mounted = true
let submitted = false
function valid() {
  return mounted && tenant != null && tenant === auth.effectiveTenantId && auth.hasRole('admin')
}
function close() {
  if (!saving.value) emit('close')
}
watch(() => [auth.effectiveTenantId, auth.currentTenantRole, props.agentId], () => {
  mounted = false
  emit('close')
}, { flush: 'sync' })
watch(action, () => {
  filter.value = ''
  results.value = {}
  picked.value = props.agentId && rows.value.some(row => !row.disabled) ? [props.agentId] : []
}, { flush: 'sync' })
onUnmounted(() => {
  mounted = false
  void nextTick(() => {
    if (trigger instanceof HTMLElement && trigger.isConnected && tenant === auth.effectiveTenantId) trigger.focus({ preventScroll: true })
  })
})
onMounted(() => {
  if (!valid()) return close()
  visible.value = true
  void load()
})

async function load() {
  if (!valid()) return
  loading.value = true
  failed.value = false
  try {
    const [history, roster, permissions] = await Promise.all([
      listSkillVersions(props.item.id),
      props.mode === 'agents' ? listAgents() : null,
      props.mode === 'agents' ? listSkillGrants(props.item.id) : null,
    ])
    if (!valid()) return
    versions.value = history.data
    if (!digest || current.value?.bundle_sha256 !== digest || (permissions && !Array.isArray(permissions.data))) {
      throw new Error('stale')
    }
    grants.value = permissions?.data ?? []
    agents.value = (roster?.data ?? []).filter(a =>
      (!props.agentId || props.agentId === a.id) && String(a.tenant_id) === String(tenant)
      && a.id !== 'builtin-skill-installer' && (a.config?.agent_mode === 'smart-reasoning' || grants.value.some(g => g.agent_id === a.id)))
    if (props.agentId && props.mode === 'agents') {
      if (submitted) emit('sync', agents.value[0])
      else {
        action.value = grants.value.some(row => row.agent_id === props.agentId && row.selected) ? 'disable' : 'enable'
        if (rows.value.some(row => !row.disabled)) picked.value = [props.agentId]
      }
    }
  } catch {
    if (!valid()) return
    failed.value = true
    if (submitted && props.agentId) emit('sync')
  } finally {
    loading.value = false
  }
}

const rows = computed(() => {
  const byAgent = new Map(grants.value.map(grant => [grant.agent_id, grant]))
  return agents.value.map(agent => {
    const grant = byAgent.get(agent.id)
    const version = versions.value.find(v => v.bundle_sha256 === (grant ? grant.bundle_sha256 : digest))
    const execution = version?.execution ?? grant?.execution ?? 'unavailable'
    const context = [tr(grant ? 'granted' : 'notGranted'), tr(grant?.selected ? 'selected' : 'idle'),
      version?.version || tr(version?.current ? 'current' : 'obsolete'), tr(execution)]
    if (grant && !version?.current) context.push(tr('pinned'))
    if (grant && !grant.selected && action.value === 'enable') context.push(tr('select'))
    if (execution === 'sandbox' && !grant?.active) context.push(tr('sandboxHint'))
    const disabled = action.value === 'disable' ? !grant : action.value === 'deselect' ? !grant?.selected
      : !!grant?.selected || agent.config?.agent_mode !== 'smart-reasoning' || !version || !['prompt', 'sandbox'].includes(execution)
    return { id: agent.id, name: agent.name, hint: context.join(' · '), disabled }
  })
})
const filtered = computed(() => rows.value.filter(row => row.name.toLowerCase().includes(filter.value.trim().toLowerCase())))
const batches = computed(() => skillActivationBatches(action.value, picked.value, props.item.id, digest, grants.value))
const reviewedVersions = computed(() => versions.value.filter(v => batches.value
  ? batches.value.some(batch => batch.skills[0].bundle_sha256 === v.bundle_sha256) : v.current))
const confirmKey = computed(() => batches.value?.every(batch => batch.action === 'select') ? 'select' : action.value)
const canSubmit = computed(() => !loading.value && !failed.value && !saving.value && valid() &&
  (props.mode === 'versions' ? versions.value.some(v => rollback.value === v.bundle_sha256 && canRollbackSkill(v, digest))
    : !!batches.value && picked.value.every(id => rows.value.some(row => row.id === id && !row.disabled))))

async function submit() {
  if (!canSubmit.value) return
  saving.value = true
  try {
    if (props.mode === 'versions') {
      await rollbackSkillVersion(props.item.id, rollback.value, digest)
      if (valid()) {
        emit('changed')
        emit('close')
      }
      return
    }
    const snapshot = batches.value
    if (!snapshot) return
    submitted = true
    const changes = await applySkillActivations(snapshot, valid, changeSkillGrants)
    if (!valid()) return
    results.value = Object.fromEntries(changes)
    picked.value = []
    emit('changed')
    await load()
    if (!valid() || failed.value) return
    // Only retain failed selections whose reviewed version and action still match.
    // A changed or revoked grant needs a fresh, explicit choice.
    for (const batch of snapshot) {
      for (const id of batch.agent_ids) {
        if (!agents.value.some(agent => agent.id === id)) {
          results.value[id] = 'permissionDenied'
          continue
        }
        const grant = grants.value.find(row => row.agent_id === id)
        const matches = batch.action === 'disable' ? !grant
          : grant?.bundle_sha256 === batch.skills[0].bundle_sha256 && grant.selected === (batch.action !== 'deselect')
        if (matches && (changes.get(id) === 'saved' || changes.get(id) === 'unconfirmed')) results.value[id] = 'saved'
        else {
          if (results.value[id] === 'saved') results.value[id] = 'conflict'
          const retry = skillActivationBatches(action.value, [id], props.item.id, digest, grants.value)?.[0]
          if (retry?.action === batch.action && retry.skills[0].bundle_sha256 === batch.skills[0].bundle_sha256
            && changes.get(id) !== 'saved') picked.value.push(id)
        }
      }
    }
    if (snapshot.length === 1 && snapshot[0].agent_ids.length === 1 && results.value[snapshot[0].agent_ids[0]] === 'saved') {
      MessagePlugin.success(t('common.saveSuccess'))
      emit('close')
    }
  } catch {
    if (valid()) failed.value = true
  } finally {
    saving.value = false
  }
}
</script>

<style scoped>
.grants { display: grid; gap: 12px; overflow-wrap: anywhere; max-height: 60vh; overflow: auto; }
.grants strong { color: var(--td-text-color-primary); }
.grants p { margin: 0; }
.actions { display: flex; flex-wrap: wrap; gap: 8px; }
.options { display: grid; gap: 12px; max-height: min(40vh, 360px); overflow-y: auto; padding: 3px; }
.options small { display: block; color: var(--td-text-color-secondary); font-size: var(--app-text-sm); }
.options :deep(.t-checkbox__label), .options :deep(.t-radio__label) { white-space: normal; }
</style>
