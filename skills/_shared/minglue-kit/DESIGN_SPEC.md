# Minglue 2026 & Octo Dual-Engine PPT Design System & API Contract (v3.0)

> Frozen by Lead (Antigravity). Workers A, B, and C must implement strictly against this contract so all modules compose cleanly without interface drift.

## 1. Visual Craft & Brand Fidelity (Minglue 2026 × Gemini Frontend Design)

1. **Unified Physical Canvas**: `1280 × 720 px` = PowerPoint `LAYOUT_WIDE` (`13.333 × 7.500 in`, `1px = 0.75pt` at 96 DPI).
2. **Explicit Per-Slide Brand Chrome (No `#deck::before/::after` hacks!)**:
   - Every `<section class="slide">` renders its own explicit `<div class="ml-chrome">` containing:
     - Top-right Minglue official wordmark `<img class="ml-logo">`:
       - Content slide: `width: 214px; height: 58px; top: 22px; right: 48px; object-fit: contain; object-position: right center;`
       - Chinese cover (`zh-*`): `width: 181px; height: 57px; top: 34px; right: 56px;`
       - English cover (`en-*`): `width: 231px; height: 56px; top: 34px; right: 56px;`
       - Tone selection ALWAYS uses `profile.wordmarkDark` (white logo) on dark slides/covers/sections/closings and `profile.wordmarkLight` (dark logo) on light slides — NEVER invisible white-on-white!
     - Bottom-left Octo/Yewen horizontal attribution `<img class="ml-credit">` (rendered whenever `spec.credit !== false` — default `true`!):
       - `left: 64px; bottom: 20px; width: 64px; height: 24.25px;`
       - Uses `attribution/yewen-horizontal-dark.svg` on dark slides and `attribution/yewen-horizontal.svg` on light slides.
     - Footer source (`left: 152px; right: 148px; bottom: 20px`, `12.5px`, allows clean 2-line wrap without ellipsis clipping) & page number (`right: 64px; bottom: 22px`, `12.5px`, tabular-nums).
   - Safe zones: Header right padding `236px` (clears `x=1016..1232, y=20..92`); Body content box `x: 64..1216 (1152px)`, `y: 120..644 (524px)`.
3. **Authentic Minglue 2026 Cover, Dark & Closing Artwork**:
   - `cover`:
     - `zh-light` / `en-light`: pure luminous Minglue Royal Blue (`cover-light-bg.png`, ZERO dark scrim!) + full-bleed `<img class="ml-cover-outline">` (`position: absolute; inset: 0; width: 1280px; height: 720px; opacity: 1; pointer-events: none;`) showing `cover-light-outline.svg` at 100% scale!
     - `zh-dark` / `en-dark`: `cover-dark-bg.png` + full-bleed `cover-dark-outline.svg` (`opacity: 1`).
     - Long title (> 18 CJK chars or > 48 Latin chars) automatically shifts from P01 style (`46px`) to P02 style (`38px`) with crisp line-height `1.22`.
     - Bottom hairline divider separates presenter/department/date metadata cleanly (NO decorative pill/capsule badges!).
   - `dark` content slides: `dark-bg.png` rendered directly without opaque gradient hiding it!
   - `closing`: uses cover background + full-bleed outline SVG + clean centered/left-aligned closing headline, supporting message, and optional custom `qrImagePath` (never bundles a hardcoded promo QR).
   - `executive-clean` profile: theme-agnostic consulting white canvas (`#FFFFFF` + `#F5F7FB` tint + `#0F2744` deep navy + `#0EA5E9` cyan accent) without Minglue wordmark (still keeps optional Yewen attribution unless `credit: false`).
4. **Anti-Clutter Craft Discipline (Gemini Frontend Design)**:
   - Start content slides directly with the bold Action Title `<h2 class="ml-title">` (`27px` / `20.25pt Bold`, `-0.02em` tracking). Do NOT render tracked-out `ALL CAPS` eyebrow kickers above titles (if legacy `kicker` is supplied in JSON, omit decorative uppercase styling or fold cleanly into quiet section navigation breadcrumb in footer/meta, never an uppercase pill).
   - ZERO decorative non-interactive capsule badges/chips above headings or inside cards (reserve pills ONLY for genuine semantic status/delta metrics like `+31.8% CAGR` or `YoY +12pp`).
   - Strict 3-size body scale (`--text-h2: 27px`, `--text-h3: 17px`, `--text-body: 14.5px` consistent across all paragraphs & bullets, `--text-meta: 12.5px` for sources/axis labels). Display exceptions: Cover `<h1>` (`46px`/`38px`), KPI big numbers (`42px`, `tabular-nums`), Section divider numbers (`120px`).
   - Replace heavy shadows and nested bordered boxes with clean architectural whitespace, `1px` structural hairlines (`#DCE3EE`), subtle tint surfaces (`#F7F9FC`), and sharp `2px–3px` Minglue blue accent rules.
   - Explicit CSS transitions (`transition: opacity 180ms ease-out, transform 180ms ease-out`, NEVER `transition: all`) + `@media (prefers-reduced-motion: reduce)`.
   - Native HTML/SVG bullet markers (explicit `<span class="ml-bullet-dot">` instead of `li::before`!) so `html2pptx_pro.mjs v2` exports crisp visible bullets on light and dark PPTX slides!

## 2. Shared Runtime & Asset Path Resolution

When embedded via `skills/builtin.go`, every skill directory contains `shared/` (copied from `skills/_shared/minglue-kit/`):
- In dev repo: `skills/_shared/minglue-kit/scripts/*.mjs` resolves assets at `../assets`
- Inside materialized skill: `$OCTO_SKILL_DIR/shared/scripts/*.mjs` resolves assets at `../assets`
- Both `skills/minglue-ppt/scripts/build.mjs` and `skills/executive-pptx/scripts/build.mjs` resolve shared modules by checking `../shared/scripts/...` first, then falling back to `../../_shared/minglue-kit/scripts/...` (so they work identically in the repo AND in sandboxed builtin installs!).

## 3. Unified Declarative JSON Spec (`deck.json`)

```json
{
  "title": "演示文稿标题",
  "profile": "zh-light | zh-dark | en-light | en-dark | executive-clean",
  "credit": true,
  "reveal": false,
  "slides": [
    {
      "id": "unique-kebab-id",
      "layout": "cover | toc | section | summary_cta | closing | kpi_hero | kpi_rings | chart_focus | dual_chart | quadrant | funnel_process | table_clean | architecture | process_chevron | ecosystem_hub | pyramid | org_tree | timeline | pillars | scorecard | comparison | device_showcase | split_visual | case_study | raw",
      "tone": "light | dark (optional override)",
      "title": "带观点的结论句 (Action Title)",
      "subtitle": "可选精炼副标题",
      "source": "资料来源与统计口径",
      "notes": "可选演讲者备注"
    }
  ]
}
```

### Required Exported Module Contracts (`skills/_shared/minglue-kit/scripts/`)

1. **`schema.mjs`**:
   - `export const LAYOUTS = [...]` (all 25 layout IDs)
   - `export const CHART_TYPES = [...]` (all 16+ chart types)
   - `export const PROFILES = ['zh-light', 'zh-dark', 'en-light', 'en-dark', 'executive-clean']`
   - `export function normalizeSpec(rawSpec) -> { spec, warnings, errors }`
     - Auto-fills missing `id`, folds `headline` into `title` when `title` omitted on `summary_cta`, validates layout/chart types, blocks leaked `res://`, `resource://`, `sandbox:/workspace/` in text fields!
2. **`charts-svg.mjs`**:
   - `export const PALETTES` (`light`, `dark`, `clean`)
   - `export function renderChart(chartSpec, tone, profileId) -> string` (inline SVG or HTML)
   - Supports ALL 16+ types: `bar`, `stacked_bar`, `hbar`, `diverging_bar`, `lollipop`, `line`, `area`, `combo`, `waterfall`, `donut`, `rose`, `quadrant`, `radar`, `funnel`, `heatmap`, `ring_gauge`, `value_chain`, `harvey`.
   - Deterministic anti-collision:
     - `combo`: separates bar vertical band `[0%, 60%]` and line vertical band `[65%, 92%]` so bar top labels and line percentage labels NEVER overlap!
     - `quadrant`: computes 4-direction label placement (`bottom`, `left`, `right`, `top`) avoiding quadrant corner labels, sibling bubbles, and SVG bounds!
     - `bar` / `hbar` / `stacked_bar` / `diverging_bar`: dynamic left margin & label wrapping so Chinese labels never clip or collide.
3. **`layouts.mjs`**:
   - `export function icon(name) -> string` (resolves 60 Minglue SVGs first, then 30 Lucide SVGs from `lucide-icons.json`, supports `lucide:<name>` prefix)
   - `export function kbImage(absPath) -> string` (validates magic bytes PNG/JPEG/GIF/WebP, rejects symlinks/traversal/`>12MiB`, respects `WEKNORA_SESSION_INPUT_DIR` when set)
   - `export function getBrandAssets(profileId) -> { ... }` (loads & SHA-256 checks `assets/checksums.json`)
   - `export function renderSlidesDocument(spec, { mode: 'html' | 'pptx' }) -> { css, slidesHtml, profile, slideIds, warnings }`
     - Applies automatic density balancing (`data-density="compact|normal|spacious"` + auto bottom insight/kpi scaling so `kpi_hero`, `pillars`, `comparison`, `scorecard`, `summary_cta` NEVER leave >35% dead whitespace!).
     - In `mode: 'pptx'`: all slides are rendered visible (`display: flex`) sequentially with `data-pptx-chart` preserved when `chart.editableChart === true`, ready for `html2pptx_pro.mjs v2`!
4. **`qa-core.mjs`**:
   - `export function findBrowser() -> { path, isHeadlessShell } | null`
     - Scans `/opt/pw-browsers`, `PLAYWRIGHT_BROWSERS_PATH`, `CHROME_PATH`, system Chrome/Chromium/Edge; prefers `chromium_headless_shell` / `headless_shell`!
   - `export async function launchPage() -> { browser, page, close }` (uses Playwright `chromium.launch({ headless: true })` from `/opt/pro-pptx-runtime` or `NODE_PATH` first; clean CDP fallback with `.on('error')` on ALL pipes so `ECONNRESET` never crashes Node!)
   - `export async function runHtmlQA(htmlPath, outDir, slideIds, opts) -> report`
     - Checks **3 viewports**: `1280×720` (desktop full), `760×900` (Octo side drawer — verifies scaled `#deck` fits within `760px` with zero horizontal clip & zero console `SecurityError`!), `390×844` (mobile).
     - Checks per-slide DOM overflow, card clipping, **SVG text/label bounding-box pairwise collision**, **bottom dead-whitespace ratio** (`> 38%` warns), `.ml-source` truncation, and **per-slide Minglue logo + Yewen credit visibility & tone match**!
     - Generates **2×2 high-res JPEG contact sheets (`720×405 px` per slide)** (`qa_sheet_1.jpg`, `qa_sheet_2.jpg`, ...) + `qa_report.json`!
   - `export async function stitchContactSheets(pngPaths, labels, outDir, { cols: 2, tileW: 720, tileH: 405 }) -> string[]` (reusable by BOTH HTML QA and LibreOffice PPTX QA!).

## 4. HTML Player Contract (`skills/minglue-ppt/scripts/player.mjs`)

- **Fixed centered viewport scaling** (never shrinks inside Flexbox!):
  ```css
  #stage { position: fixed; inset: 0; overflow: hidden; background: #0B1220; }
  #deck {
    position: fixed; left: 50%; top: 50%;
    width: 1280px; height: 720px;
    transform: translate(-50%, -50%) scale(var(--deck-scale, 1));
    transform-origin: center center;
    overflow: hidden;
  }
  ```
- Computes `scale = Math.min(vw / 1280, vh / 720)` from `window.visualViewport ?? window`, updates on `resize`, `visualViewport.resize`, `fullscreenchange`, and sets `document.documentElement.dataset.deckViewportFit = 'true'`.
- Wraps `history.replaceState` in `try { ... } catch {}` (sandboxed `iframe` safe!).
- Guards fullscreen button with `if (!document.fullscreenEnabled) btnFs.hidden = true;` and `.catch(() => {})`.
- Supports keyboard (`←`/`→`/`Space`/`Home`/`End`/`PageUp`/`PageDown`), touch swipe, wheel debounce, `G` thumbnail overview grid, `N` speaker notes drawer, optional `reveal` step-by-step item disclosure, and `@media print` (every slide renders full `1280×720` with its own Minglue + Yewen brand chrome!).
