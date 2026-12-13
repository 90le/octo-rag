import { computed, nextTick, onScopeDispose, reactive, ref, watch, type Ref } from 'vue';
import { useI18n } from 'vue-i18n';
import { MessagePlugin } from 'tdesign-vue-next/es/message';
import { useAuthStore } from '@/stores/auth';
import { sendOctoManualReply, relayMessageToOcto } from '@/api/chat/index';
import type { ChatMessage, ChatSessionDetail } from '@/api/chat/streamTypes';

export const MAX_REPLY_BYTES = 20_000;
export const MAX_REPLY_FILES = 5;
const MAX_FILE_BYTES = 20 * 1024 * 1024;

interface OctoReplyResponse {
    success: boolean;
    data?: {
        message?: ChatMessage & { session_id?: string };
        sent_files?: unknown[];
        file_errors?: unknown[];
    };
    sent_files?: unknown[];
    status?: number;
}

interface Options {
    sessionId: Readonly<Ref<string>>;
    currentSession: Readonly<Ref<Pick<ChatSessionDetail, 'id' | 'im_origin' | 'tenant_id'> | null>>;
    canReply: Readonly<Ref<boolean>>;
    isReplying: Readonly<Ref<boolean>>;
    messagesList: ChatMessage[];
    resolveAssistantMessageId: (message: ChatMessage) => string | undefined;
    isAwaitingInput: (message: ChatMessage) => boolean;
    scrollToBottom: () => void;
}

// request.ts flattens non-2xx responses. Keep compatibility with a raw HTTP
// error, but never display remote error strings, delivery receipts or headers.
function failureDetails(error: unknown) {
    const err = error as OctoReplyResponse & { response?: { status?: number; data?: OctoReplyResponse } };
    const body = err?.response?.data ?? err;
    const status = err?.response?.status ?? err?.status;
    const sent = body?.sent_files ?? body?.data?.sent_files;
    return {
        sent: Array.isArray(sent) ? sent.length : undefined,
        denied: status === 401 || status === 403,
        alreadyRelayed: status === 409,
        rejected: !!status && status >= 400 && status < 500 && status !== 408,
    };
}

export function useOctoSessionReply({
    sessionId, currentSession, canReply, isReplying, messagesList, resolveAssistantMessageId, isAwaitingInput, scrollToBottom,
}: Options) {
    const auth = useAuthStore();
    const { t } = useI18n();
    const accessDenied = ref(false);
    watch(currentSession, () => { accessDenied.value = false; }, { flush: 'sync' });
    const replyOrigin = computed(() => {
        const session = currentSession.value;
        const origin = session?.im_origin;
        if (accessDenied.value || !canReply.value || !auth.isLoggedIn || !sessionId.value || session?.id !== sessionId.value) return;
        if (session.tenant_id != null && String(session.tenant_id) !== String(auth.effectiveTenantId)) return;
        if (origin?.platform === 'octo' && origin.can_reply_octo === true) return origin;
    });
    const octoReplyMode = ref<'ai' | 'manual'>('ai');
    const manualMode = computed(() => !!replyOrigin.value && octoReplyMode.value === 'manual');
    const autoRelayToOcto = ref(false);
    const octoManualDraft = ref('');
    const octoManualFiles = ref<File[]>([]);
    const sendingOctoManual = ref(false);
    const encoder = new TextEncoder();
    const allowedFile = (file: File) => file.size > 0 && file.size <= MAX_FILE_BYTES;
    const draftBytes = computed(() => {
        const text = octoManualDraft.value.trim();
        // Multipart fields use CRLF on the wire. JSON preserves the original
        // line endings. The bridge checks UTF-8 bytes after decoding either.
        const body = octoManualFiles.value.length ? text.replace(/\r\n|[\r\n]/g, '\r\n') : text;
        return encoder.encode(body).byteLength;
    });
    const reviewRequired = ref('');
    const canSendManual = computed(() => !!replyOrigin.value && !sendingOctoManual.value && !reviewRequired.value
        && octoManualFiles.value.length <= MAX_REPLY_FILES && octoManualFiles.value.every(allowedFile)
        && draftBytes.value <= MAX_REPLY_BYTES && (draftBytes.value > 0 || octoManualFiles.value.length > 0));
    const relayStates = reactive(new Map<string, 'sending' | 'review' | 'relayed' | 'partial'>());
    const scheduled = new Set<ReturnType<typeof setTimeout>>();
    let generation = 0;
    let draftRevision = 0;
    let disposed = false;
    let webTurn: ChatMessage | undefined;
    let filePicker: HTMLInputElement | undefined;
    watch(octoManualDraft, () => { draftRevision++; }, { flush: 'sync' });

    const clearScheduled = () => {
        scheduled.forEach(timer => clearTimeout(timer));
        scheduled.clear();
    };
    // A visit is shorter than a session: leaving A and returning to A must
    // invalidate delayed sends as well as replies to already submitted requests.
    const invalidate = () => {
        generation++;
        webTurn = undefined;
        filePicker = undefined;
        clearScheduled();
        relayStates.clear();
        octoReplyMode.value = 'ai';
        autoRelayToOcto.value = false;
        octoManualDraft.value = '';
        octoManualFiles.value = [];
        sendingOctoManual.value = false;
        reviewRequired.value = '';
    };
    watch([
        sessionId, () => auth.currentUserId, () => auth.effectiveTenantId, () => auth.currentTenantRole,
        () => !!replyOrigin.value, () => replyOrigin.value?.channel_id, () => replyOrigin.value?.chat_type,
        () => replyOrigin.value?.group_id, () => replyOrigin.value?.subarea_id, () => replyOrigin.value?.user_uid,
    ], invalidate, { flush: 'sync' });
    watch(autoRelayToOcto, enabled => { if (!enabled) clearScheduled(); }, { flush: 'sync' });
    onScopeDispose(() => { disposed = true; invalidate(); });

    const beginOctoWebTurn = (userMessage: ChatMessage) => {
        webTurn = replyOrigin.value && userMessage.role === 'user' ? userMessage : undefined;
    };

    const pickFiles = (input: HTMLInputElement | null) => {
        if (disposed || !input || !replyOrigin.value) return;
        filePicker = input;
        input.click();
    };

    const onOctoManualFilesPicked = (ev: Event) => {
        const input = ev.target as HTMLInputElement;
        const picked = Array.from(input.files || []);
        input.value = '';
        if (disposed || !replyOrigin.value || input !== filePicker) return;
        filePicker = undefined;
        for (const f of picked) {
            if (octoManualFiles.value.length >= MAX_REPLY_FILES) {
                MessagePlugin.warning(t('octoReply.fileLimit', { count: MAX_REPLY_FILES }));
                break;
            }
            if (!allowedFile(f)) {
                MessagePlugin.warning(t('octoReply.invalidFile', { name: f.name }));
                continue;
            }
            octoManualFiles.value.push(f);
        }
    };

    const removeOctoManualFile = (idx: number) => {
        octoManualFiles.value.splice(idx, 1);
    };

    const handleSendOctoManual = async () => {
        if (disposed || !canSendManual.value) return;
        const target = sessionId.value;
        const visit = generation;
        const revision = draftRevision;
        const content = octoManualDraft.value.trim();
        const files = [...octoManualFiles.value];
        // A draft can change during upload, even back to the same string.
        // Match files by identity, never by name or by their current index.
        const consumeSent = (count: number) => {
            if (draftRevision === revision) octoManualDraft.value = '';
            for (const file of files.slice(0, count)) {
                const index = octoManualFiles.value.indexOf(file);
                if (index !== -1) removeOctoManualFile(index);
            }
        };
        sendingOctoManual.value = true;
        try {
            const res = await sendOctoManualReply(target, content, true, files) as OctoReplyResponse;
            if (visit !== generation) return;
            const message = res?.data?.message;
            if (!res?.success) throw res;
            if (!message || (message.session_id && message.session_id !== target)) {
                reviewRequired.value = t('octoReply.unknown');
                return;
            }
            messagesList.push({
                id: message.id,
                content: message.content ?? content,
                created_at: message.created_at,
                role: 'assistant',
                is_completed: true,
                channel: 'octo_manual',
            });
            consumeSent(files.length);
            MessagePlugin.success(t('octoReply.sent', { count: files.length }));
            nextTick(() => { if (visit === generation) scrollToBottom(); });
        } catch (error) {
            if (visit !== generation) return;
            const { sent, denied, rejected } = failureDetails(error);
            if (denied) {
                accessDenied.value = true;
                MessagePlugin.error(t('octoReply.denied'));
            } else if (files.length && sent !== undefined && sent < files.length && (content || sent)) {
                // The bridge sends text first, then files in order. Even [] on
                // an attachment failure confirms that any body was delivered.
                consumeSent(sent);
                reviewRequired.value = content
                    ? t('octoReply.partialBody', { count: sent })
                    : t('octoReply.partialFiles', { count: sent });
            } else if (!rejected) {
                reviewRequired.value = t('octoReply.unknown');
            } else {
                MessagePlugin.error(t('octoReply.rejected'));
            }
        } finally {
            if (visit === generation) sendingOctoManual.value = false;
        }
    };

    const relayState = (message: ChatMessage) => {
        if (!replyOrigin.value || message.role !== 'assistant' || !message.is_completed || isAwaitingInput(message)) return;
        if (message.session_id && message.session_id !== sessionId.value) return;
        if (message.channel === 'octo_manual') return 'manual';
        const id = resolveAssistantMessageId(message);
        if (message.channel === 'octo_relayed') return relayStates.get(id || '') === 'partial' ? 'partial' : 'relayed';
        if (!id || (message.channel && message.channel !== 'web')) return;
        return relayStates.get(id) ?? 'ready';
    };

    const handleRelayToOcto = async (message: ChatMessage, isAuto = false) => {
        if (disposed || !messagesList.includes(message) || relayState(message) !== 'ready') return;
        const target = sessionId.value;
        const visit = generation;
        const msgId = resolveAssistantMessageId(message);
        if (!msgId) return;
        relayStates.set(msgId, 'sending');
        try {
            const res = await relayMessageToOcto(target, msgId, true) as OctoReplyResponse;
            if (visit !== generation) return;
            if (!res?.success) throw res;
            message.channel = 'octo_relayed';
            const failures = res.data?.file_errors?.length ?? 0;
            relayStates.set(msgId, failures ? 'partial' : 'relayed');
            if (failures) {
                MessagePlugin.warning(t('octoReply.failedFiles', { count: failures }));
            } else {
                const count = res.data?.sent_files?.length ?? 0;
                MessagePlugin.success(isAuto ? t('octoReply.autoSent', { count }) : t('octoReply.relaySent', { count }));
            }
        } catch (error) {
            if (visit !== generation) return;
            const { denied, rejected, alreadyRelayed } = failureDetails(error);
            if (denied) {
                accessDenied.value = true;
                MessagePlugin.error(t('octoReply.denied'));
            } else if (alreadyRelayed) {
                message.channel = 'octo_relayed';
                relayStates.set(msgId, 'relayed');
            } else if (rejected) {
                relayStates.delete(msgId);
                MessagePlugin.error(t('octoReply.rejected'));
            } else {
                relayStates.set(msgId, 'review');
                MessagePlugin.warning(t('octoReply.unknown'));
            }
        }
    };

    const acknowledgeRelay = (message: ChatMessage) => {
        const id = resolveAssistantMessageId(message);
        if (id && relayStates.get(id) === 'review') relayStates.delete(id);
    };

    // Wait for the entire agent turn, including persisted sandbox artifacts.
    // A failed upload must not relay an older assistant message from the history.
    watch(isReplying, (now, prev) => {
        if (!prev || now) return;
        const anchor = webTurn;
        webTurn = undefined;
        const start = anchor ? messagesList.indexOf(anchor) : -1;
        if (start < 0 || !autoRelayToOcto.value || !replyOrigin.value) return;
        for (let i = messagesList.length - 1; i > start; i--) {
            const message = messagesList[i];
            if (message.role !== 'assistant' || message.channel === 'octo_manual') continue;
            // A suspended run is not a final response. Do not fall back to an earlier bubble.
            if (isAwaitingInput(message)) webTurn = anchor;
            if (relayState(message) !== 'ready') return;
            const visit = generation;
            const timer = setTimeout(() => {
                if (!scheduled.delete(timer)) return;
                if (visit === generation && autoRelayToOcto.value) void handleRelayToOcto(message, true);
            }, 400);
            scheduled.add(timer);
            break;
        }
    });

    return {
        replyOrigin, manualMode, octoReplyMode, autoRelayToOcto, octoManualDraft, octoManualFiles,
        sendingOctoManual, draftBytes, canSendManual, reviewRequired, pickFiles, onOctoManualFilesPicked,
        removeOctoManualFile, handleSendOctoManual, relayState, acknowledgeRelay, handleRelayToOcto, beginOctoWebTurn,
    };
}

export type OctoSessionReply = ReturnType<typeof useOctoSessionReply>;
