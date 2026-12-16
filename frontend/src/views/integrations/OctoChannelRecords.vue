<template>
  <section class="channel-records">
    <h2>{{ $t('octoWorkspace.channels.records') }}</h2>
    <p>{{ $t('octoWorkspace.channels.recordsHint') }}</p>
    <t-alert v-if="error" role="alert" theme="error">{{ $t('octoWorkspace.channels.botsFailed') }} <t-button variant="text" @click="load">{{ $t('common.retry') }}</t-button></t-alert>
    <t-select v-else v-model="selected" :loading="loading" :options="options" filterable :placeholder="loading || options.length ? $t('octoWorkspace.channels.selectBot') : $t('octoWorkspace.channels.noBots')" />
    <OctoChannelEvents v-if="channel" :key="channel.id" inline :channel-id="channel.id" :channel-name="channel.name" />
  </section>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { listAllIMChannels, type IMChannelOverview } from '@/api/agent'
import OctoChannelEvents from './OctoChannelEvents.vue'

const props = defineProps<{ channelId?: string }>()
const channels = ref<IMChannelOverview[]>([])
const options = computed(() => channels.value.map(c => ({ value: c.id, label: [c.name || c.id, c.agent_name].filter(Boolean).join(' · ') })))
const selected = ref(props.channelId || '')
const channel = computed(() => channels.value.find(c => c.id === selected.value))
const error = ref(false), loading = ref(false)
let active = true
watch(() => props.channelId, id => { selected.value = id || '' })
onBeforeUnmount(() => { active = false })
onMounted(load)
async function load() {
  if (loading.value) return
  error.value = false
  loading.value = true
  try {
    const { data } = await listAllIMChannels()
    if (!active) return
    channels.value = data.filter(c => c.platform === 'octo')
    if (!channel.value) selected.value = ''
  } catch {
    if (active) error.value = true
  } finally {
    if (active) loading.value = false
  }
}
</script>

<style scoped>
h2 { font-size: 18px; margin: 0; }
p { margin: 8px 0 18px; color: var(--td-text-color-secondary); }
.channel-records :deep(.t-select__wrap) { max-width: 340px; }
</style>
