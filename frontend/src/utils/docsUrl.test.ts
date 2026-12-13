import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { test } from 'node:test'
import { DOC_PAGES, docsUrl, type DocPage } from './docsUrl'

test('each product help link opens a section of the bundled guide', () => {
  const guide = readFileSync(new URL('../../public/product-guide.html', import.meta.url), 'utf8')
  for (const page of Object.keys(DOC_PAGES) as DocPage[]) {
    const url = new URL(docsUrl(page), 'https://product.example')
    assert.equal(url.origin, 'https://product.example')
    assert.equal(url.pathname, '/product-guide.html')
    if (url.hash) assert.ok(guide.includes('id="' + url.hash.slice(1) + '"'), page)
  }
})

test('bundled guide, navigation, logos and notices preserve the deployment prefix', () => {
  const guide = readFileSync(new URL('../../public/product-guide.html', import.meta.url), 'utf8')
  for (const base of ['/octo', '/octo/', '/octo//']) {
    assert.equal(docsUrl('home', base), '/octo/product-guide.html')
    assert.equal(docsUrl('cli', base), '/octo/product-guide.html#cli')
    const url = new URL(docsUrl('home', base), 'https://product.example')
    for (const [, link] of guide.matchAll(/(?:src|href)="([^"]+)"/g)) {
      const { pathname } = new URL(link!, url)
      assert.ok(pathname.startsWith('/octo/'), pathname)
    }
  }
})
