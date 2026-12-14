<template>
  <t-dialog :visible="visible" :header="tr('collections')" attach="body" width="min(600px, 95vw)"
    :close-on-overlay-click="false" :close-on-esc-keydown="!saving" :close-btn="!saving" @close="close">
    <div class="skill-collections">
      <p class="hint">{{ tr('collectionSnapshotHint') }}</p>
      <t-loading v-if="loading" size="small" />
      <p v-else-if="failed" role="alert">{{ tr('stale') }}</p>
      <template v-else>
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
          <t-input v-model="formName" :placeholder="tr('collectionName')" :disabled="saving" maxlength="120" />
          <t-input v-model="formDesc" :placeholder="tr('collectionDesc')" :disabled="saving" maxlength="500" />
          <strong class="label">{{ tr('collectionSkills') }}</strong>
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

        <div v-if="selected" class="section">
          <strong class="label">{{ tr('applyCollection') }} · {{ selected.name }} (v{{ selected.revision }})</strong>
          <t-checkbox-group v-model="pickedAgents" class="options" :disabled="saving">
            <t-checkbox v-for="agent in agents" :key="agent.id" :value="agent.id">
              {{ agent.name }}
            </t-checkbox>
          </t-checkbox-group>
          <p v-if="!agents.length">{{ $t('common.noData') }}</p>
        </div>
      </template>
    </div>
    <template #footer>
      <t-button variant="outline" :disabled="saving" @click="close">{{ $t('common.cancel') }}</t-button>
      <t-button v-if="selected" theme="primary" :loading="saving" :disabled="!applyPayload || saving" @click="apply">
        {{ tr('applyCollection') }} ({{ pickedAgents.length }})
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
  applySkillCollection, deleteSkillCollection, listSkillCatalog, listSkillCollections, saveSkillCollection,
  type SkillCatalogItem, type SkillCollection,
} from '@/api/skill'
import { useAuthStore } from '@/stores/auth'
import { buildSkillCollectionApplyPayload, buildSkillCollectionSavePayload } from '@/utils/skillGrants'

const props = defineProps<{ agentId?: string }>()
const emit = defineEmits<{ close: []; changed: [] }>()
const auth = useAuthStore()
const { t } = useI18n()
const tr = (key: string) => t('settings.skills.center.' + key)
const tenant = auth.effectiveTenantId
const visible = ref(false)
const loading = ref(true)
const saving = ref(false)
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
const savePayload = computed(() =>
  buildSkillCollectionSavePayload(formName.value, formDesc.value, selectedPins.value, selected.value),
)
const applyPayload = computed(() => buildSkillCollectionApplyPayload(selected.value, pickedAgents.value))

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
  loading.value = true
  failed.value = false
  try {
    const [colsRes, catRes, agentRes] = await Promise.all([
      listSkillCollections(), listSkillCatalog(), listAgents(),
    ])
    if (!valid()) return
    collections.value = colsRes.data
    catalog.value = catRes.data
    agents.value = agentRes.data.filter(a => String(a.tenant_id) === String(tenant)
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

watch(() => [auth.effectiveTenantId, auth.currentTenantRole], () => emit('close'))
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

async function apply() {
  if (!valid() || !selected.value || !applyPayload.value || saving.value) return
  saving.value = true
  try {
    await applySkillCollection(selected.value.id, applyPayload.value)
    if (!valid()) return
    MessagePlugin.success(tr('collectionApplied'))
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
.skill-collections { display: grid; gap: 12px; overflow-wrap: anywhere; }
.hint { margin: 0; color: var(--td-text-color-secondary); font-size: var(--app-text-sm); }
.toolbar { display: flex; gap: 8px; align-items: center; }
.section { display: grid; gap: 8px; padding: 10px; border: 1px solid var(--td-component-border); border-radius: 6px; }
.label { color: var(--td-text-color-primary); font-size: var(--app-text-sm); }
.options { display: grid; gap: 8px; max-height: 180px; overflow-y: auto; padding: 2px; }
.row-actions { display: flex; justify-content: flex-end; }
</style>
