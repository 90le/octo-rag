<template>
  <template v-if="available">
    <t-button theme="primary" variant="text" :disabled="disabled" @click="reload">
      {{ tr(kind === 'agent' ? 'configure' : 'access') }} ›
    </t-button>
    <t-dialog v-if="open" visible attach="body" width="min(520px, 94vw)" :header="tr('access')"
      :close-on-overlay-click="false" :close-on-esc-keydown="!saving" :close-btn="!saving"
      :cancel-btn="{ disabled: saving }" :confirm-btn="{ content: tr('save'), disabled: !canSave }"
      :confirm-loading="saving" @confirm="save" @close="close">
      <div class="expert-policy">
        <strong>{{ label || ownerId }}</strong>
        <p>{{ tr(kind === 'agent' ? 'agentHint' : 'scopeHint') }}</p>
        <t-alert v-if="failed" theme="error" role="alert">
          {{ tr('failed') }}
          <t-button size="small" variant="text" @click="reload">{{ tr('reload') }}</t-button>
        </t-alert>
        <t-loading v-else-if="!draft" />
        <template v-else>
          <t-radio-group v-model="draft.mode" :disabled="saving">
            <t-radio v-for="mode in modes" :key="mode" :value="mode">{{ tr(mode) }}</t-radio>
          </t-radio-group>
          <template v-if="draft.mode === 'selected'">
            <t-select v-model="draft.target_ids" multiple filterable :min-collapsed-num="3"
              :disabled="saving" :placeholder="tr('choose')" :options="choices" :max="500" />
            <p v-if="!choices.length">{{ tr('empty') }}</p>
          </template>
          <template v-if="kind === 'agent' && draft.mode !== 'disabled'">
            <strong>{{ tr('strategy') }}</strong>
            <t-select v-model="draft.strategy" :disabled="saving">
              <t-option v-for="key in strategies" :key="key" :value="key" :label="tr(key === 'inherit' ? 'defaultStrategy' : key)" />
            </t-select>
          </template>
          <p>{{ tr('boundary') }}</p>
        </template>
      </div>
    </t-dialog>
  </template>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { MessagePlugin } from 'tdesign-vue-next'
import { readExpertPolicy, saveExpertPolicy, type ExpertPolicy, type PolicyOwner } from '@/api/expertPolicy'
import { relayTargets, type RelayTarget } from '@/api/octoRelay'
import { useAuthStore } from '@/stores/auth'
import { useDeploymentCapabilitiesStore } from '@/stores/deploymentCapabilities'

const props = defineProps<{ kind: PolicyOwner; ownerId: string; tenantId: string; label: string; disabled?: boolean }>()
const emit = defineEmits<{ saved: [policy: ExpertPolicy] }>()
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
const original = ref('')
const targets = ref<RelayTarget[]>([])
let epoch = 0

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
watch([available, () => props.kind, () => props.ownerId, () => props.tenantId, () => props.disabled], clear, { flush: 'sync' })
onBeforeUnmount(clear)

async function reload() {
  if (saving.value || !available.value || props.disabled) return
  clear()
  const request = epoch
  open.value = true
  try {
    const { data } = await readExpertPolicy(props.kind, props.ownerId)
    if (request !== epoch) return
    const rows: RelayTarget[] = []
    for (;;) {
      const page = await relayTargets(rows.length)
      if (request !== epoch) return
      rows.push(...page.data)
      if (page.data.length < 100) break
    }
    targets.value = rows
    original.value = JSON.stringify(payload(data))
    draft.value = payload(data)
  } catch {
    if (request === epoch) failed.value = true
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
    clear()
    emit('saved', data)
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
.expert-policy { display: grid; gap: 14px; min-width: 0; }
.expert-policy p { margin: 0; color: var(--td-text-color-secondary); }
.expert-policy :deep(.t-radio-group) { display: flex; flex-wrap: wrap; row-gap: 6px; }
</style>
