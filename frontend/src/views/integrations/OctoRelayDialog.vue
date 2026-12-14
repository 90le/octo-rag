<template>
  <t-dialog :visible="true" attach="body" placement="center" :header="tr('title')" width="min(674px, 94vw)"
    :close-on-overlay-click="false" :close-on-esc-keydown="!busy" :close-btn="!busy" @close="close">
    <div class="relay">
      <t-alert v-if="error" theme="error" role="alert">
        {{ error }}
        <t-button v-if="stale" variant="text" size="small" :disabled="busy" @click="reload">{{ tr('reload') }}</t-button>
      </t-alert>
      <small v-if="!targets.length">{{ tr('disabled') }}</small>
      <div v-else class="row">
        <label>{{ tr('destination') }}
          <select v-model="selected" :disabled="busy || stale" @change="choose">
            <option value="">{{ tr('new') }}</option>
            <option v-for="item in targets" :key="item.id" :value="item.id">
              {{ item.name ? item.name + ' · ' : '' }}{{ item.bot_uid }} / {{ item.account_id }} / {{ item.group_id }}
            </option>
          </select>
        </label>
        <small>{{ tr(current?.enabled ? 'enabled' : 'disabled') }}</small>
      </div>
      <fieldset :disabled="busy || stale">
        <legend>{{ tr('source') }}</legend>
        <p>{{ source }}</p>
        <div class="roles">
          <label v-for="role in roles" :key="role"><input type="checkbox" v-model="rule.roles" :value="role"> {{ tr(role) }}</label>
        </div>
        <label v-if="otherSources" class="notice">
          <input type="checkbox" v-model="reviewed"> {{ tr(adding ? 'attach' : 'shared', { count: otherSources }) }}
        </label>
        <p v-if="!sourceReady" class="notice">{{ tr('sourceUnavailable') }}</p>
      </fieldset>
      <fieldset :disabled="busy || stale || !!current">
        <legend>{{ tr('recipient') }}</legend>
        <label>{{ tr('account') }}
          <select v-model="destination.account_id" @change="loadGroups">
            <option value="" disabled>{{ tr('select') }}</option>
            <option v-for="bot in connections" :key="bot.account_id" :value="bot.account_id">{{ bot.name }} · {{ bot.account_id }}</option>
            <option v-if="current && !connections.some(b => b.account_id === current?.account_id)" :value="current.account_id">{{ current.account_id }}</option>
          </select>
        </label>
        <div class="row">
          <label>{{ tr('group') }}
            <select v-model="destination.group_id" :disabled="!destination.account_id" @change="loadBots">
              <option value="" disabled>{{ tr('select') }}</option>
              <option v-if="current" :value="current.group_id">{{ current.group_id }}</option>
              <option v-else v-for="g in groups" :key="g.group_id" :value="g.group_id">{{ g.name }} · {{ g.group_id }}</option>
            </select>
          </label>
          <label>{{ tr('bot') }}
            <select v-model="destination.bot_uid" :disabled="!destination.group_id" @change="match">
              <option value="" disabled>{{ tr('select') }}</option>
              <option v-if="current" :value="current.bot_uid">{{ current.bot_uid }}</option>
              <option v-else v-for="b in bots" :key="b.bot_uid" :value="b.bot_uid">{{ b.name }} · {{ b.bot_uid }}</option>
            </select>
          </label>
        </div>
        <p v-if="rule.strategy !== 'local_only'" class="notice">{{ tr('visibility') }}</p>
      </fieldset>
      <fieldset :disabled="busy || stale">
        <legend>{{ tr('topic') }}</legend>
        <div class="row">
          <label>{{ tr('name') }}<input v-model="rule.name" maxlength="80"></label>
          <label>{{ tr('strategy') }}
            <select v-model="rule.strategy">
              <option v-for="s in strategies" :key="s" :value="s">{{ tr(s) }}</option>
            </select>
          </label>
        </div>
        <label>{{ tr('responsibility') }}<input v-model="rule.responsibility" maxlength="1000"></label>
        <label>{{ tr('exclusions') }}<textarea v-model="lists.exclusions" rows="1" :placeholder="tr('lines')" /></label>
        <p v-if="!validLists" role="alert">{{ tr('invalidList') }}</p>
        <details>
          <summary>{{ tr('examples') }}</summary>
          <label v-for="key in exampleKeys" :key="key">{{ tr(key) }}<textarea v-model="lists[key]" rows="2" :placeholder="tr('lines')" /></label>
        </details>
      </fieldset>
    </div>
    <template #footer>
      <div class="footer">
        <small role="status">{{ notice || tr(current?.enabled ? 'willPause' : 'hint') }}</small>
        <t-button variant="outline" :disabled="busy" @click="close">{{ tr('cancel') }}</t-button>
        <t-button variant="outline" :disabled="busy || stale || dirty || !current?.rule || adding || !sourceReady" @click="preflight">{{ tr('check') }}</t-button>
        <t-button :disabled="busy || stale || !canSave" @click="save">{{ tr('save') }}</t-button>
      </div>
    </template>
  </t-dialog>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { availableScopes, directoryBots, type AvailableOctoScope, type OctoBotEntry, type OctoScope } from '@/api/octo'
import {
  preflightRelay, readRelayRule, registerRelay, relayBots, relayTargets, saveRelayRule,
  type RelayBot, type RelayDestination, type RelayRule, type RelayTarget, type RelayView,
} from '@/api/octoRelay'

const props = defineProps<{ scope: OctoScope; source: string }>()
const emit = defineEmits<{ close: [] }>()
const { t } = useI18n()
const tr = (key: string, params: Record<string, number> = {}) => t('octoWorkspace.relay.' + key, params)
const roles = ['owner', 'admin', 'member'] as const
const strategies = ['auto', 'local_first', 'product_first', 'joint', 'local_only'] as const
const exampleKeys = ['aliases', 'positive_examples', 'negative_examples'] as const
const emptyRule = (): RelayRule => ({
  name: '', responsibility: '', aliases: [], exclusions: [], positive_examples: [], negative_examples: [],
  scope_ids: [props.scope.id], roles: ['owner', 'admin'], strategy: 'auto',
})
const rule = ref(emptyRule())
const lists = ref({ aliases: '', exclusions: '', positive_examples: '', negative_examples: '' })
const destination = ref<RelayDestination>({ account_id: '', group_id: '', bot_uid: '' })
const targets = ref<RelayTarget[]>([]), current = ref<RelayView | null>(null), selected = ref('')
const connections = ref<OctoBotEntry[]>([]), groups = ref<AvailableOctoScope[]>([]), bots = ref<RelayBot[]>([])
const busy = ref(false), stale = ref(false), reviewed = ref(false)
const notice = ref(''), error = ref(''), baseline = ref('')
const sourceReady = computed(() => props.scope.name_source === 'octo' && props.scope.sync_status === 'verified'
  && !!props.scope.verified_at && props.scope.member_questions_enabled === true)
const adding = computed(() => !!current.value?.rule && !current.value.rule.scope_ids.includes(props.scope.id))
const otherSources = computed(() => rule.value.scope_ids.filter(id => id !== props.scope.id).length)
const lines = (value: string) => value.split(/\r?\n/).map(line => line.trim()).filter(Boolean)
const payload = computed<RelayRule>(() => ({
  ...rule.value, name: rule.value.name.trim(), responsibility: rule.value.responsibility.trim(),
  exclusions: lines(lists.value.exclusions), aliases: lines(lists.value.aliases),
  positive_examples: lines(lists.value.positive_examples), negative_examples: lines(lists.value.negative_examples),
}))
const validLists = computed(() => {
  const data = payload.value
  const negative = new Set(data.negative_examples.map(s => s.toLowerCase()))
  if (data.positive_examples.some(s => negative.has(s.toLowerCase()))) return false
  return (['exclusions', ...exampleKeys] as const).every(key => {
    const values = data[key], limit = key === 'aliases' ? 80 : key === 'exclusions' ? 300 : 500
    return values.length <= 20 && new Set(values.map(s => s.toLowerCase())).size === values.length &&
      values.every(s => [...s].length <= limit && !/\p{Cc}/u.test(s))
  })
})
const dirty = computed(() => baseline.value !== JSON.stringify(payload.value))
const canSave = computed(() => sourceReady.value && validLists.value && destination.value.bot_uid && payload.value.name &&
  payload.value.responsibility && payload.value.roles.length && (dirty.value || adding.value) &&
  (!otherSources.value || reviewed.value) && (current.value || bots.value.some(b => b.bot_uid === destination.value.bot_uid)))
watch([payload, destination], () => { notice.value = '' }, { deep: true, flush: 'sync' })

// Mounted per scope within the tenant-keyed panel. Do not chain a second request
// after a workspace switch, including registration followed by a rule update.
let active = true
onBeforeUnmount(() => { active = false })
onMounted(reload)
function close() { if (!busy.value) emit('close') }
function same(a: RelayDestination, b: RelayDestination) {
  return a.account_id === b.account_id && a.group_id === b.group_id && a.bot_uid === b.bot_uid
}
function edit(view: RelayView | null) {
  const entry = targets.value.find(item => item.id === view?.id)
  if (entry && view) Object.assign(entry, { name: view.rule?.name, revision: view.revision, enabled: view.enabled })
  current.value = view
  selected.value = view?.id || ''
  destination.value = { account_id: view?.account_id || '', group_id: view?.group_id || '', bot_uid: view?.bot_uid || '' }
  groups.value = []; bots.value = []; reviewed.value = false
  const data = view?.rule
  rule.value = data ? { ...data, roles: [...data.roles], scope_ids: [...data.scope_ids] } : emptyRule()
  for (const key of ['exclusions', ...exampleKeys] as const) lists.value[key] = (data?.[key] || []).join('\n')
  baseline.value = JSON.stringify(payload.value)
}
async function run(fn: () => Promise<void>, write = false) {
  if (busy.value) return
  busy.value = true; error.value = ''; notice.value = ''
  try { await fn() }
  catch (e) {
    if (!active) return
    const conflict = (e as { status?: number })?.status === 409
    stale.value = true
    error.value = tr(conflict ? 'conflict' : write ? 'uncertain' : 'failed')
  } finally { if (active) busy.value = false }
}
async function loadTarget(target: RelayTarget) {
  const { data } = await readRelayRule(target.id)
  if (!active) return
  if (data.id !== target.id || !same(data, target)) throw new Error()
  edit(data)
}
function reload() {
  const id = selected.value
  void run(async () => {
    stale.value = true
    const entries: RelayTarget[] = [], accounts: OctoBotEntry[] = []
    while (active) {
      const { data } = await relayTargets(entries.length)
      entries.push(...data)
      if (data.length < 100) break
    }
    while (active) {
      const { data } = await directoryBots({ filter: 'verified', limit: 100, offset: accounts.length })
      accounts.push(...data.items)
      if (!data.items.length || accounts.length >= data.total) break
    }
    if (!active) return
    connections.value = accounts.filter(b => b.verified && b.connected)
    targets.value = entries.filter(entry => entry.group_id !== props.scope.group_id)
    const previous = targets.value.find(entry => entry.id === id || same(entry, destination.value))
    if (previous) await loadTarget(previous)
    else edit(null)
    stale.value = false
  })
}
function choose() {
  const target = targets.value.find(entry => entry.id === selected.value)
  if (target) void run(() => loadTarget(target))
  else { edit(null); error.value = '' }
}
function match() {
  const existing = targets.value.find(item => same(item, destination.value))
  if (existing) { selected.value = existing.id; choose() }
}
function loadGroups() {
  const dest = destination.value
  dest.group_id = ''; dest.bot_uid = ''; groups.value = []; bots.value = []
  void run(async () => {
    const { data } = await availableScopes(dest.account_id)
    if (active) groups.value = data.filter(g => g.group_id !== props.scope.group_id && !g.subarea_id)
  })
}
function loadBots() {
  const dest = destination.value
  dest.bot_uid = ''; bots.value = []
  void run(async () => {
    const { data } = await relayBots(dest.account_id, dest.group_id)
    if (active) bots.value = data
  })
}
function save() {
  if (!canSave.value || stale.value || busy.value) return
  void run(async () => {
    let target = current.value
    const dest = destination.value
    const body = { ...payload.value }
    if (adding.value) body.scope_ids = [...body.scope_ids, props.scope.id]
    if (!target) {
      const { data } = await registerRelay(dest)
      if (!active) return
      if (!same(data, dest) || data.enabled || data.revision !== 1) throw new Error()
      targets.value.push(data)
      selected.value = data.id
      target = { ...data, rule: null }
      current.value = target
    }
    if (!same(target, dest) || target.id !== selected.value) throw new Error()
    const { data } = await saveRelayRule(target.id, target.revision, body)
    if (!active) return
    if (!same(data, target) || data.id !== target.id || data.enabled || !data.rule || data.revision !== target.revision + 1) throw new Error()
    edit(data)
    notice.value = tr('saved')
  }, true)
}
function preflight() {
  const target = current.value
  if (!target?.rule || dirty.value || adding.value || stale.value || !sourceReady.value) return
  void run(async () => {
    const { data } = await preflightRelay(target.id, target.revision)
    if (!active) return
    if (data.revision !== target.revision || data.enabled !== target.enabled) throw { status: 409 }
    if (data.membership !== 'verified' || data.delegation !== 'not_checked' || data.delivery !== 'not_checked') throw new Error()
    notice.value = tr('checked', { members: data.member_count, bots: data.bot_count })
  })
}
</script>

<style scoped>
.relay { max-height: min(64vh, calc(100dvh - 210px)); overflow: auto; color: var(--td-text-color-primary); padding-right: 4px; }
fieldset { border: 0; border-bottom: 1px solid var(--td-component-stroke); margin: 0 0 14px; padding: 0 0 14px; min-width: 0; }
fieldset:last-child { border: 0; margin: 0; padding: 0; }
legend { font-weight: 600; padding: 0; }
label,p,summary { display: block; margin: 8px 0 0; }
select,input:not([type=checkbox]),textarea { display: block; box-sizing: border-box; width: 100%; height: 34px; margin-top: 4px; border: 1px solid var(--td-component-border); border-radius: var(--td-radius-default); padding: 4px 8px; background: var(--td-bg-color-container); color: inherit; font: inherit; }
textarea { min-height: 34px; resize: vertical; }
input[type=checkbox] { accent-color: var(--td-brand-color); }
.roles,.row,.footer { display: flex; align-items: center; gap: 12px; flex-wrap: wrap; }
.row label { flex: 1 1 200px; min-width: 0; }
.footer { justify-content: flex-end; gap: 8px; }
small { color: var(--td-text-color-secondary); font-size: 13px; }
.footer small { margin-right: auto; text-align: left; flex: 1 1 180px; white-space: normal; }
.notice { padding: 8px 12px; background: var(--td-brand-color-light); border-radius: var(--td-radius-default); }
summary { color: var(--td-brand-color); cursor: pointer; }
</style>
