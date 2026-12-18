import type { StreamResponseType } from './streamTypes'

/**
 * Coarse semantic category for SSE stream events. Mirrors
 * `internal/types/stream_category.go` so frontend timelines and stream handlers
 * can route by family instead of enumerating all 33 wire event names.
 */
export type StreamEventCategory =
  | 'content'
  | 'step'
  | 'interaction'
  | 'background'
  | 'lifecycle'

export const STREAM_RESPONSE_CATEGORY_MAP: Record<StreamResponseType, StreamEventCategory> = {
  answer: 'content',
  references: 'content',
  thinking: 'content',
  reflection: 'content',
  memory_recalled: 'content',

  progress: 'step',
  tool_call: 'step',
  tool_result: 'step',
  install_output: 'step',
  command_output: 'step',
  agent_query: 'step',
  artifacts_pending: 'step',

  tool_approval_required: 'interaction',
  tool_approval_resolved: 'interaction',
  agent_prompt_required: 'interaction',
  agent_prompt_resolved: 'interaction',
  mcp_oauth_required: 'interaction',
  mcp_oauth_resolved: 'interaction',
  install_prompt: 'interaction',

  work_started: 'background',
  work_event: 'background',
  work_finished: 'background',
  collaboration_status: 'background',

  session_title: 'lifecycle',
  run_suspended: 'lifecycle',
  run_resumed: 'lifecycle',
  steer: 'lifecycle',
  user_message_injected: 'lifecycle',
  context_compacted: 'lifecycle',
  complete: 'lifecycle',
  error: 'lifecycle',
  stop: 'lifecycle',
  heartbeat: 'lifecycle',
}

export function classifyStreamResponseType(type: StreamResponseType): StreamEventCategory {
  return STREAM_RESPONSE_CATEGORY_MAP[type]
}

/**
 * Reports whether an SSE response type belongs exclusively to the agent
 * timeline pipeline (as opposed to shared quick-answer/chat lifecycle frames).
 */
export function isAgentOnlyStreamResponse(type: StreamResponseType): boolean {
  const category = classifyStreamResponseType(type)
  if (category === 'background') return true
  if (category === 'interaction') return type !== 'install_prompt'
  if (category === 'step') return type !== 'agent_query' && type !== 'install_output'
  return (
    type === 'thinking' ||
    type === 'reflection' ||
    type === 'context_compacted' ||
    type === 'user_message_injected' ||
    type === 'run_suspended' ||
    type === 'run_resumed'
  )
}
