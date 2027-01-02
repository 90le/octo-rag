# Minglue 2026 & Octo Dual-Engine PPT Design System & API Contract (v4.0)

> Frozen by Lead (Antigravity). Workers 1 and 2 must implement strictly against this contract so the shared visual/logic kernel, HTML5 interactive player, and native PPTX exporter compose seamlessly with zero interface drift.

## 1. Visual Art Direction & Density Rhythm (Minglue 2026 × Editorial Bento Craft)

1. **Unified Physical Canvas**: `1280 × 720 px` = PowerPoint `LAYOUT_WIDE` (`13.333 × 7.500 in`, `1px = 0.75pt` at 96 DPI).
2. **Three Deliberate Information Density Registers (`slide.density`: `impact` | `balanced` | `dense`)**:
   - **`impact`** (Breathing / Hero / Visual Punch, ~30–100 chars):
     - Used for `cover`, `section`, `closing`, `thesis_hero`, full-bleed `magazine_split`, or high-impact visual showcases.
     - Monumental scale (`h1: 46px/38px`, `thesis: 34–42px`, hero stat `64–84px`), clean negative space or full-bleed visual/photo.
   - **`balanced`** (Default Executive Slide, ~150–320 chars):
     - Header `top: 30px`, `h2: 26px` (`-0.02em`), body box `left: 64px, top: 116px, width: 1152px, height: 528px`.
     - Body copy `14.5px`, subheadings `17px`, metadata `12.5px`, grid gap `20px`, card pad `20px`.
   - **`dense`** (War-Room / Consulting One-Pager, ~350–680 chars):
     - Compact header `top: 22px`, `h2: 23px` (single line or crisp 2 lines), subtitle `13px`, body box expanded to **`left: 56px, top: 94px, width: 1168px, height: 560px`** (extra vertical height & tighter 56px margins while still clearing top-right logo and bottom footer cleanly!).
     - Body copy `12.5px` (`line-height: 1.45`), card/zone heading `14.5px`, table cells `12px`, metadata `11.5px`, grid gap `12px`, card pad `13px 15px`.
     - Never clips or overflows inside any zone; designed so McKinsey/Minglue high-density analytical pages feel taut, structured, and executive rather than cramped or sparse!
3. **Explicit Per-Slide Brand Chrome (Preserved 100% from v3.0)**:
   - Every `<section class="slide">` renders its own `<div class="ml-chrome">` with:
     - Top-right Minglue official wordmark `<img class="ml-logo">` (`214×58px` content, `181×57px` ZH cover, `231×56px` EN cover; tone-matched `wordmarkDark` on dark surfaces, `wordmarkLight` on light surfaces; omitted only on `executive-clean`).
     - Bottom-left Octo/Yewen horizontal attribution `<img class="ml-credit">` (`left: 64px` or `56px` on dense, `bottom: 18px`, `64×24.25px`, default `credit: true`, tone-matched).
     - Footer `.ml-source` (`left: 148px; right: 136px; bottom: 16px`, 2-line safe wrap) and `.ml-page` (`right: 56px; bottom: 20px`).
   - Safe zone note for `dense`: `.ml-header` right offset stays `236px` (clears top-right `ml-logo`); `.ml-body` top starts at `94px` only when `subtitle` is absent, or `108px` when `subtitle` is present so header NEVER collides with body!
4. **Anti-Clutter & Executive Polish**:
   - Start content slides directly with bold Action Title `<h2 class="ml-title">` (zero ALL-CAPS eyebrow kickers, zero decorative non-interactive pills above titles).
   - Reserve small semantic pills ONLY for genuine quantitative deltas/status (`+29.8%`, `高优先`, `已完成`) inside KPIs, charts, or matrix cells.
   - Explicit transitions only (`transition: opacity 180ms ease-out, transform 180ms ease-out`), never `transition: all`.
   - Explicit `<span class="ml-bullet-dot">` bullets so PPTX exports visible native vector bullets on light and dark slides.
   - Optional unified bottom takeaway band (`slide.soWhat` — string or `{ title, description }`) rendered as a sleek `.ml-sowhat` strip pinned to the bottom of `.ml-body` (deep Minglue navy left accent + subtle blue tint, bold lead phrase + crisp action sentence).

## 2. Composable `12 × 6` Bento Grid Engine (`layout: "bento"`)

Each `bento` slide defines `zones: [...]` mapped onto a 12-column × 6-row CSS Grid inside `.ml-body`:
```json
{
  "layout": "bento",
  "density": "dense",
  "title": "Action Title",
  "zones": [
    {
      "col": [1, 7],
      "row": [1, 4],
      "surface": "plain | tint | navy | accent | outline | bleed",
      "kind": "kpi_strip | chart | image | image_slot | table | thesis_list | callout | quote | diagram | logo_wall",
      "title": "Optional zone heading"
    }
  ],
  "soWhat": "Optional bottom takeaway strip"
}
```
- `col`: `[startCol (1..12), spanCols (1..12)]` (also accept shorthand `colSpan` when auto-flowing, default `[1, 12]`).
- `row`: `[startRow (1..6), spanRows (1..6)]` (also accept shorthand `rowSpan`).
- `surface`:
  - `plain`: transparent background, clean whitespace.
  - `tint` (default for content zones): `#F7F9FC` (dark: `rgba(255,255,255,0.07)`) with subtle top hairline or `1px solid var(--rule)`.
  - `navy`: deep Minglue navy `#042765` with white text (`--ink: #fff; --body: #E8F1FF; --muted: #B8D2F8; --accent: #80C7FF`).
  - `accent`: Minglue royal blue `#1E5096` with white text.
  - `outline`: white/transparent card with crisp `1px solid var(--rule)` border.
  - `bleed`: zero padding, edge-to-edge image or `image_slot`.
- **10 Zone `kind` Primitives**:
  1. `kpi_strip`: horizontal strip of 2–5 compact KPI cells (`label/title`, `value`, `unit`, `delta`, optional `progress` 0..100 mini-bar, optional `sparkline: [n...]`).
  2. `chart`: renders `renderChart({ ...zone.chart, width: estW, height: estH }, zoneTone, profileId)` where `estW = Math.round(colSpan * 94)` and `estH = Math.round(rowSpan * 84)` so every Bento chart fills its exact cell aspect ratio! Preserves `data-pptx-chart` when `editableChart: true`.
  3. `image`: renders `kbImage(zone.imagePath || zone.path)` with `fit: "cover" | "contain"` (default `cover` for photos, `contain` for screenshots), optional `caption` overlay bar, optional `frame: "device" | "browser" | "plain"`.
  4. `image_slot`: renders `.ml-image-slot` (see §3).
  5. `table`: renders compact executive table (`headers`, `rows`, supports cell objects `{ text, status: "good"|"warn"|"bad"|"neutral", bar: 0..100, harvey: 0..4, bold: true }`, optional `highlightRow` / `highlightCol`).
  6. `thesis_list`: numbered or icon-led dense evidence items (`items: [{ icon, title, detail/description, tag, metric }]`, supports `columns: 1 | 2`).
  7. `callout`: high-impact focal block (`value`, `unit`, `title`, `description`, `delta`, `bullets`) — ideal with `surface: "navy"` or `"accent"`.
  8. `quote`: editorial customer/executive quote (`quote/text`, `author`, `role`, optional `avatarPath` or `imageSlot`).
  9. `diagram`: compact visual flow/steps/layers (`variant: "flow" | "layers" | "hub"`, `items`).
  10. `logo_wall`: clean grid of partner/client logos (`items: [{ name, imagePath?, subtitle? }]`, `columns: 3..6`).

## 3. First-Class Editorial Image Slot (`imageSlot` / `kind: "image_slot"`)

Used anywhere an intentional visual/photo/product/team slot belongs when no real image is available yet:
```json
{
  "subject": "秒针全域归因大屏实景图",
  "guidance": "建议置入 16:9 横版产品看板或现场实拍图",
  "ratio": "16:9",
  "category": "photo | product-ui | team | logo-wall | diagram | scene"
}
```
- **DOM Structure (Shared between HTML5 & PPTX)**:
  ```html
  <div class="ml-image-slot" data-image-slot="true" data-slot-ratio="16:9" data-slot-category="product-ui" data-slot-subject="...">
    <span class="ml-slot-corner ml-sc-tl"></span>
    <span class="ml-slot-corner ml-sc-tr"></span>
    <span class="ml-slot-corner ml-sc-bl"></span>
    <span class="ml-slot-corner ml-sc-br"></span>
    <div class="ml-slot-inner">
      <div class="ml-slot-icon" data-icon="monitor">...svg...</div>
      <strong class="ml-slot-subject">秒针全域归因大屏实景图</strong>
      <p class="ml-slot-guidance">建议置入 16:9 横版产品看板或现场实拍图</p>
    </div>
    <span class="ml-slot-badge">配图位 · 16:9</span>
  </div>
  ```
- **HTML5 Interactive Preview (`player.mjs`)**:
  - In interactive view (not `?deck-capture=1`), clicking or drag-dropping a local image file onto `.ml-image-slot` reads it via `FileReader.readAsDataURL` (100% offline, CSP `img-src data: blob:` safe!) and displays it in place (`object-fit: cover`) with a subtle hover `"还原配图位"` button!
- **Native PPTX Export (`html2pptx_pro.mjs`)**:
  - Recognizes `.ml-image-slot` as a dedicated native PowerPoint placeholder frame:
    - Outer rounded/rect dashed shape (`objectName: "ml-image-slot-<idx>"`, subtle brand tint fill, dashed `#3578F4`/`#94A3B8` border, 1.25pt).
    - Editable centered text box with `[配图位 · <ratio>] <subject>\n<guidance>` so PowerPoint/WPS users can replace or overlay their own photo with pixel-exact framing!

## 4. Safe Local Image Paths (`kbImage`)

`kbImage(absPath)` continues rejecting traversal (`..`), symlinks, non-files, `>12 MiB`, and invalid magic bytes (only PNG/JPEG/GIF/WebP).
When `WEKNORA_SESSION_INPUT_DIR` is set, `kbImage` permits paths inside:
- `WEKNORA_SESSION_INPUT_DIR` (e.g., `/workspace/input/...` — KB images returned by `read_file`), AND
- `WEKNORA_SESSION_ASSETS_DIR` (if set, or sibling `<dirname(WEKNORA_SESSION_INPUT_DIR)>/assets` when input dir ends with `input` — i.e., `/workspace/assets/...` for optional AI-generated visuals created in the session).

## 5. Complete Layout Catalog (34 Layouts: 25 v3.0 Upgraded + 9 v4.0 Flagship)

All 25 v3.0 layouts remain 100% backward-compatible, with major visual upgrades on key layouts:
- **`cover`** (upgraded): supports `variant: "minglue-classic"` (default official luminous blue + full-bleed M3 outline), `"split-photo"` (left 58% Minglue blue typography + right 42% full-bleed `imagePath` or `imageSlot` with subtle architectural edge), `"editorial-bold"`.
- **`toc`** (upgraded): left 34% deep Minglue navy narrative anchor (`objective` / `summary` + chapter count) + right 66% structured numbered agenda with hairlines & keyword tags (no empty white desert!).
- **`section`** (upgraded): supports `variant: "minglue-dark"` (giant number + optional `previewItems` agenda strip) and `"split-visual"` (left typography + right full-height `imagePath` or `imageSlot`).
- **`architecture`** (upgraded): supports optional `sidePillars: [{ title, items, side: "right"|"left" }]` vertical cross-cutting governance/security bars spanning all layers + crisp dark-navy layer role badges + subtle flow chevrons between layers!
- **`ecosystem_hub`** (upgraded): renders full-canvas `<svg class="ml-hub-links">` radial connectors with node endpoint dots connecting center to every spoke + concentric radar rings around center + optional spoke icons!
- **`pillars` / `summary_cta`** (upgraded): supports `featuredIndex` (or `item.featured: true`) to render a high-contrast deep-blue primary card alongside crisp tinted sibling cards, tight icon+title headers, structured bullets, and optional bottom metric foot!
- **`device_showcase`** (upgraded): supports desktop browser/laptop mockup + optional `mobileScreenshotPath` / `mobileImageSlot` phone mockup side-by-side!
- **9 NEW v4.0 Flagship Layouts**:
  1. `bento` — 12×6 freeform multi-zone Bento grid (all 10 primitives + `soWhat`)
  2. `magazine_split` — asymmetric 56/44 editorial split with full-bleed `imagePath`/`imageSlot` (left or right via `imageSide: "left"|"right"`) + hero stat + narrative/bullets + optional `quote`
  3. `case_showcase` — top 3–4 ROI metric strip + left product/scene `imagePath`/`imageSlot` + right structured Challenge/Solution/Result cards
  4. `executive_dashboard` — high-density war-room one-pager: top `kpis` strip (with mini-bars/sparklines) + left primary annotated `chart` + right `table` or `items` + bottom `soWhat`
  5. `dense_matrix` — dense executive comparison/capability matrix with status dots, inline mini progress bars, Harvey balls, highlight column/row, and `soWhat`
  6. `thesis_hero` — high-impact breathing slide (`density: "impact"`): big thesis claim + optional single monumental metric (`heroStat: { value, unit, label }`) + optional side/background `imagePath`/`imageSlot`
  7. `logo_proof` — client/partner logo wall (`logos: [{ name, imagePath?, sector? }]`) + 1–2 executive testimonials/stats
  8. `visual_gallery` — 2/3/4-frame asymmetric visual showcase (`frames: [{ imagePath?, imageSlot?, caption, tag? }]`) + bottom `soWhat`
  9. `roadmap_gantt` — true quarterly Gantt roadmap (`periods: [...]`, `lanes: [{ title, bars: [{ label, start, span, milestone?, owner?, status? }] }]`) + bottom `soWhat`

## 6. Chart Engine v2 (21 Chart Types + McKinsey Annotation Layer)

All 18 v3.0 chart types remain supported, PLUS 3 new types:
- **`bullet_bar`**: horizontal target/benchmark range bar + solid actual bar + target tick mark + right value & delta (`data: [{ name, value, target, max, delta }]`). Ideal replacement for repetitive 90%+ ring gauges!
- **`slope`**: crisp 2-period slopegraph comparing `startLabel` vs `endLabel` (`data: [{ name, start, end }]`, optional `highlight`, `unit`).
- **`gantt`**: SVG horizontal Gantt schedule (`periods`, `lanes` / `tasks: [{ name, start, end, group?, milestone? }]`).

Universal executive chart options (supported across cartesian/radial/quadrant charts):
- `highlight`: index or array of indices (e.g. `[3, 4]` or `0`) — highlights focal bars/points in vivid accent blue while softening non-focal series to cool slate `#CBD5E1` (dark: `#3B5482`).
- `benchmark`: `{ value, label }` — dashed reference line with crisp end label.
- `callout`: `{ from, to, label }` — McKinsey top growth bracket/arc connecting bar/point `from` to `to` with bold pill/label (auto-reserves top margin; zero overlap!).
- `width`, `height`: explicit viewBox hints (used automatically by `bento` zones!).
- `quadrant`: adds subtle top-right leader-quadrant tint wash (`fill-opacity=".06"`), dashed cross-quadrant grid, and outer halo ring on focal/largest bubble.
- Exported helper `renderSparkline(values, tone, w, h)` for compact inline KPI/table trendlines.

## 7. Programmatic Narrative & Rhythm Auditor (`logic-lint.mjs`)

Export `lintDeckLogic(spec) -> { score, deckType, rhythm, visualCoverage, issues, recommendations }`:
- `issues`: array of `{ slideId?, code, severity: "warn"|"info", message }`
  - `WEAK_ACTION_TITLE`: content slide title is a bare noun label (e.g. `背景`, `目录`, `架构`, `总结`, `数据分析`, `产品介绍`, `核心优势`, `Overview`, `Summary`, `Architecture`, or `<=5` CJK chars without verb/number/judgment).
  - `FLAT_DENSITY_RHYTHM`: deck >= 6 slides uses only one density across all content slides or has >= 4 consecutive identical-density slides.
  - `LAYOUT_STREAK`: >= 2 consecutive non-`bento` identical layouts.
  - `NO_VISUAL_IMAGERY`: deck >= 8 slides has zero `imagePath`/`screenshotPath` AND zero `imageSlot` (suggests adding KB photos or intentional `imageSlot`s on cover/case/product slides).
  - `MISSING_PROOF_FOOTER`: `dense` or chart-heavy slide missing both `soWhat`/`insight` and `source`.
  - `UNVARIED_CHARTS`: >= 4 charts across the deck all share the exact same single `type`.
- `rhythm`: array of `{ id, layout, density, role, hasVisual, hasChart }`.
- `visualCoverage`: `{ totalSlides, imageCount, imageSlotCount, chartCount, chartTypes, densityCounts }`.
- `score`: deterministic `0..100` quality indicator attached to `qa_report.json` under `logic_audit` (never blocks compilation on warnings so valid custom decks always render, while giving the LLM crystal-clear 1-pass polish guidance!).
