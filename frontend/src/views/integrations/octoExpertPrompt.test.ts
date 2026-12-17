import assert from 'node:assert/strict'
import { test } from 'node:test'
import { expertProfilePrompt, unwrapProfileReply, profilePreviewInput, hasUnknownProfileSections } from './octoExpertPrompt.ts'
import { expertPromptLabels } from '../../i18n/locales/octoExpertPrompt.ts'

test('collection prompt covers the member profile without asking for routing or credentials', () => {
  const fields = Array.from(expertProfilePrompt.matchAll(/^## (.+)$/gm), match => match[1])
  assert.deepEqual(fields, ['职责', '智能体简称', '别名', '业务背景', '排除项', '示例问题', '反例'])
  assert.equal(hasUnknownProfileSections(expertProfilePrompt), false)
  assert.doesNotMatch(expertProfilePrompt, /答偏|跑题|answer_exclusions/)
  assert.equal(profilePreviewInput('产品名称：示例\n职责：示例流程', '').document, '# 示例\n## 职责\n示例流程')
  assert.match(expertProfilePrompt, /^# <必填，智能体/m)
  assert.match(expertProfilePrompt, /办理的事项/)
  assert.doesNotMatch(expertProfilePrompt, /只读|不调用工具|不代办操作/)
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

test('plain introductions use only a name and responsibility, preserving structured profiles and unknown fields for review', () => {
  const doc = '# 云图\n## 职责\n解释报表和归因。'
  assert.deepEqual(profilePreviewInput('解释报表和归因。', '云图'), { document: doc, plain: true })
  assert.deepEqual(profilePreviewInput('名称：云图\n职责：解释报表和归因。', '其他'), { document: doc, plain: true })
  for (const text of [doc, '名称：云图\nscope_ids: example', 'roles: member', '名称：云图\n职责：## 业务背景\n示例', 'a'.repeat(65537)]) {
    assert.deepEqual(profilePreviewInput(text, '云图'), { document: text, plain: false })
  }
  assert.equal(profilePreviewInput('介绍：示例', '# 标题\n## 排除项').plain, false)
  assert.equal(hasUnknownProfileSections(doc), false)
  assert.equal(hasUnknownProfileSections(doc + '\n## 身份\n示例'), true)
})

test('rich introductions preserve aliases, explicit dates and examples for the preview endpoint', () => {
  assert.match(expertProfilePrompt, /知识日期：YYYY-MM-DD/)
  for (const text of ['名称：报表\n职责：指标说明\n别名：日报、周报\n知识日期：2025-01-02',
    'description: Report filters\naliases: Demo\nknowledge_date: 2025-01-02']) {
    assert.deepEqual(profilePreviewInput(text, 'Other'), { document: text, plain: true })
  }
  for (const labels of Object.values(expertPromptLabels)) assert.match(labels.knowledgeDatePreview, /\{date\}/)
})
