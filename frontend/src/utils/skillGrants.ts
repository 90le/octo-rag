import type {
  SkillCollection,
  SkillCollectionApplyInput,
  SkillCollectionInput,
  SkillGrant,
  SkillGrantBatch,
  SkillVersion,
} from '../api/skill'

type SkillPin = SkillGrantBatch['skills'][number]

const validId = (value: string) => !!value && value.length <= 36 && value.trim() === value
const validPin = (pin: SkillPin) => validId(pin.id) && /^[a-f0-9]{64}$/i.test(pin.bundle_sha256)

// Copy the reviewed set, never send a template reference or an open-ended
// selector. Reject a conflicting version instead of using the last one.
export function skillGrantSnapshot(
  action: SkillGrantBatch['action'], agentIds: readonly string[], pins: readonly SkillPin[],
): SkillGrantBatch | null {
  if (!agentIds.length || !pins.length || agentIds.length > 50 || pins.length > 50 || agentIds.length * pins.length > 250
    || !agentIds.every(validId) || !pins.every(validPin)
    || new Set(agentIds).size !== agentIds.length || new Set(pins.map(pin => pin.id)).size !== pins.length) return null
  return { action, agent_ids: [...agentIds], skills: pins.map(({ id, bundle_sha256 }) => ({ id, bundle_sha256 })) }
}

// Revocation is tied to the reviewed pin, including an older version.
// A mixed-version selection cannot form one atomic request.
export function skillAgentBatch(
  action: SkillGrantBatch['action'], agentIds: readonly string[], catalogId: string,
  current: string, grants: readonly SkillGrant[],
): SkillGrantBatch | null {
  const byAgent = new Map(grants.map(row => [row.agent_id, row]))
  if (byAgent.size !== grants.length || grants.some(row => row.catalog_id !== catalogId)) return null
  const digest = action === 'grant' ? current : byAgent.get(agentIds[0])?.bundle_sha256
  if (!digest || agentIds.some(id => (byAgent.get(id)?.bundle_sha256 === digest) !== (action === 'revoke'))) return null
  return skillGrantSnapshot(action, agentIds, [{ id: catalogId, bundle_sha256: digest }])
}

export function canRollbackSkill(version: SkillVersion, current: string) {
  return !version.current && (version.execution === 'prompt' || version.execution === 'sandbox')
    && /^[a-f0-9]{64}$/i.test(current) && /^[a-f0-9]{64}$/i.test(version.bundle_sha256)
    && version.bundle_sha256 !== current
}

export function buildSkillCollectionSavePayload(
  name: string,
  description: string,
  pins: readonly SkillPin[],
  existing?: Pick<SkillCollection, 'id' | 'revision'> | null,
): SkillCollectionInput | null {
  const trimmedName = name.trim()
  const trimmedDesc = description.trim()
  if (!trimmedName || [...trimmedName].length > 120 || [...trimmedDesc].length > 500) return null
  if (!pins.length || pins.length > 50 || !pins.every(validPin) || new Set(pins.map(p => p.id)).size !== pins.length) return null
  const items = pins.map(({ id, bundle_sha256 }) => ({ id, bundle_sha256: bundle_sha256.toLowerCase() }))
  if (!existing) {
    return { name: trimmedName, description: trimmedDesc || undefined, items }
  }
  if (!validId(existing.id) || existing.revision < 1) return null
  return {
    id: existing.id,
    name: trimmedName,
    description: trimmedDesc || undefined,
    items,
    expected_revision: existing.revision,
  }
}

export function buildSkillCollectionApplyPayload(
  collection: Pick<SkillCollection, 'revision' | 'items'> | null | undefined,
  agentIds: readonly string[],
): SkillCollectionApplyInput | null {
  if (!collection || collection.revision < 1) return null
  if (!collection.items?.length || collection.items.length > 50 || !collection.items.every(validPin)) return null
  if (!agentIds.length || agentIds.length > 50 || !agentIds.every(validId) || new Set(agentIds).size !== agentIds.length) return null
  if (agentIds.length * collection.items.length > 250) return null
  return { agent_ids: [...agentIds], expected_revision: collection.revision }
}
