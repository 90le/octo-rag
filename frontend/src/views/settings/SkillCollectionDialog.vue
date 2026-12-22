<template>
  <t-dialog :visible="visible" :header="tr('collections')" attach="body" width="min(600px, 95vw)"
    :close-on-overlay-click="false" :close-on-esc-keydown="!saving" :close-btn="!saving" @close="close">
    <div class="skill-collections">
      <p class="hint">{{ tr('collectionSnapshotHint') }}</p>
      <t-loading v-if="loading" size="small" />
      <p v-else-if="failed" role="alert">{{ tr('stale') }}</p>
      <template v-else>
        <div v-if="collections.length" class="toolbar">
          <t-button variant="outline" size="small" :disabled="saving" @click="editing = !editing">
            {{ editing ? tr('suiteBatch') : tr('editCollection') }}
          </t-button>
        </div>
        <template v-if="editing">
          <div class="toolbar">
            <t-select v-model="selectedId" clearable :placeholder="tr('collections')" :disabled="saving"
              @change="onSelectCollection">
              <t-option v-for="col in collections" :key="col.id" :value="col.id"
                :label="`${col.name} (v${col.revision} · ${col.items.length})`" />
            </t-select>
            <t-button size="small" variant="outline" :disabled="saving" @click="startCreate">
              {{ tr('createCollection') }}
            </t-button>
            <t-button v-if="selected" size="small" variant="outline" theme="danger" :disabled="saving" @click="remove">
              {{ tr('deleteCollection') }}
            </t-button>
          </div>

          <div class="section">
            <strong>{{ tr('suiteTemplates') }}</strong>
            <div class="presets">
              <t-button v-for="preset in presets" :key="preset.key" size="small" variant="outline"
                :disabled="saving" @click="startCreate(); formName = tr(preset.key); formDesc = tr(preset.hint)">
                {{ tr(preset.key) }}
              </t-button>
            </div>
            <p class="hint">{{ tr('suitePick') }}</p>
            <t-input v-model="formName" :placeholder="tr('collectionName')" :disabled="saving" maxlength="120" />
            <t-input v-model="formDesc" :placeholder="tr('collectionDesc')" :disabled="saving" maxlength="500" />
            <strong class="label">{{ tr('collectionSkills') }}</strong>
            <p v-if="changedPins.length" role="alert">{{ tr('suitePinChanged') }}</p>
            <div v-for="pin in changedPins" :key="pin.id">
              <code>{{ pin.id }} · {{ pin.bundle_sha256 }}</code>
              <t-button :disabled="saving" variant="outline" size="small" @click="pickedSkills = pickedSkills.filter(id => id !== pin.id)">
                {{ tr('deselect') }}
              </t-button>
            </div>
            <t-checkbox-group v-model="pickedSkills" class="options" :disabled="saving">
              <t-checkbox v-for="item in availableCatalog" :key="item.id" :value="item.id">
                {{ item.name }} · {{ item.version || '—' }} · {{ tr(item.execution || 'unavailable') }}
              </t-checkbox>
            </t-checkbox-group>
            <div class="row-actions">
              <t-button size="small" theme="primary" variant="outline" :loading="saving"
                :disabled="!savePayload || saving" @click="save">
                {{ selected ? tr('editCollection') : tr('createCollection') }}
              </t-button>
            </div>
          </div>

        </template>
        <div v-else class="section">
          <strong class="label">{{ tr('suiteBatch') }}</strong>
          <p class="hint">{{ tr('suiteLimits') }}</p>
          <t-checkbox-group v-model="chosen" class="options" :disabled="saving">
            <t-checkbox v-for="col in collections" :key="col.id" :value="col.id">
              {{ col.name }} · v{{ col.revision }} · {{ col.items.length }}
            </t-checkbox>
          </t-checkbox-group>
          <strong class="label">{{ tr('applyCollection') }}</strong>
          <t-checkbox-group v-model="pickedAgents" class="options" :disabled="saving">
            <t-checkbox v-for="agent in agents" :key="agent.id" :value="agent.id">
              {{ agent.name }}
            </t-checkbox>
          </t-checkbox-group>
          <p v-if="!agents.length">{{ $t('common.noData') }}</p>
          <t-radio-group v-model="action" :disabled="saving">
            <t-radio v-for="op in actions" :key="op" :value="op">{{ tr(op) }}</t-radio>
          </t-radio-group>
          <p v-if="action === 'deselect'" class="hint">{{ tr('keepGrant') }}</p>
          <p role="alert" v-if="issue">{{ tr(issue) }}</p>
          <template v-if="report">
            <strong ref="resultHeading" aria-live="polite">{{ tr(applied ? 'suiteResults' : 'suitePreview') }}</strong>
            <p class="hint">{{ tr('suiteConflictHint') }}</p>
            <ul class="results">
              <li v-for="(item, index) in report.items" :key="index">
                <strong>{{ agentName(item.agent_id) }} · {{ item.name || item.catalog_id }}</strong>
                <code v-if="item.bundle_sha256"> · {{ item.bundle_sha256.slice(0, 12) }}</code>
                <div>{{ tr(statusKeys[item.status] || 'unconfirmed') }}</div>
                <div v-if="!applied">{{ tr(item.granted ? 'granted' : 'notGranted') }} · {{ tr(item.selected ? 'selected' : 'idle') }}</div>
                <div v-if="item.execution">{{ tr(item.execution) }}</div>
                <div v-if="item.manual">{{ tr('suiteManual') }}</div>
                <div v-if="item.retained_by?.length">{{ tr('suiteOverlap') }} · {{ suiteNames(item.retained_by) }}</div>
                <details>
                  <summary>{{ tr('versions') }} · {{ suiteNames(item.collections) }}</summary>
                  <code>{{ item.bundle_sha256 }}</code>
                  <div v-for="pin in item.pins" :key="pin.id">{{ suiteNames([pin.id]) }} v{{ pin.revision }} · {{ pin.bundle_sha256 }}</div>
                </details>
              </li>
            </ul>
          </template>
        </div>
      </template>
    </div>
    <template #footer>
      <t-button variant="outline" :disabled="saving" @click="close">{{ $t('common.cancel') }}</t-button>
      <t-button v-if="failed || issue === 'conflict'" variant="outline" :disabled="saving || loading" @click="reload">{{ tr('suiteReload') }}</t-button>
      <t-button v-else-if="!editing && !loading" theme="primary" :loading="saving" :disabled="!request || saving" @click="submit">
        {{ tr(ready ? 'suiteConfirm' : applied || issue ? 'suiteRecheck' : 'suitePreview') }}
      </t-button>
    </template>
  </t-dialog>
</template>

<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { MessagePlugin } from 'tdesign-vue-next'
import { getAgentById, listAgents, type CustomAgent } from '@/api/agent'
import {
  applySkillSuites, previewSkillSuites, deleteSkillCollection, listSkillCatalog, listSkillCollections, saveSkillCollection,
  type SkillCatalogItem, type SkillCollection, type SkillSuiteStatus, type SkillSuiteReport,
} from '@/api/skill'
import { useAuthStore } from '@/stores/auth'
import { skillActivationError, buildSkillCollectionSavePayload } from '@/utils/skillGrants'
import { canApplySuite, suiteRequest } from '@/utils/skillSuites'

const props = defineProps<{ agentId?: string }>()
const emit = defineEmits<{ close: []; changed: []; sync: [agent?: CustomAgent] }>()
const auth = useAuthStore()
const { t } = useI18n()
const tr = (key: string) => t('settings.skills.center.' + key)
const tenant = auth.effectiveTenantId
const visible = ref(false)
const loading = ref(true)
const saving = ref(false)
const presets = [
  { key: 'suiteOffice', hint: 'suiteOfficeHint' },
  { key: 'suiteSlides', hint: 'suiteSlidesHint' },
  { key: 'suiteData', hint: 'suiteDataHint' },
]
const actions = ['enable', 'deselect', 'disable'] as const
const statusKeys: Record<SkillSuiteStatus, string> = {
  enable: 'enable', select: 'select', disable: 'disable', deselect: 'deselect',
  attach: 'suiteAttach', detach: 'suiteDetach', applied: 'saved', failed: 'suiteFailed',
  conflict: 'conflict', revoked: 'suiteRevoked', retained: 'suiteRetained',
  unavailable: 'environmentUnavailable', unchanged: 'suiteUnchanged',
}
const editing = ref(false)
const chosen = ref<string[]>([])
const action = ref<typeof actions[number]>('enable')
const report = ref<SkillSuiteReport>()
const resultHeading = ref<HTMLElement>()
watch(report, value => {
  if (value) resultHeading.value?.scrollIntoView({ block: 'nearest' })
}, { flush: 'post' })
const issue = ref('')
const applied = ref(false)
const failed = ref(false)
const collections = ref<SkillCollection[]>([])
const catalog = ref<SkillCatalogItem[]>([])
const agents = ref<CustomAgent[]>([])
const selectedId = ref('')
const formName = ref('')
const formDesc = ref('')
const pickedSkills = ref<string[]>([])
const pickedAgents = ref<string[]>(props.agentId ? [props.agentId] : [])
let mounted = true

const selected = computed(() => collections.value.find(c => c.id === selectedId.value) || null)
const availableCatalog = computed(() =>
  catalog.value.filter(item => !!item.bundle_sha256 && (item.execution === 'prompt' || item.execution === 'sandbox')),
)
const selectedPins = computed(() =>
  pickedSkills.value
    .map(id => availableCatalog.value.find(item => item.id === id))
    .filter((item): item is SkillCatalogItem & { bundle_sha256: string } => !!item?.bundle_sha256)
    .map(item => ({ id: item.id, bundle_sha256: item.bundle_sha256 })),
)
const changedPins = computed(() => (selected.value?.items ?? []).filter(pin =>
  pickedSkills.value.includes(pin.id) && !selectedPins.value.some(p => p.id === pin.id && p.bundle_sha256 === pin.bundle_sha256)))
const savePayload = computed(() => changedPins.value.length ? null :
  buildSkillCollectionSavePayload(formName.value, formDesc.value, selectedPins.value, selected.value))
const request = computed(() => {
  if (!pickedAgents.value.every(id => agents.value.some(agent => agent.id === id))) return null
  return suiteRequest(collections.value, chosen.value, pickedAgents.value, action.value)
})
const ready = computed(() => !applied.value && canApplySuite(report.value, request.value))
const agentName = (id: string) => agents.value.find(agent => agent.id === id)?.name || id
const suiteNames = (ids?: string[]) => (ids || []).map(id => collections.value.find(c => c.id === id)?.name || id).join(' · ')
function invalidate() {
  report.value = undefined
  issue.value = ''
  applied.value = false
}
watch([request, editing], invalidate, { flush: 'sync' })

function valid() {
  return mounted && tenant != null && tenant === auth.effectiveTenantId && auth.hasRole('admin')
}
function close() {
  if (!saving.value) emit('close')
}
function syncForm(col: SkillCollection | null) {
  if (!col) {
    formName.value = ''
    formDesc.value = ''
    pickedSkills.value = []
    return
  }
  formName.value = col.name
  formDesc.value = col.description || ''
  pickedSkills.value = col.items.map(item => item.id)
}
function startCreate() {
  selectedId.value = ''
  syncForm(null)
}
function onSelectCollection(val: string | undefined) {
  const col = collections.value.find(c => c.id === val) || null
  syncForm(col)
}

async function reload() {
  invalidate()
  chosen.value = []
  loading.value = true
  failed.value = false
  try {
    const [colsRes, catRes, agentRes] = await Promise.all([
      listSkillCollections(), listSkillCatalog(), listAgents(),
    ])
    if (!valid()) return
    collections.value = colsRes.data ?? []
    editing.value = collections.value.length === 0
    catalog.value = catRes.data ?? []
    agents.value = (agentRes.data ?? []).filter(a => String(a.tenant_id) === String(tenant)
      && a.id !== 'builtin-skill-installer' && a.config?.agent_mode === 'smart-reasoning')
    if (selectedId.value && !collections.value.some(c => c.id === selectedId.value)) {
      selectedId.value = collections.value[0]?.id || ''
    } else if (!selectedId.value && collections.value.length) {
      selectedId.value = collections.value[0].id
    }
    syncForm(selected.value)
  } catch {
    if (valid()) failed.value = true
  } finally {
    if (mounted) loading.value = false
  }
}

watch(() => [auth.effectiveTenantId, auth.currentTenantRole, auth.currentUserId, props.agentId], () => {
  mounted = false
  invalidate()
  emit('close')
}, { flush: 'sync' })
onUnmounted(() => { mounted = false })
onMounted(() => {
  if (!valid()) return close()
  visible.value = true
  void reload()
})

async function save() {
  if (!valid() || !savePayload.value || saving.value) return
  saving.value = true
  try {
    const res = await saveSkillCollection(savePayload.value)
    if (!valid()) return
    selectedId.value = res.data.id
    MessagePlugin.success(tr('collectionSaved'))
    await reload()
  } catch {
    if (valid()) failed.value = true
  } finally {
    saving.value = false
  }
}

async function remove() {
  if (!valid() || !selected.value || saving.value) return
  saving.value = true
  try {
    await deleteSkillCollection(selected.value.id)
    if (!valid()) return
    selectedId.value = ''
    MessagePlugin.success(tr('collectionDeleted'))
    await reload()
  } catch {
    if (valid()) failed.value = true
  } finally {
    saving.value = false
  }
}

async function submit() {
  const input = request.value
  if (!valid() || !input || editing.value || loading.value || failed.value || saving.value) return
  const expected = ready.value ? report.value?.expected : undefined
  const owner = props.agentId
  const syncOwner = expected && owner && input.agent_ids.includes(owner) ? owner : undefined
  invalidate()
  saving.value = true
  // Fence the parent draft before a write. Only an acknowledged result and
  // a fresh read of this exact agent can release the fence.
  if (syncOwner) emit('sync')
  try {
    const result = expected ? await applySkillSuites(input, expected) : await previewSkillSuites(input)
    if (!valid() || request.value !== input) return
    if (!result.success || !result.data?.items?.length || (!expected && !result.data.expected)) throw new Error()
    report.value = result.data
    applied.value = !!expected
    if (syncOwner) {
      const { data } = await getAgentById(syncOwner)
      if (!valid() || syncOwner !== props.agentId) return
      if (!data?.config || data.id !== syncOwner || data.tenant_id !== tenant) throw new Error()
      emit('sync', data)
    }
  } catch (err) {
    if (!valid()) return
    issue.value = skillActivationError(err)
  } finally {
    if (expected && valid()) emit('changed')
    saving.value = false
  }
}
</script>

<style scoped>
.skill-collections { display: grid; gap: 12px; overflow-wrap: anywhere; max-height: 62vh; overflow-y: auto; padding-right: 4px; }
.hint { margin: 0; color: var(--td-text-color-secondary); font-size: var(--app-text-sm); }
.toolbar { display: flex; gap: 8px; align-items: center; flex-wrap: wrap; }
.section { display: grid; gap: 8px; padding: 10px; border: 1px solid var(--td-component-border); border-radius: var(--app-radius-sm); }
.presets { display: flex; gap: 6px; flex-wrap: wrap; }
.results { margin: 0; padding-left: 20px; }
.results li { padding-block: 6px; }
.results summary { cursor: pointer; }
.label { color: var(--td-text-color-primary); font-size: var(--app-text-sm); }
.options { display: grid; gap: 8px; max-height: 180px; overflow-y: auto; padding: 2px; }
.row-actions { display: flex; justify-content: flex-end; }
</style>
