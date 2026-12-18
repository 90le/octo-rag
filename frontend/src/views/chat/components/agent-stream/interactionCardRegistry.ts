export type InteractionCardKind =
  | 'tool_approval'
  | 'ask_user'
  | 'mcp_oauth'
  | 'host_review'
  | 'host_approval'

export interface InteractionCardResolutionOptions {
  readOnly: boolean
  embeddedMode: boolean
  showInlineToolApproval: (event: any) => boolean
  showInlineHostApproval: (event: any) => boolean
  isModelReview: (event: any) => boolean
}

/**
 * Resolves which interactive card component should render for a timeline event,
 * or returns null when the event is not an inline interaction card.
 */
export function resolveInteractionCardKind(
  event: any,
  opts: InteractionCardResolutionOptions,
): InteractionCardKind | null {
  if (!event) return null
  if (event.type === 'tool_approval_required' && opts.showInlineToolApproval(event)) {
    return 'tool_approval'
  }
  if (event.type === 'agent_prompt_required' && event.kind === 'ask_user') {
    return 'ask_user'
  }
  if (event.type === 'mcp_oauth_required') {
    return 'mcp_oauth'
  }
  if (!opts.readOnly && !opts.embeddedMode && opts.showInlineHostApproval(event)) {
    return opts.isModelReview(event) ? 'host_review' : 'host_approval'
  }
  return null
}

export function isInteractionCardEvent(
  event: any,
  opts: InteractionCardResolutionOptions,
): boolean {
  return resolveInteractionCardKind(event, opts) !== null
}
