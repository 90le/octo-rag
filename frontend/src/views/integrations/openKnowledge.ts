import type { ChannelKey, OpenPolicy, OpenSnapshot, SourceFile } from '@/api/openKnowledge'

export function sameChannel(a: ChannelKey, b: ChannelKey) {
  return a.channel_id === b.channel_id && a.agent_id === b.agent_id &&
    a.account_id === b.account_id && a.bot_uid === b.bot_uid
}

export function uniqueUIDs(raw: string) {
  return [...new Set(raw.trim().split(/[\s,，]+/).filter(Boolean))]
}

export function deliveryStatus(requested: boolean | undefined, blocked: boolean | undefined): 'off' | 'allowed' | 'blocked' | 'unknown' {
  if (requested !== true) return 'off'
  if (blocked === false) return 'allowed'
  return blocked === true ? 'blocked' : 'unknown'
}

// Never infer effective visibility from the requested tenant-wide list.
export function effectiveChannels(snapshot: OpenSnapshot) {
  return (snapshot.channels ?? []).map(ch => {
    const option = snapshot.available_channels?.find(item => sameChannel(item, ch))
    const ids = option?.effective_knowledge_base_ids ?? []
    const libraries = ids.filter(id => snapshot.knowledge_base_ids?.includes(id))
    return {
      channel: ch,
      groupDelivery: deliveryStatus(ch.allow_original_delivery, option?.original_delivery_blocked),
      privateDelivery: deliveryStatus(ch.allow_original_delivery, option?.private_original_delivery_blocked),
      libraries,
      valid: libraries.length > 0 && libraries.length === ids.length,
      files: (snapshot.files ?? []).filter(file => libraries.includes(file.knowledge_base_id)),
    }
  })
}

// Explicit fields keep preview-only file names and tokens out of subsequent drafts.
export function copyPolicy(source: OpenPolicy): OpenPolicy {
  return {
    revision: source.revision,
    knowledge_base_ids: [...(source.knowledge_base_ids ?? [])],
    channels: (source.channels ?? []).map(ch => ({
      channel_id: ch.channel_id, agent_id: ch.agent_id,
      account_id: ch.account_id, bot_uid: ch.bot_uid,
      allow_original_delivery: ch.allow_original_delivery === true,
      employee_uids: [...(ch.employee_uids ?? [])],
      scope_ids: [...(ch.scope_ids ?? [])], private: ch.private,
    })),
  }
}

export function fileDiff(previous: SourceFile[], next: SourceFile[]) {
  const key = (item: SourceFile) => JSON.stringify([item.knowledge_base_id, item.knowledge_id, item.revision, item.resource_id, item.sha256])
  const before = new Set(previous.map(key))
  const after = new Set(next.map(key))
  return {
    added: next.filter(file => !before.has(key(file))),
    removed: previous.filter(file => !after.has(key(file))),
    unchanged: next.filter(file => before.has(key(file))),
  }
}
