<template>
  <div v-show="currentSection === 'knowledge'" class="section">
    <div class="section-header">
      <h2>{{ $t('agent.editor.knowledgeConfig') }}</h2>
      <p class="section-description">{{ $t('agent.editor.knowledgeConfigDesc') }}</p>
    </div>

    <div class="settings-group">
      <!-- 关联知识库 -->
      <div class="setting-row" data-guide="agent-create-knowledge">
        <div class="setting-info">
          <label>{{ $t('agent.editor.knowledgeBases') }}</label>
          <p class="desc">{{ $t('agentEditor.desc.kbScope') }}</p>
        </div>
        <div class="setting-control">
          <t-radio-group v-model="kbSelectionMode" :disabled="readOnly">
            <t-radio-button value="all">{{ $t('agent.editor.allKnowledgeBases') }}</t-radio-button>
            <t-radio-button value="selected">{{ $t('agent.editor.selectedKnowledgeBases')
              }}</t-radio-button>
            <t-radio-button value="none">{{ $t('agent.editor.noKnowledgeBase') }}</t-radio-button>
          </t-radio-group>
        </div>
      </div>

      <!-- 选择指定知识库（仅在选择"指定知识库"时显示） -->
      <div v-if="kbSelectionMode === 'selected'" class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agent.editor.selectKnowledgeBases') }}</label>
          <p class="desc">{{ $t('agent.editor.selectKnowledgeBasesDesc') }}</p>
        </div>
        <div class="setting-control">
          <t-select v-model="formData.config.knowledge_bases" multiple
            :placeholder="$t('agent.editor.selectKnowledgeBases')" filterable :min-collapsed-num="3" :disabled="readOnly">
            <t-option-group v-if="filteredMyKbOptions.length"
              :label="$t('agent.editor.myKnowledgeBases')">
              <t-option v-for="kb in filteredMyKbOptions" :key="kb.value" :value="kb.value"
                :label="kb.label" :disabled="kb.disabled">
                <div class="kb-option-item" :title="kb.disabled ? kb.disabledReason : ''">
                  <span class="kb-option-icon" :class="kb.type === 'faq' ? 'faq-icon' : 'doc-icon'">
                    <t-icon :name="kb.type === 'faq' ? 'chat-bubble-help' : 'folder'" />
                  </span>
                  <span class="kb-option-label">{{ kb.label }}</span>
                  <span v-if="kb.ragEnabled" class="kb-option-tag tag-rag">RAG</span>
                  <span v-if="kb.wikiEnabled" class="kb-option-tag tag-wiki">Wiki</span>
                  <span class="kb-option-count">{{ kb.count || 0 }}</span>
                  <span v-if="kb.disabled" class="kb-option-disabled-hint">{{ kb.disabledReason }}</span>
                </div>
              </t-option>
            </t-option-group>
            <t-option-group v-if="filteredSharedKbOptions.length"
              :label="$t('agent.editor.sharedKnowledgeBases')">
              <t-option v-for="kb in filteredSharedKbOptions" :key="kb.value" :value="kb.value"
                :label="kb.label" :disabled="kb.disabled">
                <div class="kb-option-item" :title="kb.disabled ? kb.disabledReason : ''">
                  <span class="kb-option-icon" :class="kb.type === 'faq' ? 'faq-icon' : 'doc-icon'">
                    <t-icon :name="kb.type === 'faq' ? 'chat-bubble-help' : 'folder'" />
                  </span>
                  <span class="kb-option-label">{{ kb.label }}</span>
                  <span v-if="kb.ragEnabled" class="kb-option-tag tag-rag">RAG</span>
                  <span v-if="kb.wikiEnabled" class="kb-option-tag tag-wiki">Wiki</span>
                  <span v-if="kb.orgName" class="kb-option-org">{{ kb.orgName }}</span>
                  <span class="kb-option-count">{{ kb.count || 0 }}</span>
                  <span v-if="kb.disabled" class="kb-option-disabled-hint">{{ kb.disabledReason }}</span>
                </div>
              </t-option>
            </t-option-group>
          </t-select>
        </div>
      </div>

      <!-- 支持的文件类型（限制用户可选择的文件类型） -->
      <div v-if="hasKnowledgeBase" class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agentEditor.fileTypes.label') }}</label>
          <p class="desc">{{ $t('agentEditor.fileTypes.desc') }}</p>
        </div>
        <div class="setting-control">
          <t-select v-model="formData.config.supported_file_types" multiple
            :placeholder="$t('agentEditor.fileTypes.allTypes')" :min-collapsed-num="3" clearable :disabled="readOnly">
            <t-option v-for="ft in availableFileTypes" :key="ft.value" :value="ft.value"
              :label="ft.label" />
          </t-select>
        </div>
      </div>

      <!-- 仅在提及时检索知识库（当配置了知识库时显示） -->
      <div v-if="hasKnowledgeBase" class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agent.editor.retrieveKBOnlyWhenMentioned') }}</label>
          <p class="desc">{{ $t('agent.editor.retrieveKBOnlyWhenMentionedDesc') }}</p>
        </div>
        <div class="setting-control">
          <t-switch v-model="formData.config.retrieve_kb_only_when_mentioned" :disabled="readOnly" />
        </div>
      </div>


    </div>
  </div>
</template>

<script setup lang="ts">
import { useAgentEditorContext } from '../agentEditorContext'

const {
  availableFileTypes,
  currentSection,
  filteredMyKbOptions,
  filteredSharedKbOptions,
  formData,
  hasKnowledgeBase,
  kbSelectionMode,
  readOnly,
} = useAgentEditorContext()
</script>
