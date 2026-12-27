<template>
  <Teleport to="body">
    <Transition name="modal">
      <div v-if="visible" class="faq-import-overlay" @click.self="emit('update:visible', false)">
        <div class="faq-import-modal">
          <button class="close-btn" :aria-label="$t('general.close')" @click="emit('update:visible', false)">
            <svg width="20" height="20" viewBox="0 0 20 20" fill="currentColor">
              <path d="M15 5L5 15M5 5L15 15" stroke="currentColor" stroke-width="2" stroke-linecap="round" />
            </svg>
          </button>

          <div class="faq-import-container">
            <div class="faq-import-header">
              <h2 class="import-title">{{ $t('knowledgeEditor.faqImport.title') }}</h2>
            </div>

            <div class="faq-import-content">
              <div class="import-form-item">
                <label class="import-form-label required">{{ $t('knowledgeEditor.faqImport.modeLabel') }}</label>
                <t-radio-group v-model="importState.mode" class="import-radio-group">
                  <t-radio-button value="append">{{ $t('knowledgeEditor.faqImport.appendMode') }}</t-radio-button>
                  <t-radio-button value="replace">{{ $t('knowledgeEditor.faqImport.replaceMode') }}</t-radio-button>
                </t-radio-group>
              </div>

              <div class="import-form-item">
                <div class="file-label-row">
                  <label class="import-form-label required">{{ $t('knowledgeEditor.faqImport.fileLabel') }}</label>
                  <t-dropdown
                    :options="downloadExampleOptions"
                    placement="bottom-right"
                    trigger="click"
                    class="download-example-dropdown"
                    @click="(data: any) => emit('download-example', data)"
                  >
                    <t-button theme="default" variant="outline" size="small" class="download-example-btn">
                      <t-icon name="download" size="16px" />
                      <span>{{ $t('knowledgeEditor.faqImport.downloadExample') }}</span>
                    </t-button>
                  </t-dropdown>
                </div>
                <div class="file-upload-wrapper">
                  <input
                    :ref="(el) => bindFileInputRef(el as HTMLInputElement | null)"
                    type="file"
                    accept=".json,.csv,.xlsx,.xls"
                    class="file-input-hidden"
                    @change="(e) => emit('file-change', e)"
                  />
                  <div
                    class="file-upload-area"
                    :class="{ 'has-file': importState.file }"
                    @click="fileInputRef?.click()"
                    @dragover.prevent
                    @dragenter.prevent
                    @drop.prevent="(e) => emit('file-drop', e)"
                  >
                    <div class="file-upload-content">
                      <t-icon name="upload" size="32px" class="upload-icon" />
                      <div class="upload-text">
                        <span v-if="!importState.file" class="upload-primary-text">
                          {{ $t('knowledgeEditor.faqImport.clickToUpload') }}
                        </span>
                        <span v-else class="upload-file-name">
                          {{ importState.file.name }}
                        </span>
                        <span v-if="!importState.file" class="upload-secondary-text">
                          {{ $t('knowledgeEditor.faqImport.dragDropTip') }}
                        </span>
                      </div>
                    </div>
                  </div>
                  <p class="import-form-tip">{{ $t('knowledgeEditor.faqImport.fileTip') }}</p>
                </div>
              </div>

              <div v-if="importState.preview.length" class="import-preview">
                <div class="preview-header">
                  <t-icon name="file-view" size="16px" class="preview-icon" />
                  <span class="preview-title">
                    {{ $t('knowledgeEditor.faqImport.previewCount', { count: importState.preview.length }) }}
                  </span>
                </div>
                <div class="preview-list">
                  <div v-for="(item, index) in importState.preview.slice(0, 5)" :key="index" class="preview-item">
                    <span class="preview-index">{{ index + 1 }}</span>
                    <span class="preview-question">{{ item.standard_question }}</span>
                  </div>
                </div>
                <p v-if="importState.preview.length > 5" class="preview-more">
                  {{ $t('knowledgeEditor.faqImport.previewMore', { count: importState.preview.length - 5 }) }}
                </p>
              </div>
            </div>

            <div class="faq-import-footer">
              <t-button
                theme="default"
                variant="outline"
                :disabled="importState.importing && importState.taskStatus?.status === 'running'"
                @click="emit('cancel')"
              >
                {{ $t('common.cancel') }}
              </t-button>
              <t-button
                theme="primary"
                :loading="importState.importing && !importState.taskId"
                :disabled="importState.taskStatus?.status === 'running'"
                @click="emit('import')"
              >
                {{ importState.taskStatus?.status === 'success' ? $t('common.close') :
                  importState.taskStatus?.status === 'failed' ? $t('common.retry') :
                    $t('knowledgeEditor.faqImport.importButton') }}
              </t-button>
            </div>
          </div>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<script setup lang="ts">
import type { FAQEntryPayload, FAQImportTaskStatus } from './types'

defineProps<{
  visible: boolean
  importState: {
    mode: 'append' | 'replace'
    file: File | null
    preview: FAQEntryPayload[]
    importing: boolean
    taskId: string | null
    taskStatus: FAQImportTaskStatus | null
  }
  fileInputRef: HTMLInputElement | null
  bindFileInputRef: (el: HTMLInputElement | null) => void
  downloadExampleOptions: Array<{ content: string; value: string }>
}>()

const emit = defineEmits<{
  (e: 'update:visible', value: boolean): void
  (e: 'download-example', data: { value: string }): void
  (e: 'file-change', event: Event): void
  (e: 'file-drop', event: DragEvent): void
  (e: 'cancel'): void
  (e: 'import'): void
}>()
</script>

<style scoped lang="less">
.faq-import-overlay {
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

.faq-import-modal {
  position: relative;
  width: 100%;
  max-width: 600px;
  max-height: 90vh;
  background: var(--td-bg-color-container);
  border-radius: var(--app-radius-xl);
  box-shadow: 0 6px 28px rgba(15, 23, 42, 0.08);
  overflow: hidden;
  display: flex;
  flex-direction: column;

  .close-btn {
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

.faq-import-container {
  display: flex;
  flex-direction: column;
  height: 100%;
  overflow: hidden;
}

.faq-import-header {
  padding: 24px 24px 16px;
  border-bottom: 1px solid var(--td-component-stroke);
  flex-shrink: 0;

  .import-title {
    margin: 0;
    font-family: var(--app-font-family);
    font-size: var(--app-text-2xl);
    font-weight: 600;
    color: var(--td-text-color-primary);
  }
}

.faq-import-content {
  flex: 1;
  overflow-y: auto;
  overflow-x: hidden;
  padding: 24px;
  min-height: 0;
  max-height: calc(90vh - 140px);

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

.faq-import-footer {
  padding: 16px 24px;
  border-top: 1px solid var(--td-component-stroke);
  display: flex;
  justify-content: flex-end;
  gap: 12px;
  flex-shrink: 0;
}

.import-form-item {
  margin-bottom: 24px;

  &:last-child {
    margin-bottom: 0;
  }
}

.file-label-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 10px;
  gap: 12px;
}

.download-example-btn {
  display: flex;
  align-items: center;
  gap: 6px;
  font-family: var(--app-font-family);
  font-size: var(--app-text-md);
  font-weight: 500;
  padding: 6px 14px;
  border-radius: var(--app-radius-sm);
  border: 1px solid var(--td-component-stroke);
  background: var(--td-bg-color-container);
  color: var(--td-text-color-primary);
  transition: all var(--app-motion-base) ease;
  cursor: pointer;
  white-space: nowrap;

  &:hover {
    border-color: var(--td-brand-color);
    color: var(--td-brand-color);
    background: var(--td-success-color-light);
  }

  &:active {
    background: var(--td-success-color-light);
  }

  :deep(.t-icon) {
    font-size: var(--app-text-xl);
  }
}

.import-form-label {
  display: block;
  margin-bottom: 0;
  font-family: var(--app-font-family);
  font-size: var(--app-text-base);
  font-weight: 500;
  color: var(--td-text-color-primary);
  letter-spacing: -0.2px;
  flex: 1;

  &.required::after {
    content: '*';
    color: var(--td-error-color);
    margin-left: 4px;
    font-weight: 600;
  }
}

.file-upload-wrapper {
  width: 100%;
}

.file-input-hidden {
  position: absolute;
  width: 0;
  height: 0;
  opacity: 0;
  overflow: hidden;
  pointer-events: none;
}

.file-upload-area {
  position: relative;
  width: 100%;
  min-height: 120px;
  border: 2px dashed var(--td-component-stroke);
  border-radius: var(--app-radius-md);
  background: var(--td-bg-color-secondarycontainer);
  cursor: pointer;
  transition: all var(--app-motion-slow) ease;
  display: flex;
  align-items: center;
  justify-content: center;

  &:hover {
    border-color: var(--td-brand-color);
    background: var(--td-success-color-light);
  }

  &.has-file {
    border-color: var(--td-brand-color);
    background: var(--td-success-color-light);
    border-style: solid;
  }
}

.file-upload-content {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: 12px;
  text-align: center;
}

.upload-icon {
  color: var(--td-brand-color);
  transition: transform var(--app-motion-base) ease;
}

.file-upload-area:hover .upload-icon {
  transform: translateY(-2px);
}

.upload-text {
  display: flex;
  flex-direction: column;
  gap: 4px;
}

.upload-primary-text {
  font-family: var(--app-font-family);
  font-size: var(--app-text-base);
  font-weight: 500;
  color: var(--td-text-color-primary);
}

.upload-secondary-text {
  font-family: var(--app-font-family);
  font-size: var(--app-text-sm);
  color: var(--td-text-color-secondary);
}

.upload-file-name {
  font-family: var(--app-font-family);
  font-size: var(--app-text-base);
  font-weight: 500;
  color: var(--td-brand-color);
  word-break: break-all;
}

.import-form-tip {
  margin-top: 8px;
  font-family: var(--app-font-family);
  font-size: var(--app-text-sm);
  color: var(--td-text-color-disabled);
  line-height: 18px;
}

.import-preview {
  margin-top: 20px;
  padding: 16px;
  background: var(--td-bg-color-secondarycontainer);
  border: 1px solid var(--td-component-stroke);
  border-radius: var(--app-radius-md);
}

.preview-header {
  display: flex;
  align-items: center;
  gap: 8px;
  margin-bottom: 12px;
  padding-bottom: 12px;
  border-bottom: 1px solid var(--td-component-stroke);
}

.preview-icon {
  color: var(--td-brand-color);
  flex-shrink: 0;
}

.preview-title {
  font-family: var(--app-font-family);
  font-size: var(--app-text-base);
  font-weight: 500;
  color: var(--td-text-color-primary);
}

.preview-list {
  display: flex;
  flex-direction: column;
  gap: 8px;
  margin-bottom: 8px;
}

.preview-item {
  display: flex;
  align-items: flex-start;
  gap: 12px;
  padding: 10px 12px;
  background: var(--td-bg-color-container);
  border: 1px solid var(--td-component-stroke);
  border-radius: var(--app-radius-sm);
  transition: all var(--app-motion-base) ease;

  &:hover {
    border-color: var(--td-brand-color);
    box-shadow: 0 2px 4px color-mix(in srgb, var(--td-brand-color) 8%, transparent);
  }
}

.preview-index {
  flex-shrink: 0;
  width: 20px;
  height: 20px;
  display: flex;
  align-items: center;
  justify-content: center;
  background: linear-gradient(135deg, var(--app-brand-solid) 0%, var(--app-brand-solid-active) 100%);
  color: var(--td-text-color-anti);
  border-radius: var(--app-radius-xs);
  font-family: var(--app-font-family);
  font-size: var(--app-text-sm);
  font-weight: 600;
}

.preview-question {
  flex: 1;
  font-family: var(--app-font-family);
  font-size: var(--app-text-md);
  color: var(--td-text-color-primary);
  line-height: 1.5;
  word-break: break-word;
}

.preview-more {
  margin-top: 8px;
  padding-top: 8px;
  border-top: 1px solid var(--td-component-stroke);
  font-family: var(--app-font-family);
  font-size: var(--app-text-sm);
  color: var(--td-text-color-secondary);
  text-align: center;
}
</style>
