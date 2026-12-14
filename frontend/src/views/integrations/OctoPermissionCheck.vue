<template>
  <div class="permission-check">
    <div class="check-actions">
      <t-input v-if="!scopeId" v-model="privateUser" placeholder="输入 Octo 用户 ID" aria-label="核验私聊用户" :maxlength="128" />
      <t-button variant="outline" :disabled="!user || !target || !canRead" :loading="pending" @click="check">查看实际权限</t-button>
    </div>
    <p v-if="failure" role="alert">暂时无法核实，请检查当前工作区权限和连接状态。</p>
    <section v-if="result && canRead" role="status">
      <strong>{{ label }} · {{ user }}</strong>
      <p>{{ checkedAt ? '核验时间 ' + checkedAt : '核验时间未返回' }} · {{ reason }}
        <template v-if="result.decision === 'allowed'"> · 可查询 {{ result.knowledge_count }} 个知识库</template>
      </p>
      <p>仅核对已保存的配置。不会运行工具或发送消息，执行时仍会重新校验。</p>
      <div v-for="row in rows" :key="row.state" class="check-row">
        <t-tag variant="light" :theme="row.theme">{{ row.caption }}</t-tag>
        <span>{{ row.names.join('、') }}</span>
      </div>
      <ul v-if="restrictions.length" aria-label="限制原因">
        <li v-for="item in restrictions" :key="item.reason">{{ item.names.join('、') }} · {{ item.reason }}</li>
      </ul>
    </section>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useAuthStore } from '@/stores/auth'
import { inspectOctoPermissions, type OctoPermissions } from '@/api/octo'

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
  return Number.isFinite(time) ? new Date(time).toLocaleString() : ''
})
const captions = {
  allowed: { caption: '可用', theme: 'success' },
  denied: { caption: '被限制', theme: 'warning' },
  unknown: { caption: '暂时无法核实', theme: 'default' },
} as const
const names = {
  knowledge: '知识检索', files: '文件投递', legacy_files: '旧版文件投递',
  sandbox: '沙箱脚本', skills: '技能', public_web: '公网搜索', collaboration: '多智能体', mcp: 'MCP 工具', relay: '产品转询',
}
const reasons: Record<string, string> = {
  offline: '连接未就绪', unverified: '身份或成员关系未核实', forbidden: '访问受限', authorized: '允许提问',
}
const reason = computed(() => {
  const key = result.value?.reason || ''
  return Object.hasOwn(reasons, key) ? reasons[key] : '暂时无法核实'
})
const restrictionLabels: Record<string, string> = {
  channel_disabled: '渠道未启用', scope_disabled: '当前区域未开放提问', private_denied: '私聊访问受限',
  no_knowledge: '没有可查询的知识库', agent_disabled: '智能体未启用此能力', not_configured: '尚未配置',
  adapter_unavailable: '渠道适配器不可用', session_required: '需要在实际会话中核实',
  runtime_required: '需要在任务执行时核实', policy_disabled: '当前策略未允许', unsupported: '当前渠道不支持',
  unverified: '身份或成员关系未核实', offline: '连接未就绪', forbidden: '访问受限',
}
// One cause can block several capabilities. Keep all distinct causes and
// never echo unrecognized server fields, error strings or internal IDs.
const restrictions = computed(() => {
  const grouped = new Map<string, Set<string>>()
  for (const [key, name] of Object.entries(names)) {
    const codes = result.value?.restrictions?.[key]
    if (!Array.isArray(codes) || result.value?.capabilities?.[key] === 'allowed') continue
    for (const code of codes) {
      const label = typeof code === 'string' && Object.hasOwn(restrictionLabels, code)
        ? restrictionLabels[code] : '其他限制原因暂时无法核实'
      if (!grouped.has(label)) grouped.set(label, new Set())
      grouped.get(label)!.add(name)
    }
  }
  return Array.from(grouped, ([reason, items]) => ({ reason, names: Array.from(items) }))
})
const rows = computed(() => (['allowed', 'denied', 'unknown'] as const).map(state => ({
  state, ...captions[state],
  names: Object.entries(names).filter(([key]) => {
    const value = result.value?.capabilities?.[key]
    if (value === 'allowed' && result.value?.decision !== 'allowed') return state === 'unknown'
    return (value === 'allowed' || value === 'denied' ? value : 'unknown') === state
  }).map(([, name]) => name),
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
.check-actions, .check-row { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.check-actions :deep(.t-input__wrap) { flex: 1 1 190px; }
section { margin-top: 12px; padding: 14px; background: var(--td-bg-color-secondarycontainer); border-radius: var(--app-radius-md); overflow-wrap: anywhere; }
p { margin: 6px 0; color: var(--td-text-color-secondary); font-size: 13px; }
.check-row { margin-top: 8px; }
ul { margin: 10px 0 0; padding-left: 20px; color: var(--td-text-color-secondary); line-height: 1.7; font-size: 13px; }
</style>
