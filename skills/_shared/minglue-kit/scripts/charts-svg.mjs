import { CHART_TYPES } from './schema.mjs'

const blues = ['#1E5096', '#3578F4', '#0EA5E9', '#253E96', '#042765']
const semantic = { growth: '#F59E0B', up: '#10B981', down: '#EF4444' }
export const PALETTES = {
  light: { ...semantic, bg: '#FFFFFF', ink: '#042765', muted: '#506480', grid: '#DCE3EE', colors: blues },
  dark: { ...semantic, bg: '#040F2A', ink: '#FFFFFF', muted: '#CBDBF4', grid: '#496394', colors: ['#3578F4', '#0EA5E9', '#95C5FF', '#6387F9', '#B1E5FF'] },
  clean: { ...semantic, bg: '#FFFFFF', ink: '#0F2744', muted: '#49617C', grid: '#DCE3EE', colors: ['#0F2744', '#0EA5E9', '#1E5096', '#3578F4', '#253E96'] },
}

export const esc = value => String(value ?? '').replace(/[&<>"']/g, c => ({
  '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
})[c])
const arr = a => Array.isArray(a) ? a : []
const num = v => {
  const n = parseFloat(String(v?.value ?? v?.y ?? v).replaceAll(',', ''))
  return Number.isFinite(n) ? n : 0
}
const label = v => v?.label ?? v?.name ?? v?.title
const fmt = v => String(+v.toFixed(2))
const clamp = (x, min, max) => Math.min(Math.max(min, x), max)
const units = s => [...String(s)].reduce((n, c) => n + (c.codePointAt(0) > 255 ? 2 : 1), 0)
const measure = s => units(s) * 7.6
const rect = (x, y, w, h, color, attrs = '') =>
  `<rect x="${x}" y="${y}" width="${Math.max(0,w)}" height="${Math.max(0,h)}" fill="${color}" ${attrs}/>`
const rule = (x, y, x2, y2, color, attrs = '') =>
  `<line x1="${x}" y1="${y}" x2="${x2}" y2="${y2}" stroke="${color}" ${attrs}/>`
const dot = (x, y, r, color, attrs = '') => `<circle cx="${x}" cy="${y}" r="${r}" fill="${color}" ${attrs}/>`
const text = (x, y, s, fill, anchor = 'middle', attrs = '') =>
  `<text x="${x}" y="${y}" text-anchor="${anchor}" dominant-baseline="central" fill="${fill}" ${attrs}>${esc(s)}</text>`

function wrap(value, width) {
  const chars = [...String(value)]
  let a = '', b = ''
  for (const ch of chars) {
    if (!b && measure(a + ch) <= width) a += ch
    else if (measure(b + ch) <= width) b += ch
    else return [a, b.slice(0, -2) + '…']
  }
  return b ? [a,b] : [a]
}

function rowsOf(c) {
  const data = arr(c.data ?? c.bars ?? c.values ?? c.matrix ?? c.items ?? c.stages ?? c.steps ?? c.points)
  const series = arr(c.series).length && typeof c.series[0] === 'object' ? c.series
    : data[0]?.labels && data[0]?.values ? data : []
  const sets = series.map(s => arr(Array.isArray(s) ? s : s.values ?? s.data))
  const labels = c.labels ?? c.categories ?? c.rowLabels ?? series[0]?.labels ?? []
  const count = Math.max(labels.length, ...(sets.length ? sets.map(s => s.length) : [data.length]))
  const rows = Array.from({ length: count }, (_, i) => {
    const d = sets.length ? sets[0][i] : data[i]
    const pair = Array.isArray(d) && typeof d[0] === 'string'
    const values = sets.length ? sets.map(s => num(s[i]))
      : Array.isArray(d) ? d.slice(pair ? 1 : 0).map(num)
      : Array.isArray(d?.values) ? d.values.map(num) : [num(d?.bar ?? d)]
    const growth = c.line ?? c.growth ?? c.growthRates ?? c.rates ?? c.percentages
    const rate = growth?.[i] ?? growth?.values?.[i] ?? growth?.data?.[i] ?? d?.growth ?? d?.rate ?? d?.line ?? d?.yoy ?? values[1]
    return { name: String(labels[i] ?? label(d) ?? (pair ? d[0] : typeof d === 'string' && !Number.isFinite(+d) ? d : i+1)),
      v: values[0] ?? 0, values, rate: num(rate), raw: d }
  })
  return { rows, series }
}

function cartesian({ c, rows, series, p, color, w, h }) {
  const type = c.type
  const combo = type === 'combo', stack = type === 'stacked_bar'
  const horizontal = ['hbar','diverging_bar','lollipop'].includes(type)
  const trend = ['line','area'].includes(type)
  const unit = c.unit ?? c.suffix ?? ''
  const value = v => fmt(v) + unit
  let total = 0
  const ranges = [0]
  for (const row of rows) {
    if (type === 'waterfall') {
      row.start = row.raw?.total || row.raw?.isTotal ? 0 : total
      total = row.end = row.start + row.v
      ranges.push(row.start, row.end)
    } else if (stack) {
      row.pos = row.values.reduce((s,v) => s + Math.max(v,0), 0)
      row.neg = row.values.reduce((s,v) => s + Math.min(v,0), 0)
      ranges.push(row.pos,row.neg)
    } else ranges.push(...(trend ? row.values : [row.v]))
  }
  let lo = Math.min(...ranges), hi = Math.max(...ranges)
  if (type === 'diverging_bar') { hi = Math.max(-lo,hi); lo = -hi }
  if (hi === lo) hi++
  const pad = {
    left: Math.max(54, ...rows.map(r => Math.min(horizontal ? 226 : 132, measure(r.name)+20)),
      ...[lo,hi,(hi+lo)/2].map(v => measure(value(v))+24)),
    right: combo ? 82 : horizontal ? 80 : 22,
    top: series.length>1 ? 56 : 34, bottom: horizontal ? 34 : 54,
  }
  const { left, top } = pad
  const right = w-pad.right, bottom = h-pad.bottom, height = bottom-top
  const step = (horizontal ? height : right-left) / Math.max(rows.length,1)
  const x = i => left + (i+.5)*step
  const y = v => bottom - height*(combo ? .58 : 1)*(v-lo)/(hi-lo)
  const hx = v => left + 54 + (right-left-54)*(v-lo)/(hi-lo)
  const minRate = Math.min(...rows.map(r => r.rate))
  const maxRate = Math.max(...rows.map(r => r.rate))
  const gy = v => bottom-height*(.66+.26*(maxRate === minRate ? .5 : (v-minRate)/(maxRate-minRate)))
  let out = ''
  if (horizontal) out += rule(hx(0),top,hx(0),bottom,p.grid)
  else {
    for (let i=0; i<=4; i++) {
      const v = lo+(hi-lo)*i/4
      out += rule(left,y(v),right,y(v),p.grid) + text(left-10,y(v),value(v),p.muted,'end')
    }
    if (lo < 0) out += rule(left,y(0),right,y(0),p.muted)
  }
  rows.forEach(({ name,v,values,start,end,pos,neg }, i) => {
    if (horizontal) {
      const cy = top+(i+.5)*step, thick = Math.min(34,step*.56)
      const lines = wrap(name,left-18)
      lines.forEach((s,j) => { out += text(left-12,cy+16*(j-(lines.length-1)/2),s,p.ink,'end') })
      const fill = v < 0 ? p.down : color(0)
      out += type === 'lollipop'
        ? rule(hx(0),cy,hx(v),cy,fill,'stroke-width="3"') + dot(hx(v),cy,7,fill)
        : rect(Math.min(hx(0),hx(v)),cy-thick/2,Math.abs(hx(v)-hx(0)),thick,fill)
      out += text(hx(v)+(v<0?-13:13),cy,value(v),p.ink,v<0?'end':'start')
      return
    }
    out += `<g><title>${esc(name)}</title>`
    wrap(name,step-10).forEach((s,j) => { out += text(x(i),bottom+23+17*j,s,p.muted) })
    out += '</g>'
    if (trend) return
    const bw = Math.min(84, step*.56)
    const block = (a,b,fill) => rect(x(i)-bw/2,Math.min(y(a),y(b)),bw,Math.abs(y(a)-y(b)),fill)
    if (stack) {
      let up=0, down=0
      values.forEach((n,j) => {
        if (n>=0) { out += block(up,up+n,color(j)); up+=n }
        else { out += block(down,down+n,color(j)); down+=n }
      })
      if (pos || !neg) out += text(x(i),y(pos)-13,value(pos),p.ink)
      if (neg) out += text(x(i),y(neg)+12,value(neg),p.ink)
    } else if (type === 'waterfall') {
      if (i) out += rule(x(i-1)+bw/2,y(rows[i-1].end),x(i)-bw/2,y(rows[i-1].end),p.muted,'stroke-dasharray="4 4"')
      out += block(start,end,!start ? color(0) : v<0 ? p.down : p.up)
      out += text(x(i),y(Math.max(start,end))-13,value(v),p.ink)
    } else {
      out += block(0,v,color(0)) + text(x(i),y(v)+(v<0?12:-13),value(v),p.ink,'middle','class="bar-value"')
    }
  })
  if (combo) {
    out += rule(right,bottom-height*.92,right,bottom-height*.66,p.muted)
    for (const v of new Set([minRate,(minRate+maxRate)/2,maxRate])) {
      out += rule(right,gy(v),right+5,gy(v),p.muted)+text(right+10,gy(v),fmt(v)+'%',p.muted,'start')
    }
  }
  if (trend || combo) {
    const count = combo ? 1 : Math.max(...rows.map(r => r.values.length))
    for (let j=0; j<count; j++) {
      const fill = combo ? p.growth : color(j)
      const points = rows.map((r,i) => [x(i),combo ? gy(r.rate) : y(r.values[j] ?? 0)])
      if (type === 'area') out += `<polygon points="${x(0)},${y(0)} ${points.join(' ')} ${x(rows.length-1)},${y(0)}" fill="${fill}" opacity=".16"/>`
      out += `<polyline points="${points.join(' ')}" fill="none" stroke="${fill}" stroke-width="3" stroke-linejoin="round"/>`
      points.forEach(([cx,cy],i) => {
        out += dot(cx,cy,4.5,fill)
        if (combo) out += text(cx,cy-15,fmt(rows[i].rate)+'%',p.ink,'middle','class="growth-value"')
        else if (count === 1) out += text(cx,cy-16,value(rows[i].v),p.ink)
      })
    }
  }
  if (series.length > 1) {
    series.forEach((s,i) => {
      const sx = left+i*(right-left)/series.length
      if (s.name) out += rect(sx,6,10,10,combo && i ? p.growth : color(i))+text(sx+16,11,s.name,p.ink,'start')
    })
  }
  return out
}

function bubblePlot({ c, rows, w, h, p, color }) {
  const points = arr(c.points ?? c.bubbles ?? c.data ?? c.values)
  const axis = key => {
    const vals = points.map(d => num(d[key] ?? d[key === 'x' ? 0 : 1]))
    const min = c[key+'Min'] ?? Math.min(0,...vals)
    const max = c[key+'Max'] ?? (Math.max(...vals)<=1 ? 1 : Math.max(100,...vals))
    return v => clamp((num(v)-min)/(max-min || 1),0,1)
  }
  const fx = axis('x'), fy = axis('y')
  const bubbles = points.map((d,i) => ({
    x: 44+(w-88)*fx(d.x ?? d[0]), y: h-58-(h-116)*fy(d.y ?? d[1]),
    r: clamp(num(d.r ?? d.size ?? d.radius ?? 12),4,26),
    name: label(d) ?? d[2] ?? rows[i]?.name ?? String(i+1),
  }))
  const occupied = bubbles.map(({ x,y,r }) => [x-r,y-r,x+r,y+r])
  const free = (box, avoidAxes = false) => box[0]>=3 && box[1]>=3 && box[2]<=w-3 && box[3]<=h-3 &&
    (!avoidAxes || ((box[3]<h/2-4 || box[1]>h/2+4) && (box[2]<w/2-4 || box[0]>w/2+4))) &&
    occupied.every(b => box[2]+3<b[0] || b[2]+3<box[0] || box[3]+3<b[1] || b[3]+3<box[1])
  let out = rule(w/2,28,w/2,h-28,p.muted)+rule(20,h/2,w-20,h/2,p.muted)
  const corners = c.quadrants ?? c.cornerLabels ?? c.quadrantLabels ?? []
  const names = Array.isArray(corners) ? corners : ['tl','tr','bl','br'].map(k => corners[k])
  names.slice(0,4).forEach((item,i) => {
    if (!item) return
    const s = wrap(label(item) ?? item,w/2-40)[0]
    const y = i<2 ? 15 : h-15, x = i%2 ? w-14 : 14
    occupied.push([i%2 ? x-measure(s) : x,y-10,i%2 ? x : x+measure(s),y+10])
    out += text(x,y,s,p.muted,i%2?'end':'start')
  })
  for (const [s,x,y] of [[c.xLabel ?? c.xAxis,w-80,h/2-16],[c.yLabel ?? c.yAxis,w/2,15]]) {
    if (typeof s !== 'string') continue
    const half = measure(s)/2+4
    const cx = clamp(x,half+4,w-half-4)
    occupied.push([cx-half,y-10,cx+half,y+10])
    out += text(cx,y,s,p.muted)
  }
  bubbles.forEach(({x,y,r},i) => { out += dot(x,y,r,color(i),'fill-opacity=".82"') })
  for (const {x,y,r,name} of bubbles) {
    const s = wrap(name,w/2-20)[0], half = measure(s)/2+5
    const box = (cx,cy) => [cx-half,cy-10,cx+half,cy+10]
    const candidates = [
      box(x,y+r+16),box(x,y-r-16),box(x-r-half-6,y),box(x+r+half+6,y),
    ]
    let choice = candidates.find(b => free(b, true)) ?? candidates.find(b => free(b, false))
    if (!choice) {
      // Expand around a cluster before resorting to a clamped position.
      for (let dist=24; !choice && dist<w; dist+=12) {
        for (let i=0; i<16; i++) {
          const b = box(x+dist*Math.cos(i*Math.PI/8),y+dist*Math.sin(i*Math.PI/8))
          if (free(b, true)) { choice=b; break }
        }
      }
      for (let dist=24; !choice && dist<w; dist+=12) {
        for (let i=0; i<16; i++) {
          const b = box(x+dist*Math.cos(i*Math.PI/8),y+dist*Math.sin(i*Math.PI/8))
          if (free(b, false)) { choice=b; break }
        }
      }
      choice ??= box(clamp(x,half+4,w-half-4),clamp(y+r+16,14,h-14))
      out += rule(x,y,choice[0]+half,choice[1]+10,p.muted,'opacity=".55"')
    }
    occupied.push(choice)
    out += text(choice[0]+half,choice[1]+10,s,p.ink,'middle',`style="paint-order:stroke;stroke:${p.bg};stroke-width:4px;stroke-linejoin:round" class="bubble-label"`)
  }
  return out
}

const tau = 2*Math.PI
function radial({ c, rows, w, h, p, color }) {
  const gauge = c.type === 'ring_gauge'
  const cx = gauge ? w/2 : w*.32, cy = h/2
  const r = Math.min(h*.39,w*(gauge ? .39 : .23))
  const sum = rows.reduce((s,d) => s+Math.max(0,d.v),0)
  const max = Math.max(1,...rows.map(d => d.v))
  const polar = (a,radius) => [cx+Math.sin(a)*radius,cy-Math.cos(a)*radius]
  const ring = (start,end,fill) => `<circle cx="${cx}" cy="${cy}" r="${r}" fill="none" stroke="${fill}" stroke-width="${r*.19}" pathLength="1" stroke-dasharray="${end-start} 1" stroke-dashoffset="${-start}" transform="rotate(-90 ${cx} ${cy})"/>`
  if (gauge) {
    const v = num(c.value ?? rows[0]?.v), limit = num(c.max) || 100
    return ring(0,1,p.grid)+ring(0,clamp(v/limit,0,1),color(1))+
      text(cx,cy-10,fmt(v)+(c.unit ?? '%'),p.ink,'middle','font-size="42" font-weight="700"')+
      text(cx,cy+30,c.label ?? rows[0]?.name ?? '',p.muted)
  }
  const n = rows.length
  if (c.type === 'radar') {
    const polygon = (points,stroke,fill='none') => `<polygon points="${points.join(' ')}" stroke="${stroke}" fill="${fill}" fill-opacity=".19" stroke-width="2"/>`
    const ox = w/2-cx
    const pos = (i,q) => polar(tau*i/n,r*q)
    let out = `<g transform="translate(${ox} 0)">`
    for (let j=1; j<=4; j++) out += polygon(rows.map((_,i) => pos(i,j/4)),p.grid)
    rows.forEach((d,i) => {
      const [x,y] = pos(i,1.15)
      out += rule(cx,cy,...pos(i,1),p.grid)+text(x,y,d.name,p.ink,Math.abs(x-cx)<1?'middle':x>cx?'start':'end')
    })
    const peak = num(c.max) || Math.max(max,...rows.flatMap(d => d.values))
    for (let j=0; j<Math.max(...rows.map(d => d.values.length)); j++) {
      out += polygon(rows.map((d,i) => pos(i,clamp((d.values[j] ?? 0)/peak,0,1))),color(j),color(j))
    }
    return out+'</g>'
  }
  let offset = 0, out = ''
  if (c.type === 'donut') out += ring(0,1,p.grid)+text(cx,cy,c.centerLabel ?? c.center ?? fmt(sum),p.ink,'middle','font-size="27" font-weight="700"')
  rows.forEach(({name,v},i) => {
    if (c.type === 'donut') {
      const next = offset+Math.max(v,0)/(sum||1)
      out += ring(offset,next,color(i))
      offset = next
    } else {
      const radius = r*Math.sqrt(Math.max(0,v)/max)
      const a = tau*i/n, b = tau*(i+1)/n-.018
      out += `<path d="M${cx},${cy} L${polar(a,radius)} A${radius},${radius} 0 ${n===1?1:0} 1 ${polar(b,radius)} Z" fill="${color(i)}"/>`
    }
    const y = cy+(i-(n-1)/2)*Math.min(40,(h-20)/n)
    out += rect(w*.64,y-6,12,12,color(i))+text(w*.64+22,y,name,p.ink,'start')+text(w-22,y,fmt(v)+(c.unit??''),p.ink,'end')
  })
  return out
}

function matrix({ c, rows, w, h, p, color }) {
  const n = rows.length
  const cols = c.columns ?? c.xLabels ?? c.colLabels ?? []
  const m = Math.max(1,cols.length,...rows.map(r => r.values.length))
  const step = (h-54)/n, cell = (w-164)/m
  const max = num(c.max) || Math.max(1,...rows.flatMap(d => d.values))
  let out = ''
  if (c.type === 'value_chain') {
    const dx = (w-28)/n
    rows.forEach((d,i) => {
      const x = i*dx+5, y = h/2
      out += `<polygon points="${x},${y-56} ${x+dx-5},${y-56} ${x+dx+15},${y} ${x+dx-5},${y+56} ${x},${y+56} ${x+20},${y}" fill="${color(i)}"/>`
      wrap(d.name,dx-34).forEach((s,j) => { out += text(x+dx/2+8,y-12+17*j,s,'white') })
      if (d.raw?.value != null || typeof d.raw === 'number') out += text(x+dx/2+8,y+27,fmt(d.v),'white')
    })
    return out
  }
  if (['heatmap','harvey'].includes(c.type)) cols.forEach((s,j) => {
    out += text(150+cell*(j+.5),20,label(s) ?? s,p.muted)
  })
  rows.forEach(({v,values,name},i) => {
    const y = 40+step*(i+.5)
    if (c.type === 'funnel') {
      const a = Math.max(24,Math.max(0,v)/max*w*.29)
      const b = Math.max(24,Math.max(0,rows[i+1]?.v ?? v*.8)/max*w*.29)
      const x = w*.33, t = y-step*.46, u = y+step*.46
      out += `<polygon points="${x-a},${t} ${x+a},${t} ${x+b},${u} ${x-b},${u}" fill="${color(i)}"/>`
      out += text(w*.67,y,name,p.ink,'start')+text(w-12,y,fmt(v)+(c.unit??''),p.ink,'end')
      return
    }
    out += text(136,y,c.yLabels?.[i] ?? c.rowLabels?.[i] ?? name,p.ink,'end')
    values.forEach((v,j) => {
      const x = 150+cell*(j+.5), f = clamp(v/max,0,1)
      if (c.type === 'harvey') {
        const r = Math.min(cell*.35,step*.36,24)
        out += dot(x,y,r,'none',`stroke="${p.ink}" stroke-width="2"`)
        out += `<circle cx="${x}" cy="${y}" r="${r/2}" fill="none" stroke="${p.ink}" stroke-width="${r}" pathLength="1" stroke-dasharray="${f} 1" transform="rotate(-90 ${x} ${y})"/>`
      } else {
        out += rect(x-cell/2+2,y-step/2+2,cell-4,step-4,color(0),`opacity="${.08+.92*f}"`)
        out += text(x,y,fmt(v),f>.55?'white':p.ink)
      }
    })
  })
  return out
}

export function renderChart(c, tone='light', profileId='zh-light') {
  if (!CHART_TYPES.includes(c?.type)) throw new TypeError(`Unknown chart type: ${c?.type}`)
  const p = tone === 'dark' ? PALETTES.dark : profileId === 'executive-clean' ? PALETTES.clean : PALETTES.light
  const color = i => p.colors[i%p.colors.length]
  const { rows, series } = rowsOf(c)
  const horizontal = ['hbar','diverging_bar','lollipop','heatmap','harvey','funnel'].includes(c.type)
  // Reserve enough width to fit two complete lines for typical long category names.
  const category = ['bar','stacked_bar','line','combo','waterfall','area'].includes(c.type)
  const slot = category ? Math.max(80,...rows.map(r=>Math.min(210,Math.ceil(units(r.name)/4)*15.2+12))) : 80
  const w = c.type==='ring_gauge' ? 410 : c.compact ? 560 :
    c.wide && category ? Math.ceil(Math.max(1120,rows.length*slot+240)) :
    horizontal ? 820 : Math.ceil(Math.max(820,rows.length*slot+240))
  const h = horizontal ? Math.max(410,rows.length*44+72) : c.wide && category ? 310 : 410
  const plot = c.type === 'quadrant' ? bubblePlot :
    ['donut','rose','ring_gauge','radar'].includes(c.type) ? radial :
    ['heatmap','harvey','value_chain','funnel'].includes(c.type) ? matrix : cartesian
  const body = rows.length || ['quadrant','ring_gauge'].includes(c.type) ? plot({ c,rows,series,p,color,w,h }) : ''
  return `<svg xmlns="http://www.w3.org/2000/svg" class="ml-chart-svg" viewBox="0 0 ${w} ${h}" width="100%" height="100%" preserveAspectRatio="xMidYMid meet" role="img" aria-label="${esc(c.title ?? c.type)}" font-size="12.5" style="font-variant-numeric:tabular-nums">${body}</svg>`
}

const build = type => (chart, tone, profileId) => renderChart({ ...chart, type },tone,profileId)
export const [bar, stacked_bar, hbar, diverging_bar, lollipop, line, area, combo, waterfall,
  donut, rose, quadrant, radar, funnel, heatmap, ring_gauge, value_chain, harvey] = CHART_TYPES.map(build)
