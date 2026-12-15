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
        <t-button variant="outline" :disabled="loading || !!invalid || busy || protectedTemplate" @click="apply">{{ t('agentTeam.reuse') }}</t-button>
      </div>
      <p>{{ members }}</p>
      <p v-if="!protectedTemplate">{{ impact }}</p>
      <p v-if="item">{{ tr(savedPolicy.roster) }} · {{ tr('coordinator') }} · {{ coordinatorName }}</p>
      <p v-if="protectedTemplate" role="alert">{{ tr('protected') }}</p>
      <p v-else-if="item">{{ tr('copyScope') }}</p>
      <p v-if="invalid" role="alert">{{ invalid }}</p>
    </div>
  </div>
  <t-dialog v-if="manage" v-model:visible="manage" attach="body" placement="center" :header="tr('manage')"
    width="min(520px, 94vw)" :footer="false" :close-on-overlay-click="false">
    <div class="management" data-assistant-redact>
      <t-select v-model="choice" :aria-label="t('agentTeam.templates')" :placeholder="tr('new')"
        :disabled="loading" :options="choices" clearable filterable />
      <p v-if="error" role="alert">{{ error }} <t-button variant="text" @click="reload()">{{ t('common.retry') }}</t-button></p>
      <p v-if="preview">{{ members }} · {{ protectedTemplate ? tr('protected') : impact }}</p>
      <p v-if="item && preview">{{ tr(savedPolicy.roster) }} · {{ tr('coordinator') }} · {{ coordinatorName }}</p>
      <p v-if="invalid" role="alert">{{ invalid }}</p>
      <p v-if="item?.bound" role="alert">{{ tr('bound') }}</p>
      <template v-if="!item || (item.owned && !item.bound)">
        <t-input v-model="name" :aria-label="t('agentTeam.templateName')" :placeholder="t('agentTeam.templateName')" :maxlength="60" />
        <section v-if="lead && online" class="policy-box">
          <strong>{{ tr('roster') }}</strong>
          <t-radio-group v-model="roster" :disabled="loading" @change="changeRoster">
            <t-radio value="fixed">{{ tr('fixed') }}</t-radio>
            <t-radio value="flexible">{{ tr('flexible') }}</t-radio>
          </t-radio-group>
          <p>{{ tr(roster === 'fixed' ? 'lockedHint' : 'flexHint') }}</p>
          <label>{{ tr('coordinator') }}
            <t-select v-model="coordinator" clearable :placeholder="tr('entry')" :aria-label="tr('coordinator')"
              :options="leaders" :disabled="loading || fetching" />
          </label>
          <p v-if="coordinator">{{ tr('coordHint') }}</p>
          <label v-if="roster === 'flexible'">{{ tr('supplements') }}
            <t-select v-model="extras" multiple clearable filterable :max="16" :min-collapsed-num="2"
              :placeholder="t('agentTeam.none')" :aria-label="tr('supplements')" :options="candidates"
              :disabled="loading || fetching" />
          </label>
          <t-checkbox v-if="canShare || memberSkills" v-model="memberSkills" :disabled="loading || !canShare">
            {{ tr('memberSkills') }}
          </t-checkbox>
          <p>{{ tr('authority') }}</p>
          <p v-if="directoryError" role="alert">{{ tr('failed') }}
            <t-button variant="text" @click="loadDirectory">{{ t('common.retry') }}</t-button>
          </p>
          <p v-if="policyError" role="alert">{{ policyError }}</p>
        </section>
        <div v-if="lead && online" class="row">
          <t-checkbox v-if="canShare" v-model="shared" :disabled="loading" @change="onShareChange">{{ tr('share') }}</t-checkbox>
          <t-popconfirm :content="shared ? tr('shareNotice') : tr('privateNotice')" @confirm="save">
            <t-button class="save" :disabled="!canSave">{{ tr(localItem ? 'import' : item ? 'update' : 'cloud') }}</t-button>
          </t-popconfirm>
        </div>
        <details v-if="lead && online && canBindIM" class="im-grants">
          <summary>{{ tr('imBinding') }}</summary>
          <p>{{ tr('imBindingHint') }}</p>
          <div v-for="(grant, index) in imGrants" :key="'im' + index" class="row im-row">
            <t-input v-model="grant.account_id" placeholder="Octo account_id" />
            <t-input v-model="grant.user_id" placeholder="Octo UID" />
            <t-input v-model="grant.scope_id" :placeholder="tr('imScope')" />
            <t-button size="small" variant="text" @click="imGrants.splice(index, 1)">{{ t('common.delete') }}</t-button>
          </div>
          <t-button variant="text" size="small" :disabled="imGrants.length >= 100" @click="addIMGrant">+ {{ tr('addIMBinding') }}</t-button>
        </details>
        <p v-if="lead">{{ tr('permissions') }}</p>
      </template>
      <div v-if="!item">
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
import type { CollaborationConfig } from '@/api/chat/collaboration'
import {
  listTeamTemplates, readTeamTemplate, restoreTeamTemplate, saveTeamTemplate, unshareTeamTemplate,
  type TeamHeader, type TeamIMGrant, type TeamPolicy,
} from '@/api/teamTemplates'
import { listInternalExperts, type InternalExpert } from '@/api/internalExpert'
import { copyTeam, teamDraft, teamError, teamLimits, type TeamResources } from '@/utils/agentTeam'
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
const imGrants = ref<TeamIMGrant[]>([])
const localItem = computed(() => props.local.find(x => choice.value === 'local:' + x.name))
const item = computed(() => rows.value.find(x => choice.value === 'team:' + x.id))
const exists = computed(() => props.local.some(x => x.name === name.value.trim()))
const choices = computed(() => [
  ...props.local.map(row => ({ value: 'local:' + row.name, label: row.name + ' · ' + tr('local') })),
  ...rows.value.map(row => ({ value: 'team:' + row.id, label: row.name + ' · v' + row.revision + ' · ' + tr(row.shared ? 'workspace' : 'personal') })),
])
const label = computed(() => choices.value.find(x => x.value === choice.value)?.label)
const members = computed(() => preview.value?.members?.map(m => [m.name, m.role].filter(Boolean).join(' · ')).join(' / ') || t('agentTeam.autoTeam'))
const impact = computed(() => {
  const next = teamDraft(preview.value, props.policy)
  return t('agentTeam.server.impact', { mode: t('channelTeam.' + next.mode), count: next.max_concurrency, seconds: next.timeout_seconds })
})
const invalid = computed(() => {
  const problem = preview.value && teamError(preview.value, props.resources, props.policy)
  return problem ? t('agentTeam.' + problem, teamLimits(props.policy)) : ''
})
const saveConfig = computed(() => localItem.value?.config ?? props.draft)
const canBindIM = computed(() => canShare.value && shared.value && saveConfig.value.mode !== 'off' && (saveConfig.value.members?.length ?? 0) > 0)
const imGrantsValid = computed(() => imGrants.value.length <= 100 && imGrants.value.every(g => {
  const userId = g.user_id.trim()
  return !!g.account_id.trim() && !!userId && !userId.endsWith('_bot')
}))
const directory = ref<InternalExpert[]>([])
const fetching = ref(false), directoryError = ref(false)
const roster = ref<TeamPolicy['roster']>('flexible')
const coordinator = ref(''), extras = ref<string[]>([]), memberSkills = ref(false)
const savedPolicy = ref<TeamPolicy>({ roster: 'fixed' })
const expertKey = (e: {id: string; revision: number}) => e.id + ':' + e.revision
const memberIDs = computed(() => new Set(saveConfig.value.members?.map(m => m.agent_id).filter(Boolean)))
const leaders = computed(() => directory.value
  .filter(e => e.allow_leadership && saveConfig.value.members?.filter(m => m.agent_id === e.agent_id).length === 1)
  .map(e => ({ label: e.name, value: e.agent_id })))
const candidates = computed(() => directory.value
  .filter(e => !memberIDs.value.has(e.agent_id))
  .map(e => ({ label: e.name, value: expertKey(e) })))
function requiresPolicy(policy: TeamPolicy) {
  return !!(policy.allow_member_skills || policy.supplements?.length ||
    (policy.coordinator_agent_id && policy.coordinator_agent_id !== props.lead))
}
const protectedTemplate = computed(() => !!item.value && (item.value.protected || requiresPolicy(savedPolicy.value)))
const coordinatorName = computed(() => {
  const id = savedPolicy.value.coordinator_agent_id
  return !id || id === props.lead ? tr('entry') :
    preview.value?.members?.find(m => m.agent_id === id)?.name || t('agentTeam.unavailable')
})
const policyError = computed(() => {
  if (shared.value && !saveConfig.value.members?.length) return tr('needsMember')
  if (coordinator.value && shared.value) {
    if (!imGrants.value.length || !imGrantsValid.value) return tr('coordScope')
    const members = saveConfig.value.members || []
    if (members.length < 2 || members.some(m => m.model_id || (m.agent_id === coordinator.value && m.skill_names?.length))) {
      return tr('coordMembers')
    }
  }
  if (memberSkills.value && shared.value && !imGrants.value.length) return tr('skillsNeedScope')
  if (fetching.value) return ''
  if (coordinator.value && !leaders.value.some(e => e.value === coordinator.value)) return tr('invalidRole')
  if (roster.value === 'fixed' && extras.value.length) return tr('invalidRole')
  if (extras.value.some(id => !candidates.value.some(e => e.value === id))) return tr('invalidRole')
  return ''
})
async function loadDirectory() {
  if (fetching.value || !props.lead) return
  fetching.value = true
  directoryError.value = false
  directory.value = []
  try {
    const { data } = await listInternalExperts()
    if (active) directory.value = data.filter(e => e.status === 'published' && e.allow_delegation &&
      e.permissions.includes('invoke') && e.agent_id && e.agent_id !== props.lead)
  } catch { if (active) directoryError.value = true }
  finally { fetching.value = false }
}
watch(manage, open => { if (open) void loadDirectory() })
function changeRoster(value: unknown) {
  if (value === 'fixed') extras.value = []
}
function setPolicy(policy: TeamPolicy) {
  savedPolicy.value = policy
  roster.value = policy.roster
  coordinator.value = policy.coordinator_agent_id === props.lead ? '' : policy.coordinator_agent_id || ''
  extras.value = (policy.supplements || []).map(expertKey)
  memberSkills.value = !!policy.allow_member_skills
}
const canSave = computed(() => !policyError.value && !fetching.value && !props.busy && !loading.value && !!name.value.trim() && !!props.lead && online.value &&
  (!choice.value || (!!preview.value && !invalid.value)) && (!item.value || (item.value.owned && !item.value.bound)) &&
  (!imGrants.value.length || (canBindIM.value && imGrantsValid.value)))

let active = true
onBeforeUnmount(() => { active = false })
onMounted(() => reload())
watch(choice, () => { if (!loading.value) void inspect() })
async function read(row: TeamHeader, purpose: 'manage' | 'apply') {
  const { data } = await readTeamTemplate(row, purpose)
  if (data.id !== row.id || data.revision !== row.revision || data.lead_agent_id !== props.lead) throw new Error()
  return {
    policy: data.policy ?? { roster: 'fixed' as const },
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
  preview.value = undefined
  imGrants.value = []
  error.value = ''
  const row = item.value
  setPolicy({ roster: row || localItem.value ? 'fixed' : 'flexible' })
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
    const detail = await read(row, 'manage')
    if (active && item.value === row) {
      setPolicy(detail.policy)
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
  if (!preview.value || protectedTemplate.value || invalid.value || props.busy || loading.value) return
  if (localItem.value) { emit('local', localItem.value.name, 'reuse'); return }
  const row = item.value
  if (!row) return
  loading.value = true
  try {
    const detail = await read(row, 'apply')
    if (!active || item.value !== row) return
    if (requiresPolicy(detail.policy)) {
      setPolicy(detail.policy)
      return
    }
    if (!props.busy && !teamError(detail.config, props.resources, props.policy)) emit('apply', detail.config)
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
  const policy: TeamPolicy = {
    roster: roster.value, coordinator_agent_id: coordinator.value || undefined,
    allow_member_skills: memberSkills.value,
    supplements: extras.value.map(id => {
      const expert = directory.value.find(e => expertKey(e) === id)!
      return { id: expert.id, revision: expert.revision }
    }),
  }
  const body = { policy, id: row?.id ?? '', revision: row?.revision ?? 0, name: name.value.trim(),
    lead_agent_id: props.lead, shared: shared.value, config: copyTeam(saveConfig.value), im_grants: normalizedGrants }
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
.policy-box { display: grid; gap: 8px; min-width: 0; padding: 12px; border: 1px solid var(--td-component-border); border-radius: var(--app-radius-lg); }
.policy-box label { display: grid; min-width: 0; gap: 4px; }
.policy-box [role="alert"] { color: var(--td-error-color); }
.management { max-height: 65dvh; overflow: auto; padding: 2px; }
.preview { border: 1px solid var(--td-component-border); border-radius: var(--app-radius-lg); padding: 12px; }
.row { display: flex; gap: 8px; flex-wrap: wrap; align-items: center; }
.grow { flex: 1 1 140px; min-width: 0; }
p { margin: 4px 0 0; color: var(--td-text-color-secondary); font-size: var(--app-text-sm); overflow-wrap: anywhere; }
p[role=alert] { color: var(--td-error-color); }
.save { margin-left: auto; }
.im-grants summary { cursor: pointer; font-size: var(--app-text-sm); }
.im-row { padding: 6px 0; }
.im-row > :deep(.t-input__wrap) { flex: 1 1 130px; min-width: 0; }
</style>
