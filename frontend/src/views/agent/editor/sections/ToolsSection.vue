<template>
  <div v-show="currentSection === 'tools' && isAgentMode" class="section">
    <div class="section-header">
      <h2>{{ $t('agent.editor.toolsConfig') }}</h2>
      <p class="section-description">{{ $t('agent.editor.toolsConfigDesc') }}</p>
    </div>

    <!-- 合并面板：能力状态 + 预设切换 -->
    <div class="tools-overview">
      <div class="tools-overview-row">
        <div class="tools-status-chip">
          <t-icon name="folder" />
          <template v-if="kbSelectionMode === 'none'">
            <span>{{ $t('agentEditor.tools.statusNoKb') }}</span>
          </template>
          <template v-else>
            <span class="tools-status-metric">
              <strong>{{ ragKbCount }}</strong> {{ $t('agentEditor.tools.kbMetricRag') }}
            </span>
            <span class="tools-status-sep">·</span>
            <span class="tools-status-metric">
              <strong>{{ wikiKbCount }}</strong> {{ $t('agentEditor.tools.kbMetricWiki') }}
            </span>
          </template>
        </div>
        <div v-if="inactiveToolCount > 0" class="tools-status-chip tools-status-chip--warn">
          <t-icon name="error-circle" />
          <span>{{ $t('agentEditor.tools.statusInactive', { count: inactiveToolCount }) }}</span>
        </div>
      </div>
    </div>

    <div class="settings-group">
      <!-- 允许的工具（按组渲染，统一网格） -->
      <div
        class="setting-row setting-row-vertical"
        data-agent-field="allowed_tools"
        :class="{ 'setting-row--field-highlight': highlightedField === 'allowed_tools' }"
      >
        <div class="setting-info">
          <label>{{ $t('agent.editor.allowedTools') }}</label>
          <p class="desc">{{ $t('agentEditor.desc.selectTools') }}</p>
        </div>
        <div class="setting-control setting-control-full">
          <t-checkbox-group v-model="formData.config.allowed_tools" class="tool-groups" :disabled="readOnly">
            <section v-for="group in groupedAvailableTools" :key="group.key"
              :class="['tool-group', `tool-group--${group.key}`]">
              <header class="tool-group-header">
                <span class="tool-group-bar" />
                <span class="tool-group-title">{{ group.label }}</span>
                <span class="tool-group-count">{{ group.tools.length }}</span>
                <span v-if="group.key === 'wiki_edit'" class="tool-group-warning">
                  <t-icon name="error-circle" />
                  {{ $t('agentEditor.tools.writeWarning') }}
                </span>
              </header>
              <div class="tool-grid">
                <t-checkbox v-for="tool in group.tools" :key="tool.value" :value="tool.value"
                  :disabled="readOnly || tool.disabled"
                  :class="['tool-card', { 'tool-card--disabled': tool.disabled, 'tool-card--danger': tool.danger }]">
                  <div class="tool-card-body">
                    <div class="tool-card-head">
                      <span class="tool-card-name">{{ tool.label }}</span>
                      <span v-if="tool.danger" class="tool-card-badge">
                        {{ $t('agentEditor.tools.dangerTag') }}
                      </span>
                    </div>
                    <span v-if="tool.description" class="tool-card-desc">{{ tool.description }}</span>
                    <span v-if="tool.unmet && tool.disabledReason" class="tool-card-hint">
                      {{ tool.disabledReason }}
                    </span>
                  </div>
                </t-checkbox>
              </div>
            </section>
            <section v-if="storedExtras.length > 0" class="tool-group tool-group--stored">
              <header class="tool-group-header">
                <span class="tool-group-bar" />
                <span class="tool-group-title">{{ $t('agentEditor.tools.groupStored') }}</span>
                <span class="tool-group-count">{{ storedExtras.length }}</span>
              </header>
              <div class="tool-grid">
                <t-checkbox v-for="extra in storedExtras" :key="extra.value" :value="extra.value"
                  :disabled="readOnly || extra.disabled"
                  :class="['tool-card', { 'tool-card--disabled': extra.disabled }]">
                  <div class="tool-card-body">
                    <div class="tool-card-head">
                      <span class="tool-card-name">{{ extra.value }}</span>
                    </div>
                    <span class="tool-card-desc">
                      {{ extra.kind === 'switch_managed'
                        ? $t('agentEditor.tools.switchManagedDesc')
                        : $t('agentEditor.tools.unrecognizedDesc') }}
                    </span>
                  </div>
                </t-checkbox>
              </div>
            </section>
          </t-checkbox-group>
        </div>
      </div>

      <!-- 有效工具预览：所见即所得 -->
      <div class="setting-row setting-row-vertical">
        <div class="setting-info">
          <label>{{ $t('agentEditor.tools.effectiveLabel') }}</label>
          <p class="desc">{{ $t('agentEditor.tools.effectiveDesc') }}</p>
        </div>
        <div class="setting-control setting-control-full">
          <div class="effective-tools">
            <template v-if="effectiveTools.length === 0">
              <div class="effective-tools-empty">
                {{ $t('agentEditor.tools.effectiveEmpty') }}
              </div>
            </template>
            <template v-else>
              <span v-for="item in effectiveTools" :key="item.value"
                :class="['effective-chip', { 'effective-chip--inactive': !item.active }]"
                :title="item.reason || ''">
                <span class="effective-chip-label">{{ item.label }}</span>
                <span v-if="!item.active" class="effective-chip-reason">{{ item.reason }}</span>
              </span>
            </template>
          </div>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { useAgentEditorContext } from '../agentEditorContext'

const {
  currentSection,
  effectiveTools,
  formData,
  groupedAvailableTools,
  highlightedField,
  inactiveToolCount,
  isAgentMode,
  kbSelectionMode,
  ragKbCount,
  storedExtras,
  wikiKbCount,
  readOnly,
} = useAgentEditorContext()
</script>
