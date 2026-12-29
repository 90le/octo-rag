import assert from 'node:assert/strict'
import test from 'node:test'

import zhCN from '../../../i18n/locales/zh-CN.ts'
import zhTW from '../../../i18n/locales/zh-TW.ts'
import enUS from '../../../i18n/locales/en-US.ts'

for (const [locale, messages] of Object.entries({ zhCN, zhTW, enUS })) {
  test('Wiki recovery messages and counters are available in ' + locale, () => {
    const labels = messages.knowledgeEditor.wikiRecovery
    assert.deepEqual(Object.keys(labels).sort(), Object.keys(zhCN.knowledgeEditor.wikiRecovery).sort())
    for (const key of ['failed', 'partial', 'pending', 'running', 'completed', 'skipped', 'not_started'] as const) {
      assert.ok(labels[key].trim())
    }
    for (const key of ['pages', 'progress', 'usage', 'retrySelected', 'queued'] as const) {
      const params = (s: string) => s.match(/\{\w+\}/g)?.sort()
      assert.deepEqual(params(labels[key]), params(zhCN.knowledgeEditor.wikiRecovery[key]), key)
    }
  })
}
