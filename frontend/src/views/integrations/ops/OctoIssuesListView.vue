<template>
  <div class="iss-wrap">
    <section class="panel-card">
      <div class="panel-hd">
        <div class="hd-left">
          <div class="seg" role="group" aria-label="问题队列">
            <button
              v-for="q in queues"
              :key="q.v"
              type="button"
              :aria-pressed="visibility === q.v"
              @click="switchQueue(q.v)"
            >
              {{ q.label }}
              <span v-if="queueCounts[q.v] !== undefined" class="seg-cnt">{{ queueCounts[q.v] }}</span>
            </button>
          </div>
          <t-select
            v-model="kindFilter"
            size="small"
            clearable
            placeholder="全部类型"
            :options="kindOpts"
            style="width: 124px"
            @change="resetAndLoad"
          />
          <t-select
            v-if="visibility === 'open' || visibility === 'mine' || visibility === 'done'"
            v-model="statusFilter"
            size="small"
            clearable
            placeholder="全部状态"
            :options="visibleStatusOpts"
            style="width: 118px"
            @change="resetAndLoad"
          />
        </div>
        <div class="hd-right">
          <t-button
            v-if="visibility === 'done' && issues.length > 0"
            size="small"
            variant="outline"
            :loading="bulkBusy"
            @click="archiveAllDoneOnPage"
          >
            一键归档本页已办结 ({{ issues.length }})
          </t-button>
          <span class="mini">共 {{ total }} 件 · 点行右侧快览，勾选批量操作</span>
          <t-button size="small" theme="primary" variant="outline" @click="emit('new-issue')">+ 手工登记</t-button>
        </div>
      </div>

      <!-- Derived Next-Step Hint Filter Chips (only for active open/mine queues) -->
      <div v-if="visibility === 'open' || visibility === 'mine'" class="hint-bar">
        <span class="mini">下一步提示筛选：</span>
        <button
          v-for="h in hintChips"
          :key="h.v"
          type="button"
          class="hchip"
          :aria-pressed="hintFilter === h.v"
          @click="switchHint(h.v)"
        >
          {{ h.label }}
        </button>
      </div>

      <t-loading :loading="loading">
        <t-table
          v-model:selected-row-keys="selectedKeys"
          :data="issues"
          :columns="columns"
          row-key="id"
          size="small"
          hover
          :empty="emptyQueueText"
          @row-click="({ row }: { row: OctoIssue }) => openDrawer(row.id)"
        >
          <template #title="{ row }">
            <div class="cell-title">
              <b class="title-txt">{{ row.title }}</b>
              <t-tag size="small" variant="light" :theme="row.kind === 'bug' ? 'danger' : row.kind === 'missing' ? 'warning' : 'default'">
                {{ kindLabels[row.kind] || row.kind }}
              </t-tag>
              <t-tag v-if="row.verification_mode === 'strict'" size="small" theme="primary" variant="outline">
                严格三测 {{ row.strict_passed || 0 }}/3
              </t-tag>
            </div>
            <div class="cell-sub">{{ row.original_message || row.description || '—' }}</div>
          </template>

          <template #status="{ row }">
            <div class="st-cell">
              <t-tag size="small" variant="light" :theme="statusTheme(row.status)">
                {{ statusLabels[row.status] || row.status }}
              </t-tag>
              <span v-if="row.derived_hint_label" class="hint-pill" :class="row.derived_hint_tone || 'default'">
                {{ row.derived_hint_label }}
              </span>
            </div>
            <div class="mini mt2">
              <span v-if="row.retest_total">复测 {{ row.retest_verified || 0 }}/{{ row.retest_total }}</span>
              <span v-else>未复测</span>
              <span v-if="row.reply_uncertain" class="err-txt"> · 送达待核对</span>
              <span v-else-if="row.reply_sent" class="ok-txt"> · 已回告</span>
            </div>
          </template>

          <template #source="{ row }">
            <div class="kb-lbl">{{ kbName(row.knowledge_base_id) }}</div>
            <div class="mini">{{ sourceText(row) }}</div>
          </template>

          <template #owner="{ row }">
            <div>
              <span class="coord-tag">{{ row.coordinator_name || '待认领' }}</span>
              <span v-if="row.owner_name" class="mini"> · {{ row.owner_name }}</span>
            </div>
            <div class="mini">{{ formatTime(row.created_at) }}</div>
          </template>

          <template #actions="{ row }">
            <div class="row-acts" @click.stop>
              <template v-if="visibility === 'trash'">
                <t-button size="small" variant="outline" @click="quickSingleLifecycle(row, 'restore')">恢复</t-button>
                <t-popconfirm content="彻底删除后不可恢复，并清理关联事件与复测记录，确认永久删除？" @confirm="permanentDeleteOne(row)">
                  <t-button size="small" theme="danger" variant="outline">永久删除</t-button>
                </t-popconfirm>
              </template>
              <template v-else-if="visibility === 'archive'">
                <t-button size="small" variant="outline" @click="quickSingleLifecycle(row, 'restore')">恢复</t-button>
                <t-button size="small" theme="primary" variant="outline" @click="openDrawer(row.id)">快览</t-button>
              </template>
              <template v-else-if="visibility === 'done'">
                <t-button size="small" variant="outline" @click="quickSingleLifecycle(row, 'archive')">归档</t-button>
                <t-button size="small" theme="primary" variant="outline" @click="openDrawer(row.id)">快览</t-button>
                <t-button size="small" variant="text" title="全屏打开工单工作台" @click="openFullDetail(row.id)">↗</t-button>
              </template>
              <template v-else>
                <t-button
                  size="small"
                  variant="outline"
                  :loading="retestingId === row.id"
                  @click="quickRetest(row)"
                >
                  复测
                </t-button>
                <t-button size="small" theme="primary" variant="outline" @click="openDrawer(row.id)">快览</t-button>
                <t-button size="small" variant="text" title="全屏打开工单工作台" @click="openFullDetail(row.id)">↗</t-button>
              </template>
            </div>
          </template>
        </t-table>

        <div v-if="total > pageSize" class="pager-bar">
          <t-pagination
            v-model:current="page"
            :total="total"
            :page-size="pageSize"
            :show-page-size="false"
            size="small"
            @current-change="load"
          />
        </div>
      </t-loading>
    </section>

    <!-- Floating Multi-Action Batch Bar -->
    <div v-if="selectedKeys.length" class="float-bar">
      <b>已选 {{ selectedKeys.length }} 件</b>
      <template v-if="visibility === 'trash'">
        <t-button size="small" theme="primary" :loading="bulkBusy" @click="runBulk('restore')">批量恢复</t-button>
        <t-popconfirm
          content="确认永久删除所选回收站工单？该操作不可撤销，并会解除对应问答样本的工单关联。"
          @confirm="runBulk('delete', { note: '从回收站批量永久删除' })"
        >
          <t-button size="small" theme="danger" :loading="bulkBusy">批量永久删除</t-button>
        </t-popconfirm>
      </template>
      <template v-else-if="visibility === 'archive'">
        <t-button size="small" theme="primary" :loading="bulkBusy" @click="runBulk('restore')">批量恢复</t-button>
        <t-button size="small" variant="outline" :loading="bulkBusy" @click="runBulk('trash')">移入回收站</t-button>
      </template>
      <template v-else>
        <t-button size="small" theme="primary" :disabled="bulkBusy" @click="openBulkStatus">批量改状态</t-button>
        <t-button
          size="small"
          variant="outline"
          :disabled="bulkBusy || !sameSelectedKB"
          :title="sameSelectedKB ? '为同一知识库的所选问题批量指定业务联系人' : '仅当所选问题属于同一知识库时支持批量指定联系人'"
          @click="openBulkContact"
        >
          指定联系人
        </t-button>
        <t-button size="small" variant="outline" :loading="bulkBusy" @click="runBulk('archive')">批量归档</t-button>
        <t-button size="small" variant="outline" :loading="bulkBusy" @click="runBulk('trash')">移入回收站</t-button>
      </template>
      <t-button size="small" variant="text" class="float-cancel" @click="selectedKeys = []">取消</t-button>
    </div>

    <!-- Bulk Status Modal -->
    <t-dialog
      v-model:visible="bulkStatusModal.open"
      header="批量更新问题状态"
      width="460px"
      :confirm-btn="{ content: '确认批量更新', loading: bulkBusy }"
      @confirm="submitBulkStatus"
    >
      <div class="grid10">
        <t-alert theme="info" :close="false">
          将对已选 {{ selectedKeys.length }} 件问题逐条校验并更新；开启严格门禁且未完成三测的工单会自动保留并逐条反馈。标记「已解决/已关闭」后将自动移入「已解决 / 已闭环」队列。
        </t-alert>
        <label class="fld">
          <span>目标状态</span>
          <t-select v-model="bulkStatusModal.status" :options="statusOpts" />
        </label>
        <label class="fld">
          <span>批量处理说明</span>
          <t-textarea v-model="bulkStatusModal.note" :maxlength="500" placeholder="记录此次批量调整的说明" />
        </label>
      </div>
    </t-dialog>

    <!-- Bulk Contact Modal -->
    <t-dialog
      v-model:visible="bulkContactModal.open"
      header="批量指定业务联系人"
      width="460px"
      :confirm-btn="{ content: '确认指定', loading: bulkBusy, disabled: !bulkContactModal.contactId }"
      @confirm="submitBulkContact"
    >
      <div class="grid10">
        <t-loading :loading="bulkContactModal.loading">
          <label class="fld">
            <span>选择业务联系人（{{ kbName(sameSelectedKB) }}）</span>
            <t-select
              v-model="bulkContactModal.contactId"
              :options="bulkContactOpts"
              filterable
              :placeholder="bulkContactOpts.length ? '选择业务联系人' : '该知识库暂未配置业务联系人'"
            />
          </label>
        </t-loading>
        <label class="fld">
          <span>分派说明（可选）</span>
          <t-input v-model="bulkContactModal.note" :maxlength="300" placeholder="例如：由产品接口人统一复核" />
        </label>
      </div>
    </t-dialog>

    <!-- Right Quick-Action 5-Tab Issue Drawer -->
    <t-drawer
      v-model:visible="drawerOpen"
      size="min(860px, 94vw)"
      :footer="false"
      destroy-on-close
    >
      <template #header>
        <div class="drawer-hd">
          <b>工单快览工作台</b>
          <div class="row-gap">
            <t-button size="small" variant="outline" :disabled="drawerIdx <= 0" @click="stepDrawer(-1)">上一件</t-button>
            <t-button size="small" variant="outline" :disabled="drawerIdx < 0 || drawerIdx >= issues.length - 1" @click="stepDrawer(1)">
              下一件
            </t-button>
            <t-button size="small" theme="primary" variant="outline" @click="openFullDetail(drawerIssueId)">
              全屏工单台 ↗
            </t-button>
          </div>
        </div>
      </template>
      <OctoIssueDetailView
        v-if="drawerIssueId"
        :key="drawerIssueId"
        :kbs="kbs"
        :issue-id-prop="drawerIssueId"
        embedded
        @updated="onDrawerUpdated"
        @deleted="onDrawerDeleted"
      />
    </t-drawer>
  </div>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { MessagePlugin } from 'tdesign-vue-next'
import { useOpsRequests } from './useOpsRequests'
import type { OctoScope } from '@/api/octo'
import {
  batchIssues,
  deleteTrashedIssue,
  listContacts,
  listIssues,
  retestIssue,
  type OctoContact,
  type OctoIssue,
  type OperationResult,
} from '@/api/octo-business'
import OctoIssueDetailView from './OctoIssueDetailView.vue'
import { opsScope, resolveScopeQuery } from './useOctoOpsScope'

type QueueKey = 'open' | 'mine' | 'done' | 'archive' | 'trash'

const props = defineProps<{
  kbs: Array<{ id: string; name: string }>
  scopes?: OctoScope[]
}>()
const emit = defineEmits<{
  'new-issue': []
  'issues-changed': []
}>()

const route = useRoute()
const router = useRouter()
const requests = useOpsRequests()

const visibility = ref<QueueKey>('open')
const kindFilter = ref('')
const statusFilter = ref('')
const hintFilter = ref('')
const page = ref(1)
const pageSize = 20

const loading = ref(false)
const issues = ref<OctoIssue[]>([])
const total = ref(0)
const queueCounts = ref<Record<string, number>>({})
const selectedKeys = ref<string[]>([])
const retestingId = ref('')
const bulkBusy = ref(false)

// Drawer state
const drawerOpen = ref(false)
const drawerIssueId = ref('')

// Bulk modals
const bulkStatusModal = reactive({ open: false, status: 'inprogress', note: '' })
const bulkContactModal = reactive({
  open: false,
  loading: false,
  contacts: [] as OctoContact[],
  contactId: '',
  note: '',
})

const queues: Array<{ v: QueueKey; label: string }> = [
  { v: 'open', label: '进行中' },
  { v: 'mine', label: '我跟进的' },
  { v: 'done', label: '已解决 / 已闭环' },
  { v: 'archive', label: '已归档' },
  { v: 'trash', label: '回收站' },
]

const hintChips = [
  { v: '', label: '全部' },
  { v: 'unassigned', label: '待认领初判' },
  { v: 'blocked', label: '等生效 / 门禁 / 核对' },
  { v: 'verify', label: '待复测核验' },
  { v: 'reply', label: '错答待回告' },
  { v: 'ready', label: '可核对办结' },
]

const kindOpts = [
  { value: 'missing', label: '知识缺口' },
  { value: 'bug', label: 'Bug / 错答' },
  { value: 'suggestion', label: '优化建议' },
]
const statusOpts = [
  { value: 'open', label: '待处理' },
  { value: 'inprogress', label: '处理中' },
  { value: 'resolved', label: '已解决' },
  { value: 'closed', label: '已关闭' },
]

const visibleStatusOpts = computed(() => {
  if (visibility.value === 'done') return statusOpts.filter((o) => ['resolved', 'closed'].includes(o.value))
  return statusOpts.filter((o) => ['open', 'inprogress'].includes(o.value))
})

const emptyQueueText = computed(() => {
  const map: Record<QueueKey, string> = {
    open: '太棒了！当前筛选范围内没有未办结工单',
    mine: '你暂未认领正在跟进的工单',
    done: '暂无未归档的已办结工单',
    archive: '暂无已归档工单',
    trash: '回收站为空',
  }
  return map[visibility.value]
})

const kindLabels: Record<string, string> = { missing: '知识缺口', bug: 'Bug / 错答', suggestion: '优化建议' }
const statusLabels: Record<string, string> = { open: '待处理', inprogress: '处理中', resolved: '已解决', closed: '已关闭' }

const columns = [
  { colKey: 'row-select', type: 'multiple' as const, width: 42 },
  { colKey: 'title', title: '问题与原问' },
  { colKey: 'status', title: '状态（人工）与下一步提示', width: 226 },
  { colKey: 'source', title: '产品库与来源', width: 196 },
  { colKey: 'owner', title: '协调人 / 联系人', width: 162 },
  { colKey: 'actions', title: '快捷操作', width: 184, align: 'right' as const },
]

const selectedRows = computed(() => issues.value.filter((i) => selectedKeys.value.includes(i.id)))
const sameSelectedKB = computed(() => {
  const kbs = new Set(selectedRows.value.map((i) => i.knowledge_base_id).filter(Boolean))
  return kbs.size === 1 ? Array.from(kbs)[0] : ''
})
const bulkContactOpts = computed(() =>
  bulkContactModal.contacts.map((c) => ({ label: `${c.name} (${c.topic || '通用'})`, value: c.id })),
)
const drawerIdx = computed(() => issues.value.findIndex((i) => i.id === drawerIssueId.value))

function kbName(id: string) {
  return props.kbs.find((k) => k.id === id)?.name || id
}
function sourceText(row: OctoIssue) {
  if (row.is_direct) return 'Octo 私聊'
  if (row.subarea_id) return `子区 · ${row.scope_name || row.subarea_id}`
  if (row.scope_name || row.group_id) return `主群 · ${row.scope_name || row.group_id}`
  return '控制台手工登记'
}
function statusTheme(s: string): 'success' | 'warning' | 'primary' | 'default' {
  if (s === 'resolved') return 'success'
  if (s === 'inprogress') return 'primary'
  if (s === 'closed') return 'default'
  return 'warning'
}
function formatTime(v: string) {
  if (!v) return ''
  const d = new Date(v)
  return Number.isNaN(d.getTime())
    ? v
    : d.toLocaleDateString('zh-CN', { month: '2-digit', day: '2-digit' })
}

function openDrawer(id: string) {
  drawerIssueId.value = id
  drawerOpen.value = true
}
function stepDrawer(delta: number) {
  const next = issues.value[drawerIdx.value + delta]
  if (next) drawerIssueId.value = next.id
}
function openFullDetail(id: string) {
  drawerOpen.value = false
  router.push({ name: 'knowledgeIssueDetail', params: { issueId: id } })
}
function onDrawerUpdated() {
  void load()
  emit('issues-changed')
}
function onDrawerDeleted() {
  drawerOpen.value = false
  drawerIssueId.value = ''
  void load()
  emit('issues-changed')
}

function switchQueue(v: QueueKey) {
  visibility.value = v
  statusFilter.value = ''
  if (v !== 'open' && v !== 'mine') hintFilter.value = ''
  selectedKeys.value = []
  page.value = 1
  void load()
}
function switchHint(v: string) {
  hintFilter.value = v
  selectedKeys.value = []
  page.value = 1
  void load()
}
function resetAndLoad() {
  page.value = 1
  selectedKeys.value = []
  void load()
}

async function load() {
  if (!requests.active()) return
  const current = requests.begin('list')
  loading.value = true
  try {
    const q = resolveScopeQuery(opsScope)
    const res = await listIssues({
      scope_id: q.scope_id || undefined,
      source_type: q.source_type || undefined,
      channel_id: q.channel_id || undefined,
      knowledge_base_id: q.knowledge_base_id || undefined,
      keyword: q.keyword || undefined,
      kind: kindFilter.value || undefined,
      status: statusFilter.value || undefined,
      hint: hintFilter.value || undefined,
      visibility: visibility.value,
      page: page.value,
      page_size: pageSize,
    })
    if (!current()) return
    issues.value = res.data.items || []
    total.value = res.data.total || 0
    queueCounts.value = res.data.counts || {}
    selectedKeys.value = selectedKeys.value.filter(id => issues.value.some(row => row.id === id))
  } catch {
    if (!current()) return
    MessagePlugin.error('加载问题列表失败')
  } finally {
    if (current()) loading.value = false
  }
}

async function quickRetest(row: OctoIssue) {
  const current = requests.begin('retest')
  retestingId.value = row.id
  try {
    await retestIssue(row.id, 'original', 0)
    if (!current()) return
    MessagePlugin.success('一键即时复测完成，已展开对照抽屉')
    await load()
    if (!current()) return
    emit('issues-changed')
    openDrawer(row.id)
  } catch {
    if (!current()) return
    MessagePlugin.warning('无法直接一键复测，已打开快览抽屉核对原问与知识库')
    openDrawer(row.id)
  } finally {
    if (current()) retestingId.value = ''
  }
}

async function quickSingleLifecycle(row: OctoIssue, action: 'archive' | 'restore' | 'trash') {
  bulkBusy.value = true
  try {
    const res = await batchIssues({
      targets: [{ id: row.id, updated_at: row.updated_at }],
      action,
      note: `快捷操作：${action}`,
    })
    summarizeBatchResults(res.data || [], 1)
    await load()
    emit('issues-changed')
  } catch {
    MessagePlugin.error('操作失败，请刷新重试')
  } finally {
    bulkBusy.value = false
  }
}

async function permanentDeleteOne(row: OctoIssue) {
  bulkBusy.value = true
  try {
    await deleteTrashedIssue(row.id)
    MessagePlugin.success('已永久删除该回收站工单')
    await load()
    emit('issues-changed')
  } catch {
    MessagePlugin.error('永久删除失败（仅回收站中的工单支持永久删除）')
  } finally {
    bulkBusy.value = false
  }
}

async function archiveAllDoneOnPage() {
  if (!issues.value.length || bulkBusy.value) return
  bulkBusy.value = true
  try {
    const targets = issues.value.map((i) => ({ id: i.id, updated_at: i.updated_at }))
    const res = await batchIssues({ targets, action: 'archive', note: '一键归档已办结工单' })
    summarizeBatchResults(res.data || [], targets.length)
    await load()
    emit('issues-changed')
  } catch {
    MessagePlugin.error('批量归档失败')
  } finally {
    bulkBusy.value = false
  }
}

function summarizeBatchResults(results: OperationResult[], fallbackCount: number) {
  if (!results?.length) {
    MessagePlugin.success(`已处理 ${fallbackCount} 件问题`)
    return
  }
  const ok = results.filter((r) => r.state === 'updated').length
  const blocked = results.filter((r) => r.state === 'verification_required').length
  const conflicts = results.filter((r) => r.state === 'changed').length
  const failed = results.length - ok - blocked - conflicts
  const parts: string[] = []
  if (ok) parts.push(`成功 ${ok} 件`)
  if (blocked) parts.push(`${blocked} 件受严格三测门禁拦截（需逐件核验或切回轻量）`)
  if (conflicts) parts.push(`${conflicts} 件状态冲突或已被修改，请刷新后重试`)
  if (failed) parts.push(`未成功 ${failed} 件`)
  const text = parts.join('，') || `已处理 ${results.length} 件`
  if (blocked || conflicts || failed) MessagePlugin.warning(text)
  else MessagePlugin.success(text)
}

async function runBulk(action: string, extra?: { status?: string; contact_id?: string; note?: string }) {
  const targets = selectedRows.value.map((i) => ({ id: i.id, updated_at: i.updated_at }))
  if (!targets.length) return
  bulkBusy.value = true
  try {
    const res = await batchIssues({
      targets,
      action,
      status: extra?.status,
      contact_id: extra?.contact_id,
      note: extra?.note || `批量操作：${action}`,
    })
    summarizeBatchResults(res.data || [], targets.length)
    selectedKeys.value = []
    await load()
    emit('issues-changed')
  } catch {
    MessagePlugin.error('批量处理失败')
  } finally {
    bulkBusy.value = false
  }
}

function openBulkStatus() {
  bulkStatusModal.status = 'inprogress'
  bulkStatusModal.note = ''
  bulkStatusModal.open = true
}
async function submitBulkStatus() {
  await runBulk('status', {
    status: bulkStatusModal.status,
    note: bulkStatusModal.note.trim() || `批量更新状态为 ${statusLabels[bulkStatusModal.status] || bulkStatusModal.status}`,
  })
  bulkStatusModal.open = false
}

async function openBulkContact() {
  const kbId = sameSelectedKB.value
  if (!kbId) return
  const current = requests.begin('bulkContacts')
  bulkContactModal.contacts = []
  bulkContactModal.contactId = ''
  bulkContactModal.note = ''
  bulkContactModal.open = true
  bulkContactModal.loading = true
  try {
    const res = await listContacts(kbId)
    if (current() && sameSelectedKB.value === kbId && bulkContactModal.open) bulkContactModal.contacts = res.data || []
  } catch {
    if (current()) bulkContactModal.contacts = []
  } finally {
    if (current()) bulkContactModal.loading = false
  }
}
watch(sameSelectedKB, () => {
  requests.begin('bulkContacts')
  bulkContactModal.open = false
  bulkContactModal.contactId = ''
  bulkContactModal.contacts = []
})
async function submitBulkContact() {
  if (!sameSelectedKB.value || bulkContactModal.loading || !bulkContactModal.contacts.some(c => c.id === bulkContactModal.contactId)) return
  await runBulk('assign', {
    contact_id: bulkContactModal.contactId,
    note: bulkContactModal.note.trim() || '批量指定业务联系人',
  })
  bulkContactModal.open = false
}

function syncFromRouteQuery() {
  const h = typeof route.query.hint === 'string' ? route.query.hint : ''
  const v = typeof route.query.visibility === 'string' ? route.query.visibility : ''
  const st = typeof route.query.status === 'string' ? route.query.status : ''
  const kd = typeof route.query.kind === 'string' ? route.query.kind : ''
  if (v && ['open', 'mine', 'done', 'archive', 'trash'].includes(v)) {
    visibility.value = v as QueueKey
  } else if (v === 'active') {
    visibility.value = 'open'
  } else if (st === 'resolved' || st === 'closed') {
    visibility.value = 'done'
  }
  statusFilter.value = ['open', 'inprogress', 'resolved', 'closed'].includes(st) ? st : ''
  kindFilter.value = ['missing', 'bug', 'suggestion'].includes(kd) ? kd : ''
  hintFilter.value = ['unassigned', 'blocked', 'verify', 'reply', 'ready'].includes(h) ? h : ''
}

watch(
  () => [route.query.hint, route.query.visibility, route.query.status, route.query.kind],
  () => {
    syncFromRouteQuery()
    page.value = 1
    void load()
  },
)

defineExpose({ reload: load })
onMounted(() => {
  syncFromRouteQuery()
  void load()
})
</script>

<style scoped lang="less">
.iss-wrap { max-width: 1440px; margin: 0 auto; }
.panel-card { background: var(--td-bg-color-container); border: 1px solid var(--td-component-border); border-radius: var(--app-radius-lg); overflow: hidden; }
.panel-hd { display: flex; justify-content: space-between; align-items: center; gap: 10px; padding: 12px 16px; border-bottom: 1px solid var(--td-component-border); flex-wrap: wrap; }
.hd-left, .hd-right, .row-gap { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }

.seg { display: inline-flex; padding: 2px; border-radius: var(--app-radius-sm); background: var(--td-bg-color-secondarycontainer); border: 1px solid var(--td-component-border); }
.seg button { display: inline-flex; align-items: center; gap: 5px; height: 26px; padding: 0 10px; border: 0; border-radius: var(--app-radius-xs); background: transparent; color: var(--td-text-color-secondary); font-size: var(--app-text-md); cursor: pointer; }
.seg button[aria-pressed='true'] { background: var(--td-bg-color-container); color: var(--td-brand-color); font-weight: 600; }
.seg-cnt { font-size: var(--app-text-xs); padding: 0 5px; border-radius: var(--app-radius-pill); background: var(--td-bg-color-secondarycontainer); color: var(--td-text-color-secondary); }
.seg button[aria-pressed='true'] .seg-cnt { background: var(--td-brand-color-light); color: var(--td-brand-color); }

.hint-bar {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
  padding: 9px 16px;
  border-bottom: 1px solid var(--td-component-border);
  background: var(--td-bg-color-secondarycontainer);
}
.hchip {
  height: 25px;
  padding: 0 10px;
  border-radius: var(--app-radius-pill);
  border: 1px solid var(--td-component-border);
  background: var(--td-bg-color-container);
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-sm);
  cursor: pointer;
}
.hchip[aria-pressed='true'] {
  border-color: var(--td-brand-color);
  background: var(--td-brand-color-light);
  color: var(--td-brand-color);
  font-weight: 600;
}

.cell-title { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.title-txt { font-size: var(--app-text-md); color: var(--td-text-color-primary); }
.cell-sub { font-size: var(--app-text-sm); color: var(--td-text-color-placeholder); max-width: 420px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; margin-top: 2px; }

.st-cell { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.hint-pill {
  display: inline-flex;
  align-items: center;
  padding: 1px 7px;
  border-radius: var(--app-radius-pill);
  font-size: var(--app-text-xs);
  border: 1px dashed var(--td-component-border);
  background: var(--td-bg-color-secondarycontainer);
  color: var(--td-text-color-secondary);
}
.hint-pill.err { border-color: var(--td-error-color-4); background: var(--td-error-color-1); color: var(--td-error-color); }
.hint-pill.warn { border-color: var(--td-warning-color-4); background: var(--td-warning-color-1); color: var(--td-warning-color); }
.hint-pill.brand { border-color: var(--td-brand-color-4); background: var(--td-brand-color-light); color: var(--td-brand-color); }
.hint-pill.ok { border-color: var(--td-success-color-4); background: var(--td-success-color-1); color: var(--td-success-color); }

.kb-lbl { font-size: var(--app-text-md); font-weight: 500; }
.coord-tag { font-size: var(--app-text-md); font-weight: 500; color: var(--td-text-color-primary); }
.row-acts { display: flex; gap: 4px; justify-content: flex-end; align-items: center; }
.pager-bar { display: flex; justify-content: flex-end; padding: 12px 16px; border-top: 1px solid var(--td-component-border); }
.mt2 { margin-top: 2px; }
.err-txt { color: var(--td-error-color); font-weight: 600; }
.ok-txt { color: var(--td-success-color); }
.mini { font-size: var(--app-text-sm); color: var(--td-text-color-placeholder); }

.float-bar {
  position: fixed;
  bottom: 20px;
  left: 50%;
  transform: translateX(-50%);
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  padding: 9px 16px;
  border-radius: var(--app-radius-lg);
  background: var(--td-text-color-primary);
  color: var(--td-bg-color-container);
  z-index: 40;
  box-shadow: 0 12px 32px rgba(0, 0, 0, 0.22);
}
.float-cancel { color: var(--td-bg-color-container); }
.drawer-hd { display: flex; justify-content: space-between; align-items: center; gap: 10px; width: 100%; padding-right: 16px; }
.grid10 { display: grid; gap: 10px; }
.fld { display: grid; gap: 5px; font-size: var(--app-text-md); color: var(--td-text-color-secondary); }
</style>
