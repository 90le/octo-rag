<template>
  <t-alert v-if="error" theme="error" role="alert">
    {{ tr(error) }}
    <t-button v-if="!busy" size="small" variant="text" @click="reload">{{ draft ? tr('reloadKeep') : t('octoWorkspace.relay.reload') }}</t-button>
  </t-alert>
  <t-loading :loading="loading">
    <section v-if="snapshot" class="scope-editor">
      <header class="editor-heading">
        <div>
          <h2>{{ botName || snapshot.scope.account_id }} · {{ snapshot.scope.subarea_id ? snapshot.scope.display_name : tr('main') }}</h2>
          <p>{{ groupName || snapshot.scope.group_id }} · {{ snapshot.scope.account_id }}</p>
        </div>
        <div v-if="draft" class="actions">
          <t-button variant="outline" :disabled="busy" @click="cancelEdit">{{ tr('cancelEdit') }}</t-button>
          <t-button :loading="busy" :disabled="!hasChanges || stale" @click="review">{{ tr('review') }}</t-button>
        </div>
        <div v-else class="actions">
          <t-button v-if="allowSwitch" variant="text" theme="primary" :disabled="busy" @click="emit('switchBot')">{{ tr('switchBot') }}</t-button>
          <t-button variant="text" theme="danger" :disabled="busy || stale" @click="removeOpen = true">{{ tr('remove') }}</t-button>
          <t-button :disabled="busy || stale" @click="startEdit">{{ tr('edit') }}</t-button>
        </div>
      </header>

      <div v-if="shown && snapshot.scope.subarea_id" class="inherit-box">
        <label v-if="draft"><input v-model="draft.inherit_parent" type="checkbox" :disabled="busy"> {{ tr('useParent') }}</label>
        <strong v-else>{{ tr(shown.inherit_parent ? 'inherit_parent' : 'standalone') }}</strong>
        <p>{{ scopeQueryNote(shown.query_ids, boundQueryIDs.size, !!draft, tr) }} {{ tr('inheritHint') }}</p>
      </div>

      <div class="section-heading">
        <h3>{{ tr('access') }}</h3>
        <span>{{ tr('counts', { query: effectiveQueryCount, manage: manageCount }) }}</span>
      </div>
      <p v-if="tenantPublicIDs.size" class="muted" role="status">
        {{ tr('questionsTenantPublic', { count: tenantPublicIDs.size }) }}
      </p>
      <t-input v-if="draft" v-model="kbSearch" clearable :placeholder="tr('search')" :aria-label="tr('search')" class="kb-search" />
      <div v-if="rows.length" class="table-wrap">
        <table :aria-label="tr('kbAccess')">
          <thead><tr><th>{{ tr('kb') }}</th><th>{{ tr('query') }}</th><th>{{ tr('manage') }}</th></tr></thead>
          <tbody>
            <tr v-for="row in rows" :key="row.id">
              <td><router-link :to="{ name: 'knowledgeBaseDetail', params: { kbId: row.id } }">{{ label(row.id) }}</router-link></td>
              <td>
                <label v-if="draft"><input type="checkbox" :checked="row.mode === 'direct'" :disabled="busy || !editableKBs.has(row.id)" @change="toggle('query_ids', row.id)"> {{ tr('bind') }}</label>
                <span v-else-if="row.mode !== 'none' || !tenantPublicIDs.has(row.id)">{{ tr(row.mode) }}</span>
                <small v-if="tenantPublicIDs.has(row.id)">{{ t('octoWorkspace.openKnowledge.tenantPublic') }}</small>
                <small v-if="draft && row.mode === 'inherited'">{{ tr('currentlyInherited') }}</small>
                <small v-if="fallsBackToInherited(row.id)" role="status">{{ tr('fallback') }}</small>
              </td>
              <td><label v-if="draft"><input type="checkbox" :checked="row.manage" :disabled="busy || !editableKBs.has(row.id)" @change="toggle('manage_ids', row.id)"> {{ tr('grant') }}</label><span v-else>{{ tr(row.manage ? 'granted' : 'notGranted') }}</span></td>
            </tr>
          </tbody>
        </table>
      </div>
      <p v-else class="muted">{{ tr(draft ? 'noMatch' : 'noAccess') }}</p>

      <div class="section-heading">
        <h3>{{ tr('rules') }}</h3>
      </div>
      <details v-if="!draft" class="product-bots">
        <summary>{{ tr('products') }}</summary>
        <p>{{ tr('productHint') }}</p>
        <div class="product-options">
          <div>
            <strong>{{ tr('local') }}</strong>
            <p>{{ tr('localHint') }}</p>
            <ExpertPolicyButton kind="scope" :owner-id="scopeId" :tenant-id="tenantId"
              :label="targetLabel || scopeId" :disabled="busy || stale || loading" />
          </div>
          <div>
            <strong>{{ tr('shared') }}</strong>
            <p>{{ tr('sharedHint') }}</p>
            <t-button variant="text" theme="primary" :disabled="busy || stale || loading" @click="relayOpen = true">
              {{ t('octoWorkspace.relay.title') }} ›
            </t-button>
          </div>
        </div>
        <OctoRelayDialog v-if="relayOpen" :scope="snapshot.scope" :source="targetLabel || scopeId"
          :key="scopeId" @close="relayOpen = false" />
      </details>
      <div v-if="shown" class="rules">
        <div class="member-questions">
          <label><input type="checkbox" :checked="shown.member_questions_enabled" :disabled="!draft || busy" @change="togglePolicy('member_questions_enabled')"> {{ tr('member_questions_enabled') }}</label>
          <p>{{ tr('questionsHint', { mention: '@' }) }}</p>
          <p v-if="shown.member_questions_enabled && !effectiveQueryCount" role="status">{{ tr('questionsUnavailable') }}</p>
        </div>
        <label v-if="!snapshot.scope.subarea_id"><input type="checkbox" :checked="shown.aggregate_child_issues" :disabled="!draft || busy" @change="togglePolicy('aggregate_child_issues')"> {{ tr('aggregate_child_issues') }}</label>
        <label><input type="checkbox" :checked="shown.allow_knowledge_creation" :disabled="!draft || busy" @change="togglePolicy('allow_knowledge_creation')"> {{ tr('allow_knowledge_creation') }}</label>
        <label><input type="checkbox" :checked="shown.allow_public_web" :disabled="!draft || busy" @change="togglePolicy('allow_public_web')"> {{ tr('allow_public_web') }}</label>
      </div>

      <details v-if="!draft" class="diagnostics">
        <summary>{{ tr('diagnostics') }}</summary>
        <p>{{ tr('groupId') }} · {{ snapshot.scope.group_id }}<template v-if="snapshot.scope.subarea_id"> · {{ tr('subareaId') }} · {{ snapshot.scope.subarea_id }}</template></p>
        <p>{{ tr('name') }} · {{ snapshot.scope.display_name }} · {{ tr(snapshot.scope.sync_status === 'verified' ? 'verified' : 'pending') }}</p>
        <div class="actions">
          <t-button variant="outline" :loading="busy" @click="syncName">{{ tr('sync') }}</t-button>
          <t-input v-model="roleUID" :placeholder="tr('uid')" :aria-label="tr('uid')" class="role-input" />
          <t-button variant="outline" :loading="checkingRole" :disabled="!roleUID.trim()" @click="checkRole">{{ tr('checkRole') }}</t-button>
        </div>
        <OctoPermissionCheck :key="snapshot.revision" :scope-id="scopeId" :uid="roleUID" :label="targetLabel || scopeId" />
        <p v-if="roleResult" role="status">{{ roleResult }}</p>
      </details>
    </section>
  </t-loading>

  <t-dialog v-model:visible="previewOpen" :header="tr('confirmChanges')" :cancel-btn="tr('cancel')" width="min(500px, 94vw)" attach="body" :close-on-overlay-click="false"
    :confirm-loading="busy" :confirm-btn="{ content: tr('confirmSave'), disabled: stale }" @confirm="save">
    <p>{{ targetLabel }}</p>
    <ul v-if="policyChanges.length"><li v-for="change in policyChanges" :key="change">{{ change }}</li></ul>
    <p v-if="!preview?.impacts.some(i => i.changes.length)">{{ tr('unchanged') }}</p>
    <div v-else class="impact-list">
      <section v-for="impact in preview?.impacts.filter(i => i.changes.length)" :key="impact.scope_id">
        <h4>{{ impact.display_name }}<span v-if="impact.scope_id !== scopeId"> · {{ tr('affected') }}</span></h4>
        <ul><li v-for="change in impact.changes" :key="change.knowledge_base_id">
          {{ label(change.knowledge_base_id) }} · {{ accessLabel(change.before, change.knowledge_base_id) }} →
          {{ accessLabel(change.after, change.knowledge_base_id) }}<span v-if="change.before.query_mode === 'direct' && change.after.query_mode === 'inherited'">{{ tr('retained') }}</span>
        </li></ul>
      </section>
    </div>
  </t-dialog>

  <t-dialog v-model:visible="removeOpen" :header="tr('removeTitle')" :cancel-btn="tr('cancel')" width="min(500px, 94vw)" attach="body" :close-on-overlay-click="false"
    :confirm-loading="busy" :confirm-btn="{ content: tr('removeConfirm'), theme: 'danger', disabled: stale || !!snapshot?.child_areas.length }" @confirm="remove">
    <p>{{ targetLabel }}</p>
    <template v-if="snapshot?.child_areas.length">
      <p>{{ tr('removeChildren', { count: snapshot.child_areas.length }) }}</p>
      <ul><li v-for="area in snapshot.child_areas" :key="area.subarea_id">{{ area.display_name }}</li></ul>
    </template>
    <p v-else>{{ tr('removeHint') }}</p>
  </t-dialog>
</template>

<script setup lang="ts">
import { restoreScopeDraft, scopeDraft, scopeFlags as flags, type ScopeFlag as Flag } from './octoScopeDraft'
import { scopeQueryNote } from './octoScopeDisplay'
import OctoPermissionCheck from './OctoPermissionCheck.vue'
import OctoRelayDialog from './OctoRelayDialog.vue'
import ExpertPolicyButton from '@/components/ExpertPolicyButton.vue'
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { MessagePlugin } from 'tdesign-vue-next'
import { listKnowledgeBases, type KBIMVisibility } from '@/api/knowledge-base'
import {
  inspectMemberRole, previewOctoConfiguration, readOctoConfiguration, removeOctoScope,
  saveOctoConfiguration, syncScopeName, type OctoAccessState, type OctoConfigurationPreview,
  type OctoConfigurationSnapshot, type OctoScope, type OctoScopeConfiguration,
} from '@/api/octo'

const { t, locale } = useI18n()
const tr = (key: string, params: Record<string, number | string> = {}) => t('channelTeam.area.' + key, params)
const props = defineProps<{ scopeId: string; allowSwitch?: boolean; groupName?: string; botName?: string; tenantId: string }>()
const emit = defineEmits<{ switchBot: []; editing: [boolean]; removed: [OctoScope]; saved: [] }>()
const snapshot = ref<OctoConfigurationSnapshot | null>(null)
const draft = ref<OctoScopeConfiguration | null>(null)
const relayOpen = ref(false)
const preview = ref<OctoConfigurationPreview | null>(null)
const previewOpen = ref(false), removeOpen = ref(false), loading = ref(false), busy = ref(false), stale = ref(false)
const error = ref(''), kbSearch = ref(''), roleUID = ref(''), roleCode = ref(''), checkingRole = ref(false)
const roleResult = computed(() => {
  const role = roleCode.value
  if (!role) return ''
  if (role === 'botAdminUnknown' || role === 'roleFailed') return tr(role)
  const title = role === 'owner' || role === 'member' ? t('octoWorkspace.relay.' + role) : tr(role)
  return roleUID.value.trim() + ' · ' + title
})
const catalog = ref<Array<{ id: string; name: string; tenant_id?: string | number; is_temporary?: boolean; im_visibility?: KBIMVisibility }>>([])
const tenantPublicIDs = computed(() => {
  // An empty server list is authoritative. Only older servers need the catalog fallback.
  const ids = (previewOpen.value ? preview.value?.public_query_ids : undefined) ?? snapshot.value?.public_query_ids
  if (ids !== undefined) return new Set(ids)
  return new Set(catalog.value
    .filter(kb => !kb.is_temporary && kb.tenant_id != null && String(kb.tenant_id) === props.tenantId && kb.im_visibility === 'tenant_public')
    .map(kb => kb.id))
})
const editableKBs = computed(() => new Set([
  ...catalog.value.filter(kb => String(kb.tenant_id ?? props.tenantId) === props.tenantId).map(kb => kb.id),
  ...(snapshot.value?.query_ids ?? []), ...(snapshot.value?.manage_ids ?? []),
]))
const names = computed(() => new Map(catalog.value.map(kb => [kb.id, kb.name])))
const label = (id: string) => names.value.get(id) || id
function accessLabel(state: OctoAccessState, kbId: string) {
  const query = state.query_mode === 'none' && tenantPublicIDs.value.has(kbId)
    ? tr('tenantPublicQuery')
    : tr(state.query_mode)
  return query + ' / ' + tr(state.can_manage ? 'managed' : 'unmanaged')
}
const targetLabel = computed(() => snapshot.value && [
  props.botName || snapshot.value.scope.account_id, props.groupName || snapshot.value.scope.group_id,
  snapshot.value.scope.subarea_id ? snapshot.value.scope.display_name : tr('main'),
].join(' / '))
const baseline = computed(() => snapshot.value ? scopeDraft(snapshot.value) : null)
const shown = computed(() => draft.value || baseline.value)
const inherited = computed(() => new Set(shown.value?.inherit_parent ? snapshot.value?.parent_query_ids : []))
const parentQuerySet = computed(() => new Set(snapshot.value?.parent_query_ids ?? []))
const fallsBackToInherited = (kbId: string) => Boolean(
  draft.value && snapshot.value?.scope.subarea_id && draft.value.inherit_parent &&
  baseline.value?.query_ids.includes(kbId) && !draft.value.query_ids.includes(kbId) && parentQuerySet.value.has(kbId),
)
const boundQueryIDs = computed(() => new Set([...(shown.value?.query_ids ?? []), ...inherited.value]))
const effectiveQueryCount = computed(() => new Set([...boundQueryIDs.value, ...tenantPublicIDs.value]).size)
const manageCount = computed(() => shown.value?.manage_ids.length ?? 0)
const rows = computed(() => {
  const c = shown.value
  if (!c) return []
  const direct = new Set(c.query_ids), managed = new Set(c.manage_ids)
  const ids = new Set([...boundQueryIDs.value, ...managed, ...tenantPublicIDs.value, ...(draft.value ? editableKBs.value : [])])
  const keyword = kbSearch.value.trim().toLowerCase()
  return [...ids].filter(id => !draft.value || !keyword || (label(id) + ' ' + id).toLowerCase().includes(keyword))
    .map(id => ({ id, mode: (direct.has(id) ? 'direct' : inherited.value.has(id) ? 'inherited' : 'none') as OctoAccessState['query_mode'], manage: managed.has(id) }))
    .sort((a, b) => label(a.id).localeCompare(label(b.id), locale.value))
})
const policyChanges = computed(() => {
  const before = baseline.value, after = draft.value
  if (!before || !after) return []
  return flags.filter(key => before[key] !== after[key])
    .map(key => tr(key) + ' · ' + tr(after[key] ? 'turnOn' : 'turnOff'))
})
const hasChanges = computed(() => {
  const before = baseline.value, after = draft.value
  if (!before || !after) return false
  return policyChanges.value.length > 0 || (['query_ids', 'manage_ids'] as const).some(key =>
    before[key].length !== after[key].length || before[key].some(id => !after[key].includes(id)))
})
let active = true
onBeforeUnmount(() => { active = false })
onMounted(load)

function failure(e: unknown, fallback: string) {
  const response = e as { code?: string; status?: number }
  if (response?.code === 'octo_stale_preview' || (response?.status === 409 && !response?.code)) {
    stale.value = true
    error.value = draft.value ? 'staleDraft' : 'stale'
  } else if (response?.code === 'octo_scope_schedule') {
    error.value = 'schedule'
  } else if (response?.code === 'octo_scope_children') {
    error.value = 'children'
  } else error.value = fallback
}
async function reload() {
  if (!draft.value || !baseline.value || !snapshot.value) return load()
  if (busy.value) return
  busy.value = true
  try {
    const { data } = await readOctoConfiguration(props.scopeId)
    if (!active || !draft.value || !baseline.value || !snapshot.value) return
    const old = snapshot.value.scope
    if (data.scope.id !== old.id || data.scope.account_id !== old.account_id ||
        data.scope.group_id !== old.group_id || data.scope.subarea_id !== old.subarea_id) throw new Error()
    const restored = restoreScopeDraft(baseline.value, draft.value, data)
    snapshot.value = data
    draft.value = restored
    preview.value = null
    previewOpen.value = stale.value = false
    error.value = ''
    await MessagePlugin.info(tr(hasChanges.value ? 'kept' : 'applied'))
  } catch {
    if (active) error.value = 'reloadFailed'
  } finally {
    if (active) busy.value = false
  }
}
async function load() {
  loading.value = true; error.value = ''; stale.value = false; cancelEdit()
  try {
    const [config, kbs] = await Promise.all([readOctoConfiguration(props.scopeId), listKnowledgeBases()])
    if (!active) return
    snapshot.value = config.data; catalog.value = kbs.data || []
  } catch { if (active) { snapshot.value = null; error.value = 'loadFailed' } }
  finally { if (active) loading.value = false }
}
function startEdit() {
  if (!baseline.value) return
  draft.value = { ...baseline.value, query_ids: [...baseline.value.query_ids], manage_ids: [...baseline.value.manage_ids] }
  kbSearch.value = ''; error.value = ''; emit('editing', true)
}
function cancelEdit() {
  draft.value = null; preview.value = null; previewOpen.value = false; emit('editing', false)
}
function toggle(key: 'query_ids' | 'manage_ids', id: string) {
  if (!draft.value || busy.value) return
  const values = draft.value[key]
  draft.value[key] = values.includes(id) ? values.filter(k => k !== id) : [...values, id]
}
function togglePolicy(key: Flag) { if (draft.value && !busy.value) draft.value[key] = !draft.value[key] }
async function review() {
  if (!snapshot.value || !draft.value || busy.value || stale.value) return
  busy.value = true; error.value = ''
  try {
    const result = await previewOctoConfiguration(props.scopeId, snapshot.value.revision, draft.value)
    if (active) { preview.value = result.data; previewOpen.value = true }
  } catch (e) { if (active) failure(e, 'previewFailed') }
  finally { if (active) busy.value = false }
}
async function save() {
  if (!snapshot.value || !draft.value || !preview.value || busy.value || stale.value) return
  busy.value = true; error.value = ''
  try {
    await saveOctoConfiguration(props.scopeId, snapshot.value.revision, preview.value.token, draft.value)
    if (!active) return
    await load()
    if (active) { emit('saved'); await MessagePlugin.success(tr('saved')) }
  } catch (e) {
    if (active) { previewOpen.value = false; failure(e, 'saveFailed') }
  } finally { if (active) busy.value = false }
}
async function remove() {
  const s = snapshot.value
  if (!s || s.child_areas.length || busy.value || stale.value) return
  busy.value = true; error.value = ''
  try {
    await removeOctoScope(props.scopeId, s.revision)
    if (active) { removeOpen.value = false; emit('removed', s.scope); await MessagePlugin.success(tr('removed')) }
  } catch (e) { if (active) { removeOpen.value = false; failure(e, 'removeFailed') } }
  finally { if (active) busy.value = false }
}
async function syncName() {
  if (busy.value) return
  busy.value = true; error.value = ''
  try { await syncScopeName(props.scopeId); if (active) await load() }
  catch { if (active) error.value = 'syncFailed' }
  finally { if (active) busy.value = false }
}
watch(roleUID, () => { roleCode.value = '' })
async function checkRole() {
  const uid = roleUID.value.trim()
  if (!uid || checkingRole.value) return
  checkingRole.value = true; roleCode.value = ''
  try {
    const { data } = await inspectMemberRole(props.scopeId, uid)
    if (active && uid === roleUID.value.trim()) {
      roleCode.value = data.reason === 'bot_admin_not_proven' ? 'botAdminUnknown'
        : ['owner', 'admin', 'member'].includes(data.role) ? data.role : 'roleUnknown'
    }
  } catch { if (active && uid === roleUID.value.trim()) roleCode.value = 'roleFailed' }
  finally { if (active) checkingRole.value = false }
}
</script>

<style scoped>
.scope-editor { min-width: 0; overflow-wrap: anywhere; }
.product-bots { margin-bottom: 14px; }
.product-bots summary { color: var(--td-brand-color); cursor: pointer; }
.product-bots p { margin: 6px 0; color: var(--td-text-color-secondary); }
.product-options { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 230px), 1fr)); gap: 12px; }
.product-options > div { display: grid; justify-items: start; grid-template-rows: auto 1fr auto; padding: 12px; border: 1px solid var(--td-component-border); border-radius: var(--app-radius-md); }
.product-options :deep(.t-button), .actions :deep(.t-button) { max-width: 100%; min-height: 32px; height: auto; white-space: normal; }
.product-options :deep(.t-button__text), .actions :deep(.t-button__text) { white-space: normal; overflow-wrap: anywhere; }
.editor-heading > div { min-width: 0; }
.editor-heading,.section-heading,.actions { display: flex; flex-wrap: wrap; align-items: center; gap: 10px; }
.editor-heading,.section-heading { justify-content: space-between; margin: 0 0 14px; }
.editor-heading h2,.section-heading h3 { margin: 0; }
.editor-heading p,.inherit-box p,.section-heading span,.muted,small,.diagnostics p { color: var(--td-text-color-secondary); }
.inherit-box { padding: 12px 14px; background: var(--td-brand-color-light); border-radius: var(--app-radius-md); margin: 16px 0; }
.inherit-box p { margin: 4px 0 0; }
.section-heading { margin-top: 20px; }
.table-wrap { overflow-x: auto; border: 1px solid var(--td-component-border); border-radius: var(--app-radius-md); }
table { width: 100%; border-collapse: collapse; }
th,td { padding: 10px 12px; text-align: left; border-bottom: 1px solid var(--td-component-border); overflow-wrap: anywhere; }
th { background: var(--td-bg-color-secondarycontainer); font-weight: 500; }
tr:last-child td { border-bottom: 0; }
small { display: block; }
.kb-search { max-width: 420px; margin-bottom: 10px; }
.rules { display: flex; flex-wrap: wrap; gap: 12px 18px; }
.member-questions { flex-basis: 100%; }
.member-questions p { color: var(--td-text-color-secondary); margin: 6px 0 0; }
label { cursor: pointer; }
input { accent-color: var(--td-brand-color); }
.diagnostics { margin-top: 22px; }
.diagnostics summary { cursor: pointer; }
.role-input { max-width: 240px; }
.impact-list { max-height: min(430px, 55vh); overflow: auto; }
.impact-list h4 { margin-bottom: 5px; }
</style>
