// Run with plain Node in Docs check, before either site's npm dependencies exist.
// Keep user-facing entry points explicit. Historical names in protocol fields,
// upstream release notes and third-party package references are intentional.
import assert from 'node:assert/strict'
import { existsSync, readFileSync } from 'node:fs'
import { join } from 'node:path'

export function checkOctoSources(root) {
  const read = file => readFileSync(join(root, file), 'utf8').replaceAll('\r\n', '\n')
  const expect = (file, ...markers) => {
    const source = read(file)
    for (const marker of markers) {
      assert.ok(source.includes(marker), `${file}: missing ${marker}`)
    }
    return source
  }

  const checkGuide = (file, pattern, message, ...markers) => {
    const lines = expect(file, ...markers).split('\n')
    const badLine = lines.findIndex(line => pattern.test(line))
    if (badLine !== -1) assert.fail(`${file}:${badLine + 1}: ${message}`)
  }

  const repository = 'https://github.com/90le/octo-weknora'
  const header = expect('shared/header.ts', '业问 Octo', '秒针', repository)
  const version = read('VERSION').trim()
  assert.equal(JSON.parse(read('package.json')).version, version, 'Site and homepage versions differ')
  const appAssets = '../frontend/public/brand/'
  const fullCheckout = existsSync(join(root, '../frontend/package.json'))
  for (const file of ['yewen-horizontal.svg', 'yewen-horizontal-dark.svg', 'yewen-favicon.svg']) {
    assert.ok(header.includes(`/docs/brand/${file}`), `Missing public brand path for ${file}`)
    const asset = expect(`public/brand/${file}`, '<svg')
    if (fullCheckout) {
      assert.ok(asset === read(appAssets + file), `Sync website-docs/public/brand/${file} with the frontend`)
    }
  }

  expect('.vitepress/config.mts', 'productName', 'repositoryUrl', 'brandAssets.favicon')
  expect('.vitepress/theme/SiteHeader.vue', 'productName', 'repositoryUrl', 'brandAssets.light', 'brandAssets.dark')
  expect('homepage/app/layout.tsx', 'productName', 'brandAssets.favicon')
  expect('homepage/app/brand-logo.tsx', 'brandAssets.light', 'brandAssets.dark')
  const home = expect('homepage/app/page.tsx', 'productName', 'repositoryUrl', '05-clients/02-cli', '03-features/12-im-integration')
  // Check article links in the homepage before a full static export.
  const articles = new Set()
  for (const [, path] of home.matchAll(/(?:guide\(\s*|link:\s*)["'](0\d-[\w-]+\/[\w-]+)["']/g)) {
    articles.add(path)
    assert.ok(existsSync(join(root, path + '.md')), `homepage/app/page.tsx: missing ${path}.md`)
  }
  assert.ok(articles.size > 0, 'No homepage guide links found')

  checkGuide('01-getting-started/02-installation.md',
    /^\s*(?:make start-all|\.\/scripts\/start_all\.sh|docker compose up)\b/,
    'Use the Octo development or deployment configuration',
    repository, './scripts/dev.sh start', './scripts/dev.sh app', 'deploy/octo/compose.yaml')
  checkGuide('05-clients/02-cli.md',
    /^\s*(?:weknora\s|git clone https:\/\/github\.com\/Tencent\/WeKnora)/,
    'Use the Octo CLI and fork in runnable examples',
    repository, 'make -C cli build', 'octo auth login', 'OCTO_RAG_HOST', 'octo mcp serve')
  checkGuide('03-features/08-mcp.md',
    /^\s*(?:pip install|uvx)\b.*(?:weknora|octo)[\w-]*mcp/i,
    'Run the independent MCP adapter from local source',
    '--locked octo-mcp-server', 'OCTO_MCP_BASE_URL', 'OCTO_MCP_API_KEY')
  expect('03-features/13-embed-channel.md', '/octo-widget.js', 'Octo.init(', 'data-token-endpoint')
  console.log(`Octo site sources verified: branding, version, ${articles.size} guide links and connection examples.`)
}
