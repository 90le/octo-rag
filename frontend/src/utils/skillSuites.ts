import type { SkillCollection, SkillSuiteRequest, SkillSuiteReport, SkillSuiteStatus } from '../api/skill'

export function suiteRequest(
  collections: SkillCollection[], chosen: string[], targets: string[], action: SkillSuiteRequest['action'],
): SkillSuiteRequest | null {
  if (!targets.length || targets.length > 50 || !chosen.length || chosen.length > 50 ||
      new Set(targets).size !== targets.length || new Set(chosen).size !== chosen.length) return null
  const selected = collections.filter(c => chosen.includes(c.id))
  if (selected.length !== chosen.length || selected.some(c => !c.revision || !c.items?.length)) return null
  const count = new Set(selected.flatMap(c => c.items.map(item => item.id))).size
  if (count > 50 || count * targets.length > 250) return null
  return {
    action, agent_ids: [...targets],
    collections: selected.map(({ id, revision }) => ({ id, revision })),
  }
}

export function canApplySuite(report: SkillSuiteReport | undefined, request: SkillSuiteRequest | null) {
  if (!report?.expected || !report.items?.length || !request) return false
  const writes: SkillSuiteStatus[] = request.action === 'enable' ? ['enable', 'select', 'attach'] : [request.action, 'detach']
  return report.items.every(item => request.agent_ids.includes(item.agent_id) &&
    [...writes, 'conflict', 'revoked', 'unavailable', 'unchanged', 'retained'].includes(item.status)) &&
    report.items.some(item => writes.includes(item.status))
}
