import { get, post, put } from '@/utils/request'

export interface ChannelKey {
  channel_id: string
  agent_id: string
  account_id: string
  bot_uid: string
}
export interface Named { id: string; name: string }
export interface Audience extends ChannelKey {
  allow_original_delivery?: boolean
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
    original_delivery_blocked?: boolean
    private_original_delivery_blocked?: boolean
  })[]
  preview_token?: string
}

const endpoint = '/api/v1/octo/open-knowledge'
type Reply = { success: boolean; data: OpenSnapshot }
export const readOpenPolicy = () => get<Reply>(endpoint)
export const previewOpenPolicy = (policy: OpenPolicy) =>
  post<Reply>(endpoint + '/preview', { ...policy, confirm_full_files: !!policy.knowledge_base_ids.length })
export const applyOpenPolicy = (policy: OpenPolicy, previewToken: string) =>
  put<Reply>(endpoint, { ...policy, confirm_full_files: !!policy.knowledge_base_ids.length, preview_token: previewToken })
