import assert from 'node:assert/strict'
import test from 'node:test'
import { reactive } from 'vue'
import { fixture, flush } from '../../test-utils/vueFixture'
import * as relayVersion from './relayVersion'

test('OctoRelaySimulation keeps outside_rule reachable, retries failed agent loads, and renders fix_path', async t => {
  let channelCalls = 0
  const simulatePayloads: Array<Record<string, unknown>> = []
  const auth = reactive({ effectiveTenantId: 1 })
  const f = fixture(t)
  const { vm } = f.component(new URL('./OctoRelaySimulation.vue', import.meta.url), {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    '@/stores/auth': { useAuthStore: () => auth },
    '@/api/agent': {
      listAllIMChannels: async () => {
        channelCalls++
        if (channelCalls === 1) throw new Error('network error')
        return { data: [{ platform: 'octo', enabled: true, agent_id: 'agent-1', tenant_id: 1, agent_name: 'Entry', name: 'Main' }] }
      },
    },
    '@/api/octoRelay': {
      readRelayRule: async () => ({ data: {} }),
      relayAvailability: async () => ({ data: [] }),
      simulateRelay: async (_id: string, body: Record<string, unknown>) => {
        simulatePayloads.push(body)
        return {
          data: {
            dry_run: true,
            sent: false,
            candidate: false,
            revision: 2,
            reason: 'unavailable',
            primary_blocker: 'channel_off',
            fix_path: '请在【渠道设置 → 协作】开启当前 IM 渠道的协作模式并保存。',
          },
        }
      },
    },
    './relayVersion': relayVersion,
  }, {
    target: { id: 'target-1', revision: 2, active_revision: 2, enabled: true, scope_ids: ['scope-allowed'], account_id: 'acct', group_id: 'grp', bot_uid: 'peer' },
    sources: [{ id: 'scope-allowed', display_name: 'Allowed' }, { id: 'scope-outside', display_name: 'Outside' }],
  })

  await flush()
  assert.equal(vm.agentsFailed, true)
  await vm.loadAgents()
  assert.equal(vm.agentsFailed, false)
  assert.equal(vm.agents.length, 1)

  // Selecting an outside source warns without disabling the simulate button.
  vm.scope = 'scope-outside'
  vm.question = '请查询指标'
  assert.equal(vm.outsideSource, true)
  assert.equal(vm.ready, true)

  // Unavailable responses surface fix_path directly from the SSOT preview payload.
  vm.agentId = 'agent-1'
  await vm.simulate()
  assert.equal(simulatePayloads.length, 1)
  assert.equal(simulatePayloads[0]?.scope_id, 'scope-outside')
  assert.equal(vm.result, 'unavailable')
  assert.equal(vm.resultHint, '请在【渠道设置 → 协作】开启当前 IM 渠道的协作模式并保存。')
})
