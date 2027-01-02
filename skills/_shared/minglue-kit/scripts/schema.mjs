export const LAYOUTS = Object.freeze([
  'cover', 'toc', 'section', 'summary_cta', 'closing', 'kpi_hero', 'kpi_rings',
  'chart_focus', 'dual_chart', 'quadrant', 'funnel_process', 'table_clean',
  'architecture', 'process_chevron', 'ecosystem_hub', 'pyramid', 'org_tree',
  'timeline', 'pillars', 'scorecard', 'comparison', 'device_showcase',
  'split_visual', 'case_study', 'raw',
])
export const CHART_TYPES = Object.freeze([
  'bar', 'stacked_bar', 'hbar', 'diverging_bar', 'lollipop', 'line', 'area',
  'combo', 'waterfall', 'donut', 'rose', 'quadrant', 'radar', 'funnel',
  'heatmap', 'ring_gauge', 'value_chain', 'harvey',
])
export const PROFILES = Object.freeze(['zh-light', 'zh-dark', 'en-light', 'en-dark', 'executive-clean'])

function scan(value, path, errors) {
  if (typeof value === 'string') {
    const text = value.replace(/data:image\/[\w.+-]+(?:;[\w=.-]+)*,[^\s"'<>)]*/gi, '')
    if (/res(?:ource)?:\/\/|sandbox:\/workspace\//i.test(text)) {
      errors.push(`${path}: internal handle detected. Replace with public text or an approved image path.`)
    }
  } else if (value && typeof value === 'object') {
    for (const [key, item] of Object.entries(value)) scan(item, `${path}.${key}`, errors)
  }
}

export function normalizeSpec(rawSpec) {
  const errors = [], warnings = []
  const spec = structuredClone(rawSpec && typeof rawSpec === 'object' && !Array.isArray(rawSpec) ? rawSpec : {})
  scan(spec, 'deck', errors)
  spec.profile ??= 'zh-light'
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
    if (!LAYOUTS.includes(layout)) errors.push(`${at}.layout: unknown layout "${layout}". Choose ${LAYOUTS.join(', ')}.`)
    if (slide.tone != null && !['light', 'dark'].includes(slide.tone)) errors.push(`${at}.tone: use light or dark.`)
    if (layout === 'summary_cta' && !slide.title) slide.title = slide.headline
    if (layout === 'chart_focus' && !slide.chart && slide.chartType) {
      const { chartType:type, labels, data, bars, values, series, line, unit } = slide
      slide.chart = { type, labels, data:data ?? bars ?? values, series, line, unit }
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
    if (streak === 3 && layout !== 'raw') warnings.push(`${at}: 3 consecutive ${layout} slides. Consider varying the layout.`)

    function checkChart(chart, key, fallback) {
      if (!chart || typeof chart !== 'object' || Array.isArray(chart)) {
        errors.push(`${at}.${key}: expected a chart object.`)
        return
      }
      chart.type ??= fallback
      if (!CHART_TYPES.includes(chart.type)) {
        errors.push(`${at}.${key}.type: unknown chart type "${chart.type}". Choose ${CHART_TYPES.join(', ')}.`)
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
