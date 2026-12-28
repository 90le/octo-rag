import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

const source = readFileSync(
  new URL('./SandboxConfigEditorDrawer.vue', import.meta.url), 'utf8')

test('Docker uses the connection image and only prefetches the standard image', () => {
  assert.match(source, /v-model="docker.image"/)
  assert.match(source, /ensure_standard: true/)
  assert.doesNotMatch(source, /desktop_enabled|ensure_desktop|replace_desktop|template_id/)
  assert.match(source, /type SandboxStepKey = 'connection' \| 'runtime'/)
})
