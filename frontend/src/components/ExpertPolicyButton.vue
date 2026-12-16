<template>
  <template v-if="available">
    <t-button theme="primary" variant="text" :disabled="disabled" @click="reload">
      {{ tr(kind === 'agent' ? 'configure' : 'access') }} ›
    </t-button>
    <p v-if="internalMode" class="policy-summary" role="status">
      <template v-if="saved">
        {{ tr(saved.mode) }} · {{ tr(saved.strategy === 'inherit' ? 'defaultStrategy' : saved.strategy) }}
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
      <div v-if="open" class="expert-policy">
        <strong>{{ label || ownerId }}</strong>
        <p>{{ tr(kind === 'agent' ? 'agentHint' : 'scopeHint') }}</p>
        <t-alert v-if="failed" theme="error" role="alert">
          {{ tr('failed') }}
          <t-button size="small" variant="text" @click="reload">{{ tr('reload') }}</t-button>
        </t-alert>
        <t-loading v-if="!draft && !failed" />
        <template v-if="draft">
          <t-radio-group v-model="draft.mode" :disabled="saving || failed">
            <t-radio v-for="mode in modes" :key="mode" :value="mode">{{ tr(mode) }}</t-radio>
          </t-radio-group>
          <template v-if="draft.mode === 'selected'">
            <t-select v-model="draft.target_ids" :status="draft.target_ids.length ? undefined : 'error'"
              :tips="draft.target_ids.length ? '' : tr('choose')" multiple filterable :min-collapsed-num="3"
              :disabled="saving || failed" :placeholder="tr('choose')" :options="choices" :max="500" />
            <p v-if="!choices.length">{{ tr('empty') }}</p>
          </template>
          <template v-if="kind === 'agent' && draft.mode !== 'disabled'">
            <strong>{{ tr('strategy') }}</strong>
            <t-select v-model="draft.strategy" :disabled="saving || failed">
              <t-option v-for="key in strategies" :key="key" :value="key" :label="tr(key === 'inherit' ? 'defaultStrategy' : key)" />
            </t-select>
          </template>
          <p v-if="internalMode && !failed" class="draft-summary" role="status">
            {{ t('octoWorkspace.center.localPreview') }}<br>
            {{ tr(collaborationSummary(internalMode, draft)) }}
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
import { readExpertPolicy, saveExpertPolicy, type ExpertPolicy, type PolicyOwner } from '@/api/expertPolicy'
import { relayTargets, type RelayTarget } from '@/api/octoRelay'
import type { CollaborationMode } from '@/api/chat/collaboration'
import { collaborationSummary } from '@/utils/collaborationSummary'
import { useAuthStore } from '@/stores/auth'
import { useDeploymentCapabilitiesStore } from '@/stores/deploymentCapabilities'

const props = defineProps<{ kind: PolicyOwner; ownerId: string; tenantId: string; label: string; disabled?: boolean; internalMode?: CollaborationMode; savedMode?: CollaborationMode }>()
const { t } = useI18n()
const tr = (key: string) => t('agentEditor.experts.' + key)
const auth = useAuthStore()
const capabilities = useDeploymentCapabilitiesStore()
const available = computed(() => !!props.ownerId && !!props.tenantId && String(auth.effectiveTenantId || '') === props.tenantId
  && auth.hasRole('admin') && capabilities.isSupported('integrations.im'))
const modes = ['inherit', 'selected', 'disabled'] as const
const strategies = ['inherit', 'auto', 'local_first', 'joint', 'explicit', 'local_only'] as const
const open = ref(false), saving = ref(false), failed = ref(false)
const draft = ref<ExpertPolicy>()
const saved = ref<ExpertPolicy>()
const original = ref('')
const targets = ref<RelayTarget[]>([])
let epoch = 0
let trigger: HTMLElement | null = null
watch(open, visible => {
  if (visible) {
    trigger = document.activeElement instanceof HTMLElement ? document.activeElement : null
    return
  }
  const previous = trigger
  trigger = null
  void nextTick(() => {
    if (!open.value && previous?.isConnected && document.activeElement === document.body) previous.focus({ preventScroll: true })
  })
}, { flush: 'sync' })

const choices = computed(() => {
  const options = targets.value.map(row => {
    const name = row.name ? row.name + ' · ' + row.bot_uid : row.bot_uid
    const status = !row.enabled ? tr('paused')
      : props.kind === 'scope' && !row.scope_ids?.includes(props.ownerId) ? tr('unlinked') : ''
    return { value: row.id, label: [name, row.group_id, status].filter(Boolean).join(' / ') }
  })
  for (const id of draft.value?.target_ids ?? []) {
    if (!options.some(item => item.value === id)) options.push({ value: id, label: id + ' / ' + tr('unlinked') })
  }
  return options
})

function payload(policy: ExpertPolicy): ExpertPolicy {
  return {
    revision: policy.revision, mode: policy.mode,
    target_ids: policy.mode === 'selected' ? [...policy.target_ids].sort() : [],
    strategy: props.kind === 'scope' || policy.mode === 'disabled' ? 'inherit' : policy.strategy,
  }
}
const canSave = computed(() => available.value && !props.disabled && !failed.value && !saving.value && !!draft.value
  && (draft.value.mode !== 'selected' || draft.value.target_ids.length > 0)
  && JSON.stringify(payload(draft.value)) !== original.value)

function clear() {
  epoch++
  open.value = saving.value = failed.value = false
  draft.value = undefined
  targets.value = []
  original.value = ''
}
function close() { if (!saving.value) clear() }
watch([available, () => props.kind, () => props.ownerId, () => props.tenantId, () => props.disabled,
  () => !!props.internalMode], () => {
  clear()
  saved.value = undefined
  if (!available.value || props.disabled || props.kind !== 'agent' || !props.internalMode) return
  const request = epoch
  void readExpertPolicy(props.kind, props.ownerId).then(({ data }) => {
    if (request === epoch) saved.value = payload(data)
  }).catch(() => { /* Do not imply permission when the policy cannot be read. */ })
}, { immediate: true, flush: 'sync' })
onBeforeUnmount(clear)

async function reload() {
  if (saving.value || !available.value || props.disabled) return
  const retry = failed.value ? draft.value : undefined
  saved.value = undefined
  const previous = original.value
  if (!retry) clear()
  else epoch++
  const request = epoch
  open.value = true
  try {
    const { data } = await readExpertPolicy(props.kind, props.ownerId)
    if (request !== epoch) return
    saved.value = payload(data)
    const rows: RelayTarget[] = []
    for (;;) {
      const page = await relayTargets(rows.length)
      if (request !== epoch) return
      rows.push(...page.data)
      if (page.data.length < 100) break
    }
    targets.value = rows
    original.value = JSON.stringify(payload(data))
    // Do not reapply stale grants over a newer policy.
    draft.value = previous === original.value && retry ? retry : payload(data)
    failed.value = false
  } catch {
    if (request === epoch) {
      saved.value = undefined
      failed.value = true
    }
  }
}

async function save() {
  if (!canSave.value || !draft.value) return
  const request = epoch
  saving.value = true
  try {
    const body = payload(draft.value)
    const { data } = await saveExpertPolicy(props.kind, props.ownerId, body)
    if (request !== epoch) return
    if (data.revision !== body.revision + 1 || JSON.stringify(payload(data)) !== JSON.stringify({ ...body, revision: data.revision })) {
      throw new Error()
    }
    saved.value = payload(data)
    clear()
    MessagePlugin.success(tr('saved'))
  } catch {
    if (request === epoch) {
      saved.value = undefined
      failed.value = true
      saving.value = false
    }
  }
}
</script>

<style scoped>
.policy-summary { margin: 4px 0 0; color: var(--td-text-color-secondary); font-size: 13px; line-height: 1.5; }
.expert-policy { display: grid; gap: 14px; min-width: 0; }
.expert-policy p { margin: 0; color: var(--td-text-color-secondary); }
.expert-policy :deep(.t-radio-group) { display: flex; flex-wrap: wrap; row-gap: 6px; }
</style>
