import type { CollaborationConfig } from '@/api/chat/collaboration'
import { copyTeam, teamError } from './agentTeam'

export interface TeamTemplate {
  name: string
  config: CollaborationConfig
}

const key = (scope: string) => `octo:agent-teams:v1:${scope}`
const validName = (name: unknown): name is string => typeof name === 'string'
  && !!name.trim() && name.trim() === name && [...name].length <= 60 && !/\p{Cc}/u.test(name)

// No anonymous namespace, fallback tenant or automatic adoption after login.
// Only project fields of templates explicitly saved by the current user.
export function readTeamTemplates(scope: string): TeamTemplate[] {
  if (!scope) return []
  const raw = localStorage.getItem(key(scope))
  if (!raw) return []
  const entries: unknown = JSON.parse(raw)
  if (!Array.isArray(entries)) throw new Error('Invalid team template list')
  const templates: TeamTemplate[] = []
  for (const entry of entries) {
    if (validName(entry?.name) && !teamError(entry.config)
      && !templates.some(item => item.name === entry.name)) {
      templates.push({ name: entry.name, config: copyTeam(entry.config) })
    }
  }
  return templates
}

// Read again before writing so an older editor does not overwrite a template
// another tab has just saved. A missing config requests explicit deletion.
export function changeTeamTemplate(scope: string, name: string, config?: CollaborationConfig): TeamTemplate[] {
  if (!scope || !validName(name)) throw new Error('Missing team identity or name')
  const entries = readTeamTemplates(scope).filter(entry => entry.name !== name)
  if (config) {
    if (teamError(config)) throw new Error('Invalid team')
    entries.unshift({ name, config: copyTeam(config) })
  }
  if (entries.length) localStorage.setItem(key(scope), JSON.stringify(entries))
  else localStorage.removeItem(key(scope))
  return entries
}
