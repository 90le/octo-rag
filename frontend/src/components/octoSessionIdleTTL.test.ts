import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { channelLabels } from '../i18n/locales/channelLabels'
import {
  convertIdleTTLDraftUnit,
  idleTTLDraftToMinutes,
  idleTTLUnitRange,
  isValidOctoSessionIdleTTLMinutes,
  minutesToIdleTTLDraft,
} from './octoSessionIdleTTL'

const IDLE_TTL_KEYS = [
  'sessionIdleTtl',
  'sessionIdleTtlHint',
  'sessionIdleTtlUnitMinutes',
  'sessionIdleTtlUnitHours',
  'sessionIdleTtlUnitDays',
  'sessionIdleTtlInvalid',
] as const

test('session idle TTL labels exist across all 3 locales', () => {
  for (const locale of ['zh-CN', 'zh-TW', 'en-US'] as const) {
    const bundle = channelLabels[locale]
    for (const key of IDLE_TTL_KEYS) {
      assert.equal(typeof bundle[key], 'string', `${locale}.${key} missing`)
      assert.ok(bundle[key].trim().length > 0, `${locale}.${key} empty`)
    }
  }
})

test('minutesToIdleTTLDraft converts stored minutes into readable unit drafts', () => {
  assert.deepEqual(minutesToIdleTTLDraft(0), { enabled: false, value: 4, unit: 'hours' })
  assert.deepEqual(minutesToIdleTTLDraft(undefined), { enabled: false, value: 4, unit: 'hours' })
  assert.deepEqual(minutesToIdleTTLDraft(30), { enabled: true, value: 30, unit: 'minutes' })
  assert.deepEqual(minutesToIdleTTLDraft(90), { enabled: true, value: 90, unit: 'minutes' })
  assert.deepEqual(minutesToIdleTTLDraft(120), { enabled: true, value: 2, unit: 'hours' })
  assert.deepEqual(minutesToIdleTTLDraft(240), { enabled: true, value: 4, unit: 'hours' })
  assert.deepEqual(minutesToIdleTTLDraft(1440), { enabled: true, value: 1, unit: 'days' })
  assert.deepEqual(minutesToIdleTTLDraft(43200), { enabled: true, value: 30, unit: 'days' })
})

test('idleTTLDraftToMinutes and validation handle enabled, disabled, and invalid values', () => {
  assert.equal(idleTTLDraftToMinutes({ enabled: false, value: 4, unit: 'hours' }), 0)
  assert.equal(idleTTLDraftToMinutes({ enabled: true, value: 0, unit: 'minutes' }), 0)
  assert.equal(idleTTLDraftToMinutes({ enabled: true, value: 5, unit: 'minutes' }), 5)
  assert.equal(idleTTLDraftToMinutes({ enabled: true, value: 2, unit: 'hours' }), 120)
  assert.equal(idleTTLDraftToMinutes({ enabled: true, value: 1, unit: 'days' }), 1440)
  assert.equal(idleTTLDraftToMinutes({ enabled: true, value: 30, unit: 'days' }), 43200)
  assert.ok(Number.isNaN(idleTTLDraftToMinutes({ enabled: true, value: 1.5, unit: 'hours' })))

  assert.equal(isValidOctoSessionIdleTTLMinutes(0), true)
  assert.equal(isValidOctoSessionIdleTTLMinutes(5), true)
  assert.equal(isValidOctoSessionIdleTTLMinutes(43200), true)
  assert.equal(isValidOctoSessionIdleTTLMinutes(-1), false)
  assert.equal(isValidOctoSessionIdleTTLMinutes(4), false)
  assert.equal(isValidOctoSessionIdleTTLMinutes(43201), false)
  assert.equal(isValidOctoSessionIdleTTLMinutes(Number.NaN), false)
})

test('convertIdleTTLDraftUnit converts cleanly across minutes, hours, and days', () => {
  assert.deepEqual(
    convertIdleTTLDraftUnit({ enabled: true, value: 2, unit: 'hours' }, 'minutes'),
    { enabled: true, value: 120, unit: 'minutes' },
  )
  assert.deepEqual(
    convertIdleTTLDraftUnit({ enabled: true, value: 120, unit: 'minutes' }, 'hours'),
    { enabled: true, value: 2, unit: 'hours' },
  )
  assert.deepEqual(
    convertIdleTTLDraftUnit({ enabled: true, value: 24, unit: 'hours' }, 'days'),
    { enabled: true, value: 1, unit: 'days' },
  )
  assert.deepEqual(
    convertIdleTTLDraftUnit({ enabled: true, value: 1, unit: 'days' }, 'hours'),
    { enabled: true, value: 24, unit: 'hours' },
  )
  assert.deepEqual(
    convertIdleTTLDraftUnit({ enabled: true, value: 30, unit: 'minutes' }, 'hours'),
    { enabled: true, value: 1, unit: 'hours' },
  )
  assert.deepEqual(idleTTLUnitRange('minutes'), { min: 5, max: 43200 })
  assert.deepEqual(idleTTLUnitRange('hours'), { min: 1, max: 720 })
  assert.deepEqual(idleTTLUnitRange('days'), { min: 1, max: 30 })
})

test('IMChannelPanel wires session_idle_ttl_minutes for Octo channels only', () => {
  const source = readFileSync(new URL('./IMChannelPanel.vue', import.meta.url), 'utf8')
  assert.match(source, /session_idle_ttl_minutes:\s*0/)
  assert.match(source, /minutesToIdleTTLDraft/)
  assert.match(source, /idleTTLDraftToMinutes/)
  assert.match(source, /isValidOctoSessionIdleTTLMinutes/)
  assert.match(source, /tr\('sessionIdleTtl'\)/)
})
