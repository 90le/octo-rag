import type { CollaborationMode } from '@/api/chat/collaboration'
import type { ExpertPolicy } from '@/api/expertPolicy'

// The policy is a ceiling, not proof of membership, delivery or an enabled Bot.
export function collaborationSummary(mode: CollaborationMode, policy: ExpertPolicy) {
  const restricted = policy.mode === 'disabled' || policy.strategy === 'local_only'
    || (policy.mode === 'selected' && !policy.target_ids.length)
  // No restriction row can mean legacy inheritance. The internal mode
  // alone does not establish whether source-level access remains.
  if (!restricted && (!Number.isSafeInteger(policy.revision) || policy.revision < 1)) return 'unconfirmed'
  const external = !restricted && policy.revision > 0
  if (mode === 'off') return external ? 'directConsult' : 'bothOff'
  if (mode === 'required') return external ? 'requiredConsult' : 'requiredLocal'
  return external ? 'autoConsult' : 'autoLocal'
}
