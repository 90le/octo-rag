import assert from 'node:assert/strict'
import test, { type TestContext } from 'node:test'
import { reactive } from 'vue'
import { createI18n } from 'vue-i18n'
import { channelLabels } from '../i18n/locales/channelLabels'
import * as webOwner from '../api/agent/webOwner'
import { fixture, flush } from '../test-utils/vueFixture'
import * as limits from './collaborationLimits'
import * as team from './octoChannelTeam'

const defaults = {
  mode: 'auto', max_concurrency: 4, timeout_seconds: 600,
  progress_card: true, show_names: true, show_tools: true, allow_admin_stop: true,
} as const
const disabled = {
  mode: 'off', max_concurrency: 2, timeout_seconds: 60,
  progress_card: false, show_names: false, show_tools: false, allow_admin_stop: false,
} as const

test('channel defaults are isolated and do not override stored opt-outs or forward unrelated fields', () => {
  const draft = team.readChannelTeam()!
  assert.deepEqual({ ...draft }, defaults)
  draft.mode = 'off'
  assert.deepEqual(team.readChannelTeam(), defaults)
  const unexpected = { ...disabled, members: [], pricing: {} }
  assert.equal(team.readChannelTeam(unexpected), null)
  assert.deepEqual(team.channelTeamPayload(unexpected), disabled)
  assert.deepEqual(team.readChannelTeam({ progress_card: false }), { ...defaults, progress_card: false })
  for (const raw of [null, false, [], 'off', { mode: 'unsupported' }, { show_tools: 'false' }]) {
    assert.equal(team.readChannelTeam(raw), null)
  }
  for (const max_concurrency of [0, 5, 1.5, NaN]) {
    assert.equal(team.channelTeamPayload({ ...defaults, max_concurrency }), null)
  }
  for (const timeout_seconds of [9, 3601, 60.5, NaN]) {
    assert.equal(team.channelTeamPayload({ ...defaults, timeout_seconds }), null)
  }
  assert.equal(limits.validCollaborationLimits(1, 10), true)
  assert.equal(limits.validCollaborationLimits(4, 3600), true)
  assert.equal(limits.validCollaborationLimits(5, 3601, 10, 7200), false)
})

const i18n = { useI18n: () => ({ t: (key: string) => key }) }

test('shared mode and limit controls respect a stricter parent policy', t => {
  const f = fixture(t)
  const { vm } = f.component(new URL('./CollaborationLimits.vue', import.meta.url), {
    'vue-i18n': i18n, './collaborationLimits': limits,
  }, {
    mode: 'auto', maxConcurrency: 2, timeoutSeconds: 90, maxConcurrencyLimit: 2, maxSecondsLimit: 90,
  })
  assert.deepEqual(Array.from(vm.concurrencyOptions), [1, 2])
  assert.equal(vm.secondsLimit, 90)
  assert.deepEqual(Array.from(vm.modes, (item: { mode: string }) => item.mode), ['auto', 'required', 'off'])
  assert.equal(vm.limitsValid, true)
  vm.chooseTimeout(600)
  assert.equal(vm.timeoutSeconds, 90)
  assert.equal(vm.presetSelected, false)
  vm.timeoutSeconds = 91
  assert.equal(vm.limitsValid, false)
  vm.timeoutSeconds = 60
  vm.maxConcurrency = 3
  assert.equal(vm.limitsValid, false)
})

test('minute presets write seconds, preserve old exact values and respect disabled controls', t => {
  const f = fixture(t)
  const updates: number[] = []
  const controls = (disabled: boolean) => f.component(new URL('./CollaborationLimits.vue', import.meta.url), {
    'vue-i18n': i18n, './collaborationLimits': limits,
  }, { mode: 'auto', maxConcurrency: 2, timeoutSeconds: 137, disabled,
    'onUpdate:timeoutSeconds': (n: number) => updates.push(n) }).vm
  const vm = controls(false)
  assert.equal(vm.timeoutSeconds, 137)
  assert.deepEqual([...limits.collaborationTimeoutPresets], [600, 1800, 3600])
  for (const seconds of limits.collaborationTimeoutPresets) {
    vm.chooseTimeout(seconds)
  }
  vm.chooseTimeout(3601)
  const locked = controls(true)
  locked.chooseTimeout(600)
  assert.equal(locked.timeoutSeconds, 137)
  assert.deepEqual(updates, [600, 1800, 3600])
})

function fullChannel(collaboration?: unknown) {
  return {
    id: 'channel', agent_id: 'agent', platform: 'octo', enabled: true, name: 'Fixture',
    mode: 'websocket', output_mode: 'full', credentials: {},
    public_config: {
      account_id: 'account', bot_uid: 'bot', dm_access_mode: 'disabled', dm_knowledge_base_ids: [],
      allowed_bot_uids: ['allowed'], auto_recover_on_kick: false, collaboration,
    },
  }
}

function panel(t: TestContext, api: Record<string, unknown> = {}, translation: object = i18n) {
  const f = fixture(t)
  const auth = reactive({ currentTenantId: 1, effectiveTenantId: 1, admin: true, hasRole() { return this.admin } })
  const writes: { id: string, credentials: Record<string, unknown>, private_preview?: string, enabled?: boolean }[] = []
  const previews: Record<string, unknown>[] = []
  const notices: string[] = []
  const notify = (msg: string) => notices.push(msg)
  const write = async (id: string, payload: object) => writes.push(JSON.parse(JSON.stringify({ id, ...payload })))
  const { vm } = f.component(new URL('./IMChannelPanel.vue', import.meta.url), {
    'vue-i18n': translation,
    'tdesign-vue-next': { MessagePlugin: { success: notify, warning: notify, error: notify } },
    '@/stores/auth': { useAuthStore: () => auth },
    '@/stores/chatResources': { useChatResourcesStore: () => ({
      rawKnowledgeBases: [], agents: [], ensureAgents() {}, ensureKnowledgeBases() {},
    }) },
    '@/api/agent': {
      listAllIMChannels: async () => ({ data: [] }),
      listIMChannels: async () => ({ data: [fullChannel(disabled)] }),
      getIMChannelWebOwner: async () => ({ bound: false }),
      listIMChannelRuntimeEvents: async () => ({ data: [] }),
      previewOctoPrivatePolicy: async ({ credentials }: { credentials: Record<string, unknown> }) => {
        previews.push(credentials)
        return { data: { token: 'fixture-preview' } }
      },
      createIMChannel: write, updateIMChannel: write, ...api,
    },
    '@/api/agent/webOwner': webOwner,
    '@/api/octo': { listConnections: async () => ({ data: [] }), connectionIdentity: async () => ({ data: { bot_uid: 'bot' } }) },
    '@/utils/clipboard': {}, '@/utils/optionalString': { normalizeOptionalString: () => undefined }, '@/utils/api-base': {},
    './octoChannelTeam': team,
    ...Object.fromEntries(['wecom', 'feishu', 'lark', 'slack', 'telegram', 'dingtalk', 'mattermost', 'wechat', 'yunzhijia']
      .map(icon => ['@/assets/img/im/' + icon + '.svg', {}])),
    '@/assets/img/im/qqbot.png': {},
  })
  return { vm, auth, writes, previews, notices }
}

test('saving only a new timeout and reopening the channel reads the persisted seconds', async t => {
  let stored: team.ChannelTeam = { ...defaults, timeout_seconds: 137 }
  const { vm, writes } = panel(t, { listIMChannels: async () => ({ data: [fullChannel(stored)] }) })
  const channel = { id: 'channel', agent_id: 'agent', platform: 'octo' }
  await vm.editChannel(channel)
  assert.equal(vm.octoTeamDraft.timeout_seconds, 137)
  vm.octoTeamDraft.timeout_seconds = 1800
  vm.wizardStep = 4
  await vm.handleDrawerConfirm()
  assert.deepEqual(writes[0]!.credentials, { collaboration: { timeout_seconds: 1800 } })
  stored = { ...stored, ...(writes[0]!.credentials.collaboration as Partial<team.ChannelTeam>) }
  await vm.editChannel(channel)
  assert.equal(vm.octoTeamDraft.timeout_seconds, 1800)
})

test('editing a group policy loads full channel settings and saves a detached policy without changing private access', async t => {
  const { vm, writes, previews } = panel(t)
  await vm.editChannel({ id: 'channel', agent_id: 'agent', platform: 'octo' })
  assert.equal(vm.stepTitles[4], 'channelTeam.tab')
  assert.deepEqual({ ...vm.octoTeamDraft }, disabled)
  assert.equal(vm.formData.credentials.collaboration, undefined)
  vm.wizardStep = 4
  vm.octoTeamDraft.mode = 'required'
  vm.octoTeamDraft.show_names = true
  assert.equal(vm.editingChannel.public_config.collaboration.mode, 'off')
  assert.equal(vm.octoPrivateChanged, false)
  await vm.handleDrawerConfirm()
  assert.equal(previews.length, 0)
  assert.equal(writes.length, 1)
  assert.deepEqual(writes[0], {
    id: 'channel',
    credentials: { collaboration: { mode: 'required', show_names: true } },
  })
  assert.equal(vm.showCreateDialog, false)
  assert.equal(vm.octoTeamDraft, null)
})

test('a combined change to collaboration, enabled state and private access still requires a matching preview', async t => {
  const { vm, writes, previews } = panel(t)
  await vm.editChannel(fullChannel(defaults))
  vm.octoTeamDraft.progress_card = false
  vm.octoPrivateDraft.mode = 'creator_only'
  vm.editingEnabled = false
  vm.wizardStep = 4
  await vm.handleDrawerConfirm()
  assert.equal(vm.wizardStep, 2)
  assert.equal(writes.length, 0)
  assert.equal(previews.length, 1)
  assert.equal(previews[0]!.collaboration, undefined)
  await vm.handleDrawerConfirm()
  assert.equal(writes.length, 1)
  const saved = writes[0]!
  assert.equal(saved.id, 'channel')
  assert.equal(saved.enabled, false)
  assert.equal(saved.private_preview, 'fixture-preview')
  assert.equal(saved.credentials.dm_access_mode, 'creator_only')
  assert.deepEqual(saved.credentials.collaboration, { progress_card: false })
  assert.deepEqual(saved.credentials.allowed_bot_uids, ['allowed'])
  assert.equal(saved.credentials.auto_recover_on_kick, false)
})

test('new channels keep private preview separate, reset when switching platforms and start disabled', async t => {
  const { vm, writes, previews } = panel(t)
  vm.openCreate()
  vm.formData.target_agent_id = 'agent'
  const selectPlatform = (platform: string) => {
    vm.formData.platform = platform
    vm.onPlatformChange(platform)
  }
  selectPlatform('octo')
  vm.octoTeamDraft.mode = 'off'
  selectPlatform('wecom')
  assert.equal(vm.stepTitles.length, 4)
  assert.equal(vm.octoTeamDraft, null)
  selectPlatform('octo')
  assert.deepEqual({ ...vm.octoTeamDraft }, defaults)
  await flush()
  Object.assign(vm.formData.credentials, { account_id: 'account', bot_uid: 'bot' })
  vm.wizardStep = 2
  await vm.handleDrawerConfirm()
  assert.equal(vm.wizardStep, 2)
  assert.equal(writes.length, 0)
  assert.equal(previews.length, 1)
  assert.equal(previews[0]!.collaboration, undefined)
  await vm.handleDrawerConfirm()
  await vm.handleDrawerConfirm()
  assert.equal(vm.wizardStep, 4)
  assert.equal(writes.length, 0)
  vm.octoTeamDraft.show_tools = false
  await vm.handleDrawerConfirm()
  assert.equal(writes.length, 1)
  assert.equal(writes[0]!.id, 'agent')
  assert.equal(writes[0]!.enabled, false)
  assert.equal(writes[0]!.private_preview, 'fixture-preview')
  assert.deepEqual(writes[0]!.credentials.collaboration, { ...defaults, show_tools: false })
})

test('unrelated edits omit the team policy, including unreadable or explicitly disabled policies', async t => {
  const { vm, writes } = panel(t)
  for (const raw of [disabled, undefined, { mode: 'future' }]) {
    await vm.editChannel(fullChannel(raw))
    if (raw?.mode === 'future') assert.equal(vm.octoTeamDraft, null)
    vm.formData.name = 'Renamed'
    await vm.handleDrawerConfirm()
    assert.equal('collaboration' in writes.at(-1)!.credentials, false)
  }
  assert.equal(writes.length, 3)
})

test('an invalid limit or failed save keeps the draft and the previous policy intact', async t => {
  let attempts = 0
  const { vm, notices } = panel(t, { updateIMChannel: async () => {
    if (++attempts === 1) throw new Error('fixture failure')
  } })
  await vm.editChannel(fullChannel(defaults))
  vm.octoTeamDraft.timeout_seconds = 9
  await vm.handleDrawerConfirm()
  assert.equal(attempts, 0)
  assert.equal(vm.wizardStep, 4)
  assert.equal(notices.at(-1), 'channelTeam.invalidLimits')
  vm.octoTeamDraft.timeout_seconds = 10
  await vm.handleDrawerConfirm()
  assert.equal(notices.at(-1), 'fixture failure')
  assert.equal(vm.showCreateDialog, true)
  assert.equal(vm.saving, false)
  assert.equal(vm.octoTeamDraft.timeout_seconds, 10)
  assert.equal(vm.editingChannel.public_config.collaboration.timeout_seconds, 600)
  await vm.handleDrawerConfirm()
  assert.equal(attempts, 2)
  assert.equal(vm.showCreateDialog, false)
})

test('out-of-order channel reads cannot apply a previous bot policy or redirect a save', async t => {
  let finish!: (response: unknown) => void
  const { vm, writes } = panel(t, { listIMChannels: () => new Promise(resolve => { finish = resolve }) })
  const late = vm.editChannel({ id: 'channel', agent_id: 'agent', platform: 'octo' })
  await vm.editChannel({ ...fullChannel(disabled), id: 'second' })
  finish({ data: [fullChannel(defaults)] })
  await late
  assert.equal(vm.editingChannel.id, 'second')
  assert.deepEqual({ ...vm.octoTeamDraft }, disabled)
  vm.octoTeamDraft.mode = 'auto'
  await vm.handleDrawerConfirm()
  assert.deepEqual(writes, [{ id: 'second', credentials: { collaboration: { mode: 'auto' } } }])
})

test('dropping the admin role closes the editor and prevents writes even if confirm is called manually', async t => {
  const { vm, auth, writes, previews } = panel(t)
  await vm.editChannel(fullChannel(defaults))
  vm.octoTeamDraft.mode = 'off'
  auth.admin = false
  assert.equal(vm.showCreateDialog, false)
  assert.equal(vm.octoTeamDraft, null)
  await vm.editChannel(fullChannel(defaults))
  assert.equal(vm.stepTitles.length, 4)
  assert.equal(vm.octoTeamDraft, null)
  assert.equal(vm.formData.credentials.collaboration, undefined)
  assert.equal(vm.editingChannel.public_config, undefined)
  await vm.handleDrawerConfirm()
  await vm.handleSave()
  assert.equal(writes.length, 0)
  assert.equal(previews.length, 0)
})

test('changing channel language preserves draft policy, preview and separate runtime status', async t => {
  const messages = Object.fromEntries(Object.entries(channelLabels).map(([language, channels]) => [
    language, { octoWorkspace: { channels }, agentEditor: { im: { stepBasic: '1', stepConnection: '2' } }, channelTeam: { tab: '5' } },
  ]))
  const { global } = createI18n({ legacy: false, locale: 'zh-CN', fallbackLocale: false, messages })
  const { vm, writes, previews } = panel(t, {}, { useI18n: () => global })
  await vm.editChannel(fullChannel(defaults))
  vm.octoPrivateDraft.mode = 'creator_only'
  await vm.reviewOctoPrivate()
  const draft = JSON.stringify(vm.octoPrivateDraft)
  assert.equal(vm.stepTitles[2], '私聊权限')
  for (const language of Object.keys(channelLabels) as Array<keyof typeof channelLabels>) {
    global.locale.value = language
    const labels = channelLabels[language]
    assert.equal(vm.stepTitles[2], labels.privateAccess)
    assert.equal(vm.runtimeDisplay({ enabled: true }).label, labels.enabled)
    assert.equal(vm.runtimeDisplay({ enabled: true, runtime_status: { state: 'reconnecting' } }).label, labels.reconnecting)
    assert.equal(vm.currentOctoPreview.token, 'fixture-preview')
    assert.equal(JSON.stringify(vm.octoPrivateDraft), draft)
  }
  assert.equal(previews.length, 1)
  assert.equal(writes.length, 0)
})
