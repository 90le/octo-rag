import test from 'node:test'
import assert from 'node:assert/strict'
import { fileURLToPath } from 'node:url'
import { join } from 'node:path'
import { mkdtempSync, rmSync, readFileSync, writeFileSync, mkdirSync, symlinkSync, truncateSync } from 'node:fs'
import * as kit from '../scripts/index.mjs'

const here = fileURLToPath(new URL('.',import.meta.url))
const assets = join(here,'../assets')
const json = path=>JSON.parse(readFileSync(path,'utf8'))
const logo = join(assets,'brands/minglue/logos/logo-chinese-dark.png')
const temp = t=>{
  const dir = mkdtempSync(join(here,'tmp-'))
  t.after(()=>rmSync(dir,{recursive:true,force:true,maxRetries:3,retryDelay:100}))
  return dir
}
function env(t,key,value) {
  const old = process.env[key]
  if (value===undefined) delete process.env[key]
  else process.env[key]=value
  t.after(()=>{ if (old===undefined) delete process.env[key]; else process.env[key]=old })
}

test('normalization is immutable, supplies defaults, reserves explicit IDs and folds aliases',()=>{
  const input = {slides:[{layout:'summary_cta',headline:'Next Steps!'},{layout:'pillars',cards:['a']},
    {layout:'pillars',pillars:['b']},{layout:'pillars',items:['c']},{layout:'cover',id:'next-steps'},
    {layout:'chart_focus',chart:{type:'combo',bars:[5]}},{layout:'chart_focus',chart:{type:'bar',values:[4]}}]}
  const {spec,warnings,errors} = kit.normalizeSpec(input)
  assert.deepEqual(errors,[])
  assert.equal(warnings.length,1)
  assert.deepEqual([spec.credit,spec.reveal,spec.profile],[true,false,'zh-light'])
  assert.equal(spec.slides[0].title,'Next Steps!')
  assert.equal(input.slides[0].title,undefined)
  assert.equal(spec.slides[0].id,'next-steps-2')
  assert.equal(new Set(spec.slides.map(s=>s.id)).size,7)
  spec.slides.forEach(s=>assert.match(s.id,/^[a-z0-9]+(?:-[a-z0-9]+)*$/))
  assert.deepEqual(spec.slides.slice(1,4).flatMap(s=>s.items),['a','b','c'])
  assert.deepEqual(spec.slides.slice(-2).flatMap(s=>s.chart.data),[5,4])
  for (const credit of [false,0,null,'false']) assert.equal(kit.normalizeSpec({...input,credit}).spec.credit,credit!==false)
  assert.deepEqual(kit.normalizeSpec({slides:Array.from({length:4},()=>({layout:'raw'}))}).warnings,[])
})

test('invalid types and internal handles fail with field paths, without leaking payloads',()=>{
  const {errors} = kit.normalizeSpec({profile:'invalid',slides:[{layout:'missing',id:'a'},
    {layout:'dual_chart',id:'a',charts:[{type:'bad'}]},null]})
  for (const field of ['profile','layout','.id','charts[0].type','slides[2]']) assert.ok(errors.some(e=>e.includes(field)))
  for (const handle of ['res://','RESOURCE://','sandbox:/workspace/']) {
    const result = kit.normalizeSpec({slides:[{layout:'raw',nested:[{text:`data:image/png;base64,QQ== ${handle}secret`}]}]})
    assert.equal(result.errors.length,1)
    assert.match(result.errors[0],/nested.0.text/)
    assert.doesNotMatch(result.errors[0],/secret/)
  }
  assert.deepEqual(kit.normalizeSpec({slides:[{layout:'raw',html:'data:image/png;base64,AAAA'}]}).errors,[])
  assert.throws(()=>kit.renderSlidesDocument({slides:[{layout:'raw',notes:'res://private'}]}),/internal handle/)
})

test('verified brand packs and all 90 icon lookups work in repo-relative paths',()=>{
  const ids = json(join(assets,'brands/minglue/icons/icons.json')).icons
  const lucide = json(join(assets,'lucide-icons.json'))
  assert.equal(ids.length,60)
  assert.equal(Object.keys(lucide).length,30)
  for (const d of ids) assert.equal(kit.icon(d.id),readFileSync(join(assets,'brands/minglue/icons',d.file),'utf8'))
  for (const [id,svg] of Object.entries(lucide)) {
    assert.equal(kit.icon('lucide:'+id),svg)
    assert.match(kit.icon(id),/<svg/)
  }
  assert.equal(kit.icon('constructor'),'')
  assert.equal(kit.icon('../tokens'),'')
  assert.deepEqual(kit.PROFILES,['zh-light','zh-dark','en-light','en-dark','executive-clean'])
  for (const id of kit.PROFILES) {
    const {profile,clean,wordmarkDark,wordmarkLight,creditLight,creditDark,coverArtwork} = kit.getBrandAssets(id)
    assert.equal(profile.id,id)
    const {slidesHtml,css} = kit.renderSlidesDocument({profile:id,slides:[
      {layout:'cover',title:'这是一个足够长的封面标题用来验证长标题自动缩小'},
      {layout:'raw',tone:'light',title:'A&B <3'},{layout:'section'},{layout:'closing'}]})
    assert.equal(slidesHtml.match(/class="ml-chrome"/g).length,4)
    assert.equal(slidesHtml.match(/class="ml-logo"/g)?.length ?? 0,clean?0:4)
    assert.equal(slidesHtml.match(/class="ml-credit"/g).length,4)
    assert.ok(slidesHtml.includes(creditLight))
    assert.match(slidesHtml,/A&amp;B &lt;3/)
    assert.match(slidesHtml,/ml-long/)
    assert.doesNotMatch(css,/transition:\s*all|linear-gradient|box-shadow|li::?before/)
    assert.match(css,/prefers-reduced-motion/)
    if (!clean) {
      assert.ok(slidesHtml.includes(coverArtwork))
      assert.ok(slidesHtml.includes(creditDark))
      assert.ok(slidesHtml.includes(wordmarkDark) && slidesHtml.includes(wordmarkLight))
    }
  }
})

test('kbImage enforces directory, signatures, size, traversal and symlink policy',t=>{
  const dir = temp(t), root = join(dir,'input'), path = join(root,'picture')
  mkdirSync(root)
  env(t,'WEKNORA_SESSION_INPUT_DIR',root)
  for (const [magic,mime] of [['89504e470d0a1a0a','png'],['ffd8ffe0','jpeg'],['474946383961','gif'],['524946460000000057454250','webp']]) {
    writeFileSync(path,Buffer.from(magic,'hex'))
    assert.ok(kit.kbImage(path).startsWith(`data:image/${mime};base64,`))
  }
  assert.throws(()=>kit.kbImage('test.png'),/absolute/)
  assert.throws(()=>kit.kbImage(root+'/../input/picture'),/traversal/)
  assert.throws(()=>kit.kbImage(logo),/outside/)
  assert.throws(()=>kit.kbImage(root),/regular/)
  writeFileSync(path,'not a PNG')
  assert.throws(()=>kit.kbImage(path),/magic/)
  truncateSync(path,12*1024*1024+1)
  assert.throws(()=>kit.kbImage(path),/12 MiB/)
  symlinkSync(root,join(root,'link'),'junction')
  assert.throws(()=>kit.kbImage(join(root,'link','picture')),/symlink/i)
})

const labels = ['渠道','产品','运营','交付','服务']
const points = [{name:'左上',x:0,y:100},{name:'右下',x:100,y:0},
  {name:'关键客户',x:50,y:50,r:20},{name:'渠道增长',x:51,y:51,r:16},{name:'新业务',x:54,y:50,r:11}]
function chart(type) {
  const c = {type,labels,values:[25,45,35,68,82]}
  if (type==='quadrant') return {type,points,quadrants:['培育','核心','观察','增长'],xLabel:'覆盖率',yLabel:'贡献度'}
  if (type==='combo') return {...c,bars:[100,99,97,83,88],values:undefined,line:[-1,5,0,5,0]}
  if (type==='stacked_bar') return {...c,series:[{name:'直营',values:c.values},{name:'合作',values:[20,21,40,11,12]}]}
  if (type==='heatmap' || type==='harvey') return {type,columns:['A','B','C'],labels:labels.slice(0,3),data:[[1,3,4],[2,0,4],[3,1,3]]}
  if (type==='waterfall' || type==='diverging_bar') return {...c,values:[40,-15,32,-10,15]}
  if (type==='bar' || type==='hbar') return {...c,labels:['非常长的中文分类标签需要自动换行展示',...labels.slice(1)]}
  if (type==='ring_gauge') return {type,value:73,label:'达成率'}
  if (type==='funnel') return {...c,values:[98,77,55,39,25]}
  return c
}

test('18 SVG builders are deterministic, escaped and use valid chart geometry',()=>{
  assert.equal(kit.CHART_TYPES.length,18)
  for (const type of kit.CHART_TYPES) {
    const c = {...chart(type),title:'<A & "B">'}
    const svg = kit.renderChart(c,'dark')
    assert.equal(kit[type](c,'dark'),svg)
    assert.match(svg,/class="ml-chart-svg" viewBox="0 0 \d+ \d+" width="100%" height="100%" preserveAspectRatio="xMidYMid meet"/)
    assert.match(svg,/tabular-nums/)
    assert.match(svg,/&lt;A &amp; &quot;B&quot;&gt;/)
    assert.doesNotMatch(svg,/NaN|Infinity|undefined|<script/)
    assert.match(svg,/<text /)
    assert.doesNotMatch(kit.renderChart({type,values:[0,0,0]}),/NaN|Infinity/)
  }
  assert.throws(()=>kit.renderChart({type:'bogus'}),/Unknown/)
  const wrapped = [...kit.renderChart(chart('bar')).matchAll(/<text [^>]*>([^<]*)<\/text>/g)].map(m=>m[1])
  assert.ok(wrapped.join('').includes(chart('bar').labels[0]))
  assert.ok(!wrapped.includes(chart('bar').labels[0]))
})

test('quadrant label boxes stay inside the canvas and clear clustered bubbles',()=>{
  const svg = kit.quadrant(chart('quadrant'))
  const bubbles = [...svg.matchAll(/<circle cx="([^"]+)" cy="([^"]+)" r="([^"]+)"/g)]
  const names = [...svg.matchAll(/<text x="([^"]+)" y="([^"]+)"[^>]+class="bubble-label">([^<]+)/g)]
  assert.equal(names.length,points.length)
  assert.equal(bubbles.length,points.length)
  for (const [,x,y,name] of names) {
    const half = name.length*6.25
    assert.ok(+x-half>=0 && +x+half<=820 && +y>=9 && +y<=401)
    for (const [,cx,cy,r] of bubbles) {
      assert.ok(Math.abs(x-cx)>half+Number(r) || Math.abs(y-cy)>9+Number(r))
    }
  }
})

test('chartless KPI synthesis and inline chart aliases both render',()=>{
  const input = {slides:[{layout:'kpi_hero',kpis:[{value:'38%',label:'Coverage'}],summaryPoints:['A','B']},
    {layout:'chart_focus',chartType:'line',values:[3,6]}]}
  const {slidesHtml} = kit.renderSlidesDocument(input)
  assert.match(slidesHtml,/class="ml-insight"/)
  assert.match(slidesHtml,/<div>A<\/div><div>B<\/div>/)
  assert.match(slidesHtml,/<polyline/)
  assert.doesNotMatch(slidesHtml,/undefined|NaN|ALL CAPS/)
})

test('combo separation holds at both extrema and for constant series',()=>{
  for (const line of [[0,0,0],[-50,0,50]]) {
    const svg = kit.combo({bars:[100,0,100],line})
    const y = cls=>[...svg.matchAll(/<text x="[^"]+" y="([^"]+)"[^>]+class="([^"]+)"/g)].filter(m=>m[2]===cls).map(m=>+m[1])
    const bars = y('bar-value'), rates = y('growth-value')
    assert.equal(bars.length,3)
    assert.equal(rates.length,3)
    assert.ok(Math.min(...bars)-Math.max(...rates)>24)
    const height = 410-34-54
    assert.ok(Math.abs((356-Math.min(...bars)-13)/height-.58)<1e-6)
    for (const cy of rates) assert.ok((356-cy-15)/height>=.659 && (356-cy-15)/height<=.921)
  }
})

test('PPTX mode preserves only requested chart metadata and emits sequential, visible slides',()=>{
  const c = {...chart('bar'),editableChart:true}
  const {slidesHtml,css} = kit.renderSlidesDocument({credit:false,slides:[
    {layout:'dual_chart',charts:[c,chart('line')]},{layout:'pillars',items:[{title:'X',bullets:['Y']}]}]},{mode:'pptx'})
  assert.equal(slidesHtml.match(/data-pptx-chart=/g).length,1)
  assert.ok(slidesHtml.includes(kit.esc(JSON.stringify({...c,data:c.values}))))
  assert.match(slidesHtml,/<span class="ml-bullet-dot"><\/span>/)
  assert.doesNotMatch(slidesHtml,/ml-credit| hidden/)
  assert.match(css,/\.slide\{display:flex;page-break-after:always/)
  assert.doesNotMatch(css,/hud|transition:|#deck/i)
})

test('browser discovery ignores license files and prefers a shell over a full browser',t=>{
  const dir = temp(t), shell = join(dir,'chromium_headless_shell-1','chrome-linux')
  mkdirSync(shell,{recursive:true})
  for (const file of ['chrome','LICENSE.headless_shell','headless_shell']) writeFileSync(join(shell,file),'')
  env(t,'CHROME_PATH',join(shell,'chrome'))
  env(t,'PLAYWRIGHT_BROWSERS_PATH',dir)
  env(t,'CHROMIUM_PATH',undefined)
  assert.deepEqual(kit.findBrowser(),{path:join(shell,'headless_shell'),isHeadlessShell:true})
})

function fixtures() {
  const items = labels.slice(0,3).map((title,i)=>({title,description:'跟踪关键里程碑，复核阶段结果。',bullets:['明确责任人','量化评估'],icon:i?'lucide:target':'users'}))
  const metrics = items.map((d,i)=>({title:d.title,value:42+i*18,unit:'%',delta:'+12pp'}))
  const data = {
    cover:{presenter:'策略研究组',date:'2026'},
    section:{number:'02'}, closing:{message:'感谢聆听',qrImagePath:logo},
    toc:{sections:items},summary_cta:{items,cta:'下一步，验证试点结果'},
    kpi_hero:{metrics,summary:'各区域关键指标稳步提升',highlights:labels.slice(0,3)},
    kpi_rings:{metrics},chart_focus:{chart:chart('combo')},dual_chart:{charts:[chart('bar'),chart('line')]},
    quadrant:{chart:chart('quadrant')},funnel_process:{chart:chart('funnel')},
    table_clean:{headers:labels,rows:[labels,labels,labels]},
    architecture:{layers:items.map(d=>({title:d.title,items:labels.slice(0,3)}))},
    process_chevron:{steps:items},ecosystem_hub:{center:'客户',nodes:labels.concat('分析')},
    pyramid:{levels:items},org_tree:{root:{title:'负责人',children:items.map(d=>({...d,children:labels}))}},
    timeline:{milestones:items.map((d,i)=>({...d,year:2024+i}))},pillars:{cards:items},
    scorecard:{metrics},comparison:{left:items[0],right:items[1]},
    device_showcase:{screenshotPath:logo,bullets:labels},split_visual:{imagePath:logo,bullets:labels},
    case_study:{challenge:'交付周期',solution:'过程管理',result:'持续复核'},raw:{html:'<p>自定义内容</p>'},
  }
  return [...kit.LAYOUTS.map((layout,i)=>({layout,id:layout.replaceAll('_','-'),title:'渠道策略与运营效率',subtitle:'以数据驱动业务增长',
    source:'资料来源 · 项目研究组',tone:i%3===0?'dark':'light',...data[layout]})),
    ...kit.CHART_TYPES.filter(type=>!['combo','quadrant','funnel'].includes(type)).map(type=>({
      layout:'chart_focus',tone:'dark',title:type,chart:chart(type),id:'chart-'+type.replaceAll('_','-'),
    }))]
}

// Minimal contract fixture. The interactive player belongs to the consuming skill.
function html(dir,slides,extra='') {
  const {slideIds,slidesHtml,css} = kit.renderSlidesDocument({slides})
  const path = join(dir,'deck.html')
  writeFileSync(path,`<!doctype html><meta charset="utf-8"><style>${css}
    #stage{position:fixed;inset:0;overflow:hidden}
    #deck{position:fixed;left:50%;top:50%;width:1280px;height:720px;transform:translate(-50%,-50%) scale(var(--scale));overflow:hidden}
    .slide{display:none}.slide.active{display:flex}</style><div id="stage"><div id="deck">${slidesHtml}</div></div>
    <script>
      const slides=[...document.querySelectorAll('.slide')];let i=0
      slides[0].classList.add('active')
      function fit(){
        document.documentElement.style.setProperty('--scale',Math.min(innerWidth/1280,innerHeight/720))
        document.documentElement.dataset.deckViewportFit='true'
      }
      fit();addEventListener('resize',fit)
      addEventListener('keydown',e=>{
        if(e.key==='ArrowRight' && slides[i+1]){
          slides[i++].classList.remove('active');slides[i].classList.add('active')
        }
      })
      ${extra}
    </script>`)
  return {path,slideIds}
}
function browserTemp(t) {
  const dir = temp(t)
  for (const key of ['TEMP','TMP','TMPDIR']) env(t,key,dir)
  env(t,'WEKNORA_SESSION_INPUT_DIR',assets)
  return dir
}
const browserOpts = {skip:!kit.findBrowser(),timeout:120000}
test('all layouts and charts in headless Chromium, PNGs, JPEG sheets, density and viewport fit',browserOpts,async t=>{
  const dir = browserTemp(t)
  assert.equal(kit.LAYOUTS.length,25)
  const {path,slideIds} = html(dir,fixtures())
  const r = await kit.runHtmlQA(path,dir,slideIds)
  t.diagnostic(`${r.slide_count} slides, ${r.elapsed_ms} ms, ${r.qa_sheets.length} sheets, warnings: ${r.warnings.join(', ')}`)
  assert.deepEqual(r.hard_errors,[])
  assert.ok(r.overall_pass)
  assert.deepEqual(r.viewport_checks.map(c=>[c.width,c.height,c.pass]),[[1280,720,true],[760,900,true],[390,844,true]])
  assert.equal(r.runtime_errors,0)
  assert.equal(r.slides.length,slideIds.length)
  for (const slide of r.slides) {
    assert.ok(slide.logo_visible && slide.credit_visible && !slide.source_truncated)
    assert.deepEqual(slide.collisions,[])
    const png = readFileSync(slide.png)
    assert.deepEqual([png.readUInt32BE(16),png.readUInt32BE(20)],[1280,720])
    if (['kpi-hero','pillars','timeline','comparison','summary-cta','scorecard'].includes(slide.id)) {
      assert.ok(slide.bottom_whitespace_ratio<.32,`${slide.id}: ${slide.bottom_whitespace_ratio}`)
    }
  }
  assert.equal(r.qa_sheets.length,Math.ceil(slideIds.length/4))
  for (const path of r.qa_sheets) {
    const file = readFileSync(path)
    assert.equal(file.readUInt16BE(0),0xffd8)
    const pos = file.indexOf(Buffer.from([255,192]))
    assert.deepEqual([file.readUInt16BE(pos+7),file.readUInt16BE(pos+5)],[1440,810])
  }
  assert.deepEqual(json(join(dir,'qa_report.json')),r)
})

test('QA rejects actual text collisions, clipped cards, bad chrome, missing fit and runtime errors',browserOpts,async t=>{
  const dir = browserTemp(t)
  const {path,slideIds} = html(dir,[{layout:'raw',source:'长'.repeat(400),html:`
    <article class="ml-card" style="height:40px;overflow:hidden"><p style="min-width:1500px">Overflow</p></article>
    <svg width="200" height="40"><text x="50" y="20">A</text><text x="50" y="20">B</text></svg>`},
    {layout:'raw',html:'<p>short</p>'}],`
    document.querySelector('.ml-logo').style.opacity='0'
    document.querySelector('.ml-credit').src=document.querySelector('.ml-logo').src
    document.documentElement.dataset.deckViewportFit='false'
    document.querySelector('#deck').style.transform='translate(-50%,-50%)'
    addEventListener('keydown',()=>{throw new Error('navigation failed')})`)
  const r = await kit.runHtmlQA(path,dir,slideIds)
  assert.equal(r.overall_pass,false)
  for (const message of ['SVG text collisions','Clipped content','logo','credit','Source truncated','navigation failed']) {
    assert.ok(r.hard_errors.some(e=>e.includes(message)),r.hard_errors.join(', '))
  }
  assert.ok(r.runtime_errors>=2)
  assert.ok(r.warnings.some(w=>w.includes('whitespace')))
  assert.ok(r.viewport_checks.slice(1).every(c=>!c.pass))
  assert.ok(r.viewport_checks.slice(1).every(c=>c.metrics.left < -1))
})
