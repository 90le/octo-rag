<template>
  <Teleport to="body">
    <Transition name="modal">
      <div v-if="visible" class="batch-tag-overlay" @click.self="emit('update:visible', false)">
        <div class="batch-tag-modal">
          <button
            class="batch-tag-close-btn"
            :aria-label="$t('general.close')"
            @click="emit('update:visible', false)"
          >
            <svg width="20" height="20" viewBox="0 0 20 20" fill="currentColor">
              <path d="M15 5L5 15M5 5L15 15" stroke="currentColor" stroke-width="2" stroke-linecap="round" />
            </svg>
          </button>

          <div class="batch-tag-container">
            <div class="batch-tag-header">
              <h2 class="batch-tag-title">{{ $t('knowledgeEditor.faq.batchUpdateTag') }}</h2>
            </div>

            <div class="batch-tag-content">
              <div class="batch-tag-tip">
                <t-icon name="info-circle" size="16px" class="tip-icon" />
                <span>{{ $t('knowledgeEditor.faq.batchUpdateTagTip', { count: selectedCount }) }}</span>
              </div>
              <t-form layout="vertical" class="batch-tag-form">
                <t-form-item :label="$t('knowledgeBase.tagLabel')">
                  <t-select
                    :model-value="tagValue"
                    :options="tagSelectOptions"
                    :placeholder="$t('knowledgeBase.tagPlaceholder')"
                    clearable
                    filterable
                    class="batch-tag-select"
                    @update:model-value="(val: string) => emit('update:tagValue', val)"
                  >
                    <template #empty>
                      <div class="tag-select-empty">
                        {{ $t('knowledgeBase.noTags') }}
                      </div>
                    </template>
                  </t-select>
                </t-form-item>
              </t-form>
            </div>

            <div class="batch-tag-footer">
              <t-button theme="default" variant="outline" @click="emit('update:visible', false)">
                {{ $t('common.cancel') }}
              </t-button>
              <t-button
                theme="primary"
                :loading="loading"
                :disabled="disabled"
                @click="emit('confirm')"
              >
                {{ $t('common.confirm') }}
              </t-button>
            </div>
          </div>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<script setup lang="ts">
defineProps<{
  visible: boolean
  tagValue: string
  selectedCount: number
  tagSelectOptions: Array<{ label: string; value: number }>
  loading: boolean
  disabled: boolean
}>()

const emit = defineEmits<{
  (e: 'update:visible', value: boolean): void
  (e: 'update:tagValue', value: string): void
  (e: 'confirm'): void
}>()
</script>

<style scoped lang="less">
.batch-tag-overlay {
  position: fixed;
  inset: 0;
  z-index: 1000;
  background: rgba(0, 0, 0, 0.5);
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 20px;
  backdrop-filter: blur(4px);
}

.batch-tag-modal {
  position: relative;
  width: 100%;
  max-width: 480px;
  background: var(--td-bg-color-container);
  border-radius: var(--app-radius-xl);
  box-shadow: 0 6px 28px rgba(15, 23, 42, 0.08);
  overflow: hidden;
  display: flex;
  flex-direction: column;

  .batch-tag-close-btn {
    position: absolute;
    top: 20px;
    right: 20px;
    width: 32px;
    height: 32px;
    border: none;
    background: var(--td-bg-color-secondarycontainer);
    border-radius: var(--app-radius-sm);
    cursor: pointer;
    display: flex;
    align-items: center;
    justify-content: center;
    color: var(--td-text-color-secondary);
    transition: all var(--app-motion-base) ease;
    z-index: 10;

    &:hover {
      background: var(--td-bg-color-secondarycontainer);
      color: var(--td-text-color-primary);
    }
  }
}

.batch-tag-container {
  display: flex;
  flex-direction: column;
  padding: 24px;
}

.batch-tag-header {
  margin-bottom: 24px;
  padding-right: 40px;

  .batch-tag-title {
    margin: 0;
    font-size: var(--app-text-3xl);
    font-weight: 600;
    color: var(--td-text-color-primary);
    line-height: 1.4;
  }
}

.batch-tag-content {
  flex: 1;
  min-height: 0;
}

.batch-tag-tip {
  display: flex;
  align-items: flex-start;
  gap: 8px;
  padding: 12px 16px;
  margin-bottom: 20px;
  background: var(--td-brand-color-light);
  border: 1px solid var(--td-brand-color-focus);
  border-radius: var(--app-radius-md);
  font-size: var(--app-text-base);
  color: var(--td-brand-color);
  line-height: 1.5;

  .tip-icon {
    flex-shrink: 0;
    margin-top: 2px;
    color: var(--td-brand-color);
  }
}

.batch-tag-form {
  margin-top: 0;

  :deep(.t-form-item) {
    margin-bottom: 0;
  }

  :deep(.t-form-item__label) {
    font-size: var(--app-text-base);
    font-weight: 500;
    color: var(--td-text-color-primary);
    margin-bottom: 8px;
  }
}

.batch-tag-select {
  width: 100%;
}

.batch-tag-footer {
  display: flex;
  justify-content: flex-end;
  gap: 12px;
  margin-top: 24px;
  padding-top: 20px;
  border-top: 1px solid var(--td-component-stroke);
}

.tag-select-empty {
  padding: 8px 12px;
  text-align: center;
  color: var(--td-text-color-secondary);
  font-size: var(--app-text-base);
}
</style>
