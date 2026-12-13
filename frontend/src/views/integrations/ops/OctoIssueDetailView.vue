<template>
  <t-loading :loading="loading" class="case-wrap" :class="{ embedded }">
    <t-alert v-if="error" theme="error" class="mb12">{{ error }}</t-alert>

    <template v-if="issue">
      <!-- Top Bar -->
      <div class="case-top">
        <div class="top-l">
          <t-button v-if="!embedded" size="small" variant="outline" @click="router.push({ name: 'knowledgeIssues' })">
            ← 返回列表
          </t-button>
          <h2>{{ issue.title }}</h2>
          <t-tag size="small" variant="light">{{ kindLabels[issue.kind] || issue.kind }}</t-tag>
          <t-tag size="small" theme="primary" variant="light">{{ kbName }}</t-tag>
          <t-tag size="small" variant="light" :theme="statusTheme(issue.status)">
            {{ statusLabels[issue.status] || issue.status }}
          </t-tag>
          <t-tag v-if="issue.archive_state === 'archived'" size="small" theme="default" variant="outline">已归档</t-tag>
          <t-tag v-else-if="issue.archive_state === 'trash'" size="small" theme="danger" variant="light">回收站</t-tag>
          <span v-if="issue.derived_hint_label" class="hint-chip" :class="issue.derived_hint_tone || 'default'">
            下一步：{{ issue.derived_hint_label }}
          </span>
        </div>
        <div class="top-r">
          <t-button v-if="!issue.archive_state" size="small" variant="outline" @click="openEditMeta">编辑</t-button>
          <template v-if="issue.archive_state === 'trash'">
            <t-button size="small" theme="primary" variant="outline" :loading="lifecycleBusy" @click="runLifecycle('restore')">
              恢复至列表
            </t-button>
            <t-popconfirm content="确认永久删除此回收站工单？操作不可恢复，关联问答样本将解除绑定。" @confirm="runPermanentDelete">
              <t-button size="small" theme="danger" :loading="lifecycleBusy">永久删除</t-button>
            </t-popconfirm>
          </template>
          <template v-else-if="issue.archive_state === 'archived'">
            <t-button size="small" variant="outline" :loading="lifecycleBusy" @click="runLifecycle('restore')">
              取消归档
            </t-button>
            <t-button size="small" theme="danger" variant="text" :loading="lifecycleBusy" @click="runLifecycle('trash')">
              移入回收站
            </t-button>
          </template>
          <template v-else>
            <t-button size="small" variant="outline" :loading="lifecycleBusy" @click="runLifecycle('archive')">归档</t-button>
            <t-button size="small" theme="danger" variant="text" :loading="lifecycleBusy" @click="runLifecycle('trash')">
              回收站
            </t-button>
          </template>
          <t-button size="small" variant="outline" @click="openKnowledgeBase">
            所属知识库 ↗
          </t-button>
          <span class="mini copyable" :title="issue.id" @click="copyText(issue.id, '工单编号')">
            #{{ issue.id.slice(0, 8) }}
          </span>
        </div>
      </div>

      <!-- Meta Strip -->
      <div class="meta-strip">
        <div>
          <small>Octo 来源</small>
          <b>{{ sourceLabel }}</b>
        </div>
        <div>
          <small>提问 / 反馈人</small>
          <b :title="issue.reporter_uid ? `UID: ${issue.reporter_uid}` : ''">{{ displayReporter }}</b>
        </div>
        <div>
          <small>控制台协调人 / 联系人</small>
          <b>
            {{ issue.coordinator_name || '暂未认领' }}
            <span v-if="issue.owner_name" class="mini"> · 联系人 {{ issue.owner_name }}</span>
          </b>
        </div>
        <div>
          <small>原消息定位 / 登记时间</small>
          <b
            v-if="issue.message_id"
            class="copyable"
            :title="`点击复制：${issue.message_id}`"
            @click="copyText(issue.message_id, '原消息编号')"
          >
            {{ shortMsgId(issue.message_id) }} 📋
            <span class="mini">· {{ formatTime(issue.created_at) }}</span>
          </b>
          <b v-else>控制台登记 · {{ formatTime(issue.created_at) }}</b>
        </div>
      </div>

      <!-- Embedded Drawer 5-Tab Bar -->
      <div v-if="embedded" class="drawer-tabs" role="tablist">
        <button type="button" :aria-selected="drawerTab === 'evidence'" @click="drawerTab = 'evidence'">
          证据与原问
        </button>
        <button type="button" :aria-selected="drawerTab === 'retest'" @click="drawerTab = 'retest'">
          即时复测 ({{ retestRecords.length }})
        </button>
        <button type="button" :aria-selected="drawerTab === 'strict'" @click="drawerTab = 'strict'">
          严格门禁{{ strictMode ? ` (${issue.strict_passed || 0}/3)` : '' }}
        </button>
        <button type="button" :aria-selected="drawerTab === 'reply'" @click="drawerTab = 'reply'">
          回告与办结
        </button>
        <button type="button" :aria-selected="drawerTab === 'audit'" @click="drawerTab = 'audit'">
          留痕 ({{ events.length }})
        </button>
      </div>

      <div :class="embedded ? 'drawer-body' : 'case-grid'">
        <!-- Left Main Area (or active drawer tabs) -->
        <div class="case-left">
          <!-- Section A: Evidence, Description, Steps, Attachments & Cited Materials -->
          <section v-if="!embedded || drawerTab === 'evidence'" class="panel-card">
            <div class="panel-hd">
              <div>
                <h3>问题事实与原始证据</h3>
                <small>保留原提问、当时答复、复现步骤、附件与引用资料状态</small>
              </div>
              <div class="row-gap">
                <t-button size="small" variant="outline" @click="openKnowledgeBase">去知识库补资料 ↗</t-button>
                <t-button
                  v-if="embedded"
                  size="small"
                  theme="primary"
                  :loading="instantRunning"
                  :disabled="!canQuickRetest"
                  @click="runInstantRetest(true)"
                >
                  ⚡ 一键复测原问题
                </t-button>
              </div>
            </div>
            <div class="panel-bd grid12">
              <div v-if="issue.description || issue.expected || issue.steps" class="desc-box grid6">
                <div v-if="issue.description"><b>问题说明：</b><span class="pre-wrap">{{ issue.description }}</span></div>
                <div v-if="issue.expected"><b>期望效果：</b><span class="pre-wrap">{{ issue.expected }}</span></div>
                <div v-if="issue.steps"><b>复现步骤：</b><span class="pre-wrap">{{ issue.steps }}</span></div>
              </div>

              <div v-if="safeAttachments.length" class="att-box">
                <small class="mini">附带凭证（{{ safeAttachments.length }}）</small>
                <div class="chips">
                  <a
                    v-for="(att, idx) in safeAttachments"
                    :key="idx"
                    :href="att.url"
                    target="_blank"
                    rel="noopener noreferrer"
                    class="att-link"
                  >
                    📎 {{ att.name || `附件 ${idx + 1}` }}
                  </a>
                </div>
              </div>

              <div v-if="evidence?.materials?.length" class="mat-box">
                <div class="mat-hd">
                  <b>原答复引用资料（{{ evidence.materials.length }}）</b>
                  <span class="mini">标识当时检索命中的文档版本与当前可读状态</span>
                </div>
                <div class="mat-list">
                  <details v-for="(m, idx) in evidence.materials" :key="idx" class="mat-item">
                    <summary>
                      <t-tag size="small" variant="light" :theme="m.status === 'unavailable' ? 'danger' : 'success'">
                        {{ m.status === 'unavailable' ? '当前不可读' : '当前可读' }}
                      </t-tag>
                      <span class="mat-lbl">{{ m.label || m.path || `资料 ${idx + 1}` }}</span>
                      <span v-if="m.version" class="mini">版本 {{ m.version }}</span>
                    </summary>
                    <div v-if="m.path" class="mini mt4">路径：{{ m.path }}</div>
                    <OctoMarkdown v-if="m.text" :text="m.text" class="mt6" />
                  </details>
                </div>
              </div>

              <div v-if="embedded" class="cmp-box old">
                <h4>当时提问与旧答</h4>
                <div class="mini mb6">原问：{{ displayQuestion }}</div>
                <OctoMarkdown :text="evidence?.answer || ''" empty="未保留当时答复正文（可能为手工登记或历史无存档记录）" />
              </div>
            </div>
          </section>

          <!-- Section B: Side-by-side Persistent Retest Comparison -->
          <section v-if="!embedded || drawerTab === 'retest'" class="panel-card">
            <div class="panel-hd">
              <div>
                <h3>新旧答复对照 & 即时复测</h3>
                <small>自动加载已落库的最新复测结果，刷新页面不丢失对照</small>
              </div>
              <div class="row-gap">
                <t-button size="small" variant="outline" :loading="retestsLoading" @click="loadRetestsOnly">刷新记录</t-button>
                <t-button
                  theme="primary"
                  size="small"
                  :loading="instantRunning"
                  :disabled="!canQuickRetest"
                  @click="runInstantRetest(false)"
                >
                  ⚡ 一键复测原问题
                </t-button>
              </div>
            </div>
            <div class="panel-bd grid12">
              <div class="cmp-grid">
                <div class="cmp-box old">
                  <h4>当时旧答</h4>
                  <div class="mini mb6">原问：{{ displayQuestion }}</div>
                  <OctoMarkdown :text="evidence?.answer || ''" empty="未保留当时答复正文" />
                </div>
                <div class="cmp-box new">
                  <div class="cmp-hd">
                    <h4>最新复测答复</h4>
                    <t-tag
                      v-if="latestRetest"
                      size="small"
                      variant="light"
                      :theme="retestReviewTheme(latestRetest)"
                    >
                      {{ retestReviewLabel(latestRetest) }}
                    </t-tag>
                  </div>
                  <template v-if="latestRetest">
                    <div class="mini mb6">
                      {{ formatTime(latestRetest.created_at) }}
                      <span v-if="latestRetest.scenario"> · {{ scenarioNames[latestRetest.scenario] || latestRetest.scenario }}</span>
                      <span v-if="latestRetest.model_id"> · {{ latestRetest.model_id }}</span>
                    </div>
                    <t-alert v-if="latestRetest.state !== 'completed'" theme="warning" :close="false" class="mb6">
                      本次复测状态：{{ retestStates[latestRetest.state] || latestRetest.state }}
                      {{ latestRetest.error_code ? `（${latestRetest.error_code}）` : '' }}
                    </t-alert>
                    <OctoMarkdown v-if="latestRetest.answer" :text="latestRetest.answer" />
                    <div v-if="latestRetest.sources?.length" class="mini mt6">
                      <b>命中资料：</b>{{ latestRetest.sources.join('、') }}
                    </div>
                    <div v-if="latestRetest.review_note" class="review-note mt6">
                      <b>人工核验结论：</b>{{ latestRetest.review_note }}
                    </div>
                    <div v-if="latestRetest.state === 'completed' && !latestRetest.review_state && !isClosed" class="review-bar mt8">
                      <span class="mini">请对此复测结果给出人工核验结论：</span>
                      <div class="row-gap">
                        <t-button size="small" theme="success" variant="outline" @click="openQuickReview(latestRetest, 'verified')">
                          核验通过
                        </t-button>
                        <t-button size="small" theme="danger" variant="outline" @click="openQuickReview(latestRetest, 'unresolved')">
                          仍未修复
                        </t-button>
                        <t-button size="small" variant="outline" @click="openQuickReview(latestRetest, 'insufficient')">
                          依据不足
                        </t-button>
                      </div>
                    </div>
                  </template>
                  <p v-else class="mini">
                    尚未运行复测。补充知识库文档或 Wiki 后，点击右上角「一键复测原问题」即可实时调用当前知识库对照。
                  </p>
                </div>
              </div>

              <div v-if="latestRetest?.state === 'completed' && !isClosed" class="next-cta">
                <span>复测结果已留存，核对满意后可直接回告原会话或一步办结闭环：</span>
                <div class="row-gap">
                  <t-button size="small" variant="outline" @click="jumpToReply">去原渠道回告</t-button>
                  <t-button size="small" theme="primary" :loading="savingStatus" @click="quickResolve('复测验证通过，已完成闭环')">
                    标记已解决
                  </t-button>
                </div>
              </div>

              <details v-if="retestRecords.length > 1" class="hist-retests">
                <summary>查看全部 {{ retestRecords.length }} 次复测记录</summary>
                <div class="grid8 mt8">
                  <div v-for="rec in retestRecords" :key="rec.id" class="retest-mini-row">
                    <div class="row-between">
                      <span>
                        <b>{{ scenarioNames[rec.scenario || 'original'] || rec.scenario }}</b>
                        · {{ formatTime(rec.created_at) }}
                        · {{ retestStates[rec.state] || rec.state }}
                      </span>
                      <t-tag size="small" variant="light" :theme="retestReviewTheme(rec)">
                        {{ retestReviewLabel(rec) }}
                      </t-tag>
                    </div>
                    <OctoMarkdown v-if="rec.answer" :text="rec.answer" compact />
                  </div>
                </div>
              </details>
            </div>
          </section>

          <!-- Section C: Collapsible Strict 3-Scenario Remediation Gate -->
          <section v-if="!embedded || drawerTab === 'strict'" class="panel-card">
            <div class="panel-hd" :class="{ compact: !strictMode }">
              <div>
                <h3>高级：严格修订与三类回归门禁</h3>
                <small>
                  {{
                    strictMode
                      ? `已开启严格门禁（已通过 ${issue.strict_passed || 0}/3）：需完成源文件版本校验与原问/同义/反例三测核验`
                      : '默认关闭（轻量即时复测闭环），仅对高敏/重点口径按需开启'
                  }}
                </small>
              </div>
              <div class="row-gap">
                <t-switch :value="strictMode" :loading="modeSaving" :disabled="isClosed" @change="toggleStrictMode" />
                <span class="mini">{{ strictMode ? '严格门禁已启用' : '轻量模式' }}</span>
              </div>
            </div>
            <div v-if="strictMode" class="panel-bd">
              <OctoIssueRetests
                :key="issue.id"
                :issue-id="issue.id"
                :kb-id="issue.knowledge_base_id"
                :editable="!issue.archive_state && ['open', 'inprogress'].includes(issue.status)"
                :can-run="canQuickRetest"
                @repair-saved="onInnerChanged"
              />
            </div>
          </section>

          <!-- Section D: Audit Timeline -->
          <section v-if="!embedded || drawerTab === 'audit'" class="panel-card">
            <div class="panel-hd">
              <h3>处理与审计留痕</h3>
              <small>{{ events.length }} 条记录</small>
            </div>
            <div class="panel-bd">
              <ul v-if="events.length" class="tl">
                <li v-for="(ev, idx) in events" :key="idx">
                  <div class="tl-hd">
                    <b>{{ ev.actor_name || ev.actor_uid }}</b>
                    <t-tag v-if="ev.status" size="small" variant="light" :theme="statusTheme(ev.status)">
                      {{ statusLabels[ev.status] || ev.status }}
                    </t-tag>
                    <span class="mini">{{ formatTime(ev.created_at) }}</span>
                  </div>
                  <div class="tl-note">{{ ev.note }}</div>
                </li>
              </ul>
              <t-empty v-else description="暂无后续处理记录" />
            </div>
          </section>
        </div>

        <!-- Right Sidebar (or drawer 'reply' tab) -->
        <div v-if="!embedded || drawerTab === 'reply'" class="case-right">
          <section class="panel-card">
            <div class="panel-hd">
              <h3>跟进协同与工单状态</h3>
              <t-tag size="small" variant="light" :theme="statusTheme(issue.status)">
                {{ statusLabels[issue.status] || issue.status }}
              </t-tag>
            </div>
            <div class="panel-bd grid12">
              <!-- Console Coordinator (Zero-Contact Safe!) -->
              <div class="coord-box">
                <div>
                  <small class="mini">控制台协调人（用于「我跟进的」）</small>
                  <div class="coord-val">{{ issue.coordinator_name || '暂未认领' }}</div>
                </div>
                <t-button
                  v-if="!isClosed"
                  size="small"
                  theme="primary"
                  variant="outline"
                  :loading="claiming"
                  @click="claimBySelf"
                >
                  {{ issue.coordinator_uid ? '转为我跟进' : '认领由我跟进' }}
                </t-button>
              </div>

              <!-- Quick Status Actions -->
              <div class="row-gap">
                <t-button
                  v-if="issue.status === 'open'"
                  size="small"
                  theme="primary"
                  variant="outline"
                  :loading="savingStatus"
                  @click="updateStatus('inprogress', '开始跟进处理')"
                >
                  标记为处理中
                </t-button>
                <t-button
                  v-if="isClosed"
                  size="small"
                  variant="outline"
                  :loading="savingStatus"
                  @click="updateStatus('inprogress', '重新打开继续跟进')"
                >
                  重新打开工单
                </t-button>
              </div>

              <!-- Independent Optional Business Contact -->
              <div class="fld">
                <span>业务联系人（可选，留空不阻断闭环）</span>
                <div class="assign-row">
                  <t-select
                    v-model="selectedContactId"
                    :options="contactOpts"
                    clearable
                    filterable
                    size="small"
                    :placeholder="contacts.length ? '可选指定业务联系人' : '本库暂未配置业务联系人（可留空）'"
                  />
                  <t-button
                    size="small"
                    variant="outline"
                    :loading="savingOwner"
                    :disabled="!ownerDirty"
                    @click="saveOwner"
                  >
                    保存
                  </t-button>
                </div>
                <div class="mini">
                  在
                  <router-link :to="{ name: 'knowledgeContacts', params: { kbId: issue.knowledge_base_id } }">
                    知识库 → 联系人
                  </router-link>
                  维护，留空不影响复测、回告与办结。
                </div>
              </div>
            </div>
          </section>

          <section class="panel-card">
            <div class="rtab-bar">
              <button type="button" :aria-selected="rightTab === 'reply'" @click="rightTab = 'reply'">
                原渠道回告
                <span v-if="issue.reply_uncertain" class="dot-err" />
              </button>
              <button type="button" :aria-selected="rightTab === 'close'" @click="rightTab = 'close'">办结闭环</button>
            </div>
            <div v-if="rightTab === 'reply'" class="panel-bd grid10">
              <div v-if="justReplied && !isClosed" class="reply-done-bar">
                <span>原渠道回告已送达，是否顺手将工单标记为「已解决」？</span>
                <t-button size="small" theme="primary" :loading="savingStatus" @click="quickResolve('已通过原渠道回告并完成闭环')">
                  一键标记已解决
                </t-button>
              </div>
              <OctoIssueReply
                :key="issue.id"
                :issue="issue"
                :latest-answer="latestRetest?.answer || ''"
                @sent="onReplySent"
                @resolved="onInnerChanged"
              />
            </div>
            <div v-else class="panel-bd grid10">
              <t-alert :theme="strictMode ? 'warning' : 'success'" :close="false">
                <div class="grid6">
                  <span>
                    {{
                      strictMode
                        ? `当前为严格门禁模式（已通过 ${issue.strict_passed || 0}/3）：需原问/同义/反例三测均核验通过才可标「已解决」，或切回轻量模式后直接办结。`
                        : '当前为轻量闭环模式：无强制三测门禁与联系人约束，核实口径后可一步办结。'
                    }}
                  </span>
                  <t-button
                    v-if="strictMode && !isClosed"
                    size="small"
                    variant="outline"
                    :loading="modeSaving"
                    @click="toggleStrictMode(false)"
                  >
                    切回轻量模式
                  </t-button>
                </div>
              </t-alert>
              <t-textarea v-model="closeNote" :autosize="{ minRows: 3, maxRows: 6 }" placeholder="记录已补充的文档/Wiki、核验结果或关闭说明..." />
              <t-checkbox v-if="!isClosed" v-model="autoArchiveOnClose">
                办结后自动归档（自动移入「已归档」队列，保持待办清爽）
              </t-checkbox>
              <div class="row-gap">
                <t-button theme="primary" size="small" :loading="savingStatus" :disabled="isClosed" @click="updateStatus('resolved')">
                  {{ autoArchiveOnClose ? '标记已解决并归档' : '标记已解决' }}
                </t-button>
                <t-button size="small" variant="outline" :loading="savingStatus" :disabled="isClosed" @click="updateStatus('closed')">
                  {{ autoArchiveOnClose ? '关闭并归档' : '直接关闭' }}
                </t-button>
              </div>
            </div>
          </section>
        </div>
      </div>
    </template>

    <!-- Quick Retest Review Modal -->
    <t-dialog
      v-model:visible="reviewModal.open"
      attach="body"
      header="记录复测人工核验结论"
      width="480px"
      :confirm-btn="{ content: '保存核验结论', loading: reviewModal.saving }"
      @confirm="submitQuickReview"
    >
      <div class="grid10">
        <label class="fld">
          <span>核验结论</span>
          <t-select v-model="reviewModal.state" :options="decisionOptions" />
        </label>
        <label class="fld">
          <span>核验依据 *</span>
          <t-textarea v-model="reviewModal.note" :maxlength="1000" :autosize="{ minRows: 3, maxRows: 5 }" placeholder="简述核验依据、是否命中新文档或仍存在的偏差" />
        </label>
      </div>
    </t-dialog>

    <!-- Edit Issue Metadata Modal (fix R06 kind/title/description) -->
    <t-dialog
      v-model:visible="editMeta.open"
      attach="body"
      header="编辑问题分类与信息"
      width="560px"
      :confirm-btn="{ content: '保存修改', loading: editMeta.saving }"
      @confirm="saveEditMeta"
    >
      <div class="grid10">
        <label class="fld">
          <span>问题标题 *</span>
          <t-input v-model="editMeta.title" :maxlength="300" />
        </label>
        <label class="fld">
          <span>问题类型</span>
          <t-select v-model="editMeta.kind" :options="kindEditOpts" />
        </label>
        <label class="fld">
          <span>问题说明</span>
          <t-textarea v-model="editMeta.description" :maxlength="4000" :autosize="{ minRows: 3, maxRows: 6 }" />
        </label>
        <label class="fld">
          <span>期望效果 / 目标口径</span>
          <t-textarea v-model="editMeta.expected" :maxlength="2000" :autosize="{ minRows: 2, maxRows: 4 }" />
        </label>
      </div>
    </t-dialog>
  </t-loading>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { MessagePlugin } from 'tdesign-vue-next'
import {
  batchIssues,
  claimIssue,
  deleteTrashedIssue,
  issueDetail,
  issueRepair,
  issueRetests,
  listContacts,
  retestIssue,
  reviewIssueRetest,
  setIssueRemediationMode,
  updateIssue,
  type IssueEvent,
  type IssueEvidence,
  type IssueKind,
  type IssueRetestRecord,
  type IssueStatus,
  type OctoContact,
  type OctoIssue,
  type RepairView,
} from '@/api/octo-business'
import OctoMarkdown from '../OctoMarkdown.vue'
import { safeAttachmentURL } from '../octoBusinessDisplay'
import OctoIssueReply from '../OctoIssueReply.vue'
import OctoIssueRetests from '../OctoIssueRetests.vue'

const props = defineProps<{
  kbs: Array<{ id: string; name: string }>
  issueIdProp?: string
  embedded?: boolean
}>()
const emit = defineEmits<{ updated: []; deleted: [] }>()

const route = useRoute()
const router = useRouter()

const loading = ref(false)
const retestsLoading = ref(false)
const error = ref('')
const issue = ref<OctoIssue | null>(null)
const events = ref<IssueEvent[]>([])
const evidence = ref<IssueEvidence | null>(null)
const repair = ref<RepairView | null>(null)
const retestRecords = ref<IssueRetestRecord[]>([])
const contacts = ref<OctoContact[]>([])
const selectedContactId = ref('')
const initialContactId = ref('')
const drawerTab = ref<'evidence' | 'retest' | 'strict' | 'reply' | 'audit'>('retest')
const rightTab = ref<'reply' | 'close'>('reply')
const closeNote = ref('')
const autoArchiveOnClose = ref(false)
const savingStatus = ref(false)
const savingOwner = ref(false)
const lifecycleBusy = ref(false)
const claiming = ref(false)
const instantRunning = ref(false)
const modeSaving = ref(false)
const justReplied = ref(false)

const reviewModal = reactive({
  open: false,
  saving: false,
  runId: '',
  state: 'verified',
  note: '',
})

const editMeta = reactive({
  open: false,
  saving: false,
  title: '',
  kind: 'missing' as IssueKind,
  description: '',
  expected: '',
})

const kindEditOpts = [
  { value: 'missing', label: '知识缺口' },
  { value: 'bug', label: 'Bug / 错答 / 故障' },
  { value: 'suggestion', label: '优化建议' },
]

const kindLabels: Record<string, string> = { missing: '知识缺口', bug: 'Bug / 错答', suggestion: '优化建议' }
const statusLabels: Record<string, string> = { open: '待处理', inprogress: '处理中', resolved: '已解决', closed: '已关闭' }
const scenarioNames: Record<string, string> = { original: '原问题', paraphrase: '同义问法', counterexample: '条件反例' }
const retestStates: Record<string, string> = { running: '进行中', completed: '已完成', failed: '失败', interrupted: '已中断' }
const decisionOptions = [
  { value: 'verified', label: '核验通过' },
  { value: 'unresolved', label: '仍未修复' },
  { value: 'insufficient', label: '依据不足' },
]

const issueId = computed(() => props.issueIdProp || String(route.params.issueId || ''))
const kbName = computed(() => props.kbs.find((k) => k.id === issue.value?.knowledge_base_id)?.name || issue.value?.knowledge_base_id || '')
const isClosed = computed(() => Boolean(issue.value && ['resolved', 'closed'].includes(issue.value.status)))
const strictMode = computed(() => Boolean(repair.value && repair.value.verification_mode === 'strict'))
const contactOpts = computed(() => contacts.value.map((c) => ({ label: `${c.name} (${c.topic || '通用'})`, value: c.id })))
const ownerDirty = computed(() => selectedContactId.value !== initialContactId.value)
const displayQuestion = computed(() => evidence.value?.question || issue.value?.original_message || issue.value?.title || '—')
const canQuickRetest = computed(() => Boolean(evidence.value?.question || issue.value?.original_message || issue.value?.title))

const latestRetest = computed(() => {
  if (!retestRecords.value.length) return null
  return retestRecords.value.find((r) => r.state === 'completed') || retestRecords.value[0]
})

const sourceLabel = computed(() => {
  if (!issue.value) return '—'
  if (issue.value.is_direct) return 'Octo 私聊'
  if (issue.value.subarea_id) return `子区 · ${issue.value.scope_name || issue.value.subarea_id}`
  if (issue.value.scope_name || issue.value.group_id) return `主群 · ${issue.value.scope_name || issue.value.group_id}`
  return '控制台手工登记'
})

const displayReporter = computed(() => {
  if (!issue.value) return '—'
  const name = (issue.value.reporter_name || '').trim()
  const uid = (issue.value.reporter_uid || '').trim()
  if (name && name !== uid) return name
  if (uid.length > 16) return `用户 ${uid.slice(0, 8)}…`
  return name || uid || '控制台登记'
})

function isSafeAttachmentURL(raw: string): boolean {
  const s = (raw || '').trim()
  if (!s) return false
  if (s.startsWith('/') && !s.startsWith('//')) return true
  return safeAttachmentURL(s) !== null
}

const safeAttachments = computed(() =>
  (issue.value?.attachments || []).filter((a) => isSafeAttachmentURL(a.url)),
)

function statusTheme(status: string): 'warning' | 'primary' | 'success' | 'default' {
  if (status === 'resolved') return 'success'
  if (status === 'inprogress') return 'primary'
  if (status === 'closed') return 'default'
  return 'warning'
}

function retestReviewTheme(r: IssueRetestRecord): 'success' | 'danger' | 'warning' | 'primary' {
  if (r.state !== 'completed') return 'warning'
  if (r.review_state === 'verified') return 'success'
  if (r.review_state === 'unresolved') return 'danger'
  if (r.review_state === 'insufficient') return 'warning'
  return 'primary'
}

function retestReviewLabel(r: IssueRetestRecord): string {
  if (r.state !== 'completed') return retestStates[r.state] || r.state
  if (r.review_state === 'verified') return '核验通过'
  if (r.review_state === 'unresolved') return '仍未修复'
  if (r.review_state === 'insufficient') return '依据不足'
  return '待人工核验'
}

function formatTime(v: string) {
  if (!v) return '—'
  const d = new Date(v)
  return Number.isNaN(d.getTime())
    ? v
    : d.toLocaleString('zh-CN', { year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' })
}

function shortMsgId(id: string) {
  const parts = id.split(':')
  const tail = parts[parts.length - 1] || id
  return `消息 #${tail.length > 10 ? tail.slice(-8) : tail}`
}

function copyText(text: string, label: string) {
  if (!text) return
  navigator.clipboard?.writeText(text).then(() => MessagePlugin.success(`已复制${label}`)).catch(() => {})
}

function openKnowledgeBase() {
  if (!issue.value?.knowledge_base_id) return
  const resolved = router.resolve({ path: `/platform/knowledge-bases/${issue.value.knowledge_base_id}` })
  window.open(resolved.href, '_blank', 'noopener')
}

function jumpToReply() {
  if (props.embedded) drawerTab.value = 'reply'
  rightTab.value = 'reply'
}

async function loadRetestsOnly() {
  if (!issueId.value) return
  retestsLoading.value = true
  try {
    retestRecords.value = (await issueRetests(issueId.value)).data || []
  } catch {
    // ignore transient error
  } finally {
    retestsLoading.value = false
  }
}

async function load() {
  if (!issueId.value) return
  loading.value = true
  error.value = ''
  try {
    const res = await issueDetail(issueId.value)
    issue.value = res.data.issue
    events.value = res.data.events || []
    evidence.value = res.data.evidence || null
    const [repRes, ctRes, rtRes] = await Promise.allSettled([
      issueRepair(issueId.value),
      listContacts(res.data.issue.knowledge_base_id),
      issueRetests(issueId.value),
    ])
    if (repRes.status === 'fulfilled') repair.value = repRes.value.data
    if (rtRes.status === 'fulfilled') retestRecords.value = rtRes.value.data || []
    if (ctRes.status === 'fulfilled') {
      contacts.value = ctRes.value.data || []
      const matched = contacts.value.find((c) => c.uid && c.uid === issue.value?.owner_uid)
      selectedContactId.value = matched?.id || ''
      initialContactId.value = selectedContactId.value
    }
  } catch {
    error.value = '加载问题详情失败，请确认记录存在且在授权范围内。'
  } finally {
    loading.value = false
  }
}

function onInnerChanged() {
  void load()
  emit('updated')
}

async function runInstantRetest(switchToRetestTab: boolean) {
  if (!issue.value) return
  instantRunning.value = true
  try {
    await retestIssue(issue.value.id, 'original', repair.value?.revision || 0)
    MessagePlugin.success('一键即时复测完成并已持久化记录')
    if (switchToRetestTab && props.embedded) drawerTab.value = 'retest'
    await load()
    emit('updated')
  } catch {
    MessagePlugin.error('一键复测失败，请检查原问题、知识库与模型状态')
  } finally {
    instantRunning.value = false
  }
}

function openQuickReview(rec: IssueRetestRecord, defaultState: string) {
  reviewModal.runId = rec.id
  reviewModal.state = defaultState
  reviewModal.note =
    defaultState === 'verified'
      ? '最新复测答复口径准确，已命中最新资料'
      : defaultState === 'unresolved'
        ? '复测答复仍存在口径偏差，需继续补充文档'
        : '复测信息尚不充分，待补充核对'
  reviewModal.open = true
}

async function submitQuickReview() {
  if (!issue.value || !reviewModal.runId) return
  if (!reviewModal.note.trim()) {
    MessagePlugin.warning('请填写核验依据')
    return
  }
  reviewModal.saving = true
  try {
    await reviewIssueRetest(issue.value.id, reviewModal.runId, reviewModal.state, reviewModal.note.trim())
    reviewModal.open = false
    MessagePlugin.success('复测人工核验结论已保存')
    await load()
    emit('updated')
  } catch {
    MessagePlugin.error('核验结论保存失败，请刷新后重试')
  } finally {
    reviewModal.saving = false
  }
}

async function claimBySelf() {
  if (!issue.value || claiming.value) return
  claiming.value = true
  try {
    const res = await claimIssue(issue.value.id)
    repair.value = res.data
    MessagePlugin.success('已认领为我跟进的工单（已加入「我跟进的」）')
    await load()
    emit('updated')
  } catch {
    MessagePlugin.error('认领工单失败')
  } finally {
    claiming.value = false
  }
}

async function toggleStrictMode(next: boolean) {
  if (!issue.value || modeSaving.value) return
  modeSaving.value = true
  try {
    const mode = next ? 'strict' : 'lightweight'
    const res = await setIssueRemediationMode(issue.value.id, mode)
    repair.value = res.data
    MessagePlugin.success(next ? '已开启严格修订与三类回归门禁' : '已切回轻量模式（已写审计）')
    await load()
    emit('updated')
  } catch {
    MessagePlugin.error('切换门禁模式失败')
  } finally {
    modeSaving.value = false
  }
}

async function saveOwner() {
  if (!issue.value || savingOwner.value) return
  savingOwner.value = true
  try {
    const body = selectedContactId.value
      ? {
          status: issue.value.status,
          owner_contact_id: selectedContactId.value,
          note: '更新业务联系人',
        }
      : {
          status: issue.value.status,
          owner_uid: '',
          owner_name: '',
          note: '清空业务联系人',
        }
    await updateIssue(issue.value.id, body)
    MessagePlugin.success('业务联系人已保存')
    await load()
    emit('updated')
  } catch {
    MessagePlugin.error('保存联系人失败，请检查权限')
  } finally {
    savingOwner.value = false
  }
}

function onReplySent() {
  justReplied.value = true
  void load()
  emit('updated')
}

async function quickResolve(defaultNote: string) {
  await updateStatus('resolved', defaultNote)
}

async function updateStatus(status: IssueStatus, overrideNote?: string) {
  if (!issue.value) return
  savingStatus.value = true
  try {
    const defaultNote =
      status === 'resolved' ? '已核实口径并完成闭环' : status === 'inprogress' ? '开始跟进处理' : '直接关闭'
    const willArchive = Boolean(autoArchiveOnClose.value && ['resolved', 'closed'].includes(status))
    await updateIssue(issue.value.id, {
      status,
      owner_contact_id: selectedContactId.value || undefined,
      note: overrideNote || closeNote.value.trim() || defaultNote,
      auto_archive: willArchive || undefined,
    })
    const labelMap: Record<IssueStatus, string> = {
      open: '已重置为待处理',
      inprogress: '已更新为「处理中」',
      resolved: willArchive ? '已标记为「已解决」并自动归档' : '已标记为「已解决」，已移入「已解决」队列',
      closed: willArchive ? '已关闭并自动归档' : '已直接关闭',
    }
    MessagePlugin.success(labelMap[status])
    closeNote.value = ''
    justReplied.value = false
    await load()
    emit('updated')
  } catch {
    MessagePlugin.error('状态更新失败（如开启了严格门禁，请先完成三类复测核验或切回轻量模式）')
  } finally {
    savingStatus.value = false
  }
}

async function runLifecycle(action: 'archive' | 'trash' | 'restore') {
  if (!issue.value || lifecycleBusy.value) return
  lifecycleBusy.value = true
  try {
    const noteMap = {
      archive: '人工归档留存',
      trash: '人工移入回收站',
      restore: '人工恢复至常规队列',
    }
    const res = await batchIssues({
      targets: [{ id: issue.value.id, updated_at: issue.value.updated_at }],
      action,
      note: noteMap[action],
    })
    if (res.data.some((x) => x.state === 'updated')) {
      const msgMap = {
        archive: '已归档至「已归档」队列',
        trash: '已移入「回收站」',
        restore: '已恢复至常规列表',
      }
      MessagePlugin.success(msgMap[action])
      await load()
      emit('updated')
    } else {
      MessagePlugin.warning('状态已变更，请刷新后重试')
      await load()
    }
  } catch {
    MessagePlugin.error('操作失败，请检查权限')
  } finally {
    lifecycleBusy.value = false
  }
}

async function runPermanentDelete() {
  if (!issue.value || lifecycleBusy.value) return
  lifecycleBusy.value = true
  try {
    await deleteTrashedIssue(issue.value.id)
    MessagePlugin.success('已永久删除该回收站工单')
    emit('deleted')
    if (!props.embedded) {
      await router.push({ name: 'knowledgeIssues', query: { visibility: 'trash' } })
    }
  } catch {
    MessagePlugin.error('永久删除失败（仅允许删除回收站内工单）')
  } finally {
    lifecycleBusy.value = false
  }
}

function openEditMeta() {
  if (!issue.value) return
  editMeta.title = issue.value.title || ''
  editMeta.kind = (issue.value.kind || 'missing') as IssueKind
  editMeta.description = issue.value.description || ''
  editMeta.expected = issue.value.expected || ''
  editMeta.open = true
}

async function saveEditMeta() {
  if (!issue.value || editMeta.saving) return
  if (!editMeta.title.trim()) {
    MessagePlugin.warning('问题标题不能为空')
    return
  }
  editMeta.saving = true
  try {
    await updateIssue(issue.value.id, {
      status: issue.value.status,
      title: editMeta.title.trim(),
      kind: editMeta.kind,
      description: editMeta.description.trim(),
      expected: editMeta.expected.trim(),
      note: '人工调整问题分类与描述信息',
    })
    editMeta.open = false
    MessagePlugin.success('问题分类与信息已保存')
    await load()
    emit('updated')
  } catch {
    MessagePlugin.error('保存修改失败，请检查权限')
  } finally {
    editMeta.saving = false
  }
}

watch(issueId, () => {
  justReplied.value = false
  retestRecords.value = []
  if (props.embedded) drawerTab.value = 'retest'
  void load()
})
onMounted(load)
</script>

<style scoped lang="less">
.case-wrap {
  max-width: 1440px;
  margin: 0 auto;
  display: grid;
  gap: 14px;
}
.case-wrap.embedded {
  max-width: none;
  gap: 12px;
}
.mb12 { margin-bottom: 12px; }
.mb6 { margin-bottom: 6px; }
.mt4 { margin-top: 4px; }
.mt6 { margin-top: 6px; }
.mt8 { margin-top: 8px; }
.pre-wrap { white-space: pre-wrap; overflow-wrap: anywhere; }

.case-top {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
  padding: 12px 16px;
  background: var(--td-bg-color-container);
  border: 1px solid var(--td-component-border);
  border-radius: var(--app-radius-lg);
}
.top-l, .top-r {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
}
.top-l h2 {
  margin: 0;
  font-size: var(--app-text-xl);
}

.hint-chip {
  display: inline-flex;
  align-items: center;
  padding: 2px 8px;
  border-radius: var(--app-radius-pill);
  font-size: var(--app-text-sm);
  border: 1px dashed var(--td-component-border);
  background: var(--td-bg-color-secondarycontainer);
  color: var(--td-text-color-secondary);
}
.hint-chip.err {
  border-color: var(--td-error-color-4);
  background: var(--td-error-color-1);
  color: var(--td-error-color);
}
.hint-chip.warn {
  border-color: var(--td-warning-color-4);
  background: var(--td-warning-color-1);
  color: var(--td-warning-color);
}
.hint-chip.brand {
  border-color: var(--td-brand-color-4);
  background: var(--td-brand-color-light);
  color: var(--td-brand-color);
}
.hint-chip.ok {
  border-color: var(--td-success-color-4);
  background: var(--td-success-color-1);
  color: var(--td-success-color);
}

.meta-strip {
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  gap: 10px;
  padding: 11px 14px;
  background: var(--td-bg-color-container);
  border: 1px solid var(--td-component-border);
  border-radius: var(--app-radius-lg);
}
.case-wrap.embedded .meta-strip {
  grid-template-columns: repeat(2, minmax(0, 1fr));
}
.meta-strip small {
  display: block;
  font-size: var(--app-text-sm);
  color: var(--td-text-color-placeholder);
}
.meta-strip b {
  display: block;
  font-size: var(--app-text-md);
  margin-top: 2px;
  overflow-wrap: anywhere;
}

.drawer-tabs {
  display: flex;
  gap: 4px;
  border-bottom: 1px solid var(--td-component-border);
  overflow-x: auto;
}
.drawer-tabs button {
  padding: 8px 12px;
  border: 0;
  border-bottom: 2px solid transparent;
  background: transparent;
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-md);
  cursor: pointer;
  white-space: nowrap;
}
.drawer-tabs button[aria-selected='true'] {
  color: var(--td-brand-color);
  border-bottom-color: var(--td-brand-color);
  font-weight: 600;
}

.drawer-body {
  display: grid;
  gap: 12px;
}
.case-grid {
  display: grid;
  grid-template-columns: minmax(0, 1.58fr) minmax(350px, 0.98fr);
  gap: 15px;
  align-items: start;
}
.case-left, .case-right {
  display: grid;
  gap: 14px;
  min-width: 0;
}
.case-wrap:not(.embedded) .case-right {
  position: sticky;
  top: 12px;
}

.copyable { cursor: pointer; }
.copyable:hover { color: var(--td-brand-color); }

.panel-card {
  background: var(--td-bg-color-container);
  border: 1px solid var(--td-component-border);
  border-radius: var(--app-radius-lg);
  overflow: hidden;
}
.panel-hd {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
  padding: 12px 16px;
  border-bottom: 1px solid var(--td-component-border);
}
.panel-hd.compact { border-bottom: 0; }
.panel-hd h3 { margin: 0; font-size: var(--app-text-base); display: inline; }
.panel-hd small { font-size: var(--app-text-sm); color: var(--td-text-color-placeholder); margin-left: 8px; }
.panel-bd { padding: 14px 16px; }

.desc-box {
  padding: 10px 12px;
  border-radius: var(--app-radius-md);
  background: var(--td-bg-color-secondarycontainer);
  font-size: var(--app-text-md);
  color: var(--td-text-color-secondary);
}
.att-box, .mat-box {
  display: grid;
  gap: 6px;
}
.att-link {
  display: inline-flex;
  align-items: center;
  padding: 4px 10px;
  border-radius: var(--app-radius-sm);
  border: 1px solid var(--td-component-border);
  background: var(--td-bg-color-secondarycontainer);
  color: var(--td-brand-color);
  font-size: var(--app-text-sm);
  text-decoration: none;
}
.att-link:hover { border-color: var(--td-brand-color); }
.mat-hd {
  display: flex;
  align-items: center;
  gap: 8px;
  flex-wrap: wrap;
  font-size: var(--app-text-md);
}
.mat-list {
  display: grid;
  gap: 6px;
}
.mat-item {
  border: 1px solid var(--td-component-border);
  border-radius: var(--app-radius-md);
  padding: 8px 10px;
  background: var(--td-bg-color-secondarycontainer);
  font-size: var(--app-text-md);
}
.mat-item summary {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-wrap: wrap;
  cursor: pointer;
}
.mat-lbl { font-weight: 500; }

.cmp-grid {
  display: grid;
  grid-template-columns: 1fr 1fr;
  gap: 12px;
}
.case-wrap.embedded .cmp-grid {
  grid-template-columns: 1fr;
}
.cmp-box {
  padding: 12px;
  border-radius: var(--app-radius-md);
  background: var(--td-bg-color-secondarycontainer);
  border: 1px solid var(--td-component-border);
}
.cmp-box.old { border-left: 3px solid var(--td-error-color); }
.cmp-box.new { border-left: 3px solid var(--td-success-color); }
.cmp-box h4 { margin: 0 0 6px; font-size: var(--app-text-md); color: var(--td-text-color-secondary); }
.cmp-hd {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 8px;
  margin-bottom: 4px;
}
.cmp-hd h4 { margin: 0; }
.review-note {
  padding: 6px 8px;
  border-radius: var(--app-radius-sm);
  background: var(--td-bg-color-container);
  font-size: var(--app-text-sm);
  color: var(--td-text-color-secondary);
}
.review-bar {
  display: grid;
  gap: 6px;
  padding-top: 8px;
  border-top: 1px dashed var(--td-component-border);
}
.hist-retests {
  border-top: 1px dashed var(--td-component-border);
  padding-top: 8px;
  font-size: var(--app-text-md);
}
.hist-retests summary {
  cursor: pointer;
  color: var(--td-brand-color);
}
.retest-mini-row {
  padding: 8px 10px;
  border-radius: var(--app-radius-sm);
  border: 1px solid var(--td-component-border);
  background: var(--td-bg-color-secondarycontainer);
  display: grid;
  gap: 4px;
}

.coord-box {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 10px;
  padding: 9px 12px;
  border-radius: var(--app-radius-md);
  border: 1px solid var(--td-brand-color-3);
  background: var(--td-brand-color-light);
}
.coord-val {
  font-size: var(--app-text-base);
  font-weight: 600;
  color: var(--td-text-color-primary);
}

.next-cta, .reply-done-bar {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
  padding: 10px 12px;
  border-radius: var(--app-radius-md);
  background: var(--td-success-color-1);
  border: 1px solid var(--td-success-color-3);
  font-size: var(--app-text-md);
}
.assign-row { display: flex; gap: 8px; align-items: center; }
.assign-row :deep(.t-select__wrap) { flex: 1; min-width: 0; }

.rtab-bar {
  display: flex;
  border-bottom: 1px solid var(--td-component-border);
  padding: 0 14px;
  gap: 8px;
}
.rtab-bar button {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  padding: 10px 8px;
  border: 0;
  border-bottom: 2px solid transparent;
  background: transparent;
  cursor: pointer;
  font-size: var(--app-text-md);
  color: var(--td-text-color-secondary);
}
.rtab-bar button[aria-selected='true'] {
  color: var(--td-brand-color);
  border-bottom-color: var(--td-brand-color);
  font-weight: 600;
}
.dot-err {
  width: 7px;
  height: 7px;
  border-radius: 50%;
  background: var(--td-error-color);
}

.grid12 { display: grid; gap: 12px; }
.grid10 { display: grid; gap: 10px; }
.grid8 { display: grid; gap: 8px; }
.grid6 { display: grid; gap: 6px; }
.row-gap { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.row-between { display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap; }
.chips { display: flex; flex-wrap: wrap; gap: 6px; }
.fld { display: grid; gap: 5px; font-size: var(--app-text-md); color: var(--td-text-color-secondary); }
.tl { list-style: none; margin: 0; padding: 0; display: grid; gap: 10px; font-size: var(--app-text-md); }
.tl-hd { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.tl-note { color: var(--td-text-color-secondary); margin-top: 3px; white-space: pre-wrap; }
.mini { font-size: var(--app-text-sm); color: var(--td-text-color-placeholder); }

@media (max-width: 1120px) {
  .case-grid, .cmp-grid { grid-template-columns: minmax(0, 1fr); }
  .meta-strip { grid-template-columns: repeat(2, minmax(0, 1fr)); }
  .case-wrap:not(.embedded) .case-right { position: static; }
}
</style>
