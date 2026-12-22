import { get, post, put } from '@/utils/request'
import type { OpenPolicy, OpenSnapshot } from '@/views/integrations/openKnowledge'

const endpoint = '/api/v1/octo/open-knowledge'
type Reply = { success: boolean; data: OpenSnapshot }
export const readOpenPolicy = () => get<Reply>(endpoint)
export const previewOpenPolicy = (policy: OpenPolicy) =>
  post<Reply>(endpoint + '/preview', { ...policy, confirm_full_files: !!policy.knowledge_base_ids.length })
export const applyOpenPolicy = (policy: OpenPolicy, previewToken: string) =>
  put<Reply>(endpoint, { ...policy, confirm_full_files: !!policy.knowledge_base_ids.length, preview_token: previewToken })
