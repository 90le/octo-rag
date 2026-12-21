<template>
  <div v-show="currentSection === 'retrieval' && hasKnowledgeBase && !isAgentMode" class="section">
    <div class="section-header">
      <h2>{{ $t('agent.editor.retrievalStrategy') }}</h2>
      <p class="section-description">{{ $t('agentEditor.desc.retrievalSection') }}</p>
    </div>

    <div class="settings-group">
      <!-- 查询扩展（仅普通模式） -->
      <div v-if="!isAgentMode" class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agent.editor.enableQueryExpansion') }}</label>
          <p class="desc">{{ $t('agentEditor.desc.queryExpansion') }}</p>
        </div>
        <div class="setting-control">
          <t-switch v-model="formData.config.enable_query_expansion" :disabled="readOnly" />
        </div>
      </div>

      <!-- 向量召回TopK -->
      <div class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agent.editor.embeddingTopK') }}</label>
          <p class="desc">{{ $t('agentEditor.desc.embeddingTopK') }}</p>
        </div>
        <div class="setting-control">
          <t-input-number v-model="formData.config.embedding_top_k" :min="1" :max="50" theme="column" :disabled="readOnly" />
        </div>
      </div>

      <!-- 关键词阈值 -->
      <div class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agent.editor.keywordThreshold') }}</label>
          <p class="desc">{{ $t('agentEditor.desc.keywordThreshold') }}</p>
        </div>
        <div class="setting-control">
          <div class="slider-wrapper">
            <t-slider v-model="formData.config.keyword_threshold" :min="0" :max="1" :step="0.01" :disabled="readOnly" />
            <span class="slider-value">{{ formData.config.keyword_threshold?.toFixed(2) }}</span>
          </div>
        </div>
      </div>

      <!-- 向量阈值 -->
      <div class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agent.editor.vectorThreshold') }}</label>
          <p class="desc">{{ $t('agentEditor.desc.vectorThreshold') }}</p>
        </div>
        <div class="setting-control">
          <div class="slider-wrapper">
            <t-slider v-model="formData.config.vector_threshold" :min="0" :max="1" :step="0.01" :disabled="readOnly" />
            <span class="slider-value">{{ formData.config.vector_threshold?.toFixed(2) }}</span>
          </div>
        </div>
      </div>

      <!-- 重排TopK（仅在配置了 Rerank 模型时展示） -->
      <div v-if="formData.config.rerank_model_id" class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agent.editor.rerankTopK') }}</label>
          <p class="desc">{{ $t('agentEditor.desc.rerankTopK') }}</p>
        </div>
        <div class="setting-control">
          <t-input-number v-model="formData.config.rerank_top_k" :min="1" :max="20" theme="column" :disabled="readOnly" />
        </div>
      </div>

      <!-- 重排阈值（仅在配置了 Rerank 模型时展示） -->
      <div v-if="formData.config.rerank_model_id" class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agent.editor.rerankThreshold') }}</label>
          <p class="desc">{{ $t('agentEditor.desc.rerankThreshold') }}</p>
        </div>
        <div class="setting-control">
          <div class="slider-wrapper">
            <t-slider v-model="formData.config.rerank_threshold" :min="-10" :max="10" :step="0.01" :disabled="readOnly" />
            <span class="slider-value">{{ formData.config.rerank_threshold?.toFixed(1) }}</span>
          </div>
        </div>
      </div>

      <!-- FAQ 优先策略（关联 FAQ 类型知识库时显示） -->
      <div v-if="hasFaqKnowledgeBase" class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agentEditor.faq.enableLabel') }}</label>
          <p class="desc">{{ $t('agentEditor.faq.enableDesc') }}</p>
        </div>
        <div class="setting-control">
          <t-switch v-model="formData.config.faq_priority_enabled" :disabled="readOnly" />
        </div>
      </div>

      <div v-if="hasFaqKnowledgeBase && formData.config.faq_priority_enabled" class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agentEditor.faq.thresholdLabel') }}</label>
          <p class="desc">{{ $t('agentEditor.faq.thresholdDesc') }}</p>
        </div>
        <div class="setting-control">
          <div class="slider-wrapper">
            <t-slider v-model="formData.config.faq_direct_answer_threshold" :min="0.7" :max="1"
              :step="0.05" :disabled="readOnly" />
            <span class="slider-value">{{ formData.config.faq_direct_answer_threshold?.toFixed(2)
              }}</span>
          </div>
        </div>
      </div>

      <div v-if="hasFaqKnowledgeBase && formData.config.faq_priority_enabled" class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agentEditor.faq.boostLabel') }}</label>
          <p class="desc">{{ $t('agentEditor.faq.boostDesc') }}</p>
        </div>
        <div class="setting-control">
          <div class="slider-wrapper">
            <t-slider v-model="formData.config.faq_score_boost" :min="1" :max="2" :step="0.1" :disabled="readOnly" />
            <span class="slider-value">{{ formData.config.faq_score_boost?.toFixed(1) }}x</span>
          </div>
        </div>
      </div>

      <!-- 表格数据分析（仅普通模式，命中 CSV/Excel 时会多一次 LLM 调用生成 SQL） -->
      <div v-if="!isAgentMode" class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agentEditor.dataAnalysis.enableLabel') }}</label>
          <p class="desc">{{ $t('agentEditor.dataAnalysis.enableDesc') }}</p>
        </div>
        <div class="setting-control">
          <t-switch v-model="formData.config.data_analysis_enabled" :disabled="readOnly" />
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { useAgentEditorContext } from '../agentEditorContext'

const {
  currentSection,
  formData,
  hasFaqKnowledgeBase,
  hasKnowledgeBase,
  isAgentMode,
  readOnly,
} = useAgentEditorContext()
</script>
