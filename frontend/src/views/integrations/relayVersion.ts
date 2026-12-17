import type { RelayMembership, RelayRule, RelaySimulation, RelayView } from '@/api/octoRelay'

// Only new destinations use the new defaults. Missing fields on an existing
// rule are the original, narrower grant, including when saving a renamed bot.
export function grant(rule: RelayRule) {
  const purpose = rule.purpose ?? ''
  const audience_policy = rule.audience_policy ?? 'strict'
  if (!['', 'consult', 'request'].includes(purpose) || !['strict', 'group'].includes(audience_policy)) {
    throw new Error('Unsupported grant')
  }
  if (rule.consult_expired != null && typeof rule.consult_expired !== 'boolean') throw new Error('Invalid policy')
  if (!purpose && (audience_policy !== 'strict' || rule.consult_expired)) throw new Error('Invalid legacy grant')
  return { purpose, audience_policy, consult_expired: rule.consult_expired === true }
}

export function checkVersion(view: RelayView) {
  if (!Number.isSafeInteger(view.revision) || view.revision < 1 || typeof view.enabled !== 'boolean') throw new Error()
  if (view.rule) grant(view.rule)
  if (view.active_rule) grant(view.active_rule)
  if (view.pending && (!view.enabled || !view.rule || !view.active_rule ||
      !Number.isSafeInteger(view.active_revision) || !view.active_revision || view.active_revision < 1 ||
      view.active_revision >= view.revision)) throw new Error()
}

// A group without trustworthy visibility guarantees can be narrowed to
// the verified roster. The reverse would expand an existing grant.
export function effectiveRule(rule: RelayRule, proof?: RelayMembership): RelayRule {
  const requested = grant(rule).audience_policy
  const effective = proof?.effective_audience_policy ?? requested
  if (effective !== requested && effective !== 'strict') throw new Error('Unexpected audience policy')
  return { ...rule, audience_policy: effective }
}

export function changedFields(before: RelayRule, after: RelayRule) {
  const normalize = (rule: RelayRule) => ({
    ...grant(rule), name: rule.name, short_name: rule.short_name || '', responsibility: rule.responsibility, strategy: rule.strategy,
    business_context: rule.business_context || '', reuse_policy: rule.reuse_policy || 'auto',
    scope_ids: [...rule.scope_ids].sort(), roles: [...rule.roles].sort(), aliases: rule.aliases || [],
    exclusions: rule.exclusions || [], answer_exclusions: rule.answer_exclusions || [],
    positive_examples: rule.positive_examples || [], negative_examples: rule.negative_examples || [],
  })
  const left = normalize(before)
  const right = normalize(after)
  return (Object.keys(left) as (keyof typeof left)[]).filter(key => JSON.stringify(left[key]) !== JSON.stringify(right[key]))
}

// An unsuccessful or unrecognised decision never exposes a model suggestion.
export function proposedQuestion(result: RelaySimulation, evaluatingAgent: boolean) {
  return evaluatingAgent && result.sent === false && result.dry_run === true && result.candidate === true &&
    ['delegate', 'compare', 'local_first'].includes(result.action || '') &&
    result.reason === 'model_choice' &&
    typeof result.proposed_question === 'string' ? result.proposed_question.trim() : ''
}
