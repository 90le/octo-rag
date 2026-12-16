import type {
  SkillActivationAction,
  SkillActivationBatch,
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

export type SkillToggle = Exclude<SkillActivationAction, 'select'>

// A selection can span multiple pinned versions. Selecting an existing grant
// must never re-grant it if it was revoked after the user opened the dialog.
export function skillActivationBatches(
  intent: SkillToggle, agentIds: readonly string[], catalogId: string, current: string, grants: readonly SkillGrant[],
): SkillActivationBatch[] | null {
  const byAgent = new Map(grants.map(row => [row.agent_id, row]))
  if (byAgent.size !== grants.length || grants.some(row => row.catalog_id !== catalogId)
    || !skillGrantSnapshot('grant', agentIds, [{ id: catalogId, bundle_sha256: current }])) return null
  const groups = new Map<string, SkillActivationBatch>()
  for (const id of agentIds) {
    const grant = byAgent.get(id)
    if (intent === 'enable' ? grant?.selected : !grant || (intent === 'deselect' && !grant.selected)) return null
    const action = intent === 'enable' && grant ? 'select' : intent
    const pin = { id: catalogId, bundle_sha256: grant ? grant.bundle_sha256 : current }
    if (!validPin(pin)) return null
    const key = action + pin.bundle_sha256
    const group: SkillActivationBatch = groups.get(key) ?? { action, agent_ids: [], skills: [pin] }
    group.agent_ids.push(id)
    groups.set(key, group)
  }
  return [...groups.values()]
}

export function skillActivationError(error: unknown) {
  const response = error as { status?: number; error?: { details?: { reason?: string } }; details?: { reason?: string } }
  const reason = response?.error?.details?.reason ?? response?.details?.reason
  if (reason === 'skill_environment_unavailable') return 'environmentUnavailable'
  if (reason === 'skill_scripts_disabled') return 'scriptsDisabled'
  if (response?.status === 403) return 'permissionDenied'
  if (response?.status === 409) return 'conflict'
  return 'unconfirmed'
}

// Each request is atomic. Recheck workspace and role between groups, including
// when a request resolves after the user has switched workspaces.
export async function applySkillActivations(
  batches: readonly SkillActivationBatch[], valid: () => boolean,
  write: (batch: SkillActivationBatch) => Promise<unknown>,
) {
  const results = new Map<string, ReturnType<typeof skillActivationError> | 'saved'>()
  for (const batch of batches) {
    if (!valid()) break
    try {
      await write(batch)
      for (const id of batch.agent_ids) results.set(id, 'saved')
    } catch (error) {
      const reason = skillActivationError(error)
      for (const id of batch.agent_ids) results.set(id, reason)
      if (reason === 'permissionDenied') break
    }
  }
  return results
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
