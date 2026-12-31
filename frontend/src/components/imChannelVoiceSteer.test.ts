import { test } from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { channelLabels } from '../i18n/locales/channelLabels'

const VOICE_AND_STEER_KEYS = [
  'voiceTranscription',
  'voiceTranscriptionHint',
  'sendMode',
  'sendModeQueue',
  'sendModeSteer',
  'sendModeHint',
] as const

test('voice transcription and send_mode labels exist across all 3 locales', () => {
  for (const locale of ['zh-CN', 'zh-TW', 'en-US'] as const) {
    const bundle = channelLabels[locale]
    for (const key of VOICE_AND_STEER_KEYS) {
      assert.equal(typeof bundle[key], 'string', `${locale}.${key} missing`)
      assert.ok(bundle[key].trim().length > 0, `${locale}.${key} empty`)
    }
  }
})

test('IMChannelPanel exposes opt-in allow_voice_transcription (default false) and send_mode (default queue)', () => {
  const source = readFileSync(new URL('./IMChannelPanel.vue', import.meta.url), 'utf8')
  assert.match(source, /allow_voice_transcription:\s*false/)
  assert.match(source, /send_mode:\s*'queue'/)
  assert.match(source, /v-model="formData\.credentials\.allow_voice_transcription"/)
  assert.match(source, /formData\.credentials\.send_mode\s*=\s*'queue'/)
  assert.match(source, /formData\.credentials\.send_mode\s*=\s*'steer'/)
})

test('IMChannelPanel exposes configurable max_attachment_mb (1-100, default 20) with 3-locale labels', () => {
  for (const locale of ['zh-CN', 'zh-TW', 'en-US'] as const) {
    const bundle = channelLabels[locale]
    for (const key of ['maxAttachmentMb', 'maxAttachmentMbHint', 'maxAttachmentMbInvalid'] as const) {
      assert.equal(typeof bundle[key], 'string', `${locale}.${key} missing`)
      assert.ok(bundle[key].trim().length > 0, `${locale}.${key} empty`)
    }
  }
  const source = readFileSync(new URL('./IMChannelPanel.vue', import.meta.url), 'utf8')
  assert.match(source, /max_attachment_mb:\s*20/)
  assert.match(source, /v-model="formData\.credentials\.max_attachment_mb"/)
  assert.match(source, /rawMaxAttachment < 1 \|\| rawMaxAttachment > 100/)
})
