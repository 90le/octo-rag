import { createHash } from 'node:crypto'
import { readFileSync, realpathSync, lstatSync, openSync, closeSync, fstatSync, constants } from 'node:fs'
import { isAbsolute, relative, resolve, parse, join, sep } from 'node:path'
import { normalizeSpec, PROFILES } from './schema.mjs'
import { esc, renderChart } from './charts-svg.mjs'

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
    const rel = relative(resolve(root),file)
    if (isAbsolute(rel) || rel === '..' || rel.startsWith('..'+sep)) throw new Error('Image outside session input directory')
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
function card(d,i) {
  const svg = icon(d?.icon)
  return `<article class="ml-card">${svg ? `<div class="ml-icon" data-icon="${esc(d.icon)}">${svg}</div>` :
    `<b class="ml-index">${number(i+1)}</b>`}${d?.value!=null ? metric(d) : ''}${copy(d)}</article>`
}
function band(s) {
  const line = s.insight ?? s.takeaway ?? s.summary ?? s.conclusion ?? s.cta ?? s.action
  const points = list(s.highlights ?? s.summaryPoints)
  if (!line && !points.length) return ''
  return `<aside class="ml-insight">${heading(title(line))}${para(detail(line))}${columns(points,d=>`<div>${esc(title(d))}${para(detail(d))}</div>`)}</aside>`
}
function table(data) {
  const rows = list(data.rows ?? data.data)
  const headers = list(data.headers ?? data.columns ?? (rows[0] && Object.keys(rows[0])))
  return `<table><thead><tr>${headers.map(h=>`<th>${esc(title(h))}</th>`).join('')}</tr></thead>
    <tbody>${rows.map(row=>`<tr>${(Array.isArray(row)?row:headers.map(k=>row[k.key ?? title(k)])).map(cell =>
      `<td>${esc(cell?.value ?? title(cell))}</td>`).join('')}</tr>`).join('')}</tbody></table>`
}
function slideBody(s,tone,profileId,mode) {
  const items = itemsOf(s), kpis = list(s.kpis ?? s.metrics ?? items)
  const chart = c => {
    if (!c) return ''
    const attr = mode === 'pptx' && c.editableChart === true ? ` data-pptx-chart="${esc(JSON.stringify(c))}"` : ''
    const visual = s.layout==='dual_chart' ? {...c,compact:true} : s.layout==='kpi_hero' ? {...c,wide:true} : c
    return `<figure>${heading(c.title)}<div class="ml-plot"${attr}>${renderChart(visual,tone,profileId)}</div></figure>`
  }
  const side = s.bullets ?? s.insights ?? s.keyPoints ?? items
  const split = (a,b,ratio='1fr 1fr') => `<div class="ml-split" style="grid-template-columns:${ratio}">${a}<div class="ml-side">${b}</div></div>`
  switch (s.layout) {
    case 'toc':
      return columns(list(s.sections ?? s.agenda ?? items),(d,i)=>
        `<article class="ml-entry"><strong>${number(i+1)}</strong><div>${copy(d)}</div></article>`,'ml-toc',items.length>6?3:2)
    case 'summary_cta':
      return columns(list(s.actions ?? s.recommendations ?? s.bullets ?? items),card)+band(s)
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
      return columns(s.charts ?? [s.leftChart ?? s.chart1 ?? s.chartA,s.rightChart ?? s.chart2 ?? s.chartB],chart)+band(s)
    case 'table_clean': return table(s.table ?? s)+band(s)
    case 'architecture':
      return `<div class="ml-stack">${list(s.layers ?? items).map(d=>`<div class="ml-layer">${heading(title(d))}
        ${columns(list(d.items ?? d.modules ?? d.components ?? detail(d)),v=>`<div>${esc(title(v))}${para(detail(v))}</div>`,'',6)}</div>`).join('')}</div>`+band(s)
    case 'process_chevron':
    case 'timeline':
      return columns(list(s.steps ?? s.milestones ?? s.events ?? items),(d,i)=>
        `<article class="ml-step"><b>${esc(d.date ?? d.year ?? d.time ?? number(i+1))}</b>${copy(d)}</article>`,
        s.layout==='timeline'?'ml-timeline':'ml-chevrons',6)+band(s)
    case 'ecosystem_hub': {
      const nodes = list(s.nodes ?? s.spokes ?? s.partners ?? items)
      const center = s.center ?? s.hub
      return `<div class="ml-hub"><div class="ml-center">${copy(center)}</div>${nodes.map((d,i)=>{
        const a = Math.PI*2*i/nodes.length
        const x = 50+38*Math.cos(a), y = 50+37*Math.sin(a)
        return `<div class="ml-node" style="left:${x}%;top:${y}%">${copy(d)}</div>`
      }).join('')}</div>`+band(s)
    }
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
    case 'pillars': return columns(items,card)+band(s)
    case 'scorecard':
      return (s.headers || s.table ? table(s.table ?? s) : `<div class="ml-stack">${list(s.rows ?? s.metrics ?? items).map(d=>
        `<article class="ml-score">${heading(title(d))}<b>${esc(d.value ?? d.score)}</b><span>${esc(d.status ?? d.target)}</span>
        <span>${esc(detail(d))}</span></article>`).join('')}</div>`)+band(s)
    case 'comparison':
      return columns(items.length?items:[s.left ?? s.before,s.right ?? s.after],card,'ml-compare')+band(s)
    case 'device_showcase':
    case 'split_visual': {
      const img = image(s.screenshotPath ?? s.imagePath ?? s.visualPath,'ml-photo',s.alt)
      const visual = s.layout==='device_showcase' ? `<div class="ml-device"><div class="ml-screen"><i>●　●　●</i>${img}</div><div class="ml-stand"></div></div>` :
        `<div class="ml-visual">${img || chart(s.chart)}</div>`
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
  --text-h2:27px;--text-h3:17px;--text-body:14.5px;--text-meta:12.5px;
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
.ml-credit{position:absolute;left:64px;bottom:20px;width:64px;height:24.25px;object-fit:contain}
.ml-source{position:absolute;left:152px;right:148px;bottom:18px;line-height:16px;white-space:normal;overflow-wrap:anywhere}
.ml-page{position:absolute;right:64px;bottom:22px;font-variant-numeric:tabular-nums}
.slide h1,.slide h2,.slide h3,.slide p,.slide ul,.slide figure{margin:0}
.slide h1,.slide h2,.slide h3{color:var(--ink);font-weight:700}
.slide h1{font-size:46px;line-height:1.22;letter-spacing:-.02em;white-space:pre-line}
.slide h1.ml-long{font-size:38px}
.ml-front{position:absolute;left:78px;top:118px;bottom:135px;width:825px;display:flex;flex-direction:column;justify-content:center;gap:24px}
.ml-front p{font-size:var(--text-h3)}
.ml-meta{position:absolute;bottom:96px;left:78px;width:760px;display:flex;gap:42px;border-top:1px solid var(--rule);padding-top:18px}
.ml-qr{position:absolute;right:124px;top:260px;width:186px;height:186px;object-fit:contain;background:white;padding:8px}
.ml-number{font-size:120px;font-weight:700;line-height:1;color:var(--accent)}
.ml-header{position:absolute;top:31px;left:64px;right:236px}
.ml-title{font-size:var(--text-h2);line-height:1.22;letter-spacing:-.02em}
.ml-header p{margin-top:6px;color:var(--muted)}
.slide h3{font-size:var(--text-h3);line-height:1.38}
.slide p,.slide li{font-size:var(--text-body)}
.slide ul{padding:0;list-style:none;display:grid;gap:13px}
.slide li{display:flex;align-items:flex-start;gap:11px}
.ml-bullet-dot{display:inline-block;flex:none;width:6px;height:6px;margin-top:8px;background:var(--bright)}
.ml-body{position:absolute;left:64px;top:120px;width:1152px;height:524px;display:flex;flex-direction:column;gap:22px}
.ml-body *{min-width:0;min-height:0}
.ml-body[data-density="compact"]{--pad:16px;--gap:15px;gap:15px}
.ml-body[data-density="spacious"]{--pad:32px;--gap:28px}
.ml-body[data-density="spacious"] ul{gap:16px}
.ml-grid,.ml-split{display:grid;grid-template-columns:repeat(var(--cols),minmax(0,1fr));grid-auto-rows:1fr;gap:22px;flex:1}
.ml-side,.ml-card,.ml-step,.ml-tree article{display:flex;flex-direction:column;justify-content:center;gap:var(--gap,22px)}
.ml-card,.ml-step{border-top:3px solid var(--accent);padding:var(--pad,24px);background:var(--tint)}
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
.ml-layer,.ml-score{display:flex;flex:1;align-items:center;gap:24px;background:var(--tint);padding:10px 22px;border-left:3px solid var(--accent)}
.ml-layer h3{width:168px}
.ml-layer .ml-grid>div{border-left:1px solid var(--rule);padding-left:20px}
.ml-step{border:0;background:none;padding:18px 0}
.ml-step>b{color:white;background:#1E5096;padding:20px 12px;text-align:center;font-size:17px;clip-path:polygon(0 0,90% 0,100% 50%,90% 100%,0 100%,10% 50%)}
.ml-step:nth-child(even)>b{background:#3578F4}
.ml-timeline{gap:0;background:var(--tint)}
.ml-timeline .ml-step{padding:22px;border-right:1px solid var(--rule)}
.ml-timeline .ml-step>b{clip-path:none;background:none;color:var(--accent);text-align:left;border-bottom:3px solid var(--bright);padding:12px 0}
.ml-hub{position:relative;flex:1}
.ml-center,.ml-node{position:absolute;transform:translate(-50%,-50%);display:grid;place-content:center;text-align:center}
.ml-center{left:50%;top:50%;width:212px;height:212px;background:#1E5096;border-radius:50%;padding:22px;color:white;--ink:white;outline:1px solid var(--rule);outline-offset:14px}
.ml-node{width:22%;background:var(--tint);border-bottom:2px solid var(--bright);padding:16px}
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
.ml-device{display:flex;flex-direction:column;justify-content:center;align-items:center}
.ml-screen{width:100%;height:82%;border:9px solid #101D34;border-bottom-width:16px;border-radius:14px;overflow:hidden;display:flex;flex-direction:column;background:#F5F7FB}
.ml-screen i{font:12.5px/24px Arial;color:#70829A;padding-left:12px}
.ml-stand{width:38%;height:50px;background:#A7B4C7;clip-path:polygon(38% 0,62% 0,67% 82%,100% 90%,100% 100%,0 100%,0 90%,33% 82%)}
.ml-photo{flex:1;width:100%;height:0;object-fit:contain}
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
    const density = [itemsOf(s),s.rows,s.metrics,s.kpis,s.steps,s.milestones].some(a=>a?.length>4) ||
      JSON.stringify(s).length>850 ? 'compact' : s.chart || s.charts ? 'normal' : 'spacious'
    const body = front ? `
      ${!section && !clean ? `<img class="ml-cover-outline" alt="" src="${assets.coverArtwork}">` : ''}
      <div class="ml-front">${section ? `<b class="ml-number">${esc(s.number ?? s.sectionNumber ?? number(i+1))}</b>` : ''}
        <h1 class="${long?'ml-long':''}">${esc(titleText)}</h1>${para(s.subtitle ?? s.message ?? s.supporting)}
      </div>${cover ? `<div class="ml-meta">${metadata.map(v=>`<span>${esc(v)}</span>`).join('')}</div>` : ''}
      ${closing ? image(s.qrImagePath,'ml-qr') : ''}` :
      `<header class="ml-header"><h2 class="ml-title">${esc(titleText)}</h2>${para(s.subtitle)}</header>
       <div class="ml-body" data-density="${density}">${slideBody(s,tone,spec.profile,mode)}</div>`
    return `<section class="slide" id="${esc(s.id)}" data-slide-id="${esc(s.id)}" lang="${profile.lang}" data-layout="${s.layout}" data-tone="${tone}" data-profile="${spec.profile}" data-credit="${spec.credit}" data-density="${density}">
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
