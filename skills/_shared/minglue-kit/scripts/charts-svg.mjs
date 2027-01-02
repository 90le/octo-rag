import { CHART_TYPES } from './schema.mjs'

// Agency-grade harmonic palettes: Minglue Royal Blue as spine + complementary Teal, Amber Gold, Indigo, Emerald, Coral.
const editorial = ['#2563EB', '#0D9488', '#D97706', '#4F46E5', '#059669', '#E11D48']
const semantic = { growth: '#D97706', growthBright: '#F59E0B', up: '#059669', down: '#E11D48', amber: '#D97706', amberSoft: '#FEF3C7', amberInk: '#92400E', navy: '#0B224D' }
export const PALETTES = {
  light: { ...semantic, bg: '#FFFFFF', ink: '#071A3E', muted: '#526580', grid: '#E2E8F0', dim: '#CBD5E1', colors: editorial },
  dark: { ...semantic, growth: '#FBBF24', growthBright: '#FCD34D', up: '#34D399', down: '#FB7185', amber: '#FBBF24', amberSoft: '#452C0A', amberInk: '#FDE68A', navy: '#1D4ED8', bg: '#061533', ink: '#FFFFFF', muted: '#C8DBF5', grid: '#2A4370', dim: '#36507D', colors: ['#38BDF8', '#2DD4BF', '#FBBF24', '#818CF8', '#34D399', '#FB7185'] },
  clean: { ...semantic, bg: '#FFFFFF', ink: '#0F2744', muted: '#4B6079', grid: '#E2E8F0', dim: '#CBD5E1', colors: ['#0F2744', '#0D9488', '#D97706', '#4338CA', '#059669', '#E11D48'] },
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
  const rows = Array.from({ length: c.type==='slope' ? data.length : count }, (_, i) => {
    const d = sets.length ? sets[0][i] : data[i]
    const pair = Array.isArray(d) && typeof d[0] === 'string'
    const values = sets.length ? sets.map(s => num(s[i]))
      : Array.isArray(d) ? d.slice(pair ? 1 : 0).map(num)
      : Array.isArray(d?.values) ? d.values.map(num) : [num(d?.bar ?? d)]
    const growth = c.line ?? c.growth ?? c.growthRates ?? c.rates ?? c.percentages
    const rate = growth?.[i] ?? growth?.values?.[i] ?? growth?.data?.[i] ?? d?.growth ?? d?.rate ?? d?.line ?? d?.yoy ?? values[1]
    return { name: String((c.type==='slope' ? null : labels[i]) ?? label(d) ?? (pair ? d[0] : typeof d === 'string' && !Number.isFinite(+d) ? d : i+1)),
      v: values[0] ?? 0, values, rate: num(rate), raw: d }
  })
  return { rows, series }
}

function cartesian({ c, rows, series, p, color, focus, axes, w, h }) {
  const type = c.type
  const combo = type === 'combo', stack = type === 'stacked_bar'
  const horizontal = ['hbar','diverging_bar','lollipop'].includes(type)
  const trend = ['line','area'].includes(type)
  const unit = c.unit ?? c.suffix ?? ''
  const value = v => fmt(v) + unit
  let total = 0
  const ranges = c.benchmark ? [0,num(c.benchmark.value)] : [0]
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
    top: series.length>1 ? 56 : 34, bottom: horizontal ? 34 : lo<0 ? 68 : 54,
  }
  if (!horizontal && c.benchmark) {
    // A dedicated gutter beyond the secondary axis keeps the target label clear of ticks.
    const gutter = Math.min(w*.22,measure(c.benchmark.label ?? c.benchmark.value)+22)
    pad.right += gutter
    axes.endLabel = gutter
  }
  pad.left = Math.min(pad.left,w*.32)
  const { left, top } = pad
  const right = w-pad.right, bottom = h-pad.bottom, height = bottom-top
  const step = (horizontal ? height : right-left) / Math.max(rows.length,1)
  const x = i => left + (i+.5)*step
  // Keep the two labelled bands separated even in a shallow dashboard plot.
  const barBand = combo ? Math.min(.58,.66-24/height) : 1
  const y = v => bottom - height*barBand*(v-lo)/(hi-lo)
  const hx = v => left + 54 + (right-left-54)*(v-lo)/(hi-lo)
  axes.point = i => horizontal ? hx(rows[i]?.v ?? 0) : x(i)
  axes.benchmark = v => horizontal ? [hx(v),top,hx(v),bottom] : [left,y(v),right,y(v)]
  const minRate = Math.min(...rows.map(r => r.rate))
  const maxRate = Math.max(...rows.map(r => r.rate))
  const gy = v => bottom-height*(.66+.26*(maxRate === minRate ? .5 : (v-minRate)/(maxRate-minRate)))
  let out = ''
  if (horizontal) out += rule(hx(0),top,hx(0),bottom,p.grid)
  else {
    const ticks = clamp(Math.floor(height*barBand/22),1,4)
    for (let i=0; i<=ticks; i++) {
      const v = lo+(hi-lo)*i/ticks
      out += rule(left,y(v),right,y(v),p.grid) + text(left-10,y(v),value(v),p.muted,'end')
    }
    if (lo < 0) out += rule(left,y(0),right,y(0),p.muted)
  }
  rows.forEach(({ name,v,values,start,end,pos,neg }, i) => {
    if (horizontal) {
      const cy = top+(i+.5)*step, thick = Math.min(34,step*.56)
      const lines = wrap(name,left-18)
      lines.forEach((s,j) => { out += text(left-12,cy+20*(j-(lines.length-1)/2),s,p.ink,'end') })
      const fill = focus(i,v < 0 ? p.down : p.colors[0])
      out += type === 'lollipop'
        ? rule(hx(0),cy,hx(v),cy,fill,'stroke-width="3"') + dot(hx(v),cy,7,fill)
        : rect(Math.min(hx(0),hx(v)),cy-thick/2,Math.abs(hx(v)-hx(0)),thick,fill,'rx="2"')
      out += text(hx(v)+(v<0?-13:13),cy,value(v),p.ink,v<0?'end':'start')
      return
    }
    out += `<g><title>${esc(name)}</title>`
    wrap(name,step-10).forEach((s,j) => { out += text(x(i),bottom+(lo<0?33:21)+20*j,s,p.muted) })
    out += '</g>'
    if (trend) return
    const bw = Math.min(84, step*.56)
    const block = (a,b,fill) => rect(x(i)-bw/2,Math.min(y(a),y(b)),bw,Math.abs(y(a)-y(b)),focus(i,fill),'rx="2"')
    if (stack) {
      let up=0, down=0
      values.forEach((n,j) => {
        if (n>=0) { out += block(up,up+n,p.colors[j%p.colors.length]); up+=n }
        else { out += block(down,down+n,p.colors[j%p.colors.length]); down+=n }
      })
      if (pos || !neg) out += text(x(i),y(pos)-13,value(pos),p.ink)
      if (neg) out += text(x(i),y(neg)+12,value(neg),p.ink)
    } else if (type === 'waterfall') {
      if (i) out += rule(x(i-1)+bw/2,y(rows[i-1].end),x(i)-bw/2,y(rows[i-1].end),p.muted,'stroke-dasharray="3 3" opacity=".75"')
      out += block(start,end,!start ? p.navy : v<0 ? p.down : p.up)
      out += text(x(i),y(Math.max(start,end))-13,(start && v>0 ? '+' : '')+value(v),!start ? p.ink : v<0 ? p.down : p.up,'middle','font-weight="700"')
    } else {
      out += block(0,v,color(0)) + text(x(i),y(v)+(v<0?12:-13),value(v),p.ink,'middle','class="bar-value" font-weight="600"')
    }
  })
  if (combo) {
    out += rule(right,bottom-height*.92,right,bottom-height*.66,p.muted)
    for (const v of new Set(height*.13>=19 ? [minRate,(minRate+maxRate)/2,maxRate] : [minRate,maxRate])) {
      out += rule(right,gy(v),right+5,gy(v),p.muted)+text(right+10,gy(v),fmt(v)+'%',p.muted,'start')
    }
  }
  if (trend || combo) {
    const count = combo ? 1 : Math.max(...rows.map(r => r.values.length))
    for (let j=0; j<count; j++) {
      const fill = combo ? p.growth : count>1 ? color(j) : c.highlight!=null ? p.dim : color(j)
      const points = rows.map((r,i) => [x(i),combo ? gy(r.rate) : y(r.values[j] ?? 0)])
      if (type === 'area') out += `<polygon points="${x(0)},${y(0)} ${points.join(' ')} ${x(rows.length-1)},${y(0)}" fill="${fill}" opacity=".14"/>`
      out += `<polyline points="${points.join(' ')}" fill="none" stroke="${fill}" stroke-width="3" stroke-linejoin="round" stroke-linecap="round"/>`
      points.forEach(([cx,cy],i) => {
        const ptColor = combo ? p.growth : count>1 ? fill : focus(i,fill)
        out += dot(cx,cy,5.5,p.bg)+dot(cx,cy,4,ptColor)
        if (combo) out += text(cx,cy-15,fmt(rows[i].rate)+'%',p.growth,'middle','class="growth-value" font-weight="700"')
        else if (count === 1) out += text(cx,cy-16,value(rows[i].v),p.ink,'middle','font-weight="600"')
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

function bubblePlot({ c, rows, w, h, p, color, axes, selected }) {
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
  axes.point = i => bubbles[i]?.x ?? w/2
  axes.benchmark = v => {
    const y = h-58-(h-116)*fy(v)
    return [20,y,w-20,y]
  }
  const largest = bubbles.reduce((best,b,i)=>b.r>bubbles[best].r?i:best,0)
  const halo = i => selected.size ? selected.has(i) : i===largest
  const occupied = bubbles.map(({ x,y,r },i) => {
    if (halo(i)) r+=6
    return [x-r,y-r,x+r,y+r]
  })
  const free = (box, avoidAxes = false) => box[0]>=3 && box[1]>=3 && box[2]<=w-3 && box[3]<=h-3 &&
    (!avoidAxes || ((box[3]<h/2-4 || box[1]>h/2+4) && (box[2]<w/2-4 || box[0]>w/2+4))) &&
    occupied.every(b => box[2]+3<b[0] || b[2]+3<box[0] || box[3]+3<b[1] || b[3]+3<box[1])
  const dashed = 'stroke-dasharray="4 4" opacity=".55"'
  let out = rect(w/2,28,w/2-20,h/2-28,'#2563EB','fill-opacity=".07" rx="6"')+
    rect(20,h/2,w/2-20,h/2-28,'#94A3B8','fill-opacity=".04" rx="6"')+
    rule(w/2,28,w/2,h-28,p.muted,dashed)+rule(20,h/2,w-20,h/2,p.muted,dashed)
  const corners = c.quadrants ?? c.cornerLabels ?? c.quadrantLabels ?? []
  const names = Array.isArray(corners) ? corners : ['tl','tr','bl','br'].map(k => corners[k])
  names.slice(0,4).forEach((item,i) => {
    if (!item) return
    const s = wrap(label(item) ?? item,w*.31-18)[0]
    const y = i<2 ? 15 : h-15, x = i%2 ? w-14 : 14
    occupied.push([i%2 ? x-measure(s) : x,y-10,i%2 ? x : x+measure(s),y+10])
    out += text(x,y,s,p.muted,i%2?'end':'start')
  })
  for (const [s,x,y] of [[c.xLabel ?? c.xAxis,w-80,h/2-16],[c.yLabel ?? c.yAxis,w/2,15]]) {
    if (typeof s !== 'string') continue
    const caption = wrap(s,w*.3-8)[0]
    const half = measure(caption)/2+4
    const cx = clamp(x,half+4,w-half-4)
    occupied.push([cx-half,y-10,cx+half,y+10])
    out += text(cx,y,caption,p.muted)
  }
  bubbles.forEach(({x,y,r},i) => {
    if (halo(i)) {
      out += `<circle class="ml-bubble-halo" cx="${x}" cy="${y}" r="${r+9}" fill="#2563EB" fill-opacity=".08" stroke="none"/>`
      out += `<circle class="ml-bubble-halo" cx="${x}" cy="${y}" r="${r+5}" fill="none" stroke="${p.growthBright}" stroke-width="2.2"/>`
    }
    out += dot(x,y,r,color(i),'fill-opacity=".86"')
  })
  for (const {x,y,r,name} of bubbles) {
    const s = wrap(name,w*.34-20)[0], half = measure(s)/2+5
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
      // Check the remaining rectangular gaps, including positions between radial samples.
      for (let cy=14; !choice && cy<h-12; cy+=4) {
        for (let cx=half+4; cx<w-half-3; cx+=6) {
          const b = box(cx,cy)
          if (free(b)) { choice=b; break }
        }
      }
      if (!choice) {
        // Retry on a larger logical canvas while preserving the requested physical viewBox.
        const larger = bubblePlot({c,rows,w:w*1.5,h:h*1.5,p,color,axes,selected})
        const {point,benchmark} = axes
        axes.point = i=>point(i)/1.5
        axes.benchmark = v=>benchmark(v).map(coord=>coord/1.5)
        return `<g transform="scale(${1/1.5})">${larger}</g>`
      }
      out += rule(x,y,choice[0]+half,choice[1]+10,p.muted,'opacity=".55"')
    }
    occupied.push(choice)
    out += text(choice[0]+half,choice[1]+10,s,p.ink,'middle',`style="paint-order:stroke;stroke:${p.bg};stroke-width:4px;stroke-linejoin:round" class="bubble-label"`)
  }
  return out
}

const tau = 2*Math.PI
function radial({ c, rows, w, h, p, color, axes }) {
  const gauge = c.type === 'ring_gauge'
  const cx = gauge ? w/2 : w*.32, cy = h/2
  const r = Math.min(h*.39,w*(gauge ? .39 : .23))
  const sum = rows.reduce((s,d) => s+Math.max(0,d.v),0)
  const max = Math.max(1,...rows.map(d => d.v))
  const polar = (a,radius) => [cx+Math.sin(a)*radius,cy-Math.cos(a)*radius]
  const limit = num(c.max) || (gauge || c.type==='donut' ? 100 : max)
  const centerX = c.type==='radar' ? w/2 : cx
  axes.point = i => centerX+Math.sin(tau*i/(rows.length || 1))*r
  axes.benchmark = v => {
    const y = cy+r-2*r*clamp(v/limit,0,1)
    return [centerX-r,y,centerX+r,y]
  }
  const midpoints = []
  if (c.type==='donut') axes.point = i => midpoints[i] ?? cx
  const ring = (start,end,fill) => `<circle cx="${cx}" cy="${cy}" r="${r}" fill="none" stroke="${fill}" stroke-width="${r*.19}" pathLength="1" stroke-dasharray="${end-start} 1" stroke-dashoffset="${-start}" transform="rotate(-90 ${cx} ${cy})"/>`
  if (gauge) {
    const v = num(c.value ?? rows[0]?.v)
    return ring(0,1,p.grid)+ring(0,clamp(v/limit,0,1),c.highlight==null?color(1):color(0))+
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
    if (c.highlight!=null) rows.forEach((d,i)=>{ out+=dot(...pos(i,clamp(d.v/peak,0,1)),5,color(i)) })
    return out+'</g>'
  }
  let offset = 0, out = ''
  if (c.type === 'donut') out += ring(0,1,p.grid)+text(cx,cy,c.centerLabel ?? c.center ?? fmt(sum),p.ink,'middle','font-size="27" font-weight="700"')
  rows.forEach(({name,v},i) => {
    if (c.type === 'donut') {
      const next = offset+Math.max(v,0)/(sum||1)
      const mid = offset+next
      midpoints.push(cx+Math.sin(Math.PI*mid)*r)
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

export function renderSparkline(values, tone='light', w=84, h=24) {
  const data = arr(values).map(num)
  if (!data.length) return ''
  w = Math.max(8,num(w))
  h = Math.max(8,num(h))
  const lo = Math.min(...data), range = Math.max(...data)-lo
  const points = data.map((v,i)=>[3+(w-6)*i/Math.max(1,data.length-1),range ? h-4-(h-8)*(v-lo)/range : h/2])
  const rising = data.at(-1) >= data[0]
  const ink = tone==='dark' ? (rising ? '#38BDF8' : '#FB7185') : (rising ? '#0D9488' : '#E11D48')
  const area = `${points[0][0]},${h-2} ${points.join(' ')} ${points.at(-1)[0]},${h-2}`
  return `<svg class="ml-sparkline" viewBox="0 0 ${w} ${h}" width="${w}" height="${h}" aria-hidden="true"><polygon points="${area}" fill="${ink}" opacity=".14"/><polyline points="${points.join(' ')}" fill="none" stroke="${ink}" stroke-width="2.2" stroke-linejoin="round" stroke-linecap="round"/>${dot(...points.at(-1),3,ink)}</svg>`
}

function bulletBars({c,rows,w,h,p,color,axes}) {
  const left = w*.25, right = w*.76, pitch = (h-16)/rows.length
  const limit = Math.max(1,num(c.max),num(c.benchmark?.value),...rows.flatMap(r=>[r.v,num(r.raw?.target),num(r.raw?.max)]))
  const x = (v,max=limit)=>left+clamp(v/max,0,1)*(right-left)
  const maxAt = r=>num(r.raw?.max) || limit
  axes.point = i=>x(rows[i].v,maxAt(rows[i]))
  axes.benchmark = v=>[x(v),6,x(v),h-6]
  return rows.map((r,i)=>{
    const y = 8+pitch*(i+.5), height = Math.min(pitch*.52,30)
    const max = maxAt(r), target = num(r.raw?.target ?? c.benchmark?.value)
    const delta = r.raw?.delta ?? (r.raw?.target!=null ? (r.v>target?'+':'')+fmt(r.v-target) : '')
    const barFill = c.highlight!=null ? color(i) : (i%2===0 ? p.colors[0] : p.colors[1])
    return text(left-12,y,wrap(r.name,left-18)[0],p.ink,'end','font-weight="600"')+
      rect(left,y-height/2,right-left,height,p.grid,'rx="5" opacity=".7"')+
      rect(left,y-height*.32,x(r.v,max)-left,height*.64,barFill,'rx="4"')+
      rule(x(target,max),y-height*.72,x(target,max),y+height*.72,p.amber,'stroke-width="3" stroke-linecap="round"')+
      text(right+10,y,fmt(r.v)+(c.unit??''),p.ink,'start','font-weight="700"')+
      text(w-6,y,delta,String(delta).startsWith('-')?p.down:p.up,'end','font-weight="700"')
  }).join('')
}

// Spread equal or near-equal endpoint labels independently, preserving the actual slope.
function slopeGraph({c,rows,w,h,p,color,axes}) {
  const ends = rows.map(r=>[num(r.raw?.start ?? r.v),num(r.raw?.end ?? r.values[1] ?? r.v)])
  const values = ends.flat()
  if (c.benchmark) values.push(num(c.benchmark.value))
  const lo = Math.min(...values), hi = Math.max(...values)
  const y = v=>h-20-(h-70)*(hi===lo ? .5 : (v-lo)/(hi-lo))
  const left = w*.32, right = w-left
  axes.point = i=>i===0 ? left : right
  axes.benchmark = v=>[left,y(v),right,y(v)]
  let out = text(left,16,c.startLabel ?? c.labels?.[0] ?? '起点',p.muted)+
    text(right,16,c.endLabel ?? c.labels?.[1] ?? '终点',p.muted)
  ends.forEach(([a,b],i)=>{
    out += rule(left,y(a),right,y(b),color(i),'stroke-width="3"')+dot(left,y(a),4,color(i))+dot(right,y(b),4,color(i))
  })
  for (const side of [0,1]) {
    const x = side ? right : left, end = x+(side ? 15 : -15)
    let last = 21
    ends.map((v,i)=>({i,v:v[side]})).sort((a,b)=>b.v-a.v).forEach(({i,v},j)=>{
      last = Math.min(h-14-(rows.length-1-j)*21,Math.max(last+21,y(v)))
      const value = fmt(v)+(c.unit ?? ''), name = wrap(rows[i].name,left-32-measure(value))[0]
      out += rule(x,y(v),end,last,color(i))+
        text(end+(side?6:-6),last,side ? value+'  '+name : name+'  '+value,p.ink,side?'start':'end')
    })
  }
  return out
}

function schedule({c,w,h,p,color,axes}) {
  const periods = arr(c.periods)
  const lanes = arr(c.lanes ?? c.tasks ?? c.data)
  const groups = lanes.map(l=>arr(l.bars ?? [l]))
  const origin = groups.flat().some(b=>b.start===0) ? 0 : 1
  const index = v=>typeof v==='string' && periods.includes(v) ? periods.indexOf(v) : num(v)-origin
  const count = periods.length || Math.max(1,...groups.flat().map(b=>index(b.end ?? b.start)+Math.max(1,num(b.span))))
  const left = w*.2, dx = (w-left-6)/count, dy = (h-40)/Math.max(1,lanes.length)
  const x = i=>left+i*dx
  axes.point = i=>x(i+.5)
  axes.benchmark = v=>[x(index(v)),30,x(index(v)),h-5]
  let out = ''
  for (let i=0;i<count;i++) {
    out += rect(x(i),2,dx-1,28,p.grid,'opacity=".55"')+
      text(x(i+.5),16,wrap(label(periods[i]) ?? periods[i] ?? i+origin,dx-6)[0],p.ink)+rule(x(i),30,x(i),h-6,p.grid)
  }
  lanes.forEach((lane,i)=>{
    const top = 34+i*dy, name = [lane.group,label(lane)].filter(Boolean).join(' · ')
    out += text(6,top+dy/2,wrap(name,left-14)[0],p.ink,'start','font-weight="700"')+
      rule(0,top+dy,w,top+dy,p.grid)
    // Simultaneous tasks share a lane but occupy separate tracks.
    const tracks = []
    const bars = groups[i].map(b=>{
      const start = clamp(index(b.start),0,count-1)
      const span = clamp(num(b.span) || index(b.end ?? b.start)-start+1,1,count-start)
      let track = tracks.findIndex(end=>end<=start)
      if (track<0) track = tracks.length
      tracks[track] = start+span
      return {b,start,span,track}
    })
    for (const {b,start,span,track} of bars) {
      const pitch = dy/tracks.length, cy = top+(track+.5)*pitch, size = Math.min(36,pitch*.72)
      const width = span*dx-8, bx = x(start)+4
      const caption = [b.label ?? (lane.bars ? b.title : ''),b.owner,b.status].filter(Boolean).join(' · ')
      out += `<g><title>${esc(caption)}</title>`
      if (b.milestone) {
        const mx = bx+width/2, r = Math.min(10,size/3.6)
        const mainText = b.label ?? (lane.bars ? b.title : '') ?? caption
        const subText = [b.owner,b.status].filter(Boolean).join(' · ')
        const maxW = Math.min(220,Math.max(width+80,dx*1.5))
        const mainLine = wrap(mainText,maxW)[0]
        const subLine = subText ? wrap(subText,maxW)[0] : ''
        const half = Math.max(measure(mainLine),measure(subLine))/2+8
        const lx = clamp(mx,left+half,w-half-6)
        out += `<path d="M${mx} ${cy-r-8} l${r} ${r} -${r} ${r} -${r} -${r} Z" fill="${p.growthBright}" stroke="${p.amber}" stroke-width="1.5"/>`+
          text(lx,cy+11,mainLine,p.ink,'middle','font-weight="700"')+
          (subLine ? text(lx,cy+27,subLine,p.muted,'middle','font-size="11"') : '')
      } else {
        const laneFill = c.highlight!=null ? color(i) : p.colors[i % 4]
        out += rect(bx,cy-size/2,width,size,laneFill,'rx="6"')+
          text(bx+width/2,cy,wrap(caption,width-12)[0],['#CBD5E1','#95C5FF','#B1E5FF','#FBBF24','#2DD4BF'].includes(laneFill)?'#071A3E':'#FFFFFF','middle','font-weight="600"')
      }
      out += '</g>'
    }
  })
  return out
}

// Labels have their own band above the plot. Only the reference rule enters the data area.
function annotations(c,axes,p,w,h,top,count) {
  let out = ''
  if (c.callout) {
    const at = v=>clamp(axes.point(clamp(Math.round(num(v)),0,Math.max(0,count-1))),8,w-8)
    const a = at(c.callout.from), b = at(c.callout.to)
    const caption = wrap(c.callout.label ?? '',w-28)[0], half = measure(caption)/2+12
    const cx = clamp((a+b)/2,half+2,w-half-2)
    out += `<path class="ml-callout" d="M${a} 31 V24 H${b} V31" stroke="${p.amber}" stroke-width="1.8" fill="none"/>`+
      rect(cx-half+2,1,half*2-4,20,p.amberSoft,`rx="10" stroke="${p.amber}" stroke-width="1"`)+
      text(cx,11,caption,p.amberInk,'middle','font-weight="700" class="callout-label"')
  }
  if (c.benchmark) {
    const v = num(c.benchmark.value)
    const [x,y,x2,y2] = axes.benchmark(v)
    const caption = c.benchmark.label ?? fmt(v)
    const dash = 'stroke-dasharray="5 4" stroke-width="1.6"'
    out += rule(x,y+top,x2,y2+top,p.amber,dash+' class="ml-benchmark" opacity=".88"')
    if (axes.endLabel) {
      const start = w-axes.endLabel
      out += rule(start,y+top,start+12,y+top,p.amber,dash)+
        text(start+16,y+top,wrap(caption,axes.endLabel-18)[0],p.amberInk,'start','font-weight="600" class="benchmark-label"')
    } else {
      out += rule(8,top-12,32,top-12,p.amber,dash)+
        text(39,top-12,wrap(caption,w-55)[0],p.amberInk,'start','font-weight="600" class="benchmark-label"')
    }
  }
  return out
}

export function renderChart(c, tone='light', profileId='zh-light') {
  if (!CHART_TYPES.includes(c?.type)) throw new TypeError(`Unknown chart type: ${c?.type}`)
  const p = tone === 'dark' ? PALETTES.dark : profileId === 'executive-clean' ? PALETTES.clean : PALETTES.light
  const selected = new Set(c.highlight==null ? [] : [c.highlight].flat())
  const focus = (i,base)=>!selected.size ? base : selected.has(i) ? '#3578F4' : tone==='dark' ? '#3B5482' : '#CBD5E1'
  const color = i => focus(i,p.colors[i%p.colors.length])
  const { rows, series } = rowsOf(c)
  const horizontal = ['hbar','diverging_bar','lollipop','heatmap','harvey','funnel'].includes(c.type)
  // Reserve enough width to fit two complete lines for typical long category names.
  const category = ['bar','stacked_bar','line','combo','waterfall','area'].includes(c.type)
  const slot = category ? Math.max(80,...rows.map(r=>Math.min(210,Math.ceil(units(r.name)/4)*15.2+12))) : 80
  const defaultWidth = c.type==='ring_gauge' ? 410 : c.compact ? 560 :
    c.wide && category ? Math.ceil(Math.max(1120,rows.length*slot+240)) :
    horizontal ? 820 : Math.ceil(Math.max(820,rows.length*slot+240))
  const defaultHeight = horizontal ? Math.max(410,rows.length*44+72) : c.wide && category ? 310 : 410
  const width = Math.round(clamp(num(c.width) || defaultWidth,260,4096))
  const height = Math.round(clamp(num(c.height) || defaultHeight,160,2400))
  const top = (c.callout ? 34 : 0)+(c.benchmark && !category ? 24 : 0)
  const count = c.type==='gantt' ? (c.periods?.length ?? 1) : c.type==='slope' ? 2 :
    c.type==='quadrant' ? (c.points ?? c.bubbles ?? rows).length : rows.length
  // Scale the drawing as a unit. Narrow cells retain the requested viewBox and aspect ratio.
  const minWidth = category ? Math.max(440,rows.length*68+180+(c.benchmark?108:0)) : c.type==='gantt' ? Math.max(540,count*86) : 520
  const minHeight = c.type==='quadrant' ? Math.max(310,105+30*(c.points ?? c.bubbles ?? rows).length) :
    c.type==='gantt' ? 50+42*(c.lanes ?? c.tasks ?? rows).length :
    category ? (c.type==='combo' ? 270 : 210) : Math.max(220,rows.length*(horizontal?42:25)+72)
  const scale = Math.min(1,width/minWidth,height/(top+minHeight))
  const w = width/scale, h = height/scale-top
  const axes = {
    point:i=>w*(i+.5)/Math.max(1,count),
    benchmark:v=>{
      const y = h*(1-clamp(v/Math.max(1,num(c.max),...rows.map(r=>r.v)),0,1))
      return [6,y,w-6,y]
    },
  }
  const plot = c.type==='bullet_bar' ? bulletBars : c.type==='slope' ? slopeGraph : c.type==='gantt' ? schedule :
    c.type === 'quadrant' ? bubblePlot :
    ['donut','rose','ring_gauge','radar'].includes(c.type) ? radial :
    ['heatmap','harvey','value_chain','funnel'].includes(c.type) ? matrix : cartesian
  const data = rows.length || ['quadrant','ring_gauge','gantt'].includes(c.type)
    ? plot({c,rows,series,p,color,focus,selected,axes,w,h}) : ''
  const notes = annotations(c,axes,p,w,h,top,count)
  const body = `<g transform="scale(${scale})"><g transform="translate(0 ${top})">${data}</g>${notes}</g>`
  return `<svg xmlns="http://www.w3.org/2000/svg" class="ml-chart-svg" viewBox="0 0 ${width} ${height}" width="100%" height="100%" preserveAspectRatio="xMidYMid meet" role="img" aria-label="${esc(c.title ?? c.type)}" font-size="12.5" style="font-variant-numeric:tabular-nums">${body}</svg>`
}

const build = type => (chart, tone, profileId) => renderChart({ ...chart, type },tone,profileId)
export const [bar, stacked_bar, hbar, diverging_bar, lollipop, line, area, combo, waterfall,
  donut, rose, quadrant, radar, funnel, heatmap, ring_gauge, value_chain, harvey, bullet_bar, slope, gantt] = CHART_TYPES.map(build)
