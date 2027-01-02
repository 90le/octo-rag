import { createHash } from 'node:crypto'
import { readFileSync, realpathSync, lstatSync, openSync, closeSync, fstatSync, constants } from 'node:fs'
import { isAbsolute, relative, resolve, parse, join, sep, basename, dirname } from 'node:path'
import { normalizeSpec, PROFILES } from './schema.mjs'
import { esc, renderChart, renderSparkline } from './charts-svg.mjs'

const base = new URL('../assets/', import.meta.url)
const cache = new Map()
const brandPath = 'brands/minglue/'
function resources() {
  if (!cache.size) {
    const { files } = JSON.parse(readFileSync(new URL('checksums.json',base),'utf8'))
    const verified = new Map()
    for (const [key,hash] of Object.entries(files)) {
      const bytes = readFileSync(new URL(key,base))
      if (createHash('sha256').update(bytes).digest('hex') !== hash) throw new Error(`Asset checksum mismatch: ${key}`)
      if (key.endsWith('.json')) verified.set(key, JSON.parse(bytes))
      else if (key.includes('/icons/')) verified.set(key,bytes.toString())
      else verified.set(key,`data:image/${key.endsWith('.svg')?'svg+xml':'png'};base64,${bytes.toString('base64')}`)
    }
    for (const [key,v] of verified) cache.set(key,v)
  }
  return cache
}
export function icon(name='') {
  const assets = resources()
  const key = String(name).replace(/^lucide:/,'')
  const lucide = assets.get('lucide-icons.json')
  return assets.get(brandPath+'icons/'+name+'.svg') ?? (Object.hasOwn(lucide,key) ? lucide[key] : '')
}

export function getBrandAssets(profileId='zh-light') {
  if (!PROFILES.includes(profileId)) throw new TypeError('Unknown profile')
  const assets = resources()
  const read = path => {
    const v = assets.get(brandPath+path)
    if (!v) throw new Error(`Missing verified asset: ${path}`)
    return v
  }
  const clean = profileId === 'executive-clean'
  const meta = read('brand.json')
  const profile = { id: profileId, ...(clean ? { lang:'en',tone:'light' } : meta.profiles[profileId]) }
  const result = { profile, tokens:structuredClone(read('tokens.json')), clean,
    creditLight: read('attribution/yewen-horizontal.svg'), creditDark: read('attribution/yewen-horizontal-dark.svg') }
  for (const key of ['wordmarkDark','wordmarkLight','coverArtwork','coverBackground','darkBackground']) {
    result[key] = clean ? '' : read(profile[key])
  }
  return result
}

export function kbImage(absPath) {
  if (typeof absPath !== 'string' || !isAbsolute(absPath) || /^[\\/]{2}/.test(absPath) || absPath.split(/[\\/]/).includes('..')) {
    throw new Error('Image requires an absolute path without traversal')
  }
  const path = resolve(absPath)
  function checkBoundary(file) {
    const root = process.env.WEKNORA_SESSION_INPUT_DIR
    if (!root) return
    const assets = process.env.WEKNORA_SESSION_ASSETS_DIR ||
      (basename(resolve(root))==='input' ? join(dirname(resolve(root)),'assets') : null)
    const allowed = [root,assets].some(base=>{
      if (!base) return false
      const rel = relative(resolve(base),file)
      return !isAbsolute(rel) && rel!=='..' && !rel.startsWith('..'+sep)
    })
    if (!allowed) throw new Error('Image outside session input and assets directories')
  }
  checkBoundary(path)
  let dir = parse(path).root
  for (const part of path.slice(dir.length).split(sep)) {
    dir = join(dir,part)
    if (lstatSync(dir).isSymbolicLink()) throw new Error('Image symlinks are forbidden')
  }
  checkBoundary(realpathSync(path))
  const before = lstatSync(path)
  if (!before.isFile()) throw new Error('Image must be a regular file')
  const fd = openSync(path, constants.O_RDONLY | (constants.O_NOFOLLOW ?? 0))
  try {
    const stat = fstatSync(fd)
    if (!stat.isFile() || before.dev !== stat.dev || before.ino !== stat.ino) throw new Error('Image changed while opening')
    if (stat.size > 12*1024*1024) throw new Error('Image exceeds 12 MiB')
    const b = readFileSync(fd)
    if (b.length > 12*1024*1024) throw new Error('Image exceeds 12 MiB')
    const mime = b.subarray(0,8).toString('hex') === '89504e470d0a1a0a' ? 'png' :
      b.subarray(0,3).toString('hex') === 'ffd8ff' ? 'jpeg' :
      ['GIF87a','GIF89a'].includes(b.toString('latin1',0,6)) ? 'gif' :
      b.toString('latin1',0,4)==='RIFF' && b.toString('latin1',8,12)==='WEBP' ? 'webp' : ''
    if (!mime) throw new Error('Unsupported image magic bytes')
    return `data:image/${mime};base64,${b.toString('base64')}`
  } finally { closeSync(fd) }
}

const list = v => Array.isArray(v) ? v : v == null ? [] : [v]
const title = d => typeof d === 'object' ? d?.title ?? d?.label ?? d?.name ?? d?.heading ?? d?.metric ?? '' : d
const detail = d => d?.description ?? d?.desc ?? d?.body ?? d?.text ?? d?.detail ?? d?.note ?? ''
const number = n => String(n).padStart(2,'0')
const para = v => v ? `<p>${esc(v)}</p>` : ''
const heading = v => v ? `<h3>${esc(v)}</h3>` : ''
const itemsOf = s => list(s.items ?? s.cards ?? s.pillars ?? s.points ?? s.columns)
const bullets = a => list(a).length ? `<ul>${list(a).map(d =>
  `<li><span class="ml-bullet-dot"></span><span>${esc([title(d),detail(d)].filter(Boolean).join(' · '))}</span></li>`).join('')}</ul>` : ''
const image = (path,cls,alt='') => path ? `<img class="${cls}" alt="${esc(alt)}" src="${kbImage(path)}">` : ''
const copy = d => heading(title(d))+para(detail(d))+bullets(d?.bullets ?? d?.points ?? d?.items)
const metric = d => `<strong class="ml-value">${esc(d?.value ?? d?.number)}<small>${esc(d?.unit)}</small></strong>`
const columns = (a,render,cls='',limit=4) => `<div class="ml-grid ${cls}" style="--cols:${Math.max(1,Math.min(a.length,limit))}">${a.map(render).join('')}</div>`
function band(s) {
  const line = s.insight ?? s.takeaway ?? s.summary ?? s.conclusion ?? s.cta ?? s.action
  const points = list(s.highlights ?? s.summaryPoints)
  if (!line && !points.length) return ''
  return `<aside class="ml-insight">${heading(title(line))}${para(detail(line))}${columns(points,d=>`<div>${esc(title(d))}${para(detail(d))}</div>`)}</aside>`
}
const percent = n => Math.min(100,Math.max(0,Number(n)||0))
const progress = v => v==null ? '' : `<div class="ml-progress"><i style="width:${percent(v)}%"></i></div>`
const delta = v => v==null ? '' : `<b class="ml-delta">${esc(v)}</b>`
const glyph = name => icon(name) ? `<div class="ml-icon" data-icon="${esc(name)}">${icon(name)}</div>` : ''
const takeaway = s => s.soWhat ? `<aside class="ml-sowhat">${heading(s.soWhat.title)}${para(s.soWhat.description)}</aside>` : ''

function imageSlot(slot={}) {
  const {subject='主题配图',guidance,ratio='16:9',category='photo'} = typeof slot==='string' ? {subject:slot} : slot
  const symbol = ({'product-ui':'monitor',team:'users',diagram:'layers','logo-wall':'briefcase',scene:'globe'})[category] ?? 'monitor'
  return `<div class="ml-image-slot" data-image-slot="true" data-slot-ratio="${esc(ratio)}" data-slot-category="${esc(category)}" data-slot-subject="${esc(subject)}">
    ${['tl','tr','bl','br'].map(c=>`<span class="ml-slot-corner ml-sc-${c}"></span>`).join('')}
    <div class="ml-slot-inner"><div class="ml-slot-icon" data-icon="${symbol}">${icon(symbol)}</div>
      <strong class="ml-slot-subject">${esc(subject)}</strong>
      <p class="ml-slot-guidance">${esc(guidance ?? `建议置入 ${ratio} 高清图片`)}</p>
    </div><span class="ml-slot-badge">配图位 · ${esc(ratio)}</span>
  </div>`
}

function media(d) {
  const path = d.imagePath ?? d.path ?? d.screenshotPath ?? d.visualPath
  const frame = ['browser','device'].includes(d.frame) ? d.frame : 'plain'
  const fit = d.fit ?? (d.screenshotPath || frame!=='plain' ? 'contain' : 'cover')
  const content = path ? image(path,'ml-photo',d.alt ?? d.caption) : imageSlot(d.imageSlot)
  return `<div class="ml-media ml-frame-${frame}" data-fit="${fit==='contain'?'contain':'cover'}">
    ${frame==='browser'?'<i>●　●　●</i>':''}${content}${d.caption ? `<div class="ml-caption">${esc(d.caption)}</div>` : ''}
  </div>`
}

function card(d,i,featuredIndex) {
  const featured = d?.featured || featuredIndex===i
  const foot = d?.metric ?? d?.value
  return `<article class="ml-card${featured?' ml-featured':''}">
    <div class="ml-card-head">${glyph(d?.icon) || `<b class="ml-index">${number(i+1)}</b>`}${heading(title(d))}</div>
    <div class="ml-card-copy">${para(detail(d))}${bullets(d?.bullets ?? d?.points ?? d?.items)}</div>
    ${foot!=null ? `<footer>${typeof foot==='object'?metric(foot)+para(title(foot)):esc(foot)+esc(d.unit)}</footer>` : ''}
  </article>`
}

function kpiStrip(items,tone) {
  return columns(list(items),d=>`<div class="ml-kpi-cell">
    <span>${esc(title(d))}</span>${metric(d)}${delta(d.delta)}
    ${d.sparkline?renderSparkline(d.sparkline,tone):''}${progress(d.progress)}
  </div>`,'ml-strip',5)
}

function table(data) {
  const rows = list(data.rows ?? data.data)
  const headers = list(data.headers ?? data.columns ?? (rows[0] && Object.keys(rows[0])))
  const mark = (i,j)=>i===data.highlightRow || j===data.highlightCol ? ' class="ml-mark"' : ''
  function cell(d,i,j) {
    const status = ['good','warn','bad','neutral'].includes(d?.status) ? `<i class="ml-status" data-status="${d.status}"></i>` : ''
    const ball = d?.harvey==null ? '' : `<svg class="ml-harvey" viewBox="0 0 16 16"><circle cx="8" cy="8" r="7" fill="none" stroke="currentColor"/><circle cx="8" cy="8" r="3.5" stroke="currentColor" stroke-width="7" fill="none" pathLength="100" stroke-dasharray="${percent(d.harvey*25)} 100" transform="rotate(-90 8 8)"/></svg>`
    const text = esc(d?.text ?? d?.value ?? title(d))
    return `<td${mark(i,j)}>${status}${ball}${d?.bold?`<strong>${text}</strong>`:text}${progress(d?.bar)}</td>`
  }
  return `<table><thead><tr>${headers.map((h,j)=>`<th${mark(-1,j)}>${esc(title(h))}</th>`).join('')}</tr></thead>
    <tbody>${rows.map((row,i)=>`<tr>${(Array.isArray(row)?row:headers.map(k=>row[k.key ?? title(k)])).map((d,j)=>cell(d,i,j)).join('')}</tr>`).join('')}</tbody></table>`
}

function evidence(d) {
  return columns(list(d.items),(v,i)=>`<div class="ml-evidence">
    ${glyph(v.icon) || `<b class="ml-index">${number(i+1)}</b>`}
    <div>${heading(title(v))}${para(detail(v))}${bullets(v.bullets)}</div>
    <b>${esc([v.tag,v.metric].filter(x=>x!=null).join(' · '))}</b>
  </div>`,'ml-evidence-list',d.columns===2?2:1)
}

function quote(d) {
  return `<div class="ml-quote">${d.avatarPath?image(d.avatarPath,'ml-avatar'):d.imageSlot?imageSlot(d.imageSlot):''}
    <div><strong>“${esc(d.quote ?? d.text ?? d)}”</strong>${para([d.author,d.role].filter(Boolean).join(' · '))}</div></div>`
}

function logos(d) {
  const items = list(d.logos ?? d.items)
  const count = [4,5,3,6].find(n=>items.length%n===0)
  return columns(items,v=>`<div class="ml-partner">
    ${image(v.imagePath,'ml-partner-logo',v.name) || heading(title(v))}${para(v.subtitle ?? v.sector)}</div>`,
    'ml-wall',Math.min(6,Math.max(3,Number(d.columns)||count||4)))
}

function hub(s,nodes) {
  const coords = nodes.map((_,i)=>{
    const angle = Math.PI*2*i/nodes.length
    return [50+37*Math.cos(angle),50+36*Math.sin(angle)]
  })
  const links = coords.map(([x,y])=>{
    const dx = x-50, dy = y-50
    const edge = 1-Math.min(10.5/Math.abs(dx),7/Math.abs(dy))
    return `<line x1="50%" y1="50%" x2="${x}%" y2="${y}%"/><circle cx="${50+edge*dx}%" cy="${50+edge*dy}%" r="4"/>`
  }).join('')
  return `<div class="ml-hub">
    <svg class="ml-hub-links" width="100%" height="100%" aria-hidden="true">
      <g fill="none"><circle cx="50%" cy="50%" r="17%"/><circle cx="50%" cy="50%" r="23%"/></g>${links}
    </svg><div class="ml-center">${copy(s.center ?? s.hub ?? s.title)}</div>
    ${nodes.map((d,i)=>`<div class="ml-node" style="left:${coords[i][0]}%;top:${coords[i][1]}%">${glyph(d.icon)}<div>${copy(d)}</div></div>`).join('')}
  </div>`
}

function architecture(s,items) {
  const bars = side=>list(s.sidePillars).filter(d=>(d.side ?? 'right')===side).map(d=>
    `<aside class="ml-side-pillar">${heading(title(d))}${list(d.items).map(v=>para(title(v))).join('')}</aside>`).join('')
  return `<div class="ml-architecture">${bars('left')}<div class="ml-stack">
    ${list(s.layers ?? items).map(d=>`<div class="ml-layer">${heading(title(d))}
      ${columns(list(d.items ?? d.modules ?? d.components ?? detail(d)),v=>`<div>${esc(title(v))}${para(detail(v))}</div>`,'',6)}</div>`).join('')}
    </div>${bars('right')}</div>`
}

function bento(s,tone,chart) {
  function primitive(z,zoneTone) {
    switch (z.kind) {
      case 'kpi_strip': return kpiStrip(z.kpis ?? z.metrics ?? z.items,zoneTone)
      case 'chart': return chart({...z.chart,width:z.col[1]*94,height:z.row[1]*84},zoneTone)
      case 'image': return media(z)
      case 'image_slot': return imageSlot(z.imageSlot)
      case 'table': return table(z.table ?? z)
      case 'thesis_list': return evidence(z)
      case 'callout': return `<div class="ml-callout-block">${z.value!=null?metric(z):''}${delta(z.delta)}${heading(z.title)}${para(z.description)}${bullets(z.bullets)}</div>`
      case 'quote': return quote(z)
      case 'diagram':
        if (z.variant==='hub') return hub(z,list(z.items))
        if (z.variant==='layers') return architecture(z,list(z.items))
        return columns(list(z.items),(d,i)=>`<div class="ml-step"><b>${number(i+1)}</b>${copy(d)}</div>`,'ml-chevrons',6)
      case 'logo_wall': return logos(z)
    }
  }
  return `<div class="ml-bento">${s.zones.map(z=>{
    const zoneTone = ['navy','accent'].includes(z.surface)?'dark':tone
    const headingText = z.title && z.kind!=='callout' && z.title!==z.chart?.title && z.title!==z.imageSlot?.subject ? heading(z.title) : ''
    return `<div class="ml-zone" data-surface="${z.surface}" data-kind="${z.kind}" data-tone="${zoneTone}"
      style="grid-column:${z.col[0]} / span ${z.col[1]};grid-row:${z.row[0]} / span ${z.row[1]}">
      ${headingText}${primitive(z,zoneTone)}
    </div>`
  }).join('')}</div>`
}

function slideBody(s,tone,profileId,mode) {
  const items = itemsOf(s), kpis = list(s.kpis ?? s.metrics ?? items)
  const chart = (c,chartTone=tone) => {
    if (!c) return ''
    const attr = mode === 'pptx' && c.editableChart === true ? ` data-pptx-chart="${esc(JSON.stringify(c))}"` : ''
    const visual = s.layout==='dual_chart' ? {...c,compact:true} : s.layout==='kpi_hero' ? {...c,wide:true} : c
    return `<figure>${heading(c.title)}<div class="ml-plot"${attr}>${renderChart(visual,chartTone,profileId)}</div></figure>`
  }
  const side = s.bullets ?? s.insights ?? s.keyPoints ?? items
  const split = (a,b,ratio='1fr 1fr') => `<div class="ml-split" style="grid-template-columns:${ratio}">${a}<div class="ml-side">${b}</div></div>`
  switch (s.layout) {
    case 'bento': return bento(s,tone,chart)
    case 'magazine_split':
    case 'thesis_hero': {
      const hero = s.layout==='thesis_hero'
      const stat = s.heroStat ?? s.stat
      const story = `<div class="ml-story">
        ${hero?`<h1>${esc(s.thesis ?? s.claim ?? s.title)}</h1>${para(s.subtitle)}`:''}
        ${stat?`<div>${metric(stat)}${para(title(stat))}</div>`:''}
        ${heading(s.heading)}${para(s.narrative ?? s.description ?? s.body ?? s.summary)}${bullets(side)}${s.quote?quote(s.quote):''}
      </div>`
      return hero && (s.imageSlot || s.imagePath) ? split(story,media(s),'1.3fr 1fr') : story
    }
    case 'case_showcase': {
      const stages = ['challenge','solution','result'].map((key,i)=>{
        const value = s[key] ?? (i===2 ? s.results ?? s.impact : null)
        return {title:profileId.startsWith('zh') ? ['挑战','方案','成效'][i] : ['Challenge','Solution','Result'][i],
          description:typeof value==='string'?value:detail(value),bullets:Array.isArray(value)?value:value?.bullets}
      })
      return kpiStrip(s.kpis ?? s.metrics ?? s.roi,tone)+split(media(s),evidence({items:items.length?items:stages}),'1.4fr 1fr')
    }
    case 'executive_dashboard':
      return kpiStrip(s.kpis ?? s.metrics,tone)+split(chart(s.chart),s.table?table(s.table):evidence(s),'1.65fr 1fr')
    case 'dense_matrix': return table(s.table ?? s)
    case 'logo_proof': {
      const proof = [...list(s.testimonials ?? s.quotes ?? s.quote),...list(s.stats)]
      return logos(s)+(proof.length?columns(proof,d=>d.value!=null?`<div>${metric(d)}${para(title(d))}</div>`:quote(d),'ml-proof',2):'')
    }
    case 'visual_gallery': {
      const frames = list(s.frames)
      return `<div class="ml-gallery" data-count="${frames.length}">${frames.map(d=>media({...d,caption:[d.tag,d.caption].filter(Boolean).join(' · ')})).join('')}</div>`
    }
    case 'roadmap_gantt': return chart({type:'gantt',periods:s.periods,lanes:s.lanes,tasks:s.tasks,
      highlight:s.highlight,benchmark:s.benchmark,callout:s.callout,editableChart:s.editableChart,width:1168,height:s.soWhat?480:546})
    case 'toc': {
      const sections = list(s.sections ?? s.agenda ?? items)
      return `<div class="ml-toc"><aside>${heading(s.objective ?? s.summary ?? s.title)}
        <strong>${number(sections.length)}</strong><span>${profileId.startsWith('zh')?'章节':'Chapters'}</span></aside>
        ${columns(sections,(d,i)=>`<article class="ml-entry"><strong>${number(i+1)}</strong>
          <div>${copy(d)}</div><b>${esc(list(d.tag ?? d.keywords).join(' · '))}</b></article>`,'',sections.length>6?2:1)}</div>`
    }
    case 'summary_cta':
      return columns(list(s.actions ?? s.recommendations ?? s.bullets ?? items),(d,i)=>card(d,i,s.featuredIndex))+band(s)
    case 'kpi_hero':
    case 'kpi_rings': {
      const rings = s.layout==='kpi_rings'
      return columns(kpis,d=>`<article class="ml-card ml-kpi">${rings ?
        chart({ type:'ring_gauge',value:d.percent ?? d.value,max:d.max,unit:d.unit }) : metric(d)}
        ${copy(d)}${d.delta!=null ? `<b class="ml-delta">${esc(d.delta)}</b>` : ''}</article>`,'ml-kpis')+
        (s.chart ? chart(s.chart) : '')+band(s)
    }
    case 'quadrant':
    case 'funnel_process':
    case 'chart_focus': {
      const c = s.chart ?? { ...s, type:({quadrant:'quadrant',funnel_process:'funnel',chart_focus:'bar'})[s.layout],
        title:null,data:s.stages ?? s.steps ?? s.data ?? s.bars ?? s.values ?? items }
      const notes = s.bullets ?? s.insights ?? s.keyPoints ?? (s.chart ? items : [])
      return (list(notes).length ? split(chart(c),heading(s.insightTitle)+bullets(notes),'2.45fr 1fr') : chart(c))+band(s)
    }
    case 'dual_chart':
      return columns(s.charts ?? [s.leftChart ?? s.chart1 ?? s.chartA,s.rightChart ?? s.chart2 ?? s.chartB],c=>chart(c))+band(s)
    case 'table_clean': return table(s.table ?? s)+band(s)
    case 'architecture': return architecture(s,items)+band(s)
    case 'process_chevron':
    case 'timeline':
      return columns(list(s.steps ?? s.milestones ?? s.events ?? items),(d,i)=>
        `<article class="ml-step"><b>${esc(d.date ?? d.year ?? d.time ?? number(i+1))}</b>${copy(d)}</article>`,
        s.layout==='timeline'?'ml-timeline':'ml-chevrons',6)+band(s)
    case 'ecosystem_hub': return hub(s,list(s.nodes ?? s.spokes ?? s.partners ?? items))+band(s)
    case 'pyramid': {
      const levels = list(s.levels ?? s.layers ?? items)
      return `<div class="ml-stack ml-pyramid">${levels.map((d,i)=>
        `<div style="width:${32+65*(i+1)/levels.length}%">${copy(d)}</div>`).join('')}</div>`+band(s)
    }
    case 'org_tree': {
      const root = s.root ?? s.tree ?? s.parent
      return `<div class="ml-tree">${heading(title(root))}${columns(list(s.children ?? root?.children ?? s.branches ?? items),
        d=>`<article>${heading(title(d))}${para(detail(d))}${bullets(d.children ?? d.items)}</article>`,'',6)}</div>`+band(s)
    }
    case 'pillars': return columns(items,(d,i)=>card(d,i,s.featuredIndex))+band(s)
    case 'scorecard':
      return (s.headers || s.table ? table(s.table ?? s) : `<div class="ml-stack">${list(s.rows ?? s.metrics ?? items).map(d=>
        `<article class="ml-score">${heading(title(d))}<b>${esc(d.value ?? d.score)}</b><span>${esc(d.status ?? d.target)}</span>
        <span>${esc(detail(d))}</span></article>`).join('')}</div>`)+band(s)
    case 'comparison':
      return columns(items.length?items:[s.left ?? s.before,s.right ?? s.after],card,'ml-compare')+band(s)
    case 'device_showcase':
    case 'split_visual': {
      const mobile = s.mobileScreenshotPath || s.mobileImageSlot
      const phone = mobile ? `<div class="ml-phone">${media({imagePath:s.mobileScreenshotPath,imageSlot:s.mobileImageSlot,fit:'contain'})}</div>` : ''
      const desktop = media({imagePath:s.screenshotPath ?? s.imagePath ?? s.visualPath,imageSlot:s.imageSlot,fit:'contain',alt:s.alt})
      const visual = s.layout==='device_showcase' ?
        `<div class="ml-devices"><div class="ml-device"><div class="ml-screen"><i>●　●　●</i>${desktop}</div><div class="ml-stand"></div></div>${phone}</div>` :
        `<div class="ml-visual">${s.chart && !s.imagePath && !s.imageSlot && !s.screenshotPath && !s.visualPath ? chart(s.chart) : desktop}</div>`
      return split(visual,heading(s.heading ?? s.caption)+para(s.body ?? s.description)+bullets(side),'1.8fr 1fr')+band(s)
    }
    case 'case_study': {
      const stages = items.length ? items : ['challenge','solution','result'].map((key,i) =>
        ({ title:profileId.startsWith('zh') ? ['挑战','方案','成效'][i] : ['Challenge','Solution','Impact'][i],
          bullets:s[key] ?? (i===2 ? s.results ?? s.impact : null) }))
      return columns(stages,card,'ml-case')+band(s)
    }
    // Raw HTML is an explicit escape hatch for trusted template authors only.
    case 'raw': return s.html ?? s.rawHtml ?? para(s.body)
  }
}

function stylesheet(assets,mode) {
  const { clean,tokens,profile } = assets
  const fonts = tokens.fonts[profile.lang==='en'?'latinStack':'cjkStack'].map(v=>v==='sans-serif'?v:JSON.stringify(v)).join(',')
  return `
.slide,.slide *{box-sizing:border-box}
.slide{
  --gap:20px;--pad:20px;--text-h2:26px;--text-h3:17px;--text-body:14.5px;--text-meta:12.5px;
  --ink:${clean?'#0F2744':'#042765'};--body:#243958;--muted:#506480;
  --accent:${clean?'#0EA5E9':'#1E5096'};--bright:#3578F4;--rule:#DCE3EE;--tint:${clean?'#F5F7FB':'#F7F9FC'};
  position:relative;width:1280px;height:720px;flex:none;overflow:hidden;
  background:#FFFFFF;color:var(--body);font:var(--text-body)/1.55 ${fonts};
  font-variant-numeric:tabular-nums;overflow-wrap:anywhere;flex-direction:column;
}
.slide[data-tone="dark"]{
  --ink:#fff;--body:#EDF4FF;--muted:#C9DCF7;--accent:#80C7FF;--bright:#41BFFF;--rule:#496394;--tint:#FFFFFF12;
  background:#040F2A ${clean?'':`url("${assets.darkBackground}") center/cover`};
}
${clean?'':`.slide[data-layout="cover"],.slide[data-layout="closing"]{--muted:#E3EEFF;--rule:rgba(255,255,255,.32);background:#042765 url("${assets.coverBackground}") center/cover}`}
.ml-cover-outline{position:absolute;inset:0;width:1280px;height:720px;opacity:1;pointer-events:none}
.ml-chrome{position:absolute;inset:0;pointer-events:none;color:var(--muted);font-size:var(--text-meta);z-index:3}
.ml-logo{position:absolute;top:22px;right:48px;width:214px;height:58px;object-fit:contain;object-position:right center}
[data-layout="cover"] .ml-logo{top:34px;right:56px;width:181px;height:57px}
[data-layout="cover"][lang="en"] .ml-logo{width:231px;height:56px}
.ml-credit{position:absolute;left:64px;bottom:18px;width:64px;height:24.25px;object-fit:contain}
.ml-source{position:absolute;left:148px;right:136px;bottom:16px;line-height:16px;white-space:normal;overflow-wrap:anywhere}
.ml-page{position:absolute;right:56px;bottom:20px;font-variant-numeric:tabular-nums}
.slide h1,.slide h2,.slide h3,.slide p,.slide ul,.slide figure{margin:0}
.slide h1,.slide h2,.slide h3{color:var(--ink);font-weight:700}
.slide h1{font-size:46px;line-height:1.22;letter-spacing:-.02em;white-space:pre-line}
.slide h1.ml-long{font-size:38px}
.ml-front{position:absolute;left:78px;top:118px;bottom:135px;width:825px;display:flex;flex-direction:column;justify-content:center;gap:24px}
.ml-front p{font-size:var(--text-h3)}
.ml-meta{position:absolute;bottom:96px;left:78px;width:760px;display:flex;gap:42px;border-top:1px solid var(--rule);padding-top:18px}
.ml-qr{position:absolute;right:124px;top:260px;width:186px;height:186px;object-fit:contain;background:white;padding:8px}
.ml-number{font-size:120px;font-weight:700;line-height:1;color:var(--accent)}
.ml-header{position:absolute;top:30px;left:64px;right:236px}
.ml-title{font-size:var(--text-h2);line-height:1.22;letter-spacing:-.02em}
.ml-header p{margin-top:5px;color:var(--muted);line-height:1.3}
.ml-header:has(p) .ml-title{line-height:1.16}
.slide[data-density="impact"]{--text-body:17px;--text-h3:20px;--text-h2:34px;--gap:24px}
.slide[data-density="impact"] .ml-title{font-size:34px}
.slide[data-density="impact"] .ml-value{font-size:64px}
.slide[data-density="impact"] .ml-story .ml-value{font-size:76px}
.slide h3{font-size:var(--text-h3);line-height:1.38}
.slide p,.slide li{font-size:var(--text-body)}
.slide ul{padding:0;list-style:none;display:grid;gap:13px}
.slide li{display:flex;align-items:flex-start;gap:11px}
.ml-bullet-dot{display:inline-block;flex:none;width:6px;height:6px;margin-top:8px;background:var(--bright)}
.ml-body{position:absolute;left:64px;top:116px;width:1152px;height:528px;display:flex;flex-direction:column;gap:var(--gap)}
.ml-body *{min-width:0;min-height:0}
.slide[data-density="dense"]{--gap:12px;--pad:13px 15px;--text-h2:23px;--text-h3:14.5px;--text-body:12.5px;--text-meta:11.5px;line-height:1.45}
[data-density="dense"] .ml-header{left:56px;top:22px}
[data-density="dense"] .ml-header p{font-size:13px}
[data-density="dense"] .ml-credit{left:56px}
[data-density="dense"] .ml-body{left:56px;top:94px;width:1168px;height:560px}
[data-density="dense"] .ml-header:has(p)+.ml-body{top:108px;height:546px}
[data-density="dense"] ul{gap:8px}
.slide[data-density="dense"] :is(th,td),.slide .ml-zone :is(th,td){font-size:12px;padding:6px 10px}
.ml-sowhat{margin-top:auto;flex:none;display:flex;align-items:center;gap:18px;min-height:48px;border-left:5px solid #042765;padding:10px 20px;background:#EAF2FF;color:#243958;--ink:#042765}
.slide>.ml-sowhat{position:absolute;left:64px;bottom:64px;width:1152px}
.slide:has(>.ml-sowhat) .ml-meta{bottom:126px}
.ml-sowhat h3{font-size:var(--text-h3)}
.ml-sowhat p{flex:1}
.ml-grid,.ml-split{display:grid;grid-template-columns:repeat(var(--cols),minmax(0,1fr));grid-auto-rows:1fr;gap:var(--gap);flex:1}
.ml-side,.ml-card,.ml-step,.ml-tree article{display:flex;flex-direction:column;justify-content:center;gap:var(--gap)}
.ml-card,.ml-step{border-top:3px solid var(--accent);padding:var(--pad);background:var(--tint)}
.ml-kpi{text-align:center;align-items:center;gap:10px}
.ml-index,.ml-entry strong{font-size:27px;line-height:1.15;color:var(--accent)}
.ml-icon,.ml-icon svg{width:44px;height:44px;color:var(--accent)}
.ml-entry{display:flex;align-items:center;gap:26px;border-top:1px solid var(--rule);padding:18px}
.ml-entry p{margin-top:8px}
.ml-value{font-size:42px;line-height:1.2;font-weight:700;color:var(--accent)}
.ml-value small{font-size:17px;margin-left:5px}
.ml-delta{color:var(--accent);font-weight:700}
.ml-kpis:has(+figure){flex:0 0 140px}
.ml-kpis:has(+figure) .ml-card{gap:6px;padding:10px}
.ml-kpi figure{width:100%;flex:0 1 230px}
.ml-insight{display:flex;flex-direction:column;justify-content:center;gap:14px;border-left:3px solid var(--bright);background:var(--tint);padding:18px 25px}
.ml-insight .ml-grid:empty{display:none}
[data-layout="kpi_hero"] .ml-insight{min-height:124px}
.ml-insight .ml-grid{flex:0 0 auto}
.slide figure,.ml-visual{display:flex;flex-direction:column;flex:1;gap:10px}
.ml-plot{flex:1;position:relative}
.ml-chart-svg{position:absolute;inset:0}
.slide table{width:100%;height:100%;border-collapse:collapse;table-layout:fixed}
.slide table:has(+aside){height:auto;flex:1}
.slide th,.slide td{padding:10px 16px;text-align:left;border-bottom:1px solid var(--rule)}
.slide th{background:#1E5096;color:#fff;font-size:17px}
.slide tbody tr:nth-child(even){background:var(--tint)}
.ml-stack,.ml-tree{display:flex;flex:1;flex-direction:column;gap:10px}
.ml-score{display:flex;flex:1;align-items:center;gap:24px;background:var(--tint);padding:10px 22px;border-left:3px solid var(--accent)}
.ml-step{border:0;background:none;padding:18px 0}
.ml-step>b{color:white;background:#1E5096;padding:20px 12px;text-align:center;font-size:17px;clip-path:polygon(0 0,90% 0,100% 50%,90% 100%,0 100%,10% 50%)}
.ml-step:nth-child(even)>b{background:#3578F4}
.ml-timeline{gap:0;background:var(--tint)}
.ml-timeline .ml-step{padding:22px;border-right:1px solid var(--rule)}
.ml-timeline .ml-step>b{clip-path:none;background:none;color:var(--accent);text-align:left;border-bottom:3px solid var(--bright);padding:12px 0}
.ml-architecture{flex:1;display:flex;gap:12px}
.ml-side-pillar{display:flex;flex-direction:column;align-items:center;justify-content:space-evenly;background:#1E5096;color:white;--ink:white;width:12%;padding:10px;text-align:center}
.ml-layer{flex:1;position:relative;display:flex;gap:8px}
.ml-layer>h3{width:17%;display:grid;place-content:center;text-align:center;background:#042765;color:white;padding:6px}
.ml-layer .ml-grid{gap:6px}
.ml-layer .ml-grid>div{display:grid;place-content:center;background:var(--tint);text-align:center;padding:5px;border:1px solid var(--rule)}
.ml-layer+.ml-layer:before{content:"";position:absolute;top:-9px;left:50%;height:8px;width:30px;clip-path:polygon(0 0,50% 44%,100% 0,100% 50%,50% 100%,0 50%);background:var(--accent)}
.ml-hub{position:relative;flex:1;container-type:size}
.ml-hub-links{position:absolute;inset:0;stroke:var(--rule);stroke-width:1.5;fill:var(--accent)}

.ml-center,.ml-node{position:absolute;transform:translate(-50%,-50%);display:flex;align-items:center;justify-content:center;text-align:center}
.ml-center{left:50%;top:50%;width:min(19%,40cqh);aspect-ratio:1;flex-direction:column;background:#1E5096;border-radius:50%;padding:10px;color:white;--ink:white;outline:1px solid var(--rule);outline-offset:8px}
.ml-node{min-height:14%;width:21%;background:#F7F9FC;border-bottom:2px solid var(--bright);padding:12px 8px;gap:10px}
[data-tone="dark"] .ml-node{background:#163564}
.ml-node .ml-icon,.ml-node .ml-icon svg{height:28px;width:28px}

.ml-pyramid{align-items:center;gap:5px;clip-path:polygon(34% 0,66% 0,99% 100%,1% 100%)}
.ml-pyramid>div{flex:1;display:grid;place-content:center;text-align:center;background:#1E5096;color:white;--ink:white}
.ml-pyramid>div:nth-child(even){background:#253E96}
.ml-tree{justify-content:center;align-items:center;gap:42px}
.ml-tree>h3{position:relative;background:#1E5096;padding:22px 46px;color:white}
.ml-tree>.ml-grid{flex:0 1 60%;width:100%;border-top:1px solid var(--rule);padding-top:42px}
.ml-tree article{position:relative;justify-content:flex-start;padding:25px;background:var(--tint);border-top:2px solid var(--accent)}
.ml-tree article:before,.ml-tree>h3:after{content:"";position:absolute;left:50%;height:44px;bottom:100%;border-left:1px solid var(--rule)}
.ml-tree>h3:after{top:100%}
.ml-score{display:grid;grid-template-columns:2fr 1fr 1fr 3fr}
.ml-score b{font-size:17px;color:var(--accent)}
.ml-compare article+article,.ml-case article:last-child{border-color:var(--bright)}
.ml-devices{display:flex;gap:16px;align-items:center}
.ml-phone{display:flex;height:68%;aspect-ratio:9/19;border:8px solid #101D34;border-radius:25px;overflow:hidden}
.ml-device{height:100%;flex:1;display:flex;flex-direction:column;justify-content:center;align-items:center}
.ml-screen{width:100%;height:82%;border:9px solid #101D34;border-bottom-width:16px;border-radius:14px;overflow:hidden;display:flex;flex-direction:column;background:var(--tint)}
.ml-devices .ml-media:has(.ml-photo){background:#fff}
.ml-screen i{font:12.5px/24px Arial;color:#70829A;padding-left:12px;background:#F5F7FB}
.ml-stand{width:38%;height:50px;background:#A7B4C7;clip-path:polygon(38% 0,62% 0,67% 82%,100% 90%,100% 100%,0 100%,0 90%,33% 82%)}
.ml-photo{flex:1;width:100%;height:0;object-fit:contain}
.ml-bleed{position:absolute;inset:0 0 0 auto;width:42%;display:flex;border-left:4px solid #3578F4}
.slide:has(.ml-bleed) :is(.ml-front,.ml-meta){width:596px}
.slide:has(.ml-bleed) .ml-logo{background:#fff}
.slide[data-tone="dark"]:has(.ml-bleed) .ml-logo{background:#042765}
.slide:has(.ml-bleed .ml-image-slot) .ml-logo{background:transparent}
.ml-bleed .ml-image-slot{padding-block:104px}
.ml-bleed .ml-slot-badge{bottom:65px}
[data-variant="editorial-bold"] .ml-front{width:1050px;border-left:8px solid #80C7FF;padding-left:38px}
[data-variant="editorial-bold"] h1{font-size:68px;line-height:1.1}
[data-variant="editorial-bold"] h1.ml-long{font-size:52px}
.ml-preview{flex:none;border-top:1px solid var(--rule);padding-top:16px;font-weight:700}
.ml-toc{flex:1;display:grid;grid-template-columns:34% 1fr;gap:30px}
.ml-toc aside{background:#042765;--ink:white;color:white;padding:36px;display:flex;flex-direction:column}
.ml-toc aside h3{font-size:26px}
.ml-toc aside strong{margin-top:auto;font-size:82px;line-height:1.1;color:#80C7FF}
.ml-toc .ml-grid{gap:0 20px}
.ml-entry>b{margin-left:auto;color:var(--muted);font-size:var(--text-meta)}
.ml-card:has(.ml-card-head){justify-content:space-evenly}
.ml-card-copy{display:grid;gap:var(--gap)}
.ml-card-copy:empty{display:none}
.ml-card-copy ul{gap:18px}
.ml-card-copy li{padding-bottom:6px}
[data-density="dense"] .ml-card:has(.ml-card-head){padding:var(--pad)}
.ml-card-head{display:flex;align-items:center;gap:14px;padding-bottom:15px;border-bottom:1px solid var(--rule)}
.ml-card-head h3{flex:1}
.ml-card footer{border-top:1px solid var(--rule);padding-top:12px;font-weight:700;color:var(--accent);font-size:22px}
.ml-featured,.ml-zone:is([data-surface="navy"],[data-surface="accent"]){
  background:#042765;--ink:#fff;--body:#E8F1FF;--muted:#B8D2F8;--accent:#80C7FF;--bright:#80C7FF;--rule:#51709F;--tint:rgba(255,255,255,.07);color:var(--body)
}
.ml-zone[data-surface="accent"]{background:#1E5096}
.ml-bento{display:grid;flex:1;grid-template-columns:repeat(12,minmax(0,1fr));grid-template-rows:repeat(6,minmax(0,1fr));gap:var(--gap)}
.ml-zone{display:flex;flex-direction:column;gap:8px;padding:var(--pad);container-type:size}
.ml-zone[data-surface="tint"]{background:var(--tint);border:1px solid var(--rule)}
.ml-zone[data-surface="outline"]{border:1px solid var(--rule)}
.ml-zone:is([data-surface="bleed"],[data-surface="plain"]){padding:0}
.ml-zone[data-kind="kpi_strip"]:not([data-surface="bleed"]){padding-block:6px}
.ml-zone>h3,.ml-zone figure>h3{flex:none}
.ml-zone .ml-grid{gap:8px}
.ml-zone .ml-hub-links circle{stroke-width:1}
.ml-zone .ml-hub .ml-node{width:23%;font-size:12px}
.ml-zone .ml-hub h3{font-size:13px}
.ml-zone .ml-step{gap:6px;padding:4px}
.ml-zone .ml-step>b{padding:8px}
.ml-zone .ml-node{padding:6px;gap:4px}
.ml-callout-block{display:flex;flex:1;flex-direction:column;justify-content:center;gap:12px}
.ml-callout-block .ml-value{display:block;line-height:1.12}
.ml-strip{flex:0 0 100px;background:var(--tint);gap:0}
.ml-zone .ml-strip{flex:1;background:none;gap:0}
.ml-kpi-cell{display:grid;grid-template-columns:1fr auto;align-content:center;align-items:center;column-gap:8px;padding:0 15px}
.ml-kpi-cell+.ml-kpi-cell{border-left:1px solid var(--rule)}
.ml-kpi-cell>span{color:var(--muted);font-size:var(--text-meta)}
.ml-kpi-cell .ml-value{font-size:28px;grid-row:2}
.ml-kpi-cell .ml-delta{grid-area:1/2;text-align:right}
.ml-kpi-cell .ml-sparkline{grid-area:2/2;max-width:100%;justify-self:end}
.ml-progress{height:4px;background:var(--rule);grid-column:1/-1;margin-top:5px}
.ml-progress i{display:block;height:100%;background:var(--bright)}
@container (height < 79px){
  .ml-kpi-cell .ml-value{font-size:21px}
  .ml-kpi-cell{padding:0 10px}
  .ml-kpi-cell .ml-progress{margin-top:2px;height:3px}
}
.ml-status,.ml-harvey{display:inline-block;margin-right:7px;vertical-align:middle}
.ml-status{width:8px;height:8px;border-radius:50%;background:#94A3B8}
.ml-status[data-status="good"]{background:#10B981}
.ml-status[data-status="warn"]{background:#F59E0B}
.ml-status[data-status="bad"]{background:#EF4444}
.ml-harvey{width:15px;height:15px;color:var(--accent)}
.slide td.ml-mark{background:#3578F41A;color:var(--ink);font-weight:700}
.slide th.ml-mark{background:#042765}
.ml-evidence-list{gap:0 18px;align-self:stretch}
.ml-evidence{display:flex;align-items:center;gap:12px;border-top:1px solid var(--rule)}
.ml-evidence>div:not(.ml-icon){flex:1}
.ml-evidence>b{color:var(--accent)}
.ml-evidence .ml-index{font-size:18px}
.ml-evidence :is(.ml-icon,svg){width:28px;height:28px}
.ml-quote{display:flex;align-items:center;flex:1;gap:16px;font-size:var(--text-h3);color:var(--ink)}
.ml-quote p{margin-top:8px;color:var(--muted)}
.ml-avatar,.ml-quote .ml-image-slot{flex:none;width:32%;height:100%;object-fit:contain}
.ml-wall{gap:0;background:white;border:1px solid var(--rule)}
.ml-partner{border:1px solid #EDF1F6;display:flex;flex-direction:column;align-items:center;justify-content:center;background:white;color:#506480;--ink:#042765;padding:12px}
.ml-partner-logo{width:78%;height:58%;object-fit:contain}
.ml-proof{flex:0 0 126px;background:var(--tint);padding:18px 26px;align-items:center}
.ml-gallery{display:grid;grid-template-columns:1.3fr 1fr;grid-auto-rows:1fr;gap:var(--gap);flex:1}
.ml-gallery[data-count="3"]>:first-child{grid-row:span 2}
.ml-gallery[data-count="4"]{grid-template-columns:1.5fr 1fr 1fr}
.ml-gallery[data-count="4"]>:first-child{grid-row:span 2}
.ml-gallery[data-count="4"]>:nth-child(2){grid-column:span 2}
.ml-story{display:flex;flex-direction:column;justify-content:center;gap:var(--gap);flex:1}
.ml-story h1{font-size:42px;max-width:940px}
.ml-story .ml-value{display:block;font-size:72px;line-height:1.15;margin-bottom:10px}
.ml-story .ml-value small{font-size:32px}
.ml-story .ml-quote{flex:none;border-left:4px solid var(--bright);padding-left:20px}
[data-layout="magazine_split"] .ml-bleed{width:44%}
[data-layout="magazine_split"] :is(.ml-body,.ml-header){width:592px}
.slide[data-layout="magazine_split"][data-image-side="left"] .ml-bleed{left:0;border:0;border-right:4px solid #3578F4}
.slide[data-layout="magazine_split"][data-image-side="left"] :is(.ml-body,.ml-header){left:618px}
.slide[data-layout="magazine_split"][data-image-side="left"] .ml-header{width:392px}
.ml-media{display:flex;flex:1;flex-direction:column;position:relative;background:var(--tint)}
.ml-media[data-fit="cover"] .ml-photo{object-fit:cover}
.ml-frame-browser,.ml-frame-device{border:6px solid #101D34;border-radius:10px;overflow:hidden}
.ml-frame-browser i{background:#F5F7FB;color:#70829A;padding:4px 12px}
.ml-caption{position:absolute;inset:auto 0 0;background:#042765E8;color:white;padding:10px 16px;font-weight:700}
.ml-image-slot{flex:1;width:100%;position:relative;display:grid;place-items:center;container-type:size;
  background:#3578F40C;color:var(--accent);border:1.5px dashed #94A3B8;text-align:center;padding:12px}
.ml-media:has(.ml-caption) .ml-image-slot{margin-bottom:42px}
.ml-slot-inner{display:grid;justify-items:center;gap:clamp(4px,3cqh,16px);max-width:94%}
.ml-slot-icon,.ml-slot-icon svg{width:clamp(22px,16cqmin,62px);height:clamp(22px,16cqmin,62px)}
.ml-slot-subject{color:var(--ink);font-size:clamp(13px,6cqw,24px);line-height:1.25}
.slide .ml-slot-guidance{font-size:clamp(11px,3.6cqw,14px);color:var(--muted)}
.ml-slot-badge{position:absolute;bottom:14px;right:16px;font-weight:700;font-size:var(--text-meta)}
.ml-slot-corner{position:absolute;width:18px;height:18px;border:solid var(--bright)}
.ml-sc-tl{top:-1px;left:-1px;border-width:3px 0 0 3px}
.ml-sc-tr{top:-1px;right:-1px;border-width:3px 3px 0 0}
.ml-sc-bl{bottom:-1px;left:-1px;border-width:0 0 3px 3px}
.ml-sc-br{bottom:-1px;right:-1px;border-width:0 3px 3px 0}
@container (height < 150px){
  .ml-slot-inner{grid-template-columns:auto 1fr;align-items:center;column-gap:10px;margin-bottom:15px}
  .ml-slot-icon{grid-row:span 2}
  .ml-slot-subject{font-size:14px}
  .slide .ml-slot-guidance{font-size:11px}
  .ml-slot-badge{font-size:10px;bottom:4px}
}
${mode==='pptx' ? `.slide{display:flex;page-break-after:always}` : `
.slide{transition:opacity 180ms ease-out,transform 180ms ease-out}
@media (prefers-reduced-motion: reduce){.slide{transition:none}}`}
`
}

export function renderSlidesDocument(input, { mode='html' }={}) {
  const { spec,warnings,errors } = normalizeSpec(input)
  if (errors.length) throw new TypeError(errors.join('\n'))
  const assets = getBrandAssets(spec.profile)
  const { profile,clean } = assets
  const slidesHtml = spec.slides.map((s,i) => {
    const cover = s.layout==='cover', section = s.layout==='section', closing = s.layout==='closing'
    const front = cover || section || closing
    const tone = front && !clean ? 'dark' : s.tone ?? profile.tone
    const dark = tone==='dark'
    const titleText = String(s.title ?? (cover ? spec.title : '') ?? '')
    const metadata = [s.presenter ?? s.author ?? spec.presenter,s.department ?? s.company ?? spec.department,s.date ?? spec.date].filter(Boolean)
    const long = (titleText.match(/\p{Script=Han}|[\u3040-\u30ff\uac00-\ud7af]/gu) ?? []).length>18 || titleText.length>48
    const {density,variant} = s
    const splitFront = (cover && variant==='split-photo') || (section && variant==='split-visual')
    const magazine = s.layout==='magazine_split'
    const preview = section && s.previewItems ? columns(list(s.previewItems),(v,j)=>
      `<div>${number(j+1)}　${esc(title(v))}</div>`,'ml-preview') : ''
    const body = front ? `
      ${!section && !clean && !splitFront ? `<img class="ml-cover-outline" alt="" src="${assets.coverArtwork}">` : ''}
      ${splitFront ? `<div class="ml-bleed">${media(s)}</div>` : ''}
      <div class="ml-front">${section ? `<b class="ml-number">${esc(s.number ?? s.sectionNumber ?? number(i+1))}</b>` : ''}
        <h1 class="${long?'ml-long':''}">${esc(titleText)}</h1>${para(s.subtitle ?? s.message ?? s.supporting)}${preview}
      </div>${cover ? `<div class="ml-meta">${metadata.map(v=>`<span>${esc(v)}</span>`).join('')}</div>` : ''}
      ${closing ? image(s.qrImagePath,'ml-qr') : ''}${takeaway(s)}` :
      `${magazine ? `<div class="ml-bleed">${media(s)}</div>` : ''}
       ${s.layout==='thesis_hero'?'':`<header class="ml-header"><h2 class="ml-title">${esc(titleText)}</h2>${para(s.subtitle)}</header>`}
       <div class="ml-body" data-density="${density}">${slideBody(s,tone,spec.profile,mode)}${takeaway(s)}</div>`
    return `<section class="slide" id="${esc(s.id)}" data-slide-id="${esc(s.id)}" lang="${profile.lang}" data-layout="${s.layout}" data-variant="${esc(variant)}" data-role="${esc(s.role)}" data-image-side="${s.imageSide==='left'?'left':'right'}" data-tone="${tone}" data-profile="${spec.profile}" data-credit="${spec.credit}" data-density="${density}">
      ${body}
      <div class="ml-chrome">
        ${clean ? '' : `<img class="ml-logo" data-tone="${tone}" alt="Minglue" src="${dark?assets.wordmarkDark:assets.wordmarkLight}">`}
        ${spec.credit ? `<img class="ml-credit" data-tone="${tone}" alt="业问" src="${dark?assets.creditDark:assets.creditLight}">` : ''}
        <div class="ml-source">${esc(list(s.source).join(' · '))}</div>
        <span class="ml-page">${number(i+1)}</span>
      </div>
    </section>`
  }).join('\n')
  return { css:stylesheet(assets,mode),slidesHtml,profile,slideIds:spec.slides.map(s=>s.id),warnings }
}
