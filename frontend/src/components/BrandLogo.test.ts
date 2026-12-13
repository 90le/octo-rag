import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import * as vue from 'vue'
import { renderToString } from 'vue/server-renderer'
import * as brand from '../config/octoBrand'
import { fixture } from '../test-utils/vueFixture'
import { compileScript, compileStyle, parse } from 'vue/compiler-sfc'

test('BrandLogo applies dark-theme rules to the logo instead of the page root', () => {
  const filename = 'BrandLogo.vue'
  const { descriptor } = parse(readFileSync(new URL('./BrandLogo.vue', import.meta.url), 'utf8'), {
    filename,
  })
  const style = descriptor.styles[0]
  assert.ok(style?.scoped)

  const { code, errors } = compileStyle({
    filename,
    source: style.content,
    id: 'data-v-brand-logo',
    scoped: true,
  })
  assert.deepEqual(errors, [])
  assert.match(code, /html\[theme-mode="dark"\] \.brand-logo \.brand-logo__light\[data-v-brand-logo\]/)
  assert.match(code, /html\[theme-mode="dark"\] \.brand-logo \.brand-logo__dark\[data-v-brand-logo\]/)
  assert.doesNotMatch(code, /html\[theme-mode="dark"\]\s*[,\{]/)
})

test('logo renders both themes under the deployment prefix and keeps decorative images quiet', async t => {
  const f = fixture(t)
  const { descriptor } = parse(readFileSync(new URL('./BrandLogo.vue', import.meta.url), 'utf8'))
  const script = compileScript(descriptor, { id: 'octo-brand', inlineTemplate: true }).content
  const logo = f.evaluate(script, {
    vue,
    '@/config/octoBrand': { ...brand, publicAssetUrl: (file: string) => brand.publicAssetUrl(file, '/teams/octo/') },
  }).default
  const render = (props = {}) => renderToString(vue.createSSRApp({ render: () => vue.h(logo, props) }))
  const horizontal = await render()
  assert.ok(horizontal.includes('/teams/octo/brand/yewen-horizontal.svg'))
  assert.ok(horizontal.includes('/teams/octo/brand/yewen-horizontal-dark.svg'))
  assert.ok(horizontal.includes('alt="业问 Octo"'))
  const decorativeMark = await render({ decorative: true, mark: true })
  assert.ok(decorativeMark.includes('/teams/octo/brand/yewen-mark.svg'))
  assert.ok(decorativeMark.includes('/teams/octo/brand/yewen-mark-dark.svg'))
  // Vue SSR serializes an empty string as a bare attribute.
  assert.equal(decorativeMark.match(/\salt(?:="")?(?=\s|>)/g)?.length, 2, decorativeMark)
})
