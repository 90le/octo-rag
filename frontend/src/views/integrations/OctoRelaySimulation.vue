<template>
  <div class="simulation">
    <p>{{ tr('dryRun') }} {{ relay('exactSource') }}</p>
    <label>{{ tr('scope') }}
      <select v-model="scope" :disabled="pending">
        <option v-for="id in simulationSources" :key="id" :value="id">{{ sourceName(id) }}</option>
      </select>
    </label>
    <small v-if="outsideSource" role="status">{{ relay('outsideRule') }}</small>
    <label>{{ relay('source') }}
      <select v-model="role" :disabled="pending">
        <option v-for="value in ['member', 'admin', 'owner', 'unverified']" :key="value" :value="value">{{ relay(value) }}</option>
      </select>
    </label>
    <small v-if="role === 'unverified'" role="status">{{ relay('noIdentity') }}</small>
    <label>{{ relay('simulationMode') }}
      <select v-model="agentId" data-mode="agent" :disabled="pending || agentsFailed">
        <option value="">{{ relay('ruleOnly') }}</option>
        <option v-for="agent in agents" :key="agent.id" :value="agent.id">{{ agent.label }}</option>
      </select>
    </label>
    <div v-if="agentsFailed" class="retry-row" role="alert">
      <small>{{ relay('agentsUnavailable') }}</small>
      <t-button size="small" variant="text" :disabled="pending" @click="loadAgents">{{ t('common.retry') }}</t-button>
    </div>
    <small v-if="version" :data-version="version">{{ relay(agentId ? 'effectiveSimulation' : 'savedSimulation', { revision: version }) }}</small>
    <t-textarea v-model="question" :disabled="pending" :maxlength="2000" :placeholder="tr('question')" :aria-label="tr('question')" />
    <t-button class="simulation-action" :loading="pending" :disabled="!ready" @click="simulate">{{ tr('simulate') }}</t-button>
    <div v-if="result" ref="feedback" role="status" :data-result="result">
      <strong>{{ tr('notSent') }}</strong>
      <p>{{ resultHint }}</p>
      <p v-if="proposed && assignmentValid">{{ relay('assignmentValid') }}</p>
      <template v-if="proposed">
        <p>{{ relay('original') }} · {{ question.trim() }}</p>
        <p>{{ relay('proposed') }} · {{ proposed }}</p>
      </template>
    </div>
    <t-alert v-if="problem" theme="error" role="alert">
      {{ relay(problem) }}
      <t-button v-if="problem === 'failed' && target.pending && !editing" size="small" variant="text" :disabled="pending" @click="loadPendingRule">{{ t('common.retry') }}</t-button>
    </t-alert>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAuthStore } from '@/stores/auth'
import { listAllIMChannels } from '@/api/agent'
import type { OctoScope } from '@/api/octo'
import { readRelayRule, relayAvailability, simulateRelay, type RelayTarget, type RelayView } from '@/api/octoRelay'
import { checkVersion, proposedQuestion } from './relayVersion'

const props = defineProps<{ target: RelayTarget; sources: OctoScope[]; editing?: RelayView }>()
const emit = defineEmits<{ stale: [] }>()
const { t } = useI18n()
const auth = useAuthStore()
const tr = (key: string) => t('octoWorkspace.center.' + key)
const relay = (key: string, args: Record<string, number> = {}) => t('octoWorkspace.relay.' + key, args)
const agents = ref<{ id: string; label: string }[]>([])
const agentId = ref(''), agentsFailed = ref(false)
const editing = ref(props.editing)
const scope = ref(editing.value?.rule?.scope_ids[0] || props.target.scope_ids?.[0] || '')
const assignmentValid = ref(false)
const role = ref('member'), question = ref(''), result = ref(''), proposed = ref('')
const problem = ref(''), pending = ref(false), stale = ref(false)
const unavailableReason = ref('')
const fixPath = ref('')
const feedback = ref<HTMLElement>()
watch(result, value => {
  if (value) feedback.value?.scrollIntoView({ block: 'nearest' })
}, { flush: 'post' })
const liveRevision = props.target.active_revision || props.target.revision
const version = computed(() => agentId.value ? liveRevision : editing.value?.revision || props.target.revision)
const liveSources = computed(() => editing.value?.active_rule?.scope_ids || props.target.scope_ids || editing.value?.rule?.scope_ids || [])
const allowed = computed(() => agentId.value ? liveSources.value : editing.value?.rule?.scope_ids || props.target.scope_ids || [])
const simulationSources = computed(() => [...new Set([...allowed.value, ...props.sources.map(s => s.id), scope.value].filter(Boolean))])
const outsideSource = computed(() => !!scope.value && !allowed.value.includes(scope.value))
const ready = computed(() => !pending.value && !stale.value && role.value !== 'unverified' &&
  !!scope.value && !!question.value.trim() && (!agentId.value || agents.value.some(a => a.id === agentId.value)))
function sourceName(id: string) {
  const source = props.sources.find(item => item.id === id)
  return source ? [source.display_name, source.account_id, source.group_id, source.subarea_id].filter(Boolean).join(' · ') : id
}
const resultHint = computed(() => {
  const hit = (reason?: string) => [
    tr('match'), reason, (!props.target.enabled || props.target.pending) && tr('inactiveMatch'),
  ].filter(Boolean).join(' · ')
  switch (result.value) {
    case 'match:name': return hit(relay('name'))
    case 'match:alias': return hit(relay('aliases'))
    case 'match:positive_example': return hit(tr('exampleMatch'))
    case 'match:capability': return hit(relay('responsibility'))
    case 'model_choice': return relay('modelMatch')
    case 'compare': return relay('compare')
    case 'local_first': return relay('localFirstMatch')
    case 'no_delegation': return relay('noDelegation')
    case 'ambiguous': return relay('clarify')
    case 'explicit': return relay('modelMatch')
    case 'explicit_required': return relay('explicit')
    case 'model_unavailable': return relay('modelUnavailable')
    case 'unavailable': return fixPath.value || (unavailableReason.value ? t('agentEditor.experts.availability.' + unavailableReason.value) : relay('denied'))
    case 'invalid_choice': return tr('unknownResult')
    case 'mixed_question': return tr('splitQuestion')
    case 'unsafe_question': return relay('unsafeQuestion')
    case 'outside_rule': return relay('outsideRule')
    case 'scope_unavailable': return relay('sourceUnavailable')
    case 'local_only': return relay('local_only')
    case 'excluded': return tr('excludedMatch')
    case 'negative_example': return tr('negativeMatch')
    case 'no_match': return tr('miss') + ' · ' + relay('aliasHint')
    case 'match': return hit()
    default: return tr('unknownResult')
  }
})

let generation = 0
let mounted = true
onBeforeUnmount(() => { mounted = false; ++generation })
function invalidate() {
  ++generation
  stale.value = true
  pending.value = false
  result.value = proposed.value = ''
  problem.value = 'conflict'
  emit('stale')
}
watch([question, scope, role, agentId], () => {
  ++generation
  result.value = proposed.value = ''
  if (!stale.value) problem.value = ''
}, { flush: 'sync' })
async function loadAgents() {
  const tenant = auth.effectiveTenantId
  agentsFailed.value = false
  try {
    const { data } = await listAllIMChannels()
    if (!mounted || tenant !== auth.effectiveTenantId) return
    const unique = new Map<string, string>()
    for (const channel of data) {
      if (channel.platform !== 'octo' || !channel.enabled || !channel.agent_id || String(channel.tenant_id) !== String(tenant)) continue
      unique.set(channel.agent_id, [channel.agent_name, channel.name].filter(Boolean).join(' · '))
    }
    agents.value = [...unique].map(([id, label]) => ({ id, label }))
  } catch {
    if (mounted) agentsFailed.value = true
  }
}
async function loadPendingRule(): Promise<boolean> {
  if (!props.target.pending || editing.value) return true
  pending.value = true
  problem.value = ''
  try {
    const { data } = await readRelayRule(props.target.id)
    if (!mounted) return false
    checkVersion(data)
    if (data.id !== props.target.id || !data.pending || data.active_revision !== liveRevision || !data.rule) {
      invalidate()
      return false
    }
    editing.value = data
    scope.value = data.rule.scope_ids[0] || ''
    return true
  } catch (e) {
    if (!mounted) return false
    if ([403, 409].includes((e as { status?: number })?.status || 0)) {
      invalidate()
    } else {
      problem.value = 'failed'
    }
    return false
  } finally {
    if (mounted) pending.value = false
  }
}
onMounted(async () => {
  // The catalog is the running version. Only a rule-only preview reads a
  // pending edit. A preview with an entry always uses the running grant.
  const ok = await loadPendingRule()
  if (!ok || !mounted) return
  await loadAgents()
})
async function simulate() {
  if (!ready.value) return
  const run = ++generation
  result.value = proposed.value = problem.value = unavailableReason.value = fixPath.value = ''
  pending.value = true
  try {
    const { data } = await simulateRelay(props.target.id, {
      scope_id: scope.value, role: role.value, question: question.value.trim(),
      ...(agentId.value && { agent_id: agentId.value }),
    })
    if (!mounted || run !== generation) return
    if (data.dry_run !== true || data.sent !== false || typeof data.candidate !== 'boolean') throw new Error()
    if (data.revision !== version.value || data.reason === 'stale') return invalidate()
    const reason = data.reason ?? ''
    if (agentId.value) {
      if (!data.candidate && reason === 'unavailable') {
        if (data.fix_path) {
          fixPath.value = data.fix_path
        } else {
          // An old server may not expose diagnostics. Keep the original denial in that case.
          const { data: items } = await relayAvailability(agentId.value, scope.value, role.value).catch(() => ({ data: [] }))
          if (!mounted || run !== generation) return
          const item = Array.isArray(items) ? items.find(row => row.id === props.target.id) : undefined
          const availabilityReason = item?.reason === 'explicit' ? 'ready' : item?.reason
          if (availabilityReason && availabilityReason !== 'ready') unavailableReason.value = availabilityReason
        }
      }
      const normalizedReason = data.candidate && reason === 'explicit' ? 'model_choice' : reason
      if (data.candidate && normalizedReason === 'model_choice' && data.action && ['delegate', 'compare', 'local_first'].includes(data.action)) {
        result.value = data.action === 'delegate' ? normalizedReason : data.action
        assignmentValid.value = data.assignment_valid === true && data.action === 'delegate'
        proposed.value = proposedQuestion(data, true)
      } else {
        result.value = !data.candidate && !/^(match|model_choice|compare|local_first)/.test(reason) ? reason || 'unknown' : 'unknown'
      }
    } else if (data.candidate) {
      result.value = ['name', 'alias', 'capability', 'positive_example'].includes(reason) ? 'match:' + reason : 'match'
    } else result.value = /^(match|model_choice|compare|local_first)/.test(reason) ? 'unknown' : reason || 'unknown'
  } catch (e) {
    if (!mounted || run !== generation) return
    if ([403, 409].includes((e as { status?: number })?.status || 0)) return invalidate()
    problem.value = 'failed'
  } finally {
    if (mounted && run === generation) pending.value = false
  }
}
</script>

<style scoped>
.simulation, .simulation label { display: grid; min-width: 0; gap: 10px; overflow-wrap: anywhere; }
.simulation { max-height: min(62vh, calc(100dvh - 250px)); overflow: auto; padding: 2px; }
.simulation label { gap: 4px; }
.simulation-action { position: sticky; bottom: 0; z-index: 1; }
.retry-row { display: flex; align-items: center; justify-content: space-between; gap: 8px; }
@media (max-width: 480px) {
  .simulation { gap: 6px; scroll-padding-bottom: 40px; }
  .simulation label { gap: 2px; }
  .simulation select { padding: 4px; }
}
p { margin: 0; white-space: pre-wrap; }
small { color: var(--td-text-color-secondary); }
select { width: 100%; min-width: 0; padding: 6px; font: inherit; color: inherit; border: 1px solid var(--td-component-border); background: var(--td-bg-color-container); border-radius: var(--app-radius-sm); }
</style>
