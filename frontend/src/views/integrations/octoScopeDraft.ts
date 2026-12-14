import type { OctoConfigurationSnapshot, OctoScopeConfiguration } from '@/api/octo'

export const scopeFlags = {
  inherit_parent: '继承主群查询', allow_knowledge_creation: '允许本区管理者建库',
  aggregate_child_issues: '汇总子区问题', allow_public_web: '允许本区公网搜索',
  member_questions_enabled: '本区成员可提问',
}
export type ScopeFlag = keyof typeof scopeFlags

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
  for (const key of Object.keys(scopeFlags) as ScopeFlag[]) {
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
