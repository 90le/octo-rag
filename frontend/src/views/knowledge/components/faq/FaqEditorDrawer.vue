<template>
  <t-drawer
    :visible="visible"
    :header="editorMode === 'create' ? $t('knowledgeEditor.faq.editorCreate') : $t('knowledgeEditor.faq.editorEdit')"
    :close-btn="true"
    size="520px"
    placement="right"
    class="faq-editor-drawer"
    @update:visible="(val: boolean) => emit('update:visible', val)"
    @close="emit('close')"
  >
    <div class="faq-editor-drawer-content">
      <t-form
        :ref="(el: any) => bindFormRef(el)"
        :data="editorForm"
        :rules="editorRules"
        layout="vertical"
        :label-width="0"
        class="faq-editor-form"
      >
        <div class="settings-group">
          <div class="setting-row vertical setting-row-primary">
            <div class="setting-info">
              <label class="required-label">
                {{ $t('knowledgeEditor.faq.standardQuestion') }}
                <span class="required-mark">*</span>
              </label>
              <p class="desc">{{ $t('knowledgeEditor.faq.standardQuestionDesc') }}</p>
            </div>
            <div class="setting-control">
              <t-input v-model="editorForm.standard_question" :maxlength="200" class="full-width-input" />
            </div>
          </div>

          <div class="setting-row vertical setting-row-optional setting-row-similar">
            <div class="setting-info">
              <div class="setting-label-row">
                <label class="optional-label">{{ $t('knowledgeEditor.faq.similarQuestions') }}</label>
                <AssistantActionButton
                  v-if="editorForm.standard_question.trim()"
                  :label="$t('assistant.actions.suggestFaqQuestions')"
                  :query="$t('assistant.prompts.suggestFaqQuestions', { count: Math.max(0, 10 - editorForm.similar_questions.length) })"
                  :selection="faqAssistantSelection"
                  :disabled="savingEntry || editorForm.similar_questions.length >= 10"
                />
              </div>
              <p class="desc optional-desc">{{ $t('knowledgeEditor.faq.similarQuestionsDesc') }}</p>
            </div>
            <div class="setting-control">
              <div class="full-width-input-wrapper">
                <t-input
                  :model-value="similarInput"
                  :placeholder="$t('knowledgeEditor.faq.similarPlaceholder')"
                  class="full-width-input"
                  @update:model-value="(val: string) => emit('update:similarInput', val)"
                  @enter="emit('add-similar')"
                />
                <t-button
                  theme="primary"
                  variant="outline"
                  :disabled="!similarInput.trim() || editorForm.similar_questions.length >= 10"
                  class="add-item-btn"
                  size="small"
                  @click="emit('add-similar')"
                >
                  <t-icon name="add" size="16px" />
                </t-button>
              </div>
              <div v-if="editorForm.similar_questions.length > 0" class="item-list">
                <div v-for="(question, index) in editorForm.similar_questions" :key="index" class="item-row">
                  <div class="item-content">{{ question }}</div>
                  <t-button
                    theme="default"
                    variant="text"
                    size="small"
                    class="remove-item-btn"
                    @click="emit('remove-similar', index)"
                  >
                    <t-icon name="close" size="16px" />
                  </t-button>
                </div>
              </div>
            </div>
          </div>

          <div class="setting-row vertical setting-row-optional setting-row-negative">
            <div class="setting-info">
              <label class="optional-label">{{ $t('knowledgeEditor.faq.negativeQuestions') }}</label>
              <p class="desc optional-desc">{{ $t('knowledgeEditor.faq.negativeQuestionsDesc') }}</p>
            </div>
            <div class="setting-control">
              <div class="full-width-input-wrapper">
                <t-input
                  :model-value="negativeInput"
                  :placeholder="$t('knowledgeEditor.faq.negativePlaceholder')"
                  class="full-width-input"
                  @update:model-value="(val: string) => emit('update:negativeInput', val)"
                  @enter="emit('add-negative')"
                />
                <t-button
                  theme="primary"
                  variant="outline"
                  :disabled="!negativeInput.trim() || editorForm.negative_questions.length >= 10"
                  class="add-item-btn"
                  size="small"
                  @click="emit('add-negative')"
                >
                  <t-icon name="add" size="16px" />
                </t-button>
              </div>
              <div v-if="editorForm.negative_questions.length > 0" class="item-list">
                <div
                  v-for="(question, index) in editorForm.negative_questions"
                  :key="index"
                  class="item-row negative"
                >
                  <div class="item-content">{{ question }}</div>
                  <t-button
                    theme="default"
                    variant="text"
                    size="small"
                    class="remove-item-btn"
                    @click="emit('remove-negative', index)"
                  >
                    <t-icon name="close" size="16px" />
                  </t-button>
                </div>
              </div>
            </div>
          </div>

          <div class="setting-row vertical setting-row-primary setting-row-answer">
            <div class="setting-info">
              <label class="required-label">
                {{ $t('knowledgeEditor.faq.answers') }}
                <span class="required-mark">*</span>
              </label>
              <p class="desc">{{ $t('knowledgeEditor.faq.answersDesc') }}</p>
            </div>
            <div class="setting-control">
              <div class="textarea-container">
                <div class="full-width-input-wrapper textarea-wrapper">
                  <div class="faq-answer-draft">
                    <t-textarea
                      :model-value="answerInput"
                      :placeholder="$t('knowledgeEditor.faq.answerPlaceholder')"
                      :autosize="{ minRows: 3, maxRows: 6 }"
                      class="full-width-textarea"
                      @update:model-value="(val: string) => emit('update:answerInput', val)"
                      @keydown.ctrl.enter="emit('add-answer')"
                      @keydown.meta.enter="emit('add-answer')"
                    />
                    <AssistantActionButton
                      v-if="editorForm.standard_question.trim()"
                      class="faq-answer-action"
                      :label="$t(answerInput.trim() ? 'assistant.actions.refineAnswer' : 'assistant.actions.writeAnswer')"
                      :query="$t(answerInput.trim() ? 'assistant.prompts.refineFaqAnswer' : 'assistant.prompts.writeFaqAnswer')"
                      :selection="faqAnswerSelection"
                      :disabled="savingEntry || editorForm.answers.length >= 5"
                    />
                  </div>
                  <t-button
                    theme="primary"
                    variant="outline"
                    :disabled="!answerInput.trim() || editorForm.answers.length >= 5"
                    class="add-item-btn"
                    size="small"
                    @click="emit('add-answer')"
                  >
                    <t-icon name="add" size="16px" />
                  </t-button>
                </div>
                <div class="item-count">{{ editorForm.answers.length }}/5</div>
              </div>
              <div v-if="editorForm.answers.length > 0" class="item-list">
                <div v-for="(answer, index) in editorForm.answers" :key="index" class="item-row answer-row">
                  <div class="item-content">{{ answer }}</div>
                  <t-button
                    theme="default"
                    variant="text"
                    size="small"
                    class="remove-item-btn"
                    @click="emit('remove-answer', index)"
                  >
                    <t-icon name="close" size="16px" />
                  </t-button>
                </div>
              </div>
            </div>
          </div>

          <div class="setting-row vertical">
            <div class="setting-info">
              <label>{{ $t('knowledgeBase.tagLabel') }}</label>
              <p class="desc">{{ $t('knowledgeEditor.faq.tagDesc') }}</p>
            </div>
            <div class="setting-control">
              <t-select
                v-model="editorForm.tag_id"
                class="full-width-input"
                :options="tagSelectOptions"
                clearable
                :placeholder="$t('knowledgeEditor.faq.tagPlaceholder')"
              />
            </div>
          </div>
        </div>
      </t-form>
    </div>

    <template #footer>
      <div class="faq-editor-drawer-footer">
        <t-button theme="default" variant="outline" @click="emit('update:visible', false)">
          {{ $t('common.cancel') }}
        </t-button>
        <t-button theme="primary" :loading="savingEntry" @click="emit('submit')">
          {{ editorMode === 'create' ? $t('knowledgeEditor.faq.editorCreate') : $t('common.save') }}
        </t-button>
      </div>
    </template>
  </t-drawer>
</template>

<script setup lang="ts">
import type { FormInstanceFunctions, FormRules } from 'tdesign-vue-next'
import AssistantActionButton from '@/components/assistant/AssistantActionButton.vue'
import type { FAQEntryPayload } from './types'

defineProps<{
  visible: boolean
  editorMode: 'create' | 'edit'
  editorForm: FAQEntryPayload
  editorRules: FormRules<FAQEntryPayload>
  savingEntry: boolean
  answerInput: string
  similarInput: string
  negativeInput: string
  faqAnswerSelection: { field: string; text: string }
  faqAssistantSelection: { field: string; text: string }
  tagSelectOptions: Array<{ label: string; value: number }>
  bindFormRef: (el: FormInstanceFunctions | undefined) => void
}>()

const emit = defineEmits<{
  (e: 'update:visible', value: boolean): void
  (e: 'update:answerInput', value: string): void
  (e: 'update:similarInput', value: string): void
  (e: 'update:negativeInput', value: string): void
  (e: 'close'): void
  (e: 'submit'): void
  (e: 'add-answer'): void
  (e: 'remove-answer', index: number): void
  (e: 'add-similar'): void
  (e: 'remove-similar', index: number): void
  (e: 'add-negative'): void
  (e: 'remove-negative', index: number): void
}>()
</script>

<style scoped lang="less">
.faq-answer-draft {
  position: relative;
  flex: 1;
  min-width: 0;

  .faq-answer-action {
    position: absolute;
    left: 8px;
    bottom: 8px;
  }

  :deep(.t-textarea__inner) {
    padding-bottom: 44px;
  }
}

:deep(.faq-editor-drawer) {
  .t-drawer__body {
    padding: 20px;
    overflow-y: auto;
    display: flex;
    flex-direction: column;
    height: 100%;
  }

  .t-drawer__header {
    padding: 20px 24px;
    border-bottom: 1px solid var(--td-component-stroke);
    font-family: var(--app-font-family);
    font-size: var(--app-text-2xl);
    font-weight: 600;
    color: var(--td-text-color-primary);
  }

  .t-drawer__footer {
    padding: 16px 24px;
    border-top: 1px solid var(--td-component-stroke);
  }
}

.faq-editor-drawer-content {
  flex: 1;
  overflow-y: auto;
  overflow-x: hidden;
  min-height: 0;

  &::-webkit-scrollbar {
    width: 6px;
  }

  &::-webkit-scrollbar-track {
    background: var(--td-bg-color-secondarycontainer);
    border-radius: 3px;
  }

  &::-webkit-scrollbar-thumb {
    background: var(--td-bg-color-component-disabled);
    border-radius: 3px;
    transition: background var(--app-motion-base);

    &:hover {
      background: var(--td-brand-color);
    }
  }
}

.faq-editor-drawer-footer {
  display: flex;
  justify-content: flex-end;
  gap: 12px;
}

.full-width-input-wrapper {
  display: flex;
  gap: 8px;
  align-items: center;
  width: 100%;

  .full-width-input {
    flex: 1;
    min-width: 0;
  }

  .full-width-textarea {
    flex: 1;
    min-width: 0;

    :deep(.t-textarea__inner) {
      min-height: 80px;
    }
  }

  &.textarea-wrapper {
    align-items: flex-start;
  }

  .add-item-btn {
    flex-shrink: 0;
    width: 32px;
    height: 32px;
    min-width: 32px;
    padding: 0;
    font-family: var(--app-font-family);
    transition: all var(--app-motion-base) ease;
    border-radius: var(--app-radius-md);
  }

  :deep(.add-item-btn) {
    background: var(--td-brand-color) !important;
    border: 1px solid var(--td-brand-color) !important;
    border-radius: var(--app-radius-md) !important;
    color: var(--td-text-color-anti) !important;
    display: flex;
    align-items: center;
    justify-content: center;

    &:hover:not(:disabled) {
      background: var(--td-brand-color) !important;
      border-color: var(--td-brand-color-active) !important;
      transform: scale(1.05);
      box-shadow: 0 2px 8px color-mix(in srgb, var(--td-brand-color) 30%, transparent);
    }

    &:active:not(:disabled) {
      background: var(--td-brand-color-active) !important;
      border-color: var(--td-brand-color-active) !important;
      transform: scale(0.98);
    }

    &:disabled {
      background: var(--td-bg-color-component-disabled) !important;
      border-color: var(--td-component-stroke) !important;
      color: var(--td-text-color-placeholder) !important;
      cursor: not-allowed;
      opacity: 0.6;
    }

    .t-icon {
      font-size: var(--app-text-xl);
    }
  }
}

.textarea-container {
  display: flex;
  flex-direction: column;
  gap: 8px;
  width: 100%;
}

.item-count {
  font-size: var(--app-text-md);
  color: var(--td-text-color-secondary);
  font-family: var(--app-font-family);
  font-weight: 500;
  text-align: right;
  padding-right: 40px;
  line-height: 1;
}

.item-list {
  display: flex;
  flex-direction: column;
  gap: 8px;
  width: 100%;
  margin-top: 8px;
}

.item-row {
  display: flex;
  align-items: center;
  gap: 10px;
  padding: 10px 14px;
  background: var(--td-bg-color-container);
  border: 1px solid var(--td-component-stroke);
  border-radius: var(--app-radius-md);
  transition: all var(--app-motion-base) ease;
  box-shadow: 0 1px 2px rgba(0, 0, 0, 0.04);
  position: relative;

  &.answer-row {
    align-items: flex-start;
    padding: 12px 14px;
  }

  &:hover {
    background: var(--td-bg-color-secondarycontainer);
    border-color: var(--td-brand-color);
    box-shadow: 0 2px 8px color-mix(in srgb, var(--td-brand-color) 12%, transparent);
    transform: translateY(-1px);
  }

  &.negative {
    background: var(--td-warning-color-light);
    border-color: var(--td-warning-color-focus);

    &:hover {
      background: var(--td-warning-color-light);
      border-color: var(--td-warning-color);
      box-shadow: 0 2px 8px rgba(251, 191, 36, 0.15);
    }
  }

  .item-content {
    flex: 1;
    font-size: var(--app-text-base);
    line-height: 1.6;
    color: var(--td-text-color-primary);
    font-family: var(--app-font-family);
    white-space: pre-wrap;
    word-break: break-word;
    padding: 0;
    font-weight: 400;
  }

  .remove-item-btn {
    flex-shrink: 0;
    color: var(--td-text-color-placeholder);
    padding: 0;
    width: 24px;
    height: 24px;
    min-width: 24px;
    display: flex;
    align-items: center;
    justify-content: center;
    border-radius: var(--app-radius-sm);
    transition: all var(--app-motion-base) ease;
    background: transparent;
    border: none;
    cursor: pointer;

    &:hover {
      color: var(--td-error-color);
      background: var(--td-error-color-light);
    }

    &:active {
      background: var(--td-error-color-light);
    }

    :deep(.t-icon) {
      font-size: var(--app-text-base);
    }
  }

  &.answer-row .remove-item-btn {
    margin-top: 0;
  }
}

.faq-editor-form {
  width: 100%;

  :deep(.t-form__label) {
    display: none !important;
    width: 0 !important;
    padding: 0 !important;
    margin: 0 !important;
  }

  :deep(.t-form__controls) {
    margin-left: 0 !important;
    width: 100% !important;
  }

  :deep(.t-form__controls-content) {
    margin: 0 !important;
    padding: 0 !important;
    width: 100% !important;
    display: block !important;
  }

  :deep(.t-form-item) {
    margin-bottom: 0 !important;
    padding: 0 !important;
  }
}
</style>
