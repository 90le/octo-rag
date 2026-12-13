import assert from 'node:assert/strict'
import { test } from 'node:test'

import { ConfigError, normalizeBaseUrl, resolveConfig } from '../dist/config.js'

test('base URLs are normalized to an API root', () => {
  assert.equal(normalizeBaseUrl('https://kb.example.com'), 'https://kb.example.com/api/v1')
  assert.equal(normalizeBaseUrl('https://kb.example.com/'), 'https://kb.example.com/api/v1')
  assert.equal(normalizeBaseUrl('https://kb.example.com/api/v1'), 'https://kb.example.com/api/v1')
  assert.equal(normalizeBaseUrl('https://kb.example.com/api/v2/'), 'https://kb.example.com/api/v2')
})

test('an empty programmatic config preserves the legacy defaults', () => {
  const config = resolveConfig(undefined)
  assert.equal(config.baseUrl, 'http://localhost:8080/api/v1')
  assert.equal(config.maxResults, 8)
  assert.equal(config.toolPrefix, 'weknora')
  assert.equal(config.resourceUrls, 'public')
  assert.deepEqual(config.knowledgeBaseIds, [])
  assert.deepEqual(config.tools, { listKnowledgeBases: true, search: true, readDocument: true, ask: true })
})

test('resourceUrls handle remains an explicit opt-out', () => {
  assert.equal(resolveConfig({ resourceUrls: 'handle' }).resourceUrls, 'handle')
})

test('a bad row fails the load and names every violation', () => {
  assert.throws(
    () => resolveConfig({ baseUrl: 'not-a-url', maxResults: -1, resourceUrls: 'nope', toolPrefix: '9bad' }),
    error => {
      assert.ok(error instanceof ConfigError)
      assert.match(error.message, /baseUrl must be an absolute URL/)
      assert.match(error.message, /maxResults must be a positive number/)
      assert.match(error.message, /resourceUrls must be "handle" or "public"/)
      assert.match(error.message, /toolPrefix must match/)
      return true
    },
  )
})

test('disabling every tool is refused', () => {
  assert.throws(
    () => resolveConfig({ tools: { listKnowledgeBases: false, search: false, readDocument: false, ask: false } }),
    /at least one tool must stay enabled/,
  )
})

test('blank strings collapse to unset rather than empty headers', () => {
  const config = resolveConfig({ apiKey: '   ', tenantId: '', agentId: 'agent-7' })
  assert.equal(config.apiKey, undefined)
  assert.equal(config.tenantId, undefined)
  assert.equal(config.agentId, 'agent-7')
})

test('the shipped bundle defaults to octo and selects the Octo environment as a unit', () => {
  const bundle = { fromEnvironment: true }
  assert.equal(resolveConfig(bundle, {}).toolPrefix, 'octo')
  const cliOnly = resolveConfig(bundle, {
    OCTO_TOKEN: 'unrelated-key',
    OCTO_RAG_HOST: 'https://cli.example.com',
    OCTO_RAG_API_KEY: 'cli-key',
  })
  assert.equal(cliOnly.toolPrefix, 'octo')
  assert.equal(cliOnly.baseUrl, 'http://localhost:8080/api/v1')
  assert.equal(cliOnly.apiKey, undefined)
  const config = resolveConfig(bundle, {
    OCTO_DSH_BASE_URL: 'https://octo.example.com/',
    OCTO_DSH_API_KEY: 'test-octo-key',
    OCTO_DSH_TENANT_ID: 'workspace',
    OCTO_DSH_AGENT_ID: 'assistant',
    OCTO_DSH_KNOWLEDGE_BASE_IDS: ' a, , b,',
    OCTO_DSH_RESOURCE_URLS: 'handle',
    WEKNORA_BASE_URL: 'https://previous.example.com',
    WEKNORA_API_KEY: 'test-legacy-key',
  })
  assert.equal(config.toolPrefix, 'octo')
  assert.equal(config.baseUrl, 'https://octo.example.com/api/v1')
  assert.equal(config.apiKey, 'test-octo-key')
  assert.equal(config.tenantId, 'workspace')
  assert.equal(config.agentId, 'assistant')
  assert.deepEqual(config.knowledgeBaseIds, ['a', 'b'])
  assert.equal(config.resourceUrls, 'handle')
})

test('a partial Octo environment never inherits another deployment or CLI settings', () => {
  const prior = {
    WEKNORA_BASE_URL: 'https://previous.example.com',
    WEKNORA_API_KEY: 'test-legacy-key',
    WEKNORA_TENANT_ID: 'legacy-workspace',
    WEKNORA_KNOWLEDGE_BASE_IDS: 'old-library',
    WEKNORA_AGENT_ID: 'old-agent',
    WEKNORA_RESOURCE_URLS: 'handle',
    OCTO_RAG_API_KEY: 'cli-key',
  }
  const bundle = { fromEnvironment: true }
  const next = resolveConfig(bundle, { ...prior, OCTO_DSH_BASE_URL: 'https://octo.example.com' })
  assert.equal(next.toolPrefix, 'octo')
  assert.equal(next.apiKey, undefined)
  assert.equal(next.tenantId, undefined)
  assert.equal(next.agentId, undefined)
  assert.deepEqual(next.knowledgeBaseIds, [])
  assert.equal(next.resourceUrls, 'public')
  const cleared = resolveConfig(bundle, { ...prior, OCTO_DSH_API_KEY: '' })
  assert.equal(cleared.baseUrl, 'http://localhost:8080/api/v1')
  assert.equal(cleared.apiKey, undefined)

  const previous = resolveConfig(bundle, prior)
  assert.equal(previous.toolPrefix, 'weknora')
  assert.equal(previous.baseUrl, 'https://previous.example.com/api/v1')
  assert.equal(previous.apiKey, 'test-legacy-key')
  assert.equal(previous.tenantId, 'legacy-workspace')
  assert.equal(previous.agentId, 'old-agent')
  assert.deepEqual(previous.knowledgeBaseIds, ['old-library'])
  assert.equal(previous.resourceUrls, 'handle')
})

test('explicit rows do not read the environment and overrides preserve one prefix', () => {
  const env = { OCTO_DSH_API_KEY: 'env-key', OCTO_DSH_BASE_URL: 'https://octo.example.com' }
  const manual = resolveConfig({ baseUrl: 'https://manual.example.com' }, env)
  assert.equal(manual.apiKey, undefined)
  assert.equal(manual.toolPrefix, 'weknora')
  assert.equal(resolveConfig({ fromEnvironment: true, toolPrefix: 'docs' }, env).toolPrefix, 'docs')
  assert.throws(() => resolveConfig({ fromEnvironment: 'true' }, env), /fromEnvironment must be a boolean/)
  for (const field of ['baseUrl', 'apiKey', 'tenantId']) {
    assert.throws(() => resolveConfig({ fromEnvironment: true, [field]: 'manual' }, env), /cannot be combined/)
  }
  assert.throws(() => resolveConfig({ fromEnvironment: true }, { OCTO_DSH_RESOURCE_URLS: 'nope' }), /resourceUrls/)
  assert.throws(() => resolveConfig({ knowledgeBaseIds: null }), /knowledgeBaseIds/)
})
