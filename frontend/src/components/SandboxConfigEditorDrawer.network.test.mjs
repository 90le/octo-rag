import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

const source = readFileSync(
  new URL('./SandboxConfigEditorDrawer.vue', import.meta.url), 'utf8')

test('network policy lives in the runtime step, right below the runtime config', () => {
  const runtimeSections = source.indexOf("currentStepKey === 'runtime'")
  const networkSection = source.indexOf('settings.sandbox.sectionNetwork')
  const envSection = source.indexOf('settings.sandbox.sectionEnvironment')

  assert.ok(runtimeSections !== -1, 'runtime step must exist')
  assert.ok(networkSection !== -1, 'network policy section must exist')
  assert.ok(
    networkSection > runtimeSections && networkSection < envSection,
    'network policy must sit between the runtime config and the env vars',
  )
  assert.ok(
    !source.includes("currentStepKey === 'network'"),
    'network policy must not become a fourth wizard step',
  )
})

test('runtime numbers are laid out two per row with per-field tips', () => {
  const runtimeBlock = source.slice(
    source.indexOf('settings.sandbox.sectionRuntime'),
    source.indexOf('settings.sandbox.sectionNetwork'),
  )
  assert.ok(
    runtimeBlock.includes('form-grid form-grid--two'),
    'timeouts must be compressed into the two-column grid',
  )
  for (const key of [
    'dockerCpuLimitHelp',
    'dockerMemoryLimitHelp',
    'dockerPidsLimitHelp',
  ]) {
    assert.ok(
      runtimeBlock.includes(`:tips="$t('settings.sandbox.${key}')"`),
      `${key} must remain attached to its compressed field`,
    )
  }
})

test('docker network mode moved into the network policy section', () => {
  const networkBlock = source.slice(source.indexOf('settings.sandbox.sectionNetwork'))
  assert.ok(
    networkBlock.includes('settings.sandbox.dockerNetworkMode'),
    'the docker bridge/none selector belongs with the other network controls',
  )
  const runtimeBlock = source.slice(
    source.indexOf('settings.sandbox.sectionRuntime'),
    source.indexOf('settings.sandbox.sectionNetwork'),
  )
  assert.ok(
    !runtimeBlock.includes('settings.sandbox.dockerNetworkMode'),
    'and must no longer be duplicated in the runtime config',
  )
})

test('inbound is always credential-required and never shown', () => {
  assert.doesNotMatch(
    source,
    /settings\.sandbox\.inboundAccess/,
    'the inbound radio must not appear in the form',
  )
  assert.doesNotMatch(
    source,
    /allowPublicInbound/,
    'the form must not keep a public-inbound control',
  )
  assert.doesNotMatch(source, /allow_public_inbound|allow_out|deny_out/)
  assert.match(source, /payload\.docker = \{ \.\.\.docker \}/)
})

test('policy-restricted egress does not claim full outbound verification', () => {
  assert.match(
    source,
    /EGRESS_RESTRICTED_REASON = 'egress_restricted_by_policy'/,
    'the hint must recognize the skip reason the check API returns',
  )
  assert.match(
    source,
    /settings\.sandbox\.checkScopePolicyRestricted/,
    'deny-by-default must not reuse the "outbound was verified" copy',
  )
  const hintBlock = source.slice(
    source.indexOf('const checkScopeHint = computed'),
    source.indexOf('function checkDetail'),
  )
  const restrictedAt = hintBlock.indexOf('checkScopePolicyRestricted')
  const fullAt = hintBlock.indexOf('checkScopeFull')
  assert.ok(
    restrictedAt !== -1 && fullAt !== -1 && restrictedAt < fullAt,
    'policy-restricted copy must win over the full-verification claim',
  )
})
