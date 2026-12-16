<template>
  <t-dialog v-model:visible="visible" :header="tr('add')" width="min(520px, 94vw)" :cancel-btn="{ content: t('common.cancel'), disabled: busy }"
    :close-btn="!busy" :close-on-esc-keydown="!busy" attach="body" @opened="opened" @closed="closed" :close-on-overlay-click="false"
    :confirm-loading="busy" :confirm-btn="{ content: tr(checked ? 'attachConfirm' : 'preflight'), disabled: !target || loading }" @confirm="next">
    <div class="attach-form" tabindex="-1" ref="form">
      <template v-if="checked">
        <p><strong>{{ botOptions.find(b => b.value === account)?.label || account }} / {{ groupOptions.find(g => g.value === group)?.label || group }} / {{ kind === 'main' ? t('channelTeam.area.main') : checked }}</strong></p>
        <p class="hint">{{ tr('checked') }}</p>
        <t-button variant="text" :disabled="busy" @click="checked = ''">{{ tr('back') }}</t-button>
      </template>
      <template v-else>
        <p class="hint">{{ tr('addHint') }}</p>
        <label>{{ tr('findBot') }}<t-input v-model="botQuery" :maxlength="80" clearable :placeholder="tr('botName')" :disabled="busy" /></label>
        <label>{{ tr('botConnection') }}<t-select v-model="account" :placeholder="tr('botConnection')" :aria-label="tr('botConnection')" :options="botOptions" :loading="botLoading" :disabled="busy" /></label>
        <t-button v-if="botRows.length < botTotal" variant="text" :loading="botLoading" @click="loadBots(true)">{{ tr('moreBots') }}</t-button>
        <label>{{ tr('octoGroup') }}<t-select v-model="group" :placeholder="tr('octoGroup')" :aria-label="tr('octoGroup')" :options="groupOptions" filterable :loading="loading" :disabled="!account || busy" /></label>
        <label>{{ tr('kind') }}
          <t-radio-group v-model="kind" :disabled="busy">
            <t-radio-button value="main">{{ t('channelTeam.area.main') }}</t-radio-button><t-radio-button value="child">{{ tr('sub') }}</t-radio-button>
          </t-radio-group>
        </label>
        <label v-if="kind === 'child'">{{ tr('sub') }}<t-select v-model="subarea" :placeholder="tr('sub')" :aria-label="tr('sub')" :options="areaOptions" filterable :loading="loading" :disabled="!group || busy" /></label>
        <t-button v-if="kind === 'child' && moreAreas" variant="text" :loading="loading" @click="loadAreas(true)">{{ tr('moreAreas') }}</t-button>
        <t-button v-if="account" variant="text" :disabled="busy || loading" @click="loadGroups">{{ tr('reloadGroups') }}</t-button>
      </template>
      <t-alert v-if="error" theme="error" role="alert">{{ tr(error) }}</t-alert>
    </div>
  </t-dialog>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useScopeDialogFocus } from './octoScopeDialogFocus'
import { availableScopes, createScope, directoryBots, previewOctoAttachment, type AvailableOctoScope, type OctoBotEntry, type OctoScope } from '@/api/octo'

const { t } = useI18n()
const tr = (key: string, values: Record<string, string | number> = {}) => t('channelTeam.directory.' + key, values)

const visible = defineModel<boolean>('visible', { default: false })
const props = defineProps<{ initial: { account_id?: string; group_id?: string; subarea_id?: string } }>()
const emit = defineEmits<{ saved: [OctoScope] }>()
const { form, opened, closed } = useScopeDialogFocus(() => visible.value)
const account = ref(''), group = ref(''), subarea = ref(''), kind = ref('main'), botQuery = ref('')
const loading = ref(false), botLoading = ref(false), busy = ref(false), error = ref(''), checked = ref('')
const groups = ref<AvailableOctoScope[]>([]), areas = ref<AvailableOctoScope[]>([]), botRows = ref<OctoBotEntry[]>([])
const botTotal = ref(0), moreAreas = ref(false)
const botOptions = computed(() => {
  const result = botRows.value.map(b => ({ label: b.name === b.account_id ? b.name : b.name + ' · ' + b.account_id, value: b.account_id }))
  if (account.value && !result.some(b => b.value === account.value)) result.unshift({ label: account.value, value: account.value })
  return result
})
const groupOptions = computed(() => groups.value.map(g => ({ label: g.name, value: g.group_id })))
const areaOptions = computed(() => {
  const result = areas.value.map(a => ({ label: a.name, value: a.subarea_id }))
  if (subarea.value && !result.some(a => a.value === subarea.value)) result.unshift({ label: subarea.value, value: subarea.value })
  return result
})
const target = computed(() => account.value && group.value && (kind.value === 'main' || subarea.value)
  ? { account_id: account.value, group_id: group.value, subarea_id: kind.value === 'main' ? '' : subarea.value } : null)
let version = 0, botVersion = 0, operation = 0, nextAreaPage = 1
let timer: ReturnType<typeof setTimeout> | undefined

watch(visible, open => {
  ++version; ++botVersion; ++operation; clearTimeout(timer)
  loading.value = false; botLoading.value = false; busy.value = false
  error.value = ''; checked.value = ''; botRows.value = []; botTotal.value = 0
  groups.value = []; areas.value = []; moreAreas.value = false
  if (!open) { account.value = ''; group.value = ''; subarea.value = ''; return }
  account.value = props.initial.account_id || ''; group.value = props.initial.group_id || ''
  subarea.value = props.initial.subarea_id || ''; kind.value = subarea.value ? 'child' : 'main'; botQuery.value = ''
  void loadBots()
})
watch(account, () => { if (visible.value) void loadGroups() })
watch([group, kind], () => { if (visible.value) void loadAreas() })
watch(botQuery, () => { if (!visible.value) return; ++botVersion; clearTimeout(timer); timer = setTimeout(() => void loadBots(), 200) })
onBeforeUnmount(() => { ++version; ++botVersion; ++operation; clearTimeout(timer) })

async function loadBots(append = false) {
  const v = ++botVersion
  botLoading.value = true
  if (error.value === 'loadBots') error.value = ''
  if (!append) { botRows.value = []; botTotal.value = 0 }
  try {
    const { data } = await directoryBots({ filter: 'connected', q: botQuery.value.trim(), limit: 20, offset: append ? botRows.value.length : 0 })
    if (v === botVersion) {
      botRows.value = append ? [...botRows.value, ...data.items] : data.items; botTotal.value = data.total
      if (!account.value && data.total === 1 && !botQuery.value) account.value = data.items[0]?.account_id || ''
    }
  } catch { if (v === botVersion) error.value = 'loadBots' }
  finally { if (v === botVersion) botLoading.value = false }
}
async function loadGroups() {
  const v = ++version, bot = account.value
  groups.value = []; areas.value = []; moreAreas.value = false; error.value = ''; loading.value = !!bot
  if (!bot) { group.value = ''; subarea.value = ''; return }
  try {
    const { data } = await availableScopes(bot)
    if (v !== version) return
    groups.value = data
    if (!data.some(g => g.group_id === group.value)) { group.value = ''; subarea.value = '' }
  } catch { if (v === version) { group.value = ''; subarea.value = ''; error.value = 'loadGroups' } }
  finally { if (v === version) loading.value = false }
  if (v === version) void loadAreas()
}
async function loadAreas(append = false) {
  // A group request may still be verifying that the preselected group is
  // visible to this Bot. It loads the areas itself once that is known.
  if (!groups.value.length) return
  if (!append) {
    areas.value = []; moreAreas.value = false; nextAreaPage = 1
    if (subarea.value !== props.initial.subarea_id || group.value !== props.initial.group_id) subarea.value = ''
  }
  const v = ++version
  loading.value = false
  if (kind.value !== 'child' || !group.value || !account.value) return
  loading.value = true; error.value = ''
  try {
    const { data } = await availableScopes(account.value, group.value, nextAreaPage)
    if (v === version) { areas.value = [...areas.value, ...data]; moreAreas.value = data.length === 100 && nextAreaPage < 100; nextAreaPage++ }
  } catch { if (v === version) error.value = 'loadAreas' }
  finally { if (v === version) loading.value = false }
}
async function next() {
  const selection = target.value
  if (!selection || busy.value || loading.value) return
  const v = ++operation
  busy.value = true; error.value = ''
  try {
    if (!checked.value) {
      const { data } = await previewOctoAttachment(selection)
      if (v === operation) checked.value = data.display_name
    } else {
      const { data } = await createScope({ ...selection, inherit_parent: false })
      if (v === operation) { emit('saved', data); visible.value = false }
    }
  } catch (e) {
    if (v === operation) {
      checked.value = ''
      const status = (e as { status?: number })?.status
      error.value = status === 409 ? 'conflict' : status === 404 && kind.value === 'child'
        ? 'parentRequired' : 'attachFailed'
    }
  } finally { if (v === operation) busy.value = false }
}
</script>

<style scoped>
.attach-form { max-height: 56vh; overflow-y: auto; overflow-wrap: anywhere; padding: 2px; }
.attach-form :deep(.t-radio-group) { display: flex; flex-wrap: wrap; height: auto; }
label { display: grid; grid-template-columns: minmax(0, 1fr); gap: 5px; margin: 10px 0; }
.hint { color: var(--td-text-color-secondary); line-height: 1.65; }
</style>
