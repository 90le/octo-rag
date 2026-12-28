import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { runInNewContext } from 'node:vm'
import { effectScope, nextTick, ref, watch } from 'vue'
import { agentRequiresRerankModel } from '../../utils/agent-readiness.ts'

const source = readFileSync(new URL('./AgentEditorModal.vue', import.meta.url), 'utf8')
const defaultsSource = readFileSync(new URL('./editor/agentEditorDefaults.ts', import.meta.url), 'utf8')
const promptsComposableSource = readFileSync(new URL('./editor/useAgentPrompts.ts', import.meta.url), 'utf8')
const skillsComposableSource = readFileSync(new URL('./editor/useAgentSkillBindings.ts', import.meta.url), 'utf8')
const promptsSource = readFileSync(new URL('./editor/sections/PromptsSection.vue', import.meta.url), 'utf8')
const conversationSource = readFileSync(new URL('./editor/sections/ConversationSection.vue', import.meta.url), 'utf8')
const skillsSource = readFileSync(new URL('./editor/sections/SkillsSandboxSection.vue', import.meta.url), 'utf8')
const retrievalSource = readFileSync(new URL('./editor/sections/RetrievalSection.vue', import.meta.url), 'utf8')
const sharedStyles = readFileSync(new URL('./editor/agent-editor-shared.less', import.meta.url), 'utf8')
const fullEditorSource = [source, defaultsSource, promptsComposableSource, skillsComposableSource, promptsSource, conversationSource, skillsSource, retrievalSource, sharedStyles].join('\n')

test('prompt actions are inline outside the editor text', () => {
  const selectors = promptsSource.match(/<PromptTemplateSelector\b[^>]*>/g)
  assert.ok(selectors?.length)
  for (const selector of selectors) assert.match(selector, /position="inline"/)
})

test('the agent editor marks rerank required only for the built-in knowledge search', () => {
  const declaration = source.match(/^const needsRerankModel = computed\(\(\) => \{[\s\S]*?^\}\);/m)?.[0]
  assert.ok(declaration)

  const required = ({ allowedTools, ragEnabled, isAgent = true }) => runInNewContext(
    `${declaration}\nneedsRerankModel`,
    {
      computed: evaluate => evaluate(),
      isAgentMode: { value: isAgent },
      kbSelectionMode: { value: 'all' },
      hasKnowledgeBase: { value: true },
      kbOptions: { value: [{ ragEnabled }] },
      allowedToolsToSave: () => allowedTools,
      agentRequiresRerankModel,
    },
  )

  assert.equal(required({ allowedTools: [], ragEnabled: true }), false)
  assert.equal(required({ allowedTools: ['wiki_search'], ragEnabled: true }), false)
  assert.equal(required({ allowedTools: null, ragEnabled: false }), true)
  assert.equal(required({ allowedTools: [], ragEnabled: true, isAgent: false }), true)
})

test('editing an agent closes the editor after a successful save', () => {
  assert.match(
    source,
    /const updated: any = await updateAgent\(formData\.value\.id, payload\);\s*if \(generation !== editorInitializationGeneration \|\| !props\.visible\) return;\s*const verified = await verifyRoleChanges\(formData\.value\.id, payload\.config, policyPreview\);[\s\S]*?if \(!verified\) \{[^}]*return;\s*\}\s*MessagePlugin\.success\(t\('agent\.messages\.updated'\)\);\s*emit\('success'\);\s*handleClose\(\);/
  )
})

test('the first successful create stays open for integration setup', () => {
  const createBranch = source.match(
    /if \(editorMode\.value === 'create'\) \{([\s\S]*?)^\s{4}\} else \{/m
  )?.[1]

  assert.ok(createBranch, 'expected to find the create branch')
  assert.doesNotMatch(createBranch, /handleClose\(\)/)
  assert.match(createBranch, /savedAgent\.value = created;[\s\S]*await verifyRoleChanges\(created\.id, payload\.config\)/)
  assert.equal(createBranch.match(/await createAgent\(/g)?.length, 1)
})

test('save button labels distinguish create from save-and-close', () => {
  assert.match(
    source,
    /const saveButtonLabel = computed\(\(\) =>\s*editorMode\.value === 'create'\s*\? t\('agent\.editor\.buttons\.create'\)\s*: t\('agent\.editor\.buttons\.saveAndClose'\)\s*\)/
  )
  assert.match(source, /saveButtonLabel/)
})

test('shows a post-create hint after the first successful save', () => {
  assert.match(source, /const isPostCreateSession = computed\(\(\) => !!savedAgent\.value\)/)
  assert.match(source, /settings-footer-note/)
  assert.match(source, /agent\.editor\.postCreateHint\.title/)
})

// Locate a settings row by the i18n key of its label and return the attributes
// that sit before class="setting-row" — i.e. whatever v-if guards that row.
// Anchoring on the label keeps these assertions stable across reformatting.
function settingRowGuard(labelKey) {
  const key = labelKey.replace(/\./g, '\\.')
  const row = fullEditorSource.match(
    new RegExp(
      `<div([^>]*)class="setting-row">\\s*<div class="setting-info">\\s*<label>\\{\\{ \\$t\\('${key}'\\) \\}\\}`
    )
  )
  assert.ok(row, `expected to find the ${labelKey} row`)
  return row[1]
}

test('conversation settings stay reachable in smart-reasoning mode', () => {
  // Agent mode keeps the section: it explains that history follows the context
  // window and hosts retain_retrieval_history, so it must not be gated on mode.
  assert.match(conversationSource, /v-show="currentSection === 'conversation'"/)
  assert.doesNotMatch(conversationSource, /currentSection === 'conversation' && !isAgentMode/)

  // The nav entry is pushed unconditionally; a re-introduced guard would indent it.
  const navItems = source.match(/const navItems = computed\(\(\) => \{([\s\S]*?)^\}\);/m)?.[1]
  assert.ok(navItems, 'expected to find the nav items computed')
  assert.match(navItems, /^  items\.push\(\{ key: 'conversation'/m)

  // Switching to agent mode must not evict the user from the section.
  // Tolerates the watch being dropped entirely by a later cleanup.
  const modeWatch = source.match(/watch\(isAgentMode, \(isAgent\) => \{([\s\S]*?)^\}\);/m)?.[1] ?? ''
  assert.doesNotMatch(modeWatch, /conversation/)
})

test('history turns stays hidden in smart-reasoning mode', () => {
  // The agent path sizes history by the context window and never reads
  // history_turns (session_agent_qa.go -> LoadAgentHistory), so an input there
  // would change nothing. KnowledgeQA still caps its history by it.
  const guard = settingRowGuard('agent.editor.historyTurns')
  assert.match(guard, /v-if="!isAgentMode && formData\.config\.multi_turn_enabled"/)
})

test('multi-turn switch stays hidden in smart-reasoning mode', () => {
  // CustomAgent.EnsureDefaults pins MultiTurnEnabled to true for smart-reasoning,
  // so an editable switch would silently revert after save.
  const guard = settingRowGuard('agent.editor.multiTurn')
  assert.match(guard, /v-if="!isAgentMode"/)
})

test('query rewrite stays hidden in smart-reasoning mode', () => {
  // enable_rewrite is consumed by the KnowledgeQA pipeline only.
  const guard = settingRowGuard('agent.editor.enableRewrite')
  assert.match(guard, /!isAgentMode/)
})

test('the section description matches what the mode actually shows', () => {
  // The default copy mentions query rewriting, which agent mode does not show.
  assert.match(promptsComposableSource, /isAgentMode\.value\s*\?\s*t\('agentEditor\.desc\.conversationSectionAgent'\)/)
  assert.match(conversationSource, /<p class="section-description">\{\{ conversationSectionDesc \}\}<\/p>/)
})

test('history turns can be raised beyond the old 20 cap', () => {
  // KnowledgeQA history is capped by turns alone; 20 was too tight for the
  // windows current models have.
  const input = conversationSource.match(/<t-input-number v-model="formData\.config\.history_turns"[^>]*>/)
  assert.ok(input, 'expected to find the history turns input')
  assert.match(input[0], /:max="100"/)
})

test('retrieval retention is offered to agents that actually have a knowledge base', () => {
  // retain_retrieval_history is read only by the agent path
  // (internal/agent/observe.go) and only rewrites KB/Wiki tool results, so it
  // is meaningless without a knowledge base.
  const guard = settingRowGuard('agent.editor.retainRetrievalHistory')
  assert.match(guard, /isAgentMode && hasKnowledgeBase/)
})

test('skills and sandbox share one editor section', () => {
  const navItems = source.match(/const navItems = computed\(\(\) => \{([\s\S]*?)^\}\);/m)?.[1]
  assert.ok(navItems, 'expected to find the nav items computed')
  assert.match(navItems, /key: 'skills'/)
  assert.match(navItems, /icon: SKILL_ICON/)
  assert.doesNotMatch(navItems, /key: 'sandbox'/)

  const capabilityGroup = source.match(/pickItems\(\['multimodal', 'tools', 'mcp', 'skills'\]\)/)
  assert.ok(capabilityGroup, 'expected the capability group to list skills without a separate sandbox tab')

  assert.match(skillsSource, /v-show="currentSection === 'skills' && isAgentMode"/)
  assert.doesNotMatch(fullEditorSource, /currentSection === 'sandbox' && isAgentMode/)
  assert.match(defaultsSource, /sandbox: 'skills'/)
  assert.match(skillsSource, /formData\.config\.sandbox_config_id/)
  assert.match(skillsSource, /:disabled="!canEnableSkills"/)
  assert.match(skillsSource, /sandbox-option/)
  assert.doesNotMatch(fullEditorSource, /skill-info-box/)
  assert.match(source, /SkillGrantDialog/)
  assert.match(source, /SkillGrantCopyDialog/)
  assert.match(source, /SkillCollectionDialog/)
  assert.match(fullEditorSource, /hasPromptGrant/)
})

test('agent skill picker uses the catalog and only enables ready installs', () => {
  assert.match(skillsComposableSource, /function autoBindSoleSandbox\(/)
  assert.match(fullEditorSource, /canEnableSkills/)
  assert.match(fullEditorSource, /catalogSkillRows/)
  assert.match(fullEditorSource, /showCatalogSkillList/)
  assert.match(skillsComposableSource, /skillsSelectionMode\.value !== 'none'/)
  assert.match(skillsSource, /:disabled="readOnly \|\| !skill\.selectable"/)
  assert.match(fullEditorSource, /catalogSkillGroups/)
  assert.match(fullEditorSource, /installPartial/)
  assert.match(fullEditorSource, /installCatalogToCurrent/)
  assert.match(skillsSource, /agent\.editor\.installToThisSandbox/)
  assert.match(fullEditorSource, /skill-pick-list/)
  assert.match(fullEditorSource, /skill-pick-group/)
  assert.match(fullEditorSource, /skill-pick__badge/)
  assert.match(fullEditorSource, /skillStatusIcon/)
  assert.match(fullEditorSource, /isSkillBusy/)
  assert.match(fullEditorSource, /viewInstallProgress/)
  assert.match(fullEditorSource, /openSkillInstallProgress/)
  assert.doesNotMatch(fullEditorSource, /await openSkillInstallProgress\(skill\)/)
  assert.match(source, /SandboxSkillsPanel/)
  assert.match(source, /focus-skill-id/)
  assert.match(fullEditorSource, /skillsGroupUnavailable/)
  assert.match(fullEditorSource, /selectedSandboxSummary/)
  assert.match(sharedStyles, /line-clamp: 2/)
  assert.doesNotMatch(fullEditorSource, /skillsSelectionMode === 'selected' && catalogSkillRows/)
  assert.doesNotMatch(fullEditorSource, /skill-list-summary/)
  assert.doesNotMatch(fullEditorSource, /skill-ready-stat/)
})

test('agent skill picker offers upgrades to admins only and keeps upgrading skills selected', () => {
  assert.match(skillsComposableSource, /skillUpgrade'/)
  assert.match(skillsComposableSource, /const upgradable = Boolean\(inst && installUpgradable\(item, inst\)\)/)
  assert.match(skillsComposableSource, /canInstallSkills\.value && hasSandboxSelected\.value && skill\.upgradable/)
  assert.match(skillsSource, /v-if="canUpgradeSkillRow\(skill\)"/)
  assert.match(skillsSource, /v-else-if="canUpgradeSkillRow\(skill\)"/)
  assert.match(skillsSource, /agent\.editor\.upgradeOnThisSandbox/)
  // The progress drawer reads admin-only endpoints, so it is not offered to others.
  assert.match(skillsSource, /v-else-if="canInstallSkills && isSkillBusy\(skill\)"/)
  assert.match(source, /skill\.selectable \|\| \(skill\.installed && isSkillBusy\(skill\)\)/)
})

test('a skill whose previous version still runs stays selectable during and after an upgrade', () => {
  assert.match(skillsComposableSource, /installEnabled && \(installStatus === 'ready' \|\| Boolean\(servedNote\)\)/)
  assert.match(skillsSource, /v-if="skill\.selectable && skill\.servedNote"/)
  // Installing the catalog version over a failed upgrade is the upgrade retried.
  assert.match(skillsComposableSource, /return skill\.upgradable \|\| Boolean\(skill\.servedNote\)/)
  assert.match(skillsSource, /installsAnUpgrade\(skill\) \? \$t\('settings\.skills\.upgrade'\) : \$t\('agent\.editor\.installShort'\)/)
})

test('retrieval strategy settings are hidden in agent mode, where search_knowledge ignores them', () => {
  // search_knowledge reads the global retrieval configuration; showing the
  // per-agent thresholds in agent mode let users tune values with no effect.
  assert.match(retrievalSource, /v-show="currentSection === 'retrieval' && hasKnowledgeBase && !isAgentMode"/)
  assert.match(source, /if \(hasKnowledgeBase\.value && !isAgentMode\.value\) \{\s*items\.push\(\{ key: 'retrieval'/)
  const modeWatch = source.match(/watch\(isAgentMode, \(isAgent\) => \{([\s\S]*?)^\}\);/m)?.[1] ?? ''
  assert.match(modeWatch, /isAgent && \([^)]*currentSection\.value === 'retrieval'/)
})

async function mcpFixture(t, config) {
  const init = source.match(/const initMcpSelectionMode = \(\) => \{[\s\S]*?^\};/m)?.[0]
  const start = source.indexOf('watch(mcpSelectionMode,')
  const end = source.indexOf('watch(() => formData.value.config.sandbox_config_id', start)
  assert.ok(init && start >= 0 && end > start, 'expected MCP initialization and watchers')
  const state = {
    watch,
    formData: ref({ config: { mcp_selection_mode: 'none', mcp_services: [] } }),
    loadedConfig: structuredClone(config),
    mcpSelectionMode: ref('none'),
    isInitializing: ref(true),
  }
  const scope = effectScope()
  t.after(() => scope.stop())
  // Run the component's actual initialization and watchers with Vue's scheduler.
  scope.run(() => runInNewContext(`${source.slice(start, end)}\n${init}\nformData.value = { config: loadedConfig };\ninitMcpSelectionMode();`, state))
  await nextTick(() => { state.isInitializing.value = false })
  return state
}

test('empty MCP config opens as none without rewriting persisted config', async t => {
  const config = { mcp_selection_mode: '', mcp_services: [] }
  const state = await mcpFixture(t, config)
  assert.equal(state.mcpSelectionMode.value, 'none')
  assert.deepEqual(state.formData.value.config, config)
})

test('MCP hydration preserves saved modes and legacy service lists', async t => {
  for (const mode of ['', 'none', 'selected', 'all']) {
    const config = { mcp_selection_mode: mode, mcp_services: ['service-a'] }
    const state = await mcpFixture(t, config)
    assert.equal(state.mcpSelectionMode.value, mode || 'selected')
    assert.deepEqual(state.formData.value.config, config)
  }
})

test('editing a legacy service list persists selected mode without toggling the radio', async t => {
  const state = await mcpFixture(t, { mcp_selection_mode: '', mcp_services: ['service-a'] })
  assert.equal(state.mcpSelectionMode.value, 'selected')
  // t-select replaces the v-model array while leaving the radio unchanged.
  state.formData.value.config.mcp_services = ['service-b']
  await nextTick()
  assert.deepEqual(state.formData.value.config, {
    mcp_selection_mode: 'selected', mcp_services: ['service-b'],
  })
})

test('clearing a legacy service list persists selected with no services', async t => {
  const state = await mcpFixture(t, { mcp_selection_mode: '', mcp_services: ['service-a'] })
  state.formData.value.config.mcp_services.splice(0)
  await nextTick()
  assert.equal(state.formData.value.config.mcp_selection_mode, 'selected')
  assert.deepEqual(state.formData.value.config.mcp_services, [])
})

test('switching MCP modes still clears lists only for all and none', async t => {
  const state = await mcpFixture(t, { mcp_selection_mode: '', mcp_services: ['service-a'] })
  for (const mode of ['all', 'selected', 'none']) {
    state.mcpSelectionMode.value = mode
    await nextTick()
    assert.equal(state.formData.value.config.mcp_selection_mode, mode)
    assert.equal(state.formData.value.config.mcp_services.length, 0)
    if (mode === 'selected') {
      state.formData.value.config.mcp_services = ['service-b']
      await nextTick()
      assert.deepEqual(state.formData.value.config.mcp_services, ['service-b'])
    }
  }
})

test('read-only agent prompts and memory cannot mutate settings or insert HTML', () => {
  const basic = readFileSync(new URL('./editor/sections/BasicSection.vue', import.meta.url), 'utf8')
  assert.match(basic, /v-model="formData.config.memory_enabled" :disabled="readOnly"/)
  assert.match(source, /<AgentShareSettings [^>]*:read-only="props.readOnly"/)
  assert.doesNotMatch(promptsSource, /v-html=/)
  const controls = promptsSource.match(/<t-textarea\b[^>]*>/g)
  assert.equal(controls.length, 8)
  for (const tag of controls) assert.match(tag, /:disabled="readOnly/)
  assert.match(source, /@keydown.capture="onPromptKeydown"/)
  assert.doesNotMatch(source, /textarea\.addEventListener/)
})

test('skill progress mounts its management panel only in a visible authorized editor', () => {
  assert.match(source, /<SettingDrawer\s+v-if="visible && canInstallSkills"/)
  assert.match(source, /<SandboxSkillsPanel\s+v-if="visible && canInstallSkills && showSkillProgress && skillProgressRecord && skillProgressId"/)
})

test('image storage lists only supported and allowed backends and disables unavailable ones', () => {
  const capabilities = readFileSync(new URL('./editor/useAgentCapabilitiesAndIntegrations.ts', import.meta.url), 'utf8')
  const declaration = capabilities.match(/const imageStorageOptions = computed\([\s\S]*?^  \);/m)?.[0]
  assert.ok(declaration)
  const options = (engines) => Array.from(runInNewContext(
    `${declaration}\nimageStorageOptions`,
    { computed: evaluate => evaluate(), storageEngineStatus: { value: engines }, t: key => key },
  ), option => [option.value, option.disabled])

  assert.deepEqual(options([]), [])
  assert.deepEqual(options([
    ...['minio', 'cos', 'tos', 'oss', 'obs', 'ks3', 'unknown'].map(name => ({ name, allowed: true, available: true })),
    { name: 'local', allowed: true, available: true },
    { name: 's3', allowed: true, available: false },
  ]), [['local', false], ['s3', true]])
  assert.deepEqual(options([
    { name: 'local', allowed: false, available: true },
    { name: 's3', allowed: true, available: true },
  ]), [['s3', false]])
  assert.deepEqual(options([{ name: 's3', available: true }]), [])
})
