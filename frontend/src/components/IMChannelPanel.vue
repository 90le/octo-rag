<template>
  <div class="im-panel">
    <div class="channels-section">
      <div class="channels-header">
        <span class="channels-title">{{ $t('agentEditor.im.channelsTitle') }}</span>
        <IntegrationsAgentFilter v-model="filterAgentId" :agents="agents" />
        <span class="channels-count">{{ channels.length }}</span>
        <t-button variant="text" :loading="loading" @click="loadChannels()">刷新状态</t-button>
      </div>
      <t-alert v-if="loadError" theme="error" class="channel-runtime-notice">{{ loadError }} <t-button variant="text" @click="loadChannels()">重试</t-button></t-alert>

      <t-loading :loading="loading" size="small" class="channels-loading-wrap">
        <div v-if="!loading && channels.length === 0 && !authStore.hasRole('admin')" class="channels-empty">
          <t-empty :description="$t('agentEditor.im.empty')" />
        </div>

        <div v-else-if="!loading" class="channel-grid">
          <div v-for="channel in channels" :key="channel.id" role="button" tabindex="0"
            @keydown.enter.self="openDrawer(channel)" @keydown.space.self.prevent="openDrawer(channel)"
            class="channel-card channel-card--clickable" @click="openDrawer(channel)">
            <div class="channel-card__badge" :class="`channel-card__badge--${channel.platform}`">
              <img v-if="platformLogo(channel.platform)" :src="platformLogo(channel.platform)"
                :alt="platformLabel(channel.platform)" class="channel-card__logo" />
              <t-icon v-else name="chat-message" size="22px" />
            </div>
            <div class="channel-card__body">
              <div class="channel-card__header">
                <h3 class="channel-card__title">{{ channel.name || $t('agentEditor.im.unnamed') }}</h3>
                <t-tag v-if="channel.platform === 'octo' && channel.enabled" size="small" variant="light">已启用</t-tag>
                <t-tag v-if="channel.platform !== 'octo' || !channel.enabled || imRuntimeDisplay(channel.enabled,channel.runtime_status).label !== '已启用'" size="small" variant="light" :theme="imRuntimeDisplay(channel.enabled,channel.runtime_status).theme">{{ imRuntimeDisplay(channel.enabled,channel.runtime_status).label }}</t-tag>
              </div>
              <span v-if="agentDisplayName(channel)" class="channel-card__agent-name">
                {{ channel.platform === 'octo' ? '默认智能体 · ' : '' }}{{ agentDisplayName(channel) }}
              </span>
              <span v-if="'private_access' in channel && channel.private_access" class="channel-card__agent-name">
                {{ privateAccessSummary(channel.private_access) }}
              </span>
              <p v-if="channel.enabled && ['stopped','unavailable','reconnecting'].includes(channel.runtime_status?.state || '')" class="channel-runtime-message">{{ channel.runtime_status?.message || '请打开详情核对连接。' }}</p>
              <p v-else-if="channel.enabled && (channel.runtime_status?.recent_kick_count || 0) >= 3" class="channel-runtime-message channel-runtime-message--warn">存在高频抢占（近 10 分钟 {{ channel.runtime_status?.recent_kick_count }} 次，自动恢复中）</p>
              <p v-else-if="channel.enabled && channel.runtime_status?.state === 'online' && (channel.runtime_status?.recover_count_24h || 0) > 0" class="channel-runtime-hint">近 24h 自动恢复 {{ channel.runtime_status?.recover_count_24h }} 次</p>
              <div v-if="channel.platform === 'octo' && authStore.hasRole('admin')" class="channel-shortcuts" @click.stop>
                <button type="button" @click="showServiceAreas(channel)">服务范围</button>
                <button type="button" @click="emit('records', channel.id)">运行记录</button>
              </div>
            </div>
            <div v-if="authStore.hasRole('admin')" class="channel-card__actions" @click.stop>
              <t-dropdown trigger="click" placement="bottom-right" attach="body" :options="channelMenuOptions(channel)"
                @click="handleChannelMenuClick($event, channel)">
                <t-button variant="text" shape="square" size="small" class="channel-card__action-btn channel-card__more"
                  @click.stop>
                  <template #icon><t-icon name="ellipsis" /></template>
                </t-button>
              </t-dropdown>
              <t-popconfirm :content="$t('agentEditor.im.deleteConfirm')"
                :confirm-btn="{ content: $t('common.delete'), theme: 'danger' }"
                :cancel-btn="{ content: $t('common.cancel') }" placement="bottom-right"
                @confirm="() => handleDelete(channel.id)">
                <t-tooltip :content="$t('common.delete')" placement="top">
                  <t-button theme="danger" shape="square" variant="text" size="small"
                    class="channel-card__action-btn channel-card__delete" @click.stop>
                    <template #icon><t-icon name="delete" /></template>
                  </t-button>
                </t-tooltip>
              </t-popconfirm>
            </div>
          </div>

          <button v-if="authStore.hasRole('admin')" type="button" class="channel-card channel-card--add"
            @click="openCreate">
            <span class="channel-card__badge" aria-hidden="true">
              <t-icon name="add" />
            </span>
            <div class="channel-card__body">
              <div class="channel-card__header">
                <span class="channel-card__title">{{ $t('agentEditor.im.addChannel') }}</span>
              </div>
            </div>
            <span class="channel-card__actions channel-card__actions--spacer" aria-hidden="true" />
          </button>
        </div>
      </t-loading>
    </div>

    <SettingDrawer v-model:visible="showCreateDialog" class="im-channel-drawer" :title="drawerTitle"
      :description="drawerStepDescription" storage-key="setting-drawer:im-channel" width="560px"
      :confirm-loading="saving" :confirm-text="drawerConfirmText" :hide-footer="!authStore.hasRole('admin')"
      @confirm="handleDrawerConfirm" @cancel="resetForm">
      <template #headerIcon>
        <img v-if="platformLogo(formData.platform)" :src="platformLogo(formData.platform)"
          :alt="platformLabel(formData.platform)" class="drawer-platform-icon" />
        <t-icon v-else name="chat-message" />
      </template>

      <template v-if="wizardStep > 0 && !quickOctoEdit" #footer-left>
        <t-button variant="outline" @click="prevWizardStep">
          {{ $t('datasource.back') }}
        </t-button>
      </template>

      <div class="im-steps" :class="{ 'im-steps--team': canConfigureTeam }">
        <component :is="quickOctoEdit ? 'button' : 'div'" v-for="(title, i) in stepTitles" :key="i" :title="title"
          :type="quickOctoEdit ? 'button' : undefined" :aria-current="wizardStep === i ? 'step' : undefined"
          :class="['im-step', { active: wizardStep === i, done: wizardStep > i && !quickOctoEdit }]"
          @click="quickOctoEdit && (wizardStep = i)">
          <span v-if="!quickOctoEdit" class="im-step-num">
            <t-icon v-if="wizardStep > i" name="check" class="im-step-check" />
            <template v-else>{{ i + 1 }}</template>
          </span>
          <span class="im-step-title">{{ title }}</span>
        </component>
      </div>
      <t-alert v-if="editingChannel?.runtime_status && ['stopped','unavailable','reconnecting'].includes(editingChannel.runtime_status.state)" theme="warning" class="channel-runtime-notice">
        <template v-if="editingChannel.runtime_status.state === 'reconnecting'">{{ editingChannel.runtime_status.message || '连接暂时中断，正在自动恢复连接。' }}</template>
        <template v-else>{{ editingChannel.runtime_status.message || '当前连接未就绪。' }} 配置启用不表示已经连接；修复后重新启用，再核对连接状态。</template>
      </t-alert>

      <!-- Step 1: Basic -->
      <div v-if="wizardStep === 0" class="im-step-body">
        <section class="setting-drawer__section im-drawer__section">
          <h4 class="setting-drawer__section-title">{{ $t('agentEditor.im.sectionChannel') }}</h4>

          <div class="form-item">
            <label class="form-label required">{{ $t('integrations.boundAgent') }}</label>
            <div class="agent-field-row">
              <t-select v-model="formData.target_agent_id" :options="agentOptions" filterable
                :placeholder="$t('integrations.selectAgentPlaceholder')" />
            </div>
          </div>

          <div class="form-item">
            <label class="form-label required">{{ $t('agentEditor.im.platform') }}</label>
            <t-select v-model="formData.platform" :disabled="!!editingChannel" class="im-platform-select"
              @change="onPlatformChange">
              <template v-if="platformLogo(formData.platform)" #prefixIcon>
                <img :src="platformLogo(formData.platform)" :alt="platformLabel(formData.platform)"
                  class="im-platform-select-prefix" />
              </template>
              <t-option v-for="item in platformOptions" :key="item.value" :value="item.value" :label="item.label">
                <div class="im-platform-select-option">
                  <img v-if="item.logo" :src="item.logo" :alt="item.label" class="im-platform-select-option__icon" />
                  <t-icon v-else name="chat" class="im-platform-select-option__icon" />
                  <span>{{ item.label }}</span>
                </div>
              </t-option>
            </t-select>
          </div>

          <div class="form-item">
            <label class="form-label">{{ $t('agentEditor.im.channelName') }}</label>
            <t-input v-model="formData.name" :placeholder="$t('agentEditor.im.channelNamePlaceholder')"
              @focus="channelNameTouched = true" />
            <p v-if="!editingChannel" class="form-desc">{{ $t('agentEditor.im.channelNameDefaultHint') }}</p>
          </div>

          <div v-if="(editingChannel || formData.platform === 'octo') && authStore.hasRole('admin')" class="setting-row setting-row--last">
            <div class="setting-info">
              <label>{{ $t('agentEditor.im.enabled') }}</label>
              <p v-if="formData.platform === 'octo'" class="form-desc">启用后开始接收消息。新连接默认停用；请先停止同一 Bot 的其他接收端。</p>
            </div>
            <div class="setting-control">
              <t-switch v-model="editingEnabled" size="small" />
            </div>
          </div>
        </section>
        <section v-if="editingChannel?.platform === 'octo'" class="setting-drawer__section im-drawer__section">
          <h4 class="setting-drawer__section-title">当前登录账户的生成文件</h4>
          <p class="form-desc">绑定后，本账户可查看此渠道所有私聊和群聊生成的文件。绑定仅针对当前登录账户。</p>
          <p v-if="webOwnerLoading" class="form-desc" role="status">正在读取或核验绑定状态…</p>
          <p v-else-if="webOwnerBound !== null" class="form-desc" role="status">{{ webOwnerBound ? '当前账户已绑定' : '当前账户未绑定' }}</p>
          <t-alert v-if="webOwnerError" theme="error" role="alert">{{ webOwnerError }} <t-button variant="text" :disabled="webOwnerLoading" @click="loadWebOwner">重新读取</t-button></t-alert>
          <template v-if="authStore.hasRole('admin') && webOwnerBound !== null">
            <t-button v-if="!webOwnerBound" theme="primary" :loading="webOwnerLoading" :disabled="webOwnerLoading" @click="changeWebOwner(true)">绑定当前账户</t-button>
            <t-popconfirm v-else content="解绑后，本账户将失去通过此绑定查看该渠道生成文件的权限。确定解绑？"
              :confirm-btn="{ content: '确认解绑', theme: 'danger' }" :cancel-btn="{ content: $t('common.cancel') }"
              @confirm="changeWebOwner(false)">
              <t-button theme="danger" variant="outline" :loading="webOwnerLoading" :disabled="webOwnerLoading">解绑当前账户</t-button>
            </t-popconfirm>
          </template>
        </section>
      </div>

      <!-- Step 2: Connection -->
      <div v-else-if="wizardStep === 1" class="im-step-body">
        <section v-if="formData.platform === 'octo'" class="setting-drawer__section im-drawer__section">
          <h4 class="setting-drawer__section-title">Bot 连接</h4>
          <div class="drawer-form">
              <div class="form-item">
                <label class="form-label required">Octo 连接标识</label>
                <t-select v-model="formData.credentials.account_id" :loading="octoConnectionsLoading" placeholder="选择已配置的 Octo 连接" filterable @change="verifyOctoIdentity">
                  <t-option v-for="connection in octoConnections" :key="connection.account_id" :value="connection.account_id" :label="connection.account_id" />
                </t-select>
                <t-button variant="text" @click="showOctoConnection = true">新增或更新 Bot 连接</t-button>
                <t-button variant="text" :loading="octoIdentityLoading" :disabled="!formData.credentials.account_id" @click="verifyOctoIdentity">重新核验身份</t-button>
                <p class="form-desc">复用已保存的加密连接，无需重复填写 Token。添加连接后会自动选择。</p>
                <p class="form-desc">连接密钥更换后，重新启用此渠道以加载新连接。启用前确认同一 Bot 没有同时连接其他接收服务。</p>
              </div>
              <div class="form-item">
                <label class="form-label required">已核验的 Bot</label>
                <t-loading :loading="octoIdentityLoading"><t-input :value="octoIdentity ? `${octoIdentity.name || 'Octo Bot'} · ${octoIdentity.bot_uid}` : ''" readonly placeholder="选择连接后自动核验" /></t-loading>
                <p v-if="octoIdentityError" class="form-desc" role="alert">{{ octoIdentityError }}</p>
              </div>
          </div>
        </section>

        <section v-if="formData.platform === 'octo'" class="setting-drawer__section im-drawer__section">
          <h4 class="setting-drawer__section-title">连接自愈设置</h4>
          <div class="drawer-form">
            <div class="setting-row">
              <div class="setting-info">
                <label class="form-label">被踢后无限自动恢复</label>
                <p class="form-desc">服务端因其他端点占用断开（原因码 12）时，优先保证知识库在线并持续自动重连；真正的鉴权失败仍会停止。</p>
              </div>
              <t-switch v-model="formData.credentials.auto_recover_on_kick" size="small" />
            </div>
            <div class="form-item">
              <label class="form-label">自愈重连间隔（秒）</label>
              <t-input-number v-model="formData.credentials.kick_recover_interval_sec" :min="5" :max="300" :step="1"
                :disabled="!formData.credentials.auto_recover_on_kick" theme="normal" style="width: 160px" />
              <p class="form-desc">默认 15 秒（范围 5–300 秒）。保存后即时生效，不会中断当前在线连接。</p>
            </div>
          </div>
        </section>

        <section v-if="editingChannel && formData.platform === 'octo'" class="setting-drawer__section im-drawer__section">
          <div class="runtime-events-header">
            <h4 class="setting-drawer__section-title">连接异常与恢复记录</h4>
            <t-button variant="text" size="small" :loading="runtimeEventsLoading"
              @click="editingChannel && loadRuntimeEvents(editingChannel.id)">刷新记录</t-button>
          </div>
          <t-loading :loading="runtimeEventsLoading" size="small">
            <p v-if="!runtimeEvents.length" class="form-desc">暂无连接异常或自愈记录。</p>
            <div v-else class="runtime-events-list">
              <div v-for="ev in runtimeEvents" :key="ev.id" class="runtime-event-row">
                <div class="runtime-event-row__top">
                  <t-tag size="small" variant="light" :theme="runtimeEventMeta(ev.event_type).theme">
                    {{ runtimeEventMeta(ev.event_type).label }}
                  </t-tag>
                  <span class="runtime-event-row__time">{{ formatRuntimeEventTime(ev.created_at) }}</span>
                </div>
                <p class="runtime-event-row__msg">{{ ev.message || ev.reason_code || ev.event_type }}</p>
              </div>
            </div>
          </t-loading>
        </section>

        <section v-if="formData.platform !== 'wechat'" class="setting-drawer__section im-drawer__section">
          <h4 class="setting-drawer__section-title">{{ $t('agentEditor.im.sectionAccess') }}</h4>

          <div class="form-item">
            <label class="form-label required">{{ $t('agentEditor.im.mode') }}</label>
            <div class="option-chips">
              <button type="button" class="option-chip"
                :class="{ 'option-chip--active': formData.mode === 'websocket' }"
                :disabled="formData.platform === 'mattermost'"
                @click="formData.mode = 'websocket'">
                {{ formData.platform === 'dingtalk' ? 'Stream' : 'WebSocket' }}
              </button>
              <button v-if="formData.platform !== 'dingtalk' && formData.platform !== 'qqbot'" type="button" class="option-chip" :class="{ 'option-chip--active': formData.mode === 'webhook' }"
                :disabled="formData.platform === 'octo'"
                @click="formData.mode = 'webhook'">
                Webhook
              </button>
            </div>
            <p class="form-desc">
              {{ formData.platform === 'mattermost' ? $t('agentEditor.im.mattermostModeHint') :
                formData.platform === 'yunzhijia' ? $t('agentEditor.im.yunzhijiaModeHint') :
                  formData.platform === 'octo' ? '通过 WebSocket 连接，无需开放公网回调地址。' : $t('agentEditor.im.modeHint') }}
            </p>
          </div>

          <div class="form-item">
            <label class="form-label required">{{ $t('agentEditor.im.outputMode') }}</label>
            <div class="option-chips">
              <button type="button" class="option-chip"
                :class="{ 'option-chip--active': formData.output_mode === 'stream' }"
                :disabled="formData.platform === 'octo'"
                @click="formData.output_mode = 'stream'">
                {{ $t('agentEditor.im.outputStream') }}
              </button>
              <button type="button" class="option-chip"
                :class="{ 'option-chip--active': formData.output_mode === 'full' }"
                @click="formData.output_mode = 'full'">
                {{ $t('agentEditor.im.outputFull') }}
              </button>
            </div>
          </div>
        </section>

        <section class="setting-drawer__section im-drawer__section">
          <h4 class="setting-drawer__section-title">{{ $t('agentEditor.im.sectionSession') }}</h4>
          <div class="form-item">
            <label class="form-label required">{{ $t('agentEditor.im.sessionMode') }}</label>
            <div class="option-chips">
              <button type="button" class="option-chip"
                :class="{ 'option-chip--active': formData.session_mode === 'user' }"
                @click="formData.session_mode = 'user'">
                {{ $t('agentEditor.im.sessionModeUser') }}
              </button>
              <button type="button" class="option-chip"
                :class="{ 'option-chip--active': formData.session_mode === 'thread' }"
                :disabled="!platformSupportsThread(formData.platform)" @click="formData.session_mode = 'thread'">
                {{ $t('agentEditor.im.sessionModeThread') }}
              </button>
            </div>
            <p class="form-desc">{{ formData.platform === 'octo' ? '每位用户有独立对话，群和子区使用各自的知识库绑定。' : $t('agentEditor.im.sessionModeHint') }}</p>
          </div>

          <div class="form-item">
            <label class="form-label">{{ $t('agentEditor.im.replyLanguage') }}</label>
            <t-select v-model="formData.locale" :options="localeOptions" />
            <p class="form-desc">{{ $t('agentEditor.im.replyLanguageHint') }}</p>
          </div>
        </section>

        <section v-if="editingChannel && formData.mode === 'webhook'"
          class="setting-drawer__section im-drawer__section">
          <h4 class="setting-drawer__section-title">{{ $t('agentEditor.im.sectionCallback') }}</h4>
          <div class="form-item">
            <label class="form-label">{{ $t('agentEditor.im.callbackUrl') }}</label>
            <div class="callback-url-control">
              <t-input :model-value="getCallbackUrl(editingChannel)" readonly
                class="mono-text-input callback-url-input" />
              <t-button size="small" variant="text" :title="$t('common.copy')" @click="copyUrl(editingChannel)">
                <t-icon name="file-copy" />
              </t-button>
            </div>
          </div>
        </section>
      </div>

      <div v-else-if="wizardStep === 2" class="im-step-body">
        <OctoPermissionCheck v-if="quickOctoEdit && editingChannel && authStore.hasRole('admin')"
          :channel-id="editingChannel.id" :label="editingChannel.name + ' · 私聊'" />
        <OctoPrivateAccess v-if="formData.platform === 'octo' && authStore.hasRole('admin')" v-model="octoPrivateDraft" :knowledge-bases="octoKnowledgeBases"
          :preview="currentOctoPreview" :busy="octoPreviewLoading" @preview="reviewOctoPrivate" />
        <p v-else-if="formData.platform === 'octo'" class="form-desc">由工作区管理员管理私聊权限。</p>
        <section v-else class="setting-drawer__section im-drawer__section">
          <h4 class="setting-drawer__section-title">{{ $t('agentEditor.im.sectionKnowledge') }}</h4>
          <div class="form-item">
            <label class="form-label">{{ $t('agentEditor.im.fileKnowledgeBase') }}</label>
            <t-select v-model="formData.knowledge_base_id"
              :placeholder="$t('agentEditor.im.fileKnowledgeBasePlaceholder')" clearable filterable>
              <t-option v-for="kb in knowledgeBases" :key="kb.id" :value="kb.id" :label="kb.name" />
            </t-select>
            <p class="form-desc">{{ $t('agentEditor.im.fileKnowledgeBaseHint') }}</p>
          </div>
        </section>
      </div>

      <!-- Step 4: Credentials -->
      <div v-else-if="wizardStep === 3" class="im-step-body">
        <section class="setting-drawer__section im-drawer__section">
          <h4 class="setting-drawer__section-title">{{ $t('agentEditor.im.sectionCredentials') }}</h4>
          <p v-if="editingChannel && formData.platform !== 'octo' && editingChannel.credentials_configured" class="form-desc">
            凭据已保存，出于安全不再回显。留空的字段保持不变，填写后覆盖原值。
          </p>
          <div class="drawer-form">
            <!-- WeCom credentials -->
            <template v-if="formData.platform === 'octo'">
              <details class="octo-group-settings">
                <summary>群和子区 · 高级设置</summary>
                <p class="form-desc">这些能力只在群／子区权限允许时生效。私聊另有独立配置。</p>
              <div class="form-item">
                <label class="form-label">群聊提问 Bot UID 白名单</label>
                <t-tag-input v-model="formData.credentials.allowed_bot_uids" placeholder="可选；仍须属于对应群和子区" />
                <p class="form-desc">群聊和子区内，所有提问的 Bot 都必须在此名单中，包括 Octo 管理员 Bot。知识维护使用单独的授权。</p>
              </div>
              <div class="form-item">
                <label class="form-label">允许维护的测试 Bot UID（可选）</label>
                <t-tag-input v-model="formData.credentials.management_bot_uids" placeholder="默认不允许；必须同时在上方提问名单中" />
                <p class="form-desc">仅用于明确授权的 Bot 联调。平台无法核验 Bot 管理员字段时，此名单可授权已核验的 Bot 成员维护本区已授权资产，不授予工作区权限。正式使用可留空。</p>
              </div>
              <div class="setting-row">
                <div class="setting-info">
                  <label>发送生成的文件</label>
                  <p class="form-desc">允许向已授权的原会话发送智能体生成的文件；沙箱终端和技能权限需单独配置。</p>
                  <p v-if="formData.credentials.allow_generated_files" class="form-desc">
                    此渠道仍保留旧版 Markdown 发送权限；关闭通用文件发送不会关闭该权限。
                    <t-link theme="primary" @click="formData.credentials.allow_generated_files = false">关闭旧版权限</t-link>
                  </p>
                </div>
                <div class="setting-control">
                  <t-switch v-model="formData.credentials.allow_file_delivery" size="small" />
                </div>
              </div>
              <div class="setting-row">
                <div class="setting-info">
                  <label>沙箱终端</label>
                  <p class="form-desc">允许已授权会话在隔离沙箱中运行命令；不连接网络，不挂载宿主机文件。临时工作区仅在本次任务内保留。</p>
                </div>
                <div class="setting-control">
                  <t-switch v-model="formData.credentials.allow_sandbox_shell" size="small" />
                </div>
              </div>
              <div class="setting-row setting-row--last">
                <div class="setting-info">
                  <label>沙箱技能</label>
                  <p class="form-desc">允许使用已安装并授权给智能体的技能。技能和终端权限独立；须先为智能体配置相应沙箱及技能。</p>
                </div>
                <div class="setting-control">
                  <t-switch v-model="formData.credentials.allow_sandbox_skills" size="small" />
                </div>
              </div>
              </details>
            </template>
            <template v-if="formData.platform === 'wecom'">
              <div class="platform-link-hint">
                <a href="https://work.weixin.qq.com/" target="_blank" rel="noopener noreferrer" class="doc-link">
                  {{ $t('agentEditor.im.wecomConsole') }}
                  <t-icon name="link" class="link-icon" />
                </a>
                <span class="hint-text">{{ $t('agentEditor.im.consoleTip') }}</span>
              </div>
              <template v-if="formData.mode === 'websocket'">
                <div class="form-item">
                  <label class="form-label">Bot ID</label>
                  <t-input v-model="formData.credentials.bot_id" placeholder="Bot ID" />
                </div>
                <div class="form-item">
                  <label class="form-label">Bot Secret</label>
                  <t-input v-model="formData.credentials.bot_secret" type="password" placeholder="Bot Secret" />
                </div>
                <div class="form-item">
                  <label class="form-label">WebSocket Endpoint</label>
                  <t-input v-model="formData.credentials.ws_endpoint" placeholder="wss://openws.work.weixin.qq.com" />
                  <p class="form-desc">{{ $t('agentEditor.im.wecomWSEndpointHint') }}</p>
                </div>
              </template>
              <template v-else>
                <div class="form-item">
                  <label class="form-label">Corp ID</label>
                  <t-input v-model="formData.credentials.corp_id" placeholder="Corp ID" />
                </div>
                <div class="form-item">
                  <label class="form-label">Agent Secret</label>
                  <t-input v-model="formData.credentials.agent_secret" type="password" placeholder="Agent Secret" />
                </div>
                <div class="form-item">
                  <label class="form-label">Token</label>
                  <t-input v-model="formData.credentials.token" placeholder="Token" />
                </div>
                <div class="form-item">
                  <label class="form-label">EncodingAESKey</label>
                  <t-input v-model="formData.credentials.encoding_aes_key" placeholder="EncodingAESKey" />
                </div>
                <div class="form-item">
                  <label class="form-label">Corp Agent ID</label>
                  <t-input-number v-model="formData.credentials.corp_agent_id" placeholder="Corp Agent ID"
                    style="width: 100%;" />
                </div>
                <div class="form-item">
                  <label class="form-label">API Base URL</label>
                  <t-input v-model="formData.credentials.api_base_url" placeholder="https://qyapi.weixin.qq.com" />
                  <p class="form-desc">{{ $t('agentEditor.im.wecomAPIBaseURLHint') }}</p>
                </div>
              </template>
            </template>

            <!-- Feishu / Lark credentials — same fields, different open platform -->
            <template v-if="formData.platform === 'feishu' || formData.platform === 'lark'">
              <div class="platform-link-hint">
                <a :href="openPlatformConsole.url" target="_blank" rel="noopener noreferrer" class="doc-link">
                  {{ $t(openPlatformConsole.labelKey) }}
                  <t-icon name="link" class="link-icon" />
                </a>
                <span class="hint-text">{{ $t('agentEditor.im.consoleTip') }}</span>
              </div>
              <div class="form-item">
                <label class="form-label">App ID</label>
                <t-input v-model="formData.credentials.app_id" placeholder="App ID" />
              </div>
              <div class="form-item">
                <label class="form-label">App Secret</label>
                <t-input v-model="formData.credentials.app_secret" type="password" placeholder="App Secret" />
              </div>
              <div class="form-item">
                <label class="form-label">Base URL</label>
                <t-input v-model="formData.credentials.api_base_url" placeholder="https://open.feishu.cn" />
                <p class="form-desc">{{ $t('agentEditor.im.feishuAPIBaseURLHint') }}</p>
              </div>
              <template v-if="formData.mode === 'webhook'">
                <div class="form-item">
                  <label class="form-label">Verification Token</label>
                  <t-input v-model="formData.credentials.verification_token" placeholder="Verification Token" />
                </div>
                <div class="form-item">
                  <label class="form-label">Encrypt Key</label>
                  <t-input v-model="formData.credentials.encrypt_key" type="password" placeholder="Encrypt Key" />
                </div>
              </template>
            </template>

            <!-- Slack credentials -->
            <template v-if="formData.platform === 'slack'">
              <div class="platform-link-hint">
                <a href="https://api.slack.com/apps" target="_blank" rel="noopener noreferrer" class="doc-link">
                  {{ $t('agentEditor.im.slackConsole') }}
                  <t-icon name="link" class="link-icon" />
                </a>
                <span class="hint-text">{{ $t('agentEditor.im.consoleTip') }}</span>
              </div>
              <template v-if="formData.mode === 'websocket'">
                <div class="form-item">
                  <label class="form-label">App Token</label>
                  <t-input v-model="formData.credentials.app_token" type="password" placeholder="xapp-..." />
                </div>
                <div class="form-item">
                  <label class="form-label">Bot Token</label>
                  <t-input v-model="formData.credentials.bot_token" type="password" placeholder="xoxb-..." />
                </div>
              </template>
              <template v-else>
                <div class="form-item">
                  <label class="form-label">Bot Token</label>
                  <t-input v-model="formData.credentials.bot_token" type="password" placeholder="xoxb-..." />
                </div>
                <div class="form-item">
                  <label class="form-label">Signing Secret</label>
                  <t-input v-model="formData.credentials.signing_secret" type="password" placeholder="Signing Secret" />
                </div>
              </template>
            </template>

            <!-- Telegram credentials -->
            <template v-if="formData.platform === 'telegram'">
              <div class="platform-link-hint">
                <a href="https://t.me/BotFather" target="_blank" rel="noopener noreferrer" class="doc-link">
                  {{ $t('agentEditor.im.telegramConsole') }}
                  <t-icon name="link" class="link-icon" />
                </a>
                <span class="hint-text">{{ $t('agentEditor.im.consoleTip') }}</span>
              </div>
              <div class="form-item">
                <label class="form-label">Bot Token</label>
                <t-input v-model="formData.credentials.bot_token" type="password" placeholder="123456789:AABBccdd..." />
              </div>
              <template v-if="formData.mode === 'webhook'">
                <div class="form-item">
                  <label class="form-label">Secret Token</label>
                  <t-input v-model="formData.credentials.secret_token" type="password"
                    placeholder="Secret Token (optional)" />
                </div>
              </template>
            </template>

            <!-- DingTalk credentials -->
            <template v-if="formData.platform === 'dingtalk'">
              <div class="platform-link-hint">
                <a href="https://open.dingtalk.com/" target="_blank" rel="noopener noreferrer" class="doc-link">
                  {{ $t('agentEditor.im.dingtalkConsole') }}
                  <t-icon name="link" class="link-icon" />
                </a>
                <span class="hint-text">{{ $t('agentEditor.im.consoleTip') }}</span>
              </div>
              <div class="form-item">
                <label class="form-label">Client ID (AppKey)</label>
                <t-input v-model="formData.credentials.client_id" placeholder="Client ID / AppKey" />
              </div>
              <div class="form-item">
                <label class="form-label">Client Secret (AppSecret)</label>
                <t-input v-model="formData.credentials.client_secret" type="password"
                  placeholder="Client Secret / AppSecret" />
              </div>
              <div class="form-item">
                <label class="form-label">{{ $t('agentEditor.im.dingtalkCardTemplateId') }}</label>
                <t-input v-model="formData.credentials.card_template_id"
                  placeholder="xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx.schema" />
                <p class="form-desc">{{ $t('agentEditor.im.dingtalkCardTemplateIdHint') }}</p>
              </div>
            </template>

            <!-- QQBot credentials -->
            <template v-if="formData.platform === 'qqbot'">
              <div class="platform-link-hint">
                <a href="https://q.qq.com/" target="_blank" rel="noopener noreferrer" class="doc-link">
                  {{ $t('agentEditor.im.qqbotConsole') }}
                  <t-icon name="link" class="link-icon" />
                </a>
                <span class="hint-text">{{ $t('agentEditor.im.consoleTip') }}</span>
              </div>
              <div class="form-item">
                <label class="form-label">App ID</label>
                <t-input v-model="formData.credentials.app_id" placeholder="QQBot App ID" />
              </div>
              <div class="form-item">
                <label class="form-label">App Secret</label>
                <t-input v-model="formData.credentials.client_secret" type="password" placeholder="QQBot App Secret" />
              </div>
              <div class="form-item">
                <label class="form-label">API Base URL</label>
                <t-input v-model="formData.credentials.api_base_url" placeholder="https://api.sgroup.qq.com" />
                <p class="form-desc">{{ $t('agentEditor.im.qqbotAPIBaseURLHint') }}</p>
              </div>
              <div class="form-item">
                <label class="form-label">Gateway URL</label>
                <t-input v-model="formData.credentials.gateway_url" placeholder="wss://api.sgroup.qq.com/websocket/" />
                <p class="form-desc">{{ $t('agentEditor.im.qqbotGatewayURLHint') }}</p>
              </div>
            </template>

            <!-- Mattermost credentials -->
            <template v-if="formData.platform === 'mattermost'">
              <div class="platform-link-hint">
                <a href="https://developers.mattermost.com/integrate/webhooks/outgoing/" target="_blank"
                  rel="noopener noreferrer" class="doc-link">
                  {{ $t('agentEditor.im.mattermostConsole') }}
                  <t-icon name="link" class="link-icon" />
                </a>
                <span class="hint-text">{{ $t('agentEditor.im.consoleTip') }}</span>
              </div>
              <div class="form-item">
                <label class="form-label">Site URL</label>
                <t-input v-model="formData.credentials.site_url" placeholder="https://mattermost.example.com" />
              </div>
              <div class="form-item">
                <label class="form-label">Bot Token</label>
                <t-input v-model="formData.credentials.bot_token" type="password" placeholder="Bot Token" />
              </div>
              <div class="form-item">
                <label class="form-label">Outgoing Webhook Token</label>
                <t-input v-model="formData.credentials.outgoing_token" type="password"
                  placeholder="Token from Outgoing Webhook" />
              </div>
              <div class="form-item">
                <label class="form-label">Bot User ID</label>
                <t-input v-model="formData.credentials.bot_user_id" placeholder="Optional — filter bot self-messages" />
              </div>
              <div class="settings-group">
                <div class="setting-row setting-row--last">
                  <div class="setting-info">
                    <label>{{ $t('agentEditor.im.mattermostPostToMain') }}</label>
                    <p class="desc">{{ $t('agentEditor.im.mattermostPostToMainHint') }}</p>
                  </div>
                  <div class="setting-control">
                    <t-switch :value="!!formData.credentials.post_to_main" size="small"
                      @change="(v: boolean) => { formData.credentials.post_to_main = v }" />
                  </div>
                </div>
              </div>
            </template>

            <!-- Yunzhijia credentials -->
            <template v-if="formData.platform === 'yunzhijia'">
              <div class="form-item">
                <label class="form-label required">{{ $t('agentEditor.im.yunzhijiaSendMsgUrl') }}</label>
                <t-input v-model="formData.credentials.send_msg_url"
                  placeholder="https://www.yunzhijia.com/gateway/robot/webhook/send?yzjtype=0&yzjtoken=..." />
                <p class="form-desc">
                  {{ $t('agentEditor.im.yunzhijiaSendMsgUrlHint') }}
                  <a href="https://www.yunzhijia.com/opendocs/docs.html#/guide/im/robot" target="_blank"
                    rel="noopener noreferrer" class="doc-link">
                    {{ $t('agentEditor.im.yunzhijiaRobotDoc') }}
                  </a>
                </p>
              </div>
              <div class="form-item">
                <label class="form-label">{{ $t('agentEditor.im.yunzhijiaSecret') }}</label>
                <t-input v-model="formData.credentials.secret" type="password"
                  :placeholder="$t('agentEditor.im.yunzhijiaSecretPlaceholder')" />
                <p class="form-desc">{{ $t('agentEditor.im.yunzhijiaSecretHint') }}</p>
              </div>
              <div class="form-item">
                <label class="form-label">{{ $t('agentEditor.im.yunzhijiaAppId') }}</label>
                <t-input v-model="formData.credentials.app_id"
                  :placeholder="$t('agentEditor.im.yunzhijiaAppIdPlaceholder')" />
                <p class="form-desc">
                  {{ $t('agentEditor.im.yunzhijiaAppCredentialHint') }}
                  <a href="https://www.yunzhijia.com/developers/" target="_blank" rel="noopener noreferrer"
                    class="doc-link">
                    {{ $t('agentEditor.im.yunzhijiaImageDoc') }}
                  </a>
                </p>
              </div>
              <div class="form-item">
                <label class="form-label">{{ $t('agentEditor.im.yunzhijiaAppSecret') }}</label>
                <t-input v-model="formData.credentials.app_secret" type="password"
                  :placeholder="$t('agentEditor.im.yunzhijiaAppSecretPlaceholder')" />
              </div>
              <div class="form-item">
                <label class="form-label">{{ $t('agentEditor.im.yunzhijiaTimeout') }}</label>
                <t-input-number v-model="formData.credentials.timeout_seconds" placeholder="10" :min="1" :max="60"
                  style="width: 100%;" />
                <p class="form-desc">{{ $t('agentEditor.im.yunzhijiaTimeoutHint') }}</p>
              </div>
              <div class="form-item">
                <label class="form-label required">{{ $t('agentEditor.im.yunzhijiaAllowedHostSuffix') }}</label>
                <t-input v-model="formData.credentials.allowed_webhook_host_suffix" placeholder="yunzhijia.com" />
                <p class="form-desc">{{ $t('agentEditor.im.yunzhijiaAllowedHostSuffixHint') }}</p>
              </div>
            </template>

            <!-- WeChat credentials (QR code binding) -->
            <template v-if="formData.platform === 'wechat'">
              <p class="form-desc">{{ $t('agentEditor.im.wechatHint') }}</p>

              <!-- Already bound state -->
              <div v-if="wechatBound" class="wechat-bound-status">
                <t-icon name="check-circle-filled" class="bound-icon" />
                <span>{{ $t('agentEditor.im.wechatBindSuccess') }}</span>
                <t-button size="small" variant="outline" theme="default" @click="startWeChatBinding">
                  {{ $t('agentEditor.im.wechatRebind') }}
                </t-button>
              </div>

              <!-- QR code binding flow -->
              <div v-else class="wechat-qr-section">
                <!-- Initial state: show bind button -->
                <div v-if="!wechatQRImgUrl" class="wechat-bind-action">
                  <t-button theme="default" variant="outline" :loading="wechatLoading" @click="startWeChatBinding">
                    <template #icon><t-icon name="scan" /></template>
                    {{ $t('agentEditor.im.wechatScanBind') }}
                  </t-button>
                </div>

                <!-- QR code displayed -->
                <div v-else class="wechat-qr-display">
                  <div class="qr-container">
                    <img :src="wechatQRImgUrl" alt="WeChat QR Code" class="qr-image" />
                    <div v-if="wechatQRStatus === 'expired'" class="qr-expired-overlay" @click="startWeChatBinding">
                      <t-icon name="refresh" class="refresh-icon" />
                      <span>{{ $t('agentEditor.im.wechatQRExpired') }}</span>
                    </div>
                  </div>
                  <p class="qr-hint">
                    <template v-if="wechatQRStatus === 'scaned'">
                      {{ $t('agentEditor.im.wechatBinding') }}
                    </template>
                    <template v-else>
                      {{ $t('agentEditor.im.wechatScanning') }}
                    </template>
                  </p>
                </div>
              </div>
            </template>
          </div>
        </section>
      </div>
      <div v-else-if="canConfigureTeam && wizardStep === 4" class="im-step-body">
        <OctoChannelTeam v-if="octoTeamDraft" v-model="octoTeamDraft" :disabled="saving" />
        <t-alert v-else theme="warning">{{ t('channelTeam.unavailable') }}</t-alert>
      </div>
    </SettingDrawer>
    <OctoConnectionDialog v-model:visible="showOctoConnection" @saved="onOctoConnectionSaved" />
    <OctoChannelEvents v-model:visible="showOctoEvents" :channel-id="octoEventsChannel.id" :channel-name="octoEventsChannel.name" />
  </div>
</template>

<script setup lang="ts">
import { ref, onBeforeUnmount, onMounted, watch, computed } from 'vue';
import { imRuntimeDisplay } from './imRuntimeDisplay';
import { useI18n } from 'vue-i18n';
import { MessagePlugin } from 'tdesign-vue-next';
import { copyWithToast } from '@/utils/clipboard';
import { normalizeOptionalString } from '@/utils/optionalString';
import {
  listIMChannels, createIMChannel, updateIMChannel, deleteIMChannel, toggleIMChannel,
  getIMChannelWebOwner, bindIMChannelWebOwner, unbindIMChannelWebOwner,
  getWeChatQRCode, pollWeChatQRCodeStatus, listAllIMChannels, previewOctoPrivatePolicy,
  listIMChannelRuntimeEvents,
  type IMChannelOverview, type IMChannelRuntimeEvent, type CustomAgent, type OctoPrivatePolicy, type OctoPrivatePreview,
} from '@/api/agent';
import { useWebOwnerBinding } from '@/api/agent/webOwner';
import { useChatResourcesStore } from '@/stores/chatResources';
import type { IMChannel } from '@/api/agent';
import { useAuthStore } from '@/stores/auth';
import { listConnections as listOctoConnections, connectionIdentity, type OctoIdentity } from '@/api/octo';
import OctoConnectionDialog from '@/views/integrations/OctoConnectionDialog.vue';
import OctoPermissionCheck from '@/views/integrations/OctoPermissionCheck.vue';
import OctoChannelEvents from '@/views/integrations/OctoChannelEvents.vue';
import OctoPrivateAccess from '@/components/OctoPrivateAccess.vue';
import OctoChannelTeam from './OctoChannelTeam.vue';
import { channelTeamPatch, channelTeamPayload, readChannelTeam, type ChannelTeam } from './octoChannelTeam';
import SettingDrawer from '@/components/settings/SettingDrawer.vue';
import IntegrationsAgentFilter from '@/components/IntegrationsAgentFilter.vue';
import wecomLogo from '@/assets/img/im/wecom.svg';
import feishuLogo from '@/assets/img/im/feishu.svg';
import larkLogo from '@/assets/img/im/lark.svg';
import slackLogo from '@/assets/img/im/slack.svg';
import telegramLogo from '@/assets/img/im/telegram.svg';
import dingtalkLogo from '@/assets/img/im/dingtalk.svg';
import mattermostLogo from '@/assets/img/im/mattermost.svg';
import wechatLogo from '@/assets/img/im/wechat.svg';
import qqbotLogo from '@/assets/img/im/qqbot.png';
import yunzhijiaLogo from '@/assets/img/im/yunzhijia.svg';
import { getApiBaseUrl } from '@/utils/api-base'

type IMPlatform = IMChannel['platform'];
type IMLocale = NonNullable<IMChannel['locale']>;

const PLATFORM_LOGO: Record<string, string> = {
  wecom: wecomLogo,
  feishu: feishuLogo,
  lark: larkLogo,
  slack: slackLogo,
  telegram: telegramLogo,
  dingtalk: dingtalkLogo,
  mattermost: mattermostLogo,
  wechat: wechatLogo,
  qqbot: qqbotLogo,
  yunzhijia: yunzhijiaLogo,
};

const platformLogo = (platform: string): string => (platform ? PLATFORM_LOGO[platform] || '' : '');

const { t } = useI18n();
const authStore = useAuthStore();
// OctoWorkspace keys this panel by effective tenant. A late response must not
// reopen a drawer or trigger a follow-up request in the next workspace.
const tenantId = authStore.effectiveTenantId;
let disposed = false;
const currentWorkspace = () => !disposed && tenantId === authStore.effectiveTenantId;

const emit = defineEmits<{ scope: [account: string]; records: [channel: string] }>();
const filterAgentId = defineModel<string>('filterAgentId', { default: '' });

const agents = ref<CustomAgent[]>([]);
const agentOptions = computed(() =>
  agents.value.map((agent) => ({ label: agent.name, value: agent.id })),
);

const allChannels = ref<Array<IMChannel | IMChannelOverview>>([]);
const channels = computed(() => {
  const filter = filterAgentId.value?.trim();
  if (!filter) return allChannels.value;
  return allChannels.value.filter((channel) => channel.agent_id === filter);
});
const loading = ref(false);
const loadError = ref('');
let runtimeRefreshTimer: ReturnType<typeof setInterval> | undefined;
let channelLoadVersion = 0;
let channelEditVersion = 0;
const saving = ref(false);
const showCreateDialog = ref(false);
const editingChannel = ref<IMChannel | null>(null);
const { bound: webOwnerBound, loading: webOwnerLoading, error: webOwnerError,
  reset: resetWebOwner, load: readWebOwner, change: setWebOwner } = useWebOwnerBinding({
  get: getIMChannelWebOwner, bind: bindIMChannelWebOwner, unbind: unbindIMChannelWebOwner,
});
function loadWebOwner() {
  if (showCreateDialog.value && editingChannel.value?.platform === 'octo') void readWebOwner(editingChannel.value.id);
}
async function changeWebOwner(desired: boolean) {
  if (!showCreateDialog.value || !authStore.hasRole('admin') || editingChannel.value?.platform !== 'octo') return;
  if (await setWebOwner(editingChannel.value.id, desired)) MessagePlugin.success(desired ? '当前账户绑定成功' : '当前账户已解绑');
}
watch(() => [showCreateDialog.value, editingChannel.value?.id, editingChannel.value?.platform], () => {
  resetWebOwner();
  loadWebOwner();
}, { flush: 'sync' });
const editingEnabled = ref(true);
const wizardStep = ref(0);
const channelNameTouched = ref(false);
const octoConnections = ref<Array<{ account_id: string }>>([]);
const octoConnectionsLoading = ref(false);
const showOctoConnection = ref(false), octoIdentityLoading = ref(false), octoIdentityError = ref('');
const octoIdentity = ref<OctoIdentity | null>(null);
const showOctoEvents=ref(false),octoEventsChannel=ref({id:'',name:''});
const runtimeEvents = ref<IMChannelRuntimeEvent[]>([]);
const runtimeEventsLoading = ref(false);
let runtimeEventsVersion = 0;
let octoIdentityVersion = 0;

async function loadRuntimeEvents(channelId: string) {
  const version = ++runtimeEventsVersion;
  runtimeEventsLoading.value = true;
  try {
    const res = await listIMChannelRuntimeEvents(channelId);
    if (version === runtimeEventsVersion) {
      runtimeEvents.value = Array.isArray(res?.data) ? res.data : [];
    }
  } catch {
    // Keep any snapshot events loaded from channel runtime_status.
  } finally {
    if (version === runtimeEventsVersion) runtimeEventsLoading.value = false;
  }
}

function runtimeEventMeta(eventType: string): { label: string; theme: 'success' | 'warning' | 'danger' | 'default' } {
  switch (eventType) {
    case 'recovered':
      return { label: '已恢复', theme: 'success' };
    case 'kicked':
      return { label: '被踢断开', theme: 'warning' };
    case 'disconnected':
      return { label: '连接中断', theme: 'warning' };
    case 'auth_failed':
      return { label: '鉴权失败', theme: 'danger' };
    case 'stopped':
      return { label: '已停止', theme: 'danger' };
    default:
      return { label: eventType, theme: 'default' };
  }
}

function formatRuntimeEventTime(value?: string) {
  if (!value) return '';
  const d = new Date(value);
  if (Number.isNaN(d.getTime())) return value;
  const pad = (n: number) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}`;
}
function readOctoPrivate(credentials: Record<string, any>, fallback = '', fresh = false): OctoPrivatePolicy {
  const tools = credentials.dm_tools || credentials;
  return {
    mode: credentials.dm_access_mode || (fresh ? 'disabled' : 'allowlist'),
    allowed_uids: [...(credentials.dm_allowlist_uids || credentials.allowed_dm_uids || [])],
    blocked_uids: [...(credentials.blocked_dm_uids || [])],
    knowledge_base_ids: [...(credentials.dm_knowledge_base_ids || (fallback ? [fallback] : []))],
    tools: {
      allow_file_delivery: tools.allow_file_delivery === true,
      allow_sandbox_shell: tools.allow_sandbox_shell === true,
      allow_sandbox_skills: tools.allow_sandbox_skills === true,
      allow_generated_files: tools.allow_generated_files === true,
    },
  };
}
const octoPrivateDraft = ref(readOctoPrivate({}, '', true));
const octoDraftSignature = () => JSON.stringify([
  formData.value.credentials.account_id, formData.value.credentials.bot_uid, octoPrivateDraft.value,
]);
const octoPrivateBaseline = ref('');
const octoPrivateChanged = computed(() => {
  const config = formData.value.credentials;
  return !editingChannel.value || octoDraftSignature() !== octoPrivateBaseline.value ||
    (!config.dm_tools && JSON.stringify(readOctoPrivate(config).tools) !== JSON.stringify(octoPrivateDraft.value.tools));
});
const octoPreview = ref<{ key: string; result: OctoPrivatePreview }>();
const octoPreviewLoading = ref(false);
let octoPreviewVersion = 0;
const currentOctoPreview = computed(() =>
  octoPreview.value?.key === octoDraftSignature() ? octoPreview.value.result : undefined,
);
const quickOctoEdit = computed(() => !!editingChannel.value && formData.value.platform === 'octo');

function privateAccessSummary(summary: NonNullable<IMChannelOverview['private_access']>) {
  const audience = summary.mode === 'disabled' ? '关闭私聊'
    : summary.mode === 'creator_only' ? '仅创建者'
    : summary.mode === 'creator_and_friends' ? '创建者和 Bot 好友'
    : summary.allowed ? `白名单 ${summary.allowed} 个` : '白名单为空';
  return `${audience} · 黑名单 ${summary.blocked} 个 · ${summary.knowledge} 个私聊知识库`;
}

function octoDraftCredentials() {
  const draft = octoPrivateDraft.value;
  return {
    ...formData.value.credentials, dm_access_mode: draft.mode,
    allowed_dm_uids: [], dm_allowlist_uids: draft.allowed_uids, blocked_dm_uids: draft.blocked_uids,
    dm_knowledge_base_ids: draft.knowledge_base_ids, dm_tools: draft.tools,
  };
}

async function reviewOctoPrivate(uid = '') {
  const key = octoDraftSignature(), version = ++octoPreviewVersion;
  octoPreview.value = undefined;
  octoPreviewLoading.value = false;
  if (!formData.value.credentials.account_id || !formData.value.credentials.bot_uid || octoIdentityLoading.value) {
    MessagePlugin.warning('请先在「连接设置」选择并核验 Bot。');
    return;
  }
  octoPreviewLoading.value = true;
  try {
    const res = await previewOctoPrivatePolicy({
      channel_id: editingChannel.value?.id, test_uid: uid || undefined,
      credentials: octoDraftCredentials(),
    });
    if (version === octoPreviewVersion && key === octoDraftSignature()) octoPreview.value = { key, result: res.data };
  } catch {
    if (version === octoPreviewVersion) MessagePlugin.error('无法预览权限，请核对连接后重试。');
  } finally {
    if (version === octoPreviewVersion) octoPreviewLoading.value = false;
  }
}
async function verifyOctoIdentity() {
  const account = String(formData.value.credentials.account_id || ''), version = ++octoIdentityVersion;
  const stored = editingChannel.value?.public_config;
  const savedUID = stored?.account_id === account ? stored?.bot_uid : '';
  octoIdentity.value = savedUID ? { bot_uid: savedUID, name: formData.value.name } : null;
  octoIdentityError.value = ''; formData.value.credentials.bot_uid = savedUID || '';
  if (!account) return;
  octoIdentityLoading.value = true;
  try { const result = await connectionIdentity(account); if (version === octoIdentityVersion) { octoIdentity.value = result.data; formData.value.credentials.bot_uid = result.data.bot_uid; } }
  catch { if (version === octoIdentityVersion) octoIdentityError.value = '无法核验 Bot 身份，请检查连接凭据并重试。'; }
  finally { if (version === octoIdentityVersion) octoIdentityLoading.value = false; }
}
async function onOctoConnectionSaved(account: string, identity: OctoIdentity) {
  if (!currentWorkspace()) return;
  const version = ++octoIdentityVersion;
  octoIdentity.value = identity; octoIdentityError.value = '';
  formData.value.credentials.account_id = account; formData.value.credentials.bot_uid = identity.bot_uid;
  const result = await listOctoConnections();
  if (version === octoIdentityVersion && currentWorkspace()) octoConnections.value = result.data || [];
}

const canConfigureTeam = computed(() => formData.value.platform === 'octo' && authStore.hasRole('admin'));
const octoTeamDraft = ref<ChannelTeam | null>(null);
const octoFormSignature = () => JSON.stringify([formData.value, editingEnabled.value]);
let octoFormBaseline = '';

const stepTitles = computed(() => [
  t('agentEditor.im.stepBasic'),
  t('agentEditor.im.stepConnection'),
  formData.value.platform === 'octo' ? '私聊权限' : t('agentEditor.im.stepKnowledge'),
  formData.value.platform === 'octo' ? '群与子区' : t('agentEditor.im.stepCredentials'),
  ...(canConfigureTeam.value ? [t('channelTeam.tab')] : []),
]);

const drawerStepDescription = computed(() => stepTitles.value[wizardStep.value] ?? '');

const drawerConfirmText = computed(() => {
  if (formData.value.platform === 'octo' && wizardStep.value === 2 &&
      octoPrivateChanged.value && !currentOctoPreview.value?.token) return quickOctoEdit.value ? '先预览再保存' : '先预览再继续';
  return !quickOctoEdit.value && wizardStep.value < stepTitles.value.length - 1 ? t('common.next') : t('common.save');
});

const platformOptions = computed(() => ([
  { value: 'octo' as IMPlatform, label: 'Octo', logo: '' },
  { value: 'wecom' as IMPlatform, label: t('agentEditor.im.wecom'), logo: wecomLogo },
  { value: 'feishu' as IMPlatform, label: t('agentEditor.im.feishu'), logo: feishuLogo },
  { value: 'lark' as IMPlatform, label: t('agentEditor.im.lark'), logo: larkLogo },
  { value: 'slack' as IMPlatform, label: t('agentEditor.im.slack'), logo: slackLogo },
  { value: 'telegram' as IMPlatform, label: t('agentEditor.im.telegram'), logo: telegramLogo },
  { value: 'dingtalk' as IMPlatform, label: t('agentEditor.im.dingtalk'), logo: dingtalkLogo },
  { value: 'mattermost' as IMPlatform, label: t('agentEditor.im.mattermost'), logo: mattermostLogo },
  { value: 'wechat' as IMPlatform, label: t('agentEditor.im.wechat'), logo: wechatLogo },
  { value: 'qqbot' as IMPlatform, label: t('agentEditor.im.qqbot'), logo: qqbotLogo },
  { value: 'yunzhijia' as IMPlatform, label: t('agentEditor.im.yunzhijia'), logo: yunzhijiaLogo },
]));

const localeOptions = computed(() => ([
  { value: '' as IMLocale, label: t('agentEditor.im.replyLanguageDefault') },
  { value: 'zh-CN' as IMLocale, label: '简体中文' },
  { value: 'zh-TW' as IMLocale, label: '繁體中文' },
  { value: 'en-US' as IMLocale, label: 'English' },
  { value: 'ja-JP' as IMLocale, label: '日本語' },
  { value: 'ko-KR' as IMLocale, label: '한국어' },
  { value: 'ru-RU' as IMLocale, label: 'Русский' },
]));

// Feishu and Lark are the same product on separate clouds, so each has its own
// open platform console. Bots must be created on the one matching the channel.
const openPlatformConsole = computed(() =>
  formData.value.platform === 'lark'
    ? { url: 'https://open.larksuite.com/', labelKey: 'agentEditor.im.larkConsole' }
    : { url: 'https://open.feishu.cn/', labelKey: 'agentEditor.im.feishuConsole' },
);

const drawerTitle = computed(() => {
  if (editingChannel.value) {
    return formData.value.name?.trim() || t('agentEditor.im.unnamed');
  }
  return t('agentEditor.im.addChannel');
});

function validateWizardStep(step: number): boolean {
  if (step === 0 && !formData.value.target_agent_id) {
    MessagePlugin.warning(t('integrations.selectAgentHint'));
    return false;
  }
  return true;
}

function prevWizardStep() {
  if (wizardStep.value > 0) wizardStep.value -= 1;
}

async function handleDrawerConfirm() {
  if (!authStore.hasRole('admin')) return;
  if (!quickOctoEdit.value && wizardStep.value < stepTitles.value.length - 1) {
    if (!validateWizardStep(wizardStep.value)) return;
    if (formData.value.platform === 'octo' && wizardStep.value === 2 && !currentOctoPreview.value?.token) {
      await reviewOctoPrivate();
      return;
    }
    wizardStep.value += 1;
    return;
  }
  await handleSave();
}

// Knowledge base options for file-to-KB feature
const knowledgeBases = ref<{ id: string; name: string; tenant_id?: number }[]>([]);
const octoKnowledgeBases = computed(() => knowledgeBases.value.filter(kb =>
  !kb.tenant_id || Number(kb.tenant_id) === Number(tenantId),
));

// WeChat QR code binding state
const wechatQRContent = ref('');  // raw text to encode as QR code
const wechatQRImgUrl = ref('');   // generated QR image URL
const wechatQRCode = ref('');     // opaque token for polling status
const wechatQRStatus = ref<string>('');
const wechatLoading = ref(false);
let wechatPollActive = false;
let wechatPollTimer: ReturnType<typeof setTimeout> | null = null;

const defaultCredentials = (): Record<string, any> => ({});

const formData = ref({
  target_agent_id: '',
  platform: 'wecom' as IMPlatform,
  name: '',
  mode: 'websocket' as 'webhook' | 'websocket' | 'longpoll',
  output_mode: 'stream' as 'stream' | 'full',
  locale: '' as IMLocale,
  session_mode: 'user' as 'user' | 'thread',
  knowledge_base_id: '',
  credentials: defaultCredentials(),
});

const channelMenuOptions = (channel: IMChannel | IMChannelOverview) => ([
  {
    content: channel.enabled ? t('common.off') : t('common.on'),
    value: 'toggle',
  },
  ...(channel.platform === 'octo' ? [{content:'消息处理记录',value:'events'}] : []),
]);

function handleChannelMenuClick(
  data: { value?: string },
  channel: IMChannel | IMChannelOverview,
) {
  if (data.value === 'toggle') {
    void handleToggle(channel);
  } else if (data.value === 'events' && channel.platform === 'octo') {
    octoEventsChannel.value={id:channel.id,name:channel.name};showOctoEvents.value=true;
  }
}

function agentDisplayName(channel: IMChannel | IMChannelOverview): string {
  return agentForChannel(channel)?.name || '';
}

function agentForChannel(channel: IMChannel | IMChannelOverview): CustomAgent | undefined {
  const found = agents.value.find((agent) => agent.id === channel.agent_id);
  if (found) return found;
  const overviewName = (channel as IMChannelOverview).agent_name;
  if (!overviewName) return undefined;
  return {
    id: channel.agent_id,
    name: overviewName,
    is_builtin: false,
    config: {},
  };
}

function platformLabel(platform: string): string {
	if (platform === 'octo') return 'Octo';
  const key = `agentEditor.im.${platform}`;
  return t(key);
}

function defaultChannelName(platform: string = formData.value.platform): string {
  return platformLabel(platform);
}

function resolvedChannelName(): string {
  return formData.value.name.trim() || defaultChannelName();
}

function platformSupportsThread(platform: string): boolean {
  return ['slack', 'mattermost', 'feishu', 'lark', 'telegram', 'yunzhijia'].includes(platform);
}

watch(
  () => formData.value.platform,
  (p) => {
    if (p === 'dingtalk' || p === 'qqbot') formData.value.mode = 'websocket';
    if (p === 'mattermost') {
      formData.value.mode = 'webhook';
      if (typeof formData.value.credentials.post_to_main !== 'boolean') {
        formData.value.credentials.post_to_main = false;
      }
    }
    if (!platformSupportsThread(p)) {
      formData.value.session_mode = 'user';
    }
  },
);
// Whether WeChat credentials are already bound
const wechatBound = computed(() => {
  return formData.value.platform === 'wechat' &&
    formData.value.credentials.bot_token &&
    formData.value.credentials.ilink_bot_id;
});


watch(() => [formData.value.platform, showCreateDialog.value], async ([platform, visible]) => {
  if (platform !== 'octo' || !visible) { octoIdentityVersion++; return; }
  const identityVersion = octoIdentityVersion;
  octoConnectionsLoading.value = true;
  try { const result = await listOctoConnections(); if (identityVersion === octoIdentityVersion) octoConnections.value = result.data || []; }
  catch { if (identityVersion === octoIdentityVersion) { octoConnections.value = []; MessagePlugin.warning('暂时无法加载 Octo 连接，请稍后重试。'); } }
  finally { if (identityVersion === octoIdentityVersion) octoConnectionsLoading.value = false; }
  if (identityVersion === octoIdentityVersion && !editingChannel.value && formData.value.credentials.account_id
    && showCreateDialog.value && formData.value.platform === 'octo') await verifyOctoIdentity();
});

function onPlatformChange(val: string | number | boolean) {
  if (editingChannel.value) return;
  formData.value.credentials = defaultCredentials();
  octoTeamDraft.value = val === 'octo' && authStore.hasRole('admin') ? readChannelTeam() : null;
  stopWeChatPolling();
  wechatQRContent.value = '';
  wechatQRImgUrl.value = '';
  wechatQRCode.value = '';
  wechatQRStatus.value = '';
  // WeChat uses fixed mode/output
  if (val === 'octo') {
    octoPrivateDraft.value = readOctoPrivate({}, '', true);
    editingEnabled.value = false;
    formData.value.mode = 'websocket';
    formData.value.output_mode = 'full';
    formData.value.session_mode = 'user';
    formData.value.credentials = { account_id: '', bot_uid: '', allowed_dm_uids: [], allowed_bot_uids: [], management_bot_uids: [], dm_knowledge_base_ids: [], allow_file_delivery: false, allow_sandbox_shell: false, allow_sandbox_skills: false, auto_recover_on_kick: true, kick_recover_interval_sec: 15 };
  } else if (val === 'wechat') {
    editingEnabled.value = true;
    formData.value.mode = 'longpoll';
    formData.value.output_mode = 'full';
  } else if (val === 'mattermost' || val === 'yunzhijia') {
    formData.value.mode = 'webhook';
    formData.value.output_mode = 'stream';
    if (val === 'yunzhijia') {
      formData.value.credentials = {
        timeout_seconds: 10,
        allowed_webhook_host_suffix: 'yunzhijia.com',
      };
    }
  } else {
    formData.value.mode = 'websocket';
    formData.value.output_mode = 'stream';
  }
  if (!channelNameTouched.value) {
    formData.value.name = defaultChannelName(String(val));
  }
}

function normalizeYunzhijiaCredentials() {
  if (formData.value.platform !== 'yunzhijia') return;
  if (!formData.value.credentials.allowed_webhook_host_suffix) {
    formData.value.credentials.allowed_webhook_host_suffix = 'yunzhijia.com';
  }
  if (!formData.value.credentials.timeout_seconds) {
    formData.value.credentials.timeout_seconds = 10;
  }
}

async function startWeChatBinding() {
  stopWeChatPolling();
  const editVersion = channelEditVersion;
  wechatLoading.value = true;
  wechatQRContent.value = '';
  wechatQRImgUrl.value = '';
  wechatQRStatus.value = '';

  try {
    const res = await getWeChatQRCode();
    if (editVersion !== channelEditVersion || !currentWorkspace()) return;
    // qrcode_url is the text content to encode as QR code (e.g. a weixin:// URL)
    wechatQRContent.value = res.data.qrcode_url;
    wechatQRCode.value = res.data.qrcode;
    wechatQRStatus.value = 'wait';

    // Generate QR code image via public API (no extra npm dependency needed)
    wechatQRImgUrl.value = `https://api.qrserver.com/v1/create-qr-code/?size=200x200&data=${encodeURIComponent(res.data.qrcode_url)}`;

    // Start long-polling for scan status
    startStatusPolling();
  } catch (e: any) {
    if (editVersion === channelEditVersion && currentWorkspace()) MessagePlugin.error(e?.message || 'Failed to generate QR code');
  } finally {
    wechatLoading.value = false;
  }
}

function startStatusPolling() {
  wechatPollActive = true;
  pollOnce();
}

async function pollOnce() {
  if (!wechatPollActive) return;
  try {
    const statusRes = await pollWeChatQRCodeStatus(wechatQRCode.value);
    if (!wechatPollActive) return;
    wechatQRStatus.value = statusRes.data.status;

    if (statusRes.data.status === 'confirmed' && statusRes.data.credentials) {
      formData.value.credentials = {
        bot_token: statusRes.data.credentials.bot_token,
        ilink_bot_id: statusRes.data.credentials.ilink_bot_id,
        ilink_user_id: statusRes.data.credentials.ilink_user_id,
      };
      stopWeChatPolling();
      wechatQRContent.value = '';
      wechatQRImgUrl.value = '';
      MessagePlugin.success(t('agentEditor.im.wechatBindSuccess'));
      return;
    }
    if (statusRes.data.status === 'expired') {
      stopWeChatPolling();
      return;
    }
  } catch {
    // transient error
  }
  // Schedule next poll with a short delay (the backend already long-polled ~35s)
  if (wechatPollActive) {
    wechatPollTimer = setTimeout(pollOnce, 500);
  }
}

function stopWeChatPolling() {
  wechatPollActive = false;
  if (wechatPollTimer) {
    clearTimeout(wechatPollTimer);
    wechatPollTimer = null;
  }
}

async function loadChannels(quiet = false) {
  if (!currentWorkspace() || (quiet && loading.value)) return;
  const requestVersion = ++channelLoadVersion;
  if (!quiet) loading.value = true;
  try {
    const chatResources = useChatResourcesStore();
    const [channelRes] = await Promise.all([
      listAllIMChannels(),
      chatResources.ensureAgents(),
      chatResources.ensureKnowledgeBases(),
    ]);
    if (requestVersion !== channelLoadVersion || !currentWorkspace()) return;
    loadError.value = '';
    allChannels.value = channelRes.data || [];
    agents.value = chatResources.agents as CustomAgent[];
    knowledgeBases.value = chatResources.rawKnowledgeBases.map((kb: any) => ({
      id: kb.id, name: kb.name, tenant_id: kb.tenant_id,
    }));
  } catch {
    if (requestVersion === channelLoadVersion) loadError.value = allChannels.value.length ? '状态刷新失败，当前保留上次读取的结果。请重试。' : '渠道读取失败，请重试；这不表示没有配置 Bot。';
  } finally {
    if (requestVersion === channelLoadVersion) loading.value = false;
  }
}

function getCallbackUrl(channel: IMChannel): string {
  // Webhook URLs must carry the SPA base prefix on subpath deployments.
  return `${window.location.origin}${getApiBaseUrl()}/api/v1/im/callback/${channel.id}`;
}

async function copyUrl(channel: IMChannel) {
  await copyWithToast(getCallbackUrl(channel), 'common.copySuccess');
}

function openCreate() {
  resetForm();
  if (filterAgentId.value) {
    formData.value.target_agent_id = filterAgentId.value;
  }
  showCreateDialog.value = true;
}

async function showServiceAreas(channel: IMChannel | IMChannelOverview) {
  if (channel.platform !== 'octo' || !currentWorkspace() || !authStore.hasRole('admin')) return;
  const version = ++channelEditVersion;
  try {
    const { data } = await listIMChannels(channel.agent_id);
    if (version !== channelEditVersion || !currentWorkspace() || !authStore.hasRole('admin')) return;
    const match = data.find(c => c.id === channel.id && c.platform === 'octo' && c.agent_id === channel.agent_id);
    const account = match?.public_config?.account_id;
    if (typeof account !== 'string' || !account.trim()) throw new Error();
    emit('scope', account);
  } catch {
    if (version === channelEditVersion && currentWorkspace()) MessagePlugin.error('未能定位服务范围，请核对连接。');
  }
}

function openDrawer(channel: IMChannel | IMChannelOverview) {
  void editChannel(channel);
}

async function editChannel(channel: IMChannel | IMChannelOverview) {
  if (!currentWorkspace()) return;
  const editVersion = ++channelEditVersion;
  wizardStep.value = 0;
  let fullChannel: IMChannel | null = null;
  if (!('credentials' in channel)) {
    try {
      const res = await listIMChannels(channel.agent_id);
      fullChannel = (res.data || []).find((item) => item.id === channel.id) || null;
    } catch {
      fullChannel = null;
    }
  } else {
    fullChannel = channel as IMChannel;
  }
  if (editVersion !== channelEditVersion || !currentWorkspace()) return;
  if (!fullChannel) {
    MessagePlugin.error(t('common.operationFailed'));
    return;
  }
  // A response requested before the operator lost admin access may still carry a public config.
  if (fullChannel.platform === 'octo' && !authStore.hasRole('admin')) {
    fullChannel = { ...fullChannel, public_config: undefined };
  }
  editingChannel.value = fullChannel;
  editingEnabled.value = fullChannel.enabled;
  channelNameTouched.value = true;
  formData.value = {
    target_agent_id: fullChannel.agent_id,
    platform: fullChannel.platform,
    name: fullChannel.name,
    mode: fullChannel.mode,
    output_mode: fullChannel.output_mode,
    locale: fullChannel.locale || '',
    session_mode: fullChannel.session_mode || 'user',
    knowledge_base_id: fullChannel.knowledge_base_id || '',
    credentials: { ...(fullChannel.platform === 'octo' ? fullChannel.public_config : fullChannel.credentials) },
  };
  if (fullChannel.platform === 'octo' && !Array.isArray(formData.value.credentials.dm_knowledge_base_ids)) {
    formData.value.credentials.dm_knowledge_base_ids = fullChannel.knowledge_base_id ? [fullChannel.knowledge_base_id] : [];
  }
  octoTeamDraft.value = canConfigureTeam.value ? readChannelTeam(fullChannel.public_config?.collaboration) : null;
  if (fullChannel.platform === 'octo') {
    // Keep the private-access preview independent from the collaboration draft.
    delete formData.value.credentials.collaboration;
    if (typeof formData.value.credentials.auto_recover_on_kick !== 'boolean') {
      formData.value.credentials.auto_recover_on_kick = true;
    }
    if (typeof formData.value.credentials.kick_recover_interval_sec !== 'number' || !Number.isFinite(formData.value.credentials.kick_recover_interval_sec)) {
      formData.value.credentials.kick_recover_interval_sec = 15;
    }
    octoPrivateDraft.value = readOctoPrivate(formData.value.credentials, fullChannel.knowledge_base_id);
    octoPrivateBaseline.value = octoDraftSignature();
    octoFormBaseline = octoFormSignature();
    if (formData.value.credentials.bot_uid) {
      octoIdentity.value = { bot_uid: formData.value.credentials.bot_uid, name: fullChannel.name };
    }
    runtimeEvents.value = fullChannel.runtime_status?.recent_events || [];
    void loadRuntimeEvents(fullChannel.id);
    wizardStep.value = 2;
  }
  normalizeYunzhijiaCredentials();
  showCreateDialog.value = true;
}

function resetForm() {
  channelEditVersion++;
  octoTeamDraft.value = null;
  octoFormBaseline = '';
  octoIdentityVersion++; octoIdentity.value = null; octoIdentityError.value = ''; octoIdentityLoading.value = false; showOctoConnection.value = false;
  runtimeEventsVersion++; runtimeEvents.value = []; runtimeEventsLoading.value = false;
  octoPreviewVersion++; octoPreview.value = undefined; octoPreviewLoading.value = false; octoPrivateBaseline.value = '';
  octoPrivateDraft.value = readOctoPrivate({}, '', true);
  editingChannel.value = null;
  editingEnabled.value = true;
  wizardStep.value = 0;
  channelNameTouched.value = false;
  stopWeChatPolling();
  wechatQRContent.value = '';
  wechatQRImgUrl.value = '';
  wechatQRCode.value = '';
  wechatQRStatus.value = '';
  formData.value = {
    target_agent_id: filterAgentId.value || '',
    platform: 'wecom',
    name: defaultChannelName('wecom'),
    mode: 'websocket',
    output_mode: 'stream',
    locale: '',
    session_mode: 'user',
    knowledge_base_id: '',
    credentials: defaultCredentials(),
  };
}

watch(() => showCreateDialog.value && formData.value.platform === 'octo' ? authStore.hasRole('admin') : null,
  (admin, previous) => {
    if (admin !== null && previous !== null && admin !== previous) {
      showCreateDialog.value = false;
      resetForm();
    }
  }, { flush: 'sync' });

async function handleSave() {
  if (!authStore.hasRole('admin')) return;
  if (saving.value || !currentWorkspace()) return;
  const editVersion = channelEditVersion;
  saving.value = true;
  try {
    const otherSettingsUnchanged = canConfigureTeam.value && editingChannel.value && !octoPrivateChanged.value &&
      octoFormSignature() === octoFormBaseline;
    if (formData.value.platform === 'octo') {
      const config = formData.value.credentials;
      if (octoIdentityLoading.value || !String(config.account_id || '').trim() || !String(config.bot_uid || '').trim()) {
        wizardStep.value = 1;
        MessagePlugin.warning('请选择 Octo 连接并完成身份核验');
        return;
      }
      if (octoPrivateChanged.value && !currentOctoPreview.value?.token) {
        wizardStep.value = 2;
        await reviewOctoPrivate();
        return;
      }
      if ((formData.value.credentials.management_bot_uids || []).some((uid: string) => !(formData.value.credentials.allowed_bot_uids || []).includes(uid))) {
        MessagePlugin.warning('允许维护的测试 Bot 必须同时加入允许提问的 Bot 名单');
        return;
      }
      const rawInterval = Number(formData.value.credentials.kick_recover_interval_sec ?? 15);
      if (!Number.isInteger(rawInterval) || rawInterval < 5 || rawInterval > 300) {
        wizardStep.value = 1;
        MessagePlugin.warning('自愈重连间隔须为 5 到 300 之间的整数秒');
        return;
      }
      formData.value.credentials.auto_recover_on_kick = formData.value.credentials.auto_recover_on_kick !== false;
      formData.value.credentials.kick_recover_interval_sec = rawInterval;
      formData.value.mode = 'websocket';
      formData.value.session_mode = 'user';
      formData.value.output_mode = 'full';
    }
    const sendPrivate = formData.value.platform === 'octo' && octoPrivateChanged.value;
    const baseCredentials = sendPrivate ? octoDraftCredentials() : formData.value.credentials;
    const team = canConfigureTeam.value && octoTeamDraft.value ? channelTeamPayload(octoTeamDraft.value) : null;
    if (canConfigureTeam.value && octoTeamDraft.value && !team) {
      wizardStep.value = 4;
      MessagePlugin.warning(t('channelTeam.invalidLimits'));
      return;
    }
    const collaboration = team && editingChannel.value
      ? channelTeamPatch(team, editingChannel.value.public_config?.collaboration) : team;
    const credentials = collaboration ? { ...baseCredentials, collaboration } : baseCredentials;
    const preview = sendPrivate ? currentOctoPreview.value?.token : undefined;
    // For WeChat, validate that credentials are bound
    if (formData.value.platform === 'wechat' && !formData.value.credentials.bot_token) {
      MessagePlugin.warning(t('agentEditor.im.wechatScanBind'));
      return;
    }
    if (formData.value.platform === 'yunzhijia') {
      // normalize fills in the default allowed host suffix, so only the send URL
      // needs explicit validation here.
      normalizeYunzhijiaCredentials();
      if (!String(formData.value.credentials.send_msg_url || '').trim()) {
        MessagePlugin.warning(t('agentEditor.im.yunzhijiaSendMsgUrlRequired'));
        return;
      }
    }

    if (editingChannel.value) {
      // The collaboration-only patch leaves transport, permissions and enabled state untouched.
      await updateIMChannel(editingChannel.value.id, collaboration && otherSettingsUnchanged ? {
        credentials: { collaboration },
      } : {
        name: resolvedChannelName(),
        mode: formData.value.mode,
        output_mode: formData.value.output_mode,
        locale: formData.value.locale,
        session_mode: formData.value.session_mode,
        ...(formData.value.platform === 'octo' ? {} : {
          knowledge_base_id: normalizeOptionalString(formData.value.knowledge_base_id),
        }),
        credentials,
        private_preview: preview,
        enabled: editingEnabled.value,
        ...(formData.value.target_agent_id ? { agent_id: formData.value.target_agent_id } : {}),
      });
      if (editVersion !== channelEditVersion || !currentWorkspace()) return;
      MessagePlugin.success(t('common.updateSuccess'));
    } else {
      const targetAgentId = formData.value.target_agent_id;
      if (!targetAgentId) {
        MessagePlugin.warning(t('integrations.selectAgentHint'));
        return;
      }
      await createIMChannel(targetAgentId, {
        ...(formData.value.platform === 'octo' ? { enabled: editingEnabled.value } : {}),
        platform: formData.value.platform,
        name: resolvedChannelName(),
        mode: formData.value.mode,
        output_mode: formData.value.output_mode,
        locale: formData.value.locale,
        session_mode: formData.value.session_mode,
        ...(formData.value.platform === 'octo' ? {} : {
          knowledge_base_id: normalizeOptionalString(formData.value.knowledge_base_id),
        }),
        credentials,
        private_preview: preview,
      });
      if (editVersion !== channelEditVersion || !currentWorkspace()) return;
      MessagePlugin.success(t('common.createSuccess'));
    }
    showCreateDialog.value = false;
    resetForm();
    await loadChannels();
  } catch (e: any) {
    if (editVersion !== channelEditVersion || !currentWorkspace()) return;
    const msg = e?.message || (typeof e?.error === 'string' ? e.error : null) || t('common.operationFailed');
    if (formData.value.platform === 'octo' &&
      (e?.code === 'octo_private_preview_required' || /private policy changed/i.test(msg))) {
      wizardStep.value = 2;
      octoPreview.value = undefined;
      MessagePlugin.warning('配置已变化，请重新预览私聊权限后再保存。');
    } else {
      MessagePlugin.error(msg);
    }
  } finally {
    saving.value = false;
  }
}

async function handleToggle(channel: IMChannel | IMChannelOverview) {
  if (!currentWorkspace()) return;
  try {
    await toggleIMChannel(channel.id);
    await loadChannels();
  } catch (e: any) {
    if (currentWorkspace()) MessagePlugin.error(e?.message || t('common.operationFailed'));
  }
}

async function handleDelete(id: string) {
  if (!currentWorkspace()) return;
  try {
    await deleteIMChannel(id);
    if (!currentWorkspace()) return;
    MessagePlugin.success(t('common.deleteSuccess'));
    await loadChannels();
  } catch (e: any) {
    if (currentWorkspace()) MessagePlugin.error(e?.message || t('common.operationFailed'));
  }
}

onMounted(() => {
  loadChannels();
  runtimeRefreshTimer = setInterval(() => {
    if (document.visibilityState === 'visible' && !showCreateDialog.value) void loadChannels(true);
  }, 20000);
});

watch(filterAgentId, (id) => {
  if (!showCreateDialog.value && !editingChannel.value && id) {
    formData.value.target_agent_id = id;
  }
});

onBeforeUnmount(() => {
  disposed = true;
  resetWebOwner();
  runtimeEventsVersion++;
  octoPreviewVersion++;
  if (runtimeRefreshTimer) clearInterval(runtimeRefreshTimer);
  channelEditVersion++;
  channelLoadVersion++;
  octoIdentityVersion++;
  stopWeChatPolling();
});
</script>

<style scoped lang="less">
.channel-shortcuts { display: flex; gap: 12px; margin-top: 8px; flex-wrap: wrap; }
.channel-shortcuts button { border: 0; background: transparent; padding: 0; color: var(--td-brand-color); font: inherit; cursor: pointer; }
.channel-shortcuts button:hover { text-decoration: underline; }
@import './css/channel-panel-list.less';

.im-panel {
  display: flex;
  flex-direction: column;
}
.channel-runtime-notice{margin-bottom:16px}
.channel-runtime-message{font-size:12px;color:var(--td-text-color-secondary);line-height:1.5;margin:6px 0 0;overflow-wrap:anywhere}

.drawer-platform-icon {
  width: 16px;
  height: 16px;
  object-fit: contain;
}

.im-steps {
  display: flex;
  gap: 8px;
  margin-bottom: 16px;
  border-bottom: 1px solid var(--td-component-stroke);
  padding-bottom: 12px;
}

.im-step {
  display: flex;
  align-items: center;
  gap: 6px;
  flex: 1;
  min-width: 0;
  font-size: var(--app-text-sm);
  color: var(--td-text-color-placeholder);
}

.im-step-title {
  min-width: 0;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.im-steps--team {
  gap: 4px;
  flex-wrap: wrap;

  .im-step {
    flex: 1 1 auto;
    padding: 5px;
    border: 0;
    border-radius: var(--td-radius-medium);
    background: transparent;
    justify-content: center;
    color: var(--td-text-color-secondary);
  }

  button.im-step { cursor: pointer; }
  button.im-step:hover { background: var(--td-bg-color-container-hover); }
  .im-step.active { color: var(--td-brand-color); background: var(--td-brand-color-light); }
}

.im-step.active {
  color: var(--td-brand-color);
  font-weight: 500;
}

.im-step.done {
  color: var(--td-text-color-secondary);
  font-weight: 500;
}

.im-step-num {
  flex-shrink: 0;
  width: 20px;
  height: 20px;
  border-radius: 50%;
  display: flex;
  align-items: center;
  justify-content: center;
  font-size: var(--app-text-xs);
  font-weight: 600;
  border: 1px solid var(--td-component-stroke);
  color: var(--td-text-color-placeholder);
  background: transparent;
}

.im-step.active .im-step-num {
  background: var(--td-brand-color);
  color: #fff;
  border-color: var(--td-brand-color);
}

.im-step.done .im-step-num {
  background: var(--td-bg-color-secondarycontainer);
  color: var(--td-brand-color);
  border-color: var(--td-component-stroke);
}

.im-step-check {
  font-size: var(--app-text-sm);
}

.im-step-body {
  display: flex;
  flex-direction: column;
  gap: 0;
}

:deep(.im-drawer__section.setting-drawer__section) {
  gap: 10px;
  padding: 10px 0 14px;
}

.callback-url-control {
  display: flex;
  align-items: center;
  gap: 4px;
}

.callback-url-input {
  flex: 1;
  min-width: 0;
}

.mono-text-input :deep(input) {
  font-family: var(--app-font-family-mono, ui-monospace, SFMono-Regular, Menlo, monospace);
  font-size: var(--app-text-sm);
}

.drawer-form {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.form-item {
  margin-bottom: 0;
}

.form-label {
  display: block;
  margin-bottom: 6px;
  font-size: var(--app-text-md);
  font-weight: 500;
  color: var(--td-text-color-primary);
  line-height: 1.4;

  &--inline {
    margin-bottom: 0;
  }

  &.required::after {
    content: '*';
    color: var(--td-error-color);
    margin-left: 4px;
  }
}

.im-platform-select-prefix {
  width: 16px;
  height: 16px;
  object-fit: contain;
}

.im-platform-select-option {
  display: flex;
  align-items: center;
  gap: 8px;

  &__icon {
    width: 16px;
    height: 16px;
    object-fit: contain;
    flex-shrink: 0;
  }
}

.form-desc {
  margin: 4px 0 0;
  font-size: var(--app-text-sm);
  line-height: 1.45;
  color: var(--td-text-color-placeholder);

  .doc-link {
    margin-left: 4px;
    color: var(--td-brand-color);
  }
}

.option-chips {
  display: inline-flex;
  flex-wrap: wrap;
  gap: 4px;
  padding: 3px;
  border-radius: var(--app-radius-md);
  background: var(--td-bg-color-secondarycontainer);
}

.option-chip {
  border: none;
  background: transparent;
  color: var(--td-text-color-secondary);
  font: inherit;
  font-size: var(--app-text-sm);
  line-height: 1.3;
  padding: 5px 10px;
  border-radius: var(--app-radius-sm);
  cursor: pointer;
  transition: background var(--app-motion-fast) ease, color var(--app-motion-fast) ease, box-shadow var(--app-motion-fast) ease;
  white-space: nowrap;

  &:hover:not(:disabled) {
    color: var(--td-text-color-primary);
  }

  &:disabled {
    opacity: 0.45;
    cursor: not-allowed;
  }

  &--active {
    background: var(--td-bg-color-container);
    color: var(--td-brand-color);
    font-weight: 500;
    box-shadow: 0 1px 2px rgba(15, 23, 42, 0.08);
  }
}

.settings-group {
  display: flex;
  flex-direction: column;
  gap: 0;
}

.setting-row {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 12px;
  padding: 12px 0;
  border-bottom: 1px solid var(--td-component-stroke);

  &--last {
    border-bottom: none;
    padding-bottom: 0;
  }
}

.setting-info {
  flex: 1;
  min-width: 0;
  max-width: 72%;
  padding-right: 8px;

  label {
    display: block;
    margin: 0 0 4px;
    font-size: var(--app-text-md);
    font-weight: 500;
    color: var(--td-text-color-primary);
    line-height: 1.4;
  }

  .desc {
    margin: 0;
    font-size: var(--app-text-sm);
    line-height: 1.45;
    color: var(--td-text-color-placeholder);
  }
}

.setting-control {
  flex-shrink: 0;
  padding-top: 2px;
}

.platform-link-hint {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 6px;
  font-size: var(--app-text-sm);
  line-height: 1.4;
  color: var(--td-text-color-placeholder);

  .doc-link {
    white-space: nowrap;
  }

  .hint-text {
    color: var(--td-text-color-placeholder);
  }
}

// --- WeChat QR code binding ---
.wechat-bound-status {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 12px 16px;
  background: rgba(7, 193, 96, 0.06);
  border: 1px solid rgba(7, 193, 96, 0.2);
  border-radius: var(--app-radius-md);
  font-size: var(--app-text-base);
  color: var(--td-text-color-primary);

  .bound-icon {
    font-size: var(--app-text-2xl);
    color: #07c160;
  }
}

.wechat-qr-section {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 12px;
}

.wechat-bind-action {
  padding: 24px 0;
}

.wechat-qr-display {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 12px;
  padding: 16px 0;
}

.qr-container {
  position: relative;
  width: 200px;
  height: 200px;
  border: 1px solid var(--td-component-stroke);
  border-radius: var(--app-radius-md);
  overflow: hidden;
  // QR code images are always black-on-white; force white background
  // so the code remains scannable in dark mode.
  background: #fff;

  .qr-image {
    width: 100%;
    height: 100%;
    object-fit: contain;
  }
}

.qr-expired-overlay {
  position: absolute;
  top: 0;
  left: 0;
  right: 0;
  bottom: 0;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  gap: 8px;
  background: rgba(0, 0, 0, 0.6);
  color: #fff;
  cursor: pointer;
  font-size: var(--app-text-sm);

  .refresh-icon {
    font-size: var(--app-text-4xl);
  }
}

.qr-hint {
  font-size: var(--app-text-md);
  color: var(--td-text-color-secondary);
  text-align: center;
}

.channel-runtime-hint {
  margin: 4px 0 0;
  font-size: var(--app-text-xs);
  color: var(--td-text-color-secondary);
}

.channel-runtime-message--warn {
  color: var(--td-warning-color);
}

.runtime-events-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 8px;

  .setting-drawer__section-title {
    margin-bottom: 0;
  }
}

.runtime-events-list {
  display: flex;
  flex-direction: column;
  gap: 8px;
  max-height: 260px;
  overflow-y: auto;
}

.runtime-event-row {
  padding: 8px 10px;
  border-radius: var(--app-radius-sm);
  background: var(--td-bg-color-secondarycontainer);
  border: 1px solid var(--td-component-stroke);
}

.runtime-event-row__top {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 8px;
  margin-bottom: 4px;
}

.runtime-event-row__time {
  font-size: var(--app-text-xs);
  color: var(--td-text-color-placeholder);
  font-variant-numeric: tabular-nums;
}

.runtime-event-row__msg {
  margin: 0;
  font-size: var(--app-text-sm);
  color: var(--td-text-color-primary);
  line-height: 1.4;
}
</style>

<style lang="less">
.im-channel-drawer .setting-drawer__header-icon:has(.drawer-platform-icon) {
  background: var(--td-bg-color-container);
  box-shadow: inset 0 0 0 1px var(--td-component-stroke);
}

.im-channel-drawer .drawer-platform-icon {
  display: block;
  width: 20px;
  height: 20px;
  object-fit: contain;
}
</style>
