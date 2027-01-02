---
name: executive-pptx
version: 2.0.0
description: 一份 JSON 生成原生可编辑宽屏 PowerPoint，默认明略 2026，支持中性咨询主题、Excel 图表、知识库截图、演讲备注与 LibreOffice 拼图质检。
---

# 原生 PowerPoint 汇报

只写 `/workspace/deck.json`，替换占位文件名后执行一次命令。默认明略 2026 `zh-light`，无品牌咨询报告选 `executive-clean`。

```bash
node "$OCTO_SKILL_DIR/scripts/build.mjs" /workspace/deck.json --out /workspace/output/<名>.pptx --qa /workspace/qa
```

## 8–12 步交付，质检最多 2 轮

1. 确认受众、主题、决策点和交付语言。禁止写入保留目录 `/workspace/tmp/`，禁止 `node -v` 等环境探测、试跑工具、读取脚本或写 JS 导入样板。
2. 按需并行 `search_knowledge` 检索论据和 `asset_type="image"` 素材，核对数据来源、时间、单位、分母和推算范围。
3. 选清晰截图，以原始句柄并行调用 `read_file(path=原句柄, detail="brief")`，取返回的本地路径。模糊图表按核实的 OCR 数据重绘，正文禁写资源句柄。
4. 先立纲，每页标题写一句有证据的判断。结论、证据、行动逐层展开，避免连续同版和密集表格。备注写 `notes`，随文件交付。
5. 确定哪些图需在 Excel 改数，在对应 **chart 对象内** 加 `"editableChart":true`。适用于 bar、hbar、stacked_bar、diverging_bar、line、area、combo、donut、radar，使用下表 L/S 格式。其余内置图用可编辑形状和文字。截图、标识和背景为图片对象。
6. 一次 `write_sandbox_file` 写完纯 JSON，运行上方命令。编译器自动生成 `/workspace/deck_compiled.html`，勿手动写入或交付它。
7. 确认命令成功、`/workspace/qa/qa_report.json` 的 `overall_pass` 为 true，检查 `deck_warnings` 与逐页 `warnings`。报告不能代替真实渲染。
8. 并行 `read_file` 查看已生成的 `qa_sheet_1.jpg`、`qa_sheet_2.jpg` 等 LibreOffice 拼图（每张 2×2，每格宽 720px）。检查双标、字号、图例、项目符号、表格换行。必要时看 `/workspace/qa/qa_sheet_pages/slide_01.jpg`。
9. 集中修正 JSON，最多重跑一次命令和复查，共不超过 2 轮 QA。禁止额外手动切图。
10. 仅交付 output 内的最终 PPTX，简述结论、数据口径和未验项。渲染失败或无法看图须明确说明。

```json
{"title":"转化复盘","slides":[
  {"layout":"cover","title":"转化复盘","department":"运营组"},
  {"layout":"chart_focus","title":"试点期成交量增加六单","chart":{"type":"bar","editableChart":true,"labels":["基期","试点期"],"data":[12,18],"unit":"单"},"source":"示例数据","notes":"两期天数相同。"},
  {"layout":"closing","title":"下一步核对毛利贡献","message":"按渠道复算成本"}
]}
```

## JSON 速查

根字段为 `title`、`profile`、`credit`、非空数组 `slides`。每页写 `layout` 和 `title`，可加 `id`（唯一短英文串，缺省自动生成）、`subtitle`、`tone`（`light` 或 `dark`）、`source`、`notes`。
`profile` 默认 `zh-light` 明略 2026 中文浅色，另有 `zh-dark` 中文深色、`en-light` 英文浅色、`en-dark` 英文深色、`executive-clean` 中性咨询白底（无明略字标）。
**`credit` 默认 true，左下保留业问署名。仅用户明确要求隐藏业问署名时才可设置 `"credit":false`，中性主题也遵守。**

### 24 个版式与自定义入口

下表用 `T` 表示文字，`D` 表示 `{"title":"要点","description":"依据","bullets":["细节"]}`，`C` 是可再带 `icon,value,unit` 的 D，`K` 是可带 `value,unit,delta` 的 D，`图` 见下表。方括号代表数组。可省略无内容的可选字段，多数内容页可加 `insight` 一句结论。

| layout | 页面字段 |
|---|---|
| cover | presenter、department、date、subtitle |
| toc | sections:[D] |
| section | number、subtitle |
| summary_cta | title（兼容 headline）、actions:[C]、cta |
| closing | message、qrImagePath（仅用户提供时） |
| kpi_hero | kpis:[K]、chart:图 |
| kpi_rings | kpis:[{title,value,max,unit,delta}]，value 为数值，max 默认 100 |
| chart_focus | chart:图、insightTitle、bullets:[T] |
| dual_chart | charts:[图,图] |
| quadrant | chart:象限图、bullets:[T] |
| funnel_process | chart:漏斗图、bullets:[T] |
| table_clean | headers:[T]、rows:[[T]]，行列对齐 |
| architecture | layers:[{title,items:[D]}] |
| process_chevron | steps:[D] |
| ecosystem_hub | center:D、nodes:[D] |
| pyramid | levels:[D]，自上而下 |
| org_tree | root:{title}、children:[{title,description,children:[T]}] |
| timeline | milestones:[{date,title,description}] |
| pillars | items:[C] |
| scorecard | rows:[{title,value,status,description}] |
| comparison | left:C、right:C |
| device_showcase | screenshotPath、alt、heading、body、bullets:[T] |
| split_visual | imagePath 或 chart、alt、heading、body、bullets:[T] |
| case_study | challenge:[T]、solution:[T]、result:[T] |
| raw | html，仅可信离线正文片段，禁脚本和外链 |

### 18 种图表

图对象写 `type`，可加 `title`、`unit`。下表 `L` 为 `labels:["甲","乙"],data:[12,18]`，`S` 为 `labels:["甲","乙"],series:[{"name":"系列","values":[12,18]}]`。列数、顺序和单位必须一致，数字不带单位。

| type | 图对象字段 |
|---|---|
| bar / hbar / lollipop | L，依次为柱、横条、棒棒糖 |
| diverging_bar | L，data 用正负数 |
| stacked_bar | S，每个系列一个对象 |
| line / area | L 或 S |
| combo | L 加 line:[5,8]，折线为百分数 |
| waterfall | data:[{"name":"期初","value":10,"total":true},{"name":"变化","value":-2},{"name":"期末","value":8,"total":true}] |
| donut / rose | L，非负数，donut 可加 centerLabel |
| quadrant | points:[{name,x,y,size}]、xLabel、yLabel、quadrants:[左上,右上,左下,右下]，坐标可设 xMin、xMax、yMin、yMax |
| radar | L 或 S，可加 max |
| funnel | L，按转化顺序 |
| heatmap / harvey | columns:["甲","乙"]、data:[{"name":"维度","values":[2,4]}]、max，四档评分设 4 |
| ring_gauge | value、max、label、unit |
| value_chain | data:[{"name":"环节","value":12}]，value 可省略 |

卡片 `icon` 优先用明略图标 `ai-chip`、`ai-head`、`robot`、`database`、`cloud-circuit`、`layers`、`cube`、`network-mesh`、`target`、`users`、`user-network`、`shield`、`search`、`monitor`、`globe`、`document`、`hand-bulb`。可用 `lucide:trending-up` 指定备用图标。
截图保留原比例，`device_showcase` 做设备框，`split_visual` 做图文对照。把 `read_file` 返回的绝对路径如 `/workspace/input/kb/0012.png` 填入相应 Path 字段，渲染器自动调用 `kbImage`。限输入目录真实 PNG/JPEG/GIF/WebP，单图 ≤12 MiB，禁符号链接、路径回退和内部句柄。

## 兼容已有原始 HTML

仅在用户提供原稿或版式无法表达时用旧入口。每页 `<section class="slide">` 固定 1280×720px，映射宽屏 13.333×7.5 英寸，27px 标题对应 20.25pt。保留 `<aside class="notes">`、`<i data-icon="ai-chip">`、`data-echarts`（图片）及 `data-pptx-chart`（原生图表）。示例为 `<div style="width:640px;height:330px" data-pptx-chart='{"type":"bar","data":[{"name":"量","labels":["甲","乙"],"values":[3,5]}]}'></div>`。
```bash
node "$OCTO_SKILL_DIR/scripts/html2pptx_pro.mjs" /workspace/deck.html /workspace/output/<名>.pptx --qa /workspace/qa
```
