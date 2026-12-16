import { get, post } from '@/utils/request'
import type { CollaborationConfig } from '@/api/chat/collaboration'

export interface TeamIMGrant {
  account_id: string; scope_id: string; user_id: string
}
export interface TeamHeader {
  id: string; name: string; revision: number; shared: boolean; owned: boolean; available: boolean; bound: boolean
}
export interface TeamSeat {
  name: string
  display_name?: string
  kind: 'local' | 'octo_product'
  ref: string
  revision: number
  role: string
  depends_on?: string[]
  review_of?: string
  optional?: boolean
}
export interface FixedTeam {
  coordinator_agent_id?: string
  scenario?: string
  instructions?: string
  seats: TeamSeat[]
}
interface TeamVersion {
  fixed_team?: FixedTeam
  id: string; name: string; lead_agent_id: string; revision: number; shared: boolean; config: CollaborationConfig
  im_grants?: TeamIMGrant[]
}
type Result<T> = { data: T }
const root = '/api/v1/octo/team-templates'
const endpoint = (item: TeamHeader) => root + '/' + encodeURIComponent(item.id)
export const listTeamTemplates = (lead: string) =>
  get<Result<{ items: TeamHeader[]; can_share: boolean }>>(root + '?lead_agent_id=' + encodeURIComponent(lead))
export const readTeamTemplate = (item: TeamHeader) =>
  get<Result<TeamVersion>>(endpoint(item) + '?revision=' + item.revision)
export const saveTeamTemplate = (body: TeamVersion) => post<Result<TeamHeader>>(root, body)
export const unshareTeamTemplate = (item: TeamHeader) =>
  post<Result<TeamHeader>>(endpoint(item) + '/unshare', { revision: item.revision })
export const restoreTeamTemplate = (item: TeamHeader, version: number) =>
  post<Result<TeamHeader>>(endpoint(item) + '/rollback', { revision: item.revision, from_revision: version })
