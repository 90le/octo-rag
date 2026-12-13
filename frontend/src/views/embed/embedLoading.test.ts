import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'

function source(path: string) {
  return readFileSync(new URL(path, import.meta.url), 'utf8')
}

test('the embed shell defers chat controls and the local fallback icon sprite', () => {
  assert.match(source('../../../embed.html'), /src="%BASE_URL%config\.js"/)
  assert.match(source('../../components/EmbedTIcon.ts'), /import\.meta\.env\?\.BASE_URL/)
  assert.doesNotMatch(source('../../../embed.html'), /<script[^>]*tdesign-icons/)
  assert.doesNotMatch(source('../../embed-main.ts'), /from ['"]tdesign-vue-next['"]/)
  assert.match(source('../../embed-tdesign.ts'), /import\('\.\/embed-tdesign-chat'\)/)
  assert.match(source('../../components/EmbedTIcon.ts'), /tdesign-icons\/0\.4\.1\/fonts\/index\.js/)
  for (const path of ['./EmbedChatView.vue', '../../components/ProtectedResourcePreview.vue']) {
    assert.match(source(path), /await ensureEmbedChatTDesign\(app\)\s+return import\(/)
  }
})

test('page edit notifications keep the full TDesign entry out of chat', () => {
  const card = source('../chat/components/PageEditCard.vue')
  assert.match(card, /from ['"]tdesign-vue-next\/es\/message['"]/)
  assert.doesNotMatch(card, /from ['"]tdesign-vue-next['"]/)
})
