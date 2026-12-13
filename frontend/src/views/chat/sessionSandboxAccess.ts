import type { ChatSessionDetail } from '@/api/chat/streamTypes'

/** Match the exact descriptions written by the legacy Octo session creators.
 * A description can restrict Web tools, never grant a session access. */
export function sessionIMPlatform(session?: ChatSessionDetail | null) {
  const platform = session?.im_platform?.trim().toLowerCase() || session?.im_origin?.platform?.trim().toLowerCase()
  if (platform) return platform
  const description = session?.description?.trim()
  if (session?.can_continue === true || description === 'Auto-created from octo IM integration'
    || description === 'Thread-based session from octo IM') return 'octo'
  return undefined
}

/** A writable Web composer may continue an IM transcript. That grants
 * neither a Web machine nor permission to probe one. Server checks remain
 * authoritative even when this older-client fallback cannot see the origin. */
export function canUseWebSandbox(
  sessionId: string,
  session: ChatSessionDetail | null,
  mode: string,
  embedded: boolean,
  history: 'pending' | 'loaded' | 'im',
): boolean {
  if (embedded || mode !== 'web' || !sessionId || session?.id !== sessionId) return false
  if (sessionIMPlatform(session) || session.im_origin || session.owner_auth_source?.trim().toLowerCase() === 'im'
    || history === 'im') return false
  if (session.web_sandbox_allowed !== undefined) return session.web_sandbox_allowed === true
  // Older servers do not send a decision. Wait for the first history page.
  return history === 'loaded'
}
