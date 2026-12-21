<template>
  <t-loading :loading="loading" class="wb-root">
    <t-alert v-if="error" theme="error" class="mb12">
      {{ error }}
      <t-button variant="text" size="small" @click="load">重试</t-button>
    </t-alert>

    <div v-if="summary" class="wb-wrap">
      <!-- Top Actionable Alert Strip -->
      <div v-if="hasAlerts" class="alert-stack">
        <div v-if="summary.alerts.interrupted_count || summary.alerts.failed_ai_reviews" class="alert-bar err">
          <div class="alert-l">
            <t-tag theme="danger" size="small" variant="dark">质量异常</t-tag>
            <span>
              <strong>{{ summary.alerts.interrupted_count }} 轮对话中断 · {{ summary.alerts.failed_ai_reviews }} 条 AI 复核失败</strong>
              <span class="mini-inline">（R06：故障与中断默认按技术问题排查，不直接归为知识缺口）</span>
            </span>
          </div>
          <div class="row-gap">
            <t-button v-if="summary.alerts.failed_ai_reviews" size="small" variant="outline" :loading="retryingAI" @click="retryFailedNow">
              重跑失败复核
            </t-button>
            <t-button theme="primary" size="small" @click="goQuality('abnormal')">直达排查</t-button>
          </div>
        </div>
        <div v-if="summary.alerts.uncertain_deliveries" class="alert-bar err">
          <div class="alert-l">
            <t-tag theme="danger" size="small" variant="dark">送达待核对</t-tag>
            <span>
              <strong>{{ summary.alerts.uncertain_deliveries }} 条渠道回告或报告投递处于「送达未确认」状态</strong>
              <span class="mini-inline">（严禁自动重发，请先核对 Octo 原会话）</span>
            </span>
          </div>
          <t-button size="small" theme="primary" variant="outline" @click="router.push({ name: 'knowledgeReports', query: { tab: 'history', status: 'uncertain' } })">
            核对回执
          </t-button>
        </div>
        <div v-if="summary.alerts.partial_sync_kbs.length" class="alert-bar warn">
          <div class="alert-l">
            <t-tag theme="warning" size="small" variant="dark">同步告警</t-tag>
            <span>
              <strong>{{ summary.alerts.partial_sync_kbs.map((k) => k.name).join('、') }}</strong>
              近 14 天存在本地目录部分同步失败或残留 disabled 文档
            </span>
          </div>
          <t-button size="small" variant="outline" @click="openSyncDiag('')">查看同步诊断</t-button>
        </div>
      </div>

      <t-alert v-if="summary.truncated" theme="warning" :close="false">
        当前时间窗口问答样本已触及 12,000 条候选上限，建议缩小时间窗或按具体群/知识库聚焦查看完整明细。
      </t-alert>

      <!-- 4 Equal-Window Core KPI Cards -->
      <div class="kpi-grid">
        <button type="button" class="kpi" @click="goQuality('all')">
          <div class="kpi-top">
            <span>文字问答（{{ windowLabel }}）</span>
            <span class="lnk">查看明细 →</span>
          </div>
          <div class="kpi-mid">
            <div class="kpi-val">
              {{ totalQuestions }}<small>条 · {{ summary.kpis.unique_users ?? 0 }} 人</small>
            </div>
            <t-tag size="small" :theme="deltaTheme" variant="light">{{ deltaText }}</t-tag>
          </div>
          <div class="kpi-foot">前等长窗口 {{ summary.kpis.prev_questions ?? 0 }} 条 · AI 已析 {{ coveragePct }}%</div>
        </button>

        <button type="button" class="kpi" @click="goQuality('attention')">
          <div class="kpi-top">
            <span>待关注问答样本</span>
            <span class="lnk">去研判 →</span>
          </div>
          <div class="kpi-mid">
            <div class="kpi-val">{{ summary.kpis.attention_count ?? summary.pending_qa }}<small>条待处置</small></div>
            <t-tag size="small" theme="warning" variant="light">AI 建议处理 {{ summary.kpis.ai_process_count }}</t-tag>
          </div>
          <div class="kpi-foot">
            反复未答 {{ summary.kpis.repeated_count ?? 0 }} · 异常/不可读 {{ (summary.kpis.interrupted_count || 0) + (summary.kpis.unreadable_count || 0) }}
          </div>
        </button>

        <button type="button" class="kpi" @click="router.push({ name: 'knowledgeIssues' })">
          <div class="kpi-top">
            <span>问题新增 · 解决 · 积压</span>
            <span class="lnk">问题列表 →</span>
          </div>
          <div class="kpi-tri">
            <div><small>期内新增</small><b>{{ summary.kpis.window_opened_issues ?? 0 }}</b></div>
            <div><small>期内解决</small><b class="ok-txt">{{ summary.kpis.window_resolved_issues ?? 0 }}</b></div>
            <div><small>当前积压</small><b :class="{ 'warn-txt': summary.open_issues > 0 }">{{ summary.open_issues }}</b></div>
          </div>
          <div class="kpi-foot">我跟进的（协调人） {{ summary.kpis.mine_issues ?? 0 }} 件 · 联系人留空不阻断</div>
        </button>

        <button type="button" class="kpi" @click="goIssues('verify')">
          <div class="kpi-top">
            <span>复测核验 & 渠道回告</span>
            <span class="lnk">核对闭环 →</span>
          </div>
          <div class="kpi-mid">
            <div class="kpi-val">
              {{ summary.kpis.retest_verified ?? 0 }} / {{ summary.kpis.retest_total ?? 0 }}<small>已核验</small>
            </div>
            <t-tag size="small" :theme="(summary.kpis.unsent_reply_issues || 0) > 0 ? 'danger' : 'success'" variant="light">
              待回告 {{ summary.kpis.unsent_reply_issues ?? 0 }}
            </t-tag>
          </div>
          <div class="kpi-foot">
            复测待结论 {{ summary.kpis.retest_pending ?? 0 }} · 已回告 {{ summary.kpis.replied_issues }} 件
          </div>
        </button>
      </div>

      <!-- Row 2: Closed-Loop Flow + Prioritized Action Stream -->
      <div class="wb-grid">
        <section class="panel-card">
          <div class="panel-hd">
            <div>
              <h3>问答到解决闭环流转</h3>
              <small>按证据、复测与回告推导「下一步提示」，绝不自动改动问题四态；点击任一环节直达同筛选明细</small>
            </div>
          </div>
          <div class="panel-bd grid12">
            <div class="flow-steps">
              <button type="button" class="step-lnk" @click="goQuality('attention')">
                ① 待关注问答 <b class="brand-txt">{{ summary.pending_qa }}</b> 条
              </button>
              <span class="arrow">→</span>
              <span class="mini">② 当前未办结问题 <b style="color: var(--td-text-color-primary)">{{ summary.open_issues }}</b> 件</span>
              <span class="arrow">→</span>
              <button type="button" class="step-lnk ok-txt" @click="router.push({ name: 'knowledgeIssues', query: { visibility: 'done' } })">
                ③ 期内已解决 <b>{{ summary.kpis.window_resolved_issues ?? 0 }}</b> 件
              </button>
            </div>

            <div v-if="activeBucketTotal > 0" class="flow-bar" role="group" aria-label="问题下一步分布">
              <button
                v-for="b in flowBuckets"
                v-show="b.count > 0"
                :key="b.key"
                type="button"
                class="flow-seg"
                :class="b.cls"
                :style="{ flex: b.count }"
                :title="`${b.name}：${b.count} 件`"
                @click="goIssues(b.key)"
              >
                {{ b.count }}
              </button>
            </div>
            <div v-else class="mini" style="padding: 12px 0; text-align: center">当前筛选范围内无未办结积压问题</div>

            <div class="bucket-legend">
              <button
                v-for="b in flowBuckets"
                :key="b.key"
                type="button"
                class="bucket-card"
                @click="goIssues(b.key)"
              >
                <div class="b-top">
                  <span class="dot" :class="b.dotCls" />
                  <b>{{ b.name }} ({{ b.count }})</b>
                </div>
                <span class="b-desc">{{ b.desc }}</span>
              </button>
            </div>
          </div>
        </section>

        <section class="panel-card">
          <div class="panel-hd">
            <div>
              <h3>今日优先决策队列</h3>
              <small>按阻塞风险排序，打通研判与工单闭环</small>
            </div>
            <div class="pills">
              <button
                v-for="tab in streamTabs"
                :key="tab.v"
                type="button"
                class="pill-btn"
                :aria-pressed="streamFilter === tab.v"
                @click="streamFilter = tab.v"
              >
                {{ tab.label }}
              </button>
            </div>
          </div>
          <div class="agent-strip">
            <span class="mini">AI Agent 助手：一键预览高置信分流方案或立即启动一轮后台复核</span>
            <div class="row-gap">
              <t-button size="small" variant="outline" :loading="retryingAI" @click="triggerScanNow">
                立即 AI 扫描
              </t-button>
              <t-button size="small" theme="primary" variant="outline" @click="router.push({ name: 'knowledgeQuality', query: { triage: '1' } })">
                ⚡ AI Agent 智能分流
              </t-button>
            </div>
          </div>
          <div v-if="filteredStream.length" class="stream-list">
            <div v-for="item in filteredStream.slice(0, 7)" :key="`${item.kind}-${item.id}`" class="stream-row">
              <span class="dot" :class="item.badge_tone" />
              <div class="min0">
                <div class="stream-title">
                  <span class="ellipsis">{{ item.title }}</span>
                  <t-tag size="small" variant="light" :theme="tagTheme(item.badge_tone)">{{ item.badge }}</t-tag>
                </div>
                <div class="stream-sub">{{ item.sub_text }}</div>
              </div>
              <div class="stream-meta">
                <b>{{ item.meta_top }}</b>
                <span>{{ item.meta_sub }}</span>
              </div>
              <div class="stream-acts">
                <t-button
                  v-if="item.kind === 'qa'"
                  size="small"
                  variant="text"
                  :loading="dismissingId === item.id"
                  @click="quickDismissQA(item)"
                >
                  无需处理
                </t-button>
                <t-button
                  size="small"
                  :theme="item.primary ? 'primary' : 'default'"
                  :variant="item.primary ? 'base' : 'outline'"
                  :loading="convertingId === item.id"
                  @click="handleAction(item)"
                >
                  {{ item.cta }}
                </t-button>
              </div>
            </div>
          </div>
          <t-empty v-else description="当前筛选范围内暂无阻塞决策项" style="padding: 32px 0" />
        </section>
      </div>

      <!-- Row 3: Dual-Window Trend Chart + Hot Asks / Topics / Similar -->
      <div class="wb-grid">
        <section class="panel-card">
          <div class="panel-hd">
            <div>
              <h3>每日提问与待关注趋势</h3>
              <small v-if="activeDay">
                {{ activeDay.label }}：文字问答 <b>{{ activeDay.count }}</b> 条 · 待关注 <b>{{ activeDay.attention }}</b> 条 · 前等长窗口同日 {{ activeDay.prev_count }} 条
              </small>
            </div>
            <div class="chart-legend">
              <span><i class="lg-bar" />本期文字问答</span>
              <span><i class="lg-att" />待关注信号</span>
              <span><i class="lg-prev" />前等长窗口</span>
            </div>
          </div>
          <div class="panel-bd">
            <svg v-if="chartDays.length" class="trend-svg" viewBox="0 0 640 190" role="img" aria-label="每日问答趋势图">
              <g v-for="g in chartGrids" :key="g.val">
                <line class="gl" x1="36" :y1="g.y" x2="628" :y2="g.y" />
                <text x="30" :y="g.y + 4" text-anchor="end">{{ g.val }}</text>
              </g>
              <polyline v-if="prevPolyline" class="prev-line" :points="prevPolyline" />
              <g v-for="(d, idx) in chartBars" :key="d.label" @mouseenter="selectedDayIdx = idx" @click="selectedDayIdx = idx">
                <rect class="bar-main" :x="d.x" :y="d.y" :width="d.w" :height="d.h" rx="2">
                  <title>{{ d.label }}：问答 {{ d.count }} 条，待关注 {{ d.attention }} 条（前周期 {{ d.prev_count }} 条）</title>
                </rect>
                <rect v-if="d.attH > 0" class="bar-att" :x="d.x" :y="d.attY" :width="d.w" :height="d.attH" rx="1" />
                <text v-if="d.showLabel" :x="d.cx" y="182" text-anchor="middle">{{ d.label }}</text>
              </g>
            </svg>
            <t-empty v-else description="当前时间窗口暂无问答趋势数据" style="padding: 28px 0" />
          </div>
        </section>

        <section class="panel-card">
          <div class="panel-hd">
            <h3>热点与问法聚合</h3>
            <div class="pills">
              <button type="button" class="pill-btn" :aria-pressed="rankTab === 'hot'" @click="rankTab = 'hot'">
                高频问法 ({{ summary.hot_questions.length }})
              </button>
              <button type="button" class="pill-btn" :aria-pressed="rankTab === 'topics'" @click="rankTab = 'topics'">
                业务主题 ({{ (summary.topics || []).length }})
              </button>
              <button type="button" class="pill-btn" :aria-pressed="rankTab === 'similar'" @click="rankTab = 'similar'">
                相似候选 ({{ (summary.similar || []).length }})
              </button>
            </div>
          </div>
          <div class="panel-bd">
            <template v-if="rankTab === 'hot'">
              <button
                v-for="(hq, idx) in summary.hot_questions.slice(0, 6)"
                :key="hq.id"
                type="button"
                class="hot-row"
                @click="router.push({ name: 'knowledgeQuality', query: { sample: hq.id, filter: 'all' } })"
              >
                <div class="hot-l">
                  <span class="rank" :class="{ top: idx < 3 }">{{ idx + 1 }}</span>
                  <div class="min0">
                    <span class="hot-q">{{ hq.question }}</span>
                    <span class="mini">
                      {{ hq.knowledge_base_name || '多库' }} · {{ hq.source_type }}
                      <span v-if="hq.gaps" class="warn-txt"> · 疑似未答 {{ hq.gaps }} 次</span>
                    </span>
                  </div>
                </div>
                <div class="hot-r">
                  <b>{{ hq.count }} 次</b>
                  <span class="mini">{{ hq.users }} 人</span>
                </div>
              </button>
              <t-empty v-if="!summary.hot_questions.length" description="当前窗口暂无高频问法" />
            </template>

            <template v-else-if="rankTab === 'topics'">
              <button
                v-for="tp in (summary.topics || []).slice(0, 6)"
                :key="tp.label"
                type="button"
                class="hot-row"
                @click="router.push({ name: 'knowledgeQuality', query: { topic: tp.label, filter: 'all' } })"
              >
                <div class="hot-l">
                  <div class="min0">
                    <span class="hot-q">{{ tp.label }}</span>
                    <span class="mini">点击查看该业务主题的全部问答样本</span>
                  </div>
                </div>
                <div class="hot-r"><b>{{ tp.count }} 条</b></div>
              </button>
              <t-empty v-if="!(summary.topics || []).length" description="暂未归类业务主题（可在问答质量页批量设置主题）" />
            </template>

            <template v-else>
              <button
                v-for="(pair, idx) in (summary.similar || []).slice(0, 5)"
                :key="idx"
                type="button"
                class="hot-row"
                @click="router.push({ name: 'knowledgeQuality', query: { tab: 'insight' } })"
              >
                <div class="hot-l">
                  <div class="min0">
                    <span class="hot-q">{{ pair.a.question }} ↔ {{ pair.b.question }}</span>
                    <span class="mini">同授权范围相似问法候选，点击前往归并或分列</span>
                  </div>
                </div>
                <div class="hot-r"><b>{{ pair.a.count + pair.b.count }} 次</b></div>
              </button>
              <t-empty v-if="!(summary.similar || []).length" description="当前窗口暂无跨组相似问法候选" />
            </template>
          </div>
        </section>
      </div>

      <!-- Row 4: Knowledge Base Asset & Sync Health Matrix -->
      <section class="panel-card">
        <div class="panel-hd">
          <div>
            <h3>有效知识库资产与同步健康矩阵</h3>
            <small>
              共 {{ summary.kpis.kb_count }} 个知识库 · {{ summary.kpis.wiki_pages }} 篇 Wiki · {{ summary.kpis.pptx_count }} PPT / {{ summary.kpis.xlsx_count }} 表格 · 联系人可在知识库页按需维护
            </small>
          </div>
          <t-button size="small" variant="outline" @click="openSyncDiag('')">同步健康诊断</t-button>
        </div>
        <t-table :data="summary.kb_health" :columns="kbColumns" row-key="id" size="small" empty="暂无知识库统计">
          <template #name="{ row }">
            <div class="kb-name">{{ row.name }}</div>
            <div class="mini">{{ row.sync_note }}{{ row.last_sync_at ? ` · 最近同步 ${row.last_sync_at}` : '' }}</div>
          </template>
          <template #assets="{ row }">
            <span>{{ row.docs }} 篇（PPT {{ row.pptx }} / 表 {{ row.xlsx }}）· {{ row.wiki_pages }} Wiki</span>
            <span v-if="row.disabled" class="warn-txt"> · disabled {{ row.disabled }}</span>
          </template>
          <template #unreadable="{ row }">
            <span v-if="row.unreadable_sources" class="warn-txt">{{ row.unreadable_sources }} 条不可读</span>
            <span v-else class="mini">0</span>
          </template>
          <template #contact="{ row }">
            <span v-if="row.default_contact">{{ row.default_contact }}</span>
            <span v-else class="mini">未配置（可选）</span>
          </template>
          <template #sync_status="{ row }">
            <t-tag
              v-if="row.sync_status === 'partial' || row.sync_status === 'failed'"
              theme="warning"
              variant="light"
              size="small"
              style="cursor: pointer"
              @click="openSyncDiag(row.id)"
            >
              部分失败 ({{ row.partial_runs_14d }})
            </t-tag>
            <t-tag v-else-if="row.wiki_pages <= 1 && row.docs > 0" theme="primary" variant="light" size="small">Wiki 待补</t-tag>
            <t-tag v-else theme="success" variant="light" size="small">健康</t-tag>
          </template>
          <template #actions="{ row }">
            <t-button size="small" variant="text" theme="primary" :disabled="Boolean(opsScope.lockedKbId)" @click="focusKB(row.id)">
              聚焦
            </t-button>
          </template>
        </t-table>
      </section>
    </div>

    <t-dialog v-model:visible="syncDialogVisible" header="本地目录同步与资产健康诊断" :footer="false" width="620px">
      <div class="diag-list">
        <t-alert
          v-for="kb in diagKBs"
          :key="kb.id"
          :theme="kb.sync_status === 'ok' ? 'success' : 'warning'"
          :close="false"
        >
          <strong>{{ kb.name }}</strong>（{{ kb.schedule || '定时同步' }} · 最近 {{ kb.last_sync_at || '未知' }}）
          <div class="mini">
            {{ kb.sync_note }} · 近 14 天部分/失败 {{ kb.partial_runs_14d }} 次 · disabled 文档 {{ kb.disabled }} 篇 · 绑定区域 {{ kb.scope_count ?? 0 }} 个
          </div>
        </t-alert>
      </div>
    </t-dialog>
  </t-loading>
</template>

<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useRouter } from 'vue-router'
import { MessagePlugin } from 'tdesign-vue-next'
import { useOpsRequests } from './useOpsRequests'
import {
  batchQuality,
  convertQualityToIssue,
  runQualityNow,
  workbenchSummary,
  type WorkbenchActionItem,
  type WorkbenchSummary,
} from '@/api/octo-business'
import { opsScope, resolveScopeQuery } from './useOctoOpsScope'

const emit = defineEmits<{
  'counts-updated': [{ pendingQA: number; openIssues: number }]
  'coverage-updated': [{ sampleSize: number; analyzedCount: number; truncated: boolean }]
  'open-settings': []
}>()
const router = useRouter()
const requests = useOpsRequests()

const loading = ref(false)
const error = ref('')
const summary = ref<WorkbenchSummary | null>(null)
const streamFilter = ref<'all' | 'qa' | 'issue' | 'report'>('all')
const rankTab = ref<'hot' | 'topics' | 'similar'>('hot')
const convertingId = ref('')
const dismissingId = ref('')
const retryingAI = ref(false)
const syncDialogVisible = ref(false)
const syncFilterKB = ref('')
const selectedDayIdx = ref<number | null>(null)

const kbColumns = [
  { colKey: 'name', title: '知识库 / 同步状态' },
  { colKey: 'assets', title: '文档与 Wiki 资产', width: 240 },
  { colKey: 'scope_count', title: '生效区域', width: 92, cell: (_h: unknown, { row }: { row: { scope_count?: number } }) => `${row.scope_count ?? 0} 个` },
  { colKey: 'unreadable', title: '不可读线索', width: 108 },
  { colKey: 'contact', title: '默认联系人', width: 120 },
  { colKey: 'sync_status', title: '健康状态', width: 118 },
  { colKey: 'actions', title: '操作', width: 76, align: 'right' as const },
]

const windowLabel = computed(() => (opsScope.days ? `近 ${opsScope.days} 天` : '自定义区间'))
const totalQuestions = computed(() => summary.value?.kpis.total_questions ?? summary.value?.sample_size ?? 0)
const coveragePct = computed(() => {
  const tot = totalQuestions.value
  const an = summary.value?.kpis.analyzed_count ?? 0
  if (!tot) return 100
  return Math.min(100, Math.round((an / tot) * 100))
})
const deltaText = computed(() => {
  const prev = summary.value?.kpis.prev_questions ?? 0
  const pct = summary.value?.kpis.question_delta_pct ?? 0
  if (!prev) return totalQuestions.value ? '新周期样本' : '无变化'
  return `较前窗 ${pct >= 0 ? '+' : ''}${pct.toFixed(1)}%`
})
const deltaTheme = computed<'primary' | 'default'>(() => ((summary.value?.kpis.question_delta_pct ?? 0) > 0 ? 'primary' : 'default'))

const hasAlerts = computed(() => {
  const a = summary.value?.alerts
  return Boolean(a && (a.interrupted_count || a.failed_ai_reviews || a.uncertain_deliveries || a.partial_sync_kbs.length))
})

const flowBuckets = computed(() => {
  const b = summary.value?.issue_buckets || {}
  return [
    { key: 'unassigned', name: '待认领初判', desc: '待协调人认领或补资料（联系人可选）', cls: 'c1', dotCls: 'd1', count: b.unassigned || 0 },
    { key: 'blocked', name: '等生效/门禁', desc: '待目录同步、重解析或送达待核对', cls: 'c2', dotCls: 'd2', count: b.blocked || 0 },
    { key: 'verify', name: '待复测核验', desc: '轻量一键复测或严格三测待核验', cls: 'c3', dotCls: 'd3', count: b.verify || 0 },
    { key: 'reply', name: '错答待回告', desc: '验证通过但原会话未发送人工更正', cls: 'c4', dotCls: 'd4', count: b.reply || 0 },
    { key: 'ready', name: '可核对办结', desc: '验证与回告齐备，待人工改状态', cls: 'c5', dotCls: 'd5', count: b.ready || 0 },
  ]
})
const activeBucketTotal = computed(() => flowBuckets.value.reduce((acc, x) => acc + x.count, 0))

const streamTabs = computed(() => {
  const all = summary.value?.action_stream || []
  const qa = all.filter((x) => x.kind === 'qa').length
  const iss = all.filter((x) => x.kind === 'issue').length
  return [
    { v: 'all' as const, label: `全部 (${all.length})` },
    { v: 'qa' as const, label: `问答待处理 (${qa})` },
    { v: 'issue' as const, label: `工单待办 (${iss})` },
  ]
})

const filteredStream = computed(() => {
  const all = summary.value?.action_stream || []
  if (streamFilter.value === 'all') return all
  return all.filter((x) => x.kind === streamFilter.value)
})

const diagKBs = computed(() => {
  const list = summary.value?.kb_health || []
  return syncFilterKB.value ? list.filter((k) => k.id === syncFilterKB.value) : list
})

// Dual-window SVG chart computation
const chartDays = computed(() => summary.value?.days || [])
const activeDay = computed(() => {
  const list = chartDays.value
  if (!list.length) return null
  if (selectedDayIdx.value !== null && list[selectedDayIdx.value]) return list[selectedDayIdx.value]
  return list[list.length - 1]
})
const chartMax = computed(() => {
  const vals = chartDays.value.flatMap((d) => [d.count, d.prev_count, d.attention])
  const m = Math.max(4, ...vals)
  return Math.ceil(m / 4) * 4
})
const chartGrids = computed(() => {
  const top = chartMax.value
  return [0, 0.25, 0.5, 0.75, 1].map((r) => ({
    val: Math.round(top * r),
    y: 14 + 148 - r * 148,
  }))
})
const chartBars = computed(() => {
  const list = chartDays.value
  if (!list.length) return []
  const plotW = 592
  const plotH = 148
  const step = plotW / list.length
  const bw = Math.min(24, Math.max(6, step * 0.54))
  const top = chartMax.value
  return list.map((d, idx) => {
    const x = 36 + idx * step + (step - bw) / 2
    const h = (d.count / top) * plotH
    const y = 14 + plotH - h
    const attH = d.attention > 0 ? Math.max(3, (d.attention / top) * plotH) : 0
    const attY = 14 + plotH - attH
    const showLabel = list.length <= 14 || idx % 3 === 0 || idx === list.length - 1
    return { ...d, x, y, w: bw, h, attH, attY, cx: 36 + idx * step + step / 2, showLabel }
  })
})
const prevPolyline = computed(() => {
  const list = chartDays.value
  if (list.length < 2) return ''
  const plotW = 592
  const plotH = 148
  const step = plotW / list.length
  const top = chartMax.value
  return list
    .map((d, idx) => `${(36 + idx * step + step / 2).toFixed(1)},${(14 + plotH - (d.prev_count / top) * plotH).toFixed(1)}`)
    .join(' ')
})

function tagTheme(tone: string): 'danger' | 'warning' | 'primary' | 'success' {
  if (tone === 'err') return 'danger'
  if (tone === 'warn') return 'warning'
  if (tone === 'ok') return 'success'
  return 'primary'
}

function goQuality(filter: string) {
  router.push({ name: 'knowledgeQuality', query: { filter } })
}

function goIssues(hint: string) {
  router.push({ name: 'knowledgeIssues', query: hint ? { hint } : {} })
}

function focusKB(kbId: string) {
  opsScope.kbId = kbId
  void load()
}

function openSyncDiag(kbId: string) {
  syncFilterKB.value = kbId
  syncDialogVisible.value = true
}

async function retryFailedNow() {
  retryingAI.value = true
  try {
    const res = await runQualityNow(true)
    MessagePlugin.success(
      res.data.started
        ? `已重排队 ${res.data.retried} 条失败复核并立即启动后台 AI 扫描`
        : '后台 AI 复核已在运行中，请稍候刷新',
    )
    await load()
  } catch {
    MessagePlugin.error('重跑失败复核出错')
  } finally {
    retryingAI.value = false
  }
}

async function triggerScanNow() {
  retryingAI.value = true
  try {
    const res = await runQualityNow(false)
    MessagePlugin.success(
      res.data.started ? '已立即启动一轮后台 AI 复核（含群聊与私聊），请稍候刷新' : '后台 AI 复核正在运行中',
    )
    await load()
  } catch {
    MessagePlugin.error('触发 AI 扫描失败')
  } finally {
    retryingAI.value = false
  }
}

async function quickDismissQA(item: WorkbenchActionItem) {
  if (dismissingId.value) return
  dismissingId.value = item.id
  try {
    await batchQuality({
      scope_id: '',
      message_ids: [item.id],
      action: 'disposition',
      value: 'dismiss',
    })
    MessagePlugin.success('已标记「无需处理」，自动从总览与待关注中移除')
    await load()
  } catch {
    MessagePlugin.error('操作失败，请前往问答质量页处理')
  } finally {
    dismissingId.value = ''
  }
}

async function handleAction(item: WorkbenchActionItem) {
  if (item.kind === 'report') {
    router.push({ name: 'knowledgeReports', query: { tab: 'history', status: 'uncertain' } })
    return
  }
  if (item.kind === 'issue') {
    router.push({ name: 'knowledgeIssueDetail', params: { issueId: item.id } })
    return
  }
  // R06: technical/interrupted/unreadable samples open in QA review for evidence inspection first
  if (item.suggested_kind === 'bug' || !item.knowledge_base_id) {
    router.push({ name: 'knowledgeQuality', query: { sample: item.id, filter: 'all' } })
    return
  }
  if (convertingId.value) return
  convertingId.value = item.id
  try {
    const res = await convertQualityToIssue(item.id, {
      scope_id: item.scope_id,
      channel_id: item.channel_id,
      is_direct: item.source_type === '私聊',
      title: item.title,
      knowledge_base_id: item.knowledge_base_id,
      kind: item.suggested_kind || 'missing',
      note: '由总览今日优先决策队列一键转入问题闭环',
    })
    if (!requests.active()) return
    MessagePlugin.success('已一键登记为问题，正在进入工单工作台')
    router.push({ name: 'knowledgeIssueDetail', params: { issueId: res.data.id } })
  } catch {
    MessagePlugin.error('一键转单失败，请在问答质量页核对知识库后登记')
  } finally {
    convertingId.value = ''
  }
}

async function load() {
  if (!requests.active()) return
  const current = requests.begin('list')
  loading.value = true
  error.value = ''
  selectedDayIdx.value = null
  try {
    const res = await workbenchSummary(resolveScopeQuery(opsScope))
    if (!current()) return
    summary.value = res.data
    emit('counts-updated', { pendingQA: res.data.pending_qa, openIssues: res.data.open_issues })
    emit('coverage-updated', {
      sampleSize: res.data.sample_size ?? res.data.kpis.total_questions ?? 0,
      analyzedCount: res.data.kpis.analyzed_count ?? 0,
      truncated: Boolean(res.data.truncated),
    })
  } catch {
    if (!current()) return
    error.value = '加载总览聚合数据失败，请检查服务连接后重试（读取失败不视为空积压）。'
  } finally {
    if (current()) loading.value = false
  }
}

defineExpose({ reload: load })
onMounted(load)
</script>

<style scoped lang="less">
.wb-root { min-height: 240px; }
.mb12 { margin-bottom: 12px; }
.wb-wrap { max-width: 1440px; margin: 0 auto; display: grid; gap: 15px; }
.wb-wrap > * { min-width: 0; }
.alert-stack { display: grid; gap: 8px; }
.alert-bar {
  display: flex; align-items: center; justify-content: space-between; gap: 12px; flex-wrap: wrap;
  padding: 9px 14px; border-radius: var(--app-radius-lg); border: 1px solid var(--td-component-border);
  background: var(--td-bg-color-container); font-size: var(--app-text-md);
}
.alert-bar.err { background: var(--td-error-color-1); border-color: var(--td-error-color-3); }
.alert-bar.warn { background: var(--td-warning-color-1); border-color: var(--td-warning-color-3); }
.alert-l { display: flex; align-items: center; gap: 8px; flex: 1; min-width: 0; flex-wrap: wrap; }
.mini-inline { font-size: var(--app-text-sm); color: var(--td-text-color-secondary); }
.kpi-grid { display: grid; grid-template-columns: repeat(4, minmax(0, 1fr)); gap: 12px; }
.kpi {
  display: flex; flex-direction: column; gap: 6px; padding: 14px 16px; border-radius: var(--app-radius-lg);
  background: var(--td-bg-color-container); border: 1px solid var(--td-component-border);
  text-align: left; cursor: pointer; transition: border-color var(--app-motion-fast), box-shadow var(--app-motion-fast);
}
.kpi:hover { border-color: var(--td-brand-color); box-shadow: 0 2px 10px rgba(29, 78, 216, 0.08); }
.kpi-top { display: flex; justify-content: space-between; align-items: center; font-size: var(--app-text-md); color: var(--td-text-color-secondary); }
.lnk { color: var(--td-brand-color); font-size: var(--app-text-sm); }
.kpi-mid { display: flex; align-items: baseline; justify-content: space-between; gap: 8px; }
.kpi-val { font-size: var(--app-text-4xl); font-weight: 700; color: var(--td-text-color-primary); font-variant-numeric: tabular-nums; }
.kpi-val small { font-size: var(--app-text-sm); font-weight: 500; color: var(--td-text-color-placeholder); margin-left: 4px; }
.kpi-tri { display: grid; grid-template-columns: repeat(3, 1fr); gap: 6px; }
.kpi-tri small { display: block; font-size: var(--app-text-sm); color: var(--td-text-color-placeholder); }
.kpi-tri b { display: block; font-size: var(--app-text-3xl); font-weight: 700; color: var(--td-text-color-primary); font-variant-numeric: tabular-nums; }
.kpi-foot { font-size: var(--app-text-sm); color: var(--td-text-color-placeholder); }
.ok-txt { color: var(--td-success-color); }
.warn-txt { color: var(--td-warning-color); }
.brand-txt { color: var(--td-brand-color); }
.dot { width: 7px; height: 7px; border-radius: 50%; display: inline-block; flex: 0 0 auto; background: var(--td-text-color-placeholder); }
.dot.err { background: var(--td-error-color); }
.dot.warn { background: var(--td-warning-color); }
.dot.ok { background: var(--td-success-color); }
.dot.brand { background: var(--td-brand-color); }
.dot.d1 { background: #94a3b8; }
.dot.d2 { background: #ed7b2f; }
.dot.d3 { background: #2563eb; }
.dot.d4 { background: #7c3aed; }
.dot.d5 { background: #00a870; }
.wb-grid { display: grid; grid-template-columns: minmax(0, 1.38fr) minmax(0, 1.02fr); gap: 15px; align-items: stretch; }
.wb-grid > * { min-width: 0; }
.panel-card { background: var(--td-bg-color-container); border: 1px solid var(--td-component-border); border-radius: var(--app-radius-lg); overflow: hidden; }
.panel-hd {
  display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap;
  padding: 12px 16px; border-bottom: 1px solid var(--td-component-border);
}
.panel-hd h3 { margin: 0; font-size: var(--app-text-base); font-weight: 600; display: inline; }
.panel-hd small { font-size: var(--app-text-sm); color: var(--td-text-color-placeholder); margin-left: 8px; }
.panel-bd { padding: 13px 16px; }
.grid12 { display: grid; gap: 12px; }
.flow-steps {
  display: flex; align-items: center; justify-content: space-between; gap: 8px; flex-wrap: wrap;
  padding: 8px 12px; border-radius: var(--app-radius-md); background: var(--td-bg-color-secondarycontainer);
}
.step-lnk { border: 0; background: transparent; padding: 0; font-size: var(--app-text-md); font-weight: 600; color: var(--td-text-color-primary); cursor: pointer; }
.step-lnk:hover { text-decoration: underline; }
.arrow { color: var(--td-text-color-placeholder); }
.flow-bar { display: flex; height: 32px; border-radius: var(--app-radius-sm); overflow: hidden; gap: 2px; }
.flow-seg {
  border: 0; min-width: 30px; color: #fff; font-weight: 600; font-size: var(--app-text-md);
  display: flex; align-items: center; justify-content: center; cursor: pointer;
}
.flow-seg:hover { filter: brightness(1.08); }
.flow-seg.c1 { background: #94a3b8; }
.flow-seg.c2 { background: #ed7b2f; }
.flow-seg.c3 { background: #2563eb; }
.flow-seg.c4 { background: #7c3aed; }
.flow-seg.c5 { background: #00a870; }
.bucket-legend { display: grid; grid-template-columns: repeat(5, minmax(0, 1fr)); gap: 8px; }
.bucket-card {
  display: flex; flex-direction: column; gap: 3px; padding: 8px 9px;
  border: 1px solid var(--td-component-border); border-radius: var(--app-radius-sm); background: var(--td-bg-color-container);
  text-align: left; cursor: pointer;
}
.bucket-card:hover { border-color: var(--td-brand-color); }
.b-top { display: flex; align-items: center; gap: 5px; font-size: var(--app-text-sm); white-space: nowrap; }
.b-desc { font-size: var(--app-text-sm); color: var(--td-text-color-secondary); line-height: 1.4; }
.pills { display: flex; gap: 4px; flex-wrap: wrap; }
.pill-btn {
  height: 26px; padding: 0 10px; border: 1px solid transparent; border-radius: var(--app-radius-pill);
  background: transparent; color: var(--td-text-color-secondary); font-size: var(--app-text-sm); cursor: pointer;
}
.pill-btn[aria-pressed='true'] { background: var(--td-brand-color-light); border-color: var(--td-brand-color-3); color: var(--td-brand-color); font-weight: 600; }
.stream-row {
  display: grid; grid-template-columns: 10px minmax(0, 1fr) auto auto; align-items: center; gap: 10px;
  padding: 10px 16px; border-top: 1px solid var(--td-component-border);
}
.stream-row:first-child { border-top: 0; }
.stream-title { display: flex; align-items: center; gap: 6px; font-size: var(--app-text-md); font-weight: 600; }
.stream-sub { margin-top: 2px; font-size: var(--app-text-sm); color: var(--td-text-color-placeholder); }
.stream-meta { text-align: right; font-size: var(--app-text-sm); color: var(--td-text-color-placeholder); white-space: nowrap; }
.stream-meta b { display: block; color: var(--td-text-color-secondary); }
.stream-acts { display: flex; align-items: center; gap: 4px; flex-wrap: nowrap; }
.agent-strip {
  display: flex; align-items: center; justify-content: space-between; gap: 8px; flex-wrap: wrap;
  padding: 7px 16px; border-bottom: 1px solid var(--td-component-border);
  background: var(--td-bg-color-secondarycontainer);
}
.chart-legend { display: flex; gap: 12px; font-size: var(--app-text-sm); color: var(--td-text-color-secondary); flex-wrap: wrap; }
.chart-legend i { display: inline-block; width: 10px; height: 10px; border-radius: var(--app-radius-xs); margin-right: 4px; vertical-align: -1px; }
.lg-bar { background: var(--td-brand-color); }
.lg-att { background: var(--td-warning-color); }
.lg-prev { background: var(--td-text-color-placeholder); height: 2px; vertical-align: 3px; }
.trend-svg { display: block; width: 100%; height: auto; overflow: visible; }
.trend-svg text { font-size: var(--app-text-xs); fill: var(--td-text-color-placeholder); }
.trend-svg .gl { stroke: var(--td-component-border); stroke-dasharray: 3 3; }
.trend-svg .bar-main { fill: var(--td-brand-color); cursor: pointer; opacity: 0.9; }
.trend-svg .bar-main:hover { opacity: 1; }
.trend-svg .bar-att { fill: var(--td-warning-color); cursor: pointer; }
.trend-svg .prev-line { fill: none; stroke: var(--td-text-color-placeholder); stroke-width: 1.5; stroke-dasharray: 4 3; }
.hot-row {
  display: flex; align-items: center; justify-content: space-between; gap: 10px; width: 100%; min-width: 0;
  padding: 8px 0; border: 0; border-top: 1px solid var(--td-component-border); background: transparent; text-align: left; cursor: pointer;
}
.hot-row:first-child { border-top: 0; padding-top: 0; }
.hot-row:hover .hot-q { color: var(--td-brand-color); }
.hot-l { display: flex; align-items: center; gap: 8px; min-width: 0; flex: 1; }
.hot-r { text-align: right; white-space: nowrap; font-size: var(--app-text-md); }
.rank { width: 18px; height: 18px; border-radius: var(--app-radius-xs); background: var(--td-bg-color-secondarycontainer); font-size: var(--app-text-xs); font-weight: 600; display: inline-flex; align-items: center; justify-content: center; flex: 0 0 auto; }
.rank.top { background: var(--td-brand-color-light); color: var(--td-brand-color); }
.hot-q { display: block; font-size: var(--app-text-md); font-weight: 500; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.kb-name { font-size: var(--app-text-md); font-weight: 600; }
.row-gap { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.min0 { min-width: 0; }
.ellipsis { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.mini { display: block; font-size: var(--app-text-sm); color: var(--td-text-color-placeholder); }
.diag-list { display: grid; gap: 8px; }
@media (max-width: 1200px) {
  .wb-grid { grid-template-columns: minmax(0, 1fr); }
  .kpi-grid { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .bucket-legend { grid-template-columns: repeat(3, minmax(0, 1fr)); }
}
@media (max-width: 640px) {
  .kpi-grid, .bucket-legend { grid-template-columns: minmax(0, 1fr); }
}
</style>
