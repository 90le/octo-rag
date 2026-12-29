import assert from 'node:assert/strict'
import { test } from 'node:test'

import { BUILT_IN_DEFAULT, resolveDefaultLocale } from './resolveDefaultLocale.ts'

test('resolveDefaultLocale prefers runtime over build-time default', () => {
  assert.equal(resolveDefaultLocale('en-US', 'zh-TW'), 'en-US')
})

test('resolveDefaultLocale falls back to build-time then built-in default', () => {
  assert.equal(resolveDefaultLocale('', 'zh-TW'), 'zh-TW')
  assert.equal(resolveDefaultLocale('', 'en-US'), 'en-US')
  assert.equal(resolveDefaultLocale(undefined, undefined), BUILT_IN_DEFAULT)
})

test('resolveDefaultLocale trims whitespace around supported tags', () => {
  assert.equal(resolveDefaultLocale(' en-US '), 'en-US')
})

test('resolveDefaultLocale falls back removed and unknown locales to built-in default', () => {
  assert.equal(resolveDefaultLocale('ja-JP'), BUILT_IN_DEFAULT)
  assert.equal(resolveDefaultLocale('ko-KR'), BUILT_IN_DEFAULT)
  assert.equal(resolveDefaultLocale('ru-RU'), BUILT_IN_DEFAULT)
  assert.equal(resolveDefaultLocale('ja'), BUILT_IN_DEFAULT)
  assert.equal(resolveDefaultLocale('ko'), BUILT_IN_DEFAULT)
  assert.equal(resolveDefaultLocale('ru'), BUILT_IN_DEFAULT)
  assert.equal(resolveDefaultLocale('', 'ja-JP'), BUILT_IN_DEFAULT)
  assert.equal(resolveDefaultLocale('', 'ko-KR'), BUILT_IN_DEFAULT)
  assert.equal(resolveDefaultLocale('', 'ru-RU'), BUILT_IN_DEFAULT)
  assert.equal(resolveDefaultLocale('fr-FR'), BUILT_IN_DEFAULT)
  assert.equal(resolveDefaultLocale('en-US"};alert(1);//'), BUILT_IN_DEFAULT)
  assert.equal(resolveDefaultLocale('   '), BUILT_IN_DEFAULT)
})
