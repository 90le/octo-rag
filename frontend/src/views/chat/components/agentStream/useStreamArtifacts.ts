import { computed, ref } from 'vue';
import { useArtifactArriveMotion } from '@/composables/useArtifactArriveMotion';
import { useChatSandboxPanel } from '@/composables/useChatSandboxPanel';
import { persistedAssistantId } from '@/utils/steerStreamFork';
import { isCollectingSkillArtifacts } from '@/utils/skillArtifacts';
import type { ProtectedFileAccessContext } from '@/utils/protectedFileAccess';

export interface UseStreamArtifactsOptions {
  props: {
    session?: Record<string, any>;
    sessionId?: string;
    embeddedMode?: boolean;
    embedChannelId?: string;
    embedToken?: string;
    artifactsInDrawer?: boolean;
    readOnly?: boolean;
    channelArtifact?: boolean;
  };
  t: (key: string) => string;
}

export function resolveAssistantMessageId(session?: Record<string, any>): string {
  return String(session?.assistant_message_id || session?.id || '').trim();
}

export function useStreamArtifacts({ props, t }: UseStreamArtifactsOptions) {
  const protectedFileAccess = computed<ProtectedFileAccessContext | undefined>(() => {
    if (props.embeddedMode && props.embedChannelId && props.embedToken) {
      return { mode: 'embed', channelId: props.embedChannelId, token: props.embedToken };
    }
    const messageId = resolveAssistantMessageId(props.session);
    if (props.sessionId && messageId) {
      return { mode: 'message', sessionId: props.sessionId, messageId };
    }
    return undefined;
  });

  const showArtifactDrawer = ref(false);
  const sandboxPanel = useChatSandboxPanel();
  const useArtifactDrawer = computed(
    () => props.artifactsInDrawer || props.embeddedMode || props.readOnly || props.channelArtifact || !sandboxPanel,
  );
  const artifactList = computed(() => {
    if (props.session?.collaborationStatus?.no_files) return [];
    const list = (props.session?.artifacts as any[]) || [];
    return list.map((a, i) => ({ index: i, ...a }));
  });
  const liveArtifacts = computed(() => artifactList.value.filter((a) => !a.deleted_at));
  const hasArtifacts = computed(() => liveArtifacts.value.length > 0);
  const artifactCount = computed(() => liveArtifacts.value.length);
  const { artifactArrived, onArtifactArriveEnd } = useArtifactArriveMotion(artifactCount);
  const artifactsCollecting = computed(
    () => !props.session?.collaborationStatus?.no_files && isCollectingSkillArtifacts(props.session as any),
  );
  const artifactButtonCollecting = computed(() => artifactsCollecting.value && !hasArtifacts.value);
  const sessionIdForArtifacts = computed(() => props.sessionId ?? '');
  const messageIdForArtifacts = computed(() =>
    persistedAssistantId(props.session) || String(props.session?.request_id || ''),
  );
  const artifactPreviewIndex = ref<number | null>(null);

  function openArtifactDrawer(previewIndex: number | null = null) {
    if (!hasArtifacts.value) return;
    if (sandboxPanel && !useArtifactDrawer.value) {
      if (previewIndex == null) {
        sandboxPanel.toggleArtifacts(messageIdForArtifacts.value);
      } else {
        sandboxPanel.open('artifacts', {
          messageId: messageIdForArtifacts.value,
          previewIndex,
        });
      }
      return;
    }
    artifactPreviewIndex.value = previewIndex;
    showArtifactDrawer.value = true;
  }

  const artifactRefContext = computed(() => {
    const sessionId = sessionIdForArtifacts.value;
    const messageId = messageIdForArtifacts.value;
    if (!sessionId || !messageId) return null;
    return { sessionId, messageId, channelArtifact: props.channelArtifact || props.readOnly };
  });

  const artifactRefLabels = computed(() => ({
    previewHint: t('agent.artifactDrawer.inlinePreviewHint'),
    missingHint: t('agent.artifactDrawer.inlineMissing'),
    deletedHint: t('agent.artifactDrawer.inlineDeleted'),
  }));

  return {
    protectedFileAccess,
    showArtifactDrawer,
    useArtifactDrawer,
    artifactList,
    liveArtifacts,
    hasArtifacts,
    artifactCount,
    artifactArrived,
    onArtifactArriveEnd,
    artifactsCollecting,
    artifactButtonCollecting,
    sessionIdForArtifacts,
    messageIdForArtifacts,
    artifactPreviewIndex,
    openArtifactDrawer,
    artifactRefContext,
    artifactRefLabels,
  };
}
