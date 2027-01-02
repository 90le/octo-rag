---
name: minglue-ppt
version: 3.0.0
description: 用一份 JSON 制作明略 2026 或中性咨询风格的离线 HTML5 交互演示，支持业问窄屏预览、演讲备注、逐步展示和打印 PDF。
---

# 离线 HTML 演示

## 6–10 轮交付，质检最多 2 轮

1. 确认听众、汇报目的和需要对方做的决定。按背景、矛盾、结论、建议列纲，每页标题写一句可核实的判断。
2. 按需并行 `search_knowledge` 检索文字和 `asset_type="image"` 素材。核对时间、单位、分母、来源。缺数据就说明，模糊图表据可靠原数重绘。
3. 用原始图片句柄调用 `read_file(path=原句柄, detail="brief")`，只取返回的本地图片路径。正文和来源禁写资源句柄和沙箱地址。
4. 用一次 `write_sandbox_file` 只写一份纯 JSON 到 `/workspace/deck.json`。禁止写入保留目录 `/workspace/tmp/`，禁止 `node -v` 等探测、读取脚本、写 JS 或 ESM `import` 样板。
5. 将下方占位文件名替换成主题名，只运行这一条命令。
```bash
node "$OCTO_SKILL_DIR/scripts/build.mjs" /workspace/deck.json --out /workspace/output/<清晰文件名>.html --qa /workspace/qa
```
6. 检查 `/workspace/qa/qa_report.json` 的 `overall_pass`、`hard_errors`、`warnings` 和三个视口。并行 `read_file` 查看已生成的 `qa_sheet_1.jpg`、`qa_sheet_2.jpg` 及后续拼图（每张 2×2，每格 720×405），核对遮挡、双标、图例、数字和来源。
7. 有问题集中修改同一份 JSON，再执行一次原命令和复查。最多 2 轮 QA。仅交付 output 内的最终 HTML，说明结论、依据及未验项。无看图能力要注明，失败不得称通过。

```json
{"title":"渠道复盘","profile":"zh-light","credit":true,"slides":[
  {"layout":"cover","title":"渠道复盘","presenter":"项目组"},
  {"layout":"chart_focus","title":"乙渠道成交量高出一半","chart":{"type":"bar","labels":["甲","乙"],"data":[12,18],"unit":"单"},"bullets":["核查两渠道的获客成本"],"source":"示例数据","notes":"对比同一统计周期。"},
  {"layout":"summary_cta","title":"先核算成本，再调整预算","actions":[{"icon":"target","title":"统一归因窗口","description":"按同批用户复算"}]}
]}
```

根字段 `reveal` 默认 false。设 true 后按点击或前进键逐项展示，优先识别 `.ml-reveal`。方向键、空格、PageUp/PageDown、触控滑动、滚轮或点击边缘翻页，Home/End 跳首尾，G 总览，N 备注，F 全屏，Esc 关闭。备注随文件交付，勿写私密信息。打印或 `?deck-capture=1` 显示全部步骤，打印 PDF 每页保留品牌图与署名。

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
