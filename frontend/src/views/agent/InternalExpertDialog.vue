<template>
  <t-dialog :visible="visible" attach="body" placement="center" width="min(640px,94vw)" :header="tr(page)"
    :close-on-overlay-click="false" :close-on-esc-keydown="!busy" :close-btn="!busy" @close="close">
    <t-loading :loading="busy">
      <div class="expert-body">
        <t-alert v-if="failed" theme="error" role="alert">
          {{ tr('error') }}
          <t-button size="small" variant="text" :disabled="busy" @click="refresh">{{ tr('reload') }}</t-button>
        </t-alert>
        <template v-if="page === 'directory'">
          <template v-if="auth.hasRole('contributor')">
            <p>{{ roleText('description') }}</p>
            <div v-if="editableAgents.length" class="agent-picker">
              <t-select v-model="selectedAgent" :aria-label="t('agent.title')" :disabled="busy" filterable
                :options="editableAgents.map(agent => ({ value: agent.id, label: agent.name }))" />
              <t-button :disabled="busy || !selectedProfile" @click="openAgent">{{ roleText('title') }}</t-button>
            </div>
            <p v-else-if="!busy && !failed">{{ roleText('noAgent') }}</p>
            <div v-if="selectedProfile" class="role-summary" role="status">
              <span v-for="key in agentRoles" :key="key">
                {{ roleText(key) }} · {{ roleText(roleState(selectedProfile.config?.[key])) }}
              </span>
            </div>
          </template>
          <strong v-if="visibleRows.length">{{ roleText('legacy') }}</strong>
          <p v-if="!visibleRows.length && !busy && !failed && !editableAgents.length && !auth.hasRole('contributor')">{{ tr('empty') }}</p>
          <div v-for="row in visibleRows" :key="row.id" class="expert-entry">
            <div><strong>{{ row.name }}</strong><p>{{ row.responsibility }}</p>
              <small>{{ row.permissions.map(permission => tr(permission)).join(' · ') }}</small>
            </div>
            <t-tag size="small" :theme="row.status === 'published' ? 'success' : 'default'" variant="light">{{ tr(row.status) }}</t-tag>
            <t-button v-if="can(row, 'edit')" :disabled="busy" size="small" variant="text" @click="edit(row)">{{ t('common.edit') }}</t-button>
            <t-button v-if="can(row, 'publish') || can(row, 'edit')" :disabled="busy" size="small" variant="text" @click="review(row)">{{ tr('simulate') }}</t-button>
            <t-button v-if="can(row, 'publish') && ['published', 'stale'].includes(row.status)"
              :disabled="busy" size="small" variant="text" theme="danger" @click="pause(row)">{{ tr('pause') }}</t-button>
          </div>
        </template>
        <template v-else-if="page === 'configure'">
          <p>{{ roleText('legacy') }}</p>
          <t-alert v-if="current?.status === 'published'" theme="warning">{{ tr('unpublish') }}</t-alert>
          <div class="expert-fields">
            <label>{{ t('agent.title') }}
              <t-select v-model="form.agent_id" filterable :options="agentOptions" disabled />
            </label>
            <label>{{ tr('name') }}<t-input v-model="form.name" :maxlength="80" /></label>
            <label class="full">{{ t('knowledgeBase.title') }}
              <t-select v-model="form.knowledge_base_ids" multiple filterable :max="20" :options="kbOptions" />
            </label>
            <p v-if="!agentOptions.length || (form.agent_id && !kbOptions.length)" class="full">{{ tr('noResource') }}</p>
            <label class="full">{{ tr('role') }}<t-textarea v-model="form.responsibility" :placeholder="t('agentTeam.guidance.roleSample')" :maxlength="1000" :autosize="{ minRows: 2, maxRows: 4 }" /></label>
            <label>{{ tr('positive') }}<t-textarea v-model="positive" :placeholder="t('agentTeam.guidance.yesSample')" :autosize="{ minRows: 2, maxRows: 4 }" /></label>
            <label>{{ tr('negative') }}<t-textarea v-model="negative" :placeholder="t('agentTeam.guidance.noSample')" :autosize="{ minRows: 2, maxRows: 4 }" /></label>
          </div>
          <small>{{ tr('lines') }}</small>
          <t-checkbox v-model="form.allow_delegation">{{ tr('delegate') }}</t-checkbox>
          <details v-if="admin" @toggle="loadGrants">
            <summary>{{ tr('sharing') }}</summary>
            <p>{{ tr('grantHint') }}</p>
            <div v-for="(grant, index) in form.grants" :key="index" class="grant">
              <t-select v-model="grant.organization_id" filterable :options="orgs" :placeholder="tr('department')" />
              <t-select v-model="grant.user_id" clearable filterable :options="members" :placeholder="tr('memberOptional')" />
              <t-checkbox-group v-model="grant.permissions" :options="permissions" />
              <t-button size="small" variant="text" @click="form.grants.splice(index, 1)">{{ t('common.delete') }}</t-button>
            </div>
            <t-button variant="text" size="small" :disabled="form.grants.length >= 100" @click="addGrant">+ {{ tr('grant') }}</t-button>
            <div v-for="(grant, index) in form.im_grants" :key="'im' + index" class="grant">
              <t-input v-model="grant.account_id" placeholder="Octo account_id" />
              <t-input v-model="grant.user_id" placeholder="Octo UID" />
              <t-input v-model="grant.scope_id" :placeholder="tr('scope')" />
              <t-button size="small" variant="text" @click="form.im_grants?.splice(index, 1)">{{ t('common.delete') }}</t-button>
            </div>
            <t-button variant="text" size="small" :disabled="(form.im_grants?.length ?? 0) >= 100" @click="addIMGrant">+ {{ tr('grantIM') }}</t-button>
          </details>
        </template>
        <template v-else-if="current">
          <strong>{{ current.name }} · v{{ current.revision }}</strong>
          <p>{{ current.responsibility }}</p>
          <template v-if="page === 'simulate'">
            <p>{{ tr('local') }}</p>
            <t-alert v-if="!examplesReady" theme="warning">{{ tr('lines') }}</t-alert>
            <div class="line">
              <t-input v-model="question" :maxlength="300" :disabled="busy" />
              <t-button variant="outline" :disabled="busy || !question.trim() || failed || !examplesReady" @click="simulate">{{ tr('simulate') }}</t-button>
            </div>
            <div class="line">
              <t-button v-for="example in [...current.positive_examples, ...current.negative_examples]" :key="example"
                :disabled="busy" variant="text" size="small" @click="question = example">{{ example }}</t-button>
            </div>
            <t-alert v-if="simulation" :theme="simulation.matched ? 'success' : 'warning'">{{ tr(simulation.matched ? 'matched' : 'missed') }}</t-alert>
          </template>
          <p v-if="dependencies">{{ t('agentEditor.department.dependencies', { teams: dependencies.teams, channels: dependencies.channels }) }}</p>
          <t-alert v-if="page === 'pause'" theme="warning">{{ tr('stopHint') }}</t-alert>
        </template>
      </div>
    </t-loading>
    <template #footer>
      <div class="expert-actions">
        <small v-if="page === 'configure' && !busy && !failed" role="status">{{ problem || tr('reuse') }}</small>
        <t-button v-if="page !== 'directory'" variant="outline" :disabled="busy" @click="refresh">{{ tr('directory') }}</t-button>
        <t-button v-if="page === 'configure'" :disabled="busy || failed || !!problem" @click="save">{{ tr('save') }}</t-button>
        <t-button v-if="page === 'simulate' && current && can(current, 'publish')" :disabled="busy || failed || !simulation?.simulation_token"
          @click="transition(true)">{{ tr('publish') }}</t-button>
        <t-button v-if="page === 'pause'" theme="danger" :disabled="busy || failed || !dependencies" @click="transition(false)">{{ tr('pause') }}</t-button>
      </div>
    </template>
  </t-dialog>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRouter } from 'vue-router'
import { agentRoles, canOpenRoleEditor, roleState } from './agentRoles'
import { useAuthStore } from '@/stores/auth'
import { listAgents, type CustomAgent } from '@/api/agent'
import { listKnowledgeBases } from '@/api/knowledge-base'
import { listMyOrganizations } from '@/api/organization'
import { fetchAllTenantMembers } from '@/api/tenant/members'
import {
  internalExpertDependencies, listInternalExperts, pauseInternalExpert,
  publishInternalExpert, simulateInternalExpert, updateInternalExpert,
  type ExpertDependencies, type ExpertPermission, type ExpertSimulation, type InternalExpert, type InternalExpertDraft,
} from '@/api/internalExpert'

const props = defineProps<{ agentId?: string; kbId?: string }>()
const emit = defineEmits<{ close: [] }>()
const auth = useAuthStore()
const router = useRouter()
const { t } = useI18n()
const roleText = (key: string) => t('agentEditor.roles.' + key)
const tr = (key: string) => t('agentEditor.department.' + key)
const page = ref<'directory' | 'configure' | 'simulate' | 'pause'>('directory')
const admin = computed(() => auth.hasRole('admin'))
const can = (row: InternalExpert, permission: ExpertPermission) => row.permissions.includes(permission)
const busy = ref(false), failed = ref(false)
const current = ref<InternalExpert>()
const examplesReady = computed(() => !!current.value?.positive_examples.length && !!current.value?.negative_examples.length)
const rows = ref<InternalExpert[]>([])
const dependencies = ref<ExpertDependencies>()
const simulation = ref<ExpertSimulation>()
const agents = ref<CustomAgent[]>([])
const selectedAgent = ref('')
const editableAgents = computed(() => auth.hasRole('contributor')
  ? agents.value.filter(agent => canOpenRoleEditor(agent, auth.effectiveTenantId, auth.user?.id, admin.value, props.kbId))
  : [])
const selectedProfile = computed(() => editableAgents.value.find(agent => agent.id === selectedAgent.value))
const visibleRows = computed(() => rows.value.filter(row => !props.kbId || row.knowledge_base_ids?.includes(props.kbId)))

async function openAgent() {
  const agent = selectedProfile.value
  if (busy.value || !active || !agent) return
  await run(async () => {
    const failure = await router.push({ name: 'agentList', query: { edit: agent.id, section: 'collaboration' } })
    if (failure) throw new Error()
    if (active) exit()
  })
}
type Option = { value: string; label: string }
const kbs = ref<Option[]>([]), orgs = ref<Option[]>([]), members = ref<Option[]>([])
const positive = ref(''), negative = ref(''), question = ref('')
const permissions = computed(() => ['discover', 'invoke', 'edit', 'publish'].map(value => ({ label: tr(value), value })))
function blank(): InternalExpertDraft {
  return { agent_id: '', name: '', responsibility: '', positive_examples: [], negative_examples: [],
    knowledge_base_ids: [], grants: [], im_grants: [], allow_delegation: false }
}
const form = ref(blank())
let active = true
const visible = ref(false)
let trigger: HTMLElement | null = null
function exit() {
  visible.value = active = false
  emit('close')
}
async function close() {
  if (busy.value || !visible.value) return
  exit()
  await nextTick()
  if (trigger?.isConnected && document.activeElement === document.body) trigger.focus({ preventScroll: true })
}
watch(() => [auth.effectiveTenantId, auth.user?.id, auth.currentTenantRole], exit, { flush: 'sync' })
onBeforeUnmount(() => { active = false })
watch(question, () => { simulation.value = undefined }, { flush: 'sync' })

async function run(fn: () => Promise<void>) {
  if (busy.value || !active) return
  busy.value = true
  failed.value = false
  try { await fn() } catch { if (active) failed.value = true } finally { busy.value = false }
}
async function load() {
  page.value = 'directory'
  current.value = simulation.value = dependencies.value = undefined
  rows.value = []
  agents.value = []
  // A missing legacy directory must not prevent use of the agent editor.
  const [legacy, profiles] = await Promise.allSettled([
    listInternalExperts(), auth.hasRole('contributor') ? listAgents() : Promise.resolve({ data: [] }),
  ])
  if (!active) return
  if (profiles.status === 'fulfilled' && Array.isArray(profiles.value.data)) {
    agents.value = profiles.value.data.filter(agent => !agent.is_builtin && agent.tenant_id === auth.effectiveTenantId)
    if (!selectedProfile.value) selectedAgent.value = props.agentId || editableAgents.value[0]?.id || ''
  } else failed.value = true
  if (legacy.status === 'fulfilled' && legacy.value.success && Array.isArray(legacy.value.data)) {
    rows.value = legacy.value.data
  } else failed.value = true
}
function refresh() { void run(load) }
onMounted(() => {
  trigger = document.activeElement instanceof HTMLElement ? document.activeElement : null
  // TDesign installs its Escape listener when visibility changes after mount.
  visible.value = true
  refresh()
})

function allows(agent: CustomAgent, id: string) {
  return agent.config.kb_selection_mode === 'all' ||
    (agent.config.kb_selection_mode === 'selected' && !!agent.config.knowledge_bases?.includes(id))
}
const agentOptions = computed(() => agents.value.filter(agent => current.value?.agent_id === agent.id)
  .map(agent => ({ label: agent.name, value: agent.id })))
const kbOptions = computed(() => {
  const agent = agents.value.find(a => a.id === form.value.agent_id)
  return agent ? kbs.value.filter(kb => allows(agent, kb.value)) : []
})
// Existing records retain their own approvals, sharing and revocation controls.
// New role settings are edited only in the linked agent profile.
function edit(row: InternalExpert) {
  if (!can(row, 'edit')) return
  void run(async () => {
    const [a, k] = await Promise.all([listAgents(), listKnowledgeBases()])
    if (!active) return
    agents.value = a.data.filter(agent => !agent.is_builtin && agent.tenant_id === auth.effectiveTenantId)
    const catalog: { id: string; name: string; tenant_id: number }[] = k.data
    kbs.value = catalog.filter(kb => Number(kb.tenant_id) === auth.effectiveTenantId).map(kb => ({ value: kb.id, label: kb.name }))
    current.value = row
    positive.value = row.positive_examples.join('\n')
    negative.value = row.negative_examples.join('\n')
    const { agent_id, name, responsibility, knowledge_base_ids, allow_delegation, grants, im_grants } = row
    form.value = { ...blank(), agent_id, name, responsibility, knowledge_base_ids: [...knowledge_base_ids], allow_delegation,
      grants: JSON.parse(JSON.stringify(grants || [])), im_grants: JSON.parse(JSON.stringify(im_grants || [])) }
    page.value = 'configure'
  })
}
function loadGrants(event: Event) {
  if (!admin.value || !(event.target as HTMLDetailsElement).open || orgs.value.length) return
  void run(async () => {
    const [groups, users] = await Promise.all([listMyOrganizations(), fetchAllTenantMembers(Number(auth.effectiveTenantId))])
    if (!active || !groups.success) throw new Error()
    orgs.value = (groups.data?.organizations ?? []).map(org => ({ value: org.id, label: org.name }))
    members.value = users.filter(user => user.status === 'active').map(user => ({ value: user.user_id, label: user.username || user.email }))
  })
}
function addGrant() { form.value.grants.push({ organization_id: '', user_id: '', permissions: [] }) }
function addIMGrant() { form.value.im_grants?.push({ account_id: '', scope_id: '', user_id: '' }) }
// The service accepts single-line text only, including for a pasted multi-line description.
const singleLine = (value: string) => value.replace(/\p{Cc}+/gu, ' ').trim()
const lines = (value: string) => value.split('\n').map(singleLine).filter(Boolean)
const problem = computed(() => {
  const draft = form.value
  const check = (field: string) => t('agentTeam.guidance.required', { field })
  if (!agentOptions.value.some(a => a.value === draft.agent_id)) return check(t('agent.title'))
  if (!singleLine(draft.name)) return check(tr('name'))
  if (!draft.knowledge_base_ids.length || draft.knowledge_base_ids.some(id => !kbOptions.value.some(k => k.value === id))) {
    return check(t('knowledgeBase.title'))
  }
  if (!singleLine(draft.responsibility)) return check(tr('role'))
  const pos = lines(positive.value), neg = lines(negative.value), examples = [...pos, ...neg]
  if (pos.length > 20 || neg.length > 20 || examples.some(q => [...q].length > 300)
    || new Set(examples.map(q => q.toLowerCase())).size !== examples.length) return t('agentTeam.guidance.examples')
  const orgs = new Set(draft.grants.map(g => JSON.stringify([g.organization_id, g.user_id || ''])))
  if (orgs.size !== draft.grants.length || draft.grants.some(g => !g.organization_id || !g.permissions.length
    || (!g.user_id && g.permissions.some(p => p !== 'discover' && p !== 'invoke')))) return t('agentTeam.guidance.grantCheck')
  const im = draft.im_grants || []
  const validID = (s: string) => s && s === s.trim() && !/[\r\n\t]/.test(s) && new TextEncoder().encode(s).length <= 128
  if (new Set(im.map(g => JSON.stringify([g.account_id, g.user_id, g.scope_id || '']))).size !== im.length
    || im.some(g => !validID(g.account_id) || !validID(g.user_id) || g.user_id.endsWith('_bot')
      || (g.scope_id && !validID(g.scope_id)))) return t('agentTeam.guidance.imCheck')
})
function save() {
  if (problem.value || failed.value) return
  void run(async () => {
    const draft = { ...form.value, name: singleLine(form.value.name), responsibility: singleLine(form.value.responsibility),
      positive_examples: lines(positive.value), negative_examples: lines(negative.value) }
    const row = current.value
    if (!row || !can(row, 'edit') || row.agent_id !== draft.agent_id) return
    const result = await updateInternalExpert(row.id, row.revision, draft)
    if (!active) return
    if (!result.success || result.data.status !== 'draft' || result.data.agent_id !== draft.agent_id) throw new Error()
    if (draft.positive_examples.length && draft.negative_examples.length) review(result.data)
    else await load()
  })
}
function review(row: InternalExpert) {
  current.value = row
  question.value = row.positive_examples[0] || ''
  simulation.value = dependencies.value = undefined
  page.value = 'simulate'
}
function simulate() {
  const row = current.value
  if (!row) return
  simulation.value = dependencies.value = undefined
  void run(async () => {
    const result = await simulateInternalExpert(row.id, row.revision, question.value.trim())
    if (!active) return
    if (!result.success || result.data.revision !== row.revision || result.data.sent !== false) throw new Error()
    simulation.value = result.data
    dependencies.value = result.data
  })
}
function pause(row: InternalExpert) {
  current.value = row
  page.value = 'pause'
  dependencies.value = simulation.value = undefined
  void run(async () => {
    const result = await internalExpertDependencies(row.id)
    if (!result.success || result.data.revision !== row.revision) throw new Error()
    if (active) dependencies.value = result.data
  })
}
function transition(publish: boolean) {
  const row = current.value
  const proof = simulation.value
  if (!row || !can(row, 'publish') || failed.value || dependencies.value?.revision !== row.revision) return
  void run(async () => {
    if (publish && (!proof?.matched || !proof.simulation_token)) return
    const result = publish ? await publishInternalExpert(row.id, row.revision, proof!.simulation_token)
      : await pauseInternalExpert(row.id, row.revision)
    if (!active) return
    if (!result.success || result.data.revision !== row.revision + 1) throw new Error()
    await load()
  })
}
</script>

<style scoped>
.expert-body { display: grid; gap: 14px; max-height: 65vh; overflow-y: auto; padding: 2px; }
.expert-body p, small { margin: 0; color: var(--td-text-color-secondary); font-size: var(--app-text-sm); }
.expert-entry, .line, .grant, .expert-actions { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
.agent-picker { display: flex; gap: 10px; flex-wrap: wrap; align-items: center; }
.agent-picker :deep(.t-select__wrap) { flex: 1 1 180px; min-width: 0; }
.role-summary { display: flex; gap: 6px 16px; flex-wrap: wrap; font-size: var(--app-text-sm); }
.expert-entry { border-bottom: 1px solid var(--td-component-stroke); padding: 12px 0; }
.expert-entry > div { flex: 1; min-width: 160px; overflow-wrap: anywhere; }
.expert-fields { display: grid; grid-template-columns: 1fr 1fr; gap: 12px; }
.expert-fields label { display: grid; gap: 5px; min-width: 0; }
.full { grid-column: 1/-1; }
summary { cursor: pointer; margin-bottom: 10px; }
.grant { padding: 8px 0; }
.grant > :deep(.t-select__wrap), .grant > :deep(.t-input__wrap), .line > :deep(.t-input__wrap) { flex: 1; min-width: 135px; }
.expert-actions { justify-content: flex-end; }
.expert-actions small { flex: 1 1 200px; text-align: start; }
@media (max-width: 620px) { .expert-fields { grid-template-columns: 1fr; } }
</style>
