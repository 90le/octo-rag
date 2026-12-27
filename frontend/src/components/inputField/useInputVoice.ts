import { computed, nextTick, watch, type ComputedRef, type Ref } from 'vue';
import type { CustomAgentConfig } from '@/api/agent';
import { transcribeVoice } from '../../api/chat';
import { isVoiceInputSupported, useVoiceInput, type VoiceInputError } from '../../composables/useVoiceInput';
import type { useAuthStore } from '@/stores/auth';
import type { useSettingsStore } from '@/stores/settings';
import { createHoldToTalk, voiceHotkeyLabel } from '../../utils/voiceHotkey';

export interface UseInputVoiceParams {
  props: { embeddedMode: boolean; sessionId?: string };
  query: Ref<string>;
  isComposing: Ref<boolean>;
  hasAgentConfig: ComputedRef<boolean>;
  currentAgentConfig: ComputedRef<Partial<CustomAgentConfig>>;
  selectedAgentId: ComputedRef<string>;
  settingsStore: ReturnType<typeof useSettingsStore>;
  mentionAuth: ReturnType<typeof useAuthStore>;
  locale: Ref<string>;
  t: (key: string) => string;
  getTextareaEl: () => HTMLTextAreaElement | null;
  MessagePlugin: { info: (msg: string) => void; warning: (msg: string) => void };
}

export function useInputVoice({
  props,
  query,
  isComposing,
  hasAgentConfig,
  currentAgentConfig,
  selectedAgentId,
  settingsStore,
  mentionAuth,
  locale,
  t,
  getTextareaEl,
  MessagePlugin,
}: UseInputVoiceParams) {
  // 语音输入：复用智能体的「音频上传 + ASR 模型」配置
  const voiceInputSupported = isVoiceInputSupported();
  const showVoiceButton = computed(() => {
    if (props.embeddedMode || !voiceInputSupported || !hasAgentConfig.value) return false;
    const config = currentAgentConfig.value;
    return config?.audio_upload_enabled === true && !!config?.asr_model_id;
  });
  const voiceHotkeyText = voiceHotkeyLabel();
  // Where the transcript lands: the caret when recording started, else the end.
  let voiceInsertRange: { start: number; end: number } | null = null;

  const insertVoiceText = (text: string) => {
    const current = query.value;
    const range = voiceInsertRange ?? { start: current.length, end: current.length };
    const start = Math.min(range.start, current.length);
    const end = Math.min(Math.max(range.end, start), current.length);
    const before = current.slice(0, start);
    const after = current.slice(end);
    const lead = before && !/\s$/.test(before) && !/^[\u3000-\u303f\uff00-\uffef]/.test(text) ? ' ' : '';
    const inserted = lead + text;
    query.value = before + inserted + after;
    voiceInsertRange = null;
    nextTick(() => {
      const textarea = getTextareaEl();
      if (!textarea) return;
      textarea.focus({ preventScroll: true });
      const caret = before.length + inserted.length;
      textarea.setSelectionRange(caret, caret);
    });
  };

  const voiceErrorMessages: Record<VoiceInputError, string> = {
    unsupported: 'input.voiceUnsupported',
    insecure: 'input.voiceInsecureContext',
    permission: 'input.voicePermissionDenied',
    device: 'input.voiceDeviceError',
    decode: 'input.voiceDecodeError',
    transcribe: 'input.voiceTranscribeFailed',
    empty: 'input.voiceEmptyResult',
    releasedEarly: 'input.voiceReleasedEarly',
  };

  const voiceInput = useVoiceInput({
    target: () => showVoiceButton.value
      ? {
        agentId: selectedAgentId.value,
        agentSourceTenantId: settingsStore.selectedAgentSourceTenantId ?? undefined,
        locale: locale.value,
      }
      : null,
    transcribe: async (wav, target) => {
      const res = await transcribeVoice(wav, target.agentId, target.agentSourceTenantId, target.locale);
      return res?.data?.text ?? '';
    },
    onText: insertVoiceText,
    onError: (error, detail) => {
      if (detail) console.warn('[voice input]', error, detail);
      const message = t(voiceErrorMessages[error]);
      if (error === 'empty' || error === 'releasedEarly') MessagePlugin.info(message);
      else MessagePlugin.warning(message);
    },
  });
  const voiceState = voiceInput.state;
  const voiceElapsedText = computed(() => {
    const seconds = Math.floor(voiceInput.elapsedMs.value / 1000);
    return `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, '0')}`;
  });

  const startVoiceInput = () => {
    if (!showVoiceButton.value || voiceState.value !== 'idle') return;
    const textarea = getTextareaEl();
    voiceInsertRange = textarea && document.activeElement === textarea
      ? { start: textarea.selectionStart, end: textarea.selectionEnd }
      : null;
    void voiceInput.start();
  };
  const stopVoiceInput = () => voiceInput.stop();

  const voiceHotkeyAllowed = () => {
    if (!showVoiceButton.value || voiceState.value !== 'idle') return false;
    const textarea = getTextareaEl();
    if (!textarea?.isConnected || textarea.offsetParent === null) return false;
    const active = document.activeElement as HTMLElement | null;
    if (active && active !== textarea && active !== document.body) {
      if (active.closest('[role="dialog"], .t-dialog, .t-drawer')) return false;
      if (active.isContentEditable || ['INPUT', 'TEXTAREA', 'SELECT'].includes(active.tagName)) return false;
    }
    return !isComposing.value;
  };
  const voiceHold = createHoldToTalk({
    enabled: voiceHotkeyAllowed,
    onStart: startVoiceInput,
    onStop: stopVoiceInput,
  });
  const onVoiceKeydown = (e: KeyboardEvent) => voiceHold.keydown(e);
  const onVoiceKeyup = (e: KeyboardEvent) => voiceHold.keyup(e);
  const onVoiceWindowBlur = () => voiceHold.release();
  const onVoiceVisibilityChange = () => {
    if (document.visibilityState === 'hidden') voiceHold.release();
  };

  const onVoiceButtonPointerDown = (e: PointerEvent) => {
    if (e.button !== 0) return;
    e.preventDefault();
    (e.currentTarget as HTMLElement)?.setPointerCapture?.(e.pointerId);
    startVoiceInput();
  };
  const onVoiceButtonPointerUp = () => stopVoiceInput();

  // A transcript belongs to the composer context in which it was recorded, not
  // whichever session/agent happens to be selected when ASR finishes.
  watch(() => [
    props.sessionId, selectedAgentId.value, settingsStore.selectedAgentSourceTenantId,
    mentionAuth.user?.id, mentionAuth.selectedTenantId, mentionAuth.tenant?.id,
    showVoiceButton.value,
  ], () => {
    voiceInput.cancel();
    voiceHold.release();
    voiceInsertRange = null;
  }, { flush: 'sync' });

  return {
    showVoiceButton,
    voiceHotkeyText,
    voiceState,
    voiceElapsedText,
    voiceInput,
    voiceHold,
    onVoiceKeydown,
    onVoiceKeyup,
    onVoiceWindowBlur,
    onVoiceVisibilityChange,
    onVoiceButtonPointerDown,
    onVoiceButtonPointerUp,
  };
}
