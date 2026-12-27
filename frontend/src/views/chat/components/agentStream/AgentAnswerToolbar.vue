<template>
  <div
    class="answer-toolbar"
    :class="{ 'answer-toolbar--persistent': hasArtifacts || artifactsCollecting }"
  >
    <t-tooltip v-if="canFork" :content="forkTooltip">
      <t-button size="small" variant="outline" shape="round" @click.stop="emit('fork')">
        <ChatActionIcon name="git-branch" />
      </t-button>
    </t-tooltip>
    <t-popconfirm
      v-if="canRewind"
      :confirm-btn="{ content: t('chat.rewind.confirmButton'), theme: 'danger', size: 'small' }"
      :cancel-btn="{ content: t('chat.rewind.cancelButton'), size: 'small' }"
      theme="warning"
      placement="top"
      :show-arrow="false"
      overlay-class-name="wk-popover chat-rewind-popconfirm"
      @confirm="emit('rewind')"
    >
      <template #content>
        <div class="chat-rewind-confirm__title">{{ t('chat.rewind.confirmTitle') }}</div>
        <div class="chat-rewind-confirm__body">{{ t('chat.rewind.confirmBody') }}</div>
      </template>
      <t-tooltip :content="rewindTooltip">
        <t-button size="small" variant="outline" shape="round" @click.stop>
          <ChatActionIcon name="rollback" />
        </t-button>
      </t-tooltip>
    </t-popconfirm>
    <t-button
      size="small"
      variant="outline"
      shape="round"
      :title="$t('agent.copy')"
      :aria-label="$t('agent.copy')"
      @click.stop="emit('copy')"
    >
      <ChatActionIcon name="copy" />
    </t-button>
    <t-button
      v-if="!embeddedMode && !readOnly"
      size="small"
      variant="outline"
      shape="round"
      :title="$t('agent.addToKnowledgeBase')"
      @click.stop="emit('add-to-knowledge')"
    >
      <ChatActionIcon name="bookmark-add" />
    </t-button>
    <!-- Includes files delivered by child agents. Embedded assistants
         use the same entry and open the artifact drawer. -->
    <span
      v-if="hasArtifacts || (!readOnly && artifactsCollecting)"
      class="answer-toolbar__artifact"
      :class="{ 'is-collecting': artifactButtonCollecting, 'is-arrived': artifactArrived }"
      @animationend="emit('artifact-arrive-end')"
    >
      <t-button
        size="small"
        variant="outline"
        shape="round"
        :disabled="artifactButtonCollecting"
        :title="readOnly ? $t('agent.artifactDrawer.sessionTitle') : hasArtifacts ? $t('agent.artifactDrawer.buttonTitle') : $t('agent.artifactDrawer.collecting')"
        :aria-label="readOnly ? $t('agent.artifactDrawer.sessionTitle') : hasArtifacts ? $t('agent.artifactDrawer.buttonTitle') : $t('agent.artifactDrawer.collecting')"
        @click.stop="emit('open-artifacts')"
      >
        <t-icon v-if="artifactButtonCollecting" name="loading" class="answer-toolbar__artifact-spinner" />
        <ChatActionIcon v-else name="folder" />
      </t-button>
      <span v-if="hasArtifacts" class="answer-toolbar__artifact-count" aria-hidden="true">{{ artifactCount }}</span>
    </span>
    <t-tooltip v-if="!embeddedMode && isFallback" :content="$t('chat.fallbackHint')" placement="top">
      <t-button size="small" variant="outline" shape="round" class="fallback-icon-btn">
        <ChatActionIcon name="info-circle" />
      </t-button>
    </t-tooltip>
    <t-tooltip v-if="!embeddedMode && isTruncated" :content="$t('chat.truncatedHint')" placement="top">
      <t-button size="small" variant="outline" shape="round" class="fallback-icon-btn">
        <ChatActionIcon name="info-circle" />
      </t-button>
    </t-tooltip>
    <ChatRequestInfoButton
      v-if="showRequestInfo && isConversationDone"
      :session="session"
      :session-id="sessionId"
    />
    <transition name="follow-up-toolbar-loading">
      <span
        v-if="!embeddedMode && followUpLoading"
        class="answer-toolbar__follow-up-loading"
        role="status"
        aria-live="polite"
      >
        <t-icon name="lightbulb" />
        <span class="answer-toolbar__follow-up-label">{{ t('chat.followUpQuestionsLoading') }}</span>
      </span>
    </transition>
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n';
import ChatActionIcon from '@/components/ChatActionIcon.vue';
import ChatRequestInfoButton from '@/components/ChatRequestInfoButton.vue';

const { t } = useI18n();

defineProps<{
  session: Record<string, unknown>;
  sessionId?: string;
  canFork: boolean;
  canRewind: boolean;
  forkTooltip: string;
  rewindTooltip: string;
  embeddedMode?: boolean;
  readOnly?: boolean;
  hasArtifacts: boolean;
  artifactsCollecting: boolean;
  artifactButtonCollecting: boolean;
  artifactArrived: boolean;
  artifactCount: number;
  isFallback?: boolean;
  isTruncated?: boolean;
  showRequestInfo: boolean;
  isConversationDone: boolean;
  followUpLoading?: boolean;
}>();

const emit = defineEmits<{
  (event: 'fork'): void;
  (event: 'rewind'): void;
  (event: 'copy'): void;
  (event: 'add-to-knowledge'): void;
  (event: 'open-artifacts'): void;
  (event: 'artifact-arrive-end'): void;
}>();
</script>
