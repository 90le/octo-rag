import assert from 'node:assert/strict'
import test from 'node:test'
import * as policy from '../../utils/collaborationPolicy'
import { fixture } from '../../test-utils/vueFixture'

const labels: Record<string, string> = {
  'channelTeam.effective.unlimited': '不限',
  'channelTeam.effective.seconds': '{count} 秒',
  'channelTeam.effective.source': '来源：{source}',
  'channelTeam.effective.sources.system_default': '系统默认',
  'channelTeam.effective.sources.channel': '渠道设置',
  'channelTeam.effective.sources.agent': '智能体设置',
  'channelTeam.effective.sources.legacy_auto': '旧版自动 600 秒',
  'channelTeam.effective.fields.timeout_seconds': '成员执行时限',
  'channelTeam.effective.reasons.legacy_auto_600': '旧版未保存的自动值',
}
const i18n = {
  useI18n: () => ({
    locale: { value: 'zh-CN' },
    t: (key: string, params: Record<string, unknown> = {}) =>
      (labels[key] || key).replace(/\{(\w+)\}/g, (_, name) => String(params[name] ?? '')),
  }),
}
const limited = (value: number, source: string) => ({ value, state: 'limited', source })

test('effective policy summary distinguishes unlimited, legacy 600 and sources', t => {
  const view = {
    surface: 'im', legacy: true, requires_review: true,
    mode: { mode: 'auto', state: 'set', source: 'channel' },
    max_concurrency: limited(4, 'channel'), timeout_seconds: limited(600, 'legacy_auto'),
    model_call_limit: { value: 0, state: 'unlimited', source: 'agent' },
    token_limit: { value: 0, state: 'unlimited', source: 'agent' },
    cost_limit: { value: 0, state: 'unlimited', source: 'system_default' },
    main_task_deadline: { value: 0, state: 'unlimited', source: 'system_default' },
    external_reply_wait: limited(600, 'legacy_fallback'),
    child_inherits_policy: true, child_permissions_intersect: true,
    differences: [{
      field: 'timeout_seconds', stored: '0/unset', effective: '600', reason: 'legacy_auto_600',
    }],
  } as const
  const f = fixture(t)
  const { vm } = f.component(new URL('./EffectivePolicySummary.vue', import.meta.url), {
    'vue-i18n': i18n, '@/utils/collaborationPolicy': policy,
  }, { view })
  assert.equal(view.requires_review, true)
  assert.equal(vm.secondsText(view.timeout_seconds), '600 秒')
  assert.equal(vm.secondsText({ value: 0, state: 'unlimited', source: 'agent' }), '不限')
  assert.equal(vm.externalWaitText({ value: 0, state: 'unlimited', source: 'system_default' }), '600 秒')
  assert.equal(vm.externalWaitText({ value: 180, state: 'limited', source: 'channel' }), '180 秒')
  assert.equal(vm.sourceText(view.timeout_seconds), '来源：旧版自动 600 秒')
  assert.equal(vm.fieldText('timeout_seconds'), '成员执行时限')
  assert.equal(vm.reasonText('legacy_auto_600'), '旧版未保存的自动值')
  assert.equal(vm.quotaText(view.token_limit), '不限')
  assert.equal(vm.sourceText({ value: 0, state: 'limited', source: 'channel+agent' }), '来源：渠道设置 + 智能体设置')
})
