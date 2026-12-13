import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import * as brand from '../../config/octoBrand'
import { fixture } from '../../test-utils/vueFixture'

test('product and legacy search terms find the assistant without overriding a custom name', t => {
  const { evaluate } = fixture(t)
  const { buildCommands, filterCommands } = evaluate(readFileSync(new URL('./commands.ts', import.meta.url), 'utf8'), {
    '@/config/octoBrand': brand,
    '@/config/contextualGuides': {},
    '@/stores/assistant': { useAssistantStore: () => ({ displayName: 'Workspace helper' }) },
    '@/stores/settings': {},
  })
  const commands = buildCommands({ t: (key: string, opts?: { name: string }) => opts?.name || key })
  for (const query of ['octo', '业问 Octo', '业问', '業問', 'WeKnora', 'Workspace helper']) {
    const [assistant] = filterCommands(commands, query)
    assert.equal(assistant.id, 'open-assistant', query)
    assert.equal(assistant.label, 'Workspace helper')
  }
})
