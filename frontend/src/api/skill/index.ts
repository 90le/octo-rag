import { del, get, post, postUpload } from "../../utils/request";
import type { ConfigSkillFileContent, ConfigSkillFileEntry } from "../system";

// Skill信息
export interface SkillInfo {
  name: string;
  description: string;
}

export interface SkillCatalogInstall {
  skill_id: string;
  sandbox_config_id: string;
  sandbox_config_name?: string;
  sandbox_type?: string;
  status: string;
  enabled: boolean;
  error?: string;
  version?: string;
  bundle_sha256?: string;
  // Present while a newer install is in flight or has failed and the sandbox
  // still runs the previous version.
  served?: { version?: string };
  updated_at: string;
}

export interface SkillCatalogItem {
  id: string;
  name: string;
  execution?: SkillExecution;
  version?: string;
  description?: string;
  bundle_sha256?: string;
  created_at: string;
  updated_at: string;
  installations: SkillCatalogInstall[];
}

export type SkillExecution = "prompt" | "sandbox" | "unavailable";

export interface SkillVersion {
  version: string;
  bundle_sha256: string;
  current: boolean;
  execution: SkillExecution;
  dependencies: string[];
}

export interface SkillGrant {
  name: string;
  selected: boolean;
  active: boolean;
  agent_id: string;
  catalog_id: string;
  bundle_sha256: string;
  execution: SkillExecution;
}

export interface SkillGrantBatch {
  agent_ids: string[];
  skills: { id: string; bundle_sha256: string }[];
  action: "grant" | "revoke";
  copy_from_agent_id?: string;
}

export type SkillActivationAction = "enable" | "select" | "disable" | "deselect";
export interface SkillActivationBatch extends Pick<SkillGrantBatch, "agent_ids" | "skills"> {
  action: SkillActivationAction;
}

export interface SkillCollection {
  id: string;
  name: string;
  description?: string;
  items: { id: string; bundle_sha256: string }[];
  revision: number;
  updated_at: string;
}

export interface SkillCollectionInput {
  id?: string;
  name: string;
  description?: string;
  items: { id: string; bundle_sha256: string }[];
  expected_revision?: number;
}

export interface SkillCollectionApplyInput {
  agent_ids: string[];
  expected_revision: number;
}

export interface SkillSuiteRequest {
  agent_ids: string[]
  collections: Pick<SkillCollection, 'id' | 'revision'>[]
  action: 'enable' | 'deselect' | 'disable'
}
export type SkillSuiteStatus = SkillActivationAction | 'attach' | 'detach' | 'retained' | 'unchanged' | 'conflict' | 'revoked' | 'unavailable' | 'applied' | 'failed'
export interface SkillSuiteItem {
  agent_id: string
  catalog_id: string
  name: string
  bundle_sha256: string
  execution: SkillExecution | ''
  status: SkillSuiteStatus
  collections: string[]
  manual: boolean
  retained_by: string[]
  selected: boolean
  granted: boolean
  pins?: { id: string; revision: number; bundle_sha256: string }[]
}
export interface SkillSuiteReport {
  expected: string
  items: SkillSuiteItem[]
}
type SuiteReply = { success: boolean; data: SkillSuiteReport }
export const previewSkillSuites = (input: SkillSuiteRequest) =>
  post<SuiteReply>('/api/v1/skills/catalog/suites/preview', input)
export const applySkillSuites = (input: SkillSuiteRequest, expected: string) =>
  post<SuiteReply>('/api/v1/skills/catalog/suites/apply', { ...input, expected })

export interface SkillCatalogRegisterResult {
  id: string;
  name: string;
  version?: string;
  description?: string;
}

/** Locates a shared agent's source workspace, same parameters as a chat request. */
export interface AgentScope {
  agentId?: string;
  /** Set only for a shared agent; left empty for this workspace's own agents. */
  sourceTenantId?: string | number;
}

// Lists the skills executable on the current sandbox config. Without a
// sandboxConfigId, or when skills_available is false, the caller should hide or
// disable the skills UI.
//
// Pass the agent for a shared one: its skills are installed on a sandbox config
// in the OWNER's workspace, so looking them up in the caller's returns nothing.
// The backend then reads the config off that agent and ignores sandboxConfigId.
export function listSkills(sandboxConfigId?: string, agent?: AgentScope) {
  const params: Record<string, string> = {};
  if (sandboxConfigId) params.sandbox_config_id = sandboxConfigId;
  if (agent?.agentId && agent?.sourceTenantId) {
    params.agent_id = agent.agentId;
    params.agent_source_tenant_id = String(agent.sourceTenantId);
  }
  return get<{ data: SkillInfo[]; skills_available?: boolean }>('/api/v1/skills', { params });
}

export function listSkillCatalog() {
  return get<{ data: SkillCatalogItem[] }>('/api/v1/skills/catalog');
}

export function listSkillVersions(catalogId: string) {
  return get<{ data: SkillVersion[] }>(`/api/v1/skills/catalog/${encodeURIComponent(catalogId)}/versions`);
}

export function rollbackSkillVersion(catalogId: string, digest: string, expected: string) {
  return post(`/api/v1/skills/catalog/${encodeURIComponent(catalogId)}/rollback`, {
    bundle_sha256: digest,
    expected_sha256: expected,
  });
}

export function listSkillGrants(catalogId: string) {
  return get<{ data: SkillGrant[] }>(`/api/v1/skills/catalog/${encodeURIComponent(catalogId)}/grants`);
}

export function listAgentSkillGrants(agentId: string) {
  return get<{ data: SkillGrant[] }>('/api/v1/skills/catalog/grants', { params: { agent_id: agentId } });
}

export function changeSkillGrants(snapshot: SkillGrantBatch | SkillActivationBatch) {
  return post('/api/v1/skills/catalog/grants', snapshot);
}

export function listSkillCollections() {
  return get<{ data: SkillCollection[] }>('/api/v1/skills/catalog/collections');
}

export function saveSkillCollection(input: SkillCollectionInput) {
  return post<{ data: SkillCollection }>('/api/v1/skills/catalog/collections', input);
}

export function deleteSkillCollection(id: string) {
  return del(`/api/v1/skills/catalog/collections/${encodeURIComponent(id)}`);
}

export function applySkillCollection(id: string, input: SkillCollectionApplyInput) {
  return post(`/api/v1/skills/catalog/collections/${encodeURIComponent(id)}/apply`, input);
}

export function registerSkillCatalogFromSource(source: string) {
  return post<{ data: SkillCatalogRegisterResult }>('/api/v1/skills/catalog', { source }, {
    timeout: 2 * 60 * 1000,
  });
}

export function registerSkillCatalogFromFile(
  file: File,
  onProgress?: (percent: number) => void,
) {
  const form = new FormData();
  form.append('file', file);
  return postUpload('/api/v1/skills/catalog', form, (e: any) => {
    if (e.total) onProgress?.(Math.round((e.loaded * 100) / e.total));
  }, { timeout: 5 * 60 * 1000 }) as Promise<{ data: SkillCatalogRegisterResult }>;
}

export function installSkillCatalog(catalogId: string, sandboxConfigIds: string[]) {
  return post<{ data: { installs: Record<string, string>; errors?: Record<string, string> } }>(
    `/api/v1/skills/catalog/${catalogId}/install`,
    { sandbox_config_ids: sandboxConfigIds },
  );
}

export function deleteSkillCatalog(catalogId: string) {
  return del(`/api/v1/skills/catalog/${catalogId}`);
}

export function listCatalogSkillFiles(catalogId: string) {
  return get<{ data: ConfigSkillFileEntry[] }>(`/api/v1/skills/catalog/${catalogId}/files`);
}

export function getCatalogSkillFile(catalogId: string, path: string) {
  return get<{ data: ConfigSkillFileContent }>(`/api/v1/skills/catalog/${catalogId}/files/content`, {
    params: { path },
  });
}
