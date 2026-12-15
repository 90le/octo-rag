import assert from 'node:assert/strict'
import { test } from 'node:test'
import { expertProfilePrompt, unwrapProfileReply } from './octoExpertPrompt.ts'
import { expertPromptLabels } from '../../i18n/locales/octoExpertPrompt.ts'

test('collection prompt covers the capability profile without asking for routing or credentials', () => {
  const fields = Array.from(expertProfilePrompt.matchAll(/^## (.+)$/gm), match => match[1])
  assert.deepEqual(fields, ['职责', '产品别名', '业务背景', '排除项', '示例问题', '反例', '答偏关键词'])
  assert.match(expertProfilePrompt, /^# <必填，产品/m)
  assert.match(expertProfilePrompt, /仅收集能力说明/)
  assert.doesNotMatch(expertProfilePrompt, /account_id|group_id|bot_uid|roles|scope_ids|strategy|reuse_policy/)
  assert.equal(Object.keys(expertPromptLabels).length, 6)
  for (const labels of Object.values(expertPromptLabels)) {
    assert.deepEqual(Object.keys(labels), Object.keys(expertPromptLabels['zh-CN']))
  }
})

test('only unwrap a single Markdown block before server preview', () => {
  const doc = '# 产品甲\n## 职责\n解释产品指标'
  for (const fence of ['```', '~~~']) {
    for (const lang of ['markdown', 'MD', '']) {
      assert.equal(unwrapProfileReply(fence + lang + '\r\n' + doc + '\r\n' + fence), doc)
    }
  }
  const block = '```md\n' + doc + '\n```'
  for (const raw of [doc, block + '\n' + block, block + '\nextra', '```js\n' + doc + '\n```', '~~~\n' + doc,
    '---\nname: Product\n---\n' + doc, '~~~\n' + '名'.repeat(22000) + '\n~~~']) {
    assert.equal(unwrapProfileReply(raw), raw)
  }
})
