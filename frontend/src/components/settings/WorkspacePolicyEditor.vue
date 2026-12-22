<template>
  <div v-if="allowed" class="persistence-entry">
    <t-button variant="outline" type="button" @click="open">{{ label }}</t-button>
    <t-dialog v-model:visible="visible" :header="label" width="min(760px, 95vw)"
      :close-on-overlay-click="false" :close-on-esc-keydown="!busy" :close-btn="!busy"
      :footer="false" destroy-on-close>
      <div class="policy-editor">
        <p>{{ tr('notice') }}</p>
        <p v-if="configId">{{ tr('separate') }}</p>
        <p v-if="error" role="alert">{{ error }}</p>
        <template v-if="stored">
          <p>{{ tr('revision') }} {{ stored.revision }} · {{ tr('backendInfo') }} {{ stored.backend || tr('workspace') }}</p>
          <fieldset :disabled="busy || stale">
            <label v-for="key in flags" :key="key">
              {{ tr(key) }}
              <select v-model="draft[key]" :data-setting="key">
                <option value="">{{ tr('inherit') }}</option>
                <option value="true">{{ tr('on') }}</option>
                <option value="false">{{ tr('off') }}</option>
              </select>
            </label>
            <label v-for="key in limits" :key="key">
              {{ tr(key) }}
              <input v-model="draft[key]" :data-setting="key" inputmode="numeric" :placeholder="tr('inherit')" />
            </label>
            <label class="wide">{{ tr('reason') }}<input v-model="reason" maxlength="120" data-setting="reason" /></label>
          </fieldset>
          <p v-if="!delta" role="alert">{{ tr('invalid') }}</p>
          <section v-if="effective" aria-live="polite">
            <strong>{{ tr(proposal ? 'proposed' : 'active') }}</strong>
            <p v-for="channel in channels" :key="channel">{{ tr(channel) }} ·
              {{ effective.preview[channel].allowed_by_settings ? tr('allowed') : [tr('off'), tr(effective.preview[channel].denied_by || 'off')].join(' · ') }}
              · {{ tr('personal_cleanup') }} {{ tr(effective.preview[channel].personal_cleanup ? 'on' : 'off') }}
              · {{ tr('restore_history') }} {{ tr(effective.preview[channel].restore_history ? 'on' : 'off') }}
            </p>
            <dl>
              <template v-for="key in limits" :key="key">
                <dt>{{ tr(key) }}</dt>
                <dd><span v-if="proposal && stored.preview.web.limits[key] !== proposal.preview.web.limits[key]">
                  {{ stored.preview.web.limits[key] }} → </span>{{ effective.preview.web.limits[key] }} · {{ tr(effective.preview.web.sources[key]) }}</dd>
              </template>
            </dl>
            <p>{{ tr('impact') }}</p>
            <label v-if="proposal?.shorter_retention"><input v-model="confirmed" type="checkbox" :disabled="busy" /> {{ tr('shorter') }}</label>
          </section>
        </template>
        <div class="buttons">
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
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { MessagePlugin } from 'tdesign-vue-next'
import { useAuthStore } from '@/stores/auth'
import { get, patch, post } from '@/utils/request'
import { flags, limits, changes, policyURL, toDraft, samePolicyScope, policyFailure, type PolicyView } from './workspacePolicy'

const props = defineProps<{ configId?: string }>()
const auth = useAuthStore()
const { t } = useI18n()
const tr = (key: string) => t('settings.sandbox.persistence.' + key)
const label = computed(() => tr(props.configId ? 'named' : 'title'))
const allowed = computed(() => !!auth.effectiveTenantId && !!auth.currentUserId && auth.hasRole('admin'))
const channels = ['im', 'web'] as const
const stored = ref<PolicyView>()
const proposal = ref<PolicyView>()
const draft = ref(toDraft({}))
const reason = ref('')
const error = ref('')
const stale = ref(false)
const confirmed = ref(false)
const busy = ref(false)
const visible = ref(false)
const effective = computed(() => proposal.value || stored.value)
const delta = computed(() => {
  const settings = props.configId ? stored.value?.override : stored.value?.defaults
  return changes(toDraft(settings || {}), draft.value)
})
const canPreview = computed(() => !!stored.value && !!delta.value && Object.keys(delta.value).length > 0 &&
  !!reason.value.trim() && !stale.value && !busy.value)
const canSave = computed(() => canPreview.value && !!proposal.value?.preview_token && (!proposal.value.shorter_retention || confirmed.value))
let generation = 0
function reset() {
  generation++
  busy.value = stale.value = visible.value = confirmed.value = false
  proposal.value = stored.value = undefined
  reason.value = error.value = ''
  draft.value = toDraft({})
}
function identityChanged(event: StorageEvent) {
  if (event.key === null || ['weknora_selected_tenant_id', 'weknora_tenant', 'weknora_user'].includes(event.key)) reset()
}
function currentScope() {
  return { tenant: String(auth.effectiveTenantId || ''), actor: auth.currentUserId || '', config: props.configId || '' }
}
onMounted(() => window.addEventListener('storage', identityChanged))
onBeforeUnmount(() => {
  window.removeEventListener('storage', identityChanged)
  reset()
})
watch(() => [auth.effectiveTenantId, auth.currentUserId, allowed.value, props.configId], reset, { flush: 'sync' })
watch([draft, reason], () => {
  confirmed.value = false
  proposal.value = undefined
}, { deep: true, flush: 'sync' })

type Response = { data: PolicyView }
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
    draft.value = toDraft((props.configId ? data.override : data.defaults) || {})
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
      MessagePlugin.success(tr('saved'))
    } else {
      if (!data.preview_token) throw new Error()
      proposal.value = data
    }
  } catch (e: any) {
    if (request !== generation) return
    stale.value = true
    proposal.value = undefined
    const failure = policyFailure(e)
    error.value = tr(failure.message)
    if (failure.hide) {
      stored.value = undefined
      draft.value = toDraft({})
      reason.value = ''
    }
  } finally {
    if (request === generation) busy.value = false
  }
}
</script>

<style scoped>
.persistence-entry { flex: none; margin: 8px 0 12px; }
.policy-editor { max-height: 68vh; overflow: auto; padding: 0 8px; color: var(--td-text-color-primary); }
.policy-editor p { margin: 8px 0; color: var(--td-text-color-secondary); }
.policy-editor [role="alert"] { color: var(--td-error-color); }
fieldset { border: 0; padding: 8px 0; display: grid; gap: 12px; grid-template-columns: repeat(auto-fit, minmax(min(205px,100%), 1fr)); }
fieldset label { display: grid; gap: 4px; }
.wide { grid-column: 1 / -1; }
input:not([type="checkbox"]), select { color: inherit; background: var(--td-bg-color-container); padding: 6px; border-radius: var(--td-radius-default); border: 1px solid var(--td-border-level-2-color); min-width: 0; }
dl { display: grid; grid-template-columns: 1fr 1fr; gap: 5px; }
dd { margin: 0; text-align: end; overflow-wrap: anywhere; }
.buttons { position: sticky; bottom: 0; display: flex; flex-wrap: wrap; justify-content: flex-end; gap: 8px; padding: 10px 0; background: var(--td-bg-color-container); }
</style>
