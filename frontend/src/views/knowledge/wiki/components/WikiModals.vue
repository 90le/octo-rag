<template>
  <Teleport to="body">
    <picturePreview
      v-if="imagePreviewVisible"
      :reviewImg="imagePreviewVisible"
      :reviewUrl="imagePreviewUrl"
      @closePreImg="emit('close-image-preview')"
    />
  </Teleport>

  <t-drawer
    :visible="showGlobalIssuesDrawer"
    :header="$t('knowledgeEditor.wikiBrowser.globalIssuesTitle')"
    size="480px"
    :footer="false"
    class="wiki-global-issues-drawer"
    @update:visible="(val: boolean) => emit('update:showGlobalIssuesDrawer', val)"
  >
    <div class="wiki-issue-popup-list">
      <div v-for="issue in globalIssues" :key="issue.id" class="wiki-issue-popup-item">
        <div class="wiki-issue-popup-main">
          <div class="wiki-issue-popup-tags">
            <t-tag v-if="issue.issue_type === 'mixed_entities'" theme="warning" variant="light" size="small">
              {{ $t('knowledgeEditor.wikiBrowser.issueMixed') }}
            </t-tag>
            <t-tag v-else-if="issue.issue_type === 'contradictory_facts'" theme="danger" variant="light" size="small">
              {{ $t('knowledgeEditor.wikiBrowser.issueConflict') }}
            </t-tag>
            <t-tag v-else-if="issue.issue_type === 'out_of_date'" theme="default" variant="light" size="small">
              {{ $t('knowledgeEditor.wikiBrowser.issueOutdated') }}
            </t-tag>
            <t-tag v-else theme="primary" variant="light" size="small">
              {{ $t('knowledgeEditor.wikiBrowser.issueAttention') }}
            </t-tag>
          </div>
          <div class="wiki-issue-popup-desc">
            <div
              style="font-weight: 500; margin-bottom: 4px; color: var(--td-brand-color); cursor: pointer;"
              @click="emit('navigate-slug-and-fix', issue.slug)"
            >
              <t-icon name="link" size="12px" /> {{ $t('knowledgeEditor.wikiBrowser.issuePagePrefix') }}{{ slugDisplayName(issue.slug) }}
            </div>
            {{ issue.description }}
          </div>
          <div class="wiki-issue-popup-meta">
            <span class="wiki-issue-popup-reporter">
              {{ issue.reported_by === 'wiki-researcher-agent' ?
                $t('knowledgeEditor.wikiBrowser.issueAiLinter') :
                $t('knowledgeEditor.wikiBrowser.issueReportedBy', { reporter: issue.reported_by }) }}
            </span>
            <div class="wiki-issue-popup-actions">
              <span
                class="wiki-issue-popup-action"
                style="font-weight: 500;"
                @click="emit('navigate-slug-and-fix', issue.slug)"
              >
                <t-icon name="arrow-right-circle" style="margin-right: 4px;" />{{ $t('knowledgeEditor.wikiBrowser.issueGoFix') }}
              </span>
              <span
                class="wiki-issue-popup-action"
                style="color: var(--td-text-color-placeholder);"
                @click="emit('ignore-global-issue', issue.id)"
              >
                {{ $t('knowledgeEditor.wikiBrowser.issueIgnore') }}
              </span>
            </div>
          </div>
        </div>
      </div>
      <div
        v-if="globalIssues.length === 0"
        style="padding: 40px; text-align: center; color: var(--td-text-color-placeholder);"
      >
        {{ $t('knowledgeEditor.wikiBrowser.globalIssuesEmpty') }}
      </div>
    </div>
  </t-drawer>

  <t-dialog
    :visible="showCreatePageDialog"
    :header="$t('knowledgeEditor.wikiBrowser.newPageTitle')"
    :confirm-btn="{ content: $t('common.confirm'), loading: creatingPage }"
    :cancel-btn="$t('common.cancel')"
    width="520px"
    @update:visible="(val: boolean) => emit('update:showCreatePageDialog', val)"
    @confirm="emit('submit-create-page')"
  >
    <div class="wiki-create-page-form">
      <div class="wiki-create-page-field">
        <label>{{ $t('knowledgeEditor.wikiBrowser.newPageTitleLabel') }}</label>
        <t-input
          v-model="createPageForm.title"
          :placeholder="$t('knowledgeEditor.wikiBrowser.newPageTitlePlaceholder')"
          @input="emit('sync-create-page-slug')"
        />
      </div>
      <div class="wiki-create-page-field">
        <label>{{ $t('knowledgeEditor.wikiBrowser.newPageSlugLabel') }}</label>
        <t-input
          v-model="createPageForm.slug"
          :placeholder="$t('knowledgeEditor.wikiBrowser.newPageSlugPlaceholder')"
          @input="emit('mark-slug-touched')"
        />
        <div class="wiki-create-page-hint">{{ $t('knowledgeEditor.wikiBrowser.newPageSlugHint') }}</div>
      </div>
      <div class="wiki-create-page-field">
        <label>{{ $t('knowledgeEditor.wikiBrowser.newPageTypeLabel') }}</label>
        <t-select v-model="createPageForm.pageType">
          <t-option value="concept" :label="$t('knowledgeEditor.wikiBrowser.filterConcept')" />
          <t-option value="entity" :label="$t('knowledgeEditor.wikiBrowser.filterEntity')" />
          <t-option value="synthesis" :label="$t('knowledgeEditor.wikiBrowser.filterSynthesis')" />
          <t-option value="comparison" :label="$t('knowledgeEditor.wikiBrowser.filterComparison')" />
        </t-select>
      </div>
      <div class="wiki-create-page-field">
        <label>{{ $t('knowledgeEditor.wikiBrowser.newPageContentLabel') }}</label>
        <t-textarea
          v-model="createPageForm.content"
          :autosize="{ minRows: 6, maxRows: 16 }"
          :placeholder="$t('knowledgeEditor.wikiBrowser.editContentPlaceholder')"
        />
      </div>
    </div>
  </t-dialog>

  <teleport to="body">
    <div v-if="pendingMove" class="wiki-move-confirm-mask" @click="emit('cancel-pending-move')">
      <div
        class="wiki-move-confirm anchored-form-popup-card"
        :style="{ left: `${pendingMove.x}px`, top: `${pendingMove.y}px` }"
        @click.stop
      >
        <div class="anchored-form-popup-title">
          {{ $t('knowledgeEditor.wikiBrowser.moveConfirmTitle') }}
        </div>
        <div class="anchored-form-popup-body">
          {{ $t('knowledgeEditor.wikiBrowser.moveConfirm', { target: pendingMove.targetLabel }) }}
        </div>
        <div class="anchored-form-popup-footer">
          <t-button variant="outline" @click="emit('cancel-pending-move')">
            {{ $t('common.cancel') }}
          </t-button>
          <t-button theme="primary" @click="emit('confirm-pending-move')">
            {{ $t('common.confirm') }}
          </t-button>
        </div>
      </div>
    </div>
  </teleport>
</template>

<script setup lang="ts">
import picturePreview from '@/components/picture-preview.vue'
import type { WikiPageIssue } from '@/api/wiki'

defineProps<{
  imagePreviewVisible: boolean
  imagePreviewUrl: string
  showGlobalIssuesDrawer: boolean
  globalIssues: WikiPageIssue[]
  showCreatePageDialog: boolean
  creatingPage: boolean
  createPageForm: { title: string; slug: string; pageType: string; content: string }
  pendingMove: { targetLabel: string; x: number; y: number } | null
  slugDisplayName: (slug: string) => string
}>()

const emit = defineEmits<{
  (e: 'update:showGlobalIssuesDrawer', value: boolean): void
  (e: 'update:showCreatePageDialog', value: boolean): void
  (e: 'close-image-preview'): void
  (e: 'navigate-slug-and-fix', slug: string): void
  (e: 'ignore-global-issue', issueId: string): void
  (e: 'submit-create-page'): void
  (e: 'sync-create-page-slug'): void
  (e: 'mark-slug-touched'): void
  (e: 'cancel-pending-move'): void
  (e: 'confirm-pending-move'): void
}>()
</script>

<style scoped lang="less">
.wiki-move-confirm-mask {
  position: fixed;
  inset: 0;
  z-index: 3500;
}

.wiki-move-confirm {
  position: fixed;
  transform: translate(8px, 8px);
}

.wiki-create-page-form {
  display: flex;
  flex-direction: column;
  gap: 14px;

  .wiki-create-page-field {
    display: flex;
    flex-direction: column;
    gap: 6px;

    label {
      font-size: var(--app-text-md);
      color: var(--td-text-color-secondary);
    }
  }

  .wiki-create-page-hint {
    font-size: var(--app-text-sm);
    color: var(--td-text-color-placeholder);
  }
}
</style>
