<template>
  <div class="permission-check">
    <div class="check-actions">
      <t-input v-if="!scopeId" v-model="privateUser" :placeholder="tr('uid')" :aria-label="tr('verifyPrivate')" :maxlength="128" />
      <t-button variant="outline" :disabled="!user || !target || !canRead" :loading="pending" @click="check">{{ tr('verify') }}</t-button>
    </div>
    <p v-if="failure" role="alert">{{ tr('verifyFailed') }}</p>
    <section v-if="result && canRead" role="status">
      <strong>{{ label }} · {{ user }}</strong>
      <p>{{ checkedAt ? tr('checkedAt', { time: checkedAt }) : tr('unknownTime') }} · {{ reason }}
        <template v-if="result.decision === 'allowed'"> · {{ tr('searchable', { count: result.knowledge_count }) }}</template>
      </p>
      <p>{{ tr('verifyHint') }}</p>
      <div v-for="row in rows" :key="row.state" class="check-row">
        <t-tag variant="light" :theme="row.theme">{{ row.caption }}</t-tag>
        <span>{{ row.names.join(' · ') }}</span>
      </div>
      <ul v-if="restrictions.length" :aria-label="tr('restrictions')">
        <li v-for="item in restrictions" :key="item.reason">{{ item.names.join(' · ') }} · {{ item.reason }}</li>
      </ul>
    </section>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useAuthStore } from '@/stores/auth'
import { inspectOctoPermissions, type OctoPermissions } from '@/api/octo'

const { t, locale } = useI18n()
const tr = (key: string, params: Record<string, string | number> = {}) => t('channelTeam.area.' + key, params)
const props = defineProps<{ label: string; scopeId?: string; channelId?: string; uid?: string }>()
const auth = useAuthStore()
const privateUser = ref('')
const user = computed(() => (props.scopeId ? props.uid || '' : privateUser.value).trim())
const target = computed(() => props.scopeId || props.channelId)
const canRead = computed(() => !!auth.effectiveTenantId && auth.hasRole('admin'))
const result = ref<OctoPermissions>()
const pending = ref(false), failure = ref(false)
const checkedAt = computed(() => {
  const stamp = result.value?.checked_at
  if (!stamp || typeof stamp !== 'string') return ''
  const time = Date.parse(stamp)
  return Number.isFinite(time) ? new Date(time).toLocaleString(locale.value) : ''
})
const themes = { allowed: 'success', denied: 'warning', unknown: 'default' } as const
const capabilities = [
  'knowledge', 'files', 'legacy_files', 'sandbox', 'skills', 'public_web', 'collaboration', 'mcp', 'relay',
] as const
const reasons = ['offline', 'unverified', 'forbidden', 'authorized']
const reason = computed(() => {
  const key = result.value?.reason || ''
  return tr(reasons.includes(key) ? key : 'unknown')
})
const restrictionCodes = new Set([
  'channel_disabled', 'scope_disabled', 'private_denied', 'no_knowledge', 'agent_disabled', 'not_configured',
  'adapter_unavailable', 'session_required', 'runtime_required', 'policy_disabled', 'unsupported',
  'unverified', 'offline', 'forbidden',
])
// One cause can block several capabilities. Keep all distinct causes and
// never echo unrecognized server fields, error strings or internal IDs.
const restrictions = computed(() => {
  const grouped = new Map<string, Set<string>>()
  for (const key of capabilities) {
    const codes = result.value?.restrictions?.[key]
    if (!Array.isArray(codes) || result.value?.capabilities?.[key] === 'allowed') continue
    for (const code of codes) {
      const label = tr(restrictionCodes.has(code) ? code : 'otherRestriction')
      if (!grouped.has(label)) grouped.set(label, new Set())
      grouped.get(label)!.add(tr(key))
    }
  }
  return Array.from(grouped, ([reason, items]) => ({ reason, names: Array.from(items) }))
})
const rows = computed(() => (['allowed', 'denied', 'unknown'] as const).map(state => ({
  state, caption: tr(state), theme: themes[state],
  names: capabilities.filter(key => {
    const value = result.value?.capabilities?.[key]
    if (value === 'allowed' && result.value?.decision !== 'allowed') return state === 'unknown'
    return (value === 'allowed' || value === 'denied' ? value : 'unknown') === state
  }).map(key => tr(key)),
})).filter(row => row.names.length))
let generation = 0
function reset() {
  generation++
  result.value = undefined
  pending.value = failure.value = false
}
watch([() => auth.effectiveTenantId, canRead, () => props.channelId, () => props.scopeId], () => {
  reset()
  privateUser.value = ''
}, { flush: 'sync' })
watch(user, reset, { flush: 'sync' })
onBeforeUnmount(reset)
async function check() {
  if (!canRead.value || !target.value || !user.value || pending.value) return
  reset()
  const version = generation
  pending.value = true
  try {
    const { data } = await inspectOctoPermissions(props.scopeId
      ? { scope_id: props.scopeId, uid: user.value }
      : { channel_id: props.channelId!, uid: user.value })
    if (version !== generation) return
    if (!data || !['allowed', 'denied', 'unknown'].includes(data.decision)
      || (data.decision === 'allowed' && (!Number.isSafeInteger(data.knowledge_count) || data.knowledge_count < 0))) throw new Error()
    result.value = data
  } catch {
    if (version === generation) failure.value = true
  } finally {
    if (version === generation) pending.value = false
  }
}
</script>
<style scoped>
.permission-check { margin: 8px 0; }
.check-actions :deep(.t-button) { max-width: 100%; height: auto; min-height: 32px; white-space: normal; }
.check-actions :deep(.t-button__text) { white-space: normal; overflow-wrap: anywhere; }
.check-actions, .check-row { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.check-actions :deep(.t-input__wrap) { flex: 1 1 190px; }
section { margin-top: 12px; padding: 14px; background: var(--td-bg-color-secondarycontainer); border-radius: var(--app-radius-md); overflow-wrap: anywhere; }
p { margin: 6px 0; color: var(--td-text-color-secondary); font-size: 13px; }
.check-row { margin-top: 8px; }
ul { margin: 10px 0 0; padding-left: 20px; color: var(--td-text-color-secondary); line-height: 1.7; font-size: 13px; }
</style>
