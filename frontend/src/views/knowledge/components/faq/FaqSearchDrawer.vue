<template>
  <t-drawer
    :visible="visible"
    :header="$t('knowledgeEditor.faq.searchTestTitle')"
    :close-btn="true"
    size="420px"
    placement="right"
    class="faq-search-drawer"
    @update:visible="(val: boolean) => emit('update:visible', val)"
  >
    <div class="search-test-content">
      <t-form layout="vertical" class="search-form" :label-width="0">
        <div class="settings-group">
          <div class="setting-row vertical search-first-row">
            <div class="setting-info">
              <label>{{ $t('knowledgeEditor.faq.queryLabel') }}</label>
              <p class="desc">{{ $t('knowledgeEditor.faq.queryPlaceholder') }}</p>
            </div>
            <div class="setting-control">
              <t-input
                v-model="searchForm.query"
                :placeholder="$t('knowledgeEditor.faq.queryPlaceholder')"
                class="full-width-input"
                @enter="emit('search')"
              />
            </div>
          </div>

          <div class="setting-row vertical">
            <div class="setting-info">
              <label>{{ $t('knowledgeEditor.faq.similarityThresholdLabel') }}</label>
              <p class="desc">{{ $t('knowledgeEditor.faq.vectorThresholdDesc') }}</p>
            </div>
            <div class="setting-control">
              <div class="slider-wrapper">
                <t-slider
                  v-model="searchForm.vectorThreshold"
                  :min="0"
                  :max="1"
                  :step="0.1"
                  :show-tooltip="true"
                  :format-tooltip="(val: number) => val.toFixed(2)"
                />
                <div class="slider-value">{{ searchForm.vectorThreshold.toFixed(2) }}</div>
              </div>
            </div>
          </div>

          <div class="setting-row vertical">
            <div class="setting-info">
              <label>{{ $t('knowledgeEditor.faq.matchCountLabel') }}</label>
              <p class="desc">{{ $t('knowledgeEditor.faq.matchCountDesc') }}</p>
            </div>
            <div class="setting-control">
              <div class="slider-wrapper">
                <t-slider v-model="searchForm.matchCount" :min="1" :max="50" :step="1" :show-tooltip="true" />
                <div class="slider-value">{{ searchForm.matchCount }}</div>
              </div>
            </div>
          </div>

          <div class="setting-row vertical">
            <div class="setting-control">
              <t-button
                theme="primary"
                block
                :loading="searching"
                class="search-button"
                @click="emit('search')"
              >
                {{ searching ? $t('knowledgeEditor.faq.searching') : $t('knowledgeEditor.faq.searchButton') }}
              </t-button>
            </div>
          </div>
        </div>
      </t-form>

      <div v-if="searchResults.length > 0 || hasSearched" class="search-results">
        <div class="results-header">
          <span>{{ $t('knowledgeEditor.faq.searchResults') }} ({{ searchResults.length }})</span>
        </div>
        <div v-if="searchResults.length === 0" class="no-results">
          {{ $t('knowledgeEditor.faq.noResults') }}
        </div>
        <div v-else class="results-list">
          <div
            v-for="(result, index) in searchResults"
            :key="result.id"
            class="result-card"
            :class="{ expanded: result.expanded }"
          >
            <div class="result-header" @click="emit('toggle-result', result)">
              <div class="result-question-wrapper">
                <div class="result-main">
                  <div class="result-question">
                    <span class="result-index">{{ index + 1 }}.</span>
                    {{ result.standard_question }}
                  </div>
                  <div
                    v-if="result.matched_question && result.matched_question !== result.standard_question"
                    class="matched-question"
                  >
                    <span class="matched-label">{{ $t('knowledgeEditor.faq.matchedQuestion') }}:</span>
                    <span class="matched-text">{{ result.matched_question }}</span>
                  </div>
                </div>
                <div class="result-meta">
                  <t-tag size="small" variant="light-outline" class="score-tag">
                    {{ (result.score || 0).toFixed(3) }}
                  </t-tag>
                </div>
                <t-icon :name="result.expanded ? 'chevron-up' : 'chevron-down'" class="expand-icon" />
              </div>
            </div>
            <Transition name="slide-down">
              <div v-if="result.expanded" class="result-body">
                <div v-if="result.answers?.length" class="result-section">
                  <div class="section-label">{{ $t('knowledgeEditor.faq.answers') }}</div>
                  <div class="result-tags">
                    <t-tooltip v-for="answer in result.answers" :key="answer" :content="answer" placement="top">
                      <t-tag size="small" theme="success" variant="light" class="answer-tag">
                        {{ answer }}
                      </t-tag>
                    </t-tooltip>
                  </div>
                </div>
                <div v-if="result.similar_questions?.length" class="result-section">
                  <div class="section-label">{{ $t('knowledgeEditor.faq.similarQuestions') }}</div>
                  <div class="result-tags">
                    <t-tooltip
                      v-for="question in result.similar_questions"
                      :key="question"
                      :content="question"
                      placement="top"
                    >
                      <t-tag size="small" variant="light-outline" class="question-tag">
                        {{ question }}
                      </t-tag>
                    </t-tooltip>
                  </div>
                </div>
              </div>
            </Transition>
          </div>
        </div>
      </div>
    </div>
  </t-drawer>
</template>

<script setup lang="ts">
import type { FAQEntry } from './types'

defineProps<{
  visible: boolean
  searching: boolean
  hasSearched: boolean
  searchResults: FAQEntry[]
  searchForm: {
    query: string
    vectorThreshold: number
    matchCount: number
  }
}>()

const emit = defineEmits<{
  (e: 'update:visible', value: boolean): void
  (e: 'search'): void
  (e: 'toggle-result', result: FAQEntry): void
}>()
</script>

<style scoped lang="less">
.answer-tag {
  background: var(--td-brand-color)1a;
  color: var(--td-brand-color);
  border-color: var(--td-brand-color)33;
}

.question-tag {
  background: var(--td-bg-color-container);
  border-color: var(--td-component-stroke);
  color: var(--td-text-color-placeholder);
}

:deep(.faq-search-drawer) {
  .t-drawer__body {
    padding: 20px;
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
}

.search-test-content {
  display: flex;
  flex-direction: column;
  gap: 16px;
  flex: 1;
  min-height: 0;
  overflow-y: auto;
  padding-right: 0;
  scrollbar-width: none;
  -ms-overflow-style: none;

  &::-webkit-scrollbar {
    display: none;
  }
}

.search-form {
  flex-shrink: 0;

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

.slider-wrapper {
  display: flex;
  align-items: center;
  gap: 12px;
  width: 100%;
  padding: 2px 0;
}

.search-form .setting-row {
  padding: 16px 0;
  border-bottom: 1px solid var(--td-component-stroke);

  &.search-first-row {
    padding-top: 0;
  }

  &:last-child {
    border-bottom: none;
    padding-bottom: 0;
  }

  .setting-info {
    max-width: 100%;
    padding-right: 0;
    margin-bottom: 8px;

    label {
      font-size: var(--app-text-base);
      font-weight: 500;
      color: var(--td-text-color-primary);
      display: block;
      margin-bottom: 4px;
    }

    .desc {
      font-size: var(--app-text-sm);
      color: var(--td-text-color-secondary);
      margin: 0;
      line-height: 1.4;
    }
  }

  .setting-control {
    width: 100%;
    max-width: 100%;
    min-width: unset;
    justify-content: flex-start;
    align-items: flex-start;
    flex-direction: column;
  }
}

:deep(.slider-wrapper .t-slider) {
  flex: 1;
  min-width: 0;
}

.slider-value {
  flex-shrink: 0;
  min-width: 50px;
  text-align: right;
  font-family: var(--app-font-family);
  font-size: var(--app-text-base);
  font-weight: 500;
  color: var(--td-text-color-primary);
  padding: 4px 8px;
  background: var(--td-bg-color-container);
  border-radius: var(--app-radius-sm);
}

.search-button {
  height: 36px;
  border-radius: var(--app-radius-md);
  font-family: var(--app-font-family);
  font-size: var(--app-text-base);
  font-weight: 500;
  transition: all var(--app-motion-base) ease;

  &:hover:not(:disabled) {
    transform: translateY(-1px);
    box-shadow: 0 4px 12px color-mix(in srgb, var(--td-brand-color) 30%, transparent);
  }

  &:active:not(:disabled) {
    transform: translateY(0);
  }
}

.search-results {
  display: flex;
  flex-direction: column;
  padding-top: 20px;
  padding-left: 0;
  width: 100%;
  box-sizing: border-box;
}

.results-header {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-bottom: 16px;
  margin-left: 0;
  margin-right: 0;
  padding-left: 0;
  font-family: var(--app-font-family);
  font-size: var(--app-text-base);
  font-weight: 600;
  color: var(--td-text-color-primary);
  flex-shrink: 0;
  justify-content: flex-start;

  .t-icon {
    color: var(--td-brand-color);
  }
}

.no-results {
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 48px 16px;
  color: var(--td-text-color-secondary);
  font-family: var(--app-font-family);
  font-size: var(--app-text-base);
  text-align: center;
  background: var(--td-bg-color-container);
  border-radius: var(--app-radius-md);
  border: 1px dashed var(--td-component-stroke);
}

.results-list {
  display: flex;
  flex-direction: column;
  gap: 12px;
}

.result-card {
  border: 1px solid var(--td-component-stroke);
  border-radius: var(--app-radius-md);
  background: var(--td-bg-color-container);
  padding: 14px;
  transition: border-color var(--app-motion-base) ease, box-shadow var(--app-motion-base) ease;
  box-shadow: 0 1px 2px rgba(0, 0, 0, 0.04);
  width: 100%;
  box-sizing: border-box;
  min-width: 0;
  overflow: visible;
  position: relative;

  &:hover {
    border-color: var(--td-brand-color);
    box-shadow: 0 2px 8px color-mix(in srgb, var(--td-brand-color) 12%, transparent);
  }
}

.result-header {
  display: flex;
  flex-direction: column;
  gap: 8px;
  margin-bottom: 0;
  border-bottom: none;
  cursor: pointer;
  user-select: none;
  padding: 4px;
  margin: -4px;
  border-radius: var(--app-radius-sm);
  position: relative;

  &:hover {
    background-color: var(--td-bg-color-container);
  }
}

.result-card.expanded .result-header {
  margin-bottom: 12px;
  padding-bottom: 12px;
  border-bottom: 1px solid var(--td-component-stroke);
  margin-left: -4px;
  margin-right: -4px;
  padding-left: 4px;
  padding-right: 4px;
}

.result-question-wrapper {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  width: 100%;
}

.result-main {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.result-question {
  font-family: var(--app-font-family);
  font-size: var(--app-text-base);
  font-weight: 600;
  color: var(--td-text-color-primary);
  line-height: 1.6;
  word-break: break-word;
  display: flex;
  align-items: flex-start;
  gap: 6px;

  .result-index {
    flex-shrink: 0;
    color: var(--td-brand-color);
    font-weight: 600;
  }
}

.matched-question {
  display: flex;
  align-items: flex-start;
  gap: 4px;
  padding-left: 20px;
  font-size: var(--app-text-sm);
  line-height: 1.5;

  .matched-label {
    flex-shrink: 0;
    color: var(--td-warning-color);
    font-weight: 500;
  }

  .matched-text {
    color: var(--td-warning-color-active);
    background: linear-gradient(90deg, rgba(251, 191, 36, 0.15) 0%, rgba(251, 191, 36, 0.05) 100%);
    padding: 1px 6px;
    border-radius: var(--app-radius-xs);
    word-break: break-word;
  }
}

.result-meta {
  display: flex;
  gap: 8px;
  flex-wrap: wrap;
  flex-shrink: 0;
  margin-left: auto;
}

.expand-icon {
  flex-shrink: 0;
  font-size: var(--app-text-2xl);
  color: var(--td-text-color-secondary);
  transition: transform var(--app-motion-base) ease;
  cursor: pointer;

  &:hover {
    color: var(--td-brand-color);
  }
}

.score-tag,
.match-type-tag {
  font-size: var(--app-text-sm);
  padding: 4px 8px;
  border-radius: var(--app-radius-sm);
  font-family: var(--app-font-family);
}

.result-body {
  display: flex;
  flex-direction: column;
  gap: 12px;
  padding-top: 12px;
  margin-top: 0;
  border-top: 1px solid var(--td-component-stroke);
  position: relative;
  width: 100%;
}

.result-section {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.section-label {
  font-family: var(--app-font-family);
  font-size: var(--app-text-sm);
  font-weight: 600;
  color: var(--td-text-color-secondary);
  margin-bottom: 4px;
  text-transform: uppercase;
  letter-spacing: 0.5px;
}

.result-tags {
  display: flex;
  flex-wrap: wrap;
  gap: 4px;
  width: 100%;
  min-width: 0;
}

:deep(.result-tags .t-tag) {
  max-width: 100%;
  min-width: 0;
  word-break: break-word;
  overflow-wrap: break-word;
}

:deep(.result-tags .t-tag__text) {
  display: inline-block;
  max-width: 100%;
  word-break: break-word;
  overflow-wrap: break-word;
  white-space: normal;
  line-height: 1.4;
}
</style>
