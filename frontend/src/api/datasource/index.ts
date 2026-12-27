import { get, post, put, del } from '../../utils/request'

// --- Types ---

export interface DataSource {
  id: string
  tenant_id: number
  knowledge_base_id: string
  name: string
  type: string
  config: any
  sync_schedule: string
  sync_mode: 'incremental' | 'full'
  status: 'active' | 'paused' | 'error'
  conflict_strategy: 'overwrite' | 'skip'
  sync_deletions: boolean
  last_sync_at: string | null
  /** Last retained fully successful sync, distinct from partial attempts. */
  last_successful_sync_at?: string | null
  last_sync_result: any
  error_message: string
  // Single-field "credentials" map from the main response — DataSource
  // credentials are a per-connector atomic set.
  credentials?: { credentials: { configured: boolean } }
  created_at: string
  updated_at: string
  latest_sync_log?: SyncLog
  /** Bounded card fields; excludes raw error_message and result. */
  latest_sync_summary?: SyncLogCardSummary
}

export interface SyncLogCardSummary {
  id: string
  status: SyncLog['status']
  started_at: string
  finished_at: string | null
  items_total: number
  items_created: number
  items_updated: number
  items_deleted: number
  items_skipped: number
  items_failed: number
}

/**
 * One user-facing failure sample. The backend sends a stable i18n `code`
 * (+ interpolation `params`) so the UI localises it to the viewer's language;
 * `message` is a fallback when no i18n key exists (old logs decode into it).
 */
export interface SyncItemError {
  title?: string
  code?: string
  params?: Record<string, string>
  message?: string
}

export interface SyncDeletedItem {
  external_id?: string
  source_resource_id?: string
  title?: string
}

export interface SyncResultDetail {
  total?: number
  created?: number
  updated?: number
  deleted?: number
  skipped?: number
  skipped_unsupported?: number
  unsupported_samples?: string[]
  failed?: number
  quarantined_count?: number
  quarantined_samples?: SyncItemError[]
  /** Per-item failure samples (capped); localised in the sync-log drawer. */
  errors?: SyncItemError[]
  /** Per-item source-deletion samples (capped); shown in the sync-log drawer. */
  deleted_items?: SyncDeletedItem[]
}

export interface SyncLog {
  id: string
  data_source_id: string
  status: 'running' | 'success' | 'partial' | 'failed' | 'canceled'
  started_at: string
  finished_at: string | null
  items_total: number
  items_created: number
  items_updated: number
  items_deleted: number
  items_skipped: number
  items_failed: number
  error_message: string
  result?: SyncResultDetail
}

export interface ConnectorMeta {
  type: string
  name: string
  description: string
  icon: string
  priority: number
  auth_type: string
  capabilities: string[]
}

export interface Resource {
  external_id: string
  name: string
  type: string
  description: string
  url: string
  parent_id?: string
  has_children?: boolean
  /** Connector-specific hints, e.g. Confluence Cloud's top-level-container limitation. */
  metadata?: Record<string, any>
}

/** One repository returned by the native GitHub organization/user discovery API. */
export interface GitHubRepository {
  /** Canonical GitHub owner/repository name. */
  repository: string
  default_branch: string
  archived: boolean
  disabled?: boolean
  fork?: boolean
  size_kib?: number
  description: string
  /** Reviewed batch creation only: independent overrides and signed preview. */
  paths?: string[]
  exclude?: string[]
  preview_token?: string
  allow_empty?: boolean
}

export interface GitHubDiscoveryResponse {
  owner: string
  repositories: GitHubRepository[]
  next_cursor?: string
}

export type GitHubBulkMode = 'source' | 'documents'
export type GitHubBatchSyncPolicy = 'manual' | 'scheduled' | 'staggered'

export interface GitHubBatchResultItem {
  repository: string
  /** A source was created, already existed, failed validation, or was skipped. */
  status: 'created' | 'existing' | 'failed' | 'skipped'
  data_source_id?: string
  message?: string
}

export interface GitHubBatchResponse {
  owner: string
  results: GitHubBatchResultItem[]
}

export interface GitHubDocumentScopePreviewSummary {
  candidate_files: number
  candidate_bytes: number
  eligible_files: number
  eligible_bytes: number
  image_files: number
  image_bytes: number
  sensitive_candidate_files: number
  sensitive_candidate_bytes: number
  user_excluded_files: number
  user_excluded_bytes: number
  parser_unsupported_files: number
  parser_unsupported_bytes: number
  too_large_files: number
  too_large_bytes: number
  extensions: Array<{ name: string; files: number; bytes: number }>
  top_directories: Array<{ name: string; files: number; bytes: number }>
  sample_paths: string[]
  warnings: string[]
}

export interface GitHubBatchScopePreview {
  repository: string
  ref: string
  mode: GitHubBulkMode
  commit?: string
  tree_state: 'complete' | 'truncated' | 'missing_path' | 'error'
  paths: string[] | null
  exclude: string[] | null
  summary: GitHubDocumentScopePreviewSummary
  estimated: boolean
  warnings: string[]
  error_code?: string
  error_message?: string
  preview_token?: string
  expires_at?: string
}

export interface GitHubDocumentScopePreview {
  source_id: string
  repository?: string
  ref?: string
  commit?: string
  tree_state: 'complete' | 'truncated' | 'missing_path' | 'error'
  tree_entries: number
  stored_paths: string[] | null
  preview_paths: string[] | null
  paths_overridden: boolean
  full_repository: boolean
  proposed_exclude: string[] | null
  redacted_selection_paths: number
  exclude_overridden: boolean
  exclusions_applied_by_sync: boolean
  actual_sync: GitHubDocumentScopePreviewSummary
  proposed_after_exclude?: GitHubDocumentScopePreviewSummary
  warnings: string[]
  error_code?: string
  error_message?: string
}

export interface GitHubScheduleMigrationPreviewItem {
  data_source_id: string
  repository?: string
  mode?: GitHubBulkMode
  status: string
  current_schedule: string
  proposed_schedule?: string
  updated_at: string
  eligible: boolean
  reason: string
}

export interface GitHubScheduleMigrationPreviewResponse {
  knowledge_base_id: string
  items: GitHubScheduleMigrationPreviewItem[]
}

export interface GitHubScheduleMigrationSelection {
  data_source_id: string
  expected_schedule: string
  expected_status: string
  expected_updated_at: string
  expected_proposed: string
}

export interface GitHubScheduleMigrationApplyResponse {
  knowledge_base_id: string
  results: Array<{
    data_source_id: string
    status: 'applied' | 'applied_with_warning' | 'skipped'
    reason: string
    schedule?: string
  }>
}

/**
 * `detach` only stops the source and preserves documents already indexed by
 * it. `purge_generated` additionally removes content which the server can
 * prove belongs exclusively to this data source.
 */
export type DataSourceDeleteMode = 'detach' | 'purge_generated'

/**
 * Server-side deletion preview. The token is intentionally opaque: the UI
 * must send it back unchanged so the server can reject stale destructive
 * operations instead of acting on a preview that no longer matches.
 */
export interface DataSourceDeletePreview {
  datasource_id: string
  generated_knowledge_count: number
  generated_storage_bytes: number
  shared_or_unverifiable_resources_count: number
  legacy_unverifiable_resources_count: number
  preview_token: string
  expires_at: string
}

export interface DeleteDataSourceWithModeRequest {
  mode: DataSourceDeleteMode
  preview_token: string
}

/** A display-safe candidate returned by the restart-recovery preview. */
export type DataSourceRestartRecoveryCandidateState =
  | 'pending'
  | 'reparsing'
  | 'published'
  | 'failed'
  | 'blocked'
  | 'excluded'

export interface DataSourceRestartRecoveryCandidate {
  knowledge_id: string
  title?: string
  file_name?: string
  source_version?: string
  target_external_id?: string
  state: DataSourceRestartRecoveryCandidateState
  reason?: string
  attempted_at?: string
  completed_at?: string
}

/**
 * Read-only restart recovery preview. The opaque token is bound to the exact
 * eligible candidate set and current caller; it must only be sent back after
 * an explicit confirmation.
 */
export interface DataSourceRestartRecoveryPreview {
  data_source_id: string
  knowledge_base_id: string
  eligible_count: number
  excluded_count: number
  blocked_count: number
  candidates: DataSourceRestartRecoveryCandidate[]
  blockers?: string[]
  plan_digest: string
  preview_token: string
  expires_at: string
}

export type DataSourceRestartRecoveryRunStatus =
  | 'pending'
  | 'running'
  | 'completed'
  | 'partial'
  | 'failed'
  | 'blocked'

export interface DataSourceRestartRecoveryRun {
  id: string
  tenant_id: number
  data_source_id: string
  knowledge_base_id: string
  status: DataSourceRestartRecoveryRunStatus
  error_message?: string
  started_at?: string | null
  finished_at?: string | null
  created_at?: string
  updated_at?: string
}

export interface StartDataSourceRestartRecoveryRequest {
  preview_token: string
}

// --- API calls ---

export function getConnectorTypes() {
  return get('/api/v1/datasource/types')
}

export function listDataSources(kbId: string) {
  return get(`/api/v1/datasource?kb_id=${encodeURIComponent(kbId)}`)
}

export function getDataSource(id: string) {
  return get(`/api/v1/datasource/${id}`)
}

export function createDataSource(data: Partial<DataSource>) {
  return post('/api/v1/datasource', data)
}

export function updateDataSource(id: string, data: Partial<DataSource>) {
  return put(`/api/v1/datasource/${id}`, data)
}

export function deleteDataSource(id: string) {
  return del(`/api/v1/datasource/${id}`)
}

/**
 * Reads a bounded impact preview before the user removes a source. This is a
 * separate endpoint from the legacy DELETE request above so editor cleanup
 * paths can retain their established detach-only behaviour.
 */
export function previewDataSourceDeletion(id: string) {
  return post<DataSourceDeletePreview>(`/api/v1/datasource/${id}/delete-preview`, {})
}

/**
 * Removes a source using the preview token issued by previewDataSourceDeletion.
 * The server owns authorization, shared-resource checks, and token expiry.
 */
export function deleteDataSourceWithMode(id: string, data: DeleteDataSourceWithModeRequest) {
  return post(`/api/v1/datasource/${id}/delete`, data)
}

/**
 * Explicitly asks the server to inspect restart-interrupted local candidates.
 * This is never called while listing data sources; a manager must open the
 * recovery action for one selected source first.
 */
export function previewDataSourceRestartRecovery(id: string) {
  return post<DataSourceRestartRecoveryPreview>(`/api/v1/datasource/${id}/restart-recovery/preview`, {})
}

/** Starts a previously previewed recovery plan using its opaque confirmation token. */
export function startDataSourceRestartRecovery(id: string, data: StartDataSourceRestartRecoveryRequest) {
  return post<DataSourceRestartRecoveryRun>(`/api/v1/datasource/${id}/restart-recovery`, data)
}

/** Polls one explicitly started restart recovery run; no datasource-wide polling occurs. */
export function getDataSourceRestartRecoveryRun(runId: string) {
  return get<DataSourceRestartRecoveryRun>(`/api/v1/datasource/restart-recovery/${runId}`)
}

export function validateConnection(id: string) {
  return post(`/api/v1/datasource/${id}/validate`, {})
}

// Validate credentials without persisting (during creation or credential replacement).
export function validateCredentials(type: string, credentials: Record<string, any>) {
  return post('/api/v1/datasource/validate-credentials', { type, credentials })
}

/**
 * Lists repositories belonging to one GitHub organization or user without
 * persisting a data source. Credentials are sent only in the request body and
 * never stored in browser state beyond the active bulk-import drawer.
 */
export function discoverGitHubRepositories(
  owner: string,
  credentials?: Record<string, unknown>,
  cursor?: string,
) {
  return post('/api/v1/datasource/github/discover', { owner, credentials, cursor })
}

/**
 * Creates one normal GitHub data source per selected repository. Keeping rows
 * separate preserves existing per-repository sync logs, source snapshots and
 * failure handling in the standard data-source UI.
 */
export function createGitHubDataSourceBatch(data: {
  knowledge_base_id: string
  owner: string
  repositories: GitHubRepository[]
  credentials?: Record<string, unknown>
  mode: GitHubBulkMode
  paths?: string[]
  exclude?: string[]
  scope_review_required?: boolean
  sync_policy?: GitHubBatchSyncPolicy
  sync_schedule?: string
  start_sync?: boolean
}) {
  return post('/api/v1/datasource/github/batch', data)
}

/** Explicit read-only preview for exactly one new batch repository. */
export function previewGitHubBatchScope(data: {
  knowledge_base_id: string
  owner: string
  repository: string
  ref: string
  mode: GitHubBulkMode
  paths?: string[]
  exclude?: string[]
  credentials?: Record<string, unknown>
}) {
  return post<GitHubBatchScopePreview>('/api/v1/datasource/github/batch/scope-preview', data, { timeout: 20000 })
}

/** Read-only tree-metadata preview for one existing KB-owned GitHub source. */
export function previewGitHubDocumentScope(knowledgeBaseId: string, data: {
  source_id: string
  paths?: string[]
  exclude?: string[]
}) {
  return post<GitHubDocumentScopePreview>(
    `/api/v1/knowledge-bases/${encodeURIComponent(knowledgeBaseId)}/github-document-scope-preview`,
    data,
    { timeout: 20000 },
  )
}

export function previewGitHubScheduleMigration(knowledgeBaseId: string) {
  return post<GitHubScheduleMigrationPreviewResponse>('/api/v1/datasource/github/schedule-migration/preview', {
    knowledge_base_id: knowledgeBaseId,
  })
}

export function applyGitHubScheduleMigration(knowledgeBaseId: string, selections: GitHubScheduleMigrationSelection[]) {
  return post<GitHubScheduleMigrationApplyResponse>('/api/v1/datasource/github/schedule-migration/apply', {
    knowledge_base_id: knowledgeBaseId,
    selections,
  })
}

// listResources lists selectable resources for a data source. Pass parentId to
// lazily load the direct children of a resource (e.g. expanding a Feishu wiki
// space/node), which avoids traversing the whole tree up front.
export function listResources(id: string, parentId?: string) {
  const query = parentId ? `?parent_id=${encodeURIComponent(parentId)}` : ''
  return get(`/api/v1/datasource/${id}/resources${query}`, { timeout: 120000 })
}

// resolveResourceAncestors returns the ExternalIDs of every parent that must be
// expanded to reveal the given (possibly deeply nested) selections in a lazily
// loaded picker. Used when editing a data source to restore an existing selection.
export function resolveResourceAncestors(id: string, resourceIds: string[]) {
  return post(`/api/v1/datasource/${id}/resource-ancestors`, { resource_ids: resourceIds }, { timeout: 120000 })
}

export function triggerSync(id: string) {
  return post(`/api/v1/datasource/${id}/sync`, {})
}

export interface LocalDeletionReviewPage {
  digest: string
  count: number
  paths: string[]
  next_offset: number
  has_more: boolean
}

export function getLocalDeletionReview(id: string, offset = 0) {
  return get(`/api/v1/datasource/${encodeURIComponent(id)}/local-deletion-review?offset=${offset}`)
}

export function confirmLocalDeletionReview(id: string, digest: string) {
  return post(`/api/v1/datasource/${encodeURIComponent(id)}/local-deletion-review/confirm`, { digest })
}

export interface LocalSourceFileState {
  path: string
  status: 'indexed' | 'processing' | 'failed' | 'ignored' | 'missing_retained' | 'pending_delete' | 'removed'
  reason?: string
  source_size: number
  has_previous: boolean
  observed_at: string
  ocr_failed_images?: number
  quarantined?: boolean
  fail_count?: number
  next_retry_at?: string
}
export interface LocalSourceFilePage {
  items: LocalSourceFileState[]
  counts: Record<string, number>
  offset: number
  has_more: boolean
}
export function getLocalSourceFiles(id: string, status = '', offset = 0) {
  return get(`/api/v1/datasource/${encodeURIComponent(id)}/local-files`, { params: { status, offset } })
}

export function unquarantineLocalSourceFiles(id: string, paths?: string[]) {
  return post<{ unquarantined: number }>(
    `/api/v1/datasource/${encodeURIComponent(id)}/local-files/unquarantine`,
    { paths: paths ?? [] },
  )
}

export function pauseDataSource(id: string) {
  return post(`/api/v1/datasource/${id}/pause`, {})
}

export function resumeDataSource(id: string) {
  return post(`/api/v1/datasource/${id}/resume`, {})
}

export function getSyncLogs(id: string, limit = 20, offset = 0) {
  return get(`/api/v1/datasource/${id}/logs?limit=${limit}&offset=${offset}`)
}

// ----------------------------------------------------------------------------
// Data source credential subresource. Unlike the other three resources,
// DataSource exposes a single logical field "credentials" because connector
// auth is a per-connector atomic map. See internal/handler/dto/datasource.go.
// ----------------------------------------------------------------------------

export interface DataSourceCredentialsResponse {
  fields: {
    credentials: { configured: boolean }
  }
}

export async function putDataSourceCredentials(
  id: string,
  credentials: Record<string, unknown>,
): Promise<DataSourceCredentialsResponse> {
  const response: any = await put(`/api/v1/datasource/${id}/credentials`, { credentials })
  return (response.data ?? response) as DataSourceCredentialsResponse
}

export async function deleteDataSourceCredentials(id: string): Promise<void> {
  await del(`/api/v1/datasource/${id}/credentials/credentials`)
}
