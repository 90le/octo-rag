import assert from 'node:assert/strict'
import test from 'node:test'
import type { OctoScope } from '@/api/octo'
import { scopePath, issueSourceLabel, belongsToKnowledgeBase } from './octoBusinessView'
import { knowledgeOperationsTarget } from '../../config/knowledgeOperationsRoute'
import { createDefaultScope, resolveScopeQuery } from './ops/useOctoOpsScope'

const scope = (id: string, name: string, subarea = '', account = 'bot-a'): OctoScope => ({
  id, display_name: name, account_id: account, group_id: 'group-one', subarea_id: subarea,
  name_source: 'octo', sync_status: 'verified', sync_error: '', checked_at: null, verified_at: null,
  inherit_parent: false, allow_knowledge_creation: false, aggregate_child_issues: false, allow_public_web: false,
})

test('an explicit settings destination wins over an unrelated legacy nested view', () => {
  assert.deepEqual(knowledgeOperationsTarget({ section: 'integration-im', view: 'contacts' }), {
    name: 'knowledgeChannels', query: {},
  })
  assert.deepEqual(knowledgeOperationsTarget({ section: 'integration-octo', view: 'schedule' }), {
    name: 'knowledgeReports',
  })
  assert.deepEqual(knowledgeOperationsTarget({ section: 'integration-octo', view: 'contacts', kbId: 'current' }), {
    name: 'knowledgeContacts', params: { kbId: 'current' },
  })
})

test('reset or stale route filters cannot escape a knowledge-base context', () => {
  const controls = { ...createDefaultScope(), kbId: 'another-kb', lockedKbId: 'current-kb' }
  const captured = resolveScopeQuery(controls)
  assert.equal(captured.knowledge_base_id, 'current-kb')
  assert.equal(controls.kbId, 'another-kb', 'query building never changes pending UI controls')
  controls.lockedKbId = ''
  assert.equal(captured.knowledge_base_id, 'current-kb')
  assert.equal(resolveScopeQuery(controls).knowledge_base_id, 'another-kb')
})

test('source labels show real parent and child names from the correct account', () => {
  const parent = scope('parent', 'AIBP 产品知识库')
  const child = scope('child', 'Bug 反馈', 'thread-one')
  const otherAccount = scope('other-parent', '另一个 Bot 的群名称', '', 'bot-b')
  const scopes = [otherAccount, parent, child]
  assert.equal(scopePath(child, scopes), 'AIBP 产品知识库 / Bug 反馈')
  assert.equal(issueSourceLabel({ is_direct: false, scope_id: 'child', scope_name: '旧子区名称', group_id: 'group-one', subarea_id: 'thread-one' }, scopes), 'AIBP 产品知识库 / Bug 反馈')
  assert.equal(issueSourceLabel({ is_direct: true, scope_id: '', scope_name: '', group_id: '', subarea_id: '' }, scopes), '私聊')
})

test('removed region metadata falls back to recorded names without inventing IDs as names', () => {
  assert.equal(issueSourceLabel({ is_direct: false, scope_id: 'removed', scope_name: '历史群名称', group_id: 'old-group', subarea_id: '' }, []), '历史群名称')
  assert.equal(issueSourceLabel({ is_direct: false, scope_id: 'removed-child', scope_name: '历史子区', group_id: 'old-group', subarea_id: 'thread' }, []), '所属群聊 / 历史子区')
})

test('details from an earlier knowledge-base context are not displayed in the new one', () => {
  assert.equal(belongsToKnowledgeBase({ knowledge_base_id: 'kb-a' }, 'kb-b'), false)
  assert.equal(belongsToKnowledgeBase({ knowledge_base_id: 'kb-b' }, 'kb-b'), true)
  assert.equal(belongsToKnowledgeBase({ knowledge_base_id: 'kb-a' }), true)
})
