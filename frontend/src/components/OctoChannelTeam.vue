<template>
  <section class="channel-team" :aria-labelledby="heading">
    <div>
      <h4 :id="heading">{{ t('channelTeam.title') }}</h4>
      <p>{{ t('channelTeam.scope') }}</p>
    </div>
    <CollaborationLimits v-model:mode="model.mode" v-model:max-concurrency="model.max_concurrency"
      v-model:timeout-seconds="model.timeout_seconds" :disabled="disabled" />
    <p v-if="!limitsValid" class="team-error" role="alert">{{ t('channelTeam.invalidLimits') }}</p>
    <template v-if="model.mode !== 'off'">
      <div class="team-options">
        <div class="team-option">
          <span><strong>{{ t('channelTeam.progress') }}</strong><small>{{ t('channelTeam.cardHint') }}</small></span>
          <t-switch v-model="model.progress_card" :aria-label="t('channelTeam.progress')" :disabled="disabled" />
        </div>
        <div class="team-option">
          <span>{{ t('channelTeam.names') }}</span>
          <t-switch v-model="model.show_names" :aria-label="t('channelTeam.names')" :disabled="disabled" />
        </div>
        <div class="team-option">
          <span>{{ t('channelTeam.tools') }}</span>
          <t-switch v-model="model.show_tools" :aria-label="t('channelTeam.tools')" :disabled="disabled" />
        </div>
      </div>
      <div class="team-option">
        <span>
          <strong>{{ t('channelTeam.adminStop') }}</strong>
          <small>{{ model.allow_admin_stop ? t('channelTeam.stopBoth') : t('channelTeam.stopOwner') }}</small>
        </span>
        <t-switch v-model="model.allow_admin_stop" :aria-label="t('channelTeam.adminStop')" :disabled="disabled" />
      </div>
      <div class="team-option">
        <span>
          <strong>{{ t('channelTeam.dmExternalRelay') }}</strong>
          <small>{{ t('channelTeam.dmExternalRelayHint') }}</small>
        </span>
        <t-switch v-model="model.allow_dm_external_relay" :aria-label="t('channelTeam.dmExternalRelay')" :disabled="disabled" />
      </div>
    </template>
    <EffectivePolicySummary v-if="effectivePolicy || loading || error"
      :view="effectivePolicy" :loading="loading" :error="error" />
    <p class="team-boundary">{{ t('channelTeam.boundary') }}</p>
  </section>
</template>

<script setup lang="ts">
import { computed, useId } from 'vue'
import { useI18n } from 'vue-i18n'
import CollaborationLimits from './CollaborationLimits.vue'
import EffectivePolicySummary from './collaboration/EffectivePolicySummary.vue'
import { validCollaborationLimits } from './collaborationLimits'
import type { ChannelTeam } from './octoChannelTeam'
import type { CollaborationPolicyView } from '@/api/chat/collaboration'

withDefaults(defineProps<{
  disabled: boolean
  effectivePolicy?: CollaborationPolicyView | null
  loading?: boolean
  error?: string
}>(), {
  effectivePolicy: null,
  loading: false,
  error: '',
})
const model = defineModel<ChannelTeam>({ required: true })
const { t } = useI18n()
const heading = useId()
const limitsValid = computed(() => validCollaborationLimits(model.value.max_concurrency, model.value.timeout_seconds))
</script>

<style scoped>
.channel-team, .team-options {
  display: grid;
  gap: 10px;
  min-width: 0;
}
.channel-team { gap: 18px; padding: 6px 2px 16px; }
h4, p { margin: 0; }
h4 { font-size: 15px; }
strong { font-weight: 500; }
p, small { display: block; font-size: 12px; line-height: 1.55; color: var(--td-text-color-secondary); }
.team-error { margin-top: 6px; color: var(--td-error-color); }
.team-options { border-block: 1px solid var(--td-component-stroke); padding-block: 14px; }
.team-option { display: flex; justify-content: space-between; align-items: center; gap: 14px; }
.team-option :deep(.t-switch) { flex: none; }
.team-boundary { padding: 10px 12px; border-radius: var(--td-radius-medium); background: var(--td-bg-color-container-hover); }
</style>
