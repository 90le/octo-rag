import assert from 'node:assert/strict'
import test from 'node:test'
import { readFileSync } from 'node:fs'
import { parse } from '@vue/compiler-sfc'

const editor = readFileSync(new URL('./DataSourceEditorDialog.vue', import.meta.url), 'utf8')
const script = parse(editor).descriptor.scriptSetup!.content

test('the retained editors never create a temporary data source during selection', () => {
  assert.doesNotMatch(script, /\b(?:listResources|resolveResourceAncestors|deleteDataSource|ensureTempDataSource)\b/)
  assert.equal(script.match(/\bcreateDataSource\(/g)?.length, 1)
  assert.match(script, /async function handleSubmit\(\)[\s\S]*await createDataSource\(/)
})
