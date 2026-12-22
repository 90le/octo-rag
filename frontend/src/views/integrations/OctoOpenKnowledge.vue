<template>
  <t-button class="launch" variant="outline" @click="start">{{ t('octoWorkspace.openKnowledge.title') }}</t-button>
  <t-drawer :visible="visible" :header="t('octoWorkspace.openKnowledge.title')" size="min(680px, 100vw)"
    :close-on-overlay-click="false" :close-on-esc-keydown="!busy" :close-btn="!busy" @close="close">
    <div class="policy">
      <p v-if="busy" role="status">{{ t('octoWorkspace.openKnowledge.working') }}</p>
      <p v-if="error" role="alert">{{ error }}</p>
      <template v-if="saved && draft">
        <p>{{ t('octoWorkspace.openKnowledge.help') }} {{ t('octoWorkspace.openKnowledge.scopeHint') }}</p>
        <fieldset :disabled="busy || uncertain">
          <legend>{{ t('octoWorkspace.openKnowledge.libraries') }}</legend>
          <label v-for="kb in libraries" :key="kb.id">
            <input v-model="draft.knowledge_base_ids" type="checkbox" :value="kb.id">
            {{ kb.name }} · {{ kb.id }}
          </label>
          <p v-if="!libraries.length">{{ t('octoWorkspace.openKnowledge.empty') }}</p>
        </fieldset>
        <fieldset :disabled="busy || uncertain">
          <legend>{{ t('octoWorkspace.openKnowledge.channels') }}</legend>
          <p>{{ t('octoWorkspace.openKnowledge.audience') }}</p>
          <p v-if="!choices.length">{{ t('octoWorkspace.openKnowledge.empty') }}</p>
          <label v-for="channel in choices" :key="channel.channel_id">
            <input type="checkbox" :checked="selected(channel)" @change="toggle(channel)">
            {{ channel.name }} · {{ channel.account_id }} · {{ channel.bot_uid }}
          </label>
          <section v-for="(channel, index) in draft.channels" :key="channel.channel_id">
            <b>{{ channelName(channel) }}</b>
            <p>{{ channel.account_id }} · {{ channel.bot_uid }} · {{ channel.agent_id }}</p>
            <button type="button" @click="draft.channels.splice(index, 1)">{{ t('octoWorkspace.openKnowledge.remove') }}</button>
            <template v-if="findChannel(channel)">
              <label>{{ t('octoWorkspace.openKnowledge.employees') }}
                <textarea v-model="channel.roster" rows="3" spellcheck="false" />
              </label>
              <label><input type="checkbox" v-model="channel.private">{{ t('octoWorkspace.openKnowledge.private') }}</label>
              <label>
                <input type="checkbox" v-model="channel.allow_original_delivery">
                {{ t('octoWorkspace.openKnowledge.originalDelivery') }}
              </label>
              <p>{{ t('octoWorkspace.openKnowledge.originalHint') }}</p>
              <p v-if="channel.allow_original_delivery && (
                (channel.scope_ids.length && findChannel(channel)?.original_delivery_blocked) ||
                (channel.private && findChannel(channel)?.private_original_delivery_blocked)
              )">{{ t('octoWorkspace.openKnowledge.blocked') }}</p>
              <label v-for="scope in scopeOptions(channel)" :key="scope.id">
                <input type="checkbox" v-model="channel.scope_ids" :value="scope.id">
                {{ scope.name }} · {{ scope.id }}
              </label>
            </template>
            <p v-else role="alert">{{ t('octoWorkspace.openKnowledge.stale') }}</p>
          </section>
        </fieldset>
        <p v-if="emptyIntersections.length" role="alert">
          {{ t('octoWorkspace.openKnowledge.emptyIntersection') }} · {{ emptyIntersections.join(' / ') }}
        </p>
        <p v-else-if="invalid" role="alert">{{ t('octoWorkspace.openKnowledge.invalid') }}</p>
        <t-button variant="outline" :disabled="busy || uncertain" @click="clearAll">
          {{ t('octoWorkspace.openKnowledge.clear') }}
        </t-button>
        <label class="warning">
          <input v-model="confirmed" type="checkbox" :disabled="busy || uncertain || invalid">
          {{ disabling ? t('octoWorkspace.openKnowledge.disable') : t('octoWorkspace.openKnowledge.confirm') }}
        </label>
        <section v-if="preview && diff" aria-live="polite">
          <h3>{{ t('octoWorkspace.openKnowledge.preview') }}</h3>
          <p>{{ t('octoWorkspace.openKnowledge.before') }}</p>
          <p>{{ summary(saved) }}</p>
          <p>{{ t('octoWorkspace.openKnowledge.after') }}</p>
          <p>{{ summary(preview) }}</p>
          <div v-for="group in audiences" :key="group.title">
            <h4>{{ group.title }}</h4>
            <p v-if="!group.items.length">—</p>
            <details v-for="item in group.items" :key="item.channel.channel_id" open>
              <summary>{{ channelName(item.channel) }} · {{ item.channel.bot_uid }} ({{ item.files.length }})</summary>
              <p>{{ item.valid ? libraryNames(item.libraries) : t('octoWorkspace.openKnowledge.stale') }}</p>
              <p v-if="item.channel.scope_ids?.length">
                {{ t('octoWorkspace.openKnowledge.groupDelivery') }} · {{ deliveryLabels[item.groupDelivery] }}
              </p>
              <p v-if="item.channel.private">
                {{ t('octoWorkspace.openKnowledge.dmDelivery') }} · {{ deliveryLabels[item.privateDelivery] }}
              </p>
              <ul>
                <li v-for="file in item.files" :key="JSON.stringify(file)">
                  {{ file.name }} · {{ file.knowledge_base_id }} · {{ file.knowledge_id }}
                  <code>{{ file.sha256 || t('octoWorkspace.openKnowledge.textOnly') }}</code>
                </li>
              </ul>
            </details>
          </div>
          <h4>{{ t('octoWorkspace.openKnowledge.allFiles') }}</h4>
          <details v-for="(files, kind) in diff" :key="kind">
            <summary>{{ diffLabels[kind] }} ({{ files.length }})</summary>
            <ul>
              <li v-for="file in files" :key="JSON.stringify(file)">
                {{ file.name }} · {{ file.knowledge_base_id }} · {{ file.knowledge_id }} · {{ file.revision }}
                <code>{{ file.sha256 || t('octoWorkspace.openKnowledge.textOnly') }}</code>
              </li>
            </ul>
          </details>
        </section>
      </template>
    </div>
    <template #footer>
      <div class="actions">
        <t-button variant="outline" :disabled="busy" @click="close">{{ t('octoWorkspace.openKnowledge.cancel') }}</t-button>
        <t-button v-if="!draft || uncertain" :disabled="busy" @click="load">{{ t('octoWorkspace.openKnowledge.reload') }}</t-button>
        <t-button v-else-if="!preview" :disabled="busy || !confirmed || invalid" @click="review">{{ t('octoWorkspace.openKnowledge.preview') }}</t-button>
        <t-button v-else :disabled="busy || !confirmed || invalid" @click="save">{{ t('octoWorkspace.openKnowledge.apply') }}</t-button>
      </div>
    </template>
  </t-drawer>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { MessagePlugin } from 'tdesign-vue-next'
import { applyOpenPolicy, previewOpenPolicy, readOpenPolicy } from '@/api/openKnowledge'
import { copyPolicy, effectiveChannels, fileDiff, sameChannel, uniqueUIDs } from './openKnowledge'
import type { Audience, ChannelKey, Named, OpenPolicy, OpenSnapshot } from '@/api/openKnowledge'

const { t } = useI18n()
const deliveryLabels = computed(() => ({
  allowed: t('octoWorkspace.openKnowledge.allowed'),
  blocked: t('octoWorkspace.openKnowledge.blocked'),
  off: t('octoWorkspace.openKnowledge.off'),
  unknown: t('octoWorkspace.openKnowledge.unknown'),
}))
const diffLabels = computed(() => ({
  added: t('octoWorkspace.openKnowledge.added'),
  removed: t('octoWorkspace.openKnowledge.removed'),
  unchanged: t('octoWorkspace.openKnowledge.unchanged'),
}))
type Draft = Omit<OpenPolicy, 'channels'> & { channels: (Audience & { roster: string })[] }
const visible = ref(false)
const busy = ref(false)
const confirmed = ref(false)
const uncertain = ref(false)
const error = ref('')
const saved = ref<OpenSnapshot>()
const draft = ref<Draft>()
const preview = ref<OpenSnapshot>()
let alive = true
onBeforeUnmount(() => { alive = false })
const choices = computed(() => saved.value?.available_channels ?? [])
const selected = (ch: ChannelKey) => !!draft.value?.channels.some(row => sameChannel(row, ch))
const findChannel = (ch: ChannelKey) => choices.value.find(row => sameChannel(row, ch))
const channelName = (ch: ChannelKey) => findChannel(ch)?.name || ch.channel_id
function includeMissing(rows: Named[], ids: string[]) {
  const keys = new Set(rows.map(r => r.id))
  return [...rows, ...ids.filter(id => !keys.has(id)).map(id => ({ id, name: t('octoWorkspace.openKnowledge.stale') }))]
}
const libraries = computed(() => includeMissing(saved.value?.available_libraries ?? [], saved.value?.knowledge_base_ids ?? []))
const scopeOptions = (ch: Audience) => includeMissing(findChannel(ch)?.scopes ?? [], ch.scope_ids)
const disabling = computed(() => !draft.value?.channels.length && !draft.value?.knowledge_base_ids.length)
const emptyIntersections = computed(() => (draft.value?.channels ?? []).filter(ch => {
  const option = findChannel(ch)
  return option && !option.eligible_knowledge_base_ids?.some(id => draft.value?.knowledge_base_ids.includes(id))
}).map(channelName))
const audiences = computed(() => [
  { title: t('octoWorkspace.openKnowledge.lastPublished'), items: saved.value ? effectiveChannels(saved.value) : [] },
  { title: t('octoWorkspace.openKnowledge.effective'), items: preview.value ? effectiveChannels(preview.value) : [] },
])
function libraryNames(ids: string[]) {
  return ids.map(id => libraries.value.find(k => k.id === id)?.name || id).join(' · ')
}
function clearAll() {
  if (draft.value && !busy.value && !uncertain.value) {
    draft.value.channels = []
    draft.value.knowledge_base_ids = []
  }
}
const invalid = computed(() => {
  const policy = draft.value
  return !policy || emptyIntersections.value.length > 0 ||
    policy.knowledge_base_ids.some(id => !saved.value?.available_libraries?.some(k => k.id === id)) ||
    policy.channels.some(ch => !findChannel(ch) || !uniqueUIDs(ch.roster).length ||
      (!ch.private && !ch.scope_ids.length) || ch.scope_ids.some(id => !findChannel(ch)?.scopes?.some(scope => scope.id === id)))
})
const diff = computed(() => preview.value && fileDiff(saved.value?.files ?? [], preview.value.files ?? []))
function summary(snapshot: OpenSnapshot) {
  const policy = copyPolicy(snapshot)
  return [policy.knowledge_base_ids.join(', ') || '—', ...policy.channels.map(ch =>
    [channelName(ch), ch.account_id, ch.bot_uid, ch.agent_id, ch.employee_uids.join(', '),
      ch.private ? t('octoWorkspace.openKnowledge.private') : '', ch.scope_ids.join(', ')].filter(Boolean).join(' · '))].join('\n')
}
function toggle(channel: ChannelKey) {
  const rows = draft.value!.channels
  const index = rows.findIndex(ch => ch.channel_id === channel.channel_id)
  if (index !== -1) {
    if (!sameChannel(rows[index], channel)) return
    rows.splice(index, 1)
  } else {
    const previous = saved.value?.channels?.find(row => row.channel_id === channel.channel_id)
    rows.push({
      ...channel, scope_ids: [], employee_uids: [], private: false, roster: '',
      allow_original_delivery: previous ? sameChannel(previous, channel) && previous.allow_original_delivery === true : true,
    })
  }
}

watch(draft, () => {
  preview.value = undefined
  confirmed.value = false
}, { deep: true, flush: 'sync' })
watch(confirmed, value => { if (!value) preview.value = undefined }, { flush: 'sync' })
function close() {
  if (busy.value) return
  visible.value = false
  draft.value = saved.value = preview.value = undefined
}
function start() {
  visible.value = true
  void load()
}
async function load() {
  if (busy.value) return
  busy.value = true
  uncertain.value = false
  error.value = ''
  draft.value = saved.value = undefined
  try {
    const result = await readOpenPolicy()
    if (!result.success || typeof result.data?.revision !== 'string') throw new Error()
    if (!alive) return
    saved.value = result.data
    const policy = copyPolicy(result.data)
    draft.value = { ...policy, channels: policy.channels.map(ch => ({ ...ch, roster: ch.employee_uids.join('\n') })) }
  } catch {
    error.value = t('octoWorkspace.openKnowledge.failed')
  } finally {
    busy.value = false
  }
}
function payload() {
  const state = draft.value!
  return copyPolicy({ ...state, channels: state.channels.map(ch => ({ ...ch, employee_uids: uniqueUIDs(ch.roster) })) })
}
async function review() {
  if (!confirmed.value || invalid.value || busy.value || uncertain.value) return
  busy.value = true
  error.value = ''
  try {
    const requested = payload()
    const result = await previewOpenPolicy(requested)
    if (!result.success || !result.data?.preview_token) throw new Error()
    const groups = effectiveChannels(result.data)
    if (!requested.channels.every(ch => groups.some(group => sameChannel(group.channel, ch) &&
        (group.channel.allow_original_delivery === true) === ch.allow_original_delivery))) throw new Error()
    if (groups.length !== draft.value!.channels.length || groups.some(group => !group.valid ||
        !selected(group.channel) || group.libraries.some(id => !draft.value!.knowledge_base_ids.includes(id)))) {
      error.value = t('octoWorkspace.openKnowledge.emptyIntersection')
      uncertain.value = true
      return
    }
    if (alive) preview.value = result.data
  } catch {
    error.value = t('octoWorkspace.openKnowledge.failed')
    uncertain.value = true
  } finally {
    busy.value = false
  }
}
async function save() {
  const token = preview.value?.preview_token
  if (!token || !confirmed.value || invalid.value || busy.value || uncertain.value) return
  busy.value = true
  try {
    const result = await applyOpenPolicy(payload(), token)
    if (!result.success) throw new Error()
    if (!alive) return
    MessagePlugin.success(t('octoWorkspace.openKnowledge.saved'))
    busy.value = false
    close()
  } catch {
    error.value = t('octoWorkspace.openKnowledge.failed')
    uncertain.value = true
  } finally {
    busy.value = false
    preview.value = undefined
  }
}
</script>

<style scoped>
.launch { margin-top: 12px; }
.policy { display: grid; gap: 16px; overflow-wrap: anywhere; color: var(--td-text-color-primary); }
p { white-space: pre-line; margin: 4px 0; }
fieldset { min-width: 0; border: 1px solid var(--td-border-level-1-color); border-radius: var(--app-radius-md); }
label, code { display: block; padding: 6px 0; }
input { margin-right: 6px; }
section { margin-top: 12px; padding: 12px; background: var(--td-bg-color-secondarycontainer); }
textarea { display: block; box-sizing: border-box; width: 100%; color: inherit; background: var(--td-bg-color-container); }
.warning { background: var(--td-warning-color-1); padding: 10px; border-radius: var(--app-radius-sm); }
.actions { display: flex; justify-content: flex-end; gap: 8px; flex-wrap: wrap; }
summary { cursor: pointer; }
</style>
