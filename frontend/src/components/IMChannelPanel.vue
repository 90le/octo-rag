<template>
  <div class="im-panel">
    <div class="channels-section">
      <div class="channels-header">
        <span class="channels-title">{{ $t('agentEditor.im.channelsTitle') }}</span>
        <IntegrationsAgentFilter v-model="filterAgentId" :agents="agents" />
        <span class="channels-count">{{ channels.length }}</span>
        <t-button variant="text" :loading="loading" @click="loadChannels()">{{ tr('refresh') }}</t-button>
      </div>
      <t-alert v-if="loadError" theme="error" class="channel-runtime-notice">{{ tr(loadError) }} <t-button variant="text" @click="loadChannels()">{{ $t('common.retry') }}</t-button></t-alert>

      <t-loading :loading="loading" size="small" class="channels-loading-wrap">
        <div v-if="!loading && channels.length === 0 && !authStore.hasRole('admin')" class="channels-empty">
          <t-empty :description="$t('agentEditor.im.empty')" />
        </div>

        <div v-else-if="!loading" class="channel-grid">
          <div v-for="channel in channels" :key="channel.id" :role="isSupportedPlatform(channel.platform) ? 'button' : undefined"
            :tabindex="isSupportedPlatform(channel.platform) ? 0 : undefined"
            @keydown.enter.self="openDrawer(channel)" @keydown.space.self.prevent="openDrawer(channel)"
            class="channel-card" :class="{ 'channel-card--clickable': isSupportedPlatform(channel.platform) }" @click="openDrawer(channel)">
            <div class="channel-card__badge" :class="`channel-card__badge--${channel.platform}`">
              <img v-if="platformLogo(channel.platform)" :src="platformLogo(channel.platform)"
                :alt="platformLabel(channel.platform)" class="channel-card__logo" />
              <t-icon v-else name="chat-message" size="22px" />
            </div>
            <div class="channel-card__body">
              <div class="channel-card__header">
                <h3 class="channel-card__title" :title="channel.name || $t('agentEditor.im.unnamed')">{{ channel.name || $t('agentEditor.im.unnamed') }}</h3>
                <t-tag v-if="channel.platform === 'octo' && channel.enabled" size="small" variant="light">{{ tr('enabled') }}</t-tag>
                <template v-if="!isSupportedPlatform(channel.platform)">
                  <span class="channel-platform">{{ platformLabel(channel.platform) }}</span>
                  <t-tag size="small" variant="light">{{ $t('agentEditor.im.retired') }}</t-tag>
                </template>
                <t-tag v-else-if="channel.platform !== 'octo' || !channel.enabled || runtimeDisplay(channel).theme !== 'default'" size="small" variant="light" :theme="runtimeDisplay(channel).theme">{{ runtimeDisplay(channel).label }}</t-tag>
              </div>
              <span v-if="agentDisplayName(channel)" class="channel-card__agent-name">
                {{ channel.platform === 'octo' ? tr('defaultAgent', { name: agentDisplayName(channel) }) : agentDisplayName(channel) }}
              </span>
              <span v-if="'private_access' in channel && channel.private_access" class="channel-card__agent-name">
                {{ privateAccessSummary(channel.private_access) }}
              </span>
              <p v-if="isSupportedPlatform(channel.platform) && channel.enabled && ['stopped','unavailable','reconnecting'].includes(channel.runtime_status?.state || '')" class="channel-runtime-message">{{ (channel.runtime_status && imRuntimeReason(channel.runtime_status, tr, locale)) || tr('checkConnection') }}</p>
              <p v-else-if="channel.enabled && (channel.runtime_status?.recent_kick_count || 0) >= 3" class="channel-runtime-message channel-runtime-message--warn">{{ tr('frequentKicks', { count: channel.runtime_status?.recent_kick_count ?? 0 }) }}</p>
              <p v-else-if="channel.enabled && channel.runtime_status?.state === 'online' && (channel.runtime_status?.recover_count_24h || 0) > 0" class="channel-runtime-hint">{{ tr('recoveries', { count: channel.runtime_status?.recover_count_24h ?? 0 }) }}</p>
              <div v-if="channel.platform === 'octo' && authStore.hasRole('admin')" class="channel-shortcuts" @click.stop>
                <button type="button" @click="showServiceAreas(channel)">{{ tr('areas') }}</button>
                <button type="button" @click="emit('records', channel.id)">{{ tr('records') }}</button>
              </div>
            </div>
            <div v-if="authStore.hasRole('admin')" class="channel-card__actions" @click.stop>
              <t-dropdown v-if="isSupportedPlatform(channel.platform)" trigger="click" placement="bottom-right" attach="body" :options="channelMenuOptions(channel)"
                @click="handleChannelMenuClick($event, channel)">
                <t-button variant="text" shape="square" size="small" class="channel-card__action-btn channel-card__more" :aria-label="tr('more')"
                  @click.stop>
                  <template #icon><t-icon name="ellipsis" /></template>
                </t-button>
              </t-dropdown>
              <t-popconfirm :content="deleteConfirmation(channel.platform)"
                :confirm-btn="{ content: $t('common.delete'), theme: 'danger' }"
                :cancel-btn="{ content: $t('common.cancel') }" placement="bottom-right"
                @confirm="() => handleDelete(channel.id)">
                <t-tooltip :content="$t('common.delete')" placement="top">
                  <t-button theme="danger" shape="square" variant="text" size="small"
                    class="channel-card__action-btn channel-card__delete" :aria-label="$t('common.delete')" @click.stop>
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
        <template v-if="editingChannel.runtime_status.state === 'reconnecting'">{{ imRuntimeReason(editingChannel.runtime_status, tr, locale) || tr('reconnectHint') }}</template>
        <template v-else>{{ imRuntimeReason(editingChannel.runtime_status, tr, locale) || tr('notReady') }} {{ tr('enableHint') }}</template>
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
              <p v-if="formData.platform === 'octo'" class="form-desc">{{ tr('enable') }}</p>
            </div>
            <div class="setting-control">
              <t-switch v-model="editingEnabled" :aria-label="$t('agentEditor.im.enabled')" size="small" />
            </div>
          </div>
        </section>
        <section v-if="editingChannel?.platform === 'octo'" class="setting-drawer__section im-drawer__section">
          <h4 class="setting-drawer__section-title">{{ tr('ownerTitle') }}</h4>
          <p class="form-desc">{{ tr('ownerHint') }}</p>
          <p v-if="webOwnerLoading" class="form-desc" role="status">{{ tr('ownerLoading') }}</p>
          <p v-else-if="webOwnerBound !== null" class="form-desc" role="status">{{ webOwnerBound ? tr('bound') : tr('unbound') }}</p>
          <t-alert v-if="webOwnerError" theme="error" role="alert">{{ webOwnerError }} <t-button variant="text" :disabled="webOwnerLoading" @click="loadWebOwner">{{ tr('reload') }}</t-button></t-alert>
          <template v-if="authStore.hasRole('admin') && webOwnerBound !== null">
            <t-button v-if="!webOwnerBound" theme="primary" :loading="webOwnerLoading" :disabled="webOwnerLoading" @click="changeWebOwner(true)">{{ tr('bind') }}</t-button>
            <t-popconfirm v-else :content="tr('unbindQuestion')"
              :confirm-btn="{ content: tr('confirmUnbind'), theme: 'danger' }" :cancel-btn="{ content: $t('common.cancel') }"
              @confirm="changeWebOwner(false)">
              <t-button theme="danger" variant="outline" :loading="webOwnerLoading" :disabled="webOwnerLoading">{{ tr('unbind') }}</t-button>
            </t-popconfirm>
          </template>
        </section>
      </div>

      <!-- Step 2: Connection -->
      <div v-else-if="wizardStep === 1" class="im-step-body">
        <section v-if="formData.platform === 'octo'" class="setting-drawer__section im-drawer__section">
          <h4 class="setting-drawer__section-title">{{ tr('botConnection') }}</h4>
          <div class="drawer-form">
              <div class="form-item">
                <label class="form-label required">{{ tr('connectionId') }}</label>
                <t-select v-model="formData.credentials.account_id" :loading="octoConnectionsLoading" :placeholder="tr('selectConnection')" filterable @change="verifyOctoIdentity">
                  <t-option v-for="connection in octoConnections" :key="connection.account_id" :value="connection.account_id" :label="connection.account_id" />
                </t-select>
                <t-button variant="text" @click="showOctoConnection = true">{{ tr('manageConnection') }}</t-button>
                <t-button variant="text" :loading="octoIdentityLoading" :disabled="!formData.credentials.account_id" @click="verifyOctoIdentity">{{ tr('verify') }}</t-button>
                <p class="form-desc">{{ tr('reuseHint') }}</p>
                <p class="form-desc">{{ tr('rotateHint') }}</p>
              </div>
              <div class="form-item">
                <label class="form-label required">{{ tr('verifiedBot') }}</label>
                <t-loading :loading="octoIdentityLoading"><t-input :value="octoIdentity ? `${octoIdentity.name || 'Octo Bot'} · ${octoIdentity.bot_uid}` : ''" readonly :placeholder="tr('automaticCheck')" /></t-loading>
                <p v-if="octoIdentityError" class="form-desc" role="alert">{{ tr('verifyFailed') }}</p>
              </div>
          </div>
        </section>

        <section v-if="formData.platform === 'octo'" class="setting-drawer__section im-drawer__section">
          <h4 class="setting-drawer__section-title">{{ tr('recovery') }}</h4>
          <div class="drawer-form">
            <div class="setting-row">
              <div class="setting-info">
                <label class="form-label">{{ tr('retryForever') }}</label>
                <p class="form-desc">{{ tr('retryHint') }}</p>
              </div>
              <t-switch v-model="formData.credentials.auto_recover_on_kick" :aria-label="tr('retryForever')" size="small" />
            </div>
            <div class="form-item">
              <label class="form-label">{{ tr('interval') }}</label>
              <t-input-number v-model="formData.credentials.kick_recover_interval_sec" :min="5" :max="300" :step="1"
                :disabled="!formData.credentials.auto_recover_on_kick" theme="normal" style="width: 160px" />
              <p class="form-desc">{{ tr('intervalHint') }}</p>
            </div>
          </div>
        </section>

        <section v-if="editingChannel && formData.platform === 'octo' && authStore.hasRole('admin')" class="setting-drawer__section im-drawer__section">
          <div class="runtime-events-header">
            <h4 class="setting-drawer__section-title">{{ tr('runtimeDiag') }}</h4>
            <t-button variant="text" size="small" :loading="runtimeDiagLoading"
              @click="refreshRuntimeDiagnostics">{{ tr('refreshDiag') }}</t-button>
          </div>
          <t-loading :loading="runtimeDiagLoading" size="small">
            <div v-if="editingChannel.runtime_status?.diagnostics" class="runtime-diag-grid">
              <div class="runtime-diag-item">
                <span class="runtime-diag-item__label">{{ tr('diagLastFrame') }}</span>
                <span class="runtime-diag-item__value">{{ formatRuntimeEventTime(editingChannel.runtime_status.diagnostics.last_frame_at) || '—' }}</span>
              </div>
              <div class="runtime-diag-item">
                <span class="runtime-diag-item__label">{{ tr('diagLastPong') }}</span>
                <span class="runtime-diag-item__value">{{ formatRuntimeEventTime(editingChannel.runtime_status.diagnostics.last_pong_at) || '—' }}</span>
              </div>
              <div class="runtime-diag-item">
                <span class="runtime-diag-item__label">{{ tr('diagLastAck') }}</span>
                <span class="runtime-diag-item__value">{{ formatRuntimeEventTime(editingChannel.runtime_status.diagnostics.last_ack_at) || '—' }}</span>
              </div>
              <div class="runtime-diag-item">
                <span class="runtime-diag-item__label">{{ tr('diagLastAccepted') }}</span>
                <span class="runtime-diag-item__value">{{ formatRuntimeEventTime(editingChannel.runtime_status.diagnostics.last_accepted_at) || '—' }}</span>
              </div>
              <div class="runtime-diag-item">
                <span class="runtime-diag-item__label">{{ tr('diagHeartbeatFail') }}</span>
                <span class="runtime-diag-item__value">{{ editingChannel.runtime_status.diagnostics.heartbeat_failures }}</span>
              </div>
              <div class="runtime-diag-item">
                <span class="runtime-diag-item__label">{{ tr('diagRestHeartbeatFail') }}</span>
                <span class="runtime-diag-item__value">{{ editingChannel.runtime_status.diagnostics.rest_heartbeat_failures }}</span>
              </div>
              <div class="runtime-diag-item">
                <span class="runtime-diag-item__label">{{ tr('diagIntakeTimeouts') }}</span>
                <span class="runtime-diag-item__value">{{ editingChannel.runtime_status.diagnostics.intake_timeouts }}</span>
              </div>
              <div class="runtime-diag-item">
                <span class="runtime-diag-item__label">{{ tr('diagReconnects') }}</span>
                <span class="runtime-diag-item__value">{{ editingChannel.runtime_status.diagnostics.reconnect_count }}</span>
              </div>
              <div class="runtime-diag-item">
                <span class="runtime-diag-item__label">{{ tr('diagIntakeQueue') }}</span>
                <span class="runtime-diag-item__value">{{ editingChannel.runtime_status.diagnostics.intake_queue_depth }}</span>
              </div>
              <div class="runtime-diag-item">
                <span class="runtime-diag-item__label">{{ tr('diagIntakeWait') }}</span>
                <span class="runtime-diag-item__value">{{ tr('diagMs', { ms: editingChannel.runtime_status.diagnostics.intake_oldest_wait_ms }) }}</span>
              </div>
              <div class="runtime-diag-item">
                <span class="runtime-diag-item__label">{{ tr('diagExecQueue') }}</span>
                <span class="runtime-diag-item__value">{{ editingChannel.runtime_status.diagnostics.exec_queue_depth }}</span>
              </div>
              <div v-if="editingChannel.runtime_status.diagnostics.last_drop_at || editingChannel.runtime_status.diagnostics.last_drop_reason" class="runtime-diag-item runtime-diag-item--wide">
                <span class="runtime-diag-item__label">{{ tr('diagLastDrop') }}</span>
                <span class="runtime-diag-item__value">
                  {{ formatRuntimeEventTime(editingChannel.runtime_status.diagnostics.last_drop_at) || '—' }}
                  <template v-if="editingChannel.runtime_status.diagnostics.last_drop_reason"> · {{ editingChannel.runtime_status.diagnostics.last_drop_reason }}</template>
                </span>
              </div>
            </div>
            <p v-else class="form-desc">{{ tr('diagUnavailable') }}</p>
          </t-loading>
        </section>

        <section v-if="editingChannel && formData.platform === 'octo'" class="setting-drawer__section im-drawer__section">
          <div class="runtime-events-header">
            <h4 class="setting-drawer__section-title">{{ tr('recoveryLog') }}</h4>
            <t-button variant="text" size="small" :loading="runtimeEventsLoading"
              @click="editingChannel && loadRuntimeEvents(editingChannel.id)">{{ tr('refreshLog') }}</t-button>
          </div>
          <t-loading :loading="runtimeEventsLoading" size="small">
            <p v-if="runtimeEventsError" class="form-desc" role="alert">{{ tr('logFailed') }}</p>
            <p v-if="!runtimeEvents.length && !runtimeEventsError && !runtimeEventsLoading" class="form-desc">{{ tr('emptyLog') }}</p>
            <div v-if="runtimeEvents.length" class="runtime-events-list">
              <div v-for="ev in runtimeEvents" :key="ev.id" class="runtime-event-row">
                <div class="runtime-event-row__top">
                  <t-tag size="small" variant="light" :theme="runtimeEventMeta(ev.event_type).theme">
                    {{ runtimeEventMeta(ev.event_type).label }}
                  </t-tag>
                  <span class="runtime-event-row__time">{{ formatRuntimeEventTime(ev.created_at) }}</span>
                </div>
                <p class="runtime-event-row__msg">{{ imRuntimeReason(ev, tr, locale) }}</p>
              </div>
            </div>
          </t-loading>
        </section>

        <section class="setting-drawer__section im-drawer__section">
          <h4 class="setting-drawer__section-title">{{ $t('agentEditor.im.sectionAccess') }}</h4>

          <div class="form-item">
            <label class="form-label required">{{ $t('agentEditor.im.mode') }}</label>
            <div class="option-chips">
              <button type="button" class="option-chip"
                :class="{ 'option-chip--active': formData.mode === 'websocket' }"
                @click="formData.mode = 'websocket'">
                WebSocket
              </button>
              <button type="button" class="option-chip" :class="{ 'option-chip--active': formData.mode === 'webhook' }"
                :disabled="formData.platform === 'octo'"
                @click="formData.mode = 'webhook'">
                Webhook
              </button>
            </div>
            <p class="form-desc">
              {{ formData.platform === 'octo' ? tr('socketHint') : $t('agentEditor.im.modeHint') }}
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
            <p class="form-desc">{{ formData.platform === 'octo' ? tr('sessionHint') : $t('agentEditor.im.sessionModeHint') }}</p>
          </div>

          <div class="form-item">
            <label class="form-label">{{ $t('agentEditor.im.replyLanguage') }}</label>
            <t-select v-model="formData.locale" :options="localeOptions" />
            <p class="form-desc">{{ $t('agentEditor.im.replyLanguageHint') }}</p>
          </div>

          <div v-if="formData.platform === 'octo'" class="setting-row setting-row--last">
            <div class="setting-info">
              <label>{{ tr('sessionIdleTtl') }}</label>
              <p class="form-desc">{{ tr('sessionIdleTtlHint') }}</p>
              <div v-if="octoIdleTTLDraft.enabled" class="idle-ttl-controls">
                <t-input-number v-model="octoIdleTTLDraft.value" :min="octoIdleTTLRange.min"
                  :max="octoIdleTTLRange.max" :step="1" theme="normal" style="width: 120px"
                  @change="syncOctoIdleTTLCredentials" />
                <div class="option-chips">
                  <button type="button" class="option-chip"
                    :class="{ 'option-chip--active': octoIdleTTLDraft.unit === 'minutes' }"
                    @click="switchOctoIdleTTLUnit('minutes')">
                    {{ tr('sessionIdleTtlUnitMinutes') }}
                  </button>
                  <button type="button" class="option-chip"
                    :class="{ 'option-chip--active': octoIdleTTLDraft.unit === 'hours' }"
                    @click="switchOctoIdleTTLUnit('hours')">
                    {{ tr('sessionIdleTtlUnitHours') }}
                  </button>
                  <button type="button" class="option-chip"
                    :class="{ 'option-chip--active': octoIdleTTLDraft.unit === 'days' }"
                    @click="switchOctoIdleTTLUnit('days')">
                    {{ tr('sessionIdleTtlUnitDays') }}
                  </button>
                </div>
              </div>
            </div>
            <div class="setting-control">
              <t-switch v-model="octoIdleTTLDraft.enabled" :aria-label="tr('sessionIdleTtl')" size="small"
                @change="syncOctoIdleTTLCredentials" />
            </div>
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
          :channel-id="editingChannel.id" :label="editingChannel.name + ' · ' + tr('privateChat')" />
        <OctoPrivateAccess v-if="formData.platform === 'octo' && authStore.hasRole('admin')" v-model="octoPrivateDraft" :knowledge-bases="octoKnowledgeBases"
          :preview="currentOctoPreview" :busy="octoPreviewLoading" @preview="reviewOctoPrivate" />
        <p v-else-if="formData.platform === 'octo'" class="form-desc">{{ tr('privateAdmin') }}</p>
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
            {{ tr('credentials') }}
          </p>
          <div class="drawer-form">
            <!-- WeCom credentials -->
            <template v-if="formData.platform === 'octo'">
              <details class="octo-group-settings">
                <summary>{{ tr('advanced') }}</summary>
                <p class="form-desc">{{ tr('advancedHint') }}</p>
              <div class="form-item">
                <label class="form-label">{{ tr('botAllowlist') }}</label>
                <t-tag-input v-model="formData.credentials.allowed_bot_uids" :placeholder="tr('botPlaceholder')" />
                <p class="form-desc">{{ tr('botAllowlistHint') }}</p>
              </div>
              <div class="form-item">
                <label class="form-label">{{ tr('management') }}</label>
                <t-tag-input v-model="formData.credentials.management_bot_uids" :placeholder="tr('managementPlaceholder')" />
                <p class="form-desc">{{ tr('managementHint') }}</p>
              </div>
              <div class="setting-row">
                <div class="setting-info">
                  <label>{{ tr('sendFiles') }}</label>
                  <p class="form-desc">{{ tr('sendHint') }}</p>
                  <p v-if="formData.credentials.allow_generated_files" class="form-desc">
                    {{ tr('legacyHint') }}
                    <t-link theme="primary" @click="formData.credentials.allow_generated_files = false">{{ tr('disableLegacy') }}</t-link>
                  </p>
                </div>
                <div class="setting-control">
                  <t-switch v-model="formData.credentials.allow_file_delivery" :aria-label="tr('sendFiles')" size="small" />
                </div>
              </div>
              <div class="form-item">
                <label class="form-label">{{ tr('maxAttachmentMb') }}</label>
                <t-input-number v-model="formData.credentials.max_attachment_mb" :min="1" :max="100" :step="1"
                  theme="column" placeholder="20" style="width: 100%;" />
                <p class="form-desc">{{ tr('maxAttachmentMbHint') }}</p>
              </div>
              <div class="setting-row">
                <div class="setting-info">
                  <label>{{ tr('shell') }}</label>
                  <p class="form-desc">{{ tr('shellHint') }}</p>
                </div>
                <div class="setting-control">
                  <t-switch v-model="formData.credentials.allow_sandbox_shell" :aria-label="tr('shell')" size="small" />
                </div>
              </div>
              <div class="setting-row">
                <div class="setting-info">
                  <label>{{ tr('skills') }}</label>
                  <p class="form-desc">{{ tr('skillsHint') }}</p>
                </div>
                <div class="setting-control">
                  <t-switch v-model="formData.credentials.allow_sandbox_skills" :aria-label="tr('skills')" size="small" />
                </div>
              </div>
              <div class="setting-row">
                <div class="setting-info">
                  <label>{{ tr('voiceTranscription') }}</label>
                  <p class="form-desc">{{ tr('voiceTranscriptionHint') }}</p>
                </div>
                <div class="setting-control">
                  <t-switch v-model="formData.credentials.allow_voice_transcription" :aria-label="tr('voiceTranscription')" size="small" />
                </div>
              </div>
              <div class="form-item setting-row--last">
                <label class="form-label">{{ tr('sendMode') }}</label>
                <div class="option-chips">
                  <button type="button" class="option-chip"
                    :class="{ 'option-chip--active': (formData.credentials.send_mode || 'queue') === 'queue' }"
                    @click="formData.credentials.send_mode = 'queue'">
                    {{ tr('sendModeQueue') }}
                  </button>
                  <button type="button" class="option-chip"
                    :class="{ 'option-chip--active': formData.credentials.send_mode === 'steer' }"
                    @click="formData.credentials.send_mode = 'steer'">
                    {{ tr('sendModeSteer') }}
                  </button>
                </div>
                <p class="form-desc">{{ tr('sendModeHint') }}</p>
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
          </div>
        </section>
      </div>
      <div v-else-if="canConfigureTeam && wizardStep === 4" class="im-step-body">
        <OctoChannelTeam v-if="octoTeamDraft" v-model="octoTeamDraft" :disabled="saving"
          :effective-policy="octoPolicyView" :loading="octoPolicyLoading" :error="octoPolicyError" />
        <t-alert v-else theme="warning">{{ t('channelTeam.unavailable') }}</t-alert>
      </div>
    </SettingDrawer>
    <OctoConnectionDialog v-model:visible="showOctoConnection" @saved="onOctoConnectionSaved" />
    <OctoChannelEvents v-model:visible="showOctoEvents" :channel-id="octoEventsChannel.id" :channel-name="octoEventsChannel.name" />
  </div>
</template>

<script setup lang="ts">
import { ref, onBeforeUnmount, onMounted, watch, computed } from 'vue';
import type { channelLabels } from '../i18n/locales/channelLabels';
import { imRuntimeDisplay, imRuntimeReason } from './imRuntimeDisplay';
import { useI18n } from 'vue-i18n';
import { MessagePlugin } from 'tdesign-vue-next';
import { copyWithToast } from '@/utils/clipboard';
import { normalizeOptionalString } from '@/utils/optionalString';
import {
  listIMChannels, createIMChannel, updateIMChannel, deleteIMChannel, toggleIMChannel,
  getIMChannelWebOwner, bindIMChannelWebOwner, unbindIMChannelWebOwner,
  listAllIMChannels, previewOctoPrivatePolicy,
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
import {
  convertIdleTTLDraftUnit, idleTTLDraftToMinutes, idleTTLUnitRange,
  isValidOctoSessionIdleTTLMinutes, minutesToIdleTTLDraft,
  type IdleTTLDraft, type IdleTTLUnit,
} from './octoSessionIdleTTL';
import {
  getCollaborationPolicy, previewCollaborationPolicy, type CollaborationPolicyView,
} from '@/api/chat/collaboration';
import { sameEffectivePolicy } from '@/utils/collaborationPolicy';
import SettingDrawer from '@/components/settings/SettingDrawer.vue';
import IntegrationsAgentFilter from '@/components/IntegrationsAgentFilter.vue';
import wecomLogo from '@/assets/img/im/wecom.svg';
import feishuLogo from '@/assets/img/im/feishu.svg';
import larkLogo from '@/assets/img/im/lark.svg';
import { getApiBaseUrl } from '@/utils/api-base'

type IMPlatform = IMChannel['platform'];
type IMLocale = NonNullable<IMChannel['locale']>;

const PLATFORM_LOGO: Record<string, string> = {
  wecom: wecomLogo,
  feishu: feishuLogo,
  lark: larkLogo,
};

const platformLogo = (platform: string): string => (platform ? PLATFORM_LOGO[platform] || '' : '');

const { t, te, locale } = useI18n();
const tr = (key: keyof typeof channelLabels['zh-CN'], params: Record<string, string | number> = {}) =>
  t('octoWorkspace.channels.' + key, params);
const runtimeDisplay = (channel: IMChannel | IMChannelOverview) =>
  imRuntimeDisplay(channel.enabled, channel.runtime_status, tr);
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
const loadError = ref<'refreshFailed' | 'loadFailed' | ''>('');
let runtimeRefreshTimer: ReturnType<typeof setInterval> | undefined;
let channelLoadVersion = 0;
let channelEditVersion = 0;
const saving = ref(false);
const showCreateDialog = ref(false);
const editingChannel = ref<IMChannel | null>(null);
const { bound: webOwnerBound, loading: webOwnerLoading, error: webOwnerError,
  reset: resetWebOwner, load: readWebOwner, change: setWebOwner } = useWebOwnerBinding({
  get: getIMChannelWebOwner, bind: bindIMChannelWebOwner, unbind: unbindIMChannelWebOwner,
}, tr);
function loadWebOwner() {
  if (showCreateDialog.value && editingChannel.value?.platform === 'octo') void readWebOwner(editingChannel.value.id);
}
async function changeWebOwner(desired: boolean) {
  if (!showCreateDialog.value || !authStore.hasRole('admin') || editingChannel.value?.platform !== 'octo') return;
  if (await setWebOwner(editingChannel.value.id, desired)) MessagePlugin.success(desired ? tr('bindSuccess') : tr('unbindSuccess'));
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
const showOctoConnection = ref(false), octoIdentityLoading = ref(false), octoIdentityError = ref(false);
const octoIdentity = ref<OctoIdentity | null>(null);
const showOctoEvents=ref(false),octoEventsChannel=ref({id:'',name:''});
const runtimeEvents = ref<IMChannelRuntimeEvent[]>([]);
const runtimeEventsLoading = ref(false);
const runtimeEventsError = ref(false);
const runtimeDiagLoading = ref(false);
let runtimeEventsVersion = 0;
let runtimeDiagVersion = 0;
let octoIdentityVersion = 0;

async function refreshRuntimeDiagnostics() {
  const ch = editingChannel.value;
  if (!ch || ch.platform !== 'octo' || !authStore.hasRole('admin') || !currentWorkspace()) return;
  const version = ++runtimeDiagVersion;
  runtimeDiagLoading.value = true;
  try {
    const res = await listIMChannels(ch.agent_id);
    if (version !== runtimeDiagVersion || !currentWorkspace() || editingChannel.value?.id !== ch.id) return;
    const fresh = (res.data || []).find((item) => item.id === ch.id);
    if (fresh?.runtime_status) {
      editingChannel.value = { ...editingChannel.value, runtime_status: fresh.runtime_status };
    }
  } catch {
    // Keep the last diagnostic snapshot visible when a refresh fails.
  } finally {
    if (version === runtimeDiagVersion) runtimeDiagLoading.value = false;
  }
}

async function loadRuntimeEvents(channelId: string) {
  const version = ++runtimeEventsVersion;
  runtimeEventsLoading.value = true;
  runtimeEventsError.value = false;
  try {
    const res = await listIMChannelRuntimeEvents(channelId);
    if (version === runtimeEventsVersion) {
      runtimeEvents.value = Array.isArray(res?.data) ? res.data : [];
    }
  } catch {
    // Keep the last snapshot visible when a refresh fails.
    if (version === runtimeEventsVersion) runtimeEventsError.value = true;
  } finally {
    if (version === runtimeEventsVersion) runtimeEventsLoading.value = false;
  }
}

function runtimeEventMeta(eventType: string): { label: string; theme: 'success' | 'warning' | 'danger' | 'default' } {
  switch (eventType) {
    case 'recovered':
      return { label: tr('recovered'), theme: 'success' };
    case 'kicked':
      return { label: tr('kicked'), theme: 'warning' };
    case 'disconnected':
      return { label: tr('disconnected'), theme: 'warning' };
    case 'auth_failed':
      return { label: tr('authFailed'), theme: 'danger' };
    case 'stopped':
      return { label: tr('stopped'), theme: 'danger' };
    default:
      return { label: eventType, theme: 'default' };
  }
}

function formatRuntimeEventTime(value?: string) {
  if (!value) return '';
  const d = new Date(value);
  if (Number.isNaN(d.getTime())) return value;
  return d.toLocaleString(locale.value);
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
const octoIdleTTLDraft = ref<IdleTTLDraft>(minutesToIdleTTLDraft(0));
const octoIdleTTLRange = computed(() => idleTTLUnitRange(octoIdleTTLDraft.value.unit));
function syncOctoIdleTTLCredentials() {
  if (formData.value.platform !== 'octo') return;
  const minutes = idleTTLDraftToMinutes(octoIdleTTLDraft.value);
  formData.value.credentials.session_idle_ttl_minutes = Number.isFinite(minutes) ? minutes : 0;
}
function switchOctoIdleTTLUnit(nextUnit: IdleTTLUnit) {
  octoIdleTTLDraft.value = convertIdleTTLDraftUnit(octoIdleTTLDraft.value, nextUnit);
  syncOctoIdleTTLCredentials();
}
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
  const audience = summary.mode === 'disabled' ? tr('dmDisabled')
    : summary.mode === 'creator_only' ? tr('dmCreator')
    : summary.mode === 'creator_and_friends' ? tr('dmFriends')
    : summary.allowed ? tr('allowCount', { count: summary.allowed }) : tr('allowEmpty');
  return tr('summary', { audience, blocked: summary.blocked, knowledge: summary.knowledge });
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
    MessagePlugin.warning(tr('verifyFirst'));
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
    if (version === octoPreviewVersion) MessagePlugin.error(tr('previewFailed'));
  } finally {
    if (version === octoPreviewVersion) octoPreviewLoading.value = false;
  }
}
async function verifyOctoIdentity() {
  const account = String(formData.value.credentials.account_id || ''), version = ++octoIdentityVersion;
  const stored = editingChannel.value?.public_config;
  const savedUID = stored?.account_id === account ? stored?.bot_uid : '';
  octoIdentity.value = savedUID ? { bot_uid: savedUID, name: formData.value.name } : null;
  octoIdentityError.value = false; formData.value.credentials.bot_uid = savedUID || '';
  if (!account) return;
  octoIdentityLoading.value = true;
  try { const result = await connectionIdentity(account); if (version === octoIdentityVersion) { octoIdentity.value = result.data; formData.value.credentials.bot_uid = result.data.bot_uid; } }
  catch { if (version === octoIdentityVersion) octoIdentityError.value = true; }
  finally { if (version === octoIdentityVersion) octoIdentityLoading.value = false; }
}
async function onOctoConnectionSaved(account: string, identity: OctoIdentity) {
  if (!currentWorkspace()) return;
  const version = ++octoIdentityVersion;
  octoIdentity.value = identity; octoIdentityError.value = false;
  formData.value.credentials.account_id = account; formData.value.credentials.bot_uid = identity.bot_uid;
  const result = await listOctoConnections();
  if (version === octoIdentityVersion && currentWorkspace()) octoConnections.value = result.data || [];
}

const canConfigureTeam = computed(() => formData.value.platform === 'octo' && authStore.hasRole('admin'));
const octoTeamDraft = ref<ChannelTeam | null>(null);
const octoFormSignature = () => JSON.stringify([formData.value, editingEnabled.value, octoIdleTTLDraft.value]);
let octoFormBaseline = '';
const octoPolicyView = ref<CollaborationPolicyView | null>(null);
const octoPolicyLoading = ref(false);
const octoPolicyError = ref('');
const octoPolicyAgentRevision = ref('');
const octoPolicyChannelRevision = ref('');
let octoPolicyVersion = 0;
let octoPolicyPreviewTimer: ReturnType<typeof setTimeout> | undefined;
// Set when a newly created channel was persisted but readback verification
// failed. Keeping the draft must not let the next click create a duplicate.
const createdUnverified = ref(false);

function clearOctoPolicyPreview() {
  if (octoPolicyPreviewTimer) clearTimeout(octoPolicyPreviewTimer);
  octoPolicyPreviewTimer = undefined;
}
function octoPolicyAgentID() {
  return String(formData.value.target_agent_id || editingChannel.value?.agent_id || '');
}
async function loadOctoPolicy() {
  const agentId = octoPolicyAgentID();
  const run = ++octoPolicyVersion;
  octoPolicyError.value = '';
  if (!canConfigureTeam.value || !agentId || !currentWorkspace()) {
    octoPolicyView.value = null;
    octoPolicyAgentRevision.value = '';
    octoPolicyChannelRevision.value = '';
    octoPolicyLoading.value = false;
    return null;
  }
  octoPolicyLoading.value = true;
  try {
    const { data } = await getCollaborationPolicy(agentId, {
      surface: 'im', ...(editingChannel.value?.id ? { channel_id: editingChannel.value.id } : {}),
    });
    if (run !== octoPolicyVersion || !currentWorkspace()) return null;
    octoPolicyView.value = data.view;
    octoPolicyAgentRevision.value = data.revision || '';
    octoPolicyChannelRevision.value = data.channel_revision || '';
    return data;
  } catch {
    if (run === octoPolicyVersion && currentWorkspace()) {
      octoPolicyView.value = null;
      octoPolicyError.value = 'loadFailed';
    }
    return null;
  } finally {
    if (run === octoPolicyVersion) octoPolicyLoading.value = false;
  }
}
async function previewOctoPolicy(team: ChannelTeam, strict = false) {
  const agentId = octoPolicyAgentID();
  const payload = channelTeamPayload(team);
  if (!agentId || !payload) {
    octoPolicyError.value = 'loadFailed';
    if (strict) throw new Error(t('channelTeam.effective.loadFailed'));
    return null;
  }
  const run = ++octoPolicyVersion;
  octoPolicyLoading.value = true;
  octoPolicyError.value = '';
  try {
    const { data } = await previewCollaborationPolicy(agentId, {
      surface: 'im',
      ...(editingChannel.value?.id ? { channel_id: editingChannel.value.id } : {}),
      ...(octoPolicyAgentRevision.value ? { revision: octoPolicyAgentRevision.value } : {}),
      channel_collaboration: payload,
    });
    if (run === octoPolicyVersion || strict) {
      octoPolicyView.value = data.view;
      octoPolicyAgentRevision.value = data.revision || octoPolicyAgentRevision.value;
      octoPolicyChannelRevision.value = data.channel_revision || octoPolicyChannelRevision.value;
    }
    return data;
  } catch (error) {
    if (run === octoPolicyVersion || strict) octoPolicyError.value = 'loadFailed';
    if (strict) throw error;
    return null;
  } finally {
    if (run === octoPolicyVersion) octoPolicyLoading.value = false;
  }
}
function scheduleOctoPolicyPreview() {
  clearOctoPolicyPreview();
  if (!canConfigureTeam.value || !octoTeamDraft.value || !octoPolicyAgentID()) return;
  const draft = octoTeamDraft.value;
  octoPolicyPreviewTimer = setTimeout(() => {
    octoPolicyPreviewTimer = undefined;
    void previewOctoPolicy(draft);
  }, 300);
}

const stepTitles = computed(() => [
  t('agentEditor.im.stepBasic'),
  t('agentEditor.im.stepConnection'),
  formData.value.platform === 'octo' ? tr('privateAccess') : t('agentEditor.im.stepKnowledge'),
  formData.value.platform === 'octo' ? tr('groups') : t('agentEditor.im.stepCredentials'),
  ...(canConfigureTeam.value ? [t('channelTeam.tab')] : []),
]);

const drawerStepDescription = computed(() => stepTitles.value[wizardStep.value] ?? '');

const drawerConfirmText = computed(() => {
  if (formData.value.platform === 'octo' && wizardStep.value === 2 &&
      octoPrivateChanged.value && !currentOctoPreview.value?.token) return quickOctoEdit.value ? tr('previewSave') : tr('previewNext');
  return !quickOctoEdit.value && wizardStep.value < stepTitles.value.length - 1 ? t('common.next') : t('common.save');
});

const platformOptions = computed(() => ([
  { value: 'octo' as IMPlatform, label: 'Octo', logo: '' },
  { value: 'wecom' as IMPlatform, label: t('agentEditor.im.wecom'), logo: wecomLogo },
  { value: 'feishu' as IMPlatform, label: t('agentEditor.im.feishu'), logo: feishuLogo },
  { value: 'lark' as IMPlatform, label: t('agentEditor.im.lark'), logo: larkLogo },
]));

const localeOptions = computed(() => ([
  { value: '' as IMLocale, label: t('agentEditor.im.replyLanguageDefault') },
  { value: 'zh-CN' as IMLocale, label: '简体中文' },
  { value: 'zh-TW' as IMLocale, label: '繁體中文' },
  { value: 'en-US' as IMLocale, label: 'English' },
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

const defaultCredentials = (): Record<string, any> => ({});

const formData = ref({
  target_agent_id: '',
  platform: 'octo' as IMPlatform,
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
  ...(channel.platform === 'octo' ? [{content:tr('events'),value:'events'}] : []),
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

function isSupportedPlatform(platform: string) {
  return platformOptions.value.some(option => option.value === platform);
}

function platformLabel(platform: string): string {
  const option = platformOptions.value.find(item => item.value === platform);
  if (option) return option.label;
  const key = `agentEditor.im.${platform}`;
  return te(key) ? t(key) : platform;
}

function deleteConfirmation(platform: string): string {
  const prompt = t('agentEditor.im.deleteConfirm');
  return isSupportedPlatform(platform) ? prompt : `${platformLabel(platform)} · ${prompt}`;
}

function defaultChannelName(platform: string = formData.value.platform): string {
  return platformLabel(platform);
}

function resolvedChannelName(): string {
  return formData.value.name.trim() || defaultChannelName();
}

function platformSupportsThread(platform: string): boolean {
  return ['feishu', 'lark'].includes(platform);
}

watch(
  () => formData.value.platform,
  (p) => {
    if (!platformSupportsThread(p)) {
      formData.value.session_mode = 'user';
    }
  },
);

watch(() => [formData.value.platform, showCreateDialog.value], async ([platform, visible]) => {
  if (platform !== 'octo' || !visible) { octoIdentityVersion++; return; }
  const identityVersion = octoIdentityVersion;
  octoConnectionsLoading.value = true;
  try { const result = await listOctoConnections(); if (identityVersion === octoIdentityVersion) octoConnections.value = result.data || []; }
  catch { if (identityVersion === octoIdentityVersion) { octoConnections.value = []; MessagePlugin.warning(tr('connectionsFailed')); } }
  finally { if (identityVersion === octoIdentityVersion) octoConnectionsLoading.value = false; }
  if (identityVersion === octoIdentityVersion && !editingChannel.value && formData.value.credentials.account_id
    && showCreateDialog.value && formData.value.platform === 'octo') await verifyOctoIdentity();
});

function onPlatformChange(val: string | number | boolean) {
  if (editingChannel.value) return;
  formData.value.credentials = defaultCredentials();
  octoTeamDraft.value = val === 'octo' && authStore.hasRole('admin') ? readChannelTeam() : null;
  if (val === 'octo') {
    octoPrivateDraft.value = readOctoPrivate({}, '', true);
  octoIdleTTLDraft.value = minutesToIdleTTLDraft(0);
    editingEnabled.value = false;
    formData.value.mode = 'websocket';
    formData.value.output_mode = 'full';
    formData.value.session_mode = 'user';
    formData.value.credentials = { account_id: '', bot_uid: '', allowed_dm_uids: [], allowed_bot_uids: [], management_bot_uids: [], dm_knowledge_base_ids: [], allow_file_delivery: false, max_attachment_mb: 20, session_idle_ttl_minutes: 0, allow_sandbox_shell: false, allow_sandbox_skills: false, allow_voice_transcription: false, send_mode: 'queue', auto_recover_on_kick: true, kick_recover_interval_sec: 15 };
    octoIdleTTLDraft.value = minutesToIdleTTLDraft(0);
  } else {
    formData.value.mode = 'websocket';
    formData.value.output_mode = 'stream';
  }
  if (!channelNameTouched.value) {
    formData.value.name = defaultChannelName(String(val));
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
    if (requestVersion === channelLoadVersion) loadError.value = allChannels.value.length ? 'refreshFailed' : 'loadFailed';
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
  onPlatformChange('octo');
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
    if (version === channelEditVersion && currentWorkspace()) MessagePlugin.error(tr('areasFailed'));
  }
}

function openDrawer(channel: IMChannel | IMChannelOverview) {
  void editChannel(channel);
}

async function editChannel(channel: IMChannel | IMChannelOverview) {
  if (!currentWorkspace() || !isSupportedPlatform(channel.platform)) return;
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
    fullChannel = {
      ...fullChannel,
      public_config: undefined,
      runtime_status: fullChannel.runtime_status
        ? { ...fullChannel.runtime_status, diagnostics: undefined }
        : undefined,
    };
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
    locale: (localeOptions.value.some(opt => opt.value === fullChannel.locale) ? fullChannel.locale : '') as IMLocale,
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
    if (typeof formData.value.credentials.max_attachment_mb !== 'number' || !Number.isFinite(formData.value.credentials.max_attachment_mb)) {
      formData.value.credentials.max_attachment_mb = 20;
    }
    if (typeof formData.value.credentials.session_idle_ttl_minutes !== 'number' || !Number.isFinite(formData.value.credentials.session_idle_ttl_minutes)) {
      formData.value.credentials.session_idle_ttl_minutes = 0;
    }
    octoIdleTTLDraft.value = minutesToIdleTTLDraft(formData.value.credentials.session_idle_ttl_minutes);
    if (typeof formData.value.credentials.allow_voice_transcription !== 'boolean') {
      formData.value.credentials.allow_voice_transcription = false;
    }
    if (formData.value.credentials.send_mode !== 'steer') {
      formData.value.credentials.send_mode = 'queue';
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
  showCreateDialog.value = true;
  if (canConfigureTeam.value) void loadOctoPolicy();
}

function resetForm() {
  channelEditVersion++;
  createdUnverified.value = false;
  octoTeamDraft.value = null;
  clearOctoPolicyPreview();
  octoPolicyVersion++;
  octoPolicyView.value = null;
  octoPolicyLoading.value = false;
  octoPolicyError.value = '';
  octoPolicyAgentRevision.value = '';
  octoPolicyChannelRevision.value = '';
  octoFormBaseline = '';
  octoIdentityVersion++; octoIdentity.value = null; octoIdentityError.value = false; octoIdentityLoading.value = false; showOctoConnection.value = false;
  runtimeEventsVersion++;
  runtimeDiagVersion++; runtimeEvents.value = []; runtimeEventsLoading.value = false;
  octoPreviewVersion++; octoPreview.value = undefined; octoPreviewLoading.value = false; octoPrivateBaseline.value = '';
  octoPrivateDraft.value = readOctoPrivate({}, '', true);
  octoIdleTTLDraft.value = minutesToIdleTTLDraft(0);
  editingChannel.value = null;
  editingEnabled.value = true;
  wizardStep.value = 0;
  channelNameTouched.value = false;
  formData.value = {
    target_agent_id: filterAgentId.value || '',
    platform: 'octo',
    name: defaultChannelName('octo'),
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

watch(
  () => [formData.value.target_agent_id, editingChannel.value?.id, canConfigureTeam.value] as const,
  () => {
    clearOctoPolicyPreview();
    if (canConfigureTeam.value && octoTeamDraft.value) void loadOctoPolicy();
    else {
      octoPolicyVersion++;
      octoPolicyView.value = null;
      octoPolicyLoading.value = false;
      octoPolicyError.value = '';
      octoPolicyAgentRevision.value = '';
      octoPolicyChannelRevision.value = '';
    }
  },
);
watch(octoTeamDraft, () => {
  scheduleOctoPolicyPreview();
}, { deep: true });

async function handleSave() {
  if (!authStore.hasRole('admin')) return;
  if (saving.value || !currentWorkspace()) return;
  if (!editingChannel.value && createdUnverified.value) {
    MessagePlugin.warning(t('channelTeam.effective.verifyFailed'));
    return;
  }
  const editVersion = channelEditVersion;
  saving.value = true;
  try {
    const otherSettingsUnchanged = canConfigureTeam.value && editingChannel.value && !octoPrivateChanged.value &&
      octoFormSignature() === octoFormBaseline;
    if (formData.value.platform === 'octo') {
      const config = formData.value.credentials;
      if (octoIdentityLoading.value || !String(config.account_id || '').trim() || !String(config.bot_uid || '').trim()) {
        wizardStep.value = 1;
        MessagePlugin.warning(tr('verifyConnection'));
        return;
      }
      if (octoPrivateChanged.value && !currentOctoPreview.value?.token) {
        wizardStep.value = 2;
        await reviewOctoPrivate();
        return;
      }
      if ((formData.value.credentials.management_bot_uids || []).some((uid: string) => !(formData.value.credentials.allowed_bot_uids || []).includes(uid))) {
        MessagePlugin.warning(tr('managementInvalid'));
        return;
      }
      const rawInterval = Number(formData.value.credentials.kick_recover_interval_sec ?? 15);
      if (!Number.isInteger(rawInterval) || rawInterval < 5 || rawInterval > 300) {
        wizardStep.value = 1;
        MessagePlugin.warning(tr('intervalInvalid'));
        return;
      }
      const rawMaxAttachment = Number(formData.value.credentials.max_attachment_mb ?? 20);
      if (!Number.isInteger(rawMaxAttachment) || rawMaxAttachment < 1 || rawMaxAttachment > 100) {
        MessagePlugin.warning(tr('maxAttachmentMbInvalid'));
        return;
      }
      const rawIdleTTL = idleTTLDraftToMinutes(octoIdleTTLDraft.value);
      if (!isValidOctoSessionIdleTTLMinutes(rawIdleTTL)) {
        wizardStep.value = 1;
        MessagePlugin.warning(tr('sessionIdleTtlInvalid'));
        return;
      }
      formData.value.credentials.max_attachment_mb = rawMaxAttachment;
      formData.value.credentials.session_idle_ttl_minutes = rawIdleTTL;
      formData.value.credentials.auto_recover_on_kick = formData.value.credentials.auto_recover_on_kick !== false;
      formData.value.credentials.kick_recover_interval_sec = rawInterval;
      formData.value.credentials.allow_voice_transcription = formData.value.credentials.allow_voice_transcription === true;
      formData.value.credentials.send_mode = formData.value.credentials.send_mode === 'steer' ? 'steer' : 'queue';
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
    let policyPreview: Awaited<ReturnType<typeof previewOctoPolicy>> = null;
    if (canConfigureTeam.value && octoTeamDraft.value) {
      policyPreview = await previewOctoPolicy(octoTeamDraft.value, true);
      if (!policyPreview) {
        wizardStep.value = 4;
        throw new Error(t('channelTeam.effective.loadFailed'));
      }
    }
    const collaboration = team && editingChannel.value
      ? channelTeamPatch(team, editingChannel.value.public_config?.collaboration) : team;
    const credentials = collaboration ? { ...baseCredentials, collaboration } : baseCredentials;
    const preview = sendPrivate ? currentOctoPreview.value?.token : undefined;
    let savedChannelId = editingChannel.value?.id || '';
    const expectedChannelRevision = octoPolicyChannelRevision.value || editingChannel.value?.updated_at || '';
    if (editingChannel.value) {
      // The collaboration-only patch leaves transport, permissions and enabled state untouched.
      const revisionPatch = expectedChannelRevision
        ? { expected_revision: expectedChannelRevision } : {};
      await updateIMChannel(editingChannel.value.id, collaboration && otherSettingsUnchanged ? {
        credentials: { collaboration },
        ...revisionPatch,
      } : {
        ...revisionPatch,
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
    } else {
      const targetAgentId = formData.value.target_agent_id;
      if (!targetAgentId) {
        MessagePlugin.warning(t('integrations.selectAgentHint'));
        return;
      }
      const created = await createIMChannel(targetAgentId, {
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
      savedChannelId = created?.data?.id || '';
      if (editVersion !== channelEditVersion || !currentWorkspace()) return;
    }
    if (policyPreview && canConfigureTeam.value) {
      const agentId = octoPolicyAgentID();
      let verified = false;
      let readBackRevision = '';
      try {
        const { data } = await getCollaborationPolicy(agentId, {
          surface: 'im', ...(savedChannelId ? { channel_id: savedChannelId } : {}),
        });
        readBackRevision = data.channel_revision || '';
        verified = sameEffectivePolicy(policyPreview.view, data.view);
      } catch {
        verified = false;
      }
      if (!verified) {
        // The write was accepted by the server; only the readback disagreed.
        // Keep the dialog and draft so the operator can inspect them, refresh
        // the revision, and never mistake this for an unsaved update.
        if (readBackRevision) {
          octoPolicyChannelRevision.value = readBackRevision;
          if (editingChannel.value) editingChannel.value.updated_at = readBackRevision;
        }
        if (!editingChannel.value) createdUnverified.value = true;
        await loadChannels();
        MessagePlugin.warning(t('channelTeam.effective.verifyFailed'));
        return;
      }
    }
    if (editVersion !== channelEditVersion || !currentWorkspace()) return;
    MessagePlugin.success(editingChannel.value ? t('common.updateSuccess') : t('common.createSuccess'));
    showCreateDialog.value = false;
    resetForm();
    await loadChannels();
  } catch (e: any) {
    if (editVersion !== channelEditVersion || !currentWorkspace()) return;
    const msg = e?.message || (typeof e?.error === 'string' ? e.error : null) || t('common.operationFailed');
    if ((e?.status ?? e?.$httpStatus ?? e?.response?.status) === 409) {
      MessagePlugin.warning(t('channelTeam.effective.conflict'));
      void loadOctoPolicy();
    } else if (formData.value.platform === 'octo' &&
      (e?.code === 'octo_private_preview_required' || /private policy changed/i.test(msg))) {
      wizardStep.value = 2;
      octoPreview.value = undefined;
      MessagePlugin.warning(tr('previewStale'));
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
  runtimeDiagVersion++;
  clearOctoPolicyPreview();
  octoPolicyVersion++;
  octoPreviewVersion++;
  if (runtimeRefreshTimer) clearInterval(runtimeRefreshTimer);
  channelEditVersion++;
  channelLoadVersion++;
  octoIdentityVersion++;
});
</script>

<style scoped lang="less">
.channel-shortcuts { display: flex; gap: 12px; margin-top: 8px; flex-wrap: wrap; }
.channel-shortcuts button { border: 0; background: transparent; padding: 0; color: var(--td-brand-color); font: inherit; cursor: pointer; }
.channel-shortcuts button:hover { text-decoration: underline; }
@import './css/channel-panel-list.less';

.channels-header, .channel-card__header, .runtime-events-header { flex-wrap: wrap; }
@media (max-width: 480px) {
  .channel-grid { grid-template-columns: minmax(0, 1fr); }
}
.channel-card__title { flex-basis: 5em; }
.channel-card__agent-name { white-space: normal; overflow-wrap: anywhere; }
.channel-shortcuts button { overflow-wrap: anywhere; }
.im-step-body :deep(.t-button--variant-text) { white-space: normal; height: auto; min-height: var(--td-comp-size-m); }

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

.idle-ttl-controls {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 8px;
  margin-top: 8px;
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

.channel-platform {
  flex-shrink: 0;
  font-size: var(--app-text-sm);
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

.runtime-diag-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 8px;
}

.runtime-diag-item {
  display: flex;
  flex-direction: column;
  gap: 2px;
  padding: 6px 8px;
  border-radius: var(--app-radius-sm);
  background: var(--td-bg-color-secondarycontainer);
  border: 1px solid var(--td-component-stroke);
}

.runtime-diag-item--wide {
  grid-column: 1 / -1;
}

.runtime-diag-item__label {
  font-size: var(--app-text-xs);
  color: var(--td-text-color-placeholder);
}

.runtime-diag-item__value {
  font-size: var(--app-text-sm);
  color: var(--td-text-color-primary);
  font-variant-numeric: tabular-nums;
  overflow-wrap: anywhere;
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
