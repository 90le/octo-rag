#!/usr/bin/env node
/**
 * html2pptx_pro.mjs
 *
 * Compiles a 16:9 (1280x720) multi-slide HTML/CSS presentation into a
 * natively editable PowerPoint (.pptx) file using headless Chromium for
 * pixel-accurate layout measurement, hard overflow/overlap QA auditing,
 * 3x retina rendering for ECharts/Canvas/SVG visuals, and pptxgenjs for
 * native text boxes, vector cards, editable tables, native charts, and notes.
 *
 * Usage:
 *   node html2pptx_pro.mjs <input.html> <output.pptx> [--allow-overflow]
 */

import fs from 'node:fs';
import path from 'node:path';
import { spawnSync } from 'node:child_process';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { createRequire } from 'node:module';

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);

const runtimeDir = path.resolve(process.env.PRO_PPTX_RUNTIME || '/opt/pro-pptx-runtime');
if (!process.env.PLAYWRIGHT_BROWSERS_PATH && fs.existsSync('/opt/pw-browsers')) {
  process.env.PLAYWRIGHT_BROWSERS_PATH = '/opt/pw-browsers';
}
const require = createRequire(path.join(runtimeDir, 'package.json'));

let playwright;
let PptxGenJS;
try {
  playwright = require('playwright');
  const pptxMod = require('pptxgenjs');
  PptxGenJS = pptxMod.default || pptxMod;
} catch (err) {
  console.error(`[html2pptx_pro] Failed to load runtime dependencies from ${runtimeDir}:`, err.message);
  process.exit(1);
}

const SLIDE_W_PX = 1280;
const SLIDE_H_PX = 720;
const SLIDE_W_IN = 13.333;
const SLIDE_H_IN = 7.5;
const PX_TO_IN = SLIDE_W_IN / SLIDE_W_PX;
const PX_TO_PT = 0.75; // Exact 96 dpi, independent of the rounded width in inches.

function parseArgs(argv) {
  const positional = [];
  let allowOverflow = false;
  let qaOut = '';
  const args = argv.slice(2);
  for (let i = 0; i < args.length; i++) {
    const arg = args[i];
    if (arg === '--allow-overflow') {
      allowOverflow = true;
    } else if (arg === '--strict') {
      allowOverflow = false;
    } else if (arg === '--qa' && i + 1 < args.length) {
      qaOut = path.resolve(args[++i]);
    } else if (arg.startsWith('--qa=')) {
      qaOut = path.resolve(arg.slice(5));
    } else {
      positional.push(arg);
    }
  }
  if (positional.length < 2) {
    console.error('Usage: node html2pptx_pro.mjs <input.html> <output.pptx> [--allow-overflow] [--qa <qa_dir_or_jpg>]');
    process.exit(2);
  }
  return {
    inputHtml: path.resolve(positional[0]),
    outputPptx: path.resolve(positional[1]),
    allowOverflow,
    qaOut,
  };
}

function rgbaToHexAndAlpha(cssColor) {
  if (!cssColor || cssColor === 'transparent' || cssColor === 'none') {
    return { hex: null, alpha: 0 };
  }
  const m = cssColor.match(/rgba?\(\s*([\d.]+)[,\s]+([\d.]+)[,\s]+([\d.]+)(?:\s*[,/]\s*([\d.]+%?))?\s*\)/i);
  if (!m) return { hex: null, alpha: 0 };
  const r = Math.max(0, Math.min(255, Math.round(Number(m[1]))));
  const g = Math.max(0, Math.min(255, Math.round(Number(m[2]))));
  const b = Math.max(0, Math.min(255, Math.round(Number(m[3]))));
  let a = 1;
  if (m[4] !== undefined) {
    a = m[4].endsWith('%') ? parseFloat(m[4]) / 100 : parseFloat(m[4]);
  }
  const hex = [r, g, b].map((v) => v.toString(16).padStart(2, '0')).join('').toUpperCase();
  return { hex, alpha: isNaN(a) ? 1 : a };
}

function normalizeFontFace(fontFamily) {
  if (!fontFamily) return 'Noto Sans CJK SC';
  const lower = fontFamily.toLowerCase();
  if (lower.includes('serif') && !lower.includes('sans')) {
    return 'Noto Serif CJK SC';
  }
  if (lower.includes('mono') || lower.includes('consolas') || lower.includes('courier')) {
    return 'DejaVu Sans Mono';
  }
  return 'Noto Sans CJK SC';
}

function mapAlign(textAlign) {
  if (textAlign === 'center') return 'center';
  if (textAlign === 'right' || textAlign === 'end') return 'right';
  if (textAlign === 'justify') return 'justify';
  return 'left';
}

function loadIconsMap() {
  const icons = Object.create(null);
  const local = path.resolve(__dirname, '../shared/assets');
  const assets = fs.existsSync(local) ? local : path.resolve(__dirname, '../../_shared/minglue-kit/assets');
  const lucide = [path.join(assets, 'lucide-icons.json'), path.resolve(__dirname, '../assets/lucide-icons.json')].find(p => fs.existsSync(p));
  if (lucide) {
    for (const [key, svg] of Object.entries(JSON.parse(fs.readFileSync(lucide, 'utf8')))) {
      icons[key] = icons['lucide:' + key] = svg;
    }
  }
  const dir = path.join(assets, 'brands/minglue/icons');
  if (fs.existsSync(dir)) {
    for (const name of fs.readdirSync(dir)) {
      if (name.endsWith('.svg')) icons[name.slice(0, -4)] = fs.readFileSync(path.join(dir, name), 'utf8');
    }
  }
  return icons;
}

// The temporary screenshot stylesheet is removed by Playwright, even on failure.
// Preserve positions, background-size and gradients while hiding all foreground layers.
async function captureBackground(locator) {
  await locator.evaluate(node => node.setAttribute('data-pptx-backdrop', ''));
  try {
    return await locator.screenshot({
      animations: 'disabled', omitBackground: true,
      style: `
        [data-pptx-backdrop] { -webkit-text-fill-color: transparent !important; text-shadow:none !important }
        [data-pptx-backdrop] *, [data-pptx-backdrop]::before, [data-pptx-backdrop]::after {
          visibility:hidden !important
        }`,
    });
  } finally {
    await locator.evaluate(node => node.removeAttribute('data-pptx-backdrop'));
  }
}

// Shared JSON accepts numeric arrays, row objects or named series. The legacy
// data-pptx-chart wire format already carries PptxGenJS series.
function nativeChart(spec, pptx, frame, dark) {
  const type = (spec.type || 'bar').toLowerCase();
  const types = {
    bar: 'bar', hbar: 'bar', bullet_bar: 'bar', stacked_bar: 'bar', diverging_bar: 'bar', combo: 'bar',
    line: 'line', area: 'area', radar: 'radar', pie: 'pie', donut: 'doughnut', doughnut: 'doughnut',
  };
  if (!Object.hasOwn(types, type)) throw new Error(`Unsupported Excel chart: ${type}. Remove editableChart to use editable shapes.`);
  const rows = spec.data ?? spec.values ?? [];
  const labels = spec.labels ?? spec.categories ?? rows.map((r, i) => r.label ?? r.name ?? String(i + 1));
  const series = spec.series ?? (rows[0]?.labels ? rows : null);
  const data = series ? series.map((s, i) => ({
    ...s, name: s.name ?? String(i + 1), labels: s.labels ?? labels, values: s.values ?? s.data,
  })) : [{
    name: spec.name ?? spec.title ?? 'Series 1', labels, values: rows.map(r => r.value ?? r.bar ?? r),
  }];
  if (type === 'combo' && data.length === 1) {
    data.push({ name: spec.lineName ?? '%', labels, values: spec.line ?? spec.growth ?? rows.map(r => r.rate ?? r.growth) });
  }
  for (const s of data) {
    if (!Array.isArray(s.values) || !s.values.length || s.labels.length !== s.values.length || !s.values.every(Number.isFinite)) {
      throw new Error(`Invalid ${type} series: expected matching labels and finite numeric values.`);
    }
  }
  const options = {
    ...frame, showLegend: spec.showLegend !== false,
    showTitle: Boolean(spec.title) && !spec.editableChart, title: spec.title || '',
    chartColors: (spec.colors || ['1E5096', '3578F4', '0EA5E9', '253E96', '042765']).map(c => c.replace(/^#/, '')),
    ...(spec.editableChart ? { catAxisLabelColor: frame.color, valAxisLabelColor: frame.color, legendColor: frame.color } : {}),
    ...(['hbar','diverging_bar','bullet_bar'].includes(type) ? { barDir: 'bar' } : {}),
    ...(type === 'stacked_bar' ? { barGrouping: 'stacked', overlap: 100 } : {}),
    ...spec.options,
  };
  // Single-series bars and doughnuts use per-point colors. Other charts color each series.
  const targets = data.length === 1 && ['bar', 'doughnut'].includes(types[type]) ? data[0].values : data;
  const highlight = new Set([spec.highlight].flat().filter(i => Number.isInteger(i) && i >= 0 && i < targets.length));
  if (highlight.size && !spec.options?.chartColors) {
    options.chartColors = targets.map((_, i) => highlight.has(i)
      ? '3578F4' : (dark ? '3B5482' : 'CBD5E1'));
  }
  if (type === 'combo') {
    return [[
      { type: pptx.ChartType.bar, data: [data[0]], options: { barDir: 'col' } },
      { type: pptx.ChartType.line, data: data.slice(1), options: { secondaryValAxis: true, secondaryCatAxis: true } },
    ], { ...options, valAxes: [{}, { axPos: 'r', valAxisLabelFormatCode: '0"%"' }], catAxes: [{}, { catAxisHidden: true }] }];
  }
  return [pptx.ChartType[types[type]], data, options];
}

// PptxGenJS 3.x has no freeform API. Replace just the rectangle geometry of
// named plot paths, keeping its native transforms, fills, strokes and z-order.
async function writePresentation(pptx, output, paths) {
  if (!paths.size) return pptx.writeFile({ fileName: output });
  const JSZip = createRequire(require.resolve('pptxgenjs'))('jszip');
  const zip = await JSZip.loadAsync(await pptx.write({ outputType: 'nodebuffer' }));
  for (const [index, shapes] of paths) {
    const filename = `ppt/slides/slide${index + 1}.xml`;
    const xml = await zip.file(filename).async('string');
    const patched = xml.replace(/<p:sp>[^]*?<\/p:sp>/g, shape => {
      const name = shape.match(/\bname="(ml-path-\d+)"/)?.[1];
      if (!shapes.has(name)) return shape;
      const { points, closed } = shapes.get(name);
      const commands = points.map(([x,y], i) => {
        const tag = i ? 'lnTo' : 'moveTo';
        return `<a:${tag}><a:pt x="${Math.round(x * 100000)}" y="${Math.round(y * 100000)}"/></a:${tag}>`;
      }).join('');
      const geometry = '<a:custGeom><a:avLst/><a:gdLst/><a:ahLst/><a:cxnLst/><a:rect l="l" t="t" r="r" b="b"/>' +
        '<a:pathLst><a:path w="100000" h="100000">' + commands + (closed ? '<a:close/>' : '') +
        '</a:path></a:pathLst></a:custGeom>';
      return shape.replace(/<a:prstGeom\b[^]*?<\/a:prstGeom>/, () => {
        shapes.delete(name);
        return geometry;
      });
    });
    if (shapes.size) throw new Error('Unable to encode native chart geometry');
    zip.file(filename, patched);
  }
  fs.writeFileSync(output, await zip.generateAsync({ type: 'nodebuffer', compression: 'DEFLATE' }));
}

async function main() {
  const { inputHtml, outputPptx, allowOverflow, qaOut } = parseArgs(process.argv);
  if (!fs.existsSync(inputHtml)) {
    console.error(`[html2pptx_pro] Input HTML not found: ${inputHtml}`);
    process.exit(1);
  }
  fs.mkdirSync(path.dirname(outputPptx), { recursive: true });

  const echartsPath = path.join(runtimeDir, 'node_modules', 'echarts', 'dist', 'echarts.min.js');
  const hasEcharts = fs.existsSync(echartsPath);
  const iconsMap = loadIconsMap();

  const launch = {
    headless: true,
    timeout: 20000,
    args: [
      '--no-sandbox',
      '--disable-setuid-sandbox',
      '--disable-dev-shm-usage',
      '--disable-gpu',
      '--font-render-hinting=none',
    ],
  };
  // Playwright selects its matching headless shell. A local dev machine may only have Chrome.
  const browser = await playwright.chromium.launch(launch).catch(err => {
    if (!process.env.CHROME_PATH || !err.message.includes("Executable doesn't exist")) throw err;
    return playwright.chromium.launch({ ...launch, executablePath: process.env.CHROME_PATH });
  });

  try {
    const context = await browser.newContext({
      viewport: { width: SLIDE_W_PX, height: SLIDE_H_PX },
      deviceScaleFactor: 3,
    });
    // Pre-inject offline ECharts BEFORE page load and snapshot into an unshadowable global
    // so DOM elements like <div id="echarts"> can never clobber window.echarts.init.
    if (hasEcharts) {
      await context.addInitScript({ path: echartsPath });
      await context.addInitScript(() => {
        if (globalThis.echarts && typeof globalThis.echarts.init === 'function') {
          globalThis.__PRO_PPTX_ECHARTS__ = globalThis.echarts;
        }
      });
    }
    const page = await context.newPage();

    await page.goto(pathToFileURL(inputHtml).href, { waitUntil: 'load', timeout: 60000 });

    // Fallback injection if init script didn't bind ECharts cleanly
    if (hasEcharts) {
      const hasValidEcharts = await page.evaluate(
        () => Boolean(
          (globalThis.__PRO_PPTX_ECHARTS__ && typeof globalThis.__PRO_PPTX_ECHARTS__.init === 'function') ||
          (window.echarts && typeof window.echarts.init === 'function')
        )
      );
      if (!hasValidEcharts) {
        await page.addScriptTag({ path: echartsPath });
        await page.evaluate(() => {
          if (window.echarts && typeof window.echarts.init === 'function') {
            globalThis.__PRO_PPTX_ECHARTS__ = window.echarts;
          }
        });
      }
    }

    // Hydrate offline icons (<i data-icon="name">) and declarative charts (<div data-echarts='...'>)
    const hydrateErrors = await page.evaluate((icons) => {
      const errs = [];
      // 1. Hide speaker note child elements visually (never hide a slide itself if it carries data-notes="...")
      document.querySelectorAll('aside.notes, [data-notes]:not(.slide):not(section)').forEach((el) => {
        el.style.display = 'none';
      });

      // 2. Hydrate data-icon placeholders with offline SVG icons
      document.querySelectorAll('[data-icon]').forEach((el) => {
        const key = (el.getAttribute('data-icon') || '').trim();
        const svgStr = Object.hasOwn(icons, key) ? icons[key] : null;
        if (!svgStr) return;
        const wrapper = document.createElement('span');
        wrapper.innerHTML = svgStr.trim();
        const svg = wrapper.firstElementChild;
        if (!svg) return;
        const cs = getComputedStyle(el);
        const w = parseFloat(cs.width) || 20;
        const h = parseFloat(cs.height) || 20;
        svg.setAttribute('width', String(w));
        svg.setAttribute('height', String(h));
        svg.style.width = `${w}px`;
        svg.style.height = `${h}px`;
        svg.style.color = el.getAttribute('data-icon-color') || cs.color || 'currentColor';
        svg.style.display = 'block';
        el.innerHTML = '';
        el.appendChild(svg);
      });

      // 3. Normalize slide wrappers to exact 1280x720 BEFORE ECharts init so containers have exact dimensions
      const slides = document.querySelectorAll('section.slide, .slide');
      slides.forEach((s) => {
        s.style.width = '1280px';
        s.style.height = '720px';
        s.style.minWidth = '1280px';
        s.style.minHeight = '720px';
        s.style.maxWidth = '1280px';
        s.style.maxHeight = '720px';
        s.style.position = 'relative';
        s.style.boxSizing = 'border-box';
        s.style.flexShrink = '0';
      });

      // 4. Hydrate declarative [data-echarts] containers (with animation: false & executive defaults)
      const ecLib =
        globalThis.__PRO_PPTX_ECHARTS__ && typeof globalThis.__PRO_PPTX_ECHARTS__.init === 'function'
          ? globalThis.__PRO_PPTX_ECHARTS__
          : window.echarts && typeof window.echarts.init === 'function'
            ? window.echarts
            : null;
      if (ecLib) {
        document.querySelectorAll('[data-echarts]').forEach((el) => {
          if (el.dataset.echartsInitialized === '1') return;
          try {
            const raw = el.getAttribute('data-echarts') || '{}';
            const opt = JSON.parse(raw);
            opt.animation = false;
            if (opt.backgroundColor === undefined) opt.backgroundColor = 'transparent';
            if (!opt.color) {
              opt.color = ['#1D4ED8', '#0EA5E9', '#10B981', '#F59E0B', '#6366F1', '#EC4899'];
            }
            if (!opt.textStyle) opt.textStyle = {};
            if (!opt.textStyle.fontFamily) opt.textStyle.fontFamily = 'Noto Sans CJK SC, sans-serif';
            const rect = el.getBoundingClientRect();
            const w = Math.max(200, Math.round(rect.width) || parseInt(el.style.width, 10) || 600);
            const h = Math.max(150, Math.round(rect.height) || parseInt(el.style.height, 10) || 360);
            const chart = ecLib.init(el, null, { renderer: 'canvas', width: w, height: h });
            chart.setOption(opt);
            el.dataset.echartsInitialized = '1';
          } catch (e) {
            errs.push(`ECharts init failed: ${String(e)}`);
            el.dataset.echartsError = String(e);
          }
        });
      } else if (document.querySelector('[data-echarts]')) {
        errs.push('offline echarts runtime is unavailable');
      }
      return errs;
    }, iconsMap);
    if (hydrateErrors.length > 0) {
      for (const e of hydrateErrors) console.warn('[html2pptx_pro] Warn:', e);
    }

    // Wait for fonts & any async chart renders
    await page.evaluate(async () => {
      if (document.fonts && document.fonts.ready) {
        await document.fonts.ready;
      }
      await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
    });
    await page.waitForTimeout(250);

    // Extract structured geometry + audit every slide in one browser evaluate pass
    const { slides: extracted, logicAudit } = await page.evaluate(() => {
      const slideNodes = Array.from(document.querySelectorAll('section.slide'));
      const targets = slideNodes.length ? slideNodes : Array.from(document.querySelectorAll('.slide'));
      const results = [];
      const speakerNotes = JSON.parse(document.querySelector('script#deck-speaker-notes')?.textContent || '[]');

      const isVisible = (el) => {
        const cs = getComputedStyle(el);
        if (cs.display === 'none' || cs.visibility === 'hidden' || parseFloat(cs.opacity) <= 0.01) return false;
        const r = el.getBoundingClientRect();
        return r.width > 0.5 && r.height > 0.5;
      };

      const hasOwnDirectText = (el) => {
        for (const n of el.childNodes) {
          if (n.nodeType === Node.TEXT_NODE && n.textContent.trim().length > 0) return true;
        }
        return false;
      };

      const isInlineTag = (tag) =>
        ['SPAN', 'STRONG', 'B', 'EM', 'I', 'CODE', 'A', 'SMALL', 'MARK', 'SUB', 'SUP', 'BR', 'U'].includes(tag);

      const isTextLeafBlock = (el) => {
        if (!el || el.nodeType !== Node.ELEMENT_NODE) return false;
        // These inline markers must be walked separately even when surrounded by text.
        if (el.querySelector('.ml-bullet-dot, .ml-logo, .ml-credit, .ml-cover-outline, [data-image-slot="true"]')) return false;
        const tag = (el.tagName || '').toUpperCase();
        if (['SCRIPT', 'STYLE', 'NOSCRIPT', 'TEMPLATE', 'ASIDE', 'TABLE', 'SVG', 'CANVAS', 'IMG'].includes(tag)) {
          return false;
        }
        if (el.hasAttribute('data-echarts') || el.hasAttribute('data-rasterize') || el.hasAttribute('data-pptx-chart') || el.hasAttribute('data-icon')) {
          return false;
        }
        const text = (el.innerText || '').trim();
        if (!text) return false;
        const children = Array.from(el.children).filter((c) => isVisible(c));
        if (children.length === 0) return true;
        // Flex/grid containers with multiple children position each child separately (e.g. space-between footers)
        const cs = getComputedStyle(el);
        if ((cs.display === 'flex' || cs.display === 'grid') && children.length > 1) {
          return false;
        }
        // If all visible children are inline tags (and none are svg/img/canvas/icon), treat as one rich-text block
        const allInline = children.every(
          (c) =>
            isInlineTag(c.tagName) &&
            !c.hasAttribute('data-icon') &&
            !c.querySelector('svg, img, canvas')
        );
        return allInline;
      };

      const collectRuns = (node, inheritedStyle, runs) => {
        if (node.nodeType === Node.TEXT_NODE) {
          const raw = node.textContent.replace(/\s+/g, ' ');
          if (!raw.trim() && runs.length === 0) return;
          if (raw) {
            runs.push({
              text: raw,
              fontSizePx: inheritedStyle.fontSizePx,
              bold: inheritedStyle.bold,
              italic: inheritedStyle.italic,
              color: inheritedStyle.color,
              fontFamily: inheritedStyle.fontFamily,
            });
          }
          return;
        }
        if (node.nodeType !== Node.ELEMENT_NODE) return;
        if (node.tagName === 'BR') {
          runs.push({ breakLine: true });
          return;
        }
        const cs = getComputedStyle(node);
        if (cs.display === 'none' || cs.visibility === 'hidden') return;
        const fw = parseInt(cs.fontWeight, 10);
        const cur = {
          fontSizePx: parseFloat(cs.fontSize) || inheritedStyle.fontSizePx,
          bold: (!isNaN(fw) && fw >= 600) || cs.fontWeight === 'bold',
          italic: cs.fontStyle === 'italic',
          color: cs.color || inheritedStyle.color,
          fontFamily: cs.fontFamily || inheritedStyle.fontFamily,
        };
        for (const child of node.childNodes) {
          collectRuns(child, cur, runs);
        }
      };

      targets.forEach((slideEl, slideIdx) => {
        const sRect = slideEl.getBoundingClientRect();
        const sStyle = getComputedStyle(slideEl);
        const issues = [];

        // Check slide-level overflow
        if (slideEl.scrollHeight > slideEl.clientHeight + 4) {
          issues.push(
            `Slide ${slideIdx + 1}: slide overflows vertically by ${Math.round(slideEl.scrollHeight - slideEl.clientHeight)}px (height=${slideEl.scrollHeight}px > 720px)`
          );
        }
        if (slideEl.scrollWidth > slideEl.clientWidth + 4) {
          issues.push(
            `Slide ${slideIdx + 1}: slide overflows horizontally by ${Math.round(slideEl.scrollWidth - slideEl.clientWidth)}px (width=${slideEl.scrollWidth}px > 1280px)`
          );
        }

        // Speaker notes (supports both <section class="slide" data-notes="..."> and inner <aside class="notes">)
        const attrNote = (slideEl.getAttribute('data-notes') || '').trim();
        const noteEls = Array.from(slideEl.querySelectorAll('aside.notes, [data-notes]'));
        const notes = speakerNotes[slideIdx] || [attrNote, ...noteEls.map((n) => (n.textContent || '').trim())].filter(Boolean).join('\n\n');

        const bgImage = sStyle.backgroundImage && sStyle.backgroundImage !== 'none' ? sStyle.backgroundImage : '';
        const bgColor = sStyle.backgroundColor || 'rgb(255, 255, 255)';

        const elements = [];
        let captureCounter = 0;

        // Shared SVG plots have a small vocabulary. Keep their labels and marks
        // individually selectable. Arbitrary legacy SVG/ECharts use the image path.
        function plot(svg) {
          for (const node of svg.querySelectorAll('text,rect,circle,line,polyline,polygon,path')) {
            const style = getComputedStyle(node);
            const matrix = node.getScreenCTM();
            const scale = Math.hypot(matrix.a, matrix.b);
            const rect = node.getBoundingClientRect();
            const frame = { x: rect.left - sRect.left, y: rect.top - sRect.top, w: rect.width, h: rect.height };
            if (node.localName === 'text') {
              elements.push({ kind: 'plotLabel', ...frame, text: node.textContent, color: style.fill,
                fontSize: parseFloat(style.fontSize) * scale, bold: Number(style.fontWeight) >= 600 });
              continue;
            }
            const mark = { kind: 'mark', ...frame, fill: style.fill, stroke: style.stroke,
              alpha: style.opacity * style.fillOpacity, lineAlpha: style.opacity * style.strokeOpacity,
              lineWidth: parseFloat(style.strokeWidth) * scale, dashed: style.strokeDasharray !== 'none' };
            let points = [];
            const length = node.getTotalLength();
            if (!length) continue;
            const segment = node.localName === 'circle' && mark.dashed && node.getAttribute('pathLength') === '1';
            if (node.localName === 'rect' || (node.localName === 'circle' && !segment)) {
              if (frame.w && frame.h) elements.push({ ...mark, shape: node.localName === 'rect' ? 'rect' : 'ellipse' });
              continue;
            }
            if (node.localName === 'circle') {
              // A dashed circle with pathLength=1 is a gauge, donut or Harvey segment.
              const fraction = parseFloat(node.getAttribute('stroke-dasharray'));
              if (!fraction) continue;
              const start = -Number(node.getAttribute('stroke-dashoffset'));
              const steps = Math.ceil(120 * fraction);
              const cx = node.cx.baseVal.value, cy = node.cy.baseVal.value;
              const arc = r => Array.from({ length: steps + 1 }, (_, i) => {
                const a = 2 * Math.PI * (start + fraction * i / steps);
                return new DOMPoint(cx + r * Math.cos(a), cy + r * Math.sin(a));
              });
              const half = parseFloat(style.strokeWidth) / 2;
              const r = node.r.baseVal.value;
              points = arc(r + half).concat(arc(r - half).reverse());
              mark.fill = mark.stroke;
              mark.stroke = 'none';
            } else if (node.points) {
              points = Array.from(node.points);
            } else {
              const steps = node.localName === 'line' ? 1 : Math.max(3, Math.ceil(length / 3));
              for (let k = 0; k <= steps; k++) points.push(node.getPointAtLength(length * k / steps));
            }
            const coords = points.map(p => p.matrixTransform(matrix));
            const xs = coords.map(p => p.x), ys = coords.map(p => p.y);
            const left = Math.min(...xs), top = Math.min(...ys);
            const w = Math.max(.1, Math.max(...xs) - left), h = Math.max(.1, Math.max(...ys) - top);
            elements.push({ ...mark, x: left - sRect.left, y: top - sRect.top, w, h,
              closed: segment || node.localName === 'polygon' || /z\s*$/i.test(node.getAttribute('d') || ''),
              points: coords.map(p => [(p.x - left) / w, (p.y - top) / h]) });
          }
        }

        const walk = (el) => {
          if (!el || el.nodeType !== Node.ELEMENT_NODE) return;
          if (el.tagName === 'ASIDE' && el.classList.contains('notes')) return;
          if (el !== slideEl && el.hasAttribute('data-notes')) return;
          if (['SCRIPT', 'STYLE', 'NOSCRIPT', 'TEMPLATE'].includes(el.tagName)) return;
          if (!isVisible(el)) {
            // Positioned brand children may have a zero-height wrapper.
            if (el.classList.contains('ml-chrome') || getComputedStyle(el).display === 'contents') {
              for (const child of el.children) walk(child);
            }
            return;
          }

          const cs = getComputedStyle(el);
          const r = el.getBoundingClientRect();
          const relX = r.left - sRect.left;
          const relY = r.top - sRect.top;
          const relW = r.width;
          const relH = r.height;

          // Overflow / out-of-bounds audit for non-root elements
          if (el !== slideEl) {
            if (relX + relW > 1286) {
              issues.push(
                `Slide ${slideIdx + 1}: element <${el.tagName.toLowerCase()}> "${(el.innerText || '').trim().slice(0, 24)}" extends past right edge (right=${Math.round(relX + relW)}px > 1280px)`
              );
            }
            if (relY + relH > 726) {
              issues.push(
                `Slide ${slideIdx + 1}: element <${el.tagName.toLowerCase()}> "${(el.innerText || '').trim().slice(0, 24)}" extends past bottom edge (bottom=${Math.round(relY + relH)}px > 720px)`
              );
            }
            if (
              (cs.overflowY === 'hidden' || cs.overflowY === 'clip') &&
              el.scrollHeight > el.clientHeight + 6 &&
              (el.innerText || '').trim().length > 0
            ) {
              issues.push(
                `Slide ${slideIdx + 1}: clipped text inside <${el.tagName.toLowerCase()}> "${(el.innerText || '').trim().slice(0, 24)}" (overflowY=${Math.round(el.scrollHeight - el.clientHeight)}px)`
              );
            }
          }

          if (el.matches('.ml-image-slot, [data-image-slot="true"]')) {
            elements.push({
              kind: 'image_slot', x: relX, y: relY, w: relW, h: relH,
              subject: el.dataset.slotSubject || el.querySelector('.ml-slot-subject')?.textContent.trim() || '',
              ratio: el.dataset.slotRatio || '16:9',
              guidance: el.querySelector('.ml-slot-guidance')?.textContent.trim() || '',
              bgColor: cs.backgroundColor, borderColor: cs.borderTopColor,
              textColor: getComputedStyle(el.querySelector('.ml-slot-subject') || el).color,
            });
            return;
          }
          if (el.matches('span.ml-bullet-dot')) {
            const fill = cs.backgroundColor === 'rgba(0, 0, 0, 0)' ? cs.color : cs.backgroundColor;
            elements.push({ kind: 'bullet', x: relX, y: relY, w: relW, h: relH, fill });
            return;
          }
          if (el.matches('img.ml-logo, img.ml-credit, img.ml-cover-outline')) {
            // Draw only the artwork. An element screenshot of a full-bleed outline
            // also contains the slide text, which would survive editing in PowerPoint.
            if (!el.naturalWidth) throw new Error('Missing brand image: ' + el.className);
            const canvas = document.createElement('canvas');
            canvas.width = Math.round(relW * 3);
            canvas.height = Math.round(relH * 3);
            const ctx = canvas.getContext('2d');
            const fit = Math.min(canvas.width / el.naturalWidth, canvas.height / el.naturalHeight);
            const width = cs.objectFit === 'contain' ? el.naturalWidth * fit : canvas.width;
            const height = cs.objectFit === 'contain' ? el.naturalHeight * fit : canvas.height;
            const [px, py] = cs.objectPosition.split(' ').map(v => parseFloat(v) / 100);
            ctx.drawImage(el, (canvas.width - width) * px, (canvas.height - height) * py, width, height);
            elements.push({ kind: 'image', name: el.className, data: canvas.toDataURL(),
              x: relX, y: relY, w: relW, h: relH });
            return;
          }

          // 1. Native PPT Chart block
          if (el.hasAttribute('data-pptx-chart')) {
            try {
              const spec = JSON.parse(el.getAttribute('data-pptx-chart') || '{}');
              elements.push({
                kind: 'chart', color: cs.color, dark: el.closest('[data-tone]')?.dataset.tone === 'dark',
                x: relX,
                y: relY,
                w: relW,
                h: relH,
                spec,
              });
              return;
            } catch {
              // Fall through to rasterize if JSON malformed
            }
          }

          if (el.matches('svg.ml-chart-svg, svg.ml-sparkline, svg.ml-hub-links')) {
            plot(el);
            return;
          }

          // 2. Rasterized visual blocks (ECharts, Canvas, SVG, IMG, [data-rasterize])
          const upperTag = (el.tagName || '').toUpperCase();
          const isVisual =
            upperTag === 'CANVAS' ||
            upperTag === 'SVG' ||
            upperTag === 'IMG' ||
            el.hasAttribute('data-echarts') ||
            el.hasAttribute('data-rasterize');
          if (isVisual) {
            const captureId = `s${slideIdx}_c${captureCounter++}`;
            el.setAttribute('data-pptx-capture-id', captureId);
            elements.push({
              kind: 'image',
              captureId,
              x: relX,
              y: relY,
              w: relW,
              h: relH,
            });
            return;
          }

          // 3. Native Table (preserve exact DOM colWidthsPx and rowHeightsPx)
          if (el.tagName === 'TABLE') {
            const rows = [];
            const trs = Array.from(el.querySelectorAll('tr'));
            const colWidthsPx = [];
            const rowHeightsPx = [];
            if (trs.length > 0) {
              const firstCells = Array.from(trs[0].children).filter((c) => c.tagName === 'TH' || c.tagName === 'TD');
              firstCells.forEach((c) => {
                const span = Math.max(1, c.colSpan || 1);
                const wEach = c.getBoundingClientRect().width / span;
                for (let k = 0; k < span; k++) colWidthsPx.push(wEach);
              });
            }
            trs.forEach((tr) => {
              const rowCells = [];
              const cells = Array.from(tr.children).filter((c) => c.tagName === 'TH' || c.tagName === 'TD');
              cells.forEach((cell) => {
                const ccs = getComputedStyle(cell);
                const fw = parseInt(ccs.fontWeight, 10);
                rowCells.push({
                  text: (cell.innerText || '').trim(),
                  bgColor: ccs.backgroundColor,
                  color: ccs.color,
                  fontSizePx: parseFloat(ccs.fontSize) || 14,
                  bold: cell.tagName === 'TH' || (!isNaN(fw) && fw >= 600),
                  align: ccs.textAlign,
                  borderColor: ccs.borderBottomColor || ccs.borderColor,
                  colSpan: cell.colSpan || 1,
                  rowSpan: cell.rowSpan || 1,
                  fontFamily: ccs.fontFamily,
                });
              });
              if (rowCells.length > 0) {
                rows.push(rowCells);
                rowHeightsPx.push(Math.max(18, tr.getBoundingClientRect().height));
              }
            });
            elements.push({
              kind: 'table',
              x: relX,
              y: relY,
              w: relW,
              h: relH,
              colWidthsPx,
              rowHeightsPx,
              rows,
            });
            return;
          }

          // 4. Container background / card / pill / accent border / divider
          if (el !== slideEl) {
            const hasBgGrad = cs.backgroundImage && cs.backgroundImage !== 'none';
            const bgC = cs.backgroundColor;
            const bwTop = parseFloat(cs.borderTopWidth) || 0;
            const bwRight = parseFloat(cs.borderRightWidth) || 0;
            const bwBottom = parseFloat(cs.borderBottomWidth) || 0;
            const bwLeft = parseFloat(cs.borderLeftWidth) || 0;
            const hasFullBorder = bwTop > 0 && bwRight > 0 && bwBottom > 0 && bwLeft > 0;
            const hasVisibleBg = bgC && bgC !== 'rgba(0, 0, 0, 0)' && bgC !== 'transparent';
            const radiusPx = parseFloat(cs.borderTopLeftRadius) || 0;
            const hasShadow = cs.boxShadow && cs.boxShadow !== 'none';

            if (hasBgGrad) {
              const captureId = `s${slideIdx}_c${captureCounter++}`;
              el.setAttribute('data-pptx-capture-id', captureId);
              if (!isTextLeafBlock(el) && el.children.length === 0) {
                elements.push({ kind: 'image', captureId, x: relX, y: relY, w: relW, h: relH });
                return;
              }
              // Capture clean gradient card/banner backdrop while keeping children 100% natively editable on top!
              elements.push({ kind: 'bg_image', captureId, x: relX, y: relY, w: relW, h: relH });
            } else if (hasVisibleBg || hasFullBorder) {
              // If one accent side (top or left) is thicker/differently colored than the base border,
              // draw the card with the subtle base border (right/bottom) and emit the accent bar separately.
              const hasTopAccent = hasFullBorder && (bwTop >= bwBottom + 1.5 || (bwTop >= 3 && cs.borderTopColor !== cs.borderBottomColor));
              const hasLeftAccent = hasFullBorder && (bwLeft >= bwRight + 1.5 || (bwLeft >= 3 && cs.borderLeftColor !== cs.borderRightColor));
              const baseBW = (hasTopAccent || hasLeftAccent) ? Math.min(bwRight, bwBottom) : bwTop;
              const baseBC = (hasTopAccent || hasLeftAccent) ? cs.borderRightColor : cs.borderTopColor;
              elements.push({
                kind: 'box',
                x: relX,
                y: relY,
                w: relW,
                h: relH,
                bgColor: bgC,
                borderWidthPx: hasFullBorder ? baseBW : 0,
                borderColor: baseBC,
                radiusPx,
                hasShadow,
              });
              if (hasTopAccent) {
                elements.push({
                  kind: 'box',
                  x: relX,
                  y: relY,
                  w: relW,
                  h: Math.max(bwTop, 3),
                  bgColor: cs.borderTopColor,
                  borderWidthPx: 0,
                  borderColor: null,
                  radiusPx: 0,
                  hasShadow: false,
                });
              }
              if (hasLeftAccent) {
                elements.push({
                  kind: 'box',
                  x: relX,
                  y: relY,
                  w: Math.max(bwLeft, 3),
                  h: relH,
                  bgColor: cs.borderLeftColor,
                  borderWidthPx: 0,
                  borderColor: null,
                  radiusPx: 0,
                  hasShadow: false,
                });
              }
            }

            // Left accent bar (very popular in consulting callout cards)
            if (bwLeft >= 2 && !hasFullBorder) {
              elements.push({
                kind: 'box',
                x: relX,
                y: relY,
                w: Math.max(bwLeft, 3),
                h: relH,
                bgColor: cs.borderLeftColor,
                borderWidthPx: 0,
                borderColor: null,
                radiusPx: 0,
                hasShadow: false,
              });
            }
            // Top accent bar / horizontal divider
            if (bwTop >= 1 && !hasFullBorder && bwBottom === 0) {
              elements.push({
                kind: 'box',
                x: relX,
                y: relY,
                w: relW,
                h: Math.max(bwTop, 1.5),
                bgColor: cs.borderTopColor,
                borderWidthPx: 0,
                borderColor: null,
                radiusPx: 0,
                hasShadow: false,
              });
            }
            // Bottom divider line
            if (bwBottom >= 1 && !hasFullBorder && bwTop === 0) {
              elements.push({
                kind: 'box',
                x: relX,
                y: relY + relH - Math.max(bwBottom, 1.5),
                w: relW,
                h: Math.max(bwBottom, 1.5),
                bgColor: cs.borderBottomColor,
                borderWidthPx: 0,
                borderColor: null,
                radiusPx: 0,
                hasShadow: false,
              });
            }
          }

          // 5. Leaf rich-text block
          if (el !== slideEl && isTextLeafBlock(el)) {
            const padLeft = parseFloat(cs.paddingLeft) || 0;
            const padRight = parseFloat(cs.paddingRight) || 0;
            const padTop = parseFloat(cs.paddingTop) || 0;
            const padBottom = parseFloat(cs.paddingBottom) || 0;
            const fw = parseInt(cs.fontWeight, 10);
            const baseStyle = {
              fontSizePx: parseFloat(cs.fontSize) || 14,
              bold: (!isNaN(fw) && fw >= 600) || cs.fontWeight === 'bold',
              italic: cs.fontStyle === 'italic',
              color: cs.color || 'rgb(30, 41, 59)',
              fontFamily: cs.fontFamily,
            };
            const runs = [];
            collectRuns(el, baseStyle, runs);
            const cleanRuns = runs.filter((rn) => rn.breakLine || (rn.text && rn.text.length > 0));
            if (cleanRuns.length > 0) {
              // Trim leading/trailing whitespace on first/last run
              if (cleanRuns[0].text) cleanRuns[0].text = cleanRuns[0].text.replace(/^\s+/, '');
              const last = cleanRuns[cleanRuns.length - 1];
              if (last.text) last.text = last.text.replace(/\s+$/, '');
              const lhPx = parseFloat(cs.lineHeight);
              const lineMultiple = !isNaN(lhPx) && baseStyle.fontSizePx > 0 ? lhPx / baseStyle.fontSizePx : 1.25;
              const isFlexCenter =
                (cs.display === 'flex' || cs.display === 'inline-flex') && cs.alignItems === 'center';
              elements.push({
                kind: 'text',
                x: relX + padLeft,
                y: relY + padTop,
                w: Math.max(8, relW - padLeft - padRight),
                h: Math.max(10, relH - padTop - padBottom),
                align: cs.textAlign,
                valign: isFlexCenter ? 'middle' : 'top',
                lineMultiple: Math.max(1.0, Math.min(2.0, lineMultiple)),
                runs: cleanRuns,
              });
            }
            return;
          }

          // 6. Mixed container with direct text nodes alongside block children
          if (el !== slideEl && hasOwnDirectText(el)) {
            for (const n of el.childNodes) {
              if (n.nodeType === Node.TEXT_NODE && n.textContent.trim()) {
                const range = document.createRange();
                range.selectNodeContents(n);
                const tr = range.getBoundingClientRect();
                if (tr.width > 1 && tr.height > 1) {
                  const fw = parseInt(cs.fontWeight, 10);
                  elements.push({
                    kind: 'text',
                    x: tr.left - sRect.left,
                    y: tr.top - sRect.top,
                    w: tr.width,
                    h: tr.height,
                    align: cs.textAlign,
                    valign: 'top',
                    lineMultiple: 1.25,
                    runs: [
                      {
                        text: n.textContent.trim(),
                        fontSizePx: parseFloat(cs.fontSize) || 14,
                        bold: (!isNaN(fw) && fw >= 600) || cs.fontWeight === 'bold',
                        italic: cs.fontStyle === 'italic',
                        color: cs.color || 'rgb(30, 41, 59)',
                        fontFamily: cs.fontFamily,
                      },
                    ],
                  });
                }
              }
            }
          }

          // PowerPoint stacks in insertion order, independent of CSS z-index.
          const children = Array.from(el.children);
          for (const child of children) if (child.matches('svg.ml-hub-links')) walk(child);
          for (const child of children) if (!child.matches('svg.ml-hub-links')) walk(child);
        };

        walk(slideEl);

        // Text-block overlap audit
        const textBoxes = elements.filter((e) => e.kind === 'text');
        for (let i = 0; i < textBoxes.length; i++) {
          for (let j = i + 1; j < textBoxes.length; j++) {
            const a = textBoxes[i];
            const b = textBoxes[j];
            const ox = Math.min(a.x + a.w, b.x + b.w) - Math.max(a.x, b.x);
            const oy = Math.min(a.y + a.h, b.y + b.h) - Math.max(a.y, b.y);
            if (ox > 14 && oy > 8) {
              const ta = a.runs.map((r) => r.text || '').join('').slice(0, 18);
              const tb = b.runs.map((r) => r.text || '').join('').slice(0, 18);
              issues.push(
                `Slide ${slideIdx + 1}: text overlap (${Math.round(ox)}x${Math.round(oy)}px) between "${ta}" and "${tb}"`
              );
            }
          }
        }

        // Per-slide structural & visual density telemetry (enables both text-only and vision models to self-audit)
        const slideWarnings = [];
        const imgs = Array.from(slideEl.querySelectorAll('img'));
        for (const im of imgs) {
          const nw = im.naturalWidth || 0;
          const nh = im.naturalHeight || 0;
          const ir = im.getBoundingClientRect();
          if (nw > 0 && nh > 0 && ir.width > 16 && ir.height > 16) {
            const fit = getComputedStyle(im).objectFit || 'fill';
            if (fit === 'fill') {
              const natRatio = nw / nh;
              const boxRatio = ir.width / ir.height;
              const distortion = Math.max(natRatio / boxRatio, boxRatio / natRatio);
              if (distortion > 1.22) {
                slideWarnings.push(
                  `Slide ${slideIdx + 1}: image aspect distortion ${distortion.toFixed(2)}x (use object-fit:contain)`
                );
              }
            }
          }
        }
        const textChars = textBoxes.reduce(
          (acc, tb) => acc + tb.runs.map((r) => (r.text || '').trim()).join('').length,
          0
        );
        const tableCount = elements.filter((e) => e.kind === 'table').length;
        const chartCount = slideEl.querySelectorAll('[data-echarts], [data-pptx-chart]').length;
        const imgCount = imgs.length;
        const svgCount = slideEl.querySelectorAll('svg').length;
        const titleEl = slideEl.querySelector('h1, h2, .slide-title, .title');
        const titlePreview = (titleEl ? titleEl.innerText : (textBoxes[0]?.runs.map((r) => r.text || '').join('') || ''))
          .replace(/\s+/g, ' ')
          .trim()
          .slice(0, 48);

        // Estimate visual occupancy ratio on a coarse 64x36 grid (1280x720 / 20px)
        const GW = 64;
        const GH = 36;
        const occupied = new Uint8Array(GW * GH);
        for (const el of elements) {
          if (el.kind === 'bg_image') continue;
          const x0 = Math.max(0, Math.floor(el.x / 20));
          const y0 = Math.max(0, Math.floor(el.y / 20));
          const x1 = Math.min(GW, Math.ceil((el.x + el.w) / 20));
          const y1 = Math.min(GH, Math.ceil((el.y + el.h) / 20));
          for (let gy = y0; gy < y1; gy++) {
            for (let gx = x0; gx < x1; gx++) {
              occupied[gy * GW + gx] = 1;
            }
          }
        }
        let occCells = 0;
        for (let k = 0; k < occupied.length; k++) occCells += occupied[k];
        const whitespaceRatio = Math.round((1 - occCells / (GW * GH)) * 1000) / 1000;
        const density = slideEl.dataset.density || slideEl.querySelector('.ml-body')?.dataset.density || 'balanced';
        const dense = density === 'dense';
        if (textChars > (dense ? 720 : 420)) {
          slideWarnings.push(`Slide ${slideIdx + 1}: high text density (${textChars} chars; aim <= ${dense ? 650 : 320} for executive readability)`);
        }

        results.push({
          index: slideIdx,
          bgColor,
          hasBgImage: Boolean(bgImage),
          notes,
          elements,
          issues,
          qaMeta: {
            slide: slideIdx + 1,
            title: titlePreview,
            density,
            text_chars: textChars,
            table_count: tableCount,
            chart_count: chartCount,
            image_count: imgCount,
            svg_count: svgCount,
            whitespace_ratio: whitespaceRatio,
            issues,
            warnings: slideWarnings,
            status: issues.length > 0 ? 'FAIL' : slideWarnings.length > 0 ? 'WARN' : 'PASS',
          },
        });
      });

      const audit = document.querySelector('script#deck-logic-audit')?.textContent;
      return { slides: results, logicAudit: audit ? JSON.parse(audit) : null };
    });

    if (!extracted.length) {
      console.error('[html2pptx_pro] No <section class="slide"> or .slide elements found in HTML.');
      process.exitCode = 1;
      return;
    }

    const allIssues = extracted.flatMap((s) => s.issues);
    if (allIssues.length > 0) {
      console.error(`[html2pptx_pro] Layout QA found ${allIssues.length} issue(s):`);
      for (const issue of allIssues.slice(0, 20)) {
        console.error(`  - ${issue}`);
      }
      if (!allowOverflow) {
        console.error('[html2pptx_pro] Aborting PPTX export (--strict). Fix the CSS/copy overflow above and re-run.');
        process.exitCode = 3;
        return;
      }
    }

    // Capture screenshots for gradient backgrounds and rasterized visuals (charts, SVGs, images)
    const capturedImages = new Map();
    const slideBgImages = new Map();

    const slideLocator = (await page.locator('section.slide').count()) > 0
      ? page.locator('section.slide')
      : page.locator('.slide');

    for (const slideData of extracted) {
      const sLoc = slideLocator.nth(slideData.index);
      await sLoc.scrollIntoViewIfNeeded();

      for (const el of slideData.elements) {
        if ((el.kind === 'image' || el.kind === 'bg_image') && el.captureId) {
          const loc = page.locator(`[data-pptx-capture-id="${el.captureId}"]`);
          try {
            const buf = el.kind === 'bg_image'
              ? await captureBackground(loc)
              : await loc.screenshot({ omitBackground: true, animations: 'disabled' });
            capturedImages.set(el.captureId, `data:image/png;base64,${buf.toString('base64')}`);
          } catch (err) {
            console.warn(`[html2pptx_pro] Warn: screenshot failed for ${el.captureId}: ${err.message}`);
          }
        }
      }

      if (slideData.hasBgImage) {
        const bgBuf = await captureBackground(sLoc);
        slideBgImages.set(slideData.index, `data:image/png;base64,${bgBuf.toString('base64')}`);
      }
    }

    // Compile into native editable PPTX via pptxgenjs
    const pptx = new PptxGenJS();
    const paths = new Map();
    pptx.layout = 'LAYOUT_WIDE';
    pptx.author = '业问 Octo';
    pptx.company = '秒针';
    let slotIdx = 0;

    for (const slideData of extracted) {
      const slide = pptx.addSlide();
      if (slideBgImages.has(slideData.index)) {
        slide.background = { data: slideBgImages.get(slideData.index) };
      } else {
        const bg = rgbaToHexAndAlpha(slideData.bgColor);
        slide.background = { color: bg.hex || 'FFFFFF' };
      }

      if (slideData.notes) {
        slide.addNotes(slideData.notes);
      }

      for (const el of slideData.elements) {
        const x = Math.max(0, el.x * PX_TO_IN);
        const y = Math.max(0, el.y * PX_TO_IN);
        const w = Math.max(0.02, el.w * PX_TO_IN);
        const h = Math.max(0.02, el.h * PX_TO_IN);

        if (el.kind === 'image_slot') {
          const fill = rgbaToHexAndAlpha(el.bgColor);
          const border = rgbaToHexAndAlpha(el.borderColor);
          const objectName = 'ml-image-slot-' + (++slotIdx);
          slide.addShape(pptx.ShapeType.rect, {
            objectName, x, y, w, h,
            fill: fill.alpha ? { color: fill.hex, transparency: Math.round(100 * (1 - fill.alpha)) } : { color: 'F7F9FC' },
            line: { color: border.alpha ? border.hex : '3578F4', dashType: 'dash', width: 1.25 },
          });
          const label = [`[配图位 · ${el.ratio}]`, el.subject, el.guidance].filter(Boolean).join('\n');
          slide.addText(label, {
            objectName: objectName + '-label', x, y, w, h, align: 'center', valign: 'middle',
            fontFace: 'Noto Sans CJK SC', fontSize: 12, color: rgbaToHexAndAlpha(el.textColor).hex || '1E5096',
            margin: 4, wrap: true, fit: 'shrink', paraSpaceAfter: 0, paraSpaceBefore: 0,
          });
        } else if (el.kind === 'plotLabel') {
          slide.addText(el.text, {
            x: x - .08, y: y - .03, w: w + .16, h: h + .06, margin: 0,
            fontFace: normalizeFontFace(), fontSize: el.fontSize * PX_TO_PT, bold: el.bold,
            color: rgbaToHexAndAlpha(el.color).hex || '042765', align: 'center', valign: 'middle', wrap: false,
            paraSpaceAfter: 0, paraSpaceBefore: 0,
          });
        } else if (el.kind === 'mark') {
          const fill = rgbaToHexAndAlpha(el.fill);
          const stroke = rgbaToHexAndAlpha(el.stroke);
          const opts = {
            x, y, w, h,
            fill: fill.hex ? { color: fill.hex, transparency: Math.round(100 * (1 - el.alpha)) } : { type: 'none' },
            line: stroke.hex ? { color: stroke.hex, width: el.lineWidth * PX_TO_PT,
              transparency: Math.round(100 * (1 - el.lineAlpha)), dashType: el.dashed ? 'dash' : 'solid' } : { type: 'none' },
          };
          if (el.points) {
            if (!paths.has(slideData.index)) paths.set(slideData.index, new Map());
            const shapes = paths.get(slideData.index);
            opts.objectName = 'ml-path-' + shapes.size;
            shapes.set(opts.objectName, el);
          }
          slide.addShape(pptx.ShapeType[el.shape || 'rect'], opts);
        } else if (el.kind === 'bullet') {
          slide.addShape(pptx.ShapeType.ellipse, {
            objectName: 'ml-bullet-dot', x, y, w, h, line: { type: 'none' },
            fill: { color: rgbaToHexAndAlpha(el.fill).hex || '3578F4' },
          });
        } else if (el.kind === 'box') {
          const fill = rgbaToHexAndAlpha(el.bgColor);
          const border = rgbaToHexAndAlpha(el.borderColor);
          const shapeOpts = { x, y, w, h };
          if (fill.hex && fill.alpha > 0.01) {
            shapeOpts.fill = {
              color: fill.hex,
              transparency: Math.round((1 - fill.alpha) * 100),
            };
          } else {
            shapeOpts.fill = { type: 'none' };
          }
          if (el.borderWidthPx > 0 && border.hex && border.alpha > 0.01) {
            shapeOpts.line = {
              color: border.hex,
              pt: Math.max(0.5, el.borderWidthPx * PX_TO_PT),
              transparency: Math.round((1 - border.alpha) * 100),
            };
          } else {
            shapeOpts.line = { type: 'none' };
          }
          if (el.hasShadow) {
            shapeOpts.shadow = {
              type: 'outer',
              blur: 6,
              offset: 2,
              angle: 45,
              color: '000000',
              opacity: 0.08,
            };
          }
          if (el.radiusPx >= 2) {
            shapeOpts.rectRadius = Math.min(0.35, (el.radiusPx * PX_TO_IN) / Math.min(w, h));
            slide.addShape(pptx.ShapeType.roundRect, shapeOpts);
          } else {
            slide.addShape(pptx.ShapeType.rect, shapeOpts);
          }
        } else if (el.kind === 'image' || el.kind === 'bg_image') {
          const dataUri = el.data ?? capturedImages.get(el.captureId);
          if (dataUri) {
            slide.addImage({ data: dataUri, objectName: el.name, x, y, w, h });
          }
        } else if (el.kind === 'chart') {
          const color = rgbaToHexAndAlpha(el.color).hex || '042765';
          slide.addChart(...nativeChart(el.spec, pptx, { x, y, w, h, color }, el.dark));
        } else if (el.kind === 'table') {
          if (!el.rows || el.rows.length === 0) continue;
          const pptxRows = el.rows.map((row) =>
            row.map((cell) => {
              const fill = rgbaToHexAndAlpha(cell.bgColor);
              const fg = rgbaToHexAndAlpha(cell.color);
              const brd = rgbaToHexAndAlpha(cell.borderColor);
              const cellFontPt = Math.max(7, Math.round(cell.fontSizePx * PX_TO_PT * 100) / 100);
              const opts = {
                fontFace: normalizeFontFace(cell.fontFamily),
                fontSize: cellFontPt,
                bold: Boolean(cell.bold),
                color: fg.hex || '1E293B',
                align: mapAlign(cell.align),
                valign: 'middle',
                margin: [2, 5, 2, 5],
                border: {
                  type: 'solid',
                  pt: 0.5,
                  color: brd.hex || 'E2E8F0',
                },
              };
              if (fill.hex && fill.alpha > 0.02) {
                opts.fill = { color: fill.hex };
              }
              if (cell.colSpan > 1) opts.colspan = cell.colSpan;
              if (cell.rowSpan > 1) opts.rowspan = cell.rowSpan;
              return { text: cell.text, options: opts };
            })
          );
          const colW = el.colWidthsPx.length
            ? el.colWidthsPx.map((cw) => Math.max(0.35, cw * PX_TO_IN))
            : undefined;
          const rowH =
            Array.isArray(el.rowHeightsPx) && el.rowHeightsPx.length === pptxRows.length
              ? el.rowHeightsPx.map((rh) => Math.max(0.18, rh * PX_TO_IN))
              : undefined;
          slide.addTable(pptxRows, {
            x,
            y,
            w,
            h: Math.max(0.25, h),
            colW,
            rowH,
            autoPage: false,
          });
        } else if (el.kind === 'text') {
          const textRuns = [];
          for (let ri = 0; ri < el.runs.length; ri++) {
            const rn = el.runs[ri];
            if (rn.breakLine) {
              if (textRuns.length > 0) {
                textRuns[textRuns.length - 1].options.breakLine = true;
              }
              continue;
            }
            if (!rn.text) continue;
            const fg = rgbaToHexAndAlpha(rn.color);
            const runFontPt = Math.max(6.5, Math.round(rn.fontSizePx * PX_TO_PT * 100) / 100);
            textRuns.push({
              text: rn.text,
              options: {
                fontFace: normalizeFontFace(rn.fontFamily),
                fontSize: runFontPt,
                bold: Boolean(rn.bold),
                italic: Boolean(rn.italic),
                color: fg.hex || '1E293B',
              },
            });
          }
          if (textRuns.length === 0) continue;
          // Exact point lineSpacing (<a:spcPts>) matches Chromium CSS line-height within +-3%
          // in both LibreOffice Impress and PowerPoint (avoiding Noto CJK 1.45x multiplier bloat).
          const basePx = el.runs[0]?.fontSizePx || 15;
          const basePt = Math.max(6.5, basePx * PX_TO_PT);
          const isSingleLine = el.h < basePx * 1.9;
          const wPad = basePx <= 13 ? (isSingleLine ? 0.16 : 0.06) : (isSingleLine ? 0.24 : 0.10);
          const safeW = Math.min(SLIDE_W_IN - x - 0.04, w + wPad);
          const safeH = Math.min(SLIDE_H_IN - y, h + 0.08);
          const exactLineSpcPt = Math.max(
            Math.round(basePt * 1.05 * 10) / 10,
            Math.round(basePt * (el.lineMultiple || 1.25) * 0.96 * 10) / 10
          );
          slide.addText(textRuns, {
            x,
            y,
            w: safeW,
            h: safeH,
            align: mapAlign(el.align),
            valign: el.valign || 'top',
            margin: 0,
            paraSpaceBefore: 0,
            paraSpaceAfter: 0,
            wrap: true,
            lineSpacing: exactLineSpcPt,
          });
        }
      }
    }

    await writePresentation(pptx, outputPptx, paths);
    const stat = fs.statSync(outputPptx);
    const slideReports = extracted.map((s) => s.qaMeta);
    const tableSlides = slideReports.filter((r) => r.table_count > 0).length;
    const deckWarnings = [];
    if (tableSlides > 3) {
      deckWarnings.push(`Too many table slides (${tableSlides}/${extracted.length}); keep tables <= 3 and use cards/charts/Harvey scorecards for variety.`);
    }
    const qaReport = {
      output_pptx: outputPptx,
      size_bytes: stat.size,
      total_slides: extracted.length,
      overall_pass: allIssues.length === 0,
      hard_issue_count: allIssues.length,
      table_slide_count: tableSlides,
      deck_warnings: deckWarnings,
      logic_audit: logicAudit,
      slides: slideReports,
    };

    console.log(
      `HTML2PPTX_PRO_OK slides=${extracted.length} output=${outputPptx} size_bytes=${stat.size} qa_issues=${allIssues.length} table_slides=${tableSlides}`
    );

    if (qaOut) {
      const qaDir = /\.(jpe?g|png)$/i.test(qaOut)
        ? path.dirname(qaOut)
        : qaOut;
      fs.mkdirSync(qaDir, { recursive: true });
      const reportPath = path.join(qaDir, 'qa_report.json');
      fs.writeFileSync(reportPath, JSON.stringify(qaReport, null, 2), 'utf8');
      console.log(`QA_REPORT_JSON=${reportPath}`);

      const qaScript = path.resolve(__dirname, 'render_pptx_qa.py');
      const res = spawnSync(process.platform === 'win32' ? 'python' : 'python3', [qaScript, outputPptx, qaOut], {
        stdio: 'inherit',
        timeout: 180000,
      });
      if (res.status !== 0) {
        qaReport.overall_pass = false;
        qaReport.render_error = res.error?.message || `Visual QA render exited with status ${res.status}`;
        fs.writeFileSync(reportPath, JSON.stringify(qaReport, null, 2), 'utf8');
        console.error('[html2pptx_pro]', qaReport.render_error);
        process.exitCode = res.status || 4;
      }
    }
  } finally {
    await browser.close();
  }
}

main().catch((err) => {
  console.error('[html2pptx_pro] Fatal error:', err);
  process.exit(1);
});
