<template>
    <div class="octo-composer-bar">
        <div class="octo-mode-seg" role="group" :aria-label="t('octoReply.mode')">
            <button type="button" :aria-pressed="octoReplyMode === 'ai'" @click="octoReplyMode = 'ai'">{{ t('octoReply.ai') }}</button>
            <button type="button" :aria-pressed="manualMode" @click="octoReplyMode = 'manual'">{{ t('octoReply.manual') }}</button>
        </div>
        <t-checkbox v-if="!manualMode" v-model="autoRelayToOcto" class="octo-auto-relay">
            {{ t('octoReply.auto') }}
        </t-checkbox>
        <span v-else class="octo-manual-hint">
            {{ t('octoReply.destination', { bot: replyOrigin?.channel_name || 'Octo Bot', target: destination }) }}
        </span>
    </div>
    <div v-if="reviewRequired" class="octo-review" role="alert">
        <span>{{ reviewRequired }} {{ t('octoReply.checkFirst') }}</span>
        <t-button size="small" variant="outline" @click="reviewRequired = ''">{{ t('octoReply.checked') }}</t-button>
    </div>
    <div v-if="manualMode" class="octo-manual-box">
        <div @keydown.ctrl.enter="sendShortcut">
            <t-textarea v-model="octoManualDraft" :autosize="{ minRows: 2, maxRows: 5 }"
                :placeholder="t('octoReply.placeholder')" :aria-label="t('octoReply.manual')"
                :status="draftBytes > MAX_REPLY_BYTES ? 'error' : 'default'" />
        </div>
        <div v-if="octoManualFiles.length" class="octo-manual-files">
            <span v-for="(file, idx) in octoManualFiles" :key="idx" class="octo-file-chip">
                <span>📎 {{ file.name }}</span>
                <button type="button" class="octo-file-x" :aria-label="t('octoReply.remove', { name: file.name })"
                    @click="removeOctoManualFile(idx)">×</button>
            </span>
        </div>
        <div class="octo-manual-ft">
            <div class="octo-manual-ft-l">
                <input ref="fileInput" type="file" multiple hidden @change="onOctoManualFilesPicked" />
                <t-button size="small" variant="outline" :disabled="octoManualFiles.length >= MAX_REPLY_FILES" @click="pickFiles(fileInput)">
                    📎 {{ t('octoReply.add') }} ({{ octoManualFiles.length }}/{{ MAX_REPLY_FILES }})
                </t-button>
                <span class="octo-manual-tip">{{ t('octoReply.hint') }}</span>
            </div>
            <span class="octo-manual-tip" :class="{ 'over-limit': draftBytes > MAX_REPLY_BYTES }">
                {{ t('octoReply.bytes', { used: draftBytes, limit: MAX_REPLY_BYTES }) }}
            </span>
            <t-button theme="primary" size="small" :loading="sendingOctoManual" :disabled="!canSendManual" @click="handleSendOctoManual">
                {{ t('octoReply.send') }}
            </t-button>
        </div>
    </div>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { MAX_REPLY_BYTES, MAX_REPLY_FILES, type OctoSessionReply } from '@/composables/useOctoSessionReply'

const props = defineProps<{ reply: OctoSessionReply }>()
const { t } = useI18n()
const fileInput = ref<HTMLInputElement | null>(null)
const {
    replyOrigin, manualMode, octoReplyMode, autoRelayToOcto, octoManualDraft, octoManualFiles,
    sendingOctoManual, draftBytes, canSendManual, reviewRequired, pickFiles, onOctoManualFilesPicked,
    removeOctoManualFile, handleSendOctoManual,
} = props.reply
const destination = computed(() => {
    const origin = replyOrigin.value
    if (origin?.chat_type === 'direct') {
        return t('octoReply.direct', { user: origin.user_name || origin.user_uid || t('octoReply.originalUser') })
    }
    return origin?.source_name || t('octoReply.group')
})

function sendShortcut(event: KeyboardEvent) {
    if (event.isComposing || event.repeat) return
    event.preventDefault()
    void handleSendOctoManual()
}
</script>

<style lang="less" scoped>
.octo-composer-bar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    flex-wrap: wrap;
    margin-bottom: 8px;
    padding: 6px 10px;
    border-radius: var(--app-radius-md);
    background: var(--td-bg-color-secondarycontainer);
    border: 1px solid var(--td-component-border);
    font-size: var(--app-text-sm);
}
.octo-mode-seg {
    display: inline-flex;
    padding: 2px;
    border-radius: var(--app-radius-sm);
    background: var(--td-bg-color-container);
    border: 1px solid var(--td-component-border);
    button {
        height: 24px;
        padding: 0 10px;
        border: 0;
        border-radius: var(--app-radius-xs);
        background: transparent;
        font-size: var(--app-text-sm);
        color: var(--td-text-color-secondary);
        cursor: pointer;
        &[aria-pressed='true'] {
            background: var(--td-brand-color-light);
            color: var(--td-brand-color);
            font-weight: 600;
        }
    }
}
.octo-manual-hint {
    color: var(--td-brand-color);
    font-weight: 500;
}
.octo-manual-box {
    display: grid;
    gap: 8px;
    padding: 10px 12px;
    border-radius: var(--app-radius-lg);
    background: var(--td-bg-color-container);
    border: 1px solid var(--td-brand-color-3);
}
.octo-manual-ft {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    flex-wrap: wrap;
}
.octo-manual-files {
    display: flex;
    flex-wrap: wrap;
    gap: 6px;
}
.octo-file-chip {
    max-width: 100%;
    overflow-wrap: anywhere;
    display: inline-flex;
    align-items: center;
    gap: 4px;
    padding: 2px 8px;
    border-radius: var(--app-radius-sm);
    background: var(--td-brand-color-light);
    border: 1px solid var(--td-brand-color-3);
    font-size: var(--app-text-sm);
    color: var(--td-text-color-primary);
}
.octo-file-x {
    border: 0;
    background: transparent;
    cursor: pointer;
    color: var(--td-text-color-secondary);
    font-size: var(--app-text-base);
    padding: 0 2px;
}
.octo-manual-ft-l {
    display: flex;
    align-items: center;
    gap: 8px;
    flex-wrap: wrap;
}
.octo-manual-tip {
    font-size: 11.5px;
    color: var(--td-text-color-placeholder);
}
.octo-review {
    display: flex;
    gap: 8px;
    flex-wrap: wrap;
    align-items: center;
    margin-bottom: 8px;
    color: var(--td-warning-color-7);
    font-size: var(--app-text-sm);
}
.over-limit {
    color: var(--td-error-color);
}
</style>
