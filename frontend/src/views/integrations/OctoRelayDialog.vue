<template>
  <t-dialog :visible="visible" attach="body" placement="center" :header="scope ? tr('title') : center(targetId ? 'edit' : 'add')" width="min(674px, 94vw)"
    :close-on-overlay-click="false" :close-on-esc-keydown="!busy" :close-btn="!busy" @close="close">
    <p v-if="testing" class="step">{{ center('simulate') }}</p>
    <p v-else-if="decision !== 'pause'" class="step" role="status" aria-live="polite">
      {{ decision ? '3 / 3' : stage === 1 ? '1 / 3' : '2 / 3' }} · {{ tr(decision ? 'grant' : stage === 1 ? 'recipient' : 'topic') }}
    </p>
    <div v-if="testing && current?.rule" class="relay">
      <OctoRelaySimulation :target="current" :editing="current" :sources="sources || (scope ? [scope] : [])"
        @stale="invalidate" />
    </div>
    <div v-else-if="decision && current && reviewedRule" ref="decisionPanel" tabindex="-1" class="relay decision">
      <small>{{ versionLabel }}</small>
      <p><strong>{{ reviewedRule.name }} · {{ tr(reviewedRule.strategy) }}</strong></p>
      <p>{{ destinationLabel }}</p>
      <p>{{ reviewedRule.responsibility }}</p>
      <p>{{ tr('scopeCount', { roles: reviewedRule.roles.map(role => tr(role)).join(' / '), count: reviewedRule.scope_ids.length }) }}</p>
      <ul>
        <li v-for="id in reviewedRule.scope_ids" :key="id">{{ scopeLabel(id) }}</li>
      </ul>
      <fieldset v-if="decision === 'enable' && preview" :disabled="busy || expired" :aria-label="tr('grant')">
        <p class="notice"><strong>{{ grantLabel(reviewedRule) }}</strong><br>{{ tr('visibility') }}</p>
        <p v-if="current.rule?.audience_policy === 'group' && reviewedRule.audience_policy === 'strict'">{{ tr('fallbackStrict') }}</p>
        <p>{{ tr('ownIdentity') }}</p>
        <p>{{ tr('consult_expired') }} · {{ describe(reviewedRule, 'consult_expired') }}</p>
        <small>{{ tr('retrievalRequired') }}</small>
        <p v-if="reviewedRule.business_context"><strong>{{ tr('outbound') }}</strong><br>{{ reviewedRule.business_context }}</p>
        <p>{{ tr('reuse') }} · {{ tr(reviewedRule.reuse_policy === 'fresh' ? 'fresh' : 'reuseAuto') }}</p>
        <div v-if="changes.length && current.active_rule" class="notice">
          <strong>{{ tr('differences') }}</strong>
          <p v-for="item in changes" :key="item">
            {{ fieldName(item) }} · {{ describe(current.active_rule, item) }} → {{ describe(reviewedRule, item) }}
          </p>
        </div>
        <details>
          <summary>{{ tr('directory') }}</summary>
          <p>{{ tr('audienceInfo', { members: preview.member_count, bots: preview.bot_count }) }}</p>
          <p>{{ tr('terminal') }}</p>
        </details>
      </fieldset>
      <template v-else>
        <p><strong>{{ tr('pauseTitle') }}</strong></p>
        <p>{{ tr('pauseImpact') }}</p>
      </template>
    </div>
    <div v-else ref="form" class="relay">
      <t-alert v-if="error" theme="error" role="alert">
        {{ error }}
        <t-button v-if="stale" variant="text" size="small" :disabled="busy" @click="reload">{{ tr('reload') }}</t-button>
      </t-alert>
      <t-button v-if="previousProfile && !stale" variant="outline" :disabled="busy" @click="restoreProfile">
        {{ tr('restoreText') }}
      </t-button>
      <div v-show="stage === 1">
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
        <fieldset :disabled="busy || stale">
          <legend>{{ tr('source') }}</legend>
          <small>{{ tr('exactSource') }}</small>
          <p v-if="scope">{{ source }}</p>
          <template v-else>
            <p><small>{{ center('sourcesHint') }}</small></p>
            <div v-bind="fieldAttrs('scope_ids')">
              <t-select v-model="rule.scope_ids" multiple filterable clearable :max="100" :disabled="busy || stale"
                :options="sourceOptions" :placeholder="center('choose')" :aria-label="center('choose')" />
            </div>
          </template>
          <div class="roles" v-bind="fieldAttrs('roles')">
            <label v-for="role in roles" :key="role"><input type="checkbox" v-model="rule.roles" :value="role"> {{ tr(role) }}</label>
          </div>
          <p v-if="sourceProblem" :id="errorId" class="invalid" role="alert">{{ sourceProblem.message }}</p>
        </fieldset>
        <fieldset :disabled="busy || stale || !!current">
          <legend>{{ tr('recipient') }}</legend>
          <label>{{ tr('account') }}
            <select v-model="destination.account_id" v-bind="fieldAttrs('account')" @change="loadGroups">
              <option value="" disabled>{{ tr('select') }}</option>
              <option v-for="bot in connections" :key="bot.account_id" :value="bot.account_id">{{ bot.name }} · {{ bot.account_id }}</option>
              <option v-if="current && !connections.some(b => b.account_id === current?.account_id)" :value="current.account_id">{{ current.account_id }}</option>
            </select>
            <small v-if="problem?.key === 'account'" :id="errorId" class="invalid" role="alert">{{ problem.message }}</small>
          </label>
          <div class="row">
            <label>{{ tr('group') }}
              <select v-model="destination.group_id" v-bind="fieldAttrs('group')" :disabled="!destination.account_id" @change="loadBots">
                <option value="" disabled>{{ tr('select') }}</option>
                <option v-if="current" :value="current.group_id">{{ groupLabel }}</option>
                <option v-else v-for="g in groups" :key="g.group_id" :value="g.group_id">{{ g.name }} · {{ g.group_id }}</option>
              </select>
              <small v-if="problem?.key === 'group'" :id="errorId" class="invalid" role="alert">{{ problem.message }}</small>
            </label>
            <label>{{ tr('bot') }}
              <select v-model="destination.bot_uid" v-bind="fieldAttrs('bot')" :disabled="!destination.group_id" @change="match">
                <option value="" disabled>{{ tr('select') }}</option>
                <option v-if="current" :value="current.bot_uid">{{ botLabel }}</option>
                <option v-else v-for="b in bots" :key="b.bot_uid" :value="b.bot_uid">{{ b.name }} · {{ b.bot_uid }}</option>
              </select>
              <small v-if="problem?.key === 'bot'" :id="errorId" class="invalid" role="alert">{{ problem.message }}</small>
            </label>
          </div>
          <p v-if="rule.strategy !== 'local_only'" class="notice">{{ tr('visibility') }}</p>
        </fieldset>
        <t-button v-if="current && !current.enabled" variant="outline" :disabled="busy || stale" @click="newDestination">{{ tr('changeTarget') }}</t-button>
      </div>
      <fieldset v-show="stage === 2" :disabled="busy || stale" :aria-label="tr('topic')">
        <p>{{ destinationLabel }}</p>
        <small v-if="current">{{ versionLabel }}</small>
        <details v-if="current?.history?.length">
          <summary>{{ tr('versions') }}</summary>
          <t-button v-for="revision in current.history" :key="revision" size="small" variant="text" :disabled="busy || stale"
            @click="inspect(revision)">{{ tr('viewHistory') }} · {{ tr('revision', { revision }) }}</t-button>
          <p v-if="historyFailed" role="alert">{{ tr('failedHistory') }}</p>
          <div v-if="history?.rule" class="notice">
            <strong>{{ tr('revision', { revision: history.revision }) }} · {{ history.rule.name }}</strong>
            <p>{{ history.rule.responsibility }}</p>
            <p>{{ grantLabel(history.rule) }} · {{ tr(history.rule.strategy) }}</p>
            <p>{{ history.rule.scope_ids.map(scopeLabel).join(' / ') }}</p>
            <p v-for="field in historyChanges" :key="field">{{ fieldName(field) }} · {{ describe(history.rule, field) }}</p>
          </div>
        </details>
        <p v-if="current?.enabled" class="notice">{{ tr('keepActive') }}</p>
        <p v-if="otherSources" class="notice">{{ tr(adding ? 'attach' : 'shared', { count: otherSources }) }}</p>
        <p v-if="!scope && current?.rule" class="notice">{{ center('review') }}</p>
        <div class="row">
          <label>{{ tr('name') }}<input v-model="rule.name" v-bind="fieldAttrs('name')">
            <small v-if="problem?.key === 'name'" :id="errorId" class="invalid" role="alert">{{ problem.message }}</small>
          </label>
          <label>{{ tr('short_name') }}<input v-model="rule.short_name" v-bind="fieldAttrs('short_name')">
            <small v-if="problem?.key === 'short_name'" :id="errorId" class="invalid" role="alert">{{ problem.message }}</small>
          </label>
        </div>
        <label>{{ tr('responsibility') }}<textarea v-model="rule.responsibility" v-bind="fieldAttrs('responsibility')" rows="3" :placeholder="tr('responsibilityHint')" />
          <small v-if="problem?.key === 'responsibility'" :id="errorId" class="invalid" role="alert">{{ problem.message }}</small>
        </label>
        <details ref="importer" open>
          <summary>{{ tr('importProfile') }}</summary>
          <OctoExpertImport :disabled="busy || stale" />
          <small>{{ tr('plainProfile') }}</small>
          <label><small>{{ tr('profileHint') }}</small><textarea ref="profileInput" v-model="documentText" :aria-invalid="profileFailed" rows="3" @input="clearSuggestions" /></label>
          <t-button variant="outline" :disabled="busy || stale || !documentText.trim()" @click="previewDocument">{{ tr('previewProfile') }}</t-button>
          <p v-if="profileFailed" class="invalid" role="alert">{{ tr('profileFailed') }}</p>
          <div v-if="suggestions" class="notice profile">
            <p v-if="suggestions.knowledge_date">{{ tr('knowledgeDatePreview', { date: suggestions.knowledge_date }) }}</p>
            <p v-if="plainProfile">{{ tr('plainReview') }}</p>
            <p v-if="unknownSections" class="invalid">{{ tr('ignored') }}</p>
            <div v-for="key in profileKeys" :key="key" class="preview-row">
              <strong>{{ tr(key) }}</strong>
              <span v-if="!profileValue(key)">{{ tr('notFound') }}</span>
              <template v-else-if="fieldValue(key) && fieldValue(key) !== profileValue(key)">
                <div>{{ tr('currentValue') }} · {{ fieldValue(key) }}</div>
                <div>{{ tr('proposal') }} · {{ profileValue(key) }}</div>
                <t-button size="small" variant="outline" :disabled="busy || stale" @click="useSuggestion(key)">
                  {{ tr('applyOne', { field: tr(key) }) }}
                </t-button>
              </template>
              <span v-else>{{ fieldValue(key) ? tr('unchanged') : tr('newValue') }} · {{ profileValue(key) }}</span>
            </div>
            <p><small>{{ tr('fillHint') }}</small></p>
            <t-button variant="outline" :disabled="busy || stale" @click="fillEmpty">{{ tr('fillEmpty') }}</t-button>
          </div>
        </details>
        <details ref="advanced">
          <summary>{{ tr('advanced') }}</summary>
          <div class="row">
            <label>{{ tr('purpose') }}
              <select v-model="rule.purpose" data-field="purpose">
                <option v-if="current?.rule && !current.rule.purpose" value="">{{ tr('legacy') }}</option>
                <option value="consult">{{ tr('consult') }}</option>
                <option value="request">{{ tr('request') }}</option>
              </select>
            </label>
            <label>{{ tr('audience_policy') }}
              <select v-model="rule.audience_policy" data-field="audience_policy" :disabled="!rule.purpose">
                <option value="group">{{ tr('groupAudience') }}</option>
                <option value="strict">{{ tr('strict') }}</option>
              </select>
            </label>
          </div>
          <small>{{ tr('productApproval') }}</small>
          <label v-if="rule.purpose">{{ tr('consult_expired') }}
            <select v-model="rule.consult_expired" data-field="consult_expired">
              <option :value="false">{{ tr('expiredOnly') }}</option>
              <option :value="true">{{ tr('expiredOrMissing') }}</option>
            </select>
            <small>{{ tr('retrievalRequired') }}</small>
          </label>
          <label>{{ tr('strategy') }}
            <select v-model="rule.strategy">
              <option v-for="s in strategies" :key="s" :value="s">{{ tr(s) }}</option>
            </select>
          </label>

          <label>{{ tr('aliases') }}<textarea v-model="lists.aliases" v-bind="fieldAttrs('aliases')" rows="2" :placeholder="tr('lines')" />
            <small v-if="problem?.key === 'aliases'" :id="errorId" class="invalid" role="alert">{{ problem.message }}</small>
          </label>
          <small>{{ tr('aliasHint') }}</small>
          <label>{{ tr('business_context') }}<input v-model="rule.business_context" v-bind="fieldAttrs('business_context')">
            <small v-if="problem?.key === 'business_context'" :id="errorId" class="invalid" role="alert">{{ problem.message }}</small>
          </label>
          <small>{{ tr('contextHint') }}</small>
          <label>{{ tr('exclusions') }}<textarea v-model="lists.exclusions" v-bind="fieldAttrs('exclusions')" rows="1" :placeholder="tr('lines')" />
            <small v-if="problem?.key === 'exclusions'" :id="errorId" class="invalid" role="alert">{{ problem.message }}</small>
          </label>
          <label>{{ tr('answer_exclusions') }}<textarea v-model="lists.answer_exclusions" v-bind="fieldAttrs('answer_exclusions')" rows="2" />
            <small v-if="problem?.key === 'answer_exclusions'" :id="errorId" class="invalid" role="alert">{{ problem.message }}</small>
          </label>
          <small>{{ tr('termsHint') }}</small>
          <label>{{ tr('reuse') }}
            <select v-model="rule.reuse_policy">
              <option value="auto">{{ tr('reuseAuto') }}</option>
              <option value="fresh">{{ tr('fresh') }}</option>
            </select>
          </label>
          <label v-for="key in exampleKeys.slice(1)" :key="key">{{ tr(key) }}<textarea v-model="lists[key]" v-bind="fieldAttrs(key)" rows="2" :placeholder="tr('lines')" />
            <small v-if="problem?.key === key" :id="errorId" class="invalid" role="alert">{{ problem.message }}</small>
          </label>
        </details>
      </fieldset>
    </div>
    <template #footer>
      <div v-if="testing" class="footer">
        <t-button variant="outline" @click="finishTest">{{ tr('back') }}</t-button>
      </div>
      <div v-else-if="decision" class="footer">
        <small v-if="decision === 'enable'" role="status">{{ expired ? tr('expired') : tr('expiry', { time: expiryLabel }) }}</small>
        <t-button variant="outline" :disabled="busy" @click="clearDecision">{{ tr('back') }}</t-button>
        <t-button :theme="decision === 'enable' ? 'primary' : 'danger'" :disabled="busy || !canConfirm" @click="confirmDecision">
          {{ tr(decision === 'enable' ? 'enable' : 'pauseConfirm') }}
        </t-button>
      </div>
      <div v-else class="footer">
        <button v-if="problem?.key && !(scope && problem.key === 'scope_ids')" class="locate" type="button" @click="focusProblem">
          {{ tr('locate') }} · {{ problem.key === 'scope_ids' ? center('scope') : tr(problem.key === 'roles' ? 'source' : problem.key) }}
        </button>
        <small v-else-if="!stale" role="status" :class="{ invalid: !!blocked }">{{ blocked || notice || tr(current?.enabled ? 'keepActive' : 'hint') }}</small>
        <t-button variant="outline" :disabled="busy" @click="close">{{ tr('cancel') }}</t-button>
        <t-button v-if="current?.enabled && current.rule" variant="outline" theme="danger" :disabled="busy || stale" @click="decision = 'pause'">{{ tr('pause') }}</t-button>
        <t-button v-if="stage === 1" :disabled="busy || stale || !!problem" @click="goTo(2)">{{ tr('next') }}</t-button>
        <template v-else>
          <t-button variant="outline" :disabled="busy" @click="goTo(1)">{{ tr('back') }}</t-button>
          <t-button variant="outline" :disabled="!canSave" @click="save(false)">{{ tr('save') }}</t-button>
          <t-button v-if="current?.rule && !dirty && !adding" data-action="simulate" variant="outline"
            :disabled="busy || stale || !!problem" @click="testing = true">{{ center('simulate') }}</t-button>
          <t-button v-if="dirty || adding" :disabled="!canSave" @click="save(true)">{{ tr('saveAndCheck') }}</t-button>
          <t-button v-else :disabled="busy || stale || !current?.rule || !!problem" @click="preflight">{{ tr('check') }}</t-button>
        </template>
      </div>
    </template>
  </t-dialog>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, useId, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import OctoExpertImport from './OctoExpertImport.vue'
import OctoRelaySimulation from './OctoRelaySimulation.vue'
import { changedFields, checkVersion, effectiveRule, grant } from './relayVersion'
import { hasUnknownProfileSections, profilePreviewInput } from './octoExpertPrompt'
import { availableScopes, directoryBots, type AvailableOctoScope, type OctoBotEntry, type OctoScope } from '@/api/octo'
import {
  enableRelay, pauseRelay, preflightRelay, previewRelayProfile, readRelayRule, registerRelay, relayBots, relayTargets, saveRelayRule,
  type RelayBot, type RelayDestination, type RelayMembership, type RelayProfilePreview, type RelayRule, type RelayTarget, type RelayView,
} from '@/api/octoRelay'

const props = defineProps<{ scope?: OctoScope; source?: string; targetId?: string; sources?: OctoScope[] }>()
const emit = defineEmits<{ close: [] }>()
const { t, locale } = useI18n()
const tr = (key: string, params: Record<string, number | string> = {}) => t('octoWorkspace.relay.' + key, params)
const center = (key: string) => t('octoWorkspace.center.' + key)
const roles = ['owner', 'admin', 'member'] as const
const strategies = ['auto', 'local_first', 'product_first', 'joint', 'local_only'] as const
const exampleKeys = ['aliases', 'positive_examples', 'negative_examples'] as const
const emptyRule = (): RelayRule => ({
  purpose: 'consult', audience_policy: 'group', consult_expired: false,
  name: '', short_name: '', responsibility: '', aliases: [], exclusions: [], positive_examples: [], negative_examples: [],
  scope_ids: props.scope ? [props.scope.id] : [], roles: ['owner', 'admin'], strategy: 'auto', business_context: '', reuse_policy: 'auto',
})
const rule = ref(emptyRule())
watch(() => rule.value.purpose, purpose => {
  if (!purpose) {
    rule.value.audience_policy = 'strict'
    rule.value.consult_expired = false
  }
}, { flush: 'sync' })
const lists = ref({ aliases: '', exclusions: '', positive_examples: '', negative_examples: '', answer_exclusions: '' })
const destination = ref<RelayDestination>({ account_id: '', group_id: '', bot_uid: '' })
const targets = ref<RelayTarget[]>([]), current = ref<RelayView | null>(null), selected = ref('')
const connections = ref<OctoBotEntry[]>([]), groups = ref<AvailableOctoScope[]>([]), bots = ref<RelayBot[]>([])
const busy = ref(false), stale = ref(false)
const stage = ref<1 | 2>(1)
const testing = ref(false)
async function finishTest() {
  testing.value = false
  await nextTick()
  const selector = stale.value ? '.relay [role=alert] button' : '[data-action="simulate"]'
  form.value?.closest('.t-dialog')?.querySelector<HTMLElement>(selector)?.focus()
}
function invalidate() {
  stale.value = true
  error.value = tr('conflict')
}
const versionLabel = computed(() => {
  const view = current.value
  if (!view) return ''
  return view.pending && view.active_revision
    ? tr('pendingEdit', { active: view.active_revision, draft: view.revision })
    : tr('revision', { revision: view.revision }) + ' · ' + tr(view.enabled ? 'enabled' : 'disabled')
})
const groupNames = new Map<string, string>(), botNames = new Map<string, string>()
const groupLabel = computed(() => groupNames.get(JSON.stringify([destination.value.account_id, destination.value.group_id])) || destination.value.group_id)
const botLabel = computed(() => botNames.get(JSON.stringify([destination.value.account_id, destination.value.group_id, destination.value.bot_uid])) || destination.value.bot_uid)
const destinationLabel = computed(() => [
  connections.value.find(item => item.account_id === destination.value.account_id)?.name || destination.value.account_id,
  groupLabel.value, botLabel.value,
].join(' → '))
async function goTo(step: 1 | 2) {
  if (busy.value || (step === 2 && (stale.value || targetProblem.value))) return
  stage.value = step
  await nextTick()
  if (!form.value) return
  form.value.scrollTop = 0
  const selector = step === 1 ? 'select:not(:disabled),input:not(:disabled)' : '[data-field="name"]'
  form.value.querySelector<HTMLElement>(selector)?.focus({ preventScroll: true })
}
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
  ...rule.value, consult_expired: !!rule.value.purpose && rule.value.consult_expired === true,
  name: rule.value.name.trim(), short_name: rule.value.short_name?.trim() || undefined, responsibility: rule.value.responsibility.trim().replace(/[\r\n]+/g, ' '),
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
    const seen = new Map<string, number>()
    const lineNumbers = lists.value[key].split(/\r?\n/).flatMap((line, i) => line.trim() ? [i + 1] : [])
    for (const [i, value] of values.entries()) {
      const lower = value.toLowerCase()
      const first = seen.get(lower)
      if (first) return { key, message: tr('duplicate', { line: lineNumbers[i], first }) }
      const unsafe = terms && /密码|密钥|凭据|验证码|手机号|身份证|@|:\/\//u.test(value.normalize('NFKC'))
      if (unsafe || i >= (terms ? 10 : 20) || [...value].length > limit || (terms && [...value].length < 2) ||
          /\p{Cc}/u.test(value) || (key === 'positive_examples' && negative.has(lower))) {
        return { key,
          message: tr('checkField', { field: tr(key) }) + ' ' + tr(unsafe ? 'unsafeItem' : 'invalidItem', { line: i + 1 }) }
      }
      seen.set(lower, lineNumbers[i])
    }
  }
  return undefined
})
const dirty = computed(() => baseline.value !== JSON.stringify(payload.value))
const serverProblem = ref<{ key: string; message: string }>()
const check = (key: string, field = key) => ({ key, message: tr('checkField', { field: tr(field) }) })
const sourceProblem = computed(() => {
  if (!sourceReady.value) return { key: 'scope_ids', message: props.scope ? tr('sourceUnavailable') : center('invalid') }
  if (!payload.value.roles.length) return check('roles', 'source')
})
const targetProblem = computed(() => {
  if (sourceProblem.value) return sourceProblem.value
  const dest = destination.value
  if (!dest.account_id) return check('account')
  if (!dest.group_id) return check('group')
  if (!dest.bot_uid || (!current.value && !bots.value.some(b => b.bot_uid === dest.bot_uid))) return check('bot')
})
const problem = computed(() => {
  if (busy.value || stale.value) return
  if (targetProblem.value || stage.value === 1) return targetProblem.value
  if (serverProblem.value) return serverProblem.value
  const { name, responsibility, business_context } = payload.value
  if (!name) return check('name')
  if (/[【】〔〕[\]{}<>@*~|`]|_bot\b/iu.test(payload.value.short_name || '')) return check('short_name')
  if (!responsibility) return check('responsibility')
  for (const [key, text, limit] of [['name', name, 80], ['short_name', payload.value.short_name || '', 24], ['responsibility', responsibility, 1000], ['business_context', business_context || '', 160]] as const) {
    if ([...text].length > limit || /\p{Cc}/u.test(text)) return { key, message: tr('limit', { field: tr(key), limit }) }
  }
  return listProblem.value
})
const blocked = computed(() => stale.value ? error.value : problem.value?.message)
const form = ref<HTMLElement>()
const advanced = ref<HTMLDetailsElement>()
const profileInput = ref<HTMLTextAreaElement>()
const errorId = useId()
function fieldAttrs(key: string) {
  const invalid = problem.value?.key === key
  return { 'data-field': key, 'aria-invalid': invalid, 'aria-describedby': invalid ? errorId : undefined }
}
async function focusProblem() {
  if (targetProblem.value) await goTo(1)
  await nextTick()
  const field = form.value?.querySelector<HTMLElement>('[data-field][aria-invalid="true"]')
  if (!field) return
  if (advanced.value?.contains(field)) advanced.value.open = true
  const control = field.querySelector<HTMLElement>('input:not([type=hidden]), textarea, select, [tabindex]') || field
  control.focus({ preventScroll: true })
  field.scrollIntoView({ block: 'center' })
}
const canSave = computed(() => !busy.value && !stale.value && !blocked.value && (dirty.value || adding.value))
watch([payload, destination], () => { notice.value = ''; serverProblem.value = undefined }, { deep: true, flush: 'sync' })

// Mounted per scope within the tenant-keyed panel. Do not chain a second request
// after a workspace switch, including registration followed by a rule update.
let active = true
onBeforeUnmount(() => { active = false; clearDecision() })
const visible = ref(false)
let trigger: HTMLElement | null = null
onMounted(() => {
  trigger = document.activeElement instanceof HTMLElement ? document.activeElement : null
  visible.value = true
  reload()
})
async function close() {
  if (busy.value || !visible.value) return
  if (testing.value) return finishTest()
  visible.value = false
  await nextTick()
  if (!active) return
  emit('close')
  await nextTick()
  if (trigger?.isConnected && document.activeElement === document.body) trigger.focus({ preventScroll: true })
}
function same(a: RelayDestination, b: RelayDestination) {
  return a.account_id === b.account_id && a.group_id === b.group_id && a.bot_uid === b.bot_uid
}
const history = ref<RelayView>()
const historyFailed = ref(false)
const historyChanges = computed(() => history.value?.rule && current.value?.rule
  ? changedFields(history.value.rule, current.value.rule).filter(key => !['name', 'responsibility', 'purpose', 'audience_policy', 'strategy', 'scope_ids'].includes(key)) : [])
async function inspect(revision: number) {
  const target = current.value
  if (busy.value || stale.value || !target?.history?.includes(revision) || !Number.isSafeInteger(revision)) return
  busy.value = true
  historyFailed.value = false
  history.value = undefined
  try {
    const { data } = await readRelayRule(target.id, revision)
    if (!active || target !== current.value) return
    if (data.id !== target.id || !same(data, target) || data.revision !== revision || data.enabled || !data.rule) throw new Error()
    checkVersion(data)
    history.value = data
  } catch (e) {
    if (!active) return
    if ([403, 409].includes((e as { status?: number })?.status || 0)) invalidate()
    else historyFailed.value = true
  } finally {
    if (active) busy.value = false
  }
}
function edit(view: RelayView | null) {
  history.value = undefined
  historyFailed.value = false
  if (view) checkVersion(view)
  clearDecision()
  previousProfile.value = undefined
  scopeNames.value.clear()
  const entry = targets.value.find(item => item.id === view?.id)
  if (entry && view) Object.assign(entry, { name: view.rule?.name, revision: view.revision, enabled: view.enabled })
  current.value = view
  resetImport()
  selected.value = view?.id || ''
  destination.value = { account_id: view?.account_id || '', group_id: view?.group_id || '', bot_uid: view?.bot_uid || '' }
  groups.value = []; bots.value = []
  const data = view?.rule
  rule.value = data ? { ...emptyRule(), ...data, ...grant(data), roles: [...data.roles], scope_ids: [...data.scope_ids] } : emptyRule()
  for (const key of ['exclusions', 'answer_exclusions', ...exampleKeys] as const) lists.value[key] = (data?.[key] || []).join('\n')
  baseline.value = JSON.stringify(payload.value)
}
const profileKeys = ['aliases', 'exclusions', 'name', 'short_name', 'responsibility', 'business_context', 'answer_exclusions', 'positive_examples', 'negative_examples'] as const
const importer = ref<HTMLDetailsElement>()
const documentText = ref(''), profileFailed = ref(false)
const suggestions = ref<RelayProfilePreview>()
const plainProfile = ref(false), unknownSections = ref(false)
function clearSuggestions() {
  suggestions.value = undefined
  profileFailed.value = false
}
function resetImport() {
  clearSuggestions()
  documentText.value = ''
  if (importer.value) importer.value.open = !current.value
}
async function previewDocument() {
  if (busy.value || stale.value || !documentText.value.trim()) return
  clearSuggestions()
  busy.value = true
  try {
    const name = bots.value.find(b => b.bot_uid === destination.value.bot_uid)?.name
    const input = profilePreviewInput(documentText.value, rule.value.name.trim() || name || '')
    const { data } = await previewRelayProfile(input.document)
    if (!active) return
    if (!data.draft || data.saved !== false || data.sent !== false ||
        (data.draft.knowledge_date != null && (typeof data.draft.knowledge_date !== 'string' ||
          !/^[0-9]{4}-[0-9]{2}-[0-9]{2}$/.test(data.draft.knowledge_date))) || profileKeys.some(key => {
      const value = data.draft[key]
      if (key === 'name' && input.plain) return typeof value !== 'string'
      if (key === 'name' || key === 'responsibility') return typeof value !== 'string' || !value.trim()
      if (value == null) return false
      return key === 'short_name' || key === 'business_context' ? typeof value !== 'string' : !Array.isArray(value) || value.some(item => typeof item !== 'string')
    })) throw new Error()
    plainProfile.value = input.plain
    unknownSections.value = hasUnknownProfileSections(input.document)
    suggestions.value = data.draft
  } catch {
    if (active) profileFailed.value = true
  } finally {
    if (active) {
      busy.value = false
      if (profileFailed.value) {
        await nextTick()
        profileInput.value?.focus()
      }
    }
  }
}
function profileValue(key: ProfileKey) {
  const value = suggestions.value?.[key]
  return Array.isArray(value) ? value.join('\n') : value || ''
}
type ProfileKey = typeof profileKeys[number]
function fieldValue(key: ProfileKey) {
  return (key === 'name' || key === 'responsibility' || key === 'short_name' || key === 'business_context'
    ? rule.value[key] || '' : lists.value[key]).trim()
}
function useSuggestion(key: ProfileKey) {
  if (!suggestions.value || busy.value || stale.value || !profileValue(key)) return
  if (key === 'name' || key === 'responsibility' || key === 'short_name' || key === 'business_context') {
    rule.value[key] = profileValue(key)
  } else lists.value[key] = profileValue(key)
}
function fillEmpty() {
  if (!suggestions.value || busy.value || stale.value) return
  // Grant fields, recipients and strategy are never copied from a profile.
  for (const key of profileKeys) if (!fieldValue(key)) useSuggestion(key)
  if (importer.value) importer.value.open = false
  if (problem.value) void focusProblem()
  else form.value?.querySelector<HTMLElement>('[data-field="name"]')?.focus()
}
async function run(fn: () => Promise<void>, write = false) {
  if (busy.value) return
  busy.value = true; error.value = ''; notice.value = ''
  try { await fn(); return active }
  catch (e) {
    if (!active) return
    const editingRule = !decision.value
    clearDecision()
    notice.value = ''
    const issue = e as { status?: number; field?: string; code?: string; line?: number }
    if (write && editingRule && issue?.status === 400 && issue.code === 'octo_relay_invalid_field' &&
        issue.field && profileKeys.some(key => key === issue.field)) {
      const key = issue.field
      const detail = key === 'answer_exclusions' || key === 'short_name' || key === 'business_context' ? 'unsafeItem' : 'invalidItem'
      serverProblem.value = { key, message: tr('checkField', { field: tr(key) }) + ' ' + tr(detail, { line: issue.line || 1 }) }
      return
    }
    if (write && issue?.status === 400 && editingRule) {
      serverProblem.value = { key: '', message: tr('rejected') }
      return
    }
    const conflict = issue?.status === 409
    stale.value = true
    error.value = tr(conflict ? 'conflict' : write ? 'uncertain' : 'failed')
  } finally {
    if (active) {
      busy.value = false
      if (serverProblem.value?.key) void focusProblem()
      if (stale.value) void nextTick(() => {
        if (form.value) form.value.scrollTop = 0
      })
    }
  }
}
async function loadTarget(target: RelayTarget) {
  const { data } = await readRelayRule(target.id)
  if (!active) return
  if (data.id !== target.id || !same(data, target)) throw new Error()
  edit(data)
}
// Keep typed text available after a conflict, but never replay access, strategy or confirmation.
function captureProfile() {
  const { name, short_name, responsibility, business_context } = rule.value
  return { name, short_name, responsibility, business_context, lists: { ...lists.value }, document: documentText.value }
}
const previousProfile = ref<ReturnType<typeof captureProfile>>()
function restoreProfile() {
  if (busy.value || stale.value || !previousProfile.value) return
  const { lists: text, document, ...profile } = previousProfile.value
  Object.assign(rule.value, profile)
  lists.value = text
  documentText.value = document
  clearSuggestions()
  previousProfile.value = undefined
}
function reload() {
  const id = selected.value || (!detached && props.targetId)
  const previousDraft = stale.value && (dirty.value || documentText.value) ? captureProfile() : undefined
  const dest = { ...destination.value }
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
    if (!active || !same(dest, destination.value)) return
    connections.value = accounts.filter(b => b.verified && b.connected)
    targets.value = entries.filter(entry => entry.group_id !== props.scope?.group_id)
    const previous = targets.value.find(entry => id ? entry.id === id : same(entry, dest))
    if (id && !previous) throw new Error()
    if (previous) {
      await loadTarget(previous)
      if (active && same(previous, dest)) previousProfile.value = previousDraft
    } else if (dest.account_id) {
      // A single preselected account has no alternative to toggle to. On
      // retry, rebuild both pickers from fresh reads, never replay a write.
      groups.value = []
      bots.value = []
      if (!connections.value.some(b => b.account_id === dest.account_id)) {
        stepBackToTarget()
      } else {
        await fetchGroups()
        if (!active || !same(dest, destination.value)) return
        if (dest.group_id && !groups.value.some(g => g.group_id === dest.group_id)) {
          stepBackToTarget(dest.account_id)
        } else if (dest.group_id) {
          await fetchBots()
          if (!active || !same(dest, destination.value)) return
          if (dest.bot_uid && !bots.value.some(b => b.bot_uid === dest.bot_uid)) {
            stepBackToTarget(dest.account_id, dest.group_id)
          }
        }
      }
    } else {
      if (!previousDraft) edit(null)
      if (connections.value.length === 1) {
        destination.value.account_id = connections.value[0].account_id
        await fetchGroups()
      }
    }
    if (active) stale.value = false
  })
}
let detached = false
function stepBackToTarget(account = '', group = '') {
  detached = true
  history.value = undefined
  historyFailed.value = false
  stage.value = 1
  clearDecision()
  current.value = null
  selected.value = ''
  if (!account) groups.value = []
  if (!group) bots.value = []
  destination.value = { account_id: account, group_id: group, bot_uid: '' }
  // Keep the profile and source document, not the previous recipient's
  // permissions, preflight, strategy or disclosure context.
  clearSuggestions()
  const defaults = emptyRule()
  Object.assign(rule.value, { roles: defaults.roles, scope_ids: defaults.scope_ids, strategy: defaults.strategy,
    ...grant(defaults), reuse_policy: defaults.reuse_policy, business_context: '' })
  baseline.value = ''
  previousProfile.value = undefined
}
function newDestination() {
  if (!current.value || current.value.enabled || busy.value || stale.value) return
  stepBackToTarget()
  if (connections.value.length === 1) {
    destination.value.account_id = connections.value[0].account_id
    loadGroups()
  }
}
function choose() {
  const target = targets.value.find(entry => entry.id === selected.value)
  if (target) {
    const pending = !current.value && (dirty.value || documentText.value) ? captureProfile() : undefined
    void run(async () => {
      await loadTarget(target)
      if (active && pending) previousProfile.value = pending
    })
  } else { edit(null); error.value = '' }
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
  const dest = destination.value
  const account = dest.account_id
  const { data } = await availableScopes(account)
  if (!active || dest !== destination.value || dest.account_id !== account) return
  groups.value = data.filter(g => g.group_id !== props.scope?.group_id && !g.subarea_id)
  for (const g of groups.value) if (g.name) groupNames.set(JSON.stringify([account, g.group_id]), g.name + ' · ' + g.group_id)
}
function loadBots() {
  const dest = destination.value
  dest.bot_uid = ''; bots.value = []
  void run(fetchBots)
}
async function fetchBots() {
  const dest = destination.value
  const { account_id: account, group_id: group } = dest
  const { data } = await relayBots(account, group)
  if (!active || dest !== destination.value || dest.account_id !== account || dest.group_id !== group) return
  bots.value = data
  for (const b of data) if (b.name) botNames.set(JSON.stringify([account, group, b.bot_uid]), b.name + ' · ' + b.bot_uid)
}
async function save(andCheck: boolean) {
  if (stage.value !== 2 || !canSave.value || stale.value || busy.value) return
  const saved = await run(async () => {
    let target = current.value
    const dest = destination.value
    const body = { ...payload.value }
    if (adding.value && props.scope) body.scope_ids = [...body.scope_ids, props.scope.id]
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
    if (!same(data, target) || data.id !== target.id || !data.rule || data.revision !== target.revision + 1 ||
        data.enabled !== target.enabled || (target.enabled && (!data.pending ||
          data.active_revision !== (target.active_revision || target.revision))) ||
        (data.rule.purpose ?? '') !== body.purpose || (data.rule.consult_expired ?? false) !== body.consult_expired ||
        (data.rule.audience_policy ?? 'strict') !== body.audience_policy) throw new Error()
    const original = documentText.value
    edit(data)
    documentText.value = original
    notice.value = tr(data.pending ? 'pendingSaved' : 'saved')
  }, true)
  if (saved && andCheck && active) preflight()
}
const scopeNames = ref(new Map<string, string>())
const decision = ref<'enable' | 'pause' | null>(null)
const decisionPanel = ref<HTMLElement>()
const reviewedRule = computed(() => {
  const target = current.value
  if (decision.value === 'pause') return target?.active_rule || target?.rule
  return target?.rule && effectiveRule(target.rule, preview.value)
})
const changes = computed(() => {
  const view = current.value
  return view?.active_rule && view.pending && reviewedRule.value ? changedFields(view.active_rule, reviewedRule.value) : []
})
type Change = ReturnType<typeof changedFields>[number]
function fieldName(key: Change) {
  if (key === 'scope_ids') return center('scope')
  return tr(key === 'roles' ? 'source' : key === 'reuse_policy' ? 'reuse' : key)
}
function grantLabel(data: RelayRule) {
  return describe(data, 'audience_policy') + ' · ' + describe(data, 'purpose')
}
function describe(data: RelayRule, key: Change): string {
  switch (key) {
    case 'purpose': return tr(data.purpose || 'legacy')
    case 'consult_expired': return tr(data.consult_expired ? 'expiredOrMissing' : 'expiredOnly')
    case 'audience_policy': return tr(data.audience_policy === 'group' ? 'groupAudience' : 'strict')
    case 'scope_ids': return data.scope_ids.map(scopeLabel).join(' / ')
    case 'roles': return data.roles.map(role => tr(role)).join(' / ')
    case 'strategy': return tr(data.strategy)
    case 'reuse_policy': return tr(data.reuse_policy === 'fresh' ? 'fresh' : 'reuseAuto')
    default: {
      const value = data[key]
      return (Array.isArray(value) ? value.join(' / ') : value) || '—'
    }
  }
}
watch(decision, async next => {
  await nextTick()
  if (!active) return
  if (next) decisionPanel.value?.focus({ preventScroll: true })
  else form.value?.querySelector<HTMLElement>(stage.value === 2 ? '[data-field="name"]' : 'select:not(:disabled),input:not(:disabled)')?.focus({ preventScroll: true })
})
const preview = ref<RelayMembership>()
const expired = ref(false)
const expiryLabel = computed(() => new Date((preview.value?.expires_at || 0) * 1000).toLocaleTimeString(locale.value))
const canConfirm = computed(() => !stale.value && (decision.value === 'pause'
  ? current.value?.enabled
  : !!preview.value && !expired.value && !dirty.value && sourceReady.value))
let expiryTimer: number | undefined
function clearDecision() {
  window.clearTimeout(expiryTimer)
  decision.value = null
  preview.value = undefined
  expired.value = false
}
function scopeLabel(id: string) {
  const name = id === props.scope?.id ? props.source : scopeNames.value.get(id) || available.value.get(id)
  return name && name !== id ? name + ' · ' + id : id
}
function confirmDecision() {
  const target = current.value, enabling = decision.value === 'enable', proof = preview.value
  if (!target?.rule || busy.value || !canConfirm.value || (target.enabled === enabling && !(enabling && target.pending))) return
  const confirmed = target.rule
  const unsaved = dirty.value ? captureProfile() : undefined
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
        ...grant(confirmed),
      })).data
    } else {
      data = (await pauseRelay(target.id, target.revision)).data
    }
    if (!active) return
    if (data.enabled !== enabling || data.revision !== target.revision + 1) throw new Error()
    const { data: updated } = await readRelayRule(target.id)
    if (!active) return
    if (!same(updated, target) || updated.id !== target.id || !updated.rule || updated.pending ||
        updated.enabled !== enabling || updated.revision !== data.revision ||
        changedFields(enabling ? effectiveRule(confirmed, proof) : confirmed, updated.rule).length) throw { status: 409 }
    const original = documentText.value
    edit(updated)
    documentText.value = original
    previousProfile.value = unsaved
    notice.value = tr(enabling ? 'activated' : 'paused')
  }, true)
}
function preflight() {
  if (stage.value !== 2 || problem.value) return
  const target = current.value
  if (!target?.rule || dirty.value || adding.value || stale.value || !sourceReady.value) return
  const ids = target.rule.scope_ids
  void run(async () => {
    const { data } = await preflightRelay(target.id, target.revision)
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
    if ((target.enabled && !target.pending) || target.rule?.strategy === 'local_only' || !data.confirmation_token) return
    if (!data.expires_at || !Number.isSafeInteger(data.expires_at)) throw new Error()
    effectiveRule(target.rule!, data)
    const remaining = data.expires_at * 1000 - Date.now()
    expired.value = remaining <= 0
    expiryTimer = window.setTimeout(() => { expired.value = true }, Math.max(0, remaining))
    preview.value = data
    decision.value = 'enable'
  })
}
</script>

<style scoped>
.relay { max-height: min(58vh, calc(100dvh - 280px)); overflow: auto; color: var(--td-text-color-primary); padding-right: 4px; }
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
.step { margin: 0 0 10px; font-weight: 600; color: var(--td-brand-color); }
.preview-row { display: grid; gap: 4px; padding: 6px 0; border-bottom: 1px solid var(--td-component-stroke); }
.preview-row .t-button { justify-self: start; }
.relay { overflow-wrap: anywhere; }
.relay details { margin-top: 10px; }
.footer :deep(.t-button), .relay :deep(.t-button) { max-width: 100%; height: auto; min-height: 32px; white-space: normal; }
.footer :deep(.t-button__text), .relay :deep(.t-button__text) { white-space: normal; overflow-wrap: anywhere; }
.profile { overflow-wrap: anywhere; white-space: pre-wrap; }
details .t-button { margin: 8px 0; }
.invalid, .locate { color: var(--td-error-color); }
.invalid { display: block; margin-top: 4px; }
.locate { margin-right: auto; border: 0; padding: 0; background: none; cursor: pointer; text-decoration: underline; }
.relay [aria-invalid="true"] { outline: 2px solid var(--td-error-color); outline-offset: 2px; }
input[type=checkbox] { accent-color: var(--td-brand-color); }
.roles,.row,.footer { display: flex; align-items: center; gap: 12px; flex-wrap: wrap; }
.row label { flex: 1 1 200px; min-width: 0; }
.footer { justify-content: flex-end; gap: 8px; }
small { color: var(--td-text-color-secondary); font-size: 13px; }
.footer small { margin-right: auto; text-align: left; flex: 1 1 180px; white-space: normal; }
.notice { padding: 8px 12px; background: var(--td-brand-color-light); border-radius: var(--td-radius-default); }
.relay :deep(.t-select__wrap) { margin-top: 8px; }
summary { color: var(--td-brand-color); cursor: pointer; }
@media (max-width: 520px) {
  .footer { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 8px; }
  .footer small, .footer .locate { grid-column: 1 / -1; margin: 0; text-align: start; }
  .footer :deep(.t-button) { width: 100%; margin: 0; padding: 5px 8px; }
}
</style>
