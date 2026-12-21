<template>
  <div v-show="currentSection === 'conversation'" class="section">
    <div class="section-header">
      <h2>{{ $t('agent.editor.conversationSettings') }}</h2>
      <p class="section-description">{{ conversationSectionDesc }}</p>
    </div>

    <div class="settings-group">
      <!-- 多轮对话开关（仅普通模式：Agent 模式由 EnsureDefaults 强制开启，
           展示可关闭的开关只会被服务端改回去） -->
      <div v-if="!isAgentMode" class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agent.editor.multiTurn') }}</label>
          <p class="desc">{{ $t('agentEditor.desc.multiTurn') }}</p>
        </div>
        <div class="setting-control">
          <t-switch v-model="formData.config.multi_turn_enabled" :disabled="readOnly" />
        </div>
      </div>

      <!-- 保留轮数（仅普通模式：Agent 模式按上下文窗口加载历史、超出时压缩成
           摘要，见 session_agent_qa.go -> LoadAgentHistory，不读 history_turns） -->
      <div v-if="!isAgentMode && formData.config.multi_turn_enabled" class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agent.editor.historyTurns') }}</label>
          <p class="desc">{{ $t('agentEditor.desc.historyRounds') }}</p>
        </div>
        <div class="setting-control">
          <t-input-number v-model="formData.config.history_turns" :min="1" :max="100" theme="column" :disabled="readOnly" />
        </div>
      </div>

      <!-- 跨轮保留检索结果。只有 agent 链路读取该值（internal/agent/observe.go），
           且改写的只是 KB/Wiki 这八个工具的历史结果，所以没有知识库时不展示。 -->
      <div v-if="isAgentMode && hasKnowledgeBase" class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agent.editor.retainRetrievalHistory') }}</label>
          <p class="desc">{{ $t('agentEditor.desc.retainRetrievalHistory') }}</p>
        </div>
        <div class="setting-control">
          <t-switch v-model="formData.config.retain_retrieval_history" :disabled="readOnly" />
        </div>
      </div>

      <!-- 问题改写（仅多轮对话开启且普通模式时显示） -->
      <div v-if="formData.config.multi_turn_enabled && !isAgentMode" class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agent.editor.enableRewrite') }}</label>
          <p class="desc">{{ $t('agentEditor.desc.rewrite') }}</p>
        </div>
        <div class="setting-control">
          <t-switch v-model="formData.config.enable_rewrite" :disabled="readOnly" />
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import { useAgentEditorContext } from '../agentEditorContext'

const {
  conversationSectionDesc,
  currentSection,
  formData,
  hasKnowledgeBase,
  isAgentMode,
  readOnly,
} = useAgentEditorContext()
</script>
