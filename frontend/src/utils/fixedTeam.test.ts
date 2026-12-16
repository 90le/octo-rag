import assert from 'node:assert/strict'
import test from 'node:test'
import type { FixedTeam } from '../api/teamTemplates'
import { fixedConfig, validRoster, type Candidate } from './fixedTeam'

const choices: Candidate[] = [
  { kind: 'local', ref: 'a', revision: 1, label: 'A', coordinator: true },
  { kind: 'local', ref: 'b', revision: 2, label: 'B' },
  { kind: 'octo_product', ref: 'bot', revision: 3, label: 'Product' },
]
const draft = (): FixedTeam => ({
  seats: [
    { name: 'author', ref: 'bot', kind: 'octo_product', revision: 3, role: 'Answer' },
    { name: 'check', ref: 'b', kind: 'local', revision: 2, role: 'Check', review_of: 'author' },
  ],
})
test('fixed team retains local resource limits without copying product or coordinator into profiles', () => {
  const team = draft()
  team.coordinator_agent_id = 'a'
  const base = { mode: 'auto' as const, max_concurrency: 2, members: [
    { name: 'check', agent_id: 'b', skill_names: ['s'], knowledge_base_ids: [] },
    { name: 'old', agent_id: 'old' },
  ] }
  const result = fixedConfig(base, team)
  assert.deepEqual(result.members, [{ ...base.members[0], role: 'Check' }])
  assert.equal(result.max_concurrency, 2)
  result.members![0].skill_names!.push('extra')
  assert.deepEqual(base.members[0].skill_names, ['s'])
  team.seats.pop()
  assert.deepEqual(fixedConfig(base, team).members, [])
})
test('optional coordinator must remain eligible and separate from entry and members', () => {
  const team = draft()
  const valid = () => validRoster(team, 'entry', choices)
  assert.ok(valid())
  team.coordinator_agent_id = 'a'
  assert.ok(valid())
  for (const id of ['b', 'bot', 'missing']) {
    team.coordinator_agent_id = id
    assert.ok(!valid())
  }
  team.coordinator_agent_id = 'a'
  assert.ok(!validRoster(team, 'entry', choices.slice(1)))
  assert.ok(!validRoster(team, 'b', choices))
})
test('stale revisions, duplicates, product dependencies and review cycles block publishing', () => {
  const team = draft()
  const valid = () => validRoster(team, 'entry', choices)
  team.seats[0].revision++
  assert.ok(!valid())
  team.seats[0].revision--
  team.seats.push({ ...team.seats[1], name: 'duplicate' })
  assert.ok(!valid())
  team.seats.pop()
  team.seats[0].depends_on = ['check']
  assert.ok(!valid())
  team.seats[0] = { ...team.seats[0], kind: 'local', ref: 'a', revision: 1 }
  assert.ok(!valid())
  delete team.seats[0].depends_on
  assert.ok(valid())
  team.seats[1].review_of = 'missing'
  assert.ok(!valid())
})
