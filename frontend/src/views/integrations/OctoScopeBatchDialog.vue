<template>
  <t-dialog
    :visible="visible"
    header="批量修改区域知识权限"
    width="680px"
    attach="body"
    :close-on-overlay-click="false"
    :footer="false"
    @update:visible="onVisibleChange"
  >
    <div class="batch-dialog">
      <t-alert v-if="error" theme="error" role="alert">{{ error }}</t-alert>

      <section class="batch-section">
        <div class="section-bar">
          <strong>1. 选择目标区域（{{ selectedIds.length }} / {{ scopes.length }}）</strong>
          <div class="mini-actions">
            <t-button size="small" variant="text" :disabled="busy || !scopes.length" @click="selectAll">全选</t-button>
            <t-button size="small" variant="text" :disabled="busy || !selectedIds.length" @click="selectedIds = []">清空</t-button>
          </div>
        </div>
        <div class="scroll-box">
          <label v-for="scope in scopes" :key="scope.id" class="check-row">
            <input type="checkbox" :value="scope.id" v-model="selectedIds" :disabled="busy" />
            <span>{{ scope.label }}</span>
          </label>
          <p v-if="!scopes.length" class="muted">暂无可批量配置的区域。</p>
        </div>
      </section>

      <section class="batch-section">
        <strong>2. 配置变更方式</strong>
        <div class="mode-row">
          <label><input type="radio" value="grant" v-model="mode" :disabled="busy" /> 批量授权</label>
          <label><input type="radio" value="revoke" v-model="mode" :disabled="busy" /> 批量撤销</label>
          <label v-if="!fixedKbId">
            <input type="radio" value="copy" v-model="mode" :disabled="busy || !scopes.length" /> 复制来源区域知识库权限
          </label>
        </div>

        <div v-if="mode === 'copy' && !fixedKbId" class="copy-source">
          <label>
            <span>来源区域</span>
            <t-select v-model="copySourceId" :options="scopeOptions" filterable :disabled="busy" placeholder="选择作为模板的区域" />
          </label>
          <p class="muted">仅复制可编辑的知识库查询与维护授权；目标区域的继承、公网搜索等区域开关保持原样。</p>
        </div>
        <div v-else class="grant-fields">
          <div v-if="!fixedKbId" class="kb-picker">
            <span>选择知识库（已选 {{ chosenKbIds.length }}）</span>
            <div class="scroll-box scroll-box--sm">
              <label v-for="kb in kbs" :key="kb.id" class="check-row">
                <input type="checkbox" :value="kb.id" v-model="chosenKbIds" :disabled="busy" />
                <span>{{ kb.name || kb.id }}</span>
              </label>
            </div>
          </div>
          <div class="perm-checks">
            <label><input type="checkbox" v-model="changeQuery" :disabled="busy" /> 查询权限</label>
            <label><input type="checkbox" v-model="changeManage" :disabled="busy" /> 维护权限</label>
          </div>
        </div>
      </section>

      <div class="dialog-actions">
        <t-button variant="outline" :disabled="busy" @click="onVisibleChange(false)">关闭</t-button>
        <t-button :loading="busy && phase === 'preview'" :disabled="!canPreview || busy" @click="runPreview">预览批量差异</t-button>
        <t-button theme="primary" :loading="busy && phase === 'save'" :disabled="!readyCount || busy" @click="runSave">
          确认批量保存（{{ readyCount }}）
        </t-button>
      </div>

      <section v-if="previewItems.length" class="batch-section" aria-label="批量差异预览">
        <strong>3. 差异与影响范围预览</strong>
        <ul class="result-list">
          <li v-for="item in previewItems" :key="item.scopeId" class="result-item">
            <div class="result-head">
              <strong>{{ item.label }}</strong>
              <t-tag size="small" :theme="item.status === 'ready' ? 'primary' : item.status === 'skipped' ? 'default' : 'danger'" variant="light">
                {{ item.status === 'ready' ? '待保存' : item.status === 'skipped' ? '已跳过' : '预检失败' }}
              </t-tag>
            </div>
            <p v-if="item.status === 'ready' && item.summary" class="diff-text">
              <span v-if="item.summary.added.length">新增权限：{{ kbNames(item.summary.added) }}</span>
              <span v-if="item.summary.revoked.length">撤销范围：{{ kbNames(item.summary.revoked) }}</span>
              <span v-if="item.summary.inheritedFallback.length">仍由主群继承生效：{{ kbNames(item.summary.inheritedFallback) }}</span>
              <span v-if="item.summary.affectedChildren">影响子区：{{ item.summary.affectedChildren }} 个</span>
              <span v-if="item.skippedKBs.length">不适用项（无权或未纳入目录）：{{ kbNames(item.skippedKBs) }}</span>
            </p>
            <p v-else class="muted">{{ item.reason }}</p>
          </li>
        </ul>
      </section>

      <section v-if="saveResults.length" class="batch-section" role="status" aria-label="批量保存结果">
        <strong>4. 执行结果（成功 {{ savedCount }} · 跳过 {{ skippedSaveCount }} · 失败 {{ failedCount }}）</strong>
        <ul class="result-list">
          <li v-for="res in saveResults" :key="res.scopeId" class="result-item">
            <div class="result-head">
              <strong>{{ res.label }}</strong>
              <t-tag size="small" :theme="res.status === 'saved' ? 'success' : res.status === 'skipped' ? 'default' : 'danger'" variant="light">
                {{ res.status === 'saved' ? '已保存' : res.status === 'skipped' ? '已跳过' : '失败' }}
              </t-tag>
            </div>
            <p v-if="res.reason" class="muted">{{ res.reason }}</p>
          </li>
        </ul>
      </section>
    </div>
  </t-dialog>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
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

const props = defineProps<{
  visible: boolean
  scopes: BatchScopeTarget[]
  kbs: Array<{ id: string; name: string }>
  fixedKbId?: string
  sourceScopeId?: string
}>()
const emit = defineEmits<{ 'update:visible': [boolean]; done: [] }>()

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
const kbNames = (ids: string[]) => ids.map(id => kbNameMap.value.get(id) || id).join('、')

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
  if (!open) return
  error.value = ''
  previewItems.value = []
  saveResults.value = []
  selectedIds.value = []
  mode.value = 'grant'
  chosenKbIds.value = props.fixedKbId ? [props.fixedKbId] : []
  copySourceId.value = props.sourceScopeId || props.scopes[0]?.id || ''
  changeQuery.value = true
  changeManage.value = false
})

watch([selectedIds, mode, chosenKbIds, copySourceId, changeQuery, changeManage], () => {
  previewItems.value = []
  saveResults.value = []
}, { deep: true })

function selectAll() { selectedIds.value = props.scopes.map(s => s.id) }
function onVisibleChange(next: boolean) { if (!busy.value) emit('update:visible', next) }

async function runPreview() {
  if (!canPreview.value || busy.value) return
  busy.value = true
  phase.value = 'preview'
  error.value = ''
  previewItems.value = []
  saveResults.value = []
  try {
    let op: BatchGrantOperation
    if (mode.value === 'copy') {
      const source = await readOctoConfiguration(copySourceId.value)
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
    previewItems.value = await executeBatchPreview(targets, op, {
      readConfig: readOctoConfiguration,
      previewConfig: previewOctoConfiguration,
      editableKBs: props.fixedKbId ? undefined : editableSet.value,
    })
  } catch {
    error.value = '批量预检未能完成，请检查来源区域与工作区权限后重试。'
  } finally {
    busy.value = false
    phase.value = ''
  }
}

async function runSave() {
  if (!readyCount.value || busy.value) return
  busy.value = true
  phase.value = 'save'
  error.value = ''
  try {
    const results = await executeBatchSave(previewItems.value, { saveConfig: saveOctoConfiguration })
    saveResults.value = results
    if (results.some(r => r.status === 'saved')) {
      emit('done')
    }
  } finally {
    busy.value = false
    phase.value = ''
  }
}
</script>

<style scoped>
.batch-dialog { display: flex; flex-direction: column; gap: 14px; }
.batch-section { display: flex; flex-direction: column; gap: 8px; }
.section-bar, .dialog-actions, .mode-row, .perm-checks, .mini-actions, .result-head {
  display: flex; align-items: center; gap: 10px; flex-wrap: wrap;
}
.section-bar, .result-head { justify-content: space-between; }
.dialog-actions { justify-content: flex-end; }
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
