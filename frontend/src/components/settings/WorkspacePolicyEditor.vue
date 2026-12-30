<template>
  <div v-if="allowed" class="setting-row persistence-entry">
    <div class="setting-info">
      <span class="setting-label">{{ label }}</span>
      <p class="desc">{{ tr(configId ? 'namedDescription' : 'description') }}</p>
      <div v-if="summary" class="policy-summary">
        <t-tag v-for="channel in channels" :key="channel" size="small" variant="light"
          :theme="summary[channel].allowed_by_settings ? 'success' : 'default'">
          {{ tr(channel) }} {{ tr(summary[channel].allowed_by_settings ? 'allowed' : 'off') }}
        </t-tag>
        <span>{{ tr('summary', {
          days: summary.web.limits.idle_days, versions: summary.web.limits.versions,
          file: formatBytesHuman(summary.web.limits.file_bytes),
        }) }}</span>
      </div>
    </div>
    <t-button variant="outline" type="button" @click="open">{{ tr('edit') }}</t-button>

    <t-dialog v-model:visible="visible" :header="label" width="min(960px, 96vw)"
      :close-on-overlay-click="false" :close-on-esc-keydown="!busy" :close-btn="!busy"
      :footer="false" destroy-on-close>
      <div class="policy-editor">
        <div class="policy-body">
          <p>{{ tr('notice') }}</p>
          <p v-if="configId">{{ tr('separate') }}</p>
          <template v-if="stored">
            <p>{{ tr('revision') }} {{ stored.revision }} · {{ tr('backendInfo') }} {{ stored.backend || tr('workspace') }}</p>
            <section>
              <h4>{{ tr('permissions') }}</h4>
              <div class="field-grid flags">
                <div v-for="key in flagFields" :key="key" class="field">
                  <span>{{ tr(key) }}</span>
                  <t-select v-model="draft[key]" :data-setting="key" v-input-label="tr(key)"
                    :disabled="busy || stale" :placeholder="tr('inherit')">
                    <t-option value="" :label="tr('inherit')" />
                    <t-option value="true" :label="tr('on')" />
                    <t-option value="false" :label="tr('off')" />
                  </t-select>
                </div>
              </div>
            </section>
            <section>
              <h4>{{ tr('quotas') }}</h4>
              <div class="field-grid">
                <div v-for="key in byteLimits" :key="key" class="field">
                  <span>{{ tr(key) }}</span>
                  <div class="quota-input">
                    <t-input v-model="quotas[key].amount" inputmode="numeric" :data-setting="key"
                      v-input-label="tr(key)" :disabled="busy || stale" :placeholder="tr('inherit')"
                      :status="draft[key] === '-1' ? 'error' : 'default'" />
                    <t-select v-model="quotas[key].unit" :data-setting="key + '_unit'"
                      v-input-label="tr(key) + ' ' + tr('unit')" :disabled="busy || stale">
                      <t-option v-for="unit in ['GiB', 'MiB', 'B']" :key="unit" :value="unit" :label="unit" />
                    </t-select>
                  </div>
                </div>
              </div>
            </section>
            <section>
              <h4>{{ tr('retention') }}</h4>
              <div class="field-grid">
                <label v-for="key in retentionLimits" :key="key" class="field">
                  {{ tr(key) }}
                  <t-input v-model="draft[key]" v-input-label="tr(key)" inputmode="numeric" :data-setting="key"
                    :disabled="busy || stale" :placeholder="tr('inherit')" :suffix="suffix(key)" />
                </label>
              </div>
            </section>
            <section>
              <label class="field">
                {{ tr('reason') }}
                <t-input v-model="reason" v-input-label="tr('reason')" :maxlength="120" data-setting="reason" :disabled="busy || stale" />
              </label>
              <div class="presets">
                <t-tag v-for="preset in ['enableReason', 'quotaReason', 'retentionReason']" :key="preset"
                  variant="light-outline" shape="round" role="button" :tabindex="busy || stale ? -1 : 0"
                  :aria-disabled="busy || stale" @click="fillReason(preset)" @keydown.enter.prevent="fillReason(preset)"
                  @keydown.space.prevent="fillReason(preset)">{{ tr(preset) }}</t-tag>
              </div>
            </section>
            <section v-if="effective" ref="previewSection" aria-live="polite">
              <h4>{{ tr(proposal ? 'proposed' : 'active') }}</h4>
              <div class="channel-grid">
                <article v-for="channel in channels" :key="channel" class="channel-card">
                  <header>
                    <strong>{{ tr(channel) }}</strong>
                    <t-tag size="small" variant="light"
                      :theme="effective.preview[channel].allowed_by_settings ? 'success' : 'default'">
                      {{ tr(effective.preview[channel].allowed_by_settings ? 'allowed' : 'off') }}
                    </t-tag>
                  </header>
                  <p v-if="effective.preview[channel].denied_by">
                    {{ tr('deniedBy', { source: tr(effective.preview[channel].denied_by!) }) }}
                  </p>
                  <p>{{ tr('personal_cleanup') }} {{ tr(effective.preview[channel].personal_cleanup ? 'on' : 'off') }}
                    · {{ tr('restore_history') }} {{ tr(effective.preview[channel].restore_history ? 'on' : 'off') }}</p>
                  <dl>
                    <div v-for="{ key, before, after, from, to } in previewLimits(channel)" :key="key">
                      <dt>{{ tr(key) }}</dt>
                      <dd :class="{ changed: before !== after }">
                        <span v-if="before !== after" :title="exactBytes(key, before)">{{ from }} → </span>
                        <span :title="exactBytes(key, after)">{{ to }}</span>
                      </dd>
                      <dd><t-tag size="small" variant="light">{{ tr(effective.preview[channel].sources[key]) }}</t-tag></dd>
                    </div>
                  </dl>
                  <p v-if="channel === 'im'" class="hard-caps">{{ tr('hardCaps', hardCaps) }}</p>
                </article>
              </div>
              <p>{{ tr('impact') }}</p>
              <t-checkbox v-if="proposal?.shorter_retention" v-model="confirmed" :disabled="busy"
                data-setting="confirm_shorter_retention">{{ tr('shorter') }}</t-checkbox>
            </section>
          </template>
        </div>
        <t-alert v-if="error" theme="error" role="alert" :message="error" />
        <div class="buttons">
          <span v-if="!canPreview && !proposal && stored && !busy && !stale" role="status">
            {{ tr(!delta ? 'invalid' : !Object.keys(delta).length ? 'noChanges' : 'missingReason') }}
          </span>
          <t-button variant="outline" type="button" :disabled="busy" @click="visible = false">{{ t('common.cancel') }}</t-button>
          <t-button variant="outline" type="button" :disabled="busy" @click="open">{{ t('common.refresh') }}</t-button>
          <t-button v-if="!proposal" type="button" :loading="busy" :disabled="!canPreview" @click="submit(false)">{{ tr('check') }}</t-button>
          <t-button v-else type="button" :loading="busy" :disabled="!canSave" @click="submit(true)">{{ t('common.save') }}</t-button>
        </div>
      </div>
    </t-dialog>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch, type DirectiveBinding } from 'vue'
import { useI18n } from 'vue-i18n'
import { MessagePlugin } from 'tdesign-vue-next'
import { useAuthStore } from '@/stores/auth'
import { get, patch, post } from '@/utils/request'
import {
  byteLimits, retentionLimits, limits, changes, policyURL, toDraft, samePolicyScope, policyFailure,
  bytesStringToUnitInput, unitInputToBytesString, formatBytesHuman, formatBytesPair, IM_WORKSPACE_HARD_CAPS,
  type Draft, type PolicyView,
} from './workspacePolicy'

const props = defineProps<{ configId?: string }>()
const auth = useAuthStore()
const { t } = useI18n()
const tr = (key: string, params: Record<string, string | number> = {}) => t('settings.sandbox.persistence.' + key, params)
const label = computed(() => tr(props.configId ? 'named' : 'title'))
const allowed = computed(() => !!auth.effectiveTenantId && !!auth.currentUserId && auth.hasRole('admin'))
const channels = ['web', 'im'] as const
const flagFields = ['enabled', 'web', 'im', 'personal_cleanup', 'restore_history'] as const
const hardCaps = Object.fromEntries(Object.entries(IM_WORKSPACE_HARD_CAPS).map(([key, bytes]) => [key, formatBytesHuman(bytes)]))
const suffix = (key: string) => tr(key === 'versions' ? 'versionUnit' : 'days')
const exactBytes = (key: string, value: number) => key.endsWith('_bytes') ? value + ' B' : undefined

// TDesign 1.19.2 leaves arbitrary attributes on the wrapper. Reapply on locale changes too.
function vInputLabel(wrapper: HTMLElement, { value }: DirectiveBinding<string>) {
  const input = wrapper.getElementsByTagName('input')[0]
  if (!input) return
  input.setAttribute('aria-label', value)
  if (wrapper.inputMode === 'numeric') input.inputMode = 'numeric'
}

function quotaInputs(values: Draft) {
  return Object.fromEntries(byteLimits.map(key => [key, bytesStringToUnitInput(values[key], key)]))
}

const summary = ref<PolicyView['preview']>()
const previewSection = ref<HTMLElement>()
const stored = ref<PolicyView>()
const proposal = ref<PolicyView>()
const draft = ref(toDraft({}))
const quotas = ref(quotaInputs(draft.value))
const reason = ref('')
const error = ref('')
const stale = ref(false)
const confirmed = ref(false)
const busy = ref(false)
const visible = ref(false)
const effective = computed(() => proposal.value || stored.value)
function previewLimits(channel: typeof channels[number]) {
  const saved = stored.value?.preview[channel].limits
  const current = effective.value?.preview[channel].limits
  if (!saved || !current) return []
  return limits.map(key => {
    const before = saved[key]
    const after = current[key]
    const [from, to] = key.endsWith('_bytes')
      ? formatBytesPair(before, after)
      : [before + ' ' + suffix(key), after + ' ' + suffix(key)]
    return { key, before, after, from, to }
  })
}

const delta = computed(() => {
  const settings = props.configId ? stored.value?.override : stored.value?.defaults
  return changes(toDraft(settings || {}), draft.value)
})
const canPreview = computed(() => !!stored.value && !!delta.value && Object.keys(delta.value).length > 0 &&
  !!reason.value.trim() && !stale.value && !busy.value)
const canSave = computed(() => canPreview.value && !!proposal.value?.preview_token && (!proposal.value.shorter_retention || confirmed.value))
function fillReason(key: string) {
  if (!busy.value && !stale.value) reason.value = tr(key)
}

let generation = 0
function reset() {
  generation++
  summary.value = undefined
  busy.value = stale.value = visible.value = confirmed.value = false
  proposal.value = stored.value = undefined
  reason.value = error.value = ''
  setDraft(toDraft({}))
}
function identityChanged(event: StorageEvent) {
  if (event.key === null || ['weknora_selected_tenant_id', 'weknora_tenant', 'weknora_user'].includes(event.key)) reset()
}
function currentScope() {
  return { tenant: String(auth.effectiveTenantId || ''), actor: auth.currentUserId || '', config: props.configId || '' }
}
function setDraft(values: Draft) {
  draft.value = values
  quotas.value = quotaInputs(values)
}
watch(quotas, (inputs) => {
  for (const key of byteLimits) {
    draft.value[key] = unitInputToBytesString(inputs[key].amount, inputs[key].unit)
  }
}, { deep: true, flush: 'sync' })

onMounted(() => {
  window.addEventListener('storage', identityChanged)
  void refreshSummary()
})
onBeforeUnmount(() => {
  window.removeEventListener('storage', identityChanged)
  reset()
})
watch(() => [auth.effectiveTenantId, auth.currentUserId, allowed.value, props.configId], () => {
  reset()
  void refreshSummary()
}, { flush: 'sync' })
watch([draft, reason], () => {
  confirmed.value = false
  proposal.value = undefined
}, { deep: true, flush: 'sync' })

type Response = { data: PolicyView }
async function refreshSummary() {
  if (!allowed.value) return
  const request = generation
  try {
    const { data } = await get<Response>(policyURL(props.configId))
    if (request !== generation || !samePolicyScope(data?.scope, currentScope())) return
    if (data.preview?.web?.limits && data.preview.im?.limits) summary.value = data.preview
  } catch {
    // The row remains usable. Opening the editor always performs a fresh read.
  }
}
async function open() {
  if (busy.value || !allowed.value) return
  reset()
  const request = generation
  visible.value = busy.value = true
  try {
    const { data } = await get<Response>(policyURL(props.configId))
    if (request !== generation) return
    if (!samePolicyScope(data?.scope, currentScope()) || !data?.preview?.web || !data.preview.im || (props.configId && !data.override)) throw new Error()
    stored.value = data
    summary.value = data.preview
    setDraft(toDraft((props.configId ? data.override : data.defaults) || {}))
  } catch {
    if (request === generation) error.value = tr('failed')
  } finally {
    if (request === generation) busy.value = false
  }
}
async function submit(save: boolean) {
  if (!allowed.value || !(save ? canSave.value : canPreview.value)) return
  const request = generation
  // Pin the observed scope in the body. Axios may replace both auth and
  // tenant headers after another tab changes identity or on a 401 retry.
  const scope = stored.value!.scope
  if (!samePolicyScope(scope, currentScope())) { reset(); return }
  const payload = {
    expected_scope: { ...scope },
    revision: stored.value!.revision,
    reason: reason.value.trim(),
    patch: delta.value,
    confirm_shorter_retention: confirmed.value,
    ...(save ? { preview_token: proposal.value!.preview_token } : {}),
  }
  error.value = ''
  busy.value = true
  try {
    const { data } = await (save ? patch<Response> : post<Response>)(policyURL(props.configId), payload)
    if (request !== generation) return
    if (!samePolicyScope(data?.scope, scope)) { reset(); return }
    if (!data?.preview?.web || !data.preview.im || data.revision !== payload.revision + (save ? 1 : 0)) throw new Error()
    if (save) {
      reset()
      void refreshSummary()
      MessagePlugin.success(tr('saved'))
    } else {
      if (!data.preview_token) throw new Error()
      proposal.value = data
      await nextTick()
      previewSection.value?.scrollIntoView({ block: 'start' })
    }
  } catch (e: any) {
    if (request !== generation) return
    summary.value = undefined
    stale.value = true
    proposal.value = undefined
    const failure = policyFailure(e)
    error.value = tr(failure.message)
    if (failure.hide) {
      stored.value = undefined
      setDraft(toDraft({}))
      reason.value = ''
    }
  } finally {
    if (request === generation) busy.value = false
  }
}
</script>

<style lang="less" scoped>
@import (reference) '@/components/css/settings-section.less';

.persistence-entry {
  display: flex; align-items: center; justify-content: space-between; flex-wrap: wrap; gap: 12px 24px;
  flex: none; padding: 14px 16px; margin-bottom: 16px;
  border: 1px solid var(--td-component-stroke); border-radius: var(--app-radius-lg);
  background: var(--td-bg-color-container);
}
.setting-info {
  .setting-info(); max-width: none; flex-basis: 280px;
  .setting-label { font-size: var(--app-text-md); }
  .desc { font-size: var(--app-text-sm); }
}
.policy-summary, .presets, .buttons, .channel-card header {
  display: flex; align-items: center; flex-wrap: wrap; gap: 8px;
}
.policy-summary, .presets { margin-top: 8px; }
.policy-summary, .buttons [role="status"], .policy-editor p {
  color: var(--td-text-color-secondary); font-size: var(--app-text-sm); line-height: 1.5;
}
.policy-editor {
  display: flex; flex-direction: column; max-height: 72vh; color: var(--td-text-color-primary);
  p { margin: 4px 0; }
  section { margin-top: 18px; }
  h4 { font-size: var(--app-text-md); margin: 0 0 8px; }
}
.policy-body { overflow: auto; padding: 0 8px 12px 2px; }
.field-grid, .channel-grid {
  display: grid; grid-template-columns: repeat(auto-fit, minmax(min(185px, 100%), 1fr)); gap: 12px;
}
.flags { grid-template-columns: repeat(auto-fit, minmax(min(150px, 100%), 1fr)); }
.field { display: grid; gap: 5px; min-width: 0; align-content: end; }
.quota-input { display: grid; grid-template-columns: minmax(0, 1fr) 78px; gap: 4px; }
.presets [role="button"] {
  cursor: pointer;
  &:hover, &:focus-visible { color: var(--td-brand-color); border-color: currentColor; }
  &[aria-disabled="true"] { cursor: not-allowed; opacity: .6; }
}
.channel-grid { grid-template-columns: repeat(auto-fit, minmax(min(360px, 100%), 1fr)); }
.channel-card {
  padding: 14px; border-radius: var(--td-radius-large); border: 1px solid var(--td-component-stroke);
  header { justify-content: space-between; }
  dl { margin: 10px 0 0; }
  dl > div {
    display: grid; grid-template-columns: 1fr 1.2fr auto; align-items: center; gap: 6px;
    font-size: var(--app-text-sm); padding: 5px 0; border-top: 1px solid var(--td-component-stroke);
  }
  dd { margin: 0; text-align: right; overflow-wrap: anywhere; font-variant-numeric: tabular-nums; }
  .changed { color: var(--td-brand-color); font-weight: 600; }
  .changed span:first-child { color: var(--td-text-color-secondary); font-weight: 400; }
  .hard-caps { padding: 8px; background: var(--td-bg-color-secondarycontainer); border-radius: var(--td-radius-default); }
}
.buttons {
  justify-content: flex-end; padding-top: 12px; border-top: 1px solid var(--td-component-stroke);
  [role="status"] { margin-right: auto; }
}
</style>
