<template>
  <div class="default-settings">
    <div class="section-header">
      <h2>{{ t('defaultSettings.title') }}</h2>
      <p class="section-description">{{ t('defaultSettings.description') }}</p>
    </div>

    <div class="intro">
      <t-icon name="info-circle" class="intro-icon" />
      <div>
        <p class="intro-title">{{ t('defaultSettings.introTitle') }}</p>
        <p class="intro-desc">{{ t('defaultSettings.introDescription') }}</p>
        <p v-if="!canEdit" class="intro-desc readonly">{{ t('defaultSettings.readOnly') }}</p>
      </div>
    </div>

    <h3 class="group-title">{{ t('defaultSettings.modelGroup') }}</h3>
    <t-alert v-if="settingsLoadFailed" theme="error" :message="t('defaultSettings.loadFailed')">
      <template #operation>
        <t-button variant="text" @click="loadSettings">{{ t('common.retry') }}</t-button>
      </template>
    </t-alert>
    <div class="settings-group">
      <div v-for="slot in modelSlots" :key="slot.field" class="setting-row">
        <div class="setting-info">
          <label>{{ t(`defaultSettings.slots.${slot.key}.label`) }}</label>
          <p class="desc">{{ t(`defaultSettings.slots.${slot.key}.description`) }}</p>
          <p v-if="settingsLoaded" class="desc hint" :class="{ warn: effective[slot.field].stale || effective[slot.field].source === 'none' }">
            {{ effectiveHint(slot, effective[slot.field]) }}
          </p>
        </div>
        <div class="setting-control model-control">
          <ModelSelector
            :model-type="slot.type"
            :selected-model-id="settings[slot.field]"
            :default-model-id="slot.field === 'utility_model_id' ? effective[slot.field].model?.id || '' : undefined"
            :disabled="!canEdit || saving || !settingsLoaded"
            :all-models="models"
            :clearable="true"
            :placeholder="slotPlaceholder(slot)"
            @update:selected-model-id="(id: string) => onModelChange(slot.field, id)"
            @add-model="openModels(slot.type)"
          />
        </div>
      </div>
    </div>

    <template v-if="webSearchSupported">
      <h3 class="group-title">{{ t('defaultSettings.webSearchGroup') }}</h3>
      <t-alert v-if="webSearchLoadFailed" theme="error" :message="t('defaultSettings.loadFailed')">
        <template #operation>
          <t-button variant="text" @click="loadWebSearchProviders">{{ t('common.retry') }}</t-button>
        </template>
      </t-alert>
      <div class="settings-group">
        <div class="setting-row">
          <div class="setting-info">
            <label>{{ t('defaultSettings.webSearch.label') }}</label>
            <p class="desc">{{ t('defaultSettings.webSearch.description') }}</p>
            <p v-if="webSearchLoaded && !webSearchDefaultId" class="desc hint warn">{{ t('defaultSettings.webSearch.unset') }}</p>
          </div>
          <div class="setting-control model-control">
            <t-select
              :value="webSearchDefaultId"
              :options="webSearchOptions"
              :disabled="!canEdit || saving || !webSearchLoaded"
              :loading="webSearchLoading"
              :placeholder="t('defaultSettings.webSearch.placeholder')"
              clearable
              style="width: 100%"
              @change="onWebSearchChange"
            />
          </div>
        </div>
      </div>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, reactive, ref, watch } from 'vue'
import { MessagePlugin } from 'tdesign-vue-next'
import { useI18n } from 'vue-i18n'
import ModelSelector from '@/components/ModelSelector.vue'
import type { ModelConfig } from '@/api/model'
import {
  getTenantDefaultSettings,
  updateTenantDefaultSettings,
  type DefaultSettings,
} from '@/api/default-settings'
import { patchWebSearchProvider } from '@/api/web-search-provider'
import { useAuthStore } from '@/stores/auth'
import { useUIStore } from '@/stores/ui'
import { useChatResourcesStore } from '@/stores/chatResources'
import { useDeploymentCapabilitiesStore } from '@/stores/deploymentCapabilities'
import {
  effectiveModelDefault,
  effectiveUtilityDefault,
  type DefaultModelType,
  type EffectiveDefault,
} from './defaultSettingsState'

type ModelField = keyof DefaultSettings

interface ModelSlot {
  field: ModelField
  key: string
  type: DefaultModelType
}

const modelSlots: ModelSlot[] = [
  { field: 'chat_model_id', key: 'chat', type: 'KnowledgeQA' },
  { field: 'utility_model_id', key: 'utility', type: 'KnowledgeQA' },
  { field: 'embedding_model_id', key: 'embedding', type: 'Embedding' },
  { field: 'rerank_model_id', key: 'rerank', type: 'Rerank' },
  { field: 'vlm_model_id', key: 'vlm', type: 'VLLM' },
  { field: 'asr_model_id', key: 'asr', type: 'ASR' },
]

const { t } = useI18n()
const authStore = useAuthStore()
const uiStore = useUIStore()
const chatResources = useChatResourcesStore()
const deploymentCapabilities = useDeploymentCapabilitiesStore()

const canEdit = computed(() => authStore.hasRole('admin'))
let workspaceRevision = 0
const saving = ref(false)
const settingsLoaded = ref(false)
const settingsLoadFailed = ref(false)

const settings = reactive<DefaultSettings>({
  chat_model_id: '',
  utility_model_id: '',
  embedding_model_id: '',
  rerank_model_id: '',
  vlm_model_id: '',
  asr_model_id: '',
})

const models = computed<ModelConfig[]>(() =>
  settingsLoaded.value ? chatResources.allModels.filter((m) => m.status === 'active') : [],
)

const effective = computed(() => {
  const out = {} as Record<ModelField, EffectiveDefault<ModelConfig>>
  for (const slot of modelSlots) {
    out[slot.field] = slot.field === 'utility_model_id'
      ? effectiveUtilityDefault(models.value, settings.utility_model_id, settings.chat_model_id)
      : effectiveModelDefault(models.value, slot.type, settings[slot.field])
  }
  return out
})

const modelName = (model: ModelConfig | null) => model?.display_name?.trim() || model?.name || ''

const effectiveHint = (slot: ModelSlot, state: EffectiveDefault<ModelConfig>) => {
  const name = modelName(state.model)
  if (state.stale) {
    return state.model
      ? t('defaultSettings.hints.staleFallback', { name })
      : t('defaultSettings.hints.staleNone')
  }
  switch (state.source) {
    case 'workspace':
      return t('defaultSettings.hints.workspace')
    case 'system':
      return t('defaultSettings.hints.system', { name })
    case 'auto':
      return t('defaultSettings.hints.auto', { name })
    case 'chat':
      return t('defaultSettings.hints.followChat', { name })
    default:
      return t(`defaultSettings.slots.${slot.key}.none`)
  }
}

const slotPlaceholder = (slot: ModelSlot) =>
  slot.field === 'utility_model_id'
    ? t('defaultSettings.followChatPlaceholder')
    : t('defaultSettings.unsetPlaceholder')

const loadSettings = async () => {
  const revision = workspaceRevision
  settingsLoaded.value = false
  settingsLoadFailed.value = false
  try {
    const [response] = await Promise.all([getTenantDefaultSettings(), chatResources.ensureModels(true)])
    if (revision !== workspaceRevision) return
    // The PUT replaces every slot. A partial or invalid response must never
    // become an editable snapshot that can clear the remaining choices.
    if (response.success === false || modelSlots.some(slot => typeof response.data?.[slot.field] !== 'string')) {
      throw new Error('Incomplete default settings response')
    }
    for (const slot of modelSlots) settings[slot.field] = response.data[slot.field]
    settingsLoaded.value = true
  } catch (error) {
    if (revision !== workspaceRevision) return
    settingsLoadFailed.value = true
    console.error('Failed to load default settings:', error)
  }
}

const onModelChange = async (field: ModelField, id: string) => {
  if (!canEdit.value || !settingsLoaded.value || saving.value || settings[field] === (id || '')) return
  const revision = workspaceRevision
  const previous = settings[field]
  settings[field] = id || ''
  saving.value = true
  try {
    const response = await updateTenantDefaultSettings({ ...settings })
    if (revision !== workspaceRevision) return
    if (response.success === false) throw new Error(t('common.operationFailed'))
    // A failed refresh must not undo an already saved choice. Disable edits
    // until the picker can show a current model list again.
    await chatResources.ensureModels(true).catch((error) => {
      if (revision !== workspaceRevision) return
      settingsLoaded.value = false
      settingsLoadFailed.value = true
      console.error('Failed to refresh models after saving defaults:', error)
    })
    if (revision === workspaceRevision) MessagePlugin.success(t('defaultSettings.toasts.saveSuccess'))
  } catch (error: any) {
    if (revision !== workspaceRevision) return
    settings[field] = previous
    MessagePlugin.error(t('defaultSettings.toasts.saveFailed', { message: error?.message || '' }))
  } finally {
    if (revision === workspaceRevision) saving.value = false
  }
}

const webSearchSupported = computed(() => deploymentCapabilities.isSupported('settings.websearch'))
const webSearchLoading = ref(false)
const webSearchLoaded = ref(false)
const webSearchLoadFailed = ref(false)
const webSearchProviders = computed(() => webSearchLoaded.value ? chatResources.webSearchProviders : [])
const webSearchDefaultId = computed(() => webSearchProviders.value.find((p) => p.is_default)?.id || '')
const webSearchOptions = computed(() =>
  webSearchProviders.value
    .filter((p) => p.id)
    .map((p) => ({ label: p.name, value: p.id as string })),
)

const loadWebSearchProviders = async () => {
  if (!webSearchSupported.value) return
  const revision = workspaceRevision
  webSearchLoading.value = true
  webSearchLoaded.value = false
  webSearchLoadFailed.value = false
  try {
    await chatResources.ensureWebSearchProviders(true)
    if (revision === workspaceRevision) webSearchLoaded.value = true
  } catch (error) {
    if (revision !== workspaceRevision) return
    webSearchLoadFailed.value = true
    console.error('Failed to load web search providers:', error)
  } finally {
    if (revision === workspaceRevision) webSearchLoading.value = false
  }
}

// Providers keep their own is_default flag; setting one clears the others
// on the server, so clearing is the only case that targets the old default.
const onWebSearchChange = async (value: unknown) => {
  if (!webSearchSupported.value || !canEdit.value || saving.value || !webSearchLoaded.value) return
  if (value != null && typeof value !== 'string') return
  const id = typeof value === 'string' ? value : ''
  const current = webSearchDefaultId.value
  if (id === current || (id && !webSearchProviders.value.some(p => p.id === id))) return

  const revision = workspaceRevision
  saving.value = true
  try {
    const response = await patchWebSearchProvider(id || current, { is_default: Boolean(id) })
    if (revision !== workspaceRevision) return
    if (response.success === false) throw new Error(t('common.operationFailed'))
    for (const provider of webSearchProviders.value) {
      provider.is_default = provider.id === id
    }
    await loadWebSearchProviders()
    if (revision === workspaceRevision) MessagePlugin.success(t('defaultSettings.toasts.saveSuccess'))
  } catch (error: any) {
    if (revision === workspaceRevision) {
      MessagePlugin.error(t('defaultSettings.toasts.saveFailed', { message: error?.message || '' }))
    }
  } finally {
    if (revision === workspaceRevision) saving.value = false
  }
}

const openModels = (type: DefaultModelType) => {
  const subsection = type === 'KnowledgeQA' ? 'chat' : type === 'VLLM' ? 'vllm' : type.toLowerCase()
  uiStore.openSettings('models', subsection)
  window.dispatchEvent(
    new CustomEvent('settings-nav', { detail: { section: 'models', subsection } }),
  )
}

// The settings outlet can survive a workspace switch. Invalidate synchronously
// so an earlier GET, rollback or provider PATCH cannot affect the new workspace.
watch(
  [() => authStore.effectiveTenantId, () => authStore.currentUserId, webSearchSupported],
  async ([tenant, user, supported], previous, onCleanup) => {
    const revision = ++workspaceRevision
    onCleanup(() => { workspaceRevision++ })
    saving.value = false
    settingsLoaded.value = settingsLoadFailed.value = false
    webSearchLoaded.value = webSearchLoading.value = webSearchLoadFailed.value = false
    for (const slot of modelSlots) settings[slot.field] = ''
    if (previous.length) {
      chatResources.invalidate('models', 'webSearchProviders')
      // setSelectedTenant writes the request header's storage key after the ref.
      await nextTick()
    }
    if (!tenant || !user || revision !== workspaceRevision) return
    void loadSettings()
    if (supported) void loadWebSearchProviders()
  },
  { immediate: true, flush: 'sync' },
)
</script>

<style lang="less" scoped>
@import (reference) '@/components/css/settings-section.less';

.default-settings {
  width: 100%;
  container-type: inline-size;
}

.section-header {
  .settings-section-header();
}

.intro {
  display: flex;
  align-items: flex-start;
  gap: 10px;
  padding: 14px 16px;
  margin-bottom: 8px;
  border-radius: var(--app-radius-md);
  background: var(--td-bg-color-secondarycontainer);
}

.intro-icon {
  color: var(--td-brand-color);
  margin-top: 2px;
  flex-shrink: 0;
}

.intro-title {
  margin: 0 0 4px 0;
  font-size: var(--app-text-base);
  font-weight: 500;
  color: var(--td-text-color-primary);
}

.intro-desc {
  margin: 0;
  font-size: var(--app-text-md);
  line-height: 1.6;
  color: var(--td-text-color-secondary);

  &.readonly {
    margin-top: 6px;
    color: var(--td-warning-color);
  }
}

.group-title {
  margin: 24px 0 0;
  font-size: var(--app-text-base);
  font-weight: 600;
  color: var(--td-text-color-primary);
}

.settings-group {
  display: flex;
  flex-direction: column;
}

.setting-row {
  .setting-row();
}

.setting-info {
  .setting-info();

  .hint {
    margin-top: 4px !important;
    color: var(--td-text-color-placeholder);

    &.warn {
      color: var(--td-warning-color);
    }
  }
}

.setting-control {
  .setting-control();
}

.model-control {
  width: 42%;
}

@container (max-width: 600px) {
  .setting-row {
    flex-direction: column;
    gap: 12px;
  }

  .setting-info {
    max-width: 100%;
  }

  .model-control {
    min-width: 0;
    width: 100%;
  }
}
</style>
