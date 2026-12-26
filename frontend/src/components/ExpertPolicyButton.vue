<template>
  <template v-if="available">
    <t-button theme="primary" variant="text" :disabled="disabled" aria-haspopup="dialog" :aria-expanded="open" @click="reload">
      {{ tr(kind === 'agent' ? 'configure' : 'access') }} ›
    </t-button>
    <p v-if="internalMode" class="policy-summary" role="status">
      <template v-if="saved && !failed && !loading">
        {{ tr('configuration') }} · {{ tr(saved.mode) }}
        <template v-if="saved.mode !== 'disabled'"> · {{ tr(strategyKey(saved.strategy)) }}</template>
        <br>{{ tr(collaborationSummary(internalMode, saved)) }}
        <template v-if="internalMode !== savedMode"><br>{{ tr('pendingMode') }}</template>
      </template>
      <template v-else>{{ tr('unconfirmed') }}</template>
    </p>
    <!-- TDesign registers Escape on the visible transition, not the initial mount. -->
    <t-dialog :visible="open" destroy-on-close attach="body" width="min(520px, 94vw)" :header="tr('access')"
      :close-on-overlay-click="false" :close-on-esc-keydown="!saving" :close-btn="!saving"
      :cancel-btn="{ disabled: saving }" :confirm-btn="{ content: tr('save'), disabled: !canSave }"
      :confirm-loading="saving" @confirm="save" @close="close">
      <div v-if="open" class="expert-policy" data-assistant-redact>
        <strong>{{ label || ownerId }}</strong>
        <p>{{ tr(kind === 'agent' ? 'agentHint' : 'scopeHint') }}</p>
        <t-alert v-if="superseded" theme="warning" role="status">{{ tr('superseded') }}</t-alert>
        <t-alert v-if="failed" theme="error" role="alert">
          {{ tr('failed') }}
          <t-button size="small" variant="text" :disabled="loading" @click="reload">{{ tr('reload') }}</t-button>
        </t-alert>
        <t-loading v-if="loading" />
        <template v-if="draft">
          <t-radio-group v-model="draft.mode" :disabled="loading || saving || failed">
            <t-radio v-for="mode in modes" :key="mode" :value="mode">{{ tr(mode) }}</t-radio>
          </t-radio-group>
          <template v-if="draft.mode === 'selected'">
            <t-select v-model="draft.target_ids" :status="draft.target_ids.length ? undefined : 'error'"
              :tips="draft.target_ids.length ? '' : tr('choose')" multiple filterable :min-collapsed-num="3"
              :disabled="loading || saving || failed" :placeholder="tr('choose')" :options="choices" :max="500" />
            <p v-if="!choices.length">{{ tr('empty') }}</p>
          </template>
          <template v-if="kind === 'agent' && draft.mode !== 'disabled'">
            <strong>{{ tr('strategy') }}</strong>
            <t-select v-model="draft.strategy" :disabled="loading || saving || failed">
              <t-option v-for="key in strategies" :key="key" :value="key" :label="tr(strategyKey(key))" />
            </t-select>
          </template>
          <p v-if="draft.mode !== 'disabled' && draft.strategy === 'local_only'">{{ tr('localRestriction') }}</p>
          <p v-if="internalMode && proposed && !failed" class="draft-summary" role="status">
            {{ t('octoWorkspace.center.localPreview') }}<br>
            {{ tr(collaborationSummary(internalMode, proposed, true)) }}
          </p>
          <p v-if="proposed && !loading && !failed && proposed.mode !== 'disabled' && proposed.strategy !== 'local_only'"
            class="catalog-preview" role="status">
            {{ t('agentEditor.experts.catalog', { count: candidateCount }) }}
          </p>
          <p>{{ tr('boundary') }}</p>
        </template>
      </div>
    </t-dialog>
  </template>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { MessagePlugin } from 'tdesign-vue-next'
import {
  readExpertPolicy, saveExpertPolicy, type ExpertPolicy, type LegacyExpertStrategy, type PolicyOwner,
} from '@/api/expertPolicy'
import { relayTargets, type RelayTarget } from '@/api/octoRelay'
import type { CollaborationMode } from '@/api/chat/collaboration'
import {
  availablePolicyTargets, checkedPolicy, collaborationSummary, matchingPolicy, normalizeExpertStrategy, policyPayload,
  policyModes as modes, policyStrategies as strategies,
} from '@/utils/collaborationSummary'
import { useAuthStore } from '@/stores/auth'
import { useDeploymentCapabilitiesStore } from '@/stores/deploymentCapabilities'

const emit = defineEmits<{ saved: [] }>()
const props = defineProps<{ kind: PolicyOwner; ownerId: string; tenantId: string; label: string; disabled?: boolean; internalMode?: CollaborationMode; savedMode?: CollaborationMode }>()
const { t } = useI18n()
const tr = (key: string) => t('agentEditor.experts.' + key)
const strategyKey = (strategy: LegacyExpertStrategy) => {
  const normalized = normalizeExpertStrategy(strategy)
  return normalized === 'inherit' ? 'defaultStrategy' : normalized
}
const auth = useAuthStore()
const capabilities = useDeploymentCapabilitiesStore()
const available = computed(() => !!props.ownerId && !!props.tenantId && String(auth.effectiveTenantId || '') === props.tenantId
  && auth.hasRole('admin') && capabilities.isSupported('integrations.im'))
const open = ref(false), saving = ref(false), failed = ref(false)
const draft = ref<ExpertPolicy>()
const saved = ref<ExpertPolicy>()
const loading = ref(false), superseded = ref(false)
const targets = ref<RelayTarget[]>([])
let epoch = 0
let trigger: HTMLElement | null = null
watch(open, visible => {
  if (visible) {
    trigger = document.activeElement instanceof HTMLElement ? document.activeElement : null
    return
  }
  const previous = trigger
  const version = epoch
  trigger = null
  void nextTick(() => {
    if (epoch === version && !open.value && available.value && previous?.isConnected &&
        document.activeElement === document.body) previous.focus({ preventScroll: true })
  })
}, { flush: 'sync' })

const choices = computed(() => {
  const options = targets.value.map(row => {
    const duplicate = row.name && targets.value.some(other => other.id !== row.id && other.name === row.name && other.group_id === row.group_id)
    const name = row.name && !duplicate ? row.name : row.bot_uid
    const status = !row.enabled ? tr('paused')
      : props.kind === 'scope' && !row.scope_ids?.includes(props.ownerId) ? tr('unlinked') : ''
    return { value: row.id, label: [name, row.group_id, status].filter(Boolean).join(' / ') }
  })
  for (const [index, id] of (draft.value?.target_ids ?? []).entries()) {
    if (!options.some(item => item.value === id)) options.push({ value: id, label: tr('unlinked') + ' ' + (index + 1) })
  }
  return options
})

const proposed = computed(() => draft.value && policyPayload(props.kind, draft.value))
const candidateCount = computed(() => proposed.value
  ? availablePolicyTargets(proposed.value, targets.value, props.kind === 'scope' ? props.ownerId : undefined)
  : 0)
const canSave = computed(() => available.value && !props.disabled && !loading.value && !failed.value && !saving.value
  && !!saved.value && !!proposed.value && (proposed.value.mode !== 'selected' || proposed.value.target_ids.length > 0)
  && !matchingPolicy(proposed.value, saved.value))

function clear() {
  epoch++
  open.value = loading.value = saving.value = failed.value = superseded.value = false
  draft.value = undefined
  targets.value = []
}
function close() {
  if (saving.value) return
  if (failed.value || loading.value) saved.value = undefined
  clear()
}
async function readCurrent() {
  const { kind, ownerId } = props
  return checkedPolicy(kind, await readExpertPolicy(kind, ownerId))
}
watch([available, () => props.kind, () => props.ownerId, () => props.tenantId, () => props.disabled,
  () => !!props.internalMode, () => auth.user?.id, () => auth.currentTenantRole], () => {
  trigger = null
  clear()
  saved.value = undefined
  if (!available.value || props.disabled || props.kind !== 'agent' || !props.internalMode) return
  const request = epoch
  void readCurrent().then(policy => {
    if (request === epoch) saved.value = policy
  }).catch(() => { /* A failed read must never imply permission. */ })
}, { immediate: true, flush: 'sync' })
onBeforeUnmount(() => { trigger = null; clear() })

async function reload() {
  if (loading.value || saving.value || !available.value || props.disabled) return
  const retry = failed.value ? draft.value : undefined
  const previous = saved.value
  if (!retry) clear()
  else epoch++
  const request = epoch
  open.value = loading.value = true
  superseded.value = false
  try {
    const current = await readCurrent()
    if (request !== epoch) return
    const rows: RelayTarget[] = []
    const seen = new Set<string>()
    for (;;) {
      const page = await relayTargets(rows.length)
      if (request !== epoch) return
      if (!page.success || !Array.isArray(page.data) || page.data.length > 100) throw new Error()
      for (const row of page.data) {
        if (!row.id || seen.has(row.id) || typeof row.enabled !== 'boolean' ||
          (row.scope_ids !== undefined && !Array.isArray(row.scope_ids))) throw new Error()
        seen.add(row.id)
        rows.push(row)
      }
      if (page.data.length < 100) break
    }
    targets.value = rows
    // Do not replay a draft after a new revocation or a protocol change.
    superseded.value = !!retry && (!previous || !matchingPolicy(previous, current))
    draft.value = retry && !superseded.value ? retry : policyPayload(props.kind, current)
    saved.value = current
    failed.value = false
  } catch {
    if (request === epoch) failed.value = true
  } finally {
    if (request === epoch) loading.value = false
  }
}

async function save() {
  if (!canSave.value || !proposed.value) return
  const request = epoch
  const body = proposed.value
  saving.value = true
  superseded.value = false
  try {
    const response = await saveExpertPolicy(props.kind, props.ownerId, body)
    if (request !== epoch) return
    const accepted = checkedPolicy(props.kind, response)
    const expected = { ...body, revision: body.revision + 1 }
    // Older PUT handlers may omit the flag. The GET readback must include it
    // when the original read advertised support for independent switches.
    if (!matchingPolicy({ ...expected, external_enabled: accepted.external_enabled }, accepted)) throw new Error()
    const current = await readCurrent()
    if (request !== epoch) return
    if (!matchingPolicy(expected, current)) throw new Error()
    saved.value = current
    clear()
    emit('saved')
    MessagePlugin.success(tr('saved'))
  } catch {
    if (request === epoch) {
      failed.value = true
      saving.value = false
    }
  }
}
</script>

<style scoped>
.policy-summary { margin: 4px 0 0; color: var(--td-text-color-secondary); font-size: 13px; line-height: 1.5; overflow-wrap: anywhere; }
.expert-policy {
  display: grid; gap: 14px; min-width: 0;
  grid-template-columns: minmax(0, 1fr);
  max-height: 58vh; overflow-y: auto; overflow-wrap: anywhere;
  padding: 2px;
}
.expert-policy p { margin: 0; color: var(--td-text-color-secondary); }
.expert-policy :deep(.t-radio-group) { display: flex; flex-wrap: wrap; row-gap: 6px; }
.expert-policy :deep(.t-radio) { white-space: normal; height: auto; }
</style>
