<template>
  <section class="availability" data-assistant-redact :aria-label="tr('title')">
    <header>
      <strong>{{ tr('title') }}</strong>
      <t-button size="small" variant="text" :disabled="loading" @click="reload++">{{ t('agentEditor.experts.reload') }}</t-button>
    </header>
    <div class="filters">
      <t-select v-model="area" filterable :disabled="!areas.length" :options="options"
        :aria-label="t('octoWorkspace.center.scope')" :placeholder="t('octoWorkspace.center.scope')" />
      <t-select v-model="role" :aria-label="t('octoWorkspace.relay.source')" :options="roles" />
    </div>
    <div role="status" aria-live="polite">
      <p v-if="error">{{ t('agentEditor.experts.failed') }}</p>
      <p v-else-if="loading">{{ tr('loading') }}</p>
      <p v-else-if="!areas.length">{{ tr('noScopes') }}</p>
      <p v-else-if="!items.length">{{ t('agentEditor.experts.empty') }}</p>
      <template v-else>
        <p>{{ t('agentEditor.experts.availability.count', { count: ready.length, total: items.length }) }}</p>
        <ul>
          <li v-for="item in ordered" :key="item.id">
            <span>{{ item.name }}<small v-if="item.short_name && item.short_name !== item.name"> · {{ item.short_name }}</small></span>
            <small v-if="eligible(item)">{{ tr(item.responded ? 'answered' : 'unknown') }}</small>
            <span :class="{ allowed: eligible(item) }">{{ tr(item.reason) }}</span>
          </li>
        </ul>
      </template>
    </div>
    <small>{{ tr('hint') }}</small>
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { listScopes, type OctoScope } from '@/api/octo'
import { relayAvailability, relayTargets, type RelayAvailability } from '@/api/octoRelay'

const props = defineProps<{ agent: string; revision: number }>()
const { t } = useI18n()
const tr = (key: string) => t('agentEditor.experts.availability.' + key)
const areas = ref<OctoScope[]>([])
const area = ref(''), role = ref('member'), reload = ref(0)
const roles = computed(() => ['member', 'admin', 'owner'].map(value => ({ value, label: t('octoWorkspace.relay.' + value) })))
const options = computed(() => areas.value.map(s => ({
  value: s.id, label: [s.display_name || s.group_id, s.account_id, s.subarea_id || s.group_id].filter(Boolean).join(' · '),
})))
const items = ref<RelayAvailability[]>([])
const eligible = (item: RelayAvailability) => ['ready', 'explicit'].includes(item.reason)
const ready = computed(() => items.value.filter(eligible))
const ordered = computed(() => [...ready.value, ...items.value.filter(i => !eligible(i))])
const loading = ref(true), error = ref(false)
let epoch = 0
onBeforeUnmount(() => { epoch++ })

async function pages<T>(request: (offset: number) => Promise<{ data: T[] }>, version: number) {
  const rows: T[] = []
  while (epoch === version) {
    const { data } = await request(rows.length)
    rows.push(...data)
    if (data.length < 100) break
  }
  return rows
}
watch([() => props.agent, reload], async () => {
  const version = ++epoch
  const previous = area.value
  areas.value = []
  items.value = []
  area.value = ''
  loading.value = true
  error.value = false
  try {
    const [all, targets] = await Promise.all([pages(listScopes, version), pages(relayTargets, version)])
    if (version !== epoch) return
    const linked = new Set(targets.flatMap(row => row.scope_ids || []))
    areas.value = all
    area.value = all.find(s => s.id === previous)?.id || all.find(s => linked.has(s.id))?.id || all[0]?.id || ''
    if (!area.value) loading.value = false
  } catch {
    if (version === epoch) { error.value = true; loading.value = false }
  }
}, { immediate: true })

watch([area, role, () => props.revision], async () => {
  if (!area.value) return
  const version = ++epoch
  items.value = []
  error.value = false
  loading.value = true
  try {
    const { data } = await relayAvailability(props.agent, area.value, role.value)
    if (version === epoch) items.value = data
  } catch {
    if (version === epoch) error.value = true
  } finally {
    if (version === epoch) loading.value = false
  }
}, { flush: 'sync' })
</script>

<style scoped>
.availability { padding: 16px 0; border-bottom: 1px solid var(--td-component-stroke); font-size: 14px; }
header, .filters, li { display: flex; align-items: center; gap: 10px; flex-wrap: wrap; }
header { justify-content: space-between; margin-bottom: 10px; }
.filters > :first-child { flex: 3 1 220px; min-width: 0; }
.filters > :last-child { flex: 1 1 130px; min-width: 0; }
p, small { color: var(--td-text-color-secondary); line-height: 1.6; }
p { margin: 10px 0; }
ul { list-style: none; padding: 0; margin: 0 0 8px; max-height: 280px; overflow: auto; }
li { padding: 8px 10px; overflow-wrap: anywhere; }
li:nth-child(odd) { background: var(--td-bg-color-secondarycontainer); }
li > :first-child { flex: 1 1 160px; }
li > :last-child { font-size: 13px; color: var(--td-text-color-secondary); }
li > .allowed { color: var(--td-success-color); font-weight: 600; }
</style>
