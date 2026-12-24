import type {
  CollaborationConfig, CollaborationPolicyField, CollaborationPolicyValue, CollaborationPolicyView,
} from '@/api/chat/collaboration'

export const collaborationPolicyFields: CollaborationPolicyField[] = [
  'mode', 'max_concurrency', 'timeout_seconds', 'model_call_limit', 'token_limit', 'cost_limit',
]

export function policyExplicitFields(team: CollaborationConfig): CollaborationPolicyField[] {
  const fields = new Set<CollaborationPolicyField>(team.policy_explicit ?? [])
  for (const field of collaborationPolicyFields) {
    if (field === 'mode' && team.mode) fields.add(field)
    if (field === 'max_concurrency' && team.max_concurrency != null) fields.add(field)
    if (field === 'timeout_seconds' && team.timeout_seconds != null) fields.add(field)
    if (field === 'model_call_limit' && team.model_call_limit != null) fields.add(field)
    if (field === 'token_limit' && team.token_limit != null) fields.add(field)
    if (field === 'cost_limit' && team.cost_limit_micros != null) fields.add(field)
  }
  return collaborationPolicyFields.filter(field => fields.has(field))
}

export function withV14Policy(team: CollaborationConfig, fields?: CollaborationPolicyField[]): CollaborationConfig {
  return {
    ...team,
    policy_version: 1,
    policy_explicit: fields ?? policyExplicitFields(team),
  }
}

export function policyValueEqual(a?: CollaborationPolicyValue, b?: CollaborationPolicyValue): boolean {
  if (!a || !b) return a === b
  return (a.mode ?? '') === (b.mode ?? '')
    && (a.value ?? 0) === (b.value ?? 0)
    && (a.currency ?? '') === (b.currency ?? '')
    && (a.state === 'limited') === (b.state === 'limited')
    && (a.deadline ?? '') === (b.deadline ?? '')
}

// Verify the saved runtime projection against the server preview. Stored
// differences may legitimately update after a save, but effective values must
// not change without explanation.
export function sameEffectivePolicy(a: CollaborationPolicyView | null | undefined,
  b: CollaborationPolicyView | null | undefined): boolean {
  if (!a || !b) return false
  return policyValueEqual(a.mode, b.mode)
    && policyValueEqual(a.max_concurrency, b.max_concurrency)
    && policyValueEqual(a.timeout_seconds, b.timeout_seconds)
    && policyValueEqual(a.model_call_limit, b.model_call_limit)
    && policyValueEqual(a.token_limit, b.token_limit)
    && policyValueEqual(a.cost_limit, b.cost_limit)
}

export function policyUnlimited(value?: CollaborationPolicyValue): boolean {
  return !value || value.state !== 'limited' || !value.value
}
