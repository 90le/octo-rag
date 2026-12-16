import type { FixedTeam, TeamSeat } from '../api/teamTemplates'
import type { CollaborationConfig } from '../api/chat/collaboration'
import { copyTeam, MAX_TEAM_MEMBERS } from './agentTeam'

export type Candidate = Pick<TeamSeat, 'ref' | 'kind' | 'revision'> & { label: string; coordinator?: boolean }

export function fixedConfig(base: CollaborationConfig, team: FixedTeam): CollaborationConfig {
  const config = copyTeam(base)
  config.members = team.seats.filter(s => s.kind === 'local').map(s => {
    const prior = config.members?.find(m => m.name === s.name && m.agent_id === s.ref)
    return { ...(prior ?? { skill_names: [] }), name: s.name, role: s.role, agent_id: s.ref }
  })
  return config
}

export function validRoster(team: FixedTeam, lead: string, choices: Candidate[]) {
  const coordinator = team.coordinator_agent_id
  if (!team.seats.length || team.seats.length > MAX_TEAM_MEMBERS ||
    (coordinator && coordinator !== lead && !choices.some(c => c.kind === 'local' && c.ref === coordinator && c.coordinator))) return false
  const used = new Set(['local:' + lead, 'local:' + coordinator])
  const seats = new Map(team.seats.map(s => [s.name, s]))
  if (seats.size !== team.seats.length) return false
  for (const seat of team.seats) {
    const key = seat.kind + ':' + seat.ref
    if (used.has(key) || !seat.role.trim() || !choices.some(c =>
      c.kind === seat.kind && c.ref === seat.ref && c.revision === seat.revision && c.revision > 0)) return false
    used.add(key)
  }
  const done = new Set<string>()
  const visiting = new Set<string>()
  function visit(name: string): boolean {
    if (done.has(name)) return true
    const s = seats.get(name)
    if (!s || visiting.has(name)) return false
    visiting.add(name)
    const deps = [...(s.depends_on ?? []), ...(s.review_of ? [s.review_of] : [])]
    if ((deps.length && s.kind === 'octo_product') || !deps.every(visit)) return false
    done.add(name)
    return true
  }
  return team.seats.every(s => visit(s.name))
}
