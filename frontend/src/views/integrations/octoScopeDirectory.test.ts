import assert from 'node:assert/strict'
import test from 'node:test'
import { createI18n } from 'vue-i18n'
import { fixture, flush } from '../../test-utils/vueFixture.ts'
import zh from '../../i18n/locales/zh-CN/channelTeam'
import en from '../../i18n/locales/en-US/channelTeam'
import tw from '../../i18n/locales/zh-TW/channelTeam'
import ja from '../../i18n/locales/ja-JP/channelTeam'
import ko from '../../i18n/locales/ko-KR/channelTeam'
import ru from '../../i18n/locales/ru-RU/channelTeam'

const messages = { 'zh-CN': zh, 'en-US': en, 'zh-TW': tw, 'ja-JP': ja, 'ko-KR': ko, 'ru-RU': ru }
const i18n = { useI18n: () => createI18n({ legacy: false, locale: 'zh-CN', messages }).global }

test('area labels, batch failures and connection warnings are translated in all six locales', () => {
  const translator = i18n.useI18n()
  for (const language of Object.keys(messages) as Array<keyof typeof messages>) {
    translator.locale.value = language
    const directory = messages[language].channelTeam.directory
    assert.equal(translator.t('channelTeam.directory.settings'), directory.settings)
    assert.match(translator.t('channelTeam.directory.stale409'), /409/)
    assert.match(translator.t('channelTeam.directory.warning'), /Octo/)
    const summary = translator.t('channelTeam.directory.outcome', { saved: 2, skipped: 3, failed: 4 })
    assert.match(summary, /2.*3.*4/)
    assert.doesNotMatch(summary, /[{}]/)
  }
})

test('leaving a bookmarked area invalidates pending requests before they can reopen the editor', async t => {
  let finish!: (result: unknown) => void
  const redirects: unknown[] = []
  const { vm } = fixture(t).component(new URL('./OctoScopePanel.vue', import.meta.url), {
    'vue-i18n': i18n,
    'vue-router': {
      useRoute: () => ({ query: { scope: 'area' } }),
      useRouter: () => ({ replace: (to: unknown) => redirects.push(to) }),
      onBeforeRouteLeave() {}, onBeforeRouteUpdate() {},
    },
    '@/stores/auth': { useAuthStore: () => ({ effectiveTenantId: 1, hasRole: () => true }) },
    '@/api/knowledge-base': { listKnowledgeBases: async () => ({ data: [] }) },
    '@/api/octo': {
      directoryGroups: async () => ({ data: { items: [], total: 0 } }),
      readOctoConfiguration: () => new Promise(resolve => { finish = resolve }),
    },
  }, { initialScopeId: 'area' })
  vm.home()
  finish({ data: { scope: { id: 'area', display_name: 'Previous area', group_id: 'group', account_id: 'bot' } } })
  await flush()
  assert.equal(vm.screen, 'directory')
  assert.equal(vm.scopeId, '')
  assert.equal(vm.activeGroup, null)
  assert.equal(redirects.length, 1)
})

test('closing the bot connection dialog discards input and ignores late identity responses', async t => {
  let finish!: (result: unknown) => void
  const { vm } = fixture(t).component(new URL('./OctoConnectionDialog.vue', import.meta.url), {
    'vue-i18n': i18n,
    'tdesign-vue-next': { MessagePlugin: { success() {} } },
    '@/api/octo': {
      probeConnection: () => new Promise(resolve => { finish = resolve }),
      saveConnection: async () => assert.fail('verification must not save a connection'),
    },
  }, { visible: true })
  vm.account = 'sample'
  vm.token = 'synthetic'
  const pending = vm.confirm()
  vm.visible = false
  finish({ data: { bot_uid: 'sample' } })
  await pending
  assert.equal(vm.account, '')
  assert.equal(vm.token, '')
  assert.equal(vm.identity, null)
  assert.equal(vm.saving, false)
})
