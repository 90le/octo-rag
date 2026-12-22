export interface ChannelKey {
  channel_id: string
  agent_id: string
  account_id: string
  bot_uid: string
}
export interface Named { id: string; name: string }
export interface Audience extends ChannelKey {
  employee_uids: string[]
  scope_ids: string[]
  private: boolean
}
export interface OpenPolicy {
  revision: string
  knowledge_base_ids: string[]
  channels: Audience[]
}
export interface SourceFile {
  knowledge_base_id: string
  knowledge_id: string
  name: string
  sha256: string
  revision: string
  resource_id: string
}
export interface OpenSnapshot extends OpenPolicy {
  files: SourceFile[]
  available_libraries: Named[]
  available_channels: (ChannelKey & {
    name: string
    scopes: Named[]
    eligible_knowledge_base_ids?: string[] | null
    effective_knowledge_base_ids?: string[] | null
  })[]
  preview_token?: string
}

export function sameChannel(a: ChannelKey, b: ChannelKey) {
  return a.channel_id === b.channel_id && a.agent_id === b.agent_id &&
    a.account_id === b.account_id && a.bot_uid === b.bot_uid
}

export function uniqueUIDs(raw: string) {
  return [...new Set(raw.trim().split(/[\s,，]+/).filter(Boolean))]
}

// Never infer effective visibility from the requested tenant-wide list.
export function effectiveChannels(snapshot: OpenSnapshot) {
  return (snapshot.channels ?? []).map(ch => {
    const option = snapshot.available_channels?.find(item => sameChannel(item, ch))
    const ids = option?.effective_knowledge_base_ids ?? []
    const libraries = ids.filter(id => snapshot.knowledge_base_ids?.includes(id))
    return {
      channel: ch,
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
