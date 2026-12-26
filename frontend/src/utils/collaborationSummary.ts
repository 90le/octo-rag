import type { CollaborationMode } from '@/api/chat/collaboration'
import type {
  ExpertPolicy,
  ExpertPolicyInput,
  ExpertStrategy,
  LegacyExpertStrategy,
  PolicyOwner,
} from '@/api/expertPolicy'
import type { RelayTarget } from '@/api/octoRelay'

export const policyModes = ['inherit', 'selected', 'disabled'] as const
export const policyStrategies = ['inherit', 'auto', 'local_first', 'joint', 'local_only'] as const

const acceptedPolicyStrategies = new Set<string>([...policyStrategies, 'explicit'])

export function normalizeExpertStrategy(strategy: LegacyExpertStrategy): ExpertStrategy {
  return strategy === 'explicit' ? 'auto' : strategy
}

function permitsConsultation(policy: ExpertPolicyInput): boolean {
  return policy.mode !== 'disabled' && normalizeExpertStrategy(policy.strategy) !== 'local_only'
    && (policy.mode !== 'selected' || policy.target_ids.length > 0)
}

// Keep the exact restrictions from the server, never turn malformed selections
// into inherited access or silently replace a missing revision with zero.
export function checkedPolicy(kind: PolicyOwner, response: { success: boolean; data: ExpertPolicyInput }): ExpertPolicy {
  const p = response?.data
  if (response?.success !== true || !p || !Number.isSafeInteger(p.revision) || p.revision < 0
    || !policyModes.includes(p.mode) || !acceptedPolicyStrategies.has(p.strategy)
    || !Array.isArray(p.target_ids) || p.target_ids.length > 500
    || (p.mode === 'selected') !== (p.target_ids.length > 0)
    || p.target_ids.some(id => typeof id !== 'string' || !id || id.trim() !== id)
    || new Set(p.target_ids).size !== p.target_ids.length
    || (kind === 'scope' && (p.strategy !== 'inherit' || p.external_enabled !== undefined))
    || (p.external_enabled !== undefined && p.external_enabled !== permitsConsultation(p))) {
    throw new Error('Invalid consultation policy')
  }
  return policyPayload(kind, p)
}

export function policyPayload(kind: PolicyOwner, policy: ExpertPolicyInput): ExpertPolicy {
  const body: ExpertPolicy = {
    revision: policy.revision, mode: policy.mode,
    target_ids: policy.mode === 'selected' ? [...policy.target_ids].sort() : [],
    strategy: kind === 'scope' ? 'inherit' : normalizeExpertStrategy(policy.strategy),
  }
  // Negotiate via the GET response. Old servers reject unknown fields.
  if (kind === 'agent' && policy.external_enabled !== undefined) body.external_enabled = permitsConsultation(body)
  return body
}

export function matchingPolicy(expected: ExpertPolicyInput, actual: ExpertPolicyInput): boolean {
  return expected.revision === actual.revision && expected.mode === actual.mode &&
    normalizeExpertStrategy(expected.strategy) === normalizeExpertStrategy(actual.strategy) &&
    expected.external_enabled === actual.external_enabled &&
    expected.target_ids.length === actual.target_ids.length &&
    expected.target_ids.every((id, i) => id === actual.target_ids[i])
}

// The catalog can disprove availability, never establish the caller's rights.
export function availablePolicyTargets(policy: ExpertPolicyInput, rows: RelayTarget[], scope?: string): number {
  if (!permitsConsultation(policy) || policy.external_enabled === false) return 0
  const selected = new Set(policy.target_ids)
  return rows.filter(row => row.enabled && (policy.mode === 'inherit' || selected.has(row.id))
    && (scope ? row.scope_ids?.includes(scope) : !!row.scope_ids?.length)).length
}

// Describes the configured ceiling only. A revision is a concurrency guard,
// never evidence that a particular employee can contact a product Bot.
export function collaborationSummary(mode: CollaborationMode, policy: ExpertPolicyInput, draft = false) {
  const external = permitsConsultation(policy) && policy.external_enabled !== false
  if (external && (!Number.isSafeInteger(policy.revision) || policy.revision < 0 ||
    (!draft && policy.revision === 0 && policy.external_enabled === undefined))) return 'unconfirmed'
  if (mode === 'off') return external ? 'directConsult' : 'bothOff'
  if (mode === 'required') return external ? 'requiredConsult' : 'requiredLocal'
  return external ? 'autoConsult' : 'autoLocal'
}
