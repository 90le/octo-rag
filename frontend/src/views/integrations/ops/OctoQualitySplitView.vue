<template>
  <div class="q-shell">
    <div class="q-subbar">
      <div class="row-gap">
        <div class="seg">
          <button type="button" :aria-pressed="sub === 'review'" @click="sub = 'review'">
            样本复核流水线 ({{ page?.total ?? 0 }})
          </button>
          <button type="button" :aria-pressed="sub === 'insight'" @click="sub = 'insight'">
            问题组与相似候选 ({{ page?.stats.groups?.length ?? 0 }})
          </button>
        </div>
        <t-select
          v-if="sub === 'review' && topicOptions.length"
          v-model="qTopic"
          size="small"
          clearable
          filterable
          style="width: 168px"
          placeholder="全部规范主题"
          :options="topicOptions"
          @change="resetAndLoad"
        />
        <button
          v-if="aiStatus"
          type="button"
          class="ai-status-pill"
          :class="{ busy: aiStatus.running_now || aiStatus.working > 0 }"
          title="查看 AI 后台复核配置与实时额度"
          @click="emit('open-settings')"
        >
          <span class="ai-dot" />
          <span>
            AI 今日 {{ aiStatus.today_used }}/{{ aiStatus.daily_limit }} · 排队 {{ aiStatus.queued }} · 私聊已析 {{ aiStatus.dm_reviewed }}
          </span>
        </button>
      </div>
      <div class="subbar-r">
        <t-button size="small" theme="primary" @click="openAgentTriage">⚡ AI Agent 智能处理</t-button>
        <t-button size="small" variant="outline" :loading="runningNow" @click="triggerScanNow">立即 AI 扫描</t-button>
        <t-button size="small" variant="outline" @click="emit('open-settings')">复核设置</t-button>
      </div>
    </div>

    <t-loading :loading="loading" class="q-main">
      <div v-if="sub === 'review'" class="split-shell">
        <!-- Left Paginated List -->
        <div class="split-list">
          <t-alert v-if="page?.truncated" theme="warning" :close="false" class="trunc-alert">
            当前窗口已触及 12,000 条样本上限，建议缩短时间范围核对完整记录。
          </t-alert>
          <div v-if="undoBanner" class="undo-bar">
            <span class="ellipsis">{{ undoBanner.text }}</span>
            <div class="row-gap">
              <t-button size="small" theme="primary" variant="text" :loading="submitting" @click="runUndo">撤销</t-button>
              <t-button size="small" variant="text" @click="undoBanner = null">×</t-button>
            </div>
          </div>
          <t-alert v-if="batchNotice" theme="info" close @close="batchNotice = ''">
            {{ batchNotice }}
          </t-alert>

          <div class="list-hd">
            <!-- Mutually Exclusive Category Row 1: Active Triage -->
            <div class="pill-group">
              <span class="grp-lbl">待审</span>
              <div class="pills">
                <button
                  v-for="f in activeFilterTabs"
                  :key="f.v"
                  type="button"
                  class="pill-btn"
                  :aria-pressed="qFilter === f.v"
                  @click="pickFilter(f.v)"
                >
                  {{ f.label }}
                  <span v-if="tabCount(f.v) > 0" class="pill-cnt">{{ tabCount(f.v) }}</span>
                </button>
              </div>
            </div>
            <!-- Mutually Exclusive Category Row 2: Handled / Archived / Trash -->
            <div class="pill-group secondary">
              <span class="grp-lbl">已分流</span>
              <div class="pills">
                <button
                  v-for="f in handledFilterTabs"
                  :key="f.v"
                  type="button"
                  class="pill-btn"
                  :aria-pressed="qFilter === f.v"
                  @click="pickFilter(f.v)"
                >
                  {{ f.label }}
                  <span v-if="tabCount(f.v) > 0" class="pill-cnt">{{ tabCount(f.v) }}</span>
                </button>
              </div>
            </div>

            <div class="list-meta">
              <t-checkbox :checked="allChecked" @change="toggleAll">全选本页</t-checkbox>
              <span class="mini">
                共 {{ page?.total ?? 0 }} 条 · 第 {{ pageNum }}/{{ totalPages }} 页
                <span v-if="qGroup" class="grp-clear" @click="clearGroupFilter">· 已按问法组筛选 [清除]</span>
              </span>
            </div>
          </div>

          <div class="list-body">
            <div
              v-for="row in rows"
              :key="row.id"
              class="q-card"
              :class="{ active: active?.id === row.id, done: isRowHandled(row) }"
              @click="selectRow(row)"
            >
              <t-checkbox :checked="checkedIds.has(row.id)" @click.stop @change="(v: boolean) => toggleOne(row.id, v)" />
              <div class="min0">
                <div class="q-card-top">
                  <span class="q-card-title">{{ row.question }}</span>
                  <t-tag size="small" variant="light" :theme="rowTone(row)">{{ rowBadge(row) }}</t-tag>
                </div>
                <div class="q-card-ans">{{ row.answer || '（未送达完整答复 / 对话中断）' }}</div>
                <div class="q-card-meta">
                  <t-tag size="small" variant="outline">{{ sourceLabel(row.source_type) }}</t-tag>
                  <span>{{ row.scope_name || '已核验区域' }}</span>
                  <t-tag v-if="row.review?.topic" size="small" theme="primary" variant="outline">{{ row.review.topic }}</t-tag>
                  <span v-if="row.unanswered_repeats > 1 && !isRowHandled(row)" class="warn-txt">· 反复未答 {{ row.unanswered_repeats }} 次</span>
                  <t-tag v-if="row.unavailable_sources > 0 && !isRowHandled(row)" size="small" theme="danger" variant="light">资料不可读</t-tag>
                  <t-tag v-if="row.review?.disposition" size="small" variant="light" :theme="dispTagTheme(row.review.disposition)">
                    {{ dispositionLabels[row.review.disposition] || row.review.disposition }}
                  </t-tag>
                  <t-tag v-if="row.review?.issue_id" size="small" theme="primary" variant="light">已关联工单</t-tag>
                </div>
              </div>
            </div>
            <t-empty v-if="!rows.length && !loading" :description="emptyStateText" style="padding: 40px 0" />
          </div>

          <div v-if="(page?.total ?? 0) > pageSize" class="list-pager">
            <t-pagination
              v-model:current="pageNum"
              :total="page?.total ?? 0"
              :page-size="pageSize"
              :show-page-size="false"
              size="small"
              theme="simple"
              @current-change="load"
            />
          </div>
        </div>

        <!-- Right Sticky Review Panel -->
        <div class="split-detail" :class="{ 'mobile-open': mobileDetailOpen }">
          <template v-if="active">
            <div class="sd-hd">
              <div class="min0">
                <div class="sd-title-row">
                  <h3>{{ active.question }}</h3>
                  <t-tag size="small" variant="light">{{ sourceLabel(active.source_type) }}</t-tag>
                  <button type="button" class="topic-edit-chip" title="点击编辑或归类业务主题" @click="openSingleTopicDialog">
                    {{ active.review?.topic ? `主题：${active.review.topic} ✎` : '+ 设置主题' }}
                  </button>
                </div>
                <div class="mini">
                  {{ active.asker_name || '成员' }} · {{ formatTime(active.created_at) }} · {{ active.scope_name }} ·
                  <span class="msg-ref" :title="active.id" @click="copyMsgId(active.id)">{{ shortMsgId(active.id) }}</span>
                </div>
              </div>
              <div class="sd-nav">
                <span class="mini">{{ activeIndex + 1 }} / {{ rows.length }}</span>
                <t-button size="small" variant="outline" :disabled="activeIndex <= 0" @click="step(-1)">↑ K</t-button>
                <t-button size="small" variant="outline" :disabled="activeIndex >= rows.length - 1" @click="step(1)">↓ J</t-button>
                <t-button size="small" variant="text" class="only-narrow" @click="mobileDetailOpen = false">关闭</t-button>
              </div>
            </div>

            <div class="sd-body">
              <!-- 3-Column Independent Judgment Chain -->
              <section class="chain-grid" aria-label="独立判断链">
                <div class="chain-box">
                  <small>1. AI 复核建议（仅作参考）</small>
                  <div class="chain-val row-gap">
                    <t-tag size="small" variant="light" :theme="aiTagTheme(active)">{{ aiStatusLabel(active) }}</t-tag>
                    <t-tag v-if="active.review?.confidence" size="small" variant="outline">
                      置信度：{{ confidenceLabels[active.review.confidence] || active.review.confidence }}
                    </t-tag>
                  </div>
                  <div class="mini">{{ active.review?.title || (active.review?.reason ? active.review.reason.slice(0, 48) : '可触发 AI 扫描或深度取证') }}</div>
                </div>
                <div class="chain-box">
                  <small>2. 人工处置分类（严格互斥）</small>
                  <div class="chain-val">
                    <t-tag v-if="active.review?.disposition" size="small" :theme="dispTagTheme(active.review.disposition)" variant="light">
                      {{ dispositionLabels[active.review.disposition] || active.review.disposition }}
                    </t-tag>
                    <t-tag v-else-if="active.review?.issue_id" size="small" theme="success" variant="light">已关联/建单处理</t-tag>
                    <t-tag v-else size="small" theme="warning" variant="light">待人工分流</t-tag>
                  </div>
                  <div class="mini">标记无需处理/已阅/归档/回收后自动移出其它分类</div>
                </div>
                <div class="chain-box">
                  <small>3. 关联问题工单</small>
                  <div class="chain-val row-gap">
                    <template v-if="active.review?.issue_id">
                      <t-button
                        size="small"
                        variant="text"
                        theme="primary"
                        style="padding: 0; height: auto"
                        @click="router.push({ name: 'knowledgeIssueDetail', params: { issueId: active.review.issue_id } })"
                      >
                        打开工单 #{{ active.review.issue_id.slice(0, 8) }} →
                      </t-button>
                      <t-button size="small" variant="text" theme="danger" style="padding: 0; height: auto" @click="unlinkActiveIssue">
                        取消关联
                      </t-button>
                    </template>
                    <t-tag v-else size="small" variant="outline">未关联工单</t-tag>
                  </div>
                  <div class="mini">关联或建单后自动清理旧的无需处理/观察标记</div>
                </div>
              </section>

              <t-alert v-if="active.source_type === 'dm'" theme="info" :close="false">
                <strong>私聊样本隔离边界（dm: 独立分组）</strong>：仅工作区管理员可见，后台 AI 复核与按需深度取证均已支持私聊；转单与回告仅发回原私聊会话。
              </t-alert>

              <t-alert v-if="isTechnicalOrParseIssue(active)" theme="warning" :close="false">
                <strong>故障与缺口边界提示（R06）</strong>：该轮问答存在对话中断、检索警告或不可读取资料，默认类型已锁定为「Bug / 故障排查」，不直接归为知识缺口。
              </t-alert>

              <div class="bubble user">
                <div class="bubble-hd"><b>{{ active.asker_name || '用户' }}（原始提问）</b><span>{{ active.scope_name }}</span></div>
                <OctoMarkdown :text="active.question" />
              </div>

              <div class="bubble">
                <div class="bubble-hd">
                  <b>{{ active.bot_name || 'Octo Bot' }}（当时答复）</b>
                  <t-tag size="small" :theme="active.interrupted ? 'danger' : 'success'" variant="light">
                    {{ active.interrupted ? 'is_completed=false 中途中断' : outcomeLabels[active.outcome] || '已完成' }}
                  </t-tag>
                </div>
                <OctoMarkdown :text="active.answer" empty="（未生成完整答复）" />
                <details v-if="active.agent_trace?.length" class="trace-det">
                  <summary>查看 Agent 工具检索轨迹（{{ active.agent_trace.length }} 步）</summary>
                  <div class="src-tags" style="margin-top: 6px">
                    <t-tag v-for="(tr, idx) in active.agent_trace" :key="idx" size="small" variant="outline">
                      {{ idx + 1 }}. {{ tr }}
                    </t-tag>
                  </div>
                </details>
                <div v-if="active.sources?.length" class="src-list">
                  <span class="mini">命中资产线索（{{ active.sources.length }} 条 · 当前不可读 {{ active.unavailable_sources }} 条）：</span>
                  <div class="src-tags">
                    <t-tag v-for="(s, i) in active.sources" :key="i" size="small" variant="outline">
                      {{ s.wiki_slug || s.chunk_id || s.library }}
                    </t-tag>
                  </div>
                </div>
              </div>

              <!-- Structured AI Insight Card (renders persisted background AI findings directly + on-demand deep re-check) -->
              <div class="ai-card" :class="{ err: active.review?.state === 'failed' }">
                <div class="row-between">
                  <b>AI 深度原文取证与核查结论</b>
                  <div class="row-gap">
                    <t-select
                      v-model="analyzeKbId"
                      size="small"
                      :options="kbSelectOpts"
                      filterable
                      placeholder="核查知识库"
                      style="width: 165px"
                    />
                    <t-button
                      v-if="active.review?.state === 'failed'"
                      size="small"
                      theme="danger"
                      variant="outline"
                      :loading="retrying"
                      @click="retrySingle(active.id)"
                    >
                      重试复核
                    </t-button>
                    <t-button
                      size="small"
                      theme="primary"
                      variant="outline"
                      :loading="analyzing"
                      :disabled="!analyzeKbId"
                      @click="runDeepAnalyze"
                    >
                      AI 深度取证复核
                    </t-button>
                  </div>
                </div>
                <t-alert v-if="analyzeError" theme="warning" :close="false">{{ analyzeError }}</t-alert>

                <!-- Live deep draft OR persisted background finding -->
                <template v-if="effectiveFinding">
                  <div class="row-gap">
                    <t-tag size="small" theme="primary" variant="light">
                      {{ categoryLabels[effectiveFinding.category] || effectiveFinding.category || 'AI 复核' }}
                    </t-tag>
                    <t-tag v-if="effectiveFinding.root_cause && effectiveFinding.root_cause !== 'none'" size="small" variant="outline">
                      根因：{{ rootCauseLabels[effectiveFinding.root_cause] || effectiveFinding.root_cause }}
                    </t-tag>
                    <b v-if="effectiveFinding.title">{{ effectiveFinding.title }}</b>
                  </div>
                  <p v-if="effectiveFinding.reason" class="ai-reason">{{ effectiveFinding.reason }}</p>
                  <div v-if="effectiveFinding.suggestion" class="mini"><b>维护建议：</b>{{ effectiveFinding.suggestion }}</div>
                  <div v-if="effectiveFinding.suggested_reply" class="reply-hint">
                    <div class="row-between">
                      <b>AI 建议给提问者的补充/澄清话术</b>
                      <t-button size="small" variant="text" theme="primary" @click="copyText(effectiveFinding.suggested_reply, '建议话术')">
                        复制话术
                      </t-button>
                    </div>
                    <div class="mini">{{ effectiveFinding.suggested_reply }}</div>
                  </div>
                  <div v-if="effectiveFinding.evidence?.length" class="quote-list">
                    <blockquote v-for="(ev, idx) in effectiveFinding.evidence" :key="idx" class="ev-quote">
                      <small>{{ deepDraft?.excerpts.find((e) => e.id === ev.ref)?.label || ev.ref }}</small>
                      <div>{{ ev.quote }}</div>
                    </blockquote>
                  </div>
                  <details
                    v-for="src in (deepDraft?.excerpts || []).filter((x) => x.id.startsWith('S'))"
                    :key="src.id"
                    class="trace-det"
                  >
                    <summary>{{ src.label }} · {{ src.status === 'current' ? '当前资料可读取' : '当前不可读取' }}</summary>
                    <p v-if="src.text" class="mini" style="margin-top: 6px; white-space: pre-wrap">{{ src.text }}</p>
                  </details>
                </template>
                <p v-else class="mini">
                  当前样本尚未产出 AI 复核结论。点击「AI 深度取证复核」可实时比对现行文档与 Wiki，或点击顶部「立即 AI 扫描」批量分析。
                </p>
              </div>
            </div>

            <!-- Context-Aware Sticky Action Dock -->
            <div class="sd-dock">
              <div v-if="dockMode === 'link'" class="dock-panel">
                <div class="row-between">
                  <b>归并至已有问题（累计同根因证据，不重复建单）</b>
                  <t-button size="small" variant="text" @click="dockMode = ''">收起</t-button>
                </div>
                <div class="row-gap">
                  <t-select
                    v-model="linkIssueId"
                    :options="linkIssueOpts"
                    :loading="loadingLinkIssues"
                    filterable
                    placeholder="搜索当前在办的问题工单..."
                    style="flex: 1; min-width: 240px"
                  />
                  <t-button theme="primary" size="small" :loading="submitting" :disabled="!linkIssueId" @click="submitLinkIssue">
                    确认归并
                  </t-button>
                </div>
              </div>

              <div v-else-if="dockMode === 'new'" class="dock-panel">
                <div class="row-between">
                  <b>确认登记新问题（建单后自动归入「已关联问题」）</b>
                  <t-button size="small" variant="text" @click="dockMode = ''">收起</t-button>
                </div>
                <div class="form-grid">
                  <t-input v-model="newIssue.title" placeholder="问题标题 *" class="full" :maxlength="120" />
                  <t-select v-model="newIssue.kbId" :options="kbSelectOpts" placeholder="所属产品知识库 *" filterable @change="loadNewIssueContacts" />
                  <t-select v-model="newIssue.kind" :options="kindOpts" />
                  <t-select
                    v-model="newIssue.contactId"
                    :options="newIssueContacts"
                    clearable
                    filterable
                    placeholder="业务联系人（可选，留空不阻断）"
                    class="full"
                  />
                  <t-input v-model="newIssue.note" placeholder="核查结论或需要补充的口径（可选）" class="full" />
                </div>
                <t-alert v-if="isTechnicalOrParseIssue(active) && newIssue.kind === 'missing'" theme="warning" :close="false">
                  R06 提醒：当前样本为对话中断或解析/检索异常，建议改选「Bug / 故障反馈」而非「知识缺口」。
                </t-alert>
                <div class="row-between">
                  <span class="mini">仅记录归属，不会自动修改知识库或发送通知</span>
                  <t-button theme="primary" size="small" :loading="submitting" @click="submitNewIssue">确认登记并进入处理 →</t-button>
                </div>
              </div>

              <div class="dock-actions">
                <!-- Trash queue dock -->
                <div v-if="active.review?.disposition === 'trash'" class="dock-l">
                  <t-button size="small" theme="primary" :loading="submitting" @click="applyLifecycle('restore')">
                    ↩ 恢复至待审
                  </t-button>
                  <t-popconfirm
                    content="彻底移除后，该条记录将从所有知识运营列表与统计中永久隐藏（不影响原始聊天审计留存），确认移除？"
                    @confirm="applyLifecycle('delete')"
                  >
                    <t-button size="small" theme="danger" variant="outline" :loading="submitting">彻底移除</t-button>
                  </t-popconfirm>
                </div>

                <!-- Archived queue dock -->
                <div v-else-if="active.review?.disposition === 'archived'" class="dock-l">
                  <t-button size="small" theme="primary" :loading="submitting" @click="applyLifecycle('restore')">
                    ↩ 恢复至待审
                  </t-button>
                  <t-button size="small" theme="danger" variant="outline" :loading="submitting" @click="applyLifecycle('trash')">
                    移入回收站
                  </t-button>
                </div>

                <!-- Dismissed / Seen / Watching dock -->
                <div v-else-if="active.review?.disposition" class="dock-l">
                  <t-button size="small" theme="primary" variant="outline" :loading="submitting" @click="applyLifecycle('restore')">
                    ↩ 撤销处理（回到待审）
                  </t-button>
                  <t-button size="small" variant="outline" @click="openLinkDock">归并已有问题</t-button>
                  <t-button size="small" variant="outline" @click="dockMode = dockMode === 'new' ? '' : 'new'">+ 转新问题</t-button>
                  <t-button size="small" variant="outline" :loading="submitting" @click="applyLifecycle('archive')">归档</t-button>
                  <t-button size="small" theme="danger" variant="text" :loading="submitting" @click="applyLifecycle('trash')">
                    移入回收站
                  </t-button>
                </div>

                <!-- Active / Linked dock -->
                <div v-else class="dock-l">
                  <t-button size="small" theme="success" variant="outline" :loading="submitting" @click="applyDisposition('dismiss')">
                    ✓ 无需处理 (1)
                  </t-button>
                  <t-button size="small" variant="outline" :loading="submitting" @click="applyDisposition('seen')">已阅</t-button>
                  <t-button size="small" variant="outline" :loading="submitting" @click="applyDisposition('watch')">观察 (4)</t-button>
                  <t-button size="small" variant="outline" @click="openLinkDock">归并问题 (2)</t-button>
                  <t-button size="small" theme="primary" variant="outline" @click="dockMode = dockMode === 'new' ? '' : 'new'">
                    + 登记新问题 (3)
                  </t-button>
                  <t-button size="small" variant="text" :loading="submitting" @click="applyLifecycle('archive')">归档</t-button>
                  <t-button size="small" theme="danger" variant="text" :loading="submitting" @click="applyLifecycle('trash')">回收站</t-button>
                </div>

                <t-button
                  v-if="active.review?.issue_id"
                  size="small"
                  theme="primary"
                  @click="router.push({ name: 'knowledgeIssueDetail', params: { issueId: active.review.issue_id } })"
                >
                  打开已关联工单 →
                </t-button>
              </div>
            </div>
          </template>
          <t-empty v-else description="请在左侧选择一条问答样本进行复核" style="margin: auto" />
        </div>
      </div>

      <!-- Sub-View 2: Question Groups & Similar Candidate Governance -->
      <div v-else class="insight-wrap">
        <div class="insight-grid">
          <section class="panel-card">
            <div class="panel-hd">
              <div>
                <h3>已汇总问题组（仅统计活跃与已关联样本，自动剔除无需处理与回收站）</h3>
                <small>私聊样本与群聊严格隔离，不跨范围自动合并</small>
              </div>
            </div>
            <t-table :data="page?.stats.groups || []" :columns="groupCols" row-key="id" size="small" empty="当前窗口暂无聚合问题组">
              <template #actions="{ row }">
                <div class="row-gap">
                  <t-button size="small" variant="text" theme="primary" @click="drillGroup(row)">查看样本</t-button>
                  <t-button v-if="row.count > 1 && !String(row.id).startsWith('dm:')" size="small" variant="text" @click="splitGroup(row)">
                    拆分示例
                  </t-button>
                </div>
              </template>
            </t-table>
          </section>

          <section class="panel-card">
            <div class="panel-hd">
              <div>
                <h3>语义相似候选</h3>
                <small>条件一致可合并归组，适用条件不同请保留独立</small>
              </div>
            </div>
            <div class="panel-bd grid10">
              <div v-for="(pair, idx) in page?.stats.similar || []" :key="idx" class="sim-card">
                <div class="sim-title">「{{ pair.a.question }}」 ↔ 「{{ pair.b.question }}」</div>
                <div class="mini">
                  组 A：{{ pair.a.count }} 次 / {{ pair.a.users }} 人 ｜ 组 B：{{ pair.b.count }} 次 / {{ pair.b.users }} 人
                </div>
                <div class="row-gap">
                  <t-button size="small" theme="primary" variant="outline" :loading="submitting" @click="mergeSimilarPair(pair)">
                    合并 B 到 A
                  </t-button>
                  <t-button size="small" variant="text" @click="drillGroup(pair.a)">核对样本</t-button>
                </div>
              </div>
              <t-empty v-if="!(page?.stats.similar || []).length" description="当前窗口暂无相似问法合并候选" />
            </div>
          </section>
        </div>
      </div>
    </t-loading>

    <!-- Context-Aware Floating Batch Bar -->
    <div v-if="checkedIds.size > 0 && sub === 'review'" class="float-bar">
      <b>已选 {{ checkedIds.size }} 条</b>
      <template v-if="qFilter === 'trash'">
        <t-button size="small" theme="primary" :loading="submitting" @click="bulkAction('restore', '')">批量恢复至待审</t-button>
        <t-popconfirm content="确认彻底移除所选回收站记录？移除后不再出现在运营列表与统计中。" @confirm="bulkAction('delete', '')">
          <t-button size="small" theme="danger" :loading="submitting">批量彻底移除</t-button>
        </t-popconfirm>
      </template>
      <template v-else-if="qFilter === 'archived' || qFilter === 'dismissed' || qFilter === 'done' || qFilter === 'watching'">
        <t-button size="small" theme="primary" :loading="submitting" @click="bulkAction('restore', '')">批量恢复至待审</t-button>
        <t-button v-if="qFilter !== 'archived'" size="small" variant="outline" :loading="submitting" @click="bulkAction('archive', '')">批量归档</t-button>
        <t-button size="small" variant="outline" :loading="submitting" @click="bulkAction('trash', '')">移入回收站</t-button>
      </template>
      <template v-else>
        <t-button size="small" theme="primary" :loading="submitting" @click="bulkAction('disposition', 'dismiss')">无需处理</t-button>
        <t-button size="small" variant="outline" :loading="submitting" @click="bulkAction('disposition', 'seen')">已阅</t-button>
        <t-button size="small" variant="outline" :loading="submitting" @click="bulkAction('disposition', 'watch')">观察</t-button>
        <t-button size="small" variant="outline" :loading="submitting" @click="openTopicDialog">设置主题</t-button>
        <t-button size="small" variant="outline" :loading="submitting" @click="bulkAction('review', '')">加入 AI 复核</t-button>
        <t-button size="small" variant="outline" :loading="submitting" @click="bulkAction('archive', '')">归档</t-button>
        <t-button size="small" variant="outline" :loading="submitting" @click="bulkAction('trash', '')">回收站</t-button>
      </template>
      <t-button size="small" variant="text" class="float-cancel" @click="checkedIds.clear()">取消</t-button>
    </div>

    <!-- Bulk / Single Topic Dialog with Canonical Topic Suggestions -->
    <t-dialog v-model:visible="topicDialogOpen" :header="topicSingleMode ? '设置本条样本规范主题' : '批量设置规范业务主题'" width="460px" @confirm="confirmTopicDialog">
      <div class="grid10">
        <t-input v-model="bulkTopicInput" clearable placeholder="输入 2～8 字规范业务主题，留空可清除主题" :maxlength="40" />
        <div v-if="topicOptions.length" class="topic-sugs">
          <span class="mini">已有规范主题（点击快速选用）：</span>
          <div class="src-tags">
            <button
              v-for="tp in topicOptions.slice(0, 12)"
              :key="tp.value"
              type="button"
              class="topic-chip"
              @click="bulkTopicInput = tp.value"
            >
              {{ tp.value }}
            </button>
          </div>
        </div>
      </div>
    </t-dialog>

    <!-- AI Agent Auto-Triage Preview & Confirm Modal -->
    <t-dialog
      v-model:visible="triageOpen"
      header="⚡ AI Agent 智能分流与批量处理（预览 → 确认执行）"
      width="820px"
      :confirm-btn="{ content: '确认执行所选 Agent 方案', loading: triageApplying, disabled: !hasTriageSelection }"
      @confirm="executeAgentTriage"
    >
      <t-loading :loading="triageLoading">
        <div v-if="triagePlan" class="triage-body">
          <t-alert theme="info" :close="false">
            当前筛选窗口共有 <b>{{ triagePlan.active_total }}</b> 条活跃未处理样本。Agent 已按 AI 复核结论、R06 故障守卫与在办工单相似度自动规划分流；所有更改严格落库审计，执行后样本自动归入对应分类且不再串流。
          </t-alert>

          <!-- Bucket 1: Safe Auto-Dismiss -->
          <section v-if="triagePlan.auto_dismiss.length" class="tr-sec">
            <div class="tr-hd">
              <t-checkbox v-model="triageSel.enableDismiss">
                <b>1. 自动归入「无需处理」（{{ triagePlan.auto_dismiss.length }} 条）</b>
              </t-checkbox>
              <t-tag size="small" theme="success" variant="light">AI 确认答复可用且零故障</t-tag>
            </div>
            <div v-if="triageSel.enableDismiss" class="tr-list">
              <label v-for="it in triagePlan.auto_dismiss" :key="it.message_id" class="tr-row">
                <t-checkbox :checked="triageSel.dismissIds.has(it.message_id)" @change="(v: boolean) => toggleSet(triageSel.dismissIds, it.message_id, v)" />
                <div class="min0">
                  <div class="ellipsis"><b>{{ it.question }}</b></div>
                  <div class="mini">{{ it.scope_name }} · {{ it.reason }}</div>
                </div>
              </label>
            </div>
          </section>

          <!-- Bucket 2: Safe Auto-Watch -->
          <section v-if="triagePlan.auto_watch.length" class="tr-sec">
            <div class="tr-hd">
              <t-checkbox v-model="triageSel.enableWatch">
                <b>2. 自动归入「观察中」（{{ triagePlan.auto_watch.length }} 条）</b>
              </t-checkbox>
              <t-tag size="small" theme="primary" variant="light">偶发/暂无需建单</t-tag>
            </div>
            <div v-if="triageSel.enableWatch" class="tr-list">
              <label v-for="it in triagePlan.auto_watch" :key="it.message_id" class="tr-row">
                <t-checkbox :checked="triageSel.watchIds.has(it.message_id)" @change="(v: boolean) => toggleSet(triageSel.watchIds, it.message_id, v)" />
                <div class="min0">
                  <div class="ellipsis"><b>{{ it.question }}</b></div>
                  <div class="mini">{{ it.scope_name }} · {{ it.reason }}</div>
                </div>
              </label>
            </div>
          </section>

          <!-- Bucket 3: Auto-Link to Existing Open Issue -->
          <section v-if="triagePlan.auto_link.length" class="tr-sec">
            <div class="tr-hd">
              <t-checkbox v-model="triageSel.enableLink">
                <b>3. 自动归并至已有在办工单（{{ triagePlan.auto_link.length }} 条）</b>
              </t-checkbox>
              <t-tag size="small" theme="warning" variant="light">防重复建单</t-tag>
            </div>
            <div v-if="triageSel.enableLink" class="tr-list">
              <label v-for="it in triagePlan.auto_link" :key="it.message_id" class="tr-row">
                <t-checkbox :checked="triageSel.linkIds.has(it.message_id)" @change="(v: boolean) => toggleSet(triageSel.linkIds, it.message_id, v)" />
                <div class="min0">
                  <div class="ellipsis"><b>{{ it.question }}</b> → 归并到「{{ it.target_issue_title }}」</div>
                  <div class="mini">{{ it.knowledge_base_name }} · 相似度 {{ Math.round((it.similarity || 0) * 100) }}%</div>
                </div>
              </label>
            </div>
          </section>

          <!-- Bucket 4: R06-Safe Batch Issue Creation -->
          <section v-if="triagePlan.create_issue.length" class="tr-sec">
            <div class="tr-hd">
              <t-checkbox v-model="triageSel.enableCreate">
                <b>4. 批量登记新问题工单（{{ triagePlan.create_issue.length }} 条）</b>
              </t-checkbox>
              <t-checkbox v-model="triageSel.claimCreated">新建后自动由我认领跟进</t-checkbox>
            </div>
            <div v-if="triageSel.enableCreate" class="tr-list">
              <label v-for="it in triagePlan.create_issue" :key="it.message_id" class="tr-row">
                <t-checkbox :checked="triageSel.createIds.has(it.message_id)" @change="(v: boolean) => toggleSet(triageSel.createIds, it.message_id, v)" />
                <div class="min0">
                  <div class="row-gap">
                    <t-tag size="small" variant="light" :theme="it.suggested_kind === 'bug' ? 'danger' : 'warning'">
                      {{ it.suggested_kind === 'bug' ? 'Bug / 故障' : it.suggested_kind === 'missing' ? '知识缺口' : '优化建议' }}
                    </t-tag>
                    <b class="ellipsis">{{ it.suggested_title || it.question }}</b>
                  </div>
                  <div class="mini">{{ it.knowledge_base_name }} · {{ it.scope_name }} · {{ it.reason }}</div>
                </div>
              </label>
            </div>
          </section>

          <!-- Bucket 5: Unreviewed / Failed Queue -->
          <section v-if="triagePlan.unreviewed_ids.length || triagePlan.failed_ids.length" class="tr-sec">
            <div class="tr-hd">
              <t-checkbox v-model="triageSel.enqueueUnreviewed">
                <b>
                  5. 将未复核（{{ triagePlan.unreviewed_ids.length }}）与失败（{{ triagePlan.failed_ids.length }}）样本加入队列并立即运行 AI 复核
                </b>
              </t-checkbox>
            </div>
          </section>

          <t-empty
            v-if="!triagePlan.auto_dismiss.length && !triagePlan.auto_watch.length && !triagePlan.auto_link.length && !triagePlan.create_issue.length && !triagePlan.unreviewed_ids.length && !triagePlan.failed_ids.length"
            description="当前筛选窗口暂无可自动分流的活跃样本"
          />
        </div>
      </t-loading>
    </t-dialog>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useRoute, useRouter } from 'vue-router'
import { MessagePlugin } from 'tdesign-vue-next'
import { useOpsRequests } from './useOpsRequests'
import { useAuthStore } from '@/stores/auth'
import {
  analyzeQuality,
  applyAgentTriage,
  batchQuality,
  convertQualityToIssue,
  listContacts,
  listIssues,
  listQuality,
  previewAgentTriage,
  qualityStatus,
  retryFailedQuality,
  runQualityNow,
  type AgentTriagePreview,
  type IssueKind,
  type QualityDraft,
  type QualityGroup,
  type QualityPage,
  type QualityRow,
  type QualityStatusView,
} from '@/api/octo-business'
import OctoMarkdown from '../OctoMarkdown.vue'
import { defaultIssueKindForQA, opsScope, resolveScopeQuery } from './useOctoOpsScope'

const props = defineProps<{ kbs: Array<{ id: string; name: string }> }>()
const emit = defineEmits<{ 'open-settings': []; 'counts-stale': [] }>()
const { t } = useI18n()
const route = useRoute()
const router = useRouter()
const requests = useOpsRequests()
const auth = useAuthStore()
// The parent remounts this view for each workspace. A second request also
// reads the current header from storage, which another tab can change first.
const tenantAtMount = auth.effectiveTenantId
const headerAtMount = localStorage.getItem('weknora_selected_tenant_id')
function activeWorkspace() {
  return requests.active() && !!tenantAtMount && auth.effectiveTenantId === tenantAtMount
    && (!headerAtMount || headerAtMount === String(tenantAtMount))
    && localStorage.getItem('weknora_selected_tenant_id') === headerAtMount
}

const sub = ref<'review' | 'insight'>(route.query.tab === 'insight' ? 'insight' : 'review')
const qFilter = ref(String(route.query.filter || 'attention'))
const qTopic = ref(String(route.query.topic || ''))
const qGroup = ref(String(route.query.group || ''))
const pageNum = ref(1)
const pageSize = 20
const loading = ref(false)
const retrying = ref(false)
const runningNow = ref(false)
const submitting = ref(false)
const analyzing = ref(false)
const page = ref<QualityPage | null>(null)
const aiStatus = ref<QualityStatusView | null>(null)
const activeId = ref(String(route.query.sample || ''))
const mobileDetailOpen = ref(false)
const checkedIds = reactive(new Set<string>())
const batchNotice = ref('')
const dockMode = ref<'' | 'new' | 'link'>('')
const undoBanner = ref<{ text: string; messageId: string; prevDisposition: string } | null>(null)

const analyzeKbId = ref('')
const deepDraft = ref<QualityDraft | null>(null)
const analyzeError = ref('')

const linkIssueId = ref('')
const linkIssueOpts = ref<Array<{ label: string; value: string }>>([])
const loadingLinkIssues = ref(false)

const topicDialogOpen = ref(false)
const topicSingleMode = ref(false)
const bulkTopicInput = ref('')

// Agent Triage Modal
const triageOpen = ref(false)
const triageLoading = ref(false)
const triageApplying = ref(false)
const triagePlan = ref<AgentTriagePreview | null>(null)
const triageSel = reactive({
  enableDismiss: true,
  enableWatch: true,
  enableLink: true,
  enableCreate: false, // conservative default: operator explicitly opts into batch-creating issues!
  claimCreated: true,
  enqueueUnreviewed: true,
  dismissIds: new Set<string>(),
  watchIds: new Set<string>(),
  linkIds: new Set<string>(),
  createIds: new Set<string>(),
})

const newIssue = reactive<{ title: string; kbId: string; kind: IssueKind; contactId: string; note: string }>({
  title: '',
  kbId: '',
  kind: 'missing',
  contactId: '',
  note: '',
})
const newIssueContacts = ref<Array<{ label: string; value: string }>>([])

const activeFilterTabs = [
  { v: 'attention', label: '待关注' },
  { v: 'process', label: 'AI 建议处理' },
  { v: 'repeated', label: '反复未答' },
  { v: 'abnormal', label: '中断/失败' },
  { v: 'unavailable', label: '资料不可读' },
  { v: 'dm', label: '仅私聊' },
  { v: 'all', label: '全部活跃' },
]
const handledFilterTabs = [
  { v: 'watching', label: '观察中' },
  { v: 'linked', label: '已关联问题' },
  { v: 'dismissed', label: '无需处理' },
  { v: 'done', label: '已处理' },
  { v: 'archived', label: '已归档' },
  { v: 'trash', label: '回收站' },
]

const outcomeLabels: Record<string, string> = {
  answered: '有答复',
  suspected_gap: '疑似未答',
  failed: '处理失败',
  retrieval_warning: '检索警告',
}
const dispositionLabels: Record<string, string> = {
  seen: '已阅',
  watch: '观察中',
  dismiss: '无需处理',
  archived: '已归档',
  trash: '回收站',
}
const categoryLabels: Record<string, string> = {
  missing: '疑似资料缺口',
  citation: '疑似引用问题',
  outdated: '资料需核查',
  technical: '技术或检索问题',
  adequate: '现有答复可用',
  watch: '建议观察',
  uncertain: '证据不足',
}
const confidenceLabels: Record<string, string> = { high: '高', medium: '中', low: '低' }
const rootCauseLabels: Record<string, string> = {
  material: '资料缺失/冲突',
  retrieval: '检索/解析',
  answer: '回答理解偏差',
  service: '服务/中断异常',
  permission: '权限范围',
}
const kindOpts = [
  { value: 'missing', label: '知识缺口' },
  { value: 'bug', label: 'Bug / 故障反馈' },
  { value: 'suggestion', label: '优化建议' },
]
const groupCols = [
  { colKey: 'question', title: '代表问法' },
  { colKey: 'count', title: '频次', width: 76 },
  { colKey: 'users', title: '人数', width: 76 },
  { colKey: 'gaps', title: '疑似未答', width: 92 },
  { colKey: 'actions', title: '操作', width: 150, align: 'right' as const },
]

const rows = computed(() => page.value?.rows || [])
const totalPages = computed(() => Math.max(1, Math.ceil((page.value?.total ?? 0) / pageSize)))
const active = computed(() => rows.value.find((r) => r.id === activeId.value) || rows.value[0] || null)
const activeIndex = computed(() => (active.value ? rows.value.findIndex((r) => r.id === active.value!.id) : -1))
const allChecked = computed(() => rows.value.length > 0 && rows.value.every((r) => checkedIds.has(r.id)))
const kbSelectOpts = computed(() =>
  props.kbs.filter((k) => !k.name.startsWith('__')).map((k) => ({ label: k.name, value: k.id })),
)
const topicOptions = computed(() => (page.value?.stats.topics || []).map((t) => ({ label: `${t.label} (${t.count})`, value: t.label })))

const effectiveFinding = computed(() => {
  if (deepDraft.value?.finding) return deepDraft.value.finding
  const rv = active.value?.review
  if (!rv || (!rv.reason && !rv.title && !rv.suggestion_text)) return null
  return {
    category: rv.category || rv.suggestion || '',
    title: rv.title || '',
    reason: rv.reason || '',
    suggestion: rv.suggestion_text || '',
    root_cause: rv.root_cause || '',
    suggested_reply: rv.suggested_reply || '',
    evidence: rv.evidence || [],
  }
})

const emptyStateText = computed(() => {
  const map: Record<string, string> = {
    attention: '太棒了！当前筛选范围内没有待关注样本',
    dismissed: '暂无标记为「无需处理」的样本',
    archived: '归档队列为空',
    trash: '回收站为空',
    watching: '暂无观察中样本',
    linked: '暂无已关联问题的样本',
  }
  return map[qFilter.value] || '当前筛选条件下没有问答样本'
})

const hasTriageSelection = computed(() => {
  const p = triagePlan.value
  if (!p) return false
  return (
    (triageSel.enableDismiss && triageSel.dismissIds.size > 0) ||
    (triageSel.enableWatch && triageSel.watchIds.size > 0) ||
    (triageSel.enableLink && triageSel.linkIds.size > 0) ||
    (triageSel.enableCreate && triageSel.createIds.size > 0) ||
    (triageSel.enqueueUnreviewed && (p.unreviewed_ids.length > 0 || p.failed_ids.length > 0))
  )
})

function tabCount(v: string): number {
  return page.value?.stats.counts?.[v] ?? 0
}
function sourceLabel(t?: string) {
  if (t === 'dm') return '私聊'
  if (t === 'subarea') return '子区'
  return '主群'
}
function isRowHandled(r: QualityRow) {
  return Boolean(r.review?.disposition || r.review?.issue_id)
}
function isTechnicalOrParseIssue(r: QualityRow) {
  return Boolean(r.interrupted || r.outcome === 'failed' || r.outcome === 'retrieval_warning' || r.unavailable_sources > 0)
}
function dispTagTheme(d: string): 'success' | 'warning' | 'danger' | 'primary' | 'default' {
  if (d === 'dismiss' || d === 'seen') return 'success'
  if (d === 'watch') return 'primary'
  if (d === 'trash') return 'danger'
  return 'default'
}
function aiStatusLabel(r: QualityRow) {
  if (!r.review || !r.review.state) return '未分析'
  if (r.review.state === 'queued') return '排队复核'
  if (r.review.state === 'working') return '分析中'
  if (r.review.state === 'failed') return 'AI 复核失败'
  const map: Record<string, string> = { process: '建议处理', watch: '建议观察', dismiss: '建议无需处理', uncertain: '证据不足' }
  return map[r.review.suggestion] || '已复核'
}
function aiTagTheme(r: QualityRow): 'danger' | 'warning' | 'success' | 'primary' | 'default' {
  if (r.review?.state === 'failed') return 'danger'
  if (r.review?.suggestion === 'process') return 'warning'
  if (r.review?.suggestion === 'dismiss') return 'success'
  if (r.review?.suggestion === 'watch') return 'primary'
  return 'default'
}
function rowBadge(r: QualityRow) {
  if (r.review?.disposition === 'trash') return '回收站'
  if (r.review?.disposition === 'archived') return '已归档'
  if (r.review?.disposition === 'dismiss') return '无需处理'
  if (r.review?.disposition === 'seen') return '已阅'
  if (r.review?.disposition === 'watch') return '观察中'
  if (r.review?.issue_id) return '已关联工单'
  if (r.interrupted) return '对话中断'
  if (r.review?.state === 'failed') return 'AI 复核失败'
  if (r.review?.suggestion === 'process') return '建议处理'
  if (r.outcome === 'suspected_gap') return '疑似缺口'
  if (r.outcome === 'retrieval_warning') return '检索异常'
  return outcomeLabels[r.outcome] || '待核查'
}
function rowTone(r: QualityRow): 'danger' | 'warning' | 'success' | 'primary' | 'default' {
  if (r.review?.disposition === 'trash') return 'danger'
  if (r.review?.disposition === 'dismiss' || r.review?.disposition === 'seen') return 'success'
  if (r.review?.disposition === 'watch' || r.review?.issue_id) return 'primary'
  if (r.review?.disposition === 'archived') return 'default'
  if (r.interrupted || r.outcome === 'failed' || r.review?.state === 'failed') return 'danger'
  if (r.review?.suggestion === 'process' || r.outcome === 'suspected_gap' || r.outcome === 'retrieval_warning') return 'warning'
  if (r.review?.suggestion === 'dismiss') return 'success'
  return 'default'
}
function formatTime(v: string) {
  return v ? new Date(v).toLocaleString('zh-CN', { hour12: false }) : ''
}
function shortMsgId(id: string) {
  if (!id) return ''
  const parts = id.split(':')
  const tail = parts[parts.length - 1] || id
  return `消息 #${tail.length > 10 ? tail.slice(-8) : tail}`
}
function copyText(text: string, label: string) {
  if (!text) return
  navigator.clipboard?.writeText(text).then(() => MessagePlugin.success(`已复制${label}`)).catch(() => {})
}
function copyMsgId(id: string) {
  copyText(id, '完整消息编号')
}
function toggleSet(set: Set<string>, id: string, checked: boolean) {
  if (checked) set.add(id)
  else set.delete(id)
}

function selectRow(row: QualityRow) {
  activeId.value = row.id
  linkIssueId.value = ''
  linkIssueOpts.value = []
  mobileDetailOpen.value = true
  dockMode.value = ''
  deepDraft.value = null
  analyzeError.value = ''
  const defaultKb = row.review?.library_id || opsScope.lockedKbId || opsScope.kbId || kbSelectOpts.value[0]?.value || ''
  analyzeKbId.value = defaultKb
  newIssue.title = row.review?.title || row.question.slice(0, 80)
  newIssue.kbId = defaultKb
  newIssue.kind = defaultIssueKindForQA(row)
  newIssue.contactId = ''
  newIssue.note = row.review?.reason || ''
  void loadNewIssueContacts(defaultKb)
}

function step(delta: number) {
  const next = rows.value[activeIndex.value + delta]
  if (next) selectRow(next)
}
function toggleOne(id: string, checked: boolean) {
  toggleSet(checkedIds, id, checked)
}
function toggleAll(checked: boolean) {
  checkedIds.clear()
  if (checked) rows.value.forEach((r) => checkedIds.add(r.id))
}
function pickFilter(v: string) {
  qFilter.value = v
  qGroup.value = ''
  pageNum.value = 1
  void load()
}
function clearGroupFilter() {
  qGroup.value = ''
  pageNum.value = 1
  void load()
}
function resetAndLoad() {
  pageNum.value = 1
  void load()
}

async function loadNewIssueContacts(kbId: string) {
  const current = requests.begin('contacts')
  const sample = activeId.value
  newIssueContacts.value = []
  newIssue.contactId = ''
  if (!kbId) return
  try {
    const res = await listContacts(kbId)
    if (!current() || activeId.value !== sample || newIssue.kbId !== kbId) return
    newIssueContacts.value = (res.data || []).map((c) => ({
      value: c.id,
      label: [c.name, c.topic, c.is_default ? '默认' : ''].filter(Boolean).join(' · '),
    }))
  } catch {
    if (current()) newIssueContacts.value = []
  }
}

async function refreshAIStatus() {
  const current = requests.begin('status')
  try {
    const res = await qualityStatus()
    if (current()) aiStatus.value = res.data
  } catch {
    // ignore transient status error
  }
}

async function load(preferredNextId = '') {
  if (!activeWorkspace()) return
  const current = requests.begin('list')
  const selection = activeId.value
  loading.value = true
  try {
    const q = resolveScopeQuery(opsScope)
    const isDmOnly = qFilter.value === 'dm'
    const res = await listQuality(q.scope_id, {
      library_id: q.knowledge_base_id || undefined,
      keyword: q.keyword || undefined,
      filter: isDmOnly ? 'all' : qFilter.value,
      topic: qTopic.value || undefined,
      group: qGroup.value || undefined,
      source_type: isDmOnly ? 'dm' : q.source_type || undefined,
      channel_id: q.channel_id || undefined,
      include_dm: true,
      from: q.from,
      to: q.to,
      page: pageNum.value,
      page_size: pageSize,
    })
    if (!current() || !activeWorkspace()) return
    const firstLoad = !page.value
    page.value = res.data
    checkedIds.clear()
    if (preferredNextId && selection === activeId.value && res.data.rows.some((r) => r.id === preferredNextId)) {
      selectRow(res.data.rows.find((r) => r.id === preferredNextId)!)
    } else if (firstLoad && res.data.rows.length) {
      selectRow(res.data.rows.find((r) => r.id === activeId.value) || res.data.rows[0]!)
    } else if (res.data.rows.length && !res.data.rows.some((r) => r.id === activeId.value)) {
      selectRow(res.data.rows[0]!)
    } else if (!res.data.rows.length) {
      activeId.value = ''
    }
    void refreshAIStatus()
  } catch {
    if (!current()) return
    MessagePlugin.error('加载问答质量样本失败，请检查权限与服务状态')
  } finally {
    if (current()) loading.value = false
  }
}

let scanRefreshTimer: ReturnType<typeof setTimeout> | undefined

async function triggerScanNow() {
  if (runningNow.value) return
  const current = requests.begin('status')
  runningNow.value = true
  try {
    const res = await runQualityNow(true)
    if (!requests.active()) return
    if (current()) aiStatus.value = res.data.status
    MessagePlugin.success(
      res.data.started
        ? `已启动 AI 立即扫描（含群与私聊${res.data.retried ? `，已重排 ${res.data.retried} 条失败样本` : ''}）`
        : '后台 AI 扫描正在运行中，请稍候刷新结果',
    )
    clearTimeout(scanRefreshTimer)
    scanRefreshTimer = setTimeout(() => void load(), 3000)
  } catch {
    MessagePlugin.error(t('octoWorkspace.quality.scanFailed'))
  } finally {
    runningNow.value = false
  }
}

async function runDeepAnalyze() {
  if (!activeWorkspace() || !active.value || !analyzeKbId.value || analyzing.value) return
  const current = requests.begin('analysis')
  const sample = active.value.id
  const kbId = analyzeKbId.value
  analyzing.value = true
  analyzeError.value = ''
  try {
    const res = await analyzeQuality({
      scope_id: active.value.source_type === 'dm' ? '' : active.value.scope_id || '',
      library_id: analyzeKbId.value,
      message_ids: [active.value.id],
      use_review: false,
    })
    if (!current() || !activeWorkspace() || active.value?.id !== sample || analyzeKbId.value !== kbId) return
    deepDraft.value = res.data
    if (res.data.finding.title) newIssue.title = res.data.finding.title
    if (res.data.finding.reason) newIssue.note = res.data.finding.reason
    MessagePlugin.success('AI 深度取证完成（已同步规范主题并保留人工处置）')
    // Refresh row data without selecting the same row again. selectRow resets
    // evidence, the chosen analysis library and the issue form.
    await load()
  } catch {
    if (!current() || !activeWorkspace() || active.value?.id !== sample || analyzeKbId.value !== kbId) return
    analyzeError.value = '深度取证未能生成可核对证据，请核对目标知识库、复核模型与权限后重试。'
  } finally {
    if (current()) analyzing.value = false
  }
}

watch([activeId, analyzeKbId], () => {
  requests.begin('analysis')
  analyzing.value = false
  deepDraft.value = null
  analyzeError.value = ''
}, { flush: 'sync' })

async function retrySingle(messageId: string) {
  if (!activeWorkspace() || retrying.value) return
  retrying.value = true
  try {
    await retryFailedQuality({ message_id: messageId })
    if (!activeWorkspace()) return
    await runQualityNow(false)
    if (!activeWorkspace()) return
    MessagePlugin.success('已重新入队并启动 AI 复核')
    await load(activeId.value === messageId ? messageId : '')
  } finally {
    retrying.value = false
  }
}

function nextRowIdAfter(currentId: string) {
  const idx = rows.value.findIndex((r) => r.id === currentId)
  if (idx < 0) return ''
  return rows.value[idx + 1]?.id || rows.value[idx - 1]?.id || ''
}

async function applyDisposition(value: string) {
  if (!active.value || submitting.value) return
  const cur = active.value
  const prevDisp = cur.review?.disposition || ''
  const nextId = nextRowIdAfter(cur.id)
  submitting.value = true
  try {
    const res = await batchQuality({
      scope_id: '',
      message_ids: [cur.id],
      action: 'disposition',
      value,
    })
    if (res.data.some((x) => x.state === 'updated')) {
      const lbl = dispositionLabels[value] || '未处置'
      undoBanner.value = {
        text: `已将「${cur.question.slice(0, 26)}」归入「${lbl}」，已从其它待审分类自动移出`,
        messageId: cur.id,
        prevDisposition: prevDisp,
      }
      emit('counts-stale')
      await load(activeId.value === cur.id ? nextId : '')
    } else {
      MessagePlugin.warning('未能保存处置，请刷新核对记录权限')
    }
  } catch {
    MessagePlugin.error('保存人工处置失败')
  } finally {
    submitting.value = false
  }
}

async function applyLifecycle(action: 'archive' | 'trash' | 'restore' | 'delete') {
  if (!active.value || submitting.value) return
  const cur = active.value
  const prevDisp = cur.review?.disposition || ''
  const nextId = nextRowIdAfter(cur.id)
  submitting.value = true
  try {
    const res = await batchQuality({
      scope_id: '',
      message_ids: [cur.id],
      action,
      value: '',
    })
    if (res.data.some((x) => x.state === 'updated')) {
      const labels: Record<string, string> = {
        archive: '已归档',
        trash: '已移入回收站',
        restore: '已恢复至待审池',
        delete: '已彻底从运营池移除',
      }
      if (action !== 'delete') {
        undoBanner.value = {
          text: `「${cur.question.slice(0, 26)}」${labels[action]}`,
          messageId: cur.id,
          prevDisposition: prevDisp,
        }
      } else {
        MessagePlugin.success(labels[action])
      }
      emit('counts-stale')
      await load(activeId.value === cur.id ? nextId : '')
    } else {
      MessagePlugin.warning(action === 'delete' ? '仅回收站中的记录支持彻底移除' : '操作未生效，请刷新后重试')
    }
  } catch {
    MessagePlugin.error('操作失败，请检查权限')
  } finally {
    submitting.value = false
  }
}

async function runUndo() {
  if (!undoBanner.value || submitting.value) return
  const u = undoBanner.value
  submitting.value = true
  try {
    await batchQuality({
      scope_id: '',
      message_ids: [u.messageId],
      action: 'disposition',
      value: u.prevDisposition,
    })
    undoBanner.value = null
    MessagePlugin.success('已撤销刚才的处理操作')
    emit('counts-stale')
    await load(u.messageId)
  } catch {
    MessagePlugin.error('撤销失败')
  } finally {
    submitting.value = false
  }
}

async function unlinkActiveIssue() {
  if (!active.value || submitting.value) return
  submitting.value = true
  try {
    const res = await batchQuality({ scope_id: '', message_ids: [active.value.id], action: 'unlink', value: '' })
    if (res.data.some((x) => x.state === 'updated')) {
      MessagePlugin.success('已取消工单关联，样本回到待审池')
      emit('counts-stale')
      await load(active.value.id)
    }
  } finally {
    submitting.value = false
  }
}

async function openLinkDock() {
  dockMode.value = dockMode.value === 'link' ? '' : 'link'
  const current = requests.begin('linkIssues')
  const sample = activeId.value
  linkIssueId.value = ''
  linkIssueOpts.value = []
  if (dockMode.value !== 'link') {
    loadingLinkIssues.value = false
    return
  }
  loadingLinkIssues.value = true
  try {
    const res = await listIssues({ visibility: 'open', page: 1, page_size: 100 })
    if (!current() || dockMode.value !== 'link' || sample !== activeId.value) return
    linkIssueOpts.value = (res.data.items || []).map((iss) => ({
      value: iss.id,
      label: `[${iss.status}] ${iss.title}`,
    }))
  } catch {
    if (current()) linkIssueOpts.value = []
  } finally {
    if (current()) loadingLinkIssues.value = false
  }
}

async function submitLinkIssue() {
  if (!active.value || !linkIssueId.value || submitting.value) return
  const sample = active.value.id
  const nextId = nextRowIdAfter(sample)
  submitting.value = true
  try {
    const res = await batchQuality({
      scope_id: '',
      message_ids: [active.value.id],
      action: 'link',
      value: linkIssueId.value,
    })
    if (res.data.some((x) => x.state === 'updated')) {
      MessagePlugin.success('已归并至所选问题工单，自动移入「已关联问题」')
      dockMode.value = ''
      emit('counts-stale')
      await load(activeId.value === sample ? nextId : '')
    } else {
      MessagePlugin.warning('归并失败：请确认问答样本与目标工单所属知识库一致')
    }
  } catch {
    MessagePlugin.error('归并至已有问题失败')
  } finally {
    submitting.value = false
  }
}

async function bulkAction(action: string, value: string) {
  const ids = Array.from(checkedIds)
  if (!activeWorkspace() || !ids.length || submitting.value) return
  submitting.value = true
  try {
    const res = await batchQuality({
      scope_id: '',
      library_id: action === 'review' ? opsScope.lockedKbId || opsScope.kbId || undefined : undefined,
      message_ids: ids,
      action,
      value,
    })
    if (!activeWorkspace()) return
    const ok = res.data.filter((x) => x.state === 'updated').length
    const skipped = res.data.length - ok
    if (action === 'review' && ok > 0) {
      try {
        await runQualityNow(false)
      } catch {
        if (activeWorkspace()) MessagePlugin.warning(t('octoWorkspace.quality.scanFailed'))
      }
      if (!activeWorkspace()) return
    }
    batchNotice.value = `批处理逐项结果：成功 ${ok} 条${skipped ? `，另有 ${skipped} 条因权限、前置状态或进行中跳过` : ''}。`
    checkedIds.clear()
    emit('counts-stale')
    await load()
  } catch {
    if (activeWorkspace()) MessagePlugin.error(t('octoWorkspace.quality.batchFailed'))
  } finally {
    submitting.value = false
  }
}

function openTopicDialog() {
  topicSingleMode.value = false
  bulkTopicInput.value = ''
  topicDialogOpen.value = true
}
function openSingleTopicDialog() {
  if (!active.value) return
  topicSingleMode.value = true
  bulkTopicInput.value = active.value.review?.topic || ''
  topicDialogOpen.value = true
}
async function confirmTopicDialog() {
  const val = bulkTopicInput.value.trim()
  topicDialogOpen.value = false
  if (topicSingleMode.value && active.value) {
    submitting.value = true
    try {
      await batchQuality({ scope_id: '', message_ids: [active.value.id], action: 'topic', value: val })
      MessagePlugin.success(val ? `已设置业务主题：${val}` : '已清除本条主题')
      await load(active.value.id)
    } finally {
      submitting.value = false
    }
  } else {
    await bulkAction('topic', val)
  }
}

watch(opsScope, () => {
  requests.begin('triage')
  triageOpen.value = false
  triagePlan.value = null
  triageLoading.value = false
})

async function openAgentTriage() {
  const current = requests.begin('triage')
  triageOpen.value = true
  triageLoading.value = true
  triagePlan.value = null
  try {
    const res = await previewAgentTriage(resolveScopeQuery(opsScope))
    if (!current() || !triageOpen.value) return
    triagePlan.value = res.data
    triageSel.dismissIds = new Set(res.data.auto_dismiss.map((x) => x.message_id))
    triageSel.watchIds = new Set(res.data.auto_watch.map((x) => x.message_id))
    triageSel.linkIds = new Set(res.data.auto_link.map((x) => x.message_id))
    triageSel.createIds = new Set(res.data.create_issue.map((x) => x.message_id))
    triageSel.enableDismiss = res.data.auto_dismiss.length > 0
    triageSel.enableWatch = res.data.auto_watch.length > 0
    triageSel.enableLink = res.data.auto_link.length > 0
    triageSel.enableCreate = false
    triageSel.enqueueUnreviewed = res.data.unreviewed_ids.length > 0 || res.data.failed_ids.length > 0
  } catch {
    if (current() && triageOpen.value) MessagePlugin.error(t('octoWorkspace.quality.triageFailed'))
  } finally {
    if (current()) triageLoading.value = false
  }
}

async function executeAgentTriage() {
  const p = triagePlan.value
  if (!p || triageApplying.value) return
  triageApplying.value = true
  try {
    const dismiss_ids = triageSel.enableDismiss ? Array.from(triageSel.dismissIds) : []
    const watch_ids = triageSel.enableWatch ? Array.from(triageSel.watchIds) : []
    const links = triageSel.enableLink
      ? p.auto_link
          .filter((it) => triageSel.linkIds.has(it.message_id) && it.target_issue_id)
          .map((it) => ({ message_id: it.message_id, issue_id: it.target_issue_id! }))
      : []
    const create_issues = triageSel.enableCreate
      ? p.create_issue
          .filter((it) => triageSel.createIds.has(it.message_id) && it.knowledge_base_id)
          .map((it) => ({
            message_id: it.message_id,
            scope_id: it.scope_id,
            channel_id: it.channel_id,
            is_direct: it.source_type === 'dm',
            title: it.suggested_title || it.question,
            knowledge_base_id: it.knowledge_base_id,
            kind: (it.suggested_kind || 'missing') as IssueKind,
            note: it.reason || '由 AI Agent 智能分流批量登记',
            topic: it.topic || '',
          }))
      : []
    const enqueue_review_ids = triageSel.enqueueUnreviewed
      ? [...p.failed_ids, ...p.unreviewed_ids].slice(0, 100)
      : []

    const res = await applyAgentTriage({
      dismiss_ids,
      watch_ids,
      links,
      create_issues,
      claim_created: triageSel.claimCreated,
      enqueue_review_ids,
      run_ai_now: enqueue_review_ids.length > 0,
    })
    const r = res.data
    const parts: string[] = []
    if (r.dismissed) parts.push(`无需处理 ${r.dismissed} 条`)
    if (r.watched) parts.push(`观察中 ${r.watched} 条`)
    if (r.linked) parts.push(`归并工单 ${r.linked} 条`)
    if (r.created_issues) parts.push(`新建工单 ${r.created_issues} 件`)
    if (r.enqueued_review) parts.push(`入队 AI 复核 ${r.enqueued_review} 条`)
    if (r.ai_run_started) parts.push('已立即启动 AI 扫描')
    batchNotice.value = `AI Agent 智能处理完成：${parts.join(' · ') || '无可变更项'}${r.skipped ? `（跳过 ${r.skipped} 条）` : ''}。`
    triageOpen.value = false
    emit('counts-stale')
    await load()
  } catch {
    MessagePlugin.error('执行 AI Agent 智能分流失败')
  } finally {
    triageApplying.value = false
  }
}

async function submitNewIssue() {
  if (!active.value || !newIssue.title.trim() || !newIssue.kbId) {
    MessagePlugin.warning('请填写问题标题并选择所属产品知识库')
    return
  }
  submitting.value = true
  try {
    const sample = active.value.id
    const res = await convertQualityToIssue(sample, {
      scope_id: active.value.scope_id,
      channel_id: active.value.channel_id,
      is_direct: active.value.source_type === 'dm',
      title: newIssue.title.trim(),
      knowledge_base_id: newIssue.kbId,
      kind: newIssue.kind,
      note: newIssue.note.trim(),
      contact_id: newIssue.contactId || undefined,
    })
    if (!requests.active() || active.value?.id !== sample) return
    MessagePlugin.success('已登记为新问题，正在进入工单工作台')
    emit('counts-stale')
    router.push({ name: 'knowledgeIssueDetail', params: { issueId: res.data.id } })
  } catch {
    MessagePlugin.error('登记问题失败')
  } finally {
    submitting.value = false
  }
}

function drillGroup(g: QualityGroup) {
  sub.value = 'review'
  qFilter.value = 'all'
  qGroup.value = g.id
  pageNum.value = 1
  void load()
}

async function splitGroup(g: QualityGroup) {
  if (!g.example_id || submitting.value) return
  submitting.value = true
  try {
    const res = await batchQuality({ scope_id: '', message_ids: [g.example_id], action: 'split', value: '' })
    if (res.data.some((x) => x.state === 'updated')) {
      MessagePlugin.success('已拆分为独立问题组')
      await load()
    } else {
      MessagePlugin.warning('当前样本不可拆分（私聊样本保持独立分组）')
    }
  } finally {
    submitting.value = false
  }
}

async function mergeSimilarPair(pair: { a: QualityGroup; b: QualityGroup }) {
  if (!pair.a.example_id || !pair.b.example_id || submitting.value) return
  submitting.value = true
  try {
    const res = await batchQuality({
      scope_id: '',
      message_ids: [pair.b.example_id],
      action: 'merge',
      value: pair.a.example_id,
    })
    if (res.data.some((x) => x.state === 'updated')) {
      MessagePlugin.success('已合并至同一问题组')
      await load()
    } else {
      MessagePlugin.warning('未能合并（跨隔离范围或不同知识库组合禁止自动合并）')
    }
  } finally {
    submitting.value = false
  }
}

function onKeydown(e: KeyboardEvent) {
  const tag = (document.activeElement?.tagName || '').toUpperCase()
  if (['INPUT', 'TEXTAREA', 'SELECT'].includes(tag) || sub.value !== 'review' || triageOpen.value || topicDialogOpen.value) return
  if (e.key === 'j' || e.key === 'J') step(1)
  else if (e.key === 'k' || e.key === 'K') step(-1)
  else if (e.key === '1' && active.value && !active.value.review?.disposition && !active.value.review?.issue_id) void applyDisposition('dismiss')
  else if (e.key === '2' && active.value) void openLinkDock()
  else if (e.key === '3' && active.value) dockMode.value = 'new'
  else if (e.key === '4' && active.value && !active.value.review?.disposition && !active.value.review?.issue_id) void applyDisposition('watch')
  else if (e.key === 'Escape') {
    dockMode.value = ''
    mobileDetailOpen.value = false
  }
}

watch(
  () => route.query,
  (q) => {
    let changed = false
    if (typeof q.filter === 'string' && q.filter && q.filter !== qFilter.value) {
      qFilter.value = q.filter
      changed = true
    }
    if (typeof q.topic === 'string' && q.topic !== qTopic.value) {
      qTopic.value = q.topic
      changed = true
    }
    if (typeof q.sample === 'string' && q.sample && q.sample !== activeId.value) {
      const selected = rows.value.find(row => row.id === q.sample)
      if (selected) selectRow(selected)
      else {
        activeId.value = q.sample
        changed = true
      }
    }
    if (q.tab === 'insight') sub.value = 'insight'
    if (q.triage === '1') void openAgentTriage()
    if (changed) {
      pageNum.value = 1
      void load(typeof q.sample === 'string' ? q.sample : '')
    }
  },
)

defineExpose({ reload: resetAndLoad })
onMounted(() => {
  void load()
  if (route.query.triage === '1') void openAgentTriage()
  window.addEventListener('keydown', onKeydown)
})
onBeforeUnmount(() => {
  clearTimeout(scanRefreshTimer)
  window.removeEventListener('keydown', onKeydown)
})
</script>

<style scoped lang="less">
.q-shell { display: flex; flex-direction: column; height: 100%; min-height: 0; }
.q-subbar {
  display: flex; align-items: center; justify-content: space-between; gap: 10px; flex-wrap: wrap;
  padding: 7px 20px; background: var(--td-bg-color-secondarycontainer); border-bottom: 1px solid var(--td-component-border);
}
.seg { display: inline-flex; padding: 2px; border-radius: var(--app-radius-sm); background: var(--td-bg-color-container); border: 1px solid var(--td-component-border); }
.seg button { height: 26px; padding: 0 11px; border: 0; border-radius: var(--app-radius-xs); background: transparent; color: var(--td-text-color-secondary); font-size: var(--app-text-md); cursor: pointer; }
.seg button[aria-pressed='true'] { background: var(--td-brand-color-light); color: var(--td-brand-color); font-weight: 600; }
.subbar-r, .row-gap { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }

.ai-status-pill {
  display: inline-flex; align-items: center; gap: 6px; height: 26px; padding: 0 10px;
  border-radius: var(--app-radius-pill); border: 1px solid var(--td-component-border);
  background: var(--td-bg-color-container); color: var(--td-text-color-secondary);
  font-size: var(--app-text-sm); cursor: pointer;
}
.ai-status-pill:hover { border-color: var(--td-brand-color); color: var(--td-brand-color); }
.ai-dot { width: 7px; height: 7px; border-radius: 50%; background: var(--td-success-color); }
.ai-status-pill.busy .ai-dot { background: var(--td-brand-color); }

.q-main { flex: 1; min-height: 0; display: flex; flex-direction: column; }
.split-shell { flex: 1; min-height: 540px; display: grid; grid-template-columns: minmax(360px, 41%) minmax(0, 59%); overflow: hidden; }
.split-list { display: flex; flex-direction: column; border-right: 1px solid var(--td-component-border); background: var(--td-bg-color-container); min-height: 0; }
.undo-bar {
  display: flex; align-items: center; justify-content: space-between; gap: 8px;
  padding: 6px 14px; background: var(--td-success-color-1); border-bottom: 1px solid var(--td-success-color-3);
  font-size: var(--app-text-sm); color: var(--td-text-color-primary);
}
.list-hd { padding: 9px 14px; border-bottom: 1px solid var(--td-component-border); display: grid; gap: 6px; }
.pill-group { display: flex; align-items: flex-start; gap: 6px; }
.pill-group.secondary { padding-top: 5px; border-top: 1px dashed var(--td-component-border); }
.grp-lbl { flex: 0 0 auto; font-size: var(--app-text-xs); color: var(--td-text-color-placeholder); padding-top: 4px; width: 38px; }
.pills { display: flex; gap: 4px; flex-wrap: wrap; }
.pill-btn {
  display: inline-flex; align-items: center; gap: 4px;
  height: 24px; padding: 0 8px; border: 1px solid transparent; border-radius: var(--app-radius-pill);
  background: transparent; font-size: var(--app-text-sm); color: var(--td-text-color-secondary); cursor: pointer;
}
.pill-btn:hover { background: var(--td-bg-color-secondarycontainer); }
.pill-btn[aria-pressed='true'] { background: var(--td-brand-color-light); border-color: var(--td-brand-color-3); color: var(--td-brand-color); font-weight: 600; }
.pill-cnt { font-size: var(--app-text-xs); padding: 0 4px; border-radius: var(--app-radius-pill); background: var(--td-bg-color-secondarycontainer); color: var(--td-text-color-secondary); }
.pill-btn[aria-pressed='true'] .pill-cnt { background: var(--td-bg-color-container); color: var(--td-brand-color); }

.list-meta { display: flex; justify-content: space-between; align-items: center; padding-top: 2px; }
.grp-clear { color: var(--td-brand-color); cursor: pointer; }
.list-body { flex: 1; overflow-y: auto; }
.list-pager { padding: 8px 14px; border-top: 1px solid var(--td-component-border); display: flex; justify-content: flex-end; }
.q-card { display: grid; grid-template-columns: 20px minmax(0, 1fr); gap: 8px; padding: 10px 14px; border-bottom: 1px solid var(--td-component-border); cursor: pointer; }
.q-card:hover { background: var(--td-bg-color-container-hover); }
.q-card.active { background: var(--td-brand-color-light); box-shadow: inset 3px 0 0 var(--td-brand-color); }
.q-card.done .q-card-title { color: var(--td-text-color-secondary); font-weight: 500; }
.q-card-top { display: flex; justify-content: space-between; align-items: center; gap: 6px; }
.q-card-title { font-size: var(--app-text-md); font-weight: 600; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.q-card-ans { font-size: var(--app-text-sm); color: var(--td-text-color-secondary); margin-top: 3px; display: -webkit-box; -webkit-line-clamp: 2; -webkit-box-orient: vertical; overflow: hidden; }
.q-card-meta { margin-top: 5px; display: flex; align-items: center; gap: 6px; flex-wrap: wrap; font-size: var(--app-text-sm); color: var(--td-text-color-placeholder); }
.warn-txt { color: var(--td-warning-color); font-weight: 600; }

.split-detail { display: flex; flex-direction: column; min-height: 0; background: var(--td-bg-color-page); }
.sd-hd { display: flex; justify-content: space-between; align-items: center; gap: 12px; padding: 12px 20px; background: var(--td-bg-color-container); border-bottom: 1px solid var(--td-component-border); }
.sd-title-row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.sd-title-row h3 { margin: 0; font-size: var(--app-text-lg); }
.topic-edit-chip {
  height: 22px; padding: 0 8px; border-radius: var(--app-radius-pill);
  border: 1px dashed var(--td-brand-color-3); background: var(--td-brand-color-light);
  color: var(--td-brand-color); font-size: var(--app-text-xs); cursor: pointer;
}
.sd-nav { display: flex; align-items: center; gap: 6px; flex: 0 0 auto; }
.sd-body { flex: 1; overflow-y: auto; padding: 14px 20px; display: grid; gap: 12px; align-content: start; }
.chain-grid { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 8px; }
.chain-box { padding: 9px 11px; border-radius: var(--app-radius-md); border: 1px solid var(--td-component-border); background: var(--td-bg-color-container); display: grid; gap: 4px; min-width: 0; }
.chain-box small { font-size: var(--app-text-sm); color: var(--td-text-color-placeholder); }
.bubble { padding: 12px 14px; border-radius: var(--app-radius-lg); background: var(--td-bg-color-container); border: 1px solid var(--td-component-border); }
.bubble.user { background: var(--td-brand-color-light); border-color: var(--td-brand-color-3); }
.bubble-hd { display: flex; justify-content: space-between; font-size: var(--app-text-sm); color: var(--td-text-color-placeholder); margin-bottom: 6px; }
.trace-det { margin-top: 8px; padding-top: 8px; border-top: 1px dashed var(--td-component-border); font-size: var(--app-text-sm); }
.trace-det summary { cursor: pointer; font-weight: 500; }
.src-list { margin-top: 8px; padding-top: 8px; border-top: 1px dashed var(--td-component-border); display: grid; gap: 6px; }
.src-tags { display: flex; flex-wrap: wrap; gap: 6px; }

.ai-card { padding: 12px 14px; border-radius: var(--app-radius-lg); background: var(--td-bg-color-container); border: 1px solid var(--td-brand-color-3); border-left: 3px solid var(--td-brand-color); display: grid; gap: 8px; }
.ai-card.err { border-left-color: var(--td-error-color); border-color: var(--td-error-color-3); }
.ai-reason { margin: 0; font-size: var(--app-text-md); line-height: 1.6; }
.reply-hint { padding: 8px 10px; border-radius: var(--app-radius-sm); background: var(--td-bg-color-secondarycontainer); border: 1px solid var(--td-component-border); display: grid; gap: 4px; font-size: var(--app-text-sm); }
.quote-list { display: grid; gap: 6px; }
.ev-quote { margin: 0; padding: 8px 10px; border-left: 3px solid var(--td-brand-color); border-radius: 0 var(--app-radius-sm) var(--app-radius-sm) 0; background: var(--td-bg-color-secondarycontainer); font-size: var(--app-text-md); }
.ev-quote small { display: block; color: var(--td-text-color-placeholder); margin-bottom: 2px; }

.sd-dock { padding: 10px 20px; background: var(--td-bg-color-container); border-top: 1px solid var(--td-component-border); display: grid; gap: 10px; }
.dock-panel { padding: 12px; border-radius: var(--app-radius-md); border: 1px solid var(--td-brand-color-3); background: var(--td-bg-color-secondarycontainer); display: grid; gap: 10px; }
.form-grid { display: grid; grid-template-columns: 1fr 1fr; gap: 8px; }
.form-grid .full { grid-column: 1 / -1; }
.dock-actions, .dock-l, .row-between { display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap; }
.float-bar { position: fixed; bottom: 20px; left: 50%; transform: translateX(-50%); display: flex; align-items: center; gap: 8px; flex-wrap: wrap; padding: 9px 16px; border-radius: var(--app-radius-lg); background: var(--td-text-color-primary); color: var(--td-bg-color-container); z-index: 40; box-shadow: 0 12px 32px rgba(0,0,0,0.22); }
.float-cancel { color: var(--td-bg-color-container); }

.topic-sugs { display: grid; gap: 6px; }
.topic-chip {
  height: 24px; padding: 0 8px; border-radius: var(--app-radius-pill);
  border: 1px solid var(--td-component-border); background: var(--td-bg-color-secondarycontainer);
  color: var(--td-text-color-secondary); font-size: var(--app-text-sm); cursor: pointer;
}
.topic-chip:hover { border-color: var(--td-brand-color); color: var(--td-brand-color); }

.triage-body { display: grid; gap: 12px; max-height: 62vh; overflow-y: auto; }
.tr-sec { display: grid; gap: 8px; padding: 10px 12px; border-radius: var(--app-radius-md); border: 1px solid var(--td-component-border); background: var(--td-bg-color-secondarycontainer); }
.tr-hd { display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap; }
.tr-list { display: grid; gap: 6px; max-height: 180px; overflow-y: auto; }
.tr-row { display: grid; grid-template-columns: 20px minmax(0, 1fr); gap: 8px; align-items: start; padding: 7px 9px; border-radius: var(--app-radius-sm); background: var(--td-bg-color-container); border: 1px solid var(--td-component-border); cursor: pointer; font-size: var(--app-text-sm); }

.insight-wrap { padding: 18px 22px; max-width: 1440px; margin: 0 auto; width: 100%; overflow-y: auto; }
.insight-grid { display: grid; grid-template-columns: minmax(0, 1.45fr) minmax(0, 1fr); gap: 14px; align-items: start; }
.panel-card { background: var(--td-bg-color-container); border: 1px solid var(--td-component-border); border-radius: var(--app-radius-lg); overflow: hidden; }
.panel-hd { display: flex; justify-content: space-between; align-items: center; padding: 12px 16px; border-bottom: 1px solid var(--td-component-border); }
.panel-hd h3 { margin: 0; font-size: var(--app-text-base); }
.panel-hd small { font-size: var(--app-text-sm); color: var(--td-text-color-placeholder); }
.panel-bd { padding: 12px 16px; }
.grid10 { display: grid; gap: 10px; }
.sim-card { padding: 11px 12px; border: 1px solid var(--td-component-border); border-radius: var(--app-radius-md); display: grid; gap: 6px; }
.sim-title { font-size: var(--app-text-md); font-weight: 600; }
.min0 { min-width: 0; }
.ellipsis { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.mini { font-size: var(--app-text-sm); color: var(--td-text-color-placeholder); }
.msg-ref { cursor: pointer; text-decoration: underline dotted; }
.msg-ref:hover { color: var(--td-brand-color); }
.only-narrow { display: none; }
@media (max-width: 1280px) {
  .split-shell { grid-template-columns: minmax(0, 1fr); }
  .split-detail { display: none; position: fixed; inset: 54px 0 0 auto; width: min(680px, 100vw); z-index: 50; box-shadow: -8px 0 28px rgba(0, 0, 0, 0.2); border-left: 1px solid var(--td-component-border); }
  .split-detail.mobile-open { display: flex; }
  .only-narrow { display: inline-flex; }
  .insight-grid, .chain-grid { grid-template-columns: minmax(0, 1fr); }
}
</style>
