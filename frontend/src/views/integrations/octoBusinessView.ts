import type { OctoScope } from '@/api/octo'
import type { OctoIssue } from '@/api/octo-business'

export function scopePath(scope: OctoScope, scopes: OctoScope[]): string {
  if (!scope.subarea_id) return scope.display_name || '未命名群聊'
  const parent = scopes.find(item => item.account_id === scope.account_id && item.group_id === scope.group_id && !item.subarea_id)
  return `${parent?.display_name || '所属群聊'} / ${scope.display_name || '未命名子区'}`
}

export function issueSourceLabel(issue: Pick<OctoIssue, 'is_direct' | 'scope_id' | 'scope_name' | 'group_id' | 'subarea_id'>, scopes: OctoScope[]): string {
  if (issue.is_direct) return '私聊'
  const current = scopes.find(scope => scope.id === issue.scope_id)
  if (current) return scopePath(current, scopes)
  const parent = scopes.find(scope => scope.group_id === issue.group_id && !scope.subarea_id)
  if (issue.subarea_id) return `${parent?.display_name || '所属群聊'} / ${issue.scope_name || '原子区'}`
  return parent?.display_name || issue.scope_name || '原群聊'
}

export function belongsToKnowledgeBase(row: { knowledge_base_id: string }, knowledgeBaseId?: string): boolean {
  return !knowledgeBaseId || row.knowledge_base_id === knowledgeBaseId
}
