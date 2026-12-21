<template>
  <div v-show="currentSection === 'mcp' && isAgentMode" class="section">
    <div class="section-header">
      <h2>{{ $t('agentEditor.mcp.label') }}</h2>
      <p class="section-description">{{ $t('agentEditor.mcp.desc') }}</p>
    </div>

    <div class="settings-group">
      <!-- MCP 服务选择 -->
      <div class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agentEditor.mcp.label') }}</label>
          <p class="desc">{{ $t('agentEditor.mcp.desc') }}</p>
        </div>
        <div class="setting-control">
          <t-radio-group v-model="mcpSelectionMode" :disabled="readOnly">
            <t-radio-button value="all">{{ $t('agentEditor.selection.all') }}</t-radio-button>
            <t-radio-button value="selected">{{ $t('agentEditor.selection.selected') }}</t-radio-button>
            <t-radio-button value="none">{{ $t('agentEditor.selection.disabled') }}</t-radio-button>
          </t-radio-group>
        </div>
      </div>

      <!-- 选择指定 MCP 服务 -->
      <div v-if="mcpSelectionMode === 'selected' && showMcpServiceSelect" class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agentEditor.mcp.selectLabel') }}</label>
          <p class="desc">{{ $t('agentEditor.mcp.selectDesc') }}</p>
        </div>
        <div class="setting-control">
          <t-select v-model="formData.config.mcp_services" multiple
            :placeholder="$t('agentEditor.mcp.selectPlaceholder')" filterable :disabled="readOnly">
            <t-option v-for="mcp in mcpOptions" :key="mcp.value" :value="mcp.value" :label="mcp.label"
              :disabled="mcp.disabled" />
          </t-select>
        </div>
      </div>

      <!-- 授权等待超时：对话中触发 OAuth 授权时的等待秒数 -->
      <div v-if="mcpSelectionMode !== 'none'" class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agentEditor.mcp.authWaitTimeout') }}</label>
          <p class="desc">{{ $t('agentEditor.mcp.authWaitTimeoutDesc') }}</p>
        </div>
        <div class="setting-control">
          <t-input-number v-model="formData.config.mcp_auth_wait_timeout" :min="5" :max="3600"
            theme="column" :placeholder="$t('agentEditor.mcp.authWaitTimeoutPlaceholder')" :disabled="readOnly" />
        </div>
      </div>

      <!-- 执行权限上限：修改数据的工具（MCP、Wiki 写入）能否不经确认直接执行 -->
      <div class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agentEditor.mcp.accessLevel') }}</label>
          <p class="desc">{{ $t('agentEditor.mcp.accessLevelDesc') }}</p>
        </div>
        <div class="setting-control">
          <t-select v-model="formData.config.access_level" :disabled="readOnly">
            <t-option v-for="level in ASSISTANT_ACCESS_LEVELS" :key="level" :value="level"
              :label="$t(`assistant.access.levels.${level}.label`)" />
          </t-select>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { ASSISTANT_ACCESS_LEVELS } from '@/api/assistant'
import { useAgentEditorContext } from '../agentEditorContext'

const {
  currentSection,
  formData,
  isAgentMode,
  mcpOptions,
  mcpSelectionMode,
  showMcpServiceSelect,
  readOnly,
} = useAgentEditorContext()
</script>
