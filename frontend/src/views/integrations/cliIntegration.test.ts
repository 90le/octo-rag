import assert from 'node:assert/strict'
import test from 'node:test'
import { spawnSync } from 'node:child_process'
import { existsSync } from 'node:fs'
import { join } from 'node:path'
import { ref } from 'vue'
import { fixture } from '../../test-utils/vueFixture'
import { docsUrl } from '../../utils/docsUrl'
import { buildCLIConnectCommand, buildCLIQuickStart, CLI_COMMANDS } from './cliIntegration'

test('CLI hosts preserve proxy prefixes and omit the SDK API suffix', () => {
  for (const [base, origin, host] of [
    ['https://kb.example.com/api/v1', 'https://ui.example.com', 'https://kb.example.com'],
    ['/app/weknora/api/v1', 'https://kb.example.com', 'https://kb.example.com/app/weknora'],
    ['http://127.0.0.1:19321/api/v1/', 'wails://wails.localhost', 'http://127.0.0.1:19321'],
    ['http://127.0.0.1:19321/api/v1', 'null', 'http://127.0.0.1:19321'],
  ]) {
    const command = buildCLIConnectCommand(base!, origin!)
    assert.ok(command.includes(`--host '${host}' --use &&\nocto-rag auth login`))
  }
})

test('unresolved desktop URLs use an explicit server placeholder', () => {
  assert.ok(buildCLIConnectCommand('/api/v1', 'null').includes("--host 'https://your-server.com'"))
  assert.ok(buildCLIConnectCommand('/api/v1', 'wails://wails.localhost').includes("--host 'https://your-server.com'"))
})

test('copyable host arguments remain literal in a POSIX shell', () => {
  const host = "https://kb.example.com/team'/$HOME/`printf-injected`/$(printf-injected)"
  const command = buildCLIConnectCommand(`${host}/api/v1`, 'https://kb.example.com')
  const argument = command.split(' --host ')[1]!.split(' --use')[0]!
  const gitShell = join(process.env.ProgramFiles || '', 'Git', 'bin', 'sh.exe')
  const shell = process.platform === 'win32' ? (existsSync(gitShell) ? gitShell : 'sh.exe') : '/bin/sh'
  const result = spawnSync(shell, ['-c', `printf '%s' ${argument}`], { encoding: 'utf8' })
  assert.equal(result.status, 0)
  assert.equal(result.stderr, '')
  assert.equal(result.stdout, "https://kb.example.com/team'/$HOME/%60printf-injected%60/$(printf-injected)")
})

test('CLI install, login, commands and MCP snippets agree on both binary names', () => {
  assert.deepEqual(CLI_COMMANDS, ['octo-rag', 'octo'])
  for (const command of CLI_COMMANDS) {
    const { steps, examples } = buildCLIQuickStart('/proxy/api/v1', 'https://kb.example', command)
    assert.ok(steps[0]!.command.includes(`go build -o bin/${command} .`))
    assert.equal(steps[1]!.command, `${command} profile add octo --host 'https://kb.example/proxy' --use &&\n${command} auth login`)
    for (const line of [steps[2]!.command, examples[0]!.command].join('\n').split('\n')) {
      assert.ok(line.startsWith(`${command} `))
    }
    assert.deepEqual(JSON.parse(examples[1]!.command).mcpServers, {
      octo: { command, args: ['--profile', 'octo', 'mcp', 'serve'] },
    })
  }
})

test('changing command or server refreshes the actual landing page and its copy action', t => {
  const f = fixture(t)
  const apiBaseUrlDisplay = ref('/proxy/api/v1')
  const copy = t.mock.fn()
  const open = t.mock.fn()
  Object.assign(f.window, { location: { origin: 'https://kb.example' }, open })
  const { vm } = f.component(new URL('./CliIntegrationLanding.vue', import.meta.url), {
    '@/composables/useApiBaseUrlDisplay': { useApiBaseUrlDisplay: () => ({ apiBaseUrlDisplay }) },
    '@/utils/clipboard': { copyWithToast: copy },
    '@/utils/docsUrl': { docsUrl },
    './cliIntegration': { buildCLIQuickStart, CLI_COMMANDS },
  })
  assert.equal(vm.selectedCommand, 'octo-rag')
  assert.ok(vm.quickStart.steps[1].command.includes("'https://kb.example/proxy'"))
  assert.equal(JSON.parse(vm.quickStart.examples[1].command).mcpServers.octo.command, 'octo-rag')
  vm.selectedCommand = 'octo'
  apiBaseUrlDisplay.value = 'https://service.example/api/v1'
  vm.copy(vm.quickStart.steps[1].command)
  assert.deepEqual([...copy.mock.calls[0]!.arguments], [
    "octo profile add octo --host 'https://service.example' --use &&\nocto auth login",
    'integrations.cli.copied',
  ])
  assert.equal(JSON.parse(vm.quickStart.examples[1].command).mcpServers.octo.command, 'octo')
  vm.openDocs()
  assert.deepEqual([...open.mock.calls[0]!.arguments], ['/product-guide.html#cli', '_blank', 'noopener,noreferrer'])
})
