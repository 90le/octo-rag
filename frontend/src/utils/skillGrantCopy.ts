import type { SkillCatalogItem, SkillGrant, SkillGrantBatch } from '../api/skill'
import { skillGrantSnapshot } from './skillGrants'

type Skip = 'granted' | 'unavailable' | 'obsolete' | 'sandboxHint' | ''
type Candidate = { id: string; name: string; version?: string; digest: string; skip: Skip; selected: boolean; execution: string }

// A template is a snapshot of explicit grants, not the source's "all"
// selector. Never substitute the latest catalog version for a pinned grant.
export function skillCopyCandidates(
  source: string, target: string, from: readonly SkillGrant[], to: readonly SkillGrant[],
  catalog: readonly SkillCatalogItem[], sandbox: string,
): Candidate[] {
  if (!source || !target || source === target || from.some(g => g.agent_id !== source)
    || to.some(g => g.agent_id !== target) || new Set(from.map(g => g.catalog_id)).size !== from.length) return []
  const existing = new Set(to.map(g => g.catalog_id))
  const current = new Map(catalog.map(item => [item.id, item]))
  return from.map(g => {
    const item = current.get(g.catalog_id)
    let skip: Skip = ''
    if (existing.has(g.catalog_id)) skip = 'granted'
    else if (!item || item.name !== g.name || !['prompt', 'sandbox'].includes(g.execution)) skip = 'unavailable'
    else if (g.bundle_sha256 !== item.bundle_sha256) skip = 'obsolete'
    else if (item.execution !== g.execution || (!g.active && (g.execution === 'sandbox' || g.selected))) skip = 'unavailable'
    else if (g.execution === 'sandbox' && (!g.selected || !sandbox || !item.installations?.some(install =>
      install.sandbox_config_id === sandbox && install.enabled && install.status === 'ready'
      && install.bundle_sha256 === g.bundle_sha256))) skip = 'sandboxHint'
    return {
      id: g.catalog_id, name: g.name, version: item?.bundle_sha256 === g.bundle_sha256 ? item?.version : undefined,
      digest: g.bundle_sha256, selected: g.selected, execution: g.execution, skip,
    }
  })
}

export function skillCopyBatch(source: string, target: string, candidates: readonly Candidate[], picked: readonly string[]): SkillGrantBatch | null {
  if (!source || source === target || new Set(picked).size !== picked.length) return null
  const byId = new Map(candidates.map(row => [row.id, row]))
  const pins = []
  for (const id of picked) {
    const row = byId.get(id)
    if (!row || row.skip) return null
    pins.push({ id, bundle_sha256: row.digest })
  }
  const batch = skillGrantSnapshot('grant', [target], pins)
  return batch ? { ...batch, copy_from_agent_id: source } : null
}
