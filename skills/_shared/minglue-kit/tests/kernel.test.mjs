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
    assert.doesNotMatch(css,/transition:\s*all|li::?before/)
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
const slot = {subject:'全域归因大屏',guidance:'建议放置产品实景图',ratio:'16:9',category:'product-ui'}
const periods = ['一季度','二季度','三季度','四季度']
const lanes = labels.map((title,i)=>({title,bars:[
  {start:1,span:2,label:'试点验证',owner:'项目组',status:'完成'},
  {start:3,span:1,label:'上线',milestone:true},{start:4,span:1,label:'复盘'+(i+1)},
]}))
const annotations = {highlight:[0,3],benchmark:{value:75,label:'行业平均 75'},callout:{from:0,to:4,label:'增长 32%'}}
const indicators = labels.slice(0,4).map((label,i)=>({label,value:36+i*10,unit:'%',delta:'+6pp',sparkline:[1,5,2,7,9],progress:36+i*10}))
const matrix = {headers:['渠道','覆盖率','进度','执行情况'],highlightRow:1,highlightCol:2,
  rows:labels.map((name,i)=>[name,{text:'75%',bar:75},{harvey:i},{text:'试点',status:['good','bad','warn','neutral','good'][i],bold:true}])}
function denseBento() {
  return {layout:'bento',density:'dense',title:'试点使转化率提高 6 个百分点',soWhat:{title:'扩大试点',description:'优先推进高增长渠道'},
    zones:[
      {kind:'kpi_strip',col:[1,12],row:[1,1],kpis:indicators},
      {kind:'chart',col:[1,7],row:[2,5],surface:'outline',title:'渠道转化率',chart:{...chart('combo'),...annotations,editableChart:true}},
      {kind:'thesis_list',col:[8,5],row:[2,2],surface:'navy',items:labels.slice(0,2).map(title=>({title,detail:'明确负责人，复核阶段结果。',metric:'+8%'}))},
      {kind:'image_slot',col:[8,5],row:[4,3],surface:'bleed',imageSlot:slot},
    ]}
}
function chart(type) {
  if (type==='bullet_bar') return {type,unit:'%',data:labels.map((name,i)=>({name,value:62+i*5,max:100,target:80,delta:'-2pp'}))}
  if (type==='slope') return {type,unit:'%',startLabel:'去年',endLabel:'今年',data:labels.map((name,i)=>({name,start:42+i%2,end:35+i*4}))}
  if (type==='gantt') return {type,periods,lanes}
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

test('21 SVG builders are deterministic, escaped and use valid chart geometry',()=>{
  assert.equal(kit.CHART_TYPES.length,21)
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
    bento:denseBento(),magazine_split:{imageSlot:slot,heroStat:metrics[0],bullets:labels,quote:'从试点进入推广。'},
    case_showcase:{kpis:indicators,imageSlot:slot,challenge:'交付周期长',solution:'引入里程碑',result:'准时交付'},
    executive_dashboard:{kpis:indicators,chart:{...chart('combo'),...annotations},table:matrix,soWhat:'优先推进试点'},
    dense_matrix:{...matrix,soWhat:'交付进度稳步提升'},thesis_hero:{heroStat:metrics[0],imageSlot:slot},
    logo_proof:{logos:labels.concat(labels).map((name,i)=>({name,sector:'制造',imagePath:i===0?logo:undefined})),testimonials:[{quote:'交付效率持续提升。',author:'负责人'}]},
    visual_gallery:{frames:labels.slice(0,4).map(caption=>({caption,imageSlot:slot})),soWhat:'试点交付得到验证'},
    roadmap_gantt:{periods,lanes,soWhat:'四季度完成复盘'},
    toc:{sections:items,objective:'确定增长机会和投入优先级'},summary_cta:{items,cta:'下一步，验证试点结果'},
    kpi_hero:{metrics,summary:'各区域关键指标稳步提升',highlights:labels.slice(0,3)},
    kpi_rings:{metrics},chart_focus:{chart:chart('combo')},dual_chart:{charts:[chart('bar'),chart('line')]},
    quadrant:{chart:chart('quadrant')},funnel_process:{chart:chart('funnel')},
    table_clean:{headers:labels,rows:[labels,labels,labels]},
    architecture:{sidePillars:[{title:'治理',items:labels,side:'left'},{title:'安全',items:labels}],layers:items.map(d=>({title:d.title,items:labels.slice(0,3)}))},
    process_chevron:{steps:items},ecosystem_hub:{center:'客户',nodes:labels.concat('分析')},
    pyramid:{levels:items},org_tree:{root:{title:'负责人',children:items.map(d=>({...d,children:labels}))}},
    timeline:{milestones:items.map((d,i)=>({...d,year:2024+i}))},pillars:{cards:items,featuredIndex:1},
    scorecard:{metrics},comparison:{left:items[0],right:items[1]},
    device_showcase:{screenshotPath:logo,mobileImageSlot:{...slot,ratio:'9:16'},bullets:labels},split_visual:{imagePath:logo,bullets:labels},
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
  assert.equal(kit.LAYOUTS.length,34)
  const slides = fixtures()
  const {path,slideIds} = html(dir,slides)
  const r = await kit.runHtmlQA(path,dir,slideIds,{spec:{slides}})
  assert.deepEqual(r.logic_audit,kit.lintDeckLogic({slides}))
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

test('v4 schema preserves the v3 catalog and validates nested zones, auto-flow and slots',()=>{
  assert.deepEqual(kit.LAYOUTS.slice(0,25),['cover','toc','section','summary_cta','closing','kpi_hero','kpi_rings',
    'chart_focus','dual_chart','quadrant','funnel_process','table_clean','architecture','process_chevron','ecosystem_hub',
    'pyramid','org_tree','timeline','pillars','scorecard','comparison','device_showcase','split_visual','case_study','raw'])
  assert.deepEqual(kit.CHART_TYPES.slice(0,18),['bar','stacked_bar','hbar','diverging_bar','lollipop','line','area',
    'combo','waterfall','donut','rose','quadrant','radar','funnel','heatmap','ring_gauge','value_chain','harvey'])
  assert.deepEqual(kit.DENSITIES,['impact','balanced','dense'])
  assert.deepEqual(kit.DECK_TYPES,['executive-decision','client-proposal','business-review','product-keynote','deep-research'])
  const zones = [{kind:'chart',colSpan:5,rowSpan:6,chart:{type:'bar',bars:[6]}},
    {kind:'image_slot',col:[1,7],row:[1,6],imageSlot:'演示界面'}]
  const {spec,errors} = kit.normalizeSpec({deckType:'client-proposal',slides:[
    {layout:'cover'},{layout:'bento',zones,role:' evidence ',soWhat:'提高执行效率'},
    {...denseBento(),density:undefined},{layout:'roadmap_gantt'},{layout:'section'}]})
  assert.deepEqual(errors,[])
  assert.deepEqual(spec.slides.map(s=>s.density),['impact','balanced','dense','dense','impact'])
  const b = spec.slides[1]
  assert.deepEqual([b.zones[0].col,b.zones[0].row],[[8,5],[1,6]])
  assert.deepEqual(b.zones[0].chart.data,[6])
  assert.equal(zones[0].col,undefined)
  assert.equal(b.zones[1].imageSlot.ratio,'16:9')
  assert.equal(b.role,'evidence')
  assert.equal(b.soWhat.title,'提高执行效率')
  assert.equal(spec.slides[0].variant,'minglue-classic')
  assert.equal(spec.slides[4].variant,'minglue-dark')
  assert.deepEqual(kit.normalizeSpec(spec).spec,spec)
  const invalid = kit.normalizeSpec({deckType:'other',slides:[{layout:'bento',density:'huge',zones:[
    {kind:'chart',col:[12,2],chart:{type:'oops'}},{kind:'image_slot',surface:'oops',imageSlot:{category:'oops',ratio:'0:9'}},
    {kind:'unknown',row:[0,3]}]}]})
  for (const key of ['deckType','density','zones[0].col','zones[0].chart.type','surface','imageSlot.category','imageSlot.ratio','kind','row']) {
    assert.ok(invalid.errors.some(e=>e.includes(key)),key)
  }
  assert.throws(()=>kit.renderSlidesDocument({slides:[{layout:'bento',zones:[zones[1],zones[1]]}]}),/overlapping/)
  for (const handle of ['sandbox:/workspace/','res://','resource://']) {
    assert.throws(()=>kit.renderSlidesDocument({slides:[{layout:'bento',zones:[{kind:'image_slot',
      imageSlot:{subject:'data:image/png;base64,AAAA'+handle+'private'}}]}]}),/internal handle/)
  }
})

test('logic audit flags all six patterns, counts nested evidence, and never blocks compilation',t=>{
  const slides = ['背景','Overview','数据分析','架构','总结','核心优势','产品介绍','市场'].map(title=>({
    layout:'chart_focus',title,chart:chart('bar')}))
  const spec = {deckType:'client-proposal',slides}
  const audit = kit.lintDeckLogic(spec)
  assert.deepEqual(audit,kit.lintDeckLogic(spec))
  assert.equal(audit.deckType,spec.deckType)
  assert.ok(audit.score>=0 && audit.score<100)
  assert.deepEqual(new Set(audit.issues.map(i=>i.code)),new Set(['WEAK_ACTION_TITLE','FLAT_DENSITY_RHYTHM','LAYOUT_STREAK',
    'MISSING_PROOF_FOOTER','UNVARIED_CHARTS']))
  const textOnly = kit.lintDeckLogic({slides:Array.from({length:8},(_,i)=>({layout:'pillars',title:`结论 ${i+1} 增长 10%`,items:[{title:'要点'}]}))})
  assert.ok(textOnly.issues.some(i=>i.code==='NO_VISUAL_IMAGERY'))
  assert.equal(audit.visualCoverage.chartCount,8)
  assert.equal(audit.issues.filter(i=>i.code==='WEAK_ACTION_TITLE').length,8)
  assert.equal(kit.renderSlidesDocument(spec).slideIds.length,8)
  const before = performance.now()
  for (let i=0;i<100;i++) kit.lintDeckLogic(spec)
  const elapsed = (performance.now()-before)/100
  t.diagnostic(`8-slide audit mean: ${elapsed.toFixed(3)} ms`)
  assert.ok(elapsed<10)
  const varied = {slides:[{layout:'cover',imagePath:logo},denseBento(),denseBento(),
    {layout:'pillars',title:'收入翻倍',density:'balanced'},{layout:'section'},
    {layout:'dual_chart',charts:[chart('bullet_bar'),chart('slope')],source:'资料',title:'增长达标'},
    {layout:'visual_gallery',frames:[{imageSlot:slot},{imagePath:logo}]},{layout:'closing'}]}
  const clean = kit.lintDeckLogic(varied)
  assert.deepEqual(clean.issues,[])
  assert.equal(clean.score,100)
  assert.equal(clean.rhythm[1].hasVisual,true)
  assert.equal(clean.rhythm[1].hasChart,true)
  assert.deepEqual(clean.visualCoverage,{totalSlides:8,imageCount:2,imageSlotCount:3,chartCount:4,
    chartTypes:['combo','bullet_bar','slope'],densityCounts:{impact:3,balanced:3,dense:2}})
  const run = kit.lintDeckLogic({slides:[{layout:'cover'},...slides.slice(0,4),{layout:'dense_matrix'}]})
  assert.ok(run.issues.some(i=>i.code==='FLAT_DENSITY_RHYTHM'))
  assert.ok(!run.issues.some(i=>i.code==='NO_VISUAL_IMAGERY'))
})

test('session input and asset roots reject lookalikes, traversal, symlinks and invalid bytes',t=>{
  const dir = join(temp(t),'workspace'), input = join(dir,'input'), assets = join(dir,'assets'), custom = join(dir,'assets-extra')
  for (const root of [input,assets,custom]) {
    mkdirSync(root,{recursive:true})
    writeFileSync(join(root,'img'),readFileSync(logo))
  }
  env(t,'WEKNORA_SESSION_INPUT_DIR',input)
  env(t,'WEKNORA_SESSION_ASSETS_DIR',undefined)
  for (const root of [input,assets]) assert.match(kit.kbImage(join(root,'img')),/^data:image\/png/)
  assert.throws(()=>kit.kbImage(join(custom,'img')),/outside/)
  assert.throws(()=>kit.kbImage(assets+'/../input/img'),/traversal/)
  symlinkSync(input,join(assets,'linked'),'junction')
  assert.throws(()=>kit.kbImage(join(assets,'linked','img')),/symlink/i)
  writeFileSync(join(assets,'invalid'),'png')
  assert.throws(()=>kit.kbImage(join(assets,'invalid')),/magic/)
  process.env.WEKNORA_SESSION_ASSETS_DIR = custom
  assert.match(kit.kbImage(join(custom,'img')),/^data:image\/png/)
  assert.throws(()=>kit.kbImage(join(assets,'img')),/outside/)
  delete process.env.WEKNORA_SESSION_ASSETS_DIR
  process.env.WEKNORA_SESSION_INPUT_DIR = custom
  assert.throws(()=>kit.kbImage(join(assets,'img')),/outside/)
})

test('annotation geometry, focal colors, clamped viewBoxes and sparkline bounds',()=>{
  for (const type of ['bar','line','combo','waterfall','quadrant','donut','slope','bullet_bar','gantt']) {
    for (const tone of ['light','dark']) {
      const svg = kit.renderChart({...chart(type),...annotations,highlight:0,width:258,height:144},tone)
      assert.match(svg,/viewBox="0 0 260 160"/)
      assert.match(svg,/stroke-dasharray="5 4"/)
      assert.ok(svg.includes(annotations.benchmark.label) && svg.includes(annotations.callout.label))
      assert.ok(svg.includes(tone==='dark'?'#3B5482':'#CBD5E1'),type)
      assert.match(svg,/#3578F4/)
      assert.doesNotMatch(svg,/Infinity|NaN|undefined/)
    }
  }
  assert.match(kit.bar(chart('bar')),/rx="2"/)
  assert.match(kit.quadrant(chart('quadrant')),/fill-opacity=".0[67]"/)
  assert.match(kit.quadrant(chart('quadrant')),/ml-bubble-halo/)
  assert.match(kit.gantt({periods,tasks:[{name:'启动',start:0,end:2,group:'增长'}]}),/增长 · 启动/)
  for (const data of [[1],[4,4],[-5,3,0]]) {
    const svg = kit.renderSparkline(data)
    assert.match(svg,/viewBox="0 0 84 24"/)
    assert.doesNotMatch(svg,/Infinity|NaN/)
  }
})

function variants() {
  const data = [{kind:'image',surface:'bleed',imagePath:logo,fit:'contain',caption:'界面示例',frame:'browser'},
    {kind:'table',surface:'plain',...matrix},{kind:'quote',surface:'navy',quote:'效率持续提升',author:'客户',role:'经理',avatarPath:logo},
    {kind:'callout',surface:'accent',title:'转化率',value:42,unit:'%',delta:'+10pp',description:'连续两个季度增长',bullets:['优先覆盖高潜渠道']}]
  const items = labels.slice(0,3).map(title=>({title,items:['试点','反馈']}))
  const diagrams = ['layers','flow','hub'].map(variant=>({kind:'diagram',variant,items,center:'运营'}))
  diagrams.push({kind:'logo_wall',surface:'outline',items:labels.map(name=>({name,subtitle:'服务'}))})
  const grid = zones=>({layout:'bento',title:'运营流程贯穿试点和交付',zones:zones.map(z=>({...z,colSpan:6,rowSpan:3}))})
  return [
    {layout:'cover',title:'打开增长空间',variant:'split-photo',imageSlot:slot},
    {layout:'cover',title:'重构交付链路',variant:'editorial-bold'},
    {layout:'section',title:'试点初见成效',variant:'split-visual',imagePath:logo,previewItems:labels.slice(0,3)},
    {layout:'section',title:'推进试点',previewItems:labels.slice(0,3)},
    {layout:'magazine_split',title:'交付效率提升',imageSide:'left',imageSlot:slot,heroStat:indicators[0],bullets:labels},
    {layout:'summary_cta',title:'优先推进试点',items:items.map((d,i)=>({...d,featured:i===0,metric:{value:45,unit:'%'}}))},
    {layout:'ecosystem_hub',center:'增长',nodes:labels.map(title=>({icon:'users',title}))},
    {layout:'device_showcase',screenshotPath:logo,mobileScreenshotPath:logo,bullets:labels},
    ...[2,3].map(n=>({layout:'visual_gallery',frames:labels.slice(0,n).map(caption=>({caption,imageSlot:slot}))})),
    denseBento(),{...denseBento(),tone:'dark',subtitle:'各区域的增长趋势保持一致'},
    grid(data),grid(diagrams),
    ...kit.CHART_TYPES.map(type=>({layout:'chart_focus',title:type,chart:{...chart(type),...annotations,width:470,height:252}})),
  ]
}

test('HTML and PPTX modes share all layouts, chart payloads, grid primitives and editorial slots',t=>{
  env(t,'WEKNORA_SESSION_INPUT_DIR',assets)
  const slides = [...fixtures(),...variants()]
  for (const mode of ['html','pptx']) {
    const {slidesHtml:html,slideIds} = kit.renderSlidesDocument({slides},{mode})
    assert.equal(slideIds.length,slides.length)
    for (const key of ['ml-logo','ml-credit','ml-chrome']) assert.equal(html.split(`class="${key}"`).length-1,slides.length)
    for (const key of ['ml-sowhat','ml-image-slot','ml-bullet-dot','ml-phone','ml-side-pillar','ml-hub-links','ml-featured','ml-slot-corner']) {
      assert.ok(html.includes(key),key)
    }
    for (const kind of ['kpi_strip','chart','image','image_slot','table','thesis_list','callout','quote','diagram','logo_wall']) {
      assert.ok(html.includes(`data-kind="${kind}"`))
    }
    assert.match(html,/data-image-slot="true" data-slot-ratio="16:9" data-slot-category="product-ui" data-slot-subject="全域归因大屏"/)
    assert.match(html,/viewBox="0 0 658 420"/)
    assert.equal(html.split('data-pptx-chart=').length-1,mode==='pptx'?3:0)
    assert.doesNotMatch(html,/NaN|undefined|\[object Object\]/)
  }
})

test('annotated charts, dense Bento and editorial variants clear chrome and all three viewports',browserOpts,async t=>{
  const dir = browserTemp(t)
  const slides = variants()
  const {path,slideIds} = html(dir,slides)
  const audit = kit.lintDeckLogic({slides})
  const r = await kit.runHtmlQA(path,dir,slideIds,{logicAudit:audit})
  t.diagnostic(`${r.slide_count} variants, ${r.elapsed_ms} ms, warnings: ${r.warnings.join(', ')}`)
  assert.deepEqual(r.hard_errors,[])
  assert.deepEqual(json(join(dir,'qa_report.json')).logic_audit,audit)
  assert.equal(r.runtime_errors,0)
  assert.equal(r.slides.length,slides.length)
  assert.deepEqual(r.viewport_checks.map(c=>c.pass),[true,true,true])
  for (const slide of r.slides) {
    assert.deepEqual(slide.collisions,[])
    if (slide.density==='dense') assert.ok(slide.bottom_whitespace_ratio<.28)
  }
})

test('PPTX canvas and dense grid dimensions remain exact with and without subtitles',browserOpts,async t=>{
  browserTemp(t)
  const slides = [denseBento(),{...denseBento(),subtitle:'各渠道增长表现'},...fixtures()]
  const {css,slidesHtml} = kit.renderSlidesDocument({slides},{mode:'pptx'})
  const {page,close,errors} = await kit.launchPage()
  try {
    await page.setViewportSize({width:1280,height:720})
    const result = await page.evaluate(async ({css,slidesHtml})=>{
      document.head.innerHTML='<style>body{margin:0}'+css+'</style>'
      document.body.innerHTML=slidesHtml
      await document.fonts.ready
      await Promise.all([...document.images].map(img=>img.decode()))
      const all = [...document.querySelectorAll('.slide')]
      const sizes = all.slice(0,2).map(slide=>{
        const body = slide.querySelector('.ml-body')
        const grid = slide.querySelector('.ml-bento')
        const style = getComputedStyle(grid)
        return [body.offsetLeft,body.offsetTop,body.offsetWidth,body.offsetHeight,
          style.fontSize,style.gap,style.gridTemplateColumns.split(' ').length,style.gridTemplateRows.split(' ').length,
          slide.querySelector('.ml-sowhat').getBoundingClientRect().bottom===body.getBoundingClientRect().bottom]
      })
      const invalid = all.filter((el,i)=>el.offsetTop!==720*i || el.offsetWidth!==1280 || el.offsetHeight!==720 ||
        el.scrollWidth>1280 || el.scrollHeight>720).map(el=>el.id)
      return {sizes,invalid}
    },{css,slidesHtml})
    assert.deepEqual(result.sizes,[[56,94,1168,560,'12.5px','12px',12,6,true],[56,108,1168,546,'12.5px','12px',12,6,true]])
    assert.deepEqual(result.invalid,[])
    assert.deepEqual(errors,[])
  } finally { await close() }
})

test('QA distinguishes density thresholds, clipped new containers and overlapping separate SVGs',browserOpts,async t=>{
  const dir = browserTemp(t)
  const whitespace = '<div style="height:67%">试点结果</div>'
  const overlapping = ['A','B'].map(s=>`<svg width="100" height="40" style="position:absolute;left:40px;top:10px"><text x="20" y="20">${s}</text></svg>`).join('')
  const containers = ['ml-bento','ml-zone','ml-image-slot','ml-sowhat']
  const slides = [
    ...['balanced','dense','impact'].map(density=>({layout:'raw',density,id:density,html:whitespace})),
    {layout:'raw',id:'overlap',html:overlapping},
    ...containers.map(cls=>({layout:'raw',id:cls,html:`<div class="${cls}" style="width:80px;height:60px;overflow:hidden"><div style="min-width:120px">越界</div></div>`})),
  ]
  const {path,slideIds} = html(dir,slides)
  const r = await kit.runHtmlQA(path,dir,slideIds)
  assert.equal(r.logic_audit,null)
  assert.equal(r.runtime_errors,0)
  assert.deepEqual(r.slides.slice(0,3).map(s=>s.warnings.length),[0,1,0])
  assert.deepEqual(r.slides[3].collisions,[['B','A']])
  for (const cls of containers) assert.ok(r.hard_errors.some(e=>e.startsWith(cls+': Clipped content')),cls)
})
