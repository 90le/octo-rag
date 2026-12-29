import { computed, nextTick, ref, shallowRef, watch, type Ref } from 'vue'
import type { WikiGraphData, WikiGraphQueryParams, WikiPage } from '@/api/wiki'
import type { EntityGraphDetails, EntityGraphFilters } from './entityGraphSource'
import {
  collectEntityExpansion,
  entityFrontierInfo,
  entityMixedRelationColor,
  entityRelationColor,
  type EntityFrontierProbe,
} from './entityGraphExploration'
import {
  GRAPH_DETAIL_MAX,
  graphDetailLevelForSlug,
  graphDetailSlugs,
  type GraphCluster,
  type LayoutPlacement,
} from './wikiGraphLayout'

const GRAPH_OVERVIEW_LIMIT = 500
const GRAPH_EGO_LIMIT = 500
const GRAPH_EGO_DEFAULT_DEPTH = 1
const BLOOM_MAX_NODES = 1500
const GROW_FRONTIER_CONCURRENCY = 6
const GRAPH_SYSTEM_PAGE_TYPES = new Set(['index'])

export interface WikiGraphDataDeps {
  getKbId: () => string
  getGraphSource: () => 'wiki' | 'entities' | undefined
  getRouteQuerySlug: () => unknown
  t: (key: string, params?: Record<string, unknown>) => string
  api: {
    getWikiGraph: (kbId: string, params: WikiGraphQueryParams) => Promise<any>
    getWikiPage: (kbId: string, slug: string) => Promise<any>
    searchWikiPages: (kbId: string, query: string, limit?: number) => Promise<any>
  }
  entitySource: {
    getEntityGraph: (kbId: string, options: WikiGraphQueryParams, filters: EntityGraphFilters) => Promise<WikiGraphData>
    getEntityGraphDetails: (kbId: string, slug: string, related?: string, filters?: EntityGraphFilters) => Promise<EntityGraphDetails | null>
    probeEntityFrontier: (kbId: string, keys: string[], filters: EntityGraphFilters, signal: AbortSignal) => Promise<WikiGraphData>
    searchGraphEntities: (kbId: string, query: string, limit: number, sourceDoc?: string) => Promise<{ label: string; value: string }[]>
  }
  renderMarkdown: (content: string) => string
  hydrateBody: (el: HTMLElement | null) => Promise<void>
  getTypeLabel: (type: string) => string
  openImagePreview: (url: string) => void
  forceGraph: {
    renderGraph: (opts?: { preserveLayout?: boolean }) => void
    findGraphNode: (slug: string) => { x: number; y: number } | undefined
    centerViewportOnNode: (node: { x: number; y: number }) => void
    highlightSelectedNode: (slug: string) => void
    updateEntityFrontierElements: (keys: Set<string>) => void
  }
  graphRef: Ref<HTMLElement | null>
  graphData: Ref<WikiGraphData | null>
  graphReady: Ref<boolean>
  graphMode: Ref<'overview' | 'ego'>
  graphCenter: Ref<string>
  graphDetailLevel: Ref<number>
  graphDetailClusters: Ref<GraphCluster[]>
  graphDetailPlacements: Ref<Map<string, LayoutPlacement>>
  showArrows: Ref<boolean>
  showUnlinkedNodes: Ref<boolean>
  graphFocusGroup: Ref<{ key: string; name: string } | null>
  graphGroups: Ref<{ key: string; name: string; count: number }[]>
  graphDrawerVisible: Ref<boolean>
  graphHighlightSlug: Ref<string | null>
  graphSelectedSlug: Ref<string | null>
}

export function entityTypesByPair(edges: WikiGraphData['edges']) {
  const byPair = new Map<string, Set<string>>()
  for (const edge of edges) {
    const key = [edge.source, edge.target].sort().join('↔')
    const types = byPair.get(key) ?? new Set<string>()
    for (const relation of edge.relations ?? []) types.add(relation.type)
    byPair.set(key, types)
  }
  return byPair
}

export function useWikiGraphData(deps: WikiGraphDataDeps) {
  const {
    getKbId,
    getGraphSource,
    getRouteQuerySlug,
    t,
    api,
    entitySource,
    renderMarkdown,
    hydrateBody,
    getTypeLabel,
    openImagePreview,
    forceGraph,
    graphData,
    graphReady,
    graphMode,
    graphCenter,
    graphDetailLevel,
    graphDetailClusters,
    graphDetailPlacements,
    showUnlinkedNodes,
    graphDrawerVisible,
    graphHighlightSlug,
    graphSelectedSlug,
  } = deps

  const entityGraph = computed(() => getGraphSource() === 'entities')
  const entityFilters = ref<EntityGraphFilters>({})
  const entityRelationTypes = ref(new Set<string>())
  const entityDocuments = ref(new Map<string, string>())
  const entityProbes = ref(new Map<string, EntityFrontierProbe>())
  const entityChecking = ref(false)
  let entityProbeAbort: AbortController | undefined

  const entityRelationOptions = computed(() => [...entityRelationTypes.value].sort((a, b) => a.localeCompare(b)))
  const entityDocumentOptions = computed(() => [...entityDocuments.value].map(([value, label]) => ({ value, label }))
    .sort((a, b) => a.label.localeCompare(b.label)))
  const entityDetails = ref<EntityGraphDetails | null>(null)
  const entityRelated = ref<WikiGraphData | null>(null)
  const entityRelatedLoading = ref(false)
  const entityDetailLoading = ref(false)
  const entityDetailNode = ref('')
  let graphDrawerRequest = 0

  const entityHasMixedEdges = computed(() => entityGraph.value &&
    [...entityTypesByPair(graphData.value?.edges ?? []).values()].some(types => types.size > 1))

  const entityDrawerPeers = computed(() => {
    const key = entityDetailNode.value
    const graph = entityRelated.value
    if (!key || !graph) return []
    const titles = new Map(graph.nodes.map(node => [node.slug, node.title]))
    return graph.edges.flatMap(edge => {
      const incoming = edge.target === key
      if (!incoming && edge.source !== key) return []
      const slug = incoming ? edge.source : edge.target
      return (edge.relations ?? []).map(r => ({ ...r, slug, title: titles.get(slug) || '', incoming }))
    }).slice(0, 60)
  })

  const entityFrontier = computed(() => entityGraph.value && graphData.value?.meta.mode === 'ego'
    ? entityFrontierInfo(graphData.value, entityProbes.value)
    : { expandable: new Set<string>(), unknown: 0 })

  const graphSearchValue = ref('')
  const drawerBodyRef = ref<HTMLElement | null>(null)
  const graphLoading = ref(false)
  const graphError = ref(false)

  const graphControlsVisible = computed(() => graphReady.value || (graphData.value !== null &&
    (entityGraph.value || !graphLoading.value)) || (entityGraph.value &&
    (graphError.value || !!(entityFilters.value.source_document || entityFilters.value.relation_type))))

  const graphUnlinkedSlugs = computed(() => {
    const data = graphData.value
    const endpoints = new Set((data?.edges ?? []).flatMap(e => [e.source, e.target]))
    return new Set((data?.nodes ?? []).filter(n => n.link_count === 0 && !endpoints.has(n.slug)).map(n => n.slug))
  })

  function toggleUnlinkedNodes() {
    showUnlinkedNodes.value = !showUnlinkedNodes.value
    if (showUnlinkedNodes.value && graphMode.value === 'overview' && graphDetailLevel.value < GRAPH_DETAIL_MAX) {
      graphDetailLevel.value = GRAPH_DETAIL_MAX
      return
    }
    if (!showUnlinkedNodes.value && graphSelectedSlug.value && graphUnlinkedSlugs.value.has(graphSelectedSlug.value)) {
      graphSelectedSlug.value = null
      graphHighlightSlug.value = null
      graphDrawerVisible.value = false
    }
    forceGraph.renderGraph()
  }

  const graphFilterTypes = ref<Set<string>>(new Set(['summary', 'entity', 'concept', 'synthesis', 'comparison', 'index']))
  let graphViewRequest = 0
  let graphSelectSeq = 0

  const graphDetailMarks = computed<Record<number, string>>(() => ({
    0: t('knowledgeEditor.wikiBrowser.graphDetailOverview'),
    1: t('knowledgeEditor.wikiBrowser.graphDetailOneHop'),
    2: t('knowledgeEditor.wikiBrowser.graphDetailTwoHops'),
    [GRAPH_DETAIL_MAX]: t('knowledgeEditor.wikiBrowser.graphDetailAll'),
  }))
  const graphDetailLabel = computed(() => graphDetailMarks.value[graphDetailLevel.value])

  const graphDrawerPage = ref<WikiPage | null>(null)

  const graphDrawerContent = computed(() => {
    if (!graphDrawerPage.value) return ''
    return renderMarkdown(graphDrawerPage.value.content)
  })

  const graphDrawerNeighborStatus = computed(() => {
    const page = graphDrawerPage.value
    if (!page) return null
    const data = graphData.value
    if (!data) return null
    const node = data.nodes.find(n => n.slug === page.slug)
    if (!node) return null
    const neighbors = new Set<string>()
    for (const e of data.edges) {
      if (e.source === page.slug) neighbors.add(e.target)
      else if (e.target === page.slug) neighbors.add(e.source)
    }
    const visible = neighbors.size
    const total = node.link_count || 0
    const hidden = Math.max(0, total - visible)
    const isEgoCenter = data.meta?.mode === 'ego' && data.meta.center === page.slug
    const isOverview = data.meta?.mode === 'overview'
    return {
      visible,
      total,
      hidden,
      isEgoCenter,
      isOverview,
      fullyExplored: total === 0 || visible >= total || isEgoCenter,
    }
  })

  const graphDrawerNeighborHint = computed(() => {
    const status = graphDrawerNeighborStatus.value
    if (!status) return ''
    if (status.total === 0) {
      return t('knowledgeEditor.wikiBrowser.neighborsNone')
    }
    if (status.visible >= status.total) {
      return t('knowledgeEditor.wikiBrowser.neighborsAllShown', { total: status.total })
    }
    if (status.isEgoCenter) {
      return t('knowledgeEditor.wikiBrowser.neighborsCenterUnreachable', {
        visible: status.visible,
        total: status.total,
        hidden: status.hidden,
      })
    }
    if (status.isOverview) {
      return t('knowledgeEditor.wikiBrowser.neighborsOverviewHidden', {
        visible: status.visible,
        total: status.total,
        hidden: status.hidden,
      })
    }
    return t('knowledgeEditor.wikiBrowser.neighborsProgress', {
      visible: status.visible,
      total: status.total,
      hidden: status.hidden,
    })
  })

  const graphDrawerCanBloom = computed(() => {
    const status = graphDrawerNeighborStatus.value
    if (!status) return true
    if (status.isEgoCenter) return false
    return status.hidden > 0
  })

  function isFrontierCandidate(
    node: { slug: string; page_type: string; link_count: number },
    centerSlug: string,
    visibleDegree: number,
  ): boolean {
    if (node.slug === centerSlug) return false
    if (GRAPH_SYSTEM_PAGE_TYPES.has(node.page_type)) return false
    return (node.link_count || 0) > visibleDegree
  }

  const graphFrontierCount = computed(() => {
    if (entityGraph.value) return entityFrontier.value.expandable.size
    const data = graphData.value
    if (!data || data.meta?.mode !== 'ego') return 0
    const visibleDegree = new Map<string, number>()
    for (const e of data.edges) {
      visibleDegree.set(e.source, (visibleDegree.get(e.source) ?? 0) + 1)
      visibleDegree.set(e.target, (visibleDegree.get(e.target) ?? 0) + 1)
    }
    let count = 0
    const centerSlug = data.meta?.center || ''
    for (const n of data.nodes) {
      if (isFrontierCandidate(n, centerSlug, visibleDegree.get(n.slug) ?? 0)) {
        count += 1
      }
    }
    return count
  })

  const graphFamiliarCount = computed(() => graphData.value?.meta?.familiar_count || 0)

  const graphHelpRows = computed(() => [
    { action: t('knowledgeEditor.wikiBrowser.helpClickAction'), desc: t('knowledgeEditor.wikiBrowser.helpClickDesc') },
    { action: t('knowledgeEditor.wikiBrowser.helpDblClickAction'), desc: t('knowledgeEditor.wikiBrowser.helpDblClickDesc') },
    { action: t('knowledgeEditor.wikiBrowser.helpShiftClickAction'), desc: t('knowledgeEditor.wikiBrowser.helpShiftClickDesc') },
    { action: t('knowledgeEditor.wikiBrowser.helpHoverPlusAction'), desc: t('knowledgeEditor.wikiBrowser.helpHoverPlusDesc') },
    { action: t('knowledgeEditor.wikiBrowser.helpDragAction'), desc: t('knowledgeEditor.wikiBrowser.helpDragDesc') },
    { action: t('knowledgeEditor.wikiBrowser.helpPanAction'), desc: t('knowledgeEditor.wikiBrowser.helpPanDesc') },
    { action: t('knowledgeEditor.wikiBrowser.helpZoomAction'), desc: t('knowledgeEditor.wikiBrowser.helpZoomDesc') },
  ])

  const graphStatusCard = computed((): { icon: string; title: string; primary: string; secondary: string } | null => {
    const data = graphData.value
    if (!data?.meta) return null
    const meta = data.meta
    if (meta.mode === 'ego' && meta.center) {
      const centerNode = data.nodes.find(n => n.slug === meta.center)
      const centerTitle = centerNode?.title || meta.center
      const typeLabel = centerNode ? getTypeLabel(centerNode.page_type) : ''
      const relatedCount = Math.max(0, meta.returned - 1)
      const secondaryParts: string[] = []
      if (typeLabel) secondaryParts.push(typeLabel)
      secondaryParts.push(t('knowledgeEditor.wikiBrowser.cardRelatedNodes', { count: relatedCount }))
      return {
        icon: 'focus',
        title: t('knowledgeEditor.wikiBrowser.cardEgoTitle'),
        primary: centerTitle,
        secondary: secondaryParts.join(' · '),
      }
    }
    if (meta.mode === 'overview') {
      if (graphDetailLevel.value < GRAPH_DETAIL_MAX) {
        return {
          icon: 'chart-bubble',
          title: t('knowledgeEditor.wikiBrowser.cardOverviewTitle'),
          primary: t('knowledgeEditor.wikiBrowser.cardOverviewPrimary', {
            returned: graphDetailSlugs(
              graphDetailClusters.value,
              graphDetailPlacements.value,
              graphDetailLevel.value,
            ).size,
            total: meta.total,
          }),
          secondary: t('knowledgeEditor.wikiBrowser.cardOverviewDetailHint'),
        }
      }
      const hiddenCount = showUnlinkedNodes.value ? 0 : graphUnlinkedSlugs.value.size
      const secondary = hiddenCount > 0
        ? t('knowledgeEditor.wikiBrowser.unlinkedHidden', { count: hiddenCount })
        : entityGraph.value && meta.truncated
        ? t('knowledgeEditor.wikiBrowser.entityGraphPartial')
        : meta.truncated
        ? t('knowledgeEditor.wikiBrowser.cardOverviewHintTruncated')
        : t('knowledgeEditor.wikiBrowser.cardOverviewHintFull')
      return {
        icon: 'chart-bubble',
        title: t('knowledgeEditor.wikiBrowser.cardOverviewTitle'),
        primary: entityGraph.value ? t('knowledgeEditor.wikiBrowser.entityGraphCount', { count: data.nodes.length - hiddenCount }) : t('knowledgeEditor.wikiBrowser.cardOverviewPrimary', {
          returned: data.nodes.length - hiddenCount,
          total: meta.total,
        }),
        secondary,
      }
    }
    return null
  })

  watch(graphDrawerContent, async () => {
    await nextTick()
    if (drawerBodyRef.value) {
      await hydrateBody(drawerBodyRef.value)
    }
  })

  async function openGraphDrawer(slug: string) {
    if (entityGraph.value) return openEntityDrawer(slug)
    try {
      const res = await api.getWikiPage(getKbId(), slug)
      graphDrawerPage.value = (res as any).data || (res as any)
      graphDrawerVisible.value = true
    } catch (e) {
      console.error(`Failed to load page ${slug}:`, e)
    }
  }

  async function openEntityDrawer(slug: string, related?: string) {
    const request = ++graphDrawerRequest
    entityDetails.value = null
    entityRelated.value = null
    entityRelatedLoading.value = !related
    entityDetailNode.value = related ? '' : slug
    entityDetailLoading.value = true
    graphDrawerVisible.value = true
    if (!related) {
      void entitySource.getEntityGraph(getKbId(), { center: slug, limit: 60 }, entityFilters.value)
        .then(data => { if (request === graphDrawerRequest) entityRelated.value = data })
        .catch(() => {})
        .finally(() => { if (request === graphDrawerRequest) entityRelatedLoading.value = false })
    }
    try {
      const data = await entitySource.getEntityGraphDetails(getKbId(), slug, related, entityFilters.value)
      if (request === graphDrawerRequest) entityDetails.value = data
    } catch (e) {
      console.error('Failed to load entity graph details:', e)
    } finally {
      if (request === graphDrawerRequest) entityDetailLoading.value = false
    }
  }

  function handleGraphDrawerClick(e: MouseEvent) {
    const target = e.target as HTMLElement
    if (target.classList.contains('wiki-content-link')) {
      e.preventDefault()
      const slug = target.getAttribute('data-slug')
      if (slug) handleGraphSearchSelect(slug)
    } else if (target.tagName.toLowerCase() === 'img') {
      e.preventDefault()
      const url = target.getAttribute('src') || ''
      if (url) openImagePreview(url)
    }
  }

  function graphFilterTypesToArray(): string[] | undefined {
    const all = ['summary', 'entity', 'concept', 'synthesis', 'comparison', 'index']
    if (all.every(tp => graphFilterTypes.value.has(tp))) {
      return undefined
    }
    return Array.from(graphFilterTypes.value)
  }

  function graphFilterSelectsNothing(): boolean {
    return graphFilterTypes.value.size === 0
  }

  async function fetchGraph(options: WikiGraphQueryParams): Promise<WikiGraphData> {
    if (entityGraph.value) return entitySource.getEntityGraph(getKbId(), options, entityFilters.value)
    const res = await api.getWikiGraph(getKbId(), options)
    return (res as any).data || (res as any)
  }

  function collectEntityFacets(data: WikiGraphData) {
    if (!entityGraph.value) return
    for (const node of data.nodes) {
      if (node.document_id && node.document_title) entityDocuments.value.set(node.document_id, node.document_title)
    }
    for (const edge of data.edges) {
      for (const relation of edge.relations ?? []) entityRelationTypes.value.add(relation.type)
    }
  }

  function resetEntityFrontier() {
    entityProbeAbort?.abort()
    entityProbes.value = new Map()
    entityChecking.value = false
  }

  async function checkEntityFrontier() {
    const graph = graphData.value
    if (!entityGraph.value || !graph || graph.meta.mode !== 'ego') return
    entityProbeAbort?.abort()
    if (typeof AbortController === 'undefined') return
    const abort = new AbortController()
    entityProbeAbort = abort
    const keys = graph.nodes.map(n => n.slug)
      .filter(key => key !== graph.meta.center && !entityProbes.value.has(key))
    if (!keys.length) {
      entityChecking.value = false
      return
    }
    entityChecking.value = true
    const filters = entityFilters.value
    let offset = 0
    async function worker() {
      while (!abort.signal.aborted && offset < keys.length) {
        const start = offset
        offset += 24
        const batch = keys.slice(start, offset)
        try {
          const result = await entitySource.probeEntityFrontier(getKbId(), batch, filters, abort.signal)
          if (abort.signal.aborted) return
          collectEntityFacets(result)
          const probe = { graph: result, complete: !result.meta.truncated }
          for (const key of batch) entityProbes.value.set(key, probe)
        } catch {
          // ignore
        }
      }
    }
    await Promise.all([worker(), worker()])
    if (entityProbeAbort === abort) entityChecking.value = false
  }

  function changeEntityFilter(field: keyof EntityGraphFilters, value: unknown) {
    graphSelectSeq++
    entityFilters.value = { ...entityFilters.value, [field]: typeof value === 'string' && value ? value : undefined }
    handleGraphRemoteSearch('')
    graphSearchDefaultOptions.value = []
    graphDrawerRequest++
    graphDrawerVisible.value = false
    graphSelectedSlug.value = null
    graphHighlightSlug.value = null
    const source = entityFilters.value.source_document
    const center = graphData.value?.nodes.find(n => n.slug === graphCenter.value)
    if (graphMode.value === 'ego' && center && (!source || center.document_id === source)) {
      void loadEgoGraph(center.slug)
    } else {
      void loadGraph()
    }
  }

  async function toggleGraphFilterType(type: string) {
    const newSet = new Set(graphFilterTypes.value)
    if (newSet.has(type)) {
      newSet.delete(type)
    } else {
      newSet.add(type)
    }
    graphFilterTypes.value = newSet

    graphHighlightSlug.value = null
    if (graphSelectedSlug.value && !newSet.has(
      graphData.value?.nodes.find(n => n.slug === graphSelectedSlug.value)?.page_type || '',
    )) {
      graphSelectedSlug.value = null
      graphDrawerVisible.value = false
    }

    if (graphMode.value === 'ego' && graphCenter.value) {
      await loadEgoGraph(graphCenter.value)
    } else {
      await loadGraph()
    }
  }

  const bloomGenerations = new Map<string, number>()
  let bloomCurrentGeneration = 0

  function resetBloomGenerations(nodes: { slug: string }[] | undefined) {
    bloomGenerations.clear()
    bloomCurrentGeneration = 0
    if (!nodes) return
    for (const n of nodes) {
      bloomGenerations.set(n.slug, 0)
    }
  }

  function mergeGraphData(
    base: WikiGraphData,
    incoming: WikiGraphData,
    gen: number,
  ): WikiGraphData {
    const nodeBySlug = new Map<string, WikiGraphData['nodes'][number]>()
    for (const n of base.nodes) nodeBySlug.set(n.slug, n)
    for (const n of incoming.nodes) {
      const existing = nodeBySlug.get(n.slug)
      if (!existing) {
        nodeBySlug.set(n.slug, n)
        bloomGenerations.set(n.slug, gen)
      } else if (n.familiar) {
        existing.familiar = true
      }
    }
    const edgeKey = (e: { source: string; target: string }) => `${e.source}→${e.target}`
    const byPair = new Map<string, WikiGraphData['edges'][number]>()
    for (const e of [...base.edges, ...incoming.edges]) {
      const k = edgeKey(e)
      const previous = byPair.get(k)
      if (!previous) byPair.set(k, e)
      else if (e.relations?.length) {
        const byID = new Map([...(previous.relations ?? []), ...e.relations].map(r => [r.id, r]))
        byPair.set(k, { ...previous, relations: [...byID.values()] })
      }
    }
    const nodes = Array.from(nodeBySlug.values())
    const familiarCount = nodes.filter((n) => n.familiar).length
    return {
      nodes,
      edges: [...byPair.values()],
      meta: {
        ...incoming.meta,
        returned: nodes.length,
        familiar_count: familiarCount || undefined,
      },
    }
  }

  function evictBloomOverflow(data: WikiGraphData, protect: Set<string>) {
    if (data.nodes.length <= BLOOM_MAX_NODES) return

    const byGen = new Map<number, string[]>()
    for (const n of data.nodes) {
      const g = bloomGenerations.get(n.slug) ?? 0
      if (g === 0) continue
      if (protect.has(n.slug)) continue
      if (!byGen.has(g)) byGen.set(g, [])
      byGen.get(g)!.push(n.slug)
    }
    const gens = Array.from(byGen.keys()).sort((a, b) => a - b)

    const toRemove = new Set<string>()
    let remaining = data.nodes.length
    for (const g of gens) {
      if (remaining <= BLOOM_MAX_NODES) break
      for (const slug of byGen.get(g)!) {
        if (remaining <= BLOOM_MAX_NODES) break
        toRemove.add(slug)
        remaining -= 1
      }
    }
    if (toRemove.size === 0) return

    data.nodes = data.nodes.filter(n => !toRemove.has(n.slug))
    data.edges = data.edges.filter(e => !toRemove.has(e.source) && !toRemove.has(e.target))
    for (const slug of toRemove) bloomGenerations.delete(slug)
  }

  async function loadGraph() {
    graphSelectSeq++
    const request = ++graphViewRequest
    graphLoading.value = true
    graphReady.value = false
    graphError.value = false
    graphMode.value = 'overview'
    graphCenter.value = ''
    resetEntityFrontier()
    if (graphFilterSelectsNothing()) {
      graphData.value = { nodes: [], edges: [], meta: { mode: 'overview', total: 0, returned: 0, truncated: false } }
      await nextTick()
      forceGraph.renderGraph()
      graphLoading.value = false
      return
    }
    try {
      const data = await fetchGraph({
        mode: 'overview',
        limit: GRAPH_OVERVIEW_LIMIT,
        types: graphFilterTypesToArray(),
      })
      if (request !== graphViewRequest) return
      graphData.value = data
      collectEntityFacets(data)
      setGraphSearchDefaultFromNodes(graphData.value?.nodes)
      resetBloomGenerations(graphData.value?.nodes)
      await nextTick()
      forceGraph.renderGraph()
      const querySlug = getRouteQuerySlug()
      if (!entityGraph.value && querySlug && typeof querySlug === 'string') {
        graphSelectedSlug.value = null
        setTimeout(() => {
          handleGraphSearchSelect(querySlug)
        }, 300)
      }
    } catch (e) {
      if (request !== graphViewRequest) return
      graphError.value = true
      graphData.value = null
      forceGraph.renderGraph()
      console.error('Failed to load graph:', e)
    } finally {
      if (request === graphViewRequest) graphLoading.value = false
    }
  }

  async function loadEgoGraph(slug: string, depth = GRAPH_EGO_DEFAULT_DEPTH) {
    if (!slug) return
    const request = ++graphViewRequest
    resetEntityFrontier()
    showUnlinkedNodes.value = true
    graphLoading.value = true
    graphReady.value = false
    graphError.value = false
    if (graphFilterSelectsNothing()) {
      graphData.value = { nodes: [], edges: [], meta: { mode: 'ego', total: 0, returned: 0, truncated: false, center: slug, depth } }
      graphMode.value = 'ego'
      graphCenter.value = slug
      resetBloomGenerations(graphData.value.nodes)
      await nextTick()
      forceGraph.renderGraph()
      graphLoading.value = false
      return
    }
    try {
      const data = await fetchGraph({
        mode: 'ego',
        center: slug,
        depth,
        limit: GRAPH_EGO_LIMIT,
        types: graphFilterTypesToArray(),
      })
      if (request !== graphViewRequest) return
      graphData.value = data
      collectEntityFacets(data)
      graphMode.value = 'ego'
      graphCenter.value = slug
      if (entityGraph.value && !graphSearchDefaultOptions.value.length) setGraphSearchDefaultFromNodes(data.nodes)
      resetBloomGenerations(graphData.value?.nodes)
      graphSelectedSlug.value = slug
      graphHighlightSlug.value = null
      await nextTick()
      forceGraph.renderGraph()
    } catch (e) {
      if (request !== graphViewRequest) return
      if (entityGraph.value && !graphData.value) graphError.value = true
      console.error(`Failed to load ego graph for ${slug}:`, e)
      await nextTick()
      forceGraph.renderGraph()
    } finally {
      if (request === graphViewRequest) graphLoading.value = false
    }
  }

  async function expandEntityAnchors(keys: string[]) {
    const base = graphData.value
    if (!base || graphLoading.value) return
    const anchors = keys.filter(key => entityFrontier.value.expandable.has(key)).slice(0, 24)
    if (!anchors.length) return
    const incoming = collectEntityExpansion(base, entityProbes.value, anchors)
    if (!incoming.edges.length) return
    const merged = mergeGraphData(base, incoming, ++bloomCurrentGeneration)
    evictBloomOverflow(merged, new Set([graphCenter.value, graphSelectedSlug.value || '', ...anchors]))
    graphData.value = merged
    const applied = graphData.value
    await nextTick()
    if (graphData.value === applied) forceGraph.renderGraph({ preserveLayout: true })
  }

  async function loadBloomNeighbors(anchorSlug: string, depth = GRAPH_EGO_DEFAULT_DEPTH) {
    if (!anchorSlug) return
    if (!graphData.value) return
    if (graphMode.value !== 'ego') {
      await loadEgoGraph(anchorSlug, depth)
      return
    }
    if (entityGraph.value) return expandEntityAnchors([anchorSlug])
    const request = graphViewRequest
    graphLoading.value = true
    try {
      const incoming = await fetchGraph({
        mode: 'ego',
        center: anchorSlug,
        depth,
        limit: GRAPH_EGO_LIMIT,
        types: graphFilterTypesToArray(),
      })
      if (request !== graphViewRequest || !incoming || !Array.isArray(incoming.nodes)) return

      bloomCurrentGeneration += 1
      const merged = mergeGraphData(graphData.value, incoming, bloomCurrentGeneration)
      const protect = new Set<string>([
        graphCenter.value,
        anchorSlug,
        graphSelectedSlug.value || '',
      ].filter(Boolean))
      evictBloomOverflow(merged, protect)

      graphData.value = merged
      await nextTick()
      forceGraph.renderGraph({ preserveLayout: true })
    } catch (e) {
      console.error(`Failed to bloom neighbors for ${anchorSlug}:`, e)
    } finally {
      if (request === graphViewRequest) graphLoading.value = false
    }
  }

  async function growFrontier() {
    if (!graphData.value) return
    if (graphMode.value !== 'ego') return
    if (entityGraph.value) return expandEntityAnchors([...entityFrontier.value.expandable])
    if (graphFilterSelectsNothing()) return
    const request = graphViewRequest

    const visibleDegree = new Map<string, number>()
    for (const e of graphData.value.edges) {
      visibleDegree.set(e.source, (visibleDegree.get(e.source) ?? 0) + 1)
      visibleDegree.set(e.target, (visibleDegree.get(e.target) ?? 0) + 1)
    }
    const frontier: string[] = []
    for (const n of graphData.value.nodes) {
      if (isFrontierCandidate(n, graphCenter.value, visibleDegree.get(n.slug) ?? 0)) {
        frontier.push(n.slug)
      }
    }
    if (frontier.length === 0) return

    graphLoading.value = true
    try {
      const responses: WikiGraphData[] = []
      let cursor = 0
      async function worker() {
        while (request === graphViewRequest && cursor < frontier.length) {
          const idx = cursor++
          const slug = frontier[idx]
          try {
            const data = await fetchGraph({
              mode: 'ego',
              center: slug,
              depth: GRAPH_EGO_DEFAULT_DEPTH,
              limit: GRAPH_EGO_LIMIT,
              types: graphFilterTypesToArray(),
            })
            if (request === graphViewRequest && data?.nodes) {
              responses.push(data)
            }
          } catch (e) {
            console.error(`growFrontier: ego fetch failed for ${slug}:`, e)
          }
        }
      }
      const workers: Promise<void>[] = []
      const workerCount = Math.min(GROW_FRONTIER_CONCURRENCY, frontier.length)
      for (let i = 0; i < workerCount; i++) workers.push(worker())
      await Promise.all(workers)

      if (request !== graphViewRequest || responses.length === 0) return

      bloomCurrentGeneration += 1
      const gen = bloomCurrentGeneration
      let merged = graphData.value
      for (const incoming of responses) {
        merged = mergeGraphData(merged, incoming, gen)
      }
      const protect = new Set<string>([
        graphCenter.value,
        graphSelectedSlug.value || '',
      ].filter(Boolean))
      evictBloomOverflow(merged, protect)

      graphData.value = merged
      await nextTick()
      forceGraph.renderGraph({ preserveLayout: true })
    } finally {
      if (request === graphViewRequest) graphLoading.value = false
    }
  }

  // Search
  const graphSearchOptions = ref<{ label: string; value: string }[]>([])
  const graphSearchKeyword = ref('')
  const graphSearchLoading = ref(false)
  let graphSearchDebounce: ReturnType<typeof setTimeout> | null = null
  let graphSearchSeq = 0

  const graphSearchDefaultOptions = ref<{ label: string; value: string }[]>([])

  const graphSearchEffectiveOptions = computed(() => {
    return graphSearchKeyword.value
      ? graphSearchOptions.value
      : graphSearchDefaultOptions.value
  })

  function setGraphSearchDefaultFromNodes(nodes: WikiGraphData['nodes'] | undefined) {
    if (!nodes) return
    graphSearchDefaultOptions.value = nodes.map(n => ({ label: n.search_label || n.title, value: n.slug }))
  }

  async function graphSuggestions(query: string, limit: number) {
    if (entityGraph.value) return entitySource.searchGraphEntities(getKbId(), query, limit, entityFilters.value.source_document)
    const res = await api.searchWikiPages(getKbId(), query, limit)
    const list: WikiPage[] = (res as any)?.data?.pages || (res as any)?.pages || []
    return list.map(p => ({ label: p.title, value: p.slug }))
  }

  async function handleGraphRemoteSearch(keyword: string) {
    const q = (keyword || '').trim()
    const seq = ++graphSearchSeq
    graphSearchKeyword.value = q
    graphSearchOptions.value = []
    if (graphSearchDebounce) {
      clearTimeout(graphSearchDebounce)
      graphSearchDebounce = null
    }
    if (!q) {
      graphSearchOptions.value = []
      graphSearchLoading.value = false
      return
    }
    graphSearchLoading.value = true
    graphSearchDebounce = setTimeout(async () => {
      try {
        const options = await graphSuggestions(q, 20)
        if (seq !== graphSearchSeq) return
        graphSearchOptions.value = options
      } catch (e) {
        if (seq !== graphSearchSeq) return
        console.error('Wiki search failed:', e)
        graphSearchOptions.value = []
      } finally {
        if (seq === graphSearchSeq) graphSearchLoading.value = false
      }
    }, 200)
  }

  async function handleGraphSearchSelect(value: string) {
    const selectSeq = ++graphSelectSeq
    if (!value) return
    const revealUnlinked = !showUnlinkedNodes.value && graphUnlinkedSlugs.value.has(value)
    if (revealUnlinked) showUnlinkedNodes.value = true

    if (graphMode.value === 'overview') {
      const placements = graphDetailPlacements.value
      const needed = placements.has(value)
        ? graphDetailLevelForSlug(graphDetailClusters.value, placements, value)
        : revealUnlinked ? GRAPH_DETAIL_MAX : null
      if (needed !== null && needed > graphDetailLevel.value) {
        graphDetailLevel.value = needed
      } else if (revealUnlinked) {
        forceGraph.renderGraph()
      }
    } else if (revealUnlinked) {
      forceGraph.renderGraph()
    }

    let node = forceGraph.findGraphNode(value)
    if (!node) {
      await loadEgoGraph(value)
      if (selectSeq !== graphSelectSeq) return
      node = forceGraph.findGraphNode(value)
      if (!node) {
        openGraphDrawer(value)
        setTimeout(() => { graphSearchValue.value = '' }, 300)
        return
      }
    } else {
      // Cancel any in-flight overview/ego request so it cannot overwrite the
      // canvas after selecting a node that is already visible.
      graphViewRequest++
      graphLoading.value = false
    }

    forceGraph.centerViewportOnNode(node)

    graphSelectedSlug.value = value
    graphHighlightSlug.value = value
    forceGraph.highlightSelectedNode(value)

    openGraphDrawer(value)

    setTimeout(() => { graphSearchValue.value = '' }, 300)
  }

  async function handleGraphSearchEnter(context: { inputValue: string }) {
    const value = context.inputValue?.trim()
    if (!value) return

    const match = graphSearchKeyword.value === value ? graphSearchOptions.value[0] : undefined
    if (match) {
      handleGraphSearchSelect(match.value)
      return
    }

    try {
      const seq = graphSearchSeq
      const [first] = await graphSuggestions(value, 1)
      if (first && seq === graphSearchSeq) handleGraphSearchSelect(first.value)
    } catch (e) {
      console.error('Wiki search failed on enter:', e)
    }
  }

  watch(graphDetailLevel, () => {
    if (graphMode.value !== 'overview') return
    forceGraph.renderGraph({ preserveLayout: true })
  }, { flush: 'sync' })

  watch(graphData, () => { void checkEntityFrontier() })
  watch(() => entityFrontier.value.expandable, keys => {
    if (!entityGraph.value) return
    forceGraph.updateEntityFrontierElements(keys)
  })

  function cleanupGraphData() {
    graphSelectSeq++
    resetEntityFrontier()
    graphSearchSeq++
    graphDrawerRequest++
    graphViewRequest++
    if (graphSearchDebounce) {
      clearTimeout(graphSearchDebounce)
      graphSearchDebounce = null
    }
  }

  return {
    entityGraph,
    entityFilters,
    entityRelationOptions,
    entityDocumentOptions,
    entityDetails,
    entityRelated,
    entityRelatedLoading,
    entityDetailLoading,
    entityDetailNode,
    entityHasMixedEdges,
    entityDrawerPeers,
    entityFrontier,
    entityChecking,
    entityRelationColor,
    entityMixedRelationColor,
    graphLoading,
    graphError,
    graphControlsVisible,
    graphUnlinkedSlugs,
    graphFilterTypes,
    graphDetailMarks,
    graphDetailLabel,
    graphDrawerPage,
    graphDrawerContent,
    graphDrawerNeighborHint,
    graphDrawerCanBloom,
    graphFrontierCount,
    graphFamiliarCount,
    graphHelpRows,
    graphStatusCard,
    graphSearchValue,
    graphSearchLoading,
    graphSearchEffectiveOptions,
    drawerBodyRef,
    GRAPH_DETAIL_MAX,
    loadGraph,
    loadEgoGraph,
    loadBloomNeighbors,
    growFrontier,
    toggleGraphFilterType,
    toggleUnlinkedNodes,
    changeEntityFilter,
    openGraphDrawer,
    openEntityDrawer,
    handleGraphDrawerClick,
    handleGraphRemoteSearch,
    handleGraphSearchSelect,
    handleGraphSearchEnter,
    cleanupGraphData,
  }
}
