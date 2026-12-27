import type { ComputedRef, Ref } from 'vue'
import type { WikiGraphData } from '@/api/wiki'
import type { EntityFrontierProbe } from './entityGraphExploration'
import {
  buildGraphLayout,
  GRAPH_DETAIL_MAX,
  graphClusterOutline,
  graphDetailSlugs,
  graphLandmarkTitle,
  graphNodeRadius,
  graphPointBounds,
  initialGraphViewport,
  stepGraphLayout,
  visibleGraphLabels,
  type GraphBounds,
  type GraphCluster,
  type LayoutPlacement,
} from './wikiGraphLayout'

export interface GNode {
  x: number
  y: number
  vx: number
  vy: number
  slug: string
  title: string
  type: string
  linkCount: number
  pinned: boolean
  familiar: boolean
  labelWidth: number
}

export interface GraphNodeElement {
  g: SVGGElement
  circle: SVGCircleElement
  text: SVGTextElement
  activeRing: SVGCircleElement
  node: GNode
}

export type GraphEdgeElement = {
  line: SVGLineElement
  source: string
  target: string
  bidir: boolean
}

export type GraphHighlightState = 'primary' | 'neighbor' | 'dimmed'
export type GraphHighlightSnapshot = {
  nodes: Map<string, GraphHighlightState>
  rings: Map<string, 'shown' | 'hidden'>
  edges: Map<SVGLineElement, string>
}

export const nodeColorMap: Record<string, string> = {
  summary: '#0052d9',
  entity: '#2ba471',
  concept: '#e37318',
  synthesis: '#0594fa',
  comparison: '#d54941',
  index: '#8c8c8c',
}

export const graphEdgeColor = '#aeb5c0'
export const graphEdgeWidth = '0.8'
export const graphEdgeOpacity = '0.42'

export interface WikiForceGraphDeps {
  t: (key: string, params?: Record<string, unknown>) => string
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
  graphUnlinkedSlugs: ComputedRef<Set<string>>
  entityGraph: ComputedRef<boolean>
  entityFrontier: ComputedRef<{ expandable: Set<string>; unknown: number }>
  entityTypesByPair: (edges: WikiGraphData['edges']) => Map<string, Set<string>>
  entityRelationColor: (type: string) => string
  entityMixedRelationColor: string
  graphFocusGroup: Ref<{ key: string; name: string } | null>
  graphGroups: Ref<{ key: string; name: string; count: number }[]>
  graphDrawerVisible: Ref<boolean>
  graphHighlightSlug: Ref<string | null>
  graphSelectedSlug: Ref<string | null>
  openGraphDrawer: (slug: string) => Promise<void>
  openEntityDrawer: (slug: string, related?: string) => Promise<void>
  loadEgoGraph: (slug: string, depth?: number) => Promise<void>
  loadBloomNeighbors: (anchorSlug: string, depth?: number) => Promise<void>
}

export function useWikiForceGraph(deps: WikiForceGraphDeps) {
  const {
    t,
    graphRef,
    graphData,
    graphReady,
    graphMode,
    graphCenter,
    graphDetailLevel,
    graphDetailClusters,
    graphDetailPlacements,
    showArrows,
    showUnlinkedNodes,
    graphUnlinkedSlugs,
    entityGraph,
    entityFrontier,
    entityTypesByPair,
    entityRelationColor,
    entityMixedRelationColor,
    graphFocusGroup,
    graphGroups,
    graphDrawerVisible,
    graphHighlightSlug,
    graphSelectedSlug,
    openGraphDrawer,
    openEntityDrawer,
    loadEgoGraph,
    loadBloomNeighbors,
  } = deps

  let graphNodes: GNode[] = []
  let graphLayoutBounds: GraphBounds | null = null
  let graphClusterEls: { group: SVGGElement; cluster: GraphCluster; anchorSlug: string; labelWidth: number; priority: number }[] = []
  let graphContourEls: { path: SVGPathElement; cluster: GraphCluster; scale?: number; positions?: number[] }[] = []
  let graphSectionEls: { text: SVGTextElement; top: number }[] = []
  let graphImportantSlugs = new Set<string>()
  const graphFocusedSlugs = new Set<string>()
  let graphHoverSuppressedUntil = 0
  let graphSvg: SVGSVGElement | null = null
  let graphAnimFrame = 0
  let refreshGraphLabels = () => {}
  let graphEdgeMarkersVisible = true
  let graphHighlightState: GraphHighlightSnapshot | null = null
  let graphGroupMembersDirty = false
  let disposeGraphPanZoom = () => {}
  let graphHoverLeaveTimer: ReturnType<typeof setTimeout> | null = null
  let graphFocusReturnViewport: { scale: number; x: number; y: number } | null = null
  let graphGroupFocusers = new Map<string, () => void>()

  let graphPanZoomRef: {
    setScale: (s: number) => void
    setTranslate: (x: number, y: number) => void
    apply: () => void
    flyTo: (x: number, y: number, s?: number, duration?: number) => void
    getScale: () => number
    getTranslate: () => { x: number; y: number }
  } | null = null

  const edgeHitTargets = new WeakMap<SVGLineElement, SVGLineElement>()
  let graphNodeElsRef: GraphNodeElement[] = []
  let graphEdgeElsRef: GraphEdgeElement[] = []
  let graphAdjacencyRef = new Map<string, Set<string>>()

  function focusGraphGroup(key: string) {
    graphGroupFocusers.get(key)?.()
  }

  function exitGraphFocus() {
    if (!graphFocusGroup.value) return
    graphFocusedSlugs.clear()
    graphGroupMembersDirty = true
    graphFocusGroup.value = null
    const back = graphFocusReturnViewport
    graphFocusReturnViewport = null
    clearHighlight(graphNodeElsRef, graphEdgeElsRef)
    if (back && graphPanZoomRef) graphPanZoomRef.flyTo(back.x, back.y, back.scale, 500)
  }

  function fitGraphToView() {
    graphFocusedSlugs.clear()
    graphGroupMembersDirty = true
    graphFocusGroup.value = null
    graphFocusReturnViewport = null
    if (!graphReady.value || !graphPanZoomRef || !graphRef.value || graphNodes.length === 0) return
    clearHighlight(graphNodeElsRef, graphEdgeElsRef)

    const container = graphRef.value
    const width = container.clientWidth
    const height = container.clientHeight

    let minX = Infinity
    let minY = Infinity
    let maxX = -Infinity
    let maxY = -Infinity
    let visibleCount = 0

    for (const node of graphNodes) {
      minX = Math.min(minX, node.x)
      minY = Math.min(minY, node.y)
      maxX = Math.max(maxX, node.x)
      maxY = Math.max(maxY, node.y)
      visibleCount++
    }

    if (visibleCount === 0) return

    if (graphLayoutBounds) {
      minX = Math.min(minX, graphLayoutBounds.left)
      minY = Math.min(minY, graphLayoutBounds.top)
      maxX = Math.max(maxX, graphLayoutBounds.right)
      maxY = Math.max(maxY, graphLayoutBounds.bottom)
    }

    const cx = (minX + maxX) / 2
    const cy = (minY + maxY) / 2

    const padding = 100
    const boxWidth = Math.max(maxX - minX, 100)
    const boxHeight = Math.max(maxY - minY, 100)

    const sidebarWidth = graphDrawerVisible.value ? 480 : Math.min(240, width * 0.25)
    const availableWidth = Math.max(160, width - sidebarWidth)
    const scaleX = Math.max(100, availableWidth - padding * 2) / boxWidth
    const scaleY = Math.max(100, height - padding * 2) / boxHeight
    const targetScale = Math.max(0.005, Math.min(2, Math.min(scaleX, scaleY)))

    const targetCx = availableWidth / 2
    const targetCy = height / 2

    const targetTx = targetCx - cx * targetScale
    const targetTy = targetCy - cy * targetScale

    graphPanZoomRef.flyTo(targetTx, targetTy, targetScale, 600)
  }

  function applyGraphFilters() {
    // Intentionally empty: server-side filtering handles node/edge membership.
  }

  function toggleArrows() {
    showArrows.value = !showArrows.value
    for (const e of graphEdgeElsRef) {
      const highlighted = graphHighlightState?.edges.get(e.line)?.startsWith('hl:') ?? false
      if (showArrows.value) {
        setEdgeMarkers(e, highlighted ? '-hl' : '')
      } else {
        e.line.removeAttribute('marker-end')
        e.line.removeAttribute('marker-start')
      }
    }
    refreshGraphLabels()
  }

  function renderGraph(opts: { preserveLayout?: boolean } = {}) {
    const container = graphRef.value
    const data = graphData.value
    if (!container) return
    if (graphAnimFrame) { cancelAnimationFrame(graphAnimFrame); graphAnimFrame = 0 }
    if (graphHoverLeaveTimer) { clearTimeout(graphHoverLeaveTimer); graphHoverLeaveTimer = null }
    const previousViewport = opts.preserveLayout && graphPanZoomRef
      ? { scale: graphPanZoomRef.getScale(), ...graphPanZoomRef.getTranslate() } : undefined
    disposeGraphPanZoom()
    refreshGraphLabels = () => {}
    graphPanZoomRef = null
    graphSvg = null
    graphLayoutBounds = null
    graphClusterEls = []
    graphContourEls = []
    graphSectionEls = []
    graphFocusedSlugs.clear()
    graphFocusGroup.value = null
    graphFocusReturnViewport = null
    graphGroups.value = []
    graphGroupFocusers = new Map()
    graphReady.value = false
    graphGroupMembersDirty = false
    graphHighlightState = null
    if (!data || !data.nodes?.length) {
      container.innerHTML = ''
      graphNodes = []
      graphNodeElsRef = []
      graphEdgeElsRef = []
      graphAdjacencyRef = new Map()
      if (graphMode.value === 'overview') {
        graphDetailClusters.value = []
        graphDetailPlacements.value = new Map()
      }
      return
    }
    const graph = showUnlinkedNodes.value ? data : {
      ...data, nodes: data.nodes.filter(n => !graphUnlinkedSlugs.value.has(n.slug)),
    }

    const width = container.clientWidth || 800
    const height = container.clientHeight || 600

    const priorCoords = new Map<string, { x: number; y: number; pinned: boolean }>()
    if (opts.preserveLayout) {
      for (const n of graphNodes) {
        priorCoords.set(n.slug, { x: n.x, y: n.y, pinned: n.pinned })
      }
    }

    const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg')
    svg.setAttribute('viewBox', `0 0 ${width} ${height}`)
    svg.style.width = '100%'
    svg.style.height = '100%'
    svg.style.cursor = 'grab'
    svg.style.userSelect = 'none'
    container.innerHTML = ''
    container.appendChild(svg)
    graphSvg = svg

    const rootG = document.createElementNS('http://www.w3.org/2000/svg', 'g')
    rootG.setAttribute('class', graphFocusedSlugs.size ? 'graph-root is-group-focused' : 'graph-root')
    svg.appendChild(rootG)

    const edgeG = document.createElementNS('http://www.w3.org/2000/svg', 'g')
    edgeG.setAttribute('pointer-events', 'none')
    rootG.appendChild(edgeG)

    const nodeG = document.createElementNS('http://www.w3.org/2000/svg', 'g')
    rootG.appendChild(nodeG)

    const layoutPrior = graphMode.value === 'overview' ? new Map<string, { x: number; y: number }>() : priorCoords
    const layout = buildGraphLayout(graph.nodes, graph.edges, width, height, layoutPrior)
    const visibleSlugs = graphMode.value === 'overview'
      ? graphDetailSlugs(layout.clusters, layout.placements, graphDetailLevel.value)
      : new Set(graph.nodes.map(n => n.slug))
    if (graphMode.value === 'overview') {
      graphDetailClusters.value = layout.clusters
      graphDetailPlacements.value = layout.placements
    }
    const renderNodes = graph.nodes.filter(n => visibleSlugs.has(n.slug))
    const renderEdges = graphMode.value === 'overview'
      ? graph.edges.filter(edge => visibleSlugs.has(edge.source) && visibleSlugs.has(edge.target))
      : graph.edges
    const showClusterChrome = graphMode.value === 'overview' && graphDetailLevel.value >= GRAPH_DETAIL_MAX

    rootG.style.setProperty('--graph-edge-color', graphEdgeColor)
    rootG.style.setProperty('--graph-edge-width', graphEdgeWidth)
    rootG.style.setProperty('--graph-edge-opacity', graphEdgeOpacity)

    const adjacency = new Map<string, Set<string>>()
    for (const edge of renderEdges) {
      if (!adjacency.has(edge.source)) adjacency.set(edge.source, new Set())
      if (!adjacency.has(edge.target)) adjacency.set(edge.target, new Set())
      adjacency.get(edge.source)!.add(edge.target)
      adjacency.get(edge.target)!.add(edge.source)
    }

    const regions = showClusterChrome || graphMode.value !== 'overview' ? layout.sections : []
    if (regions.length) graphLayoutBounds = {
      left: Math.min(...regions.map(r => r.left)), top: Math.min(...regions.map(r => r.top)),
      right: Math.max(...regions.map(r => r.right)), bottom: Math.max(...regions.map(r => r.bottom)),
    }
    graphImportantSlugs = new Set([...renderNodes]
      .sort((a, b) => b.link_count - a.link_count)
      .slice(0, Math.max(1, Math.min(12, Math.ceil(renderNodes.length / 30))))
      .map(n => n.slug))

    const overviewClusters = showClusterChrome ? layout.clusters : []
    for (const cluster of overviewClusters) {
      const path = document.createElementNS('http://www.w3.org/2000/svg', 'path')
      path.classList.add('graph-cluster-outline')
      path.setAttribute('fill', 'var(--td-bg-color-secondarycontainer)')
      path.setAttribute('data-cluster', cluster.representative)
      path.setAttribute('stroke', 'var(--td-component-border)')
      path.setAttribute('stroke-width', '1')
      path.setAttribute('vector-effect', 'non-scaling-stroke')
      path.setAttribute('pointer-events', 'visiblePainted')
      rootG.insertBefore(path, edgeG)
      graphContourEls.push({ path, cluster })
    }
    if (overviewClusters.length) {
      const clusterBySlug = new Map(overviewClusters.flatMap(c => c.slugs.map(slug => [slug, c.representative] as const)))
      let hoveredCluster: string | null = null
      const highlightCluster = (cluster: string | null) => {
        if (cluster === hoveredCluster) return
        hoveredCluster = cluster
        for (const { path, cluster: group } of graphContourEls) path.classList.toggle('is-hovered', group.representative === cluster)
      }
      svg.addEventListener('mousemove', e => {
        const target = e.target as Element
        const slug = target.closest('[data-graph-node]')?.getAttribute('data-graph-node')
          ?? target.closest('[data-representative]')?.getAttribute('data-representative')
        highlightCluster(slug ? clusterBySlug.get(slug) ?? null
          : target.closest('[data-cluster]')?.getAttribute('data-cluster') ?? null)
      })
      svg.addEventListener('mouseleave', () => highlightCluster(null))
    }

    if (showClusterChrome) {
      const pageBySlug = new Map(graph.nodes.map(n => [n.slug, n]))
      for (const cluster of layout.clusters) {
        if (cluster.slugs.length < 5) continue
        const focus = () => {
          if (!graphPanZoomRef) return
          if (graphFocusGroup.value?.key === cluster.representative) { exitGraphFocus(); return }
          if (!graphFocusGroup.value) graphFocusReturnViewport = { scale: graphPanZoomRef.getScale(), ...graphPanZoomRef.getTranslate() }
          graphFocusGroup.value = {
            key: cluster.representative,
            name: graphLandmarkTitle(pageBySlug.get(cluster.anchors[0]!)!.title),
          }
          graphFocusedSlugs.clear()
          for (const s of cluster.slugs) graphFocusedSlugs.add(s)
          graphGroupMembersDirty = true
          graphSelectedSlug.value = null
          graphHighlightSlug.value = null
          graphDrawerVisible.value = false
          graphHoverSuppressedUntil = performance.now() + 500
          clearHighlight(graphNodeElsRef, graphEdgeElsRef)
          const availableWidth = Math.max(160, width - Math.min(240, width * 0.25))
          const members = new Set(cluster.slugs)
          const bounds = graphPointBounds(graphNodes.filter(n => members.has(n.slug)))
          const scale = Math.min(1.75, Math.max(0.4, Math.min(
            (availableWidth - 160) / Math.max(100, bounds.right - bounds.left),
            (height - 180) / Math.max(100, bounds.bottom - bounds.top))))
          graphPanZoomRef.flyTo(availableWidth / 2 - (bounds.left + bounds.right) / 2 * scale,
            height / 2 - (bounds.top + bounds.bottom) / 2 * scale, scale)
        }
        const addCaption = (anchorSlug: string, rank: number) => {
          const label = graphLandmarkTitle(pageBySlug.get(anchorSlug)!.title)
          const caption = document.createElementNS('http://www.w3.org/2000/svg', 'g')
          caption.classList.add('graph-cluster-caption')
          caption.setAttribute('data-representative', anchorSlug)
          caption.setAttribute('role', 'button')
          caption.setAttribute('tabindex', '0')
          caption.setAttribute('aria-label', `${label} · ${t('knowledgeEditor.wikiBrowser.focusGroup')}`)
          const title = document.createElementNS('http://www.w3.org/2000/svg', 'text')
          title.textContent = label.length > 20 ? label.slice(0, 20) + '…' : label
          title.setAttribute('text-anchor', 'middle')
          title.setAttribute('font-size', '13')
          title.setAttribute('font-weight', '600')
          title.setAttribute('fill', 'var(--td-text-color-primary)')
          const pill = document.createElementNS('http://www.w3.org/2000/svg', 'rect')
          pill.classList.add('graph-caption-pill')
          caption.append(pill, title)
          rootG.appendChild(caption)
          const textWidth = title.getComputedTextLength() || title.textContent.length * 13
          pill.setAttribute('x', String(-textWidth / 2 - 12))
          pill.setAttribute('y', '-17')
          pill.setAttribute('width', String(textWidth + 24))
          pill.setAttribute('height', '24')
          pill.setAttribute('rx', '12')
          graphClusterEls.push({
            group: caption,
            cluster,
            anchorSlug,
            labelWidth: textWidth + 24,
            priority: 100000 + cluster.slugs.length - rank,
          })
          caption.addEventListener('click', e => { e.stopPropagation(); focus() })
          caption.addEventListener('keydown', e => {
            if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); e.stopPropagation(); focus() }
          })
        }
        cluster.anchors.forEach((slug, rank) => addCaption(slug, rank))
        graphGroupFocusers.set(cluster.representative, focus)
        graphGroups.value.push({
          key: cluster.representative,
          count: cluster.slugs.length,
          name: graphLandmarkTitle(pageBySlug.get(cluster.anchors[0]!)!.title),
        })
      }
    }

    for (const section of regions) {
      const caption = document.createElementNS('http://www.w3.org/2000/svg', 'text')
      caption.setAttribute('x', String(section.left + 16))
      caption.setAttribute('y', String(section.top + 20))
      caption.setAttribute('font-size', '13')
      caption.setAttribute('fill', 'var(--td-text-color-secondary)')
      caption.setAttribute('pointer-events', 'none')
      caption.textContent = t(section.kind === 'unlinked'
        ? 'knowledgeEditor.wikiBrowser.unlinkedSection'
        : 'knowledgeEditor.wikiBrowser.offscreenSection', { count: section.count })
      rootG.insertBefore(caption, edgeG)
      graphSectionEls.push({ text: caption, top: section.top })
    }

    const nodeMap = new Map<string, GNode>()
    graphNodes = renderNodes.map(n => {
      const prior = priorCoords.get(n.slug)
      const placement = layout.placements.get(n.slug)!
      const node: GNode = {
        x: prior?.x ?? placement.x,
        y: prior?.y ?? placement.y,
        vx: 0,
        vy: 0,
        slug: n.slug,
        title: n.title,
        type: n.page_type,
        linkCount: n.link_count || 0,
        pinned: prior?.pinned ?? false,
        familiar: !!n.familiar,
        labelWidth: Math.min(n.title.length, 15) * 11,
      }
      nodeMap.set(n.slug, node)
      return node
    })
    const nodeRadius = (n: GNode) => graphNodeRadius(n.linkCount)

    const defs = document.createElementNS('http://www.w3.org/2000/svg', 'defs')

    const markerEnd = document.createElementNS('http://www.w3.org/2000/svg', 'marker')
    markerEnd.setAttribute('id', 'arrow-end')
    markerEnd.setAttribute('viewBox', '0 0 10 6')
    markerEnd.setAttribute('refX', '10')
    markerEnd.setAttribute('refY', '3')
    markerEnd.setAttribute('markerWidth', '8')
    markerEnd.setAttribute('markerHeight', '6')
    markerEnd.setAttribute('orient', 'auto')
    const arrowPath = document.createElementNS('http://www.w3.org/2000/svg', 'path')
    arrowPath.setAttribute('d', 'M0,0 L10,3 L0,6 L2,3 Z')
    arrowPath.setAttribute('fill', graphEdgeColor)
    markerEnd.appendChild(arrowPath)
    defs.appendChild(markerEnd)

    const markerStart = document.createElementNS('http://www.w3.org/2000/svg', 'marker')
    markerStart.setAttribute('id', 'arrow-start')
    markerStart.setAttribute('viewBox', '0 0 10 6')
    markerStart.setAttribute('refX', '0')
    markerStart.setAttribute('refY', '3')
    markerStart.setAttribute('markerWidth', '8')
    markerStart.setAttribute('markerHeight', '6')
    markerStart.setAttribute('orient', 'auto')
    const arrowPathStart = document.createElementNS('http://www.w3.org/2000/svg', 'path')
    arrowPathStart.setAttribute('d', 'M10,0 L0,3 L10,6 L8,3 Z')
    arrowPathStart.setAttribute('fill', graphEdgeColor)
    markerStart.appendChild(arrowPathStart)
    defs.appendChild(markerStart)

    for (const id of ['arrow-end-hl', 'arrow-start-hl']) {
      const m = document.createElementNS('http://www.w3.org/2000/svg', 'marker')
      m.setAttribute('id', id)
      m.setAttribute('viewBox', '0 0 10 6')
      m.setAttribute('refX', id.includes('end') ? '10' : '0')
      m.setAttribute('refY', '3')
      m.setAttribute('markerWidth', '8')
      m.setAttribute('markerHeight', '6')
      m.setAttribute('orient', 'auto')
      const p = document.createElementNS('http://www.w3.org/2000/svg', 'path')
      p.setAttribute('d', id.includes('end') ? 'M0,0 L10,3 L0,6 L2,3 Z' : 'M10,0 L0,3 L10,6 L8,3 Z')
      p.setAttribute('fill', '#0052d9')
      m.appendChild(p)
      defs.appendChild(m)
    }

    const filter = document.createElementNS('http://www.w3.org/2000/svg', 'filter')
    filter.setAttribute('id', 'node-shadow')
    filter.setAttribute('x', '-20%')
    filter.setAttribute('y', '-20%')
    filter.setAttribute('width', '140%')
    filter.setAttribute('height', '140%')
    filter.innerHTML = `<feDropShadow dx="0" dy="2" stdDeviation="3" flood-color="#000" flood-opacity="0.15"/>`
    defs.appendChild(filter)

    svg.appendChild(defs)

    const edgePairSet = new Set<string>()
    for (const edge of renderEdges) {
      edgePairSet.add(`${edge.source}→${edge.target}`)
    }

    const edgeEls: GraphEdgeElement[] = []
    const processedPairs = new Set<string>()
    const relationTypes = entityGraph.value ? entityTypesByPair(graph.edges) : null

    for (const edge of renderEdges) {
      const pairKey = [edge.source, edge.target].sort().join('↔')
      if (processedPairs.has(pairKey)) continue
      processedPairs.add(pairKey)

      const bidir = edgePairSet.has(`${edge.target}→${edge.source}`)

      const line = document.createElementNS('http://www.w3.org/2000/svg', 'line')
      const types = [...(relationTypes?.get(pairKey) ?? [])]
      if (types.length) {
        line.dataset.relationColor = types.length > 1 ? entityMixedRelationColor : entityRelationColor(types[0]!)
        line.style.setProperty('--entity-relation-color', line.dataset.relationColor)
      }
      line.setAttribute('stroke', line.dataset.relationColor || graphEdgeColor)
      line.setAttribute('stroke-width', graphEdgeWidth)
      line.setAttribute('stroke-opacity', line.dataset.relationColor ? '0.7' : graphEdgeOpacity)
      line.setAttribute('stroke-linecap', 'round')
      if (showArrows.value) line.setAttribute('marker-end', 'url(#arrow-end)')
      line.style.transition = 'stroke 0.2s, stroke-width 0.2s, stroke-opacity 0.2s'
      if (bidir && showArrows.value) {
        line.setAttribute('marker-start', 'url(#arrow-start)')
      }
      edgeG.appendChild(line)
      if (entityGraph.value) {
        const hit = document.createElementNS('http://www.w3.org/2000/svg', 'line')
        hit.setAttribute('stroke', 'transparent')
        hit.setAttribute('stroke-width', '9')
        hit.setAttribute('vector-effect', 'non-scaling-stroke')
        hit.setAttribute('pointer-events', 'stroke')
        hit.setAttribute('data-graph-edge', '')
        hit.setAttribute('tabindex', '0')
        hit.setAttribute('role', 'button')
        hit.setAttribute('aria-label', t('knowledgeEditor.wikiBrowser.entityGraphRelation', {
          source: nodeMap.get(edge.source)?.title, target: nodeMap.get(edge.target)?.title,
        }) + (types.length ? ' · ' + types.join(' / ') : ''))
        hit.style.cursor = 'pointer'
        const open = () => { void openEntityDrawer(edge.source, edge.target) }
        hit.addEventListener('click', open)
        hit.addEventListener('keydown', event => {
          if (event.key === 'Enter' || event.key === ' ') {
            event.preventDefault()
            open()
          }
        })
        hit.addEventListener('mouseenter', () => line.classList.add('entity-edge-hover'))
        hit.addEventListener('mouseleave', () => line.classList.remove('entity-edge-hover'))
        edgeG.appendChild(hit)
        edgeHitTargets.set(line, hit)
      }
      edgeEls.push({ line, source: edge.source, target: edge.target, bidir })
    }

    const nodeEls: GraphNodeElement[] = []
    for (const n of graphNodes) {
      const g = document.createElementNS('http://www.w3.org/2000/svg', 'g')
      g.style.cursor = 'pointer'
      g.setAttribute('data-graph-node', n.slug)
      if (graphFocusedSlugs.has(n.slug)) g.classList.add('is-group-member')

      const r = nodeRadius(n)

      const visibleNeighbors = adjacency.get(n.slug)?.size ?? 0
      const hiddenNeighbors = Math.max(0, n.linkCount - visibleNeighbors)
      const isEgoCenter = graph.meta?.mode === 'ego' && graph.meta.center === n.slug
      const showExpansionRing = graph.meta?.mode === 'ego' && !isEgoCenter &&
        (entityGraph.value ? entityFrontier.value.expandable.has(n.slug) : hiddenNeighbors > 0)
      const expansionRing = document.createElementNS('http://www.w3.org/2000/svg', 'circle')
      expansionRing.setAttribute('r', String(r + 3))
      expansionRing.setAttribute('fill', 'none')
      expansionRing.setAttribute('stroke', nodeColorMap[n.type] || '#8c8c8c')
      expansionRing.setAttribute('stroke-width', '1.5')
      expansionRing.setAttribute('stroke-dasharray', '3 3')
      expansionRing.setAttribute('pointer-events', 'none')
      expansionRing.style.opacity = showExpansionRing ? '0.55' : '0'
      expansionRing.style.transition = 'opacity 0.2s'
      expansionRing.classList.add('node-expansion-ring')
      g.appendChild(expansionRing)

      if (n.familiar) {
        const familiarRing = document.createElementNS('http://www.w3.org/2000/svg', 'circle')
        familiarRing.setAttribute('r', String(r + 7))
        familiarRing.setAttribute('fill', 'none')
        familiarRing.setAttribute('stroke', '#0052d9')
        familiarRing.setAttribute('stroke-width', '2')
        familiarRing.setAttribute('pointer-events', 'none')
        familiarRing.style.opacity = '0.9'
        familiarRing.classList.add('node-familiar-ring')
        g.appendChild(familiarRing)
      }

      const activeRing = document.createElementNS('http://www.w3.org/2000/svg', 'circle')
      activeRing.setAttribute('r', String(r + 5))
      activeRing.setAttribute('fill', 'none')
      activeRing.setAttribute('stroke', nodeColorMap[n.type] || '#8c8c8c')
      activeRing.setAttribute('stroke-width', '2')
      activeRing.style.opacity = '0'
      activeRing.style.transition = 'opacity 0.2s'
      activeRing.classList.add('node-active-ring')
      g.appendChild(activeRing)

      const circle = document.createElementNS('http://www.w3.org/2000/svg', 'circle')
      circle.setAttribute('r', String(r))
      circle.setAttribute('fill', nodeColorMap[n.type] || '#8c8c8c')
      circle.setAttribute('stroke', '#fff')
      circle.setAttribute('stroke-width', '1.5')
      circle.classList.add('node-circle')
      circle.style.transition = 'r 0.2s, stroke-width 0.2s, opacity 0.2s'
      g.appendChild(circle)

      const textBg = document.createElementNS('http://www.w3.org/2000/svg', 'rect')
      g.appendChild(textBg)

      const text = document.createElementNS('http://www.w3.org/2000/svg', 'text')
      text.setAttribute('text-anchor', 'middle')
      text.setAttribute('dy', String(r + 14))
      text.setAttribute('font-size', '11')
      text.setAttribute('fill', 'var(--td-text-color-secondary)')
      text.setAttribute('pointer-events', 'none')
      text.style.textShadow = '0 1px 3px var(--td-bg-color-container), 0 -1px 3px var(--td-bg-color-container), 1px 0 3px var(--td-bg-color-container), -1px 0 3px var(--td-bg-color-container)'
      text.textContent = n.title.length > 14 ? n.title.substring(0, 14) + '…' : n.title
      g.appendChild(text)

      let bloomBtn: SVGGElement | null = null
      const bloomBtnEligible = !isEgoCenter && graph.meta?.mode === 'ego' && (entityGraph.value || hiddenNeighbors > 0)
      if (bloomBtnEligible) {
        bloomBtn = document.createElementNS('http://www.w3.org/2000/svg', 'g')
        bloomBtn.classList.add('node-bloom-btn')
        bloomBtn.style.opacity = '0'
        bloomBtn.style.transition = 'opacity 0.15s'
        bloomBtn.style.pointerEvents = 'none'
        bloomBtn.style.cursor = 'pointer'
        const btnOffset = r + 6
        const btnX = Math.SQRT1_2 * btnOffset
        const btnY = -Math.SQRT1_2 * btnOffset

        const btnBg = document.createElementNS('http://www.w3.org/2000/svg', 'circle')
        btnBg.setAttribute('cx', String(btnX))
        btnBg.setAttribute('cy', String(btnY))
        btnBg.setAttribute('r', '8')
        btnBg.setAttribute('fill', 'var(--td-bg-color-container)')
        btnBg.setAttribute('stroke', 'var(--td-brand-color)')
        btnBg.setAttribute('stroke-width', '1.5')
        bloomBtn.appendChild(btnBg)

        const btnCrossV = document.createElementNS('http://www.w3.org/2000/svg', 'line')
        btnCrossV.setAttribute('x1', String(btnX))
        btnCrossV.setAttribute('x2', String(btnX))
        btnCrossV.setAttribute('y1', String(btnY - 4))
        btnCrossV.setAttribute('y2', String(btnY + 4))
        btnCrossV.setAttribute('stroke', 'var(--td-brand-color)')
        btnCrossV.setAttribute('stroke-width', '1.8')
        btnCrossV.setAttribute('stroke-linecap', 'round')
        bloomBtn.appendChild(btnCrossV)

        const btnCrossH = document.createElementNS('http://www.w3.org/2000/svg', 'line')
        btnCrossH.setAttribute('x1', String(btnX - 4))
        btnCrossH.setAttribute('x2', String(btnX + 4))
        btnCrossH.setAttribute('y1', String(btnY))
        btnCrossH.setAttribute('y2', String(btnY))
        btnCrossH.setAttribute('stroke', 'var(--td-brand-color)')
        btnCrossH.setAttribute('stroke-width', '1.8')
        btnCrossH.setAttribute('stroke-linecap', 'round')
        bloomBtn.appendChild(btnCrossH)

        bloomBtn.addEventListener('click', (e) => {
          e.stopPropagation()
          loadBloomNeighbors(n.slug)
        })
        g.appendChild(bloomBtn)
      }

      g.addEventListener('mouseenter', () => {
        if (performance.now() < graphHoverSuppressedUntil) return
        if (graphHoverLeaveTimer) {
          clearTimeout(graphHoverLeaveTimer)
          graphHoverLeaveTimer = null
        }
        if (bloomBtn && (!entityGraph.value || entityFrontier.value.expandable.has(n.slug))) {
          bloomBtn.style.opacity = '1'
          bloomBtn.style.pointerEvents = 'auto'
        }
        if (!graphSelectedSlug.value) {
          if (graphHighlightSlug.value === n.slug) return
          graphHighlightSlug.value = n.slug
          applyHighlight(n.slug, adjacency, nodeEls, edgeEls)
        } else if (graphSelectedSlug.value !== n.slug) {
          if (graphHighlightSlug.value === n.slug) return
          graphHighlightSlug.value = n.slug
          applyHighlight(graphSelectedSlug.value, adjacency, nodeEls, edgeEls, n.slug)
        }
      })
      g.addEventListener('mouseleave', () => {
        if (graphHoverLeaveTimer) clearTimeout(graphHoverLeaveTimer)
        if (bloomBtn) {
          bloomBtn.style.opacity = '0'
          bloomBtn.style.pointerEvents = 'none'
        }
        graphHoverLeaveTimer = setTimeout(() => {
          graphHoverLeaveTimer = null
          if (!graphSelectedSlug.value) {
            graphHighlightSlug.value = null
            clearHighlight(nodeEls, edgeEls)
          } else {
            graphHighlightSlug.value = null
            applyHighlight(graphSelectedSlug.value, adjacency, nodeEls, edgeEls)
          }
        }, 60)
      })

      let pendingSingleClick: ReturnType<typeof setTimeout> | null = null
      g.addEventListener('click', (e) => {
        e.stopPropagation()

        if (e.shiftKey) {
          if (pendingSingleClick) { clearTimeout(pendingSingleClick); pendingSingleClick = null }
          loadBloomNeighbors(n.slug)
          return
        }

        if (pendingSingleClick) clearTimeout(pendingSingleClick)
        pendingSingleClick = setTimeout(() => {
          pendingSingleClick = null

          graphSelectedSlug.value = n.slug
          applyHighlight(n.slug, adjacency, nodeEls, edgeEls)

          if (graphPanZoomRef) {
            const c = graphRef.value
            if (c) {
              const w = c.clientWidth
              const h = c.clientHeight
              graphPanZoomRef.flyTo(
                w / 2 - n.x * graphPanZoomRef.getScale() - 240,
                h / 2 - n.y * graphPanZoomRef.getScale(),
              )
            }
          }

          openGraphDrawer(n.slug)
        }, 220)
      })

      g.addEventListener('dblclick', (e) => {
        e.stopPropagation()
        if (pendingSingleClick) { clearTimeout(pendingSingleClick); pendingSingleClick = null }
        loadEgoGraph(n.slug)
      })

      setupDrag(g, n, nodeMap, edgeEls, nodeEls, nodeRadius)

      nodeG.appendChild(g)
      nodeEls.push({ g, circle, text, activeRing, node: n })
    }

    for (const { text, node } of nodeEls) node.labelWidth = text.getComputedTextLength() || node.labelWidth
    for (const { text } of nodeEls) text.style.display = 'none'

    const centerNode = nodeMap.get(graphCenter.value)
    const initialFocus = centerNode ?? layout.clusters[0] ?? graphNodes[0]
    const availableWidth = Math.max(160, width - (graphDrawerVisible.value ? 480 : Math.min(240, width * 0.25)))
    setupPanZoom(svg, rootG, previousViewport ?? initialGraphViewport(graphNodes, availableWidth, height, initialFocus))

    applyGraphGroupClasses(rootG, nodeEls, edgeEls)

    const retained = new Set(priorCoords.keys())
    let alpha = 1.0
    let frame = 0
    const lastNodePositions = createGraphPositionWriter(nodeEls, edgeEls, nodeMap, nodeRadius)
    const updateAnimatedPositions = (flush = false) => lastNodePositions.write(flush)
    function tick() {
      alpha *= 0.985
      if (alpha < 0.02) {
        updateAnimatedPositions(true)
        refreshGraphLabels()
        graphAnimFrame = 0
        return
      }
      stepGraphLayout(graphNodes, renderEdges, layout.placements, alpha, retained)
      updateAnimatedPositions()

      if (++frame % 6 === 0) refreshGraphLabels()
      graphAnimFrame = requestAnimationFrame(tick)
    }

    updateAnimatedPositions(true)

    graphNodeElsRef = nodeEls
    graphEdgeElsRef = edgeEls.map(e => ({ line: e.line, source: e.source, target: e.target, bidir: e.bidir }))
    graphAdjacencyRef = adjacency

    applyGraphFilters()

    if (graphNodes.length) graphAnimFrame = requestAnimationFrame(tick)
    graphReady.value = true
    if (graphSelectedSlug.value && nodeMap.has(graphSelectedSlug.value)) {
      applyHighlight(graphSelectedSlug.value, adjacency, nodeEls, edgeEls)
    }
    refreshGraphLabels()
  }

  function createGraphPositionWriter(
    nodeEls: { g: SVGGElement; node: GNode }[],
    edgeEls: { line: SVGLineElement; source: string; target: string }[],
    nodeMap: Map<string, GNode>,
    nodeRadius: (n: GNode) => number,
    minMove = 0.25,
  ) {
    const lastNodePositions = new Map<string, { x: number; y: number }>()
    const minMoveSq = minMove * minMove
    return {
      write(flush = false) {
        const moved = new Set<string>()
        for (const { g, node } of nodeEls) {
          const previous = lastNodePositions.get(node.slug)
          const dx = previous ? node.x - previous.x : Infinity
          const dy = previous ? node.y - previous.y : Infinity
          if (flush || !previous || dx * dx + dy * dy >= minMoveSq) {
            g.setAttribute('transform', `translate(${node.x},${node.y})`)
            lastNodePositions.set(node.slug, { x: node.x, y: node.y })
            moved.add(node.slug)
          }
        }
        if (!moved.size) return
        for (const e of edgeEls) {
          if (!flush && !moved.has(e.source) && !moved.has(e.target)) continue
          const s = nodeMap.get(e.source)
          const t = nodeMap.get(e.target)
          if (s && t) setEdgePositions(e.line, s, t, nodeRadius)
        }
      },
    }
  }

  function setEdgePositions(line: SVGLineElement, s: GNode, t: GNode, nodeRadius: (n: GNode) => number) {
    const dx = t.x - s.x
    const dy = t.y - s.y
    const dist = Math.sqrt(dx * dx + dy * dy) || 1
    const ux = dx / dist
    const uy = dy / dist

    const margin = graphEdgeMarkersVisible ? 4 : 0
    const rS = nodeRadius(s) + margin
    const rT = nodeRadius(t) + margin

    const hit = edgeHitTargets.get(line)
    for (const element of hit ? [line, hit] : [line]) {
      element.setAttribute('x1', String(s.x + ux * rS))
      element.setAttribute('y1', String(s.y + uy * rS))
      element.setAttribute('x2', String(t.x - ux * rT))
      element.setAttribute('y2', String(t.y - uy * rT))
    }
  }

  // ─── Drag ───
  function setupDrag(
    g: SVGGElement, node: GNode,
    nodeMap: Map<string, GNode>,
    edgeEls: { line: SVGLineElement; source: string; target: string; bidir: boolean }[],
    _nodeEls: GraphNodeElement[],
    nodeRadius: (n: GNode) => number,
  ) {
    let dragging = false
    let startX = 0
    let startY = 0
    let pointerStartX = 0
    let pointerStartY = 0
    let moved = false

    function getPoint(e: MouseEvent | Touch) {
      const svg = graphSvg
      if (!svg) return { x: e.clientX, y: e.clientY }
      const pt = svg.createSVGPoint()
      pt.x = e.clientX
      pt.y = e.clientY
      const rootG = svg.querySelector('.graph-root') as SVGGElement
      const ctm = rootG?.getCTM()?.inverse()
      if (ctm) {
        const svgP = pt.matrixTransform(ctm)
        return { x: svgP.x, y: svgP.y }
      }
      return { x: e.clientX, y: e.clientY }
    }

    function onStart(e: MouseEvent) {
      if (e.button !== 0) return
      e.stopPropagation()
      dragging = true
      moved = false
      pointerStartX = e.clientX
      pointerStartY = e.clientY
      node.pinned = true
      const p = getPoint(e)
      startX = p.x - node.x
      startY = p.y - node.y
      g.querySelector('.node-circle')?.setAttribute('stroke', nodeColorMap[node.type] || '#8c8c8c')
      g.querySelector('.node-circle')?.setAttribute('stroke-width', '2.5')
      window.addEventListener('mousemove', onMove)
      window.addEventListener('mouseup', onEnd)
    }

    function onMove(e: MouseEvent) {
      if (!dragging) return
      if (Math.hypot(e.clientX - pointerStartX, e.clientY - pointerStartY) > 4) moved = true
      const p = getPoint(e)
      node.x = p.x - startX
      node.y = p.y - startY
      node.vx = 0
      node.vy = 0
      g.setAttribute('transform', `translate(${node.x},${node.y})`)
      refreshGraphLabels()
      for (const edge of edgeEls) {
        if (edge.source === node.slug || edge.target === node.slug) {
          const sn = nodeMap.get(edge.source)
          const tn = nodeMap.get(edge.target)
          if (sn && tn) setEdgePositions(edge.line, sn, tn, nodeRadius)
        }
      }
    }

    function onEnd() {
      dragging = false
      g.querySelector('.node-circle')?.setAttribute('stroke', '#fff')
      g.querySelector('.node-circle')?.setAttribute('stroke-width', '1.5')
      window.removeEventListener('mousemove', onMove)
      window.removeEventListener('mouseup', onEnd)
    }

    g.addEventListener('mousedown', onStart)
    g.addEventListener('click', e => {
      if (moved) { e.preventDefault(); e.stopImmediatePropagation(); moved = false }
    }, true)
  }

  // ─── Pan & Zoom ───
  function setupPanZoom(svg: SVGSVGElement, rootG: SVGGElement, viewport?: { scale: number; x: number; y: number }) {
    let scale = viewport?.scale ?? 1
    let translateX = viewport?.x ?? 0, translateY = viewport?.y ?? 0
    let panning = false
    let panStartX = 0, panStartY = 0
    let dragStartX = 0, dragStartY = 0
    let labelFrame = 0
    let labelScale: number | undefined

    function scheduleLabelsUpdate() {
      if (labelFrame) return
      labelFrame = requestAnimationFrame(() => {
        labelFrame = 0
        updateLabelsVisibility()
      })
    }

    function applyTransform() {
      rootG.setAttribute('transform', `translate(${translateX},${translateY}) scale(${scale})`)
      if (scale !== labelScale) scheduleLabelsUpdate()
    }

    function updateLabelsVisibility() {
      labelScale = scale
      rootG.classList.toggle('hide-edge-markers', scale < 0.8)
      const markersVisible = showArrows.value && scale >= 0.8
      if (markersVisible !== graphEdgeMarkersVisible) {
        graphEdgeMarkersVisible = markersVisible
        const bySlug = new Map(graphNodes.map(n => [n.slug, n]))
        for (const e of graphEdgeElsRef) {
          const s = bySlug.get(e.source), t = bySlug.get(e.target)
          if (s && t) setEdgePositions(e.line, s, t, n => graphNodeRadius(n.linkCount))
        }
      }
      for (const { text, top } of graphSectionEls) {
        const fontSize = String(13 / scale), y = String(top - 12 / scale)
        if (text.getAttribute('font-size') !== fontSize) text.setAttribute('font-size', fontSize)
        if (text.getAttribute('y') !== y) text.setAttribute('y', y)
      }
      const positionsBySlug = new Map(graphNodes.map(n => [n.slug, n]))
      for (const contour of graphContourEls) {
        const { path, cluster } = contour
        const members = cluster.slugs.flatMap(slug => positionsBySlug.has(slug) ? [positionsBySlug.get(slug)!] : [])
        if (contour.scale !== scale || contour.positions?.length !== members.length * 2
          || members.some((n, i) => contour.positions![i * 2] !== n.x || contour.positions![i * 2 + 1] !== n.y)) {
          path.setAttribute('d', graphClusterOutline(members.map(n => ({ ...n, radius: graphNodeRadius(n.linkCount) })), scale))
          contour.scale = scale
          contour.positions = members.flatMap(n => [n.x, n.y])
        }
        path.classList.toggle('is-dimmed', graphFocusedSlugs.size > 0 && !graphFocusedSlugs.has(cluster.representative))
      }
      const groupLabels = graphClusterEls.flatMap(({ group, cluster, anchorSlug, labelWidth, priority }) => {
        const anchor = positionsBySlug.get(anchorSlug)
        const outside = graphFocusedSlugs.size > 0 && !graphFocusedSlugs.has(cluster.representative)
        group.classList.toggle('is-outside-focus', outside)
        const shown = !!anchor && (outside ? anchorSlug === cluster.anchors[0] : scale < 1.2)
        if (!shown || !anchor) return []
        const labelX = anchor.x
        const labelY = anchor.y + graphNodeRadius(anchor.linkCount) + 18 / scale
        const x = labelX * scale, y = labelY * scale
        group.setAttribute('transform', `translate(${labelX},${labelY}) scale(${1 / scale})`)
        return [{ slug: `anchor:${anchorSlug}`, priority,
          required: outside || anchor.slug === graphSelectedSlug.value || anchor.slug === graphHighlightSlug.value,
          left: x - labelWidth / 2 - 8, right: x + labelWidth / 2 + 8, top: y - 16, bottom: y + 5 }]
      })
      const captionedSlugs = new Set(groupLabels.map(label => label.slug.slice('anchor:'.length)))
      const candidates = graphNodeElsRef.flatMap(({ node }) => {
        const required = node.slug === graphSelectedSlug.value || node.slug === graphHighlightSlug.value
        if (captionedSlugs.has(node.slug)) return []
        const showDetail = scale >= 0.5 || (graphFocusedSlugs.has(node.slug) && scale >= 0.4)
        const landmark = graphImportantSlugs.has(node.slug) && (groupLabels.length === 0 || scale >= 0.4)
        if (!required && !showDetail && !landmark) return []
        const halfWidth = node.labelWidth * 12 / 11 / 2 + 5
        const baseline = (node.y + graphNodeRadius(node.linkCount)) * scale + 16
        return [{ slug: node.slug, priority: node.linkCount, required,
          left: node.x * scale - halfWidth, right: node.x * scale + halfWidth,
          top: baseline - 15, bottom: baseline + 4 }]
      })
      const visible = visibleGraphLabels([...groupLabels, ...candidates])
      for (const { group, anchorSlug } of graphClusterEls) {
        const shown = visible.has(`anchor:${anchorSlug}`)
        const display = shown ? '' : 'none', tabIndex = shown ? '0' : '-1'
        if (group.style.display !== display) group.style.display = display
        if (group.getAttribute('tabindex') !== tabIndex) group.setAttribute('tabindex', tabIndex)
      }
      for (const { text, node } of graphNodeElsRef) {
        const shown = visible.has(node.slug)
        const display = shown ? '' : 'none'
        if (text.style.display !== display) text.style.display = display
        if (!shown) continue
        const fontSize = String(12 / scale), dy = String(graphNodeRadius(node.linkCount) + 16 / scale)
        if (text.getAttribute('font-size') !== fontSize) text.setAttribute('font-size', fontSize)
        if (text.getAttribute('dy') !== dy) text.setAttribute('dy', dy)
      }
    }
    refreshGraphLabels = scheduleLabelsUpdate

    let animId = 0
    graphPanZoomRef = {
      setScale: (s: number) => { scale = s },
      setTranslate: (x: number, y: number) => { translateX = x; translateY = y },
      apply: applyTransform,
      getScale: () => scale,
      getTranslate: () => ({ x: translateX, y: translateY }),
      flyTo: (tx: number, ty: number, s?: number, duration = 400) => {
        cancelAnimationFrame(animId)
        const startX = translateX, startY = translateY, startScale = scale
        const targetScale = s || scale
        const startTime = performance.now()
        const animate = (time: number) => {
          let t = (time - startTime) / duration
          if (t > 1) t = 1
          const ease = 1 - Math.pow(1 - t, 3)
          translateX = startX + (tx - startX) * ease
          translateY = startY + (ty - startY) * ease
          scale = startScale + (targetScale - startScale) * ease
          applyTransform()
          if (t < 1) animId = requestAnimationFrame(animate)
        }
        animId = requestAnimationFrame(animate)
      },
    }

    svg.addEventListener('wheel', (e) => {
      e.preventDefault()
      cancelAnimationFrame(animId)
      const zoomFactor = e.deltaY > 0 ? 0.92 : 1.08
      const newScale = Math.max(0.005, Math.min(5, scale * zoomFactor))

      const rect = svg.getBoundingClientRect()
      const cx = e.clientX - rect.left
      const cy = e.clientY - rect.top
      translateX = cx - (cx - translateX) * (newScale / scale)
      translateY = cy - (cy - translateY) * (newScale / scale)
      scale = newScale
      applyTransform()
    }, { passive: false })

    svg.addEventListener('mousedown', (e) => {
      if (e.button !== 0) return
      if (!(e.target as Element).closest('[data-graph-node], [data-graph-edge], .graph-cluster-caption')) {
        cancelAnimationFrame(animId)
        panning = true
        panStartX = e.clientX - translateX
        panStartY = e.clientY - translateY
        dragStartX = e.clientX
        dragStartY = e.clientY
        svg.style.cursor = 'grabbing'
      }
    })

    const onMouseMove = (e: MouseEvent) => {
      if (!panning) return
      translateX = e.clientX - panStartX
      translateY = e.clientY - panStartY
      applyTransform()
    }

    const onMouseUp = (e: MouseEvent) => {
      if (panning) {
        panning = false
        svg.style.cursor = 'grab'

        const dx = e.clientX - dragStartX
        const dy = e.clientY - dragStartY
        if (Math.abs(dx) < 5 && Math.abs(dy) < 5) {
          if (!(e.target as Element).closest('[data-graph-node], [data-graph-edge], .graph-cluster-caption')) {
            if (graphSelectedSlug.value || graphDrawerVisible.value) {
              graphSelectedSlug.value = null
              graphDrawerVisible.value = false
              clearHighlight(graphNodeElsRef, graphEdgeElsRef)
            } else exitGraphFocus()
          }
        }
      }
    }
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== 'Escape' || !graphFocusGroup.value || graphDrawerVisible.value) return
      if (e.target instanceof Element && e.target.closest('input, textarea, [contenteditable="true"]')) return
      exitGraphFocus()
    }
    window.addEventListener('mousemove', onMouseMove)
    window.addEventListener('mouseup', onMouseUp)
    window.addEventListener('keydown', onKeyDown)
    disposeGraphPanZoom = () => {
      cancelAnimationFrame(animId)
      cancelAnimationFrame(labelFrame)
      window.removeEventListener('mousemove', onMouseMove)
      window.removeEventListener('mouseup', onMouseUp)
      window.removeEventListener('keydown', onKeyDown)
    }
    applyTransform()
  }

  // ─── Hover Highlight ───
  function applyGraphGroupClasses(
    root: SVGGElement | null,
    nodeEls: { g: SVGGElement; node: GNode }[],
    edgeEls: { line: SVGLineElement; source: string; target: string }[],
  ) {
    const active = graphFocusedSlugs.size > 0
    for (const { g, node } of nodeEls) g.classList.toggle('is-group-member', active && graphFocusedSlugs.has(node.slug))
    for (const e of edgeEls) e.line.classList.toggle('is-group-edge', active && graphFocusedSlugs.has(e.source) && graphFocusedSlugs.has(e.target))
    root?.classList.toggle('is-group-focused', active)
    if (active) root?.classList.add('is-highlighting')
    else root?.classList.remove('is-highlighting')
  }

  function applyHighlight(
    slug: string,
    adjacency: Map<string, Set<string>>,
    nodeEls: GraphNodeElement[],
    edgeEls: { line: SVGLineElement; source: string; target: string; bidir: boolean }[],
    hoverSlug?: string,
  ) {
    refreshGraphLabels()
    const neighbors = adjacency.get(slug) || new Set<string>()
    const hoverNeighbors: Set<string> = hoverSlug ? (adjacency.get(hoverSlug) || new Set<string>()) : new Set<string>()
    const previous: GraphHighlightSnapshot | null = graphHighlightState
    const next = new Map<string, GraphHighlightState>()
    const nextRings = new Map<string, 'shown' | 'hidden'>()
    const nextEdges = new Map<SVGLineElement, string>()
    const addState = (id: string, nextState: GraphHighlightState) => next.set(id, nextState)

    addState(slug, 'primary')
    for (const neighbor of neighbors) addState(neighbor, 'neighbor')
    if (hoverSlug) {
      addState(hoverSlug, 'primary')
      for (const neighbor of hoverNeighbors) addState(neighbor, 'neighbor')
    }

    const getRadius = (n: GNode) => graphNodeRadius(n.linkCount)
    const desiredNodeState = (node: GNode) => next.get(node.slug) || 'dimmed'
    const graphRoot = (edgeEls[0]?.line.parentElement?.parentElement
      ?? nodeEls[0]?.g.parentElement?.parentElement) as SVGGElement | null
    graphRoot?.classList.add('is-highlighting')
    graphRoot?.classList.remove('is-group-focused')
    const nodeElsBySlug = new Map<string, GraphNodeElement>(nodeEls.map(node => [node.node.slug, node]))
    const contextSlugs = new Set<string>()
    next.forEach((state, slug) => {
      if (state !== 'dimmed') contextSlugs.add(slug)
    })
    if (previous) {
      previous.nodes.forEach((state, slug) => {
        if (state !== 'dimmed' && !contextSlugs.has(slug)) {
          const element = nodeElsBySlug.get(slug)
          if (element?.g.classList.contains('is-highlight-context')) element.g.classList.remove('is-highlight-context')
        }
      })
    }
    for (const slug of contextSlugs) {
      const element = nodeElsBySlug.get(slug)
      if (!element) continue
      element.g.classList.add('is-highlight-context')
    }
    for (const { g, circle, activeRing, node } of nodeEls) {
      const r = getRadius(node)
      const state = desiredNodeState(node)
      next.set(node.slug, state)
      if (state === 'primary') {
        if (previous?.nodes.get(node.slug) !== 'primary') {
          circle.setAttribute('r', String(r + 3))
          circle.setAttribute('stroke-width', '2.5')
        }
      } else if (previous?.nodes.get(node.slug) === 'primary') {
        circle.setAttribute('r', String(r))
        circle.setAttribute('stroke-width', '1.5')
      }

      const ringState = node.slug === graphSelectedSlug.value ? 'shown' : 'hidden'
      nextRings.set(node.slug, ringState)
    }
    if (previous) {
      previous.rings.forEach((ringState, slug) => {
        if (ringState === 'shown' && nextRings.get(slug) !== 'shown') nodeElsBySlug.get(slug)?.activeRing.style.setProperty('opacity', '0')
      })
    }
    nextRings.forEach((ringState, slug) => {
      const element = nodeElsBySlug.get(slug)
      if (ringState === 'shown' && element && previous?.rings.get(slug) !== 'shown') {
        element.activeRing.style.setProperty('opacity', '1')
      }
    })
    const nodeMap = new Map(nodeEls.map(node => [node.node.slug, node.node]))
    const hlColorBySlug = new Map(nodeEls.map(node => [node.node.slug, nodeColorMap[node.node.type] || '#0052d9']))
    for (const e of edgeEls) {
      const sourceState = desiredNodeState(nodeMap.get(e.source)!)
      const targetState = desiredNodeState(nodeMap.get(e.target)!)
      const highlighted = sourceState !== 'dimmed' || targetState !== 'dimmed'
      const driver = sourceState === 'primary' ? e.source : targetState === 'primary' ? e.target : ''
      const edgeState = highlighted ? `hl:${driver}` : 'dimmed'
      nextEdges.set(e.line, edgeState)
      if (previous?.edges.get(e.line) === edgeState) continue
      if (highlighted) {
        if (!e.line.classList.contains('is-highlighted')) e.line.classList.add('is-highlighted')
        e.line.style.setProperty('--graph-highlight-color', hlColorBySlug.get(driver) || '#0052d9')
        setEdgeMarkers(e, '-hl')
      } else if (previous?.edges.get(e.line)?.startsWith('hl:')) {
        e.line.classList.remove('is-highlighted')
        e.line.style.removeProperty('--graph-highlight-color')
        setEdgeMarkers(e)
      }
    }
    graphHighlightState = { nodes: next, rings: nextRings, edges: nextEdges }
  }

  function setEdgeMarkers(e: { line: SVGLineElement; bidir: boolean }, suffix = '') {
    if (!showArrows.value) {
      e.line.removeAttribute('marker-end')
      e.line.removeAttribute('marker-start')
      return
    }
    e.line.setAttribute('marker-end', `url(#arrow-end${suffix})`)
    if (e.bidir) e.line.setAttribute('marker-start', `url(#arrow-start${suffix})`)
    else e.line.removeAttribute('marker-start')
  }

  function clearHighlight(
    nodeEls: GraphNodeElement[],
    edgeEls: { line: SVGLineElement; source: string; target: string; bidir: boolean }[],
  ) {
    const nodeElsBySlug = new Map<string, GraphNodeElement>(nodeEls.map(node => [node.node.slug, node]))
    if (graphSelectedSlug.value) {
      applyHighlight(graphSelectedSlug.value, graphAdjacencyRef, nodeEls, edgeEls)
      return
    }

    refreshGraphLabels()
    const previous: GraphHighlightSnapshot | null = graphHighlightState
    const graphRoot = (edgeEls[0]?.line.parentElement?.parentElement
      ?? nodeEls[0]?.g.parentElement?.parentElement) as SVGGElement | null
    const shouldGroupFocus = graphFocusedSlugs.size > 0
    if (graphGroupMembersDirty) {
      applyGraphGroupClasses(graphRoot, nodeEls, edgeEls)
      graphGroupMembersDirty = false
    }
    graphRoot?.classList.toggle('is-highlighting', shouldGroupFocus)
    graphRoot?.classList.toggle('is-group-focused', shouldGroupFocus)
    const getRadius = (n: GNode) => graphNodeRadius(n.linkCount)
    if (previous) {
      previous.nodes.forEach((state, slug) => {
        if (state === 'dimmed') return
        const element = nodeElsBySlug.get(slug)
        if (!element) return
        element.g.classList.remove('is-highlight-context')
        const r = String(getRadius(element.node))
        element.circle.setAttribute('r', r)
        element.circle.setAttribute('stroke-width', '1.5')
      })
    }

    if (previous) {
      for (const [slug, ringState] of previous.rings) {
        if (ringState !== 'shown') continue
        nodeElsBySlug.get(slug)?.activeRing.style.setProperty('opacity', '0')
      }
    }
    for (const e of edgeEls) {
      if (!previous?.edges.get(e.line)?.startsWith('hl:')) continue
      e.line.classList.remove('is-highlighted')
      e.line.style.removeProperty('--graph-highlight-color')
      setEdgeMarkers(e)
    }
    graphHighlightState = null
  }

  // graphSearchOptions drives the search select dropdown.
  const findGraphNode = (slug: string) => graphNodes.find(n => n.slug === slug)
  const centerViewportOnNode = (node: GNode) => {
    if (graphPanZoomRef && graphRef.value) {
      const w = graphRef.value.clientWidth
      const h = graphRef.value.clientHeight
      const currentScale = graphPanZoomRef.getScale()
      graphPanZoomRef.flyTo(
        w / 2 - node.x * currentScale - 240,
        h / 2 - node.y * currentScale,
      )
    }
  }
  const highlightSelectedNode = (slug: string) => {
    if (graphNodeElsRef.length > 0) {
      applyHighlight(slug, graphAdjacencyRef, graphNodeElsRef, graphEdgeElsRef)
    }
  }
  const updateEntityFrontierElements = (keys: Set<string>) => {
    for (const { g, node } of graphNodeElsRef) {
      const confirmed = keys.has(node.slug)
      const ring = g.querySelector<SVGCircleElement>('.node-expansion-ring')
      if (ring) ring.style.opacity = confirmed ? '0.55' : '0'
      const button = g.querySelector<SVGGElement>('.node-bloom-btn')
      if (button && !confirmed) {
        button.style.opacity = '0'
        button.style.pointerEvents = 'none'
      }
    }
  }
  const dispose = () => {
    disposeGraphPanZoom()
    if (graphHoverLeaveTimer) {
      clearTimeout(graphHoverLeaveTimer)
      graphHoverLeaveTimer = null
    }
    if (graphAnimFrame) {
      cancelAnimationFrame(graphAnimFrame)
      graphAnimFrame = 0
    }
  }

  return {
    renderGraph,
    fitGraphToView,
    focusGraphGroup,
    exitGraphFocus,
    toggleArrows,
    findGraphNode,
    centerViewportOnNode,
    highlightSelectedNode,
    updateEntityFrontierElements,
    dispose,
  }
}
