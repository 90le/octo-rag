<template>
  <div class="rep-root">
    <div class="rep-subbar">
      <div class="seg" role="tablist">
        <button type="button" :aria-pressed="sub === 'overview'" @click="sub = 'overview'">当前范围成稿与分发</button>
        <button type="button" :aria-pressed="sub === 'subs'" @click="sub = 'subs'">报告订阅 ({{ schedules.length }})</button>
        <button type="button" :aria-pressed="sub === 'history'" @click="sub = 'history'">
          {{ t('octoWorkspace.delivery.history') }} ({{ historyTotal }})
          <span v-if="attentionRunsCount > 0" class="mini-dot">{{ attentionRunsCount }}</span>
        </button>
      </div>
      <div class="subbar-r">
        <t-button size="small" variant="outline" @click="openWizard(null)">+ 新建订阅</t-button>
        <t-button theme="primary" size="small" @click="openAdhocModal">选 Bot 加入发送队列</t-button>
      </div>
    </div>

    <div class="rep-wrap">
      <!-- Sub-tab 1: Current Scope Executive Report & Instant Dispatch -->
      <t-loading v-if="sub === 'overview'" :loading="loadingOverview">
        <div class="rep-split">
          <div class="grid14">
            <div class="rep-kpis">
              <div class="rep-kpi">
                <small>本期文字问答</small>
                <b>{{ summaryData?.kpis?.total_questions ?? 0 }}</b>
                <span class="mini">{{ summaryData?.kpis?.unique_users ?? 0 }} 人提问</span>
              </div>
              <div class="rep-kpi">
                <small>待关注 / AI 建议</small>
                <b>{{ summaryData?.kpis?.attention_count ?? summaryData?.pending_qa ?? 0 }}</b>
                <span class="mini">AI 建议处理 {{ summaryData?.kpis?.ai_process_count ?? 0 }}</span>
              </div>
              <div class="rep-kpi">
                <small>本期登记问题</small>
                <b>{{ reportData?.total ?? 0 }}</b>
                <span class="mini">待办 {{ (reportData?.counts?.open ?? 0) + (reportData?.counts?.inprogress ?? 0) }}</span>
              </div>
              <div class="rep-kpi">
                <small>已解决 / 已回告</small>
                <b class="ok-txt">{{ (reportData?.counts?.resolved ?? 0) + (reportData?.counts?.closed ?? 0) }}</b>
                <span class="mini">原渠道已回告 {{ summaryData?.kpis?.replied_issues ?? 0 }}</span>
              </div>
            </div>

            <section class="panel-card">
              <div class="panel-hd">
                <h3>产品知识库问题分布</h3>
                <small>按当前筛选范围聚合</small>
              </div>
              <div class="panel-bd">
                <div v-for="bar in kbDist" :key="bar.name" class="bar-row">
                  <span class="ellipsis" :title="bar.name">{{ bar.name }}</span>
                  <div class="bar-track"><div class="bar-fill" :style="{ width: `${bar.pct}%` }" /></div>
                  <b style="text-align: right">{{ bar.count }}</b>
                </div>
                <t-empty v-if="!kbDist.length" description="当前时间窗暂无登记问题分布" />
              </div>
            </section>

            <section v-if="summaryData?.hot_questions?.length" class="panel-card">
              <div class="panel-hd">
                <h3>本期 Top 高频关注问题</h3>
                <small>自动并入执行报告正文</small>
              </div>
              <div class="panel-bd grid8">
                <div v-for="(hq, idx) in summaryData.hot_questions.slice(0, 5)" :key="hq.id" class="hq-row">
                  <span class="hq-idx">{{ idx + 1 }}</span>
                  <div class="min0">
                    <div class="ellipsis hq-q" :title="hq.question">{{ hq.question }}</div>
                    <div class="mini">{{ hq.knowledge_base_name || '多库' }} · {{ hq.source_type }}</div>
                  </div>
                  <t-tag size="small" variant="light">{{ hq.count }} 次 / {{ hq.users }} 人</t-tag>
                </div>
              </div>
            </section>
          </div>

          <!-- WYSIWYG Report Composer -->
          <section class="panel-card">
            <div class="panel-hd">
              <h3>所见即所得 · 执行报告成稿</h3>
              <div class="seg">
                <button type="button" :aria-pressed="previewMode === 'msg'" @click="previewMode = 'msg'">Octo 消息</button>
                <button type="button" :aria-pressed="previewMode === 'md'" @click="previewMode = 'md'">Markdown 源码</button>
                <button type="button" :aria-pressed="previewMode === 'table'" @click="previewMode = 'table'">明细表</button>
              </div>
            </div>
            <div class="panel-bd grid12">
              <div v-if="previewMode === 'msg'" class="octo-msg-preview">
                <div class="msg-hd">
                  <b>业问 · Octo 知识运营执行报告</b>
                  <small>Octo 原生 Markdown 消息渲染预览 · 支持随消息附带 MD / HTML / CSV 文件</small>
                </div>
                <div class="msg-bd">
                  <OctoMarkdown :text="renderedMarkdown" />
                </div>
              </div>
              <pre v-else-if="previewMode === 'md'" class="md-pre">{{ renderedMarkdown }}</pre>
              <t-table v-else :data="reportData?.items || []" :columns="itemCols" row-key="id" size="small" max-height="360">
                <template #kb="{ row }">{{ kbName(row.knowledge_base_id) }}</template>
                <template #status="{ row }">
                  <t-tag size="small" variant="light">{{ statusLabels[row.status] || row.status }}</t-tag>
                </template>
              </t-table>

              <t-textarea
                v-if="editNote"
                v-model="customNote"
                :autosize="{ minRows: 3, maxRows: 6 }"
                placeholder="补充一段给管理层或业务负责人的运营结论与行动建议（实时同步到成稿预览与发送内容）..."
              />

              <div class="row-between pt6">
                <div class="row-gap">
                  <t-button size="small" variant="outline" @click="editNote = !editNote">
                    {{ editNote ? '收起补充框' : '+ 补充运营结论' }}
                  </t-button>
                  <t-button size="small" variant="outline" @click="exportMd">导出 MD</t-button>
                  <t-button size="small" variant="outline" @click="exportHtml">导出 HTML</t-button>
                  <t-button size="small" variant="outline" @click="exportCsv">导出 CSV</t-button>
                </div>
                <t-button theme="primary" size="small" @click="openAdhocModal">选 Bot 并加入发送队列</t-button>
              </div>
            </div>
          </section>
        </div>
      </t-loading>

      <!-- Sub-tab 2: Report Subscriptions -->
      <div v-else-if="sub === 'subs'" class="grid14">
        <div class="preset-grid">
          <button v-for="p in presets" :key="p.name" type="button" class="preset-card" @click="openPreset(p)">
            <t-tag size="small" theme="primary" variant="light">推荐一键配置</t-tag>
            <b>{{ p.name }}</b>
            <small>{{ p.desc }}</small>
          </button>
        </div>
        <section class="panel-card">
          <div class="panel-hd">
            <div>
              <h3>Octo 报告订阅计划</h3>
              <small>支持任选发送 Bot + 多目标混选（含未绑库汇报群与实时校验好友 UID）</small>
            </div>
            <t-button size="small" theme="primary" @click="openWizard(null)">+ 新建订阅</t-button>
          </div>
          <t-loading :loading="loadingSubs">
            <t-table :data="schedules" :columns="subCols" row-key="id" size="small" empty="暂无订阅计划，可点击上方推荐模板一键配置">
              <template #name="{ row }">
                <div class="sub-name">{{ row.name }}</div>
                <div class="chips mt4">
                  <t-tag size="small" variant="light">{{ tplLabels[row.template] || row.template }}</t-tag>
                  <t-tag size="small" variant="outline">{{ modeLabels[row.mode] || row.mode }}</t-tag>
                  <t-tag v-if="row.topic" size="small" theme="primary" variant="light">专题：{{ row.topic }}</t-tag>
                </div>
              </template>
              <template #enabled="{ row }">
                <t-switch :value="row.enabled" @change="(v: boolean) => toggleSub(row, v)" />
              </template>
              <template #targets="{ row }">
                <div><b>{{ botName(row.sender_channel_id || row.channel_id) }}</b></div>
                <div class="chips mt4">
                  <t-tag v-for="t in row.delivery_targets || []" :key="t.key" size="small" variant="light">
                    {{ t.channel_kind }} · {{ t.label }}
                  </t-tag>
                  <t-tag v-if="!(row.delivery_targets?.length)" size="small" variant="outline">
                    {{ row.mode === 'generate' ? '仅生成到工作台' : row.recipient_type === 'private' ? `私聊 · ${row.recipient_uid}` : scopeLabel(row.scope_id) }}
                  </t-tag>
                </div>
              </template>
              <template #schedule="{ row }">
                <div>{{ describeFrequency(row) }}</div>
                <div class="mini" v-if="row.next_run_at">下次：{{ fmtDateTime(row.next_run_at) }}</div>
              </template>
              <template #actions="{ row }">
                <div class="row-gap">
                  <t-button
                    size="small"
                    variant="outline"
                    :loading="generatingSubId === row.id"
                    @click="generateNow(row)"
                  >
                    生成一期
                  </t-button>
                  <t-button size="small" variant="text" @click="viewScheduleHistory(row.id)">历史</t-button>
                  <t-button size="small" variant="outline" @click="openWizard(row)">编辑</t-button>
                  <t-popconfirm content="确认删除此报告订阅计划？历史记录仍保留。" @confirm="removeSub(row.id)">
                    <t-button size="small" variant="text" theme="danger">删除</t-button>
                  </t-popconfirm>
                </div>
              </template>
            </t-table>
          </t-loading>
        </section>
      </div>

      <!-- Sub-tab 3: Report Delivery History -->
      <section v-else class="panel-card">
        <div class="panel-hd">
          <div>
            <h3>报告生成与逐目标投递历史</h3>
            <small>支持查阅完整 Markdown 正文、单目标失败重试与「送达未确认」人工核对解锁</small>
          </div>
          <div class="row-gap">
            <t-select
              v-model="historyScheduleId"
              size="small"
              style="width: 190px"
              :options="scheduleFilterOpts"
              clearable
              placeholder="按订阅筛选"
              @change="resetHistoryPage"
            />
            <t-select
              v-model="historyStatus"
              size="small"
              style="width: 140px"
              :options="statusOpts"
              clearable
              placeholder="全部状态"
              @change="resetHistoryPage"
            />
            <t-button
              v-if="historySchedule && opsScope.days === 0"
              size="small"
              variant="outline"
              :title="t('octoWorkspace.generateSelectedHint')"
              :loading="generatingSubId === historySchedule.id"
              @click="generateNow(historySchedule, true)"
            >
              {{ t('octoWorkspace.generateSelected') }}
            </t-button>
            <t-button size="small" variant="outline" @click="loadRuns">刷新</t-button>
          </div>
        </div>
        <t-loading :loading="loadingRuns">
          <t-table :data="runs" :columns="runCols" row-key="id" size="small" empty="暂无报告生成与发送历史">
            <template #status="{ row }">
              <t-tag size="small" variant="light" :theme="runTheme(row.status)">{{ runStatusLabel(row.status) }}</t-tag>
            </template>
            <template #deliveries="{ row }">
              <template v-if="row.deliveries?.length">
                <div class="chips">
                  <t-tag size="small" variant="light" theme="success" v-if="countDeliv(row, 'sent')">
                    {{ runStatusLabel('sent') }} {{ countDeliv(row, 'sent') }}
                  </t-tag>
                  <t-tag size="small" variant="light" theme="warning" v-if="countDeliv(row, 'pending')">
                    {{ runStatusLabel('pending') }} {{ countDeliv(row, 'pending') }}
                  </t-tag>
                  <t-tag size="small" variant="light" theme="danger" v-if="countDeliv(row, 'uncertain')">
                    {{ runStatusLabel('uncertain') }} {{ countDeliv(row, 'uncertain') }}
                  </t-tag>
                  <t-tag size="small" variant="light" theme="danger" v-if="countDeliv(row, 'failed')">
                    {{ runStatusLabel('failed') }} {{ countDeliv(row, 'failed') }}
                  </t-tag>
                </div>
              </template>
              <span v-else class="mini">{{ row.target || '仅工作台留存' }}</span>
            </template>
            <template #actions="{ row }">
              <t-button
                size="small"
                :theme="['pending', 'uncertain', 'failed'].includes(row.status) ? 'primary' : 'default'"
                variant="outline"
                @click="openRunDetail(row)"
              >
                {{ t(row.status === 'pending' ? 'octoWorkspace.delivery.approve' :
                  ['uncertain', 'failed'].includes(row.status) ? 'octoWorkspace.delivery.verify' : 'octoWorkspace.delivery.view') }}
              </t-button>
            </template>
          </t-table>
          <div v-if="historyTotal > historyPageSize" class="pager-bar">
            <t-pagination
              :current="historyPage"
              :total="historyTotal"
              :page-size="historyPageSize"
              :show-page-size="false"
              size="small"
              @current-change="changeHistoryPage"
            />
          </div>
        </t-loading>
      </section>
    </div>

    <!-- Ad-hoc Queue Modal -->
    <t-dialog
      v-model:visible="adhocVisible"
      header="选择 Octo Bot 并加入待审核发送队列"
      width="700px"
      :confirm-btn="{ content: '生成报告并加入待审核队列', loading: savingAdhoc, disabled: adhocInvalid > 0 || !adhocTargets.length }"
      @confirm="submitAdhoc"
    >
      <div class="grid12">
        <label class="fld">
          <span>报告标题</span>
          <t-input v-model="adhocTitle" :maxlength="120" placeholder="例如：秒针产品知识运营双周报" />
        </label>
        <OctoMultiTargetPicker
          :bots="bots"
          v-model:sender-channel-id="adhocBot"
          v-model:targets="adhocTargets"
          @invalid-count="adhocInvalid = $event"
        />
      </div>
    </t-dialog>

    <!-- 4-Step Subscription Precheck Wizard -->
    <t-dialog
      v-model:visible="wizVisible"
      :header="wizEditingId ? '编辑 Octo 报告订阅' : '新建 Octo 报告订阅（4 步向导）'"
      width="760px"
      :footer="false"
    >
      <div class="wiz-body">
        <t-steps :current="wizStep - 1" readonly size="small">
          <t-step-item title="模板与内容" />
          <t-step-item title="范围与周期" />
          <t-step-item title="频率与目标" />
          <t-step-item title="服务端预检" />
        </t-steps>

        <!-- Step 1 -->
        <div v-if="wizStep === 1" class="grid12">
          <div class="tpl-grid">
            <button
              v-for="t in tplCards"
              :key="t.value"
              type="button"
              class="tpl-card"
              :class="{ active: wiz.template === t.value }"
              @click="wiz.template = t.value"
            >
              <b>{{ t.label }}</b>
              <small>{{ t.desc }}</small>
            </button>
          </div>
          <div class="two-col">
            <label class="fld">
              <span>订阅名称 *</span>
              <t-input v-model="wiz.name" :maxlength="120" placeholder="例如：每周一秒针知识运营周报" />
            </label>
            <label class="fld">
              <span>聚焦专题关键词{{ wiz.template === 'topic' ? ' *' : '（可选）' }}</span>
              <t-input v-model="wiz.topic" :maxlength="160" placeholder="例如：聚光归因 / 多触点 / 私有化部署" />
            </label>
          </div>
          <label class="fld">
            <span>AI 生成附加指令（可选，最多 2500 字）</span>
            <t-textarea
              v-model="wiz.instruction"
              :maxlength="2500"
              :autosize="{ minRows: 2, maxRows: 5 }"
              placeholder="例如：重点按产品线列出反复未答的高频问题与建议补充的文档章节"
            />
          </label>
        </div>

        <!-- Step 2 -->
        <div v-else-if="wizStep === 2" class="grid12">
          <div class="two-col">
            <label class="fld">
              <span>统计来源范围（主群 / 子区）</span>
              <t-select
                v-model="wiz.scopeId"
                :options="scopeOpts"
                clearable
                filterable
                placeholder="全部已授权范围（仅生成到工作台时需指定具体范围）"
              />
            </label>
            <label class="fld">
              <span>统计窗口</span>
              <t-select v-model="wiz.period" :options="periodOpts" />
            </label>
            <label v-if="wiz.period === 'last_days'" class="fld">
              <span>滚动回看天数（1-93 天）</span>
              <t-input-number v-model="wiz.lookback" :min="1" :max="93" theme="normal" />
            </label>
            <label class="fld">
              <span>输出格式</span>
              <t-select v-model="wiz.format" :options="formatOpts" />
            </label>
          </div>

          <div v-if="wiz.template === 'anomaly'" class="anom-box">
            <b>异常提醒阈值与静默策略</b>
            <div class="three-col">
              <label class="fld">
                <span>异常触发条数阈值</span>
                <t-input-number v-model="wiz.threshold" :min="1" :max="12000" theme="normal" />
              </label>
              <label class="fld">
                <span>最少涉及提问人数</span>
                <t-input-number v-model="wiz.minimumUsers" :min="1" :max="12000" theme="normal" />
              </label>
              <label class="fld">
                <span>冷却间隔（小时）</span>
                <t-input-number v-model="wiz.cooldownHours" :min="0" :max="720" theme="normal" />
              </label>
              <label class="fld">
                <span>静默开始小时（0-23）</span>
                <t-input-number v-model="wiz.quietStart" :min="0" :max="23" theme="normal" />
              </label>
              <label class="fld">
                <span>静默结束小时（0-23）</span>
                <t-input-number v-model="wiz.quietEnd" :min="0" :max="23" theme="normal" />
              </label>
            </div>
          </div>
        </div>

        <!-- Step 3 -->
        <div v-else-if="wizStep === 3" class="grid12">
          <div class="three-col">
            <label class="fld">
              <span>运行方式</span>
              <t-select v-model="wiz.mode" :options="modeOpts" />
            </label>
            <label class="fld">
              <span>触发频率</span>
              <t-select v-model="wiz.frequency" :options="freqOpts" />
            </label>
            <label v-if="wiz.frequency === 'weekly'" class="fld">
              <span>每周几触发</span>
              <t-select v-model="wiz.weekday" :options="weekdayOpts" />
            </label>
            <label v-else-if="wiz.frequency === 'monthly'" class="fld">
              <span>每月几号（1-31）</span>
              <t-input-number v-model="wiz.monthDay" :min="1" :max="31" theme="normal" />
            </label>
            <label v-else-if="wiz.frequency === 'interval'" class="fld">
              <span>间隔天数（1-90）</span>
              <t-input-number v-model="wiz.intervalDays" :min="1" :max="90" theme="normal" />
            </label>
          </div>

          <div v-if="wiz.frequency !== 'manual'" class="two-col">
            <label class="fld">
              <span>触发小时（北京时间 0-23）</span>
              <t-input-number v-model="wiz.hour" :min="0" :max="23" theme="normal" />
            </label>
            <label class="fld">
              <span>触发分钟（0-59）</span>
              <t-input-number v-model="wiz.minute" :min="0" :max="59" theme="normal" />
            </label>
          </div>

          <t-checkbox v-model="wiz.onlyChanges">仅当本期有新增问题或质量变化时生成</t-checkbox>

          <OctoMultiTargetPicker
            v-if="wiz.mode !== 'generate'"
            :bots="bots"
            v-model:sender-channel-id="wiz.senderChannelId"
            v-model:targets="wiz.targets"
            @invalid-count="wizInvalid = $event"
          />
          <template v-else>
            <label class="fld">
              <span>关联采集 Bot</span>
              <t-select v-model="wiz.senderChannelId" :options="botOpts" placeholder="选择 Octo Bot" />
            </label>
            <t-alert theme="info" :close="false">
              当前运行方式为「仅生成到工作台」，不会向任何 Octo 群或私聊外发消息。请确保第 2 步已选择具体统计范围。
            </t-alert>
          </template>
        </div>

        <!-- Step 4: Server Precheck & Confirmation -->
        <div v-else class="grid12">
          <div class="row-between">
            <b>服务端预检与计划确认</b>
            <t-button size="small" variant="outline" :loading="precheckLoading" @click="runPrecheck">重新预检</t-button>
          </div>
          <t-loading :loading="precheckLoading">
            <div class="precheck-card">
              <div class="pc-row">
                <span>订阅名称与模板</span>
                <b>{{ wiz.name || 'Octo 知识运营报告' }} · {{ tplLabels[wiz.template] }}（{{ modeLabels[wiz.mode] }}）</b>
              </div>
              <div class="pc-row">
                <span>下次计划执行时间</span>
                <b>{{ precheckResult?.next ? fmtDateTime(precheckResult.next) : wiz.frequency === 'manual' ? '仅手动触发' : '待计算' }}</b>
              </div>
              <div class="pc-row">
                <span>预计统计数据窗口</span>
                <b>
                  {{ precheckResult?.from && precheckResult?.to ? `${fmtDateTime(precheckResult.from)} ~ ${fmtDateTime(precheckResult.to)}` : '按所选周期动态计算' }}
                </b>
              </div>
              <div class="pc-row">
                <span>渠道与目标预检</span>
                <t-tag
                  size="small"
                  variant="light"
                  :theme="precheckOk ? 'success' : 'danger'"
                >
                  {{ precheckMessage }}
                </t-tag>
              </div>
            </div>
          </t-loading>
          <t-alert v-if="precheckError" theme="warning" :close="false">{{ precheckError }}</t-alert>
        </div>

        <div class="wiz-ft">
          <t-button variant="outline" @click="wizVisible = false">取消</t-button>
          <t-button v-if="wizStep > 1" variant="outline" @click="wizStep--">上一步</t-button>
          <t-button v-if="wizStep < 4" theme="primary" @click="nextWizardStep">下一步</t-button>
          <template v-else>
            <t-button variant="outline" :loading="savingWiz" @click="saveWizard(false)">保存为草稿</t-button>
            <t-button theme="primary" :loading="savingWiz" :disabled="!precheckOk" @click="saveWizard(true)">
              保存并立即启用
            </t-button>
          </template>
        </div>
      </div>
    </t-dialog>

    <!-- Full Report Run Detail + Per-Target Receipt & Uncertain Confirm Modal -->
    <t-dialog
      v-model:visible="runDetailVisible"
      :header="activeRun ? `${activeRun.schedule_name || '运营报告'} · 正文与逐目标回执` : '报告回执'"
      width="780px"
      :footer="false"
    >
      <t-loading :loading="loadingRunDetail">
        <div v-if="activeRun" class="grid12">
          <div class="row-between">
            <div class="row-gap">
              <t-tag size="small" variant="light" :theme="runTheme(activeRun.status)">
                {{ runStatusLabel(activeRun.status) }}
              </t-tag>
              <span class="mini">生成时间：{{ fmtDateTime(activeRun.due_at) }}</span>
              <span v-if="activeRun.from && activeRun.to" class="mini">
                · 窗口 {{ fmtDateTime(activeRun.from) }} ~ {{ fmtDateTime(activeRun.to) }}
              </span>
            </div>
            <div class="row-gap">
              <t-button v-if="activeRun.summary" size="small" variant="outline" @click="downloadRunMd">下载 MD</t-button>
              <t-button v-if="activeRun.summary" size="small" variant="outline" @click="downloadRunHtml">下载 HTML</t-button>
            </div>
          </div>

          <div class="seg">
            <button type="button" :aria-pressed="runModalTab === 'body'" @click="runModalTab = 'body'">
              报告正文
            </button>
            <button type="button" :aria-pressed="runModalTab === 'deliveries'" @click="runModalTab = 'deliveries'">
              逐目标投递回执 ({{ activeRun.deliveries?.length || 0 }})
            </button>
          </div>

          <div v-if="runModalTab === 'body'" class="run-body-box">
            <OctoMarkdown :text="activeRun.summary || ''" empty="本次运行未保留 Markdown 正文摘要" />
          </div>

          <div v-else class="grid8">
            <template v-if="activeRun.deliveries?.length">
              <div v-for="d in activeRun.deliveries" :key="d.id" class="deliv-row" :class="d.status">
                <div class="min0">
                  <div class="row-gap">
                    <b>{{ d.target_label }}</b>
                    <t-tag size="small" variant="light" :theme="runTheme(d.status)">
                      {{ runStatusLabel(d.status) }}
                    </t-tag>
                    <span v-if="d.receipt" class="mini">回执 {{ d.receipt }}</span>
                  </div>
                  <div v-if="d.error_message" class="mini mt4">{{ d.error_message }}</div>
                  <div v-if="d.status === 'uncertain'" class="uncertain-box mt6">
                    <span class="mini">{{ t('octoWorkspace.delivery.warning') }}</span>
                    <div class="row-gap">
                      <t-button
                        size="small"
                        theme="success"
                        variant="outline"
                        :loading="resolvingDelivId === d.id"
                        @click="resolveDelivery(activeRun.id, d.id, 'sent')"
                      >
                        {{ t('octoWorkspace.delivery.confirmed') }}
                      </t-button>
                      <t-button
                        size="small"
                        theme="danger"
                        variant="outline"
                        :loading="resolvingDelivId === d.id"
                        @click="resolveDelivery(activeRun.id, d.id, 'failed')"
                      >
                        {{ t('octoWorkspace.delivery.notReceived') }}
                      </t-button>
                    </div>
                  </div>
                </div>
                <t-button
                  v-if="d.status === 'failed'"
                  size="small"
                  theme="primary"
                  :loading="retryingDeliveryId === d.id"
                  @click="retryOneTarget(activeRun.id, d.id)"
                >
                  {{ t('octoWorkspace.delivery.retry') }}
                </t-button>
              </div>
            </template>
            <t-empty v-else description="本次运行无逐目标投递记录（仅工作台留存或历史单目标模式）" />
          </div>

          <div class="wiz-ft">
            <t-button variant="outline" @click="runDetailVisible = false">关闭</t-button>
            <t-button
              v-if="canApprovePending(activeRun)"
              theme="primary"
              :loading="sendingRun"
              @click="approveSendRun(activeRun.id)"
            >
              {{ t('octoWorkspace.delivery.sendPending') }}
            </t-button>
          </div>
        </div>
      </t-loading>
    </t-dialog>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, reactive, ref, watch } from 'vue'
import { useRoute } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { MessagePlugin } from 'tdesign-vue-next'
import type { OctoScope } from '@/api/octo'
import {
  createAdhocReportRun,
  deleteReportSchedule,
  generateReportRun,
  getReportRunV3,
  issueReport,
  listAllReportRuns,
  listReportSchedules,
  previewReportSchedule,
  resolveUncertainReportDelivery,
  retryReportDelivery,
  saveReportSchedule,
  sendReportRunV3,
  workbenchSummary,
  type DeliveryTarget,
  type OctoIssue,
  type ReportDates,
  type ReportPreview,
  type ReportRunViewV3,
  type ReportSchedule,
  type WorkbenchSummary,
} from '@/api/octo-business'
import OctoMarkdown from '../OctoMarkdown.vue'
import OctoMultiTargetPicker from './OctoMultiTargetPicker.vue'
import { csvCell, displayPerson, issueKindLabels as kindLabels, issueStatusLabels as statusLabels } from '../octoBusinessDisplay'
import { issueSourceLabel, scopePath } from '../octoBusinessView'
import { opsScope, resolveScopeQuery, selectedReportDates } from './useOctoOpsScope'

const props = defineProps<{
  kbs: Array<{ id: string; name: string }>
  bots: Array<{ id: string; name: string }>
  scopes: OctoScope[]
}>()
const emit = defineEmits<{ 'runs-updated': [number] }>()

const route = useRoute()
const { t } = useI18n()

const sub = ref<'overview' | 'subs' | 'history'>('overview')
const previewMode = ref<'msg' | 'md' | 'table'>('msg')
const editNote = ref(false)
const customNote = ref('')
const loadingOverview = ref(false)
const loadingSubs = ref(false)
const loadingRuns = ref(false)
const reportData = ref<{ counts: Record<string, number>; items: OctoIssue[]; total: number; generated_at: string; scope: string; notice: string } | null>(null)
const summaryData = ref<WorkbenchSummary | null>(null)
const schedules = ref<ReportSchedule[]>([])
const runs = ref<ReportRunViewV3[]>([])
const historyPageSize = 20
const historyPage = ref(1)
const historyTotal = ref(0)
const attentionRunsCount = ref(0)
const historyStatus = ref('')
const historyScheduleId = ref('')
const generatingSubId = ref('')
const historySchedule = computed(() => schedules.value.find(row => row.id === historyScheduleId.value))
let disposed = false
let runVersion = 0
let overviewVersion = 0
onBeforeUnmount(() => { disposed = true; runVersion++; overviewVersion++ })

// Ad-hoc modal
const adhocVisible = ref(false)
const adhocTitle = ref('Octo 知识运营执行报告')
const adhocBot = ref('')
const adhocTargets = ref<DeliveryTarget[]>([])
const adhocInvalid = ref(0)
const savingAdhoc = ref(false)

// 4-step Wizard
const wizVisible = ref(false)
const wizEditingId = ref('')
const wizStep = ref(1)
const wizInvalid = ref(0)
const savingWiz = ref(false)
const precheckLoading = ref(false)
const precheckResult = ref<ReportPreview | null>(null)
const precheckError = ref('')

const wiz = reactive({
  name: '',
  mode: 'approval',
  template: 'quality',
  topic: '',
  instruction: '',
  scopeId: '',
  period: 'previous_week',
  lookback: 7,
  format: 'markdown' as 'text' | 'markdown' | 'html' | 'csv',
  frequency: 'weekly',
  weekday: 1,
  monthDay: 1,
  intervalDays: 7,
  hour: 9,
  minute: 0,
  onlyChanges: true,
  threshold: 3,
  minimumUsers: 1,
  quietStart: 22,
  quietEnd: 8,
  cooldownHours: 24,
  senderChannelId: '',
  targets: [] as DeliveryTarget[],
})

// Run detail modal
const runDetailVisible = ref(false)
const loadingRunDetail = ref(false)
const runModalTab = ref<'body' | 'deliveries'>('body')
const activeRun = ref<ReportRunViewV3 | null>(null)
const sendingRun = ref(false)
const retryingDeliveryId = ref('')
const resolvingDelivId = ref('')

const presets = [
  { name: '每周一秒针知识运营周报', desc: '每周一 09:00 汇总各产品库问答质量与未决风险，审核后多目标发送', template: 'quality', mode: 'approval', frequency: 'weekly', period: 'previous_week', hour: 9 },
  { name: '工作日同步异常与维护待办', desc: '每个工作日 18:00 汇总待办工单、复核失败与待回告问题', template: 'maintenance', mode: 'approval', frequency: 'weekdays', period: 'yesterday', hour: 18 },
  { name: '产品专题质量复盘（工作台留存）', desc: '每 7 天自动生成专题复盘到工作台，无需外发打扰业务群', template: 'topic', mode: 'generate', frequency: 'interval', period: 'last_days', hour: 10 },
]

const tplCards = [
  { value: 'quality', label: '知识质量回顾', desc: '全面汇总问答量、AI 复核分布、高频问题与知识库缺口' },
  { value: 'maintenance', label: '维护待办清单', desc: '聚焦未闭环工单、待复测核验与待回告问题进展' },
  { value: 'topic', label: '专题深度复盘', desc: '围绕指定业务专题词聚合高频疑问与资料覆盖情况' },
  { value: 'anomaly', label: '异常波动提醒', desc: '超过异常条数/人数阈值时触发提醒，支持静默与冷却' },
]

const tplLabels: Record<string, string> = { quality: '知识质量回顾', maintenance: '维护待办', topic: '专题报告', anomaly: '异常提醒' }
const modeLabels: Record<string, string> = { generate: '仅工作台', approval: '审核后发送', auto: '定时自动发' }

const modeOpts = [
  { value: 'approval', label: '审核后发送（推荐）' },
  { value: 'generate', label: '仅生成到工作台' },
  { value: 'auto', label: '定时自动发送' },
]
const periodOpts = [
  { value: 'previous_week', label: '上一自然周' },
  { value: 'last_days', label: '滚动近 N 天' },
  { value: 'previous_month', label: '上一自然月' },
  { value: 'yesterday', label: '昨日' },
  { value: 'since_last', label: '自上次生成以来' },
]
const formatOpts = [
  { value: 'markdown', label: 'Octo 原生 Markdown 消息' },
  { value: 'html', label: 'HTML 报告附件' },
  { value: 'csv', label: 'CSV 明细表附件' },
  { value: 'text', label: '纯文本摘要' },
]
const freqOpts = [
  { value: 'weekly', label: '每周' },
  { value: 'weekdays', label: '工作日（周一至五）' },
  { value: 'daily', label: '每天' },
  { value: 'monthly', label: '每月' },
  { value: 'interval', label: '每隔 N 天' },
  { value: 'manual', label: '仅手动生成' },
]
const weekdayOpts = [
  { value: 1, label: '周一' },
  { value: 2, label: '周二' },
  { value: 3, label: '周三' },
  { value: 4, label: '周四' },
  { value: 5, label: '周五' },
  { value: 6, label: '周六' },
  { value: 0, label: '周日' },
]
const reportStatuses = ['pending', 'generated', 'sent', 'uncertain', 'failed', 'sending', 'skipped']
const statusOpts = computed(() => reportStatuses.map(value => ({ value, label: runStatusLabel(value) })))

const itemCols = [
  { colKey: 'title', title: '问题标题' },
  { colKey: 'kb', title: '所属知识库', width: 170 },
  { colKey: 'status', title: '状态', width: 96 },
]
const subCols = [
  { colKey: 'name', title: '订阅名称与模板' },
  { colKey: 'enabled', title: '启用', width: 76 },
  { colKey: 'targets', title: '发送 Bot 与多目标' },
  { colKey: 'schedule', title: '周期 / 下次触发', width: 176 },
  { colKey: 'actions', title: '操作', width: 224 },
]

function fmtDateTime(v?: string) {
  if (!v) return '-'
  const d = new Date(v)
  return Number.isNaN(d.getTime())
    ? v
    : d.toLocaleString('zh-CN', { year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' })
}
const runCols = [
  { colKey: 'due_at', title: '生成时间', width: 158, cell: (_h: unknown, { row }: { row: ReportRunViewV3 }) => fmtDateTime(row.due_at) },
  { colKey: 'schedule_name', title: '报告名称' },
  { colKey: 'status', title: '状态', width: 108 },
  { colKey: 'deliveries', title: '逐目标状态', width: 230 },
  { colKey: 'actions', title: '操作', width: 146 },
]

const botOpts = computed(() => props.bots.map((b) => ({ label: b.name || b.id, value: b.id })))
const scopeOpts = computed(() =>
  props.scopes.map((s) => ({
    label: scopePath(s, props.scopes),
    value: s.id,
  })),
)
const scheduleFilterOpts = computed(() =>
  schedules.value.map((s) => ({ label: s.name, value: s.id })),
)

const precheckOk = computed(() => {
  if (!wiz.senderChannelId) return false
  if (wiz.mode !== 'generate' && (wiz.targets.length === 0 || wizInvalid.value > 0)) return false
  if (wiz.mode === 'generate' && !wiz.scopeId) return false
  if (precheckError.value) return false
  if (precheckResult.value && !precheckResult.value.authorized) return false
  return true
})

const precheckMessage = computed(() => {
  if (!wiz.senderChannelId) return '请先选择发送 Bot'
  if (wiz.mode !== 'generate' && wiz.targets.length === 0) return '请返回第 3 步添加至少 1 个发送目标'
  if (wiz.mode !== 'generate' && wizInvalid.value > 0) return `存在 ${wizInvalid.value} 个不适用当前 Bot 的目标`
  if (wiz.mode === 'generate' && !wiz.scopeId) return '仅生成到工作台模式需在第 2 步指定统计来源范围'
  if (precheckError.value) return '服务端预检未通过'
  if (precheckResult.value) {
    return precheckResult.value.authorized
      ? '服务端预检通过（渠道、范围与时间窗有效）'
      : `授权检查未通过（${precheckResult.value.code || '请核对 Bot 与范围权限'}）`
  }
  return '多目标配置格式校验通过'
})

const kbDist = computed(() => {
  const counts: Record<string, number> = {}
  for (const item of reportData.value?.items || []) {
    const name = kbName(item.knowledge_base_id)
    counts[name] = (counts[name] || 0) + 1
  }
  const entries = Object.entries(counts).sort((a, b) => b[1] - a[1])
  const max = Math.max(1, ...entries.map((e) => e[1]))
  return entries.map(([name, count]) => ({ name, count, pct: Math.round((count / max) * 100) }))
})

const renderedMarkdown = computed(() => {
  const r = reportData.value
  const s = summaryData.value
  const k = s?.kpis
  const lines = [
    '# 业问 · Octo 知识运营执行报告',
    '',
    '## 一、核心运营指标',
    `- **文字问答**：${k?.total_questions ?? 0} 条（覆盖 ${k?.unique_users ?? 0} 位提问用户，AI 已复核 ${k?.analyzed_count ?? 0} 条）`,
    `- **质量关注**：待关注样本 ${k?.attention_count ?? s?.pending_qa ?? 0} 条（AI 建议处理 ${k?.ai_process_count ?? 0} 条，对话中断 ${k?.interrupted_count ?? 0} 轮）`,
    `- **问题闭环**：本期登记 ${r?.total ?? 0} 件 · 待处理 ${r?.counts?.open ?? 0} · 处理中 ${r?.counts?.inprogress ?? 0} · 已解决 ${r?.counts?.resolved ?? 0} · 已关闭 ${r?.counts?.closed ?? 0}`,
    `- **复测与回告**：复测核验 ${k?.retest_verified ?? 0}/${k?.retest_total ?? 0}，原渠道已回告 ${k?.replied_issues ?? 0} 件`,
  ]
  if (kbDist.value.length) {
    lines.push('', '## 二、产品知识库分布')
    for (const bar of kbDist.value.slice(0, 8)) {
      lines.push(`- **${bar.name}**：${bar.count} 件`)
    }
  }
  if (s?.hot_questions?.length) {
    lines.push('', '## 三、高频关注问题（Top 5）')
    s.hot_questions.slice(0, 5).forEach((hq, i) => {
      lines.push(`${i + 1}. **${hq.question}**（${hq.count} 次 / ${hq.users} 人 · ${hq.knowledge_base_name || '多库'}）`)
    })
  }
  if (customNote.value.trim()) {
    lines.push('', '## 四、运营结论与行动建议', customNote.value.trim())
  }
  return lines.join('\n')
})

function kbName(id: string) {
  return props.kbs.find((k) => k.id === id)?.name || id
}
function botName(id: string) {
  return props.bots.find((b) => b.id === id)?.name || id || '默认 Bot'
}
function scopeLabel(id: string) {
  if (!id) return '全部授权范围'
  const scope = props.scopes.find((s) => s.id === id)
  return scope ? scopePath(scope, props.scopes) : id
}
function describeFrequency(row: ReportSchedule) {
  const hh = String(row.hour ?? 9).padStart(2, '0')
  const mm = String(row.minute ?? 0).padStart(2, '0')
  if (row.frequency === 'manual') return '仅手动触发'
  if (row.frequency === 'daily') return `每天 ${hh}:${mm}`
  if (row.frequency === 'weekdays') return `工作日 ${hh}:${mm}`
  if (row.frequency === 'monthly') return `每月 ${row.month_day || 1} 日 ${hh}:${mm}`
  if (row.frequency === 'interval') return `每 ${row.interval_days || 7} 天 ${hh}:${mm}`
  const wd = weekdayOpts.find((w) => w.value === row.weekday)?.label || '周一'
  return `每${wd} ${hh}:${mm}`
}
function countDeliv(row: ReportRunViewV3, st: string) {
  return (row.deliveries || []).filter((d) => d.status === st).length
}
function canApprovePending(row: ReportRunViewV3) {
  return row.deliveries?.length ? countDeliv(row, 'pending') > 0 : row.status === 'pending'
}
function runTheme(st: string): 'success' | 'warning' | 'danger' | 'primary' | 'default' {
  if (st === 'sent') return 'success'
  if (st === 'pending') return 'warning'
  if (st === 'generated') return 'primary'
  if (st === 'failed' || st === 'uncertain' || st === 'sending') return 'danger'
  return 'default'
}
function runStatusLabel(st: string) {
  return t('octoWorkspace.delivery.' + (reportStatuses.includes(st) ? st : 'unknown'))
}

function downloadBlob(name: string, mime: string, text: string) {
  const url = URL.createObjectURL(new Blob([text], { type: mime }))
  const a = document.createElement('a')
  a.href = url
  a.download = name
  a.click()
  setTimeout(() => URL.revokeObjectURL(url), 1000)
}
function wrapHtmlDoc(title: string, md: string) {
  const escapeText = (text: string) => text.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
  const safeTitle = escapeText(title)
  return `<!DOCTYPE html><html lang="zh-CN"><head><meta charset="utf-8"/><title>${safeTitle}</title><style>body{font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;max-width:860px;margin:32px auto;padding:0 20px;line-height:1.7;color:#1f2329}pre{white-space:pre-wrap;background:#f5f7fa;padding:18px;border-radius:var(--app-radius-lg);border:1px solid #e5e7eb;font-family:inherit}</style></head><body><h1>${safeTitle}</h1><pre>${escapeText(md)}</pre></body></html>`
}
function exportMd() {
  downloadBlob('业问-Octo运营报告.md', 'text/markdown;charset=utf-8', renderedMarkdown.value)
}
function exportHtml() {
  downloadBlob('业问-Octo运营报告.html', 'text/html;charset=utf-8', wrapHtmlDoc('业问 · Octo 知识运营执行报告', renderedMarkdown.value))
}
function exportCsv() {
  const rows = ['标题,类型,状态,所属产品知识库,来源,协调人,业务联系人,登记时间'].concat(
    (reportData.value?.items || []).map((i) =>
      [
        csvCell(i.title),
        csvCell(kindLabels[i.kind] || i.kind),
        csvCell(statusLabels[i.status] || i.status),
        csvCell(kbName(i.knowledge_base_id)),
        csvCell(i.is_direct ? 'Octo 私聊' : i.scope_id ? issueSourceLabel(i, props.scopes) : i.scope_name || '控制台'),
        csvCell(i.coordinator_name || ''),
        csvCell(displayPerson(i.owner_name, i.owner_uid)),
        csvCell(fmtDateTime(i.created_at)),
      ].join(','),
    ),
  )
  downloadBlob('业问-问题明细.csv', 'text/csv;charset=utf-8', '\ufeff' + rows.join('\r\n'))
}
function downloadRunMd() {
  if (!activeRun.value?.summary) return
  downloadBlob(`${activeRun.value.schedule_name || '运营报告'}.md`, 'text/markdown;charset=utf-8', activeRun.value.summary)
}
function downloadRunHtml() {
  if (!activeRun.value?.summary) return
  const title = activeRun.value.schedule_name || '业问 · 运营报告'
  downloadBlob(`${title}.html`, 'text/html;charset=utf-8', wrapHtmlDoc(title, activeRun.value.summary))
}

async function loadOverview() {
  const version = ++overviewVersion
  loadingOverview.value = true
  reportData.value = null
  summaryData.value = null
  try {
    const q = resolveScopeQuery(opsScope)
    const [repRes, sumRes] = await Promise.allSettled([
      issueReport({
        scope_id: q.scope_id || undefined,
        source_type: q.source_type || undefined,
        channel_id: q.channel_id || undefined,
        knowledge_base_id: q.knowledge_base_id || undefined,
        from: q.from,
        to: q.to,
      }),
      workbenchSummary(q),
    ])
    if (version !== overviewVersion) return
    if (repRes.status === 'fulfilled') reportData.value = repRes.value.data
    if (sumRes.status === 'fulfilled') summaryData.value = sumRes.value.data
  } finally {
    if (version === overviewVersion) loadingOverview.value = false
  }
}

async function loadSubs() {
  loadingSubs.value = true
  try {
    schedules.value = (await listReportSchedules()).data || []
  } finally {
    loadingSubs.value = false
  }
}

function changeHistoryPage(page: number) {
  historyPage.value = page
  return loadRuns()
}

function resetHistoryPage() {
  historyTotal.value = 0
  return changeHistoryPage(1)
}

async function loadRuns() {
  if (disposed) return
  const version = ++runVersion
  const status = historyStatus.value
  const scheduleId = historyScheduleId.value
  const fetchPage = (page: number) =>
    listAllReportRuns(status, scheduleId, (page - 1) * historyPageSize, historyPageSize)
  loadingRuns.value = true
  // Never leave the previous filter's delivery controls active while loading.
  runs.value = []
  try {
    let result = await fetchPage(historyPage.value)
    if (version !== runVersion) return
    // Resolving the last outstanding delivery can remove the final page.
    const last = Math.max(1, Math.ceil(result.total / historyPageSize))
    if (historyPage.value > last) {
      historyPage.value = last
      if (result.total > 0) result = await fetchPage(last)
      if (version !== runVersion) return
    }
    runs.value = result.data || []
    historyTotal.value = result.total ?? runs.value.length
    if (typeof result.attention_total === 'number') {
      attentionRunsCount.value = result.attention_total
      emit('runs-updated', result.attention_total)
    }
  } catch {
    if (version === runVersion) {
      historyTotal.value = 0
      MessagePlugin.error(t('octoWorkspace.historyFailed'))
    }
  } finally {
    if (version === runVersion) loadingRuns.value = false
  }
}

function openAdhocModal() {
  adhocTitle.value = 'Octo 知识运营执行报告'
  adhocBot.value = props.bots[0]?.id || ''
  adhocTargets.value = []
  adhocVisible.value = true
}

async function submitAdhoc() {
  if (!adhocBot.value || !adhocTargets.value.length || adhocInvalid.value > 0) return
  savingAdhoc.value = true
  try {
    const q = resolveScopeQuery(opsScope)
    const res = await createAdhocReportRun({
      title: adhocTitle.value.trim() || '按需汇总报告',
      sender_channel_id: adhocBot.value,
      delivery_targets: adhocTargets.value,
      custom_note: customNote.value.trim(),
      scope_id: q.scope_id || undefined,
      knowledge_base_id: q.knowledge_base_id || undefined,
      from: q.from,
      to: q.to,
    })
    adhocVisible.value = false
    sub.value = 'history'
    MessagePlugin.success('已生成执行报告并加入待审核发送队列')
    historyStatus.value = ''
    historyScheduleId.value = ''
    await resetHistoryPage()
    if (res.data) void openRunDetail(res.data)
  } catch {
    MessagePlugin.error('加入发送队列失败，请检查目标权限')
  } finally {
    savingAdhoc.value = false
  }
}

function resetWizardDefaults() {
  wiz.name = ''
  wiz.mode = 'approval'
  wiz.template = 'quality'
  wiz.topic = ''
  wiz.instruction = ''
  wiz.scopeId = opsScope.sourceValue.startsWith('scope:') ? opsScope.sourceValue.slice(6) : props.scopes[0]?.id || ''
  wiz.period = 'previous_week'
  wiz.lookback = 7
  wiz.format = 'markdown'
  wiz.frequency = 'weekly'
  wiz.weekday = 1
  wiz.monthDay = 1
  wiz.intervalDays = 7
  wiz.hour = 9
  wiz.minute = 0
  wiz.onlyChanges = true
  wiz.threshold = 3
  wiz.minimumUsers = 1
  wiz.quietStart = 22
  wiz.quietEnd = 8
  wiz.cooldownHours = 24
  wiz.senderChannelId = props.bots[0]?.id || ''
  wiz.targets = []
  precheckResult.value = null
  precheckError.value = ''
}

function openPreset(p: (typeof presets)[number]) {
  wizEditingId.value = ''
  resetWizardDefaults()
  wiz.name = p.name
  wiz.mode = p.mode
  wiz.template = p.template
  wiz.frequency = p.frequency
  wiz.period = p.period
  wiz.hour = p.hour
  wizStep.value = 3
  wizVisible.value = true
}

function openWizard(existing: ReportSchedule | null) {
  wizEditingId.value = existing?.id || ''
  resetWizardDefaults()
  if (existing) {
    wiz.name = existing.name || ''
    wiz.mode = existing.mode || 'approval'
    wiz.template = existing.template || 'quality'
    wiz.topic = existing.topic || ''
    wiz.instruction = existing.instruction || ''
    wiz.scopeId = existing.scope_id || ''
    wiz.period = existing.period || 'previous_week'
    wiz.lookback = existing.lookback || 7
    wiz.format = existing.format || 'markdown'
    wiz.frequency = existing.frequency || 'weekly'
    wiz.weekday = existing.weekday ?? 1
    wiz.monthDay = existing.month_day || 1
    wiz.intervalDays = existing.interval_days || 7
    wiz.hour = existing.hour ?? 9
    wiz.minute = existing.minute ?? 0
    wiz.onlyChanges = existing.only_changes ?? true
    wiz.threshold = existing.threshold || 3
    wiz.minimumUsers = existing.minimum_users || 1
    wiz.quietStart = existing.quiet_start ?? 22
    wiz.quietEnd = existing.quiet_end ?? 8
    wiz.cooldownHours = existing.cooldown_hours ?? 24
    wiz.senderChannelId = existing.sender_channel_id || existing.channel_id || props.bots[0]?.id || ''
    wiz.targets = [...(existing.delivery_targets || [])]
  }
  wizStep.value = 1
  wizVisible.value = true
}

function buildSchedulePayload(enabled: boolean): ReportSchedule {
  const isGenerate = wiz.mode === 'generate'
  return {
    id: wizEditingId.value,
    name: wiz.name.trim() || 'Octo 知识运营报告',
    channel_id: wiz.senderChannelId,
    sender_channel_id: wiz.senderChannelId,
    scope_id: wiz.scopeId || '',
    recipient_type: 'source',
    recipient_uid: '',
    delivery_targets: isGenerate ? [] : wiz.targets,
    weekday: wiz.weekday,
    hour: wiz.hour,
    minute: wiz.minute,
    timezone: 'Asia/Shanghai',
    format: wiz.format,
    enabled,
    template: wiz.template,
    frequency: wiz.frequency,
    period: wiz.period,
    mode: wiz.mode,
    lookback: wiz.lookback,
    interval_days: wiz.intervalDays,
    month_day: wiz.monthDay,
    threshold: wiz.threshold,
    minimum_users: wiz.minimumUsers,
    only_changes: wiz.onlyChanges,
    instruction: wiz.instruction.trim(),
    topic: wiz.topic.trim(),
    quiet_start: wiz.quietStart,
    quiet_end: wiz.quietEnd,
    cooldown_hours: wiz.cooldownHours,
  }
}

async function runPrecheck() {
  precheckError.value = ''
  precheckResult.value = null
  const payload = buildSchedulePayload(false)
  if (!payload.channel_id) return
  if (payload.mode === 'generate' && !payload.scope_id) {
    precheckError.value = '仅生成到工作台模式需要在第 2 步指定一个具体统计范围。'
    return
  }
  if (payload.mode !== 'generate' && (!payload.delivery_targets?.length || wizInvalid.value > 0)) {
    precheckError.value = '请在第 3 步配置至少 1 个有效目标，并清理不适用当前 Bot 的目标。'
    return
  }
  precheckLoading.value = true
  try {
    const res = await previewReportSchedule(payload)
    precheckResult.value = res.data
    if (!res.data.authorized && !payload.scope_id && (payload.delivery_targets?.length || 0) > 0) {
      // Multi-target schedules without single source scope authorize via target picker; mark OK!
      precheckResult.value = { ...res.data, authorized: true, code: '' }
    }
  } catch {
    precheckError.value = '服务端预检校验参数失败，请检查周期、频率与范围设置。'
  } finally {
    precheckLoading.value = false
  }
}

function nextWizardStep() {
  if (wizStep.value === 1 && !wiz.name.trim()) {
    wiz.name = `${tplLabels[wiz.template] || '知识运营'}报告`
  }
  wizStep.value++
  if (wizStep.value === 4) {
    void runPrecheck()
  }
}

async function saveWizard(enableNow: boolean) {
  const payload = buildSchedulePayload(enableNow)
  if (payload.mode !== 'generate' && (!payload.delivery_targets?.length || wizInvalid.value > 0)) {
    MessagePlugin.warning('请至少添加 1 个有效目标，并清理不适用当前 Bot 的目标')
    return
  }
  if (payload.mode === 'generate' && !payload.scope_id) {
    MessagePlugin.warning('仅生成到工作台模式请在「范围与周期」中指定来源范围')
    return
  }
  savingWiz.value = true
  try {
    await saveReportSchedule(payload)
    wizVisible.value = false
    MessagePlugin.success(enableNow ? '订阅已保存并立即启用' : '订阅已保存为草稿')
    await loadSubs()
  } catch {
    MessagePlugin.error('保存订阅失败，请核对配置与权限')
  } finally {
    savingWiz.value = false
  }
}

async function toggleSub(row: ReportSchedule, on: boolean) {
  try {
    await saveReportSchedule({ ...row, enabled: on })
    MessagePlugin.success(on ? '已启用该订阅计划' : '已暂停该订阅计划')
    await loadSubs()
  } catch {
    MessagePlugin.error('切换启用状态失败')
  }
}

async function generateNow(row: ReportSchedule | undefined, useSelectedDates = false) {
  if (!row || disposed || generatingSubId.value) return
  let dates: ReportDates = {}
  if (useSelectedDates || row.period === 'custom') {
    const selection = selectedReportDates(opsScope)
    if ('error' in selection) {
      const messages = {
        required: t('octoWorkspace.datesRequired'),
        invalid: t('octoWorkspace.datesInvalid'),
        tooLong: t('octoWorkspace.datesTooLong'),
        future: t('octoWorkspace.datesFuture'),
      }
      MessagePlugin.warning(messages[selection.error])
      return
    }
    dates = selection
  }
  generatingSubId.value = row.id
  try {
    const result = await generateReportRun(row.id, dates)
    if (disposed) return
    if (result.data.status === 'failed') MessagePlugin.error(t('octoWorkspace.generationFailed'))
    else MessagePlugin.success(t('octoWorkspace.generated'))
    historyStatus.value = ''
    historyScheduleId.value = row.id
    sub.value = 'history'
    await resetHistoryPage()
  } catch {
    if (!disposed) MessagePlugin.error('生成本期报告失败，请检查该订阅的 Bot 与来源范围权限')
  } finally {
    generatingSubId.value = ''
  }
}

function viewScheduleHistory(scheduleId: string) {
  historyScheduleId.value = scheduleId
  sub.value = 'history'
  void resetHistoryPage()
}

async function removeSub(id: string) {
  try {
    await deleteReportSchedule(id)
    MessagePlugin.success('已删除订阅')
    await loadSubs()
  } catch {
    MessagePlugin.error('删除订阅失败')
  }
}

async function openRunDetail(row: ReportRunViewV3) {
  activeRun.value = row
  runModalTab.value = ['uncertain', 'failed'].includes(row.status) ? 'deliveries' : 'body'
  runDetailVisible.value = true
  loadingRunDetail.value = true
  try {
    const res = await getReportRunV3(row.id)
    activeRun.value = res.data
  } catch {
    // keep list-level row if detail fetch fails
  } finally {
    loadingRunDetail.value = false
  }
}

async function approveSendRun(runId: string) {
  sendingRun.value = true
  try {
    const res = await sendReportRunV3(runId)
    activeRun.value = res.data
    runModalTab.value = 'deliveries'
    MessagePlugin.success(t('octoWorkspace.delivery.attempted'))
    await loadRuns()
  } catch {
    MessagePlugin.error(t('octoWorkspace.delivery.sendError'))
    await loadRuns()
  } finally {
    sendingRun.value = false
  }
}

async function retryOneTarget(runId: string, deliveryId: string) {
  retryingDeliveryId.value = deliveryId
  try {
    const res = await retryReportDelivery(runId, deliveryId)
    activeRun.value = res.data
    MessagePlugin.success(t('octoWorkspace.delivery.retrySent'))
    await loadRuns()
  } catch {
    MessagePlugin.error(t('octoWorkspace.delivery.retryError'))
  } finally {
    retryingDeliveryId.value = ''
  }
}

async function resolveDelivery(runId: string, deliveryId: string, resolution: 'sent' | 'failed') {
  resolvingDelivId.value = deliveryId
  try {
    const note =
      resolution === 'sent'
        ? '运营核对 Octo 原会话已收到该报告'
        : '运营核对 Octo 原会话未收到，解锁重发'
    const res = await resolveUncertainReportDelivery(runId, deliveryId, resolution, note)
    activeRun.value = res.data
    MessagePlugin.success(resolution === 'sent' ? t('octoWorkspace.delivery.resolvedSent') : t('octoWorkspace.delivery.resolvedMissing'))
    await loadRuns()
  } catch {
    MessagePlugin.error(t('octoWorkspace.delivery.resolutionError'))
  } finally {
    resolvingDelivId.value = ''
  }
}

function syncFromRouteQuery() {
  const tab = typeof route.query.tab === 'string' ? route.query.tab : ''
  const st = typeof route.query.status === 'string' ? route.query.status : ''
  const sid = typeof route.query.schedule_id === 'string' ? route.query.schedule_id : ''
  if (tab === 'subs' || tab === 'history' || tab === 'overview') sub.value = tab
  historyStatus.value = st
  historyScheduleId.value = sid
}

async function loadAll() {
  await Promise.allSettled([loadOverview(), loadSubs(), loadRuns()])
}

watch(
  () => [route.query.tab, route.query.status, route.query.schedule_id],
  () => {
    syncFromRouteQuery()
    void resetHistoryPage()
  },
)

defineExpose({ reload: loadAll })
onMounted(() => {
  syncFromRouteQuery()
  void loadAll()
})
</script>

<style scoped lang="less">
.rep-root { display: grid; gap: 16px; }
.rep-subbar {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 10px;
  flex-wrap: wrap;
  padding: 8px 20px;
  background: var(--td-bg-color-secondarycontainer);
  border-bottom: 1px solid var(--td-component-border);
  margin: -18px -22px 0;
}
.subbar-r { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.rep-wrap { max-width: 1440px; margin: 0 auto; width: 100%; }

.seg { display: inline-flex; padding: 2px; border-radius: var(--app-radius-sm); background: var(--td-bg-color-container); border: 1px solid var(--td-component-border); }
.seg button { display: inline-flex; align-items: center; gap: 5px; height: 27px; padding: 0 11px; border: 0; border-radius: var(--app-radius-xs); background: transparent; color: var(--td-text-color-secondary); font-size: var(--app-text-md); cursor: pointer; }
.seg button[aria-pressed='true'] { background: var(--td-brand-color-light); color: var(--td-brand-color); font-weight: 600; }
.mini-dot { padding: 0 5px; border-radius: var(--app-radius-pill); background: var(--td-error-color-1); color: var(--td-error-color); font-size: var(--app-text-xs); font-weight: 700; }

.rep-split { display: grid; grid-template-columns: minmax(0, 1.02fr) minmax(400px, 1.08fr); gap: 15px; align-items: start; }
.rep-kpis { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
.rep-kpi { padding: 12px 14px; border-radius: var(--app-radius-lg); background: var(--td-bg-color-container); border: 1px solid var(--td-component-border); }
.rep-kpi small { display: block; font-size: var(--app-text-sm); color: var(--td-text-color-placeholder); }
.rep-kpi b { display: block; margin: 2px 0; font-size: var(--app-text-4xl); }
.ok-txt { color: var(--td-success-color); }

.panel-card { background: var(--td-bg-color-container); border: 1px solid var(--td-component-border); border-radius: var(--app-radius-lg); overflow: hidden; }
.pager-bar { display: flex; justify-content: flex-end; padding: 12px 16px; border-top: 1px solid var(--td-component-border); }
.panel-hd { display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap; padding: 12px 16px; border-bottom: 1px solid var(--td-component-border); }
.panel-hd h3 { margin: 0; font-size: var(--app-text-base); display: inline; }
.panel-hd small { font-size: var(--app-text-sm); color: var(--td-text-color-placeholder); margin-left: 8px; }
.panel-bd { padding: 14px 16px; }

.bar-row { display: grid; grid-template-columns: 148px minmax(0, 1fr) 40px; align-items: center; gap: 10px; padding: 5px 0; font-size: var(--app-text-md); }
.bar-track { height: 8px; border-radius: var(--app-radius-pill); background: var(--td-bg-color-secondarycontainer); overflow: hidden; }
.bar-fill { height: 100%; border-radius: var(--app-radius-pill); background: var(--td-brand-color); }

.hq-row { display: grid; grid-template-columns: 22px minmax(0, 1fr) auto; align-items: center; gap: 8px; padding: 6px 8px; border-radius: var(--app-radius-sm); background: var(--td-bg-color-secondarycontainer); }
.hq-idx { display: inline-flex; align-items: center; justify-content: center; width: 20px; height: 20px; border-radius: 50%; background: var(--td-brand-color-light); color: var(--td-brand-color); font-size: var(--app-text-xs); font-weight: 700; }
.hq-q { font-size: var(--app-text-md); font-weight: 500; }

.octo-msg-preview { border: 1px solid var(--td-brand-color-3); border-radius: var(--app-radius-lg); overflow: hidden; }
.msg-hd { padding: 11px 14px; background: var(--td-brand-color); color: #fff; }
.msg-hd b { display: block; font-size: var(--app-text-base); }
.msg-hd small { opacity: 0.88; font-size: var(--app-text-sm); }
.msg-bd { padding: 14px; max-height: 440px; overflow-y: auto; }
.md-pre { margin: 0; padding: 12px; border-radius: var(--app-radius-md); background: var(--td-bg-color-secondarycontainer); font-size: var(--app-text-sm); white-space: pre-wrap; max-height: 440px; overflow: auto; }

.preset-grid { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 12px; }
.preset-card { padding: 14px; border: 1px dashed var(--td-brand-color-3); border-radius: var(--app-radius-lg); background: var(--td-bg-color-container); text-align: left; display: grid; gap: 6px; cursor: pointer; }
.preset-card:hover { border-style: solid; border-color: var(--td-brand-color); background: var(--td-brand-color-light); }
.preset-card b { font-size: var(--app-text-base); }
.preset-card small { font-size: var(--app-text-sm); color: var(--td-text-color-secondary); }
.sub-name { font-weight: 600; font-size: var(--app-text-md); }

.tpl-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: 10px; }
.tpl-card { padding: 12px; border-radius: var(--app-radius-md); border: 1px solid var(--td-component-border); background: var(--td-bg-color-secondarycontainer); text-align: left; display: grid; gap: 4px; cursor: pointer; }
.tpl-card.active { border-color: var(--td-brand-color); background: var(--td-brand-color-light); }
.tpl-card b { font-size: var(--app-text-md); color: var(--td-text-color-primary); }
.tpl-card small { font-size: var(--app-text-sm); color: var(--td-text-color-secondary); }

.anom-box { display: grid; gap: 10px; padding: 12px; border-radius: var(--app-radius-md); border: 1px solid var(--td-warning-color-3); background: var(--td-warning-color-1); }
.anom-box b { font-size: var(--app-text-md); }

.precheck-card { display: grid; gap: 8px; padding: 14px; border-radius: var(--app-radius-md); border: 1px solid var(--td-component-border); background: var(--td-bg-color-secondarycontainer); }
.pc-row { display: flex; justify-content: space-between; align-items: center; gap: 12px; font-size: var(--app-text-md); flex-wrap: wrap; }
.pc-row span { color: var(--td-text-color-secondary); }

.run-body-box { padding: 14px; border-radius: var(--app-radius-md); border: 1px solid var(--td-component-border); background: var(--td-bg-color-secondarycontainer); max-height: 440px; overflow-y: auto; }
.deliv-row { display: flex; justify-content: space-between; align-items: flex-start; gap: 10px; padding: 10px 12px; border-radius: var(--app-radius-md); border: 1px solid var(--td-component-border); font-size: var(--app-text-md); }
.deliv-row.sent { border-color: var(--td-success-color-3); background: var(--td-success-color-1); }
.deliv-row.failed, .deliv-row.uncertain, .deliv-row.sending { border-color: var(--td-error-color-3); background: var(--td-error-color-1); }
.uncertain-box { display: grid; gap: 6px; padding-top: 6px; border-top: 1px dashed var(--td-error-color-3); }

.wiz-body { display: grid; gap: 16px; }
.wiz-ft { display: flex; justify-content: flex-end; gap: 8px; padding-top: 8px; border-top: 1px solid var(--td-component-border); }
.two-col { display: grid; grid-template-columns: 1fr 1fr; gap: 10px; }
.three-col { display: grid; grid-template-columns: repeat(3, minmax(0, 1fr)); gap: 10px; }
.fld { display: grid; gap: 5px; font-size: var(--app-text-md); color: var(--td-text-color-secondary); }
.grid14 { display: grid; gap: 14px; }
.grid12 { display: grid; gap: 12px; }
.grid8 { display: grid; gap: 8px; }
.row-between { display: flex; justify-content: space-between; align-items: center; gap: 8px; flex-wrap: wrap; }
.row-gap { display: flex; align-items: center; gap: 6px; flex-wrap: wrap; }
.chips { display: flex; flex-wrap: wrap; gap: 4px; }
.mt4 { margin-top: 4px; }
.mt6 { margin-top: 6px; }
.pt6 { padding-top: 8px; border-top: 1px solid var(--td-component-border); }
.min0 { min-width: 0; }
.ellipsis { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.mini { font-size: var(--app-text-sm); color: var(--td-text-color-placeholder); }

@media (max-width: 1120px) {
  .rep-split, .preset-grid, .three-col { grid-template-columns: minmax(0, 1fr); }
}
@media (max-width: 680px) {
  .two-col, .tpl-grid, .rep-kpis { grid-template-columns: 1fr; }
}
</style>
