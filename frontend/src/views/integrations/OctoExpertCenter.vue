<template>
  <section class="experts">
    <div class="heading">
      <div><h2>{{ tr('title') }}</h2><p>{{ tr('description') }}</p><small>{{ relay('inheritHint') }}</small></div>
      <t-button :disabled="loading || failed" @click="open('edit')">＋ {{ tr('add') }}</t-button>
    </div>
    <t-input v-model="query" clearable :maxlength="80" :placeholder="tr('search')" :aria-label="tr('search')" />
    <t-alert v-if="failed" theme="error" role="alert">
      {{ relay('failed') }} <t-button variant="text" size="small" @click="load">{{ relay('reload') }}</t-button>
    </t-alert>
    <t-loading :loading="loading">
      <div class="table-wrap">
        <table v-if="filtered.length" :aria-label="tr('title')">
          <thead><tr>
            <th>{{ tr('title') }}</th><th>{{ relay('responsibility') }}</th><th>{{ tr('scope') }}</th>
            <th>{{ tr('status') }}</th><th>{{ tr('actions') }}</th>
          </tr></thead>
          <tbody><tr v-for="item in filtered" :key="item.id">
            <td>
              <strong>{{ item.name || item.bot_uid }}</strong>
              <small>{{ item.account_id }} → {{ item.group_id }} → {{ item.bot_uid }}</small>
            </td>
            <td>{{ item.responsibility || '—' }}</td>
            <td><small v-for="id in item.scope_ids?.slice(0, 3)" :key="id">{{ sourceName(id) }}</small>{{ tr('counts', { scopes: item.scope_ids?.length ?? 0, agents: item.agent_count ?? 0 }) }}</td>
            <td><t-tag :theme="item.enabled ? 'success' : 'default'" variant="light">{{ relay(item.enabled ? 'enabled' : 'disabled') }}</t-tag></td>
            <td>
              <t-button variant="text" size="small" @click="open('edit', item)">{{ tr('edit') }}</t-button>
              <t-button variant="text" size="small" :disabled="!item.scope_ids?.length" @click="open('simulate', item)">{{ tr('simulate') }}</t-button>
              <t-button variant="text" size="small" @click="open('records', item)">{{ tr('records') }}</t-button>
            </td>
          </tr></tbody>
        </table>
        <p v-else-if="!loading && !failed">{{ tr('empty') }}</p>
      </div>
    </t-loading>
    <OctoRelayDialog v-if="mode === 'edit'" :sources="sources" :target-id="selected?.id" @close="close" />
    <t-dialog v-else-if="mode && selected" :visible="true" attach="body" width="min(500px, 94vw)"
      :header="tr(mode) + ' · ' + (selected.name || selected.bot_uid)" @close="close">
      <template #footer><t-button variant="outline" @click="close">{{ relay('cancel') }}</t-button></template>
      <div v-if="mode === 'simulate'" class="simulation">
        <p>{{ tr('dryRun') }} {{ relay('exactSource') }} {{ relay('aliasHint') }}</p>
        <label>{{ tr('scope') }}
          <select v-model="scope" :disabled="pending">
            <option v-for="id in simulationSources" :key="id" :value="id">{{ sourceName(id) }}</option>
          </select>
        </label>
        <small v-if="outsideSource" role="status">{{ relay('outsideRule') }}</small>
        <label>{{ relay('source') }}
          <select v-model="role" :disabled="pending">
            <option v-for="value in ['member', 'admin', 'owner']" :key="value" :value="value">{{ relay(value) }}</option>
          </select>
        </label>
        <t-textarea v-model="question" :disabled="pending" :maxlength="2000" :placeholder="tr('question')" />
        <t-button :loading="pending" :disabled="outsideSource || !scope || !question.trim()" @click="simulate">{{ tr('simulate') }}</t-button>
        <span v-if="result" role="status">{{ resultHint }}</span>
        <div v-if="result && comparison" class="comparison">
          <strong>{{ tr('simulatedPath') }} · {{ pathLabel(comparison.action) }}</strong>
          <p>{{ relay('strategy') }} · {{ pathLabel(comparison.strategy) }}</p>
          <p v-if="reasonLabel(comparison.reason)">{{ reasonLabel(comparison.reason) }}</p>
          <p v-for="(item, index) in comparison.candidates" :key="index">
            {{ tr(item.selected ? 'chosen' : 'notChosen') }} · {{ item.name }} v{{ item.revision }}
            <span v-if="reasonLabel(item.reason)"> · {{ reasonLabel(item.reason) }}</span>
          </p>
          <small>{{ tr('simulationLimit') }}</small>
        </div>
      </div>
      <template v-else-if="operations">
        <dl>
          <template v-for="metric in metrics" :key="metric"><dt>{{ tr(metric) }}</dt><dd>{{ operations[metric] }}</dd></template>
          <dt>{{ tr('rate') }}</dt><dd>{{ operations.answer_rate == null ? '—' : (100 * operations.answer_rate).toFixed(1) + '%' }}</dd>
          <dt>{{ tr('last') }}</dt><dd>{{ operations.last_delivered_at ? new Date(operations.last_delivered_at).toLocaleString() : '—' }}</dd>
        </dl>
      </template>
      <t-loading v-else-if="pending" />
      <t-alert v-if="problem" theme="error" role="alert">{{ problem }}</t-alert>
    </t-dialog>
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { listScopes, type OctoScope } from '@/api/octo'
import { relayTargets, relayOperations, simulateRelay, type RelayComparison, type RelayTarget, type RelayOperations } from '@/api/octoRelay'
import OctoRelayDialog from './OctoRelayDialog.vue'

const { t } = useI18n()
const tr = (key: string, args: Record<string, number> = {}) => t('octoWorkspace.center.' + key, args)
const relay = (key: string) => t('octoWorkspace.relay.' + key)
const metrics = ['active', 'pending', 'submitted', 'delivered', 'unknown', 'expired', 'insufficient'] as const
type Mode = 'edit' | 'simulate' | 'records'
const mode = ref<Mode>()
const targets = ref<RelayTarget[]>([]), sources = ref<OctoScope[]>([])
const selected = ref<RelayTarget>(), operations = ref<RelayOperations>()
const query = ref(''), loading = ref(false), failed = ref(false)
const question = ref(''), scope = ref(''), role = ref('member')
const result = ref(''), problem = ref(''), pending = ref(false)
const comparison = ref<RelayComparison>()
function pathLabel(key: string) {
  switch (key) {
    case 'joint':
    case 'auto':
    case 'local_first':
    case 'product_first': return relay(key)
    case 'local':
    case 'local_only': return relay('local_only')
    case 'explicit': return tr('byName')
    case 'inherit': return tr('inheritPolicy')
    case 'product': return relay('title')
    case 'clarify': return tr('clarify')
    default: return tr('unknown')
  }
}
function reasonLabel(key: string) {
  switch (key) {
    case 'alias': return relay('aliases')
    case 'name': return relay('name')
    case 'mention': return tr('byName')
    case 'capability': return relay('responsibility')
    case 'example':
    case 'positive_example': return tr('exampleMatch')
    case 'explicit_required': return tr('byName')
    case 'ambiguous': return tr('clarify')
    case 'no_match': return tr('miss')
    case 'unavailable': return tr('unavailable')
    case 'local_only': return relay('local_only')
    case 'unsafe_question': return relay('unsafeQuestion')
    default: return ''
  }
}
const simulationSources = computed(() => [...new Set([...(selected.value?.scope_ids || []), ...sources.value.map(s => s.id)])])
const outsideSource = computed(() => !!scope.value && !selected.value?.scope_ids?.includes(scope.value))
const resultHint = computed(() => {
  const hit = (reason?: string) => [
    tr('match'), reason, !selected.value?.enabled && tr('inactiveMatch'),
  ].filter(Boolean).join(' · ')
  switch (result.value) {
    case 'match:name': return hit(relay('name'))
    case 'match:alias': return hit(relay('aliases'))
    case 'match:positive_example': return hit(tr('exampleMatch'))
    case 'match:capability': return hit(relay('responsibility'))
    case 'mixed_question': return tr('splitQuestion')
    case 'unsafe_question': return relay('unsafeQuestion')
    case 'outside_rule': return relay('outsideRule')
    case 'scope_unavailable': return relay('sourceUnavailable')
    case 'local_only': return relay('local_only')
    case 'excluded': return tr('excludedMatch')
    case 'negative_example': return tr('negativeMatch')
    case 'no_match': return tr('miss') + ' · ' + relay('aliasHint')
    case 'match': return hit()
    default: return tr('miss')
  }
})
const filtered = computed(() => {
  const q = query.value.trim().toLowerCase()
  return targets.value.filter(item => [item.name, item.bot_uid, item.responsibility, item.account_id, item.group_id]
    .some(value => value?.toLowerCase().includes(q)))
})
function sourceName(id: string) {
  const s = sources.value.find(entry => entry.id === id)
  return s ? [s.display_name, s.account_id, s.group_id, s.subarea_id].filter(Boolean).join(' · ') : id
}
let generation = 0
onBeforeUnmount(() => { ++generation })
onMounted(load)
async function load() {
  const version = ++generation
  failed.value = false
  loading.value = true
  targets.value = []
  sources.value = []
  try {
    async function pages<T>(fetch: (offset: number) => Promise<{ data: T[] }>) {
      const items: T[] = []
      while (version === generation) {
        const { data } = await fetch(items.length)
        items.push(...data)
        if (data.length < 100) break
      }
      return items
    }
    const [catalog, areas] = await Promise.all([pages(relayTargets), pages(listScopes)])
    if (version !== generation) return
    targets.value = catalog
    sources.value = areas
  } catch {
    if (version === generation) failed.value = true
  } finally {
    if (version === generation) loading.value = false
  }
}
function close() {
  const refresh = mode.value === 'edit' || !!problem.value
  ++generation
  mode.value = undefined
  selected.value = operations.value = undefined
  pending.value = false
  question.value = scope.value = result.value = problem.value = ''
  role.value = 'member'
  if (refresh) void load()
}
watch([question, scope, role], () => { result.value = ''; comparison.value = undefined }, { flush: 'sync' })
function open(view: Mode, item?: RelayTarget) {
  mode.value = view
  selected.value = item
  scope.value = item?.scope_ids?.[0] || ''
  if (view === 'records' && item) {
    void read(item, async () => (await relayOperations(item.id)).data, data => { operations.value = data })
  }
}
function simulate() {
  const item = selected.value
  if (!item || outsideSource.value || pending.value || !scope.value || !question.value.trim()) return
  result.value = ''
  comparison.value = undefined
  void read(item, async () => (await simulateRelay(item.id, {
    scope_id: scope.value, role: role.value, question: question.value.trim(),
  })).data, data => {
    if (data.dry_run !== true || data.sent !== false || typeof data.candidate !== 'boolean') throw new Error()
    comparison.value = data.comparison?.authorization === 'unknown' && data.comparison.health === 'unknown'
      ? data.comparison : undefined
    const reason = data.reason ?? ''
    if (data.candidate) {
      result.value = ['name', 'alias', 'capability', 'positive_example'].includes(reason) ? 'match:' + reason : 'match'
    } else {
      result.value = reason.startsWith('match') ? 'miss' : reason || 'miss'
    }
  })
}
async function read<T extends { revision: number }>(item: RelayTarget, fetch: () => Promise<T>, show: (data: T) => void) {
  const version = ++generation
  pending.value = true
  problem.value = ''
  try {
    const data = await fetch()
    if (version !== generation) return
    if (data.revision !== item.revision) problem.value = relay('conflict')
    else show(data)
  } catch {
    if (version === generation) problem.value = relay('failed')
  } finally {
    if (version === generation) pending.value = false
  }
}
</script>

<style scoped>
.heading { display: flex; gap: 12px; align-items: center; justify-content: space-between; flex-wrap: wrap; margin-bottom: 18px; }
h2, p { margin: 0; }
p, small { display: block; margin-top: 5px; color: var(--td-text-color-secondary); }
.experts :deep(.t-input__wrap) { max-width: 540px; }
.table-wrap { margin-top: 14px; overflow: auto; border: 1px solid var(--td-component-border); border-radius: var(--app-radius-md); }
.table-wrap p { padding: 14px; }
table { width: 100%; border-collapse: collapse; min-width: 690px; }
th, td { padding: 10px 12px; text-align: left; border-bottom: 1px solid var(--td-component-border); overflow-wrap: anywhere; }
th { font-weight: 500; background: var(--td-bg-color-secondarycontainer); }
td:first-child { width: 24%; }
td:nth-child(2) { width: 30%; white-space: pre-wrap; }
td:last-child, th:last-child { text-align: right; }
tr:last-child td { border-bottom: 0; }
.simulation, .simulation label { display: grid; gap: 12px; }
.simulation label { gap: 4px; }
.comparison { background: var(--td-bg-color-secondarycontainer); padding: 12px; border-radius: var(--td-radius-default); overflow-wrap: anywhere; max-height: 26vh; overflow: auto; }
.comparison p { margin: 4px 0; }
.comparison small { color: var(--td-text-color-secondary); }
select { width: 100%; padding: 6px; font: inherit; color: inherit; border: 1px solid var(--td-component-border); background: var(--td-bg-color-container); border-radius: var(--app-radius-sm); }
dl { display: grid; grid-template-columns: auto 1fr; gap: 8px; }
dd { text-align: right; }
</style>
