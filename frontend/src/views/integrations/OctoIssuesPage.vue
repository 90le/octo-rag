<template>
  <div class="ops-shell">
    <header class="ops-hd">
      <div class="ops-brand">
        <h1>知识运营</h1>
        <t-tag size="small" theme="primary" variant="light">Octo 渠道</t-tag>
      </div>
      <nav class="ops-tabs" aria-label="知识运营导航">
        <router-link :to="{ name: 'knowledgeOperations' }" :aria-current="activeView === 'overview' ? 'page' : undefined">
          总览
        </router-link>
        <router-link :to="{ name: 'knowledgeQuality' }" :aria-current="activeView === 'quality' ? 'page' : undefined">
          问答质量
          <span v-if="counts.pendingQA" class="cnt hot">{{ counts.pendingQA }}</span>
        </router-link>
        <router-link :to="{ name: 'knowledgeIssues' }" :aria-current="activeView === 'issues' || activeView === 'issueDetail' ? 'page' : undefined">
          问题列表
          <span v-if="counts.openIssues" class="cnt">{{ counts.openIssues }}</span>
        </router-link>
        <router-link :to="{ name: 'knowledgeReports' }" :aria-current="activeView === 'reports' ? 'page' : undefined">
          运营报告
          <span v-if="counts.pendingReports" class="cnt hot">{{ counts.pendingReports }}</span>
        </router-link>
      </nav>
      <div class="ops-hd-r">
        <t-button size="small" variant="outline" @click="settingsOpen = true">复核设置</t-button>
        <t-button size="small" theme="primary" variant="outline" @click="openNewIssue">+ 手工登记问题</t-button>
      </div>
    </header>

    <OctoScopeBar
      v-if="workspaceReady && activeView !== 'issueDetail'"
      :scopes="scopes"
      :kbs="kbs"
      :bots="bots"
      :coverage="coverage"
      :summary-text="`${counts.pendingQA} 条待审 · ${counts.openIssues} 件在办`"
      @change="reloadActiveView"
    />

    <main v-if="workspaceReady" class="ops-body" :class="{ 'no-pad': activeView === 'quality' }">
      <OctoWorkbenchView
        v-if="activeView === 'overview'"
        :key="`${workspaceKey}:overview`"
        ref="workbenchRef"
        @counts-updated="onCounts"
        @coverage-updated="onCoverage"
        @open-settings="settingsOpen = true"
      />
      <OctoQualitySplitView
        v-else-if="activeView === 'quality'"
        :key="`${workspaceKey}:quality`"
        ref="qualityRef"
        :kbs="kbs"
        @open-settings="settingsOpen = true"
        @counts-stale="refreshCounts"
      />
      <OctoIssueDetailView
        v-else-if="activeView === 'issueDetail'"
        :key="`${workspaceKey}:detail:${route.params.issueId}`"
        :kbs="kbs"
        @updated="refreshCounts"
        @deleted="refreshCounts"
      />
      <OctoReportsCenterView
        v-else-if="activeView === 'reports'"
        :key="`${workspaceKey}:reports`"
        ref="reportsRef"
        :kbs="kbs"
        :bots="bots"
        :scopes="scopes"
        @runs-updated="onRunsUpdated"
      />
      <OctoIssuesListView
        v-else
        :key="`${workspaceKey}:issues`"
        ref="issuesRef"
        :kbs="kbs"
        :scopes="scopes"
        @new-issue="openNewIssue"
        @issues-changed="refreshCounts"
      />
    </main>

    <OctoSettingsDrawer :key="workspaceKey" v-model:visible="settingsOpen" @saved="reloadActiveView" />

    <!-- Console Manual Issue Creation Modal -->
    <t-dialog
      :key="workspaceKey"
      v-model:visible="newIssueOpen"
      header="手工登记知识问题"
      width="600px"
      :confirm-btn="{ content: '确认登记并打开', loading: creatingIssue }"
      @confirm="submitManualIssue"
    >
      <div class="new-iss-form">
        <label class="fld">
          <span>问题标题 *</span>
          <t-input v-model="manualForm.title" :maxlength="300" placeholder="简明概括知识缺口、错答口径或改进建议" />
        </label>
        <div class="two-col">
          <label class="fld">
            <span>所属产品知识库 *</span>
            <t-select
              v-model="manualForm.kbId"
              :options="kbSelectOptions"
              filterable
              placeholder="选择知识库"
            />
          </label>
          <label class="fld">
            <span>问题类型 *</span>
            <t-select v-model="manualForm.kind" :options="kindOptions" />
          </label>
        </div>
        <label class="fld">
          <span>关联 Octo 群 / 子区（可选）</span>
          <t-select
            v-model="manualForm.scopeId"
            :options="scopeSelectOptions"
            clearable
            filterable
            placeholder="留空记为控制台手工登记"
          />
        </label>
        <label class="fld">
          <span>用于复测的原问题（可选，默认使用标题）</span>
          <t-input v-model="manualForm.originalMessage" :maxlength="1000" placeholder="填入希望复测验证的典型业务提问" />
        </label>
        <label class="fld">
          <span>问题描述 / 核实结论</span>
          <t-textarea v-model="manualForm.description" :maxlength="4000" :autosize="{ minRows: 3, maxRows: 6 }" placeholder="补充冲突条款、期望口径或需新增的资料范围" />
        </label>
        <t-checkbox v-model="manualForm.claimSelf">自动认领为我跟进的工单（加入「我跟进的」视图）</t-checkbox>
      </div>
    </t-dialog>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { MessagePlugin } from 'tdesign-vue-next'
import { listAllIMChannels } from '@/api/agent'
import { listKnowledgeBases } from '@/api/knowledge-base'
import { listScopes, type OctoScope } from '@/api/octo'
import { createConsoleIssue, listAllReportRuns, workbenchSummary, type IssueKind } from '@/api/octo-business'
import { useAuthStore } from '@/stores/auth'
import OctoScopeBar from './ops/OctoScopeBar.vue'
import OctoSettingsDrawer from './ops/OctoSettingsDrawer.vue'
import OctoWorkbenchView from './ops/OctoWorkbenchView.vue'
import OctoQualitySplitView from './ops/OctoQualitySplitView.vue'
import OctoIssuesListView from './ops/OctoIssuesListView.vue'
import OctoIssueDetailView from './ops/OctoIssueDetailView.vue'
import OctoReportsCenterView from './ops/OctoReportsCenterView.vue'
import { bindOpsWorkspace, opsScope, resolveScopeQuery } from './ops/useOctoOpsScope'

const route = useRoute()
const router = useRouter()
const auth = useAuthStore()

const activeView = computed(() => {
  if (route.name === 'knowledgeOperations') return 'overview'
  if (route.name === 'knowledgeQuality') return 'quality'
  if (route.name === 'knowledgeReports') return 'reports'
  if (route.name === 'knowledgeIssueDetail') return 'issueDetail'
  return 'issues'
})
const workspaceKey = computed(() => String(auth.effectiveTenantId || ''))
const workspaceReady = ref(Boolean(workspaceKey.value))
let generation = 0
bindOpsWorkspace(workspaceKey.value)
onBeforeUnmount(() => { generation++ })

const scopes = ref<OctoScope[]>([])
const kbs = ref<Array<{ id: string; name: string }>>([])
const bots = ref<Array<{ id: string; name: string }>>([])
const settingsOpen = ref(false)
const counts = reactive({ pendingQA: 0, openIssues: 0, pendingReports: 0 })
const coverage = ref<{ sampleSize: number; analyzedCount: number; truncated: boolean } | null>(null)

const workbenchRef = ref<{ reload: () => void } | null>(null)
const qualityRef = ref<{ reload: () => void } | null>(null)
const issuesRef = ref<{ reload: () => void } | null>(null)
const reportsRef = ref<{ reload: () => void } | null>(null)

const newIssueOpen = ref(false)
const creatingIssue = ref(false)
const blankIssue = () => ({
  title: '',
  kbId: '',
  kind: 'missing' as IssueKind,
  scopeId: '',
  originalMessage: '',
  description: '',
  claimSelf: true,
})
const manualForm = reactive(blankIssue())

const kbSelectOptions = computed(() =>
  kbs.value.filter((k) => !k.name.startsWith('__')).map((k) => ({ label: k.name, value: k.id })),
)
const scopeSelectOptions = computed(() =>
  scopes.value.map((sc) => ({
    label: sc.subarea_id ? `子区 · ${sc.display_name}` : `主群 · ${sc.display_name}`,
    value: sc.id,
  })),
)
const kindOptions = [
  { value: 'missing', label: '知识缺口' },
  { value: 'bug', label: 'Bug / 错答反馈' },
  { value: 'suggestion', label: '优化建议' },
]

function onCounts(v: { pendingQA: number; openIssues: number }) {
  counts.pendingQA = v.pendingQA
  counts.openIssues = v.openIssues
}

function onCoverage(v: { sampleSize: number; analyzedCount: number; truncated: boolean }) {
  coverage.value = v
}

let reportCountVersion = 0
function onRunsUpdated(attentionCount: number) {
  reportCountVersion++
  counts.pendingReports = attentionCount
}

function reloadActiveView() {
  workbenchRef.value?.reload()
  qualityRef.value?.reload()
  issuesRef.value?.reload()
  reportsRef.value?.reload()
}

async function refreshCounts() {
  const version = generation
  // Mounted OctoWorkbenchView already fetches workbenchSummary for 'overview'
  // and keeps parent counts/coverage updated via @counts-updated / @coverage-updated.
  const needSummary = activeView.value !== 'overview'
  const countVersion = ++reportCountVersion
  const [wbRes, runsRes] = await Promise.allSettled([
    needSummary ? workbenchSummary(resolveScopeQuery(opsScope)) : Promise.resolve(null),
    // The reports view emits the tenant-wide total with its own page.
    // Elsewhere fetch just one row to read the same aggregate.
    activeView.value === 'reports' ? Promise.resolve(null) : listAllReportRuns('', '', 0, 1),
  ])
  if (version !== generation) return
  if (wbRes.status === 'fulfilled' && wbRes.value && wbRes.value.data) {
    const d = wbRes.value.data
    counts.pendingQA = d.pending_qa || 0
    counts.openIssues = d.open_issues || 0
    coverage.value = {
      sampleSize: d.sample_size ?? d.kpis.total_questions ?? 0,
      analyzedCount: d.kpis.analyzed_count ?? 0,
      truncated: Boolean(d.truncated),
    }
  }
  if (countVersion === reportCountVersion && runsRes.status === 'fulfilled' &&
      typeof runsRes.value?.attention_total === 'number') {
    counts.pendingReports = runsRes.value.attention_total
  }
}

function openNewIssue() {
  if (creatingIssue.value) return
  Object.assign(manualForm, blankIssue())
  manualForm.kbId = opsScope.lockedKbId || opsScope.kbId || kbSelectOptions.value[0]?.value || ''
  manualForm.scopeId = opsScope.sourceValue.startsWith('scope:') ? opsScope.sourceValue.slice(6) : ''
  newIssueOpen.value = true
}

async function submitManualIssue() {
  if (!newIssueOpen.value || creatingIssue.value) return
  const version = generation
  if (!manualForm.title.trim() || !manualForm.kbId) {
    MessagePlugin.warning('请填写问题标题并选择所属产品知识库')
    return
  }
  creatingIssue.value = true
  try {
    const res = await createConsoleIssue({
      title: manualForm.title.trim(),
      knowledge_base_id: manualForm.kbId,
      kind: manualForm.kind,
      scope_id: manualForm.scopeId || undefined,
      original_message: manualForm.originalMessage.trim() || undefined,
      description: manualForm.description.trim() || undefined,
      claim_self: manualForm.claimSelf,
    })
    if (version !== generation) return
    newIssueOpen.value = false
    MessagePlugin.success('已登记新问题，正在进入工单工作台')
    void refreshCounts()
    router.push({ name: 'knowledgeIssueDetail', params: { issueId: res.data.id } })
  } catch {
    if (version === generation) MessagePlugin.error('手工登记问题失败，请检查所选知识库与权限')
  } finally {
    if (version === generation) creatingIssue.value = false
  }
}

async function loadMeta() {
  if (!workspaceKey.value) return
  const version = generation
  const [scRes, kbRes, chRes] = await Promise.allSettled([
    listScopes(),
    listKnowledgeBases(),
    listAllIMChannels(),
  ])
  if (version !== generation) return
  if (scRes.status === 'fulfilled') scopes.value = scRes.value.data || []
  if (kbRes.status === 'fulfilled') {
    const raw = (kbRes.value as unknown as { data?: Array<{ id: string; name: string }> })?.data || []
    kbs.value = raw
  }
  if (chRes.status === 'fulfilled') {
    bots.value = (chRes.value.data || [])
      .filter((c) => c.platform === 'octo')
      .map((c) => ({ id: c.id, name: c.name || c.bot_identity || c.id }))
  }
  await refreshCounts()
}

watch(
  () => route.query.kbId,
  (val) => {
    opsScope.lockedKbId = typeof val === 'string' ? val : ''
    if (opsScope.lockedKbId) opsScope.kbId = opsScope.lockedKbId
  },
  { immediate: true },
)

watch(workspaceKey, async (key) => {
  const version = ++generation
  workspaceReady.value = false
  bindOpsWorkspace(key)
  scopes.value = []
  kbs.value = []
  bots.value = []
  coverage.value = null
  Object.assign(counts, { pendingQA: 0, openIssues: 0, pendingReports: 0 })
  settingsOpen.value = false
  newIssueOpen.value = false
  creatingIssue.value = false
  Object.assign(manualForm, blankIssue())
  await nextTick()
  if (!key || version !== generation) return
  // Remove tenant-bound IDs before mounting children that issue requests in onMounted.
  const leaveIssue = activeView.value === 'issueDetail'
  if (leaveIssue || route.query.kbId != null || route.query.schedule_id != null) {
    const query = { ...route.query }
    delete query.kbId
    delete query.schedule_id
    await router.replace(leaveIssue ? { name: 'knowledgeIssues', query } : { query })
  }
  if (version !== generation) return
  workspaceReady.value = true
  void loadMeta()
}, { flush: 'sync' })

onMounted(loadMeta)
</script>

<style scoped lang="less">
.ops-shell {
  display: flex;
  flex-direction: column;
  height: 100%;
  min-width: 0;
  background: var(--td-bg-color-page);
  color: var(--td-text-color-primary);
}
.ops-hd {
  flex: 0 0 auto;
  display: flex;
  align-items: center;
  gap: 14px;
  height: 54px;
  padding: 0 20px;
  background: var(--td-bg-color-container);
  border-bottom: 1px solid var(--td-component-border);
}
.ops-brand {
  display: flex;
  align-items: center;
  gap: 8px;
  white-space: nowrap;
  h1 { margin: 0; font-size: var(--app-text-xl); font-weight: 700; }
}
.ops-tabs {
  display: flex;
  align-items: center;
  gap: 4px;
  height: 100%;
  overflow-x: auto;
}
.ops-tabs a {
  position: relative;
  display: inline-flex;
  align-items: center;
  gap: 6px;
  height: 100%;
  padding: 0 12px;
  color: var(--td-text-color-secondary);
  text-decoration: none;
  font-size: var(--app-text-base);
  white-space: nowrap;
}
.ops-tabs a:hover { color: var(--td-brand-color); }
.ops-tabs a[aria-current='page'] {
  color: var(--td-brand-color);
  font-weight: 600;
}
.ops-tabs a[aria-current='page']::after {
  content: '';
  position: absolute;
  left: 10px;
  right: 10px;
  bottom: 0;
  height: 2.5px;
  border-radius: var(--app-radius-xs) var(--app-radius-xs) 0 0;
  background: var(--td-brand-color);
}
.cnt {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  min-width: 18px;
  height: 18px;
  padding: 0 5px;
  border-radius: var(--app-radius-pill);
  background: var(--td-bg-color-secondarycontainer);
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-xs);
  font-weight: 600;
}
.cnt.hot {
  background: var(--td-error-color-1);
  color: var(--td-error-color);
}
.ops-hd-r { margin-left: auto; display: flex; align-items: center; gap: 8px; }
.ops-body { flex: 1; min-height: 0; overflow-y: auto; padding: 18px 22px 64px; }
.ops-body.no-pad { padding: 0; overflow: hidden; display: flex; flex-direction: column; }
.new-iss-form { display: grid; gap: 12px; }
.two-col { display: grid; grid-template-columns: 1fr 1fr; gap: 10px; }
.fld { display: grid; gap: 5px; font-size: var(--app-text-md); color: var(--td-text-color-secondary); }
@media (max-width: 640px) {
  .two-col { grid-template-columns: 1fr; }
}
</style>
