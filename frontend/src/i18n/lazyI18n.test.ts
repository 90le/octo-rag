import assert from 'node:assert/strict'
import { existsSync, mkdtempSync, readFileSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath, pathToFileURL } from 'node:url'

import i18n, {
  SUPPORTED_MAIN_LOCALES,
  initI18n,
  isLocaleLoaded,
  loadLocaleMessages,
  normalizeMainLocale,
  setI18nLanguage,
} from './index.ts'
import {
  LOCALE_BUNDLES,
  collectLocaleKeys,
  loadLocaleBundlesFromDisk,
  regeneratePrunedLocaleFiles,
  writePrunedLocaleFiles,
  type LocaleName,
} from './localeKeyAudit.ts'
import { DOMAIN_BY_NAMESPACE, LOCALE_DOMAINS } from './locales/domains.ts'

const I18N_DIR = dirname(fileURLToPath(import.meta.url))

test('i18n entry uses dynamic locale imports without static locale bundling', () => {
  const source = readFileSync(join(I18N_DIR, 'index.ts'), 'utf8')
  assert.equal(
    /^\s*import\s+[\w*{}\s,]+\s+from\s+['"]\.\/locales\//m.test(source),
    false,
    'src/i18n/index.ts must not statically import ./locales/* modules',
  )
  for (const locale of SUPPORTED_MAIN_LOCALES) {
    assert.match(
      source,
      new RegExp(`import\\(['"]\\./locales/${locale}\\.ts['"]\\)`),
      `missing dynamic import for ${locale}`,
    )
  }
})

test('lazy i18n loads active locale on demand and switches languages cleanly', async () => {
  assert.equal(isLocaleLoaded('en-US'), false)
  assert.equal(isLocaleLoaded('zh-TW'), false)

  const initial = await initI18n()
  assert.equal(initial, 'zh-CN')
  assert.equal(isLocaleLoaded('zh-CN'), true)
  assert.equal(i18n.global.t('common.close'), '关闭')

  // Concurrent loads for the same locale share one promise and resolve cleanly.
  const [enA, enB] = await Promise.all([
    loadLocaleMessages('en'),
    loadLocaleMessages('en-US'),
  ])
  assert.equal(enA, 'en-US')
  assert.equal(enB, 'en-US')

  const switched = await setI18nLanguage('en-US')
  assert.equal(switched, 'en-US')
  assert.equal(i18n.global.locale.value, 'en-US')
  assert.equal(isLocaleLoaded('en-US'), true)
  assert.equal(i18n.global.t('common.close'), 'Close')

  await setI18nLanguage('zh-CN')
})

test('embed i18n syncs slim active locale into shared utility i18n without downloading full main locale', async () => {
  const embedMod = await import('./embed.ts')

  assert.equal(isLocaleLoaded('zh-TW'), false)
  await embedMod.applyEmbedLocale('zh-TW')
  // Wait a microtask to ensure reactive locale watcher does not trigger main locale download.
  await Promise.resolve()

  assert.equal(i18n.global.locale.value, 'zh-TW')
  assert.equal(
    isLocaleLoaded('zh-TW'),
    false,
    'embed locale switch must not fetch the full main app locale bundle',
  )
  // Shared markdown/mermaid/tool/error utilities resolve natively on /embed/ from slim embed bundles.
  assert.notEqual(i18n.global.t('mermaid.diagram'), 'mermaid.diagram')
  assert.notEqual(i18n.global.t('tools.searchKnowledge'), 'tools.searchKnowledge')
  assert.equal(
    i18n.global.t('embedPublish.copyCode'),
    (LOCALE_BUNDLES['zh-TW'].embedPublish as Record<string, string>).copyCode,
  )

  await embedMod.applyEmbedLocale('en-US')
  assert.equal(
    i18n.global.t('embedPublish.copyCode'),
    (LOCALE_BUNDLES['en-US'].embedPublish as Record<string, string>).copyCode,
  )

  // If the full main locale is explicitly loaded later, merging still succeeds cleanly.
  await setI18nLanguage('zh-TW')
  assert.equal(isLocaleLoaded('zh-TW'), true)
  assert.equal(
    i18n.global.t('embedPublish.copyCode'),
    (LOCALE_BUNDLES['zh-TW'].embedPublish as Record<string, string>).copyCode,
  )

  await setI18nLanguage('zh-CN')
})

test('normalizeMainLocale resolves BCP-47 tags and falls back removed locales to zh-CN', () => {
  assert.equal(normalizeMainLocale('zh-CN'), 'zh-CN')
  assert.equal(normalizeMainLocale('zh'), 'zh-CN')
  assert.equal(normalizeMainLocale('zh-TW'), 'zh-TW')
  assert.equal(normalizeMainLocale('zh-HK'), 'zh-TW')
  assert.equal(normalizeMainLocale('zh-Hant-TW'), 'zh-TW')
  assert.equal(normalizeMainLocale('en-GB'), 'en-US')
  assert.equal(normalizeMainLocale('ja-JP'), 'zh-CN')
  assert.equal(normalizeMainLocale('ja'), 'zh-CN')
  assert.equal(normalizeMainLocale('ko-KR'), 'zh-CN')
  assert.equal(normalizeMainLocale('ko'), 'zh-CN')
  assert.equal(normalizeMainLocale('ru-RU'), 'zh-CN')
  assert.equal(normalizeMainLocale('ru'), 'zh-CN')
  assert.equal(normalizeMainLocale('unknown-tag'), 'zh-CN')
  assert.equal(normalizeMainLocale(''), 'zh-CN')
})

test('published locale modules cover the registered namespaces without shadowing', async () => {
  const disk = await loadLocaleBundlesFromDisk()
  for (const locale of SUPPORTED_MAIN_LOCALES) {
    assert.deepEqual(disk[locale], LOCALE_BUNDLES[locale])
    for (const domain of LOCALE_DOMAINS) {
      const file = join(I18N_DIR, 'locales', locale, domain + '.ts')
      const mod = await import(pathToFileURL(file).href)
      for (const key of Object.keys(mod.default)) {
        assert.equal(DOMAIN_BY_NAMESPACE[key], domain, locale + '.' + key)
      }
    }
  }
})

test('domain-split locale layout has disjoint namespaces and round-trips losslessly', async () => {
  const unmapped = Object.keys(LOCALE_BUNDLES['en-US']).filter(
    (ns) => !(ns in DOMAIN_BY_NAMESPACE),
  )
  assert.deepEqual(unmapped, [], `unmapped top-level namespaces: ${unmapped.join(', ')}`)

  const tmpDir = mkdtempSync(join(tmpdir(), 'weknora-i18n-roundtrip-'))
  try {
    writePrunedLocaleFiles(
      LOCALE_BUNDLES as unknown as Record<LocaleName, Record<string, unknown>>,
      tmpDir,
    )
    for (const locale of SUPPORTED_MAIN_LOCALES) {
      const seen = new Set<string>()
      for (const domain of LOCALE_DOMAINS) {
        const domainPath = join(tmpDir, locale, `${domain}.ts`)
        assert.ok(existsSync(domainPath), `missing ${locale}/${domain}.ts`)
        const mod = await import(pathToFileURL(domainPath).href)
        for (const ns of Object.keys(mod.default as Record<string, unknown>)) {
          assert.equal(seen.has(ns), false, `duplicate namespace ${ns} in ${locale}/${domain}.ts`)
          seen.add(ns)
        }
      }
    }

    const reloaded = await loadLocaleBundlesFromDisk(tmpDir)
    for (const [locale, expected] of Object.entries(LOCALE_BUNDLES)) {
      assert.deepEqual(reloaded[locale as LocaleName], expected, `${locale} round-trip mismatch`)
    }

    const prunedResult = await regeneratePrunedLocaleFiles(tmpDir)
    assert.equal(prunedResult.before, collectLocaleKeys(LOCALE_BUNDLES['en-US']).size)
    assert.ok(prunedResult.after > 0 && prunedResult.after <= prunedResult.before)
  } finally {
    rmSync(tmpDir, { recursive: true, force: true })
  }
})

test('a slower switch cannot restore an older locale', async () => {
  const first = setI18nLanguage('zh-TW')
  const last = setI18nLanguage('en-US')
  await Promise.all([first, last])
  assert.equal(i18n.global.locale.value, 'en-US')
  await setI18nLanguage('zh-CN')
})

test('main and embedded surfaces update the document language with the effective locale', async t => {
  const original = Object.getOwnPropertyDescriptor(globalThis, 'document')
  const documentElement = { lang: '' }
  Object.defineProperty(globalThis, 'document', { configurable: true, value: { documentElement } })
  t.after(() => {
    if (original) Object.defineProperty(globalThis, 'document', original)
    else Reflect.deleteProperty(globalThis, 'document')
  })
  await setI18nLanguage('en-US')
  assert.equal(documentElement.lang, 'en-US')
  const { applyEmbedLocale } = await import('./embed.ts')
  await applyEmbedLocale('zh-TW')
  assert.equal(documentElement.lang, 'zh-TW')
  await setI18nLanguage('zh-CN')
  assert.equal(documentElement.lang, 'zh-CN')
})
