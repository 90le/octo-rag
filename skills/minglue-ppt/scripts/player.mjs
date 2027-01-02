const CSP = "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data: blob:; font-src data:; media-src data: blob:; connect-src 'none'; frame-src 'none'; object-src 'none'; base-uri 'none'; form-action 'none'";

const styles = `
html,body { margin:0; overflow:hidden; background:#0B1220 }
main#stage { position: fixed; inset: 0; overflow: hidden; background: #0B1220; touch-action:pinch-zoom }
div#deck {
  position: fixed; left: 50%; top: 50%; width: 1280px; height: 720px;
  transform: translate(-50%, -50%) scale(var(--deck-scale, 1));
  transform-origin: center center; overflow: hidden;
}
#deck > .slide {
  position:absolute; inset:0; margin:0; display:flex; box-sizing:border-box;
  visibility:hidden; opacity:0; transform:translateY(7px); pointer-events:none;
}
#deck > .slide.active { visibility:visible; opacity:1; transform:none; pointer-events:auto }
#deck > .slide, #deck .ml-reveal { transition: opacity 180ms ease-out, transform 180ms ease-out }
#deck .ml-reveal.pending { opacity:0; transform:translateY(9px); pointer-events:none }
#deck aside.notes, body > #controls [hidden], body > #controls[hidden], body > #overview[hidden], body > #notes[hidden] { display:none!important }
body > #controls,body > #overview,body > #notes { position:fixed; color:white; font:14px/1.55 system-ui,sans-serif; z-index:2 }
body > #controls { bottom:6px; left:50%; transform:translateX(-50%); display:flex; align-items:center;
  gap:3px; padding:3px 6px; border-radius:9px; background:#0b1220e8; opacity:.42; transition:opacity 180ms ease-out }
body > #controls:hover,body > #controls:focus-within { opacity:1 }
body > #controls button,body > #overview button,body > #notes button { background:transparent; color:inherit; font:inherit;
  border:0; cursor:pointer; border-radius:5px; padding:5px 9px; text-align:left }
body > #controls button:hover,body > #overview button:hover,body > #notes button:hover,body > #overview [aria-current=true] { background:#3578f4 }
output#counter { min-width:55px; text-align:center; font-variant-numeric:tabular-nums; white-space:nowrap }
body > #overview { inset:0; padding:5vw; background:#0b1220f7; overflow:auto; display:grid;
  grid-template-columns:repeat(auto-fit,minmax(min(240px,100%),1fr)); gap:14px; align-content:start }
body > #overview button { background:#1b2c49; min-height:120px; overflow-wrap:anywhere }
body > #overview span { display:block; opacity:.7; margin-bottom:10px }
body > #notes { top:0; right:0; bottom:0; width:min(390px,90vw); box-sizing:border-box; padding:20px;
  overflow:auto; background:#0b1220f5; white-space:pre-wrap; overflow-wrap:anywhere; font-size:17px }
body > #notes button { float:right }
#deck .ml-slot-pick,#deck .ml-slot-preview {
  position:absolute; inset:0; width:100%; height:100%; padding:0; border:0; border-radius:inherit;
  background:transparent; cursor:pointer; object-fit:cover; z-index:2
}
#deck .ml-slot-preview { pointer-events:none }
#deck .ml-slot-pick { z-index:3 }
#deck .ml-slot-filled > :not(.ml-slot-preview,.ml-slot-reset,.ml-slot-pick) { visibility:hidden }
#deck .ml-slot-filled { border-width:0 }
#deck .ml-slot-reset {
  position:absolute; bottom:10px; right:10px; z-index:4; padding:6px 10px; border:0; border-radius:5px;
  color:white; background:#0b1220bf; cursor:pointer; opacity:0; transition:opacity 180ms ease-out
}
#deck :hover > .ml-slot-reset,#deck :focus-within > .ml-slot-reset { opacity:1 }
@media (hover:none) { #deck .ml-slot-reset { opacity:1 } }
@media screen {
  #deck .ml-slot-drag { border-color:#3578F4 }
  #deck .ml-slot-drag > .ml-slot-pick { outline:2px solid #3578F4; outline-offset:-2px }
}
@media (prefers-reduced-motion: reduce) {
  #deck > .slide,#deck .ml-reveal,#deck .ml-slot-reset,body > #controls { transition:none!important; animation:none!important }
}
html.capture #deck > .slide,html.capture #deck .ml-reveal { transition:none!important; animation:none!important }
@media print {
  @page { size: 1280px 720px; margin: 0; }
  html,body,main#stage,div#deck { position:static!important; display:block!important; width:1280px!important;
    height:auto!important; overflow:visible!important; transform:none!important; background:transparent!important;
    margin:0!important; padding:0!important; print-color-adjust:exact; -webkit-print-color-adjust:exact }
  body > #controls,body > #notes,body > #overview,#deck .ml-slot-reset,#deck .ml-slot-pick { display:none!important }
  #deck > .slide { position:relative!important; display:flex!important; width:1280px!important; height:720px!important;
    break-inside:avoid; break-after:page; overflow:hidden }
  #deck > .slide:last-child { break-after:auto }
  #deck > .slide,#deck .ml-reveal { visibility:visible!important; opacity:1!important; transform:none!important;
    animation:none!important; transition:none!important }
}`;

// Inlined verbatim. Keep the player independent of the build process and external assets.
function play(reveal, speakerNotes) {
  const byId = id => document.querySelector('#' + id + ':not(.slide)');
  const deck = byId('deck');
  const slides = [...deck.querySelectorAll(':scope > .slide')];
  const notes = byId('notes');
  const grid = byId('overview');
  const btnFs = byId('btn-fs');
  const capture = new URLSearchParams(location.search).get('deck-capture') === '1';
  document.documentElement.classList.toggle('capture', capture);
  byId('controls').hidden = capture;
  if (!document.fullscreenEnabled) btnFs.hidden = true;

  function enableSlot(slot) {
    if (getComputedStyle(slot).position === 'static') slot.style.position = 'relative';
    const input = document.createElement('input');
    input.type = 'file';
    input.accept = 'image/*';
    const pick = document.createElement('button');
    pick.className = 'ml-slot-pick';
    pick.setAttribute('aria-label', '选择本地图片 ' + (slot.dataset.slotSubject || ''));
    slot.append(pick);
    const reset = document.createElement('button');
    pick.type = reset.type = 'button';
    reset.className = 'ml-slot-reset';
    reset.textContent = '还原配图位';
    let preview, reader;
    function replace(file) {
      if (!file?.type.startsWith('image/') || file.size > 12 * 1024 * 1024) return;
      reader?.abort();
      const current = new FileReader();
      reader = current;
      current.onload = () => {
        const photo = new Image();
        photo.className = 'ml-slot-preview';
        photo.alt = slot.dataset.slotSubject || '';
        photo.onload = () => {
          if (reader !== current) return;
          preview?.remove();
          preview = photo;
          slot.append(photo, reset);
          slot.classList.add('ml-slot-filled');
        };
        photo.src = current.result;
      };
      current.readAsDataURL(file);
    }
    input.onchange = () => {
      replace(input.files[0]);
      input.value = '';
    };
    slot.addEventListener('click', e => {
      e.stopPropagation();
      e.preventDefault();
      if (e.target !== reset) return input.click();
      reader?.abort();
      reader = null;
      preview.remove();
      preview = null;
      reset.remove();
      slot.classList.remove('ml-slot-filled');
      pick.focus();
    });
    slot.addEventListener('keydown', e => { if (e.key === ' ') e.stopPropagation(); });
    slot.addEventListener('dragover', e => {
      e.preventDefault();
      slot.classList.add('ml-slot-drag');
    });
    slot.addEventListener('dragleave', e => {
      if (!slot.contains(e.relatedTarget)) slot.classList.remove('ml-slot-drag');
    });
    slot.addEventListener('drop', e => {
      e.preventDefault();
      e.stopPropagation();
      slot.classList.remove('ml-slot-drag');
      replace(e.dataTransfer.files[0]);
    });
  }
  if (!capture) deck.querySelectorAll('[data-image-slot="true"]').forEach(enableSlot);

  function rescale() {
    const viewport = window.visualViewport ?? window;
    const vw = viewport.width ?? window.innerWidth;
    const vh = viewport.height ?? window.innerHeight;
    deck.style.setProperty('--deck-scale', Math.min(vw / 1280, vh / 720));
    document.documentElement.dataset.deckViewportFit = 'true';
  }
  window.addEventListener('resize', rescale);
  window.visualViewport?.addEventListener('resize', rescale);
  document.addEventListener('fullscreenchange', rescale);
  rescale();

  let index = -1;
  let step = 0;
  const items = slides.map(slide => {
    if (!reveal || capture) return [];
    const explicit = [...slide.querySelectorAll('.ml-reveal')];
    if (explicit.length) return explicit;
    const cards = [...slide.querySelectorAll('.ml-body article, .ml-layer, .ml-node')];
    const steps = cards.length ? cards : [...slide.querySelectorAll('.ml-body li')];
    steps.forEach(item => item.classList.add('ml-reveal'));
    return steps;
  });
  function show(next, count = 0) {
    if (!slides[next]) return;
    grid.hidden = true;
    if (index !== next) {
      const initial = index === -1;
      slides[index]?.classList.remove('active', 'is-active');
      slides[index]?.setAttribute('aria-hidden', 'true');
      index = next;
      const slide = slides[index];
      slide.classList.add('active', 'is-active');
      slide.setAttribute('aria-hidden', 'false');
      byId('counter').textContent = (index + 1) + ' / ' + slides.length;
      byId('note-text').textContent = speakerNotes[index] || slide.dataset.notes || slide.querySelector('aside.notes')?.textContent || '—';
      notes.scrollTop = 0;
      if (!initial && !capture) {
        try { history.replaceState(null, '', '#' + encodeURIComponent(slide.id || index + 1)); } catch {}
      }
    }
    step = count;
    items[index].forEach((item, i) => {
      item.classList.toggle('pending', i >= step);
      item.setAttribute('aria-hidden', String(i >= step));
    });
  }
  function navigate(delta) {
    if (!grid.hidden) return;
    if (delta > 0 && step < items[index].length) show(index, step + 1);
    else if (delta < 0 && step > 0) show(index, step - 1);
    else if (slides[index + delta]) show(index + delta, delta < 0 ? items[index - 1].length : 0);
  }
  function fromHash() {
    let id = location.hash.slice(1);
    try { id = decodeURIComponent(id); } catch {}
    const match = slides.findIndex(slide => slide.id && slide.id === id);
    show(match >= 0 ? match : slides[Number(id) - 1] ? Number(id) - 1 : 0);
  }
  slides.forEach((slide, i) => {
    slide.classList.remove('active', 'is-active');
    slide.setAttribute('aria-hidden', 'true');
    const card = document.createElement('button');
    const label = document.createElement('span');
    label.textContent = String(i + 1).padStart(2, '0');
    card.append(label, slide.querySelector('h1,h2,.ml-title')?.textContent || slide.id);
    card.onclick = () => show(i);
    grid.append(card);
  });
  fromHash();
  window.addEventListener('hashchange', fromHash);

  function overview() {
    notes.hidden = true;
    grid.hidden = !grid.hidden;
    if (!grid.hidden) {
      [...grid.children].forEach((card, i) => card.setAttribute('aria-current', String(i === index)));
      grid.children[index].focus();
    }
  }
  function toggleNotes() {
    grid.hidden = true;
    notes.hidden = !notes.hidden;
  }
  function fullscreen() {
    if (!document.fullscreenEnabled) return;
    if (document.fullscreenElement) document.exitFullscreen().catch(() => {});
    else document.documentElement.requestFullscreen().catch(() => {});
  }
  byId('prev').onclick = () => navigate(-1);
  byId('next').onclick = () => navigate(1);
  byId('grid').onclick = overview;
  byId('speaker').onclick = byId('close-notes').onclick = toggleNotes;
  btnFs.onclick = fullscreen;
  document.addEventListener('keydown', e => {
    if (e.altKey || e.metaKey || e.ctrlKey || e.target.isContentEditable) return;
    switch (e.key.toLowerCase()) {
      case ' ': if (!grid.hidden) return;
      // fall through
      case 'arrowright': case 'pagedown': navigate(1); break;
      case 'arrowleft': case 'pageup': navigate(-1); break;
      case 'home': show(0); break;
      case 'end': show(slides.length - 1, items.at(-1).length); break;
      case 'g': overview(); break;
      case 'n': toggleNotes(); break;
      case 'f': fullscreen(); break;
      case 'escape':
        if (grid.hidden && notes.hidden && document.fullscreenElement) fullscreen();
        grid.hidden = notes.hidden = true;
        break;
      default: return;
    }
    e.preventDefault();
  });
  const stage = byId('stage');
  let touch;
  stage.addEventListener('touchstart', e => { touch = e.touches.length === 1 ? e.touches[0] : null; }, { passive:true });
  stage.addEventListener('touchend', e => {
    if (!touch) return;
    const dx = e.changedTouches[0].clientX - touch.clientX;
    const dy = e.changedTouches[0].clientY - touch.clientY;
    touch = null;
    if (Math.abs(dx) > Math.max(40, Math.abs(dy))) {
      e.preventDefault();
      navigate(dx < 0 ? 1 : -1);
    }
  }, { passive:false });
  let lastWheel = -Infinity;
  stage.addEventListener('wheel', e => {
    if (e.ctrlKey) return;
    const d = Math.abs(e.deltaY) >= Math.abs(e.deltaX) ? e.deltaY : e.deltaX;
    if (!d) return;
    if (e.timeStamp - lastWheel > 280) navigate(Math.sign(d));
    lastWheel = e.timeStamp;
  }, { passive:true });
  stage.addEventListener('click', e => {
    if (e.target.closest('a,button,input,video,audio') || !window.getSelection().isCollapsed) return;
    const ratio = e.clientX / window.innerWidth;
    if (ratio < .1) navigate(-1);
    else if (ratio > .9 || reveal) navigate(1);
  });
}

export function wrapInteractiveHtml(spec, rendered) {
  const speakerNotes = JSON.stringify((spec.slides ?? []).map(s => s.notes ?? '')).replaceAll('<', '\\u003c');
  const title = String(spec.title ?? '').replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;');
  const { css, slidesHtml } = rendered;
  return `<!doctype html>
<html lang="${spec.profile?.startsWith('en-') ? 'en' : 'zh-CN'}">
<head><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="${CSP}">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>${title}</title><style>${css}\n${styles}</style></head>
<body><main id="stage"><div id="deck">${Array.isArray(slidesHtml) ? slidesHtml.join('') : slidesHtml}</div></main>
<nav id="controls" aria-label="播放控制">
<button id="prev" title="上一页 (←)">‹</button><output id="counter" aria-live="polite"></output>
<button id="next" title="下一页 (→)">›</button><button id="grid" title="总览 (G)">▦</button>
<button id="speaker" title="备注 (N)">N</button><button id="btn-fs" title="全屏 (F)">⛶</button></nav>
<div id="overview" aria-label="页面总览" hidden></div>
<aside id="notes" hidden><button id="close-notes" aria-label="关闭备注">×</button><div id="note-text"></div></aside>
<script>(${play.toString()})(${spec.reveal === true}, ${speakerNotes});</script></body></html>`;
}
