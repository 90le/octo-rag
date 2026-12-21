<template>
  <div class="picker">
    <div class="row">
      <t-select v-model="choice" class="grow" filterable clearable :disabled="loading"
        :placeholder="t('agentTeam.templates')" :aria-label="t('agentTeam.templates')" :options="choices" />
      <t-button theme="default" variant="text" @click="manage = true">{{ tr('manage') }}</t-button>
    </div>
    <p v-if="error" role="alert">{{ error }} <t-button variant="text" @click="reload()">{{ t('common.retry') }}</t-button></p>
    <div v-if="preview" class="preview">
      <div class="row">
        <strong class="grow">{{ label }}</strong>
        <t-button v-if="!savedFixed" variant="outline" :disabled="loading || !!invalid || busy" @click="apply">{{ t('agentTeam.reuse') }}</t-button>
      </div>
      <p>{{ members }}</p>
      <p v-if="!savedFixed">{{ impact }}</p>
      <p v-else>{{ coordinator }} · {{ savedFixed.scenario }} · {{ t('agentTeam.fixed.notice') }}</p>
      <p v-if="invalid" role="alert">{{ invalid }}</p>
    </div>
  </div>
  <t-dialog v-if="manage" v-model:visible="manage" attach="body" placement="center" :header="tr('manage')"
    width="min(520px, 94vw)" :footer="false" :close-on-overlay-click="false">
    <div class="management" data-assistant-redact>
      <t-select v-model="choice" :aria-label="t('agentTeam.templates')" :placeholder="tr('new')"
        :disabled="loading" :options="choices" clearable filterable />
      <p v-if="error" role="alert">{{ error }} <t-button variant="text" @click="reload()">{{ t('common.retry') }}</t-button></p>
      <p v-if="preview">{{ members }} {{ savedFixed ? savedFixed.scenario : impact }}</p>
      <p v-if="invalid" role="alert">{{ invalid }}</p>
      <template v-if="savedFixed && (item?.bound || !item?.owned)">
        <p>{{ coordinator }}</p>
        <p>{{ savedFixed.instructions }}</p>
      </template>
      <p v-if="item?.bound" role="alert">{{ tr('bound') }}</p>
      <template v-if="!item || (item.owned && !item.bound)">
        <t-checkbox v-if="lead && online && !choice" :checked="!!fixed" :disabled="loading" @change="toggleFixed">
          {{ t('agentTeam.fixed.title') }}
        </t-checkbox>
        <t-input v-model="name" :aria-label="t('agentTeam.templateName')" :placeholder="t('agentTeam.templateName')" :maxlength="60" />
        <template v-if="fixed && lead">
          <p>{{ t('agentTeam.fixed.notice') }}</p>
          <p v-if="duplicate" role="alert">{{ t('agentTeam.fixed.duplicate') }}</p>
          <FixedTeamFields v-model="fixed" ref="editor" :lead="lead" :products="canShare" :resources="resources" />
        </template>
        <div v-if="lead && online" class="row">
          <t-checkbox v-if="canShare" v-model="shared" :disabled="loading" @change="onShareChange">{{ tr('share') }}</t-checkbox>
          <t-popconfirm :content="shared ? tr('shareNotice') : tr('privateNotice')" @confirm="save">
            <t-button class="save" :disabled="!canSave">{{ fixed ? t('agentTeam.fixed.save') : tr(localItem ? 'import' : item ? 'update' : 'cloud') }}</t-button>
          </t-popconfirm>
        </div>
        <details v-if="lead && online && canBindIM" class="im-grants">
          <summary>{{ tr('imBinding') }}</summary>
          <p>{{ tr('imBindingHint') }}</p>
          <p v-if="mixed">{{ t('agentTeam.fixed.scope') }}</p>
          <p v-if="mixed && imGrants.length && !scopeLoading && (scopeError || !scopeOptions.length)" role="alert">
            {{ tr('noScopes') }}
            <t-button variant="text" @click="loadScopes">{{ t('common.retry') }}</t-button>
          </p>
          <div v-for="(grant, index) in imGrants" :key="'im' + index" class="row im-row">
            <t-select v-if="mixed" filterable :value="grant.scope_id" :options="scopeOptions"
              :aria-label="tr('verifiedScope')" :placeholder="tr('verifiedScope')" :loading="scopeLoading"
              :disabled="loading || scopeLoading" @change="chooseScope(grant, $event)" />
            <template v-else>
              <t-input v-model="grant.account_id" placeholder="Octo account_id" />
              <t-input v-model="grant.scope_id" :placeholder="tr('imScope')" />
            </template>
            <t-input v-model="grant.user_id" placeholder="Octo UID" />
            <t-button size="small" variant="text" @click="imGrants.splice(index, 1)">{{ t('common.delete') }}</t-button>
          </div>
          <t-button variant="text" size="small" :disabled="imGrants.length >= 100" @click="addIMGrant">+ {{ tr('addIMBinding') }}</t-button>
        </details>
        <p v-if="lead">{{ tr('permissions') }}</p>
      </template>
      <div v-if="!item && !fixed">
        <div class="row">
          <t-popconfirm :content="t('agentTeam.replaceTemplate')" @confirm="emit('local', name.trim(), 'save')">
            <t-button v-if="exists" variant="outline" :disabled="busy || loading">{{ t('agentTeam.replace') }}</t-button>
          </t-popconfirm>
          <t-button v-if="!exists" variant="outline" :disabled="busy || loading || !name.trim()"
            @click="emit('local', name.trim(), 'save')">{{ tr('localSave') }}</t-button>
          <t-popconfirm v-if="localItem" :content="t('agentTeam.deleteTemplate')" @confirm="removeLocal">
            <t-button variant="text" theme="danger" :disabled="loading">{{ t('common.delete') }}</t-button>
          </t-popconfirm>
        </div>
        <p>{{ t('agentTeam.localOnly') }}</p>
      </div>
      <template v-if="item?.owned">
        <div v-if="item.shared" class="row">
          <strong class="grow">{{ tr('workspace') }}</strong>
          <t-popconfirm :content="tr('unshareNotice')" @confirm="unshare">
            <t-button variant="text" theme="danger" :disabled="loading">{{ tr('unshare') }}</t-button>
          </t-popconfirm>
        </div>
        <div v-if="item.revision > 1 && !item.bound">
          <div class="row">
            <strong class="grow">{{ tr('history') }} · v{{ item.revision }}</strong>
            <t-input-number v-model="version" :min="1" :max="item.revision - 1" :disabled="loading" />
            <t-popconfirm :content="tr('restoreNotice')" @confirm="restore">
              <t-button theme="primary" variant="text" :disabled="loading">{{ tr('restore') }}</t-button>
            </t-popconfirm>
          </div>
          <p>{{ tr('restoreNotice') }}</p>
        </div>
      </template>
    </div>
  </t-dialog>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { MessagePlugin } from 'tdesign-vue-next'
import { listScopes, type OctoScope } from '@/api/octo'
import type { CollaborationConfig } from '@/api/chat/collaboration'
import {
  listTeamTemplates, readTeamTemplate, restoreTeamTemplate, saveTeamTemplate, unshareTeamTemplate,
  type TeamHeader, type TeamIMGrant, type FixedTeam,
} from '@/api/teamTemplates'
import { copyTeam, teamDraft, teamError, teamLimits, type TeamResources } from '@/utils/agentTeam'
import FixedTeamFields from './FixedTeamFields.vue'
import { fixedConfig } from '@/utils/fixedTeam'
import type { TeamTemplate } from '@/utils/teamTemplates'

const props = defineProps<{
  lead?: string; local: TeamTemplate[]; draft: CollaborationConfig; busy: boolean; policy?: CollaborationConfig; resources: TeamResources
}>()
const emit = defineEmits<{
  local: [name: string, action: 'reuse' | 'save' | 'delete']
  apply: [config: CollaborationConfig]
}>()
const { t } = useI18n()
const tr = (key: string) => t('agentTeam.server.' + key)
const choice = ref(''), name = ref(''), version = ref(1)
const manage = ref(false), loading = ref(false), online = ref(false), canShare = ref(false), shared = ref(false)
const rows = ref<TeamHeader[]>([]), error = ref('')
const preview = ref<CollaborationConfig>()
const savedFixed = ref<FixedTeam>()
const fixed = ref<FixedTeam>()
const editor = ref<InstanceType<typeof FixedTeamFields>>()
function toggleFixed(on: boolean) {
  if (!choice.value && !loading.value) fixed.value = on ? { seats: [] } : undefined
}
function resetFixed() {
  fixed.value = savedFixed.value ? JSON.parse(JSON.stringify(savedFixed.value)) : undefined
  if (fixed.value && fixed.value.coordinator_agent_id === props.lead) delete fixed.value.coordinator_agent_id
}
watch(manage, open => {
  if (!open && !loading.value && (fixed.value || savedFixed.value)) {
    resetFixed()
    name.value = item.value?.name ?? ''
    shared.value = item.value?.shared ?? false
    imGrants.value = []
  }
})
const imGrants = ref<TeamIMGrant[]>([])
const localItem = computed(() => props.local.find(x => choice.value === 'local:' + x.name))
const item = computed(() => rows.value.find(x => choice.value === 'team:' + x.id))
const exists = computed(() => props.local.some(x => x.name === name.value.trim()))
const choices = computed(() => [
  ...props.local.map(row => ({ value: 'local:' + row.name, label: tr('localTemplate') + ' · ' + row.name })),
  ...rows.value.map(row => ({ value: 'team:' + row.id, label: tr('versionedTemplate') + ' · ' + row.name + ' · v' + row.revision + ' · ' + tr(row.shared ? 'workspace' : 'personal') })),
])
const label = computed(() => choices.value.find(x => x.value === choice.value)?.label)
const coordinator = computed(() => {
  const id = savedFixed.value?.coordinator_agent_id
  if (!id || id === props.lead) return t('agentTeam.fixed.entry')
  const selected = props.resources.agents.find(agent => agent.value === id)
  return t('agentTeam.fixed.coordinator') + ' · ' + (selected?.label || t('agentTeam.unavailable'))
})
const members = computed(() => savedFixed.value?.seats.map(s =>
  [t('agentTeam.fixed.' + s.kind), s.display_name || s.ref, 'v' + s.revision, s.role].join(' · ')).join(' / ') || preview.value?.members?.map(m => [m.name, m.role].filter(Boolean).join(' · ')).join(' / ') || t('agentTeam.autoTeam'))
const impact = computed(() => {
  const next = teamDraft(preview.value, props.policy)
  return t('agentTeam.server.impact', { mode: t('channelTeam.' + next.mode), count: next.max_concurrency, seconds: next.timeout_seconds })
})
const invalid = computed(() => {
  const problem = preview.value && teamError(preview.value, props.resources, props.policy)
  return problem ? t('agentTeam.' + problem, teamLimits(props.policy)) : ''
})
const saveConfig = computed(() => fixed.value
  ? fixedConfig(preview.value ?? { ...props.draft, members: [] }, fixed.value)
  : localItem.value?.config ?? props.draft)
const canBindIM = computed(() => canShare.value && shared.value && saveConfig.value.mode !== 'off' && (fixed.value?.seats.length ?? saveConfig.value.members?.length ?? 0) > 0)
const mixed = computed(() => fixed.value?.seats.some(s => s.kind === 'octo_product') === true)
const scopeLoading = ref(false), scopeError = ref(false)
const scopes = ref<OctoScope[]>([])
const scopeOptions = computed(() => scopes.value.map(s => ({
  value: s.id,
  label: [s.display_name, s.account_id, s.group_id, s.subarea_id].filter(Boolean).join(' · '),
})))
function chooseScope(grant: TeamIMGrant, id: unknown) {
  const scope = scopes.value.find(s => s.id === id)
  grant.account_id = scope?.account_id || ''
  grant.scope_id = scope?.id || ''
}
let scopeGeneration = 0
async function loadScopes() {
  const run = ++scopeGeneration
  scopes.value = []
  scopeError.value = false
  scopeLoading.value = true
  const verified: OctoScope[] = []
  const seen = new Set<string>()
  try {
    for (let offset = 0; ; ) {
      const { data } = await listScopes(offset)
      if (!active || scopeGeneration !== run) return
      for (const row of data) {
        if (!row.id || seen.has(row.id)) throw new Error()
        seen.add(row.id)
        if (row.name_source === 'octo' && row.sync_status === 'verified' && row.verified_at &&
            row.member_questions_enabled && row.display_name && row.account_id && row.group_id) verified.push(row)
      }
      if (data.length < 100) break
      offset += data.length
    }
    scopes.value = verified
  } catch {
    if (active && run === scopeGeneration) scopeError.value = true
  } finally {
    if (active && run === scopeGeneration) scopeLoading.value = false
  }
}
watch(() => manage.value && canBindIM.value && mixed.value && imGrants.value.length > 0, open => {
  if (open) void loadScopes()
  else {
    scopeGeneration++
    scopes.value = []
    scopeLoading.value = scopeError.value = false
  }
}, { flush: 'sync' })
const imGrantsValid = computed(() => imGrants.value.length <= 100 && imGrants.value.every(g => {
  const userId = g.user_id.trim()
  if (mixed.value && !scopes.value.some(s => s.id === g.scope_id && s.account_id === g.account_id)) return false
  return !!g.account_id.trim() && !!userId && !userId.endsWith('_bot')
}))
const duplicate = computed(() => rows.value.some(r => r.owned && r.id !== item.value?.id &&
  r.name.toLowerCase() === name.value.trim().toLowerCase()))
const canSave = computed(() => !props.busy && !loading.value && !!name.value.trim() && !!props.lead && online.value &&
  (!fixed.value || (manage.value && saveConfig.value.mode !== 'off' && editor.value?.valid === true && !teamError(saveConfig.value, props.resources, props.policy)
    && !duplicate.value)) &&
  (!choice.value || (!!preview.value && !invalid.value)) && (!item.value || (item.value.owned && !item.value.bound)) &&
  (!imGrants.value.length || (canBindIM.value && imGrantsValid.value)))

let active = true
onBeforeUnmount(() => { active = false })
onMounted(() => reload())
watch(choice, () => { if (!loading.value) void inspect() })
async function read(row: TeamHeader) {
  const { data } = await readTeamTemplate(row)
  if (data.id !== row.id || data.revision !== row.revision || data.lead_agent_id !== props.lead) throw new Error()
  return {
    fixed: data.fixed_team,
    config: copyTeam(data.config),
    imGrants: JSON.parse(JSON.stringify(data.im_grants || [])) as TeamIMGrant[],
  }
}
function onShareChange(checked: boolean) {
  if (!checked) imGrants.value = []
}
function addIMGrant() {
  imGrants.value.push({ account_id: '', scope_id: '', user_id: '' })
}
async function inspect() {
  fixed.value = savedFixed.value = undefined
  preview.value = undefined
  imGrants.value = []
  error.value = ''
  const row = item.value
  name.value = row?.name ?? localItem.value?.name ?? ''
  shared.value = row?.shared ?? false
  version.value = Math.max(1, (row?.revision ?? 1) - 1)
  if (!row) {
    if (localItem.value) preview.value = copyTeam(localItem.value.config)
    return
  }
  if (!row.available) { error.value = t('agentTeam.unavailable'); return }
  loading.value = true
  try {
    const detail = await read(row)
    if (active && item.value === row) {
      savedFixed.value = detail.fixed
      resetFixed()
      preview.value = detail.config
      imGrants.value = row.owned ? detail.imGrants : []
    }
  } catch { error.value = tr('failed') }
  finally { loading.value = false }
}
async function reload(id = item.value?.id) {
  if (!props.lead || !active) return
  loading.value = true
  error.value = ''
  online.value = false
  preview.value = undefined
  try {
    const { data } = await listTeamTemplates(props.lead)
    if (!active) return
    rows.value = data.items
    canShare.value = data.can_share
    online.value = true
    choice.value = id && data.items.some(x => x.id === id) ? 'team:' + id : ''
    await inspect()
  } catch { error.value = tr('failed') }
  finally { loading.value = false }
}
async function apply() {
  if (savedFixed.value || !preview.value || invalid.value || props.busy || loading.value) return
  if (localItem.value) { emit('local', localItem.value.name, 'reuse'); return }
  const row = item.value
  if (!row) return
  loading.value = true
  try {
    const detail = await read(row)
    if (!detail.fixed && active && item.value === row && !props.busy && !teamError(detail.config, props.resources, props.policy)) emit('apply', detail.config)
  } catch { preview.value = undefined; error.value = tr('failed') }
  finally { loading.value = false }
}
async function write(job: () => ReturnType<typeof saveTeamTemplate>) {
  if (loading.value || !active || !online.value) return
  loading.value = true
  error.value = ''
  try {
    const { data } = await job()
    if (active) { MessagePlugin.success(t('agentTeam.saved')); await reload(data.id) }
  } catch { preview.value = undefined; error.value = tr('failed'); online.value = false }
  finally { loading.value = false }
}
function save() {
  if (!canSave.value || !props.lead) return
  const row = item.value
  const normalizedGrants = canBindIM.value && imGrants.value.length
    ? imGrants.value.map(g => ({ account_id: g.account_id.trim(), scope_id: g.scope_id.trim(), user_id: g.user_id.trim() }))
    : undefined
  const body = { id: row?.id ?? '', revision: row?.revision ?? 0, name: name.value.trim(),
    lead_agent_id: props.lead, shared: shared.value, fixed_team: fixed.value ? JSON.parse(JSON.stringify(fixed.value)) as FixedTeam : undefined,
    config: copyTeam(saveConfig.value), im_grants: normalizedGrants }
  void write(() => saveTeamTemplate(body))
}
function unshare() {
  const row = item.value
  if (row?.owned && row.shared) void write(() => unshareTeamTemplate(row))
}
function restore() {
  const row = item.value
  if (row?.owned && !row.bound && Number.isInteger(version.value) && version.value > 0 && version.value < row.revision)
    void write(() => restoreTeamTemplate(row, version.value))
}
function removeLocal() {
  if (localItem.value) emit('local', localItem.value.name, 'delete')
  choice.value = ''
}
</script>

<style scoped>
.picker, .management, .preview { display: grid; gap: 12px; grid-template-columns: minmax(0, 1fr); }
.management { max-height: 65dvh; overflow: auto; padding: 2px; }
.preview { border: 1px solid var(--td-component-border); border-radius: var(--app-radius-lg); padding: 12px; }
.row { display: flex; gap: 8px; flex-wrap: wrap; align-items: center; }
.grow { flex: 1 1 140px; min-width: 0; }
p { margin: 4px 0 0; color: var(--td-text-color-secondary); font-size: var(--app-text-sm); overflow-wrap: anywhere; }
p[role=alert] { color: var(--td-error-color); }
.save { margin-left: auto; }
.im-grants summary { cursor: pointer; font-size: var(--app-text-sm); }
.im-row { padding: 6px 0; }
.im-row :deep(.t-select__wrap) { flex: 1 1 100%; min-width: 0; }
.im-row > :deep(.t-input__wrap) { flex: 1 1 130px; min-width: 0; }
</style>
