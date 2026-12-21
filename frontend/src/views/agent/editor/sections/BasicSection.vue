<template>
  <div v-show="currentSection === 'basic'" class="section">
    <div class="section-header">
      <div class="section-header-title">
        <h2>{{ $t('agent.editor.basicInfo') }}</h2>
        <t-tooltip v-if="isBuiltinAgent" :content="$t('agentEditor.builtinHint')" placement="top">
          <span class="builtin-agent-hint" tabindex="0" role="img"
            :aria-label="$t('agentEditor.builtinHint')">
            <t-icon name="info-circle" />
          </span>
        </t-tooltip>
      </div>
      <p class="section-description">{{ $t('agent.editor.basicInfoDesc') }}</p>
    </div>

    <div class="settings-group">
      <!-- 智能体 ID（用于 API 集成） -->
      <div v-if="editorMode === 'edit' && editorAgent?.id" class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agent.editor.agentId') }}</label>
          <p class="desc">{{ $t('agent.editor.agentIdDesc') }}</p>
        </div>
        <div class="setting-control">
          <div class="agent-id-field">
            <code class="agent-id-value" :title="editorAgent.id">{{ editorAgent.id }}</code>
            <t-tooltip :content="$t('common.copy')" placement="top">
              <t-button theme="default" size="small" variant="text" class="agent-id-copy"
                @click="copyAgentId">
                <t-icon name="file-copy" />
              </t-button>
            </t-tooltip>
          </div>
        </div>
      </div>

      <!-- 集成渠道状态（编辑模式，配置在集成中心） -->
      <div v-if="editorMode === 'edit' && editorAgent?.id" class="setting-row">
        <div class="setting-info">
          <label>{{ $t('integrations.agentEditor.label') }}</label>
          <p class="desc">{{ isPostCreateSession ? $t('agent.editor.postCreateHint.integrationDesc') : $t('integrations.agentEditor.desc') }}</p>
        </div>
        <div class="setting-control">
          <div class="integration-inline">
            <button type="button" class="integration-inline__stat integration-inline__link" @click="gotoIntegrations('im')">
              <span>{{ $t('integrations.tabs.im') }} · {{ agentIMChannelCount }}</span>
              <t-icon name="chevron-right" size="14px" />
            </button>
            <span class="integration-inline__sep" aria-hidden="true">|</span>
            <button type="button" class="integration-inline__stat integration-inline__link" @click="gotoIntegrations('embed')">
              <span>{{ $t('integrations.tabs.embed') }} · {{ agentEmbedChannelCount }}</span>
              <t-icon name="chevron-right" size="14px" />
            </button>
          </div>
        </div>
      </div>

      <!-- 各渠道生效能力只读预览（编辑模式） -->
      <EffectiveCapabilityPreview v-if="editorMode === 'edit' && editorAgent?.id" :agent-id="editorAgent.id" :refresh-key="editorAgent?.updated_at" />

      <!-- 运行模式（首先选择） -->
      <div class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agent.editor.mode') }} <span class="required">*</span></label>
          <p class="desc">{{ agentMode === 'smart-reasoning' ? $t('agent.editor.agentDesc') :
            $t('agent.editor.normalDesc') }}</p>
        </div>
        <div class="setting-control">
          <t-radio-group v-model="agentMode" :disabled="readOnly || isBuiltinAgent" data-guide="agent-create-mode">
            <t-radio-button value="quick-answer">
              {{ $t('agent.type.normal') }}
            </t-radio-button>
            <t-radio-button value="smart-reasoning">
              {{ $t('agent.type.agent') }}
            </t-radio-button>
          </t-radio-group>
        </div>
      </div>

      <!-- 智能体类型（仅智能推理模式下显示） -->
      <div v-if="isAgentMode && agentTypePresets.length > 0" class="setting-row setting-row--emphasize"
        data-guide="agent-create-agent-type">
        <div class="setting-info">
          <label>{{ $t('agentEditor.agentType.label') }}</label>
          <p class="desc">{{ $t('agentEditor.agentType.desc') }}</p>
          <p v-if="activeAgentTypePreset" class="desc agent-type-preset-desc">{{
            agentTypePresetDescription(activeAgentTypePreset) }}</p>
        </div>
        <div class="setting-control">
          <t-select :value="agentType" @change="onAgentTypeChange" :disabled="readOnly || isBuiltinAgent"
            :placeholder="$t('agentEditor.agentType.label')" :options="agentTypeSelectOptions"
            :popup-props="{ overlayClassName: 'agent-type-popup' }" class="agent-type-select">
            <template #option="{ option }">
              <div class="agent-type-option">
                <span class="agent-type-option-label">{{ option.label }}</span>
                <span v-if="option.desc" class="agent-type-option-desc">{{ option.desc }}</span>
              </div>
            </template>
          </t-select>
        </div>
      </div>

      <!-- 名称 -->
      <div class="setting-row" data-guide="agent-create-name">
        <div class="setting-info">
          <label>{{ $t('agent.editor.name') }} <span v-if="!isBuiltinAgent"
              class="required">*</span></label>
          <p class="desc">{{ $t('agentEditor.desc.name') }}</p>
        </div>
        <div class="setting-control">
          <div class="name-input-wrapper">
            <!-- 内置智能体使用简洁图标 -->
            <div v-if="isBuiltinAgent" class="builtin-avatar" :class="isAgentMode ? 'agent' : 'normal'">
              <t-icon :name="isAgentMode ? 'control-platform' : 'chat'" size="24px" />
            </div>
            <!-- 自定义智能体使用 AgentAvatar -->
            <AgentAvatar v-else :name="formData.name || '?'" size="medium" />
            <t-input v-model="formData.name" :placeholder="$t('agent.editor.namePlaceholder')"
              class="name-input" :disabled="readOnly || isBuiltinAgent" />
          </div>
        </div>
      </div>

      <!-- 描述 -->
      <div class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agent.editor.description') }}</label>
          <p class="desc">{{ $t('agentEditor.desc.description') }}</p>
        </div>
        <div class="setting-control">
          <t-textarea v-model="formData.description"
            :placeholder="$t('agent.editor.descriptionPlaceholder')"
            :autosize="{ minRows: 2, maxRows: 4 }" :disabled="readOnly || isBuiltinAgent" />
        </div>
      </div>

      <!-- 长期记忆。留在基础信息这一组而不是「多轮对话」，是因为它与
           多轮历史窗口无关，且智能推理恰恰是最需要这个开关的模式。
           这个开关只能"关"：空间或个人设置关闭时，这里打开也不生效。 -->
      <div class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agent.editor.memoryEnabled') }}</label>
          <p class="desc">{{ $t('agentEditor.desc.memoryEnabled') }}</p>
        </div>
        <div class="setting-control">
          <t-switch v-model="formData.config.memory_enabled" :disabled="readOnly" />
        </div>
      </div>

    </div>
  </div>
</template>

<script setup lang="ts">
import AgentAvatar from '@/components/AgentAvatar.vue'
import EffectiveCapabilityPreview from '../EffectiveCapabilityPreview.vue'
import { useAgentEditorContext } from '../agentEditorContext'

const {
  activeAgentTypePreset,
  agentEmbedChannelCount,
  agentIMChannelCount,
  agentMode,
  agentType,
  agentTypePresetDescription,
  agentTypePresets,
  agentTypeSelectOptions,
  copyAgentId,
  currentSection,
  editorAgent,
  editorMode,
  formData,
  gotoIntegrations,
  isAgentMode,
  isBuiltinAgent,
  isPostCreateSession,
  onAgentTypeChange,
  readOnly,
} = useAgentEditorContext()
</script>
