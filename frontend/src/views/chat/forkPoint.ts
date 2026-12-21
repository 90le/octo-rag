import { isInterruptedTurn } from '../../utils/steerStreamFork'

/**
 * Fork affordance rules, kept as a pure function so they can be tested without
 * mounting the chat view.
 *
 * The backend re-derives all of this; this is purely so the UI can show the
 * right button state without an extra round trip.
 *
 * User messages fork *at* the question (history excludes it, composer prefills
 * it). Assistant messages fork *after* the answer (history includes it).
 */

export interface ForkCandidateMessage {
  id?: unknown
  role?: unknown
  is_completed?: unknown
  run_state?: unknown
}

export interface ForkAffordance {
  /** Whether the fork button should be offered on this message at all. */
  canFork: boolean
}

export function resolveForkAffordance(
  messages: ForkCandidateMessage[],
  messageId: string,
): ForkAffordance {
  return { canFork: forkableMessageIds(messages).has(messageId) }
}

/**
 * Every id `resolveForkAffordance` would accept, derived in one pass.
 *
 * The chat template asks for fork affordance once per rendered row, so the
 * per-id form costs two transcript scans per row and re-runs on every streamed
 * token. This computes the same answer for the whole transcript at once.
 */
export function forkableMessageIds(messages: ForkCandidateMessage[]): Set<unknown> {
  const ids = new Set<unknown>()
  // Preserve first-row semantics for duplicate IDs. Even later duplicates
  // must still participate in the session-wide active-turn check.
  const seen = new Set<unknown>()
  for (const message of messages) {
    const interrupted = message.role === 'assistant' && isInterruptedTurn(message)
    if (message.role === 'assistant' && message.is_completed === false && !interrupted) {
      return new Set<unknown>()
    }
    if (seen.has(message.id)) continue
    seen.add(message.id)
    if (!interrupted && (message.role === 'assistant' || message.role === 'user')) ids.add(message.id)
  }
  return ids
}
