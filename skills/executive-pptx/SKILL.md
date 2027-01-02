---
name: executive-pptx
version: 3.0.0
description: 制作明略 2026 或中性咨询风格的原生可编辑宽屏 PowerPoint，支持 Bento 一页纸、配图框、Excel 图表、演讲备注与 LibreOffice 拼图质检。
---

# 原生可编辑 PowerPoint 汇报

用 6–10 轮交付，最多 2 轮 QA。先确认听众、汇报时长、语言及希望促成的决定，按以下五步写一份纯 JSON。

## 第一步 · 叙事逻辑与 5 套剧本选型

根字段写 `title`、`deckType`、`profile`、`palette`、`credit` 和非空 `slides`。按听众最后要回答的问题选 `deckType`。

| 剧本 | 叙事顺序 |
|---|---|
| executive-decision | 要批什么 → 不行动的代价 → 方案取舍 → 收益与风险 → 请批资源和期限 |
| client-proposal | 客户痛点 → 破局主张与新旧范式对比 → 量化提效拆解 → 标杆案例 → 架构/生态 → 落地路线与试点 |
| business-review | 目标差距 → 差距来自哪里 → 哪些动作有效 → 纠偏措施 → 负责人和复盘日 |
| product-keynote | 用户困境 → 新体验 → 场景演示 → 可量化收益 → 邀请试用 |
| deep-research | 核心问题 → 样本与方法 → 发现 → 反例和局限 → 决策含义 |

**Action Title 法则**　先只读全部内容页标题，连起来必须是一段有力、完整的商业故事。禁止用“背景”“架构”“总结”等空泛名词作标题。
每页只证明一个判断，缺证据就标明假设。每页写 `layout`、`title`，可加唯一 `id`、`subtitle`、`tone`（light / dark）、`source`、`notes`。备注随文件交付，勿写私密信息。
**封面与尾页铁律**　封面与尾页默认保持官方全出血明略 2026 蓝底大线稿（`cover` 默认 `minglue-classic`、`closing` 默认官方尾页），严禁在封面/尾页硬塞空配图框！
**打破单调色板**　`profile` 默认 `zh-light`（另有 `zh-dark`、`en-light`、`en-dark`、无明略字标的 `executive-clean`）；同时按主题气质选 `palette`：`minglue-editorial`（默认：明略蓝主轴 + 极光青 + 琥珀金 + 靛蓝 + 翠绿/珊瑚语义，瓷白/纯白/深蓝交替）、`minglue-vivid`（科技发布）、`minglue-warm`（金融/咨询暖调）、`executive-clean`（中性顶级咨询）。每 5–7 页可穿插 1 页 `tone:"dark"` 深蓝转折页拉开视觉节奏！
**硬规则**　默认 `credit: true`，左下保留业问署名。仅用户明确要求隐藏业问署名时才可设 `"credit":false`，中性主题也遵守。

## 第二步 · 疏密节奏铁律

逐页指定 `density`。例如先用 impact 点题，balanced 解释原因，dense 摆出证据，再用 impact 收束主张。
- `impact` 冲击呼吸页，约 30–100 字。一个主张、一张大图或一个核心数字，给听众留出停顿。
- `balanced` 均衡论证页，约 150–320 字。用主图支撑判断，旁边只放解释、例外和行动含义。
- `dense` 高密度 Bento 一页纸作战页，约 350–650 字。上方指标带，中部主图和对照矩阵，底部 `soWhat` 指明下一步。
- 主动交替三档，避免连续四页同密度、相邻重复同一非 Bento 版式。禁止全篇松散空洞的均分卡片。
- `soWhat` 可写一句行动建议或 `{title,description}`。删掉标题上方无意义的标签，只给真实变化或状态加标记。

## 第三步 · 按需配图与定制图形原则（严禁硬配图/硬留占位框）

- **默认不硬放 `imageSlot` 占位框**：绝不为了展示功能而强行留白或硬塞“待补配图”框，避免文稿像半成品！没有实图时，优先用 `thesis_hero`（右侧深蓝大数字矩阵）、`comparison`（珊瑚痛点 vs 蓝青破局）、`case_showcase`（三列色标案例板）、多色信息图或 Bento 自定义 `svg` 呈现完整成品感。
- **只在真正需要时配图或留位**：
  1. **用户提供了图片材料，或知识库确有高清强相关实图**：并行 `search_knowledge(asset_type="image")` + `read_file(path=原句柄, detail="brief")`，将真实截图/现场图填入 `imagePath` / `screenshotPath`（只填 input 或 assets 真实绝对路径，≤12 MiB，禁句柄与符号链接）。
  2. **用户明确要求预留配图位，或特定页面待用户自贴实拍/团队照/客户 Logo**：才在对应页或 Bento 格放可编辑 `imageSlot`（写清 `subject`、`guidance`、`ratio`、`category`）。在 PowerPoint / WPS 中导出为原生虚线占位框与可编辑说明，按框替换照片即可。
  3. **会话已连接且获准生图 MCP/工具且主题确实需要概念插画**：按需生成 1–2 张与配色统一的图存 `/workspace/assets/` 并标明示意。
  4. **突破模板边界的定制图示**：需要飞轮、韦恩图、漏斗闭环或业务示意图时，在 `bento` 格中用 `kind:"svg"` 直接嵌入纯净离线 `<svg>`，继承全套配色与原生矢量导出！

## 第四步 · 麦肯锡图表法则

- 先核对来源、时间、单位、分母和样本可比性，独立复算增幅。模糊图表只按核实的原数重绘，图表页保留 `source`。
- 必用 `highlight` 指定焦点柱或点，从 0 计数，可传数组。用 `benchmark` 画基准线，`callout` 画增长括号，标明比较区间。
- 90% 以上达成率用 `bullet_bar` 对照实际和目标，避免重复圆环。趋势用折线，前后排序变化用坡度图，贡献拆解用瀑布图。

```json
{"type":"bar","labels":["基期","试点期"],"data":[12,18],"unit":"单","highlight":1,
 "benchmark":{"value":15,"label":"目标 15 单"},"callout":{"from":0,"to":1,"label":"+50%"}}
```

默认保留可编辑矢量标注。需 Excel 改数时，在 chart 内加 `"editableChart":true`，支持 bar、hbar、stacked_bar、diverging_bar、line、area、combo、donut、radar、bullet_bar。此时 bullet_bar 转为实际值横条，需保留目标刻度、基准线或增长括号时使用默认矢量。

## 第五步 · 12×6 Bento、34 种版式与 21 种图表速查

`layout:"bento"` 在 `zones` 中排 12 列 × 6 行，`col`、`row` 均为 [起点,跨度]，从 1 起，不越界、不重叠。自动排布可用 `colSpan`、`rowSpan`。
`surface` 选 plain 留白、tint 浅底、navy 深蓝、accent 重点、outline 描边、bleed 满幅。`soWhat` 放在页级，不占网格。
以下为示例数据，交付前替换为核实后的业务证据。

```json
{"title":"试点复盘","deckType":"business-review","profile":"zh-light","palette":"minglue-editorial","credit":true,"slides":[
  {"layout":"cover","density":"impact","title":"试点复盘","subtitle":"量化验证渠道增量与预算重配空间","presenter":"项目组"},
  {"layout":"bento","density":"dense","title":"试点成交增加一半，但乙店仍差两单","zones":[
    {"kind":"kpi_strip","col":[1,12],"row":[1,1],"items":[{"label":"成交","value":18,"unit":"单","delta":"+50%","sparkline":[12,14,18]},{"label":"目标","value":20,"unit":"单"}]},
    {"kind":"chart","col":[1,7],"row":[2,5],"chart":{"type":"bar","labels":["基期","试点期"],"data":[12,18],"highlight":1,"unit":"单"}},
    {"kind":"table","col":[8,5],"row":[2,5],"headers":["门店","成交","目标"],"rows":[["甲",10,10],["乙",8,10]]}
  ],"soWhat":"优先复核乙店未成交原因，再决定是否扩围。","source":"示例数据，同期各七天"}
]}
```

| zone.kind | 内容字段 |
|---|---|
| kpi_strip | items 数组，2–5 个指标，可加 progress（0–100）、sparkline 数组 |
| chart / image | chart 对象 / imagePath、fit、caption、frame（device / browser / plain） |
| image_slot / logo_wall | imageSlot 对象（仅需留位时） / items 数组含 name、imagePath、subtitle，columns 3–6 |
| table / svg | headers、rows（单元格可含 status/bar/harvey/bold） / svg 定制离线矢量图代码 |
| thesis_list / diagram | items 数组，前者 columns 1 或 2，后者 variant 选 flow / layers / hub |
| callout / quote | value、unit、title、description、delta、bullets / quote、author、role、avatarPath |

### 34 种版式

D 表示 `{title,description,bullets}`，可带 icon（如 target、ai-chip、shield）。K 表示 `{label,value,unit,delta}`。方括号表示数组。

| layout | 关键字段 |
|---|---|
| cover | presenter、department、date，variant 选 minglue-classic / split-photo / editorial-bold |
| toc / section | sections:[D]、objective / number、previewItems，split-visual 可加 imageSlot |
| summary_cta / closing | actions:[D]、featuredIndex、cta / message、qrImagePath（仅用户提供） |
| kpi_hero / kpi_rings | kpis:[K]、chart / kpis:[{title,value,max,unit,delta}] |
| chart_focus / dual_chart | chart、insightTitle、bullets / charts:[图,图] |
| quadrant / funnel_process | chart 分别用 quadrant / funnel，配 bullets |
| table_clean / dense_matrix | headers、rows，矩阵可加 highlightRow、highlightCol、soWhat |
| architecture | layers:[{title,items:[D]}]、sidePillars:[{title,items,side}] |
| process_chevron / ecosystem_hub | steps:[D] / center:D、nodes:[D] |
| pyramid / org_tree | levels:[D] / root、children:[{title,description,children}] |
| timeline / roadmap_gantt | milestones:[{date,title,description}] / periods、lanes:[{title,bars:[{label,start,span,owner,milestone}]}] |
| pillars / scorecard / comparison | items:[D]、featuredIndex / rows:[{title,value,status,description}] / left:D、right:D |
| device_showcase / split_visual | screenshotPath、mobileScreenshotPath 或 mobileImageSlot / imagePath 或 chart，配 heading、body、bullets |
| case_study / case_showcase | challenge、solution、result 三组要点，后者加 kpis 和 imagePath 或 imageSlot |
| bento / executive_dashboard | zones / kpis、chart、table 或 items，底部 soWhat |
| magazine_split / thesis_hero | imageSide、imagePath 或 imageSlot、quote / heroStat:{value,unit,label}、可选 imageSlot |
| logo_proof / visual_gallery | logos:[{name,imagePath,sector}] / frames:[{imagePath 或 imageSlot,caption,tag}]，2–4 格 |
| raw | html 仅限可信离线正文片段，禁脚本和外链 |

### 21 种图表

图对象写 `type`，可加 `title`、`unit`。L 表示 `labels:["甲","乙"],data:[12,18]`，S 表示 `labels:["甲","乙"],series:[{name,values:[12,18]}]`。数字不带单位，顺序与标签一致。

| type | 数据 |
|---|---|
| bar / hbar / lollipop / diverging_bar | L，发散条用正负数 |
| stacked_bar / line / area / radar | 堆叠用 S，其他用 L 或 S，雷达可加 max |
| combo / waterfall | L 加 line 百分数数组 / data:[{name,value,total}]，起止合计标 true |
| donut / rose / funnel | L，非负数，漏斗按转化顺序 |
| quadrant | points:[{name,x,y,size}]、xLabel、yLabel、quadrants:[左上,右上,左下,右下] |
| heatmap / harvey | columns、data:[{name,values}]、max，四档评分设 4 |
| ring_gauge / value_chain | value、max、label、unit / data:[{name,value}] |
| bullet_bar / slope | data:[{name,value,target,max,delta}] / startLabel、endLabel、data:[{name,start,end}] |
| gantt | periods、tasks:[{name,start,end,group,milestone}] 或 lanes |

## 编译与 logic_audit 自查

一次 `write_sandbox_file` 写入 `/workspace/deck.json`，替换文件名后执行下方命令。禁写保留目录 `/workspace/tmp/`，不探测环境、不读脚本、不写 JS 导入样板。

```bash
node "$OCTO_SKILL_DIR/scripts/build.mjs" /workspace/deck.json --out /workspace/output/<主题>.pptx --qa /workspace/qa
```

1. 确认命令成功且 `/workspace/qa/qa_report.json` 中 `overall_pass` 为 true。查 `deck_warnings` 和逐页 `warnings`。勿手写或交付自动生成的 `/workspace/deck_compiled.html`。
2. 查 `logic_audit.score`、`issues` 和 `recommendations`。按 slideId 修空标题、补来源或结论，用 `rhythm` 和 `visualCoverage` 检查同版连排、密度、缺图和图表重复。提示不阻断生成，分数不能替代核实。
3. 并行 `read_file` 查看 `qa_sheet_1.jpg`、`qa_sheet_2.jpg` 等全部拼图，核对双标、图例、配图、裁切、表格换行和数字。必要时核对 LibreOffice 渲染的 `qa_sheet_pages/slide_01.jpg`。
4. 集中修改同一份 JSON，最多重跑一次命令并复查。只交付 output 内最终 PPTX，说明结论、来源、待补实图和未验项。无法看图或渲染失败须如实说明。

### 兼容已有原始 HTML

仅用户提供原稿或版式无法表达时用旧入口。每页 `<section class="slide">` 固定 1280×720px，映射宽屏 13.333×7.5 英寸。支持 `<aside class="notes">`、`data-icon`、`data-echarts`（图片）及 `data-pptx-chart`（原生图表）。
```bash
node "$OCTO_SKILL_DIR/scripts/html2pptx_pro.mjs" /workspace/deck.html /workspace/output/<主题>.pptx --qa /workspace/qa
```
