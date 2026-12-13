<template>
  <button ref="trigger" class="team-trigger" type="button" aria-haspopup="dialog"
    :class="{ compact: composer, active: composer && modelValue }" :aria-expanded="visible"
    :disabled="disabled" :aria-disabled="!!(disabled || locked)" :aria-label="label" :title="label" @click.stop="open">
    <t-icon name="usergroup" size="16px" aria-hidden="true" />
    <span>{{ modeLabel }}</span>
    <t-icon v-if="!composer" name="chevron-right" size="14px" aria-hidden="true" />
  </button>
  <t-dialog v-if="visible" v-model:visible="visible" :header="t('agentTeam.title')"
    placement="center" width="min(680px, calc(100vw - 24px))" :close-on-overlay-click="false" @opened="focusMode">
    <div ref="panel" class="team-content" data-assistant-redact>
      <p>{{ t(composer ? 'agentTeam.thisTurn' : 'agentTeam.defaults') }}</p>
      <CollaborationLimits v-model:mode="draft.mode" v-model:max-concurrency="draft.max_concurrency"
        v-model:timeout-seconds="draft.timeout_seconds" :max-concurrency-limit="limits.maxConcurrency"
        :max-seconds-limit="limits.maxSeconds" />
      <template v-if="editMembers && (draft.mode !== 'off' || problem)">
        <div v-if="templates.length" class="row">
          <t-select v-model="selectedTemplate" filterable clearable :placeholder="t('agentTeam.templates')"
            :aria-label="t('agentTeam.templates')" class="grow">
            <t-option v-for="item in templates" :key="item.name" :value="item.name" :label="item.name" />
          </t-select>
          <t-button variant="outline" :disabled="!selectedTemplate" @click="reuse">{{ t('agentTeam.reuse') }}</t-button>
          <t-popconfirm :content="t('agentTeam.deleteTemplate')" @confirm="changeTemplate(false)">
            <t-button variant="text" theme="danger" :disabled="!selectedTemplate">{{ t('common.delete') }}</t-button>
          </t-popconfirm>
        </div>
        <div>
          <div class="row">
            <strong class="grow">{{ t('agentTeam.members', { count: draft.members.length }) }}</strong>
            <t-button variant="outline" theme="default" :disabled="draft.members.length >= MAX_TEAM_MEMBERS"
              @click="addMember">
              <template #icon><t-icon name="add" /></template>
              {{ t('agentTeam.addMember') }}
            </t-button>
          </div>
          <p>{{ t(draft.members.length ? 'agentTeam.memberScope' : 'agentTeam.autoTeam') }}</p>
        </div>
        <div v-if="draft.members.length" class="member-box">
          <div class="row members">
            <button v-for="(member, i) in draft.members" :key="i" type="button" :aria-pressed="selectedMember === i"
              :class="{ invalid: !!memberErrors[i] }" @click="selectedMember = i">
              {{ member.name || i + 1 }}
            </button>
          </div>
          <p v-if="loading" role="status">{{ t('agentTeam.loading') }}</p>
          <div v-else-if="loadFailed" class="row" role="alert">
            <p class="grow">{{ t('agentTeam.loadError') }}</p>
            <t-button variant="outline" @click="refresh">{{ t('common.retry') }}</t-button>
          </div>
          <TeamMemberFields v-else :key="selectionKey" v-model="draft.members[selectedMember]" :resources="resources" />
          <div class="row">
            <t-button theme="danger" variant="text" size="small" @click="removeMember">
              {{ t('agentTeam.removeMember') }}
            </t-button>
          </div>
        </div>
        <div>
          <div class="row">
            <t-input v-model="templateName" class="grow" :maxlength="60" :placeholder="t('agentTeam.templateName')"
              :aria-label="t('agentTeam.templateName')" clearable />
            <t-popconfirm v-if="existing" :content="t('agentTeam.replaceTemplate')" @confirm="changeTemplate(true)">
              <t-button variant="outline" :disabled="!!problem">{{ t('agentTeam.replace') }}</t-button>
            </t-popconfirm>
            <t-button v-else variant="outline" :disabled="!!problem || !templateName.trim()" @click="changeTemplate(true)">
              {{ t('agentTeam.saveTemplate') }}
            </t-button>
          </div>
          <p>{{ t('agentTeam.localOnly') }}</p>
        </div>
      </template>
    </div>
    <template #footer>
      <p v-if="problem" role="alert" class="error">{{ t(`agentTeam.${problem}`, limits) }}</p>
      <div class="row actions">
        <t-button v-if="composer && modelValue" variant="text" theme="default" @click="reset">
          {{ t('agentTeam.reset') }}
        </t-button>
        <t-button variant="outline" theme="default" @click="visible = false">{{ t('common.cancel') }}</t-button>
        <t-button :disabled="!!problem || disabled" @click="apply">{{ t('common.confirm') }}</t-button>
      </div>
    </template>
  </t-dialog>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { MessagePlugin } from 'tdesign-vue-next'
import type { CollaborationConfig } from '@/api/chat/collaboration'
import {
  MAX_TEAM_MEMBERS, nextMemberName, teamChange, teamDraft, teamError, teamLimits, type TeamResources,
} from '@/utils/agentTeam'
import { changeTeamTemplate, readTeamTemplates, type TeamTemplate } from '@/utils/teamTemplates'
import CollaborationLimits from '@/components/CollaborationLimits.vue'
import TeamMemberFields from './TeamMemberFields.vue'

const props = defineProps<{
  scope: string
  modelValue?: CollaborationConfig
  policy?: CollaborationConfig
  composer?: boolean
  disabled?: boolean
  editMembers: boolean
  resources: TeamResources
  loadResources: () => Promise<void>
}>()
const emit = defineEmits<{ 'update:modelValue': [config?: CollaborationConfig] }>()
const { t } = useI18n()
const visible = ref(false)
const trigger = ref<HTMLButtonElement>()
const panel = ref<HTMLElement>()
function focusMode() {
  panel.value?.querySelector<HTMLInputElement>('input[type="radio"]:checked')?.focus()
}
const locked = computed(() => props.composer && props.policy?.mode === 'off')
const limits = computed(() => teamLimits(props.policy))
const modeLabel = computed(() => {
  const mode = props.modelValue?.mode || props.policy?.mode || 'auto'
  return t(mode === 'auto' ? 'agentTeam.autoEntry' : `channelTeam.${mode}`)
})
const label = computed(() => [t('agentTeam.title'), modeLabel.value, locked.value ? t('agentTeam.disabled') : '']
  .filter(Boolean).join(' · '))

const draft = ref(teamDraft())
const selectedMember = ref(0)
const revision = ref(0)
const selectionKey = computed(() => `${revision.value}-${selectedMember.value}`)
const templates = ref<TeamTemplate[]>([])
const selectedTemplate = ref('')
const templateName = ref('')
const existing = computed(() => templates.value.some(item => item.name === templateName.value.trim()))
const loading = ref(false)
const loadFailed = ref(false)
let generation = 0

const memberErrors = computed(() => draft.value.members.map(member =>
  teamError({ mode: 'auto', members: [member] }, props.resources)
  || (draft.value.members.filter(other => other.name === member.name).length > 1 ? 'nameError' : undefined)))
const problem = computed(() => {
  if (props.composer && draft.value.mode === 'off') return
  if (draft.value.max_concurrency == null || draft.value.timeout_seconds == null) return 'limitsError'
  if (props.editMembers && draft.value.members.length && draft.value.mode !== 'off') {
    if (loading.value) return 'loading'
    if (loadFailed.value) return 'loadError'
  }
  return teamError(draft.value, draft.value.mode === 'off' ? undefined : props.resources, props.policy)
})

async function refresh() {
  const request = ++generation
  loading.value = true
  loadFailed.value = false
  try { await props.loadResources() }
  catch { if (request === generation) loadFailed.value = true }
  finally { if (request === generation) loading.value = false }
}

function open() {
  if (locked.value || props.disabled || !props.scope) return
  draft.value = teamDraft(props.modelValue, props.policy)
  if (!props.editMembers) draft.value.members = []
  selectedMember.value = 0
  selectedTemplate.value = ''
  templateName.value = ''
  visible.value = true
  if (!props.editMembers) return
  try { templates.value = readTeamTemplates(props.scope) }
  catch { MessagePlugin.warning(t('agentTeam.storageError')) }
  void refresh()
}

function reuse() {
  const template = templates.value.find(item => item.name === selectedTemplate.value)
  if (!template) return
  draft.value = teamDraft(template.config)
  selectedMember.value = 0
  revision.value++
  templateName.value = template.name
}

function changeTemplate(save: boolean) {
  const name = save ? templateName.value.trim() : selectedTemplate.value
  if (!visible.value || !props.editMembers || !name || (save && problem.value)) return
  try {
    templates.value = changeTeamTemplate(props.scope, name, save ? draft.value : undefined)
    selectedTemplate.value = save ? name : ''
    templateName.value = ''
    MessagePlugin.success(t(save ? 'agentTeam.saved' : 'agentTeam.deleted'))
  } catch { MessagePlugin.error(t('agentTeam.storageError')) }
}

function addMember() {
  const members = draft.value.members
  if (members.length >= MAX_TEAM_MEMBERS) return
  members.push({ name: nextMemberName(members) })
  selectedMember.value = members.length - 1
}

function removeMember() {
  draft.value.members.splice(selectedMember.value, 1)
  selectedMember.value = Math.max(0, selectedMember.value - 1)
  revision.value++
}

function apply() {
  if (!visible.value || problem.value || props.disabled || locked.value) return
  emit('update:modelValue', teamChange(draft.value, !!props.composer, props.editMembers, props.policy))
  visible.value = false
}

function reset() {
  emit('update:modelValue')
  visible.value = false
}

watch(() => [props.scope, props.editMembers, props.disabled, props.policy], () => {
  visible.value = false
}, { flush: 'sync' })
watch(visible, value => {
  if (value) return
  generation++
  draft.value = teamDraft()
  templates.value = []
  templateName.value = ''
  selectedTemplate.value = ''
  loading.value = false
  loadFailed.value = false
  void nextTick(() => trigger.value?.focus())
}, { flush: 'sync' })
onBeforeUnmount(() => { generation++ })
</script>

<style scoped lang="less">
.team-trigger {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
  height: 32px;
  padding: 0 10px;
  border-radius: var(--app-radius-md);
  border: 1px solid var(--td-component-border);
  background: transparent;
  color: var(--td-text-color-secondary);
  cursor: pointer;
  font: inherit;
  font-size: var(--app-text-sm);

  &.compact { height: 28px; border-color: transparent; padding: 0 6px; }
  &[aria-disabled="true"] { color: var(--td-text-color-disabled); cursor: default; }
  &[aria-disabled="false"]:hover { background: var(--td-bg-color-container-hover); }
  &.active { color: var(--td-brand-color); background: var(--td-brand-color-light); }
}
.team-content {
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  gap: 16px;
  max-height: min(65dvh, calc(100dvh - 190px));
  overflow-y: auto;
  overscroll-behavior: contain;
  padding: 1px 6px 6px 2px;
  color: var(--td-text-color-primary);

  p { margin: 4px 0 0; color: var(--td-text-color-secondary); font-size: var(--app-text-sm); }
}
.member-box {
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  gap: 14px;
  padding: 12px;
  border: 1px solid var(--td-component-border);
  border-radius: var(--app-radius-lg);
}
.row { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; }
.grow { flex: 1 1 140px; min-width: 0; }
.members button {
  max-width: 100%;
  overflow-wrap: anywhere;
  padding: 4px 8px;
  border: 1px solid transparent;
  border-radius: var(--app-radius-sm);
  background: var(--td-bg-color-secondarycontainer);
  color: var(--td-text-color-primary);
  cursor: pointer;
  &[aria-pressed="true"] { color: var(--td-brand-color); background: var(--td-brand-color-light); }
  &.invalid { border-color: var(--td-error-color); }
}
.error { color: var(--td-error-color); text-align: start; margin: 0 0 10px; }
.actions { justify-content: end; }
@media (max-width: 980px) {
  .team-trigger.compact span { display: none; }
}
</style>
