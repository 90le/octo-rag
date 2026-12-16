<template>
  <t-dialog v-model:visible="visible" :header="tr('connectOcto')" width="min(520px, 94vw)"
    :cancel-btn="{ content: t('common.cancel'), disabled: saving }" :close-btn="!saving" :close-on-overlay-click="false" :close-on-esc-keydown="!saving"
    attach="body" @opened="opened" @closed="closed" :z-index="2600" :confirm-loading="saving" :confirm-btn="{ content: tr(identity ? 'saveBot' : 'verifyBot'), disabled: !token.trim() || !account.trim() }" @confirm="confirm">
    <div class="connection-form" tabindex="-1" ref="form">
      <p class="hint">{{ tr('secretHint') }}</p>
      <label>{{ tr('connectionName') }}<t-input v-model="account" :maxlength="128" autocomplete="off" :placeholder="tr('example')" :disabled="saving" /></label>
      <p class="hint">{{ tr('unique') }}</p>
      <label>Bot Token<t-input v-model="token" type="password" autocomplete="new-password" :disabled="saving" placeholder="bf_…" /></label>
      <t-alert v-if="identity" theme="success">{{ tr('verified') }} · {{ identity.name || 'Octo Bot' }} · {{ identity.bot_uid }}</t-alert>
      <t-alert v-if="error" theme="error" role="alert">{{ tr(error) }}</t-alert>
      <p class="hint">{{ tr('warning') }}</p>
    </div>
  </t-dialog>
</template>
<script setup lang="ts">
import { onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useScopeDialogFocus } from './octoScopeDialogFocus'
import { MessagePlugin } from 'tdesign-vue-next'
import { probeConnection, saveConnection, type OctoIdentity } from '@/api/octo'
const { t } = useI18n()
const tr = (key: string, values: Record<string, string | number> = {}) => t('channelTeam.directory.' + key, values)

const visible = defineModel<boolean>('visible', { default: false })
const emit = defineEmits<{ saved: [account: string, identity: OctoIdentity] }>()
const { form, opened, closed } = useScopeDialogFocus(() => visible.value)
const account = ref(''), token = ref(''), error = ref(''), saving = ref(false), identity = ref<OctoIdentity | null>(null)
let version = 0
watch(token, () => { version++; identity.value = null; error.value = '' }, { flush: 'sync' })
watch(visible, open => { if (!open) reset() }, { flush: 'sync' })
function reset() { version++; saving.value = false; account.value = ''; token.value = ''; identity.value = null; error.value = '' }
onBeforeUnmount(reset)
async function confirm() {
  if (!visible.value || saving.value || !account.value.trim() || !token.value.trim()) return
  saving.value = true; error.value = ''
  const requestVersion = version, connection = account.value.trim()
  try {
    if (!identity.value) {
      const result = await probeConnection(token.value.trim())
      if (version === requestVersion && visible.value) identity.value = result.data
    } else {
      const result = await saveConnection(connection, token.value.trim(), identity.value.bot_uid)
      if (version !== requestVersion || !visible.value) return
      emit('saved', connection, result.data)
      visible.value = false; reset(); await MessagePlugin.success(tr('saved'))
    }
  } catch { if (version === requestVersion) error.value = 'saveFailed' }
  finally { if (version === requestVersion) saving.value = false }
}
</script>
<style scoped>
.connection-form { max-height: 56vh; overflow-y: auto; overflow-wrap: anywhere; padding: 2px; }
label { display: grid; gap: 8px; margin: 18px 0 8px; }
.hint { color: var(--td-text-color-secondary); line-height: 1.65; font-size: 13px; }
</style>
