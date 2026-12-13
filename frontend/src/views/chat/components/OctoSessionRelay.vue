<template>
    <div v-if="state" class="octo-msg-bar">
        <span v-if="state === 'manual'" class="octo-msg-tag manual">{{ t('octoReply.manualSent') }}</span>
        <span v-else-if="state === 'relayed'" class="octo-msg-tag relayed">✓ {{ t('octoReply.relayed') }}</span>
        <span v-else-if="state === 'partial'" class="octo-msg-tag warning">{{ t('octoReply.incomplete') }}</span>
        <template v-else-if="state === 'review'">
            <span class="octo-msg-tag warning">{{ t('octoReply.unknown') }} {{ t('octoReply.checkFirst') }}</span>
            <button type="button" class="octo-relay-btn" @click="reply.acknowledgeRelay(message)">{{ t('octoReply.checked') }}</button>
        </template>
        <button v-else type="button" class="octo-relay-btn" :disabled="state === 'sending'" @click="reply.handleRelayToOcto(message)">
            {{ state === 'sending' ? t('octoReply.relaying') : t('octoReply.relay') }}
        </button>
    </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { ChatMessage } from '@/api/chat/streamTypes'
import type { OctoSessionReply } from '@/composables/useOctoSessionReply'

const props = defineProps<{ reply: OctoSessionReply; message: ChatMessage }>()
const { t } = useI18n()
const state = computed(() => props.reply.relayState(props.message))
</script>

<style lang="less" scoped>
.octo-msg-bar {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 8px;
    margin-top: 6px;
    padding-left: 2px;
}
.octo-msg-tag {
    display: inline-flex;
    align-items: center;
    padding: 2px 8px;
    border-radius: var(--app-radius-sm);
    font-size: 11.5px;
    font-weight: 500;
}
.octo-msg-tag.manual {
    background: var(--td-brand-color-light);
    color: var(--td-brand-color);
}
.octo-msg-tag.relayed {
    background: var(--td-success-color-1);
    color: var(--td-success-color);
}
.octo-relay-btn {
    border: 1px solid var(--td-component-border);
    background: var(--td-bg-color-container);
    color: var(--td-brand-color);
    border-radius: var(--app-radius-sm);
    padding: 2px 9px;
    font-size: 11.5px;
    cursor: pointer;
    transition: background-color var(--app-motion-fast) ease;
    &:hover:not(:disabled) {
        background: var(--td-brand-color-light);
    }
    &:disabled {
        opacity: 0.6;
        cursor: not-allowed;
    }
}
.octo-msg-tag.warning {
    color: var(--td-warning-color-7);
    background: var(--td-warning-color-1);
}
</style>
