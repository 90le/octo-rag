import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

const source = readFileSync(new URL('./creatChat.vue', import.meta.url), 'utf8')

test('new-session createSessions includes project_dir only through withOptionalProjectDir', () => {
  assert.match(source, /withOptionalProjectDir/)
  assert.match(source, /createSessions\(withOptionalProjectDir/)
  assert.match(source, /selectedProjectDir/)
  assert.match(source, /hostSandboxEnabled/)
  assert.doesNotMatch(source, /approvalMode|GetApprovalMode|SetApprovalMode/)
})

test('new-session page has a single project button flush above the composer', () => {
  assert.match(source, /pickHostProjectDir/)
  assert.match(source, /create-chat-composer/)
  assert.match(source, /createChat\.openProject/)
  assert.doesNotMatch(source, /wailsjs\/go\/main\/App/)
  assert.doesNotMatch(source, /PickProjectFile/)
  assert.doesNotMatch(source, /createChat\.openFile/)
  assert.doesNotMatch(source, /t-select/)
  assert.doesNotMatch(source, /project-dir-picker/)
})

test('a team first send binds to one newly created session and ignores a stale response', async () => {
  const { default: ts } = await import('typescript')
  const { runInNewContext } = await import('node:vm')
  const { matchesTeamSend } = await import('../../utils/agentTeam.ts')
  const block = source.slice(source.indexOf('async function createNewSession'), source.indexOf('const handleKBEditorSuccess'))
  let resolve, requests = 0
  const drafts = [], routes = [], warnings = []
  const authStore = { effectiveTenantId: 4, user: { id: 'author' } }
  const create = runInNewContext(ts.transpile(`${block}\ncreateNewSession`), {
    createRequest: 0, creatingSession: { value: false }, authStore, matchesTeamSend,
    settingsStore: { settings: {}, agentConfig: {}, selectedAgentId: 'research', isAgentStreamMode: true },
    selectedProjectDir: { value: '' }, withOptionalProjectDir: value => value,
    createSessions: () => {
      requests++
      return new Promise(yes => { resolve = yes })
    },
    usemenuStore: { updataMenuChildren() {}, changeIsFirstSession() {}, changeFirstQuery: (...args) => drafts.push(args) },
    router: { push: path => { routes.push(path) } },
    t: key => key, MessagePlugin: { warning: key => warnings.push(key) },
  })
  const team = { scope: '4:author', agentId: 'research', sessionId: '', config: { mode: 'required' } }
  const send = () => create('compare', 'model', [], [], [], { team, questionOrigin: { knowledge_base_id: 'data' } })
  const first = send()
  await send()
  assert.equal(requests, 1)
  resolve({ data: { id: 'new' } })
  await first
  assert.equal(drafts[0][5].knowledge_base_id, 'data')
  assert.equal(drafts[0][6].sessionId, 'new')
  assert.equal(team.sessionId, '')
  const stale = send()
  authStore.effectiveTenantId = 8
  resolve({ data: { id: 'abandoned' } })
  await stale
  assert.deepEqual(routes, ['/platform/chat/new'])
  assert.equal(drafts.length, 1)
  assert.deepEqual(warnings, ['agentTeam.changed'])
})
