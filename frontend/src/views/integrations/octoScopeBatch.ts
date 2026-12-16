import type {
  OctoConfigurationPreview,
  OctoConfigurationSnapshot,
  OctoScopeConfiguration,
} from '@/api/octo'
import { scopeDraft } from './octoScopeDraft'

export type BatchGrantOperation =
  | { mode: 'copy'; source: OctoScopeConfiguration }
  | { mode: 'grant' | 'revoke'; kbIds: string[]; query: boolean; manage: boolean }

export interface BatchScopeTarget {
  id: string
  label: string
}

export interface BatchDiffSummary {
  added: string[]
  revoked: string[]
  inheritedFallback: string[]
  affectedChildren: number
}

export interface BatchPreviewItem {
  scopeId: string
  label: string
  status: 'ready' | 'skipped' | 'error'
  reason?: string
  skippedKBs: string[]
  revision?: string
  token?: string
  draft?: OctoScopeConfiguration
  summary?: BatchDiffSummary
}

export interface BatchSaveItemResult {
  scopeId: string
  label: string
  status: 'saved' | 'skipped' | 'failed'
  reason?: string
}

export interface BatchOpsDeps {
  readConfig: (scopeId: string) => Promise<{ data: OctoConfigurationSnapshot }>
  previewConfig: (scopeId: string, revision: string, configuration: OctoScopeConfiguration) => Promise<{ data: OctoConfigurationPreview }>
  saveConfig: (scopeId: string, revision: string, token: string, configuration: OctoScopeConfiguration) => Promise<{ data: OctoConfigurationPreview }>
  editableKBs?: ReadonlySet<string>
  isCurrent?: () => boolean
}

function sameIDSet(a: readonly string[], b: readonly string[]): boolean {
  const sa = new Set(a)
  const sb = new Set(b)
  if (sa.size !== sb.size) return false
  for (const id of sa) {
    if (!sb.has(id)) return false
  }
  return true
}

function dedupe(ids: readonly string[]): string[] {
  return [...new Set(ids)]
}

/**
 * Computes the next OctoScopeConfiguration for a single target scope without
 * mutating non-KB policy flags (e.g. inherit_parent or allow_knowledge_creation).
 */
export function applyBatchOperation(
  baseline: OctoScopeConfiguration,
  op: BatchGrantOperation,
  editableKBs?: ReadonlySet<string>,
): { next: OctoScopeConfiguration; changed: boolean; skippedKBs: string[] } {
  const querySet = new Set(baseline.query_ids)
  const manageSet = new Set(baseline.manage_ids)
  const skipped = new Set<string>()
  const canEdit = (id: string) => !editableKBs || editableKBs.has(id)

  if (op.mode === 'copy') {
    const allowedQuery = op.source.query_ids.filter(id => {
      if (canEdit(id)) return true
      skipped.add(id)
      return false
    })
    const allowedManage = op.source.manage_ids.filter(id => {
      if (canEdit(id)) return true
      skipped.add(id)
      return false
    })
    // Preserve any pre-existing non-editable bindings while replacing editable ones.
    for (const id of [...querySet]) {
      if (canEdit(id)) querySet.delete(id)
    }
    for (const id of allowedQuery) querySet.add(id)
    for (const id of [...manageSet]) {
      if (canEdit(id)) manageSet.delete(id)
    }
    for (const id of allowedManage) manageSet.add(id)
  } else {
    for (const id of dedupe(op.kbIds)) {
      if (!canEdit(id)) {
        skipped.add(id)
        continue
      }
      if (op.mode === 'grant') {
        if (op.query) querySet.add(id)
        if (op.manage) manageSet.add(id)
      } else {
        if (op.query) querySet.delete(id)
        if (op.manage) manageSet.delete(id)
      }
    }
  }

  const next: OctoScopeConfiguration = {
    ...baseline,
    query_ids: [...querySet],
    manage_ids: [...manageSet],
  }
  const changed = !sameIDSet(baseline.query_ids, next.query_ids) || !sameIDSet(baseline.manage_ids, next.manage_ids)
  return { next, changed, skippedKBs: [...skipped] }
}

/**
 * Classifies server preview impacts into added grants, revoked grants,
 * subareas falling back to parent inheritance, and affected child count.
 */
export function summarizePreviewDiff(preview: OctoConfigurationPreview, targetScopeId: string): BatchDiffSummary {
  const added = new Set<string>()
  const revoked = new Set<string>()
  const inheritedFallback = new Set<string>()
  let affectedChildren = 0

  for (const impact of preview.impacts) {
    if (!impact.changes.length) continue
    if (impact.scope_id !== targetScopeId) affectedChildren++
    for (const change of impact.changes) {
      const gainedQuery = change.before.query_mode !== 'direct' && change.after.query_mode === 'direct'
      const gainedManage = !change.before.can_manage && change.after.can_manage
      const lostQuery = change.before.query_mode === 'direct' && change.after.query_mode !== 'direct'
      const lostManage = change.before.can_manage && !change.after.can_manage
      if (gainedQuery || gainedManage) added.add(change.knowledge_base_id)
      if (lostQuery || lostManage) revoked.add(change.knowledge_base_id)
      if (change.before.query_mode === 'direct' && change.after.query_mode === 'inherited') {
        inheritedFallback.add(change.knowledge_base_id)
      }
    }
  }

  return {
    added: [...added],
    revoked: [...revoked],
    inheritedFallback: [...inheritedFallback],
    affectedChildren,
  }
}

export async function executeBatchPreview(
  targets: readonly BatchScopeTarget[],
  op: BatchGrantOperation,
  deps: Pick<BatchOpsDeps, 'readConfig' | 'previewConfig' | 'editableKBs' | 'isCurrent'>,
): Promise<BatchPreviewItem[]> {
  const results: BatchPreviewItem[] = []
  for (const target of targets) {
    if (deps.isCurrent && !deps.isCurrent()) break
    try {
      const { data: snapshot } = await deps.readConfig(target.id)
      if (deps.isCurrent && !deps.isCurrent()) break
      const baseline = scopeDraft(snapshot)
      const editable = new Set([
        ...(deps.editableKBs ?? []),
        ...snapshot.query_ids,
        ...snapshot.manage_ids,
      ])
      const { next, changed, skippedKBs } = applyBatchOperation(baseline, op, deps.editableKBs ? editable : undefined)
      if (!changed) {
        results.push({
          scopeId: target.id,
          label: target.label,
          status: 'skipped',
          reason: skippedKBs.length ? 'outside' : 'unchanged',
          skippedKBs,
        })
        continue
      }
      const { data: preview } = await deps.previewConfig(target.id, snapshot.revision, next)
      const summary = summarizePreviewDiff(preview, target.id)
      results.push({
        scopeId: target.id,
        label: target.label,
        status: 'ready',
        skippedKBs,
        revision: snapshot.revision,
        token: preview.token,
        draft: next,
        summary,
      })
    } catch {
      results.push({
        scopeId: target.id,
        label: target.label,
        status: 'error',
        reason: 'invalid',
        skippedKBs: [],
      })
    }
  }
  return results
}

export async function executeBatchSave(
  items: readonly BatchPreviewItem[],
  deps: Pick<BatchOpsDeps, 'saveConfig' | 'isCurrent'>,
): Promise<BatchSaveItemResult[]> {
  const results: BatchSaveItemResult[] = []
  for (const item of items) {
    if (deps.isCurrent && !deps.isCurrent()) break
    if (item.status !== 'ready' || !item.revision || !item.token || !item.draft) {
      results.push({
        scopeId: item.scopeId,
        label: item.label,
        status: item.status === 'skipped' ? 'skipped' : 'failed',
        reason: item.reason || 'notReady',
      })
      continue
    }
    try {
      await deps.saveConfig(item.scopeId, item.revision, item.token, item.draft)
      results.push({ scopeId: item.scopeId, label: item.label, status: 'saved' })
    } catch (err: unknown) {
      const e = err as { code?: string; status?: number }
      const conflict = e?.code === 'octo_stale_preview' || e?.status === 409
      results.push({
        scopeId: item.scopeId,
        label: item.label,
        status: 'failed',
        reason: conflict ? 'stale409' : 'failed',
      })
    }
  }
  return results
}
