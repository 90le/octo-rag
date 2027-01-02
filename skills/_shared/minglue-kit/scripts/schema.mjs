export const LAYOUTS = Object.freeze([
  'cover', 'toc', 'section', 'summary_cta', 'closing', 'kpi_hero', 'kpi_rings',
  'chart_focus', 'dual_chart', 'quadrant', 'funnel_process', 'table_clean',
  'architecture', 'process_chevron', 'ecosystem_hub', 'pyramid', 'org_tree',
  'timeline', 'pillars', 'scorecard', 'comparison', 'device_showcase',
  'split_visual', 'case_study', 'raw',
  'bento', 'magazine_split', 'case_showcase', 'executive_dashboard', 'dense_matrix',
  'thesis_hero', 'logo_proof', 'visual_gallery', 'roadmap_gantt',
])
export const CHART_TYPES = Object.freeze([
  'bar', 'stacked_bar', 'hbar', 'diverging_bar', 'lollipop', 'line', 'area',
  'combo', 'waterfall', 'donut', 'rose', 'quadrant', 'radar', 'funnel',
  'heatmap', 'ring_gauge', 'value_chain', 'harvey', 'bullet_bar', 'slope', 'gantt',
])
export const PROFILES = Object.freeze(['zh-light', 'zh-dark', 'en-light', 'en-dark', 'executive-clean'])

export const DECK_TYPES = Object.freeze(['executive-decision', 'client-proposal', 'business-review', 'product-keynote', 'deep-research'])
export const DENSITIES = Object.freeze(['impact', 'balanced', 'dense'])
export const PALETTE_MODES = Object.freeze(['minglue-editorial', 'minglue-vivid', 'minglue-warm', 'executive-clean'])
const surfaces = ['plain','tint','navy','accent','outline','bleed']
const kinds = ['kpi_strip','chart','image','image_slot','table','thesis_list','callout','quote','diagram','logo_wall','svg']
const categories = ['photo','product-ui','team','logo-wall','diagram','scene']
const record = v => v && typeof v === 'object' && !Array.isArray(v)

export function inferDensity(s) {
  if (['cover','section','closing','thesis_hero'].includes(s.layout)) return 'impact'
  if (['executive_dashboard','dense_matrix','roadmap_gantt'].includes(s.layout) ||
      (s.layout==='bento' && s.zones?.length>=4)) return 'dense'
  return 'balanced'
}

export function inferRole(layout) {
  return ['cover','toc','section','closing'].includes(layout) ? layout : 'content'
}

const internal = /res(?:ource)?:\/\/|sandbox:\/workspace\//i
function scan(value, path, errors) {
  if (typeof value === 'string' && internal.test(value)) {
    errors.push(`${path}: internal handle detected. Replace with public text or an approved image path.`)
  } else if (value && typeof value === 'object') {
    for (const [key, item] of Object.entries(value)) {
      if (internal.test(key)) errors.push(`${path}: internal handle in field name.`)
      else scan(item, `${path}.${key}`, errors)
    }
  }
}

function normalizeSlot(value, path, errors) {
  const slot = typeof value==='string' ? {subject:value} : value
  if (!record(slot)) {
    errors.push(`${path}: expected an image slot object.`)
    return
  }
  slot.subject ??= '主题配图'
  slot.ratio ??= '16:9'
  slot.category ??= 'photo'
  slot.guidance ??= `建议置入 ${slot.ratio} 高清图片`
  if (!categories.includes(slot.category)) errors.push(`${path}.category: unknown image category.`)
  if (typeof slot.ratio!=='string' || !/^[1-9]\d*:[1-9]\d*$/.test(slot.ratio)) errors.push(`${path}.ratio: use width:height.`)
  for (const key of ['subject','guidance']) {
    if (typeof slot[key]!=='string') errors.push(`${path}.${key}: expected text.`)
  }
  return slot
}

// Reserve explicitly positioned rectangles first, then pack shorthand spans in row order.
function normalizeZones(zones, at, errors, checkChart) {
  if (!Array.isArray(zones) || !zones.length) {
    errors.push(`${at}.zones: expected a non-empty array.`)
    return
  }
  const occupied = new Set()
  const pending = []
  zones.forEach((z,i)=>{
    const key = `zones[${i}]`, path = `${at}.${key}`
    if (!record(z)) return errors.push(`${path}: expected a zone object.`)
    z.surface ??= 'tint'
    if (!surfaces.includes(z.surface)) errors.push(`${path}.surface: unknown surface.`)
    if (!kinds.includes(z.kind)) errors.push(`${path}.kind: unknown primitive.`)
    if (z.kind==='chart' || z.chart!=null) checkChart(z.chart,key+'.chart')
    if (z.kind==='image_slot' && z.imageSlot==null) {
      const {subject,guidance,ratio,category} = z
      z.imageSlot = {subject:subject ?? z.title,guidance,ratio,category}
    }
    if (z.imageSlot!=null) z.imageSlot = normalizeSlot(z.imageSlot,path+'.imageSlot',errors)
    function axis(name, limit, fallback) {
      const pair = z[name] ?? [1,z[name+'Span'] ?? fallback]
      if (!Array.isArray(pair) || pair.length!==2 || !pair.every(n=>Number.isInteger(n) && n>0) || pair[0]+pair[1]>limit+1) {
        errors.push(`${path}.${name}: expected [start, span] within 1..${limit}.`)
        return
      }
      return pair
    }
    const col = axis('col',12,12), row = axis('row',6,zones.length===1?6:1)
    if (!col || !row) return
    function place() {
      for (let y=row[0]; y<=(z.row ? row[0] : 7-row[1]); y++) {
        for (let x=col[0]; x<=(z.col ? col[0] : 13-col[1]); x++) {
          const cells = Array.from({length:row[1]*col[1]},(_,j)=>(y+Math.floor(j/col[1]))*12+x+j%col[1])
          if (cells.some(n=>occupied.has(n))) continue
          cells.forEach(n=>occupied.add(n))
          z.col = [x,col[1]]
          z.row = [y,row[1]]
          return
        }
      }
      errors.push(`${path}: no free space in the 12 × 6 grid or overlapping zones.`)
    }
    if (z.row && z.col) place()
    else pending.push(place)
  })
  pending.forEach(place=>place())
}

export function normalizeSpec(rawSpec) {
  const errors = [], warnings = []
  const spec = structuredClone(rawSpec && typeof rawSpec === 'object' && !Array.isArray(rawSpec) ? rawSpec : {})
  scan(spec, 'deck', errors)
  spec.deckType ??= DECK_TYPES[0]
  if (!DECK_TYPES.includes(spec.deckType)) errors.push('Unknown deckType.')
  spec.profile ??= 'zh-light'
  spec.palette ??= spec.profile === 'executive-clean' ? 'executive-clean' : 'minglue-editorial'
  if (!PALETTE_MODES.includes(spec.palette)) errors.push(`Unknown palette. Choose ${PALETTE_MODES.join(', ')}.`)
  spec.credit = spec.credit !== false
  spec.reveal = spec.reveal === true
  if (!PROFILES.includes(spec.profile)) errors.push(`Unknown profile. Choose ${PROFILES.join(', ')}.`)
  if (!Array.isArray(spec.slides) || !spec.slides.length) {
    errors.push('slides must be a non-empty array.')
    spec.slides = []
  }
  const reserved = new Set(spec.slides.map(s => s?.id))
  const used = new Set()
  let previous, streak = 0
  spec.slides.forEach((slide, i) => {
    const at = `slides[${i}]`
    if (!slide || typeof slide !== 'object' || Array.isArray(slide)) {
      errors.push(`${at}: expected a slide object.`)
      return
    }
    const { layout } = slide
    if (!LAYOUTS.includes(layout)) errors.push(`${at}.layout: unknown layout. Choose ${LAYOUTS.join(', ')}.`)
    slide.density ??= inferDensity(slide)
    if (!DENSITIES.includes(slide.density)) errors.push(`${at}.density: unknown density.`)
    slide.role ??= inferRole(layout)
    slide.variant ??= layout==='cover' ? 'minglue-classic' : layout==='section' ? 'minglue-dark' : 'default'
    for (const key of ['role','variant']) {
      if (typeof slide[key]!=='string' || !slide[key].trim()) errors.push(`${at}.${key}: expected non-empty text.`)
      else slide[key] = slide[key].trim()
    }
    if (typeof slide.soWhat==='string') slide.soWhat = {title:slide.soWhat.trim()}
    if (slide.soWhat!=null && (!record(slide.soWhat) ||
        ![slide.soWhat.title,slide.soWhat.description].some(v=>typeof v==='string' && v.trim()) ||
        [slide.soWhat.title,slide.soWhat.description].some(v=>v!=null && typeof v!=='string'))) {
      errors.push(`${at}.soWhat: expected text or {title, description}.`)
    }
    for (const key of ['imageSlot','mobileImageSlot']) {
      if (slide[key]!=null) slide[key] = normalizeSlot(slide[key],at+'.'+key,errors)
    }
    if (Array.isArray(slide.frames)) slide.frames.forEach((frame,j)=>{
      if (frame?.imageSlot!=null) frame.imageSlot = normalizeSlot(frame.imageSlot,`${at}.frames[${j}].imageSlot`,errors)
    })
    if (layout==='bento' || slide.zones!=null) normalizeZones(slide.zones,at,errors,checkChart)
    if (slide.tone != null && !['light', 'dark'].includes(slide.tone)) errors.push(`${at}.tone: use light or dark.`)
    if (layout === 'summary_cta' && !slide.title) slide.title = slide.headline
    if (layout === 'chart_focus' && !slide.chart && slide.chartType) {
      const { chartType:type, labels, data, bars, values, series, line, unit, highlight, benchmark, callout, width, height, editableChart } = slide
      slide.chart = { type, labels, data:data ?? bars ?? values, series, line, unit, highlight, benchmark, callout, width, height, editableChart }
    }
    if (layout === 'chart_focus' && !slide.chart) warnings.push(`${at}.chart: supply a chart with type and data.`)
    if (layout === 'pillars') {
      slide.items ??= slide.pillars ?? slide.cards ?? []
      slide.pillars ??= slide.items
    }
    if (!slide.id) {
      const base = String(slide.title || '').toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-|-$/g, '') || `slide-${i+1}`
      slide.id = base
      let n = 2
      while (reserved.has(slide.id) || used.has(slide.id)) slide.id = `${base}-${n++}`
    }
    if (typeof slide.id !== 'string' || used.has(slide.id)) errors.push(`${at}.id: supply a unique string or omit it.`)
    used.add(slide.id)
    streak = previous === layout ? streak + 1 : 1
    previous = layout
    if (streak === 3 && layout !== 'raw' && layout !== 'bento') warnings.push(`${at}: 3 consecutive ${layout} slides. Consider varying the layout.`)

    function checkChart(chart, key, fallback) {
      if (!chart || typeof chart !== 'object' || Array.isArray(chart)) {
        errors.push(`${at}.${key}: expected a chart object.`)
        return
      }
      chart.type ??= fallback
      if (!CHART_TYPES.includes(chart.type)) {
        errors.push(`${at}.${key}.type: unknown chart type. Choose ${CHART_TYPES.join(', ')}.`)
      }
      if (chart.data == null && (chart.bars ?? chart.values) != null) chart.data = chart.bars ?? chart.values
    }
    for (const key of ['chart', 'leftChart', 'rightChart', 'chart1', 'chart2', 'chartA', 'chartB']) {
      if (slide[key] != null) checkChart(slide[key], key, { quadrant: 'quadrant', funnel_process: 'funnel' }[layout])
    }
    if (slide.charts != null) {
      if (!Array.isArray(slide.charts)) errors.push(`${at}.charts must be an array.`)
      else slide.charts.forEach((c, j) => checkChart(c, `charts[${j}]`))
    }
  })
  return { spec, warnings, errors }
}
