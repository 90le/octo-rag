<template>
  <t-dialog
    :visible="visible"
    :header="tr('batchTitle')"
    width="min(680px, 94vw)"
    :close-btn="!busy"
    :close-on-esc-keydown="!busy"
    attach="body" @opened="opened" @closed="closed"
    :close-on-overlay-click="false"
    :footer="false"
    @update:visible="onVisibleChange"
  >
    <div class="batch-dialog" tabindex="-1" ref="form">
      <t-alert v-if="error" theme="error" role="alert">{{ tr(error) }}</t-alert>

      <section class="batch-section">
        <div class="section-bar">
          <strong>1. {{ tr('targets') }} ({{ selectedIds.length }} / {{ scopes.length }})</strong>
          <div class="mini-actions">
            <t-button size="small" variant="text" :disabled="busy || !scopes.length" @click="selectAll">{{ t('common.selectAll') }}</t-button>
            <t-button size="small" variant="text" :disabled="busy || !selectedIds.length" @click="selectedIds = []">{{ t('common.clear') }}</t-button>
          </div>
        </div>
        <div class="scroll-box">
          <label v-for="scope in scopes" :key="scope.id" class="check-row">
            <input type="checkbox" :value="scope.id" v-model="selectedIds" :disabled="busy" />
            <span>{{ scope.label }}</span>
          </label>
          <p v-if="!scopes.length" class="muted">{{ tr('emptyTargets') }}</p>
        </div>
      </section>

      <section class="batch-section">
        <strong>2. {{ tr('operation') }}</strong>
        <div class="mode-row">
          <label><input type="radio" value="grant" v-model="mode" :disabled="busy" /> {{ tr('grant') }}</label>
          <label><input type="radio" value="revoke" v-model="mode" :disabled="busy" /> {{ tr('revoke') }}</label>
          <label v-if="!fixedKbId">
            <input type="radio" value="copy" v-model="mode" :disabled="busy || !scopes.length" /> {{ tr('copy') }}
          </label>
        </div>

        <div v-if="mode === 'copy' && !fixedKbId" class="copy-source">
          <label>
            <span>{{ tr('source') }}</span>
            <t-select v-model="copySourceId" :options="scopeOptions" filterable :disabled="busy" :placeholder="tr('sourceHint')" />
          </label>
          <p class="muted">{{ tr('copyHint') }}</p>
        </div>
        <div v-else class="grant-fields">
          <div v-if="!fixedKbId" class="kb-picker">
            <span>{{ tr('chooseKB', { count: chosenKbIds.length }) }}</span>
            <div class="scroll-box scroll-box--sm">
              <label v-for="kb in kbs" :key="kb.id" class="check-row">
                <input type="checkbox" :value="kb.id" v-model="chosenKbIds" :disabled="busy" />
                <span>{{ kb.name || kb.id }}</span>
              </label>
            </div>
          </div>
          <div class="perm-checks">
            <label><input type="checkbox" v-model="changeQuery" :disabled="busy" /> {{ tr('query') }}</label>
            <label><input type="checkbox" v-model="changeManage" :disabled="busy" /> {{ tr('manage') }}</label>
          </div>
        </div>
      </section>

      <div class="dialog-actions">
        <t-button variant="outline" :disabled="busy" @click="onVisibleChange(false)">{{ t('common.close') }}</t-button>
        <t-button :loading="busy && phase === 'preview'" :disabled="!canPreview || busy" @click="runPreview">{{ tr('preview') }}</t-button>
        <t-button theme="primary" :loading="busy && phase === 'save'" :disabled="!readyCount || busy || saveResults.length > 0" @click="runSave">
          {{ tr('confirm') }} ({{ readyCount }})
        </t-button>
      </div>

      <section v-if="previewItems.length" class="batch-section" :aria-label="tr('changes')">
        <strong>3. {{ tr('changes') }}</strong>
        <ul class="result-list">
          <li v-for="item in previewItems" :key="item.scopeId" class="result-item">
            <div class="result-head">
              <strong>{{ item.label }}</strong>
              <t-tag size="small" :theme="item.status === 'ready' ? 'primary' : item.status === 'skipped' ? 'default' : 'danger'" variant="light">
                {{ tr(item.status) }}
              </t-tag>
            </div>
            <p v-if="item.status === 'ready' && item.summary" class="diff-text">
              <span v-if="item.summary.added.length">{{ tr('added') }} · {{ kbNames(item.summary.added) }}</span>
              <span v-if="item.summary.revoked.length">{{ tr('revoked') }} · {{ kbNames(item.summary.revoked) }}</span>
              <span v-if="item.summary.inheritedFallback.length">{{ tr('retained') }} · {{ kbNames(item.summary.inheritedFallback) }}</span>
              <span v-if="item.summary.affectedChildren">{{ tr('affected') }} · {{ item.summary.affectedChildren }}</span>
              <span v-if="item.skippedKBs.length">{{ tr('excluded') }} · {{ kbNames(item.skippedKBs) }}</span>
            </p>
            <p v-else class="muted">{{ item.reason ? tr(item.reason) : '' }}</p>
          </li>
        </ul>
      </section>

      <section v-if="saveResults.length" class="batch-section" role="status" :aria-label="tr('results')">
        <strong>4. {{ tr('outcome', { saved: savedCount, skipped: skippedSaveCount, failed: failedCount }) }}</strong>
        <ul class="result-list">
          <li v-for="res in saveResults" :key="res.scopeId" class="result-item">
            <div class="result-head">
              <strong>{{ res.label }}</strong>
              <t-tag size="small" :theme="res.status === 'saved' ? 'success' : res.status === 'skipped' ? 'default' : 'danger'" variant="light">
                {{ res.status === 'failed' ? t('common.failed') : tr(res.status === 'saved' ? 'applied' : 'skipped') }}
              </t-tag>
            </div>
            <p v-if="res.reason" class="muted">{{ tr(res.reason) }}</p>
          </li>
        </ul>
      </section>
    </div>
  </t-dialog>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useScopeDialogFocus } from './octoScopeDialogFocus'
import { previewOctoConfiguration, readOctoConfiguration, saveOctoConfiguration } from '@/api/octo'
import {
  executeBatchPreview,
  executeBatchSave,
  type BatchGrantOperation,
  type BatchPreviewItem,
  type BatchSaveItemResult,
  type BatchScopeTarget,
} from './octoScopeBatch'
import { scopeDraft } from './octoScopeDraft'

const { t } = useI18n()
const tr = (key: string, values: Record<string, string | number> = {}) => t('channelTeam.directory.' + key, values)

const props = defineProps<{
  visible: boolean
  scopes: BatchScopeTarget[]
  kbs: Array<{ id: string; name: string }>
  fixedKbId?: string
  sourceScopeId?: string
}>()
const emit = defineEmits<{ 'update:visible': [boolean]; done: [] }>()
const { form, opened, closed } = useScopeDialogFocus(() => props.visible)

// Never continue a multi-request preview or save after this dialog loses its scope.
let generation = 0
onBeforeUnmount(() => { ++generation })
const selectedIds = ref<string[]>([])
const mode = ref<'grant' | 'revoke' | 'copy'>('grant')
const chosenKbIds = ref<string[]>([])
const copySourceId = ref('')
const changeQuery = ref(true)
const changeManage = ref(false)
const busy = ref(false)
const phase = ref<'preview' | 'save' | ''>('')
const error = ref('')
const previewItems = ref<BatchPreviewItem[]>([])
const saveResults = ref<BatchSaveItemResult[]>([])

const scopeMap = computed(() => new Map(props.scopes.map(s => [s.id, s])))
const scopeOptions = computed(() => props.scopes.map(s => ({ label: s.label, value: s.id })))
const kbNameMap = computed(() => new Map(props.kbs.map(kb => [kb.id, kb.name || kb.id])))
const editableSet = computed(() => new Set(props.kbs.map(kb => kb.id)))
const kbNames = (ids: string[]) => ids.map(id => kbNameMap.value.get(id) || id).join(' · ')

const readyCount = computed(() => previewItems.value.filter(i => i.status === 'ready').length)
const savedCount = computed(() => saveResults.value.filter(r => r.status === 'saved').length)
const skippedSaveCount = computed(() => saveResults.value.filter(r => r.status === 'skipped').length)
const failedCount = computed(() => saveResults.value.filter(r => r.status === 'failed').length)
const canPreview = computed(() => {
  if (!selectedIds.value.length) return false
  if (mode.value === 'copy') return Boolean(copySourceId.value)
  const effectiveKBs = props.fixedKbId ? [props.fixedKbId] : chosenKbIds.value
  return effectiveKBs.length > 0 && (changeQuery.value || changeManage.value)
})

watch(() => props.visible, open => {
  ++generation
  busy.value = false
  phase.value = ''
  error.value = ''
  previewItems.value = []
  saveResults.value = []
  selectedIds.value = []
  if (!open) return
  mode.value = 'grant'
  chosenKbIds.value = props.fixedKbId ? [props.fixedKbId] : []
  copySourceId.value = props.sourceScopeId || props.scopes[0]?.id || ''
  changeQuery.value = true
  changeManage.value = false
}, { immediate: true, flush: 'sync' })

watch([selectedIds, mode, chosenKbIds, copySourceId, changeQuery, changeManage], () => {
  previewItems.value = []
  saveResults.value = []
}, { deep: true })

function selectAll() { selectedIds.value = props.scopes.map(s => s.id) }
function onVisibleChange(next: boolean) { if (!busy.value) emit('update:visible', next) }

async function runPreview() {
  if (!props.visible || !canPreview.value || busy.value) return
  const current = generation
  busy.value = true
  phase.value = 'preview'
  error.value = ''
  previewItems.value = []
  saveResults.value = []
  try {
    let op: BatchGrantOperation
    if (mode.value === 'copy') {
      const source = await readOctoConfiguration(copySourceId.value)
      if (current !== generation) return
      op = { mode: 'copy', source: scopeDraft(source.data) }
    } else {
      op = {
        mode: mode.value,
        kbIds: props.fixedKbId ? [props.fixedKbId] : chosenKbIds.value,
        query: changeQuery.value,
        manage: changeManage.value,
      }
    }
    const targets = selectedIds.value.map(id => scopeMap.value.get(id)).filter((s): s is BatchScopeTarget => Boolean(s))
    const items = await executeBatchPreview(targets, op, {
      isCurrent: () => current === generation,
      readConfig: readOctoConfiguration,
      previewConfig: previewOctoConfiguration,
      editableKBs: props.fixedKbId ? undefined : editableSet.value,
    })
    if (current === generation) previewItems.value = items
  } catch {
    if (current === generation) error.value = 'previewFailed'
  } finally {
    if (current === generation) { busy.value = false; phase.value = '' }
  }
}

async function runSave() {
  if (!props.visible || !readyCount.value || busy.value || saveResults.value.length) return
  const current = generation
  busy.value = true
  phase.value = 'save'
  error.value = ''
  try {
    const results = await executeBatchSave(previewItems.value, {
      saveConfig: saveOctoConfiguration,
      isCurrent: () => current === generation,
    })
    if (current !== generation) return
    saveResults.value = results
    if (results.some(r => r.status === 'saved')) {
      emit('done')
    }
  } finally {
    if (current === generation) { busy.value = false; phase.value = '' }
  }
}
</script>

<style scoped>
.batch-dialog { max-height: min(700px, 66vh); overflow: auto; overflow-wrap: anywhere; padding: 2px; display: flex; flex-direction: column; gap: 14px; }
.batch-section { display: flex; flex-direction: column; gap: 8px; }
.section-bar, .dialog-actions, .mode-row, .perm-checks, .mini-actions, .result-head {
  display: flex; align-items: center; gap: 10px; flex-wrap: wrap;
}
.section-bar, .result-head { justify-content: space-between; }
.dialog-actions { justify-content: flex-end; }
.batch-dialog :deep(.t-button) { max-width: 100%; min-height: 28px; height: auto; white-space: normal; }
.batch-dialog :deep(.t-button__text) { white-space: normal; overflow-wrap: anywhere; }
.batch-dialog .batch-section { flex-shrink: 0; }
.batch-dialog label { min-width: 0; }
.scroll-box {
  max-height: 150px; overflow: auto; border: 1px solid var(--td-component-border);
  border-radius: var(--app-radius-sm); padding: 8px 10px; display: flex; flex-direction: column; gap: 6px;
}
.scroll-box--sm { max-height: 110px; }
.check-row { display: flex; align-items: center; gap: 8px; cursor: pointer; }
.kb-picker, .copy-source { display: flex; flex-direction: column; gap: 6px; }
.result-list { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 8px; max-height: 210px; overflow: auto; }
.result-item { border: 1px solid var(--td-component-border); border-radius: var(--app-radius-sm); padding: 8px 10px; }
.diff-text { display: flex; flex-direction: column; gap: 2px; margin: 4px 0 0; font-size: 12px; color: var(--td-text-color-secondary); }
.muted { margin: 4px 0 0; font-size: 12px; color: var(--td-text-color-secondary); }
</style>
