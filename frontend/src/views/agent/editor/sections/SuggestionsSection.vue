<template>
  <div v-show="currentSection === 'suggestions'" class="section">
    <div class="section-header">
      <h2>{{ $t('agentEditor.questionSuggestions.title') }}</h2>
      <p class="section-description">{{ $t('agentEditor.questionSuggestions.description') }}</p>
    </div>

    <t-tabs v-model="suggestionTab" class="suggestion-tabs">
      <t-tab-panel value="starters"
        :label="$t('agentEditor.questionSuggestions.startersTitle')" />
      <t-tab-panel value="followUps"
        :label="$t('agentEditor.questionSuggestions.followUpsTitle')" />
    </t-tabs>

    <div v-show="suggestionTab === 'starters'" class="settings-group">
      <div class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agentEditor.questionSuggestions.enableStarters') }}</label>
          <p class="desc">{{ $t('agentEditor.questionSuggestions.enableStartersDesc') }}</p>
        </div>
        <div class="setting-control">
          <t-switch v-model="formData.config.question_suggestions.starters.enabled"
            :aria-label="$t('agentEditor.questionSuggestions.enableStarters')" :disabled="readOnly" />
        </div>
      </div>

      <div v-if="formData.config.question_suggestions.starters.enabled" class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agentEditor.questionSuggestions.sourceMode') }}</label>
        </div>
        <div class="setting-control">
          <t-select v-model="formData.config.question_suggestions.starters.mode"
            :options="starterSuggestionModeOptions" :disabled="readOnly" />
        </div>
      </div>

      <div v-if="formData.config.question_suggestions.starters.enabled" class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agentEditor.questionSuggestions.count') }}</label>
        </div>
        <div class="setting-control">
          <t-input-number v-model="formData.config.question_suggestions.starters.count"
            :min="1" :max="8" theme="column" :disabled="readOnly" />
        </div>
      </div>

      <div
        v-if="formData.config.question_suggestions.starters.enabled && ['curated', 'hybrid'].includes(formData.config.question_suggestions.starters.mode)"
        class="setting-row setting-row-vertical">
        <div class="setting-info">
          <div class="setting-info-header setting-info-header--inline">
            <label>{{ $t('agentEditor.questionSuggestions.curatedItems') }}</label>
            <span class="curated-items-count">
              {{ formData.config.question_suggestions.starters.items.length }}/8
            </span>
          </div>
          <p class="desc">{{ $t('agentEditor.questionSuggestions.curatedItemsDesc') }}</p>
        </div>
        <div class="setting-control setting-control-full">
          <div class="suggested-prompts-list">
            <div v-for="(_prompt, index) in formData.config.question_suggestions.starters.items"
              :key="index" class="prompt-item">
              <t-input v-model="formData.config.question_suggestions.starters.items[index]"
                :maxlength="200" :disabled="readOnly" />
              <t-button :disabled="readOnly" variant="text" theme="danger" shape="square"
                :aria-label="$t('common.delete')" @click="removeStarterSuggestion(Number(index))">
                <t-icon name="delete" />
              </t-button>
            </div>
            <t-button variant="dashed"
              :disabled="readOnly || formData.config.question_suggestions.starters.items.length >= 8"
              @click="addStarterSuggestion">
              <template #icon><t-icon name="add" /></template>
              {{ $t('agentEditor.questionSuggestions.addItem') }}
            </t-button>
          </div>
        </div>
      </div>
    </div>

    <div v-show="suggestionTab === 'followUps'" class="settings-group">
      <div class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agentEditor.questionSuggestions.enableFollowUps') }}</label>
          <p class="desc">{{ $t('agentEditor.questionSuggestions.enableFollowUpsDesc') }}</p>
        </div>
        <div class="setting-control">
          <t-switch v-model="formData.config.question_suggestions.follow_ups.enabled"
            :aria-label="$t('agentEditor.questionSuggestions.enableFollowUps')" :disabled="readOnly" />
        </div>
      </div>

      <template v-if="formData.config.question_suggestions.follow_ups.enabled">
        <div class="setting-row">
          <div class="setting-info">
            <label>{{ $t('agentEditor.questionSuggestions.sourceMode') }}</label>
          </div>
          <div class="setting-control">
            <t-select v-model="formData.config.question_suggestions.follow_ups.mode"
              :options="followUpSuggestionModeOptions" :disabled="readOnly" />
          </div>
        </div>

        <div class="setting-row">
          <div class="setting-info">
            <label>{{ $t('agentEditor.questionSuggestions.count') }}</label>
          </div>
          <div class="setting-control">
            <t-input-number v-model="formData.config.question_suggestions.follow_ups.count"
              :min="1" :max="5" theme="column" :disabled="readOnly" />
          </div>
        </div>

        <div v-if="formData.config.question_suggestions.follow_ups.mode !== 'knowledge'"
          class="setting-row">
          <div class="setting-info">
            <label>{{ $t('agentEditor.questionSuggestions.model') }}</label>
            <p class="desc">{{ $t('agentEditor.questionSuggestions.modelDesc') }}</p>
          </div>
          <div class="setting-control">
            <ModelSelector model-type="KnowledgeQA"
              :selected-model-id="formData.config.question_suggestions.follow_ups.model_id"
              :all-models="allModels"
              clearable
              @update:selected-model-id="(val: string) => formData.config.question_suggestions.follow_ups.model_id = val"
              @add-model="handleAddModel('summary')" :disabled="readOnly" />
          </div>
        </div>

        <div class="suggestion-advanced-divider">
          <span>{{ $t('agentEditor.questionSuggestions.advancedSettings') }}</span>
        </div>

        <div class="setting-row">
          <div class="setting-info">
            <label>{{ $t('agentEditor.questionSuggestions.contextTurns') }}</label>
          </div>
          <div class="setting-control">
            <t-input-number
              v-model="formData.config.question_suggestions.follow_ups.max_context_turns"
              :min="1" :max="5" theme="column" :disabled="readOnly" />
          </div>
        </div>

        <div class="setting-row setting-row-vertical">
          <div class="setting-info">
            <label>{{ $t('agentEditor.questionSuggestions.categories') }}</label>
          </div>
          <div class="setting-control setting-control-full">
            <t-checkbox-group v-model="formData.config.question_suggestions.follow_ups.categories"
              :options="followUpCategoryOptions" :disabled="readOnly" />
          </div>
        </div>

        <div class="setting-row setting-row-vertical">
          <div class="setting-info">
            <label>{{ $t('agentEditor.questionSuggestions.instruction') }}</label>
          </div>
          <div class="setting-control setting-control-full">
            <t-textarea
              v-model="formData.config.question_suggestions.follow_ups.additional_instruction"
              :placeholder="$t('agentEditor.questionSuggestions.instructionPlaceholder')"
              :maxlength="2000" :autosize="{ minRows: 3, maxRows: 8 }" :disabled="readOnly" />
          </div>
        </div>

        <div class="setting-row setting-row-vertical">
          <div class="setting-info">
            <label>{{ $t('agentEditor.questionSuggestions.displayRules') }}</label>
          </div>
          <div class="setting-control setting-control-full">
            <div class="suggestion-checkboxes">
              <t-checkbox v-model="formData.config.question_suggestions.follow_ups.suppress_on_fallback" :disabled="readOnly">{{ $t('agentEditor.questionSuggestions.suppressFallback') }}</t-checkbox>
              <t-checkbox v-model="formData.config.question_suggestions.follow_ups.suppress_when_answer_asks_question" :disabled="readOnly">{{ $t('agentEditor.questionSuggestions.suppressQuestion') }}</t-checkbox>
              <t-checkbox v-model="formData.config.question_suggestions.follow_ups.knowledge_fallback" :disabled="readOnly">{{ $t('agentEditor.questionSuggestions.knowledgeFallback') }}</t-checkbox>
              <t-checkbox v-model="formData.config.question_suggestions.follow_ups.allow_regenerate" :disabled="readOnly">{{ $t('agentEditor.questionSuggestions.allowRegenerate') }}</t-checkbox>
            </div>
          </div>
        </div>
      </template>
    </div>
  </div>
</template>

<script setup lang="ts">
import ModelSelector from '@/components/ModelSelector.vue'
import { useAgentEditorContext } from '../agentEditorContext'

const {
  addStarterSuggestion,
  allModels,
  currentSection,
  followUpCategoryOptions,
  followUpSuggestionModeOptions,
  formData,
  handleAddModel,
  removeStarterSuggestion,
  starterSuggestionModeOptions,
  suggestionTab,
  readOnly,
} = useAgentEditorContext()
</script>
