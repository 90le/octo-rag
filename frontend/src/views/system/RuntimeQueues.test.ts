import assert from 'node:assert/strict'
import test from 'node:test'
import { reactive, ref } from 'vue'
import { fixture, flush } from '../../test-utils/vueFixture.ts'

test('queue details and pending actions cannot survive a tenant or permission change', async t => {
  const auth = reactive({ effectiveTenantId: 1, currentTenantRole: 'admin' })
  let complete!: (result: unknown) => void
  let finish!: () => void
  let actions = 0
  const messages: unknown[] = []
  const { vm } = fixture(t).component(new URL('./RuntimeQueues.vue', import.meta.url), {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key, locale: ref('en') }) },
    'tdesign-vue-next': { MessagePlugin: { success: (m: string) => messages.push(m) } },
    '@/stores/auth': { useAuthStore: () => auth },
    '@/api/system': {
      listSandboxConfigs: async () => ({ data: [] }),
      getRuntimeQueues: async () => ({ available: true, queues: [{ name: 'main' }] }),
      getRuntimeTasks: () => new Promise(resolve => { complete = resolve }),
      mutateRuntimeTask: () => new Promise<void>(resolve => { actions++; finish = resolve }),
    },
  })
  await flush()
  vm.openRuntimeTasks({ name: 'main' }, 'pending')
  auth.effectiveTenantId = 2
  complete({ available: true, tasks: [{ id: 'previous' }] })
  await flush()
  assert.equal(vm.tasks.length, 0)
  assert.equal(vm.taskDrawerVisible, false)
  vm.openRuntimeTasks({ name: 'main' }, 'pending')
  complete({ available: true, tasks: [{ id: 'current' }] })
  await flush()
  const pending = vm.runTaskAction(vm.tasks[0], 'retry')
  await vm.runTaskAction(vm.tasks[0], 'retry')
  assert.equal(actions, 1)
  auth.currentTenantRole = 'member'
  finish()
  await pending
  assert.equal(vm.tasks.length, 0)
  assert.equal(vm.taskDrawerVisible, false)
  assert.equal(messages.length, 0)
})
