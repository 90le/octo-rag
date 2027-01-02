import { createRequire } from 'node:module'
import { existsSync, readdirSync, statSync, mkdtempSync, rmSync, readFileSync, writeFileSync, mkdirSync } from 'node:fs'
import { spawn } from 'node:child_process'
import { join, resolve, basename } from 'node:path'
import { pathToFileURL } from 'node:url'
import { tmpdir, homedir } from 'node:os'
import { once } from 'node:events'
import { setTimeout as delay } from 'node:timers/promises'
import { lintDeckLogic } from './logic-lint.mjs'
import { getBrandAssets } from './layouts.mjs'

export function findBrowser() {
  const env = process.env
  const candidates = [env.CHROME_PATH,env.CHROMIUM_PATH]
  const shell = /^(?:(?:chrome|chromium)[_-])?headless[_-]shell(?:\.exe)?$/i
  function scan(dir,depth=0) {
    if (!dir || !existsSync(dir) || depth>4) return
    try {
      for (const d of readdirSync(dir,{ withFileTypes:true }).reverse()) {
        const path = join(dir,d.name)
        if (d.isDirectory() && /chrom|headless|linux|win(32|64)|^mac/i.test(d.name)) scan(path,depth+1)
        else if (shell.test(d.name) || /^(chrome|chromium|msedge)(\.exe)?$/i.test(d.name)) candidates.push(path)
      }
    } catch { /* inaccessible optional cache */ }
  }
  for (const dir of new Set([env.PLAYWRIGHT_BROWSERS_PATH,'/opt/pw-browsers','/opt/pro-pptx-runtime/browsers',
    '/ms-playwright','/root/.cache/ms-playwright',join(homedir(),'.cache/ms-playwright'),
    env.LOCALAPPDATA && join(env.LOCALAPPDATA,'ms-playwright')])) scan(dir)
  candidates.push('/usr/bin/chromium','/usr/bin/chromium-browser','/usr/bin/google-chrome','/usr/bin/google-chrome-stable',
    '/opt/google/chrome/chrome','/usr/bin/microsoft-edge','/usr/bin/microsoft-edge-stable','/snap/bin/chromium')
  for (const dir of [env.ProgramFiles,env['ProgramFiles(x86)'],env.LOCALAPPDATA].filter(Boolean)) {
    candidates.push(join(dir,'Google/Chrome/Application/chrome.exe'),join(dir,'Microsoft/Edge/Application/msedge.exe'),
      join(dir,'Chromium/Application/chrome.exe'))
  }
  const files = candidates.filter(path => path && statSync(path,{throwIfNoEntry:false})?.isFile())
  const path = files.find(file=>shell.test(basename(file))) ?? files[0]
  return path ? {path,isHeadlessShell:shell.test(basename(path))} : null
}

const args = ['--no-sandbox','--disable-dev-shm-usage','--disable-background-networking',
  '--disable-component-update','--disable-sync','--no-first-run','--no-default-browser-check',
  '--host-resolver-rules=MAP * ~NOTFOUND','--disable-breakpad']

// Chromium pipe frames are UTF-8 JSON delimited by NUL. Keep a pending entry per
// request so a browser exit rejects outstanding calls, including page evaluation.
async function pipePage(executable) {
  const profileDir = mkdtempSync(join(tmpdir(),'ml-qa-'))
  let child
  try {
    child = spawn(resolve(executable),[...args,'--headless','--remote-debugging-pipe',`--user-data-dir=${profileDir}`,'about:blank'],
      {stdio:['ignore','ignore','pipe','pipe','pipe'],windowsHide:true,cwd:profileDir})
  } catch (err) {
    try { rmSync(profileDir,{recursive:true,force:true}) } catch { /* best effort */ }
    throw err
  }
  let diagnostic = '', buffer = '', seq = 0, stopped, session
  const pending = new Map(), errors = []
  child.stderr.on('data',chunk=>{ diagnostic = (diagnostic+chunk).slice(-1200) })
  child.stdio[3].on('error', () => {})
  child.stdio[4].on('error', () => {})
  function stop(err) {
    stopped = err
    for (const req of pending.values()) req.reject(err)
    pending.clear()
  }
  child.on('error',stop)
  child.on('exit',code=>stop(new Error(`Chromium exited (${code}): ${diagnostic}`)))
  child.stdio[4].setEncoding('utf8')
  child.stdio[4].on('data',chunk=>{
    buffer += chunk
    let end
    while ((end=buffer.indexOf('\0'))>=0) {
      const msg = JSON.parse(buffer.slice(0,end))
      buffer = buffer.slice(end+1)
      if (msg.method==='Runtime.exceptionThrown') {
        const e = msg.params.exceptionDetails
        errors.push(e.exception?.description ?? e.text)
      }
      if (msg.method==='Runtime.consoleAPICalled' && msg.params.type==='error') {
        errors.push(msg.params.args.map(a=>a.value ?? a.description).join(' '))
      }
      const req = pending.get(msg.id)
      if (!req) continue
      pending.delete(msg.id)
      if (msg.error) req.reject(new Error(msg.error.message))
      else req.resolve(msg.result)
    }
  })
  function send(method,params={},sessionId=session) {
    if (stopped) return Promise.reject(stopped)
    const id = ++seq
    let timer
    return new Promise((resolve,reject)=>{
      pending.set(id,{resolve,reject})
      timer = setTimeout(()=>reject(new Error(`CDP timeout: ${method} ${diagnostic}`)),20000)
      child.stdio[3].write(JSON.stringify({id,method,params,sessionId:sessionId ?? undefined})+'\0',err=>{ if (err) reject(err) })
    }).finally(()=>{ clearTimeout(timer); pending.delete(id) })
  }
  async function close() {
    if (!stopped) {
      const exited = once(child,'exit').catch(()=>{})
      send('Browser.close',{},null).catch(()=>{})
      await Promise.race([exited,delay(1500,null,{ref:false})])
      if (!stopped) { child.kill(); await exited }
    }
    try { rmSync(profileDir, { recursive: true, force: true, maxRetries: 3, retryDelay: 100 }) } catch { /* Windows file locks */ }
  }
  try {
    const {targetId} = await send('Target.createTarget',{url:'about:blank'})
    session = (await send('Target.attachToTarget',{targetId,flatten:true})).sessionId
    await Promise.all([send('Page.enable'),send('Runtime.enable'),send('Network.enable')])
    await send('Network.setBlockedURLs',{urls:['http://*','https://*','ws://*','wss://*']})
    const page = {
      setViewportSize: ({width,height}) => send('Emulation.setDeviceMetricsOverride',{width,height,mobile:false,deviceScaleFactor:1}),
      async goto(url) {
        const {errorText} = await send('Page.navigate',{url})
        if (errorText) throw new Error(errorText)
        for (let i=0; i<400; i++) {
          const ready = await this.evaluate(u=>location.href===u && document.readyState==='complete',url)
            .catch(e=>{ if (!/context|navigat/i.test(e.message)) throw e })
          if (ready) return
          await delay(25)
        }
        throw new Error('Navigation timed out')
      },
      async evaluate(fn,arg) {
        const {result,exceptionDetails} = await send('Runtime.evaluate',{
          expression:typeof fn==='string' ? fn : `(${fn})(${JSON.stringify(arg)})`,
          awaitPromise:true,returnByValue:true,
        })
        if (exceptionDetails) throw new Error(exceptionDetails.exception?.description ?? exceptionDetails.text)
        return result.value
      },
      keyboard:{ async press(key) {
        for (const type of ['rawKeyDown','keyUp']) await send('Input.dispatchKeyEvent',{type,key,code:key,windowsVirtualKeyCode:39})
      }},
      async screenshot({path}={}) {
        const data = Buffer.from((await send('Page.captureScreenshot',{format:'png',optimizeForSpeed:true})).data,'base64')
        if (path) writeFileSync(path,data)
        return data
      },
    }
    return { browser:child,page,errors,close }
  } catch (e) { await close(); throw e }
}

export async function launchPage() {
  const executable = findBrowser()
  const require = createRequire(import.meta.url)
  for (const name of ['/opt/pro-pptx-runtime/node_modules/playwright','playwright']) {
    let browser
    try {
      const {chromium} = require(name)
      browser = await chromium.launch({headless:true,args,executablePath:executable?.path})
      const page = await browser.newPage()
      const errors = []
      page.on('pageerror',e=>errors.push(e.message))
      page.on('console',m=>{ if (m.type()==='error') errors.push(m.text()) })
      await page.route(/^https?:/,route=>route.abort())
      return { browser,page,errors,close:()=>browser.close() }
    } catch { await browser?.close().catch(()=>{}) }
  }
  if (!executable) throw new Error('No Chromium browser found. Set CHROME_PATH or PLAYWRIGHT_BROWSERS_PATH.')
  return pipePage(executable.path)
}

export async function stitchContactSheets(pngPaths,labels,outDir,{cols=2,rows=2,tileW=720,tileH=405,page}={}) {
  if (![cols,rows,tileW,tileH].every(n=>Number.isSafeInteger(n) && n>0)) throw new RangeError('Invalid sheet dimensions')
  mkdirSync(outDir,{recursive:true})
  const sheets = []
  const runtime = page ? null : await launchPage()
  try {
    page ??= runtime.page
    const size = cols*rows
    for (let start=0; start<pngPaths.length; start+=size) {
      const tiles = pngPaths.slice(start,start+size).map((path,i)=>({
        src:'data:image/png;base64,'+readFileSync(path).toString('base64'),label:labels?.[start+i] ?? String(start+i+1),
      }))
      const jpeg = await page.evaluate(async ({tiles,cols,rows,w,h})=>{
        const canvas = document.createElement('canvas')
        canvas.width = cols*w
        canvas.height = rows*h
        const ctx = canvas.getContext('2d')
        ctx.fillStyle = '#DCE3EE'
        ctx.fillRect(0,0,canvas.width,canvas.height)
        ctx.imageSmoothingQuality = 'high'
        await Promise.all(tiles.map(async ({src,label},i)=>{
          const img = new Image()
          img.src = src
          await img.decode()
          const x = (i%cols)*w, y = Math.floor(i/cols)*h
          ctx.drawImage(img,x,y,w,h)
          ctx.strokeStyle='#BAC7DB'
          ctx.strokeRect(x+.5,y+.5,w-1,h-1)
          ctx.font='12px Arial'
          const width = Math.min(w-10,ctx.measureText(label).width+14)
          ctx.fillStyle='#0F2744'
          ctx.fillRect(x+1,y+1,width,16)
          ctx.fillStyle='white'
          ctx.fillText(label,x+7,y+13,width-12)
        }))
        return canvas.toDataURL('image/jpeg',.94).split(',')[1]
      },{tiles,cols,rows,w:tileW,h:tileH})
      const path = join(outDir,`qa_sheet_${sheets.length+1}.jpg`)
      writeFileSync(path,Buffer.from(jpeg,'base64'))
      sheets.push(path)
    }
    return sheets
  } finally { await runtime?.close() }
}

// Runs in the browser. Use rendered rectangles (including actual fallback fonts),
// not character counts or the nominal height of a flex container.
async function inspectSlide({id,index}) {
  const all = Array.from(document.querySelectorAll('#deck .slide'))
  const slide = all.find(el=>el.id===id || el.dataset.slideId===id)
  if (!slide) return {id,errors:['Missing slide'],warnings:[],collisions:[]}
  for (const el of all) {
    el.style.setProperty('display',el===slide?'flex':'none','important')
  }
  slide.hidden = false
  slide.classList.add('active','is-active')
  await document.fonts.ready
  await Promise.all([...slide.querySelectorAll('img')].map(img=>img.decode().catch(()=>{})))
  await new Promise(resolve=>requestAnimationFrame(resolve))
  const errors = [], warnings = [], collisions = []
  const box = el=>el.getBoundingClientRect()
  const bounds = box(slide)
  function visible(el) {
    if (!el || box(el).width<=0 || box(el).height<=0) return false
    if (el.checkVisibility) return el.checkVisibility({opacityProperty:true,visibilityProperty:true,checkOpacity:true,checkVisibilityCSS:true})
    for (let node=el; node; node=node.parentElement) {
      const style = getComputedStyle(node)
      if (style.visibility==='hidden' || style.opacity==='0') return false
    }
    return true
  }
  const outside = (b,a) => b.left<a.left-1 || b.right>a.right+1 || b.top<a.top-1 || b.bottom>a.bottom+1
  const clipped = el=>el.scrollHeight>el.clientHeight+1 || el.scrollWidth>el.clientWidth+1
  const viewport = {left:0,top:0,right:1280,bottom:720}
  if (!visible(slide) || outside(bounds,viewport) || outside(viewport,bounds) || clipped(slide)) errors.push('Slide overflow or wrong canvas size')
  const tone = slide.dataset.tone
  const assets = window.mlQAAssets[slide.dataset.profile]
  function checkImage(cls,required,expected) {
    const img = slide.querySelector('.ml-chrome .ml-'+cls)
    if (!img && !required) return null
    const ok = !!(visible(img) && img.naturalWidth && !outside(box(img),bounds) &&
      (!img.dataset.tone || img.dataset.tone===tone) && (!expected || img.src===expected))
    if (!ok) errors.push(`${cls} missing, hidden or incorrect tone`)
    return ok
  }
  const logo = checkImage('logo',slide.dataset.profile!=='executive-clean',tone==='dark'?assets?.wordmarkDark:assets?.wordmarkLight)
  const credit = checkImage('credit',slide.dataset.credit!=='false',tone==='dark'?assets?.creditDark:assets?.creditLight)
  const source = slide.querySelector('.ml-source')
  const truncated = !!source?.textContent && (!visible(source) || clipped(source) || outside(box(source),bounds) ||
    box(source).height>2*parseFloat(getComputedStyle(source).lineHeight)+1)
  if (truncated) errors.push('Source truncated or longer than two lines')
  const body = slide.querySelector('.ml-body')
  const density = slide.dataset.density || 'balanced'
  const containers = '.ml-zone,.ml-bento,.ml-sowhat,.ml-image-slot'
  let contentBottom = 0
  for (const el of slide.querySelectorAll('*')) {
    if (el instanceof SVGElement) continue
    if (!visible(el)) {
      if (el.matches(containers)) errors.push(`Clipped content: ${el.className} has no visible area`)
      continue
    }
    const b = box(el)
    if (el instanceof HTMLImageElement && !el.naturalWidth) errors.push(`Broken image: ${el.className}`)
    if (outside(b,bounds)) errors.push(`DOM overflow: ${el.className || el.tagName}`)
    if ((el.matches(containers) || el.matches('.ml-card,article,.ml-body,.ml-side,.ml-layer,.ml-insight,.ml-stack,.ml-header,.ml-media,.ml-strip,.ml-story,.ml-evidence,td,th')) && clipped(el)) {
      errors.push(`Clipped content: ${el.className || el.tagName}`)
    }
    const parent = el.parentElement.closest(containers)
    if (parent && outside(b,box(parent))) errors.push(`Clipped content: ${parent.className} / ${el.className || el.tagName}`)
    if (el.matches('.ml-header') && body && b.bottom>box(body).top+1) errors.push('Header extends into body')
    if (el.matches('.ml-body') && source?.textContent && b.bottom>box(source).top+1) errors.push('Body overlaps source')
    if (body?.contains(el) && el!==body && (el.matches('img,table,.ml-screen') ||
      [...el.childNodes].some(n=>n.nodeType===3 && n.textContent.trim()))) {
      contentBottom = Math.max(contentBottom,b.bottom)
    }
  }
  const labels = []
  for (const svg of slide.querySelectorAll('svg')) {
    const zone = svg.closest(containers)
    if (zone && visible(svg) && outside(box(svg),box(zone))) errors.push(`Clipped content: ${zone.className} / svg`)
    if (body?.contains(svg) && visible(svg)) {
      for (const el of svg.querySelectorAll('text,path,polygon,rect,circle,polyline')) {
        contentBottom = Math.max(contentBottom,box(el).bottom)
      }
    }
    for (const el of svg.querySelectorAll('text')) {
      if (!visible(el) || el.closest('svg')!==svg) continue
      const s = el.textContent, b = box(el)
      if (outside(b,box(svg))) errors.push(`SVG text overflow: ${s}`)
      for (const {s:other,b:a} of labels) {
        if (Math.min(b.right,a.right)-Math.max(b.left,a.left)>1 && Math.min(b.bottom,a.bottom)-Math.max(b.top,a.top)>1) {
          collisions.push([s,other])
        }
      }
      labels.push({s,b})
    }
  }
  if (collisions.length) errors.push(`SVG text collisions: ${JSON.stringify(collisions)}`)
  const whitespace = body ? Math.max(0,(box(body).bottom-(contentBottom || box(body).top))/box(body).height) : 0
  const breathing = density==='impact' || ['cover','section','closing','thesis_hero','magazine_split'].includes(slide.dataset.layout)
  const limit = density==='dense' ? .28 : .38
  if (!breathing && whitespace>=limit) warnings.push(`Bottom whitespace ${Math.round(whitespace*100)}%`)
  return {id,index,density,errors:[...new Set(errors)],warnings,collisions,bottom_whitespace_ratio:whitespace,
    logo_visible:logo,credit_visible:credit,source_truncated:truncated}
}

async function viewportCheck({page,errors},url,width,height,capture) {
  const start = errors.length
  await page.setViewportSize({width,height})
  await page.goto(url)
  const settle = () => page.evaluate(()=>new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(()=>resolve(true)))))
  await settle()
  if (!capture) {
    await page.keyboard.press('ArrowRight')
    await settle()
  }
  const metrics = await page.evaluate(()=>{
    const deck = document.querySelector('#deck')
    if (!deck) return null
    const {left,right,top,bottom,width,height} = deck.getBoundingClientRect()
    if (!width || !height || getComputedStyle(deck).visibility==='hidden' || getComputedStyle(deck).opacity==='0') return null
    return {left,right,top,bottom,width,height,fit:document.documentElement.dataset.deckViewportFit==='true'}
  })
  const fits = !!metrics && metrics.left>=-1 && metrics.top>=-1 && metrics.right<=width+1 && metrics.bottom<=height+1 &&
    Math.abs(metrics.width/metrics.height-16/9)<.03 && (capture || metrics.fit)
  const page_errors = errors.slice(start)
  return {width,height,metrics,page_errors,pass:fits && !page_errors.length}
}

export async function runHtmlQA(htmlPath,outDir,slideIds,opts={}) {
  const start = performance.now()
  mkdirSync(outDir,{recursive:true})
  const report = {overall_pass:false,slide_count:slideIds.length,elapsed_ms:0,viewport_checks:[],
    logic_audit:opts.logicAudit ?? (opts.spec ? lintDeckLogic(opts.spec) : null),
    hard_errors:[],warnings:[],qa_sheets:[],slides:[],runtime_errors:0}
  const paths = []
  const url = pathToFileURL(resolve(htmlPath)).href
  let runtime
  try {
    runtime = await launchPage()
    const {page,errors} = runtime
    const desktop = await viewportCheck(runtime,url+'?deck-capture=1',1280,720,true)
    report.viewport_checks.push(desktop)
    const profiles = await page.evaluate(()=>{
      const slides = [...document.querySelectorAll('#deck .slide')]
      const style = document.createElement('style')
      style.textContent='.slide,.slide *{transition:none!important;animation:none!important}'
      document.head.append(style)
      return slides.map(s=>s.dataset.profile)
    })
    if (profiles.length!==slideIds.length || !slideIds.length) report.hard_errors.push('Slide count mismatch or empty deck')
    const assets = {}
    for (const id of new Set(profiles.filter(Boolean))) {
      const {wordmarkDark,wordmarkLight,creditDark,creditLight} = getBrandAssets(id)
      assets[id] = {wordmarkDark,wordmarkLight,creditDark,creditLight}
    }
    await page.evaluate(a=>{window.mlQAAssets=a},assets)
    for (const [index,id] of slideIds.entries()) {
      const slide = await page.evaluate(inspectSlide,{id,index})
      slide.png = join(outDir,`slide_${String(index+1).padStart(3,'0')}.png`)
      await page.screenshot({path:slide.png,type:'png'})
      paths.push(slide.png)
      report.slides.push(slide)
      report.hard_errors.push(...slide.errors.map(e=>`${id}: ${e}`))
      report.warnings.push(...slide.warnings.map(e=>`${id}: ${e}`))
    }
    desktop.page_errors = [...errors]
    desktop.pass &&= !errors.length
    for (const [w,h] of [[760,900],[390,844]]) report.viewport_checks.push(await viewportCheck(runtime,url,w,h,false))
    for (const check of report.viewport_checks) if (!check.pass) report.hard_errors.push(`Viewport ${check.width}x${check.height} failed`)
    report.runtime_errors = errors.length
    report.hard_errors.push(...errors)
    await page.goto('about:blank')
    report.qa_sheets = await stitchContactSheets(paths,slideIds,outDir,{...opts,page})
  } catch (err) {
    report.hard_errors.push(err.message)
  } finally {
    await runtime?.close()
    report.overall_pass = !report.hard_errors.length
    report.elapsed_ms = Math.round(performance.now()-start)
    writeFileSync(join(outDir,'qa_report.json'),JSON.stringify(report,null,2))
  }
  return report
}
