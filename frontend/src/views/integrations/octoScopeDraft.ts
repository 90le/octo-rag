import type { OctoConfigurationSnapshot, OctoScopeConfiguration } from '@/api/octo'

export const scopeFlags = [
  'inherit_parent', 'allow_knowledge_creation', 'aggregate_child_issues', 'allow_public_web',
  'member_questions_enabled',
] as const
export type ScopeFlag = typeof scopeFlags[number]

export function scopeDraft(s: OctoConfigurationSnapshot): OctoScopeConfiguration {
  return {
    query_ids: [...s.query_ids], manage_ids: [...s.manage_ids], inherit_parent: s.scope.inherit_parent,
    allow_knowledge_creation: s.scope.allow_knowledge_creation, aggregate_child_issues: s.scope.aggregate_child_issues,
    allow_public_web: s.scope.allow_public_web,
    member_questions_enabled: s.scope.member_questions_enabled ?? true,
  }
}

// Replay only the user's edits. Changes from another administrator to untouched
// grants must survive. The new revision always requires another server preview.
export function restoreScopeDraft(before: OctoScopeConfiguration, draft: OctoScopeConfiguration, current: OctoConfigurationSnapshot) {
  const restored = scopeDraft(current)
  for (const key of scopeFlags) {
    if (before[key] !== draft[key]) restored[key] = draft[key]
  }
  for (const key of ['query_ids', 'manage_ids'] as const) {
    const ids = new Set(restored[key])
    for (const id of before[key]) if (!draft[key].includes(id)) ids.delete(id)
    for (const id of draft[key]) if (!before[key].includes(id)) ids.add(id)
    restored[key] = [...ids]
  }
  return restored
}
