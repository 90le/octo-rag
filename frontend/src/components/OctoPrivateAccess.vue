<template>
  <section class="private-access">
    <div>
      <h4>{{ tr('dmWho') }}</h4>
      <p>{{ tr('dmHint') }}</p>
    </div>
    <div class="private-modes" role="radiogroup" :aria-label="tr('dmMode')">
      <label v-for="mode in modes" :key="mode.value" :class="{ selected: model.mode === mode.value }">
        <input v-model="model.mode" type="radio" name="octo-private-mode" :value="mode.value" />
        <span><strong>{{ mode.label }}</strong><small>{{ mode.hint }}</small></span>
      </label>
    </div>

    <div class="private-list" v-if="model.mode === 'allowlist'">
      <label>{{ tr('dmAllow') }} <small>{{ tr('dmCount', { count: model.allowed_uids.length }) }}</small></label>
      <t-tag-input v-model="model.allowed_uids" :max="100" :input-props="{ 'aria-label': tr('dmAllow') }"
        :placeholder="tr('dmPaste')" @paste="pasteUIDs($event.e, 'allowed_uids')" />
    </div>
    <p v-else-if="model.allowed_uids.length" class="subtle">{{ tr('dmSaved', { count: model.allowed_uids.length }) }}</p>
    <div class="private-list">
      <label>{{ tr('dmBlock') }} <small>{{ tr('dmCount', { count: model.blocked_uids.length }) }}</small></label>
      <t-tag-input v-model="model.blocked_uids" :max="100" :input-props="{ 'aria-label': tr('dmBlock') }"
        :placeholder="tr('dmPaste')" @paste="pasteUIDs($event.e, 'blocked_uids')" />
      <p>{{ tr('dmBlockHint') }}</p>
      <t-alert v-if="overlap" theme="warning">{{ tr('dmOverlap', { count: overlap }) }}</t-alert>
    </div>

    <div class="private-list private-divider">
      <h4>{{ tr('dmKnowledge') }}</h4>
      <label>{{ tr('dmReadable') }}</label>
      <t-select v-model="model.knowledge_base_ids" :aria-label="tr('dmBases')" :placeholder="tr('dmSelect')" multiple clearable filterable
        :options="knowledgeOptions" />
      <p v-if="!effectiveKnowledgeCount">{{ t('octoWorkspace.openKnowledge.dmHint') }}</p>
      <t-alert v-if="unavailableKnowledge.length" theme="warning">
        {{ tr('dmUnavailable', { count: unavailableKnowledge.length }) }}
        <t-button variant="text" theme="primary" size="small" @click="removeUnavailableKnowledge">{{ tr('dmRemove') }}</t-button>
      </t-alert>
    </div>

    <div class="private-list private-divider">
      <h4>{{ tr('dmPreview') }}</h4>
      <div class="preview-action">
        <t-input v-model="uid" :aria-label="tr('dmTest')" :placeholder="tr('dmTestHint')" :maxlength="128"
          @enter="requestPreview" />
        <t-button variant="outline" theme="primary" :loading="busy" @click="requestPreview">{{ tr('dmCheck') }}</t-button>
      </div>
      <p>{{ tr('dmCheckHint') }}</p>
      <div v-if="preview" class="preview-result" aria-live="polite">
        <t-tag :theme="preview.problem ? 'warning' : 'success'" variant="light">
          {{ preview.problem ? tr('dmInvalid') : tr('dmChecked') }}
        </t-tag>
        <span>{{ tr('dmProposed', { summary: summary(preview.policy) }) }}</span>
        <p>{{ t('octoWorkspace.openKnowledge.original') }} · {{ baseNames(preview.policy.knowledge_base_ids) }}</p>
        <p v-if="preview.effective_open_knowledge_ids?.length">
          {{ t('octoWorkspace.openKnowledge.effective') }} · {{ baseNames(preview.effective_open_knowledge_ids) }}
        </p>
        <p v-if="preview.effective_public_knowledge_ids?.length">
          {{ t('octoWorkspace.openKnowledge.tenantPublic') }} · {{ baseNames(preview.effective_public_knowledge_ids) }}
        </p>
        <p v-if="preview.previous">{{ tr('dmCurrent', { summary: displaySummary(preview.previous) }) }}</p>
        <p v-if="preview.problem" role="alert">{{ reasons[preview.problem] || tr('dmReview') }}</p>
        <p v-else-if="preview.decision && lastTestUID === uid.trim()">
          <strong>{{ preview.decision === 'allowed' ? tr('dmYes') : tr('dmNo') }}</strong> · {{ reasons[preview.decision] || tr('dmReview') }}
        </p>
        <p v-if="preview.creator_uid && ['creator_only', 'creator_and_friends'].includes(preview.policy.mode)">
          {{ tr('dmCreatorId') }} · <code>{{ preview.creator_uid }}</code>
        </p>
        <p v-if="!preview.problem && preview.policy.mode !== 'disabled' && shownTools.length">
          {{ tr('dmToolsHint', { tools: shownTools.join(['zh-CN', 'zh-TW'].includes(locale) ? '、' : ', ') }) }}
        </p>
      </div>
    </div>

    <details class="private-divider private-tools">
      <summary>
        <strong>{{ tr('dmTools') }}</strong><small>{{ tr('dmGranted', { count: enabledTools }) }}</small>
      </summary>
      <label v-for="tool in tools" :key="tool.key" class="private-tool">
        <span><strong>{{ tool.label }}</strong><small>{{ tool.hint }}</small></span>
        <input v-model="model.tools[tool.key]" type="checkbox" role="switch" :aria-label="tool.label" />
      </label>
      <div v-if="model.tools.allow_generated_files" class="private-tool">
        <span><strong>{{ tr('dmLegacy') }}</strong><small>{{ tr('dmLegacyHint') }}</small></span>
        <t-button size="small" variant="outline" @click="model.tools.allow_generated_files = false">{{ t('common.off') }}</t-button>
      </div>
    </details>
  </section>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue';
import { useI18n } from 'vue-i18n';
import type { channelLabels } from '../i18n/locales/channelLabels';
import type { OctoPrivatePolicy, OctoPrivatePreview, OctoPrivateSummary, OctoPrivateTools } from '@/api/agent';

const { t, locale } = useI18n();
const tr = (key: keyof typeof channelLabels['zh-CN'], params: Record<string, string | number> = {}) =>
  t('octoWorkspace.channels.' + key, params);

const model = defineModel<OctoPrivatePolicy>({ required: true });
const props = defineProps<{
  knowledgeBases: { id: string; name: string }[];
  preview?: OctoPrivatePreview;
  busy: boolean;
}>();
const emit = defineEmits<{ preview: [uid: string] }>();
function baseNames(ids?: string[]) {
  return ids?.map(id => props.knowledgeBases.find(kb => kb.id === id)?.name || id).join(' · ') || '—';
}
const uid = ref('');
const lastTestUID = ref('');
function requestPreview() {
  lastTestUID.value = uid.value.trim();
  emit('preview', lastTestUID.value);
}

const modes = computed(() => [
  { value: 'disabled', label: tr('dmDisabled'), hint: tr('dmOffHint') },
  { value: 'creator_only', label: tr('dmCreator'), hint: tr('dmCreatorHint') },
  { value: 'creator_and_friends', label: tr('dmFriends'), hint: tr('dmFriendsHint') },
  { value: 'allowlist', label: tr('dmOnlyList'), hint: tr('dmOnlyListHint') },
] as const);
const tools = computed<{ key: keyof OctoPrivateTools; label: string; hint: string }[]>(() => [
  { key: 'allow_file_delivery', label: tr('sendFiles'), hint: tr('dmSendHint') },
  { key: 'allow_sandbox_shell', label: tr('shell'), hint: tr('dmShellHint') },
  { key: 'allow_sandbox_skills', label: tr('skills'), hint: tr('dmSkillsHint') },
]);
const overlap = computed(() => model.value.allowed_uids.filter(uid => model.value.blocked_uids.includes(uid)).length);
const enabledTools = computed(() => Object.values(model.value.tools).filter(Boolean).length);
const knownKnowledge = computed(() => new Set(props.knowledgeBases.map(kb => kb.id)));
const unavailableKnowledge = computed(() => model.value.knowledge_base_ids.filter(id => !knownKnowledge.value.has(id)));
const knowledgeOptions = computed(() => [
  ...props.knowledgeBases.map(kb => ({ label: kb.name, value: kb.id })),
  ...unavailableKnowledge.value.map(id => ({ label: tr('dmMissing', { id }), value: id })),
]);
function removeUnavailableKnowledge() {
  model.value.knowledge_base_ids = model.value.knowledge_base_ids.filter(id => knownKnowledge.value.has(id));
}
const shownTools = computed(() => [
  ...tools.value.filter(tool => props.preview?.policy.tools[tool.key]).map(tool => tool.label),
  ...(props.preview?.policy.tools.allow_generated_files ? [tr('dmMarkdown')] : []),
]);
const reasons = computed<Record<string, string>>(() => ({
  allowed: tr('dmAllowed'),
  blocked: tr('dmBlocked'),
  disabled: tr('dmClosed'),
  creator_unverified: tr('dmUnverified'),
  not_creator: tr('dmNotCreator'),
  not_friend: tr('dmNotFriend'),
  friend_unavailable: tr('dmFriendFailed'),
  not_listed: tr('dmNotListed'),
  invalid_uid: tr('dmInvalidUid'),
  no_knowledge: tr('dmNoKnowledge'),
  invalid_knowledge: tr('dmInvalidKnowledge'),
}));
// Open policy replaces the direct selection. Public libraries add read access
// without becoming editable bindings or being sent back on save.
const effectiveKnowledgeCount = computed(() => {
  const preview = props.preview;
  const selected = preview?.effective_open_knowledge_ids ?? preview?.policy.knowledge_base_ids ?? model.value.knowledge_base_ids;
  return new Set([...selected, ...(preview?.effective_public_knowledge_ids ?? [])]).size;
});
function summary(policy: OctoPrivatePolicy) {
  return displaySummary({
    mode: policy.mode, allowed: policy.allowed_uids.filter(id => !policy.blocked_uids.includes(id)).length,
    blocked: policy.blocked_uids.length, knowledge: effectiveKnowledgeCount.value,
  });
}
function displaySummary(state: OctoPrivateSummary) {
  const audience = state.mode === 'allowlist'
    ? tr('dmAvailable', { count: state.allowed }) : modes.value.find(mode => mode.value === state.mode)?.label ?? tr('dmReview');
  return tr('dmSummary', { audience, blocked: state.blocked, knowledge: state.knowledge });
}
function pasteUIDs(event: ClipboardEvent, key: 'allowed_uids' | 'blocked_uids') {
  const values = event.clipboardData?.getData('text').trim().split(/[\s,，;；]+/).filter(Boolean) || [];
  if (values.length < 2 || values.some(value => value.length > 128)) return;
  const next = [...new Set([...model.value[key], ...values])];
  if (next.length > 100) return;
  event.preventDefault();
  model.value[key] = next;
}
</script>

<style scoped>
.private-access, .private-list { display: grid; gap: 10px; }
.private-access { gap: 18px; padding: 6px 2px 16px; }
h4, p { margin: 0; }
h4 { font-size: 15px; }
p, small { color: var(--td-text-color-secondary); font-size: 12px; line-height: 1.55; }
.private-modes { display: grid; gap: 8px; }
.private-modes label { display: flex; align-items: center; gap: 10px; padding: 9px 12px; border: 1px solid var(--td-component-stroke); border-radius: var(--td-radius-medium); cursor: pointer; }
.private-modes label.selected { border-color: var(--td-brand-color); background: var(--td-brand-color-light); }
.private-modes input { accent-color: var(--td-brand-color); }
.private-modes small, .private-tool small { display: block; }
.private-list > label { font-weight: 500; }
.private-list > label small { margin-left: 5px; }
.private-divider { border-top: 1px solid var(--td-component-stroke); padding-top: 14px; }
.private-tools summary { cursor: pointer; }
.private-tools summary small { margin-left: 8px; }
.private-tools[open] summary { margin-bottom: 6px; }
.private-tool { display: flex; align-items: center; justify-content: space-between; gap: 12px; padding: 6px 0; }
.private-tool strong { font-weight: 500; }
.private-tool input { appearance: none; flex: none; margin: 0; width: 30px; height: 17px;
  border: 1px solid var(--td-component-stroke); border-radius: 999px; background: var(--td-bg-color-secondarycontainer); cursor: pointer; }
.private-tool input::before { content: ''; display: block; margin: 2px; width: 11px; height: 11px;
  border-radius: 50%; background: var(--td-text-color-placeholder); }
.private-tool input:checked { background: var(--td-brand-color); border-color: var(--td-brand-color); }
.private-tool input:checked::before { transform: translateX(13px); background: var(--td-text-color-anti); }
.private-tool input:focus-visible { outline: 2px solid var(--td-brand-color); outline-offset: 2px; }
.preview-action { display: flex; flex-wrap: wrap; gap: 8px; }
.preview-action :deep(.t-input__wrap) { flex: 1 1 180px; min-width: 0; }
.private-list, .private-tool { min-width: 0; overflow-wrap: anywhere; }
.preview-result { padding: 10px 12px; border-radius: var(--td-radius-medium); background: var(--td-bg-color-container-hover); }
.preview-result > span + span { margin-left: 8px; }
.preview-result p { margin-top: 6px; overflow-wrap: anywhere; }
</style>
