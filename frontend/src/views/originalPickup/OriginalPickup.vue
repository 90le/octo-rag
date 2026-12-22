<template>
  <main class="pickup">
    <section>
      <h1>{{ t('originalPickup.title') }}</h1>
      <p role="status">{{ t('originalPickup.' + state) }}</p>
      <template v-if="file">
        <h2>{{ file.name }}</h2>
        <dl>
          <dt>{{ t('originalPickup.size') }}</dt><dd>{{ file.size.toLocaleString() }}</dd>
          <dt>{{ t('originalPickup.expires') }}</dt><dd>{{ new Date(file.expires_at).toLocaleString() }}</dd>
          <dt>SHA-256</dt><dd><code>{{ file.sha256 }}</code></dd>
          <dt>{{ t('originalPickup.delivery') }}</dt><dd>{{ t('originalPickup.' + file.delivery_state) }}</dd>
          <dt>{{ t('originalPickup.receipt') }}</dt><dd>{{ t('originalPickup.' + file.pickup_state) }}</dd>
        </dl>
        <progress v-if="busy" :value="offset" :max="file.size" />
        <button v-if="busy" :disabled="state !== 'writing'" @click="stop">{{ t('common.cancel') }}</button>
        <button v-else-if="picker && state !== 'uncertain'" @click="save">{{ t('originalPickup.save') }}</button>
        <template v-else-if="!picker">
          <p>{{ t('originalPickup.unsupported') }}</p>
          <button @click="copy">{{ t('originalPickup.copy') }}</button>
          <input readonly :aria-label="t('originalPickup.copy')" :value="link" @focus="($event.target as HTMLInputElement).select()" />
        </template>
      </template>
      <button v-if="!busy && state !== 'loading'" class="secondary" @click="refresh">{{ t('common.refresh') }}</button>
    </section>
  </main>
</template>

<script setup lang="ts">
import { computed, ref, watch, onBeforeUnmount } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { useAuthStore } from '@/stores/auth'
import { getApiBaseUrl } from '@/utils/api-base'
import { refreshAccessTokenShared } from '@/utils/authRefresh'
import { rememberPickup, takePickup, validPickupId } from '@/router/originalPickup'
import { checkPickup, confirmReceipt, streamOriginal, InvalidFile, Unavailable, type Pickup } from './streamOriginal'

const { t } = useI18n()
const route = useRoute()
const router = useRouter()
const auth = useAuthStore()
const file = ref<Pickup>()
const state = ref('loading')
const offset = ref(0)
const busy = ref(false)
const picker = (window as Window & {
  showSaveFilePicker?: (options: { suggestedName: string }) => Promise<FileSystemFileHandle>
}).showSaveFilePicker?.bind(window)
const link = computed(() => new URL(router.resolve({
  name: 'originalPickup', params: { id: route.params.id },
}).href, location.origin).href)

let controller: AbortController | undefined
function invalidate() {
  controller?.abort()
  controller = undefined
  busy.value = false
  file.value = undefined
  state.value = 'unavailable'
}
function stop() {
  if (state.value !== 'writing') return
  controller?.abort()
  state.value = 'cancelled'
}
function storage(event: StorageEvent) {
  if (!event.key || ['weknora_user', 'weknora_selected_tenant_id', 'weknora_tenant', 'weknora_token'].includes(event.key)) invalidate()
}
window.addEventListener('storage', storage)
onBeforeUnmount(() => {
  window.removeEventListener('storage', storage)
  invalidate()
})
async function copy() {
  try {
    await navigator.clipboard.writeText(link.value)
    if (file.value) state.value = 'copied'
  } catch {
    if (file.value) state.value = 'copyFailed'
  }
}

async function request(signal: AbortSignal, suffix: string, options: RequestInit = {}) {
  const id = route.params.id
  const owner = auth.currentUserId
  const tenant = String(auth.effectiveTenantId || '')
  if (!validPickupId(id) || !owner || !tenant) throw new Unavailable()
  const run = (token: string) => {
    signal.throwIfAborted()
    if (!token || owner !== auth.currentUserId || tenant !== String(auth.effectiveTenantId) ||
      (localStorage.getItem('weknora_selected_tenant_id') || tenant) !== tenant) throw new Unavailable()
    return fetch(getApiBaseUrl() + '/api/v1/octo/original-pickups/' + id + suffix, {
      ...options, signal, mode: 'same-origin', cache: 'no-store', redirect: 'error', referrerPolicy: 'no-referrer',
      headers: { ...options.headers, Authorization: 'Bearer ' + token, 'X-Tenant-ID': tenant },
    })
  }
  let response = await run(localStorage.getItem('weknora_token') || '')
  if (response.status === 401) {
    await response.body?.cancel()
    rememberPickup(id)
    const fresh = await refreshAccessTokenShared()
    takePickup()
    response = await run(fresh)
  }
  if ([401, 403, 404, 410].includes(response.status)) throw new Unavailable()
  if (!response.ok && !(suffix === '/confirm' && response.status === 409)) throw new Error()
  return response
}

async function load() {
  invalidate()
  state.value = 'loading'
  const { signal } = controller = new AbortController()
  try {
    const { data } = await (await request(signal, '/status')).json()
    if (signal.aborted) return
    if (!checkPickup(data)) throw new Unavailable()
    file.value = data
    state.value = 'ready'
  } catch (e) {
    if (!signal.aborted) state.value = e instanceof Unavailable ? 'unavailable' : 'failed'
  }
}

watch(() => route.params.id, load, { immediate: true })
watch(() => [auth.currentUserId, auth.effectiveTenantId], invalidate, { flush: 'sync' })

async function record(item: Pickup, signal: AbortSignal) {
  state.value = 'recording'
  await confirmReceipt(() => request(signal, '/confirm', {
    method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ sha256: item.sha256 }),
  }), signal)
  signal.throwIfAborted()
  item.pickup_state = 'confirmed'
  state.value = 'saved'
}

async function refresh() {
  const item = file.value
  if (state.value !== 'uncertain' || !item) return load()
  if (busy.value) return
  busy.value = true
  const { signal } = controller = new AbortController()
  try {
    const { data } = await (await request(signal, '/status')).json()
    signal.throwIfAborted()
    if (!checkPickup(data) || data.sha256 !== item.sha256 || data.size !== item.size) throw new Unavailable()
    file.value = data
    if (data.pickup_state === 'confirmed') state.value = 'saved'
    else await record(data, signal)
  } catch (error) {
    if (signal.aborted) return
    state.value = 'uncertain'
    if (error instanceof Unavailable) invalidate()
  } finally {
    if (controller?.signal === signal) busy.value = false
  }
}

async function save() {
  const item = file.value
  if (!item || busy.value || !picker || state.value === 'uncertain') return
  const { signal } = controller = new AbortController()
  busy.value = true
  offset.value = 0
  let committed = false
  state.value = 'writing'
  try {
    const handle = await picker({ suggestedName: item.name.replace(/[\\/:*?"<>|]/g, '_') })
    signal.throwIfAborted()
    const writer = await handle.createWritable()
    await streamOriginal(item, writer, headers => request(signal, '', { headers }), signal,
      n => { offset.value = n }, () => { state.value = 'closing' })
    signal.throwIfAborted()
    committed = true
    await record(item, signal)
  } catch (e) {
    if (signal.aborted) return
    if (committed) {
      state.value = 'uncertain'
      if (e instanceof Unavailable) file.value = undefined
    }
    else if (e instanceof Unavailable) invalidate()
    else if (e instanceof InvalidFile) state.value = 'invalid'
    else state.value = e instanceof DOMException && e.name === 'AbortError' ? 'cancelled' : 'failed'
  } finally {
    if (controller?.signal === signal) busy.value = false
  }
}
</script>

<style scoped>
.pickup { display: grid; place-items: center; min-height: 100dvh; background: var(--td-bg-color-page); color: var(--td-text-color-primary); }
section { box-sizing: border-box; width: min(92vw, 600px); padding: clamp(18px, 4vw, 36px); background: var(--td-bg-color-container); border-radius: var(--td-radius-large); overflow-wrap: anywhere; }
h1 { font-size: var(--app-text-3xl); margin: 0; }
h2 { font-size: var(--app-text-2xl); }
dl { display: grid; grid-template-columns: auto minmax(0,1fr); gap: 12px; margin: 24px 0; }
dt, p { color: var(--td-text-color-secondary); }
dd { margin: 0; }
input, progress { width: 100%; box-sizing: border-box; margin: 12px 0; }
button { border: none; color: var(--td-text-color-anti); background: var(--td-brand-color); padding: 10px 16px; border-radius: var(--td-radius-default); cursor: pointer; margin: 4px; }
button.secondary { background: var(--td-bg-color-secondarycontainer); color: var(--td-text-color-primary); }
button:disabled { opacity: .6; }
</style>
