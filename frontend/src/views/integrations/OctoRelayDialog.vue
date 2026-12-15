<template>
  <t-dialog :visible="true" attach="body" placement="center" :header="scope ? tr('title') : center(targetId ? 'edit' : 'add')" width="min(674px, 94vw)"
    :close-on-overlay-click="false" :close-on-esc-keydown="!busy" :close-btn="!busy" @close="close">
    <div v-if="decision && current && summary" class="relay decision">
      <strong v-if="creating">3 / 3 · {{ tr('grant') }}</strong>
      <small v-else>{{ tr(current.enabled ? 'enabled' : 'disabled') }}</small>
      <p><strong>{{ summary.name }} · {{ tr(summary.strategy) }}</strong></p>
      <p>{{ destinationLabel }}</p>
      <template v-if="decision === 'enable'">
        <p>{{ summary.responsibility }}</p>
        <p v-if="summary.aliases.length">{{ tr('aliases') }} · {{ summary.aliases.join(' / ') }}</p>
        <p v-for="key in dates.filter(d => summary?.[d])" :key="key">{{ tr(key) }} · {{ summary[key] }}</p>
        <p v-if="candidate" class="notice">{{ tr('liveHint') }} · v{{ current.revision }} → v{{ current.revision + 1 }}</p>
      </template>
      <p>{{ tr('scopeCount', { roles: summary.roles.map(role => tr(role)).join(' / '), count: summary.scope_ids.length }) }}</p>
      <ul>
        <li v-for="id in summary.scope_ids" :key="id">{{ scopeLabel(id) }}</li>
      </ul>
      <fieldset v-if="decision === 'enable' && preview" :disabled="busy || expired">
        <legend>{{ tr('grant') }}</legend>
        <p>{{ tr('ownIdentity') }}</p>
        <p class="notice">{{ tr('terminal') }}</p>
        <p v-if="summary.business_context" class="notice"><strong>{{ tr('outbound') }}</strong><br>{{ summary.business_context }}</p>
        <p>{{ tr('reuse') }} · {{ tr(summary.reuse_policy === 'fresh' ? 'fresh' : 'reuseAuto') }}</p>
        <label><input type="checkbox" v-model="readonlyConfirmed"> {{ tr('readonly') }}</label>
        <label><input type="checkbox" v-model="audienceConfirmed"> {{ tr(summary.business_context ? 'audienceContext' : 'audience', { members: preview.member_count, bots: preview.bot_count }) }}</label>
      </fieldset>
      <template v-else>
        <p><strong>{{ tr('pauseTitle') }}</strong></p>
        <p>{{ tr('pauseImpact') }}</p>
      </template>
    </div>
    <div v-else ref="panel" class="relay">
      <strong v-if="creating">{{ step }} / 3 · {{ tr(step === 1 ? 'recipient' : 'topic') }}</strong>
      <t-alert v-if="error" theme="error" role="alert">
        {{ error }}
        <t-button v-if="stale" variant="text" size="small" :disabled="busy" @click="reload">{{ tr('reload') }}</t-button>
      </t-alert>
      <p v-if="current?.rule?.expires_on && current.rule.expires_on < today" class="invalid" role="alert">{{ tr('profileExpired') }}</p>
      <p v-else-if="current?.rule?.review_date && current.rule.review_date <= today" class="notice">{{ tr('reviewDue') }}</p>
      <template v-if="!creating || step === 1">
        <p v-if="!scope && current">{{ current.rule?.name || current.bot_uid }} · {{ tr(current.enabled ? 'enabled' : 'disabled') }}</p>
        <small v-else-if="!targets.length || !scope">{{ tr('disabled') }}</small>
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
        <details v-if="current?.rule && current.history_revisions?.length">
          <summary>{{ tr('history') }} · v{{ current.revision }}</summary>
          <label>{{ tr('historyPick') }}
            <select v-model="historyRevision" :disabled="busy || stale" @change="loadHistory">
              <option value="">{{ tr('select') }}</option>
              <option v-for="rev in current.history_revisions" :key="rev" :value="rev">v{{ rev }}</option>
            </select>
          </label>
          <div v-if="historyRule" class="notice profile">
            <strong>{{ tr('historyHint') }}</strong>
            <p v-for="key in changes" :key="key">{{ tr(key) }} · {{ formatField(payload[key]) }} → {{ formatField(historyRule[key]) }}</p>
            <p v-if="!changes.length">{{ tr('noDifference') }}</p>
            <t-button variant="outline" :disabled="busy || stale || !changes.length" @click="applyHistory">{{ tr('useHistory') }}</t-button>
          </div>
        </details>
        <fieldset :disabled="busy || stale">
          <legend>{{ tr('source') }}</legend>
          <small>{{ tr('exactSource') }}</small>
          <p v-if="scope">{{ source }}</p>
          <template v-else>
            <p><small>{{ center('sourcesHint') }}</small></p>
            <t-select v-model="rule.scope_ids" multiple filterable clearable :max="100" :disabled="busy || stale"
              :options="sourceOptions" :placeholder="center('choose')" :aria-label="center('choose')" />
          </template>
          <div class="roles">
            <label v-for="role in roles" :key="role"><input type="checkbox" v-model="rule.roles" :value="role"> {{ tr(role) }}</label>
          </div>
          <label v-if="otherSources" class="notice">
            <input type="checkbox" v-model="reviewed"> {{ tr(adding ? 'attach' : 'shared', { count: otherSources }) }}
          </label>
          <label v-if="!scope && current?.rule" class="notice">
            <input type="checkbox" v-model="reviewed"> {{ current.enabled ? tr('confirmChange') : center('review') }}
          </label>
          <p v-if="!sourceReady" class="notice">{{ scope ? tr('sourceUnavailable') : center('invalid') }}</p>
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
      </template>
      <fieldset v-show="!creating || step === 2" :disabled="busy || stale">
        <legend v-if="!creating">{{ tr('topic') }}</legend>
        <p v-if="creating">{{ destinationLabel }}</p>
        <details ref="importer" :open="creating || undefined">
          <summary>{{ tr('importProfile') }}</summary>
          <OctoExpertImport :disabled="busy || stale" />
          <label><small>{{ tr('profileHint') }}</small><textarea v-model="documentText" rows="5" @input="clearSuggestions" /></label>
          <t-button variant="outline" :disabled="busy || stale || !documentText.trim()" @click="previewDocument">{{ tr('previewProfile') }}</t-button>
          <p v-if="profileFailed" class="invalid" role="alert">{{ tr('profileFailed') }}</p>
          <div v-if="suggestions" class="notice profile">
            <p v-for="key in profileKeys" :key="key">
              <strong>{{ tr(key) }}</strong>　{{ formatField(payload[key]) }}
              <template v-if="profileValue(key) && profileValue(key) !== draftValue(key)">
                → {{ profileValue(key) }}
                <t-button v-if="draftValue(key)" size="small" variant="outline" :disabled="busy || stale"
                  @click="applyField(key)">{{ tr('applyField') }}</t-button>
              </template>
            </p>
            <p><small>{{ tr('fillHint') }}</small></p>
            <t-button variant="outline" :disabled="busy || stale" @click="fillEmpty">{{ tr('fillEmpty') }}</t-button>
          </div>
        </details>
        <div class="row">
          <label>{{ tr('name') }}<input v-model="rule.name" maxlength="80"></label>
          <label v-if="!creating">{{ tr('strategy') }}
            <select v-model="rule.strategy">
              <option v-for="s in strategies" :key="s" :value="s">{{ tr(s) }}</option>
            </select>
          </label>
        </div>
        <label>{{ tr('responsibility') }}<textarea v-model="rule.responsibility" rows="3" :placeholder="tr('responsibilityHint')" maxlength="1000" /></label>
        <details :open="!creating || !!listProblem || !!serverProblem || !!rule.expires_on || !!rule.knowledge_date || undefined">
          <summary>{{ tr('advanced') }}</summary>
          <label v-if="creating">{{ tr('strategy') }}
            <select v-model="rule.strategy">
              <option v-for="s in strategies" :key="s" :value="s">{{ tr(s) }}</option>
            </select>
          </label>
          <label>{{ tr('aliases') }}<textarea v-model="lists.aliases" rows="2" :placeholder="tr('lines')" /></label>
          <small>{{ tr('aliasHint') }}</small>
          <label>{{ tr('business_context') }}<input v-model="rule.business_context" maxlength="160"></label>
          <small>{{ tr('contextHint') }}</small>
          <label>{{ tr('exclusions') }}<textarea v-model="lists.exclusions" rows="1" :placeholder="tr('lines')" /></label>
          <label>{{ tr('answer_exclusions') }}<textarea v-model="lists.answer_exclusions" rows="2" /></label>
          <small :class="{ invalid: !validTerms }">{{ tr('termsHint') }}</small>
          <label>{{ tr('reuse') }}
            <select v-model="rule.reuse_policy">
              <option value="auto">{{ tr('reuseAuto') }}</option>
              <option value="fresh">{{ tr('fresh') }}</option>
            </select>
          </label>

          <div class="row">
            <label v-for="key in dates" :key="key">{{ tr(key) }}<input type="date" v-model="rule[key]" /></label>
          </div>
          <details :open="listProblem?.example || undefined">
            <summary>{{ tr('positive_examples') }} / {{ tr('negative_examples') }}</summary>
            <label v-for="key in exampleKeys.slice(1)" :key="key">{{ tr(key) }}<textarea v-model="lists[key]" rows="2" :placeholder="tr('lines')" /></label>
          </details>
        </details>
      </fieldset>
    </div>
    <template #footer>
      <div v-if="decision" class="footer">
        <small v-if="decision === 'enable'" role="status">{{ expired ? tr('expired') : tr('expiry', { time: expiryLabel }) }}</small>
        <t-button variant="outline" :disabled="busy" @click="clearDecision">{{ tr('back') }}</t-button>
        <t-button :theme="decision === 'enable' ? 'primary' : 'danger'" :disabled="busy || !canConfirm" @click="confirmDecision">
          {{ tr(decision === 'enable' ? 'enable' : 'pauseConfirm') }}
        </t-button>
      </div>
      <div v-else-if="creating" class="footer">
        <small role="status" :class="{ invalid: !!stepError }">{{ stepError || notice || (step === 2 ? tr('saveHint') : '') }}</small>
        <t-button variant="outline" :disabled="busy" @click="step === 1 ? close() : move(1)">{{ tr(step === 1 ? 'cancel' : 'back') }}</t-button>
        <t-button v-if="step === 1" :disabled="busy || !!stepError || stale" @click="move(2)">{{ tr('nextTopic') }}</t-button>
        <template v-else>
          <t-button variant="outline" :disabled="busy || !canSave" @click="save()">{{ tr('save') }}</t-button>
          <t-button :disabled="busy || !!blocked || (!canSave && !current?.rule)" @click="saveAndCheck">{{ tr('saveCheck') }}</t-button>
        </template>
      </div>
      <div v-else class="footer">
        <small role="status" :class="{ invalid: !!blocked }">{{ blocked || notice || tr(current?.enabled ? 'liveHint' : 'hint') }}</small>
        <t-button variant="outline" :disabled="busy" @click="close">{{ tr('cancel') }}</t-button>
        <t-button v-if="current?.enabled && current.rule" variant="outline" theme="danger" :disabled="busy || stale" @click="decision = 'pause'">{{ tr('pause') }}</t-button>
        <t-button variant="outline" :disabled="busy || stale || dirty || !current?.rule || adding || !sourceReady" @click="preflight()">{{ tr('check') }}</t-button>
        <t-button v-if="current?.enabled" :disabled="busy || stale || !canSave" @click="preflight(candidatePayload())">{{ tr('checkChange') }}</t-button>
        <t-button v-else :disabled="busy || stale || !canSave" @click="save()">{{ tr('save') }}</t-button>
      </div>
    </template>
  </t-dialog>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import OctoExpertImport from './OctoExpertImport.vue'
import { unwrapProfileReply } from './octoExpertPrompt'
import { availableScopes, directoryBots, type AvailableOctoScope, type OctoBotEntry, type OctoScope } from '@/api/octo'
import {
  enableRelay, pauseRelay, preflightRelay, previewRelayProfile, readRelayRule, registerRelay, relayBots, relayTargets, saveRelayRule,
  type RelayBot, type RelayDestination, type RelayMembership, type RelayProfile, type RelayRule, type RelayTarget, type RelayView,
} from '@/api/octoRelay'

const props = defineProps<{ scope?: OctoScope; source?: string; targetId?: string; sources?: OctoScope[] }>()
const emit = defineEmits<{ close: [] }>()
const { t } = useI18n()
const tr = (key: string, params: Record<string, number | string> = {}) => t('octoWorkspace.relay.' + key, params)
const center = (key: string) => t('octoWorkspace.center.' + key)
const today = new Date().toISOString().slice(0, 10)
const dates = ['knowledge_date', 'review_date', 'expires_on'] as const
const step = ref<1 | 2>(1)
const panel = ref<HTMLElement>()
const creating = ref(!props.targetId)
function move(to: 1 | 2) {
  step.value = to
  void nextTick(() => { if (panel.value) panel.value.scrollTop = 0 })
}
const roles = ['owner', 'admin', 'member'] as const
const strategies = ['auto', 'local_first', 'product_first', 'joint', 'local_only'] as const
const exampleKeys = ['aliases', 'positive_examples', 'negative_examples'] as const
const emptyRule = (): RelayRule => ({
  name: '', responsibility: '', aliases: [], exclusions: [], positive_examples: [], negative_examples: [],
  scope_ids: props.scope ? [props.scope.id] : [], roles: ['owner', 'admin'], strategy: 'auto', business_context: '', reuse_policy: 'auto',
})
const rule = ref(emptyRule())
const lists = ref({ aliases: '', exclusions: '', positive_examples: '', negative_examples: '', answer_exclusions: '' })
const destination = ref<RelayDestination>({ account_id: '', group_id: '', bot_uid: '' })
const targets = ref<RelayTarget[]>([]), current = ref<RelayView | null>(null), selected = ref('')
const connections = ref<OctoBotEntry[]>([]), groups = ref<AvailableOctoScope[]>([]), bots = ref<RelayBot[]>([])
const destinationLabel = computed(() => {
  const { account_id, group_id, bot_uid } = destination.value
  return [connections.value.find(c => c.account_id === account_id)?.name || account_id,
    groups.value.find(g => g.group_id === group_id)?.name || group_id,
    bots.value.find(b => b.bot_uid === bot_uid)?.name || bot_uid].join(' → ')
})
const busy = ref(false), stale = ref(false), reviewed = ref(false)
const notice = ref(''), error = ref(''), baseline = ref('')
function verified(s: OctoScope) {
  return s.name_source === 'octo' && s.sync_status === 'verified' && !!s.verified_at && s.member_questions_enabled === true
}
const available = computed(() => new Map((props.sources || []).filter(s => verified(s) && s.group_id !== destination.value.group_id)
  .map(s => [s.id, [s.display_name, s.account_id, s.group_id, s.subarea_id].filter(Boolean).join(' · ')])))
const sourceOptions = computed(() => [...new Set([...available.value.keys(), ...rule.value.scope_ids])]
  .map(id => ({ value: id, label: available.value.get(id) || id + ' · ' + center('unavailable') })))
const sourceReady = computed(() => props.scope ? verified(props.scope)
  : rule.value.scope_ids.length > 0 && rule.value.scope_ids.every(id => available.value.has(id)))
const adding = computed(() => !!props.scope && !!current.value?.rule && !current.value.rule.scope_ids.includes(props.scope.id))
const otherSources = computed(() => props.scope ? rule.value.scope_ids.filter(id => id !== props.scope?.id).length : 0)
const lines = (value: string) => value.split(/\r?\n/).map(line => line.trim()).filter(Boolean)
const payload = computed<RelayRule>(() => ({
  ...rule.value, name: rule.value.name.trim(), responsibility: rule.value.responsibility.trim().replace(/[\r\n]+/g, ' '),
  business_context: rule.value.business_context?.trim(), answer_exclusions: lines(lists.value.answer_exclusions),
  exclusions: lines(lists.value.exclusions), aliases: lines(lists.value.aliases),
  positive_examples: lines(lists.value.positive_examples), negative_examples: lines(lists.value.negative_examples),
}))
const listProblem = computed(() => {
  const data = payload.value
  const negative = new Set(data.negative_examples.map(s => s.toLowerCase()))
  for (const key of ['answer_exclusions', 'exclusions', ...exampleKeys] as const) {
    const values = data[key] || [], terms = key === 'answer_exclusions'
    const limit = terms ? 40 : key === 'aliases' ? 80 : key === 'exclusions' ? 300 : 500
    const seen = new Set<string>()
    for (const [i, value] of values.entries()) {
      const lower = value.toLowerCase()
      const unsafe = terms && /密码|密钥|凭据|验证码|手机号|身份证|@|:\/\//u.test(value.normalize('NFKC'))
      if (unsafe || i >= (terms ? 10 : 20) || [...value].length > limit || (terms && [...value].length < 2) ||
          seen.has(lower) || /\p{Cc}/u.test(value) || (key === 'positive_examples' && negative.has(lower))) {
        return { key, example: key === 'positive_examples' || key === 'negative_examples',
          message: tr('checkField', { field: tr(key) }) + ' ' + tr(unsafe ? 'unsafeItem' : 'invalidItem', { line: i + 1 }) }
      }
      seen.add(lower)
    }
  }
  return undefined
})
const validTerms = computed(() => listProblem.value?.key !== 'answer_exclusions')
const dirty = computed(() => baseline.value !== JSON.stringify(payload.value))
const serverProblem = ref('')
const connectionError = computed(() => {
  if (busy.value) return ''
  if (stale.value) return error.value
  if (!sourceReady.value) return props.scope ? tr('sourceUnavailable') : center('invalid')
  const check = (field: string) => tr('checkField', { field: tr(field) })
  if (!payload.value.roles.length) return check('source')
  const dest = destination.value
  if (!dest.account_id) return check('account')
  if (!dest.group_id) return check('group')
  if (!dest.bot_uid || (!current.value && !bots.value.some(b => b.bot_uid === dest.bot_uid))) return check('bot')
  return ''
})
const blocked = computed(() => {
  if (busy.value) return ''
  if (connectionError.value) return connectionError.value
  if (serverProblem.value) return serverProblem.value
  if (listProblem.value) return listProblem.value.message
  const check = (field: string) => tr('checkField', { field: tr(field) })
  if (!payload.value.name) return check('name')
  if (!payload.value.responsibility) return check('responsibility')
  const { expires_on, knowledge_date, review_date } = payload.value
  if (expires_on && ((knowledge_date || '') > expires_on || (review_date || '') > expires_on)) return check('expires_on')
  if ((dirty.value || adding.value) && !reviewed.value && (props.scope ? otherSources.value : current.value?.rule)) return tr('reviewScope')
  return ''
})
const stepError = computed(() => step.value === 1 ? connectionError.value : blocked.value)
const canSave = computed(() => !blocked.value && (dirty.value || adding.value))
watch(() => rule.value.scope_ids, () => { reviewed.value = false }, { deep: true, flush: 'sync' })
watch([payload, destination], () => { notice.value = ''; serverProblem.value = '' }, { deep: true, flush: 'sync' })

// Mounted per scope within the tenant-keyed panel. Do not chain a second request
// after a workspace switch, including registration followed by a rule update.
let active = true
onBeforeUnmount(() => { active = false; clearDecision() })
onMounted(reload)
function close() { if (!busy.value) emit('close') }
function same(a: RelayDestination, b: RelayDestination) {
  return a.account_id === b.account_id && a.group_id === b.group_id && a.bot_uid === b.bot_uid
}
function edit(view: RelayView | null, keepStep = false) {
  if (!keepStep) {
    creating.value = !view?.rule
    move(1)
  }
  clearDecision()
  historyRevision.value = ''
  historyRule.value = undefined
  if (!keepStep) resetImport()
  scopeNames.value.clear()
  const entry = targets.value.find(item => item.id === view?.id)
  if (entry && view) Object.assign(entry, { name: view.rule?.name, revision: view.revision, enabled: view.enabled })
  current.value = view
  selected.value = view?.id || ''
  destination.value = { account_id: view?.account_id || '', group_id: view?.group_id || '', bot_uid: view?.bot_uid || '' }
  if (!keepStep) { groups.value = []; bots.value = [] }
  reviewed.value = false
  const data = view?.rule
  rule.value = data ? { ...emptyRule(), ...data, roles: [...data.roles], scope_ids: [...data.scope_ids] } : emptyRule()
  for (const key of ['exclusions', 'answer_exclusions', ...exampleKeys] as const) lists.value[key] = (data?.[key] || []).join('\n')
  baseline.value = JSON.stringify(payload.value)
}
const profileKeys = ['knowledge_date', 'aliases', 'exclusions', 'name', 'responsibility', 'business_context', 'answer_exclusions', 'positive_examples', 'negative_examples'] as const
const historyRevision = ref<number | ''>('')
const historyRule = ref<RelayRule>()
const fields = [...profileKeys, 'review_date', 'expires_on'] as const
function formatField(value: string | string[] | undefined) {
  return (Array.isArray(value) ? value.join(' / ') : value) || '—'
}
const changes = computed(() => fields.filter(key => {
  const normalize = (value: string | string[] | undefined) => JSON.stringify(Array.isArray(value) && !value.length ? '' : value || '')
  return normalize(payload.value[key]) !== normalize(historyRule.value?.[key])
}))
function loadHistory() {
  const target = current.value, rev = historyRevision.value
  historyRule.value = undefined
  if (!rev || !target?.history_revisions?.includes(rev) || stale.value || busy.value) return
  void run(async () => {
    const { data } = await readRelayRule(target.id, rev)
    if (!active || historyRevision.value !== rev) return
    if (!same(data, target) || data.id !== target.id || data.revision !== target.revision ||
      !data.history_revisions?.includes(rev) || !data.historical_rule) throw { status: 409 }
    historyRule.value = data.historical_rule
  })
}
function applyHistory() {
  const prior = historyRule.value
  if (!prior || stale.value || busy.value) return
  // Only copy content. Never import a previous audience or strategy.
  for (const key of fields) {
    if (key === 'name' || key === 'responsibility') rule.value[key] = prior[key]
    else if (key === 'business_context' || key === 'knowledge_date' || key === 'review_date' || key === 'expires_on') rule.value[key] = prior[key] || ''
    else lists.value[key] = (prior[key] || []).join('\n')
  }
  reviewed.value = false
  historyRevision.value = ''
  historyRule.value = undefined
}
const importer = ref<HTMLDetailsElement>()
const documentText = ref(''), profileFailed = ref(false)
const suggestions = ref<RelayProfile>()
function clearSuggestions() {
  suggestions.value = undefined
  profileFailed.value = false
}
function resetImport() {
  clearSuggestions()
  documentText.value = ''
  if (importer.value) importer.value.open = creating.value
}
async function previewDocument() {
  if (busy.value || stale.value || !documentText.value.trim()) return
  clearSuggestions()
  busy.value = true
  try {
    const { data } = await previewRelayProfile(unwrapProfileReply(documentText.value))
    if (!active) return
    if (!data.draft || data.saved !== false || data.sent !== false) throw new Error()
    suggestions.value = data.draft
  } catch {
    if (active) profileFailed.value = true
  } finally { if (active) busy.value = false }
}
function profileValue(key: keyof RelayProfile) {
  const value = suggestions.value?.[key]
  return Array.isArray(value) ? value.join('\n') : value || ''
}
function draftValue(key: keyof RelayProfile) {
  const value = payload.value[key]
  return Array.isArray(value) ? value.join('\n') : value || ''
}
function applyField(key: keyof RelayProfile) {
  const value = profileValue(key)
  if (!value || busy.value || stale.value) return
  if (key === 'knowledge_date' || key === 'name' || key === 'responsibility' || key === 'business_context') rule.value[key] = value
  else lists.value[key] = value
  reviewed.value = false
}
function fillEmpty() {
  if (!suggestions.value || busy.value || stale.value) return
  // Never merge untrusted document fields into a rule or its grants.
  for (const key of profileKeys) if (!draftValue(key)) applyField(key)
  resetImport()
}
async function run(fn: () => Promise<void>, write = false) {
  if (busy.value) return
  busy.value = true; error.value = ''; notice.value = ''
  try { await fn() }
  catch (e) {
    if (!active) return
    const editingRule = !decision.value
    clearDecision()
    notice.value = ''
    const issue = e as { status?: number; field?: string; code?: string; line?: number }
    if (issue?.status === 400 && issue.field && dates.some(d => d === issue.field)) {
      serverProblem.value = tr('checkField', { field: tr(issue.field) })
      return
    }
    if (issue?.status === 400 && issue.code === 'octo_relay_invalid_field' &&
        (issue.field === 'answer_exclusions' || issue.field === 'business_context')) {
      serverProblem.value = tr('checkField', { field: tr(issue.field) }) + ' ' + tr('unsafeItem', { line: issue.line || 1 })
      return
    }
    if (issue?.status === 400 && editingRule) {
      serverProblem.value = tr('rejected')
      return
    }
    const conflict = issue?.status === 409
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
  const id = selected.value || props.targetId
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
    targets.value = entries.filter(entry => entry.group_id !== props.scope?.group_id)
    const previous = targets.value.find(entry => entry.id === id || same(entry, destination.value))
    if (id && !previous && !props.scope) throw new Error()
    if (previous) await loadTarget(previous)
    else {
      edit(null)
      if (connections.value.length === 1) {
        destination.value.account_id = connections.value[0]!.account_id
        await fetchGroups()
      }
    }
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
  void run(fetchGroups)
}
async function fetchGroups() {
  const { data } = await availableScopes(destination.value.account_id)
  if (active) groups.value = data.filter(g => g.group_id !== props.scope?.group_id && !g.subarea_id)
}
function loadBots() {
  const dest = destination.value
  dest.bot_uid = ''; bots.value = []
  void run(async () => {
    const { data } = await relayBots(dest.account_id, dest.group_id)
    if (active) bots.value = data
  })
}
function candidatePayload() {
  const body = { ...payload.value }
  if (adding.value && props.scope) body.scope_ids = [...body.scope_ids, props.scope.id]
  return body
}
async function saveAndCheck() {
  if (busy.value || blocked.value) return
  if (canSave.value) await save(true)
  if (active && !blocked.value && !dirty.value) preflight()
}
async function save(keepStep = false) {
  if (current.value?.enabled || !canSave.value || stale.value || busy.value) return
  await run(async () => {
    let target = current.value
    const dest = destination.value
    const body = candidatePayload()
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
    edit(data, keepStep)
    notice.value = tr('saved')
  }, true)
}
const scopeNames = ref(new Map<string, string>())
const decision = ref<'enable' | 'pause' | null>(null)
const candidate = ref<RelayRule>()
const summary = computed(() => candidate.value ?? current.value?.rule)
const preview = ref<RelayMembership>()
const readonlyConfirmed = ref(false), audienceConfirmed = ref(false), expired = ref(false)
const expiryLabel = computed(() => new Date((preview.value?.expires_at || 0) * 1000).toLocaleTimeString())
const canConfirm = computed(() => !stale.value && (decision.value === 'pause'
  ? current.value?.enabled
  : !!preview.value && !expired.value && readonlyConfirmed.value && audienceConfirmed.value && (candidate.value ? JSON.stringify(candidate.value) === JSON.stringify(candidatePayload()) : !dirty.value) && sourceReady.value))
let expiryTimer: number | undefined
function clearDecision() {
  window.clearTimeout(expiryTimer)
  candidate.value = undefined
  decision.value = null
  preview.value = undefined
  readonlyConfirmed.value = audienceConfirmed.value = expired.value = false
}
function scopeLabel(id: string) {
  const name = id === props.scope?.id ? props.source : scopeNames.value.get(id) || available.value.get(id)
  return name && name !== id ? name + ' · ' + id : id
}
function confirmDecision() {
  const target = current.value, enabling = decision.value === 'enable', proof = preview.value
  if (!target?.rule || busy.value || !canConfirm.value || (target.enabled === enabling && !candidate.value)) return
  void run(async () => {
    let data: Pick<RelayTarget, 'revision' | 'enabled'>
    if (enabling) {
      if (!proof?.confirmation_token || proof.revision !== target.revision ||
        !proof.expires_at || proof.expires_at * 1000 <= Date.now()) {
        expired.value = true
        return
      }
      data = (await enableRelay(target.id, {
        revision: target.revision, confirmation_token: proof.confirmation_token,
        confirm_readonly: readonlyConfirmed.value, confirm_audience: audienceConfirmed.value,
        ...(candidate.value ? { candidate_rule: candidate.value } : {}),
        ...(summary.value?.business_context ? { confirm_context: true } : {}),
      })).data
    } else {
      data = (await pauseRelay(target.id, target.revision)).data
    }
    if (!active) return
    if (data.enabled !== enabling || data.revision !== target.revision + 1) throw new Error()
    target.enabled = data.enabled
    target.revision = data.revision
    if (candidate.value) edit({ ...target, rule: candidate.value,
      history_revisions: [data.revision - 1, ...(target.history_revisions || [])] })
    creating.value = false
    const item = targets.value.find(item => item.id === target.id)
    if (item) Object.assign(item, { enabled: data.enabled, revision: data.revision })
    clearDecision()
    notice.value = tr(enabling ? 'activated' : 'paused')
  }, true)
}
function preflight(change?: RelayRule) {
  const target = current.value
  if (!target?.rule || stale.value || !sourceReady.value || (change ? !target.enabled || !canSave.value : dirty.value || adding.value)) return
  const ids = (change ?? target.rule).scope_ids
  void run(async () => {
    const { data } = await preflightRelay(target.id, target.revision, change)
    if (!active) return
    if (data.revision !== target.revision || data.enabled !== target.enabled) throw { status: 409 }
    if (data.membership !== 'verified' || data.delegation !== 'not_checked' || data.delivery !== 'not_checked') throw new Error()
    if (data.blocked_reason) {
      notice.value = tr(data.blocked_reason)
      return
    }
    notice.value = tr('checked', { members: data.member_count, bots: data.bot_count })
    if (!data.affected_scopes) return
    const names = new Map(data.affected_scopes.map(scope => [scope.id, scope.display_name]))
    if (names.size !== ids.length || ids.some(id => !names.has(id)) ||
      !Number.isSafeInteger(data.bot_count) || data.bot_count < 2 ||
      !Number.isSafeInteger(data.member_count) || data.member_count < data.bot_count) throw new Error()
    scopeNames.value = names
    if ((!change && target.enabled) || (change ?? target.rule)?.strategy === 'local_only' || !data.confirmation_token) return
    candidate.value = change
    if (!data.expires_at || !Number.isSafeInteger(data.expires_at)) throw new Error()
    const remaining = data.expires_at * 1000 - Date.now()
    expired.value = remaining <= 0
    expiryTimer = window.setTimeout(() => { expired.value = true }, Math.max(0, remaining))
    preview.value = data
    decision.value = 'enable'
  })
}
</script>

<style scoped>
.relay { max-height: min(64vh, calc(100dvh - 210px)); overflow: auto; color: var(--td-text-color-primary); padding-right: 4px; }
.decision { overflow-wrap: anywhere; }
.decision ul { padding: 0 0 12px 20px; margin: 6px 0 12px; border-bottom: 1px solid var(--td-component-stroke); }
fieldset { border: 0; border-bottom: 1px solid var(--td-component-stroke); margin: 0 0 14px; padding: 0 0 14px; min-width: 0; }
fieldset:last-child { border: 0; margin: 0; padding: 0; }
legend { font-weight: 600; padding: 0; }
label,p,summary { display: block; margin: 8px 0 0; }
select,input:not([type=checkbox]),textarea { display: block; box-sizing: border-box; width: 100%; height: 34px; margin-top: 4px; border: 1px solid var(--td-component-border); border-radius: var(--td-radius-default); padding: 4px 8px; background: var(--td-bg-color-container); color: inherit; font: inherit; }
textarea { min-height: 34px; height: auto; resize: vertical; }
textarea[rows="3"] { height: 78px; }
textarea[rows="2"] { height: 56px; }
textarea[rows="5"] { height: 124px; }
.profile { overflow-wrap: anywhere; white-space: pre-wrap; }
details .t-button { margin: 8px 0; }
.invalid { color: var(--td-error-color); }
input[type=checkbox] { accent-color: var(--td-brand-color); }
.roles,.row,.footer { display: flex; align-items: center; gap: 12px; flex-wrap: wrap; }
.row label { flex: 1 1 200px; min-width: 0; }
.footer { justify-content: flex-end; gap: 8px; }
small { color: var(--td-text-color-secondary); font-size: 13px; }
.footer small { margin-right: auto; text-align: left; flex: 1 1 180px; white-space: normal; }
.notice { padding: 8px 12px; background: var(--td-brand-color-light); border-radius: var(--td-radius-default); }
.relay :deep(.t-select__wrap) { margin-top: 8px; }
summary { color: var(--td-brand-color); cursor: pointer; }
</style>
