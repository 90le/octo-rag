import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

test('EffectiveCapabilityPreview queries backend effective-capabilities API with race guard', () => {
  const src = readFileSync(new URL('./EffectiveCapabilityPreview.vue', import.meta.url), 'utf8')
  assert.match(src, /getAgentEffectiveCapabilities\(props\.agentId,\s*selectedChannel\.value\)/)
  assert.match(src, /if \(seq !== fetchSeq\) return/)
  assert.match(src, /refreshKey\?:/)
  assert.match(src, /operation_catalog/)
  assert.match(src, /product_docs/)
  assert.match(src, /imBaselineNote/)
  assert.match(src, /value="web"/)
  assert.match(src, /value="im"/)
  assert.match(src, /value="embed"/)
})

test('BasicSection mounts EffectiveCapabilityPreview only in edit mode with an agent ID', () => {
  const basic = readFileSync(new URL('./sections/BasicSection.vue', import.meta.url), 'utf8')
  assert.match(basic, /<EffectiveCapabilityPreview\s+v-if="editorMode === 'edit' && editorAgent\?\.id"/)
  assert.match(basic, /:refresh-key="editorAgent\?\.updated_at"/)
})
