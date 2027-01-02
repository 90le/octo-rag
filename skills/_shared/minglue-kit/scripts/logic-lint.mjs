import { DECK_TYPES, inferDensity, inferRole } from './schema.mjs'

const advice = {
  WEAK_ACTION_TITLE:'用含判断、行动或数字的标题概括本页结论。',
  FLAT_DENSITY_RHYTHM:'在连续分析页之间安排一页核心结论或视觉冲击页，拉开疏密节奏。',
  LAYOUT_STREAK:'相邻页采用不同版式与构图骨架，突出论证推进。',
  NO_VISUAL_IMAGERY:'整套演示缺少图表、信息图或视觉图表达，建议把关键论据升级为数据图、架构/生态图或按需配图。',
  MISSING_PROOF_FOOTER:'补充关键结论、行动建议或数据来源。',
  UNVARIED_CHARTS:'按比较、趋势或目标达成等问题选择不同图表，避免全篇单一柱图。',
}
function weakTitle(value) {
  const title = String(value ?? '').trim()
  if (/^(背景|目录|架构|总结|数据分析|产品介绍|核心优势|概述|现状|市场分析|解决方案|overview|summary|architecture|background|agenda|introduction|data analysis|product overview|conclusion)$/i.test(title)) return true
  return /^\p{Script=Han}{1,5}$/u.test(title) &&
    !/增|降|升|减|超|达|快|慢|高|低|强|弱|优|劣|需|应|要|是|比|将|让|破|抢|赢|转|提|扩|推|建|启|稳|好|差|涨|跌|领先|落后|改善|翻倍|扭亏|持平|回暖|加速|放缓|收窄|复苏|[零一二三四五六七八九十百千万亿]/.test(title)
}

// Accept both draft and normalized specs. Count the rendered charts once, even for aliases.
function chartTypes(s) {
  if (s.layout==='roadmap_gantt') return ['gantt']
  if (s.layout==='kpi_rings') return [...(s.kpis ?? s.metrics ?? s.items ?? []).map(()=>'ring_gauge'),s.chart?.type].filter(Boolean)
  const charts = s.charts ?? [s.chart,s.leftChart ?? s.chart1 ?? s.chartA,s.rightChart ?? s.chart2 ?? s.chartB]
  const types = charts.map(c=>c?.type).filter(Boolean)
  const fallback = s.chartType ?? ({quadrant:'quadrant',funnel_process:'funnel',chart_focus:'bar'})[s.layout]
  if (!types.length && fallback) types.push(fallback)
  for (const z of s.zones ?? []) if (z.chart?.type) types.push(z.chart.type)
  return types
}

export function lintDeckLogic(spec) {
  const slides = spec.slides ?? []
  const issues = [], types = new Set(), densities = new Set()
  const visualCoverage = {totalSlides:slides.length,imageCount:0,imageSlotCount:0,chartCount:0,
    chartTypes:[],densityCounts:{impact:0,balanced:0,dense:0}}
  function issue(code, slideId, severity='warn') {
    issues.push({...(slideId ? {slideId} : {}),code,severity,message:advice[code]})
  }
  let prevLayout, prevDensity, streak = 0, flat = false
  const rhythm = slides.map((s,i)=>{
    const layout = s.layout, id = s.id ?? `slide-${i+1}`
    const density = s.density ?? inferDensity(s), role = s.role ?? inferRole(layout)
    const content = !['cover','section','closing','toc'].includes(layout)
    if (content) {
      densities.add(density)
      if (weakTitle(s.title ?? s.headline)) issue('WEAK_ACTION_TITLE',id)
    }
    streak = prevDensity===density ? streak+1 : 1
    flat ||= streak>=4
    if (layout===prevLayout && layout!=='bento') issue('LAYOUT_STREAK',id,'info')
    prevLayout = layout
    prevDensity = density
    visualCoverage.densityCounts[density]++
    const charts = chartTypes(s)
    charts.forEach(t=>types.add(t))
    visualCoverage.chartCount += charts.length
    if ((density==='dense' || charts.length) && !s.soWhat && !s.insight && !s.source?.length) issue('MISSING_PROOF_FOOTER',id)
    let images = 0, slots = 0
    function visit(node) {
      if (!node || typeof node!=='object') return
      if (node.kind==='image_slot' && !node.imageSlot) slots++
      for (const [key,v] of Object.entries(node)) {
        if (!v) continue
        if (/^(imagePath|screenshotPath|mobileScreenshotPath|avatarPath|visualPath)$/i.test(key) || (key==='path' && node.kind==='image')) images++
        else if (key==='imageSlot' || key==='mobileImageSlot') slots++
        else if (typeof v==='object' && key!=='chart' && key!=='charts') visit(v)
      }
    }
    visit(s)
    visualCoverage.imageCount += images
    visualCoverage.imageSlotCount += slots
    return {id,layout,density,role,hasVisual:!!(images+slots),hasChart:!!charts.length}
  })
  visualCoverage.chartTypes = [...types]
  if (slides.length>=6 && (densities.size===1 || flat)) issue('FLAT_DENSITY_RHYTHM')
  const hasDiagramLayout = slides.some(s => ['architecture','ecosystem_hub','roadmap_gantt','pyramid','org_tree','process_chevron','bento','executive_dashboard'].includes(s.layout))
  if (slides.length>=8 && !visualCoverage.imageCount && !visualCoverage.imageSlotCount && !visualCoverage.chartCount && !hasDiagramLayout) issue('NO_VISUAL_IMAGERY')
  if (visualCoverage.chartCount>=4 && types.size===1) issue('UNVARIED_CHARTS',null,'info')
  const recommendations = [...new Set(issues.map(i=>i.message))]
  const score = Math.max(0,100-issues.reduce((n,i)=>n+(i.severity==='warn'?5:2),0))
  return {score,deckType:spec.deckType ?? DECK_TYPES[0],rhythm,visualCoverage,issues,recommendations}
}
