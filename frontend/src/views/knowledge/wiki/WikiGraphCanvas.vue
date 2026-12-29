<template>
  <div class="wiki-graph">
    <div :ref="(el) => bindGraphRef(el as HTMLElement | null)" class="wiki-graph-canvas"></div>

    <div v-if="graphReady" class="graph-navigation-hint">
      {{ $t('knowledgeEditor.wikiBrowser.graphNavigationHint') }}
    </div>

    <div
      v-if="graphReady && graphFocusGroup"
      class="graph-focus-bar"
      :class="{ 'focus-bar-shifted': graphDrawerVisible }"
    >
      <t-dropdown
        v-if="graphGroupMenu.length"
        :options="graphGroupMenu"
        trigger="click"
        placement="top"
        attach="body"
        :max-height="320"
        @click="(item: any) => emit('focus-group', String(item.value))"
      >
        <button type="button" class="graph-focus-name" :title="$t('knowledgeEditor.wikiBrowser.focusGroupSwitch')">
          <span>{{ $t('knowledgeEditor.wikiBrowser.focusGroupViewing', { name: graphFocusGroup.name }) }}</span>
          <t-icon name="chevron-up" />
        </button>
      </t-dropdown>
      <span v-else class="graph-focus-name" :title="graphFocusGroup.name">
        {{ $t('knowledgeEditor.wikiBrowser.focusGroupViewing', { name: graphFocusGroup.name }) }}
      </span>
      <button type="button" class="graph-focus-back" @click="emit('exit-focus')">
        <t-icon name="rollback" />
        <span>{{ $t('knowledgeEditor.wikiBrowser.focusGroupBack') }}</span>
        <kbd>Esc</kbd>
      </button>
    </div>

    <div v-if="graphControlsVisible" class="wiki-graph-search-container">
      <div class="wiki-graph-search-row">
        <WikiDocumentRecovery
          v-if="!entityGraph"
          :ref="(el: any) => bindRecoveryPanel(el)"
          :knowledge-base-id="knowledgeBaseId"
          :can-edit="canEdit"
          @open-source-doc="id => emit('open-source-doc', id)"
          @open-page="slug => emit('open-page', slug)"
          @retried="emit('retried')"
          @published="emit('published')"
        />

        <div class="wiki-graph-search">
          <t-select
            :model-value="graphSearchValue"
            filterable
            :options="graphSearchEffectiveOptions"
            :loading="graphSearchLoading"
            :on-search="onRemoteSearch"
            :placeholder="entityGraph ? $t('knowledgeEditor.wikiBrowser.entityGraphSearch') : $t('knowledgeEditor.wikiBrowser.searchPlaceholder')"
            :popup-props="{ zIndex: 100 }"
            class="graph-search-select"
            @update:model-value="(val: string) => emit('update:graphSearchValue', val)"
            @change="(val: any) => emit('search-select', String(val))"
            @enter="onSearchEnter"
          >
            <template #prefixIcon><t-icon name="search" /></template>
          </t-select>
        </div>
        <t-popup
          trigger="click"
          placement="bottom-right"
          :show-arrow="true"
          overlay-class-name="wiki-graph-help-popup"
        >
          <div
            class="wiki-graph-help-trigger"
            role="button"
            tabindex="0"
            :title="$t('knowledgeEditor.wikiBrowser.helpButtonTitle')"
          >
            <t-icon name="help-circle" />
          </div>
          <template #content>
            <div class="wiki-graph-help">
              <div class="help-section-title">{{ $t('knowledgeEditor.wikiBrowser.helpTitle') }}</div>
              <div class="help-rows">
                <div v-for="row in graphHelpRows" :key="row.action" class="help-row">
                  <span class="help-key">{{ row.action }}</span>
                  <span class="help-desc">{{ row.desc }}</span>
                </div>
              </div>
            </div>
          </template>
        </t-popup>
      </div>
      <div
        v-if="stats && stats.pending_issues > 0"
        class="wiki-global-issues-status graph-issues-badge"
        @click="emit('open-global-issues')"
      >
        <t-icon name="error-circle" style="color: var(--td-warning-color);" />
        <span class="queue-text">{{ $t('knowledgeEditor.wikiBrowser.globalIssuesCount', { count: stats.pending_issues }) }}</span>
      </div>
    </div>

    <div
      v-if="graphControlsVisible && (!entityGraph || !graphError || graphReady ||
        entityRelationOptions.length > 0 || entityDocumentOptions.length > 0 ||
        !!(entityFilters.relation_type || entityFilters.source_document))"
      class="wiki-graph-legend"
      :class="{ 'legend-shifted': graphDrawerVisible }"
    >
      <div v-if="entityGraph" class="entity-graph-filters">
        <label>{{ $t('knowledgeEditor.wikiBrowser.entityRelationType') }}</label>
        <t-select
          :value="entityFilters.relation_type"
          clearable
          filterable
          :aria-label="$t('knowledgeEditor.wikiBrowser.entityRelationType')"
          :placeholder="$t('knowledgeEditor.wikiBrowser.entityAllRelations')"
          @change="(v: any) => emit('change-entity-filter', 'relation_type', v)"
        >
          <t-option v-for="type in entityRelationOptions" :key="type" :value="type" :label="type">
            <span class="relation-swatch" :style="{ background: entityRelationColor(type) }"></span>{{ type }}
          </t-option>
        </t-select>
        <label>{{ $t('knowledgeEditor.wikiBrowser.entitySourceDocument') }}</label>
        <t-select
          :value="entityFilters.source_document"
          :options="entityDocumentOptions"
          clearable
          filterable
          :aria-label="$t('knowledgeEditor.wikiBrowser.entitySourceDocument')"
          :placeholder="$t('knowledgeEditor.wikiBrowser.entityAllSources')"
          @change="(v: any) => emit('change-entity-filter', 'source_document', v)"
        />
        <div v-if="!entityFilters.relation_type" class="entity-color-key">
          <span v-for="type in entityRelationOptions.slice(0, 6)" :key="type">
            <i class="relation-swatch" :style="{ background: entityRelationColor(type) }"></i>{{ type }}
          </span>
          <span v-if="entityHasMixedEdges">
            <i class="relation-swatch" :style="{ background: entityMixedRelationColor }"></i>
            {{ $t('knowledgeEditor.wikiBrowser.entityMixedRelations') }}
          </span>
        </div>
      </div>
      <div v-else class="legend-items">
        <div
          v-if="!entityGraph"
          class="legend-item clickable"
          :class="{ disabled: !graphFilterTypes.has('summary') }"
          @click="emit('toggle-filter-type', 'summary')"
        >
          <span class="legend-dot" style="background: #0052d9"></span>
          {{ $t('knowledgeEditor.wikiBrowser.filterSummary') }}
        </div>
        <div
          class="legend-item"
          :class="{ clickable: !entityGraph, disabled: !graphFilterTypes.has('entity') }"
          @click="!entityGraph && emit('toggle-filter-type', 'entity')"
        >
          <span class="legend-dot" style="background: #2ba471"></span>
          {{ $t('knowledgeEditor.wikiBrowser.filterEntity') }}
        </div>
        <div
          v-if="!entityGraph"
          class="legend-item clickable"
          :class="{ disabled: !graphFilterTypes.has('concept') }"
          @click="emit('toggle-filter-type', 'concept')"
        >
          <span class="legend-dot" style="background: #e37318"></span>
          {{ $t('knowledgeEditor.wikiBrowser.filterConcept') }}
        </div>
        <div
          v-if="!entityGraph"
          class="legend-item clickable"
          :class="{ disabled: !graphFilterTypes.has('synthesis') }"
          @click="emit('toggle-filter-type', 'synthesis')"
        >
          <span class="legend-dot" style="background: #0594fa"></span>
          {{ $t('knowledgeEditor.wikiBrowser.filterSynthesis') }}
        </div>
        <div
          v-if="!entityGraph"
          class="legend-item clickable"
          :class="{ disabled: !graphFilterTypes.has('comparison') }"
          @click="emit('toggle-filter-type', 'comparison')"
        >
          <span class="legend-dot" style="background: #d54941"></span>
          {{ $t('knowledgeEditor.wikiBrowser.filterComparison') }}
        </div>
        <div v-if="graphFamiliarCount > 0" class="legend-item">
          <span class="legend-familiar-ring"></span>
          {{ $t('knowledgeEditor.wikiBrowser.legendFamiliar') }}
        </div>
      </div>
      <div class="legend-divider"></div>
      <div class="legend-actions">
        <button
          v-if="graphUnlinkedSlugs.size > 0"
          type="button"
          class="legend-action graph-unlinked-toggle"
          :aria-pressed="showUnlinkedNodes"
          @click="emit('toggle-unlinked')"
        >
          <span class="legend-action-icon"><t-icon :name="showUnlinkedNodes ? 'browse-off' : 'browse'" /></span>
          <span>{{ $t(showUnlinkedNodes ? 'knowledgeEditor.wikiBrowser.hideUnlinked' : 'knowledgeEditor.wikiBrowser.showUnlinked', { count: graphUnlinkedSlugs.size }) }}</span>
        </button>
        <div class="legend-action" title="Fit to View" @click="emit('fit-view')">
          <span class="legend-action-icon"><t-icon name="focus" /></span>
          <span>{{ $t('knowledgeEditor.wikiBrowser.fitView') || '适应屏幕' }}</span>
        </div>
        <div class="legend-action" @click="emit('toggle-arrows')">
          <span class="legend-action-icon"><t-icon :name="showArrows ? 'browse-off' : 'browse'" /></span>
          <span>{{ showArrows ? $t('knowledgeEditor.wikiBrowser.hideArrows') : $t('knowledgeEditor.wikiBrowser.showArrows') }}</span>
        </div>
        <button
          v-if="graphMode === 'ego' && graphFrontierCount > 0"
          type="button"
          class="legend-action graph-unlinked-toggle"
          :title="$t(entityGraph ? 'knowledgeEditor.wikiBrowser.entityGrowFrontierHint' : 'knowledgeEditor.wikiBrowser.growFrontierTitle', { count: graphFrontierCount })"
          @click="emit('grow-frontier')"
        >
          <span class="legend-action-icon"><t-icon name="chart-bubble" /></span>
          <span>{{ $t('knowledgeEditor.wikiBrowser.growFrontier', { count: graphFrontierCount }) }}</span>
        </button>
        <p v-if="entityGraph && graphMode === 'ego'" class="entity-frontier-status" aria-live="polite">
          <template v-if="entityChecking">{{ $t('knowledgeEditor.wikiBrowser.entityCheckingNeighbors') }}</template>
          <template v-else-if="entityFrontier.unknown">{{ $t('knowledgeEditor.wikiBrowser.entityUnknownNeighbors') }}</template>
          <template v-else-if="!graphFrontierCount">{{ $t('knowledgeEditor.wikiBrowser.entityNoFrontier') }}</template>
        </p>
        <div v-if="graphMode === 'ego'" class="legend-action" @click="emit('load-graph')">
          <span class="legend-action-icon"><t-icon name="rollback" /></span>
          <span>{{ $t('knowledgeEditor.wikiBrowser.backToOverview') }}</span>
        </div>
      </div>
      <div v-if="graphMode === 'overview'" class="legend-detail">
        <div class="legend-detail-label">
          <span>{{ $t('knowledgeEditor.wikiBrowser.graphDetailLevel') }}</span>
          <span class="legend-detail-value">{{ graphDetailLabel }}</span>
        </div>
        <t-slider
          :model-value="graphDetailLevel"
          :min="0"
          :max="graphDetailMax"
          :step="1"
          :marks="graphDetailMarks"
          :label="graphDetailLabel"
          @update:model-value="(val: number) => emit('update:graphDetailLevel', val)"
        />
        <div class="legend-detail-hint">{{ $t('knowledgeEditor.wikiBrowser.graphDetailHint') }}</div>
      </div>
      <template v-if="graphStatusCard">
        <div class="wiki-graph-status-card">
          <div class="status-card-header">
            <t-icon :name="graphStatusCard.icon" />
            <span class="status-card-title">{{ graphStatusCard.title }}</span>
          </div>
          <div class="status-card-primary" :title="graphStatusCard.primary">
            {{ graphStatusCard.primary }}
          </div>
          <div v-if="graphStatusCard.secondary" class="status-card-secondary">
            {{ graphStatusCard.secondary }}
          </div>
        </div>
      </template>
    </div>

    <div v-if="!graphReady" class="wiki-reader-empty wiki-graph-empty" :class="{ 'is-loading': graphLoading }">
      <t-loading v-if="graphLoading" />
      <div v-else class="wiki-empty-icon">
        <t-icon name="chart-bubble" size="48px" />
      </div>
      <p class="wiki-empty-desc">
        {{ graphLoading ? $t('knowledgeEditor.wikiBrowser.graphEmpty') :
          $t(graphError ? 'knowledgeEditor.wikiBrowser.graphLoadFailed' :
            entityGraph ? (entityFilters.relation_type || entityFilters.source_document
              ? 'knowledgeEditor.wikiBrowser.entityNoRelations' : 'knowledgeEditor.wikiBrowser.entityGraphEmpty')
              : 'knowledgeEditor.wikiBrowser.graphNoData') }}
      </p>
      <t-button v-if="graphError && !graphLoading" @click="emit('load-graph')">{{ $t('common.retry') }}</t-button>
    </div>

    <t-drawer
      :visible="graphDrawerVisible"
      :header="entityGraph ? entityDetails?.title || '' : graphDrawerPage?.title || ''"
      size="480px"
      :footer="false"
      placement="right"
      :show-overlay="false"
      :close-btn="true"
      destroy-on-close
      class="wiki-graph-drawer"
      @update:visible="(val: boolean) => emit('update:graphDrawerVisible', val)"
    >
      <template v-if="entityGraph">
        <t-loading v-if="entityDetailLoading" />
        <p v-else-if="!entityDetails">{{ $t('knowledgeEditor.wikiBrowser.entityGraphDetailsUnavailable') }}</p>
        <template v-else>
          <div class="entity-detail-document">
            <span>{{ $t('knowledgeEditor.wikiBrowser.entitySourceDocument') }}</span>
            <strong>{{ entityDetails.document.title }}</strong>
            <t-button size="small" variant="text" theme="primary" @click="emit('open-source-doc', entityDetails.document.id)">
              {{ $t('knowledgeEditor.wikiBrowser.entityGraphOpenSource') }}
            </t-button>
          </div>
          <div v-if="entityDetailNode" class="wiki-reader-meta">
            <t-tag size="small" theme="success" variant="light-outline">{{ getTypeLabel('entity') }}</t-tag>
            <t-button
              v-if="graphMode !== 'ego' || graphCenter !== entityDetailNode"
              size="small"
              variant="outline"
              @click="emit('load-ego', entityDetailNode)"
            >
              {{ $t('knowledgeEditor.wikiBrowser.expandNeighbors') }}
            </t-button>
            <t-button
              v-if="entityFrontier.expandable.has(entityDetailNode)"
              size="small"
              variant="outline"
              @click="emit('load-bloom', entityDetailNode)"
            >
              {{ $t('knowledgeEditor.wikiBrowser.bloomNeighbors') }}
            </t-button>
          </div>
          <div class="wiki-reader-body entity-details">
            <section v-if="entityDetails.relations.length || entityDetailNode">
              <h3>{{ $t('knowledgeEditor.wikiBrowser.entityRelatedEntities') }}</h3>
              <div v-for="relation in entityDetails.relations" :key="relation.id" class="entity-relation-row">
                {{ relation.source }} →
                <span class="entity-relation-type">
                  <i class="relation-swatch" :style="{ background: entityRelationColor(relation.type) }"></i>{{ relation.type }}
                </span>
                → {{ relation.target }}
              </div>
              <t-loading v-if="entityRelatedLoading" size="small" />
              <div v-for="peer in entityDrawerPeers" :key="peer.id" class="entity-relation-row">
                <span class="entity-relation-type">
                  <i class="relation-swatch" :style="{ background: entityRelationColor(peer.type) }"></i>
                  <span aria-hidden="true">{{ peer.incoming ? '←' : '→' }}</span> {{ peer.type }}
                </span>
                <button type="button" class="entity-peer-link" @click="emit('search-select', peer.slug)">
                  {{ peer.title }}
                </button>
              </div>
              <p
                v-if="entityDetailNode && !entityRelatedLoading && !entityDrawerPeers.length && !entityDetails.relations.length"
                class="entity-detail-hint"
              >
                {{ $t(entityRelated ? 'knowledgeEditor.wikiBrowser.entityNoRelations' : 'knowledgeEditor.wikiBrowser.entityGraphDetailsUnavailable') }}
              </p>
              <p v-if="entityRelated?.meta.truncated" class="entity-detail-hint">
                {{ $t('knowledgeEditor.wikiBrowser.entityDetailPartial') }}
              </p>
            </section>
            <section v-if="entityDetails.attributes.length">
              <h3>{{ $t('knowledgeEditor.wikiBrowser.entityAttributes') }}</h3>
              <ul>
                <li v-for="(attribute, i) in entityDetails.attributes" :key="i">{{ attribute }}</li>
              </ul>
            </section>
            <section>
              <h3>{{ $t('knowledgeEditor.wikiBrowser.entityGraphSources') }}</h3>
              <p v-if="entityDetails.relations.length" class="entity-detail-hint">
                {{ $t('knowledgeEditor.wikiBrowser.entityGraphSourceHint') }}
              </p>
              <p v-if="entityDetails.truncated" class="entity-detail-hint">
                {{ $t('knowledgeEditor.wikiBrowser.entityDetailPartial') }}
              </p>
              <details v-for="source in entityDetails.sources" :key="source.id" class="entity-source">
                <summary>{{ $t('knowledgeEditor.wikiBrowser.entitySourceExcerpt', { index: source.chunk_index + 1 }) }}</summary>
                <p class="entity-source-text">{{ source.content }}{{ source.content_truncated ? '…' : '' }}</p>
              </details>
            </section>
          </div>
        </template>
      </template>
      <template v-else-if="graphDrawerPage">
        <div class="wiki-reader-meta" style="margin-bottom: 8px;">
          <t-tag size="small" :theme="getTypeTheme(graphDrawerPage.page_type)" variant="light-outline">
            {{ getTypeLabel(graphDrawerPage.page_type) }}
          </t-tag>
          <span class="wiki-reader-meta-text">{{ $t('knowledgeEditor.wikiBrowser.version', { ver: graphDrawerPage.version }) }}</span>
          <t-button
            v-if="graphMode === 'ego' && graphCenter !== graphDrawerPage.slug"
            size="small"
            variant="outline"
            theme="default"
            style="margin-left: auto;"
            :disabled="!graphDrawerCanBloom"
            @click="emit('load-bloom', graphDrawerPage.slug)"
          >
            {{ $t('knowledgeEditor.wikiBrowser.bloomNeighbors') }}
          </t-button>
          <t-button
            v-if="graphMode !== 'ego' || graphCenter !== graphDrawerPage.slug"
            size="small"
            variant="outline"
            theme="primary"
            :style="graphMode === 'ego' && graphCenter !== graphDrawerPage.slug ? '' : 'margin-left: auto;'"
            @click="emit('load-ego', graphDrawerPage.slug)"
          >
            {{ $t('knowledgeEditor.wikiBrowser.expandNeighbors') }}
          </t-button>
        </div>
        <div v-if="graphDrawerNeighborHint" class="wiki-drawer-neighbor-hint" style="margin-bottom: 16px;">
          {{ graphDrawerNeighborHint }}
        </div>
        <div
          :ref="(el) => bindDrawerBodyRef(el as HTMLElement | null)"
          class="wiki-reader-body"
          v-html="graphDrawerContent"
          @click="emit('drawer-click', $event)"
        ></div>
      </template>
    </t-drawer>
  </div>
</template>

<script setup lang="ts">
import type { WikiGraphData, WikiPage, WikiStats } from '@/api/wiki'
import type { EntityGraphDetails, EntityGraphFilters } from './entityGraphSource'
import WikiDocumentRecovery from './WikiDocumentRecovery.vue'

defineProps<{
  knowledgeBaseId: string
  canEdit?: boolean
  stats?: WikiStats | null
  graphReady: boolean
  graphLoading: boolean
  graphError: boolean
  graphControlsVisible: boolean
  graphFocusGroup: { key: string; name: string } | null
  graphGroupMenu: Array<{ value: string; content: string }>
  graphDrawerVisible: boolean
  graphDrawerPage: WikiPage | null
  graphDrawerContent: string
  graphDrawerNeighborHint: string
  graphDrawerCanBloom: boolean
  graphMode: 'overview' | 'ego'
  graphCenter: string
  graphDetailLevel: number
  graphDetailMax: number
  graphDetailMarks: Record<number, string>
  graphDetailLabel: string
  graphStatusCard: { icon: string; title: string; primary: string; secondary: string } | null
  graphSearchValue: string
  graphSearchEffectiveOptions: Array<{ label: string; value: string }>
  graphSearchLoading: boolean
  graphHelpRows: Array<{ action: string; desc: string }>
  graphFilterTypes: Set<string>
  graphFamiliarCount: number
  graphUnlinkedSlugs: Set<string>
  showUnlinkedNodes: boolean
  showArrows: boolean
  graphFrontierCount: number
  entityGraph: boolean
  entityFilters: EntityGraphFilters
  entityRelationOptions: string[]
  entityDocumentOptions: Array<{ value: string; label: string }>
  entityHasMixedEdges: boolean
  entityChecking: boolean
  entityFrontier: { expandable: Set<string>; unknown: number }
  entityDetails: EntityGraphDetails | null
  entityDetailLoading: boolean
  entityDetailNode: string
  entityRelated: WikiGraphData | null
  entityRelatedLoading: boolean
  entityDrawerPeers: Array<{ id: string; type: string; slug: string; title: string; incoming: boolean }>
  entityRelationColor: (type: string) => string
  entityMixedRelationColor: string
  getTypeTheme: (type: string) => string
  getTypeLabel: (type: string) => string
  onRemoteSearch: (keyword: string) => void
  onSearchEnter: (context: { inputValue: string }) => void
  bindGraphRef: (el: HTMLElement | null) => void
  bindDrawerBodyRef: (el: HTMLElement | null) => void
  bindRecoveryPanel: (el: any) => void
}>()

const emit = defineEmits<{
  (e: 'update:graphSearchValue', value: string): void
  (e: 'update:graphDetailLevel', value: number): void
  (e: 'update:graphDrawerVisible', value: boolean): void
  (e: 'focus-group', key: string): void
  (e: 'exit-focus'): void
  (e: 'open-source-doc', id: string): void
  (e: 'open-page', slug: string): void
  (e: 'retried'): void
  (e: 'published'): void
  (e: 'search-select', slug: string): void
  (e: 'open-global-issues'): void
  (e: 'change-entity-filter', field: keyof EntityGraphFilters, value: unknown): void
  (e: 'toggle-filter-type', type: string): void
  (e: 'toggle-unlinked'): void
  (e: 'fit-view'): void
  (e: 'toggle-arrows'): void
  (e: 'grow-frontier'): void
  (e: 'load-graph'): void
  (e: 'load-ego', slug: string): void
  (e: 'load-bloom', slug: string): void
  (e: 'drawer-click', event: MouseEvent): void
}>()
</script>

<style scoped lang="less">
.entity-source + .entity-source {
  border-top: 1px solid var(--td-component-stroke);
  padding-top: 12px;
}
.entity-source-text {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
.wiki-graph-canvas :deep(.entity-edge-hover) {
  stroke: var(--entity-relation-color, var(--td-brand-color));
  stroke-opacity: 1;
  stroke-width: 2;
}
.entity-graph-filters {
  display: grid;
  gap: 6px;
  padding: 12px;
  width: 224px;
  max-width: 48vw;
  color: var(--td-text-color-secondary);
  font-size: 13px;
}
.entity-color-key {
  display: flex;
  flex-wrap: wrap;
  gap: 4px 10px;
  margin-top: 4px;
}
.relation-swatch {
  display: inline-block;
  vertical-align: middle;
  margin-right: 5px;
  border-radius: 3px;
  width: 13px;
  height: 4px;
}
.entity-frontier-status, .entity-detail-hint { color: var(--td-text-color-secondary); font-size: 12px; }
.entity-frontier-status { margin: 4px 8px; }
.entity-frontier-status:empty { display: none; }
.entity-detail-document {
  display: grid;
  gap: 5px;
  overflow-wrap: anywhere;
  padding: 12px;
  margin-bottom: 12px;
  border-radius: var(--app-radius-sm);
  background: var(--td-bg-color-container-hover);
}
.entity-detail-document span { color: var(--td-text-color-secondary); font-size: 12px; }
.entity-detail-document .t-button { justify-self: start; }
.entity-details section { padding: 10px 0; border-bottom: 1px solid var(--td-component-stroke); }
.entity-details section h3 { margin: 0 0 8px; }
.entity-relation-row { display: flex; flex-wrap: wrap; align-items: baseline; gap: 6px; margin: 4px 0; }
.entity-relation-type { border-radius: 4px; padding: 2px 5px; background: var(--td-bg-color-container-hover); }
.entity-peer-link { border: 0; background: transparent; padding: 2px; color: var(--td-brand-color); cursor: pointer; }
.entity-peer-link:hover { text-decoration: underline; }
.entity-source summary { cursor: pointer; }

.graph-navigation-hint {
  position: absolute;
  left: 20px;
  bottom: 16px;
  pointer-events: none;
  color: var(--td-text-color-placeholder);
  font-size: var(--app-text-sm);
  padding: 5px 9px;
  background: var(--td-bg-color-container);
  border-radius: var(--app-radius-xs);
  z-index: 1;
}

.graph-focus-bar {
  position: absolute;
  left: 50%;
  bottom: 16px;
  transform: translateX(-50%);
  display: flex;
  align-items: center;
  gap: 12px;
  max-width: calc(100% - 360px);
  padding: 6px 6px 6px 14px;
  background: var(--td-bg-color-container);
  border: 1px solid var(--td-component-stroke);
  border-radius: var(--app-radius-pill);
  box-shadow: var(--td-shadow-1);
  font-size: var(--app-text-md);
  color: var(--td-text-color-primary);
  z-index: 2;
  transition: left var(--app-motion-base) ease;

  &.focus-bar-shifted {
    left: calc(50% - 240px);
  }
}

.graph-focus-name {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  min-width: 0;
  max-width: 100%;
  padding: 2px 6px;
  border: 0;
  border-radius: var(--app-radius-sm);
  background: transparent;
  color: inherit;
  font: inherit;
  cursor: pointer;

  span {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  &:hover {
    background: var(--td-bg-color-container-hover);
  }

  &:focus-visible {
    outline: 2px solid var(--td-brand-color);
    outline-offset: 1px;
  }
}

span.graph-focus-name {
  display: block;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  cursor: default;

  &:hover {
    background: transparent;
  }
}

.graph-focus-back {
  display: inline-flex;
  flex-shrink: 0;
  align-items: center;
  gap: 6px;
  padding: 4px 10px;
  border: 0;
  border-radius: var(--app-radius-pill);
  background: var(--td-brand-color-light);
  color: var(--td-brand-color);
  font: inherit;
  cursor: pointer;

  &:hover {
    background: var(--td-brand-color-focus);
  }

  &:focus-visible {
    outline: 2px solid var(--td-brand-color);
    outline-offset: 1px;
  }

  kbd {
    padding: 0 4px;
    border: 1px solid currentColor;
    border-radius: var(--app-radius-xs);
    font: inherit;
    font-size: var(--app-text-xs);
    line-height: 16px;
    opacity: 0.7;
  }
}

.wiki-graph-canvas :deep(.graph-cluster-outline) {
  fill-opacity: 0.45;
  stroke-opacity: 0;
  transition: fill-opacity var(--app-motion-fast) ease, stroke-opacity var(--app-motion-fast) ease, opacity var(--app-motion-fast) ease;

  &.is-hovered {
    fill-opacity: 0.8;
    stroke-opacity: 0.8;
  }

  &.is-dimmed {
    opacity: 0.3;
  }

  &.is-dimmed.is-hovered {
    opacity: 1;
  }

  @media (prefers-reduced-motion: reduce) {
    transition: none;
  }
}

.wiki-graph-canvas :deep(.hide-edge-markers line) {
  marker-start: none;
  marker-end: none;
}

.wiki-graph-canvas :deep(.graph-root.is-highlighting > g > g[data-graph-node]) {
  opacity: 0.2;

  &.is-highlight-context {
    opacity: 1;
  }
}

.wiki-graph-canvas :deep(.graph-root.is-group-focused > g > g[data-graph-node]) {
  opacity: 1;

  &:not(.is-group-member) {
    opacity: 0.12;
  }
}

.wiki-graph-canvas :deep(.graph-root.is-group-focused line) {
  stroke-opacity: 0.05;

  &.is-group-edge {
    stroke-opacity: var(--graph-edge-opacity, 0.42);
  }
}

.wiki-graph-canvas :deep(.graph-root.is-highlighting line) {
  stroke: var(--graph-edge-color);
  stroke-width: var(--graph-edge-width);
  stroke-opacity: 0.08;

  &.is-highlighted {
    stroke: var(--entity-relation-color, var(--graph-highlight-color, #0052d9));
    stroke-width: 1.5;
    stroke-opacity: 0.85;
  }
}

.wiki-graph-canvas :deep(.graph-cluster-caption) {
  cursor: zoom-in;
  outline: none;

  text {
    paint-order: stroke;
    stroke: var(--td-bg-color-container);
    stroke-width: 4px;
    stroke-linejoin: round;
  }

  .graph-caption-pill {
    display: none;
  }

  &:hover text,
  &:focus-visible text {
    fill: var(--td-brand-color);
    text-decoration: underline;
  }

  &.is-outside-focus {
    cursor: pointer;

    .graph-caption-pill {
      display: inline;
      fill: var(--td-bg-color-container);
      stroke: var(--td-component-border);
      stroke-width: 1px;
      transition: stroke var(--app-motion-instant) ease;
    }

    text {
      fill: var(--td-text-color-secondary);
      font-weight: 500;
      stroke: none;
    }

    &:hover,
    &:focus-visible {
      .graph-caption-pill {
        stroke: var(--td-brand-color);
      }

      text {
        fill: var(--td-brand-color);
        text-decoration: none;
      }
    }
  }
}

.graph-unlinked-toggle {
  margin: 0;
  padding: 0;
  border: 0;
  background: transparent;
  font: inherit;
  color: inherit;
  text-align: left;
}

.wiki-graph {
  flex: 1;
  position: relative;
  overflow: hidden;
  width: 100%;
  height: 100%;
}

.wiki-graph-empty {
  position: absolute;
  top: 0;
  left: 0;
  width: 100%;
  height: 100%;
  z-index: 5;
  background: var(--td-bg-color-container);
}

.wiki-graph-empty.is-loading {
  z-index: 20;
}

.wiki-graph-help {
  min-width: 240px;
  max-width: 320px;

  .help-section-title {
    font-size: var(--app-text-xs);
    line-height: 14px;
    color: var(--td-text-color-placeholder);
    text-transform: uppercase;
    letter-spacing: 0.04em;
    margin-bottom: 8px;
    user-select: none;
  }

  .help-rows {
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .help-row {
    display: grid;
    grid-template-columns: 110px 1fr;
    gap: 12px;
    font-size: var(--app-text-sm);
    line-height: 16px;
  }

  .help-key {
    color: var(--td-text-color-primary);
    font-weight: 500;
    white-space: nowrap;
  }

  .help-desc {
    color: var(--td-text-color-secondary);
  }
}

.wiki-graph-search-container {
  position: absolute;
  top: 16px;
  left: 16px;
  display: flex;
  flex-direction: column;
  gap: 12px;
  z-index: 10;
  width: 320px;
}

.wiki-graph-search {
  width: 100%;
  box-shadow: var(--td-shadow-1);
  border-radius: var(--app-radius-xs);
}

.graph-issues-badge {
  box-shadow: var(--td-shadow-1);
  opacity: 0.95;
}

:deep(.wiki-graph-drawer) {
  box-shadow: -4px 0 16px rgba(0, 0, 0, 0.08);
}

.graph-search-select {
  background: var(--td-bg-color-container) !important;
  opacity: 0.95;
}

.wiki-graph-canvas {
  width: 100%;
  height: 100%;
  min-height: 500px;
}

.wiki-graph-search-row {
  display: flex;
  align-items: center;
  gap: 8px;
  width: 100%;
}

.wiki-graph-search-row :deep(.t-popup__reference) {
  display: inline-flex;
}

.wiki-graph-search-row .wiki-graph-search {
  flex: 1;
  min-width: 0;
}

.wiki-graph-help-trigger {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 32px;
  height: 32px;
  flex-shrink: 0;
  background: transparent;
  border: none;
  color: var(--td-text-color-placeholder);
  font-size: var(--app-text-2xl);
  cursor: pointer;
  user-select: none;
  transition: color var(--app-motion-fast) ease;
}

.wiki-graph-help-trigger:hover {
  color: var(--td-brand-color);
}

.wiki-graph-legend {
  position: absolute;
  top: 16px;
  right: 16px;
  width: 256px;
  max-width: calc(100% - 32px);
  box-sizing: border-box;
  background: var(--td-bg-color-container);
  border: 1px solid var(--td-component-stroke);
  border-radius: var(--app-radius-sm);
  padding: 10px 12px;
  box-shadow: var(--td-shadow-1);
  display: flex;
  flex-direction: column;
  gap: 12px;
  z-index: 10;
  opacity: 0.95;
  transition: right var(--app-motion-slow) cubic-bezier(0.645, 0.045, 0.355, 1);
}

.wiki-graph-legend.legend-shifted {
  right: calc(480px + 16px);
}

.legend-items {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.legend-item {
  display: flex;
  align-items: center;
  gap: 8px;
  font-size: var(--app-text-xs);
  color: var(--td-text-color-secondary);

  &.clickable {
    cursor: pointer;
    transition: all var(--app-motion-fast);

    &:hover {
      color: var(--td-text-color-primary);
    }
  }

  &.disabled {
    color: var(--td-text-color-placeholder);
    text-decoration: line-through;
    opacity: 0.5;
  }
}

.legend-dot {
  width: 10px;
  height: 10px;
  border-radius: 50%;
  display: inline-block;
  flex-shrink: 0;
}

.legend-familiar-ring {
  width: 10px;
  height: 10px;
  border-radius: 50%;
  display: inline-block;
  flex-shrink: 0;
  box-sizing: border-box;
  border: 2px solid #0052d9;
  background: transparent;
}

.legend-divider {
  height: 1px;
  background: var(--td-component-stroke);
  margin: 0 -12px;
}

.legend-actions {
  display: flex;
  flex-direction: column;
  gap: 8px;
}

.legend-detail {
  display: flex;
  flex-direction: column;
  gap: 6px;
  width: 100%;
  min-width: 0;

  .legend-detail-label {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    font-size: var(--app-text-xs);
    line-height: 14px;
    color: var(--td-text-color-secondary);
  }

  .legend-detail-value {
    color: var(--td-text-color-primary);
    font-variant-numeric: tabular-nums;
  }

  .legend-detail-hint {
    font-size: var(--app-text-xs);
    line-height: 16px;
    color: var(--td-text-color-placeholder);
  }

  :deep(.t-slider) {
    width: 100%;
  }

  :deep(.t-slider__container) {
    margin-bottom: 24px;
  }

  :deep(.t-slider__mark-text) {
    font-size: var(--app-text-xs);
    color: var(--td-text-color-secondary);
  }
}

.legend-action {
  display: flex;
  align-items: center;
  gap: 6px;
  font-size: var(--app-text-xs);
  line-height: 14px;
  color: var(--td-text-color-secondary);
  cursor: pointer;
  user-select: none;
  transition: all var(--app-motion-fast);

  &:hover {
    color: var(--td-brand-color);

    .legend-action-icon {
      color: var(--td-brand-color);
    }
  }

  &.active {
    color: var(--td-brand-color);

    .legend-action-icon {
      color: var(--td-brand-color);
    }
  }
}

.wiki-graph-status-card {
  display: flex;
  flex-direction: column;
  gap: 4px;
  max-width: 100%;
  padding-top: 8px;
  border-top: 1px dashed var(--td-component-stroke);
  user-select: none;

  .status-card-header {
    display: flex;
    align-items: center;
    gap: 4px;
    font-size: var(--app-text-xs);
    line-height: 14px;
    color: var(--td-text-color-placeholder);

    .t-icon {
      font-size: var(--app-text-sm);
    }
  }

  .status-card-title {
    font-weight: 500;
  }

  .status-card-primary {
    font-size: var(--app-text-sm);
    line-height: 16px;
    color: var(--td-text-color-primary);
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .status-card-secondary {
    font-size: var(--app-text-xs);
    line-height: 14px;
    color: var(--td-text-color-secondary);
    overflow-wrap: anywhere;
  }
}

.wiki-drawer-neighbor-hint {
  font-size: var(--app-text-sm);
  line-height: 16px;
  color: var(--td-text-color-secondary);
  user-select: none;
}

.legend-action-icon {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 14px;
  height: 14px;
  flex-shrink: 0;
  font-size: var(--app-text-md);
  line-height: 1;
  color: var(--td-text-color-placeholder);
  transition: color var(--app-motion-fast);

  .t-icon {
    font-size: var(--app-text-md);
    line-height: 1;
  }
}

@keyframes node-active-pulse {
  0% {
    transform: scale(1);
    opacity: 0.8;
  }

  100% {
    transform: scale(1.6);
    opacity: 0;
  }
}

.node-active-ring {
  transform-origin: 0 0;
  animation: node-active-pulse 1.5s cubic-bezier(0.25, 0.46, 0.45, 0.94) infinite;
}
</style>
