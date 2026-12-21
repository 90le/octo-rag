<template>
  <div v-show="currentSection === 'model'" class="section">
    <div class="section-header">
      <h2>{{ $t('agent.editor.modelConfig') }}</h2>
      <p class="section-description">{{ $t('agent.editor.modelConfigDesc') }}</p>
    </div>

    <div class="settings-group">
      <!-- 模型选择 -->
      <div
        class="setting-row"
        data-guide="agent-create-model"
        data-agent-field="summary_model"
        :class="{ 'setting-row--field-highlight': highlightedField === 'summary_model' }"
      >
        <div class="setting-info">
          <label>{{ $t('agent.editor.model') }} <span class="required">*</span></label>
          <p class="desc">{{ $t('agentEditor.desc.model') }}</p>
        </div>
        <div class="setting-control">
          <ModelSelector model-type="KnowledgeQA" :selected-model-id="formData.config.model_id"
            :all-models="allModels"
            @update:selected-model-id="(val: string) => formData.config.model_id = val"
            @add-model="handleAddModel('llm')" :placeholder="$t('agent.editor.modelPlaceholder')" :disabled="readOnly" />
        </div>
      </div>

      <!-- 深度报告/PPT 增强模型（仅 Agent 模式，留空跟随默认对话模型） -->
      <div v-if="isAgentMode" class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agent.editor.deepTaskModel') }}</label>
          <p class="desc">{{ $t('agentEditor.desc.deepTaskModel') }}</p>
        </div>
        <div class="setting-control">
          <ModelSelector model-type="KnowledgeQA"
            :selected-model-id="formData.config.deep_task_model_id" :all-models="allModels"
            clearable
            @update:selected-model-id="(val: string) => formData.config.deep_task_model_id = val"
            @add-model="handleAddModel('llm')"
            :placeholder="$t('agent.editor.deepTaskModelPlaceholder')" :disabled="readOnly" />
        </div>
      </div>

      <!-- 温度 -->
      <div class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agent.editor.temperature') }}</label>
          <p class="desc">{{ $t('agentEditor.desc.temperature') }}</p>
        </div>
        <div class="setting-control">
          <div class="slider-wrapper">
            <t-slider v-model="formData.config.temperature" :min="0" :max="1" :step="0.1" :disabled="readOnly" />
            <span class="slider-value">{{ formData.config.temperature }}</span>
          </div>
        </div>
      </div>

      <!-- 最大生成Token数：0 表示跟随系统默认；自定义后按输入值保存 -->
      <div class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agent.editor.maxCompletionTokens') }}</label>
          <p class="desc">{{ isAgentMode ? $t('agentEditor.desc.maxTokensAgent') :
            $t('agentEditor.desc.maxTokens') }}
          </p>
        </div>
        <div class="setting-control max-tokens-control">
          <t-radio-group v-model="maxCompletionTokensMode" :disabled="readOnly">
            <t-radio-button value="default">{{ $t('agent.editor.maxCompletionTokensDefault')
              }}</t-radio-button>
            <t-radio-button value="custom">{{ $t('agent.editor.maxCompletionTokensCustom')
              }}</t-radio-button>
          </t-radio-group>
          <span v-if="maxCompletionTokensMode === 'default'" class="max-tokens-value">
            {{ effectiveDefaultMaxCompletionTokens }}
          </span>
          <t-input-number v-else v-model="formData.config.max_completion_tokens" :min="100" :max="100000"
            :step="100" theme="column" :disabled="readOnly" />
        </div>
      </div>

      <!-- 思考强度：off / auto + 所选对话模型目录上报的等级 -->
      <div class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agent.editor.thinking') }}</label>
          <p class="desc">{{ $t('agentEditor.desc.thinking') }}</p>
          <p v-if="selectedChatModel && !selectedChatModelCanThink" class="desc">
            {{ $t('agent.editor.reasoningEffortUnsupported') }}
          </p>
          <p v-else-if="selectedChatModelAlwaysThinks" class="desc">
            {{ $t('agent.editor.reasoningEffortAlwaysOn') }}
          </p>
        </div>
        <div class="setting-control">
          <t-select v-model="reasoningEffortLevel" class="reasoning-effort-select"
            :popup-props="{ overlayClassName: 'reasoning-level-select-popup' }" :disabled="readOnly">
            <t-option v-for="level in reasoningEffortOptions" :key="level" :value="level"
              :label="$t(levelLabelKey(level))" :show-overflow-tooltip="false">
              <div class="reasoning-level-option">
                <span class="reasoning-level-option__title">{{ $t(levelLabelKey(level)) }}</span>
                <span class="reasoning-level-option__hint">{{ $t(levelDescriptionKey(level)) }}</span>
              </div>
            </t-option>
          </t-select>
        </div>
      </div>

      <!-- 来源引用 -->
      <div class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agent.editor.citationEnabled') }}</label>
          <p class="desc">{{ $t('agent.editor.citationEnabledDesc') }}</p>
        </div>
        <div class="setting-control">
          <t-switch v-model="formData.config.citation_enabled" :disabled="readOnly" />
        </div>
      </div>

      <!-- ReRank 模型（启用知识库或 search_knowledge 工具时显示） -->
      <div
        v-if="showRerankModelField"
        class="setting-row"
        data-agent-field="rerank_model"
        :class="{ 'setting-row--field-highlight': highlightedField === 'rerank_model' }"
      >
        <div class="setting-info">
          <label>
            {{ $t('agent.editor.rerankModel') }}
            <span v-if="needsRerankModel" class="required">*</span>
          </label>
          <p class="desc">
            {{ $t('agent.editor.rerankModelDesc') }}
            <template v-if="!isAgentMode && !needsRerankModel">
              <br />
              <span class="hint">{{ $t('agent.editor.rerankModelOptionalHint') }}</span>
            </template>
          </p>
        </div>
        <div class="setting-control">
          <ModelSelector model-type="Rerank" :selected-model-id="formData.config.rerank_model_id"
            :all-models="allModels"
            :clearable="!needsRerankModel"
            @update:selected-model-id="(val: string) => formData.config.rerank_model_id = val"
            @add-model="handleAddModel('rerank')"
            :placeholder="$t('agent.editor.rerankModelPlaceholder')" :disabled="readOnly" />
        </div>
      </div>

      <!-- 问题理解模型（多轮改写时，留空则复用主对话模型） -->
      <div
        v-if="!isAgentMode && formData.config.multi_turn_enabled && formData.config.enable_rewrite"
        class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agent.editor.queryUnderstandModel') }}</label>
          <p class="desc">{{ $t('agentEditor.desc.queryUnderstandModel') }}</p>
        </div>
        <div class="setting-control">
          <ModelSelector model-type="KnowledgeQA"
            :selected-model-id="formData.config.query_understand_model_id" :all-models="allModels"
            clearable
            @update:selected-model-id="(val: string) => formData.config.query_understand_model_id = val"
            @add-model="handleAddModel('llm')"
            :placeholder="$t('agent.editor.queryUnderstandModelPlaceholder')" :disabled="readOnly" />
        </div>
      </div>

      <!-- 最大迭代次数（Agent 模式）：正数为上限，-1 为不限制 -->
      <div v-if="isAgentMode" class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agent.editor.maxIterations') }}</label>
          <p class="desc">{{ $t('agentEditor.desc.maxIterations') }}</p>
        </div>
        <div class="setting-control max-tokens-control">
          <t-radio-group v-model="maxIterationsMode" :disabled="readOnly">
            <t-radio-button value="limit">{{ $t('agent.editor.maxIterationsLimit') }}</t-radio-button>
            <t-radio-button value="unlimited">{{ $t('agent.editor.maxIterationsUnlimited') }}</t-radio-button>
          </t-radio-group>
          <t-input-number v-if="maxIterationsMode === 'limit'" v-model="formData.config.max_iterations"
            :min="2" :max="50" theme="column" :disabled="readOnly" />
        </div>
      </div>

      <!-- LLM 调用超时（Agent 模式） -->
      <div v-if="isAgentMode" class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agentEditor.llmCallTimeout.label') }}</label>
          <p class="desc">{{ $t('agentEditor.llmCallTimeout.desc') }}</p>
          <p class="desc-hint">{{ $t('agentEditor.llmCallTimeout.hint') }}</p>
        </div>
        <div class="setting-control">
          <t-input-number v-model="formData.config.llm_call_timeout" :min="0" :max="3600" theme="column"
            :placeholder="$t('agentEditor.llmCallTimeout.placeholder')" clearable :disabled="readOnly" />
        </div>
      </div>

    </div>
  </div>
</template>

<script setup lang="ts">
import ModelSelector from '@/components/ModelSelector.vue'
import { levelDescriptionKey, levelLabelKey } from '@/utils/reasoningEffort'
import { useAgentEditorContext } from '../agentEditorContext'

const {
  allModels,
  currentSection,
  effectiveDefaultMaxCompletionTokens,
  formData,
  handleAddModel,
  highlightedField,
  isAgentMode,
  maxCompletionTokensMode,
  maxIterationsMode,
  needsRerankModel,
  reasoningEffortLevel,
  reasoningEffortOptions,
  selectedChatModel,
  selectedChatModelAlwaysThinks,
  selectedChatModelCanThink,
  showRerankModelField,
  readOnly,
} = useAgentEditorContext()
</script>
