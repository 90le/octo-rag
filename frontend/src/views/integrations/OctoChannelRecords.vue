<template>
  <section class="channel-records">
    <h2>运行记录</h2>
    <p>选择机器人，查看消息处理与投递结果。仅在你有权访问原会话时提供链接。</p>
    <t-alert v-if="error" role="alert" theme="error">无法读取机器人列表，请检查工作区权限。 <t-button variant="text" @click="load">重试</t-button></t-alert>
    <t-select v-else v-model="selected" :loading="loading" :options="options" filterable :placeholder="loading || options.length ? '选择机器人' : '暂无 Octo 机器人'" />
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
