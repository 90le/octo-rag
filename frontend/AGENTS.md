# frontend/AGENTS.md

Vue 3 + TypeScript + TDesign 前端工作台指引。改动 `frontend/` 下任意文件前必读。

## 1. 构建与验证命令

在 `frontend/` 目录运行（CI 在 `.github/workflows/frontend.yml` 使用 Node 24）：

```bash
npm ci
npm run check-i18n    # 校验 3 种语言（zh-CN/zh-TW/en-US）键一致性
npm test              # 运行 tsx --test 单元测试
npm run type-check    # vue-tsc --build（Windows 低内存 ~2.5 GB 时易 OOM，交由 CI）
npm run build         # vite build
```

本机有 Chromium 与 Playwright 时，可将 `BROWSERSKILL_TEST_CHROMIUM` 指向浏览器程序、`BROWSERSKILL_TEST_PLAYWRIGHT` 指向 Playwright 的 JS 入口，运行 `node --test src/views/integrations/octoWorkspace.browser.test.mjs`。用例只加载本机合成数据。缺少这两个变量时会跳过，不能计为浏览器验收通过。

## 2. 路由与布局红线

- **设置页空出口**：`src/router/index.ts` 中 `/platform/settings` 故意绑定为空组件 `SettingsRouteOutlet`，唯一的 `Settings.vue` 由 `src/views/platform/index.vue` 外壳挂载。**严禁**在路由中再次挂载 `Settings.vue`，否则会渲染双份实例。改动设置页后必须在真实浏览器验证直接访问 URL、站内跳转与刷新。
- **现行工作台与遗留组件隔离**：
  - 渠道接入主入口为 `src/views/integrations/OctoWorkspace.vue`（两页签：`Bot 与私聊`、`Octo 群与 Bot`）。
  - 知识运营主入口为 `src/views/integrations/OctoIssuesPage.vue`（四页签：`总览`、`问答质量`、`问题列表`、`运营报告`，顶栏按钮 `复核设置` 打开 `OctoSettingsDrawer.vue` 与 `+ 手工登记问题`）。
  - 侧栏和设置快捷入口共用 `src/config/octoWorkspace.ts`，路由权限及菜单归属由 `src/router/octoWorkspaceRoutes.ts` 声明。两个渠道入口都要检查当前工作区管理员角色和 `integrations.im` 能力，知识运营独立判断管理员角色。
  - 旧书签、设置弹窗与快捷事件共用 `src/config/knowledgeOperationsRoute.ts`。设置页只负责导航，渠道、问题、复核和报告只挂载在工作台。修改时覆盖直接访问、弹窗点击、快捷事件、历史地址和部署前缀。
  - 联系人由 `KnowledgeContactsPage.vue` 和 `useKnowledgeContacts.ts` 维护。先读当前知识库再读该库联系人，无须加载全库、群或报告。当前空间用 `effectiveTenantId`，切换时清空筛选与草稿，丢弃过期请求和确认操作。
- **问题列表与详情默认语义**：`ops/OctoIssuesListView.vue` 默认队列为 `进行中`（含 `我跟进的`、`已解决 / 已闭环`、`已归档`、`回收站`）；`ops/OctoIssueDetailView.vue` 默认启用轻量 `即时复测` 闭环，严格三场景核验默认关闭。

## 3. 身份、国际化与文档同步守卫

- **3 语言产品身份锁**：`src/i18n/locales/{zh-CN,zh-TW,en-US}.ts` 及核心品牌标识受 `scripts/check_octo_identity.py` 与 `npm run check-i18n` 守卫。产品完整名称为「业问 Octo」，归属品牌为秒针。简中短名用「业问」，繁中用「業問」，外文用 Octo。登录、目录授权、CLI 和访客默认标题同步维护。
- **产品入口**：新命令、品牌文字、SDK 脚本名和公共资源路径统一引用 `src/config/octoBrand.ts`。登录页和其他帮助链接使用 `docsUrl`，保留部署子路径。新示例使用 `octo`、`octo-widget.js` 和 `window.Octo`；保留旧脚本地址、全局对象、协议字段、用户数据、第三方标识与许可证。验证 `src/views/integrations/cliIntegration.test.ts`、`src/utils/docsUrl.test.ts` 和嵌入脚本的兼容测试。
- **语言维护**：前台访客嵌入页使用 `src/i18n/locales/embed/<locale>.ts`，与主应用分开装载。新增访客界面文案时同步三种嵌入语言（`zh-CN`、`zh-TW`、`en-US`）。主应用文案写入 `src/i18n/locales/<locale>/<domain>.ts`，保留语言入口的导入与展开顺序。新增顶层命名空间要在 `src/i18n/locales/domains.ts` 登记，Octo 专属内容放入 `octo` 域。协作的团队设置、渠道策略和运行面板分别归入 `agentTeam`、`channelTeam` 和 `teamActivity`。新增域时同步三个语言入口并运行 `npm run check-i18n` 校验键一致性。
- **文档与界面同步**：修改核心界面入口、菜单或配置说明时，同步更新 `docs/product/configuration.md` 与 `docs/product/knowledge-ops.md`，并跑 `python3 scripts/check_docs.py` 检查断链与文档事实。
- **版本号同步**：`frontend/package.json` 与 `frontend/package-lock.json` 版本号必须与根目录 `VERSION` 保持一致。
