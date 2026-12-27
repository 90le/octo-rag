import type { Ref } from 'vue'
import type {
  AgentQueryStreamEvent,
  ChatMessage,
  ChatStreamChunk,
  ChatTimelineEvent,
  CollaborationStatus,
  CollaborationTaskStatus,
  MemoryRecalledStreamEvent,
  ReferencesStreamEvent,
  StreamKnowledgeReference,
  TokenUsage,
} from '@/api/chat/streamTypes'
import type { PageActionPrompt } from '@/utils/pageActionResponder'

export type {
  AgentQueryStreamEvent,
  ChatMessage,
  ChatStreamChunk,
  ChatTimelineEvent,
  CollaborationStatus,
  CollaborationTaskStatus,
  MemoryRecalledStreamEvent,
  ReferencesStreamEvent,
  StreamKnowledgeReference,
  TokenUsage,
}

export type MessageUpdatePayload =
  | ChatMessage
  | (ChatStreamChunk & { is_completed?: boolean })

export interface UseChatStreamHandlerOptions {
  messagesList: ChatMessage[]
  loading: Ref<boolean>
  isReplying: Ref<boolean>
  currentAssistantMessageId: Ref<string>
  fullContent: Ref<string>
  isAgentStreamSession: () => boolean
  scrollToBottom: (force?: boolean) => void
  onReplyComplete?: (content: string) => void
  onTurnComplete?: (message: ChatMessage) => void
  onError?: (message: string) => void
  /** Main chat: keep the last incomplete message reactive for continue-stream. */
  preserveIncompleteStreamReactive?: boolean
  isFirstEnter?: Ref<boolean>
  scrollContainer?: Ref<HTMLElement | null>
  onAfterMsgList?: () => void | Promise<void>
  onAgentQuery?: (
    data: AgentQueryStreamEvent,
    existingMessage: ChatMessage | undefined,
    created: boolean,
  ) => void
  onMessageCreated?: (message: ChatMessage) => void
  onMessageUpdated?: (message: ChatMessage, payload?: MessageUpdatePayload) => void
  onAgentAnswerDone?: (message: ChatMessage) => void
  onAgentChunkBound?: (message: ChatMessage, created: boolean) => void
  onUserMessageInjected?: (steerId: string) => void
  /** The assistant asks to read or fill the page; answered by the page, not shown. */
  onPageAction?: (prompt: PageActionPrompt) => void
  /** Remote or local stop: the composer overlay must drop server-discarded items. */
  onGenerationStopped?: () => void
  debug?: boolean
}

export interface DurablePromptRequest extends Record<string, unknown> {
  question?: string
  service_name?: string
  mcp_tool_name?: string
  description?: string
  args?: unknown
  grant_scope?: string
  grant_lapsed?: string
}

export interface DurablePromptResponse extends Record<string, unknown> {
  approved?: boolean
  declined?: boolean
  reason?: string
  modified_args?: unknown
}

export interface DurablePromptRecord {
  id?: string
  kind?: string
  status?: string
  created_at?: string
  expires_at?: string | null
  close_reason?: string
  delegated_task?: string
  tool_call_id?: string
  request?: DurablePromptRequest
  response?: DurablePromptResponse
}

export interface TurnIndex {
  message: ChatMessage
  id: string
  rows: number
  stream: ChatTimelineEvent[] | undefined
  offset: number
  prompts: Map<string, ChatTimelineEvent>
  output: Map<string, ChatTimelineEvent>
  oauth: ChatTimelineEvent[]
}
